// SPDX-License-Identifier: Apache-2.0
// Block, class-body, method, function, and module statement lowering.
package hir

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) lowerBlockStmts(stmts []*ast.Node, scope *hirScope) []schema.Stmt {
	return c.lowerBlockStmtsLabeled(stmts, scope, "block", "")
}

func (c *hirCompiler) lowerBlockStmtsLabeled(stmts []*ast.Node, scope *hirScope, frameKind, label string) []schema.Stmt {
	if len(stmts) == 0 {
		return nil
	}
	fb := scope.fn
	fb.usingFrames = append(fb.usingFrames, usingFrame{kind: frameKind, label: label})
	defer func() {
		fb.usingFrames = fb.usingFrames[:len(fb.usingFrames)-1]
	}()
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
			for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
				pd := p.AsParameterDeclaration()
				pStrs = append(pStrs, c.resolveParamOrVarType(pd.Type, pd.Initializer, p, scope.fn.typeSubst, scope.fn.checkerSubst))
			}
			retT := ""
			if fd.Type != nil {
				retT = c.resolveTypeNode(fd.Type, scope.fn.typeSubst, 0)
			}
			placeholderSig := types.FormatFnSigType(pStrs, retT)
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
					propKey, _ = schema.SafePropNameText(be.PropertyName)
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
			for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
				pd := p.AsParameterDeclaration()
				pStrs = append(pStrs, c.resolveParamOrVarType(pd.Type, pd.Initializer, p, scope.fn.typeSubst, scope.fn.checkerSubst))
			}
			pStrsByH[idx] = pStrs
			retT := ""
			if fd.Type != nil {
				retT = c.resolveTypeNode(fd.Type, scope.fn.typeSubst, 0)
			}
			h.bind.typ = types.FormatFnSigType(pStrs, retT)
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
				for i, p := range schema.RuntimeParamNodes(fd.Parameters) {
					pd := p.AsParameterDeclaration()
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && i < len(pStrsByH[idx]) {
						psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						inferScope.declare(psym, pd.Name().Text(), pStrsByH[idx][i], true)
					}
				}
				retT := c.inferBodyReturnHirType(fd.Body, inferScope)
				if retT != "" && retT != "unknown" {
					newSig := types.FormatFnSigType(pStrsByH[idx], retT)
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
				newSig := types.FormatFnSigType(pStrsByH[idx], retT)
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
	var hoistedStmts []schema.Stmt
	for _, h := range hoisted {
		clExpr := c.ensureNestedFnLowered(h)
		hoistedStmts = append(hoistedStmts, schema.Stmt{
			Kind: "var", Name: h.name, Type: clExpr.Type, Mutable: true,
			Captured: h.bind.captured, EnvSlot: h.bind.envSlot, Expr: clExpr, Span: schema.NodeSpan(sf, h.stmt),
		})
	}
	// Pass 0.5c: final refresh of any remaining deferred variables after all hoisted nested functions are lowered!
	refreshDeferredVars(true)

	// Pass 2: lower all non-function statements in source order.
	c.activeScope = scope
	var body []schema.Stmt
	for _, s := range stmts {
		if s.Kind == ast.KindFunctionDeclaration {
			continue
		}
		body = append(body, c.lowerStmt(s, scope, "")...)
	}
	if !stmtsAlwaysTerminate(body) && hasActiveUsingEntries(fb, len(fb.usingFrames)-1) {
		body = append(body, emitUsingCleanupsFrom(fb, len(fb.usingFrames)-1)...)
	}

	if len(hoistedStmts) == 0 {
		return body
	}
	return append(hoistedStmts, body...)
}

