// SPDX-License-Identifier: Apache-2.0
// Indexed element access, constructor `new` expressions, and setter increment/decrement lowering.
package hir

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) resolveElemAccessType(baseType string, constIdx int, hasConstIdx bool) (string, bool, bool, bool, bool) {
	clean := types.RemoveNullishUnion(baseType)
	if clean == "" || clean == "unknown" {
		return "unknown", false, false, false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	var armElems []string
	isIndexed := false
	hasArray := false
	hasString := false
	hasRecord := false
	allArmsResolved := len(parts) > 0
	for _, arm := range parts {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if elem, ok := types.ParseGenericArg(arm, "Array"); ok {
			isIndexed = true
			hasArray = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ReadonlyArray"); ok {
			isIndexed = true
			hasArray = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ReadSpan"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "Span"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ReadScratchSpan"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ScratchSpan"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "StorageReadBuffer"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "StorageBuffer"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "WorkgroupShared"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "BindlessBuffers"); ok {
			isIndexed = true
			armElems = append(armElems, "StorageBuffer<"+elem+">")
		} else if elem, ok := types.ParseGenericArg(arm, "BindlessTextures2D"); ok {
			isIndexed = true
			armElems = append(armElems, "GpuTexture2D<"+elem+">")
		} else if elem, _, ok := types.ParseTwoGenericArgs(arm, "FixedArray"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := prelude.TypedArrayViewElem(arm); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if arm == "string" {
			isIndexed = true
			hasString = true
			armElems = append(armElems, "string")
		} else if tup, _, isTup := types.ParseTupleOrEmpty(arm); isTup {
			isIndexed = true
			if len(tup) == 0 {
				armElems = append(armElems, "undefined")
			} else if hasConstIdx && constIdx >= 0 && constIdx < len(tup) {
				armElems = append(armElems, tup[constIdx])
			} else if hasConstIdx {
				armElems = append(armElems, "undefined")
			} else {
				armElems = append(armElems, tup...)
			}
		} else if _, _, isRec := types.ParseTwoGenericArgs(arm, "Record"); isRec {
			hasRecord = true
			allArmsResolved = false
		} else {
			allArmsResolved = false
		}
	}
	if allArmsResolved && len(armElems) > 0 {
		return types.CanonicalUnion(armElems), isIndexed, hasArray, hasString, hasRecord
	}
	return "unknown", isIndexed, hasArray, hasString, hasRecord
}

func extractAllArrayElemUnion(t string) ([]string, string, bool, bool) {
	clean := types.RemoveNullishUnion(t)
	if clean == "" || clean == "unknown" {
		return nil, "", false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	if len(parts) == 0 {
		return nil, "", false, false
	}
	var elems []string
	hasRO := false
	for _, p := range parts {
		if el, isRO, ok := types.ParseArrayLikeElem(p); ok {
			elems = append(elems, el)
			if isRO {
				hasRO = true
			}
		} else {
			return nil, "", false, false
		}
	}
	return elems, types.CanonicalUnion(elems), hasRO, true
}

func allArmsIndexableLength(t string) (bool, bool) {
	clean := types.RemoveNullishUnion(t)
	if clean == "" || clean == "unknown" {
		return false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	if len(parts) == 0 {
		return false, false
	}
	allIndexable := true
	allStrings := true
	for _, p := range parts {
		if p == "string" {
			allIndexable = false
			continue
		}
		allStrings = false
		if _, ok := types.ExtractIndexableElem(p); ok || len(types.ParseTupleTypes(p)) > 0 || p == "[]" || p == "ro:[]" {
			continue
		}
		allIndexable = false
	}
	return allIndexable, allStrings
}

func (c *hirCompiler) validateElemWrite(lhs *schema.Expr, op, rhsType string, isShiftAssign, isBitAssign bool, sf *ast.SourceFile, lhsNode, rhsNode *ast.Node) {
	if lhs == nil || lhs.Receiver == nil {
		c.validateAssignOpScalars(op, "", rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
		return
	}
	constIdx := -1
	hasConstIdx := false
	if len(lhs.Args) > 0 && lhs.Args[0] != nil && lhs.Args[0].Kind == "int_lit" {
		if n, err := strconv.Atoi(lhs.Args[0].IntVal); err == nil {
			constIdx = n
			hasConstIdx = true
		}
	}
	parts := types.SplitUnionTopLevel(types.RemoveNullishUnion(lhs.Receiver.Type))
	checkedAny := false
	for _, arm := range parts {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if types.IsReadOnlyIndexableType(arm) {
			c.addError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot write element into read-only view '%s'", arm), sf, lhsNode)
			continue
		}
		if tup := types.ParseTupleTypes(arm); len(tup) > 0 && !hasConstIdx {
			for _, slotT := range tup {
				if slotT != "" && slotT != "unknown" {
					checkedAny = true
					if op == "=" && c.isUnsafeScalarDowncast(slotT, rhsType, 0) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("cannot write '%s' into tuple slot expecting '%s'", rhsType, slotT), sf, rhsNode)
					} else {
						c.validateAssignOpScalars(op, slotT, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
					}
				}
			}
			continue
		}
		if len(parts) > 1 {
			armElem, isIdx, _, _, _ := c.resolveElemAccessType(arm, constIdx, hasConstIdx)
			if isIdx && armElem != "" && armElem != "unknown" {
				checkedAny = true
				if op == "=" && c.isUnsafeScalarDowncast(armElem, rhsType, 0) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot write '%s' into container arm expecting '%s'", rhsType, armElem), sf, rhsNode)
				} else {
					c.validateAssignOpScalars(op, armElem, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
				}
			}
		}
	}
	if checkedAny {
		return
	}
	c.validateAssignOpScalars(op, lhs.Type, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
}

func (c *hirCompiler) lowerElemAccess(node *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	return c.lowerElemAccessWithRecv(node, scope, sp, nil, false)
}

func (c *hirCompiler) lowerElemAccessWithRecv(node *ast.Node, scope *hirScope, sp schema.Span, recvOverride *schema.Expr, outerChainGuarded bool) *schema.Expr {
	ea := node.AsElementAccessExpression()
	sf := scope.fn.file
	var recv *schema.Expr
	if recvOverride != nil {
		recv = recvOverride
	} else {
		recv = c.lowerExpr(ea.Expression, "", scope)
	}
	optional := !outerChainGuarded && (ea.QuestionDotToken != nil || ast.IsOptionalChain(node))
	baseType := recv.Type
	if optional {
		baseType = types.RemoveNullishUnion(baseType)
	}
	baseType = c.narrowUnionTypeByCFA(baseType, ea.Expression, scope.fn.typeSubst, scope.fn.checkerSubst)
	if optional && (baseType == "" || baseType == "never" || baseType == "null" || baseType == "undefined") {
		return &schema.Expr{
			Kind: "seq",
			Type: "undefined",
			Args: []*schema.Expr{recv, {Kind: "undef", Type: "undefined", Span: sp}},
			Span: sp,
		}
	}
	if recvOverride == nil && !optional && types.RemoveNullishUnion(recv.Type) != recv.Type && c.symMayBeMutatedByInterveningCall(ea.Expression) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot index nullable captured/global '%s' after an intervening call; re-check nullability or bind to a local const", recv.Type), sf, node)
	}
	idxHint := "i32"
	if c.isBindlessType(baseType) {
		idxHint = "u32"
	}
	idx := c.lowerExpr(ea.ArgumentExpression, idxHint, scope)
	c.validateGpuV3BindlessIndex(baseType, idx, sf, ea.ArgumentExpression)
	constIdx := -1
	hasConstIdx := false
	if idx.Kind == "int_lit" {
		if n, err := strconv.Atoi(idx.IntVal); err == nil {
			constIdx = n
			hasConstIdx = true
		}
	}
	resType, isIndexedContainer, hasArray, hasString, hasRecord := c.resolveElemAccessType(baseType, constIdx, hasConstIdx)
	if hasArray {
		scope.fn.effects["managed_ref"] = true
	}
	if baseType == "string" {
		if idx.Type != "" && idx.Type != "unknown" {
			if _, isInt := prelude.IntScalars[idx.Type]; !isInt {
				c.addError("r01-d-index-type", "r01-indexing", "types",
					fmt.Sprintf("string index must be an integer scalar, got '%s'", idx.Type), sf, ea.ArgumentExpression)
			}
		}
		if !optional {
			scope.fn.effects["alloc"] = true
			scope.fn.effects["managed_ref"] = true
			return &schema.Expr{Kind: "str_op", Op: "index", Type: "string", Receiver: recv, Args: []*schema.Expr{idx}, Span: sp}
		}
	} else if hasString {
		scope.fn.effects["alloc"] = true
		scope.fn.effects["managed_ref"] = true
	}
	if hasRecord {
		c.addError("r01-forbid-indexed-write", "r01-dynamic", "types",
			"dynamic indexed property access on Record<K, V> is forbidden in tsfg; use Map<K, V>", sf, node)
	} else if !isIndexedContainer && idx.Type == "string" {
		c.addError("r01-forbid-indexed-write", "r01-dynamic", "types",
			"dynamic string-keyed property indexing is forbidden in tsfg; use Map<K, V> or fixed field access", sf, node)
	}
	if isIndexedContainer && idx.Type != "" && idx.Type != "unknown" {
		if _, isInt := prelude.IntScalars[idx.Type]; !isInt {
			c.addError("r01-d-index-type", "r01-indexing", "types",
				fmt.Sprintf("container element index must be an integer scalar, got '%s'", idx.Type), sf, ea.ArgumentExpression)
		}
	}
	if resType == "unknown" {
		resType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), scope.fn.checkerSubst, 0)
	}
	if c.isManagedRefType(resType) {
		scope.fn.effects["managed_ref"] = true
	}
	kind := "elem_get"
	if optional {
		kind = "opt_elem"
		resType = types.AddUndefinedUnion(resType)
	} else {
		resType = c.narrowNullishByCFA(node, resType)
	}
	return &schema.Expr{Kind: kind, Type: resType, Receiver: recv, Args: []*schema.Expr{idx}, Optional: optional, Span: sp}
}

func (c *hirCompiler) resolveNewClassID(node *ast.Node, scope *hirScope) string {
	ne := node.AsNewExpression()
	fb := scope.fn
	sym := c.resolveStaticClassAliasSym(ne.Expression, 0)
	if classDecl, ok := c.classDecls[sym]; ok {
		cd := classDecl.AsClassDeclaration()
		if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
			var strArgs []string
			var chkArgs []*checker.Type
			ct := c.check.GetTypeAtLocation(node)
			chkArgs = c.check.TSFGTypeArguments(ct)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) > 0 {
				chkArgs = nil
				for _, ta := range ne.TypeArguments.Nodes {
					strArgs = append(strArgs, c.resolveTypeNode(ta, fb.typeSubst, 0))
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
				strArgs, chkArgs = c.fillDefaultTypeArgs(cd.TypeParameters.Nodes, strArgs, chkArgs, fb.typeSubst, fb.checkerSubst)
			} else {
				// Start from checker's constructed type args, then refine with exact fixed-width HIR types from constructor arguments!
				for _, ta := range chkArgs {
					strArgs = append(strArgs, c.resolveCheckerType(ta, fb.checkerSubst, 0))
				}
				if len(strArgs) < len(cd.TypeParameters.Nodes) {
					grown := make([]string, len(cd.TypeParameters.Nodes))
					copy(grown, strArgs)
					strArgs = grown
				}
				inferred := map[string]string{}
				if ne.Arguments != nil {
					type extendsStep struct {
						childCD  *ast.ClassDeclaration
						parentCD *ast.ClassDeclaration
						extNode  *ast.ExpressionWithTypeArguments
					}
					var chain []extendsStep
					curCD := cd
					var ctorParams []*ast.Node
					for depth := 0; depth < 16 && curCD != nil; depth++ {
						if curCD.Members != nil {
							for _, m := range curCD.Members.Nodes {
								if m.Kind == ast.KindConstructor && m.AsConstructorDeclaration().Parameters != nil {
									ctorParams = m.AsConstructorDeclaration().Parameters.Nodes
									break
								}
							}
						}
						if len(ctorParams) > 0 || curCD.HeritageClauses == nil {
							break
						}
						var nextCD *ast.ClassDeclaration
						var nextExt *ast.ExpressionWithTypeArguments
						for _, hc := range curCD.HeritageClauses.Nodes {
							h := hc.AsHeritageClause()
							if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
								ext := h.Types.Nodes[0].AsExpressionWithTypeArguments()
								if ext != nil && ext.Expression != nil {
									bSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ext.Expression))
									if bSym != nil {
										if bDecl, ok := c.classDecls[bSym]; ok && bDecl != nil {
											nextCD = bDecl.AsClassDeclaration()
											nextExt = ext
										} else if bSym.ValueDeclaration != nil && bSym.ValueDeclaration.Kind == ast.KindClassDeclaration {
											nextCD = bSym.ValueDeclaration.AsClassDeclaration()
											nextExt = ext
										}
									}
								}
							}
						}
						if nextCD == nil {
							break
						}
						chain = append(chain, extendsStep{childCD: curCD, parentCD: nextCD, extNode: nextExt})
						curCD = nextCD
					}
					if len(ctorParams) > 0 && curCD != nil && curCD.TypeParameters != nil {
						curTpIdx := map[string]int{}
						for i, tp := range curCD.TypeParameters.Nodes {
							if tp.Name() != nil {
								curTpIdx[tp.Name().Text()] = i
							}
						}
						curBound := map[string]string{}
						paramIdx := 0
						for _, a := range ne.Arguments.Nodes {
							if paramIdx >= len(ctorParams) {
								break
							}
							if a.Kind == ast.KindSpreadElement {
								spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
								if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
									for _, se := range sTuple {
										if paramIdx >= len(ctorParams) {
											break
										}
										if pd := ctorParams[paramIdx].AsParameterDeclaration(); pd.Type != nil {
											c.unifyTypePattern(pd.Type, se, curTpIdx, curBound)
										}
										paramIdx++
									}
								} else if sElems := spreadElemTypes(spType); len(sElems) > 0 {
									seUnion := types.CanonicalUnion(sElems)
									for j := paramIdx; j < len(ctorParams); j++ {
										if pd := ctorParams[j].AsParameterDeclaration(); pd.Type != nil {
											c.unifyTypePattern(pd.Type, seUnion, curTpIdx, curBound)
										}
									}
									paramIdx = len(ctorParams)
								}
								continue
							}
							pd := ctorParams[paramIdx].AsParameterDeclaration()
							if pd.Type != nil {
								c.unifyTypePattern(pd.Type, c.inferExprHirType(a, scope), curTpIdx, curBound)
							}
							paramIdx++
						}
						for stepIdx := len(chain) - 1; stepIdx >= 0; stepIdx-- {
							st := chain[stepIdx]
							childTpIdx := map[string]int{}
							if st.childCD.TypeParameters != nil {
								for i, tp := range st.childCD.TypeParameters.Nodes {
									if tp.Name() != nil {
										childTpIdx[tp.Name().Text()] = i
									}
								}
							}
							childBound := map[string]string{}
							if st.parentCD.TypeParameters != nil && st.extNode != nil && st.extNode.TypeArguments != nil {
								for j, btp := range st.parentCD.TypeParameters.Nodes {
									if btp.Name() == nil || j >= len(st.extNode.TypeArguments.Nodes) {
										continue
									}
									if boundVal, ok := curBound[btp.Name().Text()]; ok {
										c.unifyTypePattern(st.extNode.TypeArguments.Nodes[j], boundVal, childTpIdx, childBound)
									}
								}
							}
							curBound = childBound
						}
						for i, tp := range cd.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							name := tp.Name().Text()
							if refined, ok := curBound[name]; ok && refined != "" && refined != "unknown" {
								strArgs[i] = refined
								inferred[name] = refined
							}
						}
					}
				}
				// Apply declared DefaultType for un-inferred type parameters even when parens are omitted (`new DefPair`)!
				localSubst := map[string]string{}
				for k, v := range fb.typeSubst {
					localSubst[k] = v
				}
				for i, tp := range cd.TypeParameters.Nodes {
					if tp.Name() == nil {
						continue
					}
					name := tp.Name().Text()
					if _, wasInferred := inferred[name]; !wasInferred {
						if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							strArgs[i] = c.resolveTypeNode(def, localSubst, 0)
						}
					}
					localSubst[name] = strArgs[i]
				}
			}
			if fb.checkerSubst != nil {
				subChk := make([]*checker.Type, len(chkArgs))
				for i, a := range chkArgs {
					if rep, okR := fb.checkerSubst[a]; okR && rep != nil {
						subChk[i] = rep
					} else {
						subChk[i] = a
					}
				}
				chkArgs = subChk
			}
			litSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, ne.TypeArguments, chkArgs)
			return c.monomorphizeClass(sym, classDecl, strArgs, chkArgs, litSubst)
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID
		}
	}
	return ""
}

