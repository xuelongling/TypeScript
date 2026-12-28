// SPDX-License-Identifier: Apache-2.0
package hir_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func findFn(p *schema.Program, name string) *schema.Function {
	if p == nil {
		return nil
	}
	for i := range p.Functions {
		if p.Functions[i].Name == name {
			return &p.Functions[i]
		}
	}
	return nil
}

func hasCode(diags []schema.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestP4ChainedVecAndFixedPointMethodsAndSwizzles(t *testing.T) {
	t.Parallel()
	src := `
function getV4(): Vec4f {
	return vec4f(1.0, 2.0, 3.0, 4.0);
}

@no_alloc
@no_gc
@no_host_io
export function chainedMath(t: f32): f32 {
	const a2 = vec2f(1.0, 2.0);
	const b2 = vec2f(3.0, 4.0);
	const c2 = a2.add(b2).sub(a2).mul(b2).div(a2).scale(0.5).norm().lerp(b2, t).clamp(a2, b2).min(b2).max(a2);
	const s2 = c2.dot(b2) + c2.len() + c2.lenSq() + c2.xy.x;

	const a3 = vec3f(1.0, 0.0, 0.0);
	const b3 = vec3f(0.0, 1.0, 0.0);
	const c3 = a3.add(b3).sub(a3).mul(b3).div(a3).scale(t).cross(b3).norm().lerp(b3, t).clamp(a3, b3).min(b3).max(a3);
	const s3 = c3.dot(b3) + c3.len() + c3.lenSq() + c3.xy.y + c3.xyz.z;

	const v4 = getV4();
	const c4 = v4.add(v4).sub(v4).mul(v4).div(v4).scale(t).norm().lerp(v4, t).clamp(v4, v4).min(v4).max(v4);
	const s4 = c4.dot(v4) + c4.len() + c4.lenSq() + c4.xy.x + c4.xyz.z + getV4().zw.y;

	const q0 = quatfIdentity();
	const q1 = quatfFromAxisAngle(a3, t);
	const q2 = q0.mul(q1).norm().lerp(q1, t).slerp(q0, t);
	const qr = q2.rot(a3);

	const m0 = mat4fIdentity();
	const m1 = m0.mul(mat4fTRS(qr, q2, vec3f(1.0, 1.0, 1.0))).transpose();
	const mp = m1.transformPoint3(qr);
	const mv = m1.transformVec4(v4);

	const fxa: fx32 = 1.5;
	const fxb: fx32 = -0.5;
	const fxc: fx32 = fxa.add(fxb).sub(fxb).mul(fxa).div(fxa).scale(2.0).dot(fxa).lenSq().len();

	const f64a: fx64 = 1.5;
	const f64b: fx64 = 0.5;
	const f64c: fx64 = f64a.add(f64b).sub(f64b).mul(f64a).div(f64a).scale(2.0).dot(f64a).lenSq().len();

	const v2fx = vec2fx(1.0, 2.0).add(vec2fx(0.5, 0.5)).sub(vec2fx(0.5, 0.5)).mul(vec2fx(2.0, 2.0)).div(vec2fx(2.0, 2.0)).scale(0.5);
	const v3fx = vec3fx(1.0, 2.0, 3.0).add(vec3fx(1.0, 1.0, 1.0)).sub(vec3fx(1.0, 1.0, 1.0)).mul(vec3fx(1.0, 1.0, 1.0)).div(vec3fx(1.0, 1.0, 1.0)).scale(1.0);
	const fxOut = v2fx.dot(v2fx) + v2fx.len() + v2fx.lenSq() + v3fx.dot(v3fx) + v3fx.len() + v3fx.lenSq() + fxc;
	if (f64c === f64a && fxOut === fxa) {
		return s2 + s3 + s4 + mp.x + mv.w;
	}
	return s2 + s3 + s4 + mp.y + mv.x;
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	fn := findFn(resp.Program, "chainedMath")
	if fn == nil || fn.NeedsEnv {
		t.Fatalf("missing chainedMath or unexpected NeedsEnv: %+v", fn)
	}
	seenVec := map[string]bool{}
	seenMath := map[string]bool{}
	sawSeqTemp := false
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "vec_op" {
			seenVec[e.Op] = true
		}
		if e.Kind == "math_op" {
			seenMath[e.Op] = true
		}
		if e.Kind == "seq" && len(e.Args) == 2 && e.Args[0] != nil && e.Args[0].Kind == "assign" && e.Args[1] != nil && e.Args[1].Kind == "vec_op" && e.Args[1].Op == "vec2f" {
			sawSeqTemp = true
		}
	})
	for _, want := range []string{"vecAdd", "vecSub", "vecMul", "vecDiv", "vecScale", "vecDot", "vecCross", "vecLength", "vecLengthSq", "vecNormalize", "vecLerp", "vecClamp", "vecMin", "vecMax", "quatMul", "quatRotateVec3", "quatNormalize", "quatLerp", "quatSlerp", "mat4Mul", "mat4TransformVec4", "mat4TransformPoint3", "mat4Transpose", "vec2f", "vec3f", "vec2fx", "vec3fx"} {
		if !seenVec[want] {
			t.Errorf("missing vec_op %q", want)
		}
	}
	for _, want := range []string{"fx32FromRaw", "fx64FromRaw", "fxMul", "fxDiv", "fxSqrt", "fx64Mul", "fx64Div", "fx64Sqrt"} {
		if !seenMath[want] {
			t.Errorf("missing math_op %q", want)
		}
	}
	if !sawSeqTemp {
		t.Errorf("expected impure swizzle receiver `getV4().zw` to be temp-bound in a seq expression")
	}
	if _, err := binhir.EncodeResponse(resp); err != nil {
		t.Fatalf("binhir.EncodeResponse failed: %v", err)
	}
}

func TestP4ContextualLiteralsAndStrictRejections(t *testing.T) {
	t.Parallel()
	good := `
export function litCheck(): fx32 {
	const f: f32 = 0.5;
	const g: f32 = -0.1;
	const x: fx32 = 1.5;
	const y: fx32 = -2.25;
	const z: fx64 = 1.5;
	if (f === g && z === (1.5 as fx64)) {
		return x + y;
	}
	return 0.25;
}
`
	resp := compileP0P1(t, good)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	fn := findFn(resp.Program, "litCheck")
	sawF32Half, sawFx32Pos, sawFx32Neg, sawFx64Pos := false, false, false, false
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "float_lit" && e.Type == "f32" && e.FloatBits == "3f000000" {
			sawF32Half = true
		}
		if e.Kind == "math_op" && e.Op == "fx32FromRaw" && len(e.Args) == 1 && e.Args[0].IntVal == "98304" {
			sawFx32Pos = true
		}
		if e.Kind == "math_op" && e.Op == "fx32FromRaw" && len(e.Args) == 1 && e.Args[0].IntVal == "-147456" {
			sawFx32Neg = true
		}
		if e.Kind == "math_op" && e.Op == "fx64FromRaw" && len(e.Args) == 1 && e.Args[0].IntVal == "6442450944" {
			sawFx64Pos = true
		}
	})
	if !sawF32Half || !sawFx32Pos || !sawFx32Neg || !sawFx64Pos {
		t.Fatalf("missing expected contextual literal lowering: f32=%v fx+=%v fx-=%v fx64=%v", sawF32Half, sawFx32Pos, sawFx32Neg, sawFx64Pos)
	}

	negCases := []struct {
		name string
		src  string
		code string
	}{
		{"f64_var_to_f32", `export function f(): f32 { let a: f64 = 1.0; let b: f32 = a; return b; }`, "r01-d-scalar-type"},
		{"i32_var_to_fx32", `export function f(): fx32 { let a: i32 = 1; let b: fx32 = a; return b; }`, "r01-d-scalar-type"},
		{"f32_var_to_fx32", `export function f(): fx32 { let a: f32 = 1.0; let b: fx32 = a; return b; }`, "r01-d-scalar-type"},
		{"fx32_var_to_f32", `export function f(): f32 { let a: fx32 = 1.0; let b: f32 = a; return b; }`, "r01-d-scalar-type"},
		{"fx32_overflow_big", `export function f(): fx32 { const x: fx32 = 40000.0; return x; }`, ""},
		{"fx32_overflow_boundary", `export function f(): fx32 { const x: fx32 = 32767.999999; return x; }`, ""},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			r := compileP0P1(t, tc.src)
			if r.Status != "error" {
				t.Fatalf("expected error for %s, got ok", tc.name)
			}
			if tc.code != "" && !hasCode(r.Diagnostics, tc.code) {
				t.Fatalf("expected code %q for %s, got %+v", tc.code, tc.name, r.Diagnostics)
			}
		})
	}
}

func TestP4ZeroClosureUsingCleanup(t *testing.T) {
	t.Parallel()
	src := `
@value
class SymGuard {
	tag: i32;
	constructor(tag: i32) { this.tag = tag; }
	[Symbol.dispose](): void {}
}

@value
class MethodGuard {
	tag: i32;
	constructor(tag: i32) { this.tag = tag; }
	dispose(): void {}
	[Symbol.dispose](): void { this.dispose(); }
}

@no_alloc
@no_gc
export function usingSuite(flag: bool, sp: Span<u8>): i32 {
	using z = profilerZone("root");
	using bw = byteWriter(sp);
	using g1 = new SymGuard(1);
	using g2 = new MethodGuard(2);
	let acc: i32 = g1.tag + g2.tag;
	outer: for (let i: i32 = 0; i < 3; i = i + 1) {
		using loopGuard = new MethodGuard(i);
		if (i === 1 && flag) {
			break outer;
		}
		if (i === 0) {
			continue;
		}
		acc = acc + loopGuard.tag;
	}
	const s = withScratch((arena) => {
		using m = arena.scopeMark();
		const tmp = arena.allocSpan<i32>(2);
		tmp[0] = acc;
		if (flag) {
			return tmp[0];
		}
		void m;
		return tmp[0] + 1;
	});
	if (flag) {
		return s;
	}
	void z;
	void bw;
	return s + 10;
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	fn := findFn(resp.Program, "usingSuite")
	if fn == nil || fn.NeedsEnv {
		t.Fatalf("usingSuite must not allocate closure env: %+v", fn)
	}
	var sawScopeMark, sawScopeRestore, sawZoneBegin, sawZoneEnd, sawBwReset, sawSymDisp, sawClosure bool
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "closure" || e.Kind == "fn_ref" {
			sawClosure = true
		}
		if e.Kind == "scratch_op" && e.Op == "scope_mark" {
			sawScopeMark = true
		}
		if e.Kind == "scratch_op" && e.Op == "scope_restore" {
			sawScopeRestore = true
		}
		if e.Kind == "call" && e.Op == "profile_zone_begin" {
			sawZoneBegin = true
		}
		if e.Kind == "call" && e.Op == "profile_zone_end" {
			sawZoneEnd = true
		}
		if e.Kind == "byte_op" && e.Op == "reset" {
			sawBwReset = true
		}
		if e.Kind == "method_call" && e.Op == "__symbol_dispose" {
			sawSymDisp = true
		}
	})
	if sawClosure {
		t.Fatalf("usingSuite must generate ZERO closures")
	}
	if !sawScopeMark || !sawScopeRestore || !sawZoneBegin || !sawZoneEnd || !sawBwReset || !sawSymDisp {
		t.Fatalf("missing using IR nodes: mark=%v restore=%v zBegin=%v zEnd=%v bwReset=%v sym=%v",
			sawScopeMark, sawScopeRestore, sawZoneBegin, sawZoneEnd, sawBwReset, sawSymDisp)
	}

	// Verify LIFO order on exit right before final return: g2 before g1 before bw before z
	var endOrder []string
	for _, st := range fn.Body {
		if st.Kind == "expr" && st.Expr != nil {
			switch {
			case st.Expr.Kind == "method_call" && st.Expr.Op == "__symbol_dispose" && st.Expr.Receiver != nil && st.Expr.Receiver.Name == "g2":
				endOrder = append(endOrder, "g2")
			case st.Expr.Kind == "method_call" && st.Expr.Op == "__symbol_dispose" && st.Expr.Receiver != nil && st.Expr.Receiver.Name == "g1":
				endOrder = append(endOrder, "g1")
			case st.Expr.Kind == "byte_op" && st.Expr.Op == "reset":
				endOrder = append(endOrder, "bw")
			case st.Expr.Kind == "call" && st.Expr.Op == "profile_zone_end":
				endOrder = append(endOrder, "z")
			}
		}
	}
	if !slices.Equal(endOrder, []string{"g2", "g1", "bw", "z"}) {
		t.Fatalf("expected LIFO dispose order [g2 g1 bw z], got %v", endOrder)
	}

	// Negative tests
	negCases := []struct {
		name string
		src  string
		code string
	}{
		{"non_disposable", `export function f(): void { using x = 42; void x; }`, "r01-unsupported-using"},
		{"await_using", `export function f(): void { await using x = profilerZone("a"); void x; }`, "r01-unsupported-using"},
		{"scratch_mark_escape", `export function f(): ScratchMarkGuard { return withScratch((a) => a.scopeMark()); }`, "r03-scratch-escape"},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			r := compileP0P1(t, tc.src)
			if !hasCode(r.Diagnostics, tc.code) {
				t.Fatalf("case %s: expected %q, got %+v", tc.name, tc.code, r.Diagnostics)
			}
		})
	}
}

