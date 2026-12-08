// SPDX-License-Identifier: Apache-2.0
// Real AST-based Static-Subset Prohibition & Exact Numeric Range Validator for Go TypeScript 7.0.2.
// Zero regex scanning: string literals and comments never trigger false positives.
package main

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/scanner"
)

func unwrapProhibitedCallee(e *ast.Node) *ast.Node {
	for e != nil {
		switch e.Kind {
		case ast.KindParenthesizedExpression:
			e = e.AsParenthesizedExpression().Expression
		case ast.KindAsExpression:
			e = e.AsAsExpression().Expression
		case ast.KindTypeAssertionExpression:
			e = e.AsTypeAssertion().Expression
		case ast.KindSatisfiesExpression:
			e = e.AsSatisfiesExpression().Expression
		case ast.KindNonNullExpression:
			e = e.AsNonNullExpression().Expression
		case ast.KindBinaryExpression:
			be := e.AsBinaryExpression()
			if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindCommaToken {
				e = be.Right
				continue
			}
			return e
		default:
			return e
		}
	}
	return e
}

func isInsideConditionalExtends(n *ast.Node) bool {
	for cur := n; cur != nil && cur.Parent != nil; cur = cur.Parent {
		if cur.Parent.Kind == ast.KindConditionalType && cur.Parent.AsConditionalTypeNode().ExtendsType == cur {
			// Only exempt type-level rest parameters inside conditional `ExtendsType` when `ExtendsType`
			// actually performs `infer` extraction (e.g. `T extends (...args: string[]) => infer R`),
			// NOT concrete variadic signature checks like `T extends (...args: i32[]) => void`.
			return hasInferTypeNode(cur)
		}
	}
	return false
}

func isValueExprIdentifier(n *ast.Node) bool {
	if n == nil || n.Kind != ast.KindIdentifier || n.Parent == nil {
		return false
	}
	p := n.Parent
	// Reject type-position and declaration/member/import/export names.
	for cur := n; cur != nil && cur.Parent != nil; cur = cur.Parent {
		if ast.IsTypeNode(cur) && cur.Kind != ast.KindTypeQuery {
			return false
		}
	}
	switch p.Kind {
	case ast.KindPropertyAccessExpression:
		return p.AsPropertyAccessExpression().Name() != n
	case ast.KindPropertyAssignment:
		return p.AsPropertyAssignment().Name() != n
	case ast.KindBindingElement:
		be := p.AsBindingElement()
		return be.Name() != n && be.PropertyName != n
	case ast.KindVariableDeclaration, ast.KindParameter, ast.KindFunctionDeclaration,
		ast.KindMethodDeclaration, ast.KindPropertyDeclaration, ast.KindPropertySignature,
		ast.KindMethodSignature, ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindClassDeclaration, ast.KindClassExpression, ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration, ast.KindEnumDeclaration, ast.KindEnumMember,
		ast.KindModuleDeclaration, ast.KindTypeParameter,
		ast.KindImportClause, ast.KindImportSpecifier, ast.KindNamespaceImport,
		ast.KindExportSpecifier, ast.KindLabeledStatement, ast.KindBreakStatement, ast.KindContinueStatement:
		return p.Name() != n
	}
	return true
}

func checkProhibitedMemberAccess(expr *ast.Node, propName string, file *ast.SourceFile, node *ast.Node) (tsfgHirDiagnostic, bool) {
	obj := unwrapProhibitedCallee(expr)
	if obj == nil || obj.Kind != ast.KindIdentifier {
		return tsfgHirDiagnostic{}, false
	}
	switch obj.Text() {
	case "globalThis", "window", "self":
		switch propName {
		case "eval":
			return makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
				fmt.Sprintf("dynamic `%s.eval` is forbidden in tsfg", obj.Text()), file, node, 0), true
		case "Function":
			return makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
				fmt.Sprintf("dynamic `%s.Function` is forbidden in tsfg", obj.Text()), file, node, 0), true
		case "Proxy":
			return makeHirDiag("r01-forbid-proxy", "r01-forbid-proxy", "semantic",
				fmt.Sprintf("`%s.Proxy` is forbidden in tsfg", obj.Text()), file, node, 0), true
		case "Reflect":
			return makeHirDiag("r01-forbid-reflect", "r01-dynamic", "semantic",
				fmt.Sprintf("dynamic `%s.Reflect` is forbidden in tsfg", obj.Text()), file, node, 0), true
		}
	case "Reflect":
		return makeHirDiag("r01-forbid-reflect", "r01-dynamic", "semantic",
			fmt.Sprintf("dynamic `Reflect.%s` is forbidden in tsfg", propName), file, node, 0), true
	case "Proxy":
		return makeHirDiag("r01-forbid-proxy", "r01-forbid-proxy", "semantic",
			fmt.Sprintf("`Proxy.%s` is forbidden in tsfg", propName), file, node, 0), true
	case "Object":
		if propName == "setPrototypeOf" {
			return makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
				"`Object.setPrototypeOf` prototype mutation is forbidden in tsfg", file, node, 0), true
		}
	}
	return tsfgHirDiagnostic{}, false
}

func safePropNameText(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindPrivateIdentifier:
		return node.Text(), true
	case ast.KindComputedPropertyName:
		cpn := node.AsComputedPropertyName()
		if cpn.Expression != nil && (cpn.Expression.Kind == ast.KindStringLiteral || cpn.Expression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
			return cpn.Expression.Text(), false
		}
		return "", false
	default:
		return "", false
	}
}