func (c *hirCompiler) ensureNestedFnLowered(h *pendingHoistedFn) *schema.Expr {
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

func (c *hirCompiler) lowerSingleClassBody(sf *ast.SourceFile, stmt *ast.Node, td *schema.TypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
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

		var paramPrologue []schema.Stmt
		var paramProps []schema.Stmt
		if explicitCtor != nil {
			ctor := explicitCtor.AsConstructorDeclaration()
			ctorParams := schema.RuntimeParamNodes(ctor.Parameters)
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
						if fIdx := schema.FindFieldIndex(td, pname); fIdx >= 0 {
							rhsExpr := &schema.Expr{Kind: "local", Type: pt, Name: pname, Span: schema.NodeSpan(sf, p)}
							if captured {
								rhsExpr = &schema.Expr{Kind: "env_var", Type: pt, Name: pname, EnvDepth: 0, EnvSlot: envSlot, Span: schema.NodeSpan(sf, p)}
							}
							paramProps = append(paramProps, schema.Stmt{
								Kind: "expr",
								Expr: &schema.Expr{
									Kind:       "prop_set",
									Type:       pt,
									Op:         "=",
									Name:       pname,
									OwnerType:  td.ID,
									FieldIndex: fIdx,
									Receiver:   &schema.Expr{Kind: "this", Type: td.ID, Span: schema.NodeSpan(sf, p)},
									Right:      rhsExpr,
									Span:       schema.NodeSpan(sf, p),
								},
								Span: schema.NodeSpan(sf, p),
							})
						}
					}
				}
			}
		}

		// Collect own instance field initializers
		var fieldInits []schema.Stmt
		for _, m := range cd.Members.Nodes {
			if m.Kind != ast.KindPropertyDeclaration || schema.HasStaticModifier(m) {
				continue
			}
			pd := m.AsPropertyDeclaration()
			if pd.Name() == nil || pd.Initializer == nil {
				continue
			}
			fname := schema.ClassMemberKey(stmt, pd.Name().Text())
			fIdx := schema.FindFieldIndex(td, fname)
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
			fieldInits = append(fieldInits, schema.Stmt{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:       "prop_set",
					Type:       ft,
					Op:         "=",
					Name:       fname,
					OwnerType:  td.ID,
					FieldIndex: fIdx,
					Receiver:   &schema.Expr{Kind: "this", Type: td.ID, Span: schema.NodeSpan(sf, m)},
					Right:      initVal,
					Span:       schema.NodeSpan(sf, m),
				},
				Span: schema.NodeSpan(sf, m),
			})
		}

		var body []schema.Stmt
		body = append(body, paramPrologue...)
		if explicitCtor == nil {
			if td.BaseClass != "" {
				if baseTD := c.typeByID[td.BaseClass]; baseTD != nil && baseTD.ConstructorID != "" {
					fb.directCalls[baseTD.ConstructorID] = true
					superArgs := []*schema.Expr{{Kind: "this", Type: td.ID, Span: td.Span}}
					for _, bp := range ctorFn.Params[1:] {
						scope.declare(nil, bp.Name, bp.Type, false)
						superArgs = append(superArgs, &schema.Expr{Kind: "local", Type: bp.Type, Name: bp.Name, Span: td.Span})
					}
					body = append(body, schema.Stmt{
						Kind: "expr",
						Expr: &schema.Expr{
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
				cfgStmts := make([]schema.Stmt, 0, len(paramPrologue)+len(loweredBody))
				cfgStmts = append(cfgStmts, paramPrologue...)
				cfgStmts = append(cfgStmts, loweredBody...)
				c.validateDerivedCtorSuperCFG(cfgStmts, td, sf, explicitCtor)
				initSeq := make([]schema.Stmt, 0, len(paramProps)+len(fieldInits))
				initSeq = append(initSeq, paramProps...)
				initSeq = append(initSeq, fieldInits...)
				if len(initSeq) == 0 {
					body = append(body, loweredBody...)
				} else {
					initExprs := make([]*schema.Expr, 0, len(initSeq))
					for _, ist := range initSeq {
						if ist.Expr != nil {
							initExprs = append(initExprs, ist.Expr)
						}
					}
					injectedCount := 0
					var injectExpr func(e *schema.Expr) *schema.Expr
					injectExpr = func(e *schema.Expr) *schema.Expr {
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
							seqArgs := make([]*schema.Expr, 0, 1+len(initExprs))
							seqArgs = append(seqArgs, e)
							seqArgs = append(seqArgs, initExprs...)
							return &schema.Expr{Kind: "seq", Type: e.Type, Args: seqArgs, Span: e.Span}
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
					var injectList func(stmts []schema.Stmt) []schema.Stmt
					injectList = func(stmts []schema.Stmt) []schema.Stmt {
						out := make([]schema.Stmt, 0, len(stmts)+len(initSeq))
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
									inits := injectList([]schema.Stmt{*st.Init})
									if len(inits) == 1 {
										st.Init = &inits[0]
									} else if len(inits) > 1 {
										var seqExprs []*schema.Expr
										for _, ins := range inits {
											if ins.Expr != nil {
												seqExprs = append(seqExprs, ins.Expr)
											}
										}
										st.Init = &schema.Stmt{Kind: "expr", Expr: &schema.Expr{Kind: "seq", Type: "void", Args: seqExprs, Span: st.Init.Span}, Span: st.Init.Span}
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
		body = append(body, schema.Stmt{
			Kind: "return",
			Expr: &schema.Expr{Kind: "this", Type: td.ID, Span: td.Span},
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
			mname, ok := schema.SafePropNameText(m.Name())
			if !ok {
				continue
			}
			mname = schema.ClassMemberKey(stmt, mname)
			isStatic := schema.HasStaticModifier(m)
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

func (c *hirCompiler) lowerMethodBody(sf *ast.SourceFile, member *ast.Node, hf *schema.Function, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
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
		params = schema.RuntimeParamNodes(member.AsMethodDeclaration().Parameters)
	case ast.KindSetAccessor:
		params = schema.RuntimeParamNodes(member.AsSetAccessorDeclaration().Parameters)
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

func (c *hirCompiler) lowerFunctionBody(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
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
	initFn := &schema.Function{
		ID:         mod.InitFnID,
		Name:       "$moduleInit",
		Kind:       "module_init",
		ModulePath: sf.FileName(),
		ReturnType: "void",
		Span:       schema.NodeSpan(sf, sf.AsNode()),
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

func (c *hirCompiler) lowerModuleStatements(sf *ast.SourceFile, stmts []*ast.Node, mod *schema.Module, initFn *schema.Function, initScope *hirScope, nsPrefix string) {
	for _, stmt := range stmts {
		if !c.isNodeSyntaxClean(sf, stmt) && stmt.Kind != ast.KindModuleDeclaration && stmt.Kind != ast.KindClassDeclaration {
			continue
		}
		switch stmt.Kind {
		case ast.KindEmptyStatement, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
			continue
		case ast.KindEnumDeclaration:
			if schema.IsAmbientNode(stmt) {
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
					initFn.Body = append(initFn.Body, schema.Stmt{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind: "assign", Type: g.Type, Op: "=",
							Left:  &schema.Expr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: schema.NodeSpan(sf, m)},
							Right: val,
							Span:  schema.NodeSpan(sf, m),
						},
						Span: schema.NodeSpan(sf, m),
					})
				}
			}
		case ast.KindImportDeclaration:
			imp := stmt.AsImportDeclaration()
			if imp.ModuleSpecifier != nil && imp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if targetPath := c.resolveImportModulePath(sf, imp.ModuleSpecifier); targetPath != "" {
					if !slices.Contains(mod.Imports, targetPath) {
						mod.Imports = append(mod.Imports, targetPath)
					}
				}
			}
		case ast.KindExportDeclaration:
			exp := stmt.AsExportDeclaration()
			if exp.ModuleSpecifier != nil && exp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if targetPath := c.resolveImportModulePath(sf, exp.ModuleSpecifier); targetPath != "" {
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
					g = &schema.Global{
						ID:         gID,
						Name:       "default",
						ModulePath: sf.FileName(),
						SlotIndex:  len(c.globals),
						Type:       val.Type,
						Mutable:    false,
						Exported:   !isPackageDepModulePath(sf.FileName()),
						Span:       schema.NodeSpan(sf, stmt),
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
				initFn.Body = append(initFn.Body, schema.Stmt{
					Kind: "expr",
					Expr: &schema.Expr{
						Kind:  "assign",
						Type:  g.Type,
						Op:    "=",
						Left:  &schema.Expr{Kind: "global", Type: g.Type, Name: "default", Target: g.ID, Span: schema.NodeSpan(sf, stmt)},
						Right: val,
						Span:  schema.NodeSpan(sf, stmt),
					},
					Span: schema.NodeSpan(sf, stmt),
				})
			}
		case ast.KindModuleDeclaration:
			if schema.IsAmbientNode(stmt) {
				continue
			}
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.lowerModuleStatements(sf, bodyStmts, mod, initFn, initScope, sub)
			}
		case ast.KindClassDeclaration:
			if schema.IsAmbientNode(stmt) {
				continue
			}
			// Initialize static fields & static {} blocks (for BOTH concrete AND generic classes!) inside `$moduleInit` in source order!
			cd := stmt.AsClassDeclaration()
			var className string
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if cd.Name() != nil {
					className = cd.Name().Text()
				} else if schema.HasDefaultModifier(stmt) {
					className = "default"
				}
				if nsPrefix != "" && className != "" {
					className = nsPrefix + "." + className
				}
			} else {
				var td *schema.TypeDecl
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
				if m.Kind == ast.KindPropertyDeclaration && schema.HasStaticModifier(m) {
					pd := m.AsPropertyDeclaration()
					pname, ok := schema.SafePropNameText(pd.Name())
					if !ok {
						continue
					}
					pname = schema.ClassMemberKey(stmt, pname)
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
					initFn.Body = append(initFn.Body, schema.Stmt{
						Kind: "expr",
						Expr: &schema.Expr{
							Kind:  "assign",
							Type:  gType,
							Op:    "=",
							Left:  &schema.Expr{Kind: "global", Type: gType, Name: g.Name, Target: gID, Span: schema.NodeSpan(sf, m)},
							Right: val,
							Span:  schema.NodeSpan(sf, m),
						},
						Span: schema.NodeSpan(sf, m),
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
			c.lowerFunctionBody(sf, stmt, hf, nil, nil)
		case ast.KindVariableStatement:
			if schema.IsAmbientNode(stmt) {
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
						initFn.Body = append(initFn.Body, schema.Stmt{
							Kind: "expr",
							Expr: &schema.Expr{
								Kind:  "assign",
								Type:  g.Type,
								Op:    "=",
								Left:  &schema.Expr{Kind: "global", Type: g.Type, Name: g.Name, Target: g.ID, Span: schema.NodeSpan(sf, d)},
								Right: val,
								Span:  schema.NodeSpan(sf, d),
							},
							Span: schema.NodeSpan(sf, d),
						})
					}
				} else {
					// Top-level destructuring -> lower into `$moduleInit` assigning directly to registered module globals!
					declType := ""
					if vd.Type != nil {
						declType = c.resolveTypeNode(vd.Type, nil, 0)
					}
					var initExpr *schema.Expr
					sp := schema.NodeSpan(sf, d)
					if vd.Initializer != nil {
						initExpr = c.lowerExpr(vd.Initializer, declType, initScope)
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
					tmpName := initScope.fn.freshTemp("destr")
					initScope.declare(nil, tmpName, srcType, false)
					initFn.Body = append(initFn.Body, schema.Stmt{Kind: "var", Name: tmpName, Type: srcType, Expr: initExpr, Span: sp})
					tmpRef := &schema.Expr{Kind: "local", Type: srcType, Name: tmpName, Span: sp}
					initFn.Body = append(initFn.Body, c.lowerDestructuringCore(vd.Name(), tmpRef, srcType, vs.DeclarationList.Flags&ast.NodeFlagsConst == 0, initScope, sf, mod)...)
				}
			}
		default:
			// Top-level executable statement -> lower directly into `$moduleInit` (never dropped!)
			initFn.Body = append(initFn.Body, c.lowerStmt(stmt, initScope, "")...)
		}
	}
}

func (c *hirCompiler) resolveImportModulePath(sf *ast.SourceFile, modSpec *ast.Node) string {
	if sf == nil || modSpec == nil {
		return ""
	}
	if c.program != nil {
		if rm := c.program.GetResolvedModuleFromModuleSpecifier(sf, modSpec); rm != nil && rm.ResolvedFileName != "" {
			if targetSF := lookupFileMap(c.fileByPath, rm.ResolvedFileName); targetSF != nil {
				return targetSF.FileName()
			}
			return rm.ResolvedFileName
		}
	}
	return c.resolveImportPath(sf.FileName(), modSpec.Text())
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
		scanExpr := func(e *schema.Expr) {
			if e == nil || fb.effects["managed_ref"] {
				return
			}
			schema.WalkExpr(e, func(sub *schema.Expr) {
				if !fb.effects["managed_ref"] && c.isManagedRefType(sub.Type) {
					fb.effects["managed_ref"] = true
				}
			})
		}
		var scanStmts func(stmts []schema.Stmt)
		scanStmts = func(stmts []schema.Stmt) {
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
					scanStmts([]schema.Stmt{*st.Init})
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
