// SPDX-License-Identifier: Apache-2.0
// Generic call type-argument extraction, indirect calls, argument checking, and closures.
package hir

import (
	"fmt"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) lowerAmbientFuncCall(ce *ast.CallExpression, ambDecl *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	fb.effects["host_call"] = true
	fd := ambDecl.AsFunctionDeclaration()
	var subst map[string]string
	if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
		strArgs, _ := c.extractCallTypeArgsWithExpected(ce, ambDecl, nil, expectedType, scope)
		subst = map[string]string{}
		for i, tp := range fd.TypeParameters.Nodes {
			if i < len(strArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = strArgs[i]
			}
		}
	}
	var ambParamTypes []string
	fixedParamCount := 0
	sawRest := false
	for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		pt := ""
		if pd.Type != nil {
			pt = c.resolveTypeNode(pd.Type, subst, 0)
		}
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = types.AddUndefinedUnion(pt)
		}
		ambParamTypes = append(ambParamTypes, pt)
		if pd.DotDotDotToken != nil {
			sawRest = true
		} else if !sawRest {
			fixedParamCount++
		}
	}
	args := c.lowerAndCheckCallArgs(ce.Arguments, ambParamTypes, scope, sp, !sawRest)
	if sawRest {
		hasSpread := false
		if ce.Arguments != nil {
			for _, a := range ce.Arguments.Nodes {
				if a.Kind == ast.KindSpreadElement {
					hasSpread = true
					break
				}
			}
		}
		if !hasSpread {
			for len(args) < fixedParamCount {
				args = append(args, &schema.Expr{Kind: "undef", Type: "undefined", Span: sp})
			}
		}
	}
	retT := "void"
	if fd.Type != nil {
		retT = c.resolveTypeNode(fd.Type, subst, 0)
	}
	ambSF := ast.GetSourceFileOfNode(ambDecl)
	name := fd.Name().Text()
	if ns := qualifiedDeclPrefix(ambDecl); ns != "" {
		name = ns + "." + name
	}
	ambID := fmt.Sprintf("extern:%s:%s", ambSF.FileName(), name)
	return &schema.Expr{Kind: "call", Type: retT, Name: name, Target: ambID, Args: args, Span: sp}
}

func (c *hirCompiler) extractCallTypeArgs(ce *ast.CallExpression, decl *ast.Node, ownerTD *schema.TypeDecl, scope *hirScope) ([]string, map[*checker.Type]*checker.Type) {
	return c.extractCallTypeArgsWithExpected(ce, decl, ownerTD, "", scope)
}