func trimmedNodeText(sf *ast.SourceFile, node *ast.Node) string {
	if sf == nil || node == nil {
		return ""
	}
	text := sf.Text()
	start := scanner.SkipTrivia(text, node.Pos())
	end := node.End()
	if start < 0 {
		start = 0
	}
	if end > len(text) {
		end = len(text)
	}
	if start >= end {
		return ""
	}
	return strings.TrimSpace(text[start:end])
}

func nodeHirSpan(file *ast.SourceFile, node *ast.Node) tsfgHirSpan {
	if node == nil {
		return tsfgHirSpan{}
	}
	if nodeSF := ast.GetSourceFileOfNode(node); nodeSF != nil && (file == nil || nodeSF != file) {
		file = nodeSF
	}
	if file == nil {
		return tsfgHirSpan{}
	}
	text := file.Text()
	startPos := node.Pos()
	if startPos < 0 {
		startPos = 0
	}
	if startPos > len(text) {
		startPos = len(text)
	}
	startByte := scanner.SkipTrivia(text, startPos)
	endByte := node.End()
	if endByte < startByte {
		endByte = startByte
	}
	if endByte > len(text) {
		endByte = len(text)
	}
	if startByte > endByte {
		startByte = endByte
	}
	pm := file.GetPositionMap()
	startU16 := pm.UTF8ToUTF16(startByte)
	endU16 := pm.UTF8ToUTF16(endByte)
	sl, sc := scanner.GetECMALineAndUTF16CharacterOfPosition(file, startByte)
	el, ec := scanner.GetECMALineAndUTF16CharacterOfPosition(file, endByte)
	return tsfgHirSpan{
		File:      file.FileName(),
		Start:     startU16,
		End:       endU16,
		StartLine: sl,
		StartCol:  int(sc),
		EndLine:   el,
		EndCol:    int(ec),
	}
}

func makeHirDiag(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node, upstreamCode int32) tsfgHirDiagnostic {
	return tsfgHirDiagnostic{
		Code:         code,
		RuleID:       ruleID,
		Phase:        phase,
		Severity:     "error",
		Message:      msg,
		Span:         nodeHirSpan(file, node),
		UpstreamCode: upstreamCode,
	}
}

func isJsFilePath(p string) bool {
	lower := strings.ToLower(p)
	return strings.HasSuffix(lower, ".js") ||
		strings.HasSuffix(lower, ".mjs") ||
		strings.HasSuffix(lower, ".cjs") ||
		strings.HasSuffix(lower, ".jsx")
}

func isDisallowedThisNode(n *ast.Node) bool {
	if n == nil || n.Kind != ast.KindThisKeyword {
		return false
	}
	for cur := n.Parent; cur != nil; cur = cur.Parent {
		if ast.IsTypeNode(cur) {
			return false
		}
		switch cur.Kind {
		case ast.KindArrowFunction:
			continue
		case ast.KindConstructor:
			return false
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			return (cur.Parent != nil && cur.Parent.Kind == ast.KindObjectLiteralExpression) || hasStaticModifier(cur)
		case ast.KindPropertyDeclaration:
			return hasStaticModifier(cur)
		case ast.KindClassStaticBlockDeclaration, ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindSourceFile:
			return true
		}
	}
	return false
}

// validateTsfgProhibitedAST walks the official TypeScript 7.0.2 AST for a user source file
// and rejects architecture-prohibited constructs with exact UTF-16 source spans.
func prohibitedGlobalDiag(name, display string, file *ast.SourceFile, node *ast.Node) (tsfgHirDiagnostic, bool) {
	switch name {
	case "eval":
		return makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
			fmt.Sprintf("dynamic `%s` is forbidden in tsfg", display), file, node, 0), true
	case "Function":
		return makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
			fmt.Sprintf("dynamic `%s` is forbidden in tsfg", display), file, node, 0), true
	case "Proxy":
		return makeHirDiag("r01-forbid-proxy", "r01-forbid-proxy", "semantic",
			fmt.Sprintf("`%s` is forbidden in tsfg", display), file, node, 0), true
	case "Reflect":
		return makeHirDiag("r01-forbid-reflect", "r01-dynamic", "semantic",
			fmt.Sprintf("dynamic `%s` is forbidden in tsfg", display), file, node, 0), true
	case "arguments":
		return makeHirDiag("r01-forbid-arguments", "r01-dynamic", "semantic",
			fmt.Sprintf("dynamic `%s` object is forbidden in tsfg; use explicit typed parameters", display), file, node, 0), true
	}
	return tsfgHirDiagnostic{}, false
}

