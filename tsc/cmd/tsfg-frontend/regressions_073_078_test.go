// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 73-78).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview73AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: `unknown` in `??` / `||` / `&&` / ternary preserves `unknown` across globals, class fields, arrays, and LSP hover.
	t.Run("unknown_preserved_across_globals_fields_arrays_and_lsp", func(t *testing.T) {
		src := strings.Join([]string{
			`function u(): unknown { return "x"; }`,
			`export const gNullish = u() ?? (1 as i8);`,
			`export const gOr = u() || (1 as i8);`,
			`export const gAnd = u() && (1 as i8);`,
			`export const gArr = [u() ?? (1 as i8)];`,
			`export class C {`,
			`  x = u() ?? (1 as i8);`,
			`  a = [u() ?? (1 as i8)];`,
			`}`,
			`export const c = new C();`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r73_c1.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok with unknown types preserved, got %+v", r.Diagnostics)
		}
		gotGlobals := map[string]string{}
		for _, g := range r.Program.Globals {
			gotGlobals[g.Name] = g.Type
		}
		for _, k := range []string{"gNullish", "gOr", "gAnd"} {
			if gotGlobals[k] != "unknown" {
				t.Fatalf("expected global %s type 'unknown', got %q", k, gotGlobals[k])
			}
		}
		if gotGlobals["gArr"] != "Array<unknown>" {
			t.Fatalf("expected global gArr type 'Array<unknown>', got %q", gotGlobals["gArr"])
		}
		for _, td := range r.Program.Types {
			if td.Name == "C" {
				for _, f := range td.Fields {
					if f.Name == "x" && f.Type != "unknown" {
						t.Fatalf("expected C.x type 'unknown', got %q", f.Type)
					}
					if f.Name == "a" && f.Type != "Array<unknown>" {
						t.Fatalf("expected C.a type 'Array<unknown>', got %q", f.Type)
					}
				}
			}
		}
		hovSrc := "export function f(u: unknown): void {\n  const x = u ?? (1 as i8);\n  void x;\n}\n"
		hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r73_hov.ts",
			Files: map[string]string{"/src/r73_hov.ts": hovSrc},
			Line: 1, Character: 8,
		})
		if hov.Hover == nil || !strings.Contains(hov.Hover.Contents, "unknown") || strings.Contains(hov.Hover.Contents, "x: i8") {
			t.Fatalf("expected hover on `const x = u ?? (1 as i8)` to show 'unknown' (not 'i8'), got %+v", hov.Hover)
		}
	})

	// 2. CRITICAL-2: `checkAsScalarCast` rejects scalar laundering via `{}` / `Object` / `object` / empty-interface / `string` union arms.
	t.Run("check_as_scalar_cast_rejects_top_empty_and_nonscalar_union_arms", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"i8_or_empty_obj", `export function f(flag: bool): i8 { const x: i8 | {} = flag ? (1 as i8) : "oops"; return x as i8; }`},
			{"i8_or_Object", `export function f(flag: bool): i8 { const x: i8 | Object = flag ? (1 as i8) : "oops"; return x as i8; }`},
			{"i8_or_object", `export function f(flag: bool): i8 { const x: i8 | object = flag ? (1 as i8) : { a: 1 as i8 }; return x as i8; }`},
			{"i8_or_empty_iface", `interface Empty {} export function f(b: bool): i8 { const x: i8 | Empty = b ? (1 as i8) : { a: 1 as i8 }; return x as i8; }`},
			{"empty_obj_undef_as_i8_undef", `export function f(x: {} | undefined): i8 | undefined { return x as (i8 | undefined); }`},
			{"Object_null_as_i8_null", `export function f(x: Object | null): i8 | null { return x as (i8 | null); }`},
			{"object_undef_as_i8_undef", `export function f(x: object | undefined): i8 | undefined { return x as (i8 | undefined); }`},
			{"ro_empty_obj_undef_as_i8_undef", `export function f(x: Readonly<{}> | undefined): i8 | undefined { return x as (i8 | undefined); }`},
			{"string_undef_as_i8_undef", `export function f(x: string | undefined): i8 | undefined { return x as (i8 | undefined); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r73_c2.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 3. HIGH-3: CFA intervening-call invalidation catches intra-statement calls inside `if`, `try-finally`, `do-while`, and inline closures.
	t.Run("cfa_intra_statement_intervening_calls_invalidated", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"if_assign_then_call", `class Holder { x: i32 | undefined = 1 as i32; } function clear(h: Holder): void { h.x = undefined; } export function f(h: Holder): i32 { if (h.x === undefined) { h.x = 1 as i32; clear(h); } return h.x; }`},
			{"try_assign_finally_call", `class Holder { x: i32 | undefined = 1 as i32; } function clear(h: Holder): void { h.x = undefined; } export function f(h: Holder): i32 { try { h.x = 1 as i32; } finally { clear(h); } return h.x; }`},
			{"do_while_assign_then_call", `class Holder { x: i32 | undefined = 1 as i32; } function clear(h: Holder): void { h.x = undefined; } export function f(h: Holder): i32 { do { h.x = 1 as i32; clear(h); } while (false); return h.x; }`},
			{"if_assign_inline_closure_call", `class Holder { x: i32 | undefined = 1 as i32; } export function f(h: Holder): i32 { if (h.x === undefined) { h.x = 1 as i32; const c = (): void => { h.x = undefined; }; c(); } return h.x; }`},
			{"if_assign_else_call", `class H { x: i32 | undefined = 1 as i32; } function cl(h: H): void { h.x = undefined; } export function f(h: H): i32 { if (h.x === undefined) { h.x = 1 as i32; } else { cl(h); } return h.x; }`},
			{"elem_if_assign_then_call", `function cl(a: (i32 | undefined)[]): void { a[0] = undefined; } export function f(a: (i32 | undefined)[]): i32 { if (a[0] === undefined) { a[0] = 1 as i32; cl(a); } return a[0]; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r73_h3.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: `h.x = getVal(); return h.x;` and `if (h.x === undefined) { h.x = getVal(); } return h.x;` remain allowed.
		okSrc := `class Holder { x: i32 | undefined = 1 as i32; } function getVal(): i32 { return 7 as i32; } export function f(h: Holder): i32 { if (h.x === undefined) { h.x = getVal(); } return h.x; }`
		if okResp := compileHirTest(t, inputFile{Path: "/src/r73_h3_ok.ts", Content: okSrc}); okResp.Status != "ok" {
			t.Fatalf("expected safe `if (h.x === undefined) { h.x = getVal(); } return h.x;` to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 4. HIGH-4: Nominal/borrow builtins cannot be spoofed by structural object literals or user classes.
	t.Run("builtin_nominal_and_borrow_types_reject_structural_spoofing", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"spoof_StringView", `@abi export function abiLen(sv: StringView): u32 { return sv.byteLength; } export function f(): string { const sv: StringView = { byteLength: 3 as u32, byteAt: (i: u32): u8 => (65 as u8) }; const n = abiLen(sv); return n > (0 as u32) ? stringFromUtf8(sv) : ""; }`},
			{"spoof_ReadSpan", `@abi export function sum(rs: ReadSpan<i8>): u32 { return rs.length; } export function f(): i8 { const rs: ReadSpan<i8> = { length: 2 as u32 }; return sum(rs) > (0 as u32) ? rs[0 as u32] : (0 as i8); }`},
			{"spoof_UniformBuffer", `export function f(): f32 { const u: UniformBuffer<f32> = { value: 1.5 as f32 }; return u.value; }`},
			{"spoof_Set", `class FakeSet { size: i32 = 0; add(v: i8): FakeSet { return this; } has(v: i8): bool { return false; } delete(v: i8): bool { return false; } clear(): void {} } export function f(): bool { const s: Set<i8> = new FakeSet(); return s.has(1 as i8); }`},
			{"spoof_Map", `class FakeMap { size: i32 = 0; get(k: string): i8 | undefined { return undefined; } set(k: string, v: i8): FakeMap { return this; } has(k: string): bool { return false; } delete(k: string): bool { return false; } clear(): void {} } export function f(): bool { const m: Map<string, i8> = new FakeMap(); return m.has("a"); }`},
			{"spoof_StringView_cast", `export function f(): u32 { const o = { byteLength: 3 as u32, byteAt: (i: u32): u8 => (65 as u8) }; return (o as StringView).byteLength; }`},
			{"spoof_Handle_lit", `export function f(): u32 { const h: Handle<i8> = { index: 0 as u32, generation: 0 as u32 }; return h.index; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r73_h4.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 5. HIGH-5: Function, ambient `.d.ts`, constructor, method, and interface overloads are rejected cleanly.
	t.Run("overloads_explicitly_rejected", func(t *testing.T) {
		ambResp := compileHirTest(t,
			inputFile{Path: "/src/ext.d.ts", Content: `export declare function extOv(x: i8): i8; export declare function extOv(x: string): string;`},
			inputFile{Path: "/src/main.ts", Content: `import { extOv } from "./ext"; export function f(): i8 { return extOv(1 as i8); }`},
		)
		if ambResp.Status != "error" {
			t.Fatalf("expected ambient overload error, got ok")
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"user_func_overload", `function ov(x: i8): i8; function ov(x: string): string; function ov(x: i8 | string): i8 | string { return x; } export function f(): i8 { return ov(1 as i8); }`},
			{"method_overload", `class C { m(x: i8): i8; m(x: string): string; m(x: i8 | string): i8 | string { return x; } } export function f(c: C): i8 { return c.m(1 as i8); }`},
			{"ctor_overload", `class C { x: i8 = 0 as i8; constructor(x: i8); constructor(x: string); constructor(x: i8 | string) { if (typeof x === "number") this.x = x; } }`},
			{"iface_method_overload", `interface I { m(x: i8): i8; m(x: string): string; } export function f(i: I): i8 { return i.m(1 as i8); }`},
			{"call_sig_overload", `interface F { (x: i8): i8; (x: string): string; } export function f(g: F): i8 { return g(1 as i8); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r73_h5.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-unsupported-overload, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-unsupported-overload" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-unsupported-overload, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
	})

	// 6. MEDIUM-6: LSP hot-reload signatures track anonymous `export default function` and deduplicate bodyless overloads.
	t.Run("lsp_hot_reload_default_fn_and_overload_dedup", func(t *testing.T) {
		v1 := `export default function(z: i32): i32 { return z; }`
		v2 := `export default function(z: f32): f32 { return z; }`
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r73_def.ts",
			Files: map[string]string{"/src/r73_def.ts": v1},
		})
		if r1.Signatures["default"] == "" {
			t.Fatalf("expected anonymous export default function signature under 'default', got %+v", r1.Signatures)
		}
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r73_def.ts",
			Files:          map[string]string{"/src/r73_def.ts": v2},
			PrevSignatures: r1.Signatures,
		})
		hrCount := 0
		for _, d := range r2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				hrCount++
			}
		}
		if hrCount != 1 {
			t.Fatalf("expected 1 r09-hot-reload-signature-change for anonymous default fn edit, got %d (%+v)", hrCount, r2.Diagnostics)
		}
		ovV1 := "export function ov(x: i8): i8;\nexport function ov(x: string): string;\nexport function ov(x: i8 | string): i8 | string { return x; }\n"
		ovV2 := "export function ov(x: i32): i32;\nexport function ov(x: string): string;\nexport function ov(x: i32 | string): i32 | string { return x; }\n"
		or1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r73_ov.ts",
			Files: map[string]string{"/src/r73_ov.ts": ovV1},
		})
		or2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r73_ov.ts",
			Files:          map[string]string{"/src/r73_ov.ts": ovV2},
			PrevSignatures: or1.Signatures,
		})
		ovHr := 0
		for _, d := range or2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				ovHr++
			}
		}
		if ovHr != 1 {
			t.Fatalf("expected exactly 1 r09-hot-reload-signature-change on overloaded fn edit, got %d (%+v)", ovHr, or2.Diagnostics)
		}
	})
}

