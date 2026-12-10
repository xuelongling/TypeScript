// SPDX-License-Identifier: Apache-2.0
// As-cast scalar/non-scalar soundness, readonly-stripping, and polymorphic mutable surface checks.
package compat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) CheckChainedAsScalarCast(arg *schema.Expr, targetType string, sf *ast.SourceFile, node *ast.Node) {
	if arg == nil || targetType == "" || targetType == "unknown" {
		return
	}
	targetScalars := types.ExtractScalarMembers(targetType)
	var walk func(e *schema.Expr) bool
	walk = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "cast":
			if e.Left != nil {
				srcType := e.Left.Type
				if len(targetScalars) > 0 {
					leftScalars := types.ExtractScalarMembers(srcType)
					if len(leftScalars) > 0 {
						hasOverlap := false
						for _, ls := range leftScalars {
							if slices.Contains(targetScalars, ls) {
								hasOverlap = true
								break
							}
						}
						if !hasOverlap {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("chained 'as %s' cast cannot launder scalar '%s'; use an explicit conversion call (checked_*/wrap_*/reinterpret_*/to*)", targetType, srcType), sf, node)
							return true
						}
					}
				}
				if !prelude.ScalarTypes[targetType] && srcType != "" && srcType != targetType && srcType != "never" {
					// Check disjoint concrete class hierarchies even when targetType or srcType is a union (e.g. `((new A() as Base) as (B | undefined))`)!
					srcParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(srcType))
					tgtParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(targetType))
					allSrcClasses := len(srcParts) > 0
					var srcClassTDs []*schema.TypeDecl
					for _, sp := range srcParts {
						if td := c.typeByID[sp]; td != nil && td.Kind == "class" {
							srcClassTDs = append(srcClassTDs, td)
						} else {
							allSrcClasses = false
							break
						}
					}
					if allSrcClasses && len(tgtParts) > 0 {
						anyRelated := false
						hasTgtClass := false
						for _, tp := range tgtParts {
							tTD := c.typeByID[tp]
							if tTD == nil {
								continue
							}
							if tTD.Kind == "class" {
								hasTgtClass = true
								for _, sTD := range srcClassTDs {
									if c.IsSubclassOf(sTD, tTD) || c.IsSubclassOf(tTD, sTD) {
										anyRelated = true
										break
									}
								}
							} else {
								for _, sTD := range srcClassTDs {
									if c.TypeStructurallyHasShape(sTD, tTD) {
										anyRelated = true
										break
									}
								}
							}
						}
						if hasTgtClass && !anyRelated {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("chained 'as %s' cast cannot convert unrelated class '%s' to '%s'", targetType, srcType, targetType), sf, node)
							return true
						}
					}
					hadErr, captured := c.host.RunSpeculative(func() {
						c.CheckAsNonScalarCast(targetType, srcType, sf, node)
					})
					for _, d := range captured {
						c.host.AppendDiag(d)
					}
					if hadErr {
						return true
					}
				}
			}
			return walk(e.Left)
		case "non_null":
			return walk(e.Left)
		case "ternary":
			return walk(e.Then) || walk(e.Else)
		case "nullish":
			return walk(e.Left) || walk(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return walk(e.Args[len(e.Args)-1])
			}
		}
		return false
	}
	walk(arg)
}

func (c *Checker) CheckAsReadonlyStripping(actCT, tgtCT *checker.Type, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.checkAsReadonlyStrippingVisited(actCT, tgtCT, sf, node, depth, map[[2]*checker.Type]bool{})
}

