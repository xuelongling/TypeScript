// SPDX-License-Identifier: Apache-2.0
// Fixed-Width Scalar Type Compatibility, Variance, Builtin Structural Checks, and `as` Cast Soundness
// for the official Go TypeScript 7.0.2 -> `tsfg.hir.v1` Compiler.
package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
)

func isReadOnlyIndexableType(t string) bool {
	if strings.HasPrefix(t, "ro:[") {
		return true
	}
	if _, ok := parseGenericTypeArg(t, "ReadonlyArray"); ok {
		return true
	}
	if _, ok := parseGenericTypeArg(t, "ReadSpan"); ok {
		return true
	}
	if _, ok := parseGenericTypeArg(t, "StorageReadBuffer"); ok {
		return true
	}
	return false
}

type hirCallableArm struct {
	params []string
	ret    string
}

// extractCallableArms parses a single function signature, a callable object/interface (`call_sig`),
// or a union of callables after stripping `null`/`undefined`.
func (c *hirCompiler) extractCallableArms(t string) (arms []hirCallableArm, hasNonCallable bool, hasNullish bool, hasUnknown bool) {
	if t == "" {
		return nil, false, false, false
	}
	nonNull := removeNullishUnion(t)
	hasNullish = nonNull != t
	if nonNull == "" || nonNull == "never" {
		return nil, false, hasNullish, false
	}
	for _, arm := range splitUnionTopLevel(nonNull) {
		if arm == "never" {
			continue
		}
		if arm == "unknown" {
			hasUnknown = true
			continue
		}
		if p, r, ok := parseFnSigType(arm); ok {
			arms = append(arms, hirCallableArm{params: p, ret: r})
			continue
		}
		if armTD := c.typeByID[arm]; armTD != nil {
			c.ensureTypePopulated(armTD)
			if cs := c.findMethod(armTD, "__call__", "call_sig"); cs != nil {
				ps, rt := c.resolveMethodSlotSig(*cs)
				arms = append(arms, hirCallableArm{params: ps, ret: rt})
				continue
			}
		}
		hasNonCallable = true
	}
	return arms, hasNonCallable, hasNullish, hasUnknown
}

func (c *hirCompiler) isCallableTypeString(t string) bool {
	arms, hasNonCallable, _, _ := c.extractCallableArms(t)
	return !hasNonCallable && len(arms) > 0
}

// resolveCallableMemberField resolves a field or getter named `name` on `td` and extracts its callable arms.
func (c *hirCompiler) resolveCallableMemberField(td *tsfgHirTypeDecl, name string) (found bool, fType string, fIdx int, getterSlot *tsfgHirMethodSlot, arms []hirCallableArm, hasNonCallable bool, hasNullish bool, hasUnknown bool) {
	if td == nil {
		return false, "", -1, nil, nil, false, false, false
	}
	c.ensureTypePopulated(td)
	fType, fIdx = c.resolveMemberField(td.ID, name)
	if fIdx < 0 {
		getterSlot = c.findMethod(td, name, "getter")
		if getterSlot != nil && (fType == "" || fType == "unknown") {
			_, fType = c.resolveMethodSlotSig(*getterSlot)
		}
	}
	if fIdx < 0 && getterSlot == nil {
		return false, "", -1, nil, nil, false, false, false
	}
	arms, hasNonCallable, hasNullish, hasUnknown = c.extractCallableArms(fType)
	return true, fType, fIdx, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown
}

func (c *hirCompiler) genericClassTypeParamMentioned(clsDecl *ast.Node, tpName string) bool {
	if clsDecl == nil || tpName == "" {
		return false
	}
	var nodeMentionsTP func(n *ast.Node) bool
	nodeMentionsTP = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier && tr.TypeName.Text() == tpName {
				return true
			}
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if nodeMentionsTP(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var heritage *ast.NodeList
	var members *ast.NodeList
	if clsDecl.Kind == ast.KindClassDeclaration {
		cd := clsDecl.AsClassDeclaration()
		heritage = cd.HeritageClauses
		members = cd.Members
	} else if clsDecl.Kind == ast.KindClassExpression {
		ce := clsDecl.AsClassExpression()
		heritage = ce.HeritageClauses
		members = ce.Members
	} else {
		return false
	}
	if heritage != nil {
		for _, hc := range heritage.Nodes {
			if hc.AsHeritageClause().Token == ast.KindExtendsKeyword && nodeMentionsTP(hc) {
				return true
			}
		}
	}
	if members == nil {
		return false
	}
	for _, m := range members.Nodes {
		if m == nil || hasStaticModifier(m) {
			continue
		}
		switch m.Kind {
		case ast.KindPropertyDeclaration:
			pd := m.AsPropertyDeclaration()
			if nodeMentionsTP(pd.Type) || nodeMentionsTP(pd.Initializer) {
				return true
			}
		case ast.KindConstructor:
			ctor := m.AsConstructorDeclaration()
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier != 0 && nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		case ast.KindMethodDeclaration:
			md := m.AsMethodDeclaration()
			shadowed := false
			if md.TypeParameters != nil {
				for _, mtp := range md.TypeParameters.Nodes {
					if mtp.Name() != nil && mtp.Name().Text() == tpName {
						shadowed = true
						break
					}
				}
			}
			if shadowed {
				continue
			}
			if nodeMentionsTP(md.Type) {
				return true
			}
			if md.Parameters != nil {
				for _, p := range md.Parameters.Nodes {
					if nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		case ast.KindGetAccessor:
			if nodeMentionsTP(m.AsGetAccessorDeclaration().Type) {
				return true
			}
		case ast.KindSetAccessor:
			sa := m.AsSetAccessorDeclaration()
			if sa.Parameters != nil {
				for _, p := range sa.Parameters.Nodes {
					if nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		}
	}
	return false
}

func (c *hirCompiler) checkScalarCompat(expected, actual string, sf *ast.SourceFile, node *ast.Node) {
	c.checkScalarCompatDepth(expected, actual, sf, node, 0)
}

func (c *hirCompiler) checkScalarCompatDepth(expected, actual string, sf *ast.SourceFile, node *ast.Node, depth int) {
	if expected == "" || actual == "" || expected == actual {
		return
	}
	prevFallback := c.compatFallbackNode
	if node != nil && (sf == nil || ast.GetSourceFileOfNode(node) == sf) {
		c.compatFallbackNode = node
	}
	defer func() { c.compatFallbackNode = prevFallback }()
	// Non-escaping ReadSpan<T> / Span<T> can NEVER be widened or erased into a non-span type (`unknown`, `{}`, etc.).
	if spanTypeHasAny(actual) && expected != "never" && !spanTypeHasAny(expected) {
		c.addError("r01-span-escape", "r01-spans", "semantic",
			fmt.Sprintf("non-escaping borrow type '%s' cannot be widened to non-span type '%s'", actual, expected), sf, node)
		return
	}
	if expected == "never" && actual != "never" {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to 'never'", actual), sf, node)
		return
	}
	if expected == "unknown" {
		return
	}
	if actual == "unknown" {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot implicitly convert 'unknown' to '%s'", expected), sf, node)
		return
	}
	sfName := ""
	if sf != nil {
		sfName = sf.FileName()
	}
	if c.diagBufferFullForFile(sfName) {
		return
	}
	if depth > 64 {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("type compatibility check exceeded maximum nesting depth comparing '%s' against '%s'", actual, expected), sf, node)
		return
	}
	pairKey := expected + "\x00" + actual
	if c.compatActive[pairKey] {
		return
	}
	c.compatActive[pairKey] = true
	defer delete(c.compatActive, pairKey)
	// 1. Direct distinct scalar mismatch (e.g. i32 -> f32, i32 -> f64, bool -> i32) or non-scalar into fixed-width scalar
	if tsfgScalarTypes[expected] && tsfgScalarTypes[actual] {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("implicit scalar conversion from '%s' to '%s' is forbidden; use an explicit conversion call", actual, expected), sf, node)
		return
	}
	if tsfgScalarTypes[expected] && actual != "never" && !isSyntheticMtp(actual) && len(splitUnionTopLevel(actual)) == 1 {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to fixed-width scalar '%s'", actual, expected), sf, node)
		return
	}
	if (actual == "null" || actual == "undefined") && expected != "unknown" && !(actual == "undefined" && expected == "void") && !slices.Contains(splitUnionTopLevel(expected), actual) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign nullish type '%s' to non-nullish type '%s'", actual, expected), sf, node)
		return
	}
	if (expected == "null" || expected == "undefined") && actual != "never" && !isSyntheticMtp(actual) && actual != expected {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to '%s'", actual, expected), sf, node)
		return
	}
	// 2. Top-level union actual containing scalar or nullish members (e.g. `i32 | undefined` assigned to `f32 | undefined` or `f32`)
	if actParts := splitUnionTopLevel(actual); len(actParts) > 1 {
		expParts := splitUnionTopLevel(expected)
		for _, ap := range actParts {
			if ap == "null" || ap == "undefined" {
				if expected == "unknown" || (ap == "undefined" && expected == "void") || slices.Contains(expParts, ap) {
					continue
				}
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot assign potentially nullish type '%s' to non-nullish type '%s'", actual, expected), sf, node)
				continue
			}
			c.checkScalarCompatDepth(expected, ap, sf, node, depth+1)
		}
		return
	}
	// 3. Top-level union expectation containing scalar members (e.g. `f32 | undefined` assigned `i32`)
	if expParts := splitUnionTopLevel(expected); len(expParts) > 1 {
		if slices.Contains(expParts, actual) {
			return
		}
		if tsfgScalarTypes[actual] {
			for _, p := range expParts {
				if tsfgScalarTypes[p] {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("implicit scalar conversion from '%s' to union '%s' is forbidden; use an explicit conversion call", actual, expected), sf, node)
					return
				}
			}
			for _, p := range expParts {
				if c.typeByID[p] != nil {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("implicit boxing of fixed-width scalar '%s' into object/interface union '%s' is forbidden", actual, expected), sf, node)
					return
				}
			}
		}
		nonNullExp := removeNullishUnion(expected)
		if nonNullExp != expected && len(splitUnionTopLevel(nonNullExp)) == 1 {
			c.checkScalarCompatDepth(nonNullExp, actual, sf, node, depth+1)
			return
		}
		// Speculatively check all structurally matching union arms so `IA | IB = new SB()` succeeds
		// whenever ANY arm in `expParts` is fully compatible, reporting errors ONLY if zero arms match!
		var firstFailDiags []tsfgHirDiagnostic
		triedAny := false
		hasTopArm := false
		for _, p := range expParts {
			if p == "unknown" || c.isEmptyOrTopObject(p) {
				hasTopArm = true
			}
			if p == "null" || p == "undefined" || tsfgScalarTypes[p] || p == "string" {
				continue
			}
			matched := false
			for _, wrap := range tsfgSingleArgContainers {
				if _, ok1 := parseGenericTypeArg(p, wrap); ok1 {
					if _, ok2 := parseGenericTypeArg(actual, wrap); ok2 {
						matched = true
						break
					}
				}
			}
			if !matched {
				if _, ok1 := extractPromiseElem(p); ok1 {
					if _, ok2 := extractPromiseElem(actual); ok2 {
						matched = true
					}
				}
			}
			if !matched {
				if _, ok1 := extractIndexableElem(p); ok1 {
					if _, _, isTup2 := parseTupleOrEmpty(actual); isTup2 || len(extractIndexableElems(actual)) > 0 {
						matched = true
					}
				}
			}
			if !matched {
				if _, _, isTup1 := parseTupleOrEmpty(p); isTup1 {
					if _, _, isTup2 := parseTupleOrEmpty(actual); isTup2 || len(extractIndexableElems(actual)) > 0 {
						matched = true
					}
				}
			}
			if !matched {
				for _, twoWrap := range tsfgTwoArgContainers {
					if _, _, ok1 := parseTwoGenericTypeArgs(p, twoWrap); ok1 {
						if _, _, ok2 := parseTwoGenericTypeArgs(actual, twoWrap); ok2 {
							matched = true
							break
						}
						if twoWrap == "ReadonlyMap" {
							if _, _, ok2 := parseTwoGenericTypeArgs(actual, "Map"); ok2 {
								matched = true
								break
							}
						}
					}
				}
			}
			if !matched {
				if p == "Function" && (actual == "Function" || c.isCallableTypeString(actual)) {
					matched = true
				} else if _, _, ok1 := parseFnSigType(p); ok1 {
					if c.isCallableTypeString(actual) {
						matched = true
					}
				}
			}
			// Match struct_lit / class / interface / value / component & builtin containers inside unions using full structural shape
			// (including field<->getter/setter cross-matching and rejecting arms with missing required members!).
			if !matched {
				if pTD := c.typeByID[p]; pTD != nil {
					if aTD := c.typeByID[actual]; aTD != nil {
						if c.typeStructurallyHasShape(aTD, pTD) {
							matched = true
						} else if c.typeHasShapeAllowingMethodTearoff(aTD, pTD) {
							matched = true
						}
					} else if _, _, okFn := parseFnSigType(actual); okFn && c.findMethod(pTD, "__call__", "call_sig") != nil {
						matched = true
					} else if c.builtinHasStructuralShape(actual, pTD) {
						matched = true
					}
				} else if aTD := c.typeByID[actual]; aTD != nil && isKnownBuiltinContainer(p) {
					if c.objectCanSatisfyBuiltin(aTD, p) {
						matched = true
					}
				}
			}
			if matched {
				triedAny = true
				hadErr, captured := c.runSpeculative(func() {
					c.checkScalarCompatDepth(p, actual, sf, node, depth+1)
				})
				if !hadErr {
					return
				}
				if firstFailDiags == nil {
					firstFailDiags = captured
				}
			}
		}
		if triedAny && len(firstFailDiags) > 0 {
			for _, d := range firstFailDiags {
				c.appendDiag(d)
			}
		} else if !triedAny && !hasTopArm && actual != "never" && actual != "null" && actual != "undefined" && !isSyntheticMtp(actual) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("type '%s' is not compatible with any member of union '%s'", actual, expected), sf, node)
		}
		return
	}
	// 3.5 Concrete string target/source mismatch (reject `C`/`i8`/`void`/container -> `string` and `string` -> nominal class/incompatible container)
	if isSyntheticMtp(expected) {
		if actual != expected && actual != "never" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible type '%s' for generic type parameter '%s'", actual, expected), sf, node)
		}
		return
	}
	if isSyntheticMtp(actual) {
		if expected != actual && expected != "unknown" && !c.isEmptyOrTopObject(expected) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible generic type parameter '%s' for '%s'", actual, expected), sf, node)
		}
		return
	}
	if expected == "Function" {
		if actual != "Function" && actual != "never" && !c.isCallableTypeString(actual) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert non-callable type '%s' to 'Function'", actual), sf, node)
		}
		return
	}
	if actual == "Function" {
		if expected != "Function" && expected != "unknown" && !c.isEmptyOrTopObject(expected) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert untyped 'Function' to '%s'", expected), sf, node)
		}
		return
	}
	if expected == "string" {
		if actual != "never" && actual != "null" && actual != "undefined" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert '%s' to 'string'", actual), sf, node)
		}
		return
	}
	if actual == "string" && !c.isEmptyOrTopObject(expected) {
		if td1 := c.typeByID[expected]; td1 != nil {
			if td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component" || !c.builtinHasStructuralShape("string", td1) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot convert 'string' to '%s'", td1.Name), sf, node)
				return
			}
		} else if isKnownBuiltinContainer(expected) || func() bool { _, _, ok := parseFnSigType(expected); return ok }() {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert 'string' to '%s'", expected), sf, node)
			return
		}
	}
	// 4. Single-arg generic containers (`Array<T>`, `ReadonlyArray<T>`, `ReadSpan<T>`, `Span<T>`, `Set<T>`, `Handle<T>`, `Promise<T>`, `PromiseLike<T>`, GPU buffers)
	for _, wrap := range tsfgSingleArgContainers {
		if e1, ok1 := parseGenericTypeArg(expected, wrap); ok1 {
			if e2, ok2 := parseGenericTypeArg(actual, wrap); ok2 {
				if wrap == "Array" || wrap == "Span" || wrap == "StorageBuffer" || wrap == "Set" {
					c.checkMutableSlotInvariant(e1, e2, sf, node, depth)
				} else {
					c.checkScalarCompatDepth(e1, e2, sf, node, depth+1)
				}
				return
			}
		}
	}
	// 4a. Cross-container Promise<T> <-> PromiseLike<U>, Set<T> -> ReadonlySet<T> (never reverse!)
	if e1, ok1 := parseGenericTypeArg(expected, "Set"); ok1 {
		if _, ok2 := parseGenericTypeArg(actual, "ReadonlySet"); ok2 {
			c.addError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only set '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
		_ = e1
	}
	if e1, ok1 := parseGenericTypeArg(expected, "ReadonlySet"); ok1 {
		if e2, ok2 := parseGenericTypeArg(actual, "Set"); ok2 {
			c.checkScalarCompatDepth(e1, e2, sf, node, depth+1)
			return
		}
	}
	if e1, ok1 := extractPromiseElem(expected); ok1 {
		if e2, ok2 := extractPromiseElem(actual); ok2 {
			c.checkScalarCompatDepth(e1, e2, sf, node, depth+1)
			return
		}
	}
	// 4b. Cross-container indexable compatibility (`Array<i8>` -> `ReadonlyArray<i8>`/`Span<f32>`/`ReadSpan<f32>`/`StorageBuffer<f32>`, `Span<i8>` -> `ReadSpan<f32>`, `[i8, i8]` -> `ReadSpan<f32>`)
	// Enforce read-only capability direction: ReadonlyArray / ReadSpan / StorageReadBuffer CANNOT escalate to mutable Span / StorageBuffer / Array!
	if e1, ok1 := extractIndexableElem(expected); ok1 {
		_, isMutArr := parseGenericTypeArg(expected, "Array")
		_, isMutSpan := parseGenericTypeArg(expected, "Span")
		_, isMutSB := parseGenericTypeArg(expected, "StorageBuffer")
		isMutTarget := isMutArr || isMutSpan || isMutSB
		if isMutTarget && isReadOnlyIndexableType(actual) {
			c.addError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only view '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
		if e2s := extractIndexableElems(actual); len(e2s) > 0 {
			for _, e2 := range e2s {
				if isMutTarget {
					c.checkMutableSlotInvariant(e1, e2, sf, node, depth)
				} else {
					c.checkScalarCompatDepth(e1, e2, sf, node, depth+1)
				}
			}
			return
		}
	}
	// 4c. Structural object/class/interface assigned to builtin container (`{ readonly value: i8 }` -> `UniformBuffer<f32>`, `Handle<T>`, `Promise<T>`, `StringView`, `Map`, `Set`, indexable `.length`)
	if td2 := c.typeByID[actual]; td2 != nil && isKnownBuiltinContainer(expected) {
		c.checkObjectAgainstBuiltin(expected, td2, sf, node, depth)
		return
	}
	// 5. Two-arg generic containers (`Map<K,V>`, `ReadonlyMap<K,V>`, `Record<K,V>`)
	if _, _, ok1 := parseTwoGenericTypeArgs(expected, "Map"); ok1 {
		if _, _, ok2 := parseTwoGenericTypeArgs(actual, "ReadonlyMap"); ok2 {
			c.addError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only map '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
	}
	if k1, v1, ok1 := parseTwoGenericTypeArgs(expected, "ReadonlyMap"); ok1 {
		if k2, v2, ok2 := parseTwoGenericTypeArgs(actual, "ReadonlyMap"); ok2 {
			c.checkScalarCompatDepth(k1, k2, sf, node, depth+1)
			c.checkScalarCompatDepth(v1, v2, sf, node, depth+1)
			return
		}
		if k2, v2, ok2 := parseTwoGenericTypeArgs(actual, "Map"); ok2 {
			c.checkScalarCompatDepth(k1, k2, sf, node, depth+1)
			c.checkScalarCompatDepth(v1, v2, sf, node, depth+1)
			return
		}
	}
	for _, twoWrap := range []string{"Map", "Record"} {
		if k1, v1, ok1 := parseTwoGenericTypeArgs(expected, twoWrap); ok1 {
			if k2, v2, ok2 := parseTwoGenericTypeArgs(actual, twoWrap); ok2 {
				c.checkMutableSlotInvariant(k1, k2, sf, node, depth)
				c.checkMutableSlotInvariant(v1, v2, sf, node, depth)
				return
			}
		}
	}
	// 5b. Symbolic generic class/interface signatures with synthetic method type parameters (`sym:...:VBox<i8,__tsfg_mtp_0>`)
	base1, args1, ok1 := parseSymbolicGenericArgs(expected)
	base2, args2, ok2 := parseSymbolicGenericArgs(actual)
	if ok1 || ok2 {
		if ok1 && ok2 {
			if base1 == base2 && len(args1) == len(args2) {
				d := c.symbolicDeclByBase[base1]
				for i := range args1 {
					if c.symbolicDeclParamRequiresInvariance(d, i) {
						c.checkMutableSlotInvariant(args1[i], args2[i], sf, node, depth)
					} else {
						c.checkScalarCompatDepth(args1[i], args2[i], sf, node, depth+1)
					}
				}
				return
			}
			d1 := c.symbolicDeclByBase[base1]
			d2 := c.symbolicDeclByBase[base2]
			if mappedArgs, ok := c.mapSymbolicSubclassArgsToBase(d2, args2, d1, 0); ok {
				for i := 0; i < len(args1) && i < len(mappedArgs); i++ {
					if c.symbolicDeclParamRequiresInvariance(d1, i) {
						c.checkMutableSlotInvariant(args1[i], mappedArgs[i], sf, node, depth)
					} else {
						c.checkScalarCompatDepth(args1[i], mappedArgs[i], sf, node, depth+1)
					}
				}
				return
			}
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible generic type '%s' for '%s'", actual, expected), sf, node)
			return
		}
		if ok1 && !ok2 {
			if actual == "never" {
				return
			}
			if d1 := c.symbolicDeclByBase[base1]; d1 != nil && c.classDeclByTypeID[actual] == d1 {
				if actArgs := c.concreteTypeArgsInDeclOrder(actual, d1); len(actArgs) == len(args1) {
					for i := range args1 {
						if c.symbolicDeclParamRequiresInvariance(d1, i) {
							c.checkMutableSlotInvariant(args1[i], actArgs[i], sf, node, depth)
						} else {
							c.checkScalarCompatDepth(args1[i], actArgs[i], sf, node, depth+1)
						}
					}
					return
				}
			}
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible type '%s' for generic type '%s'", actual, expected), sf, node)
			return
		}
		// !ok1 && ok2
		if expected == "unknown" || c.isEmptyOrTopObject(expected) {
			return
		}
		if d2 := c.symbolicDeclByBase[base2]; d2 != nil && c.classDeclByTypeID[expected] == d2 {
			if expArgs := c.concreteTypeArgsInDeclOrder(expected, d2); len(expArgs) == len(args2) {
				for i := range expArgs {
					if c.symbolicDeclParamRequiresInvariance(d2, i) {
						c.checkMutableSlotInvariant(expArgs[i], args2[i], sf, node, depth)
					} else {
						c.checkScalarCompatDepth(expArgs[i], args2[i], sf, node, depth+1)
					}
				}
				return
			}
		}
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("incompatible generic type '%s' for '%s'", actual, expected), sf, node)
		return
	}
	// 6. Tuples `[A, B]`, empty `[]`, and readonly tuples `ro:[A, B]` / `ro:[]`
	if t1, expRO, isTup1 := parseTupleOrEmpty(expected); isTup1 {
		if t2, actRO, isTup2 := parseTupleOrEmpty(actual); isTup2 && len(t1) == len(t2) {
			if !expRO && actRO {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot assign readonly tuple '%s' to mutable tuple '%s'", actual, expected), sf, node)
				return
			}
			for i := range t1 {
				if expRO {
					c.checkScalarCompatDepth(t1[i], t2[i], sf, node, depth+1)
				} else {
					c.checkMutableSlotInvariant(t1[i], t2[i], sf, node, depth)
				}
			}
			return
		}
		if e2, ok2 := extractIndexableElem(actual); ok2 {
			if !expRO && isReadOnlyIndexableType(actual) {
				c.addError("r01-span-readonly", "r01-spans", "types",
					fmt.Sprintf("cannot assign read-only view '%s' to mutable tuple '%s'", actual, expected), sf, node)
				return
			}
			for _, e1 := range t1 {
				if expRO {
					c.checkScalarCompatDepth(e1, e2, sf, node, depth+1)
				} else {
					c.checkMutableSlotInvariant(e1, e2, sf, node, depth)
				}
			}
			return
		}
	}
	// 7. Function types `fn(P...)->R` (including callable interfaces & rejecting `void` -> value return laundering)
	if p1, r1, ok1 := parseFnSigType(expected); ok1 {
		var p2 []string
		var r2 string
		ok2 := false
		if ps, rt, ok := parseFnSigType(actual); ok {
			p2, r2, ok2 = ps, rt, true
		} else if td2 := c.typeByID[actual]; td2 != nil {
			c.ensureTypePopulated(td2)
			if cs := c.findMethod(td2, "__call__", "call_sig"); cs != nil {
				p2, r2, ok2 = cs.ParamTypes, cs.ReturnType, true
			}
		}
		if ok2 {
			c.checkFnSigCompat(p1, r1, p2, r2, expected, actual, sf, node, depth)
			return
		}
	}
	// 8 & 9. Structural/nominal object field & method compatibility (`{ a: f32 }` vs `{ a: i32 }`, interface vs class/struct_lit,
	// and monomorphized instances of the same generic class checking nested mutable fields, bivariant methods, and generic methods before phantom type args).
	if td1, ok1 := c.typeByID[expected]; ok1 {
		if tsfgScalarTypes[actual] {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("implicit boxing of fixed-width scalar '%s' into object/interface type '%s' is forbidden", actual, td1.Name), sf, node)
			return
		}
		if actual == "void" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert 'void' to object/interface type '%s'", td1.Name), sf, node)
			return
		}
		if td2, ok2 := c.typeByID[actual]; ok2 {
			hadObjErr, capturedObj := c.runSpeculative(func() {
				c.ensureTypePopulated(td1)
				c.ensureTypePopulated(td2)
				if (td1.Kind == "value" || td1.Kind == "component") && td1.ID != td2.ID {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot convert '%s' to nominal %s type '%s'", td2.Name, td1.Kind, td1.Name), sf, node)
					return
				}
				if td1.Kind == "class" && td2.Kind == "class" && td1.ID != td2.ID && c.isSubclassOf(td1, td2) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot assign superclass '%s' to subclass '%s'", td2.Name, td1.Name), sf, node)
					return
				}
				if c.readonlyViewBase[td2.ID] != "" && !strings.HasPrefix(td1.ID, "ro:") && c.readonlyViewBase[td1.ID] == "" && (c.typeHasMutableSurfaceOrMethods(td1) || (strings.HasPrefix(td2.ID, "ro:deep:") && c.typeHasDeepMutableSurface(td1.ID, 0, map[string]bool{})) || c.hasPolymorphicMutableRisk(td2, td1)) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot strip Readonly<> protection from '%s' into '%s'", td2.Name, td1.Name), sf, node)
					return
				}
				if c.stripsReadonlyGuardedMembers(td2, td1) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot strip Readonly<> member protection from '%s' into '%s'", td2.Name, td1.Name), sf, node)
					return
				}
			for _, f1 := range td1.Fields {
				f2Type, f2Idx := c.resolveMemberField(td2.ID, f1.Name)
				hasGetter := c.findMethod(td2, f1.Name, "getter") != nil
				hasF2 := f2Idx >= 0 || hasGetter || c.structLitOpenVal[td2.ID] != ""
				fieldNode := c.objectLitPropNode(node, f1.Name, 0)
				if hasF2 && f2Type != "" {
					if !f1.Readonly {
						if f2Idx >= 0 {
							if td2.Fields[f2Idx].Readonly {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("readonly field '%s.%s' cannot satisfy mutable property '%s.%s'", td2.Name, f1.Name, td1.Name, f1.Name), sf, node)
							} else {
								c.checkMutableSlotInvariant(f1.Type, f2Type, sf, fieldNode, depth)
							}
						} else if hasGetter && c.findMethod(td2, f1.Name, "setter") == nil {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("getter-only property '%s.%s' without a setter cannot satisfy mutable property '%s.%s'", td2.Name, f1.Name, td1.Name, f1.Name), sf, node)
						} else if f2Type != "unknown" {
							c.checkScalarCompatDepth(f1.Type, f2Type, sf, fieldNode, depth+1)
						}
					} else if f2Type != "unknown" {
						c.checkScalarCompatDepth(f1.Type, f2Type, sf, fieldNode, depth+1)
					}
				} else if !hasF2 {
					if m2 := c.findMethod(td2, f1.Name, "method"); m2 != nil {
						c.addError("r01-unsupported-method-tearoff", "r01-expressions", "types",
							fmt.Sprintf("instance method '%s.%s' cannot satisfy function-typed property '%s.%s' without losing 'this'; declare an arrow-function property instead", td2.Name, m2.Name, td1.Name, f1.Name), sf, node)
						continue
					}
					if !f1.Optional {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("type '%s' is missing required field '%s' of '%s'", td2.Name, f1.Name, td1.Name), sf, node)
					} else if !c.isClosedFreshObjectNodeForMember(node, f1.Name, 0) && !c.isTypeSealedWithoutMember(td2, f1.Name) && removeNullishUnion(f1.Type) != "unknown" {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("cannot implicitly assign open/erased type '%s' missing optional field '%s' into '%s' (hidden runtime properties could reinterpret '%s')", td2.Name, f1.Name, td1.Name, f1.Type), sf, node)
					}
				}
				if !f1.Readonly {
					if setter := c.findMethod(td2, f1.Name, "setter"); setter != nil {
						sParam := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							sParam = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							sParam = setter.ParamTypes[0]
						}
						if sParam != "" && sParam != "unknown" {
							if c.isUnsafeScalarDowncast(sParam, f1.Type, depth+1) {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("setter '%s' of '%s' expects '%s' and cannot accept '%s'", f1.Name, td2.Name, sParam, f1.Type), sf, node)
							} else {
								c.checkScalarCompatDepth(sParam, f1.Type, sf, node, depth+1)
							}
						}
					}
				}
			}
			for _, m1 := range td1.Methods {
				if m1.Kind == "static_method" || m1.Kind == "static_getter" || m1.Kind == "static_setter" {
					continue
				}
				m2 := c.findMethod(td2, m1.Name, m1.Kind)
				if m2 == nil {
					// Interface/class getter or setter satisfied by a concrete data field on td2!
					if m1.Kind == "getter" {
						r1 := m1.ReturnType
						if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
							r1 = c.ensureFunctionReturnType(fn1)
						}
						f2Type, f2Idx := c.resolveMemberField(td2.ID, m1.Name)
						if f2Idx >= 0 || c.structLitOpenVal[td2.ID] != "" {
							if r1 != "" && f2Type != "" && f2Type != "unknown" {
								c.checkScalarCompatDepth(r1, f2Type, sf, node, depth+1)
							}
						} else {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("type '%s' is missing required getter/field '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
						}
					} else if m1.Kind == "setter" {
						p1 := ""
						if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
							p1 = fn1.Params[1].Type
						} else if len(m1.ParamTypes) > 0 {
							p1 = m1.ParamTypes[0]
						}
						f2Type, f2Idx := c.resolveMemberField(td2.ID, m1.Name)
						if f2Idx >= 0 && !td2.Fields[f2Idx].Readonly {
							if p1 != "" && f2Type != "" && f2Type != "unknown" {
								if c.isUnsafeScalarDowncast(f2Type, p1, depth+1) {
									c.addError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("field '%s' of '%s' has type '%s' and cannot accept setter parameter '%s'", m1.Name, td2.Name, f2Type, p1), sf, node)
								} else {
									c.checkScalarCompatDepth(f2Type, p1, sf, node, depth+1)
								}
							}
						} else {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("type '%s' is missing required mutable setter/field '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
						}
					} else if m1.Kind == "method" {
						// Method satisfied by a function-typed property or closure-returning getter on td2 (`{ f: (x: i8) => ... }` or `get f(): (x: i8) => ...`)
						if found, f2Type, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(td2, m1.Name); found {
							if !m1.Optional && hasNullish {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("optional/nullable property '%s.%s' cannot satisfy required method '%s.%s'", td2.Name, m1.Name, td1.Name, m1.Name), sf, node)
								continue
							}
							if hasUnknown {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("property '%s.%s' of type '%s' cannot satisfy method '%s.%s'", td2.Name, m1.Name, f2Type, td1.Name, m1.Name), sf, node)
								continue
							}
							p1, r1 := c.resolveMethodSlotSig(m1)
							for _, arm := range arms {
								c.checkMethodSlotSigCompat(p1, r1, arm.params, arm.ret, td1.Name+"."+m1.Name, td2.Name+"."+m1.Name, sf, node, depth)
							}
							if hasNonCallable {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("property '%s.%s' type '%s' contains a non-callable arm and cannot satisfy method '%s.%s'", td2.Name, m1.Name, f2Type, td1.Name, m1.Name), sf, node)
							}
							continue
						}
						if !m1.Optional && !c.hasDeclMember(td2, m1.Name) {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("type '%s' is missing required method '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
						} else if m1.Optional && !c.isClosedFreshObjectNodeForMember(node, m1.Name, 0) && !c.isTypeSealedWithoutMember(td2, m1.Name) && !c.hasDeclMember(td2, m1.Name) {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("cannot implicitly assign open/erased type '%s' missing optional method '%s' into '%s'", td2.Name, m1.Name, td1.Name), sf, node)
						}
					} else if m1.Kind == "call_sig" {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("type '%s' is missing call signature required by '%s'", td2.Name, td1.Name), sf, node)
					}
					continue
				}
				if m1.Kind == "method" && !m1.Optional && m2.Optional {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("optional method '%s.%s' cannot satisfy required method '%s.%s'", td2.Name, m2.Name, td1.Name, m1.Name), sf, node)
				}
				var p1, p2 []string
				var r1, r2 string
				if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
					for i := 1; i < len(fn1.Params); i++ {
						p1 = append(p1, fn1.Params[i].Type)
					}
					r1 = c.ensureFunctionReturnType(fn1)
				} else {
					p1 = m1.ParamTypes
					r1 = m1.ReturnType
				}
				if fn2 := c.fnByID[m2.FunctionID]; fn2 != nil {
					for i := 1; i < len(fn2.Params); i++ {
						p2 = append(p2, fn2.Params[i].Type)
					}
					r2 = c.ensureFunctionReturnType(fn2)
				} else {
					p2 = m2.ParamTypes
					r2 = m2.ReturnType
				}
				c.checkMethodSlotSigCompat(p1, r1, p2, r2, td1.Name+"."+m1.Name, td2.Name+"."+m2.Name, sf, node, depth)
			}
				// Check generic instance methods declared on `td1`/`td2` AST (catches contravariant class type params in generic methods like `Sink<T>.eat<U>(x: T, y: U)`!)
				c.checkGenericClassMethodsCompat(td1, td2, sf, node, depth)
			})
			for _, d := range capturedObj {
				c.appendDiag(d)
			}
			// Phantom type parameters on monomorphized instances of the same generic class (`Marker<f32>` vs `Marker<i32>`):
			// only enforce nominal parameter compatibility when `k` is genuinely unused in fields/methods/extends
			// so contravariant generic classes (`Consumer<T> { accept(x: T): void }`) keep exact member-checked variance!
			if !hadObjErr {
				if d1 := c.classDeclByTypeID[expected]; d1 != nil && d1 == c.classDeclByTypeID[actual] {
					if s1, ok1 := c.classTypeSubst[expected]; ok1 {
						if s2, ok2 := c.classTypeSubst[actual]; ok2 {
							for k, v1 := range s1 {
								if v2, exists := s2[k]; exists && !c.genericClassTypeParamMentioned(d1, k) {
									c.checkScalarCompatDepth(v1, v2, sf, node, depth+1)
								}
							}
						}
					}
				}
			}
		} else if p2, r2, okFn := parseFnSigType(actual); okFn {
			c.ensureTypePopulated(td1)
			if cs1 := c.findMethod(td1, "__call__", "call_sig"); cs1 != nil {
				c.checkFnSigCompat(cs1.ParamTypes, cs1.ReturnType, p2, r2, td1.Name, actual, sf, node, depth)
			} else if !c.isEmptyOrTopObject(expected) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot convert function type '%s' to '%s'", actual, td1.Name), sf, node)
			}
		} else {
			c.ensureTypePopulated(td1)
			if isKnownBuiltinContainer(actual) {
				if td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component" {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot convert '%s' to '%s'", actual, td1.Name), sf, node)
					return
				}
				if _, _, isRec := parseTwoGenericTypeArgs(actual, "Record"); !isRec && !c.builtinHasStructuralShape(actual, td1) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("builtin container '%s' does not satisfy required members of '%s'", actual, td1.Name), sf, node)
					return
				}
			}
			for _, f1 := range td1.Fields {
				if _, v2, isRec := parseTwoGenericTypeArgs(actual, "Record"); isRec {
					if !f1.Readonly {
						c.checkMutableSlotInvariant(f1.Type, v2, sf, node, depth)
					} else {
						c.checkScalarCompatDepth(f1.Type, v2, sf, node, depth+1)
					}
					continue
				}
				if f2Type, ro, ok := resolveBuiltinField(actual, f1.Name); ok && f2Type != "" {
					if ro && !f1.Readonly {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("cannot assign read-only builtin property '%s.%s' to mutable property '%s.%s'", actual, f1.Name, td1.Name, f1.Name), sf, node)
					} else if !f1.Readonly && !ro {
						c.checkMutableSlotInvariant(f1.Type, f2Type, sf, node, depth)
					} else if f2Type != "unknown" {
						c.checkScalarCompatDepth(f1.Type, f2Type, sf, node, depth+1)
					}
				}
			}
			for _, m1 := range td1.Methods {
				switch m1.Kind {
				case "static_method", "static_getter", "static_setter":
					continue
				case "getter":
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.ensureFunctionReturnType(fn1)
					}
					if f2Type, _, ok := resolveBuiltinField(actual, m1.Name); ok && r1 != "" && f2Type != "" {
						c.checkScalarCompatDepth(r1, f2Type, sf, node, depth+1)
					}
				case "setter":
					p1 := ""
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
						p1 = fn1.Params[1].Type
					} else if len(m1.ParamTypes) > 0 {
						p1 = m1.ParamTypes[0]
					}
					if f2Type, ro, ok := resolveBuiltinField(actual, m1.Name); ok && p1 != "" && f2Type != "" {
						if ro {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("read-only builtin property '%s.%s' cannot satisfy setter '%s.%s'", actual, m1.Name, td1.Name, m1.Name), sf, node)
						} else if c.isUnsafeScalarDowncast(f2Type, p1, depth+1) {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("builtin field '%s' of '%s' has type '%s' and cannot accept setter parameter '%s'", m1.Name, actual, f2Type, p1), sf, node)
						} else {
							c.checkScalarCompatDepth(f2Type, p1, sf, node, depth+1)
						}
					}
				case "method":
					var p1 []string
					var r1 string
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						for i := 1; i < len(fn1.Params); i++ {
							p1 = append(p1, fn1.Params[i].Type)
						}
						r1 = c.ensureFunctionReturnType(fn1)
					} else {
						p1 = m1.ParamTypes
						r1 = m1.ReturnType
					}
					p2, r2, ok := resolveBuiltinMethodForTarget(actual, m1.Name, p1, r1)
					if !ok {
						continue
					}
					c.checkFnSigCompat(p1, r1, p2, r2, td1.Name+"."+m1.Name, actual+"."+m1.Name, sf, node, depth)
					// Dense Array<T> / ReadonlyArray<T> HOF callbacks (`map`, `filter`, `find`, `every`, `some`, `forEach`, `reduce`)
					// dispatch unboxed `T` directly and cannot accept erased `unknown` callback element parameters.
					if arrElem, _, isArr := parseArrayLikeElem(actual); isArr && len(p1) > 0 {
						if cbP, _, isCb := parseFnSigType(p1[0]); isCb {
							if (m1.Name == "map" || m1.Name == "filter" || m1.Name == "find" || m1.Name == "every" || m1.Name == "some" || m1.Name == "forEach") && len(cbP) > 0 {
								c.checkMutableSlotInvariant(cbP[0], arrElem, sf, node, depth)
							} else if m1.Name == "reduce" && len(cbP) > 1 {
								c.checkMutableSlotInvariant(cbP[1], arrElem, sf, node, depth)
							}
						}
					}
				}
			}
		}
	}
}

