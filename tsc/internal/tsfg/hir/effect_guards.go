// SPDX-License-Identifier: Apache-2.0
// Static call-graph effect guards (@no_alloc, @no_gc, @no_host_io), @must_use checking, and LSP effect summaries.
package hir

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const (
	effectHeapAlloc = "heap_alloc"
	effectGcTouch   = "gc_touch"
	effectHostIO    = "host_io"
)

type directEffectHit struct {
	tag    string // "heap_alloc" | "gc_touch" | "host_io"
	reason string // e.g. "string_concat", "new_object", "alloc_env", "obj_set_ref", "console.warn"
	span   schema.Span
}

func isFunctionGuardMarker(name string) bool {
	switch name {
	case "no_alloc", "no_gc", "no_host_io", "must_use":
		return true
	}
	return false
}

func extractFunctionMarkers(decs []string) []string {
	if len(decs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range decs {
		if isFunctionGuardMarker(d) && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func hasFunctionMarker(hf *schema.Function, marker string) bool {
	return hf != nil && slices.Contains(hf.Markers, marker)
}

func isMapOrSetType(ty string) bool {
	if ty == "" {
		return false
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
		clean := strings.TrimPrefix(strings.TrimPrefix(arm, "ro:deep:"), "ro:")
		if strings.HasPrefix(clean, "Map<") || strings.HasPrefix(clean, "ReadonlyMap<") ||
			strings.HasPrefix(clean, "Set<") || strings.HasPrefix(clean, "ReadonlySet<") {
			return true
		}
	}
	return false
}

// isValueStructType reports whether ty is a non-primitive @value or @component struct type.
func (c *hirCompiler) isValueStructType(ty string) bool {
	if ty == "" {
		return false
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:")
	if td := c.typeByID[clean]; td != nil {
		return td.Kind == "value" || td.Kind == "component"
	}
	if base := c.readonlyViewBase[clean]; base != "" {
		if td := c.typeByID[base]; td != nil {
			return td.Kind == "value" || td.Kind == "component"
		}
	}
	return false
}

// isManagedHeapRefType reports whether a value of type ty may hold a GC-managed heap reference.
func (c *hirCompiler) isManagedHeapRefType(ty string) bool {
	if ty == "" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" ||
		ty == "bool" || ty == "boolean" || ty == "StringView" || prelude.ScalarTypes[ty] {
		return false
	}
	parts := types.SplitUnionTopLevel(ty)
	if len(parts) > 1 {
		for _, p := range parts {
			if c.isManagedHeapRefType(p) {
				return true
			}
		}
		return false
	}
	clean := strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:")
	if clean == "string" || clean == "unknown" {
		return true
	}
	if strings.HasPrefix(clean, "Span<") || strings.HasPrefix(clean, "ReadSpan<") ||
		strings.HasPrefix(clean, "Handle<") || strings.HasPrefix(clean, "Query<") ||
		strings.HasPrefix(clean, "StorageBuffer<") || strings.HasPrefix(clean, "StorageReadBuffer<") ||
		strings.HasPrefix(clean, "UniformBuffer<") {
		return false
	}
	if strings.HasPrefix(clean, "Array<") || strings.HasPrefix(clean, "ReadonlyArray<") ||
		strings.HasPrefix(clean, "Map<") || strings.HasPrefix(clean, "ReadonlyMap<") ||
		strings.HasPrefix(clean, "Set<") || strings.HasPrefix(clean, "ReadonlySet<") ||
		strings.HasPrefix(clean, "[") {
		return true
	}
	if _, _, ok := types.ParseFnSigType(clean); ok {
		return true
	}
	if base := c.readonlyViewBase[clean]; base != "" {
		clean = base
	}
	if td := c.typeByID[clean]; td != nil {
		return td.Kind != "value" && td.Kind != "component"
	}
	return !c.isValuePlaneType(clean)
}

func (c *hirCompiler) resolveFieldTypeOnReceiver(recvType, fieldName string) string {
	if recvType == "" || fieldName == "" {
		return ""
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		clean := strings.TrimPrefix(strings.TrimPrefix(arm, "ro:deep:"), "ro:")
		if base := c.readonlyViewBase[clean]; base != "" {
			clean = base
		}
		for td := c.typeByID[clean]; td != nil; {
			for _, f := range td.Fields {
				if f.Name == fieldName {
					return f.Type
				}
			}
			if td.BaseClass == "" {
				break
			}
			td = c.typeByID[td.BaseClass]
		}
	}
	return ""
}

func (c *hirCompiler) resolveContainerElemType(recvType string) string {
	if recvType == "" {
		return ""
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		clean := strings.TrimPrefix(strings.TrimPrefix(arm, "ro:deep:"), "ro:")
		if el, ok := types.ParseGenericArg(clean, "Array"); ok {
			return el
		}
		if el, ok := types.ParseGenericArg(clean, "ReadonlyArray"); ok {
			return el
		}
		if el, ok := types.ParseGenericArg(clean, "Span"); ok {
			return el
		}
		if el, ok := types.ParseGenericArg(clean, "ReadSpan"); ok {
			return el
		}
	}
	return ""
}

func (c *hirCompiler) collectDirectGuardEffects() map[string]map[string]directEffectHit {
	directHits := map[string]map[string]directEffectHit{}
	recordHit := func(fnID, tag, reason string, sp, fallback schema.Span) {
		if sp.File == "" {
			sp = fallback
		}
		m := directHits[fnID]
		if m == nil {
			m = map[string]directEffectHit{}
			directHits[fnID] = m
		}
		if _, exists := m[tag]; !exists {
			m[tag] = directEffectHit{tag: tag, reason: reason, span: sp}
		}
		if tag == effectHeapAlloc {
			if _, exists := m[effectGcTouch]; !exists {
				m[effectGcTouch] = directEffectHit{tag: effectHeapAlloc, reason: reason, span: sp}
			}
		}
	}

	// Mark all extern ambient declarations as host_io.
	for id, hf := range c.fnByID {
		if strings.HasPrefix(id, "extern:") {
			var sp schema.Span
			if hf != nil {
				sp = hf.Span
			}
			recordHit(id, effectHostIO, "host_io", sp, sp)
		}
	}

	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		if strings.HasPrefix(hf.ID, "extern:") {
			recordHit(hf.ID, effectHostIO, "host_io", hf.Span, hf.Span)
		}
		// Outer function captured environment allocation (`NeedsEnv == true` -> `alloc_env`).
		if hf.NeedsEnv || len(hf.OwnEnvSlots) > 0 {
			envSp := hf.Span
			for _, p := range hf.Params {
				if p.Captured && p.Span.File != "" {
					envSp = p.Span
					break
				}
			}
			if envSp == hf.Span {
				schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
					if envSp != hf.Span {
						return
					}
					if st.Captured && st.Span.File != "" {
						envSp = st.Span
					} else if st.FreshEnv && st.Span.File != "" {
						envSp = st.Span
					}
				}, nil)
			}
			recordHit(hf.ID, effectHeapAlloc, "alloc_env", envSp, hf.Span)
		}

		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "throw":
				recordHit(hf.ID, effectGcTouch, "throw", st.Span, hf.Span)
			case "for", "while", "do_while", "for_of", "ecs_for_query":
				if st.FreshEnv {
					recordHit(hf.ID, effectHeapAlloc, "alloc_env", st.Span, hf.Span)
				}
				if st.Kind == "for_of" && st.Expr != nil && isMapOrSetType(st.Expr.Type) {
					recordHit(hf.ID, effectHeapAlloc, "for_of_map_set", st.Span, hf.Span)
				}
			case "var":
				if st.Expr != nil && c.isValueStructType(st.Expr.Type) && c.isManagedHeapRefType(st.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", st.Span, hf.Span)
				}
			case "return":
				if st.Expr != nil && c.isValueStructType(st.Expr.Type) && c.isManagedHeapRefType(hf.ReturnType) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", st.Span, hf.Span)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "new":
				typeID := e.OwnerType
				if typeID == "" {
					typeID = e.Type
				}
				td := c.typeByID[typeID]
				if td == nil || (td.Kind != "value" && td.Kind != "component") {
					reason := "new_object"
					if td != nil && td.Name == "Error" {
						reason = "new_error"
					}
					recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
				}
			case "array_lit":
				reason := "array_literal"
				for _, a := range e.Args {
					if a != nil && a.Kind == "spread" {
						reason = "array_spread"
						break
					}
				}
				recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
			case "tuple_lit":
				recordHit(hf.ID, effectHeapAlloc, "tuple_literal", e.Span, hf.Span)
			case "object_lit":
				reason := "object_literal"
				for _, p := range e.Props {
					if p.Spread {
						reason = "object_spread"
						break
					}
				}
				recordHit(hf.ID, effectHeapAlloc, reason, e.Span, hf.Span)
			case "closure":
				recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
			case "fn_ref":
				recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
			case "call":
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
				if e.Name == "String" {
					recordHit(hf.ID, effectHeapAlloc, "string_format", e.Span, hf.Span)
				}
				if callee := c.fnByID[e.Target]; callee != nil && len(callee.Captures) > 0 {
					recordHit(hf.ID, effectHeapAlloc, "alloc_closure", e.Span, hf.Span)
				}
			case "method_call", "super_method", "super_ctor":
				if strings.HasPrefix(e.Target, "extern:") {
					recordHit(hf.ID, effectHostIO, "host_io", e.Span, hf.Span)
				}
			case "arr_op":
				switch e.Op {
				case "push", "unshift", "splice", "slice", "concat", "map", "filter", "join", "set_length":
					recordHit(hf.ID, effectHeapAlloc, "array_"+e.Op, e.Span, hf.Span)
				case "fill":
					if len(e.Args) > 0 && e.Args[0] != nil && c.isManagedHeapRefType(e.Args[0].Type) {
						recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
					}
				}
			case "map_op":
				switch e.Op {
				case "new", "set", "keys", "values", "entries":
					recordHit(hf.ID, effectHeapAlloc, "map_"+e.Op, e.Span, hf.Span)
				}
			case "set_op":
				switch e.Op {
				case "new", "add", "keys", "values", "entries":
					recordHit(hf.ID, effectHeapAlloc, "set_"+e.Op, e.Span, hf.Span)
				}
			case "str_op":
				switch e.Op {
				case "concat":
					recordHit(hf.ID, effectHeapAlloc, "string_concat", e.Span, hf.Span)
				case "to_string":
					recordHit(hf.ID, effectHeapAlloc, "string_format", e.Span, hf.Span)
				case "slice", "substring", "repeat", "trim", "toUpperCase", "toLowerCase",
					"split", "padStart", "padEnd", "replace", "replaceAll", "charAt", "index":
					recordHit(hf.ID, effectHeapAlloc, "string_"+e.Op, e.Span, hf.Span)
				}
			case "string_view":
				switch e.Op {
				case "from_string_lossy":
					recordHit(hf.ID, effectHeapAlloc, "stringViewLossy", e.Span, hf.Span)
				case "to_string":
					recordHit(hf.ID, effectHeapAlloc, "string_from_view", e.Span, hf.Span)
				}
			case "prop_set":
				if e.Receiver != nil && !c.isValuePlaneType(e.Receiver.Type) {
					fieldTy := c.resolveFieldTypeOnReceiver(e.Receiver.Type, e.Name)
					rhsTy := ""
					if e.Right != nil {
						rhsTy = e.Right.Type
					}
					if c.isManagedHeapRefType(fieldTy) || c.isManagedHeapRefType(rhsTy) {
						recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
					}
				}
			case "elem_set":
				if e.Receiver != nil {
					elemTy := c.resolveContainerElemType(e.Receiver.Type)
					rhsTy := ""
					if e.Right != nil {
						rhsTy = e.Right.Type
					}
					if c.isManagedHeapRefType(elemTy) || c.isManagedHeapRefType(rhsTy) {
						recordHit(hf.ID, effectGcTouch, "obj_set_ref", e.Span, hf.Span)
					}
				}
			case "cast":
				if e.Left != nil && c.isValueStructType(e.Left.Type) && c.isManagedHeapRefType(e.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "assign":
				if e.Left != nil && e.Right != nil && c.isValueStructType(e.Right.Type) && c.isManagedHeapRefType(e.Left.Type) {
					recordHit(hf.ID, effectHeapAlloc, "value_box", e.Span, hf.Span)
				}
			case "seq":
				if strings.HasPrefix(e.Op, "console.") {
					recordHit(hf.ID, effectHostIO, e.Op, e.Span, hf.Span)
				}
			}
		})

		// Fallback for any host_call markers recorded during lowering without a direct body hit.
		if slices.Contains(hf.Effects, "host_call") {
			recordHit(hf.ID, effectHostIO, "host_io", hf.Span, hf.Span)
		}
	}
	return directHits
}

