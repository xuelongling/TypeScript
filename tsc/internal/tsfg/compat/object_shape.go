// SPDX-License-Identifier: Apache-2.0
// Class inheritance, sealed/closed object literals, structural shape, and disjoint tag checks.
package compat

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) IsSubclassOf(sub, base *schema.TypeDecl) bool {
	if sub == nil || base == nil {
		return false
	}
	seen := map[string]bool{}
	for cur := sub; cur != nil; {
		if cur.ID == base.ID {
			return true
		}
		if seen[cur.ID] || cur.BaseClass == "" {
			break
		}
		seen[cur.ID] = true
		cur = c.typeByID[cur.BaseClass]
	}
	return false
}

func (c *Checker) isClosedFreshObjectNodeForMember(node *ast.Node, memberName string, depth int) bool {
	if node == nil || depth > 8 {
		return false
	}
	for node != nil && node.Kind == ast.KindParenthesizedExpression {
		node = node.AsParenthesizedExpression().Expression
	}
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindObjectLiteralExpression:
		ol := node.AsObjectLiteralExpression()
		if ol.Properties != nil {
			for _, p := range ol.Properties.Nodes {
				if p == nil {
					continue
				}
				if p.Kind == ast.KindSpreadAssignment {
					return false
				}
				if memberName != "" {
					switch p.Kind {
					case ast.KindPropertyAssignment:
						if k, ok := schema.SafePropNameText(p.AsPropertyAssignment().Name()); ok && k == memberName {
							return false
						}
					case ast.KindShorthandPropertyAssignment:
						if k, ok := schema.SafePropNameText(p.AsShorthandPropertyAssignment().Name()); ok && k == memberName {
							return false
						}
					}
				}
			}
		}
		return true
	case ast.KindNewExpression:
		return true
	case ast.KindAsExpression:
		ae := node.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return c.isClosedFreshObjectNodeForMember(ae.Expression, memberName, depth+1)
		}
		return false
	case ast.KindTypeAssertionExpression:
		ta := node.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return c.isClosedFreshObjectNodeForMember(ta.Expression, memberName, depth+1)
		}
		return false
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		return c.isClosedFreshObjectNodeForMember(ce.WhenTrue, memberName, depth+1) && c.isClosedFreshObjectNodeForMember(ce.WhenFalse, memberName, depth+1)
	case ast.KindIdentifier:
		if c.check == nil {
			return false
		}
		sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(node))
		if sym == nil || sym.ValueDeclaration == nil || sym.ValueDeclaration.Kind != ast.KindVariableDeclaration {
			return false
		}
		vd := sym.ValueDeclaration.AsVariableDeclaration()
		if vd.Initializer == nil {
			return false
		}
		vdl := sym.ValueDeclaration.Parent
		if vdl == nil || vdl.Kind != ast.KindVariableDeclarationList || vdl.Flags&ast.NodeFlagsConst == 0 {
			return false
		}
		return c.isClosedFreshObjectNodeForMember(vd.Initializer, memberName, depth+1)
	}
	return false
}

func (c *Checker) isTypeSealedWithoutMember(td2 *schema.TypeDecl, memberName string) bool {
	if td2 == nil {
		return false
	}
	if baseID := c.readonlyViewBase[td2.ID]; baseID != "" && baseID != td2.ID {
		if baseTD := c.typeByID[baseID]; baseTD != nil {
			td2 = baseTD
		}
	}
	c.host.EnsureTypePopulated(td2)
	if td2.Kind == "value" || td2.Kind == "component" || td2.IsAbi {
		return schema.FindFieldIndex(td2, memberName) < 0 &&
			c.host.FindMethod(td2, memberName, "method") == nil &&
			c.host.FindMethod(td2, memberName, "getter") == nil &&
			c.host.FindMethod(td2, memberName, "setter") == nil
	}
	if td2.Kind == "class" && !strings.HasPrefix(td2.ConstructorID, "extern:") {
		for _, cand := range c.host.Types() {
			if cand == nil || cand.ID == td2.ID || strings.HasPrefix(cand.ID, "ro:") || cand.Kind != "class" {
				continue
			}
			if !c.IsSubclassOf(cand, td2) {
				continue
			}
			c.host.EnsureTypePopulated(cand)
			if schema.FindFieldIndex(cand, memberName) >= 0 ||
				c.host.FindMethod(cand, memberName, "method") != nil ||
				c.host.FindMethod(cand, memberName, "getter") != nil ||
				c.host.FindMethod(cand, memberName, "setter") != nil {
				return false
			}
		}
		return true
	}
	return false
}

