// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 85-88).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview85AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Direct decimal/scientific literal rounding to f16/f32/f64 without intermediate f64 double-rounding.
	t.Run("direct_float_literal_rounding_no_f64_double_rounding", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type IsF16<T> = T extends f16 ? f16 : string;`,
			`type IsF32<T> = T extends f32 ? f32 : string;`,
			`export function f16Cond(x: IsF16<65519.99999999999999>): f16 { return x; }`,
			`export function f16Ret(): f16 { return 65519.99999999999999; }`,
			`export function f16NegRet(): f16 { return -65519.99999999999999; }`,
			`export function f16OverCond(x: IsF16<65520>): string { return x; }`,
			`export function f32Cond(x: IsF32<3.4028235677973366e+38>): f32 { return x; }`,
			`export function f32Ret(): f32 { return 3.4028235677973366e+38; }`,
			`export function f32OverCond(x: IsF32<3.4028235677973367e+38>): string { return x; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r85_h1_ok.ts", Content: okSrc})
		if r.Status != "ok" {
			t.Fatalf("expected direct f16/f32 rounding literals to pass, got %+v", r.Diagnostics)
		}
		if p := findHirFn(t, r.Program, "f16Cond").Params[0].Type; p != "f16" {
			t.Fatalf("expected IsF16<65519.99999999999999>=='f16', got %q", p)
		}
		if p := findHirFn(t, r.Program, "f32Cond").Params[0].Type; p != "f32" {
			t.Fatalf("expected IsF32<3.4028235677973366e+38>=='f32', got %q", p)
		}
		if p := findHirFn(t, r.Program, "f32OverCond").Params[0].Type; p != "string" {
			t.Fatalf("expected IsF32<3.4028235677973367e+38>=='string', got %q", p)
		}
		badF32 := `export function bad(): f32 { return 3.4028235677973367e+38; }`
		rb := compileHirTest(t, inputFile{Path: "/src/r85_h1_bad.ts", Content: badF32})
		if rb.Status != "error" {
			t.Fatalf("expected f32 overflow literal to fail, got ok")
		}
		hasOv := false
		for _, d := range rb.Diagnostics {
			if d.Code == "r01-d-float-overflow" {
				hasOv = true
			}
		}
		if !hasOv {
			t.Fatalf("expected r01-d-float-overflow for f32 overflow, got %+v", rb.Diagnostics)
		}
	})

	// 2. HIGH-2: Non-distributive composite/tuple/object conditional types retain exact numeric literal tags.
	t.Run("non_distributive_tuple_and_object_conditional_types", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type CheckI8<T> = [T] extends [i8] ? i8 : string;`,
			`type CheckI64<T> = [T] extends [i64] ? i64 : string;`,
			`type CheckObj<T> = { a: T } extends { a: i64 } ? i64 : string;`,
			`type Big = 9223372036854775807;`,
			`enum E { A = 1, B = 2 }`,
			`export function t1(x: CheckI8<127>): i8 { return x; }`,
			`export function t2(x: CheckI8<128>): string { return x; }`,
			`export function t3(x: CheckI8<127 | 128>): string { return x; }`,
			`export function t4(x: CheckI64<9223372036854775807>): i64 { return x; }`,
			`export function t5(x: CheckI64<9223372036854775808>): string { return x; }`,
			`export function t6(x: CheckI64<Big>): i64 { return x; }`,
			`export function t7(x: CheckObj<Big>): i64 { return x; }`,
			`export function t8(x: CheckI8<E>): string { return x; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r85_h2_ok.ts", Content: okSrc})
		if r.Status != "ok" {
			t.Fatalf("expected non-distributive tuple/object conditional types to pass, got %+v", r.Diagnostics)
		}
		want := map[string]string{
			"t1": "i8", "t2": "string", "t3": "string", "t4": "i64",
			"t5": "string", "t6": "i64", "t7": "i64", "t8": "string",
		}
		for fnName, w := range want {
			if got := findHirFn(t, r.Program, fnName).Params[0].Type; got != w {
				t.Fatalf("expected %s param=%q, got %q", fnName, w, got)
			}
		}
	})

	// 3. HIGH-3: Pre-super() this-closure escapes (prop_set, elem_set, push, opt_call, for_of, global) + try/return/finally control.
	t.Run("derived_ctor_pre_super_escapes_and_try_return_finally", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"prop_set_closure", `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const o: { f: () => i32 } = { f: () => 0 }; o.f = () => this.b; o.f(); super(); } }`},
			{"elem_set_closure", `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const a: (() => i32)[] = [() => 0]; a[0] = () => this.b; a[0](); super(); } }`},
			{"arr_push_closure", `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const a: (() => i32)[] = []; a.push(() => this.b); a[0](); super(); } }`},
			{"opt_call_closure", `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const f: (() => i32) | undefined = () => this.b; f?.(); super(); } }`},
			{"for_of_closure", `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { for (const f of [() => this.b]) { f(); } super(); } }`},
			{"global_store_before_super", `let g: () => i32 = () => 0; class Base { constructor() { g(); } } class Sub extends Base { b: i32 = 1; constructor() { g = () => this.b; super(); } }`},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected r01-ctor-super error, got ok", tc.name)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-ctor-super" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: expected r01-ctor-super, got %+v", tc.name, r.Diagnostics)
			}
		}
		// Positive control: try { return; } finally { super(); } MUST succeed!
		okFin := `class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { try { return; } finally { super(); } } }`
		if r := compileHirTest(t, inputFile{Path: "/src/r85_try_ret_fin.ts", Content: okFin}); r.Status != "ok" {
			t.Fatalf("expected try { return; } finally { super(); } to succeed, got %+v", r.Diagnostics)
		}
	})

	// 4. HIGH-4: Readonly/DeepReadonly immutability closes self-capturing object literals & structural-intermediate subclass casts.
	t.Run("readonly_self_capturing_objlit_and_structural_intermediate_cast", func(t *testing.T) {
		badSelf := `interface I { x: i32; inc(): void; } export function bad(): void { const o: I = { x: 0 as i32, inc: (): void => { o.x = o.x + 1; } }; const r: Readonly<I> = o; r.inc(); }`
		if r := compileHirTest(t, inputFile{Path: "/src/r85_h4a.ts", Content: badSelf}); r.Status != "error" {
			t.Fatalf("expected self-capturing object literal mutation via Readonly<I> to fail, got ok")
		}
		badMid := `class Base { readonly x: i32 = 1; } class Sub extends Base { arr: i32[] = [1]; mut(): void { this.arr.push(2); } } export function bad(b: Readonly<Base>): void { const m: { readonly x: i32 } = b; (m as Sub).mut(); }`
		if r := compileHirTest(t, inputFile{Path: "/src/r85_h4b.ts", Content: badMid}); r.Status != "error" {
			t.Fatalf("expected Readonly<Base> -> { readonly x: i32 } -> (m as Sub).mut() to fail, got ok")
		}
	})

	// 5. MEDIUM-5: Namespace-imported and aliased prohibited globals are rejected.
	t.Run("prohibit_namespace_imported_and_aliased_reflect_proxy_eval_function", func(t *testing.T) {
		envDts := `export declare const Reflect: { get(t: object, k: string): unknown }; export declare const Proxy: { revocable(t: object, h: object): unknown };`
		rNs := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: envDts},
			inputFile{Path: "/src/main.ts", Content: `import * as E from "./env"; export function f(o: { a: i32 }): unknown { return E.Reflect.get(o, "a"); }`},
		)
		if rNs.Status != "error" {
			t.Fatalf("expected E.Reflect.get via namespace import to fail, got ok")
		}
		rAlias := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: envDts},
			inputFile{Path: "/src/main.ts", Content: `import { Reflect as R } from "./env"; export function f(o: { a: i32 }): unknown { return R.get(o, "a"); }`},
		)
		if rAlias.Status != "error" {
			t.Fatalf("expected aliased import { Reflect as R } to fail, got ok")
		}
	})

	// 6. MEDIUM-6: CLI vs LSP diagnostic code parity for default params, object-lit props, 1e400, and pre-super super.foo().
	t.Run("cli_vs_lsp_diagnostic_code_parity", func(t *testing.T) {
		parityCases := []struct {
			name string
			src  string
			want string
		}{
			{"obj_prop_i64_over", `export function f(): i64 { const o: { a: i64 } = { a: 9223372036854775808 }; return o.a; }`, "r01-d-integer-range"},
			{"def_param_i64_over", `export function f(a: i64 = 9223372036854775808): i64 { return a; }`, "r01-d-integer-range"},
			{"def_param_f16_over", `export function f(a: f16 = 65520): f16 { return a; }`, "r01-d-float-overflow"},
			{"obj_prop_f16_1e400", `export function f(): f16 { const o: { a: f16 } = { a: 1e400 }; return o.a; }`, "r01-d-float-overflow"},
			{"pre_super_super_method", `class B { foo(): void {} } class S extends B { constructor() { super.foo(); super(); } }`, "r01-ctor-super"},
		}
		for _, tc := range parityCases {
			hirR := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			lspR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: "/src/" + tc.name + ".ts",
				Files: map[string]string{"/src/" + tc.name + ".ts": tc.src},
			})
			hirCodes := map[string]bool{}
			for _, d := range hirR.Diagnostics {
				hirCodes[d.Code] = true
			}
			lspCodes := map[string]bool{}
			for _, d := range lspR.Diagnostics {
				lspCodes[d.Code] = true
			}
			if !hirCodes[tc.want] || !lspCodes[tc.want] {
				t.Fatalf("%s: expected code %q in both CLI (%v) and LSP (%v)", tc.name, tc.want, hirCodes, lspCodes)
			}
			for c := range hirCodes {
				if !lspCodes[c] {
					t.Fatalf("%s: CLI/LSP code set mismatch: CLI=%v LSP=%v", tc.name, hirCodes, lspCodes)
				}
			}
			for c := range lspCodes {
				if !hirCodes[c] {
					t.Fatalf("%s: CLI/LSP code set mismatch: CLI=%v LSP=%v", tc.name, hirCodes, lspCodes)
				}
			}
		}
	})

	// 7. MEDIUM-7: Mixed-scalar binary inference & LSP hover / signatureHelp / signatures parity (`unknown`, never `f64`/`i8`/`i32`).
	t.Run("mixed_scalar_lsp_hover_sighelp_and_signatures_parity", func(t *testing.T) {
		cases := []struct {
			name     string
			src      string
			fnName   string
			wantSig  string
			rCol     int
			fCol     int
			callLine int
			callCol  int
		}{
			{
				name: "int_plus_float_lit",
				src:  "export function f() { const r = 1 + 2.0; return r; }\nexport function u() { f( ); }\n",
				fnName: "f", wantSig: "()=>unknown", rCol: 28, fCol: 16, callLine: 1, callCol: 24,
			},
			{
				name: "i8_plus_float_lit",
				src:  "export function f(a: i8) { const r = a + 2.0; return r; }\nexport function u(a: i8) { f(a); }\n",
				fnName: "f", wantSig: "(i8)=>unknown", rCol: 33, fCol: 16, callLine: 1, callCol: 29,
			},
			{
				name: "float_lit_plus_i8",
				src:  "export function g(a: i8) { const r = 1.5 + a; return r; }\nexport function u(a: i8) { g(a); }\n",
				fnName: "g", wantSig: "(i8)=>unknown", rCol: 33, fCol: 16, callLine: 1, callCol: 29,
			},
			{
				name: "nested_mixed_plus_int",
				src:  "export function f() { const r = (1 + 2.0) + 3; return r; }\nexport function u() { f( ); }\n",
				fnName: "f", wantSig: "()=>unknown", rCol: 28, fCol: 16, callLine: 1, callCol: 24,
			},
		}
		for _, tc := range cases {
			p := "/src/r85_m7_" + tc.name + ".ts"
			diagR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: p, Files: map[string]string{p: tc.src},
			})
			if diagR.Signatures[tc.fnName] != tc.wantSig {
				t.Fatalf("%s: expected signature %q, got %q", tc.name, tc.wantSig, diagR.Signatures[tc.fnName])
			}
			hovR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: p, Line: 0, Character: tc.rCol, Files: map[string]string{p: tc.src},
			})
			if hovR.Hover == nil || !strings.Contains(hovR.Hover.Contents, "unknown") {
				t.Fatalf("%s: expected hover(r) to report unknown, got %+v", tc.name, hovR.Hover)
			}
			hovF := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: p, Line: 0, Character: tc.fCol, Files: map[string]string{p: tc.src},
			})
			if hovF.Hover == nil || !strings.Contains(hovF.Hover.Contents, "=> unknown") {
				t.Fatalf("%s: expected hover(%s) to report '=> unknown', got %+v", tc.name, tc.fnName, hovF.Hover)
			}
			sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "signatureHelp", File: p, Line: tc.callLine, Character: tc.callCol, Files: map[string]string{p: tc.src},
			})
			if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 || !strings.Contains(sh.SignatureHelp.Signatures[0].Label, ": unknown") {
				t.Fatalf("%s: expected signatureHelp to report ': unknown', got %+v", tc.name, sh.SignatureHelp)
			}
		}
	})
}

