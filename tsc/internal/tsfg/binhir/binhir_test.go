// SPDX-License-Identifier: Apache-2.0
// Round-trip parity, wire invariant, determinism, and real-compiler TSFGHIR2 encoding tests for N4 binhir.
package binhir_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

type sectionView struct {
	present   bool
	itemCount uint32
	offset    uint32
	byteLen   uint32
}

// verifyAndDecode strictly mirrors compiler/core-ir/unified/binhir/binhir-decode.cpp
// to verify wire layout, alignment, SHA-256, UTF-8, single-ownership trees, and exact round-trip parity.
func verifyAndDecode(t *testing.T, data []byte) (schema.Response, uint64) {
	t.Helper()
	if len(data) < binhir.HeaderBytes {
		t.Fatalf("TSFGHIR2 too short: %d", len(data))
	}
	if string(data[0:8]) != binhir.Magic {
		t.Fatalf("bad magic: %q", string(data[0:8]))
	}
	maj := binary.LittleEndian.Uint16(data[8:10])
	minV := binary.LittleEndian.Uint16(data[10:12])
	secCount := binary.LittleEndian.Uint32(data[12:16])
	totalLen := binary.LittleEndian.Uint64(data[16:24])
	flags := binary.LittleEndian.Uint64(data[56:64])
	if maj != binhir.VersionMajor || minV != binhir.VersionMinor {
		t.Fatalf("bad version: %d.%d", maj, minV)
	}
	if totalLen != uint64(len(data)) {
		t.Fatalf("total_byte_len=%d != len=%d", totalLen, len(data))
	}
	actualHash := sha256.Sum256(data[binhir.HeaderBytes:])
	if !bytes.Equal(actualHash[:], data[24:56]) {
		t.Fatalf("payload_sha256 mismatch")
	}

	var secs [binhir.SectMaxID + 1]sectionView
	dirEnd := uint32(binhir.HeaderBytes) + secCount*binhir.SectionEntryBytes
	prevEnd := dirEnd
	for i := range secCount {
		pos := uint32(binhir.HeaderBytes) + i*binhir.SectionEntryBytes
		sid := binary.LittleEndian.Uint32(data[pos+0:])
		cnt := binary.LittleEndian.Uint32(data[pos+4:])
		off := binary.LittleEndian.Uint32(data[pos+8:])
		blen := binary.LittleEndian.Uint32(data[pos+12:])
		if sid == 0 || sid > binhir.SectMaxID {
			t.Fatalf("bad section id %d", sid)
		}
		if secs[sid].present {
			t.Fatalf("duplicate section id %d", sid)
		}
		if off&3 != 0 {
			t.Fatalf("section %d offset %d is not 4-byte aligned", sid, off)
		}
		if off < prevEnd || uint64(off)+uint64(blen) > uint64(len(data)) {
			t.Fatalf("section %d out of bounds/overlapping: off=%d len=%d prevEnd=%d total=%d", sid, off, blen, prevEnd, len(data))
		}
		prevEnd = off + blen
		secs[sid] = sectionView{present: true, itemCount: cnt, offset: off, byteLen: blen}
	}

	// Parse SECT_STRINGS and enforce deduplicated lexicographic ordering with id 0 == "".
	var strs []string
	if sv := secs[binhir.SectStrings]; sv.present {
		cnt := binary.LittleEndian.Uint32(data[sv.offset:])
		if cnt != sv.itemCount {
			t.Fatalf("SECT_STRINGS count mismatch: %d vs %d", cnt, sv.itemCount)
		}
		dataStart := sv.offset + 4 + (cnt+1)*4
		dataBytes := sv.byteLen - 4 - (cnt+1)*4
		prevOff := binary.LittleEndian.Uint32(data[sv.offset+4:])
		if prevOff != 0 {
			t.Fatalf("SECT_STRINGS offsets[0]=%d != 0", prevOff)
		}
		strs = make([]string, cnt)
		for i := range cnt {
			nextOff := binary.LittleEndian.Uint32(data[sv.offset+4+(i+1)*4:])
			if nextOff < prevOff || nextOff > dataBytes {
				t.Fatalf("SECT_STRINGS bad offset at %d: %d..%d (max %d)", i, prevOff, nextOff, dataBytes)
			}
			raw := data[dataStart+prevOff : dataStart+nextOff]
			if !utf8.Valid(raw) {
				t.Fatalf("SECT_STRINGS[%d] invalid UTF-8", i)
			}
			strs[i] = string(raw)
			if i == 0 && strs[i] != "" {
				t.Fatalf("SECT_STRINGS[0] must be empty, got %q", strs[i])
			}
			if i > 1 && strs[i] <= strs[i-1] {
				t.Fatalf("SECT_STRINGS not strictly sorted/deduplicated at %d: %q <= %q", i, strs[i], strs[i-1])
			}
			prevOff = nextOff
		}
		if prevOff != dataBytes {
			t.Fatalf("SECT_STRINGS trailing bytes: %d != %d", prevOff, dataBytes)
		}
	}

	u32 := func(sid uint32, idx uint32, recSize uint32, fieldOff uint32) uint32 {
		sv := secs[sid]
		if !sv.present || idx >= sv.itemCount {
			t.Fatalf("OOB read sect=%d idx=%d count=%d", sid, idx, sv.itemCount)
		}
		if sv.byteLen != sv.itemCount*recSize {
			t.Fatalf("sect=%d byteLen=%d != %d*%d", sid, sv.byteLen, sv.itemCount, recSize)
		}
		return binary.LittleEndian.Uint32(data[sv.offset+idx*recSize+fieldOff:])
	}
	i32 := func(sid, idx, recSize, fieldOff uint32) int {
		return int(int32(u32(sid, idx, recSize, fieldOff)))
	}
	getStr := func(id uint32) string {
		if int(id) >= len(strs) {
			t.Fatalf("str id %d OOB (%d)", id, len(strs))
		}
		return strs[id]
	}
	getSpan := func(id uint32) schema.Span {
		if id == binhir.InvalidID {
			return schema.Span{}
		}
		return schema.Span{
			File:      getStr(u32(binhir.SectSpans, id, binhir.SpanRecBytes, 0)),
			Start:     i32(binhir.SectSpans, id, binhir.SpanRecBytes, 4),
			End:       i32(binhir.SectSpans, id, binhir.SpanRecBytes, 8),
			StartLine: i32(binhir.SectSpans, id, binhir.SpanRecBytes, 12),
			StartCol:  i32(binhir.SectSpans, id, binhir.SpanRecBytes, 16),
			EndLine:   i32(binhir.SectSpans, id, binhir.SpanRecBytes, 20),
			EndCol:    i32(binhir.SectSpans, id, binhir.SpanRecBytes, 24),
		}
	}
	getStrSlice := func(first, count uint32) []string {
		if count == 0 {
			return nil
		}
		out := make([]string, count)
		for i := range count {
			out[i] = getStr(u32(binhir.SectStrRefs, first+i, 4, 0))
		}
		return out
	}
	getKvMap := func(first, count uint32) map[string]string {
		out := map[string]string{}
		for i := range count {
			k := getStr(u32(binhir.SectKvPairs, first+i, binhir.KvPairRecBytes, 0))
			v := getStr(u32(binhir.SectKvPairs, first+i, binhir.KvPairRecBytes, 4))
			out[k] = v
		}
		return out
	}

	usedExpr := make([]bool, secs[binhir.SectExprs].itemCount)
	usedStmt := make([]bool, secs[binhir.SectStmts].itemCount)

	var decodeExpr func(id uint32) *schema.Expr
	decodeExpr = func(id uint32) *schema.Expr {
		if id == binhir.InvalidID {
			return nil
		}
		if usedExpr[id] {
			t.Fatalf("aliased/cyclic expr id %d", id)
		}
		usedExpr[id] = true
		ef := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 32)
		cuFirst := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 40)
		cuCount := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 44)
		var cus []uint16
		if cuCount > 0 {
			sv := secs[binhir.SectCodeUnits]
			cus = make([]uint16, cuCount)
			for i := range cuCount {
				cus[i] = binary.LittleEndian.Uint16(data[sv.offset+(cuFirst+i)*2:])
			}
		}
		argsFirst := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 92)
		argsCount := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 96)
		var args []*schema.Expr
		if argsCount > 0 {
			args = make([]*schema.Expr, argsCount)
			for i := range argsCount {
				args[i] = decodeExpr(u32(binhir.SectExprRefs, argsFirst+i, 4, 0))
			}
		}
		propsFirst := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 100)
		propsCount := u32(binhir.SectExprs, id, binhir.ExprRecBytes, 104)
		var props []schema.ObjProp
		if propsCount > 0 {
			props = make([]schema.ObjProp, propsCount)
			for i := range propsCount {
				pf := u32(binhir.SectObjProps, propsFirst+i, binhir.ObjPropRecBytes, 8)
				props[i] = schema.ObjProp{
					Key:    getStr(u32(binhir.SectObjProps, propsFirst+i, binhir.ObjPropRecBytes, 0)),
					Value:  decodeExpr(u32(binhir.SectObjProps, propsFirst+i, binhir.ObjPropRecBytes, 4)),
					Spread: pf&binhir.ObjPropFlagSpread != 0,
				}
			}
		}
		return &schema.Expr{
			Kind:       getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 0)),
			Type:       getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 4)),
			Op:         getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 8)),
			Name:       getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 12)),
			Target:     getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 16)),
			IntVal:     getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 20)),
			FloatVal:   getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 24)),
			FloatBits:  getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 28)),
			BoolVal:    ef&binhir.ExprFlagBoolVal != 0,
			StrVal:     getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 36)),
			CodeUnits:  cus,
			EnvDepth:   i32(binhir.SectExprs, id, binhir.ExprRecBytes, 48),
			EnvSlot:    i32(binhir.SectExprs, id, binhir.ExprRecBytes, 52),
			FieldIndex: i32(binhir.SectExprs, id, binhir.ExprRecBytes, 56),
			VtableSlot: i32(binhir.SectExprs, id, binhir.ExprRecBytes, 60),
			OwnerType:  getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 64)),
			Left:       decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 68)),
			Right:      decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 72)),
			Cond:       decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 76)),
			Then:       decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 80)),
			Else:       decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 84)),
			Receiver:   decodeExpr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 88)),
			Args:       args,
			Props:      props,
			Prefix:     ef&binhir.ExprFlagPrefix != 0,
			Optional:   ef&binhir.ExprFlagOptional != 0,
			ConvKind:   getStr(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 108)),
			Span:       getSpan(u32(binhir.SectExprs, id, binhir.ExprRecBytes, 112)),
		}
	}

	var decodeStmtList func(first, count uint32) []schema.Stmt
	var decodeStmt func(id uint32) schema.Stmt
	decodeStmt = func(id uint32) schema.Stmt {
		if usedStmt[id] {
			t.Fatalf("aliased/cyclic stmt id %d", id)
		}
		usedStmt[id] = true
		sf := u32(binhir.SectStmts, id, binhir.StmtRecBytes, 12)
		captured := sf&binhir.StmtFlagCaptured != 0
		envSlot := i32(binhir.SectStmts, id, binhir.StmtRecBytes, 16)
		if !captured && envSlot == 0 {
			envSlot = -1
		}
		var initSt *schema.Stmt
		if initID := u32(binhir.SectStmts, id, binhir.StmtRecBytes, 28); initID != binhir.InvalidID {
			s := decodeStmt(initID)
			initSt = &s
		}
		cFirst := u32(binhir.SectStmts, id, binhir.StmtRecBytes, 64)
		cCount := u32(binhir.SectStmts, id, binhir.StmtRecBytes, 68)
		var cases []schema.SwitchCase
		if cCount > 0 {
			cases = make([]schema.SwitchCase, cCount)
			for i := range cCount {
				cases[i] = schema.SwitchCase{
					Test: decodeExpr(u32(binhir.SectSwitchCases, cFirst+i, binhir.SwitchCaseRecBytes, 0)),
					Body: decodeStmtList(
						u32(binhir.SectSwitchCases, cFirst+i, binhir.SwitchCaseRecBytes, 4),
						u32(binhir.SectSwitchCases, cFirst+i, binhir.SwitchCaseRecBytes, 8),
					),
					Span: getSpan(u32(binhir.SectSwitchCases, cFirst+i, binhir.SwitchCaseRecBytes, 12)),
				}
			}
		}
		return schema.Stmt{
			Kind:      getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 0)),
			Name:      getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 4)),
			Type:      getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 8)),
			Mutable:   sf&binhir.StmtFlagMutable != 0,
			Captured:  captured,
			EnvSlot:   envSlot,
			Label:     getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 20)),
			Expr:      decodeExpr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 24)),
			Init:      initSt,
			Cond:      decodeExpr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 32)),
			Update:    decodeExpr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 36)),
			Then:      decodeStmtList(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 40), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 44)),
			Else:      decodeStmtList(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 48), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 52)),
			Body:      decodeStmtList(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 56), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 60)),
			Cases:     cases,
			CatchVar:  getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 72)),
			CatchType: getStr(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 76)),
			HasCatch:  sf&binhir.StmtFlagHasCatch != 0,
			CatchBody: decodeStmtList(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 80), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 84)),
			Finally:   decodeStmtList(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 88), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 92)),
			IterVars:  getStrSlice(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 96), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 100)),
			IterTypes: getStrSlice(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 104), u32(binhir.SectStmts, id, binhir.StmtRecBytes, 108)),
			FreshEnv:  sf&binhir.StmtFlagFreshEnv != 0,
			Span:      getSpan(u32(binhir.SectStmts, id, binhir.StmtRecBytes, 112)),
		}
	}
	decodeStmtList = func(first, count uint32) []schema.Stmt {
		if count == 0 {
			return nil
		}
		out := make([]schema.Stmt, count)
		for i := range count {
			out[i] = decodeStmt(u32(binhir.SectStmtRefs, first+i, 4, 0))
		}
		return out
	}

	var diags []schema.Diagnostic
	for i := range secs[binhir.SectDiags].itemCount {
		diags = append(diags, schema.Diagnostic{
			Code:         getStr(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 0)),
			RuleID:       getStr(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 4)),
			Phase:        getStr(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 8)),
			Severity:     getStr(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 12)),
			Message:      getStr(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 16)),
			Span:         getSpan(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 20)),
			UpstreamCode: int32(u32(binhir.SectDiags, i, binhir.DiagRecBytes, 24)),
		})
	}
	if flags&binhir.FlagHasErrorDiags != 0 {
		return schema.Response{Status: "error", Diagnostics: diags}, flags
	}

	decodeFields := func(first, count uint32) []schema.Field {
		if count == 0 {
			return nil
		}
		out := make([]schema.Field, count)
		for i := range count {
			ff := u32(binhir.SectFields, first+i, binhir.FieldRecBytes, 12)
			out[i] = schema.Field{
				Name:       getStr(u32(binhir.SectFields, first+i, binhir.FieldRecBytes, 0)),
				Type:       getStr(u32(binhir.SectFields, first+i, binhir.FieldRecBytes, 4)),
				Index:      i32(binhir.SectFields, first+i, binhir.FieldRecBytes, 8),
				Readonly:   ff&binhir.FieldFlagReadonly != 0,
				Optional:   ff&binhir.FieldFlagOptional != 0,
				Static:     ff&binhir.FieldFlagStatic != 0,
				DefaultVal: decodeExpr(u32(binhir.SectFields, first+i, binhir.FieldRecBytes, 16)),
				Span:       getSpan(u32(binhir.SectFields, first+i, binhir.FieldRecBytes, 20)),
			}
		}
		return out
	}
	decodeParams := func(first, count uint32) []schema.Param {
		if count == 0 {
			return nil
		}
		out := make([]schema.Param, count)
		for i := range count {
			pf := u32(binhir.SectParams, first+i, binhir.ParamRecBytes, 8)
			captured := pf&binhir.ParamFlagCaptured != 0
			envSlot := i32(binhir.SectParams, first+i, binhir.ParamRecBytes, 12)
			if !captured && envSlot == 0 {
				envSlot = -1
			}
			out[i] = schema.Param{
				Name:       getStr(u32(binhir.SectParams, first+i, binhir.ParamRecBytes, 0)),
				Type:       getStr(u32(binhir.SectParams, first+i, binhir.ParamRecBytes, 4)),
				Optional:   pf&binhir.ParamFlagOptional != 0,
				Captured:   captured,
				EnvSlot:    envSlot,
				DefaultVal: decodeExpr(u32(binhir.SectParams, first+i, binhir.ParamRecBytes, 16)),
				Span:       getSpan(u32(binhir.SectParams, first+i, binhir.ParamRecBytes, 20)),
			}
		}
		return out
	}
	decodeCaptures := func(first, count uint32) []schema.Capture {
		if count == 0 {
			return nil
		}
		out := make([]schema.Capture, count)
		for i := range count {
			cf := u32(binhir.SectCaptures, first+i, binhir.CaptureRecBytes, 12)
			out[i] = schema.Capture{
				Name:      getStr(u32(binhir.SectCaptures, first+i, binhir.CaptureRecBytes, 0)),
				Type:      getStr(u32(binhir.SectCaptures, first+i, binhir.CaptureRecBytes, 4)),
				SlotIndex: i32(binhir.SectCaptures, first+i, binhir.CaptureRecBytes, 8),
				Mutable:   cf&binhir.CaptureFlagMutable != 0,
				Depth:     i32(binhir.SectCaptures, first+i, binhir.CaptureRecBytes, 16),
			}
		}
		return out
	}
	decodeFilters := func(first, count uint32) []schema.EcsFilterComponent {
		if count == 0 {
			return nil
		}
		out := make([]schema.EcsFilterComponent, count)
		for i := range count {
			out[i] = schema.EcsFilterComponent{
				Component:   getStr(u32(binhir.SectEcsFilters, first+i, binhir.EcsFilterRecBytes, 0)),
				ComponentID: getStr(u32(binhir.SectEcsFilters, first+i, binhir.EcsFilterRecBytes, 4)),
			}
		}
		return out
	}

	prog := &schema.Program{
		SchemaVersion:    getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 0)),
		Target:           getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 4)),
		RootFile:         getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 8)),
		InitOrder:        getStrSlice(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 12), u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 16)),
		Exports:          getKvMap(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 20), u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 24)),
		StaticSchemaKey:  getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 28)),
		StaticSchemaHash: getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 32)),
		AbiHash:          getStr(u32(binhir.SectProgram, 0, binhir.ProgramRecBytes, 36)),
		Diagnostics:      diags,
	}

	for i := range secs[binhir.SectModules].itemCount {
		prog.Modules = append(prog.Modules, schema.Module{
			Path:      getStr(u32(binhir.SectModules, i, binhir.ModuleRecBytes, 0)),
			Imports:   getStrSlice(u32(binhir.SectModules, i, binhir.ModuleRecBytes, 4), u32(binhir.SectModules, i, binhir.ModuleRecBytes, 8)),
			Exports:   getKvMap(u32(binhir.SectModules, i, binhir.ModuleRecBytes, 12), u32(binhir.SectModules, i, binhir.ModuleRecBytes, 16)),
			InitFnID:  getStr(u32(binhir.SectModules, i, binhir.ModuleRecBytes, 20)),
			GlobalIDs: getStrSlice(u32(binhir.SectModules, i, binhir.ModuleRecBytes, 24), u32(binhir.SectModules, i, binhir.ModuleRecBytes, 28)),
		})
	}
	for i := range secs[binhir.SectTypes].itemCount {
		tf := u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 32)
		mFirst := u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 52)
		mCount := u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 56)
		var methods []schema.MethodSlot
		for mi := range mCount {
			mf := u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 16)
			methods = append(methods, schema.MethodSlot{
				Name:       getStr(u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 0)),
				FunctionID: getStr(u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 4)),
				Kind:       getStr(u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 8)),
				VtableSlot: i32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 12),
				Override:   mf&binhir.MethodFlagOverride != 0,
				Optional:   mf&binhir.MethodFlagOptional != 0,
				ParamTypes: getStrSlice(u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 20), u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 24)),
				ReturnType: getStr(u32(binhir.SectMethods, mFirst+mi, binhir.MethodSlotRecBytes, 28)),
			})
		}
		prog.Types = append(prog.Types, schema.TypeDecl{
			ID:             getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 0)),
			Name:           getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 4)),
			Kind:           getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 8)),
			ModulePath:     getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 12)),
			NumericTypeID:  i32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 16),
			BaseClass:      getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 20)),
			Implements:     getStrSlice(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 24), u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 28)),
			IsAbi:          tf&binhir.TypeFlagIsAbi != 0,
			Fields:         decodeFields(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 36), u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 40)),
			StaticFields:   decodeFields(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 44), u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 48)),
			Methods:        methods,
			ConstructorID:  getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 60)),
			ImplementingID: getStrSlice(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 64), u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 68)),
			LayoutHash:     getStr(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 72)),
			Span:           getSpan(u32(binhir.SectTypes, i, binhir.TypeDeclRecBytes, 76)),
		})
	}
	for i := range secs[binhir.SectGlobals].itemCount {
		gf := u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 20)
		prog.Globals = append(prog.Globals, schema.Global{
			ID:         getStr(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 0)),
			Name:       getStr(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 4)),
			ModulePath: getStr(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 8)),
			SlotIndex:  i32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 12),
			Type:       getStr(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 16)),
			Mutable:    gf&binhir.GlobalFlagMutable != 0,
			Exported:   gf&binhir.GlobalFlagExported != 0,
			InitExpr:   decodeExpr(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 24)),
			Span:       getSpan(u32(binhir.SectGlobals, i, binhir.GlobalRecBytes, 28)),
		})
	}
	for i := range secs[binhir.SectFunctions].itemCount {
		ff := u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 24)
		var ecsSys *schema.EcsSystem
		if ecsID := u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 96); ecsID != binhir.InvalidID {
			aFirst := u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 12)
			aCount := u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 16)
			var accesses []schema.EcsQueryParam
			for ai := range aCount {
				accesses = append(accesses, schema.EcsQueryParam{
					ParamIndex:  i32(binhir.SectEcsAccesses, aFirst+ai, binhir.EcsQueryRecBytes, 0),
					Component:   getStr(u32(binhir.SectEcsAccesses, aFirst+ai, binhir.EcsQueryRecBytes, 4)),
					ComponentID: getStr(u32(binhir.SectEcsAccesses, aFirst+ai, binhir.EcsQueryRecBytes, 8)),
					Access:      getStr(u32(binhir.SectEcsAccesses, aFirst+ai, binhir.EcsQueryRecBytes, 12)),
				})
			}
			ecsSys = &schema.EcsSystem{
				Name:              getStr(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 0)),
				QueryParam:        getStr(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 4)),
				CommandParam:      getStr(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 8)),
				Accesses:          accesses,
				WithComponents:    decodeFilters(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 20), u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 24)),
				WithoutComponents: decodeFilters(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 28), u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 32)),
				ChangedComponents: decodeFilters(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 36), u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 40)),
				ScalarParam:       decodeParams(u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 44), u32(binhir.SectEcsSystems, ecsID, binhir.EcsSystemRecBytes, 48)),
			}
		}
		var gpuK *schema.GpuKernel
		if gpuID := u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 100); gpuID != binhir.InvalidID {
			bFirst := u32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 20)
			bCount := u32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 24)
			var bindings []schema.GpuBinding
			for bi := range bCount {
				bindings = append(bindings, schema.GpuBinding{
					ParamIndex:   i32(binhir.SectGpuBindings, bFirst+bi, binhir.GpuBindingRecBytes, 0),
					Name:         getStr(u32(binhir.SectGpuBindings, bFirst+bi, binhir.GpuBindingRecBytes, 4)),
					Binding:      i32(binhir.SectGpuBindings, bFirst+bi, binhir.GpuBindingRecBytes, 8),
					AddressSpace: getStr(u32(binhir.SectGpuBindings, bFirst+bi, binhir.GpuBindingRecBytes, 12)),
					ElementType:  getStr(u32(binhir.SectGpuBindings, bFirst+bi, binhir.GpuBindingRecBytes, 16)),
				})
			}
			sFirst := u32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 28)
			sCount := u32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 32)
			var shared []schema.GpuWorkgroupShared
			for si := range sCount {
				shared = append(shared, schema.GpuWorkgroupShared{
					Name:        getStr(u32(binhir.SectGpuShared, sFirst+si, binhir.GpuSharedRecBytes, 0)),
					ElementType: getStr(u32(binhir.SectGpuShared, sFirst+si, binhir.GpuSharedRecBytes, 4)),
					Count:       i32(binhir.SectGpuShared, sFirst+si, binhir.GpuSharedRecBytes, 8),
					ByteSize:    i32(binhir.SectGpuShared, sFirst+si, binhir.GpuSharedRecBytes, 12),
					Span:        getSpan(u32(binhir.SectGpuShared, sFirst+si, binhir.GpuSharedRecBytes, 16)),
				})
			}
			dx := i32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 8)
			dy := i32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 12)
			dz := i32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 16)
			var dims []int
			if dx != 0 || dy != 0 || dz != 0 {
				dims = []int{dx, dy, dz}
			}
			gpuK = &schema.GpuKernel{
				Name:             getStr(u32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 0)),
				WorkgroupSize:    i32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 4),
				WorkgroupDims:    dims,
				Bindings:         bindings,
				SharedBuffers:    shared,
				TotalSharedBytes: i32(binhir.SectGpuKernels, gpuID, binhir.GpuKernelRecBytes, 36),
			}
		}
		prog.Functions = append(prog.Functions, schema.Function{
			ID:                getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 0)),
			Name:              getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 4)),
			Kind:              getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 8)),
			ModulePath:        getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 12)),
			OwnerClass:        getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 16)),
			ParentFnID:        getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 20)),
			Exported:          ff&binhir.FnFlagExported != 0,
			IsAbi:             ff&binhir.FnFlagIsAbi != 0,
			Params:            decodeParams(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 28), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 32)),
			ReturnType:        getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 36)),
			Captures:          decodeCaptures(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 40), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 44)),
			NeedsEnv:          ff&binhir.FnFlagNeedsEnv != 0,
			OwnEnvSlots:       decodeCaptures(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 48), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 52)),
			Markers:           getStrSlice(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 56), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 60)),
			Effects:           getStrSlice(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 64), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 68)),
			DirectCalls:       getStrSlice(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 72), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 76)),
			SignatureKey:      getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 80)),
			SignatureHash:     getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 84)),
			EffectHash:        getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 88)),
			CaptureLayoutHash: getStr(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 92)),
			EcsSystem:         ecsSys,
			GpuKernel:         gpuK,
			Body:              decodeStmtList(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 104), u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 108)),
			Span:              getSpan(u32(binhir.SectFunctions, i, binhir.FunctionRecBytes, 112)),
		})
	}
	return schema.Response{Status: "ok", Program: prog, Diagnostics: diags}, flags
}