func (c *Checker) isClosedFreshObjectNode(node *ast.Node, depth int) bool {
	return c.isClosedFreshObjectNodeForMember(node, "", depth)
}

func (c *Checker) objectLitPropNode(node *ast.Node, propName string, depth int) *ast.Node {
	if node == nil || depth > 8 {
		return nil
	}
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
			continue
		case ast.KindAsExpression:
			if ast.IsConstTypeReference(node.AsAsExpression().Type) {
				node = node.AsAsExpression().Expression
				continue
			}
			return nil
		case ast.KindTypeAssertionExpression:
			if ast.IsConstTypeReference(node.AsTypeAssertion().Type) {
				node = node.AsTypeAssertion().Expression
				continue
			}
			return nil
		case ast.KindIdentifier:
			if c.check == nil {
				return nil
			}
			sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(node))
			if sym == nil || sym.ValueDeclaration == nil || sym.ValueDeclaration.Kind != ast.KindVariableDeclaration {
				return nil
			}
			vd := sym.ValueDeclaration.AsVariableDeclaration()
			if vd.Type != nil || vd.Initializer == nil {
				return nil
			}
			vdl := sym.ValueDeclaration.Parent
			if vdl == nil || vdl.Kind != ast.KindVariableDeclarationList || vdl.Flags&ast.NodeFlagsConst == 0 {
				return nil
			}
			return c.objectLitPropNode(vd.Initializer, propName, depth+1)
		}
		break
	}
	if node == nil || node.Kind != ast.KindObjectLiteralExpression {
		return nil
	}
	ol := node.AsObjectLiteralExpression()
	if ol.Properties == nil {
		return nil
	}
	for _, p := range ol.Properties.Nodes {
		if p == nil {
			continue
		}
		if p.Kind == ast.KindSpreadAssignment {
			return nil
		}
	}
	for _, p := range ol.Properties.Nodes {
		if p == nil {
			continue
		}
		switch p.Kind {
		case ast.KindPropertyAssignment:
			pa := p.AsPropertyAssignment()
			if k, ok := schema.SafePropNameText(pa.Name()); ok && k == propName {
				return pa.Initializer
			}
		case ast.KindShorthandPropertyAssignment:
			sp := p.AsShorthandPropertyAssignment()
			if k, ok := schema.SafePropNameText(sp.Name()); ok && k == propName {
				return sp.Name()
			}
		}
	}
	return nil
}

func (c *Checker) IsEmptyOrTopObject(t string) bool {
	if t == "unknown" || t == "object" || t == c.host.EmptyObjectTypeID() {
		return true
	}
	if base := c.readonlyViewBase[t]; base != "" && base != t {
		return c.IsEmptyOrTopObject(base)
	}
	if td := c.typeByID[t]; td != nil && (td.Kind == "interface" || td.Kind == "struct_lit" || td.Kind == "class") {
		c.host.EnsureTypePopulated(td)
		if len(td.Fields) > 0 || len(td.Methods) > 0 || c.structLitOpenVal[td.ID] != "" {
			return false
		}
		if td.Kind == "class" && td.BaseClass != "" {
			return c.IsEmptyOrTopObject(td.BaseClass)
		}
		return true
	}
	return false
}