func (c *hirCompiler) fnDisplayNameForEffectChain(id string) string {
	if hf := c.fnByID[id]; hf != nil && hf.Name != "" {
		return hf.Name
	}
	if strings.HasPrefix(id, "extern:") {
		if idx := strings.LastIndex(id, ":"); idx >= 0 && idx+1 < len(id) {
			return id[idx+1:]
		}
	}
	return id
}

func (c *hirCompiler) findShortestEffectChain(startID, effectTag string, directHits map[string]map[string]directEffectHit) ([]string, directEffectHit, bool) {
	if hit, ok := directHits[startID][effectTag]; ok {
		return []string{startID}, hit, true
	}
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
			if hit, ok := directHits[calleeID][effectTag]; ok {
				return nextPath, hit, true
			}
			queue = append(queue, node{id: calleeID, path: nextPath})
		}
	}
	return nil, directEffectHit{}, false
}

func (c *hirCompiler) findFirstCallSiteSpan(hf *schema.Function, targetID string) schema.Span {
	if hf == nil || targetID == "" {
		return schema.Span{}
	}
	var found schema.Span
	schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
		if found.File != "" {
			return
		}
		if (e.Kind == "call" || e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "super_ctor" || e.Kind == "opt_call" || e.Kind == "new" || e.Kind == "prop_get" || e.Kind == "prop_set") && e.Target == targetID {
			if e.Span.File != "" {
				found = e.Span
			}
		}
	})
	return found
}

