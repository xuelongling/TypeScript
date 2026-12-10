// SPDX-License-Identifier: Apache-2.0
// Covariant subtyping, unsafe scalar downcast detection, and nested mutable invariance checks.
package compat

import (
	"slices"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) IsUnsafeScalarDowncast(tp, ap string, depth int) bool {
	if tp == "" || ap == "" || tp == ap || ap == "never" || tp == "null" || tp == "undefined" {
		return false
	}
	if ap == "null" || ap == "undefined" {
		if depth == 0 {
			return false
		}
		if tp == "unknown" || c.IsEmptyOrTopObject(tp) || slices.Contains(types.SplitUnionTopLevel(tp), ap) {
			return false
		}
		return true
	}
	if depth > 64 {
		return true
	}
	pairKey := tp + "\x00" + ap
	if c.downcastActive[pairKey] {
		return false
	}
	c.downcastActive[pairKey] = true
	defer delete(c.downcastActive, pairKey)
	if depth > 0 {
		if apParts := types.SplitUnionTopLevel(ap); len(apParts) > 1 {
			for _, a := range apParts {
				if c.IsUnsafeScalarDowncast(tp, a, depth+1) {
					return true
				}
				if a != tp && a != "never" {
					hadErr, _ := c.host.RunSpeculative(func() {
						c.CheckScalarCompatDepth(tp, a, nil, nil, 0)
					})
					if hadErr {
						return true
					}
				}
			}
			return false
		}
		if tpParts := types.SplitUnionTopLevel(tp); len(tpParts) > 1 {
			if slices.Contains(tpParts, ap) {
				return false
			}
			if ap == "unknown" || c.IsEmptyOrTopObject(ap) {
				for _, t := range tpParts {
					if c.IsUnsafeScalarDowncast(t, ap, depth+1) {
						return true
					}
				}
				return false
			}
			// Concrete `ap` into union `tp`: safe if ANY arm of `tp` safely accepts `ap`.
			for _, t := range tpParts {
				if (t == ap || c.TypesCanOverlapNonScalar(t, ap)) && !c.IsUnsafeScalarDowncast(t, ap, depth+1) {
					return false
				}
			}
			for _, t := range tpParts {
				if c.IsUnsafeScalarDowncast(t, ap, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if depth > 0 && prelude.ScalarTypes[tp] && prelude.ScalarTypes[ap] && tp != ap && tp != "bool" && ap != "bool" {
		return true
	}
	// 0. Leaf erased/top downcasts: `unknown`, `void`, and empty top `{}`/`Object` cannot downcast into
	// ANY concrete scalar, `string`, container, tuple, function, class, value, component, or non-empty struct/interface
	// (distinct concrete non-erased types like `string` vs `f32` or `IA` vs `IB` remain handled by `checkScalarCompat`,
	// preserving tagged-union narrowing across disjoint concrete arms like `string[] | f32[]` or `IA | IB`).
	if tp != "unknown" && tp != "void" && !c.IsEmptyOrTopObject(tp) {
		if ap == "unknown" || ap == "void" || c.IsEmptyOrTopObject(ap) {
			return true
		}
		if ap == "Function" && tp != "Function" {
			return true
		}
	}
	if IsSyntheticMtp(tp) {
		return ap != tp
	}
	if IsSyntheticMtp(ap) {
		return tp != ap && tp != "unknown" && !c.IsEmptyOrTopObject(tp)
	}
	if unsafe, handled := c.IsVecScratchBinaryUnsafeDowncast(tp, ap, depth); handled {
		return unsafe
	}
	// 1. Direct top/erased or missing-member cast into a non-nominal layout
	if c.isNonNominalLayout(tp) {
		if ap == "void" || c.IsEmptyOrTopObject(ap) {
			return true
		}
		if (tp == "StringView" || types.IsParameterizedContainerOrFn(tp)) && c.typeByID[ap] != nil {
			_, _, isRec := types.ParseTwoGenericArgs(tp, "Record")
			_, _, isFn := types.ParseFnSigType(tp)
			hasCallSig := isFn && c.host.FindMethod(c.typeByID[ap], "__call__", "call_sig") != nil
			if !isRec && !hasCallSig {
				return true
			}
		}
		if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil {
			if tdT.Kind == "class" && tdA.Kind == "class" && c.IsSubclassOf(tdT, tdA) {
				// Sound nominal downcast at depth 0 ONLY when every type param of `Sub<T>` is fixed by `Base<T>`.
				if depth > 0 || !c.allClassTypeParamsFixedByAncestor(tdT, tdA) {
					return true
				}
			} else if tdT.Kind == "class" && len(c.classTypeSubst[tp]) > 0 && (tdA.Kind == "interface" || tdA.Kind == "struct_lit") {
				// Sound generic interface-to-class downcast at depth 0 ONLY when `Sub<T>` declares `implements` fixing all type params!
				if depth > 0 || !c.allClassTypeParamsFixedByInterface(tdT, tdA) {
					return true
				}
			} else if !c.IsSubclassOf(tdA, tdT) && !c.typeHasAllScalarMembers(tdA, tdT) {
				return true
			}
		}
	}
	// At depth > 0 (inside containers, tuples, object fields, or function signatures),
	// nominal downcasts (`Base -> Sub` or `Iface -> Impl`) cannot be dynamically checked per element/call!
	if depth > 0 {
		if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil && tdT.ID != tdA.ID {
			if !c.IsSubclassOf(tdA, tdT) {
				if c.IsSubclassOf(tdT, tdA) {
					return true
				}
				if (tdT.Kind == "class" || tdT.Kind == "value" || tdT.Kind == "component") &&
					(tdA.Kind == "interface" || tdA.Kind == "struct_lit") &&
					(slices.Contains(tdT.Implements, tdA.ID) || c.TypeStructurallyHasShape(tdT, tdA)) {
					return true
				}
			}
		}
	}
	// 2. Recursive checks across nested containers, tuples, function signatures, and struct/interface members
	for _, wrap := range types.SingleArgContainers {
		if e1, ok1 := types.ParseGenericArg(tp, wrap); ok1 {
			if e2, ok2 := types.ParseGenericArg(ap, wrap); ok2 {
				return c.IsUnsafeScalarDowncast(e1, e2, depth+1)
			}
		}
	}
	if e1, ok1 := types.ExtractPromiseElem(tp); ok1 {
		if e2, ok2 := types.ExtractPromiseElem(ap); ok2 {
			return c.IsUnsafeScalarDowncast(e1, e2, depth+1)
		}
	}
	if e1, ok1 := types.ExtractIndexableElem(tp); ok1 {
		_, isMutArr := types.ParseGenericArg(tp, "Array")
		_, isMutSpan := types.ParseGenericArg(tp, "Span")
		_, isMutSB := types.ParseGenericArg(tp, "StorageBuffer")
		if (isMutArr || isMutSpan || isMutSB) && types.IsReadOnlyIndexableType(ap) {
			return true
		}
		if e2s := types.ExtractIndexableElems(ap); len(e2s) > 0 {
			for _, e2 := range e2s {
				if c.IsUnsafeScalarDowncast(e1, e2, depth+1) {
					return true
				}
			}
			return false
		}
	}
	for _, twoWrap := range types.TwoArgContainers {
		if k1, v1, ok1 := types.ParseTwoGenericArgs(tp, twoWrap); ok1 {
			if k2, v2, ok2 := types.ParseTwoGenericArgs(ap, twoWrap); ok2 {
				return c.IsUnsafeScalarDowncast(k1, k2, depth+1) || c.IsUnsafeScalarDowncast(v1, v2, depth+1)
			}
			if twoWrap == "ReadonlyMap" {
				if k2, v2, ok2 := types.ParseTwoGenericArgs(ap, "Map"); ok2 {
					return c.IsUnsafeScalarDowncast(k1, k2, depth+1) || c.IsUnsafeScalarDowncast(v1, v2, depth+1)
				}
			}
		}
	}
	if _, v1, isRec := types.ParseTwoGenericArgs(tp, "Record"); isRec {
		if tdA := c.typeByID[ap]; tdA != nil {
			c.host.EnsureTypePopulated(tdA)
			for _, f := range tdA.Fields {
				if c.IsUnsafeScalarDowncast(v1, f.Type, depth+1) {
					return true
				}
			}
			if ov := c.structLitOpenVal[tdA.ID]; ov != "" {
				if c.IsUnsafeScalarDowncast(v1, ov, depth+1) {
					return true
				}
			}
			for _, m := range tdA.Methods {
				if m.Kind == "getter" {
					r := m.ReturnType
					if fn := c.fnByID[m.FunctionID]; fn != nil {
						r = c.host.EnsureFunctionReturnType(fn)
					}
					if r != "" && c.IsUnsafeScalarDowncast(v1, r, depth+1) {
						return true
					}
				}
			}
		}
	}
	base1, args1, ok1 := types.ParseSymbolicGenericArgs(tp)
	base2, args2, ok2 := types.ParseSymbolicGenericArgs(ap)
	if ok1 || ok2 {
		if ok1 && ok2 {
			d1 := c.symbolicDeclByBase[base1]
			d2 := c.symbolicDeclByBase[base2]
			var cmpArgs []string
			if base1 == base2 && len(args1) == len(args2) {
				cmpArgs = args2
			} else if mapped, ok := c.mapSymbolicSubclassArgsToBase(d2, args2, d1, 0); ok && len(mapped) == len(args1) {
				cmpArgs = mapped
			} else {
				return true
			}
			for i := range args1 {
				if c.IsUnsafeScalarDowncast(args1[i], cmpArgs[i], depth+1) {
					return true
				}
				if c.symbolicDeclParamRequiresInvariance(d1, i) && c.IsUnsafeScalarDowncast(cmpArgs[i], args1[i], depth+1) {
					return true
				}
			}
			return false
		}
		if ok1 && !ok2 {
			return true
		}
		return tp != "unknown" && !c.IsEmptyOrTopObject(tp)
	}
	if t1, tpRO, isTup1 := types.ParseTupleOrEmpty(tp); isTup1 {
		if t2, apRO, isTup2 := types.ParseTupleOrEmpty(ap); isTup2 && len(t1) == len(t2) {
			if !tpRO && apRO {
				return true
			}
			for i := range t1 {
				if c.IsUnsafeScalarDowncast(t1[i], t2[i], depth+1) {
					return true
				}
			}
			return false
		}
		if e2, ok2 := types.ExtractIndexableElem(ap); ok2 {
			if !tpRO && types.IsReadOnlyIndexableType(ap) {
				return true
			}
			for _, e1 := range t1 {
				if c.IsUnsafeScalarDowncast(e1, e2, depth+1) {
					return true
				}
			}
			return false
		}
	}
	checkFnDowncast := func(p1 []string, r1 string, p2 []string, r2 string) bool {
		fnTypeIncompatible := func(expected, actual string) bool {
			if c.IsUnsafeScalarDowncast(expected, actual, depth+1) {
				return true
			}
			hadErr, _ := c.host.RunSpeculative(func() {
				c.CheckScalarCompatDepth(expected, actual, nil, nil, depth+1)
			})
			return hadErr
		}
		// Parameters are contravariant: callers of target `tp` pass `p1[i]` into actual `ap` expecting `p2[i]`.
		for i := 0; i < len(p1) && i < len(p2); i++ {
			if fnTypeIncompatible(p2[i], p1[i]) {
				return true
			}
		}
		// Reject extra ABI parameters (including optional/default trailing params) that cannot match shorter-arity target `tp`.
		if len(p2) > len(p1) {
			return true
		}
		if r1 != "" && r1 != "void" && r1 != "undefined" && r1 != "unknown" {
			if r2 == "void" {
				return true
			}
			if fnTypeIncompatible(r1, r2) {
				return true
			}
		}
		return false
	}
	if p1, r1, ok1 := types.ParseFnSigType(tp); ok1 {
		if p2, r2, ok2 := types.ParseFnSigType(ap); ok2 {
			return checkFnDowncast(p1, r1, p2, r2)
		}
		if tdA := c.typeByID[ap]; tdA != nil {
			c.host.EnsureTypePopulated(tdA)
			if cs := c.host.FindMethod(tdA, "__call__", "call_sig"); cs != nil {
				ps, rt := c.host.ResolveMethodSlotSig(*cs)
				return checkFnDowncast(p1, r1, ps, rt)
			}
		}
	}
	if tdT := c.typeByID[tp]; tdT != nil {
		if p2, r2, ok2 := types.ParseFnSigType(ap); ok2 {
			c.host.EnsureTypePopulated(tdT)
			if cs := c.host.FindMethod(tdT, "__call__", "call_sig"); cs != nil {
				// An arrow signature `fn(...)` carries no extra fields/methods; reject casting into callable interfaces with required members.
				for _, f := range tdT.Fields {
					if !f.Optional {
						return true
					}
				}
				for _, m := range tdT.Methods {
					if m.Kind != "call_sig" && !m.Optional {
						return true
					}
				}
				ps, rt := c.host.ResolveMethodSlotSig(*cs)
				return checkFnDowncast(ps, rt, p2, r2)
			}
			return true
		}
	}
	if tdT := c.typeByID[tp]; tdT != nil && types.IsKnownBuiltinContainer(ap) {
		c.host.EnsureTypePopulated(tdT)
		if _, v2, isRec := types.ParseTwoGenericArgs(ap, "Record"); isRec {
			for _, f1 := range tdT.Fields {
				if c.IsUnsafeScalarDowncast(f1.Type, v2, depth+1) {
					return true
				}
			}
			for _, m1 := range tdT.Methods {
				if m1.Kind == "getter" {
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.host.EnsureFunctionReturnType(fn1)
					}
					if r1 != "" && c.IsUnsafeScalarDowncast(r1, v2, depth+1) {
						return true
					}
				}
			}
		} else {
			for _, f1 := range tdT.Fields {
				if f2Type, _, ok := ResolveBuiltinField(ap, f1.Name); ok && f2Type != "" {
					if c.IsUnsafeScalarDowncast(f1.Type, f2Type, depth+1) {
						return true
					}
				}
			}
			for _, m1 := range tdT.Methods {
				switch m1.Kind {
				case "getter":
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.host.EnsureFunctionReturnType(fn1)
					}
					if f2Type, _, ok := ResolveBuiltinField(ap, m1.Name); ok && r1 != "" && f2Type != "" {
						if c.IsUnsafeScalarDowncast(r1, f2Type, depth+1) {
							return true
						}
					}
				case "setter":
					p1 := ""
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
						p1 = fn1.Params[1].Type
					} else if len(m1.ParamTypes) > 0 {
						p1 = m1.ParamTypes[0]
					}
					if f2Type, _, ok := ResolveBuiltinField(ap, m1.Name); ok && p1 != "" && f2Type != "" {
						if c.IsUnsafeScalarDowncast(f2Type, p1, depth+1) {
							return true
						}
					}
				case "method":
					var p1 []string
					var r1 string
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						for i := 1; i < len(fn1.Params); i++ {
							p1 = append(p1, fn1.Params[i].Type)
						}
						r1 = c.host.EnsureFunctionReturnType(fn1)
					} else {
						p1, r1 = m1.ParamTypes, m1.ReturnType
					}
					if p2, r2, ok := ResolveBuiltinMethodForTarget(ap, m1.Name, p1, r1); ok {
						if checkFnDowncast(p1, r1, p2, r2) {
							return true
						}
						// Builtin container element params (`Set<unknown>.has/add`, `Array<unknown>.push`, `Map<unknown,V>.get/has`)
						// are invariant with respect to erased `unknown` element types.
						for i := 0; i < len(p1) && i < len(p2); i++ {
							if p2[i] != "" && c.IsUnsafeScalarDowncast(p1[i], p2[i], depth+1) {
								return true
							}
						}
					}
				}
			}
		}
	}
	if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil {
		c.host.EnsureTypePopulated(tdT)
		c.host.EnsureTypePopulated(tdA)
		for _, f1 := range tdT.Fields {
			f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, f1.Name)
			hasMember := f2Idx >= 0 || c.host.FindMethod(tdA, f1.Name, "getter") != nil || c.structLitOpenVal[tdA.ID] != ""
			if hasMember && f2Type != "" {
				if c.IsUnsafeScalarDowncast(f1.Type, f2Type, depth+1) {
					return true
				}
			}
			if !f1.Readonly {
				if setter := c.host.FindMethod(tdA, f1.Name, "setter"); setter != nil {
					sParam := ""
					if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
						sParam = sFn.Params[1].Type
					} else if len(setter.ParamTypes) > 0 {
						sParam = setter.ParamTypes[0]
					}
					if sParam != "" && c.IsUnsafeScalarDowncast(sParam, f1.Type, depth+1) {
						return true
					}
				}
			}
		}
		for _, m1 := range tdT.Methods {
			if m1.Kind == "static_method" || m1.Kind == "static_getter" || m1.Kind == "static_setter" {
				continue
			}
			m2 := c.host.FindMethod(tdA, m1.Name, m1.Kind)
			if m2 == nil {
				if m1.Kind == "getter" {
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.host.EnsureFunctionReturnType(fn1)
					}
					f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, m1.Name)
					if f2Idx >= 0 && r1 != "" && f2Type != "" && c.IsUnsafeScalarDowncast(r1, f2Type, depth+1) {
						return true
					}
				} else if m1.Kind == "setter" {
					p1 := ""
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
						p1 = fn1.Params[1].Type
					} else if len(m1.ParamTypes) > 0 {
						p1 = m1.ParamTypes[0]
					}
					f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, m1.Name)
					if f2Idx >= 0 && p1 != "" && f2Type != "" && c.IsUnsafeScalarDowncast(f2Type, p1, depth+1) {
						return true
					}
				} else if m1.Kind == "method" {
					if found, _, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.ResolveCallableMemberField(tdA, m1.Name); found {
						if hasNonCallable || hasUnknown || (!m1.Optional && (hasNullish || len(arms) == 0)) {
							return true
						}
						if len(arms) > 0 {
							p1, r1 := c.host.ResolveMethodSlotSig(m1)
							for _, arm := range arms {
								if len(arm.Params) != len(p1) || checkFnDowncast(p1, r1, arm.Params, arm.Ret) {
									return true
								}
							}
						}
					}
				}
				continue
			}
			if m1.Kind == "method" && !m1.Optional && m2.Optional {
				return true
			}
			var p1, p2 []string
			var r1, r2 string
			if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
				for i := 1; i < len(fn1.Params); i++ {
					p1 = append(p1, fn1.Params[i].Type)
				}
				r1 = c.host.EnsureFunctionReturnType(fn1)
			} else {
				p1, r1 = m1.ParamTypes, m1.ReturnType
			}
			if fn2 := c.fnByID[m2.FunctionID]; fn2 != nil {
				for i := 1; i < len(fn2.Params); i++ {
					p2 = append(p2, fn2.Params[i].Type)
				}
				r2 = c.host.EnsureFunctionReturnType(fn2)
			} else {
				p2, r2 = m2.ParamTypes, m2.ReturnType
			}
			if len(p2) != len(p1) || checkFnDowncast(p1, r1, p2, r2) {
				return true
			}
		}
		if gms1 := c.collectGenericMethodsOfType(tdT); len(gms1) > 0 {
			isNominalSubDowncast := depth == 0 && tdT.Kind == "class" && tdA.Kind == "class" && c.IsSubclassOf(tdT, tdA) && c.allClassTypeParamsFixedByAncestor(tdT, tdA)
			gms2 := c.collectGenericMethodsOfType(tdA)
			byName2 := map[string]hirGenericMethodSig{}
			for _, g := range gms2 {
				byName2[g.name] = g
			}
			for _, gm1 := range gms1 {
				gm2, ok := byName2[gm1.name]
				if !ok {
					if isNominalSubDowncast {
						continue
					}
					return true
				}
				p1, r1, p2, r2 := c.resolveGenericMethodPairSigs(gm1, gm2, depth)
				if len(p2) != len(p1) || checkFnDowncast(p1, r1, p2, r2) {
					return true
				}
			}
		}
		if d1 := c.classDeclByTypeID[tp]; d1 != nil && d1 == c.classDeclByTypeID[ap] {
			if s1, ok1 := c.classTypeSubst[tp]; ok1 {
				if s2, ok2 := c.classTypeSubst[ap]; ok2 {
					for k, v1 := range s1 {
						if v2, exists := s2[k]; exists && c.IsUnsafeScalarDowncast(v1, v2, depth+1) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// isUnsafeSupertypeArmInUnion returns true when an arm `ap` in a union `ap | tp` is a supertype or erased top type
// that can admit arbitrary incompatible scalar values (e.g. `{} | f32[]`, `HasLen | f32[]`, `{ tag: i8 } | { tag: i8; val: f32 }`,
// `{}[] | { a: f32 }[]`, `(() => void) | (() => f32)`) and then launder them via `u as tp`!
func (c *Checker) isUnsafeSupertypeArmInUnion(tp, ap string) bool {
	if !c.IsUnsafeScalarDowncast(tp, ap, 0) {
		return false
	}
	if c.IsEmptyOrTopObject(ap) {
		return true
	}
	if ap == "Function" && c.IsCallableTypeString(tp) {
		return true
	}
	if types.IsParameterizedContainerOrFn(tp) && c.typeByID[ap] != nil && c.BuiltinHasStructuralShape(tp, c.typeByID[ap]) {
		return true
	}
	if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil && tdT.ID != tdA.ID {
		if c.typesHaveDisjointLiteralTag(tdT, tdA) {
			return false
		}
		if tdT.Kind == "class" && tdA.Kind == "class" && !c.IsSubclassOf(tdT, tdA) && !c.IsSubclassOf(tdA, tdT) &&
			(c.classDeclByTypeID[tdT.ID] == nil || c.classDeclByTypeID[tdT.ID] != c.classDeclByTypeID[tdA.ID]) {
			return false
		}
		return c.TypeStructurallyHasShape(tdT, tdA) || c.TypeStructurallyHasShape(tdA, tdT)
	}
	return c.TypesCanOverlapNonScalar(tp, ap)
}

// isTsCovariantSubtype models TypeScript's structural covariance (`Sub[] <: Base[]`,
// `{ readonly a: Sub[] } <: { readonly a: Base[] }`, `ReadSpan<Sub[]> <: ReadSpan<Base[]>`,
// `Set<Sub[]> <: Set<Base[]>`, `Mut<Sub[]> <: Mut<Base[]>`, `[Sub[]] <: [Base[]]`) so
// `isCovariantMutableAlias` can reject arbitrary nested mutable aliases in union `as` casts
// while preserving disjoint tagged-union narrowing (`string[] | f32[] as f32[]`).
func (c *Checker) isTsCovariantSubtype(superT, subT string, depth int) bool {
	if superT == "" || subT == "" || superT == subT || subT == "never" || superT == "unknown" {
		return true
	}
	if depth > 64 {
		return true
	}
	pairKey := superT + "\x00" + subT
	if c.subActive[pairKey] {
		return true
	}
	c.subActive[pairKey] = true
	defer delete(c.subActive, pairKey)
	if subParts := types.SplitUnionTopLevel(subT); len(subParts) > 1 {
		for _, a := range subParts {
			if a == "null" || a == "undefined" {
				if !slices.Contains(types.SplitUnionTopLevel(superT), a) {
					return false
				}
				continue
			}
			if !c.isTsCovariantSubtype(superT, a, depth+1) {
				return false
			}
		}
		return true
	}
	if supParts := types.SplitUnionTopLevel(superT); len(supParts) > 1 {
		if slices.Contains(supParts, subT) {
			return true
		}
		for _, s := range supParts {
			if s == "null" || s == "undefined" {
				continue
			}
			if c.isTsCovariantSubtype(s, subT, depth+1) {
				return true
			}
		}
		return false
	}
	if superT == "Function" {
		return subT == "Function" || c.IsCallableTypeString(subT)
	}
	if prelude.ScalarTypes[superT] || prelude.ScalarTypes[subT] || superT == "string" || subT == "string" || superT == "void" || subT == "void" {
		return superT == subT
	}
	if isSub, handled := c.IsVecScratchBinarySubtype(superT, subT, depth); handled {
		return isSub
	}
	for _, wrap := range []string{"Array", "ReadonlyArray", "ReadSpan", "Span", "Set", "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike"} {
		if e1, ok1 := types.ParseGenericArg(superT, wrap); ok1 {
			if e2, ok2 := types.ParseGenericArg(subT, wrap); ok2 {
				return c.isTsCovariantSubtype(e1, e2, depth+1)
			}
			if wrap == "Array" || wrap == "ReadonlyArray" || wrap == "ReadSpan" || wrap == "Span" || wrap == "StorageReadBuffer" || wrap == "StorageBuffer" {
				if (wrap == "Array" || wrap == "Span" || wrap == "StorageBuffer") && types.IsReadOnlyIndexableType(subT) {
					return false
				}
				if e2s := types.ExtractIndexableElems(subT); len(e2s) > 0 {
					for _, e2 := range e2s {
						if !c.isTsCovariantSubtype(e1, e2, depth+1) {
							return false
						}
					}
					return true
				}
			}
			return false
		}
	}
	for _, twoWrap := range types.TwoArgContainers {
		if k1, v1, ok1 := types.ParseTwoGenericArgs(superT, twoWrap); ok1 {
			if k2, v2, ok2 := types.ParseTwoGenericArgs(subT, twoWrap); ok2 {
				return c.isTsCovariantSubtype(k1, k2, depth+1) && c.isTsCovariantSubtype(v1, v2, depth+1)
			}
			if twoWrap == "ReadonlyMap" {
				if k2, v2, ok2 := types.ParseTwoGenericArgs(subT, "Map"); ok2 {
					return c.isTsCovariantSubtype(k1, k2, depth+1) && c.isTsCovariantSubtype(v1, v2, depth+1)
				}
			}
			return false
		}
	}
	if t1, supRO, isTup1 := types.ParseTupleOrEmpty(superT); isTup1 {
		if t2, subRO, isTup2 := types.ParseTupleOrEmpty(subT); isTup2 && len(t1) == len(t2) {
			if !supRO && subRO {
				return false
			}
			for i := range t1 {
				if !c.isTsCovariantSubtype(t1[i], t2[i], depth+1) {
					return false
				}
			}
			return true
		}
		return false
	}
	extractMethodSig := func(m schema.MethodSlot) ([]string, string) {
		if fn := c.fnByID[m.FunctionID]; fn != nil {
			var ps []string
			for i := 1; i < len(fn.Params); i++ {
				ps = append(ps, fn.Params[i].Type)
			}
			return ps, c.host.EnsureFunctionReturnType(fn)
		}
		return m.ParamTypes, m.ReturnType
	}
	checkFnSub := func(p1 []string, r1 string, p2 []string, r2 string) bool {
		if len(p2) > len(p1) {
			return false
		}
		for i := range p2 {
			if !c.isTsCovariantSubtype(p2[i], p1[i], depth+1) {
				return false
			}
		}
		return r1 == "void" || c.isTsCovariantSubtype(r1, r2, depth+1)
	}
	if p1, r1, ok1 := types.ParseFnSigType(superT); ok1 {
		if p2, r2, ok2 := types.ParseFnSigType(subT); ok2 {
			return checkFnSub(p1, r1, p2, r2)
		}
		if td2 := c.typeByID[subT]; td2 != nil {
			c.host.EnsureTypePopulated(td2)
			if cs2 := c.host.FindMethod(td2, "__call__", "call_sig"); cs2 != nil {
				p2, r2 := extractMethodSig(*cs2)
				return checkFnSub(p1, r1, p2, r2)
			}
		}
		return false
	}
	if p2, r2, ok2 := types.ParseFnSigType(subT); ok2 {
		if td1 := c.typeByID[superT]; td1 != nil {
			c.host.EnsureTypePopulated(td1)
			if len(td1.Fields) == 0 {
				if cs1 := c.host.FindMethod(td1, "__call__", "call_sig"); cs1 != nil {
					p1, r1 := extractMethodSig(*cs1)
					return checkFnSub(p1, r1, p2, r2)
				}
			}
		}
		return false
	}
	if td1, td2 := c.typeByID[superT], c.typeByID[subT]; td1 != nil && td2 != nil {
		if td1.ID == td2.ID || c.IsSubclassOf(td2, td1) {
			return true
		}
		c.host.EnsureTypePopulated(td1)
		c.host.EnsureTypePopulated(td2)
		if !c.TypeStructurallyHasShape(td2, td1) {
			return false
		}
		for _, f1 := range td1.Fields {
			f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, f1.Name)
			if f2Idx < 0 {
				if g2 := c.host.FindMethod(td2, f1.Name, "getter"); g2 != nil {
					f2Type = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						f2Type = c.host.EnsureFunctionReturnType(gFn)
					}
				} else if m2 := c.host.FindMethod(td2, f1.Name, "method"); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					f2Type = types.FormatFnSigType(p2, r2)
				}
			}
			if f2Type == "" || !c.isTsCovariantSubtype(f1.Type, f2Type, depth+1) {
				return false
			}
		}
		for _, m1 := range td1.Methods {
			switch m1.Kind {
			case "getter":
				r1 := m1.ReturnType
				if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
					r1 = c.host.EnsureFunctionReturnType(fn1)
				}
				r2 := ""
				if f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, m1.Name); f2Idx >= 0 {
					r2 = f2Type
				} else if g2 := c.host.FindMethod(td2, m1.Name, "getter"); g2 != nil {
					r2 = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						r2 = c.host.EnsureFunctionReturnType(gFn)
					}
				}
				if r2 == "" || !c.isTsCovariantSubtype(r1, r2, depth+1) {
					return false
				}
			case "setter":
				p1, _ := extractMethodSig(m1)
				if len(p1) == 0 {
					continue
				}
				p2 := ""
				if s2 := c.host.FindMethod(td2, m1.Name, "setter"); s2 != nil {
					ps2, _ := extractMethodSig(*s2)
					if len(ps2) > 0 {
						p2 = ps2[0]
					}
				} else if f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, m1.Name); f2Idx >= 0 && !td2.Fields[f2Idx].Readonly {
					p2 = f2Type
				}
				if p2 == "" || !c.isTsCovariantSubtype(p2, p1[0], depth+1) {
					return false
				}
			case "method", "call_sig":
				p1, r1 := extractMethodSig(m1)
				if m2 := c.host.FindMethod(td2, m1.Name, m1.Kind); m2 != nil {
					if m1.Kind == "method" && !m1.Optional && m2.Optional {
						return false
					}
					p2, r2 := extractMethodSig(*m2)
					if !checkFnSub(p1, r1, p2, r2) {
						return false
					}
					continue
				}
				if m1.Kind == "method" {
					if found, _, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.ResolveCallableMemberField(td2, m1.Name); found {
						if (!m1.Optional && hasNullish) || hasNonCallable || hasUnknown {
							return false
						}
						if len(arms) == 0 {
							if !m1.Optional {
								return false
							}
							continue
						}
						for _, arm := range arms {
							if !checkFnSub(p1, r1, arm.Params, arm.Ret) {
								return false
							}
						}
						continue
					}
					if m1.Optional {
						continue
					}
				}
				return false
			}
		}
		return true
	}
	return false
}

