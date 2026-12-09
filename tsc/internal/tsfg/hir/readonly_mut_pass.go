// SPDX-License-Identifier: Apache-2.0
// Single-function fixed-point scan pass for readonly receiver mutation analysis.
package hir

import (
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (rm *readonlyMutCtx) scanFunctionPass(hf *schema.Function, addThisCall func(string, string), addVirtualCall func(string, string)) bool {
	c := rm.c
	fieldIdx := rm.fieldIdx
	resolveReturnFnVal := rm.resolveReturnFnVal
	mutatesThis := rm.mutatesThis
	returnEscapesMutable := rm.returnEscapesMutable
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
	subclasses := rm.subclasses
	ctorGlobalThisAliases := rm.ctorGlobalThisAliases
	ctorGlobalThisContainers := rm.ctorGlobalThisContainers
	fnOwnerClasses := rm.fnOwnerClasses
	ownerFrameForEnvVar := rm.ownerFrameForEnvVar
	isMutatingArrOp := rm.isMutatingArrOp
	isMutatingMapOp := rm.isMutatingMapOp
	isMutatingSetOp := rm.isMutatingSetOp
	isNonScalarRefType := rm.isNonScalarRefType
	isDeepReadonly := rm.isDeepReadonly
	collectOwnerContainerClosures := rm.collectOwnerContainerClosures
	collectOwnerFieldClosures := rm.collectOwnerFieldClosures
	ownerClassesForFn := rm.ownerClassesForFn
	markCtorGlobal := rm.markCtorGlobal
	progressed := false
	isCtor := hf.OwnerClass != "" && hf.Kind == "constructor"
	isMethod := hf.OwnerClass != "" && hf.Kind != "constructor"
	hasThisEnv := len(thisEnvVarsByFn[hf.ID]) > 0 || len(thisGlobalAliasesByFn[hf.ID]) > 0 ||
		len(thisGlobalContainersByFn[hf.ID]) > 0 ||
		len(thisContainerEnvByFn[hf.ID]) > 0 ||
		len(thisFieldEnvByFn[hf.ID]) > 0 || len(thisClosureEnvByFn[hf.ID]) > 0 ||
		len(thisDynClosureEnvByFn[hf.ID]) > 0 ||
		len(thisContClosureEnvByFn[hf.ID]) > 0 || len(thisDynContClosureEnvByFn[hf.ID]) > 0 ||
		len(thisAliasesByFn[hf.ID]) > 0 || len(thisContainersByFn[hf.ID]) > 0 ||
		len(thisFieldAliasesByFn[hf.ID]) > 0 || len(thisClosureAliasesByFn[hf.ID]) > 0 ||
		len(thisDynClosureAliasesByFn[hf.ID]) > 0 ||
		len(thisContClosureAliasesByFn[hf.ID]) > 0 || len(thisDynContClosureAliasesByFn[hf.ID]) > 0
	if !isMethod && !isCtor && !hasThisEnv {
		return false
	}
			thisAliases := thisAliasesByFn[hf.ID]
			if thisAliases == nil {
				thisAliases = map[string]bool{}
				thisAliasesByFn[hf.ID] = thisAliases
			}
			thisContainers := thisContainersByFn[hf.ID]
			if thisContainers == nil {
				thisContainers = map[string]bool{}
				thisContainersByFn[hf.ID] = thisContainers
			}
			thisFieldAliases := thisFieldAliasesByFn[hf.ID]
			if thisFieldAliases == nil {
				thisFieldAliases = map[string]bool{}
				thisFieldAliasesByFn[hf.ID] = thisFieldAliases
			}
			thisClosureAliases := thisClosureAliasesByFn[hf.ID]
			if thisClosureAliases == nil {
				thisClosureAliases = map[string]map[string]bool{}
				thisClosureAliasesByFn[hf.ID] = thisClosureAliases
			}
			thisDynClosureAliases := thisDynClosureAliasesByFn[hf.ID]
			if thisDynClosureAliases == nil {
				thisDynClosureAliases = map[string]bool{}
				thisDynClosureAliasesByFn[hf.ID] = thisDynClosureAliases
			}
			thisContClosureAliases := thisContClosureAliasesByFn[hf.ID]
			if thisContClosureAliases == nil {
				thisContClosureAliases = map[string]map[string]bool{}
				thisContClosureAliasesByFn[hf.ID] = thisContClosureAliases
			}
			thisDynContClosureAliases := thisDynContClosureAliasesByFn[hf.ID]
			if thisDynContClosureAliases == nil {
				thisDynContClosureAliases = map[string]bool{}
				thisDynContClosureAliasesByFn[hf.ID] = thisDynContClosureAliases
			}
			thisEnvVars := thisEnvVarsByFn[hf.ID]
			thisGlobalAliases := thisGlobalAliasesByFn[hf.ID]
			thisGlobalContainers := thisGlobalContainersByFn[hf.ID]
			thisContEnv := thisContainerEnvByFn[hf.ID]
			thisFieldEnv := thisFieldEnvByFn[hf.ID]
			thisClosureEnv := thisClosureEnvByFn[hf.ID]
			thisDynClosureEnv := thisDynClosureEnvByFn[hf.ID]
			thisContClosureEnv := thisContClosureEnvByFn[hf.ID]
			thisDynContClosureEnv := thisDynContClosureEnvByFn[hf.ID]

			markMut := func() {
				if isCtor {
					return
				}
				if !mutatesThis[hf.ID] {
					mutatesThis[hf.ID] = true
					progressed = true
				}
			}
			markAlias := func(name string) {
				if name != "" && !thisAliases[name] {
					thisAliases[name] = true
					progressed = true
				}
			}
			markContainer := func(name string) {
				if name != "" && !thisContainers[name] {
					thisContainers[name] = true
					progressed = true
				}
			}
			markFieldAlias := func(name string) {
				if name != "" && !thisFieldAliases[name] {
					thisFieldAliases[name] = true
					progressed = true
				}
			}
			markClosureAlias := func(name string, tgts []string) {
				if name == "" || len(tgts) == 0 {
					return
				}
				if thisClosureAliases[name] == nil {
					thisClosureAliases[name] = map[string]bool{}
				}
				for _, tgt := range tgts {
					if tgt != "" && !thisClosureAliases[name][tgt] {
						thisClosureAliases[name][tgt] = true
						progressed = true
					}
				}
			}

			var isThisRef func(e *schema.Expr, depth int) bool
			var holdsThis func(e *schema.Expr, depth int) bool
			isThisRef = func(e *schema.Expr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				switch e.Kind {
				case "this":
					return true
				case "env_var":
					return thisEnvVars[e.Name] || (e.EnvDepth == 0 && thisAliases[e.Name])
				case "local":
					return thisAliases[e.Name]
				case "global":
					return thisGlobalAliases[e.Target] || thisEnvVars[e.Name]
				case "cast", "non_null":
					return isThisRef(e.Left, depth+1)
				case "ternary":
					return isThisRef(e.Then, depth+1) || isThisRef(e.Else, depth+1)
				case "nullish":
					return isThisRef(e.Left, depth+1) || isThisRef(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return isThisRef(e.Left, depth+1) || isThisRef(e.Right, depth+1)
					}
				case "seq":
					if len(e.Args) > 0 {
						return isThisRef(e.Args[len(e.Args)-1], depth+1)
					}
				case "prop_get", "opt_prop", "elem_get":
					return holdsThis(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "call", "method_call", "super_method", "call_indirect", "opt_call":
					if isNonScalarRefType(e.Type) && !isDeepReadonly(e.Type) {
						if isThisRef(e.Receiver, depth+1) || holdsThis(e.Receiver, depth+1) {
							return true
						}
						for _, a := range e.Args {
							if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
			holdsThis = func(e *schema.Expr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				switch e.Kind {
				case "local":
					return thisContainers[e.Name]
				case "env_var":
					return thisContEnv[e.Name] || (e.EnvDepth == 0 && thisContainers[e.Name])
				case "global":
					return thisGlobalContainers[e.Target] || thisContEnv[e.Name]
				case "object_lit":
					for _, p := range e.Props {
						if isThisRef(p.Value, depth+1) || holdsThis(p.Value, depth+1) {
							return true
						}
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
							return true
						}
					}
				case "ternary":
					return holdsThis(e.Then, depth+1) || holdsThis(e.Else, depth+1)
				case "nullish":
					return holdsThis(e.Left, depth+1) || holdsThis(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return holdsThis(e.Left, depth+1) || holdsThis(e.Right, depth+1)
					}
				case "cast", "non_null":
					return holdsThis(e.Left, depth+1)
				case "seq":
					if len(e.Args) > 0 {
						return holdsThis(e.Args[len(e.Args)-1], depth+1)
					}
				case "prop_get", "opt_prop", "elem_get":
					return holdsThis(e.Receiver, depth+1)
				case "arr_op":
					if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
						return holdsThis(e.Receiver, depth+1)
					}
				case "new", "call", "method_call", "super_method", "call_indirect", "opt_call":
					if isNonScalarRefType(e.Type) && !isDeepReadonly(e.Type) {
						if isThisRef(e.Receiver, depth+1) || holdsThis(e.Receiver, depth+1) {
							return true
						}
						for _, a := range e.Args {
							if isThisRef(a, depth+1) || holdsThis(a, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
			var rootedInThis func(e *schema.Expr, depth int) bool
			rootedInThis = func(e *schema.Expr, depth int) bool {
				if e == nil || depth > 16 {
					return false
				}
				if isThisRef(e, depth) {
					return true
				}
				switch e.Kind {
				case "local":
					return thisFieldAliases[e.Name]
				case "env_var":
					return thisFieldEnv[e.Name] || (e.EnvDepth == 0 && thisFieldAliases[e.Name])
				case "mut_span":
					return rootedInThis(e.Receiver, depth+1)
				case "prop_get", "opt_prop", "elem_get":
					return rootedInThis(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return rootedInThis(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" || e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "splice" {
						return rootedInThis(e.Receiver, depth+1)
					}
				case "object_lit":
					for _, p := range e.Props {
						if p.Value != nil && isNonScalarRefType(p.Value.Type) && rootedInThis(p.Value, depth+1) {
							return true
						}
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						if a != nil && isNonScalarRefType(a.Type) && rootedInThis(a, depth+1) {
							return true
						}
					}
				case "cast", "non_null":
					return rootedInThis(e.Left, depth+1)
				case "ternary":
					return rootedInThis(e.Then, depth+1) || rootedInThis(e.Else, depth+1)
				case "nullish":
					return rootedInThis(e.Left, depth+1) || rootedInThis(e.Right, depth+1)
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						return rootedInThis(e.Left, depth+1) || rootedInThis(e.Right, depth+1)
					}
				case "seq":
					if len(e.Args) > 0 {
						return rootedInThis(e.Args[len(e.Args)-1], depth+1)
					}
				}
				return false
			}
			markDynClosureAlias := func(name string) {
				if name != "" && !thisDynClosureAliases[name] {
					thisDynClosureAliases[name] = true
					progressed = true
				}
			}
			markContClosureAlias := func(name string, tgts []string) {
				if name == "" || len(tgts) == 0 {
					return
				}
				if thisContClosureAliases[name] == nil {
					thisContClosureAliases[name] = map[string]bool{}
				}
				for _, tgt := range tgts {
					if tgt != "" && !thisContClosureAliases[name][tgt] {
						thisContClosureAliases[name][tgt] = true
						progressed = true
					}
				}
			}
			markDynContClosureAlias := func(name string) {
				if name != "" && !thisDynContClosureAliases[name] {
					thisDynContClosureAliases[name] = true
					progressed = true
				}
			}

			var closureTargetsOfExpr func(e *schema.Expr, depth int) ([]string, bool)
			var containerClosureTargetsOfExpr func(e *schema.Expr, depth int) ([]string, bool)
			containerClosureTargetsOfExpr = func(e *schema.Expr, depth int) ([]string, bool) {
				if e == nil || depth > 12 {
					return nil, false
				}
				switch e.Kind {
				case "prop_get", "opt_prop":
					ownerT := e.OwnerType
					if ownerT == "" && e.Receiver != nil {
						ownerT = e.Receiver.Type
					}
					if ownerT != "" && e.Name != "" {
						return collectOwnerContainerClosures(ownerT, e.Name)
					}
				case "global":
					if fieldIdx != nil && e.Target != "" {
						var out []string
						for tgt := range fieldIdx.globalContainerClosures[e.Target] {
							out = append(out, tgt)
						}
						return out, fieldIdx.globalContainerThisDyn[e.Target]
					}
				case "local":
					var out []string
					isDyn := thisDynContClosureAliases[e.Name]
					for tgt := range thisContClosureAliases[e.Name] {
						out = append(out, tgt)
					}
					if fieldIdx != nil {
						for tgt := range fieldIdx.localContainerClosures[hf.ID][e.Name] {
							out = append(out, tgt)
						}
						if fieldIdx.localContainerDynamic[hf.ID][e.Name] {
							isDyn = true
						}
					}
					return out, isDyn
				case "env_var":
					var out []string
					isDyn := thisDynContClosureEnv[e.Name] || (e.EnvDepth == 0 && thisDynContClosureAliases[e.Name])
					for tgt := range thisContClosureEnv[e.Name] {
						out = append(out, tgt)
					}
					if e.EnvDepth == 0 {
						for tgt := range thisContClosureAliases[e.Name] {
							out = append(out, tgt)
						}
					}
					if fieldIdx != nil {
						owner := ownerFrameForEnvVar(hf.ID, e.EnvDepth)
						for tgt := range fieldIdx.localContainerClosures[owner][e.Name] {
							out = append(out, tgt)
						}
						if fieldIdx.localContainerDynamic[owner][e.Name] {
							isDyn = true
						}
					}
					return out, isDyn
				case "spread":
					return containerClosureTargetsOfExpr(e.Left, depth+1)
				case "array_lit", "tuple_lit":
					var out []string
					isDyn := false
					for _, a := range e.Args {
						if a == nil {
							continue
						}
						t0, d0 := closureTargetsOfExpr(a, depth+1)
						out = append(out, t0...)
						if d0 {
							isDyn = true
						}
						t1, d1 := containerClosureTargetsOfExpr(a, depth+1)
						out = append(out, t1...)
						if d1 {
							isDyn = true
						}
					}
					return out, isDyn
				case "object_lit":
					var out []string
					isDyn := false
					for _, p := range e.Props {
						if p.Value == nil {
							continue
						}
						t0, d0 := closureTargetsOfExpr(p.Value, depth+1)
						out = append(out, t0...)
						if d0 {
							isDyn = true
						}
						t1, d1 := containerClosureTargetsOfExpr(p.Value, depth+1)
						out = append(out, t1...)
						if d1 {
							isDyn = true
						}
					}
					return out, isDyn
				case "cast", "non_null":
					return containerClosureTargetsOfExpr(e.Left, depth+1)
				case "ternary":
					t1, d1 := containerClosureTargetsOfExpr(e.Then, depth+1)
					t2, d2 := containerClosureTargetsOfExpr(e.Else, depth+1)
					return append(t1, t2...), d1 || d2
				case "nullish":
					t1, d1 := containerClosureTargetsOfExpr(e.Left, depth+1)
					t2, d2 := containerClosureTargetsOfExpr(e.Right, depth+1)
					return append(t1, t2...), d1 || d2
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						t1, d1 := containerClosureTargetsOfExpr(e.Left, depth+1)
						t2, d2 := containerClosureTargetsOfExpr(e.Right, depth+1)
						return append(t1, t2...), d1 || d2
					}
				case "seq":
					if len(e.Args) > 0 {
						return containerClosureTargetsOfExpr(e.Args[len(e.Args)-1], depth+1)
					}
				case "elem_get", "opt_elem":
					return containerClosureTargetsOfExpr(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" || e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "set_op":
					if e.Op == "values" || e.Op == "entries" || e.Op == "keys" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "slice" || e.Op == "concat" || e.Op == "filter" || e.Op == "reverse" || e.Op == "toReversed" || e.Op == "flat" || e.Op == "splice" || e.Op == "at" || e.Op == "find" || e.Op == "pop" || e.Op == "shift" || e.Op == "values" || e.Op == "entries" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				}
				return nil, false
			}

			closureTargetsOfExpr = func(e *schema.Expr, depth int) ([]string, bool) {
				if e == nil || depth > 12 {
					return nil, false
				}
				switch e.Kind {
				case "closure", "fn_ref":
					if e.Target != "" {
						return []string{e.Target}, false
					}
				case "prop_get", "opt_prop":
					if rootedInThis(e.Receiver, 0) && e.Name != "" {
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						if ownerT != "" {
							return collectOwnerFieldClosures(ownerT, e.Name)
						}
					}
				case "elem_get", "opt_elem":
					return containerClosureTargetsOfExpr(e.Receiver, depth+1)
				case "map_op":
					if e.Op == "get" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "arr_op":
					if e.Op == "pop" || e.Op == "shift" || e.Op == "find" || e.Op == "at" {
						return containerClosureTargetsOfExpr(e.Receiver, depth+1)
					}
				case "global":
					if fieldIdx != nil && e.Target != "" {
						var out []string
						for tgt := range fieldIdx.globalClosureTargets[e.Target] {
							out = append(out, tgt)
						}
						return out, fieldIdx.globalThisDyn[e.Target]
					}
				case "local":
					isDyn := thisDynClosureAliases[e.Name]
					var out []string
					if m := thisClosureAliases[e.Name]; len(m) > 0 {
						out = make([]string, 0, len(m))
						for tgt := range m {
							out = append(out, tgt)
						}
					}
					return out, isDyn
				case "env_var":
					isDyn := thisDynClosureEnv[e.Name] || (e.EnvDepth == 0 && thisDynClosureAliases[e.Name])
					var out []string
					for tgt := range thisClosureEnv[e.Name] {
						out = append(out, tgt)
					}
					if e.EnvDepth == 0 {
						for tgt := range thisClosureAliases[e.Name] {
							out = append(out, tgt)
						}
					}
					return out, isDyn
				case "cast", "non_null":
					return closureTargetsOfExpr(e.Left, depth+1)
				case "ternary":
					t1, d1 := closureTargetsOfExpr(e.Then, depth+1)
					t2, d2 := closureTargetsOfExpr(e.Else, depth+1)
					return append(t1, t2...), d1 || d2
				case "nullish":
					t1, d1 := closureTargetsOfExpr(e.Left, depth+1)
					t2, d2 := closureTargetsOfExpr(e.Right, depth+1)
					return append(t1, t2...), d1 || d2
				case "binary":
					if e.Op == "&&" || e.Op == "||" {
						t1, d1 := closureTargetsOfExpr(e.Left, depth+1)
						t2, d2 := closureTargetsOfExpr(e.Right, depth+1)
						return append(t1, t2...), d1 || d2
					}
				case "seq":
					if len(e.Args) > 0 {
						return closureTargetsOfExpr(e.Args[len(e.Args)-1], depth+1)
					}
				}
				return nil, false
			}
			recordLocalInit := func(name string, rhs *schema.Expr) {
				if name == "" || rhs == nil {
					return
				}
				if isThisRef(rhs, 0) {
					markAlias(name)
				}
				if holdsThis(rhs, 0) {
					markContainer(name)
				}
				if (rhs.Kind == "mut_span" && rootedInThis(rhs.Receiver, 0)) || (isNonScalarRefType(rhs.Type) && rootedInThis(rhs, 0)) {
					markFieldAlias(name)
				}
				if tgts, isDyn := closureTargetsOfExpr(rhs, 0); len(tgts) > 0 || isDyn {
					markClosureAlias(name, tgts)
					if isDyn {
						markDynClosureAlias(name)
					}
				}
				if cTgts, cDyn := containerClosureTargetsOfExpr(rhs, 0); len(cTgts) > 0 || cDyn {
					markContClosureAlias(name, cTgts)
					if cDyn {
						markDynContClosureAlias(name)
					}
				}
			}

			isMutableRootedEscape := func(e *schema.Expr) bool {
				return e != nil && isNonScalarRefType(e.Type) && rootedInThis(e, 0)
			}
			escapesThisOrMutableField := func(e *schema.Expr) bool {
				return isThisRef(e, 0) || holdsThis(e, 0) || isMutableRootedEscape(e)
			}
			taintContainerTarget := func(recv, val *schema.Expr) {
				if recv != nil && (recv.Kind == "local" || (recv.Kind == "env_var" && recv.EnvDepth == 0)) && val != nil {
					if tgts, isDyn := closureTargetsOfExpr(val, 0); len(tgts) > 0 || isDyn {
						markContClosureAlias(recv.Name, tgts)
						if isDyn {
							markDynContClosureAlias(recv.Name)
						}
					}
					if cTgts, cDyn := containerClosureTargetsOfExpr(val, 0); len(cTgts) > 0 || cDyn {
						markContClosureAlias(recv.Name, cTgts)
						if cDyn {
							markDynContClosureAlias(recv.Name)
						}
					}
				}
				if !escapesThisOrMutableField(val) {
					return
				}
				if recv != nil && (recv.Kind == "local" || (recv.Kind == "env_var" && recv.EnvDepth == 0)) {
					if isThisRef(val, 0) || holdsThis(val, 0) {
						markContainer(recv.Name)
					}
					if isMutableRootedEscape(val) {
						markFieldAlias(recv.Name)
					}
					return
				}
				if recv != nil && recv.Kind == "global" && recv.Target != "" {
					if markCtorGlobal(ctorGlobalThisContainers, hf.ID, recv.Target) {
						progressed = true
					}
				}
				markMut()
			}

			taintCallbackParam := func(cb *schema.Expr, paramIdx int, asThis, asContainer, asField bool) {
				if cb == nil {
					return
				}
				if cb.Kind != "closure" && cb.Kind != "fn_ref" {
					markMut()
					return
				}
				cbFn := c.fnByID[cb.Target]
				if cbFn == nil {
					markMut()
					return
				}
				addThisCall(hf.ID, cbFn.ID)
				offset := 0
				if cbFn.OwnerClass != "" && len(cbFn.Params) > 0 && cbFn.Params[0].Name == "this" {
					offset = 1
				}
				idx := paramIdx + offset
				if idx < 0 || idx >= len(cbFn.Params) {
					return
				}
				pname := cbFn.Params[idx].Name
				if pname == "" {
					return
				}
				if asThis {
					if thisAliasesByFn[cbFn.ID] == nil {
						thisAliasesByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisAliasesByFn[cbFn.ID][pname] {
						thisAliasesByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
				if asContainer {
					if thisContainersByFn[cbFn.ID] == nil {
						thisContainersByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisContainersByFn[cbFn.ID][pname] {
						thisContainersByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
				if asField {
					if thisFieldAliasesByFn[cbFn.ID] == nil {
						thisFieldAliasesByFn[cbFn.ID] = map[string]bool{}
					}
					if !thisFieldAliasesByFn[cbFn.ID][pname] {
						thisFieldAliasesByFn[cbFn.ID][pname] = true
						progressed = true
					}
				}
			}
			taintCallbackClosureParam := func(cb *schema.Expr, paramIdx int, tgts []string, isDyn bool) {
				if cb == nil || (len(tgts) == 0 && !isDyn) {
					return
				}
				var cbIDs []string
				cbDyn := false
				if (cb.Kind == "closure" || cb.Kind == "fn_ref") && cb.Target != "" {
					cbIDs = []string{cb.Target}
				} else {
					t1, d1 := closureTargetsOfExpr(cb, 0)
					cbIDs = append(cbIDs, t1...)
					if d1 {
						cbDyn = true
					}
					if fieldIdx != nil && fieldIdx.resolveFnVal != nil {
						t2, d2 := fieldIdx.resolveFnVal(hf.ID, cb, 0)
						cbIDs = append(cbIDs, t2...)
						if d2 {
							cbDyn = true
						}
					}
				}
				if cbDyn || len(cbIDs) == 0 {
					if isDyn {
						markMut()
					}
					for _, tgt := range tgts {
						addThisCall(hf.ID, tgt)
					}
					return
				}
				seenCB := map[string]bool{}
				for _, cbID := range cbIDs {
					if cbID == "" || seenCB[cbID] {
						continue
					}
					seenCB[cbID] = true
					cbFn := c.fnByID[cbID]
					if cbFn == nil {
						if isDyn {
							markMut()
						}
						for _, tgt := range tgts {
							addThisCall(hf.ID, tgt)
						}
						continue
					}
					addThisCall(hf.ID, cbFn.ID)
					offset := 0
					if cbFn.OwnerClass != "" && len(cbFn.Params) > 0 && cbFn.Params[0].Name == "this" {
						offset = 1
					}
					idx := paramIdx + offset
					if idx < 0 || idx >= len(cbFn.Params) {
						continue
					}
					pname := cbFn.Params[idx].Name
					if pname == "" {
						continue
					}
					if len(tgts) > 0 {
						if thisClosureAliasesByFn[cbFn.ID] == nil {
							thisClosureAliasesByFn[cbFn.ID] = map[string]map[string]bool{}
						}
						if thisClosureAliasesByFn[cbFn.ID][pname] == nil {
							thisClosureAliasesByFn[cbFn.ID][pname] = map[string]bool{}
						}
						if thisContClosureAliasesByFn[cbFn.ID] == nil {
							thisContClosureAliasesByFn[cbFn.ID] = map[string]map[string]bool{}
						}
						if thisContClosureAliasesByFn[cbFn.ID][pname] == nil {
							thisContClosureAliasesByFn[cbFn.ID][pname] = map[string]bool{}
						}
						for _, tgt := range tgts {
							if tgt != "" {
								if !thisClosureAliasesByFn[cbFn.ID][pname][tgt] {
									thisClosureAliasesByFn[cbFn.ID][pname][tgt] = true
									progressed = true
								}
								if !thisContClosureAliasesByFn[cbFn.ID][pname][tgt] {
									thisContClosureAliasesByFn[cbFn.ID][pname][tgt] = true
									progressed = true
								}
							}
						}
					}
					if isDyn {
						if thisDynClosureAliasesByFn[cbFn.ID] == nil {
							thisDynClosureAliasesByFn[cbFn.ID] = map[string]bool{}
						}
						if !thisDynClosureAliasesByFn[cbFn.ID][pname] {
							thisDynClosureAliasesByFn[cbFn.ID][pname] = true
							progressed = true
						}
						if thisDynContClosureAliasesByFn[cbFn.ID] == nil {
							thisDynContClosureAliasesByFn[cbFn.ID] = map[string]bool{}
						}
						if !thisDynContClosureAliasesByFn[cbFn.ID][pname] {
							thisDynContClosureAliasesByFn[cbFn.ID][pname] = true
							progressed = true
						}
					}
				}
			}

			addArgClosureCalls := func(a *schema.Expr) {
				if isCtor || a == nil {
					return
				}
				cTgts, cDyn := closureTargetsOfExpr(a, 0)
				if cDyn {
					markMut()
				}
				for _, tgt := range cTgts {
					addThisCall(hf.ID, tgt)
				}
				contTgts, contDyn := containerClosureTargetsOfExpr(a, 0)
				if contDyn {
					markMut()
				}
				for _, tgt := range contTgts {
					addThisCall(hf.ID, tgt)
				}
			}

			scanExpr := func(e *schema.Expr) {
				switch e.Kind {
				case "assign":
					if e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
						recordLocalInit(e.Left.Name, e.Right)
					} else if e.Left != nil && e.Left.Kind == "global" && e.Right != nil {
						addArgClosureCalls(e.Right)
						if escapesThisOrMutableField(e.Right) {
							if isThisRef(e.Right, 0) {
								if markCtorGlobal(ctorGlobalThisAliases, hf.ID, e.Left.Target) {
									progressed = true
								}
							}
							if holdsThis(e.Right, 0) || isMutableRootedEscape(e.Right) {
								if markCtorGlobal(ctorGlobalThisContainers, hf.ID, e.Left.Target) {
									progressed = true
								}
							}
							markMut()
						}
					} else if e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0 && e.Right != nil {
						addArgClosureCalls(e.Right)
						if escapesThisOrMutableField(e.Right) {
						owner := ownerFrameForEnvVar(hf.ID, e.Left.EnvDepth)
						if isThisRef(e.Right, 0) {
							if thisAliasesByFn[owner] == nil {
								thisAliasesByFn[owner] = map[string]bool{}
							}
							if !thisAliasesByFn[owner][e.Left.Name] {
								thisAliasesByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						if holdsThis(e.Right, 0) {
							if thisContainersByFn[owner] == nil {
								thisContainersByFn[owner] = map[string]bool{}
							}
							if !thisContainersByFn[owner][e.Left.Name] {
								thisContainersByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						if isMutableRootedEscape(e.Right) {
							if thisFieldAliasesByFn[owner] == nil {
								thisFieldAliasesByFn[owner] = map[string]bool{}
							}
							if !thisFieldAliasesByFn[owner][e.Left.Name] {
								thisFieldAliasesByFn[owner][e.Left.Name] = true
								progressed = true
							}
						}
						markMut()
						}
					}
				case "prop_set":
					if rootedInThis(e.Receiver, 0) {
						markMut()
					} else {
						taintContainerTarget(e.Receiver, e.Right)
					}
				case "elem_set":
					rhs := e.Right
					if rhs == nil && len(e.Args) > 0 {
						rhs = e.Args[len(e.Args)-1]
					}
					if rootedInThis(e.Receiver, 0) {
						markMut()
					} else {
						taintContainerTarget(e.Receiver, rhs)
					}
				case "mut_span":
					if rootedInThis(e.Receiver, 0) {
						markMut()
					}
				case "arr_op":
					if isMutatingArrOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					}
					recvHolds := holdsThis(e.Receiver, 0)
					recvRooted := rootedInThis(e.Receiver, 0)
					recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
					if len(e.Args) >= 1 {
						switch e.Op {
						case "forEach", "map", "filter", "find", "findIndex", "some", "every", "flatMap":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
							if recvHolds || recvRooted {
								taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
							}
						case "reduce", "reduceRight":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 3, recvCTgts, recvCDyn)
							if len(e.Args) >= 2 {
								t1, d1 := closureTargetsOfExpr(e.Args[1], 0)
								t2, d2 := containerClosureTargetsOfExpr(e.Args[1], 0)
								taintCallbackClosureParam(e.Args[0], 0, append(t1, t2...), d1 || d2)
							} else {
								taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							}
							initEsc := len(e.Args) >= 2 && escapesThisOrMutableField(e.Args[1])
							if recvHolds || recvRooted || initEsc {
								if initEsc {
									taintCallbackParam(e.Args[0], 0, isThisRef(e.Args[1], 0), holdsThis(e.Args[1], 0), isMutableRootedEscape(e.Args[1]))
								} else if recvHolds || recvRooted {
									taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								}
								if recvHolds || recvRooted {
									taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
									taintCallbackParam(e.Args[0], 3, false, recvHolds, recvRooted)
								}
							}
						case "sort":
							addArgClosureCalls(e.Args[0])
							taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
							taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
							if recvHolds || recvRooted {
								taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
								taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							}
						}
					}
				case "map_op":
					if isMutatingMapOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "set" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					} else if e.Op == "forEach" && len(e.Args) >= 1 {
						addArgClosureCalls(e.Args[0])
						recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
						taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
						recvHolds := holdsThis(e.Receiver, 0)
						recvRooted := rootedInThis(e.Receiver, 0)
						if recvHolds || recvRooted {
							taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
						}
					}
				case "set_op":
					if isMutatingSetOp(e.Op) {
						if rootedInThis(e.Receiver, 0) {
							markMut()
						}
						if e.Op == "add" {
							for _, a := range e.Args {
								taintContainerTarget(e.Receiver, a)
							}
						}
					} else if e.Op == "forEach" && len(e.Args) >= 1 {
						addArgClosureCalls(e.Args[0])
						recvCTgts, recvCDyn := containerClosureTargetsOfExpr(e.Receiver, 0)
						taintCallbackClosureParam(e.Args[0], 0, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 1, recvCTgts, recvCDyn)
						taintCallbackClosureParam(e.Args[0], 2, recvCTgts, recvCDyn)
						recvHolds := holdsThis(e.Receiver, 0)
						recvRooted := rootedInThis(e.Receiver, 0)
						if recvHolds || recvRooted {
							taintCallbackParam(e.Args[0], 0, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 1, recvHolds, recvHolds, recvHolds || recvRooted)
							taintCallbackParam(e.Args[0], 2, false, recvHolds, recvRooted)
						}
					}
				case "unary":
					if (e.Op == "++" || e.Op == "--") && e.Left != nil && (e.Left.Kind == "prop_get" || e.Left.Kind == "elem_get") && rootedInThis(e.Left.Receiver, 0) {
						markMut()
					}
				case "closure":
					if e.Target != "" {
						addThisCall(hf.ID, e.Target)
					}
				case "prop_get", "opt_prop":
					if rootedInThis(e.Receiver, 0) && e.Name != "" {
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerT)) {
							arm := rawArm
							if baseID := c.readonlyViewBase[arm]; baseID != "" {
								arm = baseID
							}
							if otd := c.typeByID[arm]; otd != nil {
								visitedDyn := map[string]bool{}
								var walkDynGet func(dtd *schema.TypeDecl)
								walkDynGet = func(dtd *schema.TypeDecl) {
									if dtd == nil || visitedDyn[dtd.ID] {
										return
									}
									visitedDyn[dtd.ID] = true
									if gs := c.findMethod(dtd, e.Name, "getter"); gs != nil {
										if gs.FunctionID != "" {
											addThisCall(hf.ID, gs.FunctionID)
										} else {
											markMut()
										}
									}
									for _, sub := range subclasses[dtd.ID] {
										walkDynGet(sub)
									}
									if dtd.Kind == "interface" || dtd.Kind == "struct_lit" {
										for _, implID := range dtd.ImplementingID {
											walkDynGet(c.typeByID[implID])
										}
									}
								}
								walkDynGet(otd)
							}
						}
					}
				case "new", "super_ctor":
					callee := c.fnByID[e.Target]
					if callee == nil && e.Kind == "new" {
						if td := c.typeByID[e.Type]; td != nil && td.ConstructorID != "" {
							callee = c.fnByID[td.ConstructorID]
						}
					}
					offset := 1
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i+offset >= len(callee.Params) || !isDeepReadonly(callee.Params[i+offset].Type) {
								markMut()
								if callee != nil && i+offset < len(callee.Params) {
									if pname := callee.Params[i+offset].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "method_call", "super_method":
					if isThisRef(e.Receiver, 0) {
						if e.Target != "" {
							addThisCall(hf.ID, e.Target)
						}
						if e.Kind == "method_call" && e.Name != "" {
							addVirtualCall(hf.ID, e.Name)
							ownerT := e.OwnerType
							if ownerT == "" && e.Receiver != nil {
								ownerT = e.Receiver.Type
							}
							if ownerT != "" {
								fTgts, fDyn := collectOwnerFieldClosures(ownerT, e.Name)
								if fDyn {
									markMut()
								}
								for _, tgt := range fTgts {
									addThisCall(hf.ID, tgt)
								}
							}
						}
					} else if rootedInThis(e.Receiver, 0) {
						if e.Target != "" {
							addThisCall(hf.ID, e.Target)
						}
						ownerT := e.OwnerType
						if ownerT == "" && e.Receiver != nil {
							ownerT = e.Receiver.Type
						}
						if ownerT != "" && e.Name != "" {
							fTgts, fDyn := collectOwnerFieldClosures(ownerT, e.Name)
							if fDyn {
								markMut()
							}
							for _, tgt := range fTgts {
								addThisCall(hf.ID, tgt)
							}
							for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerT)) {
								arm := rawArm
								if baseID := c.readonlyViewBase[arm]; baseID != "" {
									arm = baseID
								}
								if otd := c.typeByID[arm]; otd != nil {
									visitedDyn := map[string]bool{}
									foundAnyImpl := false
									hasUnimpl := false
									var walkDyn func(dtd *schema.TypeDecl)
									walkDyn = func(dtd *schema.TypeDecl) {
										if dtd == nil || visitedDyn[dtd.ID] {
											return
										}
										visitedDyn[dtd.ID] = true
										if ms := c.findMethod(dtd, e.Name, "method"); ms != nil {
											if ms.FunctionID != "" {
												addThisCall(hf.ID, ms.FunctionID)
												foundAnyImpl = true
											} else {
												hasUnimpl = true
											}
										}
										if gs := c.findMethod(dtd, e.Name, "getter"); gs != nil {
											if gs.FunctionID != "" {
												addThisCall(hf.ID, gs.FunctionID)
												foundAnyImpl = true
											} else {
												hasUnimpl = true
											}
										}
										for _, sub := range subclasses[dtd.ID] {
											walkDyn(sub)
										}
										if dtd.Kind == "interface" || dtd.Kind == "struct_lit" {
											for _, implID := range dtd.ImplementingID {
												walkDyn(c.typeByID[implID])
											}
										}
									}
									walkDyn(otd)
									if !foundAnyImpl && hasUnimpl {
										markMut()
									}
								}
							}
						}
					}
					callee := c.fnByID[e.Target]
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i+1 >= len(callee.Params) || !isDeepReadonly(callee.Params[i+1].Type) {
								markMut()
								if callee != nil && i+1 < len(callee.Params) {
									if pname := callee.Params[i+1].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "call":
					callee := c.fnByID[e.Target]
					for i, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							if callee == nil || i >= len(callee.Params) || !isDeepReadonly(callee.Params[i].Type) {
								markMut()
								if callee != nil && i < len(callee.Params) {
									if pname := callee.Params[i].Name; pname != "" {
										if isThisRef(a, 0) {
											if thisAliasesByFn[callee.ID] == nil {
												thisAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisAliasesByFn[callee.ID][pname] {
												thisAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if holdsThis(a, 0) {
											if thisContainersByFn[callee.ID] == nil {
												thisContainersByFn[callee.ID] = map[string]bool{}
											}
											if !thisContainersByFn[callee.ID][pname] {
												thisContainersByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if isMutableRootedEscape(a) {
											if thisFieldAliasesByFn[callee.ID] == nil {
												thisFieldAliasesByFn[callee.ID] = map[string]bool{}
											}
											if !thisFieldAliasesByFn[callee.ID][pname] {
												thisFieldAliasesByFn[callee.ID][pname] = true
												progressed = true
											}
										}
										if fnOwnerClasses[callee.ID] == nil {
											fnOwnerClasses[callee.ID] = map[string]bool{}
										}
										for _, oc := range ownerClassesForFn(hf.ID) {
											if !fnOwnerClasses[callee.ID][oc] {
												fnOwnerClasses[callee.ID][oc] = true
												progressed = true
											}
										}
									}
								}
							}
						}
					}
				case "call_indirect", "opt_call":
					cbTgts, cbDyn := closureTargetsOfExpr(e.Receiver, 0)
					if cbDyn {
						markMut()
					}
					for _, tgt := range cbTgts {
						addThisCall(hf.ID, tgt)
					}
					for _, a := range e.Args {
						addArgClosureCalls(a)
						if escapesThisOrMutableField(a) {
							markMut()
						}
					}
				}
			}
			scanStmt := func(st *schema.Stmt) {
				if st.Kind == "var" && st.Name != "" && st.Expr != nil {
					recordLocalInit(st.Name, st.Expr)
				}
				if st.Kind == "for_of" {
					if holdsThis(st.Expr, 0) {
						if st.Name != "" {
							markAlias(st.Name)
							markContainer(st.Name)
						}
						for _, iv := range st.IterVars {
							markAlias(iv)
							markContainer(iv)
						}
					}
					if rootedInThis(st.Expr, 0) {
						if st.Name != "" {
							markFieldAlias(st.Name)
						}
						for _, iv := range st.IterVars {
							markFieldAlias(iv)
						}
					}
					if cTgts, cDyn := containerClosureTargetsOfExpr(st.Expr, 0); len(cTgts) > 0 || cDyn {
						if st.Name != "" {
							markClosureAlias(st.Name, cTgts)
							markContClosureAlias(st.Name, cTgts)
							if cDyn {
								markDynClosureAlias(st.Name)
								markDynContClosureAlias(st.Name)
							}
						}
						for _, iv := range st.IterVars {
							markClosureAlias(iv, cTgts)
							markContClosureAlias(iv, cTgts)
							if cDyn {
								markDynClosureAlias(iv)
								markDynContClosureAlias(iv)
							}
						}
					}
				}
				if st.Kind == "throw" && st.Expr != nil {
					if escapesThisOrMutableField(st.Expr) {
						markMut()
					}
					thTgts, thDyn := closureTargetsOfExpr(st.Expr, 0)
					if thDyn {
						markMut()
					}
					for _, tgt := range thTgts {
						addThisCall(hf.ID, tgt)
					}
					addArgClosureCalls(st.Expr)
				}
				if st.Kind == "try" && st.CatchVar != "" {
					schema.WalkStmts(st.Body, func(inner *schema.Stmt) {
						if inner.Kind == "throw" && inner.Expr != nil {
							recordLocalInit(st.CatchVar, inner.Expr)
						}
					}, func(innerE *schema.Expr) {
						switch innerE.Kind {
						case "call", "method_call", "super_method", "call_indirect", "opt_call", "new":
							taintsCatch := escapesThisOrMutableField(innerE.Receiver)
							if !taintsCatch {
								for _, a := range innerE.Args {
									if escapesThisOrMutableField(a) {
										taintsCatch = true
										break
									}
								}
							}
							if !taintsCatch {
								for _, oc := range ownerClassesForFn(hf.ID) {
									if len(ctorGlobalThisAliases[oc]) > 0 || len(ctorGlobalThisContainers[oc]) > 0 {
										taintsCatch = true
										break
									}
								}
							}
							if taintsCatch {
								markAlias(st.CatchVar)
								markContainer(st.CatchVar)
								markFieldAlias(st.CatchVar)
							}
						}
					})
				}
				if st.Kind == "return" && st.Expr != nil {
					if escapesThisOrMutableField(st.Expr) && !isDeepReadonly(hf.ReturnType) {
						if types.RemoveNullishUnion(hf.ReturnType) == "unknown" {
							markMut()
						} else if !returnEscapesMutable[hf.ID] {
							returnEscapesMutable[hf.ID] = true
							progressed = true
						}
					}
					retTgts, retDyn := closureTargetsOfExpr(st.Expr, 0)
					if retDyn {
						markMut()
					}
					for _, tgt := range retTgts {
						addThisCall(hf.ID, tgt)
					}
					contRetTgts, contRetDyn := containerClosureTargetsOfExpr(st.Expr, 0)
					if contRetDyn {
						markMut()
					}
					for _, tgt := range contRetTgts {
						addThisCall(hf.ID, tgt)
					}
					if hf.Kind == "getter" && !retDyn && len(retTgts) == 0 && resolveReturnFnVal != nil {
						rmRet := types.RemoveNullishUnion(hf.ReturnType)
						rmExpr := types.RemoveNullishUnion(st.Expr.Type)
						rArms, _, _, rUnk := c.extractCallableArms(rmRet)
						eArms, _, _, eUnk := c.extractCallableArms(rmExpr)
						if len(rArms) > 0 || rUnk || rmRet == "unknown" || len(eArms) > 0 || eUnk || rmExpr == "unknown" {
							gTgts, gDyn := resolveReturnFnVal(hf.ID, st.Expr, 0)
							if gDyn {
								markMut()
							}
							for _, tgt := range gTgts {
								addThisCall(hf.ID, tgt)
							}
						}
					}
				}
			}
			schema.WalkStmts(hf.Body, scanStmt, scanExpr)
	return progressed
}
