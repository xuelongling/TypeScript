// SPDX-License-Identifier: Apache-2.0
// TypeScript checker type formatting, generic owner substitution, and heritage resolution for LSP.
package lsp

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	tsfgtypes "github.com/microsoft/typescript-go/internal/tsfg/types"
)

// lspFormatType formats a TypeScript checker type preserving fixed-width tsfg scalar aliases
// (`i8`..`u64`, `isize`, `usize`, `f16`, `f32`, `f64`, `bool`) instead of erasing them to `number`/`boolean`.
func lspFormatType(check *checker.Checker, t *checker.Type) string {
	return lspFormatTypeDepth(check, t, 0)
}

func lspFormatTypeDepth(check *checker.Checker, t *checker.Type, depth int) string {
	if check == nil || t == nil || depth > 8 {
		return "unknown"
	}
	if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
		name := alias.Symbol().Name
		if prelude.ScalarTypes[name] {
			return name
		}
		if name == "Readonly" || name == "DeepReadonly" {
			if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
				return name + "<" + lspFormatTypeDepth(check, aArgs[0], depth+1) + ">"
			}
		}
	}
	if sName, ok := check.TSFGPureScalarBrand(t); ok {
		return sName
	}
	if sName, extras, ok := check.TSFGExtractBrandComponents(t); ok && len(extras) > 0 {
		parts := make([]string, 0, 1+len(extras))
		parts = append(parts, sName)
		for _, ex := range extras {
			parts = append(parts, lspFormatTypeDepth(check, ex, depth+1))
		}
		return strings.Join(parts, " & ")
	}
	if t.IsIntersection() {
		parts := make([]string, 0, len(t.Types()))
		for _, m := range t.Types() {
			parts = append(parts, lspFormatTypeDepth(check, m, depth+1))
		}
		return strings.Join(parts, " & ")
	}
	if t.IsUnion() {
		parts := make([]string, 0, len(t.Types()))
		seen := map[string]bool{}
		for _, m := range t.Types() {
			s := lspFormatTypeDepth(check, m, depth+1)
			if _, arrowIdx := tsfgtypes.FindTopLevelArrow(s); arrowIdx > 0 {
				s = "(" + s + ")"
			}
			if !seen[s] {
				seen[s] = true
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " | ")
	}
	flags := t.Flags()
	switch {
	case flags&checker.TypeFlagsVoid != 0:
		return "void"
	case flags&checker.TypeFlagsUndefined != 0:
		return "undefined"
	case flags&checker.TypeFlagsNull != 0:
		return "null"
	case flags&checker.TypeFlagsNever != 0:
		return "never"
	case flags&checker.TypeFlagsUnknown != 0 || flags&checker.TypeFlagsAny != 0:
		return "unknown"
	case flags&checker.TypeFlagsBooleanLike != 0:
		return "bool"
	case flags&checker.TypeFlagsStringLike != 0:
		return "string"
	case flags&checker.TypeFlagsNumberLike != 0:
		return "f64"
	}
	if checker.IsTupleType(t) {
		tArgs := check.TSFGTypeArguments(t)
		elems := make([]string, len(tArgs))
		for i, a := range tArgs {
			elems[i] = lspFormatTypeDepth(check, a, depth+1)
		}
		res := "[" + strings.Join(elems, ", ") + "]"
		if check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "readonly " + res
		}
		return res
	}
	if check.IsArrayType(t) {
		elem := check.GetElementTypeOfArrayType(t)
		if check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ReadonlyArray<" + lspFormatTypeDepth(check, elem, depth+1) + ">"
		}
		return "Array<" + lspFormatTypeDepth(check, elem, depth+1) + ">"
	}
	if sym := t.Symbol(); sym != nil {
		if tArgs := check.TSFGTypeArguments(t); len(tArgs) > 0 {
			argStrs := make([]string, len(tArgs))
			for i, a := range tArgs {
				argStrs[i] = lspFormatTypeDepth(check, a, depth+1)
			}
			if sym.Name == "Array" {
				return "Array<" + argStrs[0] + ">"
			}
			if sym.Name == "ReadonlyArray" {
				return "ReadonlyArray<" + argStrs[0] + ">"
			}
			return sym.Name + "<" + strings.Join(argStrs, ", ") + ">"
		}
	}
	if callSigs := check.GetSignaturesOfType(t, checker.SignatureKindCall); len(callSigs) > 0 && t.Symbol() == nil {
		sig := callSigs[0]
		ps := make([]string, 0, len(sig.Parameters()))
		for _, p := range sig.Parameters() {
			pt := check.GetTypeOfSymbol(p)
			optMark := ""
			if p.ValueDeclaration != nil && p.ValueDeclaration.Kind == ast.KindParameter {
				pd := p.ValueDeclaration.AsParameterDeclaration()
				if pd.QuestionToken != nil && pd.Initializer == nil {
					optMark = "?"
				}
			} else if p.Flags&ast.SymbolFlagsOptional != 0 {
				optMark = "?"
			}
			ps = append(ps, p.Name+optMark+": "+lspFormatTypeDepth(check, pt, depth+1))
		}
		rt := lspFormatTypeDepth(check, check.GetReturnTypeOfSignature(sig), depth+1)
		return fmt.Sprintf("(%s) => %s", strings.Join(ps, ", "), rt)
	}
	return check.TypeToString(t)
}

