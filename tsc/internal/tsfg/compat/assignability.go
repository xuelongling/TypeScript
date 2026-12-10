// SPDX-License-Identifier: Apache-2.0
// Fixed-width scalar assignability, mutable slot invariance, generic method & builtin compatibility.
package compat

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) CheckScalarCompat(expected, actual string, sf *ast.SourceFile, node *ast.Node) {
	c.CheckScalarCompatDepth(expected, actual, sf, node, 0)
}

func (c *Checker) CheckScalarCompatDepth(expected, actual string, sf *ast.SourceFile, node *ast.Node, depth int) {
	if expected == "" || actual == "" || expected == actual {
		return
	}
	prevFallback := c.compatFallbackNode
	if node != nil && (sf == nil || ast.GetSourceFileOfNode(node) == sf) {
		c.compatFallbackNode = node
	}
	defer func() { c.compatFallbackNode = prevFallback }()
	// Non-escaping ScratchArena / ScratchSpan<T> / ReadScratchSpan<T> can NEVER be widened or erased into a non-scratch type.
	if c.CheckVecScratchBinaryErasure(expected, actual, sf, node) {
		return
	}
	// Non-escaping ReadSpan<T> / Span<T> can NEVER be widened or erased into a non-span type (`unknown`, `{}`, etc.).
	if types.SpanTypeHasAny(actual) && expected != "never" && !types.SpanTypeHasAny(expected) {
		c.host.AddError("r01-span-escape", "r01-spans", "semantic",
			fmt.Sprintf("non-escaping borrow type '%s' cannot be widened to non-span type '%s'", actual, expected), sf, node)
		return
	}
	if expected == "never" && actual != "never" {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to 'never'", actual), sf, node)
		return
	}
	if expected == "unknown" {
		return
	}
	if actual == "unknown" {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot implicitly convert 'unknown' to '%s'", expected), sf, node)
		return
	}
	sfName := ""
	if sf != nil {
		sfName = sf.FileName()
	}
	if c.host.DiagBufferFullForFile(sfName) {
		return
	}
	if depth > 64 {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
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
	if prelude.ScalarTypes[expected] && prelude.ScalarTypes[actual] {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("implicit scalar conversion from '%s' to '%s' is forbidden; use an explicit conversion call", actual, expected), sf, node)
		return
	}
	if prelude.ScalarTypes[expected] && actual != "never" && !IsSyntheticMtp(actual) && len(types.SplitUnionTopLevel(actual)) == 1 {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to fixed-width scalar '%s'", actual, expected), sf, node)
		return
	}
	if (actual == "null" || actual == "undefined") && expected != "unknown" && !(actual == "undefined" && expected == "void") && !slices.Contains(types.SplitUnionTopLevel(expected), actual) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign nullish type '%s' to non-nullish type '%s'", actual, expected), sf, node)
		return
	}
	if (expected == "null" || expected == "undefined") && actual != "never" && !IsSyntheticMtp(actual) && actual != expected {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to '%s'", actual, expected), sf, node)
		return
	}
	// 2. Top-level union actual containing scalar or nullish members (e.g. `i32 | undefined` assigned to `f32 | undefined` or `f32`)
	if actParts := types.SplitUnionTopLevel(actual); len(actParts) > 1 {
		expParts := types.SplitUnionTopLevel(expected)
		for _, ap := range actParts {
			if ap == "null" || ap == "undefined" {
				if expected == "unknown" || (ap == "undefined" && expected == "void") || slices.Contains(expParts, ap) {
					continue
				}
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot assign potentially nullish type '%s' to non-nullish type '%s'", actual, expected), sf, node)
				continue
			}
			c.CheckScalarCompatDepth(expected, ap, sf, node, depth+1)
		}
		return
	}
	// 3. Top-level union expectation containing scalar members (e.g. `f32 | undefined` assigned `i32`)
	if expParts := types.SplitUnionTopLevel(expected); len(expParts) > 1 {
		if slices.Contains(expParts, actual) {
			return
		}
		if prelude.ScalarTypes[actual] {
			for _, p := range expParts {
				if prelude.ScalarTypes[p] {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("implicit scalar conversion from '%s' to union '%s' is forbidden; use an explicit conversion call", actual, expected), sf, node)
					return
				}
			}
			for _, p := range expParts {
				if c.typeByID[p] != nil {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("implicit boxing of fixed-width scalar '%s' into object/interface union '%s' is forbidden", actual, expected), sf, node)
					return
				}
			}
		}
		nonNullExp := types.RemoveNullishUnion(expected)
		if nonNullExp != expected && len(types.SplitUnionTopLevel(nonNullExp)) == 1 {
			c.CheckScalarCompatDepth(nonNullExp, actual, sf, node, depth+1)
			return
		}
		// Speculatively check all structurally matching union arms so `IA | IB = new SB()` succeeds
		// whenever ANY arm in `expParts` is fully compatible, reporting errors ONLY if zero arms match!
		var firstFailDiags []schema.Diagnostic
		triedAny := false
		hasTopArm := false
		for _, p := range expParts {
			if p == "unknown" || c.IsEmptyOrTopObject(p) {
				hasTopArm = true
			}
			if p == "null" || p == "undefined" || prelude.ScalarTypes[p] || p == "string" {
				continue
			}
			matched := false
			if m, handled := c.IsVecScratchBinaryUnionArmMatch(p, actual); handled {
				matched = m
			} else {
				for _, wrap := range types.SingleArgContainers {
					if _, ok1 := types.ParseGenericArg(p, wrap); ok1 {
						if _, ok2 := types.ParseGenericArg(actual, wrap); ok2 {
							matched = true
							break
						}
					}
				}
				if !matched {
					if _, ok1 := types.ExtractPromiseElem(p); ok1 {
						if _, ok2 := types.ExtractPromiseElem(actual); ok2 {
							matched = true
						}
					}
				}
				if !matched {
					if _, ok1 := types.ExtractIndexableElem(p); ok1 {
						if _, _, isTup2 := types.ParseTupleOrEmpty(actual); isTup2 || len(types.ExtractIndexableElems(actual)) > 0 {
							matched = true
						}
					}
				}
			}
			if !matched {
				if _, _, isTup1 := types.ParseTupleOrEmpty(p); isTup1 {
					if _, _, isTup2 := types.ParseTupleOrEmpty(actual); isTup2 || len(types.ExtractIndexableElems(actual)) > 0 {
						matched = true
					}
				}
			}
			if !matched {
				for _, twoWrap := range types.TwoArgContainers {
					if _, _, ok1 := types.ParseTwoGenericArgs(p, twoWrap); ok1 {
						if _, _, ok2 := types.ParseTwoGenericArgs(actual, twoWrap); ok2 {
							matched = true
							break
						}
						if twoWrap == "ReadonlyMap" {
							if _, _, ok2 := types.ParseTwoGenericArgs(actual, "Map"); ok2 {
								matched = true
								break
							}
						}
					}
				}
			}
			if !matched {
				if p == "Function" && (actual == "Function" || c.IsCallableTypeString(actual)) {
					matched = true
				} else if _, _, ok1 := types.ParseFnSigType(p); ok1 {
					if c.IsCallableTypeString(actual) {
						matched = true
					}
				}
			}
			// Match struct_lit / class / interface / value / component & builtin containers inside unions using full structural shape
			// (including field<->getter/setter cross-matching and rejecting arms with missing required members!).
			if !matched {
				if pTD := c.typeByID[p]; pTD != nil {
					if aTD := c.typeByID[actual]; aTD != nil {
						if c.TypeStructurallyHasShape(aTD, pTD) {
							matched = true
						} else if c.TypeHasShapeAllowingMethodTearoff(aTD, pTD) {
							matched = true
						}
					} else if _, _, okFn := types.ParseFnSigType(actual); okFn && c.host.FindMethod(pTD, "__call__", "call_sig") != nil {
						matched = true
					} else if c.BuiltinHasStructuralShape(actual, pTD) {
						matched = true
					}
				} else if aTD := c.typeByID[actual]; aTD != nil && types.IsKnownBuiltinContainer(p) {
					if c.ObjectCanSatisfyBuiltin(aTD, p) {
						matched = true
					}
				}
			}
			if matched {
				triedAny = true
				hadErr, captured := c.host.RunSpeculative(func() {
					c.CheckScalarCompatDepth(p, actual, sf, node, depth+1)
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
				c.host.AppendDiag(d)
			}
		} else if !triedAny && !hasTopArm && actual != "never" && actual != "null" && actual != "undefined" && !IsSyntheticMtp(actual) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("type '%s' is not compatible with any member of union '%s'", actual, expected), sf, node)
		}
		return
	}
	// 3.5 Concrete string target/source mismatch (reject `C`/`i8`/`void`/container -> `string` and `string` -> nominal class/incompatible container)
	if IsSyntheticMtp(expected) {
		if actual != expected && actual != "never" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible type '%s' for generic type parameter '%s'", actual, expected), sf, node)
		}
		return
	}
	if IsSyntheticMtp(actual) {
		if expected != actual && expected != "unknown" && !c.IsEmptyOrTopObject(expected) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible generic type parameter '%s' for '%s'", actual, expected), sf, node)
		}
		return
	}
	if expected == "Function" {
		if actual != "Function" && actual != "never" && !c.IsCallableTypeString(actual) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert non-callable type '%s' to 'Function'", actual), sf, node)
		}
		return
	}
	if actual == "Function" {
		if expected != "Function" && expected != "unknown" && !c.IsEmptyOrTopObject(expected) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert untyped 'Function' to '%s'", expected), sf, node)
		}
		return
	}
	if expected == "string" {
		if actual != "never" && actual != "null" && actual != "undefined" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert '%s' to 'string'", actual), sf, node)
		}
		return
	}
	if actual == "string" && !c.IsEmptyOrTopObject(expected) {
		if td1 := c.typeByID[expected]; td1 != nil {
			if td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component" || !c.BuiltinHasStructuralShape("string", td1) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot convert 'string' to '%s'", td1.Name), sf, node)
				return
			}
		} else if types.IsKnownBuiltinContainer(expected) || func() bool { _, _, ok := types.ParseFnSigType(expected); return ok }() {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert 'string' to '%s'", expected), sf, node)
			return
		}
	}
	// 3.6 E1 scratch views, E2 nominal value-plane SIMD math types, and binary codec views
	if c.CheckVecScratchBinarySingleArm(expected, actual, sf, node, depth) {
		return
	}
	// 4. Single-arg generic containers (`Array<T>`, `ReadonlyArray<T>`, `ReadSpan<T>`, `Span<T>`, `Set<T>`, `Handle<T>`, `Promise<T>`, `PromiseLike<T>`, GPU buffers)
	for _, wrap := range types.SingleArgContainers {
		if e1, ok1 := types.ParseGenericArg(expected, wrap); ok1 {
			if e2, ok2 := types.ParseGenericArg(actual, wrap); ok2 {
				if wrap == "Array" || wrap == "Span" || wrap == "StorageBuffer" || wrap == "Set" {
					c.CheckMutableSlotInvariant(e1, e2, sf, node, depth)
				} else {
					c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
				}
				return
			}
		}
	}
	// 4a. Cross-container Promise<T> <-> PromiseLike<U>, Set<T> -> ReadonlySet<T> (never reverse!)
	if e1, ok1 := types.ParseGenericArg(expected, "Set"); ok1 {
		if _, ok2 := types.ParseGenericArg(actual, "ReadonlySet"); ok2 {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only set '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
		_ = e1
	}
	if e1, ok1 := types.ParseGenericArg(expected, "ReadonlySet"); ok1 {
		if e2, ok2 := types.ParseGenericArg(actual, "Set"); ok2 {
			c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
			return
		}
	}
	if e1, ok1 := types.ExtractPromiseElem(expected); ok1 {
		if e2, ok2 := types.ExtractPromiseElem(actual); ok2 {
			c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
			return
		}
	}
	// 4b. Cross-container indexable compatibility (`Array<i8>` -> `ReadonlyArray<i8>`/`Span<f32>`/`ReadSpan<f32>`/`StorageBuffer<f32>`, `Span<i8>` -> `ReadSpan<f32>`, `[i8, i8]` -> `ReadSpan<f32>`)
	// Enforce read-only capability direction: ReadonlyArray / ReadSpan / StorageReadBuffer CANNOT escalate to mutable Span / StorageBuffer / Array!
	if e1, ok1 := types.ExtractIndexableElem(expected); ok1 {
		_, isMutArr := types.ParseGenericArg(expected, "Array")
		_, isMutSpan := types.ParseGenericArg(expected, "Span")
		_, isMutSB := types.ParseGenericArg(expected, "StorageBuffer")
		isMutTarget := isMutArr || isMutSpan || isMutSB
		if isMutTarget && types.IsReadOnlyIndexableType(actual) {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only view '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
		if e2s := types.ExtractIndexableElems(actual); len(e2s) > 0 {
			for _, e2 := range e2s {
				if isMutTarget {
					c.CheckMutableSlotInvariant(e1, e2, sf, node, depth)
				} else {
					c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
				}
			}
			return
		}
	}
	// 4c. Structural object/class/interface assigned to builtin container (`{ readonly value: i8 }` -> `UniformBuffer<f32>`, `Handle<T>`, `Promise<T>`, `StringView`, `Map`, `Set`, indexable `.length`)
	if td2 := c.typeByID[actual]; td2 != nil && types.IsKnownBuiltinContainer(expected) {
		c.checkObjectAgainstBuiltin(expected, td2, sf, node, depth)
		return
	}
	// 5. Two-arg generic containers (`Map<K,V>`, `ReadonlyMap<K,V>`, `Record<K,V>`)
	if _, _, ok1 := types.ParseTwoGenericArgs(expected, "Map"); ok1 {
		if _, _, ok2 := types.ParseTwoGenericArgs(actual, "ReadonlyMap"); ok2 {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot assign read-only map '%s' to mutable target '%s'", actual, expected), sf, node)
			return
		}
	}
	if k1, v1, ok1 := types.ParseTwoGenericArgs(expected, "ReadonlyMap"); ok1 {
		if k2, v2, ok2 := types.ParseTwoGenericArgs(actual, "ReadonlyMap"); ok2 {
			c.CheckScalarCompatDepth(k1, k2, sf, node, depth+1)
			c.CheckScalarCompatDepth(v1, v2, sf, node, depth+1)
			return
		}
		if k2, v2, ok2 := types.ParseTwoGenericArgs(actual, "Map"); ok2 {
			c.CheckScalarCompatDepth(k1, k2, sf, node, depth+1)
			c.CheckScalarCompatDepth(v1, v2, sf, node, depth+1)
			return
		}
	}
	for _, twoWrap := range []string{"Map", "Record"} {
		if k1, v1, ok1 := types.ParseTwoGenericArgs(expected, twoWrap); ok1 {
			if k2, v2, ok2 := types.ParseTwoGenericArgs(actual, twoWrap); ok2 {
				c.CheckMutableSlotInvariant(k1, k2, sf, node, depth)
				c.CheckMutableSlotInvariant(v1, v2, sf, node, depth)
				return
			}
		}
	}
	// 5b. Symbolic generic class/interface signatures with synthetic method type parameters (`sym:...:VBox<i8,__tsfg_mtp_0>`)
	base1, args1, ok1 := types.ParseSymbolicGenericArgs(expected)
	base2, args2, ok2 := types.ParseSymbolicGenericArgs(actual)
	if ok1 || ok2 {
		if ok1 && ok2 {
			if base1 == base2 && len(args1) == len(args2) {
				d := c.symbolicDeclByBase[base1]
				for i := range args1 {
					if c.symbolicDeclParamRequiresInvariance(d, i) {
						c.CheckMutableSlotInvariant(args1[i], args2[i], sf, node, depth)
					} else {
						c.CheckScalarCompatDepth(args1[i], args2[i], sf, node, depth+1)
					}
				}
				return
			}
			d1 := c.symbolicDeclByBase[base1]
			d2 := c.symbolicDeclByBase[base2]
			if mappedArgs, ok := c.mapSymbolicSubclassArgsToBase(d2, args2, d1, 0); ok {
				for i := 0; i < len(args1) && i < len(mappedArgs); i++ {
					if c.symbolicDeclParamRequiresInvariance(d1, i) {
						c.CheckMutableSlotInvariant(args1[i], mappedArgs[i], sf, node, depth)
					} else {
						c.CheckScalarCompatDepth(args1[i], mappedArgs[i], sf, node, depth+1)
					}
				}
				return
			}
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible generic type '%s' for '%s'", actual, expected), sf, node)
			return
		}
		if ok1 && !ok2 {
			if actual == "never" {
				return
			}
			if d1 := c.symbolicDeclByBase[base1]; d1 != nil && c.classDeclByTypeID[actual] == d1 {
				if actArgs := c.ConcreteTypeArgsInDeclOrder(actual, d1); len(actArgs) == len(args1) {
					for i := range args1 {
						if c.symbolicDeclParamRequiresInvariance(d1, i) {
							c.CheckMutableSlotInvariant(args1[i], actArgs[i], sf, node, depth)
						} else {
							c.CheckScalarCompatDepth(args1[i], actArgs[i], sf, node, depth+1)
						}
					}
					return
				}
			}
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("incompatible type '%s' for generic type '%s'", actual, expected), sf, node)
			return
		}
		// !ok1 && ok2
		if expected == "unknown" || c.IsEmptyOrTopObject(expected) {
			return
		}
		if d2 := c.symbolicDeclByBase[base2]; d2 != nil && c.classDeclByTypeID[expected] == d2 {
			if expArgs := c.ConcreteTypeArgsInDeclOrder(expected, d2); len(expArgs) == len(args2) {
				for i := range expArgs {
					if c.symbolicDeclParamRequiresInvariance(d2, i) {
						c.CheckMutableSlotInvariant(expArgs[i], args2[i], sf, node, depth)
					} else {
						c.CheckScalarCompatDepth(expArgs[i], args2[i], sf, node, depth+1)
					}
				}
				return
			}
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("incompatible generic type '%s' for '%s'", actual, expected), sf, node)
		return
	}
	// 6. Tuples `[A, B]`, empty `[]`, and readonly tuples `ro:[A, B]` / `ro:[]`
	if t1, expRO, isTup1 := types.ParseTupleOrEmpty(expected); isTup1 {
		if t2, actRO, isTup2 := types.ParseTupleOrEmpty(actual); isTup2 && len(t1) == len(t2) {
			if !expRO && actRO {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot assign readonly tuple '%s' to mutable tuple '%s'", actual, expected), sf, node)
				return
			}
			for i := range t1 {
				if expRO {
					c.CheckScalarCompatDepth(t1[i], t2[i], sf, node, depth+1)
				} else {
					c.CheckMutableSlotInvariant(t1[i], t2[i], sf, node, depth)
				}
			}
			return
		}
		if e2, ok2 := types.ExtractIndexableElem(actual); ok2 {
			if !expRO && types.IsReadOnlyIndexableType(actual) {
				c.host.AddError("r01-span-readonly", "r01-spans", "types",
					fmt.Sprintf("cannot assign read-only view '%s' to mutable tuple '%s'", actual, expected), sf, node)
				return
			}
			for _, e1 := range t1 {
				if expRO {
					c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
				} else {
					c.CheckMutableSlotInvariant(e1, e2, sf, node, depth)
				}
			}
			return
		}
	}
	// 7. Function types `fn(P...)->R` (including callable interfaces & rejecting `void` -> value return laundering)
	if p1, r1, ok1 := types.ParseFnSigType(expected); ok1 {
		var p2 []string
		var r2 string
		ok2 := false
		if ps, rt, ok := types.ParseFnSigType(actual); ok {
			p2, r2, ok2 = ps, rt, true
		} else if td2 := c.typeByID[actual]; td2 != nil {
			c.host.EnsureTypePopulated(td2)
			if cs := c.host.FindMethod(td2, "__call__", "call_sig"); cs != nil {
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
		if prelude.ScalarTypes[actual] {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("implicit boxing of fixed-width scalar '%s' into object/interface type '%s' is forbidden", actual, td1.Name), sf, node)
			return
		}
		if actual == "void" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert 'void' to object/interface type '%s'", td1.Name), sf, node)
			return
		}
		if td2, ok2 := c.typeByID[actual]; ok2 {
			hadObjErr, capturedObj := c.host.RunSpeculative(func() {
				c.host.EnsureTypePopulated(td1)
				c.host.EnsureTypePopulated(td2)
				if (td1.Kind == "value" || td1.Kind == "component") && td1.ID != td2.ID {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot convert '%s' to nominal %s type '%s'", td2.Name, td1.Kind, td1.Name), sf, node)
					return
				}
				if td1.Kind == "class" && td2.Kind == "class" && td1.ID != td2.ID && c.IsSubclassOf(td1, td2) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot assign superclass '%s' to subclass '%s'", td2.Name, td1.Name), sf, node)
					return
				}
				if c.readonlyViewBase[td2.ID] != "" && !strings.HasPrefix(td1.ID, "ro:") && c.readonlyViewBase[td1.ID] == "" && (c.TypeHasMutableSurfaceOrMethods(td1) || (strings.HasPrefix(td2.ID, "ro:deep:") && c.typeHasDeepMutableSurface(td1.ID, 0, map[string]bool{})) || c.HasPolymorphicMutableRisk(td2, td1)) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot strip Readonly<> protection from '%s' into '%s'", td2.Name, td1.Name), sf, node)
					return
				}
				if c.stripsReadonlyGuardedMembers(td2, td1) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot strip Readonly<> member protection from '%s' into '%s'", td2.Name, td1.Name), sf, node)
					return
				}
				for _, f1 := range td1.Fields {
					f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, f1.Name)
					hasGetter := c.host.FindMethod(td2, f1.Name, "getter") != nil
					hasF2 := f2Idx >= 0 || hasGetter || c.structLitOpenVal[td2.ID] != ""
					fieldNode := c.objectLitPropNode(node, f1.Name, 0)
					if hasF2 && f2Type != "" {
						if !f1.Readonly {
							if f2Idx >= 0 {
								if td2.Fields[f2Idx].Readonly {
									c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("readonly field '%s.%s' cannot satisfy mutable property '%s.%s'", td2.Name, f1.Name, td1.Name, f1.Name), sf, node)
								} else {
									c.CheckMutableSlotInvariant(f1.Type, f2Type, sf, fieldNode, depth)
								}
							} else if hasGetter && c.host.FindMethod(td2, f1.Name, "setter") == nil {
								c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("getter-only property '%s.%s' without a setter cannot satisfy mutable property '%s.%s'", td2.Name, f1.Name, td1.Name, f1.Name), sf, node)
							} else if f2Type != "unknown" {
								c.CheckScalarCompatDepth(f1.Type, f2Type, sf, fieldNode, depth+1)
							}
						} else if f2Type != "unknown" {
							c.CheckScalarCompatDepth(f1.Type, f2Type, sf, fieldNode, depth+1)
						}
					} else if !hasF2 {
						if m2 := c.host.FindMethod(td2, f1.Name, "method"); m2 != nil {
							c.host.AddError("r01-unsupported-method-tearoff", "r01-expressions", "types",
								fmt.Sprintf("instance method '%s.%s' cannot satisfy function-typed property '%s.%s' without losing 'this'; declare an arrow-function property instead", td2.Name, m2.Name, td1.Name, f1.Name), sf, node)
							continue
						}
						if !f1.Optional {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("type '%s' is missing required field '%s' of '%s'", td2.Name, f1.Name, td1.Name), sf, node)
						} else if !c.isClosedFreshObjectNodeForMember(node, f1.Name, 0) && !c.isTypeSealedWithoutMember(td2, f1.Name) && types.RemoveNullishUnion(f1.Type) != "unknown" {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("cannot implicitly assign open/erased type '%s' missing optional field '%s' into '%s' (hidden runtime properties could reinterpret '%s')", td2.Name, f1.Name, td1.Name, f1.Type), sf, node)
						}
					}
					if !f1.Readonly {
						if setter := c.host.FindMethod(td2, f1.Name, "setter"); setter != nil {
							sParam := ""
							if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
								sParam = sFn.Params[1].Type
							} else if len(setter.ParamTypes) > 0 {
								sParam = setter.ParamTypes[0]
							}
							if sParam != "" && sParam != "unknown" {
								if c.IsUnsafeScalarDowncast(sParam, f1.Type, depth+1) {
									c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("setter '%s' of '%s' expects '%s' and cannot accept '%s'", f1.Name, td2.Name, sParam, f1.Type), sf, node)
								} else {
									c.CheckScalarCompatDepth(sParam, f1.Type, sf, node, depth+1)
								}
							}
						}
					}
				}
				for _, m1 := range td1.Methods {
					if m1.Kind == "static_method" || m1.Kind == "static_getter" || m1.Kind == "static_setter" {
						continue
					}
					m2 := c.host.FindMethod(td2, m1.Name, m1.Kind)
					if m2 == nil {
						// Interface/class getter or setter satisfied by a concrete data field on td2!
						if m1.Kind == "getter" {
							r1 := m1.ReturnType
							if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
								r1 = c.host.EnsureFunctionReturnType(fn1)
							}
							f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, m1.Name)
							if f2Idx >= 0 || c.structLitOpenVal[td2.ID] != "" {
								if r1 != "" && f2Type != "" && f2Type != "unknown" {
									c.CheckScalarCompatDepth(r1, f2Type, sf, node, depth+1)
								}
							} else {
								c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("type '%s' is missing required getter/field '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
							}
						} else if m1.Kind == "setter" {
							p1 := ""
							if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
								p1 = fn1.Params[1].Type
							} else if len(m1.ParamTypes) > 0 {
								p1 = m1.ParamTypes[0]
							}
							f2Type, f2Idx := c.host.ResolveMemberField(td2.ID, m1.Name)
							if f2Idx >= 0 && !td2.Fields[f2Idx].Readonly {
								if p1 != "" && f2Type != "" && f2Type != "unknown" {
									if c.IsUnsafeScalarDowncast(f2Type, p1, depth+1) {
										c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
											fmt.Sprintf("field '%s' of '%s' has type '%s' and cannot accept setter parameter '%s'", m1.Name, td2.Name, f2Type, p1), sf, node)
									} else {
										c.CheckScalarCompatDepth(f2Type, p1, sf, node, depth+1)
									}
								}
							} else {
								c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("type '%s' is missing required mutable setter/field '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
							}
						} else if m1.Kind == "method" {
							// Method satisfied by a function-typed property or closure-returning getter on td2 (`{ f: (x: i8) => ... }` or `get f(): (x: i8) => ...`)
							if found, f2Type, _, _, arms, hasNonCallable, hasNullish, hasUnknown := c.ResolveCallableMemberField(td2, m1.Name); found {
								if !m1.Optional && hasNullish {
									c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("optional/nullable property '%s.%s' cannot satisfy required method '%s.%s'", td2.Name, m1.Name, td1.Name, m1.Name), sf, node)
									continue
								}
								if hasUnknown {
									c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("property '%s.%s' of type '%s' cannot satisfy method '%s.%s'", td2.Name, m1.Name, f2Type, td1.Name, m1.Name), sf, node)
									continue
								}
								p1, r1 := c.host.ResolveMethodSlotSig(m1)
								for _, arm := range arms {
									c.CheckMethodSlotSigCompat(p1, r1, arm.Params, arm.Ret, td1.Name+"."+m1.Name, td2.Name+"."+m1.Name, sf, node, depth)
								}
								if hasNonCallable {
									c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
										fmt.Sprintf("property '%s.%s' type '%s' contains a non-callable arm and cannot satisfy method '%s.%s'", td2.Name, m1.Name, f2Type, td1.Name, m1.Name), sf, node)
								}
								continue
							}
							if !m1.Optional && !c.hasDeclMember(td2, m1.Name) {
								c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("type '%s' is missing required method '%s' of '%s'", td2.Name, m1.Name, td1.Name), sf, node)
							} else if m1.Optional && !c.isClosedFreshObjectNodeForMember(node, m1.Name, 0) && !c.isTypeSealedWithoutMember(td2, m1.Name) && !c.hasDeclMember(td2, m1.Name) {
								c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("cannot implicitly assign open/erased type '%s' missing optional method '%s' into '%s'", td2.Name, m1.Name, td1.Name), sf, node)
							}
						} else if m1.Kind == "call_sig" {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("type '%s' is missing call signature required by '%s'", td2.Name, td1.Name), sf, node)
						}
						continue
					}
					if m1.Kind == "method" && !m1.Optional && m2.Optional {
						c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("optional method '%s.%s' cannot satisfy required method '%s.%s'", td2.Name, m2.Name, td1.Name, m1.Name), sf, node)
					}
					var p1, p2 []string
					var r1, r2 string
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil {
						for i := 1; i < len(fn1.Params); i++ {
							p1 = append(p1, fn1.Params[i].Type)
						}
						r1 = c.host.EnsureFunctionReturnType(fn1)
					} else {
						p1 = m1.ParamTypes
						r1 = m1.ReturnType
					}
					if fn2 := c.fnByID[m2.FunctionID]; fn2 != nil {
						for i := 1; i < len(fn2.Params); i++ {
							p2 = append(p2, fn2.Params[i].Type)
						}
						r2 = c.host.EnsureFunctionReturnType(fn2)
					} else {
						p2 = m2.ParamTypes
						r2 = m2.ReturnType
					}
					c.CheckMethodSlotSigCompat(p1, r1, p2, r2, td1.Name+"."+m1.Name, td2.Name+"."+m2.Name, sf, node, depth)
				}
				// Check generic instance methods declared on `td1`/`td2` AST (catches contravariant class type params in generic methods like `Sink<T>.eat<U>(x: T, y: U)`!)
				c.checkGenericClassMethodsCompat(td1, td2, sf, node, depth)
			})
			for _, d := range capturedObj {
				c.host.AppendDiag(d)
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
									c.CheckScalarCompatDepth(v1, v2, sf, node, depth+1)
								}
							}
						}
					}
				}
			}
		} else if p2, r2, okFn := types.ParseFnSigType(actual); okFn {
			c.host.EnsureTypePopulated(td1)
			if cs1 := c.host.FindMethod(td1, "__call__", "call_sig"); cs1 != nil {
				c.checkFnSigCompat(cs1.ParamTypes, cs1.ReturnType, p2, r2, td1.Name, actual, sf, node, depth)
			} else if !c.IsEmptyOrTopObject(expected) {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot convert function type '%s' to '%s'", actual, td1.Name), sf, node)
			}
		} else {
			c.host.EnsureTypePopulated(td1)
			if types.IsKnownBuiltinContainer(actual) {
				if td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component" {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot convert '%s' to '%s'", actual, td1.Name), sf, node)
					return
				}
				if _, _, isRec := types.ParseTwoGenericArgs(actual, "Record"); !isRec && !c.BuiltinHasStructuralShape(actual, td1) {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("builtin container '%s' does not satisfy required members of '%s'", actual, td1.Name), sf, node)
					return
				}
			}
			for _, f1 := range td1.Fields {
				if _, v2, isRec := types.ParseTwoGenericArgs(actual, "Record"); isRec {
					if !f1.Readonly {
						c.CheckMutableSlotInvariant(f1.Type, v2, sf, node, depth)
					} else {
						c.CheckScalarCompatDepth(f1.Type, v2, sf, node, depth+1)
					}
					continue
				}
				if f2Type, ro, ok := ResolveBuiltinField(actual, f1.Name); ok && f2Type != "" {
					if ro && !f1.Readonly {
						c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("cannot assign read-only builtin property '%s.%s' to mutable property '%s.%s'", actual, f1.Name, td1.Name, f1.Name), sf, node)
					} else if !f1.Readonly && !ro {
						c.CheckMutableSlotInvariant(f1.Type, f2Type, sf, node, depth)
					} else if f2Type != "unknown" {
						c.CheckScalarCompatDepth(f1.Type, f2Type, sf, node, depth+1)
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
						r1 = c.host.EnsureFunctionReturnType(fn1)
					}
					if f2Type, _, ok := ResolveBuiltinField(actual, m1.Name); ok && r1 != "" && f2Type != "" {
						c.CheckScalarCompatDepth(r1, f2Type, sf, node, depth+1)
					}
				case "setter":
					p1 := ""
					if fn1 := c.fnByID[m1.FunctionID]; fn1 != nil && len(fn1.Params) >= 2 {
						p1 = fn1.Params[1].Type
					} else if len(m1.ParamTypes) > 0 {
						p1 = m1.ParamTypes[0]
					}
					if f2Type, ro, ok := ResolveBuiltinField(actual, m1.Name); ok && p1 != "" && f2Type != "" {
						if ro {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("read-only builtin property '%s.%s' cannot satisfy setter '%s.%s'", actual, m1.Name, td1.Name, m1.Name), sf, node)
						} else if c.IsUnsafeScalarDowncast(f2Type, p1, depth+1) {
							c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("builtin field '%s' of '%s' has type '%s' and cannot accept setter parameter '%s'", m1.Name, actual, f2Type, p1), sf, node)
						} else {
							c.CheckScalarCompatDepth(f2Type, p1, sf, node, depth+1)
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
						p1 = m1.ParamTypes
						r1 = m1.ReturnType
					}
					p2, r2, ok := ResolveBuiltinMethodForTarget(actual, m1.Name, p1, r1)
					if !ok {
						continue
					}
					c.checkFnSigCompat(p1, r1, p2, r2, td1.Name+"."+m1.Name, actual+"."+m1.Name, sf, node, depth)
					// Dense Array<T> / ReadonlyArray<T> HOF callbacks (`map`, `filter`, `find`, `every`, `some`, `forEach`, `reduce`)
					// dispatch unboxed `T` directly and cannot accept erased `unknown` callback element parameters.
					if arrElem, _, isArr := types.ParseArrayLikeElem(actual); isArr && len(p1) > 0 {
						if cbP, _, isCb := types.ParseFnSigType(p1[0]); isCb {
							if (m1.Name == "map" || m1.Name == "filter" || m1.Name == "find" || m1.Name == "every" || m1.Name == "some" || m1.Name == "forEach") && len(cbP) > 0 {
								c.CheckMutableSlotInvariant(cbP[0], arrElem, sf, node, depth)
							} else if m1.Name == "reduce" && len(cbP) > 1 {
								c.CheckMutableSlotInvariant(cbP[1], arrElem, sf, node, depth)
							}
						}
					}
				}
			}
		}
	}
}

