// SPDX-License-Identifier: Apache-2.0
// Named type symbol resolution, keyof extraction, and infer-node scanning.
package hir

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) resolveNamedTypeSym(sym *ast.Symbol, typeArgs []string, taList *ast.NodeList, subst map[string]string, depth int) (string, bool) {
	if sym == nil {
		return "", false
	}
	aliasDecl, ok := c.typeAliases[sym]
	if !ok {
		for _, d := range sym.Declarations {
			if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
				if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !prelude.IsPath(dsf.FileName()) {
					aliasDecl, ok = d, true
					break
				}
			}
		}
	}
	if ok {
		ad := aliasDecl.AsTypeAliasDeclaration()
		childSubst := map[string]string{}
		isLocalAlias := aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock
		if isLocalAlias {
			for k, v := range subst {
				childSubst[k] = v
			}
		}
		var filled []string
		childLitSubst := map[string][]string{}
		if isLocalAlias && len(c.activeLitSubst) > 0 {
			for k, v := range c.activeLitSubst {
				childLitSubst[k] = v
			}
		}
		childNodeSubst := map[string]typeNodeBinding{}
		if isLocalAlias && len(c.activeTypeNodeSubst) > 0 {
			for k, v := range c.activeTypeNodeSubst {
				childNodeSubst[k] = v
			}
		}
		childTupleOptSubst := map[string][]bool{}
		if isLocalAlias && len(c.activeTupleOptSubst) > 0 {
			for k, v := range c.activeTupleOptSubst {
				childTupleOptSubst[k] = v
			}
		}
		childTupleOptUnion := map[string][]tupleOptEntry{}
		if isLocalAlias && len(c.activeTupleOptUnion) > 0 {
			for k, v := range c.activeTupleOptUnion {
				childTupleOptUnion[k] = v
			}
		}
		childFnOptSubst := map[string][]bool{}
		if isLocalAlias && len(c.activeFnOptParamSubst) > 0 {
			for k, v := range c.activeFnOptParamSubst {
				childFnOptSubst[k] = v
			}
		}
		if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
			filled, _ = c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
			for i, tp := range ad.TypeParameters.Nodes {
				if tp.Name() == nil {
					continue
				}
				tpName := tp.Name().Text()
				if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
					childSubst[tpName] = filled[i]
				}
				var rawArg *ast.Node
				if taList != nil && i < len(taList.Nodes) {
					rawArg = taList.Nodes[i]
				} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
					rawArg = def
				}
				if rawArg != nil {
					childNodeSubst[tpName] = typeNodeBinding{
						node:  rawArg,
						subst: subst,
						lit:   c.activeLitSubst,
						nodes: c.activeTypeNodeSubst,
					}
					if tags, okLit := c.extractTypeNodeLiteralTags(rawArg, c.activeLitSubst, 0); okLit && len(tags) > 0 {
						childLitSubst[tpName] = tags
					}
					if mask := c.extractTupleOptMask(rawArg, subst, c.activeTupleOptSubst, 0); mask != nil {
						childTupleOptSubst[tpName] = mask
					}
					if ents := c.extractTupleOptUnion(rawArg, subst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(ents) > 0 {
						childTupleOptUnion[tpName] = ents
					}
					if fnMask := c.extractFnOptParamMask(rawArg, subst, c.activeFnOptParamSubst, 0); fnMask != nil {
						childFnOptSubst[tpName] = fnMask
					}
				}
			}
		}
		var keyParts []string
		keyParts = append(keyParts, fmt.Sprintf("%p", aliasDecl))
		keyParts = append(keyParts, filled...)
		if len(childLitSubst) > 0 {
			var lks []string
			for k := range childLitSubst {
				lks = append(lks, k)
			}
			sort.Strings(lks)
			for _, k := range lks {
				keyParts = append(keyParts, "lit:"+k+"="+strings.Join(childLitSubst[k], "|"))
			}
		}
		if len(childNodeSubst) > 0 {
			var nks []string
			for k := range childNodeSubst {
				nks = append(nks, k)
			}
			sort.Strings(nks)
			for _, k := range nks {
				b := childNodeSubst[k]
				if c.typeNodeHasNumericLiteral(b.node, b.nodes, 0) {
					keyParts = append(keyParts, "node:"+k+"="+c.serializeTypeNodeWithSubst(b.node, b.subst, b.lit, b.nodes, 0))
				}
			}
		}
		if len(childTupleOptSubst) > 0 {
			var tks []string
			for k := range childTupleOptSubst {
				tks = append(tks, k)
			}
			sort.Strings(tks)
			for _, k := range tks {
				keyParts = append(keyParts, "topt:"+k+"="+formatTupleOptMask(childTupleOptSubst[k]))
			}
		}
		if len(childTupleOptUnion) > 0 {
			var uks []string
			for k := range childTupleOptUnion {
				uks = append(uks, k)
			}
			sort.Strings(uks)
			for _, k := range uks {
				var ep []string
				for _, ent := range childTupleOptUnion[k] {
					ep = append(ep, ent.armType+"="+formatTupleOptMask(ent.mask))
				}
				keyParts = append(keyParts, "toptu:"+k+"="+strings.Join(ep, "|"))
			}
		}
		if len(childFnOptSubst) > 0 {
			var fks []string
			for k := range childFnOptSubst {
				fks = append(fks, k)
			}
			sort.Strings(fks)
			for _, k := range fks {
				keyParts = append(keyParts, "fnopt:"+k+"="+formatTupleOptMask(childFnOptSubst[k]))
			}
		}
		prevLitSubst := c.activeLitSubst
		c.activeLitSubst = childLitSubst
		defer func() { c.activeLitSubst = prevLitSubst }()
		prevNodeSubst := c.activeTypeNodeSubst
		c.activeTypeNodeSubst = childNodeSubst
		defer func() { c.activeTypeNodeSubst = prevNodeSubst }()
		prevTupleOptSubst := c.activeTupleOptSubst
		c.activeTupleOptSubst = childTupleOptSubst
		defer func() { c.activeTupleOptSubst = prevTupleOptSubst }()
		prevTupleOptUnion := c.activeTupleOptUnion
		c.activeTupleOptUnion = childTupleOptUnion
		defer func() { c.activeTupleOptUnion = prevTupleOptUnion }()
		prevFnOptSubst := c.activeFnOptParamSubst
		c.activeFnOptParamSubst = childFnOptSubst
		defer func() { c.activeFnOptParamSubst = prevFnOptSubst }()
		if isLocalAlias && len(subst) > 0 {
			var sk []string
			for k := range subst {
				sk = append(sk, k)
			}
			sort.Strings(sk)
			for _, k := range sk {
				keyParts = append(keyParts, k+"="+subst[k])
			}
		}
		aliasKey := strings.Join(keyParts, "\x00")
		if cached, ok := c.aliasCache[aliasKey]; ok {
			return cached, true
		}
		if activeID, ok := c.aliasActive[aliasKey]; ok {
			c.aliasActiveHit[aliasKey] = true
			return activeID, true
		}
		if c.aliasSymActiveCount[sym] >= 16 {
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("recursive type alias '%s' exceeded maximum polymorphic instantiation depth (16)", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
			return "unknown", true
		}
		c.aliasSymActiveCount[sym]++
		defer func() { c.aliasSymActiveCount[sym]-- }()

		aliasID, specName := c.aliasCanonicalID(aliasDecl, filled)
		if isLocalAlias && len(subst) > 0 {
			aliasID += "__" + sha256Prefixed("tsfg.local-alias.v1\x00", aliasKey)[7:15]
		}
		if c.isRecursiveTypeAlias(sym) && c.aliasBodyIsObjectLike(ad.Type, map[*ast.Symbol]bool{sym: true}) {
			if existingTD := c.typeByID[aliasID]; existingTD != nil {
				c.aliasCache[aliasKey] = existingTD.ID
				return existingTD.ID, true
			}
			declSF := ast.GetSourceFileOfNode(aliasDecl)
			fileName := ""
			if declSF != nil {
				fileName = declSF.FileName()
			}
			td := &schema.TypeDecl{
				ID:         aliasID,
				Name:       specName,
				Kind:       "interface",
				ModulePath: fileName,
				Span:       schema.NodeSpan(declSF, aliasDecl),
			}
			c.typeByID[aliasID] = td
			c.classDeclByTypeID[aliasID] = aliasDecl
			c.classTypeSubst[aliasID] = childSubst
			c.populatingType[aliasID] = true
			c.types = append(c.types, td)
			c.aliasCache[aliasKey] = aliasID
			c.aliasActive[aliasKey] = aliasID
			beforeBodyTypes := len(c.types)
			bodyID := c.resolveTypeNode(ad.Type, childSubst, depth+1)
			delete(c.aliasActive, aliasKey)
			delete(c.aliasActiveHit, aliasKey)
			if bodyTD := c.typeByID[bodyID]; bodyTD != nil && bodyTD.ID != td.ID {
				c.ensureTypePopulated(bodyTD)
				td.Fields = append([]schema.Field(nil), bodyTD.Fields...)
				td.Methods = append([]schema.MethodSlot(nil), bodyTD.Methods...)
				if ov := c.structLitOpenVal[bodyTD.ID]; ov != "" {
					c.structLitOpenVal[td.ID] = ov
				}
				if strings.HasPrefix(bodyID, "ro:") || c.readonlyViewBase[bodyID] != "" {
					allFieldsRO := true
					for _, f := range td.Fields {
						if !f.Readonly {
							allFieldsRO = false
							break
						}
					}
					if allFieldsRO {
						c.readonlyViewBase[td.ID] = td.ID
					}
				}
				if g := c.readonlyGuardedMembers[bodyID]; len(g) > 0 {
					c.readonlyGuardedMembers[td.ID] = g
				}
				c.copyTypeFieldLiterals(td.ID, bodyTD.ID)
				// Prune all unreferenced scratch `struct_lit`s created while populating this recursive alias
				// (including both outer `bodyTD` and inner mutable scratch structs from `Readonly<{...}>`).
				c.pruneUnreferencedScratchStructLits(td, beforeBodyTypes)
				computeAliasLayoutHash(td)
			}
			delete(c.populatingType, aliasID)
			c.populatedType[aliasID] = true
			if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
				c.populateReadonlyView(roTD, td)
			}
			c.flushPendingMappedTypes(td.ID)
			return aliasID, true
		}
		// Materialize anonymous object-like union arms of recursive union aliases (e.g. `type Node = { val: i32; next: Node } | null`
		// or `type Node = { inner: { back: Node }; v: i32 } | null`) as nominal `alias:<file>:<Name>$<armIdx>` types BEFORE
		// resolving their bodies so nested `struct_lit`s immediately hash against the final canonical union with zero stale IDs!
		unwrappedAliasType := ad.Type
		for unwrappedAliasType != nil && unwrappedAliasType.Kind == ast.KindParenthesizedType {
			unwrappedAliasType = unwrappedAliasType.AsParenthesizedTypeNode().Type
		}
		if c.isRecursiveTypeAlias(sym) && unwrappedAliasType != nil && unwrappedAliasType.Kind == ast.KindUnionType {
			uNodes := unwrappedAliasType.AsUnionTypeNode().Types.Nodes
			hasAnonObjArm := false
			for _, uArm := range uNodes {
				if isAnonObjectLikeTypeNode(uArm) {
					hasAnonObjArm = true
					break
				}
			}
			if hasAnonObjArm {
				type pendingArm struct {
					td      *schema.TypeDecl
					armNode *ast.Node
				}
				var armParts []string
				var pending []pendingArm
				declSF := ast.GetSourceFileOfNode(aliasDecl)
				fileName := ""
				if declSF != nil {
					fileName = declSF.FileName()
				}
				c.aliasActive[aliasKey] = aliasID
				delete(c.aliasActiveHit, aliasKey)
				nonObjFailed := false
				for i, uArm := range uNodes {
					if isAnonObjectLikeTypeNode(uArm) {
						armID := fmt.Sprintf("%s$%d", aliasID, i)
						armName := fmt.Sprintf("%s$%d", specName, i)
						if existing := c.typeByID[armID]; existing != nil {
							armParts = append(armParts, existing.ID)
						} else {
							armTD := &schema.TypeDecl{
								ID:         armID,
								Name:       armName,
								Kind:       "interface",
								ModulePath: fileName,
								Span:       schema.NodeSpan(declSF, uArm),
							}
							c.typeByID[armID] = armTD
							c.classDeclByTypeID[armID] = aliasDecl
							c.classTypeSubst[armID] = childSubst
							c.populatingType[armID] = true
							c.types = append(c.types, armTD)
							armParts = append(armParts, armID)
							pending = append(pending, pendingArm{td: armTD, armNode: uArm})
						}
					} else {
						armRes := c.resolveTypeNode(uArm, childSubst, depth+1)
						if c.aliasActiveHit[aliasKey] && containsExactTypeToken(armRes, aliasID) {
							nonObjFailed = true
						}
						armParts = append(armParts, armRes)
					}
				}
				delete(c.aliasActive, aliasKey)
				delete(c.aliasActiveHit, aliasKey)
				if nonObjFailed {
					for _, pa := range pending {
						delete(c.populatingType, pa.td.ID)
					}
					c.addError("r01-unsupported-type", "r01-types", "types",
						fmt.Sprintf("non-object recursive type alias '%s' is unsupported in tsfg; wrap the recursive reference in a class, interface, or object type", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
					c.aliasCache[aliasKey] = "unknown"
					return "unknown", true
				}
				res := c.checkTypeStringBudget(types.CanonicalUnion(armParts), aliasDecl)
				c.aliasCache[aliasKey] = res
				for _, pa := range pending {
					beforeBodyTypes := len(c.types)
					bodyID := c.resolveTypeNode(pa.armNode, childSubst, depth+1)
					if bodyTD := c.typeByID[bodyID]; bodyTD != nil && bodyTD.ID != pa.td.ID {
						c.ensureTypePopulated(bodyTD)
						pa.td.Fields = append([]schema.Field(nil), bodyTD.Fields...)
						pa.td.Methods = append([]schema.MethodSlot(nil), bodyTD.Methods...)
						if ov := c.structLitOpenVal[bodyTD.ID]; ov != "" {
							c.structLitOpenVal[pa.td.ID] = ov
						}
						if strings.HasPrefix(bodyID, "ro:") || c.readonlyViewBase[bodyID] != "" {
							allFieldsRO := true
							for _, f := range pa.td.Fields {
								if !f.Readonly {
									allFieldsRO = false
									break
								}
							}
							if allFieldsRO {
								c.readonlyViewBase[pa.td.ID] = pa.td.ID
							}
						}
						if g := c.readonlyGuardedMembers[bodyID]; len(g) > 0 {
							c.readonlyGuardedMembers[pa.td.ID] = g
						}
						c.copyTypeFieldLiterals(pa.td.ID, bodyTD.ID)
						c.pruneUnreferencedScratchStructLits(pa.td, beforeBodyTypes)
						computeAliasLayoutHash(pa.td)
					}
					delete(c.populatingType, pa.td.ID)
					c.populatedType[pa.td.ID] = true
					if roTD := c.typeByID["ro:"+pa.td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
						c.populateReadonlyView(roTD, pa.td)
					}
					c.flushPendingMappedTypes(pa.td.ID)
				}
				return res, true
			}
		}
		typesStart := len(c.types)
		c.aliasActive[aliasKey] = aliasID
		delete(c.aliasActiveHit, aliasKey)
		res := c.resolveTypeNode(ad.Type, childSubst, depth+1)
		wasCycleHit := c.aliasActiveHit[aliasKey]
		delete(c.aliasActive, aliasKey)
		delete(c.aliasActiveHit, aliasKey)
		res = c.checkTypeStringBudget(res, aliasDecl)
		if wasCycleHit && containsExactTypeToken(res, aliasID) {
			c.addError("r01-unsupported-type", "r01-types", "types",
				fmt.Sprintf("non-object recursive type alias '%s' is unsupported in tsfg; wrap the recursive reference in a class, interface, or object type", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
			c.aliasCache[aliasKey] = "unknown"
			return "unknown", true
		}
		c.aliasCache[aliasKey] = res
		if wasCycleHit && res != "" && res != aliasID && len(c.types) > typesStart {
			replaceTypeRef := func(t string) string {
				if !containsExactTypeToken(t, aliasID) {
					return t
				}
				replaced := replaceExactTypeToken(t, aliasID, res)
				if parts := types.SplitUnionTopLevel(replaced); len(parts) > 1 {
					return types.CanonicalUnion(parts)
				}
				return replaced
			}
			for _, nt := range c.types[typesStart:] {
				for fi := range nt.Fields {
					nt.Fields[fi].Type = replaceTypeRef(nt.Fields[fi].Type)
				}
				for mi := range nt.Methods {
					for pi := range nt.Methods[mi].ParamTypes {
						nt.Methods[mi].ParamTypes[pi] = replaceTypeRef(nt.Methods[mi].ParamTypes[pi])
					}
					nt.Methods[mi].ReturnType = replaceTypeRef(nt.Methods[mi].ReturnType)
				}
			}
			// Fixed-point re-hash/re-intern any modified `struct_lit`s in `c.types[typesStart:]`
			// so nested anonymous structs always converge to their canonical ID and LayoutHash.
			maxIters := len(c.types[typesStart:]) + 4
			for iter := 0; iter < maxIters; iter++ {
				rehashed := false
				for i := typesStart; i < len(c.types); i++ {
					nt := c.types[i]
					if strings.HasPrefix(nt.ID, "alias:") {
						computeAliasLayoutHash(nt)
						continue
					}
					if nt.Kind != "struct_lit" {
						continue
					}
					openVal := c.structLitOpenVal[nt.ID]
					newKey := computeStructLitKey(nt.Fields, nt.Methods, openVal)
					newID := fmt.Sprintf("struct_lit:%s", sha256Prefixed("tsfg.struct_lit.v1\x00", newKey)[7:19])
					nt.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", newKey)
					if newID == nt.ID {
						c.structLits[newKey] = nt
						continue
					}
					oldID := nt.ID
					// Skip re-keying a directly self-referential struct_lit (would diverge under content hashing)
					selfRef := false
					for _, f := range nt.Fields {
						if containsExactTypeToken(f.Type, oldID) {
							selfRef = true
							break
						}
					}
					if selfRef {
						c.structLits[newKey] = nt
						continue
					}
					delete(c.typeByID, oldID)
					for sk, st := range c.structLits {
						if st == nt {
							delete(c.structLits, sk)
							break
						}
					}
					if openVal != "" {
						delete(c.structLitOpenVal, oldID)
						c.structLitOpenVal[newID] = openVal
					}
					existingTarget := c.typeByID[newID]
					if existingTarget == nil || existingTarget == nt {
						nt.ID = newID
						nt.Name = "__Struct_" + newID[11:]
						c.typeByID[newID] = nt
						c.structLits[newKey] = nt
					} else {
						c.types = append(c.types[:i], c.types[i+1:]...)
						i--
					}
					oldRoID := "ro:" + oldID
					newRoID := "ro:" + newID
					if roTD := c.typeByID[oldRoID]; roTD != nil {
						delete(c.typeByID, oldRoID)
						delete(c.readonlyViewBase, oldRoID)
						delete(c.populatedType, oldRoID)
						if openVal != "" {
							delete(c.structLitOpenVal, oldRoID)
							c.structLitOpenVal[newRoID] = openVal
						}
						if existingRo := c.typeByID[newRoID]; existingRo == nil || existingRo == roTD {
							roTD.ID = newRoID
							if baseTD := c.typeByID[newID]; baseTD != nil {
								roTD.Name = "Readonly<" + baseTD.Name + ">"
							}
							c.typeByID[newRoID] = roTD
							c.readonlyViewBase[newRoID] = newID
						} else {
							for ri := typesStart; ri < len(c.types); ri++ {
								if c.types[ri] == roTD {
									c.types = append(c.types[:ri], c.types[ri+1:]...)
									if ri <= i {
										i--
									}
									break
								}
							}
						}
					}
					for _, other := range c.types[typesStart:] {
						for fi := range other.Fields {
							other.Fields[fi].Type = replaceExactTypeToken(replaceExactTypeToken(other.Fields[fi].Type, oldID, newID), oldRoID, newRoID)
						}
						for mi := range other.Methods {
							for pi := range other.Methods[mi].ParamTypes {
								other.Methods[mi].ParamTypes[pi] = replaceExactTypeToken(replaceExactTypeToken(other.Methods[mi].ParamTypes[pi], oldID, newID), oldRoID, newRoID)
							}
							other.Methods[mi].ReturnType = replaceExactTypeToken(replaceExactTypeToken(other.Methods[mi].ReturnType, oldID, newID), oldRoID, newRoID)
						}
					}
					res = replaceExactTypeToken(replaceExactTypeToken(res, oldID, newID), oldRoID, newRoID)
					c.aliasCache[aliasKey] = res
					rehashed = true
				}
				if !rehashed {
					break
				}
			}
			for _, nt := range c.types[typesStart:] {
				if strings.HasPrefix(nt.ID, "alias:") {
					computeAliasLayoutHash(nt)
				} else if nt.Kind == "struct_lit" {
					newKey := computeStructLitKey(nt.Fields, nt.Methods, c.structLitOpenVal[nt.ID])
					nt.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", newKey)
					c.structLits[newKey] = nt
				} else if baseID := c.readonlyViewBase[nt.ID]; baseID != "" && baseID != nt.ID {
					if baseTD := c.typeByID[baseID]; baseTD != nil {
						delete(c.populatedType, nt.ID)
						c.populateReadonlyView(nt, baseTD)
					}
				}
			}
		}
		return res, true
	}
	if _, ok := c.enumDecls[sym]; ok {
		return c.enumBackingType(sym), true
	}
	if sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindEnumMember {
		if g, ok := c.globalDecls[sym]; ok {
			return c.ensureGlobalType(g), true
		}
		return enumMemberBackingType(c, c.check, sym.ValueDeclaration), true
	}
	if classDecl, ok := c.classDecls[sym]; ok {
		cd := classDecl.AsClassDeclaration()
		if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
			var chkArgs []*checker.Type
			if taList != nil {
				for _, ta := range taList.Nodes {
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
			}
			filled, filledChk := c.fillDefaultTypeArgs(cd.TypeParameters.Nodes, typeArgs, chkArgs, subst, nil)
			if len(filled) == len(cd.TypeParameters.Nodes) {
				childLitSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, taList, filledChk)
				resID := c.monomorphizeClass(sym, classDecl, filled, filledChk, childLitSubst)
				return resID, true
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID, true
		}
	}
	if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
		idDecl := ifaceDecl.AsInterfaceDeclaration()
		if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
			var chkArgs []*checker.Type
			if taList != nil {
				for _, ta := range taList.Nodes {
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
			}
			filled, filledChk := c.fillDefaultTypeArgs(idDecl.TypeParameters.Nodes, typeArgs, chkArgs, subst, nil)
			if len(filled) == len(idDecl.TypeParameters.Nodes) {
				childLitSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, taList, filledChk)
				resID := c.monomorphizeInterface(sym, ifaceDecl, filled, filledChk, childLitSubst)
				return resID, true
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID, true
		}
	}
	if td, ok := c.typeBySym[sym]; ok {
		return td.ID, true
	}
	return "", false
}

func (c *hirCompiler) extractHirTypeKeys(t string) (keys []string, fieldInfo map[string]schema.Field, methodInfo map[string]schema.MethodSlot, ok bool) {
	if t == "" || t == "unknown" || isSyntheticMtp(t) {
		return nil, nil, nil, false
	}
	if t == "never" {
		return nil, map[string]schema.Field{}, map[string]schema.MethodSlot{}, true
	}
	if parts := types.SplitUnionTopLevel(t); len(parts) > 1 {
		var common []string
		commonFields := map[string]schema.Field{}
		commonMethods := map[string]schema.MethodSlot{}
		for i, p := range parts {
			pKeys, pFields, pMethods, pOk := c.extractHirTypeKeys(p)
			if !pOk {
				return nil, nil, nil, false
			}
			if i == 0 {
				common = pKeys
				commonFields = pFields
				commonMethods = pMethods
				continue
			}
			pSet := map[string]bool{}
			for _, k := range pKeys {
				pSet[k] = true
			}
			var next []string
			for _, k := range common {
				if pSet[k] {
					next = append(next, k)
					if f1, ok1 := commonFields[k]; ok1 {
						if f2, ok2 := pFields[k]; ok2 {
							f1.Type = types.CanonicalUnion([]string{f1.Type, f2.Type})
							f1.Readonly = f1.Readonly || f2.Readonly
							f1.Optional = f1.Optional || f2.Optional
							commonFields[k] = f1
						}
					}
				} else {
					delete(commonFields, k)
					delete(commonMethods, k)
				}
			}
			common = next
		}
		return common, commonFields, commonMethods, true
	}
	td := c.typeByID[t]
	if td == nil {
		return nil, nil, nil, false
	}
	c.ensureTypePopulated(td)
	isROView := strings.HasPrefix(t, "ro:") || (c.readonlyViewBase[t] != "" && c.readonlyViewBase[t] != t)
	fieldInfo = map[string]schema.Field{}
	methodInfo = map[string]schema.MethodSlot{}
	seen := map[string]bool{}
	for _, f := range td.Fields {
		if !seen[f.Name] {
			seen[f.Name] = true
			keys = append(keys, f.Name)
		}
		fc := f
		if isROView {
			fc.Readonly = true
		}
		fieldInfo[f.Name] = fc
	}
	for _, m := range td.Methods {
		if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
			continue
		}
		if isROView && m.Kind == "setter" {
			continue
		}
		if !seen[m.Name] {
			seen[m.Name] = true
			keys = append(keys, m.Name)
		}
		if prev, exists := methodInfo[m.Name]; !exists || (prev.Kind == "setter" && m.Kind == "getter") {
			methodInfo[m.Name] = m
		}
	}
	return keys, fieldInfo, methodInfo, true
}

