// SPDX-License-Identifier: Apache-2.0
// Top-level Span/ReadSpan non-escape validation and transitive closure capture analysis.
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

func (c *Checker) CheckSpanBorrowSafety() {
	emitEscape := func(msg string, sp schema.Span) {
		c.host.AppendDiag(schema.Diagnostic{
			Code:     "r01-span-escape",
			RuleID:   "r01-spans",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}
	emitConflict := func(msg string, sp schema.Span) {
		c.host.AppendDiag(schema.Diagnostic{
			Code:     "r01-span-borrow-conflict",
			RuleID:   "r01-spans",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	spanTypeMemo := map[string]bool{}
	hasSpanType := func(ty string) bool {
		return c.containsSpanType(ty, map[string]bool{}, spanTypeMemo)
	}
	cleanFnSigMemo := map[string]bool{}
	var checkTypeForEscapingFnSig func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool)
	checkTypeForEscapingFnSig = func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool) {
		if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" {
			return
		}
		if cleanFnSigMemo[ty] || visiting[ty] {
			return
		}
		visiting[ty] = true
		beforeDiags := c.host.DiagCount()
		defer func() {
			if c.host.DiagCount() == beforeDiags {
				cleanFnSigMemo[ty] = true
			}
		}()
		if parts := types.SplitUnionTopLevel(ty); len(parts) > 1 {
			for _, p := range parts {
				checkTypeForEscapingFnSig(p, ctxDesc, sp, visiting)
			}
			return
		}
		if base := c.readonlyViewBase[ty]; base != "" && base != ty {
			checkTypeForEscapingFnSig(base, ctxDesc, sp, visiting)
			return
		}
		if strings.HasPrefix(ty, "ro:") {
			checkTypeForEscapingFnSig(strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:"), ctxDesc, sp, visiting)
			return
		}
		if elems := types.ParseTupleTypes(ty); len(elems) > 0 {
			for _, el := range elems {
				checkTypeForEscapingFnSig(el, ctxDesc, sp, visiting)
			}
			return
		}
		if pTypes, rType, ok := types.ParseFnSigType(ty); ok {
			if hasSpanType(rType) {
				emitEscape(fmt.Sprintf("callable type '%s' in %s cannot return non-escaping borrow type '%s'", ty, ctxDesc, rType), sp)
			}
			for _, pt := range pTypes {
				if c.isSpanInHeapContainer(pt, spanTypeMemo) {
					emitEscape(fmt.Sprintf("callable type '%s' in %s cannot embed non-escaping borrow inside parameter container '%s'", ty, ctxDesc, pt), sp)
				}
				checkTypeForEscapingFnSig(pt, ctxDesc, sp, visiting)
			}
			checkTypeForEscapingFnSig(rType, ctxDesc, sp, visiting)
			return
		}
		for _, w := range types.SingleArgContainers {
			if el, ok := types.ParseGenericArg(ty, w); ok {
				checkTypeForEscapingFnSig(el, ctxDesc, sp, visiting)
				return
			}
		}
		for _, w := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(ty, w); ok {
				checkTypeForEscapingFnSig(k, ctxDesc, sp, visiting)
				checkTypeForEscapingFnSig(v, ctxDesc, sp, visiting)
				return
			}
		}
		if td := c.typeByID[ty]; td != nil && !prelude.IsPath(td.ModulePath) {
			for _, f := range td.Fields {
				checkTypeForEscapingFnSig(f.Type, ctxDesc, sp, visiting)
			}
			for _, m := range td.Methods {
				mp, mr := c.host.ResolveMethodSlotSig(m)
				if hasSpanType(mr) {
					emitEscape(fmt.Sprintf("method '%s.%s' in %s cannot return non-escaping borrow type '%s'", td.Name, m.Name, ctxDesc, mr), sp)
				}
				for _, pt := range mp {
					checkTypeForEscapingFnSig(pt, ctxDesc, sp, visiting)
				}
				checkTypeForEscapingFnSig(mr, ctxDesc, sp, visiting)
			}
		}
	}

	// 1. Static type-level non-escape checks: persistent object/class/value/component/struct fields, methods, globals & externs.
	for _, td := range c.host.Types() {
		if td == nil || strings.HasPrefix(td.ID, "ro:") || prelude.IsPath(td.ModulePath) {
			continue
		}
		if td.Kind == "struct_lit" && td.Span.File == "" {
			continue
		}
		for _, f := range td.Fields {
			sp := f.Span
			if sp.File == "" {
				sp = td.Span
			}
			if hasSpanType(f.Type) {
				emitEscape(fmt.Sprintf("non-escaping borrow type '%s' cannot be stored in field '%s.%s'", f.Type, td.Name, f.Name), sp)
			}
			checkTypeForEscapingFnSig(f.Type, fmt.Sprintf("field '%s.%s'", td.Name, f.Name), sp, map[string]bool{})
		}
		for _, m := range td.Methods {
			if m.FunctionID != "" {
				if mfn := c.fnByID[m.FunctionID]; mfn != nil && (prelude.IsPath(mfn.Span.File) || prelude.IsPath(mfn.ModulePath)) {
					continue
				}
			}
			mp, mr := c.host.ResolveMethodSlotSig(m)
			if hasSpanType(mr) {
				emitEscape(fmt.Sprintf("method '%s.%s' cannot return non-escaping borrow type '%s'", td.Name, m.Name, mr), td.Span)
			}
			checkTypeForEscapingFnSig(mr, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			for _, pt := range mp {
				if c.isSpanInHeapContainer(pt, spanTypeMemo) {
					emitEscape(fmt.Sprintf("method '%s.%s' parameter cannot embed non-escaping borrow inside container '%s'", td.Name, m.Name, pt), td.Span)
				}
				checkTypeForEscapingFnSig(pt, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			}
		}
	}
	for _, g := range c.host.Globals() {
		if g == nil || prelude.IsPath(g.Span.File) {
			continue
		}
		if hasSpanType(g.Type) {
			emitEscape(fmt.Sprintf("non-escaping borrow type '%s' cannot be stored in global '%s'", g.Type, g.Name), g.Span)
		}
		checkTypeForEscapingFnSig(g.Type, fmt.Sprintf("global '%s'", g.Name), g.Span, map[string]bool{})
	}
	// Check ambient/extern functions registered in fnByID (not only lowered c.host.Functions()).
	inLoweredFns := make(map[string]bool, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf != nil {
			inLoweredFns[hf.ID] = true
		}
	}
	var extraFnIDs []string
	for id, hf := range c.fnByID {
		if hf == nil || inLoweredFns[id] || prelude.IsPath(hf.Span.File) || prelude.IsPath(hf.ModulePath) {
			continue
		}
		extraFnIDs = append(extraFnIDs, id)
	}
	sort.Strings(extraFnIDs)
	for _, id := range extraFnIDs {
		hf := c.fnByID[id]
		if hasSpanType(hf.ReturnType) {
			emitEscape(fmt.Sprintf("function '%s' cannot return non-escaping borrow type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkTypeForEscapingFnSig(hf.ReturnType, fmt.Sprintf("function '%s'", hf.Name), hf.Span, map[string]bool{})
		for _, p := range hf.Params {
			if c.isSpanInHeapContainer(p.Type, spanTypeMemo) {
				emitEscape(fmt.Sprintf("parameter '%s' of '%s' cannot embed non-escaping borrow inside container '%s'", p.Name, hf.Name, p.Type), hf.Span)
			}
			checkTypeForEscapingFnSig(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), hf.Span, map[string]bool{})
		}
	}
	// Check ambient `declare function` declarations in c.ambientFuncDecls (whether called or uncalled).
	type ambBorrowEntry struct {
		key  string
		decl *ast.Node
	}
	var ambEntries []ambBorrowEntry
	for _, ambDecl := range c.ambientFuncDecls {
		if ambDecl == nil {
			continue
		}
		asf := ast.GetSourceFileOfNode(ambDecl)
		if asf == nil || prelude.IsPath(asf.FileName()) {
			continue
		}
		ambEntries = append(ambEntries, ambBorrowEntry{
			key:  fmt.Sprintf("%s:%d", asf.FileName(), ambDecl.Pos()),
			decl: ambDecl,
		})
	}
	sort.Slice(ambEntries, func(i, j int) bool { return ambEntries[i].key < ambEntries[j].key })
	for _, ent := range ambEntries {
		sigT, ambName, _ := c.host.AmbientFuncSignature(ent.decl)
		asf := ast.GetSourceFileOfNode(ent.decl)
		checkTypeForEscapingFnSig(sigT, fmt.Sprintf("ambient function '%s'", ambName), schema.NodeSpan(asf, ent.decl), map[string]bool{})
	}

	// Compute transitive closure captures across nested closure literals (handling multi-hop capture skipping).
	transitiveCaptures := c.computeTransitiveClosureCaptures()

	// 2. Compute interprocedural borrow & escape summaries across all HIR functions (monotone fixed point).
	summaries := make(map[string]*fnBorrowSummary, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		summaries[hf.ID] = &fnBorrowSummary{
			structMutatesParam:       map[int]bool{},
			mutBorrowsParam:          map[int]bool{},
			readBorrowsParam:         map[int]bool{},
			elemAccessParam:          map[int]bool{},
			structMutatesCapture:     map[string]bool{},
			mutBorrowsCapture:        map[string]bool{},
			readBorrowsCapture:       map[string]bool{},
			elemAccessCapture:        map[string]bool{},
			structMutatesGlobal:      map[string]bool{},
			mutBorrowsGlobal:         map[string]bool{},
			readBorrowsGlobal:        map[string]bool{},
			elemAccessGlobal:         map[string]bool{},
			mutBorrowsHeapKeys:       map[string]bool{},
			readBorrowsHeapKeys:      map[string]bool{},
			storesParam:              map[int]bool{},
			escapesCapture:           map[string]bool{},
			usesSpanCapture:          map[string]bool{},
			writesSpanCapture:        map[string]bool{},
			assignsSpanCapture:       map[string]map[string]bool{},
			assignsSpanCaptureMut:    map[string]bool{},
			callsParam:               map[int]bool{},
			callsCapture:             map[string]bool{},
			callsParamArgParams:      map[int]map[int]map[int]bool{},
			callsParamHasNonParamArg: map[int]map[int]bool{},
		}
	}
	c.computeInterproceduralBorrowSummaries(summaries, transitiveCaptures)

	// 3. Per-function non-escape + real-last-use-point active-borrow stability & exclusive mutSpan verification.
	// Process functions in topological parent-before-child order so multi-level inline sync-HOF closures
	// inherit exact ancestor capture owners (ADR-0020 precision).
	syncParentCtx := map[string]*syncClosureParentCtx{}
	fnDepth := func(hf *schema.Function) int {
		d := 0
		cur := hf
		seen := map[string]bool{}
		for cur != nil && cur.ParentFnID != "" && !seen[cur.ParentFnID] {
			seen[cur.ParentFnID] = true
			d++
			cur = c.fnByID[cur.ParentFnID]
		}
		if d == 0 && hf != nil && hf.Kind == "closure" {
			return 1
		}
		return d
	}
	orderedFns := make([]*schema.Function, 0, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf != nil {
			orderedFns = append(orderedFns, hf)
		}
	}
	sort.SliceStable(orderedFns, func(i, j int) bool {
		return fnDepth(orderedFns[i]) < fnDepth(orderedFns[j])
	})

	for _, hf := range orderedFns {
		if hf == nil || prelude.IsPath(hf.Span.File) || prelude.IsPath(hf.ModulePath) {
			continue
		}
		retEscapes := hasSpanType(hf.ReturnType)
		if retEscapes {
			emitEscape(fmt.Sprintf("function '%s' cannot return non-escaping borrow type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkTypeForEscapingFnSig(hf.ReturnType, fmt.Sprintf("function '%s'", hf.Name), hf.Span, map[string]bool{})
		for _, p := range hf.Params {
			if c.isSpanInHeapContainer(p.Type, spanTypeMemo) {
				emitEscape(fmt.Sprintf("parameter '%s' of '%s' cannot embed non-escaping borrow inside container '%s'", p.Name, hf.Name, p.Type), hf.Span)
			}
			checkTypeForEscapingFnSig(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), hf.Span, map[string]bool{})
		}
		var checkBodyFnSigTypes func(stmts []schema.Stmt)
		checkBodyFnSigTypes = func(stmts []schema.Stmt) {
			for _, st := range stmts {
				if st.Kind == "var" && st.Type != "" {
					checkTypeForEscapingFnSig(st.Type, fmt.Sprintf("local '%s' in '%s'", st.Name, hf.Name), st.Span, map[string]bool{})
				}
				if st.Init != nil {
					checkBodyFnSigTypes([]schema.Stmt{*st.Init})
				}
				checkBodyFnSigTypes(st.Then)
				checkBodyFnSigTypes(st.Else)
				checkBodyFnSigTypes(st.Body)
				for _, sc := range st.Cases {
					checkBodyFnSigTypes(sc.Body)
				}
				checkBodyFnSigTypes(st.CatchBody)
				checkBodyFnSigTypes(st.Finally)
			}
		}
		checkBodyFnSigTypes(hf.Body)

		// Resolve lexical variable keys so shadowed inner declarations never collapse outer bindings.
		lex := resolveHirLexicalKeys(hf, transitiveCaptures)

		// Track local variables carrying a span (including spans widened to `unknown` or wrapped in composites).
		spanTaintedLocals := map[string]bool{}
		for _, p := range hf.Params {
			if hasSpanType(p.Type) {
				spanTaintedLocals[p.Name] = true
			}
		}
		for _, capVar := range transitiveCaptures[hf.ID] {
			if hasSpanType(capVar.Type) {
				spanTaintedLocals[capVar.Name] = true
			}
		}
		var exprCarriesSpan func(e *schema.Expr) bool
		exprCarriesSpan = func(e *schema.Expr) bool {
			if e == nil {
				return false
			}
			if e.Kind == "read_span" || e.Kind == "mut_span" || (e.Kind == "string_view" && types.SpanTypeHasAny(e.Type)) || hasSpanType(e.Type) {
				return true
			}
			switch e.Kind {
			case "local", "env_var":
				return spanTaintedLocals[lex.varKeyOfExpr(e)]
			case "cast", "non_null", "spread":
				return exprCarriesSpan(e.Left)
			case "ternary":
				return exprCarriesSpan(e.Then) || exprCarriesSpan(e.Else)
			case "nullish":
				return exprCarriesSpan(e.Left) || exprCarriesSpan(e.Right)
			case "binary":
				if e.Op == "||" || e.Op == "&&" {
					return exprCarriesSpan(e.Left) || exprCarriesSpan(e.Right)
				}
			case "seq":
				if len(e.Args) > 0 {
					return exprCarriesSpan(e.Args[len(e.Args)-1])
				}
			case "assign":
				return exprCarriesSpan(e.Right)
			case "array_lit", "tuple_lit":
				for _, a := range e.Args {
					if exprCarriesSpan(a) {
						return true
					}
				}
			case "object_lit":
				for _, p := range e.Props {
					if exprCarriesSpan(p.Value) {
						return true
					}
				}
			}
			return false
		}
		for {
			changed := false
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && (hasSpanType(st.Type) || exprCarriesSpan(st.Expr)) {
					k := lex.varKeyOfStmt(st)
					if !spanTaintedLocals[k] {
						spanTaintedLocals[k] = true
						changed = true
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && exprCarriesSpan(e.Right) {
					k := lex.varKeyOfExpr(e.Left)
					if !spanTaintedLocals[k] {
						spanTaintedLocals[k] = true
						changed = true
					}
				}
			})
			if !changed {
				break
			}
		}

		// Collect closures proven to be synchronously invoked (non-escaping).
		syncClosures := map[*schema.Expr]bool{}
		syncClosureIDs := map[string]bool{}
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e == nil {
				return
			}
			markSync := func(cl *schema.Expr) {
				if cl != nil && cl.Kind == "closure" {
					syncClosures[cl] = true
					syncClosureIDs[cl.Target] = true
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

		// Check statement/expression-level span escapes inside `hf`.
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "return":
				if !retEscapes && exprCarriesSpan(st.Expr) {
					emitEscape(fmt.Sprintf("cannot return non-escaping borrow from '%s'", hf.Name), st.Span)
				}
			case "throw":
				if exprCarriesSpan(st.Expr) {
					emitEscape("cannot throw non-escaping borrow value", st.Span)
				}
			case "var":
				if c.isSpanInHeapContainer(st.Type, spanTypeMemo) {
					emitEscape(fmt.Sprintf("local '%s' cannot store non-escaping borrow inside composite/container type '%s'", st.Name, st.Type), st.Span)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "assign":
				if e.Left != nil && e.Left.Kind == "global" && exprCarriesSpan(e.Right) {
					emitEscape(fmt.Sprintf("cannot store non-escaping borrow into global '%s'", e.Left.Target), e.Span)
				}
			case "cast":
				if exprCarriesSpan(e.Left) && !hasSpanType(e.Type) {
					emitEscape(fmt.Sprintf("cannot cast non-escaping borrow to non-span type '%s'", e.Type), e.Span)
				}
			case "prop_set", "elem_set":
				if rhs := schema.AssignRHS(e); exprCarriesSpan(rhs) {
					emitEscape("cannot store non-escaping borrow into heap object or container", e.Span)
				}
			case "arr_op":
				if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape(fmt.Sprintf("cannot store non-escaping borrow into array via '%s'", e.Op), e.Span)
						}
					}
				}
			case "map_op":
				if e.Op == "set" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot store non-escaping borrow into Map", e.Span)
						}
					}
				}
			case "set_op":
				if e.Op == "add" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot store non-escaping borrow into Set", e.Span)
						}
					}
				}
			case "array_lit", "tuple_lit", "object_lit":
				if c.isSpanInHeapContainer(e.Type, spanTypeMemo) {
					emitEscape(fmt.Sprintf("cannot embed non-escaping borrow inside composite literal '%s'", e.Type), e.Span)
				} else if e.Kind == "array_lit" || e.Kind == "tuple_lit" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot embed non-escaping borrow inside array or tuple literal", e.Span)
							break
						}
					}
				} else if e.Kind == "object_lit" {
					for _, p := range e.Props {
						if exprCarriesSpan(p.Value) {
							emitEscape("cannot embed non-escaping borrow inside object literal", e.Span)
							break
						}
					}
				}
			case "closure":
				if !syncClosures[e] {
					clScope := lex.closureScopeKeys[e.Target]
					for _, capVar := range transitiveCaptures[e.Target] {
						k := capVar.Name
						if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
							k = mapped
						}
						if hasSpanType(capVar.Type) || spanTaintedLocals[k] {
							emitEscape(fmt.Sprintf("escaping closure cannot capture non-escaping borrow '%s' (%s)", capVar.Name, capVar.Type), e.Span)
						}
					}
				}
			}
		})

		// Run intraprocedural points-to + backward last-use-point liveness + active-borrow conflict check.
		c.checkFunctionActiveBorrows(hf, summaries, transitiveCaptures, lex, syncClosureIDs, syncParentCtx, emitConflict, emitEscape)

		// Enforce S5 strict lexical non-escape whitelist on @system ecs_for_query component row bindings.
		c.checkEcsQueryRowEscapes(hf, transitiveCaptures)
	}

	// Enforce E1 ScratchArena/ScratchSpan element & escape safety and E2 ByteReader/ByteWriter active-borrow tracking.
	c.checkScratchAndByteViewSafety(summaries, transitiveCaptures)

	// Enforce E5 CommandBuffer (r10-cmdbuf-escape) and E6 WorkgroupShared (r11-gpu-illegal-effect) non-escape safety.
	c.checkEcsAndGpuResourceEscapes(summaries, transitiveCaptures)
}

