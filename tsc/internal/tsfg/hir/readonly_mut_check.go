// SPDX-License-Identifier: Apache-2.0
// Readonly mutation fixed-point orchestrator and readonly-receiver call diagnostics.
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) analyzeReadonlyMutations(fieldIdx *tsfgFieldClosureIndex) *tsfgReadonlyMutAnalysis {
	rm := c.initReadonlyMutCtx(fieldIdx)
	collectFieldClosures := rm.collectFieldClosures
	mutatesThis := rm.mutatesThis
	returnEscapesMutable := rm.returnEscapesMutable
	thisMethodCallsSet := rm.thisMethodCallsSet
	thisVirtualCallsSet := rm.thisVirtualCallsSet
	thisAliasesByFn := rm.thisAliasesByFn
	thisContainersByFn := rm.thisContainersByFn
	thisFieldAliasesByFn := rm.thisFieldAliasesByFn
	thisClosureAliasesByFn := rm.thisClosureAliasesByFn
	thisDynClosureAliasesByFn := rm.thisDynClosureAliasesByFn
	thisContClosureAliasesByFn := rm.thisContClosureAliasesByFn
	thisDynContClosureAliasesByFn := rm.thisDynContClosureAliasesByFn
	thisEnvVarsByFn := rm.thisEnvVarsByFn
	thisGlobalAliasesByFn := rm.thisGlobalAliasesByFn
	thisGlobalContainersByFn := rm.thisGlobalContainersByFn
	thisContainerEnvByFn := rm.thisContainerEnvByFn
	thisFieldEnvByFn := rm.thisFieldEnvByFn
	thisClosureEnvByFn := rm.thisClosureEnvByFn
	thisDynClosureEnvByFn := rm.thisDynClosureEnvByFn
	thisContClosureEnvByFn := rm.thisContClosureEnvByFn
	thisDynContClosureEnvByFn := rm.thisDynContClosureEnvByFn
	closureParent := rm.closureParent
	subclasses := rm.subclasses
	isDeepReadonly := rm.isDeepReadonly

	// True monotone fixed-point scan across methods AND arbitrarily nested closures (no artificial 6-pass cap!).
	ctorGlobalThisAliases := map[string]map[string]bool{}
	ctorGlobalThisContainers := map[string]map[string]bool{}
	fnOwnerClasses := map[string]map[string]bool{}
	rm.ctorGlobalThisAliases = ctorGlobalThisAliases
	rm.ctorGlobalThisContainers = ctorGlobalThisContainers
	rm.fnOwnerClasses = fnOwnerClasses
	ownerClassesForFn := func(fnID string) []string {
		var out []string
		seen := map[string]bool{}
		addOC := func(oc string) {
			if oc != "" && !seen[oc] {
				seen[oc] = true
				out = append(out, oc)
			}
		}
		for cur := fnID; cur != ""; cur = closureParent[cur] {
			if f := c.fnByID[cur]; f != nil && f.OwnerClass != "" {
				addOC(f.OwnerClass)
			}
			for oc := range fnOwnerClasses[cur] {
				addOC(oc)
			}
		}
		return out
	}
	markCtorGlobal := func(m map[string]map[string]bool, fnID, gid string) bool {
		if gid == "" {
			return false
		}
		changed := false
		for _, oc := range ownerClassesForFn(fnID) {
			if m[oc] == nil {
				m[oc] = map[string]bool{}
			}
			if !m[oc][gid] {
				m[oc][gid] = true
				changed = true
			}
		}
		return changed
	}
	for pass := 0; ; pass++ {
		progressed := false
		// Propagate constructor-level global `this` aliases/containers to all methods and closures of the class hierarchy.
		for _, hf := range c.functions {
			for _, oc := range ownerClassesForFn(hf.ID) {
				var hierarchy []string
				seenHier := map[string]bool{}
				for cur := c.typeByID[oc]; cur != nil && !seenHier[cur.ID]; cur = c.typeByID[cur.BaseClass] {
					seenHier[cur.ID] = true
					hierarchy = append(hierarchy, cur.ID)
					if cur.BaseClass == "" {
						break
					}
				}
				for _, sub := range subclasses[oc] {
					hierarchy = append(hierarchy, sub.ID)
				}
				for _, hid := range hierarchy {
					for gid := range ctorGlobalThisAliases[hid] {
						if thisGlobalAliasesByFn[hf.ID] == nil {
							thisGlobalAliasesByFn[hf.ID] = map[string]bool{}
						}
						if !thisGlobalAliasesByFn[hf.ID][gid] {
							thisGlobalAliasesByFn[hf.ID][gid] = true
							progressed = true
						}
					}
					for gid := range ctorGlobalThisContainers[hid] {
						if thisGlobalContainersByFn[hf.ID] == nil {
							thisGlobalContainersByFn[hf.ID] = map[string]bool{}
						}
						if !thisGlobalContainersByFn[hf.ID][gid] {
							thisGlobalContainersByFn[hf.ID][gid] = true
							progressed = true
						}
					}
				}
			}
		}
		addThisCall := func(callerID, calleeID string) {
			if callerID == "" || calleeID == "" {
				return
			}
			if thisMethodCallsSet[callerID] == nil {
				thisMethodCallsSet[callerID] = map[string]bool{}
			}
			if !thisMethodCallsSet[callerID][calleeID] {
				thisMethodCallsSet[callerID][calleeID] = true
				progressed = true
			}
		}
		addVirtualCall := func(callerID, methodName string) {
			if callerID == "" || methodName == "" {
				return
			}
			if thisVirtualCallsSet[callerID] == nil {
				thisVirtualCallsSet[callerID] = map[string]bool{}
			}
			if !thisVirtualCallsSet[callerID][methodName] {
				thisVirtualCallsSet[callerID][methodName] = true
				progressed = true
			}
		}
		// Propagate captured `this`-aliases, `this`-containers, `this`-field aliases, and `this`-closure aliases from parent functions into child closures.
		for _, hf := range c.functions {
			if hf.Kind != "closure" {
				continue
			}
			for _, capSlot := range hf.Captures {
				for cur := closureParent[hf.ID]; cur != ""; cur = closureParent[cur] {
					if thisAliasesByFn[cur][capSlot.Name] || thisEnvVarsByFn[cur][capSlot.Name] {
						if thisEnvVarsByFn[hf.ID] == nil {
							thisEnvVarsByFn[hf.ID] = map[string]bool{}
						}
						if !thisEnvVarsByFn[hf.ID][capSlot.Name] {
							thisEnvVarsByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					if thisContainersByFn[cur][capSlot.Name] || thisContainerEnvByFn[cur][capSlot.Name] {
						if thisContainerEnvByFn[hf.ID] == nil {
							thisContainerEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisContainerEnvByFn[hf.ID][capSlot.Name] {
							thisContainerEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					if thisFieldAliasesByFn[cur][capSlot.Name] || thisFieldEnvByFn[cur][capSlot.Name] {
						if thisFieldEnvByFn[hf.ID] == nil {
							thisFieldEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisFieldEnvByFn[hf.ID][capSlot.Name] {
							thisFieldEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					for _, srcMap := range []map[string]map[string]bool{thisClosureAliasesByFn[cur], thisClosureEnvByFn[cur]} {
						if tgts := srcMap[capSlot.Name]; len(tgts) > 0 {
							if thisClosureEnvByFn[hf.ID] == nil {
								thisClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
							}
							if thisClosureEnvByFn[hf.ID][capSlot.Name] == nil {
								thisClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
							}
							for tgt := range tgts {
								if !thisClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
									thisClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
									progressed = true
								}
							}
						}
					}
					if thisDynClosureAliasesByFn[cur][capSlot.Name] || thisDynClosureEnvByFn[cur][capSlot.Name] {
						if thisDynClosureEnvByFn[hf.ID] == nil {
							thisDynClosureEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisDynClosureEnvByFn[hf.ID][capSlot.Name] {
							thisDynClosureEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
					for tgt := range thisContClosureAliasesByFn[cur][capSlot.Name] {
						if thisContClosureEnvByFn[hf.ID] == nil {
							thisContClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
						}
						if thisContClosureEnvByFn[hf.ID][capSlot.Name] == nil {
							thisContClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
						}
						if !thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
							thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
							progressed = true
						}
					}
					for tgt := range thisContClosureEnvByFn[cur][capSlot.Name] {
						if thisContClosureEnvByFn[hf.ID] == nil {
							thisContClosureEnvByFn[hf.ID] = map[string]map[string]bool{}
						}
						if thisContClosureEnvByFn[hf.ID][capSlot.Name] == nil {
							thisContClosureEnvByFn[hf.ID][capSlot.Name] = map[string]bool{}
						}
						if !thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] {
							thisContClosureEnvByFn[hf.ID][capSlot.Name][tgt] = true
							progressed = true
						}
					}
					if thisDynContClosureAliasesByFn[cur][capSlot.Name] || thisDynContClosureEnvByFn[cur][capSlot.Name] {
						if thisDynContClosureEnvByFn[hf.ID] == nil {
							thisDynContClosureEnvByFn[hf.ID] = map[string]bool{}
						}
						if !thisDynContClosureEnvByFn[hf.ID][capSlot.Name] {
							thisDynContClosureEnvByFn[hf.ID][capSlot.Name] = true
							progressed = true
						}
					}
				}
			}
		}
		rm.ownerClassesForFn = ownerClassesForFn
		rm.markCtorGlobal = markCtorGlobal
		for _, hf := range c.functions {
			if rm.scanFunctionPass(hf, addThisCall, addVirtualCall) {
				progressed = true
			}
		}
		if !progressed && pass > 0 {
			break
		}
	}
	// Include $bridge methods' DirectCalls so arrow-field interface bridges propagate `mutatesThis` too!
	for _, hf := range c.functions {
		if strings.HasSuffix(hf.ID, "$bridge") && len(hf.DirectCalls) > 0 {
			if thisMethodCallsSet[hf.ID] == nil {
				thisMethodCallsSet[hf.ID] = map[string]bool{}
			}
			for _, dc := range hf.DirectCalls {
				thisMethodCallsSet[hf.ID][dc] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for callerID, callees := range thisMethodCallsSet {
			if mutatesThis[callerID] {
				continue
			}
			for cid := range callees {
				if mutatesThis[cid] {
					mutatesThis[callerID] = true
					changed = true
					break
				}
			}
		}
	}
	return &tsfgReadonlyMutAnalysis{
		c:                    c,
		mutatesThis:          mutatesThis,
		returnEscapesMutable: returnEscapesMutable,
		thisMethodCallsSet:   thisMethodCallsSet,
		thisVirtualCallsSet:  thisVirtualCallsSet,
		subclasses:           subclasses,
		collectFieldClosures: collectFieldClosures,
		fieldIdx:             fieldIdx,
		isDeepReadonly:       isDeepReadonly,
	}
}

func (c *hirCompiler) checkReadonlyMethodMutations(fieldIdx *tsfgFieldClosureIndex) {
	analysis := c.analyzeReadonlyMutations(fieldIdx)
	emitRoMutDiag := func(hf *schema.Function, kindLabel, memberName, baseName string, sp schema.Span) {
		code := "r01-d-scalar-type"
		rule := "r01-conversions"
		if hf.Kind == "ecs_system" {
			code = "r10-kernel-illegal-effect"
			rule = "r01-kernel"
		}
		c.appendDiag(schema.Diagnostic{
			Code:     code,
			RuleID:   rule,
			Phase:    "types",
			Severity: "error",
			Message:  fmt.Sprintf("cannot invoke mutating %s '%s' on Readonly<%s>", kindLabel, memberName, baseName),
			Span:     sp,
		})
	}
	type roContPropRef struct {
		baseTD   *schema.TypeDecl
		baseName string
		propName string
		deepView bool
	}
	type roFrameVarKey struct {
		fnID string
		name string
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
	roContVars := map[roFrameVarKey][]roContPropRef{}
	addRoContRefs := func(dst *[]roContPropRef, refs []roContPropRef) bool {
		changed := false
		for _, r := range refs {
			dup := false
			for _, ex := range *dst {
				if ex.baseTD == r.baseTD && ex.propName == r.propName && ex.deepView == r.deepView {
					dup = true
					break
				}
			}
			if !dup {
				*dst = append(*dst, r)
				changed = true
			}
		}
		return changed
	}
	var roContRefsOf func(fnID string, e *schema.Expr, depth int) []roContPropRef
	roContRefsOf = func(fnID string, e *schema.Expr, depth int) []roContPropRef {
		if e == nil || depth > 12 {
			return nil
		}
		switch e.Kind {
		case "prop_get", "opt_prop":
			ownerT := e.OwnerType
			if ownerT == "" && e.Receiver != nil {
				ownerT = e.Receiver.Type
			}
			if ownerT == "" || e.Name == "" {
				return nil
			}
			var out []roContPropRef
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerT)) {
				if baseID := c.readonlyViewBase[arm]; baseID != "" {
					baseTD := c.typeByID[baseID]
					baseName := baseID
					if baseTD != nil {
						baseName = baseTD.Name
					}
					out = append(out, roContPropRef{baseTD: baseTD, baseName: baseName, propName: e.Name, deepView: strings.HasPrefix(arm, "ro:deep:")})
				} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
					baseTD := c.typeByID[arm]
					baseName := arm
					if baseTD != nil {
						baseName = baseTD.Name
					}
					out = append(out, roContPropRef{baseTD: baseTD, baseName: baseName, propName: e.Name, deepView: false})
				}
			}
			return out
		case "local":
			return roContVars[roFrameVarKey{fnID: fnID, name: e.Name}]
		case "env_var":
			owner := ownerFrameForEnvVar(fnID, e.EnvDepth)
			return roContVars[roFrameVarKey{fnID: owner, name: e.Name}]
		case "cast", "non_null", "spread":
			return roContRefsOf(fnID, e.Left, depth+1)
		case "assign":
			return roContRefsOf(fnID, e.Right, depth+1)
		case "ternary":
			return append(roContRefsOf(fnID, e.Then, depth+1), roContRefsOf(fnID, e.Else, depth+1)...)
		case "nullish":
			return append(roContRefsOf(fnID, e.Left, depth+1), roContRefsOf(fnID, e.Right, depth+1)...)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				return append(roContRefsOf(fnID, e.Left, depth+1), roContRefsOf(fnID, e.Right, depth+1)...)
			}
		case "seq":
			if len(e.Args) > 0 {
				return roContRefsOf(fnID, e.Args[len(e.Args)-1], depth+1)
			}
		case "arr_op":
			if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "toReversed" || e.Op == "flat" || e.Op == "values" || e.Op == "entries" {
				out := roContRefsOf(fnID, e.Receiver, depth+1)
				if e.Op == "concat" {
					for _, a := range e.Args {
						out = append(out, roContRefsOf(fnID, a, depth+1)...)
					}
				}
				return out
			}
		case "map_op", "set_op":
			if e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
				return roContRefsOf(fnID, e.Receiver, depth+1)
			}
		}
		return nil
	}
	for {
		changed := false
		for _, hf := range c.functions {
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					if refs := roContRefsOf(hf.ID, st.Expr, 0); len(refs) > 0 {
						k := roFrameVarKey{fnID: hf.ID, name: st.Name}
						cur := roContVars[k]
						if addRoContRefs(&cur, refs) {
							roContVars[k] = cur
							changed = true
						}
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || e.Left.Kind == "env_var") && e.Right != nil {
					if refs := roContRefsOf(hf.ID, e.Right, 0); len(refs) > 0 {
						owner := hf.ID
						if e.Left.Kind == "env_var" {
							owner = ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						}
						k := roFrameVarKey{fnID: owner, name: e.Left.Name}
						cur := roContVars[k]
						if addRoContRefs(&cur, refs) {
							roContVars[k] = cur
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
	// Verify that stripping Readonly<T> / DeepReadonly<T> into a structural interface or inline object type
	// (including through function variance, nested wrappers, conditional/nullish branches, default params,
	// or object spreads `{ ...b }`) never exposes a member holding mutating/escaping closures.
	var checkReadonlyStrip func(hf *schema.Function, srcType, dstType string, sp schema.Span, depth int, visited map[string]bool)
	checkReadonlyStrip = func(hf *schema.Function, srcType, dstType string, sp schema.Span, depth int, visited map[string]bool) {
		if srcType == "" || dstType == "" || srcType == dstType || depth > 12 {
			return
		}
		if visited == nil {
			visited = map[string]bool{}
		}
		vKey := srcType + "=>" + dstType
		if visited[vKey] {
			return
		}
		visited[vKey] = true
		defer delete(visited, vKey)

		srcParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(srcType))
		dstParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(dstType))
		if len(srcParts) == 0 || len(dstParts) == 0 {
			return
		}
		emitStrip := func(baseName, dstName, memberName string) {
			code := "r01-d-scalar-type"
			rule := "r01-conversions"
			if hf != nil && hf.Kind == "ecs_system" {
				code = "r10-kernel-illegal-effect"
				rule = "r01-kernel"
			}
			c.appendDiag(schema.Diagnostic{
				Code:     code,
				RuleID:   rule,
				Phase:    "types",
				Severity: "error",
				Message:  fmt.Sprintf("cannot strip Readonly<%s> protection into '%s': member '%s' exposes mutating or escaping closures", baseName, dstName, memberName),
				Span:     sp,
			})
		}
		extractSig := func(arm string) ([]string, string, bool) {
			if ps, rt, ok := types.ParseFnSigType(arm); ok {
				return ps, rt, true
			}
			if td := c.typeByID[arm]; td != nil {
				if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
					ps, rt := c.resolveMethodSlotSig(*cs)
					return ps, rt, true
				}
			}
			return nil, "", false
		}
		for _, sArm := range srcParts {
			for _, dArm := range dstParts {
				if sArm == dArm {
					continue
				}
				// Recurse across function signatures (covariant return + contravariant parameters).
				if sPs, sRet, okS := extractSig(sArm); okS {
					if dPs, dRet, okD := extractSig(dArm); okD {
						checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
						for i := 0; i < len(sPs) && i < len(dPs); i++ {
							checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
						}
						continue
					}
				}
				// Recurse across matching container wrappers (`ReadonlyArray<ro:deep:Box>` -> `ReadonlyArray<IReadFns>`, etc.)
				if sEl, _, okS := types.ParseArrayLikeElem(sArm); okS {
					if dEl, _, okD := types.ParseArrayLikeElem(dArm); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sK, sV, okS := types.ParseTwoGenericArgs(sArm, "ReadonlyMap"); okS {
					if dK, dV, okD := types.ParseTwoGenericArgs(dArm, "ReadonlyMap"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
				}
				if sK, sV, okS := types.ParseTwoGenericArgs(sArm, "Map"); okS {
					if dK, dV, okD := types.ParseTwoGenericArgs(dArm, "ReadonlyMap"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
					if dK, dV, okD := types.ParseTwoGenericArgs(dArm, "Map"); okD {
						checkReadonlyStrip(hf, sK, dK, sp, depth+1, visited)
						checkReadonlyStrip(hf, sV, dV, sp, depth+1, visited)
						continue
					}
				}
				if sEl, okS := types.ParseGenericArg(sArm, "ReadonlySet"); okS {
					if dEl, okD := types.ParseGenericArg(dArm, "ReadonlySet"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sEl, okS := types.ParseGenericArg(sArm, "Set"); okS {
					if dEl, okD := types.ParseGenericArg(dArm, "ReadonlySet"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
					if dEl, okD := types.ParseGenericArg(dArm, "Set"); okD {
						checkReadonlyStrip(hf, sEl, dEl, sp, depth+1, visited)
						continue
					}
				}
				if sElems, _, okS := types.ParseTupleOrEmpty(sArm); okS {
					if dElems, _, okD := types.ParseTupleOrEmpty(dArm); okD && len(sElems) == len(dElems) {
						for i := range sElems {
							checkReadonlyStrip(hf, sElems[i], dElems[i], sp, depth+1, visited)
						}
						continue
					}
				}
				baseID := c.readonlyViewBase[sArm]
				if baseID == "" {
					// Recurse across non-readonly wrapper structs/interfaces/classes (e.g. `{ inner: ro:deep:Box }` -> `{ readonly inner: IReadFns }`).
					srcTD := c.typeByID[sArm]
					dstTD := c.typeByID[dArm]
					if srcTD != nil && dstTD != nil {
						for _, df := range dstTD.Fields {
							srcFT, _ := c.resolveMemberField(sArm, df.Name)
							if srcFT == "" {
								if sg := c.findMethod(srcTD, df.Name, "getter"); sg != nil {
									_, srcFT = c.resolveMethodSlotSig(*sg)
								}
							}
							if srcFT != "" && srcFT != df.Type {
								checkReadonlyStrip(hf, srcFT, df.Type, sp, depth+1, visited)
							}
						}
						for _, dm := range dstTD.Methods {
							if dm.Kind == "getter" {
								_, dRet := c.resolveMethodSlotSig(dm)
								srcFT, _ := c.resolveMemberField(sArm, dm.Name)
								if srcFT == "" {
									if sg := c.findMethod(srcTD, dm.Name, "getter"); sg != nil {
										_, srcFT = c.resolveMethodSlotSig(*sg)
									}
								}
								if srcFT != "" && dRet != "" && srcFT != dRet {
									checkReadonlyStrip(hf, srcFT, dRet, sp, depth+1, visited)
								}
							} else if dm.Kind == "method" {
								dPs, dRet := c.resolveMethodSlotSig(dm)
								if sm := c.findMethod(srcTD, dm.Name, "method"); sm != nil {
									sPs, sRet := c.resolveMethodSlotSig(*sm)
									checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
									for i := 0; i < len(sPs) && i < len(dPs); i++ {
										checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
									}
								}
							}
						}
					}
					continue
				}
				if strings.HasPrefix(dArm, "ro:") || c.readonlyViewBase[dArm] != "" {
					continue
				}
				dstTD := c.typeByID[dArm]
				if dstTD == nil || (dstTD.Kind != "interface" && dstTD.Kind != "struct_lit") {
					continue
				}
				baseTD := c.typeByID[baseID]
				if baseTD == nil {
					continue
				}
				deepView := strings.HasPrefix(sArm, "ro:deep:")
				resolveRoMemberType := func(name string) string {
					srcFT, _ := c.resolveMemberField(sArm, name)
					if srcFT == "" {
						if sg := c.findMethod(c.typeByID[sArm], name, "getter"); sg != nil {
							_, srcFT = c.resolveMethodSlotSig(*sg)
							if deepView && srcFT != "" {
								srcFT = c.makeDeepReadonlyType(srcFT, 0)
							}
						}
					}
					return srcFT
				}
				reported := false
				for _, f := range dstTD.Fields {
					dstDeep := deepView && analysis.isDeepReadonly != nil && analysis.isDeepReadonly(f.Type)
					if analysis.containerFieldClosureMutatesOnBaseView(baseTD, f.Name, dstDeep) ||
						analysis.fieldClosureMutatesOnBaseView(baseTD, f.Name, dstDeep) ||
						analysis.methodMutatesOnBaseView(baseTD, f.Name, "", dstDeep) {
						emitStrip(baseTD.Name, dstTD.Name, f.Name)
						reported = true
						break
					}
					if srcFT := resolveRoMemberType(f.Name); srcFT != "" && srcFT != f.Type {
						checkReadonlyStrip(hf, srcFT, f.Type, sp, depth+1, visited)
					}
				}
				if reported {
					continue
				}
				for _, m := range dstTD.Methods {
					if m.Kind == "getter" || m.Kind == "method" {
						dstDeep := deepView && analysis.isDeepReadonly != nil && analysis.isDeepReadonly(m.ReturnType)
						if analysis.methodMutatesOnBaseView(baseTD, m.Name, "", dstDeep) ||
							analysis.fieldClosureMutatesOnBaseView(baseTD, m.Name, dstDeep) ||
							analysis.containerFieldClosureMutatesOnBaseView(baseTD, m.Name, dstDeep) {
							emitStrip(baseTD.Name, dstTD.Name, m.Name)
							break
						}
						if m.Kind == "getter" {
							_, dRet := c.resolveMethodSlotSig(m)
							if srcFT := resolveRoMemberType(m.Name); srcFT != "" && dRet != "" && srcFT != dRet {
								checkReadonlyStrip(hf, srcFT, dRet, sp, depth+1, visited)
							}
						} else if m.Kind == "method" {
							dPs, dRet := c.resolveMethodSlotSig(m)
							if sm := c.findMethod(c.typeByID[sArm], m.Name, "method"); sm != nil {
								sPs, sRet := c.resolveMethodSlotSig(*sm)
								if deepView && sRet != "" {
									sRet = c.makeDeepReadonlyType(sRet, 0)
								}
								checkReadonlyStrip(hf, sRet, dRet, sp, depth+1, visited)
								for i := 0; i < len(sPs) && i < len(dPs); i++ {
									checkReadonlyStrip(hf, dPs[i], sPs[i], sp, depth+1, visited)
								}
							}
						}
					}
				}
			}
		}
	}
	var checkReadonlyStripExpr func(hf *schema.Function, e *schema.Expr, dstType string, sp schema.Span, depth int)
	checkReadonlyStripExpr = func(hf *schema.Function, e *schema.Expr, dstType string, sp schema.Span, depth int) {
		if e == nil || dstType == "" || depth > 16 {
			return
		}
		checkReadonlyStrip(hf, e.Type, dstType, sp, 0, nil)
		switch e.Kind {
		case "cast", "non_null":
			checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
		case "ternary":
			checkReadonlyStripExpr(hf, e.Then, dstType, sp, depth+1)
			checkReadonlyStripExpr(hf, e.Else, dstType, sp, depth+1)
		case "nullish":
			checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
			checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				checkReadonlyStripExpr(hf, e.Left, dstType, sp, depth+1)
				checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				checkReadonlyStripExpr(hf, e.Args[len(e.Args)-1], dstType, sp, depth+1)
			}
		case "assign":
			checkReadonlyStripExpr(hf, e.Right, dstType, sp, depth+1)
		case "closure":
			if cf := c.fnByID[e.Target]; cf != nil {
				checkReadonlyStrip(hf, fnSignatureType(cf), dstType, sp, 0, nil)
			}
		}
	}
	var checkReadonlySpreadExpr func(hf *schema.Function, e *schema.Expr, overridden map[string]bool, sp schema.Span, depth int)
	checkReadonlySpreadExpr = func(hf *schema.Function, e *schema.Expr, overridden map[string]bool, sp schema.Span, depth int) {
		if e == nil || depth > 16 {
			return
		}
		checkType := func(ty string) {
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
				baseID := c.readonlyViewBase[arm]
				deepView := strings.HasPrefix(arm, "ro:deep:")
				var baseTD *schema.TypeDecl
				var guarded map[string]bool
				if baseID != "" {
					baseTD = c.typeByID[baseID]
				} else if g := c.readonlyGuardedMembers[arm]; len(g) > 0 {
					baseTD = c.typeByID[arm]
					guarded = g
				}
				if baseTD == nil {
					continue
				}
				seenField := map[string]bool{}
				reported := false
				for cur := baseTD; cur != nil && !reported; cur = c.typeByID[cur.BaseClass] {
					for _, f := range cur.Fields {
						if f.Name == "" || seenField[f.Name] || overridden[f.Name] {
							continue
						}
						seenField[f.Name] = true
						if guarded != nil && !guarded[f.Name] {
							continue
						}
						if analysis.fieldClosureMutatesOnBaseView(baseTD, f.Name, deepView) ||
							analysis.containerFieldClosureMutatesOnBaseView(baseTD, f.Name, deepView) {
							emitRoMutDiag(hf, "spread field", f.Name, baseTD.Name, sp)
							reported = true
							break
						}
					}
					if cur.BaseClass == "" {
						break
					}
				}
				if !reported && (baseTD.Kind == "struct_lit" || baseTD.Kind == "interface") {
					for _, m := range baseTD.Methods {
						if m.Kind == "getter" && !overridden[m.Name] && (guarded == nil || guarded[m.Name]) {
							if analysis.methodMutatesOnBaseView(baseTD, m.Name, "", deepView) ||
								analysis.fieldClosureMutatesOnBaseView(baseTD, m.Name, deepView) ||
								analysis.containerFieldClosureMutatesOnBaseView(baseTD, m.Name, deepView) {
								emitRoMutDiag(hf, "spread getter", m.Name, baseTD.Name, sp)
								break
							}
						}
					}
				}
			}
		}
		checkType(e.Type)
		switch e.Kind {
		case "cast", "non_null":
			checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
		case "ternary":
			checkReadonlySpreadExpr(hf, e.Then, overridden, sp, depth+1)
			checkReadonlySpreadExpr(hf, e.Else, overridden, sp, depth+1)
		case "nullish":
			checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
			checkReadonlySpreadExpr(hf, e.Right, overridden, sp, depth+1)
		case "binary":
			if e.Op == "&&" || e.Op == "||" {
				checkReadonlySpreadExpr(hf, e.Left, overridden, sp, depth+1)
				checkReadonlySpreadExpr(hf, e.Right, overridden, sp, depth+1)
			}
		case "seq":
			if len(e.Args) > 0 {
				checkReadonlySpreadExpr(hf, e.Args[len(e.Args)-1], overridden, sp, depth+1)
			}
		}
	}
	for _, g := range c.globals {
		if g != nil && g.InitExpr != nil {
			checkReadonlyStripExpr(nil, g.InitExpr, g.Type, g.Span, 0)
		}
	}
	for _, hf := range c.functions {
		checkRoContExtract := func(recv *schema.Expr, sp schema.Span) {
			for _, ref := range roContRefsOf(hf.ID, recv, 0) {
				if analysis.containerFieldClosureMutatesOnBaseView(ref.baseTD, ref.propName, ref.deepView) {
					emitRoMutDiag(hf, "container closure", ref.propName, ref.baseName, sp)
					return
				}
			}
		}
		onExpr := func(e *schema.Expr) {
			switch e.Kind {
			case "elem_get", "opt_elem", "read_span", "mut_span":
				checkRoContExtract(e.Receiver, e.Span)
			case "spread":
				checkRoContExtract(e.Left, e.Span)
			case "cast":
				if e.Left != nil && e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
				}
			case "ternary":
				if e.Type != "" {
					checkReadonlyStripExpr(hf, e.Then, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Else, e.Type, e.Span, 0)
				}
			case "nullish":
				if e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Right, e.Type, e.Span, 0)
				}
			case "binary":
				if (e.Op == "&&" || e.Op == "||") && e.Type != "" {
					checkReadonlyStripExpr(hf, e.Left, e.Type, e.Span, 0)
					checkReadonlyStripExpr(hf, e.Right, e.Type, e.Span, 0)
				}
			case "array_lit":
				elT, _, _ := types.ParseArrayLikeElem(e.Type)
				for _, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && elT != "" {
						checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
					}
				}
			case "tuple_lit":
				tupElems, _, _ := types.ParseTupleOrEmpty(e.Type)
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(tupElems) {
						checkReadonlyStripExpr(hf, a, tupElems[i], e.Span, 0)
					}
				}
			case "object_lit":
				for pi, p := range e.Props {
					if p.Spread {
						overridden := map[string]bool{}
						for pj := pi + 1; pj < len(e.Props); pj++ {
							if !e.Props[pj].Spread && e.Props[pj].Key != "" {
								overridden[e.Props[pj].Key] = true
							}
						}
						checkReadonlySpreadExpr(hf, p.Value, overridden, e.Span, 0)
						continue
					}
					checkRoContExtract(p.Value, e.Span)
					if p.Value != nil && p.Key != "" && e.Type != "" {
						if ft, fIdx := c.resolveMemberField(e.Type, p.Key); fIdx >= 0 && ft != "" {
							checkReadonlyStripExpr(hf, p.Value, ft, e.Span, 0)
						}
					}
				}
			case "call", "call_indirect", "opt_call", "new", "super_ctor", "super_method":
				var paramTypes []string
				if e.Kind == "call_indirect" || e.Kind == "opt_call" {
					if e.Receiver != nil {
						if ps, _, ok := types.ParseFnSigType(types.RemoveNullishUnion(e.Receiver.Type)); ok {
							paramTypes = ps
						}
					}
				} else {
					callee := c.fnByID[e.Target]
					if callee == nil && e.Kind == "new" {
						if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
							callee = c.fnByID[td.ConstructorID]
						}
					}
					if callee != nil {
						pOff := 0
						if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
							pOff = 1
						}
						for pi := pOff; pi < len(callee.Params); pi++ {
							paramTypes = append(paramTypes, callee.Params[pi].Type)
						}
					}
				}
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(paramTypes) {
						checkReadonlyStripExpr(hf, a, paramTypes[i], e.Span, 0)
					}
				}
			case "method_call":
				checkRoContExtract(e.Receiver, e.Span)
				var paramTypes []string
				if callee := c.fnByID[e.Target]; callee != nil {
					pOff := 0
					if len(callee.Params) > 0 && callee.Params[0].Name == "this" {
						pOff = 1
					}
					for pi := pOff; pi < len(callee.Params); pi++ {
						paramTypes = append(paramTypes, callee.Params[pi].Type)
					}
				} else if e.OwnerType != "" && e.Name != "" {
					for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(e.OwnerType)) {
						if otd := c.typeByID[arm]; otd != nil {
							if ms := c.findMethod(otd, e.Name, "method"); ms != nil {
								paramTypes, _ = c.resolveMethodSlotSig(*ms)
								break
							}
						}
					}
				}
				for i, a := range e.Args {
					checkRoContExtract(a, e.Span)
					if a != nil && i < len(paramTypes) {
						checkReadonlyStripExpr(hf, a, paramTypes[i], e.Span, 0)
					}
				}
			case "prop_set":
				rhs := schema.AssignRHS(e)
				checkRoContExtract(rhs, e.Span)
				if rhs != nil && e.Name != "" {
					ownerT := e.OwnerType
					if ownerT == "" && e.Receiver != nil {
						ownerT = e.Receiver.Type
					}
					if ft, fIdx := c.resolveMemberField(ownerT, e.Name); fIdx >= 0 && ft != "" {
						checkReadonlyStripExpr(hf, rhs, ft, e.Span, 0)
					}
				}
			case "elem_set":
				rhs := schema.AssignRHS(e)
				checkRoContExtract(rhs, e.Span)
				if rhs != nil && e.Receiver != nil {
					if elT, _, ok := types.ParseArrayLikeElem(e.Receiver.Type); ok && elT != "" {
						checkReadonlyStripExpr(hf, rhs, elT, e.Span, 0)
					}
				}
			case "assign":
				if e.Left != nil && e.Right != nil {
					if e.Left.Kind == "global" {
						checkRoContExtract(e.Right, e.Span)
					}
					if e.Left.Type != "" {
						checkReadonlyStripExpr(hf, e.Right, e.Left.Type, e.Span, 0)
					}
				}
			case "map_op":
				if e.Op != "size" && e.Op != "has" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op == "set" {
					kT, vT := "", ""
					if e.Receiver != nil {
						kT, vT, _ = types.ParseTwoGenericArgs(types.RemoveNullishUnion(e.Receiver.Type), "Map")
					}
					for i, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && i == 0 && kT != "" {
							checkReadonlyStripExpr(hf, a, kT, e.Span, 0)
						} else if a != nil && i == 1 && vT != "" {
							checkReadonlyStripExpr(hf, a, vT, e.Span, 0)
						}
					}
				}
			case "set_op":
				if e.Op != "size" && e.Op != "has" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op == "add" {
					elT := ""
					if e.Receiver != nil {
						elT, _ = types.ParseGenericArg(types.RemoveNullishUnion(e.Receiver.Type), "Set")
					}
					for _, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && elT != "" {
							checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
						}
					}
				}
			case "arr_op":
				if e.Op != "length" && e.Op != "indexOf" && e.Op != "includes" && e.Op != "slice" && e.Op != "concat" && e.Op != "reverse" && e.Op != "toReversed" && e.Op != "flat" {
					checkRoContExtract(e.Receiver, e.Span)
				}
				if e.Op != "indexOf" && e.Op != "includes" {
					elT := ""
					if e.Receiver != nil && (e.Op == "push" || e.Op == "unshift" || e.Op == "fill") {
						elT, _, _ = types.ParseArrayLikeElem(e.Receiver.Type)
					}
					for _, a := range e.Args {
						checkRoContExtract(a, e.Span)
						if a != nil && elT != "" {
							checkReadonlyStripExpr(hf, a, elT, e.Span, 0)
						}
					}
				}
			}
			if e.Kind == "prop_set" && e.Name != "" {
				ownerT := e.OwnerType
				if ownerT == "" && e.Receiver != nil {
					ownerT = e.Receiver.Type
				}
				for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerT)) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseName := baseID
						if baseTD := c.typeByID[baseID]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Name, baseName, e.Span)
						break
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseName := arm
						if baseTD := c.typeByID[arm]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Name, baseName, e.Span)
						break
					}
				}
			} else if e.Kind == "unary" && (e.Op == "++" || e.Op == "--") && e.Left != nil && e.Left.Kind == "prop_get" && e.Left.Name != "" {
				ownerT := e.Left.OwnerType
				if ownerT == "" && e.Left.Receiver != nil {
					ownerT = e.Left.Receiver.Type
				}
				for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerT)) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseName := baseID
						if baseTD := c.typeByID[baseID]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Left.Name, baseName, e.Span)
						break
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Left.Name] {
						baseName := arm
						if baseTD := c.typeByID[arm]; baseTD != nil {
							baseName = baseTD.Name
						}
						emitRoMutDiag(hf, "property", e.Left.Name, baseName, e.Span)
						break
					}
				}
			} else if e.Kind == "method_call" && e.OwnerType != "" && e.Name != "" {
				for _, arm := range types.SplitUnionTopLevel(e.OwnerType) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseTD := c.typeByID[baseID]
						deepView := strings.HasPrefix(arm, "ro:deep:")
						if analysis.methodMutatesOnBaseView(baseTD, e.Name, e.Target, deepView) || analysis.fieldClosureMutatesOnBaseView(baseTD, e.Name, deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "method", e.Name, baseName, e.Span)
							break
						}
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseTD := c.typeByID[arm]
						if analysis.methodMutatesOnBase(baseTD, e.Name, e.Target) || analysis.fieldClosureMutatesOnBase(baseTD, e.Name) {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "method", e.Name, baseName, e.Span)
							break
						}
					}
				}
			} else if (e.Kind == "prop_get" || e.Kind == "opt_prop") && e.OwnerType != "" && e.Name != "" {
				for _, arm := range types.SplitUnionTopLevel(e.OwnerType) {
					if baseID := c.readonlyViewBase[arm]; baseID != "" {
						baseTD := c.typeByID[baseID]
						deepView := strings.HasPrefix(arm, "ro:deep:")
						if analysis.fieldClosureMutatesOnBaseView(baseTD, e.Name, deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "arrow property", e.Name, baseName, e.Span)
							break
						}
						if analysis.methodMutatesOnBaseView(baseTD, e.Name, "", deepView) {
							baseName := baseID
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "getter", e.Name, baseName, e.Span)
							break
						}
					} else if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[e.Name] {
						baseTD := c.typeByID[arm]
						if analysis.fieldClosureMutatesOnBase(baseTD, e.Name) {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "arrow property", e.Name, baseName, e.Span)
							break
						}
						if analysis.methodMutatesOnBase(baseTD, e.Name, "") {
							baseName := arm
							if baseTD != nil {
								baseName = baseTD.Name
							}
							emitRoMutDiag(hf, "getter", e.Name, baseName, e.Span)
							break
						}
					}
				}
			}
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil && st.Type != "" {
					checkReadonlyStripExpr(hf, st.Expr, st.Type, st.Span, 0)
				}
			case "for_of", "return", "throw":
				if st.Expr != nil {
					checkRoContExtract(st.Expr, st.Span)
					if st.Kind == "return" && hf.ReturnType != "" {
						checkReadonlyStripExpr(hf, st.Expr, hf.ReturnType, st.Span, 0)
					}
				}
			}
		}, onExpr)
		for _, p := range hf.Params {
			if p.DefaultVal != nil {
				schema.WalkExpr(p.DefaultVal, onExpr)
				if p.Type != "" {
					checkReadonlyStripExpr(hf, p.DefaultVal, p.Type, p.Span, 0)
				}
			}
		}
	}
}
