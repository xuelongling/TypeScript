// SPDX-License-Identifier: Apache-2.0
// Function body return type inference, AST termination analysis, and generic pattern unification.
package hir

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) inferBodyReturnHirType(bodyNode *ast.Node, scope *hirScope) string {
	if bodyNode == nil {
		return "void"
	}
	if bodyNode.Kind != ast.KindBlock {
		return c.inferExprHirType(bodyNode, scope)
	}
	var retTypes []string
	hasBareReturn := false
	hasValueReturn := false
	sawUnknownReturn := false
	var bindPat func(pat *ast.Node, srcType string, sc *hirScope)
	bindPat = func(pat *ast.Node, srcType string, sc *hirScope) {
		if pat == nil {
			return
		}
		switch pat.Kind {
		case ast.KindIdentifier:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
			sc.declare(sym, pat.Text(), srcType, true)
		case ast.KindArrayBindingPattern:
			for i, el := range pat.AsBindingPattern().Elements.Nodes {
				if el.Kind != ast.KindBindingElement {
					continue
				}
				be := el.AsBindingElement()
				if be.Name() == nil {
					continue
				}
				if be.DotDotDotToken != nil {
					restT := resolveArrayRestSliceType(srcType, i)
					bindPat(be.Name(), restT, sc)
					continue
				}
				elT := ""
				if srcType != "" {
					elT = resolveIndexedSlotType(srcType, i)
					if be.Initializer != nil {
						elT = removeUndefinedUnion(elT)
						if elT == "never" || elT == "" || elT == "unknown" {
							elT = c.inferExprHirType(be.Initializer, sc)
						}
					}
				}
				bindPat(be.Name(), elT, sc)
			}
		case ast.KindObjectBindingPattern:
			for _, el := range pat.AsBindingPattern().Elements.Nodes {
				if el.Kind != ast.KindBindingElement {
					continue
				}
				be := el.AsBindingElement()
				if be.Name() == nil || be.DotDotDotToken != nil {
					continue
				}
				var key string
				if be.PropertyName != nil {
					key, _ = schema.SafePropNameText(be.PropertyName)
				} else if be.Name().Kind == ast.KindIdentifier {
					key = be.Name().Text()
				}
				fT := ""
				if srcType != "" {
					fT, _ = c.resolveMemberField(srcType, key)
					if be.Initializer != nil {
						fT = removeUndefinedUnion(fT)
						if fT == "never" || fT == "" || fT == "unknown" {
							fT = c.inferExprHirType(be.Initializer, sc)
						}
					}
				}
				bindPat(be.Name(), fT, sc)
			}
		}
	}
	var walkStmt func(n *ast.Node, sc *hirScope)
	walkStmt = func(n *ast.Node, sc *hirScope) {
		if n == nil {
			return
		}
		switch n.Kind {
		case ast.KindArrowFunction, ast.KindFunctionExpression:
			return
		case ast.KindBlock:
			childSc := newHirScope(sc, sc.fn, false)
			if stmts := n.AsBlock().Statements; stmts != nil {
				for _, st := range stmts.Nodes {
					walkStmt(st, childSc)
				}
			}
		case ast.KindVariableStatement:
			vdl := n.AsVariableStatement().DeclarationList.AsVariableDeclarationList()
			for _, d := range vdl.Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				var vt string
				if vd.Type != nil {
					vt = c.resolveTypeNode(vd.Type, sc.fn.typeSubst, 0)
				} else if vd.Initializer != nil {
					vt = c.inferExprHirType(vd.Initializer, sc)
				}
				if vt != "" {
					bindPat(vd.Name(), vt, sc)
				} else if c.inferringPreScan && vt == "" {
					bindPat(vd.Name(), "", sc)
				}
			}
		case ast.KindReturnStatement:
			rs := n.AsReturnStatement()
			if rs.Expression != nil {
				hasValueReturn = true
				t := c.inferExprHirType(rs.Expression, sc)
				if t == "unknown" {
					sawUnknownReturn = true
				} else if t != "" {
					retTypes = append(retTypes, t)
				}
			} else {
				hasBareReturn = true
			}
		case ast.KindFunctionDeclaration:
			fd := n.AsFunctionDeclaration()
			if fd.Name() != nil && fd.Body != nil {
				fnSym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				var pStrs []string
				fnScope := newHirScope(sc, sc.fn, false)
				for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, sc.fn.typeSubst, 0)
					} else if pd.Initializer != nil {
						if it := c.inferExprHirType(pd.Initializer, fnScope); it != "" && it != "unknown" {
							pt = it
						}
					}
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					pStrs = append(pStrs, pt)
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
						psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						fnScope.declare(psym, pd.Name().Text(), pt, true)
					}
				}
				retT := "unknown"
				if fd.Type != nil {
					retT = c.resolveTypeNode(fd.Type, sc.fn.typeSubst, 0)
				} else {
					retT = c.inferBodyReturnHirType(fd.Body, fnScope)
					if retT == "" {
						retT = "unknown"
					}
				}
				sc.declare(fnSym, fd.Name().Text(), types.FormatFnSigType(pStrs, retT), false)
			}
		case ast.KindIfStatement:
			ifs := n.AsIfStatement()
			walkStmt(ifs.ThenStatement, sc)
			walkStmt(ifs.ElseStatement, sc)
		case ast.KindWhileStatement:
			walkStmt(n.AsWhileStatement().Statement, sc)
		case ast.KindDoStatement:
			walkStmt(n.AsDoStatement().Statement, sc)
		case ast.KindForStatement:
			fs := n.AsForStatement()
			childSc := newHirScope(sc, sc.fn, false)
			if fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList {
				for _, d := range fs.Initializer.AsVariableDeclarationList().Declarations.Nodes {
					vd := d.AsVariableDeclaration()
					if vd.Name() != nil {
						var vt string
						if vd.Type != nil {
							vt = c.resolveTypeNode(vd.Type, sc.fn.typeSubst, 0)
						} else if vd.Initializer != nil {
							vt = c.inferExprHirType(vd.Initializer, childSc)
						}
						if vt != "" && vt != "unknown" {
							bindPat(vd.Name(), vt, childSc)
						}
					}
				}
			}
			walkStmt(fs.Statement, childSc)
		case ast.KindForOfStatement:
			fo := n.AsForInOrOfStatement()
			childSc := newHirScope(sc, sc.fn, false)
			if fo.Initializer != nil && fo.Initializer.Kind == ast.KindVariableDeclarationList {
				decls := fo.Initializer.AsVariableDeclarationList().Declarations.Nodes
				if len(decls) > 0 {
					vd := decls[0].AsVariableDeclaration()
					elemT := ""
					if vd.Type != nil {
						elemT = c.resolveTypeNode(vd.Type, sc.fn.typeSubst, 0)
					} else if fo.Expression != nil {
						iterT := types.RemoveNullishUnion(c.inferExprHirType(fo.Expression, sc))
						if el, ok := types.ExtractIndexableElem(iterT); ok {
							elemT = el
						} else if tup := types.ParseTupleTypes(iterT); len(tup) > 0 {
							elemT = types.CanonicalUnion(tup)
						} else if iterT == "string" {
							elemT = "string"
						} else if el, ok := types.ParseGenericArg(iterT, "Set"); ok {
							elemT = el
						} else if kT, vT, ok := types.ParseTwoGenericArgs(iterT, "Map"); ok {
							elemT = "[" + kT + "," + vT + "]"
						}
					}
					if elemT != "" && elemT != "unknown" && vd.Name() != nil {
						bindPat(vd.Name(), elemT, childSc)
					}
				}
			}
			walkStmt(fo.Statement, childSc)
		case ast.KindSwitchStatement:
			if cb := n.AsSwitchStatement().CaseBlock; cb != nil {
				for _, cl := range cb.AsCaseBlock().Clauses.Nodes {
					for _, st := range cl.Statements() {
						walkStmt(st, sc)
					}
				}
			}
		case ast.KindTryStatement:
			ts := n.AsTryStatement()
			walkStmt(ts.TryBlock, sc)
			if ts.CatchClause != nil {
				walkStmt(ts.CatchClause.AsCatchClause().Block, sc)
			}
			walkStmt(ts.FinallyBlock, sc)
		case ast.KindLabeledStatement:
			walkStmt(n.AsLabeledStatement().Statement, sc)
		}
	}
	walkStmt(bodyNode, scope)
	if sawUnknownReturn {
		return "unknown"
	}
	if len(retTypes) == 0 {
		if hasValueReturn {
			if c.inferringPreScan {
				return ""
			}
			return "unknown"
		}
		return "void"
	}
	res := types.CanonicalUnion(retTypes)
	if hasBareReturn || !astStmtAlwaysTerminates(bodyNode) {
		return types.AddUndefinedUnion(res)
	}
	return res
}

