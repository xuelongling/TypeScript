// SPDX-License-Identifier: Apache-2.0
// HIR-to-display type formatting and argument/initializer display type inference.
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

func lspFormatLiteralTagList(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tags))
	for _, tg := range tags {
		switch {
		case strings.HasPrefix(tg, "s:"):
			parts = append(parts, fmt.Sprintf("%q", tg[2:]))
		case strings.HasPrefix(tg, "b:"):
			parts = append(parts, tg[2:])
		case strings.HasPrefix(tg, "n:"):
			parts = append(parts, tg[2:])
		case strings.HasPrefix(tg, "en:"):
			parts = append(parts, tg[3:])
		}
	}
	return strings.Join(parts, " | ")
}

func lspDisplayHirType(hir *tsfghir.Compiler, s string) string {
	budget := 2048
	return lspDisplayHirTypeDepth(hir, s, 0, map[string]bool{}, &budget)
}

func lspDisplayHirTypeDepth(hir *tsfghir.Compiler, s string, depth int, active map[string]bool, budget *int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if depth > 6 || *budget <= 0 {
		if strings.HasPrefix(s, "struct_lit:") {
			return "{...}"
		}
		if strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:") {
			if lastColon := strings.LastIndexByte(s, ':'); lastColon >= 0 && lastColon+1 < len(s) {
				return s[lastColon+1:]
			}
		}
		return s
	}
	*budget -= len(s)
	if uParts := tsfgtypes.SplitTopLevel(s, '|'); len(uParts) > 1 {
		seen := map[string]bool{}
		out := make([]string, 0, len(uParts))
		for _, p := range uParts {
			fp := lspDisplayHirTypeDepth(hir, p, depth+1, active, budget)
			if fp != "" {
				if _, _, isFn := tsfgtypes.ParseFnSigType(strings.TrimSpace(p)); isFn {
					fp = "(" + fp + ")"
				}
				if !seen[fp] {
					seen[fp] = true
					out = append(out, fp)
				}
			}
		}
		return strings.Join(out, " | ")
	}
	if strings.HasPrefix(s, "ro:deep:") {
		rest := s[8:]
		if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
			return "readonly " + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget)
		}
		return "DeepReadonly<" + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget) + ">"
	}
	if strings.HasPrefix(s, "ro:") {
		rest := s[3:]
		if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
			return "readonly " + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget)
		}
		return "Readonly<" + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget) + ">"
	}
	if strings.HasPrefix(s, "lsp_gen:") && hir != nil {
		if td := hir.TypeByID(s); td != nil && td.Name != "" {
			if gName, gArgs, ok := lspParseNamedGeneric(td.Name); ok && len(gArgs) > 0 {
				out := make([]string, len(gArgs))
				for i, a := range gArgs {
					out[i] = lspDisplayHirTypeDepth(hir, a, depth+1, active, budget)
				}
				return gName + "<" + strings.Join(out, ", ") + ">"
			}
			return td.Name
		}
	}
	if strings.HasPrefix(s, "struct_lit:") && hir != nil {
		if active[s] || depth >= 4 || *budget <= 0 {
			return "{...}"
		}
		if td := hir.TypeByID(s); td != nil {
			active[s] = true
			defer delete(active, s)
			var parts []string
			for _, f := range td.Fields {
				ro := ""
				if f.Readonly {
					ro = "readonly "
				}
				opt := ""
				if f.Optional {
					opt = "?"
				}
				parts = append(parts, fmt.Sprintf("%s%s%s: %s", ro, f.Name, opt, lspDisplayHirTypeDepth(hir, f.Type, depth+1, active, budget)))
			}
			hasGetter := map[string]bool{}
			hasSetter := map[string]bool{}
			for _, m := range td.Methods {
				if m.Kind == "getter" {
					hasGetter[m.Name] = true
				} else if m.Kind == "setter" {
					hasSetter[m.Name] = true
				}
			}
			for _, m := range td.Methods {
				switch m.Kind {
				case "getter":
					if hasSetter[m.Name] {
						parts = append(parts, fmt.Sprintf("%s: %s", m.Name, lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
					} else {
						parts = append(parts, fmt.Sprintf("readonly %s: %s", m.Name, lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
					}
				case "setter":
					if !hasGetter[m.Name] {
						pt := "unknown"
						if len(m.ParamTypes) > 0 {
							pt = lspDisplayHirTypeDepth(hir, m.ParamTypes[0], depth+1, active, budget)
						}
						parts = append(parts, fmt.Sprintf("set %s(arg0: %s)", m.Name, pt))
					}
				case "call_sig":
					pStrs := make([]string, len(m.ParamTypes))
					for i, pt := range m.ParamTypes {
						pStrs[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, pt, depth+1, active, budget))
					}
					parts = append(parts, fmt.Sprintf("(%s): %s", strings.Join(pStrs, ", "), lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
				case "method":
					pStrs := make([]string, len(m.ParamTypes))
					for i, pt := range m.ParamTypes {
						pStrs[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, pt, depth+1, active, budget))
					}
					opt := ""
					if m.Optional {
						opt = "?"
					}
					parts = append(parts, fmt.Sprintf("%s%s(%s): %s", m.Name, opt, strings.Join(pStrs, ", "), lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
				}
			}
			if len(parts) == 0 {
				return "{}"
			}
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "{}"
		}
		parts := tsfgtypes.SplitTopLevel(inner, ';')
		var formatted []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if colon := tsfgtypes.FindTopLevelColon(p); colon > 0 {
				k := strings.TrimSpace(p[:colon])
				v := lspDisplayHirTypeDepth(hir, strings.TrimSpace(p[colon+1:]), depth+1, active, budget)
				formatted = append(formatted, k+": "+v)
			} else {
				formatted = append(formatted, lspDisplayHirTypeDepth(hir, p, depth+1, active, budget))
			}
		}
		if len(formatted) > 0 {
			return "{ " + strings.Join(formatted, "; ") + " }"
		}
	}
	if ps, rt, ok := tsfgtypes.ParseFnSigType(s); ok {
		dParams := make([]string, len(ps))
		for i, p := range ps {
			dParams[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, p, depth+1, active, budget))
		}
		return fmt.Sprintf("(%s) => %s", strings.Join(dParams, ", "), lspDisplayHirTypeDepth(hir, rt, depth+1, active, budget))
	}
	if elems := tsfgtypes.ParseTupleTypes(s); len(elems) > 0 {
		out := make([]string, len(elems))
		for i, el := range elems {
			out[i] = lspDisplayHirTypeDepth(hir, el, depth+1, active, budget)
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	if hir != nil && (strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:")) {
		if td := hir.TypeByID(s); td != nil {
			if decl := hir.ClassDeclByTypeID(s); decl != nil && decl.Name() != nil {
				baseName := decl.Name().Text()
				if ns := tsfghir.QualifiedDeclPrefix(decl); ns != "" {
					baseName = ns + "." + baseName
				}
				if active[s] {
					return baseName
				}
				active[s] = true
				defer delete(active, s)
				tps := lspTypeParamsOfDecl(decl)
				if len(tps) > 0 {
					subst := hir.ClassTypeSubst(s)
					litSubst := hir.ClassLitSubst(s)
					args := make([]string, 0, len(tps))
					for _, tp := range tps {
						if tp.Name() != nil {
							tpName := tp.Name().Text()
							if litStr := lspFormatLiteralTagList(litSubst[tpName]); litStr != "" {
								args = append(args, litStr)
							} else if v := subst[tpName]; v != "" {
								args = append(args, lspDisplayHirTypeDepth(hir, v, depth+1, active, budget))
							} else {
								args = append(args, tpName)
							}
						}
					}
					if len(args) > 0 {
						return baseName + "<" + strings.Join(args, ", ") + ">"
					}
				}
				return baseName
			}
			if td.Name != "" {
				return td.Name
			}
		}
	}
	if gName, gArgs, ok := lspParseNamedGeneric(s); ok && len(gArgs) > 0 {
		out := make([]string, len(gArgs))
		for i, a := range gArgs {
			out[i] = lspDisplayHirTypeDepth(hir, a, depth+1, active, budget)
		}
		return gName + "<" + strings.Join(out, ", ") + ">"
	}
	if strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:") {
		if lastColon := strings.LastIndexByte(s, ':'); lastColon >= 0 && lastColon+1 < len(s) {
			return s[lastColon+1:]
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '|':
			b.WriteString(" | ")
		case ',':
			b.WriteString(", ")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func lspFormatFuncSig(hir *tsfghir.Compiler, check *checker.Checker, decl *ast.Node) string {
	if decl == nil {
		return ""
	}
	declSF := ast.GetSourceFileOfNode(decl)
	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		fd := decl.AsFunctionDeclaration()
		params = schema.RuntimeParamNodes(fd.Parameters)
		retNode = fd.Type
		bodyNode = fd.Body
	case ast.KindMethodDeclaration:
		md := decl.AsMethodDeclaration()
		params = schema.RuntimeParamNodes(md.Parameters)
		retNode = md.Type
		bodyNode = md.Body
	case ast.KindMethodSignature:
		ms := decl.AsMethodSignatureDeclaration()
		params = schema.RuntimeParamNodes(ms.Parameters)
		retNode = ms.Type
	case ast.KindArrowFunction:
		af := decl.AsArrowFunction()
		params = schema.RuntimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	case ast.KindFunctionExpression:
		fe := decl.AsFunctionExpression()
		params = schema.RuntimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	default:
		return ""
	}
	var ps []string
	for _, p := range params {
		pd := p.AsParameterDeclaration()
		pt := ""
		if pd.Type == nil && pd.Initializer != nil {
			pt = lspFormatInitDisplayType(hir, check, declSF, pd.Initializer)
		}
		if pt == "" {
			if pd.Type != nil {
				pt = schema.TrimmedNodeText(declSF, pd.Type)
			} else if t := check.GetTypeAtLocation(p); t != nil {
				pt = lspFormatType(check, t)
			} else {
				pt = "unknown"
			}
		}
		optMark := ""
		if pd.QuestionToken != nil && pd.Initializer == nil {
			optMark = "?"
		}
		ps = append(ps, tsfghir.ParamName(pd)+optMark+": "+pt)
	}
	rt := "void"
	if retNode != nil {
		rt = schema.TrimmedNodeText(declSF, retNode)
	} else {
		inferred := ""
		inferredRaw := ""
		if bodyNode != nil {
			inferredRaw = hir.LspInferBodyReturn(declSF, decl)
			if inferredRaw != "" && !strings.Contains(inferredRaw, "unknown") {
				inferred = lspDisplayHirType(hir, inferredRaw)
			}
		}
		if inferred != "" {
			rt = inferred
		} else if sig := check.GetSignatureFromDeclaration(decl); sig != nil {
			retCT := check.GetReturnTypeOfSignature(sig)
			if inferredRaw != "" && strings.Contains(inferredRaw, "unknown") &&
				(retCT == nil || retCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0) {
				rt = lspDisplayHirType(hir, inferredRaw)
			} else {
				rt = lspFormatType(check, retCT)
			}
		} else if inferredRaw != "" {
			rt = lspDisplayHirType(hir, inferredRaw)
		}
	}
	return fmt.Sprintf("(%s) => %s", strings.Join(ps, ", "), rt)
}

func lspInferArgTypeText(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, arg *ast.Node) string {
	return lspInferArgTypeTextDepth(hir, check, sf, arg, 0)
}

func lspInferConstDisplayType(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, expr *ast.Node, depth int) string {
	if expr == nil || depth > 8 {
		return ""
	}
	for expr.Kind == ast.KindParenthesizedExpression {
		expr = expr.AsParenthesizedExpression().Expression
	}
	switch expr.Kind {
	case ast.KindArrayLiteralExpression:
		al := expr.AsArrayLiteralExpression()
		elems := make([]string, len(al.Elements.Nodes))
		for i, el := range al.Elements.Nodes {
			elems[i] = lspInferConstDisplayType(hir, check, sf, el, depth+1)
		}
		return "readonly [" + strings.Join(elems, ", ") + "]"
	case ast.KindObjectLiteralExpression:
		ol := expr.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return "{}"
		}
		parts := make([]string, 0, len(ol.Properties.Nodes))
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := schema.SafePropNameText(pa.Name()); ok {
					vt := lspInferConstDisplayType(hir, check, sf, pa.Initializer, depth+1)
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, "readonly "+pname+": "+vt)
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := schema.SafePropNameText(sa.Name()); ok {
					vt := ""
					if valSym := lspResolveShorthandValueSym(check, prop); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != prop {
							vt = lspFormatDeclOrCheckerType(hir, check, vDecl, check.GetTypeAtLocation(prop))
						}
					}
					if vt == "" {
						vt = lspInferArgTypeTextDepth(hir, check, sf, sa.Name(), depth+1)
					}
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, "readonly "+pname+": "+vt)
				}
			}
		}
		if len(parts) > 0 {
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	case ast.KindConditionalExpression:
		ce := expr.AsConditionalExpression()
		tt := lspInferConstDisplayType(hir, check, sf, ce.WhenTrue, depth+1)
		et := lspInferConstDisplayType(hir, check, sf, ce.WhenFalse, depth+1)
		if tt != "" && et != "" {
			if tt == et {
				return tt
			}
			return tt + " | " + et
		}
		if tt != "" {
			return tt
		}
		return et
	}
	return lspInferArgTypeTextDepth(hir, check, sf, expr, depth+1)
}

func lspInferArgTypeTextDepth(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, arg *ast.Node, depth int) string {
	if arg == nil || depth > 8 {
		return ""
	}
	for arg.Kind == ast.KindParenthesizedExpression {
		arg = arg.AsParenthesizedExpression().Expression
	}
	if lit := lspInferUntypedLiteralType(sf, arg); lit != "" {
		return lit
	}
	switch arg.Kind {
	case ast.KindNewExpression:
		if nt := lspFormatNewExprType(hir, check, arg); nt != "" {
			return nt
		}
	case ast.KindPrefixUnaryExpression:
		pu := arg.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindExclamationToken {
			return "bool"
		}
		return lspInferArgTypeTextDepth(hir, check, sf, pu.Operand, depth+1)
	case ast.KindPostfixUnaryExpression:
		return lspInferArgTypeTextDepth(hir, check, sf, arg.AsPostfixUnaryExpression().Operand, depth+1)
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
		return "string"
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return "bool"
	case ast.KindBinaryExpression:
		be := arg.AsBinaryExpression()
		op := schema.TokenToOpStr(be.OperatorToken.Kind)
		if op == "<" || op == "<=" || op == ">" || op == ">=" || op == "===" || op == "!==" || op == "instanceof" {
			return "bool"
		}
		if op == "+" {
			lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
			rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
			if lt == "string" || rt == "string" {
				return "string"
			}
			lLit := schema.IsNumericLiteralNode(be.Left)
			rLit := schema.IsNumericLiteralNode(be.Right)
			if res := compat.BinaryNumericResultType("+", lt, rt, lLit, rLit, be.Left, be.Right); res != "" {
				return res
			}
		}
		if op == "&&" || op == "||" {
			lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
			rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
			if lt == "bool" && rt == "bool" {
				return "bool"
			}
			if lt != "" && rt != "" {
				if lt == rt {
					return lt
				}
				return lt + " | " + rt
			}
		}
		lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
		rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
		lLit := schema.IsNumericLiteralNode(be.Left)
		rLit := schema.IsNumericLiteralNode(be.Right)
		if res := compat.BinaryNumericResultType(op, lt, rt, lLit, rLit, be.Left, be.Right); res != "" {
			return res
		}
	case ast.KindAsExpression:
		ae := arg.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return lspInferConstDisplayType(hir, check, sf, ae.Expression, depth+1)
		}
		return schema.TrimmedNodeText(sf, ae.Type)
	case ast.KindTypeAssertionExpression:
		ta := arg.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return lspInferConstDisplayType(hir, check, sf, ta.Expression, depth+1)
		}
		return schema.TrimmedNodeText(sf, ta.Type)
	case ast.KindArrayLiteralExpression:
		al := arg.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) > 0 {
			elems := make([]string, len(al.Elements.Nodes))
			allSame := true
			for i, el := range al.Elements.Nodes {
				elems[i] = lspInferArgTypeTextDepth(hir, check, sf, el, depth+1)
				if i > 0 && elems[i] != elems[0] {
					allSame = false
				}
			}
			if allSame && elems[0] != "" {
				return "Array<" + elems[0] + ">"
			}
			return "[" + strings.Join(elems, ", ") + "]"
		}
	case ast.KindObjectLiteralExpression:
		ol := arg.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return "{}"
		}
		parts := make([]string, 0, len(ol.Properties.Nodes))
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := schema.SafePropNameText(pa.Name()); ok {
					vt := lspInferArgTypeTextDepth(hir, check, sf, pa.Initializer, depth+1)
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, pname+": "+vt)
				} else {
					parts = nil
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := schema.SafePropNameText(sa.Name()); ok {
					vt := ""
					if valSym := lspResolveShorthandValueSym(check, prop); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != prop {
							vt = lspFormatDeclOrCheckerType(hir, check, vDecl, check.GetTypeAtLocation(prop))
						}
					}
					if vt == "" {
						vt = lspInferArgTypeTextDepth(hir, check, sf, sa.Name(), depth+1)
					}
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, pname+": "+vt)
				} else {
					parts = nil
				}
			default:
				parts = nil
			}
			if parts == nil {
				break
			}
		}
		if len(parts) > 0 {
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	case ast.KindCallExpression:
		ce := arg.AsCallExpression()
		if ce.Expression.Kind == ast.KindIdentifier {
			if conv, ok := prelude.ConversionFuncs[ce.Expression.Text()]; ok && tsfghir.IsOwnedPreludeSymbol(check, ce.Expression) {
				return conv.Target
			}
		}
		if sym := resolveCanonicalSymbol(check, ce.Expression); sym != nil && sym.ValueDeclaration != nil {
			decl := sym.ValueDeclaration
			declSF := ast.GetSourceFileOfNode(decl)
			var tps, params []*ast.Node
			var retNode, bodyNode *ast.Node
			switch decl.Kind {
			case ast.KindFunctionDeclaration:
				fd := decl.AsFunctionDeclaration()
				if fd.TypeParameters != nil {
					tps = fd.TypeParameters.Nodes
				}
				params = schema.RuntimeParamNodes(fd.Parameters)
				retNode = fd.Type
				bodyNode = fd.Body
			case ast.KindMethodDeclaration:
				md := decl.AsMethodDeclaration()
				if md.TypeParameters != nil {
					tps = md.TypeParameters.Nodes
				}
				params = schema.RuntimeParamNodes(md.Parameters)
				retNode = md.Type
				bodyNode = md.Body
			case ast.KindMethodSignature:
				ms := decl.AsMethodSignatureDeclaration()
				if ms.TypeParameters != nil {
					tps = ms.TypeParameters.Nodes
				}
				params = schema.RuntimeParamNodes(ms.Parameters)
				retNode = ms.Type
			}
			subst := map[string]string{}
			// First merge declaring class/interface type parameter substitutions from receiver (walking extends/implements heritage)!
			if ce.Expression.Kind == ast.KindPropertyAccessExpression {
				recvNode := ce.Expression.AsPropertyAccessExpression().Expression
				for k, v := range lspResolveOwnerTypeSubst(hir, check, recvNode, decl) {
					subst[k] = v
				}
			}
			if len(tps) > 0 && declSF != nil {
				tpIdx := map[string]int{}
				tpNames := make([]string, len(tps))
				for i, tp := range tps {
					if tp.Name() != nil {
						tpNames[i] = tp.Name().Text()
						tpIdx[tpNames[i]] = i
					}
				}
				if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) > 0 {
					for i, ta := range ce.TypeArguments.Nodes {
						if i < len(tpNames) && tpNames[i] != "" {
							subst[tpNames[i]] = schema.TrimmedNodeText(sf, ta)
						}
					}
				} else if ce.Arguments != nil {
					tpSet := map[string]bool{}
					for _, nm := range tpNames {
						if nm != "" {
							tpSet[nm] = true
						}
					}
					matched := map[string]string{}
					for i, a := range ce.Arguments.Nodes {
						if i >= len(params) {
							break
						}
						pd := params[i].AsParameterDeclaration()
						if pd.Type != nil {
							at := hir.LspInferExprType(sf, a)
							if at == "" || at == "unknown" {
								at = lspInferArgTypeTextDepth(hir, check, sf, a, depth+1)
							}
							if at != "" && at != "unknown" {
								lspMatchTypePattern(schema.TrimmedNodeText(declSF, pd.Type), at, tpSet, matched)
							}
						}
					}
					for k, v := range matched {
						if subst[k] == "" && v != "" {
							subst[k] = lspDisplayHirType(hir, v)
						}
					}
				}
				for i, tp := range tps {
					if tpNames[i] != "" && subst[tpNames[i]] == "" {
						if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							subst[tpNames[i]] = lspSubstituteTypeText(schema.TrimmedNodeText(declSF, def), subst)
						}
					}
				}
			}
			if retNode != nil && declSF != nil {
				raw := schema.TrimmedNodeText(declSF, retNode)
				if len(subst) > 0 {
					return lspSubstituteTypeText(raw, subst)
				}
				return raw
			}
			if bodyNode != nil && declSF != nil {
				var found string
				var walkRet func(n *ast.Node)
				walkRet = func(n *ast.Node) {
					if n == nil || found != "" {
						return
					}
					if n.Kind == ast.KindArrowFunction || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindFunctionDeclaration {
						return
					}
					if n.Kind == ast.KindReturnStatement && n.AsReturnStatement().Expression != nil {
						if rt := lspInferArgTypeTextDepth(hir, check, declSF, n.AsReturnStatement().Expression, depth+1); rt != "" {
							found = rt
						}
						return
					}
					n.ForEachChild(func(ch *ast.Node) bool {
						walkRet(ch)
						return false
					})
				}
				walkRet(bodyNode)
				if found != "" {
					if len(subst) > 0 {
						return lspSubstituteTypeText(found, subst)
					}
					return found
				}
			}
		}
	case ast.KindConditionalExpression:
		ce := arg.AsConditionalExpression()
		if tt := lspInferArgTypeTextDepth(hir, check, sf, ce.WhenTrue, depth+1); tt != "" {
			return tt
		}
		if et := lspInferArgTypeTextDepth(hir, check, sf, ce.WhenFalse, depth+1); et != "" {
			return et
		}
	case ast.KindIdentifier:
		if sym := resolveCanonicalSymbol(check, arg); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if s := lspFormatDeclOrCheckerType(hir, check, decl, check.GetTypeAtLocation(arg)); s != "" {
				return s
			}
		}
	case ast.KindPropertyAccessExpression:
		pa := arg.AsPropertyAccessExpression()
		if sym := resolveCanonicalSymbol(check, pa.Name()); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if s := lspFormatMemberTypeWithReceiver(hir, check, pa.Expression, decl, check.GetTypeAtLocation(arg)); s != "" {
				return s
			}
		}
	}
	if t := check.GetTypeAtLocation(arg); t != nil {
		return lspFormatType(check, t)
	}
	return ""
}

