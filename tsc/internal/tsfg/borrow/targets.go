// SPDX-License-Identifier: Apache-2.0
// Constructor, method, accessor, object-literal, and function-value call target resolution.
package borrow

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *Checker) resolveCtorTarget(e *schema.Expr) string {
	if e == nil {
		return ""
	}
	if e.Target != "" && c.fnByID[e.Target] != nil {
		return e.Target
	}
	classID := e.OwnerType
	if classID == "" {
		classID = e.Type
	}
	for cur := c.typeByID[classID]; cur != nil; cur = c.typeByID[cur.BaseClass] {
		if cur.ConstructorID != "" && c.fnByID[cur.ConstructorID] != nil {
			return cur.ConstructorID
		}
		if m := c.host.FindMethod(cur, "constructor", "constructor"); m != nil && c.fnByID[m.FunctionID] != nil {
			return m.FunctionID
		}
		if cur.BaseClass == "" {
			break
		}
	}
	return ""
}

// resolveCallTargets returns all concrete HIR function IDs reachable from a direct, super, or virtual/interface call.
func (c *Checker) findCallMethodsOnType(td *schema.TypeDecl, methodName string, targetID string, argCount int) ([]string, bool) {
	if td == nil {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	hasUnk := false
	addSlot := func(m *schema.MethodSlot) {
		if m == nil {
			return
		}
		id := m.FunctionID
		if id != "" && c.fnByID[id] != nil && !strings.HasPrefix(id, "extern:") {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		} else if id != "" {
			hasUnk = true
		}
	}
	methodKind := "method"
	if targetID != "" {
		if fn := c.fnByID[targetID]; fn != nil && (fn.Kind == "getter" || fn.Kind == "setter") {
			methodKind = fn.Kind
		} else if strings.HasPrefix(targetID, "get:") || strings.HasPrefix(targetID, "getter:") {
			methodKind = "getter"
		} else if strings.HasPrefix(targetID, "set:") || strings.HasPrefix(targetID, "setter:") {
			methodKind = "setter"
		}
	}
	addSlot(c.host.FindMethod(td, methodName, methodKind))
	if targetID == "" {
		if argCount == 0 {
			addSlot(c.host.FindMethod(td, methodName, "getter"))
		} else if argCount == 1 {
			addSlot(c.host.FindMethod(td, methodName, "setter"))
		}
	}
	if methodKind == "method" {
		specName := ""
		if idx := strings.LastIndex(targetID, "#"); idx >= 0 {
			specName = targetID[idx+1:]
		}
		if specName != "" && specName != methodName {
			addSlot(c.host.FindMethod(td, specName, "generic_method_spec"))
		} else if methodName != "" {
			for i := range td.Methods {
				m := &td.Methods[i]
				if m.Kind == "generic_method_spec" && (m.Name == methodName || strings.HasPrefix(m.Name, methodName+"__")) {
					addSlot(m)
				}
			}
		}
	}
	return out, hasUnk
}

func (c *Checker) resolveAccessorTargets(e *schema.Expr, kind string) ([]string, bool) {
	if e == nil || e.Receiver == nil || e.Name == "" {
		return nil, false
	}
	recvT := types.RemoveNullishUnion(e.Receiver.Type)
	if recvT == "" || recvT == "unknown" {
		return nil, true
	}
	targetSet := map[string]bool{}
	hasUnknown := false
	addMethod := func(m *schema.MethodSlot) {
		if m == nil {
			return
		}
		if m.FunctionID != "" && c.fnByID[m.FunctionID] != nil && !strings.HasPrefix(m.FunctionID, "extern:") {
			targetSet[m.FunctionID] = true
		} else {
			hasUnknown = true
		}
	}
	for _, rawArm := range types.SplitUnionTopLevel(recvT) {
		arm := rawArm
		if base := c.readonlyViewBase[arm]; base != "" {
			arm = base
		}
		if arm == "" || arm == "unknown" {
			hasUnknown = true
			continue
		}
		td := c.typeByID[arm]
		if td == nil {
			if strings.HasPrefix(arm, "type:") {
				hasUnknown = true
			}
			continue
		}
		c.host.EnsureTypePopulated(td)
		if isConcreteClassLikeType(td) {
			addMethod(c.host.FindMethod(td, e.Name, kind))
			for _, subTD := range c.host.Types() {
				if !isConcreteClassLikeType(subTD) || subTD.ID == td.ID || strings.HasPrefix(subTD.ID, "ro:") {
					continue
				}
				if c.host.IsSubclassOf(subTD, td) {
					addMethod(c.host.FindMethod(subTD, e.Name, kind))
				}
			}
		} else {
			addMethod(c.host.FindMethod(td, e.Name, kind))
			for _, implTD := range c.host.Types() {
				if (!isConcreteClassLikeType(implTD) && implTD.Kind != "struct_lit") || implTD.ID == td.ID || strings.HasPrefix(implTD.ID, "ro:") {
					continue
				}
				if slices.Contains(implTD.Implements, td.ID) || slices.Contains(td.ImplementingID, implTD.ID) || c.host.TypeStructurallyHasShape(implTD, td) {
					addMethod(c.host.FindMethod(implTD, e.Name, kind))
				}
			}
		}
	}
	out := make([]string, 0, len(targetSet))
	for id := range targetSet {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, hasUnknown
}

func (c *Checker) ensureBorrowObjLitCallables() {
	if c == nil || c.borrowObjLitScanned {
		return
	}
	c.borrowObjLitScanned = true
	c.borrowObjLitCallables = map[string][]string{}
	c.borrowObjLitCallableUnknown = map[string]bool{}

	recordCallable := func(typeIDs []string, propName string, val *schema.Expr) {
		if propName == "" || val == nil {
			return
		}
		var walkVal func(ex *schema.Expr, depth int)
		walkVal = func(ex *schema.Expr, depth int) {
			if ex == nil || depth > 12 {
				return
			}
			switch ex.Kind {
			case "closure", "fn_ref":
				if ex.Target != "" && c.fnByID[ex.Target] != nil && !strings.HasPrefix(ex.Target, "extern:") {
					for _, tid := range typeIDs {
						if tid == "" {
							continue
						}
						k := tid + "#" + propName
						if !slices.Contains(c.borrowObjLitCallables[k], ex.Target) {
							c.borrowObjLitCallables[k] = append(c.borrowObjLitCallables[k], ex.Target)
						}
					}
					return
				}
				for _, tid := range typeIDs {
					if tid != "" {
						c.borrowObjLitCallableUnknown[tid+"#"+propName] = true
					}
				}
			case "cast", "non_null":
				walkVal(ex.Left, depth+1)
			case "ternary":
				walkVal(ex.Then, depth+1)
				walkVal(ex.Else, depth+1)
			case "nullish":
				walkVal(ex.Left, depth+1)
				walkVal(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkVal(ex.Left, depth+1)
					walkVal(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkVal(ex.Args[len(ex.Args)-1], depth+1)
				}
			default:
				ft := types.RemoveNullishUnion(ex.Type)
				arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
				if len(arms) > 0 || hasUnk || ft == "unknown" {
					for _, tid := range typeIDs {
						if tid != "" {
							c.borrowObjLitCallableUnknown[tid+"#"+propName] = true
						}
					}
				}
			}
		}
		walkVal(val, 0)
	}

	var scanObjLit func(targetType string, rhs *schema.Expr, depth int)
	scanObjLit = func(targetType string, rhs *schema.Expr, depth int) {
		if rhs == nil || depth > 16 {
			return
		}
		switch rhs.Kind {
		case "cast", "non_null":
			if rhs.Kind == "cast" && rhs.Type != "" {
				scanObjLit(rhs.Type, rhs.Left, depth+1)
			}
			scanObjLit(targetType, rhs.Left, depth+1)
			return
		case "ternary":
			scanObjLit(targetType, rhs.Then, depth+1)
			scanObjLit(targetType, rhs.Else, depth+1)
			return
		case "nullish":
			scanObjLit(targetType, rhs.Left, depth+1)
			scanObjLit(targetType, rhs.Right, depth+1)
			return
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				scanObjLit(targetType, rhs.Left, depth+1)
				scanObjLit(targetType, rhs.Right, depth+1)
			}
			return
		case "seq":
			if len(rhs.Args) > 0 {
				scanObjLit(targetType, rhs.Args[len(rhs.Args)-1], depth+1)
			}
			return
		case "tuple_lit":
			tupT := targetType
			if tupT == "" {
				tupT = rhs.Type
			}
			elems := types.ParseTupleTypes(tupT)
			for i, a := range rhs.Args {
				elT := ""
				if i < len(elems) {
					elT = elems[i]
				}
				scanObjLit(elT, a, depth+1)
			}
			return
		case "array_lit":
			arrT := targetType
			if arrT == "" {
				arrT = rhs.Type
			}
			elT, _, _ := types.ParseArrayLikeElem(arrT)
			for _, a := range rhs.Args {
				scanObjLit(elT, a, depth+1)
			}
			return
		case "object_lit":
		default:
			return
		}
		var typeIDs []string
		addTypeIDs := func(t string) {
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
				if base := c.readonlyViewBase[arm]; base != "" {
					arm = base
				}
				if arm != "" && !slices.Contains(typeIDs, arm) {
					typeIDs = append(typeIDs, arm)
				}
			}
		}
		addTypeIDs(rhs.Type)
		addTypeIDs(targetType)
		for _, p := range rhs.Props {
			if p.Value == nil {
				continue
			}
			recordCallable(typeIDs, p.Key, p.Value)
			propTarget := ""
			for _, tid := range typeIDs {
				if td := c.typeByID[tid]; td != nil {
					if fi := schema.FindFieldIndex(td, p.Key); fi >= 0 {
						propTarget = td.Fields[fi].Type
						break
					}
				}
			}
			scanObjLit(propTarget, p.Value, depth+1)
		}
	}

	for _, g := range c.host.Globals() {
		if g != nil && g.InitExpr != nil {
			scanObjLit(g.Type, g.InitExpr, 0)
		}
	}
	for _, hf := range c.host.Functions() {
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil {
					scanObjLit(st.Type, st.Expr, 0)
				}
			case "return":
				if st.Expr != nil {
					scanObjLit(hf.ReturnType, st.Expr, 0)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "object_lit":
				scanObjLit(e.Type, e, 0)
			case "assign":
				if e.Left != nil && e.Right != nil {
					scanObjLit(e.Left.Type, e.Right, 0)
				}
			case "prop_set":
				if e.Right != nil {
					scanObjLit(e.Type, e.Right, 0)
					var recvIDs []string
					addIDs := func(t string) {
						for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
							if base := c.readonlyViewBase[arm]; base != "" {
								arm = base
							}
							if arm != "" && !slices.Contains(recvIDs, arm) {
								recvIDs = append(recvIDs, arm)
							}
						}
					}
					addIDs(e.OwnerType)
					if e.Receiver != nil {
						addIDs(e.Receiver.Type)
					}
					recordCallable(recvIDs, e.Name, e.Right)
				}
			case "elem_set":
				if rhs := schema.AssignRHS(e); rhs != nil {
					elT := e.Type
					if e.Receiver != nil {
						if ae, _, ok := types.ParseArrayLikeElem(e.Receiver.Type); ok && ae != "" {
							elT = ae
						}
					}
					scanObjLit(elT, rhs, 0)
				}
			case "cast":
				if e.Left != nil {
					scanObjLit(e.Type, e.Left, 0)
				}
			case "call", "method_call", "super_method", "new":
				if callee := c.fnByID[e.Target]; callee != nil {
					off := 0
					if callee.OwnerClass != "" && len(callee.Params) > 0 && callee.Params[0].Name == "this" {
						off = 1
					}
					for i, a := range e.Args {
						if i+off < len(callee.Params) {
							scanObjLit(callee.Params[i+off].Type, a, 0)
						}
					}
				}
			}
		})
	}
}