func (c *hirCompiler) checkMutableSlotInvariant(expElem, actElem string, sf *ast.SourceFile, node *ast.Node, depth int) {
	if depth > 64 {
		return
	}
	if sf != nil && c.diagBufferFullForFile(sf.FileName()) {
		return
	}
	if depth == 0 {
		c.compatInvOk = map[string]bool{}
	} else if c.compatInvOk != nil && (c.compatInvOk[expElem+"\x00"+actElem] || c.compatInvOk[actElem+"\x00"+expElem]) {
		return
	}
	prevFallback := c.compatFallbackNode
	if node != nil && (sf == nil || ast.GetSourceFileOfNode(node) == sf) {
		c.compatFallbackNode = node
	}
	defer func() { c.compatFallbackNode = prevFallback }()
	prevDiagCount := c.diagCount()
	c.checkScalarCompatDepth(expElem, actElem, sf, node, depth+1)
	if c.diagCount() > prevDiagCount {
		return
	}
	if expElem == actElem || expElem == "" || actElem == "" {
		return
	}
	if expElem == "unknown" || actElem == "unknown" ||
		c.isEmptyOrTopObject(expElem) != c.isEmptyOrTopObject(actElem) ||
		c.isUnsafeScalarDowncast(actElem, expElem, depth+1) ||
		c.isUnsafeScalarDowncast(expElem, actElem, depth+1) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be covariantly aliased as '%s'", actElem, expElem), sf, node)
		return
	}
	// Nominal classes/values/components inside mutable containers/fields are strictly invariant:
	// `Sub[]` cannot alias as `Base[]` and `{ s: Sub }` cannot alias as `{ s: Base }`!
	if td1 := c.typeByID[expElem]; td1 != nil && (td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component") {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be aliased as '%s'", actElem, td1.Name), sf, node)
		return
	}
	if td2 := c.typeByID[actElem]; td2 != nil && (td2.Kind == "class" || td2.Kind == "value" || td2.Kind == "component") {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be aliased as '%s'", td2.Name, expElem), sf, node)
		return
	}
	if len(splitUnionTopLevel(expElem)) != len(splitUnionTopLevel(actElem)) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be covariantly aliased as union '%s'", actElem, expElem), sf, node)
		return
	}
	c.checkScalarCompatDepth(actElem, expElem, sf, node, depth+1)
	if c.diagCount() > prevDiagCount {
		return
	}
	if td1, td2 := c.typeByID[expElem], c.typeByID[actElem]; td1 != nil && td2 != nil {
		c.ensureTypePopulated(td1)
		c.ensureTypePopulated(td2)
		for _, f1 := range td1.Fields {
			if f2Idx := findFieldIndex(td2, f1.Name); f2Idx >= 0 {
				if f1.Readonly != td2.Fields[f2Idx].Readonly {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' field '%s' mutability does not match '%s'", td2.Name, f1.Name, td1.Name), sf, node)
					return
				}
			} else if c.findMethod(td2, f1.Name, "getter") != nil {
				td2Readonly := c.findMethod(td2, f1.Name, "setter") == nil
				if f1.Readonly != td2Readonly {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' getter '%s' mutability does not match '%s'", td2.Name, f1.Name, td1.Name), sf, node)
					return
				}
			}
		}
		for _, f2 := range td2.Fields {
			if findFieldIndex(td1, f2.Name) < 0 && c.findMethod(td1, f2.Name, "getter") != nil {
				td1Readonly := c.findMethod(td1, f2.Name, "setter") == nil
				if f2.Readonly != td1Readonly {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' field '%s' mutability does not match getter on '%s'", td2.Name, f2.Name, td1.Name), sf, node)
					return
				}
			}
		}
	}
	if c.diagCount() == prevDiagCount {
		if c.compatInvOk == nil {
			c.compatInvOk = map[string]bool{}
		}
		c.compatInvOk[expElem+"\x00"+actElem] = true
	}
}

func parseSymbolicGenericArgs(t string) (string, []string, bool) {
	if !strings.HasPrefix(t, "sym:") || !strings.HasSuffix(t, ">") {
		return "", nil, false
	}
	lt := strings.IndexByte(t, '<')
	if lt <= 4 {
		return "", nil, false
	}
	return t[:lt], lspSplitTopLevel(t[lt+1:len(t)-1], ','), true
}

type hirGenericMethodSig struct {
	name       string
	typeParams []*ast.Node
	params     []*ast.Node
	retNode    *ast.Node
	body       *ast.Node
	sf         *ast.SourceFile
	ownerID    string
	classSubst map[string]string
}

