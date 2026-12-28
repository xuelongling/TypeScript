// SPDX-License-Identifier: Apache-2.0
// ScratchArena / ScratchSpan<T> element-type & lexical non-escape enforcement, plus ByteReader/ByteWriter active-borrow conflict tracking.
package borrow

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// checkScratchAndByteViewSafety enforces:
//  1. `r01-scratch-managed-elem`: ScratchSpan<T> / ReadScratchSpan<T> element type T must be a fixed-width scalar.
//  2. `r03-scratch-escape`: ScratchArena, ScratchSpan<T>, ReadScratchSpan<T>, and scratch-backed ByteReader/ByteWriter
//     cannot escape their enclosing `withScratch` scope or function via return, outer assignment, field/array/container store,
//     type erasure, global store, throw, storing/extern call, or escaping closure capture.
//  3. `r01-span-borrow-conflict`: active borrow conflict tracking for ByteReader/ByteWriter over
//     ReadSpan<u8>, Span<u8>, ScratchSpan<u8>, and ReadScratchSpan<u8>.
func (c *Checker) checkScratchAndByteViewSafety(
	summaries map[string]*fnBorrowSummary,
	transitiveCaptures map[string][]schema.Capture,
) {
	emitted := map[string]bool{}
	emitOnce := func(code, ruleID, msg string, sp schema.Span) {
		key := fmt.Sprintf("%s|%s|%d|%d|%s", code, sp.File, sp.Start, sp.End, msg)
		if emitted[key] {
			return
		}
		emitted[key] = true
		c.host.AppendDiag(schema.Diagnostic{
			Code:     code,
			RuleID:   ruleID,
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}
	emitManagedElem := func(elem string, sp schema.Span) {
		emitOnce(
			"r01-scratch-managed-elem",
			"r01-scratch",
			fmt.Sprintf("scratch span element type '%s' must be a fixed-width scalar (i8..u64, isize, usize, f16, f32, f64, bool)", elem),
			sp,
		)
	}
	emitScratchEscape := func(msg string, sp schema.Span) {
		emitOnce("r03-scratch-escape", "r03-scratch", msg, sp)
	}
	emitConflict := func(msg string, sp schema.Span) {
		emitOnce("r01-span-borrow-conflict", "r01-spans", msg, sp)
	}

	// Pass A: validate every ScratchSpan<T> / ReadScratchSpan<T> element type is a fixed-width scalar.
	var checkTypeManagedElem func(ty string, sp schema.Span, visiting map[string]bool)
	checkTypeManagedElem = func(ty string, sp schema.Span, visiting map[string]bool) {
		if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" || ty == "string" || prelude.ScalarTypes[ty] {
			return
		}
		if visiting[ty] {
			return
		}
		visiting[ty] = true
		defer delete(visiting, ty)
		if parts := types.SplitUnionTopLevel(ty); len(parts) > 1 {
			for _, p := range parts {
				checkTypeManagedElem(p, sp, visiting)
			}
			return
		}
		if strings.HasPrefix(ty, "ro:") {
			checkTypeManagedElem(strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:"), sp, visiting)
			return
		}
		if elem, _, ok := types.IsDirectScratchSpanType(ty); ok {
			if elem == "" || !prelude.ScalarTypes[elem] {
				emitManagedElem(elem, sp)
			}
			return
		}
		if pTypes, rType, ok := types.ParseFnSigType(ty); ok {
			for _, pt := range pTypes {
				checkTypeManagedElem(pt, sp, visiting)
			}
			checkTypeManagedElem(rType, sp, visiting)
			return
		}
		if elems := types.ParseTupleTypes(ty); len(elems) > 0 {
			for _, el := range elems {
				checkTypeManagedElem(el, sp, visiting)
			}
			return
		}
		for _, w := range types.SingleArgContainers {
			if el, ok := types.ParseGenericArg(ty, w); ok {
				checkTypeManagedElem(el, sp, visiting)
				return
			}
		}
		for _, w := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(ty, w); ok {
				checkTypeManagedElem(k, sp, visiting)
				checkTypeManagedElem(v, sp, visiting)
				return
			}
		}
	}

	scratchTypeMemo := map[string]bool{}
	hasScratchType := func(ty string) bool {
		return c.containsScratchType(ty, map[string]bool{}, scratchTypeMemo)
	}

	// Pass B.1: Type-level, global, and signature scratch checks.
	for _, g := range c.host.Globals() {
		if g == nil || prelude.IsPath(g.ModulePath) {
			continue
		}
		checkTypeManagedElem(g.Type, g.Span, map[string]bool{})
		if hasScratchType(g.Type) {
			emitScratchEscape(fmt.Sprintf("global '%s' cannot have non-escaping scratch type '%s'", g.Name, g.Type), g.Span)
		}
	}

	for _, td := range c.host.Types() {
		if td == nil || prelude.IsPath(td.ModulePath) {
			continue
		}
		for _, f := range td.Fields {
			checkTypeManagedElem(f.Type, f.Span, map[string]bool{})
			if hasScratchType(f.Type) {
				emitScratchEscape(fmt.Sprintf("field '%s.%s' cannot store non-escaping scratch type '%s'", td.Name, f.Name, f.Type), f.Span)
			}
		}
		for _, sf := range td.StaticFields {
			checkTypeManagedElem(sf.Type, sf.Span, map[string]bool{})
			if hasScratchType(sf.Type) {
				emitScratchEscape(fmt.Sprintf("static field '%s.%s' cannot store non-escaping scratch type '%s'", td.Name, sf.Name, sf.Type), sf.Span)
			}
		}
		for _, m := range td.Methods {
			mp, mr := c.host.ResolveMethodSlotSig(m)
			checkTypeManagedElem(mr, td.Span, map[string]bool{})
			if hasScratchType(mr) {
				emitScratchEscape(fmt.Sprintf("method '%s.%s' cannot return non-escaping scratch type '%s'", td.Name, m.Name, mr), td.Span)
			}
			for _, pt := range mp {
				checkTypeManagedElem(pt, td.Span, map[string]bool{})
				if c.isScratchInHeapContainer(pt, scratchTypeMemo) {
					emitScratchEscape(fmt.Sprintf("method '%s.%s' cannot embed scratch type inside parameter container '%s'", td.Name, m.Name, pt), td.Span)
				}
			}
		}
	}

	// Check callable types containing scratch returns inside params/locals.
	var checkFnSigScratchEscape func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool)
	checkFnSigScratchEscape = func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool) {
		if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" || ty == "string" || prelude.ScalarTypes[ty] {
			return
		}
		if visiting[ty] {
			return
		}
		visiting[ty] = true
		defer delete(visiting, ty)
		if parts := types.SplitUnionTopLevel(ty); len(parts) > 1 {
			for _, p := range parts {
				checkFnSigScratchEscape(p, ctxDesc, sp, visiting)
			}
			return
		}
		if pTypes, rType, ok := types.ParseFnSigType(ty); ok {
			if hasScratchType(rType) {
				emitScratchEscape(fmt.Sprintf("callable type '%s' in %s cannot return non-escaping scratch type '%s'", ty, ctxDesc, rType), sp)
			}
			for _, pt := range pTypes {
				if c.isScratchInHeapContainer(pt, scratchTypeMemo) {
					emitScratchEscape(fmt.Sprintf("callable type '%s' in %s cannot embed scratch type inside parameter container '%s'", ty, ctxDesc, pt), sp)
				}
				checkFnSigScratchEscape(pt, ctxDesc, sp, visiting)
			}
			checkFnSigScratchEscape(rType, ctxDesc, sp, visiting)
			return
		}
		for _, w := range types.SingleArgContainers {
			if el, ok := types.ParseGenericArg(ty, w); ok {
				checkFnSigScratchEscape(el, ctxDesc, sp, visiting)
				return
			}
		}
		for _, w := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(ty, w); ok {
				checkFnSigScratchEscape(k, ctxDesc, sp, visiting)
				checkFnSigScratchEscape(v, ctxDesc, sp, visiting)
				return
			}
		}
	}

	// Check ambient `declare function` declarations in c.ambientFuncDecls (whether called or uncalled)
	// so scratch-returning host imports and managed scratch span elements are always rejected.
	type ambScratchEntry struct {
		key  string
		decl *ast.Node
	}
	var ambEntries []ambScratchEntry
	for _, ambDecl := range c.ambientFuncDecls {
		if ambDecl == nil {
			continue
		}
		asf := ast.GetSourceFileOfNode(ambDecl)
		if asf == nil || prelude.IsPath(asf.FileName()) {
			continue
		}
		ambEntries = append(ambEntries, ambScratchEntry{
			key:  fmt.Sprintf("%s:%d", asf.FileName(), ambDecl.Pos()),
			decl: ambDecl,
		})
	}
	sort.Slice(ambEntries, func(i, j int) bool { return ambEntries[i].key < ambEntries[j].key })
	for _, ent := range ambEntries {
		sigT, ambName, _ := c.host.AmbientFuncSignature(ent.decl)
		asf := ast.GetSourceFileOfNode(ent.decl)
		ambSp := schema.NodeSpan(asf, ent.decl)
		if pTypes, rType, ok := types.ParseFnSigType(sigT); ok {
			checkTypeManagedElem(rType, ambSp, map[string]bool{})
			if hasScratchType(rType) {
				emitScratchEscape(fmt.Sprintf("ambient function '%s' cannot return non-escaping scratch type '%s'", ambName, rType), ambSp)
			}
			checkFnSigScratchEscape(rType, fmt.Sprintf("return type of ambient function '%s'", ambName), ambSp, map[string]bool{})
			for _, pt := range pTypes {
				checkTypeManagedElem(pt, ambSp, map[string]bool{})
				if c.isScratchInHeapContainer(pt, scratchTypeMemo) {
					emitScratchEscape(fmt.Sprintf("ambient function '%s' cannot embed scratch type inside parameter container '%s'", ambName, pt), ambSp)
				}
				checkFnSigScratchEscape(pt, fmt.Sprintf("parameter of ambient function '%s'", ambName), ambSp, map[string]bool{})
			}
		}
	}

	for _, hf := range c.host.Functions() {
		if hf == nil || prelude.IsPath(hf.ModulePath) {
			continue
		}
		checkTypeManagedElem(hf.ReturnType, hf.Span, map[string]bool{})
		if hasScratchType(hf.ReturnType) {
			emitScratchEscape(fmt.Sprintf("function '%s' cannot return non-escaping scratch type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkFnSigScratchEscape(hf.ReturnType, fmt.Sprintf("return type of '%s'", hf.Name), hf.Span, map[string]bool{})
		for _, p := range hf.Params {
			checkTypeManagedElem(p.Type, hf.Span, map[string]bool{})
			if c.isScratchInHeapContainer(p.Type, scratchTypeMemo) {
				emitScratchEscape(fmt.Sprintf("parameter '%s' of '%s' cannot embed scratch type inside container '%s'", p.Name, hf.Name, p.Type), hf.Span)
			}
			checkFnSigScratchEscape(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), hf.Span, map[string]bool{})
		}
		for _, cv := range hf.Captures {
			checkTypeManagedElem(cv.Type, hf.Span, map[string]bool{})
		}

		// Scan every statement/expression inside hf for r01-scratch-managed-elem and check if scratch or byte_op is used.
		hasScratchOps := hasScratchType(hf.ReturnType)
		hasByteOps := false
		for _, p := range hf.Params {
			if hasScratchType(p.Type) {
				hasScratchOps = true
			}
			if types.ByteViewTypeHasAny(p.Type) {
				hasByteOps = true
			}
		}
		for _, cv := range hf.Captures {
			if hasScratchType(cv.Type) {
				hasScratchOps = true
			}
			if types.ByteViewTypeHasAny(cv.Type) {
				hasByteOps = true
			}
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "scratch_scope" {
				hasScratchOps = true
			}
			if st.Kind == "var" {
				checkTypeManagedElem(st.Type, st.Span, map[string]bool{})
				if hasScratchType(st.Type) {
					hasScratchOps = true
				}
				if types.ByteViewTypeHasAny(st.Type) {
					hasByteOps = true
				}
				if c.isScratchInHeapContainer(st.Type, scratchTypeMemo) {
					emitScratchEscape(fmt.Sprintf("local '%s' cannot store scratch type inside composite/container '%s'", st.Name, st.Type), st.Span)
				}
				checkFnSigScratchEscape(st.Type, fmt.Sprintf("local '%s' in '%s'", st.Name, hf.Name), st.Span, map[string]bool{})
			}
		}, func(e *schema.Expr) {
			if e.Type != "" {
				checkTypeManagedElem(e.Type, e.Span, map[string]bool{})
				if hasScratchType(e.Type) {
					hasScratchOps = true
				}
				if types.ByteViewTypeHasAny(e.Type) {
					hasByteOps = true
				}
			}
			if e.Kind == "scratch_op" {
				hasScratchOps = true
			}
			if e.Kind == "byte_op" {
				hasByteOps = true
			}
		})

		if !hasScratchOps && !hasByteOps {
			continue
		}

		lex := resolveHirLexicalKeys(hf, transitiveCaptures)

		if hasScratchOps {
			c.checkFunctionScratchEscapes(hf, lex, summaries, transitiveCaptures, scratchTypeMemo, emitScratchEscape)
		}
		if hasByteOps {
			c.checkFunctionByteViewConflicts(hf, lex, emitConflict)
		}
	}
}

