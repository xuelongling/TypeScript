// SPDX-License-Identifier: Apache-2.0
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLspInterpretedHoverCodeLensCompletionAndDiagnostics(t *testing.T) {
	files := map[string]string{
		"/src/main.ts": strings.Join([]string{
			`@component`,
			`class Pos { x: f32 = 0.0 as f32; }`,
			`@interpreted({ reason: "quest logic", allowInHotLoop: true })`,
			`export function approvedVm(x: f32): f32 { return x + (1.0 as f32); }`,
			`@interpreted`,
			`export function slowVm(x: f32): f32 { return x * (2.0 as f32); }`,
			`@interpreted`,
			`@system`,
			`export function vmSys(q: Query<[Write<Pos>]>, dt: f32): void {`,
			`  for (const [p] of q) { p.x = p.x + slowVm(dt); }`,
			`}`,
			`@system`,
			`export function hotSys(q: Query<[Write<Pos>]>, dt: f32): void {`,
			`  for (const [p] of q) { p.x = p.x + slowVm(dt); }`,
			`}`,
			`@gpu_kernel`,
			`@interpreted`,
			`export function badGpu(out: StorageBuffer<f32>): void {`,
			`  const i = gpuGlobalInvocationIdX();`,
			`  out[i] = 1.0 as f32;`,
			`}`,
		}, "\n"),
	}

	reqs := []Request{
		{Action: "diagnostics", File: "/src/main.ts", Files: files},
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 3, Character: 18},      // approvedVm
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 5, Character: 18},      // slowVm
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 19, Character: 2}, // top-level builtins/decorators
	}
	var inBuf bytes.Buffer
	for _, r := range reqs {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}
	var outBuf bytes.Buffer
	if err := RunV1(context.Background(), &inBuf, &outBuf, true); err != nil {
		t.Fatalf("RunV1(--serve) failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != len(reqs) {
		t.Fatalf("expected %d serve responses, got %d: %s", len(reqs), len(lines), outBuf.String())
	}
	resps := make([]Response, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &resps[i]); err != nil {
			t.Fatalf("unmarshal response %d: %v", i, err)
		}
	}

	// 1. Diagnostics: TSFG-ERR-CONFLICTING-TIER (Severity 1) & TSFG-WARN-HOT-TIER-CROSSING (Severity 2)
	diagByCode := map[string]Diagnostic{}
	for _, d := range resps[0].Diagnostics {
		diagByCode[d.Code] = d
	}
	if d, ok := diagByCode["TSFG-ERR-CONFLICTING-TIER"]; !ok || d.Severity != 1 {
		t.Errorf("expected TSFG-ERR-CONFLICTING-TIER with LSP severity 1, got %+v", resps[0].Diagnostics)
	}
	if d, ok := diagByCode["TSFG-WARN-HOT-TIER-CROSSING"]; !ok || d.Severity != 2 {
		t.Errorf("expected TSFG-WARN-HOT-TIER-CROSSING with LSP severity 2, got %+v", resps[0].Diagnostics)
	}

	// 2. Hover: @interpreted tag + Tier summary
	if resps[1].Hover == nil ||
		!strings.Contains(resps[1].Hover.Contents, "@interpreted") ||
		!strings.Contains(resps[1].Hover.Contents, "Tier: vm (@interpreted); allowInHotLoop: true; reason: \"quest logic\"") {
		t.Errorf("unexpected hover for approvedVm: %+v", resps[1].Hover)
	}
	if resps[2].Hover == nil ||
		!strings.Contains(resps[2].Hover.Contents, "@interpreted") ||
		!strings.Contains(resps[2].Hover.Contents, "Tier: vm (@interpreted)") {
		t.Errorf("unexpected hover for slowVm: %+v", resps[2].Hover)
	}

	// 3. Completion includes @interpreted
	foundComp := false
	for _, it := range resps[3].Completions {
		if it.Label == "@interpreted" {
			foundComp = true
			break
		}
	}
	if !foundComp {
		t.Errorf("expected @interpreted in top-level completions")
	}

	// 4. CodeLens reports vm-interpreted status cleanly
	cleanSrc := strings.Join([]string{
		`@component`,
		`class Pos { x: f32 = 0.0 as f32; }`,
		`@interpreted({ reason: "cutscene" })`,
		`export function dialogStep(x: i32): i32 { return x + (1 as i32); }`,
		`@interpreted`,
		`@system`,
		`export function vmSys(q: Query<[Write<Pos>]>, dt: f32): void {`,
		`  for (const [p] of q) { p.x = p.x + dt; }`,
		`}`,
	}, "\n")
	ws := NewWorkspace(nil)
	uri := "file:///src/main.ts"
	ws.DidOpen(uri, cleanSrc, 1)
	lenses := ws.CollectCodeLenses(context.Background(), uri)
	lensBySym := map[string]CodeLens{}
	for _, cl := range lenses {
		if cl.Data != nil {
			lensBySym[cl.Data.Symbol] = cl
		}
	}
	if cl, ok := lensBySym["dialogStep"]; !ok || cl.Data.HotReloadStatus != "hot-reload: compatible (vm-interpreted)" {
		t.Errorf("unexpected CodeLens for dialogStep: %+v", cl)
	}
	if cl, ok := lensBySym["vmSys"]; !ok || cl.Data.HotReloadStatus != "hot-reload: compatible (vm-interpreted, ecs-system)" {
		t.Errorf("unexpected CodeLens for vmSys: %+v", cl)
	}
}
