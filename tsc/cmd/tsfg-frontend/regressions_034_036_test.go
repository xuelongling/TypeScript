// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 34-36).
package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview34AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Recursive discriminated-union type aliases (Expr AST, List, same-field Tagged)
	//    preserve exact alias IDs & scalar field types without struct_lit unrolling or diagnostic explosion.
	t.Run("recursive_discriminated_unions_preserve_alias_and_scalars", func(t *testing.T) {
		src := strings.Join([]string{
			`type Expr = { kind: "num"; v: f64 } | { kind: "add"; l: Expr; r: Expr };`,
			`export function evalExpr(e: Expr): f64 {`,
			`  if (e.kind === "num") return e.v;`,
			`  return evalExpr(e.l) + evalExpr(e.r);`,
			`}`,
			`type List = { tag: "nil" } | { tag: "cons"; head: i32; tail: List };`,
			`export function headOfTail(xs: List): i32 {`,
			`  if (xs.tag === "cons" && xs.tail.tag === "cons") {`,
			`    return xs.tail.head;`,
			`  }`,
			`  return 0;`,
			`}`,
			`type Tagged = { kind: "a"; v: i8 } | { kind: "b"; v: f32 };`,
			`export function getTaggedA(t: Tagged): i8 {`,
			`  if (t.kind === "a") return t.v;`,
			`  return 0 as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected recursive discriminated unions to compile cleanly, got %+v", resp.Diagnostics)
		}
		// Ensure zero unrolled struct_lit types were generated for Expr/List!
		structCount := 0
		for _, td := range resp.Program.Types {
			if td.Kind == "struct_lit" {
				structCount++
			}
		}
		if structCount > 4 {
			t.Fatalf("expected minimal struct_lit count (no recursive unrolling), got %d", structCount)
		}
	})

	// 2. HIGH-1: @system Query<...> aliasing via local variable still lowers to ecs_for_query and enforces destructuring & Read<C>
	t.Run("ecs_query_local_alias_lowers_and_enforces_destructuring", func(t *testing.T) {
		okAlias := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; }`,
			`@system export function s(q: Query<[Write<Pos>]>): void {`,
			`  const q2 = q;`,
			`  for (const [p] of q2) { p.x = 1.0; }`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/qok.ts", Content: okAlias})
		if okResp.Status != "ok" {
			t.Fatalf("expected aliased destructured query loop to succeed, got %+v", okResp.Diagnostics)
		}
		sFn := findHirFn(t, okResp.Program, "s")
		foundEcsFor := false
		for _, st := range sFn.Body {
			if st.Kind == "ecs_for_query" && len(st.IterTypes) == 1 && strings.Contains(st.IterTypes[0], "Pos") {
				foundEcsFor = true
			}
		}
		if !foundEcsFor {
			t.Fatalf("expected ecs_for_query for aliased q2, got %+v", sFn.Body)
		}

		badRow := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; }`,
			`@system export function s(q: Query<[Write<Pos>]>): void {`,
			`  const q2 = q;`,
			`  for (const row of q2) { row[0].x = 1.0; }`,
			`}`,
		}, "\n")
		badResp := compileHirTest(t, inputFile{Path: "/src/qbad.ts", Content: badRow})
		if badResp.Status == "ok" {
			t.Fatalf("expected non-destructured aliased query loop to fail")
		}
		foundErr := false
		for _, d := range badResp.Diagnostics {
			if d.Code == "r10-kernel-illegal-effect" {
				foundErr = true
			}
		}
		if !foundErr {
			t.Fatalf("expected r10-kernel-illegal-effect, got %+v", badResp.Diagnostics)
		}
	})

	// 3. HIGH-2: checkReadonlyMethodMutations blocks ternary, closures capturing `this`, arrow fields, object/array/destructuring `this` aliases
	t.Run("readonly_method_mutation_bypasses_all_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "ecs_read_ternary_this_mutation",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; sneak(flag: bool): void { (flag ? this : this).x = 1.0; } }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { p.sneak(true); } }`,
				}, "\n"),
				code: "r10-kernel-illegal-effect",
			},
			{
				name: "readonly_closure_called_in_method",
				src: strings.Join([]string{
					`class C { x: i32 = 0; sneaky(): void { const f = (): void => { this.x = 1; }; f(); } }`,
					`export function g(c: Readonly<C>): void { c.sneaky(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_closure_returned_from_method",
				src: strings.Join([]string{
					`class C { x: i32 = 0; makeMut(): () => void { return (): void => { this.x = 1; }; } }`,
					`export function g(c: Readonly<C>): void { const m = c.makeMut(); m(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_arrow_field_mutating_this",
				src: strings.Join([]string{
					`class C { x: i32 = 0; cb: () => void = (): void => { this.x = 1; }; }`,
					`export function g(c: Readonly<C>): void { c.cb(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_object_lit_alias_this",
				src: strings.Join([]string{
					`class C { x: i32 = 0; sneaky(): void { const box = { c: this }; box.c.x = 9; } }`,
					`export function g(c: Readonly<C>): void { c.sneaky(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_array_lit_alias_this",
				src: strings.Join([]string{
					`class C { x: i32 = 0; sneaky(): void { [this][0].x = 9; } }`,
					`export function g(c: Readonly<C>): void { c.sneaky(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_destructuring_alias_this",
				src: strings.Join([]string{
					`class C { x: i32 = 0; sneaky(): void { const [s] = [this]; s.x = 9; } }`,
					`export function g(c: Readonly<C>): void { c.sneaky(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected %s for %s, got status=ok", tc.code, tc.name)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == tc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected %s for %s, got %+v", tc.code, tc.name, resp.Diagnostics)
				}
			})
		}
	})

	// 4. HIGH-3: `as` rejects Mut|RO setter/getter unions and Readonly<Interface> stripping
	t.Run("as_rejects_setter_getter_union_and_readonly_interface_stripping", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "setter_getter_mut_or_ro_as_mut",
				src: strings.Join([]string{
					`class Mut { private _x: i8 = 0 as i8; set x(v: i8) { this._x = v; } get x(): i8 { return this._x; } }`,
					`class RO { get x(): i8 { return 1 as i8; } }`,
					`export function f(u: Mut | RO): Mut { return u as Mut; }`,
				}, "\n"),
			},
			{
				name: "readonly_iface_with_method_as_iface",
				src: strings.Join([]string{
					`interface I { readonly x: i8; inc(): void; }`,
					`export function f(r: Readonly<I>): I { return r as I; }`,
				}, "\n"),
			},
			{
				name: "readonly_iface_with_method_assigned_to_iface",
				src: strings.Join([]string{
					`interface I { readonly x: i8; inc(): void; }`,
					`export function f(r: Readonly<I>): I { return r; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/rostrip.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=ok", tc.name)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == "r01-d-scalar-type" {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected r01-d-scalar-type for %s, got %+v", tc.name, resp.Diagnostics)
				}
			})
		}
	})

	// 5. MEDIUM-1: LSP hover, documentSymbol, and completion preserve Readonly<Box<i8>> and bind T -> i8
	t.Run("lsp_preserves_readonly_generic_and_member_completion_type", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> {`,
			`  x: T;`,
			`  constructor(v: T) { this.x = v; }`,
			`  get(): T { return this.x; }`,
			`  setX(v: T): void { this.x = v; }`,
			`}`,
			`export function useRO(b: Readonly<Box<i8>>): i8 {`,
			`  return b.get();`,
			`}`,
		}, "\n")
		hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 6, Character: 17,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hoverResp.Hover == nil || !strings.Contains(hoverResp.Hover.Contents, "Readonly<Box<i8>>") {
			t.Fatalf("expected hover on useRO to preserve Readonly<Box<i8>>, got %+v", hoverResp.Hover)
		}
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": src},
		})
		foundSym := false
		for _, sym := range symResp.Symbols {
			if sym.Name == "useRO" {
				foundSym = true
				if !strings.Contains(sym.Detail, "Readonly<Box<i8>>") {
					t.Fatalf("expected documentSymbol detail to preserve Readonly<Box<i8>>, got %q", sym.Detail)
				}
			}
		}
		if !foundSym {
			t.Fatalf("missing documentSymbol for useRO: %+v", symResp.Symbols)
		}
		compSrc := strings.Join([]string{
			`class Box<T> {`,
			`  x: T;`,
			`  constructor(v: T) { this.x = v; }`,
			`  get(): T { return this.x; }`,
			`  setX(v: T): void { this.x = v; }`,
			`}`,
			`export function useRO(b: Readonly<Box<i8>>): i8 {`,
			`  return b.`,
			`}`,
		}, "\n")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 7, Character: 11,
			Files: map[string]string{"/src/main.ts": compSrc},
		})
		gotDetails := map[string]string{}
		for _, item := range compResp.Completions {
			gotDetails[item.Label] = item.Detail
		}
		if gotDetails["x"] != "i8" || gotDetails["get"] != "() => i8" {
			t.Fatalf("expected Readonly<Box<i8>> completions to bind T=i8, got %+v", gotDetails)
		}
		if _, hasMut := gotDetails["setX"]; hasMut {
			t.Fatalf("expected Readonly<Box<i8>> completions to filter mutating method setX, got %+v", gotDetails)
		}
	})

	// 6. LOW-1: elem_set self-call backpatching validates Args[len(Args)-1]
	t.Run("elem_set_self_call_backpatch_validates_rhs", func(t *testing.T) {
		src := strings.Join([]string{
			`export function recElem(n: i32, arr: i32[], dst: (f64 | i8)[]) {`,
			`  if (n > 0) { dst[0] = recElem(n - 1, arr, dst); }`,
			`  function getOne(): i32 { return 1; }`,
			`  for (const x of arr) { if (x > 0) return getOne(); }`,
			`  return 1 as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/el.ts", Content: src})
		if resp.Status == "ok" {
			t.Fatalf("expected r01-d-scalar-type on elem_set self-call mismatch, got status=ok")
		}
		found := false
		for _, d := range resp.Diagnostics {
			if d.Code == "r01-d-scalar-type" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected r01-d-scalar-type, got %+v", resp.Diagnostics)
		}
	})
}

func TestTsfgReview35AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: All 5 remaining Readonly<T> / Read<C> mutating-method bypasses rejected
	t.Run("readonly_method_mutations_all_five_bypasses_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "self_alias_captured_and_invoked_by_closure",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): void { const self = this; const f = () => { self.val = 1 as i8; }; f(); } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "self_alias_captured_and_returned_by_nested_closure",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): () => () => void { const self = this; return () => () => { self.val = 1 as i8; }; } }`,
					`export function g(r: Readonly<Box>): void { const fn = r.m(); fn()(); }`,
				}, "\n"),
			},
			{
				name: "for_of_iter_var_aliasing_this",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): void { for (const x of [this]) { x.val = 1 as i8; } } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "new_wrapper_escaping_this",
				src: strings.Join([]string{
					`class Wrap { b: Box; constructor(b: Box) { this.b = b; } }`,
					`class Box { val: i8 = 0 as i8; m(): void { const w = new Wrap(this); w.b.val = 1 as i8; } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "array_push_mutator_on_this_field",
				src: strings.Join([]string{
					`class Holder { xs: i8[] = [1 as i8]; add(): void { this.xs.push(2 as i8); } }`,
					`export function g(r: Readonly<Holder>): void { r.add(); }`,
				}, "\n"),
			},
			{
				name: "array_pop_mutator_on_this_field",
				src: strings.Join([]string{
					`class Holder { xs: i8[] = [1 as i8]; drop(): i8 | undefined { return this.xs.pop(); } }`,
					`export function g(r: Readonly<Holder>): i8 | undefined { return r.drop(); }`,
				}, "\n"),
			},
			{
				name: "map_set_mutator_on_this_field",
				src: strings.Join([]string{
					`class Holder { m: Map<string, i8> = new Map<string, i8>(); put(): void { this.m.set("k", 1 as i8); } }`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "set_add_mutator_on_this_field",
				src: strings.Join([]string{
					`class Holder { s: Set<i8> = new Set<i8>(); add(): void { this.s.add(1 as i8); } }`,
					`export function g(r: Readonly<Holder>): void { r.add(); }`,
				}, "\n"),
			},
			{
				name: "mutating_getter_through_readonly_interface",
				src: strings.Join([]string{
					`interface IBox { readonly val: i8; get sneaky(): i8; }`,
					`class Box implements IBox { val: i8 = 0 as i8; get sneaky(): i8 { this.val = 1 as i8; return this.val; } }`,
					`export function g(r: Readonly<IBox>): i8 { return r.sneaky; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=ok", tc.name)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == "r01-d-scalar-type" {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected r01-d-scalar-type for %s, got %+v", tc.name, resp.Diagnostics)
				}
			})
		}
	})

	// 2. HIGH-1: Generic tagged unions and partial 3->2 union narrowing preserve exact fixed-width scalar types
	t.Run("generic_tagged_union_and_partial_union_narrowing", func(t *testing.T) {
		src := strings.Join([]string{
			`type TaggedGen<T> = { kind: 'a'; val: T } | { kind: 'b'; val: f32 };`,
			`export function readGenI16(t: TaggedGen<i16>): i16 {`,
			`  if (t.kind === 'a') return t.val;`,
			`  return 0 as i16;`,
			`}`,
			`type U3 = { kind: 'a'; v: i8 } | { kind: 'b'; v: i16 } | { kind: 'c'; v: f32 };`,
			`export function narrow3to2(u: U3): i8 | i16 {`,
			`  if (u.kind !== 'c') return u.v;`,
			`  return 0 as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected generic tagged union & 3->2 narrowing to compile cleanly, got %+v", resp.Diagnostics)
		}
	})

	// 3. HIGH-2 & MEDIUM-1: LSP hover, completion, and signatureHelp for @system Query<[Read/Write<Box<i8>>]>,
	//    standalone Read<Box<i8>>, and Readonly<Box<i8>>.set(
	t.Run("lsp_ecs_query_hover_completion_and_signature_help_generics", func(t *testing.T) {
		queryReadSrc := strings.Join([]string{
			`@component class Box<T> { value: T; constructor(v: T) { this.value = v; } get(): T { return this.value; } set(v: T): void { this.value = v; } }`,
			`@system export function sys(q: Query<[Read<Box<i8>>]>): void {`,
			`  for (const [b] of q) {`,
			`    const x = b.value;`,
			`    if (x === (0 as i8)) return;`,
			`  }`,
			`}`,
		}, "\n")
		// Hover on `b` (line 2 col 14) -> Readonly<Box<i8>>
		hoverB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 2, Character: 14,
			Files: map[string]string{"/src/main.ts": queryReadSrc},
		})
		if hoverB.Hover == nil || !strings.Contains(hoverB.Hover.Contents, "Readonly<Box<i8>>") {
			t.Fatalf("expected hover on Query Read binding b to contain Readonly<Box<i8>>, got %+v", hoverB.Hover)
		}
		// Hover on `b.value` (line 3 col 17) -> i8
		hoverVal := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 3, Character: 17,
			Files: map[string]string{"/src/main.ts": queryReadSrc},
		})
		if hoverVal.Hover == nil || !strings.Contains(hoverVal.Hover.Contents, ": i8") {
			t.Fatalf("expected hover on b.value to show i8, got %+v", hoverVal.Hover)
		}
		// Completion on `b.` inside Query<[Read<Box<i8>>]>
		queryReadCompSrc := strings.Join([]string{
			`@component class Box<T> { value: T; constructor(v: T) { this.value = v; } get(): T { return this.value; } }`,
			`@system export function sys(q: Query<[Read<Box<i8>>]>): void {`,
			`  for (const [b] of q) {`,
			`    b.`,
			`  }`,
			`}`,
		}, "\n")
		compRead := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 3, Character: 6,
			Files: map[string]string{"/src/main.ts": queryReadCompSrc},
		})
		readDetails := map[string]string{}
		for _, it := range compRead.Completions {
			readDetails[it.Label] = it.Detail
		}
		if readDetails["value"] != "i8" || readDetails["get"] != "() => i8" {
			t.Fatalf("expected Query Read<Box<i8>> completions to bind T=i8, got %+v", readDetails)
		}
		// Completion on `b.` inside Query<[Write<Box<i8>>]>
		queryWriteCompSrc := strings.ReplaceAll(queryReadCompSrc, "Read<Box<i8>>", "Write<Box<i8>>")
		compWrite := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 3, Character: 6,
			Files: map[string]string{"/src/main.ts": queryWriteCompSrc},
		})
		writeDetails := map[string]string{}
		for _, it := range compWrite.Completions {
			writeDetails[it.Label] = it.Detail
		}
		if writeDetails["value"] != "i8" || writeDetails["get"] != "() => i8" {
			t.Fatalf("expected Query Write<Box<i8>> completions to bind T=i8, got %+v", writeDetails)
		}
		// Standalone Read<Box<i8>> completion
		standaloneSrc := strings.Join([]string{
			`@component class Box<T> { value: T; constructor(v: T) { this.value = v; } get(): T { return this.value; } }`,
			`export function f(r: Read<Box<i8>>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		compStandalone := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 2, Character: 4,
			Files: map[string]string{"/src/main.ts": standaloneSrc},
		})
		standaloneDetails := map[string]string{}
		for _, it := range compStandalone.Completions {
			standaloneDetails[it.Label] = it.Detail
		}
		if len(standaloneDetails) != 0 {
			t.Fatalf("expected standalone Read<Box<i8>> completions to remain empty (consistent with hover & diagnostics), got %+v", standaloneDetails)
		}
		// MEDIUM-1: signatureHelp on `r.set(` substitutes T -> i8
		sigHelpSrc := strings.Join([]string{
			`class Box<T> { value: T; constructor(v: T) { this.value = v; } set(v: T): void { this.value = v; } }`,
			`export function f(r: Readonly<Box<i8>>): void { r.set( }`,
		}, "\n")
		sigHelpResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 1, Character: 54,
			Files: map[string]string{"/src/main.ts": sigHelpSrc},
		})
		if sigHelpResp.SignatureHelp == nil || len(sigHelpResp.SignatureHelp.Signatures) == 0 {
			t.Fatalf("expected signatureHelp for r.set(, got %+v", sigHelpResp.SignatureHelp)
		}
		if !strings.Contains(sigHelpResp.SignatureHelp.Signatures[0].Label, "v: i8") {
			t.Fatalf("expected signatureHelp to instantiate T=i8, got %q", sigHelpResp.SignatureHelp.Signatures[0].Label)
		}
	})

	// 4. HIGH-3: Broken-parse LSP hot-reload detects signature changes on structural intersections
	//    (`{ a: i8 } & { b: f32 }` -> `f64`, and `Box & { y: f32 }` -> `f64`) while staying silent when unchanged.
	t.Run("lsp_broken_parse_intersection_hot_reload_parity", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class Box { x: i8 = 0 as i8; }`,
			`export function fIsect(x: { a: i8 } & { b: f32 }): i8 { return x.a; }`,
			`export function fIsectClass(a: Box & { y: f32 }): i8 { return a.x; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": v1},
		})
		if len(clean.Diagnostics) != 0 {
			t.Fatalf("expected 0 clean diagnostics, got %+v", clean.Diagnostics)
		}
		brokenUnchanged := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": v1 + "\nconst broken =\n"},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range brokenUnchanged.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged intersection: %+v", d)
			}
		}
		v2Changed := strings.Join([]string{
			`class Box { x: i8 = 0 as i8; }`,
			`export function fIsect(x: { a: i8 } & { b: f64 }): i8 { return x.a; }`,
			`export function fIsectClass(a: Box & { y: f64 }): i8 { return a.x; }`,
			`const broken =`,
		}, "\n")
		brokenChanged := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": v2Changed},
			PrevSignatures: clean.Signatures,
		})
		sawIsect := false
		sawIsectClass := false
		for _, d := range brokenChanged.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				if strings.Contains(d.Message, "'fIsect'") {
					sawIsect = true
				}
				if strings.Contains(d.Message, "'fIsectClass'") {
					sawIsectClass = true
				}
			}
		}
		if !sawIsect || !sawIsectClass {
			t.Fatalf("expected r09-hot-reload-signature-change for both fIsect and fIsectClass under broken parse, got %+v", brokenChanged.Diagnostics)
		}
	})

	// 5. MEDIUM-2: Global 256-diagnostic burst cap enforced across all diagnostic emitters (e.g. 320 out-of-range literals)
	t.Run("global_256_diagnostic_burst_cap", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("export function burst(): void {\n")
		for i := 0; i < 320; i++ {
			sb.WriteString(fmt.Sprintf("  const v%d: i8 = 999 as i8;\n", i))
		}
		sb.WriteString("}\n")
		resp := compileHirTest(t, inputFile{Path: "/src/burst.ts", Content: sb.String()})
		if resp.Status == "ok" {
			t.Fatalf("expected errors on 320 out-of-range literals")
		}
		if len(resp.Diagnostics) > tsfgMaxDiagnostics {
			t.Fatalf("expected diagnostics capped at %d, got %d", tsfgMaxDiagnostics, len(resp.Diagnostics))
		}
	})
}

