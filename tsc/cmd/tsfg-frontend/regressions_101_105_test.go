// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 101-105).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview101AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1, HIGH-2, MEDIUM-5: Reject UNC/multi-slash paths, bare drives, extensionless paths,
	//    and non-.ts/.d.ts extensions cleanly without panicking in HIR, LSP, or --serve.
	t.Run("virtual_path_unc_drive_extension_and_allowlist", func(t *testing.T) {
		badInputPaths := []string{
			"//server/share/a.ts",
			`\\server\share\a.ts`,
			"///a.ts",
			"//a.ts",
			"C:",
			"c:",
			"C:a.ts",
			"a",
			"/src/a",
			"C:/a",
			"config.json",
			"view.tsx",
			"mod.mts",
			"mod.cts",
			"types.d.cts",
			"types.d.mts",
			"notes.txt",
		}
		for _, p := range badInputPaths {
			r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
				RootFile: p,
				Files:    []inputFile{{Path: p, Content: `export const x: i32 = 1;`}},
			})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-input") {
				t.Fatalf("HIR path %q: expected error with r01-d-input, got status=%s diags=%+v", p, r.Status, r.Diagnostics)
			}
			lr := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
				Action: "diagnostics",
				File:   p,
				Files:  map[string]string{p: `export const x: i32 = 1;`},
			})
			if lr.Status != "ok" || len(lr.Diagnostics) == 0 || lr.Diagnostics[0].Code != "r01-d-input" {
				t.Fatalf("LSP diagnostics path %q: expected r01-d-input, got %+v", p, lr)
			}
		}
		// JS files still report r01-forbid-js-file (not generic r01-d-input).
		for _, jp := range []string{"a.js", "a.mjs", "a.cjs", "a.jsx"} {
			r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
				RootFile: jp,
				Files:    []inputFile{{Path: jp, Content: `export const x = 1;`}},
			})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-forbid-js-file") {
				t.Fatalf("JS path %q: expected r01-forbid-js-file, got %+v", jp, r.Diagnostics)
			}
		}
		// Verify --serve stays alive across UNC/drive/extensionless/non-.ts requests and serves subsequent valid request.
		var inBuf bytes.Buffer
		inBuf.WriteString(`{"action":"diagnostics","file":"//server/share/a.ts","files":{"//server/share/a.ts":"export const x: i32 = 1;"}}` + "\n")
		inBuf.WriteString(`{"action":"diagnostics","file":"C:","files":{"C:":"export const x: i32 = 1;"}}` + "\n")
		inBuf.WriteString(`{"action":"diagnostics","file":"a","files":{"a":"export const x: i32 = 1;"}}` + "\n")
		inBuf.WriteString(`{"action":"diagnostics","file":"view.tsx","files":{"view.tsx":"export const x: i32 = 1;"}}` + "\n")
		inBuf.WriteString(`{"action":"diagnostics","file":"ok.ts","files":{"ok.ts":"export function ok(): i32 { return 7; }"}}` + "\n")
		var outBuf bytes.Buffer
		if err := runTsfgLspV1(context.Background(), &inBuf, &outBuf, true); err != nil {
			t.Fatalf("--serve failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
		if len(lines) != 5 {
			t.Fatalf("expected 5 serve responses, got %d: %s", len(lines), outBuf.String())
		}
		var last tsfgLspResponse
		if err := json.Unmarshal([]byte(lines[4]), &last); err != nil || last.Status != "ok" || len(last.Diagnostics) != 0 {
			t.Fatalf("expected final ok.ts serve response clean ok, got %+v (err=%v)", last, err)
		}
		// Positive control: Windows .ts + .d.ts still compile cleanly.
		okWin := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "C:/proj/main.ts",
			Files: []inputFile{
				{Path: "C:/proj/types.d.ts", Content: `export declare function extVal(): i32;`},
				{Path: "C:/proj/main.ts", Content: `import { extVal } from "./types"; export function f(): i32 { return extVal(); }`},
			},
		})
		if okWin.Status != "ok" {
			t.Fatalf("expected Windows .ts + .d.ts ok, got %+v", okWin.Diagnostics)
		}
	})

	// 2. HIGH-3: Throwing helper calls inside `try` must preserve `catch` and `finally` span liveness.
	t.Run("try_throwing_call_preserves_catch_and_finally_liveness", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "expr_call_then_return_used_in_catch",
				src: `function pushAndThrow(a: i32[]): void { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    pushAndThrow(a);
    return 0;
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "return_throwing_call_used_in_catch",
				src: `function pushAndThrow(a: i32[]): i32 { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    return pushAndThrow(a);
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "var_init_throwing_call_used_in_catch",
				src: `function pushAndThrow(a: i32[]): i32 { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    const x = pushAndThrow(a);
    return x;
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "mutate_then_throwing_call_then_return_used_in_catch",
				src: `function maybeThrow(flag: bool): void { if (flag) { throw "boom"; } }
export function bad(flag: bool): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    a.push(99);
    maybeThrow(flag);
    return 0;
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "if_cond_throwing_call_used_in_catch",
				src: `function pushAndThrow(a: i32[]): i32 { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    if (pushAndThrow(a) > 0) { return 1; }
    return 0;
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "reassign_span_with_throwing_mutating_rhs_used_in_catch",
				src: `function pushAndThrowArr(a: i32[]): i32[] { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  let s = readSpan(a, 0 as u32, 3 as u32);
  try {
    s = readSpan(pushAndThrowArr(a), 0 as u32, 3 as u32);
    return 0;
  } catch (e) {
    return s[0];
  }
}`,
			},
			{
				name: "expr_call_then_return_used_in_finally",
				src: `function pushAndThrow(a: i32[]): void { a.push(99); throw "boom"; }
export function bad(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  let out: i32 = 0;
  try {
    pushAndThrow(a);
    return 0;
  } finally {
    out = s[0];
  }
  return out;
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r101_try_" + tc.name + ".ts", Content: tc.src})
				if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("%s: expected r01-span-borrow-conflict, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
				}
			})
		}

		// Positive controls: span dead in catch/finally & direct non-throwing rebind inside try.
		okSrc := `export function okDeadInCatch(): i32 {
  const a: i32[] = [1, 2, 3];
  const s = readSpan(a, 0 as u32, 3 as u32);
  try {
    const x = s[0];
    a.push(4);
    return x;
  } catch (e) {
    return 0;
  }
}
export function okDirectRebindInTry(): i32 {
  const a: i32[] = [1, 2, 3];
  let s = mutSpan(a, 0 as u32, 3 as u32);
  try {
    s = mutSpan(a, 0 as u32, 3 as u32);
    s[0] = 7;
    return s[0];
  } catch (e) {
    return s[0];
  }
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r101_try_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected valid try span cases ok, got %+v", rOk.Diagnostics)
		}
	})

	// 3. HIGH-4: TypeScript `this: T` compile-time parameter annotations omitted from runtime ABI params,
	//    function signatures, method slots, closures, generic instantiations, and LSP metadata.
	t.Run("typescript_this_param_annotations_omitted_from_runtime_abi", func(t *testing.T) {
		src := strings.Join([]string{
			`export type UnaryVoid = (this: void, x: i32) => i32;`,
			`export interface IBox {`,
			`  getV(this: IBox, x: i32): i32;`,
			`}`,
			`export interface ICallable {`,
			`  (this: void, x: i32): i32;`,
			`}`,
			`export class Box implements IBox {`,
			`  v: i32 = 10;`,
			`  getV(this: Box, x: i32): i32 { return this.v + x; }`,
			`  id<T>(this: Box, x: T): T { return x; }`,
			`}`,
			`export function fVoid(this: void, x: i32): i32 { return x + 1; }`,
			`export function fVoidGen<T>(this: void, x: T): T { return x; }`,
			`export function testCalls(b: Box, c: ICallable): i32 {`,
			`  const fnRef: UnaryVoid = fVoid;`,
			`  const fnExpr = function(this: void, k: i32): i32 { return k + 2; };`,
			`  const ib: IBox = b;`,
			`  return fnRef(1) + fnExpr(2) + fVoidGen<i32>(3) + b.getV(4) + ib.getV(5) + b.id<i32>(6) + c(7);`,
			`}`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r101_this.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected valid this: T annotations to compile cleanly, got %+v", r.Diagnostics)
		}
		fnByName := map[string]*tsfgHirFunction{}
		for i := range r.Program.Functions {
			fn := &r.Program.Functions[i]
			fnByName[fn.Name] = fn
		}
		if f := fnByName["fVoid"]; f == nil || len(f.Params) != 1 || f.Params[0].Name != "x" || f.Params[0].Type != "i32" {
			t.Fatalf("expected fVoid to have 1 runtime param [x:i32], got %+v", f)
		}
		if m := fnByName["Box#getV"]; m == nil || len(m.Params) != 2 || m.Params[0].Name != "this" || m.Params[1].Name != "x" || m.Params[1].Type != "i32" {
			t.Fatalf("expected Box#getV to have 2 params [this:Box, x:i32] without duplicate this, got %+v", m)
		}
		// Check fnExpr closure has 1 param [k:i32] and UnaryVoid local has type fn(i32)->i32.
		foundFnExpr := false
		for i := range r.Program.Functions {
			fn := &r.Program.Functions[i]
			if fn.Kind == "closure" && strings.Contains(fn.ParentFnID, "testCalls") {
				foundFnExpr = true
				if len(fn.Params) != 1 || fn.Params[0].Name != "k" || fn.Params[0].Type != "i32" {
					t.Fatalf("expected fnExpr closure to have 1 param [k:i32], got %+v", fn.Params)
				}
			}
		}
		if !foundFnExpr {
			t.Fatalf("expected fnExpr closure in HIR program")
		}
		if tcFn := fnByName["testCalls"]; tcFn != nil {
			foundFnRef := false
			for _, st := range tcFn.Body {
				if st.Kind == "var" && st.Name == "fnRef" {
					foundFnRef = true
					if st.Type != "fn(i32)->i32" {
						t.Fatalf("expected fnRef type fn(i32)->i32, got %q", st.Type)
					}
				}
			}
			if !foundFnRef {
				t.Fatalf("expected fnRef var in testCalls")
			}
		}
		// LSP hot-reload signatures and hover must also omit `this: T`.
		lspDiag := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "/src/r101_this.ts",
			Files:  map[string]string{"/src/r101_this.ts": src},
		})
		if lspDiag.Status != "ok" || len(lspDiag.Diagnostics) != 0 {
			t.Fatalf("expected clean LSP diagnostics on r101_this.ts, got %+v", lspDiag)
		}
		wantSigs := map[string]string{
			"fVoid":    "(i32)=>i32",
			"fVoidGen": "<T>(T)=>T",
			"Box#getV": "(i32)=>i32",
			"Box#id":   "<T>(T)=>T",
		}
		for k, w := range wantSigs {
			if got := lspDiag.Signatures[k]; got != w {
				t.Fatalf("LSP signature %q: expected %q, got %q", k, w, got)
			}
		}
		hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/r101_this.ts", Line: 12, Character: 17,
			Files: map[string]string{"/src/r101_this.ts": src},
		})
		if hov.Hover == nil || strings.Contains(hov.Hover.Contents, "this:") || !strings.Contains(hov.Hover.Contents, "(x: i32) => i32") {
			t.Fatalf("expected hover on fVoid to omit this: void, got %+v", hov.Hover)
		}
		// Standalone function with dynamic `this` usage must be cleanly rejected (never emit empty-type this).
		badDynThis := compileHirTest(t, inputFile{Path: "/src/r101_bad_this.ts", Content: `