func (c *hirCompiler) enforceEffectGuardMarkers(directHits map[string]map[string]directEffectHit) {
	type guardSpec struct {
		marker string
		effect string
		code   string
	}
	guards := []guardSpec{
		{marker: "no_alloc", effect: effectHeapAlloc, code: "r03-effect-no-alloc"},
		{marker: "no_gc", effect: effectGcTouch, code: "r03-effect-no-gc"},
		{marker: "no_host_io", effect: effectHostIO, code: "r03-effect-no-host-io"},
	}

	for _, hf := range c.functions {
		if hf == nil || len(hf.Markers) == 0 {
			continue
		}
		for _, g := range guards {
			if !hasFunctionMarker(hf, g.marker) {
				continue
			}
			if !slices.Contains(hf.Effects, g.effect) {
				continue
			}
			chain, hit, ok := c.findShortestEffectChain(hf.ID, g.effect, directHits)
			sp := hf.Span
			detail := fmt.Sprintf("%s [%s]", hf.Name, g.effect)
			if ok && len(chain) > 0 {
				names := make([]string, len(chain))
				for i, id := range chain {
					names[i] = c.fnDisplayNameForEffectChain(id)
				}
				tagLabel := hit.tag
				if tagLabel == "" {
					tagLabel = g.effect
				}
				reasonLabel := tagLabel
				if hit.reason != "" && hit.reason != tagLabel {
					reasonLabel = tagLabel + ": " + hit.reason
				}
				detail = fmt.Sprintf("%s [%s]", strings.Join(names, " -> "), reasonLabel)
				if len(chain) == 1 && hit.span.File == hf.ModulePath {
					sp = hit.span
				} else if len(chain) > 1 {
					if callSp := c.findFirstCallSiteSpan(hf, chain[1]); callSp.File == hf.ModulePath {
						sp = callSp
					}
				}
			}
			c.appendDiag(schema.Diagnostic{
				Code:     g.code,
				RuleID:   "r03-effect-guards",
				Phase:    "semantic",
				Severity: "error",
				Message:  fmt.Sprintf("@%s function '%s' violates %s guard: %s", g.marker, hf.Name, g.effect, detail),
				Span:     sp,
			})
		}
	}
}

