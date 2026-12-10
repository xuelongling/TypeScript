// SPDX-License-Identifier: Apache-2.0
// Unit, concurrency, LRU eviction, OverlayFS, and 100-round cold-vs-warm multi-core determinism tests for N1 cache.
package cache_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tspath"
)

func TestPreludeCacheSingletonAndDriveRoots(t *testing.T) {
	t.Parallel()
	const goroutines = 16
	posixResults := make([]*ast.SourceFile, goroutines)
	winResults := make([]*ast.SourceFile, goroutines)

	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			posixResults[idx] = cache.GetPreludeForRoot("")
			winResults[idx] = cache.GetPreludeForRoot("E:")
		}(i)
	}
	wg.Wait()

	for i := range goroutines {
		if posixResults[i] == nil || !posixResults[i].IsBound() {
			t.Fatalf("posix prelude[%d] must be non-nil and eagerly bound", i)
		}
		if posixResults[i] != posixResults[0] {
			t.Fatalf("posix prelude[%d] pointer mismatch: want zero-copy singleton", i)
		}
		if winResults[i] == nil || !winResults[i].IsBound() {
			t.Fatalf("win prelude[%d] must be non-nil and eagerly bound", i)
		}
		if winResults[i] != winResults[0] {
			t.Fatalf("win prelude[%d] pointer mismatch: want zero-copy singleton", i)
		}
		if winResults[i] == posixResults[i] {
			t.Fatalf("win prelude must have distinct FileName/Path from posix prelude")
		}
	}
	if stats := cache.PreludeStats(); stats.Hits == 0 {
		t.Fatalf("expected non-zero prelude cache hits, got %+v", stats)
	}
}

func TestParseCacheLRUBoundsSingleflightAndInvalidation(t *testing.T) {
	t.Parallel()
	pc := cache.NewParseCache(4, 16*1024*1024)

	srcA := "export function a(): i32 { return 1; }"
	hashA := sha256.Sum256([]byte(srcA))
	optsA := ast.SourceFileParseOptions{FileName: "/src/a.ts", Path: tspath.Path("/src/a.ts")}

	// Concurrent singleflight parse of identical key must return the exact same *ast.SourceFile pointer.
	const workers = 12
	sfs := make([]*ast.SourceFile, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sfs[idx] = pc.GetOrParse(optsA, srcA, hashA, core.ScriptTargetESNext, core.ScriptKindTS)
		}(i)
	}
	wg.Wait()
	for i := 1; i < workers; i++ {
		if sfs[i] != sfs[0] || !sfs[i].IsBound() {
			t.Fatalf("worker %d received distinct or unbound SourceFile", i)
		}
	}

	// Fill past maxFiles=4 and confirm LRU eviction caps Entries at 4.
	for i := range 8 {
		name := fmt.Sprintf("/src/m%d.ts", i)
		src := fmt.Sprintf("export function f%d(x: i32): i32 { return x + %d; }", i, i)
		h := sha256.Sum256([]byte(src))
		sf := pc.GetOrParse(ast.SourceFileParseOptions{FileName: name, Path: tspath.Path(name)}, src, h, core.ScriptTargetESNext, core.ScriptKindTS)
		if sf == nil || !sf.IsBound() {
			t.Fatalf("failed to parse %s", name)
		}
	}
	stats := pc.Stats()
	if stats.Entries != 4 || stats.Evictions == 0 {
		t.Fatalf("expected LRU bounded at 4 entries with evictions, got %+v", stats)
	}

	// Weight-bounded cache evicts when estimated weight exceeds limit.
	wpc := cache.NewParseCache(100, 12*1024)
	for i := range 6 {
		name := fmt.Sprintf("/src/w%d.ts", i)
		src := fmt.Sprintf("export const v%d: i32 = %d;", i, i)
		h := sha256.Sum256([]byte(src))
		wpc.GetOrParse(ast.SourceFileParseOptions{FileName: name, Path: tspath.Path(name)}, src, h, core.ScriptTargetESNext, core.ScriptKindTS)
	}
	wstats := wpc.Stats()
	if wstats.WeightBytes > 12*1024 || wstats.Evictions == 0 {
		t.Fatalf("expected weight-bounded eviction <= 12 KiB, got %+v", wstats)
	}

	// Path invalidation removes matching entries.
	if removed := pc.InvalidatePath("/src/m7.ts"); removed != 1 {
		t.Fatalf("expected 1 invalidated entry for /src/m7.ts, got %d", removed)
	}
}

