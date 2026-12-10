// SPDX-License-Identifier: Apache-2.0
// Array literals, object literals, spread properties, and destructuring assignments.
package hir

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) lowerArrayLiteral(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	al := node.AsArrayLiteralExpression()
	sf := scope.fn.file
	nonNullExp := types.RemoveNullishUnion(expectedType)
	tupleElems, _, isTupleExp := types.ParseTupleOrEmpty(nonNullExp)
	tupleTarget := nonNullExp
	elemExp, hasElem := types.ExtractIndexableElem(nonNullExp)
	// Handle non-nullish union contextual expectations (e.g. `i8[] | string`, `ReadSpan<i8> | string`, `[i8, f32] | string`, `[] | string`)
	// when all matching array/indexable/tuple arms agree on the element type!
	if !isTupleExp && !hasElem && nonNullExp != "" {
		if expParts := types.SplitUnionTopLevel(nonNullExp); len(expParts) > 1 {
			var arrElems []string
			var matchedTuples []string
			litHasSpread := false
			for _, el := range al.Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					litHasSpread = true
					break
				}
			}
			for _, p := range expParts {
				if ae, ok := types.ExtractIndexableElem(p); ok {
					arrElems = append(arrElems, ae)
				} else if te, _, isTup := types.ParseTupleOrEmpty(p); isTup && (litHasSpread || len(te) == len(al.Elements.Nodes)) {
					matchedTuples = append(matchedTuples, p)
				}
			}
			elemCompatibleWithTarget := func(el *ast.Node, targetT string) bool {
				if el == nil || el.Kind == ast.KindSpreadElement || targetT == "" || targetT == "unknown" {
					return true
				}
				if cur, negated, okNum := schema.UnwrapNumericLiteralNode(el); okNum {
					rawTok := schema.TrimmedNodeText(sf, cur)
					if rawTok == "" {
						rawTok = cur.Text()
					}
					isFloatTok := strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
					for _, arm := range types.SplitUnionTopLevel(targetT) {
						if arm == "unknown" || arm == "any" {
							return true
						}
						if !prelude.ScalarTypes[arm] || arm == "bool" {
							continue
						}
						if isFloatTok {
							if arm == "f16" || arm == "f32" || arm == "f64" {
								if _, _, okF := compat.ParseFloatLiteralToTarget(rawTok, negated, arm); okF {
									return true
								}
							}
						} else {
							if _, isInt := prelude.IntScalars[arm]; isInt {
								if val, okI := compat.ParseExactIntLiteral(rawTok, negated); okI && compat.CheckIntLiteralInRange(val, arm) {
									return true
								}
							} else if arm == "f16" || arm == "f32" || arm == "f64" {
								if _, _, okF := compat.ParseFloatLiteralToTarget(rawTok, negated, arm); okF {
									return true
								}
							}
						}
					}
					return false
				}
				et := c.inferExprHirType(el, scope)
				if et == "" || et == "unknown" {
					return true
				}
				if targetT != et && !slices.Contains(types.SplitUnionTopLevel(targetT), et) {
					if prelude.ScalarTypes[targetT] || prelude.ScalarTypes[et] || targetT == "string" || et == "string" {
						return false
					}
				}
				return true
			}
			litIsFloat := func(el *ast.Node) bool {
				cur, _, okNum := schema.UnwrapNumericLiteralNode(el)
				if !okNum {
					return false
				}
				rawTok := schema.TrimmedNodeText(sf, cur)
				if rawTok == "" {
					rawTok = cur.Text()
				}
				return strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
			}
			pickBestArrElem := func(cands []string) string {
				if len(cands) == 0 {
					return ""
				}
				hasFloat := false
				for _, el := range al.Elements.Nodes {
					if litIsFloat(el) {
						hasFloat = true
						break
					}
				}
				pref := "i32"
				if hasFloat {
					pref = "f64"
				}
				if slices.Contains(cands, pref) {
					return pref
				}
				return cands[0]
			}
			pickBestTuple := func(cands []string) string {
				if len(cands) == 0 {
					return ""
				}
				if len(cands) == 1 {
					return cands[0]
				}
				for _, cand := range cands {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					allDefault := true
					for i, el := range al.Elements.Nodes {
						if _, _, okNum := schema.UnwrapNumericLiteralNode(el); okNum {
							want := "i32"
							if litIsFloat(el) {
								want = "f64"
							}
							if ct[i] != want && !slices.Contains(types.SplitUnionTopLevel(ct[i]), want) {
								allDefault = false
								break
							}
						}
					}
					if allDefault {
						return cand
					}
				}
				return cands[0]
			}
			if len(al.Elements.Nodes) == 0 && len(matchedTuples) > 0 {
				tupleTarget = matchedTuples[0]
				for _, mt := range matchedTuples {
					if mt == "[]" {
						tupleTarget = mt
						break
					}
				}
				tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
			} else if len(arrElems) > 0 && len(matchedTuples) == 0 {
				var compatArr []string
				for _, ae := range arrElems {
					compat := true
					for _, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ae) {
							compat = false
							break
						}
					}
					if compat {
						compatArr = append(compatArr, ae)
					}
				}
				if len(compatArr) > 0 {
					elemExp = pickBestArrElem(compatArr)
					hasElem = true
				} else {
					agreed := arrElems[0]
					allSame := true
					for _, ae := range arrElems[1:] {
						if ae != agreed {
							allSame = false
							break
						}
					}
					if allSame {
						elemExp = agreed
						hasElem = true
					}
				}
			} else if len(arrElems) == 0 && len(matchedTuples) == 1 {
				tupleTarget = matchedTuples[0]
				tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
			} else if len(arrElems) == 0 && len(matchedTuples) > 1 {
				// Narrow candidate tuple union arms (`[bool, string] | [i32, f32]`, `[i8, string] | [f32, string]`) using inferred element types and literal ranges!
				var narrowed []string
				for _, cand := range matchedTuples {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					compat := true
					for i, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ct[i]) {
							compat = false
							break
						}
					}
					if compat {
						narrowed = append(narrowed, cand)
					}
				}
				if len(narrowed) > 0 {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				} else if !litHasSpread {
					// Emit an exact tuple literal (never fall through to homogeneous array literal!).
					args := make([]*schema.Expr, len(al.Elements.Nodes))
					elemTypes := make([]string, len(al.Elements.Nodes))
					for i, el := range al.Elements.Nodes {
						le := c.lowerExpr(el, "", scope)
						args[i] = le
						elemTypes[i] = le.Type
					}
					return &schema.Expr{Kind: "tuple_lit", Type: "[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
				}
			} else if len(arrElems) > 0 && len(matchedTuples) > 0 {
				var narrowed []string
				for _, cand := range matchedTuples {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					compat := true
					for i, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ct[i]) {
							compat = false
							break
						}
					}
					if compat {
						narrowed = append(narrowed, cand)
					}
				}
				var compatArrElems []string
				for _, ae := range arrElems {
					compat := true
					for _, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ae) {
							compat = false
							break
						}
					}
					if compat {
						compatArrElems = append(compatArrElems, ae)
					}
				}
				if len(narrowed) > 0 && (len(compatArrElems) == 0 || checker.IsTupleType(c.check.GetTypeAtLocation(node))) {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				} else if len(compatArrElems) > 0 {
					elemExp = pickBestArrElem(compatArrElems)
					hasElem = true
				} else if len(narrowed) > 0 {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				}
			}
		}
	}
	if isTupleExp {
		args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
		slotIdx := 0
		for _, el := range al.Elements.Nodes {
			et := ""
			if slotIdx < len(tupleElems) && el.Kind != ast.KindSpreadElement {
				et = tupleElems[slotIdx]
			}
			le := c.lowerExpr(el, et, scope)
			if le.Kind == "spread" {
				if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(le.Type)); len(sTuple) > 0 {
					for _, se := range sTuple {
						if slotIdx < len(tupleElems) {
							c.checkScalarCompat(tupleElems[slotIdx], se, sf, el)
						}
						slotIdx++
					}
				} else if sElems := spreadElemTypes(le.Type); len(sElems) > 0 {
					for j := slotIdx; j < len(tupleElems); j++ {
						for _, se := range sElems {
							c.checkScalarCompat(tupleElems[j], se, sf, el)
						}
					}
				}
			} else {
				if et != "" {
					c.checkScalarCompat(et, le.Type, sf, el)
				}
				slotIdx++
			}
			args = append(args, le)
		}
		return &schema.Expr{Kind: "tuple_lit", Type: tupleTarget, Args: args, Span: sp}
	}
	if !hasElem && len(al.Elements.Nodes) == 0 {
		// Empty array literal with no indexable contextual annotation (`const a = []`, `const a: unknown = []`, `g([])`):
		// inspect checker type and never fabricate `Array<f64>`.
		t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), scope.fn.checkerSubst, 0)
		if _, _, isTup := types.ParseTupleOrEmpty(t); isTup {
			return &schema.Expr{Kind: "tuple_lit", Type: t, Span: sp}
		}
		if ae, ok := types.ExtractIndexableElem(t); ok {
			elemExp = ae
			hasElem = true
		} else {
			elemExp = "never"
			hasElem = true
		}
	}
	if !hasElem && len(al.Elements.Nodes) > 0 {
		// Check if checker says this is a tuple (e.g. `as const` or inferred tuple context) when unannotated
		if expectedType == "" && checker.IsTupleType(c.check.GetTypeAtLocation(node)) {
			args := make([]*schema.Expr, len(al.Elements.Nodes))
			elemTypes := make([]string, len(al.Elements.Nodes))
			for i, el := range al.Elements.Nodes {
				le := c.lowerExpr(el, "", scope)
				args[i] = le
				elemTypes[i] = le.Type
			}
			return &schema.Expr{Kind: "tuple_lit", Type: "[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
		}
		// Uncontextualized or non-indexable target (e.g. `const xs = [x]`, `[1, ...xs]`, `Object = [1 as i8, 2.5 as f32]`):
		// preserve exact fixed-width scalars and ALWAYS enforce scalar-mixing checks!
		litHint := ""
		for _, el := range al.Elements.Nodes {
			if schema.IsNumericLiteralNode(el) {
				continue
			}
			if el.Kind == ast.KindSpreadElement {
				if se := spreadElemTypes(c.inferExprHirType(el.AsSpreadElement().Expression, scope)); len(se) > 0 {
					if se[0] != "" && se[0] != "unknown" {
						litHint = se[0]
						break
					}
				}
				continue
			}
			if ht := c.inferExprHirType(el, scope); ht != "" && ht != "unknown" {
				litHint = ht
				break
			}
		}
		args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
		inferredElem := ""
		for _, el := range al.Elements.Nodes {
			hint := ""
			if schema.IsNumericLiteralNode(el) && prelude.ScalarTypes[litHint] && litHint != "bool" {
				hint = litHint
			}
			le := c.lowerExpr(el, hint, scope)
			elTypes := []string{le.Type}
			if le.Kind == "spread" {
				if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(le.Type)); isTup && len(tupElems) == 0 {
					elTypes = nil
				} else if se := spreadElemTypes(le.Type); len(se) > 0 {
					elTypes = se
				}
			}
			for _, elType := range elTypes {
				if elType == "unknown" || slices.Contains(types.SplitUnionTopLevel(elType), "unknown") {
					inferredElem = "unknown"
					continue
				}
				if elType != "" && inferredElem != "unknown" {
					if inferredElem == "" {
						inferredElem = elType
					} else if inferredElem != elType {
						if prelude.ScalarTypes[inferredElem] && prelude.ScalarTypes[elType] && inferredElem != "bool" && elType != "bool" {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("array literal cannot mix distinct fixed-width scalar types '%s' and '%s'", inferredElem, elType), sf, el)
						} else {
							inferredElem = mergeHirUnionTypes(inferredElem, elType)
						}
					}
				}
			}
			args = append(args, le)
		}
		if inferredElem == "" {
			inferredElem = "never"
		}
		scope.fn.effects["alloc"] = true
		return &schema.Expr{Kind: "array_lit", Type: "Array<" + inferredElem + ">", Args: args, Span: sp}
	}
	args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
	inferredElem := elemExp
	for _, el := range al.Elements.Nodes {
		elHint := elemExp
		if el.Kind == ast.KindSpreadElement {
			elHint = ""
		}
		le := c.lowerExpr(el, elHint, scope)
		if hasElem && elemExp != "" {
			if le.Kind == "spread" {
				for _, se := range spreadElemTypes(le.Type) {
					c.checkScalarCompat(elemExp, se, sf, el)
				}
			} else {
				c.checkScalarCompat(elemExp, le.Type, sf, el)
			}
		}
		args = append(args, le)
	}
	if inferredElem == "" {
		inferredElem = "never"
	}
	scope.fn.effects["alloc"] = true
	return &schema.Expr{Kind: "array_lit", Type: "Array<" + inferredElem + ">", Args: args, Span: sp}
}

