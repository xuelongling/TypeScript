// SPDX-License-Identifier: Apache-2.0
package hir

import (
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func TestE1ScratchLoweringAndEffects(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`function pureHelper(arena: ScratchArena): f32 {`,
		`  const tmp = arena.allocSpan<f32>(2 as u32);`,
		`  tmp[0] = 3.0 as f32;`,
		`  tmp[1] = 4.0 as f32;`,
		`  return tmp[0] + tmp[1];`,
		`}`,
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`export function scratchPipeline(src: ReadSpan<f32>, flag: bool): f32 {`,
		`  const scale: f32 = 2.0 as f32;`,
		`  const total = withScratch((arena) => {`,
		`    const buf = arena.allocSpan<f32>(4 as u32);`,
		`    const ro = arena.allocReadSpan(src);`,
		`    buf[0] = scale;`,
		`    let acc: f32 = buf[0];`,
		`    if (ro.length > (0 as u32)) {`,
		`      acc = acc + ro[0];`,
		`    }`,
		`    const inner = withScratch((innerArena) => {`,
		`      const b2 = innerArena.allocSpan<f32>(1 as u32);`,
		`      b2[0] = 1.5 as f32;`,
		`      return b2[0];`,
		`    });`,
		`    if (flag) {`,
		`      return acc + inner;`,
		`    }`,
		`    return acc;`,
		`  });`,
		`  const exprVal: f32 = flag ? withScratch((a) => {`,
		`    const s = a.allocSpan<f32>(1 as u32);`,
		`    s[0] = 5.0 as f32;`,
		`    return s[0];`,
		`  }) : (0.0 as f32);`,
		`  const helperVal: f32 = withScratch(pureHelper);`,
		`  return total + exprVal + helperVal;`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for pure scratch pipeline, got %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "scratchPipeline")
	if fn == nil {
		t.Fatalf("missing compiled function scratchPipeline")
	}
	if fn.NeedsEnv {
		t.Fatalf("inline withScratch must NOT allocate closure env (NeedsEnv=true)")
	}
	var hasScratchScope, hasAllocSpan, hasAllocReadSpan, hasWithScratchCall, hasClosure bool
	schema.WalkStmts(fn.Body, func(st *schema.Stmt) {
		if st.Kind == "scratch_scope" {
			hasScratchScope = true
		}
	}, func(e *schema.Expr) {
		if e.Kind == "closure" || e.Kind == "fn_ref" {
			hasClosure = true
		}
		if e.Kind == "scratch_op" {
			switch e.Op {
			case "alloc_span":
				if e.OwnerType == "f32" {
					hasAllocSpan = true
				}
			case "alloc_read_span":
				if e.OwnerType == "f32" {
					hasAllocReadSpan = true
				}
			case "with_scratch_call":
				if e.Target != "" {
					hasWithScratchCall = true
				}
			}
		}
	})
	if !hasScratchScope || !hasAllocSpan || !hasAllocReadSpan || !hasWithScratchCall {
		t.Fatalf("missing expected scratch HIR nodes: scope=%v allocSpan=%v allocReadSpan=%v call=%v",
			hasScratchScope, hasAllocSpan, hasAllocReadSpan, hasWithScratchCall)
	}
	if hasClosure {
		t.Fatalf("inline withScratch / direct helper must NOT emit closure or fn_ref")
	}
	for _, eff := range fn.Effects {
		if eff == "alloc" || eff == "managed_ref" || eff == "host_call" || eff == "indirect_call" {
			t.Fatalf("scratchPipeline recorded forbidden effect %q (effects=%v)", eff, fn.Effects)
		}
	}
}

