// SPDX-License-Identifier: Apache-2.0
// Binary, compound-assignment, logical-assignment, and readonly-write validation.
package hir

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func extractUniqueNumericScalarHint(t string) string {
	if (prelude.ScalarTypes[t] && t != "bool") || prelude.IsFixedPointType(t) {
		return t
	}
	parts := types.SplitUnionTopLevel(t)
	if len(parts) <= 1 {
		return ""
	}
	var numMembers []string
	for _, p := range parts {
		if (prelude.ScalarTypes[p] && p != "bool") || prelude.IsFixedPointType(p) {
			numMembers = append(numMembers, p)
		}
	}
	if len(numMembers) == 1 {
		return numMembers[0]
	}
	// If union contains multiple numeric scalars, pass full union so lowerNumericLiteral can disambiguate float vs int!
	if len(numMembers) > 1 {
		return t
	}
	return ""
}

func logicalAssignResultType(op, lhsType, rhsType string) string {
	if op == "??=" || op == "||=" {
		nonNull := types.RemoveNullishUnion(lhsType)
		if nonNull == "never" {
			return rhsType
		}
		if rhsType == "" || rhsType == "never" {
			return nonNull
		}
		if nonNull == "unknown" || rhsType == "unknown" {
			return "unknown"
		}
		return mergeHirUnionTypes(nonNull, rhsType)
	}
	return lhsType
}

func (c *hirCompiler) checkReadonlyPropertyWrite(recvType, prop string, recvNode *ast.Node, fb *hirFnBuild, sf *ast.SourceFile, diagNode *ast.Node) {
	if recvType == "" || prop == "" {
		return
	}
	isDirectThis := false
	if recvNode != nil {
		un := recvNode
		for un != nil && un.Kind == ast.KindParenthesizedExpression {
			un = un.AsParenthesizedExpression().Expression
		}
		if un != nil && un.Kind == ast.KindThisKeyword {
			isDirectThis = true
		}
	}
	code := "r01-d-scalar-type"
	rule := "r01-conversions"
	if fb != nil && fb.fn != nil && fb.fn.Kind == "ecs_system" {
		code = "r10-kernel-illegal-effect"
		rule = "r01-kernel"
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		if baseID := c.readonlyViewBase[arm]; baseID != "" {
			baseName := baseID
			if btd := c.typeByID[baseID]; btd != nil {
				baseName = btd.Name
			}
			c.addError(code, rule, "types",
				fmt.Sprintf("cannot assign to property '%s' on Readonly<%s>", prop, baseName), sf, diagNode)
			return
		}
		if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[prop] {
			baseName := arm
			if td := c.typeByID[arm]; td != nil {
				baseName = td.Name
			}
			c.addError(code, rule, "types",
				fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, baseName), sf, diagNode)
			return
		}
		if _, ro, ok := compat.ResolveBuiltinField(arm, prop); ok && ro {
			c.addError(code, rule, "types",
				fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, arm), sf, diagNode)
			return
		}
		if td := c.typeByID[arm]; td != nil {
			if fIdx := schema.FindFieldIndex(td, prop); fIdx >= 0 && td.Fields[fIdx].Readonly {
				if !(fb != nil && fb.fn != nil && fb.fn.Kind == "constructor" && isDirectThis) {
					c.addError(code, rule, "types",
						fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, td.Name), sf, diagNode)
					return
				}
			}
		}
	}
}

func (c *hirCompiler) checkInterveningCallPropWrite(recv *schema.Expr, recvType, prop string, recvNode *ast.Node, sf *ast.SourceFile, diagNode *ast.Node) {
	if recv == nil || recvNode == nil || prop == "" || !c.symMayBeMutatedByInterveningCall(recvNode) {
		return
	}
	if types.RemoveNullishUnion(recv.Type) != recv.Type {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot access property '%s' on nullable captured/global '%s' after an intervening call; re-check nullability or bind to a local const", prop, recv.Type), sf, diagNode)
		return
	}
	if uParts := types.SplitUnionTopLevel(recvType); len(uParts) > 1 {
		missingOnArm := false
		for _, p := range uParts {
			if p == "null" || p == "undefined" {
				continue
			}
			if _, _, okB := compat.ResolveBuiltinField(p, prop); okB {
				continue
			}
			if ft, fIdx := c.resolveMemberField(p, prop); (ft != "" && ft != "unknown") || fIdx >= 0 {
				continue
			}
			if pTD := c.typeByID[p]; pTD != nil {
				c.ensureTypePopulated(pTD)
				if c.findMethod(pTD, prop, "setter") != nil || c.findMethod(pTD, prop, "getter") != nil {
					continue
				}
			}
			missingOnArm = true
			break
		}
		if missingOnArm {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot rely on narrowed variant property '%s' of mutable captured/global union '%s' across an intervening call; re-check discriminant or bind to a local const", prop, recvType), sf, diagNode)
		}
		return
	}
	if cleanBase := types.RemoveNullishUnion(recvType); cleanBase != "" {
		hasOnBase := false
		if _, _, okB := compat.ResolveBuiltinField(cleanBase, prop); okB {
			hasOnBase = true
		} else if ft, fIdx := c.resolveMemberField(cleanBase, prop); (ft != "" && ft != "unknown") || fIdx >= 0 {
			hasOnBase = true
		} else if pTD := c.typeByID[cleanBase]; pTD != nil {
			c.ensureTypePopulated(pTD)
			if c.findMethod(pTD, prop, "setter") != nil || c.findMethod(pTD, prop, "getter") != nil || c.structLitOpenVal[pTD.ID] != "" {
				hasOnBase = true
			}
		}
		if !hasOnBase && (cleanBase == "unknown" || c.typeByID[cleanBase] != nil) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot rely on narrowed property '%s' of mutable captured/global/field '%s' across an intervening call; re-check narrowing or bind to a local const", prop, recvType), sf, diagNode)
		}
	}
}

