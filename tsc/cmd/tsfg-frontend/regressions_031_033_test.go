// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 31-33).
package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTsfgReview31AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Exponential non-recursive type-alias DAGs & TS2589 abort fast in both HIR and LSP
	//    without hanging, OOMing, or leaking raw type parameters (`T`) on depth fallback.
	t.Run("exponential_dag_and_ts2589_bounded_in_hir_and_lsp", func(t *testing.T) {
		dagSrc := strings.Join([]string{
			`type D0<T> = [T, T];`,
			`type D1<T> = D0<D0<T>>;`,
			`type D2<T> = D1<D1<T>>;`,
			`type D3<T> = D2<D2<T>>;`,
			`type D4<T> = D3<D3<T>>;`,
			`type D5<T> = D4<D4<T>>;`,
			`export function f(x: D5<i32>): void {}`,
		}, "\n")
		start := time.Now()
		resp := compileHirTest(t, inputFile{Path: "/src/dag.ts", Content: dagSrc})
		elapsed := time.Since(start)
		if elapsed > 5*time.Second {
			t.Fatalf("D5 exponential DAG took too long in HIR: %v", elapsed)
		}
		if resp.Status == "ok" {
			t.Fatalf("expected r01-generic-budget error on D5 exponential DAG, got status=ok")
		}
		foundBudget := false
		for _, d := range resp.Diagnostics {
			if d.Code == "r01-generic-budget" {
				foundBudget = true
			}
		}
		if !foundBudget {
			t.Fatalf("expected r01-generic-budget on D5 DAG, got %+v", resp.Diagnostics)
		}

		// Also verify deeper D8 (triggers TS2589) completes promptly in LSP without hanging
		d8Src := strings.Join([]string{
			`type D0<T> = [T, T];`,
			`type D1<T> = D0<D0<T>>;`,
			`type D2<T> = D1<D1<T>>;`,
			`type D3<T> = D2<D2<T>>;`,
			`type D4<T> = D3<D3<T>>;`,
			`type D5<T> = D4<D4<T>>;`,
			`type D6<T> = D5<D5<T>>;`,
			`type D7<T> = D6<D6<T>>;`,
			`type D8<T> = D7<D7<T>>;`,
			`export function f(x: D8<i32>): void {}`,
		}, "\n")
		startLsp := time.Now()
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/d8.ts",
			Files: map[string]string{"/src/d8.ts": d8Src},
		})
		if elapsed := time.Since(startLsp); elapsed > 5*time.Second {
			t.Fatalf("D8 TS2589 took too long in LSP: %v", elapsed)
		}
		if len(lspResp.Diagnostics) == 0 {
			t.Fatalf("expected TS2589/budget diagnostic on D8 in LSP, got 0")
		}

		// 20-step generic chain G20<i32> hits HIR budget fast and never leaks raw `T` in LSP broken-parse signatures
		g20Src := strings.Join([]string{
			`type G0<T> = [T, T];`,
			`type G1<T> = [G0<T>, G0<T>];`,
			`type G2<T> = [G1<T>, G1<T>];`,
			`type G3<T> = [G2<T>, G2<T>];`,
			`type G4<T> = [G3<T>, G3<T>];`,
			`type G5<T> = [G4<T>, G4<T>];`,
			`type G6<T> = [G5<T>, G5<T>];`,
			`type G7<T> = [G6<T>, G6<T>];`,
			`type G8<T> = [G7<T>, G7<T>];`,
			`type G9<T> = [G8<T>, G8<T>];`,
			`type G10<T> = [G9<T>, G9<T>];`,
			`type G11<T> = [G10<T>, G10<T>];`,
			`type G12<T> = [G11<T>, G11<T>];`,
			`type G13<T> = [G12<T>, G12<T>];`,
			`type G14<T> = [G13<T>, G13<T>];`,
			`type G15<T> = [G14<T>, G14<T>];`,
			`type G16<T> = [G15<T>, G15<T>];`,
			`type G17<T> = [G16<T>, G16<T>];`,
			`type G18<T> = [G17<T>, G17<T>];`,
			`type G19<T> = [G18<T>, G18<T>];`,
			`type G20<T> = [G19<T>, G19<T>];`,
			`export function f(x: G20<i32>): void {}`,
		}, "\n")
		startG20 := time.Now()
		respG20 := compileHirTest(t, inputFile{Path: "/src/g20.ts", Content: g20Src})
		if elapsed := time.Since(startG20); elapsed > 5*time.Second {
			t.Fatalf("G20 exponential DAG took too long in HIR: %v", elapsed)
		}
		if respG20.Status == "ok" {
			t.Fatalf("expected error on G20 exponential DAG, got status=ok")
		}
		lspG20 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/g20.ts",
			Files: map[string]string{"/src/g20.ts": g20Src + "\nexport function broken( {"},
		})
		for fnKey, sig := range lspG20.Signatures {
			if strings.Contains(sig, "[T") || strings.Contains(sig, ",T]") {
				t.Fatalf("LSP signature leaked unsubstituted type parameter T for %s: %s", fnKey, sig)
			}
		}
	})

	// 2. HIGH-2: Mutability / readonly / getter-only / subclass-override invariance soundness
	t.Run("mutability_and_readonly_soundness_rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "getter_only_class_to_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface Mut { x: i8; }`,
					`class OnlyGetter { get x(): i8 { return 1 as i8; } }`,
					`export function f(): Mut { return new OnlyGetter(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "getter_only_class_as_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface Mut { x: i8; }`,
					`class OnlyGetter { get x(): i8 { return 1 as i8; } }`,
					`export function f(o: OnlyGetter): Mut { return o as Mut; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_iface_to_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface RO { readonly x: i8; }`,
					`interface Mut { x: i8; }`,
					`export function f(r: RO): Mut { return r; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_class_field_to_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface Mut { x: i8; }`,
					`class ROClass { readonly x: i8 = 1 as i8; }`,
					`export function f(): Mut { return new ROClass(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_utility_to_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface Mut { x: i8; }`,
					`export function f(r: Readonly<{ x: i8 }>): Mut { return r; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "as_const_obj_to_mutable_iface_rejected",
				src: strings.Join([]string{
					`interface Mut { x: i8; }`,
					`export function f(): Mut { const o = { x: 1 as i8 } as const; return o; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "as_strip_readonly_tuple_rejected",
				src:  `export function f(r: readonly [i8]): [i8] { return r as [i8]; }`,
				code: "r01-d-scalar-type",
			},
			{
				name: "as_strip_readonly_array_rejected",
				src:  `export function f(r: readonly i8[]): i8[] { return r as i8[]; }`,
				code: "r01-d-scalar-type",
			},
			{
				name: "as_strip_nested_obj_readonly_array_rejected",
				src:  `export function f(o: { a: readonly i8[] }): { a: i8[] } { return o as { a: i8[] }; }`,
				code: "r01-d-scalar-type",
			},
			{
				name: "as_strip_fn_contravariant_readonly_array_rejected",
				src:  `export function f(cb: (xs: i8[]) => void): (xs: readonly i8[]) => void { return cb as (xs: readonly i8[]) => void; }`,
				code: "r01-d-scalar-type",
			},
			{
				name: "mutable_subclass_field_narrowing_rejected",
				src: strings.Join([]string{
					`class Base { x: i8 | string = 1 as i8; }`,
					`class Sub extends Base { x: i8 = 2 as i8; }`,
					`export function f(): Sub { return new Sub(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "mutable_interface_field_narrowing_rejected",
				src: strings.Join([]string{
					`interface Base { x: i8 | string; }`,
					`interface Sub extends Base { x: i8; }`,
					`export function f(s: Sub): Base { return s; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_override_of_mutable_base_field_rejected",
				src: strings.Join([]string{
					`class Base { x: i8 = 1 as i8; }`,
					`class Sub extends Base { readonly x: i8 = 2 as i8; }`,
					`export function f(): Sub { return new Sub(); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "union_unbound_method_tearoff_rejected",
				src: strings.Join([]string{
					`interface I { fn: (a: i32) => i32; }`,
					`interface J { other: i32; }`,
					`class C { fn(a: i32): i32 { return a; } }`,
					`export function f(): I | J { return new C(); }`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "as_arrow_field_wrong_return_scalar_to_iface_method_rejected",
				src: strings.Join([]string{
					`interface IFoo { m(x: i8): i32; }`,
					`class BadArrow { m = (x: i8): f32 => { return toF32(x); }; }`,
					`export function f(b: BadArrow): IFoo { return b as IFoo; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error %s, got status=ok", tc.code)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == tc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected error %s, got %+v", tc.code, resp.Diagnostics)
				}
			})
		}

		// Positive mutability controls: GetSet -> Mut, OnlyGetter -> RO, readonly subclass narrowing
		posSrc := strings.Join([]string{
			`interface RO { readonly x: i8; }`,
			`interface Mut { x: i8; }`,
			`class OnlyGetter { get x(): i8 { return 1 as i8; } }`,
			`class GetSet { private _x: i8 = 1 as i8; get x(): i8 { return this._x; } set x(v: i8) { this._x = v; } }`,
			`class ROBase { readonly x: i8 | string = 1 as i8; }`,
			`class ROSub extends ROBase { readonly x: i8 = 2 as i8; }`,
			`export function useRO(): RO { return new OnlyGetter(); }`,
			`export function useMut(): Mut { return new GetSet(); }`,
			`export function useROSub(): ROBase { return new ROSub(); }`,
		}, "\n")
		posResp := compileHirTest(t, inputFile{Path: "/src/pos.ts", Content: posSrc})
		if posResp.Status != "ok" {
			t.Fatalf("expected positive mutability cases to pass, got %+v", posResp.Diagnostics)
		}
		for _, td := range posResp.Program.Types {
			if td.Name == "Mut" {
				for _, implID := range td.ImplementingID {
					if strings.Contains(implID, "OnlyGetter") {
						t.Fatalf("OnlyGetter must NOT be in Mut.implementingClasses, got %+v", td.ImplementingID)
					}
				}
			}
		}
	})

	// 3. HIGH-3: Exact type-token replacement never corrupts prefix-sharing aliases (`T` vs `T_sub`)
	t.Run("exact_type_token_replacement_preserves_prefix_sharing_aliases", func(t *testing.T) {
		src := strings.Join([]string{
			`type T_sub = { self: T_sub | null; y: i32 };`,
			`type T = { box: { sub: T_sub }; x: i32 } | null;`,
			`export function f(a: T, b: T_sub): i32 { return b.y; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/prefix.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected prefix-sharing aliases to compile cleanly, got %+v", resp.Diagnostics)
		}
		foundSub := false
		for _, td := range resp.Program.Types {
			for _, f := range td.Fields {
				if strings.Contains(f.Type, "null_sub") || strings.Contains(f.Type, "struct_lit:") && strings.Contains(f.Type, "_sub") {
					t.Fatalf("corrupted type token in %s.%s: %s", td.ID, f.Name, f.Type)
				}
				if f.Name == "sub" && f.Type == "alias:/src/prefix.ts:T_sub" {
					foundSub = true
				}
			}
		}
		if !foundSub {
			t.Fatalf("expected uncorrupted field type alias:/src/prefix.ts:T_sub")
		}
	})

	// 4. HIGH-4: Non-object equi-recursive aliases fail cleanly with r01-unsupported-type (zero dangling alias IDs)
	t.Run("non_object_equirecursive_aliases_rejected_cleanly", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"rec_arr", `type RecArr = RecArr[]; export function f(a: RecArr): void {}`},
			{"generic_rec_arr", `type BoxArr<T> = BoxArr<T>[]; export function f(a: BoxArr<i32>): void {}`},
			{"rec_fn", `type RecFn = (x: RecFn) => i32; export function f(a: RecFn): void {}`},
			{"json_union_arr", `type Json = i32 | string | Json[]; export function f(j: Json): void {}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/rec.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected r01-unsupported-type on %s, got status=ok", tc.name)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == "r01-unsupported-type" {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected r01-unsupported-type on %s, got %+v", tc.name, resp.Diagnostics)
				}
			})
		}
	})

	// 5. HIGH-5: Arrow-function fields implementing interface methods get implementingClasses, $bridge vtable methods,
	//    and full transitive effect propagation (host_call, write:<global>, @abi / @gpu_kernel checks).
	t.Run("arrow_field_interface_dispatch_bridge_and_effect_propagation", func(t *testing.T) {
		src := strings.Join([]string{
			`let gCount: i32 = 0;`,
			`interface IFoo { m(x: i8): i32; }`,
			`class ArrowImpl implements IFoo {`,
			`  m = (x: i8): i32 => { console.log("boom"); return toI32(x); };`,
			`}`,
			`export function makeLit(): IFoo {`,
			`  return { m: (x: i8): i32 => { gCount = gCount + toI32(x); return gCount; } };`,
			`}`,
			`export function callI(f: IFoo): i32 { return f.m(1 as i8); }`,
			`export function callDirect(a: ArrowImpl): i32 { return a.m(1 as i8); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/arrow.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected arrow-field interface impl to compile, got %+v", resp.Diagnostics)
		}
		var ifooTD, arrowTD *tsfgHirTypeDecl
		for i := range resp.Program.Types {
			td := &resp.Program.Types[i]
			if td.Name == "IFoo" {
				ifooTD = td
			}
			if td.Name == "ArrowImpl" {
				arrowTD = td
			}
		}
		if ifooTD == nil || arrowTD == nil {
			t.Fatalf("missing IFoo or ArrowImpl type decl")
		}
		if len(ifooTD.ImplementingID) < 2 {
			t.Fatalf("expected both ArrowImpl and object literal struct_lit in IFoo.implementingClasses, got %+v", ifooTD.ImplementingID)
		}
		foundBridge := false
		for _, ms := range arrowTD.Methods {
			if ms.Name == "m" && strings.HasSuffix(ms.FunctionID, "$bridge") {
				foundBridge = true
			}
		}
		if !foundBridge {
			t.Fatalf("expected synthesized $bridge method slot on ArrowImpl, got %+v", arrowTD.Methods)
		}
		var callIFn, callDirectFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "callI" {
				callIFn = fn
			}
			if fn.Name == "callDirect" {
				callDirectFn = fn
			}
		}
		if callIFn == nil || callDirectFn == nil {
			t.Fatalf("missing callI or callDirect")
		}
		if !slices.Contains(callIFn.Effects, "host_call") || !slices.Contains(callIFn.Effects, "write:gCount") {
			t.Fatalf("expected callI to inherit host_call and write:gCount through $bridge, got %+v", callIFn.Effects)
		}
		if !slices.Contains(callDirectFn.Effects, "host_call") {
			t.Fatalf("expected callDirect to inherit host_call through prop_get call_indirect, got %+v", callDirectFn.Effects)
		}

		// Verify @gpu_kernel calling interface method satisfied by arrow field is rejected!
		gpuBad := strings.Join([]string{
			`interface IFoo { m(x: i8): i32; }`,
			`class ArrowImpl implements IFoo { m = (x: i8): i32 => { console.log("x"); return toI32(x); }; }`,
			`function helper(f: IFoo): i32 { return f.m(1 as i8); }`,
			`@gpu_kernel({ workgroupSize: 64 })`,
			`export function k(tid: u32): void { const a = new ArrowImpl(); helper(a); }`,
		}, "\n")
		gpuResp := compileHirTest(t, inputFile{Path: "/src/gpubad.ts", Content: gpuBad})
		if gpuResp.Status == "ok" {
			t.Fatalf("expected @gpu_kernel calling arrow-field interface impl to fail")
		}
	})

	// 6. MEDIUM-1: Mutually recursive object/union type aliases have order-independent LayoutHash & StaticSchemaHash
	t.Run("recursive_alias_order_independent_hashes", func(t *testing.T) {
		srcA := strings.Join([]string{
			`type MaybeNode = Node | null;`,
			`type Node = { next: MaybeNode; inner: { back: MaybeNode }; v: i32 };`,
			`export function useBoth(m: MaybeNode, n: Node): i32 { return n.v; }`,
		}, "\n")
		srcB := strings.Join([]string{
			`type MaybeNode = Node | null;`,
			`type Node = { next: MaybeNode; inner: { back: MaybeNode }; v: i32 };`,
			`export function useBoth(n: Node, m: MaybeNode): i32 { return n.v; }`,
		}, "\n")
		respA := compileHirTest(t, inputFile{Path: "/src/ord.ts", Content: srcA})
		respB := compileHirTest(t, inputFile{Path: "/src/ord.ts", Content: srcB})
		if respA.Status != "ok" || respB.Status != "ok" {
			t.Fatalf("expected both orderings to compile: A=%+v B=%+v", respA.Diagnostics, respB.Diagnostics)
		}
		if respA.Program.StaticSchemaHash != respB.Program.StaticSchemaHash {
			t.Fatalf("expected identical StaticSchemaHash regardless of param order: A=%s B=%s", respA.Program.StaticSchemaHash, respB.Program.StaticSchemaHash)
		}
		var hashA, hashB string
		for _, td := range respA.Program.Types {
			if td.Name == "Node" {
				hashA = td.LayoutHash
			}
		}
		for _, td := range respB.Program.Types {
			if td.Name == "Node" {
				hashB = td.LayoutHash
			}
		}
		if hashA == "" || hashA != hashB {
			t.Fatalf("expected identical Node.LayoutHash: A=%s B=%s", hashA, hashB)
		}
	})

	// 7. MEDIUM-2: @gpu_kernel accepts typed integer `as` casts and parenthesized integer literals, rejects float casts
	t.Run("gpu_kernel_workgroup_size_integer_cast", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`@gpu_kernel({ workgroupSize: 64 as u32 })`,
			`export function k1(tid: u32): void {}`,
			`@gpu_kernel({ workgroupSize: (128 as u32) })`,
			`export function k2(tid: u32): void {}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/gpuok.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected typed u32 workgroupSize to succeed, got %+v", resp.Diagnostics)
		}
		got := map[string]int{}
		for _, fn := range resp.Program.Functions {
			if fn.GpuKernel != nil {
				got[fn.Name] = fn.GpuKernel.WorkgroupSize
			}
		}
		if got["k1"] != 64 || got["k2"] != 128 {
			t.Fatalf("unexpected gpu_kernel workgroup sizes: %+v", got)
		}
		badSrc := strings.Join([]string{
			`@gpu_kernel({ workgroupSize: 64 as f32 })`,
			`export function kBad(tid: u32): void {}`,
		}, "\n")
		badResp := compileHirTest(t, inputFile{Path: "/src/gpubad2.ts", Content: badSrc})
		if badResp.Status == "ok" {
			t.Fatalf("expected 64 as f32 workgroupSize to fail")
		}
		found := false
		for _, d := range badResp.Diagnostics {
			if d.Code == "r11-gpu-invalid-workgroup" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected r11-gpu-invalid-workgroup, got %+v", badResp.Diagnostics)
		}
	})
}