func TestE1AndE2InsideEcsSystem(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`@component`,
		`class Transform {`,
		`  pos: Vec3f;`,
		`  rot: Quatf;`,
		`  constructor(pos: Vec3f, rot: Quatf) { this.pos = pos; this.rot = rot; }`,
		`}`,
		`@component`,
		`class Velocity {`,
		`  dir: Vec3f;`,
		`  constructor(dir: Vec3f) { this.dir = dir; }`,
		`}`,
		`@system`,
		`export function integrate(q: Query<[Write<Transform>, Read<Velocity>]>, dt: f32): void {`,
		`  for (const [tr, vel] of q) {`,
		`    withScratch((arena) => {`,
		`      const tmp = arena.allocSpan<f32>(3 as u32);`,
		`      const rotated = quatRotateVec3(tr.rot, vel.dir);`,
		`      const step = vecScale(rotated, dt);`,
		`      tmp[0] = tr.pos.x + step.x;`,
		`      tmp[1] = tr.pos.y + step.y;`,
		`      tmp[2] = tr.pos.z + step.z;`,
		`      tr.pos = vec3f(tmp[0], tmp[1], tmp[2]);`,
		`    });`,
		`  }`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for E1+E2 inside @system, got %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "integrate")
	if fn == nil || fn.NeedsEnv {
		t.Fatalf("expected compiled @system integrate without NeedsEnv, got %+v", fn)
	}
}

func TestE1WithScratchTransitiveNoAllocViolation(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`function allocHelper(arena: ScratchArena): i32 {`,
		`  const s = arena.allocSpan<i32>(1 as u32);`,
		`  const heapArr: i32[] = [1 as i32];`,
		`  return s[0] + heapArr[0];`,
		`}`,
		`@no_alloc`,
		`export function bad(): i32 {`,
		`  return withScratch(allocHelper);`,
		`}`,
	}, "\n")
	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if !hasDiagCode(resp.Diagnostics, "r03-effect-no-alloc") {
		t.Fatalf("expected r03-effect-no-alloc through withScratch(allocHelper), got %+v", resp.Diagnostics)
	}
}