func TestTsfgReview36AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: All 6 checkReadonlyMethodMutations soundness bypasses rejected (plus zero false positives on pure sibling subclasses)
	t.Run("readonly_method_mutations_all_six_bypasses_and_pure_sibling", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "self_alias_closure_calls_mutating_method",
				src: strings.Join([]string{
					`class Box {`,
					`  val: i8 = 0 as i8;`,
					`  bump(): void { this.val = 1 as i8; }`,
					`  m(): void { const self = this; const f = (): void => { self.bump(); }; f(); }`,
					`}`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "self_alias_returned_closure_calls_mutating_method",
				src: strings.Join([]string{
					`class Box {`,
					`  val: i8 = 0 as i8;`,
					`  bump(): void { this.val = 1 as i8; }`,
					`  m(): () => void { const self = this; return (): void => { self.bump(); }; }`,
					`}`,
					`export function g(r: Readonly<Box>): void { const f = r.m(); f(); }`,
				}, "\n"),
			},
			{
				name: "local_alias_this_xs_push",
				src: strings.Join([]string{
					`class Holder {`,
					`  xs: i8[] = [1 as i8];`,
					`  put(): void { const a = this.xs; a.push(2 as i8); }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "local_alias_this_xs_elem_set",
				src: strings.Join([]string{
					`class Holder {`,
					`  xs: i8[] = [1 as i8];`,
					`  put(): void { const a = this.xs; a[0] = 2 as i8; }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "local_alias_this_map_set",
				src: strings.Join([]string{
					`class Holder {`,
					`  m: Map<string, i8> = new Map<string, i8>();`,
					`  put(): void { const mm = this.m; mm.set("k", 2 as i8); }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "local_alias_this_set_add",
				src: strings.Join([]string{
					`class Holder {`,
					`  s: Set<i8> = new Set<i8>();`,
					`  put(): void { const ss = this.s; ss.add(2 as i8); }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "mutSpan_on_this_xs_write_and_escape",
				src: strings.Join([]string{
					`class Holder {`,
					`  xs: i8[] = [1 as i8];`,
					`  put(): void { const sp = mutSpan(this.xs, 0 as u32, 1 as u32); sp[0] = 2 as i8; }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { r.put(); }`,
				}, "\n"),
			},
			{
				name: "mutSpan_returned_from_readonly_method",
				src: strings.Join([]string{
					`class Holder {`,
					`  xs: i8[] = [1 as i8];`,
					`  leak(): Span<i8> { return mutSpan(this.xs, 0 as u32, 1 as u32); }`,
					`}`,
					`export function g(r: Readonly<Holder>): void { const sp = r.leak(); sp[0] = 2 as i8; }`,
				}, "\n"),
			},
			{
				name: "method_calls_mutating_arrow_field",
				src: strings.Join([]string{
					`class C {`,
					`  x: i8 = 0 as i8;`,
					`  cb: () => void = (): void => { this.x = 1 as i8; };`,
					`  m(): void { this.cb(); }`,
					`}`,
					`export function g(r: Readonly<C>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "local_alias_to_mutating_arrow_field_called",
				src: strings.Join([]string{
					`class C {`,
					`  x: i8 = 0 as i8;`,
					`  cb: () => void = (): void => { this.x = 1 as i8; };`,
					`  m(): void { const f = this.cb; f(); }`,
					`}`,
					`export function g(r: Readonly<C>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "7_deep_nested_closures_alias_chain",
				src: strings.Join([]string{
					`class Box {`,
					`  val: i8 = 0 as i8;`,
					`  m(): void {`,
					`    const a = this;`,
					`    const f1 = (): void => { const b = a;`,
					`    const f2 = (): void => { const c = b;`,
					`    const f3 = (): void => { const d = c;`,
					`    const f4 = (): void => { const e = d;`,
					`    const f5 = (): void => { const f = e;`,
					`    const f6 = (): void => { const g = f;`,
					`    const f7 = (): void => { g.val = 1 as i8; }; f7(); }; f6(); }; f5(); }; f4(); }; f3(); }; f2(); }; f1();`,
					`  }`,
					`}`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "union_return_ro_or_mut_escapes_this",
				src: strings.Join([]string{
					`class Box {`,
					`  val: i8 = 0 as i8;`,
					`  leak(flag: bool): Readonly<Box> | Box { return this; }`,
					`}`,
					`export function g(r: Readonly<Box>): void {`,
					`  const b = r.leak(true);`,
					`  if (b instanceof Box) { b.val = 1 as i8; }`,
					`}`,
				}, "\n"),
			},
			{
				name: "new_wrap_union_ro_or_mut_escapes_this",
				src: strings.Join([]string{
					`class Wrap { b: Box | Readonly<Box>; constructor(b: Box | Readonly<Box>) { this.b = b; } }`,
					`class Box {`,
					`  val: i8 = 0 as i8;`,
					`  leak(): Wrap { return new Wrap(this); }`,
					`}`,
					`export function g(r: Readonly<Box>): void { r.leak(); }`,
				}, "\n"),
			},
			{
				name: "virtual_override_in_subclass_called_from_base",
				src: strings.Join([]string{
					`class Base { helper(): void {} m(): void { this.helper(); } }`,
					`class Sub extends Base { x: i8 = 0 as i8; override helper(): void { this.x = 1 as i8; } }`,
					`export function g(r: Readonly<Sub>): void { r.m(); }`,
				}, "\n"),
			},
		}
		for _, tc := range rejectCases {
			resp := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected Readonly<> mutation rejection, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range resp.Diagnostics {
				if d.Code == "r01-d-scalar-type" {
					hasCode = true
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-d-scalar-type diagnostic, got %+v", tc.name, resp.Diagnostics)
			}
		}
		// Pure sibling subclass calling inherited Base.m() MUST still succeed without false positive!
		pureSiblingSrc := strings.Join([]string{
			`class Base { helper(): void {} m(): void { this.helper(); } }`,
			`class SubMut extends Base { x: i8 = 0 as i8; override helper(): void { this.x = 1 as i8; } }`,
			`class SubPure extends Base { override helper(): void {} }`,
			`export function ok(r: Readonly<SubPure>): void { r.m(); }`,
		}, "\n")
		pureResp := compileHirTest(t, inputFile{Path: "/src/pure_sibling.ts", Content: pureSiblingSrc})
		if pureResp.Status != "ok" {
			t.Fatalf("expected Readonly<SubPure>.m() to pass cleanly, got %+v", pureResp.Diagnostics)
		}
	})

	// 2. HIGH-1: wrapI8..wrapUsize reject float literals, float variables, and NaN while accepting integer sources
	t.Run("wrap_helpers_require_integer_sources", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"float_lit", `export function f(): i8 { return wrapI8(1.5); }`},
			{"float_dot_zero", `export function f(): usize { return wrapUsize(1.0); }`},
			{"f64_var", `export function f(x: f64): i8 { return wrapI8(x); }`},
			{"f32_var", `export function f(x: f32): u16 { return wrapU16(x); }`},
			{"nan", `export function f(): i8 { return wrapI8(NaN); }`},
		}
		for _, tc := range badCases {
			resp := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected wrap float rejection, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range resp.Diagnostics {
				if d.Code == "r01-d-scalar-type" {
					hasCode = true
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-d-scalar-type, got %+v", tc.name, resp.Diagnostics)
			}
		}
		okSrc := strings.Join([]string{
			`export function ok1(): i8 { return wrapI8(300); }`,
			`export function ok2(x: i32): u8 { return wrapU8(x); }`,
			`export function ok3(x: u64): i16 { return wrapI16(x); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/wrap_ok.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected integer wrap helpers to succeed, got %+v", okResp.Diagnostics)
		}
	})

	// 3. HIGH-2: Generic template Tagged<K, V> and CFA-narrowed union getters/methods preserve exact narrowed scalars
	t.Run("cfa_narrowed_tagged_template_and_union_getters_methods", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type Tagged<K, V> = { kind: K; val: V };`,
			`type U = Tagged<"a", i8> | Tagged<"b", i16>;`,
			`export function fTagged(u: U): i8 { if (u.kind === "a") return u.val; return 0 as i8; }`,
			`type U3 = Tagged<"a", i8> | Tagged<"b", i8> | Tagged<"c", f32>;`,
			`export function fTagged3(u: U3): i8 { if (u.kind === "b") return u.val; return 0 as i8; }`,
			`type UNum = Tagged<0, i8> | Tagged<1, f32>;`,
			`export function fNum(u: UNum): i8 { if (u.kind === 0) return u.val; return 0 as i8; }`,
			`class A { kind: "a" = "a"; get val(): i8 { return 1 as i8; } read(): i8 { return 2 as i8; } }`,
			`class B { kind: "b" = "b"; get val(): f32 { return 1.0 as f32; } read(): f32 { return 2.0 as f32; } }`,
			`export function gGetter(u: A | B): i8 { if (u.kind === "a") return u.val; return 0 as i8; }`,
			`export function gMethod(u: A | B): i8 { if (u.kind === "a") return u.read(); return 0 as i8; }`,
			`class GA<T> { kind: "a" = "a"; val: T; constructor(v: T) { this.val = v; } get(): T { return this.val; } }`,
			`class GB<T> { kind: "b" = "b"; val: T; constructor(v: T) { this.val = v; } get(): T { return this.val; } }`,
			`export function gGen(u: GA<i8> | GB<f32>): i8 { if (u.kind === "a") return u.get(); return 0 as i8; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected CFA-narrowed Tagged<K,V> & union getters/methods to compile cleanly, got %+v", okResp.Diagnostics)
		}
		// Ensure returning the wrong narrowed branch (`u.kind === "b"` -> `i16` into `i8`) is STILL rejected!
		badSrc := strings.Join([]string{
			`type Tagged<K, V> = { kind: K; val: V };`,
			`type U = Tagged<"a", i8> | Tagged<"b", i16>;`,
			`export function bad(u: U): i8 { if (u.kind === "b") return u.val; return 0 as i8; }`,
		}, "\n")
		badResp := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: badSrc})
		if badResp.Status == "ok" {
			t.Fatalf("expected wrong narrowed branch i16->i8 to fail")
		}
	})

	// 4. HIGH-3 + MEDIUM-3 + LOW-1: Unified HIR/LSP broken-parse hot-reload parity on Brand & (i8|undefined),
	//    interface getters/call-sigs, class extends, and unannotated getters/methods in intersections!
	t.Run("lsp_broken_parse_unified_hir_parity_intersections_and_brands", func(t *testing.T) {
		baseSrc := strings.Join([]string{
			`interface Brand { readonly __b: "Id"; }`,
			`interface IWithGet { get g(): i8; (x: i8): i16; }`,
			`class Base { a: i8 = 1 as i8; }`,
			`class Sub extends Base { b: i16 = 2 as i16; }`,
			`class Unann { get g() { return 1 as i8; } m() { return 2 as i16; } }`,
			`export function fBrand(id: Brand & (i8 | undefined)): i8 { return id ?? (0 as i8); }`,
			`export function fGet(x: IWithGet & { c: i32 }): i8 { return x.g; }`,
			`export function fExt(x: Sub & { c: i32 }): i8 { return x.a; }`,
			`export function fUnann(x: Unann & { d: i32 }): i8 { return x.g; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": baseSrc},
		})
		// Unchanged + broken syntax elsewhere -> ZERO false hot-reload warnings!
		brokenSame := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": baseSrc + "\nconst broken ="},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range brokenSame.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged broken file: %+v", d)
			}
		}
		// Mutate Brand & (i8|undefined) -> Brand & (i16|undefined) and Unann.m -> f32 under broken syntax -> MUST warn!
		changedSrc := strings.Replace(baseSrc, `Brand & (i8 | undefined)`, `Brand & (i16 | undefined)`, 1)
		changedSrc = strings.Replace(changedSrc, `m() { return 2 as i16; }`, `m() { return 2.0 as f32; }`, 1)
		brokenChanged := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": changedSrc + "\nconst broken ="},
			PrevSignatures: clean.Signatures,
		})
		sawBrand, sawUnann := false, false
		for _, d := range brokenChanged.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				if strings.Contains(d.Message, "'fBrand'") {
					sawBrand = true
				}
				if strings.Contains(d.Message, "'fUnann'") {
					sawUnann = true
				}
			}
		}
		if !sawBrand || !sawUnann {
			t.Fatalf("expected hot-reload warnings for fBrand and fUnann under broken parse, got %+v", brokenChanged.Diagnostics)
		}
	})

	// 5. HIGH-4: Unified 256-diagnostic burst cap across ALL emitters + isolated speculative probes under saturation
	t.Run("unified_256_cap_and_isolated_speculative_probes", func(t *testing.T) {
		var sbAny, sbEq, sbRo, sbGpu strings.Builder
		sbAny.WriteString("export function fAny(): void {\n")
		sbEq.WriteString("export function fEq(a: i32, b: i32): void {\n")
		sbRo.WriteString("class Box { val: i8 = 0 as i8; bump(): void { this.val = 1 as i8; } }\nexport function fRo(r: Readonly<Box>): void {\n")
		for i := 0; i < 320; i++ {
			sbAny.WriteString(fmt.Sprintf("  const x%d: any = 1;\n", i))
			sbEq.WriteString(fmt.Sprintf("  const b%d = a == b;\n", i))
			sbRo.WriteString("  r.bump();\n")
			sbGpu.WriteString(fmt.Sprintf("@gpu_kernel export function k%d(): i32 { return 1; }\n", i))
		}
		sbAny.WriteString("}\n")
		sbEq.WriteString("}\n")
		sbRo.WriteString("}\n")
		for _, tc := range []struct {
			name string
			src  string
		}{
			{"320_any", sbAny.String()},
			{"320_loose_eq", sbEq.String()},
			{"320_readonly_mut", sbRo.String()},
			{"320_gpu_ret", sbGpu.String()},
		} {
			resp := compileHirTest(t, inputFile{Path: "/src/" + tc.name + ".ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected errors", tc.name)
			}
			if len(resp.Diagnostics) > tsfgMaxDiagnostics {
				t.Fatalf("%s: expected <= %d diagnostics, got %d", tc.name, tsfgMaxDiagnostics, len(resp.Diagnostics))
			}
		}
		// Speculative probe soundness under saturation: 260 i8->i16 errors in dep.ts + bad `ro as Box[]` cast in main.ts!
		var depSb strings.Builder
		depSb.WriteString("export function burst(): void {\n")
		for i := 0; i < 260; i++ {
			depSb.WriteString(fmt.Sprintf("  const v%d: i16 = 1 as i8;\n", i))
		}
		depSb.WriteString("}\n")
		mainSrc := strings.Join([]string{
			`import { burst } from "./dep";`,
			`class Box { val: i8 = 0 as i8; }`,
			`export function badCast(ro: readonly Box[]): Box[] { burst(); return ro as Box[]; }`,
		}, "\n")
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": mainSrc, "/src/dep.ts": depSb.String()},
		})
		foundBadCast := false
		for _, d := range lspResp.Diagnostics {
			if d.Code == "r01-d-scalar-type" {
				foundBadCast = true
			}
		}
		if !foundBadCast {
			t.Fatalf("expected bad `ro as Box[]` cast diagnostic to survive 260 errors in dep.ts, got %+v", lspResp.Diagnostics)
		}
	})

	// 6. MEDIUM-1: lspSignatureHelp instantiates direct generic calls (`id<i8>(`), generic `new Box<i8>(`, and generic methods
	t.Run("lsp_signature_help_generic_call_and_new", func(t *testing.T) {
		prelude := strings.Join([]string{
			`function id<T>(x: T): T { return x; }`,
			`class Box<T> {`,
			`  v: T;`,
			`  constructor(v: T) { this.v = v; }`,
			`  map<U>(fn: (x: T) => U): Box<U> { return new Box<U>(fn(this.v)); }`,
			`}`,
		}, "\n")
		idResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 6, Character: 36,
			Files: map[string]string{"/src/main.ts": prelude + "\nexport function u1(): void { id<i8>( }"},
		})
		if idResp.SignatureHelp == nil || len(idResp.SignatureHelp.Signatures) == 0 || idResp.SignatureHelp.Signatures[0].Label != "id(x: i8): i8" {
			t.Fatalf("expected `id(x: i8): i8`, got %+v", idResp.SignatureHelp)
		}
		newResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 6, Character: 41,
			Files: map[string]string{"/src/main.ts": prelude + "\nexport function u2(): void { new Box<i8>( }"},
		})
		if newResp.SignatureHelp == nil || len(newResp.SignatureHelp.Signatures) == 0 || newResp.SignatureHelp.Signatures[0].Label != "Box(v: i8): Box<i8>" {
			t.Fatalf("expected `Box(v: i8): Box<i8>`, got %+v", newResp.SignatureHelp)
		}
		mapResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 6, Character: 50,
			Files: map[string]string{"/src/main.ts": prelude + "\nexport function u3(b: Box<i8>): void { b.map<f32>( }"},
		})
		if mapResp.SignatureHelp == nil || len(mapResp.SignatureHelp.Signatures) == 0 || mapResp.SignatureHelp.Signatures[0].Label != "b.map(fn: (x: i8) => f32): Box<f32>" {
			t.Fatalf("expected `b.map(fn: (x: i8) => f32): Box<f32>`, got %+v", mapResp.SignatureHelp)
		}
	})

	// 7. MEDIUM-2: LSP Query<[Read<Box<i8>>]> filters setters & mutating methods while Query<[Write<Box<i8>>]> keeps them
	t.Run("lsp_completion_filters_mutating_members_on_readonly_and_query_read", func(t *testing.T) {
		readSrc := strings.Join([]string{
			`@component class Box<T> {`,
			`  value: T;`,
			`  constructor(v: T) { this.value = v; }`,
			`  get(): T { return this.value; }`,
			`  set(v: T): void { this.value = v; }`,
			`  set writeOnly(v: T) { this.value = v; }`,
			`}`,
			`@system export function tickRead(q: Query<[Read<Box<i8>>]>): void {`,
			`  for (const [b] of q) {`,
			`    b.`,
			`  }`,
			`}`,
		}, "\n")
		compRead := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 9, Character: 6,
			Files: map[string]string{"/src/main.ts": readSrc},
		})
		readLabels := map[string]string{}
		for _, it := range compRead.Completions {
			readLabels[it.Label] = it.Detail
		}
		if readLabels["value"] != "i8" || readLabels["get"] != "() => i8" {
			t.Fatalf("expected Query<[Read<Box<i8>>]> to include value:i8 and get:()=>i8, got %+v", readLabels)
		}
		if _, hasSet := readLabels["set"]; hasSet {
			t.Fatalf("expected Query<[Read<Box<i8>>]> to filter mutating method set, got %+v", readLabels)
		}
		if _, hasWO := readLabels["writeOnly"]; hasWO {
			t.Fatalf("expected Query<[Read<Box<i8>>]> to filter write-only setter, got %+v", readLabels)
		}
		writeSrc := strings.Replace(readSrc, `Read<Box<i8>>`, `Write<Box<i8>>`, 1)
		compWrite := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 9, Character: 6,
			Files: map[string]string{"/src/main.ts": writeSrc},
		})
		writeLabels := map[string]string{}
		for _, it := range compWrite.Completions {
			writeLabels[it.Label] = it.Detail
		}
		if writeLabels["set"] != "(v: i8) => void" {
			t.Fatalf("expected Query<[Write<Box<i8>>]> to keep mutating method set, got %+v", writeLabels)
		}
	})
}
