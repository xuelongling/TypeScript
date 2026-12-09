// SPDX-License-Identifier: Apache-2.0
// Recursive alias guards, tuple/fn optional-param masks, and Pick/Omit utility type resolution.
package hir

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) isRecursiveTypeAlias(rootSym *ast.Symbol) bool {
	if rootSym == nil {
		return false
	}
	if cached, ok := c.recursiveAliasMemo[rootSym]; ok {
		return cached
	}
	rootDecl, ok := c.typeAliases[rootSym]
	if !ok || rootDecl == nil {
		return false
	}
	seen := map[*ast.Symbol]bool{}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		switch n.Kind {
		case ast.KindTypeReference:
			tr := n.AsTypeReferenceNode()
			if s := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); s != nil {
				if s == rootSym {
					found = true
					return
				}
				if nextDecl, isAlias := c.typeAliases[s]; isAlias && !seen[s] {
					seen[s] = true
					walk(nextDecl.AsTypeAliasDeclaration().Type)
					if found {
						return
					}
				}
			}
		case ast.KindImportType:
			it := n.AsImportTypeNode()
			if !it.IsTypeOf && it.Qualifier != nil {
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); s != nil {
					if s == rootSym {
						found = true
						return
					}
					if nextDecl, isAlias := c.typeAliases[s]; isAlias && !seen[s] {
						seen[s] = true
						walk(nextDecl.AsTypeAliasDeclaration().Type)
						if found {
							return
						}
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return found
		})
	}
	walk(rootDecl.AsTypeAliasDeclaration().Type)
	c.recursiveAliasMemo[rootSym] = found
	return found
}

func formatTupleOptMask(m []bool) string {
	b := make([]byte, len(m))
	for i, v := range m {
		if v {
			b[i] = '1'
		} else {
			b[i] = '0'
		}
	}
	return string(b)
}

func (c *hirCompiler) extractTupleOptMask(node *ast.Node, subst map[string]string, optSubst map[string][]bool, depth int) []bool {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindTypeOperator:
		to := node.AsTypeOperatorNode()
		if to.Operator == ast.KindReadonlyKeyword {
			return c.extractTupleOptMask(to.Type, subst, optSubst, depth+1)
		}
	case ast.KindTupleType:
		els := node.AsTupleTypeNode().Elements.Nodes
		mask := make([]bool, len(els))
		for i, el := range els {
			if el.Kind == ast.KindOptionalType || (el.Kind == ast.KindNamedTupleMember && el.AsNamedTupleMember().QuestionToken != nil) {
				mask[i] = true
			}
		}
		return mask
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := schema.EntityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && optSubst != nil {
			if m, ok := optSubst[refName]; ok {
				return m
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch refName {
			case "Readonly":
				return c.extractTupleOptMask(tr.TypeArguments.Nodes[0], subst, optSubst, depth+1)
			case "Partial":
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				if elems, _, isTup := types.ParseTupleOrEmpty(inner); isTup {
					mask := make([]bool, len(elems))
					for i := range mask {
						mask[i] = true
					}
					return mask
				}
				return nil
			case "Required":
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				if elems, _, isTup := types.ParseTupleOrEmpty(inner); isTup {
					return make([]bool, len(elems))
				}
				return nil
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childOpt := map[string][]bool{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractTupleOptMask(rawArg, subst, optSubst, depth+1); m != nil {
								childOpt[tpName] = m
							}
						}
					}
				}
				return c.extractTupleOptMask(ad.Type, childSubst, childOpt, depth+1)
			}
		}
	case ast.KindMappedType:
		mt := node.AsMappedTypeNode()
		if mt.TypeParameter != nil {
			constraint := mt.TypeParameter.AsTypeParameterDeclaration().Constraint
			if constraint != nil && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
				addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
				removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken
				innerNode := constraint.AsTypeOperatorNode().Type
				if addOpt || removeOpt {
					innerT := c.resolveTypeNode(innerNode, subst, depth+1)
					if elems, _, isTup := types.ParseTupleOrEmpty(innerT); isTup {
						mask := make([]bool, len(elems))
						if addOpt {
							for i := range mask {
								mask[i] = true
							}
						}
						return mask
					}
					return nil
				}
				return c.extractTupleOptMask(innerNode, subst, optSubst, depth+1)
			}
		}
	}
	return nil
}

