// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 23-26).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview23AdversarialRegressions(t *testing.T) {
	// 1. Positive regressions: CRIT-1 valid generic method mutual rec, HIGH-1 fall-off-end SCC propagation,
	//    HIGH-4 valid generic sealed-class nominal downcasts (`Base<i8> as Sub<i8>`), HIGH-5 shadowed self-rec local
	t.Run("positive_r23_generic_mutual_rec_falloff_downcast_and_shadow", func(t *testing.T) {
		src := strings.Join([]string{
			// CRIT-1 valid generic method mutual recursion
			`class GenC {`,
			`  a<T>(n: i32, x: T) { return this.b<T>(n - 1, x); }`,
			`  b<T>(n: i32, x: T) { if (n <= 0) return 1 as i8; const ok: i8 = this.a<T>(n - 1, x); return ok; }`,
			`}`,
			`export function runGenC(): i8 { return new GenC().a<i8>(3, 1 as i8); }`,
			// HIGH-1 fall-off-end mutual recursion SCC must agree on `i8|undefined` on BOTH `b` AND `a`
			`export function fb(n: i32) {`,
			`  if (n <= 0) return 1 as i8;`,
			`  const y = fa(n - 1);`,
			`}`,
			`export function fa(n: i32) { return fb(n - 1); }`,
			`export function useFa(): i8 { return fa(2)!; }`,
			// HIGH-4 valid generic sealed-class nominal downcasts (`Base<i8> as Sub<i8>` and nullable union)
			`class Base<T> { constructor(public a: T) {} }`,
			`class Sub<T> extends Base<T> { b: i8 = 1 as i8; }`,
			`export function castGenSub(x: Base<i8>, y: Base<i8> | undefined): i8 {`,
			`  const s1 = x as Sub<i8>;`,
			`  const s2 = y! as Sub<i8>;`,
			`  return s1.b + s2.b;`,
			`}`,
			// HIGH-5 lexically shadowed variable in self-recursive function must not corrupt inner `const r: f32`
			`export function recShadow(n: i32) {`,
			`  if (n <= 0) return 1 as i8;`,
			`  const r = recShadow(n - 1);`,
			`  if (n === 1) {`,
			`    const r: f32 = 1.5 as f32;`,
			`    const ok: f32 = r;`,
			`  }`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos23.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status ok, got %s: %+v", resp.Status, resp.Diagnostics)
		}
		if fnFa := findHirFn(t, resp.Program, "fa"); fnFa.ReturnType != "i8|undefined" {
			t.Fatalf("expected fa ReturnType=i8|undefined, got %q", fnFa.ReturnType)
		}
		if fnFb := findHirFn(t, resp.Program, "fb"); fnFb.ReturnType != "i8|undefined" {
			t.Fatalf("expected fb ReturnType=i8|undefined, got %q", fnFb.ReturnType)
		}
		// Verify `useFa` call to `fa` has type `i8|undefined` (never stale unboxed `i8`)
		fnUseFa := findHirFn(t, resp.Program, "useFa")
		if len(fnUseFa.Body) == 0 || fnUseFa.Body[0].Expr == nil || fnUseFa.Body[0].Expr.Left == nil || fnUseFa.Body[0].Expr.Left.Type != "i8|undefined" {
			t.Fatalf("expected useFa call to fa to have type i8|undefined, got %+v", fnUseFa.Body)
		}
	})

	// 2. Negative HIR regressions: CRIT-1, HIGH-2 (all 4 union mutable-alias reproducers), HIGH-3 (both symbolic overrides), HIGH-4 free generic subclass
	t.Run("negative_r23_soundness_reproducers", func(t *testing.T) {
		cases := []struct {
			name     string
			src      string
			wantCode string
		}{
			// CRIT-1: Monomorphized generic function mutual recursion scalar bypass
			{
				name: "generic_mutual_rec_fn_scalar_mismatch",
				src: strings.Join([]string{
					`function a<T>(n: i32, x: T) { return b<T>(n - 1, x); }`,
					`function b<T>(n: i32, x: T) { if (n <= 0) return 1 as i8; const bad: f32 = a<T>(n - 1, x); return 1 as i8; }`,
					`export function run(): i8 { return a<i8>(3, 1 as i8); }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-2a: (Sub[] | Base[]) as Base[]
			{
				name: "union_as_sub_array_to_base_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(flag: bool, subs: Sub[], bases: Base[]): void {`,
					`  const w = (flag ? subs : bases) as Base[];`,
					`  w[0] = new Base();`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-2b: (i8[] | (i8|string)[]) as (i8|string)[]
			{
				name: "union_as_narrow_array_to_union_array",
				src: strings.Join([]string{
					`export function f(flag: bool, a: i8[], b: (i8 | string)[]): void {`,
					`  const v = (flag ? a : b) as (i8 | string)[];`,
					`  v[0] = "boom";`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-2c: (Array<{x:i8}> | Array<{get x():i8}>) as Array<{get x():i8}>
			{
				name: "union_as_mutable_field_array_to_getter_array",
				src: strings.Join([]string{
					`class G { get x(): i8 { return 1 as i8; } }`,
					`export function f(flag: bool, xs: Array<{ x: i8 }>, gs: Array<{ get x(): i8 }>): void {`,
					`  const ys = (flag ? xs : gs) as Array<{ get x(): i8 }>;`,
					`  ys.push(new G());`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-2d: ([Sub] | [Base]) as [Base]
			{
				name: "union_as_sub_tuple_to_base_tuple",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(flag: bool, s: [Sub], b: [Base]): void {`,
					`  const w = (flag ? s : b) as [Base];`,
					`  w[0] = new Base();`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-3a: Distinct @value classes in generic method override (`VBox1<U>` vs `VBox2<U>`)
			{
				name: "generic_method_distinct_value_classes",
				src: strings.Join([]string{
					`@value class VBox1<T> { constructor(public readonly x: T) {} }`,
					`@value class VBox2<T> { constructor(public readonly x: T) {} }`,
					`class Base { m<U>(b: VBox1<U>): void {} }`,
					`class Sub extends Base { override m<U>(b: VBox2<U>): void {} }`,
					`export function f(): void { const s: Base = new Sub(); }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-3b: Mutable class union narrowing in generic method override (`MBox<U | i8>` vs `MBox<U>`)
			{
				name: "generic_method_mutable_class_union_narrowing",
				src: strings.Join([]string{
					`class MBox<T> { constructor(public x: T) {} }`,
					`class Base { m<U>(b: MBox<U | i8>): void {} }`,
					`class Sub extends Base { override m<U>(b: MBox<U>): void {} }`,
					`export function f(): void { const s: Base = new Sub(); }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-4 negative: Generic subclass with incompatible type arg (`Base<i8> as Sub<f32>`) still rejected
			{
				name: "generic_sealed_class_mismatched_arg_downcast",
				src: strings.Join([]string{
					`class Base<T> { constructor(public a: T) {} }`,
					`class Sub<T> extends Base<T> { b: i8 = 1 as i8; }`,
					`export function f(x: Base<i8>): f32 { return (x as Sub<f32>).a; }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad23.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error %q, got status=ok", tc.wantCode)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == tc.wantCode {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected diagnostic %q, got %+v", tc.wantCode, resp.Diagnostics)
				}
			})
		}
	})

	// 3. MED-1: LSP hover & completion preserve fixed-width scalars on property-chain generic receivers
	t.Run("lsp_property_chain_generic_receiver_hover_and_completion", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> { private v: T; constructor(v: T) { this.v = v; } get val(): T { return this.v; } }`,
			`const wrap = { inner: new Box<i8>(1 as i8) };`,
			`const b = wrap.inner;`,
			`export function test(): i8 { return wrap.inner.val + b.val; }`,
		}, "\n")
		hoverAt := func(line, col int) string {
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/h23.ts",
				Files: map[string]string{"/src/h23.ts": src}, Line: line, Character: col,
			})
			if resp.Hover == nil {
				t.Fatalf("expected hover at %d:%d, got nil", line, col)
			}
			return resp.Hover.Contents
		}
		// Line 3: `export function test(): i8 { return wrap.inner.val + b.val; }`
		hWrapVal := hoverAt(3, 48)
		if !strings.Contains(hWrapVal, ": i8") || strings.Contains(hWrapVal, "f64") {
			t.Fatalf("hover on wrap.inner.val erased scalar: %s", hWrapVal)
		}
		hBVal := hoverAt(3, 56)
		if !strings.Contains(hBVal, ": i8") || strings.Contains(hBVal, "f64") {
			t.Fatalf("hover on b.val erased scalar: %s", hBVal)
		}
		compSrc := src + "\nconst _c = wrap.inner."
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/h23.ts",
			Files: map[string]string{"/src/h23.ts": compSrc}, Line: 4, Character: 22,
		})
		details := map[string]string{}
		for _, it := range compResp.Completions {
			details[it.Label] = it.Detail
		}
		if details["val"] != "i8" {
			t.Fatalf("completion on wrap.inner. erased scalar: %+v", details)
		}
	})

	// 4. MED-2: LSP broken-parse fallback MUST emit real `r09-hot-reload-signature-change` warnings (not suppress them!)
	t.Run("lsp_broken_parse_emits_real_signature_change_warnings", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class Box { x: i8 = 1 as i8; }`,
			`export function api(b: Box): i8 { return b.x; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr23.ts",
			Files: map[string]string{"/src/hr23.ts": v1},
		})
		if _, ok := cleanResp.Signatures["api"]; !ok {
			t.Fatalf("expected clean signature for api, got %+v", cleanResp.Signatures)
		}
		// Same signature + syntax error elsewhere -> NO false warning
		sameBroken := v1 + "\nconst broken = ;"
		sameResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr23.ts",
			Files:          map[string]string{"/src/hr23.ts": sameBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range sameResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged api: %+v", d)
			}
		}
		// Changed signature + syntax error elsewhere -> MUST emit r09-hot-reload-signature-change
		changedBroken := strings.Join([]string{
			`class Box { x: i8 = 1 as i8; }`,
			`export function api(b: Box, added: i32): f32 { return 1.0 as f32; }`,
			`const broken = ;`,
		}, "\n")
		changedResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr23.ts",
			Files:          map[string]string{"/src/hr23.ts": changedBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		sawWarn := false
		for _, d := range changedResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				sawWarn = true
				break
			}
		}
		if !sawWarn {
			t.Fatalf("expected r09-hot-reload-signature-change warning on changed api during broken parse, got %+v (sigs=%+v)", changedResp.Diagnostics, changedResp.Signatures)
		}
	})
}

func TestTsfgReview24AdversarialRegressions(t *testing.T) {
	// 1. Positive regressions: CRIT-1 valid polymorphic generic method override emits Sub#m__i8 + vtable slot,
	//    HIGH-5 valid generic subclass with new generic method (`Base<i8> as Sub<i8>`), MED-7 `do { ... return } while (false)` SCC
	t.Run("positive_r24_virtual_generic_override_downcast_and_do_while_scc", func(t *testing.T) {
		src := strings.Join([]string{
			// CRIT-1 valid virtual generic method override
			`class VBase { m<T>(x: T): i32 { return 1; } }`,
			`class VSub extends VBase { override m<T>(x: T): i32 { return 2; } }`,
			`export function callVirtual(): i32 { const b: VBase = new VSub(); return b.m<i8>(1 as i8); }`,
			// HIGH-5 valid nominal downcast onto generic subclass with new generic method
			`class GBase<T> { constructor(public v: T) {} }`,
			`class GSub<T> extends GBase<T> { g<U>(u: U): U { return u; } }`,
			`export function okDowncast(b: GBase<i8>): GSub<i8> { return b as GSub<i8>; }`,
			// MED-7 do-while terminating mutual recursion SCC
			`export function doA(n: i32) { if (n <= 0) return 1 as i8; return doB(n - 1); }`,
			`export function doB(n: i32) { do { const _ = doA(n - 1); return 2 as i8; } while (false); }`,
			`export function useDo(): i8 { return doA(3); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos24.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status ok, got %s: %+v", resp.Status, resp.Diagnostics)
		}
		foundSub := false
		for _, fn := range resp.Program.Functions {
			if fn.ID == "method:/src/pos24.ts:VSub#m__i8" {
				foundSub = true
				break
			}
		}
		if !foundSub {
			t.Fatalf("expected Program.Functions to include overridden generic method method:/src/pos24.ts:VSub#m__i8")
		}
		if fnA := findHirFn(t, resp.Program, "doA"); fnA.ReturnType != "i8" {
			t.Fatalf("expected doA ReturnType=i8, got %q", fnA.ReturnType)
		}
		if fnB := findHirFn(t, resp.Program, "doB"); fnB.ReturnType != "i8" {
			t.Fatalf("expected doB ReturnType=i8, got %q", fnB.ReturnType)
		}
	})

	// 2. Negative HIR regressions: CRIT-1, HIGH-2 (ReadSpan/StorageReadBuffer escalation),
	//    HIGH-3 (all 7 nested union `as` mutable-alias reproducers), HIGH-4 (RBox / RSub->RBase),
	//    HIGH-5 (non-injective Const<T> and T | i8 downcasts)
	t.Run("negative_r24_soundness_reproducers", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			// CRIT-1: Illegal scalar conversion inside overridden generic method on subclass
			{
				name: "virtual_generic_override_illegal_body_checked",
				src: strings.Join([]string{
					`class Base { m<T>(x: T): i32 { return 1; } }`,
					`class Sub extends Base { override m<T>(x: T): i32 { const bad: i8 = 1.5 as f32; return toI32(bad); } }`,
					`export function f(): i32 { const b: Base = new Sub(); return b.m<i8>(1 as i8); }`,
				}, "\n"),
			},
			// HIGH-2a: ReadSpan<i8> -> Span<i8>
			{
				name: "readspan_to_span_assign",
				src: strings.Join([]string{
					`export function bad(arr: i8[]): i8 {`,
					`  const rs1: ReadSpan<i8> = readSpan(arr, 0, 1);`,
					`  const ms: Span<i8> = rs1;`,
					`  ms[0] = 99 as i8;`,
					`  return rs1[0];`,
					`}`,
				}, "\n"),
			},
			// HIGH-2b: StorageReadBuffer<i8> -> StorageBuffer<i8>
			{
				name: "storagereadbuffer_to_storagebuffer_assign",
				src: strings.Join([]string{
					`export function bad(sb: StorageBuffer<i8>): i8 {`,
					`  const r: StorageReadBuffer<i8> = sb;`,
					`  const w: StorageBuffer<i8> = r;`,
					`  return w[0];`,
					`}`,
				}, "\n"),
			},
			// HIGH-2c: ReadSpan<i8> as Span<i8> cast
			{
				name: "readspan_as_span_cast",
				src:  `export function bad(rs: ReadSpan<i8>): Span<i8> { return rs as Span<i8>; }`,
			},
			// HIGH-3a..3g: All 7 nested union `as` mutable-alias reproducers
			{
				name: "union_as_nested_array_2d",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: Sub[][] | Base[][]): Base[][] { return u as Base[][]; }`,
				}, "\n"),
			},
			{
				name: "union_as_obj_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: { a: Sub[] } | { a: Base[] }): { a: Base[] } { return u as { a: Base[] }; }`,
				}, "\n"),
			},
			{
				name: "union_as_tuple_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: [Sub[]] | [Base[]]): [Base[]] { return u as [Base[]]; }`,
				}, "\n"),
			},
			{
				name: "union_as_readonly_field_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: { readonly a: Sub[] } | { readonly a: Base[] }): { readonly a: Base[] } { return u as { readonly a: Base[] }; }`,
				}, "\n"),
			},
			{
				name: "union_as_readspan_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: ReadSpan<Sub[]> | ReadSpan<Base[]>): ReadSpan<Base[]> { return u as ReadSpan<Base[]>; }`,
				}, "\n"),
			},
			{
				name: "union_as_set_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: Set<Sub[]> | Set<Base[]>): Set<Base[]> { return u as Set<Base[]>; }`,
				}, "\n"),
			},
			{
				name: "union_as_generic_iface_holding_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`interface Mut<T> { x: T; }`,
					`export function f(u: Mut<Sub[]> | Mut<Base[]>): Mut<Base[]> { return u as Mut<Base[]>; }`,
				}, "\n"),
			},
			// HIGH-4a: Generic method override with readonly mutable-container field (`RBox<U>` vs `RBox<U | i8>`)
			{
				name: "generic_method_readonly_array_field_invariance",
				src: strings.Join([]string{
					`class RBox<T> { readonly arr: T[]; constructor(a: T[]) { this.arr = a; } }`,
					`class A { m<U>(b: RBox<U>): void {} }`,
					`class B extends A { override m<U>(b: RBox<U | i8>): void {} }`,
					`export function f(): void { const a: A = new B(); }`,
				}, "\n"),
			},
			// HIGH-4b: Generic method override with derived symbolic class (`RSub<U>` vs `RBase<U | i8>`)
			{
				name: "generic_method_derived_symbolic_base_invariance",
				src: strings.Join([]string{
					`class RBase<T> { readonly arr: T[]; constructor(a: T[]) { this.arr = a; } }`,
					`class RSub<T> extends RBase<T> {}`,
					`class A { m<U>(b: RSub<U>): void {} }`,
					`class B extends A { override m<U>(b: RBase<U | i8>): void { b.arr.push(1 as i8); } }`,
					`export function f(): void { const a: A = new B(); }`,
				}, "\n"),
			},
			// HIGH-5a: Non-injective type-erasing alias `Const<T> = i8` in `extends`
			{
				name: "non_injective_const_alias_downcast",
				src: strings.Join([]string{
					`type Const<X> = i8;`,
					`class Base<T> { constructor(public x: T) {} }`,
					`class Sub<T> extends Base<Const<T>> { s: T; constructor(v: T) { super(1 as i8); this.s = v; } }`,
					`export function bad(b: Base<i8>): Sub<string> { return b as Sub<string>; }`,
				}, "\n"),
			},
			// HIGH-5b: Non-injective union `T | i8` in `extends`
			{
				name: "non_injective_union_extends_downcast",
				src: strings.Join([]string{
					`class Base<T> { constructor(public x: T) {} }`,
					`class Sub<T> extends Base<T | i8> { s: T; constructor(v: T) { super(v); this.s = v; } }`,
					`export function bad(b: Base<i8 | string>): Sub<string> { return b as Sub<string>; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad24.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error diagnostic, got status=ok")
				}
			})
		}
	})

	// 3. HIGH-6: LSP broken-parse hot-reload check catches struct_lit, compound generic args, and unannotated return changes
	t.Run("lsp_broken_parse_struct_lit_compound_generic_and_unannotated_return_warnings", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class Box<T> { constructor(public v: T) {} }`,
			`export function bar(p: { x: i8 }): i32 { return toI32(p.x); }`,
			`export function baz(a: Box<i8[]>): i32 { return toI32(a.v[0]); }`,
			`export function qux() { return 1 as i8; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr24.ts",
			Files: map[string]string{"/src/hr24.ts": v1},
		})
		// Unchanged + syntax error elsewhere -> ZERO false warnings
		sameBroken := v1 + "\nconst broken = ;"
		sameResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr24.ts",
			Files:          map[string]string{"/src/hr24.ts": sameBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range sameResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged broken file: %+v", d)
			}
		}
		// Changed struct_lit field, changed compound generic arg, and changed unannotated return + syntax error
		changedBroken := strings.Join([]string{
			`class Box<T> { constructor(public v: T) {} }`,
			`export function bar(p: { x: f32 }): i32 { const z = ; return 0; }`,
			`export function baz(a: Box<f32[]>): i32 { const z = ; return 0; }`,
			`export function qux() { const z = return 1.5 as f32; }`,
		}, "\n")
		changedResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr24.ts",
			Files:          map[string]string{"/src/hr24.ts": changedBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		warned := map[string]bool{}
		for _, d := range changedResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				for _, fn := range []string{"bar", "baz", "qux"} {
					if strings.Contains(d.Message, "'"+fn+"'") {
						warned[fn] = true
					}
				}
			}
		}
		for _, fn := range []string{"bar", "baz", "qux"} {
			if !warned[fn] {
				t.Fatalf("expected r09-hot-reload-signature-change warning for %s, got diags=%+v sigs=%+v", fn, changedResp.Diagnostics, changedResp.Signatures)
			}
		}
	})

	// 4. MED-8: lspSubstituteTypeText does NOT corrupt parameter names or object property keys matching type params
	t.Run("lsp_substitute_preserves_param_and_property_labels", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> { pick(T: i8): T { return 1.0 as T; } }`,
			`class ObjBox<x> { getObj(): { x: i8 } { return { x: 1 as i8 }; } }`,
			`declare const b: Box<f32>;`,
			`declare const ob: ObjBox<f32>;`,
			`export function use(): void { b.pick(1 as i8); ob.getObj(); }`,
		}, "\n")
		hPick := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/sub24.ts",
			Files: map[string]string{"/src/sub24.ts": src}, Line: 4, Character: 32,
		})
		if hPick.Hover == nil || !strings.Contains(hPick.Hover.Contents, "(T: i8) => f32") {
			t.Fatalf("hover on b.pick corrupted param name: %+v", hPick.Hover)
		}
		hObj := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/sub24.ts",
			Files: map[string]string{"/src/sub24.ts": src}, Line: 4, Character: 50,
		})
		if hObj.Hover == nil || !strings.Contains(hObj.Hover.Contents, "{ x: i8 }") {
			t.Fatalf("hover on ob.getObj corrupted property key: %+v", hObj.Hover)
		}
	})
}