func (c *Checker) checkAsReadonlyStrippingVisited(actCT, tgtCT *checker.Type, sf *ast.SourceFile, node *ast.Node, depth int, visited map[[2]*checker.Type]bool) {
	if actCT == nil || tgtCT == nil || actCT == tgtCT || depth > 12 {
		return
	}
	pair := [2]*checker.Type{actCT, tgtCT}
	if visited[pair] {
		return
	}
	visited[pair] = true
	if actCT.IsUnion() {
		for _, a := range actCT.Types() {
			if a.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
				continue
			}
			c.checkAsReadonlyStrippingVisited(a, tgtCT, sf, node, depth+1, visited)
		}
		return
	}
	if tgtCT.IsUnion() {
		if slices.Contains(tgtCT.Types(), actCT) {
			return
		}
		for _, t := range tgtCT.Types() {
			if t.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
				continue
			}
			c.checkAsReadonlyStrippingVisited(actCT, t, sf, node, depth+1, visited)
		}
		return
	}
	isTuple := func(t *checker.Type) bool {
		return checker.IsTupleType(t)
	}
	isROTuple := func(t *checker.Type) bool {
		if !checker.IsTupleType(t) {
			return false
		}
		if t.ObjectFlags()&checker.ObjectFlagsReference != 0 && t.Target() != nil && t.Target().ObjectFlags()&checker.ObjectFlagsTuple != 0 {
			return t.TargetTupleType().IsReadonly()
		}
		if t.ObjectFlags()&checker.ObjectFlagsTuple != 0 && t.ObjectFlags()&checker.ObjectFlagsReference == 0 {
			return t.AsTupleType().IsReadonly()
		}
		return c.check.GetPropertyOfType(t, "__tsfgWritable") == nil
	}
	actIsROTuple := isROTuple(actCT)
	tgtIsMutTuple := isTuple(tgtCT) && !isROTuple(tgtCT)
	actIsROArr := c.check.IsArrayType(actCT) && c.check.GetPropertyOfType(actCT, "__tsfgWritable") == nil
	tgtIsMutArr := c.check.IsArrayType(tgtCT) && c.check.GetPropertyOfType(tgtCT, "__tsfgWritable") != nil
	if actIsROTuple && (tgtIsMutTuple || tgtIsMutArr) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			"'as' cannot strip readonly immutability from a readonly tuple into a mutable tuple or array", sf, node)
		return
	}
	if actIsROArr && (tgtIsMutArr || tgtIsMutTuple) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			"'as' cannot strip readonly immutability from a ReadonlyArray into a mutable array or tuple", sf, node)
		return
	}
	if actCT.Symbol() != nil && tgtCT.Symbol() != nil {
		if actCT.Symbol().Name == "ReadonlyMap" && tgtCT.Symbol().Name == "Map" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				"'as' cannot strip readonly immutability from ReadonlyMap into mutable Map", sf, node)
			return
		}
		if actCT.Symbol().Name == "ReadonlySet" && tgtCT.Symbol().Name == "Set" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				"'as' cannot strip readonly immutability from ReadonlySet into mutable Set", sf, node)
			return
		}
		if actCT.Symbol().Name == "ReadScratchSpan" && tgtCT.Symbol().Name == "ScratchSpan" {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				"'as' cannot strip readonly immutability from ReadScratchSpan into mutable ScratchSpan", sf, node)
			return
		}
		if actCT.Symbol().Name == "ByteReader" && tgtCT.Symbol().Name == "ByteWriter" {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				"'as' cannot strip readonly immutability from ByteReader into mutable ByteWriter", sf, node)
			return
		}
	}
	// Recurse into generic array/tuple/span/container element type arguments (`ReadSpan<readonly i8[]> as ReadSpan<i8[]>`, etc.)
	actArgs := c.check.TSFGTypeArguments(actCT)
	tgtArgs := c.check.TSFGTypeArguments(tgtCT)
	if len(actArgs) > 0 && len(actArgs) == len(tgtArgs) {
		for i := range actArgs {
			c.checkAsReadonlyStrippingVisited(actArgs[i], tgtArgs[i], sf, node, depth+1, visited)
		}
	}
	// Recurse into shared object properties (`{ a: readonly i8[] } as { a: i8[] }`, `DeepReadonly<Outer> as { readonly pos: { x: f32 } }`)
	if !c.check.IsArrayType(actCT) && !c.check.IsArrayType(tgtCT) && !isTuple(actCT) && !isTuple(tgtCT) &&
		actCT.Flags()&checker.TypeFlagsObject != 0 && tgtCT.Flags()&checker.TypeFlagsObject != 0 {
		// Nominal class downcasts (`Base as Sub`) are validated by `checkAsNonScalarCast` (preserving legitimate
		// subclass mutable field overrides); structural/readonly stripping checks apply on all other object casts.
		isNominalClassDowncast := false
		if actCT.Symbol() != nil && tgtCT.Symbol() != nil && actCT.Symbol() != tgtCT.Symbol() {
			if aTD, tTD := c.typeBySym[c.host.ResolveSymbol(actCT.Symbol())], c.typeBySym[c.host.ResolveSymbol(tgtCT.Symbol())]; aTD != nil && tTD != nil && aTD.Kind == "class" && tTD.Kind == "class" && c.IsSubclassOf(tTD, aTD) {
				isNominalClassDowncast = true
			}
		}
		for _, tgtProp := range c.check.GetPropertiesOfType(tgtCT) {
			if tgtProp == nil || strings.HasPrefix(tgtProp.Name, "__tsfg") {
				continue
			}
			actProp := c.check.GetPropertyOfType(actCT, tgtProp.Name)
			if actProp == nil {
				continue
			}
			if !isNominalClassDowncast && c.check.TSFGIsReadonlySymbol(actProp) && !c.check.TSFGIsReadonlySymbol(tgtProp) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as' cannot strip readonly immutability from property '%s'", tgtProp.Name), sf, node)
				return
			}
			c.checkAsReadonlyStrippingVisited(c.check.GetTypeOfSymbol(actProp), c.check.GetTypeOfSymbol(tgtProp), sf, node, depth+1, visited)
		}
		actSigs := c.check.GetCallSignatures(actCT)
		tgtSigs := c.check.GetCallSignatures(tgtCT)
		if len(actSigs) > 0 && len(tgtSigs) > 0 {
			as, ts := actSigs[0], tgtSigs[0]
			ap, tp := as.Parameters(), ts.Parameters()
			for i := 0; i < len(ap) && i < len(tp); i++ {
				// Contravariant parameter check: passing readonly target param into mutable actual param strips readonly!
				c.checkAsReadonlyStrippingVisited(c.check.GetTypeOfSymbol(tp[i]), c.check.GetTypeOfSymbol(ap[i]), sf, node, depth+1, visited)
			}
			c.checkAsReadonlyStrippingVisited(c.check.GetReturnTypeOfSignature(as), c.check.GetReturnTypeOfSignature(ts), sf, node, depth+1, visited)
		}
	}
}

