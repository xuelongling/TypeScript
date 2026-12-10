// SPDX-License-Identifier: Apache-2.0
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestLspE5AndE6HoverCompletionDiagnostics(t *testing.T) {
	files := map[string]string{
		"/src/main.ts": strings.Join([]string{
			`@component class Pos { x: f32 = 0 as f32; }`,
			`@component class Alive { tag: u32 = 1 as u32; }`,
			`@component class Dead { tag: u32 = 0 as u32; }`,
			`@system`,
			`@no_alloc`,
			`@no_gc`,
			`@no_host_io`,
			`export function ecsV2(q: Query<[Read<Pos>, With<Alive>, Without<Dead>]>, cmds: CommandBuffer): void {`,
			`  for (const [p] of q) {`,
			`    const _ = p.x;`,
			`  }`,
			`  const h = cmds.spawn(new Pos());`,
			`  cmds.despawn(h);`,
			`}`,
			`@gpu_kernel({ workgroupSize: [16, 16, 1] })`,
			`export function gpuV2(out: StorageBuffer<u32>): void {`,
			`  const tile = declareWorkgroupShared<u32>(64);`,
			`  const li: u32 = gpuLocalInvocationIndex();`,
			`  tile[li % tile.length] = li;`,
			`  gpuWorkgroupBarrier();`,
			`  gpuAtomicAdd(out, li, tile[li % tile.length]);`,
			`}`,
			`export function badE5E6(b: StorageBuffer<f32>, c: CommandBuffer): CommandBuffer {`,
			`  gpuAtomicAdd(b, 0 as u32, 1.0 as f32);`,
			`  return c;`,
			`}`,
		}, "\n"),
	}

	reqs := []Request{
		{Action: "diagnostics", File: "/src/main.ts", Files: files},
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 7, Character: 18},       // ecsV2
		{Action: "hover", File: "/src/main.ts", Files: files, Line: 16, Character: 9},       // tile: WorkgroupShared<u32>
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 11, Character: 17}, // cmds. -> spawn, despawn, addComponent, removeComponent (no __tsfgCommandBuffer)
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 18, Character: 17}, // tile. -> length (no __tsfgWorkgroupShared)
		{Action: "completion", File: "/src/main.ts", Files: files, Line: 19, Character: 2},  // top-level E5/E6 builtins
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

	codes := map[string]bool{}
	for _, d := range resps[0].Diagnostics {
		codes[d.Code] = true
		if d.Range.Start.Line <= 21 {
			t.Errorf("unexpected diagnostic inside clean ecsV2/gpuV2: %+v", d)
		}
	}
	if !codes["r10-cmdbuf-escape"] {
		t.Errorf("expected r10-cmdbuf-escape diagnostic, got %+v", resps[0].Diagnostics)
	}
	if !codes["r11-gpu-atomic-type"] {
		t.Errorf("expected r11-gpu-atomic-type diagnostic, got %+v", resps[0].Diagnostics)
	}

	if resps[1].Hover == nil || !strings.Contains(resps[1].Hover.Contents, "Effects: pure (no_alloc, no_gc, no_host_io)") {
		t.Errorf("expected pure effect summary on ecsV2 hover, got %+v", resps[1].Hover)
	}
	if resps[2].Hover == nil || !strings.Contains(resps[2].Hover.Contents, "WorkgroupShared<u32>") {
		t.Errorf("expected WorkgroupShared<u32> hover on tile, got %+v", resps[2].Hover)
	}

	cmdLabels := map[string]bool{}
	for _, it := range resps[3].Completions {
		cmdLabels[it.Label] = true
		if strings.HasPrefix(it.Label, "__tsfg") {
			t.Errorf("internal brand %q leaked into CommandBuffer completions", it.Label)
		}
	}
	for _, want := range []string{"spawn", "despawn", "addComponent", "removeComponent"} {
		if !cmdLabels[want] {
			t.Errorf("CommandBuffer member completions missing %q (got %v)", want, cmdLabels)
		}
	}

	sharedLabels := map[string]bool{}
	for _, it := range resps[4].Completions {
		sharedLabels[it.Label] = true
		if strings.HasPrefix(it.Label, "__tsfg") {
			t.Errorf("internal brand %q leaked into WorkgroupShared completions", it.Label)
		}
	}
	if !sharedLabels["length"] {
		t.Errorf("WorkgroupShared member completions missing length (got %v)", sharedLabels)
	}

	topLabels := map[string]bool{}
	for _, it := range resps[5].Completions {
		topLabels[it.Label] = true
	}
	for _, want := range []string{"With", "Without", "Changed", "CommandBuffer", "WorkgroupShared", "declareWorkgroupShared", "gpuWorkgroupBarrier", "gpuAtomicAdd", "gpuAtomicCompareExchange", "gpuLocalInvocationIndex"} {
		if !topLabels[want] {
			t.Errorf("top-level completions missing E5/E6 builtin %q", want)
		}
	}
}
