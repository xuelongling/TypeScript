// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 106-107).
package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview106AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Parameter defaults that may evaluate to `undefined` must NOT narrow away `| undefined`
	//    or falsely reject `x: T | undefined = undefined` / `x: T | undefined = maybe(false)`.
	t.Run("param_default_may_be_undefined", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`function maybe(b: bool): i32 | undefined { return b ? 1 : undefined; }`,
			`export function f1(x: i32 | undefined = undefined): i32 | undefined { return x; }`,
			`export function f2(x: i32 | undefined = maybe(false)): i32 | undefined { return x; }`,
			`export function f3(p: { a: i32 } | undefined = undefined): i32 { return p === undefined ? 0 : p.a; }`,
			`export function fOk(a: i32 | null | undefined = 99): i32 | null { return a; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r106_pdef_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected valid undefined-capable param defaults ok, got %+v", r.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"ret_narrowed_undef_lit", `export function bad(x: i32 | undefined = undefined): i32 { return x; }`},
			{"ret_narrowed_undef_call", `function maybe(b: bool): i32 | undefined { return b ? 1 : undefined; }
export function bad(x: i32 | undefined = maybe(false)): i32 { return x; }`},
			{"non_optional_undef_default", `export function bad(x: i32 = undefined): i32 { return x; }`},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r106_pdef_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected compile error, got ok", tc.name)
			}
		}
		unannotSrc := `export function fUnannot(x: i32 | undefined = undefined) { return x; }`
		hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r106_unannot.ts", Line: 0, Character: 17,
			Files: map[string]string{"/src/r106_unannot.ts": unannotSrc},
		})
		if hov.Hover == nil || !strings.Contains(hov.Hover.Contents, "=> i32 | undefined") {
			t.Fatalf("expected fUnannot hover to preserve '=> i32 | undefined', got %+v", hov.Hover)
		}
	})

	// 2. High-2: POSIX paths with uppercase/mixed-case `.TS` / `.D.TS` extensions load cleanly in TS VFS,
	//    enforce R01 prohibitions, index ambient declarations, and reject case-colliding duplicates.
	t.Run("posix_uppercase_ts_and_dts_canonicalization", func(t *testing.T) {
		rBadDts := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files: []inputFile{
				{Path: "/src/API.D.TS", Content: `declare function bad(): any;`},
				{Path: "/src/main.ts", Content: `export function ok(): i32 { return 1; }`},
			},
		})
		if rBadDts.Status != "error" || !hasDiagCode(rBadDts.Diagnostics, "r01-forbid-any") {
			t.Fatalf("expected r01-forbid-any for POSIX /src/API.D.TS, got status=%s diags=%+v", rBadDts.Status, rBadDts.Diagnostics)
		}
		rBadTs := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/BAD.TS",
			Files:    []inputFile{{Path: "/src/BAD.TS", Content: `export function f(x: any): i32 { return 1; }`}},
		})
		if rBadTs.Status != "error" || !hasDiagCode(rBadTs.Diagnostics, "r01-forbid-any") {
			t.Fatalf("expected r01-forbid-any for POSIX /src/BAD.TS, got status=%s diags=%+v", rBadTs.Status, rBadTs.Diagnostics)
		}
		rOk := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files: []inputFile{
				{Path: "/src/API.D.TS", Content: "declare function extAdd(a: i8, b: i8): i8;\ndeclare const EXT_VAL: u16;"},
				{Path: "/src/main.ts", Content: `export function test(): [i8, u16] { return [extAdd(1, 2), EXT_VAL]; }`},
			},
		})
		if rOk.Status != "ok" {
			t.Fatalf("expected POSIX /src/API.D.TS ambient decls to compile cleanly, got %+v", rOk.Diagnostics)
		}
		rDup := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/a.ts",
			Files: []inputFile{
				{Path: "/src/a.ts", Content: `export const x: i32 = 1;`},
				{Path: "/src/a.TS", Content: `export const y: i32 = 2;`},
			},
		})
		if rDup.Status != "error" || !hasDiagCode(rDup.Diagnostics, "r01-duplicate-file") {
			t.Fatalf("expected r01-duplicate-file for /src/a.ts vs /src/a.TS, got status=%s diags=%+v", rDup.Status, rDup.Diagnostics)
		}
	})

	// 3. High-3: Recursive return widening is order-independent, avoids void collapse on callers,
	//    caps mutually recursive explosion, and preserves legitimate non-recursive large return types.
	t.Run("recursive_return_widening_order_independent_and_no_void_collapse", func(t *testing.T) {
		orderA := strings.Join([]string{
			`export function caller(n: i32) { return boom(n); }`,
			`export function boom(n: i32) { if (n <= 0) return [1 as i32]; return [boom(n - 1)]; }`,
		}, "\n")
		orderB := strings.Join([]string{
			`export function boom(n: i32) { if (n <= 0) return [1 as i32]; return [boom(n - 1)]; }`,
			`export function caller(n: i32) { return boom(n); }`,
		}, "\n")
		lspA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ord_a.ts",
			Files: map[string]string{"/src/ord_a.ts": orderA},
		})
		lspB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ord_b.ts",
			Files: map[string]string{"/src/ord_b.ts": orderB},
		})
		for _, pair := range []struct {
			name string
			sigs map[string]string
		}{{"orderA", lspA.Signatures}, {"orderB", lspB.Signatures}} {
			if pair.sigs["boom"] != "(i32)=>unknown" || pair.sigs["caller"] != "(i32)=>unknown" {
				t.Fatalf("%s: expected boom & caller '(i32)=>unknown', got %+v", pair.name, pair.sigs)
			}
		}

		mutA := strings.Join([]string{
			`export function wrapBefore(n: i32) { return b(n); }`,
			`export function b(n: i32) { return a(n); }`,
			`export function a(n: i32) { if (n <= 0) return [1 as i32]; return [b(n - 1)]; }`,
			`export function wrapAfter(n: i32) { return b(n); }`,
		}, "\n")
		mutB := strings.Join([]string{
			`export function a(n: i32) { if (n <= 0) return [1 as i32]; return [b(n - 1)]; }`,
			`export function b(n: i32) { return a(n); }`,
			`export function wrapAfter(n: i32) { return b(n); }`,
			`export function wrapBefore(n: i32) { return b(n); }`,
		}, "\n")
		for _, tc := range []struct {
			name string
			src  string
		}{{"mutA", mutA}, {"mutB", mutB}} {
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: "/src/" + tc.name + ".ts",
				Files: map[string]string{"/src/" + tc.name + ".ts": tc.src},
			})
			for _, fn := range []string{"a", "b", "wrapBefore", "wrapAfter"} {
				if resp.Signatures[fn] != "(i32)=>unknown" {
					t.Fatalf("%s: expected %s '(i32)=>unknown', got %q (all=%+v)", tc.name, fn, resp.Signatures[fn], resp.Signatures)
				}
			}
		}

		// Non-recursive large inline object (> 512 chars serialized) must NOT be falsely widened to unknown.
		var fields []string
		for i := 0; i < 30; i++ {
			fields = append(fields, fmt.Sprintf("longFieldNameNumber%02d: %d as i32", i, i))
		}
		largeObjSrc := "export function makeBig() { return { " + strings.Join(fields, ", ") + " }; }"
		bigResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/big_obj.ts",
			Files: map[string]string{"/src/big_obj.ts": largeObjSrc},
		})
		if bigResp.Signatures["makeBig"] == "()=>unknown" || !strings.Contains(bigResp.Signatures["makeBig"], "longFieldNameNumber00:i32") {
			t.Fatalf("expected non-recursive large object return type preserved, got %q", bigResp.Signatures["makeBig"])
		}
	})

	// 4. Medium-4: LSP signatureHelp substitutes receiver generic type params on ctor/fn properties
	//    (interface & class receivers, plus nested generic callable fields).
	t.Run("lsp_signature_help_generic_receiver_ctor_and_fn_properties", func(t *testing.T) {
		src := strings.Join([]string{
			`export interface Holder<T> { ctor: new (x: T) => T; fn: (x: T) => T; }`,
			`export class HolderCls<T> { ctor!: new (x: T) => T; fn!: (x: T) => T; }`,
			`export interface Factory<U> { new <V>(u: U, v: V): [U, V]; }`,
			`export interface NestedHolder<A> { f: Factory<A>; }`,
			`declare const h: Holder<u8>;`,
			`declare const hc: HolderCls<i16>;`,
			`declare const nh: NestedHolder<i32>;`,
			`export function calls(): void {`,
			`  const a = new h.ctor(1 as u8);`,
			`  const b = h.fn(2 as u8);`,
			`  const c = new hc.ctor(3 as i16);`,
			`  const d = hc.fn(4 as i16);`,
			`  const e = new nh.f<f32>(5, 6.0 as f32);`,
			`}`,
		}, "\n")
		for _, tc := range []struct {
			name string
			line int
			col  int
			want string
		}{
			{"iface_ctor", 8, 24, "h.ctor(x: u8): u8"},
			{"iface_fn", 9, 17, "h.fn(x: u8): u8"},
			{"class_ctor", 10, 25, "hc.ctor(x: i16): i16"},
			{"class_fn", 11, 18, "hc.fn(x: i16): i16"},
			{"nested_factory", 12, 26, "nh.f(u: i32, v: f32): [i32, f32]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "signatureHelp", File: "/src/r106_sig.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"/src/r106_sig.ts": src},
				})
				if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 || sh.SignatureHelp.Signatures[0].Label != tc.want {
					t.Fatalf("%s: expected %q, got %+v", tc.name, tc.want, sh.SignatureHelp)
				}
			})
		}
	})

	// 5. Medium-5: Conditional expression numeric literal arm coerces cleanly to sibling fixed-width scalar in hover & HIR.
	t.Run("conditional_expr_numeric_literal_arm_matches_fixed_width_scalar", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`export function f(b: bool, x: u8): u8 { const w = b ? x : 10; return w; }`,
			`export function g(b: bool, x: i16): i16 { const z = b ? -100 : x; return z; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r106_cond.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected conditional literal arm source ok, got %+v", r.Diagnostics)
		}
		hovW := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r106_cond.ts", Line: 0, Character: 46,
			Files: map[string]string{"/src/r106_cond.ts": okSrc},
		})
		if hovW.Hover == nil || !strings.Contains(hovW.Hover.Contents, "w: u8") || strings.Contains(hovW.Hover.Contents, "i32 | u8") {
			t.Fatalf("expected hover on w to be 'w: u8', got %+v", hovW.Hover)
		}
		hovZ := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r106_cond.ts", Line: 1, Character: 48,
			Files: map[string]string{"/src/r106_cond.ts": okSrc},
		})
		if hovZ.Hover == nil || !strings.Contains(hovZ.Hover.Contents, "z: i16") || strings.Contains(hovZ.Hover.Contents, "i32 | i16") {
			t.Fatalf("expected hover on z to be 'z: i16', got %+v", hovZ.Hover)
		}
		oobSrc := `export function oob(b: bool, x: u8) { const bad = b ? x : 300; return bad; }`
		if rBad := compileHirTest(t, inputFile{Path: "/src/r106_cond_oob.ts", Content: oobSrc}); rBad.Status != "error" || !hasDiagCode(rBad.Diagnostics, "r01-d-integer-range") {
			t.Fatalf("expected r01-d-integer-range for out-of-range conditional literal 300, got status=%s diags=%+v", rBad.Status, rBad.Diagnostics)
		}
		hovBad := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r106_cond_oob.ts", Line: 0, Character: 45,
			Files: map[string]string{"/src/r106_cond_oob.ts": oobSrc},
		})
		if hovBad.Hover == nil || !strings.Contains(hovBad.Hover.Contents, "i32 | u8") {
			t.Fatalf("expected out-of-range 300 arm hover to stay 'i32 | u8', got %+v", hovBad.Hover)
		}
	})
}