func normalizeEmptySlices(p *schema.Program) {
	if p == nil {
		return
	}
	if len(p.InitOrder) == 0 {
		p.InitOrder = nil
	}
	if len(p.Modules) == 0 {
		p.Modules = nil
	}
	for i := range p.Modules {
		if len(p.Modules[i].Imports) == 0 {
			p.Modules[i].Imports = nil
		}
		if len(p.Modules[i].GlobalIDs) == 0 {
			p.Modules[i].GlobalIDs = nil
		}
	}
	if len(p.Types) == 0 {
		p.Types = nil
	}
	if len(p.Globals) == 0 {
		p.Globals = nil
	}
	if len(p.Diagnostics) == 0 {
		p.Diagnostics = nil
	}
	for i := range p.Types {
		if len(p.Types[i].Fields) == 0 {
			p.Types[i].Fields = nil
		}
		if len(p.Types[i].StaticFields) == 0 {
			p.Types[i].StaticFields = nil
		}
		if len(p.Types[i].Methods) == 0 {
			p.Types[i].Methods = nil
		}
		if len(p.Types[i].Implements) == 0 {
			p.Types[i].Implements = nil
		}
		if len(p.Types[i].ImplementingID) == 0 {
			p.Types[i].ImplementingID = nil
		}
	}
	for i := range p.Functions {
		fn := &p.Functions[i]
		if len(fn.Params) == 0 {
			fn.Params = nil
		}
		if len(fn.Captures) == 0 {
			fn.Captures = nil
		}
		if len(fn.OwnEnvSlots) == 0 {
			fn.OwnEnvSlots = nil
		}
		if len(fn.Markers) == 0 {
			fn.Markers = nil
		}
		if len(fn.Effects) == 0 {
			fn.Effects = nil
		}
		if len(fn.DirectCalls) == 0 {
			fn.DirectCalls = nil
		}
		if len(fn.Body) == 0 {
			fn.Body = nil
		}
		for pi := range fn.Params {
			if !fn.Params[pi].Captured && fn.Params[pi].EnvSlot == 0 {
				fn.Params[pi].EnvSlot = -1
			}
		}
		if fn.EcsSystem != nil {
			for pi := range fn.EcsSystem.ScalarParam {
				if !fn.EcsSystem.ScalarParam[pi].Captured && fn.EcsSystem.ScalarParam[pi].EnvSlot == 0 {
					fn.EcsSystem.ScalarParam[pi].EnvSlot = -1
				}
			}
		}
		var normStmts func(ss []schema.Stmt)
		normStmts = func(ss []schema.Stmt) {
			for si := range ss {
				if !ss[si].Captured && ss[si].EnvSlot == 0 {
					ss[si].EnvSlot = -1
				}
				if ss[si].Init != nil {
					if !ss[si].Init.Captured && ss[si].Init.EnvSlot == 0 {
						ss[si].Init.EnvSlot = -1
					}
				}
				normStmts(ss[si].Then)
				normStmts(ss[si].Else)
				normStmts(ss[si].Body)
				normStmts(ss[si].CatchBody)
				normStmts(ss[si].Finally)
				for ci := range ss[si].Cases {
					normStmts(ss[si].Cases[ci].Body)
				}
			}
		}
		normStmts(fn.Body)
	}
}