func (c *hirCompiler) lowerNewExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	ne := node.AsNewExpression()
	fb := scope.fn

	// Handle `new Map<K, V>()` and `new Set<T>()`
	newCallee := ne.Expression
	for newCallee != nil && newCallee.Kind == ast.KindParenthesizedExpression {
		newCallee = newCallee.AsParenthesizedExpression().Expression
	}
	if newCallee != nil && newCallee.Kind == ast.KindIdentifier {
		switch newCallee.Text() {
		case "Proxy", "Function":
			return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
		case "Date", "Promise":
			if c.isUnshadowedUnsupportedGlobal(newCallee, newCallee.Text()) {
				return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
			}
		}
	}
	if newCallee != nil && newCallee.Kind == ast.KindIdentifier && c.isPreludeSymbol(c.resolveSymbol(c.check.GetSymbolAtLocation(newCallee))) {
		cname := newCallee.Text()
		if cname == "Map" {
			fb.effects["alloc"] = true
			t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 2 {
				k := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				v := c.resolveTypeNode(ne.TypeArguments.Nodes[1], fb.typeSubst, 0)
				t = "Map<" + k + "," + v + ">"
			} else if k, v, ok := types.ParseTwoGenericArgs(types.RemoveNullishUnion(expectedType), "Map"); ok {
				t = "Map<" + k + "," + v + ">"
			}
			return &schema.Expr{Kind: "map_op", Op: "new", Type: t, Span: sp}
		}
		if cname == "Set" {
			fb.effects["alloc"] = true
			t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 1 {
				el := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				t = "Set<" + el + ">"
			} else if el, ok := types.ParseGenericArg(types.RemoveNullishUnion(expectedType), "Set"); ok {
				t = "Set<" + el + ">"
			}
			return &schema.Expr{Kind: "set_op", Op: "new", Type: t, Span: sp}
		}
		if cname == "Error" {
			fb.effects["alloc"] = true
			fb.effects["managed_ref"] = true
			errTD := c.ensureBuiltinErrorType(c.resolveSymbol(c.check.GetSymbolAtLocation(newCallee)))
			ctorFn := c.fnByID[errTD.ConstructorID]
			fb.directCalls[errTD.ConstructorID] = true
			args := c.lowerCallArgs(ne.Arguments, ctorFn, 1, scope, sp)
			return &schema.Expr{Kind: "new", Type: errTD.ID, Target: errTD.ConstructorID, OwnerType: errTD.ID, Args: args, Span: sp}
		}
		if res, ok := c.tryLowerP4NewExpr(cname, ne, expectedType, scope, sp); ok {
			return res
		}
	}

	classID := c.resolveNewClassID(node, scope)
	td := c.typeByID[classID]
	if classID == "" || td == nil {
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			"dynamic constructor instantiation is unsupported; construct a concrete class directly", fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	c.ensureTypePopulated(td)
	ctorID := td.ConstructorID
	ctorFn := c.fnByID[ctorID]
	fb.directCalls[ctorID] = true
	if strings.HasPrefix(ctorID, "extern:") {
		fb.effects["host_call"] = true
	}
	if td.Kind == "class" {
		fb.effects["alloc"] = true
	}
	args := c.lowerCallArgs(ne.Arguments, ctorFn, 1, scope, sp)
	return &schema.Expr{Kind: "new", Type: classID, Target: ctorID, OwnerType: classID, Args: args, Span: sp}
}

