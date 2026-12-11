// SPDX-License-Identifier: Apache-2.0
// Buffer-level active-borrow conflict tracking for ByteReader and ByteWriter over Span<u8>, ReadSpan<u8>, ScratchSpan<u8>, and ReadScratchSpan<u8>.
package borrow

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

type byteViewBorrowInfo struct {
	name   string
	owners map[string]bool
	isMut  bool
	span   schema.Span
}

// checkFunctionByteViewConflicts enforces active-borrow exclusion for ByteReader/ByteWriter over
// ReadSpan<u8>, Span<u8>, ScratchSpan<u8>, and ReadScratchSpan<u8> using real-last-use-point backward liveness.
func (c *Checker) checkFunctionByteViewConflicts(
	hf *schema.Function,
	lex *hirLexicalMap,
	emitConflict func(msg string, sp schema.Span),
) {
	bufOwners := map[string]map[string]bool{}
	bvVars := map[string]*byteViewBorrowInfo{}

	for _, p := range hf.Params {
		if isByteBufferType(p.Type) {
			bufOwners[p.Name] = map[string]bool{"param:" + p.Name: true}
		}
		if isMut, ok := types.IsDirectByteViewType(p.Type); ok {
			bvVars[p.Name] = &byteViewBorrowInfo{
				name:   p.Name,
				owners: map[string]bool{"bv_param:" + p.Name: true},
				isMut:  isMut,
				span:   hf.Span,
			}
		}
	}
	for _, cv := range hf.Captures {
		if isByteBufferType(cv.Type) {
			bufOwners[cv.Name] = map[string]bool{"cap:" + cv.Name: true}
		}
		if isMut, ok := types.IsDirectByteViewType(cv.Type); ok {
			bvVars[cv.Name] = &byteViewBorrowInfo{
				name:   cv.Name,
				owners: map[string]bool{"bv_cap:" + cv.Name: true},
				isMut:  isMut,
				span:   hf.Span,
			}
		}
	}

	var exprBufOwners func(e *schema.Expr) map[string]bool
	exprBufOwners = func(e *schema.Expr) map[string]bool {
		if e == nil {
			return nil
		}
		switch e.Kind {
		case "local", "env_var":
			k := lex.varKeyOfExpr(e)
			if o := bufOwners[k]; len(o) > 0 {
				return copyStringBoolMap(o)
			}
			if isByteBufferType(e.Type) {
				return map[string]bool{"var:" + k: true}
			}
			return nil
		case "scratch_op":
			if e.Op == "alloc_span" || e.Op == "alloc_read_span" {
				return map[string]bool{fmt.Sprintf("scratch:%p", e): true}
			}
		case "read_span", "mut_span":
			if e.Receiver != nil && (e.Receiver.Kind == "local" || e.Receiver.Kind == "env_var") {
				return map[string]bool{"arr:" + lex.varKeyOfExpr(e.Receiver): true}
			}
			if e.Receiver != nil && e.Receiver.Kind == "global" {
				return map[string]bool{"global:" + e.Receiver.Target: true}
			}
			return map[string]bool{fmt.Sprintf("span:%p", e): true}
		case "cast", "non_null":
			return exprBufOwners(e.Left)
		case "assign":
			return exprBufOwners(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprBufOwners(e.Args[len(e.Args)-1])
			}
		case "ternary":
			out := map[string]bool{}
			mergeOwnerSets(out, exprBufOwners(e.Then))
			mergeOwnerSets(out, exprBufOwners(e.Else))
			return out
		case "nullish":
			out := map[string]bool{}
			mergeOwnerSets(out, exprBufOwners(e.Left))
			mergeOwnerSets(out, exprBufOwners(e.Right))
			return out
		}
		return nil
	}

	var exprBVInfo func(e *schema.Expr) (*byteViewBorrowInfo, bool)
	exprBVInfo = func(e *schema.Expr) (*byteViewBorrowInfo, bool) {
		if e == nil {
			return nil, false
		}
		switch e.Kind {
		case "byte_op":
			if e.Op == "reader_new" {
				return &byteViewBorrowInfo{owners: exprBufOwners(e.Receiver), isMut: false, span: e.Span}, true
			}
			if e.Op == "writer_new" {
				return &byteViewBorrowInfo{owners: exprBufOwners(e.Receiver), isMut: true, span: e.Span}, true
			}
		case "local", "env_var":
			if bv := bvVars[lex.varKeyOfExpr(e)]; bv != nil {
				return &byteViewBorrowInfo{name: bv.name, owners: copyStringBoolMap(bv.owners), isMut: bv.isMut, span: e.Span}, true
			}
		case "cast", "non_null":
			return exprBVInfo(e.Left)
		case "assign":
			return exprBVInfo(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprBVInfo(e.Args[len(e.Args)-1])
			}
		case "ternary":
			i1, ok1 := exprBVInfo(e.Then)
			i2, ok2 := exprBVInfo(e.Else)
			if ok1 || ok2 {
				out := &byteViewBorrowInfo{owners: map[string]bool{}, span: e.Span}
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
			i1, ok1 := exprBVInfo(e.Left)
			i2, ok2 := exprBVInfo(e.Right)
			if ok1 || ok2 {
				out := &byteViewBorrowInfo{owners: map[string]bool{}, span: e.Span}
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
		return nil, false
	}

	// Fixpoint propagation for buffer aliases and ByteReader/ByteWriter variables.
	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind != "var" {
				return
			}
			k := lex.varKeyOfStmt(st)
			if isByteBufferType(st.Type) || (st.Expr != nil && isByteBufferType(st.Expr.Type)) {
				o := exprBufOwners(st.Expr)
				if len(o) == 0 {
					o = map[string]bool{"var:" + k: true}
				}
				if bufOwners[k] == nil {
					bufOwners[k] = map[string]bool{}
				}
				if mergeOwnerSets(bufOwners[k], o) {
					changed = true
				}
			}
			if info, ok := exprBVInfo(st.Expr); ok {
				cur := bvVars[k]
				if cur == nil {
					bvVars[k] = &byteViewBorrowInfo{
						name:   st.Name,
						owners: copyStringBoolMap(info.owners),
						isMut:  info.isMut || st.Type == "ByteWriter",
						span:   st.Span,
					}
					changed = true
				} else {
					if mergeOwnerSets(cur.owners, info.owners) {
						changed = true
					}
					if info.isMut && !cur.isMut {
						cur.isMut = true
						changed = true
					}
				}
			} else if isMut, ok := types.IsDirectByteViewType(st.Type); ok && bvVars[k] == nil {
				bvVars[k] = &byteViewBorrowInfo{name: st.Name, owners: map[string]bool{}, isMut: isMut, span: st.Span}
				changed = true
			}
		}, func(e *schema.Expr) {
			if e.Kind != "assign" || e.Left == nil || (e.Left.Kind != "local" && (e.Left.Kind != "env_var" || e.Left.EnvDepth != 0)) {
				return
			}
			k := lex.varKeyOfExpr(e.Left)
			if isByteBufferType(e.Left.Type) || (e.Right != nil && isByteBufferType(e.Right.Type)) {
				o := exprBufOwners(e.Right)
				if len(o) > 0 {
					if bufOwners[k] == nil {
						bufOwners[k] = map[string]bool{}
					}
					if mergeOwnerSets(bufOwners[k], o) {
						changed = true
					}
				}
			}
			if info, ok := exprBVInfo(e.Right); ok {
				cur := bvVars[k]
				if cur == nil {
					bvVars[k] = &byteViewBorrowInfo{
						name:   e.Left.Name,
						owners: copyStringBoolMap(info.owners),
						isMut:  info.isMut || e.Left.Type == "ByteWriter",
						span:   e.Span,
					}
					changed = true
				} else {
					if mergeOwnerSets(cur.owners, info.owners) {
						changed = true
					}
					if info.isMut && !cur.isMut {
						cur.isMut = true
						changed = true
					}
				}
			}
		})
		if !changed {
			break
		}
	}

	// Backward liveness for ByteReader/ByteWriter variables.
	exprBVUses := func(e *schema.Expr) map[string]bool {
		uses := map[string]bool{}
		schema.WalkExpr(e, func(sub *schema.Expr) {
			if sub.Kind == "local" || (sub.Kind == "env_var" && sub.EnvDepth == 0) {
				k := lex.varKeyOfExpr(sub)
				if bvVars[k] != nil {
					uses[k] = true
				}
			}
		})
		return uses
	}

	liveAfterStmt := map[*schema.Stmt]map[string]bool{}
	liveAfterCond := map[*schema.Stmt]map[string]bool{}
	liveAfterUpdate := map[*schema.Stmt]map[string]bool{}
	var computeBlock func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool
	var computeStmt func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool

	computeBlock = func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		live := copyStringBoolMap(liveOut)
		for i := len(stmts) - 1; i >= 0; i-- {
			live = computeStmt(&stmts[i], live, flow)
		}
		return live
	}

	computeStmt = func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		if st == nil {
			return liveOut
		}
		liveAfterStmt[st] = copyStringBoolMap(liveOut)
		switch st.Kind {
		case "return":
			liveAfterStmt[st] = copyStringBoolMap(flow.returnOut)
			return unionStringBoolMaps(flow.returnOut, exprBVUses(st.Expr))
		case "throw":
			liveAfterStmt[st] = copyStringBoolMap(flow.throwOut)
			return unionStringBoolMaps(flow.throwOut, exprBVUses(st.Expr))
		case "break":
			target := flow.breakOut
			if st.Label != "" {
				if lb, ok := flow.labelBreakOut[st.Label]; ok {
					target = lb
				}
			}
			liveAfterStmt[st] = copyStringBoolMap(target)
			return copyStringBoolMap(target)
		case "continue":
			target := flow.continueOut
			if st.Label != "" {
				if lc, ok := flow.labelContinueOut[st.Label]; ok {
					target = lc
				}
			}
			liveAfterStmt[st] = copyStringBoolMap(target)
			return copyStringBoolMap(target)
		case "var":
			live := copyStringBoolMap(liveOut)
			delete(live, lex.varKeyOfStmt(st))
			return unionStringBoolMaps(live, exprBVUses(st.Expr))
		case "expr":
			if st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Op == "=" && st.Expr.Left != nil && (st.Expr.Left.Kind == "local" || (st.Expr.Left.Kind == "env_var" && st.Expr.Left.EnvDepth == 0)) {
				live := copyStringBoolMap(liveOut)
				delete(live, lex.varKeyOfExpr(st.Expr.Left))
				return unionStringBoolMaps(live, exprBVUses(st.Expr.Right))
			}
			return unionStringBoolMaps(liveOut, exprBVUses(st.Expr))
		case "block", "labeled", "scratch_scope":
			subFlow := flow
			if st.Label != "" {
				subFlow = cloneLivenessFlow(flow)
				subFlow.labelBreakOut[st.Label] = liveOut
			}
			return computeBlock(st.Body, liveOut, subFlow)
		case "if":
			thenIn := computeBlock(st.Then, liveOut, flow)
			elseIn := computeBlock(st.Else, liveOut, flow)
			afterCond := unionStringBoolMaps(thenIn, elseIn)
			liveAfterCond[st] = afterCond
			return unionStringBoolMaps(exprBVUses(st.Cond), afterCond)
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
				bodyIn := computeBlock(st.Body, headerLive, loopFlow)
				afterCond := unionStringBoolMaps(liveOut, bodyIn)
				liveAfterCond[st] = afterCond
				next := unionStringBoolMaps(afterCond, exprBVUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			return headerLive
		case "do_while":
			bodyEntry := map[string]bool{}
			for {
				condIn := unionStringBoolMaps(unionStringBoolMaps(liveOut, bodyEntry), exprBVUses(st.Cond))
				liveAfterCond[st] = unionStringBoolMaps(liveOut, bodyEntry)
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = condIn
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = condIn
				}
				next := computeBlock(st.Body, condIn, loopFlow)
				if stringBoolMapsEqual(next, bodyEntry) {
					bodyEntry = next
					break
				}
				bodyEntry = next
			}
			return bodyEntry
		case "for":
			headerLive := map[string]bool{}
			for {
				updIn := unionStringBoolMaps(headerLive, exprBVUses(st.Update))
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = updIn
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = updIn
				}
				bodyIn := computeBlock(st.Body, updIn, loopFlow)
				afterCond := unionStringBoolMaps(liveOut, bodyIn)
				liveAfterCond[st] = afterCond
				next := unionStringBoolMaps(afterCond, exprBVUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterUpdate[st] = copyStringBoolMap(headerLive)
			if st.Init != nil {
				return computeStmt(st.Init, headerLive, flow)
			}
			return headerLive
		case "for_of", "ecs_for_query":
			headerLive := copyStringBoolMap(liveOut)
			for {
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = headerLive
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = headerLive
				}
				bodyIn := computeBlock(st.Body, headerLive, loopFlow)
				next := unionStringBoolMaps(liveOut, bodyIn)
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			return unionStringBoolMaps(headerLive, exprBVUses(st.Expr))
		case "switch":
			swFlow := cloneLivenessFlow(flow)
			swFlow.breakOut = liveOut
			if st.Label != "" {
				swFlow.labelBreakOut[st.Label] = liveOut
			}
			nextCaseIn := copyStringBoolMap(liveOut)
			acc := map[string]bool{}
			for i := len(st.Cases) - 1; i >= 0; i-- {
				cIn := computeBlock(st.Cases[i].Body, nextCaseIn, swFlow)
				nextCaseIn = cIn
				acc = unionStringBoolMaps(acc, unionStringBoolMaps(cIn, exprBVUses(st.Cases[i].Test)))
			}
			return unionStringBoolMaps(acc, exprBVUses(st.Expr))
		case "try":
			finIn := computeBlock(st.Finally, liveOut, flow)
			catchFlow := cloneLivenessFlow(flow)
			if len(st.Finally) > 0 {
				catchFlow.returnOut = unionStringBoolMaps(flow.returnOut, finIn)
				catchFlow.throwOut = unionStringBoolMaps(flow.throwOut, finIn)
			}
			catchIn := computeBlock(st.CatchBody, finIn, catchFlow)
			tryFlow := cloneLivenessFlow(catchFlow)
			if st.HasCatch {
				tryFlow.throwOut = unionStringBoolMaps(tryFlow.throwOut, catchIn)
			}
			return computeBlock(st.Body, finIn, tryFlow)
		}
		return liveOut
	}
	computeBlock(hf.Body, map[string]bool{}, livenessFlowCtx{
		labelBreakOut:    map[string]map[string]bool{},
		labelContinueOut: map[string]map[string]bool{},
	})

	checkBVConflict := func(kind string, owners map[string]bool, live map[string]bool, initialized map[string]bool, temps []*byteViewBorrowInfo, selfKey string, sp schema.Span) {
		if len(owners) == 0 {
			return
		}
		checkOne := func(bv *byteViewBorrowInfo, varKey string) {
			if bv == nil || len(bv.owners) == 0 || (selfKey != "" && varKey == selfKey) {
				return
			}
			if !ownersOverlapSimple(bv.owners, owners) {
				return
			}
			label := bv.name
			if label == "" {
				if bv.isMut {
					label = "ByteWriter"
				} else {
					label = "ByteReader"
				}
			}
			switch kind {
			case "writer_new":
				emitConflict(fmt.Sprintf("cannot create exclusive mutable ByteWriter while overlapping ByteReader/ByteWriter '%s' is still live on the same buffer", label), sp)
			case "reader_new":
				if bv.isMut {
					emitConflict(fmt.Sprintf("cannot create ByteReader while exclusive mutable ByteWriter '%s' is still live on the same buffer", label), sp)
				}
			case "buf_write":
				emitConflict(fmt.Sprintf("cannot write to buffer while active ByteReader/ByteWriter '%s' borrows it", label), sp)
			case "buf_read":
				if bv.isMut {
					emitConflict(fmt.Sprintf("cannot read from buffer while exclusive mutable ByteWriter '%s' borrows it", label), sp)
				}
			}
		}
		for k := range live {
			if !initialized[k] {
				continue
			}
			checkOne(bvVars[k], k)
		}
		for _, tb := range temps {
			checkOne(tb, "")
		}
	}

	var checkExpr func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, temps []*byteViewBorrowInfo)
	checkExpr = func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, temps []*byteViewBorrowInfo) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "byte_op":
			if e.Op == "reader_new" || e.Op == "writer_new" {
				checkExpr(e.Receiver, liveAfter, initialized, temps)
				checkBVConflict(e.Op, exprBufOwners(e.Receiver), liveAfter, initialized, temps, "", e.Span)
				return
			}
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionStringBoolMaps(liveForRecv, exprBVUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, temps)
			recvUses := exprBVUses(e.Receiver)
			for i, a := range e.Args {
				rem := unionStringBoolMaps(liveAfter, recvUses)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionStringBoolMaps(rem, exprBVUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, temps)
			}
			return
		case "scratch_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionStringBoolMaps(liveForRecv, exprBVUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, temps)
			for _, a := range e.Args {
				checkExpr(a, liveAfter, initialized, temps)
			}
			if strings.HasPrefix(e.Op, "write_") && e.Receiver != nil && isByteBufferType(e.Receiver.Type) {
				checkBVConflict("buf_write", exprBufOwners(e.Receiver), liveAfter, initialized, temps, "", e.Span)
			}
			return
		case "elem_set":
			rhs := schema.AssignRHS(e)
			liveForRecv := unionStringBoolMaps(liveAfter, exprBVUses(rhs))
			for _, a := range e.Args {
				liveForRecv = unionStringBoolMaps(liveForRecv, exprBVUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, temps)
			for _, a := range e.Args {
				checkExpr(a, liveAfter, initialized, temps)
			}
			checkExpr(e.Right, liveAfter, initialized, temps)
			if e.Receiver != nil && isByteBufferType(e.Receiver.Type) {
				checkBVConflict("buf_write", exprBufOwners(e.Receiver), liveAfter, initialized, temps, "", e.Span)
			}
			return
		case "elem_get", "opt_elem":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionStringBoolMaps(liveForRecv, exprBVUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, temps)
			for _, a := range e.Args {
				checkExpr(a, liveAfter, initialized, temps)
			}
			if e.Receiver != nil && isByteBufferType(e.Receiver.Type) {
				checkBVConflict("buf_read", exprBufOwners(e.Receiver), liveAfter, initialized, temps, "", e.Span)
			}
			return
		case "assign":
			rhsLive := liveAfter
			lKey := ""
			if e.Left != nil && e.Op == "=" && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) {
				lKey = lex.varKeyOfExpr(e.Left)
				if bvVars[lKey] != nil {
					rhsLive = copyStringBoolMap(liveAfter)
					delete(rhsLive, lKey)
				}
			}
			checkExpr(e.Right, rhsLive, initialized, temps)
			if lKey != "" && bvVars[lKey] != nil {
				initialized[lKey] = true
			}
			return
		case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor":
			callTemps := append([]*byteViewBorrowInfo(nil), temps...)
			checkExpr(e.Receiver, liveAfter, initialized, callTemps)
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionStringBoolMaps(rem, exprBVUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, callTemps)
				if info, ok := exprBVInfo(a); ok {
					callTemps = append(callTemps, info)
				} else if a != nil && isByteBufferType(a.Type) {
					kind := "buf_read"
					if isMutByteBufferType(a.Type) {
						kind = "buf_write"
					}
					checkBVConflict(kind, exprBufOwners(a), rem, initialized, callTemps, "", a.Span)
				}
			}
			return
		}
		checkExpr(e.Left, liveAfter, initialized, temps)
		checkExpr(e.Right, liveAfter, initialized, temps)
		checkExpr(e.Cond, liveAfter, initialized, temps)
		checkExpr(e.Then, liveAfter, initialized, temps)
		checkExpr(e.Else, liveAfter, initialized, temps)
		checkExpr(e.Receiver, liveAfter, initialized, temps)
		for _, a := range e.Args {
			checkExpr(a, liveAfter, initialized, temps)
		}
		for _, p := range e.Props {
			checkExpr(p.Value, liveAfter, initialized, temps)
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
		la := liveAfterStmt[st]
		lac := liveAfterCond[st]
		switch st.Kind {
		case "var":
			checkExpr(st.Expr, la, initialized, nil)
			k := lex.varKeyOfStmt(st)
			if bvVars[k] != nil {
				initialized[k] = true
			}
		case "expr", "return", "throw":
			checkExpr(st.Expr, la, initialized, nil)
		case "block", "labeled", "scratch_scope":
			checkStmts(st.Body, initialized)
		case "if":
			checkExpr(st.Cond, lac, initialized, nil)
			tInit := copyStringBoolMap(initialized)
			eInit := copyStringBoolMap(initialized)
			checkStmts(st.Then, tInit)
			checkStmts(st.Else, eInit)
			for k := range tInit {
				initialized[k] = true
			}
			for k := range eInit {
				initialized[k] = true
			}
		case "while":
			checkExpr(st.Cond, lac, initialized, nil)
			bInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bInit)
			for k := range bInit {
				initialized[k] = true
			}
		case "do_while":
			bInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bInit)
			for k := range bInit {
				initialized[k] = true
			}
			checkExpr(st.Cond, lac, initialized, nil)
		case "for":
			if st.Init != nil {
				checkStmt(st.Init, initialized)
			}
			checkExpr(st.Cond, lac, initialized, nil)
			bInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bInit)
			for k := range bInit {
				initialized[k] = true
			}
			lau := liveAfterUpdate[st]
			if lau == nil {
				lau = la
			}
			checkExpr(st.Update, lau, initialized, nil)
		case "for_of", "ecs_for_query":
			checkExpr(st.Expr, la, initialized, nil)
			bInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bInit)
			for k := range bInit {
				initialized[k] = true
			}
		case "switch":
			checkExpr(st.Expr, la, initialized, nil)
			for ci := range st.Cases {
				checkExpr(st.Cases[ci].Test, la, initialized, nil)
				cInit := copyStringBoolMap(initialized)
				checkStmts(st.Cases[ci].Body, cInit)
				for k := range cInit {
					initialized[k] = true
				}
			}
		case "try":
			tInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, tInit)
			for k := range tInit {
				initialized[k] = true
			}
			if st.HasCatch {
				cInit := copyStringBoolMap(initialized)
				checkStmts(st.CatchBody, cInit)
				for k := range cInit {
					initialized[k] = true
				}
			}
			checkStmts(st.Finally, initialized)
		}
	}

	initSet := map[string]bool{}
	for _, p := range hf.Params {
		if bvVars[p.Name] != nil {
			initSet[p.Name] = true
		}
	}
	for _, cv := range hf.Captures {
		if bvVars[cv.Name] != nil {
			initSet[cv.Name] = true
		}
	}
	checkStmts(hf.Body, initSet)
}

func unionStringBoolMaps(a, b map[string]bool) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func stringBoolMapsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func isByteBufferType(ty string) bool {
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if el, _, ok := types.IsDirectSpanType(arm); ok && el == "u8" && !prelude.IsByteViewType(arm) {
			return true
		}
		if el, _, ok := types.IsDirectScratchSpanType(arm); ok && el == "u8" {
			return true
		}
	}
	return false
}

func isMutByteBufferType(ty string) bool {
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if el, isMut, ok := types.IsDirectSpanType(arm); ok && isMut && el == "u8" && !prelude.IsByteViewType(arm) {
			return true
		}
		if el, isMut, ok := types.IsDirectScratchSpanType(arm); ok && isMut && el == "u8" {
			return true
		}
	}
	return false
}

func ownersOverlapSimple(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}