func (c *hirCompiler) extractCallTypeArgsWithExpected(ce *ast.CallExpression, decl *ast.Node, ownerTD *schema.TypeDecl, expectedType string, scope *hirScope) ([]string, map[*checker.Type]*checker.Type) {
	fb := scope.fn
	chSubst := map[*checker.Type]*checker.Type{}
	for k, v := range fb.checkerSubst {
		chSubst[k] = v
	}
	if ownerTD != nil {
		for k, v := range c.classCheckSubst[ownerTD.ID] {
			chSubst[k] = v
		}
	}
	tParams, tArgs := c.check.TSFGResolvedCallTypeArgs(ce.AsNode())
	for i := 0; i < len(tParams) && i < len(tArgs); i++ {
		chSubst[tParams[i]] = tArgs[i]
	}
	var tpNodes []*ast.Node
	var paramNodes []*ast.Node
	var retTypeNode *ast.Node
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		fd := decl.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			tpNodes = fd.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(fd.Parameters)
		retTypeNode = fd.Type
	case ast.KindMethodDeclaration:
		md := decl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			tpNodes = md.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(md.Parameters)
		retTypeNode = md.Type
	case ast.KindFunctionType:
		ft := decl.AsFunctionTypeNode()
		if ft.TypeParameters != nil {
			tpNodes = ft.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(ft.Parameters)
		retTypeNode = ft.Type
	case ast.KindCallSignature:
		cs := decl.AsCallSignatureDeclaration()
		if cs.TypeParameters != nil {
			tpNodes = cs.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(cs.Parameters)
		retTypeNode = cs.Type
	case ast.KindMethodSignature:
		ms := decl.AsMethodSignatureDeclaration()
		if ms.TypeParameters != nil {
			tpNodes = ms.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(ms.Parameters)
		retTypeNode = ms.Type
	}
	// Build callee-scope substitution for resolving declared `DefaultType`s on method type parameters:
	// an inherited generic method (`Base<T>.pair<U = T>`) MUST resolve `T` from the declaring specialized class `ownerTD`,
	// NEVER from the caller's `fb.typeSubst` (which may be empty or shadow `T` in `Sub<T> extends Base<i8>`)!
	calleeBaseSubst := func() map[string]string {
		m := map[string]string{}
		if ownerTD != nil {
			for k, v := range c.classTypeSubst[ownerTD.ID] {
				m[k] = v
			}
		} else if decl.Kind != ast.KindMethodDeclaration {
			for k, v := range fb.typeSubst {
				m[k] = v
			}
		}
		return m
	}
	if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) > 0 {
		out := make([]string, len(ce.TypeArguments.Nodes))
		defaultSubst := calleeBaseSubst()
		for i, ta := range ce.TypeArguments.Nodes {
			out[i] = c.resolveTypeNode(ta, fb.typeSubst, 0)
			if i < len(tpNodes) && tpNodes[i].Name() != nil {
				defaultSubst[tpNodes[i].Name().Text()] = out[i]
			}
		}
		// Fill remaining type parameters from declared DefaultType (`function pair<T, U = i8>(x: T)`)!
		for i := len(out); i < len(tpNodes); i++ {
			tp := tpNodes[i].AsTypeParameterDeclaration()
			defT := "unknown"
			if tp.DefaultType != nil {
				defT = c.resolveTypeNode(tp.DefaultType, defaultSubst, 0)
			} else if i < len(tArgs) {
				defT = c.resolveCheckerType(tArgs[i], chSubst, 0)
			}
			out = append(out, defT)
			if tp.Name() != nil {
				defaultSubst[tp.Name().Text()] = defT
			}
		}
		return out, chSubst
	}
	// Start from TS TypeChecker inferred type arguments, then refine with exact fixed-width HIR types
	// by unifying declared parameter AST type patterns against the actual call argument HIR types!
	out := make([]string, len(tArgs))
	for i, ta := range tArgs {
		out[i] = c.resolveCheckerType(ta, chSubst, 0)
	}
	if len(tpNodes) > 0 {
		if len(out) < len(tpNodes) {
			grown := make([]string, len(tpNodes))
			copy(grown, out)
			out = grown
		}
		tpIdx := map[string]int{}
		for i, tp := range tpNodes {
			if tp.Name() != nil {
				tpIdx[tp.Name().Text()] = i
			}
		}
		inferred := map[string]string{}
		authUnknown := map[string]bool{}
		isAuthUnknownNode := func(n *ast.Node, argT string) bool {
			if argT != "unknown" || n == nil || c.check == nil {
				return false
			}
			ct := c.check.GetTypeAtLocation(n)
			return ct == nil || ct.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0
		}
		if ce.Arguments != nil {
			// Pass 1: unify all non-closure arguments (expanding spread tuples/arrays across paramNodes) so input type params resolve first.
			pIdx := 0
			for _, a := range ce.Arguments.Nodes {
				if pIdx >= len(paramNodes) {
					break
				}
				if a.Kind == ast.KindSpreadElement {
					spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
					if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
						for _, se := range sTuple {
							if pIdx >= len(paramNodes) {
								break
							}
							if pd := paramNodes[pIdx].AsParameterDeclaration(); pd.Type != nil {
								c.unifyTypePattern(pd.Type, se, tpIdx, inferred)
							}
							pIdx++
						}
					} else if sElems := spreadElemTypes(spType); len(sElems) > 0 {
						seUnion := types.CanonicalUnion(sElems)
						for j := pIdx; j < len(paramNodes); j++ {
							if pd := paramNodes[j].AsParameterDeclaration(); pd.Type != nil {
								c.unifyTypePattern(pd.Type, seUnion, tpIdx, inferred)
							}
						}
						pIdx = len(paramNodes)
					}
					continue
				}
				if a.Kind != ast.KindArrowFunction && a.Kind != ast.KindFunctionExpression {
					pd := paramNodes[pIdx].AsParameterDeclaration()
					if pd.Type != nil {
						argT := c.inferExprHirType(a, scope)
						if isAuthUnknownNode(a, argT) {
							c.unifyTypePatternEx(pd.Type, argT, tpIdx, inferred, authUnknown)
						} else {
							c.unifyTypePattern(pd.Type, argT, tpIdx, inferred)
						}
					}
				}
				pIdx++
			}
			// Pass 2: unify closure arguments with unannotated parameters contextually bound from Pass 1 `inferred` types!
			pIdx = 0
			for _, a := range ce.Arguments.Nodes {
				if pIdx >= len(paramNodes) {
					break
				}
				if a.Kind == ast.KindSpreadElement {
					spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
					if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
						pIdx += len(sTuple)
					} else {
						pIdx = len(paramNodes)
					}
					continue
				}
				if a.Kind == ast.KindArrowFunction || a.Kind == ast.KindFunctionExpression {
					pd := paramNodes[pIdx].AsParameterDeclaration()
					if pd.Type != nil {
						inferredSig := c.inferClosureArgSigWithContext(a, pd.Type, inferred, scope)
						c.unifyTypePattern(pd.Type, inferredSig, tpIdx, inferred)
					}
				}
				pIdx++
			}
		}
		// Pass 3: unify return type annotation against contextual `expectedType` for any unpinned type parameters
		// (e.g. `const a: i8[] = mkArr()` or `const b: Box<i8> = mkBox()`).
		if retTypeNode != nil && expectedType != "" && expectedType != "unknown" {
			retInferred := map[string]string{}
			c.unifyTypePattern(retTypeNode, expectedType, tpIdx, retInferred)
			for name, val := range retInferred {
				if val == "" || val == "unknown" || authUnknown[name] {
					continue
				}
				if prev, hasArg := inferred[name]; !hasArg || prev == "" || prev == "unknown" {
					inferred[name] = val
				}
			}
		}
		for name, idx := range tpIdx {
			if refined, ok := inferred[name]; ok && refined != "" && (refined != "unknown" || authUnknown[name]) {
				out[idx] = refined
			}
		}
		// Apply declared DefaultType for un-inferred type parameters (`function pair<T, U = i8>(x: T): [T, U]`, `Base<T>.pair<U = T>()`)!
		defaultSubst := calleeBaseSubst()
		for i, tp := range tpNodes {
			if tp.Name() == nil {
				continue
			}
			name := tp.Name().Text()
			if _, wasInferred := inferred[name]; !wasInferred {
				if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
					out[i] = c.resolveTypeNode(def, defaultSubst, 0)
				}
			}
			defaultSubst[name] = out[i]
		}
	}
	return out, chSubst
}

