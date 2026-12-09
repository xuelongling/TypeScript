// SPDX-License-Identifier: Apache-2.0
// Readonly mutation analysis context setup and closure/object-literal pre-resolution.
package hir

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

type readonlyMutCtx struct {
	c                             *hirCompiler
	fieldIdx                      *tsfgFieldClosureIndex
	collectFieldClosures          func(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool)
	resolveReturnFnVal            func(fnID string, e *schema.Expr, depth int) ([]string, bool)
	mutatesThis                   map[string]bool
	returnEscapesMutable          map[string]bool
	thisMethodCallsSet            map[string]map[string]bool
	thisVirtualCallsSet           map[string]map[string]bool
	thisAliasesByFn               map[string]map[string]bool
	thisContainersByFn            map[string]map[string]bool
	thisFieldAliasesByFn          map[string]map[string]bool
	thisClosureAliasesByFn        map[string]map[string]map[string]bool
	thisDynClosureAliasesByFn     map[string]map[string]bool
	thisContClosureAliasesByFn    map[string]map[string]map[string]bool
	thisDynContClosureAliasesByFn map[string]map[string]bool
	thisEnvVarsByFn               map[string]map[string]bool
	thisGlobalAliasesByFn         map[string]map[string]bool
	thisGlobalContainersByFn      map[string]map[string]bool
	thisContainerEnvByFn          map[string]map[string]bool
	thisFieldEnvByFn              map[string]map[string]bool
	thisClosureEnvByFn            map[string]map[string]map[string]bool
	thisDynClosureEnvByFn         map[string]map[string]bool
	thisContClosureEnvByFn        map[string]map[string]map[string]bool
	thisDynContClosureEnvByFn     map[string]map[string]bool
	closureParent                 map[string]string
	objLitClosures                map[string]map[string]bool
	subclasses                    map[string][]*schema.TypeDecl
	localObjFnsByFn               map[string]map[string]map[string]bool
	contObjFnsByFn                map[string]map[string]map[string]bool
	globalObjFns                  map[string]map[string]bool
	globalContObjFns              map[string]map[string]bool
	ctorGlobalThisAliases         map[string]map[string]bool
	ctorGlobalThisContainers      map[string]map[string]bool
	fnOwnerClasses                map[string]map[string]bool
	ownerFrameForEnvVar           func(fnID string, envDepth int) string
	resolveExprFnTargets          func(fnID string, e *schema.Expr, depth int) []string
	isMutatingArrOp               func(op string) bool
	isMutatingMapOp               func(op string) bool
	isMutatingSetOp               func(op string) bool
	isNonScalarRefType            func(ty string) bool
	isAllReadonlyOrImmutableType  func(ty string, depth int, visited map[string]bool) bool
	isDeepReadonly                func(ty string) bool
	collectOwnerContainerClosures func(ownerType, propName string) ([]string, bool)
	collectOwnerFieldClosures     func(ownerType, propName string) ([]string, bool)
	ownerClassesForFn             func(fnID string) []string
	markCtorGlobal                func(m map[string]map[string]bool, fnID, gid string) bool
}