func (c *hirCompiler) resolveKeyOfType(targetNode *ast.Node, subst map[string]string, depth int) (string, bool) {
	if targetNode == nil || depth > 24 {
		return "", false
	}
	innerT := c.resolveTypeNode(targetNode, subst, depth+1)
	if innerT == "" || innerT == "unknown" || isSyntheticMtp(innerT) {
		return "", false
	}
	if keys, _, _, ok := c.extractHirTypeKeys(innerT); ok {
		if len(keys) == 0 {
			if td := c.typeByID[innerT]; td != nil && c.structLitOpenVal[td.ID] != "" {
				return "string", true
			}
			return "never", true
		}
		return "string", true
	}
	if elems := types.ParseTupleTypes(innerT); len(elems) > 0 {
		return "string", true
	}
	if _, ok := types.ExtractIndexableElem(innerT); ok {
		return "string", true
	}
	if k, _, ok := types.ParseTwoGenericArgs(innerT, "Record"); ok && k != "" {
		return k, true
	}
	return "", false
}

func (c *hirCompiler) hirTypeExtends(sub, sup string) bool {
	if sub == "" || sup == "" {
		return false
	}
	if sub == "never" || sup == "unknown" || sub == sup {
		return true
	}
	if sub == "null" || sub == "undefined" {
		return slices.Contains(types.SplitUnionTopLevel(sup), sub)
	}
	if sub == "unknown" {
		return sup == "unknown"
	}
	if subParts := types.SplitUnionTopLevel(sub); len(subParts) > 1 {
		for _, arm := range subParts {
			if !c.hirTypeExtends(arm, sup) {
				return false
			}
		}
		return true
	}
	if supParts := types.SplitUnionTopLevel(sup); len(supParts) > 1 {
		for _, arm := range supParts {
			if c.hirTypeExtends(sub, arm) {
				return true
			}
		}
		return false
	}
	if sup == "null" || sup == "undefined" || sup == "never" {
		return sub == sup
	}
	if prelude.ScalarTypes[sub] || prelude.ScalarTypes[sup] {
		return sub == sup
	}
	hadErr, _ := c.runSpeculative(func() {
		c.checkScalarCompat(sup, sub, nil, nil)
	})
	return !hadErr
}

