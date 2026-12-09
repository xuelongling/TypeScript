// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 50-52).
package main

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTsfgReview50AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Lexical shadowing in closure / sync HOF / for_of / catch / nested closure capture borrow checks
	t.Run("lexical_shadowing_closure_capture_borrow_checks", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "A1_shadow_scalar_closure_push",
				src: `
export function main(): i32 {
  { const x: string = "hello"; if (x.length > 100) { return 0; } }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const cl = (): void => { x.push(3); };
    cl();
    return s[0];
  }
}`,
			},
			{
				name: "A2_shadow_sibling_array_closure_push",
				src: `
export function main(): i32 {
  { const x: i32[] = [10, 20]; if (x.length > 100) { return 0; } }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const cl = (): void => { x.push(3); };
    cl();
    return s[0];
  }
}`,
			},
			{
				name: "A3_shadow_sync_hof_push",
				src: `
export function main(): i32 {
  { const x: string = "hello"; if (x.length > 100) { return 0; } }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const dummy: i32[] = [1];
    dummy.forEach((_: i32): void => { x.push(3); });
    return s[0];
  }
}`,
			},
			{
				name: "A6_shadow_for_of_closure_push",
				src: `
export function main(): i32 {
  const tmp: i32[] = [1];
  for (const x of tmp) { if (x > 100) { return 0; } }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const cl = (): void => { x.push(3); };
    cl();
    return s[0];
  }
}`,
			},
			{
				name: "A7_shadow_catch_closure_push",
				src: `
export function main(): i32 {
  try {
    if (1 > 2) { throw "err"; }
  } catch (x: unknown) {
    if (x === null) { return 0; }
  }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const cl = (): void => { x.push(3); };
    cl();
    return s[0];
  }
}`,
			},
			{
				name: "A8_shadow_nested_closure_push",
				src: `
export function main(): i32 {
  { const x: string = "hello"; if (x.length > 100) { return 0; } }
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const outer = (): void => {
      const inner = (): void => { x.push(3); };
      inner();
    };
    outer();
    return s[0];
  }
}`,
			},
		}
		for _, tc := range badCases {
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

		// Positive precision check: shadowed sibling block array mutation on disjoint container remains allowed
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
export function main(): i32 {
  const outer: i32[] = [10, 20];
  {
    const x: i32[] = [1, 2];
    const s: ReadSpan<i32> = readSpan(x, 0 as u32, 1 as u32);
    const cl = (): void => { outer.push(30); };
    cl();
    return s[0];
  }
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint sibling array closure push to succeed, got %+v", okResp.Diagnostics)
		}
	})

	// 2. Critical-2: Block-scoped transitive closure captures prevent span escape when intermediate closure has sibling shadow
	t.Run("transitive_capture_sibling_shadow_escape", func(t *testing.T) {
		badResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad.ts",
			Files: []inputFile{{Path: "/src/bad.ts", Content: `
let saved: (() => i32) | undefined = undefined;
export function main(): i32 {
  const arr: i32[] = [1, 2];
  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, 1 as u32);
  const d: i32[] = [1];
  const mid = (): i32 => {
    { const s: i32 = 42; if (s > 100) { return s; } }
    let acc: i32 = 0;
    d.forEach((_: i32): void => { acc = acc + s[0]; });
    return acc;
  };
  saved = mid;
  return s[0];
}`}},
		})
		if badResp.Status == "ok" || !hasDiagCode(badResp.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape for A5_transitive_shadow_escape, got status=%s diags=%+v", badResp.Status, badResp.Diagnostics)
		}

		// Positive check: when mid's OWN enclosing lexical scope shadows s, inner captures mid's local i32 (not outer ReadSpan), so mid may escape.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
