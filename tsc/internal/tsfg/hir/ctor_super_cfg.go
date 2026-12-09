// SPDX-License-Identifier: Apache-2.0
// Derived class constructor `super()` dominance and CFG validation.
package hir

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

type superCtorState struct {
	can0 bool
	can1 bool
}

func mergeSuperCtorState(a, b superCtorState) superCtorState {
	return superCtorState{can0: a.can0 || b.can0, can1: a.can1 || b.can1}
}

func (s superCtorState) reachable() bool {
	return s.can0 || s.can1
}

type superCtorFlowTarget struct {
	label    string
	isLoop   bool
	brkState superCtorState
	cntState superCtorState
}

// validateDerivedCtorSuperCFG verifies that an explicit derived class constructor
// calls super() exactly once on every normal execution path (no missing/partial
// super() on fallthrough or return, no duplicate super(), and no super() inside loops).
func (c *hirCompiler) validateDerivedCtorSuperCFG(stmts []schema.Stmt, td *schema.TypeDecl, sf *ast.SourceFile, ctorNode *ast.Node) {
	if td == nil || td.BaseClass == "" {
		return
	}
	dupReported := false
	preSuperThisReported := false
	missingRetReported := false
	var targets []*superCtorFlowTarget
	var retState superCtorState
	thisClosureVars := map[string]bool{}
	varClosureFnIDs := map[string][]string{}
	freshLocalContainers := map[string]bool{}
	escapedCaptureVars := map[string]bool{}
	directAliasEdges := map[string][]string{}
	containsEdges := map[string][]string{}
	containedInEdges := map[string][]string{}
	branchDepth := 0

	addEdge := func(m map[string][]string, a, b string) {
		if a == "" || b == "" || a == b {
			return
		}
		if !slices.Contains(m[a], b) {
			m[a] = append(m[a], b)
		}
	}
	linkDirectAlias := func(a, b string) {
		addEdge(directAliasEdges, a, b)
		addEdge(directAliasEdges, b, a)
	}
	linkContains := func(outer, inner string) {
		addEdge(containsEdges, outer, inner)
		addEdge(containedInEdges, inner, outer)
	}
	allContainedInAliasComp := func(start string) []string {
		if start == "" {
			return nil
		}
		visited := map[string]bool{start: true}
		queue := []string{start}
		seenCh := map[string]bool{}
		var out []string
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			for _, ch := range containsEdges[v] {
				if !seenCh[ch] {
					seenCh[ch] = true
					out = append(out, ch)
				}
			}
			for _, nb := range directAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
		return out
	}

	var rootReceiverLocal func(e *schema.Expr) string
	rootReceiverLocal = func(e *schema.Expr) string {
		for e != nil {
			switch e.Kind {
			case "local":
				return e.Name
			case "env_var":
				if e.EnvDepth == 0 {
					return e.Name
				}
				return ""
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				e = e.Receiver
			case "cast", "non_null":
				e = e.Left
			default:
				return ""
			}
		}
		return ""
	}

	var collectContainedLocals func(e *schema.Expr, out *[]string, depth int)
	collectContainedLocals = func(e *schema.Expr, out *[]string, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "local":
			*out = append(*out, e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				*out = append(*out, e.Name)
			}
		case "cast", "non_null", "spread":
			collectContainedLocals(e.Left, out, depth+1)
		case "ternary":
			collectContainedLocals(e.Then, out, depth+1)
			collectContainedLocals(e.Else, out, depth+1)
		case "nullish":
			collectContainedLocals(e.Left, out, depth+1)
			collectContainedLocals(e.Right, out, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectContainedLocals(e.Left, out, depth+1)
				collectContainedLocals(e.Right, out, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				collectContainedLocals(e.Args[len(e.Args)-1], out, depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				collectContainedLocals(a, out, depth+1)
			}
		case "object_lit":
			for _, p := range e.Props {
				collectContainedLocals(p.Value, out, depth+1)
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			collectContainedLocals(e.Receiver, out, depth+1)
		case "arr_op", "map_op", "set_op":
			collectContainedLocals(e.Receiver, out, depth+1)
			for _, a := range e.Args {
				collectContainedLocals(a, out, depth+1)
			}
		}
	}

	var linkFromRHS func(dst string, e *schema.Expr, isMutStore bool, depth int)
	linkFromRHS = func(dst string, e *schema.Expr, isMutStore bool, depth int) {
		if dst == "" || e == nil || depth > 12 {
			return
		}
		if isMutStore {
			var locals []string
			collectContainedLocals(e, &locals, 0)
			for _, ch := range locals {
				linkContains(dst, ch)
			}
			return
		}
		switch e.Kind {
		case "local":
			linkDirectAlias(dst, e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				linkDirectAlias(dst, e.Name)
			}
		case "cast", "non_null":
			linkFromRHS(dst, e.Left, false, depth+1)
		case "ternary":
			linkFromRHS(dst, e.Then, false, depth+1)
			linkFromRHS(dst, e.Else, false, depth+1)
		case "nullish":
			linkFromRHS(dst, e.Left, false, depth+1)
			linkFromRHS(dst, e.Right, false, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				linkFromRHS(dst, e.Left, false, depth+1)
				linkFromRHS(dst, e.Right, false, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				linkFromRHS(dst, e.Args[len(e.Args)-1], false, depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				var locals []string
				collectContainedLocals(a, &locals, 0)
				for _, ch := range locals {
					linkContains(dst, ch)
				}
			}
		case "object_lit":
			for _, p := range e.Props {
				var locals []string
				collectContainedLocals(p.Value, &locals, 0)
				for _, ch := range locals {
					linkContains(dst, ch)
				}
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" {
				linkContains(recvVar, dst)
				for _, ch := range allContainedInAliasComp(recvVar) {
					linkDirectAlias(dst, ch)
				}
			}
		case "arr_op", "map_op", "set_op":
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" {
				switch e.Op {
				case "slice", "concat", "filter", "reverse", "splice", "toReversed", "toSorted", "toSpliced", "with", "flat", "map":
					for _, ch := range allContainedInAliasComp(recvVar) {
						linkContains(dst, ch)
					}
					for _, a := range e.Args {
						var locals []string
						collectContainedLocals(a, &locals, 0)
						for _, ch := range locals {
							linkContains(dst, ch)
						}
					}
				default:
					linkContains(recvVar, dst)
					for _, ch := range allContainedInAliasComp(recvVar) {
						linkDirectAlias(dst, ch)
					}
				}
			}
		}
	}

	var deleteFreshComponent func(start string)
	var markClosureCapturesEscaped func(fnID string, seen map[string]bool)
	markClosureCapturesEscaped = func(fnID string, seen map[string]bool) {
		if fnID == "" || seen[fnID] {
			return
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return
		}
		for _, capSlot := range fn.Captures {
			if capSlot.Name == "" || capSlot.Name == "this" {
				continue
			}
			escapedCaptureVars[capSlot.Name] = true
			deleteFreshComponent(capSlot.Name)
			for _, cid := range varClosureFnIDs[capSlot.Name] {
				markClosureCapturesEscaped(cid, seen)
			}
		}
		schema.WalkStmts(fn.Body, nil, func(ex *schema.Expr) {
			if ex == nil {
				return
			}
			if (ex.Kind == "closure" || ex.Kind == "call") && ex.Target != "" {
				markClosureCapturesEscaped(ex.Target, seen)
			}
		})
	}

	deleteFreshComponent = func(start string) {
		if start == "" {
			return
		}
		visited := map[string]bool{start: true}
		queue := []string{start}
		seenFns := map[string]bool{}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			delete(freshLocalContainers, v)
			for _, cid := range varClosureFnIDs[v] {
				markClosureCapturesEscaped(cid, seenFns)
			}
			for _, nb := range directAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
			for _, ch := range containsEdges[v] {
				if !visited[ch] {
					visited[ch] = true
					queue = append(queue, ch)
				}
			}
			for _, parent := range containedInEdges[v] {
				if !visited[parent] {
					visited[parent] = true
					queue = append(queue, parent)
				}
			}
		}
	}

	var isFreshLocalContainerExpr func(e *schema.Expr, depth int) bool
	isFreshLocalContainerExpr = func(e *schema.Expr, depth int) bool {
		if e == nil || depth > 12 {
			return false
		}
		switch e.Kind {
		case "array_lit", "tuple_lit", "object_lit":
			return true
		case "new":
			return strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")
		case "local":
			return freshLocalContainers[e.Name]
		case "env_var":
			return e.EnvDepth == 0 && freshLocalContainers[e.Name]
		case "cast", "non_null":
			return isFreshLocalContainerExpr(e.Left, depth+1)
		case "seq":
			if len(e.Args) > 0 {
				return isFreshLocalContainerExpr(e.Args[len(e.Args)-1], depth+1)
			}
		case "ternary":
			return isFreshLocalContainerExpr(e.Then, depth+1) && isFreshLocalContainerExpr(e.Else, depth+1)
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			return isFreshLocalContainerExpr(e.Receiver, depth+1)
		case "arr_op":
			switch e.Op {
			case "slice", "concat", "filter", "reverse", "toReversed", "toSorted", "toSpliced", "with", "flat":
				return true
			case "pop", "shift", "at", "find", "splice":
				return isFreshLocalContainerExpr(e.Receiver, depth+1)
			}
		case "map_op":
			if e.Op == "get" {
				return isFreshLocalContainerExpr(e.Receiver, depth+1)
			}
		}
		return false
	}

	var markContainersEscaped func(e *schema.Expr, depth int)
	markContainersEscaped = func(e *schema.Expr, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "closure":
			markClosureCapturesEscaped(e.Target, map[string]bool{})
		case "local":
			deleteFreshComponent(e.Name)
		case "env_var":
			if e.EnvDepth == 0 {
				deleteFreshComponent(e.Name)
			}
		case "cast", "non_null", "spread":
			markContainersEscaped(e.Left, depth+1)
		case "ternary":
			markContainersEscaped(e.Then, depth+1)
			markContainersEscaped(e.Else, depth+1)
		case "nullish":
			markContainersEscaped(e.Left, depth+1)
			markContainersEscaped(e.Right, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				markContainersEscaped(e.Left, depth+1)
				markContainersEscaped(e.Right, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				markContainersEscaped(e.Args[len(e.Args)-1], depth+1)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		case "object_lit":
			for _, p := range e.Props {
				markContainersEscaped(p.Value, depth+1)
			}
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			markContainersEscaped(e.Receiver, depth+1)
		case "arr_op", "map_op", "set_op":
			markContainersEscaped(e.Receiver, depth+1)
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if e.Target != "" {
				markClosureCapturesEscaped(e.Target, map[string]bool{})
			}
			markContainersEscaped(e.Left, depth+1)
			markContainersEscaped(e.Receiver, depth+1)
			for _, a := range e.Args {
				markContainersEscaped(a, depth+1)
			}
		}
	}

	var collectExprClosureIDs func(e *schema.Expr, out *[]string)
	var collectFnBodyClosures func(fnID string, out *[]string, seen map[string]bool)
	collectFnBodyClosures = func(fnID string, out *[]string, seen map[string]bool) {
		if fnID == "" || seen[fnID] {
			return
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return
		}
		schema.WalkStmts(fn.Body, nil, func(ex *schema.Expr) {
			if ex == nil {
				return
			}
			if ex.Kind == "closure" && ex.Target != "" {
				if !slices.Contains(*out, ex.Target) {
					*out = append(*out, ex.Target)
				}
				collectFnBodyClosures(ex.Target, out, seen)
			} else if ex.Kind == "call" && ex.Target != "" {
				collectFnBodyClosures(ex.Target, out, seen)
			}
		})
	}
	collectExprClosureIDs = func(e *schema.Expr, out *[]string) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "closure":
			if e.Target != "" {
				*out = append(*out, e.Target)
			}
		case "local", "env_var":
			if ids := varClosureFnIDs[e.Name]; len(ids) > 0 {
				*out = append(*out, ids...)
			}
		case "ternary":
			collectExprClosureIDs(e.Then, out)
			collectExprClosureIDs(e.Else, out)
		case "seq":
			if len(e.Args) > 0 {
				collectExprClosureIDs(e.Args[len(e.Args)-1], out)
			}
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectExprClosureIDs(e.Left, out)
				collectExprClosureIDs(e.Right, out)
			}
		case "nullish":
			collectExprClosureIDs(e.Left, out)
			collectExprClosureIDs(e.Right, out)
		case "cast", "non_null", "spread":
			collectExprClosureIDs(e.Left, out)
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			collectExprClosureIDs(e.Receiver, out)
		case "arr_op", "map_op", "set_op":
			if prelude.ScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return
			}
			collectExprClosureIDs(e.Receiver, out)
			for _, a := range e.Args {
				collectExprClosureIDs(a, out)
			}
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				collectExprClosureIDs(a, out)
			}
		case "object_lit":
			for _, p := range e.Props {
				collectExprClosureIDs(p.Value, out)
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if prelude.ScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return
			}
			seen := map[string]bool{}
			if e.Target != "" {
				collectFnBodyClosures(e.Target, out, seen)
			}
			var callees []string
			collectExprClosureIDs(e.Left, &callees)
			collectExprClosureIDs(e.Receiver, &callees)
			for _, cid := range callees {
				collectFnBodyClosures(cid, out, seen)
			}
		}
	}

	var closureUsesThis func(fnID string, seen map[string]bool) bool
	closureUsesThis = func(fnID string, seen map[string]bool) bool {
		if fnID == "" || seen[fnID] {
			return false
		}
		seen[fnID] = true
		fn := c.fnByID[fnID]
		if fn == nil {
			return false
		}
		for _, cap := range fn.Captures {
			if cap.Name == "this" || thisClosureVars[cap.Name] {
				return true
			}
			for _, cid := range varClosureFnIDs[cap.Name] {
				if closureUsesThis(cid, seen) {
					return true
				}
			}
		}
		used := false
		schema.WalkStmts(fn.Body, nil, func(ex *schema.Expr) {
			if used || ex == nil {
				return
			}
			if ex.Kind == "this" {
				used = true
				return
			}
			if ex.Kind == "local" || ex.Kind == "env_var" {
				if thisClosureVars[ex.Name] {
					used = true
					return
				}
				for _, cid := range varClosureFnIDs[ex.Name] {
					if closureUsesThis(cid, seen) {
						used = true
						return
					}
				}
			}
			if (ex.Kind == "closure" || ex.Kind == "call") && ex.Target != "" && closureUsesThis(ex.Target, seen) {
				used = true
			}
		})
		return used
	}

	var exprHoldsThisClosure func(e *schema.Expr) bool
	exprHoldsThisClosure = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "closure":
			return closureUsesThis(e.Target, map[string]bool{})
		case "local", "env_var":
			if thisClosureVars[e.Name] {
				return true
			}
			for _, cid := range varClosureFnIDs[e.Name] {
				if closureUsesThis(cid, map[string]bool{}) {
					return true
				}
			}
			return false
		case "prop_get", "elem_get", "opt_prop", "opt_elem":
			if prelude.ScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			return exprHoldsThisClosure(e.Receiver)
		case "arr_op", "map_op", "set_op":
			if prelude.ScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			if exprHoldsThisClosure(e.Receiver) {
				return true
			}
			for _, a := range e.Args {
				if exprHoldsThisClosure(a) {
					return true
				}
			}
			return false
		case "ternary":
			return exprHoldsThisClosure(e.Then) || exprHoldsThisClosure(e.Else)
		case "seq":
			if len(e.Args) > 0 {
				return exprHoldsThisClosure(e.Args[len(e.Args)-1])
			}
			return false
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Right)
			}
		case "nullish":
			return exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Right)
		case "cast", "non_null", "spread":
			return exprHoldsThisClosure(e.Left)
		case "array_lit", "tuple_lit":
			for _, a := range e.Args {
				if exprHoldsThisClosure(a) {
					return true
				}
			}
		case "object_lit":
			for _, p := range e.Props {
				if exprHoldsThisClosure(p.Value) {
					return true
				}
			}
		case "call", "call_indirect", "method_call", "opt_call", "new":
			if prelude.ScalarTypes[e.Type] || e.Type == "string" || e.Type == "void" || e.Type == "null" || e.Type == "undefined" {
				return false
			}
			if e.Target != "" && closureUsesThis(e.Target, map[string]bool{}) {
				return true
			}
			if exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Receiver) {
				return true
			}
		}
		return false
	}

	recordVarClosure := func(varName string, rhs *schema.Expr, propagateToAliases bool) {
		if varName == "" || rhs == nil {
			return
		}
		var ids []string
		collectExprClosureIDs(rhs, &ids)
		holds := exprHoldsThisClosure(rhs)
		if len(ids) == 0 && !holds {
			return
		}
		visited := map[string]bool{varName: true}
		queue := []string{varName}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			for _, id := range ids {
				if !slices.Contains(varClosureFnIDs[v], id) {
					varClosureFnIDs[v] = append(varClosureFnIDs[v], id)
				}
			}
			if holds {
				thisClosureVars[v] = true
			}
			if propagateToAliases {
				for _, nb := range directAliasEdges[v] {
					if !visited[nb] {
						visited[nb] = true
						queue = append(queue, nb)
					}
				}
				for _, parent := range containedInEdges[v] {
					if !visited[parent] {
						visited[parent] = true
						queue = append(queue, parent)
					}
				}
			}
		}
	}

	reportPreSuperThis := func(sp schema.Span, msg string) {
		if preSuperThisReported {
			return
		}
		preSuperThisReported = true
		c.appendDiag(schema.Diagnostic{
			Code:     "r01-ctor-super",
			RuleID:   "r01-classes",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	reportDup := func(sp schema.Span, inLoop bool) {
		if dupReported {
			return
		}
		dupReported = true
		msg := fmt.Sprintf("derived class '%s' constructor may call super() more than once", td.Name)
		if inLoop {
			msg = fmt.Sprintf("derived class '%s' constructor may call super() multiple times inside a loop", td.Name)
		}
		c.appendDiag(schema.Diagnostic{
			Code:     "r01-ctor-super",
			RuleID:   "r01-classes",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	var evalExpr func(e *schema.Expr, in superCtorState, emit bool, inLoop bool) superCtorState
	evalExpr = func(e *schema.Expr, in superCtorState, emit bool, inLoop bool) superCtorState {
		if e == nil || !in.reachable() {
			return in
		}
		switch e.Kind {
		case "closure":
			return in
		case "this":
			if in.can0 && emit {
				reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot access 'this' before super() completes", td.Name))
			}
			return in
		case "super_ctor":
			cur := in
			for i, a := range e.Args {
				// First synthetic arg of `super_ctor` is `this` receiver; only check explicit user args!
				if i == 0 && a != nil && a.Kind == "this" {
					continue
				}
				cur = evalExpr(a, cur, emit, inLoop)
				markContainersEscaped(a, 0)
				if cur.can0 && emit && exprHoldsThisClosure(a) {
					reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to super() before super() completes", td.Name))
				}
			}
			if cur.can1 && emit {
				reportDup(e.Span, inLoop)
			}
			return superCtorState{can0: false, can1: cur.can0 || cur.can1}
		case "call_indirect", "call", "method_call", "opt_call", "new":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			cur = evalExpr(e.Left, cur, emit, inLoop)
			if cur.can0 && emit && (exprHoldsThisClosure(e.Left) || exprHoldsThisClosure(e.Receiver) || (e.Target != "" && closureUsesThis(e.Target, map[string]bool{}))) {
				reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot invoke a 'this'-capturing closure before super() completes", td.Name))
			}
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
				markContainersEscaped(a, 0)
				if cur.can0 && emit && exprHoldsThisClosure(a) {
					reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to a call before super() completes", td.Name))
				}
			}
			return cur
		case "assign":
			cur := evalExpr(e.Left, in, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			if lhsVar := rootReceiverLocal(e.Left); lhsVar != "" {
				if e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) {
					if branchDepth == 0 && isFreshLocalContainerExpr(e.Right, 0) && !escapedCaptureVars[lhsVar] {
						freshLocalContainers[lhsVar] = true
						linkFromRHS(lhsVar, e.Right, false, 0)
					} else {
						delete(freshLocalContainers, lhsVar)
						linkFromRHS(lhsVar, e.Right, false, 0)
					}
					recordVarClosure(lhsVar, e.Right, false)
					if escapedCaptureVars[lhsVar] {
						markContainersEscaped(e.Right, 0)
						if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
							reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot assign a 'this'-capturing closure to escaped captured variable '%s' before super() completes", td.Name, lhsVar))
						}
					}
				} else if freshLocalContainers[lhsVar] {
					linkFromRHS(lhsVar, e.Right, true, 0)
					recordVarClosure(lhsVar, e.Right, true)
				} else {
					markContainersEscaped(e.Right, 0)
					if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
						reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			} else {
				markContainersEscaped(e.Right, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external binding before super() completes", td.Name))
				}
			}
			return cur
		case "prop_set":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" && freshLocalContainers[recvVar] {
				linkFromRHS(recvVar, e.Right, true, 0)
				recordVarClosure(recvVar, e.Right, true)
			} else {
				markContainersEscaped(e.Right, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Right) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external object before super() completes", td.Name))
				}
			}
			return cur
		case "elem_set":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
			}
			if len(e.Args) > 0 {
				val := e.Args[len(e.Args)-1]
				if recvVar := rootReceiverLocal(e.Receiver); recvVar != "" && freshLocalContainers[recvVar] {
					linkFromRHS(recvVar, val, true, 0)
					recordVarClosure(recvVar, val, true)
				} else {
					markContainersEscaped(val, 0)
					if cur.can0 && emit && exprHoldsThisClosure(val) {
						reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			}
			return cur
		case "arr_op", "map_op", "set_op":
			cur := evalExpr(e.Receiver, in, emit, inLoop)
			invokesCb := (e.Kind == "arr_op" && (e.Op == "forEach" || e.Op == "map" || e.Op == "filter" || e.Op == "some" || e.Op == "every" || e.Op == "find" || e.Op == "findIndex" || e.Op == "reduce" || e.Op == "reduceRight" || e.Op == "sort" || e.Op == "flatMap")) ||
				((e.Kind == "map_op" || e.Kind == "set_op") && e.Op == "forEach")
			recvVar := rootReceiverLocal(e.Receiver)
			isFreshRecv := recvVar != "" && freshLocalContainers[recvVar]
			if invokesCb {
				markContainersEscaped(e.Receiver, 0)
				if cur.can0 && emit && exprHoldsThisClosure(e.Receiver) {
					reportPreSuperThis(e.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to '%s' before super() completes", td.Name, e.Op))
				}
			}
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
				if invokesCb {
					markContainersEscaped(a, 0)
					if cur.can0 && emit && exprHoldsThisClosure(a) {
						reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot pass a 'this'-capturing closure to '%s' before super() completes", td.Name, e.Op))
					}
				} else if isFreshRecv {
					linkFromRHS(recvVar, a, true, 0)
					recordVarClosure(recvVar, a, true)
				} else {
					markContainersEscaped(a, 0)
					if cur.can0 && emit && exprHoldsThisClosure(a) {
						reportPreSuperThis(a.Span, fmt.Sprintf("derived class '%s' constructor cannot store a 'this'-capturing closure into an external container before super() completes", td.Name))
					}
				}
			}
			return cur
		case "ternary":
			cur := evalExpr(e.Cond, in, emit, inLoop)
			t := evalExpr(e.Then, cur, emit, inLoop)
			f := evalExpr(e.Else, cur, emit, inLoop)
			return mergeSuperCtorState(t, f)
		case "binary":
			cur := evalExpr(e.Left, in, emit, inLoop)
			if e.Op == "&&" || e.Op == "||" {
				rhs := evalExpr(e.Right, cur, emit, inLoop)
				return mergeSuperCtorState(cur, rhs)
			}
			return evalExpr(e.Right, cur, emit, inLoop)
		case "nullish":
			cur := evalExpr(e.Left, in, emit, inLoop)
			rhs := evalExpr(e.Right, cur, emit, inLoop)
			return mergeSuperCtorState(cur, rhs)
		default:
			cur := in
			cur = evalExpr(e.Receiver, cur, emit, inLoop)
			cur = evalExpr(e.Left, cur, emit, inLoop)
			cur = evalExpr(e.Right, cur, emit, inLoop)
			cur = evalExpr(e.Cond, cur, emit, inLoop)
			cur = evalExpr(e.Then, cur, emit, inLoop)
			cur = evalExpr(e.Else, cur, emit, inLoop)
			for _, a := range e.Args {
				cur = evalExpr(a, cur, emit, inLoop)
			}
			for _, p := range e.Props {
				cur = evalExpr(p.Value, cur, emit, inLoop)
			}
			return cur
		}
	}

	var findBreakTarget func(label string) *superCtorFlowTarget
	findBreakTarget = func(label string) *superCtorFlowTarget {
		for i := len(targets) - 1; i >= 0; i-- {
			if label == "" || targets[i].label == label {
				return targets[i]
			}
		}
		return nil
	}
	var findContTarget func(label string) *superCtorFlowTarget
	findContTarget = func(label string) *superCtorFlowTarget {
		for i := len(targets) - 1; i >= 0; i-- {
			if !targets[i].isLoop {
				continue
			}
			if label == "" || targets[i].label == label {
				return targets[i]
			}
		}
		return nil
	}

	var walkStmts func(list []schema.Stmt, in superCtorState, emit bool, inLoop bool, tryThrown *superCtorState) superCtorState
	var walkStmt func(st schema.Stmt, in superCtorState, emit bool, inLoop bool, label string, tryThrown *superCtorState) superCtorState

	walkStmts = func(list []schema.Stmt, in superCtorState, emit bool, inLoop bool, tryThrown *superCtorState) superCtorState {
		cur := in
		for _, st := range list {
			if !cur.reachable() {
				break
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
			cur = walkStmt(st, cur, emit, inLoop, "", tryThrown)
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
		}
		return cur
	}

	walkStmt = func(st schema.Stmt, in superCtorState, emit bool, inLoop bool, label string, tryThrown *superCtorState) superCtorState {
		if !in.reachable() {
			return in
		}
		switch st.Kind {
		case "block":
			if label != "" {
				tgt := &superCtorFlowTarget{label: label, isLoop: false}
				targets = append(targets, tgt)
				out := walkStmts(st.Body, in, emit, inLoop, tryThrown)
				targets = targets[:len(targets)-1]
				return mergeSuperCtorState(out, tgt.brkState)
			}
			return walkStmts(st.Body, in, emit, inLoop, tryThrown)
		case "labeled":
			if len(st.Body) == 1 {
				switch st.Body[0].Kind {
				case "block", "switch", "while", "do_while", "for", "for_of", "ecs_for_query":
					return walkStmt(st.Body[0], in, emit, inLoop, st.Label, tryThrown)
				}
			}
			tgt := &superCtorFlowTarget{label: st.Label, isLoop: false}
			targets = append(targets, tgt)
			out := walkStmts(st.Body, in, emit, inLoop, tryThrown)
			targets = targets[:len(targets)-1]
			return mergeSuperCtorState(out, tgt.brkState)
		case "var":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			if st.Name != "" {
				if isFreshLocalContainerExpr(st.Expr, 0) {
					freshLocalContainers[st.Name] = true
				}
				linkFromRHS(st.Name, st.Expr, false, 0)
				recordVarClosure(st.Name, st.Expr, false)
			}
			return cur
		case "expr":
			return evalExpr(st.Expr, in, emit, inLoop)
		case "return":
			cur := in
			// Bare `return;` inside a constructor lowers to a synthetic `this` expression whose
			// evaluation happens AFTER enclosing `finally` blocks run (checked via `retState.can0`).
			if st.Expr != nil && !(st.Expr.Kind == "this" && st.Expr.Span == st.Span) {
				cur = evalExpr(st.Expr, in, emit, inLoop)
			}
			retState = mergeSuperCtorState(retState, cur)
			return superCtorState{}
		case "throw":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			markContainersEscaped(st.Expr, 0)
			if cur.can0 && emit && exprHoldsThisClosure(st.Expr) {
				reportPreSuperThis(st.Expr.Span, fmt.Sprintf("derived class '%s' constructor cannot throw a 'this'-capturing closure before super() completes", td.Name))
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, cur)
			}
			return superCtorState{}
		case "break":
			if tgt := findBreakTarget(st.Label); tgt != nil {
				tgt.brkState = mergeSuperCtorState(tgt.brkState, in)
			}
			return superCtorState{}
		case "continue":
			if tgt := findContTarget(st.Label); tgt != nil {
				tgt.cntState = mergeSuperCtorState(tgt.cntState, in)
			}
			return superCtorState{}
		case "if":
			cur := evalExpr(st.Cond, in, emit, inLoop)
			branchDepth++
			t := walkStmts(st.Then, cur, emit, inLoop, tryThrown)
			e := cur
			if len(st.Else) > 0 {
				e = walkStmts(st.Else, cur, emit, inLoop, tryThrown)
			}
			branchDepth--
			return mergeSuperCtorState(t, e)
		case "switch":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			tgt := &superCtorFlowTarget{label: label, isLoop: false}
			targets = append(targets, tgt)
			hasDefault := false
			fall := superCtorState{}
			condState := cur
			branchDepth++
			for _, sc := range st.Cases {
				if sc.Test == nil {
					hasDefault = true
				} else {
					condState = evalExpr(sc.Test, condState, emit, inLoop)
				}
				caseIn := mergeSuperCtorState(condState, fall)
				fall = walkStmts(sc.Body, caseIn, emit, inLoop, tryThrown)
			}
			branchDepth--
			targets = targets[:len(targets)-1]
			out := mergeSuperCtorState(fall, tgt.brkState)
			if !hasDefault {
				out = mergeSuperCtorState(out, condState)
			}
			return out
		case "while":
			afterCond := evalExpr(st.Cond, in, emit, inLoop)
			isConstTrue := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			if isConstFalse {
				return afterCond
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := afterCond
			exitCond := afterCond
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				back := mergeSuperCtorState(afterBody, tgt.cntState)
				backAfterCond := evalExpr(st.Cond, back, passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						back = mergeSuperCtorState(afterBody, tgt.cntState)
						evalExpr(st.Cond, back, true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "do_while":
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			isConstTrue := st.Cond != nil && st.Cond.Kind == "bool_lit" && st.Cond.BoolVal
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			if isConstFalse {
				afterBody := walkStmts(st.Body, in, emit, inLoop, tryThrown)
				afterCond := evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), emit, inLoop)
				targets = targets[:len(targets)-1]
				return mergeSuperCtorState(afterCond, tgt.brkState)
			}
			iterIn := in
			exitCond := superCtorState{}
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				backAfterCond := evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						evalExpr(st.Cond, mergeSuperCtorState(afterBody, tgt.cntState), true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "for":
			cur := in
			if st.Init != nil {
				cur = walkStmt(*st.Init, cur, emit, inLoop, "", tryThrown)
			}
			afterCond := evalExpr(st.Cond, cur, emit, inLoop)
			isConstTrue := st.Cond == nil || (st.Cond.Kind == "bool_lit" && st.Cond.BoolVal)
			isConstFalse := st.Cond != nil && st.Cond.Kind == "bool_lit" && !st.Cond.BoolVal
			if isConstFalse {
				return afterCond
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := afterCond
			exitCond := afterCond
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				back := evalExpr(st.Update, mergeSuperCtorState(afterBody, tgt.cntState), passEmit, true)
				backAfterCond := evalExpr(st.Cond, back, passEmit, true)
				exitCond = mergeSuperCtorState(exitCond, backAfterCond)
				nextIn := mergeSuperCtorState(iterIn, backAfterCond)
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						afterBody = walkStmts(st.Body, iterIn, true, true, tryThrown)
						back = evalExpr(st.Update, mergeSuperCtorState(afterBody, tgt.cntState), true, true)
						evalExpr(st.Cond, back, true, true)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			if isConstTrue {
				return tgt.brkState
			}
			return mergeSuperCtorState(exitCond, tgt.brkState)
		case "for_of", "ecs_for_query":
			cur := evalExpr(st.Expr, in, emit, inLoop)
			recvVar := rootReceiverLocal(st.Expr)
			isFreshIter := isFreshLocalContainerExpr(st.Expr, 0)
			if st.Name != "" {
				if isFreshIter {
					freshLocalContainers[st.Name] = true
				}
				if recvVar != "" {
					linkContains(recvVar, st.Name)
					for _, ch := range containsEdges[recvVar] {
						linkDirectAlias(st.Name, ch)
					}
				}
				recordVarClosure(st.Name, st.Expr, false)
			}
			for _, iv := range st.IterVars {
				if isFreshIter {
					freshLocalContainers[iv] = true
				}
				if recvVar != "" {
					linkContains(recvVar, iv)
					for _, ch := range containsEdges[recvVar] {
						linkDirectAlias(iv, ch)
					}
				}
				recordVarClosure(iv, st.Expr, false)
			}
			tgt := &superCtorFlowTarget{label: label, isLoop: true}
			targets = append(targets, tgt)
			iterIn := cur
			for pass := 0; pass < 3; pass++ {
				passEmit := emit && pass == 2
				tgt.cntState = superCtorState{}
				afterBody := walkStmts(st.Body, iterIn, passEmit, true, tryThrown)
				nextIn := mergeSuperCtorState(iterIn, mergeSuperCtorState(afterBody, tgt.cntState))
				if nextIn == iterIn && pass >= 1 {
					if emit && !passEmit {
						tgt.cntState = superCtorState{}
						walkStmts(st.Body, iterIn, true, true, tryThrown)
					}
					break
				}
				iterIn = nextIn
			}
			targets = targets[:len(targets)-1]
			return mergeSuperCtorState(iterIn, tgt.brkState)
		case "try":
			savedRet := retState
			retState = superCtorState{}
			hasFinally := len(st.Finally) > 0
			var savedBrks, savedCnts []superCtorState
			if hasFinally {
				savedBrks = make([]superCtorState, len(targets))
				savedCnts = make([]superCtorState, len(targets))
				for i, t := range targets {
					savedBrks[i] = t.brkState
					savedCnts[i] = t.cntState
					t.brkState = superCtorState{}
					t.cntState = superCtorState{}
				}
			}
			localTryThrown := in
			tryOut := walkStmts(st.Body, in, emit, inLoop, &localTryThrown)
			normalOut := tryOut
			uncaughtThrown := superCtorState{}
			if st.HasCatch {
				localCatchThrown := localTryThrown
				catchOut := walkStmts(st.CatchBody, localTryThrown, emit, inLoop, &localCatchThrown)
				normalOut = mergeSuperCtorState(normalOut, catchOut)
				uncaughtThrown = localCatchThrown
			} else {
				uncaughtThrown = localTryThrown
			}
			innerRet := retState
			retState = savedRet
			if hasFinally {
				innerBrks := make([]superCtorState, len(savedBrks))
				innerCnts := make([]superCtorState, len(savedCnts))
				for i := range savedBrks {
					innerBrks[i] = targets[i].brkState
					innerCnts[i] = targets[i].cntState
					targets[i].brkState = savedBrks[i]
					targets[i].cntState = savedCnts[i]
				}
				if innerRet.reachable() {
					finRet := walkStmts(st.Finally, innerRet, emit, inLoop, tryThrown)
					retState = mergeSuperCtorState(retState, finRet)
				}
				for i := range innerBrks {
					if innerBrks[i].reachable() {
						finBrk := walkStmts(st.Finally, innerBrks[i], emit, inLoop, tryThrown)
						targets[i].brkState = mergeSuperCtorState(targets[i].brkState, finBrk)
					}
					if innerCnts[i].reachable() {
						finCnt := walkStmts(st.Finally, innerCnts[i], emit, inLoop, tryThrown)
						targets[i].cntState = mergeSuperCtorState(targets[i].cntState, finCnt)
					}
				}
				if uncaughtThrown.reachable() {
					finThrow := walkStmts(st.Finally, uncaughtThrown, emit, inLoop, tryThrown)
					if tryThrown != nil {
						*tryThrown = mergeSuperCtorState(*tryThrown, finThrow)
					}
				}
				if normalOut.reachable() {
					return walkStmts(st.Finally, normalOut, emit, inLoop, tryThrown)
				}
				return superCtorState{}
			}
			if tryThrown != nil {
				*tryThrown = mergeSuperCtorState(*tryThrown, uncaughtThrown)
			}
			retState = mergeSuperCtorState(retState, innerRet)
			return normalOut
		default:
			return evalExpr(st.Expr, in, emit, inLoop)
		}
	}

	exitState := walkStmts(stmts, superCtorState{can0: true, can1: false}, true, false, nil)
	if retState.can0 && !missingRetReported {
		missingRetReported = true
		c.addError("r01-ctor-super", "r01-classes", "semantic",
			fmt.Sprintf("derived class '%s' constructor may return without calling super()", td.Name), sf, ctorNode)
	}
	if exitState.can0 && !missingRetReported {
		c.addError("r01-ctor-super", "r01-classes", "semantic",
			fmt.Sprintf("derived class '%s' constructor must call super() on all control-flow paths", td.Name), sf, ctorNode)
	}
}
