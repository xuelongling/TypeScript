// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 68-72).
package main

import (
	"context"
	"strings"
	"testing"
)

func TestTsfgReview68AdversarialRegressions(t *testing.T) {
	// 1. High-1: narrowUnionByEnclosingDiscriminant across braceless if, conditional expressions, expression arrows, try/catch, and non-discriminant switch fallthrough.
	t.Run("discriminant_narrowing_braceless_cond_arrow_try_switch", func(t *testing.T) {
		src := strings.Join([]string{
			`class A { kind: "a" = "a"; m(): i32 { return 1 as i32; } }`,
			`class B { kind: "b" = "b"; m(): i32 { return 2 as i32; } }`,
			`type AB = A | B;`,
			`function sink(_: i32, v: i32): i32 { return v; }`,
			`export function bracelessIf(p: AB, other: AB): i32 {`,
			`  if (p.kind === "a") return sink((p = other, 1 as i32), p.m());`,
			`  return 0 as i32;`,
			`}`,
			`export function bracelessCond(p: AB, other: AB): i32 {`,
			`  if (p.kind === "a") return (p = other, true) ? p.m() : (0 as i32);`,
			`  return 0 as i32;`,
			`}`,
			`export function exprArrow(p: AB, other: AB): i32 {`,
			`  const fn = (x: AB): i32 => x.kind === "a" ? sink((x = other, 1 as i32), x.m()) : (0 as i32);`,
			`  return fn(p);`,
			`}`,
			`export function tryCatchReassign(p: AB, other: AB): i32 {`,
			`  if (p.kind === "a") { try { p = other; throw 1 as i32; } catch (e) { return p.m(); } }`,
			`  return 0 as i32;`,
			`}`,
			`export function nonDiscSwitchFallthrough(p: AB, other: AB, n: i32): i32 {`,
			`  if (p.kind === "a") { switch (n) { case 1: p = other; case 2: return p.m(); } }`,
			`  return 0 as i32;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r68_h1.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected r68_h1.ts ok, got %+v", resp.Diagnostics)
		}
		mustKeepPolymorphic := map[string]bool{
			"bracelessIf":              false,
			"bracelessCond":            false,
			"tryCatchReassign":         false,
			"nonDiscSwitchFallthrough": false,
		}
		checkedClosure := false
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			hasA := false
			hasB := false
			for _, dc := range fn.DirectCalls {
				if strings.HasSuffix(dc, ":A#m") {
					hasA = true
				}
				if strings.HasSuffix(dc, ":B#m") {
					hasB = true
				}
			}
			if _, ok := mustKeepPolymorphic[fn.Name]; ok {
				if !hasA || !hasB {
					t.Fatalf("function %s unsoundly devirtualized p.m(): directCalls=%v", fn.Name, fn.DirectCalls)
				}
				mustKeepPolymorphic[fn.Name] = true
			}
			if fn.Kind == "closure" && strings.Contains(fn.ParentFnID, ":exprArrow") {
				if !hasA || !hasB {
					t.Fatalf("exprArrow closure unsoundly devirtualized x.m(): directCalls=%v", fn.DirectCalls)
				}
				checkedClosure = true
			}
		}
		for name, ok := range mustKeepPolymorphic {
			if !ok {
				t.Fatalf("missing function %s in HIR output", name)
			}
		}
		if !checkedClosure {
			t.Fatalf("missing exprArrow closure in HIR output")
		}
	})

	// 2. Medium-2: `p?.cb!()` on optional callable fields and getters guards receiver nullishness and traps via `non_null` when `cb` is missing.
	t.Run("optional_chain_non_null_callable_field_and_getter", func(t *testing.T) {
		src := strings.Join([]string{
			`class Box {`,
			`  cb?: () => i8;`,
			`  get gcb(): (() => i8) | undefined { return this.cb; }`,
			`}`,
			`export function callField(p: Box | undefined): i8 | undefined { return p?.cb!(); }`,
			`export function callGetter(p: Box | undefined): i8 | undefined { return p?.gcb!(); }`,
			`export function callNonNullRecv(b: Box): i8 { return b?.cb!(); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r68_m2.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected r68_m2.ts ok, got %+v", resp.Diagnostics)
		}
		checkedField := false
		checkedGetter := false
		checkedNonNull := false
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "callField" || fn.Name == "callGetter" {
				ex := fn.Body[len(fn.Body)-1].Expr
				if ex == nil || ex.Kind != "seq" || len(ex.Args) != 2 || ex.Args[1].Kind != "ternary" {
					t.Fatalf("%s expected seq(assign, ternary), got %+v", fn.Name, ex)
				}
				elseEx := ex.Args[1].Else
				if elseEx == nil || elseEx.Kind != "call_indirect" || elseEx.Receiver == nil || elseEx.Receiver.Kind != "non_null" {
					t.Fatalf("%s expected call_indirect(non_null(...)) in ternary else, got %+v", fn.Name, elseEx)
				}
				if fn.Name == "callField" {
					if elseEx.Receiver.Left == nil || elseEx.Receiver.Left.Kind != "prop_get" {
						t.Fatalf("callField expected non_null(prop_get), got %+v", elseEx.Receiver)
					}
					checkedField = true
				} else {
					if elseEx.Receiver.Left == nil || elseEx.Receiver.Left.Kind != "method_call" {
						t.Fatalf("callGetter expected non_null(method_call), got %+v", elseEx.Receiver)
					}
					checkedGetter = true
				}
			}
			if fn.Name == "callNonNullRecv" {
				ex := fn.Body[len(fn.Body)-1].Expr
				if ex == nil || ex.Kind != "call_indirect" || ex.Type != "i8" || ex.Receiver == nil || ex.Receiver.Kind != "non_null" {
					t.Fatalf("callNonNullRecv expected call_indirect(non_null(prop_get)): i8, got %+v", ex)
				}
				checkedNonNull = true
			}
		}
		if !checkedField || !checkedGetter || !checkedNonNull {
			t.Fatalf("missing checks field=%v getter=%v nonNull=%v", checkedField, checkedGetter, checkedNonNull)
		}
	})

	// 3. Medium-3: Abstract generic optional method calls populate parameter types on `prop_get` / `non_null` guard.
	t.Run("abstract_generic_optional_method_guard_sig", func(t *testing.T) {
		src := strings.Join([]string{
			`export abstract class AbsG {`,
			`  abstract om?<T>(x: T): T;`,
			`}`,
			`export function callAbs(a: AbsG): i32 {`,
			`  return a.om!<i32>(1 as i32);`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r68_m3.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected r68_m3.ts ok, got %+v", resp.Diagnostics)
		}
		checked := false
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if fn.Name == "callAbs" {
				ex := fn.Body[len(fn.Body)-1].Expr
				if ex == nil || ex.Kind != "seq" || len(ex.Args) != 3 || ex.Args[1].Kind != "non_null" {
					t.Fatalf("callAbs expected seq with non_null slot guard, got %+v", ex)
				}
				if ex.Args[1].Type != "fn(i32)->i32" {
					t.Fatalf("expected non_null guard type 'fn(i32)->i32', got %q", ex.Args[1].Type)
				}
				if ex.Args[1].Left == nil || ex.Args[1].Left.Type != "fn(i32)->i32|undefined" {
					t.Fatalf("expected prop_get guard type 'fn(i32)->i32|undefined', got %+v", ex.Args[1].Left)
				}
				checked = true
			}
		}
		if !checked {
			t.Fatalf("missing callAbs function in HIR output")
		}
	})

	// 4. Medium-4: `lspIsInternalHirTypeToken` does not misclassify TS params `ro:{...}` or `ro:[...]` in hot-reload signatures.
	t.Run("lsp_ro_param_name_no_false_hot_reload_warning", func(t *testing.T) {
		if lspIsInternalHirTypeToken("ro:{x:i32}", len("ro")) {
			t.Fatalf("expected ro:{x:i32} NOT misclassified as internal HIR token")
		}
		if lspIsInternalHirTypeToken("ro:[i32,i32]", len("ro")) {
			t.Fatalf("expected ro:[i32,i32] NOT misclassified as internal HIR token")
		}
		if !lspIsInternalHirTypeToken("ro:type:/src/a.ts:Foo", len("ro")) {
			t.Fatalf("expected ro:type:/src/a.ts:Foo recognized as internal HIR token")
		}
		if !lspIsInternalHirTypeToken("ro:struct_lit:6397cc2b09ce", len("ro")) {
			t.Fatalf("expected ro:struct_lit:6397cc2b09ce recognized as internal HIR token")
		}
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r68_m4.ts",
			Files: map[string]string{
				"/src/r68_m4.ts": strings.Join([]string{
					`export function takeObj(cb: (ro: { x: i32 }) => void): void { void cb; }`,
					`export function takeTup(cb: (ro: [i32, i32]) => void): void { void cb; }`,
					`export function takeNested(cb: (fn: (ro: { x: i32 }) => void) => void): void { void cb; }`,
				}, "\n"),
			},
			PrevSignatures: map[string]string{
				"takeObj":    "((ro:{x:i32})=>void)=>void",
				"takeTup":    "((ro:[i32,i32])=>void)=>void",
				"takeNested": "((fn:(ro:{x:i32})=>void)=>void)=>void",
			},
		})
		for _, d := range resp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected spurious hot-reload warning: %+v", d)
			}
		}
	})
}

