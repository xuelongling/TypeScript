// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 63-67).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview63AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	// 1. High-1: Function-union properties/getters & call_sig unions across union compat,
	//    mutable invariance, $bridge synthesis, and call-target resolution.
	t.Run("fn_union_union_compat_invariance_and_bridge", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "scalar_mismatch_in_union_target",
				src: `interface I1 { m(x: i8): i32; }
interface I2 { k: i32; }
export function f(cond: bool): I1 | I2 {
  const bad = { m: cond ? (x: i8): i32 => 1 as i32 : (x: f32): i32 => 2 as i32 };
  return bad;
}`,
			},
			{
				name: "arity_mismatch_in_union_target",
				src: `interface I1 { m(x: i8): i32; }
interface I2 { k: i32; }
export function f(cond: bool): I1 | I2 {
  const bad = { m: cond ? (x: i8): i32 => 1 as i32 : (): i32 => 2 as i32 };
  return bad;
}`,
			},
			{
				name: "getter_fn_union_mismatch_in_union_target",
				src: `interface M { m(): i8; }
interface I2 { k: i32; }
class BadGetter {
  cond: bool = true;
  get m(): (() => i8) | (() => f32) {
    return this.cond ? (): i8 => 1 as i8 : (): f32 => 2.5 as f32;
  }
}
export function f(): M | I2 { return new BadGetter(); }`,
			},
			{
				name: "covariant_mutable_array_alias_fn_union_cast",
				src: `class Base { x: i32 = 1 as i32; }
class Sub extends Base { y: i32 = 2 as i32; }
interface I1 { m(): Base[]; }
export function bad(u: I1 | { m: (() => Sub[]) | { (): Sub[] } }): I1 {
  return u as I1;
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r63_fn_u.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Valid: class implements interface via fn | call_sig property must synthesize `$bridge` method slot!
		bridgeSrc := `interface M { m(x: i8): i32; }
export class Impl implements M {
  m: ((x: i8) => i32) | { (x: i8): i32 } = (x: i8): i32 => 1 as i32;
}
export function useM(v: M): i32 { return v.m(1 as i8); }
export function main(): i32 { return useM(new Impl()); }`
		bridgeResp := compileHirTest(t, inputFile{Path: "/src/r63_bridge.ts", Content: bridgeSrc})
		if bridgeResp.Status != "ok" || bridgeResp.Program == nil {
			t.Fatalf("expected fn|call_sig bridge ok, got %+v", bridgeResp.Diagnostics)
		}
		foundBridge := false
		for _, td := range bridgeResp.Program.Types {
			if td.Name == "Impl" {
				for _, ms := range td.Methods {
					if ms.Name == "m" && ms.Kind == "method" && strings.Contains(ms.FunctionID, "$bridge") {
						foundBridge = true
					}
				}
			}
		}
		if !foundBridge {
			t.Fatalf("expected synthesized $bridge method slot 'm' on Impl")
		}
	})

	// 2. High-2: Ambiguous multi-arm numeric narrowing & unary `+` literals in lowerArrayLiteral.
	t.Run("multi_arm_numeric_narrowing_and_unary_plus", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`export function f1(): [i8] | [i16] { const x: [i8] | [i16] = [1]; return x; }`,
			`export function f2(): i8[] | i16[] { const x: i8[] | i16[] = [1]; return x; }`,
			`export function f3(): [i8, string] | [f32, string] { const x: [i8, string] | [f32, string] = [1, "hi"]; return x; }`,
			`export function f4(): [i8] | f32[] { const x: [i8] | f32[] = [+1.5]; return x; }`,
			`export function f5(): [i8] | i16[] { const x: [i8] | i16[] = [+300]; return x; }`,
			`export function f6(): i8 { const x: i8 = -(+128); return x; }`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/r63_num.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected multi-arm numeric narrowing & unary '+' ok, got %+v", good.Diagnostics)
		}

		// Negative controls: float into int-only union & out-of-range int MUST still fail!
		bad1 := compileHirTest(t, inputFile{Path: "/src/r63_num_bad1.ts", Content: `export function f(): [i8] | [i16] { const x: [i8] | [i16] = [1.5]; return x; }`})
		if bad1.Status != "error" || !hasDiagCode(bad1.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for [1.5] in [i8]|[i16], got %+v", bad1.Diagnostics)
		}
		bad2 := compileHirTest(t, inputFile{Path: "/src/r63_num_bad2.ts", Content: `export function f(): i8[] | i16[] { const x: i8[] | i16[] = [1.5]; return x; }`})
		if bad2.Status != "error" || !hasDiagCode(bad2.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for [1.5] in i8[]|i16[], got %+v", bad2.Diagnostics)
		}
	})

	// 3. High-3: Mixed union optional/required methods, method/field unions, and `p.m!()`.
	t.Run("mixed_union_optional_methods_and_non_null_call", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`interface M1 { m?(): i8; }`,
			`interface M2 { m(): i8; }`,
			`interface M3 { m?: () => i8; }`,
			`export function f1(p: M1 | M2): i8 { if (p.m !== undefined) { return p.m(); } return 0 as i8; }`,
			`export function f2(p: M1 | M3): i8 { if (p.m !== undefined) { return p.m(); } return 0 as i8; }`,
			`export function f3(p: M1): i8 { if (p.m !== undefined) { return p.m!(); } return 0 as i8; }`,
			`export function f4(p: M1 | M3): i8 { return p.m?.() ?? (0 as i8); }`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/r63_opt_m.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected mixed union optional methods & p.m!() ok, got %+v", good.Diagnostics)
		}

		// Negative controls: detached tearoff on mixed union and `const f = p.m!` MUST fail!
		bad1 := compileHirTest(t, inputFile{Path: "/src/r63_opt_bad1.ts", Content: `interface M1 { m?(): i8; }
interface M2 { m(): i8; }
export function bad(p: M1 | M2): void { const f = p.m; if (f !== undefined) { f(); } }`})
		if bad1.Status != "error" || !hasDiagCode(bad1.Diagnostics, "r01-unsupported-method-tearoff") {
			t.Fatalf("expected r01-unsupported-method-tearoff for detached mixed union method, got %+v", bad1.Diagnostics)
		}
		bad2 := compileHirTest(t, inputFile{Path: "/src/r63_opt_bad2.ts", Content: `interface M1 { m?(): i8; }
export function bad(p: M1): void { const f = p.m!; f(); }`})
		if bad2.Status != "error" || !hasDiagCode(bad2.Diagnostics, "r01-unsupported-method-tearoff") {
			t.Fatalf("expected r01-unsupported-method-tearoff for detached p.m!, got %+v", bad2.Diagnostics)
		}
	})

	// 4. High-4: KindMappedType in extractTupleOptUnion & Pick/Omit on unions preserving scalars/methods.
	t.Run("mapped_tuple_opt_union_and_pick_omit_unions", func(t *testing.T) {
		src := strings.Join([]string{
			`type MyPartial<T> = { [K in keyof T]?: T[K] };`,
			`type MyReq<T> = { [K in keyof T]-?: T[K] };`,
			`export function f1(v: Required<MyPartial<[i8 | undefined, f32] | null>>): [i8, f32] | null { return v; }`,
			`export function f2(v: MyReq<MyPartial<[i8 | undefined, f32] | null>>): [i8, f32] | null { return v; }`,
			`interface A { x: i32; y: i32; m(a: i8): i32; }`,
			`interface B { x: i32; z: i32; m(a: i8): i32; }`,
			`export function f3(v: Pick<A | B, "x">): i32 { return v.x; }`,
			`export function f4(v: Pick<A | B, "m">): i32 { return v.m(1 as i8); }`,
			`export function f5(v: Omit<A | B, "m">): i32 { return v.x; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r63_map_pick.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected MyPartial/MyReq tuple union & Pick/Omit union ok, got %+v", resp.Diagnostics)
		}
	})

	// 5. Medium-5: Nested destructuring hover on named types, tuple unions, and explicit `undefined` with defaults.
	t.Run("nested_destructuring_hover_named_union_and_undefined_default", func(t *testing.T) {
		src := strings.Join([]string{
			`interface Outer { a: { b: i16 } }`,
			`type Tup = [i8, string] | [i16, string];`,
			`export function f1(p: Outer): i16 {`,
			`  const { a: { b } } = p;`,
			`  return b;`,
			`}`,
			`export function f2(): i16 {`,
			`  const { a: { b } = { b: 5 as i16 } } = { a: undefined };`,
			`  return b;`,
			`}`,
			`export function f3(p: Tup): i8 | i16 {`,
			`  const [a, s] = p;`,
			`  return a;`,
			`}`,
		}, "\n")
		checkHover := func(line, col int, want string) {
			t.Helper()
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/r63_hover.ts",
				Files: map[string]string{"/src/r63_hover.ts": src},
				Line:  line, Character: col,
			})
			if resp.Status != "ok" || resp.Hover == nil || !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("hover at L%d:C%d expected %q, got status=%s hover=%+v", line, col, want, resp.Status, resp.Hover)
			}
		}
		checkHover(4, 9, "i16")     // return b in f1 (named interface Outer)
		checkHover(8, 9, "i16")     // return b in f2 (explicit { a: undefined } with default)
		checkHover(12, 9, "i16 | i8") // return a in f3 (tuple union [i8, string] | [i16, string])
		checkHover(11, 12, "string")  // s in f3 (tuple union second element)
	})
}