func (c *hirCompiler) collectSpreadProps(spreadType string) []schema.Field {
	base := types.RemoveNullishUnion(spreadType)
	if td := c.typeByID[base]; td != nil {
		return c.collectReadableTypeProps(td)
	}
	parts := types.SplitUnionTopLevel(base)
	if len(parts) <= 1 {
		return nil
	}
	propOrder := []string{}
	propTypes := map[string][]string{}
	propCount := map[string]int{}
	validArms := 0
	for _, p := range parts {
		td := c.typeByID[p]
		if td == nil {
			continue
		}
		validArms++
		for _, f := range c.collectReadableTypeProps(td) {
			if _, ok := propTypes[f.Name]; !ok {
				propOrder = append(propOrder, f.Name)
			}
			propTypes[f.Name] = append(propTypes[f.Name], f.Type)
			propCount[f.Name]++
		}
	}
	if validArms == 0 {
		return nil
	}
	out := make([]schema.Field, 0, len(propOrder))
	for _, k := range propOrder {
		ft := types.CanonicalUnion(propTypes[k])
		opt := propCount[k] < validArms
		if opt {
			ft = types.AddUndefinedUnion(ft)
		}
		out = append(out, schema.Field{Name: k, Type: ft, Optional: opt})
	}
	return out
}

