// SPDX-License-Identifier: Apache-2.0
// Tests for N2 unified single-pass module-graph+HIR intake, TSFGIPC1 framing, error resilience, and warm latency.
package daemon_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/daemon"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func TestUnifiedIntakeModuleGraphRulesAndPackageDts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.ts"), []byte("export const s: i32 = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	depPath := filepath.Join(dir, "sub", "dep.ts")
	if err := os.MkdirAll(filepath.Dir(depPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(depPath, []byte("export function mul(a: i32, b: i32): i32 { return a * b; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "main.ts")
	if err := os.WriteFile(mainPath, []byte(`
import { mul } from "./sub/dep";
export function entry(x: i32): i32 { return mul(x, hostScale(2)); }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := daemon.NewIsolatedEngine(256, 32*1024*1024)

	// 1. Valid unified intake with packageDts and FlagIncludeModuleGraph + FlagEmitTimings.
	resp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		ProjectRoot: dir,
		RootFile:    mainPath,
		Target:      "windows-x86_64-msvc",
		PackageDts: []daemon.PackageDtsInput{{
			Path:    "/__tpkg__/host/index.d.ts",
			Content: "declare function hostScale(v: i32): i32;\n",
		}},
	}, daemon.FlagEmitTimings|daemon.FlagIncludeModuleGraph)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok unified compile, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}
	if resp.RootVirtualPath != "/src/main.ts" || len(resp.ImportOrder) != 2 || resp.ImportOrder[0] != "/src/sub/dep.ts" || resp.ImportOrder[1] != "/src/main.ts" {
		t.Fatalf("unexpected module graph metadata: root=%q order=%v", resp.RootVirtualPath, resp.ImportOrder)
	}
	if resp.TimingsMs == nil || resp.TimingsMs.Total < 0 {
		t.Fatalf("expected timingsMs when FlagEmitTimings is set")
	}

	// 2. Overlay overrides disk content & adds unsaved module without touching disk.
	ovResp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		ProjectRoot: dir,
		RootFile:    mainPath,
		Overlays: []daemon.OverlayInput{
			{Path: filepath.Join(dir, "virtual_mod.ts"), Content: "export const bonus: i32 = 7;\n"},
			{Path: mainPath, Content: `import { bonus } from "./virtual_mod"; export function entry(): i32 { return bonus; }`},
		},
	}, 0)
	if ovResp.Status != "ok" || ovResp.Program == nil {
		t.Fatalf("expected ok overlay compile, got diags=%+v", ovResp.Diagnostics)
	}

	// 3. r01-forbid-js-file
	jsRoot := filepath.Join(dir, "bad.js")
	jsResp := eng.CompileUnified(t.Context(), daemon.CompileRequest{ProjectRoot: dir, RootFile: jsRoot}, 0)
	if jsResp.Status != "error" || len(jsResp.Diagnostics) == 0 || jsResp.Diagnostics[0].Code != "r01-forbid-js-file" {
		t.Fatalf("expected r01-forbid-js-file, got %+v", jsResp.Diagnostics)
	}

	// 4. r01-forbid-js-import
	jsImpResp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		ProjectRoot: dir,
		RootFile:    mainPath,
		Overlays:    []daemon.OverlayInput{{Path: mainPath, Content: `import { x } from "./foo.js"; export const y: i32 = x;`}},
	}, 0)
	if jsImpResp.Status != "error" || len(jsImpResp.Diagnostics) == 0 || jsImpResp.Diagnostics[0].Code != "r01-forbid-js-import" {
		t.Fatalf("expected r01-forbid-js-import, got %+v", jsImpResp.Diagnostics)
	}

	// 5. r05-module-not-found (via deleted overlay tombstone)
	notFoundResp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		ProjectRoot: dir,
		RootFile:    mainPath,
		Overlays:    []daemon.OverlayInput{{Path: depPath, Deleted: true}},
	}, 0)
	if notFoundResp.Status != "error" || len(notFoundResp.Diagnostics) == 0 || notFoundResp.Diagnostics[0].Code != "r05-module-not-found" {
		t.Fatalf("expected r05-module-not-found, got %+v", notFoundResp.Diagnostics)
	}

	// 6. r05-module-escape
	relOut, err := filepath.Rel(dir, filepath.Join(outsideDir, "secret"))
	if err == nil {
		spec := filepath.ToSlash(relOut)
		if len(spec) > 0 && spec[0] != '.' {
			spec = "./" + spec
		}
		escResp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
			ProjectRoot: dir,
			RootFile:    mainPath,
			Overlays:    []daemon.OverlayInput{{Path: mainPath, Content: fmt.Sprintf(`import { s } from %q; export const r: i32 = s;`, spec)}},
		}, 0)
		if escResp.Status != "error" || len(escResp.Diagnostics) == 0 || escResp.Diagnostics[0].Code != "r05-module-escape" {
			t.Fatalf("expected r05-module-escape for %q, got %+v", spec, escResp.Diagnostics)
		}
	}
}

func TestFramingOversizedMalformedAndGracefulShutdown(t *testing.T) {
	t.Parallel()
	srv := &daemon.Server{Engine: daemon.NewIsolatedEngine(128, 16*1024*1024)}

	// 1. Oversized frame (> 128 MiB) must stream-discard without OOM and keep connection synchronized for subsequent Ping + Shutdown.
	const oversizedLen uint32 = daemon.MaxFramePayloadBytes + 64
	var oversizeHdr [daemon.FrameHeaderSize]byte
	copy(oversizeHdr[0:8], daemon.FrameMagic)
	binary.LittleEndian.PutUint16(oversizeHdr[8:10], daemon.OpCompileHirJson)
	binary.LittleEndian.PutUint16(oversizeHdr[10:12], 0)
	binary.LittleEndian.PutUint32(oversizeHdr[12:16], oversizedLen)

	var tail bytes.Buffer
	_ = daemon.WriteFrame(&tail, daemon.OpPing, 0, nil)
	_ = daemon.WriteFrame(&tail, daemon.OpShutdown, 0, nil)

	streamIn := io.MultiReader(
		bytes.NewReader(oversizeHdr[:]),
		io.LimitReader(zeroReader{}, int64(oversizedLen)),
		&tail,
	)
	var streamOut bytes.Buffer
	if err := srv.ServeStream(t.Context(), streamIn, &streamOut); err != nil {
		t.Fatalf("ServeStream failed on oversized frame: %v", err)
	}
	outR := bytes.NewReader(streamOut.Bytes())
	fErr, err := daemon.ReadFrame(outR)
	if err != nil || fErr.Flags&daemon.FlagError == 0 || fErr.Op != daemon.OpCompileHirJson {
		t.Fatalf("expected error frame for oversized payload, got frame=%+v err=%v", fErr, err)
	}
	var errResp schema.Response
	if err := json.Unmarshal(fErr.Payload, &errResp); err != nil || len(errResp.Diagnostics) == 0 || errResp.Diagnostics[0].Code != "r01-d-input" {
		t.Fatalf("expected r01-d-input diagnostic, got %+v err=%v", errResp, err)
	}
	fPing, err := daemon.ReadFrame(outR)
	if err != nil || fPing.Op != daemon.OpPing || fPing.Flags != 0 {
		t.Fatalf("stream desynchronized after oversized frame discard: frame=%+v err=%v", fPing, err)
	}
	fShut, err := daemon.ReadFrame(outR)
	if err != nil || fShut.Op != daemon.OpShutdown || fShut.Flags != 0 {
		t.Fatalf("expected clean shutdown frame, got frame=%+v err=%v", fShut, err)
	}

	// 2. Bad magic emits error frame and exits cleanly.
	var badOut bytes.Buffer
	if err := srv.ServeStream(t.Context(), bytes.NewReader([]byte("BADMAGIC01234567")), &badOut); err != nil {
		t.Fatalf("ServeStream returned error on bad magic: %v", err)
	}
	badF, err := daemon.ReadFrame(bytes.NewReader(badOut.Bytes()))
	if err != nil || badF.Flags&daemon.FlagError == 0 {
		t.Fatalf("expected FlagError response on bad magic, got frame=%+v err=%v", badF, err)
	}

	// 3. Unknown opcode & malformed JSON keep stream alive until clean EOF.
	var mixedIn bytes.Buffer
	_ = daemon.WriteFrame(&mixedIn, 999, 0, []byte("ignored"))
	_ = daemon.WriteFrame(&mixedIn, daemon.OpCompileHirJson, 0, []byte("{bad json"))
	_ = daemon.WriteFrame(&mixedIn, daemon.OpInvalidatePaths, 0, []byte(`{"clearAll":true}`))
	var mixedOut bytes.Buffer
	if err := srv.ServeStream(t.Context(), &mixedIn, &mixedOut); err != nil {
		t.Fatalf("ServeStream failed on mixed stream: %v", err)
	}
	mr := bytes.NewReader(mixedOut.Bytes())
	u1, err := daemon.ReadFrame(mr)
	if err != nil || u1.Flags&daemon.FlagError == 0 {
		t.Fatalf("expected error frame for unknown op, got %+v err=%v", u1, err)
	}
	u2, err := daemon.ReadFrame(mr)
	if err != nil || u2.Flags&daemon.FlagError == 0 {
		t.Fatalf("expected error frame for malformed json, got %+v err=%v", u2, err)
	}
	u3, err := daemon.ReadFrame(mr)
	if err != nil || u3.Op != daemon.OpInvalidatePaths || u3.Flags != 0 {
		t.Fatalf("expected ok invalidate frame after errors, got %+v err=%v", u3, err)
	}
}

func TestWarmIncrementalLatencyAndConcurrentRaceSafety(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ts")
	depPath := filepath.Join(dir, "helper.ts")
	if err := os.WriteFile(depPath, []byte("export function add(a: i32, b: i32): i32 { return a + b; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte("import { add } from './helper';\nexport function run(x: i32): i32 { return add(x, 1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := daemon.NewIsolatedEngine(1024, 64*1024*1024)
	srv := &daemon.Server{Engine: eng}

	// Warm up process prelude singleton + helper.ts disk/parse cache over full duplex io.Pipe!
	clientToSrvR, clientToSrvW := io.Pipe()
	srvToClientR, srvToClientW := io.Pipe()
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- srv.ServeStream(t.Context(), clientToSrvR, srvToClientW)
		_ = srvToClientW.Close()
	}()

	callCompile := func(overlayVal int) (daemon.CompileResponse, time.Duration) {
		req := daemon.CompileRequest{
			ProjectRoot: dir,
			RootFile:    mainPath,
			Target:      "windows-x86_64-msvc",
			Overlays: []daemon.OverlayInput{{
				Path:    mainPath,
				Content: fmt.Sprintf("import { add } from './helper';\nexport function run(x: i32): i32 { return add(x, %d); }\n", overlayVal),
			}},
		}
		rawReq, err := json.Marshal(req, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := daemon.WriteFrame(clientToSrvW, daemon.OpCompileHirJson, daemon.FlagEmitTimings, rawReq); err != nil {
			t.Fatal(err)
		}
		respFrame, err := daemon.ReadFrame(srvToClientR)
		elapsed := time.Since(start)
		if err != nil || respFrame.Flags&daemon.FlagError != 0 {
			t.Fatalf("compile frame failed: frame=%+v err=%v", respFrame, err)
		}
		var out daemon.CompileResponse
		if err := json.Unmarshal(respFrame.Payload, &out); err != nil {
			t.Fatal(err)
		}
		if out.Status != "ok" || out.Program == nil {
			t.Fatalf("compile failed: status=%s diags=%+v", out.Status, out.Diagnostics)
		}
		return out, elapsed
	}

	// Warm-up passes (populates prelude singleton + helper.ts cache + JIT/allocator warmup).
	for i := range 3 {
		callCompile(i)
	}

	const samples = 25
	durations := make([]time.Duration, samples)
	for i := range samples {
		_, d := callCompile(100 + i)
		durations[i] = d
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	median := durations[samples/2]
	minD := durations[0]
	maxD := durations[samples-1]
	t.Logf("warm incremental single-module TSFGIPC1 roundtrip latency (n=%d): min=%v median=%v max=%v", samples, minD, median, maxD)

	// Send OpShutdown and ensure ServeStream exits cleanly with zero hanging goroutines.
	if err := daemon.WriteFrame(clientToSrvW, daemon.OpShutdown, 0, nil); err != nil {
		t.Fatal(err)
	}
	shutFrame, err := daemon.ReadFrame(srvToClientR)
	if err != nil || shutFrame.Op != daemon.OpShutdown {
		t.Fatalf("expected shutdown ack, got %+v err=%v", shutFrame, err)
	}
	_ = clientToSrvW.Close()
	if err := <-srvDone; err != nil {
		t.Fatalf("ServeStream exited with error: %v", err)
	}

	// Verify concurrent Engine.CompileUnified calls under -race.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			r := eng.CompileUnified(t.Context(), daemon.CompileRequest{
				ProjectRoot: dir,
				RootFile:    mainPath,
				Overlays: []daemon.OverlayInput{{
					Path:    mainPath,
					Content: fmt.Sprintf("import { add } from './helper';\nexport function run(x: i32): i32 { return add(x, %d); }\n", id),
				}},
			}, 0)
			if r.Status != "ok" {
				t.Errorf("goroutine %d failed: %+v", id, r.Diagnostics)
			}
		}(g)
	}
	wg.Wait()

	// Note: under `-race` instrumentation Go binaries run ~5-10x slower; enforce strict `< 5 ms` when not under race detector.
	if !isRaceEnabled() && median >= 5*time.Millisecond {
		t.Fatalf("warm incremental single-module median latency %v exceeded 5ms target (min=%v max=%v, GOMAXPROCS=%d)",
			median, minD, maxD, runtime.GOMAXPROCS(0))
	}
}

func TestServeNativeCompileHirBinOp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ts")
	if err := os.WriteFile(mainPath, []byte("export function add(a: i32, b: i32): i32 { return a + b; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := daemon.NewServer()
	reqBytes, err := json.Marshal(daemon.CompileRequest{ProjectRoot: dir, RootFile: mainPath}, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	var in bytes.Buffer
	_ = daemon.WriteFrame(&in, daemon.OpCompileHirBin, 0, reqBytes)
	_ = daemon.WriteFrame(&in, daemon.OpShutdown, 0, nil)
	var out bytes.Buffer
	if err := srv.ServeStream(t.Context(), &in, &out); err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(out.Bytes())
	f1, err := daemon.ReadFrame(r)
	if err != nil || f1.Op != daemon.OpCompileHirBin || f1.Flags&daemon.FlagError != 0 {
		t.Fatalf("expected clean OpCompileHirBin response, got frame=%+v err=%v", f1, err)
	}
	if len(f1.Payload) < binhir.HeaderBytes || string(f1.Payload[:8]) != binhir.Magic {
		t.Fatalf("expected TSFGHIR2 magic in payload, got len=%d", len(f1.Payload))
	}
}

func TestExternalUntrustedSHA256CannotPoisonParseCache(t *testing.T) {
	t.Parallel()
	const filePath = "/src/cache_poison_regression.ts"
	srcA := "export function answer(): i32 { return 1; }\n"
	srcB := "export function answer(): i32 { return 2 + 40; }\n"
	sumA := sha256.Sum256([]byte(srcA))
	staleSHA := "sha256:" + hex.EncodeToString(sumA[:])

	// 1. hir.CompileWithConfig (DefaultWarmConfig vs ColdSingleThreadedConfig)
	reqA := schema.Request{
		RootFile: filePath,
		Files:    []schema.InputFile{{Path: filePath, Content: srcA, SHA256: staleSHA}},
	}
	reqBStale := schema.Request{
		RootFile: filePath,
		Files:    []schema.InputFile{{Path: filePath, Content: srcB, SHA256: staleSHA}},
	}
	warmA := hir.CompileV1WithConfig(t.Context(), reqA, cache.DefaultWarmConfig())
	if warmA.Status != "ok" {
		t.Fatalf("warmA failed: %+v", warmA.Diagnostics)
	}
	warmB := hir.CompileV1WithConfig(t.Context(), reqBStale, cache.DefaultWarmConfig())
	coldB := hir.CompileV1WithConfig(t.Context(), reqBStale, cache.ColdSingleThreadedConfig())
	warmBJSON, err := json.Marshal(warmB, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	coldBJSON, err := json.Marshal(coldB, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(warmBJSON, coldBJSON) {
		t.Fatalf("stale external SHA256 poisoned hir DefaultWarmConfig cache:\nwarm=%s\ncold=%s", string(warmBJSON), string(coldBJSON))
	}

	// 2. daemon.Engine.CompileUnified direct virtual-file mode (warm vs FlagStrictColdVerify)
	eng := daemon.NewEngine()
	uWarmA := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		RootFile: filePath,
		Files:    []schema.InputFile{{Path: filePath, Content: srcA, SHA256: staleSHA}},
	}, 0)
	if uWarmA.Status != "ok" {
		t.Fatalf("unified warmA failed: %+v", uWarmA.Diagnostics)
	}
	uWarmB := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		RootFile: filePath,
		Files:    []schema.InputFile{{Path: filePath, Content: srcB, SHA256: staleSHA}},
	}, 0)
	uColdB := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		RootFile: filePath,
		Files:    []schema.InputFile{{Path: filePath, Content: srcB, SHA256: staleSHA}},
	}, daemon.FlagStrictColdVerify)
	uWarmBJSON, err := json.Marshal(uWarmB, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	uColdBJSON, err := json.Marshal(uColdB, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(uWarmBJSON, uColdBJSON) {
		t.Fatalf("stale external SHA256 poisoned CompileUnified direct-files cache:\nwarm=%s\ncold=%s", string(uWarmBJSON), string(uColdBJSON))
	}

	// 3. daemon.RunHirBinV2 one-shot binary path
	rawReqB, err := json.Marshal(reqBStale, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	var binOut bytes.Buffer
	if err := daemon.RunHirBinV2(t.Context(), bytes.NewReader(rawReqB), &binOut); err != nil {
		t.Fatalf("RunHirBinV2 failed: %v", err)
	}
	expectedBin, err := binhir.EncodeResponse(coldB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(binOut.Bytes(), expectedBin) {
		t.Fatalf("RunHirBinV2 diverged from cold binary HIR under stale external SHA256 (got %d bytes, want %d bytes)", binOut.Len(), len(expectedBin))
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUnifiedIntakeTpkgPackageSourcesResolutionAndExportIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.ts")
	mainSrc := `
import { addScaled, VecBox } from "my_math";
import { Widget, main as uiMain } from "@dong/ui";
import { combined } from "a_pkg";

export { addScaled } from "my_math";

declare function host_add(a: i32, b: i32): i32;

export function main(x: i32): i32 {
  const b = new VecBox(x);
  const w = new Widget(b.value);
  return host_add(addScaled(w.id, 2 as i32), combined() + uiMain());
}
`
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	eng := daemon.NewIsolatedEngine(256, 32*1024*1024)
	resp := eng.CompileUnified(t.Context(), daemon.CompileRequest{
		ProjectRoot: dir,
		RootFile:    mainPath,
		Target:      "windows-x86_64-msvc",
		PackageDts: []daemon.PackageDtsInput{
			{
				Path:    "/node_modules/my_math/index.ts",
				Content: `export { addScaled, VecBox } from "./src/lib";`,
			},
			{
				Path: "/node_modules/my_math/src/lib.ts",
				Content: `import { scale } from "./ops";
export class VecBox {
  value: i32;
  constructor(v: i32) { this.value = v; }
}
export function addScaled(a: i32, b: i32): i32 { return scale(a) + b; }
export function hiddenDepHelper(): i32 { return 99 as i32; }
`,
			},
			{
				Path:    "/node_modules/my_math/src/ops.ts",
				Content: `export function scale(v: i32): i32 { return v * (3 as i32); }`,
			},
		},
		PackageSources: []daemon.PackageDtsInput{
			{
				Path: "/node_modules/@dong/ui/index.ts",
				Content: `export class Widget {
  id: i32;
  constructor(id: i32) { this.id = id; }
}
export function main(): i32 { return 5 as i32; }
`,
			},
			{
				Path: "/node_modules/a_pkg/index.ts",
				Content: `import { BASE } from "z_pkg";
export const OFFSET: i32 = BASE + (1 as i32);
export function combined(): i32 { return OFFSET; }
`,
			},
			{
				Path:    "/node_modules/z_pkg/index.ts",
				Content: `export const BASE: i32 = 41 as i32;`,
			},
		},
	}, daemon.FlagIncludeModuleGraph)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected clean .tpkg multi-package compile, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
	}

	// 1. Verify consumer exports do NOT get shadowed/polluted by /node_modules/ dep exports,
	// while explicitly re-exported `addScaled` IS exported.
	if got := resp.Program.Exports["main"]; got != "fn:/src/main.ts:main" {
		t.Fatalf("expected root export 'main' -> fn:/src/main.ts:main, got %q (all=%+v)", got, resp.Program.Exports)
	}
	if got := resp.Program.Exports["addScaled"]; got != "fn:/node_modules/my_math/src/lib.ts:addScaled" {
		t.Fatalf("expected re-exported 'addScaled' -> fn:/node_modules/my_math/src/lib.ts:addScaled, got %q", got)
	}
	if _, leaked := resp.Program.Exports["hiddenDepHelper"]; leaked {
		t.Fatalf("unexpected leaked dep export 'hiddenDepHelper' in Program.Exports: %+v", resp.Program.Exports)
	}

	fnByID := map[string]schema.Function{}
	for _, fn := range resp.Program.Functions {
		fnByID[fn.ID] = fn
	}
	if depMain, ok := fnByID["fn:/node_modules/@dong/ui/index.ts:main"]; !ok || depMain.Exported {
		t.Fatalf("expected @dong/ui main to exist with Exported=false, got ok=%v exported=%v", ok, depMain.Exported)
	}
	if hidden, ok := fnByID["fn:/node_modules/my_math/src/lib.ts:hiddenDepHelper"]; !ok || hidden.Exported {
		t.Fatalf("expected my_math hiddenDepHelper to exist with Exported=false, got ok=%v exported=%v", ok, hidden.Exported)
	}
	if rootMain, ok := fnByID["fn:/src/main.ts:main"]; !ok || !rootMain.Exported {
		t.Fatalf("expected consumer /src/main.ts:main to have Exported=true, got ok=%v exported=%v", ok, rootMain.Exported)
	}
	if reexp, ok := fnByID["fn:/node_modules/my_math/src/lib.ts:addScaled"]; !ok || !reexp.Exported {
		t.Fatalf("expected explicitly re-exported addScaled to have Exported=true, got ok=%v exported=%v", ok, reexp.Exported)
	}

	// 2. Verify host FFI emits extern:* while linked .tpkg calls emit fn:/node_modules/... (zero collision).
	var sawHostExtern, sawTpkgFn bool
	schema.WalkStmts(fnByID["fn:/src/main.ts:main"].Body, nil, func(e *schema.Expr) {
		if e.Kind == "call" && e.Target == "extern:/src/main.ts:host_add" && e.Name == "host_add" {
			sawHostExtern = true
		}
		if e.Kind == "call" && e.Target == "fn:/node_modules/my_math/src/lib.ts:addScaled" {
			sawTpkgFn = true
		}
	})
	if !sawHostExtern || !sawTpkgFn {
		t.Fatalf("expected both extern host_add and fn:/node_modules addScaled calls, got sawHostExtern=%v sawTpkgFn=%v", sawHostExtern, sawTpkgFn)
	}

	// 3. Verify topological InitOrder initializes z_pkg BEFORE a_pkg BEFORE /src/main.ts (reverse-alphabetical dep chain!).
	initIdx := map[string]int{}
	for i, id := range resp.Program.InitOrder {
		initIdx[id] = i
	}
	zIdx, okZ := initIdx["init:/node_modules/z_pkg/index.ts"]
	aIdx, okA := initIdx["init:/node_modules/a_pkg/index.ts"]
	opsIdx, okOps := initIdx["init:/node_modules/my_math/src/ops.ts"]
	libIdx, okLib := initIdx["init:/node_modules/my_math/src/lib.ts"]
	mIdx, okM := initIdx["init:/src/main.ts"]
	if !okZ || !okA || !okOps || !okLib || !okM || !(zIdx < aIdx && aIdx < mIdx && opsIdx < libIdx && libIdx < mIdx) {
		t.Fatalf("expected topological InitOrder z_pkg(%d) < a_pkg(%d) < main(%d) and ops(%d) < lib(%d) < main(%d), got InitOrder=%v",
			zIdx, aIdx, mIdx, opsIdx, libIdx, mIdx, resp.Program.InitOrder)
	}

	// 4. Verify TSFGHIR2 binary encoding succeeds cleanly.
	if bin, err := binhir.EncodeResponse(schema.Response{Status: "ok", Program: resp.Program}); err != nil || len(bin) == 0 {
		t.Fatalf("expected clean TSFGHIR2 encoding for multi-package program, err=%v len=%d", err, len(bin))
	}
}