func validateTsfgProhibitedAST(file *ast.SourceFile) []tsfgHirDiagnostic {
	var diags []tsfgHirDiagnostic
	seenAmbientFuncs := map[string]bool{}
	nsImports := map[string]bool{}
	prohibitedAliases := map[string]string{}
	var collectImports func(n *ast.Node) bool
	collectImports = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindNamespaceImport:
			ni := n.AsNamespaceImport()
			if ni.Name() != nil {
				nsImports[ni.Name().Text()] = true
			}
		case ast.KindImportEqualsDeclaration:
			ie := n.AsImportEqualsDeclaration()
			if ie.Name() != nil && ie.ModuleReference != nil && ie.ModuleReference.Kind == ast.KindExternalModuleReference {
				nsImports[ie.Name().Text()] = true
			}
		case ast.KindImportSpecifier:
			is := n.AsImportSpecifier()
			orig := ""
			if is.PropertyName != nil {
				orig = is.PropertyName.Text()
			} else if is.Name() != nil {
				orig = is.Name().Text()
			}
			local := ""
			if is.Name() != nil {
				local = is.Name().Text()
			}
			if (orig == "eval" || orig == "Function" || orig == "Proxy" || orig == "Reflect") && local != "" {
				prohibitedAliases[local] = orig
			}
		}
		n.ForEachChild(collectImports)
		return false
	}
	file.AsNode().ForEachChild(collectImports)
	parseDiags := file.Diagnostics()
	nodeHasNoParseError := func(n *ast.Node) bool {
		if n == nil || len(parseDiags) == 0 {
			return true
		}
		start := scanner.SkipTrivia(file.Text(), n.Pos())
		endAfterTrivia := scanner.SkipTrivia(file.Text(), n.End())
		for _, d := range parseDiags {
			if d == nil {
				continue
			}
			dStart, dEnd := d.Pos(), d.End()
			if dEnd < dStart {
				dEnd = dStart
			}
			if dStart <= endAfterTrivia && dEnd >= start {
				return false
			}
		}
		return true
	}
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil || len(diags) >= tsfgMaxDiagnostics {
			return false
		}
		switch n.Kind {
		case ast.KindAnyKeyword:
			diags = append(diags, makeHirDiag("r01-forbid-any", "r01-forbid-any", "types",
				"`any` type is forbidden in tsfg; specify a static fixed type", file, n, 0))
		case ast.KindDeleteExpression:
			diags = append(diags, makeHirDiag("r01-forbid-delete", "r01-forbid-delete", "syntax",
				"dynamic property deletion (`delete`) is forbidden in tsfg", file, n, 0))
		case ast.KindIndexSignature:
			diags = append(diags, makeHirDiag("r01-forbid-index-signature", "r01-dynamic", "types",
				"dynamic index signatures (`[key: ...]: T`) are forbidden in tsfg; use Map<K, V> or fixed classes", file, n, 0))
		case ast.KindWithStatement:
			diags = append(diags, makeHirDiag("r01-forbid-with", "r01-forbid-with", "syntax",
				"`with` statement is forbidden in tsfg", file, n, 0))
		case ast.KindForInStatement:
			diags = append(diags, makeHirDiag("r01-forbid-for-in", "r01-dynamic", "semantic",
				"`for..in` dynamic key enumeration is forbidden in tsfg; use `for..of` or indexed loops", file, n, 0))
		case ast.KindThisKeyword:
			if isDisallowedThisNode(n) {
				diags = append(diags, makeHirDiag("r01-unsupported-this", "r01-expressions", "lowering",
					"dynamic 'this' outside an instance class method or arrow function is unsupported in tsfg", file, n, 0))
			}
		case ast.KindGetAccessor, ast.KindSetAccessor:
			if n.Parent != nil && n.Parent.Kind == ast.KindObjectLiteralExpression {
				diags = append(diags, makeHirDiag("r01-unsupported-obj-method", "r01-expressions", "lowering",
					"object literal methods and accessors are not supported in tsfg; declare a class instead", file, n, 0))
			}
		case ast.KindRegularExpressionLiteral:
			diags = append(diags, makeHirDiag("r01-unsupported-expr", "r01-expressions", "lowering",
				"regular expression literals are not supported in tsfg", file, n, 0))
		case ast.KindBigIntLiteral:
			diags = append(diags, makeHirDiag("r01-unsupported-expr", "r01-expressions", "lowering",
				"BigInt literals are not supported in tsfg; use fixed-width i64/u64 scalars", file, n, 0))
		case ast.KindParameter:
			if !isTsfgPreludePath(file.FileName()) && n.AsParameterDeclaration().DotDotDotToken != nil {
				if !isInsideConditionalExtends(n) {
					diags = append(diags, makeHirDiag("r01-unsupported-rest", "r01-parameters", "types",
						"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", file, n, 0))
				}
			}
		case ast.KindVariableDeclarationList:
			if n.Flags&ast.NodeFlagsUsing != 0 {
				diags = append(diags, makeHirDiag("r01-unsupported-using", "r01-statements", "syntax",
					"`using` / `await using` resource disposal declarations are not supported in tsfg; use explicit try/finally cleanup", file, n, 0))
			} else if n.Flags&(ast.NodeFlagsLet|ast.NodeFlagsConst|ast.NodeFlagsUsing) == 0 && !isAmbientNode(n) {
				diags = append(diags, makeHirDiag("r01-forbid-var", "r01-statements", "syntax",
					"`var` declarations are forbidden in tsfg; use block-scoped `let` or `const`", file, n, 0))
			}
		case ast.KindBindingElement:
			if n.AsBindingElement().DotDotDotToken != nil {
				if n.Parent == nil || n.Parent.Kind != ast.KindArrayBindingPattern {
					diags = append(diags, makeHirDiag("r01-unsupported-rest", "r01-destructuring", "lowering",
						"object rest destructuring (...rest) is not supported in tsfg", file, n, 0))
				}
			}
		case ast.KindArrowFunction:
			if af := n.AsArrowFunction(); af.TypeParameters != nil && len(af.TypeParameters.Nodes) > 0 {
				diags = append(diags, makeHirDiag("r01-unsupported-generic-closure", "r01-generics", "lowering",
					"generic arrow functions are unsupported in tsfg because closures require a single concrete monomorphic ABI; hoist to a top-level generic function or class method", file, n, 0))
			}
		case ast.KindFunctionDeclaration:
			fd := n.AsFunctionDeclaration()
			if fd.AsteriskToken != nil {
				diags = append(diags, makeHirDiag("r01-unsupported-generator", "r01-functions", "syntax",
					"generator functions (`function*`) are not supported in tsfg", file, n, 0))
			}
			if fd.Body == nil {
				if !isAmbientNode(n) {
					if nodeHasNoParseError(n) {
						diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
							"function overloads are unsupported in tsfg; use distinct function names or a union parameter type", file, n, 0))
					}
				} else if fd.Name() != nil {
					var scopeParts []string
					for p := n.Parent; p != nil; p = p.Parent {
						if p.Kind == ast.KindModuleDeclaration {
							if mn := p.AsModuleDeclaration().Name(); mn != nil {
								scopeParts = append(scopeParts, mn.Text())
							}
						}
					}
					for i, j := 0, len(scopeParts)-1; i < j; i, j = i+1, j-1 {
						scopeParts[i], scopeParts[j] = scopeParts[j], scopeParts[i]
					}
					ambKey := strings.Join(scopeParts, ".") + "::" + fd.Name().Text()
					if seenAmbientFuncs[ambKey] {
						diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("ambient function overloads for '%s' are unsupported in tsfg; declare a single concrete signature", fd.Name().Text()), file, n, 0))
					}
					seenAmbientFuncs[ambKey] = true
				}
			}
			if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 && n.Parent != nil && n.Parent.Kind != ast.KindSourceFile && n.Parent.Kind != ast.KindModuleBlock {
				diags = append(diags, makeHirDiag("r01-unsupported-generic-closure", "r01-generics", "lowering",
					"nested generic function declarations are unsupported in tsfg because closures require a single concrete monomorphic ABI; hoist to a top-level generic function or class method", file, n, 0))
			}
		case ast.KindClassDeclaration, ast.KindClassExpression:
			if n.Kind == ast.KindClassExpression {
				diags = append(diags, makeHirDiag("r01-unsupported-expr", "r01-expressions", "lowering",
					"class expressions are unsupported in tsfg; declare a top-level class instead", file, n, 0))
			}
			var members []*ast.Node
			if n.Kind == ast.KindClassDeclaration {
				if cd := n.AsClassDeclaration(); cd.Members != nil {
					members = cd.Members.Nodes
				}
			} else if ce := n.AsClassExpression(); ce.Members != nil {
				members = ce.Members.Nodes
			}
			isAmbCls := isAmbientNode(n)
			seenCtors := 0
			seenMethods := map[string]bool{}
			for _, m := range members {
				switch m.Kind {
				case ast.KindConstructor:
					ctor := m.AsConstructorDeclaration()
					seenCtors++
					if (ctor.Body == nil && !isAmbCls && nodeHasNoParseError(m)) || seenCtors > 1 {
						diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
							"constructor overloads are unsupported in tsfg", file, m, 0))
					}
				case ast.KindMethodDeclaration:
					md := m.AsMethodDeclaration()
					if mName, ok := safePropNameText(md.Name()); ok {
						prefix := "inst:"
						if hasStaticModifier(m) {
							prefix = "static:"
						}
						mKey := prefix + mName
						if (md.Body == nil && !isAmbCls && m.ModifierFlags()&ast.ModifierFlagsAbstract == 0 && nodeHasNoParseError(m)) || seenMethods[mKey] {
							diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("method overloads for '%s' are unsupported in tsfg", mName), file, m, 0))
						}
						seenMethods[mKey] = true
					}
				}
			}
		case ast.KindInterfaceDeclaration, ast.KindTypeLiteral:
			var members []*ast.Node
			if n.Kind == ast.KindInterfaceDeclaration {
				if id := n.AsInterfaceDeclaration(); id.Members != nil {
					members = id.Members.Nodes
				}
			} else if tl := n.AsTypeLiteralNode(); tl.Members != nil {
				members = tl.Members.Nodes
			}
			seenMethods := map[string]bool{}
			seenCallSigs := 0
			seenConstructSigs := 0
			for _, m := range members {
				switch m.Kind {
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					if mName, ok := safePropNameText(ms.Name()); ok {
						if seenMethods[mName] {
							diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("overloaded method signature '%s' is unsupported in tsfg", mName), file, m, 0))
						}
						seenMethods[mName] = true
					}
				case ast.KindCallSignature:
					seenCallSigs++
					if seenCallSigs > 1 {
						diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
							"overloaded call signatures are unsupported in tsfg", file, m, 0))
					}
				case ast.KindConstructSignature:
					seenConstructSigs++
					if seenConstructSigs > 1 {
						diags = append(diags, makeHirDiag("r01-unsupported-overload", "r01-functions", "types",
							"overloaded construct signatures are unsupported in tsfg", file, m, 0))
					}
				}
			}
		case ast.KindFunctionExpression:
			fe := n.AsFunctionExpression()
			if fe.AsteriskToken != nil {
				diags = append(diags, makeHirDiag("r01-unsupported-generator", "r01-functions", "syntax",
					"generator function expressions (`function*`) are not supported in tsfg", file, n, 0))
			}
			if fe.TypeParameters != nil && len(fe.TypeParameters.Nodes) > 0 {
				diags = append(diags, makeHirDiag("r01-unsupported-generic-closure", "r01-generics", "lowering",
					"generic function expressions are unsupported in tsfg because closures require a single concrete monomorphic ABI; hoist to a top-level generic function or class method", file, n, 0))
			}
		case ast.KindMethodDeclaration:
			md := n.AsMethodDeclaration()
			if md.AsteriskToken != nil {
				diags = append(diags, makeHirDiag("r01-unsupported-generator", "r01-functions", "syntax",
					"generator methods (`*method()`) are not supported in tsfg", file, n, 0))
			}
			if n.Parent != nil && n.Parent.Kind == ast.KindObjectLiteralExpression {
				if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
					diags = append(diags, makeHirDiag("r01-unsupported-generic-closure", "r01-generics", "lowering",
						"generic object-literal methods are unsupported in tsfg; use a top-level generic function or class method", file, n, 0))
				}
				diags = append(diags, makeHirDiag("r01-unsupported-obj-method", "r01-expressions", "lowering",
					"object literal methods and accessors are not supported in tsfg; declare a class instead", file, n, 0))
			}
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil {
				switch be.OperatorToken.Kind {
				case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
					diags = append(diags, makeHirDiag("r01-forbid-loose-eq", "r01-forbid-loose-eq", "syntax",
						"loose equality (`==`/`!=`) is forbidden in tsfg; use `===`/`!==`", file, be.OperatorToken, 0))
				case ast.KindInKeyword:
					diags = append(diags, makeHirDiag("r01-forbid-in-operator", "r01-dynamic", "syntax",
						"dynamic `in` property check is forbidden in tsfg; use explicit fields or Map.has", file, be.OperatorToken, 0))
				}
			}
		case ast.KindIdentifier:
			if !isAmbientNode(n) && isValueExprIdentifier(n) {
				txt := n.Text()
				origName := txt
				if aliased, isAlias := prohibitedAliases[txt]; isAlias {
					origName = aliased
				}
				if origName == "eval" || origName == "Function" || origName == "Proxy" || origName == "Reflect" || origName == "arguments" {
					// Avoid duplicating errors already emitted directly on CallExpression/NewExpression/PropertyAccessExpression/ElementAccessExpression.
					alreadyHandled := false
					cur := n
					for cur.Parent != nil {
						pk := cur.Parent.Kind
						if pk == ast.KindParenthesizedExpression || pk == ast.KindAsExpression || pk == ast.KindTypeAssertionExpression || pk == ast.KindSatisfiesExpression || pk == ast.KindNonNullExpression {
							cur = cur.Parent
							continue
						}
						break
					}
					if p := cur.Parent; p != nil && origName == txt {
						switch p.Kind {
						case ast.KindCallExpression:
							alreadyHandled = p.AsCallExpression().Expression == cur && (txt == "eval" || txt == "Function")
						case ast.KindNewExpression:
							alreadyHandled = p.AsNewExpression().Expression == cur && (txt == "Proxy" || txt == "Function")
						case ast.KindPropertyAccessExpression:
							alreadyHandled = p.AsPropertyAccessExpression().Expression == cur && (txt == "Proxy" || txt == "Reflect")
						case ast.KindElementAccessExpression:
							ea := p.AsElementAccessExpression()
							if ea.Expression == cur && ea.ArgumentExpression != nil && (ea.ArgumentExpression.Kind == ast.KindStringLiteral || ea.ArgumentExpression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
								alreadyHandled = txt == "Proxy" || txt == "Reflect"
							}
						}
					}
					if !alreadyHandled {
						if d, okD := prohibitedGlobalDiag(origName, txt, file, n); okD {
							diags = append(diags, d)
						}
					}
				}
			}
		case ast.KindCallExpression:
			ce := n.AsCallExpression()
			if ce.Expression != nil {
				callee := unwrapProhibitedCallee(ce.Expression)
				if callee.Kind == ast.KindImportKeyword {
					isJsDyn := false
					if ce.Arguments != nil && len(ce.Arguments.Nodes) > 0 &&
						(ce.Arguments.Nodes[0].Kind == ast.KindStringLiteral || ce.Arguments.Nodes[0].Kind == ast.KindNoSubstitutionTemplateLiteral) {
						spec := ce.Arguments.Nodes[0].Text()
						if isJsFilePath(spec) {
							isJsDyn = true
							diags = append(diags, makeHirDiag("r01-forbid-js-import", "r01-forbid-js-import", "module",
								fmt.Sprintf("JS dynamic import '%s' is forbidden in tsfg", spec), file, ce.Arguments.Nodes[0], 0))
						}
					}
					if !isJsDyn {
						diags = append(diags, makeHirDiag("r01-forbid-dynamic-import", "r01-dynamic", "module",
							"dynamic `import(...)` is forbidden in tsfg; use static ES `import` declarations", file, n, 0))
					}
				} else if callee.Kind == ast.KindIdentifier && callee.Text() == "eval" {
					diags = append(diags, makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
						"dynamic `eval` is forbidden in tsfg", file, n, 0))
				} else if callee.Kind == ast.KindIdentifier && callee.Text() == "Function" {
					diags = append(diags, makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
						"dynamic `Function(string)` is forbidden in tsfg", file, n, 0))
				}
			}
		case ast.KindNewExpression:
			ne := n.AsNewExpression()
			if ne.Expression != nil {
				ctor := unwrapProhibitedCallee(ne.Expression)
				if ctor.Kind == ast.KindIdentifier {
					switch ctor.Text() {
					case "Function":
						diags = append(diags, makeHirDiag("r01-forbid-eval", "r01-forbid-eval", "semantic",
							"dynamic `new Function(...)` is forbidden in tsfg", file, n, 0))
					case "Proxy":
						diags = append(diags, makeHirDiag("r01-forbid-proxy", "r01-forbid-proxy", "semantic",
							"`Proxy` is forbidden in tsfg", file, n, 0))
					}
				}
			}
		case ast.KindPropertyAccessExpression:
			pa := n.AsPropertyAccessExpression()
			if name, ok := safePropNameText(pa.Name()); ok {
				if name == "__proto__" {
					diags = append(diags, makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
						"`__proto__` prototype mutation is forbidden in tsfg", file, pa.Name(), 0))
				} else if d, okD := checkProhibitedMemberAccess(pa.Expression, name, file, n); okD {
					diags = append(diags, d)
				} else if recv := unwrapProhibitedCallee(pa.Expression); recv != nil && recv.Kind == ast.KindIdentifier && nsImports[recv.Text()] {
					if d, okD := prohibitedGlobalDiag(name, recv.Text()+"."+name, file, n); okD {
						diags = append(diags, d)
					}
				}
			}
		case ast.KindElementAccessExpression:
			ea := n.AsElementAccessExpression()
			if ea.ArgumentExpression != nil && (ea.ArgumentExpression.Kind == ast.KindStringLiteral || ea.ArgumentExpression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
				name := ea.ArgumentExpression.Text()
				if name == "__proto__" {
					diags = append(diags, makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
						"`__proto__` prototype mutation is forbidden in tsfg", file, ea.ArgumentExpression, 0))
				} else if d, okD := checkProhibitedMemberAccess(ea.Expression, name, file, n); okD {
					diags = append(diags, d)
				} else if recv := unwrapProhibitedCallee(ea.Expression); recv != nil && recv.Kind == ast.KindIdentifier && nsImports[recv.Text()] {
					if d, okD := prohibitedGlobalDiag(name, recv.Text()+"["+name+"]", file, n); okD {
						diags = append(diags, d)
					}
				}
			}
		case ast.KindPropertyAssignment:
			pa := n.AsPropertyAssignment()
			if pa.Name() != nil {
				if pa.Name().Kind == ast.KindComputedPropertyName {
					if cname, _ := safePropNameText(pa.Name()); cname == "__proto__" {
						diags = append(diags, makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
							"`__proto__` prototype mutation is forbidden in tsfg", file, pa.Name(), 0))
					} else {
						diags = append(diags, makeHirDiag("r01-forbid-computed-prop", "r01-input-boundary", "semantic",
							"computed property names are forbidden in tsfg", file, pa.Name(), 0))
					}
				} else if name, ok := safePropNameText(pa.Name()); ok && name == "__proto__" {
					diags = append(diags, makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
						"`__proto__` prototype mutation is forbidden in tsfg", file, pa.Name(), 0))
				}
			}
		case ast.KindComputedPropertyName:
			// Reject computed property names on classes/interfaces/objects in user code (unless already reported on PropertyAssignment).
			if n.Parent == nil || n.Parent.Kind != ast.KindPropertyAssignment {
				if cname, _ := safePropNameText(n); cname == "__proto__" {
					diags = append(diags, makeHirDiag("r01-forbid-proto", "r01-forbid-proto", "semantic",
						"`__proto__` prototype mutation is forbidden in tsfg", file, n, 0))
				} else {
					diags = append(diags, makeHirDiag("r01-forbid-computed-prop", "r01-input-boundary", "semantic",
						"computed property names are forbidden in tsfg", file, n, 0))
				}
			}
		case ast.KindImportEqualsDeclaration:
			ie := n.AsImportEqualsDeclaration()
			if ie.ModuleReference != nil && ie.ModuleReference.Kind == ast.KindExternalModuleReference {
				expr := ie.ModuleReference.AsExternalModuleReference().Expression
				if expr != nil && expr.Kind == ast.KindStringLiteral && isJsFilePath(expr.Text()) {
					diags = append(diags, makeHirDiag("r01-forbid-js-import", "r01-forbid-js-import", "module",
						fmt.Sprintf("JS module import '%s' is forbidden in tsfg", expr.Text()), file, expr, 0))
				}
			}
		case ast.KindImportDeclaration:
			imp := n.AsImportDeclaration()
			if imp.ModuleSpecifier != nil && imp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if isJsFilePath(imp.ModuleSpecifier.Text()) {
					diags = append(diags, makeHirDiag("r01-forbid-js-import", "r01-forbid-js-import", "module",
						fmt.Sprintf("JS module import '%s' is forbidden in tsfg", imp.ModuleSpecifier.Text()), file, imp.ModuleSpecifier, 0))
				}
			}
		case ast.KindExportDeclaration:
			exp := n.AsExportDeclaration()
			if exp.ModuleSpecifier != nil && exp.ModuleSpecifier.Kind == ast.KindStringLiteral {
				if isJsFilePath(exp.ModuleSpecifier.Text()) {
					diags = append(diags, makeHirDiag("r01-forbid-js-import", "r01-forbid-js-import", "module",
						fmt.Sprintf("JS module re-export '%s' is forbidden in tsfg", exp.ModuleSpecifier.Text()), file, exp.ModuleSpecifier, 0))
				}
			}
		}
		n.ForEachChild(walk)
		return false
	}
	file.AsNode().ForEachChild(walk)
	return diags
}

