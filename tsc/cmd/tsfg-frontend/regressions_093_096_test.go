// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 93-96).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview93AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: `prop_set` intervening-call CFA invalidation on nullable and union globals/captures/fields (plain, compound, setter, destructuring).
	t.Run("prop_set_intervening_call_nullable_and_union", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "nullable_global_prop_set",
				src: `class Box { x: i32 = 1; }
let g: Box | null = new Box();
function touch(): void { g = null; }
export function test(): void {
  if (g !== null) { touch(); g.x = 2; }
}`,
			},
			{
				name: "nullable_global_compound_assign",
				src: `class Box { x: i32 = 1; }
let g: Box | null = new Box();
function touch(): void { g = null; }
export function test(): void {
  if (g !== null) { touch(); g.x += 2; }
}`,
			},
			{
				name: "nullable_global_setter",
				src: `class Box { private _x: i32 = 1; set x(v: i32) { this._x = v; } }
let g: Box | null = new Box();
function touch(): void { g = null; }
export function test(): void {
  if (g !== null) { touch(); g.x = 2; }
}`,
			},
			{
				name: "union_global_instanceof_prop_set",
				src: `class A { x: i32 = 1; }
class B { y: f32 = 2.0 as f32; }
let g: A | B = new A();
function touch(): void { g = new B(); }
export function test(): void {
  if (g instanceof A) { touch(); g.x = 10; }
}`,
			},
			{
				name: "nullable_captured_destructure_prop_set",
				src: `class Box { x: i32 = 1; }
export function test(): void {
  let local: Box | null = new Box();
  const touch = (): void => { local = null; };
  if (local !== null) { touch(); ({ x: local.x } = { x: 5 }); }
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r93_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type for prop_set across intervening call, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 2. HIGH-2: Constructor `this` aliases via call returns, helper throws, wrapper objects, arrays of wrappers, and globals must not bypass Readonly<T> / DeepReadonly<T> / Query<[Read<T>]>.
	t.Run("readonly_ctor_aliases_via_call_throw_wrapper_global", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "ctor_call_returned_alias",
				src: `function id(b: Box): Box { return b; }
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() { const a = id(this); this.helper = () => { a.x = 99; }; }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
			{
				name: "ctor_helper_throw_this",
				src: `function throwBox(b: Box): void { throw b; }
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() {
    try { throwBox(this); } catch (e) {
      if (e instanceof Box) { this.helper = () => { e.x = 99; }; }
    }
  }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
			{
				name: "ctor_wrapper_object",
				src: `class Wrap { target: Box; constructor(b: Box) { this.target = b; } }
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() { const w = new Wrap(this); this.helper = () => { w.target.x = 99; }; }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
			{
				name: "ctor_array_of_wrapper",
				src: `class Wrap { target: Box; constructor(b: Box) { this.target = b; } }
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() { const arr: Wrap[] = [new Wrap(this)]; this.helper = () => { arr[0].target.x = 99; }; }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
			{
				name: "ctor_global_this_alias",
				src: `let g: Box | null = null;
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() { g = this; this.helper = () => { if (g !== null) g.x = 99; }; }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
			{
				name: "ctor_indirect_global_save_helper",
				src: `let g: Box | null = null;
function save(b: Box): void { g = b; }
class Box {
  x: i32 = 1;
  helper: () => void = () => {};
  pure: () => i32 = () => this.x;
  constructor() { save(this); this.helper = () => { if (g !== null) g.x = 99; }; }
}
export function test(ro: Readonly<Box>): void { ro.helper(); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r93_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected Readonly<Box> rejection for ctor alias closure, got ok", tc.name)
			}
			// Verify LSP completion omits `helper` and keeps `pure`.
			lspSrc := strings.Replace(tc.src, "ro.helper();", "ro.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.LastIndex(l, "ro."); idx >= 0 {
					compLine = li
					compCh = idx + 3
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r93_h2_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r93_h2_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasHelper, hasPure := false, false
			for _, it := range comp.Completions {
				if it.Label == "helper" {
					hasHelper = true
				}
				if it.Label == "pure" {
					hasPure = true
				}
			}
			if hasHelper || !hasPure {
				t.Fatalf("%s: expected LSP completion on ro. to omit helper and keep pure, got %+v", tc.name, comp.Completions)
			}
		}
	})

	// 3. MEDIUM-3: LSP hover preserves DeepReadonly<...> wrapper on member property accesses (including CFA-narrowed DeepReadonly).
	t.Run("lsp_hover_deep_readonly_property_access", func(t *testing.T) {
		src := strings.Join([]string{
			`class Inner { v: i32 = 1; }`,
			`class Outer { inner: Inner = new Inner(); }`,
			`class SubOuter extends Outer { subInner: Inner = new Inner(); }`,
			`export function f(d: DeepReadonly<Outer>): i32 {`,
			`  if (d instanceof SubOuter) {`,
			`    return d.subInner.v;`,
			`  }`,
			`  const x = d.inner;`,
			`  return x.v;`,
			`}`,
		}, "\n")
		p := "/src/r93_m3.ts"
		hSubInner := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 5, Character: 15, Files: map[string]string{p: src},
		})
		if hSubInner.Hover == nil || !strings.Contains(hSubInner.Hover.Contents, "DeepReadonly<Inner>") {
			t.Fatalf("expected hover(d.subInner) to show DeepReadonly<Inner>, got %+v", hSubInner.Hover)
		}
		hInner := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: p, Line: 7, Character: 15, Files: map[string]string{p: src},
		})
		if hInner.Hover == nil || !strings.Contains(hInner.Hover.Contents, "DeepReadonly<Inner>") {
			t.Fatalf("expected hover(d.inner) to show DeepReadonly<Inner>, got %+v", hInner.Hover)
		}
	})
}

func TestTsfgReview94AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. CRITICAL-1: No nil-map panic in checkFunctionActiveBorrows for captured string/array union locals & assignments (HIR + LSP).
	t.Run("no_panic_captured_string_union_borrow_var_and_assign", func(t *testing.T) {
		srcA := `export function crashOnValidVar(): void {
  let x: i32 | string = 1;
  const arr: i32[] = [1];
  const esc = (): void => { x = "ok"; };
  arr.forEach((_i: i32) => {});
  esc();
}`
		srcB := `export function f(): void {
  let x: string | undefined;
  const arr: i32[] = [1];
  const esc = (): void => { x = "hi"; };
  x = undefined;
  arr.forEach((_i: i32) => {});
  esc();
}`
		for _, tc := range []struct{ name, src string }{{"var_init", srcA}, {"undef_assign", srcB}} {
			p := "/src/r94_c1_" + tc.name + ".ts"
			r := compileHirTest(t, inputFile{Path: p, Content: tc.src})
			if r.Status != "ok" {
				t.Fatalf("%s: expected ok without panic, got %+v", tc.name, r.Diagnostics)
			}
			lr := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics", File: p, Files: map[string]string{p: tc.src},
			})
			if lr.Status != "ok" || len(lr.Diagnostics) != 0 {
				t.Fatalf("%s: expected clean LSP diagnostics, got %+v", tc.name, lr)
			}
		}
	})

	// 2. CRITICAL-2: Cross-file objectLitPropNode must never panic on slice bounds or emit empty-span diagnostics leaking across files in LSP.
	t.Run("cross_file_object_lit_prop_node_no_panic_and_accurate_span", func(t *testing.T) {
		pad := "// " + strings.Repeat("a", 550) + "\n"
		bA := pad + "export class Base { x: i32 = 1; }\nexport class Derived extends Base { y: i32 = 2; }\nexport const b = { arr: [new Derived()] };\n"
		aA := "import { Base, b } from './b';\nconst c: { readonly arr: Base[] } = b;\n"
		rA := compileHirTest(t,
			inputFile{Path: "/app/a.ts", Content: aA},
			inputFile{Path: "/app/b.ts", Content: bA},
		)
		if rA.Status != "error" || len(rA.Diagnostics) == 0 {
			t.Fatalf("expected covariant mutable array error without panic, got status=%s diags=%+v", rA.Status, rA.Diagnostics)
		}
		for _, d := range rA.Diagnostics {
			if d.Span.File == "" {
				t.Fatalf("expected non-empty span file on cross-file diagnostic, got %+v", d)
			}
		}

		bB := "export class Base { x: i32 = 1; }\nexport class Derived extends Base { y: i32 = 2; }\nexport function badCov(b: { readonly arr: Derived[] }): void {\n  const c: { readonly arr: Base[] } = b;\n}\n"
		aB := "import { badCov } from './b';\nexport function ok(): i32 { badCov({ arr: [] }); return 1; }\n"
		rB := compileHirTest(t,
			inputFile{Path: "/app/a.ts", Content: aB},
			inputFile{Path: "/app/b.ts", Content: bB},
		)
		if rB.Status != "error" || len(rB.Diagnostics) == 0 {
			t.Fatalf("expected error in /app/b.ts, got %+v", rB)
		}
		for _, d := range rB.Diagnostics {
			if d.Span.File != "/app/b.ts" {
				t.Fatalf("expected diagnostic span file '/app/b.ts', got %+v", d)
			}
		}
		// LSP diagnostics on /app/a.ts must NOT leak /app/b.ts's error!
		lrA := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/app/a.ts",
			Files: map[string]string{"/app/a.ts": aB, "/app/b.ts": bB},
		})
		if len(lrA.Diagnostics) != 0 {
			t.Fatalf("expected zero LSP diagnostics leaked into /app/a.ts, got %+v", lrA.Diagnostics)
		}
	})

	// 3. HIGH-1: Readonly<T> / DeepReadonly<T> catches polymorphic interface & subclass subfield mutations (HIR + LSP completion parity).
	t.Run("readonly_polymorphic_interface_and_subclass_subfield_calls", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "deep_readonly_interface_field",
				src: `interface IWorker { work(): void; }
export class MutWorker implements IWorker {
  count: i32 = 0;
  work(): void { this.count = this.count + 1; }
}
export class Host {
  w: IWorker;
  constructor(w: IWorker) { this.w = w; }
  doWork(): void { this.w.work(); }
  pureRead(): i32 { return 1; }
}
export function testDeepRoIface(h: DeepReadonly<Host>): void { h.doWork(); }`,
			},
			{
				name: "deep_readonly_subclass_override_field",
				src: `export class BaseWorker { work(): void {} }
export class SubWorker extends BaseWorker {
  count: i32 = 0;
  override work(): void { this.count = this.count + 1; }
}
export class Host {
  w: BaseWorker;
  constructor(w: BaseWorker) { this.w = w; }
  doWork(): void { this.w.work(); }
  pureRead(): i32 { return 1; }
}
export function testDeepRoSub(h: DeepReadonly<Host>): void { h.doWork(); }`,
			},
		}
		for _, tc := range cases {
			r := compileHirTest(t, inputFile{Path: "/src/r94_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected DeepReadonly<Host> subfield mutation rejection, got ok", tc.name)
			}
			lspSrc := strings.Replace(tc.src, "h.doWork();", "h.", 1)
			lines := strings.Split(lspSrc, "\n")
			compLine, compCh := 0, 0
			for li, l := range lines {
				if idx := strings.LastIndex(l, "h."); idx >= 0 {
					compLine = li
					compCh = idx + 2
				}
			}
			comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "completion", File: "/src/r94_h1_lsp_" + tc.name + ".ts",
				Line: compLine, Character: compCh,
				Files: map[string]string{"/src/r94_h1_lsp_" + tc.name + ".ts": lspSrc},
			})
			hasDoWork, hasPure := false, false
			for _, it := range comp.Completions {
				if it.Label == "doWork" {
					hasDoWork = true
				}
				if it.Label == "pureRead" {
					hasPure = true
				}
			}
			if hasDoWork || !hasPure {
				t.Fatalf("%s: expected LSP completion on h. to omit doWork and keep pureRead, got %+v", tc.name, comp.Completions)
			}
		}
	})

	// 4. HIGH-2: DeepReadonly<T> / Readonly<T> rejects extracting/calling mutating closures stored in array/Map fields or nested Entry(this) objects.
	t.Run("readonly_container_field_closures_and_nested_entry_owner_closure", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "array_field_mutating_closure",
				src: `export class Holder {
  x: i32 = 0;
  fns: (() => void)[] = [];
  constructor() { this.fns.push(() => { this.x = this.x + 1; }); }
}
export function test(h: DeepReadonly<Holder>): void { h.fns[0](); }`,
			},
			{
				name: "map_field_mutating_closure",
				src: `export class Holder {
  x: i32 = 0;
  mp: Map<string, () => void> = new Map<string, () => void>();
  constructor() { this.mp.set("mut", () => { this.x = this.x + 1; }); }
}
export function test(h: DeepReadonly<Holder>): void {
  const fn = h.mp.get("mut");
  if (fn !== undefined) { fn(); }
}`,
			},
			{
				name: "array_of_entry_capturing_owner",
				src: `class Entry {
  cb: () => void;
  constructor(owner: Holder) { this.cb = () => { owner.total = owner.total + 1; }; }
}
export class Holder {
  total: i32 = 0;
  entries: Entry[] = [];
  constructor() { this.entries.push(new Entry(this)); }
}
export function test(h: DeepReadonly<Holder>): void { h.entries[0].cb(); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r94_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected DeepReadonly<Holder> container closure rejection, got ok", tc.name)
			}
		}
		// Positive control: h.fns.length and pure closures in array fields remain allowed.
		okSrc := `export class Holder {
  x: i32 = 1;
  fns: (() => void)[] = [];
  pureFns: (() => i32)[] = [() => this.x];
  constructor() { this.fns.push(() => { this.x = this.x + 1; }); }
}
export function ok(h: DeepReadonly<Holder>): i32 {
  const n = h.fns.length;
  return wrapI32(n) + h.pureFns[0]();
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r94_h2_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected h.fns.length and pureFns[0]() on DeepReadonly<Holder> to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 5. HIGH-3: 2-level & 3-level nested synchronous closure borrow escape into grandparent variable is rejected with r01-span-escape.
	t.Run("nested_multi_level_sync_closure_borrow_escape", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "2level_callSync",
				src: `function callSync(fn: () => void): void { fn(); }
export function testSync2LevelRead(): i32 {
  let s: ReadSpan<i32> | undefined = undefined;
  callSync(() => {
    const mid: i32[] = [10, 20];
    callSync(() => {
      s = readSpan(mid, 0 as u32, 1 as u32);
    });
  });
  if (s !== undefined) { return s[0]; }
  return 0;
}`,
			},
			{
				name: "2level_forEach",
				src: `export function testForEach2Level(): i32 {
  let s: ReadSpan<i32> | undefined = undefined;
  const outer: i32[] = [1];
  outer.forEach((_a: i32) => {
    const mid: i32[] = [10, 20];
    outer.forEach((_b: i32) => {
      s = readSpan(mid, 0 as u32, 1 as u32);
    });
  });
  if (s !== undefined) { return s[0]; }
  return 0;
}`,
			},
			{
				name: "3level_callSync",
				src: `function callSync(fn: () => void): void { fn(); }
export function testSync3LevelRead(): i32 {
  let s: ReadSpan<i32> | undefined = undefined;
  callSync(() => {
    const mid: i32[] = [10, 20];
    callSync(() => {
      callSync(() => {
        s = readSpan(mid, 0 as u32, 1 as u32);
      });
    });
  });
  if (s !== undefined) { return s[0]; }
  return 0;
}`,
			},
			{
				name: "span_param_escape_to_outer_env",
				src: `function withLocalSpan(fn: (sp: ReadSpan<i32>) => void): void {
  const local: i32[] = [7, 8];
  fn(readSpan(local, 0 as u32, 1 as u32));
}
export function testSpanParamEscape(): i32 {
  let s: ReadSpan<i32> | undefined = undefined;
  withLocalSpan((sp: ReadSpan<i32>) => {
    s = sp;
  });
  if (s !== undefined) { return s[0]; }
  return 0;
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r94_h3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-span-escape") {
				t.Fatalf("%s: expected r01-span-escape, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: assigning outer function's own parameter span inside a sync closure stays valid.
		okSrc := `function callSync(fn: () => void): void { fn(); }
export function okOwnSpanParam(sp: ReadSpan<i32>): i32 {
  let s: ReadSpan<i32> | undefined = undefined;
  callSync(() => {
    s = sp;
  });
  if (s !== undefined) { return s[0]; }
  return 0;
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r94_h3_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected assigning outer own span param in sync closure to succeed, got %+v", rOk.Diagnostics)
		}
	})
}

func TestTsfgReview95AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH: Readonly<T> / DeepReadonly<T> container-held mutating closures cannot escape or be invoked
	// through some/every/reduce, nested closure captures (Array/Map/Set), array/object wrappers, spreads,
	// helper arguments, returns, or ReadSpan borrows.
	t.Run("readonly_container_closures_hof_capture_and_escape", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "arr_some",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { h.fns.some((fn) => { fn(); return true; }); }`,
			},
			{
				name: "arr_every",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { h.fns.every((fn) => { fn(); return true; }); }`,
			},
			{
				name: "arr_reduce",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): i32 { return h.fns.reduce((acc: i32, fn) => { fn(); return acc; }, 0 as i32); }`,
			},
			{
				name: "closure_capture_array",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const arr = h.fns; const g = () => { arr[0](); }; g(); }`,
			},
			{
				name: "closure_capture_2level_skip_empty_env",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const arr = h.fns; const g = () => { const k = () => { for (const fn of arr) { fn(); } }; k(); }; g(); }`,
			},
			{
				name: "closure_capture_map",
				src: `class Holder {
  x: i32 = 0 as i32;
  m: Map<string, () => void> = new Map<string, () => void>();
  constructor() { this.m.set("k", () => { this.x = 1 as i32; }); }
}
export function f(h: DeepReadonly<Holder>): void { const mm = h.m; const g = () => { const fn = mm.get("k"); if (fn !== undefined) { fn(); } }; g(); }`,
			},
			{
				name: "closure_capture_set",
				src: `class Holder {
  x: i32 = 0 as i32;
  s: Set<() => void> = new Set<() => void>();
  constructor() { this.s.add(() => { this.x = 1 as i32; }); }
}
export function f(h: DeepReadonly<Holder>): void { const ss = h.s; const g = () => { for (const fn of ss) { fn(); } }; g(); }`,
			},
			{
				name: "wrap_array_lit",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const w = [h.fns]; w[0][0](); }`,
			},
			{
				name: "wrap_object_lit",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const o = { a: h.fns }; o.a[0](); }`,
			},
			{
				name: "spread_copy",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const c = [...h.fns]; c[0](); }`,
			},
			{
				name: "pass_to_helper",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
function runFirst(xs: ReadonlyArray<() => void>): void { xs[0](); }
export function f(h: DeepReadonly<Holder>): void { runFirst(h.fns); }`,
			},
			{
				name: "return_from_helper",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
function leak(h: DeepReadonly<Holder>): ReadonlyArray<() => void> { return h.fns; }
export function f(h: DeepReadonly<Holder>): void { leak(h)[0](); }`,
			},
			{
				name: "readspan_borrow",
				src: `class Holder { x: i32 = 0 as i32; fns: Array<() => void> = [() => { this.x = 1 as i32; }]; }
export function f(h: DeepReadonly<Holder>): void { const sp = readSpan(h.fns, 0 as u32, 1 as u32); sp[0](); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r95_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: container metadata (length/size/has) and non-mutating closure containers remain valid.
		okSrc := `export class Holder {
  x: i32 = 1 as i32;
  fns: Array<() => void> = [() => { this.x = 2 as i32; }];
  pureFns: Array<() => i32> = [() => this.x];
  m: Map<string, () => void> = new Map<string, () => void>();
  constructor() { this.m.set("k", () => { this.x = 3 as i32; }); }
}
function runPure(xs: ReadonlyArray<() => i32>): i32 { return xs[0](); }
export function ok(h: DeepReadonly<Holder>): i32 {
  const n = wrapI32(h.fns.length) + h.m.size;
  const hasK = h.m.has("k") ? (1 as i32) : (0 as i32);
  return n + hasK + runPure(h.pureFns);
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r95_h1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected metadata reads and pureFns helper call to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 2. MEDIUM: `as const` follows standard TS semantics consistently across object/array/tuple nesting:
	// syntactic literal properties & tuple slots are deeply readonly, while non-literal `new Box()` / var refs stay mutable.
	t.Run("as_const_consistent_semantics_across_literals_and_new_instances", func(t *testing.T) {
		okSrc := `class Box { x: i32 = 0 as i32; }
export function ok(): i32 {
  const t1 = [new Box()] as const;
  t1[0].x = 1 as i32;
  const t2 = [{ b: new Box() }] as const;
  t2[0].b.x = 2 as i32;
  const t3 = { a: { b: new Box() } } as const;
  t3.a.b.x = 3 as i32;
  const t4 = { x: [new Box()] } as const;
  t4.x[0].x = 4 as i32;
  const inner = { x: 5 as i32 };
  const t5 = [inner] as const;
  t5[0].x = 6 as i32;
  return t1[0].x + t2[0].b.x + t3.a.b.x + t4.x[0].x + t5[0].x;
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r95_m1_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected mutating fields of non-literal new Box() / local refs inside `as const` to succeed consistently, got %+v", rOk.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "tuple_slot_assign",
				src:  `class Box { x: i32 = 0 as i32; } export function f(): void { const t1 = [new Box()] as const; t1[0] = new Box(); }`,
			},
			{
				name: "nested_obj_prop_assign",
				src:  `class Box { x: i32 = 0 as i32; } export function f(): void { const t2 = [{ b: new Box() }] as const; t2[0].b = new Box(); }`,
			},
			{
				name: "deep_literal_field_assign",
				src:  `export function f(): void { const t = [{ a: { x: 1 as i32 } }] as const; t[0].a.x = 2 as i32; }`,
			},
			{
				name: "nested_tuple_slot_assign",
				src:  `class Box { x: i32 = 0 as i32; } export function f(): void { const t4 = { x: [new Box()] } as const; t4.x[0] = new Box(); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r95_m1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected readonly rejection on `as const` literal slot/property, got ok", tc.name)
			}
		}
	})

	// 3. LOW: Anonymous `struct_lit` borrow-escape diagnostics must never emit empty-file `@:0:0` spans.
	t.Run("anon_struct_lit_span_escape_no_empty_span", func(t *testing.T) {
		src := `export function f(): i32 {
  const a: Array<i32> = [1 as i32];
  const o = { s: readSpan(a, 0 as u32, 1 as u32) };
  return o.s[0];
}`
		r := compileHirTest(t, inputFile{Path: "/src/r95_l1.ts", Content: src})
		if r.Status != "error" || !hasCode(r.Diagnostics, "r01-span-escape") {
			t.Fatalf("expected r01-span-escape, got status=%s diags=%+v", r.Status, r.Diagnostics)
		}
		for _, d := range r.Diagnostics {
			if d.Span.File == "" {
				t.Fatalf("unexpected empty-file diagnostic span: %+v", d)
			}
		}
	})
}

func TestTsfgReview96AdversarialRegressions(t *testing.T) {
	hasCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: Object literal & structural interface container-held mutating closures (push, assign, Map.set, Set.add, inline literal, aliased local, helper call).
	t.Run("objlit_and_interface_container_mutating_closures", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "iface_array_push",
				src: `interface Box { x: i32; fns: Array<() => void>; }
export function test(): void {
  const box: Box = { x: 0 as i32, fns: [] };
  box.fns.push(() => { box.x = 1 as i32; });
  const r: DeepReadonly<Box> = box;
  r.fns[0]();
}`,
			},
			{
				name: "struct_lit_array_push",
				src: `export function test(): void {
  const box: { x: i32; fns: Array<() => void> } = { x: 0 as i32, fns: [] };
  box.fns.push(() => { box.x = 1 as i32; });
  const r: DeepReadonly<{ x: i32; fns: Array<() => void> }> = box;
  r.fns[0]();
}`,
			},
			{
				name: "iface_array_reassign",
				src: `interface Box { x: i32; fns: Array<() => void>; }
export function test(): void {
  const box: Box = { x: 0 as i32, fns: [] };
  box.fns = [() => { box.x = 1 as i32; }];
  const r: DeepReadonly<Box> = box;
  r.fns[0]();
}`,
			},
			{
				name: "iface_map_set",
				src: `interface Box { x: i32; mp: Map<string, () => void>; }
export function test(): void {
  const box: Box = { x: 0 as i32, mp: new Map<string, () => void>() };
  box.mp.set("k", () => { box.x = 1 as i32; });
  const r: DeepReadonly<Box> = box;
  const fn = r.mp.get("k");
  if (fn !== undefined) { fn(); }
}`,
			},
			{
				name: "iface_set_add",
				src: `interface Box { x: i32; st: Set<() => void>; }
export function test(): void {
  const box: Box = { x: 0 as i32, st: new Set<() => void>() };
  box.st.add(() => { box.x = 1 as i32; });
  const r: DeepReadonly<Box> = box;
  for (const fn of r.st) { fn(); }
}`,
			},
			{
				name: "iface_aliased_local_push",
				src: `interface Box { x: i32; fns: Array<() => void>; }
export function test(): void {
  const box: Box = { x: 0 as i32, fns: [] };
  const fns = box.fns;
  fns.push(() => { box.x = 1 as i32; });
  const r: DeepReadonly<Box> = box;
  r.fns[0]();
}`,
			},
			{
				name: "iface_helper_populates_container",
				src: `interface Box { x: i32; fns: Array<() => void>; }
function addMut(fns: Array<() => void>, b: Box): void { fns.push(() => { b.x = 1 as i32; }); }
export function test(): void {
  const box: Box = { x: 0 as i32, fns: [] };
  addMut(box.fns, box);
  const r: DeepReadonly<Box> = box;
  r.fns[0]();
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r96_h1_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 2. HIGH-2: Nested sub-containers (`arr2d[0].push`, `mp.get("k").push`, `arr2d[0][0] = ...`, multi-hop local alias).
	t.Run("nested_subcontainers_mutating_closures", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "arr2d_push",
				src: `class Holder {
  x: i32 = 0 as i32;
  arr2d: Array<Array<() => void>> = [[]];
  constructor() { this.arr2d[0].push(() => { this.x = 1 as i32; }); }
}
export function f(h: DeepReadonly<Holder>): void { h.arr2d[0][0](); }`,
			},
			{
				name: "map_of_array_push",
				src: `class Box {
  x: i32 = 0 as i32;
  mp: Map<string, Array<() => void>> = new Map<string, Array<() => void>>();
  constructor() {
    this.mp.set("k", []);
    const arr = this.mp.get("k");
    if (arr !== undefined) { arr.push(() => { this.x = 1 as i32; }); }
  }
}
export function f(h: DeepReadonly<Box>): void {
  const arr = h.mp.get("k");
  if (arr !== undefined) { arr[0](); }
}`,
			},
			{
				name: "map_of_array_2hop_alias",
				src: `class Box {
  x: i32 = 0 as i32;
  mp: Map<string, Array<() => void>> = new Map<string, Array<() => void>>();
  constructor() {
    this.mp.set("k", []);
    const m = this.mp;
    const arr = m.get("k");
    if (arr !== undefined) { arr.push(() => { this.x = 1 as i32; }); }
  }
}
export function f(h: DeepReadonly<Box>): void {
  const arr = h.mp.get("k");
  if (arr !== undefined) { arr[0](); }
}`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r96_h2_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
	})

	// 3. HIGH-3: Helper function (direct, transitive, or factory return) populating a class container field.
	t.Run("helper_function_populates_class_container_field", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "direct_helper_push",
				src: `function addMut(fns: Array<() => void>, h: Holder): void {
  fns.push(() => { h.x += 1 as i32; });
}
class Holder {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { addMut(this.fns, this); }
}
export function f(h: DeepReadonly<Holder>): void { h.fns[0](); }`,
			},
			{
				name: "transitive_helper_push",
				src: `function addLeaf(fns: Array<() => void>, h: Holder): void {
  fns.push(() => { h.x += 1 as i32; });
}
function addMid(fns: Array<() => void>, h: Holder): void {
  addLeaf(fns, h);
}
class Holder {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { addMid(this.fns, this); }
}
export function f(h: DeepReadonly<Holder>): void { h.fns[0](); }`,
			},
			{
				name: "factory_return_container",
				src: `function makeMutFns(h: Holder): Array<() => void> {
  const a: Array<() => void> = [];
  a.push(() => { h.x += 1 as i32; });
  return a;
}
class Holder {
  x: i32 = 0 as i32;
  fns: Array<() => void> = [];
  constructor() { this.fns = makeMutFns(this); }
}
export function f(h: DeepReadonly<Holder>): void { h.fns[0](); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r96_h3_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" || !hasCode(r.Diagnostics, "r01-d-scalar-type") {
				t.Fatalf("%s: expected r01-d-scalar-type rejection, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
			}
		}
		// Positive control: helper pushing only pure closures does not poison DeepReadonly<Holder>.
		okSrc := `function addPure(fns: Array<() => i32>): void { fns.push(() => 42 as i32); }
export class Holder {
  x: i32 = 1 as i32;
  fns: Array<() => i32> = [];
  constructor() { addPure(this.fns); }
}
export function ok(h: DeepReadonly<Holder>): i32 { return h.fns[0](); }`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r96_h3_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure helper-populated container on DeepReadonly<Holder> to succeed, got %+v", rOk.Diagnostics)
		}
	})

	// 4. MEDIUM-4: Pure getters returning `DeepReadonly<Array<() => T>>` / `ReadonlyArray<() => T>` or `ReadonlyArray<Box>`
	// succeed on `DeepReadonly<Holder>`, while mutating closure getters and shallow `Readonly<Holder>` mutable leaks still reject.
	t.Run("pure_getters_on_deep_readonly_and_mutating_controls", func(t *testing.T) {
		okSrc := `class Box { x: i32 = 7 as i32; }
export class Holder {
  x: i32 = 3 as i32;
  private _pure: Array<() => i32> = [];
  private _children: Array<Box> = [new Box()];
  constructor() { this._pure.push(() => this.x); }
  get pureFns(): DeepReadonly<Array<() => i32>> { return this._pure; }
  get children(): ReadonlyArray<Box> { return this._children; }
}
export function readDeep(h: DeepReadonly<Holder>): i32 {
  return h.pureFns[0]() + h.children[0].x;
}
export function readShallowPure(h: Readonly<Holder>): i32 {
  return h.pureFns[0]();
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r96_m4_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected pure getters on DeepReadonly<Holder> and Readonly<Holder> to succeed, got %+v", rOk.Diagnostics)
		}

		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "deep_write_returned_child",
				src: `class Box { x: i32 = 7 as i32; }
class Holder {
  private _children: Array<Box> = [new Box()];
  get children(): ReadonlyArray<Box> { return this._children; }
}
export function bad(h: DeepReadonly<Holder>): void { h.children[0].x = 9 as i32; }`,
			},
			{
				name: "shallow_readonly_children_leak",
				src: `class Box { x: i32 = 7 as i32; }
class Holder {
  private _children: Array<Box> = [new Box()];
  get children(): ReadonlyArray<Box> { return this._children; }
}
export function bad(h: Readonly<Holder>): void { h.children[0].x = 9 as i32; }`,
			},
			{
				name: "getter_returning_mutating_closure_array",
				src: `class Holder {
  x: i32 = 0 as i32;
  private _bad: Array<() => void> = [];
  constructor() { this._bad.push(() => { this.x = 1 as i32; }); }
  get badFns(): DeepReadonly<Array<() => void>> { return this._bad; }
}
export function bad(h: DeepReadonly<Holder>): void { h.badFns[0](); }`,
			},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r96_m4_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
		}

		// LSP completion on DeepReadonly<Holder> keeps pureFns & children while hiding badFns.
		lspSrc := `class Box { x: i32 = 7 as i32; }
class Holder {
  x: i32 = 3 as i32;
  private _pure: Array<() => i32> = [];
  private _bad: Array<() => void> = [];
  private _children: Array<Box> = [new Box()];
  constructor() { this._pure.push(() => this.x); this._bad.push(() => { this.x = 1 as i32; }); }
  get pureFns(): DeepReadonly<Array<() => i32>> { return this._pure; }
  get badFns(): DeepReadonly<Array<() => void>> { return this._bad; }
  get children(): ReadonlyArray<Box> { return this._children; }
}
export function f(h: DeepReadonly<Holder>): void {
  h.
}`
		comp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/r96_m4_lsp.ts", Line: 12, Character: 4,
			Files: map[string]string{"/src/r96_m4_lsp.ts": lspSrc},
		})
		labels := map[string]bool{}
		for _, it := range comp.Completions {
			labels[it.Label] = true
		}
		if !labels["pureFns"] || !labels["children"] {
			t.Fatalf("expected pureFns and children in DeepReadonly<Holder> completions, got %+v", comp.Completions)
		}
		if labels["badFns"] {
			t.Fatalf("expected mutating getter badFns to be filtered from DeepReadonly<Holder> completions, got %+v", comp.Completions)
		}
	})
}