func (c *Checker) calleeParamOffset(fnID string, defaultOff int) int {
	if defaultOff == 0 {
		return 0
	}
	if tf := c.fnByID[fnID]; tf != nil {
		if len(tf.Params) > 0 && tf.Params[0].Name == "this" {
			return 1
		}
		return 0
	}
	return defaultOff
}

func (c *Checker) resolveCallTargets(e *schema.Expr) ([]string, bool) {
	if e == nil {
		return nil, true
	}
	switch e.Kind {
	case "call", "super_method":
		if strings.HasPrefix(e.Target, "builtin:") {
			return nil, false
		}
		if e.Target != "" && c.fnByID[e.Target] != nil && !strings.HasPrefix(e.Target, "extern:") {
			return []string{e.Target}, false
		}
		return nil, true
	case "new", "super_ctor":
		if cid := c.resolveCtorTarget(e); cid != "" && !strings.HasPrefix(cid, "extern:") {
			return []string{cid}, false
		}
		return nil, true
	case "method_call":
		c.ensureBorrowObjLitCallables()
		targetSet := map[string]bool{}
		hasUnknown := false
		if e.Target != "" {
			if c.fnByID[e.Target] != nil && !strings.HasPrefix(e.Target, "extern:") {
				targetSet[e.Target] = true
			} else {
				hasUnknown = true
			}
		}
		ownerType := e.OwnerType
		if ownerType == "" && e.Receiver != nil {
			ownerType = e.Receiver.Type
		}
		addObjLitTargetsFor := func(tid string) bool {
			k := tid + "#" + e.Name
			added := false
			if c.borrowObjLitCallableUnknown[k] {
				hasUnknown = true
				added = true
			}
			for _, fid := range c.borrowObjLitCallables[k] {
				targetSet[fid] = true
				added = true
			}
			return added
		}
		if ownerType == "" || ownerType == "unknown" {
			hasUnknown = true
		} else {
			for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
				arm := rawArm
				if base := c.readonlyViewBase[arm]; base != "" {
					arm = base
				}
				td := c.typeByID[arm]
				if td == nil {
					hasUnknown = true
					continue
				}
				c.host.EnsureTypePopulated(td)
				if isConcreteClassLikeType(td) {
					foundClassImpl := false
					fids, armUnk := c.findCallMethodsOnType(td, e.Name, e.Target, len(e.Args))
					if armUnk {
						hasUnknown = true
					}
					for _, fid := range fids {
						targetSet[fid] = true
						foundClassImpl = true
					}
					if addObjLitTargetsFor(td.ID) {
						foundClassImpl = true
					}
					for _, subTD := range c.host.Types() {
						if !isConcreteClassLikeType(subTD) || subTD.ID == td.ID || strings.HasPrefix(subTD.ID, "ro:") {
							continue
						}
						if c.host.IsSubclassOf(subTD, td) {
							subFids, subUnk := c.findCallMethodsOnType(subTD, e.Name, e.Target, len(e.Args))
							if subUnk {
								hasUnknown = true
							}
							for _, fid := range subFids {
								targetSet[fid] = true
								foundClassImpl = true
							}
							if addObjLitTargetsFor(subTD.ID) {
								foundClassImpl = true
							}
						}
					}
					if !foundClassImpl {
						if fi := schema.FindFieldIndex(td, e.Name); fi >= 0 {
							ft := types.RemoveNullishUnion(td.Fields[fi].Type)
							arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
							if len(arms) > 0 || hasUnk || ft == "unknown" {
								hasUnknown = true
							}
						} else {
							hasUnknown = true
						}
					}
				} else {
					foundImpl := false
					addedSelfObj := addObjLitTargetsFor(td.ID)
					if addedSelfObj {
						foundImpl = true
					}
					if td.Kind == "struct_lit" {
						fids, armUnk := c.findCallMethodsOnType(td, e.Name, e.Target, len(e.Args))
						if armUnk {
							hasUnknown = true
						}
						for _, fid := range fids {
							if addedSelfObj && !c.borrowObjLitCallableUnknown[td.ID+"#"+e.Name] && strings.HasSuffix(fid, "$bridge") {
								continue
							}
							targetSet[fid] = true
							foundImpl = true
						}
					}
					for _, implTD := range c.host.Types() {
						if (!isConcreteClassLikeType(implTD) && implTD.Kind != "struct_lit") || implTD.ID == td.ID || strings.HasPrefix(implTD.ID, "ro:") {
							continue
						}
						if slices.Contains(implTD.Implements, td.ID) || slices.Contains(td.ImplementingID, implTD.ID) || c.host.TypeStructurallyHasShape(implTD, td) {
							fids, implUnk := c.findCallMethodsOnType(implTD, e.Name, e.Target, len(e.Args))
							if implUnk {
								hasUnknown = true
							}
							addedObj := addObjLitTargetsFor(implTD.ID)
							if len(fids) > 0 || addedObj {
								for _, fid := range fids {
									if implTD.Kind == "struct_lit" && addedObj && !c.borrowObjLitCallableUnknown[implTD.ID+"#"+e.Name] && strings.HasSuffix(fid, "$bridge") {
										continue
									}
									targetSet[fid] = true
								}
								foundImpl = true
							} else if fi := schema.FindFieldIndex(implTD, e.Name); fi >= 0 {
								ft := types.RemoveNullishUnion(implTD.Fields[fi].Type)
								arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
								if len(arms) > 0 || hasUnk || ft == "unknown" {
									hasUnknown = true
								} else {
									foundImpl = true
								}
							}
						}
					}
					if !foundImpl {
						hasUnknown = true
					}
				}
			}
		}
		out := make([]string, 0, len(targetSet))
		for id := range targetSet {
			out = append(out, id)
		}
		sort.Strings(out)
		return out, hasUnknown
	}
	return nil, true
}

