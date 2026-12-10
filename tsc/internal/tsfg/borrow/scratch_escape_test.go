// SPDX-License-Identifier: Apache-2.0
package borrow

import (
	"testing"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

type stubBorrowHost struct {
	types   []*schema.TypeDecl
	fns     []*schema.Function
	globals []*schema.Global
	diags   []schema.Diagnostic
}

func (h *stubBorrowHost) Types() []*schema.TypeDecl                           { return h.types }
func (h *stubBorrowHost) Functions() []*schema.Function                       { return h.fns }
func (h *stubBorrowHost) Globals() []*schema.Global                           { return h.globals }
func (h *stubBorrowHost) EnsureTypePopulated(_ *schema.TypeDecl)              {}
func (h *stubBorrowHost) IsSubclassOf(_, _ *schema.TypeDecl) bool             { return false }
func (h *stubBorrowHost) TypeStructurallyHasShape(_, _ *schema.TypeDecl) bool { return false }
func (h *stubBorrowHost) ExtractCallableArms(_ string) ([]schema.CallableArm, bool, bool, bool) {
	return nil, false, false, false
}
func (h *stubBorrowHost) FindMethod(_ *schema.TypeDecl, _, _ string) *schema.MethodSlot { return nil }
func (h *stubBorrowHost) ResolveMethodSlotSig(m schema.MethodSlot) ([]string, string) {
	return m.ParamTypes, m.ReturnType
}
func (h *stubBorrowHost) AmbientFuncSignature(_ *ast.Node) (string, string, string) {
	return "", "", ""
}
func (h *stubBorrowHost) AppendDiag(d schema.Diagnostic) { h.diags = append(h.diags, d) }
func (h *stubBorrowHost) DiagCount() int                 { return len(h.diags) }

func runBorrowCheck(fns []*schema.Function, tds []*schema.TypeDecl, globals []*schema.Global) []schema.Diagnostic {
	host := &stubBorrowHost{types: tds, fns: fns, globals: globals}
	typeByID := map[string]*schema.TypeDecl{}
	for _, td := range tds {
		typeByID[td.ID] = td
	}
	fnByID := map[string]*schema.Function{}
	for _, fn := range fns {
		fnByID[fn.ID] = fn
	}
	globalByID := map[string]*schema.Global{}
	for _, g := range globals {
		globalByID[g.ID] = g
	}
	chk := NewChecker(host, Config{
		TypeByID:   typeByID,
		FnByID:     fnByID,
		GlobalByID: globalByID,
	})
	chk.CheckSpanBorrowSafety()
	return host.diags
}

func hasDiagCode(diags []schema.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func sp(line int) schema.Span {
	return schema.Span{File: "/test.ts", Start: line * 10, End: line*10 + 5, StartLine: line, EndLine: line}
}

func TestScratchManagedElemValidation(t *testing.T) {
	t.Parallel()
	// Valid scalar ScratchSpan<f32>
	okFn := &schema.Function{
		ID:         "fn:/test.ts:ok",
		Name:       "ok",
		ModulePath: "/test.ts",
		ReturnType: "f32",
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "__scratch_res_1",
				Type: "f32",
				Expr: &schema.Expr{Kind: "float_lit", Type: "f32", FloatVal: "0", Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "f32",
				Span:  sp(2),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<f32>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<f32>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(3)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(3)}},
							Span:     sp(3),
						},
						Span: sp(3),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:  "assign",
							Op:    "=",
							Type:  "f32",
							Left:  &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "f32", Span: sp(4)},
							Right: &schema.Expr{Kind: "elem_get", Type: "f32", Receiver: &schema.Expr{Kind: "local", Name: "s", Type: "ScratchSpan<f32>", Span: sp(4)}, Args: []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "0", Span: sp(4)}}, Span: sp(4)},
							Span:  sp(4),
						},
						Span: sp(4),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(4)},
				},
			},
			{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "f32", Span: sp(5)}, Span: sp(5)},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{okFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for valid scalar ScratchSpan<f32>, got %+v", diags)
	}

	// Managed string element rejected with r01-scratch-managed-elem
	badFn := &schema.Function{
		ID:         "fn:/test.ts:bad",
		Name:       "bad",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(1),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<string>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<string>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(2)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(2)}},
							Span:     sp(2),
						},
						Span: sp(2),
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{badFn}, nil, nil); !hasDiagCode(diags, "r01-scratch-managed-elem") {
		t.Fatalf("expected r01-scratch-managed-elem for ScratchSpan<string>, got %+v", diags)
	}
}

