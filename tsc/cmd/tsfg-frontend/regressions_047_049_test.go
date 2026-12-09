// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 47-49).
package main

import (
	"context"
	"testing"
)

func TestTsfgReview47AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: Sync HOF closures escaping captured containers or creating nested escaping closures
	t.Run("sync_hof_capture_escape_and_nested_escaping_closures", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "sync_closure_assigns_array_to_global",
				src: `
let gArr: i32[] = [];
function runSync(cb: () => void): void { cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  runSync(() => { gArr = xs; });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  gArr.push(4);
  return s[0];
}`,
			},
			{
				name: "sync_closure_assigns_array_to_box_field",
				src: `
class Box { a: i32[] = []; }
function runSync(cb: () => void): void { cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const b = new Box();
  runSync(() => { b.a = xs; });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  b.a.push(4);
  return s[0];
}`,
			},
			{
				name: "sync_closure_passes_array_to_storing_helper",
				src: `
let gArr: i32[] = [];
function storeG(a: i32[]): void { gArr = a; }
function runSync(cb: () => void): void { cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  runSync(() => { storeG(xs); });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  gArr.push(4);
  return s[0];
}`,
			},
			{
				name: "sync_closure_creates_global_nested_escaping_closure",
				src: `
let gCb: () => void = () => {};
function runSync(cb: () => void): void { cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  runSync(() => { gCb = () => { xs.push(4); }; });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  gCb();
  return s[0];
}`,
			},
			{
				name: "sync_closure_returns_nested_escaping_closure",
				src: `
function runMake(cb: () => () => void): () => void { return cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const leak = runMake(() => () => { xs.push(4); });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  leak();
  return s[0];
}`,
			},
			{
				name: "sync_closure_aliases_outer_local_array_var",
				src: `
function runSync(cb: () => void): void { cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  let alias: i32[] = [];
  runSync(() => { alias = xs; });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  alias.push(4);
  return s[0];
}`,
			},
		}
		for _, tc := range rejects {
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

		// Positive control: harmless sync closure reading xs does NOT heap-taint xs.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
let gArr: i32[] = [];
function runSync(cb: () => void): void { cb(); }
export function ok(): i32 {
  const xs: i32[] = [1, 2];
  let acc: i32 = 0;
  runSync(() => { acc = xs[0]; });
  const s: ReadSpan<i32> = readSpan(xs, 0 as u32, 2 as u32);
  gArr.push(9);
  return s[0] + acc;
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected harmless sync closure not to heap-taint xs, got %+v", okResp.Diagnostics)
		}
	})

	// 2. HIGH-2: Exclusive Span<T> aliasing across sibling closure arguments, span args, and array args
	t.Run("exclusive_mutspan_sibling_closure_aliasing", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "mutspan_and_sibling_reading_closure",
				src: `
function run(ms: Span<i32>, cb: () => i32): i32 { ms[0] = 7; return cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const ms = mutSpan(xs, 0 as u32, 2 as u32);
  return run(ms, () => ms[0]);
}`,
			},
			{
				name: "sibling_reading_closure_and_mutspan_reversed",
				src: `
function run(cb: () => i32, ms: Span<i32>): i32 { ms[0] = 7; return cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const ms = mutSpan(xs, 0 as u32, 2 as u32);
  return run(() => ms[0], ms);
}`,
			},
			{
				name: "two_sibling_closures_capturing_same_mutspan",
				src: `
function run2(a: () => i32, b: () => void): i32 { b(); return a(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const ms = mutSpan(xs, 0 as u32, 2 as u32);
  return run2(() => ms[0], () => { ms[0] = 9; });
}`,
			},
			{
				name: "underlying_array_and_sibling_closure_capturing_mutspan",
				src: `
function runWithArr(a: i32[], cb: () => i32): i32 { a[0] = 5; return cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const ms = mutSpan(xs, 0 as u32, 2 as u32);
  return runWithArr(xs, () => ms[0]);
}`,
			},
			{
				name: "callee_mutates_array_before_invoking_readspan_callback",
				src: `
function pushThenCall(a: i32[], cb: () => i32): i32 { a.push(5); return cb(); }
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  return pushThenCall(xs, () => rs[0]);
}`,
			},
			{
				name: "array_forEach_while_callback_captures_mutspan_of_same_array",
				src: `
export function f(): i32 {
  const xs: i32[] = [1, 2];
  const ms = mutSpan(xs, 0 as u32, 2 as u32);
  let sum: i32 = 0;
  xs.forEach((v: i32) => { sum = sum + v + ms[0]; });
  return sum;
}`,
			},
		}
		for _, tc := range rejects {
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

		// Positive controls: ReadSpan shared across sibling closures/args, and disjoint mutSpans across sibling closures.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function runRead(rs: ReadSpan<i32>, cb: () => i32): i32 { return rs[0] + cb(); }
function run2(a: () => i32, b: () => i32): i32 { return a() + b(); }
export function okSharedReadSpan(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  return runRead(rs, () => rs[1]) + run2(() => rs[0], () => rs[1]);
}
export function okDisjointMutSpans(): i32 {
  const xs: i32[] = [1, 2];
  const ys: i32[] = [3, 4];
  const s1 = mutSpan(xs, 0 as u32, 2 as u32);
  const s2 = mutSpan(ys, 0 as u32, 2 as u32);
  return run2(() => { s1[0] = 10; return s1[0]; }, () => { s2[0] = 20; return s2[0]; });
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected shared ReadSpan and disjoint mutSpan sibling closures to pass, got %+v", okResp.Diagnostics)
		}
	})
}

