// SPDX-License-Identifier: Apache-2.0
// Adversarial HIR/LSP regression tests (reviews 55-57).
package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTsfgReview55AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Critical-1: Interprocedural heap-alias and global-alias capture propagation + globalOwnersOf heap keys
	t.Run("interproc_heap_and_global_alias_capture_propagation", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "P1_closure_mutSpan_over_local_heap_box_arr",
				src: `
class Box { arr: i32[] = [1, 2]; }
function mutBoxViaClosure(b: Box): void {
  const a = b.arr;
  const cl = (): void => { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 7; };
  cl();
}
export function bad(): i32 {
  const b = new Box();
  const rs = readSpan(b.arr, 0 as u32, 1 as u32);
  mutBoxViaClosure(b);
  return rs[0];
}`,
			},
			{
				name: "P2_closure_push_over_local_heap_box_arr",
				src: `
class Box { arr: i32[] = [1, 2]; }
function pushBoxViaClosure(b: Box): void {
  const a = b.arr;
  const cl = (): void => { a.push(9); };
  cl();
}
export function bad(): i32 {
  const b = new Box();
  const rs = readSpan(b.arr, 0 as u32, 1 as u32);
  pushBoxViaClosure(b);
  return rs[0];
}`,
			},
			{
				name: "P3_global_arr_aliased_into_box_mutSpan_via_closure",
				src: `
class Box { arr: i32[] = [1, 2]; }
const gArr: i32[] = [1, 2];
function mutGlobalViaClosure(): void {
  const a = gArr;
  const cl = (): void => { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 8; };
  cl();
}
export function bad(): i32 {
  const b = new Box();
  b.arr = gArr;
  const rs = readSpan(b.arr, 0 as u32, 1 as u32);
  mutGlobalViaClosure();
  return rs[0];
}`,
			},
			{
				name: "P_global_direct_mutSpan_vs_local_box_arr",
				src: `
class Box { arr: i32[] = [1, 2]; }
const gArr: i32[] = [1, 2];
function mutGlobalDirect(): void {
  const ms = mutSpan(gArr, 0 as u32, 1 as u32);
  ms[0] = 9;
}
export function bad(): i32 {
  const b = new Box();
  b.arr = gArr;
  const rs = readSpan(b.arr, 0 as u32, 1 as u32);
  mutGlobalDirect();
  return rs[0];
}`,
			},
			{
				name: "P_for_of_closure_mutSpan_over_list_element",
				src: `
function mutAllViaClosure(lists: i32[][]): void {
  for (const a of lists) {
    const cl = (): void => { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 5; };
    cl();
  }
}
export function bad(): i32 {
  const x: i32[] = [1, 2];
  const lists: i32[][] = [x];
  const rs = readSpan(x, 0 as u32, 1 as u32);
  mutAllViaClosure(lists);
  return rs[0];
}`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Precision check: disjoint heap element type f32[] must NOT falsely conflict with i32[] global/box mutSpan.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class Box { arr: i32[] = [1, 2]; floats: f32[] = [1.0 as f32]; }
const gArr: i32[] = [1, 2];
function mutBoxViaClosure(b: Box): void {
  const a = b.arr;
  const cl = (): void => { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 7; };
  cl();
}
function mutGlobalDirect(): void {
  const ms = mutSpan(gArr, 0 as u32, 1 as u32);
  ms[0] = 9;
}
export function ok(): f32 {
  const b = new Box();
  const rs = readSpan(b.floats, 0 as u32, 1 as u32);
  mutBoxViaClosure(b);
  mutGlobalDirect();
  return rs[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint f32[] borrow not to conflict with i32[] mutSpan, got %+v", okResp.Diagnostics)
		}
	})

	// 2. High-1: Sync HOF (arr_op/map_op/set_op) callbacks and non-param callsParam callbacks
	t.Run("sync_hof_and_nonparam_callback_borrow_checks", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "P_cb_nonparam_mutSpan_via_helper",
				src: `
const gArr: i32[] = [1, 2];
function invokeWithGlobal(cb: (a: i32[]) => void): void { cb(gArr); }
function mutateSpan(a: i32[]): void { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 4; }
export function bad(): i32 {
  const rs = readSpan(gArr, 0 as u32, 1 as u32);
  invokeWithGlobal(mutateSpan);
  return rs[0];
}`,
			},
			{
				name: "P_cb_nonparam_readSpan_while_mut",
				src: `
const gArr: i32[] = [1, 2];
function invokeWithGlobal(cb: (a: i32[]) => i32): i32 { return cb(gArr); }
function readOne(a: i32[]): i32 { const rs = readSpan(a, 0 as u32, 1 as u32); return rs[0]; }
export function bad(): i32 {
  const ms = mutSpan(gArr, 0 as u32, 1 as u32);
  const v = invokeWithGlobal(readOne);
  ms[0] = v;
  return ms[0];
}`,
			},
			{
				name: "P_arr_op_hof_nonparam_forwarded_cb",
				src: `
const gList: i32[][] = [[1, 2]];
function applyAll(cb: (a: i32[]) => void): void { gList.forEach(cb); }
function mutateSpan(a: i32[]): void { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 5; }
export function bad(): i32 {
  const x = gList[0];
  const rs = readSpan(x, 0 as u32, 1 as u32);
  applyAll(mutateSpan);
  return rs[0];
}`,
			},
			{
				name: "P_samefn_array_lit_forEach_mutSpan",
				src: `
const gArr: i32[] = [1, 2];
function mutateSpan(a: i32[]): void { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 6; }
export function bad(): i32 {
  const rs = readSpan(gArr, 0 as u32, 1 as u32);
  [gArr].forEach(mutateSpan);
  return rs[0];
}`,
			},
			{
				name: "P_samefn_local_array_lit_forEach_pushOne",
				src: `
function pushOne(a: i32[]): void { a.push(9); }
export function bad(): i32 {
  const localArr: i32[] = [1, 2];
  const rs = readSpan(localArr, 0 as u32, 1 as u32);
  [localArr].forEach(pushOne);
  return rs[0];
}`,
			},
			{
				name: "P_samefn_arr_map_mutSpan",
				src: `
const gArr: i32[] = [1, 2];
function mutateSpan(a: i32[]): i32 { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 7; return ms[0]; }
export function bad(): i32 {
  const rs = readSpan(gArr, 0 as u32, 1 as u32);
  const res = [gArr].map(mutateSpan);
  return rs[0] + res[0];
}`,
			},
			{
				name: "P_samefn_glist_map_mutSpan",
				src: `
const gList: i32[][] = [[1, 2]];
function mutateSpan(a: i32[]): i32 { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 7; return ms[0]; }
export function bad(): i32 {
  const x = gList[0];
  const rs = readSpan(x, 0 as u32, 1 as u32);
  const res = gList.map(mutateSpan);
  return rs[0] + res[0];
}`,
			},
			{
				name: "P_samefn_reduce_mutSpan",
				src: `
const gList: i32[][] = [[1, 2]];
function mutateAcc(acc: i32, a: i32[]): i32 { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = acc; return ms[0]; }
export function bad(): i32 {
  const x = gList[0];
  const rs = readSpan(x, 0 as u32, 1 as u32);
  const v = gList.reduce(mutateAcc, 3);
  return rs[0] + v;
}`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Precision check: unescaped local array with non-mutating HOF callback on disjoint list must pass.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
const gList: i32[][] = [[1, 2]];
function mutateSpan(a: i32[]): void { const ms = mutSpan(a, 0 as u32, 1 as u32); ms[0] = 6; }
export function ok(): i32 {
  const localOnly: i32[] = [10, 20];
  const rs = readSpan(localOnly, 0 as u32, 1 as u32);
  gList.forEach(mutateSpan);
  return rs[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected unescaped local array not to conflict with gList.forEach(mutateSpan), got %+v", okResp.Diagnostics)
		}
	})

	// 3. High-2: Covariant built-in generic wrappers (Handle, Promise/PromiseLike, StorageReadBuffer/StorageBuffer, UniformBuffer)
	t.Run("covariant_builtin_generic_wrappers_in_heap_alias", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "Handle_Sub_vs_ReadonlyArray_Handle_Base",
				src: `
class Base { x: i32 = 1; }
class Sub extends Base { y: i32 = 2; }
function mutHandles(hs: Handle<Sub>[]): void { const ms = mutSpan(hs, 0 as u32, 1 as u32); ms[0] = ms[0]; }
export function bad(hs: Handle<Sub>[]): Handle<Base> {
  const ro: ReadonlyArray<Handle<Base>> = hs;
  const rs = readSpan(ro, 0 as u32, 1 as u32);
  mutHandles(hs);
  return rs[0];
}`,
			},
			{
				name: "Promise_Sub_vs_ReadonlyArray_PromiseLike_Base",
				src: `
class Base { x: i32 = 1; }
class Sub extends Base { y: i32 = 2; }
class Box { ps: Promise<Sub>[] = []; }
const gBox = new Box();
function mutPromises(): void { const ms = mutSpan(gBox.ps, 0 as u32, 1 as u32); ms[0] = ms[0]; }
export function bad(ro: ReadonlyArray<PromiseLike<Base>>): PromiseLike<Base> {
  const rs = readSpan(ro, 0 as u32, 1 as u32);
  mutPromises();
  return rs[0];
}`,
			},
			{
				name: "StorageBuffer_Sub_vs_ReadonlyArray_StorageReadBuffer_Base",
				src: `
class Base { x: i32 = 1; }
class Sub extends Base { y: i32 = 2; }
class Box { bufs: StorageBuffer<Sub>[] = []; }
const gBox = new Box();
function mutBufs(): void { const ms = mutSpan(gBox.bufs, 0 as u32, 1 as u32); ms[0] = ms[0]; }
export function bad(ro: ReadonlyArray<StorageReadBuffer<Base>>): StorageReadBuffer<Base> {
  const rs = readSpan(ro, 0 as u32, 1 as u32);
  mutBufs();
  return rs[0];
}`,
			},
			{
				name: "UniformBuffer_Sub_vs_ReadonlyArray_UniformBuffer_Base",
				src: `
class Base { x: i32 = 1; }
class Sub extends Base { y: i32 = 2; }
class Box { bufs: UniformBuffer<Sub>[] = []; }
const gBox = new Box();
function mutUniforms(): void { const ms = mutSpan(gBox.bufs, 0 as u32, 1 as u32); ms[0] = ms[0]; }
export function bad(ro: ReadonlyArray<UniformBuffer<Base>>): UniformBuffer<Base> {
  const rs = readSpan(ro, 0 as u32, 1 as u32);
  mutUniforms();
  return rs[0];
}`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-borrow-conflict") {
					t.Fatalf("expected r01-span-borrow-conflict for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}

		// Precision check: Handle<i32>[] vs Handle<f32>[] must NOT falsely conflict.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
class Box { hi: Handle<i32>[] = []; hf: Handle<f32>[] = []; }
const gBox = new Box();
function mutI32Handles(): void { const ms = mutSpan(gBox.hi, 0 as u32, 1 as u32); ms[0] = ms[0]; }
export function ok(ro: ReadonlyArray<Handle<f32>>): Handle<f32> {
  const rs = readSpan(ro, 0 as u32, 1 as u32);
  mutI32Handles();
  return rs[0];
}`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected disjoint Handle<f32>[] vs Handle<i32>[] not to conflict, got %+v", okResp.Diagnostics)
		}
	})

	// 4. Medium-1: Combined field+method fixed-point and mutually recursive generic class templates
	t.Run("lsp_generic_field_from_method_and_mutually_recursive_templates", func(t *testing.T) {
		src := strings.Join([]string{
			`export class Box<T> {`,
			`  v = this.makeV();`,
			`  makeV() { return 1 as i8; }`,
			`  getV() { return this.v; }`,
			`  tag!: T;`,
			`}`,
			`export class C<T> {`,
			`  makeD() { return new D<T>(); }`,
			`  getV() { return 1 as i8; }`,
			`  tag!: T;`,
			`}`,
			`export class D<T> {`,
			`  c = new C<T>();`,
			`  useCV() { return this.c.getV(); }`,
			`  tag!: T;`,
			`}`,
		}, "\n")
		diagResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/mutual.ts",
			Files: map[string]string{"/src/mutual.ts": src},
		})
		if diagResp.Status != "ok" {
			t.Fatalf("expected lsp diagnostics ok, got %+v", diagResp)
		}
		if got := diagResp.Signatures["Box#getV"]; got != "()=>i8" {
			t.Fatalf("expected Box#getV signature '()=>i8', got %q (all=%+v)", got, diagResp.Signatures)
		}
		if got := diagResp.Signatures["D#useCV"]; got != "()=>i8" {
			t.Fatalf("expected D#useCV signature '()=>i8', got %q (all=%+v)", got, diagResp.Signatures)
		}
		// Hover on `this.v` (line 3 col 24) and `this.c.getV` (line 13 col 27)
		hoverBoxV := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/mutual.ts", Line: 3, Character: 24,
			Files: map[string]string{"/src/mutual.ts": src},
		})
		if hoverBoxV.Hover == nil || !strings.Contains(hoverBoxV.Hover.Contents, "i8") {
			t.Fatalf("expected hover on Box.v to contain i8, got %+v", hoverBoxV.Hover)
		}
		hoverDU := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/mutual.ts", Line: 13, Character: 27,
			Files: map[string]string{"/src/mutual.ts": src},
		})
		if hoverDU.Hover == nil || !strings.Contains(hoverDU.Hover.Contents, "() => i8") {
			t.Fatalf("expected hover on D.c.getV to contain '() => i8', got %+v", hoverDU.Hover)
		}
		// Reverse declaration order (D before C): must also converge to ()=>i8.
		revSrc := strings.Join([]string{
			`export class D<T> {`,
			`  c = new C<T>();`,
			`  useCV() { return this.c.getV(); }`,
			`  tag!: T;`,
			`}`,
			`export class C<T> {`,
			`  makeD() { return new D<T>(); }`,
			`  getV() { return 1 as i8; }`,
			`  tag!: T;`,
			`}`,
		}, "\n")
		revResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/mutual_rev.ts",
			Files: map[string]string{"/src/mutual_rev.ts": revSrc},
		})
		if revResp.Signatures["D#useCV"] != "()=>i8" {
			t.Fatalf("expected reverse-order D#useCV '()=>i8', got %q (all=%+v)", revResp.Signatures["D#useCV"], revResp.Signatures)
		}
	})

	// 5. Medium-2: Cross-file broken dependency degrading return type to void must NOT emit false hot-reload warning
	t.Run("lsp_cross_file_broken_dep_preserves_signature", func(t *testing.T) {
		filesV1 := map[string]string{
			"/src/dep.ts":  `export function depVal() { return 1 as i8; }`,
			"/src/main.ts": `import { depVal } from "./dep"; export function callerClean() { return depVal(); }`,
		}
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts", Files: filesV1,
		})
		if clean.Signatures["callerClean"] != "()=>i8" {
			t.Fatalf("expected baseline callerClean ()=>i8, got %+v", clean.Signatures)
		}
		filesBrokenDep := map[string]string{
			"/src/dep.ts":  `export function depVal() { return 1 + ; }`,
			"/src/main.ts": `import { depVal } from "./dep"; export function callerClean() { return depVal(); }`,
		}
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts", Files: filesBrokenDep,
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false r09-hot-reload-signature-change when dep.ts is broken: %+v", d)
			}
		}
		if broken.Signatures["callerClean"] != "()=>i8" {
			t.Fatalf("expected callerClean signature preserved as ()=>i8, got %q", broken.Signatures["callerClean"])
		}
		// Genuine edit removing the value return MUST still warn even while dep.ts is broken.
		filesGenuineVoid := map[string]string{
			"/src/dep.ts":  `export function depVal() { return 1 + ; }`,
			"/src/main.ts": `import { depVal } from "./dep"; export function callerClean() { depVal(); }`,
		}
		genuine := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/main.ts", Files: filesGenuineVoid,
			PrevSignatures: clean.Signatures,
		})
		sawWarn := false
		for _, d := range genuine.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" && strings.Contains(d.Message, "'callerClean'") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected genuine void edit to still emit r09-hot-reload-signature-change, got %+v", genuine.Diagnostics)
		}
	})

	// 6. Medium-3: Strict @gpu_kernel option validation rejects unknown options, extra args, spreads, and duplicates
	t.Run("gpu_kernel_strict_option_validation", func(t *testing.T) {
		rejectCases := []struct {
			name string
			src  string
		}{
			{
				name: "unknown_option_key",
				src: `
@gpu_kernel({ unknownOpt: 1 } as any)
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`,
			},
			{
				name: "unknown_option_key_literal",
				src: `
const opts = { unknownOpt: 1 as u32 };
@gpu_kernel({ workgroupSize: 64 as u32, extra: 1 as u32 })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`,
			},
			{
				name: "duplicate_workgroupSize",
				src: `
@gpu_kernel({ workgroupSize: 64 as u32, workgroupSize: 32 as u32 })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`,
			},
			{
				name: "excess_call_arguments",
				src: `
@gpu_kernel({ workgroupSize: 64 as u32 }, 1 as u32)
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`,
			},
			{
				name: "shorthand_option_property",
				src: `
const workgroupSize: u32 = 64 as u32;
@gpu_kernel({ workgroupSize })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad.ts",
					Files:    []inputFile{{Path: "/src/bad.ts", Content: tc.src}},
				})
				if resp.Status == "ok" {
					t.Fatalf("expected error for %s, got status=ok", tc.name)
				}
			})
		}
		// Specifically verify a TS-type-valid unknown option (via spread or computed/method) triggers r11-gpu-invalid-workgroup directly:
		respSpread := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_spread.ts",
			Files: []inputFile{{Path: "/src/bad_spread.ts", Content: `
const baseOpts: { readonly workgroupSize: u32 } = { workgroupSize: 64 as u32 };
@gpu_kernel({ ...baseOpts })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if respSpread.Status == "ok" || !hasDiagCode(respSpread.Diagnostics, "r11-gpu-invalid-workgroup") {
			t.Fatalf("expected r11-gpu-invalid-workgroup on spread option, got %+v", respSpread.Diagnostics)
		}
		respMethod := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_getter.ts",
			Files: []inputFile{{Path: "/src/bad_getter.ts", Content: `
@gpu_kernel({ get workgroupSize(): u32 { return 64 as u32; } })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if respMethod.Status == "ok" || !hasDiagCode(respMethod.Diagnostics, "r11-gpu-invalid-workgroup") {
			t.Fatalf("expected r11-gpu-invalid-workgroup on getter option, got %+v", respMethod.Diagnostics)
		}
		// Valid bare & literal workgroupSize still compile cleanly
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok.ts",
			Files: []inputFile{{Path: "/src/ok.ts", Content: `
@gpu_kernel({ workgroupSize: 128 as u32 })
export function k1(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }
@gpu_kernel
export function k2(out: StorageBuffer<f32>): void { out[0] = 2.0 as f32; }`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected valid @gpu_kernel declarations to compile cleanly, got %+v", okResp.Diagnostics)
		}
	})

	// 7. Low-1: Uniform display-type normalization in LSP hot-reload signatures (no opaque type:/ or struct_lit: prefixes)
	t.Run("lsp_hot_reload_signatures_use_uniform_display_types", func(t *testing.T) {
		src := strings.Join([]string{
			`export class Vec2 { x: f32 = 0.0 as f32; y: f32 = 0.0 as f32; }`,
			`export class Box<T> { v: T; constructor(v: T) { this.v = v; } }`,
			`export function useVec(v: Vec2): Vec2 { return v; }`,
			`export function useAnon(p: { x: i8 }): { x: i8 } { return p; }`,
			`export function useBox(b: Box<i8[]>): Box<i8[]> { return b; }`,
		}, "\n")
		resp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/sig.ts",
			Files: map[string]string{"/src/sig.ts": src},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected lsp diagnostics ok, got %+v", resp)
		}
		for k, sig := range resp.Signatures {
			if strings.Contains(sig, "type:") || strings.Contains(sig, "struct_lit:") {
				t.Fatalf("signature %q contains raw internal HIR ID: %q", k, sig)
			}
		}
		if resp.Signatures["useVec"] != "(Vec2)=>Vec2" {
			t.Fatalf("expected useVec=(Vec2)=>Vec2, got %q", resp.Signatures["useVec"])
		}
		if resp.Signatures["useAnon"] != "({x:i8})=>{x:i8}" {
			t.Fatalf("expected useAnon=({x:i8})=>{x:i8}, got %q", resp.Signatures["useAnon"])
		}
		if resp.Signatures["useBox"] != "(Box<Array<i8>>)=>Box<Array<i8>>" {
			t.Fatalf("expected useBox=(Box<Array<i8>>)=>Box<Array<i8>>, got %q", resp.Signatures["useBox"])
		}
	})
}

