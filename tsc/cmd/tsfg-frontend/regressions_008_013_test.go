// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 8-13).
package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTsfgReview8AdversarialRegressions(t *testing.T) {
	t.Run("forward_nested_fn_closure_params_postfix_and_or_self_rec", func(t *testing.T) {
		src := `
function id<T>(v: T): T { return v; }
export function fwdHelper(): i8 {
	const g = () => helper();
	const a: i8 = 1 as i8;
	const b = a + 1;
	function helper() { return b; }
	return g();
}
export function fwdDirectCall(): i8 {
	const r = helper();
	const a: i8 = 1 as i8;
	function helper() { return a; }
	return r;
}
export function fwdArrowParam(): i8 {
	const g = () => f(5 as i8);
	const f = (x: i8) => x;
	return g();
}
export function fwdPostfix(): i8 {
	const g = () => b;
	let a: i8 = 1;
	const b = a++;
	return g();
}
export function idAndOr(flag: bool, a: i8): false | i8 {
	return id(flag && a);
}
export function selfRecNested(): i8 {
	function rec(n: i32) {
		if (n <= 0) return 1 as i8;
		return rec(n - 1);
	}
	return rec(3);
}
`
		r := compileHirTest(t, inputFile{Path: "/src/r8_fwd.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
	})

	t.Run("pick_omit_partial_in_signatures_dts_types_nullable_lit_cmp_noparens_new", func(t *testing.T) {
		dts := `
export type MyI8 = i8;
export interface NativeCfg { rate: f32; }
`
		src := `
import { MyI8, NativeCfg } from "./ext";
class Holder {
	p: Pick<Vec, "x"> = { x: 1.0 };
}
class Vec {
	x: f32 = 1.0;
	y: i8 = 2;
}
class DefPair<T = i8> {
	x: T = 1 as T;
}
export function takePick(p: Pick<Vec, "x">): f32 { return p.x; }
export function takeOmit(p: Omit<Vec, "y">): f32 { return p.x; }
export function takePartial(p: Partial<Vec>): f32 | undefined { return p.x; }
export function useDts(a: MyI8, c: NativeCfg): f32 {
	const z: i8 = a + 1;
	if (z > 0) return c.rate;
	return new Holder().p.x;
}
export function nullableCmp(a: i8 | undefined, x: f32 | undefined): bool {
	return a === 5 || 5 === a || x === 1.5;
}
export function noParensNew(): i8 {
	const d = new DefPair;
	return d.x;
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/ext.d.ts", Content: dts},
			inputFile{Path: "/src/r8_types.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
	})

	t.Run("super_compound_setter_generic_static_method_uninit_static_field_and_getter_destructure", func(t *testing.T) {
		src := `
class Base {
	private _v: i32 = 10;
	get val(): i32 { return this._v; }
	set val(v: i32) { this._v = v; }
}
class Sub extends Base {
	bump(): i32 {
		super.val += 5;
		return ++super.val;
	}
}
class Box<T> {
	static uninitCount: i32;
	static make(): i32 { return 42; }
	constructor(private _x: T) {}
	get x(): T { return this._x; }
}
export function run(): i32 {
	const b = new Box<i8>(7 as i8);
	const { x } = b;
	let x2: i8 = 0;
	({ x: x2 } = b);
	return new Sub().bump() + Box.make() + toI32(x + x2);
}
`
		r := compileHirTest(t, inputFile{Path: "/src/r8_oop.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		// 1. Verify super.val += 5 emits a binary `+` over a `super_method` getter read!
		foundSuperCompoundAdd := false
		// 2. Verify Box.make is emitted as a real static_method function!
		foundBoxMake := false
		// 3. Verify `const { x } = b` emits a getter `method_call` (not prop_get FieldIndex -1)!
		foundGetterDestr := false
		for _, fn := range r.Program.Functions {
			if fn.Name == "Box#make" && fn.Kind == "static_method" {
				foundBoxMake = true
			}
			var scanE func(e *tsfgHirExpr)
			scanE = func(e *tsfgHirExpr) {
				if e == nil {
					return
				}
				if fn.Name == "Sub#bump" && e.Kind == "binary" && e.Op == "+" && e.Left != nil && e.Left.Kind == "super_method" {
					foundSuperCompoundAdd = true
				}
				if fn.Name == "run" && e.Kind == "method_call" && strings.HasPrefix(e.Target, "get:") && e.Name == "x" {
					foundGetterDestr = true
				}
				scanE(e.Left)
				scanE(e.Right)
				scanE(e.Receiver)
				for _, a := range e.Args {
					scanE(a)
				}
			}
			for _, st := range fn.Body {
				scanE(st.Expr)
			}
		}
		if !foundSuperCompoundAdd {
			t.Fatalf("expected Sub#bump super.val += 5 to emit binary `+` over super_method getter")
		}
		if !foundBoxMake {
			t.Fatalf("expected Box#make static_method in program.Functions")
		}
		if !foundGetterDestr {
			t.Fatalf("expected destructuring getter `const { x } = b` to emit getter method_call")
		}
		// 4. Verify uninitialized generic class static field Box.uninitCount has non-empty Type "i32"!
		foundUninitStatic := false
		for _, g := range r.Program.Globals {
			if g.Name == "Box.uninitCount" {
				foundUninitStatic = true
				if g.Type != "i32" {
					t.Fatalf("expected Box.uninitCount Type 'i32', got %q", g.Type)
				}
			}
		}
		if !foundUninitStatic {
			t.Fatalf("expected Box.uninitCount in program.Globals")
		}
	})

	t.Run("review8_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"system_global_string_read", `const gMsg: string = "hello"; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { for (const [p] of q) { if (gMsg.length > 0) p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"system_global_refbox_read", `class RefBox { val: f32 = 1.0; } const gBox = new RefBox(); @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { for (const [p] of q) { p.x = gBox.val; } }`, "r10-kernel-illegal-effect"},
			{"system_global_array_read", `const gArr: f32[] = [1.0]; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { for (const [p] of q) { p.x = gArr[0]; } }`, "r10-kernel-illegal-effect"},
			{"system_returns_string", `const gMsg: string = "hi"; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): string { for (const [p] of q) { p.x = 1.0; } return gMsg; }`, "r10-kernel-illegal-effect"},
			{"system_global_write", `let gCount: i32 = 0; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { gCount = gCount + 1; for (const [p] of q) { p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"gpu_string_enum_read", `enum Msg { A = "hi" } @gpu_kernel export function k(b: StorageBuffer<f32>): void { if (Msg.A.length > 0) b[0] = 1.0; }`, "r11-gpu-illegal-effect"},
			{"abi_iface_compound_getter_throw", `interface HasX { x: i32; } class Thrower implements HasX { get x(): i32 { throw "boom"; } set x(v: i32) {} } export const g: HasX = new Thrower(); @abi export function entry(): void { g.x += 1; }`, "r04-abi-illegal-effect"},
			{"abi_iface_inc_setter_throw", `interface HasX { x: i32; } class Thrower implements HasX { get x(): i32 { return 1; } set x(v: i32) { throw "boom"; } } export const g: HasX = new Thrower(); @abi export function entry(): i32 { return ++g.x; }`, "r04-abi-illegal-effect"},
			{"abstract_setter_scalar_mismatch", `abstract class Base { abstract set val(v: i8); } export function f(b: Base): void { b.val = 5.0 as f32; }`, "r01-d-scalar-type"},
			{"disjoint_generic_class_eq", `class Box<T> { constructor(public v: T) {} } export function f(a: Box<i32>, b: Box<f32>): bool { return (a as Box<i32>) === (b as unknown as Box<f32>); }`, "r01-d-scalar-type"},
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

	t.Run("lsp_hover_binary_expr_preserves_scalar", func(t *testing.T) {
		src := "export function f(): i8 { const a = 1 as i8; const b = a + 1; return b; }\n"
		hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/bin.ts",
			Files: map[string]string{"/src/bin.ts": src},
			Line: 0, Character: 51,
		})
		if hov.Hover == nil || !strings.Contains(hov.Hover.Contents, "i8") || strings.Contains(hov.Hover.Contents, "f64") {
			t.Fatalf("expected hover on `b` (`const b = a + 1`) to show 'i8', got %+v", hov.Hover)
		}
	})
}

func TestTsfgReview9AdversarialRegressions(t *testing.T) {
	t.Run("generic_static_method_on_generic_class_dts_interface_call_accessors_pick_getter_and_array_hof_i32_index", func(t *testing.T) {
		dts := `
export interface NativeApi {
	compute(x: i8): f32;
}
`
		src := `
import { NativeApi } from "./api";
class Box<T> {
	static id<U>(x: U): U { return x; }
	static makePair<A, B>(a: A, b: B): [A, B] { return [a, b]; }
}
class Vec {
	get x(): f32 { return 1.5; }
	y: i8 = 2;
}
interface IAcc {
	get val(): i8;
	set val(v: i8);
}
export function testAll(api: NativeApi, p: Pick<Vec, "x">, acc: IAcc, xs: i8[]): f32 {
	const r1: i8 = Box.id(5 as i8);
	const pr = Box.makePair(r1, 2.5 as f32);
	acc.val = pr[0];
	const v: i8 = acc.val;
	const mapped = xs.map((el: i8, idx: i32): i8 => {
		const y = el + (idx === 0 ? (1 as i8) : (0 as i8));
		return y;
	});
	return api.compute(v + mapped[0]) + p.x + pr[1];
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/api.d.ts", Content: dts},
			inputFile{Path: "/src/r9_all.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		foundBoxId := false
		for _, fn := range r.Program.Functions {
			if fn.Name == "Box#id__i8" && fn.Kind == "static_method" && fn.ReturnType == "i8" {
				foundBoxId = true
			}
			if fn.Name == "testAll" {
				for _, st := range fn.Body {
					if st.Kind == "var" && st.Name == "r1" && (st.Expr == nil || st.Expr.Target == "" || st.Expr.Type != "i8") {
						t.Fatalf("expected Box.id(5 as i8) to emit valid Target and Type 'i8', got %+v", st.Expr)
					}
				}
			}
		}
		if !foundBoxId {
			t.Fatalf("expected Box#id__i8 static_method in program.Functions")
		}
	})

	t.Run("cross_dependent_hoisted_fns_forward_destructure_and_block_arrow_inference", func(t *testing.T) {
		src := `
export function crossHoisted(): i8 {
	const g = () => f1();
	const x = f2();
	const k = 3 as i8;
	function f1() { return x; }
	function f2() { return k; }
	return g();
}
export function forwardDestr(): i8 {
	const g = () => x;
	const [x, y] = makePair();
	function makePair() { return [5 as i8, 6 as i8] as const; }
	if (y === 0) return 0 as i8;
	return g();
}
export function blockArrow(): i8 {
	const h = (v: i8) => {
		const y = v + 1;
		return y;
	};
	const x = h(1 as i8);
	function f1() { return x; }
	return f1();
}
`
		r := compileHirTest(t, inputFile{Path: "/src/r9_hoist.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			if strings.HasSuffix(fn.ID, "#f1") && fn.ReturnType != "i8" {
				t.Fatalf("expected hoisted f1 returnType 'i8', got %q (%+v)", fn.ReturnType, fn)
			}
		}
	})

	t.Run("review9_soundness_rejections", func(t *testing.T) {
		dts := `export interface NativeCfg { rate: f32; }`
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"dts_interface_structural_mismatch", `import { NativeCfg } from "./cfg"; function take(c: NativeCfg): void {} export function run(): void { const o = { rate: 1 as i32 }; take(o); }`, "r01-d-scalar-type"},
			{"system_tuple_global_refbox", `class RefBox { v: i32 = 1; } const gTup: [RefBox, i32] = [new RefBox(), 7]; function ignore(b: RefBox): i32 { return 1; } @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { const n = ignore(gTup[0]); for (const [p] of q) { p.x = toF32(n); } }`, "r10-kernel-illegal-effect"},
			{"system_tuple_global_string", `const gTup: [string, i32] = ["hi", 1]; @component class P { x: f32 = 0.0; } @system export function s(q: Query<[Write<P>]>): void { const st = gTup[0]; for (const [p] of q) { if (st.length > 0) p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"nullable_disjoint_generic_eq", `class Box<T> { constructor(public v: T) {} } export function cmp(a: Box<i32> | undefined, b: Box<f32> | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"nullable_disjoint_array_eq", `export function cmp(a: i8[] | undefined, b: f32[] | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"nullable_disjoint_struct_eq", `export function cmp(a: { x: i8 } | undefined, b: { x: f32 } | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t,
					inputFile{Path: "/src/cfg.d.ts", Content: dts},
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

	t.Run("lsp_hover_string_concat_call_destructure_and_no_nested_fn_sig_collision", func(t *testing.T) {
		src := "function helper() { return 1 as i8; }\nexport function foo(x: i32): i32 {\n  const s = (1 as i8) + 'abc';\n  const c = helper();\n  const [a, b] = [1 as i8, 2.5 as f32];\n  function foo(z: string): string { return z; }\n  if (s.length > 0 && a === c && b > 0.0 && foo('k').length > 0) return x;\n  return x;\n}\n"
		// 1. Hover `s` -> string (not i8!)
		hovS := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp9.ts",
			Files: map[string]string{"/src/lsp9.ts": src},
			Line: 2, Character: 8,
		})
		if hovS.Hover == nil || !strings.Contains(hovS.Hover.Contents, "string") {
			t.Fatalf("expected hover on `s = (1 as i8) + 'abc'` to show 'string', got %+v", hovS.Hover)
		}
		// 2. Hover `c` -> i8 (not f64!)
		hovC := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp9.ts",
			Files: map[string]string{"/src/lsp9.ts": src},
			Line: 3, Character: 8,
		})
		if hovC.Hover == nil || !strings.Contains(hovC.Hover.Contents, "i8") {
			t.Fatalf("expected hover on `c = helper()` to show 'i8', got %+v", hovC.Hover)
		}
		// 3. Hover `a` -> i8 (from destructured `[1 as i8, 2.5 as f32]`)
		hovA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp9.ts",
			Files: map[string]string{"/src/lsp9.ts": src},
			Line: 4, Character: 9,
		})
		if hovA.Hover == nil || !strings.Contains(hovA.Hover.Contents, "i8") {
			t.Fatalf("expected hover on destructured `a` to show 'i8', got %+v", hovA.Hover)
		}
		// 4. Hot-reload diagnostics: nested `function foo(z: string)` MUST NOT collide with top-level `export function foo(x: i32): i32`!
		diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp9.ts",
			Files:          map[string]string{"/src/lsp9.ts": src},
			PrevSignatures: map[string]string{"foo": "(i32)=>i32"},
		})
		if diagResp.Signatures["foo"] != "(i32)=>i32" {
			t.Fatalf("expected top-level foo signature '(i32)=>i32', got %q", diagResp.Signatures["foo"])
		}
		for _, d := range diagResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload collision with nested function foo: %+v", d)
			}
		}
	})
}

