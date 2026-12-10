// SPDX-License-Identifier: Apache-2.0
// Tests for E5 ECS v2 (With/Without/Changed filters, CommandBuffer) and E6 GPU Compute v2 (3D workgroup, WorkgroupShared, atomics).
package hir

import (
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func compileEcsGpu(t *testing.T, src string) schema.Response {
	t.Helper()
	return compileTestFiles(t, "/src/main.ts", map[string]string{"/src/main.ts": src})
}

func hasCode(diags []schema.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestE5EcsQueryFiltersAndTupleProjection(t *testing.T) {
	t.Parallel()
	src := `
@component
class Pos {
	x: f32 = 0 as f32;
	y: f32 = 0 as f32;
	constructor(x: f32, y: f32) { this.x = x; this.y = y; }
}

@component
class Vel {
	vx: f32 = 0 as f32;
	vy: f32 = 0 as f32;
	constructor(vx: f32, vy: f32) { this.vx = vx; this.vy = vy; }
}

@component
class Alive {
	tag: u32 = 1 as u32;
}

@component
class Dead {
	tag: u32 = 0 as u32;
}

@component
class Config {
	scale: f32 = 1 as f32;
}

@system
export function integrateFiltered(
	q: Query<[Read<Pos>, Write<Vel>, With<Alive>, Without<Dead>, Changed<Config>]>,
	dt: f32,
): void {
	for (const [p, v] of q) {
		v.vx = v.vx + p.x * dt;
		v.vy = v.vy + p.y * dt;
	}
}

@system
export function interleavedFilters(
	q: Query<[With<Alive>, Read<Pos>, Without<Dead>, Write<Vel>, Changed<Pos>]>,
): void {
	for (const [p, v] of q) {
		v.vx = p.x;
	}
}

@system
export function filterOnly(q: Query<[With<Alive>, Without<Dead>]>): i32 {
	let count: i32 = 0 as i32;
	for (const [] of q) {
		count = (count + (1 as i32)) as i32;
	}
	return count;
}
`
	resp := compileEcsGpu(t, src)
	if resp.Status != "ok" {
		t.Fatalf("expected clean compilation, got diagnostics: %+v", resp.Diagnostics)
	}

	fn1 := findCompiledFn(resp.Program, "integrateFiltered")
	if fn1 == nil || fn1.EcsSystem == nil {
		t.Fatalf("missing EcsSystem metadata for integrateFiltered")
	}
	ecs1 := fn1.EcsSystem
	if len(ecs1.Accesses) != 2 || ecs1.Accesses[0].Component != "Pos" || ecs1.Accesses[0].Access != "read" || ecs1.Accesses[0].ParamIndex != 0 ||
		ecs1.Accesses[1].Component != "Vel" || ecs1.Accesses[1].Access != "write" || ecs1.Accesses[1].ParamIndex != 1 {
		t.Fatalf("unexpected Accesses: %+v", ecs1.Accesses)
	}
	if len(ecs1.WithComponents) != 1 || ecs1.WithComponents[0].Component != "Alive" {
		t.Fatalf("unexpected WithComponents: %+v", ecs1.WithComponents)
	}
	if len(ecs1.WithoutComponents) != 1 || ecs1.WithoutComponents[0].Component != "Dead" {
		t.Fatalf("unexpected WithoutComponents: %+v", ecs1.WithoutComponents)
	}
	if len(ecs1.ChangedComponents) != 1 || ecs1.ChangedComponents[0].Component != "Config" {
		t.Fatalf("unexpected ChangedComponents: %+v", ecs1.ChangedComponents)
	}

	fn2 := findCompiledFn(resp.Program, "interleavedFilters")
	if fn2 == nil || fn2.EcsSystem == nil || len(fn2.EcsSystem.Accesses) != 2 ||
		fn2.EcsSystem.Accesses[0].Component != "Pos" || fn2.EcsSystem.Accesses[0].ParamIndex != 0 ||
		fn2.EcsSystem.Accesses[1].Component != "Vel" || fn2.EcsSystem.Accesses[1].ParamIndex != 1 {
		t.Fatalf("interleaved filter query Accesses mismatch: %+v", fn2.EcsSystem)
	}

	fn3 := findCompiledFn(resp.Program, "filterOnly")
	if fn3 == nil || fn3.EcsSystem == nil || len(fn3.EcsSystem.Accesses) != 0 || len(fn3.EcsSystem.WithComponents) != 1 || len(fn3.EcsSystem.WithoutComponents) != 1 {
		t.Fatalf("filterOnly EcsSystem mismatch: %+v", fn3.EcsSystem)
	}
}

func TestE5CommandBufferZeroAllocLowering(t *testing.T) {
	t.Parallel()
	src := `
@component
class Pos {
	x: f32 = 0 as f32;
	y: f32 = 0 as f32;
	constructor(x: f32, y: f32) { this.x = x; this.y = y; }
}

@component
class Alive {
	hp: i32 = 10 as i32;
	constructor(hp: i32) { this.hp = hp; }
}

@system
@no_alloc
@no_gc
@no_host_io
export function lifecycleSystem(
	q: Query<[Read<Pos>, With<Alive>]>,
	cmds: CommandBuffer,
	target: Handle<unknown>,
): void {
	const spawned: Handle<unknown> = cmds.spawn(new Pos(1 as f32, 2 as f32), new Alive(100 as i32));
	const spawnedArr: Handle<unknown> = cmds.spawn([new Pos(3 as f32, 4 as f32)]);
	cmds.addComponent(spawned, new Alive(50 as i32));
	cmds.removeComponent<Alive>(spawnedArr);
	cmds.despawn(target);
	withScratch((arena: ScratchArena): i32 => {
		const buf: ScratchSpan<f32> = arena.allocSpan<f32>(4 as u32);
		for (const [p] of q) {
			buf[0] = p.x;
		}
		cmds.despawn(spawned);
		return 0 as i32;
	});
}
`
	resp := compileEcsGpu(t, src)
	if resp.Status != "ok" {
		t.Fatalf("expected zero-alloc CommandBuffer @system to compile cleanly, got: %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "lifecycleSystem")
	if fn == nil || fn.EcsSystem == nil {
		t.Fatalf("missing EcsSystem for lifecycleSystem")
	}
	if fn.EcsSystem.CommandParam != "cmds" {
		t.Fatalf("expected CommandParam 'cmds', got %q", fn.EcsSystem.CommandParam)
	}
	if len(fn.EcsSystem.ScalarParam) != 1 || fn.EcsSystem.ScalarParam[0].Name != "target" {
		t.Fatalf("expected single ScalarParam 'target', got %+v", fn.EcsSystem.ScalarParam)
	}

	ops := map[string]int{}
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "ecs_cmd" {
			ops[e.Op]++
		}
	})
	if ops["spawn"] != 2 || ops["add_component"] != 1 || ops["remove_component"] != 1 || ops["despawn"] != 2 {
		t.Fatalf("unexpected ecs_cmd ops counts: %+v", ops)
	}
}

func TestE5RejectsInvalidFilterAndCommandBufferEscapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
		code string
	}{
		{
			name: "with_plain_class",
			src: `
class NotComp { x: i32 = 0 as i32; }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>, With<NotComp>]>): void {
	for (const [p] of q) { const _ = p.x; }
}`,
			code: "r10-component-nonvalue",
		},
		{
			name: "without_value_only",
			src: `
@value class ValOnly { x: i32 = 0 as i32; }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>, Without<ValOnly>]>): void {
	for (const [p] of q) { const _ = p.x; }
}`,
			code: "r10-component-nonvalue",
		},
		{
			name: "changed_plain_class",
			src: `
class NotComp { x: i32 = 0 as i32; }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>, Changed<NotComp>]>): void {
	for (const [p] of q) { const _ = p.x; }
}`,
			code: "r10-component-nonvalue",
		},
		{
			name: "cmdbuf_return_escape",
			src: `
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): CommandBuffer {
	return cmds;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_global_escape",
			src: `
let leaked: CommandBuffer | undefined = undefined;
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	leaked = cmds;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_field_escape",
			src: `
class Holder { c: CommandBuffer | undefined = undefined; }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	const _ = cmds;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_helper_param_escape",
			src: `
function helper(c: CommandBuffer): void { c.spawn(); }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	helper(cmds);
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_closure_capture_escape",
			src: `
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	const fn = (): Handle<unknown> => cmds.spawn();
	const _ = fn;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_unknown_cast_escape",
			src: `
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	const u: unknown = cmds as unknown;
	const _ = u;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_array_lit_escape",
			src: `
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	const arr = [cmds];
	const _ = arr;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_object_lit_escape",
			src: `
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	const obj = { c: cmds };
	const _ = obj;
}`,
			code: "r10-cmdbuf-escape",
		},
		{
			name: "cmdbuf_spawn_non_component",
			src: `
class ManagedObj { x: i32 = 1 as i32; }
@component class Pos { x: f32 = 0 as f32; }
@system export function s(q: Query<[Read<Pos>]>, cmds: CommandBuffer): void {
	cmds.spawn(new ManagedObj());
}`,
			code: "r10-component-nonvalue",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := compileEcsGpu(t, tc.src)
			if resp.Status == "ok" || !hasCode(resp.Diagnostics, tc.code) {
				t.Fatalf("expected diagnostic %s, got status=%s diags=%+v", tc.code, resp.Status, resp.Diagnostics)
			}
		})
	}
}

func TestE6GpuV2Workgroup3DSharedAndAtomics(t *testing.T) {
	t.Parallel()
	src := `
@value
class TileCell {
	pos: Vec2f;
	weight: f32;
	constructor(pos: Vec2f, weight: f32) {
		this.pos = pos;
		this.weight = weight;
	}
}

const TILE_ELEMS = 64;

@gpu_kernel({ workgroupSize: [16, 16, 1] })
export function tileAndAtomics(
	input: StorageReadBuffer<f32>,
	outF: StorageBuffer<f32>,
	histU: StorageBuffer<u32>,
	histI: StorageBuffer<i32>,
): void {
	const tile = declareWorkgroupShared<f32>(256);
	const cells = declareWorkgroupShared<TileCell>(TILE_ELEMS);
	const localBins = declareWorkgroupShared<u32>(64 as u32);
	const localSigned = declareWorkgroupShared<i32>(64);

	const lx: u32 = gpuLocalInvocationIdX();
	const ly: u32 = gpuLocalInvocationIdY();
	const lz: u32 = gpuLocalInvocationIdZ();
	const wx: u32 = gpuWorkgroupIdX();
	const wy: u32 = gpuWorkgroupIdY();
	const wz: u32 = gpuWorkgroupIdZ();
	const li: u32 = gpuLocalInvocationIndex();

	const idx: u32 = (wx * (16 as u32) + lx + wy + wz + ly + lz) as u32;
	tile[li] = input[idx];
	cells[li % (64 as u32)] = new TileCell(vec2f(tile[li], 1.0 as f32), 0.5 as f32);
	localBins[li % (64 as u32)] = 0 as u32;
	localSigned[li % (64 as u32)] = 0 as i32;
	gpuWorkgroupBarrier();

	const bin: u32 = (li % localBins.length) as u32;
	const a1: u32 = gpuAtomicAdd(localBins, bin, 1 as u32);
	const a2: u32 = gpuAtomicSub(histU, bin, 1 as u32);
	const a3: u32 = gpuAtomicMin(histU, bin, a1);
	const a4: u32 = gpuAtomicMax(histU, bin, a2);
	const a5: u32 = gpuAtomicAnd(histU, bin, a3);
	const a6: u32 = gpuAtomicOr(histU, bin, a4);
	const a7: u32 = gpuAtomicXor(histU, bin, a5);
	const a8: u32 = gpuAtomicExchange(histU, bin, a6);
	const a9: u32 = gpuAtomicCompareExchange(localBins, bin, a7, a8);

	const s1: i32 = gpuAtomicAdd(localSigned, bin, 2 as i32);
	const s2: i32 = gpuAtomicCompareExchange(histI, bin, s1, 5 as i32);
	outF[idx] = tile[li] + cells[bin].weight + checked_f32_from_u32(a9) + checked_f32_from_i32(s2);
}

@gpu_kernel({ workgroupSize: [8 as u32, 8 as u32, 16 as u32] as const })
export function exactLimits(out: StorageBuffer<u32>): void {
	const maxShared = declareWorkgroupShared<u32>(4096);
	const i: u32 = gpuLocalInvocationIndex();
	maxShared[i] = i;
	gpuWorkgroupBarrier();
	out[i] = maxShared[i];
}
`
	resp := compileEcsGpu(t, src)
	if resp.Status != "ok" {
		t.Fatalf("expected E6 GPU v2 kernels to compile cleanly, got: %+v", resp.Diagnostics)
	}

	fn := findCompiledFn(resp.Program, "tileAndAtomics")
	if fn == nil || fn.GpuKernel == nil {
		t.Fatalf("missing GpuKernel for tileAndAtomics")
	}
	gk := fn.GpuKernel
	if gk.WorkgroupSize != 256 || len(gk.WorkgroupDims) != 3 || gk.WorkgroupDims[0] != 16 || gk.WorkgroupDims[1] != 16 || gk.WorkgroupDims[2] != 1 {
		t.Fatalf("unexpected 3D workgroup dims: size=%d dims=%+v", gk.WorkgroupSize, gk.WorkgroupDims)
	}
	// tile: 256*4=1024, cells: 64*16=1024 (Vec2f=8@8, f32=4@4 -> alignUp(12,8)=16), localBins: 64*4=256, localSigned: 64*4=256 -> total 2560
	if len(gk.SharedBuffers) != 4 || gk.TotalSharedBytes != 2560 {
		t.Fatalf("unexpected shared buffers/total bytes: count=%d total=%d bufs=%+v", len(gk.SharedBuffers), gk.TotalSharedBytes, gk.SharedBuffers)
	}

	builtins := map[string]int{}
	atomics := map[string]int{}
	sharedDecls := 0
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		switch e.Kind {
		case "gpu_builtin":
			builtins[e.Op]++
		case "gpu_atomic":
			atomics[e.Op]++
		case "gpu_shared":
			sharedDecls++
		}
	})
	for _, wantB := range []string{
		"gpuLocalInvocationIdX", "gpuLocalInvocationIdY", "gpuLocalInvocationIdZ",
		"gpuWorkgroupIdX", "gpuWorkgroupIdY", "gpuWorkgroupIdZ",
		"gpuLocalInvocationIndex", "gpuWorkgroupBarrier",
	} {
		if builtins[wantB] == 0 {
			t.Errorf("missing gpu_builtin op %q in HIR", wantB)
		}
	}
	for _, wantA := range []string{
		"gpuAtomicAdd", "gpuAtomicSub", "gpuAtomicMin", "gpuAtomicMax",
		"gpuAtomicAnd", "gpuAtomicOr", "gpuAtomicXor", "gpuAtomicExchange", "gpuAtomicCompareExchange",
	} {
		if atomics[wantA] == 0 {
			t.Errorf("missing gpu_atomic op %q in HIR", wantA)
		}
	}
	if sharedDecls != 4 {
		t.Fatalf("expected 4 gpu_shared expressions, got %d", sharedDecls)
	}

	fnMax := findCompiledFn(resp.Program, "exactLimits")
	if fnMax == nil || fnMax.GpuKernel == nil || fnMax.GpuKernel.WorkgroupSize != 1024 || fnMax.GpuKernel.TotalSharedBytes != 16384 {
		t.Fatalf("exactLimits boundary metadata mismatch: %+v", fnMax.GpuKernel)
	}
}

func TestE6GpuV2RejectsIllegalWorkgroupSharedAndAtomics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
		code string
	}{
		{
			name: "wg_3d_over_1024",
			src: `@gpu_kernel({ workgroupSize: [32, 32, 2] })
export function k(b: StorageBuffer<u32>): void { b[0] = 1 as u32; }`,
			code: "r11-gpu-workgroup-size",
		},
		{
			name: "wg_3d_zero_dim",
			src: `@gpu_kernel({ workgroupSize: [0, 16, 1] })
export function k(b: StorageBuffer<u32>): void { b[0] = 1 as u32; }`,
			code: "r11-gpu-workgroup-size",
		},
		{
			name: "wg_3d_wrong_arity",
			src: `@gpu_kernel({ workgroupSize: [16, 16] })
export function k(b: StorageBuffer<u32>): void { b[0] = 1 as u32; }`,
			code: "r11-gpu-workgroup-size",
		},
		{
			name: "wg_scalar_over_1024",
			src: `@gpu_kernel({ workgroupSize: 2048 })
export function k(b: StorageBuffer<u32>): void { b[0] = 1 as u32; }`,
			code: "r11-gpu-workgroup-size",
		},
		{
			name: "shared_single_over_16k",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<u32>(4097);
	b[0] = s[0];
}`,
			code: "r11-gpu-shared-limit",
		},
		{
			name: "shared_sum_over_16k",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<f32>): void {
	const a = declareWorkgroupShared<f32>(2048);
	const c = declareWorkgroupShared<f32>(2049);
	b[0] = a[0] + c[0];
}`,
			code: "r11-gpu-shared-limit",
		},
		{
			name: "shared_non_const_length",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>, n: u32): void {
	const s = declareWorkgroupShared<u32>(n);
	b[0] = s[0];
}`,
			code: "r11-gpu-shared-limit",
		},
		{
			name: "shared_zero_length",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<u32>(0);
	b[0] = s[0];
}`,
			code: "r11-gpu-shared-limit",
		},
		{
			name: "shared_f64_elem_forbidden",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<f64>(16);
	const _ = s.length;
	b[0] = 1 as u32;
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "shared_escape_global",
			src: `let g: WorkgroupShared<u32> | undefined = undefined;