func (c *hirCompiler) collectGenericMethodsOfType(td *tsfgHirTypeDecl) []hirGenericMethodSig {
	if td == nil {
		return nil
	}
	var out []hirGenericMethodSig
	seenName := map[string]bool{}
	visited := map[string]bool{}
	var walk func(cur *tsfgHirTypeDecl)
	walk = func(cur *tsfgHirTypeDecl) {
		if cur == nil || visited[cur.ID] {
			return
		}
		visited[cur.ID] = true
		if decl := c.classDeclByTypeID[cur.ID]; decl != nil {
			declSF := ast.GetSourceFileOfNode(decl)
			var members []*ast.Node
			switch decl.Kind {
			case ast.KindClassDeclaration:
				if cd := decl.AsClassDeclaration(); cd.Members != nil {
					members = cd.Members.Nodes
				}
			case ast.KindInterfaceDeclaration:
				if id := decl.AsInterfaceDeclaration(); id.Members != nil {
					members = id.Members.Nodes
				}
			}
			subst := c.classTypeSubst[cur.ID]
			for _, m := range members {
				if hasStaticModifier(m) || m.Name() == nil {
					continue
				}
				var tps *ast.NodeList
				var params *ast.NodeList
				var retNode *ast.Node
				var body *ast.Node
				switch m.Kind {
				case ast.KindMethodDeclaration:
					md := m.AsMethodDeclaration()
					tps = md.TypeParameters
					params = md.Parameters
					retNode = md.Type
					body = md.Body
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					tps = ms.TypeParameters
					params = ms.Parameters
					retNode = ms.Type
				default:
					continue
				}
				if tps == nil || len(tps.Nodes) == 0 {
					continue
				}
				mname, ok := safePropNameText(m.Name())
				if !ok || seenName[mname] {
					continue
				}
				seenName[mname] = true
				pNodes := runtimeParamNodes(params)
				out = append(out, hirGenericMethodSig{
					name:       mname,
					typeParams: tps.Nodes,
					params:     pNodes,
					retNode:    retNode,
					body:       body,
					sf:         declSF,
					ownerID:    cur.ID,
					classSubst: subst,
				})
			}
		}
		if cur.BaseClass != "" {
			walk(c.typeByID[cur.BaseClass])
		}
		for _, imp := range cur.Implements {
			walk(c.typeByID[imp])
		}
	}
	walk(td)
	return out
}

func (c *hirCompiler) resolveGenericMethodPairSigs(gm1, gm2 hirGenericMethodSig, depth int) ([]string, string, []string, string) {
	s1 := map[string]string{}
	for k, v := range gm1.classSubst {
		s1[k] = v
	}
	for i, tp := range gm1.typeParams {
		if tp.Name() != nil {
			s1[tp.Name().Text()] = "__tsfg_mtp_" + strconv.Itoa(i)
		}
	}
	s2 := map[string]string{}
	for k, v := range gm2.classSubst {
		s2[k] = v
	}
	for i, tp := range gm2.typeParams {
		if tp.Name() != nil {
			s2[tp.Name().Text()] = "__tsfg_mtp_" + strconv.Itoa(i)
		}
	}
	resolveParams := func(nodes []*ast.Node, sub map[string]string) []string {
		out := make([]string, len(nodes))
		for i, p := range nodes {
			pd := p.AsParameterDeclaration()
			pt := "unknown"
			if pd.Type != nil {
				pt = c.resolveTypeNode(pd.Type, sub, depth+1)
			}
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = addUndefinedUnion(pt)
			}
			out[i] = pt
		}
		return out
	}
	inferBodyRet := func(gm hirGenericMethodSig, pTypes []string, sub map[string]string) string {
		if gm.body == nil || gm.sf == nil {
			return ""
		}
		tempFB := &hirFnBuild{
			file:       gm.sf,
			ownerClass: gm.ownerID,
			typeSubst:  sub,
		}
		tempScope := newHirScope(nil, tempFB, true)
		if gm.ownerID != "" {
			tempScope.declare(nil, "this", gm.ownerID, false)
		}
		for i, p := range gm.params {
			pd := p.AsParameterDeclaration()
			if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && i < len(pTypes) {
				psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
				tempScope.declare(psym, pd.Name().Text(), pTypes[i], true)
			}
		}
		savedPreScan := c.inferringPreScan
		c.inferringPreScan = true
		c.synthInferDepth++
		var rt string
		c.runSpeculative(func() {
			rt = c.inferBodyReturnHirType(gm.body, tempScope)
		})
		c.synthInferDepth--
		c.inferringPreScan = savedPreScan
		if rt == "" || rt == "unknown" {
			return ""
		}
		return rt
	}
	p1 := resolveParams(gm1.params, s1)
	p2 := resolveParams(gm2.params, s2)
	r1, r2 := "", ""
	if gm1.retNode != nil {
		r1 = c.resolveTypeNode(gm1.retNode, s1, depth+1)
	} else {
		r1 = inferBodyRet(gm1, p1, s1)
	}
	if gm2.retNode != nil {
		r2 = c.resolveTypeNode(gm2.retNode, s2, depth+1)
	} else {
		r2 = inferBodyRet(gm2, p2, s2)
	}
	return p1, r1, p2, r2
}

func (c *hirCompiler) checkGenericClassMethodsCompat(td1, td2 *tsfgHirTypeDecl, sf *ast.SourceFile, node *ast.Node, depth int) {
	gms1 := c.collectGenericMethodsOfType(td1)
	if len(gms1) == 0 {
		return
	}
	gms2 := c.collectGenericMethodsOfType(td2)
	byName2 := map[string]hirGenericMethodSig{}
	for _, g := range gms2 {
		byName2[g.name] = g
	}
	for _, gm1 := range gms1 {
		gm2, ok := byName2[gm1.name]
		if !ok {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("type '%s' is missing required generic method '%s' of '%s'", td2.Name, gm1.name, td1.Name), sf, node)
			continue
		}
		p1, r1, p2, r2 := c.resolveGenericMethodPairSigs(gm1, gm2, depth)
		c.checkMethodSlotSigCompat(p1, r1, p2, r2, td1.Name+"."+gm1.name, td2.Name+"."+gm2.name, sf, node, depth)
	}
}

func (c *hirCompiler) checkMethodSlotSigCompat(p1 []string, r1 string, p2 []string, r2 string, expectedDesc, actualDesc string, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.checkFnSigCompat(p1, r1, p2, r2, expectedDesc, actualDesc, sf, node, depth)
	if len(p2) < len(p1) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("method '%s' declares %d parameter(s) and cannot match vtable/interface ABI '%s' expecting %d parameter(s)", actualDesc, len(p2), expectedDesc, len(p1)), sf, node)
	}
}

func (c *hirCompiler) checkFnSigCompat(p1 []string, r1 string, p2 []string, r2 string, expectedDesc, actualDesc string, sf *ast.SourceFile, node *ast.Node, depth int) {
	for i := 0; i < len(p1) && i < len(p2); i++ {
		if c.isUnsafeScalarDowncast(p2[i], p1[i], depth+1) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("parameter %d of '%s' expects '%s' which cannot accept '%s' from '%s'", i, actualDesc, p2[i], p1[i], expectedDesc), sf, node)
		} else {
			c.checkScalarCompatDepth(p2[i], p1[i], sf, node, depth+1)
		}
	}
	if len(p2) > len(p1) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'%s' expects %d parameters (including parameter %d of type '%s') and cannot match %d-parameter ABI '%s'; wrap in an arrow function", actualDesc, len(p2), len(p1), p2[len(p1)], len(p1), expectedDesc), sf, node)
	}
	if r1 != "" && r1 != "void" && r1 != "undefined" && r1 != "unknown" {
		if r2 == "void" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert void-returning '%s' to value-returning '%s'", actualDesc, expectedDesc), sf, node)
		} else if r2 != "" {
			c.checkScalarCompatDepth(r1, r2, sf, node, depth+1)
		}
	}
}

var tsfgSingleArgContainers = []string{
	"Array", "ReadonlyArray", "ReadSpan", "Span", "Set", "ReadonlySet",
	"StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike",
}

var tsfgTwoArgContainers = []string{
	"Map", "ReadonlyMap", "Record",
}

func parseArrayLikeElem(t string) (elem string, isReadonly bool, ok bool) {
	if el, okA := parseGenericTypeArg(t, "Array"); okA {
		return el, false, true
	}
	if el, okR := parseGenericTypeArg(t, "ReadonlyArray"); okR {
		return el, true, true
	}
	return "", false, false
}

func isKnownBuiltinContainer(t string) bool {
	if t == "string" || t == "StringView" {
		return true
	}
	for _, wrap := range tsfgSingleArgContainers {
		if _, ok := parseGenericTypeArg(t, wrap); ok {
			return true
		}
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "Map"); ok {
		return true
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "ReadonlyMap"); ok {
		return true
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "Record"); ok {
		return true
	}
	_, _, isTup := parseTupleOrEmpty(t)
	return isTup
}

func extractPromiseElem(t string) (string, bool) {
	if el, ok := parseGenericTypeArg(t, "Promise"); ok {
		return el, true
	}
	return parseGenericTypeArg(t, "PromiseLike")
}