let saved: (() => i32) | undefined = undefined;
export function main(): i32 {
  const arr: i32[] = [1, 2];
  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, 1 as u32);
  const d: i32[] = [1];
  const mid = (): i32 => {
    const s: i32 = 42;
    let acc: i32 = 0;
    d.forEach((_: i32): void => { acc = acc + s; });
    return acc;
  };
  saved = mid;
  return s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected legitimately shadowed local i32 closure to escape cleanly, got %+v", okResp.Diagnostics)
		}
	})

	// 3. High-1: Union accessor method_call & interface ++/-- / compound += active-borrow checks
	t.Run("union_and_interface_accessor_borrow_checks", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "C6_union_getter_mutates",
				src: `
class A { get val(): i32 { return 1; } }
class B {
  arr: i32[];
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { this.arr.push(1); return 2; }
}
export function main(flag: bool): i32 {
  const a: i32[] = [10, 20];
  const u: A | B = flag ? new A() : new B(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  const x = u.val;
  return s[0] + x;
}`,
			},
			{
				name: "C10_union_plusplus_setter_mutates",
				src: `
class A {
  v: i32 = 1;
  get val(): i32 { return this.v; }
  set val(x: i32) { this.v = x; }
}
class B {
  arr: i32[];
  v: i32 = 2;
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { return this.v; }
  set val(x: i32) { this.arr.push(x); this.v = x; }
}
export function main(flag: bool): i32 {
  const a: i32[] = [10, 20];
  const u: A | B = flag ? new A() : new B(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  u.val++;
  return s[0];
}`,
			},
			{
				name: "C14_union_compound_getter_mutates",
				src: `
class A {
  v: i32 = 1;
  get val(): i32 { return this.v; }
  set val(x: i32) { this.v = x; }
}
class B {
  arr: i32[];
  v: i32 = 2;
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { this.arr.push(1); return this.v; }
  set val(x: i32) { this.v = x; }
}
export function main(flag: bool): i32 {
  const a: i32[] = [10, 20];
  const u: A | B = flag ? new A() : new B(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  u.val += 5;
  return s[0];
}`,
			},
			{
				name: "C15_iface_prop_plusplus_mutates",
				src: `
interface IW { val: i32; }
class Sub implements IW {
  arr: i32[];
  v: i32 = 1;
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { return this.v; }
  set val(x: i32) { this.arr.push(x); this.v = x; }
}
export function main(): i32 {
  const a: i32[] = [10, 20];
  const w: IW = new Sub(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  w.val++;
  return s[0];
}`,
			},
			{
				name: "C16_iface_compound_getter_mutates",
				src: `
interface IW { val: i32; }
class Sub implements IW {
  arr: i32[];
  v: i32 = 1;
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { this.arr.push(1); return this.v; }
  set val(x: i32) { this.v = x; }
}
export function main(): i32 {
  const a: i32[] = [10, 20];
  const w: IW = new Sub(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  w.val += 5;
  return s[0];
}`,
			},
			{
				name: "C17_interproc_helper_union_getter",
				src: `
class A { get val(): i32 { return 1; } }
class B {
  arr: i32[];
  constructor(a: i32[]) { this.arr = a; }
  get val(): i32 { this.arr.push(1); return 2; }
}
function readVal(u: A | B): i32 { return u.val; }
export function main(flag: bool): i32 {
  const a: i32[] = [10, 20];
  const u: A | B = flag ? new A() : new B(a);
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  const x = readVal(u);
  return s[0] + x;
}`,
			},
		}
		for _, tc := range badCases {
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

		// Positive check: non-mutating union/interface getter/setter remain allowed while ReadSpan is live
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class A { val: i32 = 1; }
class B {
  v: i32 = 2;
  get val(): i32 { return this.v; }
  set val(x: i32) { this.v = x; }
}
export function main(flag: bool): i32 {
  const a: i32[] = [10, 20];
  const u: A | B = flag ? new A() : new B();
  const s: ReadSpan<i32> = readSpan(a, 0 as u32, 1 as u32);
  const x = u.val;
  u.val += 3;
  return s[0] + x;
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected harmless union accessor read/write to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 4. High-2: Recursive exprMayHoldArray & interprocedural unknown array flows
	t.Run("recursive_expr_may_hold_array_and_unknown_flows", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "U1_hostMut_ternary_unknown",
				src: `
declare function hostMut(v: unknown): void;
export function bad(cond: bool): i32 {
  const xs: i32[] = [1, 2];
  const u: unknown = cond ? xs : ("hi" as unknown);
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(u);
  return rs[0];
}`,
			},
			{
				name: "U2_hostMut_direct_ternary_unknown",
				src: `
declare function hostMut(v: unknown): void;
export function bad(cond: bool): i32 {
  const xs: i32[] = [1, 2];
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(cond ? xs : ("hi" as unknown));
  return rs[0];
}`,
			},
			{
				name: "U3_hostMut_nested_nullish_cast_unknown",
				src: `
declare function hostMut(v: unknown): void;
export function bad(): i32 {
  const xs: i32[] = [1, 2];
  const u: unknown = ((xs as unknown) ?? "hi") as unknown;
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(u);
  return rs[0];
}`,
			},
			{
				name: "U5_wrapper_ternary_unknown",
				src: `
declare function hostMut(v: unknown): void;
function wrapper(v: unknown): void { hostMut(v); }
export function bad(cond: bool): i32 {
  const xs: i32[] = [1, 2];
  const u: unknown = cond ? xs : ("hi" as unknown);
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  wrapper(u);
  return rs[0];
}`,
			},
			{
				name: "U6_hostMut_obj_field_unknown",
				src: `
declare function hostMut(v: unknown): void;
export function bad(): i32 {
  const xs: i32[] = [1, 2];
  const obj = { tag: xs as unknown };
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(obj.tag);
  return rs[0];
}`,
			},
			{
				name: "U7_seq_and_assign_unknown",
				src: `
declare function hostMut(v: unknown): void;
function noop(): void {}
export function bad(): i32 {
  const xs: i32[] = [1, 2];
  let tmp: i32[] = [9];
  const u: unknown = (noop(), (tmp = xs)) as unknown;
  const rs = readSpan(xs, 0 as u32, 2 as u32);
  hostMut(u);
  return rs[0] + tmp[0];
}`,
			},
		}
		for _, tc := range badCases {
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

	// 5. Low-1: LSP Vec2#constructor HIR lookup and defaulted integer literal inference (i32|undefined, not f64|undefined)
	t.Run("lsp_constructor_default_literal_signature", func(t *testing.T) {
		src := "export class Vec2 {\n  x: f32;\n  constructor(x: f32, scale = 1) { this.x = x * (scale as f32); }\n}\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/vec.ts",
			Files:  map[string]string{"/src/vec.ts": src},
		})
		if cleanResp.Status != "ok" {
			t.Fatalf("expected lsp ok, got %+v", cleanResp)
		}
		if got := cleanResp.Signatures["Vec2#constructor"]; got != "(f32,i32|undefined)=>void" {
			t.Fatalf("expected Vec2#constructor HIR signature '(f32,i32|undefined)=>void', got %q", got)
		}
		// Fallback path when sibling declaration has syntax error must also produce identical i32|undefined signature (no spurious warning)
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action:         "diagnostics",
			File:           "/src/vec.ts",
			Files:          map[string]string{"/src/vec.ts": src + "\nexport function broken("},
			PrevSignatures: cleanResp.Signatures,
		})
		if got := brokenResp.Signatures["Vec2#constructor"]; got != "(f32,i32|undefined)=>void" {
			t.Fatalf("expected fallback Vec2#constructor signature '(f32,i32|undefined)=>void', got %q", got)
		}
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected spurious r09-hot-reload-signature-change on unchanged Vec2#constructor: %+v", d)
			}
		}
	})
}