func TestTsfgReview64AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Optional callable property downcast to concrete class method (`u as Sub`).
	t.Run("optional_callable_prop_downcast_to_class_method", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "direct_optional_fn_prop_as_class",
				src: `class Sub { m(): i8 { return 1 as i8; } }
export function bad1(u: { m?: () => i8 }): Sub { return u as Sub; }`,
			},
			{
				name: "union_optional_fn_prop_as_class",
				src: `class Sub { m(): i8 { return 1 as i8; } }
export function bad2(u: { m?: () => i8 } | { m(): i8 }): Sub { return u as Sub; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r64_h1.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. High-2: ReadonlyArray<T> nested mutable-container covariance alias casts.
	t.Run("readonly_array_covariant_mutable_alias_casts", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_array_of_arrays",
				src: `class Base { x: i32 = 1 as i32; }
class Sub extends Base { y: i32 = 2 as i32; }
export function b1(u: readonly Base[][] | readonly Sub[][]): readonly Base[][] {
  return u as readonly Base[][];
}`,
			},
			{
				name: "readonly_array_of_objects_with_mutable_arr",
				src: `class Base { x: i32 = 1 as i32; }
class Sub extends Base { y: i32 = 2 as i32; }
export function b2(u: readonly ({ a: i32; arr: Base[] })[] | readonly ({ a: i32; arr: Sub[] })[]): readonly ({ a: i32; arr: Base[] })[] {
  return u as readonly ({ a: i32; arr: Base[] })[];
}`,
			},
			{
				name: "readonly_array_of_tuples_with_mutable_arr",
				src: `class Base { x: i32 = 1 as i32; }
class Sub extends Base { y: i32 = 2 as i32; }
export function b3(u: readonly ([Base[]])[] | readonly ([Sub[]])[]): readonly ([Base[]])[] {
  return u as readonly ([Base[]])[];
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r64_h2.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 3. High-3: Mixed union method calls when an arm has `{ m?: undefined }`.
	t.Run("mixed_union_method_with_undefined_prop_arm", func(t *testing.T) {
		src := strings.Join([]string{
			`interface Und { m?: undefined; }`,
			`interface Good { m(): i8; }`,
			`interface A { m?(): i8; }`,
			`export function f1(u: Good | Und): i8 { return u.m?.() ?? (0 as i8); }`,
			`export function f2(u: A | Und): i8 { return u.m?.() ?? (0 as i8); }`,
			`export function f3(u: A | Und): i8 { return u.m!(); }`,
			`export function f4(u: Good | Und): i8 { if (u.m !== undefined) { return u.m(); } return 0 as i8; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r64_h3.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected mixed union with { m?: undefined } ok, got %+v", resp.Diagnostics)
		}
	})

	// 4. Medium-1: `p?.m!()` preserves `Optional: true` and `i8 | undefined` when `p` is nullable.
	t.Run("optional_chain_non_null_call_preserves_optional", func(t *testing.T) {
		src := `interface M { m(): i8; }
export function f(p: M | undefined): i8 | undefined { return p?.m!(); }`
		resp := compileHirTest(t, inputFile{Path: "/src/r64_m1.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected p?.m!() ok, got %+v", resp.Diagnostics)
		}
		foundCall := false
		for _, fn := range resp.Program.Functions {
			if fn.Name == "f" && len(fn.Body) > 0 {
				last := fn.Body[len(fn.Body)-1]
				if last.Kind == "return" && last.Expr != nil {
					ex := last.Expr
					if ex.Kind == "method_call" {
						foundCall = true
						if !ex.Optional || ex.Type != "i8|undefined" {
							t.Fatalf("expected optional=true type=i8|undefined for p?.m!(), got optional=%v type=%s", ex.Optional, ex.Type)
						}
					} else if ex.Kind == "seq" && len(ex.Args) == 2 && ex.Args[1].Kind == "ternary" &&
						ex.Args[1].Else != nil && ex.Args[1].Else.Kind == "method_call" {
						foundCall = true
						if ex.Type != "i8|undefined" {
							t.Fatalf("expected type=i8|undefined for short-circuited p?.m!(), got type=%s", ex.Type)
						}
					}
				}
			}
		}
		if !foundCall {
			t.Fatalf("expected method_call expr in f")
		}
	})

	// 5. Medium-2: Optional interface `$bridge` sets Optional: true and emits `opt_call`.
	t.Run("optional_interface_bridge_and_unknown_guard", func(t *testing.T) {
		src := `interface I { m?(x: i8): i32; }
export class Impl implements I { m?: (x: i8) => i32; }
export function use(a: I): i32 | undefined { return a.m?.(1 as i8); }
export function main(): i32 | undefined { return use(new Impl()); }`
		resp := compileHirTest(t, inputFile{Path: "/src/r64_m2.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected optional $bridge ok, got %+v", resp.Diagnostics)
		}
		checkedSlot := false
		for _, td := range resp.Program.Types {
			if td.Name == "Impl" {
				for _, ms := range td.Methods {
					if ms.Name == "m" && strings.Contains(ms.FunctionID, "$bridge") {
						checkedSlot = true
						if !ms.Optional {
							t.Fatalf("expected Optional=true on Impl.m $bridge slot")
						}
					}
				}
			}
		}
		checkedBody := false
		for _, fn := range resp.Program.Functions {
			if strings.Contains(fn.ID, "#m$bridge") && len(fn.Body) == 1 && fn.Body[0].Expr != nil {
				checkedBody = true
				ex := fn.Body[0].Expr
				if ex.Kind != "opt_call" || !ex.Optional {
					t.Fatalf("expected opt_call Optional=true in optional $bridge body, got kind=%s opt=%v", ex.Kind, ex.Optional)
				}
			}
		}
		if !checkedSlot || !checkedBody {
			t.Fatalf("missing optional $bridge slot=%v body=%v", checkedSlot, checkedBody)
		}
	})

	// 6. Medium-3: Pick/Omit preserves discriminated `typeFieldLiterals` and distinct-param union methods.
	t.Run("pick_omit_discriminated_tags_and_mismatched_union_methods", func(t *testing.T) {
		src := strings.Join([]string{
			`interface A { kind: "a"; m(x: i8): i32; x: i8; extra: string; }`,
			`interface B { kind: "b"; m(x: f32): i32; x: f32; extra: bool; }`,
			`export function checkPick(p: Pick<A, "kind" | "x"> | Pick<B, "kind" | "x">): f32 {`,
			`  if (p.kind === "a") { return toF32(p.x); }`,
			`  return p.x;`,
			`}`,
			`export function checkOmit(p: Omit<A, "extra"> | Omit<B, "extra">): f32 {`,
			`  if (p.kind === "a") { return toF32(p.x); }`,
			`  return p.x;`,
			`}`,
			`export function fPass(a: A): Pick<A | B, "m"> { return a; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r64_m3.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Pick/Omit discriminated narrowing & union methods ok, got %+v", resp.Diagnostics)
		}
	})

	// 7. Medium-4 + Low-1: Destructuring hover strips `| undefined` with default, distributes `as const` union props, and handles getter destructuring.
	t.Run("destructuring_hover_default_strip_const_union_and_getter", func(t *testing.T) {
		src := strings.Join([]string{
			`class Holder { get g() { return { c: 7 as i16 }; } }`,
			`export function test(u: i16 | undefined, h: Holder): i16 {`,
			`  const { val = 5 as i16 } = { val: u };`,
			`  const [tup = 5 as i16] = [u];`,
			`  const { d2 } = ((1 > 0 ? { d2: { e: 1 as i8 } } : { d2: { e: 2 as i16 } }) as const);`,
			`  const { g: { c } } = h;`,
			`  return val + tup + c;`,
			`}`,
		}, "\n")
		checkHover := func(line, col int, want string, forbid string) {
			t.Helper()
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/r64_hover.ts",
				Files: map[string]string{"/src/r64_hover.ts": src},
				Line:  line, Character: col,
			})
			if resp.Status != "ok" || resp.Hover == nil {
				t.Fatalf("hover (%d,%d) failed: %+v", line, col, resp)
			}
			if want != "" && !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("hover (%d,%d): expected %q in %q", line, col, want, resp.Hover.Contents)
			}
			if forbid != "" && strings.Contains(resp.Hover.Contents, forbid) {
				t.Fatalf("hover (%d,%d): unexpected %q in %q", line, col, forbid, resp.Hover.Contents)
			}
		}
		checkHover(2, 10, "val: i16", "undefined")
		checkHover(3, 10, "tup: i16", "undefined")
		checkHover(4, 10, "d2: { readonly e: i8 } | { readonly e: i16 }", "} }")
		checkHover(5, 16, "c: i16", "f64")
	})
}