func (c *Checker) getterSlotMayMutateThis(m schema.MethodSlot) bool {
	if m.FunctionID == "" || strings.HasPrefix(m.FunctionID, "extern:") {
		return true
	}
	decl := c.methodDeclByID[m.FunctionID]
	if decl == nil || decl.Body() == nil {
		return true
	}
	return AstBodyMayMutateThis(decl.Body())
}

func (c *Checker) arrowFieldMayMutateThis(td *schema.TypeDecl, fieldName string) bool {
	if td == nil {
		return false
	}
	for cur := td; cur != nil; {
		if clsDecl := c.classDeclByTypeID[cur.ID]; clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration {
			if cd := clsDecl.AsClassDeclaration(); cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m != nil && m.Kind == ast.KindPropertyDeclaration && !schema.HasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if pname, ok := schema.SafePropNameText(pd.Name()); ok && schema.ClassMemberKey(clsDecl, pname) == fieldName {
							init := pd.Initializer
							for init != nil && init.Kind == ast.KindParenthesizedExpression {
								init = init.AsParenthesizedExpression().Expression
							}
							if init == nil {
								return true
							}
							if init.Kind == ast.KindArrowFunction {
								return AstBodyMayMutateThis(init.AsArrowFunction().Body)
							}
							if init.Kind == ast.KindFunctionExpression {
								return AstBodyMayMutateThis(init.AsFunctionExpression().Body)
							}
							return true
						}
					}
				}
			}
		}
		if cur.BaseClass == "" {
			break
		}
		cur = c.typeByID[cur.BaseClass]
	}
	return false
}