func (c *hirCompiler) lowerBinaryExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	be := node.AsBinaryExpression()
	op := schema.TokenToOpStr(be.OperatorToken.Kind)
	fb := scope.fn
	sf := fb.file

	if op == "instanceof" {
		lhs := c.lowerExpr(be.Left, "", scope)
		sym := c.resolveStaticClassAliasSym(be.Right, 0)
		if td, ok := c.typeBySym[sym]; ok && td != nil {
			return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: td.ID, Span: sp}
		}
		if clsDecl, isGenCls := c.classDecls[sym]; isGenCls && clsDecl != nil {
			clsName := ""
			if cd := clsDecl.AsClassDeclaration(); cd.Name() != nil {
				clsName = cd.Name().Text()
			}
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("'instanceof' on generic class '%s' is unsupported because specializations are monomorphized; use a concrete non-generic base class or discriminant tag", clsName), sf, node)
			return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp}
		}
		rhsNode := be.Right
		for rhsNode != nil && rhsNode.Kind == ast.KindParenthesizedExpression {
			rhsNode = rhsNode.AsParenthesizedExpression().Expression
		}
		if rhsNode != nil && rhsNode.Kind == ast.KindIdentifier && c.isPreludeBuiltin(rhsNode) {
			if rhsName := rhsNode.Text(); rhsName == "Map" || rhsName == "Set" {
				return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: "builtin:" + rhsName, Span: sp}
			} else if rhsName == "Error" {
				errTD := c.ensureBuiltinErrorType(c.resolveSymbol(c.check.GetSymbolAtLocation(rhsNode)))
				return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: errTD.ID, Span: sp}
			}
		}
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			"'instanceof' requires a concrete non-generic class constructor", sf, node)
		return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp}
	}

	// Comma operator (`(a, b)`) -> evaluate left then right, yielding right's value and type!
	if be.OperatorToken.Kind == ast.KindCommaToken {
		lhs := c.lowerExpr(be.Left, "", scope)
		rhs := c.lowerExpr(be.Right, expectedType, scope)
		return &schema.Expr{Kind: "seq", Type: rhs.Type, Args: []*schema.Expr{lhs, rhs}, Span: sp}
	}

	if op == "??" {
		lhsExpected := ""
		if expectedType != "" && expectedType != "unknown" {
			lhsExpected = mergeHirUnionTypes(expectedType, "null|undefined")
		}
		lhs := c.lowerExpr(be.Left, lhsExpected, scope)
		nonNull := types.RemoveNullishUnion(lhs.Type)
		hasUnknown := nonNull == "unknown" || slices.Contains(types.SplitUnionTopLevel(nonNull), "unknown")
		rhsTarget := expectedType
		if rhsTarget == "" || rhsTarget == "unknown" {
			if nonNull != "never" && !hasUnknown {
				rhsTarget = nonNull
			}
		}
		rhs := c.lowerExpr(be.Right, rhsTarget, scope)
		rhsHasUnknown := rhs.Type == "unknown" || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "unknown")
		var resType string
		if hasUnknown || rhsHasUnknown {
			resType = "unknown"
		} else if nonNull == "never" {
			resType = rhs.Type
		} else if rhs.Type == "never" {
			resType = nonNull
		} else if nonNull == rhs.Type {
			resType = nonNull
		} else {
			rhsNonNull := types.RemoveNullishUnion(rhs.Type)
			if rhsNonNull != "never" && rhsNonNull != "" {
				rhsToLhsErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(nonNull, rhsNonNull, nil, nil, 0) })
				if !rhsToLhsErr {
					resType = nonNull
					for _, rp := range types.SplitUnionTopLevel(rhs.Type) {
						if (rp == "null" || rp == "undefined") && !slices.Contains(types.SplitUnionTopLevel(resType), rp) {
							resType = mergeHirUnionTypes(resType, rp)
						}
					}
				} else {
					lhsToRhsErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(rhsNonNull, nonNull, nil, nil, 0) })
					if !lhsToRhsErr {
						resType = rhs.Type
					} else {
						resType = mergeHirUnionTypes(nonNull, rhs.Type)
					}
				}
			} else {
				resType = mergeHirUnionTypes(nonNull, rhs.Type)
			}
		}
		return &schema.Expr{Kind: "nullish", Type: resType, Left: lhs, Right: rhs, Span: sp}
	}

	if schema.IsAssignOp(op) {
		isShiftAssign := op == "<<=" || op == ">>=" || op == ">>>="
		isBitAssign := op == "&=" || op == "|=" || op == "^="
		lhsNode := be.Left
		for lhsNode != nil && lhsNode.Kind == ast.KindParenthesizedExpression {
			lhsNode = lhsNode.AsParenthesizedExpression().Expression
		}
		// Destructuring assignment (`[a, b] = [b, a]`, `({ a, b } = o)`) -> evaluate RHS once into a temp local, then assign targets in sequence!
		if op == "=" && lhsNode != nil && (lhsNode.Kind == ast.KindArrayLiteralExpression || lhsNode.Kind == ast.KindObjectLiteralExpression) {
			return c.lowerDestructuringAssign(lhsNode, be.Right, scope, sp)
		}
		// Handle `super.prop <op>= v` setter invocation (including compound `super.val += 5`!)
		if lhsNode != nil && lhsNode.Kind == ast.KindPropertyAccessExpression && lhsNode.AsPropertyAccessExpression().Expression.Kind == ast.KindSuperKeyword {
			pa := lhsNode.AsPropertyAccessExpression()
			prop := pa.Name().Text()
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
						rhsTarget := paramT
						if isShiftAssign {
							rhsTarget = "i32"
						}
						rhs := c.lowerExpr(be.Right, rhsTarget, scope)
						c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
						}
						var recvExpr *schema.Expr
						if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
							recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
						} else {
							recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
						}
						tmpNew := fb.allocTemp("val", paramT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
						var steps []*schema.Expr
						if op != "=" {
							var curVal *schema.Expr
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
								curVal = &schema.Expr{
									Kind: "super_method", Type: getRet, Name: prop, Target: getter.FunctionID,
									OwnerType: baseTD.ID, Receiver: recvExpr, Span: schema.NodeSpan(sf, be.Left),
								}
							} else {
								if c.checkWriteOnlySetterRead(baseTD.ID, prop, sf, be.Left) {
									return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
								}
								fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
								curVal = &schema.Expr{
									Kind: "prop_get", Type: fType, Name: prop, OwnerType: baseTD.ID,
									FieldIndex: fIdx, Receiver: recvExpr, Span: schema.NodeSpan(sf, be.Left),
								}
							}
							binOp := strings.TrimSuffix(op, "=")
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
							var computed *schema.Expr
							if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
								fb.effects["alloc"] = true
								fb.effects["managed_ref"] = true
								computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
							} else if binOp == "**" {
								computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
							} else if binOp == "??" {
								computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
							} else {
								computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
							}
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
						} else {
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
						}
						steps = append(steps,
							&schema.Expr{Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID, OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{newLocal}, Span: sp},
							newLocal,
						)
						return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
					}
				}
			}
		}
		// Handle property assignment BEFORE calling lowerExpr(be.Left) so getter+setter properties
		// evaluate receiver ONCE via temp local and lower to setter method_call returning the assigned value!
		if lhsNode != nil && lhsNode.Kind == ast.KindPropertyAccessExpression {
			pa := lhsNode.AsPropertyAccessExpression()
			prop := c.propAccessMemberName(pa.Name())
			propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
			if _, isGlobal := c.globalDecls[propSym]; !isGlobal {
				// Static setter (`Vec.s = v`, `Vec.s += v`, `GenBox.s = v`, ambient static setter)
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
					rhsTarget := paramT
					if isShiftAssign {
						rhsTarget = "i32"
					}
					rhs := c.lowerExpr(be.Right, rhsTarget, scope)
					c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
					if setterID != "" {
						fb.directCalls[setterID] = true
						if strings.HasPrefix(setterID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					tmpNew := fb.allocTemp("val", paramT, sp)
					newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
					var steps []*schema.Expr
					if op != "=" {
						var curVal *schema.Expr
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
							curVal = &schema.Expr{Kind: "call", Type: getRet, Name: prop, Target: getterID, Span: schema.NodeSpan(sf, be.Left)}
						} else {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("cannot read write-only static setter property '%s'", prop), sf, be.Left)
							return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
						}
						binOp := strings.TrimSuffix(op, "=")
						if curVal.Type != "undefined" {
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
						}
						var computed *schema.Expr
						if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
							fb.effects["alloc"] = true
							fb.effects["managed_ref"] = true
							computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
						} else if binOp == "**" {
							computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
						} else if binOp == "??" {
							computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
						} else {
							computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
						}
						steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
					} else {
						steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
					}
					steps = append(steps,
						&schema.Expr{Kind: "call", Type: "void", Name: prop, Target: setterID, Args: []*schema.Expr{newLocal}, Span: sp},
						newLocal,
					)
					return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				if c.isManagedRefType(recv.Type) {
					fb.effects["managed_ref"] = true
				}
				recvType := c.narrowUnionTypeByCFA(recv.Type, pa.Expression, fb.typeSubst, fb.checkerSubst)
				c.checkReadonlyPropertyWrite(recvType, prop, pa.Expression, fb, sf, be.Left)
				c.checkInterveningCallPropWrite(recv, recvType, prop, pa.Expression, sf, be.Left)
				if td := c.typeByID[recvType]; td != nil {
					if setter := c.findMethod(td, prop, "setter"); setter != nil {
						paramT := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							paramT = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							paramT = setter.ParamTypes[0]
						}
						if paramT == "" {
							paramT, _ = c.resolveMemberField(td.ID, prop)
						}
						rhsTarget := paramT
						if isShiftAssign {
							rhsTarget = "i32"
						}
						rhs := c.lowerExpr(be.Right, rhsTarget, scope)
						c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
							if strings.HasPrefix(setter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						// Evaluate receiver ONCE into a temp local so side-effecting receivers (`getH(h).val += 5`)
						// are NEVER double-evaluated, and yield the assigned value (not setter's `void`)!
						tmpRecv := fb.allocTemp("recv", td.ID, sp)
						recvLocal := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
						recvAssign := &schema.Expr{Kind: "assign", Type: td.ID, Op: "=", Left: recvLocal, Right: recv, Span: sp}

						tmpNew := fb.allocTemp("val", paramT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
						steps := []*schema.Expr{recvAssign}

						if op != "=" {
							var curVal *schema.Expr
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
								curVal = &schema.Expr{
									Kind: "method_call", Type: getRet, Name: prop, Target: getter.FunctionID,
									OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: recvLocal,
									Span: schema.NodeSpan(sf, be.Left),
								}
							} else {
								if c.checkWriteOnlySetterRead(td.ID, prop, sf, be.Left) {
									return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
								}
								fType, fIdx := c.resolveMemberField(td.ID, prop)
								curVal = &schema.Expr{
									Kind: "prop_get", Type: fType, Name: prop, OwnerType: td.ID,
									FieldIndex: fIdx, Receiver: recvLocal, Span: schema.NodeSpan(sf, be.Left),
								}
							}
							binOp := strings.TrimSuffix(op, "=")
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
							var computed *schema.Expr
							if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
								fb.effects["alloc"] = true
								fb.effects["managed_ref"] = true
								computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
							} else if binOp == "**" {
								computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
							} else if binOp == "??" {
								computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
							} else {
								computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
							}
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
						} else {
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
						}
						setterCall := &schema.Expr{
							Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
							OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recvLocal,
							Args: []*schema.Expr{newLocal}, Span: sp,
						}
						steps = append(steps, setterCall, newLocal)
						return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
					}
				}
				// Plain property assignment (including union receivers, builtin `.length`, & compound `+=`, `-=`, etc.)!
				fType, fIdx := c.resolveMemberField(recvType, prop)
				if fType == "unknown" || fType == "" {
					if bt, ro, ok := compat.ResolveBuiltinField(types.RemoveNullishUnion(recvType), prop); ok {
						fType = bt
						if ro {
							c.addError("r01-span-readonly", "r01-spans", "types",
								fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, recvType), sf, be.Left)
						}
					}
				}
				if fType == "unknown" {
					fType = c.resolveCheckerType(c.check.GetTypeAtLocation(be.Left), fb.checkerSubst, 0)
				}
				rhsTarget := fType
				if isShiftAssign {
					rhsTarget = "i32"
				} else if op == "??=" || op == "||=" {
					if nn := types.RemoveNullishUnion(fType); nn != "" && nn != "never" {
						rhsTarget = nn
					}
				}
				rhs := c.lowerExpr(be.Right, rhsTarget, scope)
				if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)); len(unionParts) > 1 {
					if op != "=" && c.checkWriteOnlySetterRead(recvType, prop, sf, be.Left) {
						return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
					}
					anyAccessor := false
					for _, arm := range unionParts {
						armT := ""
						if armTD := c.typeByID[arm]; armTD != nil {
							c.ensureTypePopulated(armTD)
							if ss := c.findMethod(armTD, prop, "setter"); ss != nil {
								anyAccessor = true
								if ss.FunctionID != "" {
									fb.directCalls[ss.FunctionID] = true
									if strings.HasPrefix(ss.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								if sFn := c.fnByID[ss.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
									armT = sFn.Params[1].Type
								} else if len(ss.ParamTypes) > 0 {
									armT = ss.ParamTypes[0]
								}
							}
							if sg := c.findMethod(armTD, prop, "getter"); sg != nil {
								anyAccessor = true
								if op != "=" {
									if sg.FunctionID != "" {
										fb.directCalls[sg.FunctionID] = true
										if strings.HasPrefix(sg.FunctionID, "extern:") {
											fb.effects["host_call"] = true
										}
									}
									armReadT := ""
									if gFn := c.fnByID[sg.FunctionID]; gFn != nil {
										armReadT = c.ensureFunctionReturnType(gFn)
									}
									if armReadT == "" || armReadT == "void" || armReadT == "unknown" {
										armReadT = sg.ReturnType
									}
									if armReadT != "" && armReadT != "unknown" {
										if strings.TrimSuffix(op, "=") == "??" {
											if armT != "" {
												c.checkScalarCompat(armT, types.RemoveNullishUnion(armReadT), sf, be.Left)
											}
										} else {
											c.validateAssignOpScalars(op, armReadT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
											if armT != "" {
												c.checkScalarCompat(armT, armReadT, sf, be.Left)
											}
										}
									}
								}
							}
						}
						if armT == "" {
							armT, _ = c.resolveMemberField(arm, prop)
						}
						c.validateAssignOpScalars(op, armT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
					}
					if anyAccessor && op != "=" {
						tmpRecv := fb.allocTemp("recv", recvType, sp)
						recvLocal := &schema.Expr{Kind: "local", Type: recvType, Name: tmpRecv, Span: sp}
						recvAssign := &schema.Expr{Kind: "assign", Type: recvType, Op: "=", Left: recvLocal, Right: recv, Span: sp}
						curVal := &schema.Expr{Kind: "method_call", Type: fType, Name: prop, OwnerType: recvType, Receiver: recvLocal, Span: schema.NodeSpan(sf, be.Left)}
						binOp := strings.TrimSuffix(op, "=")
						resT := logicalAssignResultType(op, fType, rhs.Type)
						var computed *schema.Expr
						if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
							fb.effects["alloc"] = true
							fb.effects["managed_ref"] = true
							computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
						} else if binOp == "**" {
							computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
						} else if binOp == "??" {
							computed = &schema.Expr{Kind: "nullish", Type: resT, Left: curVal, Right: rhs, Span: sp}
						} else {
							computed = &schema.Expr{Kind: "binary", Type: resT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
						}
						tmpNew := fb.allocTemp("val", resT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: resT, Name: tmpNew, Span: sp}
						newAssign := &schema.Expr{Kind: "assign", Type: resT, Op: "=", Left: newLocal, Right: computed, Span: sp}
						writeExpr := &schema.Expr{Kind: "prop_set", Type: resT, Op: "=", Name: prop, OwnerType: recvType, FieldIndex: -1, Receiver: recvLocal, Right: newLocal, Span: sp}
						return &schema.Expr{Kind: "seq", Type: resT, Args: []*schema.Expr{recvAssign, newAssign, writeExpr, newLocal}, Span: sp}
					}
				} else {
					c.validateAssignOpScalars(op, fType, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
				}
				if op == "+=" && (fType == "string" || rhs.Type == "string") {
					fb.effects["alloc"] = true
				}
				propResT := logicalAssignResultType(op, fType, rhs.Type)
				return &schema.Expr{
					Kind: "prop_set", Type: propResT, Op: op, Name: prop, OwnerType: recvType,
					FieldIndex: fIdx, Receiver: recv, Right: rhs, Span: sp,
				}
			}
		}

		var lhs *schema.Expr
		if op == "=" {
			lhs = c.lowerAssignTargetExpr(be.Left, scope)
		} else {
			lhs = c.lowerExpr(be.Left, "", scope)
		}
		c.recordWriteEffect(lhs, fb)
		rhsTarget := lhs.Type
		if isShiftAssign {
			rhsTarget = "i32"
		} else if op == "??=" || op == "||=" {
			if nn := types.RemoveNullishUnion(lhs.Type); nn != "" && nn != "never" {
				rhsTarget = nn
			}
		}
		rhs := c.lowerExpr(be.Right, rhsTarget, scope)
		if lhs.Kind == "elem_get" {
			c.validateElemWrite(lhs, op, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
		} else {
			c.validateAssignOpScalars(op, lhs.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
		}
		if op == "+=" && (lhs.Type == "string" || rhs.Type == "string") {
			fb.effects["alloc"] = true
		}
		assignResT := logicalAssignResultType(op, lhs.Type, rhs.Type)
		if lhs.Kind == "elem_get" {
			return &schema.Expr{
				Kind: "elem_set", Type: assignResT, Op: op, Receiver: lhs.Receiver,
				Args: append(lhs.Args, rhs), Span: sp,
			}
		}
		return &schema.Expr{Kind: "assign", Type: assignResT, Op: op, Left: lhs, Right: rhs, Span: sp}
	}

	// Short-circuit `&&`, `||`, `??` when RHS contains inline `withScratch`: hoist to `if` so RHS only runs when selected.
	if fb.inlineStmtBuf != nil && (op == "&&" || op == "||" || op == "??") && c.astContainsWithScratchCall(be.Right) {
		return c.lowerShortCircuitWithScratch(be, op, expectedType, scope, sp)
	}

	// Bidirectional contextual typing for untyped numeric literals (`a + 1` where `a: i8`, `1 + a`, `x < 3.5` where `x: f32`, `a + (c ? 1.0 : 2.0)`)!
	var lhs, rhs *schema.Expr
	leftLit := schema.IsNumericLiteralExprNode(be.Left)
	rightLit := schema.IsNumericLiteralExprNode(be.Right)
	isShift := op == "<<" || op == ">>" || op == ">>>"
	isBitwise := op == "&" || op == "|" || op == "^"
	if isShift {
		lhs = c.lowerExpr(be.Left, expectedType, scope)
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				c.addError("r01-d-scalar-type", "r01-shifts", "types",
					fmt.Sprintf("shift operand must be an integer scalar, got '%s'", lhs.Type), sf, be.Left)
			}
		}
		rhs = c.lowerExpr(be.Right, "i32", scope)
		if rhs.Type != "i32" {
			c.addError("r01-d-shift-count-type", "r01-shifts", "types",
				fmt.Sprintf("shift count must have type i32, got '%s'", rhs.Type), sf, be.Right)
		}
	} else if op == "**" {
		lhs = c.lowerExpr(be.Left, "f64", scope)
		rhs = c.lowerExpr(be.Right, "f64", scope)
	} else if leftLit && !rightLit {
		rhs = c.lowerExpr(be.Right, expectedType, scope)
		lExp := expectedType
		if hint := extractUniqueNumericScalarHint(rhs.Type); hint != "" {
			lExp = hint
		}
		lhs = c.lowerExpr(be.Left, lExp, scope)
	} else if rightLit && !leftLit {
		lhs = c.lowerExpr(be.Left, expectedType, scope)
		rExp := expectedType
		if hint := extractUniqueNumericScalarHint(lhs.Type); hint != "" {
			rExp = hint
		}
		rhs = c.lowerExpr(be.Right, rExp, scope)
	} else {
		lExp := expectedType
		rExp := expectedType
		if op == "<" || op == "<=" || op == ">" || op == ">=" || op == "===" || op == "!==" || op == "&&" || op == "||" {
			lExp = ""
			rExp = ""
		}
		lhs = c.lowerExpr(be.Left, lExp, scope)
		rhs = c.lowerExpr(be.Right, rExp, scope)
	}

	scalarMismatch := false
	if isShift {
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				scalarMismatch = true
			}
		}
		if rhs.Type != "i32" {
			scalarMismatch = true
		}
	}
	if isBitwise {
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, lhs.Type), sf, be.Left)
			}
		}
		if rhs.Type != "" && rhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[rhs.Type]; !isInt {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, rhs.Type), sf, be.Right)
			}
		}
	}

	// Enforce R01 Section 4.1/4.2 no implicit mixed fixed-width numeric operations (including symmetric scalar vs scalar-union comparisons!)
	if !isShift && op != "&&" && op != "||" && op != "+" {
		if op == "===" || op == "!==" {
			lParts := types.SplitUnionTopLevel(lhs.Type)
			rParts := types.SplitUnionTopLevel(rhs.Type)
			var lScalars, rScalars []string
			for _, p := range lParts {
				if prelude.ScalarTypes[p] {
					lScalars = append(lScalars, p)
				}
			}
			for _, p := range rParts {
				if prelude.ScalarTypes[p] {
					rScalars = append(rScalars, p)
				}
			}
			if len(lScalars) > 0 && len(rScalars) > 0 {
				hasCommon := false
				for _, ls := range lScalars {
					if slices.Contains(rScalars, ls) {
						hasCommon = true
						break
					}
				}
				if !hasCommon {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot compare distinct fixed-width scalar types '%s' and '%s' with '%s'; use an explicit conversion", lhs.Type, rhs.Type, op), sf, node)
				}
			} else {
				lBase := types.RemoveNullishUnion(lhs.Type)
				rBase := types.RemoveNullishUnion(rhs.Type)
				if lBase != "" && rBase != "" && lBase != "never" && rBase != "never" && lBase != "undefined" && lBase != "null" && rBase != "undefined" && rBase != "null" && lBase != rBase {
					errLR, _ := c.runSpeculative(func() {
						c.checkScalarCompat(lBase, rBase, sf, node)
					})
					if errLR {
						errRL, _ := c.runSpeculative(func() {
							c.checkScalarCompat(rBase, lBase, sf, node)
						})
						if errRL {
							armOverlap := false
							for _, lp := range types.SplitUnionTopLevel(lBase) {
								for _, rp := range types.SplitUnionTopLevel(rBase) {
									if lp == rp {
										armOverlap = true
										break
									}
									e1, _ := c.runSpeculative(func() { c.checkScalarCompat(lp, rp, sf, node) })
									if !e1 {
										armOverlap = true
										break
									}
									e2, _ := c.runSpeculative(func() { c.checkScalarCompat(rp, lp, sf, node) })
									if !e2 {
										armOverlap = true
										break
									}
								}
								if armOverlap {
									break
								}
							}
							if !armOverlap {
								c.checkScalarCompat(lBase, rBase, sf, node)
							}
						}
					}
				}
			}
		} else if (prelude.ScalarTypes[lhs.Type] || prelude.IsFixedPointType(lhs.Type)) && (prelude.ScalarTypes[rhs.Type] || prelude.IsFixedPointType(rhs.Type)) {
			if (op == "<" || op == "<=" || op == ">" || op == ">=" || op == "-" || op == "*" || op == "/" || op == "%" || op == "**") && (lhs.Type == "bool" || rhs.Type == "bool") {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '%s' is not allowed on 'bool' operands ('%s' and '%s')", op, lhs.Type, rhs.Type), sf, node)
			} else if lhs.Type != rhs.Type && lhs.Type != "bool" && rhs.Type != "bool" {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '%s'; use an explicit conversion", lhs.Type, rhs.Type, op), sf, node)
			}
		} else if (prelude.ScalarTypes[lhs.Type] || len(types.SplitUnionTopLevel(lhs.Type)) > 1) && (prelude.ScalarTypes[rhs.Type] || len(types.SplitUnionTopLevel(rhs.Type)) > 1) {
			prevDiags := c.diagCount()
			if (op == "<" || op == "<=" || op == ">" || op == ">=" || op == "-" || op == "*" || op == "/" || op == "%" || op == "**") &&
				(slices.Contains(types.SplitUnionTopLevel(lhs.Type), "bool") || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "bool")) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '%s' is not allowed on 'bool' operands ('%s' and '%s')", op, lhs.Type, rhs.Type), sf, node)
			}
			c.checkBinaryScalarOperands(op, lhs.Type, rhs.Type, sf, node)
			if c.diagCount() == prevDiags {
				c.checkScalarCompat(lhs.Type, rhs.Type, sf, node)
				c.checkScalarCompat(rhs.Type, lhs.Type, sf, node)
			}
			if c.diagCount() > prevDiags {
				scalarMismatch = true
			}
		}
	}

	// String concatenation (`+`)
	if op == "+" && (lhs.Type == "string" || rhs.Type == "string") {
		fb.effects["alloc"] = true
		fb.effects["managed_ref"] = true
		if lhs.Type != "string" {
			if lhs.Type == "void" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					"cannot concatenate 'void' with 'string'", sf, be.Left)
			} else if types.ScratchTypeHasAny(lhs.Type) {
				c.addError("r03-scratch-escape", "r03-scratch", "semantic",
					fmt.Sprintf("cannot coerce non-escaping scratch type '%s' to string", lhs.Type), sf, be.Left)
			} else if types.SpanTypeHasAny(lhs.Type) {
				c.addError("r01-span-escape", "r01-spans", "types",
					fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", lhs.Type), sf, be.Left)
			}
			lhs = &schema.Expr{Kind: "str_op", Op: "to_string", Type: "string", Left: lhs, Span: lhs.Span}
		}
		if rhs.Type != "string" {
			if rhs.Type == "void" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					"cannot concatenate 'void' with 'string'", sf, be.Right)
			} else if types.ScratchTypeHasAny(rhs.Type) {
				c.addError("r03-scratch-escape", "r03-scratch", "semantic",
					fmt.Sprintf("cannot coerce non-escaping scratch type '%s' to string", rhs.Type), sf, be.Right)
			} else if types.SpanTypeHasAny(rhs.Type) {
				c.addError("r01-span-escape", "r01-spans", "types",
					fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", rhs.Type), sf, be.Right)
			}
			rhs = &schema.Expr{Kind: "str_op", Op: "to_string", Type: "string", Left: rhs, Span: rhs.Span}
		}
		return &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: lhs, Right: rhs, Span: sp}
	}
	if op == "+" {
		if (prelude.ScalarTypes[lhs.Type] || prelude.IsFixedPointType(lhs.Type)) && (prelude.ScalarTypes[rhs.Type] || prelude.IsFixedPointType(rhs.Type)) {
			if lhs.Type == "bool" || rhs.Type == "bool" {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '+' is not allowed on 'bool' operands ('%s' and '%s')", lhs.Type, rhs.Type), sf, node)
			} else if lhs.Type != rhs.Type {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '+'; use an explicit conversion", lhs.Type, rhs.Type), sf, node)
			}
		} else if (prelude.ScalarTypes[lhs.Type] || len(types.SplitUnionTopLevel(lhs.Type)) > 1) && (prelude.ScalarTypes[rhs.Type] || len(types.SplitUnionTopLevel(rhs.Type)) > 1) {
			prevDiags := c.diagCount()
			if slices.Contains(types.SplitUnionTopLevel(lhs.Type), "bool") || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "bool") {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '+' is not allowed on 'bool' operands ('%s' and '%s')", lhs.Type, rhs.Type), sf, node)
			}
			c.checkBinaryScalarOperands("+", lhs.Type, rhs.Type, sf, node)
			if c.diagCount() == prevDiags {
				c.checkScalarCompat(lhs.Type, rhs.Type, sf, node)
				c.checkScalarCompat(rhs.Type, lhs.Type, sf, node)
			}
			if c.diagCount() > prevDiags {
				scalarMismatch = true
			}
		}
	}

	// Exponentiation (`**`) -> native IEEE Math.pow (`f64` operands -> `f64`)
	if op == "**" {
		c.checkScalarCompat("f64", lhs.Type, sf, be.Left)
		c.checkScalarCompat("f64", rhs.Type, sf, be.Right)
		return &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{lhs, rhs}, Span: sp}
	}

	resType := lhs.Type
	switch op {
	case "<", "<=", ">", ">=", "===", "!==":
		resType = "bool"
	case "&&", "||":
		if lhs.Type == "unknown" || rhs.Type == "unknown" ||
			slices.Contains(types.SplitUnionTopLevel(lhs.Type), "unknown") ||
			slices.Contains(types.SplitUnionTopLevel(rhs.Type), "unknown") {
			resType = "unknown"
		} else if lhs.Type == "bool" && rhs.Type == "bool" {
			resType = "bool"
		} else if lhs.Type != "" && rhs.Type != "" {
			resType = mergeHirUnionTypes(lhs.Type, rhs.Type)
		} else {
			resType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
		}
	default:
		if scalarMismatch || lhs.Type == "unknown" || rhs.Type == "unknown" {
			resType = "unknown"
		}
	}
	return &schema.Expr{Kind: "binary", Type: resType, Op: op, Left: lhs, Right: rhs, Span: sp}
}