func astStmtsAlwaysTerminate(stmts []*ast.Node) bool {
	for _, st := range stmts {
		if astStmtAlwaysTerminates(st) {
			return true
		}
	}
	return false
}

func astStmtHasMatchingBreak(n *ast.Node, targetLabel string, matchUnlabeled bool) bool {
	if n == nil {
		return false
	}
	found := false
	var walk func(cur *ast.Node, inNestedLoopOrSwitch bool)
	walk = func(cur *ast.Node, inNestedLoopOrSwitch bool) {
		if cur == nil || found {
			return
		}
		switch cur.Kind {
		case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindFunctionDeclaration:
			return
		case ast.KindBreakStatement:
			bs := cur.AsBreakStatement()
			if bs.Label == nil {
				if matchUnlabeled && !inNestedLoopOrSwitch {
					found = true
				}
			} else if targetLabel != "" && bs.Label.Text() == targetLabel {
				found = true
			}
			return
		case ast.KindWhileStatement, ast.KindDoStatement, ast.KindForStatement, ast.KindForOfStatement, ast.KindForInStatement, ast.KindSwitchStatement:
			cur.ForEachChild(func(ch *ast.Node) bool {
				walk(ch, true)
				return false
			})
			return
		}
		cur.ForEachChild(func(ch *ast.Node) bool {
			walk(ch, inNestedLoopOrSwitch)
			return false
		})
	}
	walk(n, false)
	return found
}

