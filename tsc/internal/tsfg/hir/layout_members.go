// SPDX-License-Identifier: Apache-2.0
// Function/global header population, intersection types, value-plane checks, and ECS/GPU metadata.
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) isUniformManagedSpanElem(t string) bool {
	if t == "" || t == "unknown" || t == "void" || t == "never" || t == "null" || t == "undefined" {
		return false
	}
	hasRefArm := false
	for _, arm := range types.SplitUnionTopLevel(t) {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if arm == "" || arm == "unknown" || arm == "void" || arm == "never" || arm == "StringView" || arm == "bigint" || prelude.ScalarTypes[arm] || c.isValuePlaneType(arm) {
			return false
		}
		if _, _, isTup := types.ParseTupleOrEmpty(arm); isTup || strings.HasPrefix(arm, "Handle<") || strings.HasPrefix(arm, "ReadSpan<") || strings.HasPrefix(arm, "Span<") {
			return false
		}
		if arm == "string" || strings.HasPrefix(arm, "Array<") || strings.HasPrefix(arm, "ReadonlyArray<") ||
			strings.HasPrefix(arm, "Map<") || strings.HasPrefix(arm, "ReadonlyMap<") ||
			strings.HasPrefix(arm, "Set<") || strings.HasPrefix(arm, "ReadonlySet<") ||
			strings.HasPrefix(arm, "Record<") ||
			strings.HasPrefix(arm, "fn(") || strings.HasPrefix(arm, "Promise<") || strings.HasPrefix(arm, "PromiseLike<") {
			hasRefArm = true
			continue
		}
		base := arm
		if b := c.readonlyViewBase[base]; b != "" {
			base = b
		} else {
			base = strings.TrimPrefix(base, "ro:")
		}
		if td := c.typeByID[base]; td != nil && (td.Kind == "class" || td.Kind == "interface" || td.Kind == "struct_lit") {
			hasRefArm = true
			continue
		}
		return false
	}
	return hasRefArm
}

func (c *hirCompiler) isValuePlaneType(t string) bool {
	if prelude.ScalarTypes[t] || prelude.IsVecMathType(t) || t == "IndirectDispatchArgs" {
		return true
	}
	if c.isP0P1ValuePlaneType(t) {
		return true
	}
	if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
		return c.isValuePlaneType(baseID)
	}
	if td, ok := c.typeByID[t]; ok && (td.Kind == "value" || td.Kind == "component") {
		return true
	}
	return false
}

func (c *hirCompiler) isPreludeSymbol(sym *ast.Symbol) bool {
	if sym == nil || len(sym.Declarations) == 0 {
		return false
	}
	for _, d := range sym.Declarations {
		if d == nil {
			continue
		}
		dsf := ast.GetSourceFileOfNode(d)
		if dsf == nil || !prelude.IsPath(dsf.FileName()) {
			return false
		}
	}
	return true
}

func (c *hirCompiler) isPreludeFunctionSym(sym *ast.Symbol) bool {
	if sym == nil || (sym.Name != "Function" && sym.Name != "CallableFunction" && sym.Name != "NewableFunction") {
		return false
	}
	return c.isPreludeSymbol(sym)
}

func (c *hirCompiler) propAccessMemberName(nameNode *ast.Node) string {
	if nameNode == nil {
		return ""
	}
	raw, ok := schema.SafePropNameText(nameNode)
	if !ok {
		return nameNode.Text()
	}
	if nameNode.Kind != ast.KindPrivateIdentifier && !strings.HasPrefix(raw, "#") {
		return raw
	}
	if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode)); sym != nil {
		var decl *ast.Node
		if sym.ValueDeclaration != nil {
			decl = sym.ValueDeclaration
		} else if len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		for cur := decl; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindClassExpression {
				return schema.ClassMemberKey(cur, raw)
			}
		}
	}
	for cur := nameNode.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindClassExpression {
			var members *ast.NodeList
			if cur.Kind == ast.KindClassDeclaration {
				members = cur.AsClassDeclaration().Members
			} else {
				members = cur.AsClassExpression().Members
			}
			if members != nil {
				for _, m := range members.Nodes {
					if m != nil && m.Name() != nil && m.Name().Kind == ast.KindPrivateIdentifier && m.Name().Text() == raw {
						return schema.ClassMemberKey(cur, raw)
					}
				}
			}
		}
	}
	return raw
}

