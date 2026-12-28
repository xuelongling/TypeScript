// SPDX-License-Identifier: Apache-2.0
// Mapped types, indexed-access types, and checker-to-HIR type conversion.
package hir

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) resolveMappedType(mt *ast.MappedTypeNode, subst map[string]string, depth int) string {
	if mt == nil || mt.TypeParameter == nil || depth > 24 {
		return "unknown"
	}
	tp := mt.TypeParameter.AsTypeParameterDeclaration()
	if tp.Name() == nil || tp.Constraint == nil {
		return "unknown"
	}
	kpName := tp.Name().Text()
	constraint := tp.Constraint
	for constraint != nil && constraint.Kind == ast.KindParenthesizedType {
		constraint = constraint.AsParenthesizedTypeNode().Type
	}
	if constraint == nil {
		return "unknown"
	}

	addRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken
	removeRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind == ast.KindMinusToken
	addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
	removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken

	var keys []string
	var origFields map[string]schema.Field
	var origMethods map[string]schema.MethodSlot
	isHomomorphic := false
	sourceWasRO := false
	var sourceGuardedMembers map[string]bool
	remappedKeyMap := map[string]string{}
	if constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		targetNode := constraint.AsTypeOperatorNode().Type
		for targetNode != nil && targetNode.Kind == ast.KindParenthesizedType {
			targetNode = targetNode.AsParenthesizedTypeNode().Type
		}
		targetParamName := ""
		if targetNode != nil && targetNode.Kind == ast.KindTypeReference {
			tr := targetNode.AsTypeReferenceNode()
			if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
				nm := schema.EntityNameText(tr.TypeName)
				if _, ok := subst[nm]; ok {
					targetParamName = nm
				}
			}
		}
		targetT := c.resolveTypeNode(constraint.AsTypeOperatorNode().Type, subst, depth+1)
		if targetT == "" || targetT == "unknown" || isSyntheticMtp(targetT) {
			return "unknown"
		}
		// Homomorphic mapped types over naked type parameters distribute across union arms
		// (e.g., `DeepRO<Leaf | null>` -> `DeepRO<Leaf> | null`, `MyReq<[i8 | undefined, f32?] | null>` -> `[i8 | undefined, f32] | null`).
		if targetParamName != "" {
			if entries := c.activeTupleOptUnion[targetParamName]; len(entries) > 0 {
				var outArms []string
				prevOpt := c.activeTupleOptSubst
				prevUnion := c.activeTupleOptUnion
				for _, ent := range entries {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armSubst[targetParamName] = ent.armType
					armOpt := map[string][]bool{}
					for k, v := range prevOpt {
						armOpt[k] = v
					}
					if ent.mask != nil {
						armOpt[targetParamName] = ent.mask
					} else {
						delete(armOpt, targetParamName)
					}
					armUnion := map[string][]tupleOptEntry{}
					for k, v := range prevUnion {
						if k != targetParamName {
							armUnion[k] = v
						}
					}
					c.activeTupleOptSubst = armOpt
					c.activeTupleOptUnion = armUnion
					res := c.resolveMappedType(mt, armSubst, depth+1)
					c.activeTupleOptSubst = prevOpt
					c.activeTupleOptUnion = prevUnion
					if res != "" && res != "never" {
						outArms = append(outArms, res)
					}
				}
				if len(outArms) == 0 {
					return "never"
				}
				return types.CanonicalUnion(outArms)
			}
			if arms := types.SplitUnionTopLevel(targetT); len(arms) > 1 {
				var outArms []string
				for _, arm := range arms {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armSubst[targetParamName] = arm
					if res := c.resolveMappedType(mt, armSubst, depth+1); res != "" && res != "never" {
						outArms = append(outArms, res)
					}
				}
				if len(outArms) == 0 {
					return "never"
				}
				return types.CanonicalUnion(outArms)
			}
		}
		// Homomorphic mapped types over primitives/fixed-width scalars/functions pass through unchanged,
		// and over arrays/tuples preserve array/tuple structure with mapped fixed-width element types.
		if mt.NameType == nil {
			if prelude.ScalarTypes[targetT] || targetT == "bool" || targetT == "string" || targetT == "void" ||
				targetT == "null" || targetT == "undefined" || targetT == "never" || targetT == "bigint" ||
				targetT == "StringView" || targetT == "ScratchArena" || targetT == "SpatialGrid2D" || targetT == "SpatialGrid3D" || targetT == "StaticBVH" || prelude.IsByteViewType(targetT) || prelude.IsVecMathType(targetT) {
				return targetT
			}
			if _, _, isFn := types.ParseFnSigType(targetT); isFn {
				return targetT
			}
			if _, wasRO, isArr := types.ParseArrayLikeElem(targetT); isArr {
				nextSubst := map[string]string{}
				for sk, sv := range subst {
					nextSubst[sk] = sv
				}
				nextSubst[kpName] = "f64"
				nextLit := map[string][]string{}
				for lk, lv := range c.activeLitSubst {
					nextLit[lk] = lv
				}
				nextLit[kpName] = []string{"n:0"}
				prevLit := c.activeLitSubst
				c.activeLitSubst = nextLit
				mappedEl := "unknown"
				if mt.Type != nil {
					mappedEl = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
				}
				c.activeLitSubst = prevLit
				if addOpt {
					mappedEl = types.AddUndefinedUnion(mappedEl)
				} else if removeOpt {
					mappedEl = removeUndefinedUnion(mappedEl)
				}
				outRO := wasRO
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				if outRO {
					return "ReadonlyArray<" + mappedEl + ">"
				}
				return "Array<" + mappedEl + ">"
			}
			if targetT == "[]" || targetT == "ro:[]" {
				outRO := targetT == "ro:[]"
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				if outRO {
					return "ro:[]"
				}
				return "[]"
			}
			if elems := types.ParseTupleTypes(targetT); len(elems) > 0 {
				var optMask []bool
				if removeOpt {
					optMask = c.extractTupleOptMask(constraint.AsTypeOperatorNode().Type, subst, c.activeTupleOptSubst, 0)
				}
				mappedElems := make([]string, len(elems))
				for i := range elems {
					nextSubst := map[string]string{}
					for sk, sv := range subst {
						nextSubst[sk] = sv
					}
					nextSubst[kpName] = "string"
					nextLit := map[string][]string{}
					for lk, lv := range c.activeLitSubst {
						nextLit[lk] = lv
					}
					nextLit[kpName] = []string{fmt.Sprintf("s:%d", i)}
					prevLit := c.activeLitSubst
					c.activeLitSubst = nextLit
					ft := "unknown"
					if mt.Type != nil {
						ft = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
					}
					c.activeLitSubst = prevLit
					if addOpt {
						ft = types.AddUndefinedUnion(ft)
					} else if removeOpt && i < len(optMask) && optMask[i] {
						ft = removeUndefinedUnion(ft)
					}
					mappedElems[i] = ft
				}
				outRO := strings.HasPrefix(targetT, "ro:")
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				res := "[" + strings.Join(mappedElems, ",") + "]"
				if outRO {
					return "ro:" + res
				}
				return res
			}
		}
		if activeBaseID, isActive := c.isTypeActivelyPopulating(targetT); isActive {
			// Defer mapped type expansion until the referenced enclosing class/interface/alias/mapped type finishes populating!
			// Mark `mID` itself as actively populating so outer `Readonly<IdMap<Node>>` and `IdMap<IdMap<Node>>`
			// also defer cleanly until `mID` is populated.
			c.anonSeq++
			mName := fmt.Sprintf("__Mapped_%d", c.anonSeq)
			mID := fmt.Sprintf("mapped:%d:%s", c.anonSeq, activeBaseID)
			mtd := &schema.TypeDecl{
				ID:            mID,
				Name:          mName,
				Kind:          "interface",
				NumericTypeID: c.nextTypeID,
			}
			c.nextTypeID++
			c.typeByID[mID] = mtd
			c.populatingType[mID] = true
			c.types = append(c.types, mtd)
			subCopy := map[string]string{}
			for k, v := range subst {
				subCopy[k] = v
			}
			litCopy := map[string][]string{}
			for k, v := range c.activeLitSubst {
				litCopy[k] = v
			}
			tOptCopy := map[string][]bool{}
			for k, v := range c.activeTupleOptSubst {
				tOptCopy[k] = v
			}
			tUnionCopy := map[string][]tupleOptEntry{}
			for k, v := range c.activeTupleOptUnion {
				tUnionCopy[k] = v
			}
			c.pendingMappedTypes[activeBaseID] = append(c.pendingMappedTypes[activeBaseID], &pendingMappedType{
				td:            mtd,
				baseID:        activeBaseID,
				targetT:       targetT,
				mt:            mt,
				subst:         subCopy,
				litSubst:      litCopy,
				tupleOptSubst: tOptCopy,
				tupleOptUnion: tUnionCopy,
				depth:         depth + 1,
			})
			return mID
		}
		sourceWasRO = strings.HasPrefix(targetT, "ro:") || c.readonlyViewBase[targetT] != ""
		sourceGuardedMembers = c.readonlyGuardedMembers[targetT]
		if ks, fi, mi, ok := c.extractHirTypeKeys(targetT); ok {
			keys = ks
			origFields = fi
			origMethods = mi
			isHomomorphic = true
		} else if td := c.typeByID[targetT]; td != nil && c.structLitOpenVal[td.ID] != "" {
			nextSubst := map[string]string{}
			for k, v := range subst {
				nextSubst[k] = v
			}
			nextSubst[kpName] = "string"
			vt := "unknown"
			if mt.Type != nil {
				vt = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
			}
			id := c.internStructLitWithOpenVal(nil, nil, vt)
			if mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken {
				return c.makeReadonlyType(id, depth+1)
			}
			return id
		}
	} else if tags, okLit := c.extractTypeNodeLiteralTags(constraint, c.activeLitSubst, 0); okLit && len(tags) > 0 {
		for _, tg := range tags {
			if strings.HasPrefix(tg, "s:") {
				keys = append(keys, tg[2:])
			}
		}
	} else if c.resolveTypeNode(constraint, subst, depth+1) == "string" {
		nextSubst := map[string]string{}
		for k, v := range subst {
			nextSubst[k] = v
		}
		nextSubst[kpName] = "string"
		vt := "unknown"
		if mt.Type != nil {
			vt = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
		}
		id := c.internStructLitWithOpenVal(nil, nil, vt)
		if mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken {
			return c.makeReadonlyType(id, depth+1)
		}
		return id
	}

	if !isHomomorphic && len(keys) == 0 {
		return "unknown"
	}

	var homomorphicTargetT string
	var homomorphicTargetTD *schema.TypeDecl
	if isHomomorphic && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		homomorphicTargetT = c.resolveTypeNode(constraint.AsTypeOperatorNode().Type, subst, depth+1)
		homomorphicTargetTD = c.typeByID[homomorphicTargetT]
	}
	isIdentityIndexedAccess := func(valNode *ast.Node, curSubst map[string]string) bool {
		if !isHomomorphic || homomorphicTargetT == "" || valNode == nil {
			return false
		}
		for valNode != nil && valNode.Kind == ast.KindParenthesizedType {
			valNode = valNode.AsParenthesizedTypeNode().Type
		}
		if valNode == nil || valNode.Kind != ast.KindIndexedAccessType {
			return false
		}
		iat := valNode.AsIndexedAccessTypeNode()
		idxN := iat.IndexType
		for idxN != nil && idxN.Kind == ast.KindParenthesizedType {
			idxN = idxN.AsParenthesizedTypeNode().Type
		}
		if idxN == nil || idxN.Kind != ast.KindTypeReference {
			return false
		}
		idxTR := idxN.AsTypeReferenceNode()
		if (idxTR.TypeArguments != nil && len(idxTR.TypeArguments.Nodes) > 0) || schema.EntityNameText(idxTR.TypeName) != kpName {
			return false
		}
		return c.resolveTypeNode(iat.ObjectType, curSubst, depth+1) == homomorphicTargetT
	}
	var fields []schema.Field
	var methods []schema.MethodSlot
	for _, k := range keys {
		nextSubst := map[string]string{}
		for sk, sv := range subst {
			nextSubst[sk] = sv
		}
		nextSubst[kpName] = "string"
		nextLit := map[string][]string{}
		for lk, lv := range c.activeLitSubst {
			nextLit[lk] = lv
		}
		nextLit[kpName] = []string{"s:" + k}
		prevLit := c.activeLitSubst
		c.activeLitSubst = nextLit

		outKey := k
		skipKey := false
		if mt.NameType != nil {
			remapped := c.resolveTypeNode(mt.NameType, nextSubst, depth+1)
			if remapped == "never" {
				skipKey = true
			} else if rTags, okR := c.extractTypeNodeLiteralTags(mt.NameType, nextLit, 0); okR && len(rTags) == 1 && strings.HasPrefix(rTags[0], "s:") {
				outKey = rTags[0][2:]
			}
		}
		if skipKey {
			c.activeLitSubst = prevLit
			continue
		}
		remappedKeyMap[k] = outKey

		isRO := false
		wasOpt := false
		isOpt := false
		if orig, hasOrig := origFields[k]; hasOrig {
			isRO = orig.Readonly
			wasOpt = orig.Optional
			isOpt = orig.Optional
		} else if origM, isMeth := origMethods[k]; isMeth && origM.Kind == "getter" {
			if homomorphicTargetTD != nil && c.findMethod(homomorphicTargetTD, k, "setter") == nil {
				isRO = true
			}
		}
		if addRO {
			isRO = true
		} else if removeRO {
			isRO = false
		}
		if addOpt {
			isOpt = true
		} else if removeOpt {
			isOpt = false
		}

		if origM, isMeth := origMethods[k]; isMeth {
			if _, alsoField := origFields[k]; !alsoField && isIdentityIndexedAccess(mt.Type, nextSubst) {
				if origM.Kind == "method" {
					ps, rt := c.resolveMethodSlotSig(origM)
					mOpt := origM.Optional
					if addOpt {
						mOpt = true
					} else if removeOpt {
						mOpt = false
					}
					methods = append(methods, schema.MethodSlot{
						Name:       outKey,
						Kind:       "method",
						Optional:   mOpt,
						ParamTypes: ps,
						ReturnType: rt,
					})
					c.activeLitSubst = prevLit
					continue
				}
				if !addOpt {
					if !(addRO && origM.Kind == "setter") {
						ps, rt := c.resolveMethodSlotSig(origM)
						methods = append(methods, schema.MethodSlot{
							Name:       outKey,
							Kind:       origM.Kind,
							ParamTypes: ps,
							ReturnType: rt,
						})
						if origM.Kind == "getter" && !addRO && homomorphicTargetTD != nil {
							if pairedSet := c.findMethod(homomorphicTargetTD, k, "setter"); pairedSet != nil {
								sps, srt := c.resolveMethodSlotSig(*pairedSet)
								methods = append(methods, schema.MethodSlot{
									Name:       outKey,
									Kind:       "setter",
									ParamTypes: sps,
									ReturnType: srt,
								})
							}
						}
					}
					c.activeLitSubst = prevLit
					continue
				}
			}
		}

		ft := "unknown"
		if mt.Type != nil {
			ft = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
		}
		c.activeLitSubst = prevLit
		if isOpt {
			ft = types.AddUndefinedUnion(ft)
		} else if removeOpt && wasOpt {
			ft = removeUndefinedUnion(ft)
		}
		fields = append(fields, schema.Field{
			Name:     outKey,
			Type:     ft,
			Index:    len(fields),
			Readonly: isRO,
			Optional: isOpt,
		})
	}
	if len(fields) == 0 && len(methods) == 0 {
		return c.emptyObjectTypeID()
	}
	id := c.internStructLitWithMethods(fields, methods)
	if !removeRO && len(sourceGuardedMembers) > 0 {
		if c.readonlyGuardedMembers[id] == nil {
			c.readonlyGuardedMembers[id] = map[string]bool{}
		}
		for k, v := range sourceGuardedMembers {
			if v {
				if mappedKey, ok := remappedKeyMap[k]; ok {
					c.readonlyGuardedMembers[id][mappedKey] = true
				}
			}
		}
	}
	if addRO || (sourceWasRO && !removeRO) {
		return c.makeReadonlyType(id, depth+1)
	}
	return id
}

