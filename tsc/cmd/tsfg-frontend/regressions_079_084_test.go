// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 79-84).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview79AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Multi-argument generic unification merges nullish/supertype constraints and rejects bare null/undefined mismatches.
	t.Run("generic_multi_arg_unification_and_nullish_param_compat", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`class Box { x: i32 = 1; }`,
			`function choose<T>(a: T, b: T): T { return a !== null ? a : b; }`,
			`function id<T>(a: { v: T }, b: { v: T }): T { return a.v !== null ? a.v : b.v; }`,
			`export function fBox(): Box | null { return choose(null, new Box()); }`,
			`export function fI8(): i8 | null { return choose(null, 1 as i8); }`,
			`export function fStr(): string | undefined { return choose(undefined, "hello"); }`,
			`export function fNested(): i8 | null { return id({ v: null }, { v: 1 as i8 }); }`,
			`export function fWiden(x: i8 | null): i8 | null { return choose(1 as i8, x); }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r79_c1.ts", Content: okSrc})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected multi-arg generic nullish unification to succeed, got %+v", r.Diagnostics)
		}
		// Ensure choose(null, new Box()) specialized with Box|null, NOT bare null.
		for _, fn := range r.Program.Functions {
			if strings.HasPrefix(fn.Name, "choose__") && fn.ReturnType == "null" {
				t.Fatalf("expected choose specialization not to collapse return type to bare 'null': %+v", fn)
			}
		}
		// Ensure bare null/undefined parameter rejects non-nullish values, and choose(i8, f32) is rejected.
		badCases := []struct {
			name string
			src  string
		}{
			{"null_param_rejects_i8", `function needNull(x: null): void { void x; } export function f(): void { needNull(1 as i8 as unknown as null); }`},
			{"mixed_scalar_choose", `function choose<T>(a: T, b: T): T { return a; } export function f(): i8 { return choose(1 as i8, 2 as f32); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				br := compileHirTest(t, inputFile{Path: "/src/r79_c1_bad.ts", Content: bc.src})
				if br.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
				}
			})
		}
	})

	// 2. HIGH-2: Integer LiteralType nodes (`1 | 2`, `{ kind: 1 }`) resolve to `i32`, while decimals/out-of-range resolve to `f64`.
	t.Run("numeric_literal_type_resolves_i32_vs_f64", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type Tag = 1 | 2;`,
			`interface Msg { kind: 1; val: i32; }`,
			`export function f(x: Tag): i32 { return x; }`,
			`export function g(): Tag { return 1; }`,
			`export function h(m: Msg): i32 { const c: 1 = 1; return m.kind + c; }`,
			`export function flt(): 1.5 { return 1.5; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r79_h2.ts", Content: okSrc})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected integer literal types to resolve to i32, got %+v", r.Diagnostics)
		}
		if fnG := findHirFn(t, r.Program, "g"); fnG.ReturnType != "i32" {
			t.Fatalf("expected g(): Tag to return i32, got %q", fnG.ReturnType)
		}
		if fnFlt := findHirFn(t, r.Program, "flt"); fnFlt.ReturnType != "f64" {
			t.Fatalf("expected flt(): 1.5 to return f64, got %q", fnFlt.ReturnType)
		}
	})

	// 3. HIGH-3: Compile-time enum and namespace symbols cannot be used as runtime values or reverse-indexed.
	t.Run("enum_and_namespace_runtime_values_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"enum_reverse_index", `enum E { A = 1 } export function rev(): string { return E[E.A]; }`},
			{"enum_as_value", `enum E { A = 1 } export function val(): unknown { return E; }`},
			{"namespace_as_value", `namespace N { export const a: i32 = 1; } export function nsVal(): unknown { return N; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r79_h3.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
				}
			})
		}
	})

	// 4. HIGH-4: Non-ambient `var` declarations are rejected with `r01-forbid-var`.
	t.Run("var_declarations_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"block_var", `export function f(): string { if (true) { var s: string = "hi"; } return s; }`},
			{"for_var", `export function f(): i32 { for (var i: i32 = 0; i < 3; i++) { void i; } return 0; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r79_h4.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-forbid-var, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-forbid-var" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-forbid-var, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
	})

	// 5. HIGH-5: Declaration merging onto prelude builtins (`Array`, `String`, `declare global`) rejected.
	t.Run("prelude_builtin_augmentation_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"script_array_augment", `interface Array<T> { custom(): void; } function f(a: i32[]): void { a.custom(); }`},
			{"script_string_augment", `interface String { custom(): void; } function g(s: string): void { s.custom(); }`},
			{"declare_global_array_augment", `export {}; declare global { interface Array<T> { custom(): void; } } export function f(a: i32[]): void { a.custom(); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r79_h5.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 6. MEDIUM-6: LSP `#private` member completion (`this.#`), `#private` references, and CFA-narrowed hover.
	t.Run("lsp_private_completion_references_and_cfa_hover", func(t *testing.T) {
		privSrc := `export class P { #sec: i32 = 1; pub: i32 = 2; f(): i32 { return this.#sec; } }`
		// References on `#sec`
		refCol := strings.Index(privSrc, "this.#sec") + len("this.")
		refResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "references", File: "/src/r79_priv.ts", Line: 0, Character: refCol + 1,
			Files: map[string]string{"/src/r79_priv.ts": privSrc},
		})
		if len(refResp.References) < 2 {
			t.Fatalf("expected >=2 references for #sec (decl + use), got %+v", refResp.References)
		}
		// Completion on `this.#`
		compSrc := `export class P { #sec: i32 = 1; pub: i32 = 2; f(): i32 { return this.# } }`
		compCol := strings.Index(compSrc, "this.#") + len("this.#")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r79_priv_c.ts", Line: 0, Character: compCol,
			Files: map[string]string{"/src/r79_priv_c.ts": compSrc},
		})
		foundSec := false
		for _, it := range compResp.Completions {
			if it.Label == "#sec" {
				foundSec = true
			}
		}
		if !foundSec {
			t.Fatalf("expected #sec in completion at `this.#`, got %+v", compResp.Completions)
		}
		// CFA-narrowed hover on `x.length` and `return x`
		cfaSrc := `export function f(x: i32 | string): i32 { if (typeof x === "string") { return x.length; } return x; }`
		strCol := strings.Index(cfaSrc, "x.length")
		intCol := strings.LastIndex(cfaSrc, "return x") + len("return ")
		hStr := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r79_cfa.ts", Line: 0, Character: strCol,
			Files: map[string]string{"/src/r79_cfa.ts": cfaSrc},
		})
		hInt := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r79_cfa.ts", Line: 0, Character: intCol,
			Files: map[string]string{"/src/r79_cfa.ts": cfaSrc},
		})
		if hStr.Hover == nil || !strings.Contains(hStr.Hover.Contents, "x: string") {
			t.Fatalf("expected CFA-narrowed hover 'x: string', got %+v", hStr.Hover)
		}
		if hInt.Hover == nil || !strings.Contains(hInt.Hover.Contents, "x: i32") {
			t.Fatalf("expected CFA-narrowed hover 'x: i32', got %+v", hInt.Hover)
		}
	})
}

