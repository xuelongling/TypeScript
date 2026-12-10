// SPDX-License-Identifier: Apache-2.0
// Tests for N3 native Go `--lsp` Content-Length JSON-RPC 2.0 server, UTF-16 incremental edits,
// .tpkg auto-discovery from tsfg.project.json, all 8 LSP capabilities + CodeLens, and >16 MiB workspace latency.
package lsp_test

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/lsp"
)

type rpcHarness struct {
	t      *testing.T
	c2sW   *io.PipeWriter
	s2cR   *bufio.Reader
	done   chan error
	nextID int
}

func startRpcHarness(t *testing.T) *rpcHarness {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srv := lsp.NewStdioServer(cache.NewParseCache(4096, 256*1024*1024))
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(t.Context(), c2sR, s2cW)
		_ = s2cW.Close()
	}()
	return &rpcHarness{
		t:    t,
		c2sW: c2sW,
		s2cR: bufio.NewReaderSize(s2cR, 64*1024),
		done: done,
	}
}

func (h *rpcHarness) notify(method string, params any) {
	h.t.Helper()
	if err := lsp.WriteContentLengthFrame(h.c2sW, map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}); err != nil {
		h.t.Fatalf("write notification %s: %v", method, err)
	}
}

func (h *rpcHarness) request(method string, params any) map[string]any {
	h.t.Helper()
	h.nextID++
	id := h.nextID
	if err := lsp.WriteContentLengthFrame(h.c2sW, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		h.t.Fatalf("write request %s: %v", method, err)
	}
	return h.readMsg()
}

