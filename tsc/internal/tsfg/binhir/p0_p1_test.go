// SPDX-License-Identifier: Apache-2.0
package binhir

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func TestEncodeP0P1SparseSections(t *testing.T) {
	prog := &schema.Program{
		SchemaVersion: "tsfg.hir.v1",
		Target:        "windows-x86_64-msvc",
		RootFile:      "/src/main.ts",
		Types: []schema.TypeDecl{
			{
				ID:                "tagged_union:abc",
				Name:              "Shape",
				Kind:              "tagged_union",
				DiscriminantField: "kind",
				DiscriminantBits:  8,
				Variants: []schema.UnionVariant{
					{Name: "circle", TagValue: 0, Type: "type:Circle"},
					{Name: "box", TagValue: 1, Type: "type:Box"},
				},
				Fields: []schema.Field{
					{Name: "x", Type: "f32", Index: 0, NetSync: true, HasNetBits: true, NetBits: 12, HasNetQuantize: true, QuantMin: -10, QuantMax: 10, QuantStep: 0.25},
				},
			},
		},
		Functions: []schema.Function{
			{
				ID:          "fn:/src/main.ts:coro",
				Name:        "coro",
				Kind:        "ecs_system",
				IsGenerator: true,
				ReturnType:  "Coroutine<YieldWait,void,u32>",
				Markers:     []string{"component", "coroutine", "rollback_safe"},
				FnMeta: &schema.FnMeta{
					IsTest:           true,
					TestDualTier:     true,
					HasMaxFuel:       true,
					MaxFuel:          12345,
					HasMaxAllocBytes: true,
					MaxAllocBytes:    64,
					IsPropertyTest:   true,
					PropertyRuns:     200,
					RollbackSafe:     true,
					IsCoroutine:      true,
					IsValueCoroutine: true,
				},
				EcsSystem: &schema.EcsSystem{
					Name:              "coro",
					Stage:             "FixedUpdate",
					Before:            []string{"b1"},
					After:             []string{"a1"},
					OnAdd:             "Pos",
					OnRemove:          "Vel",
					HierarchyRelation: "ChildOf",
					Pairs:             []schema.EcsFilterComponent{{Component: "ChildOf", ComponentID: "type:Pos"}},
					RollbackSafe:      true,
				},
				Body: []schema.Stmt{
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:     "yield",
							Type:     "u32",
							Delegate: true,
							Left: &schema.Expr{
								Kind:     "call",
								Type:     "DecodeResult<type:Circle>",
								Op:       "JsonCodec.decode",
								TypeArgs: []string{"type:Circle"},
							},
						},
					},
				},
			},
		},
	}

	raw, err := EncodeProgram(prog)
	if err != nil {
		t.Fatalf("EncodeProgram failed: %v", err)
	}
	if string(raw[:8]) != Magic {
		t.Fatalf("bad magic %q", raw[:8])
	}
	wantHash := sha256.Sum256(raw[HeaderBytes:])
	if string(wantHash[:]) != string(raw[24:56]) {
		t.Fatalf("SHA-256 mismatch")
	}
	secCount := binary.LittleEndian.Uint32(raw[12:16])
	found := map[uint32]struct {
		cnt uint32
		off uint32
		len uint32
	}{}
	for i := uint32(0); i < secCount; i++ {
		o := HeaderBytes + int(i)*SectionEntryBytes
		id := binary.LittleEndian.Uint32(raw[o:])
		found[id] = struct {
			cnt uint32
			off uint32
			len uint32
		}{
			cnt: binary.LittleEndian.Uint32(raw[o+4:]),
			off: binary.LittleEndian.Uint32(raw[o+8:]),
			len: binary.LittleEndian.Uint32(raw[o+12:]),
		}
	}
	checkSec := func(id uint32, wantCnt uint32, recBytes uint32) []byte {
		s, ok := found[id]
		if !ok || s.cnt != wantCnt || s.len != wantCnt*recBytes {
			t.Fatalf("section %d mismatch: got %+v want count=%d bytes=%d", id, s, wantCnt, wantCnt*recBytes)
		}
		return raw[s.off : s.off+s.len]
	}

	ecsBuf := checkSec(SectEcsSystemV3, 1, EcsSystemV3RecBytes)
	if binary.LittleEndian.Uint32(ecsBuf[44:]) != EcsV3FlagRollbackSafe {
		t.Fatalf("bad EcsSystemV3 flags: %x", binary.LittleEndian.Uint32(ecsBuf[44:]))
	}
	fmBuf := checkSec(SectFieldMeta, 1, FieldMetaRecBytes)
	if binary.LittleEndian.Uint32(fmBuf[8:]) != 12 {
		t.Fatalf("bad netBits: %d", binary.LittleEndian.Uint32(fmBuf[8:]))
	}
	if math.Float64frombits(binary.LittleEndian.Uint64(fmBuf[16:])) != -10 ||
		math.Float64frombits(binary.LittleEndian.Uint64(fmBuf[24:])) != 10 ||
		math.Float64frombits(binary.LittleEndian.Uint64(fmBuf[32:])) != 0.25 {
		t.Fatalf("bad quantize values")
	}
	fnmBuf := checkSec(SectFnMeta, 1, FnMetaRecBytes)
	if binary.LittleEndian.Uint64(fnmBuf[8:]) != 12345 || binary.LittleEndian.Uint64(fnmBuf[16:]) != 64 || binary.LittleEndian.Uint32(fnmBuf[24:]) != 200 {
		t.Fatalf("bad FnMeta payload")
	}
	uvBuf := checkSec(SectUnionVariants, 2, UnionVariantRecBytes)
	if binary.LittleEndian.Uint16(uvBuf[8:]) != 8 || binary.LittleEndian.Uint32(uvBuf[16:]) != 0 || binary.LittleEndian.Uint32(uvBuf[UnionVariantRecBytes+16:]) != 1 {
		t.Fatalf("bad UnionVariants payload")
	}
	etaBuf := checkSec(SectExprTypeArgs, 1, ExprTypeArgsRecBytes)
	if binary.LittleEndian.Uint32(etaBuf[8:]) != 1 {
		t.Fatalf("bad ExprTypeArgs count")
	}
	fnSec := found[SectFunctions]
	if binary.LittleEndian.Uint32(raw[fnSec.off+24:])&FnFlagGenerator == 0 {
		t.Fatalf("missing FnFlagGenerator")
	}
	exSec := found[SectExprs]
	if binary.LittleEndian.Uint32(raw[exSec.off+32:])&ExprFlagDelegate == 0 {
		t.Fatalf("missing ExprFlagDelegate")
	}
}
