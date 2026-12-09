// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 97-100).
package main

import (
	"context"
	"testing"
)

func TestTsfgReview97AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: Stripping Readonly<T> / DeepReadonly<T> into structural interfaces or inline object types
	// exposing container-held mutating closures is rejected across calls, vars, casts, maps, and shallow Readonly.
	t.Run("strip_readonly_to_structural_interface_container_closures", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "named_iface_deep",
				src: `interface IReadFns { readonly fns: ReadonlyArray<() => void>; }
class Box {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
function run(v: IReadFns): void { v.fns[0](); }
export function bad(b: DeepReadonly<Box>): void { run(b); }`,
			},
			{
				name: "inline_struct_type_deep",
				src: `class Box {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
function run(v: { readonly fns: ReadonlyArray<() => void> }): void { v.fns[0](); }
export function bad(b: DeepReadonly<Box>): void { run(b); }`,
			},
			{
				name: "explicit_cast_iface",
				src: `interface IReadFns { readonly fns: ReadonlyArray<() => void>; }
class Box {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
export function bad(b: DeepReadonly<Box>): void { (b as IReadFns).fns[0](); }`,
			},
			{
				name: "readonly_map_iface",
				src: `interface IReadMap { readonly mp: ReadonlyMap<string, () => void>; }
class Box {
  x: i32 = 0 as i32;
  mp: Map<string, () => void> = new Map<string, () => void>();
  constructor() { this.mp.set("k", () => { this.x += 1 as i32; }); }
}
function run(v: IReadMap): void { const fn = v.mp.get("k"); if (fn !== undefined) { fn(); } }
export function bad(b: DeepReadonly<Box>): void { run(b); }`,
			},
			{
				name: "shallow_readonly_iface",
				src: `interface IReadFns { readonly fns: ReadonlyArray<() => void>; }
class Box {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
function run(v: IReadFns): void { v.fns[0](); }
export function bad(b: Readonly<Box>): void { run(b); }`,
			},
			{
				name: "strip_to_var_decl",
				src: `interface IReadFns { readonly fns: ReadonlyArray<() => void>; }
class Box {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
export function bad(b: DeepReadonly<Box>): void { const v: IReadFns = b; v.fns[0](); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r97_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive controls: structural interface exposing only pure scalar fields or pure closure containers stays allowed.
		okSrc := `interface IReadX { readonly x: i32; }
interface IReadPure { readonly pureFns: ReadonlyArray<() => i32>; }
export class Box {
  x: i32 = 5 as i32;
  fns: Array<() => void> = [];
  pureFns: Array<() => i32> = [];
  constructor() {
    this.fns.push(() => { this.x += 1 as i32; });
    this.pureFns.push(() => this.x);
  }
}
function readX(v: IReadX): i32 { return v.x; }
function readPure(v: IReadPure): i32 { return v.pureFns[0](); }
export function ok(b: DeepReadonly<Box>): i32 { return readX(b) + readPure(b); }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r97_h1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected IReadX and IReadPure projections on DeepReadonly<Box> to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 2. HIGH-2: Getters and methods returning `[this.mutFn]` / `[localFn]` / tuple-wrapped indirect closures
	// are rejected in HIR and filtered out of LSP completion under DeepReadonly<T>.
	t.Run("getters_and_methods_returning_wrapped_indirect_mutating_closures", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "getter_local_alias_array",
				src: `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { const fn = this.mutFn; return [fn]; }
}
export function bad(b: DeepReadonly<Box>): void { b.fns[0](); }`,
			},
			{
				name: "getter_field_closure_array",
				src: `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { return [this.mutFn]; }
}
export function bad(b: DeepReadonly<Box>): void { b.fns[0](); }`,
			},
			{
				name: "method_local_alias_array",
				src: `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  getFns(): ReadonlyArray<() => void> { const f = this.mutFn; return [f]; }
}
export function bad(b: DeepReadonly<Box>): void { b.getFns()[0](); }`,
			},
			{
				name: "getter_tuple_literal",
				src: `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  get pair(): readonly [i32, () => void] { return [this.x, this.mutFn]; }
}
export function bad(b: DeepReadonly<Box>): void { b.pair[1](); }`,
			},
			{
				name: "getter_local_pushed_array",
				src: `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { const f = this.mutFn; const a: Array<() => void> = []; a.push(f); return a; }
}
export function bad(b: DeepReadonly<Box>): void { b.fns[0](); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r97_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}

		// LSP completion filters out badFns1 and badFns2 while keeping pureVal and x.
		lspSrc := `class Box {
  x: i32 = 0 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  get badFns1(): ReadonlyArray<() => void> { const fn = this.mutFn; return [fn]; }
  get badFns2(): ReadonlyArray<() => void> { return [this.mutFn]; }
  get pureVal(): i32 { return this.x; }
}
export function f(b: DeepReadonly<Box>): void {
  b.
}`
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r97_h2_lsp.ts", Line: 8, Character: 4,
			Files: map[string]string{"/src/r97_h2_lsp.ts": lspSrc},
		})
		labels := map[string]bool{}
		for _, it := range comp.Completions {
			labels[it.Label] = true
		}
		if labels["badFns1"] || labels["badFns2"] {
			t.Fatalf("expected badFns1 and badFns2 to be filtered from DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
		if !labels["pureVal"] || !labels["x"] {
			t.Fatalf("expected pureVal and x in DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
	})

	// 3. MEDIUM-3: Pure `this`-returning arrow fields and container closures succeed on `DeepReadonly<T>`,
	// remain deeply readonly on the returned `Box`, and stay rejected on shallow `Readonly<T>`.
	t.Run("pure_this_returning_arrow_fields_and_container_closures_on_deep_readonly", func(t *testing.T) {
		okSrc := `export class Box {
  x: i32 = 7 as i32;
  getSelf: () => Box = (): Box => this;
  pureFns: Array<() => Box> = [];
  constructor() { this.pureFns.push((): Box => this); }
}
export function ok(b: DeepReadonly<Box>): i32 {
  return b.getSelf().x + b.pureFns[0]().x;
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r97_m3_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure this-returning arrow field and container closure on DeepReadonly<Box> to succeed, got %+v", rOk.Diagnostics)
		}

		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "deep_arrow_write_returned_self",
				src: `class Box { x: i32 = 0 as i32; getSelf: () => Box = (): Box => this; }
export function bad(b: DeepReadonly<Box>): void { b.getSelf().x = 1 as i32; }`,
			},
			{
				name: "deep_cont_write_returned_self",
				src: `class Box { x: i32 = 0 as i32; pureFns: Array<() => Box> = []; constructor() { this.pureFns.push((): Box => this); } }
export function bad(b: DeepReadonly<Box>): void { b.pureFns[0]().x = 1 as i32; }`,
			},
			{
				name: "shallow_arrow_self_leak",
				src: `class Box { x: i32 = 0 as i32; getSelf: () => Box = (): Box => this; }
export function bad(b: Readonly<Box>): void { b.getSelf().x = 1 as i32; }`,
			},
			{
				name: "shallow_cont_self_leak",
				src: `class Box { x: i32 = 0 as i32; pureFns: Array<() => Box> = []; constructor() { this.pureFns.push((): Box => this); } }
export function bad(b: Readonly<Box>): void { b.pureFns[0]().x = 1 as i32; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r97_m3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
		}

		// LSP completion keeps getSelf on DeepReadonly<Box> while filtering it on shallow Readonly<Box>.
		lspSrc := `class Box {
  x: i32 = 0 as i32;
  getSelf: () => Box = (): Box => this;
}
export function fDeep(b: DeepReadonly<Box>): void {
  b.
}
export function fShallow(b: Readonly<Box>): void {
  b.
}`
		deepComp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r97_m3_lsp.ts", Line: 5, Character: 4,
			Files: map[string]string{"/src/r97_m3_lsp.ts": lspSrc},
		})
		deepLabels := map[string]bool{}
		for _, it := range deepComp.Completions {
			deepLabels[it.Label] = true
		}
		if !deepLabels["getSelf"] {
			t.Fatalf("expected getSelf in DeepReadonly<Box> completions, got %+v", deepComp.Completions)
		}
		shallowComp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r97_m3_lsp.ts", Line: 8, Character: 4,
			Files: map[string]string{"/src/r97_m3_lsp.ts": lspSrc},
		})
		shallowLabels := map[string]bool{}
		for _, it := range shallowComp.Completions {
			shallowLabels[it.Label] = true
		}
		if shallowLabels["getSelf"] {
			t.Fatalf("expected getSelf to be filtered from shallow Readonly<Box> completions, got %+v", shallowComp.Completions)
		}
	})
}

func TestTsfgReview98AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: Readonly<T> / DeepReadonly<T> protection cannot be stripped into structural interfaces
	// across function return covariance, param contravariance, callback assignment, default params,
	// ternary/nullish branches, or nested structural wrappers.
	t.Run("readonly_strip_fn_variance_defaults_conditionals_and_wrappers", func(t *testing.T) {
		prefix := `interface IReadFns { readonly fns: ReadonlyArray<() => void>; }
class Box {
  x: i32 = 1 as i32;
  mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { return [this.mutFn]; }
}
`
		badCases := []struct {
			name string
			body string
		}{
			{
				name: "fn_return_covariance",
				body: `export function main(): i32 {
  const b: DeepReadonly<Box> = new Box();
  const mk: () => IReadFns = (): DeepReadonly<Box> => b;
  mk().fns[0]();
  return b.x;
}`,
			},
			{
				name: "fn_param_contravariance",
				body: `export function main(): i32 {
  const b: DeepReadonly<Box> = new Box();
  const f: (x: DeepReadonly<Box>) => void = (v: IReadFns): void => { v.fns[0](); };
  f(b);
  return b.x;
}`,
			},
			{
				name: "fn_callback_bridge",
				body: `export function main(): i32 {
  const b: DeepReadonly<Box> = new Box();
  const f: (x: IReadFns) => void = (v: IReadFns): void => { v.fns[0](); };
  const f2: (x: DeepReadonly<Box>) => void = f;
  f2(b);
  return b.x;
}`,
			},
			{
				name: "default_param_value",
				body: `export function main(): i32 {
  const b: DeepReadonly<Box> = new Box();
  const run = (v: IReadFns = b): void => { v.fns[0](); };
  run();
  return b.x;
}`,
			},
			{
				name: "ternary_contextualized",
				body: `export function main(flag: bool): i32 {
  const b: DeepReadonly<Box> = new Box();
  const other: IReadFns = { fns: [] };
  const v1: IReadFns = flag ? b : other;
  v1.fns[0]();
  return b.x;
}`,
			},
			{
				name: "nullish_contextualized",
				body: `export function main(maybe: DeepReadonly<Box> | null): i32 {
  const other: IReadFns = { fns: [] };
  const v2: IReadFns = maybe ?? other;
  v2.fns[0]();
  return 0 as i32;
}`,
			},
			{
				name: "nested_structural_wrapper",
				body: `export function main(): i32 {
  const b: DeepReadonly<Box> = new Box();
  const o1 = { inner: b };
  const o2: { readonly inner: IReadFns } = o1;
  o2.inner.fns[0]();
  return b.x;
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r98_h1_" + tc.name + ".ts", Content: prefix + tc.body})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 2. HIGH-2: Object spread `{ ...b }` must not strip Readonly<T> / DeepReadonly<T> to expose
	// `this`-mutating arrow properties or container closures, while spreading pure scalar objects remains valid.
	t.Run("object_spread_readonly_mutating_closures", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "deep_spread_mut_arrow",
				src: `class Box { x: i32 = 1 as i32; mutFn = (): void => { this.x += 1 as i32; }; }
export function main(): i32 { const b: DeepReadonly<Box> = new Box(); const s = { ...b }; s.mutFn(); return b.x; }`,
			},
			{
				name: "shallow_spread_mut_arrow",
				src: `class Box { x: i32 = 1 as i32; mutFn = (): void => { this.x += 1 as i32; }; }
export function main(): i32 { const b: Readonly<Box> = new Box(); const s = { ...b }; s.mutFn(); return b.x; }`,
			},
			{
				name: "deep_spread_mut_container_field",
				src: `class Box {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
export function main(): i32 { const b: DeepReadonly<Box> = new Box(); const s = { ...b }; s.fns[0](); return b.x; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r98_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive controls: spreading a readonly plain-data object or overwriting the mutating arrow property remains valid.
		okSrc := `class Point { x: i32 = 1 as i32; y: i32 = 2 as i32; }
class Box { x: i32 = 1 as i32; mutFn = (): void => { this.x += 1 as i32; }; }
export function ok(p: DeepReadonly<Point>, b: DeepReadonly<Box>): i32 {
  const cp = { ...p };
  cp.x = 9 as i32;
  const safe = { ...b, mutFn: (): void => {} };
  safe.mutFn();
  return cp.x + safe.x;
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r98_h2_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure spread & overridden spread to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 3. HIGH-3: Getters/methods passing `this`-mutating closures to helper calls (`wrapFns`, `makeArr`, `invokeNow`, `forEach`)
	// are rejected in HIR/LSP diagnostics and filtered from DeepReadonly<T> LSP completion.
	t.Run("getters_and_methods_passing_mutating_closures_to_helpers", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "getter_wrapFns",
				src: `function wrapFns(fn: () => void): ReadonlyArray<() => void> { return [fn]; }
class Box {
  x: i32 = 1 as i32;
  mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { return wrapFns(this.mutFn); }
}
export function main(): i32 { const b: DeepReadonly<Box> = new Box(); b.fns[0](); return b.x; }`,
			},
			{
				name: "getter_makeArr",
				src: `function makeArr(fn: () => void): ReadonlyArray<() => void> {
  const arr: Array<() => void> = [];
  arr.push(fn);
  return arr;
}
class Box {
  x: i32 = 1 as i32;
  mutFn = (): void => { this.x += 1 as i32; };
  get fns(): ReadonlyArray<() => void> { return makeArr(this.mutFn); }
}
export function main(): i32 { const b: DeepReadonly<Box> = new Box(); b.fns[0](); return b.x; }`,
			},
			{
				name: "method_invokeNow",
				src: `function invokeNow(fn: () => void): void { fn(); }
class Box {
  x: i32 = 1 as i32;
  mutFn = (): void => { this.x += 1 as i32; };
  sneaky(): i32 { invokeNow(this.mutFn); return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "method_local_array_forEach_mutates_this",
				src: `class Box {
  x: i32 = 1 as i32;
  sneaky(): i32 { const xs: Array<i32> = [1 as i32]; xs.forEach((_v: i32) => { this.x += 1 as i32; }); return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r98_h3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}

		// Positive control: helper wrapping pure closures stays allowed.
		okSrc := `function wrapPure(fn: () => i32): ReadonlyArray<() => i32> { return [fn]; }
export class Box {
  x: i32 = 5 as i32;
  pureFn = (): i32 => this.x;
  get pureFns(): ReadonlyArray<() => i32> { return wrapPure(this.pureFn); }
}
export function ok(b: DeepReadonly<Box>): i32 { return b.pureFns[0](); }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r98_h3_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected wrapPure(this.pureFn) getter on DeepReadonly<Box> to succeed, got %+v", rOk.Diagnostics)
		}

		// LSP completion hides `fns` (wrapFns(this.mutFn)) while keeping `pureFn` and `x`.
		lspSrc := `function wrapFns(fn: () => void): ReadonlyArray<() => void> { return [fn]; }
class Box {
  x: i32 = 1 as i32;
  mutFn = (): void => { this.x += 1 as i32; };
  pureFn = (): i32 => this.x;
  get fns(): ReadonlyArray<() => void> { return wrapFns(this.mutFn); }
}
export function main(b: DeepReadonly<Box>): void {
  b.
}`
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r98_h3_lsp.ts", Line: 8, Character: 4,
			Files: map[string]string{"/src/r98_h3_lsp.ts": lspSrc},
		})
		labels := map[string]bool{}
		for _, it := range comp.Completions {
			labels[it.Label] = true
		}
		if labels["fns"] || labels["mutFn"] {
			t.Fatalf("expected fns and mutFn to be filtered from DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
		if !labels["pureFn"] || !labels["x"] {
			t.Fatalf("expected pureFn and x in DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
	})
}

func TestTsfgReview99AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: DeepReadonly<T> stripping through source getter matched to target readonly structural property/getter/method.
	t.Run("deep_readonly_strip_via_source_getter", func(t *testing.T) {
		prefix := `class Inner {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
}
class Outer {
  inner: Inner = new Inner();
  get gInner(): Inner { return this.inner; }
  getInner(): Inner { return this.inner; }
}
interface IView { readonly gInner: { readonly fns: ReadonlyArray<() => void> }; }
interface IViewGetter { get gInner(): { readonly fns: ReadonlyArray<() => void> }; }
interface IViewMethod { getInner(): { readonly fns: ReadonlyArray<() => void> }; }
`
		badCases := []struct {
			name string
			body string
		}{
			{
				name: "var_decl_getter_field",
				body: `export function bad(b: DeepReadonly<Outer>): i32 { const v: IView = b; v.gInner.fns[0](); return b.inner.x; }`,
			},
			{
				name: "explicit_cast_getter_field",
				body: `export function bad(b: DeepReadonly<Outer>): i32 { const v = b as IView; v.gInner.fns[0](); return b.inner.x; }`,
			},
			{
				name: "nested_wrapper_getter_field",
				body: `class Host { outer: Outer = new Outer(); }
export function bad(h: DeepReadonly<Host>): i32 { const v: { readonly outer: IView } = h; v.outer.gInner.fns[0](); return h.outer.inner.x; }`,
			},
			{
				name: "target_getter_projection",
				body: `export function bad(b: DeepReadonly<Outer>): i32 { const v: IViewGetter = b; v.gInner.fns[0](); return b.inner.x; }`,
			},
			{
				name: "target_method_projection",
				body: `export function bad(b: DeepReadonly<Outer>): i32 { const v: IViewMethod = b; v.getInner().fns[0](); return b.inner.x; }`,
			},
			{
				name: "self_getter_projection",
				body: `class Box {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
  get self(): Box { return this; }
}
export function bad(b: DeepReadonly<Box>): i32 { const v: { readonly self: { readonly fns: ReadonlyArray<() => void> } } = b; v.self.fns[0](); return b.x; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r99_h1_" + tc.name + ".ts", Content: prefix + tc.body})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: getter projected onto pure scalar structural view stays valid.
		okSrc := prefix + `interface IPureView { readonly gInner: { readonly x: i32 }; }
export function ok(b: DeepReadonly<Outer>): i32 { const v: IPureView = b; return v.gInner.x; }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r99_h1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure getter projection to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 2. HIGH-2: Methods & getters invoking `this`-mutating closures via Array HOFs or `for...of` (Array/Set/Map)
	// are rejected in HIR/LSP diagnostics and filtered from DeepReadonly<T> LSP completion.
	t.Run("hof_and_for_of_invoking_mutating_closures_in_methods_and_getters", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "local_arr_forEach",
				src: `class Box {
  x: i32 = 1 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  sneaky(): i32 { const xs: Array<() => void> = [this.mutFn]; xs.forEach((f) => { f(); }); return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "local_arr_forOf",
				src: `class Box {
  x: i32 = 1 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  sneaky(): i32 { const xs: Array<() => void> = [this.mutFn]; for (const f of xs) { f(); } return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "field_arr_map_some_reduce",
				src: `class Box {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
  sneaky(): i32 { this.fns.some((f) => { f(); return true; }); return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "field_arr_reduce",
				src: `class Box {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
  sneaky(): i32 { return this.fns.reduce((acc: i32, f) => { f(); return acc; }, 0 as i32); }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "field_set_forOf",
				src: `class Box {
  x: i32 = 1 as i32;
  st: Set<() => void> = new Set<() => void>();
  constructor() { this.st.add(() => { this.x += 1 as i32; }); }
  sneaky(): i32 { for (const f of this.st) { f(); } return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "field_map_forOf",
				src: `class Box {
  x: i32 = 1 as i32;
  mp: Map<string, () => void> = new Map<string, () => void>();
  constructor() { this.mp.set("k", () => { this.x += 1 as i32; }); }
  sneaky(): i32 { for (const [_k, f] of this.mp) { f(); } return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky(); }`,
			},
			{
				name: "getter_forEach",
				src: `class Box {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns.push(() => { this.x += 1 as i32; }); }
  get sneaky(): i32 { this.fns.forEach((f) => { f(); }); return this.x; }
}
export function main(b: DeepReadonly<Box>): i32 { return b.sneaky; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r99_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}

		// Positive control: pure closures invoked via forEach and for..of remain allowed.
		okSrc := `export class Box {
  x: i32 = 5 as i32;
  private pureFn = (): i32 => this.x;
  fns: Array<() => i32> = [];
  constructor() { this.fns.push(() => this.x); }
  okForEach(): i32 { let s: i32 = 0 as i32; const xs: Array<() => i32> = [this.pureFn]; xs.forEach((f) => { s += f(); }); return s; }
  okForOf(): i32 { let s: i32 = 0 as i32; for (const f of this.fns) { s += f(); } return s; }
}
export function ok(b: DeepReadonly<Box>): i32 { return b.okForEach() + b.okForOf(); }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r99_h2_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure forEach and for..of closures to succeed, got %+v", rOk.Diagnostics)
		}

		// LSP completion filters out sneakyForEach & sneakyForOf while keeping pure and x.
		lspSrc := `class Box {
  x: i32 = 1 as i32;
  private mutFn = (): void => { this.x += 1 as i32; };
  sneakyForEach(): i32 { const xs: Array<() => void> = [this.mutFn]; xs.forEach((f) => { f(); }); return this.x; }
  sneakyForOf(): i32 { const xs: Array<() => void> = [this.mutFn]; for (const f of xs) { f(); } return this.x; }
  pure(): i32 { return this.x; }
}
export function main(b: DeepReadonly<Box>): void {
  b.
}`
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r99_h2_lsp.ts", Line: 8, Character: 4,
			Files: map[string]string{"/src/r99_h2_lsp.ts": lspSrc},
		})
		labels := map[string]bool{}
		for _, it := range comp.Completions {
			labels[it.Label] = true
		}
		if labels["sneakyForEach"] || labels["sneakyForOf"] {
			t.Fatalf("expected sneakyForEach and sneakyForOf to be filtered from DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
		if !labels["pure"] || !labels["x"] {
			t.Fatalf("expected pure and x in DeepReadonly<Box> completions, got %+v", comp.Completions)
		}
	})

	// 3. LOW-3: Explicit missing `req.File` in `--tsfg-lsp-v1` returns error instead of silently falling back to `paths[0]`.
	t.Run("lsp_explicit_missing_file_returns_error", func(t *testing.T) {
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/missing.ts",
			Files: map[string]string{
				"/src/u.ts": `export function f(): i32 { return 1 as i32; }`,
			},
		})
		if resp.Status != "error" {
			t.Fatalf("expected error for explicit missing req.File, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})
}

func TestTsfgReview100AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH: Empty, root, directory-only, or file-vs-directory colliding virtual paths return clean r01-d-input
	// diagnostics without panicking in vfstest.FromMap (in both HIR and LSP).
	t.Run("invalid_and_colliding_virtual_paths_no_panic", func(t *testing.T) {
		badRequests := []struct {
			name string
			req  tsfgHirRequest
		}{
			{
				name: "empty_path",
				req: tsfgHirRequest{
					RootFile: "a.ts",
					Files: []inputFile{
						{Path: "", Content: "export const x: i32 = 1;"},
						{Path: "a.ts", Content: "export const y: i32 = 2;"},
					},
				},
			},
			{
				name: "dot_path",
				req: tsfgHirRequest{
					RootFile: "a.ts",
					Files: []inputFile{
						{Path: ".", Content: "export const x: i32 = 1;"},
						{Path: "a.ts", Content: "export const y: i32 = 2;"},
					},
				},
			},
			{
				name: "slash_root_path",
				req: tsfgHirRequest{
					RootFile: "a.ts",
					Files: []inputFile{
						{Path: "/", Content: "export const x: i32 = 1;"},
						{Path: "a.ts", Content: "export const y: i32 = 2;"},
					},
				},
			},
			{
				name: "posix_dir_file_collision",
				req: tsfgHirRequest{
					RootFile: "foo/bar.ts",
					Files: []inputFile{
						{Path: "foo", Content: "export const x: i32 = 1;"},
						{Path: "foo/bar.ts", Content: "export const y: i32 = 2;"},
					},
				},
			},
			{
				name: "posix_dir_file_collision_reversed",
				req: tsfgHirRequest{
					RootFile: "foo/bar.ts",
					Files: []inputFile{
						{Path: "foo/bar.ts", Content: "export const y: i32 = 2;"},
						{Path: "foo", Content: "export const x: i32 = 1;"},
					},
				},
			},
			{
				name: "windows_dir_file_collision",
				req: tsfgHirRequest{
					RootFile: `C:\src\a.ts`,
					Files: []inputFile{
						{Path: `C:\src`, Content: "export const x: i32 = 1;"},
						{Path: `C:\src\a.ts`, Content: "export const y: i32 = 2;"},
					},
				},
			},
		}
		for _, tc := range badRequests {
			r := compileTsfgHirV1(context.Background(), tc.req)
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-input") {
				t.Fatalf("%s: expected clean r01-d-input error, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
			filesMap := map[string]string{}
			for _, f := range tc.req.Files {
				filesMap[f.Path] = f.Content
			}
			lspResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: tc.req.RootFile, Files: filesMap,
			})
			if lspResp.Status == "" {
				t.Fatalf("%s: expected valid LSP response, got empty status", tc.name)
			}
		}
	})

	// 2. MEDIUM: `--tsfg-lsp-v1` returns status="error" when explicit req.File is missing, even if other files produce preDiags.
	t.Run("lsp_missing_file_ignores_unrelated_prediags", func(t *testing.T) {
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "missing.ts", Line: 0, Character: 0,
			Files: map[string]string{
				"a.ts":   "export const x: i32 = 1;",
				"./a.ts": "export const x: i32 = 2;",
			},
		})
		if r1.Status != "error" {
			t.Fatalf("expected error for missing hover file with duplicate sibling, got %+v", r1)
		}
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "missing.ts",
			Files: map[string]string{
				"a.js": "export const x = 1;",
				"b.ts": "export const y: i32 = 2;",
			},
		})
		if r2.Status != "error" {
			t.Fatalf("expected error for missing diagnostics file with unrelated js sibling, got %+v", r2)
		}
		// Positive control: explicitly requesting diagnostics on the forbidden .js file itself still reports r01-forbid-js-file.
		r3 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "a.js",
			Files: map[string]string{"a.js": "export const x = 1;"},
		})
		if r3.Status != "ok" || len(r3.Diagnostics) == 0 || r3.Diagnostics[0].Code != "r01-forbid-js-file" {
			t.Fatalf("expected r01-forbid-js-file for explicit a.js diagnostics, got %+v", r3)
		}
	})

	// 3. MEDIUM: Fresh numeric literal unions (`const k = c ? 1 : 0`, inline `c ? 1 : 0`, `c ? 1.0 : 2.0`, shift counts)
	// succeed in binary/shift operations when all arms fit, while rejecting float-spelled arms in int ops & out-of-range arms.
	t.Run("fresh_numeric_literal_unions_in_binary_and_shift_ops", func(t *testing.T) {
		okSrc := `export function f1(a: i32, c: bool): i32 { const k = c ? 1 : 0; return a + k; }
export function f2(a: i32, c: bool): i32 { return a + (c ? 1 : 0); }
export function f3(a: f32, c: bool): f32 { return a + (c ? 1.0 : 2.0); }
export function f4(a: i32, c: bool): i32 { const s = c ? 1 : 2; return a << s; }
export function f5(a: i32, c: bool): i32 { return a << (c ? 1 : 2); }
export function f6(a: f32, c: bool) { const r = a + (c ? 1.0 : 2.0); return r; }
export function f7(a: f32, c: bool): bool { return a < (c ? 1.0 : 2.0); }
export function f8(a: i8, c: bool): i8 { return (c ? 1 : 2) + a; }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r100_m3_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected fresh numeric literal unions in binary/shift ops to succeed, got %+v", rOk.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "float_arm_in_int_add",
				src:  `export function f(a: i32, c: bool): i32 { return a + (c ? 1.0 : 0); }`,
			},
			{
				name: "const_float_union_in_int_add",
				src:  `export function f(a: i32, c: bool): i32 { const k = c ? 1.0 : 2.0; return a + k; }`,
			},
			{
				name: "out_of_range_i8_arm",
				src:  `export function f(a: i8, c: bool): i8 { return a + (c ? 1 : 200); }`,
			},
			{
				name: "float_shift_count_union",
				src:  `export function f(a: i32, c: bool): i32 { return a << (c ? 1.0 : 2); }`,
			},
			{
				name: "u32_shift_count_union",
				src:  `export function f(a: i32, c: bool): i32 { return a << (c ? (1 as u32) : (2 as u32)); }`,
			},
			{
				name: "const_i32_union_with_i8",
				src:  `export function f(a: i8, c: bool): i8 { const k = c ? 1 : 0; return a + k; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r100_m3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
		}
	})
}