func TestE1ScratchNegativeDiagnostics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name: "managed_string_elem",
			src: `export function f(): void {
  withScratch((arena) => {
    const s = arena.allocSpan<string>(4 as u32);
    void s.length;
  });
}`,
			wantCode: "r01-scratch-managed-elem",
		},
		{
			name: "managed_class_elem",
			src: `class Box { x: i32; constructor(x: i32) { this.x = x; } }
export function f(): void {
  withScratch((arena) => {
    const s = arena.allocSpan<Box>(2 as u32);
    void s.length;
  });
}`,
			wantCode: "r01-scratch-managed-elem",
		},
		{
			name: "return_scratch_span",
			src: `export function f(): void {
  const leaked = withScratch((arena) => {
    return arena.allocSpan<f32>(4 as u32);
  });
  void leaked.length;
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "return_scratch_arena",
			src: `export function f(): void {
  const leaked = withScratch((arena) => arena);
  void leaked;
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "assign_outer_var",
			src: `export function f(): void {
  let outer: ScratchSpan<f32> | undefined = undefined;
  withScratch((arena) => {
    outer = arena.allocSpan<f32>(4 as u32);
  });
  void outer;
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "nested_lifo_escape",
			src: `export function f(): void {
  withScratch((outerArena) => {
    let s = outerArena.allocSpan<f32>(2 as u32);
    withScratch((innerArena) => {
      s = outerArena.allocSpan<f32>(4 as u32);
      void innerArena;
    });
    void s[0];
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "field_store_escape",
			src: `class Holder { s: ScratchSpan<f32> | undefined = undefined; }
export function f(h: Holder): void {
  withScratch((arena) => {
    h.s = arena.allocSpan<f32>(4 as u32);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "array_store_escape",
			src: `export function f(): void {
  withScratch((arena) => {
    const s = arena.allocSpan<f32>(4 as u32);
    const arr = [s];
    void arr.length;
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "escaping_closure_capture",
			src: `export function f(): () => f32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<f32>(4 as u32);
    return () => s[0];
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "readonly_scratch_span_write",
			src: `export function f(src: ReadSpan<f32>): void {
  withScratch((arena) => {
    const rs = arena.allocReadSpan(src);
    (rs as unknown as ScratchSpan<f32>)[0] = 1.0 as f32;
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "read_scratch_to_mut_scratch",
			src: `export function f(src: ReadSpan<f32>): void {
  withScratch((arena) => {
    const rs: ReadScratchSpan<f32> = arena.allocReadSpan(src);
    const ms: ScratchSpan<f32> = rs as ScratchSpan<f32>;
    void ms.length;
  });
}`,
			wantCode: "r01-span-readonly",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected diagnostic %q, got %+v", tc.name, tc.wantCode, resp.Diagnostics)
			}
		})
	}
}

func TestE2VecMathAllOpsAndPureEffects(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`@value`,
		`@abi`,
		`class Pose {`,
		`  pos: Vec3f;`,
		`  rot: Quatf;`,
		`  mtx: Mat4f;`,
		`  constructor(pos: Vec3f, rot: Quatf, mtx: Mat4f) { this.pos = pos; this.rot = rot; this.mtx = mtx; }`,
		`}`,
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`export function mathSuite(t: f32): f32 {`,
		`  const a2: Vec2f = vec2f(1.0 as f32, 2.0 as f32);`,
		`  const b2: Vec2f = vec2f(3.0 as f32, 4.0 as f32);`,
		`  const c2: Vec2f = vecClamp(vecLerp(vecAdd(a2, b2), vecSub(b2, a2), t), a2, b2);`,
		`  const a3: Vec3f = vec3f(1.0 as f32, 0.0 as f32, 0.0 as f32);`,
		`  const b3: Vec3f = vec3f(0.0 as f32, 1.0 as f32, 0.0 as f32);`,
		`  const cr: Vec3f = vecCross(a3, b3);`,
		`  const nm: Vec3f = vecNormalize(vecScale(vecMul(a3, b3), t));`,
		`  const d3: f32 = vecDot(cr, nm) + vecLength(cr) + vecLengthSq(nm);`,
		`  const q0: Quatf = quatfIdentity();`,
		`  const q1: Quatf = quatfFromAxisAngle(cr, t);`,
		`  const q2: Quatf = quatSlerp(q0, quatMul(q0, q1), t);`,
		`  const rv: Vec3f = quatRotateVec3(q2, a3);`,
		`  const m0: Mat4f = mat4fIdentity();`,
		`  const mp: Mat4f = mat4fPerspective(1.0 as f32, 1.5 as f32, 0.1 as f32, 100.0 as f32);`,
		`  const mt: Mat4f = mat4fTRS(rv, q2, vec3f(1.0 as f32, 1.0 as f32, 1.0 as f32));`,
		`  const mm: Mat4f = mat4Transpose(mat4Mul(mat4Mul(m0, mp), mt));`,
		`  const v4: Vec4f = mat4TransformVec4(mm, vec4f(rv.x, rv.y, rv.z, 1.0 as f32));`,
		`  const pose = new Pose(rv, q2, mm);`,
		`  return c2.x + c2.y + d3 + q2.w + v4.w + mm.c0.x + pose.pos.z;`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for full E2 math suite, got %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "mathSuite")
	if fn == nil {
		t.Fatalf("missing compiled function mathSuite")
	}
	seenOps := map[string]bool{}
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "vec_op" {
			seenOps[e.Op] = true
		}
	})
	for _, wantOp := range []string{
		"vec2f", "vec3f", "vec4f", "quatfIdentity", "quatfFromAxisAngle",
		"mat4fIdentity", "mat4fPerspective", "mat4fTRS",
		"vecAdd", "vecSub", "vecMul", "vecScale", "vecDot", "vecCross",
		"vecLength", "vecLengthSq", "vecNormalize", "vecLerp", "vecClamp",
		"quatMul", "quatSlerp", "quatRotateVec3",
		"mat4Mul", "mat4Transpose", "mat4TransformVec4",
	} {
		if !seenOps[wantOp] {
			t.Errorf("missing expected vec_op %q in lowered HIR", wantOp)
		}
	}
}

func TestE2VecMathNominalRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "vec4_to_quat_mismatch",
			src:  `export function f(): Quatf { const v: Vec4f = vec4f(0.0 as f32, 0.0 as f32, 0.0 as f32, 1.0 as f32); return v; }`,
		},
		{
			name: "vec2_vec3_add_mismatch",
			src:  `export function f(): Vec2f { return vecAdd(vec2f(1.0 as f32, 2.0 as f32), vec3f(1.0 as f32, 2.0 as f32, 3.0 as f32)); }`,
		},
		{
			name: "vec3_readonly_field_write",
			src:  `export function f(): void { const v = vec3f(1.0 as f32, 2.0 as f32, 3.0 as f32); v.x = 4.0 as f32; }`,
		},
		{
			name: "plain_obj_to_vec2",
			src:  `export function f(): Vec2f { return { x: 1.0 as f32, y: 2.0 as f32 }; }`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if len(resp.Diagnostics) == 0 {
				t.Fatalf("case %s: expected compile error, got 0 diagnostics", tc.name)
			}
		})
	}
}

