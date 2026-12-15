// SPDX-License-Identifier: Apache-2.0
package hir

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func TestInterpretedDecoratorFormsAndMarkers(t *testing.T) {
	src := strings.Join([]string{
		`@component`,
		`class Pos {`,
		`  x: f32 = 0.0 as f32;`,
		`}`,
		`@interpreted`,
		`export function bareInterp(x: i32): i32 {`,
		`  return x + (1 as i32);`,
		`}`,
		`@interpreted()`,
		`export function emptyCallInterp(x: i32): i32 {`,
		`  return x + (2 as i32);`,
		`}`,
		`@interpreted({})`,
		`export function emptyObjInterp(x: i32): i32 {`,
		`  return x + (3 as i32);`,
		`}`,
		`@interpreted({ reason: "live-patchable quest script" })`,
		`export function reasonOnlyInterp(x: i32): i32 {`,
		`  return x + (4 as i32);`,
		`}`,
		`@interpreted({ allowInHotLoop: false, reason: "cold path" })`,
		`export function allowFalseInterp(x: i32): i32 {`,
		`  return x + (5 as i32);`,
		`}`,
		`@interpreted({ allowInHotLoop: true })`,
		`export function allowHotOnly(x: f32): f32 {`,
		`  return x * (2.0 as f32);`,
		`}`,
		`@interpreted({ reason: "emergency bug isolation", allowInHotLoop: true })`,
		`export function allowHotWithReason(x: f32): f32 {`,
		`  return x + (1.0 as f32);`,
		`}`,
		`@interpreted`,
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`@must_use`,
		`@abi`,
		`export function combinedGuardsAndAbi(x: i32): i32 {`,
		`  return x;`,
		`}`,
		`@interpreted`,
		`@system`,
		`export function vmSystem(q: Query<[Write<Pos>]>, dt: f32): void {`,
		`  for (const [p] of q) {`,
		`    p.x = p.x + dt;`,
		`  }`,
		`}`,
		`@interpreted({ reason: "generic vm helper" })`,
		`function genInterp<T>(v: T): T {`,
		`  return v;`,
		`}`,
		`@interpreted({ allowInHotLoop: true })`,
		`function genAllowHot<T>(v: T): T {`,
		`  return v;`,
		`}`,
		`class DialogRules {`,
		`  bias: i32;`,
		`  constructor(bias: i32) { this.bias = bias; }`,
		`  @interpreted`,
		`  static staticBare(v: i32): i32 { return v + (1 as i32); }`,
		`  @interpreted({ reason: "static patch", allowInHotLoop: true })`,
		`  static staticHot(v: i32): i32 { return v + (2 as i32); }`,
		`  @interpreted`,
		`  evalBare(v: i32): i32 { return v + this.bias; }`,
		`  @interpreted({ reason: "instance patch", allowInHotLoop: true })`,
		`  evalHot(v: i32): i32 { return v + this.bias; }`,
		`  @interpreted`,
		`  static staticGen<T>(v: T): T { return v; }`,
		`  @interpreted({ allowInHotLoop: true })`,
		`  instGen<T>(v: T): T { return v; }`,
		`}`,
		`class Box<T> {`,
		`  val: T;`,
		`  constructor(val: T) { this.val = val; }`,
		`  @interpreted({ reason: "generic class static" })`,
		`  static tag(): i32 { return 9 as i32; }`,
		`  @interpreted({ allowInHotLoop: true })`,
		`  read(): T { return this.val; }`,
		`}`,
		`export function driver(): i32 {`,
		`  const r = new DialogRules(3 as i32);`,
		`  const b = new Box<i32>(4 as i32);`,
		`  const a = genInterp<i32>(1 as i32) + genAllowHot<i32>(2 as i32);`,
		`  const c = DialogRules.staticBare(a) + DialogRules.staticHot(a) + r.evalBare(a) + r.evalHot(a);`,
		`  const d = DialogRules.staticGen<i32>(c) + r.instGen<i32>(c) + Box.tag() + b.read();`,
		`  return d + combinedGuardsAndAbi(1 as i32);`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/src/main.ts", map[string]string{"/src/main.ts": src})
	if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
		t.Fatalf("expected clean @interpreted compile, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}

	wantMarkers := map[string][]string{
		"bareInterp":                 {"interpreted"},
		"emptyCallInterp":            {"interpreted"},
		"emptyObjInterp":             {"interpreted"},
		"reasonOnlyInterp":           {"interpreted"},
		"allowFalseInterp":           {"interpreted"},
		"allowHotOnly":               {"interpreted", "interpreted:allow_hot_loop"},
		"allowHotWithReason":         {"interpreted", "interpreted:allow_hot_loop"},
		"combinedGuardsAndAbi":       {"interpreted", "must_use", "no_alloc", "no_gc", "no_host_io"},
		"vmSystem":                   {"interpreted"},
		"genInterp__i32":             {"interpreted"},
		"genAllowHot__i32":           {"interpreted", "interpreted:allow_hot_loop"},
		"DialogRules#staticBare":     {"interpreted"},
		"DialogRules#staticHot":      {"interpreted", "interpreted:allow_hot_loop"},
		"DialogRules#evalBare":       {"interpreted"},
		"DialogRules#evalHot":        {"interpreted", "interpreted:allow_hot_loop"},
		"DialogRules#staticGen__i32": {"interpreted"},
		"DialogRules#instGen__i32":   {"interpreted", "interpreted:allow_hot_loop"},
		"Box#tag":                    {"interpreted"},
		"Box__i32#read":              {"interpreted", "interpreted:allow_hot_loop"},
	}
	for name, want := range wantMarkers {
		fn := findCompiledFn(resp.Program, name)
		if fn == nil {
			t.Fatalf("missing compiled function %q", name)
		}
		if !slices.Equal(fn.Markers, want) {
			t.Errorf("function %q markers = %v, want %v", name, fn.Markers, want)
		}
	}
	vmSys := findCompiledFn(resp.Program, "vmSystem")
	if vmSys.Kind != "ecs_system" {
		t.Errorf("expected vmSystem kind=ecs_system, got %q", vmSys.Kind)
	}
	abiFn := findCompiledFn(resp.Program, "combinedGuardsAndAbi")
	if !abiFn.IsAbi {
		t.Errorf("expected combinedGuardsAndAbi IsAbi=true")
	}
}

func TestInterpretedDecoratorPlacementAndOptionErrors(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name:     "on_class",
			src:      `@interpreted class Bad { x: i32 = 0 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "on_static_field",
			src:      `class Bad { @interpreted static x: i32 = 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "on_instance_field",
			src:      `class Bad { @interpreted x: i32 = 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "on_getter",
			src:      `class Bad { @interpreted get x(): i32 { return 1 as i32; } }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "duplicate_decorator",
			src:      `@interpreted @interpreted({ reason: "dup" }) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "unknown_option",
			src:      `@interpreted({ bogus: true }) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "non_string_reason",
			src:      `@interpreted({ reason: 42 }) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "non_bool_allow_in_hot_loop",
			src:      `@interpreted({ allowInHotLoop: "yes" }) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "non_object_options",
			src:      `@interpreted("reason") export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "too_many_args",
			src:      `@interpreted({}, {}) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "duplicate_reason_option",
			src:      `@interpreted({ reason: "a", reason: "b" }) export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
		{
			name:     "shadowed_local_interpreted",
			src:      `function interpreted(_t: unknown): void {} @interpreted export function f(): i32 { return 1 as i32; }`,
			wantCode: "r01-unsupported-decorator",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/bad.ts", map[string]string{"/src/bad.ts": tc.src})
			if resp.Status != "error" {
				t.Fatalf("case %s: expected error status, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
			}
			if !hasDiagCode(resp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected %q, got %+v", tc.name, tc.wantCode, resp.Diagnostics)
			}
		})
	}
}

func TestInterpretedConflictingTierErrors(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantInMsg string
	}{
		{
			name: "gpu_kernel_and_interpreted_bare",
			src: strings.Join([]string{
				`@gpu_kernel`,
				`@interpreted`,
				`export function badGpu(out: StorageBuffer<f32>): void {`,
				`  const i = gpuGlobalInvocationIdX();`,
				`  out[i] = 1.0 as f32;`,
				`}`,
			}, "\n"),
			wantInMsg: "@gpu_kernel",
		},
		{
			name: "interpreted_call_form_and_gpu_kernel_options",
			src: strings.Join([]string{
				`@interpreted({ reason: "invalid", allowInHotLoop: true })`,
				`@gpu_kernel({ workgroupSize: 64 })`,
				`export function badGpuOpts(out: StorageBuffer<f32>): void {`,
				`  const i = gpuGlobalInvocationIdX();`,
				`  out[i] = 2.0 as f32;`,
				`}`,
			}, "\n"),
			wantInMsg: "@interpreted",
		},
		{
			name: "generic_gpu_kernel_and_interpreted",
			src: strings.Join([]string{
				`@gpu_kernel`,
				`@interpreted`,
				`export function badGenGpu<T>(x: T): T { return x; }`,
			}, "\n"),
			wantInMsg: "@gpu_kernel",
		},
		{
			name: "gpu_kernel_directly_calls_interpreted_helper",
			src: strings.Join([]string{
				`@interpreted({ allowInHotLoop: true })`,
				`function cpuOnly(x: f32): f32 { return x + (1.0 as f32); }`,
				`@gpu_kernel`,
				`export function gpuCaller(out: StorageBuffer<f32>): void {`,
				`  const i = gpuGlobalInvocationIdX();`,
				`  out[i] = cpuOnly(out[i]);`,
				`}`,
			}, "\n"),
			wantInMsg: "gpuCaller -> cpuOnly",
		},
		{
			name: "gpu_kernel_transitively_calls_interpreted_helper",
			src: strings.Join([]string{
				`@interpreted`,
				`function leafVm(x: f32): f32 { return x * (2.0 as f32); }`,
				`function midHelper(x: f32): f32 { return leafVm(x); }`,
				`@gpu_kernel`,
				`export function gpuEntry(out: StorageBuffer<f32>): void {`,
				`  const i = gpuGlobalInvocationIdX();`,
				`  out[i] = midHelper(out[i]);`,
				`}`,
			}, "\n"),
			wantInMsg: "gpuEntry -> midHelper -> leafVm",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/gpu.ts", map[string]string{"/src/gpu.ts": tc.src})
			if resp.Status != "error" {
				t.Fatalf("case %s: expected status=error, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
			}
			d, ok := findDiagByCode(resp.Diagnostics, "TSFG-ERR-CONFLICTING-TIER")
			if !ok {
				t.Fatalf("case %s: expected TSFG-ERR-CONFLICTING-TIER, got %+v", tc.name, resp.Diagnostics)
			}
			if d.Severity != "error" {
				t.Errorf("case %s: expected severity=error, got %q", tc.name, d.Severity)
			}
			if !strings.Contains(d.Message, tc.wantInMsg) {
				t.Errorf("case %s: expected message containing %q, got %q", tc.name, tc.wantInMsg, d.Message)
			}
		})
	}
}

func TestHotTierCrossingWarningsPositive(t *testing.T) {
	t.Run("aot_system_ecs_loop_direct_and_transitive", func(t *testing.T) {
		files := map[string]string{
			"/src/rules.ts": strings.Join([]string{
				`@interpreted({ reason: "quest formula" })`,
				`export function slowDelta(v: f32): f32 { return v * (0.5 as f32); }`,
				`export function wrapDelta(v: f32): f32 { return slowDelta(v); }`,
			}, "\n"),
			"/src/main.ts": strings.Join([]string{
				`import { slowDelta, wrapDelta } from "./rules";`,
				`@component`,
				`class Pos { x: f32 = 0.0 as f32; }`,
				`@system`,
				`export function moveDirect(q: Query<[Write<Pos>]>, dt: f32): void {`,
				`  for (const [p] of q) {`,
				`    p.x = p.x + slowDelta(dt);`,
				`  }`,
				`}`,
				`@system`,
				`export function moveIndirect(q: Query<[Write<Pos>]>, dt: f32): void {`,
				`  for (const [p] of q) {`,
				`    p.x = p.x + wrapDelta(dt);`,
				`  }`,
				`}`,
			}, "\n"),
		}

		resp := compileTestFiles(t, "/src/main.ts", files)
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected warning-only compile to succeed with status=ok and Program, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
		var warns []string
		for _, d := range resp.Diagnostics {
			if d.Code != "TSFG-WARN-HOT-TIER-CROSSING" || d.Severity != "warning" {
				t.Fatalf("unexpected diagnostic (expected only TSFG-WARN-HOT-TIER-CROSSING warning): %+v", d)
			}
			if d.Span.File != "/src/main.ts" {
				t.Errorf("expected warning anchored in /src/main.ts, got %q", d.Span.File)
			}
			warns = append(warns, d.Message)
		}
		if len(warns) != 2 {
			t.Fatalf("expected 2 TSFG-WARN-HOT-TIER-CROSSING warnings, got %d: %v", len(warns), warns)
		}
		joined := strings.Join(warns, "\n")
		if !strings.Contains(joined, "moveDirect -> slowDelta") {
			t.Errorf("missing direct chain warning in %q", joined)
		}
		if !strings.Contains(joined, "moveIndirect -> wrapDelta -> slowDelta") {
			t.Errorf("missing transitive chain warning in %q", joined)
		}
	})

	t.Run("aot_no_gc_loops_methods_generics_and_cycle", func(t *testing.T) {
		src := strings.Join([]string{
			`@interpreted`,
			`function slowStep(x: i32): i32 { return x + (1 as i32); }`,
			`@interpreted`,
			`function genSlow<T>(x: T): T { return x; }`,
			`interface Rule { apply(x: i32): i32; }`,
			`class VmRule implements Rule {`,
			`  @interpreted`,
			`  apply(x: i32): i32 { return x + (2 as i32); }`,
			`  @interpreted`,
			`  static staticApply(x: i32): i32 { return x + (3 as i32); }`,
			`}`,
			`function loopInsideHelper(n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  let i: i32 = 0 as i32;`,
			`  while (i < n) {`,
			`    acc = acc + slowStep(i);`,
			`    i = i + (1 as i32);`,
			`  }`,
			`  return acc;`,
			`}`,
			`function cycA(n: i32): i32 { if (n <= (0 as i32)) { return slowStep(n); } return cycB(n - (1 as i32)); }`,
			`function cycB(n: i32): i32 { return cycA(n); }`,
			`@no_gc`,
			`export function hotFor(n: i32): i32 {`,
			`  let s: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    s = s + slowStep(i);`,
			`  }`,
			`  return s;`,
			`}`,
			`@no_gc`,
			`export function hotDoWhile(n: i32): i32 {`,
			`  let i: i32 = 0 as i32;`,
			`  do {`,
			`    i = i + VmRule.staticApply(i);`,
			`  } while (i < n);`,
			`  return i;`,
			`}`,
			`@no_gc`,
			`export function hotForOf(xs: ReadSpan<i32>): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: u32 = 0 as u32; i < xs.length; i = i + (1 as u32)) {`,
			`    acc = acc + genSlow<i32>(xs[i]);`,
			`  }`,
			`  return acc;`,
			`}`,
			`@no_gc`,
			`export function hotIface(r: Rule, n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  let i: i32 = 0 as i32;`,
			`  while (i < n) {`,
			`    acc = acc + r.apply(i);`,
			`    i = i + (1 as i32);`,
			`  }`,
			`  return acc;`,
			`}`,
			`@no_gc`,
			`export function hotCallsHelperWithLoop(n: i32): i32 {`,
			`  return loopInsideHelper(n);`,
			`}`,
			`@no_gc`,
			`export function hotCycle(n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + cycA(i);`,
			`  }`,
			`  return acc;`,
			`}`,
			`export function keepVmRule(): VmRule { return new VmRule(); }`,
		}, "\n")

		resp := compileTestFiles(t, "/src/nogc.ts", map[string]string{"/src/nogc.ts": src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok with warnings, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
		var msgs []string
		for _, d := range resp.Diagnostics {
			if d.Code != "TSFG-WARN-HOT-TIER-CROSSING" || d.Severity != "warning" {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			msgs = append(msgs, d.Message)
		}
		joined := strings.Join(msgs, "\n")
		for _, want := range []string{
			"hotFor -> slowStep",
			"hotDoWhile -> VmRule#staticApply",
			"hotForOf -> genSlow__i32",
			"hotIface -> VmRule#apply",
			"hotCallsHelperWithLoop -> loopInsideHelper -> slowStep",
			"hotCycle -> cycA -> slowStep",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing expected warning chain %q in:\n%s", want, joined)
			}
		}
	})
}

func TestHotTierCrossingWarningsNegative(t *testing.T) {
	src := strings.Join([]string{
		`@component`,
		`class Pos { x: f32 = 0.0 as f32; }`,
		`@interpreted`,
		`function vmHelper(x: f32): f32 { return x + (1.0 as f32); }`,
		`@interpreted({ allowInHotLoop: true, reason: "approved hotfix" })`,
		`function allowedHot(x: f32): f32 { return vmHelper(x); }`,
		`@interpreted({ allowInHotLoop: true })`,
		`function allowedGen<T>(x: T): T { return x; }`,
		`function aotHelper(x: f32): f32 { return x * (2.0 as f32); }`,
		// 1. AOT @system calling @interpreted({ allowInHotLoop: true }) inside query loop -> suppressed.
		`@system`,
		`export function sysOptIn(q: Query<[Write<Pos>]>, dt: f32): void {`,
		`  for (const [p] of q) {`,
		`    p.x = p.x + allowedHot(dt) + allowedGen<f32>(dt) + aotHelper(dt);`,
		`  }`,
		`}`,
		// 2. AOT @system calling @interpreted ONCE outside loop -> allowed (not inside loop).
		`@system`,
		`export function sysOutsideLoop(q: Query<[Write<Pos>]>, dt: f32): void {`,
		`  const scale = vmHelper(dt);`,
		`  for (const [p] of q) {`,
		`    p.x = p.x + scale;`,
		`  }`,
		`}`,
		// 3. VM-tier @interpreted @system calling @interpreted inside query loop -> VM->VM, no crossing.
		`@interpreted`,
		`@system`,
		`export function vmSystemCallingVm(q: Query<[Write<Pos>]>, dt: f32): void {`,
		`  for (const [p] of q) {`,
		`    p.x = p.x + vmHelper(dt);`,
		`  }`,
		`}`,
		// 4. VM-tier @interpreted @no_gc calling @interpreted inside loop -> VM->VM, no crossing.
		`@interpreted`,
		`@no_gc`,
		`export function vmNoGcCallingVm(n: i32): f32 {`,
		`  let acc: f32 = 0.0 as f32;`,
		`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
		`    acc = acc + vmHelper(acc);`,
		`  }`,
		`  return acc;`,
		`}`,
		// 5. AOT @no_gc calling @interpreted outside any loop -> allowed.
		`@no_gc`,
		`export function noGcOutsideLoop(x: f32): f32 {`,
		`  return vmHelper(x);`,
		`}`,
		// 6. Ordinary AOT function (not @system, not @no_gc) calling @interpreted inside loop -> allowed.
		`export function coldLoop(n: i32): f32 {`,
		`  let acc: f32 = 0.0 as f32;`,
		`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
		`    acc = acc + vmHelper(acc);`,
		`  }`,
		`  return acc;`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/src/neg.ts", map[string]string{"/src/neg.ts": src})
	if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
		t.Fatalf("expected zero diagnostics for negative cases, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}
}

func TestHotTierCrossingHardeningFixes(t *testing.T) {
	t.Run("multiple_interpreted_callees_via_shared_aot_helper_and_polymorphic_dispatch", func(t *testing.T) {
		src := strings.Join([]string{
			`@interpreted`,
			`function vmFirst(x: i32): i32 { return x + (1 as i32); }`,
			`@interpreted`,
			`function vmSecond(x: i32): i32 { return x + (2 as i32); }`,
			`function sharedHelper(x: i32): i32 {`,
			`  return vmFirst(x) + vmSecond(x);`,
			`}`,
			`interface TierRule { run(x: i32): i32; }`,
			`class RuleAlpha implements TierRule {`,
			`  @interpreted`,
			`  run(x: i32): i32 { return x + (10 as i32); }`,
			`}`,
			`class RuleBeta implements TierRule {`,
			`  @interpreted`,
			`  run(x: i32): i32 { return x + (20 as i32); }`,
			`}`,
			`function dispatchRule(r: TierRule, x: i32): i32 {`,
			`  return r.run(x);`,
			`}`,
			`@no_gc`,
			`export function hotSharedHelper(n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + sharedHelper(i);`,
			`  }`,
			`  return acc;`,
			`}`,
			`@no_gc`,
			`export function hotPolyHelper(r: TierRule, n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + dispatchRule(r, i);`,
			`  }`,
			`  return acc;`,
			`}`,
			`export function keepRules(): TierRule {`,
			`  const a = new RuleAlpha();`,
			`  const b = new RuleBeta();`,
			`  if (a.run(0 as i32) > b.run(0 as i32)) { return a; }`,
			`  return b;`,
			`}`,
		}, "\n")

		resp := compileTestFiles(t, "/src/multi.ts", map[string]string{"/src/multi.ts": src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok with warnings, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
		var msgs []string
		for _, d := range resp.Diagnostics {
			if d.Code != "TSFG-WARN-HOT-TIER-CROSSING" || d.Severity != "warning" {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			msgs = append(msgs, d.Message)
		}
		if len(msgs) != 4 {
			t.Fatalf("expected 4 TSFG-WARN-HOT-TIER-CROSSING warnings, got %d:\n%s", len(msgs), strings.Join(msgs, "\n"))
		}
		joined := strings.Join(msgs, "\n")
		for _, want := range []string{
			"hotSharedHelper -> sharedHelper -> vmFirst",
			"hotSharedHelper -> sharedHelper -> vmSecond",
			"hotPolyHelper -> dispatchRule -> RuleAlpha#run",
			"hotPolyHelper -> dispatchRule -> RuleBeta#run",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing expected warning chain %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("cyclic_class_inheritance_in_lsp_continue_mode", func(t *testing.T) {
		src := strings.Join([]string{
			`class CycA extends CycB {`,
			`  @interpreted`,
			`  step(x: i32): i32 { return x + (1 as i32); }`,
			`}`,
			`class CycB extends CycA {`,
			`  @interpreted`,
			`  step(x: i32): i32 { return x + (2 as i32); }`,
			`}`,
			`@no_gc`,
			`export function hotCyclic(a: CycA, n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + a.step(i);`,
			`  }`,
			`  return acc;`,
			`}`,
		}, "\n")

		req := schema.Request{
			RootFile: "/src/cycle.ts",
			Files:    []schema.InputFile{{Path: "/src/cycle.ts", Content: src}},
		}
		prog, fileMap, initDiags := BuildProgram(req)
		if len(initDiags) > 0 || prog == nil {
			t.Fatalf("BuildProgram failed unexpectedly: prog=%v diags=%+v", prog, initDiags)
		}
		resp := CompileWithProgram(context.Background(), prog, fileMap, req, true)
		if resp.Program == nil {
			t.Fatalf("expected non-nil Program in continueForLsp mode, got diags=%+v", resp.Diagnostics)
		}
		if !hasDiagCode(resp.Diagnostics, "TSFG-WARN-HOT-TIER-CROSSING") {
			t.Errorf("expected TSFG-WARN-HOT-TIER-CROSSING warning in continueForLsp mode, got diags=%+v", resp.Diagnostics)
		}
	})

	t.Run("cyclic_base_class_graph_collect_subtree_guard", func(t *testing.T) {
		typeA := &schema.TypeDecl{
			ID:        "type:/src/cyc.ts:CycA",
			Name:      "CycA",
			Kind:      "class",
			BaseClass: "type:/src/cyc.ts:CycB",
		}
		typeB := &schema.TypeDecl{
			ID:        "type:/src/cyc.ts:CycB",
			Name:      "CycB",
			Kind:      "class",
			BaseClass: "type:/src/cyc.ts:CycA",
			Methods: []schema.MethodSlot{{
				Name:       "step",
				Kind:       "method",
				FunctionID: "method:/src/cyc.ts:CycB#step",
			}},
		}
		fnStep := &schema.Function{
			ID:         "method:/src/cyc.ts:CycB#step",
			Name:       "CycB#step",
			Kind:       "method",
			ModulePath: "/src/cyc.ts",
			Markers:    []string{MarkerInterpreted},
		}
		fnHot := &schema.Function{
			ID:         "fn:/src/cyc.ts:hotRoot",
			Name:       "hotRoot",
			Kind:       "function",
			ModulePath: "/src/cyc.ts",
			Markers:    []string{"no_gc"},
			Span:       schema.Span{File: "/src/cyc.ts", Start: 0, End: 10},
			Body: []schema.Stmt{{
				Kind: "for",
				Body: []schema.Stmt{{
					Kind: "expr",
					Expr: &schema.Expr{
						Kind:      "method_call",
						OwnerType: typeA.ID,
						Name:      "step",
						Span:      schema.Span{File: "/src/cyc.ts", Start: 20, End: 30},
					},
				}},
			}},
		}
		c := &hirCompiler{
			rootPath: "/src/cyc.ts",
			types:    []*schema.TypeDecl{typeA, typeB},
			typeByID: map[string]*schema.TypeDecl{
				typeA.ID: typeA,
				typeB.ID: typeB,
			},
			functions: []*schema.Function{fnStep, fnHot},
			fnByID: map[string]*schema.Function{
				fnStep.ID: fnStep,
				fnHot.ID:  fnHot,
			},
		}
		c.checkInterpretedTierContracts(nil)
		c.sortDiags()

		d, ok := findDiagByCode(c.diags, "TSFG-WARN-HOT-TIER-CROSSING")
		if !ok {
			t.Fatalf("expected TSFG-WARN-HOT-TIER-CROSSING on cyclic class graph, got diags=%+v", c.diags)
		}
		if !strings.Contains(d.Message, "hotRoot -> CycB#step") {
			t.Errorf("expected warning chain hotRoot -> CycB#step, got %q", d.Message)
		}
	})

	t.Run("value_class_union_interpreted_method_warning", func(t *testing.T) {
		src := strings.Join([]string{
			`@value`,
			`class FastVal {`,
			`  x: i32;`,
			`  constructor(x: i32) { this.x = x; }`,
			`  eval(v: i32): i32 { return this.x + v; }`,
			`}`,
			`@value`,
			`class SlowVal {`,
			`  x: i32;`,
			`  constructor(x: i32) { this.x = x; }`,
			`  @interpreted`,
			`  eval(v: i32): i32 { return this.x + v; }`,
			`}`,
			`@value`,
			`class SlowValTwo {`,
			`  x: i32;`,
			`  constructor(x: i32) { this.x = x; }`,
			`  @interpreted`,
			`  eval(v: i32): i32 { return this.x + v + (1 as i32); }`,
			`}`,
			`@no_gc`,
			`export function hotValueUnion(v: FastVal | SlowVal, n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + v.eval(i);`,
			`  }`,
			`  return acc;`,
			`}`,
			`@no_gc`,
			`export function hotValueDualUnion(v: SlowVal | SlowValTwo, n: i32): i32 {`,
			`  let acc: i32 = 0 as i32;`,
			`  for (let i: i32 = 0 as i32; i < n; i = i + (1 as i32)) {`,
			`    acc = acc + v.eval(i);`,
			`  }`,
			`  return acc;`,
			`}`,
		}, "\n")

		resp := compileTestFiles(t, "/src/val_union.ts", map[string]string{"/src/val_union.ts": src})
		if resp.Status != "ok" || resp.Program == nil {
			t.Fatalf("expected status=ok with warnings, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
		var msgs []string
		for _, d := range resp.Diagnostics {
			if d.Code != "TSFG-WARN-HOT-TIER-CROSSING" || d.Severity != "warning" {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			msgs = append(msgs, d.Message)
		}
		if len(msgs) != 3 {
			t.Fatalf("expected 3 TSFG-WARN-HOT-TIER-CROSSING warnings, got %d:\n%s", len(msgs), strings.Join(msgs, "\n"))
		}
		joined := strings.Join(msgs, "\n")
		for _, want := range []string{
			"hotValueUnion -> SlowVal#eval",
			"hotValueDualUnion -> SlowVal#eval",
			"hotValueDualUnion -> SlowValTwo#eval",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing expected warning chain %q in:\n%s", want, joined)
			}
		}
	})
}
