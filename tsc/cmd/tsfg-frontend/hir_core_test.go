// SPDX-License-Identifier: Apache-2.0
// Core HIR literal, prohibition, OOP/generic/closure/module/kernel, and LSP serve integration tests.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func compileHirTest(t *testing.T, files ...inputFile) tsfgHirResponse {
	t.Helper()
	root := ""
	if len(files) > 0 {
		root = files[0].Path
	}
	return compileTsfgHirV1(context.Background(), tsfgHirRequest{
		RootFile: root,
		Files:    files,
	})
}

func findHirFn(t *testing.T, prog *tsfgHirProgram, name string) *tsfgHirFunction {
	t.Helper()
	if prog == nil {
		t.Fatalf("nil program looking for function %q", name)
	}
	for i := range prog.Functions {
		if prog.Functions[i].Name == name {
			return &prog.Functions[i]
		}
	}
	t.Fatalf("missing function %q", name)
	return nil
}

func TestTsfgHirR01ExactLiteralsAndConversions(t *testing.T) {
	// 1. Exact integer boundaries across i8..u64, untyped i32 default, exact f16 direct rounding, signed-zero underflow.
	src := `
export function intBounds(): i32 {
  const def = /* leading comment */ 2147483647;
  const minI32: i32 = -2147483648;
  const a: i8 = -128;
  const b: i8 = 127;
  const c: u8 = 255;
  const d: u32 = 0xffffffff;
  const e: i64 = 9223372036854775807;
  const f: i64 = -9223372036854775808;
  const g: u64 = 18446744073709551615;
  const hMax: f16 = 65504;
  const hTieEven: f16 = 1.00048828125;
  const hAboveTie: f16 = 1.000488281250000000000001;
  const hSubMin: f16 = 0.000000059604644775390625;
  const negUnderflow: f64 = -1e-400;
  const cv1: i8 = checked_i8_from_f64(negUnderflow);
  const cv2: u8 = wrap_u8_from_i32(def);
  const cv3: u32 = reinterpret_u32_from_f32(toF32(def));
  const cv4: u16 = f16ToU16Bits(hTieEven);
  const cv5: u16 = f16ToU16Bits(hAboveTie);
  const cv6: u16 = f16ToU16Bits(hSubMin);
  const cv7: u16 = f16ToU16Bits(hMax);
  return minI32 + toI32(a) + toI32(b) + toI32(c) + wrapI32(d) + wrapI32(e) + wrapI32(f) + wrapI32(g) + toI32(cv1) + toI32(cv2) + wrapI32(cv3) + toI32(cv4) + toI32(cv5) + toI32(cv6) + toI32(cv7);
}
`
	resp := compileHirTest(t, inputFile{Path: "/src/main.ts", Content: src})
	if resp.Status != "ok" {
		t.Fatalf("expected ok, got error: %+v", resp.Diagnostics)
	}
	var fn *tsfgHirFunction
	for i := range resp.Program.Functions {
		if resp.Program.Functions[i].Name == "intBounds" {
			fn = &resp.Program.Functions[i]
			break
		}
	}
	if fn == nil {
		t.Fatalf("missing intBounds function")
	}

	// Verify exact var types and exact IEEE f16 direct-from-decimal bit patterns (no double-rounding!)
	vars := map[string]tsfgHirStmt{}
	for _, st := range fn.Body {
		if st.Kind == "var" {
			vars[st.Name] = st
		}
	}
	if vars["def"].Type != "i32" || vars["def"].Expr.IntVal != "2147483647" {
		t.Fatalf("untyped int default wrong: %+v", vars["def"])
	}
	if vars["minI32"].Expr.IntVal != "-2147483648" {
		t.Fatalf("minI32 wrong: %+v", vars["minI32"])
	}
	if vars["g"].Expr.IntVal != "18446744073709551615" {
		t.Fatalf("u64 max wrong: %+v", vars["g"])
	}
	if vars["hMax"].Expr.FloatBits != "7bff" {
		t.Fatalf("f16 max bits expected 7bff, got %s", vars["hMax"].Expr.FloatBits)
	}
	if vars["hTieEven"].Expr.FloatBits != "3c00" {
		t.Fatalf("f16 exact tie-to-even expected 3c00, got %s", vars["hTieEven"].Expr.FloatBits)
	}
	if vars["hAboveTie"].Expr.FloatBits != "3c01" {
		t.Fatalf("f16 above-tie expected 3c01 (direct from decimal, no double-rounding), got %s", vars["hAboveTie"].Expr.FloatBits)
	}
	if vars["hSubMin"].Expr.FloatBits != "0001" {
		t.Fatalf("f16 smallest subnormal expected 0001, got %s", vars["hSubMin"].Expr.FloatBits)
	}
	if vars["negUnderflow"].Expr.FloatBits != "8000000000000000" {
		t.Fatalf("f64 negative underflow expected -0.0 (8000000000000000), got %s", vars["negUnderflow"].Expr.FloatBits)
	}
	if vars["cv1"].Expr.Kind != "convert" || vars["cv1"].Expr.ConvKind != "checked" {
		t.Fatalf("expected checked convert node, got %+v", vars["cv1"].Expr)
	}

	// 2. Negative literal range, f16 overflow, implicit conversion, `as` numeric cast, shift count type.
	negCases := []struct {
		name     string
		code     string
		wantCode string
	}{
		{"i32_overflow", `export function f(): i32 { return 2147483648; }`, "r01-d-integer-range"},
		{"i32_hex_overflow", `export function f(): i32 { return 0xffffffff; }`, "r01-d-integer-range"},
		{"i8_overflow", `export function f(): i8 { return 128; }`, "r01-d-integer-range"},
		{"u8_negative", `export function f(): u8 { return -1; }`, "r01-d-integer-range"},
		{"f16_overflow", `export function f(): f16 { return 65520; }`, "r01-d-float-overflow"},
		{"default_i32_to_f64", `export function f(): f64 { const x = 1; return x; }`, "r01-d-scalar-type"},
		{"mix_i32_f32", `export function f(a: i32, b: f32): f32 { return a + b; }`, "r01-d-scalar-type"},
		{"as_numeric_cast", `export function f(x: f64): i8 { return x as i8; }`, "r01-d-scalar-type"},
		{"bool_to_i32", `export function f(): i32 { const b: bool = true; const x: i32 = b; return x; }`, "r01-d-scalar-type"},
		{"shift_bool_count", `export function f(): i32 { const c: bool = true; return 1 << c; }`, "r01-d-shift-count-type"},
		{"shift_u32_count", `export function f(c: u32): i32 { return 1 << c; }`, "r01-d-shift-count-type"},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			r := compileHirTest(t, inputFile{Path: "/src/neg.ts", Content: tc.code})
			if r.Status != "error" {
				t.Fatalf("case %s: expected error %s, got ok", tc.name, tc.wantCode)
			}
			found := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.wantCode {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("case %s: expected diagnostic %s, got %+v", tc.name, tc.wantCode, r.Diagnostics)
			}
		})
	}

	// 3. User-defined function shadowing `checked_i8_from_f64` must call user function, NOT builtin conversion!
	shadowSrc := `
function checked_i8_from_f64(x: f64): i8 { return 42; }
export function entry(x: f64): i8 { return checked_i8_from_f64(x); }
`
	sr := compileHirTest(t, inputFile{Path: "/src/shadow.ts", Content: shadowSrc})
	if sr.Status != "ok" {
		t.Fatalf("shadow failed: %+v", sr.Diagnostics)
	}
	for _, f := range sr.Program.Functions {
		if f.Name == "entry" {
			if len(f.Body) != 1 || f.Body[0].Expr.Kind != "call" {
				t.Fatalf("shadowed conversion should lower to user 'call', got %+v", f.Body[0].Expr)
			}
		}
	}
}