@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<u32>(16);
	g = s;
	b[0] = 1 as u32;
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "shared_escape_helper_param",
			src: `function sink(s: WorkgroupShared<u32>): u32 { return s[0]; }
@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<u32>(16);
	b[0] = sink(s);
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "shared_escape_cast_unknown",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<u32>): void {
	const s = declareWorkgroupShared<u32>(16);
	const u: unknown = s as unknown;
	const _ = u;
	b[0] = 1 as u32;
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "atomic_outside_kernel",
			src: `export function cpuAtomic(b: StorageBuffer<u32>): u32 {
	return gpuAtomicAdd(b, 0 as u32, 1 as u32);
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "local_id_outside_kernel",
			src: `export function cpuLocalId(): u32 {
	return gpuLocalInvocationIdX();
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "shared_outside_kernel",
			src: `export function cpuFn(): u32 {
	const s = declareWorkgroupShared<u32>(16);
	return s.length;
}`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "barrier_outside_kernel",
			src:  `export function cpuFn(): void { gpuWorkgroupBarrier(); }`,
			code: "r11-gpu-illegal-effect",
		},
		{
			name: "atomic_f32_storage",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<f32>): void {
	const i: u32 = gpuGlobalInvocationIdX();
	gpuAtomicAdd(b, i, 1.0 as f32);
}`,
			code: "r11-gpu-atomic-type",
		},
		{
			name: "atomic_f64_storage",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<f64>): void {
	const i: u32 = gpuGlobalInvocationIdX();
	gpuAtomicMax(b, i, 1.0 as f64);
}`,
			code: "r11-gpu-atomic-type",
		},
		{
			name: "atomic_bool_storage",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<bool>): void {
	const i: u32 = gpuGlobalInvocationIdX();
	gpuAtomicExchange(b, i, true);
}`,
			code: "r11-gpu-atomic-type",
		},
		{
			name: "atomic_readonly_storage",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageReadBuffer<u32>): void {
	const i: u32 = gpuGlobalInvocationIdX();
	gpuAtomicAdd(b, i, 1 as u32);
}`,
			code: "r11-gpu-atomic-type",
		},
		{
			name: "atomic_f32_shared",
			src: `@gpu_kernel({ workgroupSize: 64 })
export function k(b: StorageBuffer<f32>): void {
	const s = declareWorkgroupShared<f32>(64);
	const i: u32 = gpuLocalInvocationIndex();
	b[i] = gpuAtomicCompareExchange(s, i, 0.0 as f32, 1.0 as f32);
}`,
			code: "r11-gpu-atomic-type",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := compileEcsGpu(t, tc.src)
			if resp.Status == "ok" || !hasCode(resp.Diagnostics, tc.code) {
				t.Fatalf("expected diagnostic %s, got status=%s diags=%+v", tc.code, resp.Status, resp.Diagnostics)
			}
		})
	}
}
