// SPDX-License-Identifier: Apache-2.0
// Interface implementor population and field-stored closure index construction.
package hir

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) populateInterfaceImplementors() {
	for _, td := range c.types {
		c.ensureTypePopulated(td)
	}
	for _, td := range c.types {
		if td.Kind != "interface" && !(td.Kind == "struct_lit" && (len(td.Fields) > 0 || len(td.Methods) > 0)) {
			continue
		}
		td.ImplementingID = td.ImplementingID[:0]
		for _, cand := range c.types {
			if cand.ID == td.ID {
				continue
			}
			if td.Kind == "interface" {
				if cand.Kind != "class" && cand.Kind != "struct_lit" && cand.Kind != "value" && cand.Kind != "component" {
					continue
				}
			} else {
				// For inline struct_lit types (e.g. `{ foo(): i8 }`, `{ get val(): i8 }`, `{ val: i8 }`),
				// track structurally implementing classes & struct_lits so polymorphic method/getter dispatch & effect propagation stay sound!
				if cand.Kind != "class" && cand.Kind != "value" && cand.Kind != "component" && cand.Kind != "struct_lit" {
					continue
				}
			}
			if slices.Contains(cand.Implements, td.ID) || c.structurallyImplements(cand, td) {
				td.ImplementingID = append(td.ImplementingID, cand.ID)
			}
		}
		sort.Strings(td.ImplementingID)
	}
}

type tsfgFieldClosureIndex struct {
	c                       *hirCompiler
	subclasses              map[string][]*schema.TypeDecl
	implToSupertypes        map[string][]string
	fieldClosureTargets     map[string]map[string]bool
	fieldClosureDynamic     map[string]bool
	fieldMutatedOutsideCtor map[string]bool
	fieldContainerClosures  map[string]map[string]bool
	fieldContainerDynamic   map[string]bool
	globalClosureTargets    map[string]map[string]bool
	globalClosureDynamic    map[string]bool
	globalThisDyn           map[string]bool
	globalContainerClosures map[string]map[string]bool
	globalContainerDynamic  map[string]bool
	globalContainerThisDyn  map[string]bool
	localContainerClosures  map[string]map[string]map[string]bool
	localContainerDynamic   map[string]map[string]bool
	resolveFnVal            func(fnID string, e *schema.Expr, depth int) ([]string, bool)
	extractContClosures     func(fnID string, e *schema.Expr, depth int) ([]string, bool)
}

func (idx *tsfgFieldClosureIndex) collectContainerClosuresForReadonly(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool) {
	if idx == nil || ownerTD == nil || fieldName == "" {
		return nil, false
	}
	var targets []string
	seen := map[string]bool{}
	visitedTypes := map[string]bool{}
	isDyn := false
	var addFrom func(tid string)
	addFrom = func(tid string) {
		if tid == "" || visitedTypes[tid] {
			return
		}
		visitedTypes[tid] = true
		k := tid + "#" + fieldName
		for tgt := range idx.fieldContainerClosures[k] {
			if !seen[tgt] {
				seen[tgt] = true
				targets = append(targets, tgt)
			}
		}
		if idx.fieldContainerDynamic[k] {
			isDyn = true
		}
		for _, supID := range idx.implToSupertypes[tid] {
			addFrom(supID)
		}
	}
	seenBase1 := map[string]bool{}
	for cur := ownerTD; cur != nil && !seenBase1[cur.ID]; cur = idx.c.typeByID[cur.BaseClass] {
		seenBase1[cur.ID] = true
		addFrom(cur.ID)
		if cur.BaseClass == "" {
			break
		}
	}
	var subs []*schema.TypeDecl
	idx.collectSubtree(ownerTD.ID, &subs)
	for _, sub := range subs {
		addFrom(sub.ID)
	}
	sort.Strings(targets)
	return targets, isDyn
}

func (idx *tsfgFieldClosureIndex) collectSubtree(baseID string, out *[]*schema.TypeDecl) {
	seen := map[string]bool{baseID: true}
	var walk func(id string)
	walk = func(id string) {
		for _, sub := range idx.subclasses[id] {
			if seen[sub.ID] {
				continue
			}
			seen[sub.ID] = true
			*out = append(*out, sub)
			walk(sub.ID)
		}
	}
	walk(baseID)
}

func (idx *tsfgFieldClosureIndex) collectTargets(ownerTD *schema.TypeDecl, fieldName string, includeOutsideCtorMutation bool) ([]string, bool) {
	if idx == nil || ownerTD == nil || fieldName == "" {
		return nil, false
	}
	var targets []string
	seen := map[string]bool{}
	visitedTypes := map[string]bool{}
	isDyn := false
	var addFrom func(tid string)
	addFrom = func(tid string) {
		if tid == "" || visitedTypes[tid] {
			return
		}
		visitedTypes[tid] = true
		k := tid + "#" + fieldName
		for tgt := range idx.fieldClosureTargets[k] {
			if !seen[tgt] {
				seen[tgt] = true
				targets = append(targets, tgt)
			}
		}
		if idx.fieldClosureDynamic[k] || (includeOutsideCtorMutation && idx.fieldMutatedOutsideCtor[k]) {
			isDyn = true
		}
		for _, supID := range idx.implToSupertypes[tid] {
			addFrom(supID)
		}
	}
	seenBase2 := map[string]bool{}
	for cur := ownerTD; cur != nil && !seenBase2[cur.ID]; cur = idx.c.typeByID[cur.BaseClass] {
		seenBase2[cur.ID] = true
		addFrom(cur.ID)
		if cur.BaseClass == "" {
			break
		}
	}
	var subs []*schema.TypeDecl
	idx.collectSubtree(ownerTD.ID, &subs)
	for _, sub := range subs {
		addFrom(sub.ID)
	}
	sort.Strings(targets)
	return targets, isDyn
}