// parseExactIntLiteral parses an exact mathematical integer token (decimal, 0x, 0b, 0o, with `_` separators)
// using math/big -- never going through host float64 (R01 Section 4.1).
func parseExactIntLiteral(rawToken string, negated bool) (*big.Int, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(rawToken), "_", "")
	if cleaned == "" {
		return nil, false
	}
	if strings.ContainsAny(cleaned, ".eE") && !strings.HasPrefix(cleaned, "0x") && !strings.HasPrefix(cleaned, "0X") {
		return nil, false
	}
	val := new(big.Int)
	var ok bool
	switch {
	case strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X"):
		_, ok = val.SetString(cleaned[2:], 16)
	case strings.HasPrefix(cleaned, "0b") || strings.HasPrefix(cleaned, "0B"):
		_, ok = val.SetString(cleaned[2:], 2)
	case strings.HasPrefix(cleaned, "0o") || strings.HasPrefix(cleaned, "0O"):
		_, ok = val.SetString(cleaned[2:], 8)
	default:
		_, ok = val.SetString(cleaned, 10)
	}
	if !ok {
		return nil, false
	}
	if negated {
		val.Neg(val)
	}
	return val, true
}

// checkIntLiteralInRange verifies an exact mathematical integer fits in the target fixed-width scalar (R01 Section 4.1).
func checkIntLiteralInRange(val *big.Int, scalar string) bool {
	spec, ok := tsfgIntScalars[scalar]
	if !ok {
		return false
	}
	if spec.signed {
		minV := new(big.Int).Lsh(big.NewInt(-1), uint(spec.bits-1))
		maxV := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(spec.bits-1)), big.NewInt(1))
		return val.Cmp(minV) >= 0 && val.Cmp(maxV) <= 0
	}
	if val.Sign() < 0 {
		return false
	}
	maxV := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(spec.bits)), big.NewInt(1))
	return val.Cmp(maxV) <= 0
}