func (c *hirCompiler) intersectResolvedMembers(memberTypes []string, node *ast.Node, depth int) string {
	if len(memberTypes) == 0 {
		return ""
	}
	// Distribute union constituents over intersection (`(A | B) & C` -> `(A & C) | (B & C)`).
	if depth < 8 {
		for idx, mt := range memberTypes {
			arms := types.SplitUnionTopLevel(mt)
			if len(arms) > 1 {
				res := ""
				for _, arm := range arms {
					sub := make([]string, len(memberTypes))
					copy(sub, memberTypes)
					sub[idx] = arm
					r := c.intersectResolvedMembers(sub, node, depth+1)
					if r == "" || r == "never" {
						continue
					}
					if res == "" {
						res = r
					} else {
						res = mergeHirUnionTypes(res, r)
					}
				}
				if res == "" {
					return "never"
				}
				return res
			}
		}
	}
	var fields []schema.Field
	var methods []schema.MethodSlot
	seenF := map[string]int{}
	seenM := map[string]int{}
	fieldLits := map[string][]string{}
	var nonObjTypes []string
	hasEmptyObj := false
	hasReadonlyConstituent := false
	roGuardedNames := map[string]bool{}
	for _, mt := range memberTypes {
		if mt == "" || mt == "unknown" {
			continue
		}
		memberIsRO := strings.HasPrefix(mt, "ro:") || c.readonlyViewBase[mt] != ""
		if memberIsRO {
			hasReadonlyConstituent = true
		}
		if td := c.typeByID[mt]; td != nil {
			c.ensureTypePopulated(td)
			if len(td.Fields) == 0 && len(td.Methods) == 0 {
				hasEmptyObj = true
				continue
			}
			for _, f := range td.Fields {
				if memberIsRO {
					roGuardedNames[f.Name] = true
				} else if g := c.readonlyGuardedMembers[mt]; g != nil && g[f.Name] {
					roGuardedNames[f.Name] = true
				}
				if idx, ok := seenF[f.Name]; ok {
					prevRO := fields[idx].Readonly
					prevOpt := fields[idx].Optional
					mergedT := c.intersectHirTypes(fields[idx].Type, f.Type, 0)
					fields[idx] = f
					fields[idx].Type = mergedT
					fields[idx].Optional = prevOpt && f.Optional
					if prevRO {
						fields[idx].Readonly = true
					}
				} else {
					seenF[f.Name] = len(fields)
					fields = append(fields, f)
				}
				if !c.typeFieldHasNonLit[td.ID][f.Name] {
					if lset := c.typeFieldLiterals[td.ID][f.Name]; len(lset) > 0 {
						var tags []string
						for tg := range lset {
							tags = append(tags, tg)
						}
						fieldLits[f.Name] = tags
					}
				} else {
					delete(fieldLits, f.Name)
				}
			}
			for _, ms := range td.Methods {
				if ms.Kind == "static_method" || ms.Kind == "static_getter" || ms.Kind == "static_setter" {
					continue
				}
				if memberIsRO {
					roGuardedNames[ms.Name] = true
				} else if g := c.readonlyGuardedMembers[mt]; g != nil && g[ms.Name] {
					roGuardedNames[ms.Name] = true
				}
				if (ms.ReturnType == "" || ms.ReturnType == "unknown") && ms.FunctionID != "" {
					if mfn := c.fnByID[ms.FunctionID]; mfn != nil {
						if rt := c.ensureFunctionReturnType(mfn); rt != "" && rt != "unknown" {
							ms.ReturnType = rt
						}
					}
				}
				mk := ms.Kind + ":" + ms.Name
				if mIdx, exists := seenM[mk]; !exists {
					seenM[mk] = len(methods)
					methods = append(methods, ms)
				} else {
					prev := &methods[mIdx]
					prev.Optional = prev.Optional && ms.Optional
					mergedRet := c.intersectHirTypes(prev.ReturnType, ms.ReturnType, 0)
					arityMismatch := len(prev.ParamTypes) != len(ms.ParamTypes)
					retConflict := prev.ReturnType != "" && ms.ReturnType != "" && prev.ReturnType != "never" && ms.ReturnType != "never" && mergedRet == "never"
					paramConflict := false
					if !arityMismatch {
						for pi := range prev.ParamTypes {
							pt1, pt2 := prev.ParamTypes[pi], ms.ParamTypes[pi]
							if pt1 != pt2 && pt1 != "unknown" && pt2 != "unknown" {
								err1, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(pt1, pt2, nil, nil, 0) })
								err2, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(pt2, pt1, nil, nil, 0) })
								if err1 && err2 {
									paramConflict = true
									break
								}
							}
						}
					}
					if arityMismatch || retConflict || paramConflict {
						prev.ReturnType = "never"
						c.addError("r01-d-scalar-type", "r01-types", "types",
							fmt.Sprintf("conflicting %s signature '%s' in intersection type", ms.Kind, ms.Name), ast.GetSourceFileOfNode(node), node)
					} else if mergedRet != "" {
						prev.ReturnType = mergedRet
					}
				}
			}
		} else {
			nonObjTypes = append(nonObjTypes, mt)
		}
	}
	if len(nonObjTypes) > 0 {
		hasConcreteCallSig := false
		for _, m := range methods {
			if m.Kind == "call_sig" {
				hasConcreteCallSig = true
				break
			}
		}
		primary := ""
		onlyFunction := true
		for _, nt := range nonObjTypes {
			if nt != "Function" {
				onlyFunction = false
			}
			if primary == "" {
				primary = nt
			} else {
				primary = c.intersectHirTypes(primary, nt, 0)
			}
		}
		if onlyFunction && hasConcreteCallSig {
			goto buildObj
		}
		if (primary == "null" || primary == "undefined") && (hasEmptyObj || len(fields) > 0 || len(methods) > 0) {
			return "never"
		}
		if len(fields) > 0 || len(methods) > 0 {
			stripped := types.RemoveNullishUnion(primary)
			allPrimArms := stripped != "" && stripped != "never"
			for _, arm := range types.SplitUnionTopLevel(stripped) {
				if !prelude.ScalarTypes[arm] && arm != "string" && arm != "bigint" {
					allPrimArms = false
					break
				}
			}
			allReadonlyPhantomFields := len(methods) == 0 && len(fields) > 0
			for _, f := range fields {
				if !f.Readonly {
					allReadonlyPhantomFields = false
					break
				}
			}
			if !(allPrimArms && allReadonlyPhantomFields) {
				c.addError("r01-unsupported-intersection", "r01-types", "types",
					fmt.Sprintf("hybrid intersection of '%s' with object members is unsupported in tsfg", primary), ast.GetSourceFileOfNode(node), node)
			}
		}
		if hasEmptyObj || len(fields) > 0 || len(methods) > 0 {
			stripped := types.RemoveNullishUnion(primary)
			if stripped == "" {
				return "never"
			}
			primary = stripped
		}
		return primary
	}
