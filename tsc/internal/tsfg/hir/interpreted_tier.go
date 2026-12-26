// SPDX-License-Identifier: Apache-2.0
// Mixed-tier @interpreted decorator parsing, marker extraction, and compile-time tier diagnostics
// (TSFG-ERR-CONFLICTING-TIER and TSFG-WARN-HOT-TIER-CROSSING).
package hir

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const (
	// MarkerInterpreted forces a function/method to lower to the VM bytecode tier.
	MarkerInterpreted = "interpreted"
	// MarkerInterpretedAllowHotLoop marks an @interpreted function as explicitly opting into hot-loop AOT->VM calls.
	MarkerInterpretedAllowHotLoop = "interpreted:allow_hot_loop"
)

type interpretedOptions struct {
	has            bool
	allowInHotLoop bool
	reason         string
}

func parseInterpretedDecoratorOptions(check *checker.Checker, node *ast.Node) (interpretedOptions, string, *ast.Node) {
	var opts interpretedOptions
	if node == nil {
		return opts, "", nil
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil {
			continue
		}
		var callee *ast.Node
		var callExpr *ast.CallExpression
		if expr.Kind == ast.KindIdentifier {
			callee = expr
		} else if expr.Kind == ast.KindCallExpression {
			ce := expr.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier {
				callee = ce.Expression
				callExpr = ce
			}
		}
		if callee == nil || callee.Text() != "interpreted" || !isOwnedPreludeSymbol(check, callee) {
			continue
		}
		if opts.has {
			return opts, "duplicate @interpreted decorator is not allowed on the same declaration", dec
		}
		opts.has = true
		if callExpr == nil {
			continue
		}
		var argNodes []*ast.Node
		if callExpr.Arguments != nil {
			argNodes = callExpr.Arguments.Nodes
		}
		if len(argNodes) == 0 {
			continue
		}
		if len(argNodes) > 1 {
			return opts, fmt.Sprintf("@interpreted accepts at most 1 options object argument (got %d)", len(argNodes)), dec
		}
		optNode := unwrapParensAndAsConst(argNodes[0])
		if optNode == nil || optNode.Kind != ast.KindObjectLiteralExpression {
			return opts, "@interpreted options must be an object literal { reason?: string, allowInHotLoop?: boolean }", argNodes[0]
		}
		seenReason := false
		seenAllow := false
		for _, prop := range optNode.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind != ast.KindPropertyAssignment {
				return opts, "@interpreted options only supports literal 'reason' and 'allowInHotLoop' property assignments", prop
			}
			pa := prop.AsPropertyAssignment()
			pname, ok := schema.SafePropNameText(pa.Name())
			if !ok {
				return opts, "@interpreted options only supports static property names 'reason' and 'allowInHotLoop'", prop
			}
			switch pname {
			case "reason":
				if seenReason {
					return opts, "@interpreted duplicate 'reason' option", prop
				}
				seenReason = true
				valNode := unwrapParensAndAsConst(pa.Initializer)
				if valNode == nil || (valNode.Kind != ast.KindStringLiteral && valNode.Kind != ast.KindNoSubstitutionTemplateLiteral) {
					return opts, "@interpreted 'reason' option must be a string literal", pa.Initializer
				}
				opts.reason = valNode.Text()
			case "allowInHotLoop":
				if seenAllow {
					return opts, "@interpreted duplicate 'allowInHotLoop' option", prop
				}
				seenAllow = true
				valNode := unwrapParensAndAsConst(pa.Initializer)
				if valNode == nil || (valNode.Kind != ast.KindTrueKeyword && valNode.Kind != ast.KindFalseKeyword) {
					return opts, "@interpreted 'allowInHotLoop' option must be a boolean literal", pa.Initializer
				}
				opts.allowInHotLoop = valNode.Kind == ast.KindTrueKeyword
			default:
				return opts, fmt.Sprintf("@interpreted unsupported option '%s' (only 'reason' and 'allowInHotLoop' are allowed)", pname), prop
			}
		}
	}
	return opts, "", nil
}