func (c *Checker) CheckMutableSlotInvariant(expElem, actElem string, sf *ast.SourceFile, node *ast.Node, depth int) {
	if depth > 64 {
		return
	}
	if sf != nil && c.host.DiagBufferFullForFile(sf.FileName()) {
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
	prevDiagCount := c.host.DiagCount()
	c.CheckScalarCompatDepth(expElem, actElem, sf, node, depth+1)
	if c.host.DiagCount() > prevDiagCount {
		return
	}
	if expElem == actElem || expElem == "" || actElem == "" {
		return
	}
	if expElem == "unknown" || actElem == "unknown" ||
		c.IsEmptyOrTopObject(expElem) != c.IsEmptyOrTopObject(actElem) ||
		c.IsUnsafeScalarDowncast(actElem, expElem, depth+1) ||
		c.IsUnsafeScalarDowncast(expElem, actElem, depth+1) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be covariantly aliased as '%s'", actElem, expElem), sf, node)
		return
	}
	// Nominal classes/values/components inside mutable containers/fields are strictly invariant:
	// `Sub[]` cannot alias as `Base[]` and `{ s: Sub }` cannot alias as `{ s: Base }`!
	if td1 := c.typeByID[expElem]; td1 != nil && (td1.Kind == "class" || td1.Kind == "value" || td1.Kind == "component") {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be aliased as '%s'", actElem, td1.Name), sf, node)
		return
	}
	if td2 := c.typeByID[actElem]; td2 != nil && (td2.Kind == "class" || td2.Kind == "value" || td2.Kind == "component") {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be aliased as '%s'", td2.Name, expElem), sf, node)
		return
	}
	if len(types.SplitUnionTopLevel(expElem)) != len(types.SplitUnionTopLevel(actElem)) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("mutable container/field element '%s' cannot be covariantly aliased as union '%s'", actElem, expElem), sf, node)
		return
	}
	c.CheckScalarCompatDepth(actElem, expElem, sf, node, depth+1)
	if c.host.DiagCount() > prevDiagCount {
		return
	}
	if td1, td2 := c.typeByID[expElem], c.typeByID[actElem]; td1 != nil && td2 != nil {
		c.host.EnsureTypePopulated(td1)
		c.host.EnsureTypePopulated(td2)
		for _, f1 := range td1.Fields {
			if f2Idx := schema.FindFieldIndex(td2, f1.Name); f2Idx >= 0 {
				if f1.Readonly != td2.Fields[f2Idx].Readonly {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' field '%s' mutability does not match '%s'", td2.Name, f1.Name, td1.Name), sf, node)
					return
				}
			} else if c.host.FindMethod(td2, f1.Name, "getter") != nil {
				td2Readonly := c.host.FindMethod(td2, f1.Name, "setter") == nil
				if f1.Readonly != td2Readonly {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' getter '%s' mutability does not match '%s'", td2.Name, f1.Name, td1.Name), sf, node)
					return
				}
			}
		}
		for _, f2 := range td2.Fields {
			if schema.FindFieldIndex(td1, f2.Name) < 0 && c.host.FindMethod(td1, f2.Name, "getter") != nil {
				td1Readonly := c.host.FindMethod(td1, f2.Name, "setter") == nil
				if f2.Readonly != td1Readonly {
					c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("mutable container/field element '%s' field '%s' mutability does not match getter on '%s'", td2.Name, f2.Name, td1.Name), sf, node)
					return
				}
			}
		}
	}
	if c.host.DiagCount() == prevDiagCount {
		if c.compatInvOk == nil {
			c.compatInvOk = map[string]bool{}
		}
		c.compatInvOk[expElem+"\x00"+actElem] = true
	}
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