func TestTsfgReview86AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Pre-super() this-closure escapes via constructor parameters, external/global aliases, and throw statements.
	t.Run("derived_ctor_pre_super_param_alias_and_throw_escapes", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				"param_array_push",
				`class Base { a: i32 = 1; } export class D extends Base { b: i32 = 2; constructor(arr: (() => i32)[], cb: () => i32) { arr.push(() => this.b); cb(); super(); } }`,
			},
			{
				"param_elem_set",
				`class Base { a: i32 = 1; } export class D extends Base { b: i32 = 2; constructor(arr: (() => i32)[]) { arr[0] = () => this.b; super(); } }`,
			},
			{
				"param_prop_set",
				`class Box { f: () => i32 = () => 0; } class Base { a: i32 = 1; } export class D extends Base { b: i32 = 2; constructor(box: Box) { box.f = () => this.b; super(); } }`,
			},
			{
				"param_map_set",
				`class Base { a: i32 = 1; } export class D extends Base { b: i32 = 2; constructor(m: Map<string, () => i32>) { m.set("x", () => this.b); super(); } }`,
			},
			{
				"param_set_add",
				`class Base { a: i32 = 1; } export class D extends Base { b: i32 = 2; constructor(s: Set<() => i32>) { s.add(() => this.b); super(); } }`,
			},
			{
				"local_alias_to_global_box",
				`class Box { f: () => i32 = () => 0; } const gbox = new Box(); class Base {} export class D extends Base { b: i32 = 2; constructor() { const alias = gbox; alias.f = () => this.b; super(); } }`,
			},
			{
				"local_alias_to_global_arr",
				`const garr: (() => i32)[] = []; class Base {} export class D extends Base { b: i32 = 2; constructor() { const a = garr; a.push(() => this.b); super(); } }`,
			},
			{
				"fresh_local_escaped_via_alias_then_pushed",
				`function sink(x: (() => i32)[]): void {} class Base {} export class D extends Base { b: i32 = 2; constructor() { const a: (() => i32)[] = []; const b = a; sink(b); a.push(() => this.b); super(); } }`,
			},
			{
				"throw_closure_caught_before_super",
				`class Base {} export class D extends Base { b: i32 = 2; constructor() { try { throw () => this.b; } catch (e) { super(); } } }`,
			},
			{
				"throw_closure_finally_super",
				`class Base {} export class D extends Base { b: i32 = 2; constructor() { try { throw () => this.b; } finally { super(); } } }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected r01-ctor-super error, got ok", tc.name)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-ctor-super" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: expected r01-ctor-super, got %+v", tc.name, r.Diagnostics)
			}
		}
		// Control: pushing into a parameter array AFTER super() is valid!
		okAfter := `class Base {} export class D extends Base { b: i32 = 2; constructor(arr: (() => i32)[]) { super(); arr.push(() => this.b); } }`
		if r := compileHirTest(t, inputFile{Path: "/src/r86_c1_ok.ts", Content: okAfter}); r.Status != "ok" {
			t.Fatalf("expected post-super param push to pass, got %+v", r.Diagnostics)
		}
	})

	// 2. HIGH-2: Conditional-type parity across mixed literal unions, nested aliases, generic object aliases, and Array<5>.
	t.Run("conditional_type_parity_mixed_union_aliases_and_arrays", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type IsI8<T> = [T] extends [i8] ? i32 : f64;`,
			`type DistI8<T> = T extends i8 ? i32 : f64;`,
			`type Five = 5;`,
			`type TupFive = [Five];`,
			`type Obj<T> = { a: T };`,
			`export function fMix(): IsI8<i8 | 5> { return 1; }`,
			`export function fMixBad(): IsI8<i8 | 128> { return 1.5; }`,
			`export function fDistMix(): DistI8<i8 | 5> { return 1; }`,
			`export function fTupAlias(): (TupFive extends [i8] ? i32 : f64) { return 1; }`,
			`export function fObjAlias(): (Obj<9223372036854775807> extends { a: i64 } ? i32 : f64) { return 1; }`,
			`export function fArrLit(): (Array<5> extends Array<i8> ? i32 : f64) { return 1; }`,
			`export function fRoObj(): (Readonly<Obj<9223372036854775807>> extends Readonly<{ a: i64 }> ? i32 : f64) { return 1; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r86_h2_ok.ts", Content: okSrc})
		if r.Status != "ok" {
			t.Fatalf("expected mixed-union/alias/Array conditional types to pass, got %+v", r.Diagnostics)
		}
		wantRet := map[string]string{
			"fMix":      "i32",
			"fMixBad":   "f64",
			"fDistMix":  "i32",
			"fTupAlias": "i32",
			"fObjAlias": "i32",
			"fArrLit":   "i32",
			"fRoObj":    "i32",
		}
		for fnName, w := range wantRet {
			if got := findHirFn(t, r.Program, fnName).ReturnType; got != w {
				t.Fatalf("expected %s ReturnType=%q, got %q", fnName, w, got)
			}
		}
		// Verify LSP signatures match HIR return types exactly!
		lspR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r86_h2_ok.ts",
			Files: map[string]string{"/src/r86_h2_ok.ts": okSrc},
		})
		for fnName, w := range wantRet {
			if got := lspR.Signatures[fnName]; got != "()=>"+w {
				t.Fatalf("expected LSP signature %s='()=>%s', got %q", fnName, w, got)
			}
		}
	})

	// 3. HIGH-3: Readonly<> self-capturing object literal inside ternary/logical/nullish initializer is rejected.
	t.Run("readonly_self_capture_ternary_and_logical_initializer", func(t *testing.T) {
		badTern := strings.Join([]string{
			`interface I { x: i32; inc: () => void; }`,
			`export function f(flag: bool): i32 {`,
			`  const o: I = flag ? { x: 0, inc: () => { o.x = o.x + 1; } } : { x: 1, inc: () => {} };`,
			`  const r: Readonly<I> = o;`,
			`  r.inc();`,
			`  return o.x;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r86_h3_tern.ts", Content: badTern}); r.Status != "error" {
			t.Fatalf("expected ternary self-capturing Readonly<I> mutation to fail, got ok")
		}
		lspR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r86_h3_tern.ts",
			Files: map[string]string{"/src/r86_h3_tern.ts": badTern},
		})
		if len(lspR.Diagnostics) == 0 {
			t.Fatalf("expected LSP diagnostic for ternary self-capturing Readonly<I>, got none")
		}
	})

	// 4. HIGH-4: Prohibited globals exported/re-exported via .d.ts or .ts (default export, aliased re-export, element access) are rejected in CLI & LSP.
	t.Run("prohibit_dts_and_ts_default_and_aliased_reexports", func(t *testing.T) {
		cases := []struct {
			name  string
			files []inputFile
		}{
			{
				"dts_default_export_reflect",
				[]inputFile{
					{Path: "/src/env2.d.ts", Content: `declare const Reflect: { get(t: object, k: string): i32 }; export default Reflect;`},
					{Path: "/src/main.ts", Content: `import R from "./env2"; export function f(): i32 { return R.get({}, "a"); }`},
				},
			},
			{
				"dts_aliased_reexport_reflect",
				[]inputFile{
					{Path: "/src/re.d.ts", Content: `declare const Reflect: { get(t: object, k: string): i32 }; export { Reflect as R };`},
					{Path: "/src/main.ts", Content: `import { R } from "./re"; export function f(): i32 { return R.get({}, "a"); }`},
				},
			},
			{
				"dts_ns_elem_access_reexport_reflect",
				[]inputFile{
					{Path: "/src/re.d.ts", Content: `declare const Reflect: { get(t: object, k: string): i32 }; export { Reflect as R };`},
					{Path: "/src/main.ts", Content: `import * as E from "./re"; export function f(): i32 { return E["R"].get({}, "a"); }`},
				},
			},
			{
				"ts_default_export_reflect_lsp_consumer",
				[]inputFile{
					{Path: "/src/stub.d.ts", Content: `declare const Reflect: { get(t: object, k: string): i32 };`},
					{Path: "/src/env2.ts", Content: `export default Reflect;`},
					{Path: "/src/main.ts", Content: `import R from "./env2"; export function f(): i32 { return R.get({}, "a"); }`},
				},
			},
		}
		for _, tc := range cases {
			r := compileHirTest(t, tc.files...)
			if r.Status != "error" {
				t.Fatalf("%s: expected error in CLI, got ok", tc.name)
			}
			fileMap := map[string]string{}
			for _, f := range tc.files {
				fileMap[f.Path] = f.Content
			}
			lspR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: "/src/main.ts", Files: fileMap,
			})
			hasRef := false
			for _, d := range lspR.Diagnostics {
				if d.Code == "r01-forbid-reflect" {
					hasRef = true
				}
			}
			if !hasRef {
				t.Fatalf("%s: expected r01-forbid-reflect on /src/main.ts in LSP, got %+v", tc.name, lspR.Diagnostics)
			}
		}
	})

	// 5. HIGH-5: diagCount() prevents cross-function / cross-file r01-span-escape suppression and spurious union binary errors.
	t.Run("diagcount_span_escape_cross_file_and_binary_union_clean_diag", func(t *testing.T) {
		libSrc := `export function callerLib(): void { let g: ((x: i32) => ReadSpan<i32>) | undefined = undefined; }`
		mainSrc := `import { callerLib } from "./a_lib"; export function callerMain(): void { callerLib(); let h: ((x: i32) => ReadSpan<i32>) | undefined = undefined; }`
		lspR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/a_lib.ts": libSrc, "/src/main.ts": mainSrc},
		})
		hasSpanErr := false
		for _, d := range lspR.Diagnostics {
			if d.Code == "r01-span-escape" {
				hasSpanErr = true
			}
		}
		if !hasSpanErr {
			t.Fatalf("expected r01-span-escape on /src/main.ts even after a_lib.ts already hit same fn type, got %+v", lspR.Diagnostics)
		}

		unionSrc := `export function g(a: i8 | i16, b: f32): void { const r = a + b; }`
		ru := compileHirTest(t, inputFile{Path: "/src/r86_union.ts", Content: unionSrc})
		if ru.Status != "error" {
			t.Fatalf("expected mixed union binary error, got ok")
		}
		for _, d := range ru.Diagnostics {
			if strings.Contains(d.Message, "cannot implicitly convert") {
				t.Fatalf("unexpected spurious implicit conversion diagnostic alongside binary scalar mismatch: %+v", ru.Diagnostics)
			}
		}
	})

	// 6. MEDIUM-6: Invalid bool arithmetic & invalid shift count infer unknown across hover/sigHelp/signatures, and CLI/LSP preserve root-cause diags.
	t.Run("invalid_bool_and_shift_lsp_parity_and_cli_lsp_root_cause_diags", func(t *testing.T) {
		srcBool := "export function retBoolMix() { const r5 = 1 + true; return r5; }\nexport function u() { retBoolMix( ); }\n"
		pBool := "/src/r86_m6_bool.ts"
		dBool := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: pBool, Files: map[string]string{pBool: srcBool},
		})
		if dBool.Signatures["retBoolMix"] != "()=>unknown" {
			t.Fatalf("expected retBoolMix signature '()=>unknown', got %q", dBool.Signatures["retBoolMix"])
		}
		hR5 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: pBool, Line: 0, Character: 37, Files: map[string]string{pBool: srcBool},
		})
		if hR5.Hover == nil || !strings.Contains(hR5.Hover.Contents, "unknown") {
			t.Fatalf("expected hover(r5) unknown, got %+v", hR5.Hover)
		}
		hFB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: pBool, Line: 0, Character: 16, Files: map[string]string{pBool: srcBool},
		})
		if hFB.Hover == nil || !strings.Contains(hFB.Hover.Contents, "=> unknown") {
			t.Fatalf("expected hover(retBoolMix) '=> unknown', got %+v", hFB.Hover)
		}

		srcShift := "export function retShiftBad(x: i8) { const r6 = 1 << x; return r6; }\nexport function u(x: i8) { retShiftBad(x); }\n"
		pShift := "/src/r86_m6_shift.ts"
		dShift := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: pShift, Files: map[string]string{pShift: srcShift},
		})
		if dShift.Signatures["retShiftBad"] != "(i8)=>unknown" {
			t.Fatalf("expected retShiftBad signature '(i8)=>unknown', got %q", dShift.Signatures["retShiftBad"])
		}
		hR6 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: pShift, Line: 0, Character: 43, Files: map[string]string{pShift: srcShift},
		})
		if hR6.Hover == nil || !strings.Contains(hR6.Hover.Contents, "unknown") {
			t.Fatalf("expected hover(r6) unknown, got %+v", hR6.Hover)
		}
		hFS := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: pShift, Line: 0, Character: 16, Files: map[string]string{pShift: srcShift},
		})
		if hFS.Hover == nil || !strings.Contains(hFS.Hover.Contents, "=> unknown") {
			t.Fatalf("expected hover(retShiftBad) '=> unknown', got %+v", hFS.Hover)
		}

		// CLI & LSP must BOTH preserve the root-cause `'cannot mix distinct fixed-width numeric types'` message on `return 1 + 2.0`.
		ctxBadSrc := `export function retCtxBad(): i32 { return 1 + 2.0; }`
		cliCtx := compileHirTest(t, inputFile{Path: "/src/r86_ctx.ts", Content: ctxBadSrc})
		lspCtx := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r86_ctx.ts", Files: map[string]string{"/src/r86_ctx.ts": ctxBadSrc},
		})
		cliHasMix, lspHasMix := false, false
		for _, d := range cliCtx.Diagnostics {
			if strings.Contains(d.Message, "cannot mix distinct fixed-width numeric types") {
				cliHasMix = true
			}
		}
		for _, d := range lspCtx.Diagnostics {
			if strings.Contains(d.Message, "cannot mix distinct fixed-width numeric types") {
				lspHasMix = true
			}
		}
		if !cliHasMix || !lspHasMix {
			t.Fatalf("expected root-cause mixed-scalar diagnostic in both CLI (%v) and LSP (%v): cli=%+v lsp=%+v", cliHasMix, lspHasMix, cliCtx.Diagnostics, lspCtx.Diagnostics)
		}

		// Same-file upstream TS semantic error (`1 + true`) must NOT suppress HIR lowering diagnostics (`1 + 2.0`) in CLI!
		multiSrc := "export function f1() { return 1 + true; }\nexport function f2() { return 1 + 2.0; }\n"
		cliMulti := compileHirTest(t, inputFile{Path: "/src/r86_multi.ts", Content: multiSrc})
		lspMulti := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r86_multi.ts", Files: map[string]string{"/src/r86_multi.ts": multiSrc},
		})
		cliSawMix := false
		for _, d := range cliMulti.Diagnostics {
			if strings.Contains(d.Message, "cannot mix distinct fixed-width numeric types") {
				cliSawMix = true
			}
		}
		if !cliSawMix || len(cliMulti.Diagnostics) != len(lspMulti.Diagnostics) {
			t.Fatalf("expected CLI and LSP to report identical diagnostics on multi-error file: cli=%+v lsp=%+v", cliMulti.Diagnostics, lspMulti.Diagnostics)
		}
	})
}