func TestTsfgReview74AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Zero-cast scalar reinterpretation via width-subtyping + optional properties/methods & all-optional union casts.
	t.Run("width_subtyping_optional_members_and_all_optional_union_casts", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"width_subtype_opt_field", strings.Join([]string{
				`type Base = { tag: string };`,
				`type HasF32 = { tag: string; a: f32 };`,
				`type OptI8 = { tag: string; a?: i8 };`,
				`export function launder(x: HasF32): i8 | undefined {`,
				`  const mid: Base = x;`,
				`  const opt: OptI8 = mid;`,
				`  return opt.a;`,
				`}`,
			}, "\n")},
			{"empty_obj_to_opt_field", strings.Join([]string{
				`export function launder2(x: { a: f32 }): i8 | undefined {`,
				`  const o: {} = x;`,
				`  const b: { a?: i8 } = o;`,
				`  return b.a;`,
				`}`,
			}, "\n")},
			{"width_subtype_opt_method", strings.Join([]string{
				`type BaseM = { tag: string };`,
				`type HasM = { tag: string; m(): f32 };`,
				`type OptM = { tag: string; m?(): i8 };`,
				`export function launder3(x: HasM): i8 | undefined {`,
				`  const mid: BaseM = x;`,
				`  const opt: OptM = mid;`,
				`  return opt.m ? opt.m() : undefined;`,
				`}`,
			}, "\n")},
			{"all_optional_iface_in_scalar_union_as", strings.Join([]string{
				`interface Opt { a?: i8; }`,
				`export function f(x: i8 | Opt): i8 { return x as i8; }`,
			}, "\n")},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r74_c1.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: closed fresh object literal & nested closed literal omitting optional fields remain valid.
		okSrc := strings.Join([]string{
			`type OptI8 = { tag: string; a?: i8; m?(): i8 };`,
			`export function ok(): OptI8 {`,
			`  const o: OptI8 = { tag: "clean" };`,
			`  const nested: { inner: OptI8 } = { inner: { tag: "nested" } };`,
			`  return nested.inner.tag.length > 0 ? o : nested.inner;`,
			`}`,
		}, "\n")
		if okResp := compileHirTest(t, inputFile{Path: "/src/r74_c1_ok.ts", Content: okSrc}); okResp.Status != "ok" {
			t.Fatalf("expected closed fresh object literals omitting optional fields to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. CRITICAL-2: Empty classes are treated as top/empty objects in `isEmptyOrTopObject` / `checkAsScalarCast`.
	t.Run("empty_class_in_scalar_union_as_rejected", func(t *testing.T) {
		src := strings.Join([]string{
			`class E {}`,
			`export function launder(x: i8 | E): i8 { return x as i8; }`,
			`export function main(): i8 { const e: E = { a: 1.5 as f32 }; return launder(e); }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r74_c2.ts", Content: src})
		if r.Status != "error" {
			t.Fatalf("expected empty class scalar laundering rejection, got ok")
		}
	})

	// 3. HIGH-3: Merged interfaces, merged ambient modules/namespaces, and construct signature overloads.
	t.Run("merged_interfaces_ambient_modules_and_construct_sig_overloads", func(t *testing.T) {
		// 3a-1: Merged interface method overload -> rejected.
		rOv := compileHirTest(t, inputFile{Path: "/src/r74_m1.ts", Content: `interface Foo { m(x: i32): i32; } interface Foo { m(x: string): string; } export function f(x: Foo): i32 { return x.m(1 as i32); }`})
		if rOv.Status != "error" {
			t.Fatalf("expected merged interface overload rejection, got ok")
		}
		// 3a-2: Valid merged interface fields preserved (no duplicate TypeID, both a: i8 and b: f32 present!).
		rMergedOk := compileHirTest(t, inputFile{Path: "/src/r74_m2.ts", Content: `interface Foo { a: i8; } interface Foo { b: f32; } export function useA(x: Foo): i8 { return x.a; } export function useB(x: Foo): f32 { return x.b; }`})
		if rMergedOk.Status != "ok" || rMergedOk.Program == nil {
			t.Fatalf("expected valid merged interface fields to compile, got %+v", rMergedOk.Diagnostics)
		}
		fooCount := 0
		for _, td := range rMergedOk.Program.Types {
			if td.Name == "Foo" {
				fooCount++
				if len(td.Fields) != 2 {
					t.Fatalf("expected merged Foo to have 2 fields, got %+v", td.Fields)
				}
			}
		}
		if fooCount != 1 {
			t.Fatalf("expected exactly 1 merged Foo type decl, got %d", fooCount)
		}
		// 3b: Merged declare module ambient overload -> rejected.
		rAmbMod := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: `declare module "ext" { export function foo(x: i32): i32; } declare module "ext" { export function foo(x: string): string; }`},
			inputFile{Path: "/src/main.ts", Content: `import { foo } from "ext"; export function f(): string { return foo("hi"); }`},
		)
		if rAmbMod.Status != "error" {
			t.Fatalf("expected merged declare module ambient overload rejection, got ok")
		}
		// 3c: Overloaded construct signatures -> rejected.
		rCtorSig := compileHirTest(t, inputFile{Path: "/src/r74_cs.ts", Content: `export function f(c: { new (a: i32): Object; new (a: string): Object }): void { void c; }`})
		if rCtorSig.Status != "error" {
			t.Fatalf("expected overloaded construct signature rejection, got ok")
		}
	})

	// 4. MEDIUM-4: Empty array `[]` under `unknown`/`{}` and spreading empty tuple `[]` never fabricate `Array<f64>` or `Array<[]>`.
	t.Run("empty_array_under_unknown_and_empty_tuple_spread", func(t *testing.T) {
		src := strings.Join([]string{
			`export const a: unknown = [];`,
			`export function f(): unknown { return []; }`,
			`const t: [] = [];`,
			`export const s = [...t];`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r74_m4.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected ok, got %+v", r.Diagnostics)
		}
		raw, _ := json.Marshal(r.Program)
		if strings.Contains(string(raw), `"Array<f64>"`) || strings.Contains(string(raw), `"Array<[]>"`) {
			t.Fatalf("unexpected fabricated Array<f64> or Array<[]> in HIR: %s", string(raw))
		}
		for _, g := range r.Program.Globals {
			if g.Name == "s" && g.Type != "Array<never>" {
				t.Fatalf("expected global s = [...t] to have type Array<never>, got %q", g.Type)
			}
		}
	})

	// 5. MEDIUM-5: `@gpu_kernel` rejects direct and mutual recursion.
	t.Run("gpu_kernel_rejects_direct_and_mutual_recursion", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"direct_recursion", `@gpu_kernel export function k(n: i32): void { if (n > (0 as i32)) { k((n - (1 as i32)) as i32); } }`},
			{"mutual_recursion", `function a(n: i32): i32 { return n > 0 ? b(n - 1) : 0; } function b(n: i32): i32 { return n > 0 ? a(n - 1) : 0; } @gpu_kernel export function k(buf: StorageBuffer<i32>): void { buf[gpuGlobalInvocationIdX()] = a(4); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r74_m5.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r11-gpu-illegal-effect, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r11-gpu-illegal-effect" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r11-gpu-illegal-effect, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
	})

	// 6. LOW-6: LSP hot-reload signatures skip bodyless abstract/ambient getters and setters.
	t.Run("lsp_hot_reload_skips_bodyless_accessors", func(t *testing.T) {
		src := strings.Join([]string{
			`export abstract class Abs {`,
			`  abstract get ag(): i32;`,
			`  abstract set ag(v: i32);`,
			`  get realG(): i32 { return 1; }`,
			`}`,
			`export declare class Amb {`,
			`  get dg(): i32;`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r74_l6.ts",
			Files: map[string]string{"/src/r74_l6.ts": src},
		})
		for k := range resp.Signatures {
			if strings.Contains(k, "ag") || strings.Contains(k, "dg") {
				t.Fatalf("unexpected bodyless accessor signature %q in %+v", k, resp.Signatures)
			}
		}
		if resp.Signatures["Abs#get:realG"] == "" {
			t.Fatalf("expected concrete getter Abs#get:realG in signatures, got %+v", resp.Signatures)
		}
	})
}

func TestTsfgReview75AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Nested `isClosedFreshObjectNode` masking & explicit constructor value return.
	t.Run("nested_closed_fresh_object_masking_and_ctor_return_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"const_wrapper_masks_open_field", strings.Join([]string{
				`interface Base { readonly tag: i32; }`,
				`interface OptI8 { readonly tag: i32; readonly a?: i8; }`,
				`interface Wrap { readonly p: OptI8; }`,
				`export function test(b: Base): Wrap { const obj = { p: b }; return obj; }`,
			}, "\n")},
			{"new_box_masks_open_field", strings.Join([]string{
				`interface Base { readonly tag: i32; }`,
				`interface OptI8 { readonly tag: i32; readonly a?: i8; }`,
				`interface Wrap { readonly p: OptI8; }`,
				`class Box { readonly p: Base; constructor(b: Base) { this.p = b; } }`,
				`export function testBox(b: Base): Wrap { return new Box(b); }`,
			}, "\n")},
			{"const_wrapper_masks_open_opt_method", strings.Join([]string{
				`interface Base { readonly tag: i32; }`,
				`interface OptM { readonly tag: i32; m?(x: i8): i8; }`,
				`interface WrapM { readonly p: OptM; }`,
				`export function testM(b: Base): WrapM { const obj = { p: b }; return obj; }`,
			}, "\n")},
			{"ctor_explicit_return_sub", strings.Join([]string{
				`interface OptI8 { readonly tag: i32; readonly a?: i8; }`,
				`class CBase { tag: i32 = 1; constructor() { return new Sub(); } }`,
				`class Sub extends CBase { a: f32 = 1.5; }`,
				`export function testCtor(): OptI8 { return new CBase(); }`,
			}, "\n")},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r75_c1.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: `const obj = { p: { tag: 1 } }; return obj;` (both outer & nested are closed literals!)
		// and bare early `return;` inside a constructor remain valid.
		okSrc := strings.Join([]string{
			`interface OptI8 { readonly tag: i32; readonly a?: i8; }`,
			`interface Wrap { readonly p: OptI8; }`,
			`export function okConst(): Wrap { const obj = { p: { tag: 1 } }; return obj; }`,
			`class Early { x: i32 = 1; constructor(skip: bool) { if (skip) return; this.x = 2; } }`,
			`export function okCtor(): i32 { return new Early(true).x; }`,
		}, "\n")
		if okResp := compileHirTest(t, inputFile{Path: "/src/r75_c1_ok.ts", Content: okSrc}); okResp.Status != "ok" {
			t.Fatalf("expected closed nested const literal and bare ctor return to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. HIGH-2: Merged ambient `.d.ts` interfaces (single-file & cross-file) and uninstantiated generic merged interface overloads.
	t.Run("ambient_merged_interfaces_and_uninstantiated_generic_overloads", func(t *testing.T) {
		// 2a: Single `.d.ts` merged interface preserves both `a: i8` and `b: f32`.
		r2a := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: `export interface Amb { a: i8; } export interface Amb { b: f32; }`},
			inputFile{Path: "/src/main.ts", Content: `import { Amb } from "./env"; export function test(m: Amb): f32 { const y: f32 = m.b; return toF32(m.a) + y; }`},
		)
		if r2a.Status != "ok" {
			t.Fatalf("2a: expected merged ambient interface to preserve b: f32, got %+v", r2a.Diagnostics)
		}
		// 2b: Merged ambient interface overload rejected.
		r2b := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: `export interface BadAmb { m(x: i8): i8; } export interface BadAmb { m(x: f32): f32; }`},
			inputFile{Path: "/src/main.ts", Content: `import { BadAmb } from "./env"; export function test(b: BadAmb): i8 { return b.m(1 as i8); }`},
		)
		if r2b.Status != "error" {
			t.Fatalf("2b: expected merged ambient interface overload rejection, got ok")
		}
		// 2c: Cross-file global `.d.ts` merged interface emits 1 TypeDecl with both fields.
		r2c := compileHirTest(t,
			inputFile{Path: "/src/a.d.ts", Content: `interface GlobalAmb { a: i8; }`},
			inputFile{Path: "/src/b.d.ts", Content: `interface GlobalAmb { b: f32; }`},
			inputFile{Path: "/src/main.ts", Content: `export function test(g: GlobalAmb): f32 { return toF32(g.a) + g.b; }`},
		)
		if r2c.Status != "ok" || r2c.Program == nil {
			t.Fatalf("2c: expected cross-file merged global .d.ts interface to pass, got %+v", r2c.Diagnostics)
		}
		gCount := 0
		for _, td := range r2c.Program.Types {
			if td.Name == "GlobalAmb" {
				gCount++
				if len(td.Fields) != 2 {
					t.Fatalf("2c: expected GlobalAmb to have 2 merged fields, got %+v", td.Fields)
				}
			}
		}
		if gCount != 1 {
			t.Fatalf("2c: expected 1 merged GlobalAmb TypeDecl, got %d", gCount)
		}
		// 2d: Uninstantiated generic merged interface method overload rejected.
		r2d := compileHirTest(t, inputFile{Path: "/src/r75_gen.ts", Content: `export interface GenM<T> { m(x: T): void; } export interface GenM<T> { m(x: i32): void; } export function ok(): i32 { return 1; }`})
		if r2d.Status != "error" {
			t.Fatalf("2d: expected uninstantiated generic merged interface overload rejection, got ok")
		}
	})

	// 3. MEDIUM-3: `[...spread] as const` expands tuple spreads & widens dynamic array spreads to `ReadonlyArray<T>`.
	t.Run("spread_as_const_expands_tuples_and_widens_arrays", func(t *testing.T) {
		src := strings.Join([]string{
			`export function testTuple(): i8 {`,
			`  const a = [1 as i8] as const;`,
			`  const b = [...a] as const;`,
			`  return b[0];`,
			`}`,
			`export function testArr(xs: i8[]): i8 {`,
			`  const b = [...xs] as const;`,
			`  return b[0];`,
			`}`,
			`const t: [] = [];`,
			`export const emptySpread = [...t] as const;`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r75_m3.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected [...spread] as const to compile cleanly, got %+v", r.Diagnostics)
		}
		for _, g := range r.Program.Globals {
			if g.Name == "emptySpread" && g.Type != "ro:[]" {
				t.Fatalf("expected emptySpread type 'ro:[]', got %q", g.Type)
			}
		}
	})

	// 4. MEDIUM-4: `Array.reduce<U>` and `Array.map<U>` respect explicit `<U>` type arguments and contextual return types.
	t.Run("array_reduce_and_map_explicit_type_args", func(t *testing.T) {
		src := strings.Join([]string{
			`export function testReduceExplicit(xs: i8[]): f64 {`,
			`  return xs.reduce<f64>((acc, x) => acc + toF64(x), 0);`,
			`}`,
			`export function testReduceContextual(xs: i8[]): f64 {`,
			`  return xs.reduce((acc, x) => acc + toF64(x), 0);`,
			`}`,
			`export function testMapExplicit(xs: i8[]) {`,
			`  return xs.map<f32>(_ => 1.5);`,
			`}`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r75_m4.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected reduce<f64> / contextual reduce / map<f32> to succeed, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			if fn.Name == "testMapExplicit" && fn.ReturnType != "Array<f32>" {
				t.Fatalf("expected testMapExplicit return type 'Array<f32>', got %q", fn.ReturnType)
			}
		}
	})

	// 5. LOW-5: `await` unwraps `Promise<T>` so `r01-unsupported-async` is emitted instead of bogus `Promise<i32> -> i32`.
	t.Run("await_unwraps_promise_emits_unsupported_async", func(t *testing.T) {
		src := `export async function test(p: Promise<i32>): Promise<i32> { const x: i32 = await p; return x; }`
		r := compileHirTest(t, inputFile{Path: "/src/r75_l5.ts", Content: src})
		if r.Status != "error" {
			t.Fatalf("expected r01-unsupported-async error, got ok")
		}
		foundAsync := false
		for _, d := range r.Diagnostics {
			if d.Code == "r01-unsupported-async" {
				foundAsync = true
			}
			if d.Code == "r01-d-scalar-type" {
				t.Fatalf("unexpected bogus r01-d-scalar-type on await Promise<i32>: %+v", r.Diagnostics)
			}
		}
		if !foundAsync {
			t.Fatalf("expected r01-unsupported-async, got %+v", r.Diagnostics)
		}
	})
}

func TestTsfgReview76AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Mixed-union & union-to-scalar `as` casts reject unchecked type laundering.
	t.Run("mixed_union_and_union_to_scalar_as_casts_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"i8_f32_as_i8_string", strings.Join([]string{
				`export function bad(flag: bool, x: f32): i8 {`,
				`  const u: i8 | f32 = flag ? (1 as i8) : x;`,
				`  const s: i8 | string = u as (i8 | string);`,
				`  if (typeof s === "number") return s;`,
				`  return 0 as i8;`,
				`}`,
			}, "\n")},
			{"i8_f32_as_i8_Box", strings.Join([]string{
				`class Box { x: i32 = 1; }`,
				`export function bad(flag: bool, x: f32): Box | null {`,
				`  const u: i8 | f32 = flag ? (1 as i8) : x;`,
				`  const s: i8 | Box = u as (i8 | Box);`,
				`  if (typeof s !== "number") return s;`,
				`  return null;`,
				`}`,
			}, "\n")},
			{"i8_string_as_i8_f32", strings.Join([]string{
				`export function bad(flag: bool, str: string): f32 {`,
				`  const u: i8 | string = flag ? (1 as i8) : str;`,
				`  const s: i8 | f32 = u as (i8 | f32);`,
				`  if (s === (1 as i8)) return 0 as f32;`,
				`  return 1 as f32;`,
				`}`,
			}, "\n")},
			{"i8_f32_as_i8", `export function f(u: i8 | f32): i8 { return u as i8; }`},
			{"i8_string_as_i8", `export function g(u: i8 | string): i8 { return u as i8; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r76_c1.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 2. CRITICAL-2: Intersection type resolution reduces unions and rejects conflicting scalars & object fields.
	t.Run("intersection_type_resolution_soundness", func(t *testing.T) {
		okResp := compileHirTest(t, inputFile{Path: "/src/r76_c2_ok.ts", Content: `export function f(x: (bool | f32) & f32): f32 { return x; } export function g(): f32 { return f(1.5 as f32); }`})
		if okResp.Status != "ok" || okResp.Program == nil {
			t.Fatalf("expected (bool | f32) & f32 to narrow to f32, got %+v", okResp.Diagnostics)
		}
		for _, fn := range okResp.Program.Functions {
			if fn.Name == "f" && (len(fn.Params) != 1 || fn.Params[0].Type != "f32") {
				t.Fatalf("expected param x of f to have HIR type 'f32', got %+v", fn.Params)
			}
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"disjoint_scalar_intersection", `export function f(x: f32 & i8): f32 { return x; } export function g(): f32 { return f(1.5 as f32); }`},
			{"conflicting_obj_field_lit", `export function h(): void { const o: { a: i8 } & { a: f32 } = { a: 1.5 as f32 }; void o; }`},
			{"conflicting_obj_field_ret", `export function k(o: { a: f32 }): { a: i8 } & { a: f32 } { return o; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r76_c2_bad.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 3. HIGH-3: `interface` + `class` declaration merging is explicitly rejected in either order.
	t.Run("class_interface_declaration_merging_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"iface_before_class", `export interface Merged { extra: i8; } export class Merged { x: f32 = 1.5 as f32; } export function make(): Merged { return new Merged(); }`},
			{"class_before_iface", `export class Merged { x: f32 = 1.5 as f32; } export interface Merged { extra: i8; } export function make(): Merged { return new Merged(); }`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r76_h3.ts", Content: tc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-unsupported-class-interface-merge, got ok", tc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-unsupported-class-interface-merge" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-unsupported-class-interface-merge, got %+v", tc.name, r.Diagnostics)
				}
			})
		}
	})

	// 4. HIGH-4: Angle-bracket type assertion & satisfies cannot bypass eval/Function/Object.setPrototypeOf/Reflect prohibitions.
	t.Run("angle_bracket_and_satisfies_prohibition_bypass_rejected", func(t *testing.T) {
		dts := `declare function eval(s: string): unknown; declare function Function(s: string): unknown; declare const Reflect: { get(t: object, k: string): unknown }; declare const Object: { setPrototypeOf(o: object, p: null): object };`
		badCases := []struct {
			name string
			src  string
		}{
			{"angle_eval", `export function f(): unknown { return (<((s: string) => unknown)>eval)("1"); }`},
			{"angle_Function", `export function h(): unknown { return (<((s: string) => unknown)>Function)("return 1"); }`},
			{"angle_Object_setPrototypeOf", `export function k(o: object): void { (<typeof Object>Object).setPrototypeOf(o, null); }`},
			{"angle_Reflect_get", `export function m(o: object): unknown { return (<typeof Reflect>Reflect).get(o, "a"); }`},
			{"satisfies_eval", `export function s(): unknown { return (eval satisfies (x: string) => unknown)("1"); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t,
					inputFile{Path: "/src/env.d.ts", Content: dts},
					inputFile{Path: "/src/r76_h4.ts", Content: bc.src},
				)
				if r.Status != "error" {
					t.Fatalf("%s: expected prohibition diagnostic, got ok", bc.name)
				}
			})
		}
	})

	// 5. HIGH-5: `@value` / `@component` / `@abi` layout cycle check unwraps `Readonly<T>`.
	t.Run("value_plane_readonly_layout_cycles_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"value_mutual_readonly", `@value export class A { b!: Readonly<B>; } @value export class B { a!: Readonly<A>; }`},
			{"abi_mutual_readonly", `@abi export class A { b!: Readonly<B>; } @abi export class B { a!: Readonly<A>; }`},
			{"value_self_readonly", `@value export class Node { next!: Readonly<Node>; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r76_h5.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected layout cycle error, got ok", bc.name)
				}
			})
		}
	})

	// 6. HIGH-6: Derived class constructor hoists nested functions & orders fieldInits after every branching `super(...)`.
	t.Run("derived_ctor_hoisting_and_branching_super_field_inits", func(t *testing.T) {
		src := strings.Join([]string{
			`class Base { x: i32; constructor(x: i32) { this.x = x; } }`,
			`export class Sub extends Base {`,
			`  b: i32 = 99;`,
			`  y: i32 = 0;`,
			`  constructor(flag: bool) {`,
			`    if (flag) { super(1); return; }`,
			`    super(2);`,
			`    this.y = helper();`,
			`    function helper(): i32 { return 7; }`,
			`  }`,
			`}`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r76_h6.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected derived ctor with branching super + nested hoisted helper to compile, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			if fn.Name == "Sub.constructor" {
				raw, _ := json.Marshal(fn.Body)
				s := string(raw)
				// Inside the `if` branch, `prop_set` for `b` must appear between `super_ctor` and `return`,
				// AND after the second `super_ctor`!
				if strings.Count(s, `"name":"b"`) < 2 {
					t.Fatalf("expected fieldInit for 'b' to be injected after both branching super() calls, got %s", s)
				}
			}
		}
	})

	// 7. MEDIUM-7: `using` / `await using` declarations rejected with `r01-unsupported-using`.
	t.Run("using_declarations_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"local_using", `export function f(): void { using d = null; void d; }`},
			{"top_level_using", `using d: null = null; export function f(): null { return d; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r76_m7.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-unsupported-using, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-unsupported-using" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-unsupported-using, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
	})
}

func TestTsfgReview77AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Generic interface parameter inference unifies both nominal `Box<i8>` and structural `{ v: 1 as i8 }`.
	t.Run("generic_interface_type_arg_unification", func(t *testing.T) {
		src := strings.Join([]string{
			`interface Box<T> { v: T; }`,
			`function unbox<T>(b: Box<T>): T { return b.v; }`,
			`function firstV<T>(xs: Box<T>[]): T { return xs[0].v; }`,
			`export function f1(b: Box<i8>): i8 { return unbox(b); }`,
			`export function f2(): i8 { return unbox({ v: 1 as i8 }); }`,
			`export function f3(xs: Box<i8>[]): i8 { return firstV(xs); }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r77_h1.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected generic interface unification to succeed, got %+v", r.Diagnostics)
		}
		// Reject mismatched scalar target when unified T is i8.
		badSrc := strings.Join([]string{
			`interface Box<T> { v: T; }`,
			`function unbox<T>(b: Box<T>): T { return b.v; }`,
			`export function f(b: Box<i8>): f32 { return unbox(b); }`,
		}, "\n")
		badR := compileHirTest(t, inputFile{Path: "/src/r77_h1_bad.ts", Content: badSrc})
		if badR.Status != "error" {
			t.Fatalf("expected i8 -> f32 mismatch after generic interface inference, got ok")
		}
	})

	// 2. HIGH-2: Intersection type hardening: hybrid callable/array intersections, scalar brand property read,
	// required+optional field merge, and order-independent conflicting method signatures.
	t.Run("intersection_type_hardening", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"hybrid_callable", `type F = (() => i8) & { tag: string }; export function f(x: F): string { return x.tag; }`},
			{"hybrid_array", `type A = i8[] & { tag: string }; export function f(x: A): string { return x.tag; }`},
			{"scalar_brand_read", `type Branded = i8 & { readonly __brand: "Id" }; export function f(x: Branded): string { return x.__brand; }`},
			{"req_opt_missing_field", `type ReqOpt = { a: i8 } & { a?: i8 }; export function f(): ReqOpt { return {}; }`},
			{"conflict_method_i8_f32", `type BadM = { m(): i8 } & { m(): f32 }; export function f(x: BadM): i8 { return x.m(); }`},
			{"conflict_method_f32_i8", `type BadM = { m(): f32 } & { m(): i8 }; export function f(x: BadM): i8 { return x.m(); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r77_h2.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: phantom readonly brand on scalar remains valid when used as scalar.
		okSrc := `type EntityId = i32 & { readonly __brand: "EntityId" }; export function idOf(x: i32): EntityId { return x as EntityId; } export function useId(id: EntityId): i32 { return id + (1 as i32); }`
		if okR := compileHirTest(t, inputFile{Path: "/src/r77_h2_ok.ts", Content: okSrc}); okR.Status != "ok" {
			t.Fatalf("expected phantom readonly scalar brand to compile, got %+v", okR.Diagnostics)
		}
	})

	// 3. MEDIUM-3: Logical assignment expressions (`??=`, `||=`, `&&=`) compute narrowed result types.
	t.Run("logical_assignment_narrowed_result_type", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box { x: i8 = 1 as i8; }`,
			`class Holder { v: i8 | undefined = undefined; }`,
			`export function fNullish(x: i8 | null): i8 { return (x ??= (5 as i8)); }`,
			`export function fOr(x: Box | null): Box { return (x ||= new Box()); }`,
			`export function fProp(h: Holder): i8 { return (h.v ??= (7 as i8)); }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r77_m3.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected logical assignment narrowed result types to compile, got %+v", r.Diagnostics)
		}
		// Verify HIR expression types are narrowed (not `i8 | null` / `Box | null`).
		for _, fn := range r.Program.Functions {
			if fn.Name == "fNullish" || fn.Name == "fProp" {
				if len(fn.Body) == 0 || fn.Body[0].Expr == nil || fn.Body[0].Expr.Type != "i8" {
					t.Fatalf("%s: expected narrowed logical-assign result type 'i8', got %+v", fn.Name, fn.Body)
				}
			}
			if fn.Name == "fOr" {
				if len(fn.Body) == 0 || fn.Body[0].Expr == nil || strings.Contains(fn.Body[0].Expr.Type, "null") {
					t.Fatalf("fOr: expected non-null narrowed logical-assign result type, got %+v", fn.Body)
				}
			}
		}
	})

	// 4. MEDIUM-4: `as` casts symmetrically reject nullish stripping and unnarrowed scalar+ref union downcasts.
	t.Run("as_non_scalar_cast_union_symmetry", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"strip_null", `class Box { x: i8 = 1 as i8; } export function f(b: Box | null): Box { return b as Box; }`},
			{"strip_undefined", `class Box { x: i8 = 1 as i8; } export function f(b: Box | undefined): Box { return b as Box; }`},
			{"scalar_ref_to_ref", `class Box { x: i8 = 1 as i8; } export function f(x: i8 | Box): Box { return x as Box; }`},
			{"strip_null_to_union", `class Box { x: i8 = 1 as i8; } export function f(x: Box | null): i8 | Box { return x as (i8 | Box); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r77_m4.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: `b!` and CFA `if (b !== null)` remain allowed.
		okSrc := `class Box { x: i8 = 1 as i8; } export function f1(b: Box | null): Box { return b!; } export function f2(b: Box | null): Box { if (b !== null) { return b; } return new Box(); }`
		if okR := compileHirTest(t, inputFile{Path: "/src/r77_m4_ok.ts", Content: okSrc}); okR.Status != "ok" {
			t.Fatalf("expected non-null assertion and CFA narrowing to compile, got %+v", okR.Diagnostics)
		}
	})

	// 5. LOW-5: LSP hot-reload signatures track module-level arrow/function expressions and generic type-parameter arity.
	t.Run("lsp_hot_reload_const_arrow_and_generic_arity", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export const arrowFn = (a: i8): i8 => a;`,
			`export function genFn<T>(x: T): T { return x; }`,
		}, "\n")
		v2 := strings.Join([]string{
			`export const arrowFn = (a: f32): f32 => a;`,
			`export function genFn<T, U>(x: T): T { return x; }`,
		}, "\n")
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r77_lsp.ts",
			Files: map[string]string{"/src/r77_lsp.ts": v1},
		})
		if r1.Signatures["arrowFn"] == "" {
			t.Fatalf("expected arrowFn signature to be recorded, got %+v", r1.Signatures)
		}
		if !strings.HasPrefix(r1.Signatures["genFn"], "<T>") {
			t.Fatalf("expected genFn signature to include <T> prefix, got %q", r1.Signatures["genFn"])
		}
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r77_lsp.ts",
			Files:          map[string]string{"/src/r77_lsp.ts": v2},
			PrevSignatures: r1.Signatures,
		})
		hrCount := 0
		for _, d := range r2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				hrCount++
			}
		}
		if hrCount < 2 {
			t.Fatalf("expected r09-hot-reload-signature-change for both arrowFn and genFn, got %d (%+v)", hrCount, r2.Diagnostics)
		}
	})
}

func TestTsfgReview78AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: ES `#private` fields and methods are lexically scoped per declaring class (no base/derived collision).
	t.Run("es_private_fields_and_methods_lexically_scoped", func(t *testing.T) {
		sameTypeSrc := strings.Join([]string{
			`class Base { #x: i32 = 10 as i32; getBase(): i32 { return this.#x; } }`,
			`export class Sub extends Base { #x: i32 = 20 as i32; getSub(): i32 { return this.#x; } }`,
		}, "\n")
		r1 := compileHirTest(t, inputFile{Path: "/src/r78_priv1.ts", Content: sameTypeSrc})
		if r1.Status != "ok" || r1.Program == nil {
			t.Fatalf("expected same-type #x in Base and Sub to compile, got %+v", r1.Diagnostics)
		}
		var subTD *tsfgHirTypeDecl
		for i := range r1.Program.Types {
			if r1.Program.Types[i].Name == "Sub" {
				subTD = &r1.Program.Types[i]
				break
			}
		}
		if subTD == nil || len(subTD.Fields) != 2 {
			t.Fatalf("expected Sub to have 2 distinct #x fields (Base + Sub), got %+v", subTD)
		}
		if subTD.Fields[0].Name == subTD.Fields[1].Name || subTD.Fields[0].Index == subTD.Fields[1].Index {
			t.Fatalf("expected distinct field names and indices for Base.#x and Sub.#x, got %+v", subTD.Fields)
		}
		baseFn := findHirFn(t, r1.Program, "Base#getBase")
		subFn := findHirFn(t, r1.Program, "Sub#getSub")
		if baseFn.Body[0].Expr.FieldIndex != 0 || subFn.Body[0].Expr.FieldIndex != 1 {
			t.Fatalf("expected Base#getBase fieldIndex=0 and Sub#getSub fieldIndex=1, got base=%d sub=%d",
				baseFn.Body[0].Expr.FieldIndex, subFn.Body[0].Expr.FieldIndex)
		}

		distinctTypeSrc := strings.Join([]string{
			`class Base { #x: string = "hi"; #m(): string { return this.#x; } useBase(): string { return this.#m(); } }`,
			`export class Sub extends Base { #x: i32 = 2 as i32; #m(): i32 { return this.#x; } useSub(): i32 { return this.#m(); } }`,
		}, "\n")
		r2 := compileHirTest(t, inputFile{Path: "/src/r78_priv2.ts", Content: distinctTypeSrc})
		if r2.Status != "ok" || r2.Program == nil {
			t.Fatalf("expected distinct-type #x/#m in Base and Sub to compile cleanly, got %+v", r2.Diagnostics)
		}
	})

	// 2. HIGH-2: Builtin readonly properties (`ReadonlyArray.length`, `Handle.index`/`generation`, `string.length`) cannot satisfy mutable interface fields.
	t.Run("builtin_readonly_properties_reject_mutable_interface", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"readonly_array_length", `interface MutLen { length: u32; } export function f(arr: readonly i32[]): void { const m: MutLen = arr; m.length = 0 as u32; }`},
			{"handle_index", `class Item { v: i32 = 1 as i32; } interface MutHandle { index: u32; generation: u32; } export function f(h: Handle<Item>): void { const m: MutHandle = h; m.index = 99 as u32; }`},
			{"string_length", `interface MutLen { length: i32; } export function f(s: string): void { const m: MutLen = s; m.length = 0 as i32; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r78_h2.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected readonly->mutable rejection, got ok", bc.name)
				}
			})
		}
		// Positive control: readonly interface fields remain accepted.
		okSrc := `interface RoLen { readonly length: u32; } export function f(arr: readonly i32[]): u32 { const m: RoLen = arr; return m.length; }`
		if okR := compileHirTest(t, inputFile{Path: "/src/r78_h2_ok.ts", Content: okSrc}); okR.Status != "ok" {
			t.Fatalf("expected readonly interface field to accept ReadonlyArray, got %+v", okR.Diagnostics)
		}
	})

	// 3. HIGH-3: `ReadSpan<T>` / `Span<T>` / `StringView` return non-escape check covers callbacks, interface methods, and `declare` externs.
	t.Run("span_return_escape_rejected_in_callbacks_interfaces_and_externs", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"callback_param", `export function f(cb: () => ReadSpan<i32>): i32 { const sp = cb(); return sp[0]; }`},
			{"iface_method", `interface SpanSource { getSpan(): ReadSpan<i32>; } export function f(s: SpanSource): i32 { const sp = s.getSpan(); return sp[0]; }`},
			{"ambient_declare", `declare function extSpan(): ReadSpan<i32>; export function f(): i32 { const sp = extSpan(); return sp[0]; }`},
			{"callback_string_view", `export function f(cb: () => StringView): u32 { const sv = cb(); return sv.byteLength; }`},
			{"uncalled_ambient_span", `declare function extMut(): Span<i8>; export function f(): i8 { return 1 as i8; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r78_h3.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-span-escape, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-span-escape" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-span-escape, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
	})

	// 4. HIGH-4: User declarations shadowing prelude builtins (`ReadSpan`, `i32`, `Set`, `Map`) are never hijacked.
	t.Run("prelude_symbol_ownership_prevents_user_shadow_hijack", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"user_ReadSpan_class", `class ReadSpan<T> { x: T; constructor(v: T) { this.x = v; } } export function f(): ReadSpan<i32> { return new ReadSpan<i32>(1 as i32); }`},
			{"local_i32_alias", `export function f(): string { type i32 = string; const x: i32 = "hello"; return x; }`},
			{"user_Map_class", `class Map<K, V> { k: K; v: V; constructor(k: K, v: V) { this.k = k; this.v = v; } } export function f(): i32 { const m = new Map<i32, bool>(7 as i32, true); return m.k; }`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r78_h4.ts", Content: tc.src})
				if r.Status != "ok" || r.Program == nil {
					t.Fatalf("%s: expected user-shadowed declaration to compile cleanly, got %+v", tc.name, r.Diagnostics)
				}
			})
		}
		setSrc := strings.Join([]string{
			`class Set<T> { size: i32 = 123 as i32; val: T; constructor(v: T) { this.val = v; } }`,
			`export function f(): i32 { const s = new Set<i32>(7 as i32); return s.size; }`,
		}, "\n")
		rSet := compileHirTest(t, inputFile{Path: "/src/r78_h4_set.ts", Content: setSrc})
		if rSet.Status != "ok" || rSet.Program == nil {
			t.Fatalf("user class Set<T> failed: %+v", rSet.Diagnostics)
		}
		if len(rSet.Program.Types) == 0 {
			t.Fatalf("expected user class Set<T> to emit monomorphized class type, got empty Types")
		}
		raw, _ := json.Marshal(findHirFn(t, rSet.Program, "f").Body)
		if strings.Contains(string(raw), `"set_op"`) {
			t.Fatalf("user class Set<T> must not be hijacked into builtin set_op, got %s", string(raw))
		}
	})

	// 5. MEDIUM-5: Union-inside-intersection `(A | B) & C` distributes cleanly.
	t.Run("union_inside_intersection_distributes", func(t *testing.T) {
		src := `type A = { a: i32 }; type B = { b: string }; export function f(x: (A | B) & { c: bool }): bool { return x.c; }`
		r := compileHirTest(t, inputFile{Path: "/src/r78_m5.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected (A | B) & { c: bool } to compile cleanly, got %+v", r.Diagnostics)
		}
	})

	// 6. MEDIUM-6: Ordering comparisons (`<`, `<=`, `>`, `>=`) rejected on `bool` operands.
	t.Run("ordering_comparisons_reject_bool", func(t *testing.T) {
		for _, op := range []string{"<", "<=", ">", ">="} {
			t.Run("op_"+op, func(t *testing.T) {
				src := fmt.Sprintf(`export function f(a: bool, b: bool): bool { return a %s b; }`, op)
				r := compileHirTest(t, inputFile{Path: "/src/r78_m6.ts", Content: src})
				if r.Status != "error" {
					t.Fatalf("expected bool %s bool to be rejected, got ok", op)
				}
			})
		}
	})

	// 7. MEDIUM-7: LSP hot-reload tracks `export default () => ...` and completions include in-scope parameters and locals.
	t.Run("lsp_export_assignment_and_local_scope_completions", func(t *testing.T) {
		v1 := `export default (x: i32): i32 => x;`
		v2 := `export default (x: f64): f64 => x;`
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r78_def.ts",
			Files: map[string]string{"/src/r78_def.ts": v1},
		})
		if r1.Signatures["default"] == "" {
			t.Fatalf("expected ExportAssignment arrow signature under 'default', got %+v", r1.Signatures)
		}
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r78_def.ts",
			Files:          map[string]string{"/src/r78_def.ts": v2},
			PrevSignatures: r1.Signatures,
		})
		foundWarn := false
		for _, d := range r2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("expected r09-hot-reload-signature-change for ExportAssignment default arrow, got %+v", r2.Diagnostics)
		}

		compSrc := `export function test(myParam: i32): i32 { const myLocalVar: i32 = 10 as i32; return my }`
		col := strings.Index(compSrc, "return my") + len("return my")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r78_comp.ts", Line: 0, Character: col,
			Files: map[string]string{"/src/r78_comp.ts": compSrc},
		})
		labels := map[string]bool{}
		for _, it := range compResp.Completions {
			labels[it.Label] = true
		}
		if !labels["myParam"] || !labels["myLocalVar"] {
			t.Fatalf("expected local completions to include myParam and myLocalVar, got %+v", compResp.Completions)
		}
	})
}
