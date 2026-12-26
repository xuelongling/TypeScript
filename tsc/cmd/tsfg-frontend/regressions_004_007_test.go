// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 4-7).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview4AdversarialRegressions(t *testing.T) {
	t.Run("ecs_query_omitted_element_no_panic", func(t *testing.T) {
		src := `
@component class P { x: f32 = 0.0; }
@component class V { vx: f32 = 0.0; }
@system export function s(q: Query<[Read<P>, Read<V>]>): void {
  for (const [, v] of q) {
    const t: f32 = v.vx;
    if (t > 0.0) {}
  }
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok for omitted ECS query slot, got %+v", resp.Diagnostics)
		}
		var sysFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			if resp.Program.Functions[i].Name == "s" {
				sysFn = &resp.Program.Functions[i]
				break
			}
		}
		if sysFn == nil || len(sysFn.Body) == 0 || sysFn.Body[0].Kind != "ecs_for_query" {
			t.Fatalf("missing ecs_for_query stmt: %+v", sysFn)
		}
		if len(sysFn.Body[0].IterVars) != 2 || sysFn.Body[0].IterVars[0] != "" || sysFn.Body[0].IterVars[1] != "v" {
			t.Fatalf("expected IterVars ['', 'v'], got %+v", sysFn.Body[0].IterVars)
		}
	})

	t.Run("circular_class_and_interface_inheritance_no_stack_overflow_in_lsp", func(t *testing.T) {
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/circ.ts",
			Files: map[string]string{
				"/src/circ.ts": `
class A extends A { x: i32 = 1; }
interface I extends I { y: i32; }
`,
			},
		})
		if lspResp.Status != "ok" || len(lspResp.Diagnostics) == 0 {
			t.Fatalf("expected structured circular-heritage diagnostics without crash, got %+v", lspResp)
		}
	})

	t.Run("lone_surrogate_utf16_lossless", func(t *testing.T) {
		src := "export const hi: string = \"\\uD800\";\nexport const lo: string = \"\\uDC00\";\nexport const emoji: string = \"\\uD83D\\uDE00\";\n"
		resp := compileHirTest(t, inputFile{Path: "/src/str.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		byName := map[string][]uint16{}
		for _, g := range resp.Program.Globals {
			if g.InitExpr != nil {
				byName[g.Name] = g.InitExpr.CodeUnits
			}
		}
		if len(byName["hi"]) != 1 || byName["hi"][0] != 0xD800 {
			t.Fatalf("expected hi CodeUnits [55296], got %v", byName["hi"])
		}
		if len(byName["lo"]) != 1 || byName["lo"][0] != 0xDC00 {
			t.Fatalf("expected lo CodeUnits [56320], got %v", byName["lo"])
		}
		if len(byName["emoji"]) != 2 || byName["emoji"][0] != 0xD83D || byName["emoji"][1] != 0xDE00 {
			t.Fatalf("expected emoji CodeUnits [55357 56832], got %v", byName["emoji"])
		}
	})

	t.Run("unannotated_ternary_and_array_preserve_exact_scalars", func(t *testing.T) {
		okSrc := `
export function ternaryValid(c: bool, x: i32): i32 | undefined {
  const r = c ? x : undefined;
  return r;
}
export function arrInfer(x: i8): i8[] {
  const xs = [x];
  return xs;
}
`
		okResp := compileHirTest(t, inputFile{Path: "/src/ok.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected ok for unannotated ternary/array scalar preservation, got %+v", okResp.Diagnostics)
		}
	})

	t.Run("forward_unannotated_global_from_call_preserves_scalar", func(t *testing.T) {
		src := `
export function useFirst(): i8 { return first; }
export const first = getSecond();
function getSecond() { return second; }
export const second: i8 = 5 as i8;
`
		resp := compileHirTest(t, inputFile{Path: "/src/g.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		for _, g := range resp.Program.Globals {
			if g.Name == "first" && g.Type != "i8" {
				t.Fatalf("expected global 'first' to have Type 'i8', got %q", g.Type)
			}
		}
		for _, fn := range resp.Program.Functions {
			if fn.Name == "getSecond" && fn.ReturnType != "i8" {
				t.Fatalf("expected getSecond ReturnType 'i8', got %q", fn.ReturnType)
			}
		}
	})

	t.Run("for_of_lhs_named_fn_expr_mutual_nested_opt_getter_and_generic_method", func(t *testing.T) {
		src := `
class Holder {
  private _v: i32 = 9;
  get val(): i32 { return this._v; }
  gen<T>(x: T): T { return x; }
}
export function testAll(xs: i32[], h: Holder | undefined): i32 {
  let cur: i32 = 0;
  let sum: i32 = 0;
  for (cur of xs) { sum = sum + cur; }
  const factFn = function myFact(k: i32): i32 {
    return k <= 1 ? 1 : k * myFact(k - 1);
  };
  function f() { return g(); }
  function g() { return 3 as i8; }
  const a: i8 = f();
  const gv: i32 | undefined = h?.val;
  const mv: i8 | undefined = h?.gen<i8>(a);
  return sum + factFn(4) + toI32(mv ?? a) + (gv ?? 0);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/m.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		// Check `for (cur of xs)` assigns to `cur`, and `h?.val` emitted optional getter method_call
		var testFn, myFactFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "testAll" {
				testFn = fn
			}
			if fn.Name == "myFact" {
				myFactFn = fn
			}
		}
		if testFn == nil || myFactFn == nil {
			t.Fatalf("missing testAll or myFact fn")
		}
		// Verify myFact calls itself with exact i32 direct call (not f64!)
		foundSelfI32Call := false
		var walkExpr func(e *tsfgHirExpr)
		walkExpr = func(e *tsfgHirExpr) {
			if e == nil {
				return
			}
			if e.Kind == "call" && e.Target == myFactFn.ID && e.Type == "i32" {
				foundSelfI32Call = true
			}
			walkExpr(e.Left)
			walkExpr(e.Right)
			walkExpr(e.Cond)
			walkExpr(e.Then)
			walkExpr(e.Else)
			walkExpr(e.Receiver)
			for _, a := range e.Args {
				walkExpr(a)
			}
		}
		for _, st := range myFactFn.Body {
			walkExpr(st.Expr)
		}
		if !foundSelfI32Call {
			t.Fatalf("expected named FunctionExpression myFact to emit i32 self-call, got %+v", myFactFn.Body)
		}
		// Verify `for_of` assigns to `cur`, `gv` uses optional getter `method_call`, `mv` has `i8|undefined`
		foundForOfAssign, foundOptGetter, foundOptGen := false, false, false
		for _, st := range testFn.Body {
			if st.Kind == "for_of" && len(st.Body) > 0 && st.Body[0].Kind == "expr" && st.Body[0].Expr != nil &&
				st.Body[0].Expr.Kind == "assign" && st.Body[0].Expr.Left != nil && st.Body[0].Expr.Left.Name == "cur" {
				foundForOfAssign = true
			}
			if st.Kind == "var" && st.Name == "gv" && st.Expr != nil && st.Expr.Kind == "method_call" && st.Expr.Optional && st.Expr.Type == "i32|undefined" {
				foundOptGetter = true
			}
			if st.Kind == "var" && st.Name == "mv" && st.Expr != nil && st.Expr.Kind == "method_call" && st.Expr.Optional && st.Expr.Type == "i8|undefined" {
				foundOptGen = true
			}
		}
		if !foundForOfAssign || !foundOptGetter || !foundOptGen {
			t.Fatalf("expected forOfAssign=%v optGetter=%v optGen=%v", foundForOfAssign, foundOptGetter, foundOptGen)
		}
	})

	t.Run("shadowed_math_and_injective_mono_suffix", func(t *testing.T) {
		src := `
class M { PI: i32 = 42; sqrt(x: i32): i32 { return x; } }
class A__B { v: i32 = 1; }
class B__C { v: i32 = 2; }
class A { v: i32 = 3; }
class C { v: i32 = 4; }
class Pair<X, Y> { constructor(public x: X, public y: Y) {} }
export function run(): i32 {
  const Math = new M();
  const p1 = new Pair<A__B, C>(new A__B(), new C());
  const p2 = new Pair<A, B__C>(new A(), new B__C());
  return Math.sqrt(Math.PI) + p1.x.v + p2.y.v;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/s.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok for shadowed Math & Pair<A__B,C>/Pair<A,B__C>, got %+v", resp.Diagnostics)
		}
		pairIDs := map[string]bool{}
		for _, td := range resp.Program.Types {
			if strings.HasPrefix(td.Name, "Pair__") {
				pairIDs[td.ID] = true
			}
		}
		if len(pairIDs) != 2 {
			t.Fatalf("expected 2 distinct Pair monomorphizations (no __ collision), got %v", pairIDs)
		}
	})

	t.Run("r01_r04_r10_r11_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"wrapped_union_array", `export function f(a: Array<i32 | undefined>): Array<f32 | undefined> { return a; }`, "r01-d-scalar-type"},
			{"wrapped_union_fn", `export function f(g: (x: i32 | undefined) => void): (x: f32 | undefined) => void { return g; }`, "r01-d-scalar-type"},
			{"wrapped_union_tuple", `export function f(t: [i32 | undefined]): [f32 | undefined] { return t; }`, "r01-d-scalar-type"},
			{"unannotated_ternary_leak", `export function f(c: bool, x: i32): f64 | undefined { const r = c ? x : undefined; return r; }`, "r01-d-scalar-type"},
			{"override_scalar_mismatch", `class Base { score(x: i32): i8 { return 1 as i8; } } export class Derived extends Base { override score(x: f32): f64 { return 2.0; } }`, "r01-d-scalar-type"},
			{"redeclared_field_mismatch", `class Base { x: i32 = 1; } export class Derived extends Base { x: f32 = 2.0; }`, "r01-d-scalar-type"},
			{"iface_extends_mismatch", `interface BaseI { m(x: i8): i8; } interface SubI extends BaseI { n(): void; } export class Impl implements SubI { m(x: f32): f64 { return 2.0; } n(): void {} }`, "r01-d-scalar-type"},
			{"generic_iface_mismatch", `interface GenI<T> { get(): T; } export class BadImpl implements GenI<i8> { get(): f32 { return 1.0; } }`, "r01-d-scalar-type"},
			{"abi_managed_param", `class Managed { x: i32 = 1; } @abi export function f(m: Managed): i32 { return m.x; }`, "r04-abi-illegal-type"},
			{"abi_throw", `@abi export function f(x: i32): i32 { if (x < 0) throw "bad"; return x; }`, "r04-abi-illegal-effect"},
			{"abi_generic_class", `@abi export class GenericAbi<T> { v: T; constructor(v: T) { this.v = v; } }`, "r04-abi-generic-forbidden"},
			{"abi_class_managed_field", `@abi export class BadAbi { s: string = "hi"; }`, "r04-abi-illegal-type"},
			{"gpu_non_void_return", `@gpu_kernel export function nonVoidGpu(buf: StorageBuffer<f32>): f32 { return buf[0]; }`, "r11-gpu-illegal-effect"},
			{"gpu_shorthand_workgroup", `const workgroupSize: u32 = 64; @gpu_kernel({ workgroupSize }) export function sg(buf: StorageBuffer<f32>): void { buf[0] = 1.0; }`, "r11-gpu-invalid-workgroup"},
			{"system_multi_query", `@component class P { x: f32 = 0; } @system export function s(q1: Query<[Read<P>]>, q2: Query<[Write<P>]>): void {}`, "r10-kernel-illegal-effect"},
			{"system_global_closure_throw", `@component class P { x: f32 = 0; } export const cb = (): void => { throw "boom"; }; @system export function s(q: Query<[Write<P>]>): void { cb(); for (const [p] of q) { p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"math_sqrt_f32", `export function f(x: f32): f64 { return Math.sqrt(x); }`, "r01-d-scalar-type"},
			{"read_span_i32_bounds", `export function f(xs: i32[], s: i32, l: i32): ReadSpan<i32> { return readSpan(xs, s, l); }`, "r01-d-scalar-type"},
			{"string_view_byte_at_i32", `export function f(s: string, i: i32): u8 { return stringView(s).byteAt(i); }`, "r01-d-scalar-type"},
			{"arr_push_second_arg", `export function f(xs: i8[], a: i8, b: f32): void { xs.push(a, b); }`, "r01-d-scalar-type"},
			{"arr_concat_scalar_mismatch", `export function f(a: i8[], b: f32[]): i8[] { return a.concat(b); }`, "r01-d-scalar-type"},
			{"isnan_f32", `export function f(x: f32): bool { return isNaN(x); }`, "r01-d-scalar-type"},
			{"custom_decorator_rejected", `function customDec(t: unknown): void {} @customDec export class Foo { x: i32 = 0; }`, "r01-unsupported-decorator"},
			{"conflicting_value_component", `@value @component export class Both { x: i32 = 0; }`, "r01-conflicting-decorators"},
			{"conflicting_system_gpu", `@system @gpu_kernel export function both(buf: StorageBuffer<f32>): void { buf[0] = 1.0; }`, "r01-conflicting-decorators"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_preserves_scalar_types_in_hover_sighelp_and_hotreload", func(t *testing.T) {
		src := "export function add(a: i32, b: f32): f64 { return toF64(a) + toF64(b); }\nexport const res = add(1, 2.0);\n"
		hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/h.ts", Files: map[string]string{"/src/h.ts": src}, Line: 0, Character: 20,
		})
		if hoverResp.Hover == nil || !strings.Contains(hoverResp.Hover.Contents, "i32") {
			t.Fatalf("expected hover to preserve fixed-width scalar 'i32', got %+v", hoverResp.Hover)
		}
		sigResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/h.ts", Files: map[string]string{"/src/h.ts": src}, Line: 1, Character: 25,
		})
		if sigResp.SignatureHelp == nil || len(sigResp.SignatureHelp.Signatures) == 0 || !strings.Contains(sigResp.SignatureHelp.Signatures[0].Label, "a: i32, b: f32") {
			t.Fatalf("expected signatureHelp to preserve 'a: i32, b: f32', got %+v", sigResp.SignatureHelp)
		}
		// Switching explicit `f64` <-> inferred `f64` must NOT emit a false r09 warning!
		hrResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr.ts",
			Files:          map[string]string{"/src/hr.ts": "export function g(x: f64) { return x + 1.0; }\n"},
			PrevSignatures: map[string]string{"g": "(f64)=>f64"},
		})
		for _, d := range hrResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload signature warning: %+v", d)
			}
		}
	})
}