buildObj:
	if len(fields) > 0 || len(methods) > 0 {
		id := c.internStructLitWithMethods(fields, methods)
		c.recordTypeFieldLiterals(id, fields, fieldLits)
		if hasReadonlyConstituent {
			allFieldsRO := true
			for _, f := range fields {
				if !f.Readonly {
					allFieldsRO = false
					break
				}
			}
			if allFieldsRO {
				return c.makeReadonlyType(id, depth+1)
			}
		}
		if len(roGuardedNames) > 0 {
			if c.readonlyGuardedMembers[id] == nil {
				c.readonlyGuardedMembers[id] = map[string]bool{}
			}
			for k := range roGuardedNames {
				c.readonlyGuardedMembers[id][k] = true
			}
		}
		return id
	}
	if hasEmptyObj {
		return c.emptyObjectTypeID()
	}
	return ""
}

func (c *hirCompiler) isManagedRefType(t string) bool {
	if t == "" || t == "unknown" || t == "void" || t == "undefined" || t == "null" || t == "never" {
		return false
	}
	for _, part := range types.SplitUnionTopLevel(t) {
		if part == "" || part == "undefined" || part == "null" || part == "void" || part == "never" || part == "unknown" {
			continue
		}
		if prelude.ScalarTypes[part] || part == "StringView" || part == "ScratchArena" || part == "ScratchMarkGuard" || part == "ProfilerZoneGuard" || part == "CommandBuffer" ||
			part == "SpatialGrid2D" || part == "SpatialGrid3D" || part == "StaticBVH" ||
			part == "YieldWait" || part == "ChildOf" || part == "PrefabOf" ||
			prelude.IsByteViewType(part) || prelude.IsVecMathType(part) ||
			prelude.IsFixedPointType(part) || prelude.IsVecFxType(part) || prelude.IsPrngType(part) {
			continue
		}
		if strings.HasPrefix(part, "Pair<") || strings.HasPrefix(part, "Lookup<") ||
			strings.HasPrefix(part, "Accumulate<") ||
			strings.HasPrefix(part, "EventReader<") || strings.HasPrefix(part, "EventWriter<") ||
			strings.HasPrefix(part, "Res<") || strings.HasPrefix(part, "ResMut<") {
			continue
		}
		if el, _, ok := types.ParseTwoGenericArgs(part, "FixedArray"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, _, ok := types.ParseTwoGenericArgs(part, "SmallVec"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if k, v, _, ok := types.ParseThreeGenericArgs(part, "FixedMap"); ok {
			if c.isManagedRefType(k) || c.isManagedRefType(v) {
				return true
			}
			continue
		}
		if k, _, ok := types.ParseTwoGenericArgs(part, "FixedSet"); ok {
			if c.isManagedRefType(k) {
				return true
			}
			continue
		}
		if _, ok := types.ParseGenericArg(part, "BitSet"); ok {
			continue
		}
		if y, r, ok := types.ParseTwoGenericArgs(part, "CoroStep"); ok {
			if c.isManagedRefType(y) || c.isManagedRefType(r) {
				return true
			}
			continue
		}
		if part == "string" || part == "Function" || strings.HasPrefix(part, "Array<") || strings.HasPrefix(part, "ReadonlyArray<") ||
			strings.HasPrefix(part, "Map<") || strings.HasPrefix(part, "ReadonlyMap<") ||
			strings.HasPrefix(part, "Set<") || strings.HasPrefix(part, "ReadonlySet<") ||
			strings.HasPrefix(part, "Record<") || strings.HasPrefix(part, "Promise<") || strings.HasPrefix(part, "PromiseLike<") || strings.HasPrefix(part, "fn(") {
			return true
		}
		if el, ok := types.ParseGenericArg(part, "ReadSpan"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, ok := types.ParseGenericArg(part, "Span"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, ok := types.ParseGenericArg(part, "ReadScratchSpan"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, ok := types.ParseGenericArg(part, "ScratchSpan"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, ok := types.ParseGenericArg(part, "WorkgroupShared"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if tup := types.ParseTupleTypes(part); len(tup) > 0 {
			for _, el := range tup {
				if c.isManagedRefType(el) {
					return true
				}
			}
			continue
		}
		if td := c.typeByID[part]; td != nil {
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
				if c.isManagedRefType(baseID) {
					return true
				}
				continue
			}
			if td.Kind == "class" || td.Kind == "interface" || td.Kind == "struct_lit" {
				return true
			}
		}
	}
	return false
}

func (c *hirCompiler) isAbiSafeType(t string) bool {
	if prelude.ScalarTypes[t] || t == "StringView" || prelude.IsVecMathType(t) ||
		prelude.IsFixedPointType(t) || prelude.IsVecFxType(t) || prelude.IsPrngType(t) || t == "YieldWait" {
		return true
	}
	if elem, _, ok := types.ParseTwoGenericArgs(t, "FixedArray"); ok {
		return c.isAbiSafeType(elem)
	}
	if elem, _, ok := types.ParseTwoGenericArgs(t, "SmallVec"); ok {
		return c.isAbiSafeType(elem)
	}
	if k, v, _, ok := types.ParseThreeGenericArgs(t, "FixedMap"); ok {
		return c.isAbiSafeType(k) && c.isAbiSafeType(v)
	}
	if k, _, ok := types.ParseTwoGenericArgs(t, "FixedSet"); ok {
		return c.isAbiSafeType(k)
	}
	if _, ok := types.ParseGenericArg(t, "BitSet"); ok {
		return true
	}
	if y, r, ok := types.ParseTwoGenericArgs(t, "CoroStep"); ok {
		return (y == "void" || c.isAbiSafeType(y)) && (r == "void" || c.isAbiSafeType(r))
	}
	if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
		return c.isAbiSafeType(baseID)
	}
	if elem, ok := types.ParseGenericArg(t, "ReadSpan"); ok {
		return c.isAbiSafeType(elem)
	}
	if elem, ok := types.ParseGenericArg(t, "Span"); ok {
		return c.isAbiSafeType(elem)
	}
	if _, ok := types.ParseGenericArg(t, "Handle"); ok {
		return true
	}
	if td, ok := c.typeByID[t]; ok && (td.Kind == "value" || td.Kind == "component" || td.Kind == "tagged_union" || td.IsAbi) {
		return true
	}
	return false
}

func (c *hirCompiler) ensureGlobalType(g *schema.Global) string {
	if g == nil {
		return "unknown"
	}
	if g.Type != "" {
		return g.Type
	}
	if c.inferringGlobal[g.ID] {
		return ""
	}
	decl := c.globalDeclByID[g.ID]
	if decl == nil {
		return "unknown"
	}
	c.inferringGlobal[g.ID] = true
	defer delete(c.inferringGlobal, g.ID)
	switch decl.Kind {
	case ast.KindVariableDeclaration:
		vd := decl.AsVariableDeclaration()
		if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
			g.Type = c.resolveParamOrVarType(vd.Type, vd.Initializer, decl, nil, nil)
		} else if vd.Name() != nil {
			srcT := c.resolveParamOrVarType(vd.Type, vd.Initializer, decl, nil, nil)
			if dt := c.findDestructuredBindingType(vd.Name(), srcT, g.Name, ast.GetSourceFileOfNode(decl)); dt != "" && dt != "unknown" {
				g.Type = dt
			} else if t := c.check.GetTypeAtLocation(decl); t != nil {
				g.Type = c.resolveCheckerType(t, nil, 0)
			} else {
				g.Type = "unknown"
			}
		}
	case ast.KindPropertyDeclaration:
		pd := decl.AsPropertyDeclaration()
		g.Type = c.resolveParamOrVarType(pd.Type, pd.Initializer, decl, nil, nil)
	case ast.KindExportAssignment:
		ea := decl.AsExportAssignment()
		g.Type = c.resolveParamOrVarType(nil, ea.Expression, nil, nil, nil)
	case ast.KindEnumMember:
		em := decl.AsEnumMember()
		g.Type = c.resolveParamOrVarType(nil, em.Initializer, decl, nil, nil)
	}
	return g.Type
}

func (c *hirCompiler) findDestructuredBindingType(pat *ast.Node, srcType, targetName string, sf *ast.SourceFile) string {
	if pat == nil {
		return ""
	}
	switch pat.Kind {
	case ast.KindIdentifier:
		if pat.Text() == targetName || strings.HasSuffix(targetName, "."+pat.Text()) {
			return srcType
		}
	case ast.KindArrayBindingPattern:
		for i, el := range pat.AsBindingPattern().Elements.Nodes {
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.Name() == nil {
				continue
			}
			elT := resolveIndexedSlotType(srcType, i)
			if be.Initializer != nil {
				elT = removeUndefinedUnion(elT)
			}
			if found := c.findDestructuredBindingType(be.Name(), elT, targetName, sf); found != "" {
				return found
			}
		}
	case ast.KindObjectBindingPattern:
		for _, el := range pat.AsBindingPattern().Elements.Nodes {
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.Name() == nil {
				continue
			}
			propKey := ""
			if be.PropertyName != nil {
				propKey, _ = schema.SafePropNameText(be.PropertyName)
			} else if be.Name().Kind == ast.KindIdentifier {
				propKey = be.Name().Text()
			}
			fT, _ := c.resolveMemberField(srcType, propKey)
			if be.Initializer != nil {
				fT = removeUndefinedUnion(fT)
			}
			if found := c.findDestructuredBindingType(be.Name(), fT, targetName, sf); found != "" {
				return found
			}
		}
	}
	return ""
}

func paramName(pd *ast.ParameterDeclaration) string {
	if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
		return pd.Name().Text()
	}
	return "__param"
}

func paramNameAt(pd *ast.ParameterDeclaration, idx int) string {
	if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
		return pd.Name().Text()
	}
	return fmt.Sprintf("__param_%d", idx)
}

func (c *hirCompiler) inferStaticInitType(sf *ast.SourceFile, node *ast.Node, typeSubst map[string]string) string {
	if node == nil {
		return ""
	}
	if sf == nil {
		sf = ast.GetSourceFileOfNode(node)
	}
	// Delegate to the single canonical HIR expression type inferencer via a lightweight synthetic scope
	// so static/field/parameter initializers never drift from expression lowering!
	synthFn := &hirFnBuild{
		file:      sf,
		typeSubst: typeSubst,
	}
	synthScope := newHirScope(nil, synthFn, false)
	return c.inferExprHirType(node, synthScope)
}

func (c *hirCompiler) resolveParamOrVarType(typeNode, initNode, declNode *ast.Node, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) string {
	if typeNode != nil {
		return c.resolveTypeNode(typeNode, typeSubst, 0)
	}
	if initNode != nil {
		if t := c.inferStaticInitType(ast.GetSourceFileOfNode(initNode), initNode, typeSubst); t != "" {
			return t
		}
	}
	if declNode != nil {
		if t := c.check.GetTypeAtLocation(declNode); t != nil {
			res := c.resolveCheckerType(t, checkerSubst, 0)
			if res != "unknown" {
				return res
			}
		}
	}
	if initNode != nil {
		if t := c.check.GetTypeAtLocation(initNode); t != nil {
			return c.resolveCheckerType(t, checkerSubst, 0)
		}
	}
	return "unknown"
}

func (c *hirCompiler) populateFuncHeadersOnly(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateFuncHeadersOnly(sf, bodyStmts, sub)
			}
		case ast.KindClassDeclaration:
			cd := stmt.AsClassDeclaration()
			isAmbCls := schema.IsAmbientNode(stmt)
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 && cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if !schema.HasStaticModifier(m) || m.Name() == nil || (m.Body() == nil && !isAmbCls) {
						continue
					}
					switch m.Kind {
					case ast.KindMethodDeclaration:
						md := m.AsMethodDeclaration()
						if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
							continue
						}
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(md.Name())); mSym != nil {
							if hf, ok := c.fnBySym[mSym]; ok && hf != nil && len(hf.Params) == 0 && hf.ReturnType == "" {
								for i, p := range schema.RuntimeParamNodes(md.Parameters) {
									pd := p.AsParameterDeclaration()
									pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, nil, nil)
									if pd.QuestionToken != nil || pd.Initializer != nil {
										pt = types.AddUndefinedUnion(pt)
									}
									pName := paramNameAt(pd, i)
									hf.Params = append(hf.Params, schema.Param{
										Name:     pName,
										Type:     pt,
										Optional: pd.QuestionToken != nil || pd.Initializer != nil,
										NoEscape: hasNoEscapeParamMarker(sf, m, p, pName),
										Span:     schema.NodeSpan(sf, p),
									})
								}
								if md.Type != nil {
									hf.ReturnType = c.resolveTypeNode(md.Type, nil, 0)
								}
							}
						}
					case ast.KindGetAccessor:
						ga := m.AsGetAccessorDeclaration()
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ga.Name())); mSym != nil {
							if hf := c.staticGetterBySym[mSym]; hf != nil && hf.ReturnType == "" {
								if ga.Type != nil {
									hf.ReturnType = c.resolveTypeNode(ga.Type, nil, 0)
								}
							}
						}
					case ast.KindSetAccessor:
						sa := m.AsSetAccessorDeclaration()
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(sa.Name())); mSym != nil {
							if hf := c.staticSetterBySym[mSym]; hf != nil && len(hf.Params) == 0 {
								for i, p := range schema.RuntimeParamNodes(sa.Parameters) {
									pd := p.AsParameterDeclaration()
									pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, nil, nil)
									if pd.QuestionToken != nil || pd.Initializer != nil {
										pt = types.AddUndefinedUnion(pt)
									}
									pName := paramNameAt(pd, i)
									hf.Params = append(hf.Params, schema.Param{
										Name:     pName,
										Type:     pt,
										Optional: pd.QuestionToken != nil || pd.Initializer != nil,
										NoEscape: hasNoEscapeParamMarker(sf, m, p, pName),
										Span:     schema.NodeSpan(sf, p),
									})
								}
								hf.ReturnType = "void"
							}
						}
					}
				}
			}
		case ast.KindFunctionDeclaration:
			fd := stmt.AsFunctionDeclaration()
			if fd.Body == nil || (fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0) {
				continue
			}
			var hf *schema.Function
			if fd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				hf = c.fnBySym[sym]
			} else {
				hf = c.anonFnByNode[stmt]
			}
			if hf == nil {
				continue
			}
			c.populateFuncHeader(sf, stmt, hf, nil, nil)
		}
	}
}

