// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 89-92).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTsfgReview89AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. CRITICAL-1: Span borrow escape via interface implemented by both a concrete class and an object literal.
	t.Run("span_escape_interface_class_and_objlit", func(t *testing.T) {
		badSrc := `interface Sink { send(cb: () => i32): void; }
class SafeSink implements Sink { send(cb: () => i32): void {} }
const saved: (() => i32)[] = [];
const badSink: Sink = {
  send: (cb: () => i32): void => { saved.push(cb); }
};
export function badHelper(s: Sink, arr: i32[]): void {
  const sp: ReadSpan<i32> = arr;
  s.send(() => sp[0]);
}
export function main(arr: i32[]): void {
  badHelper(badSink, arr);
}`
		rBad := compileHirTest(t, inputFile{Path: "/src/r89_c1_bad.ts", Content: badSrc})
		if rBad.Status != "error" || !hasCode(rBad.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape when interface has both SafeSink class and escaping badSink object literal, got status=%s diags=%+v", rBad.Status, rBad.Diagnostics)
		}

		// Method-shorthand object literal + disjoint array element type (f32[] vs (() => i32)[]) must also emit r01-span-escape.
		badMethodSrc := `interface Sink { send(cb: () => f32): void; }
class SafeSink implements Sink { send(cb: () => f32): void { cb(); } }
const saved: (() => f32)[] = [];
const badMethodSink: Sink = {
  send(cb: () => f32): void { saved.push(cb); }
};
export function badHelper(s: Sink, arr: f32[]): void {
  const sp: ReadSpan<f32> = arr;
  s.send(() => sp[0]);
}
export function main(arr: f32[]): void {
  badHelper(badMethodSink, arr);
}`
		if rBadM := compileHirTest(t, inputFile{Path: "/src/r89_c1_bad_method.ts", Content: badMethodSrc}); rBadM.Status != "error" || !hasCode(rBadM.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape for method-shorthand object literal, got status=%s diags=%+v", rBadM.Status, rBadM.Diagnostics)
		}

		// Synchronous callback invoked by an arrow-property object literal must also catch active-borrow mutation conflicts.
		badConflictSrc := `interface Sink { send(cb: () => i32): void; }
class SafeSink implements Sink { send(cb: () => i32): void { cb(); } }
const safeObj: Sink = {
  send: (cb: () => i32): void => { cb(); }
};
export function conflictHelper(s: Sink, arr: i32[]): i32 {
  const sp: ReadSpan<i32> = arr;
  s.send(() => { arr.push(1); return 0; });
  return sp[0];
}
export function main(arr: i32[]): i32 {
  return conflictHelper(safeObj, arr);
}`
		if rConf := compileHirTest(t, inputFile{Path: "/src/r89_c1_conflict.ts", Content: badConflictSrc}); rConf.Status != "error" || !hasCode(rConf.Diagnostics, "r01-span-borrow-conflict") {
			t.Fatalf("expected r01-span-borrow-conflict when object-literal sync callback mutates borrowed arr, got status=%s diags=%+v", rConf.Status, rConf.Diagnostics)
		}

		// Positive control: SafeSink class + non-escaping safeObj object literal both succeed.
		okSrc := `interface Sink { send(cb: () => i32): void; }
class SafeSink implements Sink { send(cb: () => i32): void { cb(); } }
const safeObj: Sink = {
  send: (cb: () => i32): void => { cb(); }
};
export function okHelper(s: Sink, arr: i32[]): void {
  const sp: ReadSpan<i32> = arr;
  s.send(() => sp[0]);
}
export function main(arr: i32[]): void {
  okHelper(safeObj, arr);
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r89_c1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected non-escaping SafeSink + safeObj to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 2. HIGH-2: Pre-super() CFG soundness (nested parent stays fresh after inner escapes; factory call returning closure capturing cb).
	t.Run("pre_super_nested_escape_and_factory_return", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "nested_2d_inner_escape_then_outer_push",
				src: `declare function saveArr(arr: (() => i32)[]): void;
class Base { constructor() {} }
export class D extends Base {
  b: i32 = 7;
  constructor() {
    const inner: (() => i32)[] = [];
    const outer: (() => i32)[][] = [inner];
    saveArr(inner);
    outer[0].push(() => this.b);
    super();
  }
}`,
			},
			{
				name: "nested_3d_inner_escape_then_outer_push",
				src: `declare function saveArr(arr: (() => i32)[]): void;
class Base { constructor() {} }
export class D extends Base {
  b: i32 = 7;
  constructor() {
    const inner: (() => i32)[] = [];
    const mid: (() => i32)[][] = [inner];
    const outer: (() => i32)[][][] = [mid];
    saveArr(inner);
    outer[0][0].push(() => this.b);
    super();
  }
}`,
			},
			{
				name: "factory_call_escaped_then_cb_reassigned",
				src: `declare function save(cb: () => i32): void;
class Base { constructor() {} }
export class D extends Base {
  b: i32 = 7;
  constructor() {
    let cb: () => i32 = () => 1;
    const mk = (): (() => i32) => () => cb();
    save(mk());
    cb = () => this.b;
    super();
  }
}`,
			},
			{
				name: "factory_box_call_escaped_then_cb_reassigned",
				src: `interface Box { f: () => i32; }
declare function saveBox(b: Box): void;
class Base { constructor() {} }
export class D extends Base {
  b: i32 = 7;
  constructor() {
    let cb: () => i32 = () => 1;
    const mk = (): Box => ({ f: () => cb() });
    saveBox(mk());
    cb = () => this.b;
    super();
  }
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r89_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-ctor-super") {
				t.Fatalf("%s: expected r01-ctor-super, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 3. HIGH-3: Readonly<I> self-capturing closure bypasses via prop_set, closure var in objlit, and cross-frame holder alias (HIR + LSP).
	t.Run("readonly_prop_set_closure_var_and_cross_frame_alias", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "prop_set_closure",
				src: `interface I { x: i32; inc: () => void; pure: () => i32; }
export function test(): void {
  const box: I = { x: 0 as i32, inc: (): void => {}, pure: (): i32 => 0 as i32 };
  box.inc = (): void => { box.x = (box.x + (1 as i32)) as i32; };
  const r: Readonly<I> = box;
  r.inc();
}`,
			},
			{
				name: "closure_var_in_objlit",
				src: `interface I { x: i32; inc: () => void; pure: () => i32; }
export function test(): void {
  let box: I = { x: 0 as i32, inc: (): void => {}, pure: (): i32 => 0 as i32 };
  const mutFn = (): void => { box.x = (box.x + (1 as i32)) as i32; };
  box = { x: 0 as i32, inc: mutFn, pure: (): i32 => box.x };
  const r: Readonly<I> = box;
  r.inc();
}`,
			},
			{
				name: "cross_frame_inner_holder_alias",
				src: `interface I { x: i32; inc: () => void; pure: () => i32; }
class Holder { item: I = { x: 0 as i32, inc: (): void => {}, pure: (): i32 => 0 as i32 }; }
export function test(): void {
  const h = new Holder();
  const init = (): void => {
    const innerAlias = h;
    innerAlias.item = { x: 0 as i32, inc: (): void => { h.item.x = (h.item.x + (1 as i32)) as i32; }, pure: (): i32 => h.item.x };
  };
  init();
  const r: Readonly<I> = h.item;
  r.inc();
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r89_h3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<I> mutation error, got ok", tc.name)
			}
			// Verify LSP completion on `r.` also omits `inc` and retains `pure` and `x`.
			lspSrc := strings.Replace(tc.src, "r.inc();", "r.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.Index(l, "r."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r89_h3_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r89_h3_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasInc, hasPure, hasX := false, false, false
			for _, it := range comp.Completions {
				switch it.Label {
				case "inc":
					hasInc = true
				case "pure":
					hasPure = true
				case "x":
					hasX = true
				}
			}
			if hasInc || !hasPure || !hasX {
				t.Fatalf("%s: expected LSP completion on r. to omit inc and keep pure+x, got %+v", tc.name, comp.Completions)
			}
		}
	})

	// 4. HIGH-4: Generic call arg inference & lspHover must not fabricate `f64`/`any` or emit spurious `unknown -> f64` error.
	t.Run("generic_call_mixed_scalar_unknown_and_hover", func(t *testing.T) {
		src := strings.Join([]string{
			`export function callGen<T>(v: T): T { return v; }`,
			`export function test(x: i8, y: i16, z: i8 | i16): void {`,
			`  const a = x + y;`,
			`  const b = callGen(x + y);`,
			`  const c = callGen((1 as i8) + (2 as i16));`,
			`}`,
		}, "\n")
		p := "/src/r89_h4.ts"
		rCli := compileHirTest(t, inputFile{Path: p, Content: src})
		if rCli.Status != "error" {
			t.Fatalf("expected mixed-scalar error, got ok")
		}
		for _, d := range rCli.Diagnostics {
			if strings.Contains(d.Message, "cannot implicitly convert 'unknown' to 'f64'") {
				t.Fatalf("unexpected spurious 'unknown -> f64' diagnostic: %+v", rCli.Diagnostics)
			}
		}
		hB := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 3, Character: 8, Files: map[string]string{p: src},
		})
		if hB.Hover == nil || !strings.Contains(hB.Hover.Contents, "b: unknown") {
			t.Fatalf("expected hover(b) to contain 'b: unknown', got %+v", hB.Hover)
		}
		hC := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 4, Character: 8, Files: map[string]string{p: src},
		})
		if hC.Hover == nil || !strings.Contains(hC.Hover.Contents, "c: unknown") {
			t.Fatalf("expected hover(c) to contain 'c: unknown', got %+v", hC.Hover)
		}
		// Hovering on `+` operator must NOT leak `any`!
		hPlus := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 2, Character: 14, Files: map[string]string{p: src},
		})
		if hPlus.Hover != nil && strings.Contains(hPlus.Hover.Contents, "any") {
			t.Fatalf("expected hover(+) not to leak 'any', got %+v", hPlus.Hover)
		}
	})
}

func TestTsfgReview90AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Readonly<T> / DeepReadonly<T> dynamic field closures + transitive methods/getters + LSP completion parity.
	t.Run("readonly_dynamic_field_closures_and_lsp_parity", func(t *testing.T) {
		rejectCases := []struct {
			name     string
			src      string
			omitName string
			keepName string
		}{
			{
				name: "factory_helper_mutator",
				src: `function makeMutator(c: Counter): () => void {
  return () => { c.x += 1; };
}
class Counter {
  x: i32 = 0;
  readonly inc: () => void;
  readonly pureFn: () => i32 = (): i32 => this.x;
  constructor() { this.inc = makeMutator(this); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.inc(); }`,
				omitName: "inc",
				keepName: "pureFn",
			},
			{
				name: "array_indexed_closure_and_transitive_method",
				src: `const fns: (() => void)[] = [];
class Counter {
  x: i32 = 0;
  readonly inc: () => void;
  readonly pureFn: () => i32 = (): i32 => this.x;
  constructor() {
    fns.push(() => { this.x += 1; });
    this.inc = fns[0];
  }
  run(): void { this.inc(); }
  runAlias(): void { const f = this.inc; f(); }
  get dynGet(): () => void { return fns[0]; }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.inc(); }`,
				omitName: "inc",
				keepName: "pureFn",
			},
			{
				name: "transitive_method_calling_dyn_field",
				src: `function makeMutator(c: Counter): () => void { return () => { c.x += 1; }; }
class Counter {
  x: i32 = 0;
  readonly inc: () => void;
  constructor() { this.inc = makeMutator(this); }
  run(): void { this.inc(); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.run(); }`,
				omitName: "run",
				keepName: "getX",
			},
			{
				name: "transitive_alias_method_calling_dyn_field",
				src: `function makeMutator(c: Counter): () => void { return () => { c.x += 1; }; }
class Counter {
  x: i32 = 0;
  readonly inc: () => void;
  constructor() { this.inc = makeMutator(this); }
  runAlias(): void { const f = this.inc; f(); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.runAlias(); }`,
				omitName: "runAlias",
				keepName: "getX",
			},
			{
				name: "getter_returning_dyn_array_closure",
				src: `const fns: (() => void)[] = [];
class Counter {
  x: i32 = 0;
  constructor() { fns.push(() => { this.x += 1; }); }
  get dynGet(): () => void { return fns[0]; }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.dynGet(); }`,
				omitName: "dynGet",
				keepName: "getX",
			},
			{
				name: "static_wrapper_and_mutable_global_trampoline",
				src: `let gFn: () => void = (): void => {};
function setMut(c: Counter): void { gFn = (): void => { c.x += 1; }; }
class Counter {
  x: i32 = 0;
  readonly inc: () => void;
  static wrap(f: () => void): () => void { return () => { f(); }; }
  readonly wrapped: () => void;
  constructor() {
    setMut(this);
    this.inc = gFn;
    this.wrapped = Counter.wrap(() => { this.x += 1; });
  }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<Counter>): void { r.inc(); r.wrapped(); }`,
				omitName: "wrapped",
				keepName: "getX",
			},
			{
				name: "generic_box_dynamic_field_closure",
				src: `function makeMut<T>(b: Box<T>, v: T): () => void { return () => { b.x = v; }; }
class Box<T> {
  x: T;
  readonly inc: () => void;
  readonly pureGet: () => T = (): T => this.x;
  constructor(v: T) { this.x = v; this.inc = makeMut(this, v); }
}
export function f(r: Readonly<Box<i32>>): void { r.inc(); }`,
				omitName: "inc",
				keepName: "pureGet",
			},
			{
				name: "interface_class_and_objlit_dynamic_field_closure",
				src: `interface Ticker { x: i32; readonly inc: () => void; readonly pureFn: () => i32; }
function makeMut(c: Counter): () => void { return () => { c.x += 1; }; }
class Counter implements Ticker {
  x: i32 = 0;
  readonly inc: () => void;
  readonly pureFn: () => i32 = (): i32 => this.x;
  constructor() { this.inc = makeMut(this); }
}
export function f(r: Readonly<Ticker>): void { r.inc(); }`,
				omitName: "inc",
				keepName: "pureFn",
			},
			{
				name: "interface_objlit_dynamic_field_closure",
				src: `interface Ticker { x: i32; inc: () => void; pureFn: () => i32; }
function makeMut(t: Ticker): () => void { return () => { t.x += 1; }; }
export function test(): void {
  const t: Ticker = { x: 0, inc: (): void => {}, pureFn: (): i32 => 0 };
  t.inc = makeMut(t);
  const r: Readonly<Ticker> = t;
  r.inc();
}`,
				omitName: "inc",
				keepName: "pureFn",
			},
		}

		for _, tc := range rejectCases {
			r := compileHirTest(t, inputFile{Path: "/src/r90_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<T> dynamic closure rejection, got status=ok", tc.name)
			}
			// Verify LSP completion parity on `r.`!
			callPat := "r." + tc.omitName + "();"
			lspSrc := tc.src
			if strings.Contains(lspSrc, callPat) {
				lspSrc = strings.Replace(lspSrc, callPat, "r.", 1)
			} else {
				lspSrc = strings.Replace(lspSrc, "r.inc();", "r.", 1)
			}
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.LastIndex(l, "r."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r90_h1_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r90_h1_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasOmit, hasKeep := false, false
			for _, it := range comp.Completions {
				if it.Label == tc.omitName {
					hasOmit = true
				}
				if it.Label == tc.keepName {
					hasKeep = true
				}
			}
			if hasOmit || !hasKeep {
				t.Fatalf("%s: expected LSP completion on r. to omit %q and retain %q, got %+v", tc.name, tc.omitName, tc.keepName, comp.Completions)
			}
		}

		// Positive control: known-pure arrow fields, known-pure local closure var, known-pure prop_set outside ctor, and pure getters remain allowed.
		okSrc := `interface I { x: i32; pure: () => i32; }
class Counter {
  x: i32 = 1;
  readonly pureFn: () => i32 = (): i32 => this.x;
  get roVal(): i32 { return this.x; }
  get pureGetFn(): () => i32 { return (): i32 => this.x; }
}
export function okClass(r: Readonly<Counter>): i32 {
  return r.pureFn() + r.roVal + r.pureGetFn();
}
export function okIface(): i32 {
  const box: I = { x: 2, pure: (): i32 => 0 };
  const pf = (): i32 => box.x;
  box.pure = pf;
  const r: Readonly<I> = box;
  return r.pure();
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r90_h1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected known-pure Readonly<T> closures & getters to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 2. MEDIUM-1: Byte-identical deterministic JSON serialization for --tsfg-hir-v1 and --tsfg-lsp-v1.
	t.Run("deterministic_hir_and_lsp_json_output", func(t *testing.T) {
		files := []inputFile{
			{
				Path: "/src/math.ts",
				Content: strings.Join([]string{
					`export function add(a: i32, b: i32): i32 { return a + b; }`,
					`export function mul(a: i32, b: i32): i32 { return a * b; }`,
					`export function sub(a: i32, b: i32): i32 { return a - b; }`,
				}, "\n"),
			},
			{
				Path: "/src/main.ts",
				Content: strings.Join([]string{
					`import { add, mul, sub } from "./math";`,
					`@value export class Vel { x: f32 = 0.0 as f32; y: f32 = 0.0 as f32; }`,
					`@value export class Packet { id: i32 = 0; seq: i32 = 0; }`,
					`export function step(a: i32, b: i32): i32 { return add(a, b); }`,
					`export function run(a: i32, b: i32): i32 { return sub(mul(a, b), step(a, b)); }`,
					`export function zeta(x: i32): i32 { return x; }`,
					`export function alpha(x: i32): i32 { return x; }`,
				}, "\n"),
			},
		}
		hirReq, err := json.Marshal(tsfgHirRequest{RootFile: "/src/main.ts", Files: files})
		if err != nil {
			t.Fatalf("marshal hir req: %v", err)
		}
		var firstHir string
		for i := 0; i < 12; i++ {
			var out bytes.Buffer
			if err := runTsfgHirV1(context.Background(), bytes.NewReader(hirReq), &out); err != nil {
				t.Fatalf("runTsfgHirV1 iter %d: %v", i, err)
			}
			if i == 0 {
				firstHir = out.String()
			} else if out.String() != firstHir {
				t.Fatalf("non-deterministic --tsfg-hir-v1 JSON output on iteration %d", i)
			}
		}

		lspFiles := map[string]string{files[0].Path: files[0].Content, files[1].Path: files[1].Content}
		lspReq, err := json.Marshal(tsfgLspRequest{Action: "diagnostics", File: "/src/main.ts", Files: lspFiles})
		if err != nil {
			t.Fatalf("marshal lsp req: %v", err)
		}
		var firstLsp string
		for i := 0; i < 12; i++ {
			var out bytes.Buffer
			if err := runTsfgLspV1(context.Background(), bytes.NewReader(lspReq), &out, false); err != nil {
				t.Fatalf("runTsfgLspV1 iter %d: %v", i, err)
			}
			if i == 0 {
				firstLsp = out.String()
			} else if out.String() != firstLsp {
				t.Fatalf("non-deterministic --tsfg-lsp-v1 JSON output on iteration %d", i)
			}
		}
	})
}

func TestTsfgReview91AdversarialRegressions(t *testing.T) {
	// 1. HIGH-1: Constructor `this`-alias / container / try-catch captured by closure must not bypass Readonly<T> or leak into LSP completion.
	t.Run("readonly_ctor_this_alias_and_container_closure", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "ctor_const_self_alias",
				src: `class Counter {
  x: i32 = 0;
  inc: () => void;
  pureFn: () => i32;
  constructor() {
    const self = this;
    this.inc = () => { self.x += 1; };
    this.pureFn = () => self.x;
  }
}
export function test(r: Readonly<Counter>): i32 {
  r.inc();
  return r.x;
}`,
			},
			{
				name: "ctor_array_container_alias",
				src: `class Counter {
  x: i32 = 0;
  inc: () => void;
  pureFn: () => i32;
  constructor() {
    const arr = [this];
    this.inc = () => { arr[0].x += 1; };
    this.pureFn = () => arr[0].x;
  }
}
export function test(r: Readonly<Counter>): i32 {
  r.inc();
  return r.x;
}`,
			},
			{
				name: "ctor_try_throw_this_catch_closure",
				src: `class Counter {
  x: i32 = 0;
  inc: () => void = () => {};
  pureFn: () => i32 = () => this.x;
  constructor() {
    try { throw this; } catch (e) {
      if (e instanceof Counter) {
        this.inc = () => { e.x += 1; };
      }
    }
  }
}
export function test(r: Readonly<Counter>): i32 {
  r.inc();
  return r.x;
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r91_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<Counter> rejection for ctor alias closure, got ok", tc.name)
			}
			lspSrc := strings.Replace(tc.src, "r.inc();", "r.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.LastIndex(l, "r."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r91_h1_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r91_h1_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasInc, hasPure := false, false
			for _, it := range comp.Completions {
				if it.Label == "inc" {
					hasInc = true
				}
				if it.Label == "pureFn" {
					hasPure = true
				}
			}
			if hasInc || !hasPure {
				t.Fatalf("%s: expected LSP completion on r. to omit inc and retain pureFn, got %+v", tc.name, comp.Completions)
			}
		}
	})

	// 2. HIGH-2: `throw this` and thrown containers wrapping `this` must be rejected on Readonly<T> in HIR and omitted in LSP.
	t.Run("readonly_throw_this_and_container_escape", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "throw_this_mutate_in_catch",
				src: `class Box {
  x: i32 = 0;
  boom(): void {
    try { throw this; } catch (e) { if (e instanceof Box) { e.x = 99; } }
  }
  getX(): i32 { return this.x; }
}
export function test(r: Readonly<Box>): i32 { r.boom(); return r.x; }`,
			},
			{
				name: "throw_obj_wrapping_this",
				src: `class Box {
  x: i32 = 0;
  boom(): void { try { throw { b: this }; } catch (e) {} }
  getX(): i32 { return this.x; }
}
export function test(r: Readonly<Box>): i32 { r.boom(); return r.x; }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r91_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<Box> rejection for throw escape, got ok", tc.name)
			}
			lspSrc := strings.Replace(tc.src, "r.boom();", "r.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.Index(l, "r."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r91_h2_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r91_h2_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasBoom, hasGetX := false, false
			for _, it := range comp.Completions {
				if it.Label == "boom" {
					hasBoom = true
				}
				if it.Label == "getX" {
					hasGetX = true
				}
			}
			if hasBoom || !hasGetX {
				t.Fatalf("%s: expected LSP completion on r. to omit boom and retain getX, got %+v", tc.name, comp.Completions)
			}
		}
	})

	// 3. HIGH-3: CFA narrowing on non-union `Base -> Derived`, `unknown` / `catch (e)`, `Readonly<Base> -> Readonly<Derived>`, and LSP hover parity.
	t.Run("cfa_narrowing_non_union_base_unknown_catch_and_lsp_hover", func(t *testing.T) {
		src := strings.Join([]string{
			`class Base { a: i32 = 1; }`,
			`class Derived extends Base { b: i32 = 2; }`,
			`class MyErr { code: i32 = 7; }`,
			`export function fBase(x: Base): i32 {`,
			`  if (x instanceof Derived) { return x.b; }`,
			`  return x.a;`,
			`}`,
			`export function fUnk(v: unknown): i32 {`,
			`  if (v instanceof MyErr) { return v.code; }`,
			`  if (typeof v === "string") { return v.length; }`,
			`  return 0;`,
			`}`,
			`export function fCatch(): i32 {`,
			`  try { throw new MyErr(); } catch (e) {`,
			`    if (e instanceof MyErr) { return e.code; }`,
			`  }`,
			`  return 0;`,
			`}`,
			`export function fNum(v: unknown): f64 {`,
			`  if (typeof v === "number") { const y = v; return y + 1.0; }`,
			`  return 0.0;`,
			`}`,
		}, "\n")
		p := "/src/r91_h3.ts"
		resp := compileHirTest(t, inputFile{Path: p, Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected non-union CFA narrowing to compile cleanly, got %+v", resp.Diagnostics)
		}
		// Verify HIR resolved exact ownerType and non-negative fieldIndex on `x.b`, `v.code`, `e.code`, and `str_op("length")` on `v.length`.
		fnBase := findHirFn(t, resp.Program, "fBase")
		foundXB := false
		walkHirStmts(fnBase.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "prop_get" && e.Name == "b" {
				foundXB = true
				if !strings.HasSuffix(e.OwnerType, ":Derived") || e.FieldIndex < 0 {
					t.Fatalf("expected x.b to resolve to Derived with fieldIndex>=0, got ownerType=%q fieldIndex=%d recvType=%q", e.OwnerType, e.FieldIndex, e.Receiver.Type)
				}
			}
		})
		if !foundXB {
			t.Fatalf("expected prop_get 'b' in fBase")
		}
		fnUnk := findHirFn(t, resp.Program, "fUnk")
		foundVCode, foundVLen := false, false
		walkHirStmts(fnUnk.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "prop_get" && e.Name == "code" {
				foundVCode = true
				if !strings.HasSuffix(e.OwnerType, ":MyErr") || e.FieldIndex < 0 {
					t.Fatalf("expected v.code to resolve to MyErr with fieldIndex>=0, got ownerType=%q fieldIndex=%d", e.OwnerType, e.FieldIndex)
				}
			}
			if e.Kind == "str_op" && e.Op == "length" {
				foundVLen = true
			}
		})
		if !foundVCode || !foundVLen {
			t.Fatalf("expected v.code prop_get and v.length str_op in fUnk, got vCode=%v vLen=%v", foundVCode, foundVLen)
		}
		fnCatch := findHirFn(t, resp.Program, "fCatch")
		foundECode := false
		walkHirStmts(fnCatch.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "prop_get" && e.Name == "code" {
				foundECode = true
				if !strings.HasSuffix(e.OwnerType, ":MyErr") || e.FieldIndex < 0 {
					t.Fatalf("expected e.code to resolve to MyErr with fieldIndex>=0, got ownerType=%q fieldIndex=%d", e.OwnerType, e.FieldIndex)
				}
			}
		})
		if !foundECode {
			t.Fatalf("expected e.code prop_get in fCatch")
		}
		// Verify HIR `v` and `y` in `fNum` are `f64` AND LSP hover on `y` and narrowed `x` match!
		fnNum := findHirFn(t, resp.Program, "fNum")
		walkHirStmts(fnNum.Body, func(st *tsfgHirStmt) {
			if st.Kind == "var" && st.Name == "y" {
				if st.Type != "f64" || st.Expr == nil || st.Expr.Type != "f64" {
					t.Fatalf("expected y and init v in fNum to have type f64, got st.Type=%q expr.Type=%q", st.Type, st.Expr.Type)
				}
			}
		}, nil)
		hY := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 19, Character: 37, Files: map[string]string{p: src},
		})
		if hY.Hover == nil || !strings.Contains(hY.Hover.Contents, "y: f64") {
			t.Fatalf("expected LSP hover(y) to report 'y: f64', got %+v", hY.Hover)
		}
		hX := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 4, Character: 37, Files: map[string]string{p: src},
		})
		if hX.Hover == nil || !strings.Contains(hX.Hover.Contents, "x: Derived") {
			t.Fatalf("expected LSP hover(x) inside instanceof Derived to report 'x: Derived', got %+v", hX.Hover)
		}
		// Ensure Readonly<Base> narrowed to Derived preserves Readonly<Derived> (blocks mutation!).
		roBadSrc := `class Base { a: i32 = 1; }
class Derived extends Base { b: i32 = 2; mut(): void { this.b = 9; } }
export function f(r: Readonly<Base>): void {
  if (r instanceof Derived) { r.mut(); }
}`
		if rRoBad := compileHirTest(t, inputFile{Path: "/src/r91_h3_ro_bad.ts", Content: roBadSrc}); rRoBad.Status != "error" {
			t.Fatalf("expected Readonly<Base> narrowed to Derived to reject r.mut(), got ok")
		}
	})

	// 4. HIGH-4: Strict equality (`===` / `!==`) allows supertype/subtype, `unknown`, and overlapping unions while rejecting incomparable & distinct scalar types.
	t.Run("strict_equality_directional_compat", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`class Base { a: i32 = 1; }`,
			`class Derived extends Base { b: i32 = 2; }`,
			`interface A { x: i32; }`,
			`interface B extends A { y: i32; }`,
			`export function eqUnk1(x: unknown): bool { return x === "hello"; }`,
			`export function eqUnk2(x: unknown): bool { return "hello" !== x; }`,
			`export function eqSub1(d: Derived, b: Base): bool { return d === b; }`,
			`export function eqSub2(b: Base, d: Derived): bool { return b !== d; }`,
			`export function eqIface1(a: A, b: B): bool { return a === b; }`,
			`export function eqIface2(b: B, a: A): bool { return b !== a; }`,
			`export function eqRO(r: Readonly<Base>, b: Base): bool { return r === b; }`,
			`export function eqUnionOverlap(u1: Base | string, u2: string | Derived): bool { return u1 === u2; }`,
		}, "\n")
		if rOk := compileHirTest(t, inputFile{Path: "/src/r91_h4_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected valid strict equality cases to pass, got %+v", rOk.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"distinct_scalars", `export function f(a: i32, b: f32): bool { return a === b; }`},
			{"string_vs_i32", `export function f(s: string, n: i32): bool { return s === n; }`},
			{"unrelated_classes", `class X { a: i32 = 1; } class Y { b: string = ""; } export function f(x: X, y: Y): bool { return x === y; }`},
		}
		for _, tc := range badCases {
			if rBad := compileHirTest(t, inputFile{Path: "/src/r91_h4_bad_" + tc.name + ".ts", Content: tc.src}); rBad.Status != "error" {
				t.Fatalf("%s: expected incomparable strict equality to fail, got ok", tc.name)
			}
		}
	})
}

