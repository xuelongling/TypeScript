// SPDX-License-Identifier: Apache-2.0
// Tests for Wave P4-4A GPU Compute v3 frontend contracts: BindlessBuffers, BindlessTextures2D,
// PushConstants, IndirectDispatchArgs, subgroup ops, f16/Vec4f loads, BDA rejection, WebGPU rejection.
package hir_test

import (
	"context"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func compileGpuV3(t *testing.T, target, src string) schema.Response {
	t.Helper()
	return hir.CompileV1(context.Background(), schema.Request{
		RootFile: "/src/main.ts",
		Files:    []schema.InputFile{{Path: "/src/main.ts", Content: src}},
		Target:   target,
	})
}

func hasGpuDiagCode(diags []schema.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func findGpuFn(prog *schema.Program, name string) *schema.Function {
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

func TestP4GpuV3BindlessSubgroupsAndIndirect(t *testing.T) {
	t.Parallel()
	src := `
@value
class PushParams {
	dt: f32 = 0.016 as f32;
	chunkCount: u32 = 256 as u32;
	pad0: u32 = 0 as u32;
	pad1: u32 = 0 as u32;
}

@gpu_kernel({ workgroupSize: [64, 1, 1], nonDeterministic: true, indirect: true })
export function updateParticlesV3(
	chunks: BindlessBuffers<Vec4f>,
	halfBufs: BindlessBuffers<f16>,
	textures: BindlessTextures2D<Vec4f>,
	params: PushConstants<PushParams>,
	argsOut: StorageBuffer<IndirectDispatchArgs>,
): void {
	const gid: u32 = gpuGlobalInvocationIdX();
	const chunkId: u32 = (gid % params.value.chunkCount) as u32;
	const p: Vec4f = chunks[chunkId][gid];
	const baseP: Vec4f = chunks[0 as u32][0 as u32];
	const halfVal: f16 = halfBufs[chunkId][gid];
	const unpacked: Vec2f = gpuUnpackHalf2x16(gid);
	const packed: u32 = gpuPackHalf2x16(unpacked);
	const color: Vec4f = gpuTextureSample2D(textures[chunkId], unpacked.x, unpacked.y);
	const texel: Vec4f = gpuTextureLoad2D(textures[0 as u32], 0 as u32, 0 as u32);
	const sum: f32 = gpuSubgroupAdd(p.x + baseP.x + color.x + texel.x + toF32(halfVal));
	const leader: f32 = gpuSubgroupBroadcast(sum, 0 as u32);
	chunks[chunkId][gid] = vec4f(leader, unpacked.y, toF32(packed), params.value.dt);
	if (gid === (0 as u32)) {
		argsOut[0 as u32] = indirectDispatchArgs(params.value.chunkCount, 1 as u32, 1 as u32);
	}
}
`
	resp := compileGpuV3(t, "windows-x86_64-msvc", src)
	if resp.Status != "ok" {
		t.Fatalf("expected clean compilation, got diagnostics: %+v", resp.Diagnostics)
	}
	fn := findGpuFn(resp.Program, "updateParticlesV3")
	if fn == nil || fn.GpuKernel == nil {
		t.Fatalf("missing GpuKernel metadata")
	}
	gk := fn.GpuKernel
	if len(gk.WorkgroupDims) != 3 || gk.WorkgroupDims[0] != 64 || gk.WorkgroupDims[1] != 1 || gk.WorkgroupDims[2] != 1 {
		t.Fatalf("unexpected workgroup dims: %+v", gk.WorkgroupDims)
	}
	if len(gk.Bindings) != 5 {
		t.Fatalf("expected 5 bindings, got %d: %+v", len(gk.Bindings), gk.Bindings)
	}
	wantSpaces := []string{
		"bindless_buffer_array",
		"bindless_buffer_array",
		"bindless_texture_2d_array",
		"push_constant",
		"storage_readwrite",
	}
	for i, want := range wantSpaces {
		if gk.Bindings[i].AddressSpace != want {
			t.Fatalf("binding[%d] addressSpace = %q, want %q", i, gk.Bindings[i].AddressSpace, want)
		}
	}
	hasNonDet, hasIndirect := false, false
	for _, m := range fn.Markers {
		if m == "gpu_nondeterministic" {
			hasNonDet = true
		}
		if m == "gpu_indirect" {
			hasIndirect = true
		}
	}
	if !hasNonDet || !hasIndirect {
		t.Fatalf("expected gpu_nondeterministic and gpu_indirect markers, got %+v", fn.Markers)
	}
}

func TestP4GpuV3RejectsBdaAndInvalidIndicesAndPushConstantLimit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
		code string
	}{
		{
			name: "bda-param-type",
			src: `
declare class GpuPointer<T> { addr: u64; }
@gpu_kernel({ workgroupSize: 64 })
export function badPtr(p: GpuPointer<f32>): void {}
`,
			code: "r11-gpu-forbid-bda",
		},
		{
			name: "bda-u64-index",
			src: `
@gpu_kernel({ workgroupSize: 64 })
export function badIdx(bufs: BindlessBuffers<f32>): void {
	const idx: u64 = 1 as u64;
	const v: f32 = bufs[idx][0 as u32];
}
`,
			code: "r11-gpu-forbid-bda",
		},
		{
			name: "bda-intrinsic",
			src: `
declare function gpuLoadPtr(addr: u64): f32;
@gpu_kernel({ workgroupSize: 64 })
export function badIntr(): void {
	const a: u64 = 0 as u64;
	const v: f32 = gpuLoadPtr(a);
}
`,
			code: "r11-gpu-forbid-bda",
		},
		{
			name: "non-u32-bindless-index",
			src: `
@gpu_kernel({ workgroupSize: 64 })
export function badI32Idx(bufs: BindlessBuffers<f32>): void {
	const idx: i32 = 1 as i32;
	const v: f32 = bufs[idx][0 as u32];
}
`,
			code: "r11-gpu-bindless-index-type",
		},
		{
			name: "push-constant-overflow",
			src: `
@value
class TooBig {
	a: Mat4f = mat4f(1,0,0,0, 0,1,0,0, 0,0,1,0, 0,0,0,1);
	b: Mat4f = mat4f(1,0,0,0, 0,1,0,0, 0,0,1,0, 0,0,0,1);
	c: f32 = 1 as f32;
}
@gpu_kernel({ workgroupSize: 64 })
export function badPush(pc: PushConstants<TooBig>): void {
	const x: f32 = pc.value.c;
}
`,
			code: "r11-gpu-push-constant-limit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileGpuV3(t, "windows-x86_64-msvc", tc.src)
			if resp.Status == "ok" || !hasGpuDiagCode(resp.Diagnostics, tc.code) {
				t.Fatalf("expected error code %q, got status=%s diags=%+v", tc.code, resp.Status, resp.Diagnostics)
			}
		})
	}
}

