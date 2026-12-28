// SPDX-License-Identifier: Apache-2.0
// Partial/Required/Readonly/DeepReadonly type builders, scratch pruning, and layout hashing.
package hir

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) makePartialOrRequiredType(t string, isPartial bool, argNode *ast.Node, subst map[string]string, depth int) (string, bool) {
	if t == "" || depth > 16 {
		return "", false
	}
	if parts := types.SplitUnionTopLevel(t); len(parts) > 1 {
		if argNode != nil {
			if entries := c.extractTupleOptUnion(argNode, subst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(entries) > 0 {
				out := make([]string, 0, len(entries))
				for _, ent := range entries {
					if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
						out = append(out, ent.armType)
						continue
					}
					if elems, isRO, isTup := types.ParseTupleOrEmpty(ent.armType); isTup {
						if len(elems) == 0 {
							out = append(out, ent.armType)
							continue
						}
						mapped := make([]string, len(elems))
						for i, el := range elems {
							if isPartial {
								mapped[i] = types.AddUndefinedUnion(el)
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
						out = append(out, res)
						continue
					}
					if mapped, okM := c.makePartialOrRequiredType(ent.armType, isPartial, nil, subst, depth+1); okM {
						out = append(out, mapped)
					} else {
						out = append(out, ent.armType)
					}
				}
				return types.CanonicalUnion(out), true
			}
		}
		unwrapped := argNode
		armSubst := subst
		prevTupleOpt := c.activeTupleOptSubst
		prevTupleUnion := c.activeTupleOptUnion
		restoreOpt := false
		for step := 0; step < 8 && unwrapped != nil; step++ {
			for unwrapped != nil && unwrapped.Kind == ast.KindParenthesizedType {
				unwrapped = unwrapped.AsParenthesizedTypeNode().Type
			}
			if unwrapped == nil || unwrapped.Kind != ast.KindTypeReference {
				break
			}
			tr := unwrapped.AsTypeReferenceNode()
			refName := schema.EntityNameText(tr.TypeName)
			if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && c.activeTupleOptUnion != nil {
				if entries, ok := c.activeTupleOptUnion[refName]; ok && len(entries) > 0 {
					out := make([]string, 0, len(entries))
					for _, ent := range entries {
						if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
							out = append(out, ent.armType)
							continue
						}
						subOpt := map[string][]bool{}
						for k, v := range c.activeTupleOptSubst {
							subOpt[k] = v
						}
						if ent.mask != nil {
							subOpt[refName] = ent.mask
						} else {
							delete(subOpt, refName)
						}
						subUnion := map[string][]tupleOptEntry{}
						for k, v := range c.activeTupleOptUnion {
							if k != refName {
								subUnion[k] = v
							}
						}
						savedO, savedU := c.activeTupleOptSubst, c.activeTupleOptUnion
						c.activeTupleOptSubst = subOpt
						c.activeTupleOptUnion = subUnion
						mapped, okM := c.makePartialOrRequiredType(ent.armType, isPartial, unwrapped, armSubst, depth+1)
						c.activeTupleOptSubst = savedO
						c.activeTupleOptUnion = savedU
						if okM {
							out = append(out, mapped)
						} else {
							out = append(out, ent.armType)
						}
					}
					if restoreOpt {
						c.activeTupleOptSubst = prevTupleOpt
						c.activeTupleOptUnion = prevTupleUnion
					}
					return types.CanonicalUnion(out), true
				}
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
			if sym == nil {
				break
			}
			aliasDecl, ok := c.typeAliases[sym]
			if !ok {
				break
			}
			ad := aliasDecl.AsTypeAliasDeclaration()
			nextSubst := map[string]string{}
			nextOpt := map[string][]bool{}
			nextUnion := map[string][]tupleOptEntry{}
			if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
				var taStrs []string
				if tr.TypeArguments != nil {
					for _, ta := range tr.TypeArguments.Nodes {
						taStrs = append(taStrs, c.resolveTypeNode(ta, armSubst, depth+1))
					}
				}
				filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, taStrs, nil, armSubst, nil)
				for i, tp := range ad.TypeParameters.Nodes {
					if tp.Name() == nil {
						continue
					}
					tpName := tp.Name().Text()
					if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
						nextSubst[tpName] = filled[i]
					}
					var rawArg *ast.Node
					if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
						rawArg = tr.TypeArguments.Nodes[i]
					} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
						rawArg = def
					}
					if rawArg != nil {
						if m := c.extractTupleOptMask(rawArg, armSubst, c.activeTupleOptSubst, 0); m != nil {
							nextOpt[tpName] = m
						}
						if u := c.extractTupleOptUnion(rawArg, armSubst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(u) > 0 {
							nextUnion[tpName] = u
						}
					}
				}
			}
			armSubst = nextSubst
			c.activeTupleOptSubst = nextOpt
			c.activeTupleOptUnion = nextUnion
			restoreOpt = true
			unwrapped = ad.Type
		}
		if restoreOpt {
			defer func() {
				c.activeTupleOptSubst = prevTupleOpt
				c.activeTupleOptUnion = prevTupleUnion
			}()
		}
		if unwrapped != nil && unwrapped.Kind == ast.KindUnionType {
			uNodes := unwrapped.AsUnionTypeNode().Types.Nodes
			out := make([]string, 0, len(uNodes))
			for _, uArm := range uNodes {
				armT := c.resolveTypeNode(uArm, armSubst, depth+1)
				if armT == "null" || armT == "undefined" || armT == "never" || armT == "void" {
					out = append(out, armT)
				} else if mapped, ok := c.makePartialOrRequiredType(armT, isPartial, uArm, armSubst, depth+1); ok {
					out = append(out, mapped)
				} else {
					out = append(out, armT)
				}
			}
			return types.CanonicalUnion(out), true
		}
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else if mapped, ok := c.makePartialOrRequiredType(p, isPartial, nil, subst, depth+1); ok {
				out[i] = mapped
			} else {
				out[i] = p
			}
		}
		return types.CanonicalUnion(out), true
	}
	if el, isRO, isArr := types.ParseArrayLikeElem(t); isArr {
		mappedEl := removeUndefinedUnion(el)
		if isPartial {
			mappedEl = types.AddUndefinedUnion(el)
		}
		if isRO {
			return "ReadonlyArray<" + mappedEl + ">", true
		}
		return "Array<" + mappedEl + ">", true
	}
	if elems, isRO, isTup := types.ParseTupleOrEmpty(t); isTup {
		if len(elems) == 0 {
			return t, true
		}
		var optMask []bool
		if !isPartial {
			optMask = c.extractTupleOptMask(argNode, subst, c.activeTupleOptSubst, 0)
		}
		mapped := make([]string, len(elems))
		for i, el := range elems {
			if isPartial {
				mapped[i] = types.AddUndefinedUnion(el)
			} else if i < len(optMask) && optMask[i] {
				mapped[i] = removeUndefinedUnion(el)
			} else {
				mapped[i] = el
			}
		}
		res := "[" + strings.Join(mapped, ",") + "]"
		if isRO {
			return "ro:" + res, true
		}
		return res, true
	}
	if td := c.typeByID[t]; td != nil {
		c.ensureTypePopulated(td)
		var fields []schema.Field
		var methods []schema.MethodSlot
		seenField := map[string]bool{}
		for _, f := range td.Fields {
			seenField[f.Name] = true
			if isPartial {
				fields = append(fields, schema.Field{Name: f.Name, Type: types.AddUndefinedUnion(f.Type), Readonly: f.Readonly, Optional: true})
			} else {
				ft := f.Type
				if f.Optional {
					ft = removeUndefinedUnion(ft)
				}
				fields = append(fields, schema.Field{Name: f.Name, Type: ft, Readonly: f.Readonly, Optional: false})
			}
		}
		for _, m := range td.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
				continue
			}
			ps, rt := c.resolveMethodSlotSig(m)
			if m.Kind == "method" {
				methods = append(methods, schema.MethodSlot{
					Name:       m.Name,
					Kind:       "method",
					Optional:   isPartial,
					ParamTypes: ps,
					ReturnType: rt,
				})
				continue
			}
			if isPartial {
				switch m.Kind {
				case "getter":
					if !seenField[m.Name] {
						seenField[m.Name] = true
						gt := rt
						if gt == "" {
							gt = "unknown"
						}
						fields = append(fields, schema.Field{
							Name:     m.Name,
							Type:     types.AddUndefinedUnion(gt),
							Readonly: c.findMethod(td, m.Name, "setter") == nil,
							Optional: true,
						})
					}
				case "setter":
					if !seenField[m.Name] && c.findMethod(td, m.Name, "getter") == nil {
						seenField[m.Name] = true
						st := "unknown"
						if len(ps) > 0 && ps[0] != "" {
							st = ps[0]
						}
						methods = append(methods, schema.MethodSlot{
							Name:       m.Name,
							Kind:       "setter",
							Optional:   true,
							ParamTypes: []string{types.AddUndefinedUnion(st)},
							ReturnType: "void",
						})
					}
				}
			} else {
				reqPs := ps
				if m.Kind == "setter" && m.Optional && len(ps) > 0 {
					reqPs = make([]string, len(ps))
					for i, p := range ps {
						reqPs[i] = removeUndefinedUnion(p)
					}
				}
				methods = append(methods, schema.MethodSlot{
					Name:       m.Name,
					Kind:       m.Kind,
					ParamTypes: reqPs,
					ReturnType: rt,
				})
			}
		}
		if len(fields) > 0 || len(methods) > 0 || c.structLitOpenVal[td.ID] != "" {
			return c.internStructLitWithOpenVal(fields, methods, c.structLitOpenVal[td.ID]), true
		}
		if td.Kind == "struct_lit" {
			return t, true
		}
	}
	return "", false
}

