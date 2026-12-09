// SPDX-License-Identifier: Apache-2.0
// Declaration display formatting and hot-reload ABI signature extraction.
package lsp

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	tsfgtypes "github.com/microsoft/typescript-go/internal/tsfg/types"
)

func lspFormatDeclOrCheckerType(hir *tsfghir.Compiler, check *checker.Checker, decl *ast.Node, fallback *checker.Type) string {
	if decl != nil {
		declSF := ast.GetSourceFileOfNode(decl)
		switch decl.Kind {
		case ast.KindParameter:
			pd := decl.AsParameterDeclaration()
			if pd.Type != nil {
				return schema.TrimmedNodeText(declSF, pd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, pd.Initializer); s != "" {
				return s
			}
		case ast.KindPropertyDeclaration:
			pd := decl.AsPropertyDeclaration()
			if pd.Type != nil {
				return schema.TrimmedNodeText(declSF, pd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, pd.Initializer); s != "" {
				return s
			}
		case ast.KindPropertySignature:
			ps := decl.AsPropertySignatureDeclaration()
			if ps.Type != nil {
				return schema.TrimmedNodeText(declSF, ps.Type)
			}
		case ast.KindGetAccessor:
			ga := decl.AsGetAccessorDeclaration()
			if ga.Type != nil {
				return schema.TrimmedNodeText(declSF, ga.Type)
			}
			if ga.Body != nil {
				if ir := hir.LspInferBodyReturn(declSF, decl); ir != "" && ir != "unknown" {
					return lspDisplayHirType(hir, ir)
				}
			}
		case ast.KindPropertyAssignment:
			pa := decl.AsPropertyAssignment()
			if s := lspFormatInitDisplayType(hir, check, declSF, pa.Initializer); s != "" {
				return s
			}
		case ast.KindShorthandPropertyAssignment:
			if valSym := lspResolveShorthandValueSym(check, decl); valSym != nil {
				vDecl := valSym.ValueDeclaration
				if vDecl == nil && len(valSym.Declarations) > 0 {
					vDecl = valSym.Declarations[0]
				}
				if vDecl != nil && vDecl != decl {
					if s := lspFormatDeclOrCheckerType(hir, check, vDecl, fallback); s != "" {
						return s
					}
				}
			}
		case ast.KindVariableDeclaration:
			vd := decl.AsVariableDeclaration()
			if vd.Type != nil {
				return schema.TrimmedNodeText(declSF, vd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, vd.Initializer); s != "" {
				return s
			}
		case ast.KindBindingElement:
			// Destructured variable/parameter hover (single-level and arbitrary nesting:
			// `const [[n1], { n2 }] = ... as const`, `function f([[n1], { n2 }]: Tup)`, defaults, optional properties, `for (const [b] of q)`)!
			be := decl.AsBindingElement()
			type bindStep struct {
				isArray     bool
				arrIdx      int
				propKey     string
				defaultExpr *ast.Node
			}
			var steps []bindStep
			var rootTypeNode *ast.Node
			var rootInit *ast.Node
			var rootVDNode *ast.Node
			hasRoot := false
			cur := decl
			for cur != nil && cur.Kind == ast.KindBindingElement {
				pat := cur.Parent
				if pat == nil || (pat.Kind != ast.KindArrayBindingPattern && pat.Kind != ast.KindObjectBindingPattern) {
					break
				}
				cbe := cur.AsBindingElement()
				if pat.Kind == ast.KindArrayBindingPattern {
					idx := -1
					for i, el := range pat.AsBindingPattern().Elements.Nodes {
						if el == cur {
							idx = i
							break
						}
					}
					if idx < 0 {
						break
					}
					steps = append(steps, bindStep{isArray: true, arrIdx: idx, defaultExpr: cbe.Initializer})
				} else {
					key := ""
					if cbe.PropertyName != nil {
						key, _ = schema.SafePropNameText(cbe.PropertyName)
					} else if cbe.Name() != nil && cbe.Name().Kind == ast.KindIdentifier {
						key = cbe.Name().Text()
					}
					if key == "" {
						break
					}
					steps = append(steps, bindStep{isArray: false, propKey: key, defaultExpr: cbe.Initializer})
				}
				if pat.Parent == nil {
					break
				}
				if pat.Parent.Kind == ast.KindVariableDeclaration {
					rootVDNode = pat.Parent
					vd := pat.Parent.AsVariableDeclaration()
					rootTypeNode = vd.Type
					rootInit = vd.Initializer
					hasRoot = true
					break
				}
				if pat.Parent.Kind == ast.KindParameter {
					pd := pat.Parent.AsParameterDeclaration()
					rootTypeNode = pd.Type
					rootInit = pd.Initializer
					hasRoot = true
					break
				}
				cur = pat.Parent
			}
			if hasRoot && len(steps) > 0 {
				if rootVDNode != nil && rootInit == nil && rootVDNode.Parent != nil && rootVDNode.Parent.Kind == ast.KindVariableDeclarationList &&
					rootVDNode.Parent.Parent != nil && rootVDNode.Parent.Parent.Kind == ast.KindForOfStatement {
					if inferred := hir.LspInferExprType(declSF, be.Name()); inferred != "" && inferred != "unknown" {
						return lspDisplayHirType(hir, inferred)
					}
				}
				// Reverse steps so steps[0] is outermost and steps[len-1] is decl.
				for i, j := 0, len(steps)-1; i < j; i, j = i+1, j-1 {
					steps[i], steps[j] = steps[j], steps[i]
				}
				unwrapConst := func(n *ast.Node, isConst bool) (*ast.Node, bool) {
					for n != nil && (n.Kind == ast.KindParenthesizedExpression || n.Kind == ast.KindAsExpression || n.Kind == ast.KindTypeAssertionExpression) {
						if n.Kind == ast.KindParenthesizedExpression {
							n = n.AsParenthesizedExpression().Expression
						} else if n.Kind == ast.KindAsExpression && ast.IsConstTypeReference(n.AsAsExpression().Type) {
							isConst = true
							n = n.AsAsExpression().Expression
						} else if n.Kind == ast.KindTypeAssertionExpression && ast.IsConstTypeReference(n.AsTypeAssertion().Type) {
							isConst = true
							n = n.AsTypeAssertion().Expression
						} else {
							break
						}
					}
					return n, isConst
				}
				var expr *ast.Node
				var exprDefault *ast.Node
				exprHadDefault := false
				isConstInit := false
				hirCur := ""
				curType := ""
				if rootTypeNode != nil {
					if hir != nil {
						if ht := hir.ResolveTypeNode(rootTypeNode, nil, 0); ht != "" && ht != "unknown" {
							hirCur = ht
						}
					}
					if hirCur == "" {
						curType = schema.TrimmedNodeText(declSF, rootTypeNode)
					}
				} else if rootInit != nil {
					expr = rootInit
				}
				for _, st := range steps {
					if expr != nil {
						expr, isConstInit = unwrapConst(expr, isConstInit)
						// Non-const type assertion (`... as { a?: { b: i16 } }` / `<Tup>...`) -> switch to HIR type descent!
						if expr != nil && (expr.Kind == ast.KindAsExpression || expr.Kind == ast.KindTypeAssertionExpression) {
							var castTypeNode *ast.Node
							if expr.Kind == ast.KindAsExpression {
								castTypeNode = expr.AsAsExpression().Type
							} else {
								castTypeNode = expr.AsTypeAssertion().Type
							}
							if hir != nil && castTypeNode != nil {
								if ht := hir.ResolveTypeNode(castTypeNode, nil, 0); ht != "" && ht != "unknown" {
									hirCur = ht
									expr = nil
									exprHadDefault = false
									exprDefault = nil
								}
							}
						}
					}
					isUndefNode := func(n *ast.Node) bool {
						for n != nil && n.Kind == ast.KindParenthesizedExpression {
							n = n.AsParenthesizedExpression().Expression
						}
						if n == nil {
							return false
						}
						if n.Kind == ast.KindUndefinedKeyword || n.Kind == ast.KindVoidExpression ||
							(n.Kind == ast.KindIdentifier && n.Text() == "undefined") {
							return true
						}
						if hir != nil {
							if ht := hir.LspInferExprType(declSF, n); ht == "undefined" {
								return true
							}
						}
						return false
					}
					if expr != nil {
						if st.isArray && expr.Kind == ast.KindArrayLiteralExpression {
							initElems := expr.AsArrayLiteralExpression().Elements.Nodes
							if st.arrIdx < len(initElems) && initElems[st.arrIdx].Kind != ast.KindSpreadElement {
								if st.defaultExpr != nil && isUndefNode(initElems[st.arrIdx]) {
									expr = st.defaultExpr
									exprHadDefault = false
									exprDefault = nil
									isConstInit = false
								} else {
									expr = initElems[st.arrIdx]
									exprHadDefault = st.defaultExpr != nil
									exprDefault = st.defaultExpr
								}
								continue
							}
							if st.defaultExpr != nil {
								expr = st.defaultExpr
								exprHadDefault = false
								exprDefault = nil
								isConstInit = false
								continue
							}
						} else if !st.isArray && expr.Kind == ast.KindObjectLiteralExpression {
							matched := false
							for _, p := range expr.AsObjectLiteralExpression().Properties.Nodes {
								switch p.Kind {
								case ast.KindPropertyAssignment:
									pa := p.AsPropertyAssignment()
									if pk, ok := schema.SafePropNameText(pa.Name()); ok && pk == st.propKey && pa.Initializer != nil {
										if st.defaultExpr != nil && isUndefNode(pa.Initializer) {
											expr = st.defaultExpr
											exprHadDefault = false
											exprDefault = nil
											isConstInit = false
										} else {
											expr = pa.Initializer
											exprHadDefault = st.defaultExpr != nil
											exprDefault = st.defaultExpr
										}
										matched = true
									}
								case ast.KindShorthandPropertyAssignment:
									spa := p.AsShorthandPropertyAssignment()
									if spa.Name() != nil && spa.Name().Text() == st.propKey {
										if st.defaultExpr != nil && isUndefNode(spa.Name()) {
											expr = st.defaultExpr
											exprHadDefault = false
											exprDefault = nil
										} else {
											expr = spa.Name()
											exprHadDefault = st.defaultExpr != nil
											exprDefault = st.defaultExpr
										}
										isConstInit = false
										matched = true
									}
								}
								if matched {
									break
								}
							}
							if matched {
								continue
							}
							if st.defaultExpr != nil {
								expr = st.defaultExpr
								exprHadDefault = false
								exprDefault = nil
								isConstInit = false
								continue
							}
						}
						if !isConstInit && hir != nil {
							if ht := hir.LspInferExprType(declSF, expr); ht != "" && ht != "unknown" {
								hirCur = ht
							}
						}
						if hirCur == "" {
							if isConstInit {
								curType = lspInferConstDisplayType(hir, check, declSF, expr, 0)
							} else {
								curType = lspInferArgTypeText(hir, check, declSF, expr)
							}
						}
						expr = nil
						exprHadDefault = false
						exprDefault = nil
					}
					if hirCur != "" && hir != nil {
						cleanH := tsfgtypes.RemoveNullishUnion(hirCur)
						nextH := ""
						var armResults []string
						for _, arm := range tsfgtypes.SplitUnionTopLevel(cleanH) {
							if arm == "" || arm == "never" {
								continue
							}
							if st.isArray {
								if tup, _, isTup := tsfgtypes.ParseTupleOrEmpty(arm); isTup && st.arrIdx < len(tup) {
									armResults = append(armResults, tup[st.arrIdx])
								} else if el, _, isArr := tsfgtypes.ParseArrayLikeElem(arm); isArr {
									armResults = append(armResults, el)
								}
							} else {
								ft, _ := hir.ResolveMemberField(arm, st.propKey)
								if (ft == "" || ft == "unknown") && hir.TypeByID(arm) != nil {
									tdArm := hir.TypeByID(arm)
									if gs := hir.FindMethod(tdArm, st.propKey, "getter"); gs != nil {
										if _, rt := hir.ResolveMethodSlotSig(*gs); rt != "" && rt != "unknown" {
											ft = rt
										} else if clsDecl := hir.ClassDeclByTypeID(tdArm.ID); clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration && clsDecl.AsClassDeclaration().Members != nil {
											for _, mem := range clsDecl.AsClassDeclaration().Members.Nodes {
												if mem.Kind == ast.KindGetAccessor && !schema.HasStaticModifier(mem) {
													if mn, ok := schema.SafePropNameText(mem.Name()); ok && mn == st.propKey {
														if inf := hir.LspInferBodyReturn(ast.GetSourceFileOfNode(mem), mem); inf != "" && inf != "unknown" {
															ft = inf
														}
														break
													}
												}
											}
										}
									}
								}
								if ft != "" && ft != "unknown" {
									armResults = append(armResults, ft)
								}
							}
						}
						if len(armResults) > 0 {
							nextH = tsfgtypes.CanonicalUnion(armResults)
						}
						if st.defaultExpr != nil {
							if nextH != "" && nextH != "undefined" {
								nextH = tsfghir.RemoveUndefinedUnion(nextH)
							} else {
								expr = st.defaultExpr
								hirCur = ""
								continue
							}
						}
						hirCur = nextH
						continue
					}
					if curType == "" {
						if st.defaultExpr != nil {
							expr = st.defaultExpr
							continue
						}
						break
					}
					if st.isArray {
						normSrc := tsfgtypes.NormalizeTypeText(curType)
						cleanSrc := tsfgtypes.RemoveNullishUnion(normSrc)
						var armResults []string
						for _, arm := range tsfgtypes.SplitUnionTopLevel(cleanSrc) {
							if tup, _, isTup := tsfgtypes.ParseTupleOrEmpty(arm); isTup && st.arrIdx < len(tup) && tup[st.arrIdx] != "" {
								armResults = append(armResults, tup[st.arrIdx])
							} else if arrElem, _, isArr := tsfgtypes.ParseArrayLikeElem(arm); isArr && arrElem != "" {
								armResults = append(armResults, arrElem)
							}
						}
						if len(armResults) > 0 {
							curType = lspDisplayHirType(hir, tsfgtypes.CanonicalUnion(armResults))
						} else {
							curType = ""
						}
					} else {
						curType = lspLookupObjectTypeLitProp(curType, st.propKey)
					}
					if st.defaultExpr != nil {
						if curType != "" && curType != "undefined" {
							curType = lspDisplayHirType(hir, tsfghir.RemoveUndefinedUnion(tsfgtypes.NormalizeTypeText(curType)))
						} else {
							expr = st.defaultExpr
						}
					}
				}
				if expr != nil {
					expr, isConstInit = unwrapConst(expr, isConstInit)
					var inferred string
					if isConstInit {
						inferred = lspInferConstDisplayType(hir, check, declSF, expr, 0)
					} else {
						inferred = lspInferArgTypeText(hir, check, declSF, expr)
					}
					if exprHadDefault && inferred != "" && strings.Contains(inferred, "undefined") {
						norm := tsfghir.RemoveUndefinedUnion(tsfgtypes.NormalizeTypeText(inferred))
						if norm != "" && norm != "never" && norm != "undefined" {
							inferred = lspDisplayHirType(hir, norm)
						} else if exprDefault != nil {
							inferred = lspInferArgTypeText(hir, check, declSF, exprDefault)
						}
					}
					if inferred != "" {
						return inferred
					}
				} else if hirCur != "" && hir != nil {
					return lspDisplayHirType(hir, hirCur)
				} else if curType != "" {
					return curType
				}
				// Checker fallback for single-level object destructuring from nominal class/interface instances.
				if len(steps) == 1 && !steps[0].isArray && rootInit != nil {
					init, _ := unwrapConst(rootInit, false)
					if initT := check.GetTypeAtLocation(init); initT != nil {
						if propSym := check.GetPropertyOfType(check.GetNonNullableType(initT), steps[0].propKey); propSym != nil {
							pDecl := propSym.ValueDeclaration
							if pDecl == nil && len(propSym.Declarations) > 0 {
								pDecl = propSym.Declarations[0]
							}
							if s := lspFormatMemberTypeWithReceiver(hir, check, init, pDecl, check.GetTypeOfSymbolAtLocation(propSym, init)); s != "" {
								return s
							}
						}
					}
				}
			}
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindMethodSignature:
			if s := lspFormatFuncSig(hir, check, decl); s != "" {
				return s
			}
		}
	}
	if fallback != nil {
		return lspFormatType(check, fallback)
	}
	return ""
}

func lspLookupObjectTypeLitProp(typeText, propName string) string {
	s := strings.TrimSpace(tsfgtypes.StripOuterParens(typeText))
	if parts := tsfgtypes.SplitTopLevel(s, '|'); len(parts) > 1 {
		var nonNull []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" && p != "undefined" && p != "null" {
				nonNull = append(nonNull, p)
			}
		}
		if len(nonNull) == 0 {
			return ""
		}
		if len(nonNull) == 1 {
			s = strings.TrimSpace(tsfgtypes.StripOuterParens(nonNull[0]))
		} else {
			var out []string
			seen := map[string]bool{}
			for _, arm := range nonNull {
				if v := lspLookupObjectTypeLitProp(arm, propName); v != "" && !seen[v] {
					seen[v] = true
					out = append(out, v)
				}
			}
			return strings.Join(out, " | ")
		}
	}
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return ""
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return ""
	}
	// Split top-level fields by `;` or `,`
	var members []string
	depth := 0
	start := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (inner[i-1] == '-' || inner[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ';', ',':
			if depth == 0 {
				members = append(members, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	members = append(members, strings.TrimSpace(inner[start:]))
	for _, m := range members {
		if m == "" {
			continue
		}
		if strings.HasPrefix(m, "get ") {
			rest := strings.TrimSpace(m[len("get "):])
			if lp := strings.Index(rest, "()"); lp > 0 {
				after := strings.TrimSpace(rest[lp+2:])
				if strings.HasPrefix(after, ":") && strings.TrimSpace(rest[:lp]) == propName {
					return strings.TrimSpace(after[1:])
				}
			}
			continue
		}
		if rest, isRO := tsfgtypes.TrimReadonlyKeyword(m); isRO {
			m = rest
		}
		colon := tsfgtypes.FindTopLevelColon(m)
		if colon <= 0 {
			continue
		}
		lhs := strings.TrimSpace(m[:colon])
		opt := strings.HasSuffix(lhs, "?")
		lhs = strings.TrimSpace(strings.TrimSuffix(lhs, "?"))
		if lhs == propName {
			val := strings.TrimSpace(m[colon+1:])
			if opt && val != "" {
				return val + " | undefined"
			}
			return val
		}
	}
	return ""
}

func lspResolveShorthandValueSym(check *checker.Checker, decl *ast.Node) *ast.Symbol {
	if check == nil || decl == nil {
		return nil
	}
	sym := check.GetShorthandAssignmentValueSymbol(decl)
	if sym == nil {
		return nil
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := check.GetAliasedSymbol(sym); aliased != nil {
			return aliased
		}
	}
	return sym
}

func lspReturnExprsAreClean(sf *ast.SourceFile, declNode *ast.Node, synDiags []*ast.Diagnostic) bool {
	if declNode == nil || sf == nil || len(synDiags) == 0 {
		return true
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	clean := true
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || !clean {
			return
		}
		if n != body && (n.Kind == ast.KindFunctionDeclaration || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindArrowFunction || n.Kind == ast.KindMethodDeclaration || n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor || n.Kind == ast.KindClassDeclaration) {
			return
		}
		if n.Kind == ast.KindReturnStatement {
			if expr := n.AsReturnStatement().Expression; expr != nil {
				exprStart := scanner.SkipTrivia(sf.Text(), expr.Pos())
				stmtEnd := n.End()
				for _, d := range synDiags {
					if d == nil {
						continue
					}
					dStart, dEnd := d.Pos(), d.End()
					if dEnd < dStart {
						dEnd = dStart
					}
					if (dStart < stmtEnd && dEnd > exprStart) || (dStart == dEnd && dStart >= exprStart && dStart <= stmtEnd) {
						clean = false
						return
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(body)
	return clean
}

func lspBodyHasValueReturn(declNode *ast.Node) bool {
	if declNode == nil {
		return false
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		if n != body && (n.Kind == ast.KindFunctionDeclaration || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindArrowFunction || n.Kind == ast.KindMethodDeclaration || n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor || n.Kind == ast.KindClassDeclaration) {
			return
		}
		if n.Kind == ast.KindReturnStatement && n.AsReturnStatement().Expression != nil {
			found = true
			return
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(body)
	return found
}

func lspBodyIsClean(sf *ast.SourceFile, declNode *ast.Node, synDiags []*ast.Diagnostic) bool {
	if declNode == nil || sf == nil {
		return false
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	return tsfghir.NodeCleanOfSyntaxDiags(sf, body, synDiags)
}

func lspCollectHotReloadSignatures(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, synDiags []*ast.Diagnostic, anySyntaxBroken bool, prevSigs map[string]string, hirProg *schema.Program) (map[string]string, []Diagnostic) {
	sigs := map[string]string{}
	var warnings []Diagnostic
	if sf.Statements == nil {
		return sigs, warnings
	}
	hirSigByKey := map[string]string{}
	if hirProg != nil {
		for _, fn := range hirProg.Functions {
			if fn.ModulePath != sf.FileName() || fn.Kind == "closure" || fn.Kind == "module_init" || strings.HasSuffix(fn.ID, "$bridge") {
				continue
			}
			startIdx := 0
			if len(fn.Params) > 0 && fn.Params[0].Name == "this" {
				startIdx = 1
			}
			pStrs := make([]string, 0, len(fn.Params)-startIdx)
			var declParams []*ast.Node
			var declRet *ast.Node
			if hir != nil {
				if fd := hir.FnDeclByID(fn.ID); fd != nil {
					switch fd.Kind {
					case ast.KindFunctionDeclaration:
						f := fd.AsFunctionDeclaration()
						declParams = schema.RuntimeParamNodes(f.Parameters)
						declRet = f.Type
					case ast.KindMethodDeclaration:
						m := fd.AsMethodDeclaration()
						declParams = schema.RuntimeParamNodes(m.Parameters)
						declRet = m.Type
					case ast.KindConstructor:
						c := fd.AsConstructorDeclaration()
						declParams = schema.RuntimeParamNodes(c.Parameters)
					case ast.KindGetAccessor:
						g := fd.AsGetAccessorDeclaration()
						declRet = g.Type
					case ast.KindSetAccessor:
						s := fd.AsSetAccessorDeclaration()
						declParams = schema.RuntimeParamNodes(s.Parameters)
					}
				}
			}
			for i := startIdx; i < len(fn.Params); i++ {
				ptStr := tsfgtypes.NormalizeTypeText(lspDisplayHirType(hir, fn.Params[i].Type))
				pi := i - startIdx
				if check != nil && pi >= 0 && pi < len(declParams) {
					if pt := check.GetTypeAtLocation(declParams[pi]); pt != nil {
						if _, extras, ok := check.TSFGExtractBrandComponents(pt); ok && len(extras) > 0 {
							ptStr = tsfgtypes.NormalizeTypeText(lspFormatType(check, pt))
						}
					}
				}
				pStrs = append(pStrs, ptStr)
			}
			retT := tsfgtypes.NormalizeTypeText(lspDisplayHirType(hir, fn.ReturnType))
			if check != nil && declRet != nil {
				if rt := check.GetTypeFromTypeNode(declRet); rt != nil {
					if _, extras, ok := check.TSFGExtractBrandComponents(rt); ok && len(extras) > 0 {
						retT = tsfgtypes.NormalizeTypeText(lspFormatType(check, rt))
					}
				}
			}
			if retT == "" {
				retT = "void"
			}
			key := fn.Name
			if fn.Kind == "constructor" {
				if strings.HasSuffix(fn.Name, ".constructor") {
					key = strings.TrimSuffix(fn.Name, ".constructor") + "#constructor"
				} else if !strings.HasSuffix(fn.Name, "#constructor") {
					key = fn.Name + "#constructor"
				}
				retT = "void"
			} else if idx := strings.LastIndex(fn.Name, "#"); idx >= 0 {
				switch fn.Kind {
				case "getter":
					key = fn.Name[:idx] + "#get:" + fn.Name[idx+1:]
				case "setter":
					key = fn.Name[:idx] + "#set:" + fn.Name[idx+1:]
				case "static_method":
					key = fn.Name[:idx] + "#static:" + fn.Name[idx+1:]
				case "static_getter":
					key = fn.Name[:idx] + "#static_get:" + fn.Name[idx+1:]
				case "static_setter":
					key = fn.Name[:idx] + "#static_set:" + fn.Name[idx+1:]
				}
			}
			hirSigByKey[key] = fmt.Sprintf("(%s)=>%s", strings.Join(pStrs, ","), retT)
		}
	}
	buildFallbackSig := func(params []*ast.Node, retNode *ast.Node, declNode *ast.Node) string {
		var sigParts []string
		for _, p := range schema.FilterThisParamNodes(params) {
			pd := p.AsParameterDeclaration()
			var pt string
			if pd.Type == nil && pd.Initializer != nil {
				pt = lspFormatInitDisplayType(hir, check, sf, pd.Initializer)
			}
			if pt == "" {
				pt = lspFormatDeclType(check, sf, pd.Type, check.GetTypeAtLocation(p))
			}
			pt = tsfgtypes.NormalizeTypeText(pt)
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = tsfgtypes.NormalizeTypeText(pt + "|undefined")
			}
			sigParts = append(sigParts, pt)
		}
		retT := "void"
		if retNode != nil {
			retT = tsfgtypes.NormalizeTypeText(schema.TrimmedNodeText(sf, retNode))
		} else if declNode != nil && declNode.Kind != ast.KindSetAccessor && declNode.Kind != ast.KindConstructor {
			inferred := ""
			inferredRaw := ""
			if hir != nil {
				inferredRaw = hir.LspInferBodyReturn(sf, declNode)
				if inferredRaw != "" && !strings.Contains(inferredRaw, "unknown") {
					inferred = tsfgtypes.NormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
				}
			}
			if inferred != "" {
				retT = inferred
			} else if sig := check.GetSignatureFromDeclaration(declNode); sig != nil {
				retCT := check.GetReturnTypeOfSignature(sig)
				if inferredRaw != "" && strings.Contains(inferredRaw, "unknown") &&
					(retCT == nil || retCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0) {
					retT = tsfgtypes.NormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
				} else {
					retT = tsfgtypes.NormalizeTypeText(lspFormatType(check, retCT))
				}
			} else if inferredRaw != "" {
				retT = tsfgtypes.NormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
			}
		}
		tpPrefix := ""
		if declNode != nil {
			var tps []*ast.Node
			switch declNode.Kind {
			case ast.KindFunctionDeclaration:
				if tl := declNode.AsFunctionDeclaration().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindMethodDeclaration:
				if tl := declNode.AsMethodDeclaration().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindArrowFunction:
				if tl := declNode.AsArrowFunction().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindFunctionExpression:
				if tl := declNode.AsFunctionExpression().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			}
			if len(tps) > 0 {
				tpNames := make([]string, 0, len(tps))
				for _, tp := range tps {
					if tp != nil {
						tpNames = append(tpNames, tsfgtypes.NormalizeTypeText(schema.TrimmedNodeText(sf, tp)))
					}
				}
				tpPrefix = "<" + strings.Join(tpNames, ",") + ">"
			}
		}
		return fmt.Sprintf("%s(%s)=>%s", tpPrefix, strings.Join(sigParts, ","), retT)
	}
	recordSig := func(key string, nameNode *ast.Node, params []*ast.Node, retNode *ast.Node, declNode *ast.Node) {
		sigStr, fromHir := hirSigByKey[key]
		if !fromHir {
			// Generic functions/classes are not lowered into concrete HIR entries; format their declared signature directly.
			// If HIR recovery was bypassed entirely (e.g. TS2589/TS2590), preserve any existing baseline cleanly.
			if hirProg == nil && prevSigs != nil {
				if old, ok := prevSigs[key]; ok {
					sigs[key] = old
					return
				}
			}
			sigStr = buildFallbackSig(params, retNode, declNode)
		}
		if prevSigs != nil {
			if old, ok := prevSigs[key]; ok && tsfgtypes.NormalizeHotReloadSig(old) != tsfgtypes.NormalizeHotReloadSig(sigStr) {
				paramsClean := true
				for _, p := range params {
					if !tsfghir.NodeCleanOfSyntaxDiags(sf, p, synDiags) {
						paramsClean = false
						break
					}
				}
				retNodeClean := retNode == nil || tsfghir.NodeCleanOfSyntaxDiags(sf, retNode, synDiags)
				if !paramsClean || !retNodeClean {
					sigs[key] = old
					return
				}
				retAnnotated := retNode != nil || (declNode != nil && (declNode.Kind == ast.KindSetAccessor || declNode.Kind == ast.KindConstructor))
				bodyClean := lspBodyIsClean(sf, declNode, synDiags)
				if !retAnnotated && (!bodyClean || anySyntaxBroken) {
					oldTP, _ := tsfgtypes.SplitGenericSigPrefix(old)
					newTP, _ := tsfgtypes.SplitGenericSigPrefix(sigStr)
					oldParams, _, okO := tsfgtypes.ParseSigParts(old)
					newParams, newRet, okN := tsfgtypes.ParseSigParts(sigStr)
					if okO && okN && tsfgtypes.NormalizeTypeText(oldTP) == tsfgtypes.NormalizeTypeText(newTP) && len(oldParams) == len(newParams) {
						sameParams := true
						for i := range oldParams {
							if tsfgtypes.NormalizeHotReloadParam(oldParams[i]) != tsfgtypes.NormalizeHotReloadParam(newParams[i]) {
								sameParams = false
								break
							}
						}
						if sameParams && (newRet == "unknown" || (newRet == "void" && (!bodyClean || lspBodyHasValueReturn(declNode))) || (!bodyClean && !lspReturnExprsAreClean(sf, declNode, synDiags))) {
							sigs[key] = old
							return
						}
					}
				}
				sigs[key] = sigStr
				warnings = append(warnings, Diagnostic{
					Code:     "r09-hot-reload-signature-change",
					RuleID:   "r09-hot-reload-signature-change",
					Message:  fmt.Sprintf("Hot-reload warning: signature of '%s' changed from %s to %s; function-level patch will be rejected unless module reload is used", key, old, sigStr),
					Range:    lspRangeFromNode(sf, nameNode),
					Severity: 2,
					Source:   "tsfg-lsp",
				})
				return
			}
		}
		sigs[key] = sigStr
	}
	var walk func(stmts []*ast.Node, prefix string)
	walk = func(stmts []*ast.Node, prefix string) {
		for _, stmt := range stmts {
			if stmt == nil {
				continue
			}
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if bodyStmts, sub := tsfghir.UnwrapModuleBody(stmt.AsModuleDeclaration(), prefix); bodyStmts != nil {
					walk(bodyStmts, sub)
				}
			case ast.KindVariableStatement:
				vs := stmt.AsVariableStatement()
				if vs.DeclarationList == nil {
					continue
				}
				for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
					vd := d.AsVariableDeclaration()
					if vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier || vd.Initializer == nil {
						continue
					}
					init := vd.Initializer
					for init != nil && init.Kind == ast.KindParenthesizedExpression {
						init = init.AsParenthesizedExpression().Expression
					}
					if init == nil || (init.Kind != ast.KindArrowFunction && init.Kind != ast.KindFunctionExpression) {
						continue
					}
					key := vd.Name().Text()
					if prefix != "" {
						key = prefix + "." + key
					}
					if _, already := sigs[key]; already {
						continue
					}
					var params []*ast.Node
					var retNode *ast.Node
					if init.Kind == ast.KindArrowFunction {
						af := init.AsArrowFunction()
						if af.Parameters != nil {
							params = af.Parameters.Nodes
						}
						retNode = af.Type
					} else {
						fe := init.AsFunctionExpression()
						if fe.Parameters != nil {
							params = fe.Parameters.Nodes
						}
						retNode = fe.Type
					}
					recordSig(key, vd.Name(), params, retNode, init)
				}
			case ast.KindExportAssignment:
				ea := stmt.AsExportAssignment()
				if ea.IsExportEquals || ea.Expression == nil {
					continue
				}
				init := ea.Expression
				for init != nil && init.Kind == ast.KindParenthesizedExpression {
					init = init.AsParenthesizedExpression().Expression
				}
				if init == nil || (init.Kind != ast.KindArrowFunction && init.Kind != ast.KindFunctionExpression) {
					continue
				}
				key := "default"
				if prefix != "" {
					key = prefix + "." + key
				}
				if _, already := sigs[key]; already {
					continue
				}
				var params []*ast.Node
				var retNode *ast.Node
				if init.Kind == ast.KindArrowFunction {
					af := init.AsArrowFunction()
					if af.Parameters != nil {
						params = af.Parameters.Nodes
					}
					retNode = af.Type
				} else {
					fe := init.AsFunctionExpression()
					if fe.Parameters != nil {
						params = fe.Parameters.Nodes
					}
					retNode = fe.Type
				}
				recordSig(key, init, params, retNode, init)
			case ast.KindFunctionDeclaration:
				fd := stmt.AsFunctionDeclaration()
				if fd.Body == nil {
					continue
				}
				var key string
				var spanNode *ast.Node
				if fd.Name() != nil {
					key = fd.Name().Text()
					spanNode = fd.Name()
				} else if schema.HasDefaultModifier(stmt) {
					key = "default"
					spanNode = stmt
				} else {
					continue
				}
				if prefix != "" {
					key = prefix + "." + key
				}
				if _, already := sigs[key]; already {
					continue
				}
				var params []*ast.Node
				if fd.Parameters != nil {
					params = fd.Parameters.Nodes
				}
				recordSig(key, spanNode, params, fd.Type, stmt)
			case ast.KindClassDeclaration:
				cd := stmt.AsClassDeclaration()
				if cd.Members == nil {
					continue
				}
				var clsKey string
				if cd.Name() != nil {
					clsKey = cd.Name().Text()
				} else if schema.HasDefaultModifier(stmt) {
					clsKey = "default"
				} else {
					continue
				}
				if prefix != "" {
					clsKey = prefix + "." + clsKey
				}
				for _, m := range cd.Members.Nodes {
					switch m.Kind {
					case ast.KindConstructor:
						ctor := m.AsConstructorDeclaration()
						if ctor.Body == nil {
							continue
						}
						if _, already := sigs[clsKey+"#constructor"]; already {
							continue
						}
						var params []*ast.Node
						if ctor.Parameters != nil {
							params = ctor.Parameters.Nodes
						}
						recordSig(clsKey+"#constructor", m, params, nil, m)
					case ast.KindMethodDeclaration:
						md := m.AsMethodDeclaration()
						if md.Name() == nil || md.Body == nil {
							continue
						}
						var params []*ast.Node
						if md.Parameters != nil {
							params = md.Parameters.Nodes
						}
						sep := "#"
						if schema.HasStaticModifier(m) {
							sep = "#static:"
						}
						mKey := clsKey + sep + lspPropNameText(md.Name())
						if _, already := sigs[mKey]; already {
							continue
						}
						recordSig(mKey, md.Name(), params, md.Type, m)
					case ast.KindGetAccessor:
						ga := m.AsGetAccessorDeclaration()
						if ga.Name() != nil && ga.Body != nil {
							sep := "#get:"
							if schema.HasStaticModifier(m) {
								sep = "#static_get:"
							}
							gKey := clsKey + sep + lspPropNameText(ga.Name())
							if _, already := sigs[gKey]; !already {
								recordSig(gKey, ga.Name(), nil, ga.Type, m)
							}
						}
					case ast.KindSetAccessor:
						sa := m.AsSetAccessorDeclaration()
						if sa.Name() != nil && sa.Body != nil {
							var params []*ast.Node
							if sa.Parameters != nil {
								params = sa.Parameters.Nodes
							}
							sep := "#set:"
							if schema.HasStaticModifier(m) {
								sep = "#static_set:"
							}
							sKey := clsKey + sep + lspPropNameText(sa.Name())
							if _, already := sigs[sKey]; !already {
								recordSig(sKey, sa.Name(), params, nil, m)
							}
						}
					}
				}
			}
		}
	}
	walk(sf.Statements.Nodes, "")
	return sigs, warnings
}