func (c *hirCompiler) checkBinaryScalarOperands(op, lhsType, rhsType string, sf *ast.SourceFile, node *ast.Node) {
	lScalars := types.ExtractScalarMembers(lhsType)
	rScalars := types.ExtractScalarMembers(rhsType)
	if len(lScalars) == 0 || len(rScalars) == 0 {
		return
	}
	for _, ls := range lScalars {
		for _, rs := range rScalars {
			if ls != rs && ls != "bool" && rs != "bool" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '%s'; narrow first or use an explicit conversion", lhsType, rhsType, op), sf, node)
				return
			}
		}
	}
}

func (c *hirCompiler) validateAssignOpScalars(op, lhsType, rhsType string, isShiftAssign, isBitAssign bool, sf *ast.SourceFile, lhsNode, rhsNode *ast.Node) {
	if isShiftAssign {
		if lhsType != "" && lhsType != "unknown" {
			if _, isInt := prelude.IntScalars[lhsType]; !isInt {
				c.addError("r01-d-scalar-type", "r01-shifts", "types",
					fmt.Sprintf("shift operand must be an integer scalar, got '%s'", lhsType), sf, lhsNode)
			}
		}
		if rhsType != "i32" {
			c.addError("r01-d-shift-count-type", "r01-shifts", "types",
				fmt.Sprintf("shift count must have type i32, got '%s'", rhsType), sf, rhsNode)
		}
	} else if isBitAssign {
		if lhsType != "" && lhsType != "unknown" {
			if _, isInt := prelude.IntScalars[lhsType]; !isInt {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, lhsType), sf, lhsNode)
			}
		}
		c.checkBinaryScalarOperands(strings.TrimSuffix(op, "="), lhsType, rhsType, sf, rhsNode)
		c.checkScalarCompat(lhsType, rhsType, sf, rhsNode)
	} else if op == "**=" {
		c.checkScalarCompat("f64", lhsType, sf, lhsNode)
		c.checkScalarCompat("f64", rhsType, sf, rhsNode)
	} else if op == "+=" && lhsType == "string" {
		// String concatenation `s += <scalar|string|...>` coerces RHS via string concat, matching `s = s + rhs`.
		if rhsType == "void" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				"cannot concatenate 'void' onto 'string'", sf, rhsNode)
		} else if types.SpanTypeHasAny(rhsType) {
			c.addError("r01-span-escape", "r01-spans", "types",
				fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", rhsType), sf, rhsNode)
		}
	} else {
		if op != "=" {
			c.checkBinaryScalarOperands(strings.TrimSuffix(op, "="), lhsType, rhsType, sf, rhsNode)
		}
		c.checkScalarCompat(lhsType, rhsType, sf, rhsNode)
	}
}

