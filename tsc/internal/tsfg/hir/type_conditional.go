// SPDX-License-Identifier: Apache-2.0
// Conditional type evaluation and `infer` type-pattern matching.
package hir

import (
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) matchInferTypePattern(pat *ast.Node, actual string, subst map[string]string, out map[string]string, depth int) bool {
	return c.matchInferTypePatternWithAlias(pat, actual, subst, nil, out, false, depth)
}

func (c *hirCompiler) matchInferTypePatternWithAlias(pat *ast.Node, actual string, subst map[string]string, aliasEnv map[string]aliasNodeBinding, out map[string]string, contra bool, depth int) bool {
	if pat == nil || actual == "" || depth > 16 {
		return false
	}
	for pat.Kind == ast.KindParenthesizedType {
		pat = pat.AsParenthesizedTypeNode().Type
		if pat == nil {
			return false
		}
	}
	matchRestParam := func(pd *ast.ParameterDeclaration, ps []string, i int) bool {
		if pd.Type == nil {
			return true
		}
		if elemPat, okArr := extractArrayRestInferElemPat(pd.Type); okArr && hasInferTypeNodeInEnv(elemPat, aliasEnv, 0) {
			elemActual := "never"
			if i < len(ps) {
				elemActual = types.CanonicalUnion(ps[i:])
			}
			return c.matchInferTypePatternWithAlias(elemPat, elemActual, subst, aliasEnv, out, !contra, depth+1)
		}
		if pd.Type.Kind == ast.KindInferType || hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
			return c.matchInferTypePatternWithAlias(pd.Type, "["+strings.Join(ps[i:], ",")+"]", subst, aliasEnv, out, !contra, depth+1)
		}
		restT := c.resolveTypeNode(pd.Type, subst, depth+1)
		if restT != "" && restT != "unknown" {
			if el, okEl := types.ExtractIndexableElem(restT); okEl {
				if el != "unknown" {
					for j := i; j < len(ps); j++ {
						if !contra {
							if !c.hirTypeExtends(el, ps[j]) {
								return false
							}
						} else if !c.hirTypeExtends(ps[j], el) {
							return false
						}
					}
				}
			} else if tElems, _, isTup := types.ParseTupleOrEmpty(restT); isTup {
				if len(ps)-i > len(tElems) {
					return false
				}
				for j := i; j < len(ps); j++ {
					if !contra {
						if !c.hirTypeExtends(tElems[j-i], ps[j]) {
							return false
						}
					} else if !c.hirTypeExtends(ps[j], tElems[j-i]) {
						return false
					}
				}
			}
		}
		return true
	}
	switch pat.Kind {
	case ast.KindInferType:
		it := pat.AsInferTypeNode()
		if it.TypeParameter != nil && it.TypeParameter.Name() != nil {
			tp := it.TypeParameter.AsTypeParameterDeclaration()
			if tp.Constraint != nil {
				ct := c.resolveTypeNode(tp.Constraint, subst, depth+1)
				if !c.hirTypeExtends(actual, ct) {
					return false
				}
			}
			name := it.TypeParameter.Name().Text()
			if prev, ok := out[name]; ok && prev != actual {
				out[name] = types.CanonicalUnion([]string{prev, actual})
			} else {
				out[name] = actual
			}
			return true
		}
		return false
	case ast.KindArrayType:
		if el, ok := types.ParseGenericArg(actual, "Array"); ok {
			return c.matchInferTypePatternWithAlias(pat.AsArrayTypeNode().ElementType, el, subst, aliasEnv, out, contra, depth+1)
		}
		return false
	case ast.KindTypeOperator:
		if pat.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			inner := pat.AsTypeOperatorNode().Type
			for inner != nil && inner.Kind == ast.KindParenthesizedType {
				inner = inner.AsParenthesizedTypeNode().Type
			}
			if inner != nil && inner.Kind == ast.KindArrayType {
				if el, _, ok := types.ParseArrayLikeElem(actual); ok {
					return c.matchInferTypePatternWithAlias(inner.AsArrayTypeNode().ElementType, el, subst, aliasEnv, out, contra, depth+1)
				}
				return false
			}
			return c.matchInferTypePatternWithAlias(inner, actual, subst, aliasEnv, out, contra, depth+1)
		}
		return false
	case ast.KindUnionType:
		ut := pat.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return false
		}
		var fixedPats []*ast.Node
		var inferPats []*ast.Node
		for _, m := range ut.Types.Nodes {
			if hasInferTypeNodeInEnv(m, aliasEnv, 0) {
				inferPats = append(inferPats, m)
			} else {
				fixedPats = append(fixedPats, m)
			}
		}
		if len(inferPats) > 0 {
			var fixedTypes []string
			for _, fp := range fixedPats {
				if ft := c.resolveTypeNodeWithAliasEnv(fp, subst, aliasEnv, depth+1); ft != "" {
					fixedTypes = append(fixedTypes, types.SplitUnionTopLevel(ft)...)
				}
			}
			actArms := types.SplitUnionTopLevel(actual)
			var remArms []string
			for _, arm := range actArms {
				matchedFixed := false
				for _, ft := range fixedTypes {
					if !contra {
						if c.hirTypeExtends(arm, ft) {
							matchedFixed = true
							break
						}
					} else if c.hirTypeExtends(ft, arm) {
						matchedFixed = true
						break
					}
				}
				if !matchedFixed {
					remArms = append(remArms, arm)
				}
			}
			if len(remArms) == 0 {
				return c.matchInferTypePatternWithAlias(inferPats[0], "never", subst, aliasEnv, out, contra, depth+1)
			}
			if len(inferPats) == 1 {
				return c.matchInferTypePatternWithAlias(inferPats[0], types.CanonicalUnion(remArms), subst, aliasEnv, out, contra, depth+1)
			}
			for _, arm := range remArms {
				matchedAny := false
				for _, ip := range inferPats {
					trial := map[string]string{}
					for k, v := range out {
						trial[k] = v
					}
					if c.matchInferTypePatternWithAlias(ip, arm, subst, aliasEnv, trial, contra, depth+1) {
						for k, v := range trial {
							out[k] = v
						}
						matchedAny = true
						break
					}
				}
				if !matchedAny {
					return false
				}
			}
			return true
		}
	case ast.KindTupleType:
		tElems, _, isTup := types.ParseTupleOrEmpty(actual)
		if !isTup {
			return false
		}
		pElems := pat.AsTupleTypeNode().Elements.Nodes
		isOptTuplePatElem := func(pe *ast.Node) bool {
			return pe.Kind == ast.KindOptionalType || (pe.Kind == ast.KindNamedTupleMember && pe.AsNamedTupleMember().QuestionToken != nil)
		}
		unwrapTuplePatElem := func(pe *ast.Node) *ast.Node {
			if pe.Kind == ast.KindNamedTupleMember {
				pe = pe.AsNamedTupleMember().Type
			}
			if pe.Kind == ast.KindOptionalType {
				pe = pe.AsOptionalTypeNode().Type
			}
			return pe
		}
		restIdx := -1
		for i, pe := range pElems {
			if pe.Kind == ast.KindRestType || (pe.Kind == ast.KindNamedTupleMember && pe.AsNamedTupleMember().DotDotDotToken != nil) {
				restIdx = i
				break
			}
		}
		if restIdx < 0 {
			minLen := 0
			for _, pe := range pElems {
				if !isOptTuplePatElem(pe) {
					minLen++
				}
			}
			if len(tElems) < minLen || len(tElems) > len(pElems) {
				return false
			}
			for i, pe := range pElems {
				actElem := "undefined"
				if i < len(tElems) {
					actElem = tElems[i]
				}
				if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pe), actElem, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
			}
			return true
		}
		preLen := restIdx
		sufLen := len(pElems) - restIdx - 1
		minPre := 0
		for i := 0; i < preLen; i++ {
			if !isOptTuplePatElem(pElems[i]) {
				minPre++
			}
		}
		if len(tElems) < minPre+sufLen {
			return false
		}
		usedPre := preLen
		if avail := len(tElems) - sufLen; avail < usedPre {
			usedPre = avail
		}
		for i := 0; i < usedPre; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[i]), tElems[i], subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		for i := usedPre; i < preLen; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[i]), "undefined", subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		for i := 0; i < sufLen; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[restIdx+1+i]), tElems[len(tElems)-sufLen+i], subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		mid := tElems[usedPre : len(tElems)-sufLen]
		var restInner *ast.Node
		if pElems[restIdx].Kind == ast.KindRestType {
			restInner = pElems[restIdx].AsRestTypeNode().Type
		} else if pElems[restIdx].Kind == ast.KindNamedTupleMember {
			restInner = pElems[restIdx].AsNamedTupleMember().Type
		}
		if restInner == nil {
			return true
		}
		if elemPat, okArr := extractArrayRestInferElemPat(restInner); okArr && hasInferTypeNodeInEnv(elemPat, aliasEnv, 0) {
			elemActual := "never"
			if len(mid) > 0 {
				elemActual = types.CanonicalUnion(mid)
			}
			return c.matchInferTypePatternWithAlias(elemPat, elemActual, subst, aliasEnv, out, contra, depth+1)
		}
		if restInner.Kind == ast.KindInferType || hasInferTypeNodeInEnv(restInner, aliasEnv, 0) {
			restVal := "[" + strings.Join(mid, ",") + "]"
			if usedPre < preLen && len(mid) == 0 {
				// Matches TS 7.0.2: when optional prefix consumes all source slots, rest `...infer R`
				// receives no candidate and defaults to its constraint (or `unknown[]`).
				restVal = "Array<unknown>"
				if restInner.Kind == ast.KindInferType {
					if tp := restInner.AsInferTypeNode().TypeParameter; tp != nil && tp.AsTypeParameterDeclaration().Constraint != nil {
						if ct := c.resolveTypeNodeWithAliasEnv(tp.AsTypeParameterDeclaration().Constraint, subst, aliasEnv, depth+1); ct != "" {
							restVal = ct
						}
					}
				}
			}
			return c.matchInferTypePatternWithAlias(restInner, restVal, subst, aliasEnv, out, contra, depth+1)
		}
		restT := c.resolveTypeNodeWithAliasEnv(restInner, subst, aliasEnv, depth+1)
		if restT == "" || restT == "unknown" {
			return false
		}
		if el, okEl := types.ExtractIndexableElem(restT); okEl {
			for _, m := range mid {
				if !contra {
					if !c.hirTypeExtends(m, el) {
						return false
					}
				} else if !c.hirTypeExtends(el, m) {
					return false
				}
			}
			return true
		}
		if rtElems, _, isRTup := types.ParseTupleOrEmpty(restT); isRTup {
			if len(mid) != len(rtElems) {
				return false
			}
			for j := range mid {
				if !contra {
					if !c.hirTypeExtends(mid[j], rtElems[j]) {
						return false
					}
				} else if !c.hirTypeExtends(rtElems[j], mid[j]) {
					return false
				}
			}
			return true
		}
		return false
	case ast.KindTypeLiteral:
		tl := pat.AsTypeLiteralNode()
		td := c.typeByID[actual]
		_, _, isFnActual := types.ParseFnSigType(actual)
		if td == nil && !isFnActual {
			return false
		}
		if td != nil {
			c.ensureTypePopulated(td)
		}
		if tl.Members == nil {
			return true
		}
		for _, m := range tl.Members.Nodes {
			switch m.Kind {
			case ast.KindCallSignature:
				cs := m.AsCallSignatureDeclaration()
				var cps []string
				var crt string
				hasSig := false
				if isFnActual {
					cps, crt, hasSig = types.ParseFnSigType(actual)
				} else if td != nil {
					if slot := c.findMethod(td, "__call__", "call_sig"); slot != nil {
						if fn := c.fnByID[slot.FunctionID]; fn != nil {
							for pi := 0; pi < len(fn.Params); pi++ {
								cps = append(cps, fn.Params[pi].Type)
							}
							crt = c.ensureFunctionReturnType(fn)
						} else {
							cps, crt = slot.ParamTypes, slot.ReturnType
						}
						hasSig = true
					}
				}
				if !hasSig {
					return false
				}
				if cs.Type != nil && !c.matchInferTypePatternWithAlias(cs.Type, crt, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
				if csParams := schema.RuntimeParamNodes(cs.Parameters); len(csParams) > 0 {
					hasRest := false
					patCount := 0
					for pi, p := range csParams {
						pd := p.AsParameterDeclaration()
						if pd.DotDotDotToken != nil {
							hasRest = true
							if !matchRestParam(pd, cps, pi) {
								return false
							}
							break
						}
						patCount++
						if pi >= len(cps) {
							if contra {
								if pd.QuestionToken == nil && pd.Initializer == nil {
									return false
								}
								continue
							}
							if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
								if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
									return false
								}
							}
							continue
						}
						if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, cps[pi], subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					if !hasRest && !contra && len(cps) > patCount {
						for j := patCount; j < len(cps); j++ {
							if removeUndefinedUnion(cps[j]) == cps[j] {
								return false
							}
						}
					}
				}
			case ast.KindPropertySignature:
				if td == nil {
					return false
				}
				ps := m.AsPropertySignatureDeclaration()
				fname, ok := schema.SafePropNameText(ps.Name())
				if !ok {
					return false
				}
				ft, fIdx := c.resolveMemberField(actual, fname)
				if fIdx < 0 {
					if gs := c.findMethod(td, fname, "getter"); gs != nil {
						if fn := c.fnByID[gs.FunctionID]; fn != nil {
							ft = c.ensureFunctionReturnType(fn)
						} else {
							ft = gs.ReturnType
						}
						fIdx = 0
					}
				}
				if fIdx < 0 {
					if ps.QuestionToken() != nil {
						continue
					}
					return false
				}
				if ps.Type != nil && !c.matchInferTypePatternWithAlias(ps.Type, ft, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
			case ast.KindMethodSignature:
				if td == nil {
					return false
				}
				ms := m.AsMethodSignatureDeclaration()
				mname, ok := schema.SafePropNameText(ms.Name())
				if !ok {
					return false
				}
				slot := c.findMethod(td, mname, "method")
				var mFnSig string
				if slot != nil {
					var mps []string
					var mrt string
					if fn := c.fnByID[slot.FunctionID]; fn != nil {
						for pi := 1; pi < len(fn.Params); pi++ {
							mps = append(mps, fn.Params[pi].Type)
						}
						mrt = c.ensureFunctionReturnType(fn)
					} else {
						mps, mrt = slot.ParamTypes, slot.ReturnType
					}
					mFnSig = types.FormatFnSigType(mps, mrt)
				} else if ft, fIdx := c.resolveMemberField(actual, mname); fIdx >= 0 {
					if _, _, okFn := types.ParseFnSigType(ft); okFn {
						mFnSig = ft
					}
				}
				if mFnSig == "" {
					if ms.QuestionToken() != nil {
						continue
					}
					return false
				}
				mps, mrt, _ := types.ParseFnSigType(mFnSig)
				if ms.Type != nil && !c.matchInferTypePatternWithAlias(ms.Type, mrt, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
				if msParams := schema.RuntimeParamNodes(ms.Parameters); len(msParams) > 0 {
					hasRest := false
					patCount := 0
					for pi, p := range msParams {
						pd := p.AsParameterDeclaration()
						if pd.DotDotDotToken != nil {
							hasRest = true
							if !matchRestParam(pd, mps, pi) {
								return false
							}
							break
						}
						patCount++
						if pi >= len(mps) {
							if contra {
								if pd.QuestionToken == nil && pd.Initializer == nil {
									return false
								}
								continue
							}
							if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
								if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
									return false
								}
							}
							continue
						}
						if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, mps[pi], subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					if !hasRest && !contra && len(mps) > patCount {
						for j := patCount; j < len(mps); j++ {
							if removeUndefinedUnion(mps[j]) == mps[j] {
								return false
							}
						}
					}
				}
			}
		}
		return true
	case ast.KindFunctionType:
		ft := pat.AsFunctionTypeNode()
		ps, rt, ok := types.ParseFnSigType(actual)
		if !ok {
			return false
		}
		fnOptMask := c.activeCheckFnOptMask
		c.activeCheckFnOptMask = nil
		defer func() { c.activeCheckFnOptMask = fnOptMask }()
		if ft.Type != nil && !c.matchInferTypePatternWithAlias(ft.Type, rt, subst, aliasEnv, out, contra, depth+1) {
			return false
		}
		hasRest := false
		patCount := 0
		if ftParams := schema.RuntimeParamNodes(ft.Parameters); len(ftParams) > 0 {
			for i, p := range ftParams {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil {
					hasRest = true
					if !matchRestParam(pd, ps, i) {
						return false
					}
					break
				}
				patCount++
				if i >= len(ps) {
					if contra {
						if pd.QuestionToken == nil && pd.Initializer == nil {
							return false
						}
						continue
					}
					if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
						if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					continue
				}
				if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, ps[i], subst, aliasEnv, out, !contra, depth+1) {
					return false
				}
			}
		}
		if !hasRest && !contra && len(ps) > patCount {
			for j := patCount; j < len(ps); j++ {
				isOpt := false
				if fnOptMask != nil {
					isOpt = j < len(fnOptMask) && fnOptMask[j]
				} else {
					isOpt = removeUndefinedUnion(ps[j]) != ps[j]
				}
				if !isOpt {
					return false
				}
			}
		}
		return true
	case ast.KindTypeReference:
		tr := pat.AsTypeReferenceNode()
		nm := schema.EntityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && aliasEnv != nil {
			if b, ok := aliasEnv[nm]; ok && b.node != nil {
				return c.matchInferTypePatternWithAlias(b.node, actual, subst, b.env, out, contra, depth+1)
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch nm {
			case "Array":
				if el, ok := types.ParseGenericArg(actual, "Array"); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "ReadonlyArray":
				if el, _, ok := types.ParseArrayLikeElem(actual); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "ReadSpan", "Span", "ReadScratchSpan", "ScratchSpan", "Set", "Handle", "Promise", "PromiseLike", "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "WorkgroupShared", "BindlessBuffers", "BindlessTextures2D", "PushConstants", "GpuTexture2D", "Read", "Write", "Accumulate", "With", "Without", "Changed":
				if el, ok := types.ParseGenericArg(actual, nm); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "Readonly":
				if strings.HasPrefix(actual, "ro:") {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], actual[3:], subst, aliasEnv, out, contra, depth+1)
				}
				if baseID := c.readonlyViewBase[actual]; baseID != "" {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], baseID, subst, aliasEnv, out, contra, depth+1)
				}
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 && (nm == "Map" || nm == "Record") {
			if k, v, ok := types.ParseTwoGenericArgs(actual, nm); ok {
				return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], k, subst, aliasEnv, out, contra, depth+1) &&
					c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[1], v, subst, aliasEnv, out, contra, depth+1)
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
				ad := aliasDecl.AsTypeAliasDeclaration()
				if ad.Type != nil {
					nextEnv := map[string]aliasNodeBinding{}
					if ad.TypeParameters != nil {
						for i, tp := range ad.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
								nextEnv[tp.Name().Text()] = aliasNodeBinding{node: tr.TypeArguments.Nodes[i], env: aliasEnv}
							} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
								nextEnv[tp.Name().Text()] = aliasNodeBinding{node: def, env: nil}
							}
						}
					}
					return c.matchInferTypePatternWithAlias(ad.Type, actual, subst, nextEnv, out, contra, depth+1)
				}
			}
			var decl *ast.Node
			if d, ok := c.classDecls[sym]; ok {
				decl = d
			} else if d, ok := c.ifaceDecls[sym]; ok {
				decl = d
			}
			if decl != nil && c.classDeclByTypeID[actual] == decl && tr.TypeArguments != nil {
				actArgs := c.concreteTypeArgsInDeclOrder(actual, decl)
				if len(actArgs) == len(tr.TypeArguments.Nodes) {
					for i, argN := range tr.TypeArguments.Nodes {
						if !c.matchInferTypePatternWithAlias(argN, actArgs[i], subst, aliasEnv, out, contra, depth+1) {
							return false
						}
					}
					return true
				}
			}
		}
	}
	if !hasInferTypeNodeInEnv(pat, aliasEnv, 0) {
		pt := c.resolveTypeNodeWithAliasEnv(pat, subst, aliasEnv, depth+1)
		if contra {
			return c.hirTypeExtends(pt, actual)
		}
		return c.hirTypeExtends(actual, pt)
	}
	return false
}

