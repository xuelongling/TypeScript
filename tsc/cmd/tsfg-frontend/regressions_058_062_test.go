// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 58-62).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview58AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1 & Low-5: lspNormalizeTypeTextDepth must NOT strip `ro:` prefix from unnamed `ro:[...]` params
	//    and must handle whitespace (newline/tab) after `readonly`.
	t.Run("lsp_ro_tuple_param_hot_reload_and_multiline_readonly", func(t *testing.T) {
		// False negative check: changing `a: readonly [i32, string]` -> `a: [i32, string]` MUST emit warning!
		changed := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro_p.ts",
			Files: map[string]string{
				"/src/ro_p.ts": `export function foo(a: [i32, string], b?: i32): readonly [i32, string] { return a; }`,
			},
			PrevSignatures: map[string]string{
				"foo": "(readonly [i32,string],i32|undefined)=>readonly [i32,string]",
			},
		})
		sawWarn := false
		for _, d := range changed.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" && strings.Contains(d.Message, "'foo'") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected r09-hot-reload-signature-change when readonly tuple param becomes mutable, got %+v", changed.Diagnostics)
		}
		// False positive check: unchanged callback signature with `ro:[i32,i32]` must NOT warn!
		unchanged := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro_cb.ts",
			Files: map[string]string{
				"/src/ro_cb.ts": `export function g(x: (r: readonly [i32, i32]) => void): void {}`,
			},
			PrevSignatures: map[string]string{
				"g": "(fn(ro:[i32,i32])->void)=>void",
			},
		})
		for _, d := range unchanged.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unchanged callback with ro tuple param: %+v", d)
			}
		}
		// Low-5: multiline `readonly\n  [i32, f32]` must normalize identically to `ro:[i32,f32]`
		multi := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro_ml.ts",
			Files: map[string]string{
				"/src/ro_ml.ts": "export function h(t: readonly\n  [i32, f32]): void {}",
			},
			PrevSignatures: map[string]string{
				"h": "(readonly\n  [i32, f32])=>void",
			},
		})
		for _, d := range multi.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on multiline readonly tuple: %+v", d)
			}
		}
	})

	// 2. High-2: Custom mapped types over tuples preserve/apply `ro:` immutability (including empty `[]`)
	t.Run("mapped_types_over_tuples_preserve_readonly", func(t *testing.T) {
		src := strings.Join([]string{
			`type MyRO<T> = { readonly [K in keyof T]: T[K] };`,
			`type MyId<T> = { [K in keyof T]: T[K] };`,
			`type MyMut<T> = { -readonly [K in keyof T]: T[K] };`,
			`export function take(x: MyRO<[i32, f32]>, y: MyId<readonly [i32, f32]>, z: MyMut<readonly [i32, f32]>): MyRO<[i32, f32]> {`,
			`  const e: MyRO<[]> = [];`,
			`  return x;`,
			`}`,
		}, "\n")
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/map_tup.ts",
			Files:    []inputFile{{Path: "/src/map_tup.ts", Content: src}},
		})
		if hirResp.Status != "ok" || hirResp.Program == nil {
			t.Fatalf("expected mapped tuple types to compile ok, got %+v", hirResp.Diagnostics)
		}
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/map_tup.ts",
			Files: map[string]string{"/src/map_tup.ts": src},
		})
		wantSig := "(readonly [i32,f32],readonly [i32,f32],[i32,f32])=>readonly [i32,f32]"
		if got := lspResp.Signatures["take"]; got != wantSig {
			t.Fatalf("expected take signature %q, got %q", wantSig, got)
		}
		// Verify `e: MyRO<[]>` has HIR type `ro:[]`
		foundEmptyRO := false
		for _, fn := range hirResp.Program.Functions {
			if fn.Name == "take" {
				for _, st := range fn.Body {
					if st.Kind == "var" && st.Name == "e" && st.Type == "ro:[]" {
						foundEmptyRO = true
					}
				}
			}
		}
		if !foundEmptyRO {
			t.Fatalf("expected local e: MyRO<[]> to lower with HIR type 'ro:[]'")
		}
	})

	// 3. Medium-3: `as const` deep readonly inference in HIR and LSP hover (tuples, objects, empty `[] as const`)
	t.Run("as_const_deep_readonly_hir_and_lsp_hover", func(t *testing.T) {
		src := strings.Join([]string{
			`export function retConst() { return [1 as i32, "a"] as const; }`,
			`export function demo(cond: bool): void {`,
			`  const t = [1 as i32, "a"] as const;`,
			`  const rt = cond ? t : undefined;`,
			`  const objConst = { a: [1 as i8, 2 as i8] } as const;`,
			`  const retC = () => [1 as i8, 2 as i8] as const;`,
			`  const emptyC = [] as const;`,
			`  const x = retConst();`,
			`  if (rt !== undefined && objConst.a[0] === (1 as i8) && retC()[0] === (1 as i8) && emptyC.length === (0 as u32) && x[0] === 1) return;`,
			`}`,
		}, "\n")
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ac.ts",
			Files:    []inputFile{{Path: "/src/ac.ts", Content: src}},
		})
		if hirResp.Status != "ok" || hirResp.Program == nil {
			t.Fatalf("expected as const file to compile ok, got %+v", hirResp.Diagnostics)
		}
		foundEmptyC := false
		for _, fn := range hirResp.Program.Functions {
			if fn.Name == "demo" {
				for _, st := range fn.Body {
					if st.Kind == "var" && st.Name == "emptyC" && st.Type == "ro:[]" {
						foundEmptyC = true
					}
				}
			}
		}
		if !foundEmptyC {
			t.Fatalf("expected emptyC = [] as const to have HIR type 'ro:[]'")
		}
		for _, tc := range []struct {
			name string
			line int
			col  int
			want string
		}{
			{"retConst", 0, 17, "() => readonly [i32, string]"},
			{"t", 2, 8, "readonly [i32, string]"},
			{"rt", 3, 8, "readonly [i32, string] | undefined"},
			{"objConst", 4, 8, "readonly a: readonly [i8, i8]"},
			{"retC", 5, 8, "() => readonly [i8, i8]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "hover", File: "/src/ac.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"/src/ac.ts": src},
				})
				if hov.Hover == nil || !strings.Contains(hov.Hover.Contents, tc.want) {
					t.Fatalf("hover %s: expected %q, got %+v", tc.name, tc.want, hov.Hover)
				}
			})
		}
	})

	// 4. Medium-4: @gpu_kernel accepts parenthesized options literal `({ workgroupSize: 64 })` and `<u8>64`,
	//    while still enforcing range and chained-cast checks on `<u8>300` and `<u8>(64 as i32)`.
	t.Run("gpu_kernel_parenthesized_options_and_angle_bracket_casts", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok_gpu.ts",
			Files: []inputFile{{Path: "/src/ok_gpu.ts", Content: `
@gpu_kernel(({ workgroupSize: 64 }))
export function k1(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }
@gpu_kernel({ workgroupSize: <u8>64 })
export function k2(out: StorageBuffer<f32>): void { out[0] = 2.0 as f32; }`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected parenthesized options and <u8>64 to compile cleanly, got %+v", okResp.Diagnostics)
		}
		badRange := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_gpu_r.ts",
			Files: []inputFile{{Path: "/src/bad_gpu_r.ts", Content: `
@gpu_kernel({ workgroupSize: <u8>300 })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if badRange.Status == "ok" || !hasDiagCode(badRange.Diagnostics, "r01-d-integer-range") {
			t.Fatalf("expected r01-d-integer-range on <u8>300, got %+v", badRange.Diagnostics)
		}
		badChain := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_gpu_c.ts",
			Files: []inputFile{{Path: "/src/bad_gpu_c.ts", Content: `
@gpu_kernel({ workgroupSize: <u8>(64 as i32) })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if badChain.Status == "ok" || !hasDiagCode(badChain.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type on <u8>(64 as i32), got %+v", badChain.Diagnostics)
		}
	})
}

func TestTsfgReview59AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Empty tuples `[]` / `ro:[]` lower as stack tuple_lit (zero alloc, allowed in @gpu_kernel)
	//    and enforce `ro:[]` -> `[]` immutability stripping checks (including `([]) as const`).
	t.Run("empty_tuples_zero_alloc_and_readonly_immutability", func(t *testing.T) {
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/empty_ok.ts",
			Files: []inputFile{{Path: "/src/empty_ok.ts", Content: `
type MyRO<T> = { readonly [K in keyof T]: T[K] };
export function f(): u32 {
  const e1: MyRO<[]> = [];
  const e2: readonly [] = [];
  const e3: [] = [];
  const e4 = ([]) as const;
  return e1.length + e2.length + e3.length + e4.length;
}
@gpu_kernel
export function k(out: StorageBuffer<f32>): void {
  const e: readonly [] = [];
  out[0] = toF32(checked_i32_from_u32(e.length));
}`}},
		})
		if okResp.Status != "ok" || okResp.Program == nil {
			t.Fatalf("expected empty tuples (including in @gpu_kernel) to compile ok, got %+v", okResp.Diagnostics)
		}
		for _, fn := range okResp.Program.Functions {
			if fn.Name == "f" {
				for _, eff := range fn.Effects {
					if eff == "alloc" {
						t.Fatalf("expected zero alloc effect for empty tuples in f, got effects=%+v", fn.Effects)
					}
				}
				for _, st := range fn.Body {
					if st.Kind == "var" && (st.Name == "e1" || st.Name == "e2" || st.Name == "e3" || st.Name == "e4") {
						if st.Expr == nil || st.Expr.Kind != "tuple_lit" {
							t.Fatalf("expected %s expr to be tuple_lit, got %+v", st.Name, st.Expr)
						}
					}
				}
			}
		}
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "strip_empty_in_obj_cast",
				src:  `export function stripEmpty(): [] { const obj = { t: ([] as const) } as { t: [] }; return obj.t; }`,
			},
			{
				name: "strip_empty_in_union_cast",
				src:  `export function stripUnion(): [] | [i8] { const u: ([] | [i8]) = ([] as const) as ([] | [i8]); return u; }`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad_empty.ts",
					Files:    []inputFile{{Path: "/src/bad_empty.ts", Content: tc.src}},
				})
				if bad.Status == "ok" || !hasDiagCode(bad.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, bad.Status, bad.Diagnostics)
				}
			})
		}
	})

	// 2. High-2 & Low-7: Partial<T> and Required<T> preserve fixed-width scalars and `ro:` on tuples & arrays,
	//    and mapped-type tuple keys match string-literal indices (`"0"`).
	t.Run("partial_and_required_preserve_scalars_on_tuples_and_arrays", func(t *testing.T) {
		src := strings.Join([]string{
			`export function f(p: Partial<i8[]>, r: Required<readonly [i8?, f32?]>, pt: Partial<[i8, f32]>, ro: Readonly<[]>): void {`,
			`  const a = p[0];`,
			`  const b = r[0];`,
			`  const c = pt[1];`,
			`  if (a !== undefined && a === (1 as i8) && b !== (0 as i8) && c !== undefined && c === (1.5 as f32) && ro.length === (0 as u32)) return;`,
			`}`,
		}, "\n")
		hirResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/pr.ts",
			Files:    []inputFile{{Path: "/src/pr.ts", Content: src}},
		})
		if hirResp.Status != "ok" || hirResp.Program == nil {
			t.Fatalf("expected Partial/Required on arrays & tuples to preserve fixed-width scalars, got %+v", hirResp.Diagnostics)
		}
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/pr.ts",
			Files: map[string]string{"/src/pr.ts": src},
		})
		wantSig := "(Array<i8|undefined>,readonly [i8,f32],[i8|undefined,f32|undefined],readonly [])=>void"
		if got := lspResp.Signatures["f"]; got != wantSig {
			t.Fatalf("expected f signature %q, got %q", wantSig, got)
		}
	})

	// 3. Medium-3: Callback / method parameter names matching internal prefixes (`type`, `ro`, `alias`)
	//    must normalize identically between HIR and AST fallback (zero false hot-reload warnings).
	t.Run("lsp_user_param_names_type_and_ro_no_prefix_collision", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function sub1(cb: (type: i32) => void): void {}`,
			`export function sub2(cb: (type: number) => void): void {}`,
			`export function sub3(cb: (ro: bool) => void): void {}`,
			`export function sub4(o: { emit(type: i32): void }): void {}`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/pn.ts",
			Files: map[string]string{"/src/pn.ts": v1},
		})
		if clean.Status != "ok" || len(clean.Diagnostics) != 0 {
			t.Fatalf("expected clean pn.ts ok, got %+v", clean)
		}
		vBroken := strings.Join([]string{
			`export function sub1(cb: (type: i32) => void): void `,
			`export function sub2(cb: (type: number) => void): void `,
			`export function sub3(cb: (ro: bool) => void): void `,
			`export function sub4(o: { emit(type: i32): void }): void `,
		}, "\n")
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/pn.ts",
			Files:          map[string]string{"/src/pn.ts": vBroken},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on param named 'type'/'ro': %+v", d)
			}
		}
	})

	// 4. Medium-4: Inline object call signatures `{ (x: i32): i8 }` and getters/setters
	//    normalize identically between HIR and AST fallback.
	t.Run("lsp_inline_object_call_sig_and_accessors_parity", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function callSigFn(c: { (x: i32): i8 }): i8 { return c(1); }`,
			`export function fGetter(o: { get x(): i8 }): i8 { return o.x; }`,
			`export function fSet(o: { set x(v: i8); get x(): i8 }): i8 { return o.x; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/acc.ts",
			Files: map[string]string{"/src/acc.ts": v1},
		})
		if clean.Status != "ok" || len(clean.Diagnostics) != 0 {
			t.Fatalf("expected clean acc.ts ok, got %+v", clean)
		}
		want := map[string]string{
			"callSigFn": "({(i32):i8})=>i8",
			"fGetter":   "({readonly x:i8})=>i8",
			"fSet":      "({x:i8})=>i8",
		}
		for k, w := range want {
			if got := clean.Signatures[k]; got != w {
				t.Fatalf("signature %q: expected %q, got %q", k, w, got)
			}
		}
		vBroken := strings.Join([]string{
			`export function callSigFn(c: { (x: i32): i8 }): i8 `,
			`export function fGetter(o: { get x(): i8 }): i8 `,
			`export function fSet(o: { set x(v: i8); get x(): i8 }): i8 `,
		}, "\n")
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/acc.ts",
			Files:          map[string]string{"/src/acc.ts": vBroken},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on inline call_sig/getter/setter: %+v", d)
			}
		}
	})
}

func TestTsfgReview60AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	// 1. High-1: Span borrow UAF in elem_get / opt_elem / elem_set and array spread (direct + interprocedural).
	t.Run("span_elem_index_rhs_uaf_and_array_spread_borrows", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "elem_get_local_span_mutated_in_index",
				src: `export function uaf1(arr: i32[]): i32 {
  const s = readSpan(arr, 0 as u32, 2 as u32);
  return s[(arr.push(99), 0)];
}`,
			},
			{
				name: "elem_get_inline_read_span_mutated_in_index",
				src: `export function uaf2(arr: i32[]): i32 {
  return readSpan(arr, 0 as u32, 2 as u32)[(arr.push(99), 0)];
}`,
			},
			{
				name: "elem_set_inline_mut_span_mutated_in_rhs",
				src: `export function uaf3(arr: i32[]): void {
  mutSpan(arr, 0 as u32, 2 as u32)[0] = (arr.push(99), 5);
}`,
			},
			{
				name: "elem_set_local_mut_span_mutated_in_index",
				src: `export function uaf4(arr: i32[]): void {
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  s[(arr.push(99), 0)] = 5;
}`,
			},
			{
				name: "direct_array_spread_under_mut_span",
				src: `export function uaf5_spread(arr: i32[]): i32[] {
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  const copy = [...arr];
  s[0] = 1;
  return copy;
}`,
			},
			{
				name: "interproc_array_spread_under_mut_span",
				src: `function cloneArr(a: i32[]): i32[] { return [...a]; }
export function uaf6_interproc_spread(arr: i32[]): i32[] {
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  const c = cloneArr(arr);
  s[0] = 1;
  return c;
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/uaf.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
				}
			})
		}

		// Valid cases: ReadSpan + spread is read-only; self-reborrow in elem_set index/RHS is valid.
		goodSrc := strings.Join([]string{
			`function readIdx(s: ReadSpan<i32>): i32 { return s[0]; }`,
			`export function okReadSpread(arr: i32[]): i32 {`,
			`  const s = readSpan(arr, 0 as u32, 2 as u32);`,
			`  const copy = [...arr];`,
			`  return s[0] + copy[0];`,
			`}`,
			`export function okSelfReborrowIdx(arr: i32[]): void {`,
			`  const s = mutSpan(arr, 0 as u32, 2 as u32);`,
			`  s[readIdx(s)] = s[1];`,
			`}`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/ok_span.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected valid ReadSpan spread & self-reborrow ok, got %+v", good.Diagnostics)
		}
	})

	// 2. High-2: Required<T> / Partial<T> / mapped -? / +? preserve non-optional | undefined and methods.
	t.Run("required_partial_nonopt_undefined_and_methods", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`type MyReq<T> = { [K in keyof T]-?: T[K] };`,
			`type MyPartial<T> = { [K in keyof T]?: T[K] };`,
			`class Foo {`,
			`  a: i8 = 1 as i8;`,
			`  m(): i8 { return this.a; }`,
			`}`,
			`export function reqKeepUndef(r: Required<{ a: i8 | undefined; b?: f32 }>): f32 {`,
			`  const v: i8 | undefined = r.a;`,
			`  return v !== undefined ? toF32(v) : r.b;`,
			`}`,
			`export function reqTuple(t: Required<[i8 | undefined, f32?]>): f32 {`,
			`  const x: i8 | undefined = t[0];`,
			`  const y: f32 = t[1];`,
			`  return x !== undefined ? y : 0.0 as f32;`,
			`}`,
			`export function myReqTuple(t: MyReq<[i8 | undefined, f32?]>, t2: MyReq<[i8 | undefined, f32 | undefined]>): f32 {`,
			`  const y: f32 = t[1];`,
			`  const z: f32 | undefined = t2[1];`,
			`  return z !== undefined ? y + z : y;`,
			`}`,
			`export function partMeth(p: Partial<{ a: i8; m(): i8 }>): i8 {`,
			`  if (p.m !== undefined) { return p.m(); }`,
			`  return 0 as i8;`,
			`}`,
			`export function partClass(p: Partial<Foo>): i8 {`,
			`  if (p.m !== undefined) { return p.m(); }`,
			`  return 0 as i8;`,
			`}`,
			`export function myPartMeth(p: MyPartial<{ a: i8; m(): i8 }>): i8 {`,
			`  if (p.m !== undefined) { return p.m(); }`,
			`  return 0 as i8;`,
			`}`,
			`export function partLit(): Partial<{ a: i8; m(): i8 }> {`,
			`  return { a: 1 as i8 };`,
			`}`,
			`export function reqKeepMethod(r: Required<Foo>): i8 {`,
			`  return r.m();`,
			`}`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/req_part.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected Required/Partial valid cases ok, got %+v", good.Diagnostics)
		}

		// Verify LSP signature preserves `i8|undefined` on non-optional Required field and `fn()->i8|undefined` on Partial method.
		lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/req_part.ts",
			Files: map[string]string{"/src/req_part.ts": goodSrc},
		})
		if lspResp.Status != "ok" {
			t.Fatalf("expected LSP ok, got %+v", lspResp)
		}
		if got := lspResp.Signatures["reqKeepUndef"]; got != "({a:i8|undefined;b:f32})=>f32" {
			t.Fatalf("expected reqKeepUndef sig ({a:i8|undefined;b:f32})=>f32, got %q", got)
		}
		if got := lspResp.Signatures["reqTuple"]; got != "([i8|undefined,f32])=>f32" {
			t.Fatalf("expected reqTuple sig ([i8|undefined,f32])=>f32, got %q", got)
		}
		if got := lspResp.Signatures["partMeth"]; got != "({a?:i8|undefined;m?():i8})=>i8" {
			t.Fatalf("expected partMeth sig ({a?:i8|undefined;m?():i8})=>i8, got %q", got)
		}

		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "required_nonopt_undef_assign_to_i8",
				src:  `export function bad(r: Required<{ a: i8 | undefined }>): i8 { return r.a; }`,
			},
			{
				name: "myreq_nonopt_undef_assign_to_i8",
				src: `type MyReq<T> = { [K in keyof T]-?: T[K] };
export function bad(r: MyReq<{ a: i8 | undefined }>): i8 { return r.a; }`,
			},
			{
				name: "required_tuple_nonopt_slot_assign_to_i8",
				src:  `export function bad(t: Required<[i8 | undefined, f32?]>): i8 { return t[0]; }`,
			},
			{
				name: "partial_method_wrong_return_scalar",
				src:  `export function bad(): Partial<{ a: i8; m(): i8 }> { return { m: (): f64 => 2.0 }; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad_rp.ts", Content: tc.src})
				if resp.Status != "error" {
					t.Fatalf("expected error for %s, got ok", tc.name)
				}
			})
		}
	})

	// 3. High-3: Empty tuple `[]` / `ro:[]` union contextual lowering, `unknown = ([] as const)` in @gpu_kernel,
	//    `.length` scalar checking, and conditional rest `(...a: []) => infer R`.
	t.Run("empty_tuple_union_gpu_const_length_and_conditional_rest", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`type ZeroArgRet<T> = T extends (...a: []) => infer R ? R : i8;`,
			`export function unionEmptyTuple(): ([] | i8[]) { return []; }`,
			`export function unknownConstEmpty(): unknown { return ([] as const); }`,
			`export function zeroArgMismatch(x: ZeroArgRet<(a: i32) => f32>): i8 { return x; }`,
			`export function zeroArgMatch(x: ZeroArgRet<() => f32>): f32 { return x; }`,
			`@gpu_kernel({ workgroupSize: 64 })`,
			`export function k(out: StorageBuffer<f32>): void {`,
			`  const a: ([] | [i8, i8]) = [];`,
			`  const b: unknown = ([] as const);`,
			`  if (a.length === (0 as u32) && b !== null) {`,
			`    out[0] = 1.0 as f32;`,
			`  }`,
			`}`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/empty_tup.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected empty tuple valid cases ok, got %+v", good.Diagnostics)
		}
		for _, fn := range good.Program.Functions {
			if fn.Name == "unknownConstEmpty" || fn.Name == "unionEmptyTuple" {
				for _, eff := range fn.Effects {
					if eff == "alloc" {
						t.Fatalf("expected zero alloc effect on %s, got effects=%v", fn.Name, fn.Effects)
					}
				}
			}
		}

		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "empty_tuple_length_to_f64_rejected",
				src:  `export function f(t: []): { length: f64 } { return t; }`,
			},
			{
				name: "empty_tuple_length_to_i8_rejected",
				src:  `export function g(t: []): { length: i8 } { return t; }`,
			},
			{
				name: "zero_arg_ret_rejects_one_arg_fn_as_f32",
				src: `type ZeroArgRet<T> = T extends (...a: []) => infer R ? R : i8;
export function bad(x: ZeroArgRet<(a: i32) => f32>): f32 { return x; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad_et.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. Medium-1: Unspaced param names `ro:`, `type:`, `alias:` in TS source signatures never cause false hot-reload warnings.
	t.Run("lsp_unspaced_param_names_no_false_hot_reload_warning", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function p1(cb: (ro:[i32,string]) => void): void {}`,
			`export function p2(cb: (type:{a:i32}) => void): void {}`,
			`export function p3(cb: (alias:{a:i32}) => void): void {}`,
			`export function p4(o: { emit(type:{a:i32}): void }): void {}`,
			`export function p5(c: { (ro:[i32,string]): i8 }): i8 { return 1 as i8; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/p.ts",
			Files: map[string]string{"/src/p.ts": v1},
		})
		if clean.Status != "ok" || len(clean.Diagnostics) != 0 {
			t.Fatalf("expected clean p.ts ok, got %+v", clean)
		}
		vBroken := v1 + "\nexport function broken("
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/p.ts",
			Files:          map[string]string{"/src/p.ts": vBroken},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on unspaced param names: %+v", d)
			}
		}
	})

	// 5. Medium-2: Destructuring `as const` / `<const>` preserves readonly tuples/objects and fixed-width scalars in hover.
	t.Run("lsp_destructuring_as_const_hover", func(t *testing.T) {
		src := strings.Join([]string{
			`export function f(): i8 {`,
			`  const [a] = [[1 as i8, 2 as i8]] as const;`,
			`  const { x, o } = { x: [1 as i8, 2 as i8], o: { k: 3 as i8 } } as const;`,
			`  const { x: y } = <const>{ x: [1 as i8, 2 as i8] };`,
			`  const { obj } = { obj: { k: 4 as i8 } };`,
			`  return a[0] + x[0] + o.k + y[0] + obj.k;`,
			`}`,
		}, "\n")
		checkHover := func(line, col int, want string) {
			t.Helper()
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/dc.ts",
				Files: map[string]string{"/src/dc.ts": src},
				Line:  line, Character: col,
			})
			if resp.Status != "ok" || resp.Hover == nil {
				t.Fatalf("hover (%d,%d) failed: %+v", line, col, resp)
			}
			if !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("hover (%d,%d): expected %q in %q", line, col, want, resp.Hover.Contents)
			}
		}
		checkHover(1, 9, "readonly [i8, i8]")
		checkHover(2, 10, "readonly [i8, i8]")
		checkHover(2, 13, "{ readonly k: i8 }")
		checkHover(3, 13, "readonly [i8, i8]")
		checkHover(4, 10, "{ k: i8 }")
	})

	// 6. Medium-3: Reject `void` in `+` string coercion and template literal interpolation.
	t.Run("reject_void_in_string_concat_and_template", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "void_plus_string",
				src:  `export function f(): string { const v = ((): void => {})(); return v + ""; }`,
			},
			{
				name: "string_plus_void",
				src:  `export function f(): string { const v = ((): void => {})(); return "" + v; }`,
			},
			{
				name: "template_void",
				src:  "export function f(): string { const v = ((): void => {})(); return `${v}`; }",
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/void_str.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})
}