func (c *hirCompiler) populateMappedTypeDecl(mtd *schema.TypeDecl, targetT string, mt *ast.MappedTypeNode, subst map[string]string, litSubst map[string][]string, tupleOptSubst map[string][]bool, tupleOptUnion map[string][]tupleOptEntry, depth int) {
	if mtd == nil || mt == nil || c.populatedType[mtd.ID] {
		return
	}
	prevLit := c.activeLitSubst
	prevTupleOpt := c.activeTupleOptSubst
	prevTupleUnion := c.activeTupleOptUnion
	c.activeLitSubst = litSubst
	c.activeTupleOptSubst = tupleOptSubst
	c.activeTupleOptUnion = tupleOptUnion
	resolvedID := c.resolveMappedType(mt, subst, depth)
	c.activeLitSubst = prevLit
	c.activeTupleOptSubst = prevTupleOpt
	c.activeTupleOptUnion = prevTupleUnion
	if rtd := c.typeByID[resolvedID]; rtd != nil && rtd.ID != mtd.ID {
		c.ensureTypePopulated(rtd)
		mtd.Fields = append([]schema.Field(nil), rtd.Fields...)
		mtd.Methods = append([]schema.MethodSlot(nil), rtd.Methods...)
		if ov := c.structLitOpenVal[rtd.ID]; ov != "" {
			c.structLitOpenVal[mtd.ID] = ov
		}
		if strings.HasPrefix(resolvedID, "ro:") || c.readonlyViewBase[resolvedID] != "" {
			allFieldsRO := true
			for _, f := range mtd.Fields {
				if !f.Readonly {
					allFieldsRO = false
					break
				}
			}
			if allFieldsRO {
				c.readonlyViewBase[mtd.ID] = mtd.ID
			}
		}
		if g := c.readonlyGuardedMembers[resolvedID]; len(g) > 0 {
			if c.readonlyGuardedMembers[mtd.ID] == nil {
				c.readonlyGuardedMembers[mtd.ID] = map[string]bool{}
			}
			for k, v := range g {
				if v {
					c.readonlyGuardedMembers[mtd.ID][k] = true
				}
			}
		}
		computeAliasLayoutHash(mtd)
	}
	delete(c.populatingType, mtd.ID)
	c.populatedType[mtd.ID] = true
	if roTD := c.typeByID["ro:"+mtd.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, mtd)
	}
	c.flushPendingMappedTypes(mtd.ID)
}

