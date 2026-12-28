// SPDX-License-Identifier: Apache-2.0
package hir_test

import (
	"context"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func compileP4B(t *testing.T, path, src string) schema.Response {
	t.Helper()
	return hir.CompileV1(context.Background(), schema.Request{
		RootFile: path,
		Files:    []schema.InputFile{{Path: path, Content: src}},
		Target:   "windows-x86_64-msvc",
	})
}

func TestP4AccumulateSystemAndConflictChecks(t *testing.T) {
	okSrc := `
@component
export class Health {
  hp: f32 = 100.0;
  shield: i32 = 10;
}

@system
export function applyDamage(acc: Accumulate<Health>, e: Handle<Health>): void {
  acc.add(e, new Health());
}

@system
export function queryAccumulate(q: Query<[Accumulate<Health>]>): void {
  for (const [h] of q) {
    h.hp = h.hp + toF32(1.0);
  }
}
`
	okRes := compileP4B(t, "/src/acc_ok.ts", okSrc)
	if okRes.Status != "ok" || okRes.Program == nil {
		t.Fatalf("expected ok, got diagnostics: %+v", okRes.Diagnostics)
	}
	foundAcc := false
	foundQueryAcc := false
	for _, fn := range okRes.Program.Functions {
		if fn.Name == "applyDamage" && fn.EcsSystem != nil {
			for _, acc := range fn.EcsSystem.Accesses {
				if acc.Access == "accumulate" && acc.Component == "Health" {
					foundAcc = true
				}
			}
		}
		if fn.Name == "queryAccumulate" && fn.EcsSystem != nil {
			for _, acc := range fn.EcsSystem.Accesses {
				if acc.Access == "accumulate" && acc.Component == "Health" {
					foundQueryAcc = true
				}
			}
		}
	}
	if !foundAcc || !foundQueryAcc {
		t.Fatalf("expected Accumulate<Health> access metadata: param=%v query=%v", foundAcc, foundQueryAcc)
	}

	conflictSrc := `
@component
export class Health {
  hp: f32 = 100.0;
}

@component
export class TagOnly {
  flag: bool = false;
}

@system
export function badConflict(q: Query<[Write<Health>, Accumulate<Health>]>): void {
  for (const [h] of q) {
    h.hp = h.hp + toF32(1.0);
  }
}

@system
export function badNonNumeric(acc: Accumulate<TagOnly>): void {
  let _ = acc;
}
`
	res := compileP4B(t, "/src/acc_bad.ts", conflictSrc)
	var sawConflict, sawNonNumeric bool
	for _, d := range res.Diagnostics {
		if d.Code == "r10-query-alias-conflict" {
			sawConflict = true
		}
		if d.Code == "r10-ecs-accumulate-nonnumeric" {
			sawNonNumeric = true
		}
	}
	if !sawConflict || !sawNonNumeric {
		t.Fatalf("expected conflict=%v nonnumeric=%v, got: %+v", sawConflict, sawNonNumeric, res.Diagnostics)
	}
}

func TestP4SpatialBuiltinsAndCoroCombinators(t *testing.T) {
	src := `
@system
export function spatialStep(
  g2: ResMut<SpatialGrid2D>,
  g3: ResMut<SpatialGrid3D>,
  bvh: Res<StaticBVH>
): u32 {
  g2.value.clear(toF32(4.0));
  g2.value.insert(toU64(1), toF32(0.0), toF32(0.0));
  const n2 = g2.value.build();
  g3.value.clear(toF32(4.0));
  g3.value.insert(toU64(2), toF32(0.0), toF32(0.0), toF32(0.0));
  const n3 = g3.value.build();
  bvh.value.clear();
  bvh.value.insertAabb(toU64(3), toF32(1.0), toF32(-1.0), toF32(-1.0), toF32(2.0), toF32(1.0), toF32(1.0));
  const nb = bvh.value.build();
  return n2 + n3 + nb;
}

@coroutine @component
function* branchA(): Coroutine<YieldWait, u32, u32> {
  yield waitNextTick();
  return toU32(1);
}

@coroutine @component
function* branchB(): Coroutine<YieldWait, u32, u32> {
  yield waitNextTick();
  yield waitNextTick();
  return toU32(2);
}

@coroutine @component
export function* raceParent(): Coroutine<YieldWait, u32, u32> {
  const winner: u32 = yield* race(branchA(), branchB());
  return winner;
}

@coroutine @component
export function* allParent(): Coroutine<YieldWait, void, u32> {
  yield* all(branchA(), branchB());
}
`
	res := compileP4B(t, "/src/p4_coro.ts", src)
	if res.Status != "ok" || res.Program == nil {
		t.Fatalf("expected ok, got diagnostics: %+v", res.Diagnostics)
	}
	var sawRace, sawAll, sawG2Build, sawBvhBuild bool
	for _, fn := range res.Program.Functions {
		for _, st := range fn.Body {
			if st.Expr != nil && st.Expr.Kind == "yield" && st.Expr.Delegate && st.Expr.Left != nil {
				if st.Expr.Left.Target == "builtin:coro_race" {
					sawRace = true
				}
				if st.Expr.Left.Target == "builtin:coro_all" {
					sawAll = true
				}
			}
			if st.Expr != nil && st.Expr.Target == "extern:__tsfg_p4_g2_build" {
				sawG2Build = true
			}
			if st.Expr != nil && st.Expr.Target == "extern:__tsfg_p4_bvh_build" {
				sawBvhBuild = true
			}
		}
	}
	if !sawRace || !sawAll || !sawG2Build || !sawBvhBuild {
		t.Fatalf("missing expected lowerings: race=%v all=%v g2=%v bvh=%v", sawRace, sawAll, sawG2Build, sawBvhBuild)
	}
}