func (c *hirCompiler) lowerObjectLiteral(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	ol := node.AsObjectLiteralExpression()
	sf := scope.fn.file
	scope.fn.effects["alloc"] = true
	props := make([]schema.ObjProp, 0, len(ol.Properties.Nodes))
	nonNullExp := types.RemoveNullishUnion(expectedType)
	isMultiUnionExp := expectedType != "" && len(types.SplitUnionTopLevel(nonNullExp)) > 1
	propCtxExp := expectedType
	var multiUnionFieldHint map[string]string
	if isMultiUnionExp {
		// Do not contextualize object literal properties with an arbitrary union arm;
		// infer agreed field types ONLY when all structurally matching arms share the exact same field type!
		propCtxExp = ""
		litHasSpread := false
		litKeys := map[string]bool{}
		for _, p := range ol.Properties.Nodes {
			switch p.Kind {
			case ast.KindPropertyAssignment:
				if k, ok := schema.SafePropNameText(p.AsPropertyAssignment().Name()); ok {
					litKeys[k] = true
				}
			case ast.KindShorthandPropertyAssignment:
				if k, ok := schema.SafePropNameText(p.AsShorthandPropertyAssignment().Name()); ok {
					litKeys[k] = true
				}
			case ast.KindSpreadAssignment:
				litHasSpread = true
			}
		}
		if !litHasSpread && len(litKeys) > 0 {
			var candArms []*schema.TypeDecl
			for _, part := range types.SplitUnionTopLevel(nonNullExp) {
				td := c.typeByID[part]
				if td == nil {
					continue
				}
				c.ensureTypePopulated(td)
				armMatch := true
				for k := range litKeys {
					if schema.FindFieldIndex(td, k) < 0 && c.findMethod(td, k, "setter") == nil {
						armMatch = false
						break
					}
				}
				if armMatch {
					for _, f := range td.Fields {
						if !f.Optional && !litKeys[f.Name] {
							armMatch = false
							break
						}
					}
				}
				if armMatch {
					candArms = append(candArms, td)
				}
			}
			if len(candArms) > 0 {
				multiUnionFieldHint = map[string]string{}
				for k := range litKeys {
					agreed := ""
					ok := true
					for _, td := range candArms {
						ft, _ := c.resolveMemberField(td.ID, k)
						if ft == "" || ft == "unknown" {
							ok = false
							break
						}
						if agreed == "" {
							agreed = ft
						} else if agreed != ft {
							ok = false
							break
						}
					}
					if ok && agreed != "" {
						multiUnionFieldHint[k] = agreed
					}
				}
			}
		}
	}
	fieldOrder := []string{}
	fieldMap := map[string]string{}
	setField := func(k, t string) {
		if _, exists := fieldMap[k]; !exists {
			fieldOrder = append(fieldOrder, k)
		}
		fieldMap[k] = t
	}
	hasSpread := false
	explicitKeys := map[string]bool{}
	var spreadRecordVals []string
	collectRecordSpreadVals := func(t string) bool {
		found := false
		for _, part := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
			if _, rv, isRec := types.ParseTwoGenericArgs(part, "Record"); isRec && rv != "" {
				spreadRecordVals = append(spreadRecordVals, rv)
				found = true
			} else if ov := c.structLitOpenVal[part]; ov != "" {
				spreadRecordVals = append(spreadRecordVals, ov)
				found = true
			}
		}
		return found
	}
	resolvePropCtxType := func(ownerT, k string) string {
		if ft, _ := c.resolveMemberField(ownerT, k); ft != "" && ft != "unknown" {
			return ft
		}
		if td := c.typeByID[types.RemoveNullishUnion(ownerT)]; td != nil {
			c.ensureTypePopulated(td)
			if ms := c.findMethod(td, k, "method"); ms != nil {
				ps, rt := c.resolveMethodSlotSig(*ms)
				sig := types.FormatFnSigType(ps, rt)
				if ms.Optional {
					return types.AddUndefinedUnion(sig)
				}
				return sig
			}
			if ss := c.findMethod(td, k, "setter"); ss != nil {
				ps, _ := c.resolveMethodSlotSig(*ss)
				if len(ps) > 0 && ps[0] != "" {
					return ps[0]
				}
			}
		}
		return ""
	}
	// Preserve strict source evaluation order!
	for _, p := range ol.Properties.Nodes {
		switch p.Kind {
		case ast.KindPropertyAssignment:
			pa := p.AsPropertyAssignment()
			k, ok := schema.SafePropNameText(pa.Name())
			if !ok {
				if k != "__proto__" {
					c.addError("r01-forbid-computed-prop", "r01-input-boundary", "semantic",
						"computed property names are forbidden in tsfg", sf, pa.Name())
				}
				continue
			}
			fType := resolvePropCtxType(propCtxExp, k)
			if fType == "" && multiUnionFieldHint != nil {
				fType = multiUnionFieldHint[k]
			}
			val := c.lowerExpr(pa.Initializer, fType, scope)
			recordedT := val.Type
			if fType != "" {
				hadErr, captured := c.runSpeculative(func() {
					c.checkScalarCompat(fType, val.Type, sf, pa.Initializer)
				})
				for _, d := range captured {
					c.appendDiag(d)
				}
				// For fresh unaliased object literals targeting a union field (e.g. optional `b?: f32` -> `f32|undefined`
				// or nullable `next: Node | null`), preserve the contextual slot union type once validated so
				// downstream `checkMutableSlotInvariant` does not spuriously reject the fresh literal.
				if !hadErr && val.Type != "unknown" && len(types.SplitUnionTopLevel(fType)) > 1 {
					recordedT = fType
				}
			}
			setField(k, recordedT)
			explicitKeys[k] = true
			props = append(props, schema.ObjProp{Key: k, Value: val})
		case ast.KindShorthandPropertyAssignment:
			spa := p.AsShorthandPropertyAssignment()
			k, ok := schema.SafePropNameText(spa.Name())
			if !ok {
				continue
			}
			// Use GetShorthandAssignmentValueSymbol so `{ x }` resolves to the lexical variable `x`
			// instead of the object property symbol (fixing outer-variable closure capture!).
			valSym := c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(p))
			val := c.lowerIdentifierWithSym(valSym, k, spa.Name(), scope, schema.NodeSpan(sf, p))
			recordedT := val.Type
			fType := resolvePropCtxType(propCtxExp, k)
			if fType == "" && multiUnionFieldHint != nil {
				fType = multiUnionFieldHint[k]
			}
			if fType != "" {
				hadErr, captured := c.runSpeculative(func() {
					c.checkScalarCompat(fType, val.Type, sf, p)
				})
				for _, d := range captured {
					c.appendDiag(d)
				}
				if !hadErr && val.Type != "unknown" && len(types.SplitUnionTopLevel(fType)) > 1 {
					recordedT = fType
				}
			}
			setField(k, recordedT)
			explicitKeys[k] = true
			props = append(props, schema.ObjProp{Key: k, Value: val})
		case ast.KindSpreadAssignment:
			hasSpread = true
			sa := p.AsSpreadAssignment()
			val := c.lowerExpr(sa.Expression, "", scope)
			// Reject spreading non-object/builtin/container/primitive values (`{ ...arr }`, `{ ...map }`, `{ ...123 }`, `{ ...str }`).
			spreadNonNull := types.RemoveNullishUnion(val.Type)
			if spreadNonNull != "" && spreadNonNull != "never" {
				for _, arm := range types.SplitUnionTopLevel(spreadNonNull) {
					if arm == "" || arm == "never" || arm == "null" || arm == "undefined" {
						continue
					}
					if types.ScratchTypeHasAny(arm) {
						c.addError("r03-scratch-escape", "r03-scratch", "semantic",
							fmt.Sprintf("cannot spread non-escaping scratch type '%s' into an object literal", arm), sf, p)
						continue
					}
					if types.SpanTypeHasAny(arm) {
						c.addError("r01-span-escape", "r01-spans", "types",
							fmt.Sprintf("cannot spread non-escaping borrow view '%s' into an object literal", arm), sf, p)
						continue
					}
					if c.typeByID[arm] != nil {
						continue
					}
					if _, _, isRec := types.ParseTwoGenericArgs(arm, "Record"); isRec {
						continue
					}
					c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
						fmt.Sprintf("object spread '...expr' requires a class, interface, struct, or Record type, got '%s'", arm), sf, p)
				}
			}
			if collectRecordSpreadVals(val.Type) {
				// A later open Record<K, V> spread can overwrite any previously specified explicit key!
				for k := range explicitKeys {
					delete(explicitKeys, k)
				}
			}
			for _, sfField := range c.collectSpreadProps(val.Type) {
				setField(sfField.Name, sfField.Type)
			}
			props = append(props, schema.ObjProp{Spread: true, Value: val})
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			c.addError("r01-unsupported-obj-method", "r01-expressions", "lowering",
				"object literal methods and accessors are not supported in tsfg; declare a class instead", sf, p)
		default:
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("unsupported object literal element '%s' in tsfg", p.Kind.String()), sf, p)
		}
	}
	// Resolve nominal or synthesized struct_lit type preserving exact fixed-width field scalars
	// (including open Record<K, V> spreads & non-nullish union targets so caller checkScalarCompat validates the actual literal!).
	objType := expectedType
	_, _, isRecordExp := types.ParseTwoGenericArgs(types.RemoveNullishUnion(objType), "Record")
	expHasMethodSlots := false
	if expTD := c.typeByID[objType]; expTD != nil && len(expTD.Methods) > 0 {
		expHasMethodSlots = true
	}
	_, isPromiseExp := types.ExtractPromiseElem(types.RemoveNullishUnion(objType))
	isBuiltinExp := types.IsKnownBuiltinContainer(types.RemoveNullishUnion(objType)) || isPromiseExp
	// Align fresh object literals targeting an interface or struct_lit layout (e.g. `interface O { a: i32; b?: i32; }`)
	// with the target's exact field order and slot count so omitted optional fields initialize to `undefined`.
	adoptTargetID := ""
	if !hasSpread && !isMultiUnionExp && !isRecordExp && !isBuiltinExp && !expHasMethodSlots && len(spreadRecordVals) == 0 && nonNullExp != "" {
		candID := nonNullExp
		if baseID := c.readonlyViewBase[candID]; baseID != "" {
			candID = baseID
		}
		if expTD := c.typeByID[candID]; expTD != nil && (expTD.Kind == "interface" || expTD.Kind == "struct_lit") && len(expTD.Fields) > 0 && len(expTD.Methods) == 0 {
			c.ensureTypePopulated(expTD)
			allReqPresent := true
			for _, ef := range expTD.Fields {
				if !ef.Optional && !explicitKeys[ef.Name] {
					allReqPresent = false
					break
				}
			}
			allLitInExp := allReqPresent
			if allLitInExp {
				for k := range explicitKeys {
					if schema.FindFieldIndex(expTD, k) < 0 {
						allLitInExp = false
						break
					}
				}
			}
			if allReqPresent && allLitInExp {
				adoptTargetID = candID
			}
		}
	}
	if len(spreadRecordVals) > 0 {
		rvUnion := types.CanonicalUnion(spreadRecordVals)
		spreadRecType := "Record<string," + rvUnion + ">"
		if len(fieldOrder) == 0 {
			objType = spreadRecType
		} else {
			// Widen any key that can be overwritten by a later open Record spread
			for _, k := range fieldOrder {
				if !explicitKeys[k] {
					fieldMap[k] = types.CanonicalUnion([]string{fieldMap[k], rvUnion})
				}
			}
			if expectedType != "" {
				expClean := types.RemoveNullishUnion(expectedType)
				if _, _, isRec := types.ParseTwoGenericArgs(expClean, "Record"); isRec || len(types.SplitUnionTopLevel(expectedType)) > 1 {
					c.checkScalarCompat(expectedType, spreadRecType, sf, node)
				} else if expTD := c.typeByID[expClean]; expTD != nil {
					c.ensureTypePopulated(expTD)
					for _, f := range expTD.Fields {
						if !explicitKeys[f.Name] {
							c.checkScalarCompat(f.Type, rvUnion, sf, node)
						}
					}
				}
			}
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
			}
			objType = c.internStructLitWithOpenVal(fields, nil, rvUnion)
		}
	} else if adoptTargetID != "" {
		objType = adoptTargetID
	} else if objType == "" || strings.HasPrefix(objType, "iface:") || types.IsNullishUnion(objType) || isMultiUnionExp || hasSpread || isRecordExp || isBuiltinExp || expHasMethodSlots {
		if _, recV, isRec := types.ParseTwoGenericArgs(types.RemoveNullishUnion(expectedType), "Record"); isRec && recV == "unknown" && !hasSpread {
			objType = "Record<string,unknown>"
		} else if len(fieldOrder) > 0 {
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
			}
			objType = c.internStructLit(fields)
		} else if hasSpread {
			objType = c.emptyObjectTypeID()
		} else {
			ct := c.check.GetTypeAtLocation(node)
			objType = c.resolveCheckerType(ct, scope.fn.checkerSubst, 0)
		}
	}
	return &schema.Expr{Kind: "object_lit", Type: objType, Props: props, Span: sp}
}