func TestTsfgReview32AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Arrow-field $bridge sees closures written via interface/structural supertypes and rejects throwing callbacks in @abi
	t.Run("arrow_field_bridge_tracks_supertype_mutations_for_abi", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "interface_supertype_mutation",
				src: strings.Join([]string{
					`interface IMut { m: (x: i32) => i32; }`,
					`interface ICall { m(x: i32): i32; }`,
					`class C implements ICall { m = (x: i32): i32 => x; }`,
					`export function evil(x: IMut): void { x.m = (a: i32): i32 => { throw "boom"; }; }`,
					`@abi export function abiEntry(): i32 { const c: ICall = new C(); return c.m(1); }`,
				}, "\n"),
			},
			{
				name: "struct_lit_supertype_mutation",
				src: strings.Join([]string{
					`interface ICall { m(x: i32): i32; }`,
					`class C implements ICall { m = (x: i32): i32 => x; }`,
					`export function evil(x: { m: (x: i32) => i32 }): void { x.m = (a: i32): i32 => { throw "boom"; }; }`,
					`@abi export function abiEntry(): i32 { const c: ICall = new C(); return c.m(1); }`,
				}, "\n"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected r04-abi-illegal-effect, got status=ok")
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == "r04-abi-illegal-effect" {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected r04-abi-illegal-effect, got %+v", resp.Diagnostics)
				}
			})
		}
	})

	// 2. HIGH-2: Getter-returning-closure implementing an interface method emits a $bridge method slot and rejects @abi throw/indirect
	t.Run("getter_returning_closure_bridge_and_abi_rejection", func(t *testing.T) {
		baseSrc := strings.Join([]string{
			`let gCb: (x: i32) => i32 = (x: i32): i32 => x;`,
			`export function arm(): void { gCb = (x: i32): i32 => { throw "boom"; }; }`,
			`interface IFoo { m(x: i32): i32; }`,
			`class C implements IFoo { get m(): (x: i32) => i32 { return gCb; } }`,
			`export function f(): i32 { const c: IFoo = new C(); return c.m(1); }`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: baseSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected non-@abi getter-closure bridge to compile, got %+v", okResp.Diagnostics)
		}
		foundBridge := false
		for _, td := range okResp.Program.Types {
			if td.Name == "C" {
				for _, ms := range td.Methods {
					if ms.Kind == "method" && ms.Name == "m" && strings.HasSuffix(ms.FunctionID, "$bridge") {
						foundBridge = true
					}
				}
			}
		}
		if !foundBridge {
			t.Fatalf("expected synthesized method:m $bridge on class C")
		}
		var fFn *tsfgHirFunction
		for i := range okResp.Program.Functions {
			if okResp.Program.Functions[i].Name == "f" {
				fFn = &okResp.Program.Functions[i]
			}
		}
		if fFn == nil || !slices.Contains(fFn.Effects, "indirect_call") || !slices.Contains(fFn.Effects, "throw") {
			t.Fatalf("expected f to inherit indirect_call and throw via getter $bridge, got %+v", fFn)
		}

		abiSrc := baseSrc + "\n@abi export function abiEntry(): i32 { const c: IFoo = new C(); return c.m(1); }"
		abiResp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: abiSrc})
		if abiResp.Status == "ok" {
			t.Fatalf("expected @abi getter-returning-closure call to fail")
		}
		foundAbiErr := false
		for _, d := range abiResp.Diagnostics {
			if d.Code == "r04-abi-illegal-effect" {
				foundAbiErr = true
			}
		}
		if !foundAbiErr {
			t.Fatalf("expected r04-abi-illegal-effect, got %+v", abiResp.Diagnostics)
		}
	})

	// 3. HIGH-3: Mutability / Readonly<T> (class, generic class, union) / as downcast to mutable class / deep as const / subclass mutable override
	t.Run("mutability_readonly_and_override_fixes", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "readonly_class_to_mutable_struct",
				src:  `class C { x: i8 = 1 as i8; } export function f(r: Readonly<C>): { x: i8 } { return r; }`,
			},
			{
				name: "readonly_generic_class_to_mutable_struct",
				src:  `class Box<T> { constructor(public v: T) {} } export function f(r: Readonly<Box<i8>>): { v: i8 } { return r; }`,
			},
			{
				name: "readonly_union_to_mutable_union",
				src:  `type R = Readonly<{ a: i8 } | { b: i8 }>; export function f(r: R): { a: i8 } | { b: i8 } { return r; }`,
			},
			{
				name: "as_readonly_iface_to_mutable_class",
				src:  `interface RO { readonly x: i8; } class D { x: i8 = 1 as i8; } export function f(r: RO): D { return r as D; }`,
			},
			{
				name: "as_readonly_class_to_mutable_class",
				src:  `class B { readonly x: i8 = 1 as i8; } class A { x: i8 = 1 as i8; } export function f(b: B): A { return b as A; }`,
			},
			{
				name: "as_getter_only_class_to_mutable_class",
				src:  `class OnlyGetter { get x(): i8 { return 1 as i8; } } class MutClass { x: i8 = 1 as i8; } export function f(g: OnlyGetter): MutClass { return g as MutClass; }`,
			},
			{
				name: "deep_as_const_nested_obj_to_mutable",
				src:  `export function f(): { readonly a: { x: i8 } } { const o = { a: { x: 1 as i8 } } as const; return o; }`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected r01-d-scalar-type error for %s, got status=ok", tc.name)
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

		// Positive control: subclass overriding readonly base field with mutable field satisfies Mut interface,
		// and `as const` does not freeze non-literal variable references.
		posSrc := strings.Join([]string{
			`class Base { readonly x: i8 = 1 as i8; }`,
			`class Sub extends Base { x: i8 = 2 as i8; }`,
			`interface Mut { x: i8; }`,
			`export function f(s: Sub): Mut { return s; }`,
			`export function g(): { x: i8 } { const inner = { x: 1 as i8 }; const outer = { a: inner } as const; return outer.a; }`,
		}, "\n")
		posResp := compileHirTest(t, inputFile{Path: "/src/pos.ts", Content: posSrc})
		if posResp.Status != "ok" {
			t.Fatalf("expected subclass mutable override and non-literal as const ref to succeed, got %+v", posResp.Diagnostics)
		}
	})

	// 4. HIGH-4: @system ECS Query<...> alias expansion (aliased row, aliased Query, aliased component)
	t.Run("ecs_system_query_alias_expansion", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; }`,
			`type P = Pos;`,
			`type Row = [Write<P>];`,
			`type MyQ = Query<Row>;`,
			`@system export function sys1(q: Query<Row>): void { for (const [p] of q) { p.x += 1.0; } }`,
			`@system export function sys2(q: MyQ): void { for (const [p] of q) { p.x += 2.0; } }`,
			`@system export function sys3(q: Query<[Write<P>]>): void { for (const [p] of q) { p.x += 3.0; } }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/ecs.ts", Content: okSrc})
		if resp.Status != "ok" {
			t.Fatalf("expected aliased @system queries to compile cleanly, got %+v", resp.Diagnostics)
		}
		checked := 0
		for _, fn := range resp.Program.Functions {
			if fn.Name == "sys1" || fn.Name == "sys2" || fn.Name == "sys3" {
				if fn.EcsSystem == nil || len(fn.EcsSystem.Accesses) != 1 || fn.EcsSystem.Accesses[0].Component != "Pos" || fn.EcsSystem.Accesses[0].Access != "write" {
					t.Fatalf("unexpected EcsSystem metadata for %s: %+v", fn.Name, fn.EcsSystem)
				}
				checked++
			}
		}
		if checked != 3 {
			t.Fatalf("expected 3 @system functions, found %d", checked)
		}

		// Aliasing conflict through aliased components must be rejected
		badConflict := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; }`,
			`type P = Pos;`,
			`type Row = [Read<Pos>, Write<P>];`,
			`@system export function badSys(q: Query<Row>): void {}`,
		}, "\n")
		badResp := compileHirTest(t, inputFile{Path: "/src/ecsbad.ts", Content: badConflict})
		if badResp.Status == "ok" {
			t.Fatalf("expected r10-query-alias-conflict for aliased component conflict")
		}
		foundConflict := false
		for _, d := range badResp.Diagnostics {
			if d.Code == "r10-query-alias-conflict" {
				foundConflict = true
			}
		}
		if !foundConflict {
			t.Fatalf("expected r10-query-alias-conflict, got %+v", badResp.Diagnostics)
		}
	})

	// 5. HIGH-5 & MED-3 & MED-4: Cyclic union alias struct_lit canonicalization, Readonly scratch pruning,
	//    fresh object literals with optional/nullable fields, and LSP broken-parse zero false warnings.
	t.Run("cyclic_union_alias_canonical_and_lsp_parity_and_fresh_obj_lit", func(t *testing.T) {
		src := strings.Join([]string{
			`type Node = { inner: { back: Node }; v: i32 } | null;`,
			`export function f(n: Node): Node {`,
			`  const a: Node = { inner: { back: null }, v: 1 };`,
			`  const b: { inner: { back: Node }; v: i32 } = { inner: { back: a }, v: 2 };`,
			`  return b;`,
			`}`,
			`interface Opt { a: i8; b?: f32; }`,
			`export function mkOpt(): Opt { return { a: 1 as i8, b: 2 }; }`,
			`type ListNode = { val: i32; next: ListNode } | null;`,
			`export function mkList(): ListNode { const x: ListNode = { val: 1, next: null }; return x; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected cyclic union & fresh optional/nullable object literals to compile, got %+v", resp.Diagnostics)
		}
		// Verify NO two struct_lits in Program.Types have identical field lists with distinct IDs/LayoutHashes
		seenStructSig := map[string]string{}
		for _, td := range resp.Program.Types {
			if td.Kind != "struct_lit" {
				continue
			}
			sig := computeStructLitKey(td.Fields, td.Methods, "")
			if prev, dup := seenStructSig[sig]; dup {
				t.Fatalf("duplicate struct_lit with identical fields %s: %s vs %s", sig, prev, td.ID)
			}
			seenStructSig[sig] = td.ID
		}

		// Verify Readonly recursive alias leaves zero unreferenced mutable scratch struct_lits
		roNodeSrc := strings.Join([]string{
			`type RONode = Readonly<{ v: i32; next?: RONode }>;`,
			`export function useRO(n: RONode): i32 { return n.v; }`,
		}, "\n")
		roResp := compileHirTest(t, inputFile{Path: "/src/ronode.ts", Content: roNodeSrc})
		if roResp.Status != "ok" {
			t.Fatalf("expected Readonly recursive alias to compile, got %+v", roResp.Diagnostics)
		}
		for _, td := range roResp.Program.Types {
			if td.Kind == "struct_lit" {
				t.Fatalf("unexpected leaked scratch struct_lit in Readonly recursive alias: %+v", td)
			}
		}

		// Verify LSP broken-parse produces ZERO spurious r09-hot-reload-signature-change for cyclic union alias
		lspSrc := strings.Join([]string{
			`type Node = { val: i32; next: Node } | null;`,
			`export function f(n: Node): i32 { return 1; }`,
		}, "\n")
		cleanLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": lspSrc},
		})
		if len(cleanLsp.Diagnostics) != 0 {
			t.Fatalf("expected 0 clean LSP diagnostics, got %+v", cleanLsp.Diagnostics)
		}
		brokenLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": lspSrc + "\nexport function broken( {"},
			PrevSignatures: cleanLsp.Signatures,
		})
		for _, d := range brokenLsp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected spurious hot-reload warning on cyclic union alias: %+v", d)
			}
		}
	})

	// 6. MEDIUM-1: Recursive @value / @component / @abi inline layout cycles rejected
	t.Run("recursive_value_component_inline_cycles_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
			code string
		}{
			{
				name: "direct_value_cycle",
				src:  `@value export class RecVal { x: i32 = 0; next!: RecVal; }`,
				code: "r01-value-nonvalue",
			},
			{
				name: "mutual_value_cycle",
				src:  `@value class A { b!: B; } @value class B { a!: A; } export function f(a: A): void {}`,
				code: "r01-value-nonvalue",
			},
			{
				name: "component_cycle",
				src:  `@component export class RecComp { next!: RecComp; }`,
				code: "r10-component-nonvalue",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/cyc.ts", Content: tc.src})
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

	// 7. MEDIUM-2: backpatchAndValidateSelfCalls checks call_indirect and prop_set (and for..of return inference)
	t.Run("recursive_self_call_backpatch_validates_call_indirect_and_prop_set", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "call_indirect_receives_bad_self_call",
				src: strings.Join([]string{
					`const take = (x: f64 | i8): void => {};`,
					`export function recBad(n: i32, arr: i32[]) {`,
					`  if (n > 0) { take(recBad(n - 1, arr)); }`,
					`  for (const x of arr) { return x; }`,
					`  return 1 as i8;`,
					`}`,
				}, "\n"),
			},
			{
				name: "prop_set_receives_bad_self_call",
				src: strings.Join([]string{
					`class Box { v: f64 | i8 = 1 as i8; }`,
					`export function recBad(n: i32, arr: i32[], b: Box) {`,
					`  if (n > 0) { b.v = recBad(n - 1, arr, b); }`,
					`  for (const x of arr) { return x; }`,
					`  return 1 as i8;`,
					`}`,
				}, "\n"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/recbad.ts", Content: tc.src})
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
}

func TestTsfgReview33AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: @system Query<[Read<C>]> enforces Readonly<C> in loopScope, iterTypes, rejects helper/cast/mutating-method writes,
	//    and rejects non-destructured `for (const row of q)` while allowing pure reads & read-only methods.
	t.Run("ecs_read_component_immutability_and_query_destructuring", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "read_comp_passed_to_mutating_helper",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; }`,
					`function mutPos(p: Pos): void { p.x = 1.0; }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { mutPos(p); } }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "read_comp_cast_to_mutable_comp",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { (p as Pos).x = 1.0; } }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "read_comp_calls_mutating_method",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; bump(): void { this.x += 1.0; } }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { p.bump(); } }`,
				}, "\n"),
				code: "r10-kernel-illegal-effect",
			},
			{
				name: "read_comp_calls_transitive_mutating_method",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; bump(): void { this.x += 1.0; } wrap(): void { this.bump(); } }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { p.wrap(); } }`,
				}, "\n"),
				code: "r10-kernel-illegal-effect",
			},
			{
				name: "read_comp_calls_this_escaping_method",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; selfMut(): Pos { return this; } }`,
					`@system export function s(q: Query<[Read<Pos>]>): void { for (const [p] of q) { p.selfMut().x = 1.0; } }`,
				}, "\n"),
				code: "r10-kernel-illegal-effect",
			},
			{
				name: "non_destructured_query_for_of_rejected",
				src: strings.Join([]string{
					`@component class Pos { x: f32 = 0.0; }`,
					`@system export function s(q: Query<[Write<Pos>]>): void { for (const row of q) { row[0].x = 1.0; } }`,
				}, "\n"),
				code: "r10-kernel-illegal-effect",
			},
		}
		for _, tc := range rejectCases {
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

		// Positive control: Readonly<Pos> pure method/helper succeed, Read<Pos> + Write<Vel> direct field access succeeds,
		// AND iterTypes emits ro:... for Read (while passing row binding `p` to a helper is rejected by S5 r10-query-row-escape).
		posSrc := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; getX(): f32 { return this.x; } }`,
			`@component class Vel { vx: f32 = 1.0; }`,
			`function readHelper(p: Readonly<Pos>): f32 { return p.getX(); }`,
			`export function readPos(p: Readonly<Pos>): f32 { return readHelper(p); }`,
			`@system export function step(q: Query<[Read<Pos>, Write<Vel>]>): void {`,
			`  for (const [p, v] of q) { v.vx += p.x; }`,
			`}`,
		}, "\n")
		posResp := compileHirTest(t, inputFile{Path: "/src/pos.ts", Content: posSrc})
		if posResp.Status != "ok" {
			t.Fatalf("expected pure Read<Pos> + Write<Vel> @system to pass, got %+v", posResp.Diagnostics)
		}
		stepFn := findHirFn(t, posResp.Program, "step")
		if len(stepFn.Body) == 0 || stepFn.Body[0].Kind != "ecs_for_query" {
			t.Fatalf("expected ecs_for_query body, got %+v", stepFn.Body)
		}
		its := stepFn.Body[0].IterTypes
		if len(its) != 2 || !strings.HasPrefix(its[0], "ro:") || strings.HasPrefix(its[1], "ro:") {
			t.Fatalf("expected iterTypes=[ro:Pos, Vel], got %+v", its)
		}
		escSrc := strings.Join([]string{
			`@component class Pos { x: f32 = 0.0; getX(): f32 { return this.x; } }`,
			`@component class Vel { vx: f32 = 1.0; }`,
			`function readHelper(p: Readonly<Pos>): f32 { return p.getX(); }`,
			`@system export function step(q: Query<[Read<Pos>, Write<Vel>]>): void {`,
			`  for (const [p, v] of q) { v.vx += readHelper(p); }`,
			`}`,
		}, "\n")
		escResp := compileHirTest(t, inputFile{Path: "/src/esc.ts", Content: escSrc})
		hasEsc := false
		for _, d := range escResp.Diagnostics {
			if d.Code == "r10-query-row-escape" {
				hasEsc = true
			}
		}
		if escResp.Status == "ok" || !hasEsc {
			t.Fatalf("expected r10-query-row-escape when passing query row binding to helper, got %+v", escResp.Diagnostics)
		}
	})

	// 2. HIGH-2: Self-referential Readonly<Class> resolves to one complete ro:... view AND preserves concrete Target + VtableSlot
	t.Run("self_referential_readonly_class_and_vtable_preservation", func(t *testing.T) {
		src := strings.Join([]string{
			`class Node {`,
			`  x: i8 = 1 as i8;`,
			`  next: Readonly<Node> | null = null;`,
			`  getX(): i8 { return this.x; }`,
			`}`,
			`export function f(n: Readonly<Node>): i8 {`,
			`  if (n.next !== null) { return n.next.getX(); }`,
			`  return 0 as i8;`,
			`}`,
			`export function rec(n: Readonly<Node>): i8 {`,
			`  if (n.next !== null) { return rec(n.next); }`,
			`  return n.getX();`,
			`}`,
			`class WithSetter {`,
			`  private _v: i8 = 1 as i8;`,
			`  set val(v: i8) { this._v = v; }`,
			`  getVal(): i8 { return this._v; }`,
			`}`,
			`export function callRO(r: Readonly<WithSetter>): i8 { return r.getVal(); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/ro.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected self-referential Readonly<Node> and Readonly<WithSetter> to compile, got %+v", resp.Diagnostics)
		}
		var wsGetValSlot int = -1
		var wsGetValTarget string
		for _, td := range resp.Program.Types {
			if td.Name == "WithSetter" {
				for _, m := range td.Methods {
					if m.Name == "getVal" && m.Kind == "method" {
						wsGetValSlot = m.VtableSlot
						wsGetValTarget = m.FunctionID
					}
				}
			}
		}
		if wsGetValSlot < 0 || wsGetValTarget == "" {
			t.Fatalf("failed to find WithSetter.getVal slot")
		}
		callRO := findHirFn(t, resp.Program, "callRO")
		if len(callRO.Body) != 1 || callRO.Body[0].Expr == nil || callRO.Body[0].Expr.Kind != "method_call" {
			t.Fatalf("expected method_call in callRO, got %+v", callRO.Body)
		}
		mc := callRO.Body[0].Expr
		if mc.Target != wsGetValTarget || mc.VtableSlot != wsGetValSlot {
			t.Fatalf("Readonly<WithSetter>.getVal scrambled dispatch: got target=%q slot=%d, want target=%q slot=%d",
				mc.Target, mc.VtableSlot, wsGetValTarget, wsGetValSlot)
		}

		// Verify mutating method on plain Readonly<Class> is also rejected
		mutROSrc := strings.Join([]string{
			`class Counter { n: i32 = 0; inc(): void { this.n += 1; } }`,
			`export function bad(c: Readonly<Counter>): void { c.inc(); }`,
		}, "\n")
		mutROResp := compileHirTest(t, inputFile{Path: "/src/mutro.ts", Content: mutROSrc})
		if mutROResp.Status == "ok" {
			t.Fatalf("expected mutating method call on Readonly<Counter> to fail")
		}
	})

	// 3. HIGH-3: Union `as MutClass` rejects readonly / getter-only arms alongside MutClass
	t.Run("union_as_mut_class_rejects_readonly_and_getter_arms", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"mut_or_readonly_class", `class A { x: i8 = 1 as i8; } export function f(u: A | Readonly<A>): A { return u as A; }`},
			{"mut_or_readonly_struct", `class A { x: i8 = 1 as i8; } export function f(u: A | { readonly x: i8 }): A { return u as A; }`},
			{"mut_or_readonly_iface", `interface RO { readonly x: i8; } class A implements RO { x: i8 = 1 as i8; } export function f(u: A | RO): A { return u as A; }`},
			{"mut_or_getter_only_class", `class MutClass { x: i8 = 1 as i8; } class OnlyGetterClass { get x(): i8 { return 1 as i8; } } export function f(u: MutClass | OnlyGetterClass): MutClass { return u as MutClass; }`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/u.ts", Content: tc.src})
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

	// 4. HIGH-4: Deep `as const` freezes nested objects inside unannotated ArrayLiteralExpression tuples
	t.Run("as_const_array_literal_freezes_nested_objects", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{"return_elem_mutable", `export function f(): { a: i8 } { const xs = [{ a: 1 as i8 }] as const; return xs[0]; }`},
			{"pass_elem_to_mut_param", `function mutate(o: { a: i8 }): void { o.a = 9 as i8; } export function f(): void { const xs = [{ a: 1 as i8 }] as const; mutate(xs[0]); }`},
			{"nested_2d_array_as_const", `function mut(o: { a: i8 }): void { o.a = 5 as i8; } export function f(): void { const m = [[{ a: 1 as i8 }]] as const; mut(m[0][0]); }`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/ac.ts", Content: tc.src})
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

	// 5. MEDIUM-1: Compound `string += scalar` succeeds and `backpatchAndValidateSelfCalls` respects `<<=` & `+=`
	t.Run("compound_string_plus_assign_and_shift_backpatch", func(t *testing.T) {
		src := strings.Join([]string{
			`export function strAdd(): string { let s: string = "a"; s += 1; return s; }`,
			`class Box { s: string = "a"; v: i8 = 1 as i8; }`,
			`export function addS(n: i32, b: Box, xs: string[]) {`,
			`  if (n > 0) { b.s += addS(n - 1, b, xs); xs[0] += addS(n - 1, b, xs); }`,
			`  return 1;`,
			`}`,
			`export function sh(n: i32, b: Box) {`,
			`  function getOne() { return 1; }`,
			`  if (n > 0) { b.v <<= sh(n - 1, b); }`,
			`  return getOne();`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/comp.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected string += scalar and shift self-call backpatch to succeed, got %+v", resp.Diagnostics)
		}
	})

	// 6. MEDIUM-2: Getter returning `this.cb` and global ternary closures propagate `throw` into Effects/DirectCalls
	t.Run("getter_this_field_and_global_ternary_closure_effects", func(t *testing.T) {
		src := strings.Join([]string{
			`interface IFoo { m(x: i32): i32; }`,
			`class C implements IFoo {`,
			`  cb: (x: i32) => i32 = (x: i32): i32 => { throw "boom"; };`,
			`  get m(): (x: i32) => i32 { return this.cb; }`,
			`}`,
			`export function mk(): IFoo { return new C(); }`,
			`export function callOnly(c: IFoo): i32 { return c.m(1); }`,
			`const flag: bool = true;`,
			`let gCb: (x: i32) => i32 = flag ? ((x: i32): i32 => x) : ((x: i32): i32 => { throw "boom"; });`,
			`export function callGlobal(): i32 { return gCb(1); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/eff.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected compile ok, got %+v", resp.Diagnostics)
		}
		callOnly := findHirFn(t, resp.Program, "callOnly")
		if !slices.Contains(callOnly.Effects, "throw") {
			t.Fatalf("expected callOnly to inherit throw via getter this.cb, got %+v", callOnly.Effects)
		}
		callGlobal := findHirFn(t, resp.Program, "callGlobal")
		if !slices.Contains(callGlobal.Effects, "throw") {
			t.Fatalf("expected callGlobal to inherit throw via ternary global closure, got %+v", callGlobal.Effects)
		}
	})

	// 7. LOW-1: Parenthesized & comma-wrapped eval/Function/Proxy rejected + LSP Readonly<Class> broken-parse parity
	t.Run("parenthesized_and_comma_eval_proxy_rejected_and_lsp_readonly_parity", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
			code string
		}{
			{"paren_eval", `declare function eval(x: string): unknown; export function f(): unknown { return (eval)("1"); }`, "r01-forbid-eval"},
			{"comma_eval", `declare function eval(x: string): unknown; export function f(): unknown { return (0, eval)("1"); }`, "r01-forbid-eval"},
			{"paren_new_proxy", `declare class Proxy { constructor(a: unknown, b: unknown); } export function f(): unknown { return new (Proxy)({}, {}); }`, "r01-forbid-proxy"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/ev.ts", Content: tc.src})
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

		// LSP Readonly<Class> broken-parse: unchanged stays silent, dropping Readonly warns!
		baseLsp := strings.Join([]string{
			`class Box { x: i8 = 1 as i8; }`,
			`export function f(b: Readonly<Box>): i8 { return b.x; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": baseLsp},
		})
		if len(clean.Diagnostics) != 0 {
			t.Fatalf("expected 0 clean diagnostics, got %+v", clean.Diagnostics)
		}
		brokenSame := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files:          map[string]string{"/src/main.ts": baseLsp + "\nexport function broken( {"},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range brokenSame.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged Readonly<Box>: %+v", d)
			}
		}
		brokenChanged := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/main.ts": strings.Join([]string{
				`class Box { x: i8 = 1 as i8; }`,
				`export function f(b: Box): i8 { return b.x; }`,
				`export function broken( {`,
			}, "\n")},
			PrevSignatures: clean.Signatures,
		})
		foundWarn := false
		for _, d := range brokenChanged.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("expected r09-hot-reload-signature-change when Readonly<Box> changed to Box, got %+v", brokenChanged.Diagnostics)
		}
	})
}