func TestTsfgReview48AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Finding 1 (Critical): Multi-hop closure capture-skipping (non-escape, heap-taint, nested borrow liveness)
	t.Run("multihop_closure_capture_escape_and_borrow_liveness", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "span_escapes_to_global_via_sync_inner_closure",
				src: `
let gCb: () => i32 = () => 0;
function runSync(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  gCb = () => runSync(() => rs[0]);
  return gCb();
}`,
				code: "r01-span-escape",
			},
			{
				name: "span_escapes_via_local_wrap_and_sync_inner_closure",
				src: `
let gCb: () => i32 = () => 0;
function runSync(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const wrap = (): i32 => runSync(() => rs[0]);
  gCb = wrap;
  return gCb();
}`,
				code: "r01-span-escape",
			},
			{
				name: "escaping_sync_wrapped_mutator_invoked_during_active_span",
				src: `
let gCb: () => i32 = () => 0;
function runSync(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  gCb = () => runSync(() => { xs.push(4); return 1; });
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const k = gCb();
  return rs[0] + k;
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "escaping_closure_factory_returning_inner_mutator",
				src: `
let gMake: () => () => i32 = () => () => 0;
export function main(): i32 {
  const xs: i32[] = [1, 2];
  gMake = (): (() => i32) => {
    const inner = (): i32 => { xs.push(4); return 1; };
    return inner;
  };
  const fn = gMake();
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const v = fn();
  return rs[0] + v;
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "intermediate_sync_closure_mutates_array_before_nested_closure_reads_span",
				src: `
function run1(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const a: i32[] = [1, 2];
  const rs = readSpan(a, 0 as u32, 2 as u32);
  return run1(() => {
    a.push(9);
    return (() => rs[0])();
  });
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "intermediate_sync_closure_calls_helper_push_before_run2_reads_span",
				src: `
function run1(cb: () => i32): i32 { return cb(); }
function run2(cb: () => i32): i32 { return cb(); }
function pushIt(x: i32[]): void { x.push(9); }
export function main(): i32 {
  const a: i32[] = [1, 2];
  const rs = readSpan(a, 0 as u32, 2 as u32);
  return run1(() => {
    pushIt(a);
    return run2(() => rs[0]);
  });
}`,
				code: "r01-span-borrow-conflict",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, tc.code) {
					t.Fatalf("expected %s, got status=%s diags=%+v", tc.code, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. Finding 2 (Critical): Reassignments to captured local variables (`env_var`)
	t.Run("captured_env_var_reassignment_soundness", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "captured_mutspan_reassigned_in_declaring_fn",
				src: `
function useC(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const ys: i32[] = [3, 4];
  let ms = mutSpan(ys, 0 as u32, 1 as u32);
  ms = mutSpan(xs, 0 as u32, 2 as u32);
  const v = useC(() => ms[0]);
  xs.push(5);
  return ms[0] + v;
}`,
			},
			{
				name: "captured_readspan_reassigned_in_declaring_fn",
				src: `
function run(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const ys: i32[] = [3, 4];
  let rs = readSpan(ys, 0 as u32, 1 as u32);
  rs = readSpan(xs, 0 as u32, 2 as u32);
  const v = run(() => rs[0]);
  xs.push(5);
  return rs[0] + v;
}`,
			},
			{
				name: "captured_mutspan_reassigned_inside_sync_callback",
				src: `
function run(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const ys: i32[] = [3, 4];
  let ms = mutSpan(ys, 0 as u32, 1 as u32);
  run(() => { ms = mutSpan(xs, 0 as u32, 2 as u32); return 0; });
  xs.push(5);
  return ms[0];
}`,
			},
			{
				name: "captured_nullable_mutspan_assigned_inside_sync_callback",
				src: `
function run(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  let ms: Span<i32> | null = null;
  run(() => { ms = mutSpan(xs, 0 as u32, 2 as u32); return 0; });
  xs.push(5);
  return ms !== null ? ms[0] : 0;
}`,
			},
			{
				name: "sync_captured_array_alias_reassigned_before_borrow",
				src: `
function runSync(cb: () => i32): i32 { return cb(); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const ys: i32[] = [3, 4];
  let alias = ys;
  const v = runSync(() => alias[0]);
  alias = xs;
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  alias.push(5);
  return rs[0] + v;
}`,
			},
		}
		for _, tc := range rejects {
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

	// 3. Finding 3 (High): Ambient `declare class` methods, static methods, constructors, and wrapper helpers
	t.Run("ambient_declare_class_borrow_conflict_checks", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "ambient_instance_method",
				src: `
declare class Host { mutate(xs: i32[]): void; }
export function main(h: Host): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  h.mutate(xs);
  return rs[0];
}`,
			},
			{
				name: "ambient_static_method",
				src: `
declare class Host { static mut(xs: i32[]): void; }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  Host.mut(xs);
  return rs[0];
}`,
			},
			{
				name: "ambient_constructor",
				src: `