func hasInferTypeNode(n *ast.Node) bool {
	if n == nil {
		return false
	}
	found := false
	var walk func(cur *ast.Node) bool
	walk = func(cur *ast.Node) bool {
		if cur == nil || found {
			return true
		}
		if cur.Kind == ast.KindInferType {
			found = true
			return true
		}
		cur.ForEachChild(walk)
		return found
	}
	walk(n)
	return found
}

type aliasNodeBinding struct {
	node *ast.Node
	env  map[string]aliasNodeBinding
}

func hasInferTypeNodeInEnv(n *ast.Node, aliasEnv map[string]aliasNodeBinding, depth int) bool {
	if n == nil || depth > 12 {
		return false
	}
	found := false
	var walk func(cur *ast.Node) bool
	walk = func(cur *ast.Node) bool {
		if cur == nil || found {
			return true
		}
		if cur.Kind == ast.KindInferType {
			found = true
			return true
		}
		if cur.Kind == ast.KindTypeReference && aliasEnv != nil {
			tr := cur.AsTypeReferenceNode()
			if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
				if b, ok := aliasEnv[schema.EntityNameText(tr.TypeName)]; ok && b.node != nil {
					if hasInferTypeNodeInEnv(b.node, b.env, depth+1) {
						found = true
						return true
					}
				}
			}
		}
		cur.ForEachChild(walk)
		return found
	}
	walk(n)
	return found
}

func extractArrayRestInferElemPat(n *ast.Node) (*ast.Node, bool) {
	for n != nil && n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
	}
	if n == nil {
		return nil, false
	}
	switch n.Kind {
	case ast.KindArrayType:
		return n.AsArrayTypeNode().ElementType, true
	case ast.KindTypeOperator:
		if n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			return extractArrayRestInferElemPat(n.AsTypeOperatorNode().Type)
		}
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		nm := schema.EntityNameText(tr.TypeName)
		if (nm == "Array" || nm == "ReadonlyArray") && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			return tr.TypeArguments.Nodes[0], true
		}
	}
	return nil, false
}