// ratToF16Bits converts an exact mathematical rational number directly into IEEE 754 binary16
// using round-to-nearest-even with zero double-rounding through f64 (R01 Section 4.1).
// Returns (bits, overflowedFromFinite).
func ratToF16Bits(r *big.Rat, neg bool) (uint16, bool) {
	sign := uint16(0)
	if neg {
		sign = 0x8000
	}
	if r.Sign() == 0 {
		return sign, false
	}
	absR := new(big.Rat).Abs(r)

	// Maximum finite binary16 value is 65504 (0x7bff, odd LSB = 1); halfway to infinity (0x7c00, even LSB = 0)
	// is 65520 = 65536 - 16, so values >= 65520 round to even (infinity -> overflow).
	maxHalfway := big.NewRat(65520, 1)
	if absR.Cmp(maxHalfway) >= 0 {
		return sign | 0x7C00, true
	}

	// Subnormal threshold: smallest normal is 2^-14 = 1 / 16384.
	// Subnormal unit (ulp) is 2^-24 = 1 / 16777216.
	minNormal := big.NewRat(1, 1<<14)
	if absR.Cmp(minNormal) < 0 {
		// q = roundToNearestEven(absR * 2^24)
		scaled := new(big.Rat).Mul(absR, big.NewRat(1<<24, 1))
		q := roundRatToNearestEvenUint64(scaled)
		if q >= 0x0400 {
			return sign | 0x0400, false // rounded up to smallest normal 2^-14
		}
		return sign | uint16(q), false
	}

	// Normal binary16: find unbiased exponent e in [-14, 15] such that 2^e <= absR < 2^(e+1).
	num := absR.Num()
	den := absR.Denom()
	e := num.BitLen() - den.BitLen()
	// Adjust e precisely against powers of 2
	cmpPow2 := func(exp int) int {
		if exp >= 0 {
			rhs := new(big.Int).Lsh(den, uint(exp))
			return num.Cmp(rhs)
		}
		lhs := new(big.Int).Lsh(num, uint(-exp))
		return lhs.Cmp(den)
	}
	for cmpPow2(e) < 0 {
		e--
	}
	for cmpPow2(e+1) >= 0 {
		e++
	}

	// Scale absR by 2^(10 - e) so significand lies in [1024, 2048].
	shift := 10 - e
	scaled := new(big.Rat).Set(absR)
	if shift > 0 {
		scaled.Mul(scaled, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(shift))))
	} else if shift < 0 {
		scaled.Quo(scaled, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(-shift))))
	}
	sig := roundRatToNearestEvenUint64(scaled)
	if sig >= 2048 {
		sig >>= 1
		e++
	}
	if e > 15 {
		return sign | 0x7C00, true
	}
	hExp := uint16(e + 15)
	frac := uint16(sig & 0x03FF)
	return sign | (hExp << 10) | frac, false
}

