// SPDX-License-Identifier: Apache-2.0
// LSP member/scope completion and readonly-receiver mutation filtering.
package lsp

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	tsfgtypes "github.com/microsoft/typescript-go/internal/tsfg/types"
)

var tsfgLspBuiltinCompletions = []CompletionItem{
	{Label: "i8", Kind: 25, Detail: "8-bit signed integer"},
	{Label: "i16", Kind: 25, Detail: "16-bit signed integer"},
	{Label: "i32", Kind: 25, Detail: "32-bit signed integer"},
	{Label: "i64", Kind: 25, Detail: "64-bit signed integer"},
	{Label: "u8", Kind: 25, Detail: "8-bit unsigned integer"},
	{Label: "u16", Kind: 25, Detail: "16-bit unsigned integer"},
	{Label: "u32", Kind: 25, Detail: "32-bit unsigned integer"},
	{Label: "u64", Kind: 25, Detail: "64-bit unsigned integer"},
	{Label: "isize", Kind: 25, Detail: "pointer-width signed integer"},
	{Label: "usize", Kind: 25, Detail: "pointer-width unsigned integer"},
	{Label: "f16", Kind: 25, Detail: "16-bit IEEE 754 binary16 float"},
	{Label: "f32", Kind: 25, Detail: "32-bit IEEE 754 binary32 float"},
	{Label: "f64", Kind: 25, Detail: "64-bit IEEE 754 binary64 float"},
	{Label: "bool", Kind: 25, Detail: "boolean"},
	{Label: "ReadSpan", Kind: 8, Detail: "ReadSpan<T> non-escaping readonly array borrow"},
	{Label: "Span", Kind: 8, Detail: "Span<T> non-escaping mutable array borrow"},
	{Label: "ReadScratchSpan", Kind: 8, Detail: "ReadScratchSpan<T> zero-GC non-escaping readonly scratch scalar view"},
	{Label: "ScratchSpan", Kind: 8, Detail: "ScratchSpan<T> zero-GC non-escaping mutable scratch scalar view"},
	{Label: "ScratchArena", Kind: 8, Detail: "ScratchArena LIFO stack/frame bump allocator handle"},
	{Label: "withScratch", Kind: 3, Detail: "withScratch<R>(body: (arena: ScratchArena) => R): R — zero-GC scoped scratch arena"},
	{Label: "Vec2f", Kind: 8, Detail: "Vec2f nominal 2-component f32 value-plane vector"},
	{Label: "Vec3f", Kind: 8, Detail: "Vec3f nominal 3-component f32 value-plane vector"},
	{Label: "Vec4f", Kind: 8, Detail: "Vec4f nominal 4-component f32 value-plane vector"},
	{Label: "Quatf", Kind: 8, Detail: "Quatf nominal unit quaternion (f32 x, y, z, w)"},
	{Label: "Mat4f", Kind: 8, Detail: "Mat4f nominal column-major 4x4 f32 matrix"},
	{Label: "vec2f", Kind: 3, Detail: "vec2f(x: f32, y: f32): Vec2f"},
	{Label: "vec3f", Kind: 3, Detail: "vec3f(x: f32, y: f32, z: f32): Vec3f"},
	{Label: "vec4f", Kind: 3, Detail: "vec4f(x: f32, y: f32, z: f32, w: f32): Vec4f"},
	{Label: "quatfIdentity", Kind: 3, Detail: "quatfIdentity(): Quatf"},
	{Label: "quatfFromAxisAngle", Kind: 3, Detail: "quatfFromAxisAngle(axis: Vec3f, angleRad: f32): Quatf"},
	{Label: "mat4fIdentity", Kind: 3, Detail: "mat4fIdentity(): Mat4f"},
	{Label: "mat4fPerspective", Kind: 3, Detail: "mat4fPerspective(fovYRad: f32, aspect: f32, near: f32, far: f32): Mat4f"},
	{Label: "mat4fTRS", Kind: 3, Detail: "mat4fTRS(translation: Vec3f, rotation: Quatf, scale: Vec3f): Mat4f"},
	{Label: "vecAdd", Kind: 3, Detail: "vecAdd<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V"},
	{Label: "vecSub", Kind: 3, Detail: "vecSub<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V"},
	{Label: "vecMul", Kind: 3, Detail: "vecMul<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V"},
	{Label: "vecScale", Kind: 3, Detail: "vecScale<V extends Vec2f | Vec3f | Vec4f>(v: V, s: f32): V"},
	{Label: "vecDot", Kind: 3, Detail: "vecDot<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): f32"},
	{Label: "vecCross", Kind: 3, Detail: "vecCross(a: Vec3f, b: Vec3f): Vec3f"},
	{Label: "vecLength", Kind: 3, Detail: "vecLength<V extends Vec2f | Vec3f | Vec4f>(v: V): f32"},
	{Label: "vecLengthSq", Kind: 3, Detail: "vecLengthSq<V extends Vec2f | Vec3f | Vec4f>(v: V): f32"},
	{Label: "vecNormalize", Kind: 3, Detail: "vecNormalize<V extends Vec2f | Vec3f | Vec4f>(v: V): V"},
	{Label: "vecLerp", Kind: 3, Detail: "vecLerp<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V, t: f32): V"},
	{Label: "vecClamp", Kind: 3, Detail: "vecClamp<V extends Vec2f | Vec3f | Vec4f>(v: V, min: V, max: V): V"},
	{Label: "quatMul", Kind: 3, Detail: "quatMul(a: Quatf, b: Quatf): Quatf"},
	{Label: "quatSlerp", Kind: 3, Detail: "quatSlerp(a: Quatf, b: Quatf, t: f32): Quatf"},
	{Label: "quatRotateVec3", Kind: 3, Detail: "quatRotateVec3(q: Quatf, v: Vec3f): Vec3f"},
	{Label: "mat4Mul", Kind: 3, Detail: "mat4Mul(a: Mat4f, b: Mat4f): Mat4f"},
	{Label: "mat4Transpose", Kind: 3, Detail: "mat4Transpose(m: Mat4f): Mat4f"},
	{Label: "mat4TransformVec4", Kind: 3, Detail: "mat4TransformVec4(m: Mat4f, v: Vec4f): Vec4f"},
	{Label: "ByteReader", Kind: 8, Detail: "ByteReader zero-GC non-escaping binary reader over ReadSpan<u8> | ReadScratchSpan<u8>"},
	{Label: "ByteWriter", Kind: 8, Detail: "ByteWriter zero-GC non-escaping binary writer over Span<u8> | ScratchSpan<u8>"},
	{Label: "ScratchByteWriter", Kind: 8, Detail: "ScratchByteWriter zero-GC non-escaping binary writer over ScratchSpan<u8>"},
	{Label: "byteReader", Kind: 3, Detail: "byteReader(view: ReadSpan<u8> | ReadScratchSpan<u8>): ByteReader"},
	{Label: "byteWriter", Kind: 3, Detail: "byteWriter(view: Span<u8> | ScratchSpan<u8>): ByteWriter"},
	{Label: "scratchByteWriter", Kind: 3, Detail: "scratchByteWriter(view: ScratchSpan<u8>): ScratchByteWriter"},
	{Label: "scratchWriteU8", Kind: 3, Detail: "scratchWriteU8(span: ScratchSpan<u8>, offset: u32, val: u8): u32"},
	{Label: "scratchWriteU16LE", Kind: 3, Detail: "scratchWriteU16LE(span: ScratchSpan<u8>, offset: u32, val: u16): u32"},
	{Label: "scratchWriteU32LE", Kind: 3, Detail: "scratchWriteU32LE(span: ScratchSpan<u8>, offset: u32, val: u32): u32"},
	{Label: "scratchWriteU64LE", Kind: 3, Detail: "scratchWriteU64LE(span: ScratchSpan<u8>, offset: u32, val: u64): u32"},
	{Label: "scratchWriteF32LE", Kind: 3, Detail: "scratchWriteF32LE(span: ScratchSpan<u8>, offset: u32, val: f32): u32"},
	{Label: "scratchWriteF64LE", Kind: 3, Detail: "scratchWriteF64LE(span: ScratchSpan<u8>, offset: u32, val: f64): u32"},
	{Label: "scratchWriteUtf8", Kind: 3, Detail: "scratchWriteUtf8(span: ScratchSpan<u8>, offset: u32, s: string): u32"},
	{Label: "StringView", Kind: 8, Detail: "StringView non-escaping UTF-8 slice"},
	{Label: "Query", Kind: 8, Detail: "Query<[Write<T>, Read<U>, With<V>, Without<W>, Changed<C>]> ECS archetype query"},
	{Label: "Read", Kind: 8, Detail: "Read<T> immutable ECS component access"},
	{Label: "Write", Kind: 8, Detail: "Write<T> exclusive mutable ECS component access"},
	{Label: "With", Kind: 8, Detail: "With<T> ECS archetype existence filter (not projected into QueryRow)"},
	{Label: "Without", Kind: 8, Detail: "Without<T> ECS archetype exclusion filter (not projected into QueryRow)"},
	{Label: "Changed", Kind: 8, Detail: "Changed<T> ECS dirty-tick chunk filter (not projected into QueryRow)"},
	{Label: "CommandBuffer", Kind: 8, Detail: "CommandBuffer non-escaping deferred structural ECS command handle"},
	{Label: "WorkgroupShared", Kind: 8, Detail: "WorkgroupShared<T> non-escaping @gpu_kernel workgroup shared array"},
	{Label: "declareWorkgroupShared", Kind: 3, Detail: "declareWorkgroupShared<T>(count: u32): WorkgroupShared<T>"},
	{Label: "gpuWorkgroupBarrier", Kind: 3, Detail: "gpuWorkgroupBarrier(): void — workgroup execution & memory barrier"},
	{Label: "gpuLocalInvocationIdX", Kind: 3, Detail: "gpuLocalInvocationIdX(): u32"},
	{Label: "gpuLocalInvocationIdY", Kind: 3, Detail: "gpuLocalInvocationIdY(): u32"},
	{Label: "gpuLocalInvocationIdZ", Kind: 3, Detail: "gpuLocalInvocationIdZ(): u32"},
	{Label: "gpuWorkgroupIdX", Kind: 3, Detail: "gpuWorkgroupIdX(): u32"},
	{Label: "gpuWorkgroupIdY", Kind: 3, Detail: "gpuWorkgroupIdY(): u32"},
	{Label: "gpuWorkgroupIdZ", Kind: 3, Detail: "gpuWorkgroupIdZ(): u32"},
	{Label: "gpuLocalInvocationIndex", Kind: 3, Detail: "gpuLocalInvocationIndex(): u32"},
	{Label: "gpuAtomicAdd", Kind: 3, Detail: "gpuAtomicAdd<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicSub", Kind: 3, Detail: "gpuAtomicSub<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicMin", Kind: 3, Detail: "gpuAtomicMin<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicMax", Kind: 3, Detail: "gpuAtomicMax<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicAnd", Kind: 3, Detail: "gpuAtomicAnd<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicOr", Kind: 3, Detail: "gpuAtomicOr<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicXor", Kind: 3, Detail: "gpuAtomicXor<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicExchange", Kind: 3, Detail: "gpuAtomicExchange<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T"},
	{Label: "gpuAtomicCompareExchange", Kind: 3, Detail: "gpuAtomicCompareExchange<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, expected: T, desired: T): T"},
	{Label: "Handle", Kind: 8, Detail: "Handle<T> generation-checked handle"},
	{Label: "@value", Kind: 14, Detail: "Value-semantics class decorator"},
	{Label: "@component", Kind: 14, Detail: "ECS SoA component decorator"},
	{Label: "@system", Kind: 14, Detail: "ECS parallel system decorator"},
	{Label: "@gpu_kernel", Kind: 14, Detail: "Vulkan 1.3 SPIR-V compute kernel decorator"},
	{Label: "@abi", Kind: 14, Detail: "Native C/Zig ABI boundary decorator"},
	{Label: "@no_alloc", Kind: 14, Detail: "Forbid heap allocations (direct & transitive)"},
	{Label: "@no_gc", Kind: 14, Detail: "Forbid heap allocations, GC write barriers, and throws"},
	{Label: "@no_host_io", Kind: 14, Detail: "Forbid console and host I/O calls (direct & transitive)"},
	{Label: "@must_use", Kind: 14, Detail: "Require callers to use return value (or void discard)"},
	{Label: "@interpreted", Kind: 14, Detail: "Force VM bytecode execution tier (@interpreted({ reason?, allowInHotLoop? }))"},
	{Label: "assertNever", Kind: 3, Detail: "Exhaustiveness check trapping unreachable branch"},
}