func TestTsfgReview51AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Block-level pre-declaration for hoisted nested functions, forward closures, same-block shadow, and for..of iterVars
	t.Run("hoisted_and_forward_closure_lexical_scoping", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "hoisted_nested_function_mutates_borrowed_array",
				src: `
export function t(): i32 {
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  function inner(): void { a.push(42); }
  inner();
  return s[0];
}`,
			},
			{
				name: "forward_arrow_before_local_array",
				src: `
export function t(): i32 {
  const f = (): void => { a.push(42); };
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  f();
  return s[0];
}`,
			},
			{
				name: "same_block_shadow_with_live_outer_span_mutates",
				src: `
export function testF1dLive(): i32 {
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  let res: i32 = 0;
  {
    const f = (): i32 => { a.push(99); return s; };
    const s: i32 = 42;
    res = f();
  }
  return res + s[0];
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") || hasDiagCode(resp.Diagnostics, "r01-span-escape") {
					t.Fatalf("expected r01-span-borrow-conflict (no span-escape), got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}

		// Positive check: testF1d (outer span s is dead before f(), inner s: i32 shadows outer s in same block -> valid, zero diagnostics)
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
export function testF1d(): i32 {
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  let res: i32 = 0;
  {
    const f = (): i32 => { a.push(99); return s; };
    const s: i32 = 42;
    res = f();
  }
  return res;
}
export function testForOfIterVars(): i32 {
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  const pairs: [i32, i32][] = [[1, 2]];
  let total: i32 = 0;
  for (const [s, y] of pairs) {
    const f = (): i32 => s + y;
    total = total + f();
  }
  return total + s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected same-block shadow and for..of iterVars shadow to succeed, got %+v", okResp.Diagnostics)
		}
	})

	// 2. High-1: Multi-arm union container heap keys (secondary arm `string[]` in `i32[] | string[]`)
	t.Run("union_container_multi_arm_heap_keys", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "secondary_arm_direct_pop",
				src: `
let esc: string[] = ["x"];
function escapeIt(): string[] { return esc; }
function getHolder(flag: bool): i32[] | string[] {
  if (flag) return [1, 2];
  return esc;
}
export function testA1b(): u32 {
  const s = readSpan(escapeIt(), 0 as u32, 1 as u32);
  getHolder(false).pop();
  return s.length;
}`,
			},
			{
				name: "secondary_arm_bound_local_pop",
				src: `
let esc: string[] = ["x"];
function escapeIt(): string[] { return esc; }
function getHolder(flag: bool): i32[] | string[] {
  if (flag) return [1, 2];
  return esc;
}
export function testA1bVar(): u32 {
  const s = readSpan(escapeIt(), 0 as u32, 1 as u32);
  const h = getHolder(false);
  h.pop();
  return s.length;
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

		// Positive precision check: disjoint f32[] heap span is not blocked by mutating i32[] | string[]
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
let escF: f32[] = [1.0 as f32];
let escS: string[] = ["x"];
function getF(): f32[] { return escF; }
function getHolder(flag: bool): i32[] | string[] {
  if (flag) return [1, 2];
  return escS;
}
export function testDisjoint(): u32 {
  const s = readSpan(getF(), 0 as u32, 1 as u32);
  getHolder(false).pop();
  return s.length;
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint f32[] span to pass against i32[] | string[] mutation, got %+v", okResp.Diagnostics)
		}
	})

	// 3. High-2: @value and @component classes in resolveAccessorTargets & resolveCallTargets
	t.Run("value_and_component_class_accessor_and_call_resolution", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "E4a_value_class_interface_setter_mutates",
				src: `
let g: i32[] = [10, 20];
function esc(): i32[] { return g; }
interface HasX { x: i32; }
@value class ValMut implements HasX {
  tag: i32 = 1;
  get x(): i32 { g.push(1); return this.tag; }
  set x(v: i32) { g.push(v); }
}
export function testE4a(obj: HasX): i32 {
  const s = readSpan(esc(), 0 as u32, 1 as u32);
  obj.x = 42;
  return s[0];
}`,
			},
			{
				name: "E4b_value_class_interface_getter_mutates",
				src: `
let g: i32[] = [10, 20];
function esc(): i32[] { return g; }
interface HasX { x: i32; }
@value class ValMut implements HasX {
  tag: i32 = 1;
  get x(): i32 { g.push(1); return this.tag; }
  set x(v: i32) { g.push(v); }
}
export function testE4b(obj: HasX): i32 {
  const s = readSpan(esc(), 0 as u32, 1 as u32);
  const y = obj.x;
  return s[0] + y;
}`,
			},
			{
				name: "component_class_interface_setter_mutates",
				src: `
let g: i32[] = [10, 20];
function esc(): i32[] { return g; }
interface HasX { x: i32; }
@component class CompMut implements HasX {
  tag: i32 = 1;
  get x(): i32 { return this.tag; }
  set x(v: i32) { g.push(v); }
}
export function testComp(obj: HasX): i32 {
  const s = readSpan(esc(), 0 as u32, 1 as u32);
  obj.x = 42;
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

		// Positive check: pure methods on @value class and @value union must not trigger false checkHeapConflict
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
@value class VA {
  x: i32 = 1;
  pure(n: i32): i32 { return this.x + n; }
}
@value class VB {
  y: i32 = 2;
  pure(n: i32): i32 { return this.y + n; }
}
let g: i32[] = [10, 20];
function esc(): i32[] { return g; }
export function testA5g(flag: bool): i32 {
  const s = readSpan(esc(), 0 as u32, 1 as u32);
  const v = new VA();
  const u: VA | VB = flag ? new VA() : new VB();
  return v.pure(1) + u.pure(2) + s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected pure @value class calls to succeed during active heap span, got %+v", okResp.Diagnostics)
		}
	})

	// 4. Medium-1: clLiveAtExit must not collide uncaptured outer span with inner shadowed span in sync HOF
	t.Run("sync_hof_shadowed_inner_span_liveness", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function use(x: i32): void {}
export function testA3a(): void {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const s = readSpan(a, 0 as u32, 1 as u32);
  [1].forEach((_v: i32): void => {
    const s = readSpan(b, 0 as u32, 1 as u32);
    use(s[0]);
    b.push(99);
  });
  use(s[0]);
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected shadowed inner span in sync HOF to allow post-last-use push, got %+v", okResp.Diagnostics)
		}

		// Negative check: when outer span IS captured and live after sync HOF, mutating outer array still fails
		badResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad.ts",
			Files: []inputFile{{Path: "/src/bad.ts", Content: `
function use(x: i32): void {}
export function testCapturedLive(): void {
  const a: i32[] = [1, 2];
  const s = readSpan(a, 0 as u32, 1 as u32);
  [1].forEach((_v: i32): void => {
    use(s[0]);
    a.push(99);
  });
  use(s[0]);
}`}},
		})
		if badResp.Status == "ok" || !hasDiagCode(badResp.Diagnostics, "r01-span-borrow-conflict") {
			t.Fatalf("expected captured outer span mutation in sync HOF to fail, got status=%s diags=%+v", badResp.Status, badResp.Diagnostics)
		}
	})

	// 5. Medium-2: LSP hot-reload fallback signature infers R01 integer literal returns for unannotated generic functions/getters
	t.Run("lsp_generic_unannotated_return_literal_inference", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function genericUnannot<T>(x: T) { return 42; }`,
			`export function genericId<T>(x: T) { return x; }`,
			`export class Box<T> {`,
			`  get count() { return 42; }`,
			`}`,
		}, "\n")
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/gen.ts",
			Files:  map[string]string{"/src/gen.ts": v1},
		})
		if r1.Status != "ok" {
			t.Fatalf("expected lsp ok, got %+v", r1)
		}
		if got := r1.Signatures["genericUnannot"]; got != "<T>(T)=>i32" {
			t.Fatalf("expected genericUnannot signature '<T>(T)=>i32', got %q", got)
		}
		if got := r1.Signatures["genericId"]; got != "<T>(T)=>T" {
			t.Fatalf("expected genericId signature '<T>(T)=>T', got %q", got)
		}
		if got := r1.Signatures["Box#get:count"]; got != "()=>i32" {
			t.Fatalf("expected Box#get:count signature '()=>i32', got %q", got)
		}
		v2 := strings.Replace(v1, "return 42;", "return 3.5;", 1)
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action:         "diagnostics",
			File:           "/src/gen.ts",
			Files:          map[string]string{"/src/gen.ts": v2},
			PrevSignatures: r1.Signatures,
		})
		if got := r2.Signatures["genericUnannot"]; got != "<T>(T)=>f64" {
			t.Fatalf("expected updated genericUnannot signature '<T>(T)=>f64', got %q", got)
		}
		foundWarn := false
		for _, d := range r2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				foundWarn = true
				break
			}
		}
		if !foundWarn {
			t.Fatalf("expected r09-hot-reload-signature-change when changing generic return 42 -> 3.5, got %+v", r2.Diagnostics)
		}
	})
}