// ExtractInterpretedOptions reports whether node carries an owned @interpreted decorator and its parsed literal options.
func ExtractInterpretedOptions(check *checker.Checker, node *ast.Node) (has bool, allowInHotLoop bool, reason string) {
	opts, errMsg, _ := parseInterpretedDecoratorOptions(check, node)
	if !opts.has {
		return false, false, ""
	}
	if errMsg != "" {
		return true, false, ""
	}
	return true, opts.allowInHotLoop, opts.reason
}

func (c *hirCompiler) validateInterpretedDecorator(sf *ast.SourceFile, node *ast.Node) {
	_, errMsg, errNode := parseInterpretedDecoratorOptions(c.check, node)
	if errMsg != "" {
		if errNode == nil {
			errNode = node
		}
		c.addError("r01-unsupported-decorator", "r01-decorators", "types", errMsg, sf, errNode)
	}
}

func extractFunctionMarkersForNode(check *checker.Checker, node *ast.Node, decs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(m string) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, d := range decs {
		if isFunctionGuardMarker(d) || d == MarkerCoroutine || d == MarkerRollbackSafe {
			add(d)
		}
	}
	if hasDecorator(decs, MarkerCoroutine) && hasDecorator(decs, MarkerComponent) {
		add(MarkerComponent)
	}
	if node != nil {
		switch node.Kind {
		case ast.KindFunctionDeclaration:
			if node.AsFunctionDeclaration().AsteriskToken != nil {
				add(MarkerCoroutine)
			}
		case ast.KindFunctionExpression:
			if node.AsFunctionExpression().AsteriskToken != nil {
				add(MarkerCoroutine)
			}
		case ast.KindMethodDeclaration:
			if node.AsMethodDeclaration().AsteriskToken != nil {
				add(MarkerCoroutine)
			}
		}
	}
	if hasDecorator(decs, MarkerInterpreted) {
		add(MarkerInterpreted)
		if opts, errMsg, _ := parseInterpretedDecoratorOptions(check, node); errMsg == "" && opts.allowInHotLoop {
			add(MarkerInterpretedAllowHotLoop)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

type tierCallSite struct {
	targetID string
	inLoop   bool
	span     schema.Span
}

func (c *hirCompiler) collectTierCallSites(
	hf *schema.Function,
	childrenByBase map[string][]*schema.TypeDecl,
	fieldIdx *tsfgFieldClosureIndex,
) []tierCallSite {
	if hf == nil || len(hf.Body) == 0 {
		return nil
	}
	var sites []tierCallSite
	collectSubtree := func(baseID string, out *[]*schema.TypeDecl) {
		visited := map[string]bool{baseID: true}
		var walk func(id string)
		walk = func(id string) {
			for _, ch := range childrenByBase[id] {
				if visited[ch.ID] {
					continue
				}
				visited[ch.ID] = true
				*out = append(*out, ch)
				walk(ch.ID)
			}
		}
		walk(baseID)
	}
	expandMemberTargets := func(ownerType, memberName string, mkinds []string, add func(string)) {
		if ownerType == "" || memberName == "" {
			return
		}
		for _, part := range types.SplitUnionTopLevel(ownerType) {
			td := c.typeByID[part]
			if td == nil {
				continue
			}
			if td.Kind == "interface" || td.Kind == "struct_lit" {
				for _, implID := range td.ImplementingID {
					if implTD := c.typeByID[implID]; implTD != nil {
						for _, mkind := range mkinds {
							if ms := c.findMethod(implTD, memberName, mkind); ms != nil && ms.FunctionID != "" {
								add(ms.FunctionID)
							}
						}
					}
				}
			} else if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" {
				for _, mkind := range mkinds {
					if ms := c.findMethod(td, memberName, mkind); ms != nil && ms.FunctionID != "" {
						add(ms.FunctionID)
					}
				}
				var subs []*schema.TypeDecl
				collectSubtree(td.ID, &subs)
				for _, sub := range subs {
					for _, mkind := range mkinds {
						if ms := c.findMethod(sub, memberName, mkind); ms != nil && ms.FunctionID != "" {
							add(ms.FunctionID)
						}
					}
				}
			}
		}
	}

	var walkExpr func(e *schema.Expr, inLoop bool)
	walkExpr = func(e *schema.Expr, inLoop bool) {
		if e == nil {
			return
		}
		var targets []string
		seenTarget := map[string]bool{}
		addTarget := func(id string) {
			if id != "" && !seenTarget[id] {
				seenTarget[id] = true
				targets = append(targets, id)
			}
		}
		switch e.Kind {
		case "call", "super_ctor", "new", "super_method":
			addTarget(e.Target)
		case "method_call":
			addTarget(e.Target)
			expandMemberTargets(e.OwnerType, e.Name, []string{"method", "getter", "setter"}, addTarget)
		case "prop_get", "opt_prop":
			addTarget(e.Target)
			expandMemberTargets(e.OwnerType, e.Name, []string{"getter"}, addTarget)
		case "prop_set":
			addTarget(e.Target)
			mkinds := []string{"setter"}
			if e.Op != "" && e.Op != "=" {
				mkinds = []string{"getter", "setter"}
			}
			expandMemberTargets(e.OwnerType, e.Name, mkinds, addTarget)
		case "unary":
			if (e.Op == "++" || e.Op == "--") && e.Left != nil && e.Left.Kind == "prop_get" {
				expandMemberTargets(e.Left.OwnerType, e.Left.Name, []string{"getter", "setter"}, addTarget)
			}
		case "call_indirect", "opt_call":
			addTarget(e.Target)
			if e.Receiver != nil {
				if (e.Receiver.Kind == "fn_ref" || e.Receiver.Kind == "closure") && e.Receiver.Target != "" {
					addTarget(e.Receiver.Target)
				} else if fieldIdx != nil {
					if e.Receiver.Kind == "global" {
						for tgt := range fieldIdx.globalClosureTargets[e.Receiver.Target] {
							addTarget(tgt)
						}
					} else if (e.Receiver.Kind == "prop_get" || e.Receiver.Kind == "opt_prop") && e.Receiver.OwnerType != "" && e.Receiver.Name != "" {
						for _, arm := range types.SplitUnionTopLevel(e.Receiver.OwnerType) {
							td := c.typeByID[arm]
							if td == nil {
								continue
							}
							if td.Kind == "interface" || td.Kind == "struct_lit" {
								for _, implID := range td.ImplementingID {
									if implTD := c.typeByID[implID]; implTD != nil {
										tgts, _ := fieldIdx.collectForBridge(implTD, e.Receiver.Name)
										for _, tgt := range tgts {
											addTarget(tgt)
										}
									}
								}
							}
							tgts, _ := fieldIdx.collectForBridge(td, e.Receiver.Name)
							for _, tgt := range tgts {
								addTarget(tgt)
							}
						}
					}
				}
			}
		}
		if len(targets) > 1 {
			sort.Strings(targets)
		}
		for _, tgt := range targets {
			sites = append(sites, tierCallSite{targetID: tgt, inLoop: inLoop, span: e.Span})
		}

		walkExpr(e.Left, inLoop)
		walkExpr(e.Right, inLoop)
		walkExpr(e.Cond, inLoop)
		walkExpr(e.Then, inLoop)
		walkExpr(e.Else, inLoop)
		walkExpr(e.Receiver, inLoop)
		for _, a := range e.Args {
			walkExpr(a, inLoop)
		}
		for _, p := range e.Props {
			walkExpr(p.Value, inLoop)
		}
	}

	var walkStmts func(stmts []schema.Stmt, inLoop bool)
	var walkStmt func(st *schema.Stmt, inLoop bool)
	walkStmt = func(st *schema.Stmt, inLoop bool) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "for":
			walkStmt(st.Init, inLoop)
			walkExpr(st.Cond, true)
			walkExpr(st.Update, true)
			walkStmts(st.Body, true)
		case "for_of", "ecs_for_query":
			walkExpr(st.Expr, inLoop)
			walkStmts(st.Body, true)
		case "while", "do_while":
			walkExpr(st.Cond, true)
			walkStmts(st.Body, true)
		default:
			walkExpr(st.Expr, inLoop)
			walkExpr(st.Cond, inLoop)
			walkExpr(st.Update, inLoop)
			walkStmt(st.Init, inLoop)
			walkStmts(st.Then, inLoop)
			walkStmts(st.Else, inLoop)
			walkStmts(st.Body, inLoop)
			walkStmts(st.CatchBody, inLoop)
			walkStmts(st.Finally, inLoop)
			for ci := range st.Cases {
				walkExpr(st.Cases[ci].Test, inLoop)
				walkStmts(st.Cases[ci].Body, inLoop)
			}
		}
	}
	walkStmts = func(stmts []schema.Stmt, inLoop bool) {
		for i := range stmts {
			walkStmt(&stmts[i], inLoop)
		}
	}

	walkStmts(hf.Body, false)
	return sites
}