func roundRatToNearestEvenUint64(r *big.Rat) uint64 {
	num := r.Num()
	den := r.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	twoRem := new(big.Int).Lsh(rem, 1)
	cmp := twoRem.Cmp(den)
	qu := q.Uint64()
	if cmp > 0 || (cmp == 0 && (qu&1) != 0) {
		qu++
	}
	return qu
}

// estimateDecimalMag estimates floor(log10(|val|)) of a decimal float string in O(N) time
// without arbitrary-precision allocation, preventing DoS/OOM on huge exponents like `1e10000000`.
func estimateDecimalMag(cleaned string) (mag int64, isZero bool, ok bool) {
	s := cleaned
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, false, false
	}
	mant := s
	var exp int64
	if eIdx := strings.IndexAny(s, "eE"); eIdx >= 0 {
		mant = s[:eIdx]
		expStr := s[eIdx+1:]
		if expStr == "" {
			return 0, false, false
		}
		negExp := false
		if strings.HasPrefix(expStr, "-") {
			negExp = true
			expStr = expStr[1:]
		} else if strings.HasPrefix(expStr, "+") {
			expStr = expStr[1:]
		}
		if expStr == "" {
			return 0, false, false
		}
		const clampExp int64 = 1_000_000_000
		for i := 0; i < len(expStr); i++ {
			ch := expStr[i]
			if ch < '0' || ch > '9' {
				return 0, false, false
			}
			if exp < clampExp {
				exp = exp*10 + int64(ch-'0')
			}
		}
		if negExp {
			exp = -exp
		}
	}
	dotIdx := strings.IndexByte(mant, '.')
	intPart := mant
	fracPart := ""
	if dotIdx >= 0 {
		intPart = mant[:dotIdx]
		fracPart = mant[dotIdx+1:]
		if strings.ContainsRune(fracPart, '.') {
			return 0, false, false
		}
	}
	firstNZ := -1
	for i := 0; i < len(intPart); i++ {
		ch := intPart[i]
		if ch < '0' || ch > '9' {
			return 0, false, false
		}
		if firstNZ < 0 && ch != '0' {
			firstNZ = i
		}
	}
	if firstNZ >= 0 {
		return exp + int64(len(intPart)-firstNZ-1), false, true
	}
	for i := 0; i < len(fracPart); i++ {
		ch := fracPart[i]
		if ch < '0' || ch > '9' {
			return 0, false, false
		}
		if firstNZ < 0 && ch != '0' {
			firstNZ = i
		}
	}
	if firstNZ >= 0 {
		return exp - int64(firstNZ+1), false, true
	}
	return 0, true, true
}