func TestTsfgReview87AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	hasLspDiagCode := func(diags []tsfgLspDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	// 1. HIGH-1: Derived-constructor pre-super() this-closure bypasses (aliased containers, arr_op pop/slice, param defaults).
	t.Run("pre_super_alias_container_op_and_param_default", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "alias_push_elem_get_ext",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor(ext: Array<() => i32>) { const a: Array<() => i32> = []; const alias = a; alias.push(() => this.b); ext.push(a[0]); super(); } }`,
			},
			{
				name: "alias_push_global_store",
				src:  `let g: Array<() => i32> = []; class B {} export class D extends B { b: i32 = 2; constructor() { const a: Array<() => i32> = []; const alias = a; alias.push(() => this.b); g = a; super(); } }`,
			},
			{
				name: "alias_push_super_arg",
				src:  `class B { constructor(arr: Array<() => i32>) { arr[0](); } } export class D extends B { b: i32 = 2; constructor() { const a: Array<() => i32> = []; const alias = a; alias.push(() => this.b); super(a); } }`,
			},
			{
				name: "pop_invoke_pre_super",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor() { const a: Array<() => i32> = [() => this.b]; a.pop()!(); super(); } }`,
			},
			{
				name: "pop_escape_ext_pre_super",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor(ext: Array<() => i32>) { const a: Array<() => i32> = [() => this.b]; ext.push(a.pop()!); super(); } }`,
			},
			{
				name: "slice_invoke_pre_super",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor() { const a: Array<() => i32> = [() => this.b]; const b = a.slice(0); b[0](); super(); } }`,
			},
			{
				name: "param_default_this_closure_call",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor(fn: () => i32 = () => this.b) { fn(); super(); } }`,
			},
			{
				name: "param_default_array_push_not_fresh",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor(a: Array<() => i32> = []) { a.push(() => this.b); super(); } }`,
			},
			{
				name: "nested_alias_elem_mutate_escape",
				src:  `class B { constructor(arr: Array<() => i32>) { arr[0](); } } export class D extends B { b: i32 = 2; constructor() { const a: Array<() => i32> = []; const b = [a]; const aliasB = b; const x = aliasB[0]; x.push(() => this.b); super(a); } }`,
			},
			{
				name: "escape_via_elem_get_then_push",
				src:  `class B {} export class D extends B { b: i32 = 2; constructor(ext: Array<Array<() => i32>>) { const inner: Array<() => i32> = []; const a = [inner]; ext.push(a[0]); inner.push(() => this.b); super(); } }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r87_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-ctor-super") {
				t.Fatalf("%s: expected r01-ctor-super, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: local closure never invoked/escaped before super(), called only after super().
		okSrc := `class B {} export class D extends B { b: i32 = 2; constructor(fn: () => i32 = () => 1) { const a: Array<() => i32> = [() => this.b]; fn(); super(); a[0](); } }`
		if r := compileHirTest(t, inputFile{Path: "/src/r87_h1_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected valid post-super closure call to succeed, got %+v", r.Diagnostics)
		}
	})

	// 2. HIGH-2: Readonly<I> self-capturing object literal mutation bypasses (alias, late alias, prop_set, destructuring).
	t.Run("readonly_objlit_self_capture_alias_prop_destr", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "local_alias",
				src:  `interface I { x: i32; inc: () => void; } export function bad(): i32 { const o: I = { x: 0, inc: () => { p.x = p.x + 1; } }; const p = o; const r: Readonly<I> = p; r.inc(); return o.x; }`,
			},
			{
				name: "late_alias_assign",
				src:  `interface I { x: i32; inc: () => void; } export function bad(): i32 { let p: I | null = null; const o: I = { x: 0, inc: () => { if (p !== null) { p.x = p.x + 1; } } }; p = o; const r: Readonly<I> = o; r.inc(); return o.x; }`,
			},
			{
				name: "prop_set_holder",
				src:  `interface I { x: i32; inc: () => void; } class Holder { item!: I; } export function bad(): i32 { const h = new Holder(); h.item = { x: 0, inc: () => { h.item.x = h.item.x + 1; } }; const r: Readonly<I> = h.item; r.inc(); return h.item.x; }`,
			},
			{
				name: "tuple_destructuring",
				src:  `interface I { x: i32; inc: () => void; } export function bad(): i32 { const [o]: [I] = [{ x: 0, inc: () => { o.x = o.x + 1; } }]; const r: Readonly<I> = o; r.inc(); return o.x; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r87_h2_" + tc.name + ".ts", Content: tc.src})
			found := false
			for _, d := range r.Diagnostics {
				if strings.Contains(d.Message, "mutating") && strings.Contains(d.Message, "Readonly") {
					found = true
					break
				}
			}
			if r.Status != "error" || !found {
				t.Fatalf("%s: expected Readonly mutation error, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: pure closure on Readonly<I> passes.
		okSrc := `interface I { x: i32; get: () => i32; } export function ok(): i32 { const [o]: [I] = [{ x: 7, get: (): i32 => o.x }]; const r: Readonly<I> = o; return r.get(); }`
		if r := compileHirTest(t, inputFile{Path: "/src/r87_h2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected pure destructured object literal on Readonly<I> to succeed, got %+v", r.Diagnostics)
		}
	})

	// 3. HIGH-3: Conditional type alias cache isolation, mixed-union RHS literal preservation, and recursive union alias flattening.
	t.Run("conditional_cache_rhs_literal_and_nested_union_alias", func(t *testing.T) {
		cacheSrc := strings.Join([]string{
			`type IsI8<T> = [T] extends [i8] ? i32 : f64;`,
			`type Wrap<X> = IsI8<X | i8>;`,
			`export function f1(): Wrap<5> { return 1; }`,
			`export function f2(): Wrap<128> { return 1.5; }`,
		}, "\n")
		rCache := compileHirTest(t, inputFile{Path: "/src/r87_h3_cache.ts", Content: cacheSrc})
		if rCache.Status != "ok" {
			t.Fatalf("expected Wrap<5>->i32 and Wrap<128>->f64 without cache collision, got %+v", rCache.Diagnostics)
		}
		if findHirFn(t, rCache.Program, "f1").ReturnType != "i32" || findHirFn(t, rCache.Program, "f2").ReturnType != "f64" {
			t.Fatalf("unexpected Wrap return types: f1=%s f2=%s", findHirFn(t, rCache.Program, "f1").ReturnType, findHirFn(t, rCache.Program, "f2").ReturnType)
		}

		rhsSrc := `export function f(): (200 extends (i8 | 5) ? i32 : f64) { return 1.5; }`
		rRhs := compileHirTest(t, inputFile{Path: "/src/r87_h3_rhs.ts", Content: rhsSrc})
		if rRhs.Status != "ok" || findHirFn(t, rRhs.Program, "f").ReturnType != "f64" {
			t.Fatalf("expected 200 extends (i8 | 5) -> f64, got status=%s diags=%+v", rRhs.Status, rRhs.Diagnostics)
		}

		nestedSrc := strings.Join([]string{
			`type A = i8 | 128;`,
			`type B = A | i16;`,
			`type Dist<T> = T extends i8 ? i32 : f64;`,
			`export function f(x: Dist<B>): i32 | f64 { return x; }`,
			`export function use(): void { f(1); }`,
		}, "\n")
		rNested := compileHirTest(t, inputFile{Path: "/src/r87_h3_nested.ts", Content: nestedSrc})
		if rNested.Status != "ok" {
			t.Fatalf("expected nested union alias distribution to succeed, got %+v", rNested.Diagnostics)
		}
		fnNested := findHirFn(t, rNested.Program, "f")
		if len(fnNested.Params) != 1 || fnNested.Params[0].Type != "f64|i32" {
			t.Fatalf("expected Dist<B> == 'f64|i32', got %+v", fnNested.Params)
		}
	})

	// 4. HIGH-4: ReadonlyMap<K, V> span non-escape & escaping-callable checks (same-file & cross-file).
	t.Run("readonly_map_span_escape", func(t *testing.T) {
		r1 := compileHirTest(t, inputFile{
			Path:    "/src/r87_h4_direct.ts",
			Content: `export function bad(): void { let m: ReadonlyMap<string, ReadSpan<i32>> | undefined = undefined; }`,
		})
		if r1.Status != "error" || !hasDiagCode(r1.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape on ReadonlyMap<string, ReadSpan<i32>>, got status=%s diags=%+v", r1.Status, r1.Diagnostics)
		}
		r2 := compileHirTest(t, inputFile{
			Path:    "/src/r87_h4_fn.ts",
			Content: `export function bad(): void { let m: ReadonlyMap<string, () => ReadSpan<i32>> | undefined = undefined; }`,
		})
		if r2.Status != "error" || !hasDiagCode(r2.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape on ReadonlyMap<string, () => ReadSpan<i32>>, got status=%s diags=%+v", r2.Status, r2.Diagnostics)
		}
		r3 := compileHirTest(t,
			inputFile{Path: "/src/r87_h4_main.ts", Content: `import { make } from "./r87_h4_dep"; export function run(): void { const x = make(); }`},
			inputFile{Path: "/src/r87_h4_dep.ts", Content: `export type BadMap = ReadonlyMap<string, () => ReadSpan<i32>>; export function make(): BadMap | undefined { return undefined; }`},
		)
		if r3.Status != "error" || !hasDiagCode(r3.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected cross-file r01-span-escape on ReadonlyMap callable, got status=%s diags=%+v", r3.Status, r3.Diagnostics)
		}
	})

	// 5. HIGH-5: Prohibited dynamic `arguments` object rejected in CLI & LSP; property named `arguments` remains allowed.
	t.Run("forbid_dynamic_arguments", func(t *testing.T) {
		badSrc := `export function f(): unknown { return arguments; }`
		rCli := compileHirTest(t, inputFile{Path: "/src/r87_h5_bad.ts", Content: badSrc})
		if rCli.Status != "error" || !hasDiagCode(rCli.Diagnostics, "r01-forbid-arguments") {
			t.Fatalf("expected CLI r01-forbid-arguments, got status=%s diags=%+v", rCli.Status, rCli.Diagnostics)
		}
		rLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r87_h5_bad.ts", Files: map[string]string{"/src/r87_h5_bad.ts": badSrc},
		})
		if !hasLspDiagCode(rLsp.Diagnostics, "r01-forbid-arguments") {
			t.Fatalf("expected LSP r01-forbid-arguments, got %+v", rLsp.Diagnostics)
		}
		okSrc := `export function ok(o: { arguments: i32 }): i32 { return o.arguments; }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r87_h5_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected property named 'arguments' to be allowed, got %+v", rOk.Diagnostics)
		}
	})

	// 6. MEDIUM-1: CLI vs LSP diagnostic parity when a prohibition coexists with scalar and borrow diagnostics.
	t.Run("cli_lsp_parity_with_prohibition", func(t *testing.T) {
		src := strings.Join([]string{
			`declare const Proxy: unknown;`,
			`export function a(): unknown { return Proxy; }`,
			`export function b(): i32 { return 1.5; }`,
			`export function c(): i32 { const arr: i32[] = [1]; const s = readSpan(arr, 0, 1); arr.push(2); return s[0]; }`,
		}, "\n")
		rCli := compileHirTest(t, inputFile{Path: "/src/r87_m1.ts", Content: src})
		rLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r87_m1.ts", Files: map[string]string{"/src/r87_m1.ts": src},
		})
		for _, code := range []string{"r01-forbid-proxy", "r01-d-scalar-type", "r01-span-borrow-conflict"} {
			if !hasDiagCode(rCli.Diagnostics, code) || !hasLspDiagCode(rLsp.Diagnostics, code) {
				t.Fatalf("expected code %s in both CLI and LSP: cli=%+v lsp=%+v", code, rCli.Diagnostics, rLsp.Diagnostics)
			}
		}
		if len(rCli.Diagnostics) != len(rLsp.Diagnostics) {
			t.Fatalf("expected exact CLI/LSP diagnostic count parity, cli=%d lsp=%d", len(rCli.Diagnostics), len(rLsp.Diagnostics))
		}
	})

	// 7. MEDIUM-2: Mixed-scalar-union binary expression LSP type parity (`hover`, `signatureHelp`, `signatures` all `unknown`).
	t.Run("mixed_scalar_union_binary_lsp_parity", func(t *testing.T) {
		src := "export function f(x: i8 | i16, y: i8) { const r = x + y; return r; }\nexport function u(x: i8 | i16, y: i8) { f(x, y); }\n"
		p := "/src/r87_m2.ts"
		dResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: p, Files: map[string]string{p: src},
		})
		if dResp.Signatures["f"] != "(i16|i8,i8)=>unknown" {
			t.Fatalf("expected signatures[f]='(i16|i8,i8)=>unknown', got %q", dResp.Signatures["f"])
		}
		hR := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 0, Character: 46, Files: map[string]string{p: src},
		})
		if hR.Hover == nil || !strings.Contains(hR.Hover.Contents, "r: unknown") {
			t.Fatalf("expected hover(r) to contain 'r: unknown', got %+v", hR.Hover)
		}
		hF := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 0, Character: 16, Files: map[string]string{p: src},
		})
		if hF.Hover == nil || !strings.Contains(hF.Hover.Contents, "=> unknown") {
			t.Fatalf("expected hover(f) to contain '=> unknown', got %+v", hF.Hover)
		}
		sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: p, Line: 1, Character: 43, Files: map[string]string{p: src},
		})
		if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 || !strings.HasSuffix(sh.SignatureHelp.Signatures[0].Label, ": unknown") {
			t.Fatalf("expected signatureHelp(f) to end with ': unknown', got %+v", sh.SignatureHelp)
		}
	})

	// 8. LOW-1: Standalone CR (`\r`) line terminators in LSP line/character offset mapping.
	t.Run("lsp_standalone_cr_line_terminator", func(t *testing.T) {
		src := "const x = 1;\rexport function f(): i32 { return 1; }"
		p := "/src/r87_l1.ts"
		h := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 1, Character: 16, Files: map[string]string{p: src},
		})
		if h.Hover == nil || !strings.Contains(h.Hover.Contents, "function f") {
			t.Fatalf("expected hover on standalone-CR line 1 to resolve function f, got %+v", h.Hover)
		}
	})
}

func TestTsfgReview88AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. CRITICAL-1: Derived-constructor pre-super() this-closure bypass via array spread (`[...a]`).
	t.Run("pre_super_array_spread", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "spread_invoke",
				src:  `class Base { b: i32 = 1; } export class Sub extends Base { constructor() { const a: (() => i32)[] = [() => this.b]; const b = [...a]; b[0](); super(); } }`,
			},
			{
				name: "spread_sink_call",
				src:  `class Base { b: i32 = 1; } function sink(xs: (() => i32)[]): void {} export class Sub extends Base { constructor() { const a: (() => i32)[] = [() => this.b]; const b = [...a]; sink(b); super(); } }`,
			},
			{
				name: "spread_ext_push",
				src:  `class Base { b: i32 = 1; } export class Sub extends Base { constructor(ext: Array<(() => i32)[]>) { const a: (() => i32)[] = [() => this.b]; const b = [...a]; ext.push(b); super(); } }`,
			},
			{
				name: "spread_nested_escape_then_push",
				src:  `class Base { b: i32 = 1; } export class Sub extends Base { constructor(ext: Array<Array<(() => i32)[]>>) { const inner: (() => i32)[] = []; const a = [inner]; const b = [...a]; ext.push(b); inner.push(() => this.b); super(); } }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r88_c1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-ctor-super") {
				t.Fatalf("%s: expected r01-ctor-super, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 2. CRITICAL-2: Derived-constructor pre-super() late this-closure assignment into already-escaped captured local.
	t.Run("pre_super_late_escaped_capture_assign", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "escaped_wrap_then_assign_and_call",
				src: `class Base { b: i32 = 1; }
let g_cb: () => i32 = () => 0 as i32;
function save(cb: () => i32): void { g_cb = cb; }
export class Sub extends Base {
	constructor() {
		let cb: () => i32 = () => 0 as i32;
		const wrap = () => cb();
		save(wrap);
		cb = () => this.b;
		g_cb();
		super();
	}
}`,
			},
			{
				name: "escaped_wrap_then_assign_only",
				src: `class Base { b: i32 = 1; }
let g_cb: () => i32 = () => 0 as i32;
function save(cb: () => i32): void { g_cb = cb; }
export class Sub extends Base {
	constructor() {
		let cb: () => i32 = () => 0 as i32;
		const wrap = () => cb();
		save(wrap);
		cb = () => this.b;
		super();
	}
}`,
			},
			{
				name: "transitive_escaped_capture",
				src: `class Base { b: i32 = 1; }
function save(cb: () => i32): void {}
export class Sub extends Base {
	constructor() {
		let cb: () => i32 = () => 0 as i32;
		const w1 = () => cb();
		const w2 = () => w1();
		save(w2);
		cb = () => this.b;
		super();
	}
}`,
			},
			{
				name: "escaped_closure_captures_container_then_push",
				src: `class Base { b: i32 = 1; }
function save(cb: () => i32): void {}
export class Sub extends Base {
	constructor() {
		const a: (() => i32)[] = [];
		const alias = a;
		const wrap = () => a[0]();
		save(wrap);
		alias.push(() => this.b);
		super();
	}
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r88_c2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-ctor-super") {
				t.Fatalf("%s: expected r01-ctor-super, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: assigning this-closure into escaped capture AFTER super() is valid.
		okSrc := `class Base { b: i32 = 1; }
function save(cb: () => i32): void {}
export class Sub extends Base {
	constructor() {
		let cb: () => i32 = () => 0 as i32;
		const wrap = () => cb();
		save(wrap);
		super();
		cb = () => this.b;
	}
}`
		if r := compileHirTest(t, inputFile{Path: "/src/r88_c2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected post-super assignment into escaped capture to succeed, got %+v", r.Diagnostics)
		}
	})

	// 3. HIGH-3: Readonly<I> self-capturing object literal bypass via outer captured reassignment and holder aliases (HIR + LSP).
	t.Run("readonly_outer_captured_reassign_and_holder_alias", func(t *testing.T) {
		outerSrc := `interface I { x: i32; inc: () => void; }
export function test(): void {
	let o: I = { x: 0 as i32, inc: (): void => {} };
	const init = (): void => {
		o = { x: 0 as i32, inc: (): void => { o.x = (o.x + (1 as i32)) as i32; } };
	};
	init();
	const r: Readonly<I> = o;
	r.inc();
}`
		rOuter := compileHirTest(t, inputFile{Path: "/src/r88_h3_outer.ts", Content: outerSrc})
		if rOuter.Status != "error" {
			t.Fatalf("expected outer captured reassignment Readonly<I> mutation to fail, got ok")
		}

		holderAliasSrc := `interface I { x: i32; inc: () => void; pure: () => i32; }
class Holder { item: I = { x: 0 as i32, inc: (): void => {}, pure: (): i32 => 0 as i32 }; }
export function test(): void {
	const h = new Holder();
	const alias = h;
	alias.item = { x: 0 as i32, inc: (): void => { h.item.x = (h.item.x + (1 as i32)) as i32; }, pure: (): i32 => h.item.x };
	const r: Readonly<I> = h.item;
	r.inc();
}`
		rAlias := compileHirTest(t, inputFile{Path: "/src/r88_h3_alias.ts", Content: holderAliasSrc})
		if rAlias.Status != "error" {
			t.Fatalf("expected holder alias Readonly<I> mutation to fail, got ok")
		}

		lspSrc := `interface I { x: i32; inc: () => void; pure: () => i32; }
class Holder { item: I = { x: 0 as i32, inc: (): void => {}, pure: (): i32 => 0 as i32 }; }
export function test(): void {
	const h = new Holder();
	const alias = h;
	alias.item = { x: 0 as i32, inc: (): void => { h.item.x = (h.item.x + (1 as i32)) as i32; }, pure: (): i32 => h.item.x };
	const r: Readonly<I> = h.item;
	r.
}`
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r88_h3_lsp.ts", Line: 7, Character: 3,
			Files: map[string]string{"/src/r88_h3_lsp.ts": lspSrc},
		})
		hasInc, hasPure, hasX := false, false, false
		for _, it := range comp.Completions {
			switch it.Label {
			case "inc":
				hasInc = true
			case "pure":
				hasPure = true
			case "x":
				hasX = true
			}
		}
		if hasInc || !hasPure || !hasX {
			t.Fatalf("expected LSP completion on Readonly<I> via holder alias to omit inc and keep pure+x, got items=%+v", comp.Completions)
		}
	})

	// 4. HIGH-4: Conditional type parity for enum members, whole enums, and distributive T return arms.
	t.Run("conditional_enum_and_distributive_t_return", func(t *testing.T) {
		enumSrc := `enum E { A = 1, B = 2 }
type IsOne<T> = T extends 1 ? i32 : f64;
export function f1(x: IsOne<E.A>): i32 { return x; }
export function f2(y: IsOne<E>): unknown { return y; }`
		rEnum := compileHirTest(t, inputFile{Path: "/src/r88_h4_enum.ts", Content: enumSrc})
		if rEnum.Status != "ok" {
			t.Fatalf("expected IsOne<E.A>->i32 and IsOne<E>->f64|i32 to succeed, got %+v", rEnum.Diagnostics)
		}
		if p1 := findHirFn(t, rEnum.Program, "f1").Params[0].Type; p1 != "i32" {
			t.Fatalf("expected IsOne<E.A>=='i32', got %q", p1)
		}
		if p2 := findHirFn(t, rEnum.Program, "f2").Params[0].Type; p2 != "f64|i32" {
			t.Fatalf("expected IsOne<E>=='f64|i32', got %q", p2)
		}

		keepI8Src := `type KeepI8<T> = T extends i8 ? T : never;
export function f2(x: KeepI8<5 | 128>): i8 { return x; }`
		rKeepI8 := compileHirTest(t, inputFile{Path: "/src/r88_h4_keepi8.ts", Content: keepI8Src})
		if rKeepI8.Status != "ok" {
			t.Fatalf("expected KeepI8<5 | 128> -> i8 return to succeed, got %+v", rKeepI8.Diagnostics)
		}

		keepASrc := `type KeepA<T> = T extends "a" ? T : bool;
export function f(x: KeepA<"a" | 1>): bool | string { return x; }`
		rKeepA := compileHirTest(t, inputFile{Path: "/src/r88_h4_keepa.ts", Content: keepASrc})
		if rKeepA.Status != "ok" {
			t.Fatalf("expected KeepA<\"a\" | 1> to succeed, got %+v", rKeepA.Diagnostics)
		}
		if pa := findHirFn(t, rKeepA.Program, "f").Params[0].Type; pa != "bool|string" {
			t.Fatalf("expected KeepA<\"a\" | 1>=='bool|string', got %q", pa)
		}
	})

	// 5. HIGH-5: lspSignatureHelp reports `unknown` (not widened `f64`) on ill-typed mixed-scalar / mixed-union args.
	t.Run("lsp_signature_help_mixed_scalar_unknown", func(t *testing.T) {
		src := strings.Join([]string{
			`export function callGen<T>(v: T): T { return v; }`,
			`export function test(x: i8 | i16, y: i8): void {`,
			`    const z = x + y;`,
			`    callGen(z);`,
			`    callGen(x + y);`,
			`    callGen((1 as i8) + (2 as i16));`,
			`}`,
		}, "\n")
		p := "/src/r88_h5_sig.ts"
		for _, tc := range []struct {
			name string
			line int
			ch   int
		}{
			{"local_z", 3, 12},
			{"mixed_union_expr", 4, 15},
			{"mixed_scalar_expr", 5, 20},
		} {
			sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "signatureHelp", File: p, Line: tc.line, Character: tc.ch,
				Files: map[string]string{p: src},
			})
			if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 ||
				sh.SignatureHelp.Signatures[0].Label != "callGen(v: unknown): unknown" {
				t.Fatalf("%s: expected 'callGen(v: unknown): unknown', got %+v", tc.name, sh.SignatureHelp)
			}
		}
	})

	// 6. MEDIUM-1: Destructuring property key `arguments` (`const { arguments: a } = o`) is allowed.
	t.Run("destructuring_property_key_arguments_allowed", func(t *testing.T) {
		okSrc := `export function okProp(o: { arguments: i32 }): i32 { const { arguments: a } = o; return a; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r88_m1_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected destructuring property key 'arguments' to succeed, got %+v", r.Diagnostics)
		}
		badDefSrc := `export function badDef(o: { x?: unknown }): unknown { const { x = arguments } = o; return x; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r88_m1_bad.ts", Content: badDefSrc}); r.Status != "error" || !hasCode(r.Diagnostics, "r01-forbid-arguments") {
			t.Fatalf("expected destructuring default '= arguments' to fail with r01-forbid-arguments, got status=%s diags=%+v", r.Status, r.Diagnostics)
		}
	})
}
