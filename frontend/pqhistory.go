// Copyright (c) 2019-2020 The Zcash developers
// Distributed under the MIT software license, see the accompanying
// file COPYING or https://www.opensource.org/licenses/mit-license.php .

package frontend

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"math"
	"time"

	"github.com/zcash/lightwalletd/common"
	"github.com/zcash/lightwalletd/hash32"
	"github.com/zcash/lightwalletd/parser"
	"github.com/zcash/lightwalletd/pqaddress"
	"github.com/zcash/lightwalletd/walletrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// pqHistoryTail is how many blocks at the end of a GetPqReceiverHistory range
// are read one by one, linked by hash to the requested end block. Older
// blocks come from the node's address index, which describes the node's best
// chain rather than the requested one. Those can differ below the tail only
// after a reorg more than pqHistoryTail blocks deep, and the boundary check
// around the index read catches that.
const pqHistoryTail = 100

// pqOutpoint names a PQ output by transaction ID (protocol order) and index in
// the transaction's outpoint space.
type pqOutpoint struct {
	txid  [32]byte
	index uint32
}

// GetPqReceiverHistory streams the transactions, on the chain ending at
// range.end, that pay the receiver in the range or spend those payments. See
// service.proto for the contract.
func (s *lwdStreamer) GetPqReceiverHistory(req *walletrpc.PqReceiverHistoryRequest, resp walletrpc.CompactTxStreamer_GetPqReceiverHistoryServer) error {
	common.Log.Debugf("gRPC GetPqReceiverHistory(%+v)\n", req)
	hrp, supported := common.PQSupport()
	if !supported {
		return status.Error(codes.Unimplemented,
			"GetPqReceiverHistory: the node does not support PQ addresses")
	}
	receiver := req.Receiver
	if receiver == nil || receiver.Format != 0 || receiver.Scheme > math.MaxUint8 || len(receiver.Commitment) != 32 {
		return status.Error(codes.InvalidArgument,
			"GetPqReceiverHistory: receiver must be a format 0 output with a 1-byte scheme and a 32-byte commitment")
	}
	if req.Range == nil || req.Range.Start == nil || req.Range.End == nil || len(req.Range.End.Hash) != 32 {
		return status.Error(codes.InvalidArgument,
			"GetPqReceiverHistory: range needs a start height and an end height and 32-byte hash")
	}
	start, end := req.Range.Start.Height, req.Range.End.Height
	if start > end || end > math.MaxInt32 {
		return status.Error(codes.InvalidArgument, "GetPqReceiverHistory: invalid block range")
	}
	if end-start > maxTaddrTxBlockSpan {
		return status.Errorf(codes.InvalidArgument,
			"GetPqReceiverHistory: block range too wide (%d blocks, limit %d)", end-start, maxTaddrTxBlockSpan)
	}

	ctx, cancel := context.WithTimeout(resp.Context(), 30*time.Second)
	defer cancel()
	release, err := s.acquireBlockRange(ctx)
	if err != nil {
		return err
	}
	defer release()

	tailStart := start
	if end-start >= pqHistoryTail {
		tailStart = end - pqHistoryTail + 1
	}
	tail, err := pqTailBlocks(ctx, s.cache, tailStart, end, req.Range.End.Hash)
	if err != nil {
		return err
	}

	unspent := make(map[pqOutpoint]struct{})
	var rows []*walletrpc.RawTransaction
	if start < tailStart {
		lock := pqaddress.Lock{Format: 0, Scheme: uint8(receiver.Scheme)} // Scheme checked above
		copy(lock.Commitment[:], receiver.Commitment)
		rows, err = s.pqIndexRows(ctx, pqaddress.Encode(hrp, lock), receiver, start, tailStart-1, tail[0].PrevHash, unspent)
		if err != nil {
			return err
		}
	}
	for _, block := range tail {
		for _, tx := range block.Vtx {
			if !pqTouch(tx, receiver, unspent) {
				continue
			}
			raw, err := s.GetTransaction(ctx, &walletrpc.TxFilter{Hash: tx.Txid})
			if err != nil {
				return err
			}
			if raw.Height != block.Height {
				return status.Errorf(codes.Aborted,
					"GetPqReceiverHistory: transaction in block %d is now at height %d; retry at a new tip",
					block.Height, raw.Height)
			}
			rows = append(rows, raw)
		}
	}
	for _, row := range rows {
		if err := resp.Send(row); err != nil {
			return err
		}
	}
	return nil
}

// pqTailBlocks returns the compact blocks at heights low through high, in
// order, after checking that they form the chain ending at endHash. It
// returns Aborted if any of them is not on that chain.
func pqTailBlocks(ctx context.Context, cache *common.BlockCache, low, high uint64, endHash []byte) ([]*walletrpc.CompactBlock, error) {
	blocks := make([]*walletrpc.CompactBlock, high-low+1)
	want := endHash
	for h := high; ; h-- {
		block, err := common.GetBlock(ctx, cache, int(h)) // high <= MaxInt32, checked by the caller
		if status.Code(err) == codes.OutOfRange {
			return nil, status.Errorf(codes.Aborted,
				"GetPqReceiverHistory: block %d is not on the node's chain; retry at a new tip", h)
		}
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(block.Hash, want) {
			return nil, status.Errorf(codes.Aborted,
				"GetPqReceiverHistory: block %d is not on the requested chain; retry at a new tip", h)
		}
		blocks[h-low] = block
		want = block.PrevHash
		if h == low {
			return blocks, nil
		}
	}
}

