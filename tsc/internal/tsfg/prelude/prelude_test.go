// SPDX-License-Identifier: Apache-2.0
package prelude

import (
	"strings"
	"testing"
)

func TestSourceAndPathHelpers(t *testing.T) {
	t.Parallel()
	src := Source()
	if src == "" || src != Dts {
		t.Fatalf("Source() must return non-empty Dts")
	}
	for _, want := range []string{
		"type i32 =",
		"type f64 =",
		"interface Span<T>",
		"interface ReadSpan<T>",
		"interface StringView",
		"declare function checked_i32_from_f64(",
		"declare function wrap_u8_from_i32(",
		"declare function reinterpret_u32_from_f32(",
		"declare function no_alloc<F>(target: F, context?: unknown): void;",
		"declare function no_gc<F>(target: F, context?: unknown): void;",
		"declare function no_host_io<F>(target: F, context?: unknown): void;",
		"declare function must_use<F>(target: F, context?: unknown): void;",
		"declare function interpreted(options?: { readonly reason?: string; readonly allowInHotLoop?: boolean }): (target: unknown, context?: unknown) => void;",
		"declare function interpreted<F>(target: F, context: unknown): void;",
		"declare function assertNever(value: never, message?: string): never;",
		"interface ReadScratchSpan<T>",
		"interface ScratchSpan<T>",
		"interface ScratchArena",
		"declare function withScratch<R>(body: (arena: ScratchArena) => R): R;",
		"interface Vec2f",
		"interface Vec3f",
		"interface Vec4f",
		"interface Quatf",
		"interface Mat4f",
		"declare function vec2f(x: f32, y: f32): Vec2f;",
		"declare function vec3f(x: f32, y: f32, z: f32): Vec3f;",
		"declare function vec4f(x: f32, y: f32, z: f32, w: f32): Vec4f;",
		"declare function quatfIdentity(): Quatf;",
		"declare function quatfFromAxisAngle(axis: Vec3f, angleRad: f32): Quatf;",
		"declare function mat4fIdentity(): Mat4f;",
		"declare function mat4fPerspective(fovYRad: f32, aspect: f32, near: f32, far: f32): Mat4f;",
		"declare function mat4fTRS(translation: Vec3f, rotation: Quatf, scale: Vec3f): Mat4f;",
		"declare function vecAdd<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V;",
		"declare function vecClamp<V extends Vec2f | Vec3f | Vec4f>(v: V, min: V, max: V): V;",
		"declare function quatMul(a: Quatf, b: Quatf): Quatf;",
		"declare function quatSlerp(a: Quatf, b: Quatf, t: f32): Quatf;",
		"declare function quatRotateVec3(q: Quatf, v: Vec3f): Vec3f;",
		"declare function mat4Mul(a: Mat4f, b: Mat4f): Mat4f;",
		"declare function mat4Transpose(m: Mat4f): Mat4f;",
		"declare function mat4TransformVec4(m: Mat4f, v: Vec4f): Vec4f;",
		"interface ByteReader",
		"interface ByteWriter",
		"writeUtf8(value: string): u32;",
		"reset(): void;",
		"type ScratchByteWriter = ByteWriter;",
		"declare function byteReader(view: ReadSpan<u8> | ReadScratchSpan<u8>): ByteReader;",
		"declare function byteWriter(view: Span<u8> | ScratchSpan<u8>): ByteWriter;",
		"declare function scratchByteWriter(view: ScratchSpan<u8>): ScratchByteWriter;",
		"declare function scratchWriteU8(span: ScratchSpan<u8>, offset: u32, val: u8): u32;",
		"declare function scratchWriteU16LE(span: ScratchSpan<u8>, offset: u32, val: u16): u32;",
		"declare function scratchWriteU32LE(span: ScratchSpan<u8>, offset: u32, val: u32): u32;",
		"declare function scratchWriteU64LE(span: ScratchSpan<u8>, offset: u32, val: u64): u32;",
		"declare function scratchWriteF32LE(span: ScratchSpan<u8>, offset: u32, val: f32): u32;",
		"declare function scratchWriteF64LE(span: ScratchSpan<u8>, offset: u32, val: f64): u32;",
		"declare function scratchWriteUtf8(span: ScratchSpan<u8>, offset: u32, s: string): u32;",
		"interface With<T>",
		"interface Without<T>",
		"interface Changed<T>",
		"interface CommandBuffer",
		"interface WorkgroupShared<T>",
		"declare function gpuLocalInvocationIdX(): u32;",
		"declare function gpuWorkgroupIdX(): u32;",
		"declare function gpuLocalInvocationIndex(): u32;",
		"declare function declareWorkgroupShared<T>(count: u32): WorkgroupShared<T>;",
		"declare function gpuWorkgroupBarrier(): void;",
		"declare function gpuAtomicAdd<T extends i32 | u32>",
		"declare function gpuAtomicCompareExchange<T extends i32 | u32>",
		"readonly workgroupSize?: u32 | readonly [u32, u32, u32]",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Source() missing expected declaration %q", want)
		}
	}
	if !IsVecMathType("Vec3f") || !IsVecMathType("Mat4f") || IsVecMathType("f32") {
		t.Fatalf("IsVecMathType checks failed")
	}
	if !IsScratchTypeName("ScratchArena") || !IsScratchTypeName("ScratchSpan") || !IsScratchTypeName("ReadScratchSpan") || IsScratchTypeName("Span") {
		t.Fatalf("IsScratchTypeName checks failed")
	}
	if !IsByteViewType("ByteReader") || !IsByteViewType("ByteWriter") || IsByteViewType("StringView") {
		t.Fatalf("IsByteViewType checks failed")
	}
	if !IsGpuAtomicFunc("gpuAtomicAdd") || !IsGpuAtomicFunc("gpuAtomicCompareExchange") || IsGpuAtomicFunc("gpuWorkgroupBarrier") {
		t.Fatalf("IsGpuAtomicFunc checks failed")
	}
	if !IsGpuIndexBuiltin("gpuLocalInvocationIdX") || !IsGpuIndexBuiltin("gpuWorkgroupIdZ") || !IsGpuIndexBuiltin("gpuLocalInvocationIndex") || IsGpuIndexBuiltin("gpuWorkgroupBarrier") {
		t.Fatalf("IsGpuIndexBuiltin checks failed")
	}
	if !IsPath(Path) || !IsPath("C:"+Path) || IsPath("/src/main.ts") {
		t.Fatalf("IsPath checks failed")
	}
}
