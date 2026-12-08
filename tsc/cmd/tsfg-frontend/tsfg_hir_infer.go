// SPDX-License-Identifier: Apache-2.0
// Side-Effect-Free AST Fixed-Width Scalar Type Inference and Pattern Unification
// for the official Go TypeScript 7.0.2 -> `tsfg.hir.v1` Compiler.
package main

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
)

func parseSpanOwnerArrayType(ownerType string) (elems []string, anyRO bool, allArrays bool) {
	arms := splitUnionTopLevel(ownerType)
	if len(arms) == 0 {
		return nil, false, false
	}
	allArrays = true
	seen := map[string]bool{}
	for _, arm := range arms {
		el, isRO, ok := parseArrayLikeElem(arm)
		if !ok {
			allArrays = false
			continue
		}
		if isRO {
			anyRO = true
		}
		if el != "" && !seen[el] {
			seen[el] = true
			elems = append(elems, el)
		}
	}
	return elems, anyRO, allArrays
}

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
					key, _ = safePropNameText(be.PropertyName)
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
				for _, p := range runtimeParamNodes(fd.Parameters) {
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
						pt = addUndefinedUnion(pt)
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
				sc.declare(fnSym, fd.Name().Text(), formatFnSigType(pStrs, retT), false)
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
						iterT := removeNullishUnion(c.inferExprHirType(fo.Expression, sc))
						if el, ok := extractIndexableElem(iterT); ok {
							elemT = el
						} else if tup := parseTupleTypes(iterT); len(tup) > 0 {
							elemT = canonicalUnion(tup)
						} else if iterT == "string" {
							elemT = "string"
						} else if el, ok := parseGenericTypeArg(iterT, "Set"); ok {
							elemT = el
						} else if kT, vT, ok := parseTwoGenericTypeArgs(iterT, "Map"); ok {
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
	res := canonicalUnion(retTypes)
	if hasBareReturn || !astStmtAlwaysTerminates(bodyNode) {
		return addUndefinedUnion(res)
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
	for _, arm := range splitUnionTopLevel(u) {
		if arm == "null" || arm == "undefined" || arm == "never" {
			continue
		}
		if !tsfgScalarTypes[arm] || arm == "bool" {
			return ""
		}
		if found != "" && found != arm {
			return ""
		}
		found = arm
	}
	return found
}

func (c *hirCompiler) inferExprHirType(node *ast.Node, scope *hirScope) string {
	if node == nil {
		return "unknown"
	}
	fb := scope.fn
	switch node.Kind {
	case ast.KindParenthesizedExpression:
		return c.inferExprHirType(node.AsParenthesizedExpression().Expression, scope)
	case ast.KindNumericLiteral:
		return inferUntypedNumericLiteralType(trimmedNodeText(fb.file, node), false)
	case ast.KindPrefixUnaryExpression:
		pu := node.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindMinusToken && pu.Operand != nil {
			opnd := pu.Operand
			for opnd != nil && opnd.Kind == ast.KindParenthesizedExpression {
				opnd = opnd.AsParenthesizedExpression().Expression
			}
			if opnd != nil && opnd.Kind == ast.KindNumericLiteral {
				return inferUntypedNumericLiteralType(trimmedNodeText(fb.file, opnd), true)
			}
		}
		if pu.Operator == ast.KindExclamationToken {
			return "bool"
		}
		return c.inferExprHirType(pu.Operand, scope)
	case ast.KindPostfixUnaryExpression:
		return c.inferExprHirType(node.AsPostfixUnaryExpression().Operand, scope)
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return "bool"
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
		return "string"
	case ast.KindNullKeyword:
		return "null"
	case ast.KindThisKeyword:
		if fb != nil && fb.ownerClass == "" {
			return "unknown"
		}
		if b, _ := scope.lookup(nil, "this"); b != nil && b.typ != "" {
			return b.typ
		}
		if fb != nil && fb.ownerClass != "" {
			return fb.ownerClass
		}
	case ast.KindIdentifier:
		name := node.Text()
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
		if sym != nil && !c.inferringPreScan {
			if pending, ok := c.pendingNestedFns[sym]; ok && !pending.lowered && !pending.lowering {
				c.ensureNestedFnLowered(pending)
			}
		}
		if b, _ := scope.lookup(sym, name); b != nil {
			if b.typ == "" && c.inferringPreScan {
				return ""
			}
			t := c.narrowNullishByCFA(node, b.typ)
			return c.narrowUnionTypeByCFA(t, node, fb.typeSubst, fb.checkerSubst)
		}
		if sym != nil {
			if g, ok := c.globalDecls[sym]; ok {
				t := c.narrowNullishByCFA(node, c.ensureGlobalType(g))
				return c.narrowUnionTypeByCFA(t, node, fb.typeSubst, fb.checkerSubst)
			}
			if hf, ok := c.fnBySym[sym]; ok {
				return fnSignatureType(hf)
			}
			if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
				sigT, _, _ := c.ambientFuncSignature(ambDecl)
				return sigT
			}
		}
		if name == "undefined" {
			return "undefined"
		}
		if name == "NaN" || name == "Infinity" {
			return "f64"
		}
	case ast.KindObjectLiteralExpression:
		ol := node.AsObjectLiteralExpression()
		fieldOrder := []string{}
		fieldMap := map[string]string{}
		explicitKeys := map[string]bool{}
		var spreadRecordVals []string
		setField := func(k, t string) {
			if _, ok := fieldMap[k]; !ok {
				fieldOrder = append(fieldOrder, k)
			}
			fieldMap[k] = t
		}
		for _, p := range ol.Properties.Nodes {
			switch p.Kind {
			case ast.KindPropertyAssignment:
				pa := p.AsPropertyAssignment()
				if k, ok := safePropNameText(pa.Name()); ok && pa.Initializer != nil {
					setField(k, c.inferExprHirType(pa.Initializer, scope))
					explicitKeys[k] = true
				}
			case ast.KindShorthandPropertyAssignment:
				spa := p.AsShorthandPropertyAssignment()
				if k, ok := safePropNameText(spa.Name()); ok {
					valSym := c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(p))
					ft := "unknown"
					if b, _ := scope.lookup(valSym, k); b != nil {
						ft = c.narrowNullishByCFA(spa.Name(), b.typ)
					} else if g, ok := c.globalDecls[valSym]; ok {
						ft = c.ensureGlobalType(g)
					} else {
						ft = c.inferExprHirType(spa.Name(), scope)
					}
					setField(k, ft)
					explicitKeys[k] = true
				}
			case ast.KindSpreadAssignment:
				sa := p.AsSpreadAssignment()
				st := c.inferExprHirType(sa.Expression, scope)
				sawRec := false
				for _, part := range splitUnionTopLevel(removeNullishUnion(st)) {
					if _, rv, isRec := parseTwoGenericTypeArgs(part, "Record"); isRec && rv != "" {
						spreadRecordVals = append(spreadRecordVals, rv)
						sawRec = true
					} else if ov := c.structLitOpenVal[part]; ov != "" {
						spreadRecordVals = append(spreadRecordVals, ov)
						sawRec = true
					}
				}
				if sawRec {
					for k := range explicitKeys {
						delete(explicitKeys, k)
					}
				}
				for _, sfField := range c.collectSpreadProps(st) {
					setField(sfField.Name, sfField.Type)
				}
			}
		}
		if len(spreadRecordVals) > 0 {
			rvUnion := canonicalUnion(spreadRecordVals)
			if len(fieldOrder) == 0 {
				return "Record<string," + rvUnion + ">"
			}
			for _, k := range fieldOrder {
				if !explicitKeys[k] {
					fieldMap[k] = canonicalUnion([]string{fieldMap[k], rvUnion})
				}
			}
			fields := make([]tsfgHirField, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = tsfgHirField{Name: k, Type: fieldMap[k]}
			}
			return c.internStructLitWithOpenVal(fields, nil, rvUnion)
		}
		if len(fieldOrder) > 0 {
			fields := make([]tsfgHirField, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = tsfgHirField{Name: k, Type: fieldMap[k]}
			}
			return c.internStructLit(fields)
		}
	case ast.KindSpreadElement:
		return c.inferExprHirType(node.AsSpreadElement().Expression, scope)
	case ast.KindArrayLiteralExpression:
		al := node.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) > 0 {
			litHint := ""
			for _, el := range al.Elements.Nodes {
				if isNumericLiteralNode(el) {
					continue
				}
				if el.Kind == ast.KindSpreadElement {
					if se := spreadElemTypes(c.inferExprHirType(el.AsSpreadElement().Expression, scope)); len(se) > 0 {
						if se[0] != "" && se[0] != "unknown" {
							litHint = se[0]
							break
						}
					}
					continue
				}
				if ht := c.inferExprHirType(el, scope); ht != "" && ht != "unknown" {
					litHint = ht
					break
				}
			}
			var elTypes []string
			hasSpread := false
			allKnown := true
			for _, el := range al.Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					hasSpread = true
					st := c.inferExprHirType(el.AsSpreadElement().Expression, scope)
					if tupElems, _, isTup := parseTupleOrEmpty(removeNullishUnion(st)); isTup && len(tupElems) == 0 {
						continue
					}
					se := spreadElemTypes(st)
					if len(se) == 0 {
						allKnown = false
					} else {
						elTypes = append(elTypes, se...)
					}
					continue
				}
				et := c.inferExprHirType(el, scope)
				if isNumericLiteralNode(el) && tsfgScalarTypes[litHint] && litHint != "bool" {
					et = litHint
				}
				if et == "unknown" || slices.Contains(splitUnionTopLevel(et), "unknown") {
					return "Array<unknown>"
				}
				if et == "" {
					allKnown = false
				}
				elTypes = append(elTypes, et)
			}
			if allKnown {
				if len(elTypes) == 0 {
					return "Array<never>"
				}
				allSame := true
				for i := 1; i < len(elTypes); i++ {
					if elTypes[i] != elTypes[0] {
						allSame = false
						break
					}
				}
				if allSame {
					return "Array<" + elTypes[0] + ">"
				}
				if !hasSpread && checker.IsTupleType(c.check.GetTypeAtLocation(node)) {
					return "[" + strings.Join(elTypes, ",") + "]"
				}
				return "Array<" + canonicalUnion(elTypes) + ">"
			}
			if c.inferringPreScan {
				return ""
			}
		}
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		var params []*ast.Node
		var retNode *ast.Node
		var bodyNode *ast.Node
		if node.Kind == ast.KindArrowFunction {
			af := node.AsArrowFunction()
			params = runtimeParamNodes(af.Parameters)
			retNode = af.Type
			bodyNode = af.Body
		} else {
			fe := node.AsFunctionExpression()
			params = runtimeParamNodes(fe.Parameters)
			retNode = fe.Type
			bodyNode = fe.Body
		}
		childScope := newHirScope(scope, fb, false)
		pStrs := make([]string, len(params))
		for i, p := range params {
			pd := p.AsParameterDeclaration()
			if pd.Type != nil {
				pStrs[i] = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
			} else if pd.Initializer != nil {
				if it := c.inferExprHirType(pd.Initializer, childScope); it != "" && it != "unknown" {
					pStrs[i] = it
				} else {
					pStrs[i] = "unknown"
				}
			} else {
				pStrs[i] = "unknown"
			}
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pStrs[i] = addUndefinedUnion(pStrs[i])
			}
			if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
				psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
				childScope.declare(psym, pd.Name().Text(), pStrs[i], true)
			}
		}
		retT := "unknown"
		if retNode != nil {
			retT = c.resolveTypeNode(retNode, fb.typeSubst, 0)
		} else if bodyNode != nil {
			retT = c.inferBodyReturnHirType(bodyNode, childScope)
		}
		return formatFnSigType(pStrs, retT)
	case ast.KindPropertyAccessExpression:
		pa := node.AsPropertyAccessExpression()
		if _, ok := safePropNameText(pa.Name()); ok {
			pname := c.propAccessMemberName(pa.Name())
			opt := pa.QuestionDotToken != nil || ast.IsOptionalChain(node)
			wrapOpt := func(t string) string {
				if opt {
					return addUndefinedUnion(t)
				}
				t = c.narrowNullishByCFA(node, t)
				return c.narrowUnionTypeByCFA(t, node, fb.typeSubst, fb.checkerSubst)
			}
			if sGetterFn, _, sGetterSlot, _ := c.resolveStaticAccessor(pa, pname); sGetterFn != nil || sGetterSlot != nil {
				if sGetterFn != nil {
					if r := c.ensureFunctionReturnType(sGetterFn); r != "" && r != "unknown" {
						return wrapOpt(r)
					}
					if c.inferringPreScan {
						return ""
					}
				} else if sGetterSlot != nil && sGetterSlot.ReturnType != "" {
					return wrapOpt(sGetterSlot.ReturnType)
				}
			}
			if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); mSym != nil {
				if g, ok := c.globalDecls[mSym]; ok {
					return c.narrowNullishByCFA(node, c.ensureGlobalType(g))
				}
				if hf, ok := c.fnBySym[mSym]; ok {
					c.ensureFunctionReturnType(hf)
					return fnSignatureType(hf)
				}
				if ambDecl, ok := c.ambientFuncDecls[mSym]; ok {
					sigT, _, _ := c.ambientFuncSignature(ambDecl)
					return sigT
				}
			}
			if recvSym := c.resolveStaticClassAliasSym(pa.Expression, 0); recvSym != nil {
				if td, ok := c.typeBySym[recvSym]; ok {
					c.ensureTypePopulated(td)
					if sm := c.findStaticMethodInHierarchy(td, pname, "static_method"); sm != nil {
						if sFn := c.fnByID[sm.FunctionID]; sFn != nil {
							c.ensureFunctionReturnType(sFn)
							return fnSignatureType(sFn)
						}
						if sm.ReturnType != "" {
							return formatFnSigType(sm.ParamTypes, sm.ReturnType)
						}
					}
				} else if clsDecl, isGenCls := c.classDecls[recvSym]; isGenCls && clsDecl != nil {
					if sFn, sSlot := c.findStaticMemberOnClassDecl(clsDecl, pname, "static_method"); sFn != nil || sSlot != nil {
						if sFn != nil {
							c.ensureFunctionReturnType(sFn)
							return fnSignatureType(sFn)
						}
						if sSlot != nil && sSlot.ReturnType != "" {
							return formatFnSigType(sSlot.ParamTypes, sSlot.ReturnType)
						}
					}
				}
			}
			recvT := c.inferExprHirType(pa.Expression, scope)
			if recvT == "" && c.inferringPreScan {
				return ""
			}
			baseT := recvT
			if opt {
				baseT = removeNullishUnion(baseT)
			}
			baseT = c.narrowUnionTypeByCFA(baseT, pa.Expression, fb.typeSubst, fb.checkerSubst)
			if opt && (baseT == "" || baseT == "never" || baseT == "null" || baseT == "undefined") {
				return "undefined"
			}
			if pname == "length" {
				allIdx, allStr := allArmsIndexableLength(baseT)
				if allStr {
					return wrapOpt("i32")
				}
				if allIdx {
					return wrapOpt("u32")
				}
			}
			if pname == "byteLength" && baseT == "StringView" {
				return wrapOpt("u32")
			}
			if pname == "size" {
				if _, _, ok := parseTwoGenericTypeArgs(baseT, "Map"); ok {
					return wrapOpt("i32")
				}
				if _, ok := parseGenericTypeArg(baseT, "Set"); ok {
					return wrapOpt("i32")
				}
			}
			if pname == "value" {
				if elem, ok := parseGenericTypeArg(baseT, "UniformBuffer"); ok {
					return wrapOpt(elem)
				}
			}
			if _, ok := parseGenericTypeArg(baseT, "Handle"); ok {
				if pname == "index" || pname == "generation" {
					return wrapOpt("u32")
				}
			}
			if td := c.typeByID[baseT]; td != nil {
				if getter := c.findMethod(td, pname, "getter"); getter != nil {
					if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
						if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
							return wrapOpt(r)
						}
						if c.inferringPreScan {
							return ""
						}
					} else if getter.ReturnType != "" {
						return wrapOpt(getter.ReturnType)
					}
				}
			}
			if ft, _ := c.resolveNarrowedMemberField(baseT, pname, pa.Expression, fb.typeSubst, fb.checkerSubst); ft != "unknown" {
				return wrapOpt(ft)
			}
		}
	case ast.KindElementAccessExpression:
		ea := node.AsElementAccessExpression()
		recvT := removeNullishUnion(c.inferExprHirType(ea.Expression, scope))
		if recvT == "" && c.inferringPreScan {
			return ""
		}
		constIdx := -1
		hasConstIdx := false
		idxNode := ea.ArgumentExpression
		for idxNode != nil && idxNode.Kind == ast.KindParenthesizedExpression {
			idxNode = idxNode.AsParenthesizedExpression().Expression
		}
		if idxNode != nil && idxNode.Kind == ast.KindNumericLiteral {
			if bi, ok := parseExactIntLiteral(trimmedNodeText(fb.file, idxNode), false); ok && bi.IsInt64() {
				constIdx = int(bi.Int64())
				hasConstIdx = true
			}
		}
		elT, _, _, _, _ := c.resolveElemAccessType(recvT, constIdx, hasConstIdx)
		if elT != "" && elT != "unknown" {
			if ea.QuestionDotToken != nil || ast.IsOptionalChain(node) {
				return addUndefinedUnion(elT)
			}
			return c.narrowNullishByCFA(node, elT)
		}
	case ast.KindBinaryExpression:
		be := node.AsBinaryExpression()
		op := tokenToOpStr(be.OperatorToken.Kind)
		if op == "<" || op == "<=" || op == ">" || op == ">=" || op == "===" || op == "!==" || op == "instanceof" {
			return "bool"
		}
		if op == "**" {
			return "f64"
		}
		if op == "&&" || op == "||" {
			lt := c.inferExprHirType(be.Left, scope)
			rt := c.inferExprHirType(be.Right, scope)
			if lt == "unknown" || rt == "unknown" ||
				slices.Contains(splitUnionTopLevel(lt), "unknown") ||
				slices.Contains(splitUnionTopLevel(rt), "unknown") {
				return "unknown"
			}
			if lt == "bool" && rt == "bool" {
				return "bool"
			}
			if lt != "" && rt != "" {
				return mergeHirUnionTypes(lt, rt)
			}
			return ""
		}
		if op == "??" {
			lt := removeNullishUnion(c.inferExprHirType(be.Left, scope))
			rt := c.inferExprHirType(be.Right, scope)
			if lt == "unknown" || slices.Contains(splitUnionTopLevel(lt), "unknown") ||
				rt == "unknown" || slices.Contains(splitUnionTopLevel(rt), "unknown") {
				return "unknown"
			}
			if lt == "never" {
				return rt
			}
			if lt != "" {
				res := lt
				for _, rp := range splitUnionTopLevel(rt) {
					if (rp == "null" || rp == "undefined") && !slices.Contains(splitUnionTopLevel(res), rp) {
						res = res + "|" + rp
					}
				}
				return res
			}
			return rt
		}
		if op == "+" {
			lt := c.inferExprHirType(be.Left, scope)
			rt := c.inferExprHirType(be.Right, scope)
			if lt == "string" || rt == "string" {
				return "string"
			}
		}
		leftLit := isNumericLiteralNode(be.Left)
		rightLit := isNumericLiteralNode(be.Right)
		isShift := op == "<<" || op == ">>" || op == ">>>"
		lt := ""
		rt := ""
		if isShift {
			lt = c.inferExprHirType(be.Left, scope)
			if lt == "" && c.inferringPreScan && !leftLit {
				return ""
			}
			rt = c.inferExprHirType(be.Right, scope)
			if rt == "" && c.inferringPreScan && !rightLit {
				return ""
			}
			return binaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right)
		}
		if leftLit && !rightLit {
			rt = c.inferExprHirType(be.Right, scope)
			if rt == "" && c.inferringPreScan {
				return ""
			}
			if rt != "" {
				return binaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right)
			}
		}
		lt = c.inferExprHirType(be.Left, scope)
		if lt == "" && c.inferringPreScan && !leftLit {
			return ""
		}
		rt = c.inferExprHirType(be.Right, scope)
		if rt == "" && c.inferringPreScan && !rightLit {
			return ""
		}
		if res := binaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right); res != "" {
			return res
		}
	case ast.KindNewExpression:
		ne := node.AsNewExpression()
		if ne.Expression.Kind == ast.KindIdentifier && c.isPreludeSymbol(c.resolveSymbol(c.check.GetSymbolAtLocation(ne.Expression))) {
			cname := ne.Expression.Text()
			if cname == "Map" && ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 2 {
				k := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				v := c.resolveTypeNode(ne.TypeArguments.Nodes[1], fb.typeSubst, 0)
				return "Map<" + k + "," + v + ">"
			}
			if cname == "Set" && ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 1 {
				el := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				return "Set<" + el + ">"
			}
			if cname == "Error" {
				return c.ensureBuiltinErrorType(c.resolveSymbol(c.check.GetSymbolAtLocation(ne.Expression))).ID
			}
		}
		if classID := c.resolveNewClassID(node, scope); classID != "" {
			return classID
		}
	case ast.KindCallExpression:
		ce := node.AsCallExpression()
		optCall := ce.QuestionDotToken != nil || ast.IsOptionalChain(node)
		wrapCallOpt := func(t string) string {
			if optCall {
				return addUndefinedUnion(t)
			}
			return t
		}
		if ce.Expression.Kind == ast.KindIdentifier {
			cname := ce.Expression.Text()
			if conv, ok := tsfgConversionFuncs[cname]; ok && c.isPreludeBuiltin(ce.Expression) {
				return conv.target
			}
			if c.isPreludeBuiltin(ce.Expression) {
				switch cname {
				case "readSpan", "mutSpan":
					if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
						ownerT := c.inferExprHirType(ce.Arguments.Nodes[0], scope)
						if elems, _, _ := parseSpanOwnerArrayType(ownerT); len(elems) > 0 {
							elem := elems[0]
							if len(elems) > 1 {
								elem = canonicalUnion(elems)
							}
							if cname == "readSpan" {
								return "ReadSpan<" + elem + ">"
							}
							return "Span<" + elem + ">"
						}
					}
				case "stringView", "stringViewLossy":
					return "StringView"
				case "stringFromUtf8", "stringViewToString":
					return "string"
				case "gpuGlobalInvocationIdX", "gpuGlobalInvocationIdY", "gpuGlobalInvocationIdZ":
					return "u32"
				case "isNaN", "isFinite":
					return "bool"
				}
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ce.Expression))
			if sym != nil {
				if pending, ok := c.pendingNestedFns[sym]; ok && !pending.lowered && !pending.lowering {
					if c.inferringPreScan {
						// Defer lowering until ALL block variables are registered in scope; read pre-inferred or explicit signature!
						if _, retT, okSig := parseFnSigType(pending.bind.typ); okSig && retT != "" {
							return wrapCallOpt(retT)
						}
						if fd := pending.stmt.AsFunctionDeclaration(); fd.Type != nil {
							return wrapCallOpt(c.resolveTypeNode(fd.Type, fb.typeSubst, 0))
						}
						return ""
					}
					c.ensureNestedFnLowered(pending)
				}
				if fnDecl, ok := c.funcDecls[sym]; ok {
					fd := fnDecl.AsFunctionDeclaration()
					if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
						strArgs, chSubst := c.extractCallTypeArgs(ce, fnDecl, nil, scope)
						if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
							if r := c.inferGenericCallReturnPure(fnDecl, nil, strArgs); r != "" && (r != "unknown" || !c.inferringPreScan) {
								return wrapCallOpt(r)
							}
						} else if fnID := c.monomorphizeFunction(sym, fnDecl, nil, strArgs, chSubst); fnID != "" {
							if mhf := c.fnByID[fnID]; mhf != nil {
								if r := c.ensureFunctionReturnType(mhf); r != "" && (r != "unknown" || !c.inferringPreScan) {
									return wrapCallOpt(r)
								}
								if c.inferringPreScan {
									return ""
								}
							}
						}
					}
				}
				if hf, ok := c.fnExprBySym[sym]; ok {
					if r := c.ensureFunctionReturnType(hf); r != "" {
						return wrapCallOpt(r)
					}
					if c.inferringPreScan {
						return ""
					}
				}
				if hf, ok := c.fnBySym[sym]; ok {
					if r := c.ensureFunctionReturnType(hf); r != "" {
						return wrapCallOpt(r)
					}
					if c.inferringPreScan {
						return ""
					}
				}
				if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
					if fd := ambDecl.AsFunctionDeclaration(); fd.Type != nil {
						var subst map[string]string
						if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
							strArgs, _ := c.extractCallTypeArgs(ce, ambDecl, nil, scope)
							subst = map[string]string{}
							for i, tp := range fd.TypeParameters.Nodes {
								if i < len(strArgs) && tp.Name() != nil {
									subst[tp.Name().Text()] = strArgs[i]
								}
							}
						}
						return wrapCallOpt(c.resolveTypeNode(fd.Type, subst, 0))
					}
				}
			}
			if calleeT := c.inferExprHirType(ce.Expression, scope); calleeT != "" && calleeT != "unknown" {
				baseCallee := removeNullishUnion(calleeT)
				if optCall && (calleeT == "null" || calleeT == "undefined" || calleeT == "null|undefined" || baseCallee == "never") {
					return "undefined"
				}
				if _, retT, ok := parseFnSigType(baseCallee); ok && retT != "" && retT != "unknown" {
					return wrapCallOpt(retT)
				}
				if td := c.typeByID[baseCallee]; td != nil {
					c.ensureTypePopulated(td)
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil && cs.ReturnType != "" && cs.ReturnType != "unknown" {
						return wrapCallOpt(cs.ReturnType)
					}
				}
			}
		} else if ce.Expression.Kind == ast.KindPropertyAccessExpression {
			pa := ce.Expression.AsPropertyAccessExpression()
			if _, ok := safePropNameText(pa.Name()); ok {
				mname := c.propAccessMemberName(pa.Name())
				// 0. `super.method(...)` (including generic base methods)
				if pa.Expression.Kind == ast.KindSuperKeyword {
					if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
						if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
							c.ensureTypePopulated(baseTD)
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration {
								md := mSym.ValueDeclaration.AsMethodDeclaration()
								if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
									declOwnerTD := baseTD
									for cur := baseTD; cur != nil; {
										if c.classDeclByTypeID[cur.ID] == mSym.ValueDeclaration.Parent {
											declOwnerTD = cur
											break
										}
										if cur.BaseClass == "" {
											break
										}
										cur = c.typeByID[cur.BaseClass]
									}
									strArgs, chSubst := c.extractCallTypeArgs(ce, mSym.ValueDeclaration, declOwnerTD, scope)
									if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
										if r := c.inferGenericCallReturnPure(mSym.ValueDeclaration, declOwnerTD, strArgs); r != "" && r != "unknown" {
											return wrapCallOpt(r)
										}
									} else if fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, declOwnerTD, strArgs, chSubst); fnID != "" {
										if mfn := c.fnByID[fnID]; mfn != nil {
											if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
												return wrapCallOpt(r)
											}
											if c.inferringPreScan {
												return ""
											}
										}
									}
								}
							}
							if mslot := c.findMethod(baseTD, mname, "method"); mslot != nil {
								if mfn := c.fnByID[mslot.FunctionID]; mfn != nil {
									if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
										return wrapCallOpt(r)
									}
									if c.inferringPreScan {
										return ""
									}
								} else if mslot.ReturnType != "" {
									return wrapCallOpt(mslot.ReturnType)
								}
							}
						}
					}
				}
				// 1. Builtin Math.* / Number.*
				if pa.Expression.Kind == ast.KindIdentifier && c.isPreludeBuiltin(pa.Expression) {
					baseName := pa.Expression.Text()
					baseSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Expression))
					if b, _ := scope.lookup(baseSym, baseName); b == nil {
						if baseName == "Math" {
							if mname == "imul" || mname == "clz32" {
								return "i32"
							}
							if mname == "fround" {
								return "f32"
							}
							return "f64"
						}
						if baseName == "Number" {
							return "bool"
						}
					}
				}
				// 2. Namespace / static function call (`N.make()`, `N.id(x)`, `Util.id(x)`)
				mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
				if mSym != nil {
					if fnDecl, ok := c.funcDecls[mSym]; ok {
						fd := fnDecl.AsFunctionDeclaration()
						if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
							strArgs, chSubst := c.extractCallTypeArgs(ce, fnDecl, nil, scope)
							if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
								if r := c.inferGenericCallReturnPure(fnDecl, nil, strArgs); r != "" && (r != "unknown" || !c.inferringPreScan) {
									return wrapCallOpt(r)
								}
							} else if fnID := c.monomorphizeFunction(mSym, fnDecl, nil, strArgs, chSubst); fnID != "" {
								if mhf := c.fnByID[fnID]; mhf != nil {
									if r := c.ensureFunctionReturnType(mhf); r != "" && (r != "unknown" || !c.inferringPreScan) {
										return wrapCallOpt(r)
									}
									if c.inferringPreScan {
										return ""
									}
								}
							}
						} else if hf, ok := c.fnBySym[mSym]; ok {
							if r := c.ensureFunctionReturnType(hf); r != "" && r != "unknown" {
								return wrapCallOpt(r)
							}
							if c.inferringPreScan {
								return ""
							}
						}
					} else if hf, ok := c.fnBySym[mSym]; ok && hf != nil {
						if r := c.ensureFunctionReturnType(hf); r != "" && r != "unknown" {
							return wrapCallOpt(r)
						}
						if c.inferringPreScan {
							return ""
						}
					}
					if ambDecl, ok := c.ambientFuncDecls[mSym]; ok {
						if fd := ambDecl.AsFunctionDeclaration(); fd.Type != nil {
							var subst map[string]string
							if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
								strArgs, _ := c.extractCallTypeArgs(ce, ambDecl, nil, scope)
								subst = map[string]string{}
								for i, tp := range fd.TypeParameters.Nodes {
									if i < len(strArgs) && tp.Name() != nil {
										subst[tp.Name().Text()] = strArgs[i]
									}
								}
							}
							return wrapCallOpt(c.resolveTypeNode(fd.Type, subst, 0))
						}
					}
				}
				if recvSym := c.resolveStaticClassAliasSym(pa.Expression, 0); recvSym != nil {
					if td, ok := c.typeBySym[recvSym]; ok {
						c.ensureTypePopulated(td)
						if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && hasStaticModifier(mSym.ValueDeclaration) {
							md := mSym.ValueDeclaration.AsMethodDeclaration()
							if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
								strArgs, chSubst := c.extractCallTypeArgs(ce, mSym.ValueDeclaration, nil, scope)
								if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
									if r := c.inferGenericCallReturnPure(mSym.ValueDeclaration, td, strArgs); r != "" && r != "unknown" {
										return wrapCallOpt(r)
									}
								} else if fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, td, strArgs, chSubst); fnID != "" {
									if mfn := c.fnByID[fnID]; mfn != nil {
										if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
											return wrapCallOpt(r)
										}
										if c.inferringPreScan {
											return ""
										}
									}
								}
							}
						}
						if sm := c.findStaticMethodInHierarchy(td, mname, "static_method"); sm != nil {
							if mfn := c.fnByID[sm.FunctionID]; mfn != nil {
								if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
									return wrapCallOpt(r)
								}
								if c.inferringPreScan {
									return ""
								}
							} else if sm.ReturnType != "" {
								return wrapCallOpt(sm.ReturnType)
							}
						}
					} else if clsDecl, isGenCls := c.classDecls[recvSym]; isGenCls && clsDecl != nil {
						if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && hasStaticModifier(mSym.ValueDeclaration) {
							md := mSym.ValueDeclaration.AsMethodDeclaration()
							if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
								strArgs, chSubst := c.extractCallTypeArgs(ce, mSym.ValueDeclaration, nil, scope)
								if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
									if r := c.inferGenericCallReturnPure(mSym.ValueDeclaration, nil, strArgs); r != "" && r != "unknown" {
										return wrapCallOpt(r)
									}
								} else if fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, nil, strArgs, chSubst); fnID != "" {
									if mfn := c.fnByID[fnID]; mfn != nil {
										if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
											return wrapCallOpt(r)
										}
										if c.inferringPreScan {
											return ""
										}
									}
								}
							}
						}
						if sFn, sSlot := c.findStaticMemberOnClassDecl(clsDecl, mname, "static_method"); sFn != nil || sSlot != nil {
							if sFn != nil {
								if r := c.ensureFunctionReturnType(sFn); r != "" && r != "unknown" {
									return wrapCallOpt(r)
								}
								if c.inferringPreScan {
									return ""
								}
							} else if sSlot != nil && sSlot.ReturnType != "" {
								return wrapCallOpt(sSlot.ReturnType)
							}
						}
					}
				}
				// 3. Instance method calls (`b.get()`, `b.pair(x)`, `arr.map(...)`, `map.get(...)`, `sv.byteAt(...)`)
				recvT := c.narrowUnionTypeByCFA(removeNullishUnion(c.inferExprHirType(pa.Expression, scope)), pa.Expression, fb.typeSubst, fb.checkerSubst)
				if _, elem, _, ok := extractAllArrayElemUnion(recvT); ok {
					switch mname {
					case "map":
						if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) >= 1 {
							return wrapCallOpt("Array<" + c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0) + ">")
						}
						if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
							cb := ce.Arguments.Nodes[0]
							if cb.Kind == ast.KindArrowFunction || cb.Kind == ast.KindFunctionExpression {
								inferScope := newHirScope(scope, fb, false)
								var params []*ast.Node
								var retNode, bodyNode *ast.Node
								if cb.Kind == ast.KindArrowFunction {
									af := cb.AsArrowFunction()
									params = runtimeParamNodes(af.Parameters)
									retNode = af.Type
									bodyNode = af.Body
								} else {
									fe := cb.AsFunctionExpression()
									params = runtimeParamNodes(fe.Parameters)
									retNode = fe.Type
									bodyNode = fe.Body
								}
								for idx, p := range params {
									pd := p.AsParameterDeclaration()
									pt := elem
									if idx == 1 {
										pt = "i32"
									} else if idx == 2 {
										pt = "Array<" + elem + ">"
									}
									if pd.Type != nil {
										pt = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
									}
									if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
										psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
										inferScope.declare(psym, pd.Name().Text(), pt, true)
									}
								}
								cbRet := "unknown"
								if retNode != nil {
									cbRet = c.resolveTypeNode(retNode, fb.typeSubst, 0)
								} else if bodyNode != nil {
									cbRet = c.inferBodyReturnHirType(bodyNode, inferScope)
								}
								if cbRet != "" && cbRet != "unknown" {
									return wrapCallOpt("Array<" + cbRet + ">")
								}
							} else if cbT := c.inferExprHirType(cb, scope); cbT != "" {
								if _, cbRet, ok := parseFnSigType(removeNullishUnion(cbT)); ok && cbRet != "" && cbRet != "unknown" {
									return wrapCallOpt("Array<" + cbRet + ">")
								}
							}
						}
					case "filter", "slice", "concat", "reverse":
						return wrapCallOpt("Array<" + elem + ">")
					case "pop", "shift", "find":
						return wrapCallOpt(addUndefinedUnion(elem))
					case "push", "unshift":
						return wrapCallOpt("u32")
					case "indexOf", "lastIndexOf", "findIndex":
						return wrapCallOpt("i32")
					case "includes", "some", "every":
						return wrapCallOpt("bool")
					case "join":
						return wrapCallOpt("string")
					case "reduce":
						if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) >= 1 {
							return wrapCallOpt(c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0))
						}
						if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 2 {
							if initT := c.inferExprHirType(ce.Arguments.Nodes[1], scope); initT != "" && initT != "unknown" {
								return wrapCallOpt(initT)
							}
						}
						return wrapCallOpt(elem)
					}
				}
				if _, valT, ok := parseTwoGenericTypeArgs(recvT, "Map"); ok {
					switch mname {
					case "get":
						return wrapCallOpt(addUndefinedUnion(valT))
					case "has", "delete":
						return wrapCallOpt("bool")
					}
				}
				if _, ok := parseGenericTypeArg(recvT, "Set"); ok {
					if mname == "has" || mname == "delete" {
						return wrapCallOpt("bool")
					}
				}
				if elem, ok := parseGenericTypeArg(recvT, "ReadSpan"); ok && mname == "at" {
					return wrapCallOpt(elem)
				}
				if elem, ok := parseGenericTypeArg(recvT, "Span"); ok && mname == "at" {
					return wrapCallOpt(elem)
				}
				if recvT == "StringView" && mname == "byteAt" {
					return wrapCallOpt("u8")
				}
				if td := c.typeByID[recvT]; td != nil {
					c.ensureTypePopulated(td)
					if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration {
						md := mSym.ValueDeclaration.AsMethodDeclaration()
						if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
							declOwnerTD := td
							if declParent := mSym.ValueDeclaration.Parent; declParent != nil {
								for cur := td; cur != nil; cur = c.typeByID[cur.BaseClass] {
									if c.classDeclByTypeID[cur.ID] == declParent {
										declOwnerTD = cur
										break
									}
								}
							}
							strArgs, chSubst := c.extractCallTypeArgs(ce, mSym.ValueDeclaration, declOwnerTD, scope)
							if c.synthInferDepth > 0 || hasSyntheticMethodTypeParam(strArgs) {
								if r := c.inferGenericCallReturnPure(mSym.ValueDeclaration, declOwnerTD, strArgs); r != "" && r != "unknown" {
									return wrapCallOpt(r)
								}
							} else if fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, declOwnerTD, strArgs, chSubst); fnID != "" {
								if mfn := c.fnByID[fnID]; mfn != nil {
									if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
										return wrapCallOpt(r)
									}
									if c.inferringPreScan {
										return ""
									}
								}
							} else if mslot := c.findMethod(declOwnerTD, mname+"__"+monoSpecSuffix(strArgs), "generic_method_spec"); mslot != nil && mslot.ReturnType != "" && mslot.ReturnType != "unknown" {
								return wrapCallOpt(mslot.ReturnType)
							}
						}
					}
					if mslot := c.findMethod(td, mname, "method"); mslot != nil {
						if mfn := c.fnByID[mslot.FunctionID]; mfn != nil {
							if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
								return wrapCallOpt(r)
							}
							if c.inferringPreScan {
								return ""
							}
						} else if mslot.ReturnType != "" {
							return wrapCallOpt(mslot.ReturnType)
						}
					}
				} else if parts := splitUnionTopLevel(recvT); len(parts) > 1 {
					var armRets []string
					allOk := true
					for _, p := range parts {
						pTD := c.typeByID[p]
						if pTD == nil {
							allOk = false
							break
						}
						c.ensureTypePopulated(pTD)
						ms := c.findMethod(pTD, mname, "method")
						if ms == nil {
							allOk = false
							break
						}
						rt := ms.ReturnType
						if mfn := c.fnByID[ms.FunctionID]; mfn != nil {
							if r := c.ensureFunctionReturnType(mfn); r != "" && r != "unknown" {
								rt = r
							}
						}
						if rt == "" || rt == "unknown" {
							allOk = false
							break
						}
						armRets = append(armRets, rt)
					}
					if allOk && len(armRets) > 0 {
						return wrapCallOpt(canonicalUnion(armRets))
					}
				}
			}
		} else {
			if calleeT := c.inferExprHirType(ce.Expression, scope); calleeT != "" && calleeT != "unknown" {
				baseCallee := removeNullishUnion(calleeT)
				if optCall && (calleeT == "null" || calleeT == "undefined" || calleeT == "null|undefined" || baseCallee == "never") {
					return "undefined"
				}
				if _, retT, ok := parseFnSigType(baseCallee); ok && retT != "" && retT != "unknown" {
					return wrapCallOpt(retT)
				}
				if td := c.typeByID[baseCallee]; td != nil {
					c.ensureTypePopulated(td)
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil && cs.ReturnType != "" && cs.ReturnType != "unknown" {
						return wrapCallOpt(cs.ReturnType)
					}
				}
			}
		}
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		tt := c.inferExprHirType(ce.WhenTrue, scope)
		et := c.inferExprHirType(ce.WhenFalse, scope)
		if tt == "unknown" || et == "unknown" ||
			slices.Contains(splitUnionTopLevel(tt), "unknown") ||
			slices.Contains(splitUnionTopLevel(et), "unknown") {
			return "unknown"
		}
		if tt != "" && et != "" {
			if tt == et {
				return tt
			}
			if isNumericLiteralNode(ce.WhenTrue) && !isNumericLiteralNode(ce.WhenFalse) {
				if sc := singleNullishScalarInUnion(et); sc != "" && numericLiteralNodeFitsScalar(ce.WhenTrue, sc) {
					tt = sc
				}
			} else if isNumericLiteralNode(ce.WhenFalse) && !isNumericLiteralNode(ce.WhenTrue) {
				if sc := singleNullishScalarInUnion(tt); sc != "" && numericLiteralNodeFitsScalar(ce.WhenFalse, sc) {
					et = sc
				}
			}
			if tt == et {
				return tt
			}
			return mergeHirUnionTypes(tt, et)
		}
	case ast.KindNonNullExpression:
		return removeNullishUnion(c.inferExprHirType(node.AsNonNullExpression().Expression, scope))
	case ast.KindTypeAssertionExpression:
		ta := node.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return c.inferConstExprHirType(ta.Expression, scope, 0)
		}
		return c.resolveTypeNode(ta.Type, fb.typeSubst, 0)
	case ast.KindAsExpression:
		ae := node.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return c.inferConstExprHirType(ae.Expression, scope, 0)
		}
		return c.resolveTypeNode(ae.Type, fb.typeSubst, 0)
	case ast.KindSatisfiesExpression:
		se := node.AsSatisfiesExpression()
		return c.inferExprHirType(se.Expression, scope)
	}
	return c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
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
				if tupElems, _, isTup := parseTupleOrEmpty(removeNullishUnion(st)); isTup {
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
			return "ReadonlyArray<" + canonicalUnion(dynElemTypes) + ">"
		}
		return "ro:[" + strings.Join(elTypes, ",") + "]"
	case ast.KindObjectLiteralExpression:
		ol := expr.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return c.internStructLitWithOpenVal(nil, nil, "")
		}
		var fields []tsfgHirField
		allStatic := true
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := safePropNameText(pa.Name()); ok {
					fields = append(fields, tsfgHirField{
						Name:     pname,
						Type:     c.inferConstExprHirType(pa.Initializer, scope, depth+1),
						Readonly: true,
					})
				} else {
					allStatic = false
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := safePropNameText(sa.Name()); ok {
					fields = append(fields, tsfgHirField{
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
		name := entityNameText(tr.TypeName)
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
						prevNN := removeNullishUnion(prev)
						actNN := removeNullishUnion(actual)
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
								if slices.Contains(splitUnionTopLevel(prev), "null") || slices.Contains(splitUnionTopLevel(actual), "null") {
									merged = mergeHirUnionTypes(merged, "null")
								}
								if slices.Contains(splitUnionTopLevel(prev), "undefined") || slices.Contains(splitUnionTopLevel(actual), "undefined") {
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
				if elem, ok := parseGenericTypeArg(actual, name); ok && len(tr.TypeArguments.Nodes) == 1 {
					c.unifyTypePattern(tr.TypeArguments.Nodes[0], elem, tpIdx, out)
					return
				}
				if (name == "Array" || name == "ReadonlyArray") && len(tr.TypeArguments.Nodes) == 1 {
					if elem, _, ok := parseArrayLikeElem(actual); ok {
						c.unifyTypePattern(tr.TypeArguments.Nodes[0], elem, tpIdx, out)
						return
					}
				}
				if k, v, ok := parseTwoGenericTypeArgs(actual, name); ok && len(tr.TypeArguments.Nodes) == 2 {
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
									if fname, okF := safePropNameText(ps.Name()); okF && ps.Type != nil {
										if ft, _ := c.resolveMemberField(actual, fname); ft != "" && ft != "unknown" {
											c.unifyTypePattern(ps.Type, ft, ifaceTpIdx, ifaceBound)
										}
									}
								case ast.KindMethodSignature:
									ms := m.AsMethodSignatureDeclaration()
									if mname, okM := safePropNameText(ms.Name()); okM {
										if mSlot := c.findMethod(c.typeByID[actual], mname, "method"); mSlot != nil {
											mp, mr := c.resolveMethodSlotSig(*mSlot)
											for i, p := range runtimeParamNodes(ms.Parameters) {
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
		if elem, _, ok := parseArrayLikeElem(actual); ok {
			c.unifyTypePattern(pattern.AsArrayTypeNode().ElementType, elem, tpIdx, out)
		}
	case ast.KindFunctionType:
		ft := pattern.AsFunctionTypeNode()
		actParams, actRet, ok := parseFnSigType(actual)
		if ok {
			for i, p := range runtimeParamNodes(ft.Parameters) {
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
		actElems := parseTupleTypes(actual)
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
		} else if elem, _, ok := parseArrayLikeElem(actual); ok {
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
		nonNullAct := removeNullishUnion(actual)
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
					if fname, ok := safePropNameText(ps.Name()); ok && ps.Type != nil {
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
func (c *hirCompiler) inferGenericCallReturnPure(fnDecl *ast.Node, ownerTD *tsfgHirTypeDecl, strArgs []string) string {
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
		params = runtimeParamNodes(fd.Parameters)
		retNode = fd.Type
		body = fd.Body
	case ast.KindMethodDeclaration:
		md := fnDecl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			tps = md.TypeParameters.Nodes
		}
		params = runtimeParamNodes(md.Parameters)
		retNode = md.Type
		body = md.Body
	default:
		return ""
	}
	subst := map[string]string{}
	ownerID := ""
	if ownerTD != nil {
		if !hasStaticModifier(fnDecl) {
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
	if ownerID != "" && !hasStaticModifier(fnDecl) {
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
				pt = addUndefinedUnion(pt)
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

func numericLiteralNodeFitsScalar(expr *ast.Node, targetScalar string) bool {
	if expr == nil || !tsfgScalarTypes[targetScalar] || targetScalar == "bool" {
		return false
	}
	neg := false
	cur := expr
	for cur != nil {
		if cur.Kind == ast.KindParenthesizedExpression {
			cur = cur.AsParenthesizedExpression().Expression
			continue
		}
		if cur.Kind == ast.KindPrefixUnaryExpression {
			pu := cur.AsPrefixUnaryExpression()
			if pu.Operator == ast.KindMinusToken {
				neg = !neg
				cur = pu.Operand
				continue
			}
			if pu.Operator == ast.KindPlusToken {
				cur = pu.Operand
				continue
			}
		}
		break
	}
	if cur == nil || cur.Kind != ast.KindNumericLiteral {
		return false
	}
	sf := ast.GetSourceFileOfNode(cur)
	raw := trimmedNodeText(sf, cur)
	if raw == "" {
		raw = cur.Text()
	}
	if _, isInt := tsfgIntScalars[targetScalar]; isInt {
		bi, ok := parseExactIntLiteral(raw, neg)
		return ok && checkIntLiteralInRange(bi, targetScalar)
	}
	_, _, ok := parseFloatLiteralToTarget(raw, neg, targetScalar)
	return ok
}

func splitNormalizedUnionArms(t string) []string {
	raw := splitUnionTopLevel(t)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func binaryNumericResultType(op, lt, rt string, leftLit, rightLit bool, leftNode, rightNode *ast.Node) string {
	lt = strings.TrimSpace(lt)
	rt = strings.TrimSpace(rt)
	if op == "+" && (lt == "string" || rt == "string") {
		return "string"
	}
	lParts := splitNormalizedUnionArms(lt)
	rParts := splitNormalizedUnionArms(rt)
	hasUnknownOrBool := func(parts []string) bool {
		for _, p := range parts {
			if p == "unknown" || p == "bool" {
				return true
			}
		}
		return false
	}
	if hasUnknownOrBool(lParts) || hasUnknownOrBool(rParts) {
		return "unknown"
	}
	isShift := op == "<<" || op == ">>" || op == ">>>"
	if isShift {
		if lt != "" {
			if len(lParts) != 1 {
				return "unknown"
			}
			if _, ok := tsfgIntScalars[lParts[0]]; !ok {
				return "unknown"
			}
		}
		if rightLit {
			if !numericLiteralNodeFitsScalar(rightNode, "i32") {
				return "unknown"
			}
		} else if rt != "" && rt != "i32" {
			return "unknown"
		}
		if lt != "" {
			return lParts[0]
		}
		return "unknown"
	}
	isBitwise := op == "&" || op == "|" || op == "^"
	if isBitwise {
		if !leftLit && lt != "" {
			if len(lParts) != 1 {
				return "unknown"
			}
			if _, ok := tsfgIntScalars[lParts[0]]; !ok {
				return "unknown"
			}
		}
		if !rightLit && rt != "" {
			if len(rParts) != 1 {
				return "unknown"
			}
			if _, ok := tsfgIntScalars[rParts[0]]; !ok {
				return "unknown"
			}
		}
	}
	var lScalars, rScalars []string
	for _, p := range lParts {
		if tsfgScalarTypes[p] {
			lScalars = append(lScalars, p)
		}
	}
	for _, p := range rParts {
		if tsfgScalarTypes[p] {
			rScalars = append(rScalars, p)
		}
	}
	if leftLit && !rightLit && rt != "" {
		if len(rParts) != 1 || len(rScalars) != 1 {
			if len(rParts) > 1 || len(rScalars) > 0 {
				return "unknown"
			}
			return rt
		}
		if !numericLiteralNodeFitsScalar(leftNode, rScalars[0]) {
			return "unknown"
		}
		return rScalars[0]
	}
	if !leftLit && rightLit && lt != "" {
		if len(lParts) != 1 || len(lScalars) != 1 {
			if len(lParts) > 1 || len(lScalars) > 0 {
				return "unknown"
			}
			return lt
		}
		if !numericLiteralNodeFitsScalar(rightNode, lScalars[0]) {
			return "unknown"
		}
		return lScalars[0]
	}
	if len(lScalars) > 0 && len(rScalars) > 0 {
		for _, ls := range lScalars {
			for _, rs := range rScalars {
				if ls != rs {
					return "unknown"
				}
			}
		}
		if len(lParts) > 1 || len(rParts) > 1 {
			return "unknown"
		}
		return lScalars[0]
	}
	if len(lParts) > 1 && len(lScalars) > 0 && rt != "" {
		return "unknown"
	}
	if len(rParts) > 1 && len(rScalars) > 0 && lt != "" {
		return "unknown"
	}
	if lt != "" {
		if !leftLit || rightLit {
			return lt
		}
	}
	if rt != "" {
		return rt
	}
	return lt
}