func TestTsfgReview52AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: `case "assign":` in interprocedural & sync-closure borrow-summary root extractors
	t.Run("assign_expression_borrow_escape_tracking", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "interprocedural_assign_expr_hides_param_into_box",
				src: `
function hideInto(dst: i32[][], src: i32[]): void {
  let tmp: i32[] = [];
  dst[0] = (tmp = src);
}
export function test(): i32 {
  const box: i32[][] = [[]];
  const secret: i32[] = [42];
  hideInto(box, secret);
  const m = mutSpan(secret, 0 as u32, 1 as u32);
  const r = readSpan(box[0], 0 as u32, 1 as u32);
  return m[0] + r[0];
}`,
			},
			{
				name: "sync_closure_assign_expr_hides_capture_into_box",
				src: `
function applySync(f: (dst: i32[][]) => void, dst: i32[][]): void { f(dst); }
export function test(): i32 {
  const out: i32[][] = [[]];
  const secret: i32[] = [42];
  applySync((dst: i32[][]) => {
    let tmp: i32[] = [];
    dst[0] = (tmp = secret);
  }, out);
  const m = mutSpan(secret, 0 as u32, 1 as u32);
  const r = readSpan(out[0], 0 as u32, 1 as u32);
  return m[0] + r[0];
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

	// 2. Critical-2: Covariant ReadonlyArray element supertype aliasing (union, unknown, Base/Derived, Interface, Readonly<T>)
	t.Run("covariant_readonly_array_element_aliasing", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "readonly_union_elem_vs_mut_i32_array",
				src: `
function takeBoth(ro: ReadonlyArray<i32 | f64>, mut: i32[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0] = 99 as i32;
  return s1[0] + toI32(s2.length);
}
export function test(): i32 {
  const a: i32[] = [1];
  return takeBoth(a, a);
}`,
			},
			{
				name: "readonly_unknown_elem_vs_mut_i32_array",
				src: `
function takeBoth(ro: ReadonlyArray<unknown>, mut: i32[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0] = 99 as i32;
  return s1[0] + toI32(s2.length);
}
export function test(): i32 {
  const a: i32[] = [1];
  return takeBoth(a, a);
}`,
			},
			{
				name: "readonly_base_elem_vs_mut_derived_array",
				src: `
class Base { x: i32 = 1; }
class Derived extends Base { y: i32 = 2; }
function takeBoth(ro: ReadonlyArray<Base>, mut: Derived[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0].x = 99;
  return s1[0].x + toI32(s2.length);
}
export function test(): i32 {
  const d: Derived[] = [new Derived()];
  return takeBoth(d, d);
}`,
			},
			{
				name: "readonly_iface_elem_vs_mut_impl_array",
				src: `
interface HasX { x: i32; }
class Impl implements HasX { x: i32 = 1; }
function takeBoth(ro: ReadonlyArray<HasX>, mut: Impl[]): i32 {
  const s1 = mutSpan(mut, 0 as u32, 1 as u32);
  const s2 = readSpan(ro, 0 as u32, 1 as u32);
  s1[0].x = 99;
  return s1[0].x + toI32(s2.length);
}
export function test(): i32 {
  const arr: Impl[] = [new Impl()];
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

		// Positive precision check: disjoint classes (Cat[] vs Dog[]) and disjoint scalars (i32[] vs f32[]) stay non-overlapping
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class Cat { c: i32 = 1; }
class Dog { d: i32 = 2; }
export function okDisjoint(cats: ReadonlyArray<Cat>, dogs: Dog[], xs: i32[], fs: ReadonlyArray<f32>): i32 {
  const s1 = mutSpan(dogs, 0 as u32, 1 as u32);
  const s2 = readSpan(cats, 0 as u32, 1 as u32);
  const s3 = mutSpan(xs, 0 as u32, 1 as u32);
  const s4 = readSpan(fs, 0 as u32, 1 as u32);
  return s1[0].d + s2[0].c + s3[0] + toI32(s4.length);
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint class/scalar arrays to remain non-overlapping, got %+v", okResp.Diagnostics)
		}
	})

	// 3. Critical-3: readSpan / mutSpan on union array types must never default element type to i32
	t.Run("span_on_union_array_element_typing", func(t *testing.T) {
		badScalarUnion := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad.ts",
			Files: []inputFile{{Path: "/src/bad.ts", Content: `
export function test(arr: f64[] | f32[]): i32 {
  const s = readSpan(arr, 0 as u32, 1 as u32);
  return s[0] as i32;
}`}},
		})
		if badScalarUnion.Status == "ok" || !hasDiagCode(badScalarUnion.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for readSpan(f64[]|f32[]) cast to i32, got status=%s diags=%+v", badScalarUnion.Status, badScalarUnion.Diagnostics)
		}

		badMutRO := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_ro.ts",
			Files: []inputFile{{Path: "/src/bad_ro.ts", Content: `
export function test(arr: ReadonlyArray<f64> | f64[]): f64 {
  const s = mutSpan(arr, 0 as u32, 1 as u32);
  return s[0];
}`}},
		})
		if badMutRO.Status == "ok" || (!hasDiagCode(badMutRO.Diagnostics, "r01-span-readonly") && !hasDiagCode(badMutRO.Diagnostics, "TS2345")) {
			t.Fatalf("expected r01-span-readonly or TS2345 for mutSpan(ReadonlyArray<f64>|f64[]), got status=%s diags=%+v", badMutRO.Status, badMutRO.Diagnostics)
		}

		okSameElemUnion := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
