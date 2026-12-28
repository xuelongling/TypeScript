// SPDX-License-Identifier: Apache-2.0
// Control-flow statement, variable declaration, and destructuring lowering.
package hir

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) lowerStmt(stmt *ast.Node, scope *hirScope, label string) []schema.Stmt {
	if stmt == nil {
		return nil
	}
	prevScope := c.activeScope
	c.activeScope = scope
	defer func() { c.activeScope = prevScope }()
	fb := scope.fn
	sf := fb.file
	sp := schema.NodeSpan(sf, stmt)

	switch stmt.Kind {
	case ast.KindEmptyStatement, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return nil
	case ast.KindBlock:
		child := newHirScope(scope, fb, false)
		out := c.lowerBlockStmtsLabeled(stmt.AsBlock().Statements.Nodes, child, "block", label)
		return []schema.Stmt{{Kind: "block", Label: label, Body: out, Span: sp}}
	case ast.KindLabeledStatement:
		ls := stmt.AsLabeledStatement()
		lbl := ""
		if ls.Label != nil {
			lbl = ls.Label.Text()
		}
		inner := c.lowerStmt(ls.Statement, scope, lbl)
		if len(inner) == 1 && inner[0].Label == "" && (inner[0].Kind == "for" || inner[0].Kind == "while" || inner[0].Kind == "do_while" || inner[0].Kind == "for_of" || inner[0].Kind == "switch" || inner[0].Kind == "block") {
			inner[0].Label = lbl
			return inner
		}
		return []schema.Stmt{{Kind: "labeled", Label: lbl, Body: inner, Span: sp}}
	case ast.KindVariableStatement:
		return c.lowerVarDeclList(stmt.AsVariableStatement().DeclarationList, scope)
	case ast.KindExpressionStatement:
		pre, ex := c.lowerExprWithInlineStmts(fb, stmt.AsExpressionStatement().Expression, "", scope)
		if len(pre) > 0 && ex != nil && ex.Kind == "undef" && ex.Type == "void" {
			return pre
		}
		return append(pre, schema.Stmt{Kind: "expr", Expr: ex, Span: sp})
	case ast.KindReturnStatement:
		rs := stmt.AsReturnStatement()
		if len(fb.scratchRetStack) > 0 {
			return c.lowerWithScratchReturn(rs, scope, sp)
		}
		if fb.fn.Kind == "constructor" {
			if rs.Expression != nil {
				c.addError("r01-unsupported-ctor-return", "r01-classes", "types",
					"explicit value return in a class constructor is forbidden in tsfg; constructors always initialize and return 'this'", sf, rs.Expression)
				return nil
			}
			cleanups := emitUsingCleanupsFrom(fb, 0)
			return append(cleanups, schema.Stmt{Kind: "return", Expr: &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}, Span: sp})
		}
		var pre []schema.Stmt
		var ex *schema.Expr
		if rs.Expression != nil {
			expected := fb.fn.ReturnType
			if expected == "void" {
				expected = ""
			}
			if fb.effects["await"] {
				if inner, ok := types.ParseGenericArg(expected, "Promise"); ok {
					expected = inner
				}
			}
			pre, ex = c.lowerExprWithInlineStmts(fb, rs.Expression, expected, scope)
			c.checkScalarCompat(expected, ex.Type, sf, rs.Expression)
		}
		if hasActiveUsingEntries(fb, 0) {
			cleanups := emitUsingCleanupsFrom(fb, 0)
			if ex != nil && ex.Type != "" && ex.Type != "void" {
				retTmp := fb.freshTemp("using_ret")
				pre = append(pre, schema.Stmt{Kind: "var", Name: retTmp, Type: ex.Type, Expr: ex, Span: sp})
				pre = append(pre, cleanups...)
				return append(pre, schema.Stmt{Kind: "return", Expr: &schema.Expr{Kind: "local", Name: retTmp, Type: ex.Type, Span: sp}, Span: sp})
			}
			pre = append(pre, cleanups...)
		}
		return append(pre, schema.Stmt{Kind: "return", Expr: ex, Span: sp})
	case ast.KindIfStatement:
		ifs := stmt.AsIfStatement()
		condPre, cond := c.lowerExprWithInlineStmts(fb, ifs.Expression, "bool", scope)
		thenStmts := c.lowerStmt(ifs.ThenStatement, newHirScope(scope, fb, false), "")
		var elseStmts []schema.Stmt
		if ifs.ElseStatement != nil {
			elseStmts = c.lowerStmt(ifs.ElseStatement, newHirScope(scope, fb, false), "")
		}
		return append(condPre, schema.Stmt{Kind: "if", Cond: cond, Then: thenStmts, Else: elseStmts, Span: sp})
	case ast.KindWhileStatement:
		ws := stmt.AsWhileStatement()
		cond := c.lowerExpr(ws.Expression, "bool", scope)
		loopScope := newHirScope(scope, fb, true)
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "loop", label: label})
		body := c.lowerStmt(ws.Statement, loopScope, "")
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
		return []schema.Stmt{{Kind: "while", Label: label, Cond: cond, Body: body, FreshEnv: loopScope.loopEnv, Span: sp}}
	case ast.KindDoStatement:
		ds := stmt.AsDoStatement()
		loopScope := newHirScope(scope, fb, true)
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "loop", label: label})
		body := c.lowerStmt(ds.Statement, loopScope, "")
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
		cond := c.lowerExpr(ds.Expression, "bool", scope)
		return []schema.Stmt{{Kind: "do_while", Label: label, Cond: cond, Body: body, FreshEnv: loopScope.loopEnv, Span: sp}}
	case ast.KindForStatement:
		fs := stmt.AsForStatement()
		loopScope := newHirScope(scope, fb, true)
		var initStmt *schema.Stmt
		if fs.Initializer != nil {
			if fs.Initializer.Kind == ast.KindVariableDeclarationList {
				decls := c.lowerVarDeclList(fs.Initializer, loopScope)
				if len(decls) == 1 {
					initStmt = &decls[0]
				} else if len(decls) > 1 {
					initStmt = &schema.Stmt{Kind: "block", Body: decls, Span: schema.NodeSpan(sf, fs.Initializer)}
				}
			} else {
				ex := c.lowerExpr(fs.Initializer, "", loopScope)
				initStmt = &schema.Stmt{Kind: "expr", Expr: ex, Span: schema.NodeSpan(sf, fs.Initializer)}
			}
		}
		var cond *schema.Expr
		if fs.Condition != nil {
			cond = c.lowerExpr(fs.Condition, "bool", loopScope)
		}
		var update *schema.Expr
		if fs.Incrementor != nil {
			update = c.lowerExpr(fs.Incrementor, "", loopScope)
		}
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "loop", label: label})
		body := c.lowerStmt(fs.Statement, loopScope, "")
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
		return []schema.Stmt{{
			Kind: "for", Label: label, Init: initStmt, Cond: cond, Update: update, Body: body,
			FreshEnv: loopScope.loopEnv || c.loopFreshEnvs[stmt], Span: sp,
		}}
	case ast.KindForOfStatement:
		fo := stmt.AsForInOrOfStatement()
		loopScope := newHirScope(scope, fb, true)
		iterPre, iterExpr := c.lowerExprWithInlineStmts(fb, fo.Expression, "", scope)

		// Detect `@system` ECS Query loop: `for (const [p, v] of q)` (including local query aliases `const q2 = q`)
		_, isQueryIter := types.ParseGenericArg(types.RemoveNullishUnion(iterExpr.Type), "Query")
		if isQueryIter && fb.fn.EcsSystem == nil {
			c.addError("r10-kernel-illegal-effect", "r01-kernel", "lowering",
				"ECS Query<...> iteration is only permitted directly inside @system functions", sf, stmt)
		}
		if fb.fn.EcsSystem != nil && (isQueryIter || (iterExpr.Kind == "local" && iterExpr.Name == fb.fn.EcsSystem.QueryParam)) {
			var iterVars, iterTypes []string
			validPattern := false
			if fo.Initializer != nil && fo.Initializer.Kind == ast.KindVariableDeclarationList {
				decls := fo.Initializer.AsVariableDeclarationList().Declarations.Nodes
				if len(decls) == 1 && decls[0].AsVariableDeclaration().Name().Kind == ast.KindArrayBindingPattern {
					validPattern = true
					elems := decls[0].AsVariableDeclaration().Name().AsBindingPattern().Elements.Nodes
					for i, el := range elems {
						compType := "unknown"
						if i < len(fb.fn.EcsSystem.Accesses) {
							acc := fb.fn.EcsSystem.Accesses[i]
							if acc.ComponentID != "" {
								compType = acc.ComponentID
							} else if compTD := c.findTypeByName(acc.Component); compTD != nil {
								compType = compTD.ID
							} else {
								compType = acc.Component
							}
							if acc.Access == "read" && compType != "" && compType != "unknown" {
								compType = c.makeDeepReadonlyType(compType, 0)
							}
						}
						if el.Kind == ast.KindOmittedExpression || (el.Kind == ast.KindBindingElement && el.AsBindingElement().Name() == nil && el.AsBindingElement().DotDotDotToken == nil) {
							iterVars = append(iterVars, "")
							iterTypes = append(iterTypes, compType)
							continue
						}
						if el.Kind != ast.KindBindingElement {
							c.addError("r10-kernel-illegal-effect", "r01-kernel", "lowering",
								"@system query loop element must be an identifier or omitted slot", sf, el)
							continue
						}
						be := el.AsBindingElement()
						if be.DotDotDotToken != nil || be.Name() == nil || be.Name().Kind != ast.KindIdentifier {
							c.addError("r10-kernel-illegal-effect", "r01-kernel", "lowering",
								"@system query loop destructuring requires flat identifier bindings", sf, el)
							continue
						}
						vname := be.Name().Text()
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(be.Name()))
						loopScope.declare(sym, vname, compType, true)
						iterVars = append(iterVars, vname)
						iterTypes = append(iterTypes, compType)
					}
				}
			}
			if !validPattern {
				c.addError("r10-kernel-illegal-effect", "r01-kernel", "lowering",
					"@system query loop must destructure the component tuple directly: for (const [c0, ...] of query)", sf, stmt)
			}
			fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "loop", label: label})
			body := c.lowerStmt(fo.Statement, loopScope, "")
			fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
			return append(iterPre, schema.Stmt{
				Kind: "ecs_for_query", Label: label, Expr: iterExpr,
				IterVars: iterVars, IterTypes: iterTypes, Body: body, Span: sp,
			})
		}

		// Standard `for (const x of arr)` / `for (const [a, b] of tuples)` / `for (const x of tup)` / `for (const x of arrUnion)`
		elemType := "unknown"
		if ev, ok := types.ParseGenericArg(types.RemoveNullishUnion(iterExpr.Type), "EventReader"); ok {
			elemType = c.makeDeepReadonlyType(ev, 0)
		} else if se := spreadElemTypes(iterExpr.Type); len(se) > 0 {
			elemType = types.CanonicalUnion(se)
		} else if types.RemoveNullishUnion(iterExpr.Type) == "string" {
			elemType = "string"
		}
		varName := fb.freshTemp("iter")
		var iterBind *hirLocalBinding
		var extraPrologue []schema.Stmt
		if fo.Initializer != nil && fo.Initializer.Kind == ast.KindVariableDeclarationList {
			decls := fo.Initializer.AsVariableDeclarationList().Declarations.Nodes
			if len(decls) == 1 {
				vd := decls[0].AsVariableDeclaration()
				if vd.Name().Kind == ast.KindIdentifier {
					varName = vd.Name().Text()
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
					iterBind = c.declareBinding(loopScope, sym, varName, elemType, fo.Initializer.Flags&ast.NodeFlagsConst == 0)
				} else {
					tmpExpr := &schema.Expr{Kind: "local", Type: elemType, Name: varName, Span: sp}
					extraPrologue = c.lowerDestructuring(vd.Name(), tmpExpr, elemType, fo.Initializer.Flags&ast.NodeFlagsConst == 0, loopScope, sf)
				}
			}
		} else if fo.Initializer != nil {
			// Assignment target `for (x of xs)` / `for (h.val of xs)` / `for (obj.x of xs)`!
			tmpExpr := &schema.Expr{Kind: "local", Type: elemType, Name: varName, Span: sp}
			lhsAst := fo.Initializer
			for lhsAst != nil && lhsAst.Kind == ast.KindParenthesizedExpression {
				lhsAst = lhsAst.AsParenthesizedExpression().Expression
			}
			handledSetter := false
			if lhsAst != nil && (lhsAst.Kind == ast.KindArrayLiteralExpression || lhsAst.Kind == ast.KindObjectLiteralExpression) {
				destrSteps := c.lowerDestructuringAssignFromExpr(lhsAst, tmpExpr, elemType, scope, sp)
				for _, step := range destrSteps {
					extraPrologue = append(extraPrologue, schema.Stmt{Kind: "expr", Expr: step, Span: sp})
				}
				handledSetter = true
			} else if lhsAst != nil && lhsAst.Kind == ast.KindPropertyAccessExpression {
				pa := lhsAst.AsPropertyAccessExpression()
				prop := c.propAccessMemberName(pa.Name())
				if pa.Expression.Kind == ast.KindSuperKeyword {
					if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
						if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
							var recvExpr *schema.Expr
							if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
								recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
							} else {
								recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
							}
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
								c.checkScalarCompat(paramT, elemType, sf, fo.Initializer)
								if setter.FunctionID != "" {
									fb.directCalls[setter.FunctionID] = true
									if strings.HasPrefix(setter.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								extraPrologue = append(extraPrologue, schema.Stmt{
									Kind: "expr",
									Expr: &schema.Expr{
										Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID,
										OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{tmpExpr}, Span: sp,
									},
									Span: sp,
								})
								handledSetter = true
							} else {
								fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
								c.checkScalarCompat(fType, elemType, sf, fo.Initializer)
								extraPrologue = append(extraPrologue, schema.Stmt{
									Kind: "expr",
									Expr: &schema.Expr{
										Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: baseTD.ID,
										FieldIndex: fIdx, Receiver: recvExpr, Right: tmpExpr, Span: sp,
									},
									Span: sp,
								})
								handledSetter = true
							}
						}
					}
				}
				propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
				if !handledSetter {
					if _, isGlobal := c.globalDecls[propSym]; !isGlobal {
						if _, sSetterFn, _, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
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
							c.checkScalarCompat(paramT, elemType, sf, fo.Initializer)
							if setterID != "" {
								fb.directCalls[setterID] = true
								if strings.HasPrefix(setterID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							extraPrologue = append(extraPrologue, schema.Stmt{
								Kind: "expr",
								Expr: &schema.Expr{
									Kind: "call", Type: "void", Name: prop, Target: setterID,
									Args: []*schema.Expr{tmpExpr}, Span: sp,
								},
								Span: sp,
							})
							handledSetter = true
						} else {
							recv := c.lowerExpr(pa.Expression, "", scope)
							c.recordWriteEffect(recv, fb)
							recvType := c.narrowUnionTypeByCFA(recv.Type, pa.Expression, fb.typeSubst, fb.checkerSubst)
							c.checkReadonlyPropertyWrite(recvType, prop, pa.Expression, fb, sf, fo.Initializer)
							c.checkInterveningCallPropWrite(recv, recvType, prop, pa.Expression, sf, fo.Initializer)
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
									c.checkScalarCompat(paramT, elemType, sf, fo.Initializer)
									if setter.FunctionID != "" {
										fb.directCalls[setter.FunctionID] = true
										if strings.HasPrefix(setter.FunctionID, "extern:") {
											fb.effects["host_call"] = true
										}
									}
									setterCall := &schema.Expr{
										Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
										OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recv,
										Args: []*schema.Expr{tmpExpr}, Span: sp,
									}
									extraPrologue = append(extraPrologue, schema.Stmt{Kind: "expr", Expr: setterCall, Span: sp})
									handledSetter = true
								}
							} else if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)); len(unionParts) > 1 {
								allSetters := true
								for _, arm := range unionParts {
									armT := ""
									if armTD := c.typeByID[arm]; armTD != nil {
										c.ensureTypePopulated(armTD)
										if ss := c.findMethod(armTD, prop, "setter"); ss != nil {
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
										} else {
											allSetters = false
										}
									} else {
										allSetters = false
									}
									if armT == "" {
										armT, _ = c.resolveMemberField(arm, prop)
									}
									c.checkScalarCompat(armT, elemType, sf, fo.Initializer)
								}
								var writeExpr *schema.Expr
								if allSetters {
									writeExpr = &schema.Expr{
										Kind: "method_call", Type: "void", Name: prop, OwnerType: recvType,
										Receiver: recv, Args: []*schema.Expr{tmpExpr}, Span: sp,
									}
								} else {
									fType, _ := c.resolveMemberField(recvType, prop)
									writeExpr = &schema.Expr{
										Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
										FieldIndex: -1, Receiver: recv, Right: tmpExpr, Span: sp,
									}
								}
								extraPrologue = append(extraPrologue, schema.Stmt{Kind: "expr", Expr: writeExpr, Span: sp})
								handledSetter = true
							}
						}
					}
				}
			}
			if !handledSetter {
				lhs := c.lowerExpr(fo.Initializer, "", scope)
				c.recordWriteEffect(lhs, fb)
				if lhs.Kind == "elem_get" {
					c.validateElemWrite(lhs, "=", elemType, false, false, sf, fo.Initializer, fo.Initializer)
				} else {
					c.checkScalarCompat(lhs.Type, elemType, sf, fo.Initializer)
				}
				var assignExpr *schema.Expr
				if lhs.Kind == "prop_get" {
					assignExpr = &schema.Expr{
						Kind: "prop_set", Type: lhs.Type, Op: "=", Name: lhs.Name, OwnerType: lhs.OwnerType,
						FieldIndex: lhs.FieldIndex, Receiver: lhs.Receiver, Right: tmpExpr, Span: sp,
					}
				} else if lhs.Kind == "elem_get" {
					assignExpr = &schema.Expr{
						Kind: "elem_set", Type: lhs.Type, Op: "=", Receiver: lhs.Receiver,
						Args: append(lhs.Args, tmpExpr), Span: sp,
					}
				} else {
					assignExpr = &schema.Expr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: tmpExpr, Span: sp}
				}
				extraPrologue = append(extraPrologue, schema.Stmt{Kind: "expr", Expr: assignExpr, Span: sp})
			}
		}
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "loop", label: label})
		body := append(extraPrologue, c.lowerStmt(fo.Statement, loopScope, "")...)
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
		iterCaptured := false
		iterEnvSlot := -1
		if iterBind != nil {
			iterCaptured = iterBind.captured
			iterEnvSlot = iterBind.envSlot
		}
		return append(iterPre, schema.Stmt{
			Kind: "for_of", Label: label, Name: varName, Type: elemType, Expr: iterExpr,
			Captured: iterCaptured, EnvSlot: iterEnvSlot,
			Body: body, FreshEnv: loopScope.loopEnv || c.loopFreshEnvs[stmt], Span: sp,
		})
	case ast.KindSwitchStatement:
		sw := stmt.AsSwitchStatement()
		discPre, disc := c.lowerExprWithInlineStmts(fb, sw.Expression, "", scope)
		var cases []schema.SwitchCase
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "switch", label: label})
		if sw.CaseBlock != nil {
			for _, cl := range sw.CaseBlock.AsCaseBlock().Clauses.Nodes {
				var testExpr *schema.Expr
				var clStmts []*ast.Node
				if cl.Kind == ast.KindCaseClause {
					cc := cl.AsCaseOrDefaultClause()
					testExpr = c.lowerExpr(cc.Expression, disc.Type, scope)
					c.checkScalarCompat(disc.Type, testExpr.Type, sf, cc.Expression)
					clStmts = cc.Statements.Nodes
				} else {
					dc := cl.AsCaseOrDefaultClause()
					clStmts = dc.Statements.Nodes
				}
				caseScope := newHirScope(scope, fb, false)
				cBody := c.lowerBlockStmts(clStmts, caseScope)
				cases = append(cases, schema.SwitchCase{Test: testExpr, Body: cBody, Span: schema.NodeSpan(sf, cl)})
			}
		}
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
		return append(discPre, schema.Stmt{Kind: "switch", Label: label, Expr: disc, Cases: cases, Span: sp})
	case ast.KindBreakStatement:
		lbl := ""
		if bs := stmt.AsBreakStatement(); bs.Label != nil {
			lbl = bs.Label.Text()
		}
		cutoff := findUsingCutoffForJump(fb, false, lbl)
		cleanups := emitUsingCleanupsFrom(fb, cutoff)
		return append(cleanups, schema.Stmt{Kind: "break", Label: lbl, Span: sp})
	case ast.KindContinueStatement:
		lbl := ""
		if cs := stmt.AsContinueStatement(); cs.Label != nil {
			lbl = cs.Label.Text()
		}
		cutoff := findUsingCutoffForJump(fb, true, lbl)
		cleanups := emitUsingCleanupsFrom(fb, cutoff)
		return append(cleanups, schema.Stmt{Kind: "continue", Label: lbl, Span: sp})
	case ast.KindThrowStatement:
		fb.effects["throw"] = true
		pre, ex := c.lowerExprWithInlineStmts(fb, stmt.AsThrowStatement().Expression, "", scope)
		return append(pre, schema.Stmt{Kind: "throw", Expr: ex, Span: sp})
	case ast.KindTryStatement:
		fb.effects["try_stmt"] = true
		ts := stmt.AsTryStatement()
		tryScope := newHirScope(scope, fb, false)
		tryBody := c.lowerBlockStmts(ts.TryBlock.AsBlock().Statements.Nodes, tryScope)
		var catchVar, catchType string
		var catchCaptured bool
		var catchEnvSlot int
		var catchBody []schema.Stmt
		if ts.CatchClause != nil {
			cc := ts.CatchClause.AsCatchClause()
			catchScope := newHirScope(scope, fb, false)
			var catchPrologue []schema.Stmt
			if cc.VariableDeclaration != nil {
				vd := cc.VariableDeclaration.AsVariableDeclaration()
				catchType = "unknown" // Preserve runtime unknown tag -- NEVER fold to f64!
				if vd.Type != nil {
					catchType = c.resolveTypeNode(vd.Type, fb.typeSubst, 0)
				}
				if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
					catchVar = vd.Name().Text()
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
					cb := c.declareBinding(catchScope, sym, catchVar, catchType, true)
					catchCaptured = cb.captured
					catchEnvSlot = cb.envSlot
				} else if vd.Name() != nil {
					catchVar = fb.freshTemp("catch")
					catchScope.declare(nil, catchVar, catchType, false)
					srcExpr := &schema.Expr{Kind: "local", Type: catchType, Name: catchVar, Span: schema.NodeSpan(sf, cc.VariableDeclaration)}
					catchPrologue = c.lowerDestructuring(vd.Name(), srcExpr, catchType, true, catchScope, sf)
				}
			}
			catchBody = append(catchPrologue, c.lowerBlockStmts(cc.Block.AsBlock().Statements.Nodes, catchScope)...)
		}
		var finBody []schema.Stmt
		if ts.FinallyBlock != nil {
			finScope := newHirScope(scope, fb, false)
			finBody = c.lowerBlockStmts(ts.FinallyBlock.AsBlock().Statements.Nodes, finScope)
		}
		return []schema.Stmt{{
			Kind: "try", Body: tryBody, CatchVar: catchVar, CatchType: catchType,
			HasCatch: ts.CatchClause != nil,
			Captured: catchCaptured, EnvSlot: catchEnvSlot,
			CatchBody: catchBody, Finally: finBody, Span: sp,
		}}
	case ast.KindFunctionDeclaration:
		// Nested function declaration -> closure bound to local variable!
		fd := stmt.AsFunctionDeclaration()
		if fd.Body == nil || fd.Name() == nil {
			return nil
		}
		name := fd.Name().Text()
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
		clExpr := c.lowerClosureExpr(stmt, name, "", scope)
		b := c.declareBinding(scope, sym, name, clExpr.Type, true)
		return []schema.Stmt{{
			Kind: "var", Name: name, Type: clExpr.Type, Mutable: true,
			Captured: b.captured, EnvSlot: b.envSlot, Expr: clExpr, Span: sp,
		}}
	case ast.KindWithStatement:
		// Already diagnosed with r01-forbid-with in validateTsfgProhibitedAST.
		return nil
	case ast.KindForInStatement:
		c.addError("r01-forbid-for-in", "r01-dynamic", "semantic",
			"`for..in` dynamic key enumeration is forbidden in tsfg; use `for..of` or indexed loops", sf, stmt)
		return nil
	default:
		// NEVER silently drop any statement! Report an explicit structured diagnostic.
		c.addError("r01-unsupported-stmt", "r01-statements", "lowering",
			fmt.Sprintf("unsupported statement kind '%s' in tsfg", stmt.Kind.String()), sf, stmt)
		return nil
	}
}