func TestTsfgHirAstProhibitionsNoFalsePositives(t *testing.T) {
	// Strings & comments containing forbidden words MUST pass!
	cleanSrc := `
// any eval Function Proxy __proto__ delete == != with
export function safe(): string {
  const s = "any eval Function Proxy __proto__ delete == != Object.setPrototypeOf";
  return s;
}
`
	if r := compileHirTest(t, inputFile{Path: "/src/safe.ts", Content: cleanSrc}); r.Status != "ok" {
		t.Fatalf("strings/comments should not trigger AST prohibitions: %+v", r.Diagnostics)
	}

	prohibited := []struct {
		name string
		file inputFile
		code string
	}{
		{"js_file", inputFile{Path: "/src/a.js", Content: `export const x = 1;`}, "r01-forbid-js-file"},
		{"any_type", inputFile{Path: "/src/a.ts", Content: `export function f(x: any): i32 { return 1; }`}, "r01-forbid-any"},
		{"eval_call", inputFile{Path: "/src/a.ts", Content: `export function f(): i32 { eval("1"); return 1; }`}, "r01-forbid-eval"},
		{"new_proxy", inputFile{Path: "/src/a.ts", Content: `export function f(): i32 { const p = new Proxy({}, {}); return p ? 1 : 0; }`}, "r01-forbid-proxy"},
		{"loose_eq", inputFile{Path: "/src/a.ts", Content: `export function f(a: i32, b: i32): bool { return a == b; }`}, "r01-forbid-loose-eq"},
		{"delete_op", inputFile{Path: "/src/a.ts", Content: `export function f(o: { a?: i32 }): i32 { delete o.a; return 1; }`}, "r01-forbid-delete"},
		{"set_proto", inputFile{Path: "/src/a.ts", Content: `export function f(o: { a: i32 }): i32 { Object.setPrototypeOf(o, null); return 1; }`}, "r01-forbid-proto"},
		{"js_import", inputFile{Path: "/src/a.ts", Content: `import { x } from "./b.js"; export function f(): i32 { return 1; }`}, "r01-forbid-js-import"},
	}
	for _, tc := range prohibited {
		t.Run(tc.name, func(t *testing.T) {
			r := compileHirTest(t, tc.file)
			if r.Status != "error" {
				t.Fatalf("expected error %s, got ok", tc.code)
			}
			ok := false
			for _, d := range r.Diagnostics {
				if d.Code == tc.code {
					ok = true
					break
				}
			}
			if !ok {
				t.Fatalf("expected code %s, got %+v", tc.code, r.Diagnostics)
			}
		})
	}
}

