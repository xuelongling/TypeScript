// SPDX-License-Identifier: Apache-2.0
// Forward active-borrow conflict checker across statements, expressions, calls, and sync HOFs.
package borrow

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (ab *activeBorrowCtx) runForwardConflictCheck() {
	c := ab.c
	hf := ab.hf
	summaries := ab.summaries
	transitiveCaptures := ab.transitiveCaptures
	lex := ab.lex
	resolveFnVal := ab.resolveFnVal
	varOwners := ab.varOwners
	spanVars := ab.spanVars
	liveAfterStmt := ab.liveAfterStmt
	liveAfterCond := ab.liveAfterCond
	throwLiveStmt := ab.throwLiveStmt
	exprMayHoldArray := ab.exprMayHoldArray
	exprMayThrow := ab.exprMayThrow
	exprOwners := ab.exprOwners
	exprSpanInfo := ab.exprSpanInfo
	exprSpanUses := ab.exprSpanUses
	unionSets := ab.unionSets
	emitConflict := ab.emitConflict
	emitEscape := ab.emitEscape

	// 3. Forward conflict checker using exact real-last-use-point liveness.
	reported := map[string]bool{}
	reportOnce := func(msg string, sp schema.Span) {
		key := fmt.Sprintf("%s:%d:%d:%s", sp.File, sp.StartLine, sp.StartCol, msg)
		if reported[key] {
			return
		}
		reported[key] = true
		emitConflict(msg, sp)
	}

	checkActiveConflict := func(
		opKind string, // "struct_mut" | "mut_borrow" | "read_borrow" | "arr_access"
		targetOwners map[string]bool,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		excludeVar string,
		sp schema.Span,
	) {
		checkOne := func(b *spanBorrowInfo, label string) {
			if b == nil || !c.ownersOverlap(b.owners, targetOwners) {
				return
			}
			switch opKind {
			case "struct_mut":
				reportOnce(fmt.Sprintf("cannot structurally mutate borrowed container while span '%s' is active", label), sp)
			case "mut_borrow":
				reportOnce(fmt.Sprintf("cannot create overlapping mutable Span while span '%s' is active on the same container", label), sp)
			case "read_borrow":
				if b.isMut {
					reportOnce(fmt.Sprintf("cannot create ReadSpan while mutable Span '%s' is active on the same container", label), sp)
				}
			case "arr_access":
				if b.isMut {
					reportOnce(fmt.Sprintf("cannot access underlying array directly while exclusive mutable Span '%s' is active", label), sp)
				}
			}
		}
		for vName := range liveVars {
			if vName == excludeVar || !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil {
				checkOne(sv, vName)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && excludeVar != "" && tb.varKey == excludeVar {
				continue
			}
			checkOne(tb, "temporary")
		}
	}

	checkHeapConflict := func(callLabel string, liveVars map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, sp schema.Span) {
		for vName := range liveVars {
			if !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil && ownerSetTouchesHeap(sv.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may structurally mutate container borrowed by active span '%s'", callLabel, vName), sp)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && ownerSetTouchesHeap(tb.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may structurally mutate container borrowed by active temporary span", callLabel), sp)
			}
		}
	}

	checkHeapElemAccessConflict := func(callLabel string, liveVars map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, sp schema.Span) {
		for vName := range liveVars {
			if !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil && sv.isMut && ownerSetTouchesHeap(sv.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may access underlying array while exclusive mutable Span '%s' is active", callLabel, vName), sp)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && tb.isMut && ownerSetTouchesHeap(tb.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may access underlying array while exclusive mutable temporary Span is active", callLabel), sp)
			}
		}
	}

	var checkTargetsAgainstBorrows func(
		targets []string,
		hasUnknown bool,
		callLabel string,
		recv *schema.Expr,
		args []*schema.Expr,
		argOffset int,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		sp schema.Span,
		depth int,
	)
	checkTargetsAgainstBorrows = func(
		targets []string,
		hasUnknown bool,
		callLabel string,
		recv *schema.Expr,
		args []*schema.Expr,
		argOffset int,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		sp schema.Span,
		depth int,
	) {
		if depth > 8 {
			return
		}
		capOwnersOf := func(tid string, capName string) map[string]bool {
			k := capName
			if clScope := lex.closureScopeKeys[tid]; clScope != nil {
				if mapped, ok := clScope[capName]; ok && mapped != "" {
					k = mapped
				}
			}
			if o := varOwners[k]; len(o) > 0 {
				return o
			}
			return map[string]bool{"var:" + k: true}
		}
		for _, tid := range targets {
			sum := summaries[tid]
			if sum == nil || strings.HasPrefix(tid, "extern:") {
				hasUnknown = true
				continue
			}
			tOff := c.calleeParamOffset(tid, argOffset)
			argForParam := func(pIdx int) *schema.Expr {
				if tOff == 1 && pIdx == 0 {
					return recv
				}
				ai := pIdx - tOff
				if ai >= 0 && ai < len(args) {
					return args[ai]
				}
				return nil
			}
			if tOff == 1 && recv != nil {
				if sum.structMutatesParam[0] {
					checkActiveConflict("struct_mut", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.elemAccessParam[0] {
					checkActiveConflict("arr_access", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.mutBorrowsParam[0] && exprMayHoldArray(recv) {
					checkActiveConflict("mut_borrow", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.readBorrowsParam[0] && exprMayHoldArray(recv) {
					checkActiveConflict("read_borrow", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for i, a := range args {
				pIdx := i + tOff
				if sum.structMutatesParam[pIdx] {
					checkActiveConflict("struct_mut", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.elemAccessParam[pIdx] {
					checkActiveConflict("arr_access", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.mutBorrowsParam[pIdx] && exprMayHoldArray(a) {
					checkActiveConflict("mut_borrow", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.readBorrowsParam[pIdx] && exprMayHoldArray(a) {
					checkActiveConflict("read_borrow", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for capName := range sum.structMutatesCapture {
				checkActiveConflict("struct_mut", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.elemAccessCapture {
				checkActiveConflict("arr_access", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.mutBorrowsCapture {
				checkActiveConflict("mut_borrow", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.readBorrowsCapture {
				checkActiveConflict("read_borrow", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			globalOwnersOf := func(g string) map[string]bool {
				out := map[string]bool{"global:" + g: true}
				if gl := c.globalByID[g]; gl != nil {
					if hks := c.arrayElemHeapKeys(gl.Type); len(hks) > 0 {
						addHeapKeys(out, hks)
					} else if hasAnyArrayLikeArm(gl.Type) || types.RemoveNullishUnion(gl.Type) == "unknown" {
						out["heap:any"] = true
					}
				} else {
					out["heap:any"] = true
				}
				return out
			}
			for g := range sum.structMutatesGlobal {
				checkActiveConflict("struct_mut", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.elemAccessGlobal {
				checkActiveConflict("arr_access", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.mutBorrowsGlobal {
				checkActiveConflict("mut_borrow", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.readBorrowsGlobal {
				checkActiveConflict("read_borrow", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			if len(sum.mutBorrowsHeapKeys) > 0 {
				checkActiveConflict("mut_borrow", sum.mutBorrowsHeapKeys, liveVars, initialized, tempBorrows, "", sp)
			}
			if len(sum.readBorrowsHeapKeys) > 0 {
				checkActiveConflict("read_borrow", sum.readBorrowsHeapKeys, liveVars, initialized, tempBorrows, "", sp)
			}
			if sum.structMutatesHeap {
				checkHeapConflict(callLabel, liveVars, initialized, tempBorrows, sp)
			}
			if sum.elemAccessHeap {
				checkHeapElemAccessConflict(callLabel, liveVars, initialized, tempBorrows, sp)
			}
			// Check synchronous callback arguments invoked by callee via `callsParam`.
			for pIdx := range sum.callsParam {
				cbArg := argForParam(pIdx)
				if cbArg == nil {
					continue
				}
				cbTargets, cbUnk := resolveFnVal(cbArg)
				cbLive := unionSets(liveVars, exprSpanUses(cbArg))
				checkTargetsAgainstBorrows(cbTargets, cbUnk, callLabel+" callback", nil, nil, 0, cbLive, initialized, tempBorrows, sp, depth+1)
				cbArgParams := sum.callsParamArgParams[pIdx]
				cbHasNonParam := sum.callsParamHasNonParamArg[pIdx]
				for _, cbTid := range cbTargets {
					cbSum := summaries[cbTid]
					if cbSum == nil {
						continue
					}
					for cbArgIdx, callerParamSet := range cbArgParams {
						for outerPIdx := range callerParamSet {
							actualArg := argForParam(outerPIdx)
							if actualArg == nil {
								continue
							}
							if cbSum.structMutatesParam[cbArgIdx] {
								checkActiveConflict("struct_mut", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.elemAccessParam[cbArgIdx] {
								checkActiveConflict("arr_access", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.mutBorrowsParam[cbArgIdx] && exprMayHoldArray(actualArg) {
								checkActiveConflict("mut_borrow", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.readBorrowsParam[cbArgIdx] && exprMayHoldArray(actualArg) {
								checkActiveConflict("read_borrow", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
						}
					}
					cbFn := c.fnByID[cbTid]
					for cbArgIdx := range cbHasNonParam {
						if cbSum.structMutatesParam[cbArgIdx] {
							checkHeapConflict(callLabel+" callback", cbLive, initialized, tempBorrows, sp)
						}
						if cbSum.elemAccessParam[cbArgIdx] {
							checkHeapElemAccessConflict(callLabel+" callback", cbLive, initialized, tempBorrows, sp)
						}
						if cbSum.mutBorrowsParam[cbArgIdx] || cbSum.readBorrowsParam[cbArgIdx] {
							ow := map[string]bool{}
							var hks []string
							if cbFn != nil && cbArgIdx >= 0 && cbArgIdx < len(cbFn.Params) {
								hks = c.arrayElemHeapKeys(cbFn.Params[cbArgIdx].Type)
							}
							if len(hks) == 0 {
								hks = []string{"heap:any"}
							}
							addHeapKeys(ow, hks)
							if cbSum.mutBorrowsParam[cbArgIdx] {
								checkActiveConflict("mut_borrow", ow, cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.readBorrowsParam[cbArgIdx] {
								checkActiveConflict("read_borrow", ow, cbLive, initialized, tempBorrows, "", sp)
							}
						}
					}
				}
				if cbUnk {
					for _, callerParamSet := range cbArgParams {
						for outerPIdx := range callerParamSet {
							if actualArg := argForParam(outerPIdx); actualArg != nil {
								if exprMayHoldArray(actualArg) {
									checkActiveConflict("struct_mut", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
								}
							}
						}
					}
				}
			}
		}
		if hasUnknown {
			if recv != nil {
				if exprMayHoldArray(recv) {
					checkActiveConflict("struct_mut", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for _, a := range args {
				if a != nil {
					if exprMayHoldArray(a) {
						checkActiveConflict("struct_mut", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
					}
					if exprIsFnValue(a) {
						cbTargets, cbUnk := resolveFnVal(a)
						cbLive := unionSets(liveVars, exprSpanUses(a))
						checkTargetsAgainstBorrows(cbTargets, cbUnk, callLabel+" callback", nil, nil, 0, cbLive, initialized, tempBorrows, sp, depth+1)
					}
				}
			}
			checkHeapConflict(callLabel, liveVars, initialized, tempBorrows, sp)
		}
	}

	checkSyncHofCallback := func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo) {
		if e == nil || len(e.Args) == 0 || e.Args[0] == nil {
			return
		}
		elemParams, selfParam := syncHofCallbackShape(e.Kind, e.Op)
		if len(elemParams) == 0 && selfParam < 0 {
			return
		}
		hofLive := unionSets(liveAfter, exprSpanUses(e.Args[0]))
		cbTargets, cbUnk := resolveFnVal(e.Args[0])
		checkTargetsAgainstBorrows(cbTargets, cbUnk, e.Op+" callback", nil, nil, 0, hofLive, initialized, tempBorrows, e.Span, 0)
		recv := unwrapBorrowRecv(e.Receiver)
		isLitArr := e.Kind == "arr_op" && recv != nil && (recv.Kind == "array_lit" || recv.Kind == "tuple_lit")
		recvType := ""
		if e.Receiver != nil {
			recvType = e.Receiver.Type
		}
		checkCbParamOnOwners := func(cbSum *fnBorrowSummary, pIdx int, owners map[string]bool) {
			if cbSum == nil || len(owners) == 0 {
				return
			}
			if cbSum.structMutatesParam[pIdx] {
				checkActiveConflict("struct_mut", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.elemAccessParam[pIdx] {
				checkActiveConflict("arr_access", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.mutBorrowsParam[pIdx] {
				checkActiveConflict("mut_borrow", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.readBorrowsParam[pIdx] {
				checkActiveConflict("read_borrow", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
		}
		for _, cbTid := range cbTargets {
			cbSum := summaries[cbTid]
			if cbSum == nil {
				continue
			}
			if isLitArr {
				for _, pIdx := range elemParams {
					for _, elArg := range recv.Args {
						checkCbParamOnOwners(cbSum, pIdx, exprOwners(elArg))
					}
				}
			} else {
				cbFn := c.fnByID[cbTid]
				for _, pIdx := range elemParams {
					if !cbSum.structMutatesParam[pIdx] && !cbSum.elemAccessParam[pIdx] && !cbSum.mutBorrowsParam[pIdx] && !cbSum.readBorrowsParam[pIdx] {
						continue
					}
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
					ow := map[string]bool{}
					addHeapKeys(ow, hks)
					checkCbParamOnOwners(cbSum, pIdx, ow)
				}
			}
			if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
				checkCbParamOnOwners(cbSum, 0, exprOwners(e.Args[1]))
			}
			if selfParam >= 0 && e.Receiver != nil {
				checkCbParamOnOwners(cbSum, selfParam, exprOwners(e.Receiver))
			}
		}
		if cbUnk {
			if isLitArr {
				for _, elArg := range recv.Args {
					if elArg != nil && exprMayHoldArray(elArg) {
						checkActiveConflict("struct_mut", exprOwners(elArg), hofLive, initialized, tempBorrows, "", e.Span)
					}
				}
			}
			if selfParam >= 0 && e.Receiver != nil && exprMayHoldArray(e.Receiver) {
				checkActiveConflict("struct_mut", exprOwners(e.Receiver), hofLive, initialized, tempBorrows, "", e.Span)
			}
		}
	}

	var curThrowLive map[string]bool
	var checkExprReborrow func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string, allowSelfReborrow bool)
	checkExpr := func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string) {
		checkExprReborrow(e, liveAfter, initialized, tempBorrows, expectedType, false)
	}
	checkExprReborrow = func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string, allowSelfReborrow bool) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "binary":
			liveForLeft := unionSets(liveAfter, exprSpanUses(e.Right))
			if e.Op == "||" || e.Op == "&&" {
				checkExprReborrow(e.Left, liveForLeft, initialized, tempBorrows, expectedType, allowSelfReborrow)
				checkExprReborrow(e.Right, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
			} else {
				checkExpr(e.Left, liveForLeft, initialized, tempBorrows, "")
				checkExpr(e.Right, liveAfter, initialized, tempBorrows, "")
			}
		case "nullish":
			liveForLeft := unionSets(liveAfter, exprSpanUses(e.Right))
			checkExprReborrow(e.Left, liveForLeft, initialized, tempBorrows, expectedType, allowSelfReborrow)
			checkExprReborrow(e.Right, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
		case "unary":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
			if (e.Op == "++" || e.Op == "--") && e.Left != nil {
				if e.Left.Kind == "arr_op" && e.Left.Op == "length" {
					checkActiveConflict("struct_mut", exprOwners(e.Left.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				} else if e.Left.Kind == "prop_get" || e.Left.Kind == "opt_prop" {
					if e.Left.Name == "length" && e.Left.Receiver != nil && hasAnyArrayLikeArm(e.Left.Receiver.Type) {
						checkActiveConflict("struct_mut", exprOwners(e.Left.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
					}
					if setTargets, setUnk := c.resolveAccessorTargets(e.Left, "setter"); len(setTargets) > 0 || setUnk {
						checkTargetsAgainstBorrows(setTargets, setUnk, "set "+e.Left.Name, e.Left.Receiver, nil, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
					}
				}
			}
		case "typeof", "instanceof", "convert":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
		case "spread":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
			if e.Left != nil && hasAnyArrayLikeArm(e.Left.Type) {
				checkActiveConflict("arr_access", exprOwners(e.Left), liveAfter, initialized, tempBorrows, "", e.Span)
			}
		case "cast", "non_null":
			nextExp := expectedType
			if nextExp == "" && e.Kind == "cast" && types.SpanTypeHasAny(e.Type) && (e.Left == nil || !types.SpanTypeHasAny(e.Left.Type)) {
				nextExp = e.Type
			}
			checkExprReborrow(e.Left, liveAfter, initialized, tempBorrows, nextExp, allowSelfReborrow)
		case "ternary":
			liveForCond := unionSets(liveAfter, unionSets(exprSpanUses(e.Then), exprSpanUses(e.Else)))
			checkExpr(e.Cond, liveForCond, initialized, tempBorrows, "")
			checkExprReborrow(e.Then, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
			checkExprReborrow(e.Else, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
		case "seq":
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				exp := ""
				reborrow := false
				if i == len(e.Args)-1 {
					exp = expectedType
					reborrow = allowSelfReborrow
				}
				checkExprReborrow(a, rem, initialized, tempBorrows, exp, reborrow)
			}
		case "assign":
			checkExpr(e.Left, unionSets(liveAfter, exprSpanUses(e.Right)), initialized, tempBorrows, "")
			tgt := ""
			rhsLive := liveAfter
			isLocalOrOwnEnv := e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0))
			isOuterEnv := e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0
			lKey := ""
			if e.Left != nil {
				tgt = e.Left.Type
				lKey = lex.varKeyOfExpr(e.Left)
				if e.Op == "=" && (isLocalOrOwnEnv || isOuterEnv) && spanVars[lKey] != nil {
					isDirectSafeRebind := func(rhs *schema.Expr) bool {
						if rhs == nil || (rhs.Kind != "read_span" && rhs.Kind != "mut_span" && rhs.Kind != "string_view" && !(rhs.Kind == "byte_op" && (rhs.Op == "reader_new" || rhs.Op == "writer_new"))) {
							return false
						}
						if exprMayThrow(rhs.Receiver) || exprMayThrow(rhs.Left) {
							return false
						}
						for _, a := range rhs.Args {
							if exprMayThrow(a) {
								return false
							}
						}
						return true
					}
					if !(curThrowLive[lKey] && exprMayThrow(e.Right) && !isDirectSafeRebind(e.Right)) {
						rhsLive = copyStringBoolMap(liveAfter)
						delete(rhsLive, lKey)
					}
				}
			}
			checkExpr(e.Right, rhsLive, initialized, tempBorrows, tgt)
			if isOuterEnv && e.Right != nil && (types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type)) {
				if info, ok := exprSpanInfo(e.Right, e.Left.Type); ok {
					_, innerFnIDs := c.ResolveEnvVarOwnerFrame(hf.ID, e.Left.EnvDepth, nil)
					escaped := false
					for ow := range info.owners {
						for _, innerID := range innerFnIDs {
							if strings.HasPrefix(ow, "alloc:"+innerID+":") || strings.HasPrefix(ow, "span_param:"+innerID+":") {
								emitEscape(fmt.Sprintf("cannot store borrow of closure-local container into outer variable '%s'", e.Left.Name), e.Span)
								escaped = true
								break
							}
						}
						if escaped {
							break
						}
					}
				}
			}
			if (isLocalOrOwnEnv || isOuterEnv) && spanVars[lKey] != nil {
				initialized[lKey] = true
			}
		case "read_span":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			checkActiveConflict("read_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
				checkActiveConflict("read_borrow", exprOwners(e.Left), liveAfter, initialized, tempBorrows, "", e.Span)
			} else {
				liveForRecv := copyStringBoolMap(liveAfter)
				if e.Left != nil {
					liveForRecv = unionSets(liveForRecv, exprSpanUses(e.Left))
				}
				for _, a := range e.Args {
					liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
				}
				checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
				if e.Left != nil {
					rem := copyStringBoolMap(liveAfter)
					for _, a := range e.Args {
						rem = unionSets(rem, exprSpanUses(a))
					}
					checkExpr(e.Left, rem, initialized, tempBorrows, "")
				}
				for i, a := range e.Args {
					rem := copyStringBoolMap(liveAfter)
					for j := i + 1; j < len(e.Args); j++ {
						rem = unionSets(rem, exprSpanUses(e.Args[j]))
					}
					checkExpr(a, rem, initialized, tempBorrows, "")
				}
			}
		case "mut_span":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			checkActiveConflict("mut_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
		case "byte_op":
			if e.Op == "reader_new" || e.Op == "writer_new" {
				checkExpr(e.Receiver, liveAfter, initialized, tempBorrows, "")
				if e.Receiver != nil && !types.ScratchTypeHasAny(e.Receiver.Type) {
					selfKey := ""
					cur := e.Receiver
					for cur != nil && (cur.Kind == "non_null" || cur.Kind == "cast") {
						cur = cur.Left
					}
					if cur != nil && (cur.Kind == "local" || cur.Kind == "env_var") {
						if k := lex.varKeyOfExpr(cur); spanVars[k] != nil {
							selfKey = k
						}
					}
					if e.Op == "writer_new" {
						checkActiveConflict("mut_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, selfKey, e.Span)
					} else {
						checkActiveConflict("read_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, selfKey, e.Span)
					}
				}
			} else {
				liveForRecv := copyStringBoolMap(liveAfter)
				for _, a := range e.Args {
					liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
				}
				checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
				recvUses := exprSpanUses(e.Receiver)
				for i, a := range e.Args {
					rem := unionSets(liveAfter, recvUses)
					for j := i + 1; j < len(e.Args); j++ {
						rem = unionSets(rem, exprSpanUses(e.Args[j]))
					}
					checkExpr(a, rem, initialized, tempBorrows, "")
				}
			}
		case "arr_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if isStructuralArrayMutOp(e.Op) {
				checkActiveConflict("struct_mut", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
			} else if e.Op != "length" {
				arrAccessLive := liveAfter
				if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 && e.Args[0] != nil {
					arrAccessLive = unionSets(liveAfter, exprSpanUses(e.Args[0]))
				}
				checkActiveConflict("arr_access", exprOwners(e.Receiver), arrAccessLive, initialized, tempBorrows, "", e.Span)
			}
			if e.Op == "concat" {
				for _, a := range e.Args {
					if a != nil && (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") {
						checkActiveConflict("arr_access", exprOwners(a), liveAfter, initialized, tempBorrows, "", e.Span)
					}
				}
			}
			if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 && e.Args[0] != nil {
				checkSyncHofCallback(e, liveAfter, initialized, tempBorrows)
			}
		case "map_op", "set_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if e.Op == "forEach" && len(e.Args) > 0 && e.Args[0] != nil {
				checkSyncHofCallback(e, liveAfter, initialized, tempBorrows)
			}
		case "prop_set":
			liveForRecv := unionSets(liveAfter, exprSpanUses(e.Right))
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			if e.Op != "" && e.Op != "=" {
				if getTargets, getUnk := c.resolveAccessorTargets(e, "getter"); len(getTargets) > 0 || getUnk {
					checkTargetsAgainstBorrows(getTargets, getUnk, "get "+e.Name, e.Receiver, nil, 1, liveForRecv, initialized, tempBorrows, e.Span, 0)
				}
			}
			checkExpr(e.Right, liveAfter, initialized, tempBorrows, "")
			if e.Name == "length" && e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("struct_mut", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
			if accTargets, accUnk := c.resolveAccessorTargets(e, "setter"); len(accTargets) > 0 || accUnk {
				var setArgs []*schema.Expr
				if e.Right != nil {
					setArgs = []*schema.Expr{e.Right}
				}
				checkTargetsAgainstBorrows(accTargets, accUnk, "set "+e.Name, e.Receiver, setArgs, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
			}
		case "elem_set":
			rhs := schema.AssignRHS(e)
			liveForRecv := unionSets(liveAfter, exprSpanUses(rhs))
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			recvSpanUses := exprSpanUses(e.Receiver)
			subTempBorrows := tempBorrows
			if e.Receiver != nil && types.SpanTypeHasAny(e.Receiver.Type) {
				directRecvKey := ""
				curRecv := e.Receiver
				for curRecv != nil && (curRecv.Kind == "non_null" || curRecv.Kind == "cast") {
					curRecv = curRecv.Left
				}
				if curRecv != nil && (curRecv.Kind == "local" || curRecv.Kind == "env_var") {
					if k := lex.varKeyOfExpr(curRecv); spanVars[k] != nil {
						directRecvKey = k
					}
				}
				if info, ok := exprSpanInfo(e.Receiver, e.Receiver.Type); ok {
					tb := &spanBorrowInfo{
						owners:   info.owners,
						isMut:    info.isMut,
						heapKeys: info.heapKeys,
						varKey:   directRecvKey,
						span:     e.Receiver.Span,
					}
					subTempBorrows = append(append([]*spanBorrowInfo(nil), tempBorrows...), tb)
				}
			}
			for i, a := range e.Args {
				rem := unionSets(liveAfter, recvSpanUses)
				if e.Right != nil {
					rem = unionSets(rem, exprSpanUses(e.Right))
				}
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, subTempBorrows, "")
			}
			if e.Right != nil {
				checkExpr(e.Right, unionSets(liveAfter, recvSpanUses), initialized, subTempBorrows, "")
			}
			// Direct element write through underlying array conflicts with active exclusive mutable Span<T>
			// (while remaining allowed during ReadSpan<T> per ADR-0020 serial element write visibility).
			if e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("arr_access", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
		case "elem_get", "opt_elem":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			recvSpanUses := exprSpanUses(e.Receiver)
			subTempBorrows := tempBorrows
			if e.Receiver != nil && types.SpanTypeHasAny(e.Receiver.Type) {
				directRecvKey := ""
				curRecv := e.Receiver
				for curRecv != nil && (curRecv.Kind == "non_null" || curRecv.Kind == "cast") {
					curRecv = curRecv.Left
				}
				if curRecv != nil && (curRecv.Kind == "local" || curRecv.Kind == "env_var") {
					if k := lex.varKeyOfExpr(curRecv); spanVars[k] != nil {
						directRecvKey = k
					}
				}
				if info, ok := exprSpanInfo(e.Receiver, e.Receiver.Type); ok {
					tb := &spanBorrowInfo{
						owners:   info.owners,
						isMut:    info.isMut,
						heapKeys: info.heapKeys,
						varKey:   directRecvKey,
						span:     e.Receiver.Span,
					}
					subTempBorrows = append(append([]*spanBorrowInfo(nil), tempBorrows...), tb)
				}
			}
			for i, a := range e.Args {
				rem := unionSets(liveAfter, recvSpanUses)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, subTempBorrows, "")
			}
			if e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("arr_access", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
		case "prop_get", "opt_prop", "math_op", "str_op", "vec_op", "scratch_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			if e.Left != nil {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(e.Left))
			}
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			if e.Left != nil {
				rem := copyStringBoolMap(liveAfter)
				for _, a := range e.Args {
					rem = unionSets(rem, exprSpanUses(a))
				}
				checkExpr(e.Left, rem, initialized, tempBorrows, "")
			}
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if e.Kind == "prop_get" || e.Kind == "opt_prop" {
				if accTargets, accUnk := c.resolveAccessorTargets(e, "getter"); len(accTargets) > 0 || accUnk {
					checkTargetsAgainstBorrows(accTargets, accUnk, "get "+e.Name, e.Receiver, nil, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
				}
			}
		case "array_lit", "tuple_lit":
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
		case "object_lit":
			for i, p := range e.Props {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Props); j++ {
					rem = unionSets(rem, exprSpanUses(e.Props[j].Value))
				}
				checkExpr(p.Value, rem, initialized, tempBorrows, "")
			}
		case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor":
			var targets []string
			var hasUnk bool
			argOffset := 0
			callLabel := e.Name
			if e.Kind == "call_indirect" || e.Kind == "opt_call" {
				targets, hasUnk = resolveFnVal(e.Receiver)
				if callLabel == "" {
					callLabel = "indirect call"
				}
			} else {
				targets, hasUnk = c.resolveCallTargets(e)
				if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
					argOffset = 1
				}
				if callLabel == "" {
					callLabel = e.Target
				}
				// Builtin `new Map()` / `new Set()` have no user constructor and do not mutate arbitrary heap arrays.
				if e.Kind == "new" && hasUnk && (strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")) {
					hasUnk = false
				}
			}
			var singleCallee *schema.Function
			if len(targets) == 1 && !hasUnk {
				singleCallee = c.fnByID[targets[0]]
			}
			var indirectParamTypes []string
			if (e.Kind == "call_indirect" || e.Kind == "opt_call") && e.Receiver != nil {
				if ps, _, ok := types.ParseFnSigType(types.RemoveNullishUnion(e.Receiver.Type)); ok {
					indirectParamTypes = ps
				}
			}

			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")

			callTemps := append([]*spanBorrowInfo(nil), tempBorrows...)
			var callArrArgs []map[string]bool
			type callFnSpanCap struct {
				caps map[string]bool
				span schema.Span
			}
			var callFnArgs []callFnSpanCap
			collectSpanCapsFromTargets := func(tids []string) map[string]bool {
				out := map[string]bool{}
				for _, tid := range tids {
					clScope := lex.closureScopeKeys[tid]
					mapKey := func(name string) string {
						if mapped, ok := clScope[name]; ok && mapped != "" {
							return mapped
						}
						return name
					}
					if sum := summaries[tid]; sum != nil {
						for cn := range sum.usesSpanCapture {
							k := mapKey(cn)
							if spanVars[k] != nil {
								out[k] = true
							}
						}
					}
					for _, capVar := range transitiveCaptures[tid] {
						k := mapKey(capVar.Name)
						if spanVars[k] != nil {
							out[k] = true
						}
					}
				}
				return out
			}
			unwrapDirectSpanVar := func(ex *schema.Expr) (string, bool) {
				cur := ex
				for cur != nil && (cur.Kind == "non_null" || cur.Kind == "cast") {
					cur = cur.Left
				}
				if cur != nil && (cur.Kind == "local" || cur.Kind == "env_var") {
					k := lex.varKeyOfExpr(cur)
					if spanVars[k] != nil {
						return k, true
					}
				}
				return "", false
			}
			if e.Receiver != nil {
				if exprMayHoldArray(e.Receiver) {
					callArrArgs = append(callArrArgs, exprOwners(e.Receiver))
				}
			}
			checkMutSpanAgainstArrArgs := func(owners map[string]bool, sp schema.Span) {
				for _, arrOwners := range callArrArgs {
					if c.ownersOverlap(owners, arrOwners) {
						reportOnce("cannot pass exclusive mutable Span alongside an alias to its underlying array", sp)
						return
					}
				}
			}
			callLive := copyStringBoolMap(liveAfter)
			if e.Kind == "call_indirect" || e.Kind == "opt_call" {
				callLive = unionSets(callLive, exprSpanUses(e.Receiver))
			}
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				paramT := ""
				if singleCallee != nil {
					pOff := c.calleeParamOffset(singleCallee.ID, argOffset)
					if i+pOff < len(singleCallee.Params) {
						paramT = singleCallee.Params[i+pOff].Type
					}
				} else if len(targets) > 0 {
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, argOffset)
						if cf := c.fnByID[tid]; cf != nil && i+pOff < len(cf.Params) {
							pt := cf.Params[i+pOff].Type
							if types.SpanTypeHasAny(pt) {
								if paramT == "" || types.SpanTypeIsMut(pt) {
									paramT = pt
								}
							}
						}
					}
				} else if i < len(indirectParamTypes) {
					paramT = indirectParamTypes[i]
				}
				if a != nil && exprIsFnValue(a) {
					callLive = unionSets(callLive, exprSpanUses(a))
					cbTargets, _ := resolveFnVal(a)
					if caps := collectSpanCapsFromTargets(cbTargets); len(caps) > 0 {
						callFnArgs = append(callFnArgs, callFnSpanCap{caps: caps, span: a.Span})
					}
				}
				if directKey, isDirectSpanVar := unwrapDirectSpanVar(a); isDirectSpanVar {
					checkExpr(a, rem, initialized, callTemps, "")
					if info, ok := exprSpanInfo(a, paramT); ok {
						argIsMut := info.isMut
						if types.SpanTypeHasAny(paramT) {
							argIsMut = types.SpanTypeIsMut(paramT)
						}
						argInfo := &spanBorrowInfo{owners: info.owners, isMut: argIsMut, span: a.Span}
						if argIsMut {
							checkActiveConflict("mut_borrow", argInfo.owners, rem, initialized, callTemps, directKey, a.Span)
							checkMutSpanAgainstArrArgs(argInfo.owners, a.Span)
						} else {
							checkActiveConflict("read_borrow", argInfo.owners, rem, initialized, callTemps, directKey, a.Span)
						}
						for _, tid := range targets {
							clScope := lex.closureScopeKeys[tid]
							for _, capVar := range transitiveCaptures[tid] {
								ck := capVar.Name
								if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
									ck = mapped
								}
								if ck == directKey && (argIsMut || spanVars[directKey].isMut) {
									reportOnce(fmt.Sprintf("cannot pass span '%s' to closure that also captures it", capVar.Name), a.Span)
									break
								}
							}
						}
						callTemps = append(callTemps, argInfo)
					}
				} else {
					checkExprReborrow(a, rem, initialized, callTemps, paramT, true)
					if info, ok := exprSpanInfo(a, paramT); ok {
						argIsMut := info.isMut
						if types.SpanTypeHasAny(paramT) {
							argIsMut = types.SpanTypeIsMut(paramT)
						}
						argInfo := &spanBorrowInfo{owners: info.owners, isMut: argIsMut, span: a.Span}
						if argIsMut {
							checkMutSpanAgainstArrArgs(argInfo.owners, a.Span)
						}
						callTemps = append(callTemps, argInfo)
					} else if exprMayHoldArray(a) {
						arrO := exprOwners(a)
						checkActiveConflict("arr_access", arrO, map[string]bool{}, initialized, callTemps, "", a.Span)
						callArrArgs = append(callArrArgs, arrO)
					}
				}
			}
			// Enforce mutual exclusion for sibling callable arguments (and direct closure callees)
			// capturing exclusive mutable Span<T> against span args, array args, and other callables.
			if calleeCaps := collectSpanCapsFromTargets(targets); len(calleeCaps) > 0 {
				callFnArgs = append(callFnArgs, callFnSpanCap{caps: calleeCaps, span: e.Span})
			}
			for fi, fa := range callFnArgs {
				for capName := range fa.caps {
					sv := spanVars[capName]
					if sv == nil {
						continue
					}
					for _, tb := range callTemps {
						if tb != nil && c.ownersOverlap(sv.owners, tb.owners) && (sv.isMut || tb.isMut) {
							reportOnce(fmt.Sprintf("cannot pass span alongside callable capturing overlapping exclusive mutable Span '%s'", capName), fa.span)
						}
					}
					if sv.isMut {
						for _, arrO := range callArrArgs {
							if c.ownersOverlap(sv.owners, arrO) {
								reportOnce(fmt.Sprintf("cannot pass underlying array alongside callable capturing exclusive mutable Span '%s'", capName), fa.span)
							}
						}
					}
					for fj := fi + 1; fj < len(callFnArgs); fj++ {
						for capB := range callFnArgs[fj].caps {
							svB := spanVars[capB]
							if svB != nil && c.ownersOverlap(sv.owners, svB.owners) && (sv.isMut || svB.isMut) {
								reportOnce(fmt.Sprintf("cannot pass multiple callables capturing overlapping exclusive mutable Span '%s'", capName), callFnArgs[fj].span)
							}
						}
					}
				}
			}

			checkTargetsAgainstBorrows(targets, hasUnk, callLabel, e.Receiver, e.Args, argOffset, callLive, initialized, callTemps, e.Span, 0)
		}

		isShortCircuit := e.Kind == "binary" && (e.Op == "||" || e.Op == "&&")
		if types.SpanTypeHasAny(expectedType) && e.Kind != "read_span" && e.Kind != "mut_span" && e.Kind != "string_view" && e.Kind != "byte_op" && e.Kind != "ternary" && e.Kind != "nullish" && !isShortCircuit && e.Kind != "seq" && e.Kind != "cast" && e.Kind != "non_null" {
			isArr := hasAnyArrayLikeArm(e.Type)
			_, isSpanExpr := exprSpanInfo(e, expectedType)
			if isArr || isSpanExpr {
				selfKey := ""
				if allowSelfReborrow && (e.Kind == "local" || e.Kind == "env_var") {
					if k := lex.varKeyOfExpr(e); spanVars[k] != nil {
						selfKey = k
					}
				}
				if types.SpanTypeIsMut(expectedType) {
					checkActiveConflict("mut_borrow", exprOwners(e), liveAfter, initialized, tempBorrows, selfKey, e.Span)
				} else {
					checkActiveConflict("read_borrow", exprOwners(e), liveAfter, initialized, tempBorrows, selfKey, e.Span)
				}
			}
		}
	}

	var checkStmt func(st *schema.Stmt, initialized map[string]bool)
	var checkStmts func(stmts []schema.Stmt, initialized map[string]bool)
	checkStmts = func(stmts []schema.Stmt, initialized map[string]bool) {
		for i := range stmts {
			checkStmt(&stmts[i], initialized)
		}
	}
	checkStmt = func(st *schema.Stmt, initialized map[string]bool) {
		if st == nil {
			return
		}
		prevThrowLive := curThrowLive
		curThrowLive = throwLiveStmt[st]
		defer func() { curThrowLive = prevThrowLive }()
		la := liveAfterStmt[st]
		if la == nil {
			la = map[string]bool{}
		}
		lac := liveAfterCond[st]
		if lac == nil {
			lac = la
		}
		switch st.Kind {
		case "var":
			checkExpr(st.Expr, la, initialized, nil, st.Type)
			stKey := lex.varKeyOfStmt(st)
			if spanVars[stKey] != nil {
				initialized[stKey] = true
			}
		case "expr", "return", "throw":
			checkExpr(st.Expr, la, initialized, nil, "")
		case "block", "labeled", "scratch_scope":
			checkStmts(st.Body, initialized)
		case "if":
			checkExpr(st.Cond, lac, initialized, nil, "")
			thenInit := copyStringBoolMap(initialized)
			elseInit := copyStringBoolMap(initialized)
			checkStmts(st.Then, thenInit)
			checkStmts(st.Else, elseInit)
			for k := range thenInit {
				initialized[k] = true
			}
			for k := range elseInit {
				initialized[k] = true
			}
		case "while":
			checkExpr(st.Cond, lac, initialized, nil, "")
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
		case "do_while":
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
			checkExpr(st.Cond, lac, initialized, nil, "")
		case "for":
			if st.Init != nil {
				checkStmt(st.Init, initialized)
			}
			checkExpr(st.Cond, lac, initialized, nil, "")
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
			checkExpr(st.Update, la, initialized, nil, "")
		case "for_of", "ecs_for_query":
			checkExpr(st.Expr, lac, initialized, nil, "")
			if st.Kind == "for_of" && st.Expr != nil {
				if exprMayHoldArray(st.Expr) {
					checkActiveConflict("arr_access", exprOwners(st.Expr), lac, initialized, nil, "", st.Span)
				}
			}
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
		case "switch":
			checkExpr(st.Expr, lac, initialized, nil, "")
			mergedInit := copyStringBoolMap(initialized)
			for ci := range st.Cases {
				checkExpr(st.Cases[ci].Test, lac, initialized, nil, "")
				caseInit := copyStringBoolMap(initialized)
				checkStmts(st.Cases[ci].Body, caseInit)
				for k := range caseInit {
					mergedInit[k] = true
				}
			}
			for k := range mergedInit {
				initialized[k] = true
			}
		case "try":
			tryInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, tryInit)
			for k := range tryInit {
				initialized[k] = true
			}
			if st.HasCatch {
				catchInit := copyStringBoolMap(initialized)
				checkStmts(st.CatchBody, catchInit)
				for k := range catchInit {
					initialized[k] = true
				}
			}
			checkStmts(st.Finally, initialized)
		}
	}

	initMap := map[string]bool{}
	for _, p := range hf.Params {
		if spanVars[p.Name] != nil {
			initMap[p.Name] = true
		}
	}
	for _, capVar := range transitiveCaptures[hf.ID] {
		if spanVars[capVar.Name] != nil {
			initMap[capVar.Name] = true
		}
	}
	checkStmts(hf.Body, initMap)
}