func astStmtHasMatchingContinueAnyLabel(n *ast.Node, activeLabels map[string]bool) bool {
	if n == nil {
		return false
	}
	found := false
	var walk func(cur *ast.Node, inNestedLoop bool)
	walk = func(cur *ast.Node, inNestedLoop bool) {
		if cur == nil || found {
			return
		}
		switch cur.Kind {
		case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindFunctionDeclaration:
			return
		case ast.KindContinueStatement:
			cs := cur.AsContinueStatement()
			if cs.Label == nil {
				if !inNestedLoop {
					found = true
				}
			} else if len(activeLabels) > 0 && activeLabels[cs.Label.Text()] {
				found = true
			}
			return
		case ast.KindWhileStatement, ast.KindDoStatement, ast.KindForStatement, ast.KindForOfStatement, ast.KindForInStatement:
			cur.ForEachChild(func(ch *ast.Node) bool {
				walk(ch, true)
				return false
			})
			return
		}
		cur.ForEachChild(func(ch *ast.Node) bool {
			walk(ch, inNestedLoop)
			return false
		})
	}
	walk(n, false)
	return found
}

func astStmtAlwaysTerminates(n *ast.Node) bool {
	return astStmtAlwaysTerminatesWithLabels(n, nil)
}

func astStmtAlwaysTerminatesWithLabels(n *ast.Node, activeLabels map[string]bool) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindReturnStatement, ast.KindThrowStatement:
		return true
	case ast.KindBlock:
		if stmts := n.AsBlock().Statements; stmts != nil {
			for _, st := range stmts.Nodes {
				if astStmtAlwaysTerminatesWithLabels(st, activeLabels) {
					return true
				}
			}
		}
		return false
	case ast.KindIfStatement:
		ifs := n.AsIfStatement()
		return ifs.ElseStatement != nil && astStmtAlwaysTerminatesWithLabels(ifs.ThenStatement, activeLabels) && astStmtAlwaysTerminatesWithLabels(ifs.ElseStatement, activeLabels)
	case ast.KindSwitchStatement:
		cb := n.AsSwitchStatement().CaseBlock
		if cb == nil {
			return false
		}
		hasDefault := false
		clauses := cb.AsCaseBlock().Clauses.Nodes
		for i, cl := range clauses {
			if cl.Kind == ast.KindDefaultClause {
				hasDefault = true
			}
			stmts := cl.Statements()
			if len(stmts) == 0 {
				if i == len(clauses)-1 {
					return false
				}
				continue
			}
			for _, st := range stmts {
				if astStmtHasMatchingBreak(st, "", true) {
					return false
				}
			}
			term := false
			for _, st := range stmts {
				if astStmtAlwaysTerminatesWithLabels(st, activeLabels) {
					term = true
					break
				}
			}
			if !term {
				if i == len(clauses)-1 {
					return false
				}
			}
		}
		return hasDefault
	case ast.KindTryStatement:
		ts := n.AsTryStatement()
		if ts.FinallyBlock != nil && astStmtAlwaysTerminatesWithLabels(ts.FinallyBlock, activeLabels) {
			return true
		}
		if ts.CatchClause == nil {
			return astStmtAlwaysTerminatesWithLabels(ts.TryBlock, activeLabels)
		}
		return astStmtAlwaysTerminatesWithLabels(ts.TryBlock, activeLabels) && astStmtAlwaysTerminatesWithLabels(ts.CatchClause.AsCatchClause().Block, activeLabels)
	case ast.KindLabeledStatement:
		ls := n.AsLabeledStatement()
		lbl := ""
		if ls.Label != nil {
			lbl = ls.Label.Text()
		}
		if astStmtHasMatchingBreak(ls.Statement, lbl, false) {
			return false
		}
		nextLabels := map[string]bool{}
		for k, v := range activeLabels {
			nextLabels[k] = v
		}
		if lbl != "" {
			nextLabels[lbl] = true
		}
		return astStmtAlwaysTerminatesWithLabels(ls.Statement, nextLabels)
	case ast.KindDoStatement:
		ds := n.AsDoStatement()
		if !astStmtHasMatchingBreak(ds.Statement, "", true) {
			if astStmtAlwaysTerminatesWithLabels(ds.Statement, activeLabels) && !astStmtHasMatchingContinueAnyLabel(ds.Statement, activeLabels) {
				return true
			}
			if ds.Expression != nil && ds.Expression.Kind == ast.KindTrueKeyword {
				return true
			}
		}
		return false
	case ast.KindWhileStatement:
		ws := n.AsWhileStatement()
		if ws.Expression != nil && ws.Expression.Kind == ast.KindTrueKeyword && !astStmtHasMatchingBreak(ws.Statement, "", true) {
			return true
		}
		return false
	case ast.KindForStatement:
		fs := n.AsForStatement()
		if (fs.Condition == nil || fs.Condition.Kind == ast.KindTrueKeyword) && !astStmtHasMatchingBreak(fs.Statement, "", true) {
			return true
		}
		return false
	}
	return false
}