func (c *hirCompiler) resolveIndexedAccessType(objT string, idxN *ast.Node, subst map[string]string, depth int) string {
	if objT == "" || idxN == nil || depth > 12 {
		return ""
	}
	for idxN != nil && idxN.Kind == ast.KindParenthesizedType {
		idxN = idxN.AsParenthesizedTypeNode().Type
	}
	if idxN == nil {
		return ""
	}
	lookupMemberByName := func(prop string) string {
		if ft, _ := c.resolveMemberField(objT, prop); ft != "" && ft != "unknown" {
			return ft
		}
		if ft, _, ok := compat.ResolveBuiltinField(objT, prop); ok && ft != "" {
			return ft
		}
		if td := c.typeByID[objT]; td != nil {
			c.ensureTypePopulated(td)
			if ms := c.findMethod(td, prop, "method"); ms != nil {
				ps, rt := c.resolveMethodSlotSig(*ms)
				sig := types.FormatFnSigType(ps, rt)
				if ms.Optional {
					return types.AddUndefinedUnion(sig)
				}
				return sig
			}
			if gs := c.findMethod(td, prop, "getter"); gs != nil {
				if fn := c.fnByID[gs.FunctionID]; fn != nil {
					return c.ensureFunctionReturnType(fn)
				}
				if gs.ReturnType != "" {
					return gs.ReturnType
				}
			}
			if ss := c.findMethod(td, prop, "setter"); ss != nil {
				ps, _ := c.resolveMethodSlotSig(*ss)
				if len(ps) > 0 && ps[0] != "" {
					return ps[0]
				}
			}
		}
		return ""
	}
	if idxN.Kind == ast.KindUnionType {
		var parts []string
		for _, sub := range idxN.AsUnionTypeNode().Types.Nodes {
			rp := c.resolveIndexedAccessType(objT, sub, subst, depth+1)
			if rp == "" {
				return ""
			}
			parts = append(parts, rp)
		}
		if len(parts) > 0 {
			return types.CanonicalUnion(parts)
		}
		return ""
	}
	if idxN.Kind == ast.KindTypeOperator && idxN.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		keyTargetT := c.resolveTypeNode(idxN.AsTypeOperatorNode().Type, subst, depth+1)
		if keys, _, _, ok := c.extractHirTypeKeys(keyTargetT); ok && len(keys) > 0 {
			var parts []string
			for _, k := range keys {
				if ft := lookupMemberByName(k); ft != "" {
					parts = append(parts, ft)
				}
			}
			if len(parts) > 0 {
				return types.CanonicalUnion(parts)
			}
		}
		return ""
	}
	if idxN.Kind == ast.KindTypeReference {
		if tags, okLit := c.extractTypeNodeLiteralTags(idxN, c.activeLitSubst, 0); okLit && len(tags) > 0 {
			var parts []string
			for _, tg := range tags {
				if strings.HasPrefix(tg, "s:") {
					if ft := lookupMemberByName(tg[2:]); ft != "" {
						parts = append(parts, ft)
					} else if idx, err := strconv.Atoi(tg[2:]); err == nil && idx >= 0 {
						if elems := types.ParseTupleTypes(objT); idx < len(elems) {
							parts = append(parts, elems[idx])
						} else if el, ok := types.ExtractIndexableElem(objT); ok {
							parts = append(parts, el)
						}
					}
				} else if strings.HasPrefix(tg, "n:") {
					if idx, err := strconv.Atoi(tg[2:]); err == nil && idx >= 0 {
						if elems := types.ParseTupleTypes(objT); idx < len(elems) {
							parts = append(parts, elems[idx])
						} else if el, ok := types.ExtractIndexableElem(objT); ok {
							parts = append(parts, el)
						}
					}
				}
			}
			if len(parts) > 0 {
				return types.CanonicalUnion(parts)
			}
		}
		idxT := c.resolveTypeNode(idxN, subst, depth+1)
		if idxT == "string" {
			if ov := c.structLitOpenVal[objT]; ov != "" {
				return ov
			}
			if k, v, ok := types.ParseTwoGenericArgs(objT, "Record"); ok && k == "string" {
				return v
			}
		}
	}
	if idxN.Kind == ast.KindLiteralType {
		lit := idxN.AsLiteralTypeNode().Literal
		if lit != nil {
			switch lit.Kind {
			case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
				if ft := lookupMemberByName(lit.Text()); ft != "" {
					return ft
				}
			case ast.KindNumericLiteral:
				if idx, err := strconv.Atoi(lit.Text()); err == nil && idx >= 0 {
					if elems := types.ParseTupleTypes(objT); idx < len(elems) {
						return elems[idx]
					}
					if el, ok := types.ExtractIndexableElem(objT); ok {
						return el
					}
				}
			}
		}
	}
	if idxN.Kind == ast.KindStringKeyword {
		if ov := c.structLitOpenVal[objT]; ov != "" {
			return ov
		}
		if k, v, ok := types.ParseTwoGenericArgs(objT, "Record"); ok && k == "string" {
			return v
		}
	}
	if idxN.Kind == ast.KindNumberKeyword {
		if el, ok := types.ExtractIndexableElem(objT); ok {
			return el
		}
		if elems := types.ParseTupleTypes(objT); len(elems) > 0 {
			return types.CanonicalUnion(elems)
		}
		if objT == "string" {
			return "string"
		}
	}
	return ""
}