func TestScratchEscapeVectors(t *testing.T) {
	t.Parallel()
	// 1. Return from withScratch (__scratch_res_1 at depth 0 assigned scratch span from depth 1)
	retEscapeFn := &schema.Function{
		ID:         "fn:/test.ts:retEscape",
		Name:       "retEscape",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{Kind: "var", Name: "__scratch_res_1", Type: "ScratchSpan<f32>", Span: sp(1)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "ScratchSpan<f32>",
				Span:  sp(2),
				Body: []schema.Stmt{
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign",
							Op:   "=",
							Type: "ScratchSpan<f32>",
							Left: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "ScratchSpan<f32>", Span: sp(3)},
							Right: &schema.Expr{
								Kind:     "scratch_op",
								Op:       "alloc_span",
								Type:     "ScratchSpan<f32>",
								Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(3)},
								Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(3)}},
								Span:     sp(3),
							},
							Span: sp(3),
						},
						Span: sp(3),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(3)},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{retEscapeFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for withScratch return, got %+v", diags)
	}

	// 2. Nested LIFO escape: inner withScratch allocates via outerArena and assigns to depth-1 var
	nestedLifoFn := &schema.Function{
		ID:         "fn:/test.ts:nestedLifo",
		Name:       "nestedLifo",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind:  "scratch_scope",
				Name:  "outer",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(1),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "outerSpan",
						Type: "ScratchSpan<f32>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<f32>",
							Receiver: &schema.Expr{Kind: "local", Name: "outer", Type: "ScratchArena", Span: sp(2)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "2", Span: sp(2)}},
							Span:     sp(2),
						},
						Span: sp(2),
					},
					{
						Kind:  "scratch_scope",
						Name:  "inner",
						Label: "__scratch_scope_2",
						Type:  "void",
						Span:  sp(3),
						Body: []schema.Stmt{
							{
								Kind: "expr",
								Expr: &schema.Expr{
									Kind: "assign",
									Op:   "=",
									Type: "ScratchSpan<f32>",
									Left: &schema.Expr{Kind: "local", Name: "outerSpan", Type: "ScratchSpan<f32>", Span: sp(4)},
									Right: &schema.Expr{
										Kind:     "scratch_op",
										Op:       "alloc_span",
										Type:     "ScratchSpan<f32>",
										Receiver: &schema.Expr{Kind: "local", Name: "outer", Type: "ScratchArena", Span: sp(4)},
										Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(4)}},
										Span:     sp(4),
									},
									Span: sp(4),
								},
								Span: sp(4),
							},
						},
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{nestedLifoFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for nested LIFO outerArena escape, got %+v", diags)
	}

	// 3. Escaping closure capturing ScratchSpan
	closureFn := &schema.Function{
		ID:         "fn:/test.ts:cl",
		Name:       "cl",
		ModulePath: "/test.ts",
		Kind:       "closure",
		ReturnType: "f32",
		Captures:   []schema.Capture{{Name: "s", Type: "ScratchSpan<f32>"}},
		Body: []schema.Stmt{
			{Kind: "return", Expr: &schema.Expr{Kind: "float_lit", Type: "f32", FloatVal: "0", Span: sp(10)}, Span: sp(10)},
		},
	}
	outerClosureFn := &schema.Function{
		ID:         "fn:/test.ts:closureEscape",
		Name:       "closureEscape",
		ModulePath: "/test.ts",
		ReturnType: "fn()->f32",
		Body: []schema.Stmt{
			{Kind: "var", Name: "__scratch_res_1", Type: "fn()->f32", Span: sp(1)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "fn()->f32",
				Span:  sp(2),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<f32>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<f32>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(3)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(3)}},
							Span:     sp(3),
						},
						Span: sp(3),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:  "assign",
							Op:    "=",
							Type:  "fn()->f32",
							Left:  &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "fn()->f32", Span: sp(4)},
							Right: &schema.Expr{Kind: "closure", Target: "fn:/test.ts:cl", Type: "fn()->f32", Span: sp(4)},
							Span:  sp(4),
						},
						Span: sp(4),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(4)},
				},
			},
			{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "fn()->f32", Span: sp(5)}, Span: sp(5)},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{outerClosureFn, closureFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for escaping closure capturing ScratchSpan, got %+v", diags)
	}

	// 4. Scratch-backed ByteReader escaping withScratch
	bvEscapeFn := &schema.Function{
		ID:         "fn:/test.ts:bvEscape",
		Name:       "bvEscape",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{Kind: "var", Name: "leaked", Type: "ByteReader|undefined", Span: sp(1)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(2),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(3)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "8", Span: sp(3)}},
							Span:     sp(3),
						},
						Span: sp(3),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign",
							Op:   "=",
							Type: "ByteReader",
							Left: &schema.Expr{Kind: "local", Name: "leaked", Type: "ByteReader|undefined", Span: sp(4)},
							Right: &schema.Expr{
								Kind:     "byte_op",
								Op:       "reader_new",
								Type:     "ByteReader",
								Receiver: &schema.Expr{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(4)},
								Span:     sp(4),
							},
							Span: sp(4),
						},
						Span: sp(4),
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{bvEscapeFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for scratch-backed ByteReader escaping withScratch, got %+v", diags)
	}
}