func lspCompletion(hir *tsfghir.Compiler, prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int) []CompletionItem {
	pos := lspOffsetFromLineChar(sf, line, character)
	text := sf.Text()
	// Check member completion right after '.' OR with partial identifier prefix after '.' (e.g. `p.val`)
	wordStart := pos
	for wordStart > 0 && tsfgtypes.IsIdentChar(text[wordStart-1]) {
		wordStart--
	}
	if wordStart > 0 && text[wordStart-1] == '#' {
		wordStart--
	}
	memberPrefix := text[wordStart:pos]
	dotPos := wordStart - 1
	for dotPos >= 0 && (text[dotPos] == ' ' || text[dotPos] == '\t') {
		dotPos--
	}
	if dotPos >= 0 && text[dotPos] == '.' {
		lhsEnd := dotPos - 1
		if lhsEnd >= 0 && text[lhsEnd] == '?' {
			lhsEnd--
		}
		for lhsEnd >= 0 && (text[lhsEnd] == ' ' || text[lhsEnd] == '\t') {
			lhsEnd--
		}
		lhsNode := findNodeStrictlyAtPosition(sf, lhsEnd)
		if lhsNode == nil {
			lhsNode = tsfghir.FindNodeAtPosition(sf, lhsEnd)
		}
		if lhsNode != nil && lhsNode.Parent != nil && lhsNode.Parent.Kind == ast.KindPropertyAccessExpression && lhsNode.Parent.AsPropertyAccessExpression().Name() == lhsNode {
			lhsNode = lhsNode.Parent
		}
		if lhsNode != nil {
			if lhsNode.Kind == ast.KindThisKeyword && tsfghir.IsDisallowedThisNode(lhsNode) {
				return nil
			}
			t := check.GetTypeAtLocation(lhsNode)
			if t != nil {
				t = check.GetNonNullableType(t)
				hirRecvType := tsfgtypes.RemoveNullishUnion(hir.LspInferExprType(sf, lhsNode))
				isReadonlyRecv := false
				isDeepReadonlyRecv := false
				roArmCount := 0
				deepRoArmCount := 0
				var roBaseTDs []*schema.TypeDecl
				for _, arm := range tsfgtypes.SplitUnionTopLevel(hirRecvType) {
					if baseID := hir.ReadonlyViewBase(arm); baseID != "" {
						isReadonlyRecv = true
						roArmCount++
						if strings.HasPrefix(arm, "ro:deep:") {
							deepRoArmCount++
						}
						if btd := hir.TypeByID(baseID); btd != nil {
							roBaseTDs = append(roBaseTDs, btd)
						}
					}
				}
				if roArmCount > 0 && roArmCount == deepRoArmCount {
					isDeepReadonlyRecv = true
				}
				if !isReadonlyRecv && t != nil {
					if alias := t.Alias(); alias != nil && alias.Symbol() != nil && (alias.Symbol().Name == "Readonly" || alias.Symbol().Name == "DeepReadonly") {
						isReadonlyRecv = true
						if alias.Symbol().Name == "DeepReadonly" {
							isDeepReadonlyRecv = true
						}
						if len(alias.TypeArguments()) == 1 && alias.TypeArguments()[0] != nil {
							if sym := check.GetNonNullableType(alias.TypeArguments()[0]).Symbol(); sym != nil && hir != nil {
								if btd := hir.TypeBySym(sym); btd != nil {
									roBaseTDs = append(roBaseTDs, btd)
								}
							}
						}
					}
				}
				if isReadonlyRecv && len(roBaseTDs) == 0 && hir != nil {
					for _, arm := range tsfgtypes.SplitUnionTopLevel(hirRecvType) {
						if btd := hir.TypeByID(arm); btd != nil && (btd.Kind == "struct_lit" || btd.Kind == "interface") {
							roBaseTDs = append(roBaseTDs, btd)
						}
					}
				}
				var mutAnalysis *tsfghir.ReadonlyMutAnalysis
				if isReadonlyRecv && hir != nil {
					mutAnalysis = hir.BuildReadonlyMutationAnalysisForLsp()
				}
				var items []CompletionItem
				for _, prop := range check.GetPropertiesOfType(t) {
					if prop.Name == "" || !utf8.ValidString(prop.Name) ||
						strings.HasPrefix(prop.Name, "__tsfg") ||
						strings.HasPrefix(prop.Name, "\xfe") ||
						strings.HasPrefix(prop.Name, "\xff") ||
						strings.HasPrefix(prop.Name, "@") ||
						strings.HasPrefix(prop.Name, "__@") {
						continue
					}
					if memberPrefix != "" && !strings.HasPrefix(prop.Name, memberPrefix) {
						continue
					}
					pDecl := prop.ValueDeclaration
					hasReadableDecl := false
					hasSetterDecl := false
					for _, d := range prop.Declarations {
						if d.Kind == ast.KindSetAccessor {
							hasSetterDecl = true
						} else {
							hasReadableDecl = true
						}
					}
					if isReadonlyRecv {
						// Exclude setter-only members on Readonly<T> / Query<[Read<T>]>
						if hasSetterDecl && !hasReadableDecl {
							continue
						}
						// Exclude this-mutating methods, mutating getters, and mutating arrow-function properties
						// using the exact shared HIR readonly mutation analysis (plus object-literal AST fallback).
						hasObjLitInit := lspResolveObjectLiteral(check, lhsNode, prop) != nil
						if mutAnalysis != nil {
							mutates := false
							for _, btd := range roBaseTDs {
								if mutAnalysis.FieldClosureMutatesOnBaseView(btd, prop.Name, isDeepReadonlyRecv) {
									mutates = true
									break
								}
								if (!hasObjLitInit || btd.Kind == "class") && mutAnalysis.MethodMutatesOnBaseView(btd, prop.Name, "", isDeepReadonlyRecv) {
									mutates = true
									break
								}
							}
							if mutates {
								continue
							}
						}
						if lspObjLitMemberMutatesThis(check, lhsNode, prop, prop.Name) {
							continue
						}
					}
					pt := check.GetTypeOfSymbolAtLocation(prop, lhsNode)
					kind := 5 // Field
					if len(check.GetSignaturesOfType(pt, checker.SignatureKindCall)) > 0 {
						kind = 2 // Method
					}
					if pDecl == nil || pDecl.Kind == ast.KindSetAccessor {
						for _, d := range prop.Declarations {
							if d.Kind == ast.KindGetAccessor || d.Kind == ast.KindPropertyDeclaration || d.Kind == ast.KindPropertySignature {
								pDecl = d
								break
							}
						}
						if pDecl == nil && len(prop.Declarations) > 0 {
							pDecl = prop.Declarations[0]
						}
					}
					items = append(items, CompletionItem{
						Label:  prop.Name,
						Kind:   kind,
						Detail: lspFormatMemberTypeWithReceiver(hir, check, lhsNode, pDecl, pt),
					})
				}
				seenMember := make(map[string]bool, len(items))
				for _, it := range items {
					seenMember[it.Label] = true
				}
				// Expose accessible ES `#private` members from enclosing classes on compatible instance/static receivers.
				isStaticRecv := len(check.GetConstructSignatures(t)) > 0
				for enc := lhsNode; enc != nil; enc = enc.Parent {
					if enc.Kind != ast.KindClassDeclaration && enc.Kind != ast.KindClassExpression {
						continue
					}
					var members *ast.NodeList
					if enc.Kind == ast.KindClassDeclaration {
						members = enc.AsClassDeclaration().Members
					} else {
						members = enc.AsClassExpression().Members
					}
					if members == nil {
						continue
					}
					clsSym := enc.Symbol()
					if clsSym == nil {
						continue
					}
					accessible := false
					if isStaticRecv {
						accessible = t.Symbol() == clsSym
					} else {
						instT := check.GetDeclaredTypeOfSymbol(clsSym)
						if instT != nil && t.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsNever) == 0 && (t == instT || t.Symbol() == clsSym || check.IsTypeAssignableTo(t, instT)) {
							accessible = true
						}
					}
					if !accessible {
						continue
					}
					for _, m := range members.Nodes {
						if m == nil || m.Name() == nil || m.Name().Kind != ast.KindPrivateIdentifier {
							continue
						}
						if schema.HasStaticModifier(m) != isStaticRecv {
							continue
						}
						pname := m.Name().Text()
						if seenMember[pname] {
							continue
						}
						if memberPrefix != "" && !strings.HasPrefix(pname, memberPrefix) {
							continue
						}
						if isReadonlyRecv {
							if m.Kind == ast.KindSetAccessor {
								continue
							}
							if mutAnalysis != nil {
								mKey := schema.ClassMemberKey(enc, pname)
								mutates := false
								for _, btd := range roBaseTDs {
									if mutAnalysis.FieldClosureMutatesOnBaseView(btd, mKey, isDeepReadonlyRecv) || mutAnalysis.MethodMutatesOnBaseView(btd, mKey, "", isDeepReadonlyRecv) {
										mutates = true
										break
									}
								}
								if mutates {
									continue
								}
							}
						}
						kind := 5
						if m.Kind == ast.KindMethodDeclaration {
							kind = 2
						}
						seenMember[pname] = true
						items = append(items, CompletionItem{
							Label:  pname,
							Kind:   kind,
							Detail: lspFormatDeclOrCheckerType(hir, check, m, check.GetTypeAtLocation(m)),
						})
					}
				}
				sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
				return items
			}
		}
	}

	// Identifier/scope completion across current file, workspace files, package .d.ts, and builtins.
	prefix := ""
	p := pos
	for p > 0 && tsfgtypes.IsIdentChar(text[p-1]) {
		p--
	}
	if p < pos {
		prefix = text[p:pos]
	}
	if p > 0 && text[p-1] == '@' {
		prefix = "@" + prefix
	}

	seen := map[string]bool{}
	var items []CompletionItem
	add := func(it CompletionItem) {
		if seen[it.Label] {
			return
		}
		if prefix != "" && !strings.HasPrefix(it.Label, prefix) {
			return
		}
		seen[it.Label] = true
		items = append(items, it)
	}

	// Collect lexically visible parameters, locals, catch bindings, loop vars, and nested declarations enclosing cursor.
	lspCollectEnclosingScopeCompletions(hir, check, sf, pos, p, add)

	for _, b := range tsfgLspBuiltinCompletions {
		add(b)
	}

	// Add symbols from all non-prelude program files (including workspace files and virtual .tpkg .d.ts files).
	for _, f := range prog.GetSourceFiles() {
		fn := f.FileName()
		if prelude.IsPath(fn) {
			continue
		}
		if f.Statements == nil {
			continue
		}
		for _, stmt := range f.Statements.Nodes {
			lspCollectDeclCompletions(hir, check, stmt, add)
		}
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}

