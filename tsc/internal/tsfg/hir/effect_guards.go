// SPDX-License-Identifier: Apache-2.0
// Static call-graph effect guards (@no_alloc, @no_gc, @no_host_io), @must_use checking, and LSP effect summaries.
package hir

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const (
	effectHeapAlloc = "heap_alloc"
	effectGcTouch   = "gc_touch"
	effectHostIO    = "host_io"
)

type directEffectHit struct {
	tag    string // "heap_alloc" | "gc_touch" | "host_io"
	reason string // e.g. "string_concat", "new_object", "alloc_env", "obj_set_ref", "console.warn"
	span   schema.Span
}

func isFunctionGuardMarker(name string) bool {
	switch name {
	case "no_alloc", "no_gc", "no_host_io", "must_use":
		return true
	}
	return false
}

func hasFunctionMarker(hf *schema.Function, marker string) bool {
	return hf != nil && slices.Contains(hf.Markers, marker)
}

func isMapOrSetType(ty string) bool {
	if ty == "" {
		return false
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
		clean := strings.TrimPrefix(strings.TrimPrefix(arm, "ro:deep:"), "ro:")
		if strings.HasPrefix(clean, "Map<") || strings.HasPrefix(clean, "ReadonlyMap<") ||
			strings.HasPrefix(clean, "Set<") || strings.HasPrefix(clean, "ReadonlySet<") {
			return true
		}
	}
	return false
}