declare class Host { constructor(xs: i32[]); }
export function main(): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const _h = new Host(xs);
  return rs[0];
}`,
			},
			{
				name: "wrapper_calling_ambient_method",
				src: `
declare class Host { mutate(xs: i32[]): void; }
function helper(h: Host, xs: i32[]): void { h.mutate(xs); }
export function main(h: Host): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  helper(h, xs);
  return rs[0];
}`,
			},
		}
		for _, tc := range rejects {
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

	// 4. Finding 4 (Medium): Multi-level nested sync HOF callbacks preserve disjoint local array precision
	t.Run("multilevel_nested_sync_hof_disjoint_local_arrays_precision", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function runSync1(cb: () => i32): i32 { return cb(); }
function runSync2(cb: () => i32): i32 { return cb(); }
export function okDirectNested(): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const ms = mutSpan(a, 0 as u32, 2 as u32);
  return runSync1(() => runSync2(() => { b.push(5); return ms[0]; }));
}
export function okIntermediateCapturesDisjointArray(): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const rs = readSpan(a, 0 as u32, 2 as u32);
  return runSync1(() => {
    const _keepB = b[0];
    return _keepB + runSync2(() => { b.push(5); return rs[0]; });
  });
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected multi-level nested sync HOF on disjoint local arrays to pass, got %+v", okResp.Diagnostics)
		}
	})
}

func TestTsfgReview49AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Shadowed local variable names preserve outer span liveness & owners
	t.Run("shadowed_local_var_preserves_outer_span_liveness", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "shadowed_scalar_var_in_inner_block",
				src: `