func TestBinHirRoundTripComprehensiveFeaturesAndDeterminism(t *testing.T) {
	t.Parallel()
	src := `
@component
export class Position { x: f32 = 0; y: f32 = 0; }
@component
export class Velocity { vx: f32 = 0; vy: f32 = 0; }
@component
export class Frozen { tag: u8 = 1; }

@value
export class Pair {
  a: i32;
  b: f64;
  constructor(a: i32, b: f64) { this.a = a; this.b = b; }
}

export interface Runner {
  run(v: i32): i32;
}

export class FastRunner implements Runner {
  bias: i32;
  static count: i32 = 0;
  constructor(bias: i32) {
    this.bias = bias;
    FastRunner.count = FastRunner.count + 1;
  }
  run(v: i32): i32 {
    let acc: i32 = v + this.bias;
    switch (acc % 3) {
      case 0: acc = acc + 10; break;
      case 1: acc = acc + 20; break;
      default: acc = acc + 30; break;
    }
    return acc;
  }
}

@system
export function moveSys(
  q: Query<[Write<Position>, Read<Velocity>, Without<Frozen>, Changed<Velocity>]>,
  cmds: CommandBuffer,
  dt: f32
): void {
  for (const [pos, vel] of q) {
    pos.x = pos.x + vel.vx * dt;
    pos.y = pos.y + vel.vy * dt;
  }
}

@gpu_kernel({ workgroupSize: [16, 4, 1] })
export function reduceKernel(
  input: StorageReadBuffer<u32>,
  output: StorageBuffer<u32>
): void {
  const tile = declareWorkgroupShared<u32>(64);
  const lid = gpuLocalInvocationIndex();
  const gid = gpuGlobalInvocationIdX();
  if (gid < input.length) {
    tile[lid] = input[gid];
  } else {
    tile[lid] = 0;
  }
  gpuWorkgroupBarrier();
  if (lid === 0) {
    gpuAtomicAdd(output, 0, tile[0]);
  }
}

@no_alloc
export function mathScratch(x: f32): f32 {
  const v = vec3f(x, 2.0, 3.0);
  const w = vecAdd(v, vec3f(1.0, 1.0, 1.0));
  return withScratch<f32>((arena: ScratchArena): f32 => {
    const buf = arena.allocSpan<f32>(2);
    buf[0] = vecLength(w);
    buf[1] = 1.5;
    return buf[0] + buf[1];
  });
}

export function closureAndUnicode(seed: i32): i32 {
  let captured: i32 = seed;
  const inc = (d: i32): i32 => {
    captured = captured + d;
    return captured;
  };
  const label: string = "hi-\uD83D\uDE00-\uD800";
  let out: i32 = 0;
  try {
    const r: Runner = new FastRunner(inc(5));
    out = r.run(label.length);
  } catch (e) {
    out = -1;
  } finally {
    out = out + 1;
  }
  return out;
}
`
	resp := hir.CompileV1(t.Context(), schema.Request{
		RootFile: "/src/main.ts",
		Target:   "windows-x86_64-msvc",
		Files:    []schema.InputFile{{Path: "/src/main.ts", Content: src}},
	})
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("compile failed: %+v", resp.Diagnostics)
	}

	bin1, err := binhir.EncodeResponse(resp)
	if err != nil {
		t.Fatalf("EncodeResponse 1 failed: %v", err)
	}
	bin2, err := binhir.EncodeResponse(resp)
	if err != nil {
		t.Fatalf("EncodeResponse 2 failed: %v", err)
	}
	if !bytes.Equal(bin1, bin2) {
		t.Fatalf("TSFGHIR2 encoding is non-deterministic!")
	}

	decoded, flags := verifyAndDecode(t, bin1)
	if flags != 0 || decoded.Status != "ok" || decoded.Program == nil {
		t.Fatalf("unexpected decoded status=%s flags=%d", decoded.Status, flags)
	}
	normalizeEmptySlices(resp.Program)
	normalizeEmptySlices(decoded.Program)
	if !reflect.DeepEqual(resp.Program, decoded.Program) {
		// Pinpoint exact field mismatch if any.
		if !reflect.DeepEqual(resp.Program.Modules, decoded.Program.Modules) {
			t.Fatalf("Modules mismatch:\nwant=%+v\ngot=%+v", resp.Program.Modules, decoded.Program.Modules)
		}
		if !reflect.DeepEqual(resp.Program.Types, decoded.Program.Types) {
			t.Fatalf("Types mismatch:\nwant=%+v\ngot=%+v", resp.Program.Types, decoded.Program.Types)
		}
		if !reflect.DeepEqual(resp.Program.Globals, decoded.Program.Globals) {
			t.Fatalf("Globals mismatch:\nwant=%+v\ngot=%+v", resp.Program.Globals, decoded.Program.Globals)
		}
		if len(resp.Program.Functions) != len(decoded.Program.Functions) {
			t.Fatalf("Functions len mismatch: %d vs %d", len(resp.Program.Functions), len(decoded.Program.Functions))
		}
		for i := range resp.Program.Functions {
			if !reflect.DeepEqual(resp.Program.Functions[i], decoded.Program.Functions[i]) {
				t.Fatalf("Function[%d] (%s) mismatch:\nwant=%+v\ngot=%+v", i, resp.Program.Functions[i].ID, resp.Program.Functions[i], decoded.Program.Functions[i])
			}
		}
		t.Fatalf("Program mismatch:\nwant=%+v\ngot=%+v", resp.Program, decoded.Program)
	}
	t.Logf("TSFGHIR2 encoded %d bytes cleanly with 100%% lossless round-trip parity (functions=%d types=%d)",
		len(bin1), len(decoded.Program.Functions), len(decoded.Program.Types))
}