func (c *Checker) typeHasDeepMutableSurface(ty string, depth int, visited map[string]bool) bool {
	if ty == "" || depth > 12 {
		return false
	}
	if prelude.ScalarTypes[ty] || ty == "string" || ty == "void" || ty == "null" || ty == "undefined" || ty == "never" || ty == "StringView" {
		return false
	}
	if hasMut, handled := VecScratchBinaryHasDeepMutableSurface(ty); handled {
		return hasMut
	}
	if _, ok := types.ParseGenericArg(ty, "Handle"); ok {
		return false
	}
	if parts := types.SplitUnionTopLevel(ty); len(parts) > 1 {
		for _, p := range parts {
			if c.typeHasDeepMutableSurface(p, depth+1, visited) {
				return true
			}
		}
		return false
	}
	if _, ok := types.ParseGenericArg(ty, "Array"); ok {
		return true
	}
	if _, ok := types.ParseGenericArg(ty, "Span"); ok {
		return true
	}
	if _, ok := types.ParseGenericArg(ty, "StorageBuffer"); ok {
		return true
	}
	if _, _, ok := types.ParseTwoGenericArgs(ty, "Map"); ok {
		return true
	}
	if _, ok := types.ParseGenericArg(ty, "Set"); ok {
		return true
	}
	if el, ok := types.ParseGenericArg(ty, "ReadonlyArray"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if el, ok := types.ParseGenericArg(ty, "ReadSpan"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if el, ok := types.ParseGenericArg(ty, "StorageReadBuffer"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if k, v, ok := types.ParseTwoGenericArgs(ty, "ReadonlyMap"); ok {
		return c.typeHasDeepMutableSurface(k, depth+1, visited) || c.typeHasDeepMutableSurface(v, depth+1, visited)
	}
	if el, ok := types.ParseGenericArg(ty, "ReadonlySet"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if elems, isRO, isTup := types.ParseTupleOrEmpty(ty); isTup {
		if !isRO {
			return true
		}
		for _, el := range elems {
			if c.typeHasDeepMutableSurface(el, depth+1, visited) {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(ty, "ro:deep:") {
		return false
	}
	td := c.typeByID[ty]
	if td == nil || visited[td.ID] {
		return false
	}
	visited[td.ID] = true
	defer delete(visited, td.ID)
	if c.TypeHasMutableSurfaceOrMethods(td) {
		return true
	}
	for _, f := range td.Fields {
		if c.typeHasDeepMutableSurface(f.Type, depth+1, visited) {
			return true
		}
	}
	return false
}

func (c *Checker) TypeHasMutableSurfaceOrMethods(td *schema.TypeDecl) bool {
	if td == nil {
		return false
	}
	c.host.EnsureTypePopulated(td)
	for _, f := range td.Fields {
		if !f.Readonly {
			return true
		}
	}
	for _, m := range td.Methods {
		switch m.Kind {
		case "setter", "method", "call_sig":
			return true
		case "getter":
			if c.getterSlotMayMutateThis(m) {
				return true
			}
		}
	}
	return false
}

// hasPolymorphicMutableRisk reports whether stripping Readonly<> to dstTD or escaping `this` as non-readonly dstTD
// could expose a mutable subclass/implementor surface (mutating getter override, mutating arrow property,
// or nominal class downcast to a mutable subclass).
func (c *Checker) HasPolymorphicMutableRisk(srcTD, dstTD *schema.TypeDecl) bool {
	if dstTD == nil {
		return false
	}
	c.host.EnsureTypePopulated(dstTD)
	// 1. Concrete base class targets allow nominal downcasts (`b as Sub`) and virtual getter dispatch to subclasses.
	if dstTD.Kind == "class" {
		for _, cand := range c.host.Types() {
			if cand == nil || cand.ID == dstTD.ID || strings.HasPrefix(cand.ID, "ro:") || cand.Kind != "class" {
				continue
			}
			if c.IsSubclassOf(cand, dstTD) && c.TypeHasMutableSurfaceOrMethods(cand) {
				return true
			}
		}
		return false
	}
	// 2. All-readonly interface / struct_lit targets: only risky if a backing concrete type (or subclass/implementor)
	// implements an exposed property via a mutating getter or a mutating arrow-function property!
	if dstTD.Kind == "interface" || dstTD.Kind == "struct_lit" {
		type exposedProp struct {
			name       string
			isCallable bool
		}
		var exposed []exposedProp
		for _, f := range dstTD.Fields {
			exposed = append(exposed, exposedProp{name: f.Name, isCallable: c.IsCallableTypeString(f.Type)})
		}
		for _, m := range dstTD.Methods {
			if m.Kind == "getter" {
				exposed = append(exposed, exposedProp{name: m.Name, isCallable: c.IsCallableTypeString(m.ReturnType)})
			}
		}
		if len(exposed) == 0 {
			return false
		}
		candMutatesExposed := func(cand *schema.TypeDecl) bool {
			if cand == nil {
				return false
			}
			c.host.EnsureTypePopulated(cand)
			for _, ep := range exposed {
				if g := c.host.FindMethod(cand, ep.name, "getter"); g != nil && c.getterSlotMayMutateThis(*g) {
					return true
				}
				if ep.isCallable && c.arrowFieldMayMutateThis(cand, ep.name) {
					return true
				}
			}
			// If `dstTD` itself carries a deep mutable surface (e.g. `interface InvArr<T> { readonly arr: T[] }`)
			// so downcasting `dstTD as Cand` is permitted for non-readonly callers, reject stripping Readonly<>
			// into `dstTD` whenever concrete `cand` can be downcast and exposes mutable fields/methods!
			if cand.Kind == "class" && c.typeHasDeepMutableSurface(dstTD.ID, 0, map[string]bool{}) && c.TypeStructurallyHasShape(cand, dstTD) {
				allDstFieldsROOnCand := true
				for _, df := range dstTD.Fields {
					if _, fIdx := c.host.ResolveMemberField(cand.ID, df.Name); fIdx >= 0 && fIdx < len(cand.Fields) && !cand.Fields[fIdx].Readonly {
						allDstFieldsROOnCand = false
						break
					}
				}
				if allDstFieldsROOnCand && (c.TypeHasMutableSurfaceOrMethods(cand) || (srcTD != nil && strings.HasPrefix(srcTD.ID, "ro:deep:") && c.typeHasDeepMutableSurface(cand.ID, 0, map[string]bool{}))) {
					return true
				}
			}
			return false
		}
		if srcTD != nil {
			baseTD := srcTD
			if baseID := c.readonlyViewBase[srcTD.ID]; baseID != "" && baseID != srcTD.ID {
				if b := c.typeByID[baseID]; b != nil {
					baseTD = b
				}
			}
			if candMutatesExposed(baseTD) {
				return true
			}
			for _, cand := range c.host.Types() {
				if cand == nil || cand.ID == baseTD.ID || strings.HasPrefix(cand.ID, "ro:") {
					continue
				}
				if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" {
					continue
				}
				if baseTD.Kind == "class" {
					if c.IsSubclassOf(cand, baseTD) && candMutatesExposed(cand) {
						return true
					}
				} else if (baseTD.Kind == "interface" || baseTD.Kind == "struct_lit") && c.TypeStructurallyHasShape(cand, baseTD) {
					if candMutatesExposed(cand) {
						return true
					}
				}
			}
			return false
		}
		for _, cand := range c.host.Types() {
			if cand == nil || cand.ID == dstTD.ID || strings.HasPrefix(cand.ID, "ro:") {
				continue
			}
			if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" {
				continue
			}
			if c.TypeStructurallyHasShape(cand, dstTD) && candMutatesExposed(cand) {
				return true
			}
		}
	}
	return false
}

func (c *Checker) stripsReadonlyGuardedMembers(srcTD, dstTD *schema.TypeDecl) bool {
	if srcTD == nil || dstTD == nil {
		return false
	}
	guarded := c.readonlyGuardedMembers[srcTD.ID]
	if len(guarded) == 0 {
		return false
	}
	if strings.HasPrefix(dstTD.ID, "ro:") || c.readonlyViewBase[dstTD.ID] != "" {
		return false
	}
	dstGuarded := c.readonlyGuardedMembers[dstTD.ID]
	for name := range guarded {
		if dstGuarded != nil && dstGuarded[name] {
			continue
		}
		if fIdx := schema.FindFieldIndex(dstTD, name); fIdx >= 0 && !dstTD.Fields[fIdx].Readonly {
			return true
		}
		if c.host.FindMethod(dstTD, name, "method") != nil || c.host.FindMethod(dstTD, name, "setter") != nil {
			return true
		}
	}
	return false
}

func (c *Checker) isReadonlyEscalationArm(tp, ap string) bool {
	return c.isReadonlyEscalationArmDepth(tp, ap, 0)
}

func (c *Checker) isReadonlyEscalationArmDepth(tp, ap string, depth int) bool {
	if depth > 8 {
		return false
	}
	tdT, tdA := c.typeByID[tp], c.typeByID[ap]
	if tdT == nil || tdA == nil || tdT.ID == tdA.ID {
		return false
	}
	c.host.EnsureTypePopulated(tdT)
	c.host.EnsureTypePopulated(tdA)
	if !c.TypeStructurallyHasShape(tdA, tdT) && !c.TypeStructurallyHasShape(tdT, tdA) {
		return false
	}
	if c.readonlyViewBase[tdA.ID] != "" && !strings.HasPrefix(tdT.ID, "ro:") && c.readonlyViewBase[tdT.ID] == "" && (c.TypeHasMutableSurfaceOrMethods(tdT) || (strings.HasPrefix(tdA.ID, "ro:deep:") && c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{})) || c.HasPolymorphicMutableRisk(tdA, tdT)) {
		return true
	}
	if (tdA.Kind == "interface" || tdA.Kind == "struct_lit") && !c.TypeHasMutableSurfaceOrMethods(tdA) &&
		!c.typeHasDeepMutableSurface(tdA.ID, 0, map[string]bool{}) &&
		!strings.HasPrefix(tdT.ID, "ro:") && c.readonlyViewBase[tdT.ID] == "" &&
		(c.TypeHasMutableSurfaceOrMethods(tdT) || c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{}) || c.HasPolymorphicMutableRisk(tdA, tdT)) {
		return true
	}
	if c.stripsReadonlyGuardedMembers(tdA, tdT) {
		return true
	}
	for _, fT := range tdT.Fields {
		if fAIdx := schema.FindFieldIndex(tdA, fT.Name); fAIdx >= 0 {
			if !fT.Readonly && tdA.Fields[fAIdx].Readonly {
				return true
			}
			if tdA.Fields[fAIdx].Type != fT.Type && c.isReadonlyEscalationArmDepth(fT.Type, tdA.Fields[fAIdx].Type, depth+1) {
				return true
			}
		} else if !fT.Readonly && c.host.FindMethod(tdA, fT.Name, "getter") != nil && c.host.FindMethod(tdA, fT.Name, "setter") == nil {
			return true
		}
	}
	for _, mT := range tdT.Methods {
		if mT.Kind != "setter" {
			continue
		}
		if c.host.FindMethod(tdA, mT.Name, "setter") == nil {
			if fAIdx := schema.FindFieldIndex(tdA, mT.Name); fAIdx >= 0 {
				if tdA.Fields[fAIdx].Readonly {
					return true
				}
			} else if c.host.FindMethod(tdA, mT.Name, "getter") != nil {
				return true
			}
		}
	}
	return false
}

func (c *Checker) CheckAsNonScalarCast(targetType, actual string, sf *ast.SourceFile, node *ast.Node) {
	if targetType == "" || actual == "" || targetType == actual || actual == "never" {
		return
	}
	// E1/E2 scratch views, binary views, and nominal SIMD math cast rules.
	if c.CheckVecScratchBinaryCast(targetType, actual, sf, node) {
		return
	}
	// Non-escaping ReadSpan<T> / Span<T> can NEVER be cast or erased into a non-span type (`unknown`, `{}`, etc.).
	if types.SpanTypeHasAny(actual) && targetType != "never" && !types.SpanTypeHasAny(targetType) {
		c.host.AddError("r01-span-escape", "r01-spans", "semantic",
			fmt.Sprintf("'as %s' cannot widen or erase non-escaping borrow type '%s'", targetType, actual), sf, node)
		return
	}
	if targetType == "never" {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'as never' cannot cast '%s' to 'never'", actual), sf, node)
		return
	}
	tgtParts := types.SplitUnionTopLevel(targetType)
	actParts := types.SplitUnionTopLevel(actual)
	// Pure scalar cast into a non-scalar union with no matching scalar arm (`(x: i8) as (Object | string)`):
	// reject implicit scalar boxing!
	if len(actParts) == 1 && prelude.ScalarTypes[actual] && !slices.Contains(tgtParts, actual) {
		c.CheckScalarCompat(targetType, actual, sf, node)
		return
	}
	if len(tgtParts) == 1 && len(actParts) == 1 {
		if c.readonlyViewBase[actual] != "" && !strings.HasPrefix(targetType, "ro:") && c.readonlyViewBase[targetType] == "" {
			if tdT := c.typeByID[targetType]; tdT != nil && (c.TypeHasMutableSurfaceOrMethods(tdT) || (strings.HasPrefix(actual, "ro:deep:") && c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{})) || c.HasPolymorphicMutableRisk(c.typeByID[actual], tdT)) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot strip Readonly<> protection from '%s'", tdT.Name, actual), sf, node)
				return
			}
		}
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil && c.stripsReadonlyGuardedMembers(tdA, tdT) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot strip Readonly<> member protection from '%s'", tdT.Name, actual), sf, node)
			return
		}
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil &&
			(tdA.Kind == "interface" || tdA.Kind == "struct_lit") && !c.TypeHasMutableSurfaceOrMethods(tdA) &&
			!c.typeHasDeepMutableSurface(tdA.ID, 0, map[string]bool{}) &&
			!strings.HasPrefix(targetType, "ro:") && c.readonlyViewBase[targetType] == "" &&
			(c.TypeHasMutableSurfaceOrMethods(tdT) || c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{}) || c.HasPolymorphicMutableRisk(tdA, tdT)) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot escalate deeply-readonly structural view '%s' into mutable type '%s'", tdT.Name, tdA.Name, tdT.Name), sf, node)
			return
		}
		if c.IsUnsafeScalarDowncast(targetType, actual, 0) {
			displayTarget := targetType
			if tdT := c.typeByID[targetType]; tdT != nil && tdT.Name != "" {
				displayTarget = tdT.Name
			}
			if actual == "unknown" {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast 'unknown' to '%s'; narrow with 'instanceof %s' or a type guard first", displayTarget, displayTarget, displayTarget), sf, node)
			} else {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast '%s' into layout '%s' without matching members", displayTarget, actual, displayTarget), sf, node)
			}
			return
		}
		// Valid runtime-checked nominal class downcast (`Base as Sub` or `NonEmptyIface as Impl`):
		// check compatibility of all shared members (present on `tdA`) without rejecting `Sub`'s own extra subclass fields!
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil && tdT.Kind == "class" && !c.IsEmptyOrTopObject(actual) && (c.IsSubclassOf(tdT, tdA) || c.TypeStructurallyHasShape(tdT, tdA)) {
			c.host.EnsureTypePopulated(tdT)
			c.host.EnsureTypePopulated(tdA)
			for _, fA := range tdA.Fields {
				if fT, fIdx := c.host.ResolveMemberField(tdT.ID, fA.Name); fIdx >= 0 && fT != "" {
					if !tdT.Fields[fIdx].Readonly {
						if fA.Readonly {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("readonly field '%s.%s' cannot be cast to mutable field '%s.%s'", tdA.Name, fA.Name, tdT.Name, fA.Name), sf, node)
						} else {
							c.CheckMutableSlotInvariant(fT, fA.Type, sf, node, 0)
						}
					} else {
						c.CheckScalarCompat(fT, fA.Type, sf, node)
					}
				} else if gT := c.host.FindMethod(tdT, fA.Name, "getter"); gT != nil {
					rT := gT.ReturnType
					if fnT := c.fnByID[gT.FunctionID]; fnT != nil {
						rT = c.host.EnsureFunctionReturnType(fnT)
					}
					if rT != "" {
						c.CheckScalarCompat(rT, fA.Type, sf, node)
					}
				} else if mT := c.host.FindMethod(tdT, fA.Name, "method"); mT != nil {
					arms, hasNonCallable, hasNullish, hasUnknown := c.ExtractCallableArms(fA.Type)
					if (!mT.Optional && (hasNullish || len(arms) == 0)) || hasNonCallable || hasUnknown {
						c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("property '%s.%s' of type '%s' cannot be cast to method '%s.%s'", tdA.Name, fA.Name, fA.Type, tdT.Name, mT.Name), sf, node)
					} else {
						pT, rT := c.host.ResolveMethodSlotSig(*mT)
						for _, arm := range arms {
							c.CheckMethodSlotSigCompat(pT, rT, arm.Params, arm.Ret, tdT.Name+"."+mT.Name, tdA.Name+"."+fA.Name, sf, node, 0)
						}
					}
				}
				if !fA.Readonly {
					if sT := c.host.FindMethod(tdT, fA.Name, "setter"); sT != nil {
						sParam := ""
						if sFn := c.fnByID[sT.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							sParam = sFn.Params[1].Type
						} else if len(sT.ParamTypes) > 0 {
							sParam = sT.ParamTypes[0]
						}
						if sParam != "" && sParam != "unknown" {
							c.CheckScalarCompat(sParam, fA.Type, sf, node)
						}
					}
				}
			}
			for _, mA := range tdA.Methods {
				if mA.Kind == "static_method" || mA.Kind == "static_getter" || mA.Kind == "static_setter" {
					continue
				}
				if mT := c.host.FindMethod(tdT, mA.Name, mA.Kind); mT != nil {
					if mA.Kind == "method" && !mT.Optional && mA.Optional {
						c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("optional method '%s.%s' cannot be cast to required method '%s.%s'", tdA.Name, mA.Name, tdT.Name, mT.Name), sf, node)
					}
					var pT, pA []string
					var rT, rA string
					if fnT := c.fnByID[mT.FunctionID]; fnT != nil {
						for i := 1; i < len(fnT.Params); i++ {
							pT = append(pT, fnT.Params[i].Type)
						}
						rT = c.host.EnsureFunctionReturnType(fnT)
					} else {
						pT, rT = mT.ParamTypes, mT.ReturnType
					}
					if fnA := c.fnByID[mA.FunctionID]; fnA != nil {
						for i := 1; i < len(fnA.Params); i++ {
							pA = append(pA, fnA.Params[i].Type)
						}
						rA = c.host.EnsureFunctionReturnType(fnA)
					} else {
						pA, rA = mA.ParamTypes, mA.ReturnType
					}
					c.checkFnSigCompat(pT, rT, pA, rA, tdT.Name+"."+mT.Name, tdA.Name+"."+mA.Name, sf, node, 0)
				} else if mA.Kind == "getter" {
					rA := mA.ReturnType
					if fnA := c.fnByID[mA.FunctionID]; fnA != nil {
						rA = c.host.EnsureFunctionReturnType(fnA)
					}
					if fT, fIdx := c.host.ResolveMemberField(tdT.ID, mA.Name); fIdx >= 0 && fT != "" && rA != "" {
						if !tdT.Fields[fIdx].Readonly && c.host.FindMethod(tdA, mA.Name, "setter") == nil {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("getter-only property '%s.%s' without a setter cannot be cast to mutable field '%s.%s'", tdA.Name, mA.Name, tdT.Name, mA.Name), sf, node)
						} else {
							c.CheckScalarCompat(fT, rA, sf, node)
						}
					} else if mT := c.host.FindMethod(tdT, mA.Name, "method"); mT != nil {
						arms, hasNonCallable, hasNullish, hasUnknown := c.ExtractCallableArms(rA)
						if (!mT.Optional && (hasNullish || len(arms) == 0)) || hasNonCallable || hasUnknown {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("getter '%s.%s' of type '%s' cannot be cast to method '%s.%s'", tdA.Name, mA.Name, rA, tdT.Name, mT.Name), sf, node)
						} else {
							pT, rT := c.host.ResolveMethodSlotSig(*mT)
							for _, arm := range arms {
								c.CheckMethodSlotSigCompat(pT, rT, arm.Params, arm.Ret, tdT.Name+"."+mT.Name, tdA.Name+"."+mA.Name, sf, node, 0)
							}
						}
					}
				} else if mA.Kind == "setter" {
					pA := ""
					if fnA := c.fnByID[mA.FunctionID]; fnA != nil && len(fnA.Params) >= 2 {
						pA = fnA.Params[1].Type
					} else if len(mA.ParamTypes) > 0 {
						pA = mA.ParamTypes[0]
					}
					if fT, fIdx := c.host.ResolveMemberField(tdT.ID, mA.Name); fIdx >= 0 && fT != "" && pA != "" {
						c.CheckScalarCompat(fT, pA, sf, node)
					}
				}
			}
			// Check shared generic methods (present on `tdA`) without rejecting new generic methods declared only on `Sub`!
			c.checkGenericClassMethodsCompat(tdA, tdT, sf, node, 0)
			if d1 := c.classDeclByTypeID[targetType]; d1 != nil && d1 == c.classDeclByTypeID[actual] {
				if s1, ok1 := c.classTypeSubst[targetType]; ok1 {
					if s2, ok2 := c.classTypeSubst[actual]; ok2 {
						for k, v1 := range s1 {
							if v2, exists := s2[k]; exists && !c.genericClassTypeParamMentioned(d1, k) {
								c.CheckScalarCompat(v1, v2, sf, node)
							}
						}
					}
				}
			}
			return
		}
		c.CheckScalarCompat(targetType, actual, sf, node)
		return
	}
	// Consistent union `as` narrowing for non-scalar targets: reject unchecked nullish stripping (`Box | null as Box`)
	// and unnarrowed scalar+ref downcasts (`i8 | Box as Box`) symmetrically with `checkAsScalarCast`.
	if len(actParts) > 1 {
		for _, ap := range actParts {
			if (ap == "null" || ap == "undefined") && !slices.Contains(tgtParts, ap) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot strip nullish arm '%s' from '%s' with 'as'; narrow first or use '!'", targetType, ap, actual), sf, node)
				return
			}
			if prelude.ScalarTypes[ap] && !slices.Contains(tgtParts, ap) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast union '%s' containing scalar arm '%s' to '%s'; narrow first with typeof", targetType, actual, ap, targetType), sf, node)
				return
			}
		}
	}
	for _, tp := range tgtParts {
		if tp == "null" || tp == "undefined" || prelude.ScalarTypes[tp] {
			continue
		}
		if slices.Contains(actParts, tp) {
			// Even when `tp` is already in `actParts`, reject if ANY other arm `ap` in `actParts` is an erased top/supertype
			// or a covariant mutable-container/tuple/field alias (`Sub[] | Base[] as Base[]`, `i8[] | (i8|string)[] as (i8|string)[]`).
			for _, ap := range actParts {
				if ap == tp || ap == "null" || ap == "undefined" || prelude.ScalarTypes[ap] {
					continue
				}
				if c.isUnsafeSupertypeArmInUnion(tp, ap) || c.isCovariantMutableAlias(tp, ap, sf, node) || c.isReadonlyEscalationArm(tp, ap) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot narrow union '%s' containing incompatible/mutable-alias arm '%s' into layout '%s'", targetType, actual, ap, tp), sf, node)
					break
				}
			}
			continue
		}
		var firstFailDiags []schema.Diagnostic
		triedAny := false
		matchedAny := false
		sawErasedArm := false
		unsafeSuperArm := ""
		for _, ap := range actParts {
			if ap == "null" || ap == "undefined" || prelude.ScalarTypes[ap] {
				continue
			}
			if c.IsUnsafeScalarDowncast(tp, ap, 0) {
				sawErasedArm = true
				if unsafeSuperArm == "" && c.isUnsafeSupertypeArmInUnion(tp, ap) {
					unsafeSuperArm = ap
				}
				continue
			}
			if unsafeSuperArm == "" && (c.isCovariantMutableAlias(tp, ap, sf, node) || c.isReadonlyEscalationArm(tp, ap)) {
				unsafeSuperArm = ap
			}
			if !c.TypesCanOverlapNonScalar(tp, ap) {
				continue
			}
			triedAny = true
			hadErr, captured := c.host.RunSpeculative(func() {
				c.CheckAsNonScalarCast(tp, ap, sf, node)
			})
			if !hadErr {
				matchedAny = true
			} else if firstFailDiags == nil {
				firstFailDiags = captured
			}
		}
		if unsafeSuperArm != "" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot narrow union '%s' containing erased/supertype arm '%s' into scalar-bearing layout '%s'", targetType, actual, unsafeSuperArm, tp), sf, node)
		} else if triedAny && !matchedAny && len(firstFailDiags) > 0 {
			for _, d := range firstFailDiags {
				c.host.AppendDiag(d)
			}
		} else if !matchedAny && sawErasedArm {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot cast erased/structural union '%s' into scalar-bearing layout '%s'", targetType, actual, tp), sf, node)
		}
	}
}