export function bad(cond: bool): i32 {
  const arr: i32[] = [1, 2];
  const s = readSpan(arr, 0 as u32, 2 as u32);
  if (cond) {
    arr.push(9);
    const s: i32 = 42;
    const _v = s;
  }
  return s[0];
}`,
			},
			{
				name: "shadowed_span_borrowing_different_array",
				src: `
export function bad(cond: bool): i32 {
  const a1: i32[] = [1, 2];
  const a2: i32[] = [3, 4];
  const s = readSpan(a1, 0 as u32, 2 as u32);
  if (cond) {
    a1.push(9);
    const s = readSpan(a2, 0 as u32, 2 as u32);
    const _v = s[0];
  }
  return s[0];
}`,
			},
		}
		for _, tc := range rejects {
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
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
export function ok(cond: bool): i32 {
  const a1: i32[] = [1, 2];
  const a2: i32[] = [3, 4];
  const s = readSpan(a1, 0 as u32, 2 as u32);
  if (cond) {
    a2.push(9);
    const s = readSpan(a2, 0 as u32, 2 as u32);
    const _v = s[0];
  }
  return s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint shadowed span positive control to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. Critical-2: Sync HOF callbacks assigning closure-local or callback-param spans into outer captured env_vars
	t.Run("sync_hof_captured_env_var_span_exit_liveness_and_local_escape", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "sync_closure_local_arr_captured_span_and_push",
				src: `