// inferExprHirType computes the exact fixed-width HIR type of an AST expression
// purely without emitting HIR nodes, closures, or side effects.
func singleNullishScalarInUnion(u string) string {
	found := ""
	for _, arm := range types.SplitUnionTopLevel(u) {
		if arm == "null" || arm == "undefined" || arm == "never" {
			continue
		}
		if !prelude.ScalarTypes[arm] || arm == "bool" {
			return ""
		}
		if found != "" && found != arm {
			return ""
		}
		found = arm
	}
	return found
}

func (c *hirCompiler) inferConstExprHirType(expr *ast.Node, scope *hirScope, depth int) string {
	if expr == nil || depth > 8 {
		return "unknown"
	}
	for expr.Kind == ast.KindParenthesizedExpression {
		expr = expr.AsParenthesizedExpression().Expression
	}
	switch expr.Kind {
	case ast.KindArrayLiteralExpression:
		al := expr.AsArrayLiteralExpression()
		var elTypes []string
		var dynElemTypes []string
		hasDynSpread := false
		for _, el := range al.Elements.Nodes {
			if el.Kind == ast.KindSpreadElement {
				st := c.inferConstExprHirType(el.AsSpreadElement().Expression, scope, depth+1)
				if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(st)); isTup {
					for _, te := range tupElems {
						roTe := c.makeReadonlyType(te, 0)
						elTypes = append(elTypes, roTe)
						dynElemTypes = append(dynElemTypes, roTe)
					}
				} else {
					hasDynSpread = true
					for _, se := range spreadElemTypes(st) {
						dynElemTypes = append(dynElemTypes, c.makeReadonlyType(se, 0))
					}
				}
			} else {
				et := c.inferConstExprHirType(el, scope, depth+1)
				elTypes = append(elTypes, et)
				dynElemTypes = append(dynElemTypes, et)
			}
		}
		if hasDynSpread {
			if len(dynElemTypes) == 0 {
				return "ReadonlyArray<never>"
			}
			return "ReadonlyArray<" + types.CanonicalUnion(dynElemTypes) + ">"
		}
		return "ro:[" + strings.Join(elTypes, ",") + "]"
	case ast.KindObjectLiteralExpression:
		ol := expr.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return c.internStructLitWithOpenVal(nil, nil, "")
		}
		var fields []schema.Field
		allStatic := true
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := schema.SafePropNameText(pa.Name()); ok {
					fields = append(fields, schema.Field{
						Name:     pname,
						Type:     c.inferConstExprHirType(pa.Initializer, scope, depth+1),
						Readonly: true,
					})
				} else {
					allStatic = false
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := schema.SafePropNameText(sa.Name()); ok {
					fields = append(fields, schema.Field{
						Name:     pname,
						Type:     c.inferExprHirType(sa.Name(), scope),
						Readonly: true,
					})
				} else {
					allStatic = false
				}
			default:
				allStatic = false
			}
		}
		if allStatic {
			return c.internStructLitWithOpenVal(fields, nil, "")
		}
		return c.makeReadonlyType(c.inferExprHirType(expr, scope), 0)
	case ast.KindConditionalExpression:
		ce := expr.AsConditionalExpression()
		tt := c.inferConstExprHirType(ce.WhenTrue, scope, depth+1)
		et := c.inferConstExprHirType(ce.WhenFalse, scope, depth+1)
		if tt != "" && tt != "unknown" && et != "" && et != "unknown" {
			if tt == et {
				return tt
			}
			return mergeHirUnionTypes(tt, et)
		}
	}
	return c.inferExprHirType(expr, scope)
}