// canonicalValueStructID returns the underlying @value/@component TypeDecl ID for ty, or "".
func (c *hirCompiler) canonicalValueStructID(ty string) string {
	if ty == "" {
		return ""
	}
	if base := c.readonlyViewBase[ty]; base != "" && base != ty {
		return c.canonicalValueStructID(base)
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:")
	if prelude.IsVecMathType(clean) {
		return clean
	}
	if td := c.typeByID[clean]; td != nil {
		if td.Kind == "value" || td.Kind == "component" {
			return td.ID
		}
		return ""
	}
	if base := c.readonlyViewBase[clean]; base != "" && base != clean {
		return c.canonicalValueStructID(base)
	}
	return ""
}

// isValueStructType reports whether ty is a non-primitive @value or @component struct type.
func (c *hirCompiler) isValueStructType(ty string) bool {
	return c.canonicalValueStructID(ty) != ""
}

// requiresValueBox reports whether passing, returning, casting, or storing a
// @value/@component struct expression of type srcTy into a target of type
// targetTy requires heap boxing (value_box).
func (c *hirCompiler) requiresValueBox(srcTy, targetTy string) bool {
	srcID := c.canonicalValueStructID(srcTy)
	if srcID == "" {
		return false
	}
	if targetTy == "" || targetTy == "void" || targetTy == "never" {
		return false
	}
	if dstID := c.canonicalValueStructID(targetTy); dstID != "" {
		return dstID != srcID
	}
	if c.isManagedHeapRefType(targetTy) {
		return true
	}
	parts := types.SplitUnionTopLevel(targetTy)
	if len(parts) > 1 {
		for _, p := range parts {
			if c.canonicalValueStructID(p) != srcID {
				return true
			}
		}
	}
	return false
}

// isManagedHeapRefType reports whether a value of type ty may hold a GC-managed heap reference.
func (c *hirCompiler) isManagedHeapRefType(ty string) bool {
	if ty == "" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" ||
		ty == "bool" || ty == "boolean" || ty == "StringView" || ty == "ScratchArena" || ty == "ScratchMarkGuard" || ty == "ProfilerZoneGuard" || ty == "CommandBuffer" ||
		ty == "SpatialGrid2D" || ty == "SpatialGrid3D" || ty == "StaticBVH" ||
		ty == "YieldWait" || ty == "ChildOf" || ty == "PrefabOf" ||
		prelude.ScalarTypes[ty] || prelude.IsVecMathType(ty) || prelude.IsByteViewType(ty) ||
		prelude.IsFixedPointType(ty) || prelude.IsVecFxType(ty) || prelude.IsPrngType(ty) {
		return false
	}
	if base := c.readonlyViewBase[ty]; base != "" && base != ty {
		return c.isManagedHeapRefType(base)
	}
	parts := types.SplitUnionTopLevel(ty)
	if len(parts) > 1 {
		for _, p := range parts {
			if c.isManagedHeapRefType(p) {
				return true
			}
		}
		return false
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:")
	if clean == "string" || clean == "unknown" {
		return true
	}
	if strings.HasPrefix(clean, "Span<") || strings.HasPrefix(clean, "ReadSpan<") ||
		strings.HasPrefix(clean, "ScratchSpan<") || strings.HasPrefix(clean, "ReadScratchSpan<") ||
		strings.HasPrefix(clean, "Handle<") || strings.HasPrefix(clean, "Query<") ||
		strings.HasPrefix(clean, "StorageBuffer<") || strings.HasPrefix(clean, "StorageReadBuffer<") ||
		strings.HasPrefix(clean, "UniformBuffer<") || strings.HasPrefix(clean, "WorkgroupShared<") ||
		strings.HasPrefix(clean, "BindlessBuffers<") || strings.HasPrefix(clean, "BindlessTextures2D<") ||
		strings.HasPrefix(clean, "PushConstants<") || strings.HasPrefix(clean, "GpuTexture2D<") ||
		clean == "IndirectDispatchArgs" ||
		strings.HasPrefix(clean, "Pair<") || strings.HasPrefix(clean, "Lookup<") ||
		strings.HasPrefix(clean, "Accumulate<") ||
		strings.HasPrefix(clean, "EventReader<") || strings.HasPrefix(clean, "EventWriter<") ||
		strings.HasPrefix(clean, "Res<") || strings.HasPrefix(clean, "ResMut<") {
		return false
	}
	if el, _, ok := types.ParseTwoGenericArgs(clean, "FixedArray"); ok {
		return c.isManagedHeapRefType(el)
	}
	if el, _, ok := types.ParseTwoGenericArgs(clean, "SmallVec"); ok {
		return c.isManagedHeapRefType(el)
	}
	if k, v, _, ok := types.ParseThreeGenericArgs(clean, "FixedMap"); ok {
		return c.isManagedHeapRefType(k) || c.isManagedHeapRefType(v)
	}
	if k, _, ok := types.ParseTwoGenericArgs(clean, "FixedSet"); ok {
		return c.isManagedHeapRefType(k)
	}
	if _, ok := types.ParseGenericArg(clean, "BitSet"); ok {
		return false
	}
	if y, r, ok := types.ParseTwoGenericArgs(clean, "CoroStep"); ok {
		return c.isManagedHeapRefType(y) || c.isManagedHeapRefType(r)
	}
	if strings.HasPrefix(clean, "Array<") || strings.HasPrefix(clean, "ReadonlyArray<") ||
		strings.HasPrefix(clean, "Map<") || strings.HasPrefix(clean, "ReadonlyMap<") ||
		strings.HasPrefix(clean, "Set<") || strings.HasPrefix(clean, "ReadonlySet<") ||
		strings.HasPrefix(clean, "[") {
		return true
	}
	if _, _, ok := types.ParseFnSigType(clean); ok {
		return true
	}
	if base := c.readonlyViewBase[clean]; base != "" && base != clean {
		clean = base
	}
	if td := c.typeByID[clean]; td != nil {
		return td.Kind != "value" && td.Kind != "component" && td.Kind != "tagged_union"
	}
	return !c.isValuePlaneType(clean)
}

func (c *hirCompiler) resolveFieldTypesOnReceiver(recvType, fieldName string) []string {
	if recvType == "" || fieldName == "" {
		return nil
	}
	var out []string
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		clean := arm
		if base := c.readonlyViewBase[clean]; base != "" && base != clean {
			clean = base
		}
		clean = strings.TrimPrefix(strings.TrimPrefix(clean, "ro:deep:"), "ro:")
		if base := c.readonlyViewBase[clean]; base != "" && base != clean {
			clean = base
		}
		foundField := false
		for td := c.typeByID[clean]; td != nil; {
			for _, f := range td.Fields {
				if f.Name == fieldName {
					out = append(out, f.Type)
					foundField = true
					break
				}
			}
			if foundField {
				break
			}
			if setter := c.findMethod(td, fieldName, "setter"); setter != nil {
				if ps, _ := c.resolveMethodSlotSig(*setter); len(ps) > 0 && ps[0] != "" {
					out = append(out, ps[0])
					foundField = true
					break
				}
			}
			if td.BaseClass == "" {
				break
			}
			td = c.typeByID[td.BaseClass]
		}
	}
	return out
}

func (c *hirCompiler) resolveContainerElemTypes(recvType string, idxExpr *schema.Expr) []string {
	if recvType == "" {
		return nil
	}
	constIdx := -1
	hasConstIdx := false
	for idxExpr != nil && idxExpr.Kind == "cast" {
		idxExpr = idxExpr.Left
	}
	if idxExpr != nil && idxExpr.Kind == "int_lit" {
		if n, err := strconv.Atoi(idxExpr.IntVal); err == nil {
			constIdx = n
			hasConstIdx = true
		}
	}
	var out []string
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		clean := arm
		if base := c.readonlyViewBase[clean]; base != "" && base != clean {
			clean = base
		}
		clean = strings.TrimPrefix(strings.TrimPrefix(clean, "ro:deep:"), "ro:")
		if el, ok := types.ParseGenericArg(clean, "Array"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "ReadonlyArray"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "Span"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "ReadSpan"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "ScratchSpan"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "ReadScratchSpan"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "WorkgroupShared"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "StorageBuffer"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "StorageReadBuffer"); ok {
			out = append(out, el)
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "BindlessBuffers"); ok {
			out = append(out, "StorageBuffer<"+el+">")
			continue
		}
		if el, ok := types.ParseGenericArg(clean, "BindlessTextures2D"); ok {
			out = append(out, "GpuTexture2D<"+el+">")
			continue
		}
		if tup := types.ParseTupleTypes(clean); len(tup) > 0 {
			if hasConstIdx && constIdx >= 0 && constIdx < len(tup) {
				out = append(out, tup[constIdx])
			} else {
				out = append(out, tup...)
			}
		}
	}
	return out
}