func resolveBuiltinField(actualType, name string) (string, bool, bool) {
	switch actualType {
	case "string":
		if name == "length" {
			return "i32", true, true
		}
		return "", false, false
	case "StringView":
		if name == "byteLength" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, ok := parseGenericTypeArg(actualType, "Array"); ok {
		if name == "length" {
			return "u32", false, true
		}
		return "", false, false
	}
	for _, wrap := range []string{"ReadonlyArray", "ReadSpan", "Span", "StorageReadBuffer", "StorageBuffer"} {
		if _, ok := parseGenericTypeArg(actualType, wrap); ok {
			if name == "length" {
				return "u32", true, true
			}
			return "", false, false
		}
	}
	if elem, ok := parseGenericTypeArg(actualType, "UniformBuffer"); ok {
		if name == "value" {
			return elem, true, true
		}
		return "", false, false
	}
	if elem, ok := parseGenericTypeArg(actualType, "Handle"); ok {
		switch name {
		case "index", "generation":
			return "u32", true, true
		case "__tsfgHandleTarget":
			return elem, true, true
		}
		return "", false, false
	}
	if _, _, ok := parseTwoGenericTypeArgs(actualType, "Map"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, _, ok := parseTwoGenericTypeArgs(actualType, "ReadonlyMap"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, ok := parseGenericTypeArg(actualType, "Set"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, ok := parseGenericTypeArg(actualType, "ReadonlySet"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if elems, isRO, isTup := parseTupleOrEmpty(actualType); isTup {
		if name == "length" {
			return "u32", true, true
		}
		if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(elems) {
			return elems[idx], isRO, true
		}
	}
	return "", false, false
}

func resolveBuiltinMethod(actualType, name string) ([]string, string, bool) {
	switch actualType {
	case "string":
		switch name {
		case "charCodeAt":
			return []string{"i32"}, "i32", true
		case "repeat":
			return []string{"i32"}, "string", true
		case "substring":
			return []string{"i32"}, "string", true
		case "indexOf", "lastIndexOf":
			return []string{"string"}, "i32", true
		case "startsWith", "endsWith", "includes":
			return []string{"string"}, "bool", true
		case "slice", "trim", "toUpperCase", "toLowerCase", "concat":
			return nil, "string", true
		}
		return nil, "", false
	case "StringView":
		if name == "byteAt" {
			return []string{"u32"}, "u8", true
		}
		return nil, "", false
	}
	if elem, isRO, ok := parseArrayLikeElem(actualType); ok {
		switch name {
		case "push", "unshift":
			if isRO {
				return nil, "", false
			}
			return []string{elem}, "u32", true
		case "pop", "shift":
			if isRO {
				return nil, "", false
			}
			return nil, addUndefinedUnion(elem), true
		case "reverse":
			if isRO {
				return nil, "", false
			}
			return nil, "Array<" + elem + ">", true
		case "slice", "concat":
			return nil, "Array<" + elem + ">", true
		case "indexOf", "lastIndexOf":
			return []string{elem}, "i32", true
		case "includes":
			return []string{elem}, "bool", true
		case "filter":
			return []string{"fn(" + elem + ",i32)->bool"}, "Array<" + elem + ">", true
		case "find":
			return []string{"fn(" + elem + ",i32)->bool"}, addUndefinedUnion(elem), true
		case "every", "some":
			return []string{"fn(" + elem + ",i32)->bool"}, "bool", true
		case "forEach":
			return []string{"fn(" + elem + ",i32)->void"}, "void", true
		case "join":
			return nil, "string", true
		case "map", "reduce":
			return nil, "", true
		}
		return nil, "", false
	}
	if k, v, ok := parseTwoGenericTypeArgs(actualType, "Map"); ok {
		switch name {
		case "get":
			return []string{k}, addUndefinedUnion(v), true
		case "set":
			return []string{k, v}, actualType, true
		case "has", "delete":
			return []string{k}, "bool", true
		case "clear":
			return nil, "void", true
		}
		return nil, "", false
	}
	if k, v, ok := parseTwoGenericTypeArgs(actualType, "ReadonlyMap"); ok {
		switch name {
		case "get":
			return []string{k}, addUndefinedUnion(v), true
		case "has":
			return []string{k}, "bool", true
		}
		return nil, "", false
	}
	if elem, ok := parseGenericTypeArg(actualType, "Set"); ok {
		switch name {
		case "add":
			return []string{elem}, actualType, true
		case "has", "delete":
			return []string{elem}, "bool", true
		case "clear":
			return nil, "void", true
		}
		return nil, "", false
	}
	if elem, ok := parseGenericTypeArg(actualType, "ReadonlySet"); ok {
		if name == "has" {
			return []string{elem}, "bool", true
		}
		return nil, "", false
	}
	return nil, "", false
}

func resolveBuiltinMethodForTarget(actualType, name string, expParams []string, expRet string) ([]string, string, bool) {
	if elem, _, ok := parseArrayLikeElem(actualType); ok {
		switch name {
		case "map":
			cbRet := ""
			if len(expParams) > 0 {
				if _, r, okCb := parseFnSigType(expParams[0]); okCb {
					cbRet = r
				}
			}
			retT := ""
			if cbRet != "" {
				retT = "Array<" + cbRet + ">"
			}
			return []string{formatFnSigType([]string{elem, "i32"}, cbRet)}, retT, true
		case "reduce":
			accT := expRet
			if len(expParams) > 1 && expParams[1] != "" {
				accT = expParams[1]
			}
			if accT == "" {
				accT = elem
			}
			return []string{formatFnSigType([]string{accT, elem, "i32"}, accT), accT}, accT, true
		}
	}
	if actualType == "string" {
		switch name {
		case "slice":
			if len(expParams) >= 2 {
				return []string{"i32|undefined", "i32|undefined"}, "string", true
			}
			if len(expParams) == 1 {
				return []string{"i32|undefined"}, "string", true
			}
		case "substring":
			if len(expParams) >= 2 {
				return []string{"i32", "i32|undefined"}, "string", true
			}
		case "indexOf", "lastIndexOf":
			if len(expParams) >= 2 {
				return []string{"string", "i32|undefined"}, "i32", true
			}
		case "startsWith", "endsWith", "includes":
			if len(expParams) >= 2 {
				return []string{"string", "i32|undefined"}, "bool", true
			}
		}
	}
	return resolveBuiltinMethod(actualType, name)
}

func (c *hirCompiler) builtinHasStructuralShape(actualType string, expectedTD *tsfgHirTypeDecl) bool {
	if expectedTD == nil || !isKnownBuiltinContainer(actualType) {
		return false
	}
	c.ensureTypePopulated(expectedTD)
	for _, f := range expectedTD.Fields {
		if f.Optional {
			continue
		}
		if _, ro, ok := resolveBuiltinField(actualType, f.Name); !ok || (ro && !f.Readonly) {
			return false
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if _, _, ok := resolveBuiltinField(actualType, m.Name); !ok {
				return false
			}
		case "setter":
			if _, ro, ok := resolveBuiltinField(actualType, m.Name); !ok || ro {
				return false
			}
		case "method":
			if _, _, ok := resolveBuiltinMethod(actualType, m.Name); !ok {
				return false
			}
		}
	}
	return true
}

func extractScalarMembers(t string) []string {
	if tsfgScalarTypes[t] {
		return []string{t}
	}
	var out []string
	for _, p := range splitUnionTopLevel(t) {
		if tsfgScalarTypes[p] {
			out = append(out, p)
		}
	}
	return out
}

func scalarSliceSubset(sub, sup []string) bool {
	for _, s := range sub {
		if !slices.Contains(sup, s) {
			return false
		}
	}
	return true
}

func extractIndexableElem(t string) (string, bool) {
	for _, wrap := range []string{"Array", "ReadonlyArray", "Span", "ReadSpan", "StorageBuffer", "StorageReadBuffer"} {
		if el, ok := parseGenericTypeArg(t, wrap); ok {
			return el, true
		}
	}
	return "", false
}

func extractIndexableElems(t string) []string {
	if el, ok := extractIndexableElem(t); ok {
		return []string{el}
	}
	if elems := parseTupleTypes(t); len(elems) > 0 {
		return elems
	}
	return nil
}

func (c *hirCompiler) hasDeclMember(td *tsfgHirTypeDecl, name string) bool {
	if td == nil {
		return false
	}
	if findFieldIndex(td, name) >= 0 || c.findMethod(td, name, "method") != nil || c.findMethod(td, name, "getter") != nil {
		return true
	}
	visited := map[string]bool{}
	var walk func(cur *tsfgHirTypeDecl) bool
	walk = func(cur *tsfgHirTypeDecl) bool {
		if cur == nil || visited[cur.ID] {
			return false
		}
		visited[cur.ID] = true
		if decl := c.classDeclByTypeID[cur.ID]; decl != nil {
			var members []*ast.Node
			switch decl.Kind {
			case ast.KindClassDeclaration:
				if cd := decl.AsClassDeclaration(); cd.Members != nil {
					members = cd.Members.Nodes
				}
			case ast.KindInterfaceDeclaration:
				if id := decl.AsInterfaceDeclaration(); id.Members != nil {
					members = id.Members.Nodes
				}
			}
			for _, m := range members {
				if hasStaticModifier(m) || m.Name() == nil || m.Kind == ast.KindSetAccessor {
					continue
				}
				if mn, ok := safePropNameText(m.Name()); ok && mn == name {
					return true
				}
			}
		}
		if cur.BaseClass != "" && walk(c.typeByID[cur.BaseClass]) {
			return true
		}
		for _, imp := range cur.Implements {
			if walk(c.typeByID[imp]) {
				return true
			}
		}
		return false
	}
	return walk(td)
}

func (c *hirCompiler) objectCanSatisfyBuiltin(td *tsfgHirTypeDecl, builtinType string) bool {
	if td == nil {
		return false
	}
	if _, _, ok := parseTwoGenericTypeArgs(builtinType, "Record"); ok {
		return true
	}
	return false
}

func (c *hirCompiler) checkObjectAgainstBuiltin(builtinType string, td2 *tsfgHirTypeDecl, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.ensureTypePopulated(td2)
	if _, _, ok := parseTwoGenericTypeArgs(builtinType, "Record"); !ok {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert structural type '%s' to nominal builtin type '%s'", td2.Name, builtinType), sf, node)
		return
	}
	if _, v, ok := parseTwoGenericTypeArgs(builtinType, "Record"); ok {
		for _, f := range td2.Fields {
			if f.Readonly {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("readonly field '%s' of '%s' cannot be aliased into mutable '%s'", f.Name, td2.Name, builtinType), sf, node)
				continue
			}
			c.checkMutableSlotInvariant(v, f.Type, sf, node, depth)
		}
		if ov := c.structLitOpenVal[td2.ID]; ov != "" {
			c.checkMutableSlotInvariant(v, ov, sf, node, depth)
		}
		for _, m := range td2.Methods {
			if m.Kind == "getter" {
				r := m.ReturnType
				if fn := c.fnByID[m.FunctionID]; fn != nil {
					r = c.ensureFunctionReturnType(fn)
				}
				if r != "" && r != "unknown" {
					c.checkScalarCompatDepth(v, r, sf, node, depth+1)
				}
			}
		}
		return
	}
}

func (c *hirCompiler) isSubclassOf(sub, base *tsfgHirTypeDecl) bool {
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

func (c *hirCompiler) isClosedFreshObjectNodeForMember(node *ast.Node, memberName string, depth int) bool {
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
						if k, ok := safePropNameText(p.AsPropertyAssignment().Name()); ok && k == memberName {
							return false
						}
					case ast.KindShorthandPropertyAssignment:
						if k, ok := safePropNameText(p.AsShorthandPropertyAssignment().Name()); ok && k == memberName {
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
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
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

func (c *hirCompiler) isTypeSealedWithoutMember(td2 *tsfgHirTypeDecl, memberName string) bool {
	if td2 == nil {
		return false
	}
	if baseID := c.readonlyViewBase[td2.ID]; baseID != "" && baseID != td2.ID {
		if baseTD := c.typeByID[baseID]; baseTD != nil {
			td2 = baseTD
		}
	}
	c.ensureTypePopulated(td2)
	if td2.Kind == "value" || td2.Kind == "component" || td2.IsAbi {
		return findFieldIndex(td2, memberName) < 0 &&
			c.findMethod(td2, memberName, "method") == nil &&
			c.findMethod(td2, memberName, "getter") == nil &&
			c.findMethod(td2, memberName, "setter") == nil
	}
	if td2.Kind == "class" && !strings.HasPrefix(td2.ConstructorID, "extern:") {
		for _, cand := range c.types {
			if cand == nil || cand.ID == td2.ID || strings.HasPrefix(cand.ID, "ro:") || cand.Kind != "class" {
				continue
			}
			if !c.isSubclassOf(cand, td2) {
				continue
			}
			c.ensureTypePopulated(cand)
			if findFieldIndex(cand, memberName) >= 0 ||
				c.findMethod(cand, memberName, "method") != nil ||
				c.findMethod(cand, memberName, "getter") != nil ||
				c.findMethod(cand, memberName, "setter") != nil {
				return false
			}
		}
		return true
	}
	return false
}

func (c *hirCompiler) isClosedFreshObjectNode(node *ast.Node, depth int) bool {
	return c.isClosedFreshObjectNodeForMember(node, "", depth)
}

func (c *hirCompiler) objectLitPropNode(node *ast.Node, propName string, depth int) *ast.Node {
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
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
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
			if k, ok := safePropNameText(pa.Name()); ok && k == propName {
				return pa.Initializer
			}
		case ast.KindShorthandPropertyAssignment:
			sp := p.AsShorthandPropertyAssignment()
			if k, ok := safePropNameText(sp.Name()); ok && k == propName {
				return sp.Name()
			}
		}
	}
	return nil
}

func (c *hirCompiler) isEmptyOrTopObject(t string) bool {
	if t == "unknown" || t == "object" || t == c.emptyObjectTypeID() {
		return true
	}
	if base := c.readonlyViewBase[t]; base != "" && base != t {
		return c.isEmptyOrTopObject(base)
	}
	if td := c.typeByID[t]; td != nil && (td.Kind == "interface" || td.Kind == "struct_lit" || td.Kind == "class") {
		c.ensureTypePopulated(td)
		if len(td.Fields) > 0 || len(td.Methods) > 0 || c.structLitOpenVal[td.ID] != "" {
			return false
		}
		if td.Kind == "class" && td.BaseClass != "" {
			return c.isEmptyOrTopObject(td.BaseClass)
		}
		return true
	}
	return false
}

func (c *hirCompiler) isTopOrAllOptionalObject(t string) bool {
	if c.isEmptyOrTopObject(t) {
		return true
	}
	if base := c.readonlyViewBase[t]; base != "" && base != t {
		return c.isTopOrAllOptionalObject(base)
	}
	if td := c.typeByID[t]; td != nil && (td.Kind == "interface" || td.Kind == "struct_lit" || td.Kind == "class") {
		c.ensureTypePopulated(td)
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

func isSyntheticMtp(t string) bool {
	return strings.HasPrefix(t, "__tsfg_mtp_")
}

func (c *hirCompiler) concreteTypeArgsInDeclOrder(typeID string, decl *ast.Node) []string {
	subst := c.classTypeSubst[typeID]
	if len(subst) == 0 || decl == nil {
		return nil
	}
	var tpNodes []*ast.Node
	switch decl.Kind {
	case ast.KindClassDeclaration:
		if decl.AsClassDeclaration().TypeParameters != nil {
			tpNodes = decl.AsClassDeclaration().TypeParameters.Nodes
		}
	case ast.KindInterfaceDeclaration:
		if decl.AsInterfaceDeclaration().TypeParameters != nil {
			tpNodes = decl.AsInterfaceDeclaration().TypeParameters.Nodes
		}
	}
	if len(tpNodes) == 0 {
		return nil
	}
	out := make([]string, len(tpNodes))
	for i, tp := range tpNodes {
		if tp.Name() != nil {
			out[i] = subst[tp.Name().Text()]
		}
	}
	return out
}

func (c *hirCompiler) typeNodeReferencesAnyTP(tn *ast.Node, tpSet map[string]bool) bool {
	if tn == nil || len(tpSet) == 0 {
		return false
	}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		if n.Kind == ast.KindTypeReference {
			if tpSet[entityNameText(n.AsTypeReferenceNode().TypeName)] {
				found = true
				return
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(tn)
	return found
}

func (c *hirCompiler) typeNodeContainsMutableContainer(tn *ast.Node, tpSet map[string]bool, depth int) bool {
	if tn == nil || !c.typeNodeReferencesAnyTP(tn, tpSet) {
		return false
	}
	if depth > 24 {
		return true // fail closed (require invariance) when type nesting exceeds depth cap
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	switch tn.Kind {
	case ast.KindArrayType, ast.KindTupleType:
		return true
	case ast.KindOptionalType:
		return c.typeNodeContainsMutableContainer(tn.AsOptionalTypeNode().Type, tpSet, depth+1)
	case ast.KindRestType:
		return c.typeNodeContainsMutableContainer(tn.AsRestTypeNode().Type, tpSet, depth+1)
	case ast.KindNamedTupleMember:
		return c.typeNodeContainsMutableContainer(tn.AsNamedTupleMember().Type, tpSet, depth+1)
	case ast.KindFunctionType:
		ft := tn.AsFunctionTypeNode()
		if ft.Parameters != nil {
			for _, p := range ft.Parameters.Nodes {
				if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
					return true
				}
			}
		}
		return c.typeNodeContainsMutableContainer(ft.Type, tpSet, depth+1)
	case ast.KindTypeOperator:
		if tn.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			inner := tn.AsTypeOperatorNode().Type
			if inner != nil && inner.Kind == ast.KindArrayType {
				return c.typeNodeContainsMutableContainer(inner.AsArrayTypeNode().ElementType, tpSet, depth+1)
			}
			if inner != nil && inner.Kind == ast.KindTupleType {
				for _, el := range inner.AsTupleTypeNode().Elements.Nodes {
					if c.typeNodeContainsMutableContainer(el, tpSet, depth+1) {
						return true
					}
				}
				return false
			}
			return c.typeNodeContainsMutableContainer(inner, tpSet, depth+1)
		}
		return true
	case ast.KindTypeLiteral:
		tl := tn.AsTypeLiteralNode()
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					if !hasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(ps.Type, tpSet) {
						return true
					}
					if c.typeNodeContainsMutableContainer(ps.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindGetAccessor:
					if c.typeNodeContainsMutableContainer(m.AsGetAccessorDeclaration().Type, tpSet, depth+1) {
						return true
					}
				case ast.KindSetAccessor:
					if c.typeNodeReferencesAnyTP(m, tpSet) {
						return true
					}
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					if ms.Parameters != nil {
						for _, p := range ms.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(ms.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.Parameters != nil {
						for _, p := range cs.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(cs.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
		return false
	case ast.KindUnionType:
		for _, m := range tn.AsUnionTypeNode().Types.Nodes {
			if c.typeNodeContainsMutableContainer(m, tpSet, depth+1) {
				return true
			}
		}
		return false
	case ast.KindIntersectionType:
		for _, m := range tn.AsIntersectionTypeNode().Types.Nodes {
			if c.typeNodeContainsMutableContainer(m, tpSet, depth+1) {
				return true
			}
		}
		return false
	case ast.KindIndexedAccessType, ast.KindConditionalType, ast.KindMappedType:
		return true
	case ast.KindTypeReference:
		tr := tn.AsTypeReferenceNode()
		nm := entityNameText(tr.TypeName)
		if tpSet[nm] {
			return false
		}
		switch nm {
		case "Array", "Span", "StorageBuffer", "Set", "Map", "Record":
			return true
		case "ReadonlyArray", "ReadSpan", "StorageReadBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike", "Readonly", "NonNullable":
			if tr.TypeArguments != nil {
				for _, a := range tr.TypeArguments.Nodes {
					if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
						return true
					}
				}
			}
			return false
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			d := sym.ValueDeclaration
			if d == nil && len(sym.Declarations) > 0 {
				d = sym.Declarations[0]
			}
			if d != nil {
				if d.Kind == ast.KindTypeParameter {
					return false
				}
				if d.Kind == ast.KindTypeAliasDeclaration {
					if tad := d.AsTypeAliasDeclaration(); tad.Type != nil {
						aliasTPSet := map[string]bool{}
						if tad.TypeParameters != nil {
							for i, atp := range tad.TypeParameters.Nodes {
								if atp.Name() == nil {
									continue
								}
								atpName := atp.Name().Text()
								if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
									if c.typeNodeReferencesAnyTP(tr.TypeArguments.Nodes[i], tpSet) {
										aliasTPSet[atpName] = true
									}
								} else if def := atp.AsTypeParameterDeclaration().DefaultType; def != nil {
									if c.typeNodeReferencesAnyTP(tad.Type, map[string]bool{atpName: true}) && c.typeNodeContainsMutableContainer(def, aliasTPSet, depth+1) {
										return true
									}
									if c.typeNodeReferencesAnyTP(def, aliasTPSet) {
										aliasTPSet[atpName] = true
									}
								}
							}
						}
						if len(aliasTPSet) > 0 && c.typeNodeContainsMutableContainer(tad.Type, aliasTPSet, depth+1) {
							return true
						}
						if tr.TypeArguments != nil {
							for _, a := range tr.TypeArguments.Nodes {
								if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
									return true
								}
							}
						}
					}
					return false
				}
				var declTPs []*ast.Node
				if d.Kind == ast.KindClassDeclaration && d.AsClassDeclaration().TypeParameters != nil {
					declTPs = d.AsClassDeclaration().TypeParameters.Nodes
				} else if d.Kind == ast.KindInterfaceDeclaration && d.AsInterfaceDeclaration().TypeParameters != nil {
					declTPs = d.AsInterfaceDeclaration().TypeParameters.Nodes
				}
				declRefTPSet := map[string]bool{}
				for i, dtp := range declTPs {
					if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
						a := tr.TypeArguments.Nodes[i]
						if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(a, tpSet) {
							if dtp.Name() != nil {
								declRefTPSet[dtp.Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(d, i, depth+1) {
								return true
							}
						}
					} else if def := dtp.AsTypeParameterDeclaration().DefaultType; def != nil {
						if c.typeNodeContainsMutableContainer(def, declRefTPSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(def, declRefTPSet) {
							if dtp.Name() != nil {
								declRefTPSet[dtp.Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(d, i, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
		}
	}
	return false
}

func typeStringContainsIdent(s, ident string) bool {
	if s == "" || ident == "" {
		return false
	}
	for i := 0; i < len(s); {
		if isIdentChar(s[i]) {
			start := i
			for i < len(s) && isIdentChar(s[i]) {
				i++
			}
			if s[start:i] == ident {
				return true
			}
		} else {
			i++
		}
	}
	return false
}

func (c *hirCompiler) checkerTypeRequiresInvarianceForTP(t *checker.Type, tpName string, isMutableSlot bool) bool {
	if t == nil {
		return true
	}
	s := strings.TrimSpace(c.check.TypeToString(t))
	if s == "" || s == "any" || s == "error" {
		return true
	}
	if !typeStringContainsIdent(s, tpName) {
		return false
	}
	if isMutableSlot {
		return true
	}
	// Readonly/covariant slot referencing `tpName`: allow ONLY bare `tpName` (optionally nullable `tpName | undefined | null`).
	parts := splitUnionTopLevel(lspNormalizeTypeText(s))
	if len(parts) == 0 {
		return true
	}
	for _, p := range parts {
		if p == "null" || p == "undefined" || p == tpName {
			continue
		}
		if typeStringContainsIdent(p, tpName) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) symbolicDeclParamRequiresInvariance(decl *ast.Node, tpIndex int) bool {
	return c.symbolicDeclParamRequiresInvarianceDepth(decl, tpIndex, 0)
}

func (c *hirCompiler) symbolicDeclParamRequiresInvarianceDepth(decl *ast.Node, tpIndex int, depth int) bool {
	if decl == nil || depth > 8 || tpIndex < 0 {
		return true
	}
	var tps []*ast.Node
	var hcs *ast.NodeList
	if decl.Kind == ast.KindClassDeclaration {
		cd := decl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			tps = cd.TypeParameters.Nodes
		}
		hcs = cd.HeritageClauses
	} else if decl.Kind == ast.KindInterfaceDeclaration {
		id := decl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			tps = id.TypeParameters.Nodes
		}
		hcs = id.HeritageClauses
	} else {
		return true
	}
	if tpIndex >= len(tps) || tps[tpIndex].Name() == nil {
		return true
	}
	tpName := tps[tpIndex].Name().Text()
	tpSet := map[string]bool{tpName: true}
	if decl.Kind == ast.KindClassDeclaration {
		cd := decl.AsClassDeclaration()
		decs, _ := extractOwnedDecorators(c.check, decl)
		if hasDecorator(decs, "value") || hasDecorator(decs, "component") {
			return true
		}
		if cd.Members != nil {
			for _, m := range cd.Members.Nodes {
				if hasStaticModifier(m) {
					continue
				}
				switch m.Kind {
				case ast.KindPropertyDeclaration:
					pd := m.AsPropertyDeclaration()
					if pd.Type == nil {
						if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(m), tpName, !hasReadonlyModifier(m)) {
							return true
						}
					} else {
						if !hasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(pd.Type, tpSet) {
							return true
						}
						if c.typeNodeContainsMutableContainer(pd.Type, tpSet, depth+1) {
							return true
						}
					}
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if ga.Type == nil {
						if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(m), tpName, false) {
							return true
						}
					} else if c.typeNodeContainsMutableContainer(ga.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindConstructor:
					ct := m.AsConstructorDeclaration()
					if ct.Parameters != nil {
						for _, p := range ct.Parameters.Nodes {
							if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier != 0 {
								pd := p.AsParameterDeclaration()
								if pd.Type == nil {
									if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(p), tpName, !hasReadonlyModifier(p)) {
										return true
									}
								} else if (!hasReadonlyModifier(p) && c.typeNodeReferencesAnyTP(pd.Type, tpSet)) ||
									c.typeNodeContainsMutableContainer(pd.Type, tpSet, depth+1) {
									return true
								}
							}
						}
					}
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if sa.Parameters != nil {
						for _, p := range sa.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
				case ast.KindMethodDeclaration:
					md := m.AsMethodDeclaration()
					if md.Parameters != nil {
						for _, p := range md.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if md.Type == nil {
						if sig := c.check.GetSignatureFromDeclaration(m); sig != nil {
							if c.checkerTypeRequiresInvarianceForTP(c.check.GetReturnTypeOfSignature(sig), tpName, false) {
								return true
							}
						}
					} else if c.typeNodeContainsMutableContainer(md.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
	} else {
		id := decl.AsInterfaceDeclaration()
		if id.Members != nil {
			for _, m := range id.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					if (!hasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(ps.Type, tpSet)) ||
						c.typeNodeContainsMutableContainer(ps.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if c.typeNodeContainsMutableContainer(ga.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if sa.Parameters != nil {
						for _, p := range sa.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					if ms.Parameters != nil {
						for _, p := range ms.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(ms.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.Parameters != nil {
						for _, p := range cs.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(cs.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
	}
	// Check heritage type arguments unconditionally (including omitted defaulted base type params!):
	// 1. Mutable containers passed to ANY base (`RSub<T, U> extends CovWrap<T[]>`) make T invariant.
	// 2. Any argument referencing T passed into an invariant base parameter makes T invariant.
	if hcs != nil {
		for _, hc := range hcs.Nodes {
			h := hc.AsHeritageClause()
			if h.Types == nil {
				continue
			}
			for _, bt := range h.Types.Nodes {
				ext := bt.AsExpressionWithTypeArguments()
				if ext == nil || ext.Expression == nil || ext.TypeArguments == nil {
					continue
				}
				var baseDecl *ast.Node
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ext.Expression)); sym != nil {
					baseDecl = sym.ValueDeclaration
					if baseDecl == nil && len(sym.Declarations) > 0 {
						baseDecl = sym.Declarations[0]
					}
				}
				var baseTPs []*ast.Node
				if baseDecl != nil {
					if baseDecl.Kind == ast.KindClassDeclaration && baseDecl.AsClassDeclaration().TypeParameters != nil {
						baseTPs = baseDecl.AsClassDeclaration().TypeParameters.Nodes
					} else if baseDecl.Kind == ast.KindInterfaceDeclaration && baseDecl.AsInterfaceDeclaration().TypeParameters != nil {
						baseTPs = baseDecl.AsInterfaceDeclaration().TypeParameters.Nodes
					}
				}
				baseRefTPSet := map[string]bool{}
				for argIdx, ta := range ext.TypeArguments.Nodes {
					if c.typeNodeContainsMutableContainer(ta, tpSet, depth+1) {
						return true
					}
					if c.typeNodeReferencesAnyTP(ta, tpSet) {
						if argIdx < len(baseTPs) && baseTPs[argIdx].Name() != nil {
							baseRefTPSet[baseTPs[argIdx].Name().Text()] = true
						}
						if baseDecl == nil || c.symbolicDeclParamRequiresInvarianceDepth(baseDecl, argIdx, depth+1) {
							return true
						}
					}
				}
				for argIdx := len(ext.TypeArguments.Nodes); argIdx < len(baseTPs); argIdx++ {
					if def := baseTPs[argIdx].AsTypeParameterDeclaration().DefaultType; def != nil {
						if c.typeNodeContainsMutableContainer(def, baseRefTPSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(def, baseRefTPSet) {
							if baseTPs[argIdx].Name() != nil {
								baseRefTPSet[baseTPs[argIdx].Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(baseDecl, argIdx, depth+1) {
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

func (c *hirCompiler) mapSymbolicSubclassArgsToBase(subDecl *ast.Node, subArgs []string, baseDecl *ast.Node, depth int) ([]string, bool) {
	if subDecl == nil || baseDecl == nil || depth > 8 {
		return nil, false
	}
	if subDecl == baseDecl {
		return subArgs, true
	}
	curSubst := map[string]string{}
	var curTPs []*ast.Node
	var hcs *ast.NodeList
	if subDecl.Kind == ast.KindClassDeclaration {
		cd := subDecl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			curTPs = cd.TypeParameters.Nodes
		}
		hcs = cd.HeritageClauses
	} else if subDecl.Kind == ast.KindInterfaceDeclaration {
		id := subDecl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			curTPs = id.TypeParameters.Nodes
		}
		hcs = id.HeritageClauses
	}
	for i, tp := range curTPs {
		if i < len(subArgs) && tp.Name() != nil {
			curSubst[tp.Name().Text()] = subArgs[i]
		}
	}
	if hcs == nil {
		return nil, false
	}
	for _, hc := range hcs.Nodes {
		h := hc.AsHeritageClause()
		if h.Types == nil {
			continue
		}
		for _, bt := range h.Types.Nodes {
			ext := bt.AsExpressionWithTypeArguments()
			if ext == nil || ext.Expression == nil {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ext.Expression))
			if sym == nil {
				continue
			}
			parentDecl := sym.ValueDeclaration
			if parentDecl == nil && len(sym.Declarations) > 0 {
				parentDecl = sym.Declarations[0]
			}
			if parentDecl == nil {
				continue
			}
			var parentTPs []*ast.Node
			if parentDecl.Kind == ast.KindClassDeclaration && parentDecl.AsClassDeclaration().TypeParameters != nil {
				parentTPs = parentDecl.AsClassDeclaration().TypeParameters.Nodes
			} else if parentDecl.Kind == ast.KindInterfaceDeclaration && parentDecl.AsInterfaceDeclaration().TypeParameters != nil {
				parentTPs = parentDecl.AsInterfaceDeclaration().TypeParameters.Nodes
			}
			nextArgs := make([]string, len(parentTPs))
			for i, ptp := range parentTPs {
				if ext.TypeArguments != nil && i < len(ext.TypeArguments.Nodes) {
					nextArgs[i] = c.resolveTypeNode(ext.TypeArguments.Nodes[i], curSubst, 0)
				} else if def := ptp.AsTypeParameterDeclaration().DefaultType; def != nil {
					nextArgs[i] = c.resolveTypeNode(def, curSubst, 0)
				} else {
					nextArgs[i] = "unknown"
				}
			}
			if mapped, ok := c.mapSymbolicSubclassArgsToBase(parentDecl, nextArgs, baseDecl, depth+1); ok {
				return mapped, true
			}
		}
	}
	return nil, false
}

func (c *hirCompiler) collectInvariantlyFixedTypeParams(tn *ast.Node, curTPs map[string]bool, fixed map[string]bool, isMutableSlot bool, depth int) {
	if tn == nil || depth > 12 {
		return
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	switch tn.Kind {
	case ast.KindTypeReference:
		tr := tn.AsTypeReferenceNode()
		nm := entityNameText(tr.TypeName)
		if curTPs[nm] {
			if isMutableSlot {
				fixed[nm] = true
			}
			return
		}
		// Type aliases propagate invariance ONLY for parameters used invariantly under `isMutableSlot`.
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
				tad := aliasDecl.AsTypeAliasDeclaration()
				if tad.Type != nil && tad.TypeParameters != nil && tr.TypeArguments != nil {
					aliasTPs := map[string]bool{}
					aliasNames := make([]string, len(tad.TypeParameters.Nodes))
					for i, tp := range tad.TypeParameters.Nodes {
						if tp.Name() != nil {
							aliasNames[i] = tp.Name().Text()
							aliasTPs[aliasNames[i]] = true
						}
					}
					aliasFixed := map[string]bool{}
					c.collectInvariantlyFixedTypeParams(tad.Type, aliasTPs, aliasFixed, isMutableSlot, depth+1)
					for i, aname := range aliasNames {
						if aliasFixed[aname] && i < len(tr.TypeArguments.Nodes) {
							c.collectInvariantlyFixedTypeParams(tr.TypeArguments.Nodes[i], curTPs, fixed, true, depth+1)
						}
					}
				}
				return
			}
		}
		// ONLY strictly invariant mutable builtin containers (`Array`, `Span`, `Set`, `Map`, `StorageBuffer`, `Write`)
		// fix type parameters against widening/narrowing upcasts. Covariant/read-only wrappers (`ReadonlyArray`,
		// `ReadSpan`, `StorageReadBuffer`, `UniformBuffer`, `Handle`, `Promise`, `PromiseLike`, `Read`, `Query`,
		// `Readonly`, `Partial`, `Required`, etc.) are NOT invariant and MUST NOT fix type parameters!
		switch nm {
		case "Array", "Span", "Set", "Map", "StorageBuffer", "Write":
			if tr.TypeArguments != nil {
				for _, arg := range tr.TypeArguments.Nodes {
					c.collectInvariantlyFixedTypeParams(arg, curTPs, fixed, true, depth+1)
				}
			}
			return
		}
		if tr.TypeArguments != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				var targetDecl *ast.Node
				var targetTPs []*ast.Node
				if d := c.classDecls[sym]; d != nil {
					targetDecl = d
					if tp := d.AsClassDeclaration().TypeParameters; tp != nil {
						targetTPs = tp.Nodes
					}
				} else if d := c.ifaceDecls[sym]; d != nil {
					targetDecl = d
					if tp := d.AsInterfaceDeclaration().TypeParameters; tp != nil {
						targetTPs = tp.Nodes
					}
				}
				if targetDecl != nil && len(targetTPs) > 0 {
					invUsed := c.declTypeParamsInjectivelyUsed(targetDecl, depth+1)
					for i, tp := range targetTPs {
						if tp.Name() != nil && invUsed[tp.Name().Text()] && i < len(tr.TypeArguments.Nodes) {
							c.collectInvariantlyFixedTypeParams(tr.TypeArguments.Nodes[i], curTPs, fixed, true, depth+1)
						}
					}
				}
			}
		}
	case ast.KindArrayType:
		c.collectInvariantlyFixedTypeParams(tn.AsArrayTypeNode().ElementType, curTPs, fixed, true, depth+1)
	case ast.KindTupleType:
		for _, el := range tn.AsTupleTypeNode().Elements.Nodes {
			c.collectInvariantlyFixedTypeParams(el, curTPs, fixed, true, depth+1)
		}
	// TypeOperator (`readonly T[]` / `readonly [T]` / `keyof T`), UnionType (`T | i8`), IntersectionType,
	// ConditionalType, IndexedAccessType, MappedType, and FunctionType are NOT invariant and intentionally NOT propagated!
	}
}

// declTypeParamsInjectivelyUsed returns the subset of a class or interface declaration's type parameters
// that appear in a strictly INVARIANT position in its own required non-readonly fields, invariant container
// members, or invariant heritage clauses (preventing covariant/bivariant upcast -> unsafe downcast confusion).
func (c *hirCompiler) declTypeParamsInjectivelyUsed(decl *ast.Node, depth int) map[string]bool {
	if decl == nil || depth > 12 {
		return nil
	}
	if cached, ok := c.declInjectiveTPs[decl]; ok {
		return cached
	}
	if c.declInjectiveActive[decl] {
		return nil
	}
	c.declInjectiveActive[decl] = true
	defer delete(c.declInjectiveActive, decl)

	tpSet := map[string]bool{}
	var members []*ast.Node
	var hcs []*ast.Node
	switch decl.Kind {
	case ast.KindClassDeclaration:
		cd := decl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			for _, tp := range cd.TypeParameters.Nodes {
				if tp.Name() != nil {
					tpSet[tp.Name().Text()] = true
				}
			}
		}
		if cd.Members != nil {
			members = cd.Members.Nodes
		}
		if cd.HeritageClauses != nil {
			hcs = cd.HeritageClauses.Nodes
		}
	case ast.KindInterfaceDeclaration:
		id := decl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			for _, tp := range id.TypeParameters.Nodes {
				if tp.Name() != nil {
					tpSet[tp.Name().Text()] = true
				}
			}
		}
		if id.Members != nil {
			members = id.Members.Nodes
		}
		if id.HeritageClauses != nil {
			hcs = id.HeritageClauses.Nodes
		}
	default:
		return nil
	}
	if len(tpSet) == 0 {
		return nil
	}
	used := map[string]bool{}
	for _, m := range members {
		if hasStaticModifier(m) {
			continue
		}
		switch m.Kind {
		case ast.KindPropertyDeclaration:
			pd := m.AsPropertyDeclaration()
			if pd.QuestionToken() == nil && pd.Type != nil {
				c.collectInvariantlyFixedTypeParams(pd.Type, tpSet, used, !hasReadonlyModifier(m), depth+1)
			}
		case ast.KindPropertySignature:
			ps := m.AsPropertySignatureDeclaration()
			if ps.QuestionToken() == nil && ps.Type != nil {
				c.collectInvariantlyFixedTypeParams(ps.Type, tpSet, used, !hasReadonlyModifier(m), depth+1)
			}
		case ast.KindConstructor:
			ctor := m.AsConstructorDeclaration()
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					pd := p.AsParameterDeclaration()
					if p.ModifierFlags()&(ast.ModifierFlagsPublic|ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected|ast.ModifierFlagsReadonly) != 0 &&
						pd.QuestionToken == nil && pd.Type != nil {
						isMut := p.ModifierFlags()&ast.ModifierFlagsReadonly == 0
						c.collectInvariantlyFixedTypeParams(pd.Type, tpSet, used, isMut, depth+1)
					}
				}
			}
		case ast.KindGetAccessor:
			// Getters are covariant at the top level, so only nested invariant containers (e.g. `get arr(): Array<T>`) fix T.
			ga := m.AsGetAccessorDeclaration()
			if ga.Type != nil {
				c.collectInvariantlyFixedTypeParams(ga.Type, tpSet, used, false, depth+1)
			}
		// SetAccessor, MethodDeclaration, and MethodSignature are contravariant/covariant/bivariant in TS
		// and NEVER establish invariant type-parameter equality for generic downcasts!
		}
	}
	for _, hcNode := range hcs {
		hc := hcNode.AsHeritageClause()
		if hc.Types == nil {
			continue
		}
		for _, tNode := range hc.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			if ewt == nil || ewt.Expression == nil || ewt.TypeArguments == nil {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if sym == nil {
				continue
			}
			var bDecl *ast.Node
			var bTPs []*ast.Node
			if d := c.classDecls[sym]; d != nil {
				bDecl = d
				if tp := d.AsClassDeclaration().TypeParameters; tp != nil {
					bTPs = tp.Nodes
				}
			} else if d := c.ifaceDecls[sym]; d != nil {
				bDecl = d
				if tp := d.AsInterfaceDeclaration().TypeParameters; tp != nil {
					bTPs = tp.Nodes
				}
			}
			if bDecl != nil && len(bTPs) > 0 {
				bUsed := c.declTypeParamsInjectivelyUsed(bDecl, depth+1)
				for i, tp := range bTPs {
					if tp.Name() != nil && bUsed[tp.Name().Text()] && i < len(ewt.TypeArguments.Nodes) {
						c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[i], tpSet, used, true, depth+1)
					}
				}
			}
		}
	}
	c.declInjectiveTPs[decl] = used
	return used
}

func (c *hirCompiler) fixedIfaceTypeParamsFromTarget(ifaceDecl *ast.Node, targetIfaceDecl *ast.Node, targetFixed map[string]bool, depth int) (map[string]bool, bool) {
	if ifaceDecl == nil || targetIfaceDecl == nil || depth > 16 {
		return nil, false
	}
	if ifaceDecl == targetIfaceDecl {
		out := map[string]bool{}
		for k, v := range targetFixed {
			out[k] = v
		}
		return out, true
	}
	if ifaceDecl.Kind != ast.KindInterfaceDeclaration {
		return nil, false
	}
	idDecl := ifaceDecl.AsInterfaceDeclaration()
	curTPSet := map[string]bool{}
	if idDecl.TypeParameters != nil {
		for _, tp := range idDecl.TypeParameters.Nodes {
			if tp.Name() != nil {
				curTPSet[tp.Name().Text()] = true
			}
		}
	}
	if idDecl.HeritageClauses == nil {
		return nil, false
	}
	for _, hc := range idDecl.HeritageClauses.Nodes {
		h := hc.AsHeritageClause()
		if h.Token != ast.KindExtendsKeyword || h.Types == nil {
			continue
		}
		for _, tNode := range h.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			if ewt == nil || ewt.Expression == nil {
				continue
			}
			bSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if bSym == nil {
				continue
			}
			bDecl := c.ifaceDecls[bSym]
			if bDecl == nil {
				continue
			}
			parentFixed, ok := c.fixedIfaceTypeParamsFromTarget(bDecl, targetIfaceDecl, targetFixed, depth+1)
			if !ok {
				continue
			}
			out := map[string]bool{}
			if bTPs := bDecl.AsInterfaceDeclaration().TypeParameters; bTPs != nil && ewt.TypeArguments != nil {
				for j, tp := range bTPs.Nodes {
					if tp.Name() != nil && parentFixed[tp.Name().Text()] && j < len(ewt.TypeArguments.Nodes) {
						c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[j], curTPSet, out, true, 0)
					}
				}
			}
			return out, true
		}
	}
	return nil, false
}

func (c *hirCompiler) allClassTypeParamsFixedByInterface(subTD, ifaceTD *tsfgHirTypeDecl) bool {
	if subTD == nil || ifaceTD == nil {
		return false
	}
	if len(c.classTypeSubst[subTD.ID]) == 0 {
		return true
	}
	if ifaceTD.Kind != "interface" {
		return false
	}
	targetIfaceDecl := c.classDeclByTypeID[ifaceTD.ID]
	if targetIfaceDecl == nil || targetIfaceDecl.Kind != ast.KindInterfaceDeclaration {
		return false
	}
	subDecl := c.classDeclByTypeID[subTD.ID]
	if subDecl == nil || subDecl.Kind != ast.KindClassDeclaration {
		return false
	}
	cd := subDecl.AsClassDeclaration()
	if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
		return true
	}
	targetFixed := map[string]bool{}
	for k, v := range c.declTypeParamsInjectivelyUsed(targetIfaceDecl, 0) {
		targetFixed[k] = v
	}
	type heritageStep struct {
		curTPs  map[string]bool
		baseTPs []string
		extArgs []*ast.Node
	}
	var steps []heritageStep
	cur := subTD
	for depth := 0; depth < 16 && cur != nil; depth++ {
		curDecl := c.classDeclByTypeID[cur.ID]
		if curDecl == nil || curDecl.Kind != ast.KindClassDeclaration {
			return false
		}
		curCD := curDecl.AsClassDeclaration()
		curTPSet := map[string]bool{}
		if curCD.TypeParameters != nil {
			for _, tp := range curCD.TypeParameters.Nodes {
				if tp.Name() != nil {
					curTPSet[tp.Name().Text()] = true
				}
			}
		}
		// Check if `cur` declares `implements ...` reaching `targetIfaceDecl` AND fixing type params!
		if curCD.HeritageClauses != nil {
			for _, hc := range curCD.HeritageClauses.Nodes {
				h := hc.AsHeritageClause()
				if h.Token != ast.KindImplementsKeyword || h.Types == nil {
					continue
				}
				for _, tNode := range h.Types.Nodes {
					ewt := tNode.AsExpressionWithTypeArguments()
					if ewt == nil || ewt.Expression == nil {
						continue
					}
					iSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
					if iSym == nil {
						continue
					}
					iDecl := c.ifaceDecls[iSym]
					if iDecl == nil {
						continue
					}
					ifaceFixed, ok := c.fixedIfaceTypeParamsFromTarget(iDecl, targetIfaceDecl, targetFixed, 0)
					if !ok {
						continue
					}
					fixed := map[string]bool{}
					if iTPs := iDecl.AsInterfaceDeclaration().TypeParameters; iTPs != nil && ewt.TypeArguments != nil {
						for j, tp := range iTPs.Nodes {
							if tp.Name() != nil && ifaceFixed[tp.Name().Text()] && j < len(ewt.TypeArguments.Nodes) {
								c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[j], curTPSet, fixed, true, 0)
							}
						}
					}
					for i := len(steps) - 1; i >= 0; i-- {
						st := steps[i]
						nextFixed := map[string]bool{}
						for j, bname := range st.baseTPs {
							if bname != "" && fixed[bname] && j < len(st.extArgs) {
								c.collectInvariantlyFixedTypeParams(st.extArgs[j], st.curTPs, nextFixed, true, 0)
							}
						}
						fixed = nextFixed
					}
					allOk := true
					for _, tp := range cd.TypeParameters.Nodes {
						if tp.Name() != nil && !fixed[tp.Name().Text()] {
							allOk = false
							break
						}
					}
					if allOk {
						return true
					}
				}
			}
		}
		if cur.BaseClass == "" {
			break
		}
		baseTD := c.typeByID[cur.BaseClass]
		if baseTD == nil {
			break
		}
		baseDecl := c.classDeclByTypeID[baseTD.ID]
		if baseDecl == nil || baseDecl.Kind != ast.KindClassDeclaration {
			break
		}
		var baseTPNames []string
		if btp := baseDecl.AsClassDeclaration().TypeParameters; btp != nil {
			for _, tp := range btp.Nodes {
				if tp.Name() != nil {
					baseTPNames = append(baseTPNames, tp.Name().Text())
				} else {
					baseTPNames = append(baseTPNames, "")
				}
			}
		}
		var extArgs []*ast.Node
		if curCD.HeritageClauses != nil {
			for _, hc := range curCD.HeritageClauses.Nodes {
				h := hc.AsHeritageClause()
				if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
					if ext := h.Types.Nodes[0].AsExpressionWithTypeArguments(); ext != nil && ext.TypeArguments != nil {
						extArgs = ext.TypeArguments.Nodes
					}
					break
				}
			}
		}
		steps = append(steps, heritageStep{curTPs: curTPSet, baseTPs: baseTPNames, extArgs: extArgs})
		cur = baseTD
	}
	return false
}

func (c *hirCompiler) allClassTypeParamsFixedByAncestor(subTD, ancTD *tsfgHirTypeDecl) bool {
	if subTD == nil || ancTD == nil {
		return false
	}
	if len(c.classTypeSubst[subTD.ID]) == 0 {
		return true
	}
	subDecl := c.classDeclByTypeID[subTD.ID]
	if subDecl == nil || subDecl.Kind != ast.KindClassDeclaration {
		return false
	}
	cd := subDecl.AsClassDeclaration()
	if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
		return true
	}
	type heritageStep struct {
		curTPs   map[string]bool
		baseTPs  []string
		extArgs  []*ast.Node
	}
	var steps []heritageStep
	cur := subTD
	for depth := 0; depth < 16 && cur != nil && cur.ID != ancTD.ID; depth++ {
		if cur.BaseClass == "" {
			return false
		}
		curDecl := c.classDeclByTypeID[cur.ID]
		baseTD := c.typeByID[cur.BaseClass]
		if curDecl == nil || curDecl.Kind != ast.KindClassDeclaration || baseTD == nil {
			return false
		}
		baseDecl := c.classDeclByTypeID[baseTD.ID]
		if baseDecl == nil || baseDecl.Kind != ast.KindClassDeclaration {
			return false
		}
		curTPSet := map[string]bool{}
		if ctp := curDecl.AsClassDeclaration().TypeParameters; ctp != nil {
			for _, tp := range ctp.Nodes {
				if tp.Name() != nil {
					curTPSet[tp.Name().Text()] = true
				}
			}
		}
		var baseTPNames []string
		if btp := baseDecl.AsClassDeclaration().TypeParameters; btp != nil {
			for _, tp := range btp.Nodes {
				if tp.Name() != nil {
					baseTPNames = append(baseTPNames, tp.Name().Text())
				} else {
					baseTPNames = append(baseTPNames, "")
				}
			}
		}
		var extArgs []*ast.Node
		if hcs := curDecl.AsClassDeclaration().HeritageClauses; hcs != nil {
			for _, hc := range hcs.Nodes {
				h := hc.AsHeritageClause()
				if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
					if ext := h.Types.Nodes[0].AsExpressionWithTypeArguments(); ext != nil && ext.TypeArguments != nil {
						extArgs = ext.TypeArguments.Nodes
					}
					break
				}
			}
		}
		steps = append(steps, heritageStep{curTPs: curTPSet, baseTPs: baseTPNames, extArgs: extArgs})
		cur = baseTD
	}
	if cur == nil || cur.ID != ancTD.ID {
		return false
	}
	// Propagate injectively-fixed type parameters BACKWARD from concrete ancTD (using ONLY its injectively-used params) down to subTD.
	fixed := map[string]bool{}
	if ancDecl := c.classDeclByTypeID[ancTD.ID]; ancDecl != nil && ancDecl.Kind == ast.KindClassDeclaration {
		for k, v := range c.declTypeParamsInjectivelyUsed(ancDecl, 0) {
			fixed[k] = v
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		st := steps[i]
		nextFixed := map[string]bool{}
		for j, bname := range st.baseTPs {
			if bname != "" && fixed[bname] && j < len(st.extArgs) {
				c.collectInvariantlyFixedTypeParams(st.extArgs[j], st.curTPs, nextFixed, true, 0)
			}
		}
		fixed = nextFixed
	}
	for _, tp := range cd.TypeParameters.Nodes {
		if tp.Name() != nil && !fixed[tp.Name().Text()] {
			return false
		}
	}
	return true
}

func (c *hirCompiler) isNonNominalLayout(t string) bool {
	if tsfgScalarTypes[t] || t == "" || t == "unknown" || t == "void" || t == "string" || t == "null" || t == "undefined" || t == "never" {
		return false
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" || td.Kind == "interface" || td.Kind == "value" || td.Kind == "component" || len(c.classTypeSubst[t]) > 0 {
			return true
		}
		return false // nominal non-generic GC class (runtime-checked nominal downcast)
	}
	return isParameterizedContainerOrFn(t) || isKnownBuiltinContainer(t)
}

func isParameterizedContainerOrFn(t string) bool {
	if _, ok := extractIndexableElem(t); ok {
		return true
	}
	for _, wrap := range []string{"Set", "Handle", "UniformBuffer", "Promise", "PromiseLike"} {
		if _, ok := parseGenericTypeArg(t, wrap); ok {
			return true
		}
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "Map"); ok {
		return true
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "ReadonlyMap"); ok {
		return true
	}
	if _, _, ok := parseTwoGenericTypeArgs(t, "Record"); ok {
		return true
	}
	if _, _, isTup := parseTupleOrEmpty(t); isTup {
		return true
	}
	if _, _, ok := parseFnSigType(t); ok {
		return true
	}
	return false
}

func (c *hirCompiler) checkChainedAsScalarCast(arg *tsfgHirExpr, targetType string, sf *ast.SourceFile, node *ast.Node) {
	if arg == nil || targetType == "" || targetType == "unknown" {
		return
	}
	targetScalars := extractScalarMembers(targetType)
	var walk func(e *tsfgHirExpr) bool
	walk = func(e *tsfgHirExpr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "cast":
			if e.Left != nil {
				srcType := e.Left.Type
				if len(targetScalars) > 0 {
					leftScalars := extractScalarMembers(srcType)
					if len(leftScalars) > 0 {
						hasOverlap := false
						for _, ls := range leftScalars {
							if slices.Contains(targetScalars, ls) {
								hasOverlap = true
								break
							}
						}
						if !hasOverlap {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("chained 'as %s' cast cannot launder scalar '%s'; use an explicit conversion call (checked_*/wrap_*/reinterpret_*/to*)", targetType, srcType), sf, node)
							return true
						}
					}
				}
				if !tsfgScalarTypes[targetType] && srcType != "" && srcType != targetType && srcType != "never" {
					// Check disjoint concrete class hierarchies even when targetType or srcType is a union (e.g. `((new A() as Base) as (B | undefined))`)!
					srcParts := splitUnionTopLevel(removeNullishUnion(srcType))
					tgtParts := splitUnionTopLevel(removeNullishUnion(targetType))
					allSrcClasses := len(srcParts) > 0
					var srcClassTDs []*tsfgHirTypeDecl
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
									if c.isSubclassOf(sTD, tTD) || c.isSubclassOf(tTD, sTD) {
										anyRelated = true
										break
									}
								}
							} else {
								for _, sTD := range srcClassTDs {
									if c.typeStructurallyHasShape(sTD, tTD) {
										anyRelated = true
										break
									}
								}
							}
						}
						if hasTgtClass && !anyRelated {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("chained 'as %s' cast cannot convert unrelated class '%s' to '%s'", targetType, srcType, targetType), sf, node)
							return true
						}
					}
					hadErr, captured := c.runSpeculative(func() {
						c.checkAsNonScalarCast(targetType, srcType, sf, node)
					})
					for _, d := range captured {
						c.appendDiag(d)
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

func (c *hirCompiler) lowerTypeCastExpr(typeNode, exprNode *ast.Node, expectedType string, scope *hirScope, sp tsfgHirSpan, node *ast.Node) *tsfgHirExpr {
	fb := scope.fn
	sf := fb.file
	if ast.IsConstTypeReference(typeNode) {
		constInner := exprNode
		for constInner != nil && constInner.Kind == ast.KindParenthesizedExpression {
			constInner = constInner.AsParenthesizedExpression().Expression
		}
		needsHeapArray := false
		var expTupleElems []string
		if expectedType != "" {
			nn := removeNullishUnion(expectedType)
			if nn != "" && nn != "unknown" && nn != "any" {
				if te, _, isTup := parseTupleOrEmpty(nn); isTup {
					expTupleElems = te
				} else if _, ok := extractIndexableElem(nn); ok {
					needsHeapArray = true
				} else if parts := splitUnionTopLevel(nn); len(parts) > 1 {
					hasTupOrTop := false
					hasArr := false
					for _, p := range parts {
						if p == "unknown" || p == "any" {
							hasTupOrTop = true
						} else if _, _, isTup := parseTupleOrEmpty(p); isTup {
							hasTupOrTop = true
						} else if _, ok := extractIndexableElem(p); ok {
							hasArr = true
						}
					}
					if hasArr && !hasTupOrTop {
						needsHeapArray = true
					}
				}
			}
		}
		if constInner != nil && constInner.Kind == ast.KindArrayLiteralExpression && !needsHeapArray {
			al := constInner.AsArrayLiteralExpression()
			args := make([]*tsfgHirExpr, len(al.Elements.Nodes))
			var elemTypes []string
			var dynElemTypes []string
			hasDynSpread := false
			slotIdx := 0
			for i, el := range al.Elements.Nodes {
				elExp := ""
				if el.Kind != ast.KindSpreadElement && !hasDynSpread && slotIdx < len(expTupleElems) {
					elExp = expTupleElems[slotIdx]
				}
				le := c.lowerExpr(el, elExp, scope)
				args[i] = le
				if el.Kind == ast.KindSpreadElement {
					if tupElems, _, isTup := parseTupleOrEmpty(removeNullishUnion(le.Type)); isTup {
						for _, te := range tupElems {
							elemTypes = append(elemTypes, te)
							dynElemTypes = append(dynElemTypes, te)
							slotIdx++
						}
					} else {
						hasDynSpread = true
						for _, se := range spreadElemTypes(le.Type) {
							dynElemTypes = append(dynElemTypes, se)
						}
					}
				} else {
					elemTypes = append(elemTypes, le.Type)
					dynElemTypes = append(dynElemTypes, le.Type)
					slotIdx++
				}
			}
			var res *tsfgHirExpr
			if hasDynSpread {
				elemT := "never"
				if len(dynElemTypes) > 0 {
					elemT = canonicalUnion(dynElemTypes)
				}
				res = &tsfgHirExpr{Kind: "array_lit", Type: "ReadonlyArray<" + elemT + ">", Args: args, Span: sp}
			} else {
				res = &tsfgHirExpr{Kind: "tuple_lit", Type: "ro:[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
			}
			c.makeExprDeepReadonly(res, 0)
			return res
		}
		res := c.lowerExpr(exprNode, expectedType, scope)
		c.makeExprDeepReadonly(res, 0)
		return res
	}
	targetType := c.resolveTypeNode(typeNode, fb.typeSubst, 0)
	targetScalars := extractScalarMembers(targetType)
	innerExpr := exprNode
	for innerExpr != nil && innerExpr.Kind == ast.KindParenthesizedExpression {
		innerExpr = innerExpr.AsParenthesizedExpression().Expression
	}
	// Only contextualize bare numeric literals (`1 as i32`, `1 as (f32 | undefined)`) and empty arrays (`[] as T[]`).
	// NEVER propagate `targetType` into compound expressions (`{ a: {} }`, `[{}]`, `() => {}`, `flag ? {} : {}`),
	// which would silently rewrite empty object literals or void closures into the asserted target type!
	hint := ""
	if isNumericLiteralNode(exprNode) {
		if len(targetScalars) == 1 {
			hint = targetScalars[0]
		} else {
			hint = targetType
		}
	} else if len(targetScalars) == 0 && innerExpr != nil && innerExpr.Kind == ast.KindArrayLiteralExpression {
		al := innerExpr.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) == 0 {
			if _, isArr := parseGenericTypeArg(removeNullishUnion(targetType), "Array"); isArr {
				hint = targetType
			}
		}
	}
	arg := c.lowerExpr(exprNode, hint, scope)
	c.checkAsScalarCast(arg.Type, targetType, sf, node)
	c.checkChainedAsScalarCast(arg, targetType, sf, node)
	if !tsfgScalarTypes[targetType] {
		c.checkAsNonScalarCast(targetType, arg.Type, sf, node)
		c.checkAsReadonlyStripping(c.check.GetTypeAtLocation(exprNode), c.check.GetTypeFromTypeNode(typeNode), sf, node, 0)
	}
	return &tsfgHirExpr{Kind: "cast", Type: targetType, Left: arg, Span: sp}
}

func (c *hirCompiler) checkAsReadonlyStripping(actCT, tgtCT *checker.Type, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.checkAsReadonlyStrippingVisited(actCT, tgtCT, sf, node, depth, map[[2]*checker.Type]bool{})
}

func (c *hirCompiler) checkAsReadonlyStrippingVisited(actCT, tgtCT *checker.Type, sf *ast.SourceFile, node *ast.Node, depth int, visited map[[2]*checker.Type]bool) {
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
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			"'as' cannot strip readonly immutability from a readonly tuple into a mutable tuple or array", sf, node)
		return
	}
	if actIsROArr && (tgtIsMutArr || tgtIsMutTuple) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			"'as' cannot strip readonly immutability from a ReadonlyArray into a mutable array or tuple", sf, node)
		return
	}
	if actCT.Symbol() != nil && tgtCT.Symbol() != nil {
		if actCT.Symbol().Name == "ReadonlyMap" && tgtCT.Symbol().Name == "Map" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				"'as' cannot strip readonly immutability from ReadonlyMap into mutable Map", sf, node)
			return
		}
		if actCT.Symbol().Name == "ReadonlySet" && tgtCT.Symbol().Name == "Set" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				"'as' cannot strip readonly immutability from ReadonlySet into mutable Set", sf, node)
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
			if aTD, tTD := c.typeBySym[c.resolveSymbol(actCT.Symbol())], c.typeBySym[c.resolveSymbol(tgtCT.Symbol())]; aTD != nil && tTD != nil && aTD.Kind == "class" && tTD.Kind == "class" && c.isSubclassOf(tTD, aTD) {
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
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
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

func (c *hirCompiler) typeHasShapeAllowingMethodTearoff(actualTD, expectedTD *tsfgHirTypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	c.ensureTypePopulated(actualTD)
	c.ensureTypePopulated(expectedTD)
	usedMethodForField := false
	for _, f := range expectedTD.Fields {
		if f.Optional {
			continue
		}
		if findFieldIndex(actualTD, f.Name) >= 0 || c.findMethod(actualTD, f.Name, "getter") != nil {
			continue
		}
		if c.isCallableTypeString(f.Type) && c.findMethod(actualTD, f.Name, "method") != nil {
			usedMethodForField = true
			continue
		}
		return false
	}
	return usedMethodForField
}

func (c *hirCompiler) typeStructurallyHasShape(actualTD, expectedTD *tsfgHirTypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	if actualTD.ID == expectedTD.ID {
		return true
	}
	c.ensureTypePopulated(actualTD)
	c.ensureTypePopulated(expectedTD)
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
		if findFieldIndex(actualTD, f.Name) < 0 && c.findMethod(actualTD, f.Name, "getter") == nil {
			return false
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if c.findMethod(actualTD, m.Name, "getter") == nil && findFieldIndex(actualTD, m.Name) < 0 {
				return false
			}
		case "setter":
			if c.findMethod(actualTD, m.Name, "setter") == nil {
				idx := findFieldIndex(actualTD, m.Name)
				if idx < 0 || actualTD.Fields[idx].Readonly {
					return false
				}
			}
		case "method":
			if m.Optional {
				continue
			}
			if am := c.findMethod(actualTD, m.Name, "method"); am != nil {
				if am.Optional {
					return false
				}
			} else {
				found, _, _, _, arms, hasNonCallable, hasNullish, _ := c.resolveCallableMemberField(actualTD, m.Name)
				if !found || hasNonCallable || hasNullish || len(arms) == 0 {
					return false
				}
			}
		case "call_sig":
			if c.findMethod(actualTD, "__call__", "call_sig") == nil {
				return false
			}
		}
	}
	return true
}

func (c *hirCompiler) typesCanOverlapNonScalar(targetType, armType string) bool {
	if targetType == "" || armType == "" || armType == "null" || armType == "undefined" || targetType == "null" || targetType == "undefined" {
		return false
	}
	if targetType == armType {
		return true
	}
	if (targetType == "Function" && c.isCallableTypeString(armType)) || (armType == "Function" && c.isCallableTypeString(targetType)) {
		return true
	}
	if len(extractIndexableElems(targetType)) > 0 && len(extractIndexableElems(armType)) > 0 {
		return true
	}
	if _, ok1 := extractPromiseElem(targetType); ok1 {
		if _, ok2 := extractPromiseElem(armType); ok2 {
			return true
		}
	}
	for _, wrap := range []string{"Array", "ReadonlyArray", "ReadSpan", "Span", "Set", "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike"} {
		if _, ok1 := parseGenericTypeArg(targetType, wrap); ok1 {
			if _, ok2 := parseGenericTypeArg(armType, wrap); ok2 {
				return true
			}
			if aTD := c.typeByID[armType]; aTD != nil {
				return c.builtinHasStructuralShape(targetType, aTD) || c.objectCanSatisfyBuiltin(aTD, targetType)
			}
			return false
		}
	}
	for _, twoWrap := range tsfgTwoArgContainers {
		if _, _, ok1 := parseTwoGenericTypeArgs(targetType, twoWrap); ok1 {
			if _, _, ok2 := parseTwoGenericTypeArgs(armType, twoWrap); ok2 {
				return true
			}
			if twoWrap == "ReadonlyMap" {
				if _, _, ok2 := parseTwoGenericTypeArgs(armType, "Map"); ok2 {
					return true
				}
			}
			if aTD := c.typeByID[armType]; aTD != nil {
				return c.builtinHasStructuralShape(targetType, aTD) || c.objectCanSatisfyBuiltin(aTD, targetType)
			}
			return false
		}
	}
	if t1, _, isTup1 := parseTupleOrEmpty(targetType); isTup1 {
		if t2, _, isTup2 := parseTupleOrEmpty(armType); isTup2 {
			return len(t2) == len(t1)
		}
		if aTD := c.typeByID[armType]; aTD != nil {
			return c.builtinHasStructuralShape(targetType, aTD)
		}
		return false
	}
	if _, _, ok1 := parseFnSigType(targetType); ok1 {
		if _, _, ok2 := parseFnSigType(armType); ok2 {
			return true
		}
		if aTD := c.typeByID[armType]; aTD != nil && c.findMethod(aTD, "__call__", "call_sig") != nil {
			return true
		}
		return false
	}
	if tTD := c.typeByID[targetType]; tTD != nil {
		if aTD := c.typeByID[armType]; aTD != nil {
			return c.typeStructurallyHasShape(aTD, tTD) || c.typeStructurallyHasShape(tTD, aTD)
		}
		if _, _, okFn := parseFnSigType(armType); okFn && c.findMethod(tTD, "__call__", "call_sig") != nil {
			return true
		}
		return c.builtinHasStructuralShape(armType, tTD) || c.objectCanSatisfyBuiltin(tTD, armType)
	}
	if aTD := c.typeByID[armType]; aTD != nil {
		return c.builtinHasStructuralShape(targetType, aTD) || c.objectCanSatisfyBuiltin(aTD, targetType)
	}
	return false
}

func (c *hirCompiler) typeHasAllScalarMembers(actualTD, expectedTD *tsfgHirTypeDecl) bool {
	if actualTD == nil || expectedTD == nil {
		return false
	}
	if actualTD.ID == expectedTD.ID {
		return true
	}
	c.ensureTypePopulated(actualTD)
	c.ensureTypePopulated(expectedTD)
	if c.isSubclassOf(actualTD, expectedTD) {
		return true
	}
	if d1 := c.classDeclByTypeID[expectedTD.ID]; d1 != nil && d1 == c.classDeclByTypeID[actualTD.ID] {
		return true
	}
	for _, f := range expectedTD.Fields {
		// Require ALL fields (including optional scalar AND non-scalar fields) so casting a structural supertype
		// (`{ tag: string }` or `Base`) cannot alias an unboxed scalar slot (`extra: i8` / `Box<i8>.val`) as another type!
		fIdx := findFieldIndex(actualTD, f.Name)
		hasGetter := c.findMethod(actualTD, f.Name, "getter") != nil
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
			if fIdx < 0 && c.findMethod(actualTD, f.Name, "setter") == nil {
				return false
			}
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if c.findMethod(actualTD, m.Name, "getter") == nil && findFieldIndex(actualTD, m.Name) < 0 {
				return false
			}
		case "setter":
			if c.findMethod(actualTD, m.Name, "setter") == nil {
				idx := findFieldIndex(actualTD, m.Name)
				if idx < 0 || actualTD.Fields[idx].Readonly {
					return false
				}
			}
		case "method":
			if m.Optional {
				continue
			}
			if am := c.findMethod(actualTD, m.Name, "method"); am != nil {
				if am.Optional {
					return false
				}
			} else {
				found, _, _, _, arms, hasNonCallable, hasNullish, _ := c.resolveCallableMemberField(actualTD, m.Name)
				if !found || hasNonCallable || hasNullish || len(arms) == 0 {
					return false
				}
			}
		case "call_sig":
			if c.findMethod(actualTD, "__call__", "call_sig") == nil {
				return false
			}
		}
	}
	return true
}

func (c *hirCompiler) isUnsafeScalarDowncast(tp, ap string, depth int) bool {
	if tp == "" || ap == "" || tp == ap || ap == "never" || tp == "null" || tp == "undefined" {
		return false
	}
	if ap == "null" || ap == "undefined" {
		if depth == 0 {
			return false
		}
		if tp == "unknown" || c.isEmptyOrTopObject(tp) || slices.Contains(splitUnionTopLevel(tp), ap) {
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
		if apParts := splitUnionTopLevel(ap); len(apParts) > 1 {
			for _, a := range apParts {
				if c.isUnsafeScalarDowncast(tp, a, depth+1) {
					return true
				}
				if a != tp && a != "never" {
					hadErr, _ := c.runSpeculative(func() {
						c.checkScalarCompatDepth(tp, a, nil, nil, 0)
					})
					if hadErr {
						return true
					}
				}
			}
			return false
		}
		if tpParts := splitUnionTopLevel(tp); len(tpParts) > 1 {
			if slices.Contains(tpParts, ap) {
				return false
			}
			if ap == "unknown" || c.isEmptyOrTopObject(ap) {
				for _, t := range tpParts {
					if c.isUnsafeScalarDowncast(t, ap, depth+1) {
						return true
					}
				}
				return false
			}
			// Concrete `ap` into union `tp`: safe if ANY arm of `tp` safely accepts `ap`.
			for _, t := range tpParts {
				if (t == ap || c.typesCanOverlapNonScalar(t, ap)) && !c.isUnsafeScalarDowncast(t, ap, depth+1) {
					return false
				}
			}
			for _, t := range tpParts {
				if c.isUnsafeScalarDowncast(t, ap, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if depth > 0 && tsfgScalarTypes[tp] && tsfgScalarTypes[ap] && tp != ap && tp != "bool" && ap != "bool" {
		return true
	}
	// 0. Leaf erased/top downcasts: `unknown`, `void`, and empty top `{}`/`Object` cannot downcast into
	// ANY concrete scalar, `string`, container, tuple, function, class, value, component, or non-empty struct/interface
	// (distinct concrete non-erased types like `string` vs `f32` or `IA` vs `IB` remain handled by `checkScalarCompat`,
	// preserving tagged-union narrowing across disjoint concrete arms like `string[] | f32[]` or `IA | IB`).
	if tp != "unknown" && tp != "void" && !c.isEmptyOrTopObject(tp) {
		if ap == "unknown" || ap == "void" || c.isEmptyOrTopObject(ap) {
			return true
		}
		if ap == "Function" && tp != "Function" {
			return true
		}
	}
	if isSyntheticMtp(tp) {
		return ap != tp
	}
	if isSyntheticMtp(ap) {
		return tp != ap && tp != "unknown" && !c.isEmptyOrTopObject(tp)
	}
	// 1. Direct top/erased or missing-member cast into a non-nominal layout
	if c.isNonNominalLayout(tp) {
		if ap == "void" || c.isEmptyOrTopObject(ap) {
			return true
		}
		if (tp == "StringView" || isParameterizedContainerOrFn(tp)) && c.typeByID[ap] != nil {
			_, _, isRec := parseTwoGenericTypeArgs(tp, "Record")
			_, _, isFn := parseFnSigType(tp)
			hasCallSig := isFn && c.findMethod(c.typeByID[ap], "__call__", "call_sig") != nil
			if !isRec && !hasCallSig {
				return true
			}
		}
		if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil {
			if tdT.Kind == "class" && tdA.Kind == "class" && c.isSubclassOf(tdT, tdA) {
				// Sound nominal downcast at depth 0 ONLY when every type param of `Sub<T>` is fixed by `Base<T>`.
				if depth > 0 || !c.allClassTypeParamsFixedByAncestor(tdT, tdA) {
					return true
				}
			} else if tdT.Kind == "class" && len(c.classTypeSubst[tp]) > 0 && (tdA.Kind == "interface" || tdA.Kind == "struct_lit") {
				// Sound generic interface-to-class downcast at depth 0 ONLY when `Sub<T>` declares `implements` fixing all type params!
				if depth > 0 || !c.allClassTypeParamsFixedByInterface(tdT, tdA) {
					return true
				}
			} else if !c.isSubclassOf(tdA, tdT) && !c.typeHasAllScalarMembers(tdA, tdT) {
				return true
			}
		}
	}
	// At depth > 0 (inside containers, tuples, object fields, or function signatures),
	// nominal downcasts (`Base -> Sub` or `Iface -> Impl`) cannot be dynamically checked per element/call!
	if depth > 0 {
		if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil && tdT.ID != tdA.ID {
			if !c.isSubclassOf(tdA, tdT) {
				if c.isSubclassOf(tdT, tdA) {
					return true
				}
				if (tdT.Kind == "class" || tdT.Kind == "value" || tdT.Kind == "component") &&
					(tdA.Kind == "interface" || tdA.Kind == "struct_lit") &&
					(slices.Contains(tdT.Implements, tdA.ID) || c.typeStructurallyHasShape(tdT, tdA)) {
					return true
				}
			}
		}
	}
	// 2. Recursive checks across nested containers, tuples, function signatures, and struct/interface members
	for _, wrap := range tsfgSingleArgContainers {
		if e1, ok1 := parseGenericTypeArg(tp, wrap); ok1 {
			if e2, ok2 := parseGenericTypeArg(ap, wrap); ok2 {
				return c.isUnsafeScalarDowncast(e1, e2, depth+1)
			}
		}
	}
	if e1, ok1 := extractPromiseElem(tp); ok1 {
		if e2, ok2 := extractPromiseElem(ap); ok2 {
			return c.isUnsafeScalarDowncast(e1, e2, depth+1)
		}
	}
	if e1, ok1 := extractIndexableElem(tp); ok1 {
		_, isMutArr := parseGenericTypeArg(tp, "Array")
		_, isMutSpan := parseGenericTypeArg(tp, "Span")
		_, isMutSB := parseGenericTypeArg(tp, "StorageBuffer")
		if (isMutArr || isMutSpan || isMutSB) && isReadOnlyIndexableType(ap) {
			return true
		}
		if e2s := extractIndexableElems(ap); len(e2s) > 0 {
			for _, e2 := range e2s {
				if c.isUnsafeScalarDowncast(e1, e2, depth+1) {
					return true
				}
			}
			return false
		}
	}
	for _, twoWrap := range tsfgTwoArgContainers {
		if k1, v1, ok1 := parseTwoGenericTypeArgs(tp, twoWrap); ok1 {
			if k2, v2, ok2 := parseTwoGenericTypeArgs(ap, twoWrap); ok2 {
				return c.isUnsafeScalarDowncast(k1, k2, depth+1) || c.isUnsafeScalarDowncast(v1, v2, depth+1)
			}
			if twoWrap == "ReadonlyMap" {
				if k2, v2, ok2 := parseTwoGenericTypeArgs(ap, "Map"); ok2 {
					return c.isUnsafeScalarDowncast(k1, k2, depth+1) || c.isUnsafeScalarDowncast(v1, v2, depth+1)
				}
			}
		}
	}
	if _, v1, isRec := parseTwoGenericTypeArgs(tp, "Record"); isRec {
		if tdA := c.typeByID[ap]; tdA != nil {
			c.ensureTypePopulated(tdA)
			for _, f := range tdA.Fields {
				if c.isUnsafeScalarDowncast(v1, f.Type, depth+1) {
					return true
				}
			}
			if ov := c.structLitOpenVal[tdA.ID]; ov != "" {
				if c.isUnsafeScalarDowncast(v1, ov, depth+1) {
					return true
				}
			}
			for _, m := range tdA.Methods {
				if m.Kind == "getter" {
					r := m.ReturnType
					if fn := c.fnByID[m.FunctionID]; fn != nil {
						r = c.ensureFunctionReturnType(fn)
					}
					if r != "" && c.isUnsafeScalarDowncast(v1, r, depth+1) {
						return true
					}
				}
			}
		}
	}
	base1, args1, ok1 := parseSymbolicGenericArgs(tp)
	base2, args2, ok2 := parseSymbolicGenericArgs(ap)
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
				if c.isUnsafeScalarDowncast(args1[i], cmpArgs[i], depth+1) {
					return true
				}
				if c.symbolicDeclParamRequiresInvariance(d1, i) && c.isUnsafeScalarDowncast(cmpArgs[i], args1[i], depth+1) {
					return true
				}
			}
			return false
		}
		if ok1 && !ok2 {
			return true
		}
		return tp != "unknown" && !c.isEmptyOrTopObject(tp)
	}
	if t1, tpRO, isTup1 := parseTupleOrEmpty(tp); isTup1 {
		if t2, apRO, isTup2 := parseTupleOrEmpty(ap); isTup2 && len(t1) == len(t2) {
			if !tpRO && apRO {
				return true
			}
			for i := range t1 {
				if c.isUnsafeScalarDowncast(t1[i], t2[i], depth+1) {
					return true
				}
			}
			return false
		}
		if e2, ok2 := extractIndexableElem(ap); ok2 {
			if !tpRO && isReadOnlyIndexableType(ap) {
				return true
			}
			for _, e1 := range t1 {
				if c.isUnsafeScalarDowncast(e1, e2, depth+1) {
					return true
				}
			}
			return false
		}
	}
	checkFnDowncast := func(p1 []string, r1 string, p2 []string, r2 string) bool {
		fnTypeIncompatible := func(expected, actual string) bool {
			if c.isUnsafeScalarDowncast(expected, actual, depth+1) {
				return true
			}
			hadErr, _ := c.runSpeculative(func() {
				c.checkScalarCompatDepth(expected, actual, nil, nil, depth+1)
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
	if p1, r1, ok1 := parseFnSigType(tp); ok1 {
		if p2, r2, ok2 := parseFnSigType(ap); ok2 {
			return checkFnDowncast(p1, r1, p2, r2)
		}
		if tdA := c.typeByID[ap]; tdA != nil {
			c.ensureTypePopulated(tdA)
			if cs := c.findMethod(tdA, "__call__", "call_sig"); cs != nil {
				ps, rt := c.resolveMethodSlotSig(*cs)
				return checkFnDowncast(p1, r1, ps, rt)
			}
		}
	}
	if tdT := c.typeByID[tp]; tdT != nil {
		if p2, r2, ok2 := parseFnSigType(ap); ok2 {
			c.ensureTypePopulated(tdT)
			if cs := c.findMethod(tdT, "__call__", "call_sig"); cs != nil {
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
				ps, rt := c.resolveMethodSlotSig(*cs)
				return checkFnDowncast(ps, rt, p2, r2)
			}
			return true
		}
	}
	if tdT := c.typeByID[tp]; tdT != nil && isKnownBuiltinContainer(ap) {
		c.ensureTypePopulated(tdT)
		if _, v2, isRec := parseTwoGenericTypeArgs(ap, "Record"); isRec {
			for _, f1 := range tdT.Fields {
				if c.isUnsafeScalarDowncast(f1.Type, v2, depth+1) {
					return true
				}
			}
			for _, m1 := range tdT.Methods {
				if m1.Kind == "getter" {
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.ensureFunctionReturnType(fn1)
					}
					if r1 != "" && c.isUnsafeScalarDowncast(r1, v2, depth+1) {
						return true
					}
				}
			}
		} else {
			for _, f1 := range tdT.Fields {
				if f2Type, _, ok := resolveBuiltinField(ap, f1.Name); ok && f2Type != "" {
					if c.isUnsafeScalarDowncast(f1.Type, f2Type, depth+1) {
						return true
					}
				}
			}
			for _, m1 := range tdT.Methods {
				switch m1.Kind {
				case "getter":
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.ensureFunctionReturnType(fn1)
					}
					if f2Type, _, ok := resolveBuiltinField(ap, m1.Name); ok && r1 != "" && f2Type != "" {
						if c.isUnsafeScalarDowncast(r1, f2Type, depth+1) {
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
					if f2Type, _, ok := resolveBuiltinField(ap, m1.Name); ok && p1 != "" && f2Type != "" {
						if c.isUnsafeScalarDowncast(f2Type, p1, depth+1) {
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
						r1 = c.ensureFunctionReturnType(fn1)
					} else {
						p1, r1 = m1.ParamTypes, m1.ReturnType
					}
					if p2, r2, ok := resolveBuiltinMethodForTarget(ap, m1.Name, p1, r1); ok {
						if checkFnDowncast(p1, r1, p2, r2) {
							return true
						}
						// Builtin container element params (`Set<unknown>.has/add`, `Array<unknown>.push`, `Map<unknown,V>.get/has`)
						// are invariant with respect to erased `unknown` element types.
						for i := 0; i < len(p1) && i < len(p2); i++ {
							if p2[i] != "" && c.isUnsafeScalarDowncast(p1[i], p2[i], depth+1) {
								return true
							}
						}
					}
				}
			}
		}
	}
	if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil {
		c.ensureTypePopulated(tdT)
		c.ensureTypePopulated(tdA)
		for _, f1 := range tdT.Fields {
			f2Type, f2Idx := c.resolveMemberField(tdA.ID, f1.Name)
			hasMember := f2Idx >= 0 || c.findMethod(tdA, f1.Name, "getter") != nil || c.structLitOpenVal[tdA.ID] != ""
			if hasMember && f2Type != "" {
				if c.isUnsafeScalarDowncast(f1.Type, f2Type, depth+1) {
					return true
				}
			}
			if !f1.Readonly {
				if setter := c.findMethod(tdA, f1.Name, "setter"); setter != nil {
					sParam := ""
					if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
						sParam = sFn.Params[1].Type
					} else if len(setter.ParamTypes) > 0 {
						sParam = setter.ParamTypes[0]
					}
					if sParam != "" && c.isUnsafeScalarDowncast(sParam, f1.Type, depth+1) {
						return true
					}
				}
			}
		}
		for _, m1 := range tdT.Methods {
			if m1.Kind == "static_method" || m1.Kind == "static_getter" || m1.Kind == "static_setter" {
				continue
			}
			m2 := c.findMethod(tdA, m1.Name, m1.Kind)
			if m2 == nil {
				if m1.Kind == "getter" {
					r1 := m1.ReturnType
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						r1 = c.ensureFunctionReturnType(fn1)
					}
					f2Type, f2Idx := c.resolveMemberField(tdA.ID, m1.Name)
					if f2Idx >= 0 && r1 != "" && f2Type != "" && c.isUnsafeScalarDowncast(r1, f2Type, depth+1) {
						return true
					}
				} else if m1.Kind == "setter" {
					p1 := ""
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
						p1 = fn1.Params[1].Type
					} else if len(m1.ParamTypes) > 0 {
						p1 = m1.ParamTypes[0]
					}
					f2Type, f2Idx := c.resolveMemberField(tdA.ID, m1.Name)
					if f2Idx >= 0 && p1 != "" && f2Type != "" && c.isUnsafeScalarDowncast(f2Type, p1, depth+1) {
						return true
					}
				} else if m1.Kind == "method" {
					if found, _, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(tdA, m1.Name); found {
						if hasNonCallable || hasUnknown || (!m1.Optional && (hasNullish || len(arms) == 0)) {
							return true
						}
						if len(arms) > 0 {
							p1, r1 := c.resolveMethodSlotSig(m1)
							for _, arm := range arms {
								if len(arm.params) != len(p1) || checkFnDowncast(p1, r1, arm.params, arm.ret) {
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
				r1 = c.ensureFunctionReturnType(fn1)
			} else {
				p1, r1 = m1.ParamTypes, m1.ReturnType
			}
			if fn2 := c.fnByID[m2.FunctionID]; fn2 != nil {
				for i := 1; i < len(fn2.Params); i++ {
					p2 = append(p2, fn2.Params[i].Type)
				}
				r2 = c.ensureFunctionReturnType(fn2)
			} else {
				p2, r2 = m2.ParamTypes, m2.ReturnType
			}
			if len(p2) != len(p1) || checkFnDowncast(p1, r1, p2, r2) {
				return true
			}
		}
		if gms1 := c.collectGenericMethodsOfType(tdT); len(gms1) > 0 {
			isNominalSubDowncast := depth == 0 && tdT.Kind == "class" && tdA.Kind == "class" && c.isSubclassOf(tdT, tdA) && c.allClassTypeParamsFixedByAncestor(tdT, tdA)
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
						if v2, exists := s2[k]; exists && c.isUnsafeScalarDowncast(v1, v2, depth+1) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (c *hirCompiler) typesHaveDisjointLiteralTag(td1, td2 *tsfgHirTypeDecl) bool {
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
		f1Idx := findFieldIndex(td1, fname)
		f2Idx := findFieldIndex(td2, fname)
		if f1Idx < 0 || f2Idx < 0 || td1.Fields[f1Idx].Optional || td2.Fields[f2Idx].Optional {
			continue
		}
		if removeNullishUnion(td1.Fields[f1Idx].Type) != td1.Fields[f1Idx].Type || removeNullishUnion(td2.Fields[f2Idx].Type) != td2.Fields[f2Idx].Type {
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

// isUnsafeSupertypeArmInUnion returns true when an arm `ap` in a union `ap | tp` is a supertype or erased top type
// that can admit arbitrary incompatible scalar values (e.g. `{} | f32[]`, `HasLen | f32[]`, `{ tag: i8 } | { tag: i8; val: f32 }`,
// `{}[] | { a: f32 }[]`, `(() => void) | (() => f32)`) and then launder them via `u as tp`!
func (c *hirCompiler) isUnsafeSupertypeArmInUnion(tp, ap string) bool {
	if !c.isUnsafeScalarDowncast(tp, ap, 0) {
		return false
	}
	if c.isEmptyOrTopObject(ap) {
		return true
	}
	if ap == "Function" && c.isCallableTypeString(tp) {
		return true
	}
	if isParameterizedContainerOrFn(tp) && c.typeByID[ap] != nil && c.builtinHasStructuralShape(tp, c.typeByID[ap]) {
		return true
	}
	if tdT, tdA := c.typeByID[tp], c.typeByID[ap]; tdT != nil && tdA != nil && tdT.ID != tdA.ID {
		if c.typesHaveDisjointLiteralTag(tdT, tdA) {
			return false
		}
		if tdT.Kind == "class" && tdA.Kind == "class" && !c.isSubclassOf(tdT, tdA) && !c.isSubclassOf(tdA, tdT) &&
			(c.classDeclByTypeID[tdT.ID] == nil || c.classDeclByTypeID[tdT.ID] != c.classDeclByTypeID[tdA.ID]) {
			return false
		}
		return c.typeStructurallyHasShape(tdT, tdA) || c.typeStructurallyHasShape(tdA, tdT)
	}
	return c.typesCanOverlapNonScalar(tp, ap)
}

// isTsCovariantSubtype models TypeScript's structural covariance (`Sub[] <: Base[]`,
// `{ readonly a: Sub[] } <: { readonly a: Base[] }`, `ReadSpan<Sub[]> <: ReadSpan<Base[]>`,
// `Set<Sub[]> <: Set<Base[]>`, `Mut<Sub[]> <: Mut<Base[]>`, `[Sub[]] <: [Base[]]`) so
// `isCovariantMutableAlias` can reject arbitrary nested mutable aliases in union `as` casts
// while preserving disjoint tagged-union narrowing (`string[] | f32[] as f32[]`).
func (c *hirCompiler) isTsCovariantSubtype(superT, subT string, depth int) bool {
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
	if subParts := splitUnionTopLevel(subT); len(subParts) > 1 {
		for _, a := range subParts {
			if a == "null" || a == "undefined" {
				if !slices.Contains(splitUnionTopLevel(superT), a) {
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
	if supParts := splitUnionTopLevel(superT); len(supParts) > 1 {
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
		return subT == "Function" || c.isCallableTypeString(subT)
	}
	if tsfgScalarTypes[superT] || tsfgScalarTypes[subT] || superT == "string" || subT == "string" || superT == "void" || subT == "void" {
		return superT == subT
	}
	for _, wrap := range []string{"Array", "ReadonlyArray", "ReadSpan", "Span", "Set", "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike"} {
		if e1, ok1 := parseGenericTypeArg(superT, wrap); ok1 {
			if e2, ok2 := parseGenericTypeArg(subT, wrap); ok2 {
				return c.isTsCovariantSubtype(e1, e2, depth+1)
			}
			if wrap == "Array" || wrap == "ReadonlyArray" || wrap == "ReadSpan" || wrap == "Span" || wrap == "StorageReadBuffer" || wrap == "StorageBuffer" {
				if (wrap == "Array" || wrap == "Span" || wrap == "StorageBuffer") && isReadOnlyIndexableType(subT) {
					return false
				}
				if e2s := extractIndexableElems(subT); len(e2s) > 0 {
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
	for _, twoWrap := range tsfgTwoArgContainers {
		if k1, v1, ok1 := parseTwoGenericTypeArgs(superT, twoWrap); ok1 {
			if k2, v2, ok2 := parseTwoGenericTypeArgs(subT, twoWrap); ok2 {
				return c.isTsCovariantSubtype(k1, k2, depth+1) && c.isTsCovariantSubtype(v1, v2, depth+1)
			}
			if twoWrap == "ReadonlyMap" {
				if k2, v2, ok2 := parseTwoGenericTypeArgs(subT, "Map"); ok2 {
					return c.isTsCovariantSubtype(k1, k2, depth+1) && c.isTsCovariantSubtype(v1, v2, depth+1)
				}
			}
			return false
		}
	}
	if t1, supRO, isTup1 := parseTupleOrEmpty(superT); isTup1 {
		if t2, subRO, isTup2 := parseTupleOrEmpty(subT); isTup2 && len(t1) == len(t2) {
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
	extractMethodSig := func(m tsfgHirMethodSlot) ([]string, string) {
		if fn := c.fnByID[m.FunctionID]; fn != nil {
			var ps []string
			for i := 1; i < len(fn.Params); i++ {
				ps = append(ps, fn.Params[i].Type)
			}
			return ps, c.ensureFunctionReturnType(fn)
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
	if p1, r1, ok1 := parseFnSigType(superT); ok1 {
		if p2, r2, ok2 := parseFnSigType(subT); ok2 {
			return checkFnSub(p1, r1, p2, r2)
		}
		if td2 := c.typeByID[subT]; td2 != nil {
			c.ensureTypePopulated(td2)
			if cs2 := c.findMethod(td2, "__call__", "call_sig"); cs2 != nil {
				p2, r2 := extractMethodSig(*cs2)
				return checkFnSub(p1, r1, p2, r2)
			}
		}
		return false
	}
	if p2, r2, ok2 := parseFnSigType(subT); ok2 {
		if td1 := c.typeByID[superT]; td1 != nil {
			c.ensureTypePopulated(td1)
			if len(td1.Fields) == 0 {
				if cs1 := c.findMethod(td1, "__call__", "call_sig"); cs1 != nil {
					p1, r1 := extractMethodSig(*cs1)
					return checkFnSub(p1, r1, p2, r2)
				}
			}
		}
		return false
	}
	if td1, td2 := c.typeByID[superT], c.typeByID[subT]; td1 != nil && td2 != nil {
		if td1.ID == td2.ID || c.isSubclassOf(td2, td1) {
			return true
		}
		c.ensureTypePopulated(td1)
		c.ensureTypePopulated(td2)
		if !c.typeStructurallyHasShape(td2, td1) {
			return false
		}
		for _, f1 := range td1.Fields {
			f2Type, f2Idx := c.resolveMemberField(td2.ID, f1.Name)
			if f2Idx < 0 {
				if g2 := c.findMethod(td2, f1.Name, "getter"); g2 != nil {
					f2Type = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						f2Type = c.ensureFunctionReturnType(gFn)
					}
				} else if m2 := c.findMethod(td2, f1.Name, "method"); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					f2Type = formatFnSigType(p2, r2)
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
					r1 = c.ensureFunctionReturnType(fn1)
				}
				r2 := ""
				if f2Type, f2Idx := c.resolveMemberField(td2.ID, m1.Name); f2Idx >= 0 {
					r2 = f2Type
				} else if g2 := c.findMethod(td2, m1.Name, "getter"); g2 != nil {
					r2 = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						r2 = c.ensureFunctionReturnType(gFn)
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
				if s2 := c.findMethod(td2, m1.Name, "setter"); s2 != nil {
					ps2, _ := extractMethodSig(*s2)
					if len(ps2) > 0 {
						p2 = ps2[0]
					}
				} else if f2Type, f2Idx := c.resolveMemberField(td2.ID, m1.Name); f2Idx >= 0 && !td2.Fields[f2Idx].Readonly {
					p2 = f2Type
				}
				if p2 == "" || !c.isTsCovariantSubtype(p2, p1[0], depth+1) {
					return false
				}
			case "method", "call_sig":
				p1, r1 := extractMethodSig(m1)
				if m2 := c.findMethod(td2, m1.Name, m1.Kind); m2 != nil {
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
					if found, _, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(td2, m1.Name); found {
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
							if !checkFnSub(p1, r1, arm.params, arm.ret) {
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
func (c *hirCompiler) isCovariantMutableAlias(tp, ap string, sf *ast.SourceFile, node *ast.Node) bool {
	if tp == "" || ap == "" || tp == ap {
		return false
	}
	if !c.isTsCovariantSubtype(tp, ap, 0) {
		return false
	}
	return c.hasNestedMutableInvarianceViolation(tp, ap, sf, node, 0)
}

func (c *hirCompiler) hasNestedMutableInvarianceViolation(tp, ap string, sf *ast.SourceFile, node *ast.Node, depth int) bool {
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
		hadErr, _ := c.runSpeculative(func() {
			c.checkMutableSlotInvariant(exp, act, sf, node, 0)
		})
		return !hadErr
	}
	// Union inside a covariant position (e.g. `{ readonly a: Sub[] | string }` vs `{ readonly a: Base[] | string }`):
	// inspect every overlapping covariant arm pair `(t, a)` with `t != a`.
	tpParts := splitUnionTopLevel(tp)
	apParts := splitUnionTopLevel(ap)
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
	extractMethodSig := func(m tsfgHirMethodSlot) ([]string, string) {
		if fn := c.fnByID[m.FunctionID]; fn != nil {
			var ps []string
			for i := 1; i < len(fn.Params); i++ {
				ps = append(ps, fn.Params[i].Type)
			}
			return ps, c.ensureFunctionReturnType(fn)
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
	if p1, r1, ok1 := parseFnSigType(tp); ok1 {
		if p2, r2, ok2 := parseFnSigType(ap); ok2 {
			return checkFnPair(p1, r1, p2, r2)
		}
		if tdA := c.typeByID[ap]; tdA != nil {
			c.ensureTypePopulated(tdA)
			if cs2 := c.findMethod(tdA, "__call__", "call_sig"); cs2 != nil {
				p2, r2 := extractMethodSig(*cs2)
				return checkFnPair(p1, r1, p2, r2)
			}
		}
		return false
	}
	if p2, r2, ok2 := parseFnSigType(ap); ok2 {
		if tdT := c.typeByID[tp]; tdT != nil {
			c.ensureTypePopulated(tdT)
			if cs1 := c.findMethod(tdT, "__call__", "call_sig"); cs1 != nil {
				p1, r1 := extractMethodSig(*cs1)
				return checkFnPair(p1, r1, p2, r2)
			}
		}
		return false
	}
	// Mutable single-arg containers: element types MUST be invariant!
	for _, wrap := range []string{"Array", "Span", "StorageBuffer", "Set"} {
		if e1, ok1 := parseGenericTypeArg(tp, wrap); ok1 {
			if e2, ok2 := parseGenericTypeArg(ap, wrap); ok2 && e1 != e2 {
				if !probeInvariant(e1, e2) {
					return true
				}
				return c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1)
			}
			if wrap != "Set" {
				if e2s := extractIndexableElems(ap); len(e2s) > 0 {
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
		if e1, ok1 := parseGenericTypeArg(tp, wrap); ok1 {
			if e2, ok2 := parseGenericTypeArg(ap, wrap); ok2 && e1 != e2 {
				return c.hasNestedMutableInvarianceViolation(e1, e2, sf, node, depth+1)
			}
			if wrap == "ReadonlyArray" || wrap == "ReadSpan" || wrap == "StorageReadBuffer" {
				if e2s := extractIndexableElems(ap); len(e2s) > 0 {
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
	if k1, v1, ok1 := parseTwoGenericTypeArgs(tp, "ReadonlyMap"); ok1 {
		if k2, v2, ok2 := parseTwoGenericTypeArgs(ap, "ReadonlyMap"); ok2 {
			return c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1) ||
				c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1)
		}
		if k2, v2, ok2 := parseTwoGenericTypeArgs(ap, "Map"); ok2 {
			return c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1) ||
				c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1)
		}
		return false
	}
	// Mutable two-arg containers (`Map`, `Record`): K and V MUST be invariant!
	for _, twoWrap := range []string{"Map", "Record"} {
		if k1, v1, ok1 := parseTwoGenericTypeArgs(tp, twoWrap); ok1 {
			if k2, v2, ok2 := parseTwoGenericTypeArgs(ap, twoWrap); ok2 {
				if (k1 != k2 && (!probeInvariant(k1, k2) || c.hasNestedMutableInvarianceViolation(k1, k2, sf, node, depth+1))) ||
					(v1 != v2 && (!probeInvariant(v1, v2) || c.hasNestedMutableInvarianceViolation(v1, v2, sf, node, depth+1))) {
					return true
				}
			}
			return false
		}
	}
	// Tuples: mutable tuples require invariant slots; readonly tuples (`ro:[...]`) recurse covariantly!
	if t1, tpRO, isTup1 := parseTupleOrEmpty(tp); isTup1 {
		if t2, apRO, isTup2 := parseTupleOrEmpty(ap); isTup2 && len(t2) == len(t1) {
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
		c.ensureTypePopulated(tdT)
		c.ensureTypePopulated(tdA)
		for _, f1 := range tdT.Fields {
			f2Type, f2Idx := c.resolveMemberField(tdA.ID, f1.Name)
			if f2Idx < 0 {
				if g2 := c.findMethod(tdA, f1.Name, "getter"); g2 != nil {
					f2Type = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						f2Type = c.ensureFunctionReturnType(gFn)
					}
				} else if m2 := c.findMethod(tdA, f1.Name, "method"); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					f2Type = formatFnSigType(p2, r2)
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
					r1 = c.ensureFunctionReturnType(fn1)
				}
				r2 := ""
				if f2Type, f2Idx := c.resolveMemberField(tdA.ID, m1.Name); f2Idx >= 0 {
					r2 = f2Type
				} else if g2 := c.findMethod(tdA, m1.Name, "getter"); g2 != nil {
					r2 = g2.ReturnType
					if gFn := c.fnByID[g2.FunctionID]; gFn != nil {
						r2 = c.ensureFunctionReturnType(gFn)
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
				if s2 := c.findMethod(tdA, m1.Name, "setter"); s2 != nil {
					ps2, _ := extractMethodSig(*s2)
					if len(ps2) > 0 {
						p2 = ps2[0]
					}
				} else if f2Type, f2Idx := c.resolveMemberField(tdA.ID, m1.Name); f2Idx >= 0 {
					p2 = f2Type
				}
				if p2 != "" && p1[0] != p2 && c.hasNestedMutableInvarianceViolation(p2, p1[0], sf, node, depth+1) {
					return true
				}
			case "method", "call_sig":
				p1, r1 := extractMethodSig(m1)
				if m2 := c.findMethod(tdA, m1.Name, m1.Kind); m2 != nil {
					p2, r2 := extractMethodSig(*m2)
					if checkFnPair(p1, r1, p2, r2) {
						return true
					}
				} else if m1.Kind == "method" {
					if found, _, _, _, arms, _, _, _ := c.resolveCallableMemberField(tdA, m1.Name); found {
						for _, arm := range arms {
							if checkFnPair(p1, r1, arm.params, arm.ret) {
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

func astBodyMayMutateThis(body *ast.Node) bool {
	if body == nil {
		return true
	}
	mut := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || mut {
			return
		}
		switch n.Kind {
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && isAssignOp(tokenToOpStr(be.OperatorToken.Kind)) {
				mut = true
				return
			}
		case ast.KindPrefixUnaryExpression:
			op := n.AsPrefixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				mut = true
				return
			}
		case ast.KindPostfixUnaryExpression:
			op := n.AsPostfixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				mut = true
				return
			}
		case ast.KindCallExpression, ast.KindNewExpression, ast.KindDeleteExpression:
			mut = true
			return
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return mut
		})
	}
	walk(body)
	return mut
}

func (c *hirCompiler) getterSlotMayMutateThis(m tsfgHirMethodSlot) bool {
	if m.FunctionID == "" || strings.HasPrefix(m.FunctionID, "extern:") {
		return true
	}
	decl := c.methodDeclByID[m.FunctionID]
	if decl == nil || decl.Body() == nil {
		return true
	}
	return astBodyMayMutateThis(decl.Body())
}

func (c *hirCompiler) arrowFieldMayMutateThis(td *tsfgHirTypeDecl, fieldName string) bool {
	if td == nil {
		return false
	}
	for cur := td; cur != nil; {
		if clsDecl := c.classDeclByTypeID[cur.ID]; clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration {
			if cd := clsDecl.AsClassDeclaration(); cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m != nil && m.Kind == ast.KindPropertyDeclaration && !hasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if pname, ok := safePropNameText(pd.Name()); ok && classMemberKey(clsDecl, pname) == fieldName {
							init := pd.Initializer
							for init != nil && init.Kind == ast.KindParenthesizedExpression {
								init = init.AsParenthesizedExpression().Expression
							}
							if init == nil {
								return true
							}
							if init.Kind == ast.KindArrowFunction {
								return astBodyMayMutateThis(init.AsArrowFunction().Body)
							}
							if init.Kind == ast.KindFunctionExpression {
								return astBodyMayMutateThis(init.AsFunctionExpression().Body)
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

func (c *hirCompiler) typeHasDeepMutableSurface(ty string, depth int, visited map[string]bool) bool {
	if ty == "" || depth > 12 {
		return false
	}
	if tsfgScalarTypes[ty] || ty == "string" || ty == "void" || ty == "null" || ty == "undefined" || ty == "never" || ty == "StringView" {
		return false
	}
	if _, ok := parseGenericTypeArg(ty, "Handle"); ok {
		return false
	}
	if parts := splitUnionTopLevel(ty); len(parts) > 1 {
		for _, p := range parts {
			if c.typeHasDeepMutableSurface(p, depth+1, visited) {
				return true
			}
		}
		return false
	}
	if _, ok := parseGenericTypeArg(ty, "Array"); ok {
		return true
	}
	if _, ok := parseGenericTypeArg(ty, "Span"); ok {
		return true
	}
	if _, ok := parseGenericTypeArg(ty, "StorageBuffer"); ok {
		return true
	}
	if _, _, ok := parseTwoGenericTypeArgs(ty, "Map"); ok {
		return true
	}
	if _, ok := parseGenericTypeArg(ty, "Set"); ok {
		return true
	}
	if el, ok := parseGenericTypeArg(ty, "ReadonlyArray"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if el, ok := parseGenericTypeArg(ty, "ReadSpan"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if el, ok := parseGenericTypeArg(ty, "StorageReadBuffer"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if k, v, ok := parseTwoGenericTypeArgs(ty, "ReadonlyMap"); ok {
		return c.typeHasDeepMutableSurface(k, depth+1, visited) || c.typeHasDeepMutableSurface(v, depth+1, visited)
	}
	if el, ok := parseGenericTypeArg(ty, "ReadonlySet"); ok {
		return c.typeHasDeepMutableSurface(el, depth+1, visited)
	}
	if elems, isRO, isTup := parseTupleOrEmpty(ty); isTup {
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
	if c.typeHasMutableSurfaceOrMethods(td) {
		return true
	}
	for _, f := range td.Fields {
		if c.typeHasDeepMutableSurface(f.Type, depth+1, visited) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) typeHasMutableSurfaceOrMethods(td *tsfgHirTypeDecl) bool {
	if td == nil {
		return false
	}
	c.ensureTypePopulated(td)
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
func (c *hirCompiler) hasPolymorphicMutableRisk(srcTD, dstTD *tsfgHirTypeDecl) bool {
	if dstTD == nil {
		return false
	}
	c.ensureTypePopulated(dstTD)
	// 1. Concrete base class targets allow nominal downcasts (`b as Sub`) and virtual getter dispatch to subclasses.
	if dstTD.Kind == "class" {
		for _, cand := range c.types {
			if cand == nil || cand.ID == dstTD.ID || strings.HasPrefix(cand.ID, "ro:") || cand.Kind != "class" {
				continue
			}
			if c.isSubclassOf(cand, dstTD) && c.typeHasMutableSurfaceOrMethods(cand) {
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
			exposed = append(exposed, exposedProp{name: f.Name, isCallable: c.isCallableTypeString(f.Type)})
		}
		for _, m := range dstTD.Methods {
			if m.Kind == "getter" {
				exposed = append(exposed, exposedProp{name: m.Name, isCallable: c.isCallableTypeString(m.ReturnType)})
			}
		}
		if len(exposed) == 0 {
			return false
		}
		candMutatesExposed := func(cand *tsfgHirTypeDecl) bool {
			if cand == nil {
				return false
			}
			c.ensureTypePopulated(cand)
			for _, ep := range exposed {
				if g := c.findMethod(cand, ep.name, "getter"); g != nil && c.getterSlotMayMutateThis(*g) {
					return true
				}
				if ep.isCallable && c.arrowFieldMayMutateThis(cand, ep.name) {
					return true
				}
			}
			// If `dstTD` itself carries a deep mutable surface (e.g. `interface InvArr<T> { readonly arr: T[] }`)
			// so downcasting `dstTD as Cand` is permitted for non-readonly callers, reject stripping Readonly<>
			// into `dstTD` whenever concrete `cand` can be downcast and exposes mutable fields/methods!
			if cand.Kind == "class" && c.typeHasDeepMutableSurface(dstTD.ID, 0, map[string]bool{}) && c.typeStructurallyHasShape(cand, dstTD) {
				allDstFieldsROOnCand := true
				for _, df := range dstTD.Fields {
					if _, fIdx := c.resolveMemberField(cand.ID, df.Name); fIdx >= 0 && fIdx < len(cand.Fields) && !cand.Fields[fIdx].Readonly {
						allDstFieldsROOnCand = false
						break
					}
				}
				if allDstFieldsROOnCand && (c.typeHasMutableSurfaceOrMethods(cand) || (srcTD != nil && strings.HasPrefix(srcTD.ID, "ro:deep:") && c.typeHasDeepMutableSurface(cand.ID, 0, map[string]bool{}))) {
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
			for _, cand := range c.types {
				if cand == nil || cand.ID == baseTD.ID || strings.HasPrefix(cand.ID, "ro:") {
					continue
				}
				if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" {
					continue
				}
				if baseTD.Kind == "class" {
					if c.isSubclassOf(cand, baseTD) && candMutatesExposed(cand) {
						return true
					}
				} else if (baseTD.Kind == "interface" || baseTD.Kind == "struct_lit") && c.typeStructurallyHasShape(cand, baseTD) {
					if candMutatesExposed(cand) {
						return true
					}
				}
			}
			return false
		}
		for _, cand := range c.types {
			if cand == nil || cand.ID == dstTD.ID || strings.HasPrefix(cand.ID, "ro:") {
				continue
			}
			if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" {
				continue
			}
			if c.typeStructurallyHasShape(cand, dstTD) && candMutatesExposed(cand) {
				return true
			}
		}
	}
	return false
}

func (c *hirCompiler) stripsReadonlyGuardedMembers(srcTD, dstTD *tsfgHirTypeDecl) bool {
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
		if fIdx := findFieldIndex(dstTD, name); fIdx >= 0 && !dstTD.Fields[fIdx].Readonly {
			return true
		}
		if c.findMethod(dstTD, name, "method") != nil || c.findMethod(dstTD, name, "setter") != nil {
			return true
		}
	}
	return false
}

func (c *hirCompiler) isReadonlyEscalationArm(tp, ap string) bool {
	return c.isReadonlyEscalationArmDepth(tp, ap, 0)
}

func (c *hirCompiler) isReadonlyEscalationArmDepth(tp, ap string, depth int) bool {
	if depth > 8 {
		return false
	}
	tdT, tdA := c.typeByID[tp], c.typeByID[ap]
	if tdT == nil || tdA == nil || tdT.ID == tdA.ID {
		return false
	}
	c.ensureTypePopulated(tdT)
	c.ensureTypePopulated(tdA)
	if !c.typeStructurallyHasShape(tdA, tdT) && !c.typeStructurallyHasShape(tdT, tdA) {
		return false
	}
	if c.readonlyViewBase[tdA.ID] != "" && !strings.HasPrefix(tdT.ID, "ro:") && c.readonlyViewBase[tdT.ID] == "" && (c.typeHasMutableSurfaceOrMethods(tdT) || (strings.HasPrefix(tdA.ID, "ro:deep:") && c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{})) || c.hasPolymorphicMutableRisk(tdA, tdT)) {
		return true
	}
	if (tdA.Kind == "interface" || tdA.Kind == "struct_lit") && !c.typeHasMutableSurfaceOrMethods(tdA) &&
		!c.typeHasDeepMutableSurface(tdA.ID, 0, map[string]bool{}) &&
		!strings.HasPrefix(tdT.ID, "ro:") && c.readonlyViewBase[tdT.ID] == "" &&
		(c.typeHasMutableSurfaceOrMethods(tdT) || c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{}) || c.hasPolymorphicMutableRisk(tdA, tdT)) {
		return true
	}
	if c.stripsReadonlyGuardedMembers(tdA, tdT) {
		return true
	}
	for _, fT := range tdT.Fields {
		if fAIdx := findFieldIndex(tdA, fT.Name); fAIdx >= 0 {
			if !fT.Readonly && tdA.Fields[fAIdx].Readonly {
				return true
			}
			if tdA.Fields[fAIdx].Type != fT.Type && c.isReadonlyEscalationArmDepth(fT.Type, tdA.Fields[fAIdx].Type, depth+1) {
				return true
			}
		} else if !fT.Readonly && c.findMethod(tdA, fT.Name, "getter") != nil && c.findMethod(tdA, fT.Name, "setter") == nil {
			return true
		}
	}
	for _, mT := range tdT.Methods {
		if mT.Kind != "setter" {
			continue
		}
		if c.findMethod(tdA, mT.Name, "setter") == nil {
			if fAIdx := findFieldIndex(tdA, mT.Name); fAIdx >= 0 {
				if tdA.Fields[fAIdx].Readonly {
					return true
				}
			} else if c.findMethod(tdA, mT.Name, "getter") != nil {
				return true
			}
		}
	}
	return false
}

func (c *hirCompiler) checkAsNonScalarCast(targetType, actual string, sf *ast.SourceFile, node *ast.Node) {
	if targetType == "" || actual == "" || targetType == actual || actual == "never" {
		return
	}
	// Non-escaping ReadSpan<T> / Span<T> can NEVER be cast or erased into a non-span type (`unknown`, `{}`, etc.).
	if spanTypeHasAny(actual) && targetType != "never" && !spanTypeHasAny(targetType) {
		c.addError("r01-span-escape", "r01-spans", "semantic",
			fmt.Sprintf("'as %s' cannot widen or erase non-escaping borrow type '%s'", targetType, actual), sf, node)
		return
	}
	if targetType == "never" {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'as never' cannot cast '%s' to 'never'", actual), sf, node)
		return
	}
	tgtParts := splitUnionTopLevel(targetType)
	actParts := splitUnionTopLevel(actual)
	// Pure scalar cast into a non-scalar union with no matching scalar arm (`(x: i8) as (Object | string)`):
	// reject implicit scalar boxing!
	if len(actParts) == 1 && tsfgScalarTypes[actual] && !slices.Contains(tgtParts, actual) {
		c.checkScalarCompat(targetType, actual, sf, node)
		return
	}
	if len(tgtParts) == 1 && len(actParts) == 1 {
		if c.readonlyViewBase[actual] != "" && !strings.HasPrefix(targetType, "ro:") && c.readonlyViewBase[targetType] == "" {
			if tdT := c.typeByID[targetType]; tdT != nil && (c.typeHasMutableSurfaceOrMethods(tdT) || (strings.HasPrefix(actual, "ro:deep:") && c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{})) || c.hasPolymorphicMutableRisk(c.typeByID[actual], tdT)) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot strip Readonly<> protection from '%s'", tdT.Name, actual), sf, node)
				return
			}
		}
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil && c.stripsReadonlyGuardedMembers(tdA, tdT) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot strip Readonly<> member protection from '%s'", tdT.Name, actual), sf, node)
			return
		}
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil &&
			(tdA.Kind == "interface" || tdA.Kind == "struct_lit") && !c.typeHasMutableSurfaceOrMethods(tdA) &&
			!c.typeHasDeepMutableSurface(tdA.ID, 0, map[string]bool{}) &&
			!strings.HasPrefix(targetType, "ro:") && c.readonlyViewBase[targetType] == "" &&
			(c.typeHasMutableSurfaceOrMethods(tdT) || c.typeHasDeepMutableSurface(tdT.ID, 0, map[string]bool{}) || c.hasPolymorphicMutableRisk(tdA, tdT)) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot escalate deeply-readonly structural view '%s' into mutable type '%s'", tdT.Name, tdA.Name, tdT.Name), sf, node)
			return
		}
		if c.isUnsafeScalarDowncast(targetType, actual, 0) {
			displayTarget := targetType
			if tdT := c.typeByID[targetType]; tdT != nil && tdT.Name != "" {
				displayTarget = tdT.Name
			}
			if actual == "unknown" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast 'unknown' to '%s'; narrow with 'instanceof %s' or a type guard first", displayTarget, displayTarget, displayTarget), sf, node)
			} else {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast '%s' into layout '%s' without matching members", displayTarget, actual, displayTarget), sf, node)
			}
			return
		}
		// Valid runtime-checked nominal class downcast (`Base as Sub` or `NonEmptyIface as Impl`):
		// check compatibility of all shared members (present on `tdA`) without rejecting `Sub`'s own extra subclass fields!
		if tdT, tdA := c.typeByID[targetType], c.typeByID[actual]; tdT != nil && tdA != nil && tdT.Kind == "class" && !c.isEmptyOrTopObject(actual) && (c.isSubclassOf(tdT, tdA) || c.typeStructurallyHasShape(tdT, tdA)) {
			c.ensureTypePopulated(tdT)
			c.ensureTypePopulated(tdA)
			for _, fA := range tdA.Fields {
				if fT, fIdx := c.resolveMemberField(tdT.ID, fA.Name); fIdx >= 0 && fT != "" {
					if !tdT.Fields[fIdx].Readonly {
						if fA.Readonly {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("readonly field '%s.%s' cannot be cast to mutable field '%s.%s'", tdA.Name, fA.Name, tdT.Name, fA.Name), sf, node)
						} else {
							c.checkMutableSlotInvariant(fT, fA.Type, sf, node, 0)
						}
					} else {
						c.checkScalarCompat(fT, fA.Type, sf, node)
					}
				} else if gT := c.findMethod(tdT, fA.Name, "getter"); gT != nil {
					rT := gT.ReturnType
					if fnT := c.fnByID[gT.FunctionID]; fnT != nil {
						rT = c.ensureFunctionReturnType(fnT)
					}
					if rT != "" {
						c.checkScalarCompat(rT, fA.Type, sf, node)
					}
				} else if mT := c.findMethod(tdT, fA.Name, "method"); mT != nil {
					arms, hasNonCallable, hasNullish, hasUnknown := c.extractCallableArms(fA.Type)
					if (!mT.Optional && (hasNullish || len(arms) == 0)) || hasNonCallable || hasUnknown {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("property '%s.%s' of type '%s' cannot be cast to method '%s.%s'", tdA.Name, fA.Name, fA.Type, tdT.Name, mT.Name), sf, node)
					} else {
						pT, rT := c.resolveMethodSlotSig(*mT)
						for _, arm := range arms {
							c.checkMethodSlotSigCompat(pT, rT, arm.params, arm.ret, tdT.Name+"."+mT.Name, tdA.Name+"."+fA.Name, sf, node, 0)
						}
					}
				}
				if !fA.Readonly {
					if sT := c.findMethod(tdT, fA.Name, "setter"); sT != nil {
						sParam := ""
						if sFn := c.fnByID[sT.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							sParam = sFn.Params[1].Type
						} else if len(sT.ParamTypes) > 0 {
							sParam = sT.ParamTypes[0]
						}
						if sParam != "" && sParam != "unknown" {
							c.checkScalarCompat(sParam, fA.Type, sf, node)
						}
					}
				}
			}
			for _, mA := range tdA.Methods {
				if mA.Kind == "static_method" || mA.Kind == "static_getter" || mA.Kind == "static_setter" {
					continue
				}
				if mT := c.findMethod(tdT, mA.Name, mA.Kind); mT != nil {
					if mA.Kind == "method" && !mT.Optional && mA.Optional {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("optional method '%s.%s' cannot be cast to required method '%s.%s'", tdA.Name, mA.Name, tdT.Name, mT.Name), sf, node)
					}
					var pT, pA []string
					var rT, rA string
					if fnT := c.fnByID[mT.FunctionID]; fnT != nil {
						for i := 1; i < len(fnT.Params); i++ {
							pT = append(pT, fnT.Params[i].Type)
						}
						rT = c.ensureFunctionReturnType(fnT)
					} else {
						pT, rT = mT.ParamTypes, mT.ReturnType
					}
					if fnA := c.fnByID[mA.FunctionID]; fnA != nil {
						for i := 1; i < len(fnA.Params); i++ {
							pA = append(pA, fnA.Params[i].Type)
						}
						rA = c.ensureFunctionReturnType(fnA)
					} else {
						pA, rA = mA.ParamTypes, mA.ReturnType
					}
					c.checkFnSigCompat(pT, rT, pA, rA, tdT.Name+"."+mT.Name, tdA.Name+"."+mA.Name, sf, node, 0)
				} else if mA.Kind == "getter" {
					rA := mA.ReturnType
					if fnA := c.fnByID[mA.FunctionID]; fnA != nil {
						rA = c.ensureFunctionReturnType(fnA)
					}
					if fT, fIdx := c.resolveMemberField(tdT.ID, mA.Name); fIdx >= 0 && fT != "" && rA != "" {
						if !tdT.Fields[fIdx].Readonly && c.findMethod(tdA, mA.Name, "setter") == nil {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("getter-only property '%s.%s' without a setter cannot be cast to mutable field '%s.%s'", tdA.Name, mA.Name, tdT.Name, mA.Name), sf, node)
						} else {
							c.checkScalarCompat(fT, rA, sf, node)
						}
					} else if mT := c.findMethod(tdT, mA.Name, "method"); mT != nil {
						arms, hasNonCallable, hasNullish, hasUnknown := c.extractCallableArms(rA)
						if (!mT.Optional && (hasNullish || len(arms) == 0)) || hasNonCallable || hasUnknown {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("getter '%s.%s' of type '%s' cannot be cast to method '%s.%s'", tdA.Name, mA.Name, rA, tdT.Name, mT.Name), sf, node)
						} else {
							pT, rT := c.resolveMethodSlotSig(*mT)
							for _, arm := range arms {
								c.checkMethodSlotSigCompat(pT, rT, arm.params, arm.ret, tdT.Name+"."+mT.Name, tdA.Name+"."+mA.Name, sf, node, 0)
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
					if fT, fIdx := c.resolveMemberField(tdT.ID, mA.Name); fIdx >= 0 && fT != "" && pA != "" {
						c.checkScalarCompat(fT, pA, sf, node)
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
								c.checkScalarCompat(v1, v2, sf, node)
							}
						}
					}
				}
			}
			return
		}
		c.checkScalarCompat(targetType, actual, sf, node)
		return
	}
	// Consistent union `as` narrowing for non-scalar targets: reject unchecked nullish stripping (`Box | null as Box`)
	// and unnarrowed scalar+ref downcasts (`i8 | Box as Box`) symmetrically with `checkAsScalarCast`.
	if len(actParts) > 1 {
		for _, ap := range actParts {
			if (ap == "null" || ap == "undefined") && !slices.Contains(tgtParts, ap) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot strip nullish arm '%s' from '%s' with 'as'; narrow first or use '!'", targetType, ap, actual), sf, node)
				return
			}
			if tsfgScalarTypes[ap] && !slices.Contains(tgtParts, ap) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot cast union '%s' containing scalar arm '%s' to '%s'; narrow first with typeof", targetType, actual, ap, targetType), sf, node)
				return
			}
		}
	}
	for _, tp := range tgtParts {
		if tp == "null" || tp == "undefined" || tsfgScalarTypes[tp] {
			continue
		}
		if slices.Contains(actParts, tp) {
			// Even when `tp` is already in `actParts`, reject if ANY other arm `ap` in `actParts` is an erased top/supertype
			// or a covariant mutable-container/tuple/field alias (`Sub[] | Base[] as Base[]`, `i8[] | (i8|string)[] as (i8|string)[]`).
			for _, ap := range actParts {
				if ap == tp || ap == "null" || ap == "undefined" || tsfgScalarTypes[ap] {
					continue
				}
				if c.isUnsafeSupertypeArmInUnion(tp, ap) || c.isCovariantMutableAlias(tp, ap, sf, node) || c.isReadonlyEscalationArm(tp, ap) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot narrow union '%s' containing incompatible/mutable-alias arm '%s' into layout '%s'", targetType, actual, ap, tp), sf, node)
					break
				}
			}
			continue
		}
		var firstFailDiags []tsfgHirDiagnostic
		triedAny := false
		matchedAny := false
		sawErasedArm := false
		unsafeSuperArm := ""
		for _, ap := range actParts {
			if ap == "null" || ap == "undefined" || tsfgScalarTypes[ap] {
				continue
			}
			if c.isUnsafeScalarDowncast(tp, ap, 0) {
				sawErasedArm = true
				if unsafeSuperArm == "" && c.isUnsafeSupertypeArmInUnion(tp, ap) {
					unsafeSuperArm = ap
				}
				continue
			}
			if unsafeSuperArm == "" && (c.isCovariantMutableAlias(tp, ap, sf, node) || c.isReadonlyEscalationArm(tp, ap)) {
				unsafeSuperArm = ap
			}
			if !c.typesCanOverlapNonScalar(tp, ap) {
				continue
			}
			triedAny = true
			hadErr, captured := c.runSpeculative(func() {
				c.checkAsNonScalarCast(tp, ap, sf, node)
			})
			if !hadErr {
				matchedAny = true
			} else if firstFailDiags == nil {
				firstFailDiags = captured
			}
		}
		if unsafeSuperArm != "" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot narrow union '%s' containing erased/supertype arm '%s' into scalar-bearing layout '%s'", targetType, actual, unsafeSuperArm, tp), sf, node)
		} else if triedAny && !matchedAny && len(firstFailDiags) > 0 {
			for _, d := range firstFailDiags {
				c.appendDiag(d)
			}
		} else if !matchedAny && sawErasedArm {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot cast erased/structural union '%s' into scalar-bearing layout '%s'", targetType, actual, tp), sf, node)
		}
	}
}

func (c *hirCompiler) checkAsScalarCast(actual, targetType string, sf *ast.SourceFile, node *ast.Node) {
	if actual == "" || targetType == "" || actual == targetType || actual == "never" {
		return
	}
	targetScalars := extractScalarMembers(targetType)
	if len(targetScalars) == 0 {
		return
	}
	if actual == "unknown" || c.isTopOrAllOptionalObject(actual) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'as %s' cannot convert '%s' to fixed-width scalar target '%s'; use an explicit conversion call", targetType, actual, targetType), sf, node)
		return
	}
	if tsfgScalarTypes[actual] {
		if !slices.Contains(targetScalars, actual) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'as %s' cannot convert '%s' to fixed-width scalar target '%s'; use an explicit conversion call (checked_*/wrap_*/reinterpret_*/to*)", targetType, actual, targetType), sf, node)
		}
		return
	}
	targetParts := splitUnionTopLevel(targetType)
	var nonScalarNonNullTargets []string
	for _, tp := range targetParts {
		if tp != "null" && tp != "undefined" && !tsfgScalarTypes[tp] {
			nonScalarNonNullTargets = append(nonScalarNonNullTargets, tp)
		}
	}
	// Union actual: EVERY arm of `actual` (scalar, nullish, or non-scalar) must be safely represented in `targetType`.
	// Rejects `(i8 | f32) as (i8 | string)`, `(i8 | f32) as (i8 | Box)`, `(i8 | string) as (i8 | f32)`,
	// `(i8 | f32) as i8`, `(i8 | string) as i8`, and `string | undefined as (i8 | undefined)`.
	if actParts := splitUnionTopLevel(actual); len(actParts) > 1 {
		for _, p := range actParts {
			if p == "unknown" || c.isTopOrAllOptionalObject(p) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("'as %s' cannot convert union '%s' containing top/empty type '%s' to fixed-width scalar target '%s'", targetType, actual, p, targetType), sf, node)
				return
			}
			if tsfgScalarTypes[p] {
				if !slices.Contains(targetScalars, p) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot convert union '%s' containing distinct scalar '%s' to fixed-width scalar target '%s'; narrow first then use an explicit conversion call", targetType, actual, p, targetType), sf, node)
					return
				}
				continue
			}
			if p == "null" || p == "undefined" {
				if !slices.Contains(targetParts, p) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("'as %s' cannot strip nullish arm '%s' from '%s' with 'as'; narrow first or use '!'", targetType, p, actual), sf, node)
					return
				}
				continue
			}
			armOK := slices.Contains(targetParts, p)
			if !armOK {
				for _, tp := range nonScalarNonNullTargets {
					if c.typesCanOverlapNonScalar(tp, p) && !c.isUnsafeScalarDowncast(tp, p, 0) {
						armOK = true
						break
					}
				}
			}
			if !armOK {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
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
		if c.typesCanOverlapNonScalar(tp, actual) {
			return
		}
	}
	c.addError("r01-d-scalar-type", "r01-conversions", "types",
		fmt.Sprintf("'as %s' cannot convert non-scalar type '%s' to fixed-width scalar target '%s'; use an explicit conversion call", targetType, actual, targetType), sf, node)
}