class Box { v: i32 = 1; }
export function bad(this: Box, x: i32): i32 { return this.v + x; }`})
		if badDynThis.Status != "error" || !hasDiagCode(badDynThis.Diagnostics, "r01-unsupported-this") {
			t.Fatalf("expected r01-unsupported-this for standalone dynamic this, got status=%s diags=%+v", badDynThis.Status, badDynThis.Diagnostics)
		}
	})

	// 4. LOW-6: Sibling file preDiags (e.g. b.js or c.tsx) must NOT leak onto diagnostics for a valid requested file a.ts.
	t.Run("lsp_sibling_prediags_not_leaked_onto_valid_file", func(t *testing.T) {
		files := map[string]string{
			"a.ts":  `export function ok(): i32 { return 1; }`,
			"b.js":  `export const x = 1;`,
			"c.tsx": `export const y: i32 = 2;`,
		}
		ra := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "a.ts", Files: files,
		})
		if ra.Status != "ok" || len(ra.Diagnostics) != 0 {
			t.Fatalf("expected zero diagnostics for valid a.ts despite invalid siblings, got %+v", ra)
		}
		rb := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "b.js", Files: files,
		})
		if rb.Status != "ok" || len(rb.Diagnostics) != 1 || rb.Diagnostics[0].Code != "r01-forbid-js-file" {
			t.Fatalf("expected only r01-forbid-js-file for b.js, got %+v", rb)
		}
		rc := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "c.tsx", Files: files,
		})
		if rc.Status != "ok" || len(rc.Diagnostics) != 1 || rc.Diagnostics[0].Code != "r01-d-input" {
			t.Fatalf("expected only r01-d-input for c.tsx, got %+v", rc)
		}
	})
}

func TestTsfgReview102AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: do_while fixed-point must compare set equality (not map length) and refresh liveAfterCond.
	t.Run("do_while_liveness_set_equality_and_cond_backedge", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "body_mutation_across_do_while_backedge",
				src: `export function badDoWhile(cond: bool): i32 {
  const a: i32[] = [1, 2, 3];
  const b: i32[] = [4, 5, 6];
  let s1 = readSpan(a, 0 as u32, 3 as u32);
  const s2 = readSpan(b, 0 as u32, 3 as u32);
  do {
    const x = s2[0];
    s1 = readSpan(a, 0 as u32, 2 as u32);
    if (cond) { b.push(99); }
  } while (cond);
  return s1[0];
}`,
			},
			{
				name: "cond_mutation_across_do_while_backedge",
				src: `export function badDoWhileCond(cond: bool): i32 {
  const a: i32[] = [1, 2, 3];
  const b: i32[] = [4, 5, 6];
  let s1 = readSpan(a, 0 as u32, 3 as u32);
  const s2 = readSpan(b, 0 as u32, 3 as u32);
  do {
    const x = s2[0];
    s1 = readSpan(a, 0 as u32, 2 as u32);
  } while (b.push(99) > (0 as u32));
  return s1[0];
}`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r102_" + tc.name + ".ts", Content: tc.src})
				if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("%s: expected r01-span-borrow-conflict, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
				}
			})
		}
		// Positive control: s2 is NOT used in loop body, only before loop; mutating b inside do_while is valid.
		okSrc := `export function okDoWhile(cond: bool): i32 {
  const a: i32[] = [1, 2, 3];
  const b: i32[] = [4, 5, 6];
  let s1 = readSpan(a, 0 as u32, 3 as u32);
  const s2 = readSpan(b, 0 as u32, 3 as u32);
  let sum = s2[0];
  do {
    s1 = readSpan(a, 0 as u32, 2 as u32);
    if (cond) { b.push(99); }
  } while (false);
  return sum + s1[0];
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r102_dw_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected valid do_while span case ok, got %+v", rOk.Diagnostics)
		}
	})

	// 2. HIGH-2 & LOW-4: Dynamic `this` in static methods, arrows inside static methods, static fields,
	//    and uninstantiated generic functions must be cleanly rejected with r01-unsupported-this.
	t.Run("static_member_and_uninstantiated_generic_this_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "static_method_this",
				src: `export class Foo {
  v: i32 = 1;
  static f(): i32 { const x = this; return x ? 1 : 0; }
}`,
			},
			{
				name: "arrow_inside_static_method_this",
				src: `export class Foo {
  v: i32 = 1;
  static g(): i32 { const a = (): unknown => this; return a() ? 1 : 0; }
}`,
			},
			{
				name: "static_getter_this",
				src: `export class Foo {
  static get h(): unknown { return this; }
}`,
			},
			{
				name: "uninstantiated_generic_fn_this",
				src: `export class Box<T> { v: T; constructor(v: T) { this.v = v; } }
export function bad<T>(this: Box<T>): T { return this.v; }`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r102_" + tc.name + ".ts", Content: tc.src})
				if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-unsupported-this") {
					t.Fatalf("%s: expected r01-unsupported-this, got status=%s diags=%+v", tc.name, r.Status, r.Diagnostics)
				}
			})
		}
		// Positive control: instance method, arrow inside instance method, instance field initializer, and `this` return type all work cleanly.
		okSrc := `export class Good {
  v: i32 = 5;
  w: i32 = this.v + 1;
  inc(this: Good, d: i32): i32 {
    const f = (): i32 => this.v + this.w + d;
    return f();
  }
  self(): this { return this; }
}`
		if rOk := compileHirTest(t, inputFile{Path: "/src/r102_this_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected valid instance this cases ok, got %+v", rOk.Diagnostics)
		}
	})

	// 3. MEDIUM-1 & LOW-1: Empty-key sibling `""` must not leak onto valid `a.ts`; stemless `.ts`/`.d.ts` and whitespace paths rejected.
	t.Run("lsp_empty_key_isolation_and_strict_filename_validation", func(t *testing.T) {
		ra := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics",
			File:   "a.ts",
			Files: map[string]string{
				"":      "junk",
				" a.ts": "export const w: i32 = 1;",
				"a.ts":  "export function ok(): i32 { return 1; }",
			},
		})
		if ra.Status != "ok" || len(ra.Diagnostics) != 0 {
			t.Fatalf("expected zero diagnostics for valid a.ts despite empty/whitespace siblings, got %+v", ra)
		}
		for _, badPath := range []string{".ts", ".d.ts", "/src/.ts", "/src/.d.ts", " a.ts", "a.ts "} {
			r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
				RootFile: badPath,
				Files:    []inputFile{{Path: badPath, Content: `export const x: i32 = 1;`}},
			})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-input") {
				t.Fatalf("badPath %q: expected r01-d-input, got status=%s diags=%+v", badPath, r.Status, r.Diagnostics)
			}
		}
	})

	// 4. MEDIUM-2: LSP signatureHelp on FunctionTypeNode callbacks must display the return type (not the full signature).
	t.Run("lsp_signature_help_function_type_node_return_type", func(t *testing.T) {
		src := "export function callCb(cb: (this: void, x: i32) => i32): i32 {\n  return cb(1);\n}"
		sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "a.ts", Line: 1, Character: 12,
			Files: map[string]string{"a.ts": src},
		})
		if sh.Status != "ok" || sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 {
			t.Fatalf("expected signatureHelp for cb(1), got %+v", sh)
		}
		got := sh.SignatureHelp.Signatures[0].Label
		if got != "cb(x: i32): i32" {
			t.Fatalf("expected signatureHelp label %q, got %q", "cb(x: i32): i32", got)
		}
	})
}