func (c *hirCompiler) unifyTypePattern(pattern *ast.Node, actual string, tpIdx map[string]int, out map[string]string) {
	c.unifyTypePatternEx(pattern, actual, tpIdx, out, nil)
}

func (c *hirCompiler) unifyTypePatternEx(pattern *ast.Node, actual string, tpIdx map[string]int, out map[string]string, authUnknown map[string]bool) {
	if pattern == nil || actual == "" || (actual == "unknown" && authUnknown == nil) {
		return
	}
	switch pattern.Kind {
	case ast.KindTypeReference:
		tr := pattern.AsTypeReferenceNode()
		name := schema.EntityNameText(tr.TypeName)
		if _, isTP := tpIdx[name]; isTP {
			if actual == "unknown" {
				if authUnknown != nil {
					if prev, exists := out[name]; !exists || prev == "" || prev == "unknown" || prev == "never" {
						out[name] = "unknown"
					}
					authUnknown[name] = true
				}
				return
			}
			if prev, exists := out[name]; !exists || prev == "" || prev == "unknown" || prev == "never" {
				out[name] = actual
			} else if actual != "" && actual != "unknown" && actual != "never" && prev != actual {
				actToPrevErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(prev, actual, nil, nil, 0) })
				if actToPrevErr {
					prevToActErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(actual, prev, nil, nil, 0) })
					if !prevToActErr {
						out[name] = actual
					} else {
						prevNN := types.RemoveNullishUnion(prev)
						actNN := types.RemoveNullishUnion(actual)
						if prevNN == "" || prevNN == "never" || actNN == "" || actNN == "never" || prevNN == actNN {
							out[name] = mergeHirUnionTypes(prev, actual)
						} else {
							p2aNN, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(actNN, prevNN, nil, nil, 0) })
							a2pNN, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(prevNN, actNN, nil, nil, 0) })
							if !p2aNN || !a2pNN {
								base := actNN
								if !a2pNN {
									base = prevNN
								}
								merged := base
								if slices.Contains(types.SplitUnionTopLevel(prev), "null") || slices.Contains(types.SplitUnionTopLevel(actual), "null") {
									merged = mergeHirUnionTypes(merged, "null")
								}
								if slices.Contains(types.SplitUnionTopLevel(prev), "undefined") || slices.Contains(types.SplitUnionTopLevel(actual), "undefined") {
									merged = mergeHirUnionTypes(merged, "undefined")
								}
								out[name] = merged
							}
						}
					}
				}
			}
			return
		}
		// Expand generic/non-generic type aliases (`type MyPair<A, B> = [A, B];`) during unification!
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 && tr.TypeArguments != nil {
					aliasTpIdx := map[string]int{}
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() != nil {
							aliasTpIdx[tp.Name().Text()] = i
						}
					}
					aliasBound := map[string]string{}
					c.unifyTypePattern(ad.Type, actual, aliasTpIdx, aliasBound)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() != nil && i < len(tr.TypeArguments.Nodes) {
							if boundVal, ok := aliasBound[tp.Name().Text()]; ok {
								c.unifyTypePattern(tr.TypeArguments.Nodes[i], boundVal, tpIdx, out)
							}
						}
					}
					return
				}
				c.unifyTypePattern(ad.Type, actual, tpIdx, out)
				return
			}
		}
		if tr.TypeArguments != nil {
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
			if c.isPreludeSymbol(sym) {
				if elem, ok := types.ParseGenericArg(actual, name); ok && len(tr.TypeArguments.Nodes) == 1 {
					c.unifyTypePattern(tr.TypeArguments.Nodes[0], elem, tpIdx, out)
					return
				}
				if (name == "Array" || name == "ReadonlyArray") && len(tr.TypeArguments.Nodes) == 1 {
					if elem, _, ok := types.ParseArrayLikeElem(actual); ok {
						c.unifyTypePattern(tr.TypeArguments.Nodes[0], elem, tpIdx, out)
						return
					}
				}
				if k, v, ok := types.ParseTwoGenericArgs(actual, name); ok && len(tr.TypeArguments.Nodes) == 2 {
					c.unifyTypePattern(tr.TypeArguments.Nodes[0], k, tpIdx, out)
					c.unifyTypePattern(tr.TypeArguments.Nodes[1], v, tpIdx, out)
					return
				}
			}
			// Match monomorphized generic class or generic interface (e.g. `Box<T>` against `type:/src/a.ts:Box__i8` or `iface:/src/a.ts:Box__i8`)
			if subst := c.classTypeSubst[actual]; len(subst) > 0 && sym != nil {
				var tpNodes []*ast.Node
				if classDecl, ok := c.classDecls[sym]; ok {
					if cd := classDecl.AsClassDeclaration(); cd.TypeParameters != nil {
						tpNodes = cd.TypeParameters.Nodes
					}
				} else if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
					if id := ifaceDecl.AsInterfaceDeclaration(); id.TypeParameters != nil {
						tpNodes = id.TypeParameters.Nodes
					}
				}
				for i, tp := range tpNodes {
					if i < len(tr.TypeArguments.Nodes) && tp.Name() != nil {
						if concrete, exists := subst[tp.Name().Text()]; exists {
							c.unifyTypePattern(tr.TypeArguments.Nodes[i], concrete, tpIdx, out)
						}
					}
				}
				if len(tpNodes) > 0 {
					return
				}
			}
			// Structural unification against a generic interface declaration (e.g. `unbox({ v: 1 as i8 })` for `Box<T> { v: T }`)
			if sym != nil && c.typeByID[actual] != nil {
				if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
					id := ifaceDecl.AsInterfaceDeclaration()
					if id.TypeParameters != nil && len(id.TypeParameters.Nodes) > 0 {
						ifaceTpIdx := map[string]int{}
						for i, tp := range id.TypeParameters.Nodes {
							if tp.Name() != nil {
								ifaceTpIdx[tp.Name().Text()] = i
							}
						}
						ifaceBound := map[string]string{}
						decls := c.ifaceMergedDecls[sym]
						if len(decls) == 0 {
							decls = []*ast.Node{ifaceDecl}
						}
						for _, d := range decls {
							did := d.AsInterfaceDeclaration()
							if did == nil || did.Members == nil {
								continue
							}
							for _, m := range did.Members.Nodes {
								switch m.Kind {
								case ast.KindPropertySignature:
									ps := m.AsPropertySignatureDeclaration()
									if fname, okF := schema.SafePropNameText(ps.Name()); okF && ps.Type != nil {
										if ft, _ := c.resolveMemberField(actual, fname); ft != "" && ft != "unknown" {
											c.unifyTypePattern(ps.Type, ft, ifaceTpIdx, ifaceBound)
										}
									}
								case ast.KindMethodSignature:
									ms := m.AsMethodSignatureDeclaration()
									if mname, okM := schema.SafePropNameText(ms.Name()); okM {
										if mSlot := c.findMethod(c.typeByID[actual], mname, "method"); mSlot != nil {
											mp, mr := c.resolveMethodSlotSig(*mSlot)
											for i, p := range schema.RuntimeParamNodes(ms.Parameters) {
												if i < len(mp) {
													c.unifyTypePattern(p.AsParameterDeclaration().Type, mp[i], ifaceTpIdx, ifaceBound)
												}
											}
											if ms.Type != nil && mr != "" && mr != "unknown" {
												c.unifyTypePattern(ms.Type, mr, ifaceTpIdx, ifaceBound)
											}
										}
									}
								}
							}
						}
						for i, tp := range id.TypeParameters.Nodes {
							if tp.Name() != nil && i < len(tr.TypeArguments.Nodes) {
								if boundVal, okB := ifaceBound[tp.Name().Text()]; okB {
									c.unifyTypePattern(tr.TypeArguments.Nodes[i], boundVal, tpIdx, out)
								}
							}
						}
						return
					}
				}
			}
		}
	case ast.KindArrayType:
		if elem, _, ok := types.ParseArrayLikeElem(actual); ok {
			c.unifyTypePattern(pattern.AsArrayTypeNode().ElementType, elem, tpIdx, out)
		}
	case ast.KindFunctionType:
		ft := pattern.AsFunctionTypeNode()
		actParams, actRet, ok := types.ParseFnSigType(actual)
		if ok {
			for i, p := range schema.RuntimeParamNodes(ft.Parameters) {
				if i < len(actParams) {
					c.unifyTypePattern(p.AsParameterDeclaration().Type, actParams[i], tpIdx, out)
				}
			}
			if ft.Type != nil && actRet != "" {
				c.unifyTypePattern(ft.Type, actRet, tpIdx, out)
			}
		}
	case ast.KindTupleType:
		tt := pattern.AsTupleTypeNode()
		actElems := types.ParseTupleTypes(actual)
		if len(actElems) > 0 {
			for i, el := range tt.Elements.Nodes {
				if i < len(actElems) {
					if el.Kind == ast.KindNamedTupleMember {
						c.unifyTypePattern(el.AsNamedTupleMember().Type, actElems[i], tpIdx, out)
					} else {
						c.unifyTypePattern(el, actElems[i], tpIdx, out)
					}
				}
			}
		} else if elem, _, ok := types.ParseArrayLikeElem(actual); ok {
			for _, el := range tt.Elements.Nodes {
				if el.Kind == ast.KindNamedTupleMember {
					c.unifyTypePattern(el.AsNamedTupleMember().Type, elem, tpIdx, out)
				} else {
					c.unifyTypePattern(el, elem, tpIdx, out)
				}
			}
		}
	case ast.KindUnionType:
		ut := pattern.AsUnionTypeNode()
		nonNullAct := types.RemoveNullishUnion(actual)
		if nonNullAct != "" && nonNullAct != "never" {
			for _, m := range ut.Types.Nodes {
				if m.Kind != ast.KindUndefinedKeyword && m.Kind != ast.KindNullKeyword {
					c.unifyTypePattern(m, nonNullAct, tpIdx, out)
				}
			}
		}
	case ast.KindTypeLiteral:
		tl := pattern.AsTypeLiteralNode()
		if td := c.typeByID[actual]; td != nil && tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				if m.Kind == ast.KindPropertySignature {
					ps := m.AsPropertySignatureDeclaration()
					if fname, ok := schema.SafePropNameText(ps.Name()); ok && ps.Type != nil {
						if ft, _ := c.resolveMemberField(actual, fname); ft != "" && ft != "unknown" {
							c.unifyTypePattern(ps.Type, ft, tpIdx, out)
						}
					}
				}
			}
		}
	case ast.KindParenthesizedType:
		c.unifyTypePattern(pattern.AsParenthesizedTypeNode().Type, actual, tpIdx, out)
	case ast.KindTypeOperator:
		c.unifyTypePattern(pattern.AsTypeOperatorNode().Type, actual, tpIdx, out)
	}
}