func lspCollectBindingCompletions(hir *tsfghir.Compiler, check *checker.Checker, nameNode, declNode *ast.Node, add func(CompletionItem)) {
	if nameNode == nil {
		return
	}
	switch nameNode.Kind {
	case ast.KindIdentifier:
		detail := lspFormatDeclOrCheckerType(hir, check, declNode, check.GetTypeAtLocation(nameNode))
		if detail == "" {
			detail = "variable"
		}
		add(CompletionItem{Label: nameNode.Text(), Kind: 6, Detail: detail})
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		bp := nameNode.AsBindingPattern()
		if bp != nil && bp.Elements != nil {
			for _, el := range bp.Elements.Nodes {
				if el != nil && el.Kind == ast.KindBindingElement {
					be := el.AsBindingElement()
					lspCollectBindingCompletions(hir, check, be.Name(), el, add)
				}
			}
		}
	}
}

func lspCollectEnclosingScopeCompletions(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, pos, identStart int, add func(CompletionItem)) {
	if sf == nil {
		return
	}
	cur := tsfghir.FindNodeAtPosition(sf, pos)
	if (cur == nil || cur == sf.AsNode()) && identStart >= 0 && identStart < pos {
		cur = tsfghir.FindNodeAtPosition(sf, identStart)
	}
	if (cur == nil || cur == sf.AsNode()) && pos > 0 {
		cur = tsfghir.FindNodeAtPosition(sf, pos-1)
	}
	for ; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor, ast.KindArrowFunction, ast.KindFunctionExpression:
			var params []*ast.Node
			switch cur.Kind {
			case ast.KindFunctionDeclaration:
				if p := cur.AsFunctionDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindMethodDeclaration:
				if p := cur.AsMethodDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindConstructor:
				if p := cur.AsConstructorDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindSetAccessor:
				if p := cur.AsSetAccessorDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindArrowFunction:
				if p := cur.AsArrowFunction().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindFunctionExpression:
				fe := cur.AsFunctionExpression()
				if fe.Parameters != nil {
					params = fe.Parameters.Nodes
				}
				if fe.Name() != nil && fe.Name().Kind == ast.KindIdentifier {
					add(CompletionItem{Label: fe.Name().Text(), Kind: 3, Detail: "function " + fe.Name().Text()})
				}
			}
			for _, param := range schema.FilterThisParamNodes(params) {
				if param != nil && param.Kind == ast.KindParameter {
					pd := param.AsParameterDeclaration()
					lspCollectBindingCompletions(hir, check, pd.Name(), param, add)
				}
			}
		case ast.KindCatchClause:
			if vd := cur.AsCatchClause().VariableDeclaration; vd != nil {
				lspCollectBindingCompletions(hir, check, vd.AsVariableDeclaration().Name(), vd, add)
			}
		case ast.KindForStatement:
			if init := cur.AsForStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
				for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
					lspCollectBindingCompletions(hir, check, d.AsVariableDeclaration().Name(), d, add)
				}
			}
		case ast.KindForOfStatement, ast.KindForInStatement:
			if init := cur.AsForInOrOfStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
				for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
					lspCollectBindingCompletions(hir, check, d.AsVariableDeclaration().Name(), d, add)
				}
			}
		case ast.KindBlock, ast.KindCaseClause, ast.KindDefaultClause, ast.KindModuleBlock:
			var stmts []*ast.Node
			switch cur.Kind {
			case ast.KindBlock:
				if cur.AsBlock().Statements != nil {
					stmts = cur.AsBlock().Statements.Nodes
				}
			case ast.KindCaseClause, ast.KindDefaultClause:
				if cur.AsCaseOrDefaultClause().Statements != nil {
					stmts = cur.AsCaseOrDefaultClause().Statements.Nodes
				}
			case ast.KindModuleBlock:
				if cur.AsModuleBlock().Statements != nil {
					stmts = cur.AsModuleBlock().Statements.Nodes
				}
			}
			for _, stmt := range stmts {
				if stmt == nil {
					continue
				}
				if stmt.Kind == ast.KindFunctionDeclaration {
					lspCollectDeclCompletions(hir, check, stmt, add)
				} else if stmt.Pos() <= identStart {
					lspCollectDeclCompletions(hir, check, stmt, add)
				}
			}
		}
	}
}