func (c *hirCompiler) inferClosureArgSigWithContext(closureNode *ast.Node, paramTypeNode *ast.Node, inferred map[string]string, scope *hirScope) string {
	fb := scope.fn
	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	if closureNode.Kind == ast.KindArrowFunction {
		af := closureNode.AsArrowFunction()
		params = schema.RuntimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	} else {
		fe := closureNode.AsFunctionExpression()
		params = schema.RuntimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	}
	// Merge enclosing typeSubst with already-inferred call type arguments.
	mergedSubst := map[string]string{}
	for k, v := range fb.typeSubst {
		mergedSubst[k] = v
	}
	for k, v := range inferred {
		mergedSubst[k] = v
	}
	var expectedFnParams []*ast.Node
	pt := paramTypeNode
	for pt != nil && pt.Kind == ast.KindParenthesizedType {
		pt = pt.AsParenthesizedTypeNode().Type
	}
	if pt != nil && pt.Kind == ast.KindFunctionType {
		expectedFnParams = schema.RuntimeParamNodes(pt.AsFunctionTypeNode().Parameters)
	}
	inferScope := newHirScope(scope, fb, false)
	pStrs := make([]string, len(params))
	for i, p := range params {
		pd := p.AsParameterDeclaration()
		var pType string
		if pd.Type != nil {
			pType = c.resolveTypeNode(pd.Type, mergedSubst, 0)
		} else if i < len(expectedFnParams) && expectedFnParams[i].AsParameterDeclaration().Type != nil {
			pType = c.resolveTypeNode(expectedFnParams[i].AsParameterDeclaration().Type, mergedSubst, 0)
		} else {
			pType = "unknown"
		}
		pStrs[i] = pType
		if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			inferScope.declare(sym, pd.Name().Text(), pType, true)
		}
	}
	retT := "unknown"
	if retNode != nil {
		retT = c.resolveTypeNode(retNode, mergedSubst, 0)
	} else if bodyNode != nil {
		retT = c.inferBodyReturnHirType(bodyNode, inferScope)
	}
	return types.FormatFnSigType(pStrs, retT)
}