func (c *hirCompiler) makeReadonlyType(t string, depth int) string {
	if t == "" || depth > 16 {
		return t
	}
	if strings.HasPrefix(t, "ro:") {
		return t
	}
	if parts := types.SplitUnionTopLevel(t); len(parts) > 1 {
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else {
				out[i] = c.makeReadonlyType(p, depth+1)
			}
		}
		return types.CanonicalUnion(out)
	}
	if el, ok := types.ParseGenericArg(t, "Array"); ok {
		return "ReadonlyArray<" + el + ">"
	}
	if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
		return "ro:" + t
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return t
		}
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" || td.Kind == "interface" || td.Kind == "struct_lit" {
			roID := "ro:" + td.ID
			if existing := c.typeByID[roID]; existing != nil {
				if !c.populatedType[roID] && !c.populatingType[td.ID] {
					c.ensureTypePopulated(td)
					c.populateReadonlyView(existing, td)
				}
				return roID
			}
			roTD := &schema.TypeDecl{
				ID:            roID,
				Name:          "Readonly<" + td.Name + ">",
				Kind:          "interface",
				ModulePath:    td.ModulePath,
				NumericTypeID: c.nextTypeID,
				Span:          td.Span,
			}
			c.nextTypeID++
			c.typeByID[roID] = roTD
			c.readonlyViewBase[roID] = td.ID
			c.types = append(c.types, roTD)
			if !c.populatingType[td.ID] {
				c.ensureTypePopulated(td)
				c.populateReadonlyView(roTD, td)
			}
			return roID
		}
	}
	return t
}

