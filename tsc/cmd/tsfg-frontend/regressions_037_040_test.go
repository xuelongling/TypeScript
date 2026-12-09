// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 37-40).
package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview37AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Boolean-literal discriminated unions narrow cleanly without panicking on TypeFlagsBooleanLiteral
	t.Run("boolean_literal_discriminated_union_no_panic", func(t *testing.T) {
		src := strings.Join([]string{
			`type TB<K, V> = { ok: K; val: V };`,
			`type U = TB<true, i8> | TB<false, f32>;`,
			`export function f(u: U): i8 { if (u.ok === true) return u.val; return 0 as i8; }`,
			`export function g(u: U): f32 { if (u.ok === false) return u.val; return 0.0 as f32; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected boolean-literal discriminated union to compile cleanly, got %+v", resp.Diagnostics)
		}
	})

	// 2. HIGH-1: Readonly<T> deep-mutation soundness across captured env_var locals, mutable field call/return escapes, and local container insertions
	t.Run("readonly_deep_mutation_captured_env_escapes_and_container_taint", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "captured_self_env_var_prop_set",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): void { const self = this; const f = (): i8 => self.val; self.val = 1 as i8; f(); } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "captured_self_env_var_method_call",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; bump(): void { this.val = 1 as i8; } m(): void { const self = this; const f = (): i8 => self.val; self.bump(); f(); } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "captured_this_xs_env_var_elem_set",
				src: strings.Join([]string{
					`class Holder { xs: i8[] = [1 as i8]; m(): void { const a = this.xs; const f = (): i8 => a[0]; a[0] = 2 as i8; f(); } }`,
					`export function g(r: Readonly<Holder>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "pass_this_xs_to_mutating_helper",
				src: strings.Join([]string{
					`function mutArr(a: i8[]): void { a.push(2 as i8); }`,
					`class Holder { xs: i8[] = [1 as i8]; m(): void { mutArr(this.xs); } }`,
					`export function g(r: Readonly<Holder>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "return_composite_wrapping_mutable_child",
				src: strings.Join([]string{
					`class Child { x: i8 = 0 as i8; }`,
					`class Outer { ch: Child = new Child(); leak(): { c: Child } { return { c: this.ch }; } }`,
					`export function g(r: Readonly<Outer>): void { r.leak().c.x = 1 as i8; }`,
				}, "\n"),
			},
			{
				name: "return_readonly_field_wrapping_mutable_child",
				src: strings.Join([]string{
					`class Child { x: i8 = 0 as i8; }`,
					`class Outer { ch: Child = new Child(); leak(): { readonly c: Child } { return { c: this.ch }; } }`,
					`export function g(r: Readonly<Outer>): void { r.leak().c.x = 1 as i8; }`,
				}, "\n"),
			},
			{
				name: "local_array_push_this_mutation",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): void { const xs: Box[] = []; xs.push(this); xs[0].val = 1 as i8; } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "local_set_add_this_return_escape",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): Set<Box> { const s = new Set<Box>(); s.add(this); return s; } }`,
					`export function g(r: Readonly<Box>): Set<Box> { return r.m(); }`,
				}, "\n"),
			},
			{
				name: "local_map_set_this_get_mutation",
				src: strings.Join([]string{
					`class Box { val: i8 = 0 as i8; m(): void { const m = new Map<string, Box>(); m.set("k", this); const b = m.get("k"); if (b !== undefined) { b.val = 1 as i8; } } }`,
					`export function g(r: Readonly<Box>): void { r.m(); }`,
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
				t.Fatalf("%s: expected r01-d-scalar-type, got %+v", tc.name, resp.Diagnostics)
			}
		}
		// Valid readonly reads (passing this.ch to Readonly<Child>, local ReadSpan<i8> borrow) remain allowed!
		okSrc := strings.Join([]string{
			`class Child { x: i8 = 1 as i8; }`,
			`function readChild(c: Readonly<Child>): i8 { return c.x; }`,
			`class Outer {`,
			`  ch: Child = new Child();`,
			`  xs: i8[] = [1 as i8];`,
			`  peek(): i8 { return readChild(this.ch); }`,
			`  spanFirst(): i8 { const sp = readSpan(this.xs, 0 as u32, 1 as u32); return sp[0]; }`,
			`}`,
			`export function ok(r: Readonly<Outer>): i8 { return r.peek() + r.spanFirst(); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/ro_ok.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected valid Readonly<Child> & ReadSpan<i8> calls to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 3. HIGH-2: Generic interface/class literal tags, const enum tags, nested aliases, and identifier CFA narrowing
	t.Run("cfa_narrowing_generic_iface_class_const_enum_alias_and_ident", func(t *testing.T) {
		src := strings.Join([]string{
			`interface ITagged<K, V> { kind: K; val: V; }`,
			`type UI = ITagged<"a", i8> | ITagged<"b", f32>;`,
			`export function fI(u: UI): i8 { if (u.kind === "a") return u.val; return 0 as i8; }`,
			`class CTagged<K, V> { kind: K; val: V; constructor(k: K, v: V) { this.kind = k; this.val = v; } }`,
			`type UC = CTagged<"a", i8> | CTagged<"b", f32>;`,
			`export function fC(u: UC): i8 { if (u.kind === "a") return u.val; return 0 as i8; }`,
			`const enum Kind { A = 1, B = 2 }`,
			`type TE<K, V> = { kind: K; val: V };`,
			`type UE = TE<Kind.A, i8> | TE<Kind.B, f32>;`,
			`export function fE(u: UE): i8 { if (u.kind === Kind.A) return u.val; return 0 as i8; }`,
			`type Id<X> = X;`,
			`type TI<K, V> = { kind: Id<K>; val: V };`,
			`type UId = TI<"a", i8> | TI<"b", f32>;`,
			`export function fId(u: UId): i8 { if (u.kind === "a") return u.val; return 0 as i8; }`,
			`type A = { kind: "a"; val: i8 };`,
			`type B = { kind: "b"; val: f32 };`,
			`function takesA(a: A): i8 { return a.val; }`,
			`export function fIdent(u: A | B): i8 { if (u.kind === "a") return takesA(u); return 0 as i8; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected all H-2 CFA narrowing forms to pass, got %+v", resp.Diagnostics)
		}
	})

	// 4. HIGH-3: Root-file diagnostics are never starved by >= 256 errors in earlier-alphabetical dependencies
	t.Run("root_file_diagnostics_survive_270_dep_errors_in_hir_and_lsp", func(t *testing.T) {
		var depSb strings.Builder
		for i := 0; i < 270; i++ {
			depSb.WriteString(fmt.Sprintf("export const x%d: string = ((): i32 => 1)();\n", i))
		}
		zSrc := strings.Join([]string{
			`import { x0 } from "./a";`,
			`class Sec { private secret: i32 = 1; }`,
			`export function f(): i32 { const _s = x0; return new Sec().secret; }`,
		}, "\n")
		// LSP diagnostics on /src/z.ts MUST report TS2341
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/z.ts",
			Files: map[string]string{"/src/a.ts": depSb.String(), "/src/z.ts": zSrc},
		})
		foundLspZ := false
		for _, d := range lspResp.Diagnostics {
			if d.Code == "TS2341" {
				foundLspZ = true
			}
		}
		if !foundLspZ {
			t.Fatalf("expected TS2341 in LSP diagnostics for /src/z.ts, got %+v", lspResp.Diagnostics)
		}
		// HIR compile with rootFile=/src/z.ts MUST be capped at 256 AND retain /src/z.ts's TS2341!
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/z.ts",
			Files: []inputFile{
				{Path: "/src/a.ts", Content: depSb.String()},
				{Path: "/src/z.ts", Content: zSrc},
			},
		})
		if len(hirResp.Diagnostics) > tsfgMaxDiagnostics {
			t.Fatalf("expected <= %d diagnostics, got %d", tsfgMaxDiagnostics, len(hirResp.Diagnostics))
		}
		foundHirZ := false
		for _, d := range hirResp.Diagnostics {
			if d.Span.File == "/src/z.ts" && d.Code == "TS2341" {
				foundHirZ = true
			}
		}
		if !foundHirZ {
			t.Fatalf("expected /src/z.ts TS2341 to survive 270 errors in /src/a.ts")
		}
	})

	// 5. HIGH-4: lspCompletion filters mutating methods on Readonly<Interface>, Query<[Read<Interface>]>, Readonly<{...}> and preserves MethodSignature scalars
	t.Run("lsp_completion_filters_readonly_interface_query_and_inline_struct_lit", func(t *testing.T) {
		ifaceSrc := strings.Join([]string{
			`interface IBox { val: i8; bump(): void; pure(): i8; }`,
			`@component class Box implements IBox {`,
			`  val: i8 = 1 as i8;`,
			`  bump(): void { this.val = 2 as i8; }`,
			`  pure(): i8 { return this.val; }`,
			`}`,
			`export function fIface(r: Readonly<IBox>): void { r. }`,
			`@system export function tick(q: Query<[Read<IBox>]>): void { for (const [b] of q) { b. } }`,
		}, "\n")
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 6, Character: 52,
			Files: map[string]string{"/src/main.ts": ifaceSrc},
		})
		m1 := map[string]string{}
		for _, it := range r1.Completions {
			m1[it.Label] = it.Detail
		}
		if _, hasBump := m1["bump"]; hasBump || m1["pure"] != "() => i8" || m1["val"] != "i8" {
			t.Fatalf("Readonly<IBox> completions wrong: %+v", m1)
		}
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 7, Character: 87,
			Files: map[string]string{"/src/main.ts": ifaceSrc},
		})
		m2 := map[string]string{}
		for _, it := range r2.Completions {
			m2[it.Label] = it.Detail
		}
		if _, hasBump := m2["bump"]; hasBump || m2["pure"] != "() => i8" || m2["val"] != "i8" {
			t.Fatalf("Query<[Read<IBox>]> completions wrong: %+v", m2)
		}
		litSrc := strings.Join([]string{
			`export function fLit(): void {`,
			`  const ro: Readonly<{ v: i8; inc(): void; pure(): i8 }> = {`,
			`    v: 1 as i8,`,
			`    inc(): void { this.v = 2 as i8; },`,
			`    pure(): i8 { return this.v; },`,
			`  };`,
			`  ro.`,
			`}`,
		}, "\n")
		r3 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 6, Character: 5,
			Files: map[string]string{"/src/main.ts": litSrc},
		})
		m3 := map[string]string{}
		for _, it := range r3.Completions {
			m3[it.Label] = it.Detail
		}
		if _, hasInc := m3["inc"]; hasInc || m3["pure"] != "() => i8" || m3["v"] != "i8" {
			t.Fatalf("Readonly<{...}> completions wrong: %+v", m3)
		}
	})

	// 6. HIGH-5: lspSignatureHelp works when cursor sits after trailing whitespace following `(` or `,` in incomplete calls
	t.Run("lsp_signature_help_after_whitespace_in_incomplete_calls", func(t *testing.T) {
		src1 := "function id<T>(x: T): T { return x; }\nexport function u1(): void { id<i8>( }"
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 1, Character: 37,
			Files: map[string]string{"/src/main.ts": src1},
		})
		if r1.SignatureHelp == nil || len(r1.SignatureHelp.Signatures) == 0 || r1.SignatureHelp.Signatures[0].Label != "id(x: i8): i8" {
			t.Fatalf("expected `id(x: i8): i8` after trailing space, got %+v", r1.SignatureHelp)
		}
		src2 := "function pair<A, B>(a: A, b: B): void {}\nexport function u2(): void { pair<i8, f32>(1 as i8,  }"
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 1, Character: 53,
			Files: map[string]string{"/src/main.ts": src2},
		})
		if r2.SignatureHelp == nil || len(r2.SignatureHelp.Signatures) == 0 || r2.SignatureHelp.Signatures[0].Label != "pair(a: i8, b: f32): void" || r2.SignatureHelp.ActiveParameter != 1 {
			t.Fatalf("expected `pair(a: i8, b: f32): void` (activeParam=1) after `,  `, got %+v", r2.SignatureHelp)
		}
	})

	// 7. MEDIUM-1: lspDisplayHirType preserves identifiers containing `__` and never leaks mangled specialization hashes
	t.Run("lsp_hover_preserves_dunder_identifiers_without_hash_leak", func(t *testing.T) {
		src := strings.Join([]string{
			`export class My__Box<T> { v: T; constructor(v: T) { this.v = v; } }`,
			`export class Plain__Vec { x: i8 = 0 as i8; }`,
			`export function make(x: My__Box<i8>) { return new My__Box<i8[]>([x.v]); }`,
			`export function use() {`,
			`  const b = make(new My__Box<i8>(1 as i8));`,
			`  const v = new Plain__Vec();`,
			`  return b;`,
			`}`,
		}, "\n")
		hvV := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 5, Character: 8,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hvV.Hover == nil || !strings.Contains(hvV.Hover.Contents, "Plain__Vec") {
			t.Fatalf("expected hover on `v` to preserve `Plain__Vec`, got %+v", hvV.Hover)
		}
		hvB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 4, Character: 8,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hvB.Hover == nil || !strings.Contains(hvB.Hover.Contents, "My__Box<Array<i8>>") {
			t.Fatalf("expected hover on `b` to show `My__Box<Array<i8>>`, got %+v", hvB.Hover)
		}
		hvMake := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 2, Character: 16,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hvMake.Hover == nil || !strings.Contains(hvMake.Hover.Contents, "My__Box<Array<i8>>") || strings.Contains(hvMake.Hover.Contents, "Array_i8") {
			t.Fatalf("expected hover on `make` to show unmangled `My__Box<Array<i8>>`, got %+v", hvMake.Hover)
		}
	})

	// 8. LOW-1: wrapI64 / wrapI8 accept 64-bit untyped integer literals (`5000000000`) while still rejecting float tokens
	t.Run("wrap_helpers_accept_64bit_integer_literals", func(t *testing.T) {
		src := strings.Join([]string{
			`export function w64(): i64 { return wrapI64(5000000000); }`,
			`export function w8(): i8 { return wrapI8(5000000000); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected 64-bit integer literals in wrapI64/wrapI8 to succeed, got %+v", resp.Diagnostics)
		}
	})
}

func TestTsfgReview38AdversarialRegressions(t *testing.T) {
	// 1. H-1a: Deep Readonly<T> soundness (passing/returning this as shallow Readonly<Outer> with mutable inner/array fields)
	t.Run("readonly_deep_mutation_escapes_via_shallow_ro_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "pass_this_to_shallow_readonly_outer_with_mutable_inner",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; inc(): void { this.x = 1 as i8; } }`,
					`function sneak(r: Readonly<Outer>): void { r.inner.inc(); }`,
					`class Outer { inner: Inner = new Inner(); m(): void { sneak(this); } }`,
					`export function g(r: Readonly<Outer>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "pass_this_to_shallow_readonly_outer_with_readonly_array",
				src: strings.Join([]string{
					`function sneakArr(r: Readonly<Outer>): void { r.xs.push(9 as i8); }`,
					`class Outer { readonly xs: i8[] = [1 as i8]; m(): void { sneakArr(this); } }`,
					`export function g(r: Readonly<Outer>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "return_this_as_shallow_readonly_outer_with_mutable_inner",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; inc(): void { this.x = 1 as i8; } }`,
					`class Outer { inner: Inner = new Inner(); roView(): Readonly<Outer> { return this; } }`,
					`export function g(r: Readonly<Outer>): void { r.roView().inner.inc(); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected Readonly<> deep-mutation rejection, got status=ok", tc.name)
			}
		}
		// Coinductively deeply-readonly recursive type and scalar-only Readonly<Leaf> remain allowed!
		okSrc := strings.Join([]string{
			`class Leaf { x: i8 = 0 as i8; }`,
			`function readLeaf(r: Readonly<Leaf>): i8 { return r.x; }`,
			`class RoNode { readonly v: i8 = 1 as i8; readonly next: Readonly<RoNode> | null = null; selfRo(): Readonly<RoNode> { return this; } }`,
			`class Holder { leaf: Leaf = new Leaf(); peek(): i8 { return readLeaf(this.leaf); } }`,
			`export function ok(h: Readonly<Holder>, n: Readonly<RoNode>): i8 { return h.peek() + n.selfRo().v; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected deeply-readonly Leaf & RoNode to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. H-1b: HOF array/Map/Set callbacks on containers holding `this` or `this.<field>`
	t.Run("readonly_hof_callbacks_holding_this_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"forEach", `[this].forEach((b: Box) => { b.v = 1 as i8; });`},
			{"map", `[this].map((b: Box): i8 => { b.v = 1 as i8; return b.v; });`},
			{"filter", `[this].filter((b: Box): bool => { b.v = 1 as i8; return true; });`},
			{"find", `[this].find((b: Box): bool => { b.v = 1 as i8; return true; });`},
			{"some", `[this].some((b: Box): bool => { b.v = 1 as i8; return true; });`},
			{"every", `[this].every((b: Box): bool => { b.v = 1 as i8; return true; });`},
			{"reduce", `[this].reduce((acc: i8, b: Box): i8 => { b.v = 1 as i8; return acc; }, 0 as i8);`},
			{"sort", `[this].sort((a: Box, b: Box): i32 => { a.v = 1 as i8; return 0 as i32; });`},
			{"map_forEach", `const m = new Map<i32, Box>(); m.set(1, this); m.forEach((v: Box, _k: i32) => { v.v = 1 as i8; });`},
			{"set_forEach", `const s = new Set<Box>(); s.add(this); s.forEach((v: Box) => { v.v = 1 as i8; });`},
		}
		for _, tc := range cases {
			src := strings.Join([]string{
				`class Box {`,
				`  v: i8 = 0 as i8;`,
				`  m(): void { ` + tc.body + ` }`,
				`}`,
				`export function g(r: Readonly<Box>): void { r.m(); }`,
			}, "\n")
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
			if resp.Status == "ok" {
				t.Fatalf("HOF %s: expected Readonly<Box> mutation rejection, got status=ok", tc.name)
			}
		}
		// Pure HOF read over `[this]` remains allowed!
		pureSrc := strings.Join([]string{
			`class Box {`,
			`  v: i8 = 2 as i8;`,
			`  sum(): i8 {`,
			`    let total: i8 = 0 as i8;`,
			`    [this].forEach((b: Box) => { total = total + b.v; });`,
			`    return total;`,
			`  }`,
			`}`,
			`export function ok(r: Readonly<Box>): i8 { return r.sum(); }`,
		}, "\n")
		pureResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: pureSrc})
		if pureResp.Status != "ok" {
			t.Fatalf("expected pure [this].forEach read to pass, got %+v", pureResp.Diagnostics)
		}
	})

	// 3. H-2a & H-2b: Order-independent generic discriminated unions & distinct TypeIDs with identical erased payload types
	t.Run("generic_discriminated_unions_order_independent_and_distinct_payloads", func(t *testing.T) {
		// Order-independent: `new CTagged<"a", f32>(...)` BEFORE `function f(u: CTagged<"a", f32> | CTagged<"b", i8>)`
		orderSrc := strings.Join([]string{
			`class CTagged<K extends string, V> {`,
			`  constructor(public readonly kind: K, public val: V) {}`,
			`}`,
			`export const seed = new CTagged<"a", f32>("a", 1.0 as f32);`,
			`export function f(u: CTagged<"a", f32> | CTagged<"b", i8>): f32 {`,
			`  if (u.kind === "a") {`,
			`    const v: f32 = u.val;`,
			`    return v;`,
			`  }`,
			`  const b: i8 = u.val;`,
			`  return toF32(b);`,
			`}`,
		}, "\n")
		orderResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: orderSrc})
		if orderResp.Status != "ok" {
			t.Fatalf("expected order-independent generic class discriminated union to compile cleanly, got %+v", orderResp.Diagnostics)
		}
		// Identical erased payload types (`CTagged<"a", i8> | CTagged<"b", i8>` & `ITagged<"a", i8> | ITagged<"b", i8>`) stay distinct HIR TypeIDs!
		samePayloadSrc := strings.Join([]string{
			`interface ITagged<K extends string, V> { readonly kind: K; val: V; }`,
			`class CTagged<K extends string, V> {`,
			`  readonly kind: K;`,
			`  val: V;`,
			`  constructor(kind: K, val: V) { this.kind = kind; this.val = val; }`,
			`}`,
			`export function fClass(u: CTagged<"a", i8> | CTagged<"b", i8>): i8 {`,
			`  if (u.kind === "a") { return u.val; }`,
			`  return u.val;`,
			`}`,
			`export function fIface(u: ITagged<"a", i8> | ITagged<"b", i8>): i8 {`,
			`  if (u.kind === "a") { return u.val; }`,
			`  return u.val;`,
			`}`,
		}, "\n")
		sameResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: samePayloadSrc})
		if sameResp.Status != "ok" || sameResp.Program == nil {
			t.Fatalf("expected identical-payload generic discriminated union to compile cleanly, got %+v", sameResp.Diagnostics)
		}
		for _, fnName := range []string{"fClass", "fIface"} {
			var found *tsfgHirFunction
			for i := range sameResp.Program.Functions {
				if sameResp.Program.Functions[i].Name == fnName {
					found = &sameResp.Program.Functions[i]
					break
				}
			}
			if found == nil || len(found.Params) != 1 {
				t.Fatalf("missing function %s in HIR", fnName)
			}
			arms := splitUnionTopLevel(found.Params[0].Type)
			if len(arms) != 2 || arms[0] == arms[1] {
				t.Fatalf("%s: expected 2 distinct HIR union arms for distinct literal tags with identical erased payload, got %q", fnName, found.Params[0].Type)
			}
		}
	})

	// 4. H-3: Dedicated rootDiags buffer survives 4+ broken dependencies x 260 errors each in BOTH HIR and LSP modes
	t.Run("root_diagnostics_survive_four_dep_overflow_hir_and_lsp", func(t *testing.T) {
		var depSb strings.Builder
		for i := 0; i < 260; i++ {
			fmt.Fprintf(&depSb, "export function bad_%d(): i8 { return %d as f32; }\n", i, i)
		}
		depSrc := depSb.String()
		mainSrc := strings.Join([]string{
			`import { bad_0 as a0 } from "./dep1";`,
			`import { bad_0 as b0 } from "./dep2";`,
			`import { bad_0 as c0 } from "./dep3";`,
			`import { bad_0 as d0 } from "./dep4";`,
			`export function rootBad(): i8 {`,
			`  const s: i8 = a0() + b0() + c0() + d0();`,
			`  const bad: i8 = 1.0 as f32;`,
			`  return s + bad;`,
			`}`,
		}, "\n")
		files := []inputFile{
			{Path: "/src/dep1.ts", Content: depSrc},
			{Path: "/src/dep2.ts", Content: depSrc},
			{Path: "/src/dep3.ts", Content: depSrc},
			{Path: "/src/dep4.ts", Content: depSrc},
			{Path: "/src/z_main.ts", Content: mainSrc},
		}
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/z_main.ts",
			Files:    files,
		})
		foundRootHir := false
		for _, d := range hirResp.Diagnostics {
			if d.Span.File == "/src/z_main.ts" && d.Code == "r01-d-scalar-type" {
				foundRootHir = true
				break
			}
		}
		if !foundRootHir {
			t.Fatalf("HIR mode: expected /src/z_main.ts diagnostic to survive 4x260 dep errors, got %d diags (first=%+v)", len(hirResp.Diagnostics), hirResp.Diagnostics[0])
		}
		lspFiles := map[string]string{}
		for _, f := range files {
			lspFiles[f.Path] = f.Content
		}
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/z_main.ts", Files: lspFiles,
		})
		foundRootLsp := false
		for _, d := range lspResp.Diagnostics {
			if d.Code == "r01-d-scalar-type" {
				foundRootLsp = true
				break
			}
		}
		if !foundRootLsp {
			t.Fatalf("LSP mode: expected /src/z_main.ts diagnostic to survive 4x260 dep errors, got %+v", lspResp.Diagnostics)
		}
	})

	// 5. M-1: lspDisplayHirType formats generic interfaces and generic recursive aliases without unsubstituted `T` or mangled hashes
	t.Run("lsp_hover_formats_generic_interface_and_recursive_alias", func(t *testing.T) {
		src := strings.Join([]string{
			`export interface My__Iface<T> { v: T; }`,
			`export type Node__List<T> = { val: T; next: Node__List<T> | null };`,
			`export function makeIface(x: My__Iface<i8[]>) { return x; }`,
			`export function makeNode(n: Node__List<i8[]>) { return n; }`,
			`export function use(x: My__Iface<i8[]>, n: Node__List<i8[]>) {`,
			`  const i = makeIface(x);`,
			`  const l = makeNode(n);`,
			`  return i;`,
			`}`,
		}, "\n")
		hvI := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 5, Character: 8,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hvI.Hover == nil || !strings.Contains(hvI.Hover.Contents, "My__Iface<Array<i8>>") || strings.Contains(hvI.Hover.Contents, "My__Iface<T>") {
			t.Fatalf("expected hover on `i` to show `My__Iface<Array<i8>>`, got %+v", hvI.Hover)
		}
		hvL := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/main.ts", Line: 6, Character: 8,
			Files: map[string]string{"/src/main.ts": src},
		})
		if hvL.Hover == nil || !strings.Contains(hvL.Hover.Contents, "Node__List<Array<i8>>") || strings.Contains(hvL.Hover.Contents, "Array_i8") {
			t.Fatalf("expected hover on `l` to show unmangled `Node__List<Array<i8>>`, got %+v", hvL.Hover)
		}
	})

	// 6. M-2: lspCompletion filters transitive `this`-mutating methods on Readonly<typeof o>
	t.Run("lsp_completion_filters_transitive_mutators_on_readonly_typeof_obj", func(t *testing.T) {
		src := strings.Join([]string{
			`const o = {`,
			`  v: 0 as i8,`,
			`  xs: [1 as i8],`,
			`  bump(): void { this.v = 1 as i8; },`,
			`  inc(): void { this.bump(); },`,
			`  pushIt(): void { this.xs.push(2 as i8); },`,
			`  pure(): i8 { return this.v; },`,
			`};`,
			`export function f(r: Readonly<typeof o>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 9, Character: 4,
			Files: map[string]string{"/src/main.ts": src},
		})
		labels := map[string]bool{}
		for _, it := range resp.Completions {
			labels[it.Label] = true
		}
		if !labels["v"] || !labels["xs"] || !labels["pure"] || labels["bump"] || labels["inc"] || labels["pushIt"] {
			t.Fatalf("Readonly<typeof o> completions wrong (expected v/xs/pure, excluded bump/inc/pushIt), got %+v", labels)
		}
	})

	// 7. M-3: lspSignatureHelp balanced-paren scan handles nested `)` inside unclosed calls and closed calls cleanly
	t.Run("lsp_signature_help_nested_parens_and_closed_calls", func(t *testing.T) {
		prelude := strings.Join([]string{
			`function id<T>(x: T): T { return x; }`,
			`function pair<A, B>(a: A, b: B): B { return b; }`,
		}, "\n")
		// Unclosed outer call with parenthesized argument followed by trailing space
		line1 := `export function u1(): void { id<i8>( (1 as i8)  }`
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: len(line1) - 2,
			Files: map[string]string{"/src/main.ts": prelude + "\n" + line1},
		})
		if r1.SignatureHelp == nil || len(r1.SignatureHelp.Signatures) == 0 || r1.SignatureHelp.Signatures[0].Label != "id(x: i8): i8" || r1.SignatureHelp.ActiveParameter != 0 {
			t.Fatalf("expected `id(x: i8): i8` (activeParam=0) for `id<i8>( (1 as i8) `, got %+v", r1.SignatureHelp)
		}
		// Unclosed outer `pair` after closed inner `id<i8>(1 as i8)` + trailing space
		line2 := `export function u2(): void { pair<i8, f32>(id<i8>(1 as i8)  }`
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: len(line2) - 2,
			Files: map[string]string{"/src/main.ts": prelude + "\n" + line2},
		})
		if r2.SignatureHelp == nil || len(r2.SignatureHelp.Signatures) == 0 || r2.SignatureHelp.Signatures[0].Label != "pair(a: i8, b: f32): f32" || r2.SignatureHelp.ActiveParameter != 0 {
			t.Fatalf("expected outer `pair(a: i8, b: f32): f32` (activeParam=0) for `pair<i8, f32>(id<i8>(1 as i8) `, got %+v", r2.SignatureHelp)
		}
		// After comma following closed inner call -> activeParameter == 1
		line3 := `export function u3(): void { pair<i8, f32>(id<i8>(1 as i8),  }`
		r3 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: len(line3) - 2,
			Files: map[string]string{"/src/main.ts": prelude + "\n" + line3},
		})
		if r3.SignatureHelp == nil || len(r3.SignatureHelp.Signatures) == 0 || r3.SignatureHelp.Signatures[0].Label != "pair(a: i8, b: f32): f32" || r3.SignatureHelp.ActiveParameter != 1 {
			t.Fatalf("expected outer `pair(a: i8, b: f32): f32` (activeParam=1) after `, `, got %+v", r3.SignatureHelp)
		}
		// Fully closed call followed by trailing space -> nil!
		line4 := `export function u4(): void { id<i8>(1 as i8)  }`
		r4 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: len(line4) - 2,
			Files: map[string]string{"/src/main.ts": prelude + "\n" + line4},
		})
		if r4.SignatureHelp != nil {
			t.Fatalf("expected nil signatureHelp after closed `id<i8>(1 as i8) `, got %+v", r4.SignatureHelp)
		}
		// String literal `")"` inside unclosed call does NOT close it!
		line5 := `export function u5(): void { id<string>(")"  }`
		r5 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: len(line5) - 2,
			Files: map[string]string{"/src/main.ts": prelude + "\n" + line5},
		})
		if r5.SignatureHelp == nil || len(r5.SignatureHelp.Signatures) == 0 || r5.SignatureHelp.Signatures[0].Label != "id(x: string): string" {
			t.Fatalf("expected `id(x: string): string` for string containing `)`, got %+v", r5.SignatureHelp)
		}
	})

	// 8. L-1: Unary `+` and wide 64-bit integer literals in `wrap*`, `toI64`/`i64Checked`, `toU64`, `toIsize`, `toUsize`
	t.Run("wide_integer_literal_hinting_unary_plus_and_64bit_checked", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`export function wp(): i8 { return wrapI8(+5000000000); }`,
			`export function c1(): i64 { return toI64(5000000000); }`,
			`export function c2(): i64 { return i64Checked(+5000000000); }`,
			`export function c3(): u64 { return toU64(5000000000); }`,
			`export function c4(): isize { return toIsize(5000000000); }`,
			`export function c5(): usize { return toUsize(5000000000); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" || okResp.Program == nil {
			t.Fatalf("expected unary `+` & 64-bit checked integer literals to succeed, got %+v", okResp.Diagnostics)
		}
		// Verify `toI64(5000000000)` lowered the literal argument as lossless `i64`, not `f64`!
		for _, fn := range okResp.Program.Functions {
			if fn.Name == "c1" {
				if len(fn.Body) == 0 || fn.Body[0].Expr == nil || fn.Body[0].Expr.Left == nil || fn.Body[0].Expr.Left.Type != "i64" {
					t.Fatalf("expected `toI64(5000000000)` operand type `i64`, got %+v", fn.Body)
				}
			}
		}
		// Float token `+5000000000.0` in `wrapI8` MUST still fail!
		badResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: `export function bad(): i8 { return wrapI8(+5000000000.0); }`})
		if badResp.Status == "ok" {
			t.Fatalf("expected wrapI8(+5000000000.0) float token to be rejected")
		}
	})

	// 9. L-2: StaticFields[i].Index matches globals[j].SlotIndex after stripping `const C = Class` aliases
	t.Run("static_field_index_synced_after_const_class_alias_strip", func(t *testing.T) {
		src := strings.Join([]string{
			`class Foo { static count: i32 = 7; }`,
			`const Alias = Foo;`,
			`class Bar { static val: i32 = 9; }`,
			`export function readBoth(): i32 { return Alias.count + Bar.val; }`,
		}, "\n")
		// Put alias BEFORE Bar so stripping Alias shifts Bar.val's SlotIndex!
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected clean compile, got %+v", resp.Diagnostics)
		}
		globalSlot := map[string]int{}
		for _, g := range resp.Program.Globals {
			globalSlot[g.ID] = g.SlotIndex
		}
		checked := 0
		for _, td := range resp.Program.Types {
			for _, sf := range td.StaticFields {
				gID := fmt.Sprintf("global:%s:%s.%s", td.ModulePath, td.Name, sf.Name)
				want, ok := globalSlot[gID]
				if !ok {
					t.Fatalf("missing global %s for static field %s.%s", gID, td.Name, sf.Name)
				}
				if sf.Index != want {
					t.Fatalf("stale StaticField Index for %s.%s: got %d, want global SlotIndex %d", td.Name, sf.Name, sf.Index, want)
				}
				checked++
			}
		}
		if checked < 2 {
			t.Fatalf("expected at least 2 static fields verified, got %d", checked)
		}
	})
}

func TestTsfgReview39AdversarialRegressions(t *testing.T) {
	// 1. Finding 1 (HIGH): Generic class StaticFields[i].Index stays synced after stripping `const Alias = Foo`
	t.Run("generic_static_field_index_synced_after_const_class_alias_strip", func(t *testing.T) {
		src := strings.Join([]string{
			`class Foo { static c: i32 = 1; }`,
			`const Alias = Foo;`,
			`class GenBar<T> { static val: i32 = 9; x: T; constructor(x: T) { this.x = x; } }`,
			`export function f(): i32 { const b = new GenBar<i8>(1 as i8); return Alias.c + GenBar.val + toI32(b.x); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected clean compile, got %+v", resp.Diagnostics)
		}
		if len(resp.Program.Globals) != 2 {
			t.Fatalf("expected 2 globals after stripping const Alias, got %+v", resp.Program.Globals)
		}
		foundGen := false
		for _, td := range resp.Program.Types {
			if strings.HasPrefix(td.Name, "GenBar__") {
				foundGen = true
				if len(td.StaticFields) != 1 || td.StaticFields[0].Index != 1 {
					t.Fatalf("expected GenBar specialization staticFields[0].Index == 1, got %+v", td.StaticFields)
				}
			}
		}
		if !foundGen {
			t.Fatalf("expected GenBar specialization in HIR types")
		}
	})

	// 2. Finding 2 (HIGH): Mutable tuple fields (`[i8]`, `[Readonly<Inner>]`) cannot escape through shallow `ro:` views
	t.Run("readonly_mutable_tuple_escapes_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "pass_this_with_mutable_scalar_tuple",
				src: strings.Join([]string{
					`function sneakTup(r: Readonly<Outer>): void { r.tup[0] = 99 as i8; }`,
					`class Outer { readonly tup: [i8] = [1 as i8]; m(): void { sneakTup(this); } }`,
					`export function g(r: Readonly<Outer>): void { r.m(); }`,
				}, "\n"),
			},
			{
				name: "return_this_as_ro_with_mutable_scalar_tuple",
				src: strings.Join([]string{
					`class Outer { readonly tup: [i8] = [1 as i8]; roView(): Readonly<Outer> { return this; } }`,
					`export function g(r: Readonly<Outer>): void { r.roView().tup[0] = 99 as i8; }`,
				}, "\n"),
			},
			{
				name: "return_this_as_ro_with_mutable_tuple_of_readonly_inner",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; inc(): void { this.x = 1 as i8; } }`,
					`class Outer { readonly tup: [Readonly<Inner>] = [new Inner()]; roView(): Readonly<Outer> { return this; } }`,
					`export function g(r: Readonly<Outer>): void { r.roView().tup[0] = new Inner(); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected mutable tuple Readonly<> escape rejection, got status=ok", tc.name)
			}
		}
	})

	// 3. Finding 3 (HIGH): Mutating getters & polymorphic subclass/implementor overrides cannot escape via Base/I or strip Readonly<>
	t.Run("readonly_getter_and_polymorphic_override_escapes_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "escape_this_as_base_with_mutating_subclass_getter",
				src: strings.Join([]string{
					`class Base { readonly x: i8 = 0 as i8; get val(): i8 { return this.x; } }`,
					`class Sub extends Base { y: i8 = 0 as i8; get val(): i8 { this.y = 1 as i8; return this.y; } trigger(): i8 { return sneak(this); } }`,
					`function sneak(b: Base): i8 { return b.val; }`,
					`export function g(r: Readonly<Sub>): i8 { return r.trigger(); }`,
				}, "\n"),
			},
			{
				name: "strip_readonly_base_to_base_via_assign",
				src: strings.Join([]string{
					`class Base { readonly x: i8 = 0 as i8; get val(): i8 { return this.x; } }`,
					`class Sub extends Base { y: i8 = 0 as i8; get val(): i8 { this.y = 1 as i8; return this.y; } trigger(): i8 { return sneak(this); } }`,
					`function sneak(b: Readonly<Base>): i8 { const m: Base = b; return m.val; }`,
					`export function g(r: Readonly<Sub>): i8 { return r.trigger(); }`,
				}, "\n"),
			},
			{
				name: "strip_readonly_base_to_base_via_as_cast",
				src: strings.Join([]string{
					`class Base { readonly x: i8 = 0 as i8; get val(): i8 { return this.x; } }`,
					`class Sub extends Base { y: i8 = 0 as i8; get val(): i8 { this.y = 1 as i8; return this.y; } }`,
					`export function g(r: Readonly<Sub>): i8 { const b = r as Base; return b.val; }`,
				}, "\n"),
			},
			{
				name: "escape_this_as_interface_with_mutating_getter_impl",
				src: strings.Join([]string{
					`interface I { readonly x: i8; }`,
					`class Sub implements I { y: i8 = 0 as i8; get x(): i8 { this.y = 1 as i8; return this.y; } trigger(): i8 { return sneak(this); } }`,
					`function sneak(a: I): i8 { return a.x; }`,
					`export function g(r: Readonly<Sub>): i8 { return r.trigger(); }`,
				}, "\n"),
			},
			{
				name: "readonly_interface_prop_get_invokes_mutating_impl_getter",
				src: strings.Join([]string{
					`interface I { readonly x: i8; }`,
					`class Sub implements I { y: i8 = 0 as i8; get x(): i8 { this.y = 1 as i8; return this.y; } }`,
					`export function g(r: Readonly<I>): i8 { return r.x; }`,
				}, "\n"),
			},
			{
				name: "escape_this_as_readonly_field_base_then_downcast_to_mutable_sub",
				src: strings.Join([]string{
					`class Base { readonly x: i8 = 0 as i8; }`,
					`class Sub extends Base { y: i8 = 0 as i8; mut(): void { this.y = 1 as i8; } trigger(): void { sneak(this); } }`,
					`function sneak(b: Base): void { (b as Sub).mut(); }`,
					`export function g(r: Readonly<Sub>): void { r.trigger(); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected Readonly<> getter/polymorphic escape rejection, got status=ok", tc.name)
			}
		}
	})

	// 4. Finding 4 (MEDIUM): lspSignatureHelp handles trailing block and line comments inside incomplete calls
	t.Run("lsp_signature_help_trailing_comments_in_incomplete_calls", func(t *testing.T) {
		prelude := `function pair<A, B>(a: A, b: B): B { return b; }`
		cases := []struct {
			name string
			src  string
			line int
			char int
		}{
			{"block_comment_trailing_space", prelude + "\nexport function t3a(): void { pair<i8, f32>(1 as i8, /*c*/ ", 1, 59},
			{"block_comment_before_rbrace", prelude + "\nexport function t3b(): void { pair<i8, f32>(1 as i8, /*c*/  }", 1, 59},
			{"line_comment_newline_space", prelude + "\nexport function t3c(): void { pair<i8, f32>(1 as i8, // c\n ", 2, 1},
			{"immediately_after_block_comment", prelude + "\nexport function t3d(): void { pair<i8, f32>(1 as i8, /*c*/", 1, 58},
		}
		for _, tc := range cases {
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "signatureHelp", File: "/src/main.ts", Line: tc.line, Character: tc.char,
				Files: map[string]string{"/src/main.ts": tc.src},
			})
			if resp.SignatureHelp == nil || len(resp.SignatureHelp.Signatures) == 0 ||
				resp.SignatureHelp.Signatures[0].Label != "pair(a: i8, b: f32): f32" ||
				resp.SignatureHelp.ActiveParameter != 1 {
				t.Fatalf("%s: expected `pair(a: i8, b: f32): f32` (activeParam=1), got %+v", tc.name, resp.SignatureHelp)
			}
		}
		// Unclosed call in an earlier function MUST NOT leak past `}` into a subsequent function!
		leakSrc := prelude + "\nexport function broken(): void { pair<i8, f32>(1 as i8, }\nexport function other(): void {  }"
		leakResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: 32,
			Files: map[string]string{"/src/main.ts": leakSrc},
		})
		if leakResp.SignatureHelp != nil {
			t.Fatalf("expected nil signatureHelp inside separate function after `}`, got %+v", leakResp.SignatureHelp)
		}
	})

	// 5. LOW bonus: Readonly<typeof o> completion filters helper-mutating and arrow-closure-mutating object-literal members
	t.Run("lsp_completion_filters_helper_and_arrow_mutators_on_readonly_typeof_obj", func(t *testing.T) {
		src := strings.Join([]string{
			`function mutHelper(x: { v: i8 }): void { x.v = 2 as i8; }`,
			`const o = {`,
			`  v: 0 as i8,`,
			`  mutViaHelper(): void { mutHelper(this); },`,
			`  mutArrow: (): void => { o.v = 3 as i8; },`,
			`  pure(): i8 { return this.v; },`,
			`};`,
			`export function f(r: Readonly<typeof o>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 8, Character: 4,
			Files: map[string]string{"/src/main.ts": src},
		})
		labels := map[string]bool{}
		for _, it := range resp.Completions {
			labels[it.Label] = true
		}
		if !labels["v"] || !labels["pure"] || labels["mutViaHelper"] || labels["mutArrow"] {
			t.Fatalf("Readonly<typeof o> completions wrong (expected v/pure, excluded mutViaHelper/mutArrow), got %+v", labels)
		}
	})
}

