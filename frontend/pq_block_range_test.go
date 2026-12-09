// Copyright (c) 2019-present The Zcash developers
// Distributed under the MIT software license, see the accompanying
// file COPYING or https://www.opensource.org/licenses/mit-license.php .
package frontend

// indexer-testing-18: the PQ projection of GetBlockRange. The helpers below
// encode ZIP 248 v7 transactions and blocks by hand; the parser leaves value
// rules to the node, so the transactions carry no value pool deltas.

import (
	"bytes"
	"context"
	"encoding/binary"
	"reflect"
	"testing"

	"github.com/zcash/lightwalletd/common"
	"github.com/zcash/lightwalletd/parser"
	"github.com/zcash/lightwalletd/pqaddress"
	"github.com/zcash/lightwalletd/walletrpc"
	"google.golang.org/protobuf/proto"
)

type v7TestBundle struct {
	bundleType byte
	data       []byte
}

func appendTestCompactSize(b []byte, n int) []byte {
	switch {
	case n < 253:
		return append(b, byte(n))
	case n <= 0xFFFF:
		return append(b, 0xfd, byte(n), byte(n>>8))
	}
	return append(b, 0xfe, byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
}

// buildTestV7Tx encodes a v7 transaction with group 0x8787A320, the test
// consensus branch ID and expiry height 100.
func buildTestV7Tx(effects, auths []v7TestBundle) []byte {
	raw := []byte{
		0x07, 0x00, 0x00, 0x80, // fOverwintered | version 7
		0x20, 0xa3, 0x87, 0x87, // nVersionGroupId 0x8787A320
		0xfe, 0xff, 0xff, 0xff, // nConsensusBranchId
		0x64, 0x00, 0x00, 0x00, // nExpiryHeight
		0x00, // mValuePoolDeltas
	}
	for _, m := range [][]v7TestBundle{effects, auths} {
		raw = appendTestCompactSize(raw, len(m))
		for _, b := range m {
			raw = append(raw, b.bundleType, 0x00) // bundleType, variant 0
			raw = append(appendTestCompactSize(raw, len(b.data)), b.data...)
		}
	}
	return raw
}

type testOutpoint struct {
	txid  byte // every byte of the transaction ID
	index uint32
}

// testTransparentEffects encodes a PQ-amended transparent bundle: legacy
// inputs, legacy outputs of value 1000 + i paying OP_TRUE, PQ inputs, PQ
// outputs of value 400 + j with format 0, scheme 1 and commitment byte
// 0x11 + j, and lock_time when there are inputs.
func testTransparentEffects(ins []testOutpoint, outs int, pqIns []testOutpoint, pqOuts int) []byte {
	appendInputs := func(b []byte, ins []testOutpoint) []byte {
		b = appendTestCompactSize(b, len(ins))
		for _, in := range ins {
			b = append(b, bytes.Repeat([]byte{in.txid}, 32)...)
			b = binary.LittleEndian.AppendUint32(b, in.index)
			b = append(b, 0xff, 0xff, 0xff, 0xff) // nSequence
		}
		return b
	}
	b := appendInputs(nil, ins)
	b = appendTestCompactSize(b, outs)
	for i := 0; i < outs; i++ {
		b = binary.LittleEndian.AppendUint64(b, uint64(1000+i))
		b = append(b, 0x01, 0x51)
	}
	b = appendInputs(b, pqIns)
	b = appendTestCompactSize(b, pqOuts)
	for j := 0; j < pqOuts; j++ {
		b = binary.LittleEndian.AppendUint64(b, uint64(400+j))
		b = append(b, 0x00, 0x01)
		b = append(b, bytes.Repeat([]byte{byte(0x11 + j)}, 32)...)
	}
	if len(ins)+len(pqIns) > 0 {
		b = append(b, 0, 0, 0, 0) // lock_time
	}
	return b
}

// testShieldedEffects encodes n Orchard-shaped actions (820 bytes each) and
// the flags byte; Orchard and Ironwood use the same layout.
func testShieldedEffects(n int, fill byte) []byte {
	b := appendTestCompactSize(nil, n)
	for i := 0; i < n; i++ {
		b = append(b, bytes.Repeat([]byte{fill + byte(i)}, 820)...)
	}
	if n > 0 {
		b = append(b, 0x03)
	}
	return b
}

// testPQCoinbase encodes a v7 coinbase at height that pays one PQ output.
func testPQCoinbase(height uint32) []byte {
	cb := binary.LittleEndian.AppendUint32(nil, height)
	cb = binary.LittleEndian.AppendUint64(cb, 156_250_000) // block subsidy
	cb = append(cb, 0x00, 0x00, 0x00)                      // lockbox deposits, coinbaseData, miner signals
	return buildTestV7Tx([]v7TestBundle{
		{0, testTransparentEffects(nil, 0, nil, 1)},
		{1, cb},
	}, nil)
}

var (
	testMixedIns   = []testOutpoint{{0x42, 3}}
	testMixedPQIns = []testOutpoint{{0x99, 5}, {0x98, 0}}
)

// testMixedPQTx spends one legacy and two PQ coins, and pays one legacy and
// two PQ outputs.
func testMixedPQTx() []byte {
	return buildTestV7Tx(
		[]v7TestBundle{{0, testTransparentEffects(testMixedIns, 1, testMixedPQIns, 2)}},
		[]v7TestBundle{{0, []byte{0x01, 0x00, 0x01, 0x51}}})
}

// testShieldedOnlyTx has one Orchard and one Ironwood action.
func testShieldedOnlyTx() []byte {
	return buildTestV7Tx(
		[]v7TestBundle{{3, testShieldedEffects(1, 0x30)}, {4, testShieldedEffects(1, 0x60)}},
		[]v7TestBundle{{3, []byte{0xcc}}, {4, []byte{0xdd}}})
}

// testV7Block encodes a block with a 141-byte header (version 4, the given
// previous block hash, an empty Equihash solution) and the transactions.
func testV7Block(prevHash []byte, txs ...[]byte) []byte {
	header := make([]byte, 141)
	header[0] = 0x04
	copy(header[4:36], prevHash)
	raw := appendTestCompactSize(header, len(txs))
	for _, tx := range txs {
		raw = append(raw, tx...)
	}
	return raw
}

// indexer-testing-18: an all-pools range equals the unary blocks, and each
// pool set gets the fields of service.proto's pool contract.
func TestGetBlockRangePQProjection(t *testing.T) {
	testT = t
	defer resetGlobals()
	// A range that names PQ_TRANSPARENT needs a node with PQ support (cap-2).
	common.SetPQSupport(pqaddress.HRPMainnet, true)
	const first = 1000
	cache := common.NewBlockCache(t.TempDir(), unitTestChain, first, 0)
	defer cache.Close()
	var prevHash []byte
	for i, txs := range [][][]byte{
		{testPQCoinbase(first), testMixedPQTx(), testShieldedOnlyTx()},
		{testPQCoinbase(first + 1)},
	} {
		block := parser.NewBlock()
		if rest, err := block.ParseFromSlice(testV7Block(prevHash, txs...)); err != nil || len(rest) != 0 {
			t.Fatalf("block %d: %v, %d bytes left", first+i, err, len(rest))
		}
		compact := block.ToCompact()
		if err := cache.Add(first+i, compact); err != nil {
			t.Fatal(err)
		}
		prevHash = compact.Hash
	}
	lwd, err := NewLwdStreamer(cache, nil, "main", false, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	blockRange := func(pools ...walletrpc.PoolType) []*walletrpc.CompactBlock {
		t.Helper()
		stream := &collectedBlockRange{}
		span := &walletrpc.BlockRange{
			Start:     &walletrpc.BlockID{Height: first},
			End:       &walletrpc.BlockID{Height: first + 1},
			PoolTypes: pools,
		}
		if err := lwd.GetBlockRange(span, stream); err != nil {
			t.Fatalf("GetBlockRange(%v): %v", pools, err)
		}
		if len(stream.blocks) != 2 {
			t.Fatalf("GetBlockRange(%v) sent %d blocks, want 2", pools, len(stream.blocks))
		}
		return stream.blocks
	}
	// counts lists, per transaction, its index and the lengths of Vin, Vout,
	// Actions, IronwoodActions, PqVin and PqVout.
	counts := func(b *walletrpc.CompactBlock) [][7]int {
		var out [][7]int
		for _, tx := range b.Vtx {
			if len(tx.Spends)+len(tx.Outputs) != 0 {
				t.Errorf("height %d transaction %d has Sapling data", b.Height, tx.Index)
			}
			out = append(out, [7]int{int(tx.Index), len(tx.Vin), len(tx.Vout), len(tx.Actions),
				len(tx.IronwoodActions), len(tx.PqVin), len(tx.PqVout)})
		}
		return out
	}

	all := blockRange(walletrpc.PoolType_TRANSPARENT, walletrpc.PoolType_SAPLING, walletrpc.PoolType_ORCHARD,
		walletrpc.PoolType_IRONWOOD, walletrpc.PoolType_PQ_TRANSPARENT)
	for i, b := range all {
		unary, err := lwd.GetBlock(context.Background(), &walletrpc.BlockID{Height: uint64(first + i)})
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(b, unary) {
			t.Errorf("height %d: the all-pools range differs from GetBlock", first+i)
		}
	}

	// Each entry: index, vin, vout, Orchard, Ironwood, pqVin, pqVout.
	coinbase := [7]int{0, 0, 0, 0, 0, 0, 1}
	mixed := [7]int{1, 1, 1, 0, 0, 2, 2}
	shielded := [7]int{2, 0, 0, 1, 1, 0, 0}
	for _, tc := range []struct {
		name  string
		pools []walletrpc.PoolType
		want  [2][][7]int
	}{
		{"all pools", []walletrpc.PoolType{walletrpc.PoolType_TRANSPARENT, walletrpc.PoolType_SAPLING,
			walletrpc.PoolType_ORCHARD, walletrpc.PoolType_IRONWOOD, walletrpc.PoolType_PQ_TRANSPARENT},
			[2][][7]int{{coinbase, mixed, shielded}, {coinbase}}},
		{"PQ only", []walletrpc.PoolType{walletrpc.PoolType_PQ_TRANSPARENT},
			[2][][7]int{{coinbase, {1, 0, 0, 0, 0, 2, 2}}, {coinbase}}},
		{"default", nil, [2][][7]int{{shielded}, nil}},
		{"Ironwood only", []walletrpc.PoolType{walletrpc.PoolType_IRONWOOD},
			[2][][7]int{{{2, 0, 0, 0, 1, 0, 0}}, nil}},
	} {
		for i, b := range blockRange(tc.pools...) {
			if got := counts(b); !reflect.DeepEqual(got, tc.want[i]) {
				t.Errorf("%s, height %d: transactions %v, want %v", tc.name, first+i, got, tc.want[i])
			}
		}
	}
	// The PQ-only range keeps the PQ fields unchanged: PQ output j of the
	// mixed transaction is outpoint 1 + j.
	pqOnly := blockRange(walletrpc.PoolType_PQ_TRANSPARENT)[0].Vtx[1]
	for j, o := range pqOnly.PqVout {
		if o.Index != uint32(1+j) || o.Value != uint64(400+j) || !bytes.Equal(o.Commitment, bytes.Repeat([]byte{byte(0x11 + j)}, 32)) {
			t.Errorf("PQ-only range: PqVout[%d] = index %d, value %d", j, o.Index, o.Value)
		}
	}
	for i, in := range pqOnly.PqVin {
		if !bytes.Equal(in.PrevoutTxid, bytes.Repeat([]byte{testMixedPQIns[i].txid}, 32)) || in.PrevoutIndex != testMixedPQIns[i].index {
			t.Errorf("PQ-only range: PqVin[%d] = %x:%d", i, in.PrevoutTxid, in.PrevoutIndex)
		}
	}
}