func (c *hirCompiler) lowerVarDeclList(listNode *ast.Node, scope *hirScope) []schema.Stmt {
	if listNode.Flags&ast.NodeFlagsUsing != 0 && listNode.Flags&ast.NodeFlagsConst == 0 {
		return c.lowerUsingDeclList(listNode, scope)
	}
	vdl := listNode.AsVariableDeclarationList()
	isMut := listNode.Flags&ast.NodeFlagsConst == 0
	sf := scope.fn.file
	var out []schema.Stmt
	for _, d := range vdl.Declarations.Nodes {
		vd := d.AsVariableDeclaration()
		sp := schema.NodeSpan(sf, d)
		if vd.Name() == nil {
			continue
		}
		if vd.Name().Kind == ast.KindIdentifier {
			if !isMut && vd.Initializer != nil && c.resolveStaticClassAliasSym(vd.Initializer, 0) != nil {
				continue
			}
			name := vd.Name().Text()
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
			var varType string
			var initExpr *schema.Expr
			if vd.Type != nil {
				varType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
			}
			if vd.Initializer != nil {
				ctxTarget := ""
				if vd.Type != nil {
					ctxTarget = varType
				}
				var pre []schema.Stmt
				pre, initExpr = c.lowerExprWithInlineStmts(scope.fn, vd.Initializer, ctxTarget, scope)
				out = append(out, pre...)
				if vd.Type != nil {
					c.checkScalarCompat(varType, initExpr.Type, sf, vd.Initializer)
				} else if initExpr.Type != "" && (initExpr.Type != "unknown" || initExpr.Kind == "nullish" || initExpr.Kind == "binary" || initExpr.Kind == "ternary") {
					varType = initExpr.Type
				}
			}
			// Do NOT fall back to TS checker `f64` when `initExpr.Type == ""` (pending self-recursive return type
			// that will be backpatched by `backpatchSelfCallTypes`!).
			if varType == "" && (initExpr == nil || initExpr.Type != "") {
				varType = c.resolveParamOrVarType(vd.Type, vd.Initializer, d, scope.fn.typeSubst, scope.fn.checkerSubst)
			}
			b := c.declareBinding(scope, sym, name, varType, isMut)
			if !isMut && vd.Type != nil && initExpr != nil && initExpr.Type != "" && initExpr.Type != "unknown" && initExpr.Type != "never" {
				b.narrowed = c.narrowUnionByConstInit(varType, initExpr.Type)
			}
			out = append(out, schema.Stmt{
				Kind: "var", Name: name, Type: varType, Mutable: isMut,
				Captured: b.captured, EnvSlot: b.envSlot, Expr: initExpr, Span: sp,
			})
		} else {
			// Array / Object destructuring (including nested destructuring & explicit type annotation!)
			declType := ""
			if vd.Type != nil {
				declType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
			}
			var initExpr *schema.Expr
			if vd.Initializer != nil {
				var pre []schema.Stmt
				pre, initExpr = c.lowerExprWithInlineStmts(scope.fn, vd.Initializer, declType, scope)
				out = append(out, pre...)
				if declType != "" {
					c.checkScalarCompat(declType, initExpr.Type, sf, vd.Initializer)
				}
			} else {
				initExpr = &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			srcType := initExpr.Type
			if declType != "" {
				srcType = declType
			}
			tmpName := scope.fn.freshTemp("destr")
			scope.declare(nil, tmpName, srcType, false)
			out = append(out, schema.Stmt{Kind: "var", Name: tmpName, Type: srcType, Expr: initExpr, Span: sp})
			tmpRef := &schema.Expr{Kind: "local", Type: srcType, Name: tmpName, Span: sp}
			out = append(out, c.lowerDestructuring(vd.Name(), tmpRef, srcType, isMut, scope, sf)...)
		}
	}
	return out
}

func (c *hirCompiler) lowerDestructuring(pat *ast.Node, src *schema.Expr, srcType string, isMut bool, scope *hirScope, sf *ast.SourceFile) []schema.Stmt {
	return c.lowerDestructuringCore(pat, src, srcType, isMut, scope, sf, nil)
}

func (c *hirCompiler) lowerDestructuringCore(pat *ast.Node, src *schema.Expr, srcType string, isMut bool, scope *hirScope, sf *ast.SourceFile, targetMod *schema.Module) []schema.Stmt {
	var out []schema.Stmt
	sp := schema.NodeSpan(sf, pat)
	bindDestrLeaf := func(identNode *ast.Node, valExpr *schema.Expr, elNode *ast.Node) {
		vname := identNode.Text()
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(identNode))
		elSp := schema.NodeSpan(sf, elNode)
		if targetMod != nil && sym != nil {
			if g, ok := c.globalDecls[sym]; ok {
				if valExpr.Type != "" && valExpr.Type != "unknown" {
					g.Type = valExpr.Type
				}
				targetMod.GlobalIDs = append(targetMod.GlobalIDs, g.ID)
				out = append(out, schema.Stmt{
					Kind: "expr",
					Expr: &schema.Expr{
						Kind: "assign", Type: g.Type, Op: "=",
						Left:  &schema.Expr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: elSp},
						Right: valExpr, Span: elSp,
					},
					Span: elSp,
				})
				return
			}
		}
		b := c.declareBinding(scope, sym, vname, valExpr.Type, isMut)
		out = append(out, schema.Stmt{Kind: "var", Name: vname, Type: valExpr.Type, Mutable: isMut, Captured: b.captured, EnvSlot: b.envSlot, Expr: valExpr, Span: elSp})
	}
	switch pat.Kind {
	case ast.KindArrayBindingPattern:
		elems := pat.AsBindingPattern().Elements.Nodes
		for i, el := range elems {
			if el.Kind == ast.KindOmittedExpression {
				continue
			}
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.Name() == nil {
				continue
			}
			if be.DotDotDotToken != nil {
				elSp := schema.NodeSpan(sf, el)
				restT := resolveArrayRestSliceType(srcType, i)
				scope.fn.effects["alloc"] = true
				sliceExpr := &schema.Expr{
					Kind: "arr_op", Op: "slice", Type: restT, Receiver: src,
					Args: []*schema.Expr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}},
					Span: elSp,
				}
				if be.Name().Kind == ast.KindIdentifier {
					bindDestrLeaf(be.Name(), sliceExpr, el)
				} else {
					tmp := scope.fn.freshTemp("destr_rest")
					scope.declare(nil, tmp, sliceExpr.Type, false)
					out = append(out, schema.Stmt{Kind: "var", Name: tmp, Type: sliceExpr.Type, Expr: sliceExpr, Span: elSp})
					out = append(out, c.lowerDestructuringCore(be.Name(), &schema.Expr{Kind: "local", Type: sliceExpr.Type, Name: tmp, Span: sp}, sliceExpr.Type, isMut, scope, sf, targetMod)...)
				}
				continue
			}
			elType := resolveIndexedSlotType(srcType, i)
			idxExpr, elemType := c.lowerBoundedArrayDestrElem(src, srcType, i, elType, be.Initializer != nil, schema.NodeSpan(sf, el))
			if be.Initializer != nil {
				idxExpr = c.lowerDefaultOnUndefined(scope.fn, idxExpr, elemType, be.Initializer, scope, sf, schema.NodeSpan(sf, el))
			}
			if be.Name().Kind == ast.KindIdentifier {
				bindDestrLeaf(be.Name(), idxExpr, el)
			} else {
				tmp := scope.fn.freshTemp("destr_el")
				scope.declare(nil, tmp, idxExpr.Type, false)
				out = append(out, schema.Stmt{Kind: "var", Name: tmp, Type: idxExpr.Type, Expr: idxExpr, Span: schema.NodeSpan(sf, el)})
				out = append(out, c.lowerDestructuringCore(be.Name(), &schema.Expr{Kind: "local", Type: idxExpr.Type, Name: tmp, Span: sp}, idxExpr.Type, isMut, scope, sf, targetMod)...)
			}
		}
	case ast.KindObjectBindingPattern:
		elems := pat.AsBindingPattern().Elements.Nodes
		for _, el := range elems {
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.DotDotDotToken != nil {
				c.addError("r01-unsupported-rest", "r01-destructuring", "lowering",
					"rest destructuring (...rest) is not supported in tsfg", sf, el)
				continue
			}
			if be.Name() == nil {
				continue
			}
			propName := ""
			if be.PropertyName != nil {
				if pn, ok := schema.SafePropNameText(be.PropertyName); ok {
					propName = pn
				}
			} else if be.Name().Kind == ast.KindIdentifier {
				propName = be.Name().Text()
			}
			getExpr, fType, writeOnly := c.lowerMemberReadForDestr(src, srcType, propName, scope.fn, sf, el)
			if writeOnly {
				continue
			}
			if fType == "unknown" {
				if t := c.check.GetTypeAtLocation(be.Name()); t != nil {
					fType = c.resolveCheckerType(t, scope.fn.checkerSubst, 0)
					if getExpr != nil && getExpr.Type == "unknown" {
						getExpr.Type = fType
					}
				}
			}
			if be.Initializer != nil {
				getExpr = c.lowerDefaultOnUndefined(scope.fn, getExpr, fType, be.Initializer, scope, sf, schema.NodeSpan(sf, el))
			}
			if be.Name().Kind == ast.KindIdentifier {
				bindDestrLeaf(be.Name(), getExpr, el)
			} else {
				tmp := scope.fn.freshTemp("destr_prop")
				scope.declare(nil, tmp, getExpr.Type, false)
				out = append(out, schema.Stmt{Kind: "var", Name: tmp, Type: getExpr.Type, Expr: getExpr, Span: schema.NodeSpan(sf, el)})
				out = append(out, c.lowerDestructuringCore(be.Name(), &schema.Expr{Kind: "local", Type: getExpr.Type, Name: tmp, Span: sp}, getExpr.Type, isMut, scope, sf, targetMod)...)
			}
		}
	}
	return out
}