func (c *hirCompiler) lowerDirectFuncCall(ce *ast.CallExpression, sym *ast.Symbol, fnDecl *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	fd := fnDecl.AsFunctionDeclaration()
	var fnID string
	if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
		strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, fnDecl, nil, expectedType, scope)
		fnID = c.monomorphizeFunction(sym, fnDecl, nil, strArgs, chSubst)
	} else if hf, ok := c.fnBySym[sym]; ok {
		fnID = hf.ID
	}
	hf := c.fnByID[fnID]
	if hf != nil {
		fb.directCalls[hf.ID] = true
	}
	args := c.lowerCallArgs(ce.Arguments, hf, 0, scope, sp)
	retT := "void"
	name := ""
	if hf != nil {
		retT = c.ensureFunctionReturnType(hf)
		name = hf.Name
	}
	return &schema.Expr{Kind: "call", Type: retT, Name: name, Target: fnID, Args: args, Span: sp}
}

func (c *hirCompiler) isPreludeBuiltin(ident *ast.Node) bool {
	if ident == nil {
		return false
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ident))
	if sym == nil {
		return true
	}
	decl := sym.ValueDeclaration
	if decl == nil && len(sym.Declarations) > 0 {
		decl = sym.Declarations[0]
	}
	if decl == nil {
		return true
	}
	declFile := ast.GetSourceFileOfNode(decl)
	return declFile != nil && prelude.IsPath(declFile.FileName())
}

