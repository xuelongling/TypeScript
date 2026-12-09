// SPDX-License-Identifier: Apache-2.0
package hir

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func compileTestFiles(t *testing.T, root string, files map[string]string) schema.Response {
	t.Helper()
	var input []schema.InputFile
	for p, content := range files {
		input = append(input, schema.InputFile{Path: p, Content: content})
	}
	return CompileV1(context.Background(), schema.Request{
		RootFile: root,
		Files:    input,
	})
}

func hasDiagCode(diags []schema.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func findDiagByCode(diags []schema.Diagnostic, code string) (schema.Diagnostic, bool) {
	for _, d := range diags {
		if d.Code == code {
			return d, true
		}
	}
	return schema.Diagnostic{}, false
}

func findCompiledFn(prog *schema.Program, name string) *schema.Function {
	if prog == nil {
		return nil
	}
	for i := range prog.Functions {
		if prog.Functions[i].Name == name {
			return &prog.Functions[i]
		}
	}
	return nil
}

func TestEffectGuardsPositivePure(t *testing.T) {
	src := strings.Join([]string{
		`@value`,
		`class Vec2 {`,
		`  x: f32;`,
		`  y: f32;`,
		`  constructor(x: f32, y: f32) { this.x = x; this.y = y; }`,
		`  @no_alloc`,
		`  @no_gc`,
		`  @no_host_io`,
		`  static dot(a: Vec2, b: Vec2): f32 {`,
		`    return a.x * b.x + a.y * b.y;`,
		`  }`,
		`}`,
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`export function hotKernel(src: ReadSpan<f32>, dst: Span<f32>, tag: string): f32 {`,
		`  const sv = stringView(tag);`,
		`  const n: u32 = sv.byteLength;`,
		`  let acc: f32 = 0.0 as f32;`,
		`  const v = new Vec2(1.0 as f32, 2.0 as f32);`,
		`  acc = acc + Vec2.dot(v, v) + (toF32(n));`,
		`  if (n > (0 as u32)) {`,
		`    acc = acc + toF32(sv.byteAt(0 as u32));`,
		`  }`,
		`  let i: u32 = 0 as u32;`,
		`  while (i < src.length && i < dst.length) {`,
		`    const cur: f32 = toF32(Math.sqrt(toF64(src[i])));`,
		`    dst[i] = cur;`,
		`    acc = acc + cur;`,
		`    i = i + (1 as u32);`,
		`  }`,
		`  return acc;`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/src/main.ts", map[string]string{"/src/main.ts": src})
	if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
		t.Fatalf("expected clean pure compile, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "hotKernel")
	if fn == nil {
		t.Fatalf("missing compiled function hotKernel")
	}
	for _, m := range []string{"no_alloc", "no_gc", "no_host_io"} {
		if !slices.Contains(fn.Markers, m) {
			t.Errorf("expected marker %q on hotKernel, got %v", m, fn.Markers)
		}
	}
	for _, bad := range []string{"heap_alloc", "gc_touch", "host_io"} {
		if slices.Contains(fn.Effects, bad) {
			t.Errorf("pure hotKernel unexpectedly carried effect %q (effects=%v)", bad, fn.Effects)
		}
	}
	dotFn := findCompiledFn(resp.Program, "Vec2#dot")
	if dotFn == nil || !slices.Contains(dotFn.Markers, "no_alloc") {
		t.Fatalf("expected static method Vec2#dot with no_alloc marker, got %+v", dotFn)
	}
}

func TestEffectGuardsCrossModuleThreeHopAndCycle(t *testing.T) {
	t.Run("three_hop_cross_module_call_chain", func(t *testing.T) {
		files := map[string]string{
			"/src/fmt.ts": `export function buildLabel(x: i32): string { return "v=" + x.toString(); }`,
			"/src/dsp.ts": `import { buildLabel } from "./fmt"; export function applyFilter(x: i32): i32 { const s = buildLabel(x); return s.length; }`,
			"/src/audio.ts": strings.Join([]string{
				`import { applyFilter } from "./dsp";`,
				`@no_alloc`,
				`export function mixAudio(x: i32): i32 {`,
				`  return applyFilter(x);`,
				`}`,
			}, "\n"),
		}
		resp := compileTestFiles(t, "/src/audio.ts", files)
		d, ok := findDiagByCode(resp.Diagnostics, "r03-effect-no-alloc")
		if !ok {
			t.Fatalf("expected r03-effect-no-alloc, got %+v", resp.Diagnostics)
		}
		if d.Span.File != "/src/audio.ts" {
			t.Errorf("expected diagnostic anchored in /src/audio.ts, got %q", d.Span.File)
		}
		if !strings.Contains(d.Message, "mixAudio -> applyFilter -> buildLabel") || !strings.Contains(d.Message, "heap_alloc") {
			t.Errorf("expected 3-hop chain in message, got: %s", d.Message)
		}
	})

	t.Run("scc_cycle_termination_and_shortest_path", func(t *testing.T) {
		src := strings.Join([]string{
			`class Node { v: i32 = 0 as i32; }`,
			`function stepC(n: i32): i32 { if (n <= (0 as i32)) { const x = new Node(); return x.v; } return stepB(n - (1 as i32)); }`,
			`function stepB(n: i32): i32 { return stepC(n); }`,
			`@no_alloc`,
			`export function entryA(n: i32): i32 { return stepB(n); }`,
		}, "\n")
		resp := compileTestFiles(t, "/src/cycle.ts", map[string]string{"/src/cycle.ts": src})
		d, ok := findDiagByCode(resp.Diagnostics, "r03-effect-no-alloc")
		if !ok {
			t.Fatalf("expected r03-effect-no-alloc across cycle, got %+v", resp.Diagnostics)
		}
		if !strings.Contains(d.Message, "entryA -> stepB -> stepC [heap_alloc: new_object]") {
			t.Errorf("expected shortest path through cycle, got: %s", d.Message)
		}
	})
}

func TestEffectGuardsAllHiddenAllocSources(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "new_class",
			src:  `class Box { x: i32 = 1 as i32; } @no_alloc export function f(): i32 { const b = new Box(); return b.x; }`,
		},
		{
			name: "new_error",
			src:  `@no_alloc export function f(): string { const e = new Error("bad"); return e.message; }`,
		},
		{
			name: "array_literal",
			src:  `@no_alloc export function f(): u32 { const a: i32[] = [1 as i32, 2 as i32]; return a.length; }`,
		},
		{
			name: "array_spread",
			src:  `@no_alloc export function f(xs: i32[]): u32 { const a: i32[] = [...xs]; return a.length; }`,
		},
		{
			name: "array_rest_destructuring",
			src:  `@no_alloc export function f(xs: i32[]): u32 { const [first, ...rest] = xs; return first > (0 as i32) ? rest.length : (0 as u32); }`,
		},
		{
			name: "object_spread",
			src:  `class P { x: i32 = 1 as i32; } @no_alloc export function f(p: P): i32 { const q = { ...p }; return q.x; }`,
		},
		{
			name: "array_push",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.push(1 as i32); }`,
		},
		{
			name: "array_splice",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.splice(0 as i32, 1 as i32).length; }`,
		},
		{
			name: "array_slice",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.slice(0 as i32).length; }`,
		},
		{
			name: "array_concat",
			src:  `@no_alloc export function f(xs: i32[], ys: i32[]): u32 { return xs.concat(ys).length; }`,
		},
		{
			name: "array_map",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.map((v: i32): i32 => v + (1 as i32)).length; }`,
		},
		{
			name: "array_filter",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.filter((v: i32): bool => v > (0 as i32)).length; }`,
		},
		{
			name: "array_sort",
			src:  `@no_alloc export function f(xs: i32[]): u32 { return xs.sort().length; }`,
		},
		{
			name: "new_map",
			src:  `@no_alloc export function f(): i32 { const m = new Map<i32, i32>(); return m.size; }`,
		},
		{
			name: "new_set",
			src:  `@no_alloc export function f(): i32 { const s = new Set<i32>(); return s.size; }`,
		},
		{
			name: "map_set",
			src:  `@no_alloc export function f(m: Map<i32, i32>): i32 { m.set(1 as i32, 2 as i32); return m.size; }`,
		},
		{
			name: "set_add",
			src:  `@no_alloc export function f(s: Set<i32>): i32 { s.add(1 as i32); return s.size; }`,
		},
		{
			name: "for_of_map",
			src:  `@no_alloc export function f(m: Map<i32, i32>): i32 { let acc: i32 = 0 as i32; for (const [k, v] of m) { acc = acc + k + v; } return acc; }`,
		},
		{
			name: "for_of_set",
			src:  `@no_alloc export function f(s: Set<i32>): i32 { let acc: i32 = 0 as i32; for (const v of s) { acc = acc + v; } return acc; }`,
		},
		{
			name: "map_keys",
			src:  `@no_alloc export function f(m: Map<i32, i32>): u32 { return m.keys().length; }`,
		},
		{
			name: "map_values",
			src:  `@no_alloc export function f(m: Map<i32, i32>): u32 { return m.values().length; }`,
		},
		{
			name: "map_entries",
			src:  `@no_alloc export function f(m: Map<i32, i32>): u32 { return m.entries().length; }`,
		},
		{
			name: "set_values",
			src:  `@no_alloc export function f(s: Set<i32>): u32 { return s.values().length; }`,
		},
		{
			name: "string_concat_plus",
			src:  `@no_alloc export function f(a: string, b: string): i32 { return (a + b).length; }`,
		},
		{
			name: "template_interpolation",
			src:  `@no_alloc export function f(n: i32): i32 { return (` + "`val=${n}`" + `).length; }`,
		},
		{
			name: "string_slice",
			src:  `@no_alloc export function f(s: string): i32 { return s.slice(0 as i32, 1 as i32).length; }`,
		},
		{
			name: "string_substring",
			src:  `@no_alloc export function f(s: string): i32 { return s.substring(0 as i32, 1 as i32).length; }`,
		},
		{
			name: "string_repeat",
			src:  `@no_alloc export function f(s: string): i32 { return s.repeat(2 as i32).length; }`,
		},
		{
			name: "string_trim",
			src:  `@no_alloc export function f(s: string): i32 { return s.trim().length; }`,
		},
		{
			name: "string_toUpperCase",
			src:  `@no_alloc export function f(s: string): i32 { return s.toUpperCase().length; }`,
		},
		{
			name: "string_toLowerCase",
			src:  `@no_alloc export function f(s: string): i32 { return s.toLowerCase().length; }`,
		},
		{
			name: "string_concat_method",
			src:  `@no_alloc export function f(s: string): i32 { return s.concat("!").length; }`,
		},
		{
			name: "string_split",
			src:  `@no_alloc export function f(s: string): u32 { return s.split(",").length; }`,
		},
		{
			name: "string_padStart",
			src:  `@no_alloc export function f(s: string): i32 { return s.padStart(4 as i32, "0").length; }`,
		},
		{
			name: "string_padEnd",
			src:  `@no_alloc export function f(s: string): i32 { return s.padEnd(4 as i32, "0").length; }`,
		},
		{
			name: "string_replace",
			src:  `@no_alloc export function f(s: string): i32 { return s.replace("a", "b").length; }`,
		},
		{
			name: "string_charAt",
			src:  `@no_alloc export function f(s: string): i32 { return s.charAt(0 as i32).length; }`,
		},
		{
			name: "stringViewLossy",
			src:  `@no_alloc export function f(s: string): u32 { return stringViewLossy(s).byteLength; }`,
		},
		{
			name: "alloc_closure",
			src:  `@no_alloc export function f(): i32 { const g = (x: i32): i32 => x + (1 as i32); return g(2 as i32); }`,
		},
		{
			name: "alloc_env_outer_needs_env",
			src:  `@no_alloc export function f(): i32 { let count: i32 = 0 as i32; function bump(): i32 { count = count + (1 as i32); return count; } return bump(); }`,
		},
		{
			name: "static_method_no_alloc_violation",
			src:  `class Util { @no_alloc static bad(s: string): string { return s.trim(); } } export function run(s: string): string { return Util.bad(s); }`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/case.ts", map[string]string{"/src/case.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, "r03-effect-no-alloc") {
				t.Fatalf("case %s: expected r03-effect-no-alloc, got diags=%+v", tc.name, resp.Diagnostics)
			}
		})
	}
}

func TestEffectGuardsNoGcAndNoHostIO(t *testing.T) {
	t.Run("no_gc_rejects_obj_set_ref_while_no_alloc_allows_it", func(t *testing.T) {
		src := strings.Join([]string{
			`class Node { next: Node | null = null; count: i32 = 0 as i32; }`,
			`@no_alloc`,
			`export function linkOkForNoAlloc(a: Node, b: Node): void { a.next = b; }`,
			`@no_gc`,
			`export function linkBadForNoGc(a: Node, b: Node): void { a.next = b; }`,
			`@no_gc`,
			`export function scalarWriteOkForNoGc(a: Node): void { a.count = 7 as i32; }`,
		}, "\n")
		resp := compileTestFiles(t, "/src/gc.ts", map[string]string{"/src/gc.ts": src})
		if hasDiagCode(resp.Diagnostics, "r03-effect-no-alloc") {
			t.Fatalf("obj_set_ref should not violate @no_alloc, got %+v", resp.Diagnostics)
		}
		d, ok := findDiagByCode(resp.Diagnostics, "r03-effect-no-gc")
		if !ok {
			t.Fatalf("expected r03-effect-no-gc on linkBadForNoGc, got %+v", resp.Diagnostics)
		}
		if !strings.Contains(d.Message, "linkBadForNoGc") || !strings.Contains(d.Message, "obj_set_ref") {
			t.Errorf("unexpected @no_gc diagnostic message: %s", d.Message)
		}
		if len(resp.Diagnostics) != 1 {
			t.Errorf("expected exactly 1 diagnostic (scalarWriteOkForNoGc must pass), got %+v", resp.Diagnostics)
		}
	})

	t.Run("no_gc_rejects_throw", func(t *testing.T) {
		src := `@no_gc export function fail(err: Error): void { throw err; }`
		resp := compileTestFiles(t, "/src/throw.ts", map[string]string{"/src/throw.ts": src})
		d, ok := findDiagByCode(resp.Diagnostics, "r03-effect-no-gc")
		if !ok || !strings.Contains(d.Message, "throw") {
			t.Fatalf("expected r03-effect-no-gc for throw, got %+v", resp.Diagnostics)
		}
	})

	t.Run("no_alloc_and_no_gc_reject_array_sort", func(t *testing.T) {
		src := strings.Join([]string{
			`@no_alloc`,
			`export function sortNoAlloc(xs: i32[]): u32 { return xs.sort().length; }`,
			`@no_gc`,
			`export function sortNoGc(xs: i32[]): u32 { return xs.sort().length; }`,
		}, "\n")
		resp := compileTestFiles(t, "/src/sort.ts", map[string]string{"/src/sort.ts": src})
		dAlloc, okAlloc := findDiagByCode(resp.Diagnostics, "r03-effect-no-alloc")
		if !okAlloc || !strings.Contains(dAlloc.Message, "sortNoAlloc") || !strings.Contains(dAlloc.Message, "array_sort") {
			t.Fatalf("expected r03-effect-no-alloc with array_sort on sortNoAlloc, got %+v", resp.Diagnostics)
		}
		dGc, okGc := findDiagByCode(resp.Diagnostics, "r03-effect-no-gc")
		if !okGc || !strings.Contains(dGc.Message, "sortNoGc") || !strings.Contains(dGc.Message, "array_sort") {
			t.Fatalf("expected r03-effect-no-gc with array_sort on sortNoGc, got %+v", resp.Diagnostics)
		}
	})

	t.Run("no_host_io_rejects_console_and_extern", func(t *testing.T) {
		src := strings.Join([]string{
			`declare function hostWrite(code: i32): void;`,
			`function warnHelper(): void { console.warn("slow"); }`,
			`@no_host_io`,
			`export function badConsole(): void { warnHelper(); }`,
			`@no_host_io`,
			`export function badExtern(): void { hostWrite(1 as i32); }`,
		}, "\n")
		resp := compileTestFiles(t, "/src/io.ts", map[string]string{"/src/io.ts": src})
		var ioDiags []schema.Diagnostic
		for _, d := range resp.Diagnostics {
			if d.Code == "r03-effect-no-host-io" {
				ioDiags = append(ioDiags, d)
			}
		}
		if len(ioDiags) != 2 {
			t.Fatalf("expected 2 r03-effect-no-host-io diagnostics, got %+v", resp.Diagnostics)
		}
		if !strings.Contains(ioDiags[0].Message, "badConsole -> warnHelper [host_io: console.warn]") &&
			!strings.Contains(ioDiags[1].Message, "badConsole -> warnHelper [host_io: console.warn]") {
			t.Errorf("expected transitive console.warn chain, got %+v", ioDiags)
		}
	})
}

func TestEffectGuardDecoratorPlacementValidation(t *testing.T) {
	badCases := []struct {
		name string
		src  string
	}{
		{"on_class", `@no_alloc class Bad { x: i32 = 0 as i32; }`},
		{"on_instance_method", `class Bad { @no_alloc run(): i32 { return 1 as i32; } }`},
		{"on_static_field", `class Bad { @no_alloc static x: i32 = 1 as i32; }`},
		{"system_on_static_method", `class Bad { @system static run(): void {} }`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/dec.ts", map[string]string{"/src/dec.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, "r01-unsupported-decorator") {
				t.Fatalf("case %s: expected r01-unsupported-decorator, got %+v", tc.name, resp.Diagnostics)
			}
		})
	}
}

func TestMustUsePositiveAndNegative(t *testing.T) {
	t.Run("used_and_void_suppressed_pass", func(t *testing.T) {
		src := strings.Join([]string{
			`@must_use`,
			`function compute(x: i32): i32 { return x + (1 as i32); }`,
			`class Factory {`,
			`  @must_use`,
			`  static make(x: i32): i32 { return x * (2 as i32); }`,
			`}`,
			`export function ok(arr1: i32[], arr2: i32[], s: string): i32 {`,
			`  const a = compute(1 as i32);`,
			`  const b = Factory.make(2 as i32);`,
			`  const r = readSpan(arr1, 0 as u32, 0 as u32);`,
			`  const rLen = toI32(r.length);`,
			`  const m = mutSpan(arr2, 0 as u32, 0 as u32);`,
			`  const mLen = toI32(m.length);`,
			`  const v1 = stringView(s);`,
			`  const v2 = stringViewLossy(s);`,
			`  void compute(3 as i32);`,
			`  void Factory.make(4 as i32);`,
			`  void readSpan(arr1, 0 as u32, 0 as u32);`,
			`  void mutSpan(arr2, 0 as u32, 0 as u32);`,
			`  void stringView(s);`,
			`  void stringViewLossy(s);`,
			`  return a + b + rLen + mLen + toI32(v1.byteLength) + toI32(v2.byteLength);`,
			`}`,
		}, "\n")
		resp := compileTestFiles(t, "/src/must_ok.ts", map[string]string{"/src/must_ok.ts": src})
		if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
			t.Fatalf("expected clean compile for used/void @must_use calls, got %+v", resp.Diagnostics)
		}
	})

	negCases := []struct {
		name string
		src  string
	}{
		{
			name: "must_use_function",
			src:  `@must_use function compute(): i32 { return 1 as i32; } export function bad(): void { compute(); }`,
		},
		{
			name: "must_use_static_method",
			src:  `class F { @must_use static make(): i32 { return 1 as i32; } } export function bad(): void { F.make(); }`,
		},
		{
			name: "readSpan_ignored",
			src:  `export function bad(arr: i32[]): void { readSpan(arr, 0 as u32, 0 as u32); }`,
		},
		{
			name: "mutSpan_ignored",
			src:  `export function bad(arr: i32[]): void { mutSpan(arr, 0 as u32, 0 as u32); }`,
		},
		{
			name: "stringView_ignored",
			src:  `export function bad(s: string): void { stringView(s); }`,
		},
		{
			name: "stringViewLossy_ignored",
			src:  `export function bad(s: string): void { stringViewLossy(s); }`,
		},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/must_bad.ts", map[string]string{"/src/must_bad.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, "r01-must-use-ignored") {
				t.Fatalf("case %s: expected r01-must-use-ignored, got %+v", tc.name, resp.Diagnostics)
			}
		})
	}
}

func TestAssertNeverExhaustivenessAndLowering(t *testing.T) {
	t.Run("exhaustive_enum_and_discriminated_union_lower_to_builtin_call", func(t *testing.T) {
		src := strings.Join([]string{
			`enum Dir { Up = 0, Down = 1 }`,
			`type Shape = { kind: "circle"; r: f32 } | { kind: "square"; s: f32 };`,
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function dirScore(d: Dir): i32 {`,
			`  switch (d) {`,
			`    case Dir.Up: return 1 as i32;`,
			`    case Dir.Down: return -1 as i32;`,
			`    default: assertNever(d, "unexpected dir");`,
			`  }`,
			`}`,
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function area(sh: Shape): f32 {`,
			`  switch (sh.kind) {`,
			`    case "circle": return sh.r * sh.r;`,
			`    case "square": return sh.s * sh.s;`,
			`    default: return assertNever(sh);`,
			`  }`,
			`}`,
		}, "\n")
		resp := compileTestFiles(t, "/src/never_ok.ts", map[string]string{"/src/never_ok.ts": src})
		if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
			t.Fatalf("expected clean exhaustive assertNever compile, got %+v", resp.Diagnostics)
		}
		for _, fnName := range []string{"dirScore", "area"} {
			fn := findCompiledFn(resp.Program, fnName)
			if fn == nil {
				t.Fatalf("missing function %s", fnName)
			}
			foundBuiltin := false
			schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
				if e.Kind == "call" && e.Target == "builtin:assertNever" && e.Name == "assertNever" && e.Type == "never" && e.Span.File == "/src/never_ok.ts" {
					foundBuiltin = true
				}
			})
			if !foundBuiltin {
				t.Errorf("function %s missing canonical builtin:assertNever call with preserved span", fnName)
			}
		}
	})

	t.Run("non_exhaustive_switch_rejected_by_ts_checker", func(t *testing.T) {
		src := strings.Join([]string{
			`enum Dir { Up = 0, Down = 1, Left = 2 }`,
			`export function bad(d: Dir): i32 {`,
			`  switch (d) {`,
			`    case Dir.Up: return 1 as i32;`,
			`    case Dir.Down: return -1 as i32;`,
			`    default: return assertNever(d);`,
			`  }`,
			`}`,
		}, "\n")
		resp := compileTestFiles(t, "/src/never_bad.ts", map[string]string{"/src/never_bad.ts": src})
		if resp.Status == "ok" || len(resp.Diagnostics) == 0 {
			t.Fatalf("expected TS2345 exhaustiveness error on non-exhaustive assertNever, got status=%s", resp.Status)
		}
		foundTS2345 := false
		for _, d := range resp.Diagnostics {
			if strings.Contains(d.Message, "not assignable to parameter of type 'never'") || d.Code == "TS2345" {
				foundTS2345 = true
				break
			}
		}
		if !foundTS2345 {
			t.Errorf("expected TS2345 assignability error for non-never argument, got %+v", resp.Diagnostics)
		}
	})
}

func TestEcsQueryRowNonEscape(t *testing.T) {
	header := strings.Join([]string{
		`@component`,
		`class Pos { x: f32 = 0.0 as f32; y: f32 = 0.0 as f32; }`,
		`@component`,
		`class Vel { vx: f32 = 0.0 as f32; vy: f32 = 0.0 as f32; }`,
	}, "\n")

	t.Run("direct_field_reads_and_writes_allowed", func(t *testing.T) {
		src := header + "\n" + strings.Join([]string{
			`@system`,
			`export function move(q: Query<[Write<Pos>, Read<Vel>]>, dt: f32): void {`,
			`  for (const [pos, vel] of q) {`,
			`    pos.x = pos.x + vel.vx * dt;`,
			`    pos.y += vel.vy * dt;`,
			`  }`,
			`}`,
		}, "\n")
		resp := compileTestFiles(t, "/src/ecs_ok.ts", map[string]string{"/src/ecs_ok.ts": src})
		if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
			t.Fatalf("expected clean @system query loop, got %+v", resp.Diagnostics)
		}
	})

	escapeCases := []struct {
		name string
		src  string
	}{
		{
			name: "assign_outer_var",
			src: header + "\n" + strings.Join([]string{
				`@system`,
				`export function sys(q: Query<[Write<Pos>, Read<Vel>]>): void {`,
				`  let saved: Pos = new Pos();`,
				`  for (const [pos, vel] of q) { saved = pos; void vel.vx; }`,
				`  void saved.x;`,
				`}`,
			}, "\n"),
		},
		{
			name: "assign_global",
			src: header + "\n" + strings.Join([]string{
				`let gPos: Pos = new Pos();`,
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { gPos = pos; }`,
				`}`,
			}, "\n"),
		},
		{
			name: "assign_property",
			src: header + "\n" + strings.Join([]string{
				`class Holder { p: Pos = new Pos(); }`,
				`const holder = new Holder();`,
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { holder.p = pos; }`,
				`}`,
			}, "\n"),
		},
		{
			name: "assign_array_element",
			src: header + "\n" + strings.Join([]string{
				`const arr: Pos[] = [new Pos()];`,
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { arr[0 as u32] = pos; }`,
				`}`,
			}, "\n"),
		},
		{
			name: "return_row_binding",
			src: header + "\n" + strings.Join([]string{
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): Pos {`,
				`  for (const [pos] of q) { return pos; }`,
				`  return new Pos();`,
				`}`,
			}, "\n"),
		},
		{
			name: "closure_capture",
			src: header + "\n" + strings.Join([]string{
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { const fn = (): f32 => pos.x; void fn(); }`,
				`}`,
			}, "\n"),
		},
		{
			name: "pass_as_function_arg",
			src: header + "\n" + strings.Join([]string{
				`function inspect(p: Pos): f32 { return p.x; }`,
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { void inspect(pos); }`,
				`}`,
			}, "\n"),
		},
		{
			name: "object_spread",
			src: header + "\n" + strings.Join([]string{
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { const copy = { ...pos }; void copy.x; }`,
				`}`,
			}, "\n"),
		},
		{
			name: "local_alias",
			src: header + "\n" + strings.Join([]string{
				`@system`,
				`export function sys(q: Query<[Write<Pos>]>): void {`,
				`  for (const [pos] of q) { const alias = pos; void alias.x; }`,
				`}`,
			}, "\n"),
		},
	}

	for _, tc := range escapeCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/src/ecs_bad.ts", map[string]string{"/src/ecs_bad.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, "r10-query-row-escape") {
				t.Fatalf("case %s: expected r10-query-row-escape, got %+v", tc.name, resp.Diagnostics)
			}
		})
	}
}