export function test(arr: ReadonlyArray<f64> | f64[]): f64 {
  const s = readSpan(arr, 0 as u32, 1 as u32);
  return s[0];
}`}},
		})
		if okSameElemUnion.Status != "ok" {
			t.Fatalf("expected readSpan(ReadonlyArray<f64>|f64[]) to produce ReadSpan<f64> cleanly, got %+v", okSameElemUnion.Diagnostics)
		}
	})

	// 4. High-1: Intermediate !hasAnySpan sync closures must update owner tracking for fresh locals and shadowed bindings
	t.Run("intermediate_no_span_sync_closure_owner_propagation", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
function runSync(fn: () => void): void { fn(); }
export function testFreshDisjoint(): i32 {
  let out: i32 = 0;
  runSync(() => {
    const u: i32[] = [1, 2];
    const v: i32[] = [3, 4];
    runSync(() => {
      const s1 = mutSpan(u, 0 as u32, 1 as u32);
      const s2 = mutSpan(v, 0 as u32, 1 as u32);
      out = s1[0] + s2[0];
    });
  });
  return out;
}
export function testShadowedDisjointLocal(): i32 {
  const a: i32[] = [1, 2];
  const b: i32[] = [3, 4];
  const s = mutSpan(a, 0 as u32, 1 as u32);
  runSync(() => {
    const a = b;
    runSync(() => {
      const r = readSpan(a, 0 as u32, 1 as u32);
      const _ = r.length;
    });
  });
  return s[0];
}
export function testShadowedDisjointScalarParam(a: i32[], b: f32[]): i32 {
  const s = mutSpan(a, 0 as u32, 1 as u32);
  runSync(() => {
    const a = b;
    runSync(() => {
      const r = readSpan(a, 0 as u32, 1 as u32);
      const _ = r.length;
    });
  });
  return s[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected intermediate !hasAnySpan sync closures with disjoint arrays to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 5. High-2: Generic class `this` & fixed-width scalar fields/methods in LSP diagnostics and hover
	t.Run("lsp_generic_class_this_scalar_preservation", func(t *testing.T) {
		src := strings.Join([]string{
			`export class GenBox<T> {`,
			`  x: f32 = 1.5 as f32;`,
			`  v: T;`,
			`  constructor(v: T) { this.v = v; }`,
			`  getX() { return this.x; }`,
			`  getV() { return this.v; }`,
			`}`,
			`export function useBox(): f32 {`,
			`  const b = new GenBox<f32>(2.5 as f32);`,
			`  return b.getX() + b.getV();`,
			`}`,
		}, "\n")
		diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/genbox.ts",
			Files:  map[string]string{"/src/genbox.ts": src},
		})
		if diagResp.Status != "ok" {
			t.Fatalf("expected lsp diagnostics ok, got %+v", diagResp)
		}
		if got := diagResp.Signatures["GenBox#getX"]; got != "()=>f32" {
			t.Fatalf("expected GenBox#getX signature '()=>f32', got %q", got)
		}
		if got := diagResp.Signatures["GenBox#getV"]; got != "()=>T" {
			t.Fatalf("expected GenBox#getV signature '()=>T', got %q", got)
		}
		// Hover on `this.x` (line 4: `  getX() { return this.x; }`, col 23 is `x`)
		hoverThisX := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/genbox.ts", Line: 4, Character: 23,
			Files: map[string]string{"/src/genbox.ts": src},
		})
		if hoverThisX.Hover == nil || !strings.Contains(hoverThisX.Hover.Contents, "f32") || strings.Contains(hoverThisX.Hover.Contents, "f64") {
			t.Fatalf("expected hover on this.x in GenBox<T> to show f32, got %+v", hoverThisX.Hover)
		}
		// Hover on `b.getX()` (line 9: `  return b.getX() + b.getV();`, col 12 is `getX`)
		hoverGetX := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/genbox.ts", Line: 9, Character: 12,
			Files: map[string]string{"/src/genbox.ts": src},
		})
		if hoverGetX.Hover == nil || !strings.Contains(hoverGetX.Hover.Contents, "() => f32") {
			t.Fatalf("expected hover on b.getX() to show () => f32, got %+v", hoverGetX.Hover)
		}
	})

	// 6. Medium-1: Broken-syntax mid-edit inside unannotated generic function body must preserve old signature without spurious warning
	t.Run("lsp_broken_body_preserves_signature_without_warning", func(t *testing.T) {
		cleanSrc := `export function genBranch<T>(cond: bool, x: T) { if (cond) { return 1.5 as f32; } return 2.5 as f32; }`
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/br.ts",
			Files: map[string]string{"/src/br.ts": cleanSrc},
		})
		if got := cleanResp.Signatures["genBranch"]; got != "<T>(bool,T)=>f32" {
			t.Fatalf("expected clean genBranch signature '<T>(bool,T)=>f32', got %q", got)
		}
		brokenSrc := `export function genBranch<T>(cond: bool, x: T) { if (cond) { return 1.5 as f32; } return 2.5 + ; }`
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/br.ts",
			Files:          map[string]string{"/src/br.ts": brokenSrc},
			PrevSignatures: cleanResp.Signatures,
		})
		if got := brokenResp.Signatures["genBranch"]; got != "<T>(bool,T)=>f32" {
			t.Fatalf("expected preserved genBranch signature '<T>(bool,T)=>f32' during broken body edit, got %q", got)
		}
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected spurious r09-hot-reload-signature-change on broken body edit: %+v", d)
			}
		}
	})

	// 7. Medium-2: Array / ReadonlyArray member completion must not leak internal synthetic symbol names (e.g. \xFE@iterator@1)
	t.Run("lsp_array_completion_excludes_synthetic_symbols", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
			line int
			col  int
		}{
			{"mutable_array", "export function f(a: i32[]): void {\n  a.\n}\n", 1, 4},
			{"readonly_array", "export function f(ro: ReadonlyArray<i32>): void {\n  ro.\n}\n", 1, 5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "completion", File: "/src/arr.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"/src/arr.ts": tc.src},
				})
				if resp.Status != "ok" || len(resp.Completions) == 0 {
					t.Fatalf("expected non-empty array completions, got %+v", resp)
				}
				for _, item := range resp.Completions {
					if !utf8.ValidString(item.Label) || strings.Contains(item.Label, "\ufffd") || strings.Contains(item.Label, "@iterator") || strings.HasPrefix(item.Label, "__tsfg") {
						t.Fatalf("completion leaked internal synthetic symbol: %q", item.Label)
					}
				}
			})
		}
	})
}