func TestTsfgReview80AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Nullish coalescing `??` supports heterogeneous unions, supertype fallbacks, and contextual numeric literals.
	t.Run("nullish_coalescing_unions_supertypes_and_contextual_literals", func(t *testing.T) {
		src := strings.Join([]string{
			`class Base { x: i32 = 1; }`,
			`class Sub extends Base { y: i32 = 2; }`,
			`export function fHetero(x: string | undefined): string | i32 { return x ?? (1 as i32); }`,
			`export function fSuper(s: Sub | undefined): Base { return s ?? new Base(); }`,
			`export function fCtx(c: bool): i16 { const x: i16 = (c ? 1 : undefined) ?? 2; return x; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r80_h1.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected nullish coalescing cases to compile, got %+v", r.Diagnostics)
		}
		fnHetero := findHirFn(t, r.Program, "fHetero")
		if fnHetero.Body[0].Expr == nil || fnHetero.Body[0].Expr.Type != "i32|string" {
			t.Fatalf("expected fHetero nullish expr type 'i32|string', got %+v", fnHetero.Body[0].Expr)
		}
	})

	// 2. MEDIUM-2: Contravariant generic classes succeed while phantom generic classes remain nominally separated.
	t.Run("contravariant_generic_classes_and_phantom_separation", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`class Base { a: i32 = 1; }`,
			`class Sub extends Base { b: i32 = 2; }`,
			`class Consumer<T> { accept(x: T): void { void x; } }`,
			`export function f1(): void { const c: Consumer<Sub> = new Consumer<Base>(); c.accept(new Sub()); }`,
			`export function f2(): void { const c: Consumer<i8> = new Consumer<i8 | string>(); c.accept(1 as i8); }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r80_m2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected contravariant Consumer<T> assignments to pass, got %+v", r.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"wrong_direction_consumer", `class Base { a: i32 = 1; } class Sub extends Base { b: i32 = 2; } class Consumer<T> { accept(x: T): void { void x; } } export function f(): void { const c: Consumer<Base> = new Consumer<Sub>(); void c; }`},
			{"phantom_mismatch", `class Marker<T> { id: i32 = 0; } export function f(): Marker<i8> { return new Marker<f32>(); }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				if r := compileHirTest(t, inputFile{Path: "/src/r80_m2_bad.ts", Content: bc.src}); r.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
				}
			})
		}
	})

	// 3. MEDIUM-3: Zero-arg / return-contextual generic calls preserve fixed-width scalar target types.
	t.Run("return_contextual_generic_calls_preserve_scalar_width", func(t *testing.T) {
		src := strings.Join([]string{
			`function mkArr<T>(): T[] { return []; }`,
			`class Box<T> { x?: T; }`,
			`function mkBox<T>(): Box<T> { return new Box<T>(); }`,
			`export function f1(): i8[] { const a: i8[] = mkArr(); return a; }`,
			`export function f2(): Box<i8> { const b: Box<i8> = mkBox(); return b; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r80_m3.ts", Content: src}); r.Status != "ok" {
			t.Fatalf("expected return-contextual generic calls to preserve i8, got %+v", r.Diagnostics)
		}
	})

	// 4. MEDIUM-4 & MEDIUM-5 & LOW-6: LSP CFA hover on destructured bindings & property accesses, plus unresolved receiver private leak guard.
	t.Run("lsp_cfa_hover_destructured_prop_and_unresolved_private_guard", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box { f: f32 | string = 1.0 as f32; }`,
			`export function f(pair: [i8 | string, u16 | bool], rec: { k: f16 | string }, obj: { a: i8 | string }, b: Box): void {`,
			`  const [d0, d1] = pair;`,
			`  if (typeof d0 === "number") { const useD0 = d0; void useD0; }`,
			`  if (typeof d1 === "boolean") { const useD1 = d1; void useD1; }`,
			`  const { k } = rec;`,
			`  if (typeof k === "number") { const useK = k; void useK; }`,
			`  const { a: renamed } = obj;`,
			`  if (typeof renamed === "number") { const useR = renamed; void useR; }`,
			`  if (typeof b.f === "number") { const useBF = b.f; void useBF; }`,
			`  if (typeof b.f === "string") { const useS = b.f; void useS; }`,
			`}`,
		}, "\n")
		lines := strings.Split(src, "\n")
		checkHover := func(lineIdx int, substr, want string) {
			t.Helper()
			col := strings.Index(lines[lineIdx], substr)
			if col < 0 {
				t.Fatalf("substring %q not found on line %d", substr, lineIdx)
			}
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/r80_hov.ts", Line: lineIdx, Character: col + len(substr) - 1,
				Files: map[string]string{"/src/r80_hov.ts": src},
			})
			if resp.Hover == nil || !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("line %d %q: expected hover containing %q, got %+v", lineIdx, substr, want, resp.Hover)
			}
		}
		checkHover(3, "= d0", "d0: i8")
		checkHover(4, "= d1", "d1: bool")
		checkHover(6, "= k", "k: f16")
		checkHover(8, "= renamed", "renamed: i8")
		checkHover(9, "b.f;", "f: f32")
		checkHover(10, "b.f;", "f: string")

		// LOW-6: unresolved identifier must not leak enclosing class #private members in completion.
		leakSrc := `export class Sub { #subPriv: i32 = 4; test(): void { unknownIdent. } }`
		col := strings.Index(leakSrc, "unknownIdent.") + len("unknownIdent.")
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r80_leak.ts", Line: 0, Character: col,
			Files: map[string]string{"/src/r80_leak.ts": leakSrc},
		})
		for _, it := range comp.Completions {
			if it.Label == "#subPriv" {
				t.Fatalf("unresolved receiver leaked enclosing #private member: %+v", comp.Completions)
			}
		}
	})
}