func TestEffectGuardsValueBoxingCallsAndStores(t *testing.T) {
	header := strings.Join([]string{
		`interface HasX { x: f32; }`,
		`@value`,
		`class Vec2 implements HasX {`,
		`  x: f32 = 1.0 as f32;`,
		`  y: f32 = 2.0 as f32;`,
		`  constructor(x: f32, y: f32) { this.x = x; this.y = y; }`,
		`}`,
		`interface Sink {`,
		`  acceptUnknown(v: unknown): void;`,
		`  acceptHasX(v: HasX): f32;`,
		`}`,
		`class BoxedHolder {`,
		`  u: unknown = null;`,
		`  h: HasX;`,
		`  maybe: Vec2 | null = null;`,
		`  constructor(h: HasX) { this.h = h; }`,
		`  storeHasX(v: HasX): void { this.h = v; }`,
		`}`,
		`function takeUnknown(v: unknown): void { void v; }`,
		`function takeHasX(v: HasX): f32 { return v.x; }`,
		`function takeMaybeVec(v: Vec2 | null): f32 { return v !== null ? v.x : (0.0 as f32); }`,
		`function takeVecOrI32(v: Vec2 | i32): i32 { void v; return 1 as i32; }`,
	}, "\n")

	t.Run("unboxed_value_calls_and_stores_stay_pure", func(t *testing.T) {
		src := header + "\n" + strings.Join([]string{
			`class PlainHolder {`,
			`  v: Vec2;`,
			`  constructor(v: Vec2) { this.v = v; }`,
			`}`,
			`function readVec(v: Vec2): f32 { return v.x; }`,
			`function readROVec(v: Readonly<Vec2>): f32 { return v.x; }`,
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function pureValueUse(h: PlainHolder, sp: Span<Vec2>): f32 {`,
			`  const v = new Vec2(3.0 as f32, 4.0 as f32);`,
			`  h.v = v;`,
			`  if (sp.length > (0 as u32)) { sp[0 as u32] = v; }`,
			`  return readVec(v) + readROVec(v);`,
			`}`,
		}, "\n")
		resp := compileTestFiles(t, "/src/vbox_ok.ts", map[string]string{"/src/vbox_ok.ts": src})
		if resp.Status != "ok" || len(resp.Diagnostics) > 0 {
			t.Fatalf("expected unboxed @value calls/stores to stay pure, got %+v", resp.Diagnostics)
		}
	})

	boxCases := []struct {
		name string
		body string
	}{
		{
			name: "call_arg_unknown",
			body: `export function f(v: Vec2): void { takeUnknown(v); }`,
		},
		{
			name: "call_arg_interface",
			body: `export function f(v: Vec2): f32 { return takeHasX(v); }`,
		},
		{
			name: "call_arg_nullable_union",
			body: `export function f(v: Vec2): f32 { return takeMaybeVec(v); }`,
		},
		{
			name: "call_arg_mixed_union",
			body: `export function f(v: Vec2): i32 { return takeVecOrI32(v); }`,
		},
		{
			name: "interface_method_arg_unknown",
			body: `export function f(s: Sink, v: Vec2): void { s.acceptUnknown(v); }`,
		},
		{
			name: "interface_method_arg_interface",
			body: `export function f(s: Sink, v: Vec2): f32 { return s.acceptHasX(v); }`,
		},
		{
			name: "class_method_arg_interface",
			body: `export function f(h: BoxedHolder, v: Vec2): void { h.storeHasX(v); }`,
		},
		{
			name: "indirect_call_arg_unknown",
			body: `export function f(cb: (x: unknown) => void, v: Vec2): void { cb(v); }`,
		},
		{
			name: "prop_set_unknown",
			body: `export function f(h: BoxedHolder, v: Vec2): void { h.u = v; }`,
		},
		{
			name: "prop_set_interface",
			body: `export function f(h: BoxedHolder, v: Vec2): void { h.h = v; }`,
		},
		{
			name: "prop_set_union",
			body: `export function f(h: BoxedHolder, v: Vec2): void { h.maybe = v; }`,
		},
		{
			name: "elem_set_unknown_array",
			body: `export function f(arr: unknown[], v: Vec2): void { arr[0 as u32] = v; }`,
		},
		{
			name: "elem_set_interface_array",
			body: `export function f(arr: HasX[], v: Vec2): void { arr[0 as u32] = v; }`,
		},
		{
			name: "elem_set_union_array",
			body: `export function f(arr: (Vec2 | null)[], v: Vec2): void { arr[0 as u32] = v; }`,
		},
		{
			name: "elem_set_unknown_span",
			body: `export function f(sp: Span<unknown>, v: Vec2): void { sp[0 as u32] = v; }`,
		},
		{
			name: "elem_set_interface_tuple",
			body: `export function f(tup: [HasX, i32], v: Vec2): void { tup[0 as u32] = v; }`,
		},
	}

	for _, tc := range boxCases {
		t.Run(tc.name, func(t *testing.T) {
			src := header + "\n@no_alloc\n@no_gc\n" + tc.body
			resp := compileTestFiles(t, "/src/vbox_bad.ts", map[string]string{"/src/vbox_bad.ts": src})
			dAlloc, okAlloc := findDiagByCode(resp.Diagnostics, "r03-effect-no-alloc")
			if !okAlloc || !strings.Contains(dAlloc.Message, "value_box") {
				t.Fatalf("case %s: expected r03-effect-no-alloc with value_box, got %+v", tc.name, resp.Diagnostics)
			}
			if !hasDiagCode(resp.Diagnostics, "r03-effect-no-gc") {
				t.Fatalf("case %s: expected r03-effect-no-gc alongside value_box, got %+v", tc.name, resp.Diagnostics)
			}
		})
	}
}