func (c *hirCompiler) populateGlobalHeadersOnly(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string, explicitOnly bool) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateGlobalHeadersOnly(sf, bodyStmts, sub, explicitOnly)
			}
		case ast.KindVariableStatement:
			vs := stmt.AsVariableStatement()
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				if explicitOnly && vd.Type == nil {
					continue
				}
				if !explicitOnly && vd.Type != nil {
					continue
				}
				var visitPat func(pat *ast.Node)
				visitPat = func(pat *ast.Node) {
					if pat == nil {
						return
					}
					switch pat.Kind {
					case ast.KindIdentifier:
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
						if g := c.globalDecls[sym]; g != nil && g.Type == "" {
							c.ensureGlobalType(g)
						}
					case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
						for _, el := range pat.AsBindingPattern().Elements.Nodes {
							if el.Kind == ast.KindBindingElement {
								visitPat(el.AsBindingElement().Name())
							}
						}
					}
				}
				visitPat(vd.Name())
			}
		case ast.KindClassDeclaration:
			cd := stmt.AsClassDeclaration()
			if cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m.Kind == ast.KindPropertyDeclaration && schema.HasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if explicitOnly && pd.Type == nil {
							continue
						}
						if !explicitOnly && pd.Type != nil {
							continue
						}
						if pd.Name() != nil {
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
								if g := c.globalDecls[mSym]; g != nil && g.Type == "" {
									c.ensureGlobalType(g)
								}
							}
						}
					}
				}
			}
		case ast.KindExportAssignment:
			if explicitOnly {
				continue
			}
			ea := stmt.AsExportAssignment()
			if g := c.exportAssignByNode[stmt]; g != nil && g.Type == "" && ea.Expression != nil {
				c.ensureGlobalType(g)
			}
		}
	}
}

func isMarkerIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func leadingTriviaSlice(text string, pos, limit int) string {
	if pos < 0 {
		pos = 0
	}
	if limit > len(text) {
		limit = len(text)
	}
	if pos >= limit {
		return ""
	}
	i := pos
	for i < limit {
		ch := text[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		if ch == '/' && i+1 < limit {
			if text[i+1] == '/' {
				i += 2
				for i < limit && text[i] != '\n' && text[i] != '\r' {
					i++
				}
				continue
			}
			if text[i+1] == '*' {
				i += 2
				for i+1 < limit && !(text[i] == '*' && text[i+1] == '/') {
					i++
				}
				if i+1 < limit {
					i += 2
				} else {
					i = limit
				}
				continue
			}
		}
		break
	}
	return text[pos:i]
}

func triviaHasNoEscapeTag(trivia string, paramName string, requireParamName bool) bool {
	if !strings.Contains(trivia, "@no_escape") {
		return false
	}
	checkComment := func(body string) bool {
		search := body
		for {
			idx := strings.Index(search, "@no_escape")
			if idx < 0 {
				return false
			}
			beforeOk := idx == 0 || !isMarkerIdentByte(search[idx-1])
			afterIdx := idx + len("@no_escape")
			afterOk := afterIdx >= len(search) || !isMarkerIdentByte(search[afterIdx])
			if beforeOk && afterOk {
				if !requireParamName {
					return true
				}
				rest := search[afterIdx:]
				j := 0
				for j < len(rest) && (rest[j] == ' ' || rest[j] == '\t') {
					j++
				}
				k := j
				for k < len(rest) && isMarkerIdentByte(rest[k]) {
					k++
				}
				if k > j && rest[j:k] == paramName {
					return true
				}
			}
			search = search[afterIdx:]
		}
	}
	i := 0
	for i < len(trivia) {
		if trivia[i] == '/' && i+1 < len(trivia) {
			if trivia[i+1] == '/' {
				start := i + 2
				i += 2
				for i < len(trivia) && trivia[i] != '\n' && trivia[i] != '\r' {
					i++
				}
				if checkComment(trivia[start:i]) {
					return true
				}
				continue
			}
			if trivia[i+1] == '*' {
				start := i + 2
				i += 2
				for i+1 < len(trivia) && !(trivia[i] == '*' && trivia[i+1] == '/') {
					i++
				}
				end := i
				if i+1 < len(trivia) {
					i += 2
				} else {
					i = len(trivia)
				}
				if checkComment(trivia[start:end]) {
					return true
				}
				continue
			}
		}
		i++
	}
	return false
}

// hasNoEscapeParamMarker reports whether a parameter carries a `/* @no_escape */` / `/** @no_escape */`
// comment marker before the parameter or its type annotation, or a `/** @no_escape <paramName> */`
// JSDoc tag on the enclosing function/method declaration.
func hasNoEscapeParamMarker(sf *ast.SourceFile, fnNode *ast.Node, paramNode *ast.Node, paramName string) bool {
	if sf == nil || paramNode == nil {
		return false
	}
	text := sf.Text()
	if triviaHasNoEscapeTag(leadingTriviaSlice(text, paramNode.Pos(), paramNode.End()), paramName, false) {
		return true
	}
	if paramNode.Kind == ast.KindParameter {
		pd := paramNode.AsParameterDeclaration()
		if pd.Type != nil && triviaHasNoEscapeTag(leadingTriviaSlice(text, pd.Type.Pos(), pd.Type.End()), paramName, false) {
			return true
		}
	}
	if fnNode != nil && paramName != "" {
		if triviaHasNoEscapeTag(leadingTriviaSlice(text, fnNode.Pos(), fnNode.End()), paramName, true) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) populateFuncHeader(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.fnHeaderDone[hf.ID] {
		return
	}
	c.fnHeaderDone[hf.ID] = true
	fd := stmt.AsFunctionDeclaration()
	for i, p := range schema.RuntimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		if pd.DotDotDotToken != nil {
			c.addError("r01-unsupported-rest", "r01-parameters", "types",
				"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
		}
		pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = types.AddUndefinedUnion(pt)
		}
		pName := paramNameAt(pd, i)
		if hf.IsAbi && !c.isAbiSafeType(pt) {
			c.addError("r04-abi-illegal-type", "r04-abi", "types",
				fmt.Sprintf("@abi function '%s' parameter '%s' cannot have non-ABI-safe type '%s'", hf.Name, pName, pt), sf, p)
		}
		hf.Params = append(hf.Params, schema.Param{
			Name:     pName,
			Type:     pt,
			Optional: pd.QuestionToken != nil || pd.Initializer != nil,
			NoEscape: hasNoEscapeParamMarker(sf, stmt, p, pName),
			Span:     schema.NodeSpan(sf, p),
		})
	}
	if fd.Type != nil {
		hf.ReturnType = c.resolveTypeNode(fd.Type, typeSubst, 0)
		if hf.IsAbi && hf.ReturnType != "void" && !c.isAbiSafeType(hf.ReturnType) {
			c.addError("r04-abi-illegal-type", "r04-abi", "types",
				fmt.Sprintf("@abi function '%s' cannot return non-ABI-safe type '%s'", hf.Name, hf.ReturnType), sf, fd.Type)
		}
	} else {
		hf.ReturnType = "" // infer exact fixed-width return type from lowered body (NEVER erase i32/i8 to f64!)
	}

	// Extract `@system` ECS Query metadata directly from typed AST
	if hf.Kind == "ecs_system" {
		c.extractEcsSystemMeta(sf, stmt, hf)
	}
	// Extract `@gpu_kernel` GPU bindings & workgroupSize directly from typed AST
	if hf.Kind == "gpu_kernel" {
		c.extractGpuKernelMeta(sf, stmt, hf)
	}
}

func (c *hirCompiler) extractEcsSystemMeta(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function) {
	c.extractEcsSystemMetaV2(sf, stmt, hf)
}

func (c *hirCompiler) intersectHirTypes(a, b string, depth int) string {
	if depth > 16 {
		return a
	}
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if a == "never" || b == "never" {
		return "never"
	}
	if a == "unknown" {
		return b
	}
	if b == "unknown" {
		return a
	}
	if a == b {
		return a
	}
	aParts := types.SplitUnionTopLevel(a)
	bParts := types.SplitUnionTopLevel(b)
	if len(aParts) > 1 || len(bParts) > 1 {
		var kept []string
		for _, ap := range aParts {
			for _, bp := range bParts {
				inter := c.intersectHirTypes(ap, bp, depth+1)
				if inter != "" && inter != "never" {
					kept = append(kept, inter)
				}
			}
		}
		if len(kept) == 0 {
			return "never"
		}
		return types.CanonicalUnion(kept)
	}
	if a == "Function" && c.isCallableTypeString(b) {
		return b
	}
	if b == "Function" && c.isCallableTypeString(a) {
		return a
	}
	if c.isEmptyOrTopObject(a) {
		if b == "null" || b == "undefined" || b == "void" {
			return "never"
		}
		return b
	}
	if c.isEmptyOrTopObject(b) {
		if a == "null" || a == "undefined" || a == "void" {
			return "never"
		}
		return a
	}
	isPrim := func(t string) bool {
		return prelude.ScalarTypes[t] || t == "string" || t == "bigint" || t == "null" || t == "undefined" || t == "void"
	}
	if isPrim(a) || isPrim(b) {
		if a == b {
			return a
		}
		return "never"
	}
	if tdA, tdB := c.typeByID[a], c.typeByID[b]; tdA != nil && tdB != nil {
		if c.isSubclassOf(tdA, tdB) {
			return a
		}
		if c.isSubclassOf(tdB, tdA) {
			return b
		}
		// Intersect compatible object/interface fields recursively; conflicting scalar fields become `never`.
		c.ensureTypePopulated(tdA)
		c.ensureTypePopulated(tdB)
		seen := map[string]int{}
		var fields []schema.Field
		for _, f := range tdA.Fields {
			seen[f.Name] = len(fields)
			fields = append(fields, f)
		}
		for _, f := range tdB.Fields {
			if idx, ok := seen[f.Name]; ok {
				prevRO := fields[idx].Readonly
				prevOpt := fields[idx].Optional
				mergedT := c.intersectHirTypes(fields[idx].Type, f.Type, depth+1)
				fields[idx] = f
				fields[idx].Type = mergedT
				fields[idx].Optional = prevOpt && f.Optional
				if prevRO {
					fields[idx].Readonly = true
				}
			} else {
				seen[f.Name] = len(fields)
				fields = append(fields, f)
			}
		}
		var methods []schema.MethodSlot
		seenM := map[string]int{}
		for _, m := range tdA.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
				continue
			}
			seenM[m.Kind+":"+m.Name] = len(methods)
			methods = append(methods, m)
		}
		for _, m := range tdB.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
				continue
			}
			mk := m.Kind + ":" + m.Name
			if mIdx, exists := seenM[mk]; !exists {
				seenM[mk] = len(methods)
				methods = append(methods, m)
			} else {
				prev := &methods[mIdx]
				prev.Optional = prev.Optional && m.Optional
				mergedRet := c.intersectHirTypes(prev.ReturnType, m.ReturnType, depth+1)
				if len(prev.ParamTypes) != len(m.ParamTypes) || (prev.ReturnType != "" && m.ReturnType != "" && prev.ReturnType != "never" && m.ReturnType != "never" && mergedRet == "never") {
					prev.ReturnType = "never"
				} else if mergedRet != "" {
					prev.ReturnType = mergedRet
				}
			}
		}
		return c.internStructLitWithMethods(fields, methods)
	}
	if !c.typesCanOverlapNonScalar(a, b) {
		return "never"
	}
	return a
}

