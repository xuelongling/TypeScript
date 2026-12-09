// SPDX-License-Identifier: Apache-2.0
// Scopes, Pre-Inference Fixed Point, Statement/Module/Class/Function Lowering, and Finalization
// for the official Go TypeScript 7.0.2 -> `tsfg.hir.v1` Compiler.
package main

import (
	"fmt"
	"math"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
)

func newHirScope(parent *hirScope, fn *hirFnBuild, isLoop bool) *hirScope {
	return &hirScope{
		parent:   parent,
		fn:       fn,
		bindings: map[*ast.Symbol]*hirLocalBinding{},
		byName:   map[string]*hirLocalBinding{},
		isLoop:   isLoop,
	}
}

func (s *hirScope) declare(sym *ast.Symbol, name, typ string, mutable bool) *hirLocalBinding {
	b := &hirLocalBinding{name: name, typ: typ, mutable: mutable, envSlot: -1}
	if sym != nil {
		s.bindings[sym] = b
	}
	s.byName[name] = b
	return b
}

func (s *hirScope) lookup(sym *ast.Symbol, name string) (*hirLocalBinding, *hirScope) {
	for cur := s; cur != nil; cur = cur.parent {
		if sym != nil {
			if b, ok := cur.bindings[sym]; ok {
				return b, cur
			}
		}
		if name != "" {
			if b, ok := cur.byName[name]; ok {
				return b, cur
			}
		}
	}
	return nil, nil
}

func (c *hirCompiler) newFnBuild(hf *tsfgHirFunction, parent *hirFnBuild, sf *ast.SourceFile, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) *hirFnBuild {
	ownerCls := hf.OwnerClass
	if hf.Kind == "static_method" || hf.Kind == "static_getter" || hf.Kind == "static_setter" {
		ownerCls = ""
	}
	fb := &hirFnBuild{
		fn:           hf,
		parent:       parent,
		file:         sf,
		ownerClass:   ownerCls,
		typeSubst:    typeSubst,
		checkerSubst: checkerSubst,
		envBySym:     map[*ast.Symbol]int{},
		capBySym:     map[*ast.Symbol]tsfgHirCapture{},
		effects:      map[string]bool{},
		directCalls:  map[string]bool{},
	}
	c.fnBuilds[hf.ID] = fb
	return fb
}

func (fb *hirFnBuild) freshTemp(prefix string) string {
	fb.tempSeq++
	return fmt.Sprintf("__%s_%d", prefix, fb.tempSeq)
}

func (fb *hirFnBuild) allocTemp(prefix, typ string, sp tsfgHirSpan) string {
	name := fb.freshTemp(prefix)
	fb.tempDecls = append(fb.tempDecls, tsfgHirStmt{
		Kind: "var", Name: name, Type: typ, Mutable: true, Span: sp,
	})
	return name
}

func (fb *hirFnBuild) ensureEnvSlot(sym *ast.Symbol, b *hirLocalBinding) int {
	if b.captured && b.envSlot >= 0 {
		return b.envSlot
	}
	if sym != nil {
		if slot, ok := fb.envBySym[sym]; ok {
			b.captured = true
			b.envSlot = slot
			return slot
		}
	}
	slot := len(fb.envSlots)
	fb.envSlots = append(fb.envSlots, tsfgHirCapture{
		Name:      b.name,
		Type:      b.typ,
		SlotIndex: slot,
		Mutable:   b.mutable,
		Depth:     0,
	})
	if sym != nil {
		fb.envBySym[sym] = slot
	}
	b.captured = true
	b.envSlot = slot
	fb.fn.NeedsEnv = true
	return slot
}

func (c *hirCompiler) declareBinding(scope *hirScope, sym *ast.Symbol, name, typ string, mutable bool) *hirLocalBinding {
	if sym != nil {
		if existing, ok := scope.bindings[sym]; ok {
			if typ != "" && typ != "unknown" {
				existing.typ = typ
				if existing.captured && existing.envSlot >= 0 && existing.envSlot < len(scope.fn.envSlots) {
					scope.fn.envSlots[existing.envSlot].Type = typ
				}
			}
			existing.mutable = mutable
			return existing
		}
	}
	b := scope.declare(sym, name, typ, mutable)
	if sym != nil && (c.capturedSyms[sym] || (sym.ValueDeclaration != nil && c.capturedDecls[sym.ValueDeclaration])) {
		scope.fn.ensureEnvSlot(sym, b)
	}
	return b
}

func stmtsContainsMatchingBreak(stmts []tsfgHirStmt, targetLabel string, matchUnlabeled bool) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "break":
			if st.Label == "" && matchUnlabeled {
				return true
			}
			if targetLabel != "" && st.Label == targetLabel {
				return true
			}
		case "if":
			if stmtsContainsMatchingBreak(st.Then, targetLabel, matchUnlabeled) || stmtsContainsMatchingBreak(st.Else, targetLabel, matchUnlabeled) {
				return true
			}
		case "block", "labeled":
			if stmtsContainsMatchingBreak(st.Body, targetLabel, matchUnlabeled) {
				return true
			}
		case "try":
			if stmtsContainsMatchingBreak(st.Body, targetLabel, matchUnlabeled) ||
				stmtsContainsMatchingBreak(st.CatchBody, targetLabel, matchUnlabeled) ||
				stmtsContainsMatchingBreak(st.Finally, targetLabel, matchUnlabeled) {
				return true
			}
		case "for", "while", "do_while", "for_of":
			// Nested loops capture unlabeled breaks, so only search for a matching outer label!
			if targetLabel != "" && stmtsContainsMatchingBreak(st.Body, targetLabel, false) {
				return true
			}
		case "switch":
			if targetLabel != "" {
				for ci := range st.Cases {
					if stmtsContainsMatchingBreak(st.Cases[ci].Body, targetLabel, false) {
						return true
					}
				}
			}
		}
	}
	return false
}

func stmtsContainsMatchingContinue(stmts []tsfgHirStmt, targetLabel string, matchUnlabeled bool) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "continue":
			if st.Label == "" && matchUnlabeled {
				return true
			}
			if targetLabel != "" && st.Label == targetLabel {
				return true
			}
		case "if":
			if stmtsContainsMatchingContinue(st.Then, targetLabel, matchUnlabeled) || stmtsContainsMatchingContinue(st.Else, targetLabel, matchUnlabeled) {
				return true
			}
		case "block", "labeled":
			if stmtsContainsMatchingContinue(st.Body, targetLabel, matchUnlabeled) {
				return true
			}
		case "try":
			if stmtsContainsMatchingContinue(st.Body, targetLabel, matchUnlabeled) ||
				stmtsContainsMatchingContinue(st.CatchBody, targetLabel, matchUnlabeled) ||
				stmtsContainsMatchingContinue(st.Finally, targetLabel, matchUnlabeled) {
				return true
			}
		case "switch":
			// Switch does NOT capture unlabeled continues; both unlabeled and labeled continues target enclosing loops!
			for ci := range st.Cases {
				if stmtsContainsMatchingContinue(st.Cases[ci].Body, targetLabel, matchUnlabeled) {
					return true
				}
			}
		case "for", "while", "do_while", "for_of":
			// Nested loops capture unlabeled continues, so only search for a matching outer label.
			if targetLabel != "" && stmtsContainsMatchingContinue(st.Body, targetLabel, false) {
				return true
			}
		}
	}
	return false
}

func stmtsAlwaysTerminate(stmts []tsfgHirStmt) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "return", "throw":
			return true
		case "block", "labeled":
			if stmtsAlwaysTerminate(st.Body) && (st.Label == "" || !stmtsContainsMatchingBreak(st.Body, st.Label, false)) {
				return true
			}
		case "if":
			if len(st.Else) > 0 && stmtsAlwaysTerminate(st.Then) && stmtsAlwaysTerminate(st.Else) {
				return true
			}
		case "try":
			if stmtsAlwaysTerminate(st.Finally) || (stmtsAlwaysTerminate(st.Body) && (!st.HasCatch || stmtsAlwaysTerminate(st.CatchBody))) {
				return true
			}
		case "switch":
			hasDefault := false
			allCasesTerminate := len(st.Cases) > 0
			for ci := range st.Cases {
				if st.Cases[ci].Test == nil {
					hasDefault = true
				}
				if len(st.Cases[ci].Body) > 0 {
					if stmtsContainsMatchingBreak(st.Cases[ci].Body, st.Label, true) || !stmtsAlwaysTerminate(st.Cases[ci].Body) {
						allCasesTerminate = false
					}
				}
			}
			if hasDefault && allCasesTerminate && len(st.Cases[len(st.Cases)-1].Body) > 0 {
				return true
			}
		case "while":
			if st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal && !stmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
		case "for":
			if st.Cond == nil && !stmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
		case "do_while":
			isInf := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			if isInf && !stmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
			if stmtsAlwaysTerminate(st.Body) && !stmtsContainsMatchingBreak(st.Body, st.Label, true) && !stmtsContainsMatchingContinue(st.Body, st.Label, true) {
				return true
			}
		}
	}
	return false
}

func enumMemberBackingType(hir *hirCompiler, check *checker.Checker, m *ast.Node) string {
	if m == nil {
		return "i32"
	}
	if check != nil {
		if cv := check.GetConstantValue(m); cv != nil {
			switch v := cv.(type) {
			case string:
				return "string"
			case jsnum.Number:
				fv := float64(v)
				if !math.IsNaN(fv) && !math.IsInf(fv, 0) && float64(int64(fv)) == fv && fv >= -2147483648 && fv <= 2147483647 {
					return "i32"
				}
				return "f64"
			case float64:
				if !math.IsNaN(v) && !math.IsInf(v, 0) && float64(int64(v)) == v && v >= -2147483648 && v <= 2147483647 {
					return "i32"
				}
				return "f64"
			}
		}
	}
	if m.Kind == ast.KindEnumMember {
		if init := m.AsEnumMember().Initializer; init != nil {
			if init.Kind == ast.KindStringLiteral || init.Kind == ast.KindNoSubstitutionTemplateLiteral {
				return "string"
			}
			if hir != nil {
				if inferred := hir.lspInferExprType(ast.GetSourceFileOfNode(init), init); inferred != "" && inferred != "unknown" {
					return inferred
				}
			}
		}
	}
	return "i32"
}

func computeEnumBackingType(hir *hirCompiler, check *checker.Checker, ed *ast.EnumDeclaration) string {
	if ed == nil || ed.Members == nil || len(ed.Members.Nodes) == 0 {
		return "i32"
	}
	var types []string
	for _, m := range ed.Members.Nodes {
		types = append(types, enumMemberBackingType(hir, check, m))
	}
	return canonicalUnion(types)
}

func inferReturnTypeFromBody(stmts []tsfgHirStmt) string {
	var found string
	hasBareReturn := false
	sawUnknownReturn := false
	sawUnresolvedReturn := false
	var walk func(ss []tsfgHirStmt)
	walk = func(ss []tsfgHirStmt) {
		for i := range ss {
			st := &ss[i]
			if st.Kind == "return" {
				if st.Expr == nil {
					hasBareReturn = true
				} else if st.Expr.Type == "unknown" {
					sawUnknownReturn = true
				} else if st.Expr.Type == "" {
					sawUnresolvedReturn = true
				} else {
					if found == "" {
						found = st.Expr.Type
					} else if found != st.Expr.Type {
						// Merge union if branches return distinct types (e.g. T | undefined)
						parts := append(splitUnionTopLevel(found), splitUnionTopLevel(st.Expr.Type)...)
						seen := map[string]bool{}
						var uniq []string
						for _, p := range parts {
							if !seen[p] {
								seen[p] = true
								uniq = append(uniq, p)
							}
						}
						sort.Strings(uniq)
						found = strings.Join(uniq, "|")
					}
				}
			}
			walk(st.Then)
			walk(st.Else)
			walk(st.Body)
			walk(st.CatchBody)
			walk(st.Finally)
			for ci := range st.Cases {
				walk(st.Cases[ci].Body)
			}
		}
	}
	walk(stmts)
	if sawUnknownReturn {
		return "unknown"
	}
	if found == "" {
		if sawUnresolvedReturn {
			return "unknown"
		}
		return "void"
	}
	if hasBareReturn || !stmtsAlwaysTerminate(stmts) {
		return addUndefinedUnion(found)
	}
	return found
}

func (c *hirCompiler) lowerClassBodies(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if isAmbientNode(stmt) {
				continue
			}
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.lowerClassBodies(sf, bodyStmts, sub)
			}
		case ast.KindClassDeclaration:
			if isAmbientNode(stmt) {
				continue
			}
			cd := stmt.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						if !hasStaticModifier(m) || m.Body() == nil || m.Name() == nil {
							continue
						}
						switch m.Kind {
						case ast.KindMethodDeclaration:
							md := m.AsMethodDeclaration()
							if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
								continue
							}
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(md.Name())); mSym != nil {
								if hf, ok := c.fnBySym[mSym]; ok && hf != nil {
									c.lowerMethodBody(sf, m, hf, nil, nil)
								}
							}
						case ast.KindGetAccessor:
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
								if hf := c.staticGetterBySym[mSym]; hf != nil {
									c.lowerMethodBody(sf, m, hf, nil, nil)
								}
							}
						case ast.KindSetAccessor:
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
								if hf := c.staticSetterBySym[mSym]; hf != nil {
									c.lowerMethodBody(sf, m, hf, nil, nil)
								}
							}
						}
					}
				}
				continue
			}
			var td *tsfgHirTypeDecl
			if cd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
				td = c.typeBySym[sym]
			} else {
				td = c.anonClassByNode[stmt]
			}
			if td == nil {
				continue
			}
			c.lowerSingleClassBody(sf, stmt, td, nil, nil)
		}
	}
}

func (c *hirCompiler) bodyAssignsSym(root *ast.Node, sym *ast.Symbol) bool {
	if root == nil || sym == nil {
		return false
	}
	found := false
	var targetHitsSym func(lhs *ast.Node) bool
	targetHitsSym = func(lhs *ast.Node) bool {
		if lhs == nil {
			return false
		}
		for lhs != nil && lhs.Kind == ast.KindParenthesizedExpression {
			lhs = lhs.AsParenthesizedExpression().Expression
		}
		if lhs == nil {
			return false
		}
		switch lhs.Kind {
		case ast.KindIdentifier:
			return c.resolveSymbol(c.check.GetSymbolAtLocation(lhs)) == sym
		case ast.KindArrayLiteralExpression:
			for _, el := range lhs.AsArrayLiteralExpression().Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					if targetHitsSym(el.AsSpreadElement().Expression) {
						return true
					}
				} else if targetHitsSym(el) {
					return true
				}
			}
		case ast.KindObjectLiteralExpression:
			for _, prop := range lhs.AsObjectLiteralExpression().Properties.Nodes {
				switch prop.Kind {
				case ast.KindShorthandPropertyAssignment:
					if targetHitsSym(prop.AsShorthandPropertyAssignment().Name()) {
						return true
					}
				case ast.KindPropertyAssignment:
					if targetHitsSym(prop.AsPropertyAssignment().Initializer) {
						return true
					}
				case ast.KindSpreadAssignment:
					if targetHitsSym(prop.AsSpreadAssignment().Expression) {
						return true
					}
				}
			}
		}
		return false
	}
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		switch n.Kind {
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) && targetHitsSym(be.Left) {
				found = true
				return
			}
		case ast.KindPrefixUnaryExpression:
			pu := n.AsPrefixUnaryExpression()
			if (pu.Operator == ast.KindPlusPlusToken || pu.Operator == ast.KindMinusMinusToken) && targetHitsSym(pu.Operand) {
				found = true
				return
			}
		case ast.KindPostfixUnaryExpression:
			pu := n.AsPostfixUnaryExpression()
			if (pu.Operator == ast.KindPlusPlusToken || pu.Operator == ast.KindMinusMinusToken) && targetHitsSym(pu.Operand) {
				found = true
				return
			}
		case ast.KindForOfStatement, ast.KindForInStatement:
			fo := n.AsForInOrOfStatement()
			if fo.Initializer != nil && fo.Initializer.Kind != ast.KindVariableDeclarationList && targetHitsSym(fo.Initializer) {
				found = true
				return
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(root)
	return found
}

func (c *hirCompiler) bindFunctionParams(params []*ast.Node, paramOffset int, hf *tsfgHirFunction, scope *hirScope, sf *ast.SourceFile) []tsfgHirStmt {
	params = filterThisParamNodes(params)
	var prologue []tsfgHirStmt
	fb := scope.fn
	for i, p := range params {
		if i+paramOffset >= len(hf.Params) {
			break
		}
		pd := p.AsParameterDeclaration()
		rawType := hf.Params[i+paramOffset].Type
		sp := nodeHirSpan(sf, p)
		declType := rawType
		if pd.Type != nil {
			declType = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
			if pd.QuestionToken != nil {
				declType = addUndefinedUnion(declType)
			}
		}
		var defExpr *tsfgHirExpr
		innerType := rawType
		if pd.Initializer != nil {
			narrowed := removeUndefinedUnion(declType)
			defTarget := declType
			if defTarget == "" || defTarget == "unknown" {
				defTarget = rawType
			}
			defExpr = c.lowerExpr(pd.Initializer, defTarget, scope)
			if declType != "" && declType != "unknown" {
				c.checkScalarCompat(declType, defExpr.Type, sf, pd.Initializer)
			}
			declHasUndef := slices.Contains(splitUnionTopLevel(declType), "undefined")
			defHasUndef := slices.Contains(splitUnionTopLevel(defExpr.Type), "undefined")
			reassignedInBody := false
			if declHasUndef && !defHasUndef && pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && p.Parent != nil {
				if pBody := p.Parent.Body(); pBody != nil {
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
					reassignedInBody = c.bodyAssignsSym(pBody, sym)
				}
			}
			if !defHasUndef && !reassignedInBody && narrowed != "never" && narrowed != "" && narrowed != "unknown" {
				innerType = narrowed
			} else {
				innerType = rawType
			}
		}
		if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
			pname := pd.Name().Text()
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			if pd.Initializer != nil && rawType != innerType {
				// ABI parameter carries `T|undefined` so omitted args (`undef`) are strictly well-typed;
				// prologue evaluates default lazily and narrows into the exact non-undefined local `pname: T`.
				rawName := "__arg_" + pname
				hf.Params[i+paramOffset].Name = rawName
				hf.Params[i+paramOffset].Captured = false
				hf.Params[i+paramOffset].EnvSlot = 0
				b := c.declareBinding(scope, sym, pname, innerType, true)
				if !b.captured && c.capturedDecls[p] {
					scope.fn.ensureEnvSlot(sym, b)
				}
				rawRef := &tsfgHirExpr{Kind: "local", Type: rawType, Name: rawName, Span: sp}
				initExpr := &tsfgHirExpr{
					Kind: "ternary", Type: innerType,
					Cond: &tsfgHirExpr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  rawRef,
						Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					},
					Then: defExpr,
					Else: &tsfgHirExpr{Kind: "cast", Type: innerType, Left: rawRef, Span: sp},
					Span: sp,
				}
				prologue = append(prologue, tsfgHirStmt{
					Kind: "var", Name: pname, Type: innerType, Mutable: true,
					Captured: b.captured, EnvSlot: b.envSlot, Expr: initExpr, Span: sp,
				})
			} else {
				hf.Params[i+paramOffset].Name = pname
				b := c.declareBinding(scope, sym, pname, rawType, true)
				if !b.captured && c.capturedDecls[p] {
					scope.fn.ensureEnvSlot(sym, b)
				}
				hf.Params[i+paramOffset].Captured = b.captured
				hf.Params[i+paramOffset].EnvSlot = b.envSlot
				var targetRef *tsfgHirExpr
				if b.captured {
					targetRef = &tsfgHirExpr{Kind: "env_var", Type: rawType, Name: pname, EnvDepth: 0, EnvSlot: b.envSlot, Span: sp}
				} else {
					targetRef = &tsfgHirExpr{Kind: "local", Type: rawType, Name: pname, Span: sp}
				}
				if pd.Initializer != nil {
					cond := &tsfgHirExpr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  targetRef,
						Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					}
					assignStmt := tsfgHirStmt{
						Kind: "expr",
						Expr: &tsfgHirExpr{Kind: "assign", Type: rawType, Op: "=", Left: targetRef, Right: defExpr, Span: sp},
						Span: sp,
					}
					prologue = append(prologue, tsfgHirStmt{Kind: "if", Cond: cond, Then: []tsfgHirStmt{assignStmt}, Span: sp})
				}
			}
		} else if pd.Name() != nil {
			if pd.Initializer != nil && rawType != innerType {
				rawName := fmt.Sprintf("__arg_param_%d", i)
				synthName := fmt.Sprintf("__param_%d", i)
				hf.Params[i+paramOffset].Name = rawName
				scope.declare(nil, synthName, innerType, true)
				rawRef := &tsfgHirExpr{Kind: "local", Type: rawType, Name: rawName, Span: sp}
				initExpr := &tsfgHirExpr{
					Kind: "ternary", Type: innerType,
					Cond: &tsfgHirExpr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  rawRef,
						Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					},
					Then: defExpr,
					Else: &tsfgHirExpr{Kind: "cast", Type: innerType, Left: rawRef, Span: sp},
					Span: sp,
				}
				prologue = append(prologue, tsfgHirStmt{Kind: "var", Name: synthName, Type: innerType, Mutable: true, Expr: initExpr, Span: sp})
				srcExpr := &tsfgHirExpr{Kind: "local", Type: innerType, Name: synthName, Span: sp}
				prologue = append(prologue, c.lowerDestructuring(pd.Name(), srcExpr, innerType, true, scope, sf)...)
			} else {
				synthName := fmt.Sprintf("__param_%d", i)
				hf.Params[i+paramOffset].Name = synthName
				scope.declare(nil, synthName, rawType, true)
				srcExpr := &tsfgHirExpr{Kind: "local", Type: rawType, Name: synthName, Span: sp}
				if pd.Initializer != nil {
					cond := &tsfgHirExpr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  srcExpr,
						Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					}
					assignStmt := tsfgHirStmt{
						Kind: "expr",
						Expr: &tsfgHirExpr{Kind: "assign", Type: rawType, Op: "=", Left: srcExpr, Right: defExpr, Span: sp},
						Span: sp,
					}
					prologue = append(prologue, tsfgHirStmt{Kind: "if", Cond: cond, Then: []tsfgHirStmt{assignStmt}, Span: sp})
				}
				prologue = append(prologue, c.lowerDestructuring(pd.Name(), srcExpr, rawType, true, scope, sf)...)
			}
		}
	}
	return prologue
}

func (c *hirCompiler) ensureFunctionReturnType(hf *tsfgHirFunction) string {
	if hf == nil {
		return "void"
	}
	if strings.HasPrefix(hf.ID, "extern:") {
		if hf.ReturnType == "" {
			return "void"
		}
		return hf.ReturnType
	}
	if c.widenedPreInfer[hf.ID] {
		return "unknown"
	}
	if hf.ReturnType != "" && hf.ReturnType != "unknown" {
		return hf.ReturnType
	}
	if c.inferringPreScan || c.loweringFn[hf.ID] {
		if pre := c.preInferredRet[hf.ID]; pre != "" {
			return pre
		}
		return ""
	}
	if decl, ok := c.fnDeclByID[hf.ID]; ok {
		sf := ast.GetSourceFileOfNode(decl)
		tSubst := c.fnTypeSubst[hf.ID]
		chSubst := c.fnCheckSubst[hf.ID]
		if !c.fnHeaderDone[hf.ID] && tSubst == nil {
			c.populateFuncHeader(sf, decl, hf, tSubst, chSubst)
			if hf.ReturnType != "" && hf.ReturnType != "unknown" {
				return hf.ReturnType
			}
		}
		c.lowerFunctionBody(sf, decl, hf, tSubst, chSubst)
	} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok {
		tSubst := c.fnTypeSubst[hf.ID]
		if tSubst == nil {
			tSubst = c.classTypeSubst[hf.OwnerClass]
		}
		chSubst := c.fnCheckSubst[hf.ID]
		if chSubst == nil {
			chSubst = c.classCheckSubst[hf.OwnerClass]
		}
		c.lowerMethodBody(ast.GetSourceFileOfNode(mDecl), mDecl, hf, tSubst, chSubst)
	}
	if hf.ReturnType == "" {
		return "void"
	}
	return hf.ReturnType
}

func hirTypeNestingDepth(t string) int {
	cur, maxD := 0, 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '<', '[', '{', '(':
			cur++
			if cur > maxD {
				maxD = cur
			}
		case '>', ']', '}', ')':
			if t[i] == '>' && i > 0 && t[i-1] == '-' {
				continue
			}
			if cur > 0 {
				cur--
			}
		}
	}
	return maxD
}

func isOversizedInferredReturn(t string) bool {
	return len(t) > 512 || hirTypeNestingDepth(t) > 8
}

// preInferAllReturnTypes runs a global fixed-point pre-scan across all unannotated functions and
// class methods (including mutually-recursive generic monomorphizations and cross-module SCCs)
// BEFORE body lowering begins, so recursive calls observe exact fixed-width return types.
func (c *hirCompiler) preInferAllReturnTypes() {
	if c.inferringPreScan {
		return
	}
	prevPre := c.inferringPreScan
	c.inferringPreScan = true
	defer func() { c.inferringPreScan = prevPre }()

	// Precompute cyclic call-graph membership over unannotated functions so widening ONLY applies
	// to functions participating in a recursive cycle (never non-recursive functions).
	unannotBodies := map[string]*ast.Node{}
	bySym := map[*ast.Symbol][]string{}
	byMethodName := map[string][]string{}
	for _, hf := range c.functions {
		if hf == nil || hf.ReturnType != "" || strings.HasPrefix(hf.ID, "extern:") {
			continue
		}
		if decl, ok := c.fnDeclByID[hf.ID]; ok && decl != nil {
			fd := decl.AsFunctionDeclaration()
			if fd.Body != nil && fd.Body.Kind == ast.KindBlock {
				unannotBodies[hf.ID] = fd.Body
				if fd.Name() != nil {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name())); sym != nil {
						bySym[sym] = append(bySym[sym], hf.ID)
					}
				}
			}
		} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok && mDecl != nil {
			if mDecl.Body() != nil && mDecl.Body().Kind == ast.KindBlock {
				unannotBodies[hf.ID] = mDecl.Body()
				if mDecl.Name() != nil {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(mDecl.Name())); sym != nil {
						bySym[sym] = append(bySym[sym], hf.ID)
					}
					if mName := mDecl.Name().Text(); mName != "" {
						byMethodName[mName] = append(byMethodName[mName], hf.ID)
					}
				}
			}
		}
	}
	adj := map[string]map[string]bool{}
	for id, body := range unannotBodies {
		edges := map[string]bool{}
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil {
				return
			}
			switch n.Kind {
			case ast.KindIdentifier:
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(n)); sym != nil {
					for _, tgt := range bySym[sym] {
						edges[tgt] = true
					}
				}
			case ast.KindPropertyAccessExpression:
				pa := n.AsPropertyAccessExpression()
				if pa.Name() != nil {
					for _, tgt := range byMethodName[pa.Name().Text()] {
						edges[tgt] = true
					}
				}
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return false
			})
		}
		walk(body)
		adj[id] = edges
	}
	inCycle := map[string]bool{}
	for start := range unannotBodies {
		seen := map[string]bool{}
		stack := make([]string, 0, len(adj[start]))
		for nxt := range adj[start] {
			stack = append(stack, nxt)
		}
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if cur == start {
				inCycle[start] = true
				break
			}
			if seen[cur] {
				continue
			}
			seen[cur] = true
			for nxt := range adj[cur] {
				if !seen[nxt] {
					stack = append(stack, nxt)
				}
			}
		}
	}

	for {
		nextRet := map[string]string{}
		newlyWidened := map[string]bool{}
		for _, hf := range c.functions {
			if hf == nil || hf.ReturnType != "" || c.widenedPreInfer[hf.ID] || strings.HasPrefix(hf.ID, "extern:") {
				continue
			}
			var sf *ast.SourceFile
			var params []*ast.Node
			var body *ast.Node
			offset := 0
			tSubst := c.fnTypeSubst[hf.ID]
			chSubst := c.fnCheckSubst[hf.ID]
			if decl, ok := c.fnDeclByID[hf.ID]; ok && decl != nil {
				fd := decl.AsFunctionDeclaration()
				if fd.Body == nil || fd.Body.Kind != ast.KindBlock {
					continue
				}
				sf = ast.GetSourceFileOfNode(decl)
				params = runtimeParamNodes(fd.Parameters)
				body = fd.Body
				c.unannotatedFnIDs[hf.ID] = true
			} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok && mDecl != nil {
				if mDecl.Body() == nil || mDecl.Body().Kind != ast.KindBlock {
					continue
				}
				sf = ast.GetSourceFileOfNode(mDecl)
				if !hasStaticModifier(mDecl) {
					offset = 1
				}
				switch mDecl.Kind {
				case ast.KindMethodDeclaration:
					params = runtimeParamNodes(mDecl.AsMethodDeclaration().Parameters)
				case ast.KindSetAccessor:
					params = runtimeParamNodes(mDecl.AsSetAccessorDeclaration().Parameters)
				}
				body = mDecl.Body()
				if tSubst == nil {
					tSubst = c.classTypeSubst[hf.OwnerClass]
				}
				if chSubst == nil {
					chSubst = c.classCheckSubst[hf.OwnerClass]
				}
				c.unannotatedFnIDs[hf.ID] = true
			} else {
				continue
			}
			ownerCls := hf.OwnerClass
			if hf.Kind == "static_method" || hf.Kind == "static_getter" || hf.Kind == "static_setter" {
				ownerCls = ""
			}
			fb := &hirFnBuild{
				fn:           hf,
				file:         sf,
				ownerClass:   ownerCls,
				typeSubst:    tSubst,
				checkerSubst: chSubst,
				envBySym:     map[*ast.Symbol]int{},
				capBySym:     map[*ast.Symbol]tsfgHirCapture{},
				effects:      map[string]bool{},
				directCalls:  map[string]bool{},
			}
			sc := newHirScope(nil, fb, false)
			for i, p := range params {
				pd := p.AsParameterDeclaration()
				pt := "unknown"
				if pd.Initializer != nil {
					pt = c.resolveParamOrVarType(pd.Type, pd.Initializer, p, tSubst, chSubst)
					initT := c.inferExprHirType(pd.Initializer, sc)
					initHasUndef := initT != "" && slices.Contains(splitUnionTopLevel(initT), "undefined")
					reassigned := false
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && slices.Contains(splitUnionTopLevel(pt), "undefined") {
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						reassigned = c.bodyAssignsSym(body, sym)
					}
					if !initHasUndef && !reassigned {
						if narrowed := removeUndefinedUnion(pt); narrowed != "never" && narrowed != "" {
							pt = narrowed
						}
					}
				} else if i+offset < len(hf.Params) {
					pt = hf.Params[i+offset].Type
				}
				if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
					sc.declare(sym, pd.Name().Text(), pt, true)
				}
			}
			inferred := c.inferBodyReturnHirType(body, sc)
			if inferred == "" || inferred == "void" {
				continue
			}
			prev := c.preInferredRet[hf.ID]
			if inferred == "unknown" {
				if prev != "unknown" {
					nextRet[hf.ID] = "unknown"
				}
				continue
			}
			next := inferred
			if prev != "" && prev != inferred {
				next = mergeHirUnionTypes(prev, inferred)
			}
			if next != prev {
				if prev != "" && inCycle[hf.ID] && isOversizedInferredReturn(next) {
					newlyWidened[hf.ID] = true
				} else {
					nextRet[hf.ID] = next
				}
			}
		}
		if len(newlyWidened) > 0 {
			for id := range newlyWidened {
				c.widenedPreInfer[id] = true
			}
			// Reset all non-widened entries so callers recompute cleanly from widened "unknown"
			// without retaining stale intermediate unions or depending on declaration order.
			c.preInferredRet = map[string]string{}
			for id := range c.widenedPreInfer {
				c.preInferredRet[id] = "unknown"
			}
			continue
		}
		if len(nextRet) == 0 {
			break
		}
		for id, rt := range nextRet {
			c.preInferredRet[id] = rt
		}
	}
}

func (c *hirCompiler) preInferBodyReturnType(bodyNode *ast.Node, scope *hirScope) string {
	if bodyNode == nil || scope == nil {
		return ""
	}
	prevPre := c.inferringPreScan
	c.inferringPreScan = true
	defer func() { c.inferringPreScan = prevPre }()
	preScope := newHirScope(scope, scope.fn, false)
	ret := c.inferBodyReturnHirType(bodyNode, preScope)
	if ret == "unknown" || ret == "void" {
		return ""
	}
	return ret
}

func (c *hirCompiler) backpatchAndValidateSelfCalls(stmts []tsfgHirStmt, targetID, prevType, inferredType string, sf *ast.SourceFile, fnNode *ast.Node) {
	if inferredType == "" || inferredType == "unknown" {
		return
	}
	cloneScopeMap := func(m map[string]string) map[string]string {
		out := make(map[string]string, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	patchedExprs := map[*tsfgHirExpr]bool{}
	var patchExpr func(e *tsfgHirExpr, curVars map[string]string)
	patchExpr = func(e *tsfgHirExpr, curVars map[string]string) {
		if e == nil {
			return
		}
		patchExpr(e.Left, curVars)
		patchExpr(e.Right, curVars)
		patchExpr(e.Cond, curVars)
		patchExpr(e.Then, curVars)
		patchExpr(e.Else, curVars)
		patchExpr(e.Receiver, curVars)
		for _, a := range e.Args {
			patchExpr(a, curVars)
		}
		for i := range e.Props {
			patchExpr(e.Props[i].Value, curVars)
		}
		if (e.Kind == "call" || e.Kind == "method_call" || e.Kind == "super_method") && e.Target == targetID && (e.Type == "" || (prevType != "" && e.Type == prevType && prevType != inferredType)) {
			e.Type = inferredType
			patchedExprs[e] = true
		} else if (e.Kind == "call_indirect" || e.Kind == "opt_call") && e.Type == "" {
			e.Type = inferredType
			patchedExprs[e] = true
		} else if e.Kind == "local" || e.Kind == "env_var" {
			if vt, ok := curVars[e.Name]; ok && (e.Type == "" || (prevType != "" && e.Type == prevType && e.Type != vt)) {
				e.Type = vt
				patchedExprs[e] = true
			}
		} else if e.Type == "" || (prevType != "" && e.Type == prevType && prevType != inferredType && ((e.Left != nil && patchedExprs[e.Left]) || (e.Right != nil && patchedExprs[e.Right]) || (e.Then != nil && patchedExprs[e.Then]) || (e.Else != nil && patchedExprs[e.Else]))) {
			if e.Kind == "binary" && e.Left != nil && e.Left.Type != "" {
				e.Type = e.Left.Type
				patchedExprs[e] = true
			} else if e.Kind == "binary" && e.Right != nil && e.Right.Type != "" {
				e.Type = e.Right.Type
				patchedExprs[e] = true
			} else if e.Kind == "ternary" && e.Then != nil && e.Then.Type != "" {
				if e.Else != nil && e.Else.Type != "" && e.Else.Type != e.Then.Type {
					e.Type = canonicalUnion([]string{e.Then.Type, e.Else.Type})
				} else {
					e.Type = e.Then.Type
				}
				patchedExprs[e] = true
			} else if e.Kind == "unary" && e.Left != nil && e.Left.Type != "" {
				e.Type = e.Left.Type
				patchedExprs[e] = true
			}
		}
	}
	inferredVarStmts := map[*tsfgHirStmt]bool{}
	var patchStmts func(ss []tsfgHirStmt, curVars map[string]string)
	patchStmts = func(ss []tsfgHirStmt, curVars map[string]string) {
		for i := range ss {
			st := &ss[i]
			patchExpr(st.Expr, curVars)
			patchExpr(st.Cond, curVars)
			patchExpr(st.Update, curVars)
			if st.Kind == "var" {
				if st.Expr != nil && st.Expr.Type != "" && (st.Type == "" || (prevType != "" && st.Type == prevType && patchedExprs[st.Expr] && prevType != inferredType)) {
					st.Type = st.Expr.Type
					curVars[st.Name] = st.Type
					inferredVarStmts[st] = true
				} else if st.Type != "" {
					// Record lexically shadowed explicit declarations so outer inferred variables never leak into inner blocks!
					curVars[st.Name] = st.Type
				}
			}
			if st.Init != nil {
				initVars := cloneScopeMap(curVars)
				tmp := []tsfgHirStmt{*st.Init}
				patchStmts(tmp, initVars)
				*st.Init = tmp[0]
				patchStmts(st.Body, initVars)
			} else {
				patchStmts(st.Body, cloneScopeMap(curVars))
			}
			patchStmts(st.Then, cloneScopeMap(curVars))
			patchStmts(st.Else, cloneScopeMap(curVars))
			patchStmts(st.CatchBody, cloneScopeMap(curVars))
			patchStmts(st.Finally, cloneScopeMap(curVars))
			for ci := range st.Cases {
				patchExpr(st.Cases[ci].Test, curVars)
				patchStmts(st.Cases[ci].Body, cloneScopeMap(curVars))
			}
		}
	}
	patchStmts(stmts, map[string]string{})
	if len(patchedExprs) == 0 || sf == nil {
		return
	}
	// Re-validate ALL consumers of newly-patched self-call expressions so deferred "" or widened
	// inferred return types can never bypass scalar/type compatibility checks!
	var validateExpr func(e *tsfgHirExpr)
	validateExpr = func(e *tsfgHirExpr) {
		if e == nil {
			return
		}
		validateExpr(e.Left)
		validateExpr(e.Right)
		validateExpr(e.Cond)
		validateExpr(e.Then)
		validateExpr(e.Else)
		validateExpr(e.Receiver)
		for _, a := range e.Args {
			validateExpr(a)
		}
		for i := range e.Props {
			validateExpr(e.Props[i].Value)
		}
		switch e.Kind {
		case "assign", "prop_set", "elem_set":
			rhsExpr := e.Right
			if e.Kind == "elem_set" && rhsExpr == nil && len(e.Args) > 0 {
				rhsExpr = e.Args[len(e.Args)-1]
			}
			if rhsExpr != nil && patchedExprs[rhsExpr] {
				lhsT := ""
				switch e.Kind {
				case "assign":
					if e.Left != nil {
						lhsT = e.Left.Type
					}
				case "prop_set":
					if e.Left != nil && e.Left.Type != "" {
						lhsT = e.Left.Type
					} else if e.OwnerType != "" && e.Name != "" {
						if fT, fIdx := c.resolveMemberField(e.OwnerType, e.Name); fIdx >= 0 && fT != "" {
							lhsT = fT
						} else if ownerTD := c.typeByID[removeNullishUnion(e.OwnerType)]; ownerTD != nil {
							if setter := c.findMethod(ownerTD, e.Name, "setter"); setter != nil {
								if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
									lhsT = sFn.Params[1].Type
								} else if len(setter.ParamTypes) > 0 {
									lhsT = setter.ParamTypes[0]
								}
							}
						}
					}
				case "elem_set":
					if e.Left != nil && e.Left.Type != "" {
						lhsT = e.Left.Type
					} else if e.Receiver != nil {
						if el, ok := extractIndexableElem(removeNullishUnion(e.Receiver.Type)); ok && el != "" {
							lhsT = el
						}
					}
				}
				if lhsT != "" && lhsT != "unknown" {
					op := e.Op
					if op == "" {
						op = "="
					}
					isShiftAssign := op == "<<=" || op == ">>=" || op == ">>>="
					isBitAssign := op == "&=" || op == "|=" || op == "^="
					c.validateAssignOpScalars(op, lhsT, rhsExpr.Type, isShiftAssign, isBitAssign, sf, fnNode, fnNode)
				}
			}
		case "elem_get":
			if len(e.Args) > 0 && e.Args[0] != nil && patchedExprs[e.Args[0]] && e.Receiver != nil {
				baseT := removeNullishUnion(e.Receiver.Type)
				if _, ok := extractIndexableElem(baseT); ok || baseT == "string" {
					if _, isInt := tsfgIntScalars[e.Args[0].Type]; !isInt {
						c.addError("r01-d-index-type", "r01-indexing", "types",
							fmt.Sprintf("index must be an integer scalar, got '%s'", e.Args[0].Type), sf, fnNode)
					}
				} else if _, _, isTup := parseTupleOrEmpty(baseT); isTup {
					if _, isInt := tsfgIntScalars[e.Args[0].Type]; !isInt {
						c.addError("r01-d-index-type", "r01-indexing", "types",
							fmt.Sprintf("index must be an integer scalar, got '%s'", e.Args[0].Type), sf, fnNode)
					}
				}
			}
		case "call", "method_call", "super_method", "new", "super_ctor":
			callee := c.fnByID[e.Target]
			if callee == nil && e.Kind == "new" {
				if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
					callee = c.fnByID[td.ConstructorID]
				}
			}
			if callee != nil {
				offset := 0
				if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" {
					offset = 1
				}
				for i, arg := range e.Args {
					if arg != nil && patchedExprs[arg] && i+offset < len(callee.Params) {
						c.checkScalarCompat(callee.Params[i+offset].Type, arg.Type, sf, fnNode)
					}
				}
			}
		case "call_indirect", "opt_call":
			callee := e.Receiver
			if callee == nil {
				callee = e.Left
			}
			if callee != nil {
				calleeT := removeNullishUnion(callee.Type)
				var ps []string
				okFn := false
				if p, _, ok := parseFnSigType(calleeT); ok {
					ps, okFn = p, true
				} else if td := c.typeByID[calleeT]; td != nil {
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
						ps, okFn = cs.ParamTypes, true
					}
				}
				if okFn {
					for i, arg := range e.Args {
						if arg != nil && patchedExprs[arg] && i < len(ps) {
							c.checkScalarCompat(ps[i], arg.Type, sf, fnNode)
						}
					}
				}
			}
		case "cast":
			if e.Left != nil && patchedExprs[e.Left] && e.Type != "" {
				c.checkAsScalarCast(e.Left.Type, e.Type, sf, fnNode)
				if !tsfgScalarTypes[e.Type] {
					c.checkAsNonScalarCast(e.Type, e.Left.Type, sf, fnNode)
				}
			}
		case "unary":
			if e.Op == "~" && e.Left != nil && patchedExprs[e.Left] {
				if _, isInt := tsfgIntScalars[e.Left.Type]; !isInt {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("bitwise '~' requires an integer scalar, got '%s'", e.Left.Type), sf, fnNode)
				}
			}
		case "binary":
			if e.Left != nil && e.Right != nil && (patchedExprs[e.Left] || patchedExprs[e.Right]) {
				if e.Op != "&&" && e.Op != "||" && e.Op != "??" && e.Op != "<<" && e.Op != ">>" && e.Op != ">>>" &&
					tsfgScalarTypes[e.Left.Type] && tsfgScalarTypes[e.Right.Type] && e.Left.Type != e.Right.Type {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("implicit scalar conversion between '%s' and '%s' in '%s' is forbidden", e.Left.Type, e.Right.Type, e.Op), sf, fnNode)
				}
			}
		case "convert", "math_op":
			if e.Kind == "math_op" && (e.Name == "imul" || e.Name == "clz32") {
				for _, arg := range e.Args {
					if arg != nil && patchedExprs[arg] {
						c.checkScalarCompat("i32", arg.Type, sf, fnNode)
					}
				}
			}
		case "array_lit":
			if elT, _, ok := parseArrayLikeElem(e.Type); ok && elT != "" {
				for _, a := range e.Args {
					if a != nil && patchedExprs[a] {
						c.checkScalarCompat(elT, a.Type, sf, fnNode)
					}
				}
			}
		case "tuple_lit":
			if tup := parseTupleTypes(e.Type); len(tup) > 0 {
				for i, a := range e.Args {
					if i < len(tup) && a != nil && patchedExprs[a] {
						c.checkScalarCompat(tup[i], a.Type, sf, fnNode)
					}
				}
			}
		case "object_lit":
			if td := c.typeByID[e.Type]; td != nil {
				for _, p := range e.Props {
					if p.Value != nil && patchedExprs[p.Value] {
						if ft, idx := c.resolveMemberField(td.ID, p.Key); idx >= 0 && ft != "" {
							c.checkScalarCompat(ft, p.Value.Type, sf, fnNode)
						}
					}
				}
			}
		}
	}
	var validateStmts func(ss []tsfgHirStmt)
	validateStmts = func(ss []tsfgHirStmt) {
		for i := range ss {
			st := &ss[i]
			validateExpr(st.Expr)
			validateExpr(st.Cond)
			validateExpr(st.Update)
			if st.Kind == "var" && st.Type != "" && st.Expr != nil && patchedExprs[st.Expr] && !inferredVarStmts[st] {
				c.checkScalarCompat(st.Type, st.Expr.Type, sf, fnNode)
			}
			if st.Kind == "switch" && st.Expr != nil && st.Expr.Type != "" {
				for ci := range st.Cases {
					ct := st.Cases[ci].Test
					if ct != nil && (patchedExprs[st.Expr] || patchedExprs[ct]) {
						c.checkScalarCompat(st.Expr.Type, ct.Type, sf, fnNode)
					}
				}
			}
			if st.Init != nil {
				validateStmts([]tsfgHirStmt{*st.Init})
			}
			validateStmts(st.Then)
			validateStmts(st.Else)
			validateStmts(st.Body)
			validateStmts(st.CatchBody)
			validateStmts(st.Finally)
			for ci := range st.Cases {
				validateExpr(st.Cases[ci].Test)
				validateStmts(st.Cases[ci].Body)
			}
		}
	}
	validateStmts(stmts)
}

func (c *hirCompiler) lowerBlockStmts(stmts []*ast.Node, scope *hirScope) []tsfgHirStmt {
	if len(stmts) == 0 {
		return nil
	}
	prevActiveScope := c.activeScope
	preScope := newHirScope(scope, scope.fn, false)
	c.activeScope = preScope
	defer func() { c.activeScope = prevActiveScope }()

	var hoisted []*pendingHoistedFn
	// Pass 1 (hoist FIRST): register nested FunctionDeclarations so forward calls, mutual/self recursion,
	// AND forward-captured VariableStatement initializers (`const x = makeVal(); function makeVal() { ... }`) resolve exact return types!
	for _, s := range stmts {
		if s.Kind == ast.KindFunctionDeclaration {
			fd := s.AsFunctionDeclaration()
			if fd.Body == nil || fd.Name() == nil {
				continue
			}
			name := fd.Name().Text()
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
			var pStrs []string
			for _, p := range runtimeParamNodes(fd.Parameters) {
				pd := p.AsParameterDeclaration()
				pStrs = append(pStrs, c.resolveParamOrVarType(pd.Type, pd.Initializer, p, scope.fn.typeSubst, scope.fn.checkerSubst))
			}
			retT := ""
			if fd.Type != nil {
				retT = c.resolveTypeNode(fd.Type, scope.fn.typeSubst, 0)
			}
			placeholderSig := formatFnSigType(pStrs, retT)
			b := c.declareBinding(scope, sym, name, placeholderSig, true)
			h := &pendingHoistedFn{stmt: s, name: name, sym: sym, bind: b, scope: scope, preScope: preScope}
			hoisted = append(hoisted, h)
			if sym != nil {
				c.pendingNestedFns[sym] = h
			}
		}
	}
	defer func() {
		for _, h := range hoisted {
			if h.sym != nil {
				delete(c.pendingNestedFns, h.sym)
			}
		}
	}()

	// Pass 0.5a (inferringPreScan=true): scan ALL VariableStatements in declaration order into `preScope`
	// (and pre-declare captured bindings in `scope`) WITHOUT prematurely lowering hoisted nested functions!
	type deferredVarCap struct {
		decl  *ast.Node
		sym   *ast.Symbol
		name  string
		isMut bool
		isPat bool
	}
	var deferredVars []deferredVarCap
	var predeclareAllPat func(pat *ast.Node, srcType string, isMut bool, declNode *ast.Node) bool
	predeclareAllPat = func(pat *ast.Node, srcType string, isMut bool, declNode *ast.Node) bool {
		if pat == nil {
			return false
		}
		hasUnresolved := false
		switch pat.Kind {
		case ast.KindIdentifier:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
			t := srcType
			if t == "" || t == "unknown" {
				hasUnresolved = true
				if !c.inferringPreScan {
					t = c.resolveCheckerType(c.check.GetTypeAtLocation(pat), scope.fn.checkerSubst, 0)
				} else {
					t = "unknown"
				}
			}
			preScope.declare(sym, pat.Text(), t, isMut)
			if sym != nil && c.capturedSyms[sym] {
				c.declareBinding(scope, sym, pat.Text(), t, isMut)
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
				if be.DotDotDotToken != nil {
					restT := resolveArrayRestSliceType(srcType, i)
					if predeclareAllPat(be.Name(), restT, isMut, declNode) {
						hasUnresolved = true
					}
					continue
				}
				elT := resolveIndexedSlotType(srcType, i)
				if be.Initializer != nil {
					elT = removeUndefinedUnion(elT)
				}
				if predeclareAllPat(be.Name(), elT, isMut, declNode) {
					hasUnresolved = true
				}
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
				var propKey string
				if be.PropertyName != nil {
					propKey, _ = safePropNameText(be.PropertyName)
				} else if be.Name().Kind == ast.KindIdentifier {
					propKey = be.Name().Text()
				}
				fT, _ := c.resolveMemberField(srcType, propKey)
				if be.Initializer != nil {
					fT = removeUndefinedUnion(fT)
				}
				if predeclareAllPat(be.Name(), fT, isMut, declNode) {
					hasUnresolved = true
				}
			}
		}
		return hasUnresolved
	}
	prevPreScan := c.inferringPreScan
	c.inferringPreScan = true
	for _, s := range stmts {
		if s.Kind != ast.KindVariableStatement {
			continue
		}
		vdl := s.AsVariableStatement().DeclarationList
		isMut := vdl.Flags&ast.NodeFlagsConst == 0
		for _, d := range vdl.AsVariableDeclarationList().Declarations.Nodes {
			vd := d.AsVariableDeclaration()
			if vd.Name() == nil {
				continue
			}
			if vd.Name().Kind == ast.KindIdentifier {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
				name := vd.Name().Text()
				varType := ""
				if vd.Type != nil {
					varType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
				} else if vd.Initializer != nil {
					varType = c.inferExprHirType(vd.Initializer, preScope)
					if varType == "" || varType == "unknown" || strings.HasSuffix(varType, "->") || strings.HasSuffix(varType, "->unknown") {
						deferredVars = append(deferredVars, deferredVarCap{decl: d, sym: sym, name: name, isMut: isMut})
					}
				}
				if varType == "" {
					varType = "unknown"
				}
				preScope.declare(sym, name, varType, isMut)
				if sym != nil && c.capturedSyms[sym] {
					c.declareBinding(scope, sym, name, varType, isMut)
				}
			} else {
				srcType := ""
				if vd.Type != nil {
					srcType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
				} else if vd.Initializer != nil {
					srcType = c.inferExprHirType(vd.Initializer, preScope)
				}
				if predeclareAllPat(vd.Name(), srcType, isMut, d) || srcType == "" || srcType == "unknown" {
					deferredVars = append(deferredVars, deferredVarCap{decl: d, isMut: isMut, isPat: true})
				}
			}
		}
	}
	c.inferringPreScan = prevPreScan

	refreshHoistedSigs := func() {
		prevSc := c.activeScope
		prevPre := c.inferringPreScan
		c.activeScope = preScope
		c.inferringPreScan = true
		pStrsByH := make([][]string, len(hoisted))
		for idx, h := range hoisted {
			if h.lowered || h.lowering || h.stmt == nil {
				continue
			}
			fd := h.stmt.AsFunctionDeclaration()
			var pStrs []string
			for _, p := range runtimeParamNodes(fd.Parameters) {
				pd := p.AsParameterDeclaration()
				pStrs = append(pStrs, c.resolveParamOrVarType(pd.Type, pd.Initializer, p, scope.fn.typeSubst, scope.fn.checkerSubst))
			}
			pStrsByH[idx] = pStrs
			retT := ""
			if fd.Type != nil {
				retT = c.resolveTypeNode(fd.Type, scope.fn.typeSubst, 0)
			}
			h.bind.typ = formatFnSigType(pStrs, retT)
		}
		// Fixed-point pre-inference for unannotated hoisted nested functions so mutual recursion
		// (`function b() { const _ = a(); return 1 as i8; } function a(): f32 { return b(); }`)
		// resolves concrete return types BEFORE lowering begins and NEVER emits `fn()->` or untyped `call_indirect`!
		for iter := 0; iter <= len(hoisted); iter++ {
			changed := false
			for idx, h := range hoisted {
				if h.lowered || h.lowering || h.stmt == nil {
					continue
				}
				fd := h.stmt.AsFunctionDeclaration()
				if fd.Type != nil || fd.Body == nil {
					continue
				}
				inferScope := newHirScope(preScope, scope.fn, false)
				for i, p := range runtimeParamNodes(fd.Parameters) {
					pd := p.AsParameterDeclaration()
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && i < len(pStrsByH[idx]) {
						psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						inferScope.declare(psym, pd.Name().Text(), pStrsByH[idx][i], true)
					}
				}
				retT := c.inferBodyReturnHirType(fd.Body, inferScope)
				if retT != "" && retT != "unknown" {
					newSig := formatFnSigType(pStrsByH[idx], retT)
					if h.bind.typ != newSig {
						h.bind.typ = newSig
						if h.bind.captured && h.bind.envSlot >= 0 && h.bind.envSlot < len(scope.fn.envSlots) {
							scope.fn.envSlots[h.bind.envSlot].Type = newSig
						}
						changed = true
					}
				}
			}
			if !changed {
				break
			}
		}
		// Guarantee no hoisted function retains an empty `fn()->` return type even under pure mutual recursion.
		for idx, h := range hoisted {
			if h.lowered || h.lowering || h.stmt == nil {
				continue
			}
			if strings.HasSuffix(h.bind.typ, "->") {
				retT := "unknown"
				if sig := c.check.GetSignatureFromDeclaration(h.stmt); sig != nil {
					if rt := c.resolveCheckerType(c.check.GetReturnTypeOfSignature(sig), scope.fn.checkerSubst, 0); rt != "" {
						retT = rt
					}
				}
				newSig := formatFnSigType(pStrsByH[idx], retT)
				h.bind.typ = newSig
				if h.bind.captured && h.bind.envSlot >= 0 && h.bind.envSlot < len(scope.fn.envSlots) {
					scope.fn.envSlots[h.bind.envSlot].Type = newSig
				}
			}
		}
		c.inferringPreScan = prevPre
		c.activeScope = prevSc
	}
	refreshHoistedSigs()

	// Helper: check if a hoisted nested function directly or transitively (via another un-lowered hoisted function)
	// references a block-captured binding (or `typeof local` in signature) whose type is still unresolved (`"unknown"`),
	// resolving shorthand `{ x }` symbols too!
	var hoistedDependsOnUnresolvedRec func(h *pendingHoistedFn, visited map[*pendingHoistedFn]bool) bool
	hoistedDependsOnUnresolvedRec = func(h *pendingHoistedFn, visited map[*pendingHoistedFn]bool) bool {
		if h == nil || h.stmt == nil || visited[h] {
			return false
		}
		visited[h] = true
		blocked := false
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil || blocked {
				return false
			}
			if n.Kind == ast.KindIdentifier {
				var sym *ast.Symbol
				if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
					sym = c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(n.Parent))
				} else {
					sym = c.resolveSymbol(c.check.GetSymbolAtLocation(n))
				}
				if sym != nil {
					if b, ok := scope.bindings[sym]; ok && (b.typ == "" || b.typ == "unknown") {
						blocked = true
						return true
					}
					if b, ok := preScope.bindings[sym]; ok && (b.typ == "" || b.typ == "unknown") {
						blocked = true
						return true
					}
					if other, ok := c.pendingNestedFns[sym]; ok && other != nil && other != h && !other.lowered {
						if hoistedDependsOnUnresolvedRec(other, visited) {
							blocked = true
							return true
						}
					}
				}
			}
			n.ForEachChild(walk)
			return false
		}
		fd := h.stmt.AsFunctionDeclaration()
		if fd.Parameters != nil {
			for _, p := range fd.Parameters.Nodes {
				walk(p)
			}
		}
		if fd.Type != nil {
			walk(fd.Type)
		}
		if fd.Body != nil {
			walk(fd.Body)
		}
		return blocked
	}
	hoistedDependsOnUnresolved := func(h *pendingHoistedFn) bool {
		return hoistedDependsOnUnresolvedRec(h, map[*pendingHoistedFn]bool{})
	}

	refreshDeferredVars := func(allowFallback bool) bool {
		anyChanged := false
		prev := c.inferringPreScan
		c.inferringPreScan = !allowFallback
		for _, dv := range deferredVars {
			vd := dv.decl.AsVariableDeclaration()
			if vd.Initializer == nil {
				continue
			}
			if dv.isPat {
				srcType := c.inferExprHirType(vd.Initializer, preScope)
				if srcType != "" && srcType != "unknown" {
					predeclareAllPat(vd.Name(), srcType, dv.isMut, dv.decl)
					anyChanged = true
				} else if allowFallback {
					predeclareAllPat(vd.Name(), srcType, dv.isMut, dv.decl)
				}
				continue
			}
			refined := c.inferExprHirType(vd.Initializer, preScope)
			if allowFallback && (refined == "" || refined == "unknown") {
				refined = c.resolveParamOrVarType(vd.Type, vd.Initializer, dv.decl, scope.fn.typeSubst, scope.fn.checkerSubst)
			}
			if refined != "" && refined != "unknown" && !strings.HasSuffix(refined, "->") && !strings.HasSuffix(refined, "->unknown") {
				oldT := ""
				if b, ok := preScope.bindings[dv.sym]; ok {
					oldT = b.typ
				}
				if oldT != refined {
					anyChanged = true
					preScope.declare(dv.sym, dv.name, refined, dv.isMut)
					if dv.sym != nil && c.capturedSyms[dv.sym] {
						c.declareBinding(scope, dv.sym, dv.name, refined, dv.isMut)
					}
				}
			}
		}
		c.inferringPreScan = prev
		if anyChanged {
			refreshHoistedSigs()
		}
		return anyChanged
	}

	// Pass 1.5: dependency-ordered lowering of hoisted nested functions interleaved with deferred variable refreshes!
	sf := scope.fn.file
	for pass := 0; pass <= len(hoisted); pass++ {
		progressed := false
		for _, h := range hoisted {
			if h.lowered || hoistedDependsOnUnresolved(h) {
				continue
			}
			c.ensureNestedFnLowered(h)
			progressed = true
		}
		if refreshDeferredVars(false) {
			progressed = true
		}
		if !progressed {
			break
		}
	}
	var hoistedStmts []tsfgHirStmt
	for _, h := range hoisted {
		clExpr := c.ensureNestedFnLowered(h)
		hoistedStmts = append(hoistedStmts, tsfgHirStmt{
			Kind: "var", Name: h.name, Type: clExpr.Type, Mutable: true,
			Captured: h.bind.captured, EnvSlot: h.bind.envSlot, Expr: clExpr, Span: nodeHirSpan(sf, h.stmt),
		})
	}
	// Pass 0.5c: final refresh of any remaining deferred variables after all hoisted nested functions are lowered!
	refreshDeferredVars(true)

	// Pass 2: lower all non-function statements in source order.
	c.activeScope = scope
	var body []tsfgHirStmt
	for _, s := range stmts {
		if s.Kind == ast.KindFunctionDeclaration {
			continue
		}
		body = append(body, c.lowerStmt(s, scope, "")...)
	}

	if len(hoistedStmts) == 0 {
		return body
	}
	return append(hoistedStmts, body...)
}

func (c *hirCompiler) ensureNestedFnLowered(h *pendingHoistedFn) *tsfgHirExpr {
	if h == nil {
		return nil
	}
	if h.lowered {
		return h.clExpr
	}
	if h.lowering {
		return nil
	}
	h.lowering = true
	prevScope := c.activeScope
	if h.preScope != nil {
		c.activeScope = h.preScope
	} else {
		c.activeScope = h.scope
	}
	clExpr := c.lowerClosureExpr(h.stmt, h.name, "", h.scope)
	c.activeScope = prevScope
	h.lowering = false
	h.lowered = true
	h.clExpr = clExpr
	h.bind.typ = clExpr.Type
	if h.bind.captured && h.bind.envSlot >= 0 && h.bind.envSlot < len(h.scope.fn.envSlots) {
		h.scope.fn.envSlots[h.bind.envSlot].Type = clExpr.Type
	}
	return clExpr
}

func (c *hirCompiler) lowerSingleClassBody(sf *ast.SourceFile, stmt *ast.Node, td *tsfgHirTypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	cd := stmt.AsClassDeclaration()
	if cd.Members == nil {
		return
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = c.classLitSubst[td.ID]
	defer func() { c.activeLitSubst = prevLit }()

	// Find constructor member (if explicitly declared)
	var explicitCtor *ast.Node
	for _, m := range cd.Members.Nodes {
		if m.Kind == ast.KindConstructor && m.Body() != nil {
			explicitCtor = m
			break
		}
	}

	// Lower constructor body:
	//   1) Evaluate parameter defaults & destructured parameter bindings
	//   2) If base class exists and no explicit super() in body, call base ctor
	//   3) Initialize parameter properties & instance field initializers in source order
	//   4) Lower explicit constructor statements (inserting field initializers right after super() when derived!)
	//   5) Return `this`
	if ctorFn := c.fnByID[td.ConstructorID]; ctorFn != nil && c.fnBuilds[ctorFn.ID] == nil {
		ctorClean := explicitCtor == nil || c.isNodeSyntaxClean(sf, explicitCtor)
		if !ctorClean {
			explicitCtor = nil
		}
		fb := c.newFnBuild(ctorFn, nil, sf, typeSubst, checkerSubst)
		if explicitCtor != nil && c.fnNeedsEnv[explicitCtor] {
			ctorFn.NeedsEnv = true
		}
		scope := newHirScope(nil, fb, false)
		thisB := scope.declare(nil, "this", td.ID, false)
		if explicitCtor != nil && c.thisCapturedFns[explicitCtor] {
			fb.ensureEnvSlot(nil, thisB)
			ctorFn.Params[0].Captured = true
			ctorFn.Params[0].EnvSlot = thisB.envSlot
		}

		var paramPrologue []tsfgHirStmt
		var paramProps []tsfgHirStmt
		if explicitCtor != nil {
			ctor := explicitCtor.AsConstructorDeclaration()
			ctorParams := runtimeParamNodes(ctor.Parameters)
			if len(ctorParams) > 0 {
				paramPrologue = c.bindFunctionParams(ctorParams, 1, ctorFn, scope, sf)
				for i, p := range ctorParams {
					pd := p.AsParameterDeclaration()
					if p.ModifierFlags()&(ast.ModifierFlagsPublic|ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected|ast.ModifierFlagsReadonly) != 0 && pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
						pname := pd.Name().Text()
						psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						pt := ctorFn.Params[i+1].Type
						captured := ctorFn.Params[i+1].Captured
						envSlot := ctorFn.Params[i+1].EnvSlot
						if b, _ := scope.lookup(psym, pname); b != nil {
							if b.typ != "" && b.typ != "unknown" {
								pt = b.typ
							}
							captured = b.captured
							envSlot = b.envSlot
						}
						if fIdx := findFieldIndex(td, pname); fIdx >= 0 {
							rhsExpr := &tsfgHirExpr{Kind: "local", Type: pt, Name: pname, Span: nodeHirSpan(sf, p)}
							if captured {
								rhsExpr = &tsfgHirExpr{Kind: "env_var", Type: pt, Name: pname, EnvDepth: 0, EnvSlot: envSlot, Span: nodeHirSpan(sf, p)}
							}
							paramProps = append(paramProps, tsfgHirStmt{
								Kind: "expr",
								Expr: &tsfgHirExpr{
									Kind:       "prop_set",
									Type:       pt,
									Op:         "=",
									Name:       pname,
									OwnerType:  td.ID,
									FieldIndex: fIdx,
									Receiver:   &tsfgHirExpr{Kind: "this", Type: td.ID, Span: nodeHirSpan(sf, p)},
									Right:      rhsExpr,
									Span:       nodeHirSpan(sf, p),
								},
								Span: nodeHirSpan(sf, p),
							})
						}
					}
				}
			}
		}

		// Collect own instance field initializers
		var fieldInits []tsfgHirStmt
		for _, m := range cd.Members.Nodes {
			if m.Kind != ast.KindPropertyDeclaration || hasStaticModifier(m) {
				continue
			}
			pd := m.AsPropertyDeclaration()
			if pd.Name() == nil || pd.Initializer == nil {
				continue
			}
			fname := classMemberKey(stmt, pd.Name().Text())
			fIdx := findFieldIndex(td, fname)
			if fIdx < 0 {
				continue
			}
			ft := td.Fields[fIdx].Type
			ctxTarget := ""
			if pd.Type != nil {
				ctxTarget = ft
			}
			initVal := c.lowerExpr(pd.Initializer, ctxTarget, scope)
			if pd.Type != nil {
				c.checkScalarCompat(ft, initVal.Type, sf, pd.Initializer)
			} else if initVal.Type != "" {
				td.Fields[fIdx].Type = initVal.Type
				ft = initVal.Type
			}
			td.Fields[fIdx].DefaultVal = initVal
			fieldInits = append(fieldInits, tsfgHirStmt{
				Kind: "expr",
				Expr: &tsfgHirExpr{
					Kind:       "prop_set",
					Type:       ft,
					Op:         "=",
					Name:       fname,
					OwnerType:  td.ID,
					FieldIndex: fIdx,
					Receiver:   &tsfgHirExpr{Kind: "this", Type: td.ID, Span: nodeHirSpan(sf, m)},
					Right:      initVal,
					Span:       nodeHirSpan(sf, m),
				},
				Span: nodeHirSpan(sf, m),
			})
		}

		var body []tsfgHirStmt
		body = append(body, paramPrologue...)
		if explicitCtor == nil {
			if td.BaseClass != "" {
				if baseTD := c.typeByID[td.BaseClass]; baseTD != nil && baseTD.ConstructorID != "" {
					fb.directCalls[baseTD.ConstructorID] = true
					superArgs := []*tsfgHirExpr{{Kind: "this", Type: td.ID, Span: td.Span}}
					for _, bp := range ctorFn.Params[1:] {
						scope.declare(nil, bp.Name, bp.Type, false)
						superArgs = append(superArgs, &tsfgHirExpr{Kind: "local", Type: bp.Type, Name: bp.Name, Span: td.Span})
					}
					body = append(body, tsfgHirStmt{
						Kind: "expr",
						Expr: &tsfgHirExpr{
							Kind:   "super_ctor",
							Type:   baseTD.ID,
							Target: baseTD.ConstructorID,
							Args:   superArgs,
							Span:   td.Span,
						},
						Span: td.Span,
					})
				}
			}
			body = append(body, fieldInits...)
		} else {
			ctorBody := explicitCtor.AsConstructorDeclaration().Body.AsBlock().Statements.Nodes
			if td.BaseClass == "" {
				body = append(body, paramProps...)
				body = append(body, fieldInits...)
				body = append(body, c.lowerBlockStmts(ctorBody, scope)...)
			} else {
				loweredBody := c.lowerBlockStmts(ctorBody, scope)
				cfgStmts := make([]tsfgHirStmt, 0, len(paramPrologue)+len(loweredBody))
				cfgStmts = append(cfgStmts, paramPrologue...)
				cfgStmts = append(cfgStmts, loweredBody...)
				c.validateDerivedCtorSuperCFG(cfgStmts, td, sf, explicitCtor)
				initSeq := make([]tsfgHirStmt, 0, len(paramProps)+len(fieldInits))
				initSeq = append(initSeq, paramProps...)
				initSeq = append(initSeq, fieldInits...)
				if len(initSeq) == 0 {
					body = append(body, loweredBody...)
				} else {
					initExprs := make([]*tsfgHirExpr, 0, len(initSeq))
					for _, ist := range initSeq {
						if ist.Expr != nil {
							initExprs = append(initExprs, ist.Expr)
						}
					}
					injectedCount := 0
					var injectExpr func(e *tsfgHirExpr) *tsfgHirExpr
					injectExpr = func(e *tsfgHirExpr) *tsfgHirExpr {
						if e == nil {
							return nil
						}
						if e.Kind == "closure" {
							return e
						}
						if e.Kind == "super_ctor" {
							for i, a := range e.Args {
								e.Args[i] = injectExpr(a)
							}
							injectedCount++
							seqArgs := make([]*tsfgHirExpr, 0, 1+len(initExprs))
							seqArgs = append(seqArgs, e)
							seqArgs = append(seqArgs, initExprs...)
							return &tsfgHirExpr{Kind: "seq", Type: e.Type, Args: seqArgs, Span: e.Span}
						}
						e.Receiver = injectExpr(e.Receiver)
						e.Left = injectExpr(e.Left)
						e.Right = injectExpr(e.Right)
						e.Cond = injectExpr(e.Cond)
						e.Then = injectExpr(e.Then)
						e.Else = injectExpr(e.Else)
						for i, a := range e.Args {
							e.Args[i] = injectExpr(a)
						}
						for i := range e.Props {
							e.Props[i].Value = injectExpr(e.Props[i].Value)
						}
						return e
					}
					var injectList func(stmts []tsfgHirStmt) []tsfgHirStmt
					injectList = func(stmts []tsfgHirStmt) []tsfgHirStmt {
						out := make([]tsfgHirStmt, 0, len(stmts)+len(initSeq))
						for _, st := range stmts {
							switch st.Kind {
							case "block", "labeled":
								st.Body = injectList(st.Body)
								out = append(out, st)
							case "if":
								st.Cond = injectExpr(st.Cond)
								st.Then = injectList(st.Then)
								st.Else = injectList(st.Else)
								out = append(out, st)
							case "while", "do_while":
								st.Cond = injectExpr(st.Cond)
								st.Body = injectList(st.Body)
								out = append(out, st)
							case "for":
								if st.Init != nil {
									inits := injectList([]tsfgHirStmt{*st.Init})
									if len(inits) == 1 {
										st.Init = &inits[0]
									} else if len(inits) > 1 {
										var seqExprs []*tsfgHirExpr
										for _, ins := range inits {
											if ins.Expr != nil {
												seqExprs = append(seqExprs, ins.Expr)
											}
										}
										st.Init = &tsfgHirStmt{Kind: "expr", Expr: &tsfgHirExpr{Kind: "seq", Type: "void", Args: seqExprs, Span: st.Init.Span}, Span: st.Init.Span}
									}
								}
								st.Cond = injectExpr(st.Cond)
								st.Update = injectExpr(st.Update)
								st.Body = injectList(st.Body)
								out = append(out, st)
							case "for_of", "ecs_for_query":
								st.Expr = injectExpr(st.Expr)
								st.Body = injectList(st.Body)
								out = append(out, st)
							case "switch":
								st.Expr = injectExpr(st.Expr)
								for i := range st.Cases {
									st.Cases[i].Test = injectExpr(st.Cases[i].Test)
									st.Cases[i].Body = injectList(st.Cases[i].Body)
								}
								out = append(out, st)
							case "try":
								st.Body = injectList(st.Body)
								st.CatchBody = injectList(st.CatchBody)
								st.Finally = injectList(st.Finally)
								out = append(out, st)
							case "expr":
								if st.Expr != nil && st.Expr.Kind == "super_ctor" {
									for i, a := range st.Expr.Args {
										st.Expr.Args[i] = injectExpr(a)
									}
									out = append(out, st)
									out = append(out, initSeq...)
									injectedCount++
								} else {
									st.Expr = injectExpr(st.Expr)
									out = append(out, st)
								}
							default:
								st.Expr = injectExpr(st.Expr)
								out = append(out, st)
							}
						}
						return out
					}
					rewritten := injectList(loweredBody)
					if injectedCount == 0 {
						body = append(body, initSeq...)
					}
					body = append(body, rewritten...)
				}
			}
		}
		body = append(body, tsfgHirStmt{
			Kind: "return",
			Expr: &tsfgHirExpr{Kind: "this", Type: td.ID, Span: td.Span},
			Span: td.Span,
		})
		ctorFn.Body = body
		c.finishFnBuild(fb)
	}

	// Lower concrete methods, getters, setters, static methods
	for _, m := range cd.Members.Nodes {
		switch m.Kind {
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			if m.Body() == nil || m.Name() == nil {
				continue
			}
			if m.Kind == ast.KindMethodDeclaration && m.AsMethodDeclaration().TypeParameters != nil && len(m.AsMethodDeclaration().TypeParameters.Nodes) > 0 {
				continue
			}
			mname, ok := safePropNameText(m.Name())
			if !ok {
				continue
			}
			mname = classMemberKey(stmt, mname)
			isStatic := hasStaticModifier(m)
			prefix := "method"
			if m.Kind == ast.KindGetAccessor {
				if isStatic {
					prefix = "static_get"
				} else {
					prefix = "get"
				}
			} else if m.Kind == ast.KindSetAccessor {
				if isStatic {
					prefix = "static_set"
				} else {
					prefix = "set"
				}
			} else if isStatic {
				prefix = "static"
			}
			fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), td.Name, mname)
			hf := c.fnByID[fnID]
			if hf == nil || c.fnBuilds[fnID] != nil {
				continue
			}
			c.lowerMethodBody(sf, m, hf, typeSubst, checkerSubst)
		}
	}
}

func stmtContainsSuperCall(st *ast.Node) bool {
	if st == nil {
		return false
	}
	found := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil || found {
			return false
		}
		if n.Kind == ast.KindCallExpression && n.AsCallExpression().Expression != nil && n.AsCallExpression().Expression.Kind == ast.KindSuperKeyword {
			found = true
			return true
		}
		n.ForEachChild(walk)
		return false
	}
	walk(st)
	return found
}

func (c *hirCompiler) lowerMethodBody(sf *ast.SourceFile, member *ast.Node, hf *tsfgHirFunction, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.fnBuilds[hf.ID] != nil || !c.isNodeSyntaxClean(sf, member) {
		return
	}
	c.loweringFn[hf.ID] = true
	defer delete(c.loweringFn, hf.ID)
	prevLit := c.activeLitSubst
	if fls := c.fnLitSubst[hf.ID]; len(fls) > 0 {
		c.activeLitSubst = fls
	} else if hf.OwnerClass != "" {
		c.activeLitSubst = c.classLitSubst[hf.OwnerClass]
	}
	defer func() { c.activeLitSubst = prevLit }()

	fb := c.newFnBuild(hf, nil, sf, typeSubst, checkerSubst)
	if c.fnNeedsEnv[member] {
		hf.NeedsEnv = true
	}
	if member.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
		fb.effects["await"] = true
	}
	scope := newHirScope(nil, fb, false)
	paramOffset := 0
	if hf.Kind != "static_method" && hf.Kind != "static_getter" && hf.Kind != "static_setter" {
		thisB := scope.declare(nil, "this", hf.OwnerClass, false)
		if c.thisCapturedFns[member] && len(hf.Params) > 0 {
			fb.ensureEnvSlot(nil, thisB)
			hf.Params[0].Captured = true
			hf.Params[0].EnvSlot = thisB.envSlot
		}
		paramOffset = 1
	}
	var params []*ast.Node
	switch member.Kind {
	case ast.KindMethodDeclaration:
		params = runtimeParamNodes(member.AsMethodDeclaration().Parameters)
	case ast.KindSetAccessor:
		params = runtimeParamNodes(member.AsSetAccessorDeclaration().Parameters)
	}
	hf.Body = append(hf.Body, c.bindFunctionParams(params, paramOffset, hf, scope, sf)...)
	preRet := c.preInferredRet[hf.ID]
	if hf.ReturnType == "" && preRet == "" && !c.widenedPreInfer[hf.ID] && member.Body() != nil && member.Body().Kind == ast.KindBlock {
		preRet = c.preInferBodyReturnType(member.Body(), scope)
		if preRet != "" {
			c.preInferredRet[hf.ID] = preRet
		}
	}
	if member.Body() != nil && member.Body().Kind == ast.KindBlock {
		hf.Body = append(hf.Body, c.lowerBlockStmts(member.Body().AsBlock().Statements.Nodes, scope)...)
	}
	if hf.ReturnType == "" {
		c.unannotatedFnIDs[hf.ID] = true
		if c.widenedPreInfer[hf.ID] {
			hf.ReturnType = "unknown"
		} else {
			hf.ReturnType = inferReturnTypeFromBody(hf.Body)
			if preRet != "" && hf.ReturnType != preRet && isOversizedInferredReturn(hf.ReturnType) {
				hf.ReturnType = "unknown"
				c.widenedPreInfer[hf.ID] = true
			} else {
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, preRet, hf.ReturnType, sf, member)
				if hf.ReturnType != preRet {
					c.propagateReturnTypeToSCCPeers(hf.ID, preRet, hf.ReturnType, map[string]bool{hf.ID: true})
				}
			}
		}
	}
	c.finishFnBuild(fb)
}

func (c *hirCompiler) propagateReturnTypeToSCCPeers(calleeID, prevType, finalType string, visited map[string]bool) {
	if finalType == "" || finalType == "unknown" || prevType == finalType || c.widenedPreInfer[calleeID] || (prevType != "" && isOversizedInferredReturn(finalType)) {
		return
	}
	c.preInferredRet[calleeID] = finalType
	for _, other := range c.functions {
		if other == nil || other.ID == calleeID || visited[other.ID] || c.widenedPreInfer[other.ID] {
			continue
		}
		fb := c.fnBuilds[other.ID]
		if fb == nil || !fb.directCalls[calleeID] {
			continue
		}
		var fnNode *ast.Node
		if d := c.fnDeclByID[other.ID]; d != nil {
			fnNode = d
		} else if d := c.methodDeclByID[other.ID]; d != nil {
			fnNode = d
		} else if fb.file != nil {
			fnNode = fb.file.AsNode()
		}
		c.backpatchAndValidateSelfCalls(other.Body, calleeID, prevType, finalType, fb.file, fnNode)
		if c.unannotatedFnIDs[other.ID] {
			oldRet := other.ReturnType
			newRet := inferReturnTypeFromBody(other.Body)
			if isOversizedInferredReturn(newRet) {
				other.ReturnType = "unknown"
				c.widenedPreInfer[other.ID] = true
				continue
			}
			if newRet != "" && newRet != "unknown" && newRet != oldRet {
				other.ReturnType = newRet
				visited[other.ID] = true
				c.propagateReturnTypeToSCCPeers(other.ID, oldRet, newRet, visited)
			}
		}
	}
}

func (c *hirCompiler) lowerFunctionBody(sf *ast.SourceFile, stmt *ast.Node, hf *tsfgHirFunction, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.fnBuilds[hf.ID] != nil || !c.isNodeSyntaxClean(sf, stmt) {
		return
	}
	c.loweringFn[hf.ID] = true
	defer delete(c.loweringFn, hf.ID)
	prevLit := c.activeLitSubst
	if fls := c.fnLitSubst[hf.ID]; len(fls) > 0 {
		c.activeLitSubst = fls
	}
	defer func() { c.activeLitSubst = prevLit }()

	fd := stmt.AsFunctionDeclaration()
	fb := c.newFnBuild(hf, nil, sf, typeSubst, checkerSubst)
	if c.fnNeedsEnv[stmt] {
		hf.NeedsEnv = true
	}
	if stmt.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
		fb.effects["await"] = true
	}
	scope := newHirScope(nil, fb, false)
	if fd.Parameters != nil {
		hf.Body = append(hf.Body, c.bindFunctionParams(fd.Parameters.Nodes, 0, hf, scope, sf)...)
	}
	preRet := c.preInferredRet[hf.ID]
	if hf.ReturnType == "" && preRet == "" && !c.widenedPreInfer[hf.ID] && fd.Body != nil && fd.Body.Kind == ast.KindBlock {
		preRet = c.preInferBodyReturnType(fd.Body, scope)
		if preRet != "" {
			c.preInferredRet[hf.ID] = preRet
		}
	}
	if fd.Body != nil && fd.Body.Kind == ast.KindBlock {
		hf.Body = append(hf.Body, c.lowerBlockStmts(fd.Body.AsBlock().Statements.Nodes, scope)...)
	}
	if hf.ReturnType == "" {
		c.unannotatedFnIDs[hf.ID] = true
		if c.widenedPreInfer[hf.ID] {
			hf.ReturnType = "unknown"
		} else {
			hf.ReturnType = inferReturnTypeFromBody(hf.Body)
			if preRet != "" && hf.ReturnType != preRet && isOversizedInferredReturn(hf.ReturnType) {
				hf.ReturnType = "unknown"
				c.widenedPreInfer[hf.ID] = true
			} else {
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, preRet, hf.ReturnType, sf, stmt)
				if hf.ReturnType != preRet {
					c.propagateReturnTypeToSCCPeers(hf.ID, preRet, hf.ReturnType, map[string]bool{hf.ID: true})
				}
			}
		}
	}
	c.finishFnBuild(fb)
}

func (c *hirCompiler) lowerModuleFunctionsAndInit(sf *ast.SourceFile) {
	mod := c.moduleByPth[sf.FileName()]
	initFn := &tsfgHirFunction{
		ID:         mod.InitFnID,
		Name:       "$moduleInit",
		Kind:       "module_init",
		ModulePath: sf.FileName(),
		ReturnType: "void",
		Span:       nodeHirSpan(sf, sf.AsNode()),
	}
	c.fnByID[initFn.ID] = initFn
	c.functions = append(c.functions, initFn)
	initFb := c.newFnBuild(initFn, nil, sf, nil, nil)
	if c.fnNeedsEnv[sf.AsNode()] {
		initFn.NeedsEnv = true
	}
	initScope := newHirScope(nil, initFb, false)

	c.lowerModuleStatements(sf, sf.Statements.Nodes, mod, initFn, initScope, "")

	// Populate module export table from official TypeScript symbol exports (handles `export { x } from './m'`, `export * from './m'`, `export default`, etc.)
	defaultExportedIDs := map[string]bool{}
	if sfSym := sf.AsNode().Symbol(); sfSym != nil {
		for _, expSym := range c.check.GetExportsOfModule(sfSym) {
			resolved := c.resolveSymbol(expSym)
			if hf, ok := c.fnBySym[resolved]; ok {
				mod.Exports[expSym.Name] = hf.ID
				if expSym.Name == "default" {
					defaultExportedIDs[hf.ID] = true
				}
			} else if g, ok := c.globalDecls[resolved]; ok {
				mod.Exports[expSym.Name] = g.ID
				if expSym.Name == "default" {
					defaultExportedIDs[g.ID] = true
				}
			} else if td, ok := c.typeBySym[resolved]; ok {
				mod.Exports[expSym.Name] = td.ID
				if expSym.Name == "default" {
					defaultExportedIDs[td.ID] = true
				}
			}
		}
	}
	// Also record anonymous default function/class exports and non-default exported functions.
	for _, st := range sf.Statements.Nodes {
		if hf := c.anonFnByNode[st]; hf != nil {
			mod.Exports["default"] = hf.ID
			defaultExportedIDs[hf.ID] = true
		}
		if td := c.anonClassByNode[st]; td != nil {
			mod.Exports["default"] = td.ID
			defaultExportedIDs[td.ID] = true
		}
	}
	for _, hf := range c.functions {
		if hf.ModulePath == sf.FileName() && hf.Exported && !defaultExportedIDs[hf.ID] {
			if _, ok := mod.Exports[hf.Name]; !ok {
				mod.Exports[hf.Name] = hf.ID
			}
		}
	}

	c.finishFnBuild(initFb)
}

func (c *hirCompiler) lowerModuleStatements(sf *ast.SourceFile, stmts []*ast.Node, mod *tsfgHirModule, initFn *tsfgHirFunction, initScope *hirScope, nsPrefix string) {
	for _, stmt := range stmts {
		if !c.isNodeSyntaxClean(sf, stmt) && stmt.Kind != ast.KindModuleDeclaration && stmt.Kind != ast.KindClassDeclaration {
			continue
		}
		switch stmt.Kind {
		case ast.KindEmptyStatement, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
			continue
		case ast.KindEnumDeclaration:
			if isAmbientNode(stmt) {
				continue
			}
			ed := stmt.AsEnumDeclaration()
			if ed.Members != nil {
				for _, m := range ed.Members.Nodes {
					if m.Kind != ast.KindEnumMember {
						continue
					}
					em := m.AsEnumMember()
					if em.Initializer == nil || em.Name() == nil || c.check.GetConstantValue(m) != nil {
						continue
					}
					mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(em.Name()))
					g, ok := c.globalDecls[mSym]
					if !ok || g == nil {
						continue
					}
					val := c.lowerExpr(em.Initializer, "", initScope)
					if val.Type != "" && val.Type != "unknown" {
						g.Type = val.Type
					}
					g.InitExpr = val
					mod.GlobalIDs = append(mod.GlobalIDs, g.ID)
					initFn.Body = append(initFn.Body, tsfgHirStmt{
						Kind: "expr",
						Expr: &tsfgHirExpr{
							Kind: "assign", Type: g.Type, Op: "=",
							Left:  &tsfgHirExpr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: nodeHirSpan(sf, m)},
							Right: val,
							Span:  nodeHirSpan(sf, m),
						},
						Span: nodeHirSpan(sf, m),
					})
				}
			}
		case ast.KindImportDeclaration:
			imp := stmt.AsImportDeclaration()
			if imp.ModuleSpecifier != nil && imp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if targetPath := c.resolveImportPath(sf.FileName(), imp.ModuleSpecifier.Text()); targetPath != "" {
					if !slices.Contains(mod.Imports, targetPath) {
						mod.Imports = append(mod.Imports, targetPath)
					}
				}
			}
		case ast.KindExportDeclaration:
			exp := stmt.AsExportDeclaration()
			if exp.ModuleSpecifier != nil && exp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if targetPath := c.resolveImportPath(sf.FileName(), exp.ModuleSpecifier.Text()); targetPath != "" {
					if !slices.Contains(mod.Imports, targetPath) {
						mod.Imports = append(mod.Imports, targetPath)
					}
				}
			}
		case ast.KindExportAssignment:
			// `export default <expr>` -> reuse pre-indexed global so importers in earlier files resolve cleanly!
			ea := stmt.AsExportAssignment()
			if ea.Expression != nil {
				g := c.exportAssignByNode[stmt]
				val := c.lowerExpr(ea.Expression, "", initScope)
				if g == nil {
					gID := fmt.Sprintf("global:%s:default", sf.FileName())
					g = &tsfgHirGlobal{
						ID:         gID,
						Name:       "default",
						ModulePath: sf.FileName(),
						SlotIndex:  len(c.globals),
						Type:       val.Type,
						Mutable:    false,
						Exported:   true,
						Span:       nodeHirSpan(sf, stmt),
					}
					c.globalByID[gID] = g
					if eaSym := c.resolveSymbol(stmt.Symbol()); eaSym != nil {
						c.globalDecls[eaSym] = g
					}
					c.globals = append(c.globals, g)
				}
				if val.Type != "" && val.Type != "unknown" {
					g.Type = val.Type
				}
				g.InitExpr = val
				mod.GlobalIDs = append(mod.GlobalIDs, g.ID)
				mod.Exports["default"] = g.ID
				initFn.Body = append(initFn.Body, tsfgHirStmt{
					Kind: "expr",
					Expr: &tsfgHirExpr{
						Kind:  "assign",
						Type:  g.Type,
						Op:    "=",
						Left:  &tsfgHirExpr{Kind: "global", Type: g.Type, Name: "default", Target: g.ID, Span: nodeHirSpan(sf, stmt)},
						Right: val,
						Span:  nodeHirSpan(sf, stmt),
					},
					Span: nodeHirSpan(sf, stmt),
				})
			}
		case ast.KindModuleDeclaration:
			if isAmbientNode(stmt) {
				continue
			}
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.lowerModuleStatements(sf, bodyStmts, mod, initFn, initScope, sub)
			}
		case ast.KindClassDeclaration:
			if isAmbientNode(stmt) {
				continue
			}
			// Initialize static fields & static {} blocks (for BOTH concrete AND generic classes!) inside `$moduleInit` in source order!
			cd := stmt.AsClassDeclaration()
			var className string
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if cd.Name() != nil {
					className = cd.Name().Text()
				} else if hasDefaultModifier(stmt) {
					className = "default"
				}
				if nsPrefix != "" && className != "" {
					className = nsPrefix + "." + className
				}
			} else {
				var td *tsfgHirTypeDecl
				if cd.Name() != nil {
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
					td = c.typeBySym[sym]
				} else {
					td = c.anonClassByNode[stmt]
				}
				if td != nil {
					className = td.Name
				}
			}
			if className == "" || cd.Members == nil {
				continue
			}
			for _, m := range cd.Members.Nodes {
				if m.Kind == ast.KindPropertyDeclaration && hasStaticModifier(m) {
					pd := m.AsPropertyDeclaration()
					pname, ok := safePropNameText(pd.Name())
					if !ok {
						continue
					}
					pname = classMemberKey(stmt, pname)
					gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), className, pname)
					g := c.globalByID[gID]
					if g == nil {
						continue
					}
					gType := c.ensureGlobalType(g)
					mod.GlobalIDs = append(mod.GlobalIDs, gID)
					if pd.Initializer == nil {
						continue
					}
					val := c.lowerExpr(pd.Initializer, gType, initScope)
					c.checkScalarCompat(gType, val.Type, sf, pd.Initializer)
					g.InitExpr = val
					initFn.Body = append(initFn.Body, tsfgHirStmt{
						Kind: "expr",
						Expr: &tsfgHirExpr{
							Kind:  "assign",
							Type:  gType,
							Op:    "=",
							Left:  &tsfgHirExpr{Kind: "global", Type: gType, Name: g.Name, Target: gID, Span: nodeHirSpan(sf, m)},
							Right: val,
							Span:  nodeHirSpan(sf, m),
						},
						Span: nodeHirSpan(sf, m),
					})
				} else if m.Kind == ast.KindClassStaticBlockDeclaration {
					// Execute ES2022 `static { ... }` blocks inside `$moduleInit` in source order!
					sb := m.AsClassStaticBlockDeclaration()
					if sb.Body != nil && sb.Body.Kind == ast.KindBlock {
						blkScope := newHirScope(initScope, initScope.fn, false)
						initFn.Body = append(initFn.Body, c.lowerBlockStmts(sb.Body.AsBlock().Statements.Nodes, blkScope)...)
					}
				}
			}
		case ast.KindFunctionDeclaration:
			fd := stmt.AsFunctionDeclaration()
			if fd.Body == nil || (fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0) {
				continue
			}
			var hf *tsfgHirFunction
			if fd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				hf = c.fnBySym[sym]
			} else {
				hf = c.anonFnByNode[stmt]
			}
			if hf == nil {
				continue
			}
			c.lowerFunctionBody(sf, stmt, hf, nil, nil)
		case ast.KindVariableStatement:
			if isAmbientNode(stmt) {
				continue
			}
			vs := stmt.AsVariableStatement()
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				if vd.Name().Kind == ast.KindIdentifier {
					if vs.DeclarationList.Flags&ast.NodeFlagsConst != 0 && vd.Initializer != nil && c.resolveStaticClassAliasSym(vd.Initializer, 0) != nil {
						continue
					}
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
					g := c.globalDecls[sym]
					if g == nil {
						continue
					}
					mod.GlobalIDs = append(mod.GlobalIDs, g.ID)
					if vd.Initializer != nil {
						ctxTarget := ""
						if vd.Type != nil {
							ctxTarget = g.Type
						}
						val := c.lowerExpr(vd.Initializer, ctxTarget, initScope)
						if vd.Type != nil {
							c.checkScalarCompat(g.Type, val.Type, sf, vd.Initializer)
						} else if val.Type != "" {
							g.Type = val.Type
						}
						g.InitExpr = val
						initFn.Body = append(initFn.Body, tsfgHirStmt{
							Kind: "expr",
							Expr: &tsfgHirExpr{
								Kind:  "assign",
								Type:  g.Type,
								Op:    "=",
								Left:  &tsfgHirExpr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: nodeHirSpan(sf, d)},
								Right: val,
								Span:  nodeHirSpan(sf, d),
							},
							Span: nodeHirSpan(sf, d),
						})
					}
				} else {
					// Top-level destructuring -> lower into `$moduleInit` assigning directly to registered module globals!
					declType := ""
					if vd.Type != nil {
						declType = c.resolveTypeNode(vd.Type, nil, 0)
					}
					var initExpr *tsfgHirExpr
					sp := nodeHirSpan(sf, d)
					if vd.Initializer != nil {
						initExpr = c.lowerExpr(vd.Initializer, declType, initScope)
						if declType != "" {
							c.checkScalarCompat(declType, initExpr.Type, sf, vd.Initializer)
						}
					} else {
						initExpr = &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp}
					}
					srcType := initExpr.Type
					if declType != "" {
						srcType = declType
					}
					tmpName := initScope.fn.freshTemp("destr")
					initScope.declare(nil, tmpName, srcType, false)
					initFn.Body = append(initFn.Body, tsfgHirStmt{Kind: "var", Name: tmpName, Type: srcType, Expr: initExpr, Span: sp})
					tmpRef := &tsfgHirExpr{Kind: "local", Type: srcType, Name: tmpName, Span: sp}
					initFn.Body = append(initFn.Body, c.lowerDestructuringCore(vd.Name(), tmpRef, srcType, vs.DeclarationList.Flags&ast.NodeFlagsConst == 0, initScope, sf, mod)...)
				}
			}
		default:
			// Top-level executable statement -> lower directly into `$moduleInit` (never dropped!)
			initFn.Body = append(initFn.Body, c.lowerStmt(stmt, initScope, "")...)
		}
	}
}

func (c *hirCompiler) resolveImportPath(fromPath, spec string) string {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return ""
	}
	dir := path.Dir(fromPath)
	base := path.Clean(path.Join(dir, spec))
	candidates := []string{base, base + ".ts", base + "/index.ts"}
	for _, cand := range candidates {
		if sf := lookupFileMap(c.fileByPath, cand); sf != nil {
			return sf.FileName()
		}
	}
	return ""
}

func (c *hirCompiler) lowerStmt(stmt *ast.Node, scope *hirScope, label string) []tsfgHirStmt {
	if stmt == nil {
		return nil
	}
	prevScope := c.activeScope
	c.activeScope = scope
	defer func() { c.activeScope = prevScope }()
	fb := scope.fn
	sf := fb.file
	sp := nodeHirSpan(sf, stmt)

	switch stmt.Kind {
	case ast.KindEmptyStatement, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return nil
	case ast.KindBlock:
		child := newHirScope(scope, fb, false)
		out := c.lowerBlockStmts(stmt.AsBlock().Statements.Nodes, child)
		return []tsfgHirStmt{{Kind: "block", Body: out, Span: sp}}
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
		return []tsfgHirStmt{{Kind: "labeled", Label: lbl, Body: inner, Span: sp}}
	case ast.KindVariableStatement:
		return c.lowerVarDeclList(stmt.AsVariableStatement().DeclarationList, scope)
	case ast.KindExpressionStatement:
		ex := c.lowerExpr(stmt.AsExpressionStatement().Expression, "", scope)
		return []tsfgHirStmt{{Kind: "expr", Expr: ex, Span: sp}}
	case ast.KindReturnStatement:
		rs := stmt.AsReturnStatement()
		if fb.fn.Kind == "constructor" {
			if rs.Expression != nil {
				c.addError("r01-unsupported-ctor-return", "r01-classes", "types",
					"explicit value return in a class constructor is forbidden in tsfg; constructors always initialize and return 'this'", sf, rs.Expression)
				return nil
			}
			return []tsfgHirStmt{{Kind: "return", Expr: &tsfgHirExpr{Kind: "this", Type: fb.ownerClass, Span: sp}, Span: sp}}
		}
		var ex *tsfgHirExpr
		if rs.Expression != nil {
			expected := fb.fn.ReturnType
			if expected == "void" {
				expected = ""
			}
			if fb.effects["await"] {
				if inner, ok := parseGenericTypeArg(expected, "Promise"); ok {
					expected = inner
				}
			}
			ex = c.lowerExpr(rs.Expression, expected, scope)
			c.checkScalarCompat(expected, ex.Type, sf, rs.Expression)
		}
		return []tsfgHirStmt{{Kind: "return", Expr: ex, Span: sp}}
	case ast.KindIfStatement:
		ifs := stmt.AsIfStatement()
		cond := c.lowerExpr(ifs.Expression, "bool", scope)
		thenStmts := c.lowerStmt(ifs.ThenStatement, newHirScope(scope, fb, false), "")
		var elseStmts []tsfgHirStmt
		if ifs.ElseStatement != nil {
			elseStmts = c.lowerStmt(ifs.ElseStatement, newHirScope(scope, fb, false), "")
		}
		return []tsfgHirStmt{{Kind: "if", Cond: cond, Then: thenStmts, Else: elseStmts, Span: sp}}
	case ast.KindWhileStatement:
		ws := stmt.AsWhileStatement()
		cond := c.lowerExpr(ws.Expression, "bool", scope)
		loopScope := newHirScope(scope, fb, true)
		body := c.lowerStmt(ws.Statement, loopScope, "")
		return []tsfgHirStmt{{Kind: "while", Label: label, Cond: cond, Body: body, FreshEnv: loopScope.loopEnv, Span: sp}}
	case ast.KindDoStatement:
		ds := stmt.AsDoStatement()
		loopScope := newHirScope(scope, fb, true)
		body := c.lowerStmt(ds.Statement, loopScope, "")
		cond := c.lowerExpr(ds.Expression, "bool", scope)
		return []tsfgHirStmt{{Kind: "do_while", Label: label, Cond: cond, Body: body, FreshEnv: loopScope.loopEnv, Span: sp}}
	case ast.KindForStatement:
		fs := stmt.AsForStatement()
		loopScope := newHirScope(scope, fb, true)
		var initStmt *tsfgHirStmt
		if fs.Initializer != nil {
			if fs.Initializer.Kind == ast.KindVariableDeclarationList {
				decls := c.lowerVarDeclList(fs.Initializer, loopScope)
				if len(decls) == 1 {
					initStmt = &decls[0]
				} else if len(decls) > 1 {
					initStmt = &tsfgHirStmt{Kind: "block", Body: decls, Span: nodeHirSpan(sf, fs.Initializer)}
				}
			} else {
				ex := c.lowerExpr(fs.Initializer, "", loopScope)
				initStmt = &tsfgHirStmt{Kind: "expr", Expr: ex, Span: nodeHirSpan(sf, fs.Initializer)}
			}
		}
		var cond *tsfgHirExpr
		if fs.Condition != nil {
			cond = c.lowerExpr(fs.Condition, "bool", loopScope)
		}
		var update *tsfgHirExpr
		if fs.Incrementor != nil {
			update = c.lowerExpr(fs.Incrementor, "", loopScope)
		}
		body := c.lowerStmt(fs.Statement, loopScope, "")
		return []tsfgHirStmt{{
			Kind: "for", Label: label, Init: initStmt, Cond: cond, Update: update, Body: body,
			FreshEnv: loopScope.loopEnv || c.loopFreshEnvs[stmt], Span: sp,
		}}
	case ast.KindForOfStatement:
		fo := stmt.AsForInOrOfStatement()
		loopScope := newHirScope(scope, fb, true)
		iterExpr := c.lowerExpr(fo.Expression, "", scope)

		// Detect `@system` ECS Query loop: `for (const [p, v] of q)` (including local query aliases `const q2 = q`)
		_, isQueryIter := parseGenericTypeArg(removeNullishUnion(iterExpr.Type), "Query")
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
			body := c.lowerStmt(fo.Statement, loopScope, "")
			return []tsfgHirStmt{{
				Kind: "ecs_for_query", Label: label, Expr: iterExpr,
				IterVars: iterVars, IterTypes: iterTypes, Body: body, Span: sp,
			}}
		}

		// Standard `for (const x of arr)` / `for (const [a, b] of tuples)` / `for (const x of tup)` / `for (const x of arrUnion)`
		elemType := "unknown"
		if se := spreadElemTypes(iterExpr.Type); len(se) > 0 {
			elemType = canonicalUnion(se)
		} else if removeNullishUnion(iterExpr.Type) == "string" {
			elemType = "string"
		}
		varName := fb.freshTemp("iter")
		var iterBind *hirLocalBinding
		var extraPrologue []tsfgHirStmt
		if fo.Initializer != nil && fo.Initializer.Kind == ast.KindVariableDeclarationList {
			decls := fo.Initializer.AsVariableDeclarationList().Declarations.Nodes
			if len(decls) == 1 {
				vd := decls[0].AsVariableDeclaration()
				if vd.Name().Kind == ast.KindIdentifier {
					varName = vd.Name().Text()
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
					iterBind = c.declareBinding(loopScope, sym, varName, elemType, fo.Initializer.Flags&ast.NodeFlagsConst == 0)
				} else {
					tmpExpr := &tsfgHirExpr{Kind: "local", Type: elemType, Name: varName, Span: sp}
					extraPrologue = c.lowerDestructuring(vd.Name(), tmpExpr, elemType, fo.Initializer.Flags&ast.NodeFlagsConst == 0, loopScope, sf)
				}
			}
		} else if fo.Initializer != nil {
			// Assignment target `for (x of xs)` / `for (h.val of xs)` / `for (obj.x of xs)`!
			tmpExpr := &tsfgHirExpr{Kind: "local", Type: elemType, Name: varName, Span: sp}
			lhsAst := fo.Initializer
			for lhsAst != nil && lhsAst.Kind == ast.KindParenthesizedExpression {
				lhsAst = lhsAst.AsParenthesizedExpression().Expression
			}
			handledSetter := false
			if lhsAst != nil && (lhsAst.Kind == ast.KindArrayLiteralExpression || lhsAst.Kind == ast.KindObjectLiteralExpression) {
				destrSteps := c.lowerDestructuringAssignFromExpr(lhsAst, tmpExpr, elemType, scope, sp)
				for _, step := range destrSteps {
					extraPrologue = append(extraPrologue, tsfgHirStmt{Kind: "expr", Expr: step, Span: sp})
				}
				handledSetter = true
			} else if lhsAst != nil && lhsAst.Kind == ast.KindPropertyAccessExpression {
				pa := lhsAst.AsPropertyAccessExpression()
				prop := c.propAccessMemberName(pa.Name())
				if pa.Expression.Kind == ast.KindSuperKeyword {
					if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
						if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
							var recvExpr *tsfgHirExpr
							if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
								recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
							} else {
								recvExpr = &tsfgHirExpr{Kind: "this", Type: fb.ownerClass, Span: sp}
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
								extraPrologue = append(extraPrologue, tsfgHirStmt{
									Kind: "expr",
									Expr: &tsfgHirExpr{
										Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID,
										OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*tsfgHirExpr{tmpExpr}, Span: sp,
									},
									Span: sp,
								})
								handledSetter = true
							} else {
								fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
								c.checkScalarCompat(fType, elemType, sf, fo.Initializer)
								extraPrologue = append(extraPrologue, tsfgHirStmt{
									Kind: "expr",
									Expr: &tsfgHirExpr{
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
							extraPrologue = append(extraPrologue, tsfgHirStmt{
								Kind: "expr",
								Expr: &tsfgHirExpr{
									Kind: "call", Type: "void", Name: prop, Target: setterID,
									Args: []*tsfgHirExpr{tmpExpr}, Span: sp,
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
									setterCall := &tsfgHirExpr{
										Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
										OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recv,
										Args: []*tsfgHirExpr{tmpExpr}, Span: sp,
									}
									extraPrologue = append(extraPrologue, tsfgHirStmt{Kind: "expr", Expr: setterCall, Span: sp})
									handledSetter = true
								}
							} else if unionParts := splitUnionTopLevel(removeNullishUnion(recvType)); len(unionParts) > 1 {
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
								var writeExpr *tsfgHirExpr
								if allSetters {
									writeExpr = &tsfgHirExpr{
										Kind: "method_call", Type: "void", Name: prop, OwnerType: recvType,
										Receiver: recv, Args: []*tsfgHirExpr{tmpExpr}, Span: sp,
									}
								} else {
									fType, _ := c.resolveMemberField(recvType, prop)
									writeExpr = &tsfgHirExpr{
										Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
										FieldIndex: -1, Receiver: recv, Right: tmpExpr, Span: sp,
									}
								}
								extraPrologue = append(extraPrologue, tsfgHirStmt{Kind: "expr", Expr: writeExpr, Span: sp})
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
				var assignExpr *tsfgHirExpr
				if lhs.Kind == "prop_get" {
					assignExpr = &tsfgHirExpr{
						Kind: "prop_set", Type: lhs.Type, Op: "=", Name: lhs.Name, OwnerType: lhs.OwnerType,
						FieldIndex: lhs.FieldIndex, Receiver: lhs.Receiver, Right: tmpExpr, Span: sp,
					}
				} else if lhs.Kind == "elem_get" {
					assignExpr = &tsfgHirExpr{
						Kind: "elem_set", Type: lhs.Type, Op: "=", Receiver: lhs.Receiver,
						Args: append(lhs.Args, tmpExpr), Span: sp,
					}
				} else {
					assignExpr = &tsfgHirExpr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: tmpExpr, Span: sp}
				}
				extraPrologue = append(extraPrologue, tsfgHirStmt{Kind: "expr", Expr: assignExpr, Span: sp})
			}
		}
		body := append(extraPrologue, c.lowerStmt(fo.Statement, loopScope, "")...)
		iterCaptured := false
		iterEnvSlot := -1
		if iterBind != nil {
			iterCaptured = iterBind.captured
			iterEnvSlot = iterBind.envSlot
		}
		return []tsfgHirStmt{{
			Kind: "for_of", Label: label, Name: varName, Type: elemType, Expr: iterExpr,
			Captured: iterCaptured, EnvSlot: iterEnvSlot,
			Body: body, FreshEnv: loopScope.loopEnv || c.loopFreshEnvs[stmt], Span: sp,
		}}
	case ast.KindSwitchStatement:
		sw := stmt.AsSwitchStatement()
		disc := c.lowerExpr(sw.Expression, "", scope)
		var cases []tsfgHirSwitchCase
		if sw.CaseBlock != nil {
			for _, cl := range sw.CaseBlock.AsCaseBlock().Clauses.Nodes {
				var testExpr *tsfgHirExpr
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
				cases = append(cases, tsfgHirSwitchCase{Test: testExpr, Body: cBody, Span: nodeHirSpan(sf, cl)})
			}
		}
		return []tsfgHirStmt{{Kind: "switch", Label: label, Expr: disc, Cases: cases, Span: sp}}
	case ast.KindBreakStatement:
		lbl := ""
		if bs := stmt.AsBreakStatement(); bs.Label != nil {
			lbl = bs.Label.Text()
		}
		return []tsfgHirStmt{{Kind: "break", Label: lbl, Span: sp}}
	case ast.KindContinueStatement:
		lbl := ""
		if cs := stmt.AsContinueStatement(); cs.Label != nil {
			lbl = cs.Label.Text()
		}
		return []tsfgHirStmt{{Kind: "continue", Label: lbl, Span: sp}}
	case ast.KindThrowStatement:
		fb.effects["throw"] = true
		ex := c.lowerExpr(stmt.AsThrowStatement().Expression, "", scope)
		return []tsfgHirStmt{{Kind: "throw", Expr: ex, Span: sp}}
	case ast.KindTryStatement:
		fb.effects["try_stmt"] = true
		ts := stmt.AsTryStatement()
		tryScope := newHirScope(scope, fb, false)
		tryBody := c.lowerBlockStmts(ts.TryBlock.AsBlock().Statements.Nodes, tryScope)
		var catchVar, catchType string
		var catchCaptured bool
		var catchEnvSlot int
		var catchBody []tsfgHirStmt
		if ts.CatchClause != nil {
			cc := ts.CatchClause.AsCatchClause()
			catchScope := newHirScope(scope, fb, false)
			var catchPrologue []tsfgHirStmt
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
					srcExpr := &tsfgHirExpr{Kind: "local", Type: catchType, Name: catchVar, Span: nodeHirSpan(sf, cc.VariableDeclaration)}
					catchPrologue = c.lowerDestructuring(vd.Name(), srcExpr, catchType, true, catchScope, sf)
				}
			}
			catchBody = append(catchPrologue, c.lowerBlockStmts(cc.Block.AsBlock().Statements.Nodes, catchScope)...)
		}
		var finBody []tsfgHirStmt
		if ts.FinallyBlock != nil {
			finScope := newHirScope(scope, fb, false)
			finBody = c.lowerBlockStmts(ts.FinallyBlock.AsBlock().Statements.Nodes, finScope)
		}
		return []tsfgHirStmt{{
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
		return []tsfgHirStmt{{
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

func (c *hirCompiler) lowerVarDeclList(listNode *ast.Node, scope *hirScope) []tsfgHirStmt {
	vdl := listNode.AsVariableDeclarationList()
	isMut := listNode.Flags&ast.NodeFlagsConst == 0
	sf := scope.fn.file
	var out []tsfgHirStmt
	for _, d := range vdl.Declarations.Nodes {
		vd := d.AsVariableDeclaration()
		sp := nodeHirSpan(sf, d)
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
			var initExpr *tsfgHirExpr
			if vd.Type != nil {
				varType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
			}
			if vd.Initializer != nil {
				ctxTarget := ""
				if vd.Type != nil {
					ctxTarget = varType
				}
				initExpr = c.lowerExpr(vd.Initializer, ctxTarget, scope)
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
			out = append(out, tsfgHirStmt{
				Kind: "var", Name: name, Type: varType, Mutable: isMut,
				Captured: b.captured, EnvSlot: b.envSlot, Expr: initExpr, Span: sp,
			})
		} else {
			// Array / Object destructuring (including nested destructuring & explicit type annotation!)
			declType := ""
			if vd.Type != nil {
				declType = c.resolveTypeNode(vd.Type, scope.fn.typeSubst, 0)
			}
			var initExpr *tsfgHirExpr
			if vd.Initializer != nil {
				initExpr = c.lowerExpr(vd.Initializer, declType, scope)
				if declType != "" {
					c.checkScalarCompat(declType, initExpr.Type, sf, vd.Initializer)
				}
			} else {
				initExpr = &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp}
			}
			srcType := initExpr.Type
			if declType != "" {
				srcType = declType
			}
			tmpName := scope.fn.freshTemp("destr")
			scope.declare(nil, tmpName, srcType, false)
			out = append(out, tsfgHirStmt{Kind: "var", Name: tmpName, Type: srcType, Expr: initExpr, Span: sp})
			tmpRef := &tsfgHirExpr{Kind: "local", Type: srcType, Name: tmpName, Span: sp}
			out = append(out, c.lowerDestructuring(vd.Name(), tmpRef, srcType, isMut, scope, sf)...)
		}
	}
	return out
}

func (c *hirCompiler) lowerDestructuring(pat *ast.Node, src *tsfgHirExpr, srcType string, isMut bool, scope *hirScope, sf *ast.SourceFile) []tsfgHirStmt {
	return c.lowerDestructuringCore(pat, src, srcType, isMut, scope, sf, nil)
}

func (c *hirCompiler) lowerDestructuringCore(pat *ast.Node, src *tsfgHirExpr, srcType string, isMut bool, scope *hirScope, sf *ast.SourceFile, targetMod *tsfgHirModule) []tsfgHirStmt {
	var out []tsfgHirStmt
	sp := nodeHirSpan(sf, pat)
	bindDestrLeaf := func(identNode *ast.Node, valExpr *tsfgHirExpr, elNode *ast.Node) {
		vname := identNode.Text()
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(identNode))
		elSp := nodeHirSpan(sf, elNode)
		if targetMod != nil && sym != nil {
			if g, ok := c.globalDecls[sym]; ok {
				if valExpr.Type != "" && valExpr.Type != "unknown" {
					g.Type = valExpr.Type
				}
				targetMod.GlobalIDs = append(targetMod.GlobalIDs, g.ID)
				out = append(out, tsfgHirStmt{
					Kind: "expr",
					Expr: &tsfgHirExpr{
						Kind: "assign", Type: g.Type, Op: "=",
						Left:  &tsfgHirExpr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: elSp},
						Right: valExpr, Span: elSp,
					},
					Span: elSp,
				})
				return
			}
		}
		b := c.declareBinding(scope, sym, vname, valExpr.Type, isMut)
		out = append(out, tsfgHirStmt{Kind: "var", Name: vname, Type: valExpr.Type, Mutable: isMut, Captured: b.captured, EnvSlot: b.envSlot, Expr: valExpr, Span: elSp})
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
				elSp := nodeHirSpan(sf, el)
				restT := resolveArrayRestSliceType(srcType, i)
				scope.fn.effects["alloc"] = true
				sliceExpr := &tsfgHirExpr{
					Kind: "arr_op", Op: "slice", Type: restT, Receiver: src,
					Args: []*tsfgHirExpr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}},
					Span: elSp,
				}
				if be.Name().Kind == ast.KindIdentifier {
					bindDestrLeaf(be.Name(), sliceExpr, el)
				} else {
					tmp := scope.fn.freshTemp("destr_rest")
					scope.declare(nil, tmp, sliceExpr.Type, false)
					out = append(out, tsfgHirStmt{Kind: "var", Name: tmp, Type: sliceExpr.Type, Expr: sliceExpr, Span: elSp})
					out = append(out, c.lowerDestructuringCore(be.Name(), &tsfgHirExpr{Kind: "local", Type: sliceExpr.Type, Name: tmp, Span: sp}, sliceExpr.Type, isMut, scope, sf, targetMod)...)
				}
				continue
			}
			elType := resolveIndexedSlotType(srcType, i)
			idxExpr, elemType := c.lowerBoundedArrayDestrElem(src, srcType, i, elType, be.Initializer != nil, nodeHirSpan(sf, el))
			if be.Initializer != nil {
				idxExpr = c.lowerDefaultOnUndefined(scope.fn, idxExpr, elemType, be.Initializer, scope, sf, nodeHirSpan(sf, el))
			}
			if be.Name().Kind == ast.KindIdentifier {
				bindDestrLeaf(be.Name(), idxExpr, el)
			} else {
				tmp := scope.fn.freshTemp("destr_el")
				scope.declare(nil, tmp, idxExpr.Type, false)
				out = append(out, tsfgHirStmt{Kind: "var", Name: tmp, Type: idxExpr.Type, Expr: idxExpr, Span: nodeHirSpan(sf, el)})
				out = append(out, c.lowerDestructuringCore(be.Name(), &tsfgHirExpr{Kind: "local", Type: idxExpr.Type, Name: tmp, Span: sp}, idxExpr.Type, isMut, scope, sf, targetMod)...)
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
				if pn, ok := safePropNameText(be.PropertyName); ok {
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
				getExpr = c.lowerDefaultOnUndefined(scope.fn, getExpr, fType, be.Initializer, scope, sf, nodeHirSpan(sf, el))
			}
			if be.Name().Kind == ast.KindIdentifier {
				bindDestrLeaf(be.Name(), getExpr, el)
			} else {
				tmp := scope.fn.freshTemp("destr_prop")
				scope.declare(nil, tmp, getExpr.Type, false)
				out = append(out, tsfgHirStmt{Kind: "var", Name: tmp, Type: getExpr.Type, Expr: getExpr, Span: nodeHirSpan(sf, el)})
				out = append(out, c.lowerDestructuringCore(be.Name(), &tsfgHirExpr{Kind: "local", Type: getExpr.Type, Name: tmp, Span: sp}, getExpr.Type, isMut, scope, sf, targetMod)...)
			}
		}
	}
	return out
}


func resolveArrayRestSliceType(srcType string, startIdx int) string {
	clean := removeNullishUnion(srcType)
	if tup := parseTupleTypes(clean); len(tup) > 0 {
		if startIdx >= len(tup) {
			return "Array<never>"
		}
		return "[" + strings.Join(tup[startIdx:], ",") + "]"
	}
	if elems := extractIndexableElems(clean); len(elems) > 0 {
		if len(elems) == 1 {
			return "Array<" + elems[0] + ">"
		}
		return "Array<" + canonicalUnion(elems) + ">"
	}
	if clean == "string" {
		return "Array<string>"
	}
	return "Array<unknown>"
}

func (c *hirCompiler) lowerBoundedArrayDestrElem(src *tsfgHirExpr, srcType string, i int, elType string, hasDefault bool, elSp tsfgHirSpan) (*tsfgHirExpr, string) {
	elemExpr := &tsfgHirExpr{
		Kind: "elem_get", Type: elType, Receiver: src,
		Args: []*tsfgHirExpr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}},
		Span: elSp,
	}
	if !hasDefault {
		return elemExpr, elType
	}
	cleanSrc := removeNullishUnion(srcType)
	allIdx, allStr := allArmsIndexableLength(cleanSrc)
	var lenExpr *tsfgHirExpr
	var idxCmp *tsfgHirExpr
	if allIdx {
		lenExpr = &tsfgHirExpr{Kind: "arr_op", Op: "length", Type: "u32", Receiver: src, Span: elSp}
		idxCmp = &tsfgHirExpr{Kind: "int_lit", Type: "u32", IntVal: strconv.Itoa(i), Span: elSp}
	} else if allStr {
		lenExpr = &tsfgHirExpr{Kind: "str_op", Op: "length", Type: "i32", Receiver: src, Span: elSp}
		idxCmp = &tsfgHirExpr{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: elSp}
	}
	if lenExpr == nil {
		return elemExpr, elType
	}
	guardedType := addUndefinedUnion(elType)
	return &tsfgHirExpr{
		Kind: "ternary",
		Type: guardedType,
		Cond: &tsfgHirExpr{Kind: "binary", Op: "<", Type: "bool", Left: idxCmp, Right: lenExpr, Span: elSp},
		Then: elemExpr,
		Else: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: elSp},
		Span: elSp,
	}, guardedType
}

func (c *hirCompiler) lowerDefaultOnUndefined(fb *hirFnBuild, rawExpr *tsfgHirExpr, elType string, initNode *ast.Node, scope *hirScope, sf *ast.SourceFile, sp tsfgHirSpan) *tsfgHirExpr {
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
	tmpRef := &tsfgHirExpr{Kind: "local", Type: rawType, Name: tmpName, Span: sp}
	elseExpr := tmpRef
	if rawType != resType {
		elseExpr = &tsfgHirExpr{Kind: "cast", Type: resType, Left: tmpRef, Span: sp}
	}
	return &tsfgHirExpr{
		Kind: "seq",
		Type: resType,
		Args: []*tsfgHirExpr{
			{Kind: "assign", Type: rawType, Op: "=", Left: tmpRef, Right: rawExpr, Span: sp},
			{
				Kind: "ternary",
				Type: resType,
				Cond: &tsfgHirExpr{
					Kind:  "binary",
					Type:  "bool",
					Op:    "===",
					Left:  tmpRef,
					Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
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

func (c *hirCompiler) finishFnBuild(fb *hirFnBuild) {
	hf := fb.fn
	if len(fb.tempDecls) > 0 {
		hf.Body = append(fb.tempDecls, hf.Body...)
	}
	hf.OwnEnvSlots = fb.envSlots
	hf.Captures = fb.captures
	if len(hf.Params) > 0 && hf.Params[0].Name == "this" {
		for _, slot := range fb.envSlots {
			if slot.Name == "this" {
				hf.Params[0].Captured = true
				hf.Params[0].EnvSlot = slot.SlotIndex
				break
			}
		}
	}

	// Canonical signature key & hash (preserves exact fixed-width scalars & class/struct types)
	pStrs := make([]string, len(hf.Params))
	for i, p := range hf.Params {
		pStrs[i] = p.Type
	}
	hf.SignatureKey = fmt.Sprintf("%s(%s)->%s", hf.Name, strings.Join(pStrs, ","), hf.ReturnType)
	hf.SignatureHash = sha256Prefixed("tsfg.sig.v1\x00", hf.SignatureKey)

	// Real capture layout hash derived from actual captured variable names, types, mutability & slots!
	if len(hf.Captures) == 0 {
		hf.CaptureLayoutHash = sha256Prefixed("tsfg.capture.v1\x00top-level:0")
	} else {
		var cParts []string
		for _, capSlot := range hf.Captures {
			cParts = append(cParts, fmt.Sprintf("%d:%d:%s:%s:%v", capSlot.Depth, capSlot.SlotIndex, capSlot.Name, capSlot.Type, capSlot.Mutable))
		}
		hf.CaptureLayoutHash = sha256Prefixed("tsfg.capture.v1\x00", strings.Join(cParts, ";"))
	}

	if !fb.effects["managed_ref"] {
		for _, p := range hf.Params {
			if c.isManagedRefType(p.Type) {
				fb.effects["managed_ref"] = true
				break
			}
		}
	}
	if !fb.effects["managed_ref"] && c.isManagedRefType(hf.ReturnType) {
		fb.effects["managed_ref"] = true
	}
	if !fb.effects["managed_ref"] {
		for _, capSlot := range hf.Captures {
			if c.isManagedRefType(capSlot.Type) {
				fb.effects["managed_ref"] = true
				break
			}
		}
	}
	if !fb.effects["managed_ref"] {
		scanExpr := func(e *tsfgHirExpr) {
			if e == nil || fb.effects["managed_ref"] {
				return
			}
			walkHirExpr(e, func(sub *tsfgHirExpr) {
				if !fb.effects["managed_ref"] && c.isManagedRefType(sub.Type) {
					fb.effects["managed_ref"] = true
				}
			})
		}
		var scanStmts func(stmts []tsfgHirStmt)
		scanStmts = func(stmts []tsfgHirStmt) {
			for i := range stmts {
				if fb.effects["managed_ref"] {
					return
				}
				st := &stmts[i]
				if st.Kind == "var" && c.isManagedRefType(st.Type) {
					fb.effects["managed_ref"] = true
					return
				}
				for _, it := range st.IterTypes {
					if c.isManagedRefType(it) {
						fb.effects["managed_ref"] = true
						return
					}
				}
				scanExpr(st.Expr)
				scanExpr(st.Cond)
				scanExpr(st.Update)
				if st.Init != nil {
					scanStmts([]tsfgHirStmt{*st.Init})
				}
				scanStmts(st.Body)
				scanStmts(st.Then)
				scanStmts(st.Else)
				scanStmts(st.CatchBody)
				scanStmts(st.Finally)
				for ci := range st.Cases {
					scanExpr(st.Cases[ci].Test)
					scanStmts(st.Cases[ci].Body)
				}
			}
		}
		scanStmts(hf.Body)
	}

	for dc := range fb.directCalls {
		hf.DirectCalls = append(hf.DirectCalls, dc)
	}
	sort.Strings(hf.DirectCalls)
	for eff := range fb.effects {
		hf.Effects = append(hf.Effects, eff)
	}
	sort.Strings(hf.Effects)
}

func (c *hirCompiler) populateInterfaceImplementors() {
	for _, td := range c.types {
		c.ensureTypePopulated(td)
	}
	for _, td := range c.types {
		if td.Kind != "interface" && !(td.Kind == "struct_lit" && (len(td.Fields) > 0 || len(td.Methods) > 0)) {
			continue
		}
		td.ImplementingID = td.ImplementingID[:0]
		for _, cand := range c.types {
			if cand.ID == td.ID {
				continue
			}
			if td.Kind == "interface" {
				if cand.Kind != "class" && cand.Kind != "struct_lit" && cand.Kind != "value" && cand.Kind != "component" {
					continue
				}
			} else {
				// For inline struct_lit types (e.g. `{ foo(): i8 }`, `{ get val(): i8 }`, `{ val: i8 }`),
				// track structurally implementing classes & struct_lits so polymorphic method/getter dispatch & effect propagation stay sound!
				if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" && cand.Kind != "struct_lit" {
					continue
				}
			}
			if slices.Contains(cand.Implements, td.ID) || c.structurallyImplements(cand, td) {
				td.ImplementingID = append(td.ImplementingID, cand.ID)
			}
		}
		sort.Strings(td.ImplementingID)
	}
}

type tsfgFieldClosureIndex struct {
	c                       *hirCompiler
	subclasses              map[string][]*tsfgHirTypeDecl
	implToSupertypes        map[string][]string
	fieldClosureTargets     map[string]map[string]bool
	fieldClosureDynamic     map[string]bool
	fieldMutatedOutsideCtor map[string]bool
	fieldContainerClosures  map[string]map[string]bool
	fieldContainerDynamic   map[string]bool
	globalClosureTargets    map[string]map[string]bool
	globalClosureDynamic    map[string]bool
	globalThisDyn           map[string]bool
	globalContainerClosures map[string]map[string]bool
	globalContainerDynamic  map[string]bool
	globalContainerThisDyn  map[string]bool
	localContainerClosures  map[string]map[string]map[string]bool
	localContainerDynamic   map[string]map[string]bool
	resolveFnVal            func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool)
	extractContClosures     func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool)
}

func (idx *tsfgFieldClosureIndex) collectContainerClosuresForReadonly(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool) {
	if idx == nil || ownerTD == nil || fieldName == "" {
		return nil, false
	}
	var targets []string
	seen := map[string]bool{}
	visitedTypes := map[string]bool{}
	isDyn := false
	var addFrom func(tid string)
	addFrom = func(tid string) {
		if tid == "" || visitedTypes[tid] {
			return
		}
		visitedTypes[tid] = true
		k := tid + "#" + fieldName
		for tgt := range idx.fieldContainerClosures[k] {
			if !seen[tgt] {
				seen[tgt] = true
				targets = append(targets, tgt)
			}
		}
		if idx.fieldContainerDynamic[k] {
			isDyn = true
		}
		for _, supID := range idx.implToSupertypes[tid] {
			addFrom(supID)
		}
	}
	seenBase1 := map[string]bool{}
	for cur := ownerTD; cur != nil && !seenBase1[cur.ID]; cur = idx.c.typeByID[cur.BaseClass] {
		seenBase1[cur.ID] = true
		addFrom(cur.ID)
		if cur.BaseClass == "" {
			break
		}
	}
	var subs []*tsfgHirTypeDecl
	idx.collectSubtree(ownerTD.ID, &subs)
	for _, sub := range subs {
		addFrom(sub.ID)
	}
	sort.Strings(targets)
	return targets, isDyn
}

func (idx *tsfgFieldClosureIndex) collectSubtree(baseID string, out *[]*tsfgHirTypeDecl) {
	seen := map[string]bool{baseID: true}
	var walk func(id string)
	walk = func(id string) {
		for _, sub := range idx.subclasses[id] {
			if seen[sub.ID] {
				continue
			}
			seen[sub.ID] = true
			*out = append(*out, sub)
			walk(sub.ID)
		}
	}
	walk(baseID)
}

func (idx *tsfgFieldClosureIndex) collectTargets(ownerTD *tsfgHirTypeDecl, fieldName string, includeOutsideCtorMutation bool) ([]string, bool) {
	if idx == nil || ownerTD == nil || fieldName == "" {
		return nil, false
	}
	var targets []string
	seen := map[string]bool{}
	visitedTypes := map[string]bool{}
	isDyn := false
	var addFrom func(tid string)
	addFrom = func(tid string) {
		if tid == "" || visitedTypes[tid] {
			return
		}
		visitedTypes[tid] = true
		k := tid + "#" + fieldName
		for tgt := range idx.fieldClosureTargets[k] {
			if !seen[tgt] {
				seen[tgt] = true
				targets = append(targets, tgt)
			}
		}
		if idx.fieldClosureDynamic[k] || (includeOutsideCtorMutation && idx.fieldMutatedOutsideCtor[k]) {
			isDyn = true
		}
		for _, supID := range idx.implToSupertypes[tid] {
			addFrom(supID)
		}
	}
	seenBase2 := map[string]bool{}
	for cur := ownerTD; cur != nil && !seenBase2[cur.ID]; cur = idx.c.typeByID[cur.BaseClass] {
		seenBase2[cur.ID] = true
		addFrom(cur.ID)
		if cur.BaseClass == "" {
			break
		}
	}
	var subs []*tsfgHirTypeDecl
	idx.collectSubtree(ownerTD.ID, &subs)
	for _, sub := range subs {
		addFrom(sub.ID)
	}
	sort.Strings(targets)
	return targets, isDyn
}

func (idx *tsfgFieldClosureIndex) collectForBridge(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool) {
	return idx.collectTargets(ownerTD, fieldName, true)
}

func (idx *tsfgFieldClosureIndex) collectForReadonly(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool) {
	return idx.collectTargets(ownerTD, fieldName, false)
}

func (c *hirCompiler) buildFieldClosureIndex() *tsfgFieldClosureIndex {
	subclasses := map[string][]*tsfgHirTypeDecl{}
	for _, td := range c.types {
		if td.BaseClass != "" {
			subclasses[td.BaseClass] = append(subclasses[td.BaseClass], td)
		}
	}
	implToSupertypes := map[string][]string{}
	for _, td := range c.types {
		if td.Kind != "interface" && td.Kind != "struct_lit" {
			continue
		}
		for _, implID := range td.ImplementingID {
			implToSupertypes[implID] = append(implToSupertypes[implID], td.ID)
		}
	}
	closureParent := map[string]string{}
	for _, hf := range c.functions {
		walkHirStmts(hf.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}
	ownerFrameForEnvVar := func(fnID string, envDepth int) string {
		ownerID, _ := c.resolveEnvVarOwnerFrame(fnID, envDepth, closureParent)
		return ownerID
	}
	isCallableOrUnknown := func(ty string) bool {
		rm := removeNullishUnion(ty)
		if rm == "" || rm == "null" || rm == "undefined" || rm == "void" || rm == "never" {
			return false
		}
		if rm == "unknown" {
			return true
		}
		arms, _, _, hasUnk := c.extractCallableArms(rm)
		return len(arms) > 0 || hasUnk
	}

	fnValTargetsByFn := map[string]map[string]map[string]bool{}
	fnValDynamicByFn := map[string]map[string]bool{}
	globalClosureTargets := map[string]map[string]bool{}
	globalClosureDynamic := map[string]bool{}

	addFnTargets := func(root map[string]map[string]map[string]bool, fnID, name string, tgts []string) bool {
		if fnID == "" || name == "" || len(tgts) == 0 {
			return false
		}
		if root[fnID] == nil {
			root[fnID] = map[string]map[string]bool{}
		}
		if root[fnID][name] == nil {
			root[fnID][name] = map[string]bool{}
		}
		changed := false
		for _, t := range tgts {
			if t != "" && !root[fnID][name][t] {
				root[fnID][name][t] = true
				changed = true
			}
		}
		return changed
	}
	markFnDyn := func(fnID, name string) bool {
		if fnID == "" || name == "" {
			return false
		}
		if fnValDynamicByFn[fnID] == nil {
			fnValDynamicByFn[fnID] = map[string]bool{}
		}
		if !fnValDynamicByFn[fnID][name] {
			fnValDynamicByFn[fnID][name] = true
			return true
		}
		return false
	}
	addGlobalTargets := func(gid string, tgts []string) bool {
		if gid == "" || len(tgts) == 0 {
			return false
		}
		if globalClosureTargets[gid] == nil {
			globalClosureTargets[gid] = map[string]bool{}
		}
		changed := false
		for _, t := range tgts {
			if t != "" && !globalClosureTargets[gid][t] {
				globalClosureTargets[gid][t] = true
				changed = true
			}
		}
		return changed
	}

	// Mark callable-typed parameters and mutable/extern callable globals as dynamic sources.
	for _, hf := range c.functions {
		for _, p := range hf.Params {
			if p.Name != "" && p.Name != "this" && isCallableOrUnknown(p.Type) {
				markFnDyn(hf.ID, p.Name)
			}
		}
	}
	for _, g := range c.globals {
		if g == nil {
			continue
		}
		if isCallableOrUnknown(g.Type) && (g.Mutable || g.InitExpr == nil || strings.HasPrefix(g.ID, "extern:")) {
			globalClosureDynamic[g.ID] = true
		}
	}

	fieldClosureTargets := map[string]map[string]bool{}
	fieldClosureDynamic := map[string]bool{}
	fieldMutatedOutsideCtor := map[string]bool{}
	fieldKeysForOwner := func(ownerType, propName string) []string {
		if ownerType == "" || propName == "" {
			return nil
		}
		var out []string
		for _, rawArm := range splitUnionTopLevel(removeNullishUnion(ownerType)) {
			arm := rawArm
			if base := c.readonlyViewBase[arm]; base != "" {
				arm = base
			}
			if arm != "" {
				out = append(out, arm+"#"+propName)
			}
		}
		return out
	}

	seedFieldClosuresMode := false
	var resolveFnVal func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool)
	resolveFnVal = func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool) {
		if e == nil || depth > 12 {
			return nil, false
		}
		switch e.Kind {
		case "closure", "fn_ref":
			if e.Target != "" {
				return []string{e.Target}, false
			}
			return nil, true
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			var out []string
			isDyn := false
			for _, k := range fieldKeysForOwner(ownerT, e.Name) {
				for t := range fieldClosureTargets[k] {
					out = append(out, t)
				}
				if fieldClosureDynamic[k] {
					isDyn = true
				}
			}
			if isDyn {
				return out, true
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "local":
			var out []string
			if fnID != "" {
				for tgt := range fnValTargetsByFn[fnID][e.Name] {
					out = append(out, tgt)
				}
				if fnValDynamicByFn[fnID][e.Name] {
					return out, true
				}
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "env_var":
			var out []string
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				for tgt := range fnValTargetsByFn[owner][e.Name] {
					out = append(out, tgt)
				}
				if fnValDynamicByFn[owner][e.Name] {
					return out, true
				}
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "global":
			var out []string
			for tgt := range globalClosureTargets[e.Target] {
				out = append(out, tgt)
			}
			if globalClosureDynamic[e.Target] {
				return out, true
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "cast", "non_null":
			return resolveFnVal(fnID, e.Left, depth+1)
		case "ternary":
			t1, d1 := resolveFnVal(fnID, e.Then, depth+1)
			t2, d2 := resolveFnVal(fnID, e.Else, depth+1)
			return append(t1, t2...), d1 || d2
		case "nullish":
			t1, d1 := resolveFnVal(fnID, e.Left, depth+1)
			t2, d2 := resolveFnVal(fnID, e.Right, depth+1)
			return append(t1, t2...), d1 || d2
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				t1, d1 := resolveFnVal(fnID, e.Left, depth+1)
				t2, d2 := resolveFnVal(fnID, e.Right, depth+1)
				return append(t1, t2...), d1 || d2
			}
			return nil, false
		case "seq":
			if len(e.Args) > 0 {
				return resolveFnVal(fnID, e.Args[len(e.Args)-1], depth+1)
			}
			return nil, false
		default:
			if isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return nil, false
		}
	}

	recordDirectFieldTargets := func(fnID, ownerType, fieldName string, rhs *tsfgHirExpr, inCtor bool) bool {
		if ownerType == "" || fieldName == "" || rhs == nil {
			return false
		}
		tgts, isDyn := resolveFnVal(fnID, rhs, 0)
		changed := false
		for _, key := range fieldKeysForOwner(ownerType, fieldName) {
			if !inCtor {
				fieldMutatedOutsideCtor[key] = true
			}
			for _, tgt := range tgts {
				if tgt == "" {
					continue
				}
				if fieldClosureTargets[key] == nil {
					fieldClosureTargets[key] = map[string]bool{}
				}
				if !fieldClosureTargets[key][tgt] {
					fieldClosureTargets[key][tgt] = true
					changed = true
				}
			}
			if isDyn && !fieldClosureDynamic[key] {
				fieldClosureDynamic[key] = true
				changed = true
			}
		}
		return changed
	}

	// Fixed-point propagate local, env_var, global, and field closure bindings (seed concrete targets first, then dynamic taint).
	for _, seedOnly := range []bool{true, false} {
		seedFieldClosuresMode = seedOnly
		for {
			changed := false
			for _, g := range c.globals {
				if g != nil && g.InitExpr != nil {
					tgts, isDyn := resolveFnVal("", g.InitExpr, 0)
					if addGlobalTargets(g.ID, tgts) {
						changed = true
					}
					if isDyn && !globalClosureDynamic[g.ID] {
						globalClosureDynamic[g.ID] = true
						changed = true
					}
					walkHirExpr(g.InitExpr, func(e *tsfgHirExpr) {
						if e.Kind == "prop_set" && e.Name != "" && e.Right != nil {
							ownerType := e.OwnerType
							if ownerType == "" && e.Receiver != nil {
								ownerType = e.Receiver.Type
							}
							if recordDirectFieldTargets("", ownerType, e.Name, e.Right, true) {
								changed = true
							}
						} else if e.Kind == "object_lit" && e.Type != "" {
							for _, p := range e.Props {
								if recordDirectFieldTargets("", e.Type, p.Key, p.Value, true) {
									changed = true
								}
							}
						}
					})
				}
			}
			for _, hf := range c.functions {
				inCtor := hf.Kind == "constructor"
				walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
					if st.Kind == "var" && st.Name != "" && st.Expr != nil {
						tgts, isDyn := resolveFnVal(hf.ID, st.Expr, 0)
						if addFnTargets(fnValTargetsByFn, hf.ID, st.Name, tgts) {
							changed = true
						}
						if isDyn && markFnDyn(hf.ID, st.Name) {
							changed = true
						}
					}
				}, func(e *tsfgHirExpr) {
					switch e.Kind {
					case "assign":
						if e.Left != nil && e.Right != nil {
							tgts, isDyn := resolveFnVal(hf.ID, e.Right, 0)
							switch e.Left.Kind {
							case "local":
								if addFnTargets(fnValTargetsByFn, hf.ID, e.Left.Name, tgts) {
									changed = true
								}
								if isDyn && markFnDyn(hf.ID, e.Left.Name) {
									changed = true
								}
							case "env_var":
								owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
								if addFnTargets(fnValTargetsByFn, owner, e.Left.Name, tgts) {
									changed = true
								}
								if isDyn && markFnDyn(owner, e.Left.Name) {
									changed = true
								}
							case "global":
								if addGlobalTargets(e.Left.Target, tgts) {
									changed = true
								}
								if isDyn && !globalClosureDynamic[e.Left.Target] {
									globalClosureDynamic[e.Left.Target] = true
									changed = true
								}
							}
						}
					case "prop_set":
						if e.Name != "" && e.Right != nil {
							ownerType := e.OwnerType
							if ownerType == "" && e.Receiver != nil {
								ownerType = e.Receiver.Type
							}
							if recordDirectFieldTargets(hf.ID, ownerType, e.Name, e.Right, inCtor) {
								changed = true
							}
						}
					case "object_lit":
						if e.Type != "" {
							for _, p := range e.Props {
								if recordDirectFieldTargets(hf.ID, e.Type, p.Key, p.Value, true) {
									changed = true
								}
							}
						}
					}
				})
			}
			if !changed {
				break
			}
		}
	}
	seedFieldClosuresMode = false

	fieldContainerClosures := map[string]map[string]bool{}
	fieldContainerDynamic := map[string]bool{}
	globalThisDyn := map[string]bool{}
	globalContainerClosures := map[string]map[string]bool{}
	globalContainerDynamic := map[string]bool{}
	globalContainerThisDyn := map[string]bool{}
	localContainerClosures := map[string]map[string]map[string]bool{}
	localContainerDynamic := map[string]map[string]bool{}
	localFieldContAlias := map[string]map[string]map[string]bool{}
	localGlobalContAlias := map[string]map[string]map[string]bool{}

	addStrSet := func(m map[string]map[string]bool, key string, vals []string) bool {
		if key == "" || len(vals) == 0 {
			return false
		}
		if m[key] == nil {
			m[key] = map[string]bool{}
		}
		changed := false
		for _, v := range vals {
			if v != "" && !m[key][v] {
				m[key][v] = true
				changed = true
			}
		}
		return changed
	}
	markLocalContDyn := func(fnID, name string) bool {
		if fnID == "" || name == "" {
			return false
		}
		if localContainerDynamic[fnID] == nil {
			localContainerDynamic[fnID] = map[string]bool{}
		}
		if !localContainerDynamic[fnID][name] {
			localContainerDynamic[fnID][name] = true
			return true
		}
		return false
	}

	fnReturnContClosures := map[string]map[string]bool{}
	fnReturnContDynamic := map[string]bool{}
	resolveMethodTargets := func(ownerType, methodName string) []string {
		if ownerType == "" || methodName == "" {
			return nil
		}
		var out []string
		seenFn := map[string]bool{}
		visited := map[string]bool{}
		var walkTD func(td *tsfgHirTypeDecl)
		walkTD = func(td *tsfgHirTypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if ms := c.findMethod(td, methodName, "method"); ms != nil && ms.FunctionID != "" && !seenFn[ms.FunctionID] {
				seenFn[ms.FunctionID] = true
				out = append(out, ms.FunctionID)
			}
			for _, sub := range subclasses[td.ID] {
				walkTD(sub)
			}
			if td.Kind == "interface" || td.Kind == "struct_lit" {
				for _, implID := range td.ImplementingID {
					walkTD(c.typeByID[implID])
				}
			}
		}
		for _, rawArm := range splitUnionTopLevel(removeNullishUnion(ownerType)) {
			arm := rawArm
			if base := c.readonlyViewBase[arm]; base != "" {
				arm = base
			}
			walkTD(c.typeByID[arm])
		}
		return out
	}

	var extractContClosures func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool)
	extractContClosures = func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool) {
		if e == nil || depth > 12 {
			return nil, false
		}
		switch e.Kind {
		case "array_lit", "tuple_lit":
			var out []string
			isDyn := false
			for _, a := range e.Args {
				t1, d1 := resolveFnVal(fnID, a, 0)
				out = append(out, t1...)
				if d1 {
					isDyn = true
				}
				t2, d2 := extractContClosures(fnID, a, depth+1)
				out = append(out, t2...)
				if d2 {
					isDyn = true
				}
			}
			return out, isDyn
		case "object_lit":
			var out []string
			isDyn := false
			for _, p := range e.Props {
				t1, d1 := resolveFnVal(fnID, p.Value, 0)
				out = append(out, t1...)
				if d1 {
					isDyn = true
				}
				t2, d2 := extractContClosures(fnID, p.Value, depth+1)
				out = append(out, t2...)
				if d2 {
					isDyn = true
				}
			}
			return out, isDyn
		case "local":
			var out []string
			if fnID != "" {
				for t := range localContainerClosures[fnID][e.Name] {
					out = append(out, t)
				}
				if localContainerDynamic[fnID][e.Name] {
					return out, true
				}
			}
			return out, false
		case "env_var":
			var out []string
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				for t := range localContainerClosures[owner][e.Name] {
					out = append(out, t)
				}
				if localContainerDynamic[owner][e.Name] {
					return out, true
				}
			}
			return out, false
		case "global":
			var out []string
			for t := range globalContainerClosures[e.Target] {
				out = append(out, t)
			}
			return out, globalContainerDynamic[e.Target]
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			var out []string
			isDyn := false
			for _, k := range fieldKeysForOwner(ownerT, e.Name) {
				for t := range fieldContainerClosures[k] {
					out = append(out, t)
				}
				if fieldContainerDynamic[k] {
					isDyn = true
				}
			}
			return out, isDyn
		case "cast", "non_null", "spread":
			return extractContClosures(fnID, e.Left, depth+1)
		case "ternary":
			t1, d1 := extractContClosures(fnID, e.Then, depth+1)
			t2, d2 := extractContClosures(fnID, e.Else, depth+1)
			return append(t1, t2...), d1 || d2
		case "nullish":
			t1, d1 := extractContClosures(fnID, e.Left, depth+1)
			t2, d2 := extractContClosures(fnID, e.Right, depth+1)
			return append(t1, t2...), d1 || d2
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				t1, d1 := extractContClosures(fnID, e.Left, depth+1)
				t2, d2 := extractContClosures(fnID, e.Right, depth+1)
				return append(t1, t2...), d1 || d2
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractContClosures(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "elem_get", "opt_elem":
			return extractContClosures(fnID, e.Receiver, depth+1)
		case "map_op":
			if e.Op == "get" {
				return extractContClosures(fnID, e.Receiver, depth+1)
			}
		case "call", "method_call", "super_method":
			var out []string
			isDyn := false
			addFromFn := func(cid string) {
				if cid == "" {
					return
				}
				for t := range fnReturnContClosures[cid] {
					out = append(out, t)
				}
				if fnReturnContDynamic[cid] {
					isDyn = true
				}
			}
			if e.Target != "" {
				addFromFn(e.Target)
			}
			if e.Kind == "method_call" && e.Name != "" {
				ownerT := e.OwnerType
				if ownerT == "" && e.Receiver != nil {
					ownerT = e.Receiver.Type
				}
				for _, cid := range resolveMethodTargets(ownerT, e.Name) {
					addFromFn(cid)
				}
			}
			return out, isDyn
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" || e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" {
				out, isDyn := extractContClosures(fnID, e.Receiver, depth+1)
				if e.Op == "concat" || e.Op == "splice" {
					for _, a := range e.Args {
						t1, d1 := resolveFnVal(fnID, a, 0)
						t2, d2 := extractContClosures(fnID, a, depth+1)
						out = append(out, t1...)
						out = append(out, t2...)
						if d1 || d2 {
							isDyn = true
						}
					}
				}
				return out, isDyn
			}
		}
		return nil, false
	}

	recordFieldClosure := func(fnID, ownerType, fieldName string, rhs *tsfgHirExpr, inCtor bool) {
		if ownerType == "" || fieldName == "" || rhs == nil {
			return
		}
		tgts, isDyn := resolveFnVal(fnID, rhs, 0)
		contTgts, contDyn := extractContClosures(fnID, rhs, 0)
		for _, key := range fieldKeysForOwner(ownerType, fieldName) {
			if !inCtor {
				fieldMutatedOutsideCtor[key] = true
			}
			for _, tgt := range tgts {
				if tgt == "" {
					continue
				}
				if fieldClosureTargets[key] == nil {
					fieldClosureTargets[key] = map[string]bool{}
				}
				fieldClosureTargets[key][tgt] = true
			}
			if isDyn {
				fieldClosureDynamic[key] = true
			}
			addStrSet(fieldContainerClosures, key, contTgts)
			if contDyn {
				fieldContainerDynamic[key] = true
			}
		}
	}

	var storeIntoContRecv func(fnID string, recv *tsfgHirExpr, tgts []string, isDyn bool, fromMethodOrCtor bool, depth int) bool
	storeIntoContRecv = func(fnID string, recv *tsfgHirExpr, tgts []string, isDyn bool, fromMethodOrCtor bool, depth int) bool {
		if recv == nil || (len(tgts) == 0 && !isDyn) || depth > 16 {
			return false
		}
		changed := false
		switch recv.Kind {
		case "cast", "non_null":
			return storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
		case "elem_get", "opt_elem":
			return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
		case "map_op":
			if recv.Op == "get" {
				return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "arr_op":
			if recv.Op == "at" || recv.Op == "find" || recv.Op == "pop" || recv.Op == "shift" || recv.Op == "slice" || recv.Op == "concat" || recv.Op == "filter" || recv.Op == "reverse" || recv.Op == "splice" {
				return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "ternary":
			c1 := storeIntoContRecv(fnID, recv.Then, tgts, isDyn, fromMethodOrCtor, depth+1)
			c2 := storeIntoContRecv(fnID, recv.Else, tgts, isDyn, fromMethodOrCtor, depth+1)
			return c1 || c2
		case "nullish":
			c1 := storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
			c2 := storeIntoContRecv(fnID, recv.Right, tgts, isDyn, fromMethodOrCtor, depth+1)
			return c1 || c2
		case "binary":
			if recv.Op == "&&" || recv.Op == "||" {
				c1 := storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
				c2 := storeIntoContRecv(fnID, recv.Right, tgts, isDyn, fromMethodOrCtor, depth+1)
				return c1 || c2
			}
		case "seq":
			if len(recv.Args) > 0 {
				return storeIntoContRecv(fnID, recv.Args[len(recv.Args)-1], tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "prop_get", "opt_prop":
			ownerT := recv.OwnerType
			if ownerT == "" && recv.Receiver != nil {
				ownerT = recv.Receiver.Type
			}
			for _, key := range fieldKeysForOwner(ownerT, recv.Name) {
				if addStrSet(fieldContainerClosures, key, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[key] {
					fieldContainerDynamic[key] = true
					changed = true
				}
			}
		case "global":
			if addStrSet(globalContainerClosures, recv.Target, tgts) {
				changed = true
			}
			if isDyn {
				if !globalContainerDynamic[recv.Target] {
					globalContainerDynamic[recv.Target] = true
					changed = true
				}
				if fromMethodOrCtor && !globalContainerThisDyn[recv.Target] {
					globalContainerThisDyn[recv.Target] = true
					changed = true
				}
			}
		case "local":
			if addFnTargets(localContainerClosures, fnID, recv.Name, tgts) {
				changed = true
			}
			if isDyn && markLocalContDyn(fnID, recv.Name) {
				changed = true
			}
			for fKey := range localFieldContAlias[fnID][recv.Name] {
				if addStrSet(fieldContainerClosures, fKey, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[fKey] {
					fieldContainerDynamic[fKey] = true
					changed = true
				}
			}
			for gID := range localGlobalContAlias[fnID][recv.Name] {
				if addStrSet(globalContainerClosures, gID, tgts) {
					changed = true
				}
				if isDyn {
					if !globalContainerDynamic[gID] {
						globalContainerDynamic[gID] = true
						changed = true
					}
					if fromMethodOrCtor && !globalContainerThisDyn[gID] {
						globalContainerThisDyn[gID] = true
						changed = true
					}
				}
			}
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, recv.EnvDepth)
			if addFnTargets(localContainerClosures, owner, recv.Name, tgts) {
				changed = true
			}
			if isDyn && markLocalContDyn(owner, recv.Name) {
				changed = true
			}
			for fKey := range localFieldContAlias[owner][recv.Name] {
				if addStrSet(fieldContainerClosures, fKey, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[fKey] {
					fieldContainerDynamic[fKey] = true
					changed = true
				}
			}
			for gID := range localGlobalContAlias[owner][recv.Name] {
				if addStrSet(globalContainerClosures, gID, tgts) {
					changed = true
				}
				if isDyn {
					if !globalContainerDynamic[gID] {
						globalContainerDynamic[gID] = true
						changed = true
					}
					if fromMethodOrCtor && !globalContainerThisDyn[gID] {
						globalContainerThisDyn[gID] = true
						changed = true
					}
				}
			}
		}
		return changed
	}

	recordContStore := func(fnID string, recv *tsfgHirExpr, vals []*tsfgHirExpr, fromMethodOrCtor bool) bool {
		if recv == nil || len(vals) == 0 {
			return false
		}
		var tgts []string
		isDyn := false
		for _, v := range vals {
			if v == nil {
				continue
			}
			t1, d1 := resolveFnVal(fnID, v, 0)
			t2, d2 := extractContClosures(fnID, v, 0)
			tgts = append(tgts, t1...)
			tgts = append(tgts, t2...)
			if d1 || d2 {
				isDyn = true
			}
		}
		return storeIntoContRecv(fnID, recv, tgts, isDyn, fromMethodOrCtor, 0)
	}

	// Pre-record local aliases pointing to field containers (`const a = this.cbs`, `const a = this.mp.get("k")`, `const a = this.arr2d[0]`)
	// and global containers (`const a = gArr`) across multi-hop local/env_var chains.
	var recordContAlias func(dstFnID, varName, srcFnID string, rhs *tsfgHirExpr, depth int) bool
	recordContAlias = func(dstFnID, varName, srcFnID string, rhs *tsfgHirExpr, depth int) bool {
		if dstFnID == "" || varName == "" || rhs == nil || depth > 16 {
			return false
		}
		changed := false
		switch rhs.Kind {
		case "cast", "non_null":
			return recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
		case "elem_get", "opt_elem":
			return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
		case "map_op":
			if rhs.Op == "get" {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
			}
		case "arr_op":
			if rhs.Op == "at" || rhs.Op == "find" || rhs.Op == "pop" || rhs.Op == "shift" || rhs.Op == "slice" || rhs.Op == "concat" || rhs.Op == "filter" || rhs.Op == "reverse" || rhs.Op == "splice" {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
			}
		case "ternary":
			c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Then, depth+1)
			c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Else, depth+1)
			return c1 || c2
		case "nullish":
			c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
			c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Right, depth+1)
			return c1 || c2
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
				c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Right, depth+1)
				return c1 || c2
			}
		case "seq":
			if len(rhs.Args) > 0 {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Args[len(rhs.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop":
			ownerT := rhs.OwnerType
			if ownerT == "" && rhs.Receiver != nil {
				ownerT = rhs.Receiver.Type
			}
			for _, k := range fieldKeysForOwner(ownerT, rhs.Name) {
				if addFnTargets(localFieldContAlias, dstFnID, varName, []string{k}) {
					changed = true
				}
			}
		case "global":
			if rhs.Target != "" {
				if addFnTargets(localGlobalContAlias, dstFnID, varName, []string{rhs.Target}) {
					changed = true
				}
			}
		case "local":
			var fks []string
			for fk := range localFieldContAlias[srcFnID][rhs.Name] {
				fks = append(fks, fk)
			}
			if addFnTargets(localFieldContAlias, dstFnID, varName, fks) {
				changed = true
			}
			var gids []string
			for gid := range localGlobalContAlias[srcFnID][rhs.Name] {
				gids = append(gids, gid)
			}
			if addFnTargets(localGlobalContAlias, dstFnID, varName, gids) {
				changed = true
			}
		case "env_var":
			owner := ownerFrameForEnvVar(srcFnID, rhs.EnvDepth)
			var fks []string
			for fk := range localFieldContAlias[owner][rhs.Name] {
				fks = append(fks, fk)
			}
			if addFnTargets(localFieldContAlias, dstFnID, varName, fks) {
				changed = true
			}
			var gids []string
			for gid := range localGlobalContAlias[owner][rhs.Name] {
				gids = append(gids, gid)
			}
			if addFnTargets(localGlobalContAlias, dstFnID, varName, gids) {
				changed = true
			}
		}
		return changed
	}
	for {
		aliasChanged := false
		for _, hf := range c.functions {
			walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if recordContAlias(hf.ID, st.Name, hf.ID, st.Expr, 0) {
						aliasChanged = true
					}
				}
			}, func(e *tsfgHirExpr) {
				if e.Kind == "assign" && e.Left != nil && e.Right != nil {
					if e.Left.Kind == "local" {
						if recordContAlias(hf.ID, e.Left.Name, hf.ID, e.Right, 0) {
							aliasChanged = true
						}
					} else if e.Left.Kind == "env_var" {
						if recordContAlias(ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth), e.Left.Name, hf.ID, e.Right, 0) {
							aliasChanged = true
						}
					}
				}
			})
		}
		if !aliasChanged {
			break
		}
	}

	isMutableContainerType := func(ty string) bool {
		for _, arm := range splitUnionTopLevel(removeNullishUnion(ty)) {
			if _, ok := parseGenericTypeArg(arm, "Array"); ok {
				return true
			}
			if _, _, ok := parseTwoGenericTypeArgs(arm, "Map"); ok {
				return true
			}
			if _, ok := parseGenericTypeArg(arm, "Set"); ok {
				return true
			}
		}
		return false
	}

	// Fixed-point propagate container closures across globals, locals, fields, container mutation ops, returns, and helper calls.
	for {
		changed := false
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				ct, cd := extractContClosures("", g.InitExpr, 0)
				if addStrSet(globalContainerClosures, g.ID, ct) {
					changed = true
				}
				if cd && !globalContainerDynamic[g.ID] {
					globalContainerDynamic[g.ID] = true
					changed = true
				}
			}
		}
		for _, hf := range c.functions {
			fromMethodOrCtor := hf.OwnerClass != ""
			inCtor := hf.Kind == "constructor"
			walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					ct, cd := extractContClosures(hf.ID, st.Expr, 0)
					if addFnTargets(localContainerClosures, hf.ID, st.Name, ct) {
						changed = true
					}
					if cd && markLocalContDyn(hf.ID, st.Name) {
						changed = true
					}
				} else if st.Kind == "return" && st.Expr != nil {
					ct, cd := extractContClosures(hf.ID, st.Expr, 0)
					if addStrSet(fnReturnContClosures, hf.ID, ct) {
						changed = true
					}
					if cd && !fnReturnContDynamic[hf.ID] {
						fnReturnContDynamic[hf.ID] = true
						changed = true
					}
				}
			}, func(e *tsfgHirExpr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && e.Right != nil {
						if e.Left.Kind == "global" && fromMethodOrCtor {
							if _, isDyn := resolveFnVal(hf.ID, e.Right, 0); isDyn && !globalThisDyn[e.Left.Target] {
								globalThisDyn[e.Left.Target] = true
								changed = true
							}
						}
						ct, cd := extractContClosures(hf.ID, e.Right, 0)
						switch e.Left.Kind {
						case "local":
							if addFnTargets(localContainerClosures, hf.ID, e.Left.Name, ct) {
								changed = true
							}
							if cd && markLocalContDyn(hf.ID, e.Left.Name) {
								changed = true
							}
						case "env_var":
							owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
							if addFnTargets(localContainerClosures, owner, e.Left.Name, ct) {
								changed = true
							}
							if cd && markLocalContDyn(owner, e.Left.Name) {
								changed = true
							}
						case "global":
							if addStrSet(globalContainerClosures, e.Left.Target, ct) {
								changed = true
							}
							if cd {
								if !globalContainerDynamic[e.Left.Target] {
									globalContainerDynamic[e.Left.Target] = true
									changed = true
								}
								if fromMethodOrCtor && !globalContainerThisDyn[e.Left.Target] {
									globalContainerThisDyn[e.Left.Target] = true
									changed = true
								}
							}
						}
					}
				case "prop_set":
					if e.Name != "" && e.Right != nil {
						ownerType := e.OwnerType
						if ownerType == "" && e.Receiver != nil {
							ownerType = e.Receiver.Type
						}
						recordFieldClosure(hf.ID, ownerType, e.Name, e.Right, inCtor)
					}
				case "object_lit":
					if e.Type != "" {
						for _, p := range e.Props {
							recordFieldClosure(hf.ID, e.Type, p.Key, p.Value, true)
						}
					}
				case "arr_op":
					if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "map_op":
					if e.Op == "set" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "set_op":
					if e.Op == "add" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "elem_set":
					rhs := e.Right
					if rhs == nil && len(e.Args) > 0 {
						rhs = e.Args[len(e.Args)-1]
					}
					if rhs != nil && recordContStore(hf.ID, e.Receiver, []*tsfgHirExpr{rhs}, fromMethodOrCtor) {
						changed = true
					}
				case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor":
					var callees []string
					isUnknownCallee := false
					switch e.Kind {
					case "call", "super_method", "super_ctor":
						if e.Target != "" && !strings.HasPrefix(e.Target, "extern:") {
							callees = append(callees, e.Target)
						} else {
							isUnknownCallee = true
						}
					case "new":
						cid := e.Target
						if cid == "" {
							if td := c.typeByID[e.Type]; td != nil {
								cid = td.ConstructorID
							}
						}
						if cid != "" {
							callees = append(callees, cid)
						}
					case "method_call":
						if e.Target != "" && !strings.HasPrefix(e.Target, "extern:") {
							callees = append(callees, e.Target)
						}
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						mt := resolveMethodTargets(ownerT, e.Name)
						callees = append(callees, mt...)
						if len(callees) == 0 && ownerT != "" && e.Name != "" {
							isUnknownCallee = true
						}
					case "call_indirect", "opt_call":
						ct, cd := resolveFnVal(hf.ID, e.Receiver, 0)
						callees = append(callees, ct...)
						if cd || len(callees) == 0 {
							isUnknownCallee = true
						}
					}
					for _, cid := range callees {
						cf := c.fnByID[cid]
						if cf == nil {
							continue
						}
						pOff := 0
						if len(cf.Params) > 0 && cf.Params[0].Name == "this" {
							pOff = 1
						}
						for i, a := range e.Args {
							if a == nil || i+pOff >= len(cf.Params) {
								continue
							}
							pname := cf.Params[i+pOff].Name
							if pname == "" {
								continue
							}
							// Forward: container closures passed from caller into callee parameter.
							ct, cd := extractContClosures(hf.ID, a, 0)
							if addFnTargets(localContainerClosures, cf.ID, pname, ct) {
								changed = true
							}
							if cd && markLocalContDyn(cf.ID, pname) {
								changed = true
							}
							// Backward: closures pushed into callee's mutable container parameter flow back to caller's container arg.
							var backTgts []string
							for t := range localContainerClosures[cf.ID][pname] {
								backTgts = append(backTgts, t)
							}
							backDyn := localContainerDynamic[cf.ID][pname]
							if len(backTgts) > 0 || backDyn {
								if storeIntoContRecv(hf.ID, a, backTgts, backDyn, fromMethodOrCtor, 0) {
									changed = true
								}
							}
						}
					}
					if isUnknownCallee {
						for _, a := range e.Args {
							if a != nil && isMutableContainerType(a.Type) {
								if storeIntoContRecv(hf.ID, a, nil, true, fromMethodOrCtor, 0) {
									changed = true
								}
							}
						}
					}
				}
			})
		}
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				walkHirExpr(g.InitExpr, func(e *tsfgHirExpr) {
					if e.Kind == "prop_set" && e.Name != "" && e.Right != nil {
						ownerType := e.OwnerType
						if ownerType == "" && e.Receiver != nil {
							ownerType = e.Receiver.Type
						}
						recordFieldClosure("", ownerType, e.Name, e.Right, true)
					} else if e.Kind == "object_lit" && e.Type != "" {
						for _, p := range e.Props {
							recordFieldClosure("", e.Type, p.Key, p.Value, true)
						}
					}
				})
			}
		}
		if !changed {
			break
		}
	}

	return &tsfgFieldClosureIndex{
		c:                       c,
		subclasses:              subclasses,
		implToSupertypes:        implToSupertypes,
		fieldClosureTargets:     fieldClosureTargets,
		fieldClosureDynamic:     fieldClosureDynamic,
		fieldMutatedOutsideCtor: fieldMutatedOutsideCtor,
		fieldContainerClosures:  fieldContainerClosures,
		fieldContainerDynamic:   fieldContainerDynamic,
		globalClosureTargets:    globalClosureTargets,
		globalClosureDynamic:    globalClosureDynamic,
		globalThisDyn:           globalThisDyn,
		globalContainerClosures: globalContainerClosures,
		globalContainerDynamic:  globalContainerDynamic,
		globalContainerThisDyn:  globalContainerThisDyn,
		localContainerClosures:  localContainerClosures,
		localContainerDynamic:   localContainerDynamic,
		resolveFnVal:            resolveFnVal,
		extractContClosures:     extractContClosures,
	}
}

func (c *hirCompiler) finalizeProgram(rootPath string) *tsfgHirProgram {
	// 1. Populate implementing concrete classes on every interface (enables full N-class polymorphic dispatch!)
	for _, td := range c.types {
		c.ensureTypePopulated(td)
	}
	c.checkValuePlaneLayoutCycles()
	c.populateInterfaceImplementors()

	// 1a. Collect closure/fn_ref targets assigned into function-typed class, supertype, object-literal fields,
	//     and mutable globals, and synthesize real vtable bridge methods whenever an implementing class or
	//     struct_lit satisfies an interface method via a closure field (`m = (x) => ...`, `{ m: (x) => ... }`)
	//     or a closure-returning getter (`get m(): (x) => ...`)!
	fieldIdx := c.buildFieldClosureIndex()
	collectSubtree := fieldIdx.collectSubtree
	globalClosureTargets := fieldIdx.globalClosureTargets
	collectClosureTargetsForTypeField := fieldIdx.collectForBridge
	collectGetterReturnClosures := func(getterFn *tsfgHirFunction) []string {
		if getterFn == nil {
			return nil
		}
		seen := map[string]bool{}
		var out []string
		add := func(id string) {
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		localBindings := map[string][]*tsfgHirExpr{}
		walkHirStmts(getterFn.Body, func(st *tsfgHirStmt) {
			if st.Kind == "var" && st.Name != "" && st.Expr != nil {
				localBindings[st.Name] = append(localBindings[st.Name], st.Expr)
			}
			if st.Kind == "expr" && st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Left != nil && st.Expr.Left.Kind == "local" && st.Expr.Right != nil {
				localBindings[st.Expr.Left.Name] = append(localBindings[st.Expr.Left.Name], st.Expr.Right)
			}
		}, nil)
		visitedLocals := map[string]bool{}
		var walkRetExpr func(e *tsfgHirExpr, depth int)
		walkRetExpr = func(e *tsfgHirExpr, depth int) {
			if e == nil || depth > 12 {
				return
			}
			switch e.Kind {
			case "closure", "fn_ref":
				if e.Target != "" {
					add(e.Target)
				}
			case "global":
				if e.Target != "" {
					for tgt := range globalClosureTargets[e.Target] {
						add(tgt)
					}
				}
			case "prop_get", "opt_prop":
				if e.OwnerType != "" && e.Name != "" {
					for _, arm := range splitUnionTopLevel(e.OwnerType) {
						if td := c.typeByID[arm]; td != nil {
							if td.Kind == "interface" || td.Kind == "struct_lit" {
								for _, implID := range td.ImplementingID {
									if implTD := c.typeByID[implID]; implTD != nil {
										targets, _ := collectClosureTargetsForTypeField(implTD, e.Name)
										for _, tgt := range targets {
											add(tgt)
										}
									}
								}
							}
							targets, _ := collectClosureTargetsForTypeField(td, e.Name)
							for _, tgt := range targets {
								add(tgt)
							}
						}
					}
				}
			case "local":
				if e.Name != "" && !visitedLocals[e.Name] {
					visitedLocals[e.Name] = true
					for _, bound := range localBindings[e.Name] {
						walkRetExpr(bound, depth+1)
					}
				}
			case "seq":
				if len(e.Args) > 0 {
					walkRetExpr(e.Args[len(e.Args)-1], depth+1)
				}
			}
			walkRetExpr(e.Cond, depth+1)
			walkRetExpr(e.Then, depth+1)
			walkRetExpr(e.Else, depth+1)
			walkRetExpr(e.Left, depth+1)
			walkRetExpr(e.Right, depth+1)
		}
		walkHirStmts(getterFn.Body, func(st *tsfgHirStmt) {
			if st.Kind == "return" {
				walkRetExpr(st.Expr, 0)
			}
		}, nil)
		sort.Strings(out)
		return out
	}
	for _, td := range c.types {
		if td.Kind != "interface" && td.Kind != "struct_lit" {
			continue
		}
		for _, m := range td.Methods {
			if m.Kind != "method" {
				continue
			}
			for _, implID := range td.ImplementingID {
				implTD := c.typeByID[implID]
				if implTD == nil || c.findMethod(implTD, m.Name, "method") != nil {
					continue
				}
				found, fType, fIdx, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(implTD, m.Name)
				if !found || hasNonCallable || hasUnknown || len(arms) == 0 {
					continue
				}
				pTypes, rType := arms[0].params, arms[0].ret
				if len(arms) > 1 {
					if mp, mr := c.resolveMethodSlotSig(m); len(mp) > 0 || (mr != "" && mr != "unknown") {
						pTypes, rType = mp, mr
					}
				}
				isOptBridge := m.Optional && hasNullish
				bridgeRet := rType
				if isOptBridge && rType != "void" && rType != "" {
					bridgeRet = addUndefinedUnion(rType)
				}
				bridgeID := fmt.Sprintf("method:%s:%s#%s$bridge", implTD.ModulePath, implTD.Name, m.Name)
				if existing := c.fnByID[bridgeID]; existing == nil {
					params := make([]tsfgHirParam, 0, 1+len(pTypes))
					params = append(params, tsfgHirParam{Name: "this", Type: implTD.ID, Span: implTD.Span})
					callArgs := make([]*tsfgHirExpr, 0, len(pTypes))
					for pi, pt := range pTypes {
						pname := fmt.Sprintf("p%d", pi)
						params = append(params, tsfgHirParam{Name: pname, Type: pt, Span: implTD.Span})
						callArgs = append(callArgs, &tsfgHirExpr{Kind: "local", Type: pt, Name: pname, Span: implTD.Span})
					}
					var calleeExpr *tsfgHirExpr
					var directCalls []string
					var isDynamic bool
					if fIdx >= 0 {
						calleeExpr = &tsfgHirExpr{
							Kind: "prop_get", Type: fType, Name: m.Name, OwnerType: implTD.ID, FieldIndex: fIdx,
							Receiver: &tsfgHirExpr{Kind: "this", Type: implTD.ID, Span: implTD.Span}, Span: implTD.Span,
						}
						directCalls, isDynamic = collectClosureTargetsForTypeField(implTD, m.Name)
						if len(arms) > 1 {
							isDynamic = true
						}
					} else {
						calleeExpr = &tsfgHirExpr{
							Kind: "method_call", Type: fType, Name: m.Name, Target: getterSlot.FunctionID,
							OwnerType: implTD.ID, VtableSlot: getterSlot.VtableSlot,
							Receiver: &tsfgHirExpr{Kind: "this", Type: implTD.ID, Span: implTD.Span}, Span: implTD.Span,
						}
						isDynamic = true
						seenDC := map[string]bool{}
						if getterSlot.FunctionID != "" {
							seenDC[getterSlot.FunctionID] = true
							directCalls = append(directCalls, getterSlot.FunctionID)
							for _, tgt := range collectGetterReturnClosures(c.fnByID[getterSlot.FunctionID]) {
								if !seenDC[tgt] {
									seenDC[tgt] = true
									directCalls = append(directCalls, tgt)
								}
							}
						}
						sort.Strings(directCalls)
					}
					callKind := "call_indirect"
					if isOptBridge {
						callKind = "opt_call"
					}
					callExpr := &tsfgHirExpr{
						Kind: callKind, Type: bridgeRet, Receiver: calleeExpr, Args: callArgs, Optional: isOptBridge, Span: implTD.Span,
					}
					var body []tsfgHirStmt
					if bridgeRet == "void" || bridgeRet == "" {
						body = []tsfgHirStmt{{Kind: "expr", Expr: callExpr, Span: implTD.Span}}
					} else {
						body = []tsfgHirStmt{{Kind: "return", Expr: callExpr, Span: implTD.Span}}
					}
					effects := []string{"managed_ref"}
					if isDynamic || len(directCalls) != 1 {
						effects = append(effects, "indirect_call")
					}
					sort.Strings(effects)
					sigP := make([]string, len(params))
					for si, sp := range params {
						sigP[si] = sp.Type
					}
					sigKey := fmt.Sprintf("%s(%s)->%s", implTD.Name+"#"+m.Name, strings.Join(sigP, ","), bridgeRet)
					bridgeFn := &tsfgHirFunction{
						ID:                bridgeID,
						Name:              implTD.Name + "#" + m.Name,
						Kind:              "method",
						ModulePath:        implTD.ModulePath,
						OwnerClass:        implTD.ID,
						Params:            params,
						ReturnType:        bridgeRet,
						SignatureKey:      sigKey,
						SignatureHash:     sha256Prefixed("tsfg.sig.v1\x00", sigKey),
						CaptureLayoutHash: sha256Prefixed("tsfg.capture.v1\x00top-level:0"),
						Body:              body,
						DirectCalls:       directCalls,
						Effects:           effects,
						Span:              implTD.Span,
					}
					c.fnByID[bridgeID] = bridgeFn
					c.functions = append(c.functions, bridgeFn)
				}
				implTD.Methods = append(implTD.Methods, tsfgHirMethodSlot{
					Name:       m.Name,
					FunctionID: bridgeID,
					Kind:       "method",
					VtableSlot: nextVtableSlotFor(implTD),
					Optional:   isOptBridge,
					ParamTypes: pTypes,
					ReturnType: rType,
				})
			}
		}
	}
	c.checkReadonlyMethodMutations(fieldIdx)
	c.checkSpanBorrowSafety()

	// 1b. Expand polymorphic interface & virtual subclass dispatch edges into DirectCalls for sound ADR-0018 effect propagation!
	for _, hf := range c.functions {
		callSet := map[string]bool{}
		for _, dc := range hf.DirectCalls {
			callSet[dc] = true
		}
		var walkExpr func(e *tsfgHirExpr)
		walkExpr = func(e *tsfgHirExpr) {
			if e == nil {
				return
			}
			if (e.Kind == "call_indirect" || e.Kind == "opt_call") && e.Receiver != nil {
				if e.Receiver.Kind == "global" {
					for tgt := range globalClosureTargets[e.Receiver.Target] {
						callSet[tgt] = true
					}
				} else if e.Receiver.Kind == "method_call" && e.Receiver.Target != "" {
					for _, tgt := range collectGetterReturnClosures(c.fnByID[e.Receiver.Target]) {
						callSet[tgt] = true
					}
				} else if (e.Receiver.Kind == "prop_get" || e.Receiver.Kind == "opt_prop") && e.Receiver.OwnerType != "" && e.Receiver.Name != "" {
					for _, arm := range splitUnionTopLevel(e.Receiver.OwnerType) {
						td := c.typeByID[arm]
						if td == nil {
							continue
						}
						if td.Kind == "interface" || td.Kind == "struct_lit" {
							for _, implID := range td.ImplementingID {
								if implTD := c.typeByID[implID]; implTD != nil {
									targets, _ := collectClosureTargetsForTypeField(implTD, e.Receiver.Name)
									for _, tgt := range targets {
										callSet[tgt] = true
									}
								}
							}
						}
						targets, _ := collectClosureTargetsForTypeField(td, e.Receiver.Name)
						for _, tgt := range targets {
							callSet[tgt] = true
						}
					}
				}
			}
			expandOwnerAccess := func(ownerType, memberName string, mkinds []string) {
				if ownerType == "" || memberName == "" {
					return
				}
				for _, part := range splitUnionTopLevel(ownerType) {
					td := c.typeByID[part]
					if td == nil {
						continue
					}
					if td.Kind == "interface" || td.Kind == "struct_lit" {
						for _, implID := range td.ImplementingID {
							if implTD := c.typeByID[implID]; implTD != nil {
								for _, mkind := range mkinds {
									if ms := c.findMethod(implTD, memberName, mkind); ms != nil && ms.FunctionID != "" {
										callSet[ms.FunctionID] = true
									}
								}
							}
						}
					} else if td.Kind == "class" {
						for _, mkind := range mkinds {
							if ms := c.findMethod(td, memberName, mkind); ms != nil && ms.FunctionID != "" {
								callSet[ms.FunctionID] = true
							}
						}
						var subs []*tsfgHirTypeDecl
						collectSubtree(td.ID, &subs)
						for _, sub := range subs {
							for _, mkind := range mkinds {
								if ms := c.findMethod(sub, memberName, mkind); ms != nil && ms.FunctionID != "" {
									callSet[ms.FunctionID] = true
								}
							}
						}
					}
				}
			}
			if (e.Kind == "method_call" || e.Kind == "prop_get" || e.Kind == "opt_prop" || e.Kind == "prop_set") && e.OwnerType != "" && e.Name != "" {
				mkinds := []string{"method", "getter", "setter"}
				if e.Kind == "prop_get" || e.Kind == "opt_prop" {
					mkinds = []string{"getter"}
				} else if e.Kind == "prop_set" {
					if e.Op != "" && e.Op != "=" {
						mkinds = []string{"getter", "setter"}
					} else {
						mkinds = []string{"setter"}
					}
				}
				expandOwnerAccess(e.OwnerType, e.Name, mkinds)
			}
			if e.Kind == "unary" && (e.Op == "++" || e.Op == "--") && e.Left != nil && e.Left.Kind == "prop_get" {
				expandOwnerAccess(e.Left.OwnerType, e.Left.Name, []string{"getter", "setter"})
			}
		}
		walkHirStmts(hf.Body, nil, walkExpr)
		if len(callSet) > len(hf.DirectCalls) {
			hf.DirectCalls = hf.DirectCalls[:0]
			for dc := range callSet {
				hf.DirectCalls = append(hf.DirectCalls, dc)
			}
			sort.Strings(hf.DirectCalls)
		}
	}

	// 2. Transitive fixed-point effect propagation across ALL functions, methods, AND closures (ADR-0018)!
	effSets := map[string]map[string]bool{}
	for id, hf := range c.fnByID {
		if strings.HasPrefix(id, "extern:") {
			effSets[id] = map[string]bool{"host_call": true}
		} else if hf != nil && len(hf.Effects) > 0 {
			s := map[string]bool{}
			for _, e := range hf.Effects {
				s[e] = true
			}
			effSets[id] = s
		}
	}
	for _, hf := range c.functions {
		s := map[string]bool{}
		for _, e := range hf.Effects {
			s[e] = true
		}
		effSets[hf.ID] = s
		for _, dc := range hf.DirectCalls {
			if strings.HasPrefix(dc, "extern:") {
				s["host_call"] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for _, hf := range c.functions {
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
	for _, hf := range c.functions {
		var list []string
		for e := range effSets[hf.ID] {
			list = append(list, e)
		}
		sort.Strings(list)
		hf.Effects = list
		key := "pure"
		if len(list) > 0 {
			key = strings.Join(list, ",")
		}
		hf.EffectHash = sha256Prefixed("tsfg.effect.v1\x00", key)

		// 2b. Enforce transitive R10 `@system`, R11 `@gpu_kernel`, and R04 `@abi` effect & contract legality!
		if hf.Kind == "ecs_system" || hf.Kind == "gpu_kernel" {
			code := "r10-kernel-illegal-effect"
			rule := "r01-kernel"
			tag := "@system"
			if hf.Kind == "gpu_kernel" {
				code = "r11-gpu-illegal-effect"
				rule = "r01-gpu"
				tag = "@gpu_kernel"
				if hf.ReturnType != "" && hf.ReturnType != "void" {
					c.appendDiag(tsfgHirDiagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@gpu_kernel '%s' must return void, got '%s'", hf.Name, hf.ReturnType),
						Span:     hf.Span,
					})
				}
				// Reject direct and transitive mutual recursion reachable from `@gpu_kernel` (SPIR-V/WGSL forbids recursion).
				visState := map[string]int{}
				hasCycle := false
				var checkGpuCycle func(id string)
				checkGpuCycle = func(id string) {
					if hasCycle {
						return
					}
					visState[id] = 1
					if fb := c.fnBuilds[id]; fb != nil {
						for callee := range fb.directCalls {
							if visState[callee] == 1 {
								hasCycle = true
								return
							}
							if visState[callee] == 0 && c.fnBuilds[callee] != nil {
								checkGpuCycle(callee)
							}
						}
					}
					visState[id] = 2
				}
				checkGpuCycle(hf.ID)
				if hasCycle {
					c.appendDiag(tsfgHirDiagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@gpu_kernel '%s' forbids recursive calls (directly or via transitive callee)", hf.Name),
						Span:     hf.Span,
					})
				}
			} else if hf.ReturnType != "" && hf.ReturnType != "void" && !c.isValuePlaneType(hf.ReturnType) {
				c.appendDiag(tsfgHirDiagnostic{
					Code:     code,
					RuleID:   rule,
					Phase:    "semantic",
					Severity: "error",
					Message:  fmt.Sprintf("@system '%s' cannot return managed type '%s'", hf.Name, hf.ReturnType),
					Span:     hf.Span,
				})
			}
			for _, eff := range hf.Effects {
				illegal := eff == "throw" || eff == "try_stmt" || eff == "alloc" || eff == "await" || eff == "indirect_call" || eff == "host_call" || eff == "managed_ref" || strings.HasPrefix(eff, "write:")
				if hf.Kind == "gpu_kernel" && strings.HasPrefix(eff, "read:") {
					illegal = true
				}
				if illegal {
					c.appendDiag(tsfgHirDiagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("%s '%s' forbids effect '%s' (directly or via transitive callee)", tag, hf.Name, eff),
						Span:     hf.Span,
					})
				}
			}
		} else if fb := c.fnBuilds[hf.ID]; fb != nil && fb.effects["await"] {
			c.appendDiag(tsfgHirDiagnostic{
				Code:     "r01-unsupported-async",
				RuleID:   "r01-statements",
				Phase:    "semantic",
				Severity: "error",
				Message:  fmt.Sprintf("async/await in '%s' is not supported in tsfg", hf.Name),
				Span:     hf.Span,
			})
		}
		if hf.IsAbi {
			if hf.ReturnType != "" && hf.ReturnType != "void" && !c.isAbiSafeType(hf.ReturnType) {
				c.appendDiag(tsfgHirDiagnostic{
					Code:     "r04-abi-illegal-type",
					RuleID:   "r04-abi",
					Phase:    "types",
					Severity: "error",
					Message:  fmt.Sprintf("@abi function '%s' cannot return non-ABI-safe type '%s'", hf.Name, hf.ReturnType),
					Span:     hf.Span,
				})
			}
			for _, eff := range hf.Effects {
				if eff == "throw" || eff == "await" || eff == "indirect_call" {
					c.appendDiag(tsfgHirDiagnostic{
						Code:     "r04-abi-illegal-effect",
						RuleID:   "r04-abi",
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@abi function '%s' forbids effect '%s' (directly or via transitive callee)", hf.Name, eff),
						Span:     hf.Span,
					})
				}
			}
		}
	}

	// 3. Topological module initialization order (dependencies before importers)
	var initOrder []string
	visited := map[string]bool{}
	var visitMod func(p string)
	visitMod = func(p string) {
		if visited[p] {
			return
		}
		visited[p] = true
		if m := c.moduleByPth[p]; m != nil {
			for _, imp := range m.Imports {
				visitMod(imp)
			}
			initOrder = append(initOrder, m.InitFnID)
		}
	}
	for _, m := range c.modules {
		visitMod(m.Path)
	}

	// 3b. Strip compile-time-only `const C = Class` aliases from runtime globals and re-index SlotIndex.
	filteredGlobals := make([]*tsfgHirGlobal, 0, len(c.globals))
	strippedGlobalIDs := map[string]bool{}
	oldToNewSlot := make(map[int]int, len(c.globals))
	for _, g := range c.globals {
		oldSlot := g.SlotIndex
		if decl := c.globalDeclByID[g.ID]; decl != nil && decl.Kind == ast.KindVariableDeclaration &&
			decl.Parent != nil && decl.Parent.Kind == ast.KindVariableDeclarationList &&
			decl.Parent.Flags&ast.NodeFlagsConst != 0 &&
			c.resolveStaticClassAliasSym(decl.AsVariableDeclaration().Initializer, 0) != nil {
			strippedGlobalIDs[g.ID] = true
			continue
		}
		g.SlotIndex = len(filteredGlobals)
		oldToNewSlot[oldSlot] = g.SlotIndex
		filteredGlobals = append(filteredGlobals, g)
	}
	c.globals = filteredGlobals
	if len(strippedGlobalIDs) > 0 {
		for _, m := range c.modules {
			for expName, expID := range m.Exports {
				if strippedGlobalIDs[expID] {
					delete(m.Exports, expName)
				}
			}
		}
		for _, td := range c.types {
			for i := range td.StaticFields {
				if newIdx, ok := oldToNewSlot[td.StaticFields[i].Index]; ok {
					td.StaticFields[i].Index = newIdx
				}
			}
		}
	}

	// 4. Static Schema Hash covering BOTH globals AND class/value/component field layouts!
	var schemaParts []string
	for _, g := range c.globals {
		kind := "const"
		if g.Mutable {
			kind = "let"
		}
		schemaParts = append(schemaParts, fmt.Sprintf("g:%s:%s:%s:%s", g.ModulePath, kind, g.Name, g.Type))
	}
	for _, td := range c.types {
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" {
			schemaParts = append(schemaParts, fmt.Sprintf("t:%s:%s", td.ID, td.LayoutHash))
		}
	}
	sort.Strings(schemaParts)
	staticSchemaKey := strings.Join(schemaParts, ";")
	staticSchemaHash := sha256Prefixed("tsfg.static-schema.v2\x00", staticSchemaKey)

	// 5. ABI Hash covering target + exported/ABI function signatures & ABI type layouts
	var abiParts []string
	abiParts = append(abiParts, "target:"+c.target)
	for _, td := range c.types {
		if td.IsAbi || td.Kind == "value" || td.Kind == "component" {
			abiParts = append(abiParts, "type:"+td.Name+":"+td.LayoutHash)
		}
	}
	for _, hf := range c.functions {
		if hf.Exported || hf.IsAbi {
			abiParts = append(abiParts, "fn:"+hf.SignatureKey)
		}
	}
	sort.Strings(abiParts)
	abiHash := sha256Prefixed("tsfg.abi.v1\x00", strings.Join(abiParts, ";"))

	rootExports := map[string]string{}
	rootMod := c.moduleByPth[rootPath]
	if rootMod == nil && isWindowsDrivePath(rootPath) {
		for k, m := range c.moduleByPth {
			if strings.EqualFold(k, rootPath) {
				rootMod = m
				break
			}
		}
	}
	if rootMod != nil {
		for k, v := range rootMod.Exports {
			rootExports[k] = v
		}
	}

	modulesOut := make([]tsfgHirModule, len(c.modules))
	for i, m := range c.modules {
		modulesOut[i] = *m
	}
	typesOut := make([]tsfgHirTypeDecl, len(c.types))
	for i, td := range c.types {
		typesOut[i] = *td
	}
	globalsOut := make([]tsfgHirGlobal, len(c.globals))
	for i, g := range c.globals {
		globalsOut[i] = *g
	}
	funcsOut := make([]tsfgHirFunction, len(c.functions))
	for i, f := range c.functions {
		funcsOut[i] = *f
	}

	return &tsfgHirProgram{
		SchemaVersion:    "tsfg.hir.v1",
		Target:           c.target,
		RootFile:         rootPath,
		Modules:          modulesOut,
		InitOrder:        initOrder,
		Types:            typesOut,
		Globals:          globalsOut,
		Functions:        funcsOut,
		Exports:          rootExports,
		StaticSchemaKey:  staticSchemaKey,
		StaticSchemaHash: staticSchemaHash,
		AbiHash:          abiHash,
	}
}

func (c *hirCompiler) structurallyImplements(cand, iface *tsfgHirTypeDecl) bool {
	if len(iface.Fields) == 0 && len(iface.Methods) == 0 {
		return false
	}
	if !c.typeStructurallyHasShape(cand, iface) {
		return false
	}
	for _, f := range iface.Fields {
		if f.Optional || f.Readonly {
			continue
		}
		fIdx := findFieldIndex(cand, f.Name)
		if fIdx >= 0 {
			if cand.Fields[fIdx].Readonly {
				return false
			}
		} else if c.findMethod(cand, f.Name, "setter") == nil {
			return false
		}
	}
	return true
}

type tsfgReadonlyMutAnalysis struct {
	c                    *hirCompiler
	mutatesThis          map[string]bool
	returnEscapesMutable map[string]bool
	thisMethodCallsSet   map[string]map[string]bool
	thisVirtualCallsSet  map[string]map[string]bool
	subclasses           map[string][]*tsfgHirTypeDecl
	collectFieldClosures func(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool)
	fieldIdx             *tsfgFieldClosureIndex
	isDeepReadonly       func(ty string) bool
}

func (a *tsfgReadonlyMutAnalysis) containerFieldClosureMutatesOnBase(baseTD *tsfgHirTypeDecl, propName string) bool {
	return a.containerFieldClosureMutatesOnBaseView(baseTD, propName, false)
}

func (a *tsfgReadonlyMutAnalysis) containerFieldClosureMutatesOnBaseView(baseTD *tsfgHirTypeDecl, propName string, deepView bool) bool {
	if baseTD == nil || a.fieldIdx == nil {
		return false
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	for _, dtd := range dynTypes {
		targets, isDyn := a.fieldIdx.collectContainerClosuresForReadonly(dtd, propName)
		if isDyn {
			return true
		}
		seeds = append(seeds, targets...)
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

func (a *tsfgReadonlyMutAnalysis) possibleDynTypes(rootTD *tsfgHirTypeDecl) []*tsfgHirTypeDecl {
	var out []*tsfgHirTypeDecl
	visited := map[string]bool{}
	var walk func(td *tsfgHirTypeDecl)
	walk = func(td *tsfgHirTypeDecl) {
		if td == nil || visited[td.ID] {
			return
		}
		visited[td.ID] = true
		out = append(out, td)
		for _, sub := range a.subclasses[td.ID] {
			walk(sub)
		}
		if td.Kind == "interface" || td.Kind == "struct_lit" {
			for _, implID := range td.ImplementingID {
				walk(a.c.typeByID[implID])
			}
		}
	}
	walk(rootTD)
	return out
}

func (a *tsfgReadonlyMutAnalysis) fnSetMutatesForDynTypes(seeds []string, dynTypes []*tsfgHirTypeDecl, deepView bool) bool {
	visited := map[string]bool{}
	queue := make([]string, 0, len(seeds))
	push := func(id string) {
		if id != "" && !visited[id] {
			visited[id] = true
			queue = append(queue, id)
		}
	}
	for _, s := range seeds {
		push(s)
	}
	for len(queue) > 0 {
		fnID := queue[0]
		queue = queue[1:]
		if a.mutatesThis[fnID] || (!deepView && a.returnEscapesMutable[fnID]) {
			return true
		}
		for cid := range a.thisMethodCallsSet[fnID] {
			push(cid)
		}
		for virtName := range a.thisVirtualCallsSet[fnID] {
			for _, dtd := range dynTypes {
				if ms := a.c.findMethod(dtd, virtName, "method"); ms != nil {
					push(ms.FunctionID)
				}
				if gs := a.c.findMethod(dtd, virtName, "getter"); gs != nil {
					push(gs.FunctionID)
				}
			}
		}
	}
	return false
}

func (a *tsfgReadonlyMutAnalysis) methodMutatesOnBase(baseTD *tsfgHirTypeDecl, methodName, targetID string) bool {
	return a.methodMutatesOnBaseView(baseTD, methodName, targetID, false)
}

func (a *tsfgReadonlyMutAnalysis) methodMutatesOnBaseView(baseTD *tsfgHirTypeDecl, methodName, targetID string, deepView bool) bool {
	if targetID != "" {
		if tf := a.c.fnByID[targetID]; tf != nil && tf.Kind == "setter" {
			return true
		}
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	if targetID != "" {
		seeds = append(seeds, targetID)
	}
	hasUnimplemented := false
	for _, dtd := range dynTypes {
		if ms := a.c.findMethod(dtd, methodName, "method"); ms != nil {
			if ms.FunctionID != "" {
				seeds = append(seeds, ms.FunctionID)
			} else {
				hasUnimplemented = true
			}
		}
		if gs := a.c.findMethod(dtd, methodName, "getter"); gs != nil {
			if gs.FunctionID != "" {
				seeds = append(seeds, gs.FunctionID)
			} else {
				hasUnimplemented = true
			}
		}
	}
	if len(seeds) == 0 && hasUnimplemented {
		return true
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

func (a *tsfgReadonlyMutAnalysis) fieldClosureMutatesOnBase(baseTD *tsfgHirTypeDecl, propName string) bool {
	return a.fieldClosureMutatesOnBaseView(baseTD, propName, false)
}

func (a *tsfgReadonlyMutAnalysis) fieldClosureMutatesOnBaseView(baseTD *tsfgHirTypeDecl, propName string, deepView bool) bool {
	if baseTD == nil || a.collectFieldClosures == nil {
		return false
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	for _, dtd := range dynTypes {
		targets, isDyn := a.collectFieldClosures(dtd, propName)
		if isDyn {
			return true
		}
		seeds = append(seeds, targets...)
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

func walkHirExpr(e *tsfgHirExpr, fn func(*tsfgHirExpr)) {
	if e == nil || fn == nil {
		return
	}
	fn(e)
	walkHirExpr(e.Left, fn)
	walkHirExpr(e.Right, fn)
	walkHirExpr(e.Cond, fn)
	walkHirExpr(e.Then, fn)
	walkHirExpr(e.Else, fn)
	walkHirExpr(e.Receiver, fn)
	for _, a := range e.Args {
		walkHirExpr(a, fn)
	}
	for _, p := range e.Props {
		walkHirExpr(p.Value, fn)
	}
}

func walkHirStmts(stmts []tsfgHirStmt, onStmt func(*tsfgHirStmt), onExpr func(*tsfgHirExpr)) {
	for i := range stmts {
		st := &stmts[i]
		if onStmt != nil {
			onStmt(st)
		}
		if onExpr != nil {
			walkHirExpr(st.Expr, onExpr)
			walkHirExpr(st.Cond, onExpr)
			walkHirExpr(st.Update, onExpr)
		}
		if st.Init != nil {
			walkHirStmts([]tsfgHirStmt{*st.Init}, onStmt, onExpr)
		}
		walkHirStmts(st.Then, onStmt, onExpr)
		walkHirStmts(st.Else, onStmt, onExpr)
		walkHirStmts(st.Body, onStmt, onExpr)
		walkHirStmts(st.CatchBody, onStmt, onExpr)
		walkHirStmts(st.Finally, onStmt, onExpr)
		for ci := range st.Cases {
			if onExpr != nil {
				walkHirExpr(st.Cases[ci].Test, onExpr)
			}
			walkHirStmts(st.Cases[ci].Body, onStmt, onExpr)
		}
	}
}

// buildReadonlyMutationAnalysis runs the shared field-closure index + readonly mutation fixed-point
// analysis for LSP completion filtering without running full finalizeProgram hashing.
func (c *hirCompiler) buildReadonlyMutationAnalysis() *tsfgReadonlyMutAnalysis {
	c.populateInterfaceImplementors()
	fieldIdx := c.buildFieldClosureIndex()
	return c.analyzeReadonlyMutations(fieldIdx)
}

func (c *hirCompiler) analyzeReadonlyMutations(fieldIdx *tsfgFieldClosureIndex) *tsfgReadonlyMutAnalysis {
	var collectFieldClosures func(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool)
	var resolveReturnFnVal func(fnID string, e *tsfgHirExpr, depth int) ([]string, bool)
	if fieldIdx != nil {
		collectFieldClosures = fieldIdx.collectForReadonly
		resolveReturnFnVal = fieldIdx.resolveFnVal
	}
	// Identify all instance methods and `this`-capturing (or `this`-alias / `this`-field-alias capturing) closures
	// that directly or transitively mutate `this` (including via ternaries, logical/nullish/seq/non_null wrappers,
	// containers/destructuring, `for..of`, `new Wrap(this)`, `mutSpan(this.xs, ...)`, local aliases to `this.<field>`
	// containers, container mutator ops `arr_op`/`map_op`/`set_op`, arrow-field calls `this.cb()`, virtual overrides,
	// getters, arbitrary-depth nested closures, or escaping `this` into non-readonly or mixed unions).
	mutatesThis := map[string]bool{}
	returnEscapesMutable := map[string]bool{}
	thisMethodCallsSet := map[string]map[string]bool{}
	thisVirtualCallsSet := map[string]map[string]bool{}
	thisAliasesByFn := map[string]map[string]bool{}
	thisContainersByFn := map[string]map[string]bool{}
	thisFieldAliasesByFn := map[string]map[string]bool{}
	thisClosureAliasesByFn := map[string]map[string]map[string]bool{}
	thisDynClosureAliasesByFn := map[string]map[string]bool{}
	thisContClosureAliasesByFn := map[string]map[string]map[string]bool{}
	thisDynContClosureAliasesByFn := map[string]map[string]bool{}
	thisEnvVarsByFn := map[string]map[string]bool{}
	thisGlobalAliasesByFn := map[string]map[string]bool{}
	thisGlobalContainersByFn := map[string]map[string]bool{}
	thisContainerEnvByFn := map[string]map[string]bool{}
	thisFieldEnvByFn := map[string]map[string]bool{}
	thisClosureEnvByFn := map[string]map[string]map[string]bool{}
	thisDynClosureEnvByFn := map[string]map[string]bool{}
	thisContClosureEnvByFn := map[string]map[string]map[string]bool{}
	thisDynContClosureEnvByFn := map[string]map[string]bool{}
	closureParent := map[string]string{}
	objLitClosures := map[string]map[string]bool{}
	for _, hf := range c.functions {
		walkHirStmts(hf.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}
	ownerFrameForEnvVar := func(fnID string, envDepth int) string {
		ownerID, _ := c.resolveEnvVarOwnerFrame(fnID, envDepth, closureParent)
		return ownerID
	}
	addObjFnSet := func(m map[string]map[string]bool, key string, fns []string) bool {
		if key == "" || len(fns) == 0 {
			return false
		}
		if m[key] == nil {
			m[key] = map[string]bool{}
		}
		changed := false
		for _, fnID := range fns {
			if fnID != "" && !m[key][fnID] {
				m[key][fnID] = true
				changed = true
			}
		}
		return changed
	}
	mapKeys := func(m map[string]bool) []string {
		if len(m) == 0 {
			return nil
		}
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	ensureFnObjMap := func(root map[string]map[string]map[string]bool, fnID string) map[string]map[string]bool {
		if root[fnID] == nil {
			root[fnID] = map[string]map[string]bool{}
		}
		return root[fnID]
	}

	// Pre-resolve closure/fn_ref values held in local/env_var/global bindings (e.g. `const mutFn = () => ...; box = { inc: mutFn }`).
	fnValTargetsByFn := map[string]map[string]map[string]bool{}
	globalFnValTargets := map[string]map[string]bool{}
	var resolveExprFnTargets func(fnID string, e *tsfgHirExpr, depth int) []string
	resolveExprFnTargets = func(fnID string, e *tsfgHirExpr, depth int) []string {
		if e == nil || depth > 12 {
			return nil
		}
		switch e.Kind {
		case "closure", "fn_ref":
			if e.Target != "" {
				return []string{e.Target}
			}
		case "local":
			if fnID != "" {
				return mapKeys(fnValTargetsByFn[fnID][e.Name])
			}
		case "env_var":
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				return mapKeys(fnValTargetsByFn[owner][e.Name])
			}
		case "global":
			return mapKeys(globalFnValTargets[e.Target])
		case "cast", "non_null":
			return resolveExprFnTargets(fnID, e.Left, depth+1)
		case "ternary":
			return append(resolveExprFnTargets(fnID, e.Then, depth+1), resolveExprFnTargets(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(resolveExprFnTargets(fnID, e.Left, depth+1), resolveExprFnTargets(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(resolveExprFnTargets(fnID, e.Left, depth+1), resolveExprFnTargets(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return resolveExprFnTargets(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		}
		return nil
	}
	for {
		changed := false
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				if addObjFnSet(globalFnValTargets, g.ID, resolveExprFnTargets("", g.InitExpr, 0)) {
					changed = true
				}
			}
		}
		for _, hf := range c.functions {
			walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, hf.ID), st.Name, resolveExprFnTargets(hf.ID, st.Expr, 0)) {
						changed = true
					}
				}
			}, func(e *tsfgHirExpr) {
				if e.Kind == "assign" && e.Left != nil && e.Right != nil {
					tgts := resolveExprFnTargets(hf.ID, e.Right, 0)
					switch e.Left.Kind {
					case "local":
						if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, hf.ID), e.Left.Name, tgts) {
							changed = true
						}
					case "env_var":
						owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, owner), e.Left.Name, tgts) {
							changed = true
						}
					case "global":
						if addObjFnSet(globalFnValTargets, e.Left.Target, tgts) {
							changed = true
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}

	extractAnyClosures := func(fnID string, e *tsfgHirExpr) []string {
		if e == nil {
			return nil
		}
		var out []string
		seen := map[string]bool{}
		for _, tgt := range resolveExprFnTargets(fnID, e, 0) {
			if tgt != "" && !seen[tgt] {
				seen[tgt] = true
				out = append(out, tgt)
			}
		}
		if fieldIdx != nil && fieldIdx.extractContClosures != nil {
			contTgts, _ := fieldIdx.extractContClosures(fnID, e, 0)
			for _, tgt := range contTgts {
				if tgt != "" && !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
		}
		return out
	}

	olAttachedFns := func(fnID string, ol *tsfgHirExpr) []string {
		if ol == nil || ol.Kind != "object_lit" {
			return nil
		}
		var fns []string
		seen := map[string]bool{}
		for _, p := range ol.Props {
			for _, tgt := range extractAnyClosures(fnID, p.Value) {
				if tgt != "" && !seen[tgt] {
					seen[tgt] = true
					fns = append(fns, tgt)
				}
			}
		}
		if td := c.typeByID[ol.Type]; td != nil {
			for _, ms := range td.Methods {
				if ms.FunctionID != "" && !seen[ms.FunctionID] {
					seen[ms.FunctionID] = true
					fns = append(fns, ms.FunctionID)
				}
			}
		}
		return fns
	}
	recordObjPropClosure := func(typeIDs []string, propName string, tgts []string) {
		for _, cid := range tgts {
			if cid == "" {
				continue
			}
			for _, tid := range typeIDs {
				if tid == "" {
					continue
				}
				if base := c.readonlyViewBase[tid]; base != "" {
					tid = base
				}
				k := tid + "#" + propName
				if objLitClosures[k] == nil {
					objLitClosures[k] = map[string]bool{}
				}
				objLitClosures[k][cid] = true
			}
		}
	}
	var registerObjLitClosures func(fnID, targetType string, rhs *tsfgHirExpr, depth int)
	registerObjLitClosures = func(fnID, targetType string, rhs *tsfgHirExpr, depth int) {
		if rhs == nil || depth > 16 {
			return
		}
		switch rhs.Kind {
		case "cast", "non_null":
			nextT := targetType
			if rhs.Kind == "cast" && rhs.Type != "" {
				registerObjLitClosures(fnID, rhs.Type, rhs.Left, depth+1)
			}
			registerObjLitClosures(fnID, nextT, rhs.Left, depth+1)
			return
		case "ternary":
			registerObjLitClosures(fnID, targetType, rhs.Then, depth+1)
			registerObjLitClosures(fnID, targetType, rhs.Else, depth+1)
			return
		case "nullish":
			registerObjLitClosures(fnID, targetType, rhs.Left, depth+1)
			registerObjLitClosures(fnID, targetType, rhs.Right, depth+1)
			return
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				registerObjLitClosures(fnID, targetType, rhs.Left, depth+1)
				registerObjLitClosures(fnID, targetType, rhs.Right, depth+1)
			}
			return
		case "seq":
			if len(rhs.Args) > 0 {
				registerObjLitClosures(fnID, targetType, rhs.Args[len(rhs.Args)-1], depth+1)
			}
			return
		case "tuple_lit":
			tupT := targetType
			if tupT == "" {
				tupT = rhs.Type
			}
			elems := parseTupleTypes(tupT)
			if len(elems) == 0 && rhs.Type != "" && rhs.Type != tupT {
				elems = parseTupleTypes(rhs.Type)
			}
			for i, a := range rhs.Args {
				elT := ""
				if i < len(elems) {
					elT = elems[i]
				}
				registerObjLitClosures(fnID, elT, a, depth+1)
			}
			return
		case "array_lit":
			arrT := targetType
			if arrT == "" {
				arrT = rhs.Type
			}
			elT, _, _ := parseArrayLikeElem(arrT)
			if elT == "" && rhs.Type != "" && rhs.Type != arrT {
				elT, _, _ = parseArrayLikeElem(rhs.Type)
			}
			for _, a := range rhs.Args {
				registerObjLitClosures(fnID, elT, a, depth+1)
			}
			return
		case "object_lit":
		default:
			return
		}
		var typeIDs []string
		if rhs.Type != "" {
			typeIDs = append(typeIDs, splitUnionTopLevel(rhs.Type)...)
		}
		if targetType != "" && targetType != rhs.Type {
			typeIDs = append(typeIDs, splitUnionTopLevel(targetType)...)
		}
		for _, p := range rhs.Props {
			if p.Value == nil {
				continue
			}
			if tgts := resolveExprFnTargets(fnID, p.Value, 0); len(tgts) > 0 {
				recordObjPropClosure(typeIDs, p.Key, tgts)
			} else {
				propTarget := ""
				for _, tid := range typeIDs {
					if td := c.typeByID[tid]; td != nil {
						if fi := findFieldIndex(td, p.Key); fi >= 0 {
							propTarget = td.Fields[fi].Type
							break
						}
					}
				}
				registerObjLitClosures(fnID, propTarget, p.Value, depth+1)
			}
		}
	}

	globalObjFns := map[string]map[string]bool{}
	globalContObjFns := map[string]map[string]bool{}
	rootRecvTarget := func(e *tsfgHirExpr) (localName string, globalID string) {
		for e != nil {
			switch e.Kind {
			case "local":
				return e.Name, ""
			case "env_var":
				if e.EnvDepth == 0 {
					return e.Name, ""
				}
				return "", ""
			case "global":
				return "", e.Target
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				e = e.Receiver
			case "cast", "non_null":
				e = e.Left
			default:
				return "", ""
			}
		}
		return "", ""
	}
	extractGlobalObjFns := func(e *tsfgHirExpr) (direct []string, cont []string) {
		var walkDirect func(ex *tsfgHirExpr, depth int)
		var walkCont func(ex *tsfgHirExpr, depth int)
		walkDirect = func(ex *tsfgHirExpr, depth int) {
			if ex == nil || depth > 16 {
				return
			}
			switch ex.Kind {
			case "object_lit":
				direct = append(direct, olAttachedFns("", ex)...)
			case "global":
				direct = append(direct, mapKeys(globalObjFns[ex.Target])...)
			case "cast", "non_null":
				walkDirect(ex.Left, depth+1)
			case "ternary":
				walkDirect(ex.Then, depth+1)
				walkDirect(ex.Else, depth+1)
			case "nullish":
				walkDirect(ex.Left, depth+1)
				walkDirect(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkDirect(ex.Left, depth+1)
					walkDirect(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkDirect(ex.Args[len(ex.Args)-1], depth+1)
				}
			case "prop_get", "opt_prop", "elem_get", "opt_elem":
				walkCont(ex.Receiver, depth+1)
			}
		}
		walkCont = func(ex *tsfgHirExpr, depth int) {
			if ex == nil || depth > 16 {
				return
			}
			switch ex.Kind {
			case "global":
				cont = append(cont, mapKeys(globalContObjFns[ex.Target])...)
			case "array_lit", "tuple_lit":
				for _, a := range ex.Args {
					prevD := len(direct)
					walkDirect(a, depth+1)
					cont = append(cont, direct[prevD:]...)
					direct = direct[:prevD]
					walkCont(a, depth+1)
				}
			case "object_lit":
				for _, p := range ex.Props {
					prevD := len(direct)
					walkDirect(p.Value, depth+1)
					cont = append(cont, direct[prevD:]...)
					direct = direct[:prevD]
					walkCont(p.Value, depth+1)
				}
			case "cast", "non_null":
				walkCont(ex.Left, depth+1)
			case "ternary":
				walkCont(ex.Then, depth+1)
				walkCont(ex.Else, depth+1)
			case "nullish":
				walkCont(ex.Left, depth+1)
				walkCont(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkCont(ex.Left, depth+1)
					walkCont(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkCont(ex.Args[len(ex.Args)-1], depth+1)
				}
			case "prop_get", "opt_prop", "elem_get", "opt_elem":
				walkCont(ex.Receiver, depth+1)
			}
		}
		walkDirect(e, 0)
		walkCont(e, 0)
		return direct, cont
	}
	for _, g := range c.globals {
		if g != nil && g.InitExpr != nil {
			registerObjLitClosures("", g.Type, g.InitExpr, 0)
			dFns, cFns := extractGlobalObjFns(g.InitExpr)
			addObjFnSet(globalObjFns, g.ID, dFns)
			addObjFnSet(globalContObjFns, g.ID, cFns)
			if g.Name != "" {
				for _, cid := range dFns {
					if thisEnvVarsByFn[cid] == nil {
						thisEnvVarsByFn[cid] = map[string]bool{}
					}
					thisEnvVarsByFn[cid][g.Name] = true
				}
				for _, cid := range cFns {
					if thisContainerEnvByFn[cid] == nil {
						thisContainerEnvByFn[cid] = map[string]bool{}
					}
					thisContainerEnvByFn[cid][g.Name] = true
				}
			}
		}
	}
	rootRecvFrameTarget := func(fnID string, e *tsfgHirExpr) (ownerFnID string, localName string, globalID string, isDirectRecv bool) {
		direct := true
		for e != nil {
			switch e.Kind {
			case "local":
				return fnID, e.Name, "", direct
			case "env_var":
				return ownerFrameForEnvVar(fnID, e.EnvDepth), e.Name, "", direct
			case "global":
				return "", "", e.Target, direct
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				direct = false
				e = e.Receiver
			case "map_op":
				if e.Op == "get" {
					direct = false
					e = e.Receiver
					continue
				}
				return "", "", "", false
			case "arr_op":
				if e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" || e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
					direct = false
					e = e.Receiver
					continue
				}
				return "", "", "", false
			case "cast", "non_null":
				e = e.Left
			default:
				return "", "", "", false
			}
		}
		return "", "", "", false
	}
	_ = rootRecvTarget

	type frameVarKey struct {
		fnID string
		name string
	}
	localObjFnsByFn := map[string]map[string]map[string]bool{}
	contObjFnsByFn := map[string]map[string]map[string]bool{}
	frameAliasEdges := map[frameVarKey][]frameVarKey{}
	linkFrameAlias := func(a, b frameVarKey) {
		if a.fnID == "" || a.name == "" || b.fnID == "" || b.name == "" || a == b {
			return
		}
		if !slices.Contains(frameAliasEdges[a], b) {
			frameAliasEdges[a] = append(frameAliasEdges[a], b)
		}
		if !slices.Contains(frameAliasEdges[b], a) {
			frameAliasEdges[b] = append(frameAliasEdges[b], a)
		}
	}
	addObjFnsWithAliases := func(root map[string]map[string]map[string]bool, start frameVarKey, fns []string) bool {
		if start.fnID == "" || start.name == "" || len(fns) == 0 {
			return false
		}
		changed := false
		visited := map[frameVarKey]bool{start: true}
		queue := []frameVarKey{start}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			if addObjFnSet(ensureFnObjMap(root, v.fnID), v.name, fns) {
				changed = true
			}
			for _, nb := range frameAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
		return changed
	}
	var collectDirectLocalNames func(fnID string, e *tsfgHirExpr, out *[]frameVarKey, depth int)
	collectDirectLocalNames = func(fnID string, e *tsfgHirExpr, out *[]frameVarKey, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "local":
			*out = append(*out, frameVarKey{fnID: fnID, name: e.Name})
		case "env_var":
			*out = append(*out, frameVarKey{fnID: ownerFrameForEnvVar(fnID, e.EnvDepth), name: e.Name})
		case "cast", "non_null":
			collectDirectLocalNames(fnID, e.Left, out, depth+1)
		case "ternary":
			collectDirectLocalNames(fnID, e.Then, out, depth+1)
			collectDirectLocalNames(fnID, e.Else, out, depth+1)
		case "nullish":
			collectDirectLocalNames(fnID, e.Left, out, depth+1)
			collectDirectLocalNames(fnID, e.Right, out, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectDirectLocalNames(fnID, e.Left, out, depth+1)
				collectDirectLocalNames(fnID, e.Right, out, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				collectDirectLocalNames(fnID, e.Args[len(e.Args)-1], out, depth+1)
			}
		}
	}

	contOwnerLocal := map[frameVarKey][]frameVarKey{}
	contOwnerGlobal := map[frameVarKey][]string{}
	addContOwnerLocal := func(child, parent frameVarKey) bool {
		if child.fnID == "" || child.name == "" || parent.fnID == "" || parent.name == "" || child == parent {
			return false
		}
		if !slices.Contains(contOwnerLocal[child], parent) {
			contOwnerLocal[child] = append(contOwnerLocal[child], parent)
			return true
		}
		return false
	}
	addContOwnerGlobal := func(child frameVarKey, gid string) bool {
		if child.fnID == "" || child.name == "" || gid == "" {
			return false
		}
		if !slices.Contains(contOwnerGlobal[child], gid) {
			contOwnerGlobal[child] = append(contOwnerGlobal[child], gid)
			return true
		}
		return false
	}
	recordContOwnerFromExpr := func(dst frameVarKey, srcFnID string, rhs *tsfgHirExpr) bool {
		owner, ln, gid, isDirect := rootRecvFrameTarget(srcFnID, rhs)
		changed := false
		if !isDirect {
			if ln != "" && addContOwnerLocal(dst, frameVarKey{fnID: owner, name: ln}) {
				changed = true
			}
			if gid != "" && addContOwnerGlobal(dst, gid) {
				changed = true
			}
		} else if ln != "" {
			srcKey := frameVarKey{fnID: owner, name: ln}
			for _, p := range contOwnerLocal[srcKey] {
				if addContOwnerLocal(dst, p) {
					changed = true
				}
			}
			for _, g := range contOwnerGlobal[srcKey] {
				if addContOwnerGlobal(dst, g) {
					changed = true
				}
			}
		}
		return changed
	}

	for _, hf := range c.functions {
		walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil {
					registerObjLitClosures(hf.ID, st.Type, st.Expr, 0)
					if st.Name != "" {
						var srcs []frameVarKey
						collectDirectLocalNames(hf.ID, st.Expr, &srcs, 0)
						for _, s := range srcs {
							linkFrameAlias(frameVarKey{fnID: hf.ID, name: st.Name}, s)
						}
						recordContOwnerFromExpr(frameVarKey{fnID: hf.ID, name: st.Name}, hf.ID, st.Expr)
					}
				}
			case "return":
				if st.Expr != nil {
					registerObjLitClosures(hf.ID, hf.ReturnType, st.Expr, 0)
				}
			}
		}, func(e *tsfgHirExpr) {
			switch e.Kind {
			case "object_lit":
				registerObjLitClosures(hf.ID, e.Type, e, 0)
			case "assign":
				if e.Left != nil && e.Right != nil {
					registerObjLitClosures(hf.ID, e.Left.Type, e.Right, 0)
					if e.Left.Kind == "local" || e.Left.Kind == "env_var" {
						lhsFrame := hf.ID
						if e.Left.Kind == "env_var" {
							lhsFrame = ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						}
						var srcs []frameVarKey
						collectDirectLocalNames(hf.ID, e.Right, &srcs, 0)
						for _, s := range srcs {
							linkFrameAlias(frameVarKey{fnID: lhsFrame, name: e.Left.Name}, s)
						}
						recordContOwnerFromExpr(frameVarKey{fnID: lhsFrame, name: e.Left.Name}, hf.ID, e.Right)
					}
				}
			case "prop_set":
				if e.Right != nil {
					registerObjLitClosures(hf.ID, e.Type, e.Right, 0)
					if tgts := resolveExprFnTargets(hf.ID, e.Right, 0); len(tgts) > 0 && e.Name != "" {
						var recvTypes []string
						if e.OwnerType != "" {
							recvTypes = append(recvTypes, splitUnionTopLevel(removeNullishUnion(e.OwnerType))...)
						}
						if e.Receiver != nil && e.Receiver.Type != "" {
							recvTypes = append(recvTypes, splitUnionTopLevel(removeNullishUnion(e.Receiver.Type))...)
						}
						recordObjPropClosure(recvTypes, e.Name, tgts)
					}
				}
			case "elem_set":
				if rhs := assignRHS(e); rhs != nil {
					elT := e.Type
					if e.Receiver != nil {
						if ae, _, ok := parseArrayLikeElem(e.Receiver.Type); ok && ae != "" {
							elT = ae
						}
					}
					registerObjLitClosures(hf.ID, elT, rhs, 0)
				}
			case "cast":
				if e.Left != nil {
					registerObjLitClosures(hf.ID, e.Type, e.Left, 0)
				}
			}
		})
	}

	var extractFrameDirect func(fnID string, e *tsfgHirExpr, depth int) []string
	var extractFrameCont func(fnID string, e *tsfgHirExpr, depth int) []string
	extractFrameDirect = func(fnID string, e *tsfgHirExpr, depth int) []string {
		if e == nil || depth > 16 {
			return nil
		}
		switch e.Kind {
		case "object_lit":
			return olAttachedFns(fnID, e)
		case "local":
			return mapKeys(localObjFnsByFn[fnID][e.Name])
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return mapKeys(localObjFnsByFn[owner][e.Name])
		case "global":
			return mapKeys(globalObjFns[e.Target])
		case "cast", "non_null", "spread":
			return extractFrameDirect(fnID, e.Left, depth+1)
		case "ternary":
			return append(extractFrameDirect(fnID, e.Then, depth+1), extractFrameDirect(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameDirect(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameDirect(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractFrameDirect(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop", "elem_get", "opt_elem":
			return extractFrameCont(fnID, e.Receiver, depth+1)
		case "arr_op":
			if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		case "map_op":
			if e.Op == "get" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}
	extractFrameCont = func(fnID string, e *tsfgHirExpr, depth int) []string {
		if e == nil || depth > 16 {
			return nil
		}
		switch e.Kind {
		case "local":
			return mapKeys(contObjFnsByFn[fnID][e.Name])
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return mapKeys(contObjFnsByFn[owner][e.Name])
		case "global":
			return mapKeys(globalContObjFns[e.Target])
		case "spread":
			return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Left, depth+1)...)
		case "array_lit", "tuple_lit":
			var out []string
			for _, a := range e.Args {
				out = append(out, extractFrameDirect(fnID, a, depth+1)...)
				out = append(out, extractFrameCont(fnID, a, depth+1)...)
			}
			return out
		case "object_lit":
			var out []string
			for _, p := range e.Props {
				out = append(out, extractFrameDirect(fnID, p.Value, depth+1)...)
				out = append(out, extractFrameCont(fnID, p.Value, depth+1)...)
			}
			return out
		case "cast", "non_null":
			return extractFrameCont(fnID, e.Left, depth+1)
		case "ternary":
			return append(extractFrameCont(fnID, e.Then, depth+1), extractFrameCont(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(extractFrameCont(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(extractFrameCont(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractFrameCont(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop", "elem_get", "opt_elem":
			return extractFrameCont(fnID, e.Receiver, depth+1)
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}

	for {
		changed := false
		for _, hf := range c.functions {
			walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), st.Name, extractFrameDirect(hf.ID, st.Expr, 0)) {
						changed = true
					}
					if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: st.Name}, extractFrameCont(hf.ID, st.Expr, 0)) {
						changed = true
					}
				} else if (st.Kind == "for_of" || st.Kind == "ecs_for_query") && st.Expr != nil {
					elFns := extractFrameCont(hf.ID, st.Expr, 0)
					if st.Name != "" {
						if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), st.Name, elFns) {
							changed = true
						}
					}
					for _, iv := range st.IterVars {
						if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), iv, elFns) {
							changed = true
						}
					}
				}
			}, func(e *tsfgHirExpr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && e.Right != nil {
						dFns := extractFrameDirect(hf.ID, e.Right, 0)
						cFns := extractFrameCont(hf.ID, e.Right, 0)
						switch e.Left.Kind {
						case "local":
							if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), e.Left.Name, dFns) {
								changed = true
							}
							if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: e.Left.Name}, cFns) {
								changed = true
							}
						case "env_var":
							owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
							if addObjFnSet(ensureFnObjMap(localObjFnsByFn, owner), e.Left.Name, dFns) {
								changed = true
							}
							if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: e.Left.Name}, cFns) {
								changed = true
							}
							if owner != hf.ID {
								if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), e.Left.Name, dFns) {
									changed = true
								}
								if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: e.Left.Name}, cFns) {
									changed = true
								}
							}
						case "global":
							if addObjFnSet(globalObjFns, e.Left.Target, dFns) {
								changed = true
							}
							if addObjFnSet(globalContObjFns, e.Left.Target, cFns) {
								changed = true
							}
						}
					}
				case "prop_set", "elem_set":
					if rhs := assignRHS(e); rhs != nil {
						owner, ln, gid, isDirect := rootRecvFrameTarget(hf.ID, e.Receiver)
						// Storing a closure directly OR inside a container property on an object (`box.inc = fn`, `box.fns = [fn]`, `box.fns[0] = fn`)
						// binds `box` as `this` for every closure reachable from `box`!
						if storedFns := extractAnyClosures(hf.ID, rhs); len(storedFns) > 0 {
							if !isDirect || e.Kind == "prop_set" {
								if ln != "" && addObjFnsWithAliases(localObjFnsByFn, frameVarKey{fnID: owner, name: ln}, storedFns) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalObjFns, gid, storedFns) {
									changed = true
								}
							}
							if ln != "" {
								srcKey := frameVarKey{fnID: owner, name: ln}
								for _, p := range contOwnerLocal[srcKey] {
									if addObjFnsWithAliases(localObjFnsByFn, p, storedFns) {
										changed = true
									}
								}
								for _, g := range contOwnerGlobal[srcKey] {
									if addObjFnSet(globalObjFns, g, storedFns) {
										changed = true
									}
								}
							}
						}
						if !isDirect {
							if fnTgts := resolveExprFnTargets(hf.ID, rhs, 0); len(fnTgts) > 0 {
								if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, fnTgts) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalContObjFns, gid, fnTgts) {
									changed = true
								}
							}
						}
						allFns := append(extractFrameDirect(hf.ID, rhs, 0), extractFrameCont(hf.ID, rhs, 0)...)
						if len(allFns) > 0 {
							if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, allFns) {
								changed = true
							}
							if gid != "" && addObjFnSet(globalContObjFns, gid, allFns) {
								changed = true
							}
						}
					}
				case "arr_op", "map_op", "set_op":
					if (e.Kind == "arr_op" && (e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill")) ||
						(e.Kind == "map_op" && e.Op == "set") ||
						(e.Kind == "set_op" && e.Op == "add") {
						owner, ln, gid, isDirect := rootRecvFrameTarget(hf.ID, e.Receiver)
						if ln != "" || gid != "" {
							for _, a := range e.Args {
								if storedFns := extractAnyClosures(hf.ID, a); len(storedFns) > 0 {
									if !isDirect {
										// Storing a closure into a container property of `box` (`box.fns.push(fn)`, `box.mp.set("k", fn)`, `box.st.add(fn)`, `box.arr2d[0].push(fn)`)
										// makes `box` the owning `this` object for `fn`!
										if ln != "" && addObjFnsWithAliases(localObjFnsByFn, frameVarKey{fnID: owner, name: ln}, storedFns) {
											changed = true
										}
										if gid != "" && addObjFnSet(globalObjFns, gid, storedFns) {
											changed = true
										}
									} else if ln != "" {
										// Propagate if `e.Receiver` is a local alias of a container field of `box` (e.g. `const fns = box.fns; fns.push(fn)`).
										srcKey := frameVarKey{fnID: owner, name: ln}
										for _, p := range contOwnerLocal[srcKey] {
											if addObjFnsWithAliases(localObjFnsByFn, p, storedFns) {
												changed = true
											}
										}
										for _, g := range contOwnerGlobal[srcKey] {
											if addObjFnSet(globalObjFns, g, storedFns) {
												changed = true
											}
										}
									}
								}
								allFns := append(extractFrameDirect(hf.ID, a, 0), extractFrameCont(hf.ID, a, 0)...)
								if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, allFns) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalContObjFns, gid, allFns) {
									changed = true
								}
							}
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}
	for _, localObjFns := range localObjFnsByFn {
		for varName, fns := range localObjFns {
			for cid := range fns {
				if thisEnvVarsByFn[cid] == nil {
					thisEnvVarsByFn[cid] = map[string]bool{}
				}
				thisEnvVarsByFn[cid][varName] = true
			}
		}
	}
	for _, contObjFns := range contObjFnsByFn {
		for varName, fns := range contObjFns {
			for cid := range fns {
				if thisContainerEnvByFn[cid] == nil {
					thisContainerEnvByFn[cid] = map[string]bool{}
				}
				thisContainerEnvByFn[cid][varName] = true
			}
		}
	}
	for gid, fns := range globalObjFns {
		for cid := range fns {
			if thisGlobalAliasesByFn[cid] == nil {
				thisGlobalAliasesByFn[cid] = map[string]bool{}
			}
			thisGlobalAliasesByFn[cid][gid] = true
		}
	}
	for gid, fns := range globalContObjFns {
		for cid := range fns {
			if thisGlobalContainersByFn[cid] == nil {
				thisGlobalContainersByFn[cid] = map[string]bool{}
			}
			thisGlobalContainersByFn[cid][gid] = true
		}
	}
	// If any function (including top-level functions without `this`) passes BOTH a container property of an object
	// (`box.fns`) AND `box` itself to a helper (`addMut(box.fns, box)`) that populates the container with closures,
	// taint the companion object parameter as `this` inside that helper!
	if fieldIdx != nil {
		for _, hf := range c.functions {
			walkHirStmts(hf.Body, nil, func(e *tsfgHirExpr) {
				if (e.Kind != "call" && e.Kind != "method_call" && e.Kind != "super_method" && e.Kind != "new") || len(e.Args) < 2 {
					return
				}
				callee := c.fnByID[e.Target]
				if callee == nil && e.Kind == "new" {
					if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
						callee = c.fnByID[td.ConstructorID]
					}
				}
				if callee == nil {
					return
				}
				pOff := 0
				if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
					pOff = 1
				}
				for i, a := range e.Args {
					if i+pOff >= len(callee.Params) {
						continue
					}
					pNameI := callee.Params[i+pOff].Name
					if pNameI == "" || (len(fieldIdx.localContainerClosures[callee.ID][pNameI]) == 0 && !fieldIdx.localContainerDynamic[callee.ID][pNameI]) {
						continue
					}
					owI, lnI, gidI, isDirI := rootRecvFrameTarget(hf.ID, a)
					var rootsLocal []frameVarKey
					var rootsGlobal []string
					if !isDirI {
						if lnI != "" {
							rootsLocal = append(rootsLocal, frameVarKey{fnID: owI, name: lnI})
						}
						if gidI != "" {
							rootsGlobal = append(rootsGlobal, gidI)
						}
					} else if lnI != "" {
						srcKey := frameVarKey{fnID: owI, name: lnI}
						rootsLocal = append(rootsLocal, contOwnerLocal[srcKey]...)
						rootsGlobal = append(rootsGlobal, contOwnerGlobal[srcKey]...)
					}
					if len(rootsLocal) == 0 && len(rootsGlobal) == 0 {
						continue
					}
					for j, b := range e.Args {
						if j == i || j+pOff >= len(callee.Params) {
							continue
						}
						owJ, lnJ, gidJ, isDirJ := rootRecvFrameTarget(hf.ID, b)
						if !isDirJ {
							continue
						}
						matched := false
						if lnJ != "" && slices.Contains(rootsLocal, frameVarKey{fnID: owJ, name: lnJ}) {
							matched = true
						}
						if gidJ != "" && slices.Contains(rootsGlobal, gidJ) {
							matched = true
						}
						if matched {
							if pNameJ := callee.Params[j+pOff].Name; pNameJ != "" {
								if thisAliasesByFn[callee.ID] == nil {
									thisAliasesByFn[callee.ID] = map[string]bool{}
								}
								thisAliasesByFn[callee.ID][pNameJ] = true
							}
						}
					}
				}
			})
		}
	}
	origCollectFieldClosures := collectFieldClosures
	collectFieldClosures = func(ownerTD *tsfgHirTypeDecl, fieldName string) ([]string, bool) {
		var out []string
		isOpen := false
		seen := map[string]bool{}
		if origCollectFieldClosures != nil {
			base, open := origCollectFieldClosures(ownerTD, fieldName)
			isOpen = open
			for _, id := range base {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
		if ownerTD != nil {
			for tgt := range objLitClosures[ownerTD.ID+"#"+fieldName] {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
		}
		return out, isOpen
	}

	subclasses := map[string][]*tsfgHirTypeDecl{}
	for _, td := range c.types {
		if td.BaseClass != "" {
			subclasses[td.BaseClass] = append(subclasses[td.BaseClass], td)
		}
	}

	isMutatingArrOp := func(op string) bool {
		switch op {
		case "push", "pop", "shift", "unshift", "splice", "reverse", "sort", "fill", "copyWithin":
			return true
		}
		return false
	}
	isMutatingMapOp := func(op string) bool {
		return op == "set" || op == "delete" || op == "clear"
	}
	isMutatingSetOp := func(op string) bool {
		return op == "add" || op == "delete" || op == "clear"
	}
	isNonScalarRefType := func(ty string) bool {
		if ty == "" {
			return true
		}
		for _, arm := range splitUnionTopLevel(ty) {
			if arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "string" || arm == "StringView" || tsfgScalarTypes[arm] {
				continue
			}
			return true
		}
		return false
	}
	var isAllReadonlyOrImmutableType func(ty string, depth int, visited map[string]bool) bool
	isAllReadonlyOrImmutableType = func(ty string, depth int, visited map[string]bool) bool {
		if ty == "" || ty == "unknown" || depth > 16 {
			return false
		}
		parts := splitUnionTopLevel(ty)
		if len(parts) == 0 {
			return false
		}
		for _, arm := range parts {
			if arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "string" || arm == "StringView" || tsfgScalarTypes[arm] {
				continue
			}
			if elem, ok := parseGenericTypeArg(arm, "ReadonlyArray"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := parseGenericTypeArg(arm, "ReadSpan"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := parseGenericTypeArg(arm, "StorageReadBuffer"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if k, v, ok := parseTwoGenericTypeArgs(arm, "ReadonlyMap"); ok {
				if isAllReadonlyOrImmutableType(k, depth+1, visited) && isAllReadonlyOrImmutableType(v, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := parseGenericTypeArg(arm, "ReadonlySet"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elems, isRO, ok := parseTupleOrEmpty(arm); ok {
				if isRO {
					allRO := true
					for _, el := range elems {
						if !isAllReadonlyOrImmutableType(el, depth+1, visited) {
							allRO = false
							break
						}
					}
					if allRO {
						continue
					}
				}
				return false
			}
			if _, ret, ok := parseFnSigType(arm); ok {
				if isAllReadonlyOrImmutableType(ret, depth+1, visited) {
					continue
				}
				return false
			}
			if strings.HasPrefix(arm, "ro:") || c.readonlyViewBase[arm] != "" {
				if strings.HasPrefix(arm, "ro:deep:") {
					continue
				}
				if visited[arm] {
					continue
				}
				baseID := c.readonlyViewBase[arm]
				if baseID == "" {
					baseID = strings.TrimPrefix(arm, "ro:")
				}
				td := c.typeByID[baseID]
				if td == nil {
					return false
				}
				c.ensureTypePopulated(td)
				visited[arm] = true
				allFieldsRO := true
				for _, f := range td.Fields {
					if (baseID == arm && !f.Readonly) || !isAllReadonlyOrImmutableType(f.Type, depth+1, visited) {
						allFieldsRO = false
						break
					}
				}
				if allFieldsRO {
					if ov := c.structLitOpenVal[td.ID]; ov != "" && !isAllReadonlyOrImmutableType(ov, depth+1, visited) {
						allFieldsRO = false
					}
				}
				delete(visited, arm)
				if allFieldsRO {
					continue
				}
				return false
			}
			if td := c.typeByID[arm]; td != nil && !c.typeHasMutableSurfaceOrMethods(td) && !c.hasPolymorphicMutableRisk(nil, td) {
				if visited[arm] {
					continue
				}
				c.ensureTypePopulated(td)
				visited[arm] = true
				allFieldsRO := true
				for _, f := range td.Fields {
					if !isAllReadonlyOrImmutableType(f.Type, depth+1, visited) {
						allFieldsRO = false
						break
					}
				}
				if allFieldsRO {
					if ov := c.structLitOpenVal[td.ID]; ov != "" && !isAllReadonlyOrImmutableType(ov, depth+1, visited) {
						allFieldsRO = false
					}
				}
				delete(visited, arm)
				if allFieldsRO {
					continue
				}
			}
			return false
		}
		return true
	}
	isDeepReadonly := func(ty string) bool {
		return isAllReadonlyOrImmutableType(ty, 0, map[string]bool{})
	}

	// Pre-populate closure -> creator parent edges & direct `"this"` captures.
	for _, hf := range c.functions {
		if hf.Kind == "closure" {
			for _, capSlot := range hf.Captures {
				if capSlot.Name == "this" {
					if thisEnvVarsByFn[hf.ID] == nil {
						thisEnvVarsByFn[hf.ID] = map[string]bool{}
					}
					thisEnvVarsByFn[hf.ID]["this"] = true
				}
			}
		}
		walkHirStmts(hf.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}

	collectOwnerContainerClosures := func(ownerType, propName string) ([]string, bool) {
		if fieldIdx == nil || ownerType == "" || propName == "" {
			return nil, false
		}
		var out []string
		seen := map[string]bool{}
		visited := map[string]bool{}
		isDyn := false
		var walkTD func(td *tsfgHirTypeDecl)
		walkTD = func(td *tsfgHirTypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
				walkTD(c.typeByID[baseID])
			}
			targets, tdDyn := fieldIdx.collectContainerClosuresForReadonly(td, propName)
			if tdDyn {
				isDyn = true
			}
			for _, tgt := range targets {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
			for _, sub := range subclasses[td.ID] {
				walkTD(sub)
			}
			if td.Kind == "interface" || td.Kind == "struct_lit" {
				for _, implID := range td.ImplementingID {
					walkTD(c.typeByID[implID])
				}
			}
		}
		for _, arm := range splitUnionTopLevel(removeNullishUnion(ownerType)) {
			walkTD(c.typeByID[arm])
		}
		return out, isDyn
	}

	collectOwnerFieldClosures := func(ownerType, propName string) ([]string, bool) {
		if collectFieldClosures == nil || ownerType == "" || propName == "" {
			return nil, false
		}
		var out []string
		seen := map[string]bool{}
		visited := map[string]bool{}
		isDyn := false
		var walkTD func(td *tsfgHirTypeDecl)
		walkTD = func(td *tsfgHirTypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
				walkTD(c.typeByID[baseID])
			}
			targets, tdDyn := collectFieldClosures(td, propName)
			if tdDyn {
				isDyn = true
			}
			for _, tgt := range targets {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
			for _, sub := range subclasses[td.ID] {
				walkTD(sub)
			}
			if td.Kind == "interface" || td.Kind == "struct_lit" {
				for _, implID := range td.ImplementingID {
					walkTD(c.typeByID[implID])
				}
			}
		}
		for _, arm := range splitUnionTopLevel(removeNullishUnion(ownerType)) {
			walkTD(c.typeByID[arm])
		}
		return out, isDyn
	}

	// True monotone fixed-point scan across methods AND arbitrarily nested closures (no artificial 6-pass cap!).
	ctorGlobalThisAliases := map[string]map[string]bool{}
	ctorGlobalThisContainers := map[string]map[string]bool{}
	fnOwnerClasses := map[string]map[string]bool{}
	ownerClassesForFn := func(fnID string) []string {
		var out []string
		seen := map[string]bool{}
		addOC := func(oc string) {
			if oc != "" && !seen[oc] {
				seen[oc] = true
				out = append(out, oc)
			}
		}
		for cur := fnID; cur != ""; cur = closureParent[cur] {
			if f := c.fnByID[cur]; f != nil && f.OwnerClass != "" {
				addOC(f.OwnerClass)
			}
			for oc := range fnOwnerClasses[cur] {
				addOC(oc)
			}
		}
		return out
	}
	markCtorGlobal := func(m map[string]map[string]bool, fnID, gid string) bool {
		if gid == "" {
			return false
		}
		changed := false
		for _, oc := range ownerClassesForFn(fnID) {
			if m[oc] == nil {
				m[oc] = map[string]bool{}
			}
			if !m[oc][gid] {
				m[oc][gid] = true
				changed = true
			}
		}
		return changed
	}
	for pass := 0; ; pass++ {
		progressed := false
		// Propagate constructor-level global `this` aliases/containers to all methods and closures of the class hierarchy.
		for _, hf := range c.functions {
			for _, oc := range ownerClassesForFn(hf.ID) {
				var hierarchy []string
				seenHier := map[string]bool{}
				for cur := c.typeByID[oc]; cur != nil && !seenHier[cur.ID]; cur = c.typeByID[cur.BaseClass] {
					seenHier[cur.ID] = true
					hierarchy = append(hierarchy, cur.ID)
					if cur.BaseClass == "" {
						break
					}
				}
				for _, sub := range subclasses[oc] {
					hierarchy = append(hierarchy, sub.ID)
				}
				for _, hid := range hierarchy {
					for gid := range ctorGlobalThisAliases[hid] {
						if thisGlobalAliasesByFn[hf.ID] == nil {
							thisGlobalAliasesByFn[hf.ID] = map[string]bool{}
						}
						if !thisGlobalAliasesByFn[hf.ID][gid] {
							thisGlobalAliasesByFn[hf.ID][gid] = true
							progressed = true
						}
					}
					for gid := range ctorGlobalThisContainers[hid] {
						if thisGlobalContainersByFn[hf.ID] == nil {
							thisGlobalContainersByFn[hf.ID] = map[string]bool{}
						}
						if !thisGlobalContainersByFn[hf.ID][gid] {
							thisGlobalContainersByFn[hf.ID][gid] = true
							progressed = true
						}
					}
				}
			}
		}
		addThisCall := func(callerID, calleeID string) {
			if callerID == "" || calleeID == "" {
				return
			}
			if thisMethodCallsSet[callerID] == nil {
				thisMethodCallsSet[callerID] = map[string]bool{}
			}
			if !thisMethodCallsSet[callerID][calleeID] {
				thisMethodCallsSet[callerID][calleeID] = true
				progressed = true
			}
		}
		addVirtualCall := func(callerID, methodName string) {
			if callerID == "" || methodName == "" {
				return
			}
			if thisVirtualCallsSet[callerID] == nil {
				thisVirtualCallsSet[callerID] = map[string]bool{}
			}
			if !thisVirtualCallsSet[callerID][methodName] {
				thisVirtualCallsSet[callerID][methodName] = true
				progressed = true
			}
		}
		// Propagate captured `this`-aliases, `this`-containers, `this`-field aliases, and `this`-closure aliases from parent functions into child closures.
		for _, hf := range c.functions {
			if hf.Kind != "closure" {
				continue
			}
			for _, capSlot := range hf.Captures {
				for cur := closureParent[hf.ID]; cur != ""; cur = closureParent[cur] {
					if thisAliasesByFn[cur][capSlot.Name] || thisEnvVarsByFn[cur][capSlot.Name] {
						if thisEnvVarsByFn[hf.ID] == nil {
							thisEnvVarsByFn[hf.ID] = map[string]bool{}
						}
						if !thisEnvVarsByFn[hf.ID][capSlot.Name] {
							thisEnvVarsByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					if thisContainersByFn[cur][capSlot.Name] || thisContainerEnvByFn[cur][capSlot.Name] {
						if thisContainerEnvByFn[hf.ID] == nil {
							thisContainerEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisContainerEnvByFn[hf.ID][capSlot.Name] {
							thisContainerEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					if thisFieldAliasesByFn[cur][capSlot.Name] || thisFieldEnvByFn[cur][capSlot.Name] {
						if thisFieldEnvByFn[hf.ID] == nil {
							thisFieldEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisFieldEnvByFn[hf.ID][capSlot.Name] {
							thisFieldEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					for _, srcMap := range []map[string]map[string]bool{thisClosureAliasesByFn[cur], thisClosureEnvByFn[cur]} {
						if tgts := srcMap[capSlot.Name]; len(tgts) > 0 {
							if thisClosureEnvByFn[hf.ID] == nil {
								thisClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
							}
							if thisClosureEnvByFn[hf.ID][capSlot.Name] == nil {
								thisClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
							}
							for tgt := range tgts {
								if !thisClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
									thisClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
									progressed = true
								}
							}
						}
					}
					if thisDynClosureAliasesByFn[cur][capSlot.Name] || thisDynClosureEnvByFn[cur][capSlot.Name] {
						if thisDynClosureEnvByFn[hf.ID] == nil {
							thisDynClosureEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisDynClosureEnvByFn[hf.ID][capSlot.Name] {
							thisDynClosureEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					for tgt := range thisContClosureAliasesByFn[cur][capSlot.Name] {
						if thisContClosureEnvByFn[hf.ID] == nil {
							thisContClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
						}
						if thisContClosureEnvByFn[hf.ID][capSlot.Name] == nil {
							thisContClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
						}
						if !thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
							thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
							progressed = true
						}
					}
					for tgt := range thisContClosureEnvByFn[cur][capSlot.Name] {
						if thisContClosureEnvByFn[hf.ID] == nil {
							thisContClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
						}
						if thisContClosureEnvByFn[hf.ID][capSlot.Name] == nil {
							thisContClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
						}
						if !thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
							thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
							progressed = true
						}
					}
					if thisDynContClosureAliasesByFn[cur][capSlot.Name] || thisDynContClosureEnvByFn[cur][capSlot.Name] {
						if thisDynContClosureEnvByFn[hf.ID] == nil {
							thisDynContClosureEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisDynContClosureEnvByFn[hf.ID][capSlot.Name] {
							thisDynContClosureEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
				}
			}
		}
		for _, hf := range c.functions {
			isCtor := hf.OwnerClass != "" && hf.Kind == "constructor"
			isMethod := hf.OwnerClass != "" && hf.Kind != "constructor"
			hasThisEnv := len(thisEnvVarsByFn[hf.ID]) > 0 || len(thisGlobalAliasesByFn[hf.ID]) > 0 ||
				len(thisGlobalContainersByFn[hf.ID]) > 0 ||
				len(thisContainerEnvByFn[hf.ID]) > 0 ||
				len(thisFieldEnvByFn[hf.ID]) > 0 || len(thisClosureEnvByFn[hf.ID]) > 0 ||
				len(thisDynClosureEnvByFn[hf.ID]) > 0 ||
				len(thisContClosureEnvByFn[hf.ID]) > 0 || len(thisDynContClosureEnvByFn[hf.ID]) > 0 ||
				len(thisAliasesByFn[hf.ID]) > 0 || len(thisContainersByFn[hf.ID]) > 0 ||
				len(thisFieldAliasesByFn[hf.ID]) > 0 || len(thisClosureAliasesByFn[hf.ID]) > 0 ||
				len(thisDynClosureAliasesByFn[hf.ID]) > 0 ||
				len(thisContClosureAliasesByFn[hf.ID]) > 0 || len(thisDynContClosureAliasesByFn[hf.ID]) > 0
			if !isMethod && !isCtor && !hasThisEnv {
				continue
			}
			thisAliases := thisAliasesByFn[hf.ID]
			if thisAliases == nil {
				thisAliases = map[string]bool{}
				thisAliasesByFn[hf.ID] = thisAliases
			}
			thisContainers := thisContainersByFn[hf.ID]
			if thisContainers == nil {
				thisContainers = map[string]bool{}
				thisContainersByFn[hf.ID] = thisContainers
			}
			thisFieldAliases := thisFieldAliasesByFn[hf.ID]
			if thisFieldAliases == nil {
				thisFieldAliases = map[string]bool{}
				thisFieldAliasesByFn[hf.ID] = thisFieldAliases
			}
			thisClosureAliases := thisClosureAliasesByFn[hf.ID]
			if thisClosureAliases == nil {
				thisClosureAliases = map[string]map[string]bool{}
				thisClosureAliasesByFn[hf.ID] = thisClosureAliases
			}
			thisDynClosureAliases := thisDynClosureAliasesByFn[hf.ID]
			if thisDynClosureAliases == nil {
				thisDynClosureAliases = map[string]bool{}
				thisDynClosureAliasesByFn[hf.ID] = thisDynClosureAliases
			}
			thisContClosureAliases := thisContClosureAliasesByFn[hf.ID]
			if thisContClosureAliases == nil {
				thisContClosureAliases = map[string]map[string]bool{}
				thisContClosureAliasesByFn[hf.ID] = thisContClosureAliases
			}
			thisDynContClosureAliases := thisDynContClosureAliasesByFn[hf.ID]
			if thisDynContClosureAliases == nil {
				thisDynContClosureAliases = map[string]bool{}
				thisDynContClosureAliasesByFn[hf.ID] = thisDynContClosureAliases
			}
			thisEnvVars := thisEnvVarsByFn[hf.ID]
			thisGlobalAliases := thisGlobalAliasesByFn[hf.ID]
			thisGlobalContainers := thisGlobalContainersByFn[hf.ID]
			thisContEnv := thisContainerEnvByFn[hf.ID]
			thisFieldEnv := thisFieldEnvByFn[hf.ID]
			thisClosureEnv := thisClosureEnvByFn[hf.ID]
			thisDynClosureEnv := thisDynClosureEnvByFn[hf.ID]
			thisContClosureEnv := thisContClosureEnvByFn[hf.ID]
			thisDynContClosureEnv := thisDynContClosureEnvByFn[hf.ID]

			markMut := func() {
				if isCtor {
					return
				}
				if !mutatesThis[hf.ID] {
					mutatesThis[hf.ID] = true
					progressed = true
				}
			}
			markAlias := func(name string) {
				if name != "" && !thisAliases[name] {
					thisAliases[name] = true
					progressed = true
				}
			}
			markContainer := func(name string) {
				if name != "" && !thisContainers[name] {
					thisContainers[name] = true
					progressed = true
				}
			}
			markFieldAlias := func(name string) {
				if name != "" && !thisFieldAliases[name] {
					thisFieldAliases[name] = true
					progressed = true
				}
			}
			markClosureAlias := func(name string, tgts []string) {
				if name == "" || len(tgts) == 0 {
					return
				}
				if thisClosureAliases[name] == nil {
					thisClosureAliases[name] = map[string]bool{}
				}
				for _, tgt := range tgts {
					if tgt != "" && !thisClosureAliases[name][tgt] {
						thisClosureAliases[name][tgt] = true
						progressed = true
					}
				}
			}

			var isThisRef func(e *tsfgHirExpr, depth int) bool
			var holdsThis func(e *tsfgHirExpr, depth int) bool
			isThisRef = func(e *tsfgHirExpr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				switch e.Kind {
				case "this":
					return true
				case "env_var":
					return thisEnvVars[e.Name] || (e.EnvDepth == 0 && thisAliases[e.Name])
				case "local":
					return thisAliases[e.Name]
				case "global":
					return thisGlobalAliases[e.Target] || thisEnvVars[e.Name]
				case "cast", "non_null":
					return isThisRef(e.Left, depth+1)
				case "ternary":
					return isThisRef(e.Then, depth+1) || isThisRef(e.Else, depth+1)
				case "nullish":
					return isThisRef(e.Left, depth+1) || isThisRef(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return isThisRef(e.Left, depth+1) || isThisRef(e.Right, depth+1)
					}
				case "seq":
					if len(e.Args) > 0 {
						return isThisRef(e.Args[len(e.Args)-1], depth+1)
					}
				case "prop_get", "opt_prop", "elem_get":
					return holdsThis(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "call", "method_call", "super_method", "call_indirect", "opt_call":
					if isNonScalarRefType(e.Type) && !isDeepReadonly(e.Type) {
						if isThisRef(e.Receiver, depth+1) || holdsThis(e.Receiver, depth+1) {
							return true
						}
						for _, a := range e.Args {
							if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
			holdsThis = func(e *tsfgHirExpr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				switch e.Kind {
				case "local":
					return thisContainers[e.Name]
				case "env_var":
					return thisContEnv[e.Name] || (e.EnvDepth == 0 && thisContainers[e.Name])
				case "global":
					return thisGlobalContainers[e.Target] || thisContEnv[e.Name]
				case "object_lit":
					for _, p := range e.Props {
						if isThisRef(p.Value, depth+1) || holdsThis(p.Value, depth+1) {
							return true
						}
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
							return true
						}
					}
				case "ternary":
					return holdsThis(e.Then, depth+1) || holdsThis(e.Else, depth+1)
				case "nullish":
					return holdsThis(e.Left, depth+1) || holdsThis(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return holdsThis(e.Left, depth+1) || holdsThis(e.Right, depth+1)
					}
				case "cast", "non_null":
					return holdsThis(e.Left, depth+1)
				case "seq":
					if len(e.Args) > 0 {
						return holdsThis(e.Args[len(e.Args)-1], depth+1)
					}
				case "prop_get", "opt_prop", "elem_get":
					return holdsThis(e.Receiver, depth+1)
				case "arr_op":
					if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "new", "call", "method_call", "super_method", "call_indirect", "opt_call":
					if isNonScalarRefType(e.Type) && !isDeepReadonly(e.Type) {
						if isThisRef(e.Receiver, depth+1) || holdsThis(e.Receiver, depth+1) {
							return true
						}
						for _, a := range e.Args {
							if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
			var rootedInThis func(e *tsfgHirExpr, depth int) bool
			rootedInThis = func(e *tsfgHirExpr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				if isThisRef(e, depth) {
					return true
				}
				switch e.Kind {
				case "local":
					return thisFieldAliases[e.Name]
				case "env_var":
					return thisFieldEnv[e.Name] || (e.EnvDepth == 0 && thisFieldAliases[e.Name])
				case "mut_span":
					return rootedInThis(e.Receiver, depth+1)
				case "prop_get", "opt_prop", "elem_get":
					return rootedInThis(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return rootedInThis(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" || e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
						return rootedInThis(e.Receiver, depth+1)
					}
				case "object_lit":
					for _, p := range e.Props {
						if p.Value != nil && isNonScalarRefType(p.Value.Type) && rootedInThis(p.Value, depth+1) {
							return true
						}
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						if a != nil && isNonScalarRefType(a.Type) && rootedInThis(a, depth+1) {
							return true
						}
					}
				case "cast", "non_null":
					return rootedInThis(e.Left, depth+1)
				case "ternary":
					return rootedInThis(e.Then, depth+1) || rootedInThis(e.Else, depth+1)
				case "nullish":
					return rootedInThis(e.Left, depth+1) || rootedInThis(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return rootedInThis(e.Left, depth+1) || rootedInThis(e.Right, depth+1)
					}
				case "seq":
					if len(e.Args) > 0 {
						return rootedInThis(e.Args[len(e.Args)-1], depth+1)
					}
				}
				return false
			}
			markDynClosureAlias := func(name string) {
				if name != "" && !thisDynClosureAliases[name] {
					thisDynClosureAliases[name] = true
					progressed = true
				}
			}
			markContClosureAlias := func(name string, tgts []string) {
				if name == "" || len(tgts) == 0 {
					return
				}
				if thisContClosureAliases[name] == nil {
					thisContClosureAliases[name] = map[string]bool{}
				}
				for _, tgt := range tgts {
					if tgt != "" && !thisContClosureAliases[name][tgt] {
						thisContClosureAliases[name][tgt] = true
						progressed = true
					}
				}
			}
			markDynContClosureAlias := func(name string) {
				if name != "" && !thisDynContClosureAliases[name] {
					thisDynContClosureAliases[name] = true
					progressed = true
				}
			}

			var closureTargetsOfExpr func(e *tsfgHirExpr, depth int) ([]string, bool)
			var containerClosureTargetsOfExpr func(e *tsfgHirExpr, depth int) ([]string, bool)
			containerClosureTargetsOfExpr = func(e *tsfgHirExpr, depth int) ([]string, bool) {
				if e == nil || depth > 12 {
					return nil, false
				}
				switch e.Kind {
				case "prop_get", "opt_prop":
					ownerT := e.OwnerType
					if ownerT == "" && e.Receiver != nil {
						ownerT = e.Receiver.Type
					}
					if ownerT != "" && e.Name != "" {
						return collectOwnerContainerClosures(ownerT, e.Name)
					}
				case "global":
					if fieldIdx != nil && e.Target != "" {
						var out []string
						for tgt := range fieldIdx.globalContainerClosures[e.Target] {
							out = append(out, tgt)
						}
						return out, fieldIdx.globalContainerThisDyn[e.Target]
					}
				case "local":
					var out []string
					isDyn := thisDynContClosureAliases[e.Name]
					for tgt := range thisContClosureAliases[e.Name] {
						out = append(out, tgt)
					}
					if fieldIdx != nil {
						for tgt := range fieldIdx.localContainerClosures[hf.ID][e.Name] {
							out = append(out, tgt)
						}
						if fieldIdx.localContainerDynamic[hf.ID][e.Name] {
							isDyn = true
						}
					}
					return out, isDyn
				case "env_var":
					var out []string
					isDyn := thisDynContClosureEnv[e.Name] || (e.EnvDepth == 0 && thisDynContClosureAliases[e.Name])
					for tgt := range thisContClosureEnv[e.Name] {
						out = append(out, tgt)
					}
					if e.EnvDepth == 0 {
						for tgt := range thisContClosureAliases[e.Name] {
							out = append(out, tgt)
						}
					}
					if fieldIdx != nil {
						owner := ownerFrameForEnvVar(hf.ID, e.EnvDepth)
						for tgt := range fieldIdx.localContainerClosures[owner][e.Name] {
							out = append(out, tgt)
						}
						if fieldIdx.localContainerDynamic[owner][e.Name] {
							isDyn = true
						}
					}
					return out, isDyn
				case "spread":
					return containerClosureTargetsOfExpr(e.Left, depth+1)
				case "array_lit", "tuple_lit":
					var out []string
					isDyn := false
					for _, a := range e.Args {
						if a == nil {
							continue
						}
						t0, d0 := closureTargetsOfExpr(a, depth+1)
						out = append(out, t0...)
						if d0 {
							isDyn = true
						}
						t1, d1 := containerClosureTargetsOfExpr(a, depth+1)
						out = append(out, t1...)
						if d1 {
							isDyn = true
						}
					}
					return out, isDyn
				case "object_lit":
					var out []string
					isDyn := false
					for _, p := range e.Props {
						if p.Value == nil {
							continue
						}
						t0, d0 := closureTargetsOfExpr(p.Value, depth+1)
						out = append(out, t0...)
						if d0 {
							isDyn = true
						}
						t1, d1 := containerClosureTargetsOfExpr(p.Value, depth+1)
						out = append(out, t1...)
						if d1 {
							isDyn = true
						}
					}
					return out, isDyn
				case "cast", "non_null":
					return containerClosureTargetsOfExpr(e.Left, depth+1)
				case "ternary":
					t1, d1 := containerClosureTargetsOfExpr(e.Then, depth+1)
					t2, d2 := containerClosureTargetsOfExpr(e.Else, depth+1)
					return append(t1, t2...), d1 || d2
				case "nullish":
					t1, d1 := containerClosureTargetsOfExpr(e.Left, depth+1)
					t2, d2 := containerClosureTargetsOfExpr(e.Right, depth+1)
					return append(t1, t2...), d1 || d2
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						t1, d1 := containerClosureTargetsOfExpr(e.Left, depth+1)
						t2, d2 := containerClosureTargetsOfExpr(e.Right, depth+1)
						return append(t1, t2...), d1 || d2
					}
				case "seq":
					if len(e.Args) > 0 {
						return containerClosureTargetsOfExpr(e.Args[len(e.Args)-1], depth+1)
					}
				case "elem_get", "opt_elem":
					return containerClosureTargetsOfExpr(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" || e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "set_op":
					if e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "toReversed" || e.Op == "flat" || e.Op == "splice" || e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" || e.Op == "values" || e.Op == "entries" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				}
				return nil, false
			}

			closureTargetsOfExpr = func(e *tsfgHirExpr, depth int) ([]string, bool) {
				if e == nil || depth > 12 {
					return nil, false
				}
				switch e.Kind {
				case "closure", "fn_ref":
					if e.Target != "" {
						return []string{e.Target}, false
					}
				case "prop_get", "opt_prop":
					if rootedInThis(e.Receiver, 0) && e.Name != "" {
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						if ownerT != "" {
							return collectOwnerFieldClosures(ownerT, e.Name)
						}
					}
				case "elem_get", "opt_elem":
					return containerClosureTargetsOfExpr(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "global":
					if fieldIdx != nil && e.Target != "" {
						var out []string
						for tgt := range fieldIdx.globalClosureTargets[e.Target] {
							out = append(out, tgt)
						}
						return out, fieldIdx.globalThisDyn[e.Target]
					}
				case "local":
					isDyn := thisDynClosureAliases[e.Name]
					var out []string
					if m := thisClosureAliases[e.Name]; len(m) > 0 {
						out = make([]string, 0, len(m))
						for tgt := range m {
							out = append(out, tgt)
						}
					}
					return out, isDyn
				case "env_var":
					isDyn := thisDynClosureEnv[e.Name] || (e.EnvDepth == 0 && thisDynClosureAliases[e.Name])
					var out []string
					for tgt := range thisClosureEnv[e.Name] {
						out = append(out, tgt)
					}
					if e.EnvDepth == 0 {
						for tgt := range thisClosureAliases[e.Name] {
							out = append(out, tgt)
						}
					}
					return out, isDyn
				case "cast", "non_null":
					return closureTargetsOfExpr(e.Left, depth+1)
				case "ternary":
					t1, d1 := closureTargetsOfExpr(e.Then, depth+1)
					t2, d2 := closureTargetsOfExpr(e.Else, depth+1)
					return append(t1, t2...), d1 || d2
				case "nullish":
					t1, d1 := closureTargetsOfExpr(e.Left, depth+1)
					t2, d2 := closureTargetsOfExpr(e.Right, depth+1)
					return append(t1, t2...), d1 || d2
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						t1, d1 := closureTargetsOfExpr(e.Left, depth+1)
						t2, d2 := closureTargetsOfExpr(e.Right, depth+1)
						return append(t1, t2...), d1 || d2
					}
				case "seq":
					if len(e.Args) > 0 {
						return closureTargetsOfExpr(e.Args[len(e.Args)-1], depth+1)
					}
				}
				return nil, false
			}
			recordLocalInit := func(name string, rhs *tsfgHirExpr) {
				if name == "" || rhs == nil {
					return
				}
				if isThisRef(rhs, 0) {
					markAlias(name)
				}
				if holdsThis(rhs, 0) {
					markContainer(name)
				}
				if (rhs.Kind == "mut_span" && rootedInThis(rhs.Receiver, 0)) || (isNonScalarRefType(rhs.Type) && rootedInThis(rhs, 0)) {
					markFieldAlias(name)
				}
				if tgts, isDyn := closureTargetsOfExpr(rhs, 0); len(tgts) > 0 || isDyn {
					markClosureAlias(name, tgts)
					if isDyn {
						markDynClosureAlias(name)
					}
				}
				if cTgts, cDyn := containerClosureTargetsOfExpr(rhs, 0); len(cTgts) > 0 || cDyn {
					markContClosureAlias(name, cTgts)
					if cDyn {
						markDynContClosureAlias(name)
					}
				}
			}

			isMutableRootedEscape := func(e *tsfgHirExpr) bool {
				return e != nil && isNonScalarRefType(e.Type) && rootedInThis(e, 0)
			}
			escapesThisOrMutableField := func(e *tsfgHirExpr) bool {
				return isThisRef(e, 0) || holdsThis(e, 0) || isMutableRootedEscape(e)
			}
			taintContainerTarget := func(recv, val *tsfgHirExpr) {
				if recv != nil && (recv.Kind == "local" || (recv.Kind == "env_var" && recv.EnvDepth == 0)) && val != nil {
					if tgts, isDyn := closureTargetsOfExpr(val, 0); len(tgts) > 0 || isDyn {
						markContClosureAlias(recv.Name, tgts)
						if isDyn {
							markDynContClosureAlias(recv.Name)
						}
					}
					if cTgts, cDyn := containerClosureTargetsOfExpr(val, 0); len(cTgts) > 0 || cDyn {
						markContClosureAlias(recv.Name, cTgts)
						if cDyn {
							markDynContClosureAlias(recv.Name)
						}
					}
				}
				if !escapesThisOrMutableField(val) {
					return
				}
				if recv != nil && (recv.Kind == "local" || (recv.Kind == "env_var" && recv.EnvDepth == 0)) {
					if isThisRef(val, 0) || holdsThis(val, 0) {
						markContainer(recv.Name)
					}
					if isMutableRootedEscape(val) {
						markFieldAlias(recv.Name)
					}
					return
				}
				if recv != nil && recv.Kind == "global" && recv.Target != "" {
					if markCtorGlobal(ctorGlobalThisContainers, hf.ID, recv.Target) {
						progressed = true
					}
				}
				markMut()
			}

			taintCallbackParam := func(cb *tsfgHirExpr, paramIdx int, asThis, asContainer, asField bool) {
				if cb == nil {
					return
				}
				if cb.Kind != "closure" && cb.Kind != "fn_ref" {
					markMut()
					return
				}
				cbFn := c.fnByID[cb.Target]
				if cbFn == nil {
					markMut()
					return
				}
				addThisCall(hf.ID, cbFn.ID)
				offset := 0
				if cbFn.OwnerClass != "" && len(cbFn.Params) > 0 && cbFn.Params[0].Name == "this" {
					offset = 1
				}
				idx := paramIdx + offset
				if idx < 0 || idx >= len(cbFn.Params) {
					return
				}
				pname := cbFn.Params[idx].Name
				if pname == "" {
					return
				}
				if asThis {
					if thisAliasesByFn[cbFn.ID] == nil {
						thisAliasesByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisAliasesByFn[cbFn.ID][pname] {
						thisAliasesByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
				if asContainer {
					if thisContainersByFn[cbFn.ID] == nil {
						thisContainersByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisContainersByFn[cbFn.ID][pname] {
						thisContainersByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
				if asField {
					if thisFieldAliasesByFn[cbFn.ID] == nil {
						thisFieldAliasesByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisFieldAliasesByFn[cbFn.ID][pname] {
						thisFieldAliasesByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
			}
			taintCallbackClosureParam := func(cb *tsfgHirExpr, paramIdx int, tgts []string, isDyn bool) {
				if cb == nil || (len(tgts) == 0 && !isDyn) {
					return
				}
				var cbIDs []string
				cbDyn := false
				if (cb.Kind == "closure" || cb.Kind == "fn_ref") && cb.Target != "" {
					cbIDs = []string{cb.Target}
				} else {
					t1, d1 := closureTargetsOfExpr(cb, 0)
					cbIDs = append(cbIDs, t1...)
					if d1 {
						cbDyn = true
					}
					if fieldIdx != nil && fieldIdx.resolveFnVal != nil {
						t2, d2 := fieldIdx.resolveFnVal(hf.ID, cb, 0)
						cbIDs = append(cbIDs, t2...)
						if d2 {
							cbDyn = true
						}
					}
				}
				if cbDyn || len(cbIDs) == 0 {
					if isDyn {
						markMut()
					}
					for _, tgt := range tgts {
						addThisCall(hf.ID, tgt)
					}
					return
				}
				seenCB := map[string]bool{}
				for _, cbID := range cbIDs {
					if cbID == "" || seenCB[cbID] {
						continue
					}
					seenCB[cbID] = true
					cbFn := c.fnByID[cbID]
					if cbFn == nil {
						if isDyn {
							markMut()
						}
						for _, tgt := range tgts {
							addThisCall(hf.ID, tgt)
						}
						continue
					}
					addThisCall(hf.ID, cbFn.ID)
					offset := 0
					if cbFn.OwnerClass != "" && len(cbFn.Params) > 0 && cbFn.Params[0].Name == "this" {
						offset = 1
					}
					idx := paramIdx + offset
					if idx < 0 || idx >= len(cbFn.Params) {
						continue
					}
					pname := cbFn.Params[idx].Name
					if pname == "" {
						continue
					}
					if len(tgts) > 0 {
						if thisClosureAliasesByFn[cbFn.ID] == nil {
							thisClosureAliasesByFn[cbFn.ID] = map[string]map[string]bool{}
						}
						if thisClosureAliasesByFn[cbFn.ID][pname] == nil {
							thisClosureAliasesByFn[cbFn.ID][pname] = map[string]bool{}
						}
						if thisContClosureAliasesByFn[cbFn.ID] == nil {
							thisContClosureAliasesByFn[cbFn.ID] = map[string]map[string]bool{}
						}
						if thisContClosureAliasesByFn[cbFn.ID][pname] == nil {
							thisContClosureAliasesByFn[cbFn.ID][pname] = map[string]bool{}
						}
						for _, tgt := range tgts {
							if tgt != "" {
								if !thisClosureAliasesByFn[cbFn.ID][pname][tgt] {
									thisClosureAliasesByFn[cbFn.ID][pname][tgt] = true
									progressed = true
								}
								if !thisContClosureAliasesByFn[cbFn.ID][pname][tgt] {
									thisContClosureAliasesByFn[cbFn.ID][pname][tgt] = true
									progressed = true
								}
							}
						}
					}
					if isDyn {
						if thisDynClosureAliasesByFn[cbFn.ID] == nil {
							thisDynClosureAliasesByFn[cbFn.ID] = map[string]bool{}
						}
						if !thisDynClosureAliasesByFn[cbFn.ID][pname] {
							thisDynClosureAliasesByFn[cbFn.ID][pname] = true
							progressed = true
						}
						if thisDynContClosureAliasesByFn[cbFn.ID] == nil {
							thisDynContClosureAliasesByFn[cbFn.ID] = map[string]bool{}
						}
						if !thisDynContClosureAliasesByFn[cbFn.ID][pname] {
							thisDynContClosureAliasesByFn[cbFn.ID][pname] = true
							progressed = true
						}
					}
				}
			}

			addArgClosureCalls := func(a *tsfgHirExpr) {
				if isCtor || a == nil {
					return
				}
				cTgts, cDyn := closureTargetsOfExpr(a, 0)
				if cDyn {
					markMut()
				}
				for _, tgt := range cTgts {
					addThisCall(hf.ID, tgt)
				}
				contTgts, contDyn := containerClosureTargetsOfExpr(a, 0)
				if contDyn {
					markMut()
				}
				for _, tgt := range contTgts {
					addThisCall(hf.ID, tgt)
				}
			}

			scanExpr := func(e *tsfgHirExpr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
						recordLocalInit(e.Left.Name, e.Right)
					} else if e.Left != nil && e.Left.Kind == "global" && e.Right != nil {
						addArgClosureCalls(e.Right)
						if escapesThisOrMutableField(e.Right) {
							if isThisRef(e.Right, 0) {
								if markCtorGlobal(ctorGlobalThisAliases, hf.ID, e.Left.Target) {
									progressed = true
								}
							}
							if holdsThis(e.Right, 0) || isMutableRootedEscape(e.Right) {
								if markCtorGlobal(ctorGlobalThisContainers, hf.ID, e.Left.Target) {
									progressed = true
								}
							}
							markMut()
						}
					} else if e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0 && e.Right != nil {
						addArgClosureCalls(e.Right)
						if escapesThisOrMutableField(e.Right) {
						owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						if isThisRef(e.Right, 0) {
							if thisAliasesByFn[owner] == nil {
								thisAliasesByFn[owner] = map[string]bool{}
							}
							if !thisAliasesByFn[owner][e.Left.Name] {
								thisAliasesByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						if holdsThis(e.Right, 0) {
							if thisContainersByFn[owner] == nil {
								thisContainersByFn[owner] = map[string]bool{}
							}
							if !thisContainersByFn[owner][e.Left.Name] {
								thisContainersByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						if isMutableRootedEscape(e.Right) {
							if thisFieldAliasesByFn[owner] == nil {
								thisFieldAliasesByFn[owner] = map[string]bool{}
							}
							if !thisFieldAliasesByFn[owner][e.Left.Name] {
								thisFieldAliasesByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						markMut()
						}
					}
				case "prop_set":
					if rootedInThis(e.Receiver, 0) {
						markMut()
					} else {
						taintContainerTarget(e.Receiver, e.Right)
					}
				case "elem_set":
					rhs := e.Right
					if rhs == nil && len(e.Args) > 0 {
						rhs = e.Args[len(e.Args)-1]
					}
					if rootedInThis(e.Receiver, 0) {
						markMut()
					} else {
						taintContainerTarget(e.Receiver, rhs)
					}
				case "mut_span":
					if rootedInThis(e.Receiver, 0) {
						markMut()
					}
				case "arr_op":
					if isMutatingArrOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					}
					recvHolds := holdsThis(e.Receiver, 0)
					recvRooted := rootedInThis(e.Receiver, 0)
					recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
					if len(e.Args) >= 1 {
						switch e.Op {
						case "forEach", "map", "filter", "find", "findIndex", "some", "every", "flatMap":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
							if recvHolds || recvRooted {
								taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
							}
						case "reduce", "reduceRight":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 3, recvCTgts, recvCDyn)
							if len(e.Args) >= 2 {
								t1, d1 := closureTargetsOfExpr(e.Args[1], 0)
								t2, d2 := containerClosureTargetsOfExpr(e.Args[1], 0)
								taintCallbackClosureParam(e.Args[0], 0, append(t1, t2...), d1 || d2)
							} else {
								taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							}
							initEsc := len(e.Args) >= 2 && escapesThisOrMutableField(e.Args[1])
							if recvHolds || recvRooted || initEsc {
								if initEsc {
									taintCallbackParam(e.Args[0], 0, isThisRef(e.Args[1], 0), holdsThis(e.Args[1], 0), isMutableRootedEscape(e.Args[1]))
								} else if recvHolds || recvRooted {
									taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								}
								if recvHolds || recvRooted {
									taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
									taintCallbackParam(e.Args[0], 3, false, recvHolds, recvRooted)
								}
							}
						case "sort":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
							if recvHolds || recvRooted {
								taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							}
						}
					}
				case "map_op":
					if isMutatingMapOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "set" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					} else if e.Op == "forEach" && len(e.Args) >= 1 {
						addArgClosureCalls(e.Args[0])
						recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
						taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
						recvHolds := holdsThis(e.Receiver, 0)
						recvRooted := rootedInThis(e.Receiver, 0)
						if recvHolds || recvRooted {
							taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
						}
					}
				case "set_op":
					if isMutatingSetOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "add" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					} else if e.Op == "forEach" && len(e.Args) >= 1 {
						addArgClosureCalls(e.Args[0])
						recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
						taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
						recvHolds := holdsThis(e.Receiver, 0)
						recvRooted := rootedInThis(e.Receiver, 0)
						if recvHolds || recvRooted {
							taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
						}
					}
				case "unary":
					if (e.Op == "++" || e.Op == "--") && e.Left != nil && (e.Left.Kind == "prop_get" || e.Left.Kind == "elem_get") && rootedInThis(e.Left.Receiver, 0) {
						markMut()
					}
				case "closure":
					if e.Target != "" {
						addThisCall(hf.ID, e.Target)
					}
				case "prop_get", "opt_prop":
					if rootedInThis(e.Receiver, 0) && e.Name != "" {
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						for _, rawArm := range splitUnionTopLevel(removeNullishUnion(ownerT)) {
							arm := rawArm
							if baseID := c.readonlyViewBase[arm]; baseID != "" {
								arm = baseID
							}
							if otd := c.typeByID[arm]; otd != nil {
								visitedDyn := map[string]bool{}
								var walkDynGet func(dtd *tsfgHirTypeDecl)
								walkDynGet = func(dtd *tsfgHirTypeDecl) {
									if dtd == nil || visitedDyn[dtd.ID] {
										return
									}
									visitedDyn[dtd.ID] = true
									if gs := c.findMethod(dtd, e.Name, "getter"); gs != nil {
										if gs.FunctionID != "" {
											addThisCall(hf.ID, gs.FunctionID)
										} else {
											markMut()
										}
									}
									for _, sub := range subclasses[dtd.ID] {
										walkDynGet(sub)
									}
									if dtd.Kind == "interface" || dtd.Kind == "struct_lit" {
										for _, implID := range dtd.ImplementingID {
											walkDynGet(c.typeByID[implID])
										}
									}
								}
								walkDynGet(otd)
							}
						}
					}
				case "new", "super_ctor":
					callee := c.fnByID[e.Target]
					if callee == nil && e.Kind == "new" {
						if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
							callee = c.fnByID[td.ConstructorID]
						}
					}
					offset := 1
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i+offset >= len(callee.Params) || !isDeepReadonly(callee.Params[i+offset].Type) {
								markMut()
								if callee != nil && i+offset < len(callee.Params) {
									if pname := callee.Params[i+offset].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "method_call", "super_method":
					if isThisRef(e.Receiver, 0) {
						if e.Target != "" {
							addThisCall(hf.ID, e.Target)
						}
						if e.Kind == "method_call" && e.Name != "" {
							addVirtualCall(hf.ID, e.Name)
							ownerT := e.OwnerType
							if ownerT == "" && e.Receiver != nil {
								ownerT = e.Receiver.Type
							}
							if ownerT != "" {
								fTgts, fDyn := collectOwnerFieldClosures(ownerT, e.Name)
								if fDyn {
									markMut()
								}
								for _, tgt := range fTgts {
									addThisCall(hf.ID, tgt)
								}
							}
						}
					} else if rootedInThis(e.Receiver, 0) {
						if e.Target != "" {
							addThisCall(hf.ID, e.Target)
						}
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						if ownerT != "" && e.Name != "" {
							fTgts, fDyn := collectOwnerFieldClosures(ownerT, e.Name)
							if fDyn {
								markMut()
							}
							for _, tgt := range fTgts {
								addThisCall(hf.ID, tgt)
							}
							for _, rawArm := range splitUnionTopLevel(removeNullishUnion(ownerT)) {
								arm := rawArm
								if baseID := c.readonlyViewBase[arm]; baseID != "" {
									arm = baseID
								}
								if otd := c.typeByID[arm]; otd != nil {
									visitedDyn := map[string]bool{}
									foundAnyImpl := false
									hasUnimpl := false
									var walkDyn func(dtd *tsfgHirTypeDecl)
									walkDyn = func(dtd *tsfgHirTypeDecl) {
										if dtd == nil || visitedDyn[dtd.ID] {
											return
										}
										visitedDyn[dtd.ID] = true
										if ms := c.findMethod(dtd, e.Name, "method"); ms != nil {
											if ms.FunctionID != "" {
												addThisCall(hf.ID, ms.FunctionID)
												foundAnyImpl = true
											} else {
												hasUnimpl = true
											}
										}
										if gs := c.findMethod(dtd, e.Name, "getter"); gs != nil {
											if gs.FunctionID != "" {
												addThisCall(hf.ID, gs.FunctionID)
												foundAnyImpl = true
											} else {
												hasUnimpl = true
											}
										}
										for _, sub := range subclasses[dtd.ID] {
											walkDyn(sub)
										}
										if dtd.Kind == "interface" || dtd.Kind == "struct_lit" {
											for _, implID := range dtd.ImplementingID {
												walkDyn(c.typeByID[implID])
											}
										}
									}
									walkDyn(otd)
									if !foundAnyImpl && hasUnimpl {
										markMut()
									}
								}
							}
						}
					}
					callee := c.fnByID[e.Target]
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i+1 >= len(callee.Params) || !isDeepReadonly(callee.Params[i+1].Type) {
								markMut()
								if callee != nil && i+1 < len(callee.Params) {
									if pname := callee.Params[i+1].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "call":
					callee := c.fnByID[e.Target]
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i >= len(callee.Params) || !isDeepReadonly(callee.Params[i].Type) {
								markMut()
								if callee != nil && i < len(callee.Params) {
									if pname := callee.Params[i].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "call_indirect", "opt_call":
					cbTgts, cbDyn := closureTargetsOfExpr(e.Receiver, 0)
					if cbDyn {
						markMut()
					}
					for _, tgt := range cbTgts {
						addThisCall(hf.ID, tgt)
					}
					for _, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							markMut()
						}
					}
				}
			}
			scanStmt := func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					recordLocalInit(st.Name, st.Expr)
				}
				if st.Kind == "for_of" {
					if holdsThis(st.Expr, 0) {
						if st.Name != "" {
							markAlias(st.Name)
							markContainer(st.Name)
						}
						for _, iv := range st.IterVars {
							markAlias(iv)
							markContainer(iv)
						}
					}
					if rootedInThis(st.Expr, 0) {
						if st.Name != "" {
							markFieldAlias(st.Name)
						}
						for _, iv := range st.IterVars {
							markFieldAlias(iv)
						}
					}
					if cTgts, cDyn := containerClosureTargetsOfExpr(st.Expr, 0); len(cTgts) > 0 || cDyn {
						if st.Name != "" {
							markClosureAlias(st.Name, cTgts)
							markContClosureAlias(st.Name, cTgts)
							if cDyn {
								markDynClosureAlias(st.Name)
								markDynContClosureAlias(st.Name)
							}
						}
						for _, iv := range st.IterVars {
							markClosureAlias(iv, cTgts)
							markContClosureAlias(iv, cTgts)
							if cDyn {
								markDynClosureAlias(iv)
								markDynContClosureAlias(iv)
							}
						}
					}
				}
				if st.Kind == "throw" && st.Expr != nil {
					if escapesThisOrMutableField(st.Expr) {
						markMut()
					}
					thTgts, thDyn := closureTargetsOfExpr(st.Expr, 0)
					if thDyn {
						markMut()
					}
					for _, tgt := range thTgts {
						addThisCall(hf.ID, tgt)
					}
					addArgClosureCalls(st.Expr)
				}
				if st.Kind == "try" && st.CatchVar != "" {
					walkHirStmts(st.Body, func(inner *tsfgHirStmt) {
						if inner.Kind == "throw" && inner.Expr != nil {
							recordLocalInit(st.CatchVar, inner.Expr)
						}
					}, func(innerE *tsfgHirExpr) {
						switch innerE.Kind {
						case "call", "method_call", "super_method", "call_indirect", "opt_call", "new":
							taintsCatch := escapesThisOrMutableField(innerE.Receiver)
							if !taintsCatch {
								for _, a := range innerE.Args {
									if escapesThisOrMutableField(a) {
										taintsCatch = true
										break
									}
								}
							}
							if !taintsCatch {
								for _, oc := range ownerClassesForFn(hf.ID) {
									if len(ctorGlobalThisAliases[oc]) > 0 || len(ctorGlobalThisContainers[oc]) > 0 {
										taintsCatch = true
										break
									}
								}
							}
							if taintsCatch {
								markAlias(st.CatchVar)
								markContainer(st.CatchVar)
								markFieldAlias(st.CatchVar)
							}
						}
					})
				}
				if st.Kind == "return" && st.Expr != nil {
					if escapesThisOrMutableField(st.Expr) && !isDeepReadonly(hf.ReturnType) {
						if removeNullishUnion(hf.ReturnType) == "unknown" {
							markMut()
						} else if !returnEscapesMutable[hf.ID] {
							returnEscapesMutable[hf.ID] = true
							progressed = true
						}
					}
					retTgts, retDyn := closureTargetsOfExpr(st.Expr, 0)
					if retDyn {
						markMut()
					}
					for _, tgt := range retTgts {
						addThisCall(hf.ID, tgt)
					}
					contRetTgts, contRetDyn := containerClosureTargetsOfExpr(st.Expr, 0)
					if contRetDyn {
						markMut()
					}
					for _, tgt := range contRetTgts {
						addThisCall(hf.ID, tgt)
					}
					if hf.Kind == "getter" && !retDyn && len(retTgts) == 0 && resolveReturnFnVal != nil {
						rmRet := removeNullishUnion(hf.ReturnType)
						rmExpr := removeNullishUnion(st.Expr.Type)
						rArms, _, _, rUnk := c.extractCallableArms(rmRet)
						eArms, _, _, eUnk := c.extractCallableArms(rmExpr)
						if len(rArms) > 0 || rUnk || rmRet == "unknown" || len(eArms) > 0 || eUnk || rmExpr == "unknown" {
							gTgts, gDyn := resolveReturnFnVal(hf.ID, st.Expr, 0)
							if gDyn {
								markMut()
							}
							for _, tgt := range gTgts {
								addThisCall(hf.ID, tgt)
							}
						}
					}
				}
			}
			walkHirStmts(hf.Body, scanStmt, scanExpr)
		}
		if !progressed && pass > 0 {
			break
		}
	}
	// Include $bridge methods' DirectCalls so arrow-field interface bridges propagate `mutatesThis` too!
	for _, hf := range c.functions {
		if strings.HasSuffix(hf.ID, "$bridge") && len(hf.DirectCalls) > 0 {
			if thisMethodCallsSet[hf.ID] == nil {
				thisMethodCallsSet[hf.ID] = map[string]bool{}
			}
			for _, dc := range hf.DirectCalls {
				thisMethodCallsSet[hf.ID][dc] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for callerID, callees := range thisMethodCallsSet {
			if mutatesThis[callerID] {
				continue
			}
			for cid := range callees {
				if mutatesThis[cid] {
					mutatesThis[callerID] = true
					changed = true
					break
				}
			}
		}
	}
	return &tsfgReadonlyMutAnalysis{
		c:                    c,
		mutatesThis:          mutatesThis,
		returnEscapesMutable: returnEscapesMutable,
		thisMethodCallsSet:   thisMethodCallsSet,
		thisVirtualCallsSet:  thisVirtualCallsSet,
		subclasses:           subclasses,
		collectFieldClosures: collectFieldClosures,
		fieldIdx:             fieldIdx,
		isDeepReadonly:       isDeepReadonly,
	}
}

func (c *hirCompiler) checkReadonlyMethodMutations(fieldIdx *tsfgFieldClosureIndex) {
	analysis := c.analyzeReadonlyMutations(fieldIdx)
	emitRoMutDiag := func(hf *tsfgHirFunction, kindLabel, memberName, baseName string, sp tsfgHirSpan) {
		code := "r01-d-scalar-type"
		rule := "r01-conversions"
		if hf.Kind == "ecs_system" {
			code = "r10-kernel-illegal-effect"
			rule = "r01-kernel"
		}
		c.appendDiag(tsfgHirDiagnostic{
			Code:     code,
			RuleID:   rule,
			Phase:    "types",
			Severity: "error",
			Message:  fmt.Sprintf("cannot invoke mutating %s '%s' on Readonly<%s>", kindLabel, memberName, baseName),
			Span:     sp,
		})
	}
	type roContPropRef struct {
		baseTD   *tsfgHirTypeDecl
		baseName string
		propName string
		deepView bool
	}
	type roFrameVarKey struct {
		fnID string
		name string
	}
	closureParent := map[string]string{}
	for _, hf := range c.functions {
		walkHirStmts(hf.Body, nil, func(e *tsfgHirExpr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}
	ownerFrameForEnvVar := func(fnID string, envDepth int) string {
		ownerID, _ := c.resolveEnvVarOwnerFrame(fnID, envDepth, closureParent)
		return ownerID
	}
	roContVars := map[roFrameVarKey][]roContPropRef{}
	addRoContRefs := func(dst *[]roContPropRef, refs []roContPropRef) bool {
		changed := false
		for _, r := range refs {
			dup := false
			for _, ex := range *dst {
				if ex.baseTD == r.baseTD && ex.propName == r.propName && ex.deepView == r.deepView {
					dup = true
					break
				}
			}
			if !dup {
				*dst = append(*dst, r)
				changed = true
			}
		}
		return changed
	}
	var roContRefsOf func(fnID string, e *tsfgHirExpr, depth int) []roContPropRef
	roContRefsOf = func(fnID string, e *tsfgHirExpr, depth int) []roContPropRef {
		if e == nil || depth > 12 {
			return nil
		}
		switch e.Kind {
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			if ownerT == "" || e.Name == "" {
				return nil
			}
			var out []roContPropRef
			for _, arm := range splitUnionTopLevel(removeNullishUnion(ownerT)) {
				if baseID := c.readonlyViewBase[arm]; baseID != "" {
					baseTD := c.typeByID[baseID]
					baseName := baseID
					if baseTD != nil {
						baseName = baseTD.Name
					}
					out = append(out, roContPropRef{baseTD: baseTD, baseName: baseName, propName: e.Name, deepView: strings.HasPrefix(arm, "ro:deep:")})
				} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
					baseTD := c.typeByID[arm]
					baseName := arm
					if baseTD != nil {
						baseName = baseTD.Name
					}
					out = append(out, roContPropRef{baseTD: baseTD, baseName: baseName, propName: e.Name, deepView: false})
				}
			}
			return out
		case "local":
			return roContVars[roFrameVarKey{fnID: fnID, name: e.Name}]
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return roContVars[roFrameVarKey{fnID: owner, name: e.Name}]
		case "cast", "non_null", "spread":
			return roContRefsOf(fnID, e.Left, depth+1)
		case "assign":
			return roContRefsOf(fnID, e.Right, depth+1)
		case "ternary":
			return append(roContRefsOf(fnID, e.Then, depth+1), roContRefsOf(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(roContRefsOf(fnID, e.Left, depth+1), roContRefsOf(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(roContRefsOf(fnID, e.Left, depth+1), roContRefsOf(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return roContRefsOf(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "toReversed" || e.Op == "flat" || e.Op == "values" || e.Op == "entries" {
				out := roContRefsOf(fnID, e.Receiver, depth+1)
				if e.Op == "concat" {
					for _, a := range e.Args {
						out = append(out, roContRefsOf(fnID, a, depth+1)...)
					}
				}
				return out
			}
		case "map_op", "set_op":
			if e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
				return roContRefsOf(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}
	for {
		changed := false
		for _, hf := range c.functions {
			walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if refs := roContRefsOf(hf.ID, st.Expr, 0); len(refs) > 0 {
						k := roFrameVarKey{fnID: hf.ID, name: st.Name}
						cur := roContVars[k]
						if addRoContRefs(&cur, refs) {
							roContVars[k] = cur
							changed = true
						}
					}
				}
			}, func(e *tsfgHirExpr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || e.Left.Kind == "env_var") && e.Right != nil {
					if refs := roContRefsOf(hf.ID, e.Right, 0); len(refs) > 0 {
						owner := hf.ID
						if e.Left.Kind == "env_var" {
							owner = ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						}
						k := roFrameVarKey{fnID: owner, name: e.Left.Name}
						cur := roContVars[k]
						if addRoContRefs(&cur, refs) {
							roContVars[k] = cur
							changed = true
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}
	// Verify that stripping Readonly<T> / DeepReadonly<T> into a structural interface or inline object type
	// (including through function variance, nested wrappers, conditional/nullish branches, default params,
	// or object spreads `{ ...b }`) never exposes a member holding mutating/escaping closures.
	var checkReadonlyStrip func(hf *tsfgHirFunction, srcType, dstType string, sp tsfgHirSpan, depth int, visited map[string]bool)
	checkReadonlyStrip = func(hf *tsfgHirFunction, srcType, dstType string, sp tsfgHirSpan, depth int, visited map[string]bool) {
		if srcType == "" || dstType == "" || srcType == dstType || depth > 12 {
			return
		}
		if visited == nil {
			visited = map[string]bool{}
		}
		vKey := srcType + "=>" + dstType
		if visited[vKey] {
			return
		}
		visited[vKey] = true
		defer delete(visited, vKey)

		srcParts := splitUnionTopLevel(removeNullishUnion(srcType))
		dstParts := splitUnionTopLevel(removeNullishUnion(dstType))
		if len(srcParts) == 0 || len(dstParts) == 0 {
			return
		}
		emitStrip := func(baseName, dstName, memberName string) {
			code := "r01-d-scalar-type"
			rule := "r01-conversions"
			if hf != nil && hf.Kind == "ecs_system" {
				code = "r10-kernel-illegal-effect"
				rule = "r01-kernel"
			}
			c.appendDiag(tsfgHirDiagnostic{
				Code:     code,
				RuleID:   rule,
				Phase:    "types",
				Severity: "error",
				Message:  fmt.Sprintf("cannot strip Readonly<%s> protection into '%s': member '%s' exposes mutating or escaping closures", baseName, dstName, memberName),
				Span:     sp,
			})
		}
		extractSig := func(arm string) ([]string, string, bool) {
			if ps, rt, ok := parseFnSigType(arm); ok {
				return ps, rt, true
			}
			if td := c.typeByID[arm]; td != nil {
				if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
					ps, rt := c.resolveMethodSlotSig(*cs)
					return ps, rt, true
				}
			}
			return nil, "", false
		}
		for _, sArm := range srcParts {
			for _, dArm := range dstParts {
				if sArm == dArm {
					continue
				}
				// Recurse across function signatures (covariant return + contravariant parameters).
				if sPs, sRet, okS := extractSig(sArm); okS {
					if dPs, dRet, okD := extractSig(dArm); okD {
						checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
						for i := 0; i < len(sPs) && i < len(dPs); i++ {
							checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
						}
						continue
					}
				}
				// Recurse across matching container wrappers (`ReadonlyArray<ro:deep:Box>` -> `ReadonlyArray<IReadFns>`, etc.)
				if sEl, _, okS := parseArrayLikeElem(sArm); okS {
					if dEl, _, okD := parseArrayLikeElem(dArm); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sK, sV, okS := parseTwoGenericTypeArgs(sArm, "ReadonlyMap"); okS {
					if dK, dV, okD := parseTwoGenericTypeArgs(dArm, "ReadonlyMap"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
				}
				if sK, sV, okS := parseTwoGenericTypeArgs(sArm, "Map"); okS {
					if dK, dV, okD := parseTwoGenericTypeArgs(dArm, "ReadonlyMap"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
					if dK, dV, okD := parseTwoGenericTypeArgs(dArm, "Map"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
				}
				if sEl, okS := parseGenericTypeArg(sArm, "ReadonlySet"); okS {
					if dEl, okD := parseGenericTypeArg(dArm, "ReadonlySet"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sEl, okS := parseGenericTypeArg(sArm, "Set"); okS {
					if dEl, okD := parseGenericTypeArg(dArm, "ReadonlySet"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
					if dEl, okD := parseGenericTypeArg(dArm, "Set"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sElems, _, okS := parseTupleOrEmpty(sArm); okS {
					if dElems, _, okD := parseTupleOrEmpty(dArm); okD && len(sElems) == len(dElems) {
						for i := range sElems {
							checkReadonlyStrip(hf, sElems[i], dElems[i], sp, depth+1, visited)
						}
						continue
					}
				}
				baseID := c.readonlyViewBase[sArm]
				if baseID == "" {
					// Recurse across non-readonly wrapper structs/interfaces/classes (e.g. `{ inner: ro:deep:Box }` -> `{ readonly inner: IReadFns }`).
					srcTD := c.typeByID[sArm]
					dstTD := c.typeByID[dArm]
					if srcTD != nil && dstTD != nil {
						for _, df := range dstTD.Fields {
							srcFT, _ := c.resolveMemberField(sArm, df.Name)
							if srcFT == "" {
								if sg := c.findMethod(srcTD, df.Name, "getter"); sg != nil {
									_, srcFT = c.resolveMethodSlotSig(*sg)
								}
							}
							if srcFT != "" && srcFT != df.Type {
								checkReadonlyStrip(hf, srcFT, df.Type, sp, depth+1, visited)
							}
						}
						for _, dm := range dstTD.Methods {
							if dm.Kind == "getter" {
								_, dRet := c.resolveMethodSlotSig(dm)
								srcFT, _ := c.resolveMemberField(sArm, dm.Name)
								if srcFT == "" {
									if sg := c.findMethod(srcTD, dm.Name, "getter"); sg != nil {
										_, srcFT = c.resolveMethodSlotSig(*sg)
									}
								}
								if srcFT != "" && dRet != "" && srcFT != dRet {
									checkReadonlyStrip(hf, srcFT, dRet, sp, depth+1, visited)
								}
							} else if dm.Kind == "method" {
								dPs, dRet := c.resolveMethodSlotSig(dm)
								if sm := c.findMethod(srcTD, dm.Name, "method"); sm != nil {
									sPs, sRet := c.resolveMethodSlotSig(*sm)
									checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
									for i := 0; i < len(sPs) && i < len(dPs); i++ {
										checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
									}
								}
							}
						}
					}
					continue
				}
				if strings.HasPrefix(dArm, "ro:") || c.readonlyViewBase[dArm] != "" {
					continue
				}
				dstTD := c.typeByID[dArm]
				if dstTD == nil || (dstTD.Kind != "interface" && dstTD.Kind != "struct_lit") {
					continue
				}
				baseTD := c.typeByID[baseID]
				if baseTD == nil {
					continue
				}
				deepView := strings.HasPrefix(sArm, "ro:deep:")
				resolveRoMemberType := func(name string) string {
					srcFT, _ := c.resolveMemberField(sArm, name)
					if srcFT == "" {
						if sg := c.findMethod(c.typeByID[sArm], name, "getter"); sg != nil {
							_, srcFT = c.resolveMethodSlotSig(*sg)
							if deepView && srcFT != "" {
								srcFT = c.makeDeepReadonlyType(srcFT, 0)
							}
						}
					}
					return srcFT
				}
				reported := false
				for _, f := range dstTD.Fields {
					dstDeep := deepView && analysis.isDeepReadonly != nil && analysis.isDeepReadonly(f.Type)
					if analysis.containerFieldClosureMutatesOnBaseView(baseTD, f.Name, dstDeep) ||
						analysis.fieldClosureMutatesOnBaseView(baseTD, f.Name, dstDeep) ||
						analysis.methodMutatesOnBaseView(baseTD, f.Name, "", dstDeep) {
						emitStrip(baseTD.Name, dstTD.Name, f.Name)
						reported = true
						break
					}
					if srcFT := resolveRoMemberType(f.Name); srcFT != "" && srcFT != f.Type {
						checkReadonlyStrip(hf, srcFT, f.Type, sp, depth+1, visited)
					}
				}
				if reported {
					continue
				}
				for _, m := range dstTD.Methods {
					if m.Kind == "getter" || m.Kind == "method" {
						dstDeep := deepView && analysis.isDeepReadonly != nil && analysis.isDeepReadonly(m.ReturnType)
						if analysis.methodMutatesOnBaseView(baseTD, m.Name, "", dstDeep) ||
							analysis.fieldClosureMutatesOnBaseView(baseTD, m.Name, dstDeep) ||
							analysis.containerFieldClosureMutatesOnBaseView(baseTD, m.Name, dstDeep) {
							emitStrip(baseTD.Name, dstTD.Name, m.Name)
							break
						}
						if m.Kind == "getter" {
							_, dRet := c.resolveMethodSlotSig(m)
							if srcFT := resolveRoMemberType(m.Name); srcFT != "" && dRet != "" && srcFT != dRet {
								checkReadonlyStrip(hf, srcFT, dRet, sp, depth+1, visited)
							}
						} else if m.Kind == "method" {
							dPs, dRet := c.resolveMethodSlotSig(m)
							if sm := c.findMethod(c.typeByID[sArm], m.Name, "method"); sm != nil {
								sPs, sRet := c.resolveMethodSlotSig(*sm)
								if deepView && sRet != "" {
									sRet = c.makeDeepReadonlyType(sRet, 0)
								}
								checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
								for i := 0; i < len(sPs) && i < len(dPs); i++ {
									checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
								}
							}
						}
					}
				}
			}
		}
	}
	var checkReadonlyStripExpr func(hf *tsfgHirFunction, e *tsfgHirExpr, dstType string, sp tsfgHirSpan, depth int)
	checkReadonlyStripExpr = func(hf *tsfgHirFunction, e *tsfgHirExpr, dstType string, sp tsfgHirSpan, depth int) {
		if e == nil || dstType == "" || depth > 16 {
			return
		}
		checkReadonlyStrip(hf, e.Type, dstType, sp, 0, nil)
		switch e.Kind {
		case "cast", "non_null":
			checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
		case "ternary":
			checkReadonlyStripExpr(hf, e.Then, dstType, sp, depth+1)
			checkReadonlyStripExpr(hf, e.Else, dstType, sp, depth+1)
		case "nullish":
			checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
			checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
				checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				checkReadonlyStripExpr(hf, e.Args[len(e.Args)-1], dstType, sp, depth+1)
			}
		case "assign":
			checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
		case "closure":
			if cf := c.fnByID[e.Target]; cf != nil {
				checkReadonlyStrip(hf, fnSignatureType(cf), dstType, sp, 0, nil)
			}
		}
	}
	var checkReadonlySpreadExpr func(hf *tsfgHirFunction, e *tsfgHirExpr, overridden map[string]bool, sp tsfgHirSpan, depth int)
	checkReadonlySpreadExpr = func(hf *tsfgHirFunction, e *tsfgHirExpr, overridden map[string]bool, sp tsfgHirSpan, depth int) {
		if e == nil || depth > 16 {
			return
		}
		checkType := func(ty string) {
			for _, arm := range splitUnionTopLevel(removeNullishUnion(ty)) {
				baseID := c.readonlyViewBase[arm]
				deepView := strings.HasPrefix(arm, "ro:deep:")
				var baseTD *tsfgHirTypeDecl
				var guarded map[string]bool
				if baseID != "" {
					baseTD = c.typeByID[baseID]
				} else if g := c.readonlyGuardedMembers[arm]; len(g) > 0 {
					baseTD = c.typeByID[arm]
					guarded = g
				}
				if baseTD == nil {
					continue
				}
				seenField := map[string]bool{}
				reported := false
				for cur := baseTD; cur != nil && !reported; cur = c.typeByID[cur.BaseClass] {
					for _, f := range cur.Fields {
						if f.Name == "" || seenField[f.Name] || overridden[f.Name] {
							continue
						}
						seenField[f.Name] = true
						if guarded != nil && !guarded[f.Name] {
							continue
						}
						if analysis.fieldClosureMutatesOnBaseView(baseTD, f.Name, deepView) ||
							analysis.containerFieldClosureMutatesOnBaseView(baseTD, f.Name, deepView) {
							emitRoMutDiag(hf, "spread field", f.Name, baseTD.Name, sp)
							reported = true
							break
						}
					}
					if cur.BaseClass == "" {
						break
					}
				}
				if !reported && (baseTD.Kind == "struct_lit" || baseTD.Kind == "interface") {
					for _, m := range baseTD.Methods {
						if m.Kind == "getter" && !overridden[m.Name] && (guarded == nil || guarded[m.Name]) {
							if analysis.methodMutatesOnBaseView(baseTD, m.Name, "", deepView) ||
								analysis.fieldClosureMutatesOnBaseView(baseTD, m.Name, deepView) ||
								analysis.containerFieldClosureMutatesOnBaseView(baseTD, m.Name, deepView) {
								emitRoMutDiag(hf, "spread getter", m.Name, baseTD.Name, sp)
								break
							}
						}
					}
				}
			}
		}
		checkType(e.Type)
		switch e.Kind {
		case "cast", "non_null":
			checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
		case "ternary":
			checkReadonlySpreadExpr(hf, e.Then, overridden, sp, depth+1)
			checkReadonlySpreadExpr(hf, e.Else, overridden, sp, depth+1)
		case "nullish":
			checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
			checkReadonlySpreadExpr(hf, e.Right, overridden, sp, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
				checkReadonlySpreadExpr(hf, e.Right, overridden, sp, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				checkReadonlySpreadExpr(hf, e.Args[len(e.Args)-1], overridden, sp, depth+1)
			}
		}
	}
	for _, g := range c.globals {
		if g != nil && g.InitExpr != nil {
			checkReadonlyStripExpr(nil, g.InitExpr, g.Type, g.Span, 0)
		}
	}
	for _, hf := range c.functions {
		checkRoContExtract := func(recv *tsfgHirExpr, sp tsfgHirSpan) {
			for _, ref := range roContRefsOf(hf.ID, recv, 0) {
				if analysis.containerFieldClosureMutatesOnBaseView(ref.baseTD, ref.propName, ref.deepView) {
					emitRoMutDiag(hf, "container closure", ref.propName, ref.baseName, sp)
					return
				}
			}
		}
		onExpr := func(e *tsfgHirExpr) {
			switch e.Kind {
			case "elem_get", "opt_elem", "read_span", "mut_span":
				checkRoContExtract(e.Receiver, e.Span)
			case "spread":
				checkRoContExtract(e.Left, e.Span)
			case "cast":
				if e.Left != nil && e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
				}
			case "ternary":
				if e.Type != "" {
					checkReadonlyStripExpr(hf, e.Then, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Else, e.Type, e.Span, 0)
				}
			case "nullish":
				if e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Right, e.Type, e.Span, 0)
				}
			case "binary":
				if (e.Op == "&&" || e.Op == "||") && e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Right, e.Type, e.Span, 0)
				}
			case "array_lit":
				elT, _, _ := parseArrayLikeElem(e.Type)
				for _, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && elT != "" {
						checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
					}
				}
			case "tuple_lit":
				tupElems, _, _ := parseTupleOrEmpty(e.Type)
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(tupElems) {
						checkReadonlyStripExpr(hf, a, tupElems[i], e.Span, 0)
					}
				}
			case "object_lit":
				for pi, p := range e.Props {
					if p.Spread {
						overridden := map[string]bool{}
						for pj := pi + 1; pj < len(e.Props); pj++ {
							if !e.Props[pj].Spread && e.Props[pj].Key != "" {
								overridden[e.Props[pj].Key] = true
							}
						}
						checkReadonlySpreadExpr(hf, p.Value, overridden, e.Span, 0)
						continue
					}
					checkRoContExtract(p.Value, e.Span)
					if p.Value != nil && p.Key != "" && e.Type != "" {
						if ft, fIdx := c.resolveMemberField(e.Type, p.Key); fIdx >= 0 && ft != "" {
							checkReadonlyStripExpr(hf, p.Value, ft, e.Span, 0)
						}
					}
				}
			case "call", "call_indirect", "opt_call", "new", "super_ctor", "super_method":
				var paramTypes []string
				if e.Kind == "call_indirect" || e.Kind == "opt_call" {
					if e.Receiver != nil {
						if ps, _, ok := parseFnSigType(removeNullishUnion(e.Receiver.Type)); ok {
							paramTypes = ps
						}
					}
				} else {
					callee := c.fnByID[e.Target]
					if callee == nil && e.Kind == "new" {
						if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
							callee = c.fnByID[td.ConstructorID]
						}
					}
					if callee != nil {
						pOff := 0
						if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
							pOff = 1
						}
						for pi := pOff; pi < len(callee.Params); pi++ {
							paramTypes = append(paramTypes, callee.Params[pi].Type)
						}
					}
				}
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(paramTypes) {
						checkReadonlyStripExpr(hf, a, paramTypes[i], e.Span, 0)
					}
				}
			case "method_call":
				checkRoContExtract(e.Receiver, e.Span)
				var paramTypes []string
				if callee := c.fnByID[e.Target]; callee != nil {
					pOff := 0
					if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
						pOff = 1
					}
					for pi := pOff; pi < len(callee.Params); pi++ {
						paramTypes = append(paramTypes, callee.Params[pi].Type)
					}
				} else if e.OwnerType != "" && e.Name != "" {
					for _, arm := range splitUnionTopLevel(removeNullishUnion(e.OwnerType)) {
						if otd := c.typeByID[arm]; otd != nil {
							if ms := c.findMethod(otd, e.Name, "method"); ms != nil {
								paramTypes, _ = c.resolveMethodSlotSig(*ms)
								break
							}
						}
					}
				}
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(paramTypes) {
						checkReadonlyStripExpr(hf, a, paramTypes[i], e.Span, 0)
					}
				}
			case "prop_set":
				rhs := assignRHS(e)
				checkRoContExtract(rhs, e.Span)
				if rhs != nil && e.Name != "" {
					ownerT := e.OwnerType
					if ownerT == "" && e.Receiver != nil {
						ownerT = e.Receiver.Type
					}
					if ft, fIdx := c.resolveMemberField(ownerT, e.Name); fIdx >= 0 && ft != "" {
						checkReadonlyStripExpr(hf, rhs, ft, e.Span, 0)
					}
				}
			case "elem_set":
				rhs := assignRHS(e)
				checkRoContExtract(rhs, e.Span)
				if rhs != nil && e.Receiver != nil {
					if elT, _, ok := parseArrayLikeElem(e.Receiver.Type); ok && elT != "" {
						checkReadonlyStripExpr(hf, rhs, elT, e.Span, 0)
					}
				}
			case "assign":
				if e.Left != nil && e.Right != nil {
					if e.Left.Kind == "global" {
						checkRoContExtract(e.Right, e.Span)
					}
					if e.Left.Type != "" {
						checkReadonlyStripExpr(hf, e.Right, e.Left.Type, e.Span, 0)
					}
				}
			case "map_op":
				if e.Op != "size" && e.Op != "has" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op == "set" {
					kT, vT := "", ""
					if e.Receiver != nil {
						kT, vT, _ = parseTwoGenericTypeArgs(removeNullishUnion(e.Receiver.Type), "Map")
					}
					for i, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && i == 0 && kT != "" {
							checkReadonlyStripExpr(hf, a, kT, e.Span, 0)
						} else if a != nil && i == 1 && vT != "" {
							checkReadonlyStripExpr(hf, a, vT, e.Span, 0)
						}
					}
				}
			case "set_op":
				if e.Op != "size" && e.Op != "has" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op == "add" {
					elT := ""
					if e.Receiver != nil {
						elT, _ = parseGenericTypeArg(removeNullishUnion(e.Receiver.Type), "Set")
					}
					for _, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && elT != "" {
							checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
						}
					}
				}
			case "arr_op":
				if e.Op != "length" && e.Op != "indexOf" && e.Op != "includes" && e.Op != "slice" && e.Op != "concat" && e.Op != "reverse" && e.Op != "toReversed" && e.Op != "flat" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op != "indexOf" && e.Op != "includes" {
					elT := ""
					if e.Receiver != nil && (e.Op == "push" || e.Op == "unshift" || e.Op == "fill") {
						elT, _, _ = parseArrayLikeElem(e.Receiver.Type)
					}
					for _, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && elT != "" {
							checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
						}
					}
				}
			}
			if e.Kind == "prop_set" && e.Name != "" {
				ownerT := e.OwnerType
				if ownerT == "" && e.Receiver != nil {
					ownerT = e.Receiver.Type
				}
				for _, arm := range splitUnionTopLevel(removeNullishUnion(ownerT)) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseName := baseID
						if baseTD := c.typeByID[baseID]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Name, baseName, e.Span)
						break
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseName := arm
						if baseTD := c.typeByID[arm]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Name, baseName, e.Span)
						break
					}
				}
			} else if e.Kind == "unary" && (e.Op == "++" || e.Op == "--") && e.Left != nil && e.Left.Kind == "prop_get" && e.Left.Name != "" {
				ownerT := e.Left.OwnerType
				if ownerT == "" && e.Left.Receiver != nil {
					ownerT = e.Left.Receiver.Type
				}
				for _, arm := range splitUnionTopLevel(removeNullishUnion(ownerT)) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseName := baseID
						if baseTD := c.typeByID[baseID]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Left.Name, baseName, e.Span)
						break
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Left.Name] {
						baseName := arm
						if baseTD := c.typeByID[arm]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Left.Name, baseName, e.Span)
						break
					}
				}
			} else if e.Kind == "method_call" && e.OwnerType != "" && e.Name != "" {
				for _, arm := range splitUnionTopLevel(e.OwnerType) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseTD := c.typeByID[baseID]
						deepView := strings.HasPrefix(arm, "ro:deep:")
						if analysis.methodMutatesOnBaseView(baseTD, e.Name, e.Target, deepView) || analysis.fieldClosureMutatesOnBaseView(baseTD, e.Name, deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "method", e.Name, baseName, e.Span)
							break
						}
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseTD := c.typeByID[arm]
						if analysis.methodMutatesOnBase(baseTD, e.Name, e.Target) || analysis.fieldClosureMutatesOnBase(baseTD, e.Name) {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "method", e.Name, baseName, e.Span)
							break
						}
					}
				}
			} else if (e.Kind == "prop_get" || e.Kind == "opt_prop") && e.OwnerType != "" && e.Name != "" {
				for _, arm := range splitUnionTopLevel(e.OwnerType) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseTD := c.typeByID[baseID]
						deepView := strings.HasPrefix(arm, "ro:deep:")
						if analysis.fieldClosureMutatesOnBaseView(baseTD, e.Name, deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "arrow property", e.Name, baseName, e.Span)
							break
						}
						if analysis.methodMutatesOnBaseView(baseTD, e.Name, "", deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "getter", e.Name, baseName, e.Span)
							break
						}
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseTD := c.typeByID[arm]
						if analysis.fieldClosureMutatesOnBase(baseTD, e.Name) {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "arrow property", e.Name, baseName, e.Span)
							break
						}
						if analysis.methodMutatesOnBase(baseTD, e.Name, "") {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "getter", e.Name, baseName, e.Span)
							break
						}
					}
				}
			}
		}
		walkHirStmts(hf.Body, func(st *tsfgHirStmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil && st.Type != "" {
					checkReadonlyStripExpr(hf, st.Expr, st.Type, st.Span, 0)
				}
			case "for_of", "return", "throw":
				if st.Expr != nil {
					checkRoContExtract(st.Expr, st.Span)
					if st.Kind == "return" && hf.ReturnType != "" {
						checkReadonlyStripExpr(hf, st.Expr, hf.ReturnType, st.Span, 0)
					}
				}
			}
		}, onExpr)
		for _, p := range hf.Params {
			if p.DefaultVal != nil {
				walkHirExpr(p.DefaultVal, onExpr)
				if p.Type != "" {
					checkReadonlyStripExpr(hf, p.DefaultVal, p.Type, p.Span, 0)
				}
			}
		}
	}
}

type superCtorState struct {
	can0 bool
	can1 bool
}

func mergeSuperCtorState(a, b superCtorState) superCtorState {
	return superCtorState{can0: a.can0 || b.can0, can1: a.can1 || b.can1}
}

func (s superCtorState) reachable() bool {
	return s.can0 || s.can1
}

type superCtorFlowTarget struct {
	label    string
	isLoop   bool
	brkState superCtorState
	cntState superCtorState
}

// validateDerivedCtorSuperCFG verifies that an explicit derived class constructor
// calls super() exactly once on every normal execution path (no missing/partial
// super() on fallthrough or return, no duplicate super(), and no super() inside loops).
func (c *hirCompiler) validateDerivedCtorSuperCFG(stmts []tsfgHirStmt, td *tsfgHirTypeDecl, sf *ast.SourceFile, ctorNode *ast.Node) {
	if td == nil || td.BaseClass == "" {
		return
	}
	dupReported := false
	preSuperThisReported := false
	missingRetReported := false
	var targets []*superCtorFlowTarget
	var retState superCtorState
	thisClosureVars := map[string]bool{}
	varClosureFnIDs := map[string][]string{}
	freshLocalContainers := map[string]bool{}
	escapedCaptureVars := map[string]bool{}
	directAliasEdges := map[string][]string{}
	containsEdges := map[string][]string{}
	containedInEdges := map[string][]string{}
	branchDepth := 0

	addEdge := func(m map[string][]string, a, b string) {
		if a == "" || b == "" || a == b {
			return
		}
		if !slices.Contains(m[a], b) {
			m[a] = append(m[a], b)
		}
	}
	linkDirectAlias := func(a, b string) {
		addEdge(directAliasEdges, a, b)
		addEdge(directAliasEdges, b, a)
	}
	linkContains := func(outer, inner string) {
		addEdge(containsEdges, outer, inner)
		addEdge(containedInEdges, inner, outer)
	}
	allContainedInAliasComp := func(start string) []string {
		if start == "" {
			return nil
		}
		visited := map[string]bool{start: true}
		queue := []string{start}
		seenCh := map[string]bool{}
		var out []string
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			for _, ch := range containsEdges[v] {
				if !seenCh[ch] {
					seenCh[ch] = true
					out = append(out, ch)
				}
			}
			for _, nb := range directAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
		return out
	}

	var rootReceiverLocal func(e *tsfgHirExpr) string
	rootReceiverLocal = func(e *tsfgHirExpr) string {
		for e != nil {
			switch e.Kind {
			case "local":
				return e.Name
			case "env_var":
				if e.EnvDepth == 0 {
					return e.Name
				}
				return ""
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				e = e.Receiver
			case "cast", "non_null":
				e = e.Left
			default:
				return ""
			}
		}
		return ""
	}

	var collectContainedLocals func(e *tsfgHirExpr, out *[]string, depth int)
	collectContainedLocals = func(e *tsfgHirExpr, out *[]string, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "local":
			*out = append(*out, e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				*out = append(*out, e.Name)
			}
		case "cast", "non_null", "spread":
			collectContainedLocals(e.Left, out, depth+1)
		case "ternary":
			collectContainedLocals(e.Then, out, depth+1)
			collectContainedLocals(e.Else, out, depth+1)
		case "nullish":
			collectContainedLocals(e.Left, out, depth+1)
			collectContainedLocals(e.Right, out, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectContainedLocals(e.Left, out, depth+1)
				collectContainedLocals(e.Right, out, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				collectContainedLocals(e.Args[len(e.Args)-1], out, depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				collectContainedLocals(a, out, depth+1)
			}
		case "object_lit":
			for _, p := range e.Props {
				collectContainedLocals(p.Value, out, depth+1)
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			collectContainedLocals(e.Receiver, out, depth+1)
		case "arr_op", "map_op", "set_op":
			collectContainedLocals(e.Receiver, out, depth+1)
			for _, a := range e.Args {
				collectContainedLocals(a, out, depth+1)
			}
		}
	}

	var linkFromRHS func(dst string, e *tsfgHirExpr, isMutStore bool, depth int)
	linkFromRHS = func(dst string, e *tsfgHirExpr, isMutStore bool, depth int) {
		if dst == "" || e == nil || depth > 12 {
			return
		}
		if isMutStore {
			var locals []string
			collectContainedLocals(e, &locals, 0)
			for _, ch := range locals {
				linkContains(dst, ch)
			}
			return
		}
		switch e.Kind {
		case "local":
			linkDirectAlias(dst, e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				linkDirectAlias(dst, e.Name)
			}
		case "cast", "non_null":
			linkFromRHS(dst, e.Left, false, depth+1)
		case "ternary":
			linkFromRHS(dst, e.Then, false, depth+1)
			linkFromRHS(dst, e.Else, false, depth+1)
		case "nullish":
			linkFromRHS(dst, e.Left, false, depth+1)
			linkFromRHS(dst, e.Right, false, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				linkFromRHS(dst, e.Left, false, depth+1)
				linkFromRHS(dst, e.Right, false, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				linkFromRHS(dst, e.Args[len(e.Args)-1], false, depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				var locals []string
				collectContainedLocals(a, &locals, 0)
				for _, ch := range locals {
					linkContains(dst, ch)
				}
			}
		case "object_lit":
			for _, p := range e.Props {
				var locals []string
				collectContainedLocals(p.Value, &locals, 0)
				for _, ch := range locals {
					linkContains(dst, ch)
				}
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" {
				linkContains(recvVar, dst)
				for _, ch := range allContainedInAliasComp(recvVar) {
					linkDirectAlias(dst, ch)
				}
			}
		case "arr_op", "map_op", "set_op":
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" {
				switch e.Op {
				case "slice", "concat", "filter", "reverse", "splice", "toReversed", "toSorted", "toSpliced", "with", "flat", "map":
					for _, ch := range allContainedInAliasComp(recvVar) {
						linkContains(dst, ch)
					}
					for _, a := range e.Args {
						var locals []string
						collectContainedLocals(a, &locals, 0)
						for _, ch := range locals {
							linkContains(dst, ch)
						}
					}
				default:
					linkContains(recvVar, dst)
					for _, ch := range allContainedInAliasComp(recvVar) {
						linkDirectAlias(dst, ch)
					}
				}
			}
		}
	}

	var deleteFreshComponent func(start string)
	var markClosureCapturesEscaped func(fnID string, seen map[string]bool)
	markClosureCapturesEscaped = func(fnID string, seen map[string]bool) {
		if fnID == "" || seen[fnID] {
			return
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return
		}
		for _, capSlot := range fn.Captures {
			if capSlot.Name == "" || capSlot.Name == "this" {
				continue
			}
			escapedCaptureVars[capSlot.Name] = true
			deleteFreshComponent(capSlot.Name)
			for _, cid := range varClosureFnIDs[capSlot.Name] {
				markClosureCapturesEscaped(cid, seen)
			}
		}
		walkHirStmts(fn.Body, nil, func(ex *tsfgHirExpr) {
			if ex == nil {
				return
			}
			if (ex.Kind == "closure" || ex.Kind == "call") && ex.Target != "" {
				markClosureCapturesEscaped(ex.Target, seen)
			}
		})
	}

	deleteFreshComponent = func(start string) {
		if start == "" {
			return
		}
		visited := map[string]bool{start: true}
		queue := []string{start}
		seenFns := map[string]bool{}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			delete(freshLocalContainers, v)
			for _, cid := range varClosureFnIDs[v] {
				markClosureCapturesEscaped(cid, seenFns)
			}
			for _, nb := range directAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
			for _, ch := range containsEdges[v] {
				if !visited[ch] {
					visited[ch] = true
					queue = append(queue, ch)
				}
			}
			for _, parent := range containedInEdges[v] {
				if !visited[parent] {
					visited[parent] = true
					queue = append(queue, parent)
				}
			}
		}
	}

	var isFreshLocalContainerExpr func(e *tsfgHirExpr, depth int) bool
	isFreshLocalContainerExpr = func(e *tsfgHirExpr, depth int) bool {
		if e == nil || depth > 12 {
			return false
		}
		switch e.Kind {
		case "array_lit", "tuple_lit", "object_lit":
			return true
		case "new":
			return strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")
		case "local":
			return freshLocalContainers[e.Name]
		case "env_var":
			return e.EnvDepth == 0 && freshLocalContainers[e.Name]
		case "cast", "non_null":
			return isFreshLocalContainerExpr(e.Left, depth+1)
		case "seq":
			if len(e.Args) > 0 {
				return isFreshLocalContainerExpr(e.Args[len(e.Args)-1], depth+1)
			}
		case "ternary":
			return isFreshLocalContainerExpr(e.Then, depth+1) && isFreshLocalContainerExpr(e.Else, depth+1)
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			return isFreshLocalContainerExpr(e.Receiver, depth+1)
		case "arr_op":
			switch e.Op {
			case "slice", "concat", "filter", "reverse", "toReversed", "toSorted", "toSpliced", "with", "flat":
				return true
			case "pop", "shift", "at", "find", "splice":
				return isFreshLocalContainerExpr(e.Receiver, depth+1)
			}
		case "map_op":
			if e.Op == "get" {
				return isFreshLocalContainerExpr(e.Receiver, depth+1)
			}
		}
		return false
	}

	var markContainersEscaped func(e *tsfgHirExpr, depth int)
	markContainersEscaped = func(e *tsfgHirExpr, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "closure":
			markClosureCapturesEscaped(e.Target, map[string]bool{})
		case "local":
			deleteFreshComponent(e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				deleteFreshComponent(e.Name)
			}
		case "cast", "non_null", "spread":
			markContainersEscaped(e.Left, depth+1)
		case "ternary":
			markContainersEscaped(e.Then, depth+1)
			markContainersEscaped(e.Else, depth+1)
		case "nullish":
			markContainersEscaped(e.Left, depth+1)
			markContainersEscaped(e.Right, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				markContainersEscaped(e.Left, depth+1)
				markContainersEscaped(e.Right, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				markContainersEscaped(e.Args[len(e.Args)-1], depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		case "object_lit":
			for _, p := range e.Props {
				markContainersEscaped(p.Value, depth+1)
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			markContainersEscaped(e.Receiver, depth+1)
		case "arr_op", "map_op", "set_op":
			markContainersEscaped(e.Receiver, depth+1)
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if e.Target != "" {
				markClosureCapturesEscaped(e.Target, map[string]bool{})
			}
			markContainersEscaped(e.Left, depth+1)
			markContainersEscaped(e.Receiver, depth+1)
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		}
	}

	var collectExprClosureIDs func(e *tsfgHirExpr, out *[]string)
	var collectFnBodyClosures func(fnID string, out *[]string, seen map[string]bool)
	collectFnBodyClosures = func(fnID string, out *[]string, seen map[string]bool) {
		if fnID == "" || seen[fnID] {
			return
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return
		}
		walkHirStmts(fn.Body, nil, func(ex *tsfgHirExpr) {
			if ex == nil {
				return
			}
			if ex.Kind == "closure" && ex.Target != "" {
				if !slices.Contains(*out, ex.Target) {
					*out = append(*out, ex.Target)
				}
				collectFnBodyClosures(ex.Target, out, seen)
			} else if ex.Kind == "call" && ex.Target != "" {
				collectFnBodyClosures(ex.Target, out, seen)
			}
		})
	}
	collectExprClosureIDs = func(e *tsfgHirExpr, out *[]string) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "closure":
			if e.Target != "" {
				*out = append(*out, e.Target)
			}
		case "local", "env_var":
			if ids := varClosureFnIDs[e.Name]; len(ids) > 0 {
				*out = append(*out, ids...)
			}
		case "ternary":
			collectExprClosureIDs(e.Then, out)
			collectExprClosureIDs(e.Else, out)
		case "seq":
			if len(e.Args) > 0 {
				collectExprClosureIDs(e.Args[len(e.Args)-1], out)
			}
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectExprClosureIDs(e.Left, out)
				collectExprClosureIDs(e.Right, out)
			}
		case "nullish":
			collectExprClosureIDs(e.Left, out)
			collectExprClosureIDs(e.Right, out)
		case "cast", "non_null", "spread":
			collectExprClosureIDs(e.Left, out)
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			collectExprClosureIDs(e.Receiver, out)
		case "arr_op", "map_op", "set_op":
			if tsfgScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return
			}
			collectExprClosureIDs(e.Receiver, out)
			for _, a := range e.Args {
				collectExprClosureIDs(a, out)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				collectExprClosureIDs(a, out)
			}
		case "object_lit":
			for _, p := range e.Props {
				collectExprClosureIDs(p.Value, out)
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if tsfgScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return
			}
			seen := map[string]bool{}
			if e.Target != "" {
				collectFnBodyClosures(e.Target, out, seen)
			}
			var callees []string
			collectExprClosureIDs(e.Left, &callees)
			collectExprClosureIDs(e.Receiver, &callees)
			for _, cid := range callees {
				collectFnBodyClosures(cid, out, seen)
			}
		}
	}

	var closureUsesThis func(fnID string, seen map[string]bool) bool
	closureUsesThis = func(fnID string, seen map[string]bool) bool {
		if fnID == "" || seen[fnID] {
			return false
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return false
		}
		for _, cap := range fn.Captures {
			if cap.Name == "this" || thisClosureVars[cap.Name] {
				return true
			}
			for _, cid := range varClosureFnIDs[cap.Name] {
				if closureUsesThis(cid, seen) {
					return true
				}
			}
		}
		used := false
		walkHirStmts(fn.Body, nil, func(ex *tsfgHirExpr) {
			if used || ex == nil {
				return
			}
			if ex.Kind == "this" {
				used = true
				return
			}
			if ex.Kind == "local" || ex.Kind == "env_var" {
				if thisClosureVars[ex.Name] {
					used = true
					return
				}
				for _, cid := range varClosureFnIDs[ex.Name] {
					if closureUsesThis(cid, seen) {
						used = true
						return
					}
				}
			}
			if (ex.Kind == "closure" || ex.Kind == "call") && ex.Target != "" && closureUsesThis(ex.Target, seen) {
				used = true
			}
		})
		return used
	}

	var exprHoldsThisClosure func(e *tsfgHirExpr) bool
	exprHoldsThisClosure = func(e *tsfgHirExpr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "closure":
			return closureUsesThis(e.Target, map[string]bool{})
		case "local", "env_var":
			if thisClosureVars[e.Name] {
				return true
			}
			for _, cid := range varClosureFnIDs[e.Name] {
				if closureUsesThis(cid, map[string]bool{}) {
					return true
				}
			}
			return false
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			if tsfgScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			return exprHoldsThisClosure(e.Receiver)
		case "arr_op", "map_op", "set_op":
			if tsfgScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			if exprHoldsThisClosure(e.Receiver) {
				return true
			}
			for _, a := range e.Args {
				if exprHoldsThisClosure(a) {
					return true
				}
			}
			return false
		case "ternary":
			return exprHoldsThisClosure(e.Then) || exprHoldsThisClosure(e.Else)
		case "seq":
			if len(e.Args) > 0 {
				return exprHoldsThisClosure(e.Args[len(e.Args)-1])
			}
			return false
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Right)
			}
		case "nullish":
			return exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Right)
		case "cast", "non_null", "spread":
			return exprHoldsThisClosure(e.Left)
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				if exprHoldsThisClosure(a) {
					return true
				}
			}
		case "object_lit":
			for _, p := range e.Props {
				if exprHoldsThisClosure(p.Value) {
					return true
				}
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if tsfgScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			if e.Target != "" && closureUsesThis(e.Target, map[string]bool{}) {
				return true
			}
			if exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Receiver) {
				return true
			}
		}
		return false
	}

	recordVarClosure := func(varName string, rhs *tsfgHirExpr, propagateToAliases bool) {
		if varName == "" || rhs == nil {
			return
		}
		var ids []string
		collectExprClosureIDs(rhs, &ids)
		holds := exprHoldsThisClosure(rhs)
		if len(ids) == 0 && !holds {
			return
		}
		visited := map[string]bool{varName: true}
		queue := []string{varName}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			for _, id := range ids {
				if !slices.Contains(varClosureFnIDs[v], id) {
					varClosureFnIDs[v] = append(varClosureFnIDs[v], id)
				}
			}
			if holds {
				thisClosureVars[v] = true
			}
			if propagateToAliases {
				for _, nb := range directAliasEdges[v] {
					if !visited[nb] {
						visited[nb] = true
						queue = append(queue, nb)
					}
				}
				for _, parent := range containedInEdges[v] {
					if !visited[parent] {
						visited[parent] = true
						queue = append(queue, parent)
					}
				}
			}
		}
	}

	reportPreSuperThis := func(sp tsfgHirSpan, msg string) {
		if preSuperThisReported {
			return
		}
		preSuperThisReported = true
		c.appendDiag(tsfgHirDiagnostic{
			Code:     "r01-ctor-super",
			RuleID:   "r01-classes",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	reportDup := func(sp tsfgHirSpan, inLoop bool) {
		if dupReported {
			return
		}
		dupReported = true
		msg := fmt.Sprintf("derived class '%s' constructor may call super() more than once", td.Name)
		if inLoop {
			msg = fmt.Sprintf("derived class '%s' constructor may call super() multiple times inside a loop", td.Name)
		}
		c.appendDiag(tsfgHirDiagnostic{
			Code:     "r01-ctor-super",
			RuleID:   "r01-classes",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	var evalExpr func(e *tsfgHirExpr, in superCtorState, emit bool, inLoop bool) superCtorState
	evalExpr = func(e *tsfgHirExpr, in superCtorState, emit bool, inLoop bool) superCtorState {
		if e == nil || !in.reachable() {
			return in
		}
		switch e.Kind {
		case "closure":
			return in
		case "this":
			if in.can0 && emit {
				reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot access 'this' before super() completes", td.Name))
			}
			return in
		case "super_ctor":
			cur := in
			for i, a := range e.Args {
				// First synthetic arg of `super_ctor` is `this` receiver; only check explicit user args!
				if i == 0 && a != nil && a.Kind == "this" {
					continue
				}
				cur = evalExpr(a, cur, emit, inLoop)
				markContainersEscaped(a, 0)
				if cur.can0 && emit && exprHoldsThisClosure(a) {
					reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to super() before super() completes", td.Name))
				}
			}
			if cur.can1 && emit {
				reportDup(e.Span, inLoop)
			}
			return superCtorState{can0: false, can1: cur.can0 || cur.can1}
		case "call_indirect", "call", "method_call", "opt_call", "new":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			cur = evalExpr(e.Left, cur, emit, inLoop)
			if cur.can0 && emit && (exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Receiver) || (e.Target != "" && closureUsesThis(e.Target, map[string]bool{}))) {
				reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot invoke a 'this'-capturing closure before super() completes", td.Name))
			}
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
				markContainersEscaped(a, 0)
				if cur.can0 && emit && exprHoldsThisClosure(a) {
					reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to a call before super() completes", td.Name))
				}
			}
			return cur
		case "assign":
			cur := evalExpr(e.Left, in, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			if lhsVar := rootReceiverLocal(e.Left); lhsVar != "" {
				if e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) {
					if branchDepth == 0 && isFreshLocalContainerExpr(e.Right, 0) && !escapedCaptureVars[lhsVar] {
						freshLocalContainers[lhsVar] = true
						linkFromRHS(lhsVar, e.Right, false, 0)
					} else {
						delete(freshLocalContainers, lhsVar)
						linkFromRHS(lhsVar, e.Right, false, 0)
					}
					recordVarClosure(lhsVar, e.Right, false)
					if escapedCaptureVars[lhsVar] {
						markContainersEscaped(e.Right, 0)
						if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
							reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot assign a 'this'-capturing closure to escaped captured variable '%s' before super() completes", td.Name, lhsVar))
						}
					}
				} else if freshLocalContainers[lhsVar] {
					linkFromRHS(lhsVar, e.Right, true, 0)
					recordVarClosure(lhsVar, e.Right, true)
				} else {
					markContainersEscaped(e.Right, 0)
					if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
						reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			} else {
				markContainersEscaped(e.Right, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external binding before super() completes", td.Name))
				}
			}
			return cur
		case "prop_set":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" && freshLocalContainers[recvVar] {
				linkFromRHS(recvVar, e.Right, true, 0)
				recordVarClosure(recvVar, e.Right, true)
			} else {
				markContainersEscaped(e.Right, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external object before super() completes", td.Name))
				}
			}
			return cur
		case "elem_set":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
			}
			if len(e.Args) > 0 {
				val := e.Args[len(e.Args)-1]
				if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" && freshLocalContainers[recvVar] {
					linkFromRHS(recvVar, val, true, 0)
					recordVarClosure(recvVar, val, true)
				} else {
					markContainersEscaped(val, 0)
					if cur.can0 && emit && exprHoldsThisClosure(val) {
						reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			}
			return cur
		case "arr_op", "map_op", "set_op":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			invokesCb := (e.Kind == "arr_op" && (e.Op == "forEach" || e.Op == "map" || e.Op == "filter" || e.Op == "some" || e.Op == "every" || e.Op == "find" || e.Op == "findIndex" || e.Op == "reduce" || e.Op == "reduceRight" || e.Op == "sort" || e.Op == "flatMap")) ||
				((e.Kind == "map_op" || e.Kind == "set_op") && e.Op == "forEach")
			recvVar := rootReceiverLocal(e.Receiver)
			isFreshRecv := recvVar != "" && freshLocalContainers[recvVar]
			if invokesCb {
				markContainersEscaped(e.Receiver, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Receiver) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to '%s' before super() completes", td.Name, e.Op))
				}
			}
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
				if invokesCb {
					markContainersEscaped(a, 0)
					if cur.can0 && emit && exprHoldsThisClosure(a) {
						reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to '%s' before super() completes", td.Name, e.Op))
					}
				} else if isFreshRecv {
					linkFromRHS(recvVar, a, true, 0)
					recordVarClosure(recvVar, a, true)
				} else {
					markContainersEscaped(a, 0)
					if cur.can0 && emit && exprHoldsThisClosure(a) {
						reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			}
			return cur
		case "ternary":
			cur := evalExpr(e.Cond, in, emit, inLoop)
			t := evalExpr(e.Then, cur, emit, inLoop)
			f := evalExpr(e.Else, cur, emit, inLoop)
			return mergeSuperCtorState(t, f)
		case "binary":
			cur := evalExpr(e.Left, in, emit, inLoop)
			if e.Op == "&&" || e.Op == "||" {
				rhs := evalExpr(e.Right, cur, emit, inLoop)
				return mergeSuperCtorState(cur, rhs)
			}
			return evalExpr(e.Right, cur, emit, inLoop)
		case "nullish":
			cur := evalExpr(e.Left, in, emit, inLoop)
			rhs := evalExpr(e.Right, cur, emit, inLoop)
			return mergeSuperCtorState(cur, rhs)
		default:
			cur := in
			cur = evalExpr(e.Receiver, cur, emit, inLoop)
			cur = evalExpr(e.Left, cur, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			cur = evalExpr(e.Cond, cur, emit, inLoop)
			cur = evalExpr(e.Then, cur, emit, inLoop)
			cur = evalExpr(e.Else, cur, emit, inLoop)
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
			}
			for _, p := range e.Props {
				cur = evalExpr(p.Value, cur, emit, inLoop)
			}
			return cur
		}
	}

	var findBreakTarget func(label string) *superCtorFlowTarget
	findBreakTarget = func(label string) *superCtorFlowTarget {
		for i := len(targets) - 1; i >= 0; i-- {
			if label == "" || targets[i].label == label {
				return targets[i]
			}
		}
		return nil
	}
	var findContTarget func(label string) *superCtorFlowTarget
	findContTarget = func(label string) *superCtorFlowTarget {
		for i := len(targets) - 1; i >= 0; i-- {
			if !targets[i].isLoop {
				continue
			}
			if label == "" || targets[i].label == label {
				return targets[i]
			}
		}
		return nil
	}

	var walkStmts func(list []tsfgHirStmt, in superCtorState, emit bool, inLoop bool, tryThrown *superCtorState) superCtorState
	var walkStmt func(st tsfgHirStmt, in superCtorState, emit bool, inLoop bool, label string, tryThrown *superCtorState) superCtorState

	walkStmts = func(list []tsfgHirStmt, in superCtorState, emit bool, inLoop bool, tryThrown *superCtorState) superCtorState {
		cur := in
		for _, st := range list {
			if !cur.reachable() {
				break
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
			cur = walkStmt(st, cur, emit, inLoop, "", tryThrown)
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
		}
		return cur
	}

	walkStmt = func(st tsfgHirStmt, in superCtorState, emit bool, inLoop bool, label string, tryThrown *superCtorState) superCtorState {
		if !in.reachable() {
			return in
		}
		switch st.Kind {
		case "block":
			if label != "" {
				tgt := &superCtorFlowTarget{label: label, isLoop: false}
				targets = append(targets, tgt)
				out := walkStmts(st.Body, in, emit, inLoop, tryThrown)
				targets = targets[:len(targets)-1]
				return mergeSuperCtorState(out, tgt.brkState)
			}
			return walkStmts(st.Body, in, emit, inLoop, tryThrown)
		case "labeled":
			if len(st.Body) == 1 {
				switch st.Body[0].Kind {
				case "block", "switch", "while", "do_while", "for", "for_of", "ecs_for_query":
					return walkStmt(st.Body[0], in, emit, inLoop, st.Label, tryThrown)
				}
			}
			tgt := &superCtorFlowTarget{label: st.Label, isLoop: false}
			targets = append(targets, tgt)
			out := walkStmts(st.Body, in, emit, inLoop, tryThrown)
			targets = targets[:len(targets)-1]
			return mergeSuperCtorState(out, tgt.brkState)
		case "var":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			if st.Name != "" {
				if isFreshLocalContainerExpr(st.Expr, 0) {
					freshLocalContainers[st.Name] = true
				}
				linkFromRHS(st.Name, st.Expr, false, 0)
				recordVarClosure(st.Name, st.Expr, false)
			}
			return cur
		case "expr":
			return evalExpr(st.Expr, in, emit, inLoop)
		case "return":
			cur := in
			// Bare `return;` inside a constructor lowers to a synthetic `this` expression whose
			// evaluation happens AFTER enclosing `finally` blocks run (checked via `retState.can0`).
			if st.Expr != nil && !(st.Expr.Kind == "this" && st.Expr.Span == st.Span) {
				cur = evalExpr(st.Expr, in, emit, inLoop)
			}
			retState = mergeSuperCtorState(retState, cur)
			return superCtorState{}
		case "throw":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			markContainersEscaped(st.Expr, 0)
			if cur.can0 && emit && exprHoldsThisClosure(st.Expr) {
				reportPreSuperThis(st.Expr.Span, fmt.Sprintf("derived class '%s' constructor cannot throw a 'this'-capturing closure before super() completes", td.Name))
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
			return superCtorState{}
		case "break":
			if tgt := findBreakTarget(st.Label); tgt != nil {
				tgt.brkState = mergeSuperCtorState(tgt.brkState, in)
			}
			return superCtorState{}
		case "continue":
			if tgt := findContTarget(st.Label); tgt != nil {
				tgt.cntState = mergeSuperCtorState(tgt.cntState, in)
			}
			return superCtorState{}
		case "if":
			cur := evalExpr(st.Cond, in, emit, inLoop)
			branchDepth++
			t := walkStmts(st.Then, cur, emit, inLoop, tryThrown)
			e := cur
			if len(st.Else) > 0 {
				e = walkStmts(st.Else, cur, emit, inLoop, tryThrown)
			}
			branchDepth--
			return mergeSuperCtorState(t, e)
		case "switch":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			tgt := &superCtorFlowTarget{label: label, isLoop: false}
			targets = append(targets, tgt)
			hasDefault := false
			fall := superCtorState{}
			condState := cur
			branchDepth++
			for _, sc := range st.Cases {
				if sc.Test == nil {
					hasDefault = true
				} else {
					condState = evalExpr(sc.Test, condState, emit, inLoop)
				}
				caseIn := mergeSuperCtorState(condState, fall)
				fall = walkStmts(sc.Body, caseIn, emit, inLoop, tryThrown)
			}
			branchDepth--
			targets = targets[:len(targets)-1]
			out := mergeSuperCtorState(fall, tgt.brkState)
			if !hasDefault {
				out = mergeSuperCtorState(out, condState)
			}
			return out
		case "while":
			afterCond := evalExpr(st.Cond, in, emit, inLoop)
			isConstTrue := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			if isConstFalse {
				return afterCond
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := afterCond
			exitCond := afterCond
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				back := mergeSuperCtorState(afterBody, tgt.cntState)
				backAfterCond := evalExpr(st.Cond, back, passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						back = mergeSuperCtorState(afterBody, tgt.cntState)
						evalExpr(st.Cond, back, true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "do_while":
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			isConstTrue := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			if isConstFalse {
				afterBody := walkStmts(st.Body, in, emit, inLoop, tryThrown)
				afterCond := evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), emit, inLoop)
				targets = targets[:len(targets)-1]
				return mergeSuperCtorState(afterCond, tgt.brkState)
			}
			iterIn := in
			exitCond := superCtorState{}
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				backAfterCond := evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "for":
			cur := in
			if st.Init != nil {
				cur = walkStmt(*st.Init, cur, emit, inLoop, "", tryThrown)
			}
			afterCond := evalExpr(st.Cond, cur, emit, inLoop)
			isConstTrue := st.Cond == nil || (st.Cond.Kind == "bool_lit" && st.Cond.BoolVal)
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			if isConstFalse {
				return afterCond
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := afterCond
			exitCond := afterCond
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				back := evalExpr(st.Update, mergeSuperCtorState(afterBody, tgt.cntState), passEmit, true)
				backAfterCond := evalExpr(st.Cond, back, passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						back = evalExpr(st.Update, mergeSuperCtorState(afterBody, tgt.cntState), true, true)
						evalExpr(st.Cond, back, true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "for_of", "ecs_for_query":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			recvVar := rootReceiverLocal(st.Expr)
			isFreshIter := isFreshLocalContainerExpr(st.Expr, 0)
			if st.Name != "" {
				if isFreshIter {
					freshLocalContainers[st.Name] = true
				}
				if recvVar != "" {
					linkContains(recvVar, st.Name)
					for _, ch := range containsEdges[recvVar] {
						linkDirectAlias(st.Name, ch)
					}
				}
				recordVarClosure(st.Name, st.Expr, false)
			}
			for _, iv := range st.IterVars {
				if isFreshIter {
					freshLocalContainers[iv] = true
				}
				if recvVar != "" {
					linkContains(recvVar, iv)
					for _, ch := range containsEdges[recvVar] {
						linkDirectAlias(iv, ch)
					}
				}
				recordVarClosure(iv, st.Expr, false)
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := cur
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				nextIn := mergeSuperCtorState(iterIn, mergeSuperCtorState(afterBody, tgt.cntState))
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						walkStmts(st.Body, iterIn, true, true, tryThrown)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			return mergeSuperCtorState(iterIn, tgt.brkState)
		case "try":
			savedRet := retState
			retState = superCtorState{}
			hasFinally := len(st.Finally) > 0
			var savedBrks, savedCnts []superCtorState
			if hasFinally {
				savedBrks = make([]superCtorState, len(targets))
				savedCnts = make([]superCtorState, len(targets))
				for i, t := range targets {
					savedBrks[i] = t.brkState
					savedCnts[i] = t.cntState
					t.brkState = superCtorState{}
					t.cntState = superCtorState{}
				}
			}
			localTryThrown := in
			tryOut := walkStmts(st.Body, in, emit, inLoop, &localTryThrown)
			normalOut := tryOut
			uncaughtThrown := superCtorState{}
			if st.HasCatch {
				localCatchThrown := localTryThrown
				catchOut := walkStmts(st.CatchBody, localTryThrown, emit, inLoop, &localCatchThrown)
				normalOut = mergeSuperCtorState(normalOut, catchOut)
				uncaughtThrown = localCatchThrown
			} else {
				uncaughtThrown = localTryThrown
			}
			innerRet := retState
			retState = savedRet
			if hasFinally {
				innerBrks := make([]superCtorState, len(savedBrks))
				innerCnts := make([]superCtorState, len(savedCnts))
				for i := range savedBrks {
					innerBrks[i] = targets[i].brkState
					innerCnts[i] = targets[i].cntState
					targets[i].brkState = savedBrks[i]
					targets[i].cntState = savedCnts[i]
				}
				if innerRet.reachable() {
					finRet := walkStmts(st.Finally, innerRet, emit, inLoop, tryThrown)
					retState = mergeSuperCtorState(retState, finRet)
				}
				for i := range innerBrks {
					if innerBrks[i].reachable() {
						finBrk := walkStmts(st.Finally, innerBrks[i], emit, inLoop, tryThrown)
						targets[i].brkState = mergeSuperCtorState(targets[i].brkState, finBrk)
					}
					if innerCnts[i].reachable() {
						finCnt := walkStmts(st.Finally, innerCnts[i], emit, inLoop, tryThrown)
						targets[i].cntState = mergeSuperCtorState(targets[i].cntState, finCnt)
					}
				}
				if uncaughtThrown.reachable() {
					finThrow := walkStmts(st.Finally, uncaughtThrown, emit, inLoop, tryThrown)
					if tryThrown != nil {
						*tryThrown = mergeSuperCtorState(*tryThrown, finThrow)
					}
				}
				if normalOut.reachable() {
					return walkStmts(st.Finally, normalOut, emit, inLoop, tryThrown)
				}
				return superCtorState{}
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, uncaughtThrown)
			}
			retState = mergeSuperCtorState(retState, innerRet)
			return normalOut
		default:
			return evalExpr(st.Expr, in, emit, inLoop)
		}
	}

	exitState := walkStmts(stmts, superCtorState{can0: true, can1: false}, true, false, nil)
	if retState.can0 && !missingRetReported {
		missingRetReported = true
		c.addError("r01-ctor-super", "r01-classes", "semantic",
			fmt.Sprintf("derived class '%s' constructor may return without calling super()", td.Name), sf, ctorNode)
	}
	if exitState.can0 && !missingRetReported {
		c.addError("r01-ctor-super", "r01-classes", "semantic",
			fmt.Sprintf("derived class '%s' constructor must call super() on all control-flow paths", td.Name), sf, ctorNode)
	}
}