func (c *Checker) collectGenericMethodsOfType(td *schema.TypeDecl) []hirGenericMethodSig {
	if td == nil {
		return nil
	}
	var out []hirGenericMethodSig
	seenName := map[string]bool{}
	visited := map[string]bool{}
	var walk func(cur *schema.TypeDecl)
	walk = func(cur *schema.TypeDecl) {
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
				if schema.HasStaticModifier(m) || m.Name() == nil {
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
				mname, ok := schema.SafePropNameText(m.Name())
				if !ok || seenName[mname] {
					continue
				}
				seenName[mname] = true
				pNodes := schema.RuntimeParamNodes(params)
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

func (c *Checker) resolveGenericMethodPairSigs(gm1, gm2 hirGenericMethodSig, depth int) ([]string, string, []string, string) {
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
				pt = c.host.ResolveTypeNode(pd.Type, sub, depth+1)
			}
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = types.AddUndefinedUnion(pt)
			}
			out[i] = pt
		}
		return out
	}
	inferBodyRet := func(gm hirGenericMethodSig, pTypes []string, sub map[string]string) string {
		if gm.body == nil || gm.sf == nil {
			return ""
		}
		return c.host.InferGenericMethodBodyReturn(gm.sf, gm.ownerID, sub, gm.params, pTypes, gm.body)
	}
	p1 := resolveParams(gm1.params, s1)
	p2 := resolveParams(gm2.params, s2)
	r1, r2 := "", ""
	if gm1.retNode != nil {
		r1 = c.host.ResolveTypeNode(gm1.retNode, s1, depth+1)
	} else {
		r1 = inferBodyRet(gm1, p1, s1)
	}
	if gm2.retNode != nil {
		r2 = c.host.ResolveTypeNode(gm2.retNode, s2, depth+1)
	} else {
		r2 = inferBodyRet(gm2, p2, s2)
	}
	return p1, r1, p2, r2
}