// isCovariantMutableAlias returns true when `ap` is a proper TS covariant subtype of `tp`
// containing any mutable container, tuple, or mutable field (even nested inside `readonly`
// fields, `ReadSpan`, `StorageReadBuffer`, `Set`, `Map`, `Record`, tuples, unions, functions,
// or generic interfaces/methods) that violates mutable slot invariance, while preserving
// disjoint tagged-union narrowing.
func (c *Checker) isCovariantMutableAlias(tp, ap string, sf *ast.SourceFile, node *ast.Node) bool {
	if tp == "" || ap == "" || tp == ap {
		return false
	}
	if !c.isTsCovariantSubtype(tp, ap, 0) {
		return false
	}
	return c.hasNestedMutableInvarianceViolation(tp, ap, sf, node, 0)
}

func (c *Checker) hasNestedMutableInvarianceViolation(tp, ap string, sf *ast.SourceFile, node *ast.Node, depth int) bool {
	if tp == "" || ap == "" || tp == ap {
		return false
	}
	if depth > 64 {
		return true // fail closed when nesting exceeds recursion cap
	}
	pairKey := tp + "\x00" + ap
	if c.mutInvActive[pairKey] {
		return false
	}
	c.mutInvActive[pairKey] = true
	defer delete(c.mutInvActive, pairKey)
	probeInvariant := func(exp, act string) bool {
		hadErr, _ := c.host.RunSpeculative(func() {
			c.CheckMutableSlotInvariant(exp, act, sf, node, 0)
		})
		return !hadErr
	}
	// Union inside a covariant position (e.g. `{ readonly a: Sub[] | string }` vs `{ readonly a: Base[] | string }`):
	// inspect every overlapping covariant arm pair `(t, a)` with `t != a`.
	tpParts := types.SplitUnionTopLevel(tp)
	apParts := types.SplitUnionTopLevel(ap)
	if len(tpParts) > 1 || len(apParts) > 1 {
		for _, t := range tpParts {
			if t == "null" || t == "undefined" {
				continue
			}
			for _, a := range apParts {
				if a == "null" || a == "undefined" || t == a {
					continue
				}
				if c.isTsCovariantSubtype(t, a, 0) && c.hasNestedMutableInvarianceViolation(t, a, sf, node, depth+1) {
					return true
				}
			}
		}
		return false
	}
	extractMethodSig := func(m schema.MethodSlot) ([]string, string) {
		if fn := c.fnByID[m.FunctionID]; fn != nil {
			var ps []string
			for i := 1; i < len(fn.Params); i++ {
				ps = append(ps, fn.Params[i].Type)
			}
			return ps, c.host.EnsureFunctionReturnType(fn)
		}
		return m.ParamTypes, m.ReturnType
	}
	checkFnPair := func(p1 []string, r1 string, p2 []string, r2 string) bool {
		if r1 != "" && r2 != "" && r1 != r2 && c.hasNestedMutableInvarianceViolation(r1, r2, sf, node, depth+1) {
			return true
		}
		// Function parameters are contravariant: callers pass `p1[i]` (subtype) into `p2[i]` (supertype).
		for i := 0; i < len(p1) && i < len(p2); i++ {
			if p1[i] != p2[i] && c.hasNestedMutableInvarianceViolation(p2[i], p1[i], sf, node, depth+1) {
				return true
			}
		}
		return false
	}
	// Function types and callable interfaces: recurse covariantly into returns and contravariantly into params!
	if p1, r1, ok1 := types.ParseFnSigType(tp); ok1 {
		if p2, r2, ok2 := types.ParseFnSigType(ap); ok2 {
			return checkFnPair(p1, r1, p2, r2)
		}
		if tdA := c.typeByID[ap]; tdA != nil {
			c.host.EnsureTypePopulated(tdA)
			if cs2 := c.host.FindMethod(tdA, "__call__", "call_sig"); cs2 != nil {
				p2, r2 := extractMethodSig(*cs2)
				return checkFnPair(p1, r1, p2, r2)
			}
		}
		return false
	}
	if p2, r2, ok2 := types.ParseFnSigType(ap); ok2 {
		if tdT := c.typeByID[tp]; tdT != nil {
			c.host.EnsureTypePopulated(tdT)
			if cs1 := c.host.FindMethod(tdT, "__call__", "call_sig"); cs1 != nil {
				p1, r1 := extractMethodSig(*cs1)
				return checkFnPair(p1, r1, p2, r2)
			}
		}
		return false
	}
	// Mutable single-arg containers: element types MUST be invariant!
	for _, wrap := range []string{"Array", "Span", "StorageBuffer", "Set"} {
		if e1, ok1 := types.ParseGenericArg(tp, wrap); ok1 {
			if e2, ok2 := types.ParseGenericArg(ap, wrap); ok2 && e1 != e2 {
				if !probeInvariant(e1, e2) {
					return true
				}
				return c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1)
			}
			if wrap != "Set" {
				if e2s := types.ExtractIndexableElems(ap); len(e2s) > 0 {
					for _, e2 := range e2s {
						if e1 != e2 && (!probeInvariant(e1, e2) || c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1)) {
							return true
						}
					}
				}
			}
			return false
		}
	}
	// Read-only single-arg views/wrappers: outer view is covariant, recurse into nested element types!
	for _, wrap := range []string{"ReadonlyArray", "ReadSpan", "StorageReadBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike"} {
		if e1, ok1 := types.ParseGenericArg(tp, wrap); ok1 {
			if e2, ok2 := types.ParseGenericArg(ap, wrap); ok2 && e1 != e2 {
				return c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1)
			}
			if wrap == "ReadonlyArray" || wrap == "ReadSpan" || wrap == "StorageReadBuffer" {
				if e2s := types.ExtractIndexableElems(ap); len(e2s) > 0 {
					for _, e2 := range e2s {
						if c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1) {
							return true
						}
					}
				}
			}
			return false
		}
	}
	if k1, v1, ok1 := types.ParseTwoGenericArgs(tp, "ReadonlyMap"); ok1 {
		if k2, v2, ok2 := types.ParseTwoGenericArgs(ap, "ReadonlyMap"); ok2 {
			return c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1) ||
				c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1)
		}
		if k2, v2, ok2 := types.ParseTwoGenericArgs(ap, "Map"); ok2 {
			return c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1) ||
				c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1)
		}
		return false
	}
	// Mutable two-arg containers (`Map`, `Record`): K and V MUST be invariant!
	for _, twoWrap := range []string{"Map", "Record"} {
		if k1, v1, ok1 := types.ParseTwoGenericArgs(tp, twoWrap); ok1 {
			if k2, v2, ok2 := types.ParseTwoGenericArgs(ap, twoWrap); ok2 {
				if (k1 != k2 && (!probeInvariant(k1, k2) || c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1))) ||
					(v1 != v2 && (!probeInvariant(v1, v2) || c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1))) {
					return true
				}
			}
			return false
		}
	}
	// Tuples: mutable tuples require invariant slots; readonly tuples (`ro:[...]`) recurse covariantly!
	if t1, tpRO, isTup1 := types.ParseTupleOrEmpty(tp); isTup1 {
		if t2, apRO, isTup2 := types.ParseTupleOrEmpty(ap); isTup2 && len(t2) == len(t1) {
			if !tpRO && apRO {
				return true
			}
			for i := range t1 {
				if t1[i] != t2[i] {
					if !tpRO && !probeInvariant(t1[i], t2[i]) {
						return true
					}
					if c.hasNestedMutableInvarianceViolation(t1[i], t2[i], sf, node, depth+1) {
						return true
					}
				}
			}
		}
		return false
	}
	// Objects, interfaces, and generic classes: mutable fields enforce direct invariance,
	// AND readonly fields, getters, setters, methods, and call signatures recurse into nested mutable containers!
	if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil && tdT.ID != tdA.ID {
		c.host.EnsureTypePopulated(tdT)
		c.host.EnsureTypePopulated(tdA)
		for _, f1 := range tdT.Fields {
			f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, f1.Name)
			if f2Idx < 0 {
				if g2 := c.host.FindMethod(tdA, f1.Name, "getter"); g2 != nil {
					f2Type = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						f2Type = c.host.EnsureFunctionReturnType(gFn)
					}
				} else if m2 := c.host.FindMethod(tdA, f1.Name, "method"); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					f2Type = types.FormatFnSigType(p2, r2)
				}
			}
			if f2Type == "" || f2Type == f1.Type {
				continue
			}
			if !f1.Readonly && !probeInvariant(f1.Type, f2Type) {
				return true
			}
			if c.hasNestedMutableInvarianceViolation(f1.Type, f2Type, sf, node, depth+1) {
				return true
			}
		}
		for _, m1 := range tdT.Methods {
			switch m1.Kind {
			case "getter":
				r1 := m1.ReturnType
				if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
					r1 = c.host.EnsureFunctionReturnType(fn1)
				}
				r2 := ""
				if f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, m1.Name); f2Idx >= 0 {
					r2 = f2Type
				} else if g2 := c.host.FindMethod(tdA, m1.Name, "getter"); g2 != nil {
					r2 = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						r2 = c.host.EnsureFunctionReturnType(gFn)
					}
				}
				if r1 != "" && r2 != "" && r1 != r2 && c.hasNestedMutableInvarianceViolation(r1, r2, sf, node, depth+1) {
					return true
				}
			case "setter":
				p1, _ := extractMethodSig(m1)
				if len(p1) == 0 {
					continue
				}
				p2 := ""
				if s2 := c.host.FindMethod(tdA, m1.Name, "setter"); s2 != nil {
					ps2, _ := extractMethodSig(*s2)
					if len(ps2) > 0 {
						p2 = ps2[0]
					}
				} else if f2Type, f2Idx := c.host.ResolveMemberField(tdA.ID, m1.Name); f2Idx >= 0 {
					p2 = f2Type
				}
				if p2 != "" && p1[0] != p2 && c.hasNestedMutableInvarianceViolation(p2, p1[0], sf, node, depth+1) {
					return true
				}
			case "method", "call_sig":
				p1, r1 := extractMethodSig(m1)
				if m2 := c.host.FindMethod(tdA, m1.Name, m1.Kind); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					if checkFnPair(p1, r1, p2, r2) {
						return true
					}
				} else if m1.Kind == "method" {
					if found, _, _, _, arms, _, _, _ := c.ResolveCallableMemberField(tdA, m1.Name); found {
						for _, arm := range arms {
							if checkFnPair(p1, r1, arm.Params, arm.Ret) {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}