func TestTsfgReview25AdversarialRegressions(t *testing.T) {
	// 1. CRIT-1 + LOW-6 + HIGH-3(covariant) + LOW-7: Positive checks
	t.Run("virtual_generic_slots_no_collision_inheritance_abstract_covariant_symbolic_and_do_labeled_continue", func(t *testing.T) {
		src := strings.Join([]string{
			// CRIT-1a: Base has `a()` + generic `m<T>()`; Sub adds `b()` + overrides `m<T>()`;
			// Leaf extends Mid extends Base without overriding `m<T>()`; NonOverridingSub adds `extra()` without overriding `m<T>()`
			`class Base {`,
			`  a(): i32 { return 1; }`,
			`  m<T>(x: T): i32 { return 10; }`,
			`}`,
			`class Mid extends Base {`,
			`  override m<T>(x: T): i32 { return 20; }`,
			`}`,
			`class Leaf extends Mid {`,
			`  leafMethod(): i32 { return 30; }`,
			`}`,
			`class Sub extends Base {`,
			`  b(): i32 { return 2; }`,
			`  override m<T>(x: T): i32 { return 40; }`,
			`}`,
			`class PlainSub extends Base {`,
			`  extra(): i32 { return 3; }`,
			`}`,
			`export function runVirtual(): i32 {`,
			`  const b1: Base = new Sub();`,
			`  const b2: Base = new Leaf();`,
			`  const b3: Base = new PlainSub();`,
			`  return b1.m<i8>(1 as i8) + b2.m<i8>(2 as i8) + b3.m<i8>(3 as i8);`,
			`}`,
			// LOW-6: Abstract generic method must NOT emit an empty concrete tsfgHirFunction
			`abstract class AbsBase {`,
			`  abstract id<T>(x: T): T;`,
			`}`,
			`class ConcSub extends AbsBase {`,
			`  override id<T>(x: T): T { return x; }`,
			`}`,
			`export function callAbs(a: AbsBase): i8 {`,
			`  return a.id<i8>(7 as i8);`,
			`}`,
			// HIGH-3 positive: Covariant symbolic generic class with bare `readonly x: T` and unrelated mutable field `dummy: i32`
			`class CovA { a: i32 = 1; }`,
			`class CovB extends CovA { b: i32 = 2; }`,
			`class CovBox<T, U> {`,
			`  readonly x: T;`,
			`  readonly u: U;`,
			`  dummy: i32 = 0;`,
			`  constructor(x: T, u: U) { this.x = x; this.u = u; }`,
			`}`,
			`class CovBase {`,
			`  make<U>(u: U): CovBox<CovA, U> { return new CovBox<CovA, U>(new CovA(), u); }`,
			`}`,
			`class CovSub extends CovBase {`,
			`  override make<U>(u: U): CovBox<CovB, U> { return new CovBox<CovB, U>(new CovB(), u); }`,
			`}`,
			`export function testCovariantSymbolic(): i32 {`,
			`  const c: CovBase = new CovSub();`,
			`  return c.make<i8>(1 as i8).x.a;`,
			`}`,
			// LOW-7: Labeled `continue outer;` inside `do { ... } while (false)` can fall off end -> `i8|undefined`
			`export function doLabeledContinue(flag: bool) {`,
			`  outer: do {`,
			`    if (flag) continue outer;`,
			`    return 1 as i8;`,
			`  } while (false);`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos25.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
		byName := map[string]*tsfgHirTypeDecl{}
		for i := range resp.Program.Types {
			td := &resp.Program.Types[i]
			byName[td.Name] = td
		}
		findSlot := func(cls, mname, kind string) (tsfgHirMethodSlot, bool) {
			td := byName[cls]
			if td == nil {
				t.Fatalf("missing type %s", cls)
			}
			for _, m := range td.Methods {
				if m.Name == mname && m.Kind == kind {
					return m, true
				}
			}
			return tsfgHirMethodSlot{}, false
		}
		// Verify zero vtable slot collisions within each class and exact slot parity across Base/Mid/Leaf/Sub/PlainSub!
		baseSpec, ok := findSlot("Base", "m__i8", "generic_method_spec")
		if !ok {
			t.Fatalf("missing Base#m__i8 generic_method_spec")
		}
		for _, cls := range []string{"Base", "Mid", "Leaf", "Sub", "PlainSub"} {
			td := byName[cls]
			seenSlot := map[int]string{}
			for _, m := range td.Methods {
				if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
					continue
				}
				if prev, dup := seenSlot[m.VtableSlot]; dup {
					t.Fatalf("vtable slot collision in %s at slot %d: %s vs %s", cls, m.VtableSlot, prev, m.Name)
				}
				seenSlot[m.VtableSlot] = m.Name
			}
			sp, okS := findSlot(cls, "m__i8", "generic_method_spec")
			if !okS {
				t.Fatalf("class %s did not inherit/emit generic_method_spec m__i8", cls)
			}
			if sp.VtableSlot != baseSpec.VtableSlot {
				t.Fatalf("class %s m__i8 slot %d != Base slot %d", cls, sp.VtableSlot, baseSpec.VtableSlot)
			}
			if cls == "Leaf" && !strings.Contains(sp.FunctionID, "Mid#m__i8") {
				t.Fatalf("expected Leaf m__i8 to inherit Mid#m__i8, got %s", sp.FunctionID)
			}
			if cls == "PlainSub" && !strings.Contains(sp.FunctionID, "Base#m__i8") {
				t.Fatalf("expected PlainSub m__i8 to inherit Base#m__i8, got %s", sp.FunctionID)
			}
		}
		// LOW-6: AbsBase#id__i8 must NOT appear in Functions with empty body; ConcSub#id__i8 MUST exist
		absSpec, okA := findSlot("AbsBase", "id__i8", "generic_method_spec")
		concSpec, okC := findSlot("ConcSub", "id__i8", "generic_method_spec")
		if !okA || !okC || absSpec.VtableSlot != concSpec.VtableSlot {
			t.Fatalf("expected matching abstract/concrete generic_method_spec slots, got abs=%+v conc=%+v", absSpec, concSpec)
		}
		foundConcFn := false
		for _, fn := range resp.Program.Functions {
			if fn.Name == "AbsBase#id__i8" {
				t.Fatalf("abstract generic method emitted bogus empty concrete function %+v", fn)
			}
			if fn.Name == "ConcSub#id__i8" {
				foundConcFn = true
			}
			if fn.Name == "doLabeledContinue" && fn.ReturnType != "i8|undefined" {
				t.Fatalf("expected doLabeledContinue to infer 'i8|undefined', got %q", fn.ReturnType)
			}
		}
		if !foundConcFn {
			t.Fatalf("expected ConcSub#id__i8 concrete function to be emitted")
		}
	})

	// 2. CRIT-1c + HIGH-2 + HIGH-3: Adversarial soundness rejections
	t.Run("soundness_rejections", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			// CRIT-1c: Unannotated generic override with mismatched return type (EVEN WHEN UNCALLED!)
			{
				name: "unannotated_generic_override_return_mismatch_uncalled",
				src: strings.Join([]string{
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return 1.5 as f32; } }`,
					`export function f(): void { const s = new Sub(); if (s !== undefined) return; }`,
				}, "\n"),
			},
			// CRIT-1c (called): Unannotated generic override called virtually through Base
			{
				name: "unannotated_generic_override_return_mismatch_called",
				src: strings.Join([]string{
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return 1.5 as f32; } }`,
					`export function f(): i8 { const b: Base = new Sub(); return b.m<i8>(1 as i8); }`,
				}, "\n"),
			},
			// HIGH-2a: Function return mutable array union alias
			{
				name: "union_as_fn_return_mutable_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: (() => Sub[]) | (() => Base[])): () => Base[] { return u as (() => Base[]); }`,
				}, "\n"),
			},
			// HIGH-2b: Function contravariant param mutable array union alias
			{
				name: "union_as_fn_contravariant_param_mutable_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: ((x: Base[]) => void) | ((x: Sub[]) => void)): (x: Sub[]) => void { return u as ((x: Sub[]) => void); }`,
				}, "\n"),
			},
			// HIGH-2c: Interface method returning mutable array union alias
			{
				name: "union_as_iface_method_mutable_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`interface Prod<T> { get(): T[]; }`,
					`export function f(u: Prod<Sub> | Prod<Base>): Prod<Base> { return u as Prod<Base>; }`,
				}, "\n"),
			},
			// HIGH-2d: Union inside readonly field holding mutable array
			{
				name: "union_as_readonly_field_union_mutable_array",
				src: strings.Join([]string{
					`class Base { a: string = "b"; }`,
					`class Sub extends Base { b: i32 = 1; }`,
					`export function f(u: { readonly a: Sub[] | string } | { readonly a: Base[] | string }): { readonly a: Base[] | string } {`,
					`  return u as { readonly a: Base[] | string };`,
					`}`,
				}, "\n"),
			},
			// HIGH-3a: Symbolic invariance through FunctionType (`readonly mk: () => T[]`)
			{
				name: "symbolic_invariance_fn_type_mutable_return",
				src: strings.Join([]string{
					`class A { a: i32 = 1; }`,
					`class B extends A { b: i32 = 2; }`,
					`class Mk<T, U> { readonly mk: () => T[]; readonly u: U; constructor(f: () => T[], u: U) { this.mk = f; this.u = u; } }`,
					`class BaseC { get<U>(u: U): Mk<A, U> { return new Mk<A, U>(() => [new A()], u); } }`,
					`class SubC extends BaseC { override get<U>(u: U): Mk<B, U> { return new Mk<B, U>(() => [new B()], u); } }`,
					`export function f(): void { const c: BaseC = new SubC(); if (c !== undefined) return; }`,
				}, "\n"),
			},
			// HIGH-3b: Symbolic invariance through TypeAlias body (`type MutBox<X> = { items: X[] }`)
			{
				name: "symbolic_invariance_type_alias_body",
				src: strings.Join([]string{
					`class A { a: i32 = 1; }`,
					`class B extends A { b: i32 = 2; }`,
					`interface Tag<T> { readonly v: T; }`,
					`type MutBox<X> = { items: X[] };`,
					`class Wrap<T, U> { readonly box: MutBox<Tag<T>>; readonly u: U; constructor(b: MutBox<Tag<T>>, u: U) { this.box = b; this.u = u; } }`,
					`class BaseC { get<U>(u: U): Wrap<A, U> { return new Wrap<A, U>({ items: [] as Tag<A>[] }, u); } }`,
					`class SubC extends BaseC { override get<U>(u: U): Wrap<B, U> { return new Wrap<B, U>({ items: [] as Tag<B>[] }, u); } }`,
					`export function f(): void { const c: BaseC = new SubC(); if (c !== undefined) return; }`,
				}, "\n"),
			},
			// HIGH-3c: Symbolic invariance through heritage arg wrapping mutable container (`RSub<T, U> extends CovWrap<T[]>`)
			{
				name: "symbolic_invariance_heritage_covariant_base_mutable_arg",
				src: strings.Join([]string{
					`class A { a: i32 = 1; }`,
					`class B extends A { b: i32 = 2; }`,
					`class CovWrap<X> { readonly x: X; constructor(x: X) { this.x = x; } }`,
					`class RSub<T, U> extends CovWrap<T[]> { readonly u: U; constructor(x: T[], u: U) { super(x); this.u = u; } }`,
					`class BaseC { get<U>(u: U): RSub<A, U> { return new RSub<A, U>([new A()], u); } }`,
					`class SubC extends BaseC { override get<U>(u: U): RSub<B, U> { return new RSub<B, U>([new B()], u); } }`,
					`export function f(): void { const c: BaseC = new SubC(); if (c !== undefined) return; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad25.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error diagnostic, got status=ok")
				}
			})
		}
	})

	// 3. MED-4: LSP broken-parse hot-reload checks (`My__Box<i8>`, nested `{ items: { y: i8 }[] }`, clean unannotated `void`)
	t.Run("lsp_broken_parse_dunder_class_nested_struct_lit_and_unannotated_void", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class My__Box<T> { constructor(public v: T) {} }`,
			`export function keepDunder(b: My__Box<i8>): i8 { return b.v; }`,
			`export function nestedLit(p: { items: { y: i8 }[] }): i32 { return toI32(p.items[0].y); }`,
			`export function toVoid(flag: bool) { if (flag) return 1.5 as f32; return 2.5 as f32; }`,
			`export function other(): i32 { return 1; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr25.ts",
			Files: map[string]string{"/src/hr25.ts": v1},
		})
		// Unchanged + syntax error in sibling -> ZERO false warnings (especially NOT on My__Box<i8>!)
		sameBroken := strings.Replace(v1, "return 1;", "return 1 + ;", 1)
		sameResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr25.ts",
			Files:          map[string]string{"/src/hr25.ts": sameBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range sameResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged broken file: %+v", d)
			}
		}
		// Mutate nested struct_lit (`y: f32`), change `toVoid` cleanly to void, keep `keepDunder` unchanged, break `other`
		changedBroken := strings.Join([]string{
			`class My__Box<T> { constructor(public v: T) {} }`,
			`export function keepDunder(b: My__Box<i8>): i8 { return b.v; }`,
			`export function nestedLit(p: { items: { y: f32 }[] }): i32 { return 0; }`,
			`export function toVoid(flag: bool) { if (flag) return; return; }`,
			`export function other(): i32 { return 1 + ; }`,
		}, "\n")
		changedResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr25.ts",
			Files:          map[string]string{"/src/hr25.ts": changedBroken},
			PrevSignatures: cleanResp.Signatures,
		})
		warned := map[string]bool{}
		for _, d := range changedResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				for _, fn := range []string{"keepDunder", "nestedLit", "toVoid"} {
					if strings.Contains(d.Message, "'"+fn+"'") {
						warned[fn] = true
					}
				}
			}
		}
		if warned["keepDunder"] {
			t.Fatalf("unexpected false hot-reload warning on unchanged keepDunder(My__Box<i8>): %+v", changedResp.Diagnostics)
		}
		for _, fn := range []string{"nestedLit", "toVoid"} {
			if !warned[fn] {
				t.Fatalf("expected r09-hot-reload-signature-change warning for %s, got diags=%+v sigs=%+v", fn, changedResp.Diagnostics, changedResp.Signatures)
			}
		}
	})

	// 4. MED-5: lspSubstituteTypeText handles conditional true-branch `T` and string literal types `"T"`
	t.Run("lsp_substitute_conditional_and_string_literal_types", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> {`,
			`  cond(): T extends i8 ? T : f32 { return 1 as any; }`,
			`  pick(): "T" { return "T"; }`,
			`}`,
			`declare const b: Box<i8>;`,
			`export function use(): void { b.cond(); b.pick(); }`,
		}, "\n")
		hCond := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/sub25.ts",
			Files: map[string]string{"/src/sub25.ts": src}, Line: 5, Character: 32,
		})
		if hCond.Hover == nil || !strings.Contains(hCond.Hover.Contents, "i8 extends i8 ? i8 : f32") {
			t.Fatalf("expected conditional true-branch T to be substituted, got %+v", hCond.Hover)
		}
		hPick := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/sub25.ts",
			Files: map[string]string{"/src/sub25.ts": src}, Line: 5, Character: 42,
		})
		if hPick.Hover == nil || !strings.Contains(hPick.Hover.Contents, `"T"`) {
			t.Fatalf("expected string literal type \"T\" to be preserved verbatim, got %+v", hPick.Hover)
		}
	})
}

