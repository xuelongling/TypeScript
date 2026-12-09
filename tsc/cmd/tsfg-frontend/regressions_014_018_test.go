// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 14-18).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview14AdversarialRegressions(t *testing.T) {
	t.Run("type_literal_methods_getters_and_low_bonuses", func(t *testing.T) {
		src := `
class Point { x: i8 = 1 as i8; y: f32 = 2.5 as f32; }
type Combined = { a: i8 } & { b: f32 };
type Px = Point["x"];

export function getVal(o: { get val(): i8 }): i8 { return o.val; }
export function callFoo(o: { foo(): i8 }): i8 { return o.foo(); }
export function useIntersection(c: Combined): i8 { return c.a; }
export function useIndexedAccess(x: Px): i8 { return x; }
export function usePow(): f64 { const x = 2 ** 3; return x; }

interface IA { tag: i8; a: i8; }
interface IB { tag: i8; b: f32; }
export function unionObjLit(): IA | IB {
  const u: IA | IB = { tag: 1, a: 2 };
  return u;
}
export function validNarrowAndLit(x: f32, flag: bool): f32 | undefined {
  if (flag) {
    return 1 as (f32 | undefined);
  }
  return x as (f32 | undefined);
}
interface GoodLen { readonly length: u32; }
export function useGoodLen(xs: i8[]): u32 {
  const h: GoodLen = xs;
  return h.length;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
	})

	t.Run("map_set_explicit_type_args_in_fields_and_generics", func(t *testing.T) {
		src := `
class Holder {
  m = new Map<i8, f32>();
  s = new Set<i16>();
}
function id<T>(x: T): T { return x; }
export function testMapSet(): bool {
  const h = new Holder();
  h.m.set(1 as i8, 2.5 as f32);
  h.s.add(7 as i16);
  const m2 = id(new Map<i8, f32>());
  m2.set(2 as i8, 3.5 as f32);
  const s2 = id(new Set<i8>());
  s2.add(3 as i8);
  return h.s.has(7 as i16) && s2.has(3 as i8);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_mapset.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
	})

	t.Run("super_generic_method_and_inherited_generic_ctor", func(t *testing.T) {
		src := `
class Base<T> {
  v: T;
  constructor(x: T) { this.v = x; }
  pair<U>(u: U): [T, U] { return [this.v, u]; }
}
class Sub<T> extends Base<T> {
  run(y: f32): [T, f32] {
    const p = super.pair(y);
    return p;
  }
}
export function testInherited(): i8 {
  const s = new Sub(5 as i8);
  const res = s.run(1.5 as f32);
  return res[0];
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_super_ctor.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
	})

	t.Run("for_of_union_setter_super_setter_and_destructuring", func(t *testing.T) {
		src := `
class Base {
  _v: i8 = 0 as i8;
  get v(): i8 { return this._v; }
  set v(x: i8) { this._v = x; }
}
class Sub extends Base {
  fill(xs: i8[]): i8 {
    for (super.v of xs) {}
    return super.v;
  }
}
class A {
  _v: i8 = 0 as i8;
  get v(): i8 { return this._v; }
  set v(x: i8) { this._v = x; }
}
class B {
  _v: i8 = 0 as i8;
  get v(): i8 { return this._v; }
  set v(x: i8) { this._v = x; }
}
export function testForOf(flag: bool, xs: i8[], ps: [i8, f32][]): i8 {
  const u: A | B = flag ? new A() : new B();
  for (u.v of xs) {}
  let a: i8 = 0 as i8;
  let b: f32 = 0.0 as f32;
  for ([a, b] of ps) {}
  const sub = new Sub();
  return sub.fill(xs);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_forof.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		// Ensure no invalid `assign` with `method_call` or `tuple_lit` left-hand side exists!
		fn := findHirFn(t, resp.Program, "testForOf")
		var checkStmts func([]tsfgHirStmt)
		checkStmts = func(stmts []tsfgHirStmt) {
			for _, st := range stmts {
				if st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Left != nil {
					if st.Expr.Left.Kind == "method_call" || st.Expr.Left.Kind == "tuple_lit" {
						t.Fatalf("invalid assign LHS kind %q in for..of lowering: %+v", st.Expr.Left.Kind, st.Expr)
					}
				}
				checkStmts(st.Body)
				checkStmts(st.Then)
				checkStmts(st.Else)
			}
		}
		checkStmts(fn.Body)
	})

	t.Run("stacked_labels_preserve_inner_label_and_falloff", func(t *testing.T) {
		src := `
export function f(flag: bool) {
  a: b: while (true) {
    if (flag) break b;
    return 1 as i8;
  }
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_labels.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		fn := findHirFn(t, resp.Program, "f")
		if fn.ReturnType != "i8|undefined" {
			t.Fatalf("expected i8|undefined return type for break b falloff, got %q", fn.ReturnType)
		}
		if len(fn.Body) != 1 || fn.Body[0].Label != "a" || len(fn.Body[0].Body) != 1 || fn.Body[0].Body[0].Label != "b" {
			t.Fatalf("expected nested labels a -> b, got %+v", fn.Body)
		}
	})

	t.Run("ambient_declare_const_in_ts_is_extern", func(t *testing.T) {
		src := `
declare const gExt: i8;
export function readExt(): i8 { return gExt; }
`
		resp := compileHirTest(t, inputFile{Path: "/src/r14_ambvar.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		for _, m := range resp.Program.Modules {
			for _, gid := range m.GlobalIDs {
				if strings.Contains(gid, "gExt") {
					t.Fatalf("ambient declare const gExt must NOT be emitted as local module global: %v", m.GlobalIDs)
				}
			}
		}
		fn := findHirFn(t, resp.Program, "readExt")
		if len(fn.Body) == 0 || fn.Body[0].Expr == nil || !strings.HasPrefix(fn.Body[0].Expr.Target, "extern:") {
			t.Fatalf("expected extern: global ref for declare const gExt, got %+v", fn.Body)
		}
	})

	t.Run("review14_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			{
				"union_to_union_scalar_launder_1",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(x: i8 | string): f32 { return (x as (f32 | string)) as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_to_union_scalar_launder_2",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function g(x: i8): f32 { const u: i8 | string = x; return (u as (f32 | string)) as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_to_union_scalar_launder_box",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { constructor(public v: T) {} } export function h(x: i8 | Box<i8>): f32 { return (x as (f32 | Box<i8>)) as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_to_union_array_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function j(x: i8[] | string): f32 { return ((x as (f32[] | string)) as f32[])[0]; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_to_union_struct_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function k(x: { a: i8 } | string): f32 { return ((x as ({ a: f32 } | string)) as { a: f32 }).a; }`}},
				"r01-d-scalar-type",
			},
			{
				"binexpr_as_scalar_union",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function m(): f32 | undefined { return (1 + 2) as (f32 | undefined); }`}},
				"r01-d-scalar-type",
			},
			{
				"chained_scalar_widen_then_narrow_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function n(x: i8): f32 { return (x as (i8 | f32)) as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"abi_throw_bypass_optional_iface_prop",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface I { getVal(): i8; opt?: i8; } class Thrower { getVal(): i8 { throw "boom"; } } @abi export function entry(): i8 { const i: I = new Thrower(); return i.getVal(); }`}},
				"r04-abi-illegal-effect",
			},
			{
				"abi_throw_bypass_struct_lit_method",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Thrower { foo(): i8 { throw "boom"; } } @abi export function entry(): i8 { const o: { foo(): i8 } = new Thrower(); return o.foo(); }`}},
				"r04-abi-illegal-effect",
			},
			{
				"abi_throw_bypass_for_of_union_setter",
				[]inputFile{{Path: "/src/bad.ts", Content: `class A { set v(x: i8) { throw "boom"; } } class B { set v(x: i8) {} } @abi export function entry(flag: bool): i8 { const u: A | B = flag ? new A() : new B(); const xs: i8[] = [1 as i8]; for (u.v of xs) {} return 0 as i8; }`}},
				"r04-abi-illegal-effect",
			},
			{
				"type_literal_method_scalar_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Bad { x: i8 = 1 as i8; foo(): f32 { return 1.5 as f32; } } function take(o: { x: i8; foo(): i8 }): i8 { return o.x; } export function main(): i8 { return take(new Bad()); }`}},
				"r01-d-scalar-type",
			},
			{
				"ambient_generic_static_host_call_in_system",
				[]inputFile{
					{Path: "/src/amb.d.ts", Content: `export declare class Amb { static id<T>(x: T): T; }`},
					{Path: "/src/bad.ts", Content: `import { Amb } from "./amb"; @component class P { x: f32 = 0.0; } @system export function sys(q: Query<[Write<P>]>): void { const n = Amb.id(1.5 as f32); for (const [p] of q) { p.x = n; } }`},
				},
				"r10-kernel-illegal-effect",
			},
			{
				"builtin_array_length_interface_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: i8; } export function f(xs: i8[]): i8 { const h: HasLen = xs; return h.length; }`}},
				"r01-d-scalar-type",
			},
			{
				"builtin_array_method_interface_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface BadArr { push(v: f32): f64; } export function f(xs: i8[]): f64 { const b: BadArr = xs; return b.push(1.5 as f32); }`}},
				"r01-d-scalar-type",
			},
			{
				"builtin_array_union_interface_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: i8; } interface IB { z: i8; } export function f(xs: i8[]): i8 { const h: HasLen | IB = xs; return (h as HasLen).length; }`}},
				"r01-d-scalar-type",
			},
			{
				"concrete_accessor_mixed_scalar_union_inc",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { get val(): i8 | f32 { return 1 as i8; } set val(v: i8 | f32) {} } export function f(c: C): f64 { return toF64(c.val++); }`}},
				"r01-d-scalar-type",
			},
			{
				"static_accessor_mixed_scalar_union_inc",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { static get s(): i8 | f32 { return 1 as i8; } static set s(v: i8 | f32) {} } export function f(): f64 { return toF64(C.s++); }`}},
				"r01-d-scalar-type",
			},
			{
				"super_accessor_mixed_scalar_union_inc",
				[]inputFile{{Path: "/src/bad.ts", Content: `class B { get val(): i8 | f32 { return 1 as i8; } set val(v: i8 | f32) {} } class D extends B { inc(): f64 { return toF64(super.val++); } }`}},
				"r01-d-scalar-type",
			},
			{
				"union_spread_scalar_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool): f64 { const other: { a: i8 } | { a: i16 } = flag ? { a: 1 as i8 } : { a: 2 as i16 }; const o: { a: f64 } = { ...other }; return o.a; }`}},
				"r01-d-scalar-type",
			},
			{
				"symmetric_strict_eq_scalar_vs_object",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function cmp(a: i8, b: Object): bool { return a === b; }`}},
				"r01-d-scalar-type",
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

	t.Run("lsp_fallback_aliases_enums_and_scalar_hover", func(t *testing.T) {
		cleanSrc := "type MyInt = i8;\nenum Dir { Up = 1, Down = 2 }\nexport function f(x: MyInt, d: Dir): MyInt { return x; }\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp14.ts",
			Files: map[string]string{"/src/lsp14.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp14.ts",
			Files:          map[string]string{"/src/lsp14.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on type alias / enum fallback: %+v", d)
			}
		}
		hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp14.ts", Line: 0, Character: 14,
			Files: map[string]string{"/src/lsp14.ts": cleanSrc},
		})
		if hoverResp.Hover == nil || strings.Contains(hoverResp.Hover.Contents, "any") || !strings.Contains(hoverResp.Hover.Contents, "i8") {
			t.Fatalf("expected clean scalar hover for i8 without 'any', got %+v", hoverResp.Hover)
		}
	})
}

func TestTsfgReview15AdversarialRegressions(t *testing.T) {
	t.Run("positive_intersections_indexed_access_optional_tuples_pow_and_nullable_arrays", func(t *testing.T) {
		src := `
type CleanI8 = i8 & {};
type NonNullI8 = (i8 | undefined) & {};
type BrandedI8 = i8 & { readonly __brand: "Id" };
type First = [i8, f32][0];
type Elem = i8[][number];
function id<T>(x: T): T { return x; }

export function useClean(x: CleanI8, y: NonNullI8, z: BrandedI8, a: First, b: Elem): i8 {
  return x + y + z + a + b;
}
export function useOptTuple1(p: [i8, f32?]): f32 | undefined { return p[1]; }
export function useOptTuple2(p: [a: i8, b?: f32]): f32 | undefined { return p[1]; }
export function usePowGeneric(): f64 { return id(2 ** 3); }
export function useNullableArray(): i8[] | undefined { return [1, 2]; }
export function validCrossContainers(xs: i8[], s: Span<i8>, u: UniformBuffer<i8>, h: Handle<i8>): i8 {
  const r1: ReadSpan<i8> = s;
  const ub: UniformBuffer<i8> = u;
  const h2: Handle<i8> = h;
  const v1 = r1[0];
  const s1: Span<i8> = xs;
  if (s1.length > 0 && ub.value === (0 as i8) && h2.index === (0 as u32)) {
    return v1;
  }
  const r2: ReadSpan<i8> = xs;
  return r2[0];
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r15_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		f1 := findHirFn(t, resp.Program, "useClean")
		for i, p := range f1.Params {
			if p.Type != "i8" {
				t.Fatalf("expected param %d to be i8, got %q", i, p.Type)
			}
		}
		f2 := findHirFn(t, resp.Program, "useOptTuple2")
		if len(f2.Params) != 1 || f2.Params[0].Type != "[i8,f32|undefined]" {
			t.Fatalf("expected named optional tuple [i8,f32|undefined], got %+v", f2.Params)
		}
	})

	t.Run("interface_accessor_inc_no_empty_direct_call_and_super_prefix", func(t *testing.T) {
		src := `
interface I { get val(): i8; set val(v: i8); }
export function incI(x: I): i8 { return x.val++; }
class Base {
  _v: i8 = 0 as i8;
  get v(): i8 { return this._v; }
  set v(x: i8) { this._v = x; }
}
class Sub extends Base {
  pre(): i8 { return ++super.v; }
}
export function runSub(): i8 { return new Sub().pre(); }
`
		resp := compileHirTest(t, inputFile{Path: "/src/r15_acc.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		fn := findHirFn(t, resp.Program, "incI")
		for _, dc := range fn.DirectCalls {
			if dc == "" {
				t.Fatalf("found empty string in DirectCalls: %+v", fn.DirectCalls)
			}
		}
		pre := findHirFn(t, resp.Program, "Sub#pre")
		retStmt := pre.Body[len(pre.Body)-1]
		if retStmt.Kind != "return" || retStmt.Expr == nil || !retStmt.Expr.Prefix {
			t.Fatalf("expected Prefix=true on ++super.v seq expr, got %+v", retStmt)
		}
	})

	t.Run("unused_dts_global_has_populated_type_and_exported", func(t *testing.T) {
		resp := compileHirTest(t,
			inputFile{Path: "/src/main.ts", Content: `export function main(): i8 { return 1 as i8; }`},
			inputFile{Path: "/src/ext.d.ts", Content: `export declare const UNUSED_C: i8;`},
		)
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		found := false
		for _, g := range resp.Program.Globals {
			if g.Name == "UNUSED_C" {
				found = true
				if g.Type != "i8" || !g.Exported {
					t.Fatalf("expected UNUSED_C to have type i8 and Exported=true, got %+v", g)
				}
			}
		}
		if !found {
			t.Fatalf("expected UNUSED_C global in Program.Globals")
		}
		if strings.Contains(resp.Program.StaticSchemaKey, "UNUSED_C:") && !strings.Contains(resp.Program.StaticSchemaKey, "UNUSED_C:i8") {
			t.Fatalf("expected UNUSED_C:i8 in StaticSchemaKey, got %q", resp.Program.StaticSchemaKey)
		}
	})

	t.Run("review15_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Handle + cross-container + structural->builtin
			{"handle_i8_to_f32", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(h: Handle<i8>): Handle<f32> { return h; }`}}, "r01-d-scalar-type"},
			{"handle_union_as_f32", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(h: Handle<i8> | string): Handle<f32> { return h as Handle<f32>; }`}}, "r01-d-scalar-type"},
			{"array_to_span_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f3(xs: i8[]): Span<f32> { return xs; }`}}, "r01-d-scalar-type"},
			{"array_to_readspan_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f4(xs: i8[]): ReadSpan<f32> { return xs; }`}}, "r01-d-scalar-type"},
			{"span_to_readspan_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f5(s: Span<i8>): ReadSpan<f32> { return s; }`}}, "r01-d-scalar-type"},
			{"array_to_storagebuf_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f6(xs: i8[]): StorageBuffer<f32> { return xs; }`}}, "r01-d-scalar-type"},
			{"tuple_to_readspan_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f7(t: [i8, i8]): ReadSpan<f32> { return t; }`}}, "r01-d-scalar-type"},
			{"struct_to_uniformbuf_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f8(o: { readonly value: i8 }): UniformBuffer<f32> { return o; }`}}, "r01-d-scalar-type"},

			// HIGH-2: Non-scalar chained & erased casts
			{"chained_unknown_array_launder", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(x: i8[]): f32[] { return (x as unknown) as f32[]; }`}}, "r01-d-scalar-type"},
			{"chained_empty_struct_launder", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(x: { a: i8 }): { a: f32 } { return (x as {}) as { a: f32 }; }`}}, "r01-d-scalar-type"},
			{"chained_empty_box_launder", []inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { constructor(public v: T) {} } export function f3(x: Box<i8>): Box<f32> { return (x as {}) as Box<f32>; }`}}, "r01-d-scalar-type"},
			{"chained_subset_struct_launder", []inputFile{{Path: "/src/bad.ts", Content: `export function f4(x: { tag: i8; a: i8 }): f32 { return ((x as { tag: i8 }) as { tag: i8; a: f32 }).a; }`}}, "r01-d-scalar-type"},
			{"chained_haslen_array_launder", []inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: u32; } export function f5(xs: i8[]): f32 { return ((xs as HasLen) as f32[])[0]; }`}}, "r01-d-scalar-type"},
			{"chained_sibling_class_launder", []inputFile{{Path: "/src/bad.ts", Content: `class Base { tag: i8 = 1 as i8; } class A extends Base { val: i8 = 2 as i8; } class B extends Base { val: f32 = 1.5 as f32; } export function f6(): f32 { return ((new A() as Base) as B).val; }`}}, "r01-d-scalar-type"},
			{"chained_unknown_fn_launder", []inputFile{{Path: "/src/bad.ts", Content: `export function f7(fn: (a: i8) => i8): (a: f32) => f32 { return (fn as unknown) as (a: f32) => f32; }`}}, "r01-d-scalar-type"},
			{"chained_empty_union_struct_launder", []inputFile{{Path: "/src/bad.ts", Content: `export function f8(x: { a: i8 } | string): { a: f32 } { return ((x as ({} | string)) as { a: f32 }); }`}}, "r01-d-scalar-type"},
			{"direct_unknown_to_array", []inputFile{{Path: "/src/bad.ts", Content: `export function f9(u: unknown): f32[] { return u as f32[]; }`}}, "r01-d-scalar-type"},
			{"direct_haslen_to_array", []inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: u32; } export function f10(h: HasLen): f32[] { return h as f32[]; }`}}, "r01-d-scalar-type"},

			// HIGH-3: Array literal spread scalar mismatch
			{"array_spread_scalar_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f(ys: f32[]): i8[] { return [...ys]; }`}}, "r01-d-scalar-type"},
			{"tuple_spread_scalar_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f(p: [f32, f32]): [i8, i8] { return [...p]; }`}}, "r01-d-scalar-type"},

			// HIGH-4: Accessor getter-vs-setter mismatch on ++/-- and +=
			{"accessor_inc_getter_setter_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `class C { get val(): i8 { return 1 as i8; } set val(v: f32) {} } export function f(c: C): f32 { return c.val++; }`}}, "r01-d-scalar-type"},
			{"accessor_compound_getter_setter_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `class C { get val(): i8 { return 1 as i8; } set val(v: f32) {} } export function f(c: C): f32 { return (c.val += 1.0 as f32); }`}}, "r01-d-scalar-type"},
			{"static_accessor_inc_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `class C { static get val(): i8 { return 1 as i8; } static set val(v: f32) {} } export function f(): f32 { return C.val++; }`}}, "r01-d-scalar-type"},
			{"super_accessor_compound_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `class B { get val(): i8 { return 1 as i8; } set val(v: f32) {} } class D extends B { f(): f32 { return (super.val += 1.0 as f32); } }`}}, "r01-d-scalar-type"},

			// MEDIUM-7: Destructuring assignment on mixed-scalar union
			{"destructuring_mixed_union_prop", []inputFile{{Path: "/src/bad.ts", Content: `class A { v: i8 = 1 as i8; } class B { v: f32 = 1.5 as f32; } export function f(flag: bool): void { const u: A | B = flag ? new A() : new B(); [u.v] = [2 as i8]; }`}}, "r01-d-scalar-type"},

			// LOW-10: typeof inside @gpu_kernel triggers managed_ref
			{"gpu_kernel_typeof_managed_ref", []inputFile{{Path: "/src/bad.ts", Content: `@gpu_kernel export function k(buf: StorageBuffer<f32>): void { if (typeof buf[0] === typeof buf[0]) { buf[0] = 1.0 as f32; } }`}}, "r11-gpu-illegal-effect"},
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

	t.Run("lsp_indexed_access_fallback_and_enum_hover", func(t *testing.T) {
		cleanSrc := "class Point { x: i8 = 1 as i8; }\nenum Dir { Up = 1, Down = 2 }\nexport function f(x: Point[\"x\"], d: Dir): i8 { return x; }\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp15.ts",
			Files: map[string]string{"/src/lsp15.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp15.ts",
			Files:          map[string]string{"/src/lsp15.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on IndexedAccessType fallback: %+v", d)
			}
		}
		hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp15.ts", Line: 2, Character: 37,
			Files: map[string]string{"/src/lsp15.ts": cleanSrc},
		})
		if hoverResp.Hover == nil || strings.Contains(hoverResp.Hover.Contents, "any") || !strings.Contains(hoverResp.Hover.Contents, "enum Dir") {
			t.Fatalf("expected clean enum hover 'enum Dir', got %+v", hoverResp.Hover)
		}
	})
}

func TestTsfgReview16AdversarialRegressions(t *testing.T) {
	t.Run("positive_typeof_containers_array_spreads_union_arrays_and_callable_ifaces", func(t *testing.T) {
		src := `
function id<T>(x: T): T { return x; }
interface CallableI8 { (x: i8): i8; }

export function useTypeofUniform(u: UniformBuffer<i8>): UniformBuffer<i8> {
  const v: typeof u = u;
  return v;
}
export function useTypeofStorageRead(s: StorageReadBuffer<i8>): StorageReadBuffer<i8> {
  const v: typeof s = s;
  return v;
}
export function spreadWithLitLeft(xs: i8[]): i8[] { return [1, ...xs]; }
export function spreadWithLitRight(xs: i8[]): i8[] { return [...xs, 1]; }
export function spreadGenericId(xs: i8[]): i8[] { return id([...xs]); }
export function unionArrayReturn(): i8[] | string { return [1, 2]; }
export function validCallable(c: CallableI8): i8 {
  const f: CallableI8 = (x: i8): i8 => x;
  const r = f(1 as i8);
  return c(r);
}
export function validTupleSpreadCall(t: [i8, f32]): f32 {
  const take = (a: i8, b: f32): f32 => b;
  return take(...t);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r16_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
	})

	t.Run("review16_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Handle<T> structural laundering
			{
				"handle_structural_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface RawHandle { readonly index: u32; readonly generation: u32; } export function launder(h: Handle<i8>): Handle<f32> { const raw: RawHandle = h; return raw; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-2: Indexable-to-tuple, PromiseLike, typeof Promise
			{
				"array_as_tuple_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(xs: i8[]): [f32, f32] { return xs as [f32, f32]; }`}},
				"r01-d-scalar-type",
			},
			{
				"array_as_tuple_union_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(xs: i8[]): [f32, f32] | string { return xs as ([f32, f32] | string); }`}},
				"r01-d-scalar-type",
			},
			{
				"promise_like_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(p: Promise<i8>): Promise<f32> { const l: PromiseLike<i8> = p; return l as Promise<f32>; }`}},
				"r01-d-scalar-type",
			},
			{
				"typeof_promise_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(p: Promise<i8>): Promise<f32> { const v: typeof p = p; return v; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-3: Chained union sibling class, ()=>void return, subset struct & shared-method generic class
			{
				"chained_sibling_class_union",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { tag: i8 = 1 as i8; } class A extends Base { a: i8 = 2 as i8; } class B extends Base { b: f32 = 1.5 as f32; } export function f(): f32 { return ((new A() as Base) as (B | undefined))!.b; }`}},
				"r01-d-scalar-type",
			},
			{
				"void_fn_to_scalar_fn_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder(fn: () => i8): () => f32 { const v: () => void = fn; return v as (() => f32); }`}},
				"r01-d-scalar-type",
			},
			{
				"void_empty_fn_to_scalar_fn_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderEmpty(): () => f32 { const v: () => void = () => {}; return v as (() => f32); }`}},
				"r01-d-scalar-type",
			},
			{
				"subset_struct_widening_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder1(x: { tag: i8; val: i8 }): f32 { const p: { tag: i8 } = x; return (p as { tag: i8; val: f32 }).val; }`}},
				"r01-d-scalar-type",
			},
			{
				"shared_method_generic_box_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { id(): i32 { return 1; } constructor(public v: T) {} } export function launder2(x: Box<i8>): f32 { const m: { id(): i32 } = x; return (m as Box<f32>).v; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-4: Union of arrays spread bypass
			{
				"union_array_spread_bypass",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, a: i8[], b: f32[]): i8[] { const u = flag ? a : b; return [...u]; }`}},
				"r01-d-scalar-type",
			},
			// MEDIUM-1: Tuple spread call & callable interface mismatch
			{
				"tuple_spread_call_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `function take(a: f32, b: i8): f32 { return a; } export function f(t: [i8, f32]): f32 { return take(...t); }`}},
				"r01-d-scalar-type",
			},
			{
				"callable_interface_scalar_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface C1 { (x: i8): i8; } interface C2 { (x: f64): f64; } export function f(c: C1): C2 { const g: C2 = c; return g; }`}},
				"r01-d-scalar-type",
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

	t.Run("lsp_fallback_record_heritage_unannotated_brand_literal_and_enum_member_hover", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`enum Dir { Up = 1, Down = 2 }`,
			`interface BaseI { x: i8; }`,
			`interface SubI extends BaseI { y: f32; }`,
			`class P { x = 1 as i8; }`,
			`type Branded = (i8 | undefined) & { readonly __b: "Id" };`,
			`export function f1(r: Record<string, i8>, a: SubI["x"], b: P["x"], c: Branded, d: "ok"): "ok" {`,
			`  const e = Dir.Up;`,
			`  if (a === b && b === c && e === Dir.Up && r !== undefined) { return d; }`,
			`  return "ok";`,
			`}`,
		}, "\n") + "\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp16.ts",
			Files: map[string]string{"/src/lsp16.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp16.ts",
			Files:          map[string]string{"/src/lsp16.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on R16 LSP fallback cases: %+v", d)
			}
		}
		// Hover on Dir.Up (line 6, character 16) should show i32, not f64!
		hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp16.ts", Line: 6, Character: 16,
			Files: map[string]string{"/src/lsp16.ts": cleanSrc},
		})
		if hoverResp.Hover == nil || !strings.Contains(hoverResp.Hover.Contents, ": i32") || strings.Contains(hoverResp.Hover.Contents, "f64") {
			t.Fatalf("expected enum member hover ': i32', got %+v", hoverResp.Hover)
		}
	})
}