func lspFormatNewExprType(hir *tsfghir.Compiler, check *checker.Checker, init *ast.Node) string {
	if init == nil {
		return ""
	}
	for init.Kind == ast.KindParenthesizedExpression {
		init = init.AsParenthesizedExpression().Expression
	}
	if init.Kind != ast.KindNewExpression {
		return ""
	}
	ne := init.AsNewExpression()
	args := lspExtractTypeArgTextsFromExpr(hir, check, init)
	if len(args) == 0 {
		return ""
	}
	sf := ast.GetSourceFileOfNode(init)
	clsName := schema.TrimmedNodeText(sf, ne.Expression)
	if clsName == "" {
		return ""
	}
	return clsName + "<" + strings.Join(args, ", ") + ">"
}

func lspFormatInitDisplayType(hir *tsfghir.Compiler, check *checker.Checker, declSF *ast.SourceFile, init *ast.Node) string {
	if init == nil {
		return ""
	}
	unwrapped := init
	for unwrapped.Kind == ast.KindParenthesizedExpression {
		unwrapped = unwrapped.AsParenthesizedExpression().Expression
	}
	if unwrapped.Kind == ast.KindArrowFunction || unwrapped.Kind == ast.KindFunctionExpression {
		if s := lspFormatFuncSig(hir, check, unwrapped); s != "" {
			return s
		}
	}
	if lit := lspInferUntypedLiteralType(declSF, init); lit != "" {
		return lit
	}
	if nt := lspFormatNewExprType(hir, check, init); nt != "" {
		return nt
	}
	if check != nil {
		if ct := check.GetTypeAtLocation(init); ct != nil {
			if _, extras, ok := check.TSFGExtractBrandComponents(ct); ok && len(extras) > 0 {
				return lspFormatType(check, ct)
			}
		}
	}
	if hir != nil {
		if ir := hir.LspInferExprType(declSF, init); ir != "" {
			if ir == "unknown" {
				return "unknown"
			}
			return lspDisplayHirType(hir, ir)
		}
	}
	if inferred := lspInferArgTypeText(hir, check, declSF, init); inferred != "" {
		return inferred
	}
	return ""
}