func isExplicitVoidDiscard(e *schema.Expr) bool {
	if e == nil || e.Kind != "seq" || e.Type != "undefined" || len(e.Args) != 2 {
		return false
	}
	return e.Args[1] != nil && e.Args[1].Kind == "undef"
}

func unwrapMustUseCandidate(e *schema.Expr) *schema.Expr {
	for e != nil {
		if e.Kind == "non_null" {
			e = e.Left
			continue
		}
		break
	}
	return e
}

func (c *hirCompiler) mustUseTargetLabel(e *schema.Expr) (string, bool) {
	e = unwrapMustUseCandidate(e)
	if e == nil {
		return "", false
	}
	switch e.Kind {
	case "read_span":
		return "readSpan", true
	case "mut_span":
		return "mutSpan", true
	case "string_view":
		if e.Op == "from_string_strict" {
			return "stringView", true
		}
		if e.Op == "from_string_lossy" {
			return "stringViewLossy", true
		}
	case "call", "method_call", "opt_call":
		if e.Target != "" {
			if targetFn := c.fnByID[e.Target]; hasFunctionMarker(targetFn, "must_use") {
				return targetFn.Name, true
			}
		}
	}
	return "", false
}

func (c *hirCompiler) checkMustUseIgnored() {
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind != "expr" || st.Expr == nil || isExplicitVoidDiscard(st.Expr) {
				return
			}
			if label, mustUse := c.mustUseTargetLabel(st.Expr); mustUse {
				sp := st.Expr.Span
				if sp.File == "" {
					sp = st.Span
				}
				c.appendDiag(schema.Diagnostic{
					Code:     "r01-must-use-ignored",
					RuleID:   "r01-must-use",
					Phase:    "semantic",
					Severity: "error",
					Message:  fmt.Sprintf("return value of @must_use call '%s' must be used (or explicitly discarded with `void ...`)", label),
					Span:     sp,
				})
			}
		}, nil)
	}
}