func (c *Checker) collectFnValueTargets(hf *schema.Function, lex *hirLexicalMap) (map[string]*fnTargetSet, func(e *schema.Expr) ([]string, bool), func(e *schema.Expr) bool) {
	fnVars := map[string]*fnTargetSet{}
	for _, p := range hf.Params {
		arms, _, _, hasUnk := c.host.ExtractCallableArms(p.Type)
		if len(arms) > 0 || hasUnk || p.Type == "unknown" {
			fnVars[p.Name] = &fnTargetSet{fns: map[string]bool{}, hasUnknown: true, nonParamUnknown: false}
		}
	}
	for _, capVar := range hf.Captures {
		arms, _, _, hasUnk := c.host.ExtractCallableArms(capVar.Type)
		if len(arms) > 0 || hasUnk || capVar.Type == "unknown" {
			fnVars[capVar.Name] = &fnTargetSet{fns: map[string]bool{}, hasUnknown: true, nonParamUnknown: true}
		}
	}

	var exprTargetsFull func(e *schema.Expr) ([]string, bool, bool)
	exprTargetsFull = func(e *schema.Expr) ([]string, bool, bool) {
		if e == nil {
			return nil, true, true
		}
		switch e.Kind {
		case "closure":
			if e.Target != "" && c.fnByID[e.Target] != nil {
				return []string{e.Target}, false, false
			}
			return nil, true, true
		case "fn_ref":
			if e.Target != "" && c.fnByID[e.Target] != nil {
				return []string{e.Target}, false, false
			}
			return nil, true, true
		case "cast", "non_null":
			return exprTargetsFull(e.Left)
		case "assign":
			return exprTargetsFull(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprTargetsFull(e.Args[len(e.Args)-1])
			}
			return nil, true, true
		case "local", "env_var":
			if ts := fnVars[lex.varKeyOfExpr(e)]; ts != nil {
				out := make([]string, 0, len(ts.fns))
				for id := range ts.fns {
					out = append(out, id)
				}
				sort.Strings(out)
				return out, ts.hasUnknown, ts.nonParamUnknown
			}
			return nil, true, true
		case "ternary":
			t1, u1, np1 := exprTargetsFull(e.Then)
			t2, u2, np2 := exprTargetsFull(e.Else)
			m := map[string]bool{}
			for _, id := range t1 {
				m[id] = true
			}
			for _, id := range t2 {
				m[id] = true
			}
			out := make([]string, 0, len(m))
			for id := range m {
				out = append(out, id)
			}
			sort.Strings(out)
			return out, u1 || u2, np1 || np2
		case "nullish":
			t1, u1, np1 := exprTargetsFull(e.Left)
			t2, u2, np2 := exprTargetsFull(e.Right)
			m := map[string]bool{}
			for _, id := range t1 {
				m[id] = true
			}
			for _, id := range t2 {
				m[id] = true
			}
			out := make([]string, 0, len(m))
			for id := range m {
				out = append(out, id)
			}
			sort.Strings(out)
			return out, u1 || u2, np1 || np2
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				t1, u1, np1 := exprTargetsFull(e.Left)
				t2, u2, np2 := exprTargetsFull(e.Right)
				m := map[string]bool{}
				for _, id := range t1 {
					m[id] = true
				}
				for _, id := range t2 {
					m[id] = true
				}
				out := make([]string, 0, len(m))
				for id := range m {
					out = append(out, id)
				}
				sort.Strings(out)
				return out, u1 || u2, np1 || np2
			}
			return nil, true, true
		default:
			return nil, true, true
		}
	}

	mergeInto := func(name string, fns []string, unk bool, nonParamUnk bool) bool {
		changed := false
		cur := fnVars[name]
		if cur == nil {
			cur = &fnTargetSet{fns: map[string]bool{}}
			fnVars[name] = cur
			changed = true
		}
		for _, id := range fns {
			if !cur.fns[id] {
				cur.fns[id] = true
				changed = true
			}
		}
		if unk && !cur.hasUnknown {
			cur.hasUnknown = true
			changed = true
		}
		if nonParamUnk && !cur.nonParamUnknown {
			cur.nonParamUnknown = true
			changed = true
		}
		return changed
	}

	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Expr != nil {
				if _, _, isFn := types.ParseFnSigType(types.RemoveNullishUnion(st.Type)); isFn || exprIsFnValue(st.Expr) {
					fns, unk, npu := exprTargetsFull(st.Expr)
					if mergeInto(lex.varKeyOfStmt(st), fns, unk, npu) {
						changed = true
					}
				}
			}
		}, func(e *schema.Expr) {
			if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
				if _, _, isFn := types.ParseFnSigType(types.RemoveNullishUnion(e.Left.Type)); isFn || exprIsFnValue(e.Right) {
					fns, unk, npu := exprTargetsFull(e.Right)
					if mergeInto(lex.varKeyOfExpr(e.Left), fns, unk, npu) {
						changed = true
					}
				}
			}
		})
		if !changed {
			break
		}
	}
	exprTargets := func(e *schema.Expr) ([]string, bool) {
		t, u, _ := exprTargetsFull(e)
		return t, u
	}
	hasNonParamUnknown := func(e *schema.Expr) bool {
		_, _, npu := exprTargetsFull(e)
		return npu
	}
	return fnVars, exprTargets, hasNonParamUnknown
}