func (c *hirCompiler) lowerDestructuringAssign(lhsNode, rhsNode *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	rhs := c.lowerExpr(rhsNode, "", scope)
	tmpSrc := fb.allocTemp("dsrc", rhs.Type, sp)
	srcLocal := &schema.Expr{Kind: "local", Type: rhs.Type, Name: tmpSrc, Span: sp}
	steps := []*schema.Expr{
		{Kind: "assign", Type: rhs.Type, Op: "=", Left: srcLocal, Right: rhs, Span: sp},
	}
	steps = append(steps, c.lowerDestructuringAssignFromExpr(lhsNode, srcLocal, rhs.Type, scope, sp)...)
	steps = append(steps, srcLocal)
	return &schema.Expr{Kind: "seq", Type: rhs.Type, Args: steps, Span: sp}
}

func (c *hirCompiler) lowerDestructuringAssignFromExpr(lhsNode *ast.Node, srcExpr *schema.Expr, srcType string, scope *hirScope, sp schema.Span) []*schema.Expr {
	fb := scope.fn
	sf := fb.file
	var steps []*schema.Expr
	var assignTarget func(target *ast.Node, val *schema.Expr, valType string)
	assignTarget = func(target *ast.Node, val *schema.Expr, valType string) {
		if target == nil || target.Kind == ast.KindOmittedExpression {
			return
		}
		for target.Kind == ast.KindParenthesizedExpression {
			target = target.AsParenthesizedExpression().Expression
		}
		if target.Kind == ast.KindSpreadElement || target.Kind == ast.KindSpreadAssignment {
			c.addError("r01-unsupported-rest", "r01-destructuring", "types",
				"rest elements (...rest) in destructuring assignment are not supported in tsfg", sf, target)
			return
		}
		if target.Kind == ast.KindBinaryExpression && target.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
			be := target.AsBinaryExpression()
			val = c.lowerDefaultOnUndefined(fb, val, valType, be.Right, scope, sf, schema.NodeSpan(sf, target))
			valType = val.Type
			target = be.Left
		}
		switch target.Kind {
		case ast.KindArrayLiteralExpression:
			al := target.AsArrayLiteralExpression()
			nestedTmp := fb.allocTemp("darr", valType, schema.NodeSpan(sf, target))
			nestedLocal := &schema.Expr{Kind: "local", Type: valType, Name: nestedTmp, Span: schema.NodeSpan(sf, target)}
			steps = append(steps, &schema.Expr{Kind: "assign", Type: valType, Op: "=", Left: nestedLocal, Right: val, Span: schema.NodeSpan(sf, target)})
			for i, el := range al.Elements.Nodes {
				if el.Kind == ast.KindOmittedExpression {
					continue
				}
				if el.Kind == ast.KindSpreadElement {
					se := el.AsSpreadElement()
					restT := resolveArrayRestSliceType(valType, i)
					fb.effects["alloc"] = true
					sliceExpr := &schema.Expr{
						Kind: "arr_op", Op: "slice", Type: restT, Receiver: nestedLocal,
						Args: []*schema.Expr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: schema.NodeSpan(sf, el)}},
						Span: schema.NodeSpan(sf, el),
					}
					assignTarget(se.Expression, sliceExpr, restT)
					continue
				}
				elT := resolveIndexedSlotType(valType, i)
				unwrappedEl := el
				for unwrappedEl.Kind == ast.KindParenthesizedExpression {
					unwrappedEl = unwrappedEl.AsParenthesizedExpression().Expression
				}
				hasDefault := unwrappedEl.Kind == ast.KindBinaryExpression && unwrappedEl.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken
				elemExpr, elemT := c.lowerBoundedArrayDestrElem(nestedLocal, valType, i, elT, hasDefault, schema.NodeSpan(sf, el))
				assignTarget(el, elemExpr, elemT)
			}
		case ast.KindObjectLiteralExpression:
			ol := target.AsObjectLiteralExpression()
			nestedTmp := fb.allocTemp("dobj", valType, schema.NodeSpan(sf, target))
			nestedLocal := &schema.Expr{Kind: "local", Type: valType, Name: nestedTmp, Span: schema.NodeSpan(sf, target)}
			steps = append(steps, &schema.Expr{Kind: "assign", Type: valType, Op: "=", Left: nestedLocal, Right: val, Span: schema.NodeSpan(sf, target)})
			for _, prop := range ol.Properties.Nodes {
				switch prop.Kind {
				case ast.KindSpreadAssignment:
					c.addError("r01-unsupported-rest", "r01-destructuring", "types",
						"rest elements (...rest) in destructuring assignment are not supported in tsfg", sf, prop)
				case ast.KindShorthandPropertyAssignment:
					spa := prop.AsShorthandPropertyAssignment()
					key, ok := schema.SafePropNameText(spa.Name())
					if !ok {
						continue
					}
					propExpr, fT, writeOnly := c.lowerMemberReadForDestr(nestedLocal, valType, key, fb, sf, prop)
					if writeOnly {
						continue
					}
					if spa.ObjectAssignmentInitializer != nil {
						propExpr = c.lowerDefaultOnUndefined(fb, propExpr, fT, spa.ObjectAssignmentInitializer, scope, sf, schema.NodeSpan(sf, prop))
						fT = propExpr.Type
					}
					assignTarget(spa.Name(), propExpr, fT)
				case ast.KindPropertyAssignment:
					pa := prop.AsPropertyAssignment()
					key, ok := schema.SafePropNameText(pa.Name())
					if !ok {
						continue
					}
					propExpr, fT, writeOnly := c.lowerMemberReadForDestr(nestedLocal, valType, key, fb, sf, prop)
					if writeOnly {
						continue
					}
					assignTarget(pa.Initializer, propExpr, fT)
				}
			}
		case ast.KindPropertyAccessExpression:
			pa := target.AsPropertyAccessExpression()
			prop := c.propAccessMemberName(pa.Name())
			if pa.Expression.Kind == ast.KindSuperKeyword {
				if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
					if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
						c.ensureTypePopulated(baseTD)
						var recvExpr *schema.Expr
						if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
							recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
						} else {
							recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
						}
						if setter := c.findMethod(baseTD, prop, "setter"); setter != nil {
							paramT := ""
							if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
								paramT = sFn.Params[1].Type
							} else if len(setter.ParamTypes) > 0 {
								paramT = setter.ParamTypes[0]
							}
							if paramT == "" {
								paramT, _ = c.resolveMemberField(baseTD.ID, prop)
							}
							c.checkScalarCompat(paramT, valType, sf, target)
							if setter.FunctionID != "" {
								fb.directCalls[setter.FunctionID] = true
								if strings.HasPrefix(setter.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							steps = append(steps, &schema.Expr{
								Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID,
								OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
							})
							return
						}
						fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
						c.checkScalarCompat(fType, valType, sf, target)
						steps = append(steps, &schema.Expr{
							Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: baseTD.ID,
							FieldIndex: fIdx, Receiver: recvExpr, Right: val, Span: schema.NodeSpan(sf, target),
						})
						return
					}
				}
			}
			propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
			if _, isGlobal := c.globalDecls[propSym]; !isGlobal {
				if _, sSetterFn, _, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
					paramT := ""
					setterID := ""
					if sSetterFn != nil {
						setterID = sSetterFn.ID
						if len(sSetterFn.Params) >= 1 {
							paramT = sSetterFn.Params[0].Type
						}
					} else if sSetterSlot != nil {
						setterID = sSetterSlot.FunctionID
						if len(sSetterSlot.ParamTypes) > 0 {
							paramT = sSetterSlot.ParamTypes[0]
						}
					}
					c.checkScalarCompat(paramT, valType, sf, target)
					if setterID != "" {
						fb.directCalls[setterID] = true
						if strings.HasPrefix(setterID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					steps = append(steps, &schema.Expr{
						Kind: "call", Type: "void", Name: prop, Target: setterID,
						Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
					})
					return
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				recvType := c.narrowUnionTypeByCFA(recv.Type, pa.Expression, fb.typeSubst, fb.checkerSubst)
				c.checkReadonlyPropertyWrite(recvType, prop, pa.Expression, fb, sf, target)
				c.checkInterveningCallPropWrite(recv, recvType, prop, pa.Expression, sf, target)
				if td := c.typeByID[recvType]; td != nil {
					if setter := c.findMethod(td, prop, "setter"); setter != nil {
						paramT := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							paramT = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							paramT = setter.ParamTypes[0]
						}
						c.checkScalarCompat(paramT, valType, sf, target)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
							if strings.HasPrefix(setter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						steps = append(steps, &schema.Expr{
							Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
							OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recv,
							Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
						})
						return
					}
				}
				if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)); len(unionParts) > 1 {
					for _, arm := range unionParts {
						armT := ""
						if armTD := c.typeByID[arm]; armTD != nil {
							c.ensureTypePopulated(armTD)
							if ss := c.findMethod(armTD, prop, "setter"); ss != nil {
								if ss.FunctionID != "" {
									fb.directCalls[ss.FunctionID] = true
									if strings.HasPrefix(ss.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								if sFn := c.fnByID[ss.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
									armT = sFn.Params[1].Type
								} else if len(ss.ParamTypes) > 0 {
									armT = ss.ParamTypes[0]
								}
							}
						}
						if armT == "" {
							armT, _ = c.resolveMemberField(arm, prop)
						}
						c.checkScalarCompat(armT, valType, sf, target)
					}
					fType, _ := c.resolveMemberField(recvType, prop)
					steps = append(steps, &schema.Expr{
						Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
						FieldIndex: -1, Receiver: recv, Right: val, Span: schema.NodeSpan(sf, target),
					})
					return
				}
				fType, fIdx := c.resolveMemberField(recvType, prop)
				c.checkScalarCompat(fType, valType, sf, target)
				steps = append(steps, &schema.Expr{
					Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
					FieldIndex: fIdx, Receiver: recv, Right: val, Span: schema.NodeSpan(sf, target),
				})
				return
			}
			lhs := c.lowerAssignTargetExpr(target, scope)
			c.recordWriteEffect(lhs, fb)
			c.checkScalarCompat(lhs.Type, valType, sf, target)
			steps = append(steps, &schema.Expr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: val, Span: schema.NodeSpan(sf, target)})
		default:
			lhs := c.lowerAssignTargetExpr(target, scope)
			c.recordWriteEffect(lhs, fb)
			if lhs.Kind == "elem_get" {
				c.validateElemWrite(lhs, "=", valType, false, false, sf, target, target)
				steps = append(steps, &schema.Expr{
					Kind: "elem_set", Type: lhs.Type, Op: "=", Receiver: lhs.Receiver,
					Args: append(lhs.Args, val), Span: schema.NodeSpan(sf, target),
				})
			} else {
				c.checkScalarCompat(lhs.Type, valType, sf, target)
				steps = append(steps, &schema.Expr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: val, Span: schema.NodeSpan(sf, target)})
			}
		}
	}
	assignTarget(lhsNode, srcExpr, srcType)
	return steps
}