func TestE2BinaryCodecLoweringAndBorrowConflicts(t *testing.T) {
	t.Parallel()
	// 1. Pure zero-GC round-trip on both ScratchSpan<u8> and Span<u8> + concurrent readers
	goodSrc := strings.Join([]string{
		`@no_alloc`,
		`@no_gc`,
		`@no_host_io`,
		`export function codecRoundTrip(sp: Span<u8>): f64 {`,
		`  const w = byteWriter(sp);`,
		`  w.writeU8(1 as u8);`,
		`  w.writeI8(-2 as i8);`,
		`  w.writeU16LE(300 as u16);`,
		`  w.writeU16BE(400 as u16);`,
		`  w.writeI16LE(-500 as i16);`,
		`  w.writeI16BE(-600 as i16);`,
		`  w.writeI32LE(-70000 as i32);`,
		`  w.writeI32BE(-80000 as i32);`,
		`  w.writeU32LE(90000 as u32);`,
		`  w.writeU32BE(100000 as u32);`,
		`  w.writeI64LE(-1000000 as i64);`,
		`  w.writeI64BE(-2000000 as i64);`,
		`  w.writeU64LE(3000000 as u64);`,
		`  w.writeU64BE(4000000 as u64);`,
		`  w.writeF32LE(1.25 as f32);`,
		`  w.writeF32BE(2.5 as f32);`,
		`  w.writeF64LE(3.75 as f64);`,
		`  w.writeF64BE(4.5 as f64);`,
		`  const writtenOff: u32 = w.offset;`,
		`  const writtenRem: u32 = w.remaining;`,
		`  const r1 = byteReader(sp);`,
		`  const r2 = byteReader(sp);`,
		`  r1.seek(0 as u32);`,
		`  const a = r1.readU8();`,
		`  const b = r1.readI8();`,
		`  const c = r1.readU16LE();`,
		`  const d = r1.readU16BE();`,
		`  const e = r1.readI16LE();`,
		`  const f = r1.readI16BE();`,
		`  const g = r1.readI32LE();`,
		`  const h = r1.readI32BE();`,
		`  const i = r1.readU32LE();`,
		`  const j = r1.readU32BE();`,
		`  const k = r1.readI64LE();`,
		`  const l = r1.readI64BE();`,
		`  const m = r1.readU64LE();`,
		`  const n = r1.readU64BE();`,
		`  const o = r1.readF32LE();`,
		`  const p = r1.readF32BE();`,
		`  const q = r1.readF64LE();`,
		`  const s = r1.readF64BE();`,
		`  const dup = r2.readU8();`,
		`  const scratchSum: u32 = withScratch((arena) => {`,
		`    const sbuf = arena.allocSpan<u8>(8 as u32);`,
		`    const sw = byteWriter(sbuf);`,
		`    sw.writeU32LE(42 as u32);`,
		`    const sr = byteReader(sbuf);`,
		`    return sr.readU32LE() + sr.remaining;`,
		`  });`,
		`  return toF64(writtenOff + writtenRem + scratchSum + toU32(a) + toU32(dup)) + toF64(b) + toF64(c) + toF64(d) + toF64(e) + toF64(f) + toF64(g) + toF64(h) + toF64(i) + toF64(j) + toF64(k) + toF64(l) + toF64(m) + toF64(n) + toF64(o) + toF64(p) + q + s;`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": goodSrc})
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for binary codec round-trip, got %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "codecRoundTrip")
	if fn == nil {
		t.Fatalf("missing compiled function codecRoundTrip")
	}
	byteOps := map[string]bool{}
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "byte_op" {
			byteOps[e.Op] = true
		}
	})
	for _, want := range []string{"writer_new", "reader_new", "offset", "remaining", "seek", "writeU32LE", "readU32LE", "writeF64BE", "readF64BE"} {
		if !byteOps[want] {
			t.Errorf("missing expected byte_op %q", want)
		}
	}

	// 2. Negative borrow-conflict and escape tests for ByteReader / ByteWriter
	negCases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name: "overlapping_writer_reader_span",
			src: `export function f(sp: Span<u8>): u32 {
  const w = byteWriter(sp);
  const r = byteReader(sp);
  w.writeU32LE(1 as u32);
  return r.readU32LE();
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "overlapping_writer_reader_scratch",
			src: `export function f(): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    const w = byteWriter(s);
    const r = byteReader(s);
    w.writeU32LE(1 as u32);
    return r.readU32LE();
  });
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "array_push_during_byte_writer",
			src: `export function f(): void {
  const arr: u8[] = [0 as u8, 0 as u8, 0 as u8, 0 as u8];
  const sp = mutSpan(arr, 0 as u32, 4 as u32);
  const w = byteWriter(sp);
  arr.push(1 as u8);
  w.writeU32LE(7 as u32);
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "direct_elem_write_during_byte_reader",
			src: `export function f(sp: Span<u8>): u8 {
  const r = byteReader(sp);
  sp[0] = 9 as u8;
  return r.readU8();
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "scratch_byte_reader_escape",
			src: `export function f(): void {
  let leaked: ByteReader | undefined = undefined;
  withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    leaked = byteReader(s);
  });
  void leaked;
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "span_byte_reader_return_escape",
			src: `export function f(sp: ReadSpan<u8>): ByteReader {
  return byteReader(sp);
}`,
			wantCode: "r01-span-escape",
		},
		{
			name: "byte_writer_on_read_span",
			src: `export function f(rs: ReadSpan<u8>): void {
  const w = byteWriter(rs);
  w.writeU8(1 as u8);
}`,
			wantCode: "r01-span-readonly",
		},
		{
			name: "byte_writer_on_read_scratch_span",
			src: `export function f(src: ReadSpan<u8>): void {
  withScratch((arena) => {
    const rs = arena.allocReadSpan(src);
    const w = byteWriter(rs);
    w.writeU8(1 as u8);
  });
}`,
			wantCode: "r01-span-readonly",
		},
		{
			name: "for_init_byte_view_conflict",
			src: `export function f(): void {
  withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    const w = byteWriter(s);
    for (let r = byteReader(s); r.remaining > (0 as u32); ) {
      w.writeU8(1 as u8);
      void r.readU8();
      break;
    }
  });
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "for_update_byte_view_conflict",
			src: `export function f(): void {
  withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    const w = byteWriter(s);
    for (let i: u32 = 0 as u32; i < (2 as u32); s[0] = 9 as u8) {
      w.writeU8(1 as u8);
      i = i + (1 as u32);
    }
  });
}`,
			wantCode: "r01-span-borrow-conflict",
		},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected diagnostic %q, got %+v", tc.name, tc.wantCode, resp.Diagnostics)
			}
		})
	}
}