func (c *Checker) isTopOrAllOptionalObject(t string) bool {
	if c.IsEmptyOrTopObject(t) {
		return true
	}
	if base := c.readonlyViewBase[t]; base != "" && base != t {
		return c.isTopOrAllOptionalObject(base)
	}
	if td := c.typeByID[t]; td != nil && (td.Kind == "interface" || td.Kind == "struct_lit" || td.Kind == "class") {
		c.host.EnsureTypePopulated(td)
		if c.structLitOpenVal[td.ID] != "" {
			return false
		}
		for _, f := range td.Fields {
			if !f.Optional {
				return false
			}
		}
		for _, m := range td.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
				continue
			}
			if m.Kind != "method" || !m.Optional {
				return false
			}
		}
		if td.Kind == "class" && td.BaseClass != "" {
			return c.isTopOrAllOptionalObject(td.BaseClass)
		}
		return true
	}
	return false
}

func (c *Checker) isNonNominalLayout(t string) bool {
	if prelude.ScalarTypes[t] || t == "" || t == "unknown" || t == "void" || t == "string" || t == "null" || t == "undefined" || t == "never" {
		return false
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" || td.Kind == "interface" || td.Kind == "value" || td.Kind == "component" || len(c.classTypeSubst[t]) > 0 {
			return true
		}
		return false // nominal non-generic GC class (runtime-checked nominal downcast)
	}
	return types.IsParameterizedContainerOrFn(t) || types.IsKnownBuiltinContainer(t)
}

func (c *Checker) TypeHasShapeAllowingMethodTearoff(actualTD, expectedTD *schema.TypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	c.host.EnsureTypePopulated(actualTD)
	c.host.EnsureTypePopulated(expectedTD)
	usedMethodForField := false
	for _, f := range expectedTD.Fields {
		if f.Optional {
			continue
		}
		if schema.FindFieldIndex(actualTD, f.Name) >= 0 || c.host.FindMethod(actualTD, f.Name, "getter") != nil {
			continue
		}
		if c.IsCallableTypeString(f.Type) && c.host.FindMethod(actualTD, f.Name, "method") != nil {
			usedMethodForField = true
			continue
		}
		return false
	}
	return usedMethodForField
}

func (c *Checker) TypeStructurallyHasShape(actualTD, expectedTD *schema.TypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	if actualTD.ID == expectedTD.ID {
		return true
	}
	c.host.EnsureTypePopulated(actualTD)
	c.host.EnsureTypePopulated(expectedTD)
	if slices.Contains(actualTD.Implements, expectedTD.ID) {
		return true
	}
	// Check class inheritance chain
	for cur := actualTD; cur != nil && cur.BaseClass != ""; {
		if cur.BaseClass == expectedTD.ID {
			return true
		}
		cur = c.typeByID[cur.BaseClass]
	}
	// Same generic class declaration (e.g. Box<f32> vs Box<i8>) always shares structural shape.
	if d1 := c.classDeclByTypeID[expectedTD.ID]; d1 != nil && d1 == c.classDeclByTypeID[actualTD.ID] {
		return true
	}
	for _, f := range expectedTD.Fields {
		if f.Optional {
			continue
		}
		if schema.FindFieldIndex(actualTD, f.Name) < 0 && c.host.FindMethod(actualTD, f.Name, "getter") == nil {
			return false
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if c.host.FindMethod(actualTD, m.Name, "getter") == nil && schema.FindFieldIndex(actualTD, m.Name) < 0 {
				return false
			}
		case "setter":
			if c.host.FindMethod(actualTD, m.Name, "setter") == nil {
				idx := schema.FindFieldIndex(actualTD, m.Name)
				if idx < 0 || actualTD.Fields[idx].Readonly {
					return false
				}
			}
		case "method":
			if m.Optional {
				continue
			}
			if am := c.host.FindMethod(actualTD, m.Name, "method"); am != nil {
				if am.Optional {
					return false
				}
			} else {
				found, _, _, _, arms, hasNonCallable, hasNullish, _ := c.ResolveCallableMemberField(actualTD, m.Name)
				if !found || hasNonCallable || hasNullish || len(arms) == 0 {
					return false
				}
			}
		case "call_sig":
			if c.host.FindMethod(actualTD, "__call__", "call_sig") == nil {
				return false
			}
		}
	}
	return true
}

