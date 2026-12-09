// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 19-22).
package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTsfgReview19AdversarialRegressions(t *testing.T) {
	t.Run("positive_disjoint_unions_elem_reads_concat_literals_computed_enum_and_termination", func(t *testing.T) {
		src := `
function getF(): f64 { return 1.5; }
enum CompE { A = getF() }
enum CompSin { A = Math.sin(1) }

export function narrowDisjointArr(flag: bool): f32 {
  const u: string[] | f32[] = flag ? ["hi"] : [1.5 as f32];
  return (u as f32[])[0];
}
export function narrowDisjointTuple(flag: bool): f32 {
  const u: [bool, string] | [i32, f32] = flag ? [true, "a"] : [1, 1.5 as f32];
  return (u as [i32, f32])[1];
}
export function narrowDisjointHandle(flag: bool, hs: Handle<string>, hf: Handle<f32>): Handle<f32> {
  const u: Handle<string> | Handle<f32> = flag ? hs : hf;
  return u as Handle<f32>;
}
export function narrowDiscriminatedObj(flag: bool): f32 {
  const u: { tag: "a"; v: string } | { tag: "b"; v: f32 } = flag
    ? { tag: "a", v: "hi" }
    : { tag: "b", v: 1.5 as f32 };
  return (u as { tag: "b"; v: f32 }).v;
}
export function narrowDiscriminatedArr(flag: bool): f32 {
  const u: { kind: "s"; data: string[] } | { kind: "f"; data: f32[] } = flag
    ? { kind: "s", data: ["hi"] }
    : { kind: "f", data: [1.5 as f32] };
  return (u as { kind: "f"; data: f32[] }).data[0];
}
export function readUnionOfArrays(flag: bool, a: i8[], b: f32[]): i8 | f32 {
  const u = flag ? a : b;
  return u[0];
}
export function readUnionOfTuples(flag: bool, t1: [i8, f32], t2: [f32, i8]): i8 | f32 {
  const u = flag ? t1 : t2;
  return u[0];
}
export function concatScalarI8(xs: i8[]): i8[] { return xs.concat(1); }
export function concatScalarF32(xs: f32[]): f32[] { return xs.concat(1.5); }
export function readComputedEnum(e: CompE): f64 { return e + CompSin.A; }
export function passthruUnknown(v: unknown): unknown { return v; }
export function doWhileWithContinue(flag: bool) {
  do {
    if (flag) continue;
    return 1 as i8;
  } while (false);
}
export function tryEmptyCatch(flag: bool) {
  try {
    if (flag) throw "x";
    return 1 as i8;
  } catch (e) {}
}
export function tryBareEmptyCatch(flag: bool) {
  try {
    if (flag) throw "x";
    return 1 as i8;
  } catch {}
}
export function readonlyFieldAlias(c: { x: i8 }): unknown {
  const r: { readonly x: unknown } = c;
  return r.x;
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r19_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		if fn := findHirFn(t, resp.Program, "passthruUnknown"); fn.ReturnType != "unknown" {
			t.Fatalf("expected passthruUnknown ReturnType='unknown', got %q", fn.ReturnType)
		}
		if fn := findHirFn(t, resp.Program, "doWhileWithContinue"); fn.ReturnType != "i8|undefined" {
			t.Fatalf("expected doWhileWithContinue ReturnType='i8|undefined', got %q", fn.ReturnType)
		}
		if fn := findHirFn(t, resp.Program, "tryEmptyCatch"); fn.ReturnType != "i8|undefined" {
			t.Fatalf("expected tryEmptyCatch ReturnType='i8|undefined', got %q", fn.ReturnType)
		}
		if fn := findHirFn(t, resp.Program, "tryBareEmptyCatch"); fn.ReturnType != "i8|undefined" {
			t.Fatalf("expected tryBareEmptyCatch ReturnType='i8|undefined', got %q", fn.ReturnType)
		}
	})

	t.Run("review19_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// CRITICAL-1: unknown return preserved (not rewritten to void) + id({ ...r }) + void downcast
			{"passthru_unknown_downcast", []inputFile{{Path: "/src/bad.ts", Content: `function passthru(v: unknown): unknown { return v; } export function f(): f32 { return (passthru({ x: 1 as i8 }) as { x: f32 }).x; }`}}, "r01-d-scalar-type"},
			{"generic_id_record_spread_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `function id<T>(v: T): T { return v; } export function f(a: Record<string, i8>): Record<string, f32> { const o = id({ ...a }); return o; }`}}, "r01-d-scalar-type"},
			{"generic_id_record_spread_cast", []inputFile{{Path: "/src/bad.ts", Content: `function id<T>(v: T): T { return v; } export function f(r: Record<string, i8>): f32 { const o = id({ ...r }); return (o as { y: f32 }).y; }`}}, "r01-d-scalar-type"},
			{"void_return_as_struct_cast", []inputFile{{Path: "/src/bad.ts", Content: `function noop(): void {} export function f(): f32 { return (noop() as unknown as { x: f32 }).x; }`}}, "r01-d-scalar-type"},

			// CRITICAL-2: mutually recursive nested functions
			{"mutual_nested_fn_annotated_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function outer(): f32 { function b() { const _ = a(); return 1 as i8; } function a(): f32 { return b(); } return a(); }`}}, "r01-d-scalar-type"},
			{"mutual_nested_fn_unannotated_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function outer(): f32 { function b() { const _ = a(); return 1 as i8; } function a() { if (false) return b(); return 1.5 as f32; } return a(); }`}}, "r01-d-scalar-type"},

			// HIGH-2: Builtin -> struct/getter/method downcasts & dropped required params
			{"record_unknown_to_getter", []inputFile{{Path: "/src/bad.ts", Content: `export function f(r: Record<string, unknown>): f32 { return (r as { get x(): f32 }).x; }`}}, "r01-d-scalar-type"},
			{"record_unknown_bivariance_getter", []inputFile{{Path: "/src/bad.ts", Content: `interface M { m(r: Record<string, unknown>): void; } class C { m(r: { get v(): f32 }): void {} } export function f(): void { const o: M = new C(); o.m({ v: 1 as i8 }); }`}}, "r01-d-scalar-type"},
			{"uniformbuf_unknown_to_struct", []inputFile{{Path: "/src/bad.ts", Content: `export function f(u: UniformBuffer<unknown>): f32 { return (u as { readonly value: f32 }).value; }`}}, "r01-d-scalar-type"},
			{"uniformbuf_unknown_bivariance", []inputFile{{Path: "/src/bad.ts", Content: `interface M { m(u: UniformBuffer<unknown>): void; } class C { m(u: { readonly value: f32 }): void {} } export function f(u: UniformBuffer<unknown>): void { const o: M = new C(); o.m(u); }`}}, "r01-d-scalar-type"},
			{"arr_unknown_to_pop_method", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: unknown[]): f32 | undefined { return (a as { pop(): f32 | undefined }).pop(); }`}}, "r01-d-scalar-type"},
			{"map_unknown_to_get_method", []inputFile{{Path: "/src/bad.ts", Content: `export function f(m: Map<string, unknown>): f32 | undefined { return (m as { get(k: string): f32 | undefined }).get("k"); }`}}, "r01-d-scalar-type"},
			{"set_unknown_to_has_method", []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: Set<unknown>): bool { return (s as { has(v: f32): bool }).has(1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"fn_arity_drop_single_param", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): f32 { const fn1 = (x: i8): f32 => toF32(x); const fn2 = fn1 as (() => f32); return fn2(); }`}}, "r01-d-scalar-type"},
			{"fn_arity_drop_second_param", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): f32 { const fn1 = (x: i8, y: i8): f32 => toF32(x + y); const fn2 = fn1 as ((x: i8) => f32); return fn2(1 as i8); }`}}, "r01-d-scalar-type"},
			{"callable_iface_arity_drop", []inputFile{{Path: "/src/bad.ts", Content: `interface C1 { (x: i8): f32; } interface C2 { (): f32; } export function f(c: C1): f32 { return (c as C2)(); }`}}, "r01-d-scalar-type"},

			// HIGH-3: Writes to unions of arrays / unions of tuples
			{"union_array_write_float", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, a: i8[], b: f32[]): void { const u = flag ? a : b; u[0] = 1.5; }`}}, "r01-d-scalar-type"},
			{"union_tuple_write_float", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, t1: [i8, i8], t2: [i8, f32]): void { const u = flag ? t1 : t2; u[0] = 1.5; }`}}, "r01-d-scalar-type"},
			{"union_array_bad_index_type", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, a: i8[], b: f32[], idx: f32): i8 | f32 { const u = flag ? a : b; return u[idx]; }`}}, "r01-d-index-type"},
			{"union_array_bad_float_lit_index", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, a: i8[], b: f32[]): i8 | f32 { const u = flag ? a : b; return u[1.5]; }`}}, "r01-d-index-type"},

			// HIGH-4: Covariant mutable aliasing
			{"mutable_array_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): i8 { const a: i8[] = [1 as i8]; const u: unknown[] = a; u[0] = 1.5 as f32; return a[0]; }`}}, "r01-d-scalar-type"},
			{"mutable_array_alias_union", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): i8 { const a: i8[] = [1 as i8]; const u: (i8 | f32)[] = a; u[0] = 1.5 as f32; return a[0]; }`}}, "r01-d-scalar-type"},
			{"mutable_span_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f(xs: i8[]): i8 { const s: Span<i8> = mutSpan(xs, 0, 1); const u: Span<unknown> = s; u[0] = 1.5 as f32; return xs[0]; }`}}, "r01-d-scalar-type"},
			{"mutable_struct_field_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): i8 { const o: { x: i8 } = { x: 1 as i8 }; const u: { x: unknown } = o; u.x = 1.5 as f32; return o.x; }`}}, "r01-d-scalar-type"},
			{"mutable_iface_field_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `interface I { x: unknown; } class C implements I { x: i8 = 1 as i8; } export function f(): void { const i: I = new C(); i.x = 1.5 as f32; }`}}, "r01-d-scalar-type"},

			// HIGH-5: Uncontextualized { ...a, x: 1.5 as f32 } preserves open Record spread
			{"uncontextualized_record_spread_return", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: Record<string, i8>): Record<string, f32> { const o = { ...a, x: 1.5 as f32 }; return o; }`}}, "r01-d-scalar-type"},
			{"uncontextualized_record_spread_respread", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: Record<string, i8>): Record<string, f32> { const o = { ...a, x: 1.5 as f32 }; return { ...o }; }`}}, "r01-d-scalar-type"},

			// MEDIUM-1: Computed float enum cannot implicitly convert to i32
			{"computed_sin_enum_to_i32", []inputFile{{Path: "/src/bad.ts", Content: `enum NC { A = Math.sin(1) } export function f(): i32 { return NC.A; }`}}, "r01-d-scalar-type"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, bc.files...)
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_typeof_complex_inits_and_whitespace_preservation", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`enum NC { A = Math.sin(1) }`,
			`function mk(): i8 { return 1 as i8; }`,
			`const arr = [1 as i8];`,
			`const sum = 1 + 2;`,
			`const called = mk();`,
			`export function fArr(a: typeof arr): i8 { return a[0]; }`,
			`export function fSum(v: typeof sum): i32 { return v; }`,
			`export function fCall(v: typeof called): i8 { return v; }`,
			`export function fEnum(x: NC): f64 { return x; }`,
		}, "\n") + "\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp19.ts",
			Files: map[string]string{"/src/lsp19.ts": cleanSrc},
		})
		for _, d := range cleanResp.Diagnostics {
			if d.Severity == 1 {
				t.Fatalf("unexpected error diagnostic on clean lsp19.ts: %+v", d)
			}
		}
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp19.ts",
			Files:          map[string]string{"/src/lsp19.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on R19 LSP fallback: %+v", d)
			}
		}
		hoverF := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp19.ts", Line: 5, Character: 17,
			Files: map[string]string{"/src/lsp19.ts": cleanSrc},
		})
		if hoverF.Hover == nil || strings.Contains(hoverF.Hover.Contents, "typeofarr") || !strings.Contains(hoverF.Hover.Contents, "typeof arr") {
			t.Fatalf("expected hover to preserve space in 'typeof arr' (not 'typeofarr'), got %+v", hoverF.Hover)
		}
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol", File: "/src/lsp19.ts",
			Files: map[string]string{"/src/lsp19.ts": cleanSrc},
		})
		for _, s := range symResp.Symbols {
			if s.Name == "fArr" && strings.Contains(s.Detail, "typeofarr") {
				t.Fatalf("expected documentSymbol detail to preserve space in 'typeof arr', got %+v", s)
			}
		}
	})
}