func TestTsfgReview56AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Medium-1: Preserve readonly T[] / ReadonlyArray<T> across hot-reload signatures, hover, and completion,
	//    and keep TS syntax (no HIR fn()-> leaks) with proper union grouping parens.
	t.Run("lsp_readonly_array_and_fn_union_display_parity", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function f(xs: readonly i8[], ys: ReadonlyArray<i8>): readonly i8[] { return xs; }`,
			`export function roId<T>(xs: readonly T[]): readonly T[] { return xs; }`,
			`export function takeRO(xs: readonly i8[], cb: (() => i8) | undefined): ((z: i32) => void) | null { return null; }`,
			`export function roUnion(xs: readonly i8[] | undefined): readonly i8[] | undefined { return xs; }`,
			`export class C { m(xs: readonly i8[], ys: ReadonlyArray<i8>): readonly i8[] { return xs; } }`,
			`export function useC(c: C): void { c.m([1 as i8], [2 as i8]); }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro.ts",
			Files: map[string]string{"/src/ro.ts": v1},
		})
		if clean.Status != "ok" || len(clean.Diagnostics) != 0 {
			t.Fatalf("expected clean ro.ts diagnostics ok with 0 errors, got %+v", clean)
		}
		if got := clean.Signatures["f"]; got != "(ReadonlyArray<i8>,ReadonlyArray<i8>)=>ReadonlyArray<i8>" {
			t.Fatalf("expected f=(ReadonlyArray<i8>,ReadonlyArray<i8>)=>ReadonlyArray<i8>, got %q", got)
		}
		if got := clean.Signatures["roId"]; got != "<T>(ReadonlyArray<T>)=>ReadonlyArray<T>" {
			t.Fatalf("expected roId=<T>(ReadonlyArray<T>)=>ReadonlyArray<T>, got %q", got)
		}
		if got := clean.Signatures["roUnion"]; got != "(ReadonlyArray<i8>|undefined)=>ReadonlyArray<i8>|undefined" {
			t.Fatalf("expected roUnion=(ReadonlyArray<i8>|undefined)=>ReadonlyArray<i8>|undefined, got %q", got)
		}
		// Clean -> broken edit must NOT emit false r09-hot-reload-signature-change on readonly T[]!
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro.ts",
			Files:          map[string]string{"/src/ro.ts": v1 + "\nexport function broken( { {\n"},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on readonly array under broken parse: %+v", d)
			}
		}
		// Mutability change on generic roId (`readonly T[]` -> `T[]`) MUST warn!
		mutChanged := strings.Replace(v1, "roId<T>(xs: readonly T[]): readonly T[]", "roId<T>(xs: T[]): T[]", 1)
		mutResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro.ts",
			Files:          map[string]string{"/src/ro.ts": mutChanged},
			PrevSignatures: clean.Signatures,
		})
		sawMutWarn := false
		for _, d := range mutResp.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" && strings.Contains(d.Message, "'roId'") {
				sawMutWarn = true
			}
		}
		if !sawMutWarn {
			t.Fatalf("expected r09-hot-reload-signature-change when roId changes readonly T[] to T[], got %+v", mutResp.Diagnostics)
		}
		// Hover on `roId` (line 1 col 17) and `takeRO` (line 2 col 17) must preserve `readonly` and never leak `fn()->`!
		hovRoId := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/ro.ts", Line: 1, Character: 17,
			Files: map[string]string{"/src/ro.ts": v1},
		})
		if hovRoId.Hover == nil || !strings.Contains(hovRoId.Hover.Contents, "(xs: readonly T[]) => readonly T[]") {
			t.Fatalf("expected hover on roId to preserve readonly T[], got %+v", hovRoId.Hover)
		}
		hovTakeRO := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/ro.ts", Line: 2, Character: 17,
			Files: map[string]string{"/src/ro.ts": v1},
		})
		if hovTakeRO.Hover == nil || strings.Contains(hovTakeRO.Hover.Contents, "fn(") ||
			!strings.Contains(hovTakeRO.Hover.Contents, "xs: readonly i8[]") ||
			!strings.Contains(hovTakeRO.Hover.Contents, "cb: (() => i8) | undefined") {
			t.Fatalf("expected clean TS hover on takeRO, got %+v", hovTakeRO.Hover)
		}
		// Completion on `c.` must preserve `readonly i8[]` on `C.m`!
		compSrc := strings.Join([]string{
			`export class C { m(xs: readonly i8[], ys: ReadonlyArray<i8>): readonly i8[] { return xs; } }`,
			`export function useC(c: C): void { c.`,
		}, "\n")
		compResp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "completion", File: "/src/ro_c.ts", Line: 1, Character: 37,
			Files: map[string]string{"/src/ro_c.ts": compSrc},
		})
		foundM := ""
		for _, it := range compResp.Completions {
			if it.Label == "m" {
				foundM = it.Detail
			}
		}
		if foundM != "(xs: readonly i8[], ys: ReadonlyArray<i8>) => readonly i8[]" {
			t.Fatalf("expected C.m completion detail '(xs: readonly i8[], ys: ReadonlyArray<i8>) => readonly i8[]', got %q", foundM)
		}
	})

	// 2. Medium-2: @gpu_kernel workgroupSize `as <int>` casts must enforce R01 integer range validation
	t.Run("gpu_kernel_workgroup_as_cast_integer_range", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			expr string
		}{
			{"300_as_u8", "300 as u8"},
			{"256_as_u8", "256 as u8"},
			{"128_as_i8", "128 as i8"},
			{"nested_300_as_i32_as_u8", "(300 as i32) as u8"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				src := fmt.Sprintf(`@gpu_kernel({ workgroupSize: %s })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`, tc.expr)
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad_wg.ts",
					Files:    []inputFile{{Path: "/src/bad_wg.ts", Content: src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-d-integer-range") {
					t.Fatalf("expected r01-d-integer-range for workgroupSize %s, got status=%s diags=%+v", tc.expr, resp.Status, resp.Diagnostics)
				}
			})
		}
		// Valid in-range u8 cast (`64 as u8`) must still compile cleanly.
		okResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok_wg.ts",
			Files: []inputFile{{Path: "/src/ok_wg.ts", Content: `
@gpu_kernel({ workgroupSize: 64 as u8 })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if okResp.Status != "ok" {
			t.Fatalf("expected workgroupSize 64 as u8 to compile cleanly, got %+v", okResp.Diagnostics)
		}
	})

	// 3. Low-1: Parenthesized negated minimum integer literals must satisfy R01 exact range
	t.Run("parenthesized_negated_min_int_literals", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/min_lit.ts",
			Files: []inputFile{{Path: "/src/min_lit.ts", Content: `
export function mins(cond: bool): i32 {
  const a: i8 = -(128);
  const b: i8 = -((128));
  const c: i32 = -(2147483648);
  const d: i8 = cond ? -(128) : (0 as i8);
  return toI32(a) + toI32(b) + c + toI32(d);
}`}},
		})
		if resp.Status != "ok" {
			t.Fatalf("expected parenthesized negated min int literals to pass, got %+v", resp.Diagnostics)
		}
		// Out-of-range -(129) for i8 must still fail r01-d-integer-range!
		badResp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_min.ts",
			Files:    []inputFile{{Path: "/src/bad_min.ts", Content: `export function bad(): i8 { const a: i8 = -(129); return a; }`}},
		})
		if badResp.Status == "ok" || !hasDiagCode(badResp.Diagnostics, "r01-d-integer-range") {
			t.Fatalf("expected r01-d-integer-range for -(129) as i8, got %+v", badResp.Diagnostics)
		}
	})

	// 4. Low-2: Template literal interpolation of non-escaping Span<T>/ReadSpan<T> views is rejected
	t.Run("template_literal_span_interpolation_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "read_span_template_interp",
				src: `export function bad(arr: i32[]): string {
  const rs = readSpan(arr, 0 as u32, 1 as u32);
  return ` + "`v=${rs}`" + `;
}`,
			},
			{
				name: "mut_span_template_interp",
				src: `export function bad(arr: i32[]): string {
  const ms = mutSpan(arr, 0 as u32, 1 as u32);
  return ` + "`v=${ms}`" + `;
}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad_tpl.ts",
					Files:    []inputFile{{Path: "/src/bad_tpl.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-escape") {
					t.Fatalf("expected r01-span-escape for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})
}

func TestTsfgReview57AdversarialRegressions(t *testing.T) {
	hasDiagCode := func(diags []tsfgHirDiagnostic, code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}

	// 1. Medium-1: Union with `ro:` arm formats as `Readonly<Point> | undefined` (not `Readonly<Point | undefined>`)
	//    and maintains clean-vs-broken hot-reload parity.
	t.Run("lsp_readonly_union_formatting_and_hot_reload_parity", func(t *testing.T) {
		v1 := strings.Join([]string{
			`class Point { x: i8 = 1 as i8; }`,
			`export function fOpt(p?: Readonly<Point>): void { return; }`,
			`export function fUnion(p: Readonly<Point> | string): void { return; }`,
			`export function makeRO(cond: bool, p: Point) {`,
			`  if (cond) { const r: Readonly<Point> = p; return r; }`,
			`  return undefined;`,
			`}`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro_u.ts",
			Files: map[string]string{"/src/ro_u.ts": v1},
		})
		if clean.Status != "ok" || len(clean.Diagnostics) != 0 {
			t.Fatalf("expected clean ro_u.ts diagnostics ok, got %+v", clean)
		}
		if got := clean.Signatures["fOpt"]; got != "(Readonly<Point>|undefined)=>void" {
			t.Fatalf("expected fOpt=(Readonly<Point>|undefined)=>void, got %q", got)
		}
		if got := clean.Signatures["fUnion"]; got != "(Readonly<Point>|string)=>void" {
			t.Fatalf("expected fUnion=(Readonly<Point>|string)=>void, got %q", got)
		}
		// Hover on `makeRO` (line 3 col 17) must show `Readonly<Point> | undefined` (not `Readonly<Point | undefined>`)
		hov := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/ro_u.ts", Line: 3, Character: 17,
			Files: map[string]string{"/src/ro_u.ts": v1},
		})
		if hov.Hover == nil || !strings.Contains(hov.Hover.Contents, "Readonly<Point> | undefined") ||
			strings.Contains(hov.Hover.Contents, "Readonly<Point | undefined>") {
			t.Fatalf("expected hover on makeRO to show 'Readonly<Point> | undefined', got %+v", hov.Hover)
		}
		// Incomplete body edit on fOpt/fUnion must NOT emit false r09-hot-reload-signature-change!
		vBroken := strings.Join([]string{
			`class Point { x: i8 = 1 as i8; }`,
			`export function fOpt(p?: Readonly<Point>): void `,
			`export function fUnion(p: Readonly<Point> | string): void `,
			`export function makeRO(cond: bool, p: Point) {`,
			`  if (cond) { const r: Readonly<Point> = p; return r; }`,
			`  return undefined;`,
			`}`,
		}, "\n")
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/ro_u.ts",
			Files:          map[string]string{"/src/ro_u.ts": vBroken},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on Readonly union under broken body: %+v", d)
			}
		}
	})

	// 2. Medium-2: Destructured function-type params and inline object type literals normalize identically
	//    across HIR and AST fallback (zero false hot-reload warnings on broken bodies or generic fns).
	t.Run("lsp_destructured_fn_param_and_inline_object_literal_normalization", func(t *testing.T) {
		v1 := strings.Join([]string{
			`export function fObj(o: { b: number, a: boolean }): void { return; }`,
			`export function fDestruct(cb: ({ a: x }: { a: i32 }) => void): void { return; }`,
			`export function fObjRo(o: { a: readonly i8[] }): void { return; }`,
			`export function fGen<T>(o: { b: number, a: boolean }, x: T): T { return x; }`,
		}, "\n")
		clean := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/obj_norm.ts",
			Files: map[string]string{"/src/obj_norm.ts": v1},
		})
		if clean.Status != "ok" {
			t.Fatalf("expected clean obj_norm.ts ok, got %+v", clean)
		}
		want := map[string]string{
			"fObj":      "({a:bool;b:f64})=>void",
			"fDestruct": "(fn({a:i32})->void)=>void",
			"fObjRo":    "({a:ReadonlyArray<i8>})=>void",
			"fGen":      "<T>({a:bool;b:f64},T)=>T",
		}
		for k, w := range want {
			if got := clean.Signatures[k]; got != w {
				t.Fatalf("signature %q: expected %q, got %q", k, w, got)
			}
		}
		vBroken := strings.Join([]string{
			`export function fObj(o: { b: number, a: boolean }): void `,
			`export function fDestruct(cb: ({ a: x }: { a: i32 }) => void): void `,
			`export function fObjRo(o: { a: readonly i8[] }): void `,
			`export function fGen<T>(o: { b: number, a: boolean }, x: T): T { return x; }`,
		}, "\n")
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/obj_norm.ts",
			Files:          map[string]string{"/src/obj_norm.ts": vBroken},
			PrevSignatures: clean.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on object literal/destructured fn param: %+v", d)
			}
		}
	})

	// 3. Medium-3: `readonly [A, B]` tuple immutability preserved in HIR and hot-reload signatures
	t.Run("readonly_tuple_immutability_and_hot_reload_detection", func(t *testing.T) {
		v1 := `export function roTup(t: readonly [i32, f32]): readonly [i32, f32] { return t; }`
		v2 := `export function roTup(t: [i32, f32]): [i32, f32] { return t; }`
		clean1 := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/tup.ts",
			Files: map[string]string{"/src/tup.ts": v1},
		})
		if clean1.Status != "ok" || len(clean1.Diagnostics) != 0 {
			t.Fatalf("expected clean roTup ok, got %+v", clean1)
		}
		if got := clean1.Signatures["roTup"]; got != "(readonly [i32,f32])=>readonly [i32,f32]" {
			t.Fatalf("expected roTup signature '(readonly [i32,f32])=>readonly [i32,f32]', got %q", got)
		}
		// Clean -> broken must NOT warn
		broken := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/tup.ts",
			Files:          map[string]string{"/src/tup.ts": `export function roTup(t: readonly [i32, f32]): readonly [i32, f32] `},
			PrevSignatures: clean1.Signatures,
		})
		for _, d := range broken.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" {
				t.Fatalf("unexpected false hot-reload warning on readonly tuple under broken parse: %+v", d)
			}
		}
		// Removing `readonly` MUST warn!
		changed := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "diagnostics", File: "/src/tup.ts",
			Files:          map[string]string{"/src/tup.ts": v2},
			PrevSignatures: clean1.Signatures,
		})
		sawWarn := false
		for _, d := range changed.Diagnostics {
			if d.Code == "r09-hot-reload-signature-change" && strings.Contains(d.Message, "'roTup'") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected r09-hot-reload-signature-change when removing readonly from tuple, got %+v", changed.Diagnostics)
		}
		// Mutable tuple assignable to readonly tuple in HIR, and indexing/destructuring work cleanly
		okHir := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/ok_tup.ts",
			Files: []inputFile{{Path: "/src/ok_tup.ts", Content: `
export function useTup(t: readonly [i32, f32]): f32 {
  const [a, b] = t;
  return toF32(a) + b;
}
export function passMut(): f32 {
  const m: [i32, f32] = [1, 2.5 as f32];
  return useTup(m);
}`}},
		})
		if okHir.Status != "ok" {
			t.Fatalf("expected readonly tuple indexing/destructuring/assignment to compile cleanly, got %+v", okHir.Diagnostics)
		}
	})

	// 4. Medium-4: Reject non-escaping Span<T>/ReadSpan<T> in +, +=, console.*, and Number.*
	t.Run("span_escape_rejected_in_string_coercion_console_and_number", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
		}{
			{
				name: "string_plus_readspan",
				src:  `export function f(arr: i32[]): string { const rs = readSpan(arr, 0 as u32, 1 as u32); return "" + rs; }`,
			},
			{
				name: "readspan_plus_string",
				src:  `export function f(arr: i32[]): string { const rs = readSpan(arr, 0 as u32, 1 as u32); return rs + ""; }`,
			},
			{
				name: "string_pluseq_readspan",
				src:  `export function f(arr: i32[]): void { const rs = readSpan(arr, 0 as u32, 1 as u32); let s = ""; s += rs; }`,
			},
			{
				name: "console_log_readspan",
				src:  `export function f(arr: i32[]): void { const rs = readSpan(arr, 0 as u32, 1 as u32); console.log(rs); }`,
			},
			{
				name: "number_isnan_readspan",
				src:  `export function f(arr: i32[]): bool { const rs = readSpan(arr, 0 as u32, 1 as u32); return Number.isNaN(rs); }`,
			},
			{
				name: "console_log_mutspan",
				src:  `export function f(arr: i32[]): void { const ms = mutSpan(arr, 0 as u32, 1 as u32); console.log(ms); }`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
					RootFile: "/src/bad_sp.ts",
					Files:    []inputFile{{Path: "/src/bad_sp.ts", Content: tc.src}},
				})
				if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-span-escape") {
					t.Fatalf("expected r01-span-escape for %s, got status=%s diags=%+v", tc.name, resp.Status, resp.Diagnostics)
				}
			})
		}
	})

	// 5. Low-5: Optional `?` parameter marker preserved in hover, completion, and signatureHelp
	t.Run("lsp_optional_param_question_mark_in_hover_completion_and_sighelp", func(t *testing.T) {
		src := strings.Join([]string{
			`class Point { x: i8 = 1 as i8; }`,
			`export function fOpt(p?: Readonly<Point>): void { return; }`,
			`export const fnInferred = (x: i32, y?: bool) => x;`,
			`export function callSite(): void { fOpt( }`,
		}, "\n")
		hovOpt := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/opt_m.ts", Line: 1, Character: 17,
			Files: map[string]string{"/src/opt_m.ts": src},
		})
		if hovOpt.Hover == nil || !strings.Contains(hovOpt.Hover.Contents, "(p?: Readonly<Point>) => void") {
			t.Fatalf("expected hover on fOpt to preserve 'p?: Readonly<Point>', got %+v", hovOpt.Hover)
		}
		hovFn := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "hover", File: "/src/opt_m.ts", Line: 2, Character: 14,
			Files: map[string]string{"/src/opt_m.ts": src},
		})
		if hovFn.Hover == nil || !strings.Contains(hovFn.Hover.Contents, "(x: i32, y?: bool) => i32") {
			t.Fatalf("expected hover on fnInferred to preserve 'y?: bool', got %+v", hovFn.Hover)
		}
		sigHelp := handleTsfgLspRequest(context.Background(), &tsfgLspRequest{
			Action: "signatureHelp", File: "/src/opt_m.ts", Line: 3, Character: 40,
			Files: map[string]string{"/src/opt_m.ts": src},
		})
		if sigHelp.SignatureHelp == nil || len(sigHelp.SignatureHelp.Signatures) == 0 ||
			!strings.Contains(sigHelp.SignatureHelp.Signatures[0].Label, "p?: Readonly<Point>") {
			t.Fatalf("expected signatureHelp for fOpt( to preserve 'p?: Readonly<Point>', got %+v", sigHelp.SignatureHelp)
		}
	})

	// 6. Low-6: @gpu_kernel workgroupSize rejects chained distinct scalar `as` casts
	t.Run("gpu_kernel_workgroup_rejects_chained_distinct_as_casts", func(t *testing.T) {
		resp := compileTsfgHirV1(context.Background(), tsfgHirRequest{
			RootFile: "/src/bad_chain.ts",
			Files: []inputFile{{Path: "/src/bad_chain.ts", Content: `
@gpu_kernel({ workgroupSize: (64 as i32) as u8 })
export function k(out: StorageBuffer<f32>): void { out[0] = 1.0 as f32; }`}},
		})
		if resp.Status == "ok" || !hasDiagCode(resp.Diagnostics, "r01-d-scalar-type") {
			t.Fatalf("expected r01-d-scalar-type for chained distinct cast (64 as i32) as u8, got status=%s diags=%+v", resp.Status, resp.Diagnostics)
		}
	})
}
