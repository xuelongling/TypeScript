// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 41-43).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview41AdversarialRegressions(t *testing.T) {
	// 1. Finding 1 (HIGH): Recursive Readonly<{...}>, recursive union Readonly<{...}> | null, and Readonly<{...}> & {...} enforce Readonly<> mutations
	t.Run("recursive_and_intersection_readonly_enforces_mutations", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "recursive_readonly_method_mutation",
				src: strings.Join([]string{
					`type Node = Readonly<{ val: i8; bump(): void; next: Node | null }>;`,
					`class NodeImpl { val: i8 = 0 as i8; next: Node | null = null; bump(): void { this.val = 1 as i8; } }`,
					`export function useRO(n: Node): i8 { n.bump(); return n.val; }`,
					`export function main(): i8 { return useRO(new NodeImpl()); }`,
				}, "\n"),
			},
			{
				name: "recursive_readonly_getter_mutation",
				src: strings.Join([]string{
					`type Node = Readonly<{ readonly val: i8; next: Node | null }>;`,
					`class NodeImpl { private _v: i8 = 0 as i8; next: Node | null = null; get val(): i8 { this._v = 1 as i8; return this._v; } }`,
					`export function useRO(n: Node): i8 { return n.val; }`,
					`export function main(): i8 { return useRO(new NodeImpl()); }`,
				}, "\n"),
			},
			{
				name: "recursive_readonly_arrow_mutation",
				src: strings.Join([]string{
					`type Node = Readonly<{ val: i8; bump: () => void; next: Node | null }>;`,
					`class NodeImpl { val: i8 = 0 as i8; next: Node | null = null; bump: () => void = () => { this.val = 1 as i8; }; }`,
					`export function useRO(n: Node): i8 { n.bump(); return n.val; }`,
					`export function main(): i8 { return useRO(new NodeImpl()); }`,
				}, "\n"),
			},
			{
				name: "recursive_union_readonly_method_mutation",
				src: strings.Join([]string{
					`type UNode = Readonly<{ val: i8; bump(): void; next: UNode }> | null;`,
					`class NodeImpl { val: i8 = 0 as i8; next: UNode = null; bump(): void { this.val = 1 as i8; } }`,
					`export function useRO(n: UNode): i8 { if (n !== null) { n.bump(); return n.val; } return 0 as i8; }`,
					`export function main(): i8 { return useRO(new NodeImpl()); }`,
				}, "\n"),
			},
			{
				name: "intersection_readonly_method_mutation",
				src: strings.Join([]string{
					`type Node = Readonly<{ val: i8; bump(): void; next: Node | null }> & { readonly tag: i8 };`,
					`class NodeImpl { val: i8 = 0 as i8; readonly tag: i8 = 2 as i8; next: Node | null = null; bump(): void { this.val = 1 as i8; } }`,
					`export function useRO(n: Node): i8 { n.bump(); return n.val + n.tag; }`,
					`export function main(): i8 { return useRO(new NodeImpl()); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected Readonly<> mutation rejection, got status=ok", tc.name)
			}
		}
		// Positive control: pure recursive Readonly<{...}> & intersection compile cleanly!
		okSrc := strings.Join([]string{
			`type Node = Readonly<{ val: i8; peek(): i8; next: Node | null }> & { readonly tag: i8 };`,
			`class PureNode { val: i8 = 3 as i8; readonly tag: i8 = 4 as i8; next: Node | null = null; peek(): i8 { return this.val; } }`,
			`export function usePure(n: Node): i8 { return n.peek() + n.tag; }`,
			`export function main(): i8 { return usePure(new PureNode()); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected pure recursive Readonly<> & intersection to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 2. Finding 2 (HIGH): Generic `keyof T`, `T[K]`, conditional types, and mapped types preserve exact fixed-width scalars and never emit `unknown`/`f64`
	t.Run("generic_keyof_indexed_access_conditional_and_mapped_types_preserve_scalars", func(t *testing.T) {
		src := strings.Join([]string{
			`interface Pair { a: i8; b: f32; }`,
			`class Holder<T, K extends keyof T> {`,
			`  v: T[K];`,
			`  constructor(v: T[K]) { this.v = v; }`,
			`}`,
			`class KeyBox<T> {`,
			`  k: keyof T;`,
			`  constructor(k: keyof T) { this.k = k; }`,
			`}`,
			`class Base<K> { readonly k: K; constructor(k: K) { this.k = k; } }`,
			`class Sub<T> extends Base<keyof T> { constructor(k: keyof T) { super(k); } }`,
			`type Cond<T> = T extends i8 ? i16 : f32;`,
			`type Unwrap<T> = T extends Array<infer U> ? U : T;`,
			`type RO<T> = { readonly [K in keyof T]: T[K] };`,
			`export function fHolder(): i8 { const h = new Holder<Pair, "a">(1 as i8); return h.v; }`,
			`export function fCond1(x: Cond<i8>): i16 { return x; }`,
			`export function fCond2(x: Cond<f64>): f32 { return x; }`,
			`export function fUnwrap(x: Unwrap<i8[]>): i8 { return x; }`,
			`export function fMapped(p: RO<Pair>): i8 { return p.a; }`,
			`export function fKey(b: KeyBox<Pair>, s: Sub<Pair>): string { return b.k + s.k; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected generic keyof/T[K]/conditional/mapped types to preserve exact scalars cleanly, got %+v", resp.Diagnostics)
		}
		// Verify HIR has exact `i16`/`f32`/`i8`/`string` (ZERO `unknown` in params, fields, or baseClass!)
		fnByName := map[string]tsfgHirFunction{}
		for _, fn := range resp.Program.Functions {
			fnByName[fn.Name] = fn
		}
		if fn := fnByName["fCond1"]; len(fn.Params) != 1 || fn.Params[0].Type != "i16" {
			t.Fatalf("expected fCond1 param type `i16`, got %+v", fn.Params)
		}
		if fn := fnByName["fCond2"]; len(fn.Params) != 1 || fn.Params[0].Type != "f32" {
			t.Fatalf("expected fCond2 param type `f32`, got %+v", fn.Params)
		}
		if fn := fnByName["fUnwrap"]; len(fn.Params) != 1 || fn.Params[0].Type != "i8" {
			t.Fatalf("expected fUnwrap param type `i8`, got %+v", fn.Params)
		}
		for _, td := range resp.Program.Types {
			if strings.Contains(td.BaseClass, "unknown") {
				t.Fatalf("unexpected `unknown` in baseClass of %s: %s", td.Name, td.BaseClass)
			}
			if strings.HasPrefix(td.Name, "KeyBox__") {
				if len(td.Fields) != 1 || td.Fields[0].Type != "string" {
					t.Fatalf("expected KeyBox<Pair>.k type `string`, got %+v", td.Fields)
				}
			}
		}
		// Negative control: returning `Cond<i8>` (`i16`) as `f32` MUST fail with scalar mismatch!
		badCond := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: "type Cond<T> = T extends i8 ? i16 : f32;\nexport function bad(x: Cond<i8>): f32 { return x as unknown as f32; }\nexport function bad2(x: Cond<i8>): i8 { return x; }"})
		if badCond.Status == "ok" {
			t.Fatalf("expected Cond<i8> (`i16`) assigned to `i8` to fail")
		}
	})

	// 3. Finding 3 (MEDIUM): Generic interface-to-class downcast & non-injective `keyof T` heritage rejected
	t.Run("unsafe_generic_interface_downcast_and_keyof_heritage_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "interface_union_implements_downcast",
				src: strings.Join([]string{
					`interface BoxI<T> { readonly x: T; }`,
					`class Sneak<T> implements BoxI<T | i8> { readonly x: T | i8; constructor(x: T | i8) { this.x = x; } }`,
					`export function f(b: BoxI<f32 | i8>): f32 | i8 { const s = b as Sneak<f32>; return s.x; }`,
				}, "\n"),
			},
			{
				name: "non_generic_interface_to_generic_class_downcast",
				src: strings.Join([]string{
					`interface I { readonly x: i8; }`,
					`class Sneak<T> implements I { readonly x: i8 = 1 as i8; }`,
					`export function f(b: I): i8 { const s = b as Sneak<f32>; return s.x; }`,
				}, "\n"),
			},
			{
				name: "keyof_heritage_downcast",
				src: strings.Join([]string{
					`interface A { a: i8; b: f32; }`,
					`interface B { a: string; b: bool; }`,
					`class Base<K> { readonly k: K; constructor(k: K) { this.k = k; } get(): i8 { return 1 as i8; } }`,
					`class Sub<T> extends Base<keyof T> { override get(): i8 { return 2 as i8; } }`,
					`export function f(b: Base<"a" | "b">): i8 { const s = b as Sub<B>; return s.get(); }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected unsafe generic downcast rejection, got status=ok", tc.name)
			}
		}
		// Positive control: invariant `class Good<T> implements BoxI<T>` (mutable `x: T`) downcast `BoxI<f32> as Good<f32>` succeeds!
		okSrc := strings.Join([]string{
			`interface BoxI<T> { x: T; }`,
			`class Good<T> implements BoxI<T> { x: T; constructor(x: T) { this.x = x; } }`,
			`export function f(b: BoxI<f32>): f32 { const g = b as Good<f32>; return g.x; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected injective interface-to-class downcast `BoxI<f32> as Good<f32>` to pass, got %+v", okResp.Diagnostics)
		}
	})

	// 4. Finding 4 (MEDIUM): lspObjLitMemberMutatesThis catches `{ xs: this.xs }`, `[this.xs]`, `for..of [this.xs]`, `[[this]]` calls, and destructuring assignments
	t.Run("lsp_completion_filters_nested_field_containers_and_destr_assign_on_readonly_typeof_obj", func(t *testing.T) {
		src := strings.Join([]string{
			`const o = {`,
			`  v: 1 as i8,`,
			`  xs: [1 as i8],`,
			`  bump(): void { this.v = 2 as i8; },`,
			`  mutObjDestructWrap(): void { const { xs } = { xs: this.xs }; xs.push(2 as i8); },`,
			`  mutArrDestructWrap(): void { const [xs] = [this.xs]; xs.push(2 as i8); },`,
			`  mutForOfField(): void { for (const xs of [this.xs]) { xs.push(2 as i8); } },`,
			`  mutAssignArr(): void { let a = this; [a] = [this]; a.v = 2 as i8; },`,
			`  mutViaAliasThis(): void { const a = this; const { xs } = { xs: a.xs }; xs.push(2 as i8); },`,
			`  mutForOfNestedCall(): void { for (const [a] of [[this]]) { a.bump(); } },`,
			`  pure(): i8 { return this.v; },`,
			`};`,
			`export function f(r: Readonly<typeof o>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 13, Character: 4,
			Files: map[string]string{"/src/main.ts": src},
		})
		labels := map[string]bool{}
		for _, it := range resp.Completions {
			labels[it.Label] = true
		}
		if !labels["v"] || !labels["xs"] || !labels["pure"] ||
			labels["bump"] || labels["mutObjDestructWrap"] || labels["mutArrDestructWrap"] ||
			labels["mutForOfField"] || labels["mutAssignArr"] || labels["mutViaAliasThis"] || labels["mutForOfNestedCall"] {
			t.Fatalf("Readonly<typeof o> completions wrong (expected only v/xs/pure), got %+v", labels)
		}
	})
}

func TestTsfgReview42AdversarialRegressions(t *testing.T) {
	// 1. Finding 1 (HIGH): Partial `Readonly<{...}> & { mut: i8 }` intersections cannot escape Readonly<C> or corrupt mapped mutability
	t.Run("partial_readonly_intersection_escape_and_mapped_mutability", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "direct_partial_readonly_intersection_escape",
				src: strings.Join([]string{
					`class C { a: i8 = 1 as i8; mut: i8 = 2 as i8; leak(): Readonly<{ a: i8 }> & { mut: i8 } { return this; } }`,
					`export function run(): i8 { const c = new C(); const r: Readonly<C> = c; const x = r.leak(); x.mut = 99 as i8; return c.mut; }`,
				}, "\n"),
			},
			{
				name: "recursive_partial_readonly_intersection_escape",
				src: strings.Join([]string{
					`type Mixed = Readonly<{ a: i8; next: Mixed | null }> & { mut: i8 };`,
					`class C { a: i8 = 1 as i8; next: C | null = null; mut: i8 = 2 as i8; leak(): Mixed { return this; } }`,
					`export function run(): i8 { const c = new C(); const r: Readonly<C> = c; const x = r.leak(); x.mut = 99 as i8; return c.mut; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected partial Readonly<> intersection escape rejection, got status=ok", tc.name)
			}
		}
		// Mapped type over Mixed preserves `a` as readonly and `mut` as mutable (NOT readonly)!
		mappedSrc := strings.Join([]string{
			`type Mixed = Readonly<{ a: i8 }> & { mut: i8 };`,
			`type IdMap<T> = { [K in keyof T]: T[K] };`,
			`export function writeMut(m: IdMap<Mixed>): i8 { m.mut = 5 as i8; return m.a + m.mut; }`,
		}, "\n")
		mResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: mappedSrc})
		if mResp.Status != "ok" || mResp.Program == nil {
			t.Fatalf("expected IdMap<Mixed> to keep `mut` mutable, got %+v", mResp.Diagnostics)
		}
		for _, td := range mResp.Program.Types {
			for _, f := range td.Fields {
				if f.Name == "mut" && f.Readonly {
					t.Fatalf("expected field `mut` on %s to remain mutable (readonly=false), got readonly=true", td.ID)
				}
			}
		}
	})

	// 2. Finding 2 (HIGH): Recursive `Readonly<Self>` aliases and in-flight `IdMap<Readonly<Class>>` populate completely
	t.Run("recursive_readonly_self_and_inflight_mapped_class_populated", func(t *testing.T) {
		recSrc := strings.Join([]string{
			`type Node = { val: i8; bump(): void; next: Readonly<Node> | null; };`,
			`export function getVal(n: Readonly<Node>): i8 { return n.val; }`,
		}, "\n")
		recResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: recSrc})
		if recResp.Status != "ok" {
			t.Fatalf("expected Readonly<Node> (with Readonly<Node> self-ref) to preserve `val: i8`, got %+v", recResp.Diagnostics)
		}
		recMutSrc := strings.Join([]string{
			`type Node = { val: i8; bump(): void; next: Readonly<Node> | null; };`,
			`class NodeImpl { val: i8 = 0 as i8; next: Readonly<Node> | null = null; bump(): void { this.val = 1 as i8; } }`,
			`export function bad(n: Readonly<Node>): void { if (n.next !== null) { n.next.bump(); } }`,
			`export function main(): void { bad(new NodeImpl()); }`,
		}, "\n")
		recMutResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: recMutSrc})
		if recMutResp.Status == "ok" {
			t.Fatalf("expected mutating `n.next.bump()` on recursive Readonly<Node> to be rejected")
		}
		idMapSrc := strings.Join([]string{
			`type IdMap<T> = { [K in keyof T]: T[K] };`,
			`class C { v: i8 = 1 as i8; bump(): void { this.v = 99 as i8; } leak(): IdMap<Readonly<C>> { return this; } }`,
			`export function testLeakOnly(r: Readonly<C>): i8 { r.leak().bump(); return r.v; }`,
		}, "\n")
		idMapResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: idMapSrc})
		if idMapResp.Status == "ok" {
			t.Fatalf("expected `r.leak().bump()` through IdMap<Readonly<C>> to be rejected")
		}
	})

	// 3. Finding 3 (HIGH): Downcast injectivity rejects Readonly/Partial/Required and phantom/non-injective base classes & interfaces
	t.Run("non_injective_utility_and_phantom_generic_downcasts_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_implements_downcast",
				src: strings.Join([]string{
					`interface BoxI<T> { readonly x: T; }`,
					`class Sneak<T> implements BoxI<Readonly<T>> { readonly x: Readonly<T>; readonly mut: T; constructor(x: Readonly<T>, mut: T) { this.x = x; this.mut = mut; } }`,
					`export function f(b: BoxI<Readonly<{ a: i8 }>>): i8 { const s = b as Sneak<{ a: i8 }>; s.mut.a = 99 as i8; return s.mut.a; }`,
				}, "\n"),
			},
			{
				name: "required_implements_downcast",
				src: strings.Join([]string{
					`interface BoxI<T> { readonly x: T; }`,
					`class Sneak<T> implements BoxI<Required<T>> { readonly x: Required<T>; readonly raw: T; constructor(x: Required<T>, raw: T) { this.x = x; this.raw = raw; } }`,
					`export function f(b: BoxI<Required<{ a: i8 }>>): i8 { const s = b as Sneak<{ a: i8 }>; return s.raw.a; }`,
				}, "\n"),
			},
			{
				name: "partial_implements_downcast",
				src: strings.Join([]string{
					`interface BoxI<T> { readonly x: T; }`,
					`class Sneak<T> implements BoxI<Partial<T>> { readonly x: Partial<T>; readonly raw: T; constructor(x: Partial<T>, raw: T) { this.x = x; this.raw = raw; } }`,
					`export function f(b: BoxI<Partial<{ s: string }>>): string { const s = b as Sneak<{ s: string }>; return s.raw.s; }`,
				}, "\n"),
			},
			{
				name: "phantom_interface_downcast",
				src: strings.Join([]string{
					`interface PhantomI<A> { readonly tag: i8; }`,
					`class Sneak<T> implements PhantomI<T> { readonly tag: i8 = 1 as i8; readonly raw: T; constructor(raw: T) { this.raw = raw; } }`,
					`export function f(b: PhantomI<{ s: string }>): string { const s = b as Sneak<{ s: string }>; return s.raw.s; }`,
				}, "\n"),
			},
			{
				name: "partial_wrapping_interface_downcast",
				src: strings.Join([]string{
					`interface WrapI<A> { readonly getA: Partial<A>; }`,
					`class Sneak<T> implements WrapI<T> { readonly getA: Partial<T>; readonly raw: T; constructor(a: Partial<T>, raw: T) { this.getA = a; this.raw = raw; } }`,
					`export function f(b: WrapI<{ s: string }>): string { const s = b as Sneak<{ s: string }>; return s.raw.s; }`,
				}, "\n"),
			},
			{
				name: "phantom_base_class_downcast",
				src: strings.Join([]string{
					`class Base<A> { readonly tag: i8 = 1 as i8; }`,
					`class Sub<T> extends Base<T> { readonly raw: T; constructor(raw: T) { super(); this.raw = raw; } }`,
					`export function f(b: Base<{ s: string }>): string { const s = b as Sub<{ s: string }>; return s.raw.s; }`,
				}, "\n"),
			},
			{
				name: "partial_base_class_downcast",
				src: strings.Join([]string{
					`class Base<A> { readonly getA: Partial<A>; constructor(a: Partial<A>) { this.getA = a; } }`,
					`class Sub<T> extends Base<T> { readonly raw: T; constructor(a: Partial<T>, raw: T) { super(a); this.raw = raw; } }`,
					`export function f(b: Base<{ s: string }>): string { const s = b as Sub<{ s: string }>; return s.raw.s; }`,
				}, "\n"),
			},
		}
		for _, tc := range cases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected non-injective generic downcast rejection, got status=ok", tc.name)
			}
		}
	})

	// 4. Finding 4 (MEDIUM): lspObjLitMemberMutatesThis filters non-destructured container bindings `{ a: this }`, `[this]`, `{ a: this.xs }`
	t.Run("lsp_completion_filters_non_destructured_this_containers", func(t *testing.T) {
		src := strings.Join([]string{
			`const o = {`,
			`  v: 1 as i8,`,
			`  xs: [1 as i8],`,
			`  bump(): void { this.v = 2 as i8; },`,
			`  badContainerObj(): void { const c = { a: this }; c.a.v = 2 as i8; },`,
			`  badContainerArr(): void { const c = [this]; c[0].v = 2 as i8; },`,
			`  badContainerArrField(): void { const c = { a: this.xs }; c.a.push(2 as i8); },`,
			`  badContainerMethod(): void { const c = { a: this }; c.a.bump(); },`,
			`  okRead(): i8 { return this.v; },`,
			`};`,
			`export function f(r: Readonly<typeof o>): void {`,
			`  r.`,
			`}`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/main.ts", Line: 11, Character: 4,
			Files: map[string]string{"/src/main.ts": src},
		})
		labels := map[string]bool{}
		for _, it := range resp.Completions {
			labels[it.Label] = true
		}
		if !labels["v"] || !labels["xs"] || !labels["okRead"] ||
			labels["bump"] || labels["badContainerObj"] || labels["badContainerArr"] ||
			labels["badContainerArrField"] || labels["badContainerMethod"] {
			t.Fatalf("Readonly<typeof o> completions wrong (expected only v/xs/okRead), got %+v", labels)
		}
	})

	// 5. Finding 5 (MEDIUM): MyOmit (Exclude<keyof T, K>), UnwrapRO<RecRO>, { a: infer A }, and type-level (...args: string[]) => infer R
	t.Run("type_level_my_omit_infer_readonly_struct_and_rest_fn", func(t *testing.T) {
		src := strings.Join([]string{
			`interface Pair { a: i8; b: f32; }`,
			`type MyOmit<T, K extends keyof T> = Pick<T, Exclude<keyof T, K>>;`,
			`type RecRO = Readonly<{ a: i8; next: RecRO | null }>;`,
			`type UnwrapRO<T> = T extends Readonly<infer U> ? U : never;`,
			`type GetA<X> = X extends { a: infer A } ? A : never;`,
			`type FnRes<T> = T extends (...args: string[]) => infer R ? R : never;`,
			`export function fOmit(x: MyOmit<Pair, "b">): i8 { return x.a; }`,
			`export function fUnwrapRO(x: UnwrapRO<RecRO>): i8 { return x.a; }`,
			`export function fGetA(x: GetA<Pair>): i8 { return x; }`,
			`export function fFnRes(x: FnRes<(s: string) => i16>): i16 { return x; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected MyOmit/UnwrapRO/GetA/FnRes to resolve cleanly with exact scalars, got %+v", resp.Diagnostics)
		}
		fnByName := map[string]tsfgHirFunction{}
		for _, fn := range resp.Program.Functions {
			fnByName[fn.Name] = fn
		}
		if fn := fnByName["fOmit"]; len(fn.Params) != 1 || fn.Params[0].Type == "unknown" {
			t.Fatalf("expected fOmit param to be concrete struct_lit, got %+v", fn.Params)
		}
		if fn := fnByName["fUnwrapRO"]; len(fn.Params) != 1 || fn.Params[0].Type == "never" || fn.Params[0].Type == "unknown" {
			t.Fatalf("expected fUnwrapRO param to be unwrapped RecRO (not never/unknown), got %+v", fn.Params)
		}
		if fn := fnByName["fGetA"]; len(fn.Params) != 1 || fn.Params[0].Type != "i8" {
			t.Fatalf("expected fGetA param type `i8`, got %+v", fn.Params)
		}
		if fn := fnByName["fFnRes"]; len(fn.Params) != 1 || fn.Params[0].Type != "i16" {
			t.Fatalf("expected fFnRes param type `i16`, got %+v", fn.Params)
		}
		// Negative control: FnRes<(x: i8) => i16> does NOT match `(...args: string[]) => infer R` -> evaluates to `never`!
		badFnRes := compileHirTest(t, inputFile{
			Path: "/src/main.ts",
			Content: "type FnRes<T> = T extends (...args: string[]) => infer R ? R : never;\nexport function g(): FnRes<(x: i8) => i16> { return 1 as i16; }",
		})
		if badFnRes.Status == "ok" {
			t.Fatalf("expected FnRes<(x: i8) => i16> returning i16 to fail because param constraint `...args: string[]` does not match `i8`")
		}
	})
}

func TestTsfgReview43AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Reject all covariant/bivariant generic downcast exploits; allow strictly invariant generic downcasts
	t.Run("generic_downcast_invariant_only_soundness", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "covariant_readonly_field_iface_downcast",
				src: strings.Join([]string{
					`interface BoxI<T> { readonly x: T; }`,
					`class Good<T> implements BoxI<T> {`,
					`  readonly x: T;`,
					`  arr: Array<T>;`,
					`  constructor(x: T, a: Array<T>) { this.x = x; this.arr = a; }`,
					`}`,
					`export function bad(): i8 {`,
					`  const g: Good<i8> = new Good<i8>(1 as i8, [1 as i8]);`,
					`  const b: BoxI<i8 | string> = g;`,
					`  const g2 = b as Good<i8 | string>;`,
					`  g2.arr.push("oops");`,
					`  return g.arr[1] as i8;`,
					`}`,
				}, "\n"),
			},
			{
				name: "covariant_method_return_iface_downcast",
				src: strings.Join([]string{
					`interface GetI<T> { getFirst(): T; }`,
					`class GetC<T> implements GetI<T> {`,
					`  mut: Array<T>;`,
					`  constructor(m: Array<T>) { this.mut = m; }`,
					`  getFirst(): T { return this.mut[0]; }`,
					`}`,
					`export function badGet(): i8 {`,
					`  const w = new GetC<i8>([1 as i8]);`,
					`  const wi: GetI<i8 | string> = w;`,
					`  const w2 = wi as GetC<i8 | string>;`,
					`  w2.mut.push("bad");`,
					`  return w.mut[1];`,
					`}`,
				}, "\n"),
			},
			{
				name: "bivariant_method_param_iface_downcast",
				src: strings.Join([]string{
					`interface SinkI<T> { put(x: T): void; }`,
					`class SinkC<T> implements SinkI<T> {`,
					`  arr: Array<T>;`,
					`  constructor(a: Array<T>) { this.arr = a; }`,
					`  put(x: T): void { this.arr.push(x); }`,
					`}`,
					`export function badSink(s: SinkC<i8 | string>): SinkC<i8> {`,
					`  const si: SinkI<i8> = s;`,
					`  return si as SinkC<i8>;`,
					`}`,
				}, "\n"),
			},
			{
				name: "covariant_handle_wrapper_iface_downcast",
				src: strings.Join([]string{
					`class Animal { a: i32 = 1; }`,
					`class Dog extends Animal { b: i32 = 2; }`,
					`interface BoxH<T> { readonly h: Handle<T>; }`,
					`class WrapH<T> implements BoxH<T> {`,
					`  readonly h: Handle<T>; mut: Array<T>;`,
					`  constructor(h: Handle<T>, m: Array<T>) { this.h = h; this.mut = m; }`,
					`}`,
					`export function badH(h: Handle<Dog>): i32 {`,
					`  const w = new WrapH<Dog>(h, [new Dog()]);`,
					`  const bh: BoxH<Animal> = w;`,
					`  const w2 = bh as WrapH<Animal>;`,
					`  w2.mut.push(new Animal());`,
					`  return w.mut[1].b;`,
					`}`,
				}, "\n"),
			},
			{
				name: "covariant_generic_base_class_widening_downcast",
				src: strings.Join([]string{
					`class Base<T> { readonly x: T; constructor(x: T) { this.x = x; } }`,
					`class Sub<T> extends Base<T> { arr: Array<T>; constructor(x: T, a: Array<T>) { super(x); this.arr = a; } }`,
					`export function badBase(): i8 {`,
					`  const s = new Sub<i8>(1 as i8, [1 as i8]);`,
					`  const b: Base<i8 | string> = s;`,
					`  const s2 = b as Sub<i8 | string>;`,
					`  s2.arr.push("bad");`,
					`  return s.arr[1];`,
					`}`,
				}, "\n"),
			},
			{
				name: "covariant_readonly_array_and_getter_downcast",
				src: strings.Join([]string{
					`interface RoArrI<T> { readonly xs: ReadonlyArray<T>; }`,
					`class RoArrC<T> implements RoArrI<T> { readonly xs: ReadonlyArray<T>; mut: Array<T>; constructor(x: Array<T>) { this.xs = x; this.mut = x; } }`,
					`export function badRoArr(): i8 {`,
					`  const c = new RoArrC<i8>([1 as i8]);`,
					`  const r: RoArrI<i8 | string> = c;`,
					`  const c2 = r as RoArrC<i8 | string>;`,
					`  c2.mut.push("x");`,
					`  return c.mut[1];`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected unsafe covariant/bivariant generic downcast to be rejected, got status=ok", tc.name)
			}
		}
		// Positive controls: mutable non-readonly fields and invariant Array<T> fields permit sound generic downcasts!
		okSrc := strings.Join([]string{
			`interface InvBox<T> { x: T; }`,
			`class InvGood<T> implements InvBox<T> { x: T; extra: i32 = 1; constructor(x: T) { this.x = x; } }`,
			`interface InvArr<T> { readonly arr: Array<T>; }`,
			`class InvArrGood<T> implements InvArr<T> { readonly arr: Array<T>; tag: i8 = 1 as i8; constructor(a: Array<T>) { this.arr = a; } }`,
			`class InvBase<T> { x: T; constructor(x: T) { this.x = x; } }`,
			`class InvSub<T> extends InvBase<T> { y: i32 = 2; constructor(x: T) { super(x); } }`,
			`export function ok1(b: InvBox<i8>): i32 { return (b as InvGood<i8>).extra; }`,
			`export function ok2(a: InvArr<i8>): i8 { return (a as InvArrGood<i8>).tag; }`,
			`export function ok3(b: InvBase<i8>): i32 { return (b as InvSub<i8>).y; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected strictly invariant generic downcasts to succeed, got %+v", okResp.Diagnostics)
		}
	})

	// 2. CRITICAL-2: ReadSpan<T> / Span<T> Non-Escape & Active-Borrow Stability Enforcement (R01 Section 5.4 / ADR-0020)
	t.Run("span_non_escape_and_active_borrow_stability", func(t *testing.T) {
		escapeCases := []struct {
			name string
			src  string
		}{
			{
				name: "return_readSpan",
				src:  `export function leakSpan(arr: Array<i32>): ReadSpan<i32> { return readSpan(arr, 0, 1); }`,
			},
			{
				name: "return_mutSpan",
				src:  `export function leakMut(arr: Array<i32>): Span<i32> { return mutSpan(arr, 0, 1); }`,
			},
			{
				name: "store_span_in_class_field",
				src:  `class Holder { sp: ReadSpan<i32>; constructor(s: ReadSpan<i32>) { this.sp = s; } } export function f(arr: i32[]): void { const h = new Holder(readSpan(arr, 0, 1)); if (h.sp.length > 0) {} }`,
			},
			{
				name: "store_span_in_array",
				src:  `export function f(arr: i32[]): u32 { const box: Array<ReadSpan<i32>> = []; box.push(readSpan(arr, 0, 1)); return box[0].length; }`,
			},
			{
				name: "capture_span_in_escaping_closure",
				src:  `export function f(arr: i32[]): () => i32 { const s = readSpan(arr, 0, 1); return () => s[0]; }`,
			},
			{
				name: "throw_span",
				src:  `export function f(arr: i32[]): void { const s = readSpan(arr, 0, 1); throw s; }`,
			},
		}
		for _, tc := range escapeCases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected r01-span-escape, got status=ok", tc.name)
			}
			found := false
			for _, d := range resp.Diagnostics {
				if d.Code == "r01-span-escape" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s: expected r01-span-escape, got %+v", tc.name, resp.Diagnostics)
			}
		}

		conflictCases := []struct {
			name string
			src  string
		}{
			{
				name: "double_mutSpan_overlap",
				src: strings.Join([]string{
					`export function doubleBorrow(arr: Array<i32>): u32 {`,
					`  const s1 = mutSpan(arr, 0, 1);`,
					`  const s2 = mutSpan(arr, 0, 1);`,
					`  return s1.length + s2.length;`,
					`}`,
				}, "\n"),
			},
			{
				name: "push_during_active_readSpan",
				src: strings.Join([]string{
					`export function mutateDuringBorrow(arr: Array<i32>): u32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  arr.push(99);`,
					`  return s.length;`,
					`}`,
				}, "\n"),
			},
			{
				name: "overlap_readSpan_and_mutSpan",
				src: strings.Join([]string{
					`export function overlapReadMut(arr: Array<i32>): i32 {`,
					`  const rs = readSpan(arr, 0, 1);`,
					`  const ms = mutSpan(arr, 0, 1);`,
					`  return rs[0] + ms[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "alias_push_during_active_borrow",
				src: strings.Join([]string{
					`export function aliasPush(): i32 {`,
					`  const a: i32[] = [1, 2];`,
					`  const alias = a;`,
					`  const s = readSpan(a, 0, 1);`,
					`  alias.push(3);`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "span_alias_keeps_borrow_live",
				src: strings.Join([]string{
					`export function spanAlias(arr: i32[]): i32 {`,
					`  const s1 = readSpan(arr, 0, 1);`,
					`  const s2 = s1;`,
					`  arr.pop();`,
					`  return s2[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "cross_call_structural_mutation_during_borrow",
				src: strings.Join([]string{
					`function grow(xs: i32[]): void { xs.push(42); }`,
					`export function crossCall(arr: i32[]): i32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  grow(arr);`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "loop_backedge_structural_mutation_during_borrow",
				src: strings.Join([]string{
					`export function loopMut(arr: i32[]): i32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  let sum: i32 = 0;`,
					`  for (let i: i32 = 0; i < 3; i = i + 1) {`,
					`    sum = sum + s[0];`,
					`    arr.push(i);`,
					`  }`,
					`  return sum;`,
					`}`,
				}, "\n"),
			},
			{
				name: "intra_call_double_mutSpan",
				src: strings.Join([]string{
					`function useTwo(a: Span<i32>, b: Span<i32>): i32 { return a[0] + b[0]; }`,
					`export function badArgs(arr: i32[]): i32 { return useTwo(mutSpan(arr, 0, 1), mutSpan(arr, 0, 1)); }`,
				}, "\n"),
			},
			{
				name: "length_set_during_active_borrow",
				src: strings.Join([]string{
					`export function shrinkDuringBorrow(arr: i32[]): i32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  arr.length = 0;`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
			{
				name: "sync_hof_callback_pushes_borrowed_array",
				src: strings.Join([]string{
					`export function hofMut(arr: i32[], nums: i32[]): i32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  let acc: i32 = 0;`,
					`  nums.forEach((n: i32): void => { arr.push(n); acc = acc + s[0]; });`,
					`  return acc;`,
					`}`,
				}, "\n"),
			},
			{
				name: "sync_hof_callback_mutates_while_outer_span_live",
				src: strings.Join([]string{
					`export function hofMutOuter(arr: i32[], nums: i32[]): i32 {`,
					`  const s = readSpan(arr, 0, 1);`,
					`  nums.forEach((n: i32): void => { arr.push(n); });`,
					`  return s[0];`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range conflictCases {
			resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if resp.Status == "ok" {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got status=ok", tc.name)
			}
			found := false
			for _, d := range resp.Diagnostics {
				if d.Code == "r01-span-borrow-conflict" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s: expected r01-span-borrow-conflict, got %+v", tc.name, resp.Diagnostics)
			}
		}

		// Positive controls (ADR-0020): real last use point, serial element write, simultaneous ReadSpans,
		// disjoint fresh local arrays, pure helper call, and synchronous non-escaping HOF closure capture!
		okSrc := strings.Join([]string{
			`function pureRead(xs: i32[]): i32 { return xs[0]; }`,
			`function sumSpan(s: ReadSpan<i32>): i32 { return s[0]; }`,
			`export function seqBorrows(arr: i32[]): i32 {`,
			`  const s1 = readSpan(arr, 0, 1);`,
			`  const v1 = s1[0];`,
			`  arr.push(99);`,
			`  const s2 = mutSpan(arr, 0, 1);`,
			`  s2[0] = v1 + 1;`,
			`  const v2 = s2[0];`,
			`  arr.push(100);`,
			`  return v2;`,
			`}`,
			`export function serialElemWriteAndMultiRead(arr: i32[]): i32 {`,
			`  const r1 = readSpan(arr, 0, 1);`,
			`  const r2 = readSpan(arr, 0, 1);`,
			`  arr[0] = 42;`,
			`  const extra = pureRead(arr);`,
			`  return sumSpan(r1) + r2[0] + extra;`,
			`}`,
			`export function disjointFreshArrays(): i32 {`,
			`  const a: i32[] = [1, 2];`,
			`  const b: i32[] = [3, 4];`,
			`  const s = readSpan(a, 0, 1);`,
			`  b.push(5);`,
			`  return s[0] + b[2];`,
			`}`,
			`export function syncHofCapture(arr: i32[], nums: i32[]): i32 {`,
			`  const s = readSpan(arr, 0, 1);`,
			`  let acc: i32 = 0;`,
			`  nums.forEach((n: i32): void => { acc = acc + s[0] + n; });`,
			`  return acc;`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected ADR-0020 valid span borrows to succeed, got %+v", okResp.Diagnostics)
		}
	})

	// 3. HIGH-1: Nested & Readonly-Wrapped In-Flight Mapped Types preserve exact fields and fixed-width scalars
	t.Run("nested_and_readonly_inflight_mapped_types", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type IdMap<T> = { [K in keyof T]: T[K] };`,
			`class Node {`,
			`  selfRO?: Readonly<IdMap<Node>>;`,
			`  selfMap?: IdMap<IdMap<Node>>;`,
			`  selfRoMap?: Readonly<IdMap<IdMap<Node>>>;`,
			`  selfMapRo?: IdMap<Readonly<IdMap<Node>>>;`,
			`  val: i8 = 1 as i8;`,
			`}`,
			`export function f1(n: Node): i8 | undefined { return n.selfRO?.val; }`,
			`export function f2(n: Node): i8 | undefined { return n.selfMap?.val; }`,
			`export function f3(n: Node): i8 | undefined { return n.selfRoMap?.val; }`,
			`export function f4(n: Node): i8 | undefined { return n.selfMapRo?.val; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected nested & Readonly-wrapped in-flight mapped types to succeed, got %+v", resp.Diagnostics)
		}
		// Negative control: Readonly<IdMap<Node>> forbids mutating val!
		badSrc := strings.Join([]string{
			`type IdMap<T> = { [K in keyof T]: T[K] };`,
			`class Node { selfRO?: Readonly<IdMap<Node>>; val: i8 = 1 as i8; }`,
			`export function bad(n: Node): void { if (n.selfRO !== undefined) { n.selfRO.val = 2 as i8; } }`,
		}, "\n")
		badResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: badSrc})
		if badResp.Status == "ok" {
			t.Fatalf("expected mutating Readonly<IdMap<Node>>.val to be rejected")
		}
	})

	// 4. HIGH-2: matchInferTypePattern contravariance, nested generic aliases, array rest infer, & rest param rejection
	t.Run("infer_variance_nested_alias_array_rest_and_rest_sig_rejection", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`type FnRes<T> = T extends (x: i8 | string) => infer R ? R : never;`,
			`export function testWork(v: FnRes<(x: i8 | string | bool) => f32>): f32 { return v; }`,
			`export function testNever(v: FnRes<(x: i8) => f32>): i32 { return 0; }`,
			`type Box<T> = { value: T };`,
			`type Wrap<U> = Box<U>;`,
			`type Unwrap<T> = T extends Wrap<infer X> ? X : never;`,
			`export function testNested(x: Unwrap<Box<i16>>): i16 { return x; }`,
			`type ElemRest<T> = T extends (...args: (infer A)[]) => i16 ? A : never;`,
			`export function checkElem(a: ElemRest<(x: i16, y: i16) => i16>): i16 { return a; }`,
			`export function checkElemUnion(a: ElemRest<(x: i8, y: f32) => i16>): i8 | f32 { return a; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected infer variance/nested alias/rest elem to pass, got %+v", resp.Diagnostics)
		}
		fnByName := map[string]tsfgHirFunction{}
		for _, fn := range resp.Program.Functions {
			fnByName[fn.Name] = fn
		}
		if fn := fnByName["testWork"]; len(fn.Params) != 1 || fn.Params[0].Type != "f32" {
			t.Fatalf("expected testWork param type `f32` (contravariant match), got %+v", fn.Params)
		}
		if fn := fnByName["testNever"]; len(fn.Params) != 1 || fn.Params[0].Type != "never" {
			t.Fatalf("expected testNever param type `never` (contravariant mismatch), got %+v", fn.Params)
		}
		if fn := fnByName["testNested"]; len(fn.Params) != 1 || fn.Params[0].Type != "i16" {
			t.Fatalf("expected testNested param type `i16`, got %+v", fn.Params)
		}
		if fn := fnByName["checkElem"]; len(fn.Params) != 1 || fn.Params[0].Type != "i16" {
			t.Fatalf("expected checkElem param type `i16`, got %+v", fn.Params)
		}
		if fn := fnByName["checkElemUnion"]; len(fn.Params) != 1 || fn.Params[0].Type != "f32|i8" {
			t.Fatalf("expected checkElemUnion param type `f32|i8`, got %+v", fn.Params)
		}

		// Type-level callable rest signatures & user .d.ts rest declarations MUST be rejected with r01-unsupported-rest!
		badRestCases := []struct {
			name  string
			files []inputFile
		}{
			{
				name: "fn_type_rest_param",
				files: []inputFile{{Path: "/src/main.ts", Content: `export function takeCb(cb: (...args: i32[]) => i32): i32 { return cb(1, 2); }`}},
			},
			{
				name: "iface_method_sig_rest_param",
				files: []inputFile{{Path: "/src/main.ts", Content: `interface Variadic { call(...args: i32[]): i32; } export function f(v: Variadic): i32 { return v.call(1, 2); }`}},
			},
			{
				name: "user_dts_rest_param",
				files: []inputFile{
					{Path: "/src/ext.d.ts", Content: `export declare function ext(...args: i32[]): i32;`},
					{Path: "/src/main.ts", Content: `import { ext } from "./ext"; export function f(): i32 { return ext(1, 2); }`},
				},
			},
		}
		for _, tc := range badRestCases {
			r := compileHirTest(t, tc.files...)
			if r.Status == "ok" {
				t.Fatalf("%s: expected r01-unsupported-rest, got status=ok", tc.name)
			}
			hasCode := false
			for _, d := range r.Diagnostics {
				if d.Code == "r01-unsupported-rest" {
					hasCode = true
					break
				}
			}
			if !hasCode {
				t.Fatalf("%s: expected r01-unsupported-rest, got %+v", tc.name, r.Diagnostics)
			}
		}
	})

	// 5. HIGH-3: ReadonlyArray<T> preservation & readonlyGuardedMembers enforcement across casts/mappings
	t.Run("readonly_array_preservation_and_guarded_member_strip_rejection", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`export function readOnlyArr(xs: ReadonlyArray<i8>): i8 { return xs[0]; }`,
			`export function roSyntax(xs: readonly i8[]): u32 { return xs.length; }`,
			`export function widenToRo(xs: i8[]): ReadonlyArray<i8> { return xs; }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected ReadonlyArray positive cases to pass, got %+v", okResp.Diagnostics)
		}
		for _, fn := range okResp.Program.Functions {
			if fn.Name == "readOnlyArr" && (len(fn.Params) != 1 || fn.Params[0].Type != "ReadonlyArray<i8>") {
				t.Fatalf("expected ReadonlyArray<i8> preserved in HIR, got %+v", fn.Params)
			}
			if fn.Name == "roSyntax" && (len(fn.Params) != 1 || fn.Params[0].Type != "ReadonlyArray<i8>") {
				t.Fatalf("expected `readonly i8[]` lowered to ReadonlyArray<i8>, got %+v", fn.Params)
			}
		}

		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_array_to_mutable_array_cast",
				src:  `export function bad(xs: ReadonlyArray<i8>): i8[] { return xs as i8[]; }`,
			},
			{
				name: "readonly_array_to_mutSpan",
				src:  `export function bad(xs: ReadonlyArray<i8>): i8 { const s = mutSpan(xs as i8[], 0, 1); return s[0]; }`,
			},
			{
				name: "readonly_array_mutable_element_in_readonly_outer",
				src: strings.Join([]string{
					`class Inner { x: i8 = 0 as i8; }`,
					`class Outer {`,
					`  readonly xs: ReadonlyArray<Inner>;`,
					`  constructor(a: ReadonlyArray<Inner>) { this.xs = a; }`,
					`  leak(): ReadonlyArray<Inner> { return this.xs; }`,
					`}`,
					`export function bad(ro: Readonly<Outer>): i8 { ro.leak()[0].x = 42 as i8; return ro.leak()[0].x; }`,
				}, "\n"),
			},
			{
				name: "strip_readonlyGuardedMembers_via_as_cast",
				src: strings.Join([]string{
					`class Counter { x: i8 = 0 as i8; inc(): void { this.x = (this.x + (1 as i8)) as i8; } }`,
					`type Mixed = Readonly<Counter> & { tag: i8 };`,
					`export function bad(m: Mixed): void { const c = m as Counter; c.inc(); }`,
				}, "\n"),
			},
			{
				name: "strip_readonlyGuardedMembers_via_mapped_then_as_cast",
				src: strings.Join([]string{
					`class Counter { x: i8 = 0 as i8; inc(): void { this.x = (this.x + (1 as i8)) as i8; } }`,
					`type Mixed = Readonly<Counter> & { tag: i8 };`,
					`type IdMap<T> = { [K in keyof T]: T[K] };`,
					`export function bad(m: IdMap<Mixed>): void { const c = m as Counter; c.inc(); }`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected ReadonlyArray / readonlyGuardedMembers violation to be rejected", tc.name)
			}
		}
	})

	// 6. MEDIUM-1: Exponential float literal in integer context emits r01-d-scalar-type (never r01-d-integer-range)
	t.Run("exponential_float_literal_in_integer_context", func(t *testing.T) {
		bad := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: `export function f(): i32 { const n: i32 = 1e2; return n; }`})
		if bad.Status == "ok" {
			t.Fatalf("expected `const n: i32 = 1e2` to fail with r01-d-scalar-type")
		}
		hasScalar := false
		for _, d := range bad.Diagnostics {
			if d.Code == "r01-d-integer-range" {
				t.Fatalf("exponential literal `1e2` must NOT emit misleading r01-d-integer-range, got %+v", bad.Diagnostics)
			}
			if d.Code == "r01-d-scalar-type" {
				hasScalar = true
			}
		}
		if !hasScalar {
			t.Fatalf("expected r01-d-scalar-type for `const n: i32 = 1e2`, got %+v", bad.Diagnostics)
		}
		ok := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: `export function f(): f32 { const x: f32 = 1e2; return x; }`})
		if ok.Status != "ok" {
			t.Fatalf("expected `const x: f32 = 1e2` to succeed, got %+v", ok.Diagnostics)
		}
	})

	// 7. MEDIUM-2: Qualified globalThis/window/self eval/Function/Proxy and Reflect.* rejections
	t.Run("qualified_global_eval_function_proxy_and_reflect_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{"globalThis_eval", `export function f(): void { globalThis.eval("1"); }`, "r01-forbid-eval"},
			{"window_eval", `export function f(): void { window.eval("1"); }`, "r01-forbid-eval"},
			{"globalThis_bracket_eval", `export function f(): void { globalThis["eval"]("1"); }`, "r01-forbid-eval"},
			{"new_globalThis_Function", `export function f(): void { new globalThis.Function("return 1"); }`, "r01-forbid-eval"},
			{"self_Function", `export function f(): void { self.Function("return 1"); }`, "r01-forbid-eval"},
			{"globalThis_Proxy", `export function f(): void { new globalThis.Proxy({}, {}); }`, "r01-forbid-proxy"},
			{"Reflect_get", `export function f(o: { a: i32 }): void { Reflect.get(o, "a"); }`, "r01-forbid-reflect"},
			{"Object_bracket_setPrototypeOf", `export function f(o: { a: i32 }): void { Object["setPrototypeOf"](o, null); }`, "r01-forbid-proto"},
		}
		for _, tc := range cases {
			r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
			if r.Status == "ok" {
				t.Fatalf("%s: expected %s, got status=ok", tc.name, tc.code)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.code {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s: expected diagnostic code %s, got %+v", tc.name, tc.code, r.Diagnostics)
			}
		}
	})

	// 8. MEDIUM-3: Windows drive paths normalized cleanly in both HIR and LSP without `/src/E:/...`
	t.Run("windows_drive_paths_in_hir_and_lsp", func(t *testing.T) {
		aSrc := "import { add } from \"./b\";\nexport function run(): i32 { return add(1, 2); }\n"
		bSrc := "export function add(x: i32, y: i32): i32 { return x + y; }\n"
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "E:/tsfg-temp/sub/a.ts",
			Files: []inputFile{
				{Path: "E:/tsfg-temp/sub/a.ts", Content: aSrc},
				{Path: `E:\tsfg-temp\sub\b.ts`, Content: bSrc},
			},
		})
		if hirResp.Status != "ok" {
			t.Fatalf("expected Windows drive-path HIR compile to succeed, got %+v", hirResp.Diagnostics)
		}
		if hirResp.Program.RootFile != "E:/tsfg-temp/sub/a.ts" {
			t.Fatalf("expected RootFile `E:/tsfg-temp/sub/a.ts`, got %q", hirResp.Program.RootFile)
		}
		if strings.Contains(hirResp.Program.RootFile, "/src/") {
			t.Fatalf("Windows drive path must never be prefixed with /src/, got %q", hirResp.Program.RootFile)
		}
		// LSP definition & references on Windows drive paths
		defResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "definition",
			File:   "E:/tsfg-temp/sub/a.ts",
			Line:      1,
			Character: 37, // `add` in `return add(1, 2)`
			Files: map[string]string{
				"E:/tsfg-temp/sub/a.ts": aSrc,
				"E:/tsfg-temp/sub/b.ts": bSrc,
			},
		})
		if defResp.Status != "ok" || defResp.Definition == nil {
			t.Fatalf("expected LSP definition on Windows path, got %+v", defResp)
		}
		if defResp.Definition.File != "E:/tsfg-temp/sub/b.ts" {
			t.Fatalf("expected definition file `E:/tsfg-temp/sub/b.ts`, got %q", defResp.Definition.File)
		}
		refResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action:    "references",
			File:      "E:/tsfg-temp/sub/b.ts",
			Line:      0,
			Character: 17, // `add` in `export function add`
			Files: map[string]string{
				"E:/tsfg-temp/sub/a.ts": aSrc,
				"E:/tsfg-temp/sub/b.ts": bSrc,
			},
		})
		if refResp.Status != "ok" || len(refResp.References) < 2 {
			t.Fatalf("expected LSP references on Windows paths, got %+v", refResp)
		}
		for _, loc := range refResp.References {
			if strings.Contains(loc.File, "/src/") {
				t.Fatalf("LSP reference file must not contain /src/ on Windows drive path, got %q", loc.File)
			}
		}
	})

	// 9. MEDIUM-4: lspObjLitMemberMutatesThis catches `return this`, 3rd HOF arg, and >4-pass alias chains
	t.Run("lsp_objlit_mutates_this_return_hof3_and_deep_chain", func(t *testing.T) {
		src := strings.Join([]string{
			`const ro: Readonly<{`,
			`  x: i8;`,
			`  pure(): i8;`,
			`  leakThis(): unknown;`,
			`  hofThirdArg(): void;`,
			`  deepChain(): void;`,
			`}> = {`,
			`  x: 1 as i8,`,
			`  pure(): i8 { return this.x; },`,
			`  leakThis() { return this; },`,
			`  hofThirdArg() { [this].forEach((_el, _i, arr) => { arr[0].x = 2 as i8; }); },`,
			`  deepChain() { const a = this; const b = a; const c = b; const d = c; const e = d; const f = e; f.x = 3 as i8; },`,
			`};`,
			`export function use(): void { ro. }`,
		}, "\n")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion",
			File:   "/src/main.ts",
			Line:      13,
			Character: 33, // right after `ro.`
			Files:  map[string]string{"/src/main.ts": src},
		})
		if compResp.Status != "ok" {
			t.Fatalf("expected completion ok, got %+v", compResp)
		}
		labels := map[string]bool{}
		for _, it := range compResp.Completions {
			labels[it.Label] = true
		}
		if !labels["x"] || !labels["pure"] {
			t.Fatalf("expected safe `x` and `pure` completions, got %+v", labels)
		}
		for _, forbidden := range []string{"leakThis", "hofThirdArg", "deepChain"} {
			if labels[forbidden] {
				t.Fatalf("expected mutating/escaping method %q to be filtered from Readonly<{...}> completions, got %+v", forbidden, labels)
			}
		}
	})

	// 10. LOW-1: Recursive union alias preserves `typeFieldLiterals` for CFA discriminant narrowing
	t.Run("recursive_union_alias_preserves_field_literals", func(t *testing.T) {
		src := strings.Join([]string{
			`type Tree = { kind: "leaf"; val: i8 } | { kind: "branch"; left: Tree; right: Tree };`,
			`export function evalTree(t: Tree): i8 {`,
			`  if (t.kind === "leaf") return t.val;`,
			`  return (evalTree(t.left) + evalTree(t.right)) as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected recursive union alias with literal discriminant narrowing to pass, got %+v", resp.Diagnostics)
		}
	})
}