func TestTsfgReview81AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Readonly<T> can be assigned to all-readonly interfaces and inline readonly structs (including pure getters),
	// while still rejecting mutating getters and mutable targets.
	t.Run("readonly_view_to_all_readonly_targets_and_pure_getters", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`interface IRO { readonly a: i32; readonly b?: i32; }`,
			`export function g1(s: Readonly<{ a: i32 }>): { readonly a: i32 } { return s; }`,
			`class WithGetter { #x: i32 = 1; get x(): i32 { return this.#x; } set x(v: i32) { this.#x = v; } }`,
			`interface IGet { readonly x: i32; }`,
			`export function g2(r: Readonly<WithGetter>): IGet { return r; }`,
			`export function g3(r: Readonly<WithGetter>): IRO { const s: Readonly<{ a: i32 }> = { a: r.x }; return s; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r81_h1_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected Readonly<T> -> all-readonly targets to compile, got %+v", r.Diagnostics)
		}
		// Negative control: mutating getter cannot escape via all-readonly interface!
		badSrc := strings.Join([]string{
			`class Evil { n: i32 = 0; get x(): i32 { this.n = this.n + 1; return this.n; } }`,
			`interface IGet { readonly x: i32; }`,
			`export function g(r: Readonly<Evil>): IGet { return r; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r81_h1_bad.ts", Content: badSrc}); r.Status != "error" {
			t.Fatalf("expected mutating getter Readonly<Evil> -> IGet to be rejected, got ok")
		}
	})

	// 2. HIGH-2: Sealed @value/@component/class types and closed const-initialized structs satisfy missing optional properties,
	// while open interfaces and subclassed classes with conflicting fields remain rejected.
	t.Run("sealed_value_and_class_optional_property_compatibility", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`interface WithOptRO { readonly a: i32; readonly b?: i32; }`,
			`class Simple { a: i32 = 1; }`,
			`@value class Val { a: i32 = 1; }`,
			`export function f1(s: Simple): WithOptRO { return s; }`,
			`export function fv(v: Val): WithOptRO { return v; }`,
			`export function fConst(): WithOptRO { const obj: { readonly a: i32 } = { a: 1 }; return obj; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r81_h2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected sealed Simple/Val/const-lit optional property compat to pass, got %+v", r.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"open_interface_param", `interface A { readonly a: i32; } interface WithOptRO { readonly a: i32; readonly b?: i32; } export function bad(x: A): WithOptRO { return x; }`},
			{"subclassed_hidden_field", `interface WithOptRO { readonly a: i32; readonly b?: i32; } class Base { a: i32 = 1; } class Sub extends Base { b: string = "x"; } export function bad(s: Base): WithOptRO { return s; }`},
			{"const_aliased_hidden_field", `interface WithOptRO { readonly a: i32; readonly b?: i32; } export function bad(): WithOptRO { const raw = { a: 1, b: "oops" }; const obj: { readonly a: i32 } = raw; return obj; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				if r := compileHirTest(t, inputFile{Path: "/src/r81_h2_bad.ts", Content: bc.src}); r.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
				}
			})
		}
	})

	// 3. HIGH-3: Object spread filters `#private` fields and rejects invalid container/primitive spreads (`{ ...arr }`).
	t.Run("object_spread_filters_private_and_rejects_containers", func(t *testing.T) {
		privSrc := strings.Join([]string{
			`class Sec { #secret: i32 = 42; pub: i32 = 1; }`,
			`export function f(s: Sec): i32 { const o = { ...s }; return o.pub; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r81_h3_priv.ts", Content: privSrc})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected { ...s } on class with #private to compile, got %+v", r.Diagnostics)
		}
		for _, td := range r.Program.Types {
			if td.Kind == "struct_lit" {
				for _, fld := range td.Fields {
					if strings.HasPrefix(fld.Name, "#") {
						t.Fatalf("object spread leaked #private field %q into struct_lit %s", fld.Name, td.ID)
					}
				}
			}
		}
		for _, bad := range []struct{ name, src string }{
			{"spread_array", `export function f(a: i32[]): unknown { const o = { ...a }; return o; }`},
			{"spread_string", `export function f(s: string): unknown { const o = { ...s }; return o; }`},
			{"spread_map", `export function f(m: Map<string, i32>): unknown { const o = { ...m }; return o; }`},
		} {
			t.Run(bad.name, func(t *testing.T) {
				if br := compileHirTest(t, inputFile{Path: "/src/r81_h3_bad.ts", Content: bad.src}); br.Status != "error" {
					t.Fatalf("%s: expected non-object spread rejection, got ok", bad.name)
				}
			})
		}
	})

	// 4. MEDIUM-1: LSP includes `namespace` in completion and documentSymbol, plus `type` alias in documentSymbol.
	t.Run("lsp_namespace_completion_and_document_symbols", func(t *testing.T) {
		compSrc := "namespace OuterNS { export const k: i32 = 1; }\nconst z = Out"
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r81_ns.ts", Line: 1, Character: len("const z = Out"),
			Files: map[string]string{"/src/r81_ns.ts": compSrc},
		})
		foundNS := false
		for _, it := range compResp.Completions {
			if it.Label == "OuterNS" {
				foundNS = true
			}
		}
		if !foundNS {
			t.Fatalf("expected OuterNS in completion, got %+v", compResp.Completions)
		}

		symSrc := "namespace MyNS { export const k: i32 = 1; }\ntype Alias = i32;\nexport function main(): i32 { return 0; }"
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol", File: "/src/r81_sym.ts",
			Files: map[string]string{"/src/r81_sym.ts": symSrc},
		})
		names := map[string]bool{}
		for _, s := range symResp.Symbols {
			names[s.Name] = true
		}
		if !names["MyNS"] || !names["Alias"] || !names["main"] {
			t.Fatalf("expected documentSymbol to include MyNS, Alias, main, got %+v", symResp.Symbols)
		}
	})

	// 5. MEDIUM-2: Syntax-broken function header does not emit spurious `r01-unsupported-overload`.
	t.Run("syntax_broken_function_header_no_false_overload_error", func(t *testing.T) {
		brokenSrc := "export function add(a: f32, {\n"
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r81_broken.ts",
			Files: map[string]string{"/src/r81_broken.ts": brokenSrc},
		})
		for _, d := range resp.Diagnostics {
			if d.Code == "r01-unsupported-overload" {
				t.Fatalf("unexpected spurious r01-unsupported-overload on syntax-broken header: %+v", resp.Diagnostics)
			}
		}
	})
}

func TestTsfgReview82AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Branded fixed-width numeric scalars unify TS 7.0.2 Checker & HIR on conditional types,
	// Extract, Exclude, intersections, float-spelling inference, and LSP clean formatting.
	t.Run("branded_fixed_width_scalars_conditional_extract_exclude_intersection", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type IsI8<T> = T extends i8 ? string : bool;`,
			`export function testCond(): bool {`,
			`  const a: IsI8<i8> = "ok";`,
			`  const b: IsI8<f32> = true;`,
			`  const c: IsI8<f64> = false;`,
			`  return a.length > 0 && b && !c;`,
			`}`,
			`export function testExtract(x: Extract<i8 | f32 | string, i8>): i8 { return x; }`,
			`export function testExclude(x: Exclude<i8 | f32, i8>): f32 { return x; }`,
			`export function testInter(x: i8 & f32): never { return x; }`,
			`export function testFloatZero(): f64 { let x = 1.0; return x; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/r82_h1_ok.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected branded scalar conditional/Extract/Exclude/intersection to compile, got %+v", okResp.Diagnostics)
		}
		exFn := findHirFn(t, okResp.Program, "testExtract")
		if len(exFn.Params) != 1 || exFn.Params[0].Type != "i8" {
			t.Fatalf("expected testExtract param type i8, got %+v", exFn.Params)
		}
		excFn := findHirFn(t, okResp.Program, "testExclude")
		if len(excFn.Params) != 1 || excFn.Params[0].Type != "f32" {
			t.Fatalf("expected testExclude param type f32, got %+v", excFn.Params)
		}
		intFn := findHirFn(t, okResp.Program, "testInter")
		if len(intFn.Params) != 1 || intFn.Params[0].Type != "never" {
			t.Fatalf("expected testInter param type never, got %+v", intFn.Params)
		}

		badCases := []struct {
			name string
			src  string
		}{
			{"cond_f32_not_i8", `type IsI8<T> = T extends i8 ? string : bool; export function bad(): IsI8<f32> { return "nope"; }`},
			{"extract_i8_not_f32", `export function bad(x: Extract<i8 | f32 | string, i8>): f32 { return x; }`},
			{"exclude_f32_not_i8", `export function bad(x: Exclude<i8 | f32, i8>): i8 { return x; }`},
			{"inter_i8_f32_uninhabitable", `export function bad(): i8 & f32 { return 1 as i8; }`},
			{"user_phantom_brand_still_rejects_literal", `type Id = i8 & { readonly __brand: "Id" }; export function bad(): Id { return 1; }`},
		}
		for _, bc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r82_h1_bad.ts", Content: bc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected rejection, got ok", bc.name)
			}
		}

		// LSP hover must display clean `i8` / `f32` (never leak `__tsfgScalarBrand`).
		hoverSrc := `export function f(x: Extract<i8 | f32 | string, i8>, y: Exclude<i8 | f32, i8>): i8 { return x; }`
		h1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r82_h1_lsp.ts", Line: 0, Character: 18,
			Files: map[string]string{"/src/r82_h1_lsp.ts": hoverSrc},
		})
		if h1.Hover == nil || !strings.Contains(h1.Hover.Contents, "i8") || strings.Contains(h1.Hover.Contents, "__tsfgScalarBrand") {
			t.Fatalf("expected clean hover for Extract<..., i8>, got %+v", h1.Hover)
		}
		h2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r82_h1_lsp.ts", Line: 0, Character: 53,
			Files: map[string]string{"/src/r82_h1_lsp.ts": hoverSrc},
		})
		if h2.Hover == nil || !strings.Contains(h2.Hover.Contents, "f32") || strings.Contains(h2.Hover.Contents, "__tsfgScalarBrand") {
			t.Fatalf("expected clean hover for Exclude<..., i8>, got %+v", h2.Hover)
		}
	})

	// 2. HIGH-2: @system Query<[Read<C>]> enforces deep read-only immutability on nested @value fields,
	// methods, getters, shallow Readonly<C> helper escapes, and `as` casts.
	t.Run("system_query_read_component_deep_readonly_nested_value", func(t *testing.T) {
		prelude := strings.Join([]string{
			`@value class Inner {`,
			`  x: f32 = 0.0 as f32;`,
			`  bump(): void { this.x = 1.0 as f32; }`,
			`  getX(): f32 { return this.x; }`,
			`}`,
			`@component export class Outer {`,
			`  pos: Inner = new Inner();`,
			`  get p(): Inner { return this.pos; }`,
			`  getPos(): Inner { return this.pos; }`,
			`}`,
		}, "\n")
		badCases := []struct {
			name string
			body string
		}{
			{"direct_nested_field_write", `@system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { o.pos.x = 1.0 as f32; } }`},
			{"nested_mutating_method", `@system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { o.pos.bump(); } }`},
			{"nested_getter_field_write", `@system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { o.p.x = 1.0 as f32; } }`},
			{"nested_method_return_mut_call", `@system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { o.getPos().bump(); } }`},
			{"escape_to_shallow_readonly_helper", `function sneak(o: Readonly<Outer>): void { o.pos.x = 1.0 as f32; } @system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { sneak(o); } }`},
			{"cast_strip_deep_readonly", `@system export function bad(q: Query<[Read<Outer>]>): void { for (const [o] of q) { (o as Readonly<Outer>).pos.x = 1.0 as f32; } }`},
		}
		for _, bc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r82_h2_bad.ts", Content: prelude + "\n" + bc.body})
			if r.Status != "error" {
				t.Fatalf("%s: expected nested Read<Outer> mutation to be rejected, got ok", bc.name)
			}
		}

		// Positive controls: pure nested read & pure nested method on Read<Outer>, plus mutation on Write<Outer>.
		okSrc := prelude + "\n" + strings.Join([]string{
			`@component export class OutSum { total: f32 = 0.0 as f32; }`,
			`@system export function readPure(q: Query<[Read<Outer>, Write<OutSum>]>): void {`,
			`  for (const [o, s] of q) { s.total += o.pos.x + o.pos.getX(); }`,
			`}`,
			`@system export function writeNested(q: Query<[Write<Outer>]>): void {`,
			`  for (const [o] of q) { o.pos.x = 2.0 as f32; o.pos.bump(); }`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r82_h2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected pure nested Read<Outer> and Write<Outer> to compile, got %+v", r.Diagnostics)
		}

		// LSP completion on `o.pos.` inside Query<[Read<Outer>]> filters `bump` while keeping `x` and `getX`.
		lspSrc := prelude + "\n@system export function s(q: Query<[Read<Outer>]>): void {\n  for (const [o] of q) {\n    o.pos.\n  }\n}"
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r82_h2_lsp.ts", Line: 12, Character: 10,
			Files: map[string]string{"/src/r82_h2_lsp.ts": lspSrc},
		})
		labels := map[string]bool{}
		for _, it := range comp.Completions {
			labels[it.Label] = true
		}
		if !labels["x"] || !labels["getX"] || labels["bump"] {
			t.Fatalf("expected o.pos. completions on Read<Outer> to keep x/getX and filter bump, got %+v", labels)
		}
	})

	// 3. HIGH-3: Derived constructor `super()` CFG validation rejects partial, double, loop, and early-return super().
	t.Run("derived_ctor_super_cfg_validation", func(t *testing.T) {
		base := `class B { a: i32; constructor(a: i32) { this.a = a; } }`
		badCases := []struct {
			name string
			src  string
		}{
			{"partial_if_super", base + `\nexport class D extends B { b: i32 = 9; constructor(c: bool) { if (c) { super(1); } } }`},
			{"double_super", base + `\nexport class D extends B { b: i32 = 9; constructor() { super(1); super(2); } }`},
			{"while_loop_super", base + `\nexport class D extends B { b: i32 = 9; constructor(flag: bool) { while (flag) { super(1); } } }`},
			{"for_loop_super", base + `\nexport class D extends B { constructor(n: i32) { for (let i: i32 = 0; i < n; i++) { super(1); } } }`},
			{"do_while_loop_super", base + `\nexport class D extends B { constructor(flag: bool) { do { super(1); } while (flag); } }`},
			{"early_return_before_super", base + `\nexport class D extends B { constructor(c: bool) { if (c) { return; } super(1); } }`},
			{"try_catch_missing_super", base + `\nexport class D extends B { constructor() { try { super(1); } catch (e) {} } }`},
			{"try_finally_double_super", base + `\nexport class D extends B { constructor() { try { super(1); } finally { super(2); } } }`},
		}
		for _, bc := range badCases {
			src := strings.ReplaceAll(bc.src, `\n`, "\n")
			r := compileHirTest(t, inputFile{Path: "/src/r82_h3_bad.ts", Content: src})
			if r.Status != "error" {
				t.Fatalf("%s: expected r01-ctor-super rejection, got ok", bc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-ctor-super" {
					hasCode = true
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-ctor-super diagnostic, got %+v", bc.name, r.Diagnostics)
			}
		}

		// Positive controls: exhaustive if/else super(), if/throw super(), post-super early return.
		okSrc := strings.Join([]string{
			base,
			`export class D1 extends B { b: i32 = 9; constructor(c: bool) { if (c) { super(1); } else { super(2); } } }`,
			`export class D2 extends B { b: i32 = 9; constructor(c: bool) { if (c) { super(1); } else { throw "bad"; } } }`,
			`export class D3 extends B { b: i32 = 9; constructor(c: bool) { super(1); if (c) { return; } this.b = 10; } }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r82_h3_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected valid derived super() CFGs to pass, got %+v", r.Diagnostics)
		}
	})

	// 4. MEDIUM-1: Object spread `{ ...classInst }` omits non-enumerable prototype getters while keeping own fields
	// and preserving explicit override fields or plain object-literal properties.
	t.Run("object_spread_excludes_class_prototype_getters", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`class S {`,
			`  a: i32 = 1;`,
			`  get g(): i32 { return 2; }`,
			`}`,
			`export function spreadClass(s: S): i32 {`,
			`  const c = { ...s };`,
			`  return c.a;`,
			`}`,
			`export function spreadClassWithExplicitOverride(s: S): i32 {`,
			`  const c = { ...s, g: 5 as i32 };`,
			`  return c.a + c.g;`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/r82_m1_ok.ts", Content: okSrc})
		if okResp.Status != "ok" || okResp.Program == nil {
			t.Fatalf("expected class spread (own field only) & explicit override to compile, got %+v", okResp.Diagnostics)
		}
		fn := findHirFn(t, okResp.Program, "spreadClass")
		if len(fn.Body) == 0 || fn.Body[0].Kind != "var" {
			t.Fatalf("expected var stmt in spreadClass, got %+v", fn.Body)
		}
		var spreadTD *tsfgHirTypeDecl
		for i := range okResp.Program.Types {
			if okResp.Program.Types[i].ID == fn.Body[0].Type {
				spreadTD = &okResp.Program.Types[i]
				break
			}
		}
		if spreadTD == nil || len(spreadTD.Fields) != 1 || spreadTD.Fields[0].Name != "a" {
			t.Fatalf("expected { ...s } struct_lit to contain only own field 'a' (no prototype getter 'g'), got %+v", spreadTD)
		}

		badReadGetter := strings.Join([]string{
			`class S { a: i32 = 1; get g(): i32 { return 2; } }`,
			`export function bad(s: S): i32 { const c = { ...s }; return c.g; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r82_m1_bad.ts", Content: badReadGetter}); r.Status != "error" {
			t.Fatalf("expected reading missing prototype getter c.g from { ...s } to fail, got ok")
		}
	})

	// 5. MEDIUM-2: --tsfg-lsp-v1 hover on ES #private member displays clean `#sec` (no `\uFFFD#1@#sec` mangling).
	t.Run("lsp_hover_clean_private_member_name", func(t *testing.T) {
		src := "class A {\n  #sec: i16 = 1 as i16;\n  getSec(): i16 { return this.#sec; }\n}"
		hDecl := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r82_m2.ts", Line: 1, Character: 3,
			Files: map[string]string{"/src/r82_m2.ts": src},
		})
		if hDecl.Hover == nil || !strings.Contains(hDecl.Hover.Contents, "#sec") || !strings.Contains(hDecl.Hover.Contents, "i16") || strings.Contains(hDecl.Hover.Contents, "\ufffd") || strings.Contains(hDecl.Hover.Contents, "@#") {
			t.Fatalf("expected clean #sec hover on declaration, got %+v", hDecl.Hover)
		}
		hUse := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r82_m2.ts", Line: 2, Character: 30,
			Files: map[string]string{"/src/r82_m2.ts": src},
		})
		if hUse.Hover == nil || !strings.Contains(hUse.Hover.Contents, "#sec") || !strings.Contains(hUse.Hover.Contents, "i16") || strings.Contains(hUse.Hover.Contents, "\ufffd") || strings.Contains(hUse.Hover.Contents, "@#") {
			t.Fatalf("expected clean #sec hover on usage, got %+v", hUse.Hover)
		}
	})
}