func TestTsfgHirFullLanguageOopGenericsClosuresModulesKernels(t *testing.T) {
	mathMod := inputFile{
		Path: "/src/math.ts",
		Content: `
export let globalHits: i32 = 0;

export interface Scorer {
  score(): i32;
}

export class BaseEntity implements Scorer {
  constructor(public base: i32) {}
  score(): i32 {
    globalHits = globalHits + 1;
    return this.base;
  }
}

export class DerivedEntity extends BaseEntity {
  private _bonus: i32;
  constructor(base: i32, bonus: i32) {
    super(base);
    this._bonus = bonus;
  }
  get bonus(): i32 { return this._bonus; }
  set bonus(v: i32) { this._bonus = v; }
  override score(): i32 {
    return super.score() + this._bonus;
  }
}

export class AltScorer implements Scorer {
  constructor(public v: i32) {}
  score(): i32 { return this.v * 2; }
}

export class Box<T> {
  constructor(public value: T) {}
  get(): T { return this.value; }
}

export function head<T>(xs: T[]): T {
  return xs[0];
}
`,
	}

	mainMod := inputFile{
		Path: "/src/main.ts",
		Content: `
import { BaseEntity, DerivedEntity, AltScorer, Scorer, Box, head, globalHits } from "./math";

@value
export class Vec2 {
  x: f32 = 0.0;
  y: f32 = 0.0;
}

@component
export class Position {
  x: f32 = 0.0;
  y: f32 = 0.0;
}

@component
export class Velocity {
  vx: f32 = 0.0;
  vy: f32 = 0.0;
}

@system
export function integrate(q: Query<[Write<Position>, Read<Velocity>]>, dt: f32): void {
  for (const [pos, vel] of q) {
    pos.x = pos.x + vel.vx * dt;
    pos.y = pos.y + vel.vy * dt;
  }
}

@gpu_kernel({ workgroupSize: 64 })
export function saxpy(a: f32, x: StorageReadBuffer<f32>, y: StorageBuffer<f32>): void {
  const idx = gpuGlobalInvocationIdX();
  y[idx] = a * x[idx] + y[idx];
}

@abi
export function abiSum(v: Vec2): f32 {
  return v.x + v.y;
}

export function runAll(): i32 {
  const s1: Scorer = new DerivedEntity(10, 5);
  const s2: Scorer = new AltScorer(7);
  const b = new Box<i32>(12);
  const arr: i32[] = [1, 2, 3];
  const h = head(arr);
  const fns: Array<() => i32> = [];
  for (let i: i32 = 0; i < 3; i = i + 1) {
    fns.push(() => i + h);
  }
  const rs = readSpan(arr, 0, 3);
  const first = rs[0];
  const ms = mutSpan(arr, 0, 3);
  ms[0] = first + 1;
  const sv = stringView("hello");
  const back = stringFromUtf8(sv);
  const m = new Map<string, i32>();
  m.set(back, b.get());
  return s1.score() + s2.score() + globalHits + (m.get("hello") ?? 0);
}
`,
	}

	resp := compileHirTest(t, mainMod, mathMod)
	if resp.Status != "ok" {
		t.Fatalf("full language compile failed: %+v", resp.Diagnostics)
	}
	prog := resp.Program
	if prog.SchemaVersion != "tsfg.hir.v1" {
		t.Fatalf("unexpected schemaVersion: %s", prog.SchemaVersion)
	}
	if len(prog.InitOrder) != 2 || !strings.Contains(prog.InitOrder[0], "math.ts") {
		t.Fatalf("expected math.ts initialized before main.ts, got %+v", prog.InitOrder)
	}
	if prog.StaticSchemaHash == "" || prog.AbiHash == "" {
		t.Fatalf("missing contract hashes: schema=%q abi=%q", prog.StaticSchemaHash, prog.AbiHash)
	}

	// Verify multi-class interface dispatch includes BaseEntity, DerivedEntity, AltScorer!
	var scorerTD *tsfgHirTypeDecl
	var boxI32Found, vec2Found, posFound bool
	for i := range prog.Types {
		td := &prog.Types[i]
		if td.Name == "Scorer" && td.Kind == "interface" {
			scorerTD = td
		}
		if strings.HasPrefix(td.Name, "Box__i32") {
			boxI32Found = true
		}
		if td.Name == "Vec2" && td.Kind == "value" {
			vec2Found = true
		}
		if td.Name == "Position" && td.Kind == "component" {
			posFound = true
		}
	}
	if scorerTD == nil || len(scorerTD.ImplementingID) < 3 {
		t.Fatalf("expected Scorer interface to have >=3 implementing classes, got %+v", scorerTD)
	}
	if !boxI32Found {
		t.Fatalf("expected monomorphized Box__i32 class in types")
	}
	if !vec2Found || !posFound {
		t.Fatalf("expected @value Vec2 and @component Position in types")
	}

	// Verify generic function monomorphization (`head__i32`), @system, @gpu_kernel, @abi, closure FreshEnv & CaptureLayoutHash, and transitive effects!
	var headFound, sysFound, gpuFound, abiFound, closureFound, runAllFound bool
	for _, fn := range prog.Functions {
		switch {
		case strings.HasPrefix(fn.Name, "head__i32"):
			headFound = true
		case fn.Name == "integrate":
			sysFound = fn.EcsSystem != nil && len(fn.EcsSystem.Accesses) == 2 &&
				fn.EcsSystem.Accesses[0].Access == "write" && fn.EcsSystem.Accesses[0].Component == "Position" &&
				fn.EcsSystem.Accesses[1].Access == "read" && fn.EcsSystem.Accesses[1].Component == "Velocity"
		case fn.Name == "saxpy":
			gpuFound = fn.GpuKernel != nil && fn.GpuKernel.WorkgroupSize == 64 && len(fn.GpuKernel.Bindings) == 3 &&
				fn.GpuKernel.Bindings[0].AddressSpace == "uniform" &&
				fn.GpuKernel.Bindings[1].AddressSpace == "storage_readonly" &&
				fn.GpuKernel.Bindings[2].AddressSpace == "storage_readwrite"
		case fn.Name == "abiSum":
			abiFound = fn.IsAbi && fn.SignatureHash != ""
		case fn.Kind == "closure":
			closureFound = len(fn.Captures) >= 2 && fn.CaptureLayoutHash != ""
		case fn.Name == "runAll":
			runAllFound = true
			hasWriteGlobal := false
			for _, eff := range fn.Effects {
				if eff == "write:globalHits" {
					hasWriteGlobal = true
				}
			}
			if !hasWriteGlobal {
				t.Fatalf("expected transitive effect write:globalHits on runAll, got %+v", fn.Effects)
			}
		}
	}
	if !headFound || !sysFound || !gpuFound || !abiFound || !closureFound || !runAllFound {
		t.Fatalf("missing expected HIR items: head=%v sys=%v gpu=%v abi=%v closure=%v runAll=%v",
			headFound, sysFound, gpuFound, abiFound, closureFound, runAllFound)
	}
}

