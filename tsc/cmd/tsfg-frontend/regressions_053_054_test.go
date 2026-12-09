// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 53-54).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview53AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Composite ternary / nullish / || receivers in markStructMut, markBorrowOp, and root extractors
	t.Run("composite_receiver_struct_mut_and_borrow_summaries", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "sync_closure_ternary_capture_push",
				src: `
function applySync(f: () => void): void { f(); }
export function test(cond: bool): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const s = readSpan(a, 0 as u32, 1 as u32);
  applySync(() => { (cond ? a : b).push(99); });
  return s[0];
}`,
			},
			{
				name: "sync_closure_ternary_capture_mutspan",
				src: `
function applySync(f: () => void): void { f(); }
export function test(cond: bool): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const s = readSpan(a, 0 as u32, 1 as u32);
  applySync(() => {
    const m = mutSpan(cond ? a : b, 0 as u32, 1 as u32);
    m[0] = 5;
  });
  return s[0];
}`,
			},
			{
				name: "sync_closure_nullish_capture_push",
				src: `
function applySync(f: () => void): void { f(); }
export function test(flag: bool): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const optA: i32[] | null = flag ? a : null;
  const s = readSpan(a, 0 as u32, 1 as u32);
  applySync(() => { (optA ?? b).push(99); });
  return s[0];
}`,
			},
			{
				name: "sync_closure_ternary_global_push",
				src: `
let gArr: i32[] = [1, 2];
let other: i32[] = [3, 4];
function applySync(f: () => void): void { f(); }
export function test(cond: bool): i32 {
  const s = readSpan(gArr, 0 as u32, 1 as u32);
  applySync(() => { (cond ? gArr : other).push(99); });
  return s[0];
}`,
			},
			{
				name: "helper_ternary_global_push",
				src: `
let gArr: i32[] = [1, 2];
let other: i32[] = [3, 4];
function mutGlobal(cond: bool): void { (cond ? gArr : other).push(99); }
export function test(cond: bool): i32 {
  const s = readSpan(gArr, 0 as u32, 1 as u32);
  mutGlobal(cond);
  return s[0];
}`,
			},
			{
				name: "helper_nullish_global_mutspan",
				src: `
let gArr: i32[] | null = [1, 2];
let other: i32[] = [3, 4];
function borrowGlobal(): void {
  const m = mutSpan(gArr ?? other, 0 as u32, 1 as u32);
  m[0] = 7;
}
export function test(): i32 {
  const a = gArr ?? other;
  const s = readSpan(a, 0 as u32, 1 as u32);
  borrowGlobal();
  return s[0];
}`,
			},
			{
				name: "helper_logical_or_global_push",
				src: `
let gArr: i32[] = [1, 2];
function mutOr(opt: i32[] | null): void { (opt || gArr).push(99); }
export function test(): i32 {
  const s = readSpan(gArr, 0 as u32, 1 as u32);
  mutOr(null);
  return s[0];
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. High-2: Covariant ReadonlyArray aliasing for mismatched-arity functions and nested `{}` elements
	t.Run("covariant_fn_arity_and_nested_empty_object_aliasing", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "fn_arity_covariance",
				src: `
function takeBoth(ro: ReadonlyArray<(x: i32, y: i32) => i32>, mut: ((x: i32) => i32)[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0] = (x: i32): i32 => x;
  return toI32(s1.length + s2.length);
}
export function test(): i32 {
  const a: ((x: i32) => i32)[] = [(x: i32): i32 => x];
  return takeBoth(a, a);
}`,
			},
			{
				name: "nested_empty_object_covariance",
				src: `
function takeBoth(ro: ReadonlyArray<ReadonlyArray<{}>>, mut: i32[][][]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0].push([99]);
  return toI32(s1.length + s2.length);
}
export function test(): i32 {
  const a: i32[][][] = [[[1]]];
  return takeBoth(a, a);
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 3. High-3: Inherited generic class `this` member resolution & derived method return inference in LSP
	t.Run("lsp_inherited_generic_class_this_and_derived_methods", func(t *testing.T) {
		src := strings.Join([]string{
			`export class GenBase<T> {`,
			`  items: T[] = [];`,
			`  getItem() { return this.items[0]; }`,
			`}`,
			`export class GenSub1<U> extends GenBase<f32> {`,
			`  tag!: U;`,
			`  probeArr() { return this.items; }`,
			`  probeItem() { return this.getItem(); }`,
			`}`,
			`export class GenSub2<V> extends GenBase<i16> {`,
			`  tag!: V;`,
			`  probeArr() { return this.items; }`,
			`  probeItem() { return this.getItem(); }`,
			`}`,
			`export class GenSub3<W> extends GenBase<W> {`,
			`  probeArr() { return this.items; }`,
			`  probeItem() { return this.getItem(); }`,
			`}`,
			`export class GenConcrete extends GenBase<i8> {`,
			`  probeArr() { return this.items; }`,
			`  probeItem() { return this.getItem(); }`,
			`}`,
		}, "\n")
		diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/inh.ts",
			Files: map[string]string{"/src/inh.ts": src},
		})
		if diagResp.Status != "ok" {
			t.Fatalf("expected lsp diagnostics ok, got %+v", diagResp)
		}
		wantSigs := map[string]string{
			"GenSub1#probeArr":  "()=>Array<f32>",
			"GenSub1#probeItem": "()=>f32",
			"GenSub2#probeArr":  "()=>Array<i16>",
			"GenSub2#probeItem": "()=>i16",
			"GenSub3#probeArr":  "()=>Array<W>",
			"GenSub3#probeItem": "()=>W",
		}
		for k, want := range wantSigs {
			if got := diagResp.Signatures[k]; got != want {
				t.Fatalf("signature %q: expected %q, got %q (all=%+v)", k, want, got, diagResp.Signatures)
			}
		}
		// Hover on `this.items` & `this.getItem()` in GenSub1 (lines 6 & 7), GenSub2 (lines 11 & 12), GenConcrete (lines 19 & 20)
		for _, tc := range []struct {
			name string
			line int
			col  int
			want string
		}{
			{"GenSub1_this_items", 6, 27, "f32[]"},
			{"GenSub1_this_getItem", 7, 29, "() => f32"},
			{"GenSub2_this_items", 11, 27, "i16[]"},
			{"GenSub2_this_getItem", 12, 29, "() => i16"},
			{"GenConcrete_this_items", 19, 27, "i8[]"},
			{"GenConcrete_this_getItem", 20, 29, "() => i8"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "hover", File: "/src/inh.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"/src/inh.ts": src},
				})
				if resp.Hover == nil || !strings.Contains(resp.Hover.Contents, tc.want) {
					t.Fatalf("expected hover containing %q, got %+v", tc.want, resp.Hover)
				}
			})
		}
		// Completion on `this.` inside GenConcrete
		compSrc := strings.Join([]string{
			`export class GenBase<T> {`,
			`  items: T[] = [];`,
			`  getItem() { return this.items[0]; }`,
			`}`,
			`export class GenConcrete extends GenBase<i8> {`,
			`  probe() {`,
			`    this.`,
			`  }`,
			`}`,
		}, "\n")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/inh_c.ts", Line: 6, Character: 9,
			Files: map[string]string{"/src/inh_c.ts": compSrc},
		})
		gotDetails := map[string]string{}
		for _, item := range compResp.Completions {
			gotDetails[item.Label] = item.Detail
		}
		if gotDetails["items"] != "i8[]" || gotDetails["getItem"] != "() => i8" {
			t.Fatalf("expected GenConcrete completion items='i8[]' getItem='() => i8', got items=%q getItem=%q", gotDetails["items"], gotDetails["getItem"])
		}
	})

	// 4. Medium-4: Multi-arm readSpan rejects incompatible unboxed / value-plane element layouts while permitting uniform managed refs
	t.Run("readspan_multi_arm_layout_uniformity", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "tuple_array_union_rejected",
				src: `
export function bad(arr: [i8][] | [f32][]): u32 {
  const s = readSpan(arr, 0 as u32, 1 as u32);
  return s.length;
}`,
			},
			{
				name: "value_class_array_union_rejected",
				src: `
@value class V1 { x: i8 = 1 as i8; }
@value class V2 { x: f32 = 1.0 as f32; }
export function bad(arr: V1[] | V2[]): u32 {
  const s = readSpan(arr, 0 as u32, 1 as u32);
  return s.length;
}`,
			},
			{
				name: "nullable_scalar_array_union_rejected",
				src: `
export function bad(arr: (i8 | undefined)[] | (f32 | undefined)[]): u32 {
  const s = readSpan(arr, 0 as u32, 1 as u32);
  return s.length;
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}

		// Positive check: uniform managed-ref union `Cat[] | Dog[]` (with explicit type arg) and `Base[] | Sub[]` remain valid for readSpan
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class Cat { c: i32 = 1; }
class Dog { d: i32 = 2; }
class Base { b: i32 = 1; }
class Sub extends Base { s: i32 = 2; }
export function okRefUnion(arr: Cat[] | Dog[], bs: Base[] | Sub[]): u32 {
  const s1 = readSpan<Cat | Dog>(arr, 0 as u32, 1 as u32);
  const s2 = readSpan(bs, 0 as u32, 1 as u32);
  return s1.length + s2.length;
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected uniform managed-ref union Cat[]|Dog[] readSpan to pass, got %+v", okResp.Diagnostics)
		}
	})
}

func TestTsfgReview54AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1 & High-2: Interprocedural readSpan/mutSpan on global object field and call-returned array mutations
	t.Run("interproc_global_box_field_and_call_returned_array", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "global_box_field_readspan_conflict",
				src: `
class Box { arr: i32[] = [1, 2]; }
let gBox: Box = new Box();
function helper(): i32 {
  const r = readSpan(gBox.arr, 0 as u32, 2 as u32);
  return r[0];
}
export function test(): i32 {
  const m = mutSpan(gBox.arr, 0 as u32, 2 as u32);
  const v = helper();
  return m[0] + v;
}`,
			},
			{
				name: "helper_mutspan_global_box_field",
				src: `
class Box { arr: i32[] = [1, 2]; }
let gBox: Box = new Box();
function helperMut(): void {
  const m = mutSpan(gBox.arr, 0 as u32, 2 as u32);
  m[0] = 99;
}
export function test(): i32 {
  const r = readSpan(gBox.arr, 0 as u32, 2 as u32);
  helperMut();
  return r[0];
}`,
			},
			{
				name: "helper_ternary_gbox_mutspan",
				src: `
class Box { arr: i32[] = [1, 2]; }
let gBox: Box = new Box();
let other: i32[] = [3, 4];
function helperMut(cond: bool): void {
  const m = mutSpan(cond ? gBox.arr : other, 0 as u32, 2 as u32);
  m[0] = 99;
}
export function test(cond: bool): i32 {
  const r = readSpan(gBox.arr, 0 as u32, 2 as u32);
  helperMut(cond);
  return r[0];
}`,
			},
			{
				name: "helper_getArr_push",
				src: `
let gArr: i32[] = [1, 2];
function getArr(): i32[] { return gArr; }
function mutReturned(): void { getArr().push(99); }
export function test(): i32 {
  const s = readSpan(gArr, 0 as u32, 2 as u32);
  mutReturned();
  return s[0];
}`,
			},
			{
				name: "helper_getArr_local_push",
				src: `
let gArr: i32[] = [1, 2];
function getArr(): i32[] { return gArr; }
function mutReturnedLocal(): void {
  const a = getArr();
  a.push(99);
}
export function test(): i32 {
  const s = readSpan(gArr, 0 as u32, 2 as u32);
  mutReturnedLocal();
  return s[0];
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}

		// Positive precision check: helper borrowing global i32[] field does not conflict with active ReadSpan<f32>
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class Box { arr: i32[] = [1, 2]; }
let gBox: Box = new Box();
function helperMut(): void {
  const m = mutSpan(gBox.arr, 0 as u32, 2 as u32);
  m[0] = 99;
}
export function test(fs: f32[]): f32 {
  const r = readSpan(fs, 0 as u32, 1 as u32);
  helperMut();
  return r[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint f32[] readSpan alongside global i32[] mutSpan helper to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. High-3, High-4, High-5: Covariant tuple-vs-array, structurally compatible ordinary classes, callable interface vs fn
	t.Run("covariant_tuple_structural_class_and_callable_iface_aliasing", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "covariant_tuple_array_aliasing",
				src: `
function takeBoth(ro: ReadonlyArray<ReadonlyArray<i32>>, mut: [i32, i32][]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0] = [9, 10];
  return toI32(s1.length + s2.length);
}
export function test(): i32 {
  const a: [i32, i32][] = [[1, 2]];
  return takeBoth(a, a);
}`,
			},
			{
				name: "covariant_structural_classes",
				src: `
class A { x: i32 = 1; }
class B { x: i32 = 2; }
function takeBoth(ro: ReadonlyArray<B>, mut: A[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0].x = 99;
  return s1[0].x + toI32(s2.length);
}
export function test(): i32 {
  const a: A[] = [new A()];
  return takeBoth(a, a);
}`,
			},
			{
				name: "covariant_callable_iface_vs_fn",
				src: `
interface FnIface { (x: i32): i32; }
function takeBoth(ro: ReadonlyArray<FnIface>, mut: ((x: i32) => i32)[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0] = (x: i32): i32 => x;
  return toI32(s1.length + s2.length);
}
export function test(): i32 {
  const arr: ((x: i32) => i32)[] = [(x: i32): i32 => x];
  return takeBoth(arr, arr);
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}

		// Positive precision check: disjoint ReadonlyArray<ReadonlyArray<f32>> vs [i32, i32][]
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
export function okDisjoint(ro: ReadonlyArray<ReadonlyArray<f32>>, mut: [i32, i32][]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  return toI32(s1.length + s2.length);
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint tuple/array element types to stay non-overlapping, got %+v", okResp.Diagnostics)
		}
	})

	// 3. Medium-1: Composite span reborrows (ternary) pass while preserving duplicate-arg and local-alias conflict rejection
	t.Run("composite_span_reborrow_and_alias_safety", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function useMut(s: Span<i32>): i32 { s[0] = 1; return s[0]; }
function useRead(s: ReadSpan<i32>): i32 { return s[0]; }
export function okTernaryMut(cond: bool): i32 {
  const a: i32[] = [1];
  const b: i32[] = [2];
  const s1 = mutSpan(a, 0 as u32, 1 as u32);
  const s2 = mutSpan(b, 0 as u32, 1 as u32);
  return useMut(cond ? s1 : s2) + s1[0];
}
export function okTernaryRead(cond: bool): i32 {
  const a: i32[] = [1];
  const b: i32[] = [2];
  const m1 = mutSpan(a, 0 as u32, 1 as u32);
  const m2 = mutSpan(b, 0 as u32, 1 as u32);
  return useRead(cond ? m1 : m2) + m1[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected synchronous ternary span reborrows to pass, got %+v", okResp.Diagnostics)
		}

		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "duplicate_ternary_and_self_call_arg_rejected",
				src: `
function takeTwo(x: Span<i32>, y: Span<i32>): i32 { x[0] = 1; return y[0]; }
export function bad(cond: bool): i32 {
  const a: i32[] = [1];
  const b: i32[] = [2];
  const s1 = mutSpan(a, 0 as u32, 1 as u32);
  const s2 = mutSpan(b, 0 as u32, 1 as u32);
  return takeTwo(cond ? s1 : s2, s1);
}`,
			},
			{
				name: "local_alias_copy_of_ternary_mutspan_rejected",
				src: `
export function bad(cond: bool): i32 {
  const a: i32[] = [1];
  const b: i32[] = [2];
  const s1 = mutSpan(a, 0 as u32, 1 as u32);
  const s2 = mutSpan(b, 0 as u32, 1 as u32);
  const alias = cond ? s1 : s2;
  return alias[0] + s1[0];
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. Medium-2 & Medium-3: Generic forward unannotated methods, unannotated base fields, and super. hover/completion
	t.Run("lsp_generic_forward_method_unannotated_fields_and_super_members", func(t *testing.T) {
		src := strings.Join([]string{
			`export class GenBase<T> {`,
			`  val!: T;`,
			`  a: f32 = 1.5 as f32;`,
			`  b = this.a;`,
			`  items = ([] as T[]);`,
			`  first() { return this.second(); }`,
			`  second() { return this.val; }`,
			`  getAnnotated(): T { return this.val; }`,
			`}`,
			`export class GenSub<U> extends GenBase<f32> {`,
			`  tag!: U;`,
			`  probe() { return this.first(); }`,
			`  probeB() { return this.b; }`,
			`  probeItems() { return this.items; }`,
			`  probeSuper() { return super.second() + super.getAnnotated(); }`,
			`}`,
			`export class Base2<X, Y> {`,
			`  x!: X;`,
			`  y!: Y;`,
			`  getX() { return this.x; }`,
			`}`,
			`export class Mid2<P, Q> extends Base2<Q, P> {}`,
			`export class Leaf2<W> extends Mid2<W, f32> {`,
			`  probeSuperX() { return super.getX(); }`,
			`}`,
		}, "\n")
		diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/fwd.ts",
			Files: map[string]string{"/src/fwd.ts": src},
		})
		if diagResp.Status != "ok" {
			t.Fatalf("expected lsp diagnostics ok, got %+v", diagResp)
		}
		wantSigs := map[string]string{
			"GenSub#probe":      "()=>f32",
			"GenSub#probeB":     "()=>f32",
			"GenSub#probeItems": "()=>Array<f32>",
			"Leaf2#probeSuperX": "()=>f32",
		}
		for k, want := range wantSigs {
			if got := diagResp.Signatures[k]; got != want {
				t.Fatalf("signature %q: expected %q, got %q (all=%+v)", k, want, got, diagResp.Signatures)
			}
		}
		// Hover checks: super.second (line 14 col 31), super.getAnnotated (line 14 col 48), super.getX (line 23 col 32)
		for _, tc := range []struct {
			name string
			line int
			col  int
			want string
		}{
			{"super_second", 14, 31, "() => f32"},
			{"super_getAnnotated", 14, 48, "() => f32"},
			{"multi_hop_super_getX", 23, 32, "() => f32"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "hover", File: "/src/fwd.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"/src/fwd.ts": src},
				})
				if resp.Hover == nil || !strings.Contains(resp.Hover.Contents, tc.want) {
					t.Fatalf("expected hover containing %q, got %+v", tc.want, resp.Hover)
				}
			})
		}
		// Completion on `super.` inside `GenSub<U> extends GenBase<i16>`
		compSrc := strings.Join([]string{
			`export class GenBase<T> {`,
			`  val!: T;`,
			`  getItem() { return this.val; }`,
			`  getAnnotated(): T { return this.val; }`,
			`}`,
			`export class GenSub<U> extends GenBase<i16> {`,
			`  tag!: U;`,
			`  probe() {`,
			`    super.`,
			`  }`,
			`}`,
		}, "\n")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/sup_c.ts", Line: 8, Character: 10,
			Files: map[string]string{"/src/sup_c.ts": compSrc},
		})
		gotDetails := map[string]string{}
		for _, item := range compResp.Completions {
			gotDetails[item.Label] = item.Detail
		}
		if gotDetails["val"] != "i16" || gotDetails["getItem"] != "() => i16" || gotDetails["getAnnotated"] != "() => i16" {
			t.Fatalf("expected super. completions val='i16' getItem='() => i16' getAnnotated='() => i16', got val=%q getItem=%q getAnnotated=%q",
				gotDetails["val"], gotDetails["getItem"], gotDetails["getAnnotated"])
		}
	})
}