// pqIndexRows returns the transactions at heights low through high that touch
// receiver, read from the node's address index, and records the receiver's
// unspent outputs in unspent. boundaryHash is the requested chain's block at
// high: the node must report the same block before and after the read, or
// pqIndexRows returns Aborted.
func (s *lwdStreamer) pqIndexRows(ctx context.Context, address string, receiver *walletrpc.PqOutputData, low, high uint64, boundaryHash []byte, unspent map[pqOutpoint]struct{}) ([]*walletrpc.RawTransaction, error) {
	if err := checkPqBoundary(ctx, high, boundaryHash); err != nil {
		return nil, err
	}
	// The genesis block has no PQ outputs, and getaddresstxids reads an end
	// height of zero as "to the tip".
	if low == 0 {
		low = 1
	}
	var rows []*walletrpc.RawTransaction
	if low <= high {
		param, err := json.Marshal(&common.ZcashdRpcRequestGetaddresstxids{
			Addresses: []string{address},
			Start:     low,
			End:       high,
		})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "GetPqReceiverHistory: %s", err)
		}
		result, rpcErr := common.RawRequest(ctx, "getaddresstxids", []json.RawMessage{param})
		if rpcErr != nil {
			return nil, status.Errorf(codes.Unavailable,
				"GetPqReceiverHistory: getaddresstxids failed: %s", rpcErr)
		}
		var txids []string
		if err := json.Unmarshal(result, &txids); err != nil {
			return nil, status.Errorf(codes.Internal,
				"GetPqReceiverHistory: error unmarshalling getaddresstxids reply: %s", err)
		}
		// getaddresstxids lists transactions in chain order, which pqTouch
		// needs so that a payment is seen before its spend.
		for _, txidHex := range txids {
			txid, err := hash32.Decode(txidHex)
			if err != nil {
				return nil, status.Errorf(codes.Internal,
					"GetPqReceiverHistory: bad txid %q from getaddresstxids: %s", txidHex, err)
			}
			txid = hash32.Reverse(txid) // to protocol order
			raw, err := s.GetTransaction(ctx, &walletrpc.TxFilter{Hash: hash32.ToSlice(txid)})
			if err != nil {
				return nil, err
			}
			if raw.Height < low || raw.Height > high {
				return nil, status.Errorf(codes.Aborted,
					"GetPqReceiverHistory: transaction %s has height %d outside [%d, %d]; retry at a new tip",
					txidHex, raw.Height, low, high)
			}
			tx := parser.NewTransaction()
			rest, err := tx.ParseFromSlice(raw.Data)
			if err != nil || len(rest) != 0 {
				return nil, status.Errorf(codes.Internal,
					"GetPqReceiverHistory: cannot parse transaction %s: %v", txidHex, err)
			}
			tx.SetTxID(txid)
			if pqTouch(tx.ToCompact(0), receiver, unspent) {
				rows = append(rows, raw)
			}
		}
	}
	if err := checkPqBoundary(ctx, high, boundaryHash); err != nil {
		return nil, err
	}
	return rows, nil
}

// checkPqBoundary returns Aborted unless the node's best-chain block at height
// has hash want (protocol order).
func checkPqBoundary(ctx context.Context, height uint64, want []byte) error {
	param, err := json.Marshal(height)
	if err != nil {
		return status.Errorf(codes.Internal, "GetPqReceiverHistory: %s", err)
	}
	result, rpcErr := common.RawRequest(ctx, "getblockhash", []json.RawMessage{param})
	if rpcErr != nil {
		return status.Errorf(codes.Aborted,
			"GetPqReceiverHistory: getblockhash %d failed: %s; retry at a new tip", height, rpcErr)
	}
	var hashHex string
	if err := json.Unmarshal(result, &hashHex); err != nil {
		return status.Errorf(codes.Internal, "GetPqReceiverHistory: error unmarshalling getblockhash reply: %s", err)
	}
	got, err := hex.DecodeString(hashHex)
	if err != nil || len(got) != 32 {
		return status.Errorf(codes.Internal, "GetPqReceiverHistory: bad block hash %q", hashHex)
	}
	if !bytes.Equal(hash32.ReverseSlice(got), want) {
		return status.Errorf(codes.Aborted,
			"GetPqReceiverHistory: block %d changed during the request; retry at a new tip", height)
	}
	return nil
}

// pqTouch applies tx to unspent, the receiver's unspent outputs, and reports
// whether tx spends one of them or pays the receiver. Inputs are applied
// before outputs, so a transaction that does both counts once.
func pqTouch(tx *walletrpc.CompactTx, receiver *walletrpc.PqOutputData, unspent map[pqOutpoint]struct{}) bool {
	touched := false
	for _, in := range tx.PqVin {
		var key pqOutpoint
		copy(key.txid[:], in.PrevoutTxid)
		key.index = in.PrevoutIndex
		if _, ok := unspent[key]; ok {
			delete(unspent, key)
			touched = true
		}
	}
	for _, out := range tx.PqVout {
		if out.Format == receiver.Format && out.Scheme == receiver.Scheme && bytes.Equal(out.Commitment, receiver.Commitment) {
			var key pqOutpoint
			copy(key.txid[:], tx.Txid)
			key.index = out.Index
			unspent[key] = struct{}{}
			touched = true
		}
	}
	return touched
}
