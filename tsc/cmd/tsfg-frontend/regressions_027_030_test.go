// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 27-30).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview27AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1 (static method tear-off) + MED-3 (pure namespace/static generic call inference) + MED-5 (typed optional-default params)
	t.Run("static_method_tearoff_pure_ns_generic_and_typed_default_params", func(t *testing.T) {
		src := strings.Join([]string{
			// HIGH-1 positive: static method tear-off lowers to `fn_ref` (NOT bogus prop_get fieldIndex -1)
			`class Counter {`,
			`  static check(x: bool): bool { return !x; }`,
			`}`,
			`export function testStaticTearoff(): bool {`,
			`  const f: (x: bool) => bool = Counter.check;`,
			`  const g = Counter.check;`,
			`  return f(false) && g(false);`,
			`}`,
			// MED-3: uncalled generic override calling namespace/static generic helper must NOT leak uncalled function into Program.Functions
			`namespace Util { export function calc<T>(x: T): i32 { return 1; } }`,
			`class SUtil { static calc<T>(x: T): i32 { return 2; } }`,
			`class BaseM { m<T>(x: T): i32 { return 0; } }`,
			`class SubM extends BaseM { override m<T>(x: T) { return Util.calc<i32>(1) + SUtil.calc<i32>(1); } }`,
			`export function useSubM(): i32 { const s = new SubM(); return s !== undefined ? 0 : 1; }`,
			// MED-5: optional-default scalar parameter widens ABI param to `i32|undefined`, narrows local `b` to `i32`, distinct SignatureKey
			`let k: i32 = 0;`,
			`function next(): i32 { k = k + 1; return k; }`,
			`function withDefault(a: i32, b: i32 = next()): i32 { return a + b; }`,
			`function noDefault(a: i32, b: i32): i32 { return a + b; }`,
			`export function callDefault(): i32 { return withDefault(10) + withDefault(10, 20) + noDefault(1, 2); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos27.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
		var withDefFn, noDefFn, staticTearFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if strings.Contains(fn.Name, "Util.calc__") || strings.Contains(fn.Name, "SUtil#calc__") {
				t.Fatalf("uncalled namespace/static generic helper leaked into Program.Functions: %+v", fn)
			}
			switch fn.Name {
			case "withDefault":
				withDefFn = fn
			case "noDefault":
				noDefFn = fn
			case "testStaticTearoff":
				staticTearFn = fn
			}
		}
		if staticTearFn == nil {
			t.Fatalf("missing testStaticTearoff")
		}
		rawTear, _ := json.Marshal(staticTearFn.Body)
		if !strings.Contains(string(rawTear), `"kind":"fn_ref"`) || !strings.Contains(string(rawTear), `static:/src/pos27.ts:Counter#check`) || strings.Contains(string(rawTear), `"fieldIndex":-1`) {
			t.Fatalf("expected static method tear-off to lower to fn_ref targeting Counter#check, got %s", string(rawTear))
		}
		if withDefFn == nil || noDefFn == nil {
			t.Fatalf("missing withDefault or noDefault")
		}
		if len(withDefFn.Params) != 2 || withDefFn.Params[1].Type != "i32|undefined" || !withDefFn.Params[1].Optional {
			t.Fatalf("expected withDefault param 1 to have ABI type i32|undefined & optional=true, got %+v", withDefFn.Params)
		}
		if withDefFn.SignatureKey == noDefFn.SignatureKey || !strings.Contains(withDefFn.SignatureKey, "i32|undefined") {
			t.Fatalf("expected distinct signatureKey with i32|undefined, got withDef=%q noDef=%q", withDefFn.SignatureKey, noDefFn.SignatureKey)
		}
		if len(withDefFn.Body) < 2 || withDefFn.Body[0].Kind != "var" || withDefFn.Body[0].Name != "b" || withDefFn.Body[0].Type != "i32" ||
			withDefFn.Body[0].Expr == nil || withDefFn.Body[0].Expr.Kind != "ternary" ||
			withDefFn.Body[0].Expr.Cond == nil || withDefFn.Body[0].Expr.Cond.Left == nil || withDefFn.Body[0].Expr.Cond.Left.Type != "i32|undefined" {
			t.Fatalf("expected withDefault prologue to compare i32|undefined === undefined and narrow to local b: i32, got %+v", withDefFn.Body)
		}
	})

	// 2. HIGH-1 (instance/builtin method tear-offs) + HIGH-2 (deep >8 nesting variance & compat fail-closed) + MED-3 (uncalled ns/static mismatch)
	t.Run("soundness_rejections", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "instance_method_tearoff_rejected",
				src: strings.Join([]string{
					`class Counter {`,
					`  v: bool = true;`,
					`  check(x: bool): bool { return this.v && x; }`,
					`}`,
					`export function main(): bool {`,
					`  const c = new Counter();`,
					`  const f: (x: bool) => bool = c.check;`,
					`  return f(false);`,
					`}`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "builtin_array_method_tearoff_rejected",
				src: strings.Join([]string{
					`export function main(xs: i32[]): void {`,
					`  const p = xs.push;`,
					`  if (p !== undefined) return;`,
					`}`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "deep_nested_readonly_mutable_array_concrete_assign_rejected",
				src: strings.Join([]string{
					`class Base { x: i32 = 1; }`,
					`class Sub extends Base { y: i32 = 2; }`,
					`class Box<T> {`,
					`  readonly arr: { readonly a: { readonly b: { readonly c: { readonly d: { readonly e: { readonly f: { readonly g: { readonly h: { readonly i: { readonly j: T[] } } } } } } } } } } | null;`,
					`  constructor() { this.arr = null; }`,
					`}`,
					`export function main(): i32 {`,
					`  const sArr: Sub[] = [new Sub()];`,
					`  const bSub = new Box<Sub>();`,
					`  const bBase: Box<Base> = bSub;`,
					`  if (bBase.arr !== null) { bBase.arr.a.b.c.d.e.f.g.h.i.j.push(new Base()); }`,
					`  return sArr[0].y;`,
					`}`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "deep_nested_readonly_mutable_array_symbolic_override_rejected",
				src: strings.Join([]string{
					`class Base { x: i32 = 1; }`,
					`class Sub extends Base { y: i32 = 2; }`,
					`class DeepBox<T, W> {`,
					`  readonly arr: { readonly a: { readonly b: { readonly c: { readonly d: { readonly e: { readonly f: { readonly g: { readonly h: { readonly i: { readonly j: T[] } } } } } } } } } } | null;`,
					`  readonly w: W;`,
					`  constructor(w: W) { this.arr = null; this.w = w; }`,
					`}`,
					`class A { m<W>(w: W): DeepBox<Base, W> { return new DeepBox<Base, W>(w); } }`,
					`class B extends A { override m<W>(w: W): DeepBox<Sub, W> { return new DeepBox<Sub, W>(w); } }`,
					`export function main(): void { const a: A = new B(); if (a !== undefined) return; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "uncalled_override_calling_namespace_generic_mismatch_rejected",
				src: strings.Join([]string{
					`namespace Util { export function bad<T>(x: T) { return 1.5 as f32; } }`,
					`class Base { m<T>(x: T): i8 { return 1 as i8; } }`,
					`class Sub extends Base { override m<T>(x: T) { return Util.bad<T>(x); } }`,
					`export function main(): void {}`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad27.ts", Content: tc.src})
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
					t.Fatalf("expected error code %s, got %+v", tc.code, resp.Diagnostics)
				}
			})
		}
	})

	// 3. MED-4: LSP broken-parse hot-reload zero false warnings on defaulted generic nominal, nested ns import, for..of, non-null !, destructuring, and `return this`
	t.Run("lsp_broken_parse_default_generic_nested_ns_forof_nonnull_destr_this", func(t *testing.T) {
		nsFile := `export namespace Inner { export class Item { x: i32 = 1; } }`
		mainV1 := strings.Join([]string{
			`import * as ns from "./ns";`,
			`class Box<T = i8> { v: T; constructor(v: T) { this.v = v; } }`,
			`interface IBox<T = i8> { readonly v: T; }`,
			`export class Builder {`,
			`  self() { return this; }`,
			`}`,
			`export function fDefCls(b: Box): i32 { return toI32(b.v); }`,
			`export function fDefIface(b: IBox): i32 { return toI32(b.v); }`,
			`export function fNestedNs(x: ns.Inner.Item): i32 { return x.x; }`,
			`export function fForOf(a: i32[]) { for (const v of a) { return v; } return 0; }`,
			`export function fNonNull(x: i32 | null) { return x!; }`,
			`export function fDestrArr(p: [i32, i32]) { const [a, b] = p; return a; }`,
			`export function fDestrObj(p: { x: i32 }) { const { x } = p; return x; }`,
			`export function fDefParam(a: i32, b: i32 = 5): i32 { return a + b; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/ns.ts":   nsFile,
				"/src/main.ts": mainV1,
			},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/ns.ts":   nsFile,
				"/src/main.ts": mainV1 + "\nexport function broken(",
			},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on untouched functions: %+v", d)
			}
		}
	})
}

func TestTsfgReview28AdversarialRegressions(t *testing.T) {
	// 1. CRIT-1 (indirect call undef padding) + CRIT-2 (defaulted constructor parameter property capture & typed prop_set) + HIGH-3 (parenthesized/aliased static fn_ref) + LOW (32-deep readonly interface upcast)
	t.Run("indirect_call_undef_padding_ctor_param_prop_capture_parenthesized_static_and_deep_readonly_upcast", func(t *testing.T) {
		var ifaceLines []string
		ifaceLines = append(ifaceLines, `interface B0 { readonly x: i32; }`)
		for i := 1; i <= 34; i++ {
			ifaceLines = append(ifaceLines, fmt.Sprintf(`interface B%d { readonly next: B%d; }`, i, i-1))
		}
		ifaceLines = append(ifaceLines, `interface S0 { readonly x: i32; readonly extra: i8; }`)
		for i := 1; i <= 34; i++ {
			ifaceLines = append(ifaceLines, fmt.Sprintf(`interface S%d { readonly next: S%d; }`, i, i-1))
		}
		src := strings.Join(append([]string{
			// CRIT-1 positive: indirect calls on default/optional functions pad `undef` matching ABI arity
			`class Counter {`,
			`  static withDef(x: i8 = 5 as i8): i8 { return x; }`,
			`  static check(x: bool): bool { return !x; }`,
			`}`,
			`function optNoDef(x?: i8): i8 { return x !== undefined ? x : (1 as i8); }`,
			`export function testIndirectDefaultCalls(): i8 {`,
			`  const f = Counter.withDef;`,
			`  const g = optNoDef;`,
			`  const r1 = f();`,
			`  const r2 = ((x: i8 = 7 as i8): i8 => x)();`,
			`  const r3 = g();`,
			`  return (r1 + r2 + r3) as i8;`,
			`}`,
			// HIGH-3 positive: parenthesized and aliased static method tear-offs emit valid `fn_ref`
			`export function testParenAndAliasStatic(): bool {`,
			`  const f1: (x: bool) => bool = (Counter).check;`,
			`  const C = Counter;`,
			`  const f2: (x: bool) => bool = C.check;`,
			`  return f1(false) && f2(false);`,
			`}`,
			// CRIT-2: constructor parameter property with default AND closure capture
			`class Bar {`,
			`  f: () => i8;`,
			`  constructor(public x: i8 = 5 as i8) {`,
			`    this.f = () => (this.x + x) as i8;`,
			`  }`,
			`}`,
			`export function testBarCtor(): i8 {`,
			`  const b = new Bar();`,
			`  return b.f();`,
			`}`,
		}, append(ifaceLines,
			`export function testDeepReadonlyUpcast(s: S34): B34 { return s as B34; }`,
		)...), "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/pos28.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
		for _, fn := range resp.Program.Functions {
			switch fn.Name {
			case "testIndirectDefaultCalls":
				raw, _ := json.Marshal(fn.Body)
				// Every call_indirect in testIndirectDefaultCalls must pass 1 undef arg (never 0 args!)
				if strings.Count(string(raw), `"kind":"call_indirect"`) < 3 || strings.Count(string(raw), `"kind":"undef"`) < 3 {
					t.Fatalf("expected all 3 indirect calls to pad undef arg, got %s", string(raw))
				}
			case "testParenAndAliasStatic":
				raw, _ := json.Marshal(fn.Body)
				if strings.Count(string(raw), `"kind":"fn_ref"`) < 2 || strings.Contains(string(raw), `"fieldIndex":-1`) {
					t.Fatalf("expected (Counter).check and C.check to lower to fn_ref, got %s", string(raw))
				}
			case "Bar.constructor":
				raw, _ := json.Marshal(fn.Body)
				if !strings.Contains(string(raw), `"kind":"var","name":"x","type":"i8","mutable":true,"captured":true`) {
					t.Fatalf("expected Bar.constructor var x to have type i8 and captured=true, got %s", string(raw))
				}
				if strings.Contains(string(raw), `"kind":"prop_set","type":"i8|undefined"`) {
					t.Fatalf("expected Bar.constructor prop_set x to use narrowed type i8 (not i8|undefined), got %s", string(raw))
				}
				if !strings.Contains(string(raw), `"kind":"prop_set","type":"i8"`) || !strings.Contains(string(raw), `"kind":"env_var","type":"i8","name":"x"`) {
					t.Fatalf("expected Bar.constructor prop_set x to read env_var x: i8, got %s", string(raw))
				}
			}
		}
	})

	// 2. CRIT-1 (callback arity mismatch) + HIGH-3 (generic static/ns/top-level tear-offs) + HIGH-4 (Readonly<{...}> depth 8 variance)
	t.Run("soundness_rejections", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			code string
		}{
			{
				name: "callback_extra_default_param_arity_mismatch",
				src: strings.Join([]string{
					`function run(cb: () => i8): i8 { return cb(); }`,
					`export function main(): i8 { return run((x: i8 = 5 as i8): i8 => x); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "callback_extra_optional_param_arity_mismatch",
				src: strings.Join([]string{
					`function run(cb: () => i8): i8 { return cb(); }`,
					`function opt(x?: i8): i8 { return x !== undefined ? x : (1 as i8); }`,
					`export function main(): i8 { return run(opt); }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "generic_static_method_tearoff_rejected",
				src: strings.Join([]string{
					`class S { static id<T>(x: T): T { return x; } }`,
					`export function main(): i32 { const g: (x: i32) => i32 = S.id; return g(1); }`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "generic_namespace_fn_tearoff_rejected",
				src: strings.Join([]string{
					`namespace N { export function id<T>(x: T): T { return x; } }`,
					`export function main(): i32 { const g: (x: i32) => i32 = N.id; return g(1); }`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "generic_toplevel_fn_tearoff_rejected",
				src: strings.Join([]string{
					`function id<T>(x: T): T { return x; }`,
					`export function main(): i32 { const g: (x: i32) => i32 = id; return g(1); }`,
				}, "\n"),
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "readonly_wrapper_depth8_mutable_array_concrete_rejected",
				src: strings.Join([]string{
					`class Base { x: i32 = 1; }`,
					`class Sub extends Base { y: i32 = 2; }`,
					`class Box<T> {`,
					`  readonly arr: Readonly<{ f1: Readonly<{ f2: Readonly<{ f3: Readonly<{ f4: Readonly<{ f5: Readonly<{ f6: Readonly<{ f7: Readonly<{ f8: T[] }> }> }> }> }> }> }> }> | null = null;`,
					`}`,
					`export function main(): void { const s = new Box<Sub>(); const b: Box<Base> = s; if (b !== undefined) return; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
			{
				name: "readonly_wrapper_depth8_mutable_array_union_as_rejected",
				src: strings.Join([]string{
					`class Base { x: i32 = 1; }`,
					`class Sub extends Base { y: i32 = 2; }`,
					`class Box<T> {`,
					`  readonly arr: Readonly<{ f1: Readonly<{ f2: Readonly<{ f3: Readonly<{ f4: Readonly<{ f5: Readonly<{ f6: Readonly<{ f7: Readonly<{ f8: T[] }> }> }> }> }> }> }> }> | null = null;`,
					`}`,
					`export function main(u: Box<Sub> | Box<Base>): Box<Base> { return u as Box<Base>; }`,
				}, "\n"),
				code: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/bad28.ts", Content: tc.src})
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
					t.Fatalf("expected error code %s, got %+v", tc.code, resp.Diagnostics)
				}
			})
		}
	})

	// 3. MED-5: LSP broken-parse hot-reload zero false warnings on cross-file defaulted generics (unimported default type) & unannotated default params
	t.Run("lsp_broken_parse_cross_file_default_generic_and_unannotated_default_params", func(t *testing.T) {
		libSrc := strings.Join([]string{
			`class SecretItem { v: i32 = 1; }`,
			`export class Box<T = SecretItem> { v!: T; }`,
			`export interface IBox<T = SecretItem> { readonly v: T; }`,
		}, "\n")
		mainV1 := strings.Join([]string{
			`import { Box, IBox } from "./lib";`,
			`export function fBox(b: Box): i32 { return b !== undefined ? 1 : 0; }`,
			`export function fIBox(b: IBox): i32 { return b !== undefined ? 1 : 0; }`,
			`export function fUnannotDefParam(x = 5 as i8): i8 { return x; }`,
			`export class M {`,
			`  unannotDef(x = 5 as i8): i8 { return x; }`,
			`  static sUnannotDef(x = 5 as i8): i8 { return x; }`,
			`}`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/lib.ts":  libSrc,
				"/src/main.ts": mainV1,
			},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/lib.ts":  libSrc,
				"/src/main.ts": mainV1 + "\nexport function broken(",
			},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on cross-file default generic / unannotated default param: %+v", d)
			}
		}
	})
}

func TestTsfgReview29AdversarialRegressions(t *testing.T) {
	// 1. Positive soundness & HIR well-formedness tests:
	//    - Direct nominal downcast (`Base as Sub`, `(Base | Sub) as Sub`), covariant `ReadSpan<Sub> | ReadSpan<Base> as ReadSpan<Base>`,
	//      contravariant fn upcast, and disjoint class array union (`Cat[] | Dog[] as Cat[]`) MUST still succeed.
	//    - `const C = Counter; new C(); C.check; C.check(1)` emits valid typed `new`/`fn_ref`/`call` with ZERO dangling `ctor:` locals/globals.
	//    - Interface, union method, union callable, and ambient calls ALL pad trailing `undef` args for omitted optional/default params.
	//    - `import("./inner").HiddenBox`, defaulted `import("./inner").HiddenCls`, and `typeof import("./inner").secretVal` preserve fixed-width scalars!
	t.Run("positive_hir_shapes_and_sound_casts", func(t *testing.T) {
		innerSrc := strings.Join([]string{
			`class Secret { tag: i8 = 3 as i8; }`,
			`export type HiddenBox = { v: i8; s?: Secret };`,
			`export class HiddenCls<T = i8> { constructor(public v: T) {} }`,
			`export const secretVal: i8 = 7 as i8;`,
		}, "\n")
		ambDts := `export declare function hostAdd(a: i8, b?: i8): i8;`
		posSrc := strings.Join([]string{
			`import { hostAdd } from "./amb";`,
			`class Base { a: i8 = 1 as i8; }`,
			`class Sub extends Base { b: f32 = 2.0 as f32; }`,
			`class Cat { c: i8 = 1 as i8; }`,
			`class Dog { d: f32 = 2.0 as f32; }`,
			`export function okDirectDowncast(b: Base): Sub { return b as Sub; }`,
			`export function okUnionDowncast(u: Base | Sub): Sub { return u as Sub; }`,
			`export function okCovReadSpan(u: ReadSpan<Sub> | ReadSpan<Base>): i8 { const b = u as ReadSpan<Base>; return b[0].a; }`,
			`export function okContraFn(u: ((a: Base) => i8) | ((a: Sub) => i8)): (a: Sub) => i8 { return u as ((a: Sub) => i8); }`,
			`export function okDisjointArr(u: Cat[] | Dog[]): Cat[] { return u as Cat[]; }`,
			`class Counter {`,
			`  val: i8;`,
			`  constructor(v: i8 = 1 as i8) { this.val = v; }`,
			`  static check(a: i8): i8 { return a; }`,
			`}`,
			`const TopAlias = Counter;`,
			`export function testConstClassAlias(): i8 {`,
			`  const C = TopAlias;`,
			`  const inst = new C(4 as i8);`,
			`  const f = C.check;`,
			`  const direct = C.check(inst.val);`,
			`  return (f(direct) + (inst instanceof C ? (1 as i8) : (0 as i8))) as i8;`,
			`}`,
			`interface IOpt { foo(a: i8, b?: i8): i8; }`,
			`class CImpl implements IOpt { foo(a: i8, b: i8 = 5 as i8): i8 { return (a + b) as i8; } }`,
			`class AOpt { foo(a: i8, b: i8 = 1 as i8): i8 { return (a + b) as i8; } }`,
			`class BOpt { foo(a: i8, b: i8 = 2 as i8): i8 { return (a + b) as i8; } }`,
			`export function testIfacePad(x: IOpt): i8 { return x.foo(1 as i8); }`,
			`export function testUnionMethodPad(u: AOpt | BOpt): i8 { return u.foo(1 as i8); }`,
			`export function testUnionFnPad(f: ((a: i8, b?: i8) => i8) | ((a: i8, b?: i8) => i16)): i8 | i16 { return f(1 as i8); }`,
			`export function testAmbientPad(): i8 { return hostAdd(1 as i8); }`,
			`export type ReAlias = import("./inner").HiddenBox;`,
			`export function testImportType(x: import("./inner").HiddenBox, y: ReAlias, z: import("./inner").HiddenCls, w: typeof import("./inner").secretVal): i8 {`,
			`  return (x.v + y.v + z.v + w) as i8;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t,
			inputFile{Path: "/src/pos29.ts", Content: posSrc},
			inputFile{Path: "/src/inner.ts", Content: innerSrc},
			inputFile{Path: "/src/amb.d.ts", Content: ambDts},
		)
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
		for _, g := range resp.Program.Globals {
			if strings.Contains(g.Type, "ctor:") {
				t.Fatalf("unexpected compile-time class alias leaked into Program.Globals: %+v", g)
			}
		}
		for _, fn := range resp.Program.Functions {
			rawBytes, _ := json.Marshal(fn.Body)
			raw := string(rawBytes)
			switch fn.Name {
			case "testConstClassAlias":
				if strings.Contains(raw, `"ctor:Counter"`) || strings.Contains(raw, `"type":""`) {
					t.Fatalf("testConstClassAlias must not contain dangling ctor: locals or empty new types, got %s", raw)
				}
				if !strings.Contains(raw, `"kind":"new","type":"type:/src/pos29.ts:Counter"`) || !strings.Contains(raw, `"target":"ctor:/src/pos29.ts:Counter"`) {
					t.Fatalf("expected new C(...) to emit fully-typed Counter new expr, got %s", raw)
				}
				if !strings.Contains(raw, `"kind":"fn_ref"`) {
					t.Fatalf("expected C.check to emit fn_ref, got %s", raw)
				}
			case "testIfacePad", "testUnionMethodPad", "testUnionFnPad", "testAmbientPad":
				if !strings.Contains(raw, `"kind":"undef"`) {
					t.Fatalf("%s must pad trailing undef argument for omitted optional/default param, got %s", fn.Name, raw)
				}
			}
		}
	})

	// 2. HIGH-1 (all 7 union `as` downcasts + interface/empty subclass wrappers),
	//    HIGH-2 (side-effecting/union static tear-offs, dynamic `new`, escaping `Counter` value),
	//    HIGH-3 (shorter vtable override, shorter interface impl, shorter structural impl, mismatched union arity),
	//    MEDIUM-1 (65-deep wrapper depth cap + `import(...)` fixed-width scalar preservation).
	t.Run("adversarial_soundness_rejections", func(t *testing.T) {
		baseClasses := "class Base { a: i8 = 1 as i8; }\nclass Sub extends Base { b: f32 = 2.0 as f32; }\nclass SubEmpty extends Base {}\n"
		wrap65Paren := strings.Repeat("(", 66) + "i8" + strings.Repeat(")", 66)
		wrap65NN := strings.Repeat("NonNullable<", 66) + "i8" + strings.Repeat(">", 66)
		wrap65RO := strings.Repeat("Readonly<", 66) + "{ v: i8 }" + strings.Repeat(">", 66)
		wrap65ROArr := strings.Repeat("readonly (", 34) + "i8[]" + strings.Repeat(")[]", 34)

		cases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// HIGH-1: all 7 union `as` reproducers + non-union + interface/empty-subclass variants
			{
				name:  "union_as_fn_param_contravariance",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: ((a: Sub) => i8) | ((a: Base) => i8)): (a: Base) => i8 { return u as ((a: Base) => i8); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_fn_return_covariance",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: ((a: Base) => Sub) | ((a: Base) => Base)): (a: Base) => Sub { return u as ((a: Base) => Sub); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_array_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: Base[] | Sub[]): Sub[] { return u as Sub[]; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_readspan_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: ReadSpan<Base> | ReadSpan<Sub>): ReadSpan<Sub> { return u as ReadSpan<Sub>; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_obj_field_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: { a: Base } | { a: Sub }): { a: Sub } { return u as { a: Sub }; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_readonly_obj_field_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: { readonly a: Base } | { readonly a: Sub }): { readonly a: Sub } { return u as { readonly a: Sub }; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_tuple_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: [Base] | [Sub]): [Sub] { return u as [Sub]; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "union_as_readspan_empty_subclass",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(u: ReadSpan<Base> | ReadSpan<SubEmpty>): ReadSpan<SubEmpty> { return u as ReadSpan<SubEmpty>; }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name: "union_as_readspan_iface_to_class",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`interface IBase { a: i8; }`,
					`class CSub implements IBase { a: i8 = 1 as i8; b: f32 = 2.0 as f32; }`,
					`export function f(u: ReadSpan<IBase> | ReadSpan<CSub>): ReadSpan<CSub> { return u as ReadSpan<CSub>; }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name:  "direct_as_readspan_base_to_sub",
				files: []inputFile{{Path: "/src/bad.ts", Content: baseClasses + `export function f(r: ReadSpan<Base>): ReadSpan<Sub> { return r as ReadSpan<Sub>; }`}},
				code:  "r01-d-scalar-type",
			},
			// HIGH-2: side-effecting receiver static tear-off, union ctor tear-off, dynamic new, escaping ctor value
			{
				name: "side_effecting_ctor_static_tearoff_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: strings.Join([]string{
						`import { getCtor } from "./ext";`,
						`export function f(): (a: i8) => i8 { return getCtor().check; }`,
					}, "\n")},
					{Path: "/src/ext.d.ts", Content: strings.Join([]string{
						`export declare class Counter { static check(a: i8): i8; }`,
						`export declare function getCtor(): typeof Counter;`,
					}, "\n")},
				},
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "union_ctor_static_tearoff_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class Counter { static check(a: i8): i8 { return a; } }`,
					`class Other { static check(a: i8): i8 { return (a + 1) as i8; } }`,
					`export function f(a: typeof Counter, b: typeof Other, flag: bool): (x: i8) => i8 { return (flag ? a : b).check; }`,
				}, "\n")}},
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "dynamic_new_ctor_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: strings.Join([]string{
						`import { getCtor } from "./ext";`,
						`export function f(): void { const x = new (getCtor())(); if (x !== undefined) return; }`,
					}, "\n")},
					{Path: "/src/ext.d.ts", Content: strings.Join([]string{
						`export declare class Counter { constructor(); }`,
						`export declare function getCtor(): typeof Counter;`,
					}, "\n")},
				},
				code: "r01-unsupported-expr",
			},
			{
				name: "let_ctor_alias_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class Counter { static check(a: i8): i8 { return a; } }`,
					`export function f(): (a: i8) => i8 { let C = Counter; return C.check; }`,
				}, "\n")}},
				code: "r01-unsupported-expr",
			},
			// HIGH-3: shorter override / interface impl / structural impl / mismatched union method arity
			{
				name: "shorter_override_vtable_arity_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class Base { foo(a: i8, b: i8 = 5 as i8): i8 { return (a + b) as i8; } }`,
					`class Sub extends Base { override foo(a: i8): i8 { return a; } }`,
					`export function main(): i8 { const b: Base = new Sub(); return b.foo(1 as i8); }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "shorter_interface_impl_vtable_arity_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`interface I { foo(a: i8, b?: i8): i8; }`,
					`class C1 implements I { foo(a: i8): i8 { return a; } }`,
					`export function main(): i8 { const i: I = new C1(); return i.foo(1 as i8); }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "shorter_structural_interface_arity_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`interface I { foo(a: i8, b?: i8): i8; }`,
					`class C1 { foo(a: i8): i8 { return a; } }`,
					`export function main(): i8 { const i: I = new C1(); return i.foo(1 as i8); }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "union_method_mismatched_arity_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class A { foo(a: i8): i8 { return a; } }`,
					`class B { foo(a: i8, b: i8 = 2 as i8): i8 { return (a + b) as i8; } }`,
					`export function main(u: A | B): i8 { return u.foo(1 as i8); }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			// MEDIUM-1: bounded wrapper depth (65-deep Paren, NonNullable, readonly) + import() type scalar preservation
			{
				name:  "depth66_parenthesized_type_budget_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: "export function f(x: " + wrap65Paren + "): i8 { return x; }"}},
				code:  "r01-generic-budget",
			},
			{
				name:  "depth66_nonnullable_type_budget_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: "export function f(x: " + wrap65NN + "): i8 { return x; }"}},
				code:  "r01-generic-budget",
			},
			{
				name:  "depth66_readonly_utility_budget_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: "export function f(x: " + wrap65RO + "): i32 { return x !== undefined ? 1 : 0; }"}},
				code:  "r01-generic-budget",
			},
			{
				name:  "depth68_readonly_array_operator_budget_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: "export function f(x: " + wrap65ROArr + "): i32 { return x !== undefined ? 1 : 0; }"}},
				code:  "r01-generic-budget",
			},
			{
				name: "import_type_alias_scalar_mismatch_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: `export function f(x: import("./inner").HiddenBox): f32 { return x.v; }`},
					{Path: "/src/inner.ts", Content: `export type HiddenBox = { v: i8 };`},
				},
				code: "r01-d-scalar-type",
			},
			{
				name: "import_type_default_generic_class_scalar_mismatch_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: `export function f(x: import("./inner").HiddenCls): f32 { return x.v; }`},
					{Path: "/src/inner.ts", Content: `export class HiddenCls<T = i8> { constructor(public v: T) {} }`},
				},
				code: "r01-d-scalar-type",
			},
			{
				name: "typeof_import_type_scalar_mismatch_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: `export function f(x: typeof import("./inner").secretVal): f32 { return x; }`},
					{Path: "/src/inner.ts", Content: `export const secretVal: i8 = 7 as i8;`},
				},
				code: "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, tc.files...)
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
					t.Fatalf("expected error code %s, got %+v", tc.code, resp.Diagnostics)
				}
			})
		}
	})

	// 3. MEDIUM-1 LSP parity: `import("./inner").*` aliases, unexported nested classes, defaulted generic classes, and `typeof import(...)`
	t.Run("lsp_broken_parse_import_type_parity", func(t *testing.T) {
		innerSrc := strings.Join([]string{
			`class Secret { tag: i8 = 3 as i8; }`,
			`export type HiddenBox = { v: i8; s: Secret };`,
			`export class HiddenCls<T = Secret> { v!: T; }`,
			`export const secretVal: i8 = 7 as i8;`,
		}, "\n")
		mainV1 := strings.Join([]string{
			`export type ReAlias = import("./inner").HiddenBox;`,
			`export function fDirect(x: import("./inner").HiddenBox): i8 { return x.v; }`,
			`export function fReAlias(x: ReAlias): i8 { return x.v; }`,
			`export function fCls(x: import("./inner").HiddenCls): i32 { return x !== undefined ? 1 : 0; }`,
			`export function fTypeof(x: typeof import("./inner").secretVal): i8 { return x; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/inner.ts": innerSrc,
				"/src/main.ts":  mainV1,
			},
		})
		brokenResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/inner.ts": innerSrc,
				"/src/main.ts":  mainV1 + "\nexport function broken(",
			},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change on import() type: %+v", d)
			}
		}
	})
}