export function bad(): i32 {
  let sp: ReadSpan<i32> | null = null;
  [0].forEach((_x: i32) => {
    const localArr: i32[] = [1, 2];
    sp = readSpan(localArr, 0 as u32, 2 as u32);
    localArr.push(99);
  });
  return sp !== null ? sp[0] : 0;
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "sync_closure_local_arr_dangling_escape_without_push",
				src: `
export function bad(): i32 {
  let sp: ReadSpan<i32> | null = null;
  [0].forEach((_x: i32) => {
    const localArr: i32[] = [1, 2];
    sp = readSpan(localArr, 0 as u32, 2 as u32);
  });
  return sp !== null ? sp[0] : 0;
}`,
				code: "r01-span-escape",
			},
			{
				name: "sync_forEach_param_arr_captured_span_and_push",
				src: `
export function bad(): i32 {
  let sp: ReadSpan<i32> | null = null;
  const xs: i32[][] = [[1, 2]];
  xs.forEach((x: i32[]) => {
    sp = readSpan(x, 0 as u32, 2 as u32);
    x.push(99);
  });
  return sp !== null ? sp[0] : 0;
}`,
				code: "r01-span-borrow-conflict",
			},
		}
		for _, tc := range rejects {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, tc.code) {
					t.Fatalf("expected %s, got status=%s diags=%+v", tc.code, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 3. High-1: Virtual/union getters, setters, and specialized generic method overrides
	t.Run("virtual_getters_setters_and_generic_method_overrides", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "subclass_getter_override_mutates",
				src: `
class Base {
  get val(): i32 { return 1; }
}
class Sub extends Base {
  arr: i32[];
  constructor(arr: i32[]) { super(); this.arr = arr; }
  override get val(): i32 { this.arr.push(9); return 2; }
}
export function bad(flag: bool): i32 {
  const xs: i32[] = [1, 2];
  const b: Base = flag ? new Sub(xs) : new Base();
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const k = b.val;
  return rs[0] + k;
}`,
			},
			{
				name: "union_setter_mutates",
				src: `
class A {
  arr: i32[];
  constructor(arr: i32[]) { this.arr = arr; }
  set val(v: i32) { this.arr.push(v); }
}
class B {
  arr: i32[];
  constructor(arr: i32[]) { this.arr = arr; }
  set val(v: i32) { this.arr.push(v); }
}
export function bad(flag: bool): i32 {
  const xs: i32[] = [1, 2];
  const ab: A | B = flag ? new A(xs) : new B(xs);
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  ab.val = 9;
  return rs[0];
}`,
			},
			{
				name: "generic_method_override_mutates",
				src: `
class Base {
  m<T>(x: T): T { return x; }
}
class Sub extends Base {
  arr: i32[];
  constructor(arr: i32[]) { super(); this.arr = arr; }
  override m<T>(x: T): T { this.arr.push(9); return x; }
}
export function bad(flag: bool): i32 {
  const xs: i32[] = [1, 2];
  const b: Base = flag ? new Sub(xs) : new Base();
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  const v = b.m<i32>(1);
  return rs[0] + v;
}`,
			},
		}
		for _, tc := range rejects {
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

	// 4. Medium-1: non_null (`s!`) and cast (`s as Span<i32>`) mutable Span reborrow args (positive & double-alias negative)
	t.Run("non_null_and_cast_mutspan_reborrow_args", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function useMut(s: Span<i32>): void { s[0] = 10; }
export function okNonNull(): i32 {
  const arr: i32[] = [1, 2];
  const s: Span<i32> | null = mutSpan(arr, 0 as u32, 2 as u32);
  if (s !== null) {
    useMut(s!);
    return s![0];
  }
  return 0;
}
export function okCast(): i32 {
  const arr: i32[] = [1, 2];
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  useMut(s as Span<i32>);
  return s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected non_null/cast mutSpan reborrows to pass, got %+v", okResp.Diagnostics)
		}
		badResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad.ts",
			Files: []inputFile{{Path: "/src/bad.ts", Content: `
function takeTwo(a: Span<i32>, b: Span<i32>): i32 { a[0] = 1; return b[0]; }
export function bad(): i32 {
  const arr: i32[] = [1, 2];
  const s: Span<i32> | null = mutSpan(arr, 0 as u32, 2 as u32);
  if (s !== null) {
    return takeTwo(s!, s!);
  }
  return 0;
}`}},
		})
		if badResp.Status == "ok" || !hasDiagCode(badResp.Diagnostics, "r01-span-borrow-conflict") {
			t.Fatalf("expected takeTwo(s!, s!) to fail with r01-span-borrow-conflict, got status=%s diags=%+v", badResp.Status, badResp.Diagnostics)
		}
	})

	// 5. Medium-2: Non-nullish array unions (`i32[] | string`) borrow/escape checks and CFA narrowing
	t.Run("non_nullish_array_union_borrow_and_cfa_narrowing", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "union_with_array_passed_to_extern",
				src: `
declare function hostMut(v: i32[] | string): void;
export function bad(cond: bool): i32 {
  const xs: i32[] = [1, 2];
  const x: i32[] | string = cond ? xs : "hi";
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(x);
  return rs[0];
}`,
			},
			{
				name: "union_with_array_narrowed_by_typeof_and_mutated",
				src: `
export function bad(cond: bool): i32 {
  const xs: i32[] = [1, 2];
  const x: i32[] | string = cond ? xs : "hi";
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  if (typeof x !== "string") {
    x.push(9);
  }
  return rs[0];
}`,
			},
			{
				name: "unknown_holding_array_passed_to_extern",
				src: `
declare function hostMut(v: unknown): void;
export function bad(): i32 {
  const xs: i32[] = [1, 2];
  const u: unknown = xs;
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(u);
  return rs[0];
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

	// 6. Low-1: Constructor hot-reload signature tracking in `--tsfg-lsp-v1`
	t.Run("lsp_hot_reload_constructor_signature_tracking", func(t *testing.T) {
		src := "export class Vec2 {\n  x: f32;\n  constructor(x: f32) { this.x = x; }\n}\n"
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action:         "diagnostics",
			File:           "/src/vec.ts",
			Files:          map[string]string{"/src/vec.ts": src},
			PrevSignatures: map[string]string{"Vec2#constructor": "(i32)=>void"},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected lsp ok, got %+v", resp)
		}
		if got := resp.Signatures["Vec2#constructor"]; got != "(f32)=>void" {
			t.Fatalf("expected Vec2#constructor signature '(f32)=>void', got %q (all=%+v)", got, resp.Signatures)
		}
		foundWarn := false
		for _, d := range resp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				foundWarn = true
				break
			}
		}
		if !foundWarn {
			t.Fatalf("expected r09-hot-reload-signature-change warning for Vec2#constructor, got %+v", resp.Diagnostics)
		}
	})
}
