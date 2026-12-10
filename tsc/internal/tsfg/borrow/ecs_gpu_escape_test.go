// SPDX-License-Identifier: Apache-2.0
package borrow

import (
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func TestCommandBufferAndWorkgroupSharedNonEscape(t *testing.T) {
	t.Parallel()

	// 1. Clean @system using CommandBuffer only via ecs_cmd passes with zero diagnostics.
	cleanSys := &schema.Function{
		ID:         "fn:/test.ts:cleanSys",
		Name:       "cleanSys",
		Kind:       "ecs_system",
		ModulePath: "/test.ts",
		Params:     []schema.Param{{Name: "cmds", Type: "CommandBuffer", Span: sp(1)}},
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "alias",
				Type: "CommandBuffer",
				Expr: &schema.Expr{Kind: "local", Name: "cmds", Type: "CommandBuffer", Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:     "ecs_cmd",
					Op:       "spawn",
					Type:     "Handle<unknown>",
					Receiver: &schema.Expr{Kind: "local", Name: "alias", Type: "CommandBuffer", Span: sp(3)},
					Span:     sp(3),
				},
				Span: sp(3),
			},
		},
		Span: sp(1),
	}
	if diags := runBorrowCheck([]*schema.Function{cleanSys}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for clean CommandBuffer @system, got %+v", diags)
	}

	// 2. Returning CommandBuffer from @system emits r10-cmdbuf-escape.
	retCmd := &schema.Function{
		ID:         "fn:/test.ts:retCmd",
		Name:       "retCmd",
		Kind:       "ecs_system",
		ModulePath: "/test.ts",
		Params:     []schema.Param{{Name: "cmds", Type: "CommandBuffer", Span: sp(1)}},
		ReturnType: "CommandBuffer",
		Body: []schema.Stmt{
			{
				Kind: "return",
				Expr: &schema.Expr{Kind: "local", Name: "cmds", Type: "CommandBuffer", Span: sp(2)},
				Span: sp(2),
			},
		},
		Span: sp(1),
	}
	if diags := runBorrowCheck([]*schema.Function{retCmd}, nil, nil); !hasDiagCode(diags, "r10-cmdbuf-escape") {
		t.Fatalf("expected r10-cmdbuf-escape for CommandBuffer return, got %+v", diags)
	}

	// 3. Storing CommandBuffer in a global emits r10-cmdbuf-escape.
	cmdGlobal := &schema.Global{
		ID:         "global:/test.ts:gCmd",
		Name:       "gCmd",
		ModulePath: "/test.ts",
		Type:       "CommandBuffer",
		Mutable:    true,
		Span:       sp(1),
	}
	if diags := runBorrowCheck(nil, nil, []*schema.Global{cmdGlobal}); !hasDiagCode(diags, "r10-cmdbuf-escape") {
		t.Fatalf("expected r10-cmdbuf-escape for CommandBuffer global, got %+v", diags)
	}

	// 4. Passing CommandBuffer to a non-@system helper emits r10-cmdbuf-escape.
	helperFn := &schema.Function{
		ID:         "fn:/test.ts:helper",
		Name:       "helper",
		Kind:       "function",
		ModulePath: "/test.ts",
		Params:     []schema.Param{{Name: "c", Type: "CommandBuffer", Span: sp(1)}},
		ReturnType: "void",
		Span:       sp(1),
	}
	if diags := runBorrowCheck([]*schema.Function{helperFn}, nil, nil); !hasDiagCode(diags, "r10-cmdbuf-escape") {
		t.Fatalf("expected r10-cmdbuf-escape for non-@system CommandBuffer param, got %+v", diags)
	}

	// 5. Clean @gpu_kernel using WorkgroupShared<u32> for elem_get, elem_set, length, and gpu_atomic passes.
	cleanGpu := &schema.Function{
		ID:         "fn:/test.ts:cleanGpu",
		Name:       "cleanGpu",
		Kind:       "gpu_kernel",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "tile",
				Type: "WorkgroupShared<u32>",
				Expr: &schema.Expr{Kind: "gpu_shared", Op: "declare", Name: "shared_0", Type: "WorkgroupShared<u32>", OwnerType: "u32", IntVal: "64", Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:     "elem_set",
					Op:       "=",
					Type:     "u32",
					Receiver: &schema.Expr{Kind: "local", Name: "tile", Type: "WorkgroupShared<u32>", Span: sp(3)},
					Args:     []*schema.Expr{{Kind: "int_lit", Type: "u32", IntVal: "0", Span: sp(3)}},
					Right:    &schema.Expr{Kind: "int_lit", Type: "u32", IntVal: "1", Span: sp(3)},
					Span:     sp(3),
				},
				Span: sp(3),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:      "gpu_atomic",
					Op:        "gpuAtomicAdd",
					Type:      "u32",
					OwnerType: "u32",
					Receiver:  &schema.Expr{Kind: "local", Name: "tile", Type: "WorkgroupShared<u32>", Span: sp(4)},
					Args: []*schema.Expr{
						{Kind: "int_lit", Type: "u32", IntVal: "0", Span: sp(4)},
						{Kind: "int_lit", Type: "u32", IntVal: "1", Span: sp(4)},
					},
					Span: sp(4),
				},
				Span: sp(4),
			},
		},
		Span: sp(1),
	}
	if diags := runBorrowCheck([]*schema.Function{cleanGpu}, nil, nil); len(diags) != 0 {
		t.Fatalf("expected zero diagnostics for clean WorkgroupShared kernel, got %+v", diags)
	}

	// 6. Escaping WorkgroupShared via call argument emits r11-gpu-illegal-effect.
	escapeGpu := &schema.Function{
		ID:         "fn:/test.ts:escapeGpu",
		Name:       "escapeGpu",
		Kind:       "gpu_kernel",
		ModulePath: "/test.ts",
		ReturnType: "void",
		Body: []schema.Stmt{
			{
				Kind: "var",
				Name: "tile",
				Type: "WorkgroupShared<u32>",
				Expr: &schema.Expr{Kind: "gpu_shared", Op: "declare", Name: "shared_0", Type: "WorkgroupShared<u32>", OwnerType: "u32", IntVal: "64", Span: sp(2)},
				Span: sp(2),
			},
			{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:   "call",
					Name:   "leak",
					Target: "fn:/test.ts:leak",
					Type:   "void",
					Args:   []*schema.Expr{{Kind: "local", Name: "tile", Type: "WorkgroupShared<u32>", Span: sp(3)}},
					Span:   sp(3),
				},
				Span: sp(3),
			},
		},
		Span: sp(1),
	}
	if diags := runBorrowCheck([]*schema.Function{escapeGpu}, nil, nil); !hasDiagCode(diags, "r11-gpu-illegal-effect") {
		t.Fatalf("expected r11-gpu-illegal-effect for escaping WorkgroupShared call arg, got %+v", diags)
	}
}
