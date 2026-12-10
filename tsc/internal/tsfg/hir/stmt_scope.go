// SPDX-License-Identifier: Apache-2.0
// Lexical scopes, function build frames, parameter binding, and return-type pre-inference.
package hir

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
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

func (c *hirCompiler) newFnBuild(hf *schema.Function, parent *hirFnBuild, sf *ast.SourceFile, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) *hirFnBuild {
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
		capBySym:     map[*ast.Symbol]schema.Capture{},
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

func (fb *hirFnBuild) allocTemp(prefix, typ string, sp schema.Span) string {
	name := fb.freshTemp(prefix)
	fb.tempDecls = append(fb.tempDecls, schema.Stmt{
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
	fb.envSlots = append(fb.envSlots, schema.Capture{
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

func stmtsContainsMatchingContinue(stmts []schema.Stmt, targetLabel string, matchUnlabeled bool) bool {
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
		case "block", "labeled", "scratch_scope":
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

func stmtsAlwaysTerminate(stmts []schema.Stmt) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "return", "throw":
			return true
		case "expr":
			if st.Expr != nil && st.Expr.Kind == "call" && st.Expr.Type == "never" {
				return true
			}
		case "block", "labeled", "scratch_scope":
			if stmtsAlwaysTerminate(st.Body) && (st.Label == "" || !schema.StmtsContainsMatchingBreak(st.Body, st.Label, false)) {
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
					if schema.StmtsContainsMatchingBreak(st.Cases[ci].Body, st.Label, true) || !stmtsAlwaysTerminate(st.Cases[ci].Body) {
						allCasesTerminate = false
					}
				}
			}
			if hasDefault && allCasesTerminate && len(st.Cases[len(st.Cases)-1].Body) > 0 {
				return true
			}
		case "while":
			if st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal && !schema.StmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
		case "for":
			if st.Cond == nil && !schema.StmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
		case "do_while":
			isInf := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			if isInf && !schema.StmtsContainsMatchingBreak(st.Body, st.Label, true) {
				return true
			}
			if stmtsAlwaysTerminate(st.Body) && !schema.StmtsContainsMatchingBreak(st.Body, st.Label, true) && !stmtsContainsMatchingContinue(st.Body, st.Label, true) {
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
	var memberTypes []string
	for _, m := range ed.Members.Nodes {
		memberTypes = append(memberTypes, enumMemberBackingType(hir, check, m))
	}
	return types.CanonicalUnion(memberTypes)
}

func inferReturnTypeFromBody(stmts []schema.Stmt) string {
	var found string
	hasBareReturn := false
	sawUnknownReturn := false
	sawUnresolvedReturn := false
	var walk func(ss []schema.Stmt)
	walk = func(ss []schema.Stmt) {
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
						parts := append(types.SplitUnionTopLevel(found), types.SplitUnionTopLevel(st.Expr.Type)...)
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
		return types.AddUndefinedUnion(found)
	}
	return found
}

func (c *hirCompiler) lowerClassBodies(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if schema.IsAmbientNode(stmt) {
				continue
			}
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.lowerClassBodies(sf, bodyStmts, sub)
			}
		case ast.KindClassDeclaration:
			if schema.IsAmbientNode(stmt) {
				continue
			}
			cd := stmt.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						if !schema.HasStaticModifier(m) || m.Body() == nil || m.Name() == nil {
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
			var td *schema.TypeDecl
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

func (c *hirCompiler) bindFunctionParams(params []*ast.Node, paramOffset int, hf *schema.Function, scope *hirScope, sf *ast.SourceFile) []schema.Stmt {
	params = schema.FilterThisParamNodes(params)
	var prologue []schema.Stmt
	fb := scope.fn
	for i, p := range params {
		if i+paramOffset >= len(hf.Params) {
			break
		}
		pd := p.AsParameterDeclaration()
		rawType := hf.Params[i+paramOffset].Type
		sp := schema.NodeSpan(sf, p)
		declType := rawType
		if pd.Type != nil {
			declType = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
			if pd.QuestionToken != nil {
				declType = types.AddUndefinedUnion(declType)
			}
		}
		var defExpr *schema.Expr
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
			declHasUndef := slices.Contains(types.SplitUnionTopLevel(declType), "undefined")
			defHasUndef := slices.Contains(types.SplitUnionTopLevel(defExpr.Type), "undefined")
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
				rawRef := &schema.Expr{Kind: "local", Type: rawType, Name: rawName, Span: sp}
				initExpr := &schema.Expr{
					Kind: "ternary", Type: innerType,
					Cond: &schema.Expr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  rawRef,
						Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					},
					Then: defExpr,
					Else: &schema.Expr{Kind: "cast", Type: innerType, Left: rawRef, Span: sp},
					Span: sp,
				}
				prologue = append(prologue, schema.Stmt{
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
				var targetRef *schema.Expr
				if b.captured {
					targetRef = &schema.Expr{Kind: "env_var", Type: rawType, Name: pname, EnvDepth: 0, EnvSlot: b.envSlot, Span: sp}
				} else {
					targetRef = &schema.Expr{Kind: "local", Type: rawType, Name: pname, Span: sp}
				}
				if pd.Initializer != nil {
					cond := &schema.Expr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  targetRef,
						Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					}
					assignStmt := schema.Stmt{
						Kind: "expr",
						Expr: &schema.Expr{Kind: "assign", Type: rawType, Op: "=", Left: targetRef, Right: defExpr, Span: sp},
						Span: sp,
					}
					prologue = append(prologue, schema.Stmt{Kind: "if", Cond: cond, Then: []schema.Stmt{assignStmt}, Span: sp})
				}
			}
		} else if pd.Name() != nil {
			if pd.Initializer != nil && rawType != innerType {
				rawName := fmt.Sprintf("__arg_param_%d", i)
				synthName := fmt.Sprintf("__param_%d", i)
				hf.Params[i+paramOffset].Name = rawName
				scope.declare(nil, synthName, innerType, true)
				rawRef := &schema.Expr{Kind: "local", Type: rawType, Name: rawName, Span: sp}
				initExpr := &schema.Expr{
					Kind: "ternary", Type: innerType,
					Cond: &schema.Expr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  rawRef,
						Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					},
					Then: defExpr,
					Else: &schema.Expr{Kind: "cast", Type: innerType, Left: rawRef, Span: sp},
					Span: sp,
				}
				prologue = append(prologue, schema.Stmt{Kind: "var", Name: synthName, Type: innerType, Mutable: true, Expr: initExpr, Span: sp})
				srcExpr := &schema.Expr{Kind: "local", Type: innerType, Name: synthName, Span: sp}
				prologue = append(prologue, c.lowerDestructuring(pd.Name(), srcExpr, innerType, true, scope, sf)...)
			} else {
				synthName := fmt.Sprintf("__param_%d", i)
				hf.Params[i+paramOffset].Name = synthName
				scope.declare(nil, synthName, rawType, true)
				srcExpr := &schema.Expr{Kind: "local", Type: rawType, Name: synthName, Span: sp}
				if pd.Initializer != nil {
					cond := &schema.Expr{
						Kind: "binary", Type: "bool", Op: "===",
						Left:  srcExpr,
						Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
						Span:  sp,
					}
					assignStmt := schema.Stmt{
						Kind: "expr",
						Expr: &schema.Expr{Kind: "assign", Type: rawType, Op: "=", Left: srcExpr, Right: defExpr, Span: sp},
						Span: sp,
					}
					prologue = append(prologue, schema.Stmt{Kind: "if", Cond: cond, Then: []schema.Stmt{assignStmt}, Span: sp})
				}
				prologue = append(prologue, c.lowerDestructuring(pd.Name(), srcExpr, rawType, true, scope, sf)...)
			}
		}
	}
	return prologue
}

func (c *hirCompiler) ensureFunctionReturnType(hf *schema.Function) string {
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
				params = schema.RuntimeParamNodes(fd.Parameters)
				body = fd.Body
				c.unannotatedFnIDs[hf.ID] = true
			} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok && mDecl != nil {
				if mDecl.Body() == nil || mDecl.Body().Kind != ast.KindBlock {
					continue
				}
				sf = ast.GetSourceFileOfNode(mDecl)
				if !schema.HasStaticModifier(mDecl) {
					offset = 1
				}
				switch mDecl.Kind {
				case ast.KindMethodDeclaration:
					params = schema.RuntimeParamNodes(mDecl.AsMethodDeclaration().Parameters)
				case ast.KindSetAccessor:
					params = schema.RuntimeParamNodes(mDecl.AsSetAccessorDeclaration().Parameters)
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
				capBySym:     map[*ast.Symbol]schema.Capture{},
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
					initHasUndef := initT != "" && slices.Contains(types.SplitUnionTopLevel(initT), "undefined")
					reassigned := false
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && slices.Contains(types.SplitUnionTopLevel(pt), "undefined") {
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

func (c *hirCompiler) backpatchAndValidateSelfCalls(stmts []schema.Stmt, targetID, prevType, inferredType string, sf *ast.SourceFile, fnNode *ast.Node) {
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
	patchedExprs := map[*schema.Expr]bool{}
	var patchExpr func(e *schema.Expr, curVars map[string]string)
	patchExpr = func(e *schema.Expr, curVars map[string]string) {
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
					e.Type = types.CanonicalUnion([]string{e.Then.Type, e.Else.Type})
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
	inferredVarStmts := map[*schema.Stmt]bool{}
	var patchStmts func(ss []schema.Stmt, curVars map[string]string)
	patchStmts = func(ss []schema.Stmt, curVars map[string]string) {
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
				tmp := []schema.Stmt{*st.Init}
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
	var validateExpr func(e *schema.Expr)
	validateExpr = func(e *schema.Expr) {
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
						} else if ownerTD := c.typeByID[types.RemoveNullishUnion(e.OwnerType)]; ownerTD != nil {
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
						if el, ok := types.ExtractIndexableElem(types.RemoveNullishUnion(e.Receiver.Type)); ok && el != "" {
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
				baseT := types.RemoveNullishUnion(e.Receiver.Type)
				if _, ok := types.ExtractIndexableElem(baseT); ok || baseT == "string" {
					if _, isInt := prelude.IntScalars[e.Args[0].Type]; !isInt {
						c.addError("r01-d-index-type", "r01-indexing", "types",
							fmt.Sprintf("index must be an integer scalar, got '%s'", e.Args[0].Type), sf, fnNode)
					}
				} else if _, _, isTup := types.ParseTupleOrEmpty(baseT); isTup {
					if _, isInt := prelude.IntScalars[e.Args[0].Type]; !isInt {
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
				calleeT := types.RemoveNullishUnion(callee.Type)
				var ps []string
				okFn := false
				if p, _, ok := types.ParseFnSigType(calleeT); ok {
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
				if !prelude.ScalarTypes[e.Type] {
					c.checkAsNonScalarCast(e.Type, e.Left.Type, sf, fnNode)
				}
			}
		case "unary":
			if e.Op == "~" && e.Left != nil && patchedExprs[e.Left] {
				if _, isInt := prelude.IntScalars[e.Left.Type]; !isInt {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("bitwise '~' requires an integer scalar, got '%s'", e.Left.Type), sf, fnNode)
				}
			}
		case "binary":
			if e.Left != nil && e.Right != nil && (patchedExprs[e.Left] || patchedExprs[e.Right]) {
				if e.Op != "&&" && e.Op != "||" && e.Op != "??" && e.Op != "<<" && e.Op != ">>" && e.Op != ">>>" &&
					prelude.ScalarTypes[e.Left.Type] && prelude.ScalarTypes[e.Right.Type] && e.Left.Type != e.Right.Type {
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
			if elT, _, ok := types.ParseArrayLikeElem(e.Type); ok && elT != "" {
				for _, a := range e.Args {
					if a != nil && patchedExprs[a] {
						c.checkScalarCompat(elT, a.Type, sf, fnNode)
					}
				}
			}
		case "tuple_lit":
			if tup := types.ParseTupleTypes(e.Type); len(tup) > 0 {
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
	var validateStmts func(ss []schema.Stmt)
	validateStmts = func(ss []schema.Stmt) {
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
				validateStmts([]schema.Stmt{*st.Init})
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