// inferGenericCallReturnPure infers the return type of a generic function or method call
// without mutating `c.functions`, `c.monoFnCache`, or diagnostics (used during speculative
// override checking and synthetic `__tsfg_mtp_*` calls).
func (c *hirCompiler) inferGenericCallReturnPure(fnDecl *ast.Node, ownerTD *schema.TypeDecl, strArgs []string) string {
	if fnDecl == nil || c.synthInferDepth > 6 {
		return ""
	}
	var tps []*ast.Node
	var params []*ast.Node
	var retNode, body *ast.Node
	switch fnDecl.Kind {
	case ast.KindFunctionDeclaration:
		fd := fnDecl.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			tps = fd.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(fd.Parameters)
		retNode = fd.Type
		body = fd.Body
	case ast.KindMethodDeclaration:
		md := fnDecl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			tps = md.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(md.Parameters)
		retNode = md.Type
		body = md.Body
	default:
		return ""
	}
	subst := map[string]string{}
	ownerID := ""
	if ownerTD != nil {
		if !schema.HasStaticModifier(fnDecl) {
			ownerID = ownerTD.ID
		}
		for k, v := range c.classTypeSubst[ownerTD.ID] {
			subst[k] = v
		}
	}
	for i, tp := range tps {
		if i < len(strArgs) && tp.Name() != nil {
			subst[tp.Name().Text()] = strArgs[i]
		}
	}
	if retNode != nil {
		return c.resolveTypeNode(retNode, subst, 0)
	}
	if body == nil {
		return ""
	}
	sf := ast.GetSourceFileOfNode(fnDecl)
	if sf == nil {
		return ""
	}
	tempFB := &hirFnBuild{
		file:       sf,
		ownerClass: ownerID,
		typeSubst:  subst,
	}
	tempScope := newHirScope(nil, tempFB, true)
	if ownerID != "" && !schema.HasStaticModifier(fnDecl) {
		tempScope.declare(nil, "this", ownerID, false)
	}
	for _, p := range params {
		pd := p.AsParameterDeclaration()
		if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
			pt := "unknown"
			if pd.Type != nil {
				pt = c.resolveTypeNode(pd.Type, subst, 0)
			}
			if pd.QuestionToken != nil {
				pt = types.AddUndefinedUnion(pt)
			}
			psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			tempScope.declare(psym, pd.Name().Text(), pt, true)
		}
	}
	savedPreScan := c.inferringPreScan
	c.inferringPreScan = true
	c.synthInferDepth++
	var rt string
	c.runSpeculative(func() {
		rt = c.inferBodyReturnHirType(body, tempScope)
	})
	c.synthInferDepth--
	c.inferringPreScan = savedPreScan
	if rt == "" || rt == "unknown" {
		return ""
	}
	return rt
}