func TestTsfgReview17AdversarialRegressions(t *testing.T) {
	t.Run("positive_generic_tuple_spread_readspan_lit_local_typeof_and_record", func(t *testing.T) {
		src := `
function gpair<A, B>(a: A, b: B): [A, B] { return [a, b]; }
export function validTupleSpreadGeneric(t: [i8, f32]): [i8, f32] {
  return gpair(...t);
}
export function validReadSpanLit(): i8 {
  const r: ReadSpan<i8> = [1, 2];
  return r[0];
}
export function validLocalTypeof(): i8 {
  const x = 1 as i8;
  const y: typeof x = x;
  return y;
}
export function validRecord(): Record<"a", i8> {
  return { a: 5 };
}
export function validOpenRecord(): Record<string, i8> {
  return { a: 5, b: 6 };
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r17_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
	})

	t.Run("review17_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Optional-field structural widening & Box<T> optional-field laundering
			{
				"opt_field_struct_widening",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder(x: { tag: i8; val: i8 }): f32 | undefined { const p: { tag: i8 } = x; return (p as { tag: i8; val?: f32 }).val; }`}},
				"r01-d-scalar-type",
			},
			{
				"opt_field_generic_box_widening",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { tag: i8 = 1 as i8; val?: T; constructor(v: T) { this.val = v; } } export function launder(x: Box<i8>): f32 | undefined { const p: { tag: i8 } = x; return (p as Box<f32>).val; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-2: Union containing erased/supertype arm
			{
				"union_empty_obj_and_array_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderArr(x: i8[]): f32[] { const u: {} | f32[] = x; return u as f32[]; }`}},
				"r01-d-scalar-type",
			},
			{
				"union_haslen_and_array_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: u32; } export function launderLen(x: i8[]): f32[] { const u: HasLen | f32[] = x; return u as f32[]; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-3: Nested top-erasure inside fn return and array elem
			{
				"nested_fn_ret_empty_obj_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderFnRet(): () => { a: f32 } { const f1: () => { a: i8 } = () => ({ a: 1 as i8 }); const f2: () => {} = f1; return f2 as (() => { a: f32 }); }`}},
				"r01-d-scalar-type",
			},
			{
				"nested_array_elem_empty_obj_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderArrElem(): { a: f32 }[] { const a1: { a: i8 }[] = [{ a: 1 as i8 }]; const a2: {}[] = a1; return a2 as { a: f32 }[]; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-4: PromiseLike from unknown
			{
				"unknown_to_promise_like_launder",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder(p: Promise<i8>): Promise<f32> { const u: unknown = p; const pl = u as PromiseLike<f32>; return pl as Promise<f32>; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-5: Record<K, V> checks
			{
				"record_literal_key_struct_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder1(o: { a: i8 }): Record<"a", f32> { const r: Record<"a", f32> = o; return r; }`}},
				"r01-d-scalar-type",
			},
			{
				"record_to_record_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder2(r: Record<"a", i8>): Record<"a", f32> { return r; }`}},
				"r01-d-scalar-type",
			},
			{
				"record_object_lit_float_for_i8",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder3(): Record<"a", i8> { return { a: 1.5 }; }`}},
				"r01-d-scalar-type",
			},
			{
				"open_record_struct_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launder4(o: { a: i8 }): Record<string, f32> { return o; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-6: Callable-interface and object-method void->scalar laundering
			{
				"callable_iface_void_to_scalar",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface VoidCall { (): void; } interface FloatCall { (): f32; } export function launder(fn: () => void): f32 { const v: VoidCall = fn; return (v as FloatCall)(); }`}},
				"r01-d-scalar-type",
			},
			{
				"method_iface_void_to_scalar",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface VoidM { m(): void; } interface FloatM { m(): f32; } class C implements VoidM { m(): void {} } export function launderM(): f32 { const v: VoidM = new C(); return (v as FloatM).m(); }`}},
				"r01-d-scalar-type",
			},
			// HIGH-7: Spread args in push, new, super, Math, Map
			{
				"array_push_spread_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(dst: i8[], src: f32[]): u32 { return dst.push(...src); }`}},
				"r01-d-scalar-type",
			},
			{
				"new_ctor_spread_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Pair { constructor(public a: f32, public b: i8) {} } export function f(t: [i8, f32]): Pair { return new Pair(...t); }`}},
				"r01-d-scalar-type",
			},
			{
				"super_ctor_spread_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { constructor(public a: f32, public b: i8) {} } class Sub extends Base { constructor(t: [i8, f32]) { super(...t); } } export function f(t: [i8, f32]): Sub { return new Sub(t); }`}},
				"r01-d-scalar-type",
			},
			{
				"math_imul_spread_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(t: [f32, f32]): i32 { return Math.imul(...t); }`}},
				"r01-d-scalar-type",
			},
			{
				"map_set_spread_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(m: Map<f32, i8>, t: [i8, f32]): void { m.set(...t); }`}},
				"r01-d-scalar-type",
			},
			// HIGH-8: for..of on tuple / union of arrays + destructuring union of tuples
			{
				"for_of_mixed_tuple",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderForOfTuple(t: [i8, f32]): f32 { for (const x of t) { const f: f32 = x; return f; } return 0.0 as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"for_of_union_of_arrays",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function launderForOfUnion(flag: bool, a: i8[], b: f32[]): f32 { const u = flag ? a : b; for (const x of u) { return x; } return 0.0 as f32; }`}},
				"r01-d-scalar-type",
			},
			{
				"destructure_union_of_tuples",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function destrUnionTuple(flag: bool, t1: [i8, f32], t2: [f32, i8]): f32 { const u = flag ? t1 : t2; const [a, b] = u; const res: f32 = a; return res; }`}},
				"r01-d-scalar-type",
			},
			// HIGH-9: mixed scalars in array literal targeting Object
			{
				"object_target_mixed_scalar_array_lit",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function badMixedArr(): Object { return [1 as i8, 2.5 as f32]; }`}},
				"r01-d-scalar-type",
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

	t.Run("lsp_typeof_unannotated_const_fallback_and_mixed_enum_hover", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`enum M { A = "x", B = 1 }`,
			`const c = 1 as i8;`,
			`export function f(x: typeof c): typeof c {`,
			`  const ma = M.A;`,
			`  const mb = M.B;`,
			`  if (ma === "x" && mb === M.B) { return x; }`,
			`  return c;`,
			`}`,
		}, "\n") + "\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp17.ts",
			Files: map[string]string{"/src/lsp17.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp17.ts",
			Files:          map[string]string{"/src/lsp17.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on unannotated typeof c fallback: %+v", d)
			}
		}
		hoverA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp17.ts", Line: 3, Character: 15,
			Files: map[string]string{"/src/lsp17.ts": cleanSrc},
		})
		if hoverA.Hover == nil || !strings.Contains(hoverA.Hover.Contents, ": string") {
			t.Fatalf("expected string enum member hover ': string', got %+v", hoverA.Hover)
		}
		hoverB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp17.ts", Line: 4, Character: 15,
			Files: map[string]string{"/src/lsp17.ts": cleanSrc},
		})
		if hoverB.Hover == nil || !strings.Contains(hoverB.Hover.Contents, ": i32") || strings.Contains(hoverB.Hover.Contents, "string") {
			t.Fatalf("expected numeric enum member hover ': i32' in mixed enum, got %+v", hoverB.Hover)
		}
	})
}

func TestTsfgReview18AdversarialRegressions(t *testing.T) {
	t.Run("positive_nested_fn_typeof_local_do_while_mixed_enum_and_contravariant_fn", func(t *testing.T) {
		src := `
enum Mixed { A = "x", B = 1 }
enum Flt { Half = 1.5, Two = 2 }

export function outerTypeof(): i8 {
  const x = 1 as i8;
  function inner(): typeof x { return x; }
  return inner();
}

export function outerDeferredTypeof(): i8 {
  const x = makeVal();
  function makeVal() { return 3 as i8; }
  function inner(a: typeof x): typeof x { return a; }
  return inner(x);
}

export function doWhileTerminates() {
  do {
    return 1 as i8;
  } while (false);
}

export function mixedEnumRet(flag: bool): Mixed {
  return flag ? Mixed.A : Mixed.B;
}

export function floatEnumRet(e: Flt): f64 | i32 {
  return e;
}

export function validContravariantAndWidening(xs: i8[]): f32 {
  const fWide = (x: i8 | f32): void => {};
  const fNarrow: (x: i8) => void = fWide;
  fNarrow(1 as i8);
  const w: ReadSpan<f32 | i8> = xs as ReadSpan<f32 | i8>;
  if (w.length > 0) {
    return 1.5 as f32;
  }
  return 0.0 as f32;
}

export function validDiscriminatedNarrow(flag: bool): f32 {
  const u: { kind: string; a: i8 } | { tag: bool; b: f32 } = flag
    ? { kind: "a", a: 1 as i8 }
    : { tag: true, b: 1.5 as f32 };
  return (u as { tag: bool; b: f32 }).b;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r18_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		dw := findHirFn(t, resp.Program, "doWhileTerminates")
		if dw.ReturnType != "i8" {
			t.Fatalf("expected doWhileTerminates return type 'i8' (not i8|undefined), got %q", dw.ReturnType)
		}
		me := findHirFn(t, resp.Program, "mixedEnumRet")
		if me.ReturnType != "i32|string" {
			t.Fatalf("expected mixedEnumRet return type 'i32|string', got %q", me.ReturnType)
		}
	})

	t.Run("review18_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Nested unknown in containers/structs/tuples/functions & contravariant parameter casts
			{"nested_unknown_array", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(): f32 { const a1: unknown[] = [1 as i8]; return (a1 as f32[])[0]; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_fn_ret", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(): f32 { const fn1: () => unknown = () => 1 as i8; return (fn1 as (() => f32))(); }`}}, "r01-d-scalar-type"},
			{"nested_unknown_struct", []inputFile{{Path: "/src/bad.ts", Content: `export function f3(): f32 { const o1: { x: unknown } = { x: 1 as i8 }; return (o1 as { x: f32 }).x; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_tuple", []inputFile{{Path: "/src/bad.ts", Content: `export function f4(): f32 { const t1: [unknown] = [1 as i8]; return (t1 as [f32])[0]; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_map", []inputFile{{Path: "/src/bad.ts", Content: `export function f5(): f32 | undefined { const m1 = new Map<string, unknown>(); m1.set("k", 1 as i8); return (m1 as Map<string, f32>).get("k"); }`}}, "r01-d-scalar-type"},
			{"nested_unknown_record", []inputFile{{Path: "/src/bad.ts", Content: `export function f6(): f32 { const r1: Record<string, unknown> = { a: 1 as i8 }; return (r1 as Record<string, f32>).a; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_promise", []inputFile{{Path: "/src/bad.ts", Content: `export function f7(p: Promise<unknown>): Promise<f32> { return p as Promise<f32>; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_arr_to_tuple", []inputFile{{Path: "/src/bad.ts", Content: `export function f8(t: [i8, f32]): f32 { const u: unknown[] = t; return (u as [f32, i8])[0]; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_readspan", []inputFile{{Path: "/src/bad.ts", Content: `export function f9(xs: i8[]): f32 { const u: ReadSpan<unknown> = xs; return (u as ReadSpan<f32>)[0]; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_set", []inputFile{{Path: "/src/bad.ts", Content: `export function f10(): Set<f32> { const s = new Set<unknown>(); s.add(1 as i8); return s as Set<f32>; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_handle", []inputFile{{Path: "/src/bad.ts", Content: `export function f11(h: Handle<i8>): Handle<f32> { const u: Handle<unknown> = h; return u as Handle<f32>; }`}}, "r01-d-scalar-type"},
			{"nested_unknown_class_field", []inputFile{{Path: "/src/bad.ts", Content: `class A { x: unknown = 1 as i8; } export function f12(): f32 { const a = new A(); return (a as { x: f32 }).x; }`}}, "r01-d-scalar-type"},
			{"contravariant_fn_unknown_param", []inputFile{{Path: "/src/bad.ts", Content: `export function f13(): void { const fn1 = (x: i8): void => {}; const fn2 = fn1 as ((x: unknown) => void); fn2(1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"contravariant_fn_struct_param", []inputFile{{Path: "/src/bad.ts", Content: `export function f14(): f32 { const fn1 = (x: { a: i8; b: f32 }): f32 => x.b; const fn2 = fn1 as ((x: { a: i8 }) => f32); return fn2({ a: 1 as i8 }); }`}}, "r01-d-scalar-type"},
			{"contravariant_callable_iface", []inputFile{{Path: "/src/bad.ts", Content: `interface C1 { (x: { a: i8; b: f32 }): f32; } interface C2 { (x: { a: i8 }): f32; } export function f15(c: C1): f32 { return (c as C2)({ a: 1 as i8 }); }`}}, "r01-d-scalar-type"},
			{"contravariant_method_iface", []inputFile{{Path: "/src/bad.ts", Content: `interface M1 { m(x: { a: i8; b: f32 }): f32; } interface M2 { m(x: { a: i8 }): f32; } export function f16(o: M1): f32 { return (o as M2).m({ a: 1 as i8 }); }`}}, "r01-d-scalar-type"},
			{"method_bivariance_unknown_param", []inputFile{{Path: "/src/bad.ts", Content: `interface M { m(x: unknown): void; } class C { m(x: i8): void {} } export function f17(): void { const o: M = new C(); o.m(1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"record_unknown_to_struct", []inputFile{{Path: "/src/bad.ts", Content: `export function f18(r: Record<string, unknown>): f32 { return (r as { x: f32 }).x; }`}}, "r01-d-scalar-type"},
			{"struct_unknown_to_record", []inputFile{{Path: "/src/bad.ts", Content: `export function f19(o: { x: unknown }): f32 { return (o as Record<string, f32>).x; }`}}, "r01-d-scalar-type"},

			// HIGH-2: Erased/supertype union arm not discarded when another arm matches tp
			{"union_empty_or_arr_as_readspan", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(flag: bool, x: i8[]): f32 { const u: {} | f32[] = flag ? (x as {}) : [1.5 as f32]; return (u as ReadSpan<f32>)[0]; }`}}, "r01-d-scalar-type"},
			{"union_empty_or_arr_as_readspan_union", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(flag: bool, x: i8[]): ReadSpan<f32> | string { const u: {} | f32[] = flag ? (x as {}) : [1.5 as f32]; return u as (ReadSpan<f32> | string); }`}}, "r01-d-scalar-type"},
			{"union_haslen_or_arr_as_readspan", []inputFile{{Path: "/src/bad.ts", Content: `interface HasLen { readonly length: u32; } export function f3(flag: bool, x: i8[]): f32 { const u: HasLen | f32[] = flag ? x : [1.5 as f32]; return (u as ReadSpan<f32>)[0]; }`}}, "r01-d-scalar-type"},
			{"union_super_struct_as_opt_struct", []inputFile{{Path: "/src/bad.ts", Content: `export function f4(x: { a: i8; val: i8 }): f32 { const u: { a: i8 } | { a: i8; val: f32 } = x as { a: i8 }; return (u as { a: i8; val: f32; extra?: string }).val; }`}}, "r01-d-scalar-type"},

			// HIGH-3: Structural RawHandle & FakePL into union target
			{"raw_handle_to_union", []inputFile{{Path: "/src/bad.ts", Content: `interface RawHandle { readonly index: u32; readonly generation: u32; } export function f1(h: Handle<i8>): Handle<f32> | string { const raw: RawHandle = h; return raw; }`}}, "r01-d-scalar-type"},
			{"fake_promise_like_to_union", []inputFile{{Path: "/src/bad.ts", Content: `class FakePL<T> { then<A, B>(f?: ((v: T) => A | PromiseLike<A>) | null, r?: ((e: unknown) => B | PromiseLike<B>) | null): PromiseLike<A | B> { throw "x"; } } export function f2(p: FakePL<i8>): PromiseLike<f32> | string { return p; }`}}, "r01-d-scalar-type"},

			// HIGH-4: @value and @component value-plane classes
			{"value_class_from_empty_obj", []inputFile{{Path: "/src/bad.ts", Content: `@value class VecF32 { x: f32 = 1.5 as f32; } export function f1(): f32 { const u: {} = { a: 1 }; return (u as VecF32).x; }`}}, "r01-d-scalar-type"},
			{"struct_with_value_class_from_empty_obj", []inputFile{{Path: "/src/bad.ts", Content: `@value class VecI8 { x: i8 = 1 as i8; } @value class VecF32 { x: f32 = 1.5 as f32; } export function f2(): f32 { const o: { v: VecI8 } = { v: new VecI8() }; const u: {} = o; return (u as { v: VecF32 }).v.x; }`}}, "r01-d-scalar-type"},
			{"void_fn_to_value_class_fn", []inputFile{{Path: "/src/bad.ts", Content: `@value class VecF32 { x: f32 = 1.5 as f32; } export function f3(): VecF32 { const v: () => void = () => {}; return (v as (() => VecF32))(); }`}}, "r01-d-scalar-type"},

			// HIGH-5: Record mixed literal+open key union & object-literal Record spreads
			{"record_mixed_literal_string_key", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(o: { a: i8; b: f32 }): Record<"a" | string, i8> { return o; }`}}, "r01-d-scalar-type"},
			{"record_spread_to_record", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(a: Record<string, i8>): Record<string, f32> { return { ...a }; }`}}, "r01-d-scalar-type"},
			{"record_spread_to_opt_struct", []inputFile{{Path: "/src/bad.ts", Content: `export function f3(r: Record<string, i8>): { a?: f32 } { return { ...r }; }`}}, "r01-d-scalar-type"},
			{"record_spread_with_prop_to_record", []inputFile{{Path: "/src/bad.ts", Content: `export function f4(a: Record<string, i8>): Record<string, f32> { return { x: 1.5 as f32, ...a }; }`}}, "r01-d-scalar-type"},

			// HIGH-6: Array.concat with tuple & union of tuples
			{"array_concat_tuple_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f(xs: i8[], t: [f32, f32]): i8[] { return xs.concat(t); }`}}, "r01-d-scalar-type"},
			{"array_concat_union_tuple_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, xs: i8[], t: [f32, f32]): i8[] { const u = flag ? xs : t; return xs.concat(u); }`}}, "r01-d-scalar-type"},

			// HIGH-7: Forward-referenced top-level destructured union-of-tuples global
			{"forward_destructured_union_tuple_global", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): f32 { return ga; } export const [ga, gb] = (true ? ([1 as i8, 2.5 as f32] as [i8, f32]) : ([2.5 as f32, 1 as i8] as [f32, i8]));`}}, "r01-d-scalar-type"},

			// MEDIUM-1: Fractional enum cannot implicitly convert to i32
			{"float_enum_to_i32_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `enum E { A = 1.5 } export function f(e: E): i32 { return e; }`}}, "r01-d-scalar-type"},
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

	t.Run("lsp_scientific_float_fallback_and_float_enum_hover", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`enum F { A = 1.5, B = 2 }`,
			`const s = 1e5;`,
			`export function f(x: typeof s, e: F): typeof s {`,
			`  const fa = F.A;`,
			`  if (fa > 0.0 && e !== F.A) { return x; }`,
			`  return s;`,
			`}`,
		}, "\n") + "\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp18.ts",
			Files: map[string]string{"/src/lsp18.ts": cleanSrc},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp18.ts",
			Files:          map[string]string{"/src/lsp18.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on 1e5 / float enum fallback: %+v", d)
			}
		}
		hoverA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp18.ts", Line: 3, Character: 15,
			Files: map[string]string{"/src/lsp18.ts": cleanSrc},
		})
		if hoverA.Hover == nil || !strings.Contains(hoverA.Hover.Contents, ": f64") {
			t.Fatalf("expected float enum member hover ': f64', got %+v", hoverA.Hover)
		}
	})
}