func TestBinHirErrorDiagnosticsEnvelope(t *testing.T) {
	t.Parallel()
	resp := hir.CompileV1(t.Context(), schema.Request{
		RootFile: "/src/bad.ts",
		Files:    []schema.InputFile{{Path: "/src/bad.ts", Content: "export function bad(x: any): i32 { return \"nope\"; }"}},
	})
	if resp.Status != "error" || len(resp.Diagnostics) == 0 {
		t.Fatalf("expected compile errors, got %+v", resp)
	}
	bin, err := binhir.EncodeResponse(resp)
	if err != nil {
		t.Fatalf("EncodeResponse error envelope failed: %v", err)
	}
	decoded, flags := verifyAndDecode(t, bin)
	if flags&binhir.FlagHasErrorDiags == 0 || decoded.Status != "error" {
		t.Fatalf("expected FlagHasErrorDiags, got flags=%d status=%s", flags, decoded.Status)
	}
	if !reflect.DeepEqual(resp.Diagnostics, decoded.Diagnostics) {
		t.Fatalf("Diagnostics mismatch:\nwant=%+v\ngot=%+v", resp.Diagnostics, decoded.Diagnostics)
	}
	if len(decoded.Diagnostics) == 0 || fmt.Sprint(decoded.Diagnostics[0].Code) == "" {
		t.Fatalf("empty diagnostic code")
	}
}