func (c *hirCompiler) buildExternParamTypes() map[string][]string {
	out := map[string][]string{}
	for _, ambDecl := range c.ambientFuncDecls {
		if ambDecl == nil || ambDecl.Kind != ast.KindFunctionDeclaration {
			continue
		}
		fd := ambDecl.AsFunctionDeclaration()
		if fd.Name() == nil || (fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0) {
			continue
		}
		ambSF := ast.GetSourceFileOfNode(ambDecl)
		if ambSF == nil {
			continue
		}
		name := fd.Name().Text()
		if ns := qualifiedDeclPrefix(ambDecl); ns != "" {
			name = ns + "." + name
		}
		ambID := fmt.Sprintf("extern:%s:%s", ambSF.FileName(), name)
		var pTypes []string
		for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
			pd := p.AsParameterDeclaration()
			pt := ""
			if pd.Type != nil {
				pt = c.resolveTypeNode(pd.Type, nil, 0)
			}
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = types.AddUndefinedUnion(pt)
			}
			pTypes = append(pTypes, pt)
		}
		out[ambID] = pTypes
	}
	for _, td := range c.types {
		if td == nil {
			continue
		}
		for _, m := range td.Methods {
			if strings.HasPrefix(m.FunctionID, "extern:") && len(m.ParamTypes) > 0 {
				if _, exists := out[m.FunctionID]; !exists {
					out[m.FunctionID] = m.ParamTypes
				}
			}
		}
	}
	return out
}

func (c *hirCompiler) resolveCallParamTypeLists(e *schema.Expr, externParams map[string][]string) [][]string {
	if e == nil || len(e.Args) == 0 {
		return nil
	}
	paramsFromFn := func(fn *schema.Function, skipThis bool) []string {
		if fn == nil {
			return nil
		}
		offset := 0
		if skipThis && len(fn.Params) > 0 && fn.Params[0].Name == "this" {
			offset = 1
		}
		if offset >= len(fn.Params) {
			return nil
		}
		ps := make([]string, len(fn.Params)-offset)
		for i := offset; i < len(fn.Params); i++ {
			ps[i-offset] = fn.Params[i].Type
		}
		return ps
	}
	var lists [][]string
	switch e.Kind {
	case "call":
		if callee := c.fnByID[e.Target]; callee != nil {
			if ps := paramsFromFn(callee, false); len(ps) > 0 {
				lists = append(lists, ps)
			}
		} else if ps := externParams[e.Target]; len(ps) > 0 {
			lists = append(lists, ps)
		}
	case "super_ctor":
		if callee := c.fnByID[e.Target]; callee != nil {
			if ps := paramsFromFn(callee, false); len(ps) > 0 {
				lists = append(lists, ps)
			}
		}
	case "new":
		if callee := c.fnByID[e.Target]; callee != nil {
			if ps := paramsFromFn(callee, true); len(ps) > 0 {
				lists = append(lists, ps)
			}
		}
	case "method_call", "super_method":
		if callee := c.fnByID[e.Target]; callee != nil {
			if ps := paramsFromFn(callee, true); len(ps) > 0 {
				lists = append(lists, ps)
			}
		} else if ps := externParams[e.Target]; len(ps) > 0 {
			lists = append(lists, ps)
		}
		if len(lists) == 0 {
			ownerTy := e.OwnerType
			if ownerTy == "" && e.Receiver != nil {
				ownerTy = e.Receiver.Type
			}
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerTy)) {
				clean := arm
				if base := c.readonlyViewBase[clean]; base != "" && base != clean {
					clean = base
				}
				clean = strings.TrimPrefix(strings.TrimPrefix(clean, "ro:deep:"), "ro:")
				if base := c.readonlyViewBase[clean]; base != "" && base != clean {
					clean = base
				}
				td := c.typeByID[clean]
				if td == nil {
					continue
				}
				if ms := c.findMethod(td, e.Name, "method"); ms != nil {
					if ps, _ := c.resolveMethodSlotSig(*ms); len(ps) > 0 {
						lists = append(lists, ps)
					}
					continue
				}
				if len(e.Args) == 1 {
					if ss := c.findMethod(td, e.Name, "setter"); ss != nil {
						if ps, _ := c.resolveMethodSlotSig(*ss); len(ps) > 0 {
							lists = append(lists, ps)
						}
						continue
					}
				}
				if found, _, _, _, arms, _, _, _ := c.resolveCallableMemberField(td, e.Name); found {
					for _, armSig := range arms {
						if len(armSig.Params) > 0 {
							lists = append(lists, armSig.Params)
						}
					}
				}
			}
		}
	case "call_indirect", "opt_call":
		if e.Target != "" && e.Receiver == nil {
			if callee := c.fnByID[e.Target]; callee != nil {
				if ps := paramsFromFn(callee, false); len(ps) > 0 {
					lists = append(lists, ps)
				}
			} else if ps := externParams[e.Target]; len(ps) > 0 {
				lists = append(lists, ps)
			}
		}
		if e.Receiver != nil {
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(e.Receiver.Type)) {
				if ps, _, ok := types.ParseFnSigType(arm); ok && len(ps) > 0 {
					lists = append(lists, ps)
					continue
				}
				clean := arm
				if base := c.readonlyViewBase[clean]; base != "" && base != clean {
					clean = base
				}
				clean = strings.TrimPrefix(strings.TrimPrefix(clean, "ro:deep:"), "ro:")
				if td := c.typeByID[clean]; td != nil {
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil && len(cs.ParamTypes) > 0 {
						lists = append(lists, cs.ParamTypes)
					}
				}
			}
		}
	}
	return lists
}

