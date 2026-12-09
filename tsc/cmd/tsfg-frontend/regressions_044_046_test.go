// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 44-46).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview44AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1 + CRITICAL-2 + CRITICAL-3: elem_set span escape, unknown widening/cast/global/push escape, tuple span escape
	t.Run("span_escape_elem_set_unknown_widening_and_tuples", func(t *testing.T) {
		escapeCases := []struct {
			name string
			src  string
		}{
			{
				name: "elem_set_into_global_array_unknown",
				src: strings.Join([]string{
					`const gBox: Array<unknown> = [0 as i32];`,
					`export function main(): unknown {`,
					`  const arr: Array<i32> = [10, 20];`,
					`  gBox[0] = readSpan(arr, 0, 2);`,
					`  return gBox[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "return_via_unknown_local",
				src: strings.Join([]string{
					`export function leak(): unknown {`,
					`  const arr: Array<i32> = [1, 2];`,
					`  const s = readSpan(arr, 0, 1);`,
					`  const u: unknown = s;`,
					`  return u;`,
					`}`,
				}, "\n"),
			},
			{
				name: "assign_span_into_global_unknown",
				src: strings.Join([]string{
					`let gLeak: unknown = null;`,
					`export function leakGlobal(): i32 {`,
					`  const xs: Array<i32> = [1, 2, 3];`,
					`  gLeak = readSpan(xs, 0, 2);`,
					`  return 0;`,
					`}`,
				}, "\n"),
			},
			{
				name: "push_span_as_unknown_into_array",
				src: strings.Join([]string{
					`export function leakPush(): Array<unknown> {`,
					`  const arr: Array<i32> = [1, 2];`,
					`  const box: Array<unknown> = [];`,
					`  box.push(readSpan(arr, 0, 1) as unknown);`,
					`  return box;`,
					`}`,
				}, "\n"),
			},
			{
				name: "tuple_local_holding_readSpan",
				src: strings.Join([]string{
					`export function leak(): i32 {`,
					`  const arr: Array<i32> = [1, 2];`,
					`  const t: [ReadSpan<i32>, i32] = [readSpan(arr, 0, 1), 1];`,
					`  arr.push(3);`,
					`  return t[0][0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "tuple_destructure_holding_readSpan",
				src: strings.Join([]string{
					`export function leak(): i32 {`,
					`  const arr: Array<i32> = [1, 2];`,
					`  const [s, n]: [ReadSpan<i32>, i32] = [readSpan(arr, 0, 1), 1];`,
					`  arr.push(3);`,
					`  return s[0] + n;`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range escapeCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected r01-span-escape, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-span-escape" {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-span-escape, got %+v", tc.name, r.Diagnostics)
			}
		}
	})

	// 2. CRITICAL-4 + CRITICAL-5 + HIGH-1 + HIGH-2 + LOW-2: HOF heap/local/named callbacks, call_indirect, virtual interface, length++/+=, switch fallthrough
	t.Run("hof_indirect_virtual_length_inc_and_switch_fallthrough_borrows", func(t *testing.T) {
		conflictCases := []struct {
			name string
			src  string
		}{
			{
				name: "hof_mutates_this_xs_heap",
				src: strings.Join([]string{
					`class Holder {`,
					`  xs: Array<i32> = [1, 2, 3];`,
					`  go(): i32 {`,
					`    const s = readSpan(this.xs, 0, 2);`,
					`    const ys: Array<i32> = [10];`,
					`    ys.forEach((v) => { this.xs.push(v); });`,
					`    return s[0];`,
					`  }`,
					`}`,
					`export function main(): i32 { return new Holder().go(); }`,
				}, "\n"),
			},
			{
				name: "hof_stored_local_closure_cb",
				src: strings.Join([]string{
					`export function viaLocalCb(): i32 {`,
					`  const xs: Array<i32> = [1, 2];`,
					`  const cb = (_v: i32): void => { xs.push(1); };`,
					`  const s = readSpan(xs, 0, 2);`,
					`  const ys: Array<i32> = [10];`,
					`  ys.forEach(cb);`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "hof_named_module_fn_cb",
				src: strings.Join([]string{
					`const gArr: Array<i32> = [1, 2];`,
					`function pusher(_v: i32): void { gArr.push(3); }`,
					`export function viaNamedFn(): i32 {`,
					`  const s = readSpan(gArr, 0, 2);`,
					`  const ys: Array<i32> = [10];`,
					`  ys.forEach(pusher);`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "call_indirect_local_closure_mutating_capture",
				src: strings.Join([]string{
					`export function indirectClosure(): i32 {`,
					`  const xs: Array<i32> = [1, 2];`,
					`  const mut = (): void => { xs.push(99); };`,
					`  const s = readSpan(xs, 0, 1);`,
					`  mut();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "call_indirect_conditional_fn_var_mutating_global",
				src: strings.Join([]string{
					`const g: Array<i32> = [1, 2];`,
					`function f1(): void { g.push(1); }`,
					`function f2(): void {}`,
					`export function indirectFnVar(b: bool): i32 {`,
					`  const s = readSpan(g, 0, 1);`,
					`  const f = b ? f1 : f2;`,
					`  f();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "virtual_interface_dispatch_mutating_global",
				src: strings.Join([]string{
					`const g: Array<i32> = [1, 2];`,
					`interface Runner { run(): void; }`,
					`class BadRunner implements Runner { run(): void { g.push(99); } }`,
					`class GoodRunner implements Runner { run(): void {} }`,
					`export function ifaceCall(b: bool): i32 {`,
					`  const r: Runner = b ? new BadRunner() : new GoodRunner();`,
					`  const s = readSpan(g, 0, 1);`,
					`  r.run();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "postfix_length_inc_during_borrow",
				src: strings.Join([]string{
					`export function postInc(): i32 {`,
					`  const xs: Array<i32> = [1, 2, 3];`,
					`  const s = readSpan(xs, 0, 2);`,
					`  xs.length++;`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "prefix_length_inc_during_borrow",
				src: strings.Join([]string{
					`export function preInc(): i32 {`,
					`  const xs: Array<i32> = [1, 2, 3];`,
					`  const s = readSpan(xs, 0, 2);`,
					`  ++xs.length;`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "length_compound_add_during_borrow",
				src: strings.Join([]string{
					`export function addAssign(): i32 {`,
					`  const xs: Array<i32> = [1, 2, 3];`,
					`  const s = readSpan(xs, 0, 2);`,
					`  const d: u32 = 1;`,
					`  xs.length += d;`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "switch_fallthrough_push_into_default_span_use",
				src: strings.Join([]string{
					`export function main(k: i32): i32 {`,
					`  const xs: Array<i32> = [1, 2, 3];`,
					`  const s: ReadSpan<i32> = readSpan(xs, 0, 1);`,
					`  switch (k) {`,
					`    case 0:`,
					`      xs.push(4);`,
					`    default:`,
					`      return s[0];`,
					`  }`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range conflictCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-span-borrow-conflict" {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got %+v", tc.name, r.Diagnostics)
			}
		}

		// Positive controls:
		// 1) `xs.length += d` (with u32, no active borrow) succeeds cleanly (NOT bogus f64 vs u32)!
		// 2) `xs.length++` after borrow ends succeeds!
		// 3) Disjoint fresh local arrays inside sync HOF (`[10, 20].forEach(v => { b.push(v); sum += s[0]; })`) succeeds (LOW-2)!
		// 4) Non-fallthrough switch case (`case 0: xs.push(4); break; default: return s[0];`) succeeds!
		okSrc := strings.Join([]string{
			`export function okLengthCompound(): i32 {`,
			`  const xs: Array<i32> = [1, 2, 3];`,
			`  const d: u32 = 1;`,
			`  xs.length += d;`,
			`  xs.length--;`,
			`  return xs[0];`,
			`}`,
			`export function okDisjointSyncHof(): i32 {`,
			`  const a: Array<i32> = [1, 2];`,
			`  const b: Array<i32> = [3, 4];`,
			`  const s = readSpan(a, 0, 2);`,
			`  let sum: i32 = 0;`,
			`  [10, 20].forEach((v: i32): void => { b.push(v); sum = sum + s[0]; });`,
			`  return sum;`,
			`}`,
			`export function okSwitchBreak(k: i32): i32 {`,
			`  const xs: Array<i32> = [1, 2, 3];`,
			`  const s = readSpan(xs, 0, 1);`,
			`  switch (k) {`,
			`    case 0:`,
			`      xs.push(4);`,
			`      break;`,
			`    default:`,
			`      return s[0];`,
			`  }`,
			`  return xs[0];`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected valid length += u32, disjoint sync HOF, and switch-break cases to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 3. HIGH-3 + MEDIUM-1 + LOW-1: Nested alias union fallback, never assignment rejection, callable interface infer, non-infer rest rejection
	t.Run("nested_alias_union_never_assign_call_sig_infer_and_concrete_rest", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "nested_alias_union_mismatch_resolves_never_and_rejects_f32_init",
				src: strings.Join([]string{
					`type Pair<X, Y> = { a: X | null; b: Y };`,
					`type Ex<T> = T extends Pair<i8, infer R> ? R : never;`,
					`export function badMatch(): i32 {`,
					`  const v: Ex<{ a: i32 | null; b: f32 }> = 1.5 as f32;`,
					`  return 0;`,
					`}`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "never_var_init_rejected",
				src: strings.Join([]string{
					`type PairPlain<X, Y> = { a: X; b: Y };`,
					`type ExPlain<T> = T extends PairPlain<i8, infer R> ? R : never;`,
					`export function neverLeak(): f32 {`,
					`  const v: ExPlain<{ a: i32; b: f32 }> = 1.5 as f32;`,
					`  return v;`,
					`}`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "conditional_extends_concrete_rest_without_infer_rejected",
				src:  `type Check<T> = T extends (...args: i32[]) => void ? i16 : i32; export function f(x: Check<() => void>): i16 | i32 { return x; }`,
				code: "r01-unsupported-rest",
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected %s, got status=ok", tc.name, tc.code)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.code {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected %s, got %+v", tc.name, tc.code, r.Diagnostics)
			}
		}

		// Positive controls: callable interface `{ (x: i8): infer R }` resolves to exact `f32`, and matching Pair<i8, infer R> resolves to `f32`!
		okSrc := strings.Join([]string{
			`type RetOf<F> = F extends { (x: i8): infer R } ? R : never;`,
			`export function callSigMatch(): f32 {`,
			`  const v: RetOf<{ (x: i8): f32 }> = 1.5 as f32;`,
			`  return v;`,
			`}`,
			`type Pair<X, Y> = { a: X | null; b: Y };`,
			`type Ex<T> = T extends Pair<i8, infer R> ? R : never;`,
			`export function pairMatch(): f32 {`,
			`  const v: Ex<{ a: i8 | null; b: f32 }> = 2.5 as f32;`,
			`  return v;`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected CallSignature infer and matching Pair<i8, infer R> to pass, got %+v", okResp.Diagnostics)
		}
		fnByName := map[string]tsfgHirFunction{}
		for _, fn := range okResp.Program.Functions {
			fnByName[fn.Name] = fn
		}
		if fn := fnByName["callSigMatch"]; len(fn.Body) == 0 || fn.Body[0].Type != "f32" {
			t.Fatalf("expected callSigMatch local `v` to have concrete HIR type `f32` (not `unknown`), got %+v", fn.Body)
		}
		if fn := fnByName["pairMatch"]; len(fn.Body) == 0 || fn.Body[0].Type != "f32" {
			t.Fatalf("expected pairMatch local `v` to have concrete HIR type `f32`, got %+v", fn.Body)
		}
	})

	// 4. MEDIUM-2: Case-insensitive Windows drive-letter & directory casing in multi-file HIR & LSP
	t.Run("windows_case_insensitive_drive_and_dir_paths", func(t *testing.T) {
		mainSrc := "import { mul } from \"./lib\";\nexport function run(): i32 { return mul(3, 4); }\n"
		libSrc := "export function mul(a: i32, b: i32): i32 { return a * b; }\n"
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: `E:\Work\App\main.ts`,
			Files: []inputFile{
				{Path: `E:\Work\App\main.ts`, Content: mainSrc},
				{Path: `e:/work/app/lib.ts`, Content: libSrc},
			},
		})
		if hirResp.Status != "ok" {
			t.Fatalf("expected case-insensitive Windows multi-file HIR compile to pass, got %+v", hirResp.Diagnostics)
		}
		defResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action:    "definition",
			File:      `e:\work\app\main.ts`,
			Line:      1,
			Character: 37, // `mul`
			Files: map[string]string{
				`E:\Work\App\main.ts`: mainSrc,
				`e:/work/app/lib.ts`:  libSrc,
			},
		})
		if defResp.Status != "ok" || defResp.Definition == nil {
			t.Fatalf("expected case-insensitive Windows LSP definition to succeed, got %+v", defResp)
		}
		if !strings.EqualFold(defResp.Definition.File, "E:/Work/App/lib.ts") {
			t.Fatalf("expected definition in lib.ts, got %q", defResp.Definition.File)
		}
	})
}

func TestTsfgReview45AdversarialRegressions(t *testing.T) {
	// 1. C1: Closures capturing ReadSpan/Span cannot escape via `new` constructor wrapper or tuple helper
	t.Run("closure_span_escape_via_new_ctor_and_tuple_helper", func(t *testing.T) {
		escapeCases := []struct {
			name string
			src  string
		}{
			{
				name: "wrapNew_ctor_escape",
				src: strings.Join([]string{
					`class CbBox { fn: () => i32; constructor(fn: () => i32) { this.fn = fn; } }`,
					`function wrapNew(fn: () => i32): CbBox { return new CbBox(fn); }`,
					`export function f(xs: i32[]): CbBox {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  return wrapNew(() => s[0]);`,
					`}`,
				}, "\n"),
			},
			{
				name: "wrapTuple_escape",
				src: strings.Join([]string{
					`function wrapTuple(fn: () => i32): () => i32 {`,
					`  const t: [() => i32, i32] = [fn, 1];`,
					`  return t[0];`,
					`}`,
					`export function f(xs: i32[]): () => i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  return wrapTuple(() => s[0]);`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range escapeCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected r01-span-escape, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-span-escape" {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-span-escape, got %+v", tc.name, r.Diagnostics)
			}
		}
	})

	// 2. C2 + C3 + H1 + H2: Heap-stored local arrays, multi-level closures/HOFs, try/catch/finally liveness, exclusive mutSpan
	t.Run("heap_local_escape_multilevel_closures_try_finally_and_exclusive_mutspan", func(t *testing.T) {
		conflictCases := []struct {
			name string
			src  string
		}{
			{
				name: "C2_virtual_interface_dispatch_on_heap_escaped_local_array",
				src: strings.Join([]string{
					`interface Mut { go(): void; }`,
					`class Noop implements Mut { go(): void {} }`,
					`class Killer implements Mut { xs: i32[]; constructor(xs: i32[]) { this.xs = xs; } go(): void { this.xs.push(99); } }`,
					`export function bad(flag: bool): i32 {`,
					`  const arr: i32[] = [1, 2, 3];`,
					`  const m: Mut = flag ? new Killer(arr) : new Noop();`,
					`  const s = readSpan(arr, 0, 2);`,
					`  m.go();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "C2_concrete_ctor_stored_local_array_method_mut",
				src: strings.Join([]string{
					`class Killer { xs: i32[]; constructor(xs: i32[]) { this.xs = xs; } go(): void { this.xs.push(99); } }`,
					`export function bad(): i32 {`,
					`  const arr: i32[] = [1, 2, 3];`,
					`  const k = new Killer(arr);`,
					`  const s = readSpan(arr, 0, 2);`,
					`  k.go();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "C2_prop_set_stored_local_array_method_mut",
				src: strings.Join([]string{
					`class Box { xs: i32[] = []; mutate(): void { this.xs.push(9); } }`,
					`export function bad(): i32 {`,
					`  const arr: i32[] = [1, 2, 3];`,
					`  const b = new Box();`,
					`  b.xs = arr;`,
					`  const s = readSpan(arr, 0, 2);`,
					`  b.mutate();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "C2_interface_arrow_field_dispatch_on_escaped_local_array",
				src: strings.Join([]string{
					`interface Mut { go: () => void; }`,
					`class Killer implements Mut {`,
					`  xs: i32[];`,
					`  go: () => void;`,
					`  constructor(xs: i32[]) { this.xs = xs; this.go = (): void => { this.xs.push(1); }; }`,
					`}`,
					`export function bad(): i32 {`,
					`  const arr: i32[] = [1, 2, 3];`,
					`  const m: Mut = new Killer(arr);`,
					`  const s = readSpan(arr, 0, 2);`,
					`  m.go();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "C3_nested_sync_hof_pushes_outer_borrowed_array",
				src: strings.Join([]string{
					`export function bad(xs: i32[], ys: i32[], zs: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  ys.forEach(() => { zs.forEach(() => { xs.push(99); }); });`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "C3_multilevel_local_closure_helper_chain",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  const fn1 = (): void => { const fn2 = (): void => { xs.push(1); }; fn2(); };`,
					`  fn1();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "H1_try_return_finally_uses_span",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  try { xs.push(99); return 0; } finally { const v = s[0]; if (v > 0) {} }`,
					`}`,
				}, "\n"),
			},
			{
				name: "H1_try_throw_catch_uses_span",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  try { xs.push(99); throw 1; } catch (_e) { return s[0]; }`,
					`}`,
				}, "\n"),
			},
			{
				name: "H1_try_throw_finally_uses_span",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  try { xs.push(99); throw 1; } finally { const v = s[0]; if (v > 0) {} }`,
					`}`,
				}, "\n"),
			},
			{
				name: "H2_closure_capture_local_alias_mutSpan",
				src: strings.Join([]string{
					`export function bad(xs: i32[], ys: i32[]): i32 {`,
					`  const s = readSpan(xs, 0, 2);`,
					`  const alias = xs;`,
					`  ys.forEach(() => { const alias2 = alias; const m = mutSpan(alias2, 0, 2); m[0] = 77; });`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "H2_global_mutSpan_helper_during_readSpan",
				src: strings.Join([]string{
					`const gArr: i32[] = [1, 2, 3];`,
					`function touchGlobal(): void { const m = mutSpan(gArr, 0, 2); m[0] = 5; }`,
					`export function bad(): i32 {`,
					`  const s = readSpan(gArr, 0, 2);`,
					`  touchGlobal();`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "H2_param_readSpan_helper_during_mutSpan",
				src: strings.Join([]string{
					`function peek(a: i32[]): i32 { const r = readSpan(a, 0, 1); return r[0]; }`,
					`export function bad(xs: i32[]): i32 {`,
					`  const m = mutSpan(xs, 0, 2);`,
					`  const p = peek(xs);`,
					`  m[0] = p + 1;`,
					`  return m[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "H2_direct_elem_set_during_active_mutSpan",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const m = mutSpan(xs, 0, 2);`,
					`  xs[0] = 99;`,
					`  return m[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "H2_direct_elem_get_during_active_mutSpan",
				src: strings.Join([]string{
					`export function bad(xs: i32[]): i32 {`,
					`  const m = mutSpan(xs, 0, 2);`,
					`  const x = xs[0];`,
					`  return m[0] + x;`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range conflictCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-span-borrow-conflict" {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got %+v", tc.name, r.Diagnostics)
			}
		}

		// Positive controls: serial xs[0] = 99 during ReadSpan, xs[0] AFTER mutSpan last use, try/finally with no post-push span use!
		okSrc := strings.Join([]string{
			`export function okReadSpanSerialWrite(xs: i32[]): i32 {`,
			`  const r = readSpan(xs, 0, 2);`,
			`  xs[0] = 99;`,
			`  return r[0];`,
			`}`,
			`export function okMutSpanAfterLastUse(xs: i32[]): i32 {`,
			`  const m = mutSpan(xs, 0, 2);`,
			`  m[0] = 42;`,
			`  return xs[0];`,
			`}`,
			`export function okTryFinallyAfterLastUse(xs: i32[]): i32 {`,
			`  const s = readSpan(xs, 0, 2);`,
			`  const v = s[0];`,
			`  try { xs.push(99); return v; } finally { xs.push(100); }`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected ADR-0020 positive controls to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 3. H3: Conditional/infer union patterns (nested alias union & direct union) and tuple rest patterns (`...T[]`, `...infer Rest`)
	t.Run("infer_union_patterns_and_tuple_rest_patterns", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type Pair<X, Y> = { a: X | null; b: Y };`,
			`type FirstA<T> = T extends Pair<infer A, infer _B> ? A : never;`,
			`type SecondB<T> = T extends Pair<infer _A, infer B> ? B : never;`,
			`type UnwrapNull<T> = T extends (infer U | null) ? U : never;`,
			`type Head<T> = T extends [infer H, ...i32[]] ? H : never;`,
			`type Tail<T> = T extends [infer _H, ...infer R] ? R : never;`,
			`export function f1(): FirstA<{ a: i8 | null; b: f32 }> { return 7 as i8; }`,
			`export function f2(): SecondB<{ a: i8 | null; b: f32 }> { return 1.5 as f32; }`,
			`export function f3(): UnwrapNull<i16 | null> { return 42 as i16; }`,
			`export function f4(): Head<[i8, i32, i32]> { return 3 as i8; }`,
			`export function f5(): Tail<[i8, i32, f32]> { return [1, 2.0 as f32]; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected union & tuple rest infer patterns to pass, got %+v", resp.Diagnostics)
		}
		fnByName := map[string]tsfgHirFunction{}
		for _, fn := range resp.Program.Functions {
			fnByName[fn.Name] = fn
		}
		if fnByName["f1"].ReturnType != "i8" {
			t.Fatalf("expected f1 return `i8`, got %q", fnByName["f1"].ReturnType)
		}
		if fnByName["f2"].ReturnType != "f32" {
			t.Fatalf("expected f2 return `f32`, got %q", fnByName["f2"].ReturnType)
		}
		if fnByName["f3"].ReturnType != "i16" {
			t.Fatalf("expected f3 return `i16`, got %q", fnByName["f3"].ReturnType)
		}
		if fnByName["f4"].ReturnType != "i8" {
			t.Fatalf("expected f4 return `i8`, got %q", fnByName["f4"].ReturnType)
		}
		if fnByName["f5"].ReturnType != "[i32,f32]" {
			t.Fatalf("expected f5 return `[i32,f32]`, got %q", fnByName["f5"].ReturnType)
		}
		// Negative control: Head<[i8, f32]> must NOT match `[infer H, ...i32[]]` -> evaluates to `never`!
		badHead := compileHirTest(t, inputFile{
			Path:    "/src/main.ts",
			Content: "type Head<T> = T extends [infer H, ...i32[]] ? H : never;\nexport function g(): Head<[i8, f32]> { return 1 as i8; }",
		})
		if badHead.Status == "ok" {
			t.Fatalf("expected Head<[i8, f32]> to resolve to never and reject i8 return")
		}
	})

	// 4. M1: Case-insensitive Windows import graph & InitOrder preservation (`./SUB/dep`, `../OTHERDIR/z_lib`)
	t.Run("windows_case_insensitive_module_imports_and_init_order", func(t *testing.T) {
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "e:/work/app/main.ts",
			Files: []inputFile{
				{Path: "e:/work/app/main.ts", Content: "import { x } from './SUB/dep';\nimport { z } from '../OTHERDIR/z_lib';\nexport function f(): i32 { return x + z; }\n"},
				{Path: "E:/Work/App/sub/dep.ts", Content: "export const x: i32 = 10;\n"},
				{Path: "E:/Work/OtherDir/z_lib.ts", Content: "export const z: i32 = 20;\n"},
			},
		})
		if hirResp.Status != "ok" {
			t.Fatalf("expected Windows mixed-case multi-dir compile to succeed, got %+v", hirResp.Diagnostics)
		}
		var mainMod *tsfgHirModule
		for i := range hirResp.Program.Modules {
			if strings.EqualFold(hirResp.Program.Modules[i].Path, "E:/work/app/main.ts") {
				mainMod = &hirResp.Program.Modules[i]
				break
			}
		}
		if mainMod == nil {
			t.Fatalf("main module not found in %+v", hirResp.Program.Modules)
		}
		if len(mainMod.Imports) != 2 {
			t.Fatalf("expected 2 resolved imports on Windows mixed-case paths, got %+v", mainMod.Imports)
		}
		// Verify InitOrder places both dependencies BEFORE main.ts!
		if len(hirResp.Program.InitOrder) != 3 || !strings.Contains(strings.ToLower(hirResp.Program.InitOrder[2]), "main.ts") {
			t.Fatalf("expected dep & z_lib before main.ts in InitOrder, got %+v", hirResp.Program.InitOrder)
		}
		if len(hirResp.Program.Exports) == 0 {
			t.Fatalf("expected root exports populated on Windows mixed-case path, got %+v", hirResp.Program.Exports)
		}
	})
}

func TestTsfgReview46AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	// 1. C1: Sync HOFs, method HOFs, nested sync closures, heap-box sync callbacks, and indirect calls mutating active-borrow owners
	t.Run("sync_hof_and_indirect_call_borrow_soundness", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "direct_sync_hof_mutating_captured_array",
				src: `
function runSync(cb: () => void): void { cb(); }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  runSync(() => { xs.push(4); });
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "class_method_hof_mutating_captured_array",
				src: `
class Runner {
  run(cb: () => void): void { cb(); }
}
export function bad(): i32 {
  const r = new Runner();
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  r.run(() => { xs.push(4); });
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "nested_sync_closures_mutating_captured_array",
				src: `
function runSync(cb: () => void): void { cb(); }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  runSync(() => { runSync(() => { xs.pop(); }); });
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "sync_closure_mutating_heap_box",
				src: `
class Box {
  xs: i32[];
  constructor(xs: i32[]) { this.xs = xs; }
}
function runSync(cb: () => void): void { cb(); }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const b = new Box(xs);
  const s: ReadSpan<i32> = xs;
  runSync(() => { b.xs.push(4); });
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "sync_closure_decrementing_length",
				src: `
function runSync(cb: () => void): void { cb(); }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  runSync(() => { xs.length--; });
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "ternary_closure_passed_to_sync_hof",
				src: `
function apply(f: () => void): void { f(); }
export function bad(flag: bool): i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  apply(flag ? (() => { xs.push(4); }) : (() => {}));
  return s[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "unknown_indirect_callback_passed_to_hof_on_heap_escaped_array",
				src: `
class Box {
  xs: i32[];
  constructor(xs: i32[]) { this.xs = xs; }
}
function apply(f: () => void): void { f(); }
export function bad(cb: () => void): i32 {
  const xs: i32[] = [1, 2, 3];
  const b = new Box(xs);
  const s: ReadSpan<i32> = xs;
  apply(cb);
  return s[0] + b.xs[0];
}`,
				code: "r01-span-borrow-conflict",
			},
			{
				name: "hof_passing_array_param_to_mutating_callback",
				src: `
function withArr(a: i32[], cb: (v: i32[]) => void): void { cb(a); }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  withArr(xs, (v: i32[]) => { v.push(4); });
  return s[0];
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

		// Positive control: harmless sync HOF closure must still be accepted even on parameter arrays.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function runSync(cb: () => void): void { cb(); }
export function ok(xs: i32[]): i32 {
  const s: ReadSpan<i32> = xs;
  let acc: i32 = 0;
  runSync(() => { acc = acc + 1; });
  return s[0] + acc;
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected harmless sync HOF to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. C2: Comma sequence expression `(g = 1, cb)` escape detection
	t.Run("seq_expr_span_escape", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad.ts",
			Files: []inputFile{{Path: "/src/bad.ts", Content: `
let g: i32 = 0;
function leakViaSeq(cb: () => i32): () => i32 { return (g = 1, cb); }
export function bad(): () => i32 {
  const xs: i32[] = [1, 2, 3];
  const s: ReadSpan<i32> = xs;
  return leakViaSeq(() => s[0]);
}`}},
		})
		if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape for seq escape, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})

	// 3. H1: Exclusive Span<T> aliasing via copy, ReadSpan narrowing, duplicate call args, helper elem access, and reverse()
	t.Run("exclusive_mutspan_aliasing_and_elem_access", func(t *testing.T) {
		rejects := []struct {
			name string
			src  string
		}{
			{
				name: "span_copy_while_live",
				src: `
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms1: Span<i32> = xs;
  const ms2: Span<i32> = ms1;
  ms2[0] = 10;
  return ms1[0];
}`,
			},
			{
				name: "span_narrow_to_readspan_while_live",
				src: `
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  const rs: ReadSpan<i32> = ms;
  ms[0] = 5;
  return rs[0] + ms[0];
}`,
			},
			{
				name: "duplicate_mutspan_call_args",
				src: `
function swapWrite(a: Span<i32>, b: Span<i32>): i32 {
  a[0] = 1;
  return b[0];
}
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  return swapWrite(ms, ms);
}`,
			},
			{
				name: "duplicate_array_coerced_to_two_mutspans_without_local_span",
				src: `
function swapWrite(a: Span<i32>, b: Span<i32>): i32 {
  a[0] = 1;
  return b[0];
}
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  return swapWrite(xs, xs);
}`,
			},
			{
				name: "array_and_mutspan_alias_passed_together",
				src: `
function f(a: i32[], ms: Span<i32>): i32 {
  ms[0] = 99;
  return a[0];
}
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  return f(xs, ms);
}`,
			},
			{
				name: "helper_elem_write_while_mutspan_live",
				src: `
function writeZero(a: i32[]): void { a[0] = 7; }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  writeZero(xs);
  return ms[0];
}`,
			},
			{
				name: "helper_elem_read_while_mutspan_live",
				src: `
function readZero(a: i32[]): i32 { return a[0]; }
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  const v = readZero(xs);
  ms[0] = 5;
  return v + ms[0];
}`,
			},
			{
				name: "array_reverse_while_mutspan_live",
				src: `
export function bad(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  xs.reverse();
  return ms[0];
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

		// Positive controls: sequential reborrow `useSpan(ms); return ms[0]`, move `ms2 = ms1`, and helper write during ReadSpan.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function useSpan(s: Span<i32>): void { s[0] = 42; }
function writeZero(a: i32[]): void { a[0] = 7; }
export function okSequentialReborrow(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms: Span<i32> = xs;
  useSpan(ms);
  return ms[0];
}
export function okMoveSpan(): i32 {
  const xs: i32[] = [1, 2, 3];
  const ms1: Span<i32> = xs;
  const ms2: Span<i32> = ms1;
  ms2[0] = 10;
  return ms2[0];
}
export function okReadSpanHelperElemWrite(): i32 {
  const xs: i32[] = [1, 2, 3];
  const rs1: ReadSpan<i32> = xs;
  const rs2: ReadSpan<i32> = rs1;
  writeZero(xs);
  return rs1[0] + rs2[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected valid exclusive/read span positive controls to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 4. H2: `c.modules` slice reallocation must not drop `imports` or `globalIds` on earlier modules
	t.Run("modules_imports_and_global_ids_survive_slice_growth", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "e:/app/root.ts",
			Files: []inputFile{
				{Path: "E:/App/sub/dep.ts", Content: "export let x: i32 = 42;\n"},
				{Path: "e:/app/mid.ts", Content: "export { x } from './SUB/dep';\n"},
				{Path: "e:/app/root.ts", Content: "import { x } from './mid';\nexport function f(): i32 { return x; }\n"},
			},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected compile ok, got %+v", resp.Diagnostics)
		}
		var depMod, midMod, rootMod *tsfgHirModule
		for i := range resp.Program.Modules {
			p := strings.ToLower(resp.Program.Modules[i].Path)
			switch {
			case strings.HasSuffix(p, "/sub/dep.ts"):
				depMod = &resp.Program.Modules[i]
			case strings.HasSuffix(p, "/mid.ts"):
				midMod = &resp.Program.Modules[i]
			case strings.HasSuffix(p, "/root.ts"):
				rootMod = &resp.Program.Modules[i]
			}
		}
		if depMod == nil || midMod == nil || rootMod == nil {
			t.Fatalf("missing modules in %+v", resp.Program.Modules)
		}
		if len(depMod.GlobalIDs) != 1 {
			t.Fatalf("expected dep.ts to preserve 1 globalId, got %+v", depMod.GlobalIDs)
		}
		if len(midMod.Imports) != 1 {
			t.Fatalf("expected mid.ts to preserve 1 import, got %+v", midMod.Imports)
		}
		if len(rootMod.Imports) != 1 {
			t.Fatalf("expected root.ts to preserve 1 import, got %+v", rootMod.Imports)
		}
	})

	// 5. M1: Homomorphic mapped types over primitives/scalars, unions, arrays, and tuples preserve fixed-width scalar types
	t.Run("homomorphic_mapped_types_preserve_fixed_width_scalars", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/mapped.ts",
			Files: []inputFile{{Path: "/src/mapped.ts", Content: `
type DeepRO<T> = { readonly [K in keyof T]: DeepRO<T[K]> };
type RO<T> = { readonly [K in keyof T]: T[K] };
interface Leaf { n: i32; }
interface Node { child: Leaf; opt: Leaf | null; }
export function testDeepObj(n: DeepRO<Node>): i32 { return n.child.n; }
export function testDeepOpt(n: DeepRO<Node>): i32 { return n.opt !== null ? n.opt.n : 0; }
export function testROArr(xs: RO<i32[]>): i32 { return xs[0]; }
export function testDeepTuple(t: DeepRO<[i32, f16]>): f16 { return t[1]; }
`}},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected homomorphic mapped types over scalars/arrays/tuples to pass, got %+v", resp.Diagnostics)
		}
	})

	// 6. M2: LSP member completion on `b[0].`, `b[a.val].`, `mkArg(1).`, `mkArg(a.val).`, and `(a as Item).`
	t.Run("lsp_member_completion_after_brackets_and_parens", func(t *testing.T) {
		cases := []struct {
			name string
			line string
		}{
			{"elem_literal", "  b[0]."},
			{"elem_member_idx", "  b[a.val]."},
			{"call_literal_arg", "  mkArg(1)."},
			{"call_member_arg", "  mkArg(a.val)."},
			{"paren_as_cast", "  (u as Item)."},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				src := "class Item { val: i32 = 1; getVal(): i32 { return this.val; } }\n" +
					"function mkArg(n: i32): Item { return new Item(); }\n" +
					"export function probe(a: Item, b: Item[], u: unknown): void {\n" +
					tc.line + "\n}\n"
				lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action:    "completion",
					File:      "/src/comp.ts",
					Line:      3,
					Character: len(tc.line),
					Files:     map[string]string{"/src/comp.ts": src},
				})
				if lspResp.Status != "ok" {
					t.Fatalf("expected lsp ok, got %+v", lspResp)
				}
				labels := map[string]bool{}
				for _, it := range lspResp.Completions {
					labels[it.Label] = true
				}
				if !labels["val"] || !labels["getVal"] {
					t.Fatalf("expected Item members (val, getVal) for %q, got %+v", tc.line, lspResp.Completions)
				}
				if labels["toFixed"] {
					t.Fatalf("unexpected Number member toFixed for %q, got %+v", tc.line, lspResp.Completions)
				}
			})
		}
	})
}
