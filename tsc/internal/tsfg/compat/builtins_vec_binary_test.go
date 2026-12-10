// SPDX-License-Identifier: Apache-2.0
package compat

import (
	"reflect"
	"testing"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

type stubCompatHost struct {
	diags []schema.Diagnostic
	types []*schema.TypeDecl
}

func (h *stubCompatHost) Types() []*schema.TypeDecl { return h.types }
func (h *stubCompatHost) AddError(code, ruleID, phase, msg string, _ *ast.SourceFile, _ *ast.Node) {
	h.diags = append(h.diags, schema.Diagnostic{Code: code, RuleID: ruleID, Phase: phase, Message: msg})
}
func (h *stubCompatHost) AppendDiag(d schema.Diagnostic)         { h.diags = append(h.diags, d) }
func (h *stubCompatHost) DiagCount() int                         { return len(h.diags) }
func (h *stubCompatHost) DiagBufferFullForFile(_ string) bool    { return false }
func (h *stubCompatHost) EnsureTypePopulated(_ *schema.TypeDecl) {}
func (h *stubCompatHost) EnsureFunctionReturnType(hf *schema.Function) string {
	if hf == nil {
		return ""
	}
	return hf.ReturnType
}
func (h *stubCompatHost) EmptyObjectTypeID() string                                     { return "struct_lit:000000000000" }
func (h *stubCompatHost) FindMethod(_ *schema.TypeDecl, _, _ string) *schema.MethodSlot { return nil }
func (h *stubCompatHost) ResolveMemberField(_, _ string) (string, int)                  { return "", -1 }
func (h *stubCompatHost) ResolveMethodSlotSig(m schema.MethodSlot) ([]string, string) {
	return m.ParamTypes, m.ReturnType
}
func (h *stubCompatHost) ResolveSymbol(sym *ast.Symbol) *ast.Symbol                      { return sym }
func (h *stubCompatHost) ResolveTypeNode(_ *ast.Node, _ map[string]string, _ int) string { return "" }
func (h *stubCompatHost) HasValueOrComponentDecorator(_ *ast.Node) bool                  { return false }
func (h *stubCompatHost) InferGenericMethodBodyReturn(_ *ast.SourceFile, _ string, _ map[string]string, _ []*ast.Node, _ []string, _ *ast.Node) string {
	return ""
}
func (h *stubCompatHost) RunSpeculative(fn func()) (bool, []schema.Diagnostic) {
	before := len(h.diags)
	fn()
	if len(h.diags) == before {
		return false, nil
	}
	captured := append([]schema.Diagnostic(nil), h.diags[before:]...)
	h.diags = h.diags[:before]
	return true, captured
}

func newTestCompatChecker(extraTypes ...*schema.TypeDecl) (*Checker, *stubCompatHost) {
	host := &stubCompatHost{types: extraTypes}
	typeByID := map[string]*schema.TypeDecl{}
	for _, td := range extraTypes {
		typeByID[td.ID] = td
	}
	chk := NewChecker(host, Config{
		TypeByID: typeByID,
	})
	return chk, host
}

func TestVecScratchBinaryBuiltinMembers(t *testing.T) {
	t.Parallel()
	if ty, ro, ok := ResolveBuiltinField("Vec3f", "z"); !ok || !ro || ty != "f32" {
		t.Fatalf("Vec3f.z = (%q, %v, %v)", ty, ro, ok)
	}
	if _, _, ok := ResolveBuiltinField("Vec2f", "z"); ok {
		t.Fatalf("Vec2f.z should not exist")
	}
	if ty, ro, ok := ResolveBuiltinField("Mat4f", "c3"); !ok || !ro || ty != "Vec4f" {
		t.Fatalf("Mat4f.c3 = (%q, %v, %v)", ty, ro, ok)
	}
	if ty, ro, ok := ResolveBuiltinField("ScratchSpan<f32>", "length"); !ok || !ro || ty != "u32" {
		t.Fatalf("ScratchSpan.length = (%q, %v, %v)", ty, ro, ok)
	}
	if ty, ro, ok := ResolveBuiltinField("ByteReader", "remaining"); !ok || !ro || ty != "u32" {
		t.Fatalf("ByteReader.remaining = (%q, %v, %v)", ty, ro, ok)
	}
	if ps, rt, ok := ResolveBuiltinMethod("ByteReader", "readI32LE"); !ok || len(ps) != 0 || rt != "i32" {
		t.Fatalf("ByteReader.readI32LE = (%v, %q, %v)", ps, rt, ok)
	}
	if ps, rt, ok := ResolveBuiltinMethod("ByteWriter", "writeF64BE"); !ok || !reflect.DeepEqual(ps, []string{"f64"}) || rt != "void" {
		t.Fatalf("ByteWriter.writeF64BE = (%v, %q, %v)", ps, rt, ok)
	}
	if _, _, ok := ResolveBuiltinMethod("ByteReader", "writeU8"); ok {
		t.Fatalf("ByteReader.writeU8 should not exist")
	}
	if ty, ro, ok := ResolveBuiltinField("WorkgroupShared<u32>", "length"); !ok || !ro || ty != "u32" {
		t.Fatalf("WorkgroupShared.length = (%q, %v, %v)", ty, ro, ok)
	}
	if _, rt, ok := ResolveBuiltinMethod("CommandBuffer", "spawn"); !ok || rt != "Handle<unknown>" {
		t.Fatalf("CommandBuffer.spawn = (%q, %v)", rt, ok)
	}
	if ps, rt, ok := ResolveBuiltinMethod("CommandBuffer", "despawn"); !ok || !reflect.DeepEqual(ps, []string{"Handle<unknown>"}) || rt != "void" {
		t.Fatalf("CommandBuffer.despawn = (%v, %q, %v)", ps, rt, ok)
	}
}

func TestVecScratchBinaryAssignabilityAndCasts(t *testing.T) {
	t.Parallel()
	plainVecLike := &schema.TypeDecl{
		ID:   "struct_lit:111111111111",
		Name: "{ x: f32; y: f32; z: f32 }",
		Kind: "struct_lit",
		Fields: []schema.Field{
			{Name: "x", Type: "f32", Readonly: true},
			{Name: "y", Type: "f32", Readonly: true},
			{Name: "z", Type: "f32", Readonly: true},
		},
	}
	mutableVecLike := &schema.TypeDecl{
		ID:   "struct_lit:222222222222",
		Name: "{ x: f32; y: f32 }",
		Kind: "struct_lit",
		Fields: []schema.Field{
			{Name: "x", Type: "f32", Readonly: false},
			{Name: "y", Type: "f32", Readonly: false},
		},
	}

	cases := []struct {
		name     string
		expected string
		actual   string
		wantCode string
	}{
		{"vec3_same", "Vec3f", "Vec3f", ""},
		{"vec4_to_quat_rejected", "Quatf", "Vec4f", "r01-d-scalar-type"},
		{"quat_to_vec4_rejected", "Vec4f", "Quatf", "r01-d-scalar-type"},
		{"vec2_to_vec3_rejected", "Vec3f", "Vec2f", "r01-d-scalar-type"},
		{"plain_obj_to_vec3_rejected", "Vec3f", plainVecLike.ID, "r01-d-scalar-type"},
		{"vec3_to_readonly_struct_ok", plainVecLike.ID, "Vec3f", ""},
		{"vec3_to_mutable_struct_rejected", mutableVecLike.ID, "Vec3f", "r01-d-scalar-type"},
		{"scratch_to_read_scratch_ok", "ReadScratchSpan<f32>", "ScratchSpan<f32>", ""},
		{"read_scratch_to_scratch_rejected", "ScratchSpan<f32>", "ReadScratchSpan<f32>", "r01-span-readonly"},
		{"scratch_to_gc_span_rejected", "Span<u8>", "ScratchSpan<u8>", "r03-scratch-escape"},
		{"scratch_to_gc_readspan_rejected", "ReadSpan<u8>", "ScratchSpan<u8>", "r03-scratch-escape"},
		{"gc_span_to_scratch_rejected", "ScratchSpan<u8>", "Span<u8>", "r01-d-scalar-type"},
		{"scratch_to_unknown_rejected", "unknown", "ScratchSpan<u8>", "r03-scratch-escape"},
		{"arena_to_unknown_rejected", "unknown", "ScratchArena", "r03-scratch-escape"},
		{"scratch_u8_to_byte_reader_param_ok", "ReadScratchSpan<u8>|ReadSpan<u8>", "ScratchSpan<u8>", ""},
		{"span_u8_to_byte_reader_param_ok", "ReadScratchSpan<u8>|ReadSpan<u8>", "Span<u8>", ""},
		{"read_scratch_to_byte_writer_param_readonly", "ScratchSpan<u8>|Span<u8>", "ReadScratchSpan<u8>", "r01-span-readonly"},
		{"read_span_to_byte_writer_param_readonly", "ScratchSpan<u8>|Span<u8>", "ReadSpan<u8>", "r01-span-readonly"},
		{"byte_reader_to_unknown_rejected", "unknown", "ByteReader", "r01-span-escape"},
		{"byte_writer_to_unknown_rejected", "unknown", "ByteWriter", "r01-span-escape"},
		{"byte_reader_to_writer_rejected", "ByteWriter", "ByteReader", "r01-span-readonly"},
		{"byte_writer_to_reader_rejected", "ByteReader", "ByteWriter", "r01-d-scalar-type"},
		{"byte_reader_to_readspan_rejected", "ReadSpan<u8>", "ByteReader", "r01-d-scalar-type"},
		{"scratch_elem_mismatch", "ScratchSpan<f32>", "ScratchSpan<i32>", "r01-d-scalar-type"},
		{"cmdbuf_same_ok", "CommandBuffer", "CommandBuffer", ""},
		{"cmdbuf_to_unknown_rejected", "unknown", "CommandBuffer", "r10-cmdbuf-escape"},
		{"plain_to_cmdbuf_rejected", "CommandBuffer", plainVecLike.ID, "r01-d-scalar-type"},
		{"shared_same_ok", "WorkgroupShared<u32>", "WorkgroupShared<u32>", ""},
		{"shared_elem_invariant_rejected", "WorkgroupShared<f32>", "WorkgroupShared<u32>", "r01-d-scalar-type"},
		{"shared_to_storage_rejected", "StorageBuffer<u32>", "WorkgroupShared<u32>", "r11-gpu-illegal-effect"},
		{"shared_to_unknown_rejected", "unknown", "WorkgroupShared<u32>", "r11-gpu-illegal-effect"},
		{"shared_to_atomic_union_ok", "StorageBuffer<u32>|WorkgroupShared<u32>", "WorkgroupShared<u32>", ""},
		{"storage_to_shared_rejected", "WorkgroupShared<u32>", "StorageBuffer<u32>", "r01-d-scalar-type"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chk, host := newTestCompatChecker(plainVecLike, mutableVecLike)
			chk.CheckScalarCompat(tc.expected, tc.actual, nil, nil)
			if tc.wantCode == "" {
				if len(host.diags) != 0 {
					t.Fatalf("expected no diagnostics, got %+v", host.diags)
				}
				return
			}
			if len(host.diags) == 0 || host.diags[0].Code != tc.wantCode {
				t.Fatalf("expected diagnostic %q, got %+v", tc.wantCode, host.diags)
			}
		})
	}

	// Verify `as` cast checks
	chk, host := newTestCompatChecker(plainVecLike)
	chk.CheckAsNonScalarCast("unknown", "ScratchSpan<u8>", nil, nil)
	if len(host.diags) == 0 || host.diags[0].Code != "r03-scratch-escape" {
		t.Fatalf("expected r03-scratch-escape for ScratchSpan as unknown, got %+v", host.diags)
	}
	host.diags = nil
	chk.CheckAsNonScalarCast("Quatf", "Vec4f", nil, nil)
	if len(host.diags) == 0 || host.diags[0].Code != "r01-d-scalar-type" {
		t.Fatalf("expected r01-d-scalar-type for Vec4f as Quatf, got %+v", host.diags)
	}
	host.diags = nil
	chk.CheckAsNonScalarCast("ScratchSpan<u8>", "ReadScratchSpan<u8>", nil, nil)
	if len(host.diags) == 0 || host.diags[0].Code != "r01-span-readonly" {
		t.Fatalf("expected r01-span-readonly for ReadScratchSpan as ScratchSpan, got %+v", host.diags)
	}
	host.diags = nil
	chk.CheckAsNonScalarCast("unknown", "CommandBuffer", nil, nil)
	if len(host.diags) == 0 || host.diags[0].Code != "r10-cmdbuf-escape" {
		t.Fatalf("expected r10-cmdbuf-escape for CommandBuffer as unknown, got %+v", host.diags)
	}
	host.diags = nil
	chk.CheckAsNonScalarCast("unknown", "WorkgroupShared<u32>", nil, nil)
	if len(host.diags) == 0 || host.diags[0].Code != "r11-gpu-illegal-effect" {
		t.Fatalf("expected r11-gpu-illegal-effect for WorkgroupShared as unknown, got %+v", host.diags)
	}
}