func (c *hirCompiler) extractTupleOptUnion(node *ast.Node, subst map[string]string, optSubst map[string][]bool, unionSubst map[string][]tupleOptEntry, depth int) []tupleOptEntry {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindUnionType:
		uNodes := node.AsUnionTypeNode().Types.Nodes
		var out []tupleOptEntry
		hasAnyTupleMask := false
		for _, arm := range uNodes {
			if sub := c.extractTupleOptUnion(arm, subst, optSubst, unionSubst, depth+1); len(sub) > 0 {
				for _, e := range sub {
					if e.mask != nil {
						hasAnyTupleMask = true
					}
					out = append(out, e)
				}
				continue
			}
			armT := c.resolveTypeNode(arm, subst, depth+1)
			m := c.extractTupleOptMask(arm, subst, optSubst, depth+1)
			if m != nil {
				hasAnyTupleMask = true
			}
			out = append(out, tupleOptEntry{armType: armT, mask: m})
		}
		if hasAnyTupleMask {
			return out
		}
		return nil
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := schema.EntityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && unionSubst != nil {
			if ents, ok := unionSubst[refName]; ok {
				return ents
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch refName {
			case "Readonly":
				if sub := c.extractTupleOptUnion(tr.TypeArguments.Nodes[0], subst, optSubst, unionSubst, depth+1); len(sub) > 0 {
					out := make([]tupleOptEntry, len(sub))
					for i, ent := range sub {
						out[i] = tupleOptEntry{armType: c.makeReadonlyType(ent.armType, 0), mask: ent.mask}
					}
					return out
				}
				return nil
			case "Partial", "Required":
				isP := refName == "Partial"
				sub := c.extractTupleOptUnion(tr.TypeArguments.Nodes[0], subst, optSubst, unionSubst, depth+1)
				if len(sub) == 0 {
					innerT := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
					if arms := types.SplitUnionTopLevel(innerT); len(arms) > 1 {
						hasTup := false
						for _, arm := range arms {
							if elems, _, isTup := types.ParseTupleOrEmpty(arm); isTup && len(elems) > 0 {
								hasTup = true
								sub = append(sub, tupleOptEntry{armType: arm, mask: make([]bool, len(elems))})
							} else {
								sub = append(sub, tupleOptEntry{armType: arm})
							}
						}
						if !hasTup {
							sub = nil
						}
					}
				}
				if len(sub) > 0 {
					out := make([]tupleOptEntry, 0, len(sub))
					for _, ent := range sub {
						if elems, isRO, isTup := types.ParseTupleOrEmpty(ent.armType); isTup && len(elems) > 0 {
							mapped := make([]string, len(elems))
							newMask := make([]bool, len(elems))
							for i, el := range elems {
								if isP {
									mapped[i] = types.AddUndefinedUnion(el)
									newMask[i] = true
								} else if i < len(ent.mask) && ent.mask[i] {
									mapped[i] = removeUndefinedUnion(el)
								} else {
									mapped[i] = el
								}
							}
							res := "[" + strings.Join(mapped, ",") + "]"
							if isRO {
								res = "ro:" + res
							}
							out = append(out, tupleOptEntry{armType: res, mask: newMask})
						} else if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
							out = append(out, tupleOptEntry{armType: ent.armType})
						} else if mapped, okM := c.makePartialOrRequiredType(ent.armType, isP, nil, subst, depth+1); okM {
							out = append(out, tupleOptEntry{armType: mapped})
						} else {
							out = append(out, tupleOptEntry{armType: ent.armType})
						}
					}
					return out
				}
				return nil
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childOpt := map[string][]bool{}
				childUnion := map[string][]tupleOptEntry{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractTupleOptMask(rawArg, subst, optSubst, depth+1); m != nil {
								childOpt[tpName] = m
							}
							if u := c.extractTupleOptUnion(rawArg, subst, optSubst, unionSubst, depth+1); len(u) > 0 {
								childUnion[tpName] = u
							}
						}
					}
				}
				return c.extractTupleOptUnion(ad.Type, childSubst, childOpt, childUnion, depth+1)
			}
		}
	case ast.KindMappedType:
		mt := node.AsMappedTypeNode()
		if mt.TypeParameter != nil && mt.NameType == nil {
			tp := mt.TypeParameter.AsTypeParameterDeclaration()
			constraint := tp.Constraint
			for constraint != nil && constraint.Kind == ast.KindParenthesizedType {
				constraint = constraint.AsParenthesizedTypeNode().Type
			}
			if constraint != nil && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
				addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
				removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken
				addRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken
				removeRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind == ast.KindMinusToken
				innerNode := constraint.AsTypeOperatorNode().Type
				for innerNode != nil && innerNode.Kind == ast.KindParenthesizedType {
					innerNode = innerNode.AsParenthesizedTypeNode().Type
				}
				sub := c.extractTupleOptUnion(innerNode, subst, optSubst, unionSubst, depth+1)
				if len(sub) == 0 && (addOpt || removeOpt || addRO || removeRO) {
					innerT := c.resolveTypeNode(innerNode, subst, depth+1)
					if arms := types.SplitUnionTopLevel(innerT); len(arms) > 1 {
						hasTup := false
						for _, arm := range arms {
							if elems, _, isTup := types.ParseTupleOrEmpty(arm); isTup && len(elems) > 0 {
								hasTup = true
								sub = append(sub, tupleOptEntry{armType: arm, mask: make([]bool, len(elems))})
							} else {
								sub = append(sub, tupleOptEntry{armType: arm})
							}
						}
						if !hasTup {
							sub = nil
						}
					}
				}
				if len(sub) > 0 {
					kpName := ""
					if tp.Name() != nil {
						kpName = tp.Name().Text()
					}
					innerParam := ""
					if innerNode != nil && innerNode.Kind == ast.KindTypeReference {
						itr := innerNode.AsTypeReferenceNode()
						if itr.TypeArguments == nil || len(itr.TypeArguments.Nodes) == 0 {
							innerParam = schema.EntityNameText(itr.TypeName)
						}
					}
					isIdentityVal := false
					if mt.Type != nil && kpName != "" && innerParam != "" {
						vn := mt.Type
						for vn != nil && vn.Kind == ast.KindParenthesizedType {
							vn = vn.AsParenthesizedTypeNode().Type
						}
						if vn != nil && vn.Kind == ast.KindIndexedAccessType {
							ia := vn.AsIndexedAccessTypeNode()
							obj, idx := ia.ObjectType, ia.IndexType
							for obj != nil && obj.Kind == ast.KindParenthesizedType {
								obj = obj.AsParenthesizedTypeNode().Type
							}
							for idx != nil && idx.Kind == ast.KindParenthesizedType {
								idx = idx.AsParenthesizedTypeNode().Type
							}
							if obj != nil && idx != nil && obj.Kind == ast.KindTypeReference && idx.Kind == ast.KindTypeReference {
								otr, itr := obj.AsTypeReferenceNode(), idx.AsTypeReferenceNode()
								if (otr.TypeArguments == nil || len(otr.TypeArguments.Nodes) == 0) &&
									(itr.TypeArguments == nil || len(itr.TypeArguments.Nodes) == 0) &&
									schema.EntityNameText(otr.TypeName) == innerParam && schema.EntityNameText(itr.TypeName) == kpName {
									isIdentityVal = true
								}
							}
						}
					}
					out := make([]tupleOptEntry, 0, len(sub))
					for _, ent := range sub {
						if elems, isRO, isTup := types.ParseTupleOrEmpty(ent.armType); isTup && len(elems) > 0 {
							newMask := make([]bool, len(elems))
							if addOpt {
								for i := range newMask {
									newMask[i] = true
								}
							} else if !removeOpt {
								for i := 0; i < len(newMask) && i < len(ent.mask); i++ {
									newMask[i] = ent.mask[i]
								}
							}
							if isIdentityVal {
								mapped := make([]string, len(elems))
								for i, el := range elems {
									if addOpt {
										mapped[i] = types.AddUndefinedUnion(el)
									} else if removeOpt && i < len(ent.mask) && ent.mask[i] {
										mapped[i] = removeUndefinedUnion(el)
									} else {
										mapped[i] = el
									}
								}
								outRO := isRO
								if addRO {
									outRO = true
								} else if removeRO {
									outRO = false
								}
								res := "[" + strings.Join(mapped, ",") + "]"
								if outRO {
									res = "ro:" + res
								}
								out = append(out, tupleOptEntry{armType: res, mask: newMask})
							} else if innerParam != "" {
								armSubst := map[string]string{}
								for k, v := range subst {
									armSubst[k] = v
								}
								armSubst[innerParam] = ent.armType
								prevOpt, prevUnion := c.activeTupleOptSubst, c.activeTupleOptUnion
								armOpt := map[string][]bool{}
								for k, v := range prevOpt {
									armOpt[k] = v
								}
								if ent.mask != nil {
									armOpt[innerParam] = ent.mask
								}
								c.activeTupleOptSubst = armOpt
								c.activeTupleOptUnion = nil
								res := c.resolveMappedType(mt, armSubst, depth+1)
								c.activeTupleOptSubst = prevOpt
								c.activeTupleOptUnion = prevUnion
								if res != "" && res != "never" {
									out = append(out, tupleOptEntry{armType: res, mask: newMask})
								}
							}
						} else {
							armT := ent.armType
							if armT != "null" && armT != "undefined" && armT != "never" && armT != "void" {
								if isIdentityVal {
									if addOpt {
										if mapped, okM := c.makePartialOrRequiredType(armT, true, nil, subst, depth+1); okM {
											armT = mapped
										}
									} else if removeOpt {
										if mapped, okM := c.makePartialOrRequiredType(armT, false, nil, subst, depth+1); okM {
											armT = mapped
										}
									}
									if addRO {
										armT = c.makeReadonlyType(armT, 0)
									} else if removeRO {
										if base := c.readonlyViewBase[armT]; base != "" {
											armT = base
										}
									}
								} else if innerParam != "" {
									armSubst := map[string]string{}
									for k, v := range subst {
										armSubst[k] = v
									}
									armSubst[innerParam] = armT
									if res := c.resolveMappedType(mt, armSubst, depth+1); res != "" && res != "never" {
										armT = res
									}
								}
							}
							out = append(out, tupleOptEntry{armType: armT})
						}
					}
					return out
				}
			}
		}
	}
	return nil
}