func (c *Checker) checkEcsQueryRowEscapes(hf *schema.Function, transitiveCaptures map[string][]schema.Capture) {
	if hf == nil {
		return
	}
	hasQueryLoop := false
	schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
		if st.Kind == "ecs_for_query" {
			hasQueryLoop = true
		}
	}, nil)
	lookupParams := map[string]bool{}
	for _, p := range hf.Params {
		if inner, ok := types.ParseGenericArg(strings.TrimSpace(p.Type), "Lookup"); ok {
			if _, isR := types.ParseGenericArg(inner, "Read"); isR {
				lookupParams[p.Name] = true
			} else if _, isW := types.ParseGenericArg(inner, "Write"); isW {
				lookupParams[p.Name] = true
			} else if inner != "" {
				lookupParams[p.Name] = true
			}
		}
	}
	if !hasQueryLoop && len(lookupParams) == 0 {
		return
	}

	emitRowEscape := func(msg string, sp schema.Span) {
		if sp.File == "" {
			sp = hf.Span
		}
		c.host.AppendDiag(schema.Diagnostic{
			Code:     "r10-query-row-escape",
			RuleID:   "r01-kernel",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	cloneRows := func(src map[string]bool) map[string]bool {
		dst := make(map[string]bool, len(src))
		for k, v := range src {
			dst[k] = v
		}
		return dst
	}

	unwrapNonNull := func(sub *schema.Expr) *schema.Expr {
		for sub != nil && sub.Kind == "non_null" {
			sub = sub.Left
		}
		return sub
	}
	isNullishLit := func(sub *schema.Expr) bool {
		sub = unwrapNonNull(sub)
		return sub != nil && (sub.Kind == "undef" || sub.Kind == "null")
	}
	isLookupCall := func(sub *schema.Expr) bool {
		sub = unwrapNonNull(sub)
		if sub == nil || sub.Kind != "method_call" {
			return false
		}
		if sub.Op != "lookup_get" && sub.Op != "lookup_get_or_trap" {
			return false
		}
		if sub.Receiver == nil {
			return false
		}
		if (sub.Receiver.Kind == "local" || sub.Receiver.Kind == "env_var") && lookupParams[sub.Receiver.Name] {
			return true
		}
		_, isLookup := types.ParseGenericArg(strings.TrimSpace(sub.OwnerType), "Lookup")
		return isLookup
	}

	reportedClosures := map[string]bool{}

	var checkExpr func(e *schema.Expr, rows, lookupRows map[string]bool)
	checkExpr = func(e *schema.Expr, rows, lookupRows map[string]bool) {
		if e == nil || (len(rows) == 0 && len(lookupRows) == 0 && len(lookupParams) == 0) {
			return
		}
		isRowRef := func(sub *schema.Expr) (string, bool) {
			if sub == nil {
				return "", false
			}
			if (sub.Kind == "local" || (sub.Kind == "env_var" && sub.EnvDepth == 0)) && rows[sub.Name] {
				return sub.Name, true
			}
			return "", false
		}
		isLookupRowRef := func(sub *schema.Expr) (string, bool) {
			sub = unwrapNonNull(sub)
			if sub == nil {
				return "", false
			}
			if (sub.Kind == "local" || (sub.Kind == "env_var" && sub.EnvDepth == 0)) && lookupRows[sub.Name] {
				return sub.Name, true
			}
			return "", false
		}

		switch e.Kind {
		case "prop_get":
			// Whitelist: direct field read `c0.x` or `lookupRow.x` or `lookup.getOrTrap(h).x`.
			if _, ok := isRowRef(e.Receiver); ok {
				return
			}
			if _, ok := isLookupRowRef(e.Receiver); ok {
				return
			}
			if recv := unwrapNonNull(e.Receiver); isLookupCall(recv) {
				for _, a := range recv.Args {
					checkExpr(a, rows, lookupRows)
				}
				return
			}
			checkExpr(e.Receiver, rows, lookupRows)
			return
		case "prop_set":
			// Whitelist: direct field write `c0.x = expr` / `lookupRow.x = expr` / `lookup.getOrTrap(h).x = expr`.
			if _, ok := isRowRef(e.Receiver); ok {
				checkExpr(e.Right, rows, lookupRows)
				return
			}
			if _, ok := isLookupRowRef(e.Receiver); ok {
				checkExpr(e.Right, rows, lookupRows)
				return
			}
			if recv := unwrapNonNull(e.Receiver); isLookupCall(recv) {
				for _, a := range recv.Args {
					checkExpr(a, rows, lookupRows)
				}
				checkExpr(e.Right, rows, lookupRows)
				return
			}
			checkExpr(e.Receiver, rows, lookupRows)
			checkExpr(e.Right, rows, lookupRows)
			return
		case "binary":
			if e.Op == "===" || e.Op == "!==" || e.Op == "==" || e.Op == "!=" {
				if isNullishLit(e.Right) {
					if _, ok := isLookupRowRef(e.Left); ok {
						return
					}
					if lc := unwrapNonNull(e.Left); isLookupCall(lc) {
						for _, a := range lc.Args {
							checkExpr(a, rows, lookupRows)
						}
						return
					}
				}
				if isNullishLit(e.Left) {
					if _, ok := isLookupRowRef(e.Right); ok {
						return
					}
					if lc := unwrapNonNull(e.Right); isLookupCall(lc) {
						for _, a := range lc.Args {
							checkExpr(a, rows, lookupRows)
						}
						return
					}
				}
			}
		case "unary":
			if e.Op == "!" {
				if _, ok := isLookupRowRef(e.Left); ok {
					return
				}
			}
		case "method_call":
			if isLookupCall(e) {
				emitRowEscape(
					fmt.Sprintf("ECS lookup component reference from '%s' cannot escape direct field read/write inside @system", e.Name),
					e.Span,
				)
				for _, a := range e.Args {
					checkExpr(a, rows, lookupRows)
				}
				return
			}
		case "local", "env_var":
			if name, ok := isRowRef(e); ok {
				emitRowEscape(
					fmt.Sprintf("ECS query row binding '%s' cannot escape direct field read/write inside query loop", name),
					e.Span,
				)
			} else if name, ok := isLookupRowRef(e); ok {
				emitRowEscape(
					fmt.Sprintf("ECS lookup row binding '%s' cannot escape direct field read/write inside @system", name),
					e.Span,
				)
			}
			return
		case "closure":
			if e.Target != "" {
				for _, cv := range transitiveCaptures[e.Target] {
					if rows[cv.Name] || lookupRows[cv.Name] {
						reportedClosures[e.Target] = true
						emitRowEscape(
							fmt.Sprintf("closure cannot capture ECS query row binding '%s'; query component references cannot escape the query loop", cv.Name),
							e.Span,
						)
					}
				}
			}
			return
		case "call":
			if e.Target != "" && !reportedClosures[e.Target] {
				for _, cv := range transitiveCaptures[e.Target] {
					if rows[cv.Name] || lookupRows[cv.Name] {
						reportedClosures[e.Target] = true
						emitRowEscape(
							fmt.Sprintf("call to nested function '%s' captures ECS query row binding '%s'; query component references cannot escape the query loop", e.Name, cv.Name),
							e.Span,
						)
					}
				}
			}
		}

		checkExpr(e.Left, rows, lookupRows)
		checkExpr(e.Right, rows, lookupRows)
		checkExpr(e.Cond, rows, lookupRows)
		checkExpr(e.Then, rows, lookupRows)
		checkExpr(e.Else, rows, lookupRows)
		checkExpr(e.Receiver, rows, lookupRows)
		for _, a := range e.Args {
			checkExpr(a, rows, lookupRows)
		}
		for _, p := range e.Props {
			checkExpr(p.Value, rows, lookupRows)
		}
	}

	var checkStmts func(stmts []schema.Stmt, rows, lookupRows map[string]bool)
	var checkStmt func(st *schema.Stmt, rows, lookupRows map[string]bool)
	checkStmts = func(stmts []schema.Stmt, rows, lookupRows map[string]bool) {
		cur := cloneRows(rows)
		curLookup := cloneRows(lookupRows)
		for i := range stmts {
			checkStmt(&stmts[i], cur, curLookup)
		}
	}
	checkStmt = func(st *schema.Stmt, rows, lookupRows map[string]bool) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "ecs_for_query":
			checkExpr(st.Expr, rows, lookupRows)
			loopRows := cloneRows(rows)
			loopLookup := cloneRows(lookupRows)
			for _, iv := range st.IterVars {
				if iv != "" {
					loopRows[iv] = true
					delete(loopLookup, iv)
				}
			}
			checkStmts(st.Body, loopRows, loopLookup)
		case "var":
			if lc := unwrapNonNull(st.Expr); isLookupCall(lc) {
				for _, a := range lc.Args {
					checkExpr(a, rows, lookupRows)
				}
				if st.Name != "" {
					delete(rows, st.Name)
					lookupRows[st.Name] = true
				}
			} else {
				checkExpr(st.Expr, rows, lookupRows)
				if st.Name != "" {
					delete(rows, st.Name)
					delete(lookupRows, st.Name)
				}
			}
		case "expr", "return", "throw":
			checkExpr(st.Expr, rows, lookupRows)
		case "if":
			if _, ok := func() (string, bool) {
				sub := unwrapNonNull(st.Cond)
				if sub != nil && (sub.Kind == "local" || (sub.Kind == "env_var" && sub.EnvDepth == 0)) && lookupRows[sub.Name] {
					return sub.Name, true
				}
				return "", false
			}(); !ok {
				checkExpr(st.Cond, rows, lookupRows)
			}
			checkStmts(st.Then, rows, lookupRows)
			checkStmts(st.Else, rows, lookupRows)
		case "while", "do_while":
			if _, ok := func() (string, bool) {
				sub := unwrapNonNull(st.Cond)
				if sub != nil && (sub.Kind == "local" || (sub.Kind == "env_var" && sub.EnvDepth == 0)) && lookupRows[sub.Name] {
					return sub.Name, true
				}
				return "", false
			}(); !ok {
				checkExpr(st.Cond, rows, lookupRows)
			}
			checkStmts(st.Body, rows, lookupRows)
		case "for":
			loopRows := cloneRows(rows)
			loopLookup := cloneRows(lookupRows)
			if st.Init != nil {
				checkStmt(st.Init, loopRows, loopLookup)
			}
			checkExpr(st.Cond, loopRows, loopLookup)
			checkExpr(st.Update, loopRows, loopLookup)
			checkStmts(st.Body, loopRows, loopLookup)
		case "for_of":
			checkExpr(st.Expr, rows, lookupRows)
			loopRows := cloneRows(rows)
			loopLookup := cloneRows(lookupRows)
			if st.Name != "" {
				delete(loopRows, st.Name)
				delete(loopLookup, st.Name)
			}
			for _, iv := range st.IterVars {
				if iv != "" {
					delete(loopRows, iv)
					delete(loopLookup, iv)
				}
			}
			checkStmts(st.Body, loopRows, loopLookup)
		case "block", "labeled":
			checkStmts(st.Body, rows, lookupRows)
		case "scratch_scope":
			bodyRows := cloneRows(rows)
			bodyLookup := cloneRows(lookupRows)
			if st.Name != "" {
				delete(bodyRows, st.Name)
				delete(bodyLookup, st.Name)
			}
			checkStmts(st.Body, bodyRows, bodyLookup)
		case "switch":
			checkExpr(st.Expr, rows, lookupRows)
			swRows := cloneRows(rows)
			swLookup := cloneRows(lookupRows)
			for i := range st.Cases {
				checkExpr(st.Cases[i].Test, swRows, swLookup)
				for j := range st.Cases[i].Body {
					checkStmt(&st.Cases[i].Body[j], swRows, swLookup)
				}
			}
		case "try":
			checkStmts(st.Body, rows, lookupRows)
			if st.HasCatch {
				catchRows := cloneRows(rows)
				catchLookup := cloneRows(lookupRows)
				if st.CatchVar != "" {
					delete(catchRows, st.CatchVar)
					delete(catchLookup, st.CatchVar)
				}
				checkStmts(st.CatchBody, catchRows, catchLookup)
			}
			checkStmts(st.Finally, rows, lookupRows)
		}
	}

	checkStmts(hf.Body, map[string]bool{}, map[string]bool{})
}