func TestTsfgReview10AdversarialRegressions(t *testing.T) {
	t.Run("fn_union_return_unambiguous_generic_sub_shadow_pick_forward_helper_multihop_hoist_shorthand_multireturn_static_getter_opt_call", func(t *testing.T) {
		src := `
class Base<T> {
	v: T;
	constructor(v: T) { this.v = v; }
}
class Sub<T> extends Base<i8> {
	extra: T;
	constructor(v: i8, e: T) { super(v); this.extra = e; }
}
export function testSubShadow(): i8 {
	return new Sub<bool>(3 as i8, true).v;
}
export function usePickForward(p: Pick<Vec, "x">) { return p.x; }
class Vec {
	static get s(): i8 { return 1 as i8; }
	get x() { return helper(1 as i8); }
	y: f32 = 1.0;
}
export function helper(a: i8) { return a; }
export function testPartialExcludesStaticGet(p: Partial<Vec>): f32 | undefined {
	const sv: i8 = Vec.s;
	if (sv > 0) return p.y;
	return undefined;
}
export function testFnUnionReturn(flag: bool): i8 | undefined {
	const f = (): i8 | undefined => flag ? (1 as i8) : undefined;
	return f();
}
export function testMapUnionReturn(xs: i32[]) {
	return xs.map((x): i8 | string => x > 0 ? (1 as i8) : "a");
}
export function testMultiHopHoist(): i8 {
	const g = () => f1();
	const x = f3();
	function f1() { return f2(); }
	function f2() { return x; }
	function f3() { return 4 as i8; }
	return g();
}
export function testShorthandHoist(): i8 {
	const g = () => f1();
	const x = f2();
	function f1() { return { x }.x; }
	function f2() { return 6 as i8; }
	return g();
}
export function testMultiBranchBlockArrow(xs: i32[]) {
	return xs.map((x) => {
		if (x > 0) return 1 as i8;
		return undefined;
	});
}
class GenStatic<T> {
	static id<U>(x: U): U { return x; }
}
export function testOptStaticCall(): i8 | undefined {
	return GenStatic.id?.(5 as i8);
}
`
		r := compileHirTest(t, inputFile{Path: "/src/r10_all.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			switch fn.Name {
			case "usePickForward":
				if fn.ReturnType != "i8" {
					t.Fatalf("expected usePickForward returnType 'i8', got %q", fn.ReturnType)
				}
			case "helper":
				if fn.ReturnType != "i8" || len(fn.Params) != 1 || fn.Params[0].Type != "i8" {
					t.Fatalf("expected helper(a:i8)->i8, got params=%+v ret=%q", fn.Params, fn.ReturnType)
				}
			case "testMapUnionReturn":
				if fn.ReturnType != "Array<i8|string>" {
					t.Fatalf("expected testMapUnionReturn 'Array<i8|string>', got %q", fn.ReturnType)
				}
			case "testMultiBranchBlockArrow":
				if fn.ReturnType != "Array<i8|undefined>" {
					t.Fatalf("expected testMultiBranchBlockArrow 'Array<i8|undefined>', got %q", fn.ReturnType)
				}
			case "testFnUnionReturn":
				if len(fn.Body) < 2 || fn.Body[1].Expr == nil || fn.Body[1].Expr.Type != "i8|undefined" {
					t.Fatalf("expected f() call type 'i8|undefined', got %+v", fn.Body)
				}
			case "testOptStaticCall":
				if len(fn.Body) < 1 || fn.Body[0].Expr == nil || !fn.Body[0].Expr.Optional || fn.Body[0].Expr.Type != "i8|undefined" {
					t.Fatalf("expected GenStatic.id?.(5 as i8) Optional=true Type='i8|undefined', got %+v", fn.Body)
				}
			case "Vec#s":
				if fn.Kind != "static_getter" || len(fn.Params) != 0 {
					t.Fatalf("expected Vec#s to be static_getter with 0 params, got kind=%q params=%+v", fn.Kind, fn.Params)
				}
			}
			if strings.HasSuffix(fn.ID, "#f1") && fn.ReturnType != "i8" {
				t.Fatalf("expected hoisted %s returnType 'i8', got %q", fn.ID, fn.ReturnType)
			}
		}
		// Verify Partial<Vec> does NOT contain static getter `s`!
		for _, fn := range r.Program.Functions {
			if fn.Name == "testPartialExcludesStaticGet" && len(fn.Params) == 1 {
				for _, td := range r.Program.Types {
					if td.ID == fn.Params[0].Type {
						for _, f := range td.Fields {
							if f.Name == "s" {
								t.Fatalf("static getter 's' leaked into Partial<Vec>: %+v", td.Fields)
							}
						}
					}
				}
			}
		}
	})

	t.Run("review10_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"abi_structural_accessor_iface_throw", `interface IAcc { get val(): i8; set val(v: i8); } class Thrower { get val(): i8 { throw "boom"; } set val(v: i8) {} } @abi export function entry(): i8 { const g: IAcc = new Thrower(); return g.val; }`, "r04-abi-illegal-effect"},
			{"distinct_generic_classes_different_tparam_names", `class Box1<T> { x: T; constructor(x: T) { this.x = x; } } class Box2<U> { x: U; constructor(x: U) { this.x = x; } } export function f(): i8 { const b: Box1<i8> = new Box2<f32>(1.5 as f32); return b.x; }`, "r01-d-scalar-type"},
			{"iface_getter_vs_class_field_scalar_mismatch", `interface IAcc { get val(): i8; } class Impl implements IAcc { val: f32 = 1.5; } export function f(): i8 { const a: IAcc = new Impl(); return a.val; }`, "r01-d-scalar-type"},
			{"chained_as_cast_laundering_via_nullable_union", `export function f(a: i8): f32 { return ((a as unknown) as (f32 | undefined))!; }`, "r01-d-scalar-type"},
			{"eq_disjoint_map_nullable", `export function cmp(a: Map<i8, i32> | undefined, b: Map<f32, i32> | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"eq_disjoint_tuple_nullable", `export function cmp(a: [i8, i32] | undefined, b: [f32, i32] | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"eq_disjoint_fn_nullable", `export function cmp(a: ((x: i8) => i32) | undefined, b: ((x: f32) => i32) | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"eq_disjoint_union_array", `export function cmp(a: i8[] | string, b: f32[]): bool { return a === b; }`, "r01-d-scalar-type"},
			{"eq_disjoint_cross_kind_class_struct", `class Box<T> { constructor(public v: T) {} } export function cmp(a: Box<i8>, b: { v: f32 }): bool { return a === b; }`, "r01-d-scalar-type"},
			{"generic_interface_method_rejected", `interface Mapper { mapVal<T>(x: T): T; } class Impl implements Mapper { mapVal<T>(x: T): T { return x; } } export function f(): i8 { const m: Mapper = new Impl(); return m.mapVal(5 as i8); }`, "r01-unsupported-generic-interface-method"},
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

	t.Run("lsp_hover_generic_call_and_call_destructured_bindings", func(t *testing.T) {
		src := "function id<T>(x: T): T { return x; }\nfunction makePair() { return [1 as i8, 2.5 as f32] as const; }\nexport function f(): i8 {\n  const c = id(5 as i8);\n  const [a, b] = makePair();\n  if (b > 0.0) return c + a;\n  return a;\n}\n"
		hovC := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp10.ts",
			Files: map[string]string{"/src/lsp10.ts": src},
			Line: 3, Character: 8,
		})
		if hovC.Hover == nil || !strings.Contains(hovC.Hover.Contents, "i8") || strings.Contains(hovC.Hover.Contents, ": T") {
			t.Fatalf("expected hover on `c = id(5 as i8)` to show 'i8' (not 'T'), got %+v", hovC.Hover)
		}
		hovA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp10.ts",
			Files: map[string]string{"/src/lsp10.ts": src},
			Line: 4, Character: 9,
		})
		if hovA.Hover == nil || !strings.Contains(hovA.Hover.Contents, "i8") || strings.Contains(hovA.Hover.Contents, "f64") {
			t.Fatalf("expected hover on `a` (`const [a, b] = makePair()`) to show 'i8', got %+v", hovA.Hover)
		}
	})
}

func TestTsfgReview11AdversarialRegressions(t *testing.T) {
	t.Run("static_accessors_generic_static_forward_class_inherited_generic_method_union_receiver_bare_return_and_dts_class", func(t *testing.T) {
		dts := `
export declare class NativeVec {
	x: f32;
	constructor(x: f32);
	scale(k: f32): i8;
	static create(x: f32): NativeVec;
}
export declare namespace A {
	function f(x: i8): i8;
}
export declare namespace B {
	function f(x: f32): f32;
}
`
		src := `
import { NativeVec, A, B } from "./native";

class Vec {
	static _v: i8 = 1 as i8;
	static get s(): i8 { return Vec._v; }
	static set s(v: i8) { Vec._v = v; }
}
class GenBox<T> {
	static _g: i8 = 2 as i8;
	static get s(): i8 { return GenBox._g; }
	static set s(v: i8) { GenBox._g = v; }
	v: T;
	constructor(v: T) { this.v = v; }
}
export function testStaticAccessors(): i8 {
	Vec.s = 5 as i8;
	Vec.s += 1 as i8;
	Vec.s++;
	GenBox.s = 7 as i8;
	GenBox.s++;
	return Vec.s + GenBox.s;
}

export class ForwardUser {
	x = new ForwardTarget().getVal();
	y = ForwardTarget.make();
}
class ForwardTarget {
	getVal() { return 5 as i8; }
	static make() { return 6 as i8; }
}

class Base<T> {
	v: T;
	constructor(v: T) { this.v = v; }
	pair<U = T>(u?: U): [T, U | undefined] { return [this.v, u]; }
}
class Sub<T> extends Base<i8> {
	extra: T;
	constructor(v: i8, e: T) { super(v); this.extra = e; }
	make(): [i8, i8 | undefined] { return this.pair(); }
}
export function testInheritedGenDefault(s: Sub<bool>): [i8, i8 | undefined] {
	const p1 = s.pair();
	const p2 = s.make();
	return p1[0] > p2[0] ? p1 : p2;
}

interface IA { foo(): i8; readonly v: i8; }
interface IB { foo(): i8; readonly v: i8; }
class SA implements IA { foo(): i8 { return 1 as i8; } get v(): i8 { return 3 as i8; } }
class SB implements IB { foo(): i8 { return 2 as i8; } v: i8 = 4 as i8; }
export function testUnionDispatch(flag: bool): i8 {
	const x: IA | IB = flag ? new SA() : new SB();
	return x.foo() + x.v;
}

export function testBareReturnUnion(flag: bool) {
	if (flag) return;
	return 1 as i8;
}

export function testDtsAmbient(): i8 {
	const v = new NativeVec(1.5 as f32);
	const v2 = NativeVec.create(2.5 as f32);
	const a = A.f(3 as i8);
	const b = B.f(4.5 as f32);
	if (b > 0.0 && v2.x > 0.0) return v.scale(2.0 as f32) + a;
	return a;
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/native.d.ts", Content: dts},
			inputFile{Path: "/src/r11_ok.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		var sawVecGetBody, sawVecSetBody, sawGenGetBody, sawGenSetBody bool
		var sawDtsA, sawDtsB, sawUnionMethodCall bool
		for _, fn := range r.Program.Functions {
			switch fn.ID {
			case "static_get:/src/r11_ok.ts:Vec#s":
				sawVecGetBody = len(fn.Body) > 0
			case "static_set:/src/r11_ok.ts:Vec#s":
				sawVecSetBody = len(fn.Body) > 0
			case "static_get:/src/r11_ok.ts:GenBox#s":
				sawGenGetBody = len(fn.Body) > 0
			case "static_set:/src/r11_ok.ts:GenBox#s":
				sawGenSetBody = len(fn.Body) > 0
			}
			if fn.Name == "testBareReturnUnion" && fn.ReturnType != "i8|undefined" {
				t.Fatalf("expected testBareReturnUnion returnType 'i8|undefined', got %q", fn.ReturnType)
			}
			if fn.Name == "testUnionDispatch" {
				for _, st := range fn.Body {
					if st.Kind == "return" && st.Expr != nil && st.Expr.Left != nil && st.Expr.Left.Kind == "method_call" && st.Expr.Left.Type == "i8" {
						sawUnionMethodCall = true
					}
				}
			}
			if fn.Name == "testDtsAmbient" {
				hasHostCall := false
				for _, eff := range fn.Effects {
					if eff == "host_call" {
						hasHostCall = true
					}
				}
				if !hasHostCall {
					t.Fatalf("expected testDtsAmbient to carry host_call effect, got %+v", fn.Effects)
				}
				raw, _ := json.Marshal(fn.Body)
				s := string(raw)
				sawDtsA = strings.Contains(s, `"extern:/src/native.d.ts:A.f"`)
				sawDtsB = strings.Contains(s, `"extern:/src/native.d.ts:B.f"`)
			}
			if strings.Contains(fn.Name, "pair__unknown") {
				t.Fatalf("inherited generic method default leaked unknown specialization: %s", fn.Name)
			}
		}
		if !sawVecGetBody || !sawVecSetBody || !sawGenGetBody || !sawGenSetBody {
			t.Fatalf("expected non-empty static getter/setter bodies: vecGet=%v vecSet=%v genGet=%v genSet=%v",
				sawVecGetBody, sawVecSetBody, sawGenGetBody, sawGenSetBody)
		}
		if !sawUnionMethodCall {
			t.Fatalf("expected (IA | IB).foo() to emit method_call with exact type i8")
		}
		if !sawDtsA || !sawDtsB {
			t.Fatalf("expected distinct qualified extern IDs A.f (%v) and B.f (%v)", sawDtsA, sawDtsB)
		}
		for _, td := range r.Program.Types {
			if td.Name == "ForwardUser" {
				for _, f := range td.Fields {
					if f.Type != "i8" {
						t.Fatalf("expected ForwardUser.%s to preserve i8, got %q", f.Name, f.Type)
					}
				}
			}
		}
	})

	t.Run("review11_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			{
				"abi_throw_via_static_getter",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Vec { static get s(): i8 { throw "boom"; } } @abi export function entry(): i8 { return Vec.s; }`}},
				"r04-abi-illegal-effect",
			},
			{
				"system_global_write_via_static_getter",
				[]inputFile{{Path: "/src/bad.ts", Content: `let gCount: i32 = 0; class Counter { static get next(): i32 { gCount = gCount + 1; return gCount; } } @component class P { x: f32 = 0.0; } @system export function sys(q: Query<[Write<P>]>): void { const n = Counter.next; for (const [p] of q) { p.x = toF32(n); } }`}},
				"r10-kernel-illegal-effect",
			},
			{
				"as_launder_via_Number",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(x: i32): f32 { const n: Number = x; return n as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"as_launder_via_structural_interface",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface HasToStr { toString(): string; } export function f(x: i32): f32 { const n: HasToStr = x; return n as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"forward_unannotated_getter_iface_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface I { val: i8; } export class Caller { run(): i8 { const x: I = new C(); return x.val; } } class C { get val() { return 1.5 as f32; } }`}},
				"r01-d-scalar-type",
			},
			{
				"dts_declare_class_ctor_scalar_mismatch",
				[]inputFile{
					{Path: "/src/native.d.ts", Content: `export declare class NativeVec { x: f32; constructor(x: f32); }`},
					{Path: "/src/bad.ts", Content: `import { NativeVec } from "./native"; export function f(a: i32): NativeVec { return new NativeVec(a); }`},
				},
				"r01-d-scalar-type",
			},
			{
				"mutable_iface_prop_vs_mismatched_setter",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface I { val: i8; } class C implements I { get val(): i8 { return 1 as i8; } set val(v: f32) {} } export function f(): void { const i: I = new C(); i.val = 2 as i8; }`}},
				"r01-d-scalar-type",
			},
			{
				"asymmetric_union_plus_scalar",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(a: i8 | f32, b: i8): f64 { return toF64(a + b); }`}},
				"r01-d-scalar-type",
			},
			{
				"uninstantiated_generic_for_in_rejected",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function deadGen<T>(o: T): void { for (const k in o) {} }`}},
				"r01-forbid-for-in",
			},
			{
				"uninstantiated_generic_rest_param_rejected",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function deadGen<T>(...xs: T[]): i32 { return xs.length as i32; }`}},
				"r01-unsupported-rest",
			},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, bc.files...)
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

	t.Run("lsp_arrow_precedence_obj_destructure_generic_method_hover_static_keys_and_opt_completion", func(t *testing.T) {
		if got := lspNormalizeTypeText("(x: i32) => i8 | undefined"); got != "fn(i32)->(i8|undefined)" {
			t.Fatalf("expected fn(i32)->(i8|undefined), got %q", got)
		}
		if got := lspNormalizeTypeText("(x: i32) => i8[]"); got != "fn(i32)->Array<i8>" {
			t.Fatalf("expected fn(i32)->Array<i8>, got %q", got)
		}
		if got := lspNormalizeTypeText("((x: i32) => i8) | undefined"); got != "fn(i32)->i8|undefined" {
			t.Fatalf("expected fn(i32)->i8|undefined, got %q", got)
		}

		src := "class Box<T> {\n  constructor(public v: T) {}\n  pair<U>(u: U): [T, U] { return [this.v, u]; }\n}\nfunction makeObj(): { x: i8; y: f32 } { return { x: 1 as i8, y: 2.0 as f32 }; }\nexport class Svc {\n  static get tag(): i8 { return 1 as i8; }\n}\nexport function test(b: Box<f32>, opt: Box<i8> | undefined): i8 {\n  const { x } = makeObj();\n  const p = b.pair(5 as i8);\n  if (p[0] > 0.0 && opt?.v !== undefined) return x + Svc.tag;\n  return x;\n}\n"
		hovX := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp11.ts",
			Files: map[string]string{"/src/lsp11.ts": src},
			Line: 9, Character: 10,
		})
		if hovX.Hover == nil || !strings.Contains(hovX.Hover.Contents, "i8") || strings.Contains(hovX.Hover.Contents, "f64") {
			t.Fatalf("expected hover on `const { x } = makeObj()` to show i8, got %+v", hovX.Hover)
		}
		hovP := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp11.ts",
			Files: map[string]string{"/src/lsp11.ts": src},
			Line: 10, Character: 8,
		})
		if hovP.Hover == nil || !strings.Contains(hovP.Hover.Contents, "[f32, i8]") {
			t.Fatalf("expected hover on `p = b.pair(5 as i8)` to show '[f32, i8]', got %+v", hovP.Hover)
		}
		// Static getter hot-reload signature key parity
		diag1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp11.ts",
			Files: map[string]string{"/src/lsp11.ts": src},
		})
		if diag1.Signatures["Svc#static_get:tag"] != "()=>i8" {
			t.Fatalf("expected Svc#static_get:tag signature '()=>i8', got %+v", diag1.Signatures)
		}
		// Optional-chaining dot completion `opt?.`
		optCompSrc := "class Box<T> { val: T; constructor(v: T) { this.val = v; } }\nexport function f(opt: Box<i8> | undefined): void {\n  opt?.\n}\n"
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/optcomp.ts",
			Files: map[string]string{"/src/optcomp.ts": optCompSrc},
			Line: 2, Character: 7,
		})
		foundVal := false
		for _, it := range compResp.Completions {
			if it.Label == "val" && strings.Contains(it.Detail, "i8") {
				foundVal = true
			}
		}
		if !foundVal {
			t.Fatalf("expected optional-chaining completion `opt?.` to suggest val: i8, got %+v", compResp.Completions)
		}
	})
}