func lspFormatDeclType(check *checker.Checker, sf *ast.SourceFile, typeNode *ast.Node, fallback *checker.Type) string {
	if typeNode != nil {
		return tsfgtypes.NormalizeTypeText(schema.TrimmedNodeText(sf, typeNode))
	}
	if fallback != nil {
		return tsfgtypes.NormalizeTypeText(lspFormatType(check, fallback))
	}
	return "unknown"
}

func lspInferUntypedLiteralType(sf *ast.SourceFile, initNode *ast.Node) string {
	if sf == nil || initNode == nil {
		return ""
	}
	for initNode.Kind == ast.KindParenthesizedExpression {
		initNode = initNode.AsParenthesizedExpression().Expression
	}
	switch initNode.Kind {
	case ast.KindNumericLiteral:
		return compat.InferUntypedNumericLiteralType(schema.TrimmedNodeText(sf, initNode), false)
	case ast.KindPrefixUnaryExpression:
		pu := initNode.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindMinusToken && pu.Operand != nil {
			opnd := pu.Operand
			for opnd != nil && opnd.Kind == ast.KindParenthesizedExpression {
				opnd = opnd.AsParenthesizedExpression().Expression
			}
			if opnd != nil && opnd.Kind == ast.KindNumericLiteral {
				return compat.InferUntypedNumericLiteralType(schema.TrimmedNodeText(sf, opnd), true)
			}
		}
	case ast.KindAsExpression:
		ae := initNode.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return ""
		}
		return schema.TrimmedNodeText(sf, ae.Type)
	case ast.KindTypeAssertionExpression:
		ta := initNode.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return ""
		}
		return schema.TrimmedNodeText(sf, ta.Type)
	case ast.KindArrayLiteralExpression:
		al := initNode.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) > 0 {
			first := lspInferUntypedLiteralType(sf, al.Elements.Nodes[0])
			if first != "" {
				allSame := true
				for _, el := range al.Elements.Nodes[1:] {
					if lspInferUntypedLiteralType(sf, el) != first {
						allSame = false
						break
					}
				}
				if allSame {
					return "Array<" + first + ">"
				}
			}
		}
	}
	return ""
}

func lspTypeParamsOfOwner(decl *ast.Node) []*ast.Node {
	if decl == nil {
		return nil
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindClassDeclaration:
			if cd := cur.AsClassDeclaration(); cd.TypeParameters != nil {
				return cd.TypeParameters.Nodes
			}
			return nil
		case ast.KindInterfaceDeclaration:
			if id := cur.AsInterfaceDeclaration(); id.TypeParameters != nil {
				return id.TypeParameters.Nodes
			}
			return nil
		}
	}
	return nil
}

func lspParseNamedGeneric(s string) (string, []string, bool) {
	s = strings.TrimSpace(tsfgtypes.StripOuterParens(s))
	lt := strings.IndexByte(s, '<')
	if lt <= 0 || !strings.HasSuffix(s, ">") {
		return "", nil, false
	}
	base := strings.TrimSpace(s[:lt])
	if base == "" || strings.ContainsAny(base, " ([{|") {
		return "", nil, false
	}
	inner := strings.TrimSpace(s[lt+1 : len(s)-1])
	if inner == "" {
		return base, nil, true
	}
	return base, tsfgtypes.SplitTopLevel(inner, ','), true
}

func lspMatchTypePattern(pattern, actual string, tpSet map[string]bool, out map[string]string) {
	lspMatchTypePatternDepth(pattern, actual, tpSet, out, false, 0)
}

