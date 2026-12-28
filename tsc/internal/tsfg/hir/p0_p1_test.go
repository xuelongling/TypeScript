// SPDX-License-Identifier: Apache-2.0
package hir_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/binhir"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func compileP0P1(t *testing.T, src string) schema.Response {
	t.Helper()
	return hir.CompileV1(context.Background(), schema.Request{
		RootFile: "/src/main.ts",
		Files:    []schema.InputFile{{Path: "/src/main.ts", Content: src}},
		Target:   "windows-x86_64-msvc",
	})
}

func TestCoroutinesAndYieldLowering(t *testing.T) {
	src := `
@component
class Entity { id: u32 = 0; }

function* subSeq(): Coroutine<YieldWait, i32, u32> {
	yield waitNextTick();
	return 7 as i32;
}

function* bareYield(): Coroutine<YieldWait | undefined, i32, void> {
	yield;
	return 1 as i32;
}

@coroutine
@component
export function* meleeComboCoro(
	attacker: Handle<Entity>,
	baseDamage: i32,
): Coroutine<YieldWait, i32, u32> {
	const sig: u32 = yield waitTicksOrSignal(6 as u32, 1 as u32);
	yield waitFixedSeconds(0.25 as f32);
	yield waitSignal(9 as u32);
	const sub: i32 = yield* subSeq();
	if ((sig & (1 as u32)) !== (0 as u32)) {
		return baseDamage + sub;
	}
	return baseDamage;
}

export class Driver {
	*run(): Coroutine<YieldWait, void, void> {
		yield waitTicks(2 as u32);
	}
}

export function stepHelper(c: Coroutine<YieldWait, i32, u32>, tick: u32): CoroStep<YieldWait, i32> {
	const a = stepCoro(c, tick, 1 as u32);
	if (a.done) {
		return a;
	}
	return c.tickIfReady(tick, 0 as u32);
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	var foundMelee, foundDriver, foundSub bool
	var yieldCount, delegateCount int
	for _, fn := range resp.Program.Functions {
		switch fn.Name {
		case "meleeComboCoro":
			foundMelee = true
			if !fn.IsGenerator {
				t.Fatalf("meleeComboCoro must have IsGenerator=true")
			}
			if !slices.Contains(fn.Markers, "coroutine") || !slices.Contains(fn.Markers, "component") {
				t.Fatalf("meleeComboCoro markers mismatch: %+v", fn.Markers)
			}
			if fn.FnMeta == nil || !fn.FnMeta.IsCoroutine || !fn.FnMeta.IsValueCoroutine {
				t.Fatalf("meleeComboCoro FnMeta mismatch: %+v", fn.FnMeta)
			}
			schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
				if e.Kind == "yield" {
					yieldCount++
					if e.Delegate {
						delegateCount++
					}
				}
			})
		case "subSeq":
			foundSub = true
			if !fn.IsGenerator || !slices.Contains(fn.Markers, "coroutine") {
				t.Fatalf("subSeq generator flags mismatch: %+v", fn)
			}
		case "Driver#run":
			foundDriver = true
			if !fn.IsGenerator {
				t.Fatalf("Driver#run must have IsGenerator=true")
			}
		}
	}
	if !foundMelee || !foundSub || !foundDriver {
		t.Fatalf("missing generator functions: melee=%v sub=%v driver=%v", foundMelee, foundSub, foundDriver)
	}
	var foundBare bool
	for _, fn := range resp.Program.Functions {
		if fn.Name == "bareYield" && fn.IsGenerator {
			foundBare = true
		}
	}
	if !foundBare {
		t.Fatalf("missing bareYield generator function")
	}
	if yieldCount != 4 || delegateCount != 1 {
		t.Fatalf("expected 4 yields with 1 delegate in meleeComboCoro, got yields=%d delegate=%d", yieldCount, delegateCount)
	}
	if _, err := binhir.EncodeResponse(resp); err != nil {
		t.Fatalf("binhir.EncodeResponse failed: %v", err)
	}
}

func TestFixedArrayTaggedUnionCodecsAndViews(t *testing.T) {
	src := `
interface Circle {
	readonly kind: "circle";
	radius: f32;
}
interface Box {
	readonly kind: "box";
	w: f32;
}
type Shape = Circle | Box;

@value
class ValA {
	a: i32 = 1 as i32;
}
@value
class ValB {
	b: f32 = 2.0 as f32;
}
type ValUnion = ValA | ValB;

@component
export class Payload {
	slots: FixedArray<f32, 16>;
	valUnion: ValUnion;
	constructor(slots: FixedArray<f32, 16>, valUnion: ValUnion) {
		this.slots = slots;
		this.valUnion = valUnion;
	}
}

export function shapeArea(s: Shape): f32 {
	if (s.kind === "circle") {
		return s.radius;
	}
	return s.w;
}

export function readSlot(p: Payload, i: i32): f32 {
	if (p.slots.length === (16 as u32)) {
		return p.slots[i];
	}
	return 0.0 as f32;
}

export function decodeCodecs(buf: ReadSpan<u8>, u: Uint8ArrayView, i32v: Int32ArrayView, f32v: Float32ArrayView): f32 {
	const dec = JsonCodec.decode<ValA>(buf);
	const r = byteReader(buf);
	const c2 = BinaryCodec.decode<ValA>(r);
	if (u.length > (0 as u32) && i32v.length > (0 as u32) && f32v.length > (0 as u32)) {
		return toF32(dec.value.a + c2.a) + f32v[0];
	}
	return toF32(c2.a);
}

export function encodeCodecs(val: ValA, out: Span<u8>): void {
	const w = byteWriter(out);
	BinaryCodec.encode<ValA>(val, w);
}

export function versionedEncode(val: ValA, out: Span<u8>): u64 {
	const w = byteWriter(out);
	VersionedCodec.encode<ValA>(val, w);
	return VersionedCodec.schemaHash<ValA>();
}

export function versionedDecode(buf: ReadSpan<u8>): ValA {
	const r = byteReader(buf);
	return VersionedCodec.decode<ValA>(r);
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	var sawFixedField, sawLiteralUnion, sawValueClassUnion bool
	for _, td := range resp.Program.Types {
		if td.Name == "Payload" {
			for _, f := range td.Fields {
				if f.Name == "slots" && f.Type == "FixedArray<f32,16>" {
					sawFixedField = true
				}
			}
		}
		if td.Kind == "tagged_union" && td.DiscriminantField == "kind" && len(td.Variants) == 2 {
			sawLiteralUnion = true
		}
		if td.Kind == "tagged_union" && td.DiscriminantField == "$tag" && len(td.Variants) == 2 {
			sawValueClassUnion = true
		}
	}
	if !sawFixedField {
		t.Fatalf("missing FixedArray<f32,16> field on Payload")
	}
	if !sawLiteralUnion || !sawValueClassUnion {
		t.Fatalf("missing synthesized tagged_union TypeDecls: literal=%v valueClass=%v types=%+v", sawLiteralUnion, sawValueClassUnion, resp.Program.Types)
	}
	var sawJsonDecode, sawBinEncode, sawBinDecode, sawVcEncode, sawVcDecode, sawVcHash bool
	for _, fn := range resp.Program.Functions {
		if fn.Name != "decodeCodecs" && fn.Name != "encodeCodecs" && fn.Name != "versionedEncode" && fn.Name != "versionedDecode" {
			continue
		}
		schema.WalkStmts(fn.Body, nil, func(e *schema.Expr) {
			if e.Op == "JsonCodec.decode" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") {
				sawJsonDecode = true
			}
			if e.Op == "BinaryCodec.encode" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") {
				sawBinEncode = true
			}
			if e.Op == "BinaryCodec.decode" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") {
				sawBinDecode = true
			}
			if e.Op == "VersionedCodec.encode" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") {
				sawVcEncode = true
			}
			if e.Op == "VersionedCodec.decode" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") {
				sawVcDecode = true
			}
			if e.Op == "VersionedCodec.schemaHash" && len(e.TypeArgs) == 1 && strings.Contains(e.TypeArgs[0], "ValA") && e.Type == "u64" {
				sawVcHash = true
			}
		})
	}
	if !sawJsonDecode || !sawBinEncode || !sawBinDecode || !sawVcEncode || !sawVcDecode || !sawVcHash {
		t.Fatalf("missing codec TypeArgs: json=%v enc=%v dec=%v vcEnc=%v vcDec=%v vcHash=%v", sawJsonDecode, sawBinEncode, sawBinDecode, sawVcEncode, sawVcDecode, sawVcHash)
	}
}

