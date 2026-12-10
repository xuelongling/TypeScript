// SPDX-License-Identifier: Apache-2.0
// Non-escape enforcement for E5 ECS CommandBuffer (r10-cmdbuf-escape) and E6 GPU WorkgroupShared<T> (r11-gpu-illegal-effect).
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

// checkEcsAndGpuResourceEscapes enforces:
//  1. `r10-cmdbuf-escape`: CommandBuffer handles cannot escape their declaring `@system` function
//     via return, throw, global/field/container/outer assignment, type erasure, closure capture,
//     or passing to helper/external functions.
//  2. `r11-gpu-illegal-effect`: WorkgroupShared<T> buffers cannot escape their declaring `@gpu_kernel`
//     function via return, throw, global/field/container/outer assignment, type erasure, closure capture,
//     or passing as arguments to non-atomic calls.
func (c *Checker) checkEcsAndGpuResourceEscapes(
	summaries map[string]*fnBorrowSummary,
	transitiveCaptures map[string][]schema.Capture,
) {
	_ = summaries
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
	emitCmdEscape := func(msg string, sp schema.Span) {
		emitOnce("r10-cmdbuf-escape", "r01-kernel", msg, sp)
	}
	emitSharedEscape := func(msg string, sp schema.Span) {
		emitOnce("r11-gpu-illegal-effect", "r01-gpu", msg, sp)
	}

	cmdMemo := map[string]bool{}
	sharedMemo := map[string]bool{}
	hasCmd := func(ty string) bool {
		return c.containsEcsGpuResource(ty, types.IsCommandBufferType, map[string]bool{}, cmdMemo)
	}
	hasShared := func(ty string) bool {
		return c.containsEcsGpuResource(ty, types.IsWorkgroupSharedType, map[string]bool{}, sharedMemo)
	}

	var checkFnSigResource func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool)
	checkFnSigResource = func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool) {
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
				checkFnSigResource(p, ctxDesc, sp, visiting)
			}
			return
		}
		if pTypes, rType, ok := types.ParseFnSigType(ty); ok {
			if hasCmd(rType) {
				emitCmdEscape(fmt.Sprintf("callable type '%s' in %s cannot return non-escaping CommandBuffer '%s'", ty, ctxDesc, rType), sp)
			}
			if hasShared(rType) {
				emitSharedEscape(fmt.Sprintf("callable type '%s' in %s cannot return non-escaping WorkgroupShared '%s'", ty, ctxDesc, rType), sp)
			}
			for _, pt := range pTypes {
				if hasCmd(pt) {
					emitCmdEscape(fmt.Sprintf("callable type '%s' in %s cannot accept non-escaping CommandBuffer parameter '%s'", ty, ctxDesc, pt), sp)
				}
				if hasShared(pt) {
					emitSharedEscape(fmt.Sprintf("callable type '%s' in %s cannot accept non-escaping WorkgroupShared parameter '%s'", ty, ctxDesc, pt), sp)
				}
				checkFnSigResource(pt, ctxDesc, sp, visiting)
			}
			checkFnSigResource(rType, ctxDesc, sp, visiting)
			return
		}
		for _, w := range types.SingleArgContainers {
			if w == "WorkgroupShared" {
				continue
			}
			if el, ok := types.ParseGenericArg(ty, w); ok {
				checkFnSigResource(el, ctxDesc, sp, visiting)
				return
			}
		}
		for _, w := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(ty, w); ok {
				checkFnSigResource(k, ctxDesc, sp, visiting)
				checkFnSigResource(v, ctxDesc, sp, visiting)
				return
			}
		}
	}

	// 1. Static type-level checks across globals, types, methods, externs, and function signatures.
	for _, g := range c.host.Globals() {
		if g == nil || prelude.IsPath(g.ModulePath) {
			continue
		}
		if hasCmd(g.Type) {
			emitCmdEscape(fmt.Sprintf("global '%s' cannot store non-escaping CommandBuffer type '%s'", g.Name, g.Type), g.Span)
		}
		if hasShared(g.Type) {
			emitSharedEscape(fmt.Sprintf("global '%s' cannot store non-escaping WorkgroupShared type '%s'", g.Name, g.Type), g.Span)
		}
		checkFnSigResource(g.Type, fmt.Sprintf("global '%s'", g.Name), g.Span, map[string]bool{})
	}

	for _, td := range c.host.Types() {
		if td == nil || strings.HasPrefix(td.ID, "ro:") || prelude.IsPath(td.ModulePath) {
			continue
		}
		for _, f := range td.Fields {
			sp := f.Span
			if sp.File == "" {
				sp = td.Span
			}
			if hasCmd(f.Type) {
				emitCmdEscape(fmt.Sprintf("field '%s.%s' cannot store non-escaping CommandBuffer type '%s'", td.Name, f.Name, f.Type), sp)
			}
			if hasShared(f.Type) {
				emitSharedEscape(fmt.Sprintf("field '%s.%s' cannot store non-escaping WorkgroupShared type '%s'", td.Name, f.Name, f.Type), sp)
			}
			checkFnSigResource(f.Type, fmt.Sprintf("field '%s.%s'", td.Name, f.Name), sp, map[string]bool{})
		}
		for _, sf := range td.StaticFields {
			sp := sf.Span
			if sp.File == "" {
				sp = td.Span
			}
			if hasCmd(sf.Type) {
				emitCmdEscape(fmt.Sprintf("static field '%s.%s' cannot store non-escaping CommandBuffer type '%s'", td.Name, sf.Name, sf.Type), sp)
			}
			if hasShared(sf.Type) {
				emitSharedEscape(fmt.Sprintf("static field '%s.%s' cannot store non-escaping WorkgroupShared type '%s'", td.Name, sf.Name, sf.Type), sp)
			}
			checkFnSigResource(sf.Type, fmt.Sprintf("static field '%s.%s'", td.Name, sf.Name), sp, map[string]bool{})
		}
		for _, m := range td.Methods {
			if m.FunctionID != "" {
				if mfn := c.fnByID[m.FunctionID]; mfn != nil && (prelude.IsPath(mfn.Span.File) || prelude.IsPath(mfn.ModulePath)) {
					continue
				}
			}
			mp, mr := c.host.ResolveMethodSlotSig(m)
			if hasCmd(mr) {
				emitCmdEscape(fmt.Sprintf("method '%s.%s' cannot return non-escaping CommandBuffer type '%s'", td.Name, m.Name, mr), td.Span)
			}
			if hasShared(mr) {
				emitSharedEscape(fmt.Sprintf("method '%s.%s' cannot return non-escaping WorkgroupShared type '%s'", td.Name, m.Name, mr), td.Span)
			}
			checkFnSigResource(mr, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			for _, pt := range mp {
				if hasCmd(pt) {
					emitCmdEscape(fmt.Sprintf("method '%s.%s' cannot take non-escaping CommandBuffer parameter '%s'", td.Name, m.Name, pt), td.Span)
				}
				if hasShared(pt) {
					emitSharedEscape(fmt.Sprintf("method '%s.%s' cannot take non-escaping WorkgroupShared parameter '%s'", td.Name, m.Name, pt), td.Span)
				}
				checkFnSigResource(pt, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			}
		}
	}

	// Check ambient/extern function declarations.
	type ambEntry struct {
		key  string
		decl *ast.Node
	}
	var ambEntries []ambEntry
	for _, ambDecl := range c.ambientFuncDecls {
		if ambDecl == nil {
			continue
		}
		asf := ast.GetSourceFileOfNode(ambDecl)
		if asf == nil || prelude.IsPath(asf.FileName()) {
			continue
		}
		ambEntries = append(ambEntries, ambEntry{
			key:  fmt.Sprintf("%s:%d", asf.FileName(), ambDecl.Pos()),
			decl: ambDecl,
		})
	}
	sort.Slice(ambEntries, func(i, j int) bool { return ambEntries[i].key < ambEntries[j].key })
	for _, ent := range ambEntries {
		sigT, ambName, _ := c.host.AmbientFuncSignature(ent.decl)
		asf := ast.GetSourceFileOfNode(ent.decl)
		checkFnSigResource(sigT, fmt.Sprintf("ambient function '%s'", ambName), schema.NodeSpan(asf, ent.decl), map[string]bool{})
	}

	// 2. Per-function signature & body whitelist enforcement.
	for _, hf := range c.host.Functions() {
		if hf == nil || prelude.IsPath(hf.ModulePath) {
			continue
		}
		if hasCmd(hf.ReturnType) {
			emitCmdEscape(fmt.Sprintf("function '%s' cannot return non-escaping CommandBuffer type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		if hasShared(hf.ReturnType) {
			emitSharedEscape(fmt.Sprintf("function '%s' cannot return non-escaping WorkgroupShared type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkFnSigResource(hf.ReturnType, fmt.Sprintf("return type of '%s'", hf.Name), hf.Span, map[string]bool{})

		hasRelevant := hasCmd(hf.ReturnType) || hasShared(hf.ReturnType)
		for _, p := range hf.Params {
			if hasCmd(p.Type) {
				hasRelevant = true
				if hf.Kind != "ecs_system" || !types.IsCommandBufferType(p.Type) {
					emitCmdEscape(fmt.Sprintf("CommandBuffer parameter '%s' in '%s' cannot escape @system direct parameter position (got '%s')", p.Name, hf.Name, p.Type), p.Span)
				}
			}
			if hasShared(p.Type) {
				hasRelevant = true
				emitSharedEscape(fmt.Sprintf("WorkgroupShared parameter '%s' in '%s' is not allowed; declareWorkgroupShared<T>(count) must stay local to @gpu_kernel", p.Name, hf.Name), p.Span)
			}
			checkFnSigResource(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), p.Span, map[string]bool{})
		}
		for _, cv := range hf.Captures {
			if hasCmd(cv.Type) {
				hasRelevant = true
				emitCmdEscape(fmt.Sprintf("closure '%s' cannot capture non-escaping CommandBuffer '%s'", hf.Name, cv.Name), hf.Span)
			}
			if hasShared(cv.Type) {
				hasRelevant = true
				emitSharedEscape(fmt.Sprintf("closure '%s' cannot capture non-escaping WorkgroupShared '%s'", hf.Name, cv.Name), hf.Span)
			}
		}

		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" {
				if hasCmd(st.Type) {
					hasRelevant = true
					if c.isEcsGpuResourceInContainer(st.Type, types.IsCommandBufferType, cmdMemo) {
						emitCmdEscape(fmt.Sprintf("local '%s' cannot embed non-escaping CommandBuffer inside container '%s'", st.Name, st.Type), st.Span)
					}
				}
				if hasShared(st.Type) {
					hasRelevant = true
					if c.isEcsGpuResourceInContainer(st.Type, types.IsWorkgroupSharedType, sharedMemo) {
						emitSharedEscape(fmt.Sprintf("local '%s' cannot embed non-escaping WorkgroupShared inside container '%s'", st.Name, st.Type), st.Span)
					}
				}
				checkFnSigResource(st.Type, fmt.Sprintf("local '%s' in '%s'", st.Name, hf.Name), st.Span, map[string]bool{})
			}
		}, func(e *schema.Expr) {
			if e.Kind == "ecs_cmd" || e.Kind == "gpu_shared" || e.Kind == "gpu_atomic" || hasCmd(e.Type) || hasShared(e.Type) {
				hasRelevant = true
			}
		})

		if !hasRelevant {
			continue
		}

		lex := resolveHirLexicalKeys(hf, transitiveCaptures)
		c.checkFunctionEcsGpuResourceEscapes(hf, lex, transitiveCaptures, hasCmd, hasShared, emitCmdEscape, emitSharedEscape)
	}
}

func (c *Checker) containsEcsGpuResource(
	ty string,
	match func(string) bool,
	active map[string]bool,
	memo map[string]bool,
) bool {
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
		if match(arm) {
			res = true
			break
		}
		if _, retT, isFn := types.ParseFnSigType(arm); isFn {
			if c.containsEcsGpuResource(retT, match, active, memo) {
				res = true
				break
			}
			continue
		}
		matchedContainer := false
		for _, wrap := range types.SingleArgContainers {
			if el, ok := types.ParseGenericArg(arm, wrap); ok {
				matchedContainer = true
				if c.containsEcsGpuResource(el, match, active, memo) {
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
				if c.containsEcsGpuResource(k, match, active, memo) || c.containsEcsGpuResource(v, match, active, memo) {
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
				if c.containsEcsGpuResource(el, match, active, memo) {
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
				if c.containsEcsGpuResource(f.Type, match, active, memo) {
					armRes = true
					break
				}
			}
			if !armRes {
				if ov := c.structLitOpenVal[td.ID]; ov != "" && c.containsEcsGpuResource(ov, match, active, memo) {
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

func (c *Checker) isEcsGpuResourceInContainer(ty string, match func(string) bool, memo map[string]bool) bool {
	if ty == "" {
		return false
	}
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if match(arm) {
			continue
		}
		if c.containsEcsGpuResource(arm, match, map[string]bool{}, memo) {
			return true
		}
	}
	return false
}

func (c *Checker) checkFunctionEcsGpuResourceEscapes(
	hf *schema.Function,
	lex *hirLexicalMap,
	transitiveCaptures map[string][]schema.Capture,
	hasCmd func(string) bool,
	hasShared func(string) bool,
	emitCmdEscape func(msg string, sp schema.Span),
	emitSharedEscape func(msg string, sp schema.Span),
) {
	cmdKeys := map[string]bool{}
	sharedKeys := map[string]bool{}
	cmdNames := map[string]bool{}
	sharedNames := map[string]bool{}

	for _, p := range hf.Params {
		if hasCmd(p.Type) {
			cmdKeys[p.Name] = true
			cmdNames[p.Name] = true
		}
		if hasShared(p.Type) {
			sharedKeys[p.Name] = true
			sharedNames[p.Name] = true
		}
	}
	for _, cv := range hf.Captures {
		if hasCmd(cv.Type) {
			cmdKeys[cv.Name] = true
			cmdNames[cv.Name] = true
		}
		if hasShared(cv.Type) {
			sharedKeys[cv.Name] = true
			sharedNames[cv.Name] = true
		}
	}

	exprKey := func(e *schema.Expr) string {
		if e == nil {
			return ""
		}
		if k := lex.exprKey[e]; k != "" {
			return k
		}
		if e.Kind == "local" || e.Kind == "env_var" {
			return e.Name
		}
		return ""
	}

	// Pre-pass: collect local variable aliases of CommandBuffer and WorkgroupShared to handle loop/branch reassignments cleanly.
	var evalTaint func(e *schema.Expr) (isCmd bool, isShared bool)
	evalTaint = func(e *schema.Expr) (bool, bool) {
		if e == nil {
			return false, false
		}
		ic := hasCmd(e.Type)
		is := hasShared(e.Type) || e.Kind == "gpu_shared"
		switch e.Kind {
		case "local", "env_var":
			k := exprKey(e)
			if cmdKeys[k] {
				ic = true
			}
			if sharedKeys[k] {
				is = true
			}
		case "cast", "non_null":
			lc, ls := evalTaint(e.Left)
			ic = ic || lc
			is = is || ls
		case "ternary":
			tc, ts := evalTaint(e.Then)
			ec, es := evalTaint(e.Else)
			ic = ic || tc || ec
			is = is || ts || es
		case "nullish":
			lc, ls := evalTaint(e.Left)
			rc, rs := evalTaint(e.Right)
			ic = ic || lc || rc
			is = is || ls || rs
		case "seq":
			if len(e.Args) > 0 {
				lc, ls := evalTaint(e.Args[len(e.Args)-1])
				ic = ic || lc
				is = is || ls
			}
		}
		return ic, is
	}

	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Expr != nil {
				k := lex.stmtKey[st]
				if k == "" {
					k = st.Name
				}
				ic, is := evalTaint(st.Expr)
				if ic && !cmdKeys[k] {
					cmdKeys[k] = true
					cmdNames[st.Name] = true
					changed = true
				}
				if is && !sharedKeys[k] {
					sharedKeys[k] = true
					sharedNames[st.Name] = true
					changed = true
				}
			}
		}, func(e *schema.Expr) {
			if e.Kind == "assign" && e.Left != nil && e.Right != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) {
				k := exprKey(e.Left)
				ic, is := evalTaint(e.Right)
				if ic && k != "" && !cmdKeys[k] {
					cmdKeys[k] = true
					cmdNames[e.Left.Name] = true
					changed = true
				}
				if is && k != "" && !sharedKeys[k] {
					sharedKeys[k] = true
					sharedNames[e.Left.Name] = true
					changed = true
				}
			}
		})
		if !changed {
			break
		}
	}

	checkNotEscaping := func(e *schema.Expr, context string) {
		if e == nil {
			return
		}
		ic, is := evalTaint(e)
		sp := e.Span
		if sp.File == "" {
			sp = hf.Span
		}
		if ic {
			emitCmdEscape(fmt.Sprintf("CommandBuffer handle cannot escape via %s in '%s'", context, hf.Name), sp)
		}
		if is {
			emitSharedEscape(fmt.Sprintf("WorkgroupShared buffer cannot escape via %s in '%s'", context, hf.Name), sp)
		}
	}

	var checkExpr func(e *schema.Expr, allowCmd bool, allowShared bool)
	checkExpr = func(e *schema.Expr, allowCmd bool, allowShared bool) {
		if e == nil {
			return
		}
		sp := e.Span
		if sp.File == "" {
			sp = hf.Span
		}
		switch e.Kind {
		case "local", "env_var":
			ic, is := evalTaint(e)
			if ic && !allowCmd {
				emitCmdEscape(fmt.Sprintf("CommandBuffer handle '%s' cannot escape direct command invocation inside @system '%s'", e.Name, hf.Name), sp)
			}
			if is && !allowShared {
				emitSharedEscape(fmt.Sprintf("WorkgroupShared buffer '%s' cannot escape element/atomic access inside @gpu_kernel '%s'", e.Name, hf.Name), sp)
			}
			return
		case "gpu_shared":
			if !allowShared {
				emitSharedEscape(fmt.Sprintf("declareWorkgroupShared buffer cannot escape local binding or element/atomic access in '%s'", hf.Name), sp)
			}
			return
		case "ecs_cmd":
			// Whitelist: receiver is the CommandBuffer; arguments must NOT be CommandBuffer or WorkgroupShared.
			checkExpr(e.Receiver, true, false)
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			return
		case "gpu_atomic":
			// Whitelist: receiver may be WorkgroupShared<T> or StorageBuffer<T>; args must NOT escape resources.
			checkExpr(e.Receiver, false, true)
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			return
		case "elem_get":
			checkExpr(e.Receiver, false, true)
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			return
		case "elem_set":
			checkExpr(e.Receiver, false, true)
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			checkExpr(e.Right, false, false)
			return
		case "arr_op":
			if e.Op == "length" {
				checkExpr(e.Receiver, false, true)
			} else {
				checkExpr(e.Receiver, false, false)
			}
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			return
		case "assign":
			if e.Left != nil {
				switch e.Left.Kind {
				case "local":
					ic, is := evalTaint(e.Right)
					if ic && e.Left.Type != "" && !hasCmd(e.Left.Type) {
						emitCmdEscape(fmt.Sprintf("CommandBuffer cannot be assigned to non-CommandBuffer local '%s' (type '%s') in '%s'", e.Left.Name, e.Left.Type, hf.Name), sp)
					}
					if is && e.Left.Type != "" && !hasShared(e.Left.Type) {
						emitSharedEscape(fmt.Sprintf("WorkgroupShared cannot be assigned to non-WorkgroupShared local '%s' (type '%s') in '%s'", e.Left.Name, e.Left.Type, hf.Name), sp)
					}
					checkExpr(e.Right, true, true)
					return
				case "env_var":
					if e.Left.EnvDepth == 0 {
						ic, is := evalTaint(e.Right)
						if ic && e.Left.Type != "" && !hasCmd(e.Left.Type) {
							emitCmdEscape(fmt.Sprintf("CommandBuffer cannot be assigned to non-CommandBuffer local '%s' (type '%s') in '%s'", e.Left.Name, e.Left.Type, hf.Name), sp)
						}
						if is && e.Left.Type != "" && !hasShared(e.Left.Type) {
							emitSharedEscape(fmt.Sprintf("WorkgroupShared cannot be assigned to non-WorkgroupShared local '%s' (type '%s') in '%s'", e.Left.Name, e.Left.Type, hf.Name), sp)
						}
						checkExpr(e.Right, true, true)
						return
					}
					checkNotEscaping(e.Right, "assignment to outer captured variable '"+e.Left.Name+"'")
					checkExpr(e.Right, false, false)
					return
				case "global":
					checkNotEscaping(e.Right, "assignment to global '"+e.Left.Name+"'")
					checkExpr(e.Right, false, false)
					return
				}
			}
			checkExpr(e.Left, false, false)
			checkExpr(e.Right, false, false)
			return
		case "cast":
			ic, is := evalTaint(e.Left)
			if ic && !types.CommandBufferTypeHasAny(e.Type) {
				emitCmdEscape(fmt.Sprintf("CommandBuffer cannot be cast to non-CommandBuffer type '%s' in '%s'", e.Type, hf.Name), sp)
				return
			}
			if is && !types.WorkgroupSharedTypeHasAny(e.Type) {
				emitSharedEscape(fmt.Sprintf("WorkgroupShared cannot be cast to non-WorkgroupShared type '%s' in '%s'", e.Type, hf.Name), sp)
				return
			}
			checkExpr(e.Left, allowCmd, allowShared)
			return
		case "non_null":
			checkExpr(e.Left, allowCmd, allowShared)
			return
		case "ternary":
			checkExpr(e.Cond, false, false)
			checkExpr(e.Then, allowCmd, allowShared)
			checkExpr(e.Else, allowCmd, allowShared)
			return
		case "nullish":
			checkExpr(e.Left, allowCmd, allowShared)
			checkExpr(e.Right, allowCmd, allowShared)
			return
		case "closure":
			if e.Target != "" {
				for _, cv := range transitiveCaptures[e.Target] {
					if cmdNames[cv.Name] || hasCmd(cv.Type) {
						emitCmdEscape(fmt.Sprintf("closure cannot capture non-escaping CommandBuffer '%s' in '%s'", cv.Name, hf.Name), sp)
					}
					if sharedNames[cv.Name] || hasShared(cv.Type) {
						emitSharedEscape(fmt.Sprintf("closure cannot capture non-escaping WorkgroupShared '%s' in '%s'", cv.Name, hf.Name), sp)
					}
				}
			}
			return
		case "call":
			if e.Target != "" {
				for _, cv := range transitiveCaptures[e.Target] {
					if cmdNames[cv.Name] || hasCmd(cv.Type) {
						emitCmdEscape(fmt.Sprintf("nested function '%s' cannot capture non-escaping CommandBuffer '%s' in '%s'", e.Name, cv.Name, hf.Name), sp)
					}
					if sharedNames[cv.Name] || hasShared(cv.Type) {
						emitSharedEscape(fmt.Sprintf("nested function '%s' cannot capture non-escaping WorkgroupShared '%s' in '%s'", e.Name, cv.Name, hf.Name), sp)
					}
				}
			}
			checkExpr(e.Receiver, false, false)
			for _, a := range e.Args {
				checkExpr(a, false, false)
			}
			return
		}

		checkExpr(e.Left, false, false)
		checkExpr(e.Right, false, false)
		checkExpr(e.Cond, false, false)
		checkExpr(e.Then, false, false)
		checkExpr(e.Else, false, false)
		checkExpr(e.Receiver, false, false)
		for _, a := range e.Args {
			checkExpr(a, false, false)
		}
		for _, p := range e.Props {
			checkExpr(p.Value, false, false)
		}
	}

	var checkStmts func(stmts []schema.Stmt)
	var checkStmt func(st *schema.Stmt)
	checkStmts = func(stmts []schema.Stmt) {
		for i := range stmts {
			checkStmt(&stmts[i])
		}
	}
	checkStmt = func(st *schema.Stmt) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "var":
			if st.Expr != nil {
				ic, is := evalTaint(st.Expr)
				if ic && st.Type != "" && !hasCmd(st.Type) {
					emitCmdEscape(fmt.Sprintf("CommandBuffer cannot be assigned to non-CommandBuffer local '%s' (type '%s') in '%s'", st.Name, st.Type, hf.Name), st.Span)
				}
				if is && st.Type != "" && !hasShared(st.Type) {
					emitSharedEscape(fmt.Sprintf("WorkgroupShared cannot be assigned to non-WorkgroupShared local '%s' (type '%s') in '%s'", st.Name, st.Type, hf.Name), st.Span)
				}
			}
			checkExpr(st.Expr, true, true)
		case "return":
			checkNotEscaping(st.Expr, "return statement")
			checkExpr(st.Expr, false, false)
		case "throw":
			checkNotEscaping(st.Expr, "throw statement")
			checkExpr(st.Expr, false, false)
		case "expr":
			checkExpr(st.Expr, false, false)
		case "if":
			checkExpr(st.Cond, false, false)
			checkStmts(st.Then)
			checkStmts(st.Else)
		case "while", "do_while":
			checkExpr(st.Cond, false, false)
			checkStmts(st.Body)
		case "for":
			if st.Init != nil {
				checkStmt(st.Init)
			}
			checkExpr(st.Cond, false, false)
			checkExpr(st.Update, false, false)
			checkStmts(st.Body)
		case "for_of", "ecs_for_query":
			checkExpr(st.Expr, false, false)
			checkStmts(st.Body)
		case "switch":
			checkExpr(st.Expr, false, false)
			for i := range st.Cases {
				checkExpr(st.Cases[i].Test, false, false)
				checkStmts(st.Cases[i].Body)
			}
		case "try":
			checkStmts(st.Body)
			if st.HasCatch {
				checkStmts(st.CatchBody)
			}
			checkStmts(st.Finally)
		case "block", "labeled", "scratch_scope":
			checkStmts(st.Body)
		}
	}
	checkStmts(hf.Body)
}