func (c *hirCompiler) checkValuePlaneLayoutCycles() {
	// Reject direct or mutual inline containment cycles among @value, @component, and @abi types.
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := map[string]int{}
	reported := map[string]bool{}
	var collectDeps func(t string, out *[]*schema.TypeDecl)
	collectDeps = func(t string, out *[]*schema.TypeDecl) {
		if t == "" {
			return
		}
		for _, part := range types.SplitUnionTopLevel(t) {
			if part == "" || part == "null" || part == "undefined" || prelude.ScalarTypes[part] {
				continue
			}
			if tup := types.ParseTupleTypes(part); len(tup) > 0 {
				for _, el := range tup {
					collectDeps(el, out)
				}
				continue
			}
			for base := c.readonlyViewBase[part]; base != "" && base != part; base = c.readonlyViewBase[part] {
				part = base
			}
			if dep := c.typeByID[part]; dep != nil && (dep.Kind == "value" || dep.Kind == "component" || dep.IsAbi) {
				*out = append(*out, dep)
			}
		}
	}
	var dfs func(td *schema.TypeDecl) bool
	dfs = func(td *schema.TypeDecl) bool {
		if td == nil {
			return false
		}
		switch state[td.ID] {
		case visiting:
			return true
		case visited:
			return false
		}
		state[td.ID] = visiting
		hasCycle := false
		for _, f := range td.Fields {
			if f.Static {
				continue
			}
			var deps []*schema.TypeDecl
			collectDeps(f.Type, &deps)
			for _, dep := range deps {
				if state[dep.ID] == visiting || dfs(dep) {
					hasCycle = true
				}
			}
		}
		state[td.ID] = visited
		if hasCycle && !reported[td.ID] {
			reported[td.ID] = true
			code := "r01-value-nonvalue"
			rule := "r01-values"
			if td.Kind == "component" {
				code = "r10-component-nonvalue"
			} else if td.IsAbi && td.Kind != "value" {
				code = "r04-abi-illegal-type"
				rule = "r04-abi"
			}
			c.appendDiag(schema.Diagnostic{
				Code:     code,
				RuleID:   rule,
				Phase:    "types",
				Severity: "error",
				Message:  fmt.Sprintf("recursive inline value layout cycle detected for '%s'", td.Name),
				Span:     td.Span,
			})
		}
		return hasCycle
	}
	for _, td := range c.types {
		if td.Kind == "value" || td.Kind == "component" || td.IsAbi {
			dfs(td)
		}
	}
}

func (c *hirCompiler) extractGpuKernelMeta(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function) {
	c.extractGpuKernelMetaV3(sf, stmt, hf)
}