func TestTsfgReview69AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. High-1: narrowUnionByEnclosingDiscriminant must NOT narrow captured locals or mutable module globals across calls/accessors.
	t.Run("discriminant_narrowing_invalidated_by_calls_on_captured_and_globals", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "captured_local_preceding_call",
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`export function test(init: P, other: P): i8 | f32 {`,
					`  let p: P = init;`,
					`  const clobber = (): void => { p = other; };`,
					`  if (p.kind !== "a") { return 0 as i8; }`,
					`  clobber();`,
					`  return p.m(1 as i8);`,
					`}`,
				}, "\n"),
			},
			{
				name: "captured_local_same_stmt_call",
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`export function testSameStmt(init: P, other: P): i8 | f32 {`,
					`  let p: P = init;`,
					`  const clobber = (): i32 => { p = other; return 1 as i32; };`,
					`  const sink = (_: i32, v: i8 | f32): i8 | f32 => v;`,
					`  if (p.kind !== "a") { return 0 as i8; }`,
					`  return sink(clobber(), p.m(1 as i8));`,
					`}`,
				}, "\n"),
			},
			{
				name: "mutable_global_call",
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`let gp: P = { kind: "a", m: (x: i8): i8 => x };`,
					`function clobber(other: P): void { gp = other; }`,
					`export function testGlobal(other: P): i8 | f32 {`,
					`  if (gp.kind !== "a") { return 0 as i8; }`,
					`  clobber(other);`,
					`  return gp.m(1 as i8);`,
					`}`,
				}, "\n"),
			},
			{
				name: "captured_local_getter_side_effect",
				src: strings.Join([]string{
					`interface A { kind: "a"; m(x: i8): i8; }`,
					`interface B { kind: "b"; m(x: f32): f32; }`,
					`type P = Pick<A | B, "kind" | "m">;`,
					`class Trigger { fn: () => void; constructor(fn: () => void) { this.fn = fn; } get fire(): i32 { this.fn(); return 1 as i32; } }`,
					`export function testGetter(init: P, other: P): i8 | f32 {`,
					`  let p: P = init;`,
					`  const tr = new Trigger((): void => { p = other; });`,
					`  if (p.kind !== "a") { return 0 as i8; }`,
					`  const _v = tr.fire;`,
					`  return p.m(1 as i8);`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r69_h1_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s (must not narrow across call/accessor), got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. High-2: Mid-chain `!` inside optional chains short-circuits on outer nullish receiver before any `non_null` trap.
	t.Run("optional_chain_mid_bang_short_circuits_before_non_null", func(t *testing.T) {
		src := strings.Join([]string{
			`class Base { om?<T>(x: T): T { return x; } }`,
			`class Sub extends Base { val: i8 = 5 as i8; }`,
			`class Wrap {`,
			`  sub?: Sub;`,
			`  reqCb: () => i8 = (): i8 => 1 as i8;`,
			`  get gsub(): Sub | undefined { return this.sub; }`,
			`  get gcbReq(): () => i8 { return this.reqCb; }`,
			`}`,
			`export function f2C_getterReq(p: Wrap | undefined): i8 | undefined { return p?.gcbReq!(); }`,
			`export function testMidBangProp(w: Wrap | undefined): i8 | undefined { return w?.sub!.val; }`,
			`export function testMidBangMethod(w: Wrap | undefined): i32 | undefined { return w?.sub!.om!<i32>(1 as i32); }`,
			`export function testMidBangGetter(w: Wrap | undefined): i32 | undefined { return w?.gsub!.om!<i32>(1 as i32); }`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r69_h2.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected r69_h2.ts ok, got %+v", resp.Diagnostics)
		}
		var containsOptNonNull func(e *tsfgHirExpr) bool
		containsOptNonNull = func(e *tsfgHirExpr) bool {
			if e == nil {
				return false
			}
			if e.Kind == "non_null" && e.Left != nil && (e.Left.Optional || e.Left.Kind == "opt_prop" || e.Left.Kind == "opt_call") {
				return true
			}
			if containsOptNonNull(e.Left) || containsOptNonNull(e.Right) || containsOptNonNull(e.Cond) ||
				containsOptNonNull(e.Then) || containsOptNonNull(e.Else) || containsOptNonNull(e.Receiver) {
				return true
			}
			for _, a := range e.Args {
				if containsOptNonNull(a) {
					return true
				}
			}
			return false
		}
		checked := map[string]bool{
			"f2C_getterReq":     false,
			"testMidBangProp":   false,
			"testMidBangMethod": false,
			"testMidBangGetter": false,
		}
		for i := range resp.Program.Functions {
			fn := &resp.Program.Functions[i]
			if _, ok := checked[fn.Name]; !ok {
				continue
			}
			ex := fn.Body[len(fn.Body)-1].Expr
			if ex == nil || ex.Kind != "seq" || len(ex.Args) != 2 || ex.Args[1].Kind != "ternary" {
				t.Fatalf("%s expected outer receiver short-circuit seq(assign, ternary), got %+v", fn.Name, ex)
			}
			if containsOptNonNull(ex) {
				t.Fatalf("%s emitted eager non_null over optional op: %+v", fn.Name, ex)
			}
			checked[fn.Name] = true
		}
		for name, ok := range checked {
			if !ok {
				t.Fatalf("missing function %s", name)
			}
		}
	})

	// 3. High-3: Borrow checker detects conflicts across labeled-block break fallthrough in switch and break/continue through try/finally.
	t.Run("borrow_checker_switch_labeled_break_and_try_finally_abrupt_exits", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "switch_labeled_break_fallthrough",
				src: strings.Join([]string{
					`function consume(s: ReadSpan<i32>): i32 { return s[0 as i32]; }`,
					`export function f(n: i32): i32 {`,
					`  const arr: Array<i32> = [1 as i32, 2 as i32];`,
					`  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, arr.length);`,
					`  switch (n) {`,
					`    case 0:`,
					`      lbl: { arr.push(3 as i32); break lbl; }`,
					`    case 1:`,
					`      return consume(s);`,
					`  }`,
					`  return 0 as i32;`,
					`}`,
				}, "\n"),
			},
			{
				name: "try_break_finally_mutate",
				src: strings.Join([]string{
					`function consume(s: ReadSpan<i32>): i32 { return s[0 as i32]; }`,
					`export function f(c: bool): i32 {`,
					`  const arr: Array<i32> = [1 as i32, 2 as i32];`,
					`  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, arr.length);`,
					`  for (let i: i32 = 0 as i32; i < (1 as i32); i++) {`,
					`    if (c) {`,
					`      try { break; } finally { arr.push(3 as i32); }`,
					`      return 0 as i32;`,
					`    }`,
					`  }`,
					`  return consume(s);`,
					`}`,
				}, "\n"),
			},
			{
				name: "try_continue_finally_mutate",
				src: strings.Join([]string{
					`function consume(s: ReadSpan<i32>): i32 { return s[0 as i32]; }`,
					`export function f(c: bool): i32 {`,
					`  const arr: Array<i32> = [1 as i32, 2 as i32];`,
					`  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, arr.length);`,
					`  let acc: i32 = 0 as i32;`,
					`  for (let i: i32 = 0 as i32; i < (2 as i32); i++) {`,
					`    if (c) {`,
					`      try { continue; } finally { arr.push(3 as i32); }`,
					`      return 0 as i32;`,
					`    }`,
					`    acc = acc + consume(s);`,
					`  }`,
					`  return acc;`,
					`}`,
				}, "\n"),
			},
			{
				name: "try_labeled_break_outer_finally_mutate",
				src: strings.Join([]string{
					`function consume(s: ReadSpan<i32>): i32 { return s[0 as i32]; }`,
					`export function f(c: bool): i32 {`,
					`  const arr: Array<i32> = [1 as i32, 2 as i32];`,
					`  const s: ReadSpan<i32> = readSpan(arr, 0 as u32, arr.length);`,
					`  outer: for (let i: i32 = 0 as i32; i < (1 as i32); i++) {`,
					`    for (let j: i32 = 0 as i32; j < (1 as i32); j++) {`,
					`      if (c) {`,
					`        try { break outer; } finally { arr.push(3 as i32); }`,
					`        return 0 as i32;`,
					`      }`,
					`    }`,
					`  }`,
					`  return consume(s);`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r69_h3_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. High-4: `Function | Callable` union `as` downcast is rejected across function types, call-sig literals, and call interfaces.
	t.Run("function_union_callable_as_downcast_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"fn_type", `export function f1(u: Function | (() => i32)): () => i32 { return u as (() => i32); }`},
			{"call_lit", `export function f2(u: Function | { (): i32 }): { (): i32 } { return u as { (): i32 }; }`},
			{"call_iface", `interface CallIface { (): i32; } export function f3(u: Function | CallIface): CallIface { return u as CallIface; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r69_h4_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 5. High-5: Managed reference locals, parameters, and helpers record `managed_ref` and are rejected in `@system` and `@gpu_kernel`.
	t.Run("managed_ref_locals_and_helpers_rejected_in_kernels", func(t *testing.T) {
		gpuSrc := strings.Join([]string{
			`class Foo { x: i32 = 1 as i32; }`,
			`function hc(c: Foo | undefined): bool { return c === undefined; }`,
			`function hs(s: string | undefined): i32 { return s !== undefined ? (1 as i32) : (0 as i32); }`,
			`@gpu_kernel export function k(buf: StorageBuffer<f32>): void {`,
			`  const f: (() => i32) | undefined = undefined;`,
			`  const x: Foo | undefined = undefined;`,
			`  if (f !== undefined || hc(x) || hs(undefined) > (0 as i32)) { buf[0 as u32] = 1.0 as f32; }`,
			`}`,
		}, "\n")
		gpuResp := compileHirTest(t, inputFile{Path: "/src/r69_h5_gpu.ts", Content: gpuSrc})
		if gpuResp.Status != "error" || !hasDiagCode(gpuResp.Diagnostics, "r11-gpu-illegal-effect") {
			t.Fatalf("expected r11-gpu-illegal-effect for managed_ref locals/helpers in @gpu_kernel, got status=%s diags=%+v", gpuResp.Status, gpuResp.Diagnostics)
		}

		sysSrc := strings.Join([]string{
			`function checkFn<T>(v: T | undefined): bool { return v !== undefined; }`,
			`@system export function sys(dt: f32): void {`,
			`  const a: Array<i32> | undefined = undefined;`,
			`  if (a !== undefined || checkFn<Function>(undefined)) { void dt; }`,
			`}`,
		}, "\n")
		sysResp := compileHirTest(t, inputFile{Path: "/src/r69_h5_sys.ts", Content: sysSrc})
		if sysResp.Status != "error" || !hasDiagCode(sysResp.Diagnostics, "r10-kernel-illegal-effect") {
			t.Fatalf("expected r10-kernel-illegal-effect for managed_ref locals/generic helpers in @system, got status=%s diags=%+v", sysResp.Status, sysResp.Diagnostics)
		}
	})

	// 6. Medium-6: `lspIsInternalHirTypeToken` validates exact `struct_lit:<12-hex>` / `sym:<path>:<name>` and `lspNormalizeHotReloadSig` strips top-level param names & `?`.
	t.Run("lsp_hot_reload_sig_param_names_hex_and_sym_safety", func(t *testing.T) {
		if lspIsInternalHirTypeToken("struct_lit:f32", len("struct_lit")) {
			t.Fatalf("expected struct_lit:f32 NOT misclassified as internal HIR token")
		}
		if lspIsInternalHirTypeToken("sym:Array<{a:i32}>", len("sym")) {
			t.Fatalf("expected sym:Array<{a:i32}> NOT misclassified as internal HIR token")
		}
		if !lspIsInternalHirTypeToken("sym:/src/a.ts:Box<i32>", len("sym")) {
			t.Fatalf("expected sym:/src/a.ts:Box<i32> recognized as internal HIR token")
		}
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r69_m6.ts",
			Files: map[string]string{
				"/src/r69_m6.ts": strings.Join([]string{
					`export function takeHexParam(cb: (struct_lit: f32) => void): void { void cb; }`,
					`export function takeSymParam(cb: (sym: Array<{ a: i32 }>) => void): void { void cb; }`,
					`export function takeSymReadonly(cb: (sym: Readonly<{ a: i32 }>) => void): void { void cb; }`,
					`export function takeCb(x: (x: i32) => f32): f32 { return x(1 as i32); }`,
					`export function takeOptParam(a?: i32, b?: string): i32 { void b; return a ?? (0 as i32); }`,
				}, "\n"),
			},
			PrevSignatures: map[string]string{
				"takeHexParam":    "((struct_lit:f32)=>void)=>void",
				"takeSymParam":    "((sym:Array<{a:i32}>)=>void)=>void",
				"takeSymReadonly": "((sym:Readonly<{a:i32}>)=>void)=>void",
				"takeCb":          "(x: (x: i32) => f32) => f32",
				"takeOptParam":    "(a?: i32, b?: string) => i32",
			},
		})
		for _, d := range resp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected spurious hot-reload warning: %+v", d)
			}
		}
	})
}

func TestTsfgReview70AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. H1: Symmetric callable-interface vs arrow as-downcasts & distinct fixed-width scalar ABI mismatches in callable unions.
	t.Run("callable_as_downcast_symmetry_and_scalar_abi_mismatches", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"void_fn_to_call_iface", `interface F32 { (): f32; } export function test(u: (() => void) | F32): F32 { return u as F32; }`},
			{"void_fn_arr_to_call_iface_arr", `interface FnF32 { (x: i32): f32; } export function test(u: (() => void)[] | FnF32[]): FnF32[] { return u as FnF32[]; }`},
			{"arrow_to_tagged_call_iface", `interface TaggedFn { (x: i32): i32; tag: string; } export function test(u: TaggedFn | ((x: i32) => i32)): TaggedFn { return u as TaggedFn; }`},
			{"fn_param_scalar_mismatch", `export function test(u: ((x: f32) => void) | ((x: i8) => void)): (x: i8) => void { return u as ((x: i8) => void); }`},
			{"fn_ret_scalar_mismatch", `export function test(u: (() => f32) | (() => i8)): () => i8 { return u as (() => i8); }`},
			{"call_iface_scalar_mismatch", `interface F32 { (): f32; } interface I8 { (): i8; } export function test(u: F32 | I8): I8 { return u as I8; }`},
			{"untagged_struct_cb_scalar_mismatch", `export function test(u: { cb: (x: f32) => void } | { cb: (x: i8) => void }): { cb: (x: i8) => void } { return u as { cb: (x: i8) => void }; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r70_h1_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
		// Tagged union with disjoint literal discriminant MUST still allow narrowing via `as`.
		taggedOk := `type T1 = { kind: "a"; cb: (x: f32) => void };
type T2 = { kind: "b"; cb: (x: i8) => void };
export function ok(u: T1 | T2): T1 { return u as T1; }`
		if resp := compileHirTest(t, inputFile{Path: "/src/r70_h1_tagged_ok.ts", Content: taggedOk}); resp.Status != "ok" {
			t.Fatalf("expected disjoint tagged union as-narrowing ok, got %+v", resp.Diagnostics)
		}
	})

	// 2. H2: narrowUnionByEnclosingDiscriminant never eliminates arms with optional discriminants on `!==`.
	t.Run("optional_discriminant_not_eliminated_on_negated_check", func(t *testing.T) {
		src := strings.Join([]string{
			`interface A { kind?: "a"; v: i32; }`,
			`interface B { kind: "b"; v: f32; }`,
			`type DistPick<T, K extends keyof T> = T extends unknown ? Pick<T, K> : never;`,
			`type U = DistPick<A | B, "kind" | "v">;`,
			`export function inFn(u: U): f32 {`,
			`  if (u.kind !== "a") {`,
			`    const fnX: f32 = u.v;`,
			`    return fnX;`,
			`  }`,
			`  return 0.0 as f32;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r70_h2.ts", Content: src})
		if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for optional discriminant arm, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})

	// 3. H3: Generic `typeof` CFA narrowing with typeSubst/checkerSubst + captured/global CFA invalidation across calls.
	t.Run("generic_typeof_cfa_and_captured_global_call_invalidation", func(t *testing.T) {
		genSrc := strings.Join([]string{
			`function addIfNum<T extends i32>(x: T | string): i32 {`,
			`  if (typeof x === "number") { const v: i32 = x; return v; }`,
			`  return 0 as i32;`,
			`}`,
			`export function main(): i32 { return addIfNum<i32>(42 as i32); }`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r70_h3_gen.ts", Content: genSrc}); r.Status != "ok" {
			t.Fatalf("expected generic typeof CFA ok, got %+v", r.Diagnostics)
		}

		// Safe call BEFORE guard must remain valid.
		safeBefore := strings.Join([]string{
			`interface A { kind: "a"; a: i32; }`,
			`interface B { kind: "b"; b: string; }`,
			`let g: A | B = { kind: "a", a: 10 as i32 };`,
			`function init(): void { g = { kind: "a", a: 20 as i32 }; }`,
			`export function ok(): i32 {`,
			`  init();`,
			`  if (g.kind === "a") { return g.a; }`,
			`  return 0 as i32;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r70_h3_safe.ts", Content: safeBefore}); r.Status != "ok" {
			t.Fatalf("expected safe call before guard ok, got %+v", r.Diagnostics)
		}

		// Captured local clobber after guard must be rejected!
		capBad := strings.Join([]string{
			`interface A { kind: "a"; a: i32; }`,
			`interface B { kind: "b"; b: string; }`,
			`export function bad(): i32 {`,
			`  let u: A | B = { kind: "a", a: 10 as i32 };`,
			`  const clobber = (): void => { u = { kind: "b", b: "bad" }; };`,
			`  if (u.kind === "a") { clobber(); return u.a; }`,
			`  return 0 as i32;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r70_h3_cap.ts", Content: capBad}); r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected captured local clobber rejected with r01-d-scalar-type, got status=%s diags=%+v", r.Status, r.Diagnostics)
		}

		// Cross-module global clobber after guard must be rejected!
		modSrc := strings.Join([]string{
			`export interface A { kind: "a"; a: i32; }`,
			`export interface B { kind: "b"; b: string; }`,
			`export let g: A | B = { kind: "a", a: 10 as i32 };`,
			`export function clobber(): void { g = { kind: "b", b: "bad" }; }`,
		}, "\n")
		mainSrc := strings.Join([]string{
			`import { g, clobber } from "./mod";`,
			`export function badGlobal(): i32 {`,
			`  if (g.kind === "a") { clobber(); return g.a; }`,
			`  return 0 as i32;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: mainSrc}, inputFile{Path: "/src/mod.ts", Content: modSrc}); r.Status != "error" || !hasDiagCode(r.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected cross-module global clobber rejected with r01-d-scalar-type, got status=%s diags=%+v", r.Status, r.Diagnostics)
		}
	})

	// 4. M1: LSP hot-reload detects signature changes when a union arm precedes `ro:[...]`.
	t.Run("lsp_hot_reload_union_preceding_ro_tuple_detected", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function f1(x: i32 | readonly [i32, string]): void { void x; }`,
			`export function f2(x: [i32, i32] | readonly [string, string]): void { void x; }`,
			`export function f3(x: Array<i32> | readonly [i32, string]): void { void x; }`,
		}, "\n")
		v2 := strings.Join([]string{
			`export function f1(x: bool | readonly [i32, string]): void { void x; }`,
			`export function f2(x: bool | readonly [string, string]): void { void x; }`,
			`export function f3(x: bool | readonly [i32, string]): void { void x; }`,
		}, "\n")
		r1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r70_m1.ts",
			Files: map[string]string{"/src/r70_m1.ts": v1},
		})
		r2 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r70_m1.ts",
			Files:          map[string]string{"/src/r70_m1.ts": v2},
			PrevSignatures: r1.Signatures,
		})
		warned := map[string]bool{}
		for _, d := range r2.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				for _, fn := range []string{"'f1'", "'f2'", "'f3'"} {
					if strings.Contains(d.Message, fn) {
						warned[fn] = true
					}
				}
			}
		}
		if !warned["'f1'"] || !warned["'f2'"] || !warned["'f3'"] {
			t.Fatalf("expected r09-hot-reload-signature-change for f1, f2, f3; got warned=%v diags=%+v", warned, r2.Diagnostics)
		}
	})

	// 5. M2: lowerOptionalChainWithNonNull preserves contextual expectedType & generic function-typed fields instantiate cleanly.
	t.Run("optional_chain_expected_type_and_generic_fn_field_instantiation", func(t *testing.T) {
		src := strings.Join([]string{
			`class Sub { arr: Array<i32> = [1 as i32, 2 as i32]; }`,
			`class Wrap {`,
			`  sub?: Sub;`,
			`  gcbReq?: <T>(x: T) => T;`,
			`  omMaybe?: <T>(x: T) => T;`,
			`}`,
			`export function mapOpt(w: Wrap | undefined): Array<f32> | undefined {`,
			`  const outArr: Array<f32> | undefined = w?.sub!.arr.map((x) => 1.5);`,
			`  return outArr;`,
			`}`,
			`export function callGenOpt(p: Wrap | undefined): i32 {`,
			`  const d = p?.gcbReq!<i32>(3 as i32);`,
			`  const dVal: i32 = d!;`,
			`  return dVal;`,
			`}`,
			`export function callGenDirect(p: Wrap): i32 {`,
			`  const d = p.gcbReq!<i32>(3 as i32);`,
			`  return d;`,
			`}`,
			`export function callGenOptCall(w: Wrap | undefined): i32 | undefined {`,
			`  const e = w?.omMaybe?.<i32>(4 as i32);`,
			`  return e;`,
			`}`,
		}, "\n")
		resp := compileHirTest(t, inputFile{Path: "/src/r70_m2.ts", Content: src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected r70_m2.ts ok, got %+v", resp.Diagnostics)
		}
		for _, fn := range resp.Program.Functions {
			if fn.Name == "callGenOpt" || fn.Name == "callGenDirect" || fn.Name == "callGenOptCall" {
				for _, st := range fn.Body {
					if st.Kind == "var" && (st.Name == "d" || st.Name == "e") && strings.Contains(st.Type, "unknown") {
						t.Fatalf("expected instantiated non-unknown type for %s.%s, got %q", fn.Name, st.Name, st.Type)
					}
				}
			}
		}
	})
}

func TestTsfgReview71AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. HIGH-1: Unsound `as` narrowing across untagged structural, callable, and container unions with incompatible fixed-width scalars.
	t.Run("untagged_union_as_downcast_scalar_abi_mismatches_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"cb_with_extra_field", `export function f(u: { cb: (x: f32) => void; extra: string } | { cb: (x: i8) => void }): (x: i8) => void { const r = u as { cb: (x: i8) => void }; return r.cb; }`},
			{"sub_call_iface_to_other", `interface BaseCall { (x: f32): void; } interface SubCall extends BaseCall { extra: string; } interface OtherCall { (x: i8): void; } export function f(u: SubCall | OtherCall): OtherCall { return u as OtherCall; }`},
			{"call_iface_with_tag_to_base", `interface F32 { (x: f32): void; } interface I8 { (x: i8): void; tag: string; } export function f(u: F32 | I8): F32 { return u as F32; }`},
			{"struct_scalar_mismatch", `export function f(u: { x: f32 } | { x: i8 }): { x: i8 } { return u as { x: i8 }; }`},
			{"array_scalar_mismatch", `export function f(u: f32[] | i8[]): i8[] { return u as i8[]; }`},
			{"tuple_scalar_mismatch", `export function f(u: [f32, string] | [i8, string]): [i8, string] { return u as [i8, string]; }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r71_h1_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 2. HIGH-2: Property-chain CFA invalidation across intervening calls & tautological guard (`u === u`) resistance.
	t.Run("cfa_property_chain_and_tautological_guard_invalidation", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{
				name: "cfa_non_id_union",
				src: strings.Join([]string{
					`interface A { kind: "a"; a: i32; }`,
					`interface B { kind: "b"; b: string; }`,
					`class Holder { u: A | B = { kind: "a", a: 1 as i32 }; }`,
					`function clobber(h: Holder): void { h.u = { kind: "b", b: "bad" }; }`,
					`export function f(h: Holder): i32 {`,
					`  if (h.u.kind === "a") { clobber(h); return h.u.a; }`,
					`  return 0 as i32;`,
					`}`,
				}, "\n"),
			},
			{
				name: "cfa_non_id_nullish",
				src: strings.Join([]string{
					`class Holder { x?: i32; }`,
					`function clear(h: Holder): void { h.x = undefined; }`,
					`export function f(h: Holder): i32 {`,
					`  if (h.x !== undefined) { clear(h); return h.x; }`,
					`  return 0 as i32;`,
					`}`,
				}, "\n"),
			},
			{
				name: "cfa_fresh_guard_bypass",
				src: strings.Join([]string{
					`interface A { kind: "a"; a: i32; }`,
					`interface B { kind: "b"; b: string; }`,
					`export function f(other: A | B): i32 {`,
					`  let u: A | B = { kind: "a", a: 10 as i32 };`,
					`  const clobber = (): void => { u = other; };`,
					`  clobber();`,
					`  if (u === u) { return u.a; }`,
					`  return 0 as i32;`,
					`}`,
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r71_h2_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
					t.Fatalf("expected r01-d-scalar-type for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
		// Safe property-chain guard with call BEFORE guard must still succeed.
		okSrc := strings.Join([]string{
			`class Holder { x?: i32; }`,
			`function init(h: Holder): void { h.x = 7 as i32; }`,
			`export function ok(h: Holder): i32 {`,
			`  init(h);`,
			`  if (h.x !== undefined) { return h.x; }`,
			`  return 0 as i32;`,
			`}`,
		}, "\n")
		if r := compileHirTest(t, inputFile{Path: "/src/r71_h2_ok.ts", Content: okSrc}); r.Status != "ok" {
			t.Fatalf("expected safe property-chain guard after init ok, got %+v", r.Diagnostics)
		}
	})

	// 3. HIGH-3: Generic arrow functions, function expressions, and nested generic functions are rejected explicitly.
	t.Run("generic_closures_and_nested_generic_fns_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"gen_nested_fn", `export function f(): i32 { function id<T>(x: T): T { return x; } return id<f32>(1.5 as f32); }`},
			{"gen_arrow_local", `export function f(): f32 { const id = <T>(x: T): T => x; return id<f32>(1.5); }`},
			{"gen_fn_expr", `export function f(): i32 { const id = function<T>(x: T): T { return x; }; return id<i32>(1 as i32); }`},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileHirTest(t, inputFile{Path: "/src/r71_h3_" + tc.name + ".ts", Content: tc.src})
				if resp.Status != "error" || !hasDiagCode(resp.Diagnostics, "r01-unsupported-generic-closure") {
					t.Fatalf("expected r01-unsupported-generic-closure for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 4. MEDIUM-1: Canonical `readonly [...]` tuple spelling eliminates `ro:` param collisions & strips named tuple labels.
	t.Run("lsp_hot_reload_ro_param_readonly_tuple_and_named_tuples", func(t *testing.T) {
		src := strings.Join([]string{
			`export function fRoParam(ro: [i32, string]): void { void ro; }`,
			`export function fRoCb(cb: (x: readonly [i32, string]) => void): void { void cb; }`,
			`export function fNamedTup(p: [a: i32, b: string]): void { void p; }`,
			`export function fNamedOptTup(p: [a: i32, b?: string]): void { void p; }`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/r71_m1.ts",
			Files: map[string]string{"/src/r71_m1.ts": src},
			PrevSignatures: map[string]string{
				"fRoParam":     "(ro:[i32,string])=>void",
				"fRoCb":        "(fn(ro:[i32,string])->void)=>void",
				"fNamedTup":    "([a:i32,b:string])=>void",
				"fNamedOptTup": "([a:i32,b?:string])=>void",
			},
		})
		for _, d := range resp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning: %+v", d)
			}
		}
		if got := resp.Signatures["fRoCb"]; got != "(fn(readonly [i32,string])->void)=>void" {
			t.Fatalf("expected canonical readonly tuple in fRoCb signature, got %q", got)
		}
	})
}

func TestTsfgReview72AdversarialRegressions(t *testing.T) {
	// 1. CRITICAL-1: Nullish coalescing `??` (and `||`/`&&`/ternary) with `unknown` LHS preserves `unknown`.
	t.Run("nullish_unknown_lhs_rejects_as_laundering", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"unknown_nullish_i8", `export function f(u: unknown): i8 { const x = u ?? (1 as i8); return x as i8; }`},
			{"unknown_nullish_arr", `export function f(u: unknown): f32[] { return (u ?? [1.0 as f32]) as f32[]; }`},
			{"unknown_nullish_class", `class Foo { x: i32 = 1; } export function f(): Foo { const u: unknown = "boom"; return (u ?? new Foo()) as Foo; }`},
			{"unknown_undef_nullish_i8", `export function f(): i8 { const u: unknown | undefined = "boom"; return (u ?? (1 as i8)) as i8; }`},
			{"unknown_or_i8", `export function f(u: unknown): i8 { return (u || (1 as i8)) as i8; }`},
			{"unknown_and_i8", `export function f(u: unknown): i8 { return (u && (1 as i8)) as i8; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r72_c1.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 2. CRITICAL-2: Partial post-call guards must not suppress pre-call assignment/guard invalidation.
	t.Run("partial_post_call_guard_rejects_stale_pre_call_narrowing", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"holder_prop_nullish_partial_guard", strings.Join([]string{
				`class Holder { x: i32 | null | undefined = 1; }`,
				`function clear(h: Holder): void { h.x = null; }`,
				`export function f(h: Holder, flag: boolean): i32 {`,
				`  h.x = flag ? (1 as i32) : undefined;`,
				`  clear(h);`,
				`  if (h.x === undefined) return 0;`,
				`  return h.x;`,
				`}`,
			}, "\n")},
			{"captured_local_scalar_partial_guard", strings.Join([]string{
				`export function f(flag: boolean): i32 {`,
				`  let u: i32 | string | bool = 1;`,
				`  const nuke = (): void => { u = "bad"; };`,
				`  u = flag ? (1 as i32) : true;`,
				`  nuke();`,
				`  if (typeof u === "boolean") return 0;`,
				`  return u;`,
				`}`,
			}, "\n")},
			{"captured_local_discriminated_union_partial_guard", strings.Join([]string{
				`interface A { kind: "a"; a: i32; }`,
				`interface B { kind: "b"; b: string; }`,
				`interface C { kind: "c"; c: bool; }`,
				`export function f(flag: boolean): i32 {`,
				`  let u: A | B | C = { kind: "a", a: 1 };`,
				`  const clobber = (): void => { u = { kind: "b", b: "bad" }; };`,
				`  u = flag ? ({ kind: "a", a: 2 } as A) : ({ kind: "c", c: true } as C);`,
				`  clobber();`,
				`  if (u.kind === "c") return 0;`,
				`  return u.a;`,
				`}`,
			}, "\n")},
			{"early_return_guard_with_call_in_condition", strings.Join([]string{
				`class Holder { x: i32 | undefined = 1; }`,
				`function clear(h: Holder): boolean { h.x = undefined; return false; }`,
				`export function f(h: Holder): i32 {`,
				`  if (h.x === undefined || clear(h)) return 0;`,
				`  return h.x;`,
				`}`,
			}, "\n")},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r72_c2.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 3. HIGH-3: Unsound `as` narrowing from `bool|i8` / `string|i8` supertype union arms in containers/tuples/spans/generics/interfaces.
	t.Run("supertype_union_arm_in_container_as_cast_rejected", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"arr_bool_i8", `export function f(flag: boolean): i8[] { const a: (bool | i8)[] | i8[] = flag ? [true] : [1 as i8]; return a as i8[]; }`},
			{"arr_string_i8", `export function f(flag: boolean): i8[] { const a: (string | i8)[] | i8[] = flag ? ["bad"] : [1 as i8]; return a as i8[]; }`},
			{"arr_nested_arr_i8", `export function f(flag: boolean): i8[] { const a: (i8[] | i8)[] | i8[] = flag ? [[1 as i8]] : [1 as i8]; return a as i8[]; }`},
			{"ro_tup_bool_i8", `export function f(flag: boolean): i8 { const t: readonly [bool | i8, string] | readonly [i8, string] = flag ? [true, "a"] : [1 as i8, "b"]; return (t as readonly [i8, string])[0]; }`},
			{"tup_bool_i8", `export function f(flag: boolean): i8 { const t: [bool | i8, string] | [i8, string] = flag ? [true, "a"] : [1 as i8, "b"]; return (t as [i8, string])[0]; }`},
			{"map_bool_i8", `export function f(a: Map<string, bool | i8> | Map<string, i8>): Map<string, i8> { return a as Map<string, i8>; }`},
			{"set_bool_i8", `export function f(a: Set<bool | i8> | Set<i8>): Set<i8> { return a as Set<i8>; }`},
			{"readspan_bool_i8", `export function f(a: ReadSpan<bool | i8> | ReadSpan<i8>): i8 { return (a as ReadSpan<i8>)[0 as u32]; }`},
			{"record_bool_i8", `export function f(a: Record<string, bool | i8> | Record<string, i8>): Record<string, i8> { return a as Record<string, i8>; }`},
			{"generic_box_bool_i8", `class Box<T> { v: T; constructor(v: T) { this.v = v; } } export function f(a: Box<bool | i8> | Box<i8>): i8 { return (a as Box<i8>).v; }`},
			{"generic_box_string_i8", `class Box<T> { v: T; constructor(v: T) { this.v = v; } } export function f(a: Box<string | i8> | Box<i8>): i8 { return (a as Box<i8>).v; }`},
			{"iface_ro_bool_i8", `interface PA { readonly x: bool | i8; } interface PB { readonly x: i8; } export function f(u: PA | PB): i8 { return (u as PB).x; }`},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r72_h3.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected rejection, got ok", bc.name)
				}
			})
		}
	})

	// 4. MEDIUM-4: StringView non-escaping borrow contract enforced by borrow checker.
	t.Run("string_view_non_escaping_borrow_enforced", func(t *testing.T) {
		badCases := []struct {
			name string
			src  string
		}{
			{"return_string_view", `export function f(s: string): StringView { return stringView(s); }`},
			{"escaping_closure_capture", `export function f(s: string): () => u8 { const sv = stringView(s); return (): u8 => sv.byteAt(0 as u32); }`},
			{"class_field_storage", `export class C { sv: StringView; constructor(s: string) { this.sv = stringView(s); } }`},
			{"array_heap_storage", `export function f(s: string): u8 { const sv = stringView(s); const arr = [sv]; return arr[0].byteAt(0 as u32); }`},
			{"global_storage", `let g: StringView | null = null; export function f(s: string): void { g = stringView(s); }`},
			{"widen_to_unknown", `export function f(s: string): unknown { const sv = stringView(s); return sv; }`},
			{"dangling_sync_closure_local_string", strings.Join([]string{
				`export function f(flag: bool, s0: string): u8 {`,
				`  let sv: StringView | null = flag ? stringView(s0) : null;`,
				`  [0].forEach((_x: i32) => { const localStr = "a" + "b"; sv = stringView(localStr); });`,
				`  return sv !== null ? sv.byteAt(0 as u32) : (0 as u8);`,
				`}`,
			}, "\n")},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				r := compileHirTest(t, inputFile{Path: "/src/r72_m4.ts", Content: bc.src})
				if r.Status != "error" {
					t.Fatalf("%s: expected r01-span-escape error, got ok", bc.name)
				}
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == "r01-span-escape" {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: expected r01-span-escape, got %+v", bc.name, r.Diagnostics)
				}
			})
		}
		// Valid non-escaping local, parameter, @abi parameter, and stringFromUtf8 usage alongside u8[] mutSpan.
		okSrc := strings.Join([]string{
			`function firstByte(sv: StringView): u8 { return sv.byteAt(0 as u32); }`,
			`@abi export function abiLen(sv: StringView): u32 { return sv.byteLength; }`,
			`export function okUse(s: string, buf: u8[]): u8 {`,
			`  const sv = stringView(s);`,
			`  const ms = mutSpan(buf, 0 as u32, 1 as u32);`,
			`  ms[0 as u32] = firstByte(sv);`,
			`  const copy = stringFromUtf8(sv);`,
			`  if (copy.length > 0) return ms[0 as u32];`,
			`  return 0 as u8;`,
			`}`,
		}, "\n")
		okResp := compileHirTest(t, inputFile{Path: "/src/r72_m4_ok.ts", Content: okSrc})
		if okResp.Status != "ok" {
			t.Fatalf("expected valid non-escaping StringView usage to succeed, got %+v", okResp.Diagnostics)
		}
	})
}