func (c *hirCompiler) tryLowerSetterIncDec(operand *ast.Node, op string, prefix bool, scope *hirScope, sp schema.Span) *schema.Expr {
	lhsNode := operand
	for lhsNode != nil && lhsNode.Kind == ast.KindParenthesizedExpression {
		lhsNode = lhsNode.AsParenthesizedExpression().Expression
	}
	if lhsNode == nil || lhsNode.Kind != ast.KindPropertyAccessExpression {
		return nil
	}
	pa := lhsNode.AsPropertyAccessExpression()
	prop := c.propAccessMemberName(pa.Name())
	fb := scope.fn
	sf := fb.file
	// Handle `++super.val` / `super.val++`
	if pa.Expression.Kind == ast.KindSuperKeyword {
		if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
			if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
				if setter := c.findMethod(baseTD, prop, "setter"); setter != nil {
					paramT := ""
					if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
						paramT = sFn.Params[1].Type
					} else if len(setter.ParamTypes) > 0 {
						paramT = setter.ParamTypes[0]
					}
					if paramT == "" {
						paramT, _ = c.resolveMemberField(baseTD.ID, prop)
					}
					c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)
					var recvExpr *schema.Expr
					if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
						recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
					} else {
						recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
					}
					var curRead *schema.Expr
					if getter := c.findMethod(baseTD, prop, "getter"); getter != nil {
						if getter.FunctionID != "" {
							fb.directCalls[getter.FunctionID] = true
							if strings.HasPrefix(getter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						getRet := paramT
						if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
							if r := c.ensureFunctionReturnType(gFn); r != "" && r != "void" {
								getRet = r
							}
						} else if getter.ReturnType != "" {
							getRet = getter.ReturnType
						}
						curRead = &schema.Expr{
							Kind: "super_method", Type: getRet, Name: prop, Target: getter.FunctionID,
							OwnerType: baseTD.ID, Receiver: recvExpr, Span: schema.NodeSpan(sf, operand),
						}
					} else {
						if c.checkWriteOnlySetterRead(baseTD.ID, prop, sf, operand) {
							return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
						}
						fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
						curRead = &schema.Expr{
							Kind: "prop_get", Type: fType, Name: prop, OwnerType: baseTD.ID, FieldIndex: fIdx,
							Receiver: recvExpr, Span: schema.NodeSpan(sf, operand),
						}
					}
					c.checkScalarCompat(paramT, curRead.Type, sf, operand)
					c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
					tmpOld := fb.allocTemp("old", paramT, sp)
					oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
					binOp := "+"
					if op == "--" {
						binOp = "-"
					}
					var oneExpr *schema.Expr
					if paramT == "f16" || paramT == "f32" || paramT == "f64" {
						valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
						oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
					} else {
						t := paramT
						if t == "" {
							t = "i32"
						}
						oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
					}
					tmpNew := fb.allocTemp("new", paramT, sp)
					newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
					if setter.FunctionID != "" {
						fb.directCalls[setter.FunctionID] = true
						if strings.HasPrefix(setter.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					resultLocal := oldLocal
					if prefix {
						resultLocal = newLocal
					}
					return &schema.Expr{
						Kind: "seq", Type: paramT, Prefix: prefix,
						Args: []*schema.Expr{
							{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp},
							{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp},
							{Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID, OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{newLocal}, Span: sp},
							resultLocal,
						},
						Span: sp,
					}
				}
			}
		}
		return nil
	}
	propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
	if _, isGlobal := c.globalDecls[propSym]; isGlobal {
		return nil
	}
	// Handle static setter inc/dec (`Vec.s++`, `++Vec.s`, `GenBox.s++`, ambient static accessors)
	if sGetterFn, sSetterFn, sGetterSlot, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
		paramT := ""
		setterID := ""
		if sSetterFn != nil {
			setterID = sSetterFn.ID
			if len(sSetterFn.Params) >= 1 {
				paramT = sSetterFn.Params[0].Type
			}
		} else if sSetterSlot != nil {
			setterID = sSetterSlot.FunctionID
			if len(sSetterSlot.ParamTypes) > 0 {
				paramT = sSetterSlot.ParamTypes[0]
			}
		}
		c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)
		var curRead *schema.Expr
		if sGetterFn != nil || sGetterSlot != nil {
			getterID := ""
			getRet := paramT
			if sGetterFn != nil {
				getterID = sGetterFn.ID
				if r := c.ensureFunctionReturnType(sGetterFn); r != "" && r != "void" && r != "unknown" {
					getRet = r
				}
			} else if sGetterSlot != nil {
				getterID = sGetterSlot.FunctionID
				if sGetterSlot.ReturnType != "" {
					getRet = sGetterSlot.ReturnType
				}
			}
			if getterID != "" {
				fb.directCalls[getterID] = true
				if strings.HasPrefix(getterID, "extern:") {
					fb.effects["host_call"] = true
				}
			}
			curRead = &schema.Expr{Kind: "call", Type: getRet, Name: prop, Target: getterID, Span: schema.NodeSpan(sf, operand)}
		} else {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot read write-only static setter property '%s'", prop), sf, operand)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		if curRead.Type != "undefined" {
			c.checkScalarCompat(paramT, curRead.Type, sf, operand)
			c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
		}
		tmpOld := fb.allocTemp("old", paramT, sp)
		oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
		binOp := "+"
		if op == "--" {
			binOp = "-"
		}
		var oneExpr *schema.Expr
		if paramT == "f16" || paramT == "f32" || paramT == "f64" {
			valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
			oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
		} else {
			t := paramT
			if t == "" {
				t = "i32"
			}
			oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
		}
		tmpNew := fb.allocTemp("new", paramT, sp)
		newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
		if setterID != "" {
			fb.directCalls[setterID] = true
			if strings.HasPrefix(setterID, "extern:") {
				fb.effects["host_call"] = true
			}
		}
		resultExpr := oldLocal
		if prefix {
			resultExpr = newLocal
		}
		return &schema.Expr{
			Kind: "seq", Type: paramT, Prefix: prefix,
			Args: []*schema.Expr{
				{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp},
				{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp},
				{Kind: "call", Type: "void", Name: prop, Target: setterID, Args: []*schema.Expr{newLocal}, Span: sp},
				resultExpr,
			},
			Span: sp,
		}
	}
	// Check receiver type statically first before emitting side-effecting expressions
	recvT := c.narrowUnionTypeByCFA(c.inferExprHirType(pa.Expression, scope), pa.Expression, fb.typeSubst, fb.checkerSubst)
	td := c.typeByID[recvT]
	if td == nil {
		// Support union receivers `(A | B).val++` / `++(A | B).val` when any arm has a getter or setter!
		if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvT)); len(unionParts) > 1 {
			anyAccessor := false
			allSetters := true
			allValid := true
			for _, arm := range unionParts {
				armTD := c.typeByID[arm]
				if armTD == nil {
					allValid = false
					break
				}
				c.ensureTypePopulated(armTD)
				hasG := c.findMethod(armTD, prop, "getter") != nil
				hasS := c.findMethod(armTD, prop, "setter") != nil
				if hasG || hasS {
					anyAccessor = true
				}
				if !hasS {
					allSetters = false
				}
				if !hasG && !hasS && schema.FindFieldIndex(armTD, prop) < 0 {
					allValid = false
					break
				}
			}
			if allValid && anyAccessor {
				if c.checkWriteOnlySetterRead(recvT, prop, sf, operand) {
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				c.checkReadonlyPropertyWrite(recvT, prop, pa.Expression, fb, sf, operand)
				c.checkInterveningCallPropWrite(recv, recvT, prop, pa.Expression, sf, operand)
				propT, _ := c.resolveMemberField(recvT, prop)
				for _, arm := range unionParts {
					if armTD := c.typeByID[arm]; armTD != nil {
						armReadT := ""
						armSetT := ""
						if g := c.findMethod(armTD, prop, "getter"); g != nil {
							if g.FunctionID != "" {
								fb.directCalls[g.FunctionID] = true
								if strings.HasPrefix(g.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							if gFn := c.fnByID[g.FunctionID]; gFn != nil {
								armReadT = c.ensureFunctionReturnType(gFn)
							}
							if armReadT == "" || armReadT == "void" || armReadT == "unknown" {
								armReadT = g.ReturnType
							}
						}
						if s := c.findMethod(armTD, prop, "setter"); s != nil {
							if s.FunctionID != "" {
								fb.directCalls[s.FunctionID] = true
								if strings.HasPrefix(s.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							if sFn := c.fnByID[s.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
								armSetT = sFn.Params[1].Type
							} else if len(s.ParamTypes) > 0 {
								armSetT = s.ParamTypes[0]
							}
						}
						if armReadT == "" {
							armReadT, _ = c.resolveMemberField(armTD.ID, prop)
						}
						if armSetT == "" {
							armSetT = armReadT
						}
						if armReadT != "" && armSetT != "" {
							c.checkScalarCompat(armSetT, armReadT, sf, operand)
							c.checkBinaryScalarOperands(op[:1], armReadT, armSetT, sf, operand)
						}
					}
				}
				c.checkBinaryScalarOperands(op[:1], propT, propT, sf, operand)
				tmpRecv := fb.allocTemp("recv", recv.Type, sp)
				recvLocal := &schema.Expr{Kind: "local", Type: recv.Type, Name: tmpRecv, Span: sp}
				recvAssign := &schema.Expr{Kind: "assign", Type: recv.Type, Op: "=", Left: recvLocal, Right: recv, Span: sp}
				curRead := &schema.Expr{Kind: "method_call", Type: propT, Name: prop, OwnerType: recv.Type, Receiver: recvLocal, Span: schema.NodeSpan(sf, operand)}
				tmpOld := fb.allocTemp("old", propT, sp)
				oldLocal := &schema.Expr{Kind: "local", Type: propT, Name: tmpOld, Span: sp}
				oldAssign := &schema.Expr{Kind: "assign", Type: propT, Op: "=", Left: oldLocal, Right: curRead, Span: sp}
				binOp := "+"
				if op == "--" {
					binOp = "-"
				}
				var oneExpr *schema.Expr
				if propT == "f16" || propT == "f32" || propT == "f64" {
					valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, propT)
					oneExpr = &schema.Expr{Kind: "float_lit", Type: propT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
				} else {
					t := propT
					if t == "" {
						t = "i32"
					}
					oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
				}
				tmpNew := fb.allocTemp("new", propT, sp)
				newLocal := &schema.Expr{Kind: "local", Type: propT, Name: tmpNew, Span: sp}
				newAssign := &schema.Expr{Kind: "assign", Type: propT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: propT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp}
				var writeExpr *schema.Expr
				if allSetters {
					writeExpr = &schema.Expr{Kind: "method_call", Type: "void", Name: prop, OwnerType: recv.Type, Receiver: recvLocal, Args: []*schema.Expr{newLocal}, Span: sp}
				} else {
					writeExpr = &schema.Expr{Kind: "prop_set", Type: propT, Op: "=", Name: prop, OwnerType: recv.Type, FieldIndex: -1, Receiver: recvLocal, Right: newLocal, Span: sp}
				}
				resultExpr := oldLocal
				if prefix {
					resultExpr = newLocal
				}
				return &schema.Expr{
					Kind: "seq", Type: propT, Prefix: prefix,
					Args: []*schema.Expr{recvAssign, oldAssign, newAssign, writeExpr, resultExpr},
					Span: sp,
				}
			}
		}
		return nil
	}
	setter := c.findMethod(td, prop, "setter")
	if setter == nil {
		return nil
	}
	recv := c.lowerExpr(pa.Expression, "", scope)
	c.recordWriteEffect(recv, fb)
	c.checkReadonlyPropertyWrite(td.ID, prop, pa.Expression, fb, sf, operand)
	c.checkInterveningCallPropWrite(recv, td.ID, prop, pa.Expression, sf, operand)
	paramT := ""
	if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
		paramT = sFn.Params[1].Type
	} else if len(setter.ParamTypes) > 0 {
		paramT = setter.ParamTypes[0]
	}
	if paramT == "" {
		paramT, _ = c.resolveMemberField(td.ID, prop)
	}
	c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)

	// Evaluate receiver ONCE into temp local, save old value, compute next value, invoke void setter,
	// and yield `newVal` for prefix (`++h.val`) or `oldVal` for postfix (`h.val++`)!
	tmpRecv := fb.allocTemp("recv", td.ID, sp)
	recvLocal := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
	recvAssign := &schema.Expr{Kind: "assign", Type: td.ID, Op: "=", Left: recvLocal, Right: recv, Span: sp}

	var curRead *schema.Expr
	if getter := c.findMethod(td, prop, "getter"); getter != nil {
		if getter.FunctionID != "" {
			fb.directCalls[getter.FunctionID] = true
			if strings.HasPrefix(getter.FunctionID, "extern:") {
				fb.effects["host_call"] = true
			}
		}
		getRet := ""
		if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
			getRet = c.ensureFunctionReturnType(gFn)
		}
		if getRet == "" || getRet == "void" || getRet == "unknown" {
			getRet = getter.ReturnType
		}
		if getRet == "" || getRet == "void" {
			getRet = paramT
		}
		curRead = &schema.Expr{
			Kind: "method_call", Type: getRet, Name: prop, Target: getter.FunctionID,
			OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: recvLocal, Span: schema.NodeSpan(sf, operand),
		}
	} else {
		if c.checkWriteOnlySetterRead(td.ID, prop, sf, operand) {
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		fType, fIdx := c.resolveMemberField(td.ID, prop)
		curRead = &schema.Expr{
			Kind: "prop_get", Type: fType, Name: prop, OwnerType: td.ID, FieldIndex: fIdx,
			Receiver: recvLocal, Span: schema.NodeSpan(sf, operand),
		}
	}
	c.checkScalarCompat(paramT, curRead.Type, sf, operand)
	c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
	tmpOld := fb.allocTemp("old", paramT, sp)
	oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
	oldAssign := &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp}

	binOp := "+"
	if op == "--" {
		binOp = "-"
	}
	var oneExpr *schema.Expr
	if paramT == "f16" || paramT == "f32" || paramT == "f64" {
		valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
		oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
	} else {
		t := paramT
		if t == "" {
			t = "i32"
		}
		oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
	}
	tmpNew := fb.allocTemp("new", paramT, sp)
	newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
	nextVal := &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}
	newAssign := &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: nextVal, Span: sp}

	if setter.FunctionID != "" {
		fb.directCalls[setter.FunctionID] = true
		if strings.HasPrefix(setter.FunctionID, "extern:") {
			fb.effects["host_call"] = true
		}
	}
	setterCall := &schema.Expr{
		Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
		OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recvLocal,
		Args: []*schema.Expr{newLocal}, Span: sp,
	}
	resultExpr := oldLocal
	if prefix {
		resultExpr = newLocal
	}
	return &schema.Expr{
		Kind: "seq", Type: paramT, Prefix: prefix,
		Args: []*schema.Expr{recvAssign, oldAssign, newAssign, setterCall, resultExpr},
		Span: sp,
	}
}