func lspCollectDeclCompletions(hir *tsfghir.Compiler, check *checker.Checker, stmt *ast.Node, add func(CompletionItem)) {
	if stmt == nil {
		return
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		fd := stmt.AsFunctionDeclaration()
		if fd.Name() != nil {
			detail := lspFormatDeclOrCheckerType(hir, check, stmt, check.GetTypeAtLocation(stmt))
			if detail == "" {
				detail = "function " + fd.Name().Text()
			}
			add(CompletionItem{Label: fd.Name().Text(), Kind: 3, Detail: detail})
		}
	case ast.KindClassDeclaration:
		cd := stmt.AsClassDeclaration()
		if cd.Name() != nil {
			add(CompletionItem{Label: cd.Name().Text(), Kind: 7, Detail: "class " + cd.Name().Text()})
		}
	case ast.KindInterfaceDeclaration:
		id := stmt.AsInterfaceDeclaration()
		if id.Name() != nil {
			add(CompletionItem{Label: id.Name().Text(), Kind: 8, Detail: "interface " + id.Name().Text()})
		}
	case ast.KindEnumDeclaration:
		ed := stmt.AsEnumDeclaration()
		if ed.Name() != nil {
			add(CompletionItem{Label: ed.Name().Text(), Kind: 13, Detail: "enum " + ed.Name().Text()})
		}
	case ast.KindTypeAliasDeclaration:
		td := stmt.AsTypeAliasDeclaration()
		if td.Name() != nil {
			add(CompletionItem{Label: td.Name().Text(), Kind: 25, Detail: "type " + td.Name().Text()})
		}
	case ast.KindModuleDeclaration:
		md := stmt.AsModuleDeclaration()
		if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
			add(CompletionItem{Label: md.Name().Text(), Kind: 9, Detail: "namespace " + md.Name().Text()})
		}
	case ast.KindVariableStatement:
		vs := stmt.AsVariableStatement()
		if vs.DeclarationList != nil {
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				lspCollectBindingCompletions(hir, check, vd.Name(), d, add)
			}
		}
	}
}