func (c *hirCompiler) resolvePickOrOmitType(srcType string, keys map[string]bool, isOmit bool) (string, bool) {
	arms := types.SplitUnionTopLevel(srcType)
	if len(arms) == 0 {
		return "", false
	}
	tds := make([]*schema.TypeDecl, 0, len(arms))
	for _, arm := range arms {
		td := c.typeByID[arm]
		if td == nil {
			return "", false
		}
		c.ensureTypePopulated(td)
		tds = append(tds, td)
	}
	pickSingle := func(td *schema.TypeDecl, filter map[string]bool, omit bool) string {
		var fields []schema.Field
		var methods []schema.MethodSlot
		fieldLits := map[string][]string{}
		for _, f := range td.Fields {
			want := filter[f.Name]
			if omit {
				want = !want
			}
			if want {
				fields = append(fields, schema.Field{Name: f.Name, Type: f.Type, Readonly: f.Readonly, Optional: f.Optional})
				if !c.typeFieldHasNonLit[td.ID][f.Name] {
					if lset := c.typeFieldLiterals[td.ID][f.Name]; len(lset) > 0 {
						var tags []string
						for tg := range lset {
							tags = append(tags, tg)
						}
						sort.Strings(tags)
						fieldLits[f.Name] = tags
					}
				}
			}
		}
		for _, m := range td.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
				continue
			}
			want := filter[m.Name]
			if omit {
				want = !want
			}
			if want {
				ps, rt := c.resolveMethodSlotSig(m)
				methods = append(methods, schema.MethodSlot{
					Name:       m.Name,
					Kind:       m.Kind,
					Optional:   m.Optional,
					ParamTypes: ps,
					ReturnType: rt,
				})
			}
		}
		if len(fields) > 0 || len(methods) > 0 {
			id := c.internStructLitWithMethods(fields, methods)
			c.recordTypeFieldLiterals(id, fields, fieldLits)
			return id
		}
		return c.emptyObjectTypeID()
	}
	if len(tds) == 1 {
		return pickSingle(tds[0], keys, isOmit), true
	}
	hasInstanceMember := func(td *schema.TypeDecl, name string) bool {
		if schema.FindFieldIndex(td, name) >= 0 {
			return true
		}
		for _, m := range td.Methods {
			if m.Name == name && (m.Kind == "method" || m.Kind == "getter" || m.Kind == "setter") {
				return true
			}
		}
		return false
	}
	var orderedNames []string
	seenName := map[string]bool{}
	for _, f := range tds[0].Fields {
		if !seenName[f.Name] {
			seenName[f.Name] = true
			orderedNames = append(orderedNames, f.Name)
		}
	}
	for _, m := range tds[0].Methods {
		if (m.Kind == "method" || m.Kind == "getter" || m.Kind == "setter") && !seenName[m.Name] {
			seenName[m.Name] = true
			orderedNames = append(orderedNames, m.Name)
		}
	}
	var selectedNames []string
	selectedSet := map[string]bool{}
	for _, name := range orderedNames {
		want := keys[name]
		if isOmit {
			want = !want
		}
		if !want {
			continue
		}
		inAll := true
		for _, td := range tds[1:] {
			if !hasInstanceMember(td, name) {
				inAll = false
				break
			}
		}
		if inAll {
			selectedNames = append(selectedNames, name)
			selectedSet[name] = true
		}
	}
	var fields []schema.Field
	var methods []schema.MethodSlot
	fieldLits := map[string][]string{}
	needDistribute := false
	for _, name := range selectedNames {
		allMethod := true
		anyMethod := false
		sameParams := true
		anyMethodOpt := false
		var firstParams []string
		var methodRets []string
		allGetterOnly := true
		allSetter := true
		anySetter := false
		anyField := false
		anyAccessor := false
		var getterRets []string
		var setterParam string
		sameSetterParam := true
		var fieldTypes []string
		anyRO := false
		anyOpt := false
		litUnion := map[string]bool{}
		allHaveLit := true
		for i, td := range tds {
			fIdx := schema.FindFieldIndex(td, name)
			mSlot := c.findMethod(td, name, "method")
			gSlot := c.findMethod(td, name, "getter")
			sSlot := c.findMethod(td, name, "setter")
			if mSlot != nil {
				anyMethod = true
				allGetterOnly = false
				allSetter = false
				allHaveLit = false
				ps, rt := c.resolveMethodSlotSig(*mSlot)
				if i == 0 {
					firstParams = ps
				} else if !slices.Equal(firstParams, ps) {
					sameParams = false
				}
				if mSlot.Optional {
					anyMethodOpt = true
					anyOpt = true
				}
				methodRets = append(methodRets, rt)
				sigT := types.FormatFnSigType(ps, rt)
				if mSlot.Optional {
					sigT = types.AddUndefinedUnion(sigT)
				}
				fieldTypes = append(fieldTypes, sigT)
			} else {
				allMethod = false
				if fIdx >= 0 {
					anyField = true
					allGetterOnly = false
					allSetter = false
					f := td.Fields[fIdx]
					fieldTypes = append(fieldTypes, f.Type)
					if f.Readonly {
						anyRO = true
					}
					if f.Optional {
						anyOpt = true
					}
					if c.typeFieldHasNonLit[td.ID][name] || len(c.typeFieldLiterals[td.ID][name]) == 0 {
						allHaveLit = false
					} else {
						for tg := range c.typeFieldLiterals[td.ID][name] {
							litUnion[tg] = true
						}
					}
				} else {
					allHaveLit = false
					if gSlot != nil || sSlot != nil {
						anyAccessor = true
					}
					if gSlot != nil {
						_, rt := c.resolveMethodSlotSig(*gSlot)
						getterRets = append(getterRets, rt)
						fieldTypes = append(fieldTypes, rt)
					} else {
						allGetterOnly = false
						if sSlot != nil {
							needDistribute = true
						}
					}
					if sSlot != nil {
						anySetter = true
						ps, _ := c.resolveMethodSlotSig(*sSlot)
						if len(ps) > 0 {
							if i == 0 {
								setterParam = ps[0]
							} else if setterParam != ps[0] {
								sameSetterParam = false
							}
						} else {
							allSetter = false
						}
					} else {
						allSetter = false
						anyRO = true
					}
				}
			}
		}
		if needDistribute || (anyMethod && (!allMethod || !sameParams)) || (anyField && anyAccessor) || (anySetter && (!allSetter || !sameSetterParam)) {
			needDistribute = true
			break
		}
		if allMethod && sameParams {
			methods = append(methods, schema.MethodSlot{
				Name:       name,
				Kind:       "method",
				Optional:   anyMethodOpt,
				ParamTypes: firstParams,
				ReturnType: types.CanonicalUnion(methodRets),
			})
		} else if allGetterOnly && len(getterRets) == len(tds) {
			methods = append(methods, schema.MethodSlot{
				Name:       name,
				Kind:       "getter",
				ReturnType: types.CanonicalUnion(getterRets),
			})
			if allSetter && sameSetterParam && setterParam != "" {
				methods = append(methods, schema.MethodSlot{
					Name:       name,
					Kind:       "setter",
					ParamTypes: []string{setterParam},
					ReturnType: "void",
				})
			}
		} else if len(fieldTypes) > 0 {
			fields = append(fields, schema.Field{
				Name:     name,
				Type:     types.CanonicalUnion(fieldTypes),
				Readonly: anyRO,
				Optional: anyOpt,
			})
			if allHaveLit && len(litUnion) > 0 {
				var tags []string
				for tg := range litUnion {
					tags = append(tags, tg)
				}
				sort.Strings(tags)
				fieldLits[name] = tags
			}
		}
	}
	if needDistribute {
		outArms := make([]string, 0, len(tds))
		for _, td := range tds {
			outArms = append(outArms, pickSingle(td, selectedSet, false))
		}
		return types.CanonicalUnion(outArms), true
	}
	if len(fields) > 0 || len(methods) > 0 {
		id := c.internStructLitWithMethods(fields, methods)
		c.recordTypeFieldLiterals(id, fields, fieldLits)
		return id, true
	}
	return c.emptyObjectTypeID(), true
}