func (c *hirCompiler) makeDeepReadonlyType(t string, depth int) string {
	if t == "" || depth > 16 {
		return t
	}
	if strings.HasPrefix(t, "ro:deep:") {
		return t
	}
	if prelude.ScalarTypes[t] || t == "string" || t == "void" || t == "null" || t == "undefined" || t == "never" || t == "unknown" || t == "StringView" || t == "ByteReader" || prelude.IsVecMathType(t) {
		return t
	}
	if _, ok := types.ParseGenericArg(t, "Handle"); ok {
		return t
	}
	if parts := types.SplitUnionTopLevel(t); len(parts) > 1 {
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else {
				out[i] = c.makeDeepReadonlyType(p, depth+1)
			}
		}
		return types.CanonicalUnion(out)
	}
	if params, ret, ok := types.ParseFnSigType(t); ok {
		return types.FormatFnSigType(params, c.makeDeepReadonlyType(ret, depth+1))
	}
	if strings.HasPrefix(t, "ro:") {
		if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
			return c.makeDeepReadonlyType(baseID, depth+1)
		}
		rest := t[3:]
		if elems, _, isTuple := types.ParseTupleOrEmpty(rest); isTuple {
			if len(elems) == 0 {
				return "ro:[]"
			}
			out := make([]string, len(elems))
			for i, el := range elems {
				out[i] = c.makeDeepReadonlyType(el, depth+1)
			}
			return "ro:[" + strings.Join(out, ",") + "]"
		}
		return t
	}
	if el, ok := types.ParseGenericArg(t, "Array"); ok {
		return "ReadonlyArray<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "ReadonlyArray"); ok {
		return "ReadonlyArray<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "Span"); ok {
		return "ReadSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "ReadSpan"); ok {
		return "ReadSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "ScratchSpan"); ok {
		return "ReadScratchSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "ReadScratchSpan"); ok {
		return "ReadScratchSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "StorageBuffer"); ok {
		return "StorageReadBuffer<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "StorageReadBuffer"); ok {
		return "StorageReadBuffer<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "BindlessBuffers"); ok {
		return "BindlessBuffers<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "BindlessTextures2D"); ok {
		return "BindlessTextures2D<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "PushConstants"); ok {
		return "PushConstants<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "GpuTexture2D"); ok {
		return "GpuTexture2D<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if k, v, ok := types.ParseTwoGenericArgs(t, "Map"); ok {
		return "ReadonlyMap<" + c.makeDeepReadonlyType(k, depth+1) + "," + c.makeDeepReadonlyType(v, depth+1) + ">"
	}
	if k, v, ok := types.ParseTwoGenericArgs(t, "ReadonlyMap"); ok {
		return "ReadonlyMap<" + c.makeDeepReadonlyType(k, depth+1) + "," + c.makeDeepReadonlyType(v, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "Set"); ok {
		return "ReadonlySet<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := types.ParseGenericArg(t, "ReadonlySet"); ok {
		return "ReadonlySet<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if elems, _, isTuple := types.ParseTupleOrEmpty(t); isTuple {
		if len(elems) == 0 {
			return "ro:[]"
		}
		out := make([]string, len(elems))
		for i, el := range elems {
			out[i] = c.makeDeepReadonlyType(el, depth+1)
		}
		return "ro:[" + strings.Join(out, ",") + "]"
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return t
		}
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" || td.Kind == "interface" || td.Kind == "struct_lit" {
			roID := "ro:deep:" + td.ID
			if existing := c.typeByID[roID]; existing != nil {
				if !c.populatedType[roID] && !c.populatingType[roID] && !c.populatingType[td.ID] {
					c.ensureTypePopulated(td)
					c.populateReadonlyView(existing, td)
				}
				return roID
			}
			roTD := &schema.TypeDecl{
				ID:            roID,
				Name:          "DeepReadonly<" + td.Name + ">",
				Kind:          "interface",
				ModulePath:    td.ModulePath,
				NumericTypeID: c.nextTypeID,
				Span:          td.Span,
			}
			c.nextTypeID++
			c.typeByID[roID] = roTD
			c.readonlyViewBase[roID] = td.ID
			c.types = append(c.types, roTD)
			if !c.populatingType[td.ID] {
				c.ensureTypePopulated(td)
				c.populateReadonlyView(roTD, td)
			}
			return roID
		}
	}
	return t
}