func lspResolveObjectLiteral(check *checker.Checker, lhsNode *ast.Node, propSym *ast.Symbol) *ast.Node {
	if check == nil {
		return nil
	}
	if propSym != nil {
		for _, d := range propSym.Declarations {
			if d != nil && d.Parent != nil && d.Parent.Kind == ast.KindObjectLiteralExpression {
				return d.Parent
			}
		}
	}
	cur := lhsNode
	for cur != nil {
		if cur.Kind == ast.KindParenthesizedExpression {
			cur = cur.AsParenthesizedExpression().Expression
			continue
		}
		if cur.Kind == ast.KindAsExpression {
			cur = cur.AsAsExpression().Expression
			continue
		}
		if cur.Kind == ast.KindObjectLiteralExpression {
			return cur
		}
		if cur.Kind == ast.KindIdentifier {
			if sym := resolveCanonicalSymbol(check, cur); sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindVariableDeclaration {
				init := sym.ValueDeclaration.AsVariableDeclaration().Initializer
				if init != nil && init != cur {
					cur = init
					continue
				}
			}
		}
		break
	}
	return nil
}

func lspObjLitMemberMutatesThis(check *checker.Checker, lhsNode *ast.Node, propSym *ast.Symbol, propName string) bool {
	if check == nil || propName == "" {
		return false
	}
	objLit := lspResolveObjectLiteral(check, lhsNode, propSym)
	if objLit == nil || objLit.AsObjectLiteralExpression().Properties == nil {
		return false
	}
	memberBodies := map[string]*ast.Node{}
	getterNames := map[string]bool{}
	for _, p := range objLit.AsObjectLiteralExpression().Properties.Nodes {
		switch p.Kind {
		case ast.KindMethodDeclaration:
			md := p.AsMethodDeclaration()
			if pn, ok := schema.SafePropNameText(md.Name()); ok && md.Body != nil {
				memberBodies[pn] = md.Body
			}
		case ast.KindGetAccessor:
			ga := p.AsGetAccessorDeclaration()
			if pn, ok := schema.SafePropNameText(ga.Name()); ok && ga.Body != nil {
				memberBodies[pn] = ga.Body
				getterNames[pn] = true
			}
		case ast.KindPropertyAssignment:
			pa := p.AsPropertyAssignment()
			if pn, ok := schema.SafePropNameText(pa.Name()); ok && pa.Initializer != nil {
				if pa.Initializer.Kind == ast.KindArrowFunction {
					memberBodies[pn] = pa.Initializer.AsArrowFunction().Body
				} else if pa.Initializer.Kind == ast.KindFunctionExpression {
					memberBodies[pn] = pa.Initializer.AsFunctionExpression().Body
				}
			}
		}
	}
	isMutatorMethodName := func(name string) bool {
		switch name {
		case "push", "pop", "shift", "unshift", "splice", "reverse", "sort", "fill", "copyWithin", "set", "add", "delete", "clear":
			return true
		}
		return false
	}
	outerAliases := map[string]bool{}
	outerContainers := map[string]bool{}
	if objLit.Parent != nil {
		switch objLit.Parent.Kind {
		case ast.KindVariableDeclaration:
			if vn := objLit.Parent.AsVariableDeclaration().Name(); vn != nil && vn.Kind == ast.KindIdentifier {
				outerAliases[vn.Text()] = true
			}
		case ast.KindBinaryExpression:
			be := objLit.Parent.AsBinaryExpression()
			if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken && be.Right == objLit {
				if be.Left.Kind == ast.KindIdentifier {
					outerAliases[be.Left.Text()] = true
				} else if be.Left.Kind == ast.KindPropertyAccessExpression {
					if root := be.Left.AsPropertyAccessExpression().Expression; root != nil && root.Kind == ast.KindIdentifier {
						outerContainers[root.Text()] = true
					}
				}
			}
		}
		// Find enclosing function/source block to propagate aliases (`const p = o; p = o;`) into `outerAliases`.
		var scopeRoot *ast.Node
		for p := objLit.Parent; p != nil; p = p.Parent {
			switch p.Kind {
			case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindConstructor, ast.KindSourceFile:
				scopeRoot = p
			}
			if scopeRoot != nil {
				break
			}
		}
		if scopeRoot != nil && len(outerAliases) > 0 {
			for pass := 0; pass < 4; pass++ {
				changed := false
				var scan func(n *ast.Node) bool
				scan = func(n *ast.Node) bool {
					if n == nil {
						return false
					}
					switch n.Kind {
					case ast.KindVariableDeclaration:
						vd := n.AsVariableDeclaration()
						if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier && vd.Initializer != nil && vd.Initializer.Kind == ast.KindIdentifier {
							if outerAliases[vd.Initializer.Text()] && !outerAliases[vd.Name().Text()] {
								outerAliases[vd.Name().Text()] = true
								changed = true
							}
						}
					case ast.KindBinaryExpression:
						be := n.AsBinaryExpression()
						if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken && be.Left != nil && be.Right != nil {
							if be.Left.Kind == ast.KindIdentifier && be.Right.Kind == ast.KindIdentifier {
								if outerAliases[be.Right.Text()] && !outerAliases[be.Left.Text()] {
									outerAliases[be.Left.Text()] = true
									changed = true
								}
							}
						}
					}
					n.ForEachChild(scan)
					return false
				}
				scopeRoot.ForEachChild(scan)
				if !changed {
					break
				}
			}
		}
	}
	var memberMutates func(name string, visited map[string]bool) bool
	memberMutates = func(name string, visited map[string]bool) bool {
		if visited[name] {
			return false
		}
		body := memberBodies[name]
		if body == nil {
			return false
		}
		visited[name] = true
		thisAliases := map[string]bool{}
		for a := range outerAliases {
			thisAliases[a] = true
		}
		thisFieldAliases := map[string]bool{}
		thisContainers := map[string]bool{}
		for c := range outerContainers {
			thisContainers[c] = true
		}
		thisFieldContainers := map[string]bool{}
		var holdsThis func(n *ast.Node) bool
		var holdsThisField func(n *ast.Node) bool
		var isDirectThis func(n *ast.Node) bool
		isDirectThis = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindThisKeyword:
				return true
			case ast.KindIdentifier:
				return thisAliases[n.Text()]
			case ast.KindParenthesizedExpression:
				return isDirectThis(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return isDirectThis(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return isDirectThis(n.AsNonNullExpression().Expression)
			case ast.KindPropertyAccessExpression:
				return holdsThis(n.AsPropertyAccessExpression().Expression)
			case ast.KindElementAccessExpression:
				return holdsThis(n.AsElementAccessExpression().Expression)
			}
			return false
		}
		var isThisRooted func(n *ast.Node) bool
		isThisRooted = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			if isDirectThis(n) {
				return true
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisFieldAliases[n.Text()]
			case ast.KindParenthesizedExpression:
				return isThisRooted(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return isThisRooted(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return isThisRooted(n.AsNonNullExpression().Expression)
			case ast.KindPropertyAccessExpression:
				expr := n.AsPropertyAccessExpression().Expression
				return isThisRooted(expr) || holdsThis(expr) || holdsThisField(expr)
			case ast.KindElementAccessExpression:
				expr := n.AsElementAccessExpression().Expression
				return isThisRooted(expr) || holdsThis(expr) || holdsThisField(expr)
			}
			return false
		}
		holdsThis = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisContainers[n.Text()]
			case ast.KindParenthesizedExpression:
				return holdsThis(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return holdsThis(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return holdsThis(n.AsNonNullExpression().Expression)
			case ast.KindArrayLiteralExpression:
				ale := n.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						if isDirectThis(el) || holdsThis(el) {
							return true
						}
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := n.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							val := pr.AsPropertyAssignment().Initializer
							if isDirectThis(val) || holdsThis(val) {
								return true
							}
						case ast.KindShorthandPropertyAssignment:
							if name := pr.AsShorthandPropertyAssignment().Name(); isDirectThis(name) || holdsThis(name) {
								return true
							}
						case ast.KindSpreadAssignment:
							val := pr.AsSpreadAssignment().Expression
							if isDirectThis(val) || holdsThis(val) {
								return true
							}
						}
					}
				}
			}
			return false
		}
		holdsThisField = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisFieldContainers[n.Text()] || thisContainers[n.Text()]
			case ast.KindParenthesizedExpression:
				return holdsThisField(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return holdsThisField(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return holdsThisField(n.AsNonNullExpression().Expression)
			case ast.KindArrayLiteralExpression:
				ale := n.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						if isThisRooted(el) || holdsThis(el) || holdsThisField(el) {
							return true
						}
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := n.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							val := pr.AsPropertyAssignment().Initializer
							if isThisRooted(val) || holdsThis(val) || holdsThisField(val) {
								return true
							}
						case ast.KindShorthandPropertyAssignment:
							if name := pr.AsShorthandPropertyAssignment().Name(); isThisRooted(name) || holdsThis(name) || holdsThisField(name) {
								return true
							}
						case ast.KindSpreadAssignment:
							val := pr.AsSpreadAssignment().Expression
							if isThisRooted(val) || holdsThis(val) || holdsThisField(val) {
								return true
							}
						}
					}
				}
			}
			return false
		}
		var bindTarget func(pat *ast.Node, directThis, containerOfThis, fieldOfThis, fieldContainerOfThis bool)
		bindTarget = func(pat *ast.Node, directThis, containerOfThis, fieldOfThis, fieldContainerOfThis bool) {
			if pat == nil {
				return
			}
			for pat.Kind == ast.KindParenthesizedExpression {
				pat = pat.AsParenthesizedExpression().Expression
				if pat == nil {
					return
				}
			}
			switch pat.Kind {
			case ast.KindIdentifier:
				name := pat.Text()
				if directThis {
					thisAliases[name] = true
				}
				if containerOfThis {
					thisContainers[name] = true
				}
				if fieldOfThis {
					thisFieldAliases[name] = true
				}
				if fieldContainerOfThis {
					thisFieldContainers[name] = true
				}
			case ast.KindObjectBindingPattern:
				obp := pat.AsBindingPattern()
				if obp.Elements != nil {
					for _, el := range obp.Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							be := el.AsBindingElement()
							bindTarget(be.Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			case ast.KindArrayBindingPattern:
				abp := pat.AsBindingPattern()
				if abp.Elements != nil {
					for _, el := range abp.Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							be := el.AsBindingElement()
							bindTarget(be.Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			case ast.KindArrayLiteralExpression:
				ale := pat.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						bindTarget(el, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := pat.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							bindTarget(pr.AsPropertyAssignment().Initializer, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						case ast.KindShorthandPropertyAssignment:
							bindTarget(pr.AsShorthandPropertyAssignment().Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						case ast.KindSpreadAssignment:
							bindTarget(pr.AsSpreadAssignment().Expression, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			}
		}
		mutates := false
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil || mutates {
				return true
			}
			switch n.Kind {
			case ast.KindVariableDeclaration:
				vd := n.AsVariableDeclaration()
				if vd.Name() != nil && vd.Initializer != nil {
					bindTarget(vd.Name(), isDirectThis(vd.Initializer), holdsThis(vd.Initializer), isThisRooted(vd.Initializer), holdsThisField(vd.Initializer))
				}
			case ast.KindForOfStatement:
				fos := n.AsForInOrOfStatement()
				if fos.Initializer != nil && fos.Expression != nil {
					ht := holdsThis(fos.Expression)
					hf := holdsThisField(fos.Expression)
					rt := isThisRooted(fos.Expression)
					var target *ast.Node
					if fos.Initializer.Kind == ast.KindVariableDeclarationList {
						vdl := fos.Initializer.AsVariableDeclarationList()
						if vdl.Declarations != nil && len(vdl.Declarations.Nodes) > 0 {
							target = vdl.Declarations.Nodes[0].AsVariableDeclaration().Name()
						}
					} else {
						target = fos.Initializer
					}
					if target != nil {
						bindTarget(target, ht, ht, rt || ht || hf, ht || hf)
					}
				}
			case ast.KindBinaryExpression:
				be := n.AsBinaryExpression()
				if ast.IsAssignmentOperator(be.OperatorToken.Kind) {
					if isThisRooted(be.Left) {
						mutates = true
						return true
					}
					if be.Left != nil && be.Right != nil {
						bindTarget(be.Left, isDirectThis(be.Right), holdsThis(be.Right), isThisRooted(be.Right), holdsThisField(be.Right))
					}
				}
			case ast.KindPrefixUnaryExpression:
				pe := n.AsPrefixUnaryExpression()
				if (pe.Operator == ast.KindPlusPlusToken || pe.Operator == ast.KindMinusMinusToken) && isThisRooted(pe.Operand) {
					mutates = true
					return true
				}
			case ast.KindPostfixUnaryExpression:
				pe := n.AsPostfixUnaryExpression()
				if (pe.Operator == ast.KindPlusPlusToken || pe.Operator == ast.KindMinusMinusToken) && isThisRooted(pe.Operand) {
					mutates = true
					return true
				}
			case ast.KindPropertyAccessExpression:
				pa := n.AsPropertyAccessExpression()
				if isDirectThis(pa.Expression) && pa.Name() != nil {
					if gName := pa.Name().Text(); getterNames[gName] && memberMutates(gName, visited) {
						mutates = true
						return true
					}
				}
			case ast.KindCallExpression:
				ce := n.AsCallExpression()
				if ce.Expression != nil {
					if ce.Expression.Kind == ast.KindIdentifier && ce.Expression.Text() == "mutSpan" && ce.Arguments != nil && len(ce.Arguments.Nodes) > 0 {
						if isThisRooted(ce.Arguments.Nodes[0]) {
							mutates = true
							return true
						}
					}
					if ce.Expression.Kind == ast.KindPropertyAccessExpression {
						pa := ce.Expression.AsPropertyAccessExpression()
						if pa.Name() != nil {
							calleeName := pa.Name().Text()
							if isDirectThis(pa.Expression) && memberBodies[calleeName] != nil && memberMutates(calleeName, visited) {
								mutates = true
								return true
							}
							if isThisRooted(pa.Expression) && isMutatorMethodName(calleeName) {
								mutates = true
								return true
							}
							if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 && (holdsThis(pa.Expression) || holdsThisField(pa.Expression) || isThisRooted(pa.Expression)) {
								switch calleeName {
								case "forEach", "map", "filter", "find", "findIndex", "some", "every", "flatMap", "reduce", "reduceRight", "sort":
									cb := ce.Arguments.Nodes[0]
									for cb != nil && cb.Kind == ast.KindParenthesizedExpression {
										cb = cb.AsParenthesizedExpression().Expression
									}
									var cbParams []*ast.Node
									if cb != nil && cb.Kind == ast.KindArrowFunction {
										cbParams = schema.RuntimeParamNodes(cb.AsArrowFunction().Parameters)
									} else if cb != nil && cb.Kind == ast.KindFunctionExpression {
										cbParams = schema.RuntimeParamNodes(cb.AsFunctionExpression().Parameters)
									}
									ht := holdsThis(pa.Expression)
									hf := holdsThisField(pa.Expression)
									rt := isThisRooted(pa.Expression)
									for pi, p := range cbParams {
										if (calleeName == "reduce" || calleeName == "reduceRight") && pi == 0 && len(ce.Arguments.Nodes) >= 2 {
											continue
										}
										if calleeName == "reduce" || calleeName == "reduceRight" {
											if pi <= 1 {
												bindTarget(p.AsParameterDeclaration().Name(), ht, ht, rt || ht || hf, ht || hf)
											} else if pi == 3 {
												// 4th arg to reduce/reduceRight is the container itself (`arr`).
												bindTarget(p.AsParameterDeclaration().Name(), false, ht, rt || ht || hf, ht || hf)
											}
										} else {
											if pi <= 1 {
												bindTarget(p.AsParameterDeclaration().Name(), ht, ht, rt || ht || hf, ht || hf)
											} else if pi == 2 {
												// 3rd arg to forEach/map/filter/find/some/every/flatMap is the container itself (`arr`/`map`/`set`).
												bindTarget(p.AsParameterDeclaration().Name(), false, ht, rt || ht || hf, ht || hf)
											}
										}
									}
								}
							}
						}
					}
					if ce.Arguments != nil && !(ce.Expression.Kind == ast.KindIdentifier && ce.Expression.Text() == "readSpan") {
						for _, a := range ce.Arguments.Nodes {
							if isDirectThis(a) || holdsThis(a) {
								mutates = true
								return true
							}
							if isThisRooted(a) || holdsThisField(a) {
								at := check.GetTypeAtLocation(a)
								_, isSc := check.TSFGScalarBrand(at)
								if at == nil || (!isSc && at.Flags()&(checker.TypeFlagsNumberLike|checker.TypeFlagsStringLike|checker.TypeFlagsBooleanLike|checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull) == 0) {
									mutates = true
									return true
								}
							}
						}
					}
				}
			case ast.KindReturnStatement:
				if rs := n.AsReturnStatement(); rs.Expression != nil {
					a := rs.Expression
					if isDirectThis(a) || holdsThis(a) {
						mutates = true
						return true
					}
					if isThisRooted(a) || holdsThisField(a) {
						at := check.GetTypeAtLocation(a)
						_, isSc := check.TSFGScalarBrand(at)
						if at == nil || (!isSc && at.Flags()&(checker.TypeFlagsNumberLike|checker.TypeFlagsStringLike|checker.TypeFlagsBooleanLike|checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull) == 0) {
							mutates = true
							return true
						}
					}
				}
			}
			n.ForEachChild(walk)
			return mutates
		}
		for pass := 0; pass < 64 && !mutates; pass++ {
			prevCount := len(thisAliases) + len(thisContainers) + len(thisFieldAliases) + len(thisFieldContainers)
			walk(body)
			curCount := len(thisAliases) + len(thisContainers) + len(thisFieldAliases) + len(thisFieldContainers)
			if curCount == prevCount {
				break
			}
		}
		return mutates
	}
	return memberMutates(propName, map[string]bool{})
}