func (c *hirCompiler) callArgsRequireValueBox(e *schema.Expr, externParams map[string][]string) bool {
	paramLists := c.resolveCallParamTypeLists(e, externParams)
	for _, paramTypes := range paramLists {
		paramIdx := 0
		for _, arg := range e.Args {
			if arg == nil {
				paramIdx++
				continue
			}
			if arg.Kind == "spread" {
				if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(arg.Type)); len(sTuple) > 0 {
					for _, se := range sTuple {
						if paramIdx < len(paramTypes) && c.requiresValueBox(se, paramTypes[paramIdx]) {
							return true
						}
						paramIdx++
					}
				} else if sElems := spreadElemTypes(arg.Type); len(sElems) > 0 {
					for j := paramIdx; j < len(paramTypes); j++ {
						for _, se := range sElems {
							if c.requiresValueBox(se, paramTypes[j]) {
								return true
							}
						}
					}
					paramIdx = len(paramTypes)
				}
				continue
			}
			if paramIdx < len(paramTypes) && c.requiresValueBox(arg.Type, paramTypes[paramIdx]) {
				return true
			}
			paramIdx++
		}
	}
	return false
}

func (c *hirCompiler) collectDirectGuardEffects() map[string]map[string]directEffectHit {
	directHits := map[string]map[string]directEffectHit{}
	externParams := c.buildExternParamTypes()
	recordHit := func(fnID, tag, reason string, sp, fallback schema.Span) {
		if sp.File == "" {
			sp = fallback
		}
		m := directHits[fnID]
		if m == nil {
			m = map[string]directEffectHit{}
			directHits[fnID] = m
		}
		if _, exists := m[tag]; !exists {
			m[tag] = directEffectHit{tag: tag, reason: reason, span: sp}
		}
		if tag == effectHeapAlloc {
			if _, exists := m[effectGcTouch]; !exists {
				m[effectGcTouch] = directEffectHit{tag: effectHeapAlloc, reason: reason, span: sp}
			}
		}
	}

	// Mark all extern ambient declarations as host_io.
	for id, hf := range c.fnByID {
		if strings.HasPrefix(id, "extern:") {
			var sp schema.Span
			if hf != nil {
				sp = hf.Span
			}
			recordHit(id, effectHostIO, "host_io", sp, sp)
		}
	}

	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		if strings.HasPrefix(hf.ID, "extern:") {
			recordHit(hf.ID, effectHostIO, "host_io", hf.Span, hf.Span)
		}
		// Form A managed coroutine factories allocate a GC-managed coroutine frame.
		if (hf.IsGenerator || hasFunctionMarker(hf, MarkerCoroutine)) &&
			(hf.FnMeta == nil || !hf.FnMeta.IsValueCoroutine) {
			recordHit(hf.ID, effectHeapAlloc, "coro_frame_alloc", hf.Span, hf.Span)
		}
		// Outer function captured environment allocation (`NeedsEnv == true` -> `alloc_env`).
		if hf.NeedsEnv || len(hf.OwnEnvSlots) > 0 {
			envSp := hf.Span
			for _, p := range hf.Params {
				if p.Captured && p.Span.File != "" {
					envSp = p.Span
					break
				}
			}
			if envSp == hf.Span {
				schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
					if envSp != hf.Span {
						return
					}
					if st.Captured && st.Span.File != "" {
						envSp = st.Span
					} else if st.FreshEnv && st.Span.File != "" {
						envSp = st.Span
					}
				}, nil)
			}
			recordHit(hf.ID, effectHeapAlloc, "alloc_env", envSp, hf.Span)
		}

		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "throw":
				recordHit(hf.ID, effectGcTouch, "throw", st.Span, hf.Span)
			case "for", "while", "do_while", "for_of", "ecs_for_query":
				if st.FreshEnv {
					recordHit(hf.ID, effectHeapAlloc, "alloc_env", st.Span, hf.Span)
				}
				if st.Kind == "for_of" && st.Expr != nil && isMapOrSetType(st.Expr.Type) {
					recordHit(hf.ID, effectHeapAlloc, "for_of_map_set", st.Span, hf.Span)
				}
			case "var":
				if st.Expr != nil && c.requiresValueBox(st.Expr.Type, st.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", st.Span, hf.Span)
				}
			case "return":
				if st.Expr != nil && c.requiresValueBox(st.Expr.Type, hf.ReturnType) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", st.Span, hf.Span)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "new":
				typeID := e.OwnerType
				if typeID == "" {
					typeID = e.Type
				}
				td := c.typeByID[typeID]
				if td == nil || (td.Kind != "value" && td.Kind != "component") {
					reason := "new_object"
					if td != nil && td.Name == "Error" {
						reason = "new_error"
					}
					recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
				}
				if c.callArgsRequireValueBox(e, externParams) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "array_lit":
				reason := "array_literal"
				for _, a := range e.Args {
					if a != nil && a.Kind == "spread" {
						reason = "array_spread"
						break
					}
				}
				recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
			case "tuple_lit":
				recordHit(hf.ID, effectHeapAlloc, "tuple_literal", e.Span, hf.Span)
			case "object_lit":
				reason := "object_literal"
				for _, p := range e.Props {
					if p.Spread {
						reason = "object_spread"
						break
					}
				}
				recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
			case "closure":
				recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
			case "fn_ref":
				recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
			case "call":
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
				if e.Name == "String" {
					recordHit(hf.ID, effectHeapAlloc, "string_format", e.Span, hf.Span)
				}
				if callee := c.fnByID[e.Target]; callee != nil && len(callee.Captures) > 0 {
					recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
				}
				if c.callArgsRequireValueBox(e, externParams) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
				if e.Op == "stepCoro" && len(e.Args) > 0 && e.Args[0] != nil {
					if y, r, n, ok := parseCoroutineArgs(e.Args[0].Type); ok &&
						(c.isManagedHeapRefType(y) || c.isManagedHeapRefType(r) || c.isManagedHeapRefType(n)) {
						recordHit(hf.ID, effectGcTouch, "stepCoro", e.Span, hf.Span)
					}
				}
			case "method_call", "super_method", "super_ctor":
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
				if c.callArgsRequireValueBox(e, externParams) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
				if e.Kind == "method_call" && (e.Op == "stepRaw" || e.Op == "tickIfReady") {
					coroTy := e.OwnerType
					if coroTy == "" && e.Receiver != nil {
						coroTy = e.Receiver.Type
					}
					if y, r, n, ok := parseCoroutineArgs(coroTy); ok &&
						(c.isManagedHeapRefType(y) || c.isManagedHeapRefType(r) || c.isManagedHeapRefType(n)) {
						recordHit(hf.ID, effectGcTouch, e.Op, e.Span, hf.Span)
					}
				}
			case "call_indirect", "opt_call":
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
				if c.callArgsRequireValueBox(e, externParams) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "arr_op":
				switch e.Op {
				case "push", "unshift", "splice", "slice", "concat", "map", "filter", "join", "set_length", "sort":
					recordHit(hf.ID, effectHeapAlloc, "array_"+e.Op, e.Span, hf.Span)
				case "fill":
					if len(e.Args) > 0 && e.Args[0] != nil {
						argTy := e.Args[0].Type
						boxed := false
						managedTarget := false
						if e.Receiver != nil {
							for _, et := range c.resolveContainerElemTypes(e.Receiver.Type, nil) {
								if c.requiresValueBox(argTy, et) {
									boxed = true
								}
								if c.isManagedHeapRefType(et) {
									managedTarget = true
								}
							}
						}
						if boxed {
							recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
						}
						if managedTarget || c.isManagedHeapRefType(argTy) {
							recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
						}
					}
				}
			case "map_op":
				switch e.Op {
				case "new", "set", "keys", "values", "entries":
					recordHit(hf.ID, effectHeapAlloc, "map_"+e.Op, e.Span, hf.Span)
				}
			case "set_op":
				switch e.Op {
				case "new", "add", "keys", "values", "entries":
					recordHit(hf.ID, effectHeapAlloc, "set_"+e.Op, e.Span, hf.Span)
				}
			case "str_op":
				switch e.Op {
				case "concat":
					recordHit(hf.ID, effectHeapAlloc, "string_concat", e.Span, hf.Span)
				case "to_string":
					recordHit(hf.ID, effectHeapAlloc, "string_format", e.Span, hf.Span)
				case "slice", "substring", "repeat", "trim", "toUpperCase", "toLowerCase",
					"split", "padStart", "padEnd", "replace", "replaceAll", "charAt", "index":
					recordHit(hf.ID, effectHeapAlloc, "string_"+e.Op, e.Span, hf.Span)
				}
			case "string_view":
				switch e.Op {
				case "from_string_lossy":
					recordHit(hf.ID, effectHeapAlloc, "stringViewLossy", e.Span, hf.Span)
				case "to_string":
					recordHit(hf.ID, effectHeapAlloc, "string_from_view", e.Span, hf.Span)
				}
			case "prop_set":
				if e.Receiver != nil {
					fieldTypes := c.resolveFieldTypesOnReceiver(e.Receiver.Type, e.Name)
					if len(fieldTypes) == 0 && e.OwnerType != "" {
						fieldTypes = c.resolveFieldTypesOnReceiver(e.OwnerType, e.Name)
					}
					rhsTy := ""
					if e.Right != nil {
						rhsTy = e.Right.Type
					}
					boxed := false
					managedTarget := false
					for _, ft := range fieldTypes {
						if c.requiresValueBox(rhsTy, ft) {
							boxed = true
						}
						if c.isManagedHeapRefType(ft) {
							managedTarget = true
						}
					}
					if !boxed && len(fieldTypes) == 0 && e.Type != "" && c.requiresValueBox(rhsTy, e.Type) {
						boxed = true
					}
					if boxed {
						recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
					}
					if !c.isValuePlaneType(e.Receiver.Type) && (managedTarget || c.isManagedHeapRefType(rhsTy)) {
						recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
					}
				}
			case "elem_set":
				if e.Receiver != nil {
					var idxExpr *schema.Expr
					if len(e.Args) >= 1 {
						idxExpr = e.Args[0]
					}
					rhsExpr := e.Right
					if rhsExpr == nil && len(e.Args) >= 2 {
						rhsExpr = e.Args[len(e.Args)-1]
					}
					elemTypes := c.resolveContainerElemTypes(e.Receiver.Type, idxExpr)
					rhsTy := ""
					if rhsExpr != nil {
						rhsTy = rhsExpr.Type
					}
					boxed := false
					managedTarget := false
					for _, et := range elemTypes {
						if c.requiresValueBox(rhsTy, et) {
							boxed = true
						}
						if c.isManagedHeapRefType(et) {
							managedTarget = true
						}
					}
					if !boxed && len(elemTypes) == 0 && e.Type != "" && c.requiresValueBox(rhsTy, e.Type) {
						boxed = true
					}
					if boxed {
						recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
					}
					if managedTarget || c.isManagedHeapRefType(rhsTy) {
						recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
					}
				}
			case "cast":
				if e.Left != nil && c.requiresValueBox(e.Left.Type, e.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "assign":
				if e.Left != nil && e.Right != nil && c.requiresValueBox(e.Right.Type, e.Left.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "ternary":
				if (e.Then != nil && c.requiresValueBox(e.Then.Type, e.Type)) ||
					(e.Else != nil && c.requiresValueBox(e.Else.Type, e.Type)) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "nullish":
				if (e.Left != nil && c.requiresValueBox(e.Left.Type, e.Type)) ||
					(e.Right != nil && c.requiresValueBox(e.Right.Type, e.Type)) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "seq":
				if strings.HasPrefix(e.Op, "console.") {
					recordHit(hf.ID, effectHostIO, e.Op, e.Span, hf.Span)
				}
			}
		})

		// Fallback for any host_call markers recorded during lowering without a direct body hit.
		if slices.Contains(hf.Effects, "host_call") {
			recordHit(hf.ID, effectHostIO, "host_io", hf.Span, hf.Span)
		}
	}
	return directHits
}