func TestE1AllocReadSpanContextualLiteralTyping(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`export function litScratch(): f32 {`,
		`  return withScratch((arena) => {`,
		`    const bytes = arena.allocReadSpan<u8>([1, 2, 3]);`,
		`    const floats = arena.allocReadSpan<f32>([1.0, 2.5]);`,
		`    return toF32(bytes[0] + bytes[2]) + floats[1];`,
		`  });`,
		`}`,
	}, "\n")
	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics for contextual allocReadSpan literals, got %+v", resp.Diagnostics)
	}
	fn := findCompiledFn(resp.Program, "litScratch")
	if fn == nil {
		t.Fatalf("missing compiled function litScratch")
	}
	sawU8, sawF32 := false, false
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "scratch_op" && e.Op == "alloc_read_span" {
			if e.Type == "ReadScratchSpan<u8>" && len(e.Args) == 1 && e.Args[0].Type == "Array<u8>" {
				sawU8 = true
			}
			if e.Type == "ReadScratchSpan<f32>" && len(e.Args) == 1 && e.Args[0].Type == "Array<f32>" {
				sawF32 = true
			}
		}
	})
	if !sawU8 || !sawF32 {
		t.Fatalf("expected contextual Array<u8> and Array<f32> alloc_read_span args, got sawU8=%v sawF32=%v", sawU8, sawF32)
	}
}