func (idx *tsfgFieldClosureIndex) collectForBridge(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool) {
	return idx.collectTargets(ownerTD, fieldName, true)
}

func (idx *tsfgFieldClosureIndex) collectForReadonly(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool) {
	return idx.collectTargets(ownerTD, fieldName, false)
}

func (c *hirCompiler) buildFieldClosureIndex() *tsfgFieldClosureIndex {
	subclasses := map[string][]*schema.TypeDecl{}
	for _, td := range c.types {
		if td.BaseClass != "" {
			subclasses[td.BaseClass] = append(subclasses[td.BaseClass], td)
		}
	}
	implToSupertypes := map[string][]string{}
	for _, td := range c.types {
		if td.Kind != "interface" && td.Kind != "struct_lit" {
			continue
		}
		for _, implID := range td.ImplementingID {
			implToSupertypes[implID] = append(implToSupertypes[implID], td.ID)
		}
	}
	closureParent := map[string]string{}
	for _, hf := range c.functions {
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}
	ownerFrameForEnvVar := func(fnID string, envDepth int) string {
		ownerID, _ := c.resolveEnvVarOwnerFrame(fnID, envDepth, closureParent)
		return ownerID
	}
	isCallableOrUnknown := func(ty string) bool {
		rm := types.RemoveNullishUnion(ty)
		if rm == "" || rm == "null" || rm == "undefined" || rm == "void" || rm == "never" {
			return false
		}
		if rm == "unknown" {
			return true
		}
		arms, _, _, hasUnk := c.extractCallableArms(rm)
		return len(arms) > 0 || hasUnk
	}

	fnValTargetsByFn := map[string]map[string]map[string]bool{}
	fnValDynamicByFn := map[string]map[string]bool{}
	globalClosureTargets := map[string]map[string]bool{}
	globalClosureDynamic := map[string]bool{}

	addFnTargets := func(root map[string]map[string]map[string]bool, fnID, name string, tgts []string) bool {
		if fnID == "" || name == "" || len(tgts) == 0 {
			return false
		}
		if root[fnID] == nil {
			root[fnID] = map[string]map[string]bool{}
		}
		if root[fnID][name] == nil {
			root[fnID][name] = map[string]bool{}
		}
		changed := false
		for _, t := range tgts {
			if t != "" && !root[fnID][name][t] {
				root[fnID][name][t] = true
				changed = true
			}
		}
		return changed
	}
	markFnDyn := func(fnID, name string) bool {
		if fnID == "" || name == "" {
			return false
		}
		if fnValDynamicByFn[fnID] == nil {
			fnValDynamicByFn[fnID] = map[string]bool{}
		}
		if !fnValDynamicByFn[fnID][name] {
			fnValDynamicByFn[fnID][name] = true
			return true
		}
		return false
	}
	addGlobalTargets := func(gid string, tgts []string) bool {
		if gid == "" || len(tgts) == 0 {
			return false
		}
		if globalClosureTargets[gid] == nil {
			globalClosureTargets[gid] = map[string]bool{}
		}
		changed := false
		for _, t := range tgts {
			if t != "" && !globalClosureTargets[gid][t] {
				globalClosureTargets[gid][t] = true
				changed = true
			}
		}
		return changed
	}

	// Mark callable-typed parameters and mutable/extern callable globals as dynamic sources.
	for _, hf := range c.functions {
		for _, p := range hf.Params {
			if p.Name != "" && p.Name != "this" && isCallableOrUnknown(p.Type) {
				markFnDyn(hf.ID, p.Name)
			}
		}
	}
	for _, g := range c.globals {
		if g == nil {
			continue
		}
		if isCallableOrUnknown(g.Type) && (g.Mutable || g.InitExpr == nil || strings.HasPrefix(g.ID, "extern:")) {
			globalClosureDynamic[g.ID] = true
		}
	}

	fieldClosureTargets := map[string]map[string]bool{}
	fieldClosureDynamic := map[string]bool{}
	fieldMutatedOutsideCtor := map[string]bool{}
	fieldKeysForOwner := func(ownerType, propName string) []string {
		if ownerType == "" || propName == "" {
			return nil
		}
		var out []string
		for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
			arm := rawArm
			if base := c.readonlyViewBase[arm]; base != "" {
				arm = base
			}
			if arm != "" {
				out = append(out, arm+"#"+propName)
			}
		}
		return out
	}

	seedFieldClosuresMode := false
	var resolveFnVal func(fnID string, e *schema.Expr, depth int) ([]string, bool)
	resolveFnVal = func(fnID string, e *schema.Expr, depth int) ([]string, bool) {
		if e == nil || depth > 12 {
			return nil, false
		}
		switch e.Kind {
		case "closure", "fn_ref":
			if e.Target != "" {
				return []string{e.Target}, false
			}
			return nil, true
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			var out []string
			isDyn := false
			for _, k := range fieldKeysForOwner(ownerT, e.Name) {
				for t := range fieldClosureTargets[k] {
					out = append(out, t)
				}
				if fieldClosureDynamic[k] {
					isDyn = true
				}
			}
			if isDyn {
				return out, true
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "local":
			var out []string
			if fnID != "" {
				for tgt := range fnValTargetsByFn[fnID][e.Name] {
					out = append(out, tgt)
				}
				if fnValDynamicByFn[fnID][e.Name] {
					return out, true
				}
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "env_var":
			var out []string
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				for tgt := range fnValTargetsByFn[owner][e.Name] {
					out = append(out, tgt)
				}
				if fnValDynamicByFn[owner][e.Name] {
					return out, true
				}
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "global":
			var out []string
			for tgt := range globalClosureTargets[e.Target] {
				out = append(out, tgt)
			}
			if globalClosureDynamic[e.Target] {
				return out, true
			}
			if len(out) == 0 && !seedFieldClosuresMode && isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return out, false
		case "cast", "non_null":
			return resolveFnVal(fnID, e.Left, depth+1)
		case "ternary":
			t1, d1 := resolveFnVal(fnID, e.Then, depth+1)
			t2, d2 := resolveFnVal(fnID, e.Else, depth+1)
			return append(t1, t2...), d1 || d2
		case "nullish":
			t1, d1 := resolveFnVal(fnID, e.Left, depth+1)
			t2, d2 := resolveFnVal(fnID, e.Right, depth+1)
			return append(t1, t2...), d1 || d2
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				t1, d1 := resolveFnVal(fnID, e.Left, depth+1)
				t2, d2 := resolveFnVal(fnID, e.Right, depth+1)
				return append(t1, t2...), d1 || d2
			}
			return nil, false
		case "seq":
			if len(e.Args) > 0 {
				return resolveFnVal(fnID, e.Args[len(e.Args)-1], depth+1)
			}
			return nil, false
		default:
			if isCallableOrUnknown(e.Type) {
				return nil, true
			}
			return nil, false
		}
	}

	recordDirectFieldTargets := func(fnID, ownerType, fieldName string, rhs *schema.Expr, inCtor bool) bool {
		if ownerType == "" || fieldName == "" || rhs == nil {
			return false
		}
		tgts, isDyn := resolveFnVal(fnID, rhs, 0)
		changed := false
		for _, key := range fieldKeysForOwner(ownerType, fieldName) {
			if !inCtor {
				fieldMutatedOutsideCtor[key] = true
			}
			for _, tgt := range tgts {
				if tgt == "" {
					continue
				}
				if fieldClosureTargets[key] == nil {
					fieldClosureTargets[key] = map[string]bool{}
				}
				if !fieldClosureTargets[key][tgt] {
					fieldClosureTargets[key][tgt] = true
					changed = true
				}
			}
			if isDyn && !fieldClosureDynamic[key] {
				fieldClosureDynamic[key] = true
				changed = true
			}
		}
		return changed
	}

	// Fixed-point propagate local, env_var, global, and field closure bindings (seed concrete targets first, then dynamic taint).
	for _, seedOnly := range []bool{true, false} {
		seedFieldClosuresMode = seedOnly
		for {
			changed := false
			for _, g := range c.globals {
				if g != nil && g.InitExpr != nil {
					tgts, isDyn := resolveFnVal("", g.InitExpr, 0)
					if addGlobalTargets(g.ID, tgts) {
						changed = true
					}
					if isDyn && !globalClosureDynamic[g.ID] {
						globalClosureDynamic[g.ID] = true
						changed = true
					}
					schema.WalkExpr(g.InitExpr, func(e *schema.Expr) {
						if e.Kind == "prop_set" && e.Name != "" && e.Right != nil {
							ownerType := e.OwnerType
							if ownerType == "" && e.Receiver != nil {
								ownerType = e.Receiver.Type
							}
							if recordDirectFieldTargets("", ownerType, e.Name, e.Right, true) {
								changed = true
							}
						} else if e.Kind == "object_lit" && e.Type != "" {
							for _, p := range e.Props {
								if recordDirectFieldTargets("", e.Type, p.Key, p.Value, true) {
									changed = true
								}
							}
						}
					})
				}
			}
			for _, hf := range c.functions {
				inCtor := hf.Kind == "constructor"
				schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
					if st.Kind == "var" && st.Name != "" && st.Expr != nil {
						tgts, isDyn := resolveFnVal(hf.ID, st.Expr, 0)
						if addFnTargets(fnValTargetsByFn, hf.ID, st.Name, tgts) {
							changed = true
						}
						if isDyn && markFnDyn(hf.ID, st.Name) {
							changed = true
						}
					}
				}, func(e *schema.Expr) {
					switch e.Kind {
					case "assign":
						if e.Left != nil && e.Right != nil {
							tgts, isDyn := resolveFnVal(hf.ID, e.Right, 0)
							switch e.Left.Kind {
							case "local":
								if addFnTargets(fnValTargetsByFn, hf.ID, e.Left.Name, tgts) {
									changed = true
								}
								if isDyn && markFnDyn(hf.ID, e.Left.Name) {
									changed = true
								}
							case "env_var":
								owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
								if addFnTargets(fnValTargetsByFn, owner, e.Left.Name, tgts) {
									changed = true
								}
								if isDyn && markFnDyn(owner, e.Left.Name) {
									changed = true
								}
							case "global":
								if addGlobalTargets(e.Left.Target, tgts) {
									changed = true
								}
								if isDyn && !globalClosureDynamic[e.Left.Target] {
									globalClosureDynamic[e.Left.Target] = true
									changed = true
								}
							}
						}
					case "prop_set":
						if e.Name != "" && e.Right != nil {
							ownerType := e.OwnerType
							if ownerType == "" && e.Receiver != nil {
								ownerType = e.Receiver.Type
							}
							if recordDirectFieldTargets(hf.ID, ownerType, e.Name, e.Right, inCtor) {
								changed = true
							}
						}
					case "object_lit":
						if e.Type != "" {
							for _, p := range e.Props {
								if recordDirectFieldTargets(hf.ID, e.Type, p.Key, p.Value, true) {
									changed = true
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
	seedFieldClosuresMode = false

	fieldContainerClosures := map[string]map[string]bool{}
	fieldContainerDynamic := map[string]bool{}
	globalThisDyn := map[string]bool{}
	globalContainerClosures := map[string]map[string]bool{}
	globalContainerDynamic := map[string]bool{}
	globalContainerThisDyn := map[string]bool{}
	localContainerClosures := map[string]map[string]map[string]bool{}
	localContainerDynamic := map[string]map[string]bool{}
	localFieldContAlias := map[string]map[string]map[string]bool{}
	localGlobalContAlias := map[string]map[string]map[string]bool{}

	addStrSet := func(m map[string]map[string]bool, key string, vals []string) bool {
		if key == "" || len(vals) == 0 {
			return false
		}
		if m[key] == nil {
			m[key] = map[string]bool{}
		}
		changed := false
		for _, v := range vals {
			if v != "" && !m[key][v] {
				m[key][v] = true
				changed = true
			}
		}
		return changed
	}
	markLocalContDyn := func(fnID, name string) bool {
		if fnID == "" || name == "" {
			return false
		}
		if localContainerDynamic[fnID] == nil {
			localContainerDynamic[fnID] = map[string]bool{}
		}
		if !localContainerDynamic[fnID][name] {
			localContainerDynamic[fnID][name] = true
			return true
		}
		return false
	}

	fnReturnContClosures := map[string]map[string]bool{}
	fnReturnContDynamic := map[string]bool{}
	resolveMethodTargets := func(ownerType, methodName string) []string {
		if ownerType == "" || methodName == "" {
			return nil
		}
		var out []string
		seenFn := map[string]bool{}
		visited := map[string]bool{}
		var walkTD func(td *schema.TypeDecl)
		walkTD = func(td *schema.TypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if ms := c.findMethod(td, methodName, "method"); ms != nil && ms.FunctionID != "" && !seenFn[ms.FunctionID] {
				seenFn[ms.FunctionID] = true
				out = append(out, ms.FunctionID)
			}
			for _, sub := range subclasses[td.ID] {
				walkTD(sub)
			}
			if td.Kind == "interface" || td.Kind == "struct_lit" {
				for _, implID := range td.ImplementingID {
					walkTD(c.typeByID[implID])
				}
			}
		}
		for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
			arm := rawArm
			if base := c.readonlyViewBase[arm]; base != "" {
				arm = base
			}
			walkTD(c.typeByID[arm])
		}
		return out
	}

	var extractContClosures func(fnID string, e *schema.Expr, depth int) ([]string, bool)
	extractContClosures = func(fnID string, e *schema.Expr, depth int) ([]string, bool) {
		if e == nil || depth > 12 {
			return nil, false
		}
		switch e.Kind {
		case "array_lit", "tuple_lit":
			var out []string
			isDyn := false
			for _, a := range e.Args {
				t1, d1 := resolveFnVal(fnID, a, 0)
				out = append(out, t1...)
				if d1 {
					isDyn = true
				}
				t2, d2 := extractContClosures(fnID, a, depth+1)
				out = append(out, t2...)
				if d2 {
					isDyn = true
				}
			}
			return out, isDyn
		case "object_lit":
			var out []string
			isDyn := false
			for _, p := range e.Props {
				t1, d1 := resolveFnVal(fnID, p.Value, 0)
				out = append(out, t1...)
				if d1 {
					isDyn = true
				}
				t2, d2 := extractContClosures(fnID, p.Value, depth+1)
				out = append(out, t2...)
				if d2 {
					isDyn = true
				}
			}
			return out, isDyn
		case "local":
			var out []string
			if fnID != "" {
				for t := range localContainerClosures[fnID][e.Name] {
					out = append(out, t)
				}
				if localContainerDynamic[fnID][e.Name] {
					return out, true
				}
			}
			return out, false
		case "env_var":
			var out []string
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				for t := range localContainerClosures[owner][e.Name] {
					out = append(out, t)
				}
				if localContainerDynamic[owner][e.Name] {
					return out, true
				}
			}
			return out, false
		case "global":
			var out []string
			for t := range globalContainerClosures[e.Target] {
				out = append(out, t)
			}
			return out, globalContainerDynamic[e.Target]
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			var out []string
			isDyn := false
			for _, k := range fieldKeysForOwner(ownerT, e.Name) {
				for t := range fieldContainerClosures[k] {
					out = append(out, t)
				}
				if fieldContainerDynamic[k] {
					isDyn = true
				}
			}
			return out, isDyn
		case "cast", "non_null", "spread":
			return extractContClosures(fnID, e.Left, depth+1)
		case "ternary":
			t1, d1 := extractContClosures(fnID, e.Then, depth+1)
			t2, d2 := extractContClosures(fnID, e.Else, depth+1)
			return append(t1, t2...), d1 || d2
		case "nullish":
			t1, d1 := extractContClosures(fnID, e.Left, depth+1)
			t2, d2 := extractContClosures(fnID, e.Right, depth+1)
			return append(t1, t2...), d1 || d2
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				t1, d1 := extractContClosures(fnID, e.Left, depth+1)
				t2, d2 := extractContClosures(fnID, e.Right, depth+1)
				return append(t1, t2...), d1 || d2
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractContClosures(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "elem_get", "opt_elem":
			return extractContClosures(fnID, e.Receiver, depth+1)
		case "map_op":
			if e.Op == "get" {
				return extractContClosures(fnID, e.Receiver, depth+1)
			}
		case "call", "method_call", "super_method":
			var out []string
			isDyn := false
			addFromFn := func(cid string) {
				if cid == "" {
					return
				}
				for t := range fnReturnContClosures[cid] {
					out = append(out, t)
				}
				if fnReturnContDynamic[cid] {
					isDyn = true
				}
			}
			if e.Target != "" {
				addFromFn(e.Target)
			}
			if e.Kind == "method_call" && e.Name != "" {
				ownerT := e.OwnerType
				if ownerT == "" && e.Receiver != nil {
					ownerT = e.Receiver.Type
				}
				for _, cid := range resolveMethodTargets(ownerT, e.Name) {
					addFromFn(cid)
				}
			}
			return out, isDyn
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" || e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" {
				out, isDyn := extractContClosures(fnID, e.Receiver, depth+1)
				if e.Op == "concat" || e.Op == "splice" {
					for _, a := range e.Args {
						t1, d1 := resolveFnVal(fnID, a, 0)
						t2, d2 := extractContClosures(fnID, a, depth+1)
						out = append(out, t1...)
						out = append(out, t2...)
						if d1 || d2 {
							isDyn = true
						}
					}
				}
				return out, isDyn
			}
		}
		return nil, false
	}

	recordFieldClosure := func(fnID, ownerType, fieldName string, rhs *schema.Expr, inCtor bool) {
		if ownerType == "" || fieldName == "" || rhs == nil {
			return
		}
		tgts, isDyn := resolveFnVal(fnID, rhs, 0)
		contTgts, contDyn := extractContClosures(fnID, rhs, 0)
		for _, key := range fieldKeysForOwner(ownerType, fieldName) {
			if !inCtor {
				fieldMutatedOutsideCtor[key] = true
			}
			for _, tgt := range tgts {
				if tgt == "" {
					continue
				}
				if fieldClosureTargets[key] == nil {
					fieldClosureTargets[key] = map[string]bool{}
				}
				fieldClosureTargets[key][tgt] = true
			}
			if isDyn {
				fieldClosureDynamic[key] = true
			}
			addStrSet(fieldContainerClosures, key, contTgts)
			if contDyn {
				fieldContainerDynamic[key] = true
			}
		}
	}

	var storeIntoContRecv func(fnID string, recv *schema.Expr, tgts []string, isDyn bool, fromMethodOrCtor bool, depth int) bool
	storeIntoContRecv = func(fnID string, recv *schema.Expr, tgts []string, isDyn bool, fromMethodOrCtor bool, depth int) bool {
		if recv == nil || (len(tgts) == 0 && !isDyn) || depth > 16 {
			return false
		}
		changed := false
		switch recv.Kind {
		case "cast", "non_null":
			return storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
		case "elem_get", "opt_elem":
			return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
		case "map_op":
			if recv.Op == "get" {
				return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "arr_op":
			if recv.Op == "at" || recv.Op == "find" || recv.Op == "pop" || recv.Op == "shift" || recv.Op == "slice" || recv.Op == "concat" || recv.Op == "filter" || recv.Op == "reverse" || recv.Op == "splice" {
				return storeIntoContRecv(fnID, recv.Receiver, tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "ternary":
			c1 := storeIntoContRecv(fnID, recv.Then, tgts, isDyn, fromMethodOrCtor, depth+1)
			c2 := storeIntoContRecv(fnID, recv.Else, tgts, isDyn, fromMethodOrCtor, depth+1)
			return c1 || c2
		case "nullish":
			c1 := storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
			c2 := storeIntoContRecv(fnID, recv.Right, tgts, isDyn, fromMethodOrCtor, depth+1)
			return c1 || c2
		case "binary":
			if recv.Op == "&&" || recv.Op == "||" {
				c1 := storeIntoContRecv(fnID, recv.Left, tgts, isDyn, fromMethodOrCtor, depth+1)
				c2 := storeIntoContRecv(fnID, recv.Right, tgts, isDyn, fromMethodOrCtor, depth+1)
				return c1 || c2
			}
		case "seq":
			if len(recv.Args) > 0 {
				return storeIntoContRecv(fnID, recv.Args[len(recv.Args)-1], tgts, isDyn, fromMethodOrCtor, depth+1)
			}
		case "prop_get", "opt_prop":
			ownerT := recv.OwnerType
			if ownerT == "" && recv.Receiver != nil {
				ownerT = recv.Receiver.Type
			}
			for _, key := range fieldKeysForOwner(ownerT, recv.Name) {
				if addStrSet(fieldContainerClosures, key, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[key] {
					fieldContainerDynamic[key] = true
					changed = true
				}
			}
		case "global":
			if addStrSet(globalContainerClosures, recv.Target, tgts) {
				changed = true
			}
			if isDyn {
				if !globalContainerDynamic[recv.Target] {
					globalContainerDynamic[recv.Target] = true
					changed = true
				}
				if fromMethodOrCtor && !globalContainerThisDyn[recv.Target] {
					globalContainerThisDyn[recv.Target] = true
					changed = true
				}
			}
		case "local":
			if addFnTargets(localContainerClosures, fnID, recv.Name, tgts) {
				changed = true
			}
			if isDyn && markLocalContDyn(fnID, recv.Name) {
				changed = true
			}
			for fKey := range localFieldContAlias[fnID][recv.Name] {
				if addStrSet(fieldContainerClosures, fKey, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[fKey] {
					fieldContainerDynamic[fKey] = true
					changed = true
				}
			}
			for gID := range localGlobalContAlias[fnID][recv.Name] {
				if addStrSet(globalContainerClosures, gID, tgts) {
					changed = true
				}
				if isDyn {
					if !globalContainerDynamic[gID] {
						globalContainerDynamic[gID] = true
						changed = true
					}
					if fromMethodOrCtor && !globalContainerThisDyn[gID] {
						globalContainerThisDyn[gID] = true
						changed = true
					}
				}
			}
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, recv.EnvDepth)
			if addFnTargets(localContainerClosures, owner, recv.Name, tgts) {
				changed = true
			}
			if isDyn && markLocalContDyn(owner, recv.Name) {
				changed = true
			}
			for fKey := range localFieldContAlias[owner][recv.Name] {
				if addStrSet(fieldContainerClosures, fKey, tgts) {
					changed = true
				}
				if isDyn && !fieldContainerDynamic[fKey] {
					fieldContainerDynamic[fKey] = true
					changed = true
				}
			}
			for gID := range localGlobalContAlias[owner][recv.Name] {
				if addStrSet(globalContainerClosures, gID, tgts) {
					changed = true
				}
				if isDyn {
					if !globalContainerDynamic[gID] {
						globalContainerDynamic[gID] = true
						changed = true
					}
					if fromMethodOrCtor && !globalContainerThisDyn[gID] {
						globalContainerThisDyn[gID] = true
						changed = true
					}
				}
			}
		}
		return changed
	}

	recordContStore := func(fnID string, recv *schema.Expr, vals []*schema.Expr, fromMethodOrCtor bool) bool {
		if recv == nil || len(vals) == 0 {
			return false
		}
		var tgts []string
		isDyn := false
		for _, v := range vals {
			if v == nil {
				continue
			}
			t1, d1 := resolveFnVal(fnID, v, 0)
			t2, d2 := extractContClosures(fnID, v, 0)
			tgts = append(tgts, t1...)
			tgts = append(tgts, t2...)
			if d1 || d2 {
				isDyn = true
			}
		}
		return storeIntoContRecv(fnID, recv, tgts, isDyn, fromMethodOrCtor, 0)
	}

	// Pre-record local aliases pointing to field containers (`const a = this.cbs`, `const a = this.mp.get("k")`, `const a = this.arr2d[0]`)
	// and global containers (`const a = gArr`) across multi-hop local/env_var chains.
	var recordContAlias func(dstFnID, varName, srcFnID string, rhs *schema.Expr, depth int) bool
	recordContAlias = func(dstFnID, varName, srcFnID string, rhs *schema.Expr, depth int) bool {
		if dstFnID == "" || varName == "" || rhs == nil || depth > 16 {
			return false
		}
		changed := false
		switch rhs.Kind {
		case "cast", "non_null":
			return recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
		case "elem_get", "opt_elem":
			return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
		case "map_op":
			if rhs.Op == "get" {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
			}
		case "arr_op":
			if rhs.Op == "at" || rhs.Op == "find" || rhs.Op == "pop" || rhs.Op == "shift" || rhs.Op == "slice" || rhs.Op == "concat" || rhs.Op == "filter" || rhs.Op == "reverse" || rhs.Op == "splice" {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Receiver, depth+1)
			}
		case "ternary":
			c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Then, depth+1)
			c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Else, depth+1)
			return c1 || c2
		case "nullish":
			c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
			c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Right, depth+1)
			return c1 || c2
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				c1 := recordContAlias(dstFnID, varName, srcFnID, rhs.Left, depth+1)
				c2 := recordContAlias(dstFnID, varName, srcFnID, rhs.Right, depth+1)
				return c1 || c2
			}
		case "seq":
			if len(rhs.Args) > 0 {
				return recordContAlias(dstFnID, varName, srcFnID, rhs.Args[len(rhs.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop":
			ownerT := rhs.OwnerType
			if ownerT == "" && rhs.Receiver != nil {
				ownerT = rhs.Receiver.Type
			}
			for _, k := range fieldKeysForOwner(ownerT, rhs.Name) {
				if addFnTargets(localFieldContAlias, dstFnID, varName, []string{k}) {
					changed = true
				}
			}
		case "global":
			if rhs.Target != "" {
				if addFnTargets(localGlobalContAlias, dstFnID, varName, []string{rhs.Target}) {
					changed = true
				}
			}
		case "local":
			var fks []string
			for fk := range localFieldContAlias[srcFnID][rhs.Name] {
				fks = append(fks, fk)
			}
			if addFnTargets(localFieldContAlias, dstFnID, varName, fks) {
				changed = true
			}
			var gids []string
			for gid := range localGlobalContAlias[srcFnID][rhs.Name] {
				gids = append(gids, gid)
			}
			if addFnTargets(localGlobalContAlias, dstFnID, varName, gids) {
				changed = true
			}
		case "env_var":
			owner := ownerFrameForEnvVar(srcFnID, rhs.EnvDepth)
			var fks []string
			for fk := range localFieldContAlias[owner][rhs.Name] {
				fks = append(fks, fk)
			}
			if addFnTargets(localFieldContAlias, dstFnID, varName, fks) {
				changed = true
			}
			var gids []string
			for gid := range localGlobalContAlias[owner][rhs.Name] {
				gids = append(gids, gid)
			}
			if addFnTargets(localGlobalContAlias, dstFnID, varName, gids) {
				changed = true
			}
		}
		return changed
	}
	for {
		aliasChanged := false
		for _, hf := range c.functions {
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if recordContAlias(hf.ID, st.Name, hf.ID, st.Expr, 0) {
						aliasChanged = true
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && e.Right != nil {
					if e.Left.Kind == "local" {
						if recordContAlias(hf.ID, e.Left.Name, hf.ID, e.Right, 0) {
							aliasChanged = true
						}
					} else if e.Left.Kind == "env_var" {
						if recordContAlias(ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth), e.Left.Name, hf.ID, e.Right, 0) {
							aliasChanged = true
						}
					}
				}
			})
		}
		if !aliasChanged {
			break
		}
	}

	isMutableContainerType := func(ty string) bool {
		for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
			if _, ok := types.ParseGenericArg(arm, "Array"); ok {
				return true
			}
			if _, _, ok := types.ParseTwoGenericArgs(arm, "Map"); ok {
				return true
			}
			if _, ok := types.ParseGenericArg(arm, "Set"); ok {
				return true
			}
		}
		return false
	}

	// Fixed-point propagate container closures across globals, locals, fields, container mutation ops, returns, and helper calls.
	for {
		changed := false
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				ct, cd := extractContClosures("", g.InitExpr, 0)
				if addStrSet(globalContainerClosures, g.ID, ct) {
					changed = true
				}
				if cd && !globalContainerDynamic[g.ID] {
					globalContainerDynamic[g.ID] = true
					changed = true
				}
			}
		}
		for _, hf := range c.functions {
			fromMethodOrCtor := hf.OwnerClass != ""
			inCtor := hf.Kind == "constructor"
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					ct, cd := extractContClosures(hf.ID, st.Expr, 0)
					if addFnTargets(localContainerClosures, hf.ID, st.Name, ct) {
						changed = true
					}
					if cd && markLocalContDyn(hf.ID, st.Name) {
						changed = true
					}
				} else if st.Kind == "return" && st.Expr != nil {
					ct, cd := extractContClosures(hf.ID, st.Expr, 0)
					if addStrSet(fnReturnContClosures, hf.ID, ct) {
						changed = true
					}
					if cd && !fnReturnContDynamic[hf.ID] {
						fnReturnContDynamic[hf.ID] = true
						changed = true
					}
				}
			}, func(e *schema.Expr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && e.Right != nil {
						if e.Left.Kind == "global" && fromMethodOrCtor {
							if _, isDyn := resolveFnVal(hf.ID, e.Right, 0); isDyn && !globalThisDyn[e.Left.Target] {
								globalThisDyn[e.Left.Target] = true
								changed = true
							}
						}
						ct, cd := extractContClosures(hf.ID, e.Right, 0)
						switch e.Left.Kind {
						case "local":
							if addFnTargets(localContainerClosures, hf.ID, e.Left.Name, ct) {
								changed = true
							}
							if cd && markLocalContDyn(hf.ID, e.Left.Name) {
								changed = true
							}
						case "env_var":
							owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
							if addFnTargets(localContainerClosures, owner, e.Left.Name, ct) {
								changed = true
							}
							if cd && markLocalContDyn(owner, e.Left.Name) {
								changed = true
							}
						case "global":
							if addStrSet(globalContainerClosures, e.Left.Target, ct) {
								changed = true
							}
							if cd {
								if !globalContainerDynamic[e.Left.Target] {
									globalContainerDynamic[e.Left.Target] = true
									changed = true
								}
								if fromMethodOrCtor && !globalContainerThisDyn[e.Left.Target] {
									globalContainerThisDyn[e.Left.Target] = true
									changed = true
								}
							}
						}
					}
				case "prop_set":
					if e.Name != "" && e.Right != nil {
						ownerType := e.OwnerType
						if ownerType == "" && e.Receiver != nil {
							ownerType = e.Receiver.Type
						}
						recordFieldClosure(hf.ID, ownerType, e.Name, e.Right, inCtor)
					}
				case "object_lit":
					if e.Type != "" {
						for _, p := range e.Props {
							recordFieldClosure(hf.ID, e.Type, p.Key, p.Value, true)
						}
					}
				case "arr_op":
					if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "map_op":
					if e.Op == "set" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "set_op":
					if e.Op == "add" {
						if recordContStore(hf.ID, e.Receiver, e.Args, fromMethodOrCtor) {
							changed = true
						}
					}
				case "elem_set":
					rhs := e.Right
					if rhs == nil && len(e.Args) > 0 {
						rhs = e.Args[len(e.Args)-1]
					}
					if rhs != nil && recordContStore(hf.ID, e.Receiver, []*schema.Expr{rhs}, fromMethodOrCtor) {
						changed = true
					}
				case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor":
					var callees []string
					isUnknownCallee := false
					switch e.Kind {
					case "call", "super_method", "super_ctor":
						if e.Target != "" && !strings.HasPrefix(e.Target, "extern:") {
							callees = append(callees, e.Target)
						} else {
							isUnknownCallee = true
						}
					case "new":
						cid := e.Target
						if cid == "" {
							if td := c.typeByID[e.Type]; td != nil {
								cid = td.ConstructorID
							}
						}
						if cid != "" {
							callees = append(callees, cid)
						}
					case "method_call":
						if e.Target != "" && !strings.HasPrefix(e.Target, "extern:") {
							callees = append(callees, e.Target)
						}
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						mt := resolveMethodTargets(ownerT, e.Name)
						callees = append(callees, mt...)
						if len(callees) == 0 && ownerT != "" && e.Name != "" {
							isUnknownCallee = true
						}
					case "call_indirect", "opt_call":
						ct, cd := resolveFnVal(hf.ID, e.Receiver, 0)
						callees = append(callees, ct...)
						if cd || len(callees) == 0 {
							isUnknownCallee = true
						}
					}
					for _, cid := range callees {
						cf := c.fnByID[cid]
						if cf == nil {
							continue
						}
						pOff := 0
						if len(cf.Params) > 0 && cf.Params[0].Name == "this" {
							pOff = 1
						}
						for i, a := range e.Args {
							if a == nil || i+pOff >= len(cf.Params) {
								continue
							}
							pname := cf.Params[i+pOff].Name
							if pname == "" {
								continue
							}
							// Forward: container closures passed from caller into callee parameter.
							ct, cd := extractContClosures(hf.ID, a, 0)
							if addFnTargets(localContainerClosures, cf.ID, pname, ct) {
								changed = true
							}
							if cd && markLocalContDyn(cf.ID, pname) {
								changed = true
							}
							// Backward: closures pushed into callee's mutable container parameter flow back to caller's container arg.
							var backTgts []string
							for t := range localContainerClosures[cf.ID][pname] {
								backTgts = append(backTgts, t)
							}
							backDyn := localContainerDynamic[cf.ID][pname]
							if len(backTgts) > 0 || backDyn {
								if storeIntoContRecv(hf.ID, a, backTgts, backDyn, fromMethodOrCtor, 0) {
									changed = true
								}
							}
						}
					}
					if isUnknownCallee {
						for _, a := range e.Args {
							if a != nil && isMutableContainerType(a.Type) {
								if storeIntoContRecv(hf.ID, a, nil, true, fromMethodOrCtor, 0) {
									changed = true
								}
							}
						}
					}
				}
			})
		}
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				schema.WalkExpr(g.InitExpr, func(e *schema.Expr) {
					if e.Kind == "prop_set" && e.Name != "" && e.Right != nil {
						ownerType := e.OwnerType
						if ownerType == "" && e.Receiver != nil {
							ownerType = e.Receiver.Type
						}
						recordFieldClosure("", ownerType, e.Name, e.Right, true)
					} else if e.Kind == "object_lit" && e.Type != "" {
						for _, p := range e.Props {
							recordFieldClosure("", e.Type, p.Key, p.Value, true)
						}
					}
				})
			}
		}
		if !changed {
			break
		}
	}

	return &tsfgFieldClosureIndex{
		c:                       c,
		subclasses:              subclasses,
		implToSupertypes:        implToSupertypes,
		fieldClosureTargets:     fieldClosureTargets,
		fieldClosureDynamic:     fieldClosureDynamic,
		fieldMutatedOutsideCtor: fieldMutatedOutsideCtor,
		fieldContainerClosures:  fieldContainerClosures,
		fieldContainerDynamic:   fieldContainerDynamic,
		globalClosureTargets:    globalClosureTargets,
		globalClosureDynamic:    globalClosureDynamic,
		globalThisDyn:           globalThisDyn,
		globalContainerClosures: globalContainerClosures,
		globalContainerDynamic:  globalContainerDynamic,
		globalContainerThisDyn:  globalContainerThisDyn,
		localContainerClosures:  localContainerClosures,
		localContainerDynamic:   localContainerDynamic,
		resolveFnVal:            resolveFnVal,
		extractContClosures:     extractContClosures,
	}
}