func lspMatchTypePatternDepth(pattern, actual string, tpSet map[string]bool, out map[string]string, allowUnknown bool, depth int) {
	if depth > 10 || pattern == "" || actual == "" || (actual == "unknown" && !allowUnknown) {
		return
	}
	p := tsfgtypes.NormalizeTypeText(pattern)
	a := tsfgtypes.NormalizeTypeText(actual)
	if p == "" || a == "" || (a == "unknown" && !allowUnknown) {
		return
	}
	if tpSet[p] {
		if out[p] == "" {
			out[p] = a
		}
		return
	}
	// Strip optional/nullish union wrappers when matching single non-nullish arm
	pNonNull := tsfgtypes.RemoveNullishUnion(p)
	aNonNull := tsfgtypes.RemoveNullishUnion(a)
	if pNonNull != p && pNonNull != "" && pNonNull != "never" {
		lspMatchTypePatternDepth(pNonNull, aNonNull, tpSet, out, allowUnknown, depth+1)
		return
	}
	if e1, ok1 := tsfgtypes.ExtractIndexableElem(p); ok1 {
		if e2, ok2 := tsfgtypes.ExtractIndexableElem(a); ok2 {
			lspMatchTypePatternDepth(e1, e2, tpSet, out, allowUnknown, depth+1)
			return
		}
		if tup := tsfgtypes.ParseTupleTypes(a); len(tup) > 0 {
			lspMatchTypePatternDepth(e1, tsfgtypes.CanonicalUnion(tup), tpSet, out, allowUnknown, depth+1)
			return
		}
	}
	if t1 := tsfgtypes.ParseTupleTypes(p); len(t1) > 0 {
		if t2 := tsfgtypes.ParseTupleTypes(a); len(t2) == len(t1) {
			for i := range t1 {
				lspMatchTypePatternDepth(t1[i], t2[i], tpSet, out, allowUnknown, depth+1)
			}
			return
		}
	}
	if p1, r1, ok1 := tsfgtypes.ParseFnSigType(p); ok1 {
		if p2, r2, ok2 := tsfgtypes.ParseFnSigType(a); ok2 {
			for i := 0; i < len(p1) && i < len(p2); i++ {
				lspMatchTypePatternDepth(p1[i], p2[i], tpSet, out, allowUnknown, depth+1)
			}
			lspMatchTypePatternDepth(r1, r2, tpSet, out, allowUnknown, depth+1)
			return
		}
	}
	if b1, args1, ok1 := lspParseNamedGeneric(p); ok1 {
		if b2, args2, ok2 := lspParseNamedGeneric(a); ok2 && b1 == b2 && len(args1) == len(args2) {
			for i := range args1 {
				lspMatchTypePatternDepth(args1[i], args2[i], tpSet, out, allowUnknown, depth+1)
			}
			return
		}
	}
	if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") && strings.HasPrefix(a, "{") && strings.HasSuffix(a, "}") {
		inner := strings.TrimSpace(p[1 : len(p)-1])
		for _, member := range tsfgtypes.SplitTopLevel(inner, ';') {
			member = strings.TrimSpace(member)
			if rest, isRO := tsfgtypes.TrimReadonlyKeyword(member); isRO {
				member = rest
			}
			colon := tsfgtypes.FindTopLevelColon(member)
			if colon <= 0 {
				continue
			}
			k := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(member[:colon]), "?"))
			vp := strings.TrimSpace(member[colon+1:])
			if va := lspLookupObjectTypeLitProp(a, k); va != "" {
				lspMatchTypePatternDepth(vp, va, tpSet, out, allowUnknown, depth+1)
			}
		}
	}
}