func TestTsfgLspV1RealTypeCheckerAndServeMode(t *testing.T) {
	files := map[string]string{
		"/src/pkg.d.ts": `export declare function pkgCompute(a: i32, b: f32): i32;`,
		"/src/lib.ts": `
@component
export class Pos {
  x: f32 = 0.0;
  y: f32 = 0.0;
}
export function helper(n: i32): i32 { return n + 1; }
`,
		"/src/main.ts": `
import { Pos, helper } from "./lib";
import { pkgCompute } from "./pkg";

export function compute(p: Pos, k: i32): i32 {
  const a = helper(k);
  const b = pkgCompute(a, p.x);
  return b;
}
`,
	}

	// 1. Diagnostics with hot-reload signature change warning
	diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action:         "diagnostics",
		File:           "/src/main.ts",
		Files:          files,
		PrevSignatures: map[string]string{"compute": "(Pos)=>i32"},
	})
	if diagResp.Status != "ok" {
		t.Fatalf("diagnostics failed: %+v", diagResp)
	}
	foundHotWarn := false
	for _, d := range diagResp.Diagnostics {
		if d.Code == "r09-hot-reload-signature-change" && d.Severity == 2 {
			foundHotWarn = true
		} else if d.Severity == 1 {
			t.Fatalf("unexpected error diagnostic on clean main.ts: %+v", d)
		}
	}
	if !foundHotWarn {
		t.Fatalf("expected hot-reload signature change warning, got %+v", diagResp.Diagnostics)
	}

	// 2. Hover on `helper` call in main.ts (line 5, col 14)
	hoverResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action: "hover", File: "/src/main.ts", Files: files, Line: 5, Character: 14,
	})
	if hoverResp.Hover == nil || !strings.Contains(hoverResp.Hover.Contents, "helper") {
		t.Fatalf("expected hover on helper, got %+v", hoverResp.Hover)
	}

	// 3. Cross-file & .tpkg .d.ts Definition on `pkgCompute` (line 6, col 14)
	defResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action: "definition", File: "/src/main.ts", Files: files, Line: 6, Character: 14,
	})
	if defResp.Definition == nil || !strings.HasSuffix(defResp.Definition.File, "/pkg.d.ts") {
		t.Fatalf("expected definition in /src/pkg.d.ts, got %+v", defResp.Definition)
	}

	// 4. Real TypeChecker dot-member Completion on `p.`
	compFiles := map[string]string{
		"/src/lib.ts":  files["/src/lib.ts"],
		"/src/main.ts": "import { Pos } from \"./lib\";\nexport function f(p: Pos): f32 { return p. }\n",
	}
	compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action: "completion", File: "/src/main.ts", Files: compFiles, Line: 1, Character: 42,
	})
	hasX, hasY := false, false
	for _, it := range compResp.Completions {
		if it.Label == "x" {
			hasX = true
		}
		if it.Label == "y" {
			hasY = true
		}
	}
	if !hasX || !hasY {
		t.Fatalf("expected TypeChecker member completions x,y on Pos, got %+v", compResp.Completions)
	}

	// 5. SignatureHelp on `pkgCompute(a, p.x)` (line 6, col 27 -> activeParameter 1)
	sigResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action: "signatureHelp", File: "/src/main.ts", Files: files, Line: 6, Character: 27,
	})
	if sigResp.SignatureHelp == nil || len(sigResp.SignatureHelp.Signatures) == 0 || sigResp.SignatureHelp.ActiveParameter != 1 {
		t.Fatalf("expected signatureHelp with activeParameter=1, got %+v", sigResp.SignatureHelp)
	}

	// 6. Cross-file References for `helper`
	refResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
		Action: "references", File: "/src/main.ts", Files: files, Line: 5, Character: 14,
	})
	if len(refResp.References) < 2 {
		t.Fatalf("expected >=2 cross-file references to helper, got %+v", refResp.References)
	}

	// 7. Persistent NDJSON `--serve` mode
	req1, _ := json.Marshal(tsfgLspRequest{Action: "documentSymbol", File: "/src/main.ts", Files: files})
	req2, _ := json.Marshal(tsfgLspRequest{Action: "hover", File: "/src/main.ts", Files: files, Line: 5, Character: 14})
	inBuf := bytes.NewBufferString(string(req1) + "\n" + string(req2) + "\n")
	var outBuf bytes.Buffer
	if err := runTsfgLspV1(context.Background(), inBuf, &outBuf, true); err != nil {
		t.Fatalf("serve mode error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 NDJSON responses in serve mode, got %d: %s", len(lines), outBuf.String())
	}
}