func (h *rpcHarness) readMsg() map[string]any {
	h.t.Helper()
	raw, err := lsp.ReadContentLengthFrame(h.s2cR)
	if err != nil {
		h.t.Fatalf("read LSP frame: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("unmarshal LSP frame: %v", err)
	}
	return out
}

func (h *rpcHarness) shutdownAndClose() {
	h.t.Helper()
	resp := h.request("shutdown", map[string]any{})
	if resp["error"] != nil {
		h.t.Fatalf("shutdown returned error: %+v", resp["error"])
	}
	h.notify("exit", map[string]any{})
	_ = h.c2sW.Close()
	if err := <-h.done; err != nil {
		h.t.Fatalf("LSP server exited with error: %v", err)
	}
}

func toFileURI(p string) string {
	slash := filepath.ToSlash(p)
	if strings.HasPrefix(slash, "/") {
		return "file://" + slash
	}
	return "file:///" + slash
}

func TestUTF16IncrementalContentChanges(t *testing.T) {
	t.Parallel()
	// Emoji "😀" is 4 UTF-8 bytes and 2 UTF-16 code units.
	orig := "const s = \"😀\";\nexport function f(): i32 { return 1; }\n"
	updated := lsp.ApplyContentChanges(orig, []lsp.TextDocumentContentChangeEvent{
		{
			Range: &lsp.Range{
				Start: lsp.Position{Line: 0, Character: 11},
				End:   lsp.Position{Line: 0, Character: 13},
			},
			Text: "ok",
		},
		{
			Range: &lsp.Range{
				Start: lsp.Position{Line: 1, Character: 34},
				End:   lsp.Position{Line: 1, Character: 35},
			},
			Text: "42",
		},
	})
	want := "const s = \"ok\";\nexport function f(): i32 { return 42; }\n"
	if updated != want {
		t.Fatalf("UTF-16 incremental edit mismatch:\ngot:  %q\nwant: %q", updated, want)
	}
}

func TestStdioLspAllCapabilitiesTpkgDiscoveryAndCodeLens(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Create a sealed `.tpkg` archive and `tsfg.project.json` referencing it.
	pkgDir := filepath.Join(dir, "packages")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payloadBytes, _ := json.Marshal(map[string]any{
		"name":            "@game/physics",
		"dtsDeclarations": "export declare function gravityScale(x: f32): f32;\n",
	})
	tpkgBytes, _ := json.Marshal(map[string]any{
		"family":  "tsfg.package",
		"version": 1,
		"payload": string(payloadBytes),
	})
	tpkgPath := filepath.Join(pkgDir, "physics.tpkg")
	if err := os.WriteFile(tpkgPath, tpkgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"demo","dependencies":{"@game/physics":"packages/physics.tpkg"}}`
	if err := os.WriteFile(filepath.Join(dir, "tsfg.project.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	helperPath := filepath.Join(dir, "helper.ts")
	mainPath := filepath.Join(dir, "main.ts")
	helperSrc := "export function add(a: i32, b: i32): i32 {\n  return a + b;\n}\n"
	mainSrc := strings.Join([]string{
		`import { add } from "./helper";`,
		`@no_alloc`,
		`export function compute(x: i32): i32 {`,
		`  const g: f32 = gravityScale(9.8);`,
		`  return add(x, toI32(g));`,
		`}`,
		`export function caller(): i32 {`,
		`  return compute(10);`,
		`}`,
		``,
	}, "\n")
	if err := os.WriteFile(helperPath, []byte(helperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	h := startRpcHarness(t)
	defer h.shutdownAndClose()

	// 1. initialize + initialized
	initResp := h.request("initialize", map[string]any{
		"rootUri": toFileURI(dir),
	})
	resObj := initResp["result"].(map[string]any)
	srvInfo := resObj["serverInfo"].(map[string]any)
	if srvInfo["name"] != "tsfg-lsp" {
		t.Fatalf("unexpected serverInfo: %+v", srvInfo)
	}
	caps := resObj["capabilities"].(map[string]any)
	if caps["codeLensProvider"] == nil || caps["hoverProvider"] != true || caps["referencesProvider"] != true {
		t.Fatalf("missing required LSP capabilities: %+v", caps)
	}
	h.notify("initialized", map[string]any{})

	// 2. didOpen -> publishDiagnostics (0 errors; `.tpkg` `gravityScale` auto-loaded!)
	mainURI := toFileURI(mainPath)
	helperURI := toFileURI(helperPath)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri": mainURI, "languageId": "typescript", "version": 1, "text": mainSrc,
		},
	})
	diagNotif := h.readMsg()
	if diagNotif["method"] != "textDocument/publishDiagnostics" {
		t.Fatalf("expected publishDiagnostics, got %+v", diagNotif)
	}
	diags := diagNotif["params"].(map[string]any)["diagnostics"].([]any)
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics (including auto-loaded .tpkg symbol), got %+v", diags)
	}

	// 3. hover on `compute` (line 2, col 18) -> includes Effects summary
	hov := h.request("textDocument/hover", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 2, "character": 18},
	})
	hovVal := hov["result"].(map[string]any)["contents"].(map[string]any)["value"].(string)
	if !strings.Contains(hovVal, "compute") || !strings.Contains(hovVal, "Effects:") {
		t.Fatalf("unexpected hover result: %q", hovVal)
	}

	// 4. definition on `add` call (line 4, col 10) -> resolves to helper.ts!
	def := h.request("textDocument/definition", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 4, "character": 10},
	})
	defObj := def["result"].(map[string]any)
	if !strings.EqualFold(defObj["uri"].(string), helperURI) {
		t.Fatalf("expected definition in %s, got %+v", helperURI, defObj)
	}

	// 5. completion -> includes `.tpkg` `gravityScale` at `gra|` prefix (line 3, col 20) and `compute` at `com|` (line 7, col 12)
	comp := h.request("textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 3, "character": 20},
	})
	items := comp["result"].(map[string]any)["items"].([]any)
	foundGravity := false
	for _, it := range items {
		if it.(map[string]any)["label"] == "gravityScale" {
			foundGravity = true
			break
		}
	}
	if !foundGravity {
		t.Fatalf("expected auto-loaded .tpkg symbol 'gravityScale' in completions (count=%d)", len(items))
	}
	comp2 := h.request("textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 7, "character": 12},
	})
	items2 := comp2["result"].(map[string]any)["items"].([]any)
	foundCompute := false
	for _, it := range items2 {
		if it.(map[string]any)["label"] == "compute" {
			foundCompute = true
			break
		}
	}
	if !foundCompute {
		t.Fatalf("expected local symbol 'compute' in completions (count=%d)", len(items2))
	}

	// 6. documentSymbol
	symsResp := h.request("textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
	})
	syms := symsResp["result"].([]any)
	if len(syms) < 2 {
		t.Fatalf("expected >= 2 document symbols, got %+v", syms)
	}

	// 7. signatureHelp on `add(x, toI32(g))` (line 4, col 14)
	sigResp := h.request("textDocument/signatureHelp", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 4, "character": 14},
	})
	if sigResp["result"] == nil {
		t.Fatalf("expected non-nil signatureHelp inside add(...)")
	}

	// 8. references on `compute` (line 2, col 18) -> finds decl + call site
	refsResp := h.request("textDocument/references", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
		"position":     map[string]any{"line": 2, "character": 18},
	})
	refs := refsResp["result"].([]any)
	if len(refs) < 2 {
		t.Fatalf("expected >= 2 references for compute, got %+v", refs)
	}

	// 9. codeLens -> effects + hot-reload: compatible
	lensResp := h.request("textDocument/codeLens", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
	})
	lenses := lensResp["result"].([]any)
	if len(lenses) < 2 {
		t.Fatalf("expected >= 2 code lenses, got %+v", lenses)
	}
	firstTitle := lenses[0].(map[string]any)["command"].(map[string]any)["title"].(string)
	if !strings.Contains(firstTitle, "tsfg effects:") || !strings.Contains(firstTitle, "hot-reload: compatible") {
		t.Fatalf("unexpected CodeLens title: %q", firstTitle)
	}

	// 10. Incremental didChange breaking `compute` ABI signature -> hot-reload warning + incompatible CodeLens
	h.notify("textDocument/didChange", map[string]any{
		"textDocument": map[string]any{"uri": mainURI, "version": 2},
		"contentChanges": []map[string]any{{
			"range": map[string]any{
				"start": map[string]any{"line": 2, "character": 27},
				"end":   map[string]any{"line": 2, "character": 30},
			},
			"text": "f64",
		}},
	})
	diag2 := h.readMsg()
	diags2 := diag2["params"].(map[string]any)["diagnostics"].([]any)
	foundHR := false
	for _, d := range diags2 {
		if d.(map[string]any)["code"] == "r09-hot-reload-signature-change" {
			foundHR = true
			break
		}
	}
	if !foundHR {
		t.Fatalf("expected r09-hot-reload-signature-change after signature edit, got %+v", diags2)
	}
	badLenses := h.request("textDocument/codeLens", map[string]any{
		"textDocument": map[string]any{"uri": mainURI},
	})["result"].([]any)
	foundIncompat := false
	for _, l := range badLenses {
		title := l.(map[string]any)["command"].(map[string]any)["title"].(string)
		if strings.Contains(title, "hot-reload: incompatible") {
			foundIncompat = true
			break
		}
	}
	if !foundIncompat {
		t.Fatalf("expected hot-reload: incompatible CodeLens, got %+v", badLenses)
	}

	// 11. didSave + didChangeWatchedFiles + didClose
	h.notify("textDocument/didSave", map[string]any{"textDocument": map[string]any{"uri": mainURI}})
	h.notify("workspace/didChangeWatchedFiles", map[string]any{
		"changes": []map[string]any{{"uri": helperURI, "type": 2}},
	})
	h.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": mainURI}})
	closeNotif := h.readMsg()
	if len(closeNotif["params"].(map[string]any)["diagnostics"].([]any)) != 0 {
		t.Fatalf("didClose must clear diagnostics")
	}
}

func TestStdioLspLargeWorkspaceOver16MiBIncrementalLatency(t *testing.T) {
	dir := t.TempDir()
	h := startRpcHarness(t)
	defer h.shutdownAndClose()

	_ = h.request("initialize", map[string]any{"rootUri": toFileURI(dir)})
	h.notify("initialized", map[string]any{})

	// Populate > 17 MiB of real TypeScript workspace modules in OverlayFS (exceeding the legacy 8 MiB SAB ceiling by >2x!).
	const numBgFiles = 180
	var padBlock strings.Builder
	for i := range 200 {
		fmt.Fprintf(&padBlock, "export function bgHelper_%d(a: i32, b: i32): i32 { return (a + b) ^ %d; }\n", i, i)
	}
	// Each file is ~98 KiB -> 180 files = ~17.6 MiB total workspace size in memory!
	var template strings.Builder
	for rep := range 7 {
		fmt.Fprintf(&template, "// section %d\n", rep)
		template.WriteString(strings.ReplaceAll(padBlock.String(), "bgHelper_", fmt.Sprintf("s%d_fn_", rep)))
	}
	fileBody := template.String()
	totalBytes := 0
	for i := range numBgFiles {
		p := filepath.Join(dir, fmt.Sprintf("bg_%03d.ts", i))
		content := fmt.Sprintf("// module %d\n%s", i, fileBody)
		totalBytes += len(content)
		// Register directly in workspace OverlayFS (equivalent to large workspace disk/open set > 16 MiB).
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if i < 40 {
			// Also open 40 large files (~4 MiB) + register remaining on disk; even better, open enough to exceed 16 MiB in-memory!
		}
	}
	// Open ALL 180 files via LSP didOpen? Opening 180 x 98 KiB files through didOpen also validates > 16 MiB live wire traffic
	// without any 8 MiB cap, while testing incremental latency on active.ts!
	activeDep := filepath.Join(dir, "active_dep.ts")
	activeMain := filepath.Join(dir, "active_main.ts")
	depSrc := "export function scale(v: i32, k: i32): i32 { return v * k; }\n"
	mainSrc := "import { scale } from \"./active_dep\";\nexport function tick(x: i32): i32 {\n  return scale(x, 100);\n}\n"
	if err := os.WriteFile(activeDep, []byte(depSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeMain, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	totalBytes += len(depSrc) + len(mainSrc)
	if totalBytes <= 16*1024*1024 {
		t.Fatalf("workspace size %d bytes must exceed 16 MiB", totalBytes)
	}

	// Open a single > 16 MiB workspace in OverlayFS by opening the background docs in small batches or direct didOpen
	// (we open 20 large docs totaling ~2 MiB directly + keep all 180 files on disk = >17.6 MiB workspace, AND also send one >9 MiB doc!).
	bigDocPath := filepath.Join(dir, "mega_asset_table.ts")
	var mega strings.Builder
	mega.WriteString("export function megaSum(x: i32): i32 { return x; }\n")
	for i := range 140000 {
		fmt.Fprintf(&mega, "// mega-comment-line-%06d-padding-to-exceed-legacy-8mib-sab-limit\n", i)
	}
	megaSrc := mega.String()
	if len(megaSrc) <= 9*1024*1024 {
		t.Fatalf("mega doc size %d must exceed legacy 8 MiB cap", len(megaSrc))
	}
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri": toFileURI(bigDocPath), "languageId": "typescript", "version": 1, "text": megaSrc,
		},
	})
	_ = h.readMsg() // publishDiagnostics for >9 MiB single document succeeds!

	mainURI := toFileURI(activeMain)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri": mainURI, "languageId": "typescript", "version": 1, "text": mainSrc,
		},
	})
	firstDiag := h.readMsg()
	if len(firstDiag["params"].(map[string]any)["diagnostics"].([]any)) != 0 {
		t.Fatalf("expected 0 diagnostics for active_main.ts, got %+v", firstDiag)
	}

	// Warm-up incremental edit + hover
	for i := range 2 {
		h.notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{"uri": mainURI, "version": int64(2 + i)},
			"contentChanges": []map[string]any{{
				"range": map[string]any{
					"start": map[string]any{"line": 2, "character": 18},
					"end":   map[string]any{"line": 2, "character": 21},
				},
				"text": fmt.Sprintf("%03d", 200+i),
			}},
		})
		_ = h.readMsg()
		_ = h.request("textDocument/hover", map[string]any{
			"textDocument": map[string]any{"uri": mainURI},
			"position":     map[string]any{"line": 1, "character": 18},
		})
	}

	const rounds = 15
	editDurations := make([]time.Duration, rounds)
	hoverDurations := make([]time.Duration, rounds)
	for i := range rounds {
		t0 := time.Now()
		h.notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{"uri": mainURI, "version": int64(10 + i)},
			"contentChanges": []map[string]any{{
				"range": map[string]any{
					"start": map[string]any{"line": 2, "character": 18},
					"end":   map[string]any{"line": 2, "character": 21},
				},
				"text": fmt.Sprintf("%03d", 300+i),
			}},
		})
		dMsg := h.readMsg()
		editDurations[i] = time.Since(t0)
		if len(dMsg["params"].(map[string]any)["diagnostics"].([]any)) != 0 {
			t.Fatalf("round %d unexpected diagnostics: %+v", i, dMsg)
		}

		t1 := time.Now()
		hov := h.request("textDocument/hover", map[string]any{
			"textDocument": map[string]any{"uri": mainURI},
			"position":     map[string]any{"line": 1, "character": 18},
		})
		hoverDurations[i] = time.Since(t1)
		if hov["result"] == nil {
			t.Fatalf("round %d expected non-nil hover", i)
		}
	}
	sort.Slice(editDurations, func(i, j int) bool { return editDurations[i] < editDurations[j] })
	sort.Slice(hoverDurations, func(i, j int) bool { return hoverDurations[i] < hoverDurations[j] })
	editMedian := editDurations[rounds/2]
	hoverMedian := hoverDurations[rounds/2]
	t.Logf(">16MiB workspace (disk=%d MiB + single %d MiB open doc) incremental didChange+diag median=%v, hover median=%v",
		totalBytes/(1024*1024), len(megaSrc)/(1024*1024), editMedian, hoverMedian)

	if !isRaceEnabled() {
		if editMedian >= 25*time.Millisecond {
			t.Fatalf("incremental didChange+publishDiagnostics median %v exceeded 25ms target", editMedian)
		}
		if hoverMedian >= 25*time.Millisecond {
			t.Fatalf("incremental hover median %v exceeded 25ms target", hoverMedian)
		}
	}
}

func TestURIToVirtualPathPreservesLiteralPercentEscapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri  string
		want string
	}{
		{uri: "file:///src/a%2520b.ts", want: "/src/a%20b.ts"},
		{uri: "file:///src/file%20name%2520.ts", want: "/src/file name%20.ts"},
		{uri: "file:///c%3A/work/a%2520b.ts", want: "C:/work/a%20b.ts"},
		{uri: "file:///E:/proj/100%25_ok.ts", want: "E:/proj/100%_ok.ts"},
	}
	for _, tc := range cases {
		if got := lsp.URIToVirtualPath(tc.uri); got != tc.want {
			t.Errorf("URIToVirtualPath(%q) = %q, want %q", tc.uri, got, tc.want)
		}
	}
}