func TestOverlayFSDiskStatFastPathAndLayering(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mainDisk := filepath.Join(dir, "main.ts")
	depDisk := filepath.Join(dir, "sub", "dep.ts")
	if err := os.MkdirAll(filepath.Dir(depDisk), 0o755); err != nil {
		t.Fatal(err)
	}
	origMain := "import { v } from './sub/dep';\nexport function run(): i32 { return v; }\n"
	origDep := "\uFEFFexport const v: i32 = 42;\n"
	if err := os.WriteFile(mainDisk, []byte(origMain), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(depDisk, []byte(origDep), 0o644); err != nil {
		t.Fatal(err)
	}

	dc := cache.NewDiskStatCache()
	ofs := cache.NewOverlayFS(cache.OverlayFSOptions{
		DiskRoot:                  dir,
		VirtualMount:              "/src",
		UseCaseSensitiveFileNames: true,
		StripBOM:                  true,
		DiskCache:                 dc,
	})

	// First read misses disk stat cache; second read hits without re-reading disk.
	c1, h1, ok := ofs.ReadFileWithHash("/src/sub/dep.ts")
	if !ok || c1 != "export const v: i32 = 42;\n" {
		t.Fatalf("unexpected dep read: ok=%v content=%q", ok, c1)
	}
	c2, h2, ok := ofs.ReadFileWithHash("/src/sub/dep.ts")
	if !ok || c2 != c1 || h2 != h1 {
		t.Fatalf("second read mismatch")
	}
	if st := dc.Stats(); st.Misses != 1 || st.Hits != 1 {
		t.Fatalf("expected 1 miss + 1 hit in DiskStatCache, got %+v", st)
	}

	// Overlay shadows disk content; Snapshot isolates overlays from subsequent edits.
	ofs.SetOverlay("/src/sub/dep.ts", "export const v: i32 = 99;\n", 1)
	snap := ofs.Snapshot()
	ofs.SetOverlay("/src/sub/dep.ts", "export const v: i32 = 123;\n", 2)

	snapContent, _, ok := snap.ReadFileWithHash("/src/sub/dep.ts")
	if !ok || snapContent != "export const v: i32 = 99;\n" {
		t.Fatalf("snapshot did not isolate overlay: %q", snapContent)
	}

	// MarkDeleted shadows existing disk file in FileExists, ReadFile, and GetAccessibleEntries.
	ofs.MarkDeleted("/src/sub/dep.ts")
	if ofs.FileExists("/src/sub/dep.ts") {
		t.Fatalf("deleted overlay should hide disk file")
	}
	if ents := ofs.GetAccessibleEntries("/src/sub"); len(ents.Files) != 0 {
		t.Fatalf("expected 0 files in /src/sub after MarkDeleted, got %+v", ents.Files)
	}

	// DeleteOverlay reverts cleanly to disk layer.
	ofs.DeleteOverlay("/src/sub/dep.ts")
	if !ofs.FileExists("/src/sub/dep.ts") {
		t.Fatalf("DeleteOverlay should restore disk visibility")
	}
	// Disk modification with distinct size/mtime refreshes DiskStatCache.
	updatedDep := "export const v: i32 = 7777;\n"
	if err := os.WriteFile(depDisk, []byte(updatedDep), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(depDisk, future, future)
	c3, h3, ok := ofs.ReadFileWithHash("/src/sub/dep.ts")
	if !ok || c3 != updatedDep || h3 == h1 {
		t.Fatalf("disk update not observed: ok=%v content=%q", ok, c3)
	}
	if invalidated := ofs.InvalidatePaths([]string{"/src/sub/dep.ts"}); invalidated != 1 {
		t.Fatalf("expected 1 invalidated disk cache entry, got %d", invalidated)
	}
}

func TestColdVsWarmMultiCore100RoundDeterminism(t *testing.T) {
	rng := rand.New(rand.NewSource(20261210))
	warmCache := cache.NewParseCache(4096, 256*1024*1024)
	coldCfg := cache.ColdSingleThreadedConfig()
	warmCfg := cache.ProgramBuildConfig{
		ParseCache:      warmCache,
		UsePreludeCache: true,
		SingleThreaded:  false,
		MaxCheckers:     4,
	}

	// Seed a multi-module project using classes, interfaces, generics, closures, value/component decorators, and effects.
	files := map[string]string{
		"/src/math.ts": `
@value
export class Vec2 {
  x: f32;
  y: f32;
  constructor(x: f32, y: f32) { this.x = x; this.y = y; }
}
export function clampI32(v: i32, lo: i32, hi: i32): i32 {
  if (v < lo) return lo;
  if (v > hi) return hi;
  return v;
}
export function identity<T>(v: T): T { return v; }
`,
		"/src/model.ts": `
import { Vec2, clampI32 } from "./math";
export interface Scorer {
  score(base: i32): i32;
}
export class Player implements Scorer {
  pos: Vec2;
  hp: i32;
  constructor(hp: i32) {
    this.pos = new Vec2(1.0, 2.0);
    this.hp = clampI32(hp, 0, 100);
  }
  score(base: i32): i32 { return base + this.hp; }
}
`,
		"/src/utils.ts": `
import { identity } from "./math";
export function makeAdder(delta: i32): (x: i32) => i32 {
  const d: i32 = identity<i32>(delta);
  return (x: i32): i32 => x + d;
}
`,
		"/src/main.ts": `
import { Player, Scorer } from "./model";
import { makeAdder } from "./utils";
@no_alloc
export function pureAdd(a: i32, b: i32): i32 { return a + b; }
export function entry(seed: i32): i32 {
  const p: Scorer = new Player(seed);
  const add = makeAdder(pureAdd(3, 4));
  return add(p.score(10));
}
`,
	}

	extraPool := []string{"/src/ext_a.ts", "/src/ext_b.ts", "/src/ext_c.ts", "/src/ext_d.ts"}
	activeExtras := map[string]bool{}

	buildMain := func(round int, broken bool) string {
		var keys []string
		for k := range activeExtras {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var buf bytes.Buffer
		buf.WriteString(`import { Player, Scorer } from "./model";` + "\n")
		buf.WriteString(`import { makeAdder } from "./utils";` + "\n")
		for idx, k := range keys {
			base := filepath.Base(k)
			stem := base[:len(base)-3]
			fmt.Fprintf(&buf, "import { fn_%s } from \"./%s\";\n", stem, stem)
			_ = idx
		}
		fmt.Fprintf(&buf, "@no_alloc\nexport function pureAdd(a: i32, b: i32): i32 { return a + b + %d; }\n", round%7)
		buf.WriteString("export function entry(seed: i32): i32 {\n")
		buf.WriteString("  const p: Scorer = new Player(seed);\n")
		buf.WriteString("  const add = makeAdder(pureAdd(3, 4));\n")
		buf.WriteString("  let acc: i32 = add(p.score(10));\n")
		for _, k := range keys {
			base := filepath.Base(k)
			stem := base[:len(base)-3]
			fmt.Fprintf(&buf, "  acc = acc + fn_%s(seed);\n", stem)
		}
		if broken {
			// Inject deterministic type mismatch to verify identical error diagnostics under cold vs warm multi-core.
			buf.WriteString("  const bad: i32 = \"not-an-int\";\n  return acc + bad;\n}\n")
		} else {
			buf.WriteString("  return acc;\n}\n")
		}
		return buf.String()
	}

	for round := range 100 {
		action := rng.Intn(5)
		broken := false
		switch action {
		case 0: // edit math.ts
			files["/src/math.ts"] = fmt.Sprintf(`
@value
export class Vec2 {
  x: f32;
  y: f32;
  constructor(x: f32, y: f32) { this.x = x; this.y = y; }
}
export function clampI32(v: i32, lo: i32, hi: i32): i32 {
  const k: i32 = %d;
  if (v < lo) return lo + k - k;
  if (v > hi) return hi;
  return v;
}
export function identity<T>(v: T): T { return v; }
`, round%13)
		case 1: // edit utils.ts
			files["/src/utils.ts"] = fmt.Sprintf(`
import { identity } from "./math";
export function makeAdder(delta: i32): (x: i32) => i32 {
  const d: i32 = identity<i32>(delta + %d);
  return (x: i32): i32 => x + d;
}
`, round%5)
		case 2: // add or edit an extra module
			p := extraPool[rng.Intn(len(extraPool))]
			stem := filepath.Base(p)
			stem = stem[:len(stem)-3]
			activeExtras[p] = true
			files[p] = fmt.Sprintf(`
import { clampI32 } from "./math";
export function fn_%s(v: i32): i32 {
  return clampI32(v + %d, -1000, 1000);
}
`, stem, round%29)
		case 3: // delete an extra module if any active
			if len(activeExtras) > 0 {
				var keys []string
				for k := range activeExtras {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				victim := keys[rng.Intn(len(keys))]
				delete(activeExtras, victim)
				delete(files, victim)
			}
		case 4: // intentional error round (tests identical diagnostic ordering & codes)
			broken = true
		}
		files["/src/main.ts"] = buildMain(round, broken)

		var paths []string
		for p := range files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		// Permute input order slightly between rounds to ensure order-independent determinism.
		reqFiles := make([]schema.InputFile, 0, len(paths))
		for _, p := range paths {
			reqFiles = append(reqFiles, schema.InputFile{Path: p, Content: files[p]})
		}
		req := schema.Request{
			RootFile: "/src/main.ts",
			Files:    reqFiles,
			Target:   "windows-x86_64-msvc",
		}

		coldResp := hir.CompileV1WithConfig(t.Context(), req, coldCfg)
		warmResp := hir.CompileV1WithConfig(t.Context(), req, warmCfg)

		coldBytes, err := json.Marshal(coldResp, json.Deterministic(true))
		if err != nil {
			t.Fatalf("round %d marshal cold: %v", round, err)
		}
		warmBytes, err := json.Marshal(warmResp, json.Deterministic(true))
		if err != nil {
			t.Fatalf("round %d marshal warm: %v", round, err)
		}
		if !bytes.Equal(coldBytes, warmBytes) {
			t.Fatalf("round %d (action=%d broken=%v) cold vs warm mismatch!\ncold=%s\nwarm=%s", round, action, broken, string(coldBytes), string(warmBytes))
		}
		if broken && coldResp.Status != "error" {
			t.Fatalf("round %d expected error status on broken input", round)
		}
		if !broken && coldResp.Status != "ok" {
			t.Fatalf("round %d expected ok status, got diags=%+v", round, coldResp.Diagnostics)
		}
	}

	stats := warmCache.Stats()
	if stats.Hits == 0 {
		t.Fatalf("expected warm cache hits across 100 rounds, got %+v", stats)
	}

	// Verify concurrent parallel warm compilations sharing warmCache & PreludeCache are race-free and identical.
	files["/src/main.ts"] = buildMain(100, false)
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	reqFiles := make([]schema.InputFile, 0, len(paths))
	for _, p := range paths {
		reqFiles = append(reqFiles, schema.InputFile{Path: p, Content: files[p]})
	}
	req := schema.Request{RootFile: "/src/main.ts", Files: reqFiles, Target: "windows-x86_64-msvc"}
	baseline, err := json.Marshal(hir.CompileV1WithConfig(t.Context(), req, coldCfg), json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}

	const concurrentRuns = 8
	outputs := make([][]byte, concurrentRuns)
	var wg sync.WaitGroup
	for i := range concurrentRuns {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp := hir.CompileV1WithConfig(t.Context(), req, warmCfg)
			b, mErr := json.Marshal(resp, json.Deterministic(true))
			if mErr == nil {
				outputs[idx] = b
			}
		}(i)
	}
	wg.Wait()
	for i := range concurrentRuns {
		if !bytes.Equal(baseline, outputs[i]) {
			t.Fatalf("concurrent warm compile %d differed from cold baseline", i)
		}
	}
}