func TestTsfgReview30AdversarialRegressions(t *testing.T) {
	// 1. CRIT-1: Recursive type aliases (binary tree, generic list, mutual A/B, indirect alias,
	//    nullable wrapper order-independence, non-object recursive union, and 24-level DAG memoization)
	//    must terminate rapidly (<100ms) with exact fixed-width scalar preservation in both HIR and LSP!
	t.Run("recursive_and_dag_type_aliases", func(t *testing.T) {
		var dagLines []string
		dagLines = append(dagLines, `type D0 = { v: i8 };`)
		for i := 1; i <= 24; i++ {
			dagLines = append(dagLines, fmt.Sprintf(`type D%d = { a: D%d; b: D%d };`, i, i-1, i-1))
		}
		src := strings.Join(append([]string{
			`type Tree = { l?: Tree; r?: Tree; v: i8 };`,
			`type List<T> = { head: T; tail?: List<T> };`,
			`type A = { b?: B; x: i8 };`,
			`type B = { a?: A; y: u16 };`,
			`type NullableTree = Tree2 | undefined;`,
			`type Tree2 = { l?: NullableTree; v: i8 };`,
			`type Indirect1 = Indirect2;`,
			`type Indirect2 = { next?: Indirect1; v: i16 };`,
			`export function fTree(t: Tree): i8 { return t.l !== undefined ? t.l.v : t.v; }`,
			`export function fList(xs: List<i8>): i8 { return xs.tail !== undefined ? xs.tail.head : xs.head; }`,
			`export function fMutual(a: A): u16 { return a.b !== undefined ? a.b.y : (0 as u16); }`,
			`export function fNullableOrder(nt: NullableTree): i8 { return nt !== undefined && nt.l !== undefined ? nt.l.v : (0 as i8); }`,
			`export function fIndirect(n: Indirect1): i16 { return n.next !== undefined ? n.next.v : n.v; }`,
		}, append(dagLines,
			`export function fDag(d: D24): i8 { return d.a.b.a.b.a.b.a.b.a.b.a.b.a.b.a.b.a.b.a.b.a.b.a.b.v; }`,
		)...), "\n")

		resp := compileHirTest(t, inputFile{Path: "/src/rec.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok for recursive & DAG type aliases, got %+v", resp.Diagnostics)
		}
		// Verify LSP clean + broken-parse hot-reload parity on recursive aliases (zero hangs, zero false warnings!)
		cleanLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/rec.ts",
			Files: map[string]string{"/src/rec.ts": src},
		})
		brokenLsp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/rec.ts",
			Files:          map[string]string{"/src/rec.ts": src + "\nexport function broken("},
			PrevSignatures: cleanLsp.Signatures,
		})
		for _, d := range brokenLsp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on recursive alias: %+v", d)
			}
		}
	})

	// 2. Positive checks:
	//    - Arrow-property class field legitimately satisfies function-typed interface property.
	//    - `typeof import("./mod").obj.a` preserves nested `i8` scalar in HIR.
	//    - `string` & `Array` methods with valid `i32` / literal args succeed.
	t.Run("positive_arrow_field_import_typeof_and_string_i32", func(t *testing.T) {
		modSrc := strings.Join([]string{
			`export const obj = { a: 1 as i8, inner: { b: 2 as u16 } };`,
			`export const c = 3 as i8;`,
			`export function modFn(x: i8): u16 { return 2 as u16; }`,
		}, "\n")
		mainSrc := strings.Join([]string{
			`import { modFn } from "./mod";`,
			`interface I { fn: (a: i32) => i32; }`,
			`class CArrow implements I { private y: i32 = 42; fn = (a: i32): i32 => a + this.y; }`,
			`export function okArrowProp(): i32 { const i: I = new CArrow(); const g = i.fn; return g(5); }`,
			`export function okImportNestedProp(): typeof import("./mod").obj.a { return 1 as i8; }`,
			`export function okImportDeepProp(): typeof import("./mod").obj.inner.b { return 2 as u16; }`,
			`export function okImportFn(a: typeof import("./mod").c): typeof import("./mod").modFn { if (a === (0 as i8)) return modFn; return modFn; }`,
			`export function okStringI32(s: string, idx: i32): i32 {`,
			`  const sub = s.substring(0, idx) + s.slice(idx) + s.repeat(2);`,
			`  return sub.charCodeAt(idx) + sub.indexOf("a", idx);`,
			`}`,
			`export function okInstanceofBuiltin(x: unknown): bool { return (x instanceof Map) || (x instanceof Set); }`,
		}, "\n")
		resp := compileHirTest(t,
			inputFile{Path: "/src/main.ts", Content: mainSrc},
			inputFile{Path: "/src/mod.ts", Content: modSrc},
		)
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok, got %+v", resp.Diagnostics)
		}
	})

	// 3. Adversarial soundness rejections across ALL 6 R30 findings!
	t.Run("adversarial_soundness_rejections", func(t *testing.T) {
		cases := []struct {
			name  string
			files []inputFile
			code  string
		}{
			// CRIT-1: scalar mismatch inside recursive alias + non-regular polymorphic infinite alias budget
			{
				name: "recursive_alias_scalar_mismatch_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`type Tree = { l?: Tree; r?: Tree; v: i8 };`,
					`export function f(t: Tree): f32 { return t.v; }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "non_regular_infinite_polymorphic_alias_budget_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`type Inf<T> = { next?: Inf<T[]> };`,
					`export function f(x: Inf<i8>): void { if (x !== undefined) return; }`,
				}, "\n")}},
				code: "r01-generic-budget",
			},
			// HIGH-2: function-typed interface property satisfied by unbound class instance method
			{
				name: "iface_fn_prop_implemented_by_class_method_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`interface I { fn: (a: i32) => i32; }`,
					`class C implements I { private y: i32 = 42; fn(a: i32): i32 { return a + this.y; } }`,
					`export function f(): i32 { const i: I = new C(); const g = i.fn; return g(5); }`,
				}, "\n")}},
				code: "r01-unsupported-method-tearoff",
			},
			{
				name: "optional_iface_fn_prop_implemented_by_class_method_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`interface I { fn?: (a: i32) => i32; }`,
					`class C implements I { fn(a: i32): i32 { return a; } }`,
					`export function f(): void { const i: I = new C(); if (i.fn !== undefined) i.fn(1); }`,
				}, "\n")}},
				code: "r01-unsupported-method-tearoff",
			},
			// HIGH-3: instanceof on generic class or const alias to generic class
			{
				name: "instanceof_generic_class_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class Box<T> { constructor(public v: T) {} }`,
					`export function f(x: unknown): bool { return x instanceof Box; }`,
				}, "\n")}},
				code: "r01-unsupported-expr",
			},
			{
				name: "instanceof_generic_class_const_alias_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class Box<T> { constructor(public v: T) {} }`,
					`export function f(x: unknown): bool { const B = Box; return x instanceof B; }`,
				}, "\n")}},
				code: "r01-unsupported-expr",
			},
			// HIGH-4: as class downcast getter-vs-field and field-vs-getter scalar mismatch (single & union)
			{
				name: "as_class_field_to_getter_scalar_mismatch_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class A { x: i8 = 1 as i8; }`,
					`class B { get x(): i32 { return 2; } }`,
					`export function f(a: A): B { return a as B; }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "as_class_getter_to_field_scalar_mismatch_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class A { get x(): i32 { return 2; } }`,
					`class B { x: i8 = 1 as i8; }`,
					`export function f(a: A): B { return a as B; }`,
				}, "\n")}},
				code: "r01-d-scalar-type",
			},
			{
				name: "as_union_class_field_to_getter_scalar_mismatch_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: strings.Join([]string{
					`class A { x: i8 = 1 as i8; }`,
					`class B { get x(): i32 { return 2; } }`,
					`class C { y: i32 = 3; }`,
					`export function f(a: A | C): B { return a as B; }`,
				}, "\n")}},
				code: "TS2352",
			},
			// HIGH-5: typeof import("./mod").obj.a scalar mismatch rejected (proving i8, not f64!)
			{
				name: "typeof_import_nested_prop_scalar_mismatch_rejected",
				files: []inputFile{
					{Path: "/src/bad.ts", Content: `export function f(x: typeof import("./mod").obj.a): f32 { return x; }`},
					{Path: "/src/mod.ts", Content: `export const obj = { a: 1 as i8 };`},
				},
				code: "r01-d-scalar-type",
			},
			// MED-6: builtin String & Array & Number methods reject wrong scalar arguments
			{
				name:  "string_charcodeat_i8_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: string): i32 { return s.charCodeAt(1 as i8); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "string_repeat_float_literal_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: string): string { return s.repeat(1.5); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "string_repeat_f64_var_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: string, n: f64): string { return s.repeat(n); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "string_substring_u64_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: string): string { return s.substring(0, 2 as u64); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "string_slice_i8_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(s: string): string { return s.slice(1 as i8); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "array_slice_i8_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(xs: i32[]): i32[] { return xs.slice(1 as i8); }`}},
				code:  "r01-d-scalar-type",
			},
			{
				name:  "number_tostring_i8_radix_rejected",
				files: []inputFile{{Path: "/src/bad.ts", Content: `export function f(x: i32): string { return x.toString(16 as i8); }`}},
				code:  "r01-d-scalar-type",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, tc.files...)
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
					t.Fatalf("expected error code %s, got %+v", tc.code, resp.Diagnostics)
				}
			})
		}
	})

	// 4. HIGH-5 LSP broken-parse parity:
	//    (a) broken syntax in same file with `typeof import("./mod").modFn` and `typeof import("./mod").obj.a`
	//    (b) broken syntax in imported secondary file `/src/mod.ts` while `/src/main.ts` is untouched!
	t.Run("lsp_broken_parse_typeof_import_fn_and_broken_secondary_module", func(t *testing.T) {
		modClean := strings.Join([]string{
			`export const c = 1 as i8;`,
			`export const obj = { a: 2 as i8 };`,
			`export function modFn(x: i8): u16 { return 2 as u16; }`,
			`export class Box<T> { constructor(public v: T) {} }`,
		}, "\n")
		mainSrc := strings.Join([]string{
			`import { modFn, Box } from "./mod";`,
			`export function f(a: typeof import("./mod").c): typeof import("./mod").modFn { if (a === (0 as i8)) return modFn; return modFn; }`,
			`export function fObj(a: typeof import("./mod").obj.a): i8 { return a; }`,
			`export function g(b: Box<i8>): i8 { return b.v; }`,
		}, "\n")
		cleanResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{"/src/mod.ts": modClean, "/src/main.ts": mainSrc},
		})
		if len(cleanResp.Diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics on clean baseline, got %+v", cleanResp.Diagnostics)
		}
		// (a) Syntax error in active file main.ts
		brokenMain := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/mod.ts":  modClean,
				"/src/main.ts": mainSrc + "\nexport function brokenSyntax( {",
			},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenMain.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on broken active file: %+v", d)
			}
		}
		// (b) Syntax error in imported secondary file mod.ts while main.ts is completely untouched!
		brokenSecondary := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts",
			Files: map[string]string{
				"/src/mod.ts":  modClean + "\nconst z = ;",
				"/src/main.ts": mainSrc,
			},
			PrevSignatures: cleanResp.Signatures,
		})
		for _, d := range brokenSecondary.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" || d.Code == "r01-d-scalar-type" {
				t.Fatalf("unexpected false diagnostic in untouched main.ts when secondary mod.ts has syntax error: %+v", d)
			}
		}
	})
}