func (c *hirCompiler) findShortestInterpretedCallee(startID string) ([]string, bool) {
	type node struct {
		id   string
		path []string
	}
	visited := map[string]bool{startID: true}
	queue := []node{{id: startID, path: []string{startID}}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		hf := c.fnByID[cur.id]
		if hf == nil {
			continue
		}
		for _, calleeID := range hf.DirectCalls {
			if visited[calleeID] {
				continue
			}
			visited[calleeID] = true
			nextPath := make([]string, len(cur.path)+1)
			copy(nextPath, cur.path)
			nextPath[len(cur.path)] = calleeID
			if calleeFn := c.fnByID[calleeID]; hasFunctionMarker(calleeFn, MarkerInterpreted) {
				return nextPath, true
			}
			queue = append(queue, node{id: calleeID, path: nextPath})
		}
	}
	return nil, false
}

// checkInterpretedTierContracts enforces mixed-tier static contracts across the finalized call graph:
//  1. TSFG-ERR-CONFLICTING-TIER (error): @gpu_kernel calling an @interpreted function directly or transitively.
//  2. TSFG-WARN-HOT-TIER-CROSSING (warning): AOT @system or @no_gc calling an @interpreted function without
//     allowInHotLoop: true inside a hot loop (directly or through AOT helper calls).
func (c *hirCompiler) checkInterpretedTierContracts(fieldIdx *tsfgFieldClosureIndex) {
	hasAnyInterpreted := false
	for _, hf := range c.functions {
		if hasFunctionMarker(hf, MarkerInterpreted) {
			hasAnyInterpreted = true
			break
		}
	}
	if !hasAnyInterpreted {
		return
	}

	// 1. Reject @gpu_kernel calling @interpreted functions directly or transitively.
	for _, hf := range c.functions {
		if hf == nil || hf.Kind != "gpu_kernel" || hasFunctionMarker(hf, MarkerInterpreted) {
			continue
		}
		if chain, found := c.findShortestInterpretedCallee(hf.ID); found && len(chain) >= 2 {
			names := make([]string, len(chain))
			for i, id := range chain {
				names[i] = c.fnDisplayNameForEffectChain(id)
			}
			sp := hf.Span
			if callSp := c.findFirstCallSiteSpan(hf, chain[1]); callSp.File == hf.ModulePath {
				sp = callSp
			}
			c.appendDiag(schema.Diagnostic{
				Code:     "TSFG-ERR-CONFLICTING-TIER",
				RuleID:   "r01-tier-execution",
				Phase:    "semantic",
				Severity: "error",
				Message:  fmt.Sprintf("@gpu_kernel '%s' cannot call @interpreted function: %s", hf.Name, strings.Join(names, " -> ")),
				Span:     sp,
			})
		}
	}

	// 2. Warn when an AOT @system or @no_gc function invokes a non-opt-out @interpreted function inside a loop.
	childrenByBase := map[string][]*schema.TypeDecl{}
	for _, td := range c.types {
		if td != nil && td.Kind == "class" && td.BaseClass != "" {
			childrenByBase[td.BaseClass] = append(childrenByBase[td.BaseClass], td)
		}
	}
	callSitesByFn := make(map[string][]tierCallSite, len(c.functions))
	for _, hf := range c.functions {
		if hf != nil {
			callSitesByFn[hf.ID] = c.collectTierCallSites(hf, childrenByBase, fieldIdx)
		}
	}

	type visitKey struct {
		id     string
		inLoop bool
	}
	type bfsState struct {
		id     string
		inLoop bool
		path   []string
	}
	type warnKey struct {
		rootID   string
		file     string
		start    int
		end      int
		targetID string
	}
	emitted := map[warnKey]bool{}

	for _, root := range c.functions {
		if root == nil || root.Kind == "gpu_kernel" || hasFunctionMarker(root, MarkerInterpreted) {
			continue
		}
		isHotRoot := root.Kind == "ecs_system" || hasFunctionMarker(root, "no_gc")
		if !isHotRoot {
			continue
		}
		callerLabel := "@no_gc"
		if root.Kind == "ecs_system" {
			callerLabel = "@system"
		}
		for _, site := range callSitesByFn[root.ID] {
			visited := map[visitKey]bool{{id: site.targetID, inLoop: site.inLoop}: true}
			queue := []bfsState{{
				id:     site.targetID,
				inLoop: site.inLoop,
				path:   []string{root.ID, site.targetID},
			}}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				curFn := c.fnByID[cur.id]
				if curFn == nil {
					continue
				}
				if hasFunctionMarker(curFn, MarkerInterpreted) {
					if cur.inLoop && !hasFunctionMarker(curFn, MarkerInterpretedAllowHotLoop) {
						sp := root.Span
						if site.span.File == root.ModulePath {
							sp = site.span
						}
						wk := warnKey{
							rootID:   root.ID,
							file:     sp.File,
							start:    sp.Start,
							end:      sp.End,
							targetID: curFn.ID,
						}
						if !emitted[wk] {
							emitted[wk] = true
							names := make([]string, len(cur.path))
							for i, id := range cur.path {
								names[i] = c.fnDisplayNameForEffectChain(id)
							}
							c.appendDiag(schema.Diagnostic{
								Code:     "TSFG-WARN-HOT-TIER-CROSSING",
								RuleID:   "r01-tier-execution",
								Phase:    "semantic",
								Severity: "warning",
								Message: fmt.Sprintf("AOT %s '%s' calls @interpreted function '%s' inside a hot loop (%s); remove @interpreted or set allowInHotLoop: true to opt in",
									callerLabel, root.Name, curFn.Name, strings.Join(names, " -> ")),
								Span: sp,
							})
						}
						continue
					}
					// Already entered VM tier; do not traverse further VM->VM edges as AOT->VM crossings.
					continue
				}
				// Continue through AOT helper edges.
				for _, edge := range callSitesByFn[cur.id] {
					nextLoop := cur.inLoop || edge.inLoop
					vk := visitKey{id: edge.targetID, inLoop: nextLoop}
					if visited[vk] {
						continue
					}
					visited[vk] = true
					nextPath := make([]string, len(cur.path)+1)
					copy(nextPath, cur.path)
					nextPath[len(cur.path)] = edge.targetID
					queue = append(queue, bfsState{id: edge.targetID, inLoop: nextLoop, path: nextPath})
				}
				for _, dc := range curFn.DirectCalls {
					vk := visitKey{id: dc, inLoop: cur.inLoop}
					if visited[vk] {
						continue
					}
					visited[vk] = true
					nextPath := make([]string, len(cur.path)+1)
					copy(nextPath, cur.path)
					nextPath[len(cur.path)] = dc
					queue = append(queue, bfsState{id: dc, inLoop: cur.inLoop, path: nextPath})
				}
			}
		}
	}
}