func lspFindCtorParams(check *checker.Checker, cd *ast.ClassDeclaration, depth int) ([]*ast.Node, *ast.SourceFile) {
	if cd == nil || depth > 8 {
		return nil, nil
	}
	if cd.Members != nil {
		for _, m := range cd.Members.Nodes {
			if m.Kind == ast.KindConstructor && m.AsConstructorDeclaration().Parameters != nil {
				return m.AsConstructorDeclaration().Parameters.Nodes, ast.GetSourceFileOfNode(m)
			}
		}
	}
	if cd.HeritageClauses != nil {
		for _, hc := range cd.HeritageClauses.Nodes {
			h := hc.AsHeritageClause()
			if h.Token == ast.KindExtendsKeyword && h.Types != nil {
				for _, bt := range h.Types.Nodes {
					ext := bt.AsExpressionWithTypeArguments()
					if ext == nil || ext.Expression == nil {
						continue
					}
					if sym := resolveCanonicalSymbol(check, ext.Expression); sym != nil {
						bDecl := sym.ValueDeclaration
						if bDecl == nil && len(sym.Declarations) > 0 {
							bDecl = sym.Declarations[0]
						}
						if bDecl != nil && bDecl.Kind == ast.KindClassDeclaration {
							if ps, bsf := lspFindCtorParams(check, bDecl.AsClassDeclaration(), depth+1); len(ps) > 0 {
								return ps, bsf
							}
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func lspExtractTypeArgTextsFromExpr(hir *tsfghir.Compiler, check *checker.Checker, expr *ast.Node) []string {
	if expr == nil {
		return nil
	}
	for expr != nil {
		switch expr.Kind {
		case ast.KindParenthesizedExpression:
			expr = expr.AsParenthesizedExpression().Expression
			continue
		case ast.KindNonNullExpression:
			expr = expr.AsNonNullExpression().Expression
			continue
		case ast.KindAsExpression:
			ae := expr.AsAsExpression()
			if !ast.IsConstTypeReference(ae.Type) {
				if args := lspExtractTypeArgTextsFromTypeNode(ast.GetSourceFileOfNode(expr), ae.Type); len(args) > 0 {
					return args
				}
			}
			expr = ae.Expression
			continue
		case ast.KindTypeAssertionExpression:
			ta := expr.AsTypeAssertion()
			if !ast.IsConstTypeReference(ta.Type) {
				if args := lspExtractTypeArgTextsFromTypeNode(ast.GetSourceFileOfNode(expr), ta.Type); len(args) > 0 {
					return args
				}
			}
			expr = ta.Expression
			continue
		}
		break
	}
	if expr == nil {
		return nil
	}
	sf := ast.GetSourceFileOfNode(expr)
	extractFromInferred := func(e *ast.Node) []string {
		if e == nil || hir == nil {
			return nil
		}
		eSF := ast.GetSourceFileOfNode(e)
		if t := tsfgtypes.RemoveNullishUnion(hir.LspInferExprType(eSF, e)); t != "" && t != "unknown" {
			t = lspDisplayHirType(hir, t)
			for unwrap := 0; unwrap < 8; unwrap++ {
				if strings.HasPrefix(t, "ro:deep:") {
					t = t[8:]
					continue
				}
				if strings.HasPrefix(t, "ro:") {
					t = t[3:]
					continue
				}
				if gName, gargs, ok := lspParseNamedGeneric(t); ok && len(gargs) == 1 &&
					(gName == "Readonly" || gName == "DeepReadonly" || gName == "Partial" || gName == "Required" || gName == "NonNullable") {
					t = strings.TrimSpace(gargs[0])
					continue
				}
				break
			}
			if _, gargs, ok := lspParseNamedGeneric(t); ok && len(gargs) > 0 {
				out := make([]string, len(gargs))
				for i, ga := range gargs {
					out[i] = lspDisplayHirType(hir, strings.TrimSpace(ga))
				}
				return out
			}
		}
		return nil
	}
	switch expr.Kind {
	case ast.KindNewExpression:
		ne := expr.AsNewExpression()
		if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) > 0 {
			out := make([]string, len(ne.TypeArguments.Nodes))
			for i, ta := range ne.TypeArguments.Nodes {
				out[i] = schema.TrimmedNodeText(sf, ta)
			}
			return out
		}
		// Infer fixed-width scalar type arguments for unannotated `new Box(5 as i8)` / `new Wrap([1 as i8])`!
		if sym := resolveCanonicalSymbol(check, ne.Expression); sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindClassDeclaration {
			cd := sym.ValueDeclaration.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				declSF := ast.GetSourceFileOfNode(sym.ValueDeclaration)
				tpNames := make([]string, len(cd.TypeParameters.Nodes))
				tpSet := map[string]bool{}
				for i, tp := range cd.TypeParameters.Nodes {
					if tp.Name() != nil {
						tpNames[i] = tp.Name().Text()
						tpSet[tpNames[i]] = true
					}
				}
				matched := map[string]string{}
				if ne.Arguments != nil {
					ctorParams, ctorSF := lspFindCtorParams(check, cd, 0)
					if ctorSF == nil {
						ctorSF = declSF
					}
					for i, arg := range ne.Arguments.Nodes {
						if i >= len(ctorParams) {
							break
						}
						pd := ctorParams[i].AsParameterDeclaration()
						if pd.Type == nil {
							continue
						}
						at := hir.LspInferExprType(sf, arg)
						if at == "" || at == "unknown" {
							at = lspInferArgTypeText(hir, check, sf, arg)
						}
						if at != "" && at != "unknown" {
							lspMatchTypePattern(schema.TrimmedNodeText(ctorSF, pd.Type), at, tpSet, matched)
						}
					}
				}
				inferred := make([]string, len(cd.TypeParameters.Nodes))
				subst := map[string]string{}
				anySet := false
				for i, tp := range cd.TypeParameters.Nodes {
					if v := matched[tpNames[i]]; v != "" {
						inferred[i] = lspDisplayHirType(hir, v)
						subst[tpNames[i]] = inferred[i]
						anySet = true
					} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil && declSF != nil {
						inferred[i] = lspSubstituteTypeText(schema.TrimmedNodeText(declSF, def), subst)
						subst[tpNames[i]] = inferred[i]
						anySet = true
					}
				}
				if anySet {
					return inferred
				}
			}
		}
	case ast.KindIdentifier:
		if sym := resolveCanonicalSymbol(check, expr); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if decl != nil {
				declSF := ast.GetSourceFileOfNode(decl)
				var tn *ast.Node
				var init *ast.Node
				switch decl.Kind {
				case ast.KindParameter:
					tn = decl.AsParameterDeclaration().Type
					init = decl.AsParameterDeclaration().Initializer
				case ast.KindVariableDeclaration:
					tn = decl.AsVariableDeclaration().Type
					init = decl.AsVariableDeclaration().Initializer
				case ast.KindPropertyDeclaration:
					tn = decl.AsPropertyDeclaration().Type
					init = decl.AsPropertyDeclaration().Initializer
				case ast.KindPropertySignature:
					tn = decl.AsPropertySignatureDeclaration().Type
				case ast.KindPropertyAssignment:
					init = decl.AsPropertyAssignment().Initializer
				case ast.KindShorthandPropertyAssignment:
					if valSym := lspResolveShorthandValueSym(check, decl); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != decl {
							vSF := ast.GetSourceFileOfNode(vDecl)
							switch vDecl.Kind {
							case ast.KindVariableDeclaration:
								tn = vDecl.AsVariableDeclaration().Type
								init = vDecl.AsVariableDeclaration().Initializer
								declSF = vSF
							case ast.KindParameter:
								tn = vDecl.AsParameterDeclaration().Type
								init = vDecl.AsParameterDeclaration().Initializer
								declSF = vSF
							}
						}
					}
				case ast.KindGetAccessor:
					ga := decl.AsGetAccessorDeclaration()
					tn = ga.Type
					if tn == nil && ga.Body != nil {
						if rt := tsfgtypes.RemoveNullishUnion(hir.LspInferBodyReturn(declSF, decl)); rt != "" && rt != "unknown" {
							if _, gargs, ok := lspParseNamedGeneric(lspDisplayHirType(hir, rt)); ok && len(gargs) > 0 {
								out := make([]string, len(gargs))
								for i, ga := range gargs {
									out[i] = lspDisplayHirType(hir, ga)
								}
								return out
							}
						}
					}
				}
				if args := lspExtractTypeArgTextsFromTypeNode(declSF, tn); len(args) > 0 {
					return args
				}
				if init != nil {
					if args := lspExtractTypeArgTextsFromExpr(hir, check, init); len(args) > 0 {
						return args
					}
				}
			}
		}
		return extractFromInferred(expr)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return extractFromInferred(expr)
	case ast.KindCallExpression:
		ce := expr.AsCallExpression()
		if sym := resolveCanonicalSymbol(check, ce.Expression); sym != nil && sym.ValueDeclaration != nil {
			decl := sym.ValueDeclaration
			declSF := ast.GetSourceFileOfNode(decl)
			var retNode *ast.Node
			if decl.Kind == ast.KindFunctionDeclaration {
				retNode = decl.AsFunctionDeclaration().Type
			} else if decl.Kind == ast.KindMethodDeclaration {
				retNode = decl.AsMethodDeclaration().Type
			}
			if args := lspExtractTypeArgTextsFromTypeNode(declSF, retNode); len(args) > 0 {
				// Only return raw retNode args if they don't contain unsubstituted type parameter names
				allConcrete := true
				tpSet := map[string]bool{}
				if decl.Kind == ast.KindFunctionDeclaration && decl.AsFunctionDeclaration().TypeParameters != nil {
					for _, tp := range decl.AsFunctionDeclaration().TypeParameters.Nodes {
						if tp.Name() != nil {
							tpSet[tp.Name().Text()] = true
						}
					}
				} else if decl.Kind == ast.KindMethodDeclaration && decl.AsMethodDeclaration().TypeParameters != nil {
					for _, tp := range decl.AsMethodDeclaration().TypeParameters.Nodes {
						if tp.Name() != nil {
							tpSet[tp.Name().Text()] = true
						}
					}
				}
				for _, tp := range lspTypeParamsOfOwner(decl) {
					if tp.Name() != nil {
						tpSet[tp.Name().Text()] = true
					}
				}
				for _, a := range args {
					if tpSet[strings.TrimSpace(a)] {
						allConcrete = false
						break
					}
				}
				if allConcrete {
					return args
				}
			}
		}
		return extractFromInferred(expr)
	}
	return nil
}

func lspSubstituteTypeText(typeStr string, subst map[string]string) string {
	if len(subst) == 0 || typeStr == "" {
		return typeStr
	}
	type subFrame struct {
		delim          byte
		condDepth      int
		inTemplateExpr bool
	}
	stack := []subFrame{{delim: 0}}
	top := func() *subFrame { return &stack[len(stack)-1] }
	var b strings.Builder
	i := 0
	scanTemplateChunk := func() {
		for i < len(typeStr) {
			ch := typeStr[i]
			if ch == '\\' && i+1 < len(typeStr) {
				b.WriteByte(typeStr[i])
				b.WriteByte(typeStr[i+1])
				i += 2
				continue
			}
			if ch == '`' {
				b.WriteByte(ch)
				i++
				return
			}
			if ch == '$' && i+1 < len(typeStr) && typeStr[i+1] == '{' {
				b.WriteString("${")
				i += 2
				stack = append(stack, subFrame{delim: '{', inTemplateExpr: true})
				return
			}
			b.WriteByte(ch)
			i++
		}
	}
	for i < len(typeStr) {
		ch := typeStr[i]
		// Skip single/double-quoted string literal types verbatim (`"T"`, `'T'`).
		if ch == '"' || ch == '\'' {
			quote := ch
			b.WriteByte(ch)
			i++
			for i < len(typeStr) {
				c2 := typeStr[i]
				b.WriteByte(c2)
				i++
				if c2 == '\\' && i < len(typeStr) {
					b.WriteByte(typeStr[i])
					i++
					continue
				}
				if c2 == quote {
					break
				}
			}
			continue
		}
		// Skip template literal text verbatim while still substituting inside `${...}` interpolations.
		if ch == '`' {
			b.WriteByte(ch)
			i++
			scanTemplateChunk()
			continue
		}
		if tsfgtypes.IsIdentChar(ch) {
			start := i
			for i < len(typeStr) && tsfgtypes.IsIdentChar(typeStr[i]) {
				i++
			}
			tok := typeStr[start:i]
			// Do not substitute property-access suffixes (`.T`), parameter labels (`(T: i8)`),
			// object/interface property keys (`{ x: i8 }`, `{ readonly x?: i8 }`), or named tuple labels (`[T: i8]`),
			// while STILL substituting conditional true-branch types (`T extends i8 ? T : f32`)!
			prevIdx := start - 1
			for prevIdx >= 0 && (typeStr[prevIdx] == ' ' || typeStr[prevIdx] == '\t') {
				prevIdx--
			}
			isAfterDot := prevIdx >= 0 && typeStr[prevIdx] == '.'
			nextIdx := i
			for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
				nextIdx++
			}
			if nextIdx < len(typeStr) && typeStr[nextIdx] == '?' {
				nextIdx++
				for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
					nextIdx++
				}
			}
			cur := top()
			isLabelBeforeColon := nextIdx < len(typeStr) && typeStr[nextIdx] == ':' &&
				cur.condDepth == 0 && (cur.delim == '(' || cur.delim == '{' || cur.delim == '[')
			if !isAfterDot && !isLabelBeforeColon {
				if rep, ok := subst[tok]; ok {
					b.WriteString(rep)
					continue
				}
			}
			b.WriteString(tok)
			continue
		}
		switch ch {
		case '(', '{', '[', '<':
			stack = append(stack, subFrame{delim: ch})
			b.WriteByte(ch)
			i++
		case ')', ']', '}':
			b.WriteByte(ch)
			i++
			wasTemplate := false
			if len(stack) > 1 {
				fr := stack[len(stack)-1]
				if (ch == ')' && fr.delim == '(') || (ch == ']' && fr.delim == '[') || (ch == '}' && fr.delim == '{') {
					wasTemplate = fr.inTemplateExpr
					stack = stack[:len(stack)-1]
				}
			}
			if wasTemplate {
				scanTemplateChunk()
			}
		case '>':
			b.WriteByte(ch)
			isArrow := i > 0 && (typeStr[i-1] == '=' || typeStr[i-1] == '-')
			i++
			if !isArrow && len(stack) > 1 && stack[len(stack)-1].delim == '<' {
				stack = stack[:len(stack)-1]
			}
		case '?':
			b.WriteByte(ch)
			nextIdx := i + 1
			for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
				nextIdx++
			}
			isOptionalMarker := nextIdx >= len(typeStr) ||
				typeStr[nextIdx] == ':' || typeStr[nextIdx] == ')' || typeStr[nextIdx] == ']' ||
				typeStr[nextIdx] == ',' || typeStr[nextIdx] == ';'
			if !isOptionalMarker {
				top().condDepth++
			}
			i++
		case ':':
			b.WriteByte(ch)
			if top().condDepth > 0 {
				top().condDepth--
			}
			i++
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

func lspExtractTypeArgTextsFromTypeNode(sf *ast.SourceFile, tn *ast.Node) []string {
	if tn == nil || sf == nil {
		return nil
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	if tn.Kind == ast.KindUnionType {
		var nonNull []*ast.Node
		for _, m := range tn.AsUnionTypeNode().Types.Nodes {
			if m.Kind == ast.KindUndefinedKeyword || m.Kind == ast.KindNullKeyword ||
				(m.Kind == ast.KindLiteralType && m.AsLiteralTypeNode().Literal != nil && m.AsLiteralTypeNode().Literal.Kind == ast.KindNullKeyword) {
				continue
			}
			nonNull = append(nonNull, m)
		}
		if len(nonNull) == 1 {
			return lspExtractTypeArgTextsFromTypeNode(sf, nonNull[0])
		}
		return nil
	}
	if tn.Kind == ast.KindTypeReference {
		if tr := tn.AsTypeReferenceNode(); tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) > 0 {
			refName := schema.EntityNameText(tr.TypeName)
			if (refName == "Readonly" || refName == "Partial" || refName == "Required" || refName == "NonNullable" || refName == "Read" || refName == "Write") && len(tr.TypeArguments.Nodes) == 1 {
				return lspExtractTypeArgTextsFromTypeNode(sf, tr.TypeArguments.Nodes[0])
			}
			out := make([]string, len(tr.TypeArguments.Nodes))
			for i, ta := range tr.TypeArguments.Nodes {
				out[i] = schema.TrimmedNodeText(sf, ta)
			}
			return out
		}
	}
	return nil
}

func lspOwnerDeclOfMember(decl *ast.Node) *ast.Node {
	for cur := decl; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindInterfaceDeclaration || cur.Kind == ast.KindTypeAliasDeclaration {
			return cur
		}
	}
	return nil
}

func lspTypeParamsOfDecl(decl *ast.Node) []*ast.Node {
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindClassDeclaration:
		if cd := decl.AsClassDeclaration(); cd.TypeParameters != nil {
			return cd.TypeParameters.Nodes
		}
	case ast.KindInterfaceDeclaration:
		if id := decl.AsInterfaceDeclaration(); id.TypeParameters != nil {
			return id.TypeParameters.Nodes
		}
	case ast.KindFunctionDeclaration:
		if fd := decl.AsFunctionDeclaration(); fd.TypeParameters != nil {
			return fd.TypeParameters.Nodes
		}
	case ast.KindMethodDeclaration:
		if md := decl.AsMethodDeclaration(); md.TypeParameters != nil {
			return md.TypeParameters.Nodes
		}
	case ast.KindMethodSignature:
		if ms := decl.AsMethodSignatureDeclaration(); ms.TypeParameters != nil {
			return ms.TypeParameters.Nodes
		}
	case ast.KindArrowFunction:
		if af := decl.AsArrowFunction(); af.TypeParameters != nil {
			return af.TypeParameters.Nodes
		}
	case ast.KindFunctionExpression:
		if fe := decl.AsFunctionExpression(); fe.TypeParameters != nil {
			return fe.TypeParameters.Nodes
		}
	case ast.KindTypeAliasDeclaration:
		if ad := decl.AsTypeAliasDeclaration(); ad.TypeParameters != nil {
			return ad.TypeParameters.Nodes
		}
	case ast.KindCallSignature:
		if cs := decl.AsCallSignatureDeclaration(); cs.TypeParameters != nil {
			return cs.TypeParameters.Nodes
		}
	case ast.KindConstructSignature:
		if cs := decl.AsConstructSignatureDeclaration(); cs.TypeParameters != nil {
			return cs.TypeParameters.Nodes
		}
	case ast.KindConstructorType:
		if ct := decl.AsConstructorTypeNode(); ct.TypeParameters != nil {
			return ct.TypeParameters.Nodes
		}
	case ast.KindFunctionType:
		if ft := decl.AsFunctionTypeNode(); ft.TypeParameters != nil {
			return ft.TypeParameters.Nodes
		}
	}
	return nil
}

func lspHeritageClausesOfDecl(decl *ast.Node) *ast.NodeList {
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindClassDeclaration:
		return decl.AsClassDeclaration().HeritageClauses
	case ast.KindInterfaceDeclaration:
		return decl.AsInterfaceDeclaration().HeritageClauses
	}
	return nil
}