func (c *hirCompiler) fnDisplayNameForEffectChain(id string) string {
	if hf := c.fnByID[id]; hf != nil && hf.Name != "" {
		return hf.Name
	}
	if strings.HasPrefix(id, "extern:") {
		if idx := strings.LastIndex(id, ":"); idx >= 0 && idx+1 < len(id) {
			return id[idx+1:]
		}
	}
	return id
}

func (c *hirCompiler) findShortestEffectChain(startID, effectTag string, directHits map[string]map[string]directEffectHit) ([]string, directEffectHit, bool) {
	if hit, ok := directHits[startID][effectTag]; ok {
		return []string{startID}, hit, true
	}
	type node struct {
		id   string
		path []string
	}
	visited := map[string]bool{startID: true}
	queue := []node{{id: startID, path: []string{startID}}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		hf := c.fnByID[cur.id]
		if hf == nil {
			continue
		}
		for _, calleeID := range hf.DirectCalls {
			if visited[calleeID] {
				continue
			}
			visited[calleeID] = true
			nextPath := make([]string, len(cur.path)+1)
			copy(nextPath, cur.path)
			nextPath[len(cur.path)] = calleeID
			if hit, ok := directHits[calleeID][effectTag]; ok {
				return nextPath, hit, true
			}
			queue = append(queue, node{id: calleeID, path: nextPath})
		}
	}
	return nil, directEffectHit{}, false
}