func (c *Checker) checkGenericClassMethodsCompat(td1, td2 *schema.TypeDecl, sf *ast.SourceFile, node *ast.Node, depth int) {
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
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("type '%s' is missing required generic method '%s' of '%s'", td2.Name, gm1.name, td1.Name), sf, node)
			continue
		}
		p1, r1, p2, r2 := c.resolveGenericMethodPairSigs(gm1, gm2, depth)
		c.CheckMethodSlotSigCompat(p1, r1, p2, r2, td1.Name+"."+gm1.name, td2.Name+"."+gm2.name, sf, node, depth)
	}
}

func (c *Checker) CheckMethodSlotSigCompat(p1 []string, r1 string, p2 []string, r2 string, expectedDesc, actualDesc string, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.checkFnSigCompat(p1, r1, p2, r2, expectedDesc, actualDesc, sf, node, depth)
	if len(p2) < len(p1) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("method '%s' declares %d parameter(s) and cannot match vtable/interface ABI '%s' expecting %d parameter(s)", actualDesc, len(p2), expectedDesc, len(p1)), sf, node)
	}
}

func (c *Checker) checkFnSigCompat(p1 []string, r1 string, p2 []string, r2 string, expectedDesc, actualDesc string, sf *ast.SourceFile, node *ast.Node, depth int) {
	for i := 0; i < len(p1) && i < len(p2); i++ {
		if c.IsUnsafeScalarDowncast(p2[i], p1[i], depth+1) {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("parameter %d of '%s' expects '%s' which cannot accept '%s' from '%s'", i, actualDesc, p2[i], p1[i], expectedDesc), sf, node)
		} else {
			c.CheckScalarCompatDepth(p2[i], p1[i], sf, node, depth+1)
		}
	}
	if len(p2) > len(p1) {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("'%s' expects %d parameters (including parameter %d of type '%s') and cannot match %d-parameter ABI '%s'; wrap in an arrow function", actualDesc, len(p2), len(p1), p2[len(p1)], len(p1), expectedDesc), sf, node)
	}
	if r1 != "" && r1 != "void" && r1 != "undefined" && r1 != "unknown" {
		if r2 == "void" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert void-returning '%s' to value-returning '%s'", actualDesc, expectedDesc), sf, node)
		} else if r2 != "" {
			c.CheckScalarCompatDepth(r1, r2, sf, node, depth+1)
		}
	}
}