func (c *hirCompiler) extractLiteralStringKeySet(node *ast.Node, subst map[string]string, depth int) (map[string]bool, bool) {
	if node == nil || depth > 8 {
		return nil, false
	}
	switch node.Kind {
	case ast.KindParenthesizedType:
		return c.extractLiteralStringKeySet(node.AsParenthesizedTypeNode().Type, subst, depth+1)
	case ast.KindLiteralType:
		lit := node.AsLiteralTypeNode().Literal
		if lit != nil && (lit.Kind == ast.KindStringLiteral || lit.Kind == ast.KindNoSubstitutionTemplateLiteral) {
			return map[string]bool{lit.Text(): true}, true
		}
		return nil, false
	case ast.KindTypeOperator:
		if node.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
			targetT := c.resolveTypeNode(node.AsTypeOperatorNode().Type, subst, depth+1)
			if keys, _, _, ok := c.extractHirTypeKeys(targetT); ok && len(keys) > 0 {
				out := map[string]bool{}
				for _, k := range keys {
					out[k] = true
				}
				return out, true
			}
		}
		return nil, false
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return nil, false
		}
		out := map[string]bool{}
		for _, m := range ut.Types.Nodes {
			sub, ok := c.extractLiteralStringKeySet(m, subst, depth+1)
			if !ok {
				return nil, false
			}
			for k := range sub {
				out[k] = true
			}
		}
		return out, len(out) > 0
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		if tags, okLit := c.extractTypeNodeLiteralTags(node, c.activeLitSubst, 0); okLit && len(tags) > 0 {
			out := map[string]bool{}
			for _, tg := range tags {
				if strings.HasPrefix(tg, "s:") {
					out[tg[2:]] = true
				}
			}
			if len(out) > 0 {
				return out, true
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				return c.extractLiteralStringKeySet(aliasDecl.AsTypeAliasDeclaration().Type, subst, depth+1)
			}
		}
		return nil, false
	}
	return nil, false
}