func (c *hirCompiler) makeExprDeepReadonly(e *schema.Expr, depth int) {
	if e == nil || depth > 16 {
		return
	}
	switch e.Kind {
	case "object_lit":
		propTypes := map[string]string{}
		for i := range e.Props {
			c.makeExprDeepReadonly(e.Props[i].Value, depth+1)
			if !e.Props[i].Spread && e.Props[i].Key != "" && e.Props[i].Value != nil {
				propTypes[e.Props[i].Key] = e.Props[i].Value.Type
			}
		}
		if td := c.typeByID[e.Type]; td != nil && td.Kind == "struct_lit" && (len(td.Fields) > 0 || len(td.Methods) > 0) {
			roFields := make([]schema.Field, len(td.Fields))
			for i, f := range td.Fields {
				f.Readonly = true
				if pt, ok := propTypes[f.Name]; ok && pt != "" {
					f.Type = pt
				}
				roFields[i] = f
			}
			e.Type = c.internStructLitWithOpenVal(roFields, td.Methods, c.structLitOpenVal[td.ID])
		}
	case "spread":
		c.makeExprDeepReadonly(e.Left, depth+1)
		if e.Left != nil {
			e.Type = e.Left.Type
		}
	case "array_lit", "tuple_lit":
		for _, a := range e.Args {
			c.makeExprDeepReadonly(a, depth+1)
		}
		if e.Kind == "tuple_lit" || (e.Kind == "array_lit" && len(e.Args) == 0) {
			var ts []string
			for _, a := range e.Args {
				if a.Kind == "spread" {
					if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(a.Type)); isTup {
						ts = append(ts, tupElems...)
						continue
					}
				}
				ts = append(ts, a.Type)
			}
			e.Type = "ro:[" + strings.Join(ts, ",") + "]"
		} else if el, ok := types.ParseGenericArg(e.Type, "Array"); ok {
			var elemTypes []string
			for _, a := range e.Args {
				if a.Kind == "spread" {
					if se := types.ExtractIndexableElems(types.RemoveNullishUnion(a.Type)); len(se) > 0 {
						elemTypes = append(elemTypes, se...)
						continue
					}
				}
				if a.Type != "" {
					elemTypes = append(elemTypes, a.Type)
				}
			}
			if len(elemTypes) > 0 {
				e.Type = "ReadonlyArray<" + types.CanonicalUnion(elemTypes) + ">"
			} else {
				e.Type = "ReadonlyArray<" + el + ">"
			}
		} else if el, ok := types.ParseGenericArg(e.Type, "ReadonlyArray"); ok {
			e.Type = "ReadonlyArray<" + el + ">"
		}
	case "ternary":
		c.makeExprDeepReadonly(e.Then, depth+1)
		c.makeExprDeepReadonly(e.Else, depth+1)
		if e.Then != nil && e.Else != nil {
			e.Type = types.CanonicalUnion([]string{e.Then.Type, e.Else.Type})
		}
	}
}