func TestTsfgReview20AdversarialRegressions(t *testing.T) {
	t.Run("positive_union_array_len_pop_typeof_prop_paren_tuple_mixed_arr_and_generic_enum", func(t *testing.T) {
		bSrc := `function id<T>(x: T): T { return x; }
export enum E { A = id(1 as i8) }
`
		aSrc := `import { E } from "./b";
const o = { arr: [1 as i8] };
class ReadBox<T> { constructor(public readonly view: ReadonlyArray<T>) {} }

export function readGenericEnum(): i8 { return E.A; }
export function unionArrLen(flag: bool, a: i8[], b: f32[]): u32 {
  const u = flag ? a : b;
  return u.length;
}
export function unionArrPop(flag: bool, a: i8[], b: f32[]): i8 | f32 | undefined {
  const u = flag ? a : b;
  return u.pop();
}
export function typeofPropArr(a: typeof o.arr): i8 { return a[0]; }
export function parenTupleIndex(t: [i8, f32]): i8 {
  function g() { return x; }
  const x = t[(0)];
  return g();
}
export function mixedArrayLitCapture(): i32 {
  function g() { return arr.length; }
  const arr = [1 as i8, "hi"];
  return toI32(g());
}
export function validReadonlyGenericBox(xs: i8[]): ReadonlyArray<unknown> {
  const b = new ReadBox<i8>(xs);
  const u: ReadBox<unknown> = b;
  return u.view;
}
export function validArrayMapIface(xs: i8[]): f32[] {
  const b: { map(cb: (x: i8) => f32): f32[] } = xs;
  return b.map((x: i8): f32 => toF32(x));
}
export function mixUnknownBranch(flag: bool, u: unknown) {
  function inner() {
    if (flag) return u;
    return 1 as i8;
  }
  return inner();
}
`
		resp := compileHirTest(t,
			inputFile{Path: "/src/a.ts", Content: aSrc},
			inputFile{Path: "/src/b.ts", Content: bSrc},
		)
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		fnEnum := findHirFn(t, resp.Program, "readGenericEnum")
		if len(fnEnum.Body) == 0 || fnEnum.Body[0].Expr == nil || fnEnum.Body[0].Expr.Type != "i8" {
			t.Fatalf("expected E.A to have exact type 'i8' (not 'T'), got %+v", fnEnum.Body)
		}
		fnPop := findHirFn(t, resp.Program, "unionArrPop")
		rawPop, _ := json.Marshal(fnPop.Body)
		if !strings.Contains(string(rawPop), `"kind":"arr_op"`) || strings.Contains(string(rawPop), `"call_indirect"`) {
			t.Fatalf("expected unionArrPop to emit arr_op pop (not call_indirect), got %s", string(rawPop))
		}
		fnMix := findHirFn(t, resp.Program, "mixUnknownBranch")
		if fnMix.ReturnType != "unknown" {
			t.Fatalf("expected mixUnknownBranch ReturnType='unknown', got %q", fnMix.ReturnType)
		}
		// Verify captured env_var type in mixedArrayLitCapture matches enclosing var slot type (Array<i8|string>, not tuple).
		var fnCap *tsfgHirFunction
		for i := range resp.Program.Functions {
			if strings.HasSuffix(resp.Program.Functions[i].ID, "mixedArrayLitCapture#g") {
				fnCap = &resp.Program.Functions[i]
				break
			}
		}
		if fnCap == nil || len(fnCap.Captures) != 1 || fnCap.Captures[0].Type != "Array<i8|string>" {
			t.Fatalf("expected capture type 'Array<i8|string>', got %+v", fnCap)
		}
	})

	t.Run("review20_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Builtin container <-> struct/interface bivariance, map/reduce, mutable .length
			{"array_push_unknown_iface", []inputFile{{Path: "/src/bad.ts", Content: `export function f(): i8 { const a: i8[] = [1 as i8]; const b: { push(x: unknown): u32 } = a; b.push(1.5 as f32); return a[0]; }`}}, "r01-d-scalar-type"},
			{"map_set_unknown_iface", []inputFile{{Path: "/src/bad.ts", Content: `export function f(m: Map<string, i8>): void { const b: { set(k: string, v: unknown): unknown } = m; b.set("k", 1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"set_add_unknown_iface", []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: Set<i8>): void { const b: { add(v: unknown): unknown } = s; b.add(1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"array_map_unknown_cb_iface", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: i8[]): f32[] { const b: { map(cb: (x: unknown) => f32): f32[] } = a; return b.map((x: unknown): f32 => 1.5 as f32); }`}}, "r01-d-scalar-type"},
			{"array_unknown_as_map_i8_cb", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: unknown[]): f32[] { return (a as { map(cb: (x: i8) => f32): f32[] }).map((x: i8): f32 => toF32(x)); }`}}, "r01-d-scalar-type"},
			{"fake_set_i8_to_set_unknown", []inputFile{{Path: "/src/bad.ts", Content: `class FakeSet { size: i32 = 0; add(v: i8): this { return this; } has(v: i8): bool { return false; } delete(v: i8): bool { return false; } clear(): void {} } export function f(): void { const s: Set<unknown> = new FakeSet(); s.add(1.5 as f32); }`}}, "TS2739"},
			{"fake_map_i8_to_map_unknown", []inputFile{{Path: "/src/bad.ts", Content: `class FakeMap { size: i32 = 0; get(k: string): i8 | undefined { return undefined; } set(k: string, v: i8): this { return this; } has(k: string): bool { return false; } delete(k: string): bool { return false; } clear(): void {} } export function f(): void { const m: Map<string, unknown> = new FakeMap(); m.set("k", 1.5 as f32); }`}}, "TS2739"},
			{"array_mutable_length_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f(a: i8[]): void { const b: { length: unknown } = a; b.length = "bad"; }`}}, "r01-d-scalar-type"},

			// HIGH-2: Generic class variance shortcut skipping nested mutable containers & bivariant methods
			{"generic_box_readonly_mut_array", []inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { readonly items: T[]; constructor(items: T[]) { this.items = items; } } export function f1(): i8 { const b = new Box<i8>([1 as i8]); const u: Box<unknown> = b; u.items[0] = 1.5 as f32; return b.items[0]; }`}}, "r01-d-scalar-type"},
			{"generic_box_readonly_mut_tuple", []inputFile{{Path: "/src/bad.ts", Content: `class PairBox<T> { readonly pair: [T, i32]; constructor(p: [T, i32]) { this.pair = p; } } export function f(): i8 { const b = new PairBox<i8>([1 as i8, 0]); const u: PairBox<unknown> = b; u.pair[0] = 1.5 as f32; return b.pair[0]; }`}}, "r01-d-scalar-type"},
			{"generic_consumer_bivariant_method", []inputFile{{Path: "/src/bad.ts", Content: `class Consumer<T> { eat(x: T): void {} } export function f2(): void { const c = new Consumer<i8>(); const u: Consumer<unknown> = c; u.eat(1.5 as f32); }`}}, "r01-d-scalar-type"},

			// HIGH-3: Non-scalar mutable slot covariant aliasing
			{"string_array_alias_mixed_union", []inputFile{{Path: "/src/bad.ts", Content: `export function f1(): i32 { const a: string[] = ["hi"]; const u: (i8 | string)[] = a; u[0] = 1 as i8; return a[0].length; }`}}, "r01-d-scalar-type"},
			{"string_array_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f1b(): i32 { const a: string[] = ["hi"]; const u: unknown[] = a; u[0] = 1 as i8; return a[0].length; }`}}, "r01-d-scalar-type"},
			{"string_field_alias_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f2(): i32 { const o: { s: string } = { s: "hi" }; const u: { s: unknown } = o; u.s = 1 as i8; return o.s.length; }`}}, "r01-d-scalar-type"},
			{"string_field_alias_record_unknown", []inputFile{{Path: "/src/bad.ts", Content: `export function f2b(): i32 { const o: { s: string } = { s: "hi" }; const r: Record<string, unknown> = o; r.s = 1 as i8; return o.s.length; }`}}, "r01-d-scalar-type"},
			{"class_array_alias_class_or_string", []inputFile{{Path: "/src/bad.ts", Content: `class A { x: i8 = 1 as i8; } export function f3(): i8 { const a: A[] = [new A()]; const u: (A | string)[] = a; u[0] = "oops"; return a[0].x; }`}}, "r01-d-scalar-type"},

			// HIGH-4: Dynamic index write on heterogeneous tuple
			{"dyn_index_write_hetero_tuple", []inputFile{{Path: "/src/bad.ts", Content: `export function f(idx: i32): f32 { const t: [i8, f32] = [1 as i8, 2.5 as f32]; t[idx] = 1 as i8; return t[1]; }`}}, "r01-d-scalar-type"},
			{"dyn_index_forof_hetero_tuple", []inputFile{{Path: "/src/bad.ts", Content: `export function f(idx: i32): f32 { const t: [i8, f32] = [1 as i8, 2.5 as f32]; for (t[idx] of [1 as i8]) {} return t[1]; }`}}, "r01-d-scalar-type"},
			{"dyn_index_destr_hetero_tuple", []inputFile{{Path: "/src/bad.ts", Content: `export function f(idx: i32): f32 { const t: [i8, f32] = [1 as i8, 2.5 as f32]; [t[idx]] = [1 as i8]; return t[1]; }`}}, "r01-d-scalar-type"},

			// HIGH-5: void-returning fn cast to nominal class-returning fn
			{"void_fn_as_nominal_class_fn", []inputFile{{Path: "/src/bad.ts", Content: `class C { x: i8 = 1 as i8; } export function f(): i8 { const vf = (): void => {}; const cf = vf as (() => C); return cf().x; }`}}, "r01-d-scalar-type"},

			// HIGH-6: Cross-module computed generic enum mismatch
			{
				"cross_module_computed_generic_enum_mismatch",
				[]inputFile{
					{Path: "/src/a.ts", Content: `import { E } from "./b"; export function f(): f32 { return E.A; }`},
					{Path: "/src/b.ts", Content: `function id<T>(x: T): T { return x; } export enum E { A = id(1 as i8) }`},
				},
				"r01-d-scalar-type",
			},

			// MEDIUM-7: Union-of-arrays unsound push
			{"union_array_push_mismatch", []inputFile{{Path: "/src/bad.ts", Content: `export function f(flag: bool, a: i8[], b: f32[]): void { const u = flag ? a : b; u.push(1.5 as f32); }`}}, "r01-d-scalar-type"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, bc.files...)
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_typeof_prop_as_const_tuple_and_math_fround_parity", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`const o = { arr: [1 as i8] };`,
			`const tup = [1 as i8, 2.5 as f32] as const;`,
			`const x = Math.fround(1.5);`,
			`export function fProp(a: typeof o.arr): i8 { return a[0]; }`,
			`export function fTup(t: typeof tup): i8 { return t[0]; }`,
			`export function fFround(v: typeof x): f32 { return v; }`,
		}, "\n") + "\n"
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp20.ts",
			Files: map[string]string{"/src/lsp20.ts": cleanSrc},
		})
		for _, d := range cleanResp.Diagnostics {
			if d.Severity == 1 {
				t.Fatalf("unexpected error diagnostic on clean lsp20.ts: %+v", d)
			}
		}
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp20.ts",
			Files:          map[string]string{"/src/lsp20.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on R20 LSP fallback: %+v", d)
			}
		}
	})
}