func (c *hirCompiler) resolveCheckerType(t *checker.Type, checkerSubst map[*checker.Type]*checker.Type, depth int) string {
	if t == nil || depth > 48 {
		return "unknown"
	}
	if checkerSubst != nil {
		if rep, ok := checkerSubst[t]; ok && rep != nil && rep != t {
			return c.resolveCheckerType(rep, checkerSubst, depth+1)
		}
	}
	if c.checkerTypeActive[t] {
		return "unknown"
	}
	c.checkerTypeActive[t] = true
	defer delete(c.checkerTypeActive, t)
	// Preserve alias names for fixed-width tsfg scalars, Readonly<...>, and user type aliases (including recursive unions)!
	if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
		aliasSym := c.resolveSymbol(alias.Symbol())
		name := alias.Symbol().Name
		if c.isPreludeSymbol(aliasSym) {
			if prelude.ScalarTypes[name] {
				return name
			}
			if name == "Readonly" {
				if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
					return c.makeReadonlyType(c.resolveCheckerType(aArgs[0], checkerSubst, depth+1), 0)
				}
			}
			if name == "DeepReadonly" {
				if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
					return c.makeDeepReadonlyType(c.resolveCheckerType(aArgs[0], checkerSubst, depth+1), 0)
				}
			}
		}
		if aliasSym != nil {
			_, isUserAlias := c.typeAliases[aliasSym]
			if !isUserAlias {
				for _, d := range aliasSym.Declarations {
					if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
						if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !prelude.IsPath(dsf.FileName()) {
							isUserAlias = true
							break
						}
					}
				}
			}
			if isUserAlias {
				var strArgs []string
				for _, a := range alias.TypeArguments() {
					strArgs = append(strArgs, c.resolveCheckerType(a, checkerSubst, depth+1))
				}
				if res, okA := c.resolveNamedTypeSym(aliasSym, strArgs, nil, nil, depth+1); okA && res != "" {
					return res
				}
			}
		}
	}
	if sName, ok := c.check.TSFGScalarBrand(t); ok {
		return sName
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
	case flags&checker.TypeFlagsUnknown != 0:
		return "unknown"
	case flags&checker.TypeFlagsEnumLike != 0:
		if sym := c.resolveSymbol(t.Symbol()); sym != nil {
			if _, ok := c.enumDecls[sym]; ok {
				return c.enumBackingType(sym)
			}
			if sym.ValueDeclaration != nil {
				if sym.ValueDeclaration.Kind == ast.KindEnumMember {
					if g, ok := c.globalDecls[sym]; ok {
						return c.ensureGlobalType(g)
					}
					return enumMemberBackingType(c, c.check, sym.ValueDeclaration)
				}
				if sym.ValueDeclaration.Kind == ast.KindEnumDeclaration {
					return computeEnumBackingType(c, c.check, sym.ValueDeclaration.AsEnumDeclaration())
				}
			}
		}
		if flags&checker.TypeFlagsStringLike != 0 {
			return "string"
		}
		return "i32"
	case flags&checker.TypeFlagsBooleanLike != 0:
		return "bool"
	case flags&checker.TypeFlagsStringLike != 0:
		return "string"
	case flags&checker.TypeFlagsNumberLike != 0:
		return "f64"
	}
	if t.IsUnion() {
		parts := []string{}
		seen := map[string]bool{}
		for _, m := range t.Types() {
			mt := c.resolveCheckerType(m, checkerSubst, depth+1)
			for _, sub := range types.SplitUnionTopLevel(mt) {
				if !seen[sub] {
					seen[sub] = true
					parts = append(parts, sub)
				}
			}
		}
		sort.Strings(parts)
		return strings.Join(parts, "|")
	}
	if checker.IsTupleType(t) {
		tArgs := c.check.TSFGTypeArguments(t)
		elems := make([]string, len(tArgs))
		for i, a := range tArgs {
			elems[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
		}
		res := "[" + strings.Join(elems, ",") + "]"
		if c.check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ro:" + res
		}
		return res
	}
	if c.check.IsArrayType(t) {
		elem := c.check.GetElementTypeOfArrayType(t)
		elemT := c.resolveCheckerType(elem, checkerSubst, depth+1)
		if c.check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ReadonlyArray<" + elemT + ">"
		}
		return "Array<" + elemT + ">"
	}
	if sym := t.Symbol(); sym != nil {
		sym = c.resolveSymbol(sym)
		// Module namespace objects or class constructor types are compile-time namespaces/ctors, NOT structural object records!
		if sym.Flags&(ast.SymbolFlagsValueModule|ast.SymbolFlagsNamespaceModule) != 0 {
			return "namespace:" + sym.Name
		}
		if c.isPreludeSymbol(sym) {
			switch sym.Name {
			case "ScratchByteWriter":
				return "ByteWriter"
			case "StringView", "ScratchArena", "CommandBuffer", "IndirectDispatchArgs", "SpatialGrid2D", "SpatialGrid3D", "StaticBVH", "ByteReader", "ByteWriter", "Vec2f", "Vec3f", "Vec4f", "Quatf", "Mat4f":
				return sym.Name
			case "Error":
				return c.ensureBuiltinErrorType(sym).ID
			case "Function", "CallableFunction", "NewableFunction":
				return "Function"
			case "ReadSpan":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "ReadSpan<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Span":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "Span<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "ReadScratchSpan":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "ReadScratchSpan<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "ScratchSpan":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "ScratchSpan<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Handle":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "Handle<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Map", "ReadonlyMap":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 2 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + "," + c.resolveCheckerType(args[1], checkerSubst, depth+1) + ">"
				}
			case "Set", "ReadonlySet":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "WorkgroupShared", "BindlessBuffers", "BindlessTextures2D", "PushConstants", "GpuTexture2D", "Promise", "PromiseLike", "Query", "Read", "Write", "Accumulate", "With", "Without", "Changed", "Res", "ResMut":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			}
		}
		if classDecl, ok := c.classDecls[sym]; ok {
			// Guard against `typeof ClassName` constructor types (which have construct signatures and are NOT TypeReferences).
			if len(c.check.GetConstructSignatures(t)) > 0 {
				return "ctor:" + sym.Name
			}
			cd := classDecl.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				args := c.check.TSFGTypeArguments(t)
				if len(args) == len(cd.TypeParameters.Nodes) {
					strArgs := make([]string, len(args))
					subChkArgs := make([]*checker.Type, len(args))
					for i, a := range args {
						if checkerSubst != nil {
							if rep, okR := checkerSubst[a]; okR && rep != nil {
								a = rep
							}
						}
						subChkArgs[i] = a
						strArgs[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
					}
					litSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, nil, subChkArgs)
					return c.monomorphizeClass(sym, classDecl, strArgs, subChkArgs, litSubst)
				}
			}
			if td, ok := c.typeBySym[sym]; ok {
				return td.ID
			}
		}
		if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
			idDecl := ifaceDecl.AsInterfaceDeclaration()
			if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
				args := c.check.TSFGTypeArguments(t)
				if len(args) == len(idDecl.TypeParameters.Nodes) {
					strArgs := make([]string, len(args))
					subChkArgs := make([]*checker.Type, len(args))
					for i, a := range args {
						if checkerSubst != nil {
							if rep, okR := checkerSubst[a]; okR && rep != nil {
								a = rep
							}
						}
						subChkArgs[i] = a
						strArgs[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
					}
					litSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, nil, subChkArgs)
					return c.monomorphizeInterface(sym, ifaceDecl, strArgs, subChkArgs, litSubst)
				}
			}
			if td, ok := c.typeBySym[sym]; ok {
				return td.ID
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID
		}
	}
	if len(c.check.GetConstructSignatures(t)) > 0 {
		return "ctor"
	}
	// Function type (call signature)
	sigs := c.check.GetCallSignatures(t)
	if len(sigs) > 0 {
		sig := sigs[0]
		ps := make([]string, 0, len(sig.Parameters()))
		for _, pSym := range sig.Parameters() {
			pt := c.check.GetTypeOfSymbol(pSym)
			ps = append(ps, c.resolveCheckerType(pt, checkerSubst, depth+1))
		}
		rt := c.resolveCheckerType(c.check.GetReturnTypeOfSignature(sig), checkerSubst, depth+1)
		return types.FormatFnSigType(ps, rt)
	}
	// Structural object type -> synthesize canonical closed struct_lit type!
	props := c.check.GetPropertiesOfType(t)
	if len(props) > 0 {
		return c.ensureStructuralObjectType(t, props, checkerSubst, depth+1)
	}
	s := c.check.TypeToString(t)
	if s == "number" {
		return "f64"
	}
	if s == "boolean" {
		return "bool"
	}
	if s == "{}" || s == "Object" || s == "object" {
		return c.emptyObjectTypeID()
	}
	if prelude.ScalarTypes[s] {
		return s
	}
	return "unknown"
}