func TestE2VecMathBoxingTriggersNoAllocAndNoGc(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name: "vec2f_to_unknown_no_alloc",
			src: `@no_alloc
export function bad(v: Vec2f): unknown {
  return v;
}`,
			wantCode: "r03-effect-no-alloc",
		},
		{
			name: "vec3f_to_readonly_interface_no_alloc",
			src: `interface HasX { readonly x: f32; }
@no_alloc
export function bad(v: Vec3f): f32 {
  const h: HasX = v;
  return h.x;
}`,
			wantCode: "r03-effect-no-alloc",
		},
		{
			name: "vec2f_to_nullable_union_no_gc",
			src: `@no_gc
export function bad(v: Vec2f): Vec2f | null {
  return v;
}`,
			wantCode: "r03-effect-no-gc",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if !hasDiagCode(resp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected diagnostic %q, got %+v", tc.name, tc.wantCode, resp.Diagnostics)
			}
		})
	}
}

func TestScratchSpanExternHostAndNoEscapeCallbacks(t *testing.T) {
	t.Parallel()
	okSrc := `
declare function host_flush(buf: ReadScratchSpan<u8>, len: u32): u32;
declare function host_fill(buf: ScratchSpan<u8>, len: u32): void;

function flushViaHelper(buf: ReadScratchSpan<u8>): u32 {
  return host_flush(buf, buf.length);
}

function withNoEscapeLeading(/* @no_escape */ cb: (buf: ReadScratchSpan<u8>) => u32): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    s[0] = 7 as u8;
    return cb(s);
  });
}

function withNoEscapeTypeTrivia(cb: /* @no_escape */ (buf: ReadScratchSpan<u8>) => u32): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    s[0] = 9 as u8;
    return cb(s);
  });
}

/** @no_escape cb */
function withNoEscapeJsDoc(cb: (buf: ReadScratchSpan<u8>) => u32): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(8 as u32);
    s[0] = 11 as u8;
    return cb(s);
  });
}

@no_alloc
@no_gc
export function runAll(): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(16 as u32);
    host_fill(s, 16 as u32);
    const rs: ReadScratchSpan<u8> = s;
    const n1 = host_flush(s, 16 as u32);
    const n2 = host_flush(rs, 16 as u32);
    const n3 = flushViaHelper(s);
    return n1 + n2 + n3;
  });
}

export function runCallbacks(): u32 {
  const b = withNoEscapeLeading((buf: ReadScratchSpan<u8>): u32 => buf.length);
  const c = withNoEscapeTypeTrivia((buf: ReadScratchSpan<u8>): u32 => buf.length);
  const d = withNoEscapeJsDoc((buf: ReadScratchSpan<u8>): u32 => buf.length);
  return b + c + d;
}
`
	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": okSrc})
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected valid extern host and @no_escape scratch calls to compile cleanly, got %+v", resp.Diagnostics)
	}
	var sawFlush, sawFill bool
	runFn := findCompiledFn(resp.Program, "runAll")
	if runFn == nil {
		t.Fatalf("missing runAll function in HIR")
	}
	schema.WalkStmts(runFn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "call" && e.Target == "extern:/main.ts:host_flush" && e.Name == "host_flush" {
			sawFlush = true
		}
		if e.Kind == "call" && e.Target == "extern:/main.ts:host_fill" && e.Name == "host_fill" {
			sawFill = true
		}
	})
	if !sawFlush || !sawFill {
		t.Fatalf("expected extern:/main.ts:host_flush and host_fill calls in HIR, got sawFlush=%v sawFill=%v", sawFlush, sawFill)
	}

	negCases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name: "extern_returning_scratch_span",
			src: `declare function bad_host(buf: ReadScratchSpan<u8>): ReadScratchSpan<u8>;
export function f(): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(4 as u32);
    const out = bad_host(s);
    return out.length;
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "extern_uncalled_returning_scratch_span",
			src: `declare function bad_host_uncalled(): ScratchSpan<u8>;