func TestTsfgReview21AdversarialRegressions(t *testing.T) {
	t.Run("positive_valid_patterns_preserved", func(t *testing.T) {
		src := `
class Base { a: string = "b"; }
class Sub extends Base { b: i32 = 1; }
interface IA { tag: string; }
class ImplA implements IA { tag: string = "a"; extra: f32 = 1.5 as f32; }
class Box<T> { val!: T; }
interface IBox<T> { val: T; }
class BoxGetter<T> { private _v: T; constructor(v: T) { this._v = v; } get val(): T { return this._v; } }
class BoxCtor<T> { constructor(public val: T) {} }
class Producer<T> { private readonly v: T; constructor(v: T) { this.v = v; } get<U>(u: U): T { return this.v; } }

export function validSelfRec(n: i32) {
  if (n <= 0) return 1 as i8;
  const ok: i8 = validSelfRec(n - 1);
  return ok;
}
export function validTypeofGeneric(b: Box<i8>, ib: IBox<i8>, bg: BoxGetter<i8>, bc: BoxCtor<i8>): i8 {
  const x1: typeof b.val = 1 as i8;
  const x2: typeof ib.val = x1;
  const x3: typeof bg.val = x2;
  const x4: typeof bc.val = x3;
  return x4;
}
export function validNominalDowncast(b: Base, ia: IA): f32 {
  const s = b as Sub;
  const im = ia as ImplA;
  return s.b > 0 ? im.extra : (0.0 as f32);
}
export function validTupleSubWrite(idx: i32, tup: [Sub, Base]): void {
  tup[idx] = new Sub();
}
export function validCovariantGenericMethodReturn(): unknown {
  const p = new Producer<i8>(1 as i8);
  const u: Producer<unknown> = p;
  return u.get<i32>(0);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/r21_pos.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok on r21_pos.ts, got %+v", resp.Diagnostics)
		}
		if fn := findHirFn(t, resp.Program, "validSelfRec"); fn == nil || fn.ReturnType != "i8" {
			t.Fatalf("expected validSelfRec returnType i8, got %+v", fn)
		}
	})

	t.Run("review21_soundness_rejections", func(t *testing.T) {
		badCases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: Unannotated self-recursive & mutually-recursive call consumer scalar checks
			{
				"self_rec_var_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function rec(n: i32) { if (n <= 0) return 1 as i8; const bad: f32 = rec(n - 1); return 1 as i8; }`}},
				"r01-d-scalar-type",
			},
			{
				"self_rec_assign_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function rec(n: i32) { if (n <= 0) return 1 as i8; let bad: f32 = 0.0 as f32; bad = rec(n - 1); return 1 as i8; }`}},
				"r01-d-scalar-type",
			},
			{
				"mutual_rec_var_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function a(n: i32) { if (n <= 0) return 1 as i8; const bad: f32 = b(n - 1); return 1 as i8; } export function b(n: i32) { return a(n - 1); }`}},
				"r01-d-scalar-type",
			},
			{
				"self_rec_method_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `export class C { rec(n: i32) { if (n <= 0) return 1 as i8; const bad: f32 = this.rec(n - 1); return 1 as i8; } }`}},
				"r01-d-scalar-type",
			},

			// HIGH-2: `typeof obj.prop` preserves receiver generic substitution across class/interface/getter/ctor-param
			{
				"typeof_generic_class_prop_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { val!: T; } export function f(b: Box<i8>): f32 { const x: typeof b.val = 1 as i8; return x; }`}},
				"r01-d-scalar-type",
			},
			{
				"typeof_generic_iface_prop_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface IBox<T> { val: T; } export function f(b: IBox<i8>): f32 { const x: typeof b.val = 1 as i8; return x; }`}},
				"r01-d-scalar-type",
			},
			{
				"typeof_generic_getter_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { private v: T; constructor(v: T) { this.v = v; } get val(): T { return this.v; } } export function f(b: Box<i8>): f32 { const x: typeof b.val = 1 as i8; return x; }`}},
				"r01-d-scalar-type",
			},
			{
				"typeof_generic_ctor_param_prop_mismatch",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Box<T> { constructor(public val: T) {} } export function f(b: Box<i8>): f32 { const x: typeof b.val = 1 as i8; return x; }`}},
				"r01-d-scalar-type",
			},

			// HIGH-3: Non-scalar container/method erasure, bivariance, dynamic writes, and `as`-cast soundness
			{
				"string_array_to_push_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface PushUnknown { push(x: unknown): u32; } export function f(): void { const a: string[] = ["hi"]; const p: PushUnknown = a; p.push(1 as i8); }`}},
				"r01-d-scalar-type",
			},
			{
				"class_array_to_push_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } interface PushUnknown { push(x: unknown): u32; } export function f(): void { const a: C[] = [new C()]; const p: PushUnknown = a; p.push(1 as i8); }`}},
				"r01-d-scalar-type",
			},
			{
				"fake_set_str_to_set_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `class FakeSetStr { readonly size: i32 = 0; add(x: string): Set<string> { return new Set<string>(); } has(x: string): bool { return false; } delete(x: string): bool { return false; } clear(): void {} } export function f(): void { const s: Set<unknown> = new FakeSetStr(); s.add(1 as i8); }`}},
				"TS2739",
			},
			{
				"fake_map_str_to_map_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `class FakeMapStr { readonly size: i32 = 0; get(k: string): string | undefined { return undefined; } set(k: string, v: string): Map<string, string> { return new Map<string, string>(); } has(k: string): bool { return false; } delete(k: string): bool { return false; } clear(): void {} } export function f(): void { const m: Map<string, unknown> = new FakeMapStr(); m.set("a", 1 as i8); }`}},
				"TS2739",
			},
			{
				"str_consumer_to_consumer_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `interface Consumer<T> { eat(x: T): void; } class StrConsumer { eat(x: string): void {} } export function f(): void { const c: Consumer<unknown> = new StrConsumer(); c.eat(1 as i8); }`}},
				"r01-d-scalar-type",
			},
			{
				"class_consumer_to_consumer_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } interface Consumer<T> { eat(x: T): void; } class CConsumer { eat(x: C): void {} } export function f(): void { const c: Consumer<unknown> = new CConsumer(); c.eat(1 as i8); }`}},
				"r01-d-scalar-type",
			},
			{
				"class_consumer_to_consumer_union",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } interface Consumer<T> { eat(x: T): void; } class CConsumer { eat(x: C): void {} } export function f(): void { const c: Consumer<C | string> = new CConsumer(); c.eat("hi"); }`}},
				"r01-d-scalar-type",
			},
			{
				"dynamic_non_scalar_tuple_write",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } export function f(idx: i32, tup: [string, C]): void { tup[idx] = new C(); }`}},
				"r01-d-scalar-type",
			},
			{
				"dynamic_non_scalar_union_array_write",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } export function f(idx: i32, u: string[] | C[]): void { u[idx] = new C(); }`}},
				"r01-d-scalar-type",
			},
			{
				"chained_scalar_unknown_to_string",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): string { return (1 as i8) as unknown as string; }`}},
				"r01-d-scalar-type",
			},
			{
				"unknown_to_string_cast",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): string { const u: unknown = 1 as i8; return u as string; }`}},
				"r01-d-scalar-type",
			},
			{
				"void_fn_to_nullable_string_fn_cast",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): () => (string | null) { return (() => {}) as () => (string | null); }`}},
				"r01-d-scalar-type",
			},
			{
				"void_fn_to_undef_class_fn_cast",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } export function f(): () => (C | undefined) { return (() => {}) as () => (C | undefined); }`}},
				"r01-d-scalar-type",
			},
			{
				"void_unknown_to_non_scalar_struct",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): { s: string } { return ((): void => {})() as unknown as { s: string }; }`}},
				"r01-d-scalar-type",
			},
			{
				"void_unknown_to_nominal_class",
				[]inputFile{{Path: "/src/bad.ts", Content: `class C { tag: string = "c"; } export function f(): C { return ((): void => {})() as unknown as C; }`}},
				"r01-d-scalar-type",
			},
			{
				"empty_obj_to_non_scalar_struct",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): { s: string } { return {} as { s: string }; }`}},
				"r01-d-scalar-type",
			},

			// HIGH-4: Subclass/extra-field aliasing, readonly-to-mutable Record, dynamic [Sub, Base] writes
			{
				"sub_array_to_base_array",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { a: string = "b"; } class Sub extends Base { b: i32 = 1; } export function f(): void { const subs: Sub[] = [new Sub()]; const bases: Base[] = subs; bases[0] = new Base(); }`}},
				"r01-d-scalar-type",
			},
			{
				"sub_mutable_field_to_base_mutable_field",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { a: string = "b"; } class Sub extends Base { b: i32 = 1; } export function f(): void { const bx: { s: Sub } = { s: new Sub() }; const by: { s: Base } = bx; by.s = new Base(); }`}},
				"r01-d-scalar-type",
			},
			{
				"extra_field_struct_array_aliasing",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): void { const s2: Array<{ a: string; b: string }> = [{ a: "x", b: "y" }]; const s1: Array<{ a: string }> = s2; s1.push({ a: "z" }); }`}},
				"r01-d-scalar-type",
			},
			{
				"readonly_field_to_mutable_record_unknown",
				[]inputFile{{Path: "/src/bad.ts", Content: `export function f(): void { const ro: { readonly a: string } = { a: "x" }; const rec: Record<string, unknown> = ro; rec.a = 1 as i8; }`}},
				"r01-d-scalar-type",
			},
			{
				"dynamic_sub_base_tuple_write_base",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Base { a: string = "b"; } class Sub extends Base { b: i32 = 1; } export function f(idx: i32): void { const tup: [Sub, Base] = [new Sub(), new Base()]; tup[idx] = new Base(); }`}},
				"r01-d-scalar-type",
			},

			// MEDIUM-5: Generic class whose type parameter appears only in generic methods
			{
				"generic_class_generic_method_contravariance",
				[]inputFile{{Path: "/src/bad.ts", Content: `class Sink<T> { eat<U>(x: T, y: U): U { return y; } } export function f(): i32 { const s = new Sink<i8>(); const u: Sink<unknown> = s; return u.eat<i32>(1.5 as f32, 0); }`}},
				"r01-d-scalar-type",
			},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, bc.files...)
				if r.Status != "error" {
					t.Fatalf("%s: expected error %s, got ok", bc.name, bc.code)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == bc.code {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected code %s, got %+v", bc.name, bc.code, r.Diagnostics)
				}
			})
		}
	})

	t.Run("lsp_typeof_generic_prop_shorthand_stability_and_hover_completion_symbol_scalars", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`class Box<T> { val!: T; }`,
			`const a = 1 as i8;`,
			`const o = { a };`,
			`function id<T>(v: T): T { return v; }`,
			`export function fGenProp(b: Box<i8>): typeof b.val { return 1 as i8; }`,
			`export function fShorthand(x: typeof o.a): typeof o.a { return x; }`,
			`export function fFround(x: f64) { const r = Math.fround(x); return r; }`,
			`export function fId() { const v = id(1 as i8); return v; }`,
			`export function fMixed() { const arr = [1 as i8, "hi"]; return arr; }`,
			`export function fTup(tup: [i8, f32]) { const first = tup[(0)]; return first; }`,
			`export function fUnionLen(u: i8[] | f32[]) { const n = u.length; return n; }`,
		}, "\n") + "\n"

		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp21.ts",
			Files: map[string]string{"/src/lsp21.ts": cleanSrc},
		})
		for _, d := range cleanResp.Diagnostics {
			if d.Severity == 1 {
				t.Fatalf("unexpected error diagnostic on clean lsp21.ts: %+v", d)
			}
		}
		if got := cleanResp.Signatures["fGenProp"]; !strings.HasSuffix(got, "=>i8") {
			t.Fatalf("expected fGenProp signature ending in =>i8, got %q", got)
		}
		if got := cleanResp.Signatures["fShorthand"]; got != "(i8)=>i8" {
			t.Fatalf("expected fShorthand signature (i8)=>i8, got %q", got)
		}

		// Broken-parse fallback MUST preserve fShorthand & fGenProp return types with zero false r09-hot-reload-signature-change!
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp21.ts",
			Files:          map[string]string{"/src/lsp21.ts": cleanSrc + "export function broken( { {\n"},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on R21 LSP fallback: %+v", d)
			}
		}
		if got := brokenResp.Signatures["fShorthand"]; got != "(i8)=>i8" {
			t.Fatalf("expected broken-parse fShorthand signature (i8)=>i8, got %q", got)
		}
		if got := brokenResp.Signatures["fGenProp"]; !strings.HasSuffix(got, "=>i8") {
			t.Fatalf("expected broken-parse fGenProp signature ending in =>i8, got %q", got)
		}

		// LOW-6: hover, completion, and documentSymbol preserve fixed-width scalars (never erased to f64)
		// Hover on `const r = Math.fround(x)` (line 6, char 40 -> `r`)
		hovFround := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp21.ts",
			Files: map[string]string{"/src/lsp21.ts": cleanSrc}, Line: 6, Character: 40,
		})
		if hovFround.Hover == nil || !strings.Contains(hovFround.Hover.Contents, "f32") {
			t.Fatalf("expected hover on r = Math.fround(x) to show f32, got %+v", hovFround.Hover)
		}
		// Hover on `const first = tup[(0)]` (line 9, char 46 -> `first`)
		hovTup := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp21.ts",
			Files: map[string]string{"/src/lsp21.ts": cleanSrc}, Line: 9, Character: 46,
		})
		if hovTup.Hover == nil || !strings.Contains(hovTup.Hover.Contents, "i8") {
			t.Fatalf("expected hover on first = tup[(0)] to show i8, got %+v", hovTup.Hover)
		}
		// Hover on `const n = u.length` (line 10, char 51 -> `n`)
		hovLen := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/lsp21.ts",
			Files: map[string]string{"/src/lsp21.ts": cleanSrc}, Line: 10, Character: 51,
		})
		if hovLen.Hover == nil || !strings.Contains(hovLen.Hover.Contents, "u32") {
			t.Fatalf("expected hover on n = u.length to show u32, got %+v", hovLen.Hover)
		}
		// DocumentSymbols report exact fixed-width scalar returns (never f64)
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol", File: "/src/lsp21.ts",
			Files: map[string]string{"/src/lsp21.ts": cleanSrc},
		})
		symDetails := map[string]string{}
		for _, s := range symResp.Symbols {
			symDetails[s.Name] = s.Detail
		}
		if !strings.Contains(symDetails["fFround"], "=> f32") {
			t.Fatalf("expected fFround documentSymbol detail '=> f32', got %q", symDetails["fFround"])
		}
		if !strings.Contains(symDetails["fId"], "=> i8") {
			t.Fatalf("expected fId documentSymbol detail '=> i8', got %q", symDetails["fId"])
		}
		if !strings.Contains(symDetails["fMixed"], "Array<i8 | string>") {
			t.Fatalf("expected fMixed documentSymbol detail 'Array<i8 | string>', got %q", symDetails["fMixed"])
		}
		if !strings.Contains(symDetails["fTup"], "=> i8") {
			t.Fatalf("expected fTup documentSymbol detail '=> i8', got %q", symDetails["fTup"])
		}
		if !strings.Contains(symDetails["fUnionLen"], "=> u32") {
			t.Fatalf("expected fUnionLen documentSymbol detail '=> u32', got %q", symDetails["fUnionLen"])
		}
	})
}

func TestTsfgReview22AdversarialRegressions(t *testing.T) {
	// 1. Positive tests: valid mutual recursion, @value/@component/@abi generic method overrides, nullable nominal downcast
	t.Run("positive_mutual_rec_value_generic_method_and_nullable_downcast", func(t *testing.T) {
		src := strings.Join([]string{
			`@value class VBox<T> { constructor(public readonly x: T) {} }`,
			`class BaseM { m<U>(b: VBox<U>): void {} }`,
			`class SubM extends BaseM { override m<U>(b: VBox<U>): void {} }`,
			`class Base { a: string = "b"; }`,
			`class Sub extends Base { b: i32 = 1; }`,
			`export function mutA(n: i32) { const r = mutB(n - 1); return r; }`,
			`export function mutB(n: i32) { if (n <= 0) return 1 as i8; const ok: i8 = mutA(n - 1); return ok; }`,
			`export function castNullable(x: Base | undefined): Sub { return x! as Sub; }`,
			`export function useSubM(): void { const s = new SubM(); s.m<i8>(new VBox<i8>(1 as i8)); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos22.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status ok, got %s: %+v", resp.Status, resp.Diagnostics)
		}
		if fnA := findHirFn(t, resp.Program, "mutA"); fnA.ReturnType != "i8" {
			t.Fatalf("expected mutA ReturnType=i8, got %q", fnA.ReturnType)
		}
		if fnB := findHirFn(t, resp.Program, "mutB"); fnB.ReturnType != "i8" {
			t.Fatalf("expected mutB ReturnType=i8, got %q", fnB.ReturnType)
		}
		for _, td := range resp.Program.Types {
			if strings.Contains(td.ID, "__tsfg_mtp_") || strings.Contains(td.Name, "__tsfg_mtp_") {
				t.Fatalf("synthetic placeholder type leaked into Program.Types: %+v", td)
			}
		}
	})

	// 2. Negative HIR tests: all R22 Findings 1-5 reproducers
	t.Run("negative_r22_soundness_reproducers", func(t *testing.T) {
		type negCase struct {
			name     string
			src      string
			wantCode string
		}
		cases := []negCase{
			// CRIT-1: Mutual recursion function, method, compound `new`, and local-forwarding consumer checks
			{
				name: "mutual_rec_fn_scalar_mismatch",
				src: strings.Join([]string{
					`export function a(n: i32) { return b(n - 1); }`,
					`export function b(n: i32) { if (n <= 0) return 1 as i8; const bad: f32 = a(n - 1); return 1 as i8; }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "mutual_rec_method_scalar_mismatch",
				src: strings.Join([]string{
					`class C {`,
					`  a(n: i32) { return this.b(n - 1); }`,
					`  b(n: i32) { if (n <= 0) return 1 as i8; const bad: f64 = this.a(n - 1); return 1 as i8; }`,
					`}`,
					`export function run(c: C): i8 { return c.a(2); }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "mutual_rec_new_consumer_mismatch",
				src: strings.Join([]string{
					`class BoxF32 { v: f32; constructor(v: f32) { this.v = v; } }`,
					`export function a(n: i32) { return b(n - 1); }`,
					`export function b(n: i32) { if (n <= 0) return 1 as i8; const x = new BoxF32(a(n - 1)); return 1 as i8; }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "mutual_rec_local_forwarding_mismatch",
				src: strings.Join([]string{
					`export function a(n: i32) { const r = b(n - 1); return r; }`,
					`export function b(n: i32) { if (n <= 0) return 1 as i8; const bad: f32 = a(n - 1); return 1 as i8; }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-2: Compound expressions inside `as` casts must NOT contextualize nested `{}` or `() => {}`
			{
				name:     "as_nested_obj_empty_field",
				src:      `export function f(): string { return ({ a: {} } as { a: { s: string } }).a.s; }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_nested_tuple_empty_obj",
				src:      `export function f(): string { return ([{}] as [{ s: string }])[0].s; }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_nested_obj_void_arrow",
				src:      `export function f(): string | null { return ({ a: () => {} } as { a: () => (string | null) }).a(); }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_nested_tuple_void_arrow",
				src:      `export function f(): string | null { return ([() => {}] as [() => (string | null)])[0](); }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_nested_array_void_arrow",
				src:      `export function f(): string | null { return ([() => {}] as Array<() => (string | null)>)[0](); }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_conditional_void_arrow",
				src:      `export function f(flag: bool): string | null { return ((flag ? (() => {}) : (() => {})) as (() => (string | null)))(); }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name:     "as_conditional_empty_obj",
				src:      `export function f(flag: bool): string { return ((flag ? {} : {}) as { s: string }).s; }`,
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-3: Optional non-scalar fields & generic subclass optional laundering via `as`
			{
				name: "as_optional_nonscalar_field_laundering",
				src: strings.Join([]string{
					`export function f(): string | undefined {`,
					`  const x: { tag: string; extra: i8 } = { tag: "a", extra: 1 as i8 };`,
					`  const p: { tag: string } = x;`,
					`  return (p as { tag: string; extra?: string }).extra;`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "as_generic_subclass_optional_laundering",
				src: strings.Join([]string{
					`class Base { tag: i8 = 1 as i8; }`,
					`class Box<T> extends Base { val?: T; constructor(v?: T) { super(); this.val = v; } }`,
					`export function f(): string | undefined {`,
					`  const b: Base = new Box<i8>(1 as i8);`,
					`  return (b as Box<string>).val;`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-4: Mutable field aliased covariantly to getter-only type inside mutable container
			{
				name: "mutable_field_to_getter_in_mutable_array",
				src: strings.Join([]string{
					`class G { get x(): i8 { return 1 as i8; } }`,
					`export function f(): i8 {`,
					`  const xs: Array<{ x: i8 }> = [{ x: 1 as i8 }];`,
					`  const ys: Array<{ get x(): i8 }> = xs;`,
					`  ys.push(new G());`,
					`  return xs[1].x;`,
					`}`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
			// HIGH-5 negative: incompatible generic method override with @value symbolic arg still caught
			{
				name: "value_generic_method_override_mismatch",
				src: strings.Join([]string{
					`@value class VBox<T> { constructor(public readonly x: T) {} }`,
					`class Base { m<U>(b: VBox<i8>): void {} }`,
					`class Sub extends Base { override m<U>(b: VBox<f32>): void {} }`,
					`export function f(): void { new Sub(); }`,
				}, "\n"),
				wantCode: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad22.ts", Content: tc.src})
				if resp.Status == "ok" {
					t.Fatalf("expected error %q, got status=ok", tc.wantCode)
				}
				found := false
				for _, d := range resp.Diagnostics {
					if d.Code == tc.wantCode {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected diagnostic %q, got %+v", tc.wantCode, resp.Diagnostics)
				}
			})
		}
	})

	// 3. HIGH-6: LSP broken-parse `typeof` stability across all 4 reproducer patterns
	t.Run("lsp_broken_parse_typeof_stability", func(t *testing.T) {
		cleanSrc := strings.Join([]string{
			`class Base<T> { constructor(public readonly v: T) {} get val(): T { return this.v; } }`,
			`class Sub<T> extends Base<T> {}`,
			`const s = new Sub<i8>(1 as i8);`,
			`export function fSub(x: typeof s.val): typeof s.val { return x; }`,
			``,
			`class Box<T> { private v: T; constructor(v: T) { this.v = v; } get val() { return this.v; } }`,
			`const wrap = { inner: new Box<i8>(1 as i8) };`,
			`export function fChain(x: typeof wrap.inner.val): typeof wrap.inner.val { return x; }`,
			``,
			`declare const b: Box<i8>;`,
			`export function fGetter(x: typeof b.val): typeof b.val { return x; }`,
			``,
			`class Wrap<T> { constructor(public readonly items: T[]) {} get first() { return this.items[0]; } }`,
			`const w = new Wrap([1 as i8]);`,
			`export function fWrap(x: typeof w.first): typeof w.first { return x; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp22.ts",
			Files: map[string]string{"/src/lsp22.ts": cleanSrc},
		})
		for _, fnName := range []string{"fSub", "fChain", "fGetter", "fWrap"} {
			if got := cleanResp.Signatures[fnName]; got != "(i8)=>i8" {
				t.Fatalf("clean signature %s = %q, want \"(i8)=>i8\"", fnName, got)
			}
		}
		brokenSrc := cleanSrc + "\nexport function incomplete( {"
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/lsp22.ts",
			Files:          map[string]string{"/src/lsp22.ts": brokenSrc},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, fnName := range []string{"fSub", "fChain", "fGetter", "fWrap"} {
			if got := brokenResp.Signatures[fnName]; got != "(i8)=>i8" {
				t.Fatalf("broken-parse signature %s drifted to %q, want \"(i8)=>i8\"", fnName, got)
			}
		}
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on broken parse: %+v", d)
			}
		}
	})

	// 4. HIGH-7: LSP hover & completion preserve fixed-width scalars on object literals, getters, and arrow fns
	t.Run("lsp_hover_and_completion_preserve_scalars", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box<T> { private v: T; constructor(v: T) { this.v = v; } get val(): T { return this.v; } }`,
			`const a = 1 as i8;`,
			`const o = { x: 1 as i8, a };`,
			`const b = new Box<i8>(1 as i8);`,
			`const fn = (p: i8): f32 => { return 1.0 as f32; };`,
			`export function test(): i8 { return o.x + o.a + b.val; }`,
		}, "\n")
		hoverAt := func(line, col int) string {
			resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "hover", File: "/src/h22.ts",
				Files: map[string]string{"/src/h22.ts": src}, Line: line, Character: col,
			})
			if resp.Hover == nil {
				t.Fatalf("expected hover at %d:%d, got nil", line, col)
			}
			return resp.Hover.Contents
		}
		// Line 2: `const o = { x: 1 as i8, a };`
		hO := hoverAt(2, 6)
		if !strings.Contains(hO, "x: i8") || !strings.Contains(hO, "a: i8") || strings.Contains(hO, "number") || strings.Contains(hO, "f64") {
			t.Fatalf("hover on o erased scalars: %s", hO)
		}
		hXDecl := hoverAt(2, 12)
		if !strings.Contains(hXDecl, ": i8") || strings.Contains(hXDecl, "f64") {
			t.Fatalf("hover on o.x decl erased scalar: %s", hXDecl)
		}
		hADecl := hoverAt(2, 24)
		if !strings.Contains(hADecl, ": i8") || strings.Contains(hADecl, "f64") {
			t.Fatalf("hover on o.a shorthand decl erased scalar: %s", hADecl)
		}
		// Line 4: `const fn = (p: i8): f32 => { return 1.0 as f32; };`
		hFn := hoverAt(4, 6)
		if !strings.Contains(hFn, "(p: i8) => f32") {
			t.Fatalf("hover on fn erased scalars: %s", hFn)
		}
		// Line 5: `export function test(): i8 { return o.x + o.a + b.val; }`
		hOX := hoverAt(5, 38)
		if !strings.Contains(hOX, ": i8") || strings.Contains(hOX, "f64") {
			t.Fatalf("hover on o.x expr erased scalar: %s", hOX)
		}
		hOA := hoverAt(5, 44)
		if !strings.Contains(hOA, ": i8") || strings.Contains(hOA, "f64") {
			t.Fatalf("hover on o.a expr erased scalar: %s", hOA)
		}
		hBVal := hoverAt(5, 50)
		if !strings.Contains(hBVal, ": i8") || strings.Contains(hBVal, "f64") {
			t.Fatalf("hover on b.val expr erased scalar: %s", hBVal)
		}
		// Member completions on `o.` and `b.`
		compSrcO := src + "\nconst _co = o."
		compO := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/h22.ts",
			Files: map[string]string{"/src/h22.ts": compSrcO}, Line: 6, Character: 14,
		})
		oDetails := map[string]string{}
		for _, it := range compO.Completions {
			oDetails[it.Label] = it.Detail
		}
		if oDetails["x"] != "i8" || oDetails["a"] != "i8" {
			t.Fatalf("completion on o. erased scalars: %+v", oDetails)
		}
		compSrcB := src + "\nconst _cb = b."
		compB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/h22.ts",
			Files: map[string]string{"/src/h22.ts": compSrcB}, Line: 6, Character: 14,
		})
		bDetails := map[string]string{}
		for _, it := range compB.Completions {
			bDetails[it.Label] = it.Detail
		}
		if bDetails["v"] != "i8" || bDetails["val"] != "i8" {
			t.Fatalf("completion on b. erased scalars: %+v", bDetails)
		}
	})
}