func lspBindTypeParams(tps []*ast.Node, argTexts []string, declSF *ast.SourceFile, outerSubst map[string]string) map[string]string {
	subst := map[string]string{}
	for i, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		if i < len(argTexts) && argTexts[i] != "" {
			val := argTexts[i]
			if len(outerSubst) > 0 {
				val = lspSubstituteTypeText(val, outerSubst)
			}
			subst[tp.Name().Text()] = val
		} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil && declSF != nil {
			rawDef := schema.TrimmedNodeText(declSF, def)
			if len(outerSubst) > 0 {
				rawDef = lspSubstituteTypeText(rawDef, outerSubst)
			}
			subst[tp.Name().Text()] = lspSubstituteTypeText(rawDef, subst)
		}
	}
	return subst
}

func lspWalkHeritageToOwner(check *checker.Checker, curDecl, ownerDecl *ast.Node, curSubst map[string]string, depth int) (map[string]string, bool) {
	if curDecl == nil || ownerDecl == nil || depth > 8 {
		return nil, false
	}
	if curDecl == ownerDecl {
		return curSubst, true
	}
	hcs := lspHeritageClausesOfDecl(curDecl)
	if hcs == nil {
		return nil, false
	}
	curSF := ast.GetSourceFileOfNode(curDecl)
	for _, hcNode := range hcs.Nodes {
		hc := hcNode.AsHeritageClause()
		if hc.Types == nil {
			continue
		}
		for _, tNode := range hc.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			sym := resolveCanonicalSymbol(check, ewt.Expression)
			if sym == nil {
				continue
			}
			baseDecl := sym.ValueDeclaration
			if baseDecl == nil && len(sym.Declarations) > 0 {
				baseDecl = sym.Declarations[0]
			}
			if baseDecl == nil {
				continue
			}
			var argTexts []string
			if ewt.TypeArguments != nil && curSF != nil {
				for _, ta := range ewt.TypeArguments.Nodes {
					argTexts = append(argTexts, schema.TrimmedNodeText(curSF, ta))
				}
			}
			baseSubst := lspBindTypeParams(lspTypeParamsOfDecl(baseDecl), argTexts, ast.GetSourceFileOfNode(baseDecl), curSubst)
			if found, ok := lspWalkHeritageToOwner(check, baseDecl, ownerDecl, baseSubst, depth+1); ok {
				return found, true
			}
		}
	}
	return nil, false
}