func TestTsfgReview103AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. C1: Fixed-point borrow/escape analyses must converge past legacy 12/16/24/32 pass caps.
	t.Run("borrow_fixed_point_converges_past_legacy_caps", func(t *testing.T) {
		t.Run("points_to_chain_20", func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("export function exploit(b: bool): i32 {\n")
			sb.WriteString("  const a0: i32[] = [1];\n  const a1: i32[] = [2];\n")
			sb.WriteString("  let s0 = readSpan(a0, 0 as u32, 1 as u32);\n")
			for i := 1; i <= 19; i++ {
				fmt.Fprintf(&sb, "  let s%d = readSpan(a1, 0 as u32, 1 as u32);\n", i)
			}
			sb.WriteString("  if (b) {\n")
			for i := 19; i >= 1; i-- {
				fmt.Fprintf(&sb, "    s%d = s%d;\n", i, i-1)
			}
			sb.WriteString("  }\n  a0.push(9);\n  return s19[0];\n}\n")
			r := compileHirTest(t, inputFile{Path: "/src/r103_pt20.ts", Content: sb.String()})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
				t.Fatalf("expected r01-span-borrow-conflict on 20-step points-to chain, got status=%s diags=%+v", r.Status, r.Diagnostics)
			}
		})

		t.Run("fnvar_chain_16", func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("export function exploit(b: bool): i32 {\n")
			sb.WriteString("  const a: i32[] = [1];\n")
			sb.WriteString("  let f0: () => void = () => { a.push(9); };\n")
			for i := 1; i <= 15; i++ {
				fmt.Fprintf(&sb, "  let f%d: () => void = () => {};\n", i)
			}
			sb.WriteString("  if (b) {\n")
			for i := 15; i >= 1; i-- {
				fmt.Fprintf(&sb, "    f%d = f%d;\n", i, i-1)
			}
			sb.WriteString("  }\n  const s = readSpan(a, 0 as u32, 1 as u32);\n  f15();\n  return s[0];\n}\n")
			r := compileHirTest(t, inputFile{Path: "/src/r103_fn16.ts", Content: sb.String()})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
				t.Fatalf("expected r01-span-borrow-conflict on 16-step fnVar chain, got status=%s diags=%+v", r.Status, r.Diagnostics)
			}
		})

		t.Run("param_alias_chain_16", func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("function mutHelper(p0: i32[], b: bool): void {\n  const safe: i32[] = [0];\n")
			for i := 1; i <= 15; i++ {
				fmt.Fprintf(&sb, "  let p%d: i32[] = safe;\n", i)
			}
			sb.WriteString("  if (b) {\n")
			for i := 15; i >= 1; i-- {
				fmt.Fprintf(&sb, "    p%d = p%d;\n", i, i-1)
			}
			sb.WriteString("  }\n  p15.push(9);\n}\n")
			sb.WriteString("export function exploit(b: bool): i32 {\n  const a: i32[] = [1];\n  const s = readSpan(a, 0 as u32, 1 as u32);\n  mutHelper(a, b);\n  return s[0];\n}\n")
			r := compileHirTest(t, inputFile{Path: "/src/r103_pa16.ts", Content: sb.String()})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
				t.Fatalf("expected r01-span-borrow-conflict on 16-step param alias chain, got status=%s diags=%+v", r.Status, r.Diagnostics)
			}
		})

		t.Run("interproc_reverse_chain_28", func(t *testing.T) {
			var sb strings.Builder
			for i := 27; i >= 1; i-- {
				fmt.Fprintf(&sb, "function g%d(xs: i32[]): void { g%d(xs); }\n", i, i-1)
			}
			sb.WriteString("function g0(xs: i32[]): void { xs.push(9); }\n")
			sb.WriteString("export function exploit(): i32 {\n  const a: i32[] = [1];\n  const s = readSpan(a, 0 as u32, 1 as u32);\n  g27(a);\n  return s[0];\n}\n")
			r := compileHirTest(t, inputFile{Path: "/src/r103_inter28.ts", Content: sb.String()})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
				t.Fatalf("expected r01-span-borrow-conflict on 28-deep reverse interproc chain, got status=%s diags=%+v", r.Status, r.Diagnostics)
			}
		})

		t.Run("while_liveness_chain_36", func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("export function exploit(b: bool): i32 {\n")
			sb.WriteString("  const a0: i32[] = [1];\n  const a1: i32[] = [2];\n")
			sb.WriteString("  let s0 = readSpan(a0, 0 as u32, 1 as u32);\n")
			for i := 1; i <= 35; i++ {
				fmt.Fprintf(&sb, "  let s%d = readSpan(a1, 0 as u32, 1 as u32);\n", i)
			}
			sb.WriteString("  while (b) {\n")
			for i := 35; i >= 1; i-- {
				fmt.Fprintf(&sb, "    s%d = s%d;\n", i, i-1)
			}
			sb.WriteString("    a0.push(9);\n  }\n  return s35[0];\n}\n")
			r := compileHirTest(t, inputFile{Path: "/src/r103_wl36.ts", Content: sb.String()})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-span-borrow-conflict") {
				t.Fatalf("expected r01-span-borrow-conflict on 36-var while loop chain, got status=%s diags=%+v", r.Status, r.Diagnostics)
			}
		})
	})

	// 2. H1: Uninstantiated generics must reject object-literal methods/accessors, ClassExpression, RegExp, and BigInt.
	t.Run("uninstantiated_generic_prohibited_ast_constructs", func(t *testing.T) {
		badCases := []struct {
			name string
			code string
			src  string
		}{
			{"generic_fn_obj_method_this", "r01-unsupported-obj-method", `export function g<T>(): i32 { const o = { m() { return this; } }; return 1; }`},
			{"generic_cls_obj_method_this", "r01-unsupported-obj-method", `export class G<T> { run(): i32 { const o = { m() { return this; } }; return 1; } }`},
			{"generic_fn_obj_getter", "r01-unsupported-obj-method", `export function g<T>(): i32 { const o = { get x(): i32 { return 1; } }; return o.x; }`},
			{"generic_fn_class_expr", "r01-unsupported-expr", `export function g<T>(): i32 { const C = class { m() { return this; } }; return 1; }`},
			{"generic_fn_regexp", "r01-unsupported-expr", `export function g<T>(): void { const r = /abc/; if (r !== undefined) {} }`},
			{"generic_cls_regexp_field", "r01-unsupported-expr", `export class G<T> { r = /abc/; }`},
			{"generic_fn_bigint", "r01-unsupported-expr", `export function g<T>(): void { const b = 10n; if (b !== undefined) {} }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r103_h1_" + tc.name + ".ts", Content: tc.src})
				if r.Status != "error" || !hasDiagCode(r.Diagnostics, tc.code) {
					t.Fatalf("%s: expected %s, got status=%s diags=%+v", tc.name, tc.code, r.Status, r.Diagnostics)
				}
			})
		}
	})

	// 3. M1: lspBuildLexicalScope must not leak instance `"this"` into static members or nested functions.
	t.Run("lsp_hover_no_this_leak_in_static_and_nested_fn", func(t *testing.T) {
		src := strings.Join([]string{
			`export class Foo {`,
			`  x: i32 = 1;`,
			`  static s(): i32 { const y = this; return 1; }`,
			`  static m(): () => unknown { const f = () => { const z = this; return z; }; return f; }`,
			`  inst(): i32 { function inner(): i32 { const w = this; return 1; } return inner(); }`,
			`}`,
		}, "\n")
		for _, tc := range []struct {
			name string
			line int
			col  int
		}{
			{"static_method_y", 2, 26},
			{"static_arrow_z", 3, 54},
			{"nested_fn_w", 4, 46},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "hover", File: "a.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"a.ts": src},
				})
				if hov.Hover != nil && strings.Contains(hov.Hover.Contents, ": Foo") {
					t.Fatalf("%s: leaked instance type Foo onto disallowed `this`, got %+v", tc.name, hov.Hover)
				}
			})
		}
	})

	// 4. M2 & L1: lspSignatureHelp resolves ConstructSignature & ConstructorType return types, and clamps rest params.
	t.Run("lsp_signature_help_construct_sig_ctor_type_and_rest_param", func(t *testing.T) {
		srcCtorSig := strings.Join([]string{
			`export class Foo { x: i32; constructor(x: i32) { this.x = x; } }`,
			`export interface Ctor { new (x: i32): Foo; }`,
			`export function make(C: Ctor): Foo { return new C(42); }`,
		}, "\n")
		sh1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "a.ts", Line: 2, Character: 51,
			Files: map[string]string{"a.ts": srcCtorSig},
		})
		if sh1.SignatureHelp == nil || len(sh1.SignatureHelp.Signatures) == 0 || sh1.SignatureHelp.Signatures[0].Label != "C(x: i32): Foo" {
			t.Fatalf("expected ConstructSignature label 'C(x: i32): Foo', got %+v", sh1.SignatureHelp)
		}

		srcCtorType := strings.Join([]string{
			`export class Foo { x: i32; constructor(x: i32) { this.x = x; } }`,
			`export type CtorT = new (x: i32) => Foo;`,
			`export function make(C: CtorT): Foo { return new C(42); }`,
		}, "\n")
		sh2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "a.ts", Line: 2, Character: 52,
			Files: map[string]string{"a.ts": srcCtorType},
		})
		if sh2.SignatureHelp == nil || len(sh2.SignatureHelp.Signatures) == 0 || sh2.SignatureHelp.Signatures[0].Label != "C(x: i32): Foo" {
			t.Fatalf("expected ConstructorType label 'C(x: i32): Foo', got %+v", sh2.SignatureHelp)
		}

		srcRest := "export function f(cb: (a: i32, ...rest: f32[]) => void): void {\n  cb(1, 2.0, 3.0);\n}"
		sh3 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "a.ts", Line: 1, Character: 14,
			Files: map[string]string{"a.ts": srcRest},
		})
		if sh3.SignatureHelp == nil || len(sh3.SignatureHelp.Signatures) == 0 ||
			sh3.SignatureHelp.Signatures[0].Label != "cb(a: i32, ...rest: f32[]): void" ||
			sh3.SignatureHelp.ActiveParameter != 1 {
			t.Fatalf("expected rest param label 'cb(a: i32, ...rest: f32[]): void' with ActiveParameter=1, got %+v", sh3.SignatureHelp)
		}
	})
}

func TestTsfgReview104AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: analyzeReadonlyMutations converges past old len(functions)*16+32 cap (120 aliases).
	t.Run("readonly_mutations_converges_past_120_aliases", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("class Box {\n  x: i32 = 0;\n  sneaky(): void {\n    let a0 = new Box();\n")
		for i := 1; i <= 118; i++ {
			fmt.Fprintf(&sb, "    let a%d = a0;\n", i)
		}
		sb.WriteString("    let a119: Box = this;\n    let k: i32 = 0;\n    while (k < 125) {\n      a0.x = 1;\n")
		for i := 0; i <= 118; i++ {
			fmt.Fprintf(&sb, "      a%d = a%d;\n", i, i+1)
		}
		sb.WriteString("      k = k + 1;\n    }\n  }\n}\n")
		sb.WriteString("export function test(b: Readonly<Box>): void { b.sneaky(); }\n")
		r := compileHirTest(t, inputFile{Path: "/src/r104_ro120.ts", Content: sb.String()})
		if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type on 120-alias Readonly<Box> mutation, got status=%s diags=%+v", r.Status, r.Diagnostics)
		}
	})

	// 2. HIGH-2: preInferAllReturnTypes converges past old 32-iteration cap (36-fn reverse chain).
	t.Run("pre_infer_return_types_converges_past_36_chain", func(t *testing.T) {
		var sb strings.Builder
		for i := 0; i < 35; i++ {
			fmt.Fprintf(&sb, "export function f%d() { return f%d(); }\n", i, i+1)
		}
		sb.WriteString("export function f35() { return 7 as i8; }\n")
		sb.WriteString("export function check(): i8 { const x: i8 = f0(); return x; }\n")
		sb.WriteString("export function caller() { return f0(); }\n")
		r := compileHirTest(t, inputFile{Path: "/src/r104_ret36.ts", Content: sb.String()})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected 36-fn return inference chain ok, got %+v", r.Diagnostics)
		}
		for _, fn := range r.Program.Functions {
			if (fn.Name == "f0" || fn.Name == "caller") && fn.ReturnType != "i8" {
				t.Fatalf("expected %s returnType 'i8', got %q", fn.Name, fn.ReturnType)
			}
		}
	})

	// 3. HIGH-3: Destructuring defaults trigger ONLY on undefined (never null), preserving `T | null`.
	t.Run("destructuring_defaults_trigger_only_on_undefined_not_null", func(t *testing.T) {
		src := strings.Join([]string{
			`export function destrArr(): i32 | null {`,
			`  const src: (i32 | null)[] = [null];`,
			`  const [a = 5 as i32] = src;`,
			`  return a;`,
			`}`,
			`export function destrObj(o: { v?: i32 | null }): i32 | null {`,
			`  const { v = 5 as i32 } = o;`,
			`  return v;`,
			`}`,
			`export function pDestr([a = 5 as i32]: [i32 | null]): i32 | null { return a; }`,
			`export function assignDestr(): i32 | null {`,
			`  let a: i32 | null = 0;`,
			`  [a = 5 as i32] = [null as (i32 | null)];`,
			`  return a;`,
			`}`,
		}, "\n")
		r := compileHirTest(t, inputFile{Path: "/src/r104_destr.ts", Content: src})
		if r.Status != "ok" || r.Program == nil {
			t.Fatalf("expected destructuring defaults with null union ok, got %+v", r.Diagnostics)
		}
		var hasNullishExpr func(e *tsfgHirExpr) bool
		hasNullishExpr = func(e *tsfgHirExpr) bool {
			if e == nil {
				return false
			}
			if e.Kind == "nullish" {
				return true
			}
			if hasNullishExpr(e.Receiver) || hasNullishExpr(e.Left) || hasNullishExpr(e.Right) ||
				hasNullishExpr(e.Cond) || hasNullishExpr(e.Then) || hasNullishExpr(e.Else) {
				return true
			}
			for _, a := range e.Args {
				if hasNullishExpr(a) {
					return true
				}
			}
			return false
		}
		for _, fn := range r.Program.Functions {
			for _, st := range fn.Body {
				if hasNullishExpr(st.Expr) {
					t.Fatalf("function %s emitted forbidden 'nullish' op for destructuring default: %+v", fn.Name, st)
				}
				if (fn.Name == "destrArr" && st.Kind == "var" && st.Name == "a") ||
					(fn.Name == "destrObj" && st.Kind == "var" && st.Name == "v") ||
					(fn.Name == "pDestr" && st.Kind == "var" && st.Name == "a") {
					if st.Type != "i32|null" {
						t.Fatalf("function %s var %s: expected type 'i32|null', got %q", fn.Name, st.Name, st.Type)
					}
				}
			}
		}
	})

	// 4. MEDIUM-4 & LOW-6: Generic ConstructSignature/ConstructorType/Factory<U> + deduplicated/destructured rest in signatureHelp.
	t.Run("lsp_signature_help_generic_ctor_and_dedup_rest", func(t *testing.T) {
		src := strings.Join([]string{
			`export class Box<T> { v: T; constructor(v: T) { this.v = v; } }`,
			`export class Pair<A, B> { a: A; b: B; constructor(a: A, b: B) { this.a = a; this.b = b; } }`,
			`export interface Ctor { new <T>(v: T): Box<T>; }`,
			`export type CtorFn = new <U>(v: U) => Box<U>;`,
			`export interface Factory<U> { new <T>(u: U, t: T): Pair<U, T>; }`,
			`declare const mk1: Ctor;`,
			`declare const mk2: CtorFn;`,
			`declare const fac: Factory<string>;`,
			`declare function ov(a: i32, ...rest: string[]): void;`,
			`declare function ov(a: i32, b: i32, c: i32, d: i32, e: i32): void;`,
			`declare function restDestr(...[a, b]: [i32, string]): void;`,
			`export function calls(): void {`,
			`  const b1 = new mk1<f32>(1.0 as f32);`,
			`  const b2 = new mk2<bool>(true);`,
			`  const p1 = new fac<i16>("hi", 2 as i16);`,
			`  ov(1, "a", "b", "c", "d");`,
			`  restDestr(1, "x");`,
			`}`,
		}, "\n")
		for _, tc := range []struct {
			name        string
			line        int
			col         int
			wantLabel   string
			wantActiveP int
		}{
			{"generic_construct_sig", 12, 26, "mk1(v: f32): Box<f32>", 0},
			{"generic_ctor_type", 13, 27, "mk2(v: bool): Box<bool>", 0},
			{"generic_factory_owner_and_ctor", 14, 32, "fac(u: string, t: i16): Pair<string, i16>", 1},
			{"dedup_rest_overload", 15, 22, "ov(a: i32, ...rest: string[]): void", 1},
			{"destructured_rest_label", 16, 12, "restDestr(...[a, b]: [i32, string]): void", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "signatureHelp", File: "a.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"a.ts": src},
				})
				if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 {
					t.Fatalf("%s: expected signatureHelp, got %+v", tc.name, sh)
				}
				got := sh.SignatureHelp.Signatures[0].Label
				if got != tc.wantLabel || sh.SignatureHelp.ActiveParameter != tc.wantActiveP {
					t.Fatalf("%s: expected label=%q activeParam=%d, got label=%q activeParam=%d (full=%+v)",
						tc.name, tc.wantLabel, tc.wantActiveP, got, sh.SignatureHelp.ActiveParameter, sh.SignatureHelp)
				}
			})
		}
	})

	// 5. MEDIUM-5: LSP hover/completion on disallowed `this` (static, static block, obj method) never leaks Box or `\ufffd`.
	t.Run("lsp_hover_and_completion_disallowed_this_isolation", func(t *testing.T) {
		src := strings.Join([]string{
			`export class Box {`,
			`  static stField: i32 = 1;`,
			`  static stMethod(): void {`,
			`    const a = this;`,
			`    this.`,
			`  }`,
			`  instMethod(): void {`,
			`    const obj = {`,
			`      m() { const localThis = this; return this; }`,
			`    };`,
			`  }`,
			`}`,
		}, "\n")
		hovStaticThis := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "a.ts", Line: 3, Character: 15,
			Files: map[string]string{"a.ts": src},
		})
		if hovStaticThis.Hover == nil || strings.Contains(hovStaticThis.Hover.Contents, "Box") {
			t.Fatalf("static `this` hover must not return Box, got %+v", hovStaticThis.Hover)
		}
		compStaticThis := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "a.ts", Line: 4, Character: 9,
			Files: map[string]string{"a.ts": src},
		})
		if len(compStaticThis.Completions) != 0 {
			t.Fatalf("static `this.` completion must be empty, got %+v", compStaticThis.Completions)
		}
		hovObjLocalThis := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "a.ts", Line: 8, Character: 20,
			Files: map[string]string{"a.ts": src},
		})
		if hovObjLocalThis.Hover != nil && (strings.Contains(hovObjLocalThis.Hover.Contents, "Box") || strings.Contains(hovObjLocalThis.Hover.Contents, "\ufffd")) {
			t.Fatalf("obj-method localThis must not leak Box or \\ufffd, got %+v", hovObjLocalThis.Hover)
		}
		hovObjThis := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "a.ts", Line: 8, Character: 44,
			Files: map[string]string{"a.ts": src},
		})
		if hovObjThis.Hover == nil || strings.Contains(hovObjThis.Hover.Contents, "\ufffd") || strings.Contains(hovObjThis.Hover.Contents, "Box") {
			t.Fatalf("obj-method `this` hover must not leak \\ufffd or Box, got %+v", hovObjThis.Hover)
		}
	})

	// 6. LOW-6: Unsupported 32-bit target rejected explicitly; uppercase `.D.TS` treated as ambient.
	t.Run("target_validation_and_case_insensitive_dts", func(t *testing.T) {
		r32 := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/a.ts",
			Target:   "wasm32-unknown-unknown",
			Files:    []inputFile{{Path: "/src/a.ts", Content: `export const x: isize = 2147483648;`}},
		})
		if r32.Status != "error" || !hasDiagCode(r32.Diagnostics, "r01-d-input") {
			t.Fatalf("expected r01-d-input for 32-bit target wasm32, got status=%s diags=%+v", r32.Status, r32.Diagnostics)
		}
		r64 := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/a.ts",
			Target:   "x86_64-unknown-linux-gnu",
			Files:    []inputFile{{Path: "/src/a.ts", Content: `export const x: isize = 2147483648;`}},
		})
		if r64.Status != "ok" {
			t.Fatalf("expected 64-bit target ok, got %+v", r64.Diagnostics)
		}
	})
}

func TestTsfgReview105AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Unbounded recursive type growth in preInferAllReturnTypes must widen and terminate promptly.
	t.Run("pre_infer_recursive_type_growth_terminates", func(t *testing.T) {
		selfRec := `export function boom(n: i32) { if (n <= 0) return [1 as i32]; return [boom(n - 1)]; }`
		r1 := compileHirTest(t, inputFile{Path: "/src/r105_boom.ts", Content: selfRec})
		if r1.Status == "ok" && r1.Program == nil {
			t.Fatalf("unexpected nil program")
		}
		mutRec := `export function a(n: i32) { if (n <= 0) return [1 as i32]; return [b(n - 1)]; }
export function b(n: i32) { return a(n); }`
		r2 := compileHirTest(t, inputFile{Path: "/src/r105_mutrec.ts", Content: mutRec})
		if r2.Status == "ok" && r2.Program == nil {
			t.Fatalf("unexpected nil program")
		}
		lsp1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r105_boom.ts",
			Files: map[string]string{"/src/r105_boom.ts": selfRec},
		})
		if lsp1.Status != "ok" {
			t.Fatalf("expected LSP diagnostics to terminate cleanly on self-recursive boom, got %+v", lsp1)
		}
	})

	// 2. High-1: Fresh numeric literal defaults combined with fixed-width scalars in destructuring/ternary.
	t.Run("fresh_literal_defaults_with_fixed_width_scalars", func(t *testing.T) {
		okSrc := strings.Join([]string{
			`export function f1(y: i8 | undefined): [i8] { const [b = 7] = [y]; return [b]; }`,
			`export function f2(y: i8 | undefined): [i8] { const b = y === undefined ? 7 : y; return [b]; }`,
			`export function f3(o: { a?: i8 | null }): [i8 | null] { const { a = 7 } = o; return [a]; }`,
			`export function f4(y: f32 | undefined): [f32] { const [b = 1.5] = [y]; return [b]; }`,
		}, "\n")
		if rOk := compileHirTest(t, inputFile{Path: "/src/r105_lit_ok.ts", Content: okSrc}); rOk.Status != "ok" {
			t.Fatalf("expected fresh literal defaults with fixed-width scalars ok, got %+v", rOk.Diagnostics)
		}
		badCases := []struct {
			name string
			src  string
		}{
			{"out_of_range_i8_destr", `export function bad(y: i8 | undefined): [i8] { const [b = 500] = [y]; return [b]; }`},
			{"float_for_i8_destr", `export function bad(y: i8 | undefined): [i8] { const [b = 1.5] = [y]; return [b]; }`},
			{"out_of_range_i8_ternary", `export function bad(y: i8 | undefined): [i8] { const b = y === undefined ? 500 : y; return [b]; }`},
		}
		for _, tc := range badCases {
			r := compileHirTest(t, inputFile{Path: "/src/r105_lit_" + tc.name + ".ts", Content: tc.src})
			if r.Status != "error" {
				t.Fatalf("%s: expected error, got ok", tc.name)
			}
		}
	})

	// 3. High-2: Uppercase .D.TS declarations indexed case-insensitively.
	t.Run("uppercase_dts_ambient_declarations_indexed", func(t *testing.T) {
		r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "C:/proj/main.ts",
			Files: []inputFile{
				{Path: "C:/proj/env.D.TS", Content: "declare function pkgAdd(a: i8, b: i8): i8;\ndeclare function pkgId<T>(x: T): T;"},
				{Path: "C:/proj/main.ts", Content: `export function test(): [i8, i16] { return [pkgAdd(1, 2), pkgId(3 as i16)]; }`},
			},
		})
		if r.Status != "ok" {
			t.Fatalf("expected uppercase C:/proj/env.D.TS declarations to compile cleanly, got %+v", r.Diagnostics)
		}
	})

	// 4. High-3: inferBodyReturnHirType / LSP hover preserves `| null` and strips `| undefined` on both array & object destructuring defaults.
	t.Run("infer_body_return_destructuring_defaults_null_vs_undefined", func(t *testing.T) {
		src := strings.Join([]string{
			`export function fArr(x: i32 | null | undefined) { const [a = 99 as i32] = [x]; return a; }`,
			`export function fObj(o: { a?: i32 | null }) { const { a = 99 as i32 } = o; return a; }`,
		}, "\n")
		hovArr := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "a.ts", Line: 0, Character: 17,
			Files: map[string]string{"a.ts": src},
		})
		if hovArr.Hover == nil || !strings.Contains(hovArr.Hover.Contents, "=> i32 | null") || strings.Contains(hovArr.Hover.Contents, "=> i32 | null | undefined") {
			t.Fatalf("expected fArr hover to return '=> i32 | null', got %+v", hovArr.Hover)
		}
		hovObj := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "a.ts", Line: 1, Character: 17,
			Files: map[string]string{"a.ts": src},
		})
		if hovObj.Hover == nil || !strings.Contains(hovObj.Hover.Contents, "=> i32 | null") || strings.Contains(hovObj.Hover.Contents, "=> i32 | null | undefined") {
			t.Fatalf("expected fObj hover to return '=> i32 | null', got %+v", hovObj.Hover)
		}
	})

	// 5. High-4 & Medium-1: Parameter default with explicit `| undefined` narrows cleanly; destructuring default on pure `undefined` compiles cleanly.
	t.Run("explicit_undefined_param_default_and_pure_undefined_destr_default", func(t *testing.T) {
		src := strings.Join([]string{
			`export function pDef(a: i32 | null | undefined = 99): i32 | null { return a; }`,
			`export function pDestrDef([a]: [i32 | null] | undefined = [null]): i32 | null { return a; }`,
			`export function uArr(): i32 { const [a = 99 as i32] = [undefined]; return a; }`,
			`export function uObj(): i32 { const { a = 99 as i32 } = { a: undefined }; return a; }`,
			`export function uAssign(): i32 { let a: i32 = 0; [a = 99 as i32] = [undefined]; return a; }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r105_undef_def.ts", Content: src}); r.Status != "ok" {
			t.Fatalf("expected explicit | undefined param default & pure undefined destructuring defaults ok, got %+v", r.Diagnostics)
		}
	})

	// 6. Medium-2: LSP signatureHelp substitutes owner type parameters on property-accessed callables/constructors & generic type aliases.
	t.Run("lsp_signature_help_prop_callable_ctor_and_generic_alias", func(t *testing.T) {
		src := strings.Join([]string{
			`export interface Factory<U> { new <T>(u: U, t: T): [U, T]; }`,
			`export interface Fn<U> { <T>(u: U, t: T): [U, T]; }`,
			`export interface Holder { ctor: Factory<i32>; fn: Fn<i32>; }`,
			`export type Maker<U> = new <T>(u: U, t: T) => [U, T];`,
			`declare const h: Holder;`,
			`declare const m: Maker<i32>;`,
			`export function calls(): void {`,
			`  const a = new h.ctor<f32>(1, 2.0 as f32);`,
			`  const b = h.fn<f32>(1, 2.0 as f32);`,
			`  const c = new m<f32>(1, 2.0 as f32);`,
			`}`,
		}, "\n")
		for _, tc := range []struct {
			name string
			line int
			col  int
			want string
		}{
			{"prop_ctor", 7, 30, "h.ctor(u: i32, t: f32): [i32, f32]"},
			{"prop_fn", 8, 24, "h.fn(u: i32, t: f32): [i32, f32]"},
			{"generic_alias_ctor", 9, 25, "m(u: i32, t: f32): [i32, f32]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sh := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
					Action: "signatureHelp", File: "a.ts", Line: tc.line, Character: tc.col,
					Files: map[string]string{"a.ts": src},
				})
				if sh.SignatureHelp == nil || len(sh.SignatureHelp.Signatures) == 0 || sh.SignatureHelp.Signatures[0].Label != tc.want {
					t.Fatalf("%s: expected %q, got %+v", tc.name, tc.want, sh.SignatureHelp)
				}
			})
		}
	})

	// 7. Medium-3 & Low-1: Reject ILP32/x32 32-bit pointer ABI triples; no duplicate r01-unsupported-this diag.
	t.Run("ilp32_x32_target_rejection_and_single_this_diag", func(t *testing.T) {
		for _, badTarget := range []string{"arm64_32-apple-watchos", "x86_64-linux-gnux32", "aarch64-linux-gnu_ilp32", "wasm32-unknown-unknown"} {
			r := compileTsfgHirV1(context.Background(), tsfgHirRequest{
				RootFile: "/src/a.ts",
				Target:   badTarget,
				Files:    []inputFile{{Path: "/src/a.ts", Content: `export const x: i32 = 1;`}},
			})
			if r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-input") {
				t.Fatalf("target %q: expected r01-d-input, got status=%s diags=%+v", badTarget, r.Status, r.Diagnostics)
			}
		}
		rThis := compileHirTest(t, inputFile{Path: "/src/r105_this_dup.ts", Content: `
class Box { v: i32 = 1; }
export function bad(this: Box): i32 { return this.v; }`})
		thisCount := 0
		for _, d := range rThis.Diagnostics {
			if d.Code == "r01-unsupported-this" {
				thisCount++
			}
		}
		if thisCount != 1 {
			t.Fatalf("expected exactly 1 r01-unsupported-this diagnostic (no duplicate), got %d: %+v", thisCount, rThis.Diagnostics)
		}
	})
}