func spreadElemTypes(spreadType string) []string {
	base := types.RemoveNullishUnion(spreadType)
	var out []string
	for _, part := range types.SplitUnionTopLevel(base) {
		if elems := types.ExtractIndexableElems(part); len(elems) > 0 {
			out = append(out, elems...)
		} else if el, ok := types.ParseGenericArg(part, "Set"); ok {
			out = append(out, el)
		} else if el, ok := types.ParseGenericArg(part, "ReadonlySet"); ok {
			out = append(out, el)
		} else if k, v, ok := types.ParseTwoGenericArgs(part, "Map"); ok {
			out = append(out, "["+k+","+v+"]")
		} else if k, v, ok := types.ParseTwoGenericArgs(part, "ReadonlyMap"); ok {
			out = append(out, "["+k+","+v+"]")
		}
	}
	return out
}

func resolveIndexedSlotType(srcType string, idx int) string {
	base := types.RemoveNullishUnion(srcType)
	parts := types.SplitUnionTopLevel(base)
	var slotTypes []string
	for _, p := range parts {
		if tup := types.ParseTupleTypes(p); len(tup) > 0 {
			if idx < len(tup) {
				slotTypes = append(slotTypes, tup[idx])
			} else {
				return "unknown"
			}
		} else if el, ok := types.ExtractIndexableElem(p); ok {
			slotTypes = append(slotTypes, el)
		} else {
			return "unknown"
		}
	}
	if len(slotTypes) == 0 {
		return "unknown"
	}
	return types.CanonicalUnion(slotTypes)
}