// FormatFunctionEffectSummary renders the inferred guard effect summary for LSP hover.
func FormatFunctionEffectSummary(effects []string) string {
	hasAlloc := slices.Contains(effects, effectHeapAlloc)
	hasGC := slices.Contains(effects, effectGcTouch)
	hasIO := slices.Contains(effects, effectHostIO)
	if !hasAlloc && !hasGC && !hasIO {
		return "pure (no_alloc, no_gc, no_host_io)"
	}
	var tags []string
	if hasAlloc {
		tags = append(tags, effectHeapAlloc)
	}
	if hasGC {
		tags = append(tags, effectGcTouch)
	}
	if hasIO {
		tags = append(tags, effectHostIO)
	}
	return strings.Join(tags, ", ")
}

func (c *hirCompiler) expandDirectCallsForLsp() {
	childrenByBase := map[string][]*schema.TypeDecl{}
	for _, td := range c.types {
		if td != nil && td.Kind == "class" && td.BaseClass != "" {
			childrenByBase[td.BaseClass] = append(childrenByBase[td.BaseClass], td)
		}
	}
	var collectSubtree func(id string, out *[]*schema.TypeDecl)
	collectSubtree = func(id string, out *[]*schema.TypeDecl) {
		for _, ch := range childrenByBase[id] {
			*out = append(*out, ch)
			collectSubtree(ch.ID, out)
		}
	}
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		callSet := map[string]bool{}
		for _, dc := range hf.DirectCalls {
			callSet[dc] = true
		}
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if (e.Kind == "method_call" || e.Kind == "prop_get" || e.Kind == "opt_prop" || e.Kind == "prop_set") && e.OwnerType != "" && e.Name != "" {
				for _, part := range types.SplitUnionTopLevel(e.OwnerType) {
					td := c.typeByID[part]
					if td == nil {
						continue
					}
					if td.Kind == "interface" || td.Kind == "struct_lit" {
						for _, implID := range td.ImplementingID {
							if implTD := c.typeByID[implID]; implTD != nil {
								for _, mk := range []string{"method", "getter", "setter"} {
									if ms := c.findMethod(implTD, e.Name, mk); ms != nil && ms.FunctionID != "" {
										callSet[ms.FunctionID] = true
									}
								}
							}
						}
					} else if td.Kind == "class" {
						var subs []*schema.TypeDecl
						collectSubtree(td.ID, &subs)
						for _, sub := range subs {
							for _, mk := range []string{"method", "getter", "setter"} {
								if ms := c.findMethod(sub, e.Name, mk); ms != nil && ms.FunctionID != "" {
									callSet[ms.FunctionID] = true
								}
							}
						}
					}
				}
			}
		})
		if len(callSet) > len(hf.DirectCalls) {
			hf.DirectCalls = hf.DirectCalls[:0]
			for dc := range callSet {
				hf.DirectCalls = append(hf.DirectCalls, dc)
			}
			sort.Strings(hf.DirectCalls)
		}
	}
}