func TestTsfgReview92AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	// 1. HIGH-1: Readonly<T>, DeepReadonly<T>, and Query<[Read<T>]> immutability survives CFA `instanceof` narrowing across prop_set, setters, +=, ++, destructuring, and for..of.
	t.Run("readonly_cfa_narrowing_property_and_setter_writes", func(t *testing.T) {
		rejectCases := []struct {
			name     string
			src      string
			wantCode string
		}{
			{
				name: "readonly_base_instanceof_derived_prop_set",
				src: `class Base { b: i32 = 1; }
class Derived extends Base { d: i32 = 2; }
export function f(rb: Readonly<Base>): void {
  if (rb instanceof Derived) { rb.b = 5; rb.d = 5; }
}`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "deep_readonly_base_instanceof_derived_prop_set",
				src: `class Base { b: i32 = 1; }
class Derived extends Base { d: i32 = 2; }
export function f(rb: DeepReadonly<Base>): void {
  if (rb instanceof Derived) { rb.d = 5; }
}`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "readonly_interface_instanceof_class_prop_set",
				src: `interface I { x: i32; }
class C implements I { x: i32 = 0; y: i32 = 1; }
export function f(r: Readonly<I>): void {
  if (r instanceof C) { r.x = 5; }
}`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "readonly_base_instanceof_derived_setter",
				src: `class B { b: i32 = 1; }
class D extends B { private _d: i32 = 2; set d(v: i32) { this._d = v; } }
export function f(r: Readonly<B>): void {
  if (r instanceof D) { r.d = 5; }
}`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "readonly_compound_inc_destructure_forof",
				src: `class B { b: i32 = 1; }
class D extends B { d: i32 = 2; }
export function f1(r: Readonly<B>): void { if (r instanceof D) { r.d += 1; } }
export function f2(r: Readonly<B>): void { if (r instanceof D) { r.d++; } }
export function f3(r: Readonly<B>): void { if (r instanceof D) { ({ d: r.d } = { d: 5 }); } }
export function f4(r: Readonly<B>, xs: i32[]): void { if (r instanceof D) { for (r.d of xs) {} } }`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "deep_readonly_nested_instanceof_prop_set",
				src: `class Inner { x: i32 = 0; }
class Outer { inner: Inner = new Inner(); }
export function f(r: DeepReadonly<Outer>): void {
  const v = r.inner;
  if (v instanceof Inner) { v.x = 5; }
}`,
				wantCode: "r01-d-scalar-type",
			},
			{
				name: "ecs_system_query_read_instanceof_prop_set",
				src: `@component class Pos { x: f32 = 0.0 as f32; }
@system export function sys(q: Query<[Read<Pos>]>): void {
  for (const [p] of q) {
    if (p instanceof Pos) { p.x = 1.0 as f32; }
  }
}`,
				wantCode: "r10-kernel-illegal-effect",
			},
			{
				name: "ecs_system_query_read_nested_value_instanceof_prop_set",
				src: `@value class Vec { x: f32 = 0.0 as f32; }
@component class Comp { pos: Vec = new Vec(); }
@system export function sys(q: Query<[Read<Comp>]>): void {
  for (const [c] of q) {
    const v = c.pos;
    if (v instanceof Vec) { v.x = 1.0 as f32; }
  }
}`,
				wantCode: "r10-kernel-illegal-effect",
			},
		}
		for _, tc := range rejectCases {
			r := compileHirTest(t, inputFile{Path: "/src/r92_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, tc.wantCode) {
				t.Fatalf("%s: expected error %q, got status=%s diags=%+v", tc.name, tc.wantCode, r.Status, r.Diagnostics)
			}
		}
	})

	// 2. HIGH-2: Readonly<T> catches this-mutating closures stored in array fields, global fn vars, global arrays, and global Maps (HIR + LSP parity).
	t.Run("readonly_mutating_closures_in_array_fields_and_globals", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "array_field_lit_this_mut",
				src: `class C {
  x: i32 = 0;
  cbs: (() => void)[] = [() => { this.x += 1; }];
  callG(): void { this.cbs[0](); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<C>): void { r.callG(); }`,
			},
			{
				name: "array_field_push_self_mut",
				src: `class C {
  x: i32 = 0;
  cbs: (() => void)[] = [];
  constructor() { const self = this; this.cbs.push(() => { self.x += 1; }); }
  callG(): void { this.cbs[0](); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<C>): void { r.callG(); }`,
			},
			{
				name: "global_fn_var_self_mut",
				src: `let gFn: () => void = () => {};
class C {
  x: i32 = 0;
  constructor() { const self = this; gFn = () => { self.x += 1; }; }
  callG(): void { gFn(); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<C>): void { r.callG(); }`,
			},
			{
				name: "global_array_push_self_mut",
				src: `let gArr: (() => void)[] = [];
class C {
  x: i32 = 0;
  constructor() { const self = this; gArr.push(() => { self.x += 1; }); }
  callG(): void { gArr[0](); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<C>): void { r.callG(); }`,
			},
			{
				name: "global_map_set_self_mut",
				src: `let gMap = new Map<string, () => void>();
class C {
  x: i32 = 0;
  constructor() { const self = this; gMap.set("k", () => { self.x += 1; }); }
  callG(): void { const fn = gMap.get("k"); if (fn !== undefined) fn(); }
  getX(): i32 { return this.x; }
}
export function f(r: Readonly<C>): void { r.callG(); }`,
			},
		}
		for _, tc := range rejectCases {
			r := compileHirTest(t, inputFile{Path: "/src/r92_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<C> error, got ok", tc.name)
			}
			lspSrc := strings.Replace(tc.src, "r.callG();", "r.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.LastIndex(l, "r."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r92_h2_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r92_h2_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasCallG, hasGetX := false, false
			for _, it := range comp.Completions {
				if it.Label == "callG" {
					hasCallG = true
				}
				if it.Label == "getX" {
					hasGetX = true
				}
			}
			if hasCallG || !hasGetX {
				t.Fatalf("%s: expected LSP completion on r. to omit callG and retain getX, got %+v", tc.name, comp.Completions)
			}
		}
		// Positive control: pure closures in array field & global container remain allowed on Readonly<C>.
		okSrc := `let gPure: (() => i32)[] = [() => 7];
class C {
  x: i32 = 1;
  cbs: (() => i32)[] = [() => this.x];
  readAll(): i32 { return this.cbs[0]() + gPure[0](); }
}
export function ok(r: Readonly<C>): i32 { return r.readAll(); }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r92_h2_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure array/global closures on Readonly<C> to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 3. HIGH-3: prop_set OwnerType matches CFA-narrowed Derived receiver, and intervening-call single-class prop_get reports an error instead of silent fieldIndex=-1.
	t.Run("prop_set_narrowed_owner_type_and_intervening_call_prop_get", func(t *testing.T) {
		okSrc := `class Base { b: i32 = 1; }
class Derived extends Base { extra: string = "hi"; d: i32 = 2; }
class Box { item: Base = new Derived(); }
export function testPropWrite(box: Box): i32 {
  if (box.item instanceof Derived) { box.item.d = 42; return box.item.d; }
  return 0;
}
export function testElemWrite(xs: Base[]): i32 {
  if (xs[0] instanceof Derived) { xs[0].d = 9; return xs[0].d; }
  return 0;
}`
		rOk := compileHirTest(t, inputFile{Path: "/src/r92_h3_ok.ts", Content: okSrc})
		if rOk.Status != "ok" {
			t.Fatalf("expected narrowed prop_set to succeed, got %+v", rOk.Diagnostics)
		}
		for _, fnName := range []string{"testPropWrite", "testElemWrite"} {
			fn := findHirFn(t, rOk.Program, fnName)
			foundSet := false
			walkHirStmts(fn.Body, nil, func(e *tsfgHirExpr) {
				if e.Kind == "prop_set" && e.Name == "d" {
					foundSet = true
					if !strings.HasSuffix(e.OwnerType, ":Derived") || e.FieldIndex != 2 {
						t.Fatalf("%s: expected prop_set d to have ownerType=Derived and fieldIndex=2, got ownerType=%q fieldIndex=%d", fnName, e.OwnerType, e.FieldIndex)
					}
				}
			})
			if !foundSet {
				t.Fatalf("%s: expected prop_set d", fnName)
			}
		}

		// Intervening call between `if (box.item instanceof Derived)` and `return box.item.d` must report a diagnostic (never silent status=ok with fieldIndex=-1).
		badSrc := `class Base { b: i32 = 1; }
class Derived extends Base { extra: string = "hi"; d: i32 = 2; }
class Box { item: Base = new Derived(); }
function makeVal(x: i32): i32 { return x + 1; }
export function testIntervening(box: Box): i32 {
  if (box.item instanceof Derived) {
    box.item.d = makeVal(1);
    return box.item.d;
  }
  return 0;
}`
		if rBad := compileHirTest(t, inputFile{Path: "/src/r92_h3_bad.ts", Content: badSrc}); rBad.Status != "error" || !hasCode(rBad.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for single-class narrowed prop_get after intervening call, got status=%s diags=%+v", rBad.Status, rBad.Diagnostics)
		}
	})

	// 4. MEDIUM-1: LSP hover shows CFA-narrowed Readonly<D> and DeepReadonly<D> for params and properties.
	t.Run("lsp_hover_readonly_and_deep_readonly_cfa_narrowing", func(t *testing.T) {
		src := strings.Join([]string{
			`class B { b: i32 = 1; }`,
			`class D extends B { d: i32 = 2; pureD(): i32 { return this.d; } }`,
			`class Wrap { rb: Readonly<B> = new D(); }`,
			`export function f(rb: Readonly<B>, dro: DeepReadonly<B>, w: Wrap): i32 {`,
			`  if (rb instanceof D) { return rb.pureD(); }`,
			`  if (dro instanceof D) { return dro.pureD(); }`,
			`  if (w.rb instanceof D) { return w.rb.pureD(); }`,
			`  return 0;`,
			`}`,
		}, "\n")
		p := "/src/r92_m1.ts"
		hRb := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 4, Character: 32, Files: map[string]string{p: src},
		})
		if hRb.Hover == nil || !strings.Contains(hRb.Hover.Contents, "Readonly<D>") {
			t.Fatalf("expected hover(rb) inside instanceof D to show Readonly<D>, got %+v", hRb.Hover)
		}
		hDro := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 5, Character: 33, Files: map[string]string{p: src},
		})
		if hDro.Hover == nil || !strings.Contains(hDro.Hover.Contents, "DeepReadonly<D>") {
			t.Fatalf("expected hover(dro) inside instanceof D to show DeepReadonly<D>, got %+v", hDro.Hover)
		}
		hWrb := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 6, Character: 36, Files: map[string]string{p: src},
		})
		if hWrb.Hover == nil || !strings.Contains(hWrb.Hover.Contents, "Readonly<D>") {
			t.Fatalf("expected hover(w.rb) inside instanceof D to show Readonly<D>, got %+v", hWrb.Hover)
		}
	})

	// 5. MEDIUM-2: LSP completion omits mutating `#private` methods on narrowed Readonly<T> receivers.
	t.Run("lsp_completion_omits_mutating_private_members_on_readonly", func(t *testing.T) {
		src := strings.Join([]string{
			`class P {`,
			`  x: i32 = 1;`,
			`  #mutPriv(): void { this.x += 1; }`,
			`  #purePriv(): i32 { return this.x; }`,
			`  run(ro: Readonly<P>): void {`,
			`    if (ro instanceof P) {`,
			`      ro.`,
			`    }`,
			`  }`,
			`}`,
		}, "\n")
		p := "/src/r92_m2.ts"
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: p, Line: 6, Character: 9, Files: map[string]string{p: src},
		})
		hasMut, hasPure := false, false
		for _, it := range comp.Completions {
			if it.Label == "#mutPriv" {
				hasMut = true
			}
			if it.Label == "#purePriv" {
				hasPure = true
			}
		}
		if hasMut || !hasPure {
			t.Fatalf("expected LSP completion on narrowed Readonly<P> to omit #mutPriv and keep #purePriv, got %+v", comp.Completions)
		}
	})
}