func (c *hirCompiler) findFirstCallSiteSpan(hf *schema.Function, targetID string) schema.Span {
	if hf == nil || targetID == "" {
		return schema.Span{}
	}
	var found schema.Span
	schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
		if found.File != "" {
			return
		}
		if (e.Kind == "call" || e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "super_ctor" || e.Kind == "opt_call" || e.Kind == "new" || e.Kind == "prop_get" || e.Kind == "prop_set" || e.Kind == "scratch_op") && e.Target == targetID {
			if e.Span.File != "" {
				found = e.Span
			}
		}
	})
	return found
}

func (c *hirCompiler) enforceEffectGuardMarkers(directHits map[string]map[string]directEffectHit) {
	type guardSpec struct {
		marker string
		effect string
		code   string
	}
	guards := []guardSpec{
		{marker: "no_alloc", effect: effectHeapAlloc, code: "r03-effect-no-alloc"},
		{marker: "no_gc", effect: effectGcTouch, code: "r03-effect-no-gc"},
		{marker: "no_host_io", effect: effectHostIO, code: "r03-effect-no-host-io"},
	}

	for _, hf := range c.functions {
		if hf == nil || len(hf.Markers) == 0 {
			continue
		}
		hasRollback := hasFunctionMarker(hf, MarkerRollbackSafe) || (hf.FnMeta != nil && hf.FnMeta.RollbackSafe)
		for _, g := range guards {
			explicitMarker := hasFunctionMarker(hf, g.marker)
			impliedByRollback := hasRollback && (g.marker == "no_alloc" || g.marker == "no_gc")
			if !explicitMarker && !impliedByRollback {
				continue
			}
			if !slices.Contains(hf.Effects, g.effect) {
				continue
			}
			chain, hit, ok := c.findShortestEffectChain(hf.ID, g.effect, directHits)
			sp := hf.Span
			detail := fmt.Sprintf("%s [%s]", hf.Name, g.effect)
			if ok && len(chain) > 0 {
				names := make([]string, len(chain))
				for i, id := range chain {
					names[i] = c.fnDisplayNameForEffectChain(id)
				}
				tagLabel := hit.tag
				if tagLabel == "" {
					tagLabel = g.effect
				}
				reasonLabel := tagLabel
				if hit.reason != "" && hit.reason != tagLabel {
					reasonLabel = tagLabel + ": " + hit.reason
				}
				detail = fmt.Sprintf("%s [%s]", strings.Join(names, " -> "), reasonLabel)
				if len(chain) == 1 && hit.span.File == hf.ModulePath {
					sp = hit.span
				} else if len(chain) > 1 {
					if callSp := c.findFirstCallSiteSpan(hf, chain[1]); callSp.File == hf.ModulePath {
						sp = callSp
					}
				}
			}
			guardLabel := "@" + g.marker
			if !explicitMarker && impliedByRollback {
				guardLabel = "@" + MarkerRollbackSafe
			}
			c.appendDiag(schema.Diagnostic{
				Code:     g.code,
				RuleID:   "r03-effect-guards",
				Phase:    "semantic",
				Severity: "error",
				Message:  fmt.Sprintf("%s function '%s' violates %s guard: %s", guardLabel, hf.Name, g.effect, detail),
				Span:     sp,
			})
		}
	}
}

