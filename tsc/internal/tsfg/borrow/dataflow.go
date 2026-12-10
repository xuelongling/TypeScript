// SPDX-License-Identifier: Apache-2.0
// Interprocedural borrow summary fixed-point dataflow across functions, closures, and globals.
package borrow

import (
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) computeInterproceduralBorrowSummaries(summaries map[string]*fnBorrowSummary, transitiveCaptures map[string][]schema.Capture) {
	fnLex := make(map[string]*hirLexicalMap, len(c.host.Functions()))
	fnParamAliases := make(map[string]map[string]map[int]bool, len(c.host.Functions()))
	fnGlobalAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnCaptureAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnEscapedCapAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnHeapAliases := make(map[string]map[string]bool, len(c.host.Functions()))
	fnLocalTypes := make(map[string]map[string]string, len(c.host.Functions()))
	fnTargetResolvers := make(map[string]func(e *schema.Expr) ([]string, bool), len(c.host.Functions()))
	fnNonParamUnkChecks := make(map[string]func(e *schema.Expr) bool, len(c.host.Functions()))

	for _, hf := range c.host.Functions() {
		lex := resolveHirLexicalKeys(hf, transitiveCaptures)
		fnLex[hf.ID] = lex

		_, resolver, nonParamCheck := c.collectFnValueTargets(hf, lex)
		fnTargetResolvers[hf.ID] = resolver
		fnNonParamUnkChecks[hf.ID] = nonParamCheck

		pa := map[string]map[int]bool{}
		ga := map[string]map[string]bool{}
		ca := map[string]map[string]bool{}
		eca := map[string]map[string]bool{}
		ha := map[string]bool{}
		lt := map[string]string{}
		for i, p := range hf.Params {
			pa[p.Name] = map[int]bool{i: true}
			if p.Type != "" {
				lt[p.Name] = p.Type
			}
		}
		for _, cv := range transitiveCaptures[hf.ID] {
			if lt[cv.Name] == "" && cv.Type != "" {
				lt[cv.Name] = cv.Type
			}
		}
		for {
			changed := false
			bindAlias := func(key string, rhs *schema.Expr) {
				if ps := extractExprParams(rhs, pa, lex); len(ps) > 0 {
					if pa[key] == nil {
						pa[key] = map[int]bool{}
					}
					for idx := range ps {
						if !pa[key][idx] {
							pa[key][idx] = true
							changed = true
						}
					}
				}
				if gs := extractExprGlobals(rhs, ga, lex); len(gs) > 0 {
					if ga[key] == nil {
						ga[key] = map[string]bool{}
					}
					if mergeOwnerSets(ga[key], gs) {
						changed = true
					}
				}
				if cs := extractExprCaps(rhs, ca, lex); len(cs) > 0 {
					if ca[key] == nil {
						ca[key] = map[string]bool{}
					}
					if mergeOwnerSets(ca[key], cs) {
						changed = true
					}
				}
				if ecs := extractExprEscapedCaps(rhs, ca, eca, transitiveCaptures, lex); len(ecs) > 0 {
					if eca[key] == nil {
						eca[key] = map[string]bool{}
					}
					if mergeOwnerSets(eca[key], ecs) {
						changed = true
					}
				}
				if !ha[key] && exprMayPointToHeap(rhs, ha, lex) {
					ha[key] = true
					changed = true
				}
			}
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" {
					k := lex.varKeyOfStmt(st)
					if st.Type != "" {
						lt[k] = st.Type
					} else if st.Expr != nil && st.Expr.Type != "" && lt[k] == "" {
						lt[k] = st.Expr.Type
					}
					if st.Expr != nil {
						bindAlias(k, st.Expr)
					}
				} else if st.Kind == "for_of" {
					if st.Name != "" {
						k := lex.varKeyOfStmt(st)
						if st.Type != "" {
							lt[k] = st.Type
						} else if st.Expr != nil && lt[k] == "" {
							if elts := syncHofElemTypesForParam("arr_op", "forEach", st.Expr.Type, 0); len(elts) > 0 {
								lt[k] = types.CanonicalUnion(elts)
							}
						}
						if !ha[k] {
							ha[k] = true
							changed = true
						}
						if st.Expr != nil {
							bindAlias(k, st.Expr)
						}
					}
					for _, ik := range lex.iterKeys[st] {
						if !ha[ik] {
							ha[ik] = true
							changed = true
						}
						if st.Expr != nil {
							bindAlias(ik, st.Expr)
						}
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
					k := lex.varKeyOfExpr(e.Left)
					if lt[k] == "" {
						if e.Left.Type != "" {
							lt[k] = e.Left.Type
						} else if e.Right.Type != "" {
							lt[k] = e.Right.Type
						}
					}
					bindAlias(k, e.Right)
				}
			})
			if !changed {
				break
			}
		}
		fnParamAliases[hf.ID] = pa
		fnGlobalAliases[hf.ID] = ga
		fnCaptureAliases[hf.ID] = ca
		fnEscapedCapAliases[hf.ID] = eca
		fnHeapAliases[hf.ID] = ha
		fnLocalTypes[hf.ID] = lt
	}

	for {
		changed := false
		for _, hf := range c.host.Functions() {
			sum := summaries[hf.ID]
			lex := fnLex[hf.ID]
			ownKeys := lex.ownKeys
			pa := fnParamAliases[hf.ID]
			ga := fnGlobalAliases[hf.ID]
			ca := fnCaptureAliases[hf.ID]
			eca := fnEscapedCapAliases[hf.ID]
			ha := fnHeapAliases[hf.ID]
			lt := fnLocalTypes[hf.ID]
			resolveFnVal := fnTargetResolvers[hf.ID]
			hasNonParamUnk := fnNonParamUnkChecks[hf.ID]
			paramIndexByName := map[string]int{}
			for i, p := range hf.Params {
				paramIndexByName[p.Name] = i
			}
			for _, capVar := range transitiveCaptures[hf.ID] {
				if types.SpanTypeHasAny(capVar.Type) && !sum.usesSpanCapture[capVar.Name] {
					sum.usesSpanCapture[capVar.Name] = true
					changed = true
				}
			}
			exprParams := func(e *schema.Expr) map[int]bool { return extractExprParams(e, pa, lex) }
			exprGlobals := func(e *schema.Expr) map[string]bool { return extractExprGlobals(e, ga, lex) }
			exprCaps := func(e *schema.Expr) map[string]bool { return extractExprCaps(e, ca, lex) }
			markCapEscape := func(e *schema.Expr) {
				for cn := range extractExprEscapedCaps(e, ca, eca, transitiveCaptures, lex) {
					if !sum.escapesCapture[cn] {
						sum.escapesCapture[cn] = true
						changed = true
					}
				}
			}

			unwrapRecv := func(recv *schema.Expr) *schema.Expr {
				for recv != nil {
					if recv.Kind == "cast" || recv.Kind == "non_null" {
						recv = recv.Left
					} else if recv.Kind == "assign" {
						recv = recv.Right
					} else if recv.Kind == "seq" && len(recv.Args) > 0 {
						recv = recv.Args[len(recv.Args)-1]
					} else {
						break
					}
				}
				return recv
			}

			exprHasHeapRoot := func(e *schema.Expr) bool {
				return exprMayPointToHeap(e, ha, lex)
			}

			markElemAccess := func(recv *schema.Expr) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				if exprHasHeapRoot(recv) {
					if !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
				}
				for g := range exprGlobals(recv) {
					if !sum.elemAccessGlobal[g] {
						sum.elemAccessGlobal[g] = true
						changed = true
					}
					if !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
				}
				for cn := range exprCaps(recv) {
					if !sum.elemAccessCapture[cn] {
						sum.elemAccessCapture[cn] = true
						changed = true
					}
				}
				for idx := range exprParams(recv) {
					if !sum.elemAccessParam[idx] {
						sum.elemAccessParam[idx] = true
						changed = true
					}
				}
			}

			markStructMut := func(recv *schema.Expr) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				markElemAccess(recv)
				if exprHasHeapRoot(recv) {
					if !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
				}
				for g := range exprGlobals(recv) {
					if !sum.structMutatesGlobal[g] {
						sum.structMutatesGlobal[g] = true
						changed = true
					}
					if !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
				}
				for cn := range exprCaps(recv) {
					if !sum.structMutatesCapture[cn] {
						sum.structMutatesCapture[cn] = true
						changed = true
					}
				}
				for idx := range exprParams(recv) {
					if !sum.structMutatesParam[idx] {
						sum.structMutatesParam[idx] = true
						changed = true
					}
				}
			}

			markBorrowOp := func(recv *schema.Expr, isMut bool) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				if exprHasHeapRoot(recv) {
					hks := c.arrayElemHeapKeys(recv.Type)
					if len(hks) == 0 {
						hks = []string{"heap:any"}
					}
					if isMut {
						if addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
							changed = true
						}
					} else {
						if addHeapKeys(sum.readBorrowsHeapKeys, hks) {
							changed = true
						}
					}
				}
				for g := range exprGlobals(recv) {
					if isMut {
						if !sum.mutBorrowsGlobal[g] {
							sum.mutBorrowsGlobal[g] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsGlobal[g] {
							sum.readBorrowsGlobal[g] = true
							changed = true
						}
					}
				}
				for cn := range exprCaps(recv) {
					if isMut {
						if !sum.mutBorrowsCapture[cn] {
							sum.mutBorrowsCapture[cn] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsCapture[cn] {
							sum.readBorrowsCapture[cn] = true
							changed = true
						}
					}
				}
				for idx := range exprParams(recv) {
					if isMut {
						if !sum.mutBorrowsParam[idx] {
							sum.mutBorrowsParam[idx] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsParam[idx] {
							sum.readBorrowsParam[idx] = true
							changed = true
						}
					}
				}
			}

			recordCallsParamArg := func(fnParamIdx int, cbArgIdx int, argExpr *schema.Expr) {
				if argExpr == nil {
					return
				}
				ps := exprParams(argExpr)
				if len(ps) > 0 {
					if sum.callsParamArgParams[fnParamIdx] == nil {
						sum.callsParamArgParams[fnParamIdx] = map[int]map[int]bool{}
					}
					if sum.callsParamArgParams[fnParamIdx][cbArgIdx] == nil {
						sum.callsParamArgParams[fnParamIdx][cbArgIdx] = map[int]bool{}
					}
					for pIdx := range ps {
						if !sum.callsParamArgParams[fnParamIdx][cbArgIdx][pIdx] {
							sum.callsParamArgParams[fnParamIdx][cbArgIdx][pIdx] = true
							changed = true
						}
					}
				} else {
					if sum.callsParamHasNonParamArg[fnParamIdx] == nil {
						sum.callsParamHasNonParamArg[fnParamIdx] = map[int]bool{}
					}
					if !sum.callsParamHasNonParamArg[fnParamIdx][cbArgIdx] {
						sum.callsParamHasNonParamArg[fnParamIdx][cbArgIdx] = true
						changed = true
					}
				}
			}

			propagateCaptureName := func(calleeID string, capName string, dstParam map[int]bool, dstGlobal map[string]bool, dstCap map[string]bool, setHeapStruct bool, setHeapElem bool, dstHeapBorrow map[string]bool) {
				lk := capName
				if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
					if mapped, ok := clScope[capName]; ok && mapped != "" {
						lk = mapped
					}
				}
				capHeapKeys := func() []string {
					ty := lt[lk]
					if ty == "" {
						for _, cv := range transitiveCaptures[calleeID] {
							if cv.Name == capName && cv.Type != "" {
								ty = cv.Type
								break
							}
						}
					}
					if hks := c.arrayElemHeapKeys(ty); len(hks) > 0 {
						return hks
					}
					return []string{"heap:any"}
				}
				if dstParam != nil {
					if pIdx, isP := paramIndexByName[lk]; isP {
						if !dstParam[pIdx] {
							dstParam[pIdx] = true
							changed = true
						}
					}
					for idx := range pa[lk] {
						if !dstParam[idx] {
							dstParam[idx] = true
							changed = true
						}
					}
				}
				for g := range ga[lk] {
					if dstGlobal != nil && !dstGlobal[g] {
						dstGlobal[g] = true
						changed = true
					}
					if setHeapStruct && !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
					if setHeapElem && !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
					if dstHeapBorrow != nil {
						if addHeapKeys(dstHeapBorrow, capHeapKeys()) {
							changed = true
						}
					}
				}
				if ha[lk] {
					if setHeapStruct && !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
					if setHeapElem && !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
					if dstHeapBorrow != nil {
						if addHeapKeys(dstHeapBorrow, capHeapKeys()) {
							changed = true
						}
					}
				}
				for cn := range ca[lk] {
					if !dstCap[cn] {
						dstCap[cn] = true
						changed = true
					}
				}
				if !ownKeys[lk] && !dstCap[capName] {
					dstCap[capName] = true
					changed = true
				}
			}

			var propagateCalleeSummary func(calleeID string, calleeSum *fnBorrowSummary, recv *schema.Expr, args []*schema.Expr, argOffset int, depth int)
			propagateCalleeSummary = func(calleeID string, calleeSum *fnBorrowSummary, recv *schema.Expr, args []*schema.Expr, argOffset int, depth int) {
				if calleeSum == nil || depth > 8 {
					return
				}
				argForParam := func(pIdx int) *schema.Expr {
					if argOffset == 1 && pIdx == 0 {
						return recv
					}
					ai := pIdx - argOffset
					if ai >= 0 && ai < len(args) {
						return args[ai]
					}
					return nil
				}
				if argOffset == 1 && recv != nil {
					if calleeSum.structMutatesParam[0] {
						markStructMut(recv)
					}
					if calleeSum.elemAccessParam[0] {
						markElemAccess(recv)
					}
					if calleeSum.mutBorrowsParam[0] {
						markBorrowOp(recv, true)
					}
					if calleeSum.readBorrowsParam[0] {
						markBorrowOp(recv, false)
					}
					if calleeSum.storesParam[0] {
						markCapEscape(recv)
						for idx := range exprParams(recv) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				for ai, a := range args {
					pIdx := ai + argOffset
					if calleeSum.structMutatesParam[pIdx] {
						markStructMut(a)
					}
					if calleeSum.elemAccessParam[pIdx] {
						markElemAccess(a)
					}
					if calleeSum.mutBorrowsParam[pIdx] {
						markBorrowOp(a, true)
					}
					if calleeSum.readBorrowsParam[pIdx] {
						markBorrowOp(a, false)
					}
					if calleeSum.storesParam[pIdx] {
						markCapEscape(a)
						for idx := range exprParams(a) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				for capName := range calleeSum.structMutatesCapture {
					propagateCaptureName(calleeID, capName, sum.structMutatesParam, sum.structMutatesGlobal, sum.structMutatesCapture, true, true, nil)
				}
				for capName := range calleeSum.elemAccessCapture {
					propagateCaptureName(calleeID, capName, sum.elemAccessParam, sum.elemAccessGlobal, sum.elemAccessCapture, false, true, nil)
				}
				for capName := range calleeSum.mutBorrowsCapture {
					propagateCaptureName(calleeID, capName, sum.mutBorrowsParam, sum.mutBorrowsGlobal, sum.mutBorrowsCapture, false, false, sum.mutBorrowsHeapKeys)
				}
				for capName := range calleeSum.readBorrowsCapture {
					propagateCaptureName(calleeID, capName, sum.readBorrowsParam, sum.readBorrowsGlobal, sum.readBorrowsCapture, false, false, sum.readBorrowsHeapKeys)
				}
				for capName := range calleeSum.escapesCapture {
					propagateCaptureName(calleeID, capName, sum.storesParam, nil, sum.escapesCapture, false, false, nil)
				}
				for capName := range calleeSum.usesSpanCapture {
					propagateCaptureName(calleeID, capName, nil, nil, sum.usesSpanCapture, false, false, nil)
				}
				for capName := range calleeSum.writesSpanCapture {
					propagateCaptureName(calleeID, capName, nil, nil, sum.writesSpanCapture, false, false, nil)
				}
				for spanCap, srcs := range calleeSum.assignsSpanCapture {
					sk := spanCap
					if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
						if mapped, ok := clScope[spanCap]; ok && mapped != "" {
							sk = mapped
						}
					}
					if !ownKeys[sk] {
						if sum.assignsSpanCapture[spanCap] == nil {
							sum.assignsSpanCapture[spanCap] = map[string]bool{}
						}
						for src := range srcs {
							if !sum.assignsSpanCapture[spanCap][src] {
								sum.assignsSpanCapture[spanCap][src] = true
								changed = true
							}
						}
					}
				}
				for spanCap := range calleeSum.assignsSpanCaptureMut {
					sk := spanCap
					if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
						if mapped, ok := clScope[spanCap]; ok && mapped != "" {
							sk = mapped
						}
					}
					if !ownKeys[sk] && !sum.assignsSpanCaptureMut[spanCap] {
						sum.assignsSpanCaptureMut[spanCap] = true
						changed = true
					}
				}
				for capName := range calleeSum.callsCapture {
					propagateCaptureName(calleeID, capName, sum.callsParam, nil, sum.callsCapture, false, false, nil)
				}
				for g := range calleeSum.structMutatesGlobal {
					if !sum.structMutatesGlobal[g] {
						sum.structMutatesGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.elemAccessGlobal {
					if !sum.elemAccessGlobal[g] {
						sum.elemAccessGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.mutBorrowsGlobal {
					if !sum.mutBorrowsGlobal[g] {
						sum.mutBorrowsGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.readBorrowsGlobal {
					if !sum.readBorrowsGlobal[g] {
						sum.readBorrowsGlobal[g] = true
						changed = true
					}
				}
				if mergeOwnerSets(sum.mutBorrowsHeapKeys, calleeSum.mutBorrowsHeapKeys) {
					changed = true
				}
				if mergeOwnerSets(sum.readBorrowsHeapKeys, calleeSum.readBorrowsHeapKeys) {
					changed = true
				}
				if calleeSum.structMutatesHeap && !sum.structMutatesHeap {
					sum.structMutatesHeap = true
					changed = true
				}
				if calleeSum.elemAccessHeap && !sum.elemAccessHeap {
					sum.elemAccessHeap = true
					changed = true
				}
				// Propagate callbacks invoked synchronously via calleeSum.callsParam!
				for pIdx := range calleeSum.callsParam {
					cbArg := argForParam(pIdx)
					if cbArg == nil {
						continue
					}
					cbTargets, cbUnk := resolveFnVal(cbArg)
					cbArgParams := calleeSum.callsParamArgParams[pIdx]
					cbHasNonParam := calleeSum.callsParamHasNonParamArg[pIdx]
					for _, cbTid := range cbTargets {
						cbSum := summaries[cbTid]
						if cbSum == nil {
							continue
						}
						propagateCalleeSummary(cbTid, cbSum, nil, nil, 0, depth+1)
						for cbArgIdx, callerParamSet := range cbArgParams {
							for outerPIdx := range callerParamSet {
								actualArg := argForParam(outerPIdx)
								if actualArg == nil {
									continue
								}
								if cbSum.structMutatesParam[cbArgIdx] {
									markStructMut(actualArg)
								}
								if cbSum.elemAccessParam[cbArgIdx] {
									markElemAccess(actualArg)
								}
								if cbSum.mutBorrowsParam[cbArgIdx] {
									markBorrowOp(actualArg, true)
								}
								if cbSum.readBorrowsParam[cbArgIdx] {
									markBorrowOp(actualArg, false)
								}
							}
						}
						cbFn := c.fnByID[cbTid]
						for cbArgIdx := range cbHasNonParam {
							if cbSum.structMutatesParam[cbArgIdx] && !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if cbSum.elemAccessParam[cbArgIdx] && !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							if cbSum.mutBorrowsParam[cbArgIdx] || cbSum.readBorrowsParam[cbArgIdx] {
								var hks []string
								if cbFn != nil && cbArgIdx >= 0 && cbArgIdx < len(cbFn.Params) {
									hks = c.arrayElemHeapKeys(cbFn.Params[cbArgIdx].Type)
								}
								if len(hks) == 0 {
									hks = []string{"heap:any"}
								}
								if cbSum.mutBorrowsParam[cbArgIdx] && addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
									changed = true
								}
								if cbSum.readBorrowsParam[cbArgIdx] && addHeapKeys(sum.readBorrowsHeapKeys, hks) {
									changed = true
								}
							}
						}
					}
					if cbUnk {
						if ps := exprParams(cbArg); len(ps) > 0 {
							for outerFnIdx := range ps {
								if !sum.callsParam[outerFnIdx] {
									sum.callsParam[outerFnIdx] = true
									changed = true
								}
								for cbArgIdx, callerParamSet := range cbArgParams {
									for outerPIdx := range callerParamSet {
										recordCallsParamArg(outerFnIdx, cbArgIdx, argForParam(outerPIdx))
									}
								}
								for cbArgIdx := range cbHasNonParam {
									if sum.callsParamHasNonParamArg[outerFnIdx] == nil {
										sum.callsParamHasNonParamArg[outerFnIdx] = map[int]bool{}
									}
									if !sum.callsParamHasNonParamArg[outerFnIdx][cbArgIdx] {
										sum.callsParamHasNonParamArg[outerFnIdx][cbArgIdx] = true
										changed = true
									}
								}
							}
						}
						for cn := range exprCaps(cbArg) {
							if !sum.callsCapture[cn] {
								sum.callsCapture[cn] = true
								changed = true
							}
						}
						if hasNonParamUnk(cbArg) {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							for _, callerParamSet := range cbArgParams {
								for outerPIdx := range callerParamSet {
									if actualArg := argForParam(outerPIdx); actualArg != nil {
										if hasAnyArrayLikeArm(actualArg.Type) || types.RemoveNullishUnion(actualArg.Type) == "unknown" {
											markStructMut(actualArg)
										}
									}
								}
							}
						}
					}
				}
			}

			propagateSyncHof := func(e *schema.Expr) {
				if e == nil || len(e.Args) == 0 || e.Args[0] == nil {
					return
				}
				elemParams, selfParam := syncHofCallbackShape(e.Kind, e.Op)
				if len(elemParams) == 0 && selfParam < 0 {
					return
				}
				cbExpr := e.Args[0]
				recv := unwrapBorrowRecv(e.Receiver)
				isLitArr := e.Kind == "arr_op" && recv != nil && (recv.Kind == "array_lit" || recv.Kind == "tuple_lit")
				recvType := ""
				if e.Receiver != nil {
					recvType = e.Receiver.Type
				}
				applyCbParamToExpr := func(cbSum *fnBorrowSummary, pIdx int, actual *schema.Expr) {
					if cbSum == nil || actual == nil {
						return
					}
					if cbSum.structMutatesParam[pIdx] {
						markStructMut(actual)
					}
					if cbSum.elemAccessParam[pIdx] {
						markElemAccess(actual)
					}
					if cbSum.mutBorrowsParam[pIdx] {
						markBorrowOp(actual, true)
					}
					if cbSum.readBorrowsParam[pIdx] {
						markBorrowOp(actual, false)
					}
					if cbSum.storesParam[pIdx] {
						markCapEscape(actual)
						for idx := range exprParams(actual) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				targets, hasUnk := resolveFnVal(cbExpr)
				for _, tid := range targets {
					cbSum := summaries[tid]
					propagateCalleeSummary(tid, cbSum, nil, nil, 0, 0)
					if cbSum == nil {
						continue
					}
					if isLitArr {
						for _, pIdx := range elemParams {
							for _, elArg := range recv.Args {
								applyCbParamToExpr(cbSum, pIdx, elArg)
							}
						}
					} else {
						cbFn := c.fnByID[tid]
						for _, pIdx := range elemParams {
							if cbSum.structMutatesParam[pIdx] {
								if !sum.structMutatesHeap {
									sum.structMutatesHeap = true
									changed = true
								}
								if !sum.elemAccessHeap {
									sum.elemAccessHeap = true
									changed = true
								}
							}
							if cbSum.elemAccessParam[pIdx] && !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							if cbSum.mutBorrowsParam[pIdx] || cbSum.readBorrowsParam[pIdx] {
								var hks []string
								for _, elT := range syncHofElemTypesForParam(e.Kind, e.Op, recvType, pIdx) {
									hks = append(hks, c.arrayElemHeapKeys(elT)...)
								}
								if len(hks) == 0 && cbFn != nil && pIdx >= 0 && pIdx < len(cbFn.Params) {
									hks = c.arrayElemHeapKeys(cbFn.Params[pIdx].Type)
								}
								if len(hks) == 0 {
									hks = []string{"heap:any"}
								}
								if cbSum.mutBorrowsParam[pIdx] && addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
									changed = true
								}
								if cbSum.readBorrowsParam[pIdx] && addHeapKeys(sum.readBorrowsHeapKeys, hks) {
									changed = true
								}
							}
						}
					}
					if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
						applyCbParamToExpr(cbSum, 0, e.Args[1])
					}
					if selfParam >= 0 && e.Receiver != nil {
						applyCbParamToExpr(cbSum, selfParam, e.Receiver)
					}
				}
				if hasUnk {
					for idx := range exprParams(cbExpr) {
						if !sum.callsParam[idx] {
							sum.callsParam[idx] = true
							changed = true
						}
						if isLitArr {
							for _, pIdx := range elemParams {
								for _, elArg := range recv.Args {
									recordCallsParamArg(idx, pIdx, elArg)
								}
							}
						} else {
							for _, pIdx := range elemParams {
								if sum.callsParamHasNonParamArg[idx] == nil {
									sum.callsParamHasNonParamArg[idx] = map[int]bool{}
								}
								if !sum.callsParamHasNonParamArg[idx][pIdx] {
									sum.callsParamHasNonParamArg[idx][pIdx] = true
									changed = true
								}
							}
						}
						if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
							recordCallsParamArg(idx, 0, e.Args[1])
						}
						if selfParam >= 0 && e.Receiver != nil {
							recordCallsParamArg(idx, selfParam, e.Receiver)
						}
					}
					for cn := range exprCaps(cbExpr) {
						if !sum.callsCapture[cn] {
							sum.callsCapture[cn] = true
							changed = true
						}
					}
					if hasNonParamUnk(cbExpr) {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if isLitArr {
							for _, elArg := range recv.Args {
								if elArg != nil && (hasAnyArrayLikeArm(elArg.Type) || types.RemoveNullishUnion(elArg.Type) == "unknown") {
									markStructMut(elArg)
								}
							}
						}
						if selfParam >= 0 && e.Receiver != nil {
							markStructMut(e.Receiver)
						}
					}
				}
			}

			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "return" || st.Kind == "throw" {
					markCapEscape(st.Expr)
					for idx := range exprParams(st.Expr) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				} else if st.Kind == "for_of" && st.Expr != nil {
					if hasAnyArrayLikeArm(st.Expr.Type) {
						markElemAccess(st.Expr)
					}
				}
			}, func(e *schema.Expr) {
				switch e.Kind {
				case "arr_op":
					if isStructuralArrayMutOp(e.Op) {
						markStructMut(e.Receiver)
					} else if e.Op != "length" {
						markElemAccess(e.Receiver)
					}
					if e.Op == "concat" {
						for _, a := range e.Args {
							if a != nil && (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") {
								markElemAccess(a)
							}
						}
					}
					if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
					if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
				case "prop_get", "opt_prop":
					accTargets, accUnk := c.resolveAccessorTargets(e, "getter")
					for _, tid := range accTargets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							accUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, nil, 1, 0)
					}
					if accUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
					}
				case "prop_set":
					if e.Name == "length" && e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markStructMut(e.Receiver)
						}
					}
					if e.Op != "" && e.Op != "=" {
						getTargets, getUnk := c.resolveAccessorTargets(e, "getter")
						for _, tid := range getTargets {
							if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
								getUnk = true
								continue
							}
							propagateCalleeSummary(tid, summaries[tid], e.Receiver, nil, 1, 0)
						}
						if getUnk {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
						}
					}
					accTargets, accUnk := c.resolveAccessorTargets(e, "setter")
					var setArgs []*schema.Expr
					if e.Right != nil {
						setArgs = []*schema.Expr{e.Right}
					}
					for _, tid := range accTargets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							accUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, setArgs, 1, 0)
					}
					if accUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if e.Right != nil && (hasAnyArrayLikeArm(e.Right.Type) || types.RemoveNullishUnion(e.Right.Type) == "unknown") {
							markStructMut(e.Right)
						}
					}
					markCapEscape(e.Right)
					for idx := range exprParams(e.Right) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				case "unary":
					if (e.Op == "++" || e.Op == "--") && e.Left != nil {
						if e.Left.Kind == "arr_op" && e.Left.Op == "length" {
							markStructMut(e.Left.Receiver)
						} else if e.Left.Kind == "prop_get" || e.Left.Kind == "opt_prop" {
							if e.Left.Name == "length" && e.Left.Receiver != nil && hasAnyArrayLikeArm(e.Left.Receiver.Type) {
								markStructMut(e.Left.Receiver)
							}
							setTargets, setUnk := c.resolveAccessorTargets(e.Left, "setter")
							for _, tid := range setTargets {
								if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
									setUnk = true
									continue
								}
								propagateCalleeSummary(tid, summaries[tid], e.Left.Receiver, nil, 1, 0)
							}
							if setUnk {
								if !sum.structMutatesHeap {
									sum.structMutatesHeap = true
									changed = true
								}
								if !sum.elemAccessHeap {
									sum.elemAccessHeap = true
									changed = true
								}
							}
						}
					}
				case "elem_set":
					if e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markElemAccess(e.Receiver)
						} else if types.SpanTypeHasAny(e.Receiver.Type) {
							for cn := range exprCaps(e.Receiver) {
								if !sum.usesSpanCapture[cn] {
									sum.usesSpanCapture[cn] = true
									changed = true
								}
								if !sum.writesSpanCapture[cn] {
									sum.writesSpanCapture[cn] = true
									changed = true
								}
							}
						}
					}
					rhs := schema.AssignRHS(e)
					markCapEscape(rhs)
					for idx := range exprParams(rhs) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				case "elem_get", "opt_elem":
					if e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markElemAccess(e.Receiver)
						} else if types.SpanTypeHasAny(e.Receiver.Type) {
							for cn := range exprCaps(e.Receiver) {
								if !sum.usesSpanCapture[cn] {
									sum.usesSpanCapture[cn] = true
									changed = true
								}
							}
						}
					}
				case "spread":
					if e.Left != nil && hasAnyArrayLikeArm(e.Left.Type) {
						markElemAccess(e.Left)
					}
				case "assign":
					if e.Left != nil && (e.Left.Kind == "global" || (e.Left.Kind == "env_var" && e.Left.EnvDepth > 0)) {
						markCapEscape(e.Right)
						if e.Left.Kind == "env_var" {
							markCapEscape(e.Left)
							if e.Right != nil && (types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type)) {
								var collectSpanSrcs func(ex *schema.Expr)
								collectSpanSrcs = func(ex *schema.Expr) {
									for ex != nil && (ex.Kind == "cast" || ex.Kind == "non_null") {
										ex = ex.Left
									}
									if ex == nil {
										return
									}
									switch ex.Kind {
									case "read_span", "mut_span":
										collectSpanSrcs(ex.Receiver)
										return
									case "byte_op":
										if ex.Op == "reader_new" || ex.Op == "writer_new" {
											collectSpanSrcs(ex.Receiver)
										}
										return
									case "string_view":
										if types.SpanTypeHasAny(ex.Type) {
											collectSpanSrcs(ex.Left)
										}
										return
									case "seq":
										if len(ex.Args) > 0 {
											collectSpanSrcs(ex.Args[len(ex.Args)-1])
										}
										return
									case "ternary":
										collectSpanSrcs(ex.Then)
										collectSpanSrcs(ex.Else)
										return
									case "nullish":
										collectSpanSrcs(ex.Left)
										collectSpanSrcs(ex.Right)
										return
									}
									if sum.assignsSpanCapture[e.Left.Name] == nil {
										sum.assignsSpanCapture[e.Left.Name] = map[string]bool{}
									}
									cs := exprCaps(ex)
									if len(cs) > 0 {
										for cn := range cs {
											if !sum.assignsSpanCapture[e.Left.Name][cn] {
												sum.assignsSpanCapture[e.Left.Name][cn] = true
												changed = true
											}
										}
									} else {
										if !sum.assignsSpanCapture[e.Left.Name]["*"] {
											sum.assignsSpanCapture[e.Left.Name]["*"] = true
											changed = true
										}
									}
								}
								collectSpanSrcs(e.Right)
								if types.SpanTypeIsMut(e.Left.Type) || types.SpanTypeIsMut(e.Right.Type) {
									if !sum.assignsSpanCaptureMut[e.Left.Name] {
										sum.assignsSpanCaptureMut[e.Left.Name] = true
										changed = true
									}
								}
							}
						}
						for idx := range exprParams(e.Right) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "string_view":
					if types.SpanTypeHasAny(e.Type) {
						markBorrowOp(e.Left, false)
					}
				case "mut_span":
					markBorrowOp(e.Receiver, true)
				case "read_span":
					markBorrowOp(e.Receiver, false)
				case "byte_op":
					if e.Op == "writer_new" {
						markBorrowOp(e.Receiver, true)
					} else if e.Op == "reader_new" {
						markBorrowOp(e.Receiver, false)
					}
				case "map_op":
					if e.Op == "set" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
					if e.Op == "forEach" && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
				case "set_op":
					if e.Op == "add" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
					if e.Op == "forEach" && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						markCapEscape(a)
						for idx := range exprParams(a) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "object_lit":
					for _, p := range e.Props {
						markCapEscape(p.Value)
						for idx := range exprParams(p.Value) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "closure":
					clScope := lex.closureScopeKeys[e.Target]
					for _, capVar := range transitiveCaptures[e.Target] {
						lk := capVar.Name
						if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
							lk = mapped
						}
						for idx := range pa[lk] {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "call", "method_call", "super_method", "new", "super_ctor":
					targets, hasUnk := c.resolveCallTargets(e)
					if e.Kind == "new" && hasUnk && (strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")) {
						hasUnk = false
					}
					argOffset := 0
					if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
						argOffset = 1
					}
					for _, tid := range targets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							hasUnk = true
							continue
						}
						pOff := c.calleeParamOffset(tid, argOffset)
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, e.Args, pOff, 0)
						if calleeFn := c.fnByID[tid]; calleeFn != nil {
							for ai, a := range e.Args {
								if ai+pOff < len(calleeFn.Params) {
									pt := calleeFn.Params[ai+pOff].Type
									if types.SpanTypeHasAny(pt) {
										markBorrowOp(a, types.SpanTypeIsMut(pt))
										if a != nil && types.SpanTypeHasAny(a.Type) {
											for cn := range exprCaps(a) {
												if !sum.usesSpanCapture[cn] {
													sum.usesSpanCapture[cn] = true
													changed = true
												}
												if types.SpanTypeIsMut(pt) && !sum.writesSpanCapture[cn] {
													sum.writesSpanCapture[cn] = true
													changed = true
												}
											}
										}
									}
								}
							}
						}
					}
					if hasUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if e.Receiver != nil {
							if hasAnyArrayLikeArm(e.Receiver.Type) || types.RemoveNullishUnion(e.Receiver.Type) == "unknown" {
								markStructMut(e.Receiver)
							}
						}
						isNonEscapingExternScratchCall := e.Kind == "call" && strings.HasPrefix(e.Target, "extern:") && !types.ScratchTypeHasAny(e.Type) && !types.ByteViewTypeHasAny(e.Type)
						for _, a := range e.Args {
							if a != nil {
								markCapEscape(a)
								if hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown" {
									markStructMut(a)
								}
								if exprIsFnValue(a) {
									cbTargets, _ := resolveFnVal(a)
									for _, cbTid := range cbTargets {
										propagateCalleeSummary(cbTid, summaries[cbTid], nil, nil, 0, 0)
									}
									for idx := range exprParams(a) {
										if !sum.callsParam[idx] {
											sum.callsParam[idx] = true
											changed = true
										}
									}
								}
								if !(isNonEscapingExternScratchCall && isDirectScratchSpanArgType(a.Type)) {
									for idx := range exprParams(a) {
										if !sum.storesParam[idx] {
											sum.storesParam[idx] = true
											changed = true
										}
									}
								}
							}
						}
					}
				case "call_indirect", "opt_call":
					targets, hasUnk := resolveFnVal(e.Receiver)
					for _, tid := range targets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							hasUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], nil, e.Args, 0, 0)
					}
					if hasUnk {
						for idx := range exprParams(e.Receiver) {
							if !sum.callsParam[idx] {
								sum.callsParam[idx] = true
								changed = true
							}
							for ai, a := range e.Args {
								recordCallsParamArg(idx, ai, a)
							}
						}
						for cn := range exprCaps(e.Receiver) {
							if !sum.callsCapture[cn] {
								sum.callsCapture[cn] = true
								changed = true
							}
						}
						if hasNonParamUnk(e.Receiver) {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
						}
						isNoEscapeIndirectCb := !types.ScratchTypeHasAny(e.Type) && !types.ByteViewTypeHasAny(e.Type) && isNoEscapeParamReceiver(hf, lex, e.Receiver)
						for _, a := range e.Args {
							if a != nil {
								if hasNonParamUnk(e.Receiver) {
									markCapEscape(a)
								}
								if (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") && hasNonParamUnk(e.Receiver) {
									markStructMut(a)
								}
								if exprIsFnValue(a) {
									cbTargets, _ := resolveFnVal(a)
									for _, cbTid := range cbTargets {
										propagateCalleeSummary(cbTid, summaries[cbTid], nil, nil, 0, 0)
									}
								}
								if !(isNoEscapeIndirectCb && isDirectScratchSpanArgType(a.Type)) {
									for idx := range exprParams(a) {
										if !sum.storesParam[idx] {
											sum.storesParam[idx] = true
											changed = true
										}
									}
								}
							}
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}
}