func isAnonObjectLikeTypeNode(tn *ast.Node) bool {
	for tn != nil {
		switch tn.Kind {
		case ast.KindParenthesizedType:
			tn = tn.AsParenthesizedTypeNode().Type
		case ast.KindTypeOperator:
			to := tn.AsTypeOperatorNode()
			if to.Operator == ast.KindReadonlyKeyword {
				tn = to.Type
			} else {
				return false
			}
		case ast.KindTypeReference:
			tr := tn.AsTypeReferenceNode()
			if schema.EntityNameText(tr.TypeName) == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				tn = tr.TypeArguments.Nodes[0]
				continue
			}
			return false
		case ast.KindTypeLiteral, ast.KindIntersectionType:
			return true
		default:
			return false
		}
	}
	return false
}

func (c *hirCompiler) pruneUnreferencedScratchStructLits(rootTD *schema.TypeDecl, beforeIdx int) {
	if rootTD == nil || beforeIdx >= len(c.types) {
		return
	}
	isScratch := func(nt *schema.TypeDecl) bool {
		return nt.Kind == "struct_lit" || strings.HasPrefix(nt.ID, "ro:struct_lit:")
	}
	candSet := map[string]*schema.TypeDecl{}
	for _, nt := range c.types[beforeIdx:] {
		if isScratch(nt) {
			candSet[nt.ID] = nt
		}
	}
	if len(candSet) == 0 {
		return
	}
	reachable := map[string]bool{}
	var markFromStr func(s string)
	var markFromTD func(td *schema.TypeDecl)
	markFromStr = func(s string) {
		if s == "" || !strings.Contains(s, "struct_lit:") {
			return
		}
		for cid, ctd := range candSet {
			if !reachable[cid] && containsExactTypeToken(s, cid) {
				reachable[cid] = true
				markFromTD(ctd)
			}
		}
	}
	markFromTD = func(td *schema.TypeDecl) {
		if td == nil {
			return
		}
		if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
			if ctd := candSet[baseID]; ctd != nil && !reachable[baseID] {
				reachable[baseID] = true
				markFromTD(ctd)
			}
		}
		for _, f := range td.Fields {
			markFromStr(f.Type)
		}
		for _, m := range td.Methods {
			for _, pt := range m.ParamTypes {
				markFromStr(pt)
			}
			markFromStr(m.ReturnType)
		}
		if ov := c.structLitOpenVal[td.ID]; ov != "" {
			markFromStr(ov)
		}
	}
	markFromTD(rootTD)
	kept := c.types[:beforeIdx]
	for _, nt := range c.types[beforeIdx:] {
		if isScratch(nt) && !reachable[nt.ID] {
			delete(c.typeByID, nt.ID)
			delete(c.structLitOpenVal, nt.ID)
			delete(c.readonlyViewBase, nt.ID)
			delete(c.populatedType, nt.ID)
			for sk, st := range c.structLits {
				if st == nt {
					delete(c.structLits, sk)
					break
				}
			}
			continue
		}
		kept = append(kept, nt)
	}
	c.types = kept
}

