// SPDX-License-Identifier: Apache-2.0
// Side-effect-free expression HIR type inference.
package hir

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) inferExprHirType(node *ast.Node, scope *hirScope) string {
	if node == nil {
		return "unknown"
	}
	fb := scope.fn
	switch node.Kind {
	case ast.KindParenthesizedExpression:
		return c.inferExprHirType(node.AsParenthesizedExpression().Expression, scope)
	case ast.KindNumericLiteral:
		return compat.InferUntypedNumericLiteralType(schema.TrimmedNodeText(fb.file, node), false)
	case ast.KindPrefixUnaryExpression:
		pu := node.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindMinusToken && pu.Operand != nil {
			opnd := pu.Operand
			for opnd != nil && opnd.Kind == ast.KindParenthesizedExpression {
				opnd = opnd.AsParenthesizedExpression().Expression
			}
			if opnd != nil && opnd.Kind == ast.KindNumericLiteral {
				return compat.InferUntypedNumericLiteralType(schema.TrimmedNodeText(fb.file, opnd), true)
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
				if k, ok := schema.SafePropNameText(pa.Name()); ok && pa.Initializer != nil {
					setField(k, c.inferExprHirType(pa.Initializer, scope))
					explicitKeys[k] = true
				}
			case ast.KindShorthandPropertyAssignment:
				spa := p.AsShorthandPropertyAssignment()
				if k, ok := schema.SafePropNameText(spa.Name()); ok {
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
				for _, part := range types.SplitUnionTopLevel(types.RemoveNullishUnion(st)) {
					if _, rv, isRec := types.ParseTwoGenericArgs(part, "Record"); isRec && rv != "" {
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
			rvUnion := types.CanonicalUnion(spreadRecordVals)
			if len(fieldOrder) == 0 {
				return "Record<string," + rvUnion + ">"
			}
			for _, k := range fieldOrder {
				if !explicitKeys[k] {
					fieldMap[k] = types.CanonicalUnion([]string{fieldMap[k], rvUnion})
				}
			}
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
			}
			return c.internStructLitWithOpenVal(fields, nil, rvUnion)
		}
		if len(fieldOrder) > 0 {
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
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
				if schema.IsNumericLiteralNode(el) {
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
					if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(st)); isTup && len(tupElems) == 0 {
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
				if schema.IsNumericLiteralNode(el) && prelude.ScalarTypes[litHint] && litHint != "bool" {
					et = litHint
				}
				if et == "unknown" || slices.Contains(types.SplitUnionTopLevel(et), "unknown") {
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
				return "Array<" + types.CanonicalUnion(elTypes) + ">"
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
			params = schema.RuntimeParamNodes(af.Parameters)
			retNode = af.Type
			bodyNode = af.Body
		} else {
			fe := node.AsFunctionExpression()
			params = schema.RuntimeParamNodes(fe.Parameters)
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
				pStrs[i] = types.AddUndefinedUnion(pStrs[i])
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
		return types.FormatFnSigType(pStrs, retT)
	case ast.KindPropertyAccessExpression:
		pa := node.AsPropertyAccessExpression()
		if _, ok := schema.SafePropNameText(pa.Name()); ok {
			pname := c.propAccessMemberName(pa.Name())
			opt := pa.QuestionDotToken != nil || ast.IsOptionalChain(node)
			wrapOpt := func(t string) string {
				if opt {
					return types.AddUndefinedUnion(t)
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
							return types.FormatFnSigType(sm.ParamTypes, sm.ReturnType)
						}
					}
				} else if clsDecl, isGenCls := c.classDecls[recvSym]; isGenCls && clsDecl != nil {
					if sFn, sSlot := c.findStaticMemberOnClassDecl(clsDecl, pname, "static_method"); sFn != nil || sSlot != nil {
						if sFn != nil {
							c.ensureFunctionReturnType(sFn)
							return fnSignatureType(sFn)
						}
						if sSlot != nil && sSlot.ReturnType != "" {
							return types.FormatFnSigType(sSlot.ParamTypes, sSlot.ReturnType)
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
				baseT = types.RemoveNullishUnion(baseT)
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
			if ft, ok := inferVecScratchPropType(baseT, pname); ok {
				return wrapOpt(ft)
			}
			if pname == "size" {
				if _, _, ok := types.ParseTwoGenericArgs(baseT, "Map"); ok {
					return wrapOpt("i32")
				}
				if _, ok := types.ParseGenericArg(baseT, "Set"); ok {
					return wrapOpt("i32")
				}
			}
			if pname == "value" {
				if elem, ok := types.ParseGenericArg(baseT, "UniformBuffer"); ok {
					return wrapOpt(elem)
				}
			}
			if ft, ok := c.inferGpuV3PropAccessType(baseT, pname); ok {
				return wrapOpt(ft)
			}
			if _, ok := types.ParseGenericArg(baseT, "Handle"); ok {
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
		recvT := types.RemoveNullishUnion(c.inferExprHirType(ea.Expression, scope))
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
			if bi, ok := compat.ParseExactIntLiteral(schema.TrimmedNodeText(fb.file, idxNode), false); ok && bi.IsInt64() {
				constIdx = int(bi.Int64())
				hasConstIdx = true
			}
		}
		elT, _, _, _, _ := c.resolveElemAccessType(recvT, constIdx, hasConstIdx)
		if elT != "" && elT != "unknown" {
			if ea.QuestionDotToken != nil || ast.IsOptionalChain(node) {
				return types.AddUndefinedUnion(elT)
			}
			return c.narrowNullishByCFA(node, elT)
		}
	case ast.KindBinaryExpression:
		be := node.AsBinaryExpression()
		op := schema.TokenToOpStr(be.OperatorToken.Kind)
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
				slices.Contains(types.SplitUnionTopLevel(lt), "unknown") ||
				slices.Contains(types.SplitUnionTopLevel(rt), "unknown") {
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
			lt := types.RemoveNullishUnion(c.inferExprHirType(be.Left, scope))
			rt := c.inferExprHirType(be.Right, scope)
			if lt == "unknown" || slices.Contains(types.SplitUnionTopLevel(lt), "unknown") ||
				rt == "unknown" || slices.Contains(types.SplitUnionTopLevel(rt), "unknown") {
				return "unknown"
			}
			if lt == "never" {
				return rt
			}
			if lt != "" {
				res := lt
				for _, rp := range types.SplitUnionTopLevel(rt) {
					if (rp == "null" || rp == "undefined") && !slices.Contains(types.SplitUnionTopLevel(res), rp) {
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
		leftLit := schema.IsNumericLiteralNode(be.Left)
		rightLit := schema.IsNumericLiteralNode(be.Right)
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
			return compat.BinaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right)
		}
		if leftLit && !rightLit {
			rt = c.inferExprHirType(be.Right, scope)
			if rt == "" && c.inferringPreScan {
				return ""
			}
			if rt != "" {
				return compat.BinaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right)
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
		if res := compat.BinaryNumericResultType(op, lt, rt, leftLit, rightLit, be.Left, be.Right); res != "" {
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
			if rt, ok := c.inferP4NewExprType(cname, ne, fb); ok {
				return rt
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
				return types.AddUndefinedUnion(t)
			}
			return t
		}
		if ce.Expression.Kind == ast.KindIdentifier {
			cname := ce.Expression.Text()
			if conv, ok := prelude.ConversionFuncs[cname]; ok && c.isPreludeBuiltin(ce.Expression) {
				return conv.Target
			}
			if c.isPreludeBuiltin(ce.Expression) {
				if rt, ok := c.inferVecScratchDirectCallType(cname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferEcsGpuV2DirectCallType(cname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferGpuV3DirectCallType(cname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferP0P1DirectCallType(cname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferP4DirectCallType(cname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				switch cname {
				case "readSpan", "mutSpan":
					if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
						ownerT := c.inferExprHirType(ce.Arguments.Nodes[0], scope)
						if elems, _, _ := types.ParseSpanOwnerArrayType(ownerT); len(elems) > 0 {
							elem := elems[0]
							if len(elems) > 1 {
								elem = types.CanonicalUnion(elems)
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
						if _, retT, okSig := types.ParseFnSigType(pending.bind.typ); okSig && retT != "" {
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
				baseCallee := types.RemoveNullishUnion(calleeT)
				if optCall && (calleeT == "null" || calleeT == "undefined" || calleeT == "null|undefined" || baseCallee == "never") {
					return "undefined"
				}
				if _, retT, ok := types.ParseFnSigType(baseCallee); ok && retT != "" && retT != "unknown" {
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
			if _, ok := schema.SafePropNameText(pa.Name()); ok {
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
						if baseName == "JsonCodec" && mname == "decode" && ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
							return "DecodeResult<" + c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0) + ">"
						}
						if baseName == "BinaryCodec" {
							if mname == "encode" {
								return "void"
							}
							if mname == "decode" && ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
								return c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
							}
						}
						if baseName == "VersionedCodec" {
							if mname == "encode" {
								return "void"
							}
							if mname == "schemaHash" {
								return "u64"
							}
							if mname == "decode" && ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
								return c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
							}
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
						if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(mSym.ValueDeclaration) {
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
						if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(mSym.ValueDeclaration) {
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
				recvT := c.narrowUnionTypeByCFA(types.RemoveNullishUnion(c.inferExprHirType(pa.Expression, scope)), pa.Expression, fb.typeSubst, fb.checkerSubst)
				if rt, ok := c.inferVecScratchMethodCallType(recvT, mname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferEcsGpuV2MethodCallType(recvT, mname, ce, scope); ok {
					return wrapCallOpt(rt)
				}
				if rt, ok := c.inferP4MethodCallType(recvT, mname); ok {
					return wrapCallOpt(rt)
				}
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
									params = schema.RuntimeParamNodes(af.Parameters)
									retNode = af.Type
									bodyNode = af.Body
								} else {
									fe := cb.AsFunctionExpression()
									params = schema.RuntimeParamNodes(fe.Parameters)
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
								if _, cbRet, ok := types.ParseFnSigType(types.RemoveNullishUnion(cbT)); ok && cbRet != "" && cbRet != "unknown" {
									return wrapCallOpt("Array<" + cbRet + ">")
								}
							}
						}
					case "filter", "slice", "concat", "reverse":
						return wrapCallOpt("Array<" + elem + ">")
					case "pop", "shift", "find":
						return wrapCallOpt(types.AddUndefinedUnion(elem))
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
				if _, valT, ok := types.ParseTwoGenericArgs(recvT, "Map"); ok {
					switch mname {
					case "get":
						return wrapCallOpt(types.AddUndefinedUnion(valT))
					case "has", "delete":
						return wrapCallOpt("bool")
					}
				}
				if _, ok := types.ParseGenericArg(recvT, "Set"); ok {
					if mname == "has" || mname == "delete" {
						return wrapCallOpt("bool")
					}
				}
				if elem, ok := types.ParseGenericArg(recvT, "ReadSpan"); ok && mname == "at" {
					return wrapCallOpt(elem)
				}
				if elem, ok := types.ParseGenericArg(recvT, "Span"); ok && mname == "at" {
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
				} else if parts := types.SplitUnionTopLevel(recvT); len(parts) > 1 {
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
						return wrapCallOpt(types.CanonicalUnion(armRets))
					}
				}
			}
		} else {
			if calleeT := c.inferExprHirType(ce.Expression, scope); calleeT != "" && calleeT != "unknown" {
				baseCallee := types.RemoveNullishUnion(calleeT)
				if optCall && (calleeT == "null" || calleeT == "undefined" || calleeT == "null|undefined" || baseCallee == "never") {
					return "undefined"
				}
				if _, retT, ok := types.ParseFnSigType(baseCallee); ok && retT != "" && retT != "unknown" {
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
			slices.Contains(types.SplitUnionTopLevel(tt), "unknown") ||
			slices.Contains(types.SplitUnionTopLevel(et), "unknown") {
			return "unknown"
		}
		if tt != "" && et != "" {
			if tt == et {
				return tt
			}
			if schema.IsNumericLiteralNode(ce.WhenTrue) && !schema.IsNumericLiteralNode(ce.WhenFalse) {
				if sc := singleNullishScalarInUnion(et); sc != "" && compat.NumericLiteralNodeFitsScalar(ce.WhenTrue, sc) {
					tt = sc
				}
			} else if schema.IsNumericLiteralNode(ce.WhenFalse) && !schema.IsNumericLiteralNode(ce.WhenTrue) {
				if sc := singleNullishScalarInUnion(tt); sc != "" && compat.NumericLiteralNodeFitsScalar(ce.WhenFalse, sc) {
					et = sc
				}
			}
			if tt == et {
				return tt
			}
			return mergeHirUnionTypes(tt, et)
		}
	case ast.KindNonNullExpression:
		return types.RemoveNullishUnion(c.inferExprHirType(node.AsNonNullExpression().Expression, scope))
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