func TestFixedArrayBoundsRejection(t *testing.T) {
	bad := compileP0P1(t, `export function f(a: FixedArray<f32, 70000>): u32 { return a.length; }`)
	if bad.Status != "error" {
		t.Fatalf("expected error for FixedArray length > 65536, got ok")
	}
	badZero := compileP0P1(t, `export function f(a: FixedArray<f32, 0>): u32 { return a.length; }`)
	if badZero.Status != "error" {
		t.Fatalf("expected error for FixedArray length 0, got ok")
	}
}

func TestEcsV3NetTestAndDetMathMetadata(t *testing.T) {
	src := `
@component
export class Pos {
	@net_sync
	x: f32 = 0.0 as f32;
	@net_bits(12)
	flags: u32 = 0 as u32;
	@net_quantize(-512.0, 512.0, 0.05)
	z: f32 = 0.0 as f32;
}

@value
export class HitEvent {
	dmg: i32 = 10 as i32;
}

@value
export class SimConfig {
	dt: f32 = 0.016 as f32;
}

@stage("FixedUpdate", { before: ["resolve"], after: ["input"] })
@rollback_safe
@system
export function simStep(
	q: Query<[Write<Pos>, With<Pair<ChildOf, Pos>>]>,
	lk: Lookup<Read<Pos>>,
	evW: EventWriter<HitEvent>,
	evR: EventReader<HitEvent>,
	cfg: Res<SimConfig>,
	mutCfg: ResMut<SimConfig>,
	target: Handle<Pos>,
): void {
	const v = detSinF32(cfg.value.dt) + detCosF32(mutCfg.value.dt);
	const fx = fxMul(fx32FromI32(2 as i32), fx32FromI32(3 as i32));
	const p = vec3fx(fx, fx, fx);
	const rng = pcg32Seed(1 as u64, 2 as u64);
	const xr = xoroshiro128PlusSeed(3 as u64, 4 as u64);
	if (v > (0.0 as f32) && p.x === fx && rng.nextU32() === (0 as u32) && xr.nextU64() === (0 as u64)) {
		const h = new HitEvent();
		evW.send(h);
	}
	for (const e of evR) {
		if (e.dmg > (0 as i32)) {
			break;
		}
	}
	for (const [pos] of q) {
		pos.x = pos.x;
	}
	const found = lk.getOrTrap(target);
	if (found.x > (0.0 as f32)) {
	}
}

@on_add(Pos)
export function onPosAdded(): void {}

@on_remove(Pos)
export function onPosRemoved(): void {}

@hierarchy_propagate(ChildOf)
export function propagateChild(): void {}

@test
@test_dual_tier
@max_fuel(50000)
@max_alloc_bytes(0)
@property_test({ runs: 200 })
export function testDeterminism(seed: u64): i32 {
	if (seed === (0 as u64)) {
		return 0 as i32;
	}
	return 1 as i32;
}
`
	resp := compileP0P1(t, src)
	if resp.Status != "ok" || resp.Program == nil {
		t.Fatalf("expected ok, got %+v", resp.Diagnostics)
	}
	var sawNetSync, sawNetBits, sawNetQuant bool
	for _, td := range resp.Program.Types {
		if td.Name == "Pos" {
			for _, f := range td.Fields {
				if f.Name == "x" && f.NetSync {
					sawNetSync = true
				}
				if f.Name == "flags" && f.HasNetBits && f.NetBits == 12 {
					sawNetBits = true
				}
				if f.Name == "z" && f.HasNetQuantize && f.QuantMin == -512.0 && f.QuantMax == 512.0 && f.QuantStep == 0.05 {
					sawNetQuant = true
				}
			}
		}
	}
	if !sawNetSync || !sawNetBits || !sawNetQuant {
		t.Fatalf("missing @net_* field metadata: sync=%v bits=%v quant=%v", sawNetSync, sawNetBits, sawNetQuant)
	}
	var sawSim, sawOnAdd, sawOnRem, sawHier, sawTest bool
	for _, fn := range resp.Program.Functions {
		switch fn.Name {
		case "simStep":
			sawSim = true
			es := fn.EcsSystem
			if es == nil || es.Stage != "FixedUpdate" || !slices.Equal(es.Before, []string{"resolve"}) || !slices.Equal(es.After, []string{"input"}) || !es.RollbackSafe {
				t.Fatalf("simStep EcsSystem v3 metadata mismatch: %+v", es)
			}
			if len(es.Pairs) != 1 || es.Pairs[0].Component != "ChildOf" {
				t.Fatalf("simStep Pair metadata mismatch: %+v", es.Pairs)
			}
			accesses := map[string]bool{}
			for _, a := range es.Accesses {
				accesses[a.Access] = true
			}
			for _, want := range []string{"write", "lookup_read", "event_writer", "event_reader", "res", "res_mut"} {
				if !accesses[want] {
					t.Fatalf("simStep missing access '%s', got %+v", want, es.Accesses)
				}
			}
		case "onPosAdded":
			sawOnAdd = fn.EcsSystem != nil && fn.EcsSystem.OnAdd == "Pos"
		case "onPosRemoved":
			sawOnRem = fn.EcsSystem != nil && fn.EcsSystem.OnRemove == "Pos"
		case "propagateChild":
			sawHier = fn.EcsSystem != nil && fn.EcsSystem.HierarchyRelation == "ChildOf"
		case "testDeterminism":
			m := fn.FnMeta
			sawTest = m != nil && m.IsTest && m.TestDualTier && m.HasMaxFuel && m.MaxFuel == 50000 &&
				m.HasMaxAllocBytes && m.MaxAllocBytes == 0 && m.IsPropertyTest && m.PropertyRuns == 200
		}
	}
	if !sawSim || !sawOnAdd || !sawOnRem || !sawHier || !sawTest {
		t.Fatalf("missing v3/test metadata: sim=%v add=%v rem=%v hier=%v test=%v", sawSim, sawOnAdd, sawOnRem, sawHier, sawTest)
	}
}