func (c *hirCompiler) ensureStructuralObjectType(t *checker.Type, props []*ast.Symbol, checkerSubst map[*checker.Type]*checker.Type, depth int) string {
	fields := make([]schema.Field, 0, len(props))
	for _, p := range props {
		if p == nil || strings.HasPrefix(p.Name, "__tsfg") {
			continue
		}
		pt := c.check.GetTypeOfSymbol(p)
		fields = append(fields, schema.Field{
			Name:     p.Name,
			Type:     c.resolveCheckerType(pt, checkerSubst, depth+1),
			Readonly: c.check.TSFGIsReadonlySymbol(p),
			Optional: p.Flags&ast.SymbolFlagsOptional != 0,
		})
	}
	return c.internStructLit(fields)
}

func (c *hirCompiler) enumBackingType(sym *ast.Symbol) string {
	decl := c.enumDecls[sym]
	if decl == nil {
		return "i32"
	}
	ed := decl.AsEnumDeclaration()
	if ed == nil || ed.Members == nil || len(ed.Members.Nodes) == 0 {
		return "i32"
	}
	var memberTypes []string
	for _, m := range ed.Members.Nodes {
		if m.Kind == ast.KindEnumMember && c.check.GetConstantValue(m) == nil {
			em := m.AsEnumMember()
			if em.Name() != nil {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(em.Name())); mSym != nil {
					if g, ok := c.globalDecls[mSym]; ok {
						if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
							memberTypes = append(memberTypes, gt)
							continue
						}
					}
				}
			}
			if em.Initializer != nil {
				if it := c.inferStaticInitType(ast.GetSourceFileOfNode(m), em.Initializer, nil); it != "" && it != "unknown" {
					memberTypes = append(memberTypes, it)
					continue
				}
			}
		}
		memberTypes = append(memberTypes, enumMemberBackingType(c, c.check, m))
	}
	return types.CanonicalUnion(memberTypes)
}