// parseFloatLiteralToTarget parses a numeric literal (decimal, scientific, or 0x/0b/0o integer) directly into
// target IEEE f16/f32/f64 bits, rejecting finite literals that round to infinity and permitting underflow to signed zero (R01 Section 4.1).
func parseFloatLiteralToTarget(rawToken string, negated bool, target string) (string, string, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(rawToken), "_", "")
	// Convert radix-prefixed integer literals (0x, 0b, 0o) to exact decimal before IEEE direct rounding.
	if strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X") ||
		strings.HasPrefix(cleaned, "0b") || strings.HasPrefix(cleaned, "0B") ||
		strings.HasPrefix(cleaned, "0o") || strings.HasPrefix(cleaned, "0O") {
		iv, ok := parseExactIntLiteral(cleaned, negated)
		if !ok {
			return "", "", false
		}
		if iv.Sign() == 0 && negated {
			cleaned = "-0"
		} else {
			cleaned = iv.String()
		}
	} else if negated {
		cleaned = "-" + cleaned
	}
	if mag, isZero, valid := estimateDecimalMag(cleaned); valid && !isZero {
		switch target {
		case "f16":
			if mag > 10 {
				return "", "", false
			}
			if mag < -20 {
				if negated {
					return "-0", "8000", true
				}
				return "0", "0000", true
			}
		case "f32":
			if mag > 45 {
				return "", "", false
			}
			if mag < -55 {
				if negated {
					return "-0", "80000000", true
				}
				return "0", "00000000", true
			}
		default: // f64
			if mag > 320 {
				return "", "", false
			}
			if mag < -340 {
				if negated {
					return "-0", "8000000000000000", true
				}
				return "0", "0000000000000000", true
			}
		}
	}
	switch target {
	case "f32":
		v32, err := strconv.ParseFloat(cleaned, 32)
		if err != nil {
			// Underflow to signed zero returns ErrRange with v32 == 0; overflow returns +-Inf.
			if !errors.Is(err, strconv.ErrRange) || math.IsInf(v32, 0) {
				return "", "", false
			}
		}
		f := float32(v32)
		if math.IsInf(float64(f), 0) {
			return "", "", false
		}
		bits := math.Float32bits(f)
		return strconv.FormatFloat(float64(f), 'g', -1, 32), fmt.Sprintf("%08x", bits), true
	case "f16":
		r, ok := new(big.Rat).SetString(cleaned)
		if !ok {
			return "", "", false
		}
		bits, overflow := ratToF16Bits(r, negated)
		if overflow {
			return "", "", false
		}
		return cleaned, fmt.Sprintf("%04x", bits), true
	default: // f64
		v64, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			if !errors.Is(err, strconv.ErrRange) || math.IsInf(v64, 0) {
				return "", "", false
			}
		}
		if math.IsInf(v64, 0) {
			return "", "", false
		}
		bits := math.Float64bits(v64)
		return strconv.FormatFloat(v64, 'g', -1, 64), fmt.Sprintf("%016x", bits), true
	}
}