// resolveEnvVarOwnerFrame resolves the owning function ID of an outer `env_var` (with EnvDepth > 0)
// by walking enclosing closures while skipping empty-env intermediate frames (matching `captureBinding`),
// and returns all strictly-inner frame IDs whose lifetimes are shorter than the owning frame.
func (c *Checker) ResolveEnvVarOwnerFrame(fnID string, envDepth int, closureParent map[string]string) (ownerID string, innerFnIDs []string) {
	if envDepth <= 0 {
		return fnID, nil
	}
	curID := fnID
	seen := map[string]bool{curID: true}
	innerFnIDs = append(innerFnIDs, curID)
	hopsRemaining := envDepth
	for hopsRemaining > 0 && curID != "" {
		parentID := ""
		if curFn := c.fnByID[curID]; curFn != nil && curFn.ParentFnID != "" {
			parentID = curFn.ParentFnID
		} else if closureParent != nil {
			parentID = closureParent[curID]
		}
		if parentID == "" || seen[parentID] {
			break
		}
		seen[parentID] = true
		pFn := c.fnByID[parentID]
		hasEnv := pFn == nil || pFn.NeedsEnv || len(pFn.OwnEnvSlots) > 0
		if hasEnv {
			hopsRemaining--
			if hopsRemaining == 0 {
				return parentID, innerFnIDs
			}
		}
		innerFnIDs = append(innerFnIDs, parentID)
		curID = parentID
	}
	return fnID, innerFnIDs
}