func isExplicitVoidDiscard(e *schema.Expr) bool {
	if e == nil || e.Kind != "seq" || e.Type != "undefined" || len(e.Args) != 2 {
		return false
	}
	return e.Args[1] != nil && e.Args[1].Kind == "undef"
}

func unwrapMustUseCandidate(e *schema.Expr) *schema.Expr {
	for e != nil {
		if e.Kind == "non_null" {
			e = e.Left
			continue
		}
		break
	}
	return e
}

func (c *hirCompiler) mustUseTargetLabel(e *schema.Expr) (string, bool) {
	e = unwrapMustUseCandidate(e)
	if e == nil {
		return "", false
	}
	switch e.Kind {
	case "read_span":
		return "readSpan", true
	case "mut_span":
		return "mutSpan", true
	case "string_view":
		if e.Op == "from_string_strict" {
			return "stringView", true
		}
		if e.Op == "from_string_lossy" {
			return "stringViewLossy", true
		}
	case "call", "method_call", "opt_call":
		if e.Target != "" {
			if targetFn := c.fnByID[e.Target]; hasFunctionMarker(targetFn, "must_use") {
				return targetFn.Name, true
			}
		}
	}
	return "", false
}

func (c *hirCompiler) checkMustUseIgnored() {
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind != "expr" || st.Expr == nil || isExplicitVoidDiscard(st.Expr) {
				return
			}
			if label, mustUse := c.mustUseTargetLabel(st.Expr); mustUse {
				sp := st.Expr.Span
				if sp.File == "" {
					sp = st.Span
				}
				c.appendDiag(schema.Diagnostic{
					Code:     "r01-must-use-ignored",
					RuleID:   "r01-must-use",
					Phase:    "semantic",
					Severity: "error",
					Message:  fmt.Sprintf("return value of @must_use call '%s' must be used (or explicitly discarded with `void ...`)", label),
					Span:     sp,
				})
			}
		}, nil)
	}
}

// FormatFunctionEffectSummary renders the inferred guard effect summary for LSP hover.
func FormatFunctionEffectSummary(effects []string) string {
	hasAlloc := slices.Contains(effects, effectHeapAlloc)
	hasGC := slices.Contains(effects, effectGcTouch)
	hasIO := slices.Contains(effects, effectHostIO)
	if !hasAlloc && !hasGC && !hasIO {
		return "pure (no_alloc, no_gc, no_host_io)"
	}
	var tags []string
	if hasAlloc {
		tags = append(tags, effectHeapAlloc)
	}
	if hasGC {
		tags = append(tags, effectGcTouch)
	}
	if hasIO {
		tags = append(tags, effectHostIO)
	}
	return strings.Join(tags, ", ")
}