func (c *hirCompiler) initReadonlyMutCtx(fieldIdx *tsfgFieldClosureIndex) *readonlyMutCtx {
	var collectFieldClosures func(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool)
	var resolveReturnFnVal func(fnID string, e *schema.Expr, depth int) ([]string, bool)
	if fieldIdx != nil {
		collectFieldClosures = fieldIdx.collectForReadonly
		resolveReturnFnVal = fieldIdx.resolveFnVal
	}
	// Identify all instance methods and `this`-capturing (or `this`-alias / `this`-field-alias capturing) closures
	// that directly or transitively mutate `this` (including via ternaries, logical/nullish/seq/non_null wrappers,
	// containers/destructuring, `for..of`, `new Wrap(this)`, `mutSpan(this.xs, ...)`, local aliases to `this.<field>`
	// containers, container mutator ops `arr_op`/`map_op`/`set_op`, arrow-field calls `this.cb()`, virtual overrides,
	// getters, arbitrary-depth nested closures, or escaping `this` into non-readonly or mixed unions).
	mutatesThis := map[string]bool{}
	returnEscapesMutable := map[string]bool{}
	thisMethodCallsSet := map[string]map[string]bool{}
	thisVirtualCallsSet := map[string]map[string]bool{}
	thisAliasesByFn := map[string]map[string]bool{}
	thisContainersByFn := map[string]map[string]bool{}
	thisFieldAliasesByFn := map[string]map[string]bool{}
	thisClosureAliasesByFn := map[string]map[string]map[string]bool{}
	thisDynClosureAliasesByFn := map[string]map[string]bool{}
	thisContClosureAliasesByFn := map[string]map[string]map[string]bool{}
	thisDynContClosureAliasesByFn := map[string]map[string]bool{}
	thisEnvVarsByFn := map[string]map[string]bool{}
	thisGlobalAliasesByFn := map[string]map[string]bool{}
	thisGlobalContainersByFn := map[string]map[string]bool{}
	thisContainerEnvByFn := map[string]map[string]bool{}
	thisFieldEnvByFn := map[string]map[string]bool{}
	thisClosureEnvByFn := map[string]map[string]map[string]bool{}
	thisDynClosureEnvByFn := map[string]map[string]bool{}
	thisContClosureEnvByFn := map[string]map[string]map[string]bool{}
	thisDynContClosureEnvByFn := map[string]map[string]bool{}
	closureParent := map[string]string{}
	objLitClosures := map[string]map[string]bool{}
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
	addObjFnSet := func(m map[string]map[string]bool, key string, fns []string) bool {
		if key == "" || len(fns) == 0 {
			return false
		}
		if m[key] == nil {
			m[key] = map[string]bool{}
		}
		changed := false
		for _, fnID := range fns {
			if fnID != "" && !m[key][fnID] {
				m[key][fnID] = true
				changed = true
			}
		}
		return changed
	}
	mapKeys := func(m map[string]bool) []string {
		if len(m) == 0 {
			return nil
		}
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	ensureFnObjMap := func(root map[string]map[string]map[string]bool, fnID string) map[string]map[string]bool {
		if root[fnID] == nil {
			root[fnID] = map[string]map[string]bool{}
		}
		return root[fnID]
	}

	// Pre-resolve closure/fn_ref values held in local/env_var/global bindings (e.g. `const mutFn = () => ...; box = { inc: mutFn }`).
	fnValTargetsByFn := map[string]map[string]map[string]bool{}
	globalFnValTargets := map[string]map[string]bool{}
	var resolveExprFnTargets func(fnID string, e *schema.Expr, depth int) []string
	resolveExprFnTargets = func(fnID string, e *schema.Expr, depth int) []string {
		if e == nil || depth > 12 {
			return nil
		}
		switch e.Kind {
		case "closure", "fn_ref":
			if e.Target != "" {
				return []string{e.Target}
			}
		case "local":
			if fnID != "" {
				return mapKeys(fnValTargetsByFn[fnID][e.Name])
			}
		case "env_var":
			if fnID != "" {
				owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
				return mapKeys(fnValTargetsByFn[owner][e.Name])
			}
		case "global":
			return mapKeys(globalFnValTargets[e.Target])
		case "cast", "non_null":
			return resolveExprFnTargets(fnID, e.Left, depth+1)
		case "ternary":
			return append(resolveExprFnTargets(fnID, e.Then, depth+1), resolveExprFnTargets(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(resolveExprFnTargets(fnID, e.Left, depth+1), resolveExprFnTargets(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(resolveExprFnTargets(fnID, e.Left, depth+1), resolveExprFnTargets(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return resolveExprFnTargets(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		}
		return nil
	}
	for {
		changed := false
		for _, g := range c.globals {
			if g != nil && g.InitExpr != nil {
				if addObjFnSet(globalFnValTargets, g.ID, resolveExprFnTargets("", g.InitExpr, 0)) {
					changed = true
				}
			}
		}
		for _, hf := range c.functions {
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, hf.ID), st.Name, resolveExprFnTargets(hf.ID, st.Expr, 0)) {
						changed = true
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && e.Right != nil {
					tgts := resolveExprFnTargets(hf.ID, e.Right, 0)
					switch e.Left.Kind {
					case "local":
						if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, hf.ID), e.Left.Name, tgts) {
							changed = true
						}
					case "env_var":
						owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						if addObjFnSet(ensureFnObjMap(fnValTargetsByFn, owner), e.Left.Name, tgts) {
							changed = true
						}
					case "global":
						if addObjFnSet(globalFnValTargets, e.Left.Target, tgts) {
							changed = true
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}

	extractAnyClosures := func(fnID string, e *schema.Expr) []string {
		if e == nil {
			return nil
		}
		var out []string
		seen := map[string]bool{}
		for _, tgt := range resolveExprFnTargets(fnID, e, 0) {
			if tgt != "" && !seen[tgt] {
				seen[tgt] = true
				out = append(out, tgt)
			}
		}
		if fieldIdx != nil && fieldIdx.extractContClosures != nil {
			contTgts, _ := fieldIdx.extractContClosures(fnID, e, 0)
			for _, tgt := range contTgts {
				if tgt != "" && !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
		}
		return out
	}

	olAttachedFns := func(fnID string, ol *schema.Expr) []string {
		if ol == nil || ol.Kind != "object_lit" {
			return nil
		}
		var fns []string
		seen := map[string]bool{}
		for _, p := range ol.Props {
			for _, tgt := range extractAnyClosures(fnID, p.Value) {
				if tgt != "" && !seen[tgt] {
					seen[tgt] = true
					fns = append(fns, tgt)
				}
			}
		}
		if td := c.typeByID[ol.Type]; td != nil {
			for _, ms := range td.Methods {
				if ms.FunctionID != "" && !seen[ms.FunctionID] {
					seen[ms.FunctionID] = true
					fns = append(fns, ms.FunctionID)
				}
			}
		}
		return fns
	}
	recordObjPropClosure := func(typeIDs []string, propName string, tgts []string) {
		for _, cid := range tgts {
			if cid == "" {
				continue
			}
			for _, tid := range typeIDs {
				if tid == "" {
					continue
				}
				if base := c.readonlyViewBase[tid]; base != "" {
					tid = base
				}
				k := tid + "#" + propName
				if objLitClosures[k] == nil {
					objLitClosures[k] = map[string]bool{}
				}
				objLitClosures[k][cid] = true
			}
		}
	}
	var registerObjLitClosures func(fnID, targetType string, rhs *schema.Expr, depth int)
	registerObjLitClosures = func(fnID, targetType string, rhs *schema.Expr, depth int) {
		if rhs == nil || depth > 16 {
			return
		}
		switch rhs.Kind {
		case "cast", "non_null":
			nextT := targetType
			if rhs.Kind == "cast" && rhs.Type != "" {
				registerObjLitClosures(fnID, rhs.Type, rhs.Left, depth+1)
			}
			registerObjLitClosures(fnID, nextT, rhs.Left, depth+1)
			return
		case "ternary":
			registerObjLitClosures(fnID, targetType, rhs.Then, depth+1)
			registerObjLitClosures(fnID, targetType, rhs.Else, depth+1)
			return
		case "nullish":
			registerObjLitClosures(fnID, targetType, rhs.Left, depth+1)
			registerObjLitClosures(fnID, targetType, rhs.Right, depth+1)
			return
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				registerObjLitClosures(fnID, targetType, rhs.Left, depth+1)
				registerObjLitClosures(fnID, targetType, rhs.Right, depth+1)
			}
			return
		case "seq":
			if len(rhs.Args) > 0 {
				registerObjLitClosures(fnID, targetType, rhs.Args[len(rhs.Args)-1], depth+1)
			}
			return
		case "tuple_lit":
			tupT := targetType
			if tupT == "" {
				tupT = rhs.Type
			}
			elems := types.ParseTupleTypes(tupT)
			if len(elems) == 0 && rhs.Type != "" && rhs.Type != tupT {
				elems = types.ParseTupleTypes(rhs.Type)
			}
			for i, a := range rhs.Args {
				elT := ""
				if i < len(elems) {
					elT = elems[i]
				}
				registerObjLitClosures(fnID, elT, a, depth+1)
			}
			return
		case "array_lit":
			arrT := targetType
			if arrT == "" {
				arrT = rhs.Type
			}
			elT, _, _ := types.ParseArrayLikeElem(arrT)
			if elT == "" && rhs.Type != "" && rhs.Type != arrT {
				elT, _, _ = types.ParseArrayLikeElem(rhs.Type)
			}
			for _, a := range rhs.Args {
				registerObjLitClosures(fnID, elT, a, depth+1)
			}
			return
		case "object_lit":
		default:
			return
		}
		var typeIDs []string
		if rhs.Type != "" {
			typeIDs = append(typeIDs, types.SplitUnionTopLevel(rhs.Type)...)
		}
		if targetType != "" && targetType != rhs.Type {
			typeIDs = append(typeIDs, types.SplitUnionTopLevel(targetType)...)
		}
		for _, p := range rhs.Props {
			if p.Value == nil {
				continue
			}
			if tgts := resolveExprFnTargets(fnID, p.Value, 0); len(tgts) > 0 {
				recordObjPropClosure(typeIDs, p.Key, tgts)
			} else {
				propTarget := ""
				for _, tid := range typeIDs {
					if td := c.typeByID[tid]; td != nil {
						if fi := schema.FindFieldIndex(td, p.Key); fi >= 0 {
							propTarget = td.Fields[fi].Type
							break
						}
					}
				}
				registerObjLitClosures(fnID, propTarget, p.Value, depth+1)
			}
		}
	}

	globalObjFns := map[string]map[string]bool{}
	globalContObjFns := map[string]map[string]bool{}
	rootRecvTarget := func(e *schema.Expr) (localName string, globalID string) {
		for e != nil {
			switch e.Kind {
			case "local":
				return e.Name, ""
			case "env_var":
				if e.EnvDepth == 0 {
					return e.Name, ""
				}
				return "", ""
			case "global":
				return "", e.Target
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				e = e.Receiver
			case "cast", "non_null":
				e = e.Left
			default:
				return "", ""
			}
		}
		return "", ""
	}
	extractGlobalObjFns := func(e *schema.Expr) (direct []string, cont []string) {
		var walkDirect func(ex *schema.Expr, depth int)
		var walkCont func(ex *schema.Expr, depth int)
		walkDirect = func(ex *schema.Expr, depth int) {
			if ex == nil || depth > 16 {
				return
			}
			switch ex.Kind {
			case "object_lit":
				direct = append(direct, olAttachedFns("", ex)...)
			case "global":
				direct = append(direct, mapKeys(globalObjFns[ex.Target])...)
			case "cast", "non_null":
				walkDirect(ex.Left, depth+1)
			case "ternary":
				walkDirect(ex.Then, depth+1)
				walkDirect(ex.Else, depth+1)
			case "nullish":
				walkDirect(ex.Left, depth+1)
				walkDirect(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkDirect(ex.Left, depth+1)
					walkDirect(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkDirect(ex.Args[len(ex.Args)-1], depth+1)
				}
			case "prop_get", "opt_prop", "elem_get", "opt_elem":
				walkCont(ex.Receiver, depth+1)
			}
		}
		walkCont = func(ex *schema.Expr, depth int) {
			if ex == nil || depth > 16 {
				return
			}
			switch ex.Kind {
			case "global":
				cont = append(cont, mapKeys(globalContObjFns[ex.Target])...)
			case "array_lit", "tuple_lit":
				for _, a := range ex.Args {
					prevD := len(direct)
					walkDirect(a, depth+1)
					cont = append(cont, direct[prevD:]...)
					direct = direct[:prevD]
					walkCont(a, depth+1)
				}
			case "object_lit":
				for _, p := range ex.Props {
					prevD := len(direct)
					walkDirect(p.Value, depth+1)
					cont = append(cont, direct[prevD:]...)
					direct = direct[:prevD]
					walkCont(p.Value, depth+1)
				}
			case "cast", "non_null":
				walkCont(ex.Left, depth+1)
			case "ternary":
				walkCont(ex.Then, depth+1)
				walkCont(ex.Else, depth+1)
			case "nullish":
				walkCont(ex.Left, depth+1)
				walkCont(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkCont(ex.Left, depth+1)
					walkCont(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkCont(ex.Args[len(ex.Args)-1], depth+1)
				}
			case "prop_get", "opt_prop", "elem_get", "opt_elem":
				walkCont(ex.Receiver, depth+1)
			}
		}
		walkDirect(e, 0)
		walkCont(e, 0)
		return direct, cont
	}
	for _, g := range c.globals {
		if g != nil && g.InitExpr != nil {
			registerObjLitClosures("", g.Type, g.InitExpr, 0)
			dFns, cFns := extractGlobalObjFns(g.InitExpr)
			addObjFnSet(globalObjFns, g.ID, dFns)
			addObjFnSet(globalContObjFns, g.ID, cFns)
			if g.Name != "" {
				for _, cid := range dFns {
					if thisEnvVarsByFn[cid] == nil {
						thisEnvVarsByFn[cid] = map[string]bool{}
					}
					thisEnvVarsByFn[cid][g.Name] = true
				}
				for _, cid := range cFns {
					if thisContainerEnvByFn[cid] == nil {
						thisContainerEnvByFn[cid] = map[string]bool{}
					}
					thisContainerEnvByFn[cid][g.Name] = true
				}
			}
		}
	}
	rootRecvFrameTarget := func(fnID string, e *schema.Expr) (ownerFnID string, localName string, globalID string, isDirectRecv bool) {
		direct := true
		for e != nil {
			switch e.Kind {
			case "local":
				return fnID, e.Name, "", direct
			case "env_var":
				return ownerFrameForEnvVar(fnID, e.EnvDepth), e.Name, "", direct
			case "global":
				return "", "", e.Target, direct
			case "prop_get", "elem_get", "opt_prop", "opt_elem":
				direct = false
				e = e.Receiver
			case "map_op":
				if e.Op == "get" {
					direct = false
					e = e.Receiver
					continue
				}
				return "", "", "", false
			case "arr_op":
				if e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" || e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
					direct = false
					e = e.Receiver
					continue
				}
				return "", "", "", false
			case "cast", "non_null":
				e = e.Left
			default:
				return "", "", "", false
			}
		}
		return "", "", "", false
	}
	_ = rootRecvTarget

	type frameVarKey struct {
		fnID string
		name string
	}
	localObjFnsByFn := map[string]map[string]map[string]bool{}
	contObjFnsByFn := map[string]map[string]map[string]bool{}
	frameAliasEdges := map[frameVarKey][]frameVarKey{}
	linkFrameAlias := func(a, b frameVarKey) {
		if a.fnID == "" || a.name == "" || b.fnID == "" || b.name == "" || a == b {
			return
		}
		if !slices.Contains(frameAliasEdges[a], b) {
			frameAliasEdges[a] = append(frameAliasEdges[a], b)
		}
		if !slices.Contains(frameAliasEdges[b], a) {
			frameAliasEdges[b] = append(frameAliasEdges[b], a)
		}
	}
	addObjFnsWithAliases := func(root map[string]map[string]map[string]bool, start frameVarKey, fns []string) bool {
		if start.fnID == "" || start.name == "" || len(fns) == 0 {
			return false
		}
		changed := false
		visited := map[frameVarKey]bool{start: true}
		queue := []frameVarKey{start}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			if addObjFnSet(ensureFnObjMap(root, v.fnID), v.name, fns) {
				changed = true
			}
			for _, nb := range frameAliasEdges[v] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
		return changed
	}
	var collectDirectLocalNames func(fnID string, e *schema.Expr, out *[]frameVarKey, depth int)
	collectDirectLocalNames = func(fnID string, e *schema.Expr, out *[]frameVarKey, depth int) {
		if e == nil || depth > 12 {
			return
		}
		switch e.Kind {
		case "local":
			*out = append(*out, frameVarKey{fnID: fnID, name: e.Name})
		case "env_var":
			*out = append(*out, frameVarKey{fnID: ownerFrameForEnvVar(fnID, e.EnvDepth), name: e.Name})
		case "cast", "non_null":
			collectDirectLocalNames(fnID, e.Left, out, depth+1)
		case "ternary":
			collectDirectLocalNames(fnID, e.Then, out, depth+1)
			collectDirectLocalNames(fnID, e.Else, out, depth+1)
		case "nullish":
			collectDirectLocalNames(fnID, e.Left, out, depth+1)
			collectDirectLocalNames(fnID, e.Right, out, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				collectDirectLocalNames(fnID, e.Left, out, depth+1)
				collectDirectLocalNames(fnID, e.Right, out, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				collectDirectLocalNames(fnID, e.Args[len(e.Args)-1], out, depth+1)
			}
		}
	}

	contOwnerLocal := map[frameVarKey][]frameVarKey{}
	contOwnerGlobal := map[frameVarKey][]string{}
	addContOwnerLocal := func(child, parent frameVarKey) bool {
		if child.fnID == "" || child.name == "" || parent.fnID == "" || parent.name == "" || child == parent {
			return false
		}
		if !slices.Contains(contOwnerLocal[child], parent) {
			contOwnerLocal[child] = append(contOwnerLocal[child], parent)
			return true
		}
		return false
	}
	addContOwnerGlobal := func(child frameVarKey, gid string) bool {
		if child.fnID == "" || child.name == "" || gid == "" {
			return false
		}
		if !slices.Contains(contOwnerGlobal[child], gid) {
			contOwnerGlobal[child] = append(contOwnerGlobal[child], gid)
			return true
		}
		return false
	}
	recordContOwnerFromExpr := func(dst frameVarKey, srcFnID string, rhs *schema.Expr) bool {
		owner, ln, gid, isDirect := rootRecvFrameTarget(srcFnID, rhs)
		changed := false
		if !isDirect {
			if ln != "" && addContOwnerLocal(dst, frameVarKey{fnID: owner, name: ln}) {
				changed = true
			}
			if gid != "" && addContOwnerGlobal(dst, gid) {
				changed = true
			}
		} else if ln != "" {
			srcKey := frameVarKey{fnID: owner, name: ln}
			for _, p := range contOwnerLocal[srcKey] {
				if addContOwnerLocal(dst, p) {
					changed = true
				}
			}
			for _, g := range contOwnerGlobal[srcKey] {
				if addContOwnerGlobal(dst, g) {
					changed = true
				}
			}
		}
		return changed
	}

	for _, hf := range c.functions {
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil {
					registerObjLitClosures(hf.ID, st.Type, st.Expr, 0)
					if st.Name != "" {
						var srcs []frameVarKey
						collectDirectLocalNames(hf.ID, st.Expr, &srcs, 0)
						for _, s := range srcs {
							linkFrameAlias(frameVarKey{fnID: hf.ID, name: st.Name}, s)
						}
						recordContOwnerFromExpr(frameVarKey{fnID: hf.ID, name: st.Name}, hf.ID, st.Expr)
					}
				}
			case "return":
				if st.Expr != nil {
					registerObjLitClosures(hf.ID, hf.ReturnType, st.Expr, 0)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "object_lit":
				registerObjLitClosures(hf.ID, e.Type, e, 0)
			case "assign":
				if e.Left != nil && e.Right != nil {
					registerObjLitClosures(hf.ID, e.Left.Type, e.Right, 0)
					if e.Left.Kind == "local" || e.Left.Kind == "env_var" {
						lhsFrame := hf.ID
						if e.Left.Kind == "env_var" {
							lhsFrame = ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						}
						var srcs []frameVarKey
						collectDirectLocalNames(hf.ID, e.Right, &srcs, 0)
						for _, s := range srcs {
							linkFrameAlias(frameVarKey{fnID: lhsFrame, name: e.Left.Name}, s)
						}
						recordContOwnerFromExpr(frameVarKey{fnID: lhsFrame, name: e.Left.Name}, hf.ID, e.Right)
					}
				}
			case "prop_set":
				if e.Right != nil {
					registerObjLitClosures(hf.ID, e.Type, e.Right, 0)
					if tgts := resolveExprFnTargets(hf.ID, e.Right, 0); len(tgts) > 0 && e.Name != "" {
						var recvTypes []string
						if e.OwnerType != "" {
							recvTypes = append(recvTypes, types.SplitUnionTopLevel(types.RemoveNullishUnion(e.OwnerType))...)
						}
						if e.Receiver != nil && e.Receiver.Type != "" {
							recvTypes = append(recvTypes, types.SplitUnionTopLevel(types.RemoveNullishUnion(e.Receiver.Type))...)
						}
						recordObjPropClosure(recvTypes, e.Name, tgts)
					}
				}
			case "elem_set":
				if rhs := schema.AssignRHS(e); rhs != nil {
					elT := e.Type
					if e.Receiver != nil {
						if ae, _, ok := types.ParseArrayLikeElem(e.Receiver.Type); ok && ae != "" {
							elT = ae
						}
					}
					registerObjLitClosures(hf.ID, elT, rhs, 0)
				}
			case "cast":
				if e.Left != nil {
					registerObjLitClosures(hf.ID, e.Type, e.Left, 0)
				}
			}
		})
	}

	var extractFrameDirect func(fnID string, e *schema.Expr, depth int) []string
	var extractFrameCont func(fnID string, e *schema.Expr, depth int) []string
	extractFrameDirect = func(fnID string, e *schema.Expr, depth int) []string {
		if e == nil || depth > 16 {
			return nil
		}
		switch e.Kind {
		case "object_lit":
			return olAttachedFns(fnID, e)
		case "local":
			return mapKeys(localObjFnsByFn[fnID][e.Name])
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return mapKeys(localObjFnsByFn[owner][e.Name])
		case "global":
			return mapKeys(globalObjFns[e.Target])
		case "cast", "non_null", "spread":
			return extractFrameDirect(fnID, e.Left, depth+1)
		case "ternary":
			return append(extractFrameDirect(fnID, e.Then, depth+1), extractFrameDirect(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameDirect(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameDirect(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractFrameDirect(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop", "elem_get", "opt_elem":
			return extractFrameCont(fnID, e.Receiver, depth+1)
		case "arr_op":
			if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		case "map_op":
			if e.Op == "get" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}
	extractFrameCont = func(fnID string, e *schema.Expr, depth int) []string {
		if e == nil || depth > 16 {
			return nil
		}
		switch e.Kind {
		case "local":
			return mapKeys(contObjFnsByFn[fnID][e.Name])
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return mapKeys(contObjFnsByFn[owner][e.Name])
		case "global":
			return mapKeys(globalContObjFns[e.Target])
		case "spread":
			return append(extractFrameDirect(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Left, depth+1)...)
		case "array_lit", "tuple_lit":
			var out []string
			for _, a := range e.Args {
				out = append(out, extractFrameDirect(fnID, a, depth+1)...)
				out = append(out, extractFrameCont(fnID, a, depth+1)...)
			}
			return out
		case "object_lit":
			var out []string
			for _, p := range e.Props {
				out = append(out, extractFrameDirect(fnID, p.Value, depth+1)...)
				out = append(out, extractFrameCont(fnID, p.Value, depth+1)...)
			}
			return out
		case "cast", "non_null":
			return extractFrameCont(fnID, e.Left, depth+1)
		case "ternary":
			return append(extractFrameCont(fnID, e.Then, depth+1), extractFrameCont(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(extractFrameCont(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(extractFrameCont(fnID, e.Left, depth+1), extractFrameCont(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return extractFrameCont(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "prop_get", "opt_prop", "elem_get", "opt_elem":
			return extractFrameCont(fnID, e.Receiver, depth+1)
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
				return extractFrameCont(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}

	for {
		changed := false
		for _, hf := range c.functions {
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), st.Name, extractFrameDirect(hf.ID, st.Expr, 0)) {
						changed = true
					}
					if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: st.Name}, extractFrameCont(hf.ID, st.Expr, 0)) {
						changed = true
					}
				} else if (st.Kind == "for_of" || st.Kind == "ecs_for_query") && st.Expr != nil {
					elFns := extractFrameCont(hf.ID, st.Expr, 0)
					if st.Name != "" {
						if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), st.Name, elFns) {
							changed = true
						}
					}
					for _, iv := range st.IterVars {
						if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), iv, elFns) {
							changed = true
						}
					}
				}
			}, func(e *schema.Expr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && e.Right != nil {
						dFns := extractFrameDirect(hf.ID, e.Right, 0)
						cFns := extractFrameCont(hf.ID, e.Right, 0)
						switch e.Left.Kind {
						case "local":
							if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), e.Left.Name, dFns) {
								changed = true
							}
							if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: e.Left.Name}, cFns) {
								changed = true
							}
						case "env_var":
							owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
							if addObjFnSet(ensureFnObjMap(localObjFnsByFn, owner), e.Left.Name, dFns) {
								changed = true
							}
							if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: e.Left.Name}, cFns) {
								changed = true
							}
							if owner != hf.ID {
								if addObjFnSet(ensureFnObjMap(localObjFnsByFn, hf.ID), e.Left.Name, dFns) {
									changed = true
								}
								if addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: hf.ID, name: e.Left.Name}, cFns) {
									changed = true
								}
							}
						case "global":
							if addObjFnSet(globalObjFns, e.Left.Target, dFns) {
								changed = true
							}
							if addObjFnSet(globalContObjFns, e.Left.Target, cFns) {
								changed = true
							}
						}
					}
				case "prop_set", "elem_set":
					if rhs := schema.AssignRHS(e); rhs != nil {
						owner, ln, gid, isDirect := rootRecvFrameTarget(hf.ID, e.Receiver)
						// Storing a closure directly OR inside a container property on an object (`box.inc = fn`, `box.fns = [fn]`, `box.fns[0] = fn`)
						// binds `box` as `this` for every closure reachable from `box`!
						if storedFns := extractAnyClosures(hf.ID, rhs); len(storedFns) > 0 {
							if !isDirect || e.Kind == "prop_set" {
								if ln != "" && addObjFnsWithAliases(localObjFnsByFn, frameVarKey{fnID: owner, name: ln}, storedFns) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalObjFns, gid, storedFns) {
									changed = true
								}
							}
							if ln != "" {
								srcKey := frameVarKey{fnID: owner, name: ln}
								for _, p := range contOwnerLocal[srcKey] {
									if addObjFnsWithAliases(localObjFnsByFn, p, storedFns) {
										changed = true
									}
								}
								for _, g := range contOwnerGlobal[srcKey] {
									if addObjFnSet(globalObjFns, g, storedFns) {
										changed = true
									}
								}
							}
						}
						if !isDirect {
							if fnTgts := resolveExprFnTargets(hf.ID, rhs, 0); len(fnTgts) > 0 {
								if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, fnTgts) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalContObjFns, gid, fnTgts) {
									changed = true
								}
							}
						}
						allFns := append(extractFrameDirect(hf.ID, rhs, 0), extractFrameCont(hf.ID, rhs, 0)...)
						if len(allFns) > 0 {
							if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, allFns) {
								changed = true
							}
							if gid != "" && addObjFnSet(globalContObjFns, gid, allFns) {
								changed = true
							}
						}
					}
				case "arr_op", "map_op", "set_op":
					if (e.Kind == "arr_op" && (e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill")) ||
						(e.Kind == "map_op" && e.Op == "set") ||
						(e.Kind == "set_op" && e.Op == "add") {
						owner, ln, gid, isDirect := rootRecvFrameTarget(hf.ID, e.Receiver)
						if ln != "" || gid != "" {
							for _, a := range e.Args {
								if storedFns := extractAnyClosures(hf.ID, a); len(storedFns) > 0 {
									if !isDirect {
										// Storing a closure into a container property of `box` (`box.fns.push(fn)`, `box.mp.set("k", fn)`, `box.st.add(fn)`, `box.arr2d[0].push(fn)`)
										// makes `box` the owning `this` object for `fn`!
										if ln != "" && addObjFnsWithAliases(localObjFnsByFn, frameVarKey{fnID: owner, name: ln}, storedFns) {
											changed = true
										}
										if gid != "" && addObjFnSet(globalObjFns, gid, storedFns) {
											changed = true
										}
									} else if ln != "" {
										// Propagate if `e.Receiver` is a local alias of a container field of `box` (e.g. `const fns = box.fns; fns.push(fn)`).
										srcKey := frameVarKey{fnID: owner, name: ln}
										for _, p := range contOwnerLocal[srcKey] {
											if addObjFnsWithAliases(localObjFnsByFn, p, storedFns) {
												changed = true
											}
										}
										for _, g := range contOwnerGlobal[srcKey] {
											if addObjFnSet(globalObjFns, g, storedFns) {
												changed = true
											}
										}
									}
								}
								allFns := append(extractFrameDirect(hf.ID, a, 0), extractFrameCont(hf.ID, a, 0)...)
								if ln != "" && addObjFnsWithAliases(contObjFnsByFn, frameVarKey{fnID: owner, name: ln}, allFns) {
									changed = true
								}
								if gid != "" && addObjFnSet(globalContObjFns, gid, allFns) {
									changed = true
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
	for _, localObjFns := range localObjFnsByFn {
		for varName, fns := range localObjFns {
			for cid := range fns {
				if thisEnvVarsByFn[cid] == nil {
					thisEnvVarsByFn[cid] = map[string]bool{}
				}
				thisEnvVarsByFn[cid][varName] = true
			}
		}
	}
	for _, contObjFns := range contObjFnsByFn {
		for varName, fns := range contObjFns {
			for cid := range fns {
				if thisContainerEnvByFn[cid] == nil {
					thisContainerEnvByFn[cid] = map[string]bool{}
				}
				thisContainerEnvByFn[cid][varName] = true
			}
		}
	}
	for gid, fns := range globalObjFns {
		for cid := range fns {
			if thisGlobalAliasesByFn[cid] == nil {
				thisGlobalAliasesByFn[cid] = map[string]bool{}
			}
			thisGlobalAliasesByFn[cid][gid] = true
		}
	}
	for gid, fns := range globalContObjFns {
		for cid := range fns {
			if thisGlobalContainersByFn[cid] == nil {
				thisGlobalContainersByFn[cid] = map[string]bool{}
			}
			thisGlobalContainersByFn[cid][gid] = true
		}
	}
	// If any function (including top-level functions without `this`) passes BOTH a container property of an object
	// (`box.fns`) AND `box` itself to a helper (`addMut(box.fns, box)`) that populates the container with closures,
	// taint the companion object parameter as `this` inside that helper!
	if fieldIdx != nil {
		for _, hf := range c.functions {
			schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
				if (e.Kind != "call" && e.Kind != "method_call" && e.Kind != "super_method" && e.Kind != "new") || len(e.Args) < 2 {
					return
				}
				callee := c.fnByID[e.Target]
				if callee == nil && e.Kind == "new" {
					if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
						callee = c.fnByID[td.ConstructorID]
					}
				}
				if callee == nil {
					return
				}
				pOff := 0
				if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
					pOff = 1
				}
				for i, a := range e.Args {
					if i+pOff >= len(callee.Params) {
						continue
					}
					pNameI := callee.Params[i+pOff].Name
					if pNameI == "" || (len(fieldIdx.localContainerClosures[callee.ID][pNameI]) == 0 && !fieldIdx.localContainerDynamic[callee.ID][pNameI]) {
						continue
					}
					owI, lnI, gidI, isDirI := rootRecvFrameTarget(hf.ID, a)
					var rootsLocal []frameVarKey
					var rootsGlobal []string
					if !isDirI {
						if lnI != "" {
							rootsLocal = append(rootsLocal, frameVarKey{fnID: owI, name: lnI})
						}
						if gidI != "" {
							rootsGlobal = append(rootsGlobal, gidI)
						}
					} else if lnI != "" {
						srcKey := frameVarKey{fnID: owI, name: lnI}
						rootsLocal = append(rootsLocal, contOwnerLocal[srcKey]...)
						rootsGlobal = append(rootsGlobal, contOwnerGlobal[srcKey]...)
					}
					if len(rootsLocal) == 0 && len(rootsGlobal) == 0 {
						continue
					}
					for j, b := range e.Args {
						if j == i || j+pOff >= len(callee.Params) {
							continue
						}
						owJ, lnJ, gidJ, isDirJ := rootRecvFrameTarget(hf.ID, b)
						if !isDirJ {
							continue
						}
						matched := false
						if lnJ != "" && slices.Contains(rootsLocal, frameVarKey{fnID: owJ, name: lnJ}) {
							matched = true
						}
						if gidJ != "" && slices.Contains(rootsGlobal, gidJ) {
							matched = true
						}
						if matched {
							if pNameJ := callee.Params[j+pOff].Name; pNameJ != "" {
								if thisAliasesByFn[callee.ID] == nil {
									thisAliasesByFn[callee.ID] = map[string]bool{}
								}
								thisAliasesByFn[callee.ID][pNameJ] = true
							}
						}
					}
				}
			})
		}
	}
	origCollectFieldClosures := collectFieldClosures
	collectFieldClosures = func(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool) {
		var out []string
		isOpen := false
		seen := map[string]bool{}
		if origCollectFieldClosures != nil {
			base, open := origCollectFieldClosures(ownerTD, fieldName)
			isOpen = open
			for _, id := range base {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
		if ownerTD != nil {
			for tgt := range objLitClosures[ownerTD.ID+"#"+fieldName] {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
			}
		}
		return out, isOpen
	}

	subclasses := map[string][]*schema.TypeDecl{}
	for _, td := range c.types {
		if td.BaseClass != "" {
			subclasses[td.BaseClass] = append(subclasses[td.BaseClass], td)
		}
	}

	isMutatingArrOp := func(op string) bool {
		switch op {
		case "push", "pop", "shift", "unshift", "splice", "reverse", "sort", "fill", "copyWithin":
			return true
		}
		return false
	}
	isMutatingMapOp := func(op string) bool {
		return op == "set" || op == "delete" || op == "clear"
	}
	isMutatingSetOp := func(op string) bool {
		return op == "add" || op == "delete" || op == "clear"
	}
	isNonScalarRefType := func(ty string) bool {
		if ty == "" {
			return true
		}
		for _, arm := range types.SplitUnionTopLevel(ty) {
			if arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "string" || arm == "StringView" || prelude.ScalarTypes[arm] {
				continue
			}
			return true
		}
		return false
	}
	var isAllReadonlyOrImmutableType func(ty string, depth int, visited map[string]bool) bool
	isAllReadonlyOrImmutableType = func(ty string, depth int, visited map[string]bool) bool {
		if ty == "" || ty == "unknown" || depth > 16 {
			return false
		}
		parts := types.SplitUnionTopLevel(ty)
		if len(parts) == 0 {
			return false
		}
		for _, arm := range parts {
			if arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "string" || arm == "StringView" || prelude.ScalarTypes[arm] {
				continue
			}
			if elem, ok := types.ParseGenericArg(arm, "ReadonlyArray"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := types.ParseGenericArg(arm, "ReadSpan"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := types.ParseGenericArg(arm, "StorageReadBuffer"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if k, v, ok := types.ParseTwoGenericArgs(arm, "ReadonlyMap"); ok {
				if isAllReadonlyOrImmutableType(k, depth+1, visited) && isAllReadonlyOrImmutableType(v, depth+1, visited) {
					continue
				}
				return false
			}
			if elem, ok := types.ParseGenericArg(arm, "ReadonlySet"); ok {
				if isAllReadonlyOrImmutableType(elem, depth+1, visited) {
					continue
				}
				return false
			}
			if elems, isRO, ok := types.ParseTupleOrEmpty(arm); ok {
				if isRO {
					allRO := true
					for _, el := range elems {
						if !isAllReadonlyOrImmutableType(el, depth+1, visited) {
							allRO = false
							break
						}
					}
					if allRO {
						continue
					}
				}
				return false
			}
			if _, ret, ok := types.ParseFnSigType(arm); ok {
				if isAllReadonlyOrImmutableType(ret, depth+1, visited) {
					continue
				}
				return false
			}
			if strings.HasPrefix(arm, "ro:") || c.readonlyViewBase[arm] != "" {
				if strings.HasPrefix(arm, "ro:deep:") {
					continue
				}
				if visited[arm] {
					continue
				}
				baseID := c.readonlyViewBase[arm]
				if baseID == "" {
					baseID = strings.TrimPrefix(arm, "ro:")
				}
				td := c.typeByID[baseID]
				if td == nil {
					return false
				}
				c.ensureTypePopulated(td)
				visited[arm] = true
				allFieldsRO := true
				for _, f := range td.Fields {
					if (baseID == arm && !f.Readonly) || !isAllReadonlyOrImmutableType(f.Type, depth+1, visited) {
						allFieldsRO = false
						break
					}
				}
				if allFieldsRO {
					if ov := c.structLitOpenVal[td.ID]; ov != "" && !isAllReadonlyOrImmutableType(ov, depth+1, visited) {
						allFieldsRO = false
					}
				}
				delete(visited, arm)
				if allFieldsRO {
					continue
				}
				return false
			}
			if td := c.typeByID[arm]; td != nil && !c.typeHasMutableSurfaceOrMethods(td) && !c.hasPolymorphicMutableRisk(nil, td) {
				if visited[arm] {
					continue
				}
				c.ensureTypePopulated(td)
				visited[arm] = true
				allFieldsRO := true
				for _, f := range td.Fields {
					if !isAllReadonlyOrImmutableType(f.Type, depth+1, visited) {
						allFieldsRO = false
						break
					}
				}
				if allFieldsRO {
					if ov := c.structLitOpenVal[td.ID]; ov != "" && !isAllReadonlyOrImmutableType(ov, depth+1, visited) {
						allFieldsRO = false
					}
				}
				delete(visited, arm)
				if allFieldsRO {
					continue
				}
			}
			return false
		}
		return true
	}
	isDeepReadonly := func(ty string) bool {
		return isAllReadonlyOrImmutableType(ty, 0, map[string]bool{})
	}

	// Pre-populate closure -> creator parent edges & direct `"this"` captures.
	for _, hf := range c.functions {
		if hf.Kind == "closure" {
			for _, capSlot := range hf.Captures {
				if capSlot.Name == "this" {
					if thisEnvVarsByFn[hf.ID] == nil {
						thisEnvVarsByFn[hf.ID] = map[string]bool{}
					}
					thisEnvVarsByFn[hf.ID]["this"] = true
				}
			}
		}
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e.Kind == "closure" && e.Target != "" {
				closureParent[e.Target] = hf.ID
			}
		})
	}

	collectOwnerContainerClosures := func(ownerType, propName string) ([]string, bool) {
		if fieldIdx == nil || ownerType == "" || propName == "" {
			return nil, false
		}
		var out []string
		seen := map[string]bool{}
		visited := map[string]bool{}
		isDyn := false
		var walkTD func(td *schema.TypeDecl)
		walkTD = func(td *schema.TypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
				walkTD(c.typeByID[baseID])
			}
			targets, tdDyn := fieldIdx.collectContainerClosuresForReadonly(td, propName)
			if tdDyn {
				isDyn = true
			}
			for _, tgt := range targets {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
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
		for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
			walkTD(c.typeByID[arm])
		}
		return out, isDyn
	}

	collectOwnerFieldClosures := func(ownerType, propName string) ([]string, bool) {
		if collectFieldClosures == nil || ownerType == "" || propName == "" {
			return nil, false
		}
		var out []string
		seen := map[string]bool{}
		visited := map[string]bool{}
		isDyn := false
		var walkTD func(td *schema.TypeDecl)
		walkTD = func(td *schema.TypeDecl) {
			if td == nil || visited[td.ID] {
				return
			}
			visited[td.ID] = true
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
				walkTD(c.typeByID[baseID])
			}
			targets, tdDyn := collectFieldClosures(td, propName)
			if tdDyn {
				isDyn = true
			}
			for _, tgt := range targets {
				if !seen[tgt] {
					seen[tgt] = true
					out = append(out, tgt)
				}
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
		for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
			walkTD(c.typeByID[arm])
		}
		return out, isDyn
	}

	return &readonlyMutCtx{
		c:                             c,
		fieldIdx:                      fieldIdx,
		collectFieldClosures:          collectFieldClosures,
		resolveReturnFnVal:            resolveReturnFnVal,
		mutatesThis:                   mutatesThis,
		returnEscapesMutable:          returnEscapesMutable,
		thisMethodCallsSet:            thisMethodCallsSet,
		thisVirtualCallsSet:           thisVirtualCallsSet,
		thisAliasesByFn:               thisAliasesByFn,
		thisContainersByFn:            thisContainersByFn,
		thisFieldAliasesByFn:          thisFieldAliasesByFn,
		thisClosureAliasesByFn:        thisClosureAliasesByFn,
		thisDynClosureAliasesByFn:     thisDynClosureAliasesByFn,
		thisContClosureAliasesByFn:    thisContClosureAliasesByFn,
		thisDynContClosureAliasesByFn: thisDynContClosureAliasesByFn,
		thisEnvVarsByFn:               thisEnvVarsByFn,
		thisGlobalAliasesByFn:         thisGlobalAliasesByFn,
		thisGlobalContainersByFn:      thisGlobalContainersByFn,
		thisContainerEnvByFn:          thisContainerEnvByFn,
		thisFieldEnvByFn:              thisFieldEnvByFn,
		thisClosureEnvByFn:            thisClosureEnvByFn,
		thisDynClosureEnvByFn:         thisDynClosureEnvByFn,
		thisContClosureEnvByFn:        thisContClosureEnvByFn,
		thisDynContClosureEnvByFn:     thisDynContClosureEnvByFn,
		closureParent:                 closureParent,
		objLitClosures:                objLitClosures,
		subclasses:                    subclasses,
		localObjFnsByFn:               localObjFnsByFn,
		contObjFnsByFn:                contObjFnsByFn,
		globalObjFns:                  globalObjFns,
		globalContObjFns:              globalContObjFns,
		ownerFrameForEnvVar:           ownerFrameForEnvVar,
		resolveExprFnTargets:          resolveExprFnTargets,
		isMutatingArrOp:               isMutatingArrOp,
		isMutatingMapOp:               isMutatingMapOp,
		isMutatingSetOp:               isMutatingSetOp,
		isNonScalarRefType:            isNonScalarRefType,
		isAllReadonlyOrImmutableType:  isAllReadonlyOrImmutableType,
		isDeepReadonly:                isDeepReadonly,
		collectOwnerContainerClosures: collectOwnerContainerClosures,
		collectOwnerFieldClosures:     collectOwnerFieldClosures,
	}
}