func TestBinHirDeclareFunctionAndGlobalExternMetadata(t *testing.T) {
	t.Parallel()
	resp := hir.CompileV1(t.Context(), schema.Request{
		RootFile: "/src/main.ts",
		Files: []schema.InputFile{
			{
				Path: "/src/main.ts",
				Content: `
declare function host_add(a: i32, b: i32): i32;
declare global {
  function host_mul(a: i32, b: i32): i32;
}
declare namespace host {
  function log_val(v: i32): void;
}
export function main(x: i32): i32 {
  const s = host_add(x, 2 as i32);
  const p = host_mul(s, 3 as i32);
  host.log_val(p);
  return p;
}
`,
			},
		},
	})
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok compile, got %+v", resp.Diagnostics)
	}
	bin, err := binhir.EncodeResponse(resp)
	if err != nil {
		t.Fatalf("EncodeResponse failed: %v", err)
	}
	decoded, _ := verifyAndDecode(t, bin)
	if decoded.Status != "ok" || decoded.Program == nil {
		t.Fatalf("unexpected decoded status: %+v", decoded)
	}
	normalizeEmptySlices(resp.Program)
	normalizeEmptySlices(decoded.Program)
	if !reflect.DeepEqual(resp.Program, decoded.Program) {
		t.Fatalf("round-trip mismatch for declare function extern calls:\nwant=%+v\ngot =%+v", resp.Program, decoded.Program)
	}
	var mainFn *schema.Function
	for i := range decoded.Program.Functions {
		if decoded.Program.Functions[i].ID == "fn:/src/main.ts:main" {
			mainFn = &decoded.Program.Functions[i]
			break
		}
	}
	if mainFn == nil {
		t.Fatalf("missing fn:/src/main.ts:main")
	}
	gotCalls := map[string]string{}
	schema.WalkStmts(mainFn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "call" {
			gotCalls[e.Name] = e.Target
		}
	})
	wantCalls := map[string]string{
		"host_add":     "extern:/src/main.ts:host_add",
		"host_mul":     "extern:/src/main.ts:host_mul",
		"host.log_val": "extern:/src/main.ts:host.log_val",
	}
	for name, target := range wantCalls {
		if gotCalls[name] != target {
			t.Fatalf("extern call %q: got target %q, want %q (all=%+v)", name, gotCalls[name], target, gotCalls)
		}
	}
}