func (c *Checker) TypesCanOverlapNonScalar(targetType, armType string) bool {
	if targetType == "" || armType == "" || armType == "null" || armType == "undefined" || targetType == "null" || targetType == "undefined" {
		return false
	}
	if targetType == armType {
		return true
	}
	if overlap, handled := c.CanVecScratchBinaryOverlap(targetType, armType); handled {
		return overlap
	}
	if (targetType == "Function" && c.IsCallableTypeString(armType)) || (armType == "Function" && c.IsCallableTypeString(targetType)) {
		return true
	}
	if len(types.ExtractIndexableElems(targetType)) > 0 && len(types.ExtractIndexableElems(armType)) > 0 {
		return true
	}
	if _, ok1 := types.ExtractPromiseElem(targetType); ok1 {
		if _, ok2 := types.ExtractPromiseElem(armType); ok2 {
			return true
		}
	}
	for _, wrap := range []string{"Array", "ReadonlyArray", "ReadSpan", "Span", "Set", "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike"} {
		if _, ok1 := types.ParseGenericArg(targetType, wrap); ok1 {
			if _, ok2 := types.ParseGenericArg(armType, wrap); ok2 {
				return true
			}
			if aTD := c.typeByID[armType]; aTD != nil {
				return c.BuiltinHasStructuralShape(targetType, aTD) || c.ObjectCanSatisfyBuiltin(aTD, targetType)
			}
			return false
		}
	}
	for _, twoWrap := range types.TwoArgContainers {
		if _, _, ok1 := types.ParseTwoGenericArgs(targetType, twoWrap); ok1 {
			if _, _, ok2 := types.ParseTwoGenericArgs(armType, twoWrap); ok2 {
				return true
			}
			if twoWrap == "ReadonlyMap" {
				if _, _, ok2 := types.ParseTwoGenericArgs(armType, "Map"); ok2 {
					return true
				}
			}
			if aTD := c.typeByID[armType]; aTD != nil {
				return c.BuiltinHasStructuralShape(targetType, aTD) || c.ObjectCanSatisfyBuiltin(aTD, targetType)
			}
			return false
		}
	}
	if t1, _, isTup1 := types.ParseTupleOrEmpty(targetType); isTup1 {
		if t2, _, isTup2 := types.ParseTupleOrEmpty(armType); isTup2 {
			return len(t2) == len(t1)
		}
		if aTD := c.typeByID[armType]; aTD != nil {
			return c.BuiltinHasStructuralShape(targetType, aTD)
		}
		return false
	}
	if _, _, ok1 := types.ParseFnSigType(targetType); ok1 {
		if _, _, ok2 := types.ParseFnSigType(armType); ok2 {
			return true
		}
		if aTD := c.typeByID[armType]; aTD != nil && c.host.FindMethod(aTD, "__call__", "call_sig") != nil {
			return true
		}
		return false
	}
	if tTD := c.typeByID[targetType]; tTD != nil {
		if aTD := c.typeByID[armType]; aTD != nil {
			return c.TypeStructurallyHasShape(aTD, tTD) || c.TypeStructurallyHasShape(tTD, aTD)
		}
		if _, _, okFn := types.ParseFnSigType(armType); okFn && c.host.FindMethod(tTD, "__call__", "call_sig") != nil {
			return true
		}
		return c.BuiltinHasStructuralShape(armType, tTD) || c.ObjectCanSatisfyBuiltin(tTD, armType)
	}
	if aTD := c.typeByID[armType]; aTD != nil {
		return c.BuiltinHasStructuralShape(targetType, aTD) || c.ObjectCanSatisfyBuiltin(aTD, targetType)
	}
	return false
}