func (c *hirCompiler) computeTransitiveGuardEffectsForLsp() {
	if c.lspEffectsReady {
		return
	}
	c.lspEffectsReady = true
	prevSyn := c.synDiagsByFile
	c.synDiagsByFile = map[string][]*ast.Diagnostic{}
	c.runSpeculative(func() {
		c.prescanAllCaptures()
		c.lowerAllDeclarations()
		c.expandDirectCallsForLsp()
		directHits := c.collectDirectGuardEffects()
		effSets := c.propagateTransitiveEffects(directHits)
		for _, hf := range c.functions {
			if hf == nil {
				continue
			}
			var list []string
			for e := range effSets[hf.ID] {
				list = append(list, e)
			}
			sort.Strings(list)
			hf.Effects = list
		}
	})
	c.synDiagsByFile = prevSyn
}

func (c *hirCompiler) propagateTransitiveEffects(directHits map[string]map[string]directEffectHit) map[string]map[string]bool {
	effSets := map[string]map[string]bool{}
	for id, hf := range c.fnByID {
		s := map[string]bool{}
		if strings.HasPrefix(id, "extern:") {
			s["host_call"] = true
			s[effectHostIO] = true
		}
		if hf != nil {
			for _, e := range hf.Effects {
				s[e] = true
			}
		}
		for tag := range directHits[id] {
			s[tag] = true
		}
		if len(s) > 0 {
			effSets[id] = s
		}
	}
	for _, hf := range c.functions {
		if hf == nil {
			continue
		}
		s := effSets[hf.ID]
		if s == nil {
			s = map[string]bool{}
			effSets[hf.ID] = s
		}
		for _, e := range hf.Effects {
			s[e] = true
		}
		for tag := range directHits[hf.ID] {
			s[tag] = true
		}
		for _, dc := range hf.DirectCalls {
			if strings.HasPrefix(dc, "extern:") {
				s["host_call"] = true
				s[effectHostIO] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for _, hf := range c.functions {
			if hf == nil {
				continue
			}
			cur := effSets[hf.ID]
			for _, calleeID := range hf.DirectCalls {
				for e := range effSets[calleeID] {
					if !cur[e] {
						cur[e] = true
						changed = true
					}
				}
			}
		}
	}
	return effSets
}

// lspFunctionEffectSummary returns the formatted inferred effect summary for a function or method declaration.
func (c *hirCompiler) lspFunctionEffectSummary(decl *ast.Node) (string, bool) {
	if c == nil || decl == nil {
		return "", false
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil || prelude.IsPath(sf.FileName()) {
		return "", false
	}
	if decl.Kind != ast.KindFunctionDeclaration && decl.Kind != ast.KindMethodDeclaration {
		return "", false
	}
	if schema.IsAmbientNode(decl) || decl.Body() == nil {
		return effectHostIO, true
	}
	c.computeTransitiveGuardEffectsForLsp()

	// Find all lowered functions corresponding to this declaration (handles both concrete and monomorphized generics).
	var matched []*schema.Function
	for id, d := range c.fnDeclByID {
		if d == decl {
			if hf := c.fnByID[id]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	for id, d := range c.methodDeclByID {
		if d == decl {
			if hf := c.fnByID[id]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	if len(matched) == 0 && decl.Name() != nil {
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(decl.Name())); sym != nil {
			if hf := c.fnBySym[sym]; hf != nil {
				matched = append(matched, hf)
			}
		}
	}
	if len(matched) == 0 {
		return "", false
	}
	merged := map[string]bool{}
	for _, hf := range matched {
		for _, e := range hf.Effects {
			merged[e] = true
		}
	}
	var effs []string
	for e := range merged {
		effs = append(effs, e)
	}
	sort.Strings(effs)
	return FormatFunctionEffectSummary(effs), true
}