func TestTsfgReview65AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Optional method signatures (`m?(): R`) rejected in downcasts & union narrowing.
	t.Run("optional_method_downcast_and_union_narrowing_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "opt_iface_to_class",
				src: `interface OptM { m?(): i8; }
class ReqM { m(): i8 { return 1 as i8; } }
export function b1(u: OptM): ReqM { return u as ReqM; }`,
			},
			{
				name: "opt_iface_union_to_class",
				src: `interface OptM { m?(): i8; }
class ReqM { m(): i8 { return 1 as i8; } }
export function b2(u: OptM | ReqM): ReqM { return u as ReqM; }`,
			},
			{
				name: "opt_struct_to_class",
				src: `class ReqM { m(): i8 { return 1 as i8; } }
export function b3(u: { m?(): i8 }): ReqM { return u as ReqM; }`,
			},
			{
				name: "opt_struct_union_to_req_struct",
				src: `export function b4(u: { m?(): i8 } | { m(): i8 }): { m(): i8 } { return u as { m(): i8 }; }`,
			},
			{
				name: "opt_iface_union_to_req_iface",
				src: `interface OptM { m?(): i8; }
interface ReqI { m(): i8; }
export function b5(u: OptM | ReqI): ReqI { return u as ReqI; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r65_h1.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. High-2: Nullability/optionality (`| undefined` / `| null`) erasure inside `as` casts & union narrowing rejected.
	t.Run("nested_nullability_erasure_in_as_casts_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_array_undef_to_nonnull",
				src:  `export function c1(u: readonly (i8 | undefined)[]): readonly i8[] { return u as readonly i8[]; }`,
			},
			{
				name: "readonly_opt_field_struct",
				src:  `export function c2(u: { readonly x?: i8 }): { readonly x: i8 } { return u as { readonly x: i8 }; }`,
			},
			{
				name: "readonly_opt_field_iface",
				src: `interface RoReq { readonly x: i8; }
export function c3(u: { readonly x?: i8 }): RoReq { return u as RoReq; }`,
			},
			{
				name: "readonly_tuple_undef_to_nonnull",
				src:  `export function c4(u: readonly [i8 | undefined]): readonly [i8] { return u as readonly [i8]; }`,
			},
			{
				name: "opt_field_union_to_class",
				src: `class ReqF { x: i8 = 1 as i8; }
export function c5(u: { x?: i8 } | ReqF): ReqF { return u as ReqF; }`,
			},
			{
				name: "opt_field_union_to_struct",
				src:  `export function c6(u: { x?: i8 } | { x: i8 }): { x: i8 } { return u as { x: i8 }; }`,
			},
			{
				name: "array_undef_union_to_nonnull_array",
				src:  `export function c7(u: (i8 | undefined)[] | i8[]): i8[] { return u as i8[]; }`,
			},
			{
				name: "fn_return_undef_union_to_nonnull",
				src:  `export function c8(u: (() => i8 | undefined) | (() => i8)): () => i8 { return u as () => i8; }`,
			},
			{
				name: "fn_contravariant_param_undef_union",
				src:  `export function c9(u: ((x: i8) => i8) | ((x: i8 | undefined) => i8)): (x: i8 | undefined) => i8 { return u as (x: i8 | undefined) => i8; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r65_h2.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 3. High-3: Optional-chain non-null calls `(p?.m)!()`, `(p?.cb)!()`, `(p?.a.m)!()` preserve null guards & lower cleanly.
	t.Run("optional_chain_non_null_calls_guarded", func(t *testing.T) {
		src := strings.Join([]string{
			`class Inner { m(): i8 { return 1 as i8; } }`,
			`class C {`,
			`  a: Inner = new Inner();`,
			`  cb?: () => i8;`,
			`  m(): i8 { return 2 as i8; }`,
			`}`,
			`export function h1(p: C | undefined): i8 { return (p?.m)!(); }`,
			`export function h2(p: C | undefined): i8 { return (p?.a.m)!(); }`,
			`export function h3(p: C | undefined): i8 { return (p?.cb)!(); }`,
			`export function h4(p: C | undefined): i8 | undefined { return p?.cb?.(); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r65_h3.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected optional-chain non-null calls ok, got %+v", resp.Diagnostics)
		}
		byName := map[string]*tsfgHirFunction{}
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			byName[fn.Name] = fn
		}
		// h1: (p?.m)!() -> method_call whose Receiver is non_null(local p)
		if ex := byName["h1"].Body[0].Expr; ex == nil || ex.Kind != "method_call" || ex.Receiver == nil || ex.Receiver.Kind != "non_null" {
			t.Fatalf("h1 expected method_call with non_null receiver, got %+v", ex)
		}
		// h2: (p?.a.m)!() -> method_call whose Receiver is non_null(opt_prop)
		if ex := byName["h2"].Body[0].Expr; ex == nil || ex.Kind != "method_call" || ex.Receiver == nil || ex.Receiver.Kind != "non_null" {
			t.Fatalf("h2 expected method_call with non_null receiver, got %+v", ex)
		}
		// h3: (p?.cb)!() -> call_indirect whose Receiver is non_null(prop_get(non_null(p)))
		if ex := byName["h3"].Body[0].Expr; ex == nil || ex.Kind != "call_indirect" || ex.Receiver == nil || ex.Receiver.Kind != "non_null" ||
			ex.Receiver.Left == nil || ex.Receiver.Left.Receiver == nil || ex.Receiver.Left.Receiver.Kind != "non_null" {
			t.Fatalf("h3 expected call_indirect with non_null(prop_get(non_null(p))), got %+v", ex)
		}
		// h4: p?.cb?.() -> opt_call whose Receiver is opt_prop
		if ex := byName["h4"].Body[0].Expr; ex == nil || ex.Kind != "opt_call" || ex.Receiver == nil || ex.Receiver.Kind != "opt_prop" || !ex.Receiver.Optional {
			t.Fatalf("h4 expected opt_call over opt_prop, got %+v", ex)
		}
	})

	// 4. High-4: Pick<A | B, "x"> where B has setter-only `set x(v: f32)` rejects unsound read.
	t.Run("pick_union_setter_only_arm_read_rejected", func(t *testing.T) {
		src := `interface A { get x(): i8; }
interface B { set x(v: f32); }
type P = Pick<A | B, "x">;
export function bad(p: P): i8 { return p.x; }`
		resp := compileHirTest(t, inputFile{Path: "/src/r65_h4.ts", Content: src})
		if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type reading setter-only Pick union arm, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})

	// 5. Medium-5: Optional void-returning `$bridge` keeps canonical `"void"` return type & `expr` body.
	t.Run("optional_void_bridge_canonical_return", func(t *testing.T) {
		src := `interface I { m?(x: i8): void; }
export class C implements I { m?: (x: i8) => void; }
export function f(i: I): void { i.m?.(1 as i8); }
export function main(): void { f(new C()); }`
		resp := compileHirTest(t, inputFile{Path: "/src/r65_m5.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected optional void $bridge ok, got %+v", resp.Diagnostics)
		}
		checked := false
		for _, fn := range resp.Program.Functions {
			if strings.Contains(fn.ID, "#m$bridge") {
				checked = true
				if fn.ReturnType != "void" || len(fn.Body) != 1 || fn.Body[0].Kind != "expr" {
					t.Fatalf("expected void returnType & expr body for void $bridge, got ret=%s body=%+v", fn.ReturnType, fn.Body)
				}
			}
		}
		if !checked {
			t.Fatalf("expected synthesized C#m$bridge function")
		}
	})

	// 6. Medium-6: `ReadonlyArray<readonly [Sub]>` -> `ReadonlyArray<readonly [Base]>` allowed covariantly.
	t.Run("readonly_array_of_readonly_tuples_covariant_ok", func(t *testing.T) {
		src := `class Base { x: i32 = 0; }
class Sub extends Base { y: i32 = 1; }
export function ok(u: readonly (readonly [Sub])[] | readonly (readonly [Base])[]): readonly (readonly [Base])[] {
  return u as readonly (readonly [Base])[];
}`
		resp := compileHirTest(t, inputFile{Path: "/src/r65_m6.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected readonly (readonly [Base])[] cast ok, got %+v", resp.Diagnostics)
		}
	})

	// 7. Medium-7: Distributed `Pick<A | B, "kind" | "m">` narrows cleanly inside `if (p.kind === "a")`.
	t.Run("distributed_pick_discriminated_cfa_narrowing", func(t *testing.T) {
		src := strings.Join([]string{
			`interface A { kind: "a"; m(x: i8): i32; }`,
			`interface B { kind: "b"; m(x: f32): i32; }`,
			`type P = Pick<A | B, "kind" | "m">;`,
			`export function f(p: P): i32 {`,
			`  if (p.kind === "a") { return p.m(1 as i8); }`,
			`  return p.m(1.5 as f32);`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r65_m7.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected distributed Pick discriminated narrowing ok, got %+v", resp.Diagnostics)
		}
	})

	// 8. Low-1: Union presence check rejects `unknown` arm (`M1 | MUnk`).
	t.Run("union_presence_check_unknown_arm_rejected", func(t *testing.T) {
		src := `interface M1 { m(): i8; }
interface MUnk { m?: unknown; }
export function bad(u: M1 | MUnk): i8 { if (u.m) { return 1 as i8; } return 0 as i8; }`
		resp := compileHirTest(t, inputFile{Path: "/src/r65_low1.ts", Content: src})
		if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-unsupported-method-tearoff") {
			t.Fatalf("expected r01-unsupported-method-tearoff for M1|MUnk presence check, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})
}

func TestTsfgReview66AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Non-empty `interface Function` enforces TS2349 on non-callables & `lowerIndirectCall` rejects non-callable / untyped Function.
	t.Run("non_callable_calls_rejected_and_function_brand", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"call_i8", `export function f(): i8 { const x: i8 = 1 as i8; return x(); }`},
			{"call_string", `export function f(): void { const x: string = "a"; x(); }`},
			{"call_bool", `export function f(): bool { const b: bool = true; return b(); }`},
			{"call_struct", `export function f(): void { const x: { a: i8 } = { a: 1 as i8 }; x(); }`},
			{"call_class", `class C {} export function f(): void { const c = new C(); c(); }`},
			{"call_array", `export function f(): void { const a: i8[] = [1 as i8]; a(1, 2); }`},
			{"assign_i8_to_Function", `export function f(): Function { const x: i8 = 1 as i8; return x; }`},
			{"call_untyped_Function", `export function f(fn: Function): void { fn(); }`},
			{"downcast_Function_to_typed_fn", `export function f(fn: Function): (x: i8) => i32 { return fn as (x: i8) => i32; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r66_c1.ts", Content: tc.src})
				if resp.Status != "error" || len(resp.Diagnostics) == 0 {
					t.Fatalf("expected compile error for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
		// Valid: real function assignable to Function (without untyped call).
		goodSrc := `export function take(fn: Function): bool { return typeof fn === "function"; }
export function main(): bool { return take((x: i8): i32 => 1 as i32); }`
		good := compileHirTest(t, inputFile{Path: "/src/r66_c1_ok.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected real function assignable to Function ok, got %+v", good.Diagnostics)
		}
	})

	// 2. High-2: Class optional methods `m?(): R` propagate `Optional: true` across abstract/ambient/concrete classes.
	t.Run("class_optional_methods_propagate_optional_flag", func(t *testing.T) {
		badAbs := `abstract class OptCls { abstract m?(): i8; }
interface Req { m(): i8; }
export function bad(o: OptCls): Req { return o as Req; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r66_h2a.ts", Content: badAbs}); r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected abstract optional class method downcast rejected, got %+v", r.Diagnostics)
		}

		badConc := `class OptCls { m?(): i8 { return 1 as i8; } }
interface Req { m(): i8; }
export function bad(o: OptCls): Req { return o as Req; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r66_h2b.ts", Content: badConc}); r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected concrete optional class method downcast rejected, got %+v", r.Diagnostics)
		}

		goodPresence := `class OptCls { m?(): i8 { return 1 as i8; } }
export function ok(o: OptCls): i8 { if (o.m) { return o.m!(); } return 0 as i8; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r66_h2_ok.ts", Content: goodPresence}); r.Status != "ok" {
			t.Fatalf("expected optional class method presence check + non-null call ok, got %+v", r.Diagnostics)
		}
	})

	// 3. High-3: Write-only setters rejected across destructuring, compound assign, ++/--, and Partial<W>.
	t.Run("write_only_setter_reads_rejected_everywhere", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"destr_decl", `class W { set x(v: f32) {} } export function f(w: W): unknown { const { x } = w; return x; }`},
			{"destr_nested", `class W { set x(v: f32) {} } export function f(w: W): unknown { const { w: { x } } = { w }; return x; }`},
			{"destr_assign", `class W { set x(v: f32) {} } export function f(w: W): f32 { let x: f32 = 0.0 as f32; ({ x } = w); return x; }`},
			{"compound_assign", `class W { set x(v: i8) {} } export function f(w: W): void { w.x += 1 as i8; }`},
			{"postfix_inc", `class W { set x(v: i8) {} } export function f(w: W): void { w.x++; }`},
			{"partial_setter_read", `interface W { set x(v: f32); } export function f(p: Partial<W>): f32 | undefined { return p.x; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r66_h3.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
		// Valid: writing to Partial<W>.x succeeds.
		okWrite := `interface W { set x(v: f32); }
export function ok(p: Partial<W>): void { p.x = 1.5 as f32; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r66_h3_ok.ts", Content: okWrite}); r.Status != "ok" {
			t.Fatalf("expected writing Partial<W> setter ok, got %+v", r.Diagnostics)
		}
	})

	// 4. Medium-4: Optional-method non-null calls `(p?.om)!()` and `p.om!()` emit explicit `non_null` slot guard.
	t.Run("optional_method_non_null_call_emits_slot_guard", func(t *testing.T) {
		src := `interface I { om?(): i8; }
class C implements I {}
export function f1(p: I): i8 { return p.om!(); }
export function f2(): i8 { const p: I | undefined = new C(); return (p?.om)!(); }`
		resp := compileHirTest(t, inputFile{Path: "/src/r66_m4.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected optional method non-null calls ok, got %+v", resp.Diagnostics)
		}
		checkSeqGuard := func(fnName string) {
			t.Helper()
			for i := range resp.Program.Functions {
				fn := &resp.Program.Functions[i]
				if fn.Name == fnName {
					retStmt := fn.Body[len(fn.Body)-1]
					ex := retStmt.Expr
					if ex == nil || ex.Kind != "seq" || len(ex.Args) != 3 ||
						ex.Args[1].Kind != "non_null" || ex.Args[1].Left == nil || ex.Args[1].Left.Kind != "prop_get" ||
						ex.Args[2].Kind != "method_call" {
						t.Fatalf("%s expected seq(assign, non_null(prop_get), method_call), got %+v", fnName, ex)
					}
					return
				}
			}
			t.Fatalf("function %s not found", fnName)
		}
		checkSeqGuard("f1")
		checkSeqGuard("f2")
	})

	// 5. Medium-5: `resolvePickOrOmitType` distributes differing setter params and mixed accessor/field arms.
	t.Run("pick_union_differing_setters_and_mixed_field_accessor", func(t *testing.T) {
		src := strings.Join([]string{
			`interface A { kind: "a"; get x(): i8; set x(v: i8); }`,
			`interface B { kind: "b"; get x(): f32; set x(v: f32); }`,
			`interface C { kind: "c"; x: f32; }`,
			`export function f1(p: Pick<A | B, "kind" | "x">): void {`,
			`  if (p.kind === "b") { p.x = 1.5 as f32; }`,
			`}`,
			`export function f2(p: Pick<A | C, "kind" | "x">): f32 {`,
			`  if (p.kind === "c") { p.x = 1.5 as f32; return p.x; }`,
			`  return toF32(p.x);`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r66_m5.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Pick union differing setters & mixed accessor/field ok, got %+v", resp.Diagnostics)
		}
	})

	// 6. Medium-6: `narrowUnionByEnclosingDiscriminant` supports `switch` statements and destructuring reassignments.
	t.Run("distributed_pick_switch_narrowing_and_destr_reassign", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`interface A { kind: "a"; m(x: i8): i8; }`,
			`interface B { kind: "b"; m(x: f32): f32; }`,
			`export function test(p: Pick<A | B, "kind" | "m">): i8 | f32 {`,
			`  switch (p.kind) {`,
			`    case "a": return p.m(1 as i8);`,
			`    case "b": return p.m(1.5 as f32);`,
			`  }`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r66_m6_ok.ts", Content: goodSrc}); r.Status != "ok" {
			t.Fatalf("expected switch narrowing on distributed Pick ok, got %+v", r.Diagnostics)
		}

		// Destructuring reassignment invalidates prior early-exit guard so stale narrowing does not leak!
		badReassign := strings.Join([]string{
			`interface A { kind: "a"; m(x: i8): i8; }`,
			`interface B { kind: "b"; m(x: f32): f32; }`,
			`export function bad(p: Pick<A | B, "kind" | "m">, other: Pick<A | B, "kind" | "m">): i8 | f32 {`,
			`  if (p.kind === "a") { return p.m(1 as i8); }`,
			`  [p] = [other];`,
			`  return p.m(1.5 as f32);`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r66_m6_bad.ts", Content: badReassign}); r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected destructuring reassignment to invalidate stale discriminant guard, got status=%s diags=%+v", r.Status, r.Diagnostics)
		} else {
			hasLine5 := false
			for _, d := range r.Diagnostics {
				if d.Span.StartLine == 4 {
					t.Fatalf("unexpected error on valid widening destructuring write at line 4: %+v", d)
				}
				if d.Span.StartLine == 5 && d.Code == "r01-d-scalar-type" {
					hasLine5 = true
				}
			}
			if !hasLine5 {
				t.Fatalf("expected r01-d-scalar-type specifically on line 5, got %+v", r.Diagnostics)
			}
		}
	})

	// 7. Low-7: `lspIsInternalHirTypeToken` recognizes hex `struct_lit:<hex>` IDs.
	t.Run("lsp_internal_struct_lit_hex_token_recognized", func(t *testing.T) {
		if !lspIsInternalHirTypeToken("struct_lit:6397cc2b09ce", len("struct_lit")) {
			t.Fatalf("expected struct_lit:6397cc2b09ce to be recognized as internal HIR token")
		}
		if lspIsInternalHirTypeToken("struct_lit:zzzz", len("struct_lit")) {
			t.Fatalf("expected non-hex struct_lit:zzzz to be rejected")
		}
	})
}

func TestTsfgReview67AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: narrowUnionByEnclosingDiscriminant across loops, switch fallthroughs, same-stmt comma, and unnarrowed LHS writes.
	t.Run("discriminant_narrowing_soundness_loops_fallthrough_comma_and_lhs_writes", func(t *testing.T) {
		// Valid widening assignment of narrowed union variable back to full union.
		okReassign := strings.Join([]string{
			`interface A { kind: "a"; m(x: i8): i8; }`,
			`interface B { kind: "b"; m(x: f32): f32; }`,
			`type P = Pick<A | B, "kind" | "m">;`,
			`export function ok(p: P, other: P): i8 {`,
			`  if (p.kind !== "a") { return 0 as i8; }`,
			`  const v = p.m(1 as i8);`,
			`  p = other;`,
			`  [p] = [other];`,
			`  return v;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r67_h1_ok.ts", Content: okReassign}); r.Status != "ok" {
			t.Fatalf("expected valid widening write after narrowing ok, got %+v", r.Diagnostics)
		}

		badCases := []struct {
			name     string
			wantLine int
			src      string
		}{
			{
				name:     "loop_body_reassign_invalidates_outer_guard",
				wantLine: 5,
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`export function bad(p: P, other: P, cond: bool): i8 {`,
					`  if (p.kind !== "a") { return 0 as i8; }`,
					`  while (cond) { const r = p.m(1 as i8); [p] = [other]; cond = false; }`,
					`  return 0 as i8;`,
					`}`,
				}, "\n"),
			},
			{
				name:     "switch_fallthrough_reassign_invalidates_tag",
				wantLine: 7,
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: i8): i8; }`,
					`interface C { kind: "c"; m(x: f32): f32; }`,
					`type P = Pick<A | B | C, "kind" | "m">;`,
					`export function bad(p: P, other: P): i8 | f32 {`,
					`  switch (p.kind) {`,
					`    case "a": [p] = [other];`,
					`    case "b": return p.m(1 as i8);`,
					`    default: return 0 as i8;`,
					`  }`,
					`}`,
				}, "\n"),
			},
			{
				name:     "same_stmt_comma_reassign_invalidates_guard",
				wantLine: 5,
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`export function bad(p: P, other: P): i8 | f32 {`,
					`  if (p.kind !== "a") { return 0 as i8; }`,
					`  return ([p] = [other], p.m(1 as i8));`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r67_h1_bad.ts", Content: tc.src})
				if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
				}
				foundLine := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-d-scalar-type" && d.Span.StartLine == tc.wantLine {
						foundLine = true
					}
				}
				if !foundLine {
					t.Fatalf("expected r01-d-scalar-type at line %d for %s, got %+v", tc.wantLine, tc.name, r.Diagnostics)
				}
			})
		}
	})

	// 2. High-2: `isManagedRefType("Function")` enforces `managed_ref` in `@system`.
	t.Run("function_type_records_managed_ref_in_system", func(t *testing.T) {
		src := `function id(x: i8): i8 { return x; }
const gFn: Function = id;
@system
export function sys(dt: f32): i8 {
  const localFn: Function = gFn;
  return 1 as i8;
}`
		resp := compileHirTest(t, inputFile{Path: "/src/r67_h2.ts", Content: src})
		if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r10-kernel-illegal-effect") {
			t.Fatalf("expected r10-kernel-illegal-effect for Function in @system, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})

	// 3. High-3: Write-only setters rejected in union inc/dec, static compound/nullish assign, and static/super inc/dec.
	t.Run("write_only_setter_union_inc_and_static_compound_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"union_inc", `class W { set x(v: i8) {} } class RW { x: i8 = 1 as i8; } export function test(u: W | RW): void { u.x++; }`},
			{"static_nullish_assign", `class W { static set s(v: i8) {} } export function test(): void { W.s ??= 1 as i8; }`},
			{"static_compound_assign", `class W { static set s(v: i8) {} } export function test(): void { W.s += 1 as i8; }`},
			{"static_inc", `class W { static set s(v: i8) {} } export function test(): void { W.s++; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r67_h3.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. Medium-4: User `interface Function` is not shadowed & `Function & (() => i8)` / `Function & { (): i8 }` stay callable.
	t.Run("user_function_interface_and_function_intersections", func(t *testing.T) {
		userSrc := `export interface Function { x: i32; }
export function test(f: Function): i32 { return f.x; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r67_m4a.ts", Content: userSrc}); r.Status != "ok" {
			t.Fatalf("expected user interface Function ok, got %+v", r.Diagnostics)
		}

		interSrc := `export type F1 = Function & (() => i8);
export type F2 = Function & { (): i8 };
export function t1(f: F1): i8 { return f(); }
export function t2(f: F2): i8 { return f(); }`
		if r := compileHirTest(t, inputFile{Path: "/src/r67_m4b.ts", Content: interSrc}); r.Status != "ok" {
			t.Fatalf("expected Function & callable intersections ok, got %+v", r.Diagnostics)
		}
	})

	// 5. Medium-5: `p?.om!()` emits conditional receiver + `non_null` slot guard, and generic optional methods emit slot guards.
	t.Run("optional_chain_non_null_method_and_generic_optional_method_guards", func(t *testing.T) {
		src := `interface Opt { om?(): i8; }
class GOpt { om?<T>(x: T): T { return x; } }
export function fOptChainBang(p: Opt | undefined): i8 | undefined { return p?.om!(); }
export function fGenOptBang(g: GOpt): i32 { return g.om!<i32>(1 as i32); }`
		resp := compileHirTest(t, inputFile{Path: "/src/r67_m5.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected p?.om!() & g.om!<i32>() ok, got %+v", resp.Diagnostics)
		}
		checkedOptChain := false
		checkedGen := false
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "fOptChainBang" {
				ex := fn.Body[len(fn.Body)-1].Expr
				if ex == nil || ex.Kind != "seq" || len(ex.Args) != 2 || ex.Args[1].Kind != "ternary" ||
					ex.Args[1].Else == nil || ex.Args[1].Else.Kind != "seq" || len(ex.Args[1].Else.Args) != 2 ||
					ex.Args[1].Else.Args[0].Kind != "non_null" {
					t.Fatalf("fOptChainBang expected conditional non_null slot guard, got %+v", ex)
				}
				checkedOptChain = true
			}
			if fn.Name == "fGenOptBang" {
				ex := fn.Body[len(fn.Body)-1].Expr
				if ex == nil || ex.Kind != "seq" || len(ex.Args) != 3 || ex.Args[1].Kind != "non_null" {
					t.Fatalf("fGenOptBang expected seq non_null slot guard, got %+v", ex)
				}
				checkedGen = true
			}
		}
		if !checkedOptChain || !checkedGen {
			t.Fatalf("missing checks optChain=%v gen=%v", checkedOptChain, checkedGen)
		}
	})

	// 6. Medium-6: Destructuring union getters emits `method_call` (not `prop_get(-1)`) and `Required<Partial<W>>` strips `|undefined` on setters.
	t.Run("destructuring_union_getters_and_required_partial_setter", func(t *testing.T) {
		src := `class A { get x(): i8 { return 1 as i8; } }
class B { get x(): f32 { return 2.5 as f32; } }
export function destr(u: A | B): i8 | f32 { const { x } = u; return x; }
class W { set x(v: f32) {} x2?: i8; }
export type RP = Required<Partial<W>>;
export function setReq(v: RP): void { v.x = 1.5 as f32; }`
		resp := compileHirTest(t, inputFile{Path: "/src/r67_m6.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected union getter destructuring & Required<Partial<W>> ok, got %+v", resp.Diagnostics)
		}
		checkedDestr := false
		checkedSet := false
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "destr" {
				for _, st := range fn.Body {
					if st.Kind == "var" && st.Name == "x" && st.Expr != nil {
						if st.Expr.Kind != "method_call" {
							t.Fatalf("expected method_call for union getter destructuring, got %+v", st.Expr)
						}
						checkedDestr = true
					}
				}
			}
			if fn.Name == "setReq" {
				last := fn.Body[len(fn.Body)-1]
				if last.Expr != nil && last.Expr.Kind == "seq" {
					if last.Expr.Type != "f32" {
						t.Fatalf("expected Required<Partial<W>> setter param type 'f32', got %q", last.Expr.Type)
					}
					checkedSet = true
				}
			}
		}
		if !checkedDestr || !checkedSet {
			t.Fatalf("missing checks destr=%v set=%v", checkedDestr, checkedSet)
		}
	})

	// 7. Low-7: `lspIsInternalHirTypeToken` handles composite `struct_lit:<hex>|undefined` and rejects TS param `(type:{x:i32})=>void`.
	t.Run("lsp_internal_hir_token_composite_and_param_safety", func(t *testing.T) {
		if !lspIsInternalHirTypeToken("struct_lit:6397cc2b09ce|undefined", len("struct_lit")) {
			t.Fatalf("expected composite struct_lit:6397cc2b09ce|undefined recognized")
		}
		if lspIsInternalHirTypeToken("type:{x:i32}", len("type")) {
			t.Fatalf("expected TS param type:{x:i32} NOT misclassified as internal HIR token")
		}
		got := lspNormalizeTypeText("((type:{x:i32})=>void)")
		if strings.Contains(got, "type:") {
			t.Fatalf("expected parameter name 'type:' stripped in lspNormalizeTypeText, got %q", got)
		}
	})
}