func resolveArrayRestSliceType(srcType string, startIdx int) string {
	clean := types.RemoveNullishUnion(srcType)
	if tup := types.ParseTupleTypes(clean); len(tup) > 0 {
		if startIdx >= len(tup) {
			return "Array<never>"
		}
		return "[" + strings.Join(tup[startIdx:], ",") + "]"
	}
	if elems := types.ExtractIndexableElems(clean); len(elems) > 0 {
		if len(elems) == 1 {
			return "Array<" + elems[0] + ">"
		}
		return "Array<" + types.CanonicalUnion(elems) + ">"
	}
	if clean == "string" {
		return "Array<string>"
	}
	return "Array<unknown>"
}

func (c *hirCompiler) lowerBoundedArrayDestrElem(src *schema.Expr, srcType string, i int, elType string, hasDefault bool, elSp schema.Span) (*schema.Expr, string) {
	elemExpr := &schema.Expr{
		Kind: "elem_get", Type: elType, Receiver: src,
		Args: []*schema.Expr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}},
		Span: elSp,
	}
	if !hasDefault {
		return elemExpr, elType
	}
	cleanSrc := types.RemoveNullishUnion(srcType)
	allIdx, allStr := allArmsIndexableLength(cleanSrc)
	var lenExpr *schema.Expr
	var idxCmp *schema.Expr
	if allIdx {
		lenExpr = &schema.Expr{Kind: "arr_op", Op: "length", Type: "u32", Receiver: src, Span: elSp}
		idxCmp = &schema.Expr{Kind: "int_lit", Type: "u32", IntVal: strconv.Itoa(i), Span: elSp}
	} else if allStr {
		lenExpr = &schema.Expr{Kind: "str_op", Op: "length", Type: "i32", Receiver: src, Span: elSp}
		idxCmp = &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}
	}
	if lenExpr == nil {
		return elemExpr, elType
	}
	guardedType := types.AddUndefinedUnion(elType)
	return &schema.Expr{
		Kind: "ternary",
		Type: guardedType,
		Cond: &schema.Expr{Kind: "binary", Op: "<", Type: "bool", Left: idxCmp, Right: lenExpr, Span: elSp},
		Then: elemExpr,
		Else: &schema.Expr{Kind: "undef", Type: "undefined", Span: elSp},
		Span: elSp,
	}, guardedType
}

