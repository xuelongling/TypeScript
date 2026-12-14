// Copyright xuelongling. Licensed under the Apache License, Version 2.0.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/daemon"
	"github.com/microsoft/typescript-go/internal/tsfg/lsp"
	"github.com/microsoft/typescript-go/internal/tsfg/modulegraph"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

type frontendCommandUnusedIO struct {
	reads, writes int
}

func (s *frontendCommandUnusedIO) Read([]byte) (int, error) {
	s.reads++
	return 0, errors.New("unexpected input consumption")
}

func (s *frontendCommandUnusedIO) Write([]byte) (int, error) {
	s.writes++
	return 0, errors.New("unexpected output emission")
}

func TestFrontendCommandRejectsInvalidAndLegacyArgvBeforeIO(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{},
		{""},
		{"unknown"},
		{"--"},
		{"--help"},
		{"--tsfg-hir-v1", "--serve"},
		{"--tsfg-lsp-v1", "extra"},
		{"--array-facts-io-v8"},
		{"--array-facts-io-v9"},
		{"--array-facts-io-v10"},
		{"--array-facts-io-v11"},
		{"--program-facts-io-v2"},
		{"--program-facts-io-v3"},
		{"--exception-facts-io-v1"},
		{"--exception-facts-io-v2"},
		{"--nullable-facts-io-v3"},
		{"--nullable-facts-io-v4"},
		{"--system-query-facts-io-v6"},
		{"--module-callable-facts-io-v2"},
		{"--string-facts-io-v1"},
		{"--string-facts-io-v2"},
		{"--generic-package-io-v1"},
	} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			streams := &frontendCommandUnusedIO{}
			err := runFrontendCommand(ctx, args, streams, streams)
			if err == nil || !strings.HasPrefix(err.Error(), "tsfg-frontend requires --tsfg-hir-v1") || streams.reads != 0 || streams.writes != 0 {
				t.Fatalf("argv must fail before context/input/output: err=%v streams=%+v", err, streams)
			}
		})
	}
}

func TestFrontendCommandDispatchesTsfgHirV1(t *testing.T) {
	t.Parallel()
	req := tsfgHirRequest{
		RootFile: "/src/main.ts",
		Files: []inputFile{
			{Path: "/src/main.ts", Content: "export function answer(): i32 { return 42; }"},
		},
	}
	var input bytes.Buffer
	if err := json.NewLegacyEncoder(&input).Encode(req); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-hir-v1"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	var resp tsfgHirResponse
	if err := json.Unmarshal(output.Bytes(), &resp); err != nil {
		t.Fatalf("decode HIR output: %v", err)
	}
	if resp.Status != "ok" || len(resp.Diagnostics) != 0 || resp.Program == nil || len(resp.Program.Functions) == 0 {
		t.Fatalf("unexpected HIR response: status=%s diags=%+v prog=%v", resp.Status, resp.Diagnostics, resp.Program != nil)
	}
}

func TestFrontendCommandDispatchesTsfgLspV1(t *testing.T) {
	t.Parallel()
	req := tsfgLspRequest{
		Action: "diagnostics",
		File:   "/src/main.ts",
		Files: map[string]string{
			"/src/main.ts": "export function ok(): i32 { return 1; }",
		},
	}
	var input bytes.Buffer
	if err := json.NewLegacyEncoder(&input).Encode(req); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-lsp-v1"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	var resp tsfgLspResponse
	if err := json.Unmarshal(output.Bytes(), &resp); err != nil {
		t.Fatalf("decode LSP output: %v", err)
	}
	if resp.Status != "ok" || len(resp.Diagnostics) != 0 {
		t.Fatalf("unexpected LSP response: %+v", resp)
	}
}

func TestFrontendCommandDispatchesTsfgLspV1Serve(t *testing.T) {
	t.Parallel()
	req := tsfgLspRequest{
		Action: "diagnostics",
		File:   "/src/main.ts",
		Files: map[string]string{
			"/src/main.ts": "export function ok(): i32 { return 1; }",
		},
	}
	var input bytes.Buffer
	if err := json.NewLegacyEncoder(&input).Encode(req); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-lsp-v1", "--serve"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	var resp tsfgLspResponse
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &resp); err != nil {
		t.Fatalf("decode LSP serve output: %v", err)
	}
	if resp.Status != "ok" || len(resp.Diagnostics) != 0 {
		t.Fatalf("unexpected LSP serve response: %+v", resp)
	}
}