func TestTsfgReview107AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Circular class inheritance (2-class non-generic and generic cycles) must reject cleanly without hanging.
	t.Run("circular_class_inheritance_terminates_cleanly", func(t *testing.T) {
		nonGen := `export class A extends B { x: i32 = 1; }
export class B extends A { y: i32 = 2; }`
		r1 := compileHirTest(t, inputFile{Path: "/src/r107_cyc1.ts", Content: nonGen})
		if r1.Status != "error" || !hasDiagCode(r1.Diagnostics, "r01-d-circular-heritage") {
			t.Fatalf("expected r01-d-circular-heritage for A<->B cycle, got status=%s diags=%+v", r1.Status, r1.Diagnostics)
		}
		lsp1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r107_cyc1.ts",
			Files: map[string]string{"/src/r107_cyc1.ts": nonGen},
		})
		if lsp1.Status != "ok" {
			t.Fatalf("expected LSP diagnostics to terminate on circular class heritage, got %+v", lsp1)
		}
		genCyc := `export class GA<T> extends GB<T> { x: T; constructor(x: T) { super(x); this.x = x; } }
export class GB<T> extends GA<T> { y: T; constructor(y: T) { super(y); this.y = y; } }
export function mk(): GA<i32> { return new GA<i32>(1); }`
		r2 := compileHirTest(t, inputFile{Path: "/src/r107_cyc2.ts", Content: genCyc})
		if r2.Status != "error" || !hasDiagCode(r2.Diagnostics, "r01-d-circular-heritage") {
			t.Fatalf("expected r01-d-circular-heritage for generic GA<T><->GB<T> cycle, got status=%s diags=%+v", r2.Status, r2.Diagnostics)
		}
		lsp2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r107_cyc2.ts",
			Files: map[string]string{"/src/r107_cyc2.ts": genCyc},
		})
		lsp2HasCirc := false
		for _, d := range lsp2.Diagnostics {
			if d.Code == "r01-d-circular-heritage" {
				lsp2HasCirc = true
			}
		}
		if lsp2.Status != "ok" || !lsp2HasCirc {
			t.Fatalf("expected LSP r01-d-circular-heritage for generic cycle, got %+v", lsp2)
		}
		rCross := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/a.ts",
			Files: []inputFile{
				{Path: "/src/a.ts", Content: `import { GB } from "./b"; export class GA<T> extends GB<T> { a!: T; }`},
				{Path: "/src/b.ts", Content: `import { GA } from "./a"; export class GB<T> extends GA<T> { b!: T; }`},
			},
		})
		if rCross.Status != "error" || !hasDiagCode(rCross.Diagnostics, "r01-d-circular-heritage") {
			t.Fatalf("expected r01-d-circular-heritage for cross-module uninstantiated generic cycle, got status=%s diags=%+v", rCross.Status, rCross.Diagnostics)
		}
		arrMutCyc := strings.Join([]string{
			`export class GA<T> extends GB<Array<T>> { a!: T; }`,
			`export class GB<U> extends GA<U> { b!: U; }`,
			`export function mk(x: GA<i32>): i32 { return x.a; }`,
		}, "\n")
		rArrMut := compileHirTest(t, inputFile{Path: "/src/r109_arr_mut.ts", Content: arrMutCyc})
		if rArrMut.Status != "error" || !hasDiagCode(rArrMut.Diagnostics, "r01-d-circular-heritage") {
			t.Fatalf("expected r01-d-circular-heritage for array-transforming generic cycle, got status=%s diags=%+v", rArrMut.Status, rArrMut.Diagnostics)
		}
		lspArrMut := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r109_arr_mut.ts",
			Files: map[string]string{"/src/r109_arr_mut.ts": arrMutCyc},
		})
		sawArrMutCirc := false
		for _, d := range lspArrMut.Diagnostics {
			if d.Code == "r01-d-circular-heritage" {
				sawArrMutCirc = true
			}
		}
		if lspArrMut.Status != "ok" || !sawArrMutCirc {
			t.Fatalf("expected LSP r01-d-circular-heritage for array-transforming generic cycle, got %+v", lspArrMut)
		}
		arrSelfCyc := strings.Join([]string{
			`export class GSelfArr<T> extends GSelfArr<Array<T>> { a!: T; }`,
			`export function mk(x: GSelfArr<i32>): void {}`,
		}, "\n")
		rArrSelf := compileHirTest(t, inputFile{Path: "/src/r109_arr_self.ts", Content: arrSelfCyc})
		if rArrSelf.Status != "error" || !hasDiagCode(rArrSelf.Diagnostics, "r01-d-circular-heritage") {
			t.Fatalf("expected r01-d-circular-heritage for array-transforming generic self-cycle, got status=%s diags=%+v", rArrSelf.Status, rArrSelf.Diagnostics)
		}
		// R110 regressions: LSP diagnostics/hover on GSelfArr, two-step Array<Array<T>>, and non-cyclic Array^30 must complete promptly.
		lspSelf := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r109_arr_self.ts",
			Files: map[string]string{"/src/r109_arr_self.ts": arrSelfCyc},
		})
		sawSelfCirc := false
		for _, d := range lspSelf.Diagnostics {
			if d.Code == "r01-d-circular-heritage" {
				sawSelfCirc = true
			}
		}
		if lspSelf.Status != "ok" || !sawSelfCirc {
			t.Fatalf("expected LSP diagnostics r01-d-circular-heritage on GSelfArr, got %+v", lspSelf)
		}
		lspSelfHov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r109_arr_self.ts", Line: 1, Character: 20,
			Files: map[string]string{"/src/r109_arr_self.ts": arrSelfCyc},
		})
		if lspSelfHov.Status != "ok" {
			t.Fatalf("expected LSP hover on GSelfArr to finish cleanly, got %+v", lspSelfHov)
		}
		arr2Step := strings.Join([]string{
			`export class GA<T> extends GB<Array<Array<T>>> { a!: T; }`,
			`export class GB<U> extends GA<U> { b!: U; }`,
			`export function mk(x: GA<i32>): i32 { return x.a; }`,
		}, "\n")
		lsp2Step := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r110_arr2.ts",
			Files: map[string]string{"/src/r110_arr2.ts": arr2Step},
		})
		saw2StepCirc := false
		for _, d := range lsp2Step.Diagnostics {
			if d.Code == "r01-d-circular-heritage" {
				saw2StepCirc = true
			}
		}
		if lsp2Step.Status != "ok" || !saw2StepCirc {
			t.Fatalf("expected LSP r01-d-circular-heritage on 2-step Array<Array<T>> cycle, got %+v", lsp2Step)
		}
		arr30 := strings.Repeat("Array<", 30) + "i32" + strings.Repeat(">", 30)
		arr29 := strings.Repeat("Array<", 29) + "i32" + strings.Repeat(">", 29)
		deepMismatch := fmt.Sprintf("export class B1 { x!: %s; }\nexport class D1 extends B1 { x!: %s; }\n", arr30, arr29)
		lspDeep := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r110_deep.ts",
			Files: map[string]string{"/src/r110_deep.ts": deepMismatch},
		})
		if lspDeep.Status != "ok" {
			t.Fatalf("expected LSP diagnostics on deep Array^30 vs Array^29 mismatch to finish promptly, got %+v", lspDeep)
		}
	})

	// 2. High-2: Conditional parameter defaults with undefined branch & parameter reassignment to undefined compile cleanly.
	t.Run("conditional_param_defaults_and_undef_reassignment", func(t *testing.T) {
		src := strings.Join([]string{
			`export function condObj(b: bool, x: { a: i32 } | undefined = b ? { a: 10 } : undefined): i32 { return x === undefined ? 0 : x.a; }`,
			`export function condArr(b: bool, x: i32[] | undefined = b ? [10] : undefined): u32 { return x === undefined ? (0 as u32) : x.length; }`,
			`export function condLit1(b: bool, x: i32 | undefined = b ? 1 : undefined): i32 { return x === undefined ? 0 : x; }`,
			`export function reassignParam(x: i32 | undefined = 10): i32 { x = undefined; return x === undefined ? 0 : x; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r107_pdef.ts", Content: src}); r.Status != "ok" {
			t.Fatalf("expected conditional defaults & param reassignment to undefined ok, got %+v", r.Diagnostics)
		}
	})

	// 3. High-3: Non-recursive deep return combining an unannotated helper must NOT falsely widen to unknown.
	t.Run("non_recursive_deep_return_not_falsely_widened", func(t *testing.T) {
		src := strings.Join([]string{
			`export function helperUnannot() { return "hi"; }`,
			`export function fDepth(b: bool) {`,
			`  if (b) return [[[[[[[[[1]]]]]]]]];`,
			`  return [[[[[[[[[helperUnannot()]]]]]]]]];`,
			`}`,
			`export function useDepth(b: bool): i32 | string {`,
			`  return fDepth(b)[0][0][0][0][0][0][0][0][0];`,
			`}`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r107_depth.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected non-recursive deep return to compile ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			if fn.Name == "fDepth" && fn.ReturnType == "unknown" {
				t.Fatalf("fDepth was falsely widened to unknown")
			}
		}
		lsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r107_depth.ts",
			Files: map[string]string{"/src/r107_depth.ts": src},
		})
		if lsp.Signatures["fDepth"] == "(bool)=>unknown" {
			t.Fatalf("LSP signature for fDepth falsely widened to unknown: %+v", lsp.Signatures)
		}
	})

	// 4. High-4: Conditional numeric literal arm coercion matches between HIR lowering and LSP hover
	//    for nullish scalar unions (`u8 | undefined`) and non-scalar unions (`u8 | string`).
	t.Run("conditional_numeric_literal_arm_hir_lsp_parity", func(t *testing.T) {
		src := strings.Join([]string{
			`export function c1(b: bool, x: u8 | undefined) { const w = b ? x : 10; return w; }`,
			`export function c2(b: bool, x: u8 | string) { const w = b ? x : 10; return w; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r107_cond_parity.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected c1/c2 to compile ok, got %+v", r.Diagnostics)
		}
		fnRets := map[string]string{}
		for _, fn := range r.Program.Functions {
			fnRets[fn.Name] = fn.ReturnType
		}
		if fnRets["c1"] != "u8|undefined" {
			t.Fatalf("expected c1 HIR return type 'u8|undefined', got %q", fnRets["c1"])
		}
		if fnRets["c2"] != "i32|string|u8" {
			t.Fatalf("expected c2 HIR return type 'i32|string|u8', got %q", fnRets["c2"])
		}
		hov1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r107_cond_parity.ts", Line: 0, Character: 55,
			Files: map[string]string{"/src/r107_cond_parity.ts": src},
		})
		if hov1.Hover == nil || !strings.Contains(hov1.Hover.Contents, "w: u8 | undefined") {
			t.Fatalf("expected c1 hover 'w: u8 | undefined', got %+v", hov1.Hover)
		}
		hov2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r107_cond_parity.ts", Line: 1, Character: 52,
			Files: map[string]string{"/src/r107_cond_parity.ts": src},
		})
		if hov2.Hover == nil || !strings.Contains(hov2.Hover.Contents, "i32 | string | u8") {
			t.Fatalf("expected c2 hover 'i32 | string | u8', got %+v", hov2.Hover)
		}
	})
}