func (c *hirCompiler) lowerAndCheckCallArgs(argList *ast.NodeList, paramTypes []string, scope *hirScope, sp schema.Span, padUndef bool) []*schema.Expr {
	var args []*schema.Expr
	sf := scope.fn.file
	paramIdx := 0
	sawSpread := false
	if argList != nil {
		for _, a := range argList.Nodes {
			if a.Kind == ast.KindSpreadElement {
				sawSpread = true
				argExpr := c.lowerExpr(a, "", scope)
				if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(argExpr.Type)); len(sTuple) > 0 {
					for _, se := range sTuple {
						if paramIdx < len(paramTypes) && paramTypes[paramIdx] != "" {
							c.checkScalarCompat(paramTypes[paramIdx], se, sf, a)
						}
						paramIdx++
					}
				} else if sElems := spreadElemTypes(argExpr.Type); len(sElems) > 0 {
					for j := paramIdx; j < len(paramTypes); j++ {
						if paramTypes[j] != "" {
							for _, se := range sElems {
								c.checkScalarCompat(paramTypes[j], se, sf, a)
							}
						}
					}
					paramIdx = len(paramTypes)
				}
				args = append(args, argExpr)
				continue
			}
			pType := ""
			if paramIdx < len(paramTypes) {
				pType = paramTypes[paramIdx]
			}
			argExpr := c.lowerExpr(a, pType, scope)
			if pType != "" {
				c.checkScalarCompat(pType, argExpr.Type, sf, a)
			}
			paramIdx++
			args = append(args, argExpr)
		}
	}
	if padUndef && !sawSpread {
		for i := paramIdx; i < len(paramTypes); i++ {
			args = append(args, &schema.Expr{Kind: "undef", Type: "undefined", Span: sp})
		}
	}
	return args
}

func (c *hirCompiler) lowerCallArgs(argList *ast.NodeList, hf *schema.Function, paramOffset int, scope *hirScope, sp schema.Span) []*schema.Expr {
	var paramTypes []string
	if hf != nil && paramOffset < len(hf.Params) {
		paramTypes = make([]string, len(hf.Params)-paramOffset)
		for i := paramOffset; i < len(hf.Params); i++ {
			paramTypes[i-paramOffset] = hf.Params[i].Type
		}
	}
	return c.lowerAndCheckCallArgs(argList, paramTypes, scope, sp, hf != nil)
}

