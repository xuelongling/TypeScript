// SPDX-License-Identifier: Apache-2.0
// Intra-procedural owner points-to dataflow and backward real-last-use-point span liveness.
package borrow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) checkFunctionActiveBorrows(
	hf *schema.Function,
	summaries map[string]*fnBorrowSummary,
	transitiveCaptures map[string][]schema.Capture,
	lex *hirLexicalMap,
	syncClosureIDs map[string]bool,
	syncParentCtx map[string]*syncClosureParentCtx,
	emitConflict func(msg string, sp schema.Span),
	emitEscape func(msg string, sp schema.Span),
) {
	pCtx := syncParentCtx[hf.ID]
	hasAnySpan := false
	for _, p := range hf.Params {
		if types.SpanTypeHasAny(p.Type) {
			hasAnySpan = true
			break
		}
	}
	if !hasAnySpan {
		for _, capVar := range transitiveCaptures[hf.ID] {
			if types.SpanTypeHasAny(capVar.Type) {
				hasAnySpan = true
				break
			}
		}
	}
	if !hasAnySpan {
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && types.SpanTypeHasAny(st.Type) {
				hasAnySpan = true
			}
		}, func(e *schema.Expr) {
			if hasAnySpan {
				return
			}
			if e.Kind == "read_span" || e.Kind == "mut_span" || (e.Kind == "string_view" && types.SpanTypeHasAny(e.Type)) || types.SpanTypeHasAny(e.Type) {
				hasAnySpan = true
				return
			}
			switch e.Kind {
			case "call", "method_call", "super_method", "new", "super_ctor":
				targets, _ := c.resolveCallTargets(e)
				for _, tid := range targets {
					if calleeFn := c.fnByID[tid]; calleeFn != nil {
						for _, p := range calleeFn.Params {
							if types.SpanTypeHasAny(p.Type) {
								hasAnySpan = true
								return
							}
						}
					}
				}
			case "call_indirect", "opt_call":
				if e.Receiver != nil {
					if ps, _, ok := types.ParseFnSigType(types.RemoveNullishUnion(e.Receiver.Type)); ok {
						for _, pt := range ps {
							if types.SpanTypeHasAny(pt) {
								hasAnySpan = true
								return
							}
						}
					}
				}
			}
		})
	}
	if !hasAnySpan && len(syncClosureIDs) == 0 {
		return
	}

	// 1. Points-to / owner-root analysis for arrays, spans, and function values inside `hf`.
	_, resolveFnVal, _ := c.collectFnValueTargets(hf, lex)
	allocIDs := map[*schema.Expr]string{}
	allocHeapKeys := map[string][]string{}
	heapEscapedAllocs := map[string]bool{}
	allocSeq := 0
	varOwners := map[string]map[string]bool{}
	spanVars := map[string]*spanBorrowInfo{}

	for _, p := range hf.Params {
		if hasAnyArrayLikeArm(p.Type) {
			o := map[string]bool{"var:" + p.Name: true}
			addHeapKeys(o, c.arrayElemHeapKeys(p.Type))
			varOwners[p.Name] = o
		} else if types.SpanTypeHasAny(p.Type) {
			hks := c.arrayElemHeapKeys(p.Type)
			o := map[string]bool{"span_param:" + hf.ID + ":" + p.Name: true}
			addHeapKeys(o, hks)
			spanVars[p.Name] = &spanBorrowInfo{
				owners:   o,
				isMut:    types.SpanTypeIsMut(p.Type),
				heapKeys: hks,
				span:     hf.Span,
			}
		}
	}
	for _, capVar := range transitiveCaptures[hf.ID] {
		if hasAnyArrayLikeArm(capVar.Type) {
			if pCtx != nil && len(pCtx.parentVarOwners[capVar.Name]) > 0 {
				varOwners[capVar.Name] = copyStringBoolMap(pCtx.parentVarOwners[capVar.Name])
			} else {
				o := map[string]bool{"var:" + capVar.Name: true}
				addHeapKeys(o, c.arrayElemHeapKeys(capVar.Type))
				varOwners[capVar.Name] = o
			}
		} else if types.SpanTypeHasAny(capVar.Type) {
			hks := c.arrayElemHeapKeys(capVar.Type)
			if pCtx != nil && pCtx.parentSpanVars[capVar.Name] != nil {
				ps := pCtx.parentSpanVars[capVar.Name]
				if len(ps.heapKeys) > 0 {
					hks = slices.Clone(ps.heapKeys)
				}
				spanVars[capVar.Name] = &spanBorrowInfo{
					owners:   copyStringBoolMap(ps.owners),
					isMut:    ps.isMut || types.SpanTypeIsMut(capVar.Type),
					heapKeys: hks,
					span:     hf.Span,
				}
			} else {
				o := map[string]bool{"span_cap:" + capVar.Name: true}
				addHeapKeys(o, hks)
				spanVars[capVar.Name] = &spanBorrowInfo{
					owners:   o,
					isMut:    types.SpanTypeIsMut(capVar.Type),
					heapKeys: hks,
					span:     hf.Span,
				}
			}
		}
	}

	var exprMayHoldArray func(e *schema.Expr) bool
	exprMayHoldArray = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		if hasAnyArrayLikeArm(e.Type) || types.RemoveNullishUnion(e.Type) == "unknown" || types.RemoveNullishUnion(e.Type) == "any" {
			return true
		}
		switch e.Kind {
		case "array_lit":
			return true
		case "local", "env_var":
			return len(varOwners[lex.varKeyOfExpr(e)]) > 0
		case "cast", "non_null", "spread":
			return exprMayHoldArray(e.Left)
		case "ternary":
			return exprMayHoldArray(e.Then) || exprMayHoldArray(e.Else)
		case "nullish":
			return exprMayHoldArray(e.Left) || exprMayHoldArray(e.Right)
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				return exprMayHoldArray(e.Left) || exprMayHoldArray(e.Right)
			}
		case "seq":
			if len(e.Args) > 0 {
				return exprMayHoldArray(e.Args[len(e.Args)-1])
			}
			return false
		case "assign":
			return exprMayHoldArray(e.Right)
		case "prop_get", "opt_prop", "elem_get", "opt_elem", "global":
			return types.RemoveNullishUnion(e.Type) == "unknown"
		}
		return false
	}

	heapKeysOrAny := func(ty string) []string {
		hks := c.arrayElemHeapKeys(ty)
		if len(hks) == 0 {
			return []string{"heap:any"}
		}
		return hks
	}

	var exprOwners func(e *schema.Expr) map[string]bool
	exprOwners = func(e *schema.Expr) map[string]bool {
		if e == nil {
			return nil
		}
		switch e.Kind {
		case "int_lit", "float_lit", "bool_lit", "str_lit", "null", "undef":
			return nil
		case "cast", "non_null", "spread":
			return exprOwners(e.Left)
		case "assign":
			return exprOwners(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprOwners(e.Args[len(e.Args)-1])
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "array_lit", "str_op":
			if e.Kind == "str_op" && e.Type != "string" {
				out := map[string]bool{}
				addHeapKeys(out, heapKeysOrAny(e.Type))
				return out
			}
			id, ok := allocIDs[e]
			if !ok {
				allocSeq++
				id = fmt.Sprintf("alloc:%s:%d", hf.ID, allocSeq)
				allocIDs[e] = id
				allocHeapKeys[id] = heapKeysOrAny(e.Type)
			}
			out := map[string]bool{id: true}
			if heapEscapedAllocs[id] {
				addHeapKeys(out, allocHeapKeys[id])
			}
			return out
		case "local", "env_var":
			k := lex.varKeyOfExpr(e)
			if o := varOwners[k]; len(o) > 0 {
				return copyStringBoolMap(o)
			}
			if sv := spanVars[k]; sv != nil {
				return copyStringBoolMap(sv.owners)
			}
			out := map[string]bool{"var:" + k: true}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "global":
			out := map[string]bool{"global:" + e.Target: true}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "prop_get", "opt_prop":
			root := "field:" + e.Name
			if e.Receiver != nil && e.Receiver.Kind == "this" {
				root = "this." + e.Name
			} else if e.Receiver != nil && e.Receiver.Kind == "global" {
				root = "global:" + e.Receiver.Target + "." + e.Name
			} else if e.Receiver != nil && (e.Receiver.Kind == "local" || e.Receiver.Kind == "env_var") {
				root = "var:" + lex.varKeyOfExpr(e.Receiver) + "." + e.Name
			}
			out := map[string]bool{root: true}
			if e.Receiver != nil && e.Receiver.Kind == "global" {
				out["global:"+e.Receiver.Target] = true
			}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "ternary":
			out := map[string]bool{}
			mergeOwnerSets(out, exprOwners(e.Then))
			mergeOwnerSets(out, exprOwners(e.Else))
			return out
		case "nullish":
			out := map[string]bool{}
			mergeOwnerSets(out, exprOwners(e.Left))
			mergeOwnerSets(out, exprOwners(e.Right))
			return out
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				out := map[string]bool{}
				mergeOwnerSets(out, exprOwners(e.Left))
				mergeOwnerSets(out, exprOwners(e.Right))
				return out
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "read_span", "mut_span":
			return exprOwners(e.Receiver)
		case "byte_op":
			if e.Op == "reader_new" || e.Op == "writer_new" {
				if e.Receiver != nil && types.ScratchTypeHasAny(e.Receiver.Type) {
					return map[string]bool{}
				}
				return exprOwners(e.Receiver)
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				return exprOwners(e.Left)
			}
			if e.Type == "string" {
				id, ok := allocIDs[e]
				if !ok {
					allocSeq++
					id = fmt.Sprintf("alloc:%s:%d", hf.ID, allocSeq)
					allocIDs[e] = id
					allocHeapKeys[id] = heapKeysOrAny(e.Type)
				}
				out := map[string]bool{id: true}
				if heapEscapedAllocs[id] {
					addHeapKeys(out, allocHeapKeys[id])
				}
				return out
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		default:
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		}
	}

	var exprSpanInfo func(e *schema.Expr, targetType string) (*spanBorrowInfo, bool)
	exprSpanInfo = func(e *schema.Expr, targetType string) (*spanBorrowInfo, bool) {
		if e == nil {
			return nil, false
		}
		switch e.Kind {
		case "read_span":
			return &spanBorrowInfo{owners: exprOwners(e.Receiver), isMut: false, span: e.Span}, true
		case "mut_span":
			return &spanBorrowInfo{owners: exprOwners(e.Receiver), isMut: true, span: e.Span}, true
		case "byte_op":
			if e.Op == "reader_new" || e.Op == "writer_new" {
				owners := map[string]bool{}
				if e.Receiver != nil && !types.ScratchTypeHasAny(e.Receiver.Type) {
					owners = exprOwners(e.Receiver)
				}
				return &spanBorrowInfo{owners: owners, isMut: e.Op == "writer_new", span: e.Span}, true
			}
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				return &spanBorrowInfo{owners: exprOwners(e.Left), isMut: false, span: e.Span}, true
			}
		case "cast", "non_null":
			if info, ok := exprSpanInfo(e.Left, e.Type); ok {
				return info, true
			}
		case "assign":
			return exprSpanInfo(e.Right, targetType)
		case "seq":
			if len(e.Args) > 0 {
				return exprSpanInfo(e.Args[len(e.Args)-1], targetType)
			}
		case "local", "env_var":
			if sv := spanVars[lex.varKeyOfExpr(e)]; sv != nil {
				return &spanBorrowInfo{owners: copyStringBoolMap(sv.owners), isMut: sv.isMut || types.SpanTypeIsMut(targetType), span: e.Span}, true
			}
		case "ternary":
			i1, ok1 := exprSpanInfo(e.Then, targetType)
			i2, ok2 := exprSpanInfo(e.Else, targetType)
			if ok1 || ok2 {
				out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
				if ok1 {
					mergeOwnerSets(out.owners, i1.owners)
					out.isMut = out.isMut || i1.isMut
				}
				if ok2 {
					mergeOwnerSets(out.owners, i2.owners)
					out.isMut = out.isMut || i2.isMut
				}
				return out, true
			}
		case "nullish":
			i1, ok1 := exprSpanInfo(e.Left, targetType)
			i2, ok2 := exprSpanInfo(e.Right, targetType)
			if ok1 || ok2 {
				out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
				if ok1 {
					mergeOwnerSets(out.owners, i1.owners)
					out.isMut = out.isMut || i1.isMut
				}
				if ok2 {
					mergeOwnerSets(out.owners, i2.owners)
					out.isMut = out.isMut || i2.isMut
				}
				return out, true
			}
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				i1, ok1 := exprSpanInfo(e.Left, targetType)
				i2, ok2 := exprSpanInfo(e.Right, targetType)
				if ok1 || ok2 {
					out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
					if ok1 {
						mergeOwnerSets(out.owners, i1.owners)
						out.isMut = out.isMut || i1.isMut
					}
					if ok2 {
						mergeOwnerSets(out.owners, i2.owners)
						out.isMut = out.isMut || i2.isMut
					}
					return out, true
				}
			}
		}
		if types.SpanTypeHasAny(targetType) || types.SpanTypeHasAny(e.Type) {
			if hasAnyArrayLikeArm(e.Type) {
				return &spanBorrowInfo{owners: exprOwners(e), isMut: types.SpanTypeIsMut(targetType), span: e.Span}, true
			}
		}
		return nil, false
	}

	escapingCapturedVars := map[string]bool{}
	schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
		if e != nil && e.Kind == "closure" {
			clScope := lex.closureScopeKeys[e.Target]
			mapKey := func(name string) string {
				if mapped, ok := clScope[name]; ok && mapped != "" {
					return mapped
				}
				return name
			}
			if !syncClosureIDs[e.Target] {
				for _, capVar := range transitiveCaptures[e.Target] {
					escapingCapturedVars[mapKey(capVar.Name)] = true
				}
			} else if clSum := summaries[e.Target]; clSum != nil {
				for capName := range clSum.escapesCapture {
					escapingCapturedVars[mapKey(capName)] = true
				}
			}
		}
	})

	markOwnersEscapedToHeap := func(owners map[string]bool, changed *bool) {
		for k := range owners {
			if strings.HasPrefix(k, "alloc:") && !heapEscapedAllocs[k] {
				heapEscapedAllocs[k] = true
				*changed = true
			}
		}
	}

	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Expr != nil {
				stKey := lex.varKeyOfStmt(st)
				if types.SpanTypeHasAny(st.Type) || types.SpanTypeHasAny(st.Expr.Type) {
					if info, ok := exprSpanInfo(st.Expr, st.Type); ok {
						hks := c.arrayElemHeapKeys(st.Type)
						if len(hks) == 0 {
							hks = c.arrayElemHeapKeys(st.Expr.Type)
						}
						cur := spanVars[stKey]
						if cur == nil {
							spanVars[stKey] = &spanBorrowInfo{owners: copyStringBoolMap(info.owners), isMut: info.isMut, heapKeys: hks, span: st.Span}
							changed = true
						} else {
							if mergeOwnerSets(cur.owners, info.owners) {
								changed = true
							}
							if info.isMut && !cur.isMut {
								cur.isMut = true
								changed = true
							}
							if len(cur.heapKeys) == 0 && len(hks) > 0 {
								cur.heapKeys = hks
							}
						}
					} else if types.SpanTypeHasAny(st.Type) && spanVars[stKey] == nil {
						spanVars[stKey] = &spanBorrowInfo{owners: map[string]bool{}, isMut: types.SpanTypeIsMut(st.Type), heapKeys: c.arrayElemHeapKeys(st.Type), span: st.Span}
						changed = true
					}
				} else if hasAnyArrayLikeArm(st.Type) || exprMayHoldArray(st.Expr) || slices.Contains(types.SplitUnionTopLevel(types.RemoveNullishUnion(st.Type)), "string") {
					o := exprOwners(st.Expr)
					if escapingCapturedVars[stKey] {
						if o == nil {
							o = map[string]bool{}
						}
						markOwnersEscapedToHeap(o, &changed)
						addHeapKeys(o, heapKeysOrAny(st.Type))
					}
					if varOwners[stKey] == nil {
						varOwners[stKey] = map[string]bool{}
					}
					if mergeOwnerSets(varOwners[stKey], o) {
						changed = true
					}
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "assign":
				if e.Left != nil && (e.Left.Kind == "local" || e.Left.Kind == "env_var") && e.Right != nil {
					lKey := lex.varKeyOfExpr(e.Left)
					if types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type) {
						if info, ok := exprSpanInfo(e.Right, e.Left.Type); ok {
							hks := c.arrayElemHeapKeys(e.Left.Type)
							if len(hks) == 0 {
								hks = c.arrayElemHeapKeys(e.Right.Type)
							}
							cur := spanVars[lKey]
							if cur == nil {
								spanVars[lKey] = &spanBorrowInfo{owners: copyStringBoolMap(info.owners), isMut: info.isMut, heapKeys: hks, span: e.Span}
								changed = true
							} else {
								if mergeOwnerSets(cur.owners, info.owners) {
									changed = true
								}
								if info.isMut && !cur.isMut {
									cur.isMut = true
									changed = true
								}
								if len(cur.heapKeys) == 0 && len(hks) > 0 {
									cur.heapKeys = hks
								}
							}
						}
					} else if hasAnyArrayLikeArm(e.Left.Type) || exprMayHoldArray(e.Right) || slices.Contains(types.SplitUnionTopLevel(types.RemoveNullishUnion(e.Left.Type)), "string") {
						o := exprOwners(e.Right)
						if escapingCapturedVars[lKey] || (e.Left.Kind == "env_var" && e.Left.EnvDepth > 0) {
							if o == nil {
								o = map[string]bool{}
							}
							markOwnersEscapedToHeap(o, &changed)
							addHeapKeys(o, heapKeysOrAny(e.Left.Type))
						}
						if varOwners[lKey] == nil {
							varOwners[lKey] = map[string]bool{}
						}
						if mergeOwnerSets(varOwners[lKey], o) {
							changed = true
						}
					}
				} else if e.Left != nil && e.Left.Kind == "global" && e.Right != nil {
					if exprMayHoldArray(e.Right) {
						markOwnersEscapedToHeap(exprOwners(e.Right), &changed)
					}
				}
			case "closure":
				if clSum := summaries[e.Target]; clSum != nil {
					clScope := lex.closureScopeKeys[e.Target]
					mapKey := func(name string) string {
						if mapped, ok := clScope[name]; ok && mapped != "" {
							return mapped
						}
						return name
					}
					for spanCap, srcs := range clSum.assignsSpanCapture {
						sk := mapKey(spanCap)
						if sv := spanVars[sk]; sv != nil {
							for src := range srcs {
								if src == "*" {
									hks := sv.heapKeys
									if len(hks) == 0 {
										hks = []string{"heap:any"}
									}
									if addHeapKeys(sv.owners, hks) {
										changed = true
									}
								} else {
									srcK := mapKey(src)
									if o := varOwners[srcK]; len(o) > 0 {
										if mergeOwnerSets(sv.owners, o) {
											changed = true
										}
									} else if sv2 := spanVars[srcK]; sv2 != nil {
										if mergeOwnerSets(sv.owners, sv2.owners) {
											changed = true
										}
									} else if !sv.owners["var:"+srcK] {
										sv.owners["var:"+srcK] = true
										changed = true
									}
								}
							}
							if clSum.assignsSpanCaptureMut[spanCap] && !sv.isMut {
								sv.isMut = true
								changed = true
							}
						}
					}
				}
			case "prop_set", "elem_set":
				if rhs := schema.AssignRHS(e); rhs != nil && exprMayHoldArray(rhs) {
					markOwnersEscapedToHeap(exprOwners(rhs), &changed)
				}
			case "array_lit", "tuple_lit":
				for _, a := range e.Args {
					if exprMayHoldArray(a) {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			case "object_lit":
				for _, p := range e.Props {
					if exprMayHoldArray(p.Value) {
						markOwnersEscapedToHeap(exprOwners(p.Value), &changed)
					}
				}
			case "arr_op":
				if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "map_op":
				if e.Op == "set" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "set_op":
				if e.Op == "add" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "new", "super_ctor", "call", "method_call", "super_method":
				targets, hasUnk := c.resolveCallTargets(e)
				argOffset := 0
				if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
					argOffset = 1
				}
				for ai, a := range e.Args {
					if !exprMayHoldArray(a) {
						continue
					}
					stored := hasUnk
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, argOffset)
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[ai+pOff] {
							stored = true
							break
						}
					}
					if stored {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			case "call_indirect", "opt_call":
				targets, hasUnk := resolveFnVal(e.Receiver)
				for ai, a := range e.Args {
					if !exprMayHoldArray(a) {
						continue
					}
					stored := hasUnk
					for _, tid := range targets {
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[ai] {
							stored = true
							break
						}
					}
					if stored {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			}
		})
		// Propagate heap-taint to all vars & spans referencing any heap-escaped local allocation!
		for vName := range escapingCapturedVars {
			if owners := varOwners[vName]; len(owners) > 0 {
				markOwnersEscapedToHeap(owners, &changed)
			}
		}
		for _, owners := range varOwners {
			for k := range owners {
				if heapEscapedAllocs[k] {
					if addHeapKeys(owners, allocHeapKeys[k]) {
						changed = true
					}
				}
			}
		}
		for _, sv := range spanVars {
			for k := range sv.owners {
				if heapEscapedAllocs[k] {
					if addHeapKeys(sv.owners, allocHeapKeys[k]) {
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	// 2. Exact backward liveness analysis on structured HIR statements (`liveAfterStmt[st]` & `liveAfterCond[st]`).
	exprSpanUses := func(e *schema.Expr) map[string]bool {
		uses := map[string]bool{}
		schema.WalkExpr(e, func(sub *schema.Expr) {
			if sub.Kind == "local" || sub.Kind == "env_var" {
				k := lex.varKeyOfExpr(sub)
				if spanVars[k] != nil {
					uses[k] = true
				}
			} else if sub.Kind == "closure" {
				clScope := lex.closureScopeKeys[sub.Target]
				for _, capVar := range transitiveCaptures[sub.Target] {
					k := capVar.Name
					if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
						k = mapped
					}
					if spanVars[k] != nil {
						uses[k] = true
					}
				}
			}
		})
		return uses
	}
	unionSets := func(a, b map[string]bool) map[string]bool {
		out := copyStringBoolMap(a)
		for k, v := range b {
			if v {
				out[k] = true
			}
		}
		return out
	}
	stringBoolMapsEqual := func(a, b map[string]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for k, va := range a {
			if vb, ok := b[k]; !ok || va != vb {
				return false
			}
		}
		return true
	}

	var exprMayThrow func(e *schema.Expr) bool
	exprMayThrow = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "closure":
			// Constructing a closure value allocates a closure without executing its body.
			return false
		case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor",
			"arr_op", "map_op", "set_op", "str_op",
			"prop_get", "prop_set", "opt_prop", "elem_get", "elem_set", "opt_elem",
			"read_span", "mut_span", "string_view", "byte_op", "scratch_op", "await", "yield":
			return true
		case "binary":
			if e.Op == "/" || e.Op == "%" || e.Op == "<<" || e.Op == ">>" || e.Op == ">>>" {
				return true
			}
		case "assign":
			if e.Op == "/=" || e.Op == "%=" || e.Op == "<<=" || e.Op == ">>=" || e.Op == ">>>=" {
				return true
			}
		}
		if exprMayThrow(e.Receiver) || exprMayThrow(e.Left) || exprMayThrow(e.Right) ||
			exprMayThrow(e.Cond) || exprMayThrow(e.Then) || exprMayThrow(e.Else) {
			return true
		}
		for _, a := range e.Args {
			if exprMayThrow(a) {
				return true
			}
		}
		for _, p := range e.Props {
			if exprMayThrow(p.Value) {
				return true
			}
		}
		return false
	}

	liveAfterStmt := map[*schema.Stmt]map[string]bool{}
	liveAfterCond := map[*schema.Stmt]map[string]bool{}
	throwLiveStmt := map[*schema.Stmt]map[string]bool{}
	var computeBlockLiveness func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool
	var computeStmtLiveness func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool

	computeBlockLiveness = func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		live := copyStringBoolMap(liveOut)
		for i := len(stmts) - 1; i >= 0; i-- {
			live = computeStmtLiveness(&stmts[i], live, flow)
		}
		return live
	}

	computeStmtLiveness = func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		if st == nil {
			return liveOut
		}
		withThrow := func(base map[string]bool, e *schema.Expr) map[string]bool {
			if len(flow.throwOut) > 0 && exprMayThrow(e) {
				return unionSets(base, flow.throwOut)
			}
			return copyStringBoolMap(base)
		}
		if len(flow.throwOut) > 0 {
			throwLiveStmt[st] = copyStringBoolMap(flow.throwOut)
		}
		liveAfterStmt[st] = copyStringBoolMap(liveOut)
		switch st.Kind {
		case "return":
			retOut := withThrow(flow.returnOut, st.Expr)
			liveAfterStmt[st] = retOut
			return unionSets(retOut, exprSpanUses(st.Expr))
		case "throw":
			thrOut := copyStringBoolMap(flow.throwOut)
			liveAfterStmt[st] = thrOut
			return unionSets(thrOut, exprSpanUses(st.Expr))
		case "break":
			target := flow.breakOut
			if st.Label != "" {
				if lb, ok := flow.labelBreakOut[st.Label]; ok {
					target = lb
				}
			}
			brkOut := copyStringBoolMap(target)
			liveAfterStmt[st] = brkOut
			return brkOut
		case "continue":
			target := flow.continueOut
			if st.Label != "" {
				if lc, ok := flow.labelContinueOut[st.Label]; ok {
					target = lc
				}
			}
			cntOut := copyStringBoolMap(target)
			liveAfterStmt[st] = cntOut
			return cntOut
		case "var":
			liveAfterStmt[st] = withThrow(liveOut, st.Expr)
			live := copyStringBoolMap(liveOut)
			delete(live, lex.varKeyOfStmt(st))
			live = withThrow(live, st.Expr)
			return unionSets(live, exprSpanUses(st.Expr))
		case "expr":
			if st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Op == "=" && st.Expr.Left != nil && (st.Expr.Left.Kind == "local" || (st.Expr.Left.Kind == "env_var" && st.Expr.Left.EnvDepth == 0)) {
				liveAfterStmt[st] = withThrow(liveOut, st.Expr.Right)
				live := copyStringBoolMap(liveOut)
				delete(live, lex.varKeyOfExpr(st.Expr.Left))
				live = withThrow(live, st.Expr.Right)
				return unionSets(live, exprSpanUses(st.Expr.Right))
			}
			live := withThrow(liveOut, st.Expr)
			liveAfterStmt[st] = live
			return unionSets(live, exprSpanUses(st.Expr))
		case "block", "labeled", "scratch_scope":
			subFlow := flow
			if st.Label != "" {
				subFlow = cloneLivenessFlow(flow)
				subFlow.labelBreakOut[st.Label] = liveOut
			}
			return computeBlockLiveness(st.Body, liveOut, subFlow)
		case "if":
			thenIn := computeBlockLiveness(st.Then, liveOut, flow)
			elseIn := computeBlockLiveness(st.Else, liveOut, flow)
			afterCond := withThrow(unionSets(thenIn, elseIn), st.Cond)
			liveAfterCond[st] = afterCond
			return unionSets(exprSpanUses(st.Cond), afterCond)
		case "while":
			headerLive := map[string]bool{}
			for {
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = headerLive
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = headerLive
				}
				bodyIn := computeBlockLiveness(st.Body, headerLive, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Cond)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "do_while":
			headerLive := map[string]bool{}
			for {
				afterCond := withThrow(unionSets(liveOut, headerLive), st.Cond)
				liveAfterCond[st] = afterCond
				afterBody := unionSets(afterCond, exprSpanUses(st.Cond))
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = afterBody
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = afterBody
				}
				next := computeBlockLiveness(st.Body, afterBody, loopFlow)
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterCond[st] = withThrow(unionSets(liveOut, headerLive), st.Cond)
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "for":
			headerLive := map[string]bool{}
			for {
				afterUpdate := withThrow(headerLive, st.Update)
				afterBody := unionSets(afterUpdate, exprSpanUses(st.Update))
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = afterBody
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = afterBody
				}
				bodyIn := computeBlockLiveness(st.Body, afterBody, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Cond)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = withThrow(headerLive, st.Update)
			if st.Init != nil {
				return computeStmtLiveness(st.Init, headerLive, flow)
			}
			return headerLive
		case "for_of", "ecs_for_query":
			headerLive := map[string]bool{}
			for {
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = headerLive
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = headerLive
				}
				bodyIn := computeBlockLiveness(st.Body, headerLive, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Expr)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Expr))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "switch":
			swFlow := cloneLivenessFlow(flow)
			swFlow.breakOut = liveOut
			if st.Label != "" {
				swFlow.labelBreakOut[st.Label] = liveOut
			}
			allCasesIn := copyStringBoolMap(liveOut)
			fallthroughLive := copyStringBoolMap(liveOut)
			for i := len(st.Cases) - 1; i >= 0; i-- {
				caseOut := copyStringBoolMap(liveOut)
				if i < len(st.Cases)-1 && !blockMustTerminate(st.Cases[i].Body) {
					caseOut = unionSets(caseOut, fallthroughLive)
				}
				cIn := computeBlockLiveness(st.Cases[i].Body, caseOut, swFlow)
				fallthroughLive = cIn
				testAfter := withThrow(cIn, st.Cases[i].Test)
				allCasesIn = unionSets(allCasesIn, unionSets(exprSpanUses(st.Cases[i].Test), testAfter))
			}
			afterSwitchExpr := withThrow(allCasesIn, st.Expr)
			liveAfterCond[st] = afterSwitchExpr
			return unionSets(exprSpanUses(st.Expr), afterSwitchExpr)
		case "try":
			finOut := copyStringBoolMap(liveOut)
			if len(st.Finally) > 0 {
				var exits escapingExitsInfo
				collectEscapingExits(st.Body, false, false, nil, &exits)
				if st.HasCatch {
					exits.hasThrow = false
					collectEscapingExits(st.CatchBody, false, false, nil, &exits)
				}
				if exits.hasReturn {
					finOut = unionSets(finOut, flow.returnOut)
				}
				if exits.hasThrow || !st.HasCatch || len(st.CatchBody) > 0 {
					finOut = unionSets(finOut, flow.throwOut)
				}
				if exits.hasBreak {
					finOut = unionSets(finOut, flow.breakOut)
				}
				if exits.hasContinue {
					finOut = unionSets(finOut, flow.continueOut)
				}
				for lbl := range exits.breakLabels {
					if lb, ok := flow.labelBreakOut[lbl]; ok {
						finOut = unionSets(finOut, lb)
					}
				}
				for lbl := range exits.continueLabels {
					if lc, ok := flow.labelContinueOut[lbl]; ok {
						finOut = unionSets(finOut, lc)
					}
				}
			}
			finIn := computeBlockLiveness(st.Finally, finOut, flow)
			catchFlow := cloneLivenessFlow(flow)
			if len(st.Finally) > 0 {
				catchFlow.returnOut = unionSets(flow.returnOut, finIn)
				catchFlow.throwOut = unionSets(flow.throwOut, finIn)
				catchFlow.breakOut = unionSets(flow.breakOut, finIn)
				catchFlow.continueOut = unionSets(flow.continueOut, finIn)
				for lbl, lb := range flow.labelBreakOut {
					catchFlow.labelBreakOut[lbl] = unionSets(lb, finIn)
				}
				for lbl, lc := range flow.labelContinueOut {
					catchFlow.labelContinueOut[lbl] = unionSets(lc, finIn)
				}
			}
			catchIn := finIn
			if st.HasCatch {
				catchIn = computeBlockLiveness(st.CatchBody, finIn, catchFlow)
			}
			tryFlow := cloneLivenessFlow(catchFlow)
			if st.HasCatch {
				tryFlow.throwOut = unionSets(catchIn, finIn)
			} else if len(st.Finally) > 0 {
				tryFlow.throwOut = unionSets(flow.throwOut, finIn)
			}
			return computeBlockLiveness(st.Body, finIn, tryFlow)
		default:
			return liveOut
		}
	}
	exitLive := map[string]bool{}
	if pCtx != nil {
		for k := range pCtx.liveAtExit {
			if spanVars[k] != nil {
				exitLive[k] = true
			}
		}
	}
	if hf.Kind == "closure" && pCtx == nil {
		// Conservative exit liveness when a closure assigns to a captured outer span outside a known syncParentCtx.
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e != nil && e.Kind == "assign" && e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0 {
				k := lex.varKeyOfExpr(e.Left)
				if spanVars[k] != nil {
					exitLive[k] = true
				}
			}
		})
	}
	computeBlockLiveness(hf.Body, exitLive, livenessFlowCtx{
		returnOut: copyStringBoolMap(exitLive),
		throwOut:  copyStringBoolMap(exitLive),
	})

	// Register parent owner context & post-call exit liveness for inline sync-HOF closures so disjoint local
	// arrays stay precise and captured outer spans remain live through nested sync callbacks.
	if len(syncClosureIDs) > 0 {
		baseVO := make(map[string]map[string]bool, len(varOwners))
		baseSV := make(map[string]*spanBorrowInfo, len(spanVars))
		if pCtx != nil {
			for k, v := range pCtx.parentVarOwners {
				baseVO[k] = copyStringBoolMap(v)
			}
			for k, v := range pCtx.parentSpanVars {
				baseSV[k] = &spanBorrowInfo{owners: copyStringBoolMap(v.owners), isMut: v.isMut, heapKeys: slices.Clone(v.heapKeys), span: v.span}
			}
		}
		for k, v := range varOwners {
			baseVO[k] = copyStringBoolMap(v)
			delete(baseSV, k)
		}
		for k, v := range spanVars {
			baseSV[k] = &spanBorrowInfo{owners: copyStringBoolMap(v.owners), isMut: v.isMut, heapKeys: slices.Clone(v.heapKeys), span: v.span}
			delete(baseVO, k)
		}
		clLiveAtExit := map[string]map[string]bool{}
		recordSyncClLive := func(e *schema.Expr, liveAfter map[string]bool) {
			schema.WalkExpr(e, func(sub *schema.Expr) {
				if sub.Kind == "closure" && syncClosureIDs[sub.Target] {
					if clLiveAtExit[sub.Target] == nil {
						clLiveAtExit[sub.Target] = map[string]bool{}
					}
					clScope := lex.closureScopeKeys[sub.Target]
					for lk := range liveAfter {
						for capName, outerKey := range clScope {
							if outerKey == lk {
								clLiveAtExit[sub.Target][capName] = true
							}
						}
					}
				}
			})
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			la := liveAfterStmt[st]
			lac := liveAfterCond[st]
			if lac == nil {
				lac = la
			}
			switch st.Kind {
			case "var", "expr", "return", "throw":
				recordSyncClLive(st.Expr, la)
			case "if", "while", "do_while":
				recordSyncClLive(st.Cond, lac)
			case "for":
				recordSyncClLive(st.Cond, lac)
				recordSyncClLive(st.Update, la)
			case "for_of", "ecs_for_query":
				recordSyncClLive(st.Expr, lac)
			case "switch":
				recordSyncClLive(st.Expr, lac)
				for ci := range st.Cases {
					recordSyncClLive(st.Cases[ci].Test, lac)
				}
			}
		}, nil)
		for clID := range syncClosureIDs {
			voSnap := map[string]map[string]bool{}
			svSnap := map[string]*spanBorrowInfo{}
			for capName, outerKey := range lex.closureScopeKeys[clID] {
				if v, ok := baseVO[outerKey]; ok {
					voSnap[capName] = copyStringBoolMap(v)
				} else if sv, ok := baseSV[outerKey]; ok {
					svSnap[capName] = &spanBorrowInfo{owners: copyStringBoolMap(sv.owners), isMut: sv.isMut, heapKeys: slices.Clone(sv.heapKeys), span: sv.span}
				}
			}
			syncParentCtx[clID] = &syncClosureParentCtx{
				parentVarOwners: voSnap,
				parentSpanVars:  svSnap,
				liveAtExit:      clLiveAtExit[clID],
			}
		}
	}
	if !hasAnySpan {
		return
	}

	ab := &activeBorrowCtx{
		c:                  c,
		hf:                 hf,
		summaries:          summaries,
		transitiveCaptures: transitiveCaptures,
		lex:                lex,
		resolveFnVal:       resolveFnVal,
		varOwners:          varOwners,
		spanVars:           spanVars,
		liveAfterStmt:      liveAfterStmt,
		liveAfterCond:      liveAfterCond,
		throwLiveStmt:      throwLiveStmt,
		exprMayHoldArray:   exprMayHoldArray,
		exprMayThrow:       exprMayThrow,
		exprOwners:         exprOwners,
		exprSpanInfo:       exprSpanInfo,
		exprSpanUses:       exprSpanUses,
		unionSets:          unionSets,
		emitConflict:       emitConflict,
		emitEscape:         emitEscape,
	}
	ab.runForwardConflictCheck()
}

type activeBorrowCtx struct {
	c                  *Checker
	hf                 *schema.Function
	summaries          map[string]*fnBorrowSummary
	transitiveCaptures map[string][]schema.Capture
	lex                *hirLexicalMap
	resolveFnVal       func(e *schema.Expr) ([]string, bool)
	varOwners          map[string]map[string]bool
	spanVars           map[string]*spanBorrowInfo
	liveAfterStmt      map[*schema.Stmt]map[string]bool
	liveAfterCond      map[*schema.Stmt]map[string]bool
	throwLiveStmt      map[*schema.Stmt]map[string]bool
	exprMayHoldArray   func(e *schema.Expr) bool
	exprMayThrow       func(e *schema.Expr) bool
	exprOwners         func(e *schema.Expr) map[string]bool
	exprSpanInfo       func(e *schema.Expr, targetType string) (*spanBorrowInfo, bool)
	exprSpanUses       func(e *schema.Expr) map[string]bool
	unionSets          func(a, b map[string]bool) map[string]bool
	emitConflict       func(msg string, sp schema.Span)
	emitEscape         func(msg string, sp schema.Span)
}
