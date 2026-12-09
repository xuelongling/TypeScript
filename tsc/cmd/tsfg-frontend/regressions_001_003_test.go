// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 1-3).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTsfgReview1AdversarialRegressions(t *testing.T) {
	// 1. Namespace import containing generic class + enum (must NOT SIGSEGV)
	t.Run("namespace_import_generic_and_enum", func(t *testing.T) {
		r := compileHirTest(t,
			inputFile{Path: "/src/main.ts", Content: `import * as ns from "./b"; export function main(): i32 { const b = new ns.Box<i32>(10); return b.v + ns.Dir.Up; }`},
			inputFile{Path: "/src/b.ts", Content: `export enum Dir { Up = 1, Down = 2 } export class Box<T> { constructor(public v: T) {} }`},
		)
		if r.Status != "ok" {
			t.Fatalf("expected ok for namespace import generic+enum, got %+v", r.Diagnostics)
		}
	})

	// 2. Computed property names rejected cleanly in HIR and never panic in LSP documentSymbol
	t.Run("computed_props_no_panic", func(t *testing.T) {
		r1 := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: `export function f(): void { const o = { ["__proto__"]: 1 }; }`})
		if r1.Status != "error" || len(r1.Diagnostics) == 0 || r1.Diagnostics[0].Code != "r01-forbid-proto" {
			t.Fatalf("expected r01-forbid-proto on computed __proto__, got %+v", r1.Diagnostics)
		}
		r2 := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: `const k = "abc"; export class C { [k](): i32 { return 1; } }`})
		if r2.Status != "error" || r2.Diagnostics[0].Code != "r01-forbid-computed-prop" {
			t.Fatalf("expected r01-forbid-computed-prop, got %+v", r2.Diagnostics)
		}
		lspSym := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol",
			File:   "/src/main.ts",
			Files:  map[string]string{"/src/main.ts": `const k = "abc"; class C { [k](): i32 { return 1; } }`},
		})
		if lspSym.Status != "ok" {
			t.Fatalf("LSP documentSymbol should not fail on computed method, got %+v", lspSym)
		}
	})

	// 3. Closure capture pre-scan: loop cond/update use env_var, sibling blocks don't collide, param & for_of lift, exact depth
	t.Run("closure_capture_soundness", func(t *testing.T) {
		src := `
export function loopFor(): i32 {
  const fns: Array<() => i32> = [];
  for (let i: i32 = 0; i < 3; i = i + 1) {
    fns.push(() => i);
  }
  return fns[0]();
}
export function shadowBlocks(): i32 {
  let f1: () => i32 = () => 0;
  let f2: () => i32 = () => 0;
  { const x: i32 = 1; f1 = () => x; }
  { const x: i32 = 2; f2 = () => x; }
  return f1() + f2();
}
export function captureParam(p: i32): () => i32 {
  p = p + 1;
  return () => p;
}
export function multiLevelSkipEmpty(a: i32): () => () => i32 {
  return () => () => a;
}
export function multiLevelWithMid(a: i32): () => () => i32 {
  return () => {
    const b: i32 = 2;
    return () => a + b;
  };
}
export function captureForOf(xs: i32[]): Array<() => i32> {
  const out: Array<() => i32> = [];
  for (const x of xs) { out.push(() => x); }
  return out;
}
`
		r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if r.Status != "ok" {
			t.Fatalf("closure soundness compile failed: %+v", r.Diagnostics)
		}
		byName := map[string]*tsfgHirFunction{}
		for i := range r.Program.Functions {
			byName[r.Program.Functions[i].Name] = &r.Program.Functions[i]
		}
		// loopFor: cond & update must BOTH use env_var (not local!), FreshEnv == true
		lf := byName["loopFor"]
		forStmt := lf.Body[1]
		if !forStmt.FreshEnv || forStmt.Cond.Left.Kind != "env_var" || forStmt.Update.Left.Kind != "env_var" {
			t.Fatalf("loopFor expected FreshEnv and env_var in cond/update, got fresh=%v cond=%+v upd=%+v", forStmt.FreshEnv, forStmt.Cond.Left, forStmt.Update.Left)
		}
		// shadowBlocks: two distinct envSlots (0 and 1)
		sb := byName["shadowBlocks"]
		if len(sb.OwnEnvSlots) != 2 || sb.Body[2].Body[0].EnvSlot == sb.Body[3].Body[0].EnvSlot {
			t.Fatalf("shadowBlocks collided env slots: own=%+v b1=%d b2=%d", sb.OwnEnvSlots, sb.Body[2].Body[0].EnvSlot, sb.Body[3].Body[0].EnvSlot)
		}
		// captureParam: param captured + write uses env_var + unannotated closure returns i32
		cp := byName["captureParam"]
		if !cp.Params[0].Captured || cp.Body[0].Expr.Left.Kind != "env_var" {
			t.Fatalf("captureParam param not lifted: param=%+v stmt=%+v", cp.Params[0], cp.Body[0].Expr.Left)
		}
		// multiLevelSkipEmpty: innermost closure skips empty middle env -> Depth=0, EnvDepth=1
		foundSkip, foundMid := false, false
		for _, fn := range r.Program.Functions {
			if strings.Contains(fn.ID, "multiLevelSkipEmpty") && len(fn.Captures) == 1 && fn.Captures[0].Name == "a" {
				foundSkip = fn.Captures[0].Depth == 0 && fn.Body[0].Expr.EnvDepth == 1
			}
			if strings.Contains(fn.ID, "multiLevelWithMid") && len(fn.Captures) == 2 {
				var aDepth, bDepth int = -1, -1
				for _, c := range fn.Captures {
					if c.Name == "a" {
						aDepth = c.Depth
					}
					if c.Name == "b" {
						bDepth = c.Depth
					}
				}
				foundMid = aDepth == 1 && bDepth == 0
			}
		}
		if !foundSkip || !foundMid {
			t.Fatalf("multi-level closure env depths wrong: skip=%v mid=%v", foundSkip, foundMid)
		}
		// captureForOf: for_of has Captured=true and FreshEnv=true
		cf := byName["captureForOf"]
		if !cf.Body[1].Captured || !cf.Body[1].FreshEnv {
			t.Fatalf("captureForOf not lifted: %+v", cf.Body[1])
		}
	})

	// 4. @system and @gpu_kernel semantic & transitive effect legality
	t.Run("kernel_semantic_and_effect_checks", func(t *testing.T) {
		cases := []struct {
			name string
			code string
			want string
		}{
			{"sys_alias", `@component class P { x: f32 = 0.0; } @system export function s(q: Query<[Read<P>, Write<P>]>): void { for (const [a, b] of q) { b.x = a.x; } }`, "r10-query-alias-conflict"},
			{"sys_transitive_throw", `@component class P { x: f32 = 0.0; } function helper(): void { throw "boom"; } @system export function s(q: Query<[Write<P>]>): void { helper(); for (const [p] of q) { p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"sys_alloc", `@component class P { x: f32 = 0.0; } class Foo { x: i32 = 1; } @system export function s(q: Query<[Write<P>]>): void { const f = new Foo(); for (const [p] of q) { p.x = toF32(f.x); } }`, "r10-kernel-illegal-effect"},
			{"gpu_wg_zero", `@gpu_kernel({ workgroupSize: 0 }) export function k(b: StorageBuffer<f32>): void { b[gpuGlobalInvocationIdX()] = 1.0; }`, "r11-gpu-invalid-workgroup"},
			{"gpu_throw", `@gpu_kernel({ workgroupSize: 64 }) export function k(b: StorageBuffer<f32>): void { throw "bad"; }`, "r11-gpu-illegal-effect"},
		}
		for _, tc := range cases {
			r := compileHirTest(t, inputFile{Path: "/src/k.ts", Content: tc.code})
			if r.Status != "error" {
				t.Fatalf("%s: expected error %s, got ok", tc.name, tc.want)
			}
			ok := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.want {
					ok = true
				}
			}
			if !ok {
				t.Fatalf("%s: expected %s, got %+v", tc.name, tc.want, r.Diagnostics)
			}
		}
	})

	// 5. Generic scalar preservation & zero duplicate closures
	t.Run("generics_scalar_preservation_no_dup_closure", func(t *testing.T) {
		src := `
class Box<T> {
  constructor(public v: T) {}
  getInferred() { return this.v; }
  pairWith<U>(u: U): [T, U] { return [this.v, u]; }
}
function apply<T, U>(x: T, fn: (v: T) => U): U { return fn(x); }
export function testGen(k: i8, f: f32, arr: i32[]): i32 {
  const b = new Box(k);
  const g: i8 = b.getInferred();
  const pr: [i8, f32] = b.pairWith(f);
  const mapped: i32[] = arr.map((x) => x + 1);
  const applied: i32 = apply(mapped[0], (v: i32): i32 => v + 1);
  return toI32(g) + toI32(pr[0]) + toI32(pr[1]) + applied;
}
`
		r := compileHirTest(t, inputFile{Path: "/src/g.ts", Content: src})
		if r.Status != "ok" {
			t.Fatalf("generics scalar preservation failed: %+v", r.Diagnostics)
		}
		// Count closures inside testGen: must be exactly 2 (one for map, one for apply -- zero duplicates!)
		clCount := 0
		for _, fn := range r.Program.Functions {
			if fn.Kind == "closure" && strings.Contains(fn.ParentFnID, "testGen") {
				clCount++
				if fn.ReturnType != "i32" {
					t.Fatalf("closure %s erased return type to %s (expected i32)", fn.ID, fn.ReturnType)
				}
			}
		}
		if clCount != 2 {
			t.Fatalf("expected exactly 2 closures in testGen (no double lowering), got %d", clCount)
		}
	})

	// 6. R01 scalar & as-cast bypasses + setter-only exact type + @value ctor param + spoofed decorator + module hygiene
	t.Run("r01_bypasses_and_hygiene", func(t *testing.T) {
		neg := []struct {
			name  string
			files []inputFile
			want  string
		}{
			{"as_add", []inputFile{{Path: "/src/a.ts", Content: `export function f(): f32 { return (1 + 2) as f32; }`}}, "r01-d-scalar-type"},
			{"as_nullable", []inputFile{{Path: "/src/a.ts", Content: `export function f(u: i32 | undefined): f32 { return u as f32; }`}}, "r01-d-scalar-type"},
			{"ternary_untyped", []inputFile{{Path: "/src/a.ts", Content: `export function f(c: bool, a: i32, b: f32): i32 { const r = c ? a : b; return toI32(r); }`}}, "r01-d-scalar-type"},
			{"ternary_typed", []inputFile{{Path: "/src/a.ts", Content: `export function f(c: bool, a: i32, b: f32): f32 { const r: f32 = c ? a : b; return r; }`}}, "r01-d-scalar-type"},
			{"union_scalar", []inputFile{{Path: "/src/a.ts", Content: `export function f(a: i32): f32 | undefined { const x: f32 | undefined = a; return x; }`}}, "r01-d-scalar-type"},
			{"arrow_ret", []inputFile{{Path: "/src/a.ts", Content: `export function f(a: i32): () => f32 { return (): f32 => a; }`}}, "r01-d-scalar-type"},
			{"value_ctor_str", []inputFile{{Path: "/src/a.ts", Content: `@value export class Bad { constructor(public s: string) {} }`}}, "r01-value-nonvalue"},
			{"dup_paths", []inputFile{{Path: "a.ts", Content: `export const x: i32 = 1;`}, {Path: "/src/a.ts", Content: `export const x: i32 = 2;`}}, "r01-duplicate-file"},
			{"dts_any", []inputFile{{Path: "/src/main.ts", Content: `export const x: i32 = 1;`}, {Path: "/src/bad.d.ts", Content: `export declare function bad(x: any): void;`}}, "r01-forbid-any"},
		}
		for _, tc := range neg {
			r := compileHirTest(t, tc.files...)
			if r.Status != "error" {
				t.Fatalf("%s: expected error %s, got ok", tc.name, tc.want)
			}
			ok := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.want {
					ok = true
				}
			}
			if !ok {
				t.Fatalf("%s: expected %s, got %+v", tc.name, tc.want, r.Diagnostics)
			}
		}

		// Setter-only type error must cite f32, not f64!
		sr := compileHirTest(t, inputFile{Path: "/src/s.ts", Content: `class S { set val(v: f32) {} } export function f(s: S, a: i32): void { s.val = a; }`})
		if sr.Status != "error" || len(sr.Diagnostics) == 0 || !strings.Contains(sr.Diagnostics[0].Message, "'f32'") {
			t.Fatalf("setter-only mismatch should mention 'f32', got %+v", sr.Diagnostics)
		}

		// Anonymous export default function exported under "default" AND named export default NOT double-exported under name
		dr := compileHirTest(t,
			inputFile{Path: "/src/a.ts", Content: `export default function (x: i32): i32 { return x + 1; }`},
			inputFile{Path: "/src/b.ts", Content: `export default function namedDef(x: i32): i32 { return x + 2; }`},
		)
		if dr.Status != "ok" {
			t.Fatalf("default exports failed: %+v", dr.Diagnostics)
		}
		for _, m := range dr.Program.Modules {
			if m.Path == "/src/a.ts" && m.Exports["default"] == "" {
				t.Fatalf("anonymous export default missing: %+v", m.Exports)
			}
			if m.Path == "/src/b.ts" && (m.Exports["default"] == "" || m.Exports["namedDef"] != "") {
				t.Fatalf("named export default should only export under 'default', got %+v", m.Exports)
			}
		}

		// LSP dot-completion with prefix (`p.va`) + unified R01/@value diagnostics
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion",
			File:   "/src/main.ts",
			Files:  map[string]string{"/src/main.ts": "class P { val: i32 = 1; other: i32 = 2; }\nexport function f(p: P): i32 { return p.va }\n"},
			Line:   1, Character: 42,
		})
		if len(compResp.Completions) != 1 || compResp.Completions[0].Label != "val" {
			t.Fatalf("expected dot-prefix completion ['val'], got %+v", compResp.Completions)
		}

		// Malformed JSON on runTsfgHirV1 returns structured JSON error response with nil error
		var out bytes.Buffer
		if err := runTsfgHirV1(context.Background(), bytes.NewBufferString("{bad json"), &out); err != nil {
			t.Fatalf("runTsfgHirV1 should return structured JSON error, not Go error: %v", err)
		}
		var parsed tsfgHirResponse
		if err := json.Unmarshal(out.Bytes(), &parsed); err != nil || parsed.Status != "error" || len(parsed.Diagnostics) == 0 {
			t.Fatalf("expected structured JSON error response, got %q", out.String())
		}
	})
}

func TestTsfgReview2AdversarialRegressions(t *testing.T) {
	t.Run("getter_setter_assign_and_compound_prop_elem_set", func(t *testing.T) {
		src := `
class Holder {
  private _v: i32 = 0;
  public x: i32 = 1;
  get val(): i32 { return this._v; }
  set val(v: i32) { this._v = v; }
}
export function test(h: Holder, arr: i32[]): i32 {
  h.val = 10;
  h.val += 5;
  h.val++;
  h.x += 2;
  arr[0] += 3;
  return h.val + h.x + arr[0];
}
`
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files:    []inputFile{{Path: "/src/main.ts", Content: src}},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var testFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			if resp.Program.Functions[i].Name == "test" {
				testFn = &resp.Program.Functions[i]
				break
			}
		}
		if testFn == nil {
			t.Fatalf("missing test fn")
		}
		setterCalls := 0
		hasCompoundPropSet := false
		hasCompoundElemSet := false
		for _, st := range testFn.Body {
			if st.Kind == "expr" && st.Expr != nil {
				e := st.Expr
				if e.Kind == "assign" && e.Left != nil && e.Left.Kind == "method_call" {
					t.Fatalf("invalid assign with method_call LHS: %+v", e)
				}
				if e.Kind == "method_call" && strings.HasPrefix(e.Target, "set:") {
					setterCalls++
				} else if e.Kind == "seq" {
					for _, sub := range e.Args {
						if sub.Kind == "method_call" && strings.HasPrefix(sub.Target, "set:") {
							setterCalls++
						}
					}
				}
				if e.Kind == "prop_set" && e.Op == "+=" && e.Name == "x" {
					hasCompoundPropSet = true
				}
				if e.Kind == "elem_set" && e.Op == "+=" {
					hasCompoundElemSet = true
				}
			}
		}
		if setterCalls != 3 {
			t.Fatalf("expected 3 setter method_calls (=, +=, ++), got %d", setterCalls)
		}
		if !hasCompoundPropSet || !hasCompoundElemSet {
			t.Fatalf("expected compound prop_set & elem_set with Op='+=', got prop=%v elem=%v", hasCompoundPropSet, hasCompoundElemSet)
		}
		hasSetterEdge := false
		hasGetterEdge := false
		for _, dc := range testFn.DirectCalls {
			if strings.HasPrefix(dc, "set:") {
				hasSetterEdge = true
			}
			if strings.HasPrefix(dc, "get:") {
				hasGetterEdge = true
			}
		}
		if !hasSetterEdge || !hasGetterEdge {
			t.Fatalf("expected both setter and getter in DirectCalls, got %v", testFn.DirectCalls)
		}
	})

	t.Run("exponential_generic_budget_bounded", func(t *testing.T) {
		src := `
function blowup<T>(x: T, n: i32): i32 {
  if (n <= 0) return 0;
  return blowup<[T, T]>([x, x], n - 1);
}
export function main(): i32 { return blowup<i32>(1, 10); }
`
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files:    []inputFile{{Path: "/src/main.ts", Content: src}},
		})
		if resp.Status != "error" {
			t.Fatalf("expected error on exponential generic blowup")
		}
		found := false
		for _, d := range resp.Diagnostics {
			if d.Code == "r01-generic-budget" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected r01-generic-budget diagnostic, got %+v", resp.Diagnostics)
		}
	})

	t.Run("shorthand_this_and_nested_fn_captures", func(t *testing.T) {
		src := `
export function makeShorthand(x: i32): () => { x: i32 } {
  return () => ({ x });
}
class Box {
  v: i32;
  constructor(v: i32) {
    this.v = v;
  }
  getReader(): () => i32 {
    return () => this.v;
  }
}
export function forwardNested(): i32 {
  function readLater(): i32 {
    return later;
  }
  let later: i32 = 42;
  return readLater();
}
export function useBox(): i32 {
  const b = new Box(7);
  return b.getReader()();
}
`
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files:    []inputFile{{Path: "/src/main.ts", Content: src}},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var makeShFn, getReaderFn, fwdFn, readLaterFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			switch fn.Name {
			case "makeShorthand":
				makeShFn = fn
			case "Box#getReader":
				getReaderFn = fn
			case "forwardNested":
				fwdFn = fn
			case "readLater":
				readLaterFn = fn
			}
		}
		if makeShFn == nil || !makeShFn.NeedsEnv || len(makeShFn.OwnEnvSlots) == 0 || !makeShFn.Params[0].Captured {
			t.Fatalf("expected shorthand { x } to capture param x in makeShorthand: %+v", makeShFn)
		}
		if getReaderFn == nil || !getReaderFn.NeedsEnv || len(getReaderFn.Params) == 0 || !getReaderFn.Params[0].Captured || getReaderFn.Params[0].EnvSlot < 0 {
			t.Fatalf("expected this param in Box#getReader to be marked Captured with EnvSlot: %+v", getReaderFn)
		}
		if fwdFn == nil || !fwdFn.NeedsEnv || len(fwdFn.OwnEnvSlots) == 0 {
			t.Fatalf("expected forwardNested to allocate env slot for 'later': %+v", fwdFn)
		}
		if readLaterFn == nil || len(readLaterFn.Captures) != 1 || readLaterFn.Captures[0].Name != "later" {
			t.Fatalf("expected nested readLater to capture 'later', got %+v", readLaterFn)
		}
	})

	t.Run("r01_hex_floats_recursive_compat_shifts_chained_as_and_unannotated_returns", func(t *testing.T) {
		okSrc := `
export const hf32: f32 = 0x10;
export const bf64: f64 = 0b1010;
export const of16: f16 = 0o77;
export function caller(): i8 { return callee(); }
function callee() { return 7 as i8; }
export function doubleI8(x: i8) { return x + x; }
`
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files:    []inputFile{{Path: "/src/ok.ts", Content: okSrc}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected ok for hex/bin/oct floats + unannotated forward returns, got %+v", okResp.Diagnostics)
		}
		for _, fn := range okResp.Program.Functions {
			if fn.Name == "callee" && fn.ReturnType != "i8" {
				t.Fatalf("expected callee return i8, got %s", fn.ReturnType)
			}
			if fn.Name == "doubleI8" && fn.ReturnType != "i8" {
				t.Fatalf("expected doubleI8 return i8, got %s", fn.ReturnType)
			}
		}

		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"arr_elem_scalar_mismatch", `export function f(x: i32): f32[] { return [x]; }`, "r01-d-scalar-type"},
			{"obj_prop_scalar_mismatch", `export function f(x: i32): { a: f32 } { return { a: x }; }`, "r01-d-scalar-type"},
			{"obj_shorthand_scalar_mismatch", `export function f(a: i32): { a: f32 } { return { a }; }`, "r01-d-scalar-type"},
			{"arr_param_scalar_mismatch", `function g(xs: f32[]): void {} export function f(ys: i32[]): void { g(ys); }`, "r01-d-scalar-type"},
			{"map_set_scalar_mismatch", `export function f(x: i32): void { const m = new Map<i32, f32>(); m.set(1, x); }`, "r01-d-scalar-type"},
			{"set_add_scalar_mismatch", `export function f(x: i32): void { const s = new Set<f32>(); s.add(x); }`, "r01-d-scalar-type"},
			{"ctor_arg_scalar_mismatch", `class C { constructor(public x: f32) {} } export function f(a: i32): C { return new C(a); }`, "r01-d-scalar-type"},
			{"field_init_scalar_mismatch", `export const g: i32 = 1; class C { x: f32 = g; }`, "r01-d-scalar-type"},
			{"switch_case_scalar_mismatch", `export function f(a: i32, b: f32): i32 { switch (a) { case b: return 1; default: return 0; } }`, "r01-d-scalar-type"},
			{"nullish_scalar_mismatch", `export function f(a: i32 | undefined, b: f32): i32 { return a ?? b; }`, "r01-d-scalar-type"},
			{"shift_float_lhs", `export function f(x: f32): f32 { return x << 1; }`, "r01-d-scalar-type"},
			{"chained_as_unknown_laundering", `export function f(x: i32): f32 { return (x as unknown) as f32; }`, "r01-d-scalar-type"},
			{"strict_no_implicit_any", `export function f(x) { return x; }`, "TS7006"},
			{"strict_unannotated_recursive_return", `export function fact(n: i32) { if (n <= 1) return 1; return n * fact(n - 1); }`, "TS7023"},
			{"non_kernel_async_rejected", `export async function f(x: i32): Promise<i32> { return await x; }`, "r01-unsupported-async"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: bc.src}},
				})
				if r.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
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

	t.Run("kernel_class_alias_async_and_string_alloc_checks", func(t *testing.T) {
		// 1. @system on class rejected
		rClass := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/syscls.ts",
			Files:    []inputFile{{Path: "/src/syscls.ts", Content: `@system export class Bad { x: i32 = 0; }`}},
		})
		if rClass.Status != "error" {
			t.Fatalf("expected error for @system on class")
		}

		// 2. Aliased @component import caught by canonical ComponentID in Query
		rAlias := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files: []inputFile{
				{Path: "/src/comp.ts", Content: `@component export class Position { x: f32 = 0.0; }`},
				{Path: "/src/main.ts", Content: `
import { Position, Position as P } from "./comp";
@system export function conflict(q: Query<[Write<Position>, Read<P>]>): void {
  for (const [a, b] of q) { a.x = b.x; }
}
`},
			},
		})
		foundAlias := false
		for _, d := range rAlias.Diagnostics {
			if d.Code == "r10-query-alias-conflict" {
				foundAlias = true
			}
		}
		if !foundAlias {
			t.Fatalf("expected r10-query-alias-conflict on aliased component import, got %+v", rAlias.Diagnostics)
		}

		// 3. String concat / toUpperCase inside @system caught as r10-kernel-illegal-effect (alloc)
		rStr := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/strsys.ts",
			Files: []inputFile{{Path: "/src/strsys.ts", Content: `
@component class Pos { x: f32 = 0.0; }
function fmt(a: string): string { return a + "!"; }
@system export function badSys(q: Query<[Write<Pos>]>): void {
  const s = fmt("hi");
  for (const [p] of q) { if (s.length > 0) p.x = 1.0; }
}
`}},
		})
		foundStrEff := false
		for _, d := range rStr.Diagnostics {
			if d.Code == "r10-kernel-illegal-effect" {
				foundStrEff = true
			}
		}
		if !foundStrEff {
			t.Fatalf("expected r10-kernel-illegal-effect on transitive string alloc, got %+v", rStr.Diagnostics)
		}

		// 4. async/await inside @system caught as r10-kernel-illegal-effect (await)
		rAsync := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/asyncsys.ts",
			Files: []inputFile{{Path: "/src/asyncsys.ts", Content: `
@component class Pos { x: f32 = 0.0; }
async function waitStep(x: i32): Promise<i32> { return await x; }
@system export function badSys(q: Query<[Write<Pos>]>): void {
  waitStep(1);
  for (const [p] of q) { p.x = 1.0; }
}
`}},
		})
		foundAsyncEff := false
		for _, d := range rAsync.Diagnostics {
			if d.Code == "r10-kernel-illegal-effect" {
				foundAsyncEff = true
			}
		}
		if !foundAsyncEff {
			t.Fatalf("expected r10-kernel-illegal-effect on transitive async/await, got %+v", rAsync.Diagnostics)
		}
	})

	t.Run("generics_namespace_static_method_and_closure_inference", func(t *testing.T) {
		src := `
namespace A {
  export class Box<T> { constructor(public v: T) {} }
}
namespace B {
  export class Box<T> { constructor(public v: T) {} }
}
class Util {
  static id<T>(x: T): T { return x; }
}
function mapOne<T, U>(x: T, fn: (v: T) => U): U {
  return fn(x);
}
export function test(b: i8): i8 {
  const a1 = new A.Box<i32>(1);
  const b1 = new B.Box<i32>(2);
  const s1: i8 = Util.id(b);
  const s2: i8 = mapOne(b, (v) => 1 + v);
  if (a1.v + b1.v > 0) return s2;
  return s1;
}
`
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files:    []inputFile{{Path: "/src/main.ts", Content: src}},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		hasABox, hasBBox, hasStaticId, hasMapOne := false, false, false, false
		for _, td := range resp.Program.Types {
			if td.Name == "A.Box__i32" {
				hasABox = true
			}
			if td.Name == "B.Box__i32" {
				hasBBox = true
			}
		}
		for _, fn := range resp.Program.Functions {
			if fn.Name == "Util#id__i8" && fn.ReturnType == "i8" {
				hasStaticId = true
			}
			if fn.Name == "mapOne__i8__i8" && fn.ReturnType == "i8" {
				hasMapOne = true
			}
		}
		if !hasABox || !hasBBox || !hasStaticId || !hasMapOne {
			t.Fatalf("missing expected specializations: ABox=%v BBox=%v staticId=%v mapOne=%v", hasABox, hasBBox, hasStaticId, hasMapOne)
		}
	})

	t.Run("modules_export_default_order_and_ambient_namespace", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/a.ts",
			Files: []inputFile{
				{Path: "/src/a.ts", Content: `
import defVal from "./z";
import * as pkg from "./pkg";
export function run(x: i8): i8 {
  return pkg.pkgAdd(defVal, x);
}
`},
				{Path: "/src/z.ts", Content: `export default 10 as i8;`},
				{Path: "/src/pkg.d.ts", Content: `export declare function pkgAdd(a: i8, b: i8): i8;`},
			},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected ok for a.ts importing z.ts default & pkg.d.ts namespace, got %+v", resp.Diagnostics)
		}
		var runFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			if resp.Program.Functions[i].Name == "run" {
				runFn = &resp.Program.Functions[i]
				break
			}
		}
		if runFn == nil || len(runFn.Body) == 0 || runFn.Body[0].Expr == nil {
			t.Fatalf("missing run body")
		}
		call := runFn.Body[0].Expr
		if call.Kind != "call" || call.Target != "extern:/src/pkg.d.ts:pkgAdd" || call.Type != "i8" {
			t.Fatalf("expected extern pkgAdd call returning i8, got %+v", call)
		}
		if len(call.Args) != 2 || call.Args[0].Kind != "global" || call.Args[0].Target != "global:/src/z.ts:default" || call.Args[0].Type != "i8" {
			t.Fatalf("expected global:/src/z.ts:default i8 arg, got %+v", call.Args)
		}
	})

	t.Run("destructured_params_type_literal_obj_method_and_js_imports", func(t *testing.T) {
		okSrc := `
export function sumParts([a, b]: [i8, i8], { x }: { x: f32 }): f32 {
  const s: i8 = a + b;
  return toF32(s) + x;
}
`
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/main.ts",
			Files:    []inputFile{{Path: "/src/main.ts", Content: okSrc}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected ok for destructured params + type literal, got %+v", okResp.Diagnostics)
		}
		var sumFn *tsfgHirFunction
		for i := range okResp.Program.Functions {
			if okResp.Program.Functions[i].Name == "sumParts" {
				sumFn = &okResp.Program.Functions[i]
				break
			}
		}
		if sumFn == nil || len(sumFn.Body) < 4 {
			t.Fatalf("expected destructuring prologue vars in sumParts, got %+v", sumFn)
		}
		// Check struct_lit for `{ x: f32 }` preserved exact `f32`
		foundF32Struct := false
		for _, td := range okResp.Program.Types {
			if td.Kind == "struct_lit" && len(td.Fields) == 1 && td.Fields[0].Name == "x" && td.Fields[0].Type == "f32" {
				foundF32Struct = true
			}
		}
		if !foundF32Struct {
			t.Fatalf("expected struct_lit { x: f32 } to preserve exact f32")
		}

		// Object literal method rejected
		rObjMethod := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/m.ts",
			Files:    []inputFile{{Path: "/src/m.ts", Content: `export const o = { foo(): i32 { return 1; } };`}},
		})
		foundObjMethod := false
		for _, d := range rObjMethod.Diagnostics {
			if d.Code == "r01-unsupported-obj-method" {
				foundObjMethod = true
			}
		}
		if !foundObjMethod {
			t.Fatalf("expected r01-unsupported-obj-method, got %+v", rObjMethod.Diagnostics)
		}

		// Dynamic import("./b.js") rejected
		rDynJs := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/d.ts",
			Files:    []inputFile{{Path: "/src/d.ts", Content: `export function load() { return import("./b.js"); }`}},
		})
		foundDynJs := false
		for _, d := range rDynJs.Diagnostics {
			if d.Code == "r01-forbid-js-import" {
				foundDynJs = true
			}
		}
		if !foundDynJs {
			t.Fatalf("expected r01-forbid-js-import on dynamic import('./b.js'), got %+v", rDynJs.Diagnostics)
		}

		// import x = require("./b.js") rejected
		rReqJs := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/r.ts",
			Files:    []inputFile{{Path: "/src/r.ts", Content: `import b = require("./b.js"); export const x: i32 = 1;`}},
		})
		foundReqJs := false
		for _, d := range rReqJs.Diagnostics {
			if d.Code == "r01-forbid-js-import" {
				foundReqJs = true
			}
		}
		if !foundReqJs {
			t.Fatalf("expected r01-forbid-js-import on import = require('./b.js'), got %+v", rReqJs.Diagnostics)
		}
	})

	t.Run("lsp_single_program_accessors_anon_default_and_stdin_cap", func(t *testing.T) {
		// 1. Single-program LSP diagnostics catches aliased @component managed type & hot-reload signature warning together
		lspDiag := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/main.ts",
			Files: map[string]string{
				"/src/main.ts": `
type BadStr = string;
@component export class BadComp { name: BadStr = ""; }
export function tick(dt: f64): f64 { return dt; }
`,
			},
			PrevSignatures: map[string]string{"tick": "(f32)=>f32"},
		})
		hasCompErr, hasHrWarn := false, false
		for _, d := range lspDiag.Diagnostics {
			if d.Code == "r10-component-nonvalue" {
				hasCompErr = true
			}
			if d.Code == "r09-hot-reload-signature-change" {
				hasHrWarn = true
			}
		}
		if !hasCompErr || !hasHrWarn {
			t.Fatalf("expected unified LSP r10-component-nonvalue + r09-hot-reload-signature-change, got %+v", lspDiag.Diagnostics)
		}

		// 2. lspDocumentSymbols reports get/set accessors and anonymous default exports
		symResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "documentSymbol",
			File:   "/src/a.ts",
			Files: map[string]string{
				"/src/a.ts": `
export default class {
  private _v: i32 = 0;
  get v(): i32 { return this._v; }
  set v(x: i32) { this._v = x; }
}
`,
			},
		})
		if len(symResp.Symbols) != 1 || symResp.Symbols[0].Name != "default" {
			t.Fatalf("expected anonymous default class symbol, got %+v", symResp.Symbols)
		}
		hasGet, hasSet := false, false
		for _, ch := range symResp.Symbols[0].Children {
			if ch.Name == "v" && ch.Detail == "get" {
				hasGet = true
			}
			if ch.Name == "v" && ch.Detail == "set" {
				hasSet = true
			}
		}
		if !hasGet || !hasSet {
			t.Fatalf("expected get & set accessor symbols, got %+v", symResp.Symbols[0].Children)
		}
	})
}

func TestTsfgReview3AdversarialRegressions(t *testing.T) {
	t.Run("multilevel_closure_env_depth_and_recursive_nested_fn", func(t *testing.T) {
		src := `
export function outer(a: i32): () => i32 {
  function mid(b: i32): i32 {
    const inner = () => a;
    const useB = () => b;
    return inner() + useB();
  }
  return () => mid(10);
}
export function runFact(n: i32): i32 {
  function fact(k: i32): i32 {
    if (k <= 1) return 1;
    return k * fact(k - 1);
  }
  return fact(n);
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var outerFn, midFn, runFactFn, factFn *tsfgHirFunction
		var innerFn, useBFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			switch fn.Name {
			case "outer":
				outerFn = fn
			case "mid":
				midFn = fn
			case "runFact":
				runFactFn = fn
			case "fact":
				factFn = fn
			default:
				if len(fn.Captures) == 1 && fn.Captures[0].Name == "a" {
					innerFn = fn
				}
				if len(fn.Captures) == 1 && fn.Captures[0].Name == "b" {
					useBFn = fn
				}
			}
		}
		if outerFn == nil || !outerFn.NeedsEnv || midFn == nil || !midFn.NeedsEnv {
			t.Fatalf("expected outer & mid to have NeedsEnv=true: outer=%+v mid=%+v", outerFn, midFn)
		}
		if innerFn == nil || innerFn.Captures[0].Depth != 1 || len(innerFn.Body) == 0 || innerFn.Body[0].Expr == nil || innerFn.Body[0].Expr.EnvDepth != 2 {
			t.Fatalf("expected inner capture 'a' Depth=1 expr EnvDepth=2 (outer<-mid<-inner), got %+v", innerFn)
		}
		if useBFn == nil || useBFn.Captures[0].Depth != 0 || len(useBFn.Body) == 0 || useBFn.Body[0].Expr == nil || useBFn.Body[0].Expr.EnvDepth != 1 {
			t.Fatalf("expected useB capture 'b' Depth=0 expr EnvDepth=1 (mid<-useB), got %+v", useBFn)
		}
		if runFactFn == nil || !runFactFn.NeedsEnv || factFn == nil || len(factFn.Captures) != 1 || factFn.Captures[0].Name != "fact" {
			t.Fatalf("expected recursive nested fact to be captured in runFact env: runFact=%+v fact=%+v", runFactFn, factFn)
		}
		// Verify outer `return fact(n)` references fact via env_var(0,0), not local!
		foundEnvCall := false
		for _, st := range runFactFn.Body {
			if st.Kind == "return" && st.Expr != nil && st.Expr.Kind == "call_indirect" && st.Expr.Receiver != nil && st.Expr.Receiver.Kind == "env_var" {
				foundEnvCall = true
			}
		}
		if !foundEnvCall {
			t.Fatalf("expected runFact return to invoke fact via env_var, got body %+v", runFactFn.Body)
		}
	})

	t.Run("setter_single_eval_and_postfix_vs_prefix_value", func(t *testing.T) {
		src := `
class Holder {
  private _v: i32 = 10;
  get val(): i32 { return this._v; }
  set val(v: i32) { this._v = v; }
}
let calls: i32 = 0;
function getH(h: Holder): Holder { calls = calls + 1; return h; }
export function post(h: Holder): i32 { return getH(h).val++; }
export function pre(h: Holder): i32 { return ++getH(h).val; }
export function compound(h: Holder): i32 { return (getH(h).val += 5); }
`
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var countGetHCalls func(e *tsfgHirExpr) int
		countGetHCalls = func(e *tsfgHirExpr) int {
			if e == nil {
				return 0
			}
			n := 0
			if e.Kind == "call" && strings.HasSuffix(e.Target, ":getH") {
				n++
			}
			n += countGetHCalls(e.Left) + countGetHCalls(e.Right) + countGetHCalls(e.Receiver) + countGetHCalls(e.Cond) + countGetHCalls(e.Then) + countGetHCalls(e.Else)
			for _, a := range e.Args {
				n += countGetHCalls(a)
			}
			return n
		}
		for _, name := range []string{"post", "pre", "compound"} {
			var fn *tsfgHirFunction
			for i := range resp.Program.Functions {
				if resp.Program.Functions[i].Name == name {
					fn = &resp.Program.Functions[i]
					break
				}
			}
			if fn == nil || len(fn.Body) == 0 {
				t.Fatalf("missing fn %s", name)
			}
			var retExpr *tsfgHirExpr
			for _, st := range fn.Body {
				if st.Kind == "return" {
					retExpr = st.Expr
				}
			}
			if retExpr == nil || retExpr.Kind != "seq" || retExpr.Type != "i32" {
				t.Fatalf("%s: expected i32 seq return expr, got %+v", name, retExpr)
			}
			if got := countGetHCalls(retExpr); got != 1 {
				t.Fatalf("%s: expected getH called exactly ONCE in seq, got %d", name, got)
			}
			// Check postfix yields old temp whereas pre/compound yield new temp
			lastArg := retExpr.Args[len(retExpr.Args)-1]
			if lastArg.Kind != "local" {
				t.Fatalf("%s: expected final seq expr to be local temp, got %+v", name, lastArg)
			}
			// Find the setter call argument inside seq
			var setterArgName string
			for _, a := range retExpr.Args {
				if a.Kind == "method_call" && strings.HasPrefix(a.Target, "set:") && len(a.Args) == 1 {
					setterArgName = a.Args[0].Name
				}
			}
			if setterArgName == "" {
				t.Fatalf("%s: missing setter call in seq %+v", name, retExpr.Args)
			}
			if name == "post" && lastArg.Name == setterArgName {
				t.Fatalf("post: postfix ++ must yield old value temp, not new setter value %s", setterArgName)
			}
			if (name == "pre" || name == "compound") && lastArg.Name != setterArgName {
				t.Fatalf("%s: expected yielded temp %s to equal setter arg %s", name, lastArg.Name, setterArgName)
			}
		}
	})

	t.Run("hoisted_nested_unannotated_return_and_global_fn_init", func(t *testing.T) {
		src := `
export function useGlobal(): i8 { return gVal; }
export const gVal = doubleI8(3 as i8);
function doubleI8(x: i8) { return x + x; }
export function nested(x: i8): i8 {
  const inner = () => later;
  const later: i8 = x;
  function g(y: i8) { return y; }
  return g(inner());
}
`
		resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		foundGValI8 := false
		for _, g := range resp.Program.Globals {
			if g.Name == "gVal" && g.Type == "i8" {
				foundGValI8 = true
			}
		}
		if !foundGValI8 {
			t.Fatalf("expected global gVal to infer exact i8 from doubleI8, got %+v", resp.Program.Globals)
		}
	})

	t.Run("r01_bitwise_unknown_cast_destructuring_interface_and_union_eq", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
			code string
		}{
			{"bitand_f64", `export function f(a: f64, b: f64): f64 { return a & b; }`, "r01-d-scalar-type"},
			{"bitnot_f32", `export function f(a: f32): f32 { return ~a; }`, "r01-d-scalar-type"},
			{"bitor_assign_f64", `export function f(a: f64, b: f64): f64 { a |= b; return a; }`, "r01-d-scalar-type"},
			{"non_null_as_unknown_cast", `export function f(x: i32): f32 { return ((x as unknown)!) as f32; }`, "r01-d-scalar-type"},
			{"ternary_as_unknown_cast", `export function f(c: bool, x: i32): f32 { return (c ? (x as unknown) : (x as unknown)) as f32; }`, "r01-d-scalar-type"},
			{"unknown_var_as_scalar_cast", `export function f(x: i32): f32 { const u: unknown = x; return u as f32; }`, "r01-d-scalar-type"},
			{"obj_destructure_mismatch", `export function f(a: i32): f32 { const { x }: { x: f32 } = { x: a }; return x; }`, "r01-d-scalar-type"},
			{"arr_destructure_mismatch", `export function f(a: i32): f32 { const [x]: [f32] = [a]; return x; }`, "r01-d-scalar-type"},
			{"destructure_default_mismatch", `export function f(a: i32): f32 { const [x = a]: [f32 | undefined] = [undefined]; return x; }`, "r01-d-scalar-type"},
			{"interface_method_scalar_mismatch", `interface I { m(x: f32): i8; } class C implements I { m(x: i32): f64 { return 0.0; } } export function f(): I { return new C() as I; }`, "r01-d-scalar-type"},
			{"interface_implements_decl_mismatch", `interface I { m(x: f32): i8; } export class C implements I { m(x: i32): f64 { return 0.0; } }`, "r01-d-scalar-type"},
			{"scalar_vs_union_eq_mismatch", `export function f(a: i32, b: f32 | undefined): bool { return a === b; }`, "r01-d-scalar-type"},
			{"rest_param_rejected", `export function f(...args: i32[]): i32 { return args.length; }`, "r01-unsupported-rest"},
			{"rest_destructure_rejected", `export function f(o: { a: i32; b: i32 }): i32 { const { a, ...rest } = o; return a + rest.b; }`, "r01-unsupported-rest"},
			{"generic_system_rejected", `@component class P { x: f32 = 0; } @system export function s<T>(q: Query<[Write<P>]>): void { for (const [p] of q) { p.x = 1.0; } }`, "r10-kernel-illegal-effect"},
			{"generic_gpu_rejected", `@gpu_kernel export function g<T>(buf: StorageBuffer<f32>): void { buf[0] = 1.0; }`, "r11-gpu-illegal-effect"},
			{"generic_abi_rejected", `@abi export function ab<T>(x: T): T { return x; }`, "r04-abi-generic-forbidden"},
			{"dynamic_template_js_import", "export function load() { return import(`./b.js`); }", "r01-forbid-js-import"},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/bad.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected error, got ok", bc.name)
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

	t.Run("tuple_fn_sig_keyof_generic_extends_mono_collision_shadow_ambient_enum", func(t *testing.T) {
		src := `
import * as pkg from "./pkg";
enum Mode { A = 1, B = 2 }
class Base<T> {
  v: T;
  constructor(v: T) { this.v = v; }
  getV(): T { return this.v; }
}
class Derived extends Base<i32> {
  extra: i32;
  constructor(v: i32, e: i32) { super(v); this.extra = e; }
}
class Box<T> { constructor(public fn: T) {} }
export function run(NaN: i32, b: i8): i32 {
  const cb: (pair: [i32, f32], fl: bool) => i8 = (pair, fl) => fl ? b : (0 as i8);
  const k: keyof { a: i32; b: f32 } = "a";
  const d = new Derived(NaN, 2);
  const m = Mode.A;
  const ext: i8 = pkg.extId(b);
  const b1 = new Box<(x: f32, y: i32) => void>((x, y) => {});
  const b2 = new Box<(x: f32 | i32) => void>((x) => {});
  const ok = cb([d.getV(), 1.0 as f32], k === "a");
  const fns: Array<() => i8> = [() => ok];
  if (b1.fn !== null && b2.fn !== null) {
    return d.v + d.extra + m + toI32(ext) + toI32(fns[0]());
  }
  return 0;
}
`
		resp := compileHirTest(t,
			inputFile{Path: "/src/main.ts", Content: src},
			inputFile{Path: "/src/pkg.d.ts", Content: `export declare function extId<T>(x: T): T;`},
		)
		if resp.Status != "ok" {
			t.Fatalf("expected ok, got %+v", resp.Diagnostics)
		}
		var derivedTd *tsfgHirTypeDecl
		boxTypeIDs := map[string]bool{}
		for i := range resp.Program.Types {
			td := &resp.Program.Types[i]
			if td.Name == "Derived" {
				derivedTd = td
			}
			if strings.HasPrefix(td.Name, "Box__") {
				boxTypeIDs[td.ID] = true
			}
		}
		if derivedTd == nil || derivedTd.BaseClass != "type:/src/main.ts:Base__i32" {
			t.Fatalf("expected Derived to extend type:/src/main.ts:Base__i32, got %+v", derivedTd)
		}
		if len(boxTypeIDs) != 2 {
			t.Fatalf("expected 2 distinct monomorphized Box specializations (no sanitizer collision), got %v", boxTypeIDs)
		}
		// Verify Mode enum resolved to i32 (not f64)
		var runFn *tsfgHirFunction
		for i := range resp.Program.Functions {
			if resp.Program.Functions[i].Name == "run" {
				runFn = &resp.Program.Functions[i]
				break
			}
		}
		if runFn == nil {
			t.Fatalf("missing run fn")
		}
		for _, st := range runFn.Body {
			if st.Kind == "var" && st.Name == "m" && st.Type != "i32" {
				t.Fatalf("expected integer enum m to have HIR type i32, got %s", st.Type)
			}
			if st.Kind == "var" && st.Name == "k" && st.Type != "string" {
				t.Fatalf("expected keyof { a: i32; b: f32 } to resolve to string, got %s", st.Type)
			}
		}
	})

	t.Run("huge_exponent_float_fast_path_no_dos", func(t *testing.T) {
		start := time.Now()
		r := compileHirTest(t, inputFile{Path: "/src/big.ts", Content: `export const big: f16 = 1e10000000; export const tiny: f32 = -1e-10000000;`})
		elapsed := time.Since(start)
		if elapsed > 2*time.Second {
			t.Fatalf("huge exponent float parsing took too long: %v", elapsed)
		}
		foundOverflow := false
		for _, d := range r.Diagnostics {
			if d.Code == "r01-d-float-overflow" {
				foundOverflow = true
			}
		}
		if !foundOverflow {
			t.Fatalf("expected r01-d-float-overflow for 1e10000000, got %+v", r.Diagnostics)
		}
	})

	t.Run("lsp_oversized_line_eof_hover_shorthand_refs_and_method_sigs", func(t *testing.T) {
		// 1. --serve discards oversized line (>32 MiB) without crashing and still serves next line
		var inBuf bytes.Buffer
		oversized := strings.Repeat("x", tsfgMaxHirRequestBytes+1024)
		inBuf.WriteString(oversized)
		inBuf.WriteByte('\n')
		inBuf.WriteString(`{"action":"hover","file":"/src/empty.ts","files":{"/src/empty.ts":""},"line":0,"character":0}` + "\n")
		var outBuf bytes.Buffer
		if err := runTsfgLspV1(context.Background(), &inBuf, &outBuf, true); err != nil {
			t.Fatalf("runTsfgLspV1 serve failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 JSONL responses (oversized error + valid hover), got %d: %q", len(lines), outBuf.String())
		}
		var errResp, hoverResp tsfgLspResponse
		if err := json.Unmarshal([]byte(lines[0]), &errResp); err != nil || errResp.Status != "error" {
			t.Fatalf("expected oversized error response on line 1, got %q", lines[0])
		}
		if err := json.Unmarshal([]byte(lines[1]), &hoverResp); err != nil || hoverResp.Status != "ok" || hoverResp.Hover != nil {
			t.Fatalf("expected nil hover on empty file EOF, got %+v", hoverResp)
		}

		// 2. lspReferences finds shorthand object literal `{ x }`
		refResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "references",
			File:   "/src/ref.ts",
			Files: map[string]string{
				"/src/ref.ts": "export function make(x: i32): { x: i32 } { return { x }; }\n",
			},
			Line: 0, Character: 21,
		})
		if len(refResp.References) < 2 {
			t.Fatalf("expected shorthand { x } to be included in references (>=2 locations), got %+v", refResp.References)
		}

		// 3. lspCollectHotReloadSignatures tracks namespace + class methods with normalized whitespace
		sigResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/ns.ts",
			Files: map[string]string{
				"/src/ns.ts": `
namespace Game {
  export class Player {
    move(dx: f64): void {}
  }
}
`,
			},
			PrevSignatures: map[string]string{
				"Game.Player#move": "(f32)=>void",
			},
		})
		foundMethodSigChange := false
		for _, d := range sigResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				foundMethodSigChange = true
			}
		}
		if !foundMethodSigChange {
			t.Fatalf("expected r09-hot-reload-signature-change for Game.Player#move, got %+v", sigResp.Diagnostics)
		}
	})
}