func TestBinHirInterpretedMarkersAndWarningRoundTrip(t *testing.T) {
	if binhir.FunctionRecBytes != 116 {
		t.Fatalf("FunctionRecBytes must stay 116 for TSFGHIR2 wire compatibility, got %d", binhir.FunctionRecBytes)
	}

	// 1. Round-trip bare @interpreted, call-form @interpreted({ allowInHotLoop: true }),
	//    static & instance methods, and warning diagnostic (TSFG-WARN-HOT-TIER-CROSSING) with status="ok".
	src := `
@component
class Pos { x: f32 = 0.0 as f32; }

@interpreted
export function vmBare(x: f32): f32 { return x + (1.0 as f32); }

@interpreted({ reason: "hotfix", allowInHotLoop: true })
export function vmAllowHot(x: f32): f32 { return x * (2.0 as f32); }

class Rules {
  @interpreted({ reason: "dialogue" })
  static step(x: i32): i32 { return x + (1 as i32); }
  @interpreted({ allowInHotLoop: true })
  run(x: i32): i32 { return x + (2 as i32); }
}

@system
export function hotSys(q: Query<[Write<Pos>]>, dt: f32): void {
  for (const [p] of q) {
    p.x = p.x + vmBare(dt) + vmAllowHot(dt);
  }
}

export function touch(r: Rules): i32 {
  return Rules.step(1 as i32) + r.run(2 as i32);
}
`
	resp := hir.CompileV1(t.Context(), schema.Request{
		RootFile: "/src/main.ts",
		Files:    []schema.InputFile{{Path: "/src/main.ts", Content: src}},
	})
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected status=ok with warning, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}
	if len(resp.Diagnostics) != 1 || resp.Diagnostics[0].Code != "TSFG-WARN-HOT-TIER-CROSSING" || resp.Diagnostics[0].Severity != "warning" {
		t.Fatalf("expected single TSFG-WARN-HOT-TIER-CROSSING warning, got %+v", resp.Diagnostics)
	}

	bin, err := binhir.EncodeResponse(resp)
	if err != nil {
		t.Fatalf("EncodeResponse failed: %v", err)
	}
	decoded, flags := verifyAndDecode(t, bin)
	if flags&binhir.FlagHasErrorDiags != 0 {
		t.Fatalf("warning-only response must not set FlagHasErrorDiags (flags=%#x)", flags)
	}
	if decoded.Status != "ok" || decoded.Program == nil {
		t.Fatalf("expected decoded ok program, got %+v", decoded)
	}
	if !reflect.DeepEqual(resp.Diagnostics, decoded.Diagnostics) {
		t.Fatalf("warning diagnostics round-trip mismatch:\nwant=%+v\ngot =%+v", resp.Diagnostics, decoded.Diagnostics)
	}
	normalizeEmptySlices(resp.Program)
	normalizeEmptySlices(decoded.Program)
	if !reflect.DeepEqual(resp.Program, decoded.Program) {
		t.Fatalf("program round-trip mismatch:\nwant=%+v\ngot =%+v", resp.Program, decoded.Program)
	}

	markersByName := map[string][]string{}
	for _, fn := range decoded.Program.Functions {
		markersByName[fn.Name] = fn.Markers
	}
	wantMarkers := map[string][]string{
		"vmBare":     {"interpreted"},
		"vmAllowHot": {"interpreted", "interpreted:allow_hot_loop"},
		"Rules#step": {"interpreted"},
		"Rules#run":  {"interpreted", "interpreted:allow_hot_loop"},
	}
	for name, want := range wantMarkers {
		if !reflect.DeepEqual(markersByName[name], want) {
			t.Errorf("decoded %q markers = %v, want %v", name, markersByName[name], want)
		}
	}

	// 2. Round-trip TSFG-ERR-CONFLICTING-TIER error response (FlagHasErrorDiags == 1).
	errResp := hir.CompileV1(t.Context(), schema.Request{
		RootFile: "/src/bad.ts",
		Files: []schema.InputFile{{
			Path: "/src/bad.ts",
			Content: `@gpu_kernel
@interpreted
export function conflict(out: StorageBuffer<f32>): void {
  const i = gpuGlobalInvocationIdX();
  out[i] = 1.0 as f32;
}`,
		}},
	})
	if errResp.Status != "error" {
		t.Fatalf("expected error status for @gpu_kernel + @interpreted, got %+v", errResp)
	}
	errBin, err := binhir.EncodeResponse(errResp)
	if err != nil {
		t.Fatalf("EncodeResponse(error) failed: %v", err)
	}
	decErr, errFlags := verifyAndDecode(t, errBin)
	if errFlags&binhir.FlagHasErrorDiags == 0 || decErr.Status != "error" {
		t.Fatalf("expected FlagHasErrorDiags set on conflicting-tier error, flags=%#x resp=%+v", errFlags, decErr)
	}
	if len(decErr.Diagnostics) == 0 || decErr.Diagnostics[0].Code != "TSFG-ERR-CONFLICTING-TIER" {
		t.Fatalf("expected TSFG-ERR-CONFLICTING-TIER after binary round-trip, got %+v", decErr.Diagnostics)
	}
}