func TestP4GpuV3WebGpuRejectsMultiTextureBindlessAllowsBufferOnly(t *testing.T) {
	t.Parallel()
	texSrc := `
@gpu_kernel({ workgroupSize: 64, nonDeterministic: true })
export function badTexWeb(textures: BindlessTextures2D<Vec4f>, out: StorageBuffer<Vec4f>): void {
	const gid: u32 = gpuGlobalInvocationIdX();
	out[gid] = gpuTextureLoad2D(textures[gid], 0 as u32, 0 as u32);
}
`
	texResp := compileGpuV3(t, "wasm32-web", texSrc)
	if texResp.Status == "ok" || !hasGpuDiagCode(texResp.Diagnostics, "r11-gpu-webgpu-no-bindless-textures") {
		t.Fatalf("expected r11-gpu-webgpu-no-bindless-textures on wasm32-web, got status=%s diags=%+v", texResp.Status, texResp.Diagnostics)
	}

	bufSrc := `
@gpu_kernel({ workgroupSize: 64, nonDeterministic: true })
export function okBufWeb(chunks: BindlessBuffers<f32>): void {
	const gid: u32 = gpuGlobalInvocationIdX();
	chunks[0 as u32][gid] = chunks[0 as u32][gid] + (1.0 as f32);
}
`
	bufResp := compileGpuV3(t, "wasm32-web", bufSrc)
	if bufResp.Status != "ok" {
		t.Fatalf("expected buffer-only BindlessBuffers to succeed on wasm32-web, got %+v", bufResp.Diagnostics)
	}
}