func (c *hirCompiler) resolveTypeNodeWithAliasEnv(node *ast.Node, subst map[string]string, aliasEnv map[string]aliasNodeBinding, depth int) string {
	if len(aliasEnv) == 0 || depth > 20 {
		return c.resolveTypeNode(node, subst, depth)
	}
	extSubst := map[string]string{}
	for k, v := range subst {
		extSubst[k] = v
	}
	for k, b := range aliasEnv {
		if b.node != nil && !hasInferTypeNodeInEnv(b.node, b.env, 0) {
			extSubst[k] = c.resolveTypeNodeWithAliasEnv(b.node, subst, b.env, depth+1)
		}
	}
	return c.resolveTypeNode(node, extSubst, depth+1)
}

func (c *hirCompiler) resolveConditionalType(ct *ast.ConditionalTypeNode, subst map[string]string, depth int) string {
	if ct == nil || depth > 24 {
		return "unknown"
	}
	checkNode := ct.CheckType
	for checkNode != nil && checkNode.Kind == ast.KindParenthesizedType {
		checkNode = checkNode.AsParenthesizedTypeNode().Type
	}
	nakedTP := ""
	if checkNode != nil && checkNode.Kind == ast.KindTypeReference {
		tr := checkNode.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if subst != nil {
				if _, ok := subst[tr.TypeName.Text()]; ok {
					nakedTP = tr.TypeName.Text()
				}
			}
		}
	}
	checkT := c.resolveTypeNode(ct.CheckType, subst, depth+1)
	if checkT == "" || checkT == "unknown" || isSyntheticMtp(checkT) {
		return "unknown"
	}
	hasInfer := hasInferTypeNode(ct.ExtendsType)
	extTags, hasExtTags := c.extractTypeNodeLiteralTags(ct.ExtendsType, c.activeLitSubst, 0)
	checkTags, hasCheckTags := c.extractTypeNodeLiteralTags(ct.CheckType, c.activeLitSubst, 0)

	evalOne := func(armType string, armLitTags []string, armSubst map[string]string, armLit map[string][]string, armNodes map[string]typeNodeBinding) string {
		prevLit := c.activeLitSubst
		c.activeLitSubst = armLit
		defer func() { c.activeLitSubst = prevLit }()
		prevNodes := c.activeTypeNodeSubst
		c.activeTypeNodeSubst = armNodes
		defer func() { c.activeTypeNodeSubst = prevNodes }()
		if hasInfer {
			inferOut := map[string]string{}
			prevFnOptMask := c.activeCheckFnOptMask
			if armType == checkT {
				c.activeCheckFnOptMask = c.extractFnOptParamMask(ct.CheckType, armSubst, c.activeFnOptParamSubst, 0)
			} else {
				c.activeCheckFnOptMask = nil
			}
			matched := c.matchInferTypePattern(ct.ExtendsType, armType, armSubst, inferOut, depth+1)
			c.activeCheckFnOptMask = prevFnOptMask
			if matched {
				trueSubst := map[string]string{}
				for k, v := range armSubst {
					trueSubst[k] = v
				}
				for k, v := range inferOut {
					trueSubst[k] = v
				}
				return c.resolveTypeNode(ct.TrueType, trueSubst, depth+1)
			}
			return c.resolveTypeNode(ct.FalseType, armSubst, depth+1)
		}
		matched := false
		if hasExtTags {
			if len(armLitTags) > 0 {
				matched = true
				for _, tg := range armLitTags {
					if !litTagMatchesAnyExtTag(tg, extTags) {
						matched = false
						break
					}
				}
			}
		} else {
			if len(armLitTags) > 0 && allBareNumericLitTags(armLitTags) && !c.typeNodeHasNumericLiteral(ct.ExtendsType, armNodes, 0) {
				extT := c.resolveTypeNode(ct.ExtendsType, armSubst, depth+1)
				matched = true
				for _, tg := range armLitTags {
					if !c.hirNumericLitTagFitsType(tg, extT) {
						matched = false
						break
					}
				}
			} else if armType == checkT || armNodes != nil {
				matched = c.hirTypeNodeExtends(ct.CheckType, ct.ExtendsType, armSubst, armLit, armNodes, armSubst, armLit, armNodes, depth+1)
			} else if c.typeNodeHasNumericLiteral(ct.ExtendsType, c.activeTypeNodeSubst, 0) {
				extNodes := map[string]typeNodeBinding{}
				for k, v := range c.activeTypeNodeSubst {
					if k != nakedTP {
						extNodes[k] = v
					}
				}
				matched = c.hirTypeNodeExtends(ct.CheckType, ct.ExtendsType, armSubst, armLit, extNodes, armSubst, armLit, extNodes, depth+1)
			} else {
				extT := c.resolveTypeNode(ct.ExtendsType, armSubst, depth+1)
				matched = c.hirTypeExtends(armType, extT)
			}
		}
		if matched {
			return c.resolveTypeNode(ct.TrueType, armSubst, depth+1)
		}
		return c.resolveTypeNode(ct.FalseType, armSubst, depth+1)
	}

	if nakedTP != "" {
		if checkT == "never" {
			return "never"
		}
		// Distribute over literal tags when the naked type param carries a union of literal/enum tags (e.g. `"a" | 1`, `5 | 128`, or enum `E`).
		if hasCheckTags && len(checkTags) > 1 {
			var results []string
			for _, tg := range checkTags {
				armSubst := map[string]string{}
				for k, v := range subst {
					armSubst[k] = v
				}
				armType := c.hirTypeForLitTag(tg, checkT)
				armSubst[nakedTP] = armType
				armLit := map[string][]string{}
				for k, v := range c.activeLitSubst {
					armLit[k] = v
				}
				armLit[nakedTP] = []string{tg}
				armNodes := map[string]typeNodeBinding{}
				for k, v := range c.activeTypeNodeSubst {
					if k != nakedTP {
						armNodes[k] = v
					}
				}
				r := evalOne(armType, []string{tg}, armSubst, armLit, armNodes)
				if r != "" && r != "never" {
					results = append(results, r)
				}
			}
			if len(results) == 0 {
				return "never"
			}
			return types.CanonicalUnion(results)
		}
		// Distribute over mixed AST union arms (e.g. `i8 | 5`, `i8 | 128`, or nested union aliases) before HIR erases literals to `i32`/`f64`.
		if tb, okTB := c.activeTypeNodeSubst[nakedTP]; okTB && c.typeNodeHasNumericLiteral(tb.node, tb.nodes, 0) {
			if uArms := c.expandUnionTypeNodeArms(tb.node, tb.subst, tb.lit, tb.nodes, 0); len(uArms) > 1 {
				var results []string
				for _, uArm := range uArms {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armResolved := c.resolveTypeNodeInCtx(uArm.node, uArm.subst, uArm.lit, uArm.nodes, depth+1)
					armSubst[nakedTP] = armResolved
					armLit := map[string][]string{}
					for k, v := range c.activeLitSubst {
						if k != nakedTP {
							armLit[k] = v
						}
					}
					var armTags []string
					if tgs, okT := c.extractTypeNodeLiteralTags(uArm.node, uArm.lit, 0); okT && len(tgs) > 0 {
						armLit[nakedTP] = tgs
						armTags = tgs
					}
					armNodes := map[string]typeNodeBinding{}
					for k, v := range c.activeTypeNodeSubst {
						armNodes[k] = v
					}
					armNodes[nakedTP] = uArm
					r := evalOne(armResolved, armTags, armSubst, armLit, armNodes)
					if r != "" && r != "never" {
						results = append(results, r)
					}
				}
				if len(results) == 0 {
					return "never"
				}
				return types.CanonicalUnion(results)
			}
		}
		if arms := types.SplitUnionTopLevel(checkT); len(arms) > 1 {
			var results []string
			for _, arm := range arms {
				armSubst := map[string]string{}
				for k, v := range subst {
					armSubst[k] = v
				}
				armSubst[nakedTP] = arm
				armLit := map[string][]string{}
				for k, v := range c.activeLitSubst {
					if k != nakedTP {
						armLit[k] = v
					}
				}
				r := evalOne(arm, nil, armSubst, armLit, nil)
				if r != "" && r != "never" {
					results = append(results, r)
				}
			}
			if len(results) == 0 {
				return "never"
			}
			return types.CanonicalUnion(results)
		}
	}
	return evalOne(checkT, checkTags, subst, c.activeLitSubst, c.activeTypeNodeSubst)
}

func removeUndefinedUnion(t string) string {
	parts := types.SplitUnionTopLevel(t)
	if len(parts) <= 1 {
		if t == "undefined" {
			return "never"
		}
		return t
	}
	var kept []string
	for _, p := range parts {
		if p != "undefined" {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return "never"
	}
	return types.CanonicalUnion(kept)
}