func (c *Checker) BuiltinHasStructuralShape(actualType string, expectedTD *schema.TypeDecl) bool {
	if expectedTD == nil || !types.IsKnownBuiltinContainer(actualType) {
		return false
	}
	c.host.EnsureTypePopulated(expectedTD)
	for _, f := range expectedTD.Fields {
		if f.Optional {
			continue
		}
		if _, ro, ok := ResolveBuiltinField(actualType, f.Name); !ok || (ro && !f.Readonly) {
			return false
		}
	}
	for _, m := range expectedTD.Methods {
		switch m.Kind {
		case "static_method", "static_getter", "static_setter":
			continue
		case "getter":
			if _, _, ok := ResolveBuiltinField(actualType, m.Name); !ok {
				return false
			}
		case "setter":
			if _, ro, ok := ResolveBuiltinField(actualType, m.Name); !ok || ro {
				return false
			}
		case "method":
			if _, _, ok := ResolveBuiltinMethod(actualType, m.Name); !ok {
				return false
			}
		}
	}
	return true
}

func (c *Checker) hasDeclMember(td *schema.TypeDecl, name string) bool {
	if td == nil {
		return false
	}
	if schema.FindFieldIndex(td, name) >= 0 || c.host.FindMethod(td, name, "method") != nil || c.host.FindMethod(td, name, "getter") != nil {
		return true
	}
	visited := map[string]bool{}
	var walk func(cur *schema.TypeDecl) bool
	walk = func(cur *schema.TypeDecl) bool {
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
				if schema.HasStaticModifier(m) || m.Name() == nil || m.Kind == ast.KindSetAccessor {
					continue
				}
				if mn, ok := schema.SafePropNameText(m.Name()); ok && mn == name {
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

func (c *Checker) ObjectCanSatisfyBuiltin(td *schema.TypeDecl, builtinType string) bool {
	if td == nil {
		return false
	}
	if _, _, ok := types.ParseTwoGenericArgs(builtinType, "Record"); ok {
		return true
	}
	return false
}

func (c *Checker) checkObjectAgainstBuiltin(builtinType string, td2 *schema.TypeDecl, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.host.EnsureTypePopulated(td2)
	if _, _, ok := types.ParseTwoGenericArgs(builtinType, "Record"); !ok {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert structural type '%s' to nominal builtin type '%s'", td2.Name, builtinType), sf, node)
		return
	}
	if _, v, ok := types.ParseTwoGenericArgs(builtinType, "Record"); ok {
		for _, f := range td2.Fields {
			if f.Readonly {
				c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("readonly field '%s' of '%s' cannot be aliased into mutable '%s'", f.Name, td2.Name, builtinType), sf, node)
				continue
			}
			c.CheckMutableSlotInvariant(v, f.Type, sf, node, depth)
		}
		if ov := c.structLitOpenVal[td2.ID]; ov != "" {
			c.CheckMutableSlotInvariant(v, ov, sf, node, depth)
		}
		for _, m := range td2.Methods {
			if m.Kind == "getter" {
				r := m.ReturnType
				if fn := c.fnByID[m.FunctionID]; fn != nil {
					r = c.host.EnsureFunctionReturnType(fn)
				}
				if r != "" && r != "unknown" {
					c.CheckScalarCompatDepth(v, r, sf, node, depth+1)
				}
			}
		}
		return
	}
}