func (c *Checker) computeTransitiveClosureCaptures() map[string][]schema.Capture {
	// Record exact lexically in-scope local declarations at each closure expression site
	// (pre-registering all block-scoped bindings per lexical block so hoisted functions and
	// forward closures match JS/TS block scoping while sibling blocks never suppress outer captures).
	type closureSite struct {
		target  string
		inScope map[string]bool
	}
	closureSites := make(map[string][]closureSite, len(c.host.Functions()))
	capMap := make(map[string]map[string]schema.Capture, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf == nil {
			continue
		}
		cm := map[string]schema.Capture{}
		for _, cv := range hf.Captures {
			cm[cv.Name] = cv
		}
		capMap[hf.ID] = cm

		rootScope := map[string]bool{}
		for _, p := range hf.Params {
			if p.Name != "" {
				rootScope[p.Name] = true
			}
		}
		cloneScope := func(s map[string]bool) map[string]bool {
			cp := make(map[string]bool, len(s))
			for k, v := range s {
				cp[k] = v
			}
			return cp
		}
		predeclareScope := func(stmts []schema.Stmt, sc map[string]bool) {
			for i := range stmts {
				if stmts[i].Kind == "var" && stmts[i].Name != "" {
					sc[stmts[i].Name] = true
				}
			}
		}
		var sites []closureSite
		scanExpr := func(e *schema.Expr, sc map[string]bool) {
			schema.WalkExpr(e, func(sub *schema.Expr) {
				if sub.Kind == "closure" && sub.Target != "" {
					sites = append(sites, closureSite{target: sub.Target, inScope: cloneScope(sc)})
				}
			})
		}
		var scanStmts func(stmts []schema.Stmt, sc map[string]bool)
		var scanStmt func(st *schema.Stmt, sc map[string]bool)
		scanStmts = func(stmts []schema.Stmt, sc map[string]bool) {
			predeclareScope(stmts, sc)
			for i := range stmts {
				scanStmt(&stmts[i], sc)
			}
		}
		scanStmt = func(st *schema.Stmt, sc map[string]bool) {
			if st == nil {
				return
			}
			switch st.Kind {
			case "var":
				if st.Name != "" {
					sc[st.Name] = true
				}
				scanExpr(st.Expr, sc)
			case "expr", "return", "throw":
				scanExpr(st.Expr, sc)
			case "block", "labeled", "scratch_scope":
				subSc := cloneScope(sc)
				if st.Kind == "scratch_scope" && st.Name != "" {
					subSc[st.Name] = true
				}
				scanStmts(st.Body, subSc)
			case "if":
				scanExpr(st.Cond, sc)
				scanStmts(st.Then, cloneScope(sc))
				scanStmts(st.Else, cloneScope(sc))
			case "while":
				scanExpr(st.Cond, sc)
				scanStmts(st.Body, cloneScope(sc))
			case "do_while":
				scanStmts(st.Body, cloneScope(sc))
				scanExpr(st.Cond, sc)
			case "for":
				loopSc := cloneScope(sc)
				if st.Init != nil {
					if st.Init.Kind == "block" {
						scanStmts(st.Init.Body, loopSc)
					} else {
						if st.Init.Kind == "var" && st.Init.Name != "" {
							loopSc[st.Init.Name] = true
						}
						scanStmt(st.Init, loopSc)
					}
				}
				scanExpr(st.Cond, loopSc)
				scanExpr(st.Update, loopSc)
				scanStmts(st.Body, cloneScope(loopSc))
			case "for_of", "ecs_for_query":
				scanExpr(st.Expr, sc)
				loopSc := cloneScope(sc)
				if st.Name != "" {
					loopSc[st.Name] = true
				}
				for _, iv := range st.IterVars {
					if iv != "" {
						loopSc[iv] = true
					}
				}
				scanStmts(st.Body, cloneScope(loopSc))
			case "switch":
				scanExpr(st.Expr, sc)
				swSc := cloneScope(sc)
				for i := range st.Cases {
					predeclareScope(st.Cases[i].Body, swSc)
				}
				for i := range st.Cases {
					scanExpr(st.Cases[i].Test, swSc)
					for j := range st.Cases[i].Body {
						scanStmt(&st.Cases[i].Body[j], swSc)
					}
				}
			case "try":
				scanStmts(st.Body, cloneScope(sc))
				if st.HasCatch {
					catchSc := cloneScope(sc)
					if st.CatchVar != "" {
						catchSc[st.CatchVar] = true
					}
					scanStmts(st.CatchBody, cloneScope(catchSc))
				}
				scanStmts(st.Finally, cloneScope(sc))
			}
		}
		scanStmts(hf.Body, rootScope)
		closureSites[hf.ID] = sites
	}
	for {
		changed := false
		for _, hf := range c.host.Functions() {
			if hf == nil {
				continue
			}
			cm := capMap[hf.ID]
			for _, site := range closureSites[hf.ID] {
				for name, cv := range capMap[site.target] {
					if !site.inScope[name] {
						if _, exists := cm[name]; !exists {
							cm[name] = cv
							changed = true
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	out := make(map[string][]schema.Capture, len(c.host.Functions()))
	for id, cm := range capMap {
		names := make([]string, 0, len(cm))
		for n := range cm {
			names = append(names, n)
		}
		sort.Strings(names)
		list := make([]schema.Capture, 0, len(names))
		for _, n := range names {
			list = append(list, cm[n])
		}
		out[id] = list
	}
	return out
}