func (c *hirCompiler) lowerDefaultOnUndefined(fb *hirFnBuild, rawExpr *schema.Expr, elType string, initNode *ast.Node, scope *hirScope, sf *ast.SourceFile, sp schema.Span) *schema.Expr {
	resType := removeUndefinedUnion(elType)
	defTarget := resType
	if defTarget == "never" || defTarget == "unknown" || defTarget == "" {
		defTarget = ""
	}
	defVal := c.lowerExpr(initNode, defTarget, scope)
	if defTarget != "" {
		c.checkScalarCompat(defTarget, defVal.Type, sf, initNode)
	}
	if resType == "never" || resType == "" || resType == "unknown" {
		resType = defVal.Type
	}
	rawType := elType
	if rawType == "" && rawExpr != nil {
		rawType = rawExpr.Type
	}
	tmpName := fb.allocTemp("ddef", rawType, sp)
	tmpRef := &schema.Expr{Kind: "local", Type: rawType, Name: tmpName, Span: sp}
	elseExpr := tmpRef
	if rawType != resType {
		elseExpr = &schema.Expr{Kind: "cast", Type: resType, Left: tmpRef, Span: sp}
	}
	return &schema.Expr{
		Kind: "seq",
		Type: resType,
		Args: []*schema.Expr{
			{Kind: "assign", Type: rawType, Op: "=", Left: tmpRef, Right: rawExpr, Span: sp},
			{
				Kind: "ternary",
				Type: resType,
				Cond: &schema.Expr{
					Kind:  "binary",
					Type:  "bool",
					Op:    "===",
					Left:  tmpRef,
					Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
					Span:  sp,
				},
				Then: defVal,
				Else: elseExpr,
				Span: sp,
			},
		},
		Span: sp,
	}
}