func (c *hirCompiler) lowerIndirectCall(callee *schema.Expr, argList *ast.NodeList, optional bool, scope *hirScope, sp schema.Span, callNode *ast.Node) *schema.Expr {
	fb := scope.fn
	baseCallee := types.RemoveNullishUnion(callee.Type)
	if optional && (callee.Type == "null" || callee.Type == "undefined" || callee.Type == "null|undefined" || baseCallee == "never") {
		return &schema.Expr{
			Kind: "seq",
			Type: "undefined",
			Args: []*schema.Expr{callee, {Kind: "undef", Type: "undefined", Span: sp}},
			Span: sp,
		}
	}
	sigParams, sigRet, hasSig := types.ParseFnSigType(baseCallee)
	if !hasSig {
		if td := c.typeByID[baseCallee]; td != nil {
			c.ensureTypePopulated(td)
			if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
				sigParams, sigRet, hasSig = cs.ParamTypes, cs.ReturnType, true
			}
		}
	}
	// Instantiate generic function-typed fields/variables/call-signatures (`gcbReq?: <T>(x: T) => T`)
	// at call sites (`p?.gcbReq!<i32>(3)`, `w?.omMaybe?.<i32>(4)`) so HIR carries exact instantiated types!
	if callNode != nil && callNode.Kind == ast.KindCallExpression && c.check != nil {
		if resolvedSig := c.check.GetResolvedSignature(callNode); resolvedSig != nil && resolvedSig.Declaration() != nil {
			decl := resolvedSig.Declaration()
			var tpNodes, paramNodes []*ast.Node
			var retTypeNode *ast.Node
			switch decl.Kind {
			case ast.KindFunctionType:
				ft := decl.AsFunctionTypeNode()
				if ft.TypeParameters != nil {
					tpNodes = ft.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(ft.Parameters)
				retTypeNode = ft.Type
			case ast.KindCallSignature:
				cs := decl.AsCallSignatureDeclaration()
				if cs.TypeParameters != nil {
					tpNodes = cs.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(cs.Parameters)
				retTypeNode = cs.Type
			case ast.KindMethodSignature:
				ms := decl.AsMethodSignatureDeclaration()
				if ms.TypeParameters != nil {
					tpNodes = ms.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(ms.Parameters)
				retTypeNode = ms.Type
			}
			if len(tpNodes) > 0 {
				var ownerTD *schema.TypeDecl
				ownerID := callee.OwnerType
				if ownerID == "" && callee.Kind == "non_null" && callee.Left != nil {
					ownerID = callee.Left.OwnerType
				}
				if ownerID != "" {
					ownerTD = c.typeByID[ownerID]
				}
				strArgs, _ := c.extractCallTypeArgs(callNode.AsCallExpression(), decl, ownerTD, scope)
				callSubst := map[string]string{}
				for k, v := range fb.typeSubst {
					callSubst[k] = v
				}
				if ownerTD != nil {
					for k, v := range c.classTypeSubst[ownerTD.ID] {
						callSubst[k] = v
					}
				}
				for i, tp := range tpNodes {
					if i < len(strArgs) && tp.Name() != nil && strArgs[i] != "" && strArgs[i] != "unknown" {
						callSubst[tp.Name().Text()] = strArgs[i]
					}
				}
				instParams := make([]string, 0, len(paramNodes))
				for _, p := range paramNodes {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, callSubst, 0)
					}
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					instParams = append(instParams, pt)
				}
				instRet := "void"
				if retTypeNode != nil {
					instRet = c.resolveTypeNode(retTypeNode, callSubst, 0)
				}
				sigParams, sigRet, hasSig = instParams, instRet, true
			}
		}
	}
	var args []*schema.Expr
	argsLowered := false
	retT := c.resolveCheckerType(c.check.GetTypeAtLocation(callNode), fb.checkerSubst, 0)
	if !hasSig {
		if parts := types.SplitUnionTopLevel(baseCallee); len(parts) > 1 {
			var armParams [][]string
			var armRets []string
			allCallable := true
			for _, p := range parts {
				if ps, rt, ok := types.ParseFnSigType(p); ok {
					armParams = append(armParams, ps)
					if rt != "" && rt != "unknown" {
						armRets = append(armRets, rt)
					}
					continue
				}
				if td := c.typeByID[p]; td != nil {
					c.ensureTypePopulated(td)
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
						armParams = append(armParams, cs.ParamTypes)
						if cs.ReturnType != "" && cs.ReturnType != "unknown" {
							armRets = append(armRets, cs.ReturnType)
						}
						continue
					}
				}
				allCallable = false
				break
			}
			if allCallable && len(armParams) > 0 {
				minP, maxP := len(armParams[0]), len(armParams[0])
				for _, ps := range armParams[1:] {
					if len(ps) < minP {
						minP = len(ps)
					}
					if len(ps) > maxP {
						maxP = len(ps)
					}
				}
				if minP != maxP {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("union callable '%s' has mismatched parameter arity across arms (%d vs %d)", baseCallee, minP, maxP), fb.file, callNode)
					args = c.lowerAndCheckCallArgs(argList, armParams[0], scope, sp, false)
				} else {
					args = c.lowerAndCheckCallArgs(argList, armParams[0], scope, sp, true)
					for ai := 1; ai < len(armParams); ai++ {
						for pi := 0; pi < len(args) && pi < len(armParams[ai]); pi++ {
							if args[pi].Kind != "spread" && armParams[ai][pi] != "" {
								c.checkScalarCompat(armParams[ai][pi], args[pi].Type, fb.file, callNode)
							}
						}
					}
				}
				argsLowered = true
				if len(armRets) > 0 {
					retT = types.CanonicalUnion(armRets)
				}
				hasSig = true
				sigRet = retT
			}
		}
	}
	if !argsLowered {
		args = c.lowerAndCheckCallArgs(argList, sigParams, scope, sp, hasSig)
	}
	if !hasSig && baseCallee != "never" {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("expression of type '%s' is not callable with a static tsfg function signature", callee.Type), fb.file, callNode)
	}
	if hasSig {
		if sigRet != "" {
			retT = sigRet
		} else {
			// Self-recursive unannotated nested function whose return type is still being inferred:
			// keep empty placeholder so inferReturnTypeFromBody ignores self-calls and backpatchSelfCallTypes fills the exact scalar!
			retT = ""
		}
	}
	kind := "call_indirect"
	if optional {
		kind = "opt_call"
		retT = types.AddUndefinedUnion(retT)
	}
	// Track indirect calls for sound kernel effect analysis (unless callee is a direct fn_ref/closure whose effects are already in directCalls).
	if callee.Kind != "fn_ref" && callee.Kind != "closure" {
		fb.effects["indirect_call"] = true
	}
	return &schema.Expr{Kind: kind, Type: retT, Receiver: callee, Args: args, Optional: optional, Span: sp}
}