func TestTsfgReview61AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1 & Critical-2: Direct-var receiver reassignment UAF/overlap in elem_set/elem_get/opt_elem,
	//    and Array.prototype.concat direct + interprocedural borrow checks.
	t.Run("span_receiver_reassign_uaf_and_array_concat_borrows", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "elem_set_reassign_receiver_uaf",
				src: `function pushArr(a: i32[]): void { a.push(99); }
export function uafWrite(arr1: i32[], arr2: i32[]): void {
  let s = mutSpan(arr1, 0 as u32, 2 as u32);
  s[0] = (s = (pushArr(arr1), mutSpan(arr2, 0 as u32, 2 as u32)), 42);
}`,
			},
			{
				name: "elem_get_reassign_receiver_uaf",
				src: `function pushArr(a: i32[]): void { a.push(99); }
export function uafRead(arr1: i32[], arr2: i32[]): i32 {
  let s = mutSpan(arr1, 0 as u32, 2 as u32);
  return s[(s = (pushArr(arr1), mutSpan(arr2, 0 as u32, 2 as u32)), 0)];
}`,
			},
			{
				name: "opt_elem_reassign_receiver_uaf",
				src: `function pushArr(a: i32[]): void { a.push(99); }
export function uafOpt(arr1: i32[], arr2: i32[], cond: bool): i32 | undefined {
  let s: Span<i32> | undefined = cond ? mutSpan(arr1, 0 as u32, 2 as u32) : undefined;
  return s?.[(s = (pushArr(arr1), mutSpan(arr2, 0 as u32, 2 as u32)), 0)];
}`,
			},
			{
				name: "elem_get_reassign_receiver_alias_overlap",
				src: `export function aliasOverlap(arr1: i32[]): i32 {
  let s = mutSpan(arr1, 0 as u32, 2 as u32);
  return s[(s = mutSpan(arr1, 0 as u32, 2 as u32), 0)];
}`,
			},
			{
				name: "direct_concat_arg_under_mut_span",
				src: `export function directConcat(arr: i32[]): i32[] {
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  const c = ([] as i32[]).concat(arr);
  s[0] = 1;
  return c;
}`,
			},
			{
				name: "interproc_concat_arg_under_mut_span",
				src: `function cloneTail(a: i32[]): i32[] { return ([] as i32[]).concat(a); }
export function interprocConcat(arr: i32[]): i32[] {
  const s = mutSpan(arr, 0 as u32, 2 as u32);
  const c = cloneTail(arr);
  s[0] = 1;
  return c;
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/c12.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Valid: ReadSpan + concat is read-only.
		goodSrc := `export function okReadConcat(arr: i32[]): i32 {
  const s = readSpan(arr, 0 as u32, 2 as u32);
  const c = ([] as i32[]).concat(arr);
  return s[0] + c[0];
}`
		good := compileHirTest(t, inputFile{Path: "/src/ok_concat.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected ReadSpan + concat ok, got %+v", good.Diagnostics)
		}
	})

	// 2. High-3: Setter-before-getter declaration order in interfaces and classes under mapped types.
	t.Run("setter_before_getter_in_mapped_types", func(t *testing.T) {
		src := strings.Join([]string{
			`interface GS { set val(v: i8); get val(): i8; }`,
			`class GSC {`,
			`  private x: i8 = 1 as i8;`,
			`  set val(v: i8) { this.x = v; }`,
			`  get val(): i8 { return this.x; }`,
			`}`,
			`type MyRO<T> = { readonly [K in keyof T]: T[K] };`,
			`type MyReq<T> = { [K in keyof T]-?: T[K] };`,
			`export function readIfaceRO(g: MyRO<GS>): i8 { return g.val; }`,
			`export function readClassRO(g: MyRO<GSC>): i8 { return g.val; }`,
			`export function rwIfaceReq(g: MyReq<GS>): i8 { g.val = 2 as i8; return g.val; }`,
			`export function rwClassReq(g: MyReq<GSC>): i8 { g.val = 3 as i8; return g.val; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/gs.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected setter-before-getter mapped types ok, got %+v", resp.Diagnostics)
		}
	})

	// 3. High-4: Optional method slots in interfaces, Partial<T>, Required<T>, and mapped +?: preserve bound `this`
	//    while enforcing r01-unsupported-method-tearoff on detached reads.
	t.Run("optional_method_slots_and_tearoff_enforcement", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`interface M { m?(): i8; r(): i8; }`,
			`class Impl implements Required<M> {`,
			`  v: i8 = 7 as i8;`,
			`  m(): i8 { return this.v; }`,
			`  r(): i8 { return this.v; }`,
			`}`,
			`export function callPartialOpt(): i8 {`,
			`  const p: Partial<M> = new Impl();`,
			`  return p.m?.() ?? (0 as i8);`,
			`}`,
			`export function callRequired(): i8 {`,
			`  const q: Required<M> = new Impl();`,
			`  return q.m() + q.r();`,
			`}`,
			`export function guardPartial(p: Partial<M>): i8 {`,
			`  if (p.m !== undefined) { return p.m(); }`,
			`  return 0 as i8;`,
			`}`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/optm.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected optional method slots valid cases ok, got %+v", good.Diagnostics)
		}

		badTearoffs := []struct {
			name string
			src  string
		}{
			{
				name: "partial_method_tearoff",
				src: `interface M { m?(): i8; r(): i8; }
export function bad(p: Partial<M>): void {
  const fn1 = p.r;
  if (fn1 !== undefined) { fn1(); }
}`,
			},
			{
				name: "required_opt_method_tearoff",
				src: `interface M { m?(): i8; r(): i8; }
export function bad(q: Required<M>): i8 {
  const fn2 = q.m;
  return fn2();
}`,
			},
			{
				name: "opt_method_or_fallback_tearoff",
				src: `interface M { m?(): i8; }
export function bad(p: M, fb: () => i8): i8 {
  const fn = p.m || fb;
  return fn();
}`,
			},
		}
		for _, tc := range badTearoffs {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/tearoff.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-unsupported-method-tearoff") {
					t.Fatalf("expected r01-unsupported-method-tearoff for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. High-5: Required<OrNull<Tuple>> and mapped -? over tuple union preserve non-optional | undefined while clearing ? slots.
	t.Run("required_generic_union_alias_and_mapped_tuple_union", func(t *testing.T) {
		src := strings.Join([]string{
			`type OrNull<T> = T | null;`,
			`type MyReq<T> = { [K in keyof T]-?: T[K] };`,
			`export function f(a: Required<OrNull<[i8 | undefined, f32?]>>, b: MyReq<[i8 | undefined, f32?] | null>): f32 {`,
			`  let acc: f32 = 0.0 as f32;`,
			`  if (a !== null) {`,
			`    const x: i8 | undefined = a[0];`,
			`    const y: f32 = a[1];`,
			`    acc = acc + (x !== undefined ? y : (0.0 as f32));`,
			`  }`,
			`  if (b !== null) {`,
			`    const y2: f32 = b[1];`,
			`    acc = acc + y2;`,
			`  }`,
			`  return acc;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/req_u.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Required<OrNull<Tuple>> and MyReq<Tuple|null> ok, got %+v", resp.Diagnostics)
		}
		for _, fn := range resp.Program.Functions {
			if fn.Name == "f" {
				if fn.Params[0].Type != "[i8|undefined,f32]|null" {
					t.Fatalf("expected param a type [i8|undefined,f32]|null, got %q", fn.Params[0].Type)
				}
				if fn.Params[1].Type != "[i8|undefined,f32]|null" {
					t.Fatalf("expected param b type [i8|undefined,f32]|null, got %q", fn.Params[1].Type)
				}
			}
		}
	})

	// 5. High-6 & High-7: Mixed `[i8] | i8[]` contextual lowering and `([] | [i8])[0]` element indexing.
	t.Run("mixed_tuple_array_union_and_empty_tuple_index", func(t *testing.T) {
		src := strings.Join([]string{
			`export function f1(): [i8] | i8[] {`,
			`  let x: [i8] | i8[] = [1];`,
			`  return x;`,
			`}`,
			`export function f2(t: [] | [i8]): i8 | undefined {`,
			`  return t[0];`,
			`}`,
			`export function f3(): [i8, string] | f32[] {`,
			`  const x: [i8, string] | f32[] = [1, "a"];`,
			`  return x;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/mix_tu.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected mixed tuple+array union & empty-tuple index ok, got %+v", resp.Diagnostics)
		}
	})

	// 6. High-8: Conditional function excess required params rejected & optional tuple prefix in `[unknown?, ...infer R]`.
	t.Run("conditional_fn_arity_and_optional_tuple_prefix", func(t *testing.T) {
		src := strings.Join([]string{
			`type ZeroArgRet<T> = T extends () => infer R ? R : never;`,
			`type OneArgRet<T> = T extends (a: i32) => infer R ? R : never;`,
			`type Tail<T extends readonly unknown[]> = T extends readonly [unknown?, ...infer R] ? R : never;`,
			`export function fZeroBad(b: ZeroArgRet<(x: i32) => f32>): never { return b; }`,
			`export function fZeroOpt(b: ZeroArgRet<(x?: i32) => f32>): f32 { return b; }`,
			`export function fZeroUndefReq(b: ZeroArgRet<(x: i32 | undefined) => f32>): never { return b; }`,
			`export function fOneBad(b: OneArgRet<(a: i32, b: string) => f32>): never { return b; }`,
			`export function fOneFewer(b: OneArgRet<() => f32>): f32 { return b; }`,
			`export function fTailEmpty(t: Tail<[]>): unknown[] { return t; }`,
			`export function fTailOne(t: Tail<[i8]>): [] { return t; }`,
			`export function fTailPair(t: Tail<[i8, f32]>): [f32] { return t; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/cond_fn_tup.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected conditional fn arity & Tail<[]> ok, got %+v", resp.Diagnostics)
		}
	})

	// 7. Medium-9: Nested destructuring `as const` / `<const>` hover preserves fixed-width scalars.
	t.Run("lsp_nested_destructuring_as_const_hover", func(t *testing.T) {
		src := strings.Join([]string{
			`export function f(): i64 {`,
			`  const [[n1], { n2 }] = [[5 as i16], { n2: 6 as i64 }] as const;`,
			`  const [{ a: [b] }] = [{ a: [[1 as i8, 2 as i8]] }] as const;`,
			`  return toI64(n1) + n2 + toI64(b[0]);`,
			`}`,
		}, "\n")
		checkHover := func(line, col int, want string) {
			t.Helper()
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/nested_dc.ts",
				Files: map[string]string{"/src/nested_dc.ts": src},
				Line:  line, Character: col,
			})
			if resp.Status != "ok" || resp.Hover == nil {
				t.Fatalf("hover (%d,%d) failed: %+v", line, col, resp)
			}
			if !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("hover (%d,%d): expected %q in %q", line, col, want, resp.Hover.Contents)
			}
		}
		checkHover(1, 10, "i16")
		checkHover(1, 17, "i64")
		checkHover(2, 15, "readonly [i8, i8]")
	})
}

func TestTsfgReview62AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: Function-union properties/getters must validate every callable arm against method slots (both M and Partial<M>).
	t.Run("function_union_property_against_method_slot_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "required_method_fn_union_bad_arm",
				src: `interface M { m(): i8; }
export function f(cond: bool): M {
  const bad = { m: cond ? (): i8 => 1 as i8 : (): f32 => 2.0 as f32 };
  return bad;
}`,
			},
			{
				name: "optional_method_partial_fn_union_bad_arm",
				src: `interface M { m?(): i8; }
export function f(cond: bool): Partial<M> {
  const bad = { m: cond ? (): i8 => 1 as i8 : (): f32 => 2.0 as f32 };
  return bad;
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/fn_union_m.ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Valid: all arms match i8 return scalar.
		goodSrc := `interface M { m?(): i8; }
export function ok(cond: bool): Partial<M> {
  const good = { m: cond ? (): i8 => 1 as i8 : (): i8 => 2 as i8 };
  return good;
}`
		good := compileHirTest(t, inputFile{Path: "/src/fn_union_ok.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected compatible fn-union ok, got %+v", good.Diagnostics)
		}
	})

	// 2. High-2: Numeric literal range/float compatibility during tuple/array union narrowing in lowerArrayLiteral.
	t.Run("numeric_literal_narrowing_in_tuple_array_unions", func(t *testing.T) {
		src := strings.Join([]string{
			`export function f1(): [i8] | f32[] { const x: [i8] | f32[] = [1.5]; return x; }`,
			`export function f2(): [i8] | i16[] { const x: [i8] | i16[] = [300]; return x; }`,
			`export function f3(): [i8, string] | [f32, string] { const x: [i8, string] | [f32, string] = [1.5, "hi"]; return x; }`,
			`export function f4(): i8[] | f32[] { const x: i8[] | f32[] = [1.5]; return x; }`,
			`export function f5(): i8[] | i16[] { const x: i8[] | i16[] = [300]; return x; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/num_narrow.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected numeric literal narrowing ok, got %+v", resp.Diagnostics)
		}
	})

	// 3. High-3: Optional method presence guards on `flag && p.m`, `void 0`, and union receivers `M1 | M2`.
	t.Run("optional_method_presence_guards_and_unions", func(t *testing.T) {
		goodSrc := strings.Join([]string{
			`interface M { m?(): i8; }`,
			`interface M1 { m?(): i8; a: i8; }`,
			`interface M2 { m?(): i8; b: i8; }`,
			`export function f1(flag: bool, p: M): i8 { if (flag && p.m) { return p.m(); } return 0 as i8; }`,
			`export function f2(p: M1 | M2): i8 { if (p.m !== undefined) { return p.m(); } return 0 as i8; }`,
			`export function f3(p: M): i8 { if (p.m !== (void 0)) { return p.m(); } return 0 as i8; }`,
		}, "\n")
		good := compileHirTest(t, inputFile{Path: "/src/opt_guard.ts", Content: goodSrc})
		if good.Status != "ok" {
			t.Fatalf("expected optional method presence guards ok, got %+v", good.Diagnostics)
		}

		// Negative control: detached value tearoff on `flag && p.m` or union receiver MUST still fail!
		badSrc := `interface M1 { m?(): i8; a: i8; }
interface M2 { m?(): i8; b: i8; }
export function bad(p: M1 | M2): void {
  const fn = p.m;
  if (fn !== undefined) { fn(); }
}`
		bad := compileHirTest(t, inputFile{Path: "/src/opt_guard_bad.ts", Content: badSrc})
		if bad.Status != "error" || !hasDiagCode(bad.Diagnostics, "r01-unsupported-method-tearoff") {
			t.Fatalf("expected r01-unsupported-method-tearoff on union detached read, got %+v", bad.Diagnostics)
		}
	})

	// 4. Medium-1: Mapped type `{ [K in keyof T]: U[K] }` uses U[K] instead of copying T's accessor/method.
	t.Run("mapped_type_non_identity_indexed_access", func(t *testing.T) {
		src := strings.Join([]string{
			`interface GS { set val(v: i8); get val(): i8; }`,
			`interface Other { val: f32; }`,
			`type Weird<T, U extends { [K in keyof T]: unknown }> = { [K in keyof T]: U[K] };`,
			`export function f(x: Weird<GS, Other>): f32 { return x.val; }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/weird_map.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Weird<GS, Other> ok, got %+v", resp.Diagnostics)
		}
	})

	// 5. Medium-2: Nested destructuring hover for parameters, defaults, type-alias annotations, and optional properties.
	t.Run("lsp_nested_destructuring_params_defaults_aliases_optional", func(t *testing.T) {
		src := strings.Join([]string{
			`type Tup = [[i16], { n2: i64 }];`,
			`export function fp([[n1], { n2 }]: [[i16], { n2: i64 }]): i64 {`,
			`  return toI64(n1) + n2;`,
			`}`,
			`export function f2(): i64 {`,
			`  const { a: { b } = { b: 5 as i16 } } = {} as { a?: { b: i16 } };`,
			`  const [[a1], { n2: a2 }]: Tup = [[5 as i16], { n2: 6 as i64 }];`,
			`  const { a: { b: b2 } } = { a: { b: 5 as i16 } } as { a?: { b: i16 } };`,
			`  return toI64(b) + toI64(a1) + a2 + toI64(b2);`,
			`}`,
		}, "\n")
		checkHover := func(line, col int, want string) {
			t.Helper()
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/nested_adv.ts",
				Files: map[string]string{"/src/nested_adv.ts": src},
				Line:  line, Character: col,
			})
			if resp.Status != "ok" || resp.Hover == nil {
				t.Fatalf("hover (%d,%d) failed: %+v", line, col, resp)
			}
			if !strings.Contains(resp.Hover.Contents, want) {
				t.Fatalf("hover (%d,%d): expected %q in %q", line, col, want, resp.Hover.Contents)
			}
		}
		checkHover(1, 21, "i16")
		checkHover(1, 28, "i64")
		checkHover(5, 15, "i16")
		checkHover(6, 10, "i16")
		checkHover(6, 21, "i64")
		checkHover(7, 18, "i16")
	})

	// 6. Medium-3: Required<Partial<Tuple | null>> & MyReq<Partial<Tuple | null>> clear optionality on all tuple slots.
	t.Run("required_partial_union_tuple_wrapper", func(t *testing.T) {
		src := strings.Join([]string{
			`type MyReq<T> = { [K in keyof T]-?: T[K] };`,
			`export function f1(b: Required<Partial<[i8 | undefined, f32] | null>>): [i8, f32] {`,
			`  if (b !== null) { const y: [i8, f32] = b; return y; }`,
			`  return [1 as i8, 2.0 as f32];`,
			`}`,
			`export function f2(b: MyReq<Partial<[i8 | undefined, f32] | null>>): [i8, f32] {`,
			`  if (b !== null) { const y: [i8, f32] = b; return y; }`,
			`  return [1 as i8, 2.0 as f32];`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/req_part_u.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Required/MyReq<Partial<Tuple|null>> ok, got %+v", resp.Diagnostics)
		}
	})

	// 7. Low-1: Pick<M, "m"> / Omit<M, "r"> preserve method slots and fixed-width scalar signatures.
	t.Run("pick_omit_preserve_methods", func(t *testing.T) {
		src := strings.Join([]string{
			`interface M { m?(): i8; r(): i8; }`,
			`export function fPick(p: Pick<M, "m">): i8 { return p.m?.() ?? (0 as i8); }`,
			`export function fOmit(p: Omit<M, "r">): i8 { return p.m?.() ?? (0 as i8); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pick_m.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected Pick/Omit over method-only interfaces ok, got %+v", resp.Diagnostics)
		}
	})
}