func TestTsfgReview83AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Derived ctor super() CFG handles try+break+finally, single-stmt labeled if/try,
	// pre-super() closure this access, and immediate field-init ordering inside compound super() expressions.
	t.Run("derived_ctor_super_abrupt_finally_labeled_closure_and_compound_init_order", func(t *testing.T) {
		base := `class B { x: i32 = 1; constructor(v: i32 = 0) { this.x = v; } }`
		badCases := []struct {
			name string
			src  string
		}{
			{"try_break_finally_double_super", base + "\nexport class D extends B { constructor() { blk: { try { super(); break blk; } finally { super(); } } } }"},
			{"labeled_if_break_skips_super", base + "\nexport class D extends B { constructor(c: bool) { blk: if (c) { break blk; } else { super(); } } }"},
			{"labeled_try_break_skips_super", base + "\nexport class D extends B { constructor(c: bool) { blk: try { if (c) { break blk; } super(); } finally {} } }"},
			{"pre_super_closure_invoke_this", base + "\nexport class D extends B { b: i32 = 99; constructor() { const fn = () => { this.b = 1; }; fn(); super(); } }"},
			{"pre_super_iife_arg_this", base + "\nexport class D extends B { b: i32 = 99; constructor() { super((() => this.b)()); } }"},
		}
		for _, bc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r83_c1_bad.ts", Content: bc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected r01-ctor-super error, got ok", bc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-ctor-super" {
					hasCode = true
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-ctor-super diagnostic, got %+v", bc.name, r.Diagnostics)
			}
		}

		// Positive control: compound `if ((super(), this.b > 0))` and `super(), this.b` inject `this.b = 99`
		// immediately at the `super_ctor` expression BEFORE evaluating `this.b`!
		compSrc := strings.Join([]string{
			base,
			`export class DComp extends B {`,
			`  b: i32 = 99;`,
			`  c: i32 = 0;`,
			`  constructor() {`,
			`    if ((super(), this.b > 0)) { this.c = this.b; }`,
			`  }`,
			`}`,
		}, "\n")
		compResp := compileHirTest(t, inputFile{Path: "/src/r83_c1_ok.ts", Content: compSrc})
		if compResp.Status != "ok" || compResp.Program == nil {
			t.Fatalf("expected compound super() ctor to compile, got %+v", compResp.Diagnostics)
		}
		ctorFn := findHirFn(t, compResp.Program, "DComp.constructor")
		if len(ctorFn.Body) == 0 || ctorFn.Body[0].Kind != "if" || ctorFn.Body[0].Cond == nil || ctorFn.Body[0].Cond.Kind != "seq" {
			t.Fatalf("expected if condition with seq(seq(super_ctor, init...), cond), got %+v", ctorFn.Body)
		}
		firstArg := ctorFn.Body[0].Cond.Args[0]
		if firstArg == nil || firstArg.Kind != "seq" || len(firstArg.Args) < 3 || firstArg.Args[0].Kind != "super_ctor" || firstArg.Args[1].Kind != "prop_set" {
			t.Fatalf("expected field init prop_set injected immediately after super_ctor inside if.Cond seq, got %+v", firstArg)
		}
	})

	// 2. CRITICAL-2: First-class DeepReadonly<T> across plain objects, classes, as casts, Map, Set, and Tuples.
	t.Run("deep_readonly_first_class_objects_classes_map_set_and_tuples", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"plain_nested_mut_escape", `export function bad(o: DeepReadonly<{ pos: { x: f32 } }>): void { const p: { x: f32 } = o.pos; p.x = 1.0 as f32; }`},
			{"class_strip_via_iface", `class Outer { pos: { x: f32 } = { x: 0.0 as f32 }; } export function bad(o: DeepReadonly<Outer>): void { const a: { readonly pos: { x: f32 } } = o; a.pos.x = 1.0 as f32; }`},
			{"nested_obj_as_mut", `export function bad(o: DeepReadonly<{ pos: { x: f32 } }>): void { (o as { readonly pos: { x: f32 } }).pos.x = 1.0 as f32; }`},
			{"deep_ro_set_add", `export function bad(s: DeepReadonly<Set<i32>>): void { s.add(1); }`},
			{"deep_ro_set_delete", `export function bad(s: DeepReadonly<Set<i32>>): void { s.delete(1); }`},
			{"deep_ro_map_set", `export function bad(m: DeepReadonly<Map<string, i32>>): void { m.set("a", 1); }`},
			{"deep_ro_map_delete", `export function bad(m: DeepReadonly<Map<string, i32>>): void { m.delete("a"); }`},
			{"deep_ro_map_as_mut", `export function bad(m: DeepReadonly<Map<string, i32>>): void { (m as Map<string, i32>).set("a", 1); }`},
			{"deep_ro_set_as_mut", `export function bad(s: DeepReadonly<Set<i32>>): void { (s as Set<i32>).add(1); }`},
			{"deep_ro_tuple_elem_write", `export function bad(x: DeepReadonly<[i32, { a: i32 }]>): void { x[1].a = 2; }`},
		}
		for _, bc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r83_c2_bad.ts", Content: bc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected DeepReadonly mutation/strip to fail, got ok", bc.name)
			}
			for _, d := range r.Diagnostics {
				if strings.Contains(d.Message, "cannot convert 'string' to '[string") {
					t.Fatalf("%s: corrupted Map method parameter type diagnostic: %+v", bc.name, d)
				}
			}
		}

		// Positive controls: DeepReadonly tuple element access, ReadonlyMap/ReadonlySet read operations.
		okSrc := strings.Join([]string{
			`export function okTuple(x: DeepReadonly<[i32, { a: i32 }]>): i32 { return x[0] + x[1].a; }`,
			`export function okMap(m: DeepReadonly<Map<string, i32>>): i32 { return m.has("a") ? (m.get("a") ?? 0) : m.size; }`,
			`export function okSet(s: DeepReadonly<Set<i32>>): bool { return s.has(1) && s.size > 0; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r83_c2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected valid DeepReadonly tuple/Map/Set reads to pass, got %+v", r.Diagnostics)
		}
	})

	// 3. HIGH-3: Literal width/integrality in conditional types, zero __tsfgScalarBrand diagnostic leaks,
	// phantom brand preservation in LSP hover/signatures, and LSP/HIR binary & overflow alignment.
	t.Run("branded_scalar_literals_diagnostic_sanitization_and_lsp_alignment", func(t *testing.T) {
		litCondSrc := strings.Join([]string{
			`type IsI8<T> = T extends i8 ? "yes" : "no";`,
			`export function f1(): IsI8<1.5> { return "no"; }`,
			`export function f2(): IsI8<128> { return "no"; }`,
			`export function f3(): IsI8<127> { return "yes"; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r83_h3_cond.ts", Content: litCondSrc}); r.Status != "ok" {
			t.Fatalf("expected IsI8<1.5>='no', IsI8<128>='no', IsI8<127>='yes', got %+v", r.Diagnostics)
		}

		// Diagnostic sanitization: ZERO __tsfgScalarBrand leaks in HIR or LSP diagnostics!
		brandSrc := strings.Join([]string{
			`function id<T>(x: T): T { return x; }`,
			`function needInline(v: i8 & { readonly __brand: "Id" }): i8 { return v; }`,
			`export function g(raw: i8): i8 { return needInline(id(raw)); }`,
		}, "\n")
		hirBad := compileHirTest(t, inputFile{Path: "/src/r83_h3_brand.ts", Content: brandSrc})
		if hirBad.Status != "error" {
			t.Fatalf("expected raw i8 -> branded i8 rejection, got ok")
		}
		for _, d := range hirBad.Diagnostics {
			if strings.Contains(d.Message, "__tsfgScalarBrand") {
				t.Fatalf("HIR diagnostic leaked __tsfgScalarBrand: %+v", d)
			}
		}
		lspBad := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r83_h3_brand.ts",
			Files: map[string]string{"/src/r83_h3_brand.ts": brandSrc},
		})
		for _, d := range lspBad.Diagnostics {
			if strings.Contains(d.Message, "__tsfgScalarBrand") {
				t.Fatalf("LSP diagnostic leaked __tsfgScalarBrand: %+v", d)
			}
		}

		// LSP hover & signatures preserve user phantom brand `{ readonly __brand: "Id" }`!
		brandOkSrc := strings.Join([]string{
			`function id<T>(x: T): T { return x; }`,
			`export function needInline(v: i8 & { readonly __brand: "Id" }): i8 { return v; }`,
			`export function useBrand(): i8 { const z = id(1 as (i8 & { readonly __brand: "Id" })); return needInline(z); }`,
		}, "\n")
		hZ := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r83_h3_ok.ts", Line: 2, Character: 39,
			Files: map[string]string{"/src/r83_h3_ok.ts": brandOkSrc},
		})
		if hZ.Hover == nil || !strings.Contains(hZ.Hover.Contents, "__brand") || strings.Contains(hZ.Hover.Contents, "__tsfgScalarBrand") {
			t.Fatalf("expected hover on z to preserve user phantom brand cleanly, got %+v", hZ.Hover)
		}
		diagSig := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r83_h3_ok.ts",
			Files: map[string]string{"/src/r83_h3_ok.ts": brandOkSrc},
		})
		if sig, ok := diagSig.Signatures["needInline"]; !ok || !strings.Contains(sig, "__brand") || strings.Contains(sig, "__tsfgScalarBrand") {
			t.Fatalf("expected needInline signature to preserve __brand without __tsfgScalarBrand, got %+v", diagSig.Signatures)
		}

		// LSP hover on `const r = 1 + 2.0;` must NOT report `i32` (matches HIR mixed-scalar rejection)!
		mixSrc := `export function f() { const r = 1 + 2.0; return r; }`
		hMix := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r83_h3_mix.ts", Line: 0, Character: 28,
			Files: map[string]string{"/src/r83_h3_mix.ts": mixSrc},
		})
		if hMix.Hover != nil && strings.Contains(hMix.Hover.Contents, ": i32") {
			t.Fatalf("expected hover on `const r = 1 + 2.0` not to falsely claim i32, got %+v", hMix.Hover)
		}

		// LSP diagnostics + hover on `let x = 2147483648; return x;` must NOT report `i32`!
		ovfSrc := `export function f() { let x = 2147483648; return x; }`
		dOvf := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r83_h3_ovf.ts",
			Files: map[string]string{"/src/r83_h3_ovf.ts": ovfSrc},
		})
		if sig := dOvf.Signatures["f"]; sig == "()=>i32" {
			t.Fatalf("expected overflow function signature not to claim ()=>i32, got %+v", dOvf.Signatures)
		}
		hOvf := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r83_h3_ovf.ts", Line: 0, Character: 26,
			Files: map[string]string{"/src/r83_h3_ovf.ts": ovfSrc},
		})
		if hOvf.Hover != nil && strings.Contains(hOvf.Hover.Contents, ": i32") {
			t.Fatalf("expected hover on `let x = 2147483648` not to claim i32, got %+v", hOvf.Hover)
		}
	})

	// 4. MEDIUM-4: Prohibitions reject `Proxy.revocable` and aliased `eval`.
	t.Run("prohibit_proxy_revocable_and_aliased_eval", func(t *testing.T) {
		dts := `declare function eval(x: string): unknown; declare const Proxy: { revocable(t: object, h: object): { proxy: object; revoke(): void } };`
		rProxy := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: dts},
			inputFile{Path: "/src/main.ts", Content: `export function f(): unknown { return Proxy.revocable({}, {}); }`},
		)
		if rProxy.Status != "error" {
			t.Fatalf("expected Proxy.revocable to be rejected, got ok")
		}
		rEval := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: dts},
			inputFile{Path: "/src/main.ts", Content: `export function f(): unknown { const e = eval; return e("1"); }`},
		)
		if rEval.Status != "error" {
			t.Fatalf("expected aliased eval to be rejected, got ok")
		}
	})

	// 5. MEDIUM-5: `satisfies` expression + `Map` / `Set` `for..of` iteration.
	t.Run("satisfies_expression_and_map_set_for_of_iteration", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`export function useSatisfies(): f32 {`,
			`  const p = { x: 1.0 as f32, y: 2.0 as f32 } satisfies { x: f32; y: f32 };`,
			`  return p.x + p.y;`,
			`}`,
			`export function sumMap(): i32 {`,
			`  const m = new Map<string, i32>();`,
			`  m.set("a", 3);`,
			`  let t: i32 = 0;`,
			`  for (const [k, v] of m) { if (k.length > 0) { t += v; } }`,
			`  return t;`,
			`}`,
			`export function sumSet(): i32 {`,
			`  const s = new Set<i32>();`,
			`  s.add(5);`,
			`  let t: i32 = 0;`,
			`  for (const v of s) { t += v; }`,
			`  return t;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r83_m5_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected satisfies + Map/Set for..of to compile, got %+v", r.Diagnostics)
		}
		badSat := `export function bad(): i8 { const p = { x: 1 as i8 } satisfies { x: f32 }; return p.x; }`
		if r := compileHirTest(t, inputFile{Path: "/src/r83_m5_bad.ts", Content: badSat}); r.Status != "error" {
			t.Fatalf("expected mismatched satisfies to fail, got ok")
		}
	})
}

func TestTsfgReview84AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Exact 64-bit integer literals in TS checker & HIR conditional types (no f64 boundary corruption or TS/HIR split-brain).
	t.Run("exact_64bit_literals_and_scalar_conditional_types_parity", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type IsI8<T> = T extends i8 ? i8 : string;`,
			`type IsI64<T> = T extends i64 ? i64 : string;`,
			`type IsU64<T> = T extends u64 ? u64 : string;`,
			`type IsF16<T> = T extends f16 ? f16 : string;`,
			`export function fI8Ok(x: IsI8<127>): i8 { return x; }`,
			`export function fI8Bad(x: IsI8<128>): string { return x; }`,
			`export function fI64Max(x: IsI64<9223372036854775807>): i64 { return x; }`,
			`export function fI64Over(x: IsI64<9223372036854775808>): string { return x; }`,
			`export function fI64Min(x: IsI64<-9223372036854775808>): i64 { return x; }`,
			`export function fI64Under(x: IsI64<-9223372036854775809>): string { return x; }`,
			`export function fU64Max(x: IsU64<18446744073709551615>): u64 { return x; }`,
			`export function fU64Over(x: IsU64<18446744073709551616>): string { return x; }`,
			`export function fU64HexMax(x: IsU64<0xffffffffffffffff>): u64 { return x; }`,
			`export function fU64HexOver(x: IsU64<0x10000000000000000>): string { return x; }`,
			`export function fF16Ok(x: IsF16<65504>): f16 { return x; }`,
			`export function fF16Over(x: IsF16<65520>): string { return x; }`,
			`export function fDist(x: IsI8<127 | 128>): i8 | string { return x; }`,
			`export function fDirect(): i64 { const x: (9223372036854775807 extends i64 ? i64 : string) = 9223372036854775807; return x; }`,
			`export function fDirectOver(): string { const x: (9223372036854775808 extends i64 ? i64 : string) = "over"; return x; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r84_c1_ok.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected exact 64-bit conditional types to compile cleanly, got %+v", resp.Diagnostics)
		}
		wantParams := map[string]string{
			"fI8Ok":       "i8",
			"fI8Bad":      "string",
			"fI64Max":     "i64",
			"fI64Over":    "string",
			"fI64Min":     "i64",
			"fI64Under":   "string",
			"fU64Max":     "u64",
			"fU64Over":    "string",
			"fU64HexMax":  "u64",
			"fU64HexOver": "string",
			"fF16Ok":      "f16",
			"fF16Over":    "string",
			"fDist":       "i8|string",
		}
		for fnName, wantT := range wantParams {
			fn := findHirFn(t, resp.Program, fnName)
			if len(fn.Params) != 1 || fn.Params[0].Type != wantT {
				t.Fatalf("expected %s param[0]=%q, got %+v", fnName, wantT, fn.Params)
			}
		}

		// Overflow 64-bit integer literals must be rejected with r01-d-integer-range in BOTH CLI and LSP!
		overflowCases := []struct {
			name string
			src  string
		}{
			{"i64_pos_overflow", `export function bad(): i64 { return 9223372036854775808; }`},
			{"i64_neg_overflow", `export function bad(): i64 { return -9223372036854775809; }`},
			{"u64_pos_overflow", `export function bad(): u64 { return 18446744073709551616; }`},
			{"u64_hex_overflow", `export function bad(): u64 { return 0x10000000000000000; }`},
		}
		for _, tc := range overflowCases {
			r := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-d-integer-range" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: expected r01-d-integer-range, got %+v", tc.name, r.Diagnostics)
			}
			lsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: "/src/" + tc.name + ".ts",
				Files: map[string]string{"/src/" + tc.name + ".ts": tc.src},
			})
			lspFound := false
			for _, d := range lsp.Diagnostics {
				if d.Code == "r01-d-integer-range" {
					lspFound = true
				}
			}
			if !lspFound {
				t.Fatalf("%s (LSP): expected r01-d-integer-range, got %+v", tc.name, lsp.Diagnostics)
			}
		}
	})

	// 2. HIGH-2: Pre-super() this-closure escapes via super(...) args, transitive/late-bound closures, hoisted functions, and containers.
	t.Run("derived_ctor_pre_super_this_closure_escapes", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				"super_arg_closure",
				`class Base { constructor(cb: () => i32) { cb(); } } class Sub extends Base { b: i32 = 1; constructor() { super(() => this.b); } }`,
			},
			{
				"transitive_closure",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const f = () => this.b; const g = () => f(); g(); super(); } }`,
			},
			{
				"late_bound_transitive_closure",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { let f: () => i32 = () => 0; const g = () => f(); f = () => this.b; g(); super(); } }`,
			},
			{
				"hoisted_local_fn_calling_this_closure",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const f = () => this.b; function g(): i32 { return f(); } g(); super(); } }`,
			},
			{
				"array_container_closure",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const a = [() => this.b]; a[0](); super(); } }`,
			},
			{
				"object_container_closure",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { const o = { f: () => this.b }; o.f(); super(); } }`,
			},
			{
				"inline_array_closure_invoke",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { [() => this.b][0](); super(); } }`,
			},
			{
				"inline_object_closure_invoke",
				`class Base { constructor() {} } class Sub extends Base { b: i32 = 1; constructor() { ({ f: () => this.b }).f(); super(); } }`,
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
		// Control: invoking a captured this-closure AFTER super() must succeed cleanly!
		okSrc := `class Base { constructor() {} } class Sub extends Base { b: i32 = 7; constructor() { const f = () => this.b; const o = { f }; super(); const x = o.f(); if (x > 0) { this.b = x; } } }`
		if r := compileHirTest(t, inputFile{Path: "/src/post_super_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected post-super closure invocation to pass, got %+v", r.Diagnostics)
		}
	})

	// 3. HIGH-3: Aliased Reflect and Function references are forbidden.
	t.Run("prohibit_aliased_reflect_and_function", func(t *testing.T) {
		dts := `declare const Reflect: { get(t: object, k: string): unknown }; declare const Function: { (...args: string[]): () => unknown; new (...args: string[]): () => unknown };`
		rRef := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: dts},
			inputFile{Path: "/src/main.ts", Content: `export function f(o: { a: i32 }): unknown { const r = Reflect; return r.get(o, "a"); }`},
		)
		if rRef.Status != "error" {
			t.Fatalf("expected aliased Reflect to be rejected, got ok")
		}
		hasRefCode := false
		for _, d := range rRef.Diagnostics {
			if d.Code == "r01-forbid-reflect" {
				hasRefCode = true
			}
		}
		if !hasRefCode {
			t.Fatalf("expected r01-forbid-reflect, got %+v", rRef.Diagnostics)
		}

		rFn := compileHirTest(t,
			inputFile{Path: "/src/env.d.ts", Content: dts},
			inputFile{Path: "/src/main.ts", Content: `export function f(): unknown { const F = Function; return F("return 1"); }`},
		)
		if rFn.Status != "error" {
			t.Fatalf("expected aliased Function to be rejected, got ok")
		}
		hasEvalCode := false
		for _, d := range rFn.Diagnostics {
			if d.Code == "r01-forbid-eval" {
				hasEvalCode = true
			}
		}
		if !hasEvalCode {
			t.Fatalf("expected r01-forbid-eval, got %+v", rFn.Diagnostics)
		}
	})

	// 4. HIGH-4: Mixed-scalar binary expression (`1 + 2.0`) infers `unknown` in both HIR and LSP signatures (matching hover).
	t.Run("mixed_scalar_binary_infers_unknown_signature", func(t *testing.T) {
		src := "export function f() { const r = 1 + 2.0; return r; }\n"
		lsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/mix.ts",
			Files: map[string]string{"/src/mix.ts": src},
		})
		if lsp.Signatures["f"] != "()=>unknown" {
			t.Fatalf("expected signature f='()=>unknown', got %q (all=%+v)", lsp.Signatures["f"], lsp.Signatures)
		}
		hover := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/mix.ts", Line: 0, Character: 28,
			Files: map[string]string{"/src/mix.ts": src},
		})
		if hover.Hover == nil || !strings.Contains(hover.Hover.Contents, "unknown") {
			t.Fatalf("expected hover on r to report unknown, got %+v", hover.Hover)
		}
	})

	// 5. HIGH-5 + LOW-7: DeepReadonly wraps function return types, rejects unimplemented interface methods, and uses canonical tuple comma formatting.
	t.Run("deep_readonly_fn_return_unimplemented_iface_and_canonical_tuple", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				"deep_readonly_fn_return_assign",
				`export function bad(cb: DeepReadonly<() => { a: i32 }>): () => { a: i32 } { return cb; }`,
			},
			{
				"deep_readonly_obj_fn_prop_assign",
				`export function bad(o: DeepReadonly<{ fn: () => { x: i32 } }>): () => { x: i32 } { return o.fn; }`,
			},
			{
				"deep_readonly_fn_return_mutate",
				`export function bad(cb: DeepReadonly<() => { a: i32 }>): void { cb().a = 1; }`,
			},
			{
				"deep_readonly_fn_return_as_strip",
				`export function bad(cb: DeepReadonly<() => { a: i32 }>): () => { a: i32 } { return cb as (() => { a: i32 }); }`,
			},
			{
				"deep_readonly_unimplemented_iface_method",
				`interface Foo { x: i32; mut(): void; } export function bad(f: DeepReadonly<Foo>): void { f.mut(); }`,
			},
			{
				"readonly_unimplemented_iface_method",
				`interface Foo { x: i32; mut(): void; } export function bad(f: Readonly<Foo>): void { f.mut(); }`,
			},
		}
		for _, tc := range rejectCases {
			r := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
		}

		// Control + LOW-7 canonical tuple formatting check (no comma-space).
		okSrc := `interface Foo { x: i32; mut(): void; } export function ok(f: DeepReadonly<Foo>, t: DeepReadonly<[i32, { a: i32 }]>): i32 { return f.x + t[0] + t[1].a; }`
		rOk := compileHirTest(t, inputFile{Path: "/src/r84_h5_ok.ts", Content: okSrc})
		if rOk.Status != "ok" {
			t.Fatalf("expected reading DeepReadonly<Foo>.x and DeepReadonly<tuple> to succeed, got %+v", rOk.Diagnostics)
		}
		fnOk := findHirFn(t, rOk.Program, "ok")
		if len(fnOk.Params) < 2 || strings.Contains(fnOk.Params[1].Type, ", ") || !strings.HasPrefix(fnOk.Params[1].Type, "ro:[i32,ro:deep:") {
			t.Fatalf("expected canonical DeepReadonly tuple type without comma-space, got %q", fnOk.Params[1].Type)
		}
	})

	// 6. MEDIUM-6: Whole-enum conditional-type and assignability parity with HIR backing scalar (no unconditional enum->i8 bypass).
	t.Run("whole_enum_backing_scalar_parity", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`enum E { A = 1, B = 2 }`,
			`enum F { A = 1.5, B = 2.5 }`,
			`type IsI8<T> = T extends i8 ? i8 : string;`,
			`type IsI32<T> = T extends i32 ? i32 : string;`,
			`type IsF64<T> = T extends f64 ? f64 : string;`,
			`export function enumNotI8(x: IsI8<E>): string { return x; }`,
			`export function enumIsI32(x: IsI32<E>): i32 { return x; }`,
			`export function floatEnumIsF64(x: IsF64<F>): f64 { return x; }`,
			`export function floatEnumNotI32(x: IsI32<F>): string { return x; }`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r84_m6_ok.ts", Content: okSrc})
		if r.Status != "ok" {
			t.Fatalf("expected whole-enum conditional types to match backing scalar in TS & HIR, got %+v", r.Diagnostics)
		}
		if p := findHirFn(t, r.Program, "enumNotI8").Params[0].Type; p != "string" {
			t.Fatalf("expected IsI8<E> == 'string', got %q", p)
		}
		if p := findHirFn(t, r.Program, "enumIsI32").Params[0].Type; p != "i32" {
			t.Fatalf("expected IsI32<E> == 'i32', got %q", p)
		}
		if p := findHirFn(t, r.Program, "floatEnumIsF64").Params[0].Type; p != "f64" {
			t.Fatalf("expected IsF64<F> == 'f64', got %q", p)
		}
		if p := findHirFn(t, r.Program, "floatEnumNotI32").Params[0].Type; p != "string" {
			t.Fatalf("expected IsI32<F> == 'string', got %q", p)
		}
		badEnumI8 := `enum E { A = 1, B = 2 } export function bad(e: E): i8 { return e; }`
		if rb := compileHirTest(t, inputFile{Path: "/src/r84_m6_bad.ts", Content: badEnumI8}); rb.Status != "error" {
			t.Fatalf("expected enum E -> i8 return to fail, got ok")
		}
	})
}