func lspResolveOwnerTypeSubst(hir *tsfghir.Compiler, check *checker.Checker, recvNode *ast.Node, decl *ast.Node) map[string]string {
	ownerDecl := lspOwnerDeclOfMember(decl)
	ownerTPs := lspTypeParamsOfDecl(ownerDecl)
	if len(ownerTPs) == 0 || recvNode == nil {
		return nil
	}
	var recvDecl *ast.Node
	var recvT *checker.Type
	if rt := check.GetTypeAtLocation(recvNode); rt != nil {
		recvT = check.GetNonNullableType(rt)
		for unwrapDepth := 0; unwrapDepth < 8 && recvT != nil; unwrapDepth++ {
			if alias := recvT.Alias(); alias != nil && alias.Symbol() != nil {
				aname := alias.Symbol().Name
				if (aname == "Readonly" || aname == "Partial" || aname == "Required" || aname == "NonNullable") && len(alias.TypeArguments()) == 1 && alias.TypeArguments()[0] != nil {
					recvT = check.GetNonNullableType(alias.TypeArguments()[0])
					continue
				}
			}
			break
		}
		if recvT != nil {
			if sym := recvT.Symbol(); sym != nil {
				recvDecl = sym.ValueDeclaration
				if recvDecl == nil && len(sym.Declarations) > 0 {
					recvDecl = sym.Declarations[0]
				}
			}
		}
	}
	argTexts := lspExtractTypeArgTextsFromExpr(hir, check, recvNode)
	if recvDecl != nil && recvDecl != ownerDecl {
		recvTPs := lspTypeParamsOfDecl(recvDecl)
		if len(argTexts) == 0 && recvT != nil {
			if tArgs := check.TSFGTypeArguments(recvT); len(tArgs) > 0 {
				for _, ta := range tArgs {
					argTexts = append(argTexts, lspFormatType(check, ta))
				}
			}
		}
		recvSubst := lspBindTypeParams(recvTPs, argTexts, ast.GetSourceFileOfNode(recvDecl), nil)
		if found, ok := lspWalkHeritageToOwner(check, recvDecl, ownerDecl, recvSubst, 0); ok {
			return found
		}
	}
	if len(argTexts) > 0 {
		return lspBindTypeParams(ownerTPs, argTexts, ast.GetSourceFileOfNode(ownerDecl), nil)
	}
	if recvT != nil {
		tArgs := check.TSFGTypeArguments(recvT)
		if len(tArgs) == 0 && recvT.Alias() != nil {
			tArgs = recvT.Alias().TypeArguments()
		}
		if len(tArgs) > 0 {
			subst := map[string]string{}
			for i, tp := range ownerTPs {
				if i < len(tArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = lspFormatType(check, tArgs[i])
				}
			}
			return subst
		}
	}
	return nil
}