func TestFrontendCommandDispatchesTsfgPreludeV1(t *testing.T) {
	t.Parallel()
	unusedIn := &frontendCommandUnusedIO{}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-prelude-v1"}, unusedIn, &output); err != nil {
		t.Fatal(err)
	}
	if unusedIn.reads != 0 {
		t.Fatalf("--tsfg-prelude-v1 must not consume stdin, got %d reads", unusedIn.reads)
	}
	if output.String() != prelude.Source() || !strings.Contains(output.String(), "declare function checked_i32_from_f64(") {
		t.Fatalf("--tsfg-prelude-v1 output mismatch (len=%d)", output.Len())
	}
}

func TestFrontendCommandDispatchesTsfgModuleGraphV1(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rootFile := filepath.Join(dir, "main.ts")
	if err := os.WriteFile(rootFile, []byte(`export const fake: string = "import './nope'"; export function ok(): i32 { return 1; }`), 0o644); err != nil {
		t.Fatal(err)
	}
	var input bytes.Buffer
	if err := json.NewLegacyEncoder(&input).Encode(modulegraph.Request{ProjectRoot: dir, RootFile: rootFile}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-module-graph-v1"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	var resp modulegraph.Response
	if err := json.Unmarshal(output.Bytes(), &resp); err != nil {
		t.Fatalf("decode module-graph output: %v", err)
	}
	if resp.Status != "ok" || resp.RootVirtualPath != "/src/main.ts" || len(resp.Files) != 1 {
		t.Fatalf("unexpected module-graph response: %+v", resp)
	}
}

func TestFrontendCommandDispatchesServeNative(t *testing.T) {
	t.Parallel()
	var input bytes.Buffer
	if err := daemon.WriteFrame(&input, daemon.OpPing, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := daemon.WriteFrame(&input, daemon.OpShutdown, 0, nil); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--serve-native"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(output.Bytes())
	f1, err := daemon.ReadFrame(r)
	if err != nil || f1.Op != daemon.OpPing || f1.Flags != 0 {
		t.Fatalf("unexpected ping frame: %+v err=%v", f1, err)
	}
	f2, err := daemon.ReadFrame(r)
	if err != nil || f2.Op != daemon.OpShutdown || f2.Flags != 0 {
		t.Fatalf("unexpected shutdown frame: %+v err=%v", f2, err)
	}
}

func TestFrontendCommandDispatchesTsfgHirBinV2(t *testing.T) {
	t.Parallel()
	req := tsfgHirRequest{
		RootFile: "/src/main.ts",
		Files:    []inputFile{{Path: "/src/main.ts", Content: "export function answer(): i32 { return 42; }"}},
	}
	var input bytes.Buffer
	if err := json.NewLegacyEncoder(&input).Encode(req); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-hir-bin-v2"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	raw := output.Bytes()
	if len(raw) < binhir.HeaderBytes || string(raw[:8]) != binhir.Magic {
		t.Fatalf("expected TSFGHIR2 binary output, got %d bytes magic=%q", len(raw), string(raw[:min(len(raw), 8)]))
	}
}

func TestFrontendCommandDispatchesNativeLsp(t *testing.T) {
	t.Parallel()
	var input bytes.Buffer
	_ = lsp.WriteContentLengthFrame(&input, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = lsp.WriteContentLengthFrame(&input, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "shutdown", "params": map[string]any{}})
	_ = lsp.WriteContentLengthFrame(&input, map[string]any{"jsonrpc": "2.0", "method": "exit", "params": map[string]any{}})

	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--lsp"}, &input, &output); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(bytes.NewReader(output.Bytes()))
	raw, err := lsp.ReadContentLengthFrame(br)
	if err != nil {
		t.Fatalf("read initialize reply: %v", err)
	}
	var initReply map[string]any
	if err := json.Unmarshal(raw, &initReply); err != nil || initReply["result"] == nil {
		t.Fatalf("unexpected native --lsp initialize reply: %s err=%v", string(raw), err)
	}
}

func TestFrontendCommandInterpretedTierAndPrelude(t *testing.T) {
	t.Parallel()

	// 1. --tsfg-prelude-v1 exposes @interpreted overloads
	var preludeOut bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-prelude-v1"}, &frontendCommandUnusedIO{}, &preludeOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preludeOut.String(), "declare function interpreted(options?: { readonly reason?: string; readonly allowInHotLoop?: boolean })") {
		t.Fatalf("--tsfg-prelude-v1 missing @interpreted declaration")
	}

	// 2. --tsfg-hir-v1 returns status="ok", Program with Markers, and warning TSFG-WARN-HOT-TIER-CROSSING
	warnReq := tsfgHirRequest{
		RootFile: "/src/main.ts",
		Files: []inputFile{{
			Path: "/src/main.ts",
			Content: `
@component class Pos { x: f32 = 0.0 as f32; }
@interpreted export function slow(v: f32): f32 { return v + (1.0 as f32); }
@interpreted({ reason: "approved", allowInHotLoop: true })
export function okHot(v: f32): f32 { return v * (2.0 as f32); }
@system export function tick(q: Query<[Write<Pos>]>, dt: f32): void {
  for (const [p] of q) { p.x = p.x + slow(dt) + okHot(dt); }
}
`,
		}},
	}
	var hirIn, hirOut bytes.Buffer
	if err := json.NewLegacyEncoder(&hirIn).Encode(warnReq); err != nil {
		t.Fatal(err)
	}
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-hir-v1"}, &hirIn, &hirOut); err != nil {
		t.Fatal(err)
	}
	var hirResp tsfgHirResponse
	if err := json.Unmarshal(hirOut.Bytes(), &hirResp); err != nil {
		t.Fatalf("decode --tsfg-hir-v1 output: %v", err)
	}
	if hirResp.Status != "ok" || hirResp.Program == nil {
		t.Fatalf("expected status=ok with Program for warning-only crossing, got status=%s diags=%+v", hirResp.Status, hirResp.Diagnostics)
	}
	if len(hirResp.Diagnostics) != 1 || hirResp.Diagnostics[0].Code != "TSFG-WARN-HOT-TIER-CROSSING" || hirResp.Diagnostics[0].Severity != "warning" {
		t.Fatalf("expected single TSFG-WARN-HOT-TIER-CROSSING warning, got %+v", hirResp.Diagnostics)
	}
	markers := map[string][]string{}
	for _, fn := range hirResp.Program.Functions {
		markers[fn.Name] = fn.Markers
	}
	if !slices.Equal(markers["slow"], []string{"interpreted"}) {
		t.Errorf("slow markers = %v, want [interpreted]", markers["slow"])
	}
	if !slices.Equal(markers["okHot"], []string{"interpreted", "interpreted:allow_hot_loop"}) {
		t.Errorf("okHot markers = %v, want [interpreted interpreted:allow_hot_loop]", markers["okHot"])
	}

	// 3. --tsfg-hir-bin-v2 emits valid TSFGHIR2 with FlagHasErrorDiags == 0 for warning-only response
	var binIn, binOut bytes.Buffer
	if err := json.NewLegacyEncoder(&binIn).Encode(warnReq); err != nil {
		t.Fatal(err)
	}
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-hir-bin-v2"}, &binIn, &binOut); err != nil {
		t.Fatal(err)
	}
	rawBin := binOut.Bytes()
	if len(rawBin) < binhir.HeaderBytes || string(rawBin[:8]) != binhir.Magic {
		t.Fatalf("invalid TSFGHIR2 header")
	}
	hdrFlags := binary.LittleEndian.Uint64(rawBin[56:64])
	if hdrFlags&binhir.FlagHasErrorDiags != 0 {
		t.Fatalf("warning-only TSFGHIR2 must keep FlagHasErrorDiags=0, got %#x", hdrFlags)
	}

	// 4. --tsfg-hir-v1 returns status="error" with TSFG-ERR-CONFLICTING-TIER on @gpu_kernel + @interpreted
	errReq := tsfgHirRequest{
		RootFile: "/src/bad.ts",
		Files: []inputFile{{
			Path: "/src/bad.ts",
			Content: `@gpu_kernel
@interpreted
export function bad(out: StorageBuffer<f32>): void {
  const i = gpuGlobalInvocationIdX();
  out[i] = 1.0 as f32;
}`,
		}},
	}
	var errIn, errOut bytes.Buffer
	if err := json.NewLegacyEncoder(&errIn).Encode(errReq); err != nil {
		t.Fatal(err)
	}
	if err := runFrontendCommand(t.Context(), []string{"--tsfg-hir-v1"}, &errIn, &errOut); err != nil {
		t.Fatal(err)
	}
	var errResp tsfgHirResponse
	if err := json.Unmarshal(errOut.Bytes(), &errResp); err != nil {
		t.Fatalf("decode error output: %v", err)
	}
	foundConflict := false
	for _, d := range errResp.Diagnostics {
		if d.Code == "TSFG-ERR-CONFLICTING-TIER" && d.Severity == "error" {
			foundConflict = true
			break
		}
	}
	if errResp.Status != "error" || !foundConflict {
		t.Fatalf("expected error with TSFG-ERR-CONFLICTING-TIER, got status=%s diags=%+v", errResp.Status, errResp.Diagnostics)
	}
}
