// Copyright (c) 2026 The Zcash developers
// Distributed under the MIT software license, see the accompanying
// file COPYING or https://www.opensource.org/licenses/mit-license.php .
package frontend

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/zcash/lightwalletd/common"
	"github.com/zcash/lightwalletd/pqaddress"
	"github.com/zcash/lightwalletd/walletrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTaddressHistoryDeduplication(t *testing.T) {
	testT = t
	defer resetGlobals()

	const (
		startHt = uint64(100)
		endHt   = uint64(120)
		txidA   = "a1b2c3d400000000000000000000000000000000000000000000000000000001"
		txidB   = "b1c2d3e400000000000000000000000000000000000000000000000000000002"
		txidC   = "c1d2e3f400000000000000000000000000000000000000000000000000000003"
		badHex  = "secret-malformed-txid"
	)
	type rawReply struct {
		data    []byte
		height  int64
		missing bool
	}
	baseRaw := map[string]rawReply{
		// Non-monotonic heights verify first-seen order is preserved.
		txidA: {data: []byte{0x07, 0x01, 0xaa}, height: 105},
		txidB: {data: []byte{0x07, 0x02, 0xbb}, height: 102},
		txidC: {data: []byte{0x07, 0x03, 0xcc}, height: 108},
	}

	cases := []struct {
		name        string
		address     string
		txids       []string
		overrideB   *rawReply
		wantCode    codes.Code
		wantFetches []string
		wantSent    []string
		wantInErr   string
		forbidInErr string
	}{
		{
			name:        "nonconsecutive_mixed_case_duplicates",
			address:     pqAddrRegtest,
			txids:       []string{txidA, strings.ToUpper(txidB), "A1b2C3d4" + txidA[8:], txidC, txidB, strings.ToUpper(txidA)},
			wantCode:    codes.OK,
			wantFetches: []string{txidA, txidB, txidC},
			wantSent:    []string{txidA, txidB, txidC},
		},
		{
			name:        "legacy_taddr_nonconsecutive_mixed_case_duplicates",
			address:     "tmYXBYJj1K7vhejSec5osXK2QsGa5MTisUQ",
			txids:       []string{txidA, strings.ToUpper(txidB), txidA, txidC, txidB},
			wantCode:    codes.OK,
			wantFetches: []string{txidA, txidB, txidC},
			wantSent:    []string{txidA, txidB, txidC},
		},
		{
			name:     "empty_txid_list",
			address:  pqAddrRegtest,
			txids:    []string{},
			wantCode: codes.OK,
		},
		{
			name:        "valid_then_malformed_hex",
			address:     pqAddrRegtest,
			txids:       []string{txidA, badHex},
			wantCode:    codes.Internal,
			wantInErr:   "index 1",
			forbidInErr: badHex,
		},
		{
			name:      "valid_then_short_txid",
			address:   pqAddrRegtest,
			txids:     []string{txidA, strings.Repeat("ab", 31)},
			wantCode:  codes.Internal,
			wantInErr: "index 1",
		},
		{
			name:      "valid_then_long_txid",
			address:   pqAddrRegtest,
			txids:     []string{txidA, strings.Repeat("ab", 33)},
			wantCode:  codes.Internal,
			wantInErr: "index 1",
		},
		{
			name:        "duplicate_then_moved_out_of_range",
			address:     pqAddrRegtest,
			txids:       []string{txidA, strings.ToUpper(txidA), txidB},
			overrideB:   &rawReply{data: []byte{0x07, 0x02, 0xbb}, height: int64(endHt + 1)},
			wantCode:    codes.Aborted,
			wantFetches: []string{txidA, txidB},
			wantSent:    []string{txidA},
		},
		{
			name:        "duplicate_then_missing_tx",
			address:     pqAddrRegtest,
			txids:       []string{txidA, strings.ToUpper(txidA), txidB},
			overrideB:   &rawReply{missing: true},
			wantCode:    codes.NotFound,
			wantFetches: []string{txidA, txidB},
			wantSent:    []string{txidA},
		},
	}

	for _, rpcName := range []string{"GetTaddressTransactions", "GetTaddressTxids"} {
		for _, tc := range cases {
			t.Run(rpcName+"/"+tc.name, func(t *testing.T) {
				lwd, cache := testsetup()
				defer cache.Close()
				common.SetPQSupport(pqaddress.HRPRegtest, true)

				var fetched []string
				common.RawRequest = func(_ context.Context, method string, params []json.RawMessage) (json.RawMessage, error) {
					switch method {
					case "getaddresstxids":
						return json.Marshal(tc.txids)
					case "getrawtransaction":
						var txid string
						if err := json.Unmarshal(params[0], &txid); err != nil {
							return nil, err
						}
						fetched = append(fetched, txid)
						fx := baseRaw[txid]
						if txid == txidB && tc.overrideB != nil {
							fx = *tc.overrideB
						}
						if fx.missing {
							return nil, &btcjson.RPCError{Code: btcjson.ErrRPCNoTxInfo, Message: "tx not found"}
						}
						return json.Marshal(&common.ZcashdRpcReplyGetrawtransaction{
							Hex: hex.EncodeToString(fx.data), Height: fx.height,
						})
					default:
						return nil, fmt.Errorf("unexpected method %s", method)
					}
				}

				filter := &walletrpc.TransparentAddressBlockFilter{
					Address: tc.address,
					Range:   &walletrpc.BlockRange{Start: &walletrpc.BlockID{Height: startHt}, End: &walletrpc.BlockID{Height: endHt}},
				}
				collector := &taddrTxCollector{}
				var err error
				if rpcName == "GetTaddressTxids" {
					err = lwd.GetTaddressTxids(filter, collector)
				} else {
					err = lwd.GetTaddressTransactions(filter, collector)
				}
				if status.Code(err) != tc.wantCode {
					t.Fatalf("status = %s (%v), want %s", status.Code(err), err, tc.wantCode)
				}
				if tc.wantInErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantInErr)) {
					t.Fatalf("error %v missing %q", err, tc.wantInErr)
				}
				if tc.forbidInErr != "" && err != nil && strings.Contains(err.Error(), tc.forbidInErr) {
					t.Fatalf("error %q echoed raw value %q", err.Error(), tc.forbidInErr)
				}
				if !slices.Equal(fetched, tc.wantFetches) || len(collector.txs) != len(tc.wantSent) {
					t.Fatalf("fetched=%v (want %v), sent=%d (want %d)", fetched, tc.wantFetches, len(collector.txs), len(tc.wantSent))
				}
				for i, txid := range tc.wantSent {
					want := baseRaw[txid]
					if collector.txs[i].Height != uint64(want.height) || !bytes.Equal(collector.txs[i].Data, want.data) {
						t.Fatalf("tx[%d] = (%d, %x), want (%d, %x)", i, collector.txs[i].Height, collector.txs[i].Data, want.height, want.data)
					}
				}
			})
		}
	}
}