func (c *Checker) CheckAsScalarCast(actual, targetType string, sf *ast.SourceFile, node *ast.Node) {
	if actual == "" || targetType == "" || actual == targetType || actual == "never" {
		return
	}
	targetScalars := types.ExtractScalarMembers(targetType)
	if len(targetScalars) == 0 {
		return
	}
	if actual == "unknown" || c.isTopOrAllOptionalObject(actual) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'as %s' cannot convert '%s' to fixed-width scalar target '%s'; use an explicit conversion call", targetType, actual, targetType), sf, node)
		return
	}
	if prelude.ScalarTypes[actual] {
		if !slices.Contains(targetScalars, actual) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot convert '%s' to fixed-width scalar target '%s'; use an explicit conversion call (checked_*/wrap_*/reinterpret_*/to*)", targetType, actual, targetType), sf, node)
		}
		return
	}
	targetParts := types.SplitUnionTopLevel(targetType)
	var nonScalarNonNullTargets []string
	for _, tp := range targetParts {
		if tp != "null" && tp != "undefined" && !prelude.ScalarTypes[tp] {
			nonScalarNonNullTargets = append(nonScalarNonNullTargets, tp)
		}
	}
	// Union actual: EVERY arm of `actual` (scalar, nullish, or non-scalar) must be safely represented in `targetType`.
	// Rejects `(i8 | f32) as (i8 | string)`, `(i8 | f32) as (i8 | Box)`, `(i8 | string) as (i8 | f32)`,
	// `(i8 | f32) as i8`, `(i8 | string) as i8`, and `string | undefined as (i8 | undefined)`.
	if actParts := types.SplitUnionTopLevel(actual); len(actParts) > 1 {
		for _, p := range actParts {
			if p == "unknown" || c.isTopOrAllOptionalObject(p) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot convert union '%s' containing top/empty type '%s' to fixed-width scalar target '%s'", targetType, actual, p, targetType), sf, node)
				return
			}
			if prelude.ScalarTypes[p] {
				if !slices.Contains(targetScalars, p) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot convert union '%s' containing distinct scalar '%s' to fixed-width scalar target '%s'; narrow first then use an explicit conversion call", targetType, actual, p, targetType), sf, node)
					return
				}
				continue
			}
			if p == "null" || p == "undefined" {
				if !slices.Contains(targetParts, p) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot strip nullish arm '%s' from '%s' with 'as'; narrow first or use '!'", targetType, p, actual), sf, node)
					return
				}
				continue
			}
			armOK := slices.Contains(targetParts, p)
			if !armOK {
				for _, tp := range nonScalarNonNullTargets {
					if c.TypesCanOverlapNonScalar(tp, p) && !c.IsUnsafeScalarDowncast(tp, p, 0) {
						armOK = true
						break
					}
				}
			}
			if !armOK {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot convert union '%s' containing incompatible arm '%s' to fixed-width scalar target '%s'", targetType, actual, p, targetType), sf, node)
				return
			}
		}
		return
	}
	// Single non-scalar actual (e.g. `Number`, structural interface, class, `string`, `Array`, `null`, `undefined`):
	// only valid when widening into a matching non-scalar/nullish arm of a union target!
	if slices.Contains(targetParts, actual) {
		return
	}
	for _, tp := range nonScalarNonNullTargets {
		if c.TypesCanOverlapNonScalar(tp, actual) {
			return
		}
	}
	c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
		fmt.Sprintf("'as %s' cannot convert non-scalar type '%s' to fixed-width scalar target '%s'; use an explicit conversion call", targetType, actual, targetType), sf, node)
}