func lspTextMentionsAnyTP(text string, tps []*ast.Node) bool {
	if text == "" || len(tps) == 0 {
		return false
	}
	tpSet := map[string]bool{}
	for _, tp := range tps {
		if tp != nil && tp.Name() != nil {
			tpSet[tp.Name().Text()] = true
		}
	}
	isIdStart := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
	}
	isIdPart := func(b byte) bool {
		return isIdStart(b) || (b >= '0' && b <= '9')
	}
	for i := 0; i < len(text); {
		if isIdStart(text[i]) {
			j := i + 1
			for j < len(text) && isIdPart(text[j]) {
				j++
			}
			if tpSet[text[i:j]] {
				return true
			}
			i = j
			continue
		}
		i++
	}
	return false
}

func lspFormatMemberTypeWithReceiver(hir *tsfghir.Compiler, check *checker.Checker, recvNode *ast.Node, decl *ast.Node, fallback *checker.Type) string {
	raw := lspFormatDeclOrCheckerType(hir, check, decl, fallback)
	tps := lspTypeParamsOfOwner(decl)
	if len(tps) == 0 || recvNode == nil {
		return raw
	}
	unwrappedRecv := recvNode
	for unwrappedRecv != nil && unwrappedRecv.Kind == ast.KindParenthesizedExpression {
		unwrappedRecv = unwrappedRecv.AsParenthesizedExpression().Expression
	}
	if unwrappedRecv != nil && (unwrappedRecv.Kind == ast.KindThisKeyword || unwrappedRecv.Kind == ast.KindSuperKeyword) {
		ownerDecl := lspOwnerDeclOfMember(decl)
		var enclosingCls *ast.Node
		for cur := unwrappedRecv.Parent; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindClassDeclaration {
				enclosingCls = cur
				break
			}
		}
		if enclosingCls == nil || ownerDecl == nil || enclosingCls == ownerDecl {
			return raw
		}
		encSubst := map[string]string{}
		for _, tp := range lspTypeParamsOfDecl(enclosingCls) {
			if tp != nil && tp.Name() != nil {
				encSubst[tp.Name().Text()] = tp.Name().Text()
			}
		}
		if found, ok := lspWalkHeritageToOwner(check, enclosingCls, ownerDecl, encSubst, 0); ok && len(found) > 0 {
			return lspSubstituteTypeText(raw, found)
		}
		return raw
	}
	if subst := lspResolveOwnerTypeSubst(hir, check, recvNode, decl); len(subst) > 0 {
		return lspSubstituteTypeText(raw, subst)
	}
	if raw != "" && !lspTextMentionsAnyTP(raw, tps) {
		return raw
	}
	if fallback != nil {
		return lspFormatType(check, fallback)
	}
	return raw
}