func TestByteViewActiveBorrowConflicts(t *testing.T) {
	t.Parallel()
	// 1. Sequential ByteWriter then ByteReader on same ScratchSpan<u8>: VALID
	seqFn := &schema.Function{
		ID:         "fn:/test.ts:seqCodec",
		Name:       "seqCodec",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Params:     []schema.Param{{Name: "buf", Type: "Span<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "w",
				Type: "ByteWriter",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writer_new", Type: "ByteWriter", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writeU32LE", Type: "void", Receiver: &schema.Expr{Kind: "local", Name: "w", Type: "ByteWriter", Span: sp(2)}, Args: []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "42", Span: sp(2)}}, Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "var",
				Name: "r",
				Type: "ByteReader",
				Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(3)}, Span: sp(3)},
				Span: sp(3),
			},
			{
				Kind: "return",
				Expr: &schema.Expr{Kind: "byte_op", Op: "readU32LE", Type: "u32", Receiver: &schema.Expr{Kind: "local", Name: "r", Type: "ByteReader", Span: sp(4)}, Span: sp(4)},
				Span: sp(4),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{seqFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for sequential ByteWriter -> ByteReader, got %+v", diags)
	}

	// 2. Overlapping ByteWriter + ByteReader on same Span<u8>: CONFLICT
	overlapFn := &schema.Function{
		ID:         "fn:/test.ts:overlapCodec",
		Name:       "overlapCodec",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Params:     []schema.Param{{Name: "buf", Type: "Span<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "w",
				Type: "ByteWriter",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writer_new", Type: "ByteWriter", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "var",
				Name: "r",
				Type: "ByteReader",
				Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(2)}, Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writeU32LE", Type: "void", Receiver: &schema.Expr{Kind: "local", Name: "w", Type: "ByteWriter", Span: sp(3)}, Args: []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "42", Span: sp(3)}}, Span: sp(3)},
				Span: sp(3),
			},
			{
				Kind: "return",
				Expr: &schema.Expr{Kind: "byte_op", Op: "readU32LE", Type: "u32", Receiver: &schema.Expr{Kind: "local", Name: "r", Type: "ByteReader", Span: sp(4)}, Span: sp(4)},
				Span: sp(4),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{overlapFn}, nil, nil); !hasDiagCode(diags, "r01-span-borrow-conflict") {
		t.Fatalf("expected r01-span-borrow-conflict for overlapping ByteWriter + ByteReader, got %+v", diags)
	}

	// 3. Two concurrent ByteReaders on same ReadSpan<u8>: VALID
	multiReadFn := &schema.Function{
		ID:         "fn:/test.ts:multiRead",
		Name:       "multiRead",
		ModulePath: "/test.ts",
		ReturnType: "u8",
		Params:     []schema.Param{{Name: "buf", Type: "ReadSpan<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "r1",
				Type: "ByteReader",
				Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "ReadSpan<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "var",
				Name: "r2",
				Type: "ByteReader",
				Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "ReadSpan<u8>", Span: sp(2)}, Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{Kind: "byte_op", Op: "readU8", Type: "u8", Receiver: &schema.Expr{Kind: "local", Name: "r1", Type: "ByteReader", Span: sp(3)}, Span: sp(3)},
				Span: sp(3),
			},
			{
				Kind: "return",
				Expr: &schema.Expr{Kind: "byte_op", Op: "readU8", Type: "u8", Receiver: &schema.Expr{Kind: "local", Name: "r2", Type: "ByteReader", Span: sp(4)}, Span: sp(4)},
				Span: sp(4),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{multiReadFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for concurrent ByteReaders, got %+v", diags)
	}

	// 4. Direct buffer write during live ByteReader: CONFLICT
	writeDuringReadFn := &schema.Function{
		ID:         "fn:/test.ts:writeDuringRead",
		Name:       "writeDuringRead",
		ModulePath: "/test.ts",
		ReturnType: "u8",
		Params:     []schema.Param{{Name: "buf", Type: "Span<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "r",
				Type: "ByteReader",
				Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:     "elem_set",
					Type:     "u8",
					Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(2)},
					Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "0", Span: sp(2)}, {Kind: "int_lit", Type: "u8", IntVal: "9", Span: sp(2)}},
					Span:     sp(2),
				},
				Span: sp(2),
			},
			{
				Kind: "return",
				Expr: &schema.Expr{Kind: "byte_op", Op: "readU8", Type: "u8", Receiver: &schema.Expr{Kind: "local", Name: "r", Type: "ByteReader", Span: sp(3)}, Span: sp(3)},
				Span: sp(3),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{writeDuringReadFn}, nil, nil); !hasDiagCode(diags, "r01-span-borrow-conflict") {
		t.Fatalf("expected r01-span-borrow-conflict for buf[0]=v during live ByteReader, got %+v", diags)
	}

	// 5. Conflict inside for-loop initializer while outer ByteWriter is live across the loop
	forInitConflictFn := &schema.Function{
		ID:         "fn:/test.ts:forInitConflict",
		Name:       "forInitConflict",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Params:     []schema.Param{{Name: "buf", Type: "Span<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "w",
				Type: "ByteWriter",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writer_new", Type: "ByteWriter", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "for",
				Init: &schema.Stmt{
					Kind: "var",
					Name: "r",
					Type: "ByteReader",
					Expr: &schema.Expr{Kind: "byte_op", Op: "reader_new", Type: "ByteReader", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(2)}, Span: sp(2)},
					Span: sp(2),
				},
				Cond: &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp(2)},
				Body: []schema.Stmt{
					{
						Kind: "expr",
						Expr: &schema.Expr{Kind: "byte_op", Op: "writeU8", Type: "void", Receiver: &schema.Expr{Kind: "local", Name: "w", Type: "ByteWriter", Span: sp(3)}, Args: []*schema.Expr{{Kind: "int_lit", Type: "u8", IntVal: "1", Span: sp(3)}}, Span: sp(3)},
						Span: sp(3),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{Kind: "byte_op", Op: "readU8", Type: "u8", Receiver: &schema.Expr{Kind: "local", Name: "r", Type: "ByteReader", Span: sp(4)}, Span: sp(4)},
						Span: sp(4),
					},
				},
				Span: sp(2),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{forInitConflictFn}, nil, nil); !hasDiagCode(diags, "r01-span-borrow-conflict") {
		t.Fatalf("expected r01-span-borrow-conflict for ByteReader in for-init overlapping live ByteWriter, got %+v", diags)
	}

	// 6. Conflict inside for-loop update when ByteWriter is only live in loop body (dead after loop)
	forUpdateConflictFn := &schema.Function{
		ID:         "fn:/test.ts:forUpdateConflict",
		Name:       "forUpdateConflict",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Params:     []schema.Param{{Name: "buf", Type: "Span<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "w",
				Type: "ByteWriter",
				Expr: &schema.Expr{Kind: "byte_op", Op: "writer_new", Type: "ByteWriter", Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(1)}, Span: sp(1)},
				Span: sp(1),
			},
			{
				Kind: "for",
				Cond: &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: true, Span: sp(2)},
				Update: &schema.Expr{
					Kind:     "elem_set",
					Type:     "u8",
					Receiver: &schema.Expr{Kind: "local", Name: "buf", Type: "Span<u8>", Span: sp(3)},
					Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "0", Span: sp(3)}, {Kind: "int_lit", Type: "u8", IntVal: "7", Span: sp(3)}},
					Span:     sp(3),
				},
				Body: []schema.Stmt{
					{
						Kind: "expr",
						Expr: &schema.Expr{Kind: "byte_op", Op: "writeU8", Type: "void", Receiver: &schema.Expr{Kind: "local", Name: "w", Type: "ByteWriter", Span: sp(4)}, Args: []*schema.Expr{{Kind: "int_lit", Type: "u8", IntVal: "1", Span: sp(4)}}, Span: sp(4)},
						Span: sp(4),
					},
				},
				Span: sp(2),
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{forUpdateConflictFn}, nil, nil); !hasDiagCode(diags, "r01-span-borrow-conflict") {
		t.Fatalf("expected r01-span-borrow-conflict for buf[0]=v in for-update while ByteWriter is live in loop body, got %+v", diags)
	}
}