func (c *hirCompiler) lowerClosureExpr(node *ast.Node, localName string, expectedType string, scope *hirScope) *schema.Expr {
	parentFb := scope.fn
	sf := parentFb.file
	sp := schema.NodeSpan(sf, node)
	parentFb.effects["alloc"] = true
	parentFb.closureSeq++

	clName := localName
	if clName == "" {
		clName = fmt.Sprintf("closure_%d", parentFb.closureSeq-1)
	}
	clID := fmt.Sprintf("closure:%s#%s", parentFb.fn.ID, clName)
	for c.fnByID[clID] != nil {
		c.anonSeq++
		clID = fmt.Sprintf("closure:%s#%s_%d", parentFb.fn.ID, clName, c.anonSeq)
	}

	clOwnerClass := ""
	if node.Kind == ast.KindArrowFunction {
		clOwnerClass = parentFb.ownerClass
	}
	isGen := node.Kind == ast.KindFunctionExpression && node.AsFunctionExpression().AsteriskToken != nil
	hf := &schema.Function{
		ID:          clID,
		Name:        clName,
		Kind:        "closure",
		ModulePath:  sf.FileName(),
		OwnerClass:  clOwnerClass,
		ParentFnID:  parentFb.fn.ID,
		IsGenerator: isGen,
		Span:        sp,
	}
	if isGen {
		hf.Markers = []string{MarkerCoroutine}
		hf.FnMeta = &schema.FnMeta{IsCoroutine: true}
	}

	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	var typeParams []*ast.Node
	switch node.Kind {
	case ast.KindArrowFunction:
		af := node.AsArrowFunction()
		if af.TypeParameters != nil {
			typeParams = af.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	case ast.KindFunctionExpression:
		fe := node.AsFunctionExpression()
		if fe.TypeParameters != nil {
			typeParams = fe.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	case ast.KindFunctionDeclaration:
		fd := node.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			typeParams = fd.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(fd.Parameters)
		retNode = fd.Type
		bodyNode = fd.Body
	}
	if len(typeParams) > 0 {
		c.addError("r01-unsupported-generic-closure", "r01-generics", "lowering",
			"generic closures and nested generic functions are unsupported in tsfg because closures require a single concrete monomorphic ABI; hoist to a top-level generic function or class method", sf, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}

	expParams, expRet, hasExpSig := types.ParseFnSigType(types.RemoveNullishUnion(expectedType))
	sig := c.check.GetSignatureFromDeclaration(node)
	for i, p := range params {
		pd := p.AsParameterDeclaration()
		if pd.DotDotDotToken != nil {
			c.addError("r01-unsupported-rest", "r01-parameters", "types",
				"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
		}
		var pt string
		if pd.Type != nil {
			pt = c.resolveTypeNode(pd.Type, parentFb.typeSubst, 0)
		} else if hasExpSig && i < len(expParams) && expParams[i] != "" && expParams[i] != "unknown" {
			pt = expParams[i]
		} else {
			pt = c.resolveParamOrVarType(pd.Type, pd.Initializer, p, parentFb.typeSubst, parentFb.checkerSubst)
			if pt == "unknown" && sig != nil && i < len(sig.Parameters()) {
				pt = c.resolveCheckerType(c.check.GetTypeOfSymbol(sig.Parameters()[i]), parentFb.checkerSubst, 0)
			}
		}
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = types.AddUndefinedUnion(pt)
		}
		pName := paramNameAt(pd, i)
		hf.Params = append(hf.Params, schema.Param{
			Name:     pName,
			Type:     pt,
			Optional: pd.QuestionToken != nil || pd.Initializer != nil,
			NoEscape: hasNoEscapeParamMarker(sf, node, p, pName),
			Span:     schema.NodeSpan(sf, p),
		})
	}
	explicitRet := false
	if retNode != nil {
		hf.ReturnType = c.resolveTypeNode(retNode, parentFb.typeSubst, 0)
		explicitRet = true
	} else if hasExpSig && expRet != "" && expRet != "unknown" {
		hf.ReturnType = expRet
		explicitRet = true
	} else {
		hf.ReturnType = "" // infer exact fixed-width return type from lowered body (NEVER erase i32/i8 to f64!)
	}

	c.fnByID[clID] = hf
	c.functions = append(c.functions, hf)

	clFb := c.newFnBuild(hf, parentFb, sf, parentFb.typeSubst, parentFb.checkerSubst)
	if c.fnNeedsEnv[node] {
		hf.NeedsEnv = true
	}
	if node.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
		clFb.effects["await"] = true
	}
	clScope := newHirScope(scope, clFb, false)
	if node.Kind == ast.KindFunctionExpression && node.AsFunctionExpression().Name() != nil {
		if feSym := c.resolveSymbol(c.check.GetSymbolAtLocation(node.AsFunctionExpression().Name())); feSym != nil {
			c.fnExprBySym[feSym] = hf
			defer delete(c.fnExprBySym, feSym)
		}
	}
	hf.Body = append(hf.Body, c.bindFunctionParams(params, 0, hf, clScope, sf)...)
	prevActive := c.activeScope
	c.activeScope = clScope
	defer func() { c.activeScope = prevActive }()

	c.loweringFn[hf.ID] = true
	defer delete(c.loweringFn, hf.ID)

	if bodyNode != nil {
		if bodyNode.Kind == ast.KindBlock {
			preRet := ""
			if !explicitRet {
				preRet = c.preInferBodyReturnType(bodyNode, clScope)
				if preRet != "" {
					c.preInferredRet[hf.ID] = preRet
					defer delete(c.preInferredRet, hf.ID)
				}
			}
			hf.Body = append(hf.Body, c.lowerBlockStmts(bodyNode.AsBlock().Statements.Nodes, clScope)...)
			if !explicitRet {
				hf.ReturnType = inferReturnTypeFromBody(hf.Body)
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, preRet, hf.ReturnType, sf, node)
			}
		} else {
			retHint := hf.ReturnType
			if retHint == "void" {
				retHint = ""
			}
			ex := c.lowerExpr(bodyNode, retHint, clScope)
			if explicitRet && hf.ReturnType != "void" {
				c.checkScalarCompat(hf.ReturnType, ex.Type, sf, bodyNode)
			} else if !explicitRet {
				hf.ReturnType = ex.Type
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, "", hf.ReturnType, sf, node)
			}
			hf.Body = append(hf.Body, schema.Stmt{Kind: "return", Expr: ex, Span: ex.Span})
		}
	} else if hf.ReturnType == "" {
		hf.ReturnType = "void"
	}
	c.finishFnBuild(clFb)
	parentFb.directCalls[clID] = true

	// Propagate closure effects into parent's transitive tracking if invoked, and link captured env!
	return &schema.Expr{
		Kind:   "closure",
		Type:   fnSignatureType(hf),
		Name:   clName,
		Target: clID,
		Span:   sp,
	}
}