func (c *hirCompiler) aliasBodyIsObjectLike(tn *ast.Node, seen map[*ast.Symbol]bool) bool {
	for tn != nil {
		switch tn.Kind {
		case ast.KindParenthesizedType:
			tn = tn.AsParenthesizedTypeNode().Type
		case ast.KindTypeOperator:
			to := tn.AsTypeOperatorNode()
			if to.Operator == ast.KindReadonlyKeyword {
				tn = to.Type
			} else {
				return false
			}
		case ast.KindTypeLiteral, ast.KindIntersectionType:
			return true
		case ast.KindTypeReference:
			tr := tn.AsTypeReferenceNode()
			if schema.EntityNameText(tr.TypeName) == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				tn = tr.TypeArguments.Nodes[0]
				continue
			}
			s := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
			if s != nil && !seen[s] {
				if nextDecl, ok := c.typeAliases[s]; ok {
					seen[s] = true
					tn = nextDecl.AsTypeAliasDeclaration().Type
					continue
				}
			}
			return false
		case ast.KindImportType:
			it := tn.AsImportTypeNode()
			if !it.IsTypeOf && it.Qualifier != nil {
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); s != nil && !seen[s] {
					if nextDecl, ok := c.typeAliases[s]; ok {
						seen[s] = true
						tn = nextDecl.AsTypeAliasDeclaration().Type
						continue
					}
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

func isTypeTokenDelimiter(b byte) bool {
	switch b {
	case '<', '>', ',', '|', '(', ')', '[', ']', ';', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

func containsExactTypeToken(s, tok string) bool {
	if tok == "" || len(s) < len(tok) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(s[start:], tok)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(tok)
		leftOK := abs == 0 || isTypeTokenDelimiter(s[abs-1]) || (abs >= 2 && s[abs-2] == '-' && s[abs-1] == '>')
		rightOK := end == len(s) || isTypeTokenDelimiter(s[end]) || (end+2 <= len(s) && s[end] == '-' && s[end+1] == '>')
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func replaceExactTypeToken(s, tok, repl string) string {
	if tok == "" || len(s) < len(tok) {
		return s
	}
	var b strings.Builder
	start := 0
	for start < len(s) {
		idx := strings.Index(s[start:], tok)
		if idx < 0 {
			b.WriteString(s[start:])
			break
		}
		abs := start + idx
		end := abs + len(tok)
		leftOK := abs == 0 || isTypeTokenDelimiter(s[abs-1]) || (abs >= 2 && s[abs-2] == '-' && s[abs-1] == '>')
		rightOK := end == len(s) || isTypeTokenDelimiter(s[end]) || (end+2 <= len(s) && s[end] == '-' && s[end+1] == '>')
		if leftOK && rightOK {
			b.WriteString(s[start:abs])
			b.WriteString(repl)
			start = end
		} else {
			b.WriteString(s[start : abs+1])
			start = abs + 1
		}
	}
	return b.String()
}

func computeAliasLayoutHash(td *schema.TypeDecl) {
	if td == nil {
		return
	}
	var lParts []string
	lParts = append(lParts, "alias:"+td.Name)
	for _, f := range td.Fields {
		lParts = append(lParts, fmt.Sprintf("%s:%s:%v:%v", f.Name, f.Type, f.Readonly, f.Optional))
	}
	for _, m := range td.Methods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		lParts = append(lParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	td.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
}

func computeStructLitKey(fields []schema.Field, methods []schema.MethodSlot, openRecordVal string) string {
	sorted := make([]schema.Field, len(fields))
	copy(sorted, fields)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	sortedMethods := make([]schema.MethodSlot, len(methods))
	copy(sortedMethods, methods)
	sort.Slice(sortedMethods, func(i, j int) bool {
		if sortedMethods[i].Kind != sortedMethods[j].Kind {
			return sortedMethods[i].Kind < sortedMethods[j].Kind
		}
		return sortedMethods[i].Name < sortedMethods[j].Name
	})
	keyParts := make([]string, 0, len(sorted)+len(sortedMethods)+1)
	for _, f := range sorted {
		opt := ""
		if f.Optional {
			opt = "?"
		}
		ro := ""
		if f.Readonly {
			ro = "ro:"
		}
		keyParts = append(keyParts, ro+f.Name+opt+":"+f.Type)
	}
	for _, m := range sortedMethods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		keyParts = append(keyParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	if openRecordVal != "" {
		keyParts = append(keyParts, "[string]:"+openRecordVal)
	}
	return "{" + strings.Join(keyParts, ";") + "}"
}

func computeStructLitLayoutHash(fields []schema.Field, methods []schema.MethodSlot, openRecordVal string) string {
	return sha256Prefixed("tsfg.layout.v1\x00", computeStructLitKey(fields, methods, openRecordVal))
}

func (c *hirCompiler) aliasCanonicalID(aliasDecl *ast.Node, filled []string) (string, string) {
	declSF := ast.GetSourceFileOfNode(aliasDecl)
	ad := aliasDecl.AsTypeAliasDeclaration()
	baseName := "alias"
	if ad.Name() != nil {
		baseName = ad.Name().Text()
	}
	fullName := baseName
	if ns := qualifiedDeclPrefix(aliasDecl); ns != "" {
		fullName = ns + "." + baseName
	}
	if aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock {
		fullName = fmt.Sprintf("%s@%d", fullName, aliasDecl.Pos())
	}
	fileName := ""
	if declSF != nil {
		fileName = declSF.FileName()
	}
	if len(filled) > 0 {
		suffix := monoSpecSuffix(filled)
		return fmt.Sprintf("alias:%s:%s__%s", fileName, fullName, suffix), fmt.Sprintf("%s__%s", fullName, suffix)
	}
	return fmt.Sprintf("alias:%s:%s", fileName, fullName), fullName
}