func (c *hirCompiler) extractFnOptParamMask(node *ast.Node, subst map[string]string, fnOptSubst map[string][]bool, depth int) []bool {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindFunctionType:
		ft := node.AsFunctionTypeNode()
		ftParams := schema.RuntimeParamNodes(ft.Parameters)
		mask := make([]bool, 0, len(ftParams))
		for _, p := range ftParams {
			pd := p.AsParameterDeclaration()
			if pd.DotDotDotToken != nil {
				break
			}
			mask = append(mask, pd.QuestionToken != nil || pd.Initializer != nil)
		}
		return mask
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := schema.EntityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && fnOptSubst != nil {
			if m, ok := fnOptSubst[refName]; ok {
				return m
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childFnOpt := map[string][]bool{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractFnOptParamMask(rawArg, subst, fnOptSubst, depth+1); m != nil {
								childFnOpt[tpName] = m
							}
						}
					}
				}
				return c.extractFnOptParamMask(ad.Type, childSubst, childFnOpt, depth+1)
			}
		}
	}
	return nil
}

func (c *hirCompiler) resolveMethodSlotSig(m schema.MethodSlot) ([]string, string) {
	if fn := c.fnByID[m.FunctionID]; fn != nil {
		var ps []string
		for i := 1; i < len(fn.Params); i++ {
			ps = append(ps, fn.Params[i].Type)
		}
		return ps, c.ensureFunctionReturnType(fn)
	}
	return m.ParamTypes, m.ReturnType
}