func (c *Checker) containsScratchType(ty string, active map[string]bool, memo map[string]bool) bool {
	if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" || ty == "string" || prelude.ScalarTypes[ty] {
		return false
	}
	if cached, ok := memo[ty]; ok {
		return cached
	}
	if active[ty] {
		return false
	}
	active[ty] = true
	res := false
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if arm == "" || arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "unknown" || arm == "string" || prelude.ScalarTypes[arm] {
			continue
		}
		if types.IsScratchType(arm) {
			res = true
			break
		}
		if _, retT, isFn := types.ParseFnSigType(arm); isFn {
			if c.containsScratchType(retT, active, memo) {
				res = true
				break
			}
			continue
		}
		matchedContainer := false
		for _, wrap := range types.SingleArgContainers {
			if wrap == "ReadScratchSpan" || wrap == "ScratchSpan" {
				continue
			}
			if el, ok := types.ParseGenericArg(arm, wrap); ok {
				matchedContainer = true
				if c.containsScratchType(el, active, memo) {
					res = true
				}
				break
			}
		}
		if res {
			break
		}
		if matchedContainer {
			continue
		}
		for _, twoWrap := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(arm, twoWrap); ok {
				matchedContainer = true
				if c.containsScratchType(k, active, memo) || c.containsScratchType(v, active, memo) {
					res = true
				}
				break
			}
		}
		if res {
			break
		}
		if matchedContainer {
			continue
		}
		if elems := types.ParseTupleTypes(arm); len(elems) > 0 {
			for _, el := range elems {
				if c.containsScratchType(el, active, memo) {
					res = true
					break
				}
			}
			if res {
				break
			}
			continue
		}
		if td := c.typeByID[arm]; td != nil {
			if cachedArm, ok := memo[arm]; ok {
				if cachedArm {
					res = true
					break
				}
				continue
			}
			if active[arm] && arm != ty {
				continue
			}
			active[arm] = true
			c.host.EnsureTypePopulated(td)
			armRes := false
			for _, f := range td.Fields {
				if c.containsScratchType(f.Type, active, memo) {
					armRes = true
					break
				}
			}
			if !armRes {
				if ov := c.structLitOpenVal[td.ID]; ov != "" && c.containsScratchType(ov, active, memo) {
					armRes = true
				}
			}
			delete(active, arm)
			memo[arm] = armRes
			if armRes {
				res = true
				break
			}
		}
	}
	delete(active, ty)
	memo[ty] = res
	return res
}