func (c *Checker) typeHasAllScalarMembers(actualTD, expectedTD *schema.TypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	if actualTD.ID == expectedTD.ID {
		return true
	}
	c.host.EnsureTypePopulated(actualTD)
	c.host.EnsureTypePopulated(expectedTD)
	if c.IsSubclassOf(actualTD, expectedTD) {
		return true
	}
	if d1 := c.classDeclByTypeID[expectedTD.ID]; d1 != nil && d1 == c.classDeclByTypeID[actualTD.ID] {
		return true
	}
	for _, f := range expectedTD.Fields {
		// Require ALL fields (including optional scalar AND non-scalar fields) so casting a structural supertype
		// (`{ tag: string }` or `Base`) cannot alias an unboxed scalar slot (`extra: i8` / `Box<i8>.val`) as another type!
		fIdx := schema.FindFieldIndex(actualTD, f.Name)
		hasGetter := c.host.FindMethod(actualTD, f.Name, "getter") != nil
		if fIdx < 0 && !hasGetter {
			return false
		}
		if !f.Optional && fIdx >= 0 && actualTD.Fields[fIdx].Optional {
			return false
		}
		if !f.Readonly {
			if fIdx >= 0 && actualTD.Fields[fIdx].Readonly {
				return false
			}
			if fIdx < 0 && c.host.FindMethod(actualTD, f.Name, "setter") == nil {
				return false
			}
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if c.host.FindMethod(actualTD, m.Name, "getter") == nil && schema.FindFieldIndex(actualTD, m.Name) < 0 {
				return false
			}
		case "setter":
			if c.host.FindMethod(actualTD, m.Name, "setter") == nil {
				idx := schema.FindFieldIndex(actualTD, m.Name)
				if idx < 0 || actualTD.Fields[idx].Readonly {
					return false
				}
			}
		case "method":
			if m.Optional {
				continue
			}
			if am := c.host.FindMethod(actualTD, m.Name, "method"); am != nil {
				if am.Optional {
					return false
				}
			} else {
				found, _, _, _, arms, hasNonCallable, hasNullish, _ := c.ResolveCallableMemberField(actualTD, m.Name)
				if !found || hasNonCallable || hasNullish || len(arms) == 0 {
					return false
				}
			}
		case "call_sig":
			if c.host.FindMethod(actualTD, "__call__", "call_sig") == nil {
				return false
			}
		}
	}
	return true
}

func (c *Checker) typesHaveDisjointLiteralTag(td1, td2 *schema.TypeDecl) bool {
	if td1 == nil || td2 == nil {
		return false
	}
	b1 := td1.ID
	if b := c.readonlyViewBase[b1]; b != "" {
		b1 = b
	}
	b2 := td2.ID
	if b := c.readonlyViewBase[b2]; b != "" {
		b2 = b
	}
	lits1 := c.typeFieldLiterals[b1]
	lits2 := c.typeFieldLiterals[b2]
	if len(lits1) == 0 || len(lits2) == 0 {
		return false
	}
	for fname, s1 := range lits1 {
		if len(s1) == 0 || c.typeFieldHasNonLit[b1][fname] || c.typeFieldHasNonLit[b2][fname] {
			continue
		}
		s2 := lits2[fname]
		if len(s2) == 0 {
			continue
		}
		f1Idx := schema.FindFieldIndex(td1, fname)
		f2Idx := schema.FindFieldIndex(td2, fname)
		if f1Idx < 0 || f2Idx < 0 || td1.Fields[f1Idx].Optional || td2.Fields[f2Idx].Optional {
			continue
		}
		if types.RemoveNullishUnion(td1.Fields[f1Idx].Type) != td1.Fields[f1Idx].Type || types.RemoveNullishUnion(td2.Fields[f2Idx].Type) != td2.Fields[f2Idx].Type {
			continue
		}
		overlap := false
		for tag := range s1 {
			if s2[tag] {
				overlap = true
				break
			}
		}
		if !overlap {
			return true
		}
	}
	return false
}