func TestTsfgReview26AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1 (Probe A): sibling generic subclasses specialized inside pre-scan share Base's exact vtable slot with zero collisions
	t.Run("prescan_sibling_generic_subclasses_share_root_vtable_slot", func(t *testing.T) {
		src := strings.Join([]string{
			`class Base {`,
			`  b0(): i8 { return 1 as i8; }`,
			`  m<T>(x: T): i8 { return 2 as i8; }`,
			`}`,
			`class GenSub<U> extends Base {`,
			`  g0(u: U): U { return u; }`,
			`  override m<T>(x: T): i8 { return 3 as i8; }`,
			`}`,
			`class GenOther<V> extends Base {`,
			`  o0(v: V): V { return v; }`,
			`  o1(): i8 { return 4 as i8; }`,
			`  override m<T>(x: T): i8 { return 5 as i8; }`,
			`}`,
			`export function main(): i8 {`,
			`  const g = new GenSub<f32>();`,
			`  const r1 = g.m<i8>(1 as i8);`,
			`  const o = new GenOther<f32>();`,
			`  const r2 = o.m<i8>(2 as i8);`,
			`  return (r1 + r2) as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/probeA26.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
		byName := map[string]*tsfgHirTypeDecl{}
		for i := range resp.Program.Types {
			td := &resp.Program.Types[i]
			byName[td.Name] = td
		}
		var baseSlot int = -1
		for _, cls := range []string{"Base", "GenSub__f32", "GenOther__f32"} {
			td := byName[cls]
			if td == nil {
				t.Fatalf("missing type %s", cls)
			}
			seenSlot := map[int]string{}
			foundM := false
			for _, m := range td.Methods {
				if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
					continue
				}
				if prev, dup := seenSlot[m.VtableSlot]; dup {
					t.Fatalf("vtable slot collision in %s at slot %d: %s vs %s", cls, m.VtableSlot, prev, m.Name)
				}
				seenSlot[m.VtableSlot] = m.Name
				if m.Kind == "generic_method_spec" && m.Name == "m__i8" {
					foundM = true
					if baseSlot < 0 {
						baseSlot = m.VtableSlot
					} else if m.VtableSlot != baseSlot {
						t.Fatalf("class %s m__i8 slot %d != Base slot %d", cls, m.VtableSlot, baseSlot)
					}
				}
			}
			if !foundM {
				t.Fatalf("class %s missing generic_method_spec m__i8: %+v", cls, td.Methods)
			}
		}
	})

	// 2. HIGH-1 (VG5 + uncalled helper override) + MED-2 (defaulted alias + unannotated class property)
	t.Run("soundness_rejections", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "vg5_prescan_unannotated_generic_override_calling_helper",
				src: strings.Join([]string{
					`function helper<U>(u: U) { return 1.5 as f32; }`,
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class OtherSub extends Base { override m<T>(x: T): i8 { return 2 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return helper<i8>(1 as i8); } }`,
					`export function main(): i8 {`,
					`  const s = new Sub();`,
					`  const r1 = s.m<i8>(1 as i8);`,
					`  const b: Base = new OtherSub();`,
					`  const r2 = b.m<i8>(1 as i8);`,
					`  return (toI8(r1) + r2) as i8;`,
					`}`,
				}, "\n"),
			},
			{
				name: "uncalled_unannotated_generic_override_calling_helper_concrete",
				src: strings.Join([]string{
					`function helper<U>(u: U) { return 1.5 as f32; }`,
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return helper<i8>(1 as i8); } }`,
					`export function main(): void {}`,
				}, "\n"),
			},
			{
				name: "uncalled_unannotated_generic_override_calling_helper_synthetic_T",
				src: strings.Join([]string{
					`function helper<U>(u: U) { return 1.5 as f32; }`,
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return helper<T>(x); } }`,
					`export function main(): void {}`,
				}, "\n"),
			},
			{
				name: "symbolic_variance_defaulted_type_alias_param",
				src: strings.Join([]string{
					`class Base { b: i8 = 1 as i8; }`,
					`class Sub extends Base { s: i8 = 2 as i8; }`,
					`type Alias<X, Y = X[]> = { readonly a: Y };`,
					`class BoxAlias<T, W> { readonly v: Alias<T>; readonly w: W; constructor(v: Alias<T>, w: W) { this.v = v; this.w = w; } }`,
					`class A1 { m<W>(w: W): BoxAlias<Base, W> { return new BoxAlias<Base, W>({ a: [new Base()] }, w); } }`,
					`class B1 extends A1 { override m<W>(w: W): BoxAlias<Sub, W> { return new BoxAlias<Sub, W>({ a: [new Sub()] }, w); } }`,
					`export function f(): void { const a: A1 = new B1(); if (a !== undefined) return; }`,
				}, "\n"),
			},
			{
				name: "symbolic_variance_unannotated_readonly_class_property",
				src: strings.Join([]string{
					`class Base { b: i8 = 1 as i8; }`,
					`class Sub extends Base { s: i8 = 2 as i8; }`,
					`class BoxUnann<T, W> {`,
					`  readonly arr;`,
					`  readonly w: W;`,
					`  constructor(x: T, w: W) { this.arr = [x]; this.w = w; }`,
					`}`,
					`class A2 { m<W>(w: W): BoxUnann<Base, W> { return new BoxUnann<Base, W>(new Base(), w); } }`,
					`class B2 extends A2 { override m<W>(w: W): BoxUnann<Sub, W> { return new BoxUnann<Sub, W>(new Sub(), w); } }`,
					`export function f(): void { const a: A2 = new B2(); if (a !== undefined) return; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad26.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error diagnostic, got status=ok")
				}
			})
		}
	})

	// 3. MED-3: LSP broken-parse hot-reload zero false positives (fall-off/bare-return/method-sig) + catches real nominal/adjacent-TS1109 breaks
	t.Run("lsp_broken_parse_falloff_method_sig_nominal_and_leading_ts1109", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class UserA { a: i8 = 1 as i8; }`,
			`class UserB { b: f32 = 1.5 as f32; }`,
			`class My__Box<T> { constructor(public v: T) {} }`,
			`class Box2<A, B> { constructor(public a: A, public b: B) {} }`,
			`export function maybeFall(flag: bool) { if (flag) return 1 as i8; }`,
			`export function maybeBareRet(flag: bool) { if (flag) return 1 as i8; return; }`,
			`export function mObj(p: { foo(): i8 }): void {}`,
			`export function keepNomBox(b: My__Box<UserA>): i8 { return b.v.a; }`,
			`export function chgNomBox(b: My__Box<UserA>): void {}`,
			`export function chgBox2(b: Box2<UserA, i8>): void {}`,
			`export function chgLitNom(p: { x: UserA }): void {}`,
			`export function toVoidAdj(flag: bool) { if (flag) return 1.5 as f32; return 2.5 as f32; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr26.ts",
			Files: map[string]string{"/src/hr26.ts": v1},
		})
		// Part A: untouched functions + sibling syntax error -> ZERO false warnings!
		sameResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr26.ts",
			Files:          map[string]string{"/src/hr26.ts": v1 + "\nconst broken = ;"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range sameResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged broken file: %+v", d)
			}
		}
		// Part B: nominal changes (`UserA` -> `UserB`, `Box2<UserA,i8>` -> `Box2<UserB,i16>`, `{ x: UserA }` -> `{ x: UserB }`)
		// + adjacent leading `export const broken =\nexport function toVoidAdj` -> MUST emit warnings on changed fns and ZERO on untouched!
		changed := strings.Join([]string{
			`class UserA { a: i8 = 1 as i8; }`,
			`class UserB { b: f32 = 1.5 as f32; }`,
			`class My__Box<T> { constructor(public v: T) {} }`,
			`class Box2<A, B> { constructor(public a: A, public b: B) {} }`,
			`export function maybeFall(flag: bool) { if (flag) return 1 as i8; }`,
			`export function maybeBareRet(flag: bool) { if (flag) return 1 as i8; return; }`,
			`export function mObj(p: { foo(): i8 }): void {}`,
			`export function keepNomBox(b: My__Box<UserA>): i8 { return b.v.a; }`,
			`export function chgNomBox(b: My__Box<UserB>): void {}`,
			`export function chgBox2(b: Box2<UserB, i16>): void {}`,
			`export function chgLitNom(p: { x: UserB }): void {}`,
			`export const broken =`,
			`export function toVoidAdj(flag: bool) { return; }`,
		}, "\n")
		changedResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/hr26.ts",
			Files:          map[string]string{"/src/hr26.ts": changed},
			PrevSignatures: cleanResp.Signatures,
		})
		warned := map[string]bool{}
		for _, d := range changedResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				for _, fn := range []string{"maybeFall", "maybeBareRet", "mObj", "keepNomBox", "chgNomBox", "chgBox2", "chgLitNom", "toVoidAdj"} {
					if strings.Contains(d.Message, "'"+fn+"'") {
						warned[fn] = true
					}
				}
			}
		}
		for _, untouched := range []string{"maybeFall", "maybeBareRet", "mObj", "keepNomBox"} {
			if warned[untouched] {
				t.Fatalf("unexpected false hot-reload warning on untouched %s: %+v", untouched, changedResp.Diagnostics)
			}
		}
		for _, mutated := range []string{"chgNomBox", "chgBox2", "chgLitNom", "toVoidAdj"} {
			if !warned[mutated] {
				t.Fatalf("expected r09-hot-reload-signature-change warning for %s, got diags=%+v sigs=%+v", mutated, changedResp.Diagnostics, changedResp.Signatures)
			}
		}
	})
}