func (c *hirCompiler) expandDirectCallsForLsp() {
	childrenByBase := map[string][]*schema.TypeDecl{}
	for _, td := range c.types {
		if td != nil && td.Kind == "class" && td.BaseClass != "" {
			childrenByBase[td.BaseClass] = append(childrenByBase[td.BaseClass], td)
		}
	}
	var collectSubtree func(id string, out *[]*schema.TypeDecl)
	collectSubtree = func(id string, out *[]*schema.TypeDecl) {
		for _, ch := range childrenByBase[id] {
			*out = append(*out, ch)
			collectSubtree(ch.ID, out)
		}
	}
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		callSet := map[string]bool{}
		for _, dc := range hf.DirectCalls {
			callSet[dc] = true
		}
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if (e.Kind == "method_call" || e.Kind == "prop_get" || e.Kind == "opt_prop" || e.Kind == "prop_set") && e.OwnerType != "" && e.Name != "" {
				for _, part := range types.SplitUnionTopLevel(e.OwnerType) {
					td := c.typeByID[part]
					if td == nil {
						continue
					}
					if td.Kind == "interface" || td.Kind == "struct_lit" {
						for _, implID := range td.ImplementingID {
							if implTD := c.typeByID[implID]; implTD != nil {
								for _, mk := range []string{"method", "getter", "setter"} {
									if ms := c.findMethod(implTD, e.Name, mk); ms != nil && ms.FunctionID != "" {
										callSet[ms.FunctionID] = true
									}
								}
							}
						}
					} else if td.Kind == "class" {
						var subs []*schema.TypeDecl
						collectSubtree(td.ID, &subs)
						for _, sub := range subs {
							for _, mk := range []string{"method", "getter", "setter"} {
								if ms := c.findMethod(sub, e.Name, mk); ms != nil && ms.FunctionID != "" {
									callSet[ms.FunctionID] = true
								}
							}
						}
					}
				}
			}
		})
		if len(callSet) > len(hf.DirectCalls) {
			hf.DirectCalls = hf.DirectCalls[:0]
			for dc := range callSet {
				hf.DirectCalls = append(hf.DirectCalls, dc)
			}
			sort.Strings(hf.DirectCalls)
		}
	}
}

func (c *hirCompiler) computeTransitiveGuardEffectsForLsp() {
	if c.lspEffectsReady {
		return
	}
	c.lspEffectsReady = true
	prevSyn := c.synDiagsByFile
	c.synDiagsByFile = map[string][]*ast.Diagnostic{}
	c.runSpeculative(func() {
		c.prescanAllCaptures()
		c.lowerAllDeclarations()
		c.expandDirectCallsForLsp()
		directHits := c.collectDirectGuardEffects()
		effSets := c.propagateTransitiveEffects(directHits)
		for _, hf := range c.functions {
			if hf == nil {
				continue
			}
			var list []string
			for e := range effSets[hf.ID] {
				list = append(list, e)
			}
			sort.Strings(list)
			hf.Effects = list
		}
	})
	c.synDiagsByFile = prevSyn
}

func (c *hirCompiler) propagateTransitiveEffects(directHits map[string]map[string]directEffectHit) map[string]map[string]bool {
	effSets := map[string]map[string]bool{}
	for id, hf := range c.fnByID {
		s := map[string]bool{}
		if strings.HasPrefix(id, "extern:") {
			s["host_call"] = true
			s[effectHostIO] = true
		}
		if hf != nil {
			for _, e := range hf.Effects {
				s[e] = true
			}
		}
		for tag := range directHits[id] {
			s[tag] = true
		}
		if len(s) > 0 {
			effSets[id] = s
		}
	}
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		s := effSets[hf.ID]
		if s == nil {
			s = map[string]bool{}
			effSets[hf.ID] = s
		}
		for _, e := range hf.Effects {
			s[e] = true
		}
		for tag := range directHits[hf.ID] {
			s[tag] = true
		}
		for _, dc := range hf.DirectCalls {
			if strings.HasPrefix(dc, "extern:") {
				s["host_call"] = true
				s[effectHostIO] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for _, hf := range c.functions {
			if hf == nil {
				continue
			}
			cur := effSets[hf.ID]
			for _, calleeID := range hf.DirectCalls {
				for e := range effSets[calleeID] {
					if !cur[e] {
						cur[e] = true
						changed = true
					}
				}
			}
		}
	}
	return effSets
}

// lspFunctionEffectSummary returns the formatted inferred effect summary for a function or method declaration.
func (c *hirCompiler) lspFunctionEffectSummary(decl *ast.Node) (string, bool) {
	if c == nil || decl == nil {
		return "", false
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil || prelude.IsPath(sf.FileName()) {
		return "", false
	}
	if decl.Kind != ast.KindFunctionDeclaration && decl.Kind != ast.KindMethodDeclaration {
		return "", false
	}
	if schema.IsAmbientNode(decl) || decl.Body() == nil {
		return effectHostIO, true
	}
	c.computeTransitiveGuardEffectsForLsp()

	// Find all lowered functions corresponding to this declaration (handles both concrete and monomorphized generics).
	var matched []*schema.Function
	for id, d := range c.fnDeclByID {
		if d == decl {
			if hf := c.fnByID[id]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	for id, d := range c.methodDeclByID {
		if d == decl {
			if hf := c.fnByID[id]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	if len(matched) == 0 && decl.Name() != nil {
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(decl.Name())); sym != nil {
			if hf := c.fnBySym[sym]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	if len(matched) == 0 {
		return "", false
	}
	merged := map[string]bool{}
	for _, hf := range matched {
		for _, e := range hf.Effects {
			merged[e] = true
		}
	}
	var effs []string
	for e := range merged {
		effs = append(effs, e)
	}
	sort.Strings(effs)
	return FormatFunctionEffectSummary(effs), true
}