func TestTsfgReview12AdversarialRegressions(t *testing.T) {
	t.Run("inherited_static_methods_partial_accessor_override_dotted_dts_ns_extern_host_call_union_inc_speculative_union_and_falloff_return", func(t *testing.T) {
		dts := `
export declare class NativeAcc {
	get val(): i32;
	set val(v: i32);
}
export declare namespace A.B {
	function f(x: i8): i8;
}
`
		src := `
import { NativeAcc, A } from "./nat12";

class Base {
	static create(): i8 { return 6 as i8; }
	static get s(): i8 { return 5 as i8; }
	static set s(v: i8) {}
}
class Sub extends Base {}
class PartialSub extends Base {
	static set s(v: i8) {}
}
export function testInheritedStatics(): i8 {
	Sub.s = 3 as i8;
	PartialSub.s += 1 as i8;
	return Sub.create() + Sub.s + PartialSub.s;
}

export function testDottedDts(): i8 {
	return A.B.f(4 as i8);
}

export function incNative(n: NativeAcc): i32 {
	return n.val++;
}
export function destrNative(n: NativeAcc): i32 {
	const { val } = n;
	return val;
}

class AccA { get val(): i8 { return 1 as i8; } set val(v: i8) {} }
class AccB { get val(): i8 { return 2 as i8; } set val(v: i8) {} }
export function testUnionInc(flag: bool): i8 {
	const u: AccA | AccB = flag ? new AccA() : new AccB();
	return u.val++;
}

interface IA { tag: i8; val: i8; }
interface IB { tag: i8; val: f32; }
class SB implements IB { tag: i8 = 1 as i8; val: f32 = 1.5 as f32; }
export function testSpeculativeUnion(): f32 {
	const x: IA | IB = new SB();
	return (x as IB).val;
}

export function testFallOffReturn(flag: bool) {
	if (flag) return 1 as i8;
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/nat12.d.ts", Content: dts},
			inputFile{Path: "/src/r12_ok.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			switch fn.Name {
			case "testDottedDts":
				raw, _ := json.Marshal(fn.Body)
				if !strings.Contains(string(raw), `"extern:/src/nat12.d.ts:A.B.f"`) {
					t.Fatalf("expected extern:/src/nat12.d.ts:A.B.f in testDottedDts, got %s", string(raw))
				}
			case "incNative", "destrNative":
				hasHost := false
				for _, e := range fn.Effects {
					if e == "host_call" {
						hasHost = true
					}
				}
				if !hasHost {
					t.Fatalf("expected %s to carry host_call effect, got %+v", fn.Name, fn.Effects)
				}
			case "testUnionInc":
				raw, _ := json.Marshal(fn.Body)
				if strings.Contains(string(raw), `"op":"++"`) {
					t.Fatalf("expected union getter/setter inc to lower to seq (not unary ++ on method_call), got %s", string(raw))
				}
			case "testFallOffReturn":
				if fn.ReturnType != "i8|undefined" {
					t.Fatalf("expected testFallOffReturn to infer 'i8|undefined', got %q", fn.ReturnType)
				}
			}
		}
	})

	t.Run("review12_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"compound_union_plus_assign", `export function f(a: i8 | f32, b: i8): f64 { a += b; return toF64(a); }`, "r01-d-scalar-type"},
			{"mixed_union_plus_union", `export function f(a: i8 | f32, b: i8 | f32): f64 { return toF64(a + b); }`, "r01-d-scalar-type"},
			{"mixed_union_prop_write", `interface IA { val: i8; } interface IB { val: f32; } export function g(x: IA | IB): void { x.val = 3 as i8; }`, "r01-d-scalar-type"},
			{"box_scalar_into_Object", `export function f(x: i8): void { const o: Object = x; if (o !== undefined) return; }`, "r01-d-scalar-type"},
			{"box_scalar_into_empty_obj_lit", `function box(o: {}): {} { return o; } export function f(x: i8): void { const b = box(x); if (b !== undefined) return; }`, "r01-d-scalar-type"},
			{"abi_throw_via_inherited_static_getter_partial_override", `class Base { static get s(): i8 { throw "boom"; } static set s(v: i8) {} } class Sub extends Base { static set s(v: i8) {} } @abi export function entry(): i8 { Sub.s += 1 as i8; return Sub.s; }`, "r04-abi-illegal-effect"},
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

	t.Run("lsp_inherited_generic_method_hover_and_syntax_error_hir_sig_stability", func(t *testing.T) {
		src := "class Base<T> {\n  constructor(public v: T) {}\n  pair<U>(u: U): [T, U] { return [this.v, u]; }\n}\nclass Sub<T> extends Base<i8> {\n  constructor(v: i8, public extra: T) { super(v); }\n}\nexport function f(s: Sub<bool>): i8 {\n  const p = s.pair(1.5 as f32);\n  if (p[1] > 0.0) return p[0];\n  return 0 as i8;\n}\n"
		hovP := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp12.ts",
			Files: map[string]string{"/src/lsp12.ts": src},
			Line: 8, Character: 8,
		})
		if hovP.Hover == nil || !strings.Contains(hovP.Hover.Contents, "[i8, f32]") {
			t.Fatalf("expected hover on `p = s.pair(1.5 as f32)` (Sub<bool> extends Base<i8>) to show '[i8, f32]', got %+v", hovP.Hover)
		}
		// Clean HIR diagnostics -> record HIR baseline signatures -> introduce syntax error in sibling -> ZERO false r09-hot-reload-signature-change!
		cleanSrc := "class Box<T> { constructor(public x: T) {} }\nexport function useBox(b: Box<i8>): i8 { return b.x; }\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp12_hr.ts",
			Files: map[string]string{"/src/lsp12_hr.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp12_hr.ts",
			Files:          map[string]string{"/src/lsp12_hr.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on syntax-error fallback: %+v", d)
			}
		}
	})
}

func TestTsfgReview13AdversarialRegressions(t *testing.T) {
	t.Run("for_of_static_setter_getter_iface_union_context_map_set_super_default_break_falloff_and_ts_ambient", func(t *testing.T) {
		dts := `export declare class GenNat<T> { static make(): i8; }`
		src := `
import { GenNat } from "./gennat";

declare function hostFn(x: i8): i8;
declare namespace AmbNs {
	class Amb { foo(x: i8): i8; }
	function bar(x: i8): i8;
}

class Base {
	static _v: i8 = 0 as i8;
	static get s(): i8 { return Base._v; }
	static set s(v: i8) { Base._v = v; }
}
export function testForOfStaticSetter(xs: i8[]): i8 {
	for (Base.s of xs) {}
	return Base.s;
}

interface IA { val: i8; }
interface IB { get val(): f32; }
class Good implements IB { val: f32 = 1.5 as f32; }
export function testGetterIfaceUnion(): f32 {
	const x: IA | IB = new Good();
	return (x as IB).val;
}

export function testContextMapSet(): i8 {
	const m: Map<i8, f32> = new Map();
	const s: Set<i8> = new Set();
	m.set(1 as i8, 2.5 as f32);
	s.add(1 as i8);
	return 1 as i8;
}

class BaseDef {
	x: i8;
	constructor(x: i8 = 5 as i8) { this.x = x; }
}
class SubDef extends BaseDef {
	constructor() { super(); }
}
export function testSuperDefault(): i8 {
	return new SubDef().x;
}

export function fallOffWhile(flag: bool) { while (true) { if (flag) break; return 1 as i8; } }
export function fallOffSwitch(x: i32) { switch (x) { case 1: { if (x > 0) break; return 1 as i8; } default: return 2 as i8; } }
export function fallOffLabeled(flag: bool) { outer: { if (flag) break outer; return 1 as i8; } }

export function testTsAmbient(a: AmbNs.Amb): i8 {
	return hostFn(1 as i8) + AmbNs.bar(2 as i8) + a.foo(3 as i8) + GenNat.make();
}
`
		r := compileHirTest(t,
			inputFile{Path: "/src/gennat.d.ts", Content: dts},
			inputFile{Path: "/src/r13_ok.ts", Content: src},
		)
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			switch fn.Name {
			case "testForOfStaticSetter":
				raw, _ := json.Marshal(fn.Body)
				if !strings.Contains(string(raw), `"static_set:/src/r13_ok.ts:Base#s"`) || strings.Contains(string(raw), `"static_get:/src/r13_ok.ts:Base#s","args"`) {
					t.Fatalf("expected for..of Base.s to emit static_set call, got %s", string(raw))
				}
			case "SubDef.constructor":
				raw, _ := json.Marshal(fn.Body)
				if !strings.Contains(string(raw), `"kind":"super_ctor"`) || !strings.Contains(string(raw), `"kind":"undef"`) {
					t.Fatalf("expected super() to pad omitted default arg with undef, got %s", string(raw))
				}
			case "fallOffWhile", "fallOffSwitch", "fallOffLabeled":
				if fn.ReturnType != "i8|undefined" {
					t.Fatalf("expected %s to infer 'i8|undefined', got %q", fn.Name, fn.ReturnType)
				}
			case "testTsAmbient":
				hasHost := false
				for _, e := range fn.Effects {
					if e == "host_call" {
						hasHost = true
					}
				}
				if !hasHost {
					t.Fatalf("expected testTsAmbient to carry host_call, got %+v", fn.Effects)
				}
			}
		}
	})

	t.Run("review13_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			{
				"abi_throw_via_generic_sub_partial_static_override",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { static get s(): i8 { throw "boom"; } static set s(v: i8) {} } class GenSub<T> extends Base { static set s(v: i8) {} } @abi export function entry(): i8 { GenSub.s += 1 as i8; return 0 as i8; }`}},
				"r04-abi-illegal-effect",
			},
			{
				"union_step9_missing_field_bypass",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IA { tag: i8; a: i8; } interface IB { tag: i8; b: f32; } class Bad { tag: i8 = 1 as i8; a: f32 = 1.5 as f32; } export function f(): i8 { const x: IA | IB = new Bad(); return (x as IA).a; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_getter_only_class_vs_field_iface_bypass",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IA { val: i8; } interface IB { other: i8; } class Bad { get val(): f32 { return 1.5 as f32; } } export function f(): i8 { const x: IA | IB = new Bad(); return (x as IA).val; }`}},
				"r01-d-scalar-type",
			},
			{
				"cast_launder_iface_or_string",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IA { a: i8; } export function f1(): f32 { const x: IA | string = { a: 1 as i8 }; return (x as { a: f32 }).a; }`}},
				"r01-d-scalar-type",
			},
			{
				"cast_launder_array_or_string",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f2(): f32 { const x: i8[] | string = [1 as i8]; return (x as f32[])[0]; }`}},
				"r01-d-scalar-type",
			},
			{
				"cast_launder_generic_class_or_string",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { constructor(public v: T) {} } export function f3(): f32 { const x: Box<i8> | string = new Box<i8>(1 as i8); return (x as Box<f32>).v; }`}},
				"r01-d-scalar-type",
			},
			{
				"cast_launder_iface_union",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IA { a: i8; } interface IB { b: f32; } export function f4(): f32 { const x: IA | IB = { a: 1 as i8 }; return (x as { a: f32 }).a; }`}},
				"r01-d-scalar-type",
			},
			{
				"object_lit_spread_scalar_bypass",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f1(): i8 { const other = { a: 1.5 as f32 }; const o: { a: i8 } = { ...other }; return o.a; }`}},
				"r01-d-scalar-type",
			},
			{
				"object_lit_non_nullish_union_bypass",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IA { tag: i8; a: i8; } interface IB { tag: i8; b: f32; } export function f2(): i8 { const u: IA | IB = { tag: 1 as i8, a: 1.5 as f32 }; return (u as IA).a; }`}},
				"r01-d-scalar-type",
			},
			{
				"mixed_scalar_union_inc",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f1(a: i8 | f32): f64 { a++; return toF64(a); }`}},
				"r01-d-scalar-type",
			},
			{
				"mixed_scalar_union_prop_inc",
				[]inputFile{{Path: "/src/bad.ts", Content: `class A { val: i8 = 1 as i8; } class B { val: f32 = 1.5 as f32; } export function f2(flag: bool): f64 { const u: A | B = flag ? new A() : new B(); return toF64(u.val++); }`}},
				"r01-d-scalar-type",
			},
			{
				"exp_assign_non_f64",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f3(a: i8): i8 { let x: i8 = a; x **= 3; return x; }`}},
				"r01-d-scalar-type",
			},
			{
				"unary_plus_string_coercion",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): f64 { return +"123"; }`}},
				"r01-d-scalar-type",
			},
			{
				"system_calls_generic_ambient_dts_static",
				[]inputFile{
					{Path: "/src/gennat.d.ts", Content: `export declare class GenNat<T> { static make(): i8; }`},
					{Path: "/src/bad.ts", Content: `import { GenNat } from "./gennat"; @component class P { x: f32 = 0.0; } @system export function sys(q: Query<[Write<P>]>): void { const n = GenNat.make(); for (const [p] of q) { p.x = toF32(n); } }`},
				},
				"r10-kernel-illegal-effect",
			},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, bc.files...)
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

	t.Run("lsp_syntax_error_fallback_unannotated_return_and_static_getter", func(t *testing.T) {
		cleanSrc := "export function f(x: i32) { return x; }\nexport class Vec { static get s() { return 1 as i8; } }\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp13.ts",
			Files: map[string]string{"/src/lsp13.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp13.ts",
			Files:          map[string]string{"/src/lsp13.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on unannotated return/static getter fallback: %+v", d)
			}
		}
	})
}
