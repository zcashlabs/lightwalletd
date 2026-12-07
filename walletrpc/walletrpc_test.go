// Copyright (c) 2019-2020 The Zcash developers
// Distributed under the MIT software license, see the accompanying
// file COPYING or https://www.opensource.org/licenses/mit-license.php .
package walletrpc

import (
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestString_read(t *testing.T) {
}

// indexer-testing-23: the descriptors carry the field numbers the wallet
// reads. The wallet's vendored service.proto names LightdInfo field 19,
// GetAddressUtxosReply field 7 and PqOutputData fields 1 to 3;
// lightwallet-protocol#39 names the compact fields and the pool type.
func TestPQWireFieldNumbers(t *testing.T) {
	type field struct {
		message     protoreflect.MessageDescriptor
		name        protoreflect.Name
		number      protoreflect.FieldNumber
		kind        protoreflect.Kind
		cardinality protoreflect.Cardinality
	}
	lightdInfo := (&LightdInfo{}).ProtoReflect().Descriptor()
	utxo := (&GetAddressUtxosReply{}).ProtoReflect().Descriptor()
	pqData := (&PqOutputData{}).ProtoReflect().Descriptor()
	compactTx := (&CompactTx{}).ProtoReflect().Descriptor()
	pqOut := (&CompactPqTxOut{}).ProtoReflect().Descriptor()
	for _, f := range []field{
		{lightdInfo, "pqTransparentSupport", 19, protoreflect.BoolKind, protoreflect.Optional},
		{utxo, "pq", 7, protoreflect.MessageKind, protoreflect.Optional},
		{pqData, "format", 1, protoreflect.Uint32Kind, protoreflect.Optional},
		{pqData, "scheme", 2, protoreflect.Uint32Kind, protoreflect.Optional},
		{pqData, "commitment", 3, protoreflect.BytesKind, protoreflect.Optional},
		{compactTx, "pqVin", 10, protoreflect.MessageKind, protoreflect.Repeated},
		{compactTx, "pqVout", 11, protoreflect.MessageKind, protoreflect.Repeated},
		{pqOut, "value", 1, protoreflect.Uint64Kind, protoreflect.Optional},
		{pqOut, "format", 2, protoreflect.Uint32Kind, protoreflect.Optional},
		{pqOut, "scheme", 3, protoreflect.Uint32Kind, protoreflect.Optional},
		{pqOut, "commitment", 4, protoreflect.BytesKind, protoreflect.Optional},
		{pqOut, "index", 5, protoreflect.Uint32Kind, protoreflect.Optional},
	} {
		fd := f.message.Fields().ByName(f.name)
		if fd == nil {
			t.Errorf("%s has no field %s", f.message.FullName(), f.name)
			continue
		}
		if fd.Number() != f.number || fd.Kind() != f.kind || fd.Cardinality() != f.cardinality {
			t.Errorf("%s.%s = %s %s %d, want %s %s %d", f.message.FullName(), f.name,
				fd.Cardinality(), fd.Kind(), fd.Number(), f.cardinality, f.kind, f.number)
		}
	}
	if got := utxo.Fields().ByName("pq").Message(); got == nil || got.FullName() != pqData.FullName() {
		t.Errorf("GetAddressUtxosReply.pq has type %v, want %s", got, pqData.FullName())
	}
	if got := compactTx.Fields().ByName("pqVout").Message(); got == nil || got.FullName() != pqOut.FullName() {
		t.Errorf("CompactTx.pqVout has type %v, want %s", got, pqOut.FullName())
	}
	pool := File_service_proto.Enums().ByName("PoolType")
	if v := pool.Values().ByName("PQ_TRANSPARENT"); v == nil || v.Number() != 5 {
		t.Errorf("PoolType.PQ_TRANSPARENT = %v, want 5", v)
	}
	if fd := lightdInfo.Fields().ByNumber(20); fd != nil {
		t.Errorf("LightdInfo has field 20 (%s); the wallet reads none", fd.Name())
	}
	service := File_service_proto.Services().ByName("CompactTxStreamer")
	if service == nil {
		t.Fatal("service.proto has no CompactTxStreamer")
	}
	if m := service.Methods().ByName("GetPqReceiverHistory"); m != nil {
		t.Errorf("CompactTxStreamer has %s; zcashlabs/lightwalletd#3 removed it", m.FullName())
	}
}