func TestP4ValueContainersAndArenaFormat(t *testing.T) {
	t.Parallel()
	src := `
@component
export class Entity {
	id: u32 = 0;
}

@component
export class Inventory {
	items: SmallVec<u32, 8>;
	counts: FixedMap<Handle<Entity>, u32, 16>;
	seen: FixedSet<u32, 32>;
	flags: BitSet<128>;
	constructor() {
		this.items = new SmallVec<u32, 8>();
		this.counts = new FixedMap<Handle<Entity>, u32, 16>();
		this.seen = new FixedSet<u32, 32>();
		this.flags = new BitSet<128>();
	}
}

@no_alloc
@no_gc
@rollback_safe
export function containerOps(h: Handle<Entity>, hp: i32, name: string): u32 {
	const v = smallVec<u32, 8>();
	v.push(10);
	const popped = v.pop();
	v.push(popped);
	v.set(0, 42);
	const got = v.get(0);
	const sp = v.readSpan();
	const vlen = v.length + v.capacity + sp.length;
	v.clear();

	const m = fixedMap<Handle<Entity>, f32, 16>();
	m.set(h, 3.5);
	const mv = m.get(h);
	const mhas = m.has(h);
	const mk = m.keyAt(0);
	const mv0 = m.valueAt(0);
	const mslots = m.slotCount() + m.size;
	const mdel = m.delete(h);
	m.clear();

	const st = fixedSet<u32, 32>();
	const sadd = st.add(7);
	const shas = st.has(7);
	const sk = st.keyAt(0);
	const sslots = st.slotCount() + st.size;
	const sdel = st.delete(7);
	st.clear();

	const b1 = bitSet<128>();
	const b2 = bitSet<128>();
	b1.set(3);
	b1.toggle(5);
	b1.clear(3);
	const bhas = b1.has(5);
	const bcnt = b1.count() + b1.capacity;
	const bnext = b1.nextSetBit(0);
	b1.unionWith(b2);
	b1.intersectWith(b2);
	b1.differenceWith(b2);
	b1.reset();

	const formattedLen = withScratch((arena) => {
		const sv = arena.format("hp={} name={} {{ok}}", hp, name);
		return sv.byteLength;
	});

	void mv;
	void mhas;
	void mk;
	void mv0;
	void mdel;
	void sadd;
	void shas;
	void sk;
	void sdel;
	void bhas;
	void bnext;
	return got + vlen + mslots + sslots + bcnt + formattedLen;
}

@coroutine
@component
export function* coroWithContainers(): Coroutine<YieldWait, u32, void> {
	const v = smallVec<u32, 4>();
	v.push(9);
	yield waitNextTick();
	return v.get(0);
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	fn := findFn(resp.Program, "containerOps")
	if fn == nil {
		t.Fatalf("missing containerOps")
	}
	seenCalls := map[string]bool{}
	seenMethods := map[string]bool{}
	sawFormat := false
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "call" {
			seenCalls[e.Target] = true
		}
		if e.Kind == "method_call" {
			seenMethods[e.Op] = true
		}
		if e.Kind == "scratch_op" && e.Op == "format" && e.Type == "StringView" {
			sawFormat = true
		}
	})
	for _, want := range []string{"builtin:small_vec_new", "builtin:fixed_map_new", "builtin:fixed_set_new", "builtin:bit_set_new"} {
		if !seenCalls[want] {
			t.Errorf("missing constructor call %q", want)
		}
	}
	for _, want := range []string{"push", "pop", "get", "set", "clear", "readSpan", "has", "delete", "key_at", "value_at", "slot_count", "add", "toggle", "count", "next_set_bit", "union_with", "intersect_with", "difference_with", "reset"} {
		if !seenMethods[want] {
			t.Errorf("missing container method op %q", want)
		}
	}
	if !sawFormat {
		t.Errorf("missing scratch_op format returning StringView")
	}
	if _, err := binhir.EncodeResponse(resp); err != nil {
		t.Fatalf("binhir.EncodeResponse failed: %v", err)
	}

	negCases := []struct {
		name string
		src  string
		code string
	}{
		{"smallvec_zero", `export function f(): void { const v = smallVec<f32, 0>(); void v; }`, "r01-d-integer-range"},
		{"smallvec_huge", `export function f(): void { const v = smallVec<f32, 70000>(); void v; }`, "r01-d-integer-range"},
		{"bitset_zero", `export function f(): void { const b = bitSet<0>(); void b; }`, "r01-d-integer-range"},
		{"bitset_huge", `export function f(): void { const b = bitSet<70000>(); void b; }`, "r01-d-integer-range"},
		{"fixedmap_string_key", `export function f(): void { const m = fixedMap<string, i32, 8>(); void m; }`, "r01-d-scalar-type"},
		{"fixedset_string_key", `export function f(): void { const s = fixedSet<string, 8>(); void s; }`, "r01-d-scalar-type"},
		{"format_mismatch", `export function f(): u32 { return withScratch((a) => a.format("a={} b={}", 1).byteLength); }`, "r01-format-placeholder"},
		{"format_unmatched_brace", `export function f(): u32 { return withScratch((a) => a.format("a={", 1).byteLength); }`, "r01-format-placeholder"},
		{"format_nonliteral", `export function f(s: string): u32 { return withScratch((a) => a.format(s, 1).byteLength); }`, "r01-format-nonliteral"},
		{"format_bad_arg", `class Box { x: i32 = 1; } export function f(b: Box): u32 { return withScratch((a) => a.format("x={}", b).byteLength); }`, "r01-format-arg-type"},
		{"format_escape", `export function f(): StringView { return withScratch((a) => a.format("x={}", 1)); }`, "r03-scratch-escape"},
	}
	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			r := compileP0P1(t, tc.src)
			if !hasCode(r.Diagnostics, tc.code) {
				t.Fatalf("case %s: expected %q, got %+v", tc.name, tc.code, r.Diagnostics)
			}
		})
	}
}

func TestP4PreludeExportsContainNewTypes(t *testing.T) {
	t.Parallel()
	src := strings.Join([]string{
		`export type Check = SmallVec<f32, 4> | FixedMap<u32, f32, 4> | FixedSet<u32, 4> | BitSet<64>;`,
	}, "\n")
	resp := compileP0P1(t, src)
	if resp.Status != "ok" {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
}

func TestP4FreeFx64MathIntrinsics(t *testing.T) {
	t.Parallel()
	src := `
export function testFx64Free(): fx64 {
	const r: fx64 = fx64Sqrt(fx64FromI64(9 as i64));
	const p: fx64 = fx64Mul(r, fx64FromI64(2 as i64));
	const q: fx64 = fx64Div(p, fx64FromI64(3 as i64));
	return q;
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok for free fx64 intrinsics, got %+v", resp.Diagnostics)
	}
	fn := findFn(resp.Program, "testFx64Free")
	if fn == nil {
		t.Fatalf("missing testFx64Free")
	}
	seen := map[string]string{}
	schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
		if e.Kind == "math_op" && (e.Op == "fx64Sqrt" || e.Op == "fx64Mul" || e.Op == "fx64Div") {
			seen[e.Op] = e.Type
		}
	})
	for _, op := range []string{"fx64Sqrt", "fx64Mul", "fx64Div"} {
		if seen[op] != "fx64" {
			t.Fatalf("expected %s to lower with type fx64, got %q", op, seen[op])
		}
	}
}