export function f(): u32 { return 1 as u32; }`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "extern_passing_scratch_arena",
			src: `declare function bad_arena(a: ScratchArena): void;
export function f(): void {
  withScratch((arena) => {
    bad_arena(arena);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "extern_passing_escaping_closure_capturing_scratch",
			src: `declare function bad_cb(cb: () => u8): u8;
export function f(): u8 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(4 as u32);
    return bad_cb(() => s[0]);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "extern_passing_scratch_byte_reader",
			src: `declare function bad_reader(r: ByteReader): u8;
export function f(): u8 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(4 as u32);
    const r = byteReader(s);
    return bad_reader(r);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "unmarked_indirect_callback_rejected",
			src: `export function f(cb: (buf: ReadScratchSpan<u8>) => u32): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(4 as u32);
    return cb(s);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
		{
			name: "no_escape_callback_body_still_cannot_escape_span",
			src: `class Box { leaked: ReadScratchSpan<u8> | undefined = undefined; }
function run(/* @no_escape */ cb: (buf: ReadScratchSpan<u8>) => u32): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(4 as u32);
    return cb(s);
  });
}
export function f(box: Box): u32 {
  return run((buf: ReadScratchSpan<u8>): u32 => {
    box.leaked = buf;
    return 0 as u32;
  });
}`,
			wantCode: "r03-scratch-escape",
		},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			negResp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if !hasDiagCode(negResp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected diagnostic %q, got %+v", tc.name, tc.wantCode, negResp.Diagnostics)
			}
		})
	}
}

func TestScratchByteWriterAndScratchWriteIntrinsics(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`function writeHeader(w: ScratchByteWriter, label: string): u32 {`,
		`  w.writeU8(1 as u8);`,
		`  w.writeU16LE(0x1234 as u16);`,
		`  w.writeU32LE(0xDEADBEEF as u32);`,
		`  w.writeU64LE(42 as u64);`,
		`  w.writeF32LE(1.5 as f32);`,
		`  w.writeF64LE(2.25 as f64);`,
		`  const n: u32 = w.writeUtf8(label);`,
		`  return n;`,
		`}`,
		`@no_alloc`,
		`@no_gc`,
		`export function encodeWriter(label: string): u32 {`,
		`  return withScratch((arena) => {`,
		`    const buf = arena.allocSpan<u8>(64 as u32);`,
		`    const w: ScratchByteWriter = scratchByteWriter(buf);`,
		`    const n = writeHeader(w, label);`,
		`    const off = w.offset;`,
		`    const rem = w.remaining;`,
		`    w.reset();`,
		`    return (off + n + rem - w.remaining) as u32;`,
		`  });`,
		`}`,
		`@no_alloc`,
		`@no_gc`,
		`export function encodeStateless(label: string): u32 {`,
		`  return withScratch((arena) => {`,
		`    const buf = arena.allocSpan<u8>(64 as u32);`,
		`    let off: u32 = 0 as u32;`,
		`    off = scratchWriteU8(buf, off, 7 as u8);`,
		`    off = scratchWriteU16LE(buf, off, 513 as u16);`,
		`    off = scratchWriteU32LE(buf, off, 1024 as u32);`,
		`    off = scratchWriteU64LE(buf, off, 99999 as u64);`,
		`    off = scratchWriteF32LE(buf, off, 3.5 as f32);`,
		`    off = scratchWriteF64LE(buf, off, 6.25 as f64);`,
		`    const utf8Len: u32 = scratchWriteUtf8(buf, off, label);`,
		`    return (off + utf8Len) as u32;`,
		`  });`,
		`}`,
	}, "\n")

	resp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": src})
	if len(resp.Diagnostics) > 0 {
		t.Fatalf("expected 0 diagnostics for ScratchByteWriter & scratchWrite*, got %+v", resp.Diagnostics)
	}

	seenOps := map[string]bool{}
	for _, fn := range resp.Program.Functions {
		schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
			if e.Kind == "byte_op" || e.Kind == "scratch_op" {
				seenOps[e.Kind+":"+e.Op] = true
			}
		})
	}
	for _, want := range []string{
		"byte_op:writer_new",
		"byte_op:writeUtf8",
		"byte_op:reset",
		"byte_op:offset",
		"byte_op:remaining",
		"scratch_op:write_u8",
		"scratch_op:write_u16_le",
		"scratch_op:write_u32_le",
		"scratch_op:write_u64_le",
		"scratch_op:write_f32_le",
		"scratch_op:write_f64_le",
		"scratch_op:write_utf8",
	} {
		if !seenOps[want] {
			t.Fatalf("expected HIR op %q, got %+v", want, seenOps)
		}
	}

	negCases := []struct {
		name     string
		src      string
		wantCode string
	}{
		{
			name: "scratch_byte_writer_rejects_readonly_scratch_span",
			src: `export function f(xs: u8[]): u32 {
  return withScratch((arena) => {
    const rs = arena.allocReadSpan<u8>(xs);
    const w = scratchByteWriter(rs);
    return w.offset;
  });
}`,
			wantCode: "r01-span-readonly",
		},
		{
			name: "scratch_write_rejects_readonly_scratch_span",
			src: `export function f(xs: u8[]): u32 {
  return withScratch((arena) => {
    const rs = arena.allocReadSpan<u8>(xs);
    return scratchWriteU32LE(rs, 0 as u32, 1 as u32);
  });
}`,
			wantCode: "r01-span-readonly",
		},
		{
			name: "scratch_write_conflicts_with_live_scratch_byte_writer",
			src: `export function f(): u32 {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(16 as u32);
    const w = scratchByteWriter(s);
    const n = scratchWriteU8(s, 0 as u32, 1 as u8);
    w.writeU8(2 as u8);
    return n + w.offset;
  });
}`,
			wantCode: "r01-span-borrow-conflict",
		},
		{
			name: "scratch_byte_writer_cannot_escape_with_scratch",
			src: `export function f(): ScratchByteWriter {
  return withScratch((arena) => {
    const s = arena.allocSpan<u8>(16 as u32);
    return scratchByteWriter(s);
  });
}`,
			wantCode: "r03-scratch-escape",
		},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			negResp := compileTestFiles(t, "/main.ts", map[string]string{"/main.ts": tc.src})
			if !hasDiagCode(negResp.Diagnostics, tc.wantCode) {
				t.Fatalf("case %s: expected diagnostic %q, got %+v", tc.name, tc.wantCode, negResp.Diagnostics)
			}
		})
	}
}