func TestTsfgReview40AdversarialRegressions(t *testing.T) {
	// 1. Finding 1 (HIGH): ReadSpan<Inner> & StorageReadBuffer<Inner> recurse on element immutability in isAllReadonlyOrImmutableType
	t.Run("readonly_readspan_and_storage_read_buffer_mutable_element_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "readspan_mutable_inner_via_ro_this",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; }`,
					`class Outer {`,
					`  readonly sp: ReadSpan<Inner>;`,
					`  constructor(s: ReadSpan<Inner>) { this.sp = s; }`,
					`  sneakMut(target: Readonly<Outer>): i8 { target.sp[0].x = 42 as i8; return target.sp[0].x; }`,
					`  trigger(): i8 { return this.sneakMut(this); }`,
					`}`,
					`export function inspect(ro: Readonly<Outer>): i8 { return ro.trigger(); }`,
				}, "\n"),
			},
			{
				name: "readspan_mutable_inner_returned_directly",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; }`,
					`class Outer {`,
					`  readonly sp: ReadSpan<Inner>;`,
					`  constructor(s: ReadSpan<Inner>) { this.sp = s; }`,
					`  read(): ReadSpan<Inner> { return this.sp; }`,
					`}`,
					`export function inspect(ro: Readonly<Outer>): i8 { ro.read()[0].x = 42 as i8; return ro.read()[0].x; }`,
				}, "\n"),
			},
			{
				name: "storage_read_buffer_mutable_inner_via_ro_this",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; }`,
					`class Outer {`,
					`  readonly buf: StorageReadBuffer<Inner>;`,
					`  constructor(b: StorageReadBuffer<Inner>) { this.buf = b; }`,
					`  roView(): Readonly<Outer> { return this; }`,
					`}`,
					`export function inspect(ro: Readonly<Outer>): i8 { ro.roView().buf[0].x = 42 as i8; return ro.roView().buf[0].x; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected ReadSpan/StorageReadBuffer mutable-element escape rejection, got status=ok", tc.name)
			}
		}
		// Positive control: ReadonlyArray<i8>, local ReadSpan<i8>, and StorageReadBuffer<Readonly<Leaf>> remain allowed!
		okSrc := strings.Join([]string{
			`class Leaf { x: i8 = 0 as i8; }`,
			`class SafeOuter {`,
			`  readonly arr: ReadonlyArray<i8>;`,
			`  readonly larr: ReadonlyArray<Readonly<Leaf>>;`,
			`  readonly buf: StorageReadBuffer<Readonly<Leaf>>;`,
			`  constructor(a: ReadonlyArray<i8>, l: ReadonlyArray<Readonly<Leaf>>, b: StorageReadBuffer<Readonly<Leaf>>) { this.arr = a; this.larr = l; this.buf = b; }`,
			`  readSp(): i8 { const sp = readSpan(this.arr, 0 as u32, 1 as u32); return sp[0]; }`,
			`  readLsp(): i8 { const lsp = readSpan(this.larr, 0 as u32, 1 as u32); return lsp[0].x; }`,
			`  readBuf(): StorageReadBuffer<Readonly<Leaf>> { return this.buf; }`,
			`}`,
			`export function ok(ro: Readonly<SafeOuter>): i8 { return ro.readSp() + ro.readLsp() + ro.readBuf()[0].x; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected ReadSpan<i8> & ReadSpan<Readonly<Leaf>> to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. Finding 2 (HIGH): Readonly<{...}> / Readonly<View> preserves ro: identity and enforces checkReadonlyMethodMutations
	t.Run("readonly_struct_lit_enforces_mutating_getter_method_and_arrow", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_struct_lit_alias_mutating_getter",
				src: strings.Join([]string{
					`type View = { readonly x: i8 };`,
					`class Sub {`,
					`  private mut: i8 = 0 as i8;`,
					`  get x(): i8 { this.mut = (this.mut + (1 as i8)) as i8; return this.mut; }`,
					`}`,
					`export function read(v: Readonly<View>): i8 { return v.x; }`,
					`export function main(): i8 { return read(new Sub()); }`,
				}, "\n"),
			},
			{
				name: "readonly_inline_struct_lit_mutating_method",
				src: strings.Join([]string{
					`class Sub {`,
					`  x: i8 = 0 as i8;`,
					`  bump(): void { this.x = (this.x + (1 as i8)) as i8; }`,
					`}`,
					`export function useRO(r: Readonly<{ readonly x: i8; bump(): void }>): i8 {`,
					`  r.bump();`,
					`  return r.x;`,
					`}`,
					`export function main(): i8 { return useRO(new Sub()); }`,
				}, "\n"),
			},
			{
				name: "readonly_inline_struct_lit_mutating_arrow",
				src: strings.Join([]string{
					`class Sub {`,
					`  x: i8 = 0 as i8;`,
					`  bump = (): void => { this.x = (this.x + (1 as i8)) as i8; };`,
					`}`,
					`export function useRO(r: Readonly<{ readonly x: i8; bump: () => void }>): i8 {`,
					`  r.bump();`,
					`  return r.x;`,
					`}`,
					`export function main(): i8 { return useRO(new Sub()); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected Readonly<struct_lit> mutation rejection, got status=ok", tc.name)
			}
		}
		// Positive control: pure getter/method on Readonly<{...}> passes cleanly!
		okSrc := strings.Join([]string{
			`class PureSub {`,
			`  x: i8 = 7 as i8;`,
			`  get val(): i8 { return this.x; }`,
			`  peek(): i8 { return this.x; }`,
			`}`,
			`export function usePure(r: Readonly<{ readonly val: i8; peek(): i8 }>): i8 { return r.val + r.peek(); }`,
			`export function main(): i8 { return usePure(new PureSub()); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected pure Readonly<struct_lit> to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 3. Finding 3 (MEDIUM): Nominal generic subclass downcast with unfixed type params (`Sneak<T> extends Box<T | i8>`) rejected even with no extra members
	t.Run("unsafe_generic_subclass_downcast_without_extra_members_rejected", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> { readonly x: T; constructor(x: T) { this.x = x; } }`,
			`class Sneak<T> extends Box<T | i8> {}`,
			`export function f(b: Box<f32 | i8>): f32 | i8 {`,
			`  const s = b as Sneak<f32>;`,
			`  return s.x;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status == "ok" {
			t.Fatalf("expected unsafe generic subclass downcast `Box<f32 | i8> as Sneak<f32>` to be rejected")
		}
	})

	// 4. Finding 4 (MEDIUM): lspSignatureHelp skips inner callee before `(` and resolves enclosing call (or nil at top-level callee)
	t.Run("lsp_signature_help_requires_open_paren_before_cursor", func(t *testing.T) {
		src := strings.Join([]string{
			`function outer(a: i32, b: i32): i32 { return a + b; }`,
			`function inner(x: i32): i32 { return x; }`,
			`export function test(): i32 { return outer(inner(1), 2); }`,
			`export function top(): i32 { return inner(1); }`,
		}, "\n")
		// Cursor inside `in|ner` (col 45) inside `outer(...)` -> MUST resolve to `outer`, NOT `inner`!
		rInner := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 2, Character: 45,
			Files: map[string]string{"/src/main.ts": src},
		})
		if rInner.SignatureHelp == nil || len(rInner.SignatureHelp.Signatures) == 0 ||
			rInner.SignatureHelp.Signatures[0].Label != "outer(a: i32, b: i32): i32" ||
			rInner.SignatureHelp.ActiveParameter != 0 {
			t.Fatalf("expected enclosing `outer(a: i32, b: i32): i32` at `in|ner`, got %+v", rInner.SignatureHelp)
		}
		// Cursor inside top-level `in|ner(1)` before `(` -> MUST return nil!
		rTop := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/main.ts", Line: 3, Character: 38,
			Files: map[string]string{"/src/main.ts": src},
		})
		if rTop.SignatureHelp != nil {
			t.Fatalf("expected nil signatureHelp on callee before `(`, got %+v", rTop.SignatureHelp)
		}
	})

	// 5. Finding 5 (MEDIUM): lspObjLitMemberMutatesThis tracks object/array destructuring and for..of `this` aliases on Readonly<typeof o>
	t.Run("lsp_completion_filters_destructured_this_mutators_on_readonly_typeof_obj", func(t *testing.T) {
		src := strings.Join([]string{
			`const o = {`,
			`  v: 1 as i8,`,
			`  xs: [1 as i8],`,
			`  mutObjDestruct(): void { const { xs } = this; xs.push(2 as i8); },`,
			`  mutArrDestruct(): void { const [a] = [this]; a.v = 2 as i8; },`,
			`  mutForOf(): void { for (const a of [this]) { a.v = 3 as i8; } },`,
			`  pure(): i8 { return this.v; },`,
			`};`,
			`export function f(r: Readonly<typeof o>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 9, Character: 4,
			Files: map[string]string{"/src/main.ts": src},
		})
		labels := map[string]bool{}
		for _, it := range resp.Completions {
			labels[it.Label] = true
		}
		if !labels["v"] || !labels["xs"] || !labels["pure"] || labels["mutObjDestruct"] || labels["mutArrDestruct"] || labels["mutForOf"] {
			t.Fatalf("Readonly<typeof o> completions wrong (expected v/xs/pure, excluded destructured mutators), got %+v", labels)
		}
	})
}