func (c *Checker) isScratchInHeapContainer(ty string, memo map[string]bool) bool {
	if ty == "" {
		return false
	}
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if types.IsScratchType(arm) {
			continue
		}
		if c.containsScratchType(arm, map[string]bool{}, memo) {
			return true
		}
	}
	return false
}

type scratchTaint struct {
	isScratch   bool
	originDepth int // 0 = function parameter/capture; >= 1 = depth of enclosing scratch_scope
}

func mergeScratchTaint(a, b scratchTaint) scratchTaint {
	if !a.isScratch {
		return b
	}
	if !b.isScratch {
		return a
	}
	d := a.originDepth
	if b.originDepth > d {
		d = b.originDepth
	}
	return scratchTaint{isScratch: true, originDepth: d}
}

func (c *Checker) checkFunctionScratchEscapes(
	hf *schema.Function,
	lex *hirLexicalMap,
	summaries map[string]*fnBorrowSummary,
	transitiveCaptures map[string][]schema.Capture,
	scratchTypeMemo map[string]bool,
	emitEscape func(msg string, sp schema.Span),
) {
	hasScratchType := func(ty string) bool {
		return c.containsScratchType(ty, map[string]bool{}, scratchTypeMemo)
	}

	// Collect synchronous (non-escaping) closures matching escape_check.go rules.
	syncClosures := map[*schema.Expr]bool{}
	schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
		if e == nil {
			return
		}
		markSync := func(cl *schema.Expr) {
			if cl != nil && cl.Kind == "closure" {
				syncClosures[cl] = true
			}
		}
		switch e.Kind {
		case "arr_op":
			if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 {
				markSync(e.Args[0])
			}
		case "map_op", "set_op":
			if e.Op == "forEach" && len(e.Args) > 0 {
				markSync(e.Args[0])
			}
		case "call_indirect", "opt_call":
			markSync(e.Receiver)
		case "call":
			if sum := summaries[e.Target]; sum != nil && !strings.HasPrefix(e.Target, "extern:") {
				for i, a := range e.Args {
					if a != nil && a.Kind == "closure" && !sum.storesParam[i] {
						markSync(a)
					}
				}
			}
		case "method_call", "super_method", "new", "super_ctor":
			targets, hasUnk := c.resolveCallTargets(e)
			if !hasUnk && len(targets) > 0 {
				for i, a := range e.Args {
					if a == nil || a.Kind != "closure" {
						continue
					}
					stores := false
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, 1)
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[i+pOff] {
							stores = true
							break
						}
					}
					if !stores {
						markSync(a)
					}
				}
			}
		}
	})

	// 1. Record declaration depth for every parameter, capture, scratch_scope arena, and local var.
	declDepth := map[string]int{}
	varTaint := map[string]scratchTaint{}
	for _, p := range hf.Params {
		declDepth[p.Name] = 0
		if hasScratchType(p.Type) {
			varTaint[p.Name] = scratchTaint{isScratch: true, originDepth: 0}
		}
	}
	for _, cv := range hf.Captures {
		declDepth[cv.Name] = 0
		if hasScratchType(cv.Type) {
			varTaint[cv.Name] = scratchTaint{isScratch: true, originDepth: 0}
		}
	}

	var walkDeclStmt func(st *schema.Stmt, depth int)
	var walkDeclDepth func(stmts []schema.Stmt, depth int)
	walkDeclDepth = func(stmts []schema.Stmt, depth int) {
		for i := range stmts {
			walkDeclStmt(&stmts[i], depth)
		}
	}
	walkDeclStmt = func(st *schema.Stmt, depth int) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "var":
			k := lex.varKeyOfStmt(st)
			declDepth[k] = depth
			if hasScratchType(st.Type) {
				varTaint[k] = mergeScratchTaint(varTaint[k], scratchTaint{isScratch: true, originDepth: depth})
			}
		case "scratch_scope":
			nextDepth := depth + 1
			if st.Name != "" {
				k := lex.varKeyOfStmt(st)
				if k == "" {
					k = st.Name
				}
				declDepth[k] = nextDepth
				varTaint[k] = scratchTaint{isScratch: true, originDepth: nextDepth}
			}
			walkDeclDepth(st.Body, nextDepth)
		case "block", "labeled":
			walkDeclDepth(st.Body, depth)
		case "if":
			walkDeclDepth(st.Then, depth)
			walkDeclDepth(st.Else, depth)
		case "while", "do_while", "for_of", "ecs_for_query":
			walkDeclDepth(st.Body, depth)
		case "for":
			if st.Init != nil {
				walkDeclStmt(st.Init, depth)
			}
			walkDeclDepth(st.Body, depth)
		case "switch":
			for ci := range st.Cases {
				walkDeclDepth(st.Cases[ci].Body, depth)
			}
		case "try":
			walkDeclDepth(st.Body, depth)
			walkDeclDepth(st.CatchBody, depth)
			walkDeclDepth(st.Finally, depth)
		}
	}
	walkDeclDepth(hf.Body, 0)

	// 2. Fixpoint scratch-taint propagation across vars and expressions.
	var exprTaint func(e *schema.Expr, depth int, exprArenas map[string]int) scratchTaint
	exprTaint = func(e *schema.Expr, depth int, exprArenas map[string]int) scratchTaint {
		if e == nil {
			return scratchTaint{}
		}
		switch e.Kind {
		case "scratch_op":
			switch e.Op {
			case "alloc_span", "alloc_read_span", "scope_mark", "format":
				// LIFO rewind at depth d invalidates ALL allocations performed while inside depth d,
				// even when invoked through an outer arena reference.
				return scratchTaint{isScratch: true, originDepth: depth}
			case "with_scratch_expr":
				subArenas := copyStringIntMap(exprArenas)
				if e.Name != "" {
					subArenas[e.Name] = depth + 1
				}
				bodyT := exprTaint(e.Left, depth+1, subArenas)
				if bodyT.isScratch || hasScratchType(e.Type) {
					return scratchTaint{isScratch: true, originDepth: depth + 1}
				}
				return scratchTaint{}
			case "with_scratch_call":
				if hasScratchType(e.Type) || types.ByteViewTypeHasAny(e.Type) {
					return scratchTaint{isScratch: true, originDepth: depth + 1}
				}
				return scratchTaint{}
			}
		case "byte_op":
			if e.Op == "reader_new" || e.Op == "writer_new" {
				return exprTaint(e.Receiver, depth, exprArenas)
			}
			return scratchTaint{}
		case "local":
			if ad, ok := exprArenas[e.Name]; ok {
				return scratchTaint{isScratch: true, originDepth: ad}
			}
			k := lex.varKeyOfExpr(e)
			t := varTaint[k]
			if hasScratchType(e.Type) && !t.isScratch {
				t = scratchTaint{isScratch: true, originDepth: declDepth[k]}
			}
			return t
		case "env_var":
			if e.EnvDepth == 0 {
				if ad, ok := exprArenas[e.Name]; ok {
					return scratchTaint{isScratch: true, originDepth: ad}
				}
				k := lex.varKeyOfExpr(e)
				t := varTaint[k]
				if hasScratchType(e.Type) && !t.isScratch {
					t = scratchTaint{isScratch: true, originDepth: declDepth[k]}
				}
				return t
			}
			if hasScratchType(e.Type) {
				return scratchTaint{isScratch: true, originDepth: 0}
			}
			return scratchTaint{}
		case "cast", "non_null":
			return exprTaint(e.Left, depth, exprArenas)
		case "assign":
			return exprTaint(e.Right, depth, exprArenas)
		case "seq":
			if len(e.Args) > 0 {
				return exprTaint(e.Args[len(e.Args)-1], depth, exprArenas)
			}
			return scratchTaint{}
		case "ternary":
			return mergeScratchTaint(exprTaint(e.Then, depth, exprArenas), exprTaint(e.Else, depth, exprArenas))
		case "nullish":
			return mergeScratchTaint(exprTaint(e.Left, depth, exprArenas), exprTaint(e.Right, depth, exprArenas))
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return mergeScratchTaint(exprTaint(e.Left, depth, exprArenas), exprTaint(e.Right, depth, exprArenas))
			}
			return scratchTaint{}
		case "closure":
			clScope := lex.closureScopeKeys[e.Target]
			var capT scratchTaint
			for _, capVar := range transitiveCaptures[e.Target] {
				k := capVar.Name
				if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
					k = mapped
				}
				if ad, ok := exprArenas[capVar.Name]; ok {
					capT = mergeScratchTaint(capT, scratchTaint{isScratch: true, originDepth: ad})
				}
				if vt := varTaint[k]; vt.isScratch {
					capT = mergeScratchTaint(capT, vt)
				} else if hasScratchType(capVar.Type) {
					capT = mergeScratchTaint(capT, scratchTaint{isScratch: true, originDepth: declDepth[k]})
				}
			}
			return capT
		case "array_lit", "tuple_lit":
			var t scratchTaint
			for _, a := range e.Args {
				t = mergeScratchTaint(t, exprTaint(a, depth, exprArenas))
			}
			return t
		case "object_lit":
			var t scratchTaint
			for _, p := range e.Props {
				t = mergeScratchTaint(t, exprTaint(p.Value, depth, exprArenas))
			}
			return t
		default:
			if hasScratchType(e.Type) {
				return scratchTaint{isScratch: true, originDepth: depth}
			}
			return scratchTaint{}
		}
		return scratchTaint{}
	}

	for {
		changed := false
		var propStmts func(stmts []schema.Stmt, depth int)
		var propExpr func(e *schema.Expr, depth int, exprArenas map[string]int)
		propExpr = func(e *schema.Expr, depth int, exprArenas map[string]int) {
			if e == nil {
				return
			}
			if e.Kind == "scratch_op" && e.Op == "with_scratch_expr" {
				subArenas := copyStringIntMap(exprArenas)
				if e.Name != "" {
					subArenas[e.Name] = depth + 1
				}
				propExpr(e.Left, depth+1, subArenas)
				return
			}
			if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) {
				rt := exprTaint(e.Right, depth, exprArenas)
				if rt.isScratch {
					k := lex.varKeyOfExpr(e.Left)
					next := mergeScratchTaint(varTaint[k], rt)
					if next != varTaint[k] {
						varTaint[k] = next
						changed = true
					}
				}
			}
			propExpr(e.Left, depth, exprArenas)
			propExpr(e.Right, depth, exprArenas)
			propExpr(e.Cond, depth, exprArenas)
			propExpr(e.Then, depth, exprArenas)
			propExpr(e.Else, depth, exprArenas)
			propExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				propExpr(a, depth, exprArenas)
			}
			for _, p := range e.Props {
				propExpr(p.Value, depth, exprArenas)
			}
		}
		var propStmt func(st *schema.Stmt, depth int)
		propStmts = func(stmts []schema.Stmt, depth int) {
			for i := range stmts {
				propStmt(&stmts[i], depth)
			}
		}
		propStmt = func(st *schema.Stmt, depth int) {
			if st == nil {
				return
			}
			switch st.Kind {
			case "var":
				propExpr(st.Expr, depth, nil)
				rt := exprTaint(st.Expr, depth, nil)
				if rt.isScratch {
					k := lex.varKeyOfStmt(st)
					next := mergeScratchTaint(varTaint[k], rt)
					if next != varTaint[k] {
						varTaint[k] = next
						changed = true
					}
				}
			case "scratch_scope":
				propStmts(st.Body, depth+1)
			case "block", "labeled":
				propStmts(st.Body, depth)
			case "if":
				propExpr(st.Cond, depth, nil)
				propStmts(st.Then, depth)
				propStmts(st.Else, depth)
			case "while", "do_while":
				propExpr(st.Cond, depth, nil)
				propStmts(st.Body, depth)
			case "for":
				if st.Init != nil {
					propStmt(st.Init, depth)
				}
				propExpr(st.Cond, depth, nil)
				propExpr(st.Update, depth, nil)
				propStmts(st.Body, depth)
			case "for_of", "ecs_for_query":
				propExpr(st.Expr, depth, nil)
				propStmts(st.Body, depth)
			case "switch":
				propExpr(st.Expr, depth, nil)
				for ci := range st.Cases {
					propExpr(st.Cases[ci].Test, depth, nil)
					propStmts(st.Cases[ci].Body, depth)
				}
			case "try":
				propStmts(st.Body, depth)
				propStmts(st.CatchBody, depth)
				propStmts(st.Finally, depth)
			default:
				propExpr(st.Expr, depth, nil)
			}
		}
		propStmts(hf.Body, 0)
		if !changed {
			break
		}
	}

	// 3. Enforce all scratch non-escape sinks at every statement and expression.
	var checkExpr func(e *schema.Expr, depth int, exprArenas map[string]int)
	checkExpr = func(e *schema.Expr, depth int, exprArenas map[string]int) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "scratch_op":
			switch e.Op {
			case "with_scratch_expr":
				subArenas := copyStringIntMap(exprArenas)
				if e.Name != "" {
					subArenas[e.Name] = depth + 1
				}
				checkExpr(e.Left, depth+1, subArenas)
				rt := exprTaint(e.Left, depth+1, subArenas)
				if rt.isScratch && rt.originDepth >= depth+1 {
					emitEscape("scratch arena or ScratchSpan cannot escape 'withScratch' via return value", e.Span)
				} else if hasScratchType(e.Type) {
					emitEscape(fmt.Sprintf("scratch type '%s' cannot escape 'withScratch' via return value", e.Type), e.Span)
				}
				return
			case "with_scratch_call":
				checkExpr(e.Receiver, depth, exprArenas)
				if hasScratchType(e.Type) || types.ByteViewTypeHasAny(e.Type) {
					emitEscape(fmt.Sprintf("scratch value or scratch-backed view '%s' cannot escape 'withScratch' via return value", e.Type), e.Span)
				}
				return
			}
		case "assign":
			checkExpr(e.Left, depth, exprArenas)
			checkExpr(e.Right, depth, exprArenas)
			rt := exprTaint(e.Right, depth, exprArenas)
			if rt.isScratch && e.Left != nil {
				switch e.Left.Kind {
				case "global":
					emitEscape(fmt.Sprintf("cannot store scratch value into global '%s'", e.Left.Target), e.Span)
				case "env_var":
					if e.Left.EnvDepth > 0 {
						emitEscape(fmt.Sprintf("cannot assign scratch value to outer variable '%s'", e.Left.Name), e.Span)
					} else {
						lk := lex.varKeyOfExpr(e.Left)
						if d, ok := declDepth[lk]; ok && rt.originDepth > d {
							if strings.HasPrefix(e.Left.Name, "__scratch_res_") {
								emitEscape("scratch arena, ScratchSpan, or scratch-backed view cannot escape 'withScratch' via return value", e.Span)
							} else {
								emitEscape(fmt.Sprintf("cannot assign scratch value from inner 'withScratch' scope to outer variable '%s'", e.Left.Name), e.Span)
							}
						}
					}
				case "local":
					lk := lex.varKeyOfExpr(e.Left)
					if d, ok := declDepth[lk]; ok && rt.originDepth > d {
						if strings.HasPrefix(e.Left.Name, "__scratch_res_") {
							emitEscape("scratch arena, ScratchSpan, or scratch-backed view cannot escape 'withScratch' via return value", e.Span)
						} else {
							emitEscape(fmt.Sprintf("cannot assign scratch value from inner 'withScratch' scope to outer variable '%s'", e.Left.Name), e.Span)
						}
					}
				}
			}
			return
		case "prop_set", "elem_set":
			checkExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			checkExpr(e.Right, depth, exprArenas)
			if rhs := schema.AssignRHS(e); exprTaint(rhs, depth, exprArenas).isScratch {
				emitEscape("cannot store scratch arena or ScratchSpan into object field or container element", e.Span)
			}
			return
		case "cast":
			checkExpr(e.Left, depth, exprArenas)
			if exprTaint(e.Left, depth, exprArenas).isScratch && !hasScratchType(e.Type) && !types.ByteViewTypeHasAny(e.Type) {
				emitEscape(fmt.Sprintf("cannot cast scratch value to non-scratch type '%s'", e.Type), e.Span)
			}
			return
		case "arr_op":
			checkExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" || e.Op == "concat" {
				for _, a := range e.Args {
					if exprTaint(a, depth, exprArenas).isScratch {
						emitEscape(fmt.Sprintf("cannot store scratch value into array via '%s'", e.Op), e.Span)
					}
				}
			}
			return
		case "map_op":
			checkExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			if e.Op == "set" {
				for _, a := range e.Args {
					if exprTaint(a, depth, exprArenas).isScratch {
						emitEscape("cannot store scratch value into Map", e.Span)
					}
				}
			}
			return
		case "set_op":
			checkExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			if e.Op == "add" {
				for _, a := range e.Args {
					if exprTaint(a, depth, exprArenas).isScratch {
						emitEscape("cannot store scratch value into Set", e.Span)
					}
				}
			}
			return
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
				if exprTaint(a, depth, exprArenas).isScratch {
					emitEscape("cannot embed scratch arena or ScratchSpan inside array or tuple literal", e.Span)
				}
			}
			return
		case "object_lit":
			for _, p := range e.Props {
				checkExpr(p.Value, depth, exprArenas)
				if exprTaint(p.Value, depth, exprArenas).isScratch {
					emitEscape("cannot embed scratch arena or ScratchSpan inside object literal", e.Span)
				}
			}
			return
		case "str_op":
			checkExpr(e.Receiver, depth, exprArenas)
			checkExpr(e.Left, depth, exprArenas)
			checkExpr(e.Right, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			if e.Op == "to_string" && exprTaint(e.Left, depth, exprArenas).isScratch {
				emitEscape("cannot coerce scratch value to string", e.Span)
			}
			return
		case "seq":
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
				if strings.HasPrefix(e.Op, "console.") && exprTaint(a, depth, exprArenas).isScratch {
					emitEscape(fmt.Sprintf("cannot pass scratch value to '%s'", e.Op), a.Span)
				}
			}
			return
		case "math_op":
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
				if strings.HasPrefix(e.Op, "Number.") && exprTaint(a, depth, exprArenas).isScratch {
					emitEscape(fmt.Sprintf("cannot pass scratch value to '%s'", e.Op), a.Span)
				}
			}
			return
		case "closure":
			if !syncClosures[e] {
				clScope := lex.closureScopeKeys[e.Target]
				for _, capVar := range transitiveCaptures[e.Target] {
					k := capVar.Name
					if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
						k = mapped
					}
					_, isExprArena := exprArenas[capVar.Name]
					if isExprArena || varTaint[k].isScratch || hasScratchType(capVar.Type) {
						emitEscape(fmt.Sprintf("escaping closure cannot capture scratch value '%s' (%s)", capVar.Name, capVar.Type), e.Span)
					}
				}
			}
			return
		case "call", "method_call", "super_method", "new", "super_ctor", "call_indirect", "opt_call":
			checkExpr(e.Receiver, depth, exprArenas)
			for _, a := range e.Args {
				checkExpr(a, depth, exprArenas)
			}
			if e.Kind == "call" {
				sum := summaries[e.Target]
				isExtern := strings.HasPrefix(e.Target, "extern:")
				externReturnsScratch := isExtern && (hasScratchType(e.Type) || types.ByteViewTypeHasAny(e.Type))
				for i, a := range e.Args {
					if !exprTaint(a, depth, exprArenas).isScratch {
						continue
					}
					if isExtern {
						if externReturnsScratch || !isDirectScratchSpanArgType(a.Type) {
							emitEscape(fmt.Sprintf("cannot pass scratch value to escaping/extern callee '%s'", e.Target), a.Span)
						}
					} else if sum != nil && sum.storesParam[i] {
						emitEscape(fmt.Sprintf("cannot pass scratch value to escaping/extern callee '%s'", e.Target), a.Span)
					}
				}
			} else if e.Kind == "call_indirect" || e.Kind == "opt_call" {
				retEscapes := hasScratchType(e.Type) || types.ByteViewTypeHasAny(e.Type)
				isNoEscapeCb := !retEscapes && isNoEscapeParamReceiver(hf, lex, e.Receiver)
				var directClosureSum *fnBorrowSummary
				if !retEscapes && e.Receiver != nil && e.Receiver.Kind == "closure" {
					directClosureSum = summaries[e.Receiver.Target]
				}
				for i, a := range e.Args {
					if !exprTaint(a, depth, exprArenas).isScratch {
						continue
					}
					if isDirectScratchSpanArgType(a.Type) {
						if isNoEscapeCb || (directClosureSum != nil && !directClosureSum.storesParam[i]) {
							continue
						}
					}
					emitEscape("cannot pass scratch value to indirect callee whose non-escape is not proven", a.Span)
				}
			} else {
				targets, hasUnk := c.resolveCallTargets(e)
				for i, a := range e.Args {
					if !exprTaint(a, depth, exprArenas).isScratch {
						continue
					}
					escapes := hasUnk || len(targets) == 0
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, 1)
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[i+pOff] {
							escapes = true
							break
						}
					}
					if escapes {
						emitEscape("cannot pass scratch value to escaping/extern method or constructor", a.Span)
					}
				}
			}
			return
		}
		checkExpr(e.Left, depth, exprArenas)
		checkExpr(e.Right, depth, exprArenas)
		checkExpr(e.Cond, depth, exprArenas)
		checkExpr(e.Then, depth, exprArenas)
		checkExpr(e.Else, depth, exprArenas)
		checkExpr(e.Receiver, depth, exprArenas)
		for _, a := range e.Args {
			checkExpr(a, depth, exprArenas)
		}
		for _, p := range e.Props {
			checkExpr(p.Value, depth, exprArenas)
		}
	}

	var checkStmt func(st *schema.Stmt, depth int)
	var checkStmts func(stmts []schema.Stmt, depth int)
	checkStmts = func(stmts []schema.Stmt, depth int) {
		for i := range stmts {
			checkStmt(&stmts[i], depth)
		}
	}
	checkStmt = func(st *schema.Stmt, depth int) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "return":
			checkExpr(st.Expr, depth, nil)
			if exprTaint(st.Expr, depth, nil).isScratch {
				emitEscape(fmt.Sprintf("cannot return scratch arena, ScratchSpan, or scratch-backed view from '%s'", hf.Name), st.Span)
			}
		case "throw":
			checkExpr(st.Expr, depth, nil)
			if exprTaint(st.Expr, depth, nil).isScratch {
				emitEscape("cannot throw scratch value", st.Span)
			}
		case "var":
			checkExpr(st.Expr, depth, nil)
		case "expr":
			checkExpr(st.Expr, depth, nil)
		case "scratch_scope":
			checkStmts(st.Body, depth+1)
		case "block", "labeled":
			checkStmts(st.Body, depth)
		case "if":
			checkExpr(st.Cond, depth, nil)
			checkStmts(st.Then, depth)
			checkStmts(st.Else, depth)
		case "while", "do_while":
			checkExpr(st.Cond, depth, nil)
			checkStmts(st.Body, depth)
		case "for":
			if st.Init != nil {
				checkStmt(st.Init, depth)
			}
			checkExpr(st.Cond, depth, nil)
			checkExpr(st.Update, depth, nil)
			checkStmts(st.Body, depth)
		case "for_of", "ecs_for_query":
			checkExpr(st.Expr, depth, nil)
			checkStmts(st.Body, depth)
		case "switch":
			checkExpr(st.Expr, depth, nil)
			for ci := range st.Cases {
				checkExpr(st.Cases[ci].Test, depth, nil)
				checkStmts(st.Cases[ci].Body, depth)
			}
		case "try":
			checkStmts(st.Body, depth)
			checkStmts(st.CatchBody, depth)
			checkStmts(st.Finally, depth)
		}
	}
	checkStmts(hf.Body, 0)
}

func isDirectScratchSpanArgType(ty string) bool {
	if ty == "" {
		return false
	}
	hasSpan := false
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if _, _, ok := types.IsDirectScratchSpanType(arm); ok {
			hasSpan = true
			continue
		}
		return false
	}
	return hasSpan
}

func isNoEscapeParamReceiver(hf *schema.Function, lex *hirLexicalMap, recv *schema.Expr) bool {
	if hf == nil || recv == nil {
		return false
	}
	cur := recv
	for cur != nil && cur.Kind == "non_null" {
		cur = cur.Left
	}
	if cur == nil {
		return false
	}
	if cur.Kind != "local" && !(cur.Kind == "env_var" && cur.EnvDepth == 0) {
		return false
	}
	key := lex.varKeyOfExpr(cur)
	if key == "" {
		return false
	}
	for _, p := range hf.Params {
		if p.NoEscape && p.Name == key {
			return true
		}
	}
	return false
}

func copyStringIntMap(src map[string]int) map[string]int {
	dst := make(map[string]int, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