func TestTsfgReview5AdversarialRegressions(t *testing.T) {
	t.Run("phase_ordering_field_init_fn_call_and_forward_static_field", func(t *testing.T) {
		src := `
class C {
  x = makeVal(1 as i8);
}
function makeVal(a: i8): i8 {
  return a + 1;
}
class A { x = B.v; }
class B { static v = 1 as i8; }
export function readBoth(): i8 {
  const c = new C();
  const a = new A();
  return c.x + a.x;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok for field init calling fn & reading forward static, got %+v", resp.Diagnostics)
		}
		for _, td := range resp.Program.Types {
			if (td.Name == "C" || td.Name == "A") && (len(td.Fields) != 1 || td.Fields[0].Type != "i8") {
				t.Fatalf("expected %s.x to have Type 'i8', got %+v", td.Name, td.Fields)
			}
		}
	})

	t.Run("callee_side_default_params_forward_and_dependent", func(t *testing.T) {
		src := `
export function caller(): i32 { return callee(); }
function callee(x: i32 = 42): i32 { return x; }
function callee2(a: i32, b: i32 = a + 1): i32 { return a + b; }
export function caller2(): i32 { return callee2(5); }
`
		resp := compileHirTest(t, inputFile{Path: "/src/def.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var calleeFn, callee2Fn, caller2Fn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			switch fn.Name {
			case "callee":
				calleeFn = fn
			case "callee2":
				callee2Fn = fn
			case "caller2":
				caller2Fn = fn
			}
		}
		if calleeFn == nil || len(calleeFn.Params) != 1 || calleeFn.Params[0].Type != "i32|undefined" || len(calleeFn.Body) < 2 || calleeFn.Body[0].Kind != "var" || calleeFn.Body[0].Expr == nil || calleeFn.Body[0].Expr.Kind != "ternary" {
			t.Fatalf("expected callee to widen ABI param to i32|undefined and narrow default via prologue var+ternary, got %+v", calleeFn)
		}
		if callee2Fn == nil || len(callee2Fn.Params) != 2 || callee2Fn.Params[1].Type != "i32|undefined" || len(callee2Fn.Body) < 2 || callee2Fn.Body[0].Kind != "var" || callee2Fn.Body[0].Expr == nil || callee2Fn.Body[0].Expr.Kind != "ternary" {
			t.Fatalf("expected callee2 to widen ABI param b to i32|undefined and materialize dependent default `b = a + 1` in prologue, got %+v", callee2Fn)
		}
		// caller2 must pass `undef` for omitted 2nd arg (NEVER splice callee local `a`!)
		retCall := caller2Fn.Body[0].Expr
		if retCall == nil || len(retCall.Args) != 2 || retCall.Args[1].Kind != "undef" {
			t.Fatalf("expected caller2 omitted arg to be undef (not spliced callee AST), got %+v", retCall)
		}
	})

	t.Run("top_level_destructured_globals_and_block_pass05_destructured_capture", func(t *testing.T) {
		src := `
export const [gx, gy] = [1, 2];
export function useG(): i32 { return gx + gy; }
export function forwardDestrCapture(): i8 {
  const fn = () => x;
  const [x]: [i8] = [1 as i8];
  return fn();
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/d.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		if resp.Program.Exports["gx"] == "" || resp.Program.Exports["gy"] == "" {
			t.Fatalf("expected gx and gy in Exports, got %+v", resp.Program.Exports)
		}
		hasGx, hasGy := false, false
		for _, g := range resp.Program.Globals {
			if g.Name == "gx" && g.Type == "i32" {
				hasGx = true
			}
			if g.Name == "gy" && g.Type == "i32" {
				hasGy = true
			}
		}
		if !hasGx || !hasGy {
			t.Fatalf("expected gx, gy globals with i32, got %+v", resp.Program.Globals)
		}
	})

	t.Run("generics_inherited_subst_opt_param_nullable_struct_static_block_opt_builtins_comma_self_rec", func(t *testing.T) {
		src := `
class Base<T> { constructor(public v: T) {} pair<U>(u: U): [T, U] { return [this.v, u]; } }
class Sub extends Base<i8> {}
class GenC { gen<T>(x?: T): i32 { return x === undefined ? 0 : 1; } }
export class WithStaticBlock {
  static x: i32 = 0;
  static { WithStaticBlock.x = 42; }
}
function pairDef<T, U = i8>(x: T, y?: U): T { return x; }
export function testPositive(s: Sub, gc: GenC, c: bool, xs: i32[] | undefined, st: string | undefined): i32 {
  const p: [i8, f32] = s.pair<f32>(1.0 as f32);
  const g1 = gc.gen<i8>();
  const fn = () => x;
  const x = c ? (1 as i8) : (2 as i8);
  const o: { a: i8 } | undefined = { a: 1 };
  const pushed: u32 | undefined = xs?.push(1);
  const sliced: string | undefined = st?.slice(0);
  const commaRes: i8 = (gc.gen<i8>(), p[0]);
  const pd: i32 = pairDef<i32>(5);
  if (o !== undefined && sliced !== undefined) {
    return toI32(fn()) + toI32(commaRes) + toI32(o.a) + pd + toI32(pushed ?? (0 as u32)) + WithStaticBlock.x;
  }
  return g1;
}
export function selfRec(n: i32) {
  if (n > 0) {
    const x = selfRec(n - 1);
    const y: i8 = x;
    if (y > 0) { return y; }
  }
  return 1 as i8;
}
export function narrowedAdd(x: i8 | undefined): i8 {
  if (x !== undefined) {
    const y: i8 = x + 1;
    return y;
  }
  return 0 as i8;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		// Check static block lowered into `$moduleInit`
		foundStaticAssign := false
		for _, fn := range resp.Program.Functions {
			if fn.Kind == "module_init" {
				for _, st := range fn.Body {
					if st.Kind == "expr" && st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Left != nil && st.Expr.Left.Name == "WithStaticBlock.x" && st.Expr.Right != nil && st.Expr.Right.IntVal == "42" {
						foundStaticAssign = true
					}
				}
			}
			if strings.Contains(fn.Name, "GenC#gen__i8") && (len(fn.Params) < 2 || fn.Params[1].Type != "i8|undefined") {
				t.Fatalf("expected GenC#gen__i8 optional param to have type 'i8|undefined', got %+v", fn.Params)
			}
		}
		if !foundStaticAssign {
			t.Fatalf("expected static { WithStaticBlock.x = 42; } to lower into $moduleInit")
		}
	})

	t.Run("r01_r04_r11_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"narrowed_union_plus_mismatch", `export function f(x: i8 | undefined, z: f32): void { if (x !== undefined) { const s = x + z; if (s > 0) {} } }`, "r01-d-scalar-type"},
			{"array_map_inline_cb_mismatch", `export function f(xs: i8[]): f32[] { return xs.map((x: f32): f32 => x); }`, "r01-d-scalar-type"},
			{"array_map_var_cb_mismatch", `export function f(xs: i8[]): f32[] { const cb = (x: f32): f32 => x; return xs.map(cb); }`, "r01-d-scalar-type"},
			{"nested_wrapped_union_mismatch", `export function f(a: Array<Array<i32> | string>): Array<Array<f32> | string> { return a; }`, "r01-d-scalar-type"},
			{"mono_class_implements_mismatch", `interface GenI { get(): f32; } class BadBox<T extends number> implements GenI { constructor(public v: T) {} get(): T { return this.v; } } export function f(): i8 { return new BadBox<i8>(1 as i8).get(); }`, "r01-d-scalar-type"},
			{"async_generator_fn_rejected", `export async function* gen() {}`, "r01-unsupported-async"},
			{"abi_call_decorator_rejected", `@abi({ x: 1 }) export function f(): i32 { return 1; }`, "TS1206"},
			{"value_call_decorator_rejected", `@value({ x: 1 }) export class Bad { x: i32 = 1; }`, "TS1238"},
			{"multi_interface_extends_conflict", `interface I1 { m(x: i8): void; } interface I2 { m(x: f32): void; } interface Sub extends I1, I2 {} export class C implements Sub { m(x: i8): void {} }`, "TS2320"},
			{"abi_indirect_call_rejected", `function bad(): void { throw "boom"; } export let cb: () => void = () => {}; export function arm(): void { cb = bad; } @abi export function entry(): void { cb(); }`, "r04-abi-illegal-effect"},
			{"gpu_kernel_string_literal_rejected", `@gpu_kernel export function k(b: StorageBuffer<f32>): void { const s: string = "hello"; if (s.length > 0) b[0] = 1.0; }`, "r11-gpu-illegal-effect"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_scalar_preservation_completions_symbols_hover_hotreload_and_syntax_isolation", func(t *testing.T) {
		// 1. Completion preserves `f32` (not `number`)
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/p.ts",
			Files: map[string]string{"/src/p.ts": "class P { x: f32 = 1.0; }\nexport function f(p: P): f32 { return p. }\n"},
			Line:  1, Character: 40,
		})
		if len(compResp.Completions) != 1 || compResp.Completions[0].Detail != "f32" {
			t.Fatalf("expected completion detail 'f32', got %+v", compResp.Completions)
		}

		// 2. documentSymbol preserves `(x: i8) => ...` (not `number`)
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol", File: "/src/s.ts",
			Files: map[string]string{"/src/s.ts": "export function doubleI8(x: i8): i8 { return x + x; }\n"},
		})
		if len(symResp.Symbols) != 1 || !strings.Contains(symResp.Symbols[0].Detail, "i8") {
			t.Fatalf("expected documentSymbol detail containing 'i8', got %+v", symResp.Symbols)
		}

		// 3. hover on `const a = 5;` shows `i32` (not `f64`)
		hovResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/v.ts",
			Files: map[string]string{"/src/v.ts": "export const a = 5;\n"},
			Line:  0, Character: 13,
		})
		if hovResp.Hover == nil || !strings.Contains(hovResp.Hover.Contents, "i32") {
			t.Fatalf("expected hover on `const a = 5` to show 'i32', got %+v", hovResp.Hover)
		}

		// 4. hot-reload diagnostics agrees with HIR on unannotated `doubleI8(x: i8) { return x + x; }` -> `(i8)=>i8`, zero false warning!
		hrResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr.ts",
			Files:          map[string]string{"/src/hr.ts": "export function doubleI8(x: i8) { return x + x; }\n"},
			PrevSignatures: map[string]string{"doubleI8": "(i8)=>i8"},
		})
		if hrResp.Signatures["doubleI8"] != "(i8)=>i8" {
			t.Fatalf("expected hot-reload signature '(i8)=>i8', got %q", hrResp.Signatures["doubleI8"])
		}
		for _, d := range hrResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on doubleI8: %+v", d)
			}
		}

		// 5. Cross-file syntax error in secondary file does NOT suppress HIR diagnostics on active file!
		isoResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/main.ts": "export function f(x: i32): f32 { return x; }\n",
				"/src/broken.ts": "export function broken( { {\n",
			},
		})
		foundScalarErr := false
		for _, d := range isoResp.Diagnostics {
			if d.Code == "r01-d-scalar-type" {
				foundScalarErr = true
			}
		}
		if !foundScalarErr {
			t.Fatalf("expected r01-d-scalar-type on main.ts despite broken.ts syntax error, got %+v", isoResp.Diagnostics)
		}
	})
}

func TestTsfgReview6AdversarialRegressions(t *testing.T) {
	t.Run("derived_default_ctor_inherits_base_params_and_forwards_super", func(t *testing.T) {
		src := `
export class Base {
	constructor(public x: i8, public y: f32) {}
}
export class Derived extends Base {
	z: i16 = 3;
}
export function make(): i8 {
	const d = new Derived(7 as i8, 1.5 as f32);
	return d.x;
}
`
		r := compileHirTest(t, inputFile{Path: "/src/ctor.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		var derivedCtor *tsfgHirFunction
		for i := range r.Program.Functions {
			fn := &r.Program.Functions[i]
			if fn.Name == "Derived.constructor" {
				derivedCtor = fn
			}
		}
		if derivedCtor == nil {
			t.Fatalf("expected Derived.constructor in HIR")
		}
		if len(derivedCtor.Params) != 3 || derivedCtor.Params[1].Type != "i8" || derivedCtor.Params[2].Type != "f32" {
			t.Fatalf("expected Derived.constructor to inherit (this, x: i8, y: f32), got %+v", derivedCtor.Params)
		}
		foundSuperForward := false
		for _, st := range derivedCtor.Body {
			if st.Kind == "expr" && st.Expr != nil && st.Expr.Kind == "super_ctor" && len(st.Expr.Args) == 3 {
				foundSuperForward = true
			}
		}
		if !foundSuperForward {
			t.Fatalf("expected Derived.constructor to forward (this, x, y) to super_ctor, body=%+v", derivedCtor.Body)
		}
	})

	t.Run("cfa_narrowing_setter_forof_and_optional_chains", func(t *testing.T) {
		src := `
class Holder {
	private _v: i32 = 0;
	get val(): i32 { return this._v; }
	set val(x: i32) { this._v = x; }
}
class Wrap {
	h: Holder | undefined;
	constructor(h: Holder | undefined) { this.h = h; }
}
class Leaf {
	y: i8 = 5;
	getY(): i8 { return this.y; }
}
class Outer {
	x: Leaf = new Leaf();
}
export function testCfaAndSetters(h: Holder | undefined, w: Wrap, xs: i32[]): i32 {
	if (h !== undefined) {
		h.val++;
		for (h.val of xs) {}
	}
	if (w.h !== undefined) {
		w.h.val = 10;
	}
	return 1;
}
export function testOptProp(o: Outer | undefined): i8 | undefined {
	return o?.x.y;
}
export function testOptCall(o: Outer | undefined): i8 | undefined {
	return o?.x.getY();
}
`
		r := compileHirTest(t, inputFile{Path: "/src/cfa.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		setterCalls := 0
		var optPropType, optCallType string
		var optPropOpt, optCallOpt bool
		for _, fn := range r.Program.Functions {
			if fn.Name == "testCfaAndSetters" {
				var scan func(stmts []tsfgHirStmt)
				var scanE func(e *tsfgHirExpr)
				scanE = func(e *tsfgHirExpr) {
					if e == nil {
						return
					}
					if e.Kind == "method_call" && strings.HasPrefix(e.Target, "set:") {
						setterCalls++
					}
					scanE(e.Left)
					scanE(e.Right)
					scanE(e.Receiver)
					for _, a := range e.Args {
						scanE(a)
					}
				}
				scan = func(stmts []tsfgHirStmt) {
					for _, s := range stmts {
						scanE(s.Expr)
						scanE(s.Cond)
						scan(s.Body)
						scan(s.Then)
						scan(s.Else)
					}
				}
				scan(fn.Body)
			}
			if fn.Name == "testOptProp" && len(fn.Body) > 0 && fn.Body[0].Expr != nil {
				optPropType = fn.Body[0].Expr.Type
				optPropOpt = fn.Body[0].Expr.Optional
			}
			if fn.Name == "testOptCall" && len(fn.Body) > 0 && fn.Body[0].Expr != nil {
				optCallType = fn.Body[0].Expr.Type
				optCallOpt = fn.Body[0].Expr.Optional
			}
		}
		if setterCalls < 3 {
			t.Fatalf("expected >= 3 setter calls (h.val++, for(h.val of xs), w.h.val = 10), got %d", setterCalls)
		}
		if optPropType != "i8|undefined" || !optPropOpt {
			t.Fatalf("expected o?.x.y to lower with Optional:true and type i8|undefined, got type=%q opt=%v", optPropType, optPropOpt)
		}
		if optCallType != "i8|undefined" || !optCallOpt {
			t.Fatalf("expected o?.x.getY() to lower with Optional:true and type i8|undefined, got type=%q opt=%v", optCallType, optCallOpt)
		}
	})

	t.Run("top_level_and_static_block_closures_and_super_in_arrow", func(t *testing.T) {
		src := `
export const fns: Array<() => i32> = [];
for (let i: i32 = 0; i < 3; i = i + 1) {
	fns.push(() => i);
}
export class S {
	static fn: () => i32 = () => 0;
	static {
		const secret: i32 = 42;
		S.fn = () => secret;
	}
}
class Base {
	m(): i8 { return 7 as i8; }
}
export class Sub extends Base {
	mk(): () => i8 {
		return () => super.m();
	}
}
`
		r := compileHirTest(t, inputFile{Path: "/src/topcap.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		var initNeedsEnv, mkNeedsEnv, arrowSuperEnvRecv bool
		for _, fn := range r.Program.Functions {
			if fn.Kind == "module_init" {
				initNeedsEnv = fn.NeedsEnv
			}
			if fn.Name == "Sub#mk" {
				mkNeedsEnv = fn.NeedsEnv
			}
			if fn.Kind == "closure" && strings.Contains(fn.ID, "Sub#mk") {
				for _, st := range fn.Body {
					if st.Kind == "return" && st.Expr != nil && st.Expr.Kind == "super_method" && st.Expr.Receiver != nil && st.Expr.Receiver.Kind == "env_var" {
						arrowSuperEnvRecv = true
					}
				}
			}
		}
		if !initNeedsEnv {
			t.Fatalf("expected $moduleInit NeedsEnv=true for top-level/static-block closure captures")
		}
		if !mkNeedsEnv || !arrowSuperEnvRecv {
			t.Fatalf("expected () => super.m() to capture this (mkNeedsEnv=%v, arrowSuperEnvRecv=%v)", mkNeedsEnv, arrowSuperEnvRecv)
		}
	})

	t.Run("forward_closure_new_obj_inherited_generic_method_abstract_default_tparam_const_alias_extern_ref", func(t *testing.T) {
		dts := `export declare function pkgAdd(a: i8, b: i8): i8;`
		src := `
import { pkgAdd } from "./pkg";
class Box<T> {
	constructor(public x: T) {}
}
class Pair<T, U = i8> {
	constructor(public a: T, public b: U) {}
}
class GenBase<T> {
	constructor(public a: T) {}
	pair<U>(u: U): [T, U] { return [this.a, u]; }
}
class GenSub<T> extends GenBase<i8> {
	constructor(public tag: T) { super(9 as i8); }
}
abstract class Shape {
	abstract area(): f32;
}
class Circle extends Shape {
	constructor(public r: f32) { super(); }
	area(): f32 { return this.r * this.r; }
}
type MyPair<A, B> = readonly [A, B];
function firstOfPair<T>(p: MyPair<T, f32>): T { return p[0]; }

export function testAll(s: Shape): f32 {
	const getBoxX = () => b.x;
	const b = new Box(4 as i8);
	const getObjX = () => o.x;
	const o = { x: 5 as i8 };
	const p: Pair<i32> = new Pair<i32>(1, 2 as i8);
	const sub = new GenSub<string>("hi");
	const pr = sub.pair<f32>(2.5 as f32);
	const fn = pkgAdd;
	const sum: i8 = fn(getBoxX(), getObjX()) + p.b + pr[0];
	const tup = [sum, 3.0 as f32] as const;
	const u: f32 | string = 1.5;
	const part: Partial<{ a: f32 }> = { a: 2.0 };
	const first: i8 = firstOfPair(tup);
	const unused = first + (1 as i8);
	if (typeof u === "string" || part.a === undefined || unused === 0) {
		return s.area();
	}
	return s.area() + pr[1];
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/pkg.d.ts", Content: dts},
			inputFile{Path: "/src/all.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		foundExternFnRef := false
		for _, fn := range r.Program.Functions {
			if fn.Name == "testAll" {
				for _, st := range fn.Body {
					if st.Kind == "var" && st.Name == "fn" && st.Expr != nil && st.Expr.Kind == "fn_ref" && strings.HasPrefix(st.Expr.Target, "extern:") && st.Expr.Type == "fn(i8,i8)->i8" {
						foundExternFnRef = true
					}
				}
			}
		}
		if !foundExternFnRef {
			t.Fatalf("expected first-class `const fn = pkgAdd` to emit fn_ref extern:... with type fn(i8,i8)->i8")
		}
	})

	t.Run("review6_soundness_rejections", func(t *testing.T) {
		dts := `export declare function hostLog(x: i32): void;`
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"gpu_extern_call", `import { hostLog } from "./host"; @gpu_kernel export function k(b: StorageBuffer<f32>): void { hostLog(1); b[0] = 1.0; }`, "r11-gpu-illegal-effect"},
			{"system_extern_call", `import { hostLog } from "./host"; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { hostLog(1); for (const [p] of q) { p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"gpu_console_log", `@gpu_kernel export function k(b: StorageBuffer<f32>): void { console.log(1); b[0] = 1.0; }`, "r11-gpu-illegal-effect"},
			{"bare_intrinsic_toF32", `export function f(): void { const c = toF32; if (c !== undefined) {} }`, "r01-unsupported-expr"},
			{"index_signature_rejected", `interface Dict { [k: string]: i32; } export function f(d: Dict): i32 { return 1; }`, "r01-forbid-index-signature"},
			{"record_dynamic_write_rejected", `export function f(r: Record<string, i32>): void { r["k"] = 1; }`, "r01-forbid-indexed-write"},
			{"float_array_index_rejected", `export function f(xs: i32[], idx: f32): i32 { return xs[idx]; }`, "r01-d-index-type"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t,
					inputFile{Path: "/src/host.d.ts", Content: dts},
					inputFile{Path: "/src/bad.ts", Content: bc.src},
				)
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_fallback_canonical_signatures_and_instantiated_generic_hover", func(t *testing.T) {
		// 1. AST-fallback signature normalization matches HIR (`i32[]` -> `Array<i32>`, `number` -> `f64`), zero false warning when sibling has syntax error!
		hrResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/fb.ts",
			Files: map[string]string{
				"/src/fb.ts": "export function foo(x: i32[]): number { return 1.0; }\nexport function broken( { {\n",
			},
			PrevSignatures: map[string]string{"foo": "(Array<i32>)=>f64"},
		})
		if hrResp.Signatures["foo"] != "(Array<i32>)=>f64" {
			t.Fatalf("expected fallback signature '(Array<i32>)=>f64', got %q", hrResp.Signatures["foo"])
		}
		for _, d := range hrResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on foo: %+v", d)
			}
		}

		// 2. Hover on instantiated generic property `b.x` where `b: Box<i8>` shows `i8` (not `T` or `number`)!
		hovProp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/gen.ts",
			Files: map[string]string{
				"/src/gen.ts": "class Box<T> { constructor(public x: T) {} }\nexport function f(b: Box<i8>): i8 { return b.x; }\n",
			},
			Line: 1, Character: 45,
		})
		if hovProp.Hover == nil || !strings.Contains(hovProp.Hover.Contents, "i8") || strings.Contains(hovProp.Hover.Contents, ": T") {
			t.Fatalf("expected hover on `b.x` (Box<i8>) to show 'i8' (not 'T'), got %+v", hovProp.Hover)
		}

		// 3. Hover on unannotated array `const xs = [1 as i32]` shows `Array<i32>` (not `number[]`)!
		hovArr := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/arr.ts",
			Files: map[string]string{
				"/src/arr.ts": "export const xs = [1 as i32];\n",
			},
			Line: 0, Character: 13,
		})
		if hovArr.Hover == nil || !strings.Contains(hovArr.Hover.Contents, "Array<i32>") {
			t.Fatalf("expected hover on `xs` to show 'Array<i32>', got %+v", hovArr.Hover)
		}
	})
}

func TestTsfgReview7AdversarialRegressions(t *testing.T) {
	t.Run("scalar_preservation_across_nested_generics_methods_this_hof_defaults_handle_pick_omit_tuple", func(t *testing.T) {
		src := `
function id<T>(x: T): T { return x; }
function head<T>(xs: T[]): T { return xs[0]; }
function getX<T>(o: { x: T }): T { return o.x; }
function pair<T, U = i8>(x: T, y?: U): [T, U | undefined] { return [x, y]; }
class DefPair2<T, U = i8> {
	b: U | undefined = undefined;
	constructor(public a: T) {}
}
namespace N {
	export function make(): i8 { return 3 as i8; }
}
class Box<T> {
	static count: i32 = 42;
	constructor(public v: T) {}
	get(): T { return this.v; }
	unwrap(): T { return id(this.v); }
}
class DefPair<T = i8, U = f32> {
	constructor(public a: T, public b: U) {}
}
interface DefBoxI<T = i8> {
	get(): T;
}
class FieldInit {
	x = (1 as i8) + 2;
}
class Vec {
	x: f32 = 1.0;
	y: i8 = 2;
}
class Obj { id: i32 = 0; }
class SuperBase {
	get tag(): i8 { return 9 as i8; }
}
class SuperSub extends SuperBase {
	readSuper(): i8 { return super.tag; }
}
export function testAll(a: i8, arr: i8[], p: DefPair, bi: DefBoxI, h: Handle<Obj>, tup: [i8, f32], idx: i32): i8 {
	const b = new Box<i8>(a);
	const r1: i8 = id(id(a));
	const r2: i8 = id(b.get());
	const r3: i8 = b.unwrap();
	const r4: i8 = head(arr.map((x) => x + 1));
	const r5: i8 = id(N.make());
	const r6: i8 = getX({ x: a });
	const r7: i8 = new FieldInit().x;
	const r8: i8 = p.a;
	const r9: i8 = bi.get();
	const pr = pair(a);
	const dp = new DefPair(2 as i8, 1.5 as f32);
	const dp2 = new DefPair2(5 as i32);
	const dp2b: i8 | undefined = dp2.b;
	const pr1: i8 | undefined = pr[1];
	const picked: Pick<Vec, "x"> = { x: 1.0 };
	const omitted: Omit<Vec, "y"> = { x: 2.0 };
	const dynEl: i8 | f32 = tup[idx];
	const hi: u32 = h.index;
	const hg: u32 = h.generation;
	const st: i8 = new SuperSub().readSuper();
	let s1: i8 = r1;
	let s2: i8 = r2;
	[s1, s2] = [s2, s1];
	let ox: i8 = 0;
	({ x: ox } = { x: a });
	if (picked.x > omitted.x || dynEl === a || hi === hg || Box.count > 0 || dp2b === pr1) {
		return s1 + s2 + r3 + r4 + r5 + r6 + r7 + r8 + r9 + dp.a + st + ox;
	}
	return a;
}
`
		r := compileHirTest(t, inputFile{Path: "/src/r7_scalars.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		// Verify generic class static field Box.count is hoisted ONCE as unmangled global and initialized in $moduleInit!
		boxStaticCount := 0
		for _, g := range r.Program.Globals {
			if strings.HasSuffix(g.Name, ".count") {
				boxStaticCount++
				if g.Name != "Box.count" {
					t.Fatalf("expected unmangled global 'Box.count', got %q", g.Name)
				}
			}
		}
		if boxStaticCount != 1 {
			t.Fatalf("expected exactly 1 shared Box.count global, got %d", boxStaticCount)
		}
		foundBoxInit := false
		for _, fn := range r.Program.Functions {
			if fn.Kind == "module_init" {
				for _, st := range fn.Body {
					if st.Kind == "expr" && st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Left != nil && st.Expr.Left.Name == "Box.count" {
						foundBoxInit = true
					}
				}
			}
		}
		if !foundBoxInit {
			t.Fatalf("expected Box.count initializer in $moduleInit")
		}
	})

	t.Run("forward_closure_capture_exact_type_and_symmetric_union_eq", func(t *testing.T) {
		src := `
export function forwardUncaptured(): i8 {
	const fn = () => b;
	const a: i8 = 1 as i8;
	const b = a + 1;
	return fn();
}
export function forwardHoistedFn(): i8 {
	const fn = () => x;
	const x = makeVal();
	function makeVal() { return 5 as i8; }
	return fn();
}
export function symEq1(x: i32, b: bool | i32): bool { return x === b; }
export function symEq2(x: i32, b: bool | i32): bool { return b === x; }
`
		r := compileHirTest(t, inputFile{Path: "/src/r7_fwd.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		checkedArrows := 0
		for _, fn := range r.Program.Functions {
			if fn.Kind == "closure" && !strings.HasSuffix(fn.ID, "#makeVal") && (strings.Contains(fn.ID, "forwardUncaptured") || strings.Contains(fn.ID, "forwardHoistedFn")) {
				checkedArrows++
				if len(fn.Captures) == 0 || fn.Captures[0].Type != "i8" {
					t.Fatalf("expected closure %s capture type 'i8', got %+v", fn.ID, fn.Captures)
				}
			}
		}
		if checkedArrows != 2 {
			t.Fatalf("expected 2 forward-capturing arrows verified, got %d", checkedArrows)
		}
	})

	t.Run("component_implements_interface_in_implementing_classes", func(t *testing.T) {
		src := `
interface HasX { x: f32; }
@component class Comp implements HasX { x: f32 = 1.0; }
export function read(h: HasX): f32 { return h.x; }
`
		r := compileHirTest(t, inputFile{Path: "/src/r7_comp.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		found := false
		for _, td := range r.Program.Types {
			if td.Name == "HasX" && len(td.ImplementingID) == 1 && strings.HasSuffix(td.ImplementingID[0], ":Comp") {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected @component Comp in HasX.ImplementingID, types=%+v", r.Program.Types)
		}
	})

	t.Run("review7_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"struct_in_union_mismatch", `export function f(x: { a: i32 } | string): { a: f32 } | string { return x; }`, "r01-d-scalar-type"},
			{"generic_class_in_union_mismatch", `class Box<T> { constructor(public v: T) {} } export function f(x: Box<i32> | string): Box<f32> | string { return x; }`, "r01-d-scalar-type"},
			{"sym_eq_disjoint_lr", `export function f(a: i32, b: f32 | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"sym_eq_disjoint_rl", `export function f(a: i32, b: f32 | undefined): bool { return b === a; }`, "r01-d-scalar-type"},
			{"abi_interface_getter_throw", `interface HasX { readonly x: i32; } class Thrower implements HasX { get x(): i32 { throw "boom"; } } export const globalH: HasX = new Thrower(); @abi export function abiEntry(): i32 { return globalH.x; }`, "r04-abi-illegal-effect"},
			{"system_managed_ref_string", `function getStr(): string { return "hello"; } @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { const v = getStr(); for (const [p] of q) { if (v.length > 0) p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"system_try_catch_rejected", `@component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { try { for (const [p] of q) { p.x = 1.0; } } catch (e) {} }`, "r10-kernel-illegal-effect"},
			{"gpu_try_finally_rejected", `@gpu_kernel export function k(b: StorageBuffer<f32>): void { try { b[0] = 1.0; } finally { b[0] = 2.0; } }`, "r11-gpu-illegal-effect"},
			{"in_operator_rejected", `export function f(o: { a: i32 }): bool { return "a" in o; }`, "r01-forbid-in-operator"},
			{"bare_readSpan_rejected", `export function f(): void { const x = readSpan; if (x !== undefined) {} }`, "r01-unsupported-expr"},
			{"bare_isNaN_rejected", `export function f(): void { const x = isNaN; if (x !== undefined) {} }`, "r01-unsupported-expr"},
			{"bare_Math_sqrt_rejected", `export function f(): void { const x = Math.sqrt; if (x !== undefined) {} }`, "r01-unsupported-expr"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_optional_param_fallback_sig_and_unannotated_new_generic_hover", func(t *testing.T) {
		// 1. Optional param in AST fallback preserves `|undefined` (zero false warning when sibling is broken!)
		hrResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/opt.ts",
			Files: map[string]string{
				"/src/opt.ts": "export function foo(a?: i32, cb?: (x?: i8) => void): i32 { return 1; }\nexport function broken( { {\n",
			},
			PrevSignatures: map[string]string{"foo": "(i32|undefined,fn(i8|undefined)->void|undefined)=>i32"},
		})
		if hrResp.Signatures["foo"] != "(i32|undefined,fn(i8|undefined)->void|undefined)=>i32" {
			t.Fatalf("expected optional param fallback signature, got %q", hrResp.Signatures["foo"])
		}
		for _, d := range hrResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning: %+v", d)
			}
		}

		// 2. Hover on `b` AND `b.x` for unannotated `const b = new Box(5 as i8);` shows `Box<i8>` and `i8`!
		genSrc := "class Box<T> { constructor(public x: T) {} }\nexport function f(): i8 { const b = new Box(5 as i8); return b.x; }\n"
		hovVar := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/gen2.ts",
			Files: map[string]string{"/src/gen2.ts": genSrc},
			Line: 1, Character: 32,
		})
		if hovVar.Hover == nil || !strings.Contains(hovVar.Hover.Contents, "Box<i8>") {
			t.Fatalf("expected hover on `b` to show 'Box<i8>', got %+v", hovVar.Hover)
		}
		hovProp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/gen2.ts",
			Files: map[string]string{"/src/gen2.ts": genSrc},
			Line: 1, Character: 63,
		})
		if hovProp.Hover == nil || !strings.Contains(hovProp.Hover.Contents, "i8") || strings.Contains(hovProp.Hover.Contents, "f64") {
			t.Fatalf("expected hover on `b.x` to show 'i8' (not 'f64'), got %+v", hovProp.Hover)
		}
	})
}
