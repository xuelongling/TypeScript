// SPDX-License-Identifier: Apache-2.0
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLspEffectSummaryHoverAndServeDiagnostics(t *testing.T) {
	files := map[string]string{
		"/src/fmt.ts": `export function buildLabel(x: i32): string { return "v=" + x.toString(); }`,
		"/src/main.ts": strings.Join([]string{
			`import { buildLabel } from "./fmt";`,
			`@component`,
			`class Pos { x: f32 = 0.0 as f32; }`,
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function pureAdd(a: i32, b: i32): i32 { return a + b; }`,
			`@no_alloc`,
			`export function badMix(x: i32): i32 { return buildLabel(x).length; }`,
			`@must_use`,
			`export function makeCode(): i32 { return 7 as i32; }`,
			`export function dropMustUse(): void { makeCode(); }`,
			`@system`,
			`export function badSys(q: Query<[Write<Pos>]>): void {`,
			`  for (const [pos] of q) { const alias = pos; void alias.x; }`,
			`}`,
			`export function logInfo(x: i32): void { console.log(x); }`,
		}, "\n"),
	}

	// 1. Verify --tsfg-lsp-v1 --serve surfaces all S2 + S5 diagnostics and hover effect summaries over stdio loop.
	reqs := []Request{
		{Action: "diagnostics", File: "/src/main.ts", Files: files},
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 6, Character: 18},  // pureAdd
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 8, Character: 18},  // badMix (alloc via buildLabel)
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 16, Character: 18}, // logInfo (host_io)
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

	var resps []Response
	for i, line := range lines {
		var r Response
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal response %d: %v (%s)", i, err, line)
		}
		resps = append(resps, r)
	}

	// Diagnostics check
	diagCodes := map[string]string{}
	for _, d := range resps[0].Diagnostics {
		diagCodes[d.Code] = d.Message
	}
	if msg, ok := diagCodes["r03-effect-no-alloc"]; !ok || !strings.Contains(msg, "badMix -> buildLabel") {
		t.Errorf("serve diagnostics missing r03-effect-no-alloc chain, got %+v", resps[0].Diagnostics)
	}
	if _, ok := diagCodes["r01-must-use-ignored"]; !ok {
		t.Errorf("serve diagnostics missing r01-must-use-ignored, got %+v", resps[0].Diagnostics)
	}
	if _, ok := diagCodes["r10-query-row-escape"]; !ok {
		t.Errorf("serve diagnostics missing r10-query-row-escape, got %+v", resps[0].Diagnostics)
	}

	// Hover checks
	if resps[1].Hover == nil || !strings.Contains(resps[1].Hover.Contents, "Effects: pure (no_alloc, no_gc, no_host_io)") {
		t.Errorf("expected pure effect summary on pureAdd hover, got %+v", resps[1].Hover)
	}
	if !strings.Contains(resps[1].Hover.Contents, "@no_alloc") {
		t.Errorf("expected decorator prefix on pureAdd hover, got %s", resps[1].Hover.Contents)
	}
	if resps[2].Hover == nil || !strings.Contains(resps[2].Hover.Contents, "Effects: heap_alloc, gc_touch") {
		t.Errorf("expected heap_alloc, gc_touch on badMix hover, got %+v", resps[2].Hover)
	}
	if resps[3].Hover == nil || !strings.Contains(resps[3].Hover.Contents, "Effects: host_io") {
		t.Errorf("expected host_io on logInfo hover, got %+v", resps[3].Hover)
	}
}
