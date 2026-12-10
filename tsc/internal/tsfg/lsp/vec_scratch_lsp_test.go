// SPDX-License-Identifier: Apache-2.0
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLspE1AndE2HoverCompletionDiagnostics(t *testing.T) {
	files := map[string]string{
		"/src/main.ts": strings.Join([]string{
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function pureScratchMath(sp: Span<u8>): f32 {`,
			`  const v = vec3f(1.0 as f32, 2.0 as f32, 3.0 as f32);`,
			`  const r = byteReader(sp);`,
			`  const total = withScratch((arena) => {`,
			`    const s = arena.allocSpan<f32>(2 as u32);`,
			`    s[0] = v.x + toF32(r.readU8());`,
			`    return s[0];`,
			`  });`,
			`  return total;`,
			`}`,
			`export function badScratch(): void {`,
			`  const leaked = withScratch((arena) => arena.allocSpan<string>(2 as u32));`,
			`  void leaked;`,
			`}`,
		}, "\n"),
	}

	reqs := []Request{
		{Action: "diagnostics", File: "/src/main.ts", Files: files},
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 3, Character: 18},      // pureScratchMath
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 4, Character: 8},       // v: Vec3f
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 5, Character: 8},       // r: ByteReader
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 7, Character: 10},      // s: ScratchSpan<f32>
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 8, Character: 13}, // v. -> x,y,z (no __tsfgVecKind)
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 8, Character: 25}, // r. -> readU8, offset, ... (no __tsfgByteReader)
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 11, Character: 9}, // top-level builtins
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
		t.Fatalf("expected %d responses, got %d", len(reqs), len(lines))
	}
	resps := make([]Response, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &resps[i]); err != nil {
			t.Fatalf("unmarshal response %d: %v", i, err)
		}
	}

	// 1. Diagnostics: r01-scratch-managed-elem and r03-scratch-escape surfaced; zero errors on pureScratchMath
	codes := map[string]bool{}
	for _, d := range resps[0].Diagnostics {
		codes[d.Code] = true
		if d.Range.Start.Line <= 12 {
			t.Errorf("unexpected diagnostic inside pureScratchMath: %+v", d)
		}
	}
	if !codes["r01-scratch-managed-elem"] {
		t.Errorf("expected r01-scratch-managed-elem diagnostic, got %+v", resps[0].Diagnostics)
	}
	if !codes["r03-scratch-escape"] {
		t.Errorf("expected r03-scratch-escape diagnostic, got %+v", resps[0].Diagnostics)
	}

	// 2. Hover checks
	if resps[1].Hover == nil || !strings.Contains(resps[1].Hover.Contents, "Effects: pure (no_alloc, no_gc, no_host_io)") {
		t.Errorf("expected pure effect summary on pureScratchMath hover, got %+v", resps[1].Hover)
	}
	if resps[2].Hover == nil || !strings.Contains(resps[2].Hover.Contents, "Vec3f") {
		t.Errorf("expected Vec3f hover on v, got %+v", resps[2].Hover)
	}
	if resps[3].Hover == nil || !strings.Contains(resps[3].Hover.Contents, "ByteReader") {
		t.Errorf("expected ByteReader hover on r, got %+v", resps[3].Hover)
	}
	if resps[4].Hover == nil || !strings.Contains(resps[4].Hover.Contents, "ScratchSpan<f32>") {
		t.Errorf("expected ScratchSpan<f32> hover on s, got %+v", resps[4].Hover)
	}

	// 3. Member completion on Vec3f (`v.`)
	vecLabels := map[string]bool{}
	for _, it := range resps[5].Completions {
		vecLabels[it.Label] = true
		if strings.HasPrefix(it.Label, "__tsfg") {
			t.Errorf("internal brand %q leaked into Vec3f completions", it.Label)
		}
	}
	for _, want := range []string{"x", "y", "z"} {
		if !vecLabels[want] {
			t.Errorf("Vec3f member completions missing %q (got %v)", want, vecLabels)
		}
	}

	// 4. Member completion on ByteReader (`r.`)
	brLabels := map[string]bool{}
	for _, it := range resps[6].Completions {
		brLabels[it.Label] = true
		if strings.HasPrefix(it.Label, "__tsfg") {
			t.Errorf("internal brand %q leaked into ByteReader completions", it.Label)
		}
	}
	for _, want := range []string{"offset", "remaining", "seek", "readU8", "readI32LE", "readF64BE"} {
		if !brLabels[want] {
			t.Errorf("ByteReader member completions missing %q", want)
		}
	}

	// 5. Top-level completion includes E1/E2 builtins
	topLabels := map[string]bool{}
	for _, it := range resps[7].Completions {
		topLabels[it.Label] = true
	}
	for _, want := range []string{"withScratch", "ScratchArena", "ScratchSpan", "Vec3f", "Mat4f", "vecAdd", "quatMul", "mat4Mul", "byteReader", "byteWriter"} {
		if !topLabels[want] {
			t.Errorf("top-level completions missing %q", want)
		}
	}
}