func TestScratchExternAndNoEscapeCallbacks(t *testing.T) {
	t.Parallel()
	// 1. Passing ScratchSpan<u8> and ReadScratchSpan<u8> to non-escaping extern:* host call: VALID
	externOkFn := &schema.Function{
		ID:         "fn:/test.ts:externOk",
		Name:       "externOk",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Body: []schema.Stmt{
			{Kind: "var", Name: "__scratch_res_1", Type: "u32", Span: sp(1)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "u32",
				Span:  sp(2),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(3)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "16", Span: sp(3)}},
							Span:     sp(3),
						},
						Span: sp(3),
					},
					{
						Kind: "var",
						Name: "rs",
						Type: "ReadScratchSpan<u8>",
						Expr: &schema.Expr{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(4)},
						Span: sp(4),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign",
							Op:   "=",
							Type: "u32",
							Left: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(5)},
							Right: &schema.Expr{
								Kind:   "call",
								Name:   "hostFlush",
								Target: "extern:/test.ts:hostFlush",
								Type:   "u32",
								Args: []*schema.Expr{
									{Kind: "local", Name: "rs", Type: "ReadScratchSpan<u8>", Span: sp(5)},
									{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(5)},
									{Kind: "int_lit", Type: "u32", IntVal: "16", Span: sp(5)},
								},
								Span: sp(5),
							},
							Span: sp(5),
						},
						Span: sp(5),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(6)},
				},
			},
			{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(7)}, Span: sp(7)},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{externOkFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for passing ScratchSpan/ReadScratchSpan to non-escaping extern host call, got %+v", diags)
	}

	// 2. Forwarding ScratchSpan<u8> through a helper to a non-escaping extern:* host call: VALID
	helperFlushFn := &schema.Function{
		ID:         "fn:/test.ts:helperFlush",
		Name:       "helperFlush",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Params:     []schema.Param{{Name: "buf", Type: "ReadScratchSpan<u8>"}},
		Body: []schema.Stmt{
			{
				Kind: "return",
				Expr: &schema.Expr{
					Kind:   "call",
					Name:   "hostFlush",
					Target: "extern:/test.ts:hostFlush",
					Type:   "u32",
					Args:   []*schema.Expr{{Kind: "local", Name: "buf", Type: "ReadScratchSpan<u8>", Span: sp(10)}},
					Span:   sp(10),
				},
				Span: sp(10),
			},
		},
	}
	callerFlushFn := &schema.Function{
		ID:         "fn:/test.ts:callerFlush",
		Name:       "callerFlush",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Body: []schema.Stmt{
			{Kind: "var", Name: "__scratch_res_1", Type: "u32", Span: sp(11)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "u32",
				Span:  sp(12),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(13)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "8", Span: sp(13)}},
							Span:     sp(13),
						},
						Span: sp(13),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign",
							Op:   "=",
							Type: "u32",
							Left: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(14)},
							Right: &schema.Expr{
								Kind:   "call",
								Name:   "helperFlush",
								Target: "fn:/test.ts:helperFlush",
								Type:   "u32",
								Args:   []*schema.Expr{{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(14)}},
								Span:   sp(14),
							},
							Span: sp(14),
						},
						Span: sp(14),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(15)},
				},
			},
			{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(16)}, Span: sp(16)},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{helperFlushFn, callerFlushFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for forwarding ScratchSpan to extern via helper, got %+v", diags)
	}

	// 3. Passing ScratchSpan<u8> to a @no_escape indirect callback parameter: VALID
	noEscapeCbFn := &schema.Function{
		ID:         "fn:/test.ts:withNoEscapeCb",
		Name:       "withNoEscapeCb",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Params:     []schema.Param{{Name: "cb", Type: "fn(ReadScratchSpan<u8>)->u32", NoEscape: true}},
		Body: []schema.Stmt{
			{Kind: "var", Name: "__scratch_res_1", Type: "u32", Span: sp(20)},
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "u32",
				Span:  sp(21),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(22)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "8", Span: sp(22)}},
							Span:     sp(22),
						},
						Span: sp(22),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign",
							Op:   "=",
							Type: "u32",
							Left: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(23)},
							Right: &schema.Expr{
								Kind:     "call_indirect",
								Type:     "u32",
								Receiver: &schema.Expr{Kind: "local", Name: "cb", Type: "fn(ReadScratchSpan<u8>)->u32", Span: sp(23)},
								Args:     []*schema.Expr{{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(23)}},
								Span:     sp(23),
							},
							Span: sp(23),
						},
						Span: sp(23),
					},
					{Kind: "break", Label: "__scratch_scope_1", Span: sp(24)},
				},
			},
			{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: "__scratch_res_1", Type: "u32", Span: sp(25)}, Span: sp(25)},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{noEscapeCbFn}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected 0 diags for @no_escape indirect callback with ScratchSpan, got %+v", diags)
	}

	// 4. Unmarked indirect callback MUST STILL FAIL with r03-scratch-escape
	unmarkedCbFn := &schema.Function{
		ID:         "fn:/test.ts:withUnmarkedCb",
		Name:       "withUnmarkedCb",
		ModulePath: "/test.ts",
		ReturnType: "u32",
		Params:     []schema.Param{{Name: "cb", Type: "fn(ReadScratchSpan<u8>)->u32", NoEscape: false}},
		Body:       noEscapeCbFn.Body,
	}
	if diags := runBorrowCheck([]*schema.Function{unmarkedCbFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for unmarked indirect callback, got %+v", diags)
	}

	// 5. Extern call returning ScratchSpan MUST STILL FAIL with r03-scratch-escape
	externRetScratchFn := &schema.Function{
		ID:         "fn:/test.ts:externRetScratch",
		Name:       "externRetScratch",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(30),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(31)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "8", Span: sp(31)}},
							Span:     sp(31),
						},
						Span: sp(31),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:   "call",
							Name:   "hostBadRet",
							Target: "extern:/test.ts:hostBadRet",
							Type:   "ReadScratchSpan<u8>",
							Args:   []*schema.Expr{{Kind: "local", Name: "s", Type: "ScratchSpan<u8>", Span: sp(32)}},
							Span:   sp(32),
						},
						Span: sp(32),
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{externRetScratchFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for extern call returning ReadScratchSpan, got %+v", diags)
	}

	// 6. Passing ScratchArena token to extern call MUST STILL FAIL with r03-scratch-escape
	externArenaFn := &schema.Function{
		ID:         "fn:/test.ts:externArena",
		Name:       "externArena",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(40),
				Body: []schema.Stmt{
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:   "call",
							Name:   "hostArena",
							Target: "extern:/test.ts:hostArena",
							Type:   "void",
							Args:   []*schema.Expr{{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(41)}},
							Span:   sp(41),
						},
						Span: sp(41),
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{externArenaFn}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for passing ScratchArena to extern, got %+v", diags)
	}

	// 7. Passing closure capturing ScratchSpan to extern call MUST STILL FAIL with r03-scratch-escape
	capCl := &schema.Function{
		ID:         "fn:/test.ts:capCl",
		Name:       "capCl",
		ModulePath: "/test.ts",
		Kind:       "closure",
		ReturnType: "u8",
		Captures:   []schema.Capture{{Name: "s", Type: "ScratchSpan<u8>"}},
		Body: []schema.Stmt{
			{Kind: "return", Expr: &schema.Expr{Kind: "int_lit", Type: "u8", IntVal: "0", Span: sp(50)}, Span: sp(50)},
		},
	}
	externCapClosureFn := &schema.Function{
		ID:         "fn:/test.ts:externCapClosure",
		Name:       "externCapClosure",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind:  "scratch_scope",
				Name:  "arena",
				Label: "__scratch_scope_1",
				Type:  "void",
				Span:  sp(51),
				Body: []schema.Stmt{
					{
						Kind: "var",
						Name: "s",
						Type: "ScratchSpan<u8>",
						Expr: &schema.Expr{
							Kind:     "scratch_op",
							Op:       "alloc_span",
							Type:     "ScratchSpan<u8>",
							Receiver: &schema.Expr{Kind: "local", Name: "arena", Type: "ScratchArena", Span: sp(52)},
							Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "4", Span: sp(52)}},
							Span:     sp(52),
						},
						Span: sp(52),
					},
					{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:   "call",
							Name:   "hostTakeCb",
							Target: "extern:/test.ts:hostTakeCb",
							Type:   "void",
							Args:   []*schema.Expr{{Kind: "closure", Target: "fn:/test.ts:capCl", Type: "fn()->u8", Span: sp(53)}},
							Span:   sp(53),
						},
						Span: sp(53),
					},
				},
			},
		},
	}
	if diags := runBorrowCheck([]*schema.Function{externCapClosureFn, capCl}, nil, nil); !hasDiagCode(diags, "r03-scratch-escape") {
		t.Fatalf("expected r03-scratch-escape for passing scratch-capturing closure to extern, got %+v", diags)
	}
}
