// SPDX-License-Identifier: Apache-2.0
// Program finalization, ABI/schema hashing, and readonly mutation analysis query methods.
package hir

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) finalizeProgram(rootPath string) *schema.Program {
	// 1. Populate implementing concrete classes on every interface (enables full N-class polymorphic dispatch!)
	for _, td := range c.types {
		c.ensureTypePopulated(td)
	}
	c.checkValuePlaneLayoutCycles()
	c.populateInterfaceImplementors()

	// 1a. Collect closure/fn_ref targets assigned into function-typed class, supertype, object-literal fields,
	//     and mutable globals, and synthesize real vtable bridge methods whenever an implementing class or
	//     struct_lit satisfies an interface method via a closure field (`m = (x) => ...`, `{ m: (x) => ... }`)
	//     or a closure-returning getter (`get m(): (x) => ...`)!
	fieldIdx := c.buildFieldClosureIndex()
	collectSubtree := fieldIdx.collectSubtree
	globalClosureTargets := fieldIdx.globalClosureTargets
	collectClosureTargetsForTypeField := fieldIdx.collectForBridge
	collectGetterReturnClosures := func(getterFn *schema.Function) []string {
		if getterFn == nil {
			return nil
		}
		seen := map[string]bool{}
		var out []string
		add := func(id string) {
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		localBindings := map[string][]*schema.Expr{}
		schema.WalkStmts(getterFn.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Name != "" && st.Expr != nil {
				localBindings[st.Name] = append(localBindings[st.Name], st.Expr)
			}
			if st.Kind == "expr" && st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Left != nil && st.Expr.Left.Kind == "local" && st.Expr.Right != nil {
				localBindings[st.Expr.Left.Name] = append(localBindings[st.Expr.Left.Name], st.Expr.Right)
			}
		}, nil)
		visitedLocals := map[string]bool{}
		var walkRetExpr func(e *schema.Expr, depth int)
		walkRetExpr = func(e *schema.Expr, depth int) {
			if e == nil || depth > 12 {
				return
			}
			switch e.Kind {
			case "closure", "fn_ref":
				if e.Target != "" {
					add(e.Target)
				}
			case "global":
				if e.Target != "" {
					for tgt := range globalClosureTargets[e.Target] {
						add(tgt)
					}
				}
			case "prop_get", "opt_prop":
				if e.OwnerType != "" && e.Name != "" {
					for _, arm := range types.SplitUnionTopLevel(e.OwnerType) {
						if td := c.typeByID[arm]; td != nil {
							if td.Kind == "interface" || td.Kind == "struct_lit" {
								for _, implID := range td.ImplementingID {
									if implTD := c.typeByID[implID]; implTD != nil {
										targets, _ := collectClosureTargetsForTypeField(implTD, e.Name)
										for _, tgt := range targets {
											add(tgt)
										}
									}
								}
							}
							targets, _ := collectClosureTargetsForTypeField(td, e.Name)
							for _, tgt := range targets {
								add(tgt)
							}
						}
					}
				}
			case "local":
				if e.Name != "" && !visitedLocals[e.Name] {
					visitedLocals[e.Name] = true
					for _, bound := range localBindings[e.Name] {
						walkRetExpr(bound, depth+1)
					}
				}
			case "seq":
				if len(e.Args) > 0 {
					walkRetExpr(e.Args[len(e.Args)-1], depth+1)
				}
			}
			walkRetExpr(e.Cond, depth+1)
			walkRetExpr(e.Then, depth+1)
			walkRetExpr(e.Else, depth+1)
			walkRetExpr(e.Left, depth+1)
			walkRetExpr(e.Right, depth+1)
		}
		schema.WalkStmts(getterFn.Body, func(st *schema.Stmt) {
			if st.Kind == "return" {
				walkRetExpr(st.Expr, 0)
			}
		}, nil)
		sort.Strings(out)
		return out
	}
	for _, td := range c.types {
		if td.Kind != "interface" && td.Kind != "struct_lit" {
			continue
		}
		for _, m := range td.Methods {
			if m.Kind != "method" {
				continue
			}
			for _, implID := range td.ImplementingID {
				implTD := c.typeByID[implID]
				if implTD == nil || c.findMethod(implTD, m.Name, "method") != nil {
					continue
				}
				found, fType, fIdx, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(implTD, m.Name)
				if !found || hasNonCallable || hasUnknown || len(arms) == 0 {
					continue
				}
				pTypes, rType := arms[0].Params, arms[0].Ret
				if len(arms) > 1 {
					if mp, mr := c.resolveMethodSlotSig(m); len(mp) > 0 || (mr != "" && mr != "unknown") {
						pTypes, rType = mp, mr
					}
				}
				isOptBridge := m.Optional && hasNullish
				bridgeRet := rType
				if isOptBridge && rType != "void" && rType != "" {
					bridgeRet = types.AddUndefinedUnion(rType)
				}
				bridgeID := fmt.Sprintf("method:%s:%s#%s$bridge", implTD.ModulePath, implTD.Name, m.Name)
				if existing := c.fnByID[bridgeID]; existing == nil {
					params := make([]schema.Param, 0, 1+len(pTypes))
					params = append(params, schema.Param{Name: "this", Type: implTD.ID, Span: implTD.Span})
					callArgs := make([]*schema.Expr, 0, len(pTypes))
					for pi, pt := range pTypes {
						pname := fmt.Sprintf("p%d", pi)
						params = append(params, schema.Param{Name: pname, Type: pt, Span: implTD.Span})
						callArgs = append(callArgs, &schema.Expr{Kind: "local", Type: pt, Name: pname, Span: implTD.Span})
					}
					var calleeExpr *schema.Expr
					var directCalls []string
					var isDynamic bool
					if fIdx >= 0 {
						calleeExpr = &schema.Expr{
							Kind: "prop_get", Type: fType, Name: m.Name, OwnerType: implTD.ID, FieldIndex: fIdx,
							Receiver: &schema.Expr{Kind: "this", Type: implTD.ID, Span: implTD.Span}, Span: implTD.Span,
						}
						directCalls, isDynamic = collectClosureTargetsForTypeField(implTD, m.Name)
						if len(arms) > 1 {
							isDynamic = true
						}
					} else {
						calleeExpr = &schema.Expr{
							Kind: "method_call", Type: fType, Name: m.Name, Target: getterSlot.FunctionID,
							OwnerType: implTD.ID, VtableSlot: getterSlot.VtableSlot,
							Receiver: &schema.Expr{Kind: "this", Type: implTD.ID, Span: implTD.Span}, Span: implTD.Span,
						}
						isDynamic = true
						seenDC := map[string]bool{}
						if getterSlot.FunctionID != "" {
							seenDC[getterSlot.FunctionID] = true
							directCalls = append(directCalls, getterSlot.FunctionID)
							for _, tgt := range collectGetterReturnClosures(c.fnByID[getterSlot.FunctionID]) {
								if !seenDC[tgt] {
									seenDC[tgt] = true
									directCalls = append(directCalls, tgt)
								}
							}
						}
						sort.Strings(directCalls)
					}
					callKind := "call_indirect"
					if isOptBridge {
						callKind = "opt_call"
					}
					callExpr := &schema.Expr{
						Kind: callKind, Type: bridgeRet, Receiver: calleeExpr, Args: callArgs, Optional: isOptBridge, Span: implTD.Span,
					}
					var body []schema.Stmt
					if bridgeRet == "void" || bridgeRet == "" {
						body = []schema.Stmt{{Kind: "expr", Expr: callExpr, Span: implTD.Span}}
					} else {
						body = []schema.Stmt{{Kind: "return", Expr: callExpr, Span: implTD.Span}}
					}
					effects := []string{"managed_ref"}
					if isDynamic || len(directCalls) != 1 {
						effects = append(effects, "indirect_call")
					}
					sort.Strings(effects)
					sigP := make([]string, len(params))
					for si, sp := range params {
						sigP[si] = sp.Type
					}
					sigKey := fmt.Sprintf("%s(%s)->%s", implTD.Name+"#"+m.Name, strings.Join(sigP, ","), bridgeRet)
					bridgeFn := &schema.Function{
						ID:                bridgeID,
						Name:              implTD.Name + "#" + m.Name,
						Kind:              "method",
						ModulePath:        implTD.ModulePath,
						OwnerClass:        implTD.ID,
						Params:            params,
						ReturnType:        bridgeRet,
						SignatureKey:      sigKey,
						SignatureHash:     sha256Prefixed("tsfg.sig.v1\x00", sigKey),
						CaptureLayoutHash: sha256Prefixed("tsfg.capture.v1\x00top-level:0"),
						Body:              body,
						DirectCalls:       directCalls,
						Effects:           effects,
						Span:              implTD.Span,
					}
					c.fnByID[bridgeID] = bridgeFn
					c.functions = append(c.functions, bridgeFn)
				}
				implTD.Methods = append(implTD.Methods, schema.MethodSlot{
					Name:       m.Name,
					FunctionID: bridgeID,
					Kind:       "method",
					VtableSlot: nextVtableSlotFor(implTD),
					Optional:   isOptBridge,
					ParamTypes: pTypes,
					ReturnType: rType,
				})
			}
		}
	}
	c.checkReadonlyMethodMutations(fieldIdx)
	c.checkSpanBorrowSafety()

	// 1b. Expand polymorphic interface & virtual subclass dispatch edges into DirectCalls for sound ADR-0018 effect propagation!
	for _, hf := range c.functions {
		callSet := map[string]bool{}
		for _, dc := range hf.DirectCalls {
			callSet[dc] = true
		}
		var walkExpr func(e *schema.Expr)
		walkExpr = func(e *schema.Expr) {
			if e == nil {
				return
			}
			if (e.Kind == "call_indirect" || e.Kind == "opt_call") && e.Receiver != nil {
				if e.Receiver.Kind == "global" {
					for tgt := range globalClosureTargets[e.Receiver.Target] {
						callSet[tgt] = true
					}
				} else if e.Receiver.Kind == "method_call" && e.Receiver.Target != "" {
					for _, tgt := range collectGetterReturnClosures(c.fnByID[e.Receiver.Target]) {
						callSet[tgt] = true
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
									targets, _ := collectClosureTargetsForTypeField(implTD, e.Receiver.Name)
									for _, tgt := range targets {
										callSet[tgt] = true
									}
								}
							}
						}
						targets, _ := collectClosureTargetsForTypeField(td, e.Receiver.Name)
						for _, tgt := range targets {
							callSet[tgt] = true
						}
					}
				}
			}
			expandOwnerAccess := func(ownerType, memberName string, mkinds []string) {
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
										callSet[ms.FunctionID] = true
									}
								}
							}
						}
					} else if td.Kind == "class" {
						for _, mkind := range mkinds {
							if ms := c.findMethod(td, memberName, mkind); ms != nil && ms.FunctionID != "" {
								callSet[ms.FunctionID] = true
							}
						}
						var subs []*schema.TypeDecl
						collectSubtree(td.ID, &subs)
						for _, sub := range subs {
							for _, mkind := range mkinds {
								if ms := c.findMethod(sub, memberName, mkind); ms != nil && ms.FunctionID != "" {
									callSet[ms.FunctionID] = true
								}
							}
						}
					}
				}
			}
			if (e.Kind == "method_call" || e.Kind == "prop_get" || e.Kind == "opt_prop" || e.Kind == "prop_set") && e.OwnerType != "" && e.Name != "" {
				mkinds := []string{"method", "getter", "setter"}
				if e.Kind == "prop_get" || e.Kind == "opt_prop" {
					mkinds = []string{"getter"}
				} else if e.Kind == "prop_set" {
					if e.Op != "" && e.Op != "=" {
						mkinds = []string{"getter", "setter"}
					} else {
						mkinds = []string{"setter"}
					}
				}
				expandOwnerAccess(e.OwnerType, e.Name, mkinds)
			}
			if e.Kind == "unary" && (e.Op == "++" || e.Op == "--") && e.Left != nil && e.Left.Kind == "prop_get" {
				expandOwnerAccess(e.Left.OwnerType, e.Left.Name, []string{"getter", "setter"})
			}
		}
		schema.WalkStmts(hf.Body, nil, walkExpr)
		if len(callSet) > len(hf.DirectCalls) {
			hf.DirectCalls = hf.DirectCalls[:0]
			for dc := range callSet {
				hf.DirectCalls = append(hf.DirectCalls, dc)
			}
			sort.Strings(hf.DirectCalls)
		}
	}

	// 2. Transitive fixed-point effect propagation across ALL functions, methods, AND closures (ADR-0018)!
	effSets := map[string]map[string]bool{}
	for id, hf := range c.fnByID {
		if strings.HasPrefix(id, "extern:") {
			effSets[id] = map[string]bool{"host_call": true}
		} else if hf != nil && len(hf.Effects) > 0 {
			s := map[string]bool{}
			for _, e := range hf.Effects {
				s[e] = true
			}
			effSets[id] = s
		}
	}
	for _, hf := range c.functions {
		s := map[string]bool{}
		for _, e := range hf.Effects {
			s[e] = true
		}
		effSets[hf.ID] = s
		for _, dc := range hf.DirectCalls {
			if strings.HasPrefix(dc, "extern:") {
				s["host_call"] = true
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for _, hf := range c.functions {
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
	for _, hf := range c.functions {
		var list []string
		for e := range effSets[hf.ID] {
			list = append(list, e)
		}
		sort.Strings(list)
		hf.Effects = list
		key := "pure"
		if len(list) > 0 {
			key = strings.Join(list, ",")
		}
		hf.EffectHash = sha256Prefixed("tsfg.effect.v1\x00", key)

		// 2b. Enforce transitive R10 `@system`, R11 `@gpu_kernel`, and R04 `@abi` effect & contract legality!
		if hf.Kind == "ecs_system" || hf.Kind == "gpu_kernel" {
			code := "r10-kernel-illegal-effect"
			rule := "r01-kernel"
			tag := "@system"
			if hf.Kind == "gpu_kernel" {
				code = "r11-gpu-illegal-effect"
				rule = "r01-gpu"
				tag = "@gpu_kernel"
				if hf.ReturnType != "" && hf.ReturnType != "void" {
					c.appendDiag(schema.Diagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@gpu_kernel '%s' must return void, got '%s'", hf.Name, hf.ReturnType),
						Span:     hf.Span,
					})
				}
				// Reject direct and transitive mutual recursion reachable from `@gpu_kernel` (SPIR-V/WGSL forbids recursion).
				visState := map[string]int{}
				hasCycle := false
				var checkGpuCycle func(id string)
				checkGpuCycle = func(id string) {
					if hasCycle {
						return
					}
					visState[id] = 1
					if fb := c.fnBuilds[id]; fb != nil {
						for callee := range fb.directCalls {
							if visState[callee] == 1 {
								hasCycle = true
								return
							}
							if visState[callee] == 0 && c.fnBuilds[callee] != nil {
								checkGpuCycle(callee)
							}
						}
					}
					visState[id] = 2
				}
				checkGpuCycle(hf.ID)
				if hasCycle {
					c.appendDiag(schema.Diagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@gpu_kernel '%s' forbids recursive calls (directly or via transitive callee)", hf.Name),
						Span:     hf.Span,
					})
				}
			} else if hf.ReturnType != "" && hf.ReturnType != "void" && !c.isValuePlaneType(hf.ReturnType) {
				c.appendDiag(schema.Diagnostic{
					Code:     code,
					RuleID:   rule,
					Phase:    "semantic",
					Severity: "error",
					Message:  fmt.Sprintf("@system '%s' cannot return managed type '%s'", hf.Name, hf.ReturnType),
					Span:     hf.Span,
				})
			}
			for _, eff := range hf.Effects {
				illegal := eff == "throw" || eff == "try_stmt" || eff == "alloc" || eff == "await" || eff == "indirect_call" || eff == "host_call" || eff == "managed_ref" || strings.HasPrefix(eff, "write:")
				if hf.Kind == "gpu_kernel" && strings.HasPrefix(eff, "read:") {
					illegal = true
				}
				if illegal {
					c.appendDiag(schema.Diagnostic{
						Code:     code,
						RuleID:   rule,
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("%s '%s' forbids effect '%s' (directly or via transitive callee)", tag, hf.Name, eff),
						Span:     hf.Span,
					})
				}
			}
		} else if fb := c.fnBuilds[hf.ID]; fb != nil && fb.effects["await"] {
			c.appendDiag(schema.Diagnostic{
				Code:     "r01-unsupported-async",
				RuleID:   "r01-statements",
				Phase:    "semantic",
				Severity: "error",
				Message:  fmt.Sprintf("async/await in '%s' is not supported in tsfg", hf.Name),
				Span:     hf.Span,
			})
		}
		if hf.IsAbi {
			if hf.ReturnType != "" && hf.ReturnType != "void" && !c.isAbiSafeType(hf.ReturnType) {
				c.appendDiag(schema.Diagnostic{
					Code:     "r04-abi-illegal-type",
					RuleID:   "r04-abi",
					Phase:    "types",
					Severity: "error",
					Message:  fmt.Sprintf("@abi function '%s' cannot return non-ABI-safe type '%s'", hf.Name, hf.ReturnType),
					Span:     hf.Span,
				})
			}
			for _, eff := range hf.Effects {
				if eff == "throw" || eff == "await" || eff == "indirect_call" {
					c.appendDiag(schema.Diagnostic{
						Code:     "r04-abi-illegal-effect",
						RuleID:   "r04-abi",
						Phase:    "semantic",
						Severity: "error",
						Message:  fmt.Sprintf("@abi function '%s' forbids effect '%s' (directly or via transitive callee)", hf.Name, eff),
						Span:     hf.Span,
					})
				}
			}
		}
	}

	// 3. Topological module initialization order (dependencies before importers)
	var initOrder []string
	visited := map[string]bool{}
	var visitMod func(p string)
	visitMod = func(p string) {
		if visited[p] {
			return
		}
		visited[p] = true
		if m := c.moduleByPth[p]; m != nil {
			for _, imp := range m.Imports {
				visitMod(imp)
			}
			initOrder = append(initOrder, m.InitFnID)
		}
	}
	for _, m := range c.modules {
		visitMod(m.Path)
	}

	// 3b. Strip compile-time-only `const C = Class` aliases from runtime globals and re-index SlotIndex.
	filteredGlobals := make([]*schema.Global, 0, len(c.globals))
	strippedGlobalIDs := map[string]bool{}
	oldToNewSlot := make(map[int]int, len(c.globals))
	for _, g := range c.globals {
		oldSlot := g.SlotIndex
		if decl := c.globalDeclByID[g.ID]; decl != nil && decl.Kind == ast.KindVariableDeclaration &&
			decl.Parent != nil && decl.Parent.Kind == ast.KindVariableDeclarationList &&
			decl.Parent.Flags&ast.NodeFlagsConst != 0 &&
			c.resolveStaticClassAliasSym(decl.AsVariableDeclaration().Initializer, 0) != nil {
			strippedGlobalIDs[g.ID] = true
			continue
		}
		g.SlotIndex = len(filteredGlobals)
		oldToNewSlot[oldSlot] = g.SlotIndex
		filteredGlobals = append(filteredGlobals, g)
	}
	c.globals = filteredGlobals
	if len(strippedGlobalIDs) > 0 {
		for _, m := range c.modules {
			for expName, expID := range m.Exports {
				if strippedGlobalIDs[expID] {
					delete(m.Exports, expName)
				}
			}
		}
		for _, td := range c.types {
			for i := range td.StaticFields {
				if newIdx, ok := oldToNewSlot[td.StaticFields[i].Index]; ok {
					td.StaticFields[i].Index = newIdx
				}
			}
		}
	}

	// 4. Static Schema Hash covering BOTH globals AND class/value/component field layouts!
	var schemaParts []string
	for _, g := range c.globals {
		kind := "const"
		if g.Mutable {
			kind = "let"
		}
		schemaParts = append(schemaParts, fmt.Sprintf("g:%s:%s:%s:%s", g.ModulePath, kind, g.Name, g.Type))
	}
	for _, td := range c.types {
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" {
			schemaParts = append(schemaParts, fmt.Sprintf("t:%s:%s", td.ID, td.LayoutHash))
		}
	}
	sort.Strings(schemaParts)
	staticSchemaKey := strings.Join(schemaParts, ";")
	staticSchemaHash := sha256Prefixed("tsfg.static-schema.v2\x00", staticSchemaKey)

	// 5. ABI Hash covering target + exported/ABI function signatures & ABI type layouts
	var abiParts []string
	abiParts = append(abiParts, "target:"+c.target)
	for _, td := range c.types {
		if td.IsAbi || td.Kind == "value" || td.Kind == "component" {
			abiParts = append(abiParts, "type:"+td.Name+":"+td.LayoutHash)
		}
	}
	for _, hf := range c.functions {
		if hf.Exported || hf.IsAbi {
			abiParts = append(abiParts, "fn:"+hf.SignatureKey)
		}
	}
	sort.Strings(abiParts)
	abiHash := sha256Prefixed("tsfg.abi.v1\x00", strings.Join(abiParts, ";"))

	rootExports := map[string]string{}
	rootMod := c.moduleByPth[rootPath]
	if rootMod == nil && prelude.IsWindowsDrivePath(rootPath) {
		for k, m := range c.moduleByPth {
			if strings.EqualFold(k, rootPath) {
				rootMod = m
				break
			}
		}
	}
	if rootMod != nil {
		for k, v := range rootMod.Exports {
			rootExports[k] = v
		}
	}

	modulesOut := make([]schema.Module, len(c.modules))
	for i, m := range c.modules {
		modulesOut[i] = *m
	}
	typesOut := make([]schema.TypeDecl, len(c.types))
	for i, td := range c.types {
		typesOut[i] = *td
	}
	globalsOut := make([]schema.Global, len(c.globals))
	for i, g := range c.globals {
		globalsOut[i] = *g
	}
	funcsOut := make([]schema.Function, len(c.functions))
	for i, f := range c.functions {
		funcsOut[i] = *f
	}

	return &schema.Program{
		SchemaVersion:    "tsfg.hir.v1",
		Target:           c.target,
		RootFile:         rootPath,
		Modules:          modulesOut,
		InitOrder:        initOrder,
		Types:            typesOut,
		Globals:          globalsOut,
		Functions:        funcsOut,
		Exports:          rootExports,
		StaticSchemaKey:  staticSchemaKey,
		StaticSchemaHash: staticSchemaHash,
		AbiHash:          abiHash,
	}
}

func (c *hirCompiler) structurallyImplements(cand, iface *schema.TypeDecl) bool {
	if len(iface.Fields) == 0 && len(iface.Methods) == 0 {
		return false
	}
	if !c.typeStructurallyHasShape(cand, iface) {
		return false
	}
	for _, f := range iface.Fields {
		if f.Optional || f.Readonly {
			continue
		}
		fIdx := schema.FindFieldIndex(cand, f.Name)
		if fIdx >= 0 {
			if cand.Fields[fIdx].Readonly {
				return false
			}
		} else if c.findMethod(cand, f.Name, "setter") == nil {
			return false
		}
	}
	return true
}

type tsfgReadonlyMutAnalysis struct {
	c                    *hirCompiler
	mutatesThis          map[string]bool
	returnEscapesMutable map[string]bool
	thisMethodCallsSet   map[string]map[string]bool
	thisVirtualCallsSet  map[string]map[string]bool
	subclasses           map[string][]*schema.TypeDecl
	collectFieldClosures func(ownerTD *schema.TypeDecl, fieldName string) ([]string, bool)
	fieldIdx             *tsfgFieldClosureIndex
	isDeepReadonly       func(ty string) bool
}

func (a *tsfgReadonlyMutAnalysis) containerFieldClosureMutatesOnBase(baseTD *schema.TypeDecl, propName string) bool {
	return a.containerFieldClosureMutatesOnBaseView(baseTD, propName, false)
}

func (a *tsfgReadonlyMutAnalysis) containerFieldClosureMutatesOnBaseView(baseTD *schema.TypeDecl, propName string, deepView bool) bool {
	if baseTD == nil || a.fieldIdx == nil {
		return false
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	for _, dtd := range dynTypes {
		targets, isDyn := a.fieldIdx.collectContainerClosuresForReadonly(dtd, propName)
		if isDyn {
			return true
		}
		seeds = append(seeds, targets...)
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

func (a *tsfgReadonlyMutAnalysis) possibleDynTypes(rootTD *schema.TypeDecl) []*schema.TypeDecl {
	var out []*schema.TypeDecl
	visited := map[string]bool{}
	var walk func(td *schema.TypeDecl)
	walk = func(td *schema.TypeDecl) {
		if td == nil || visited[td.ID] {
			return
		}
		visited[td.ID] = true
		out = append(out, td)
		for _, sub := range a.subclasses[td.ID] {
			walk(sub)
		}
		if td.Kind == "interface" || td.Kind == "struct_lit" {
			for _, implID := range td.ImplementingID {
				walk(a.c.typeByID[implID])
			}
		}
	}
	walk(rootTD)
	return out
}

func (a *tsfgReadonlyMutAnalysis) fnSetMutatesForDynTypes(seeds []string, dynTypes []*schema.TypeDecl, deepView bool) bool {
	visited := map[string]bool{}
	queue := make([]string, 0, len(seeds))
	push := func(id string) {
		if id != "" && !visited[id] {
			visited[id] = true
			queue = append(queue, id)
		}
	}
	for _, s := range seeds {
		push(s)
	}
	for len(queue) > 0 {
		fnID := queue[0]
		queue = queue[1:]
		if a.mutatesThis[fnID] || (!deepView && a.returnEscapesMutable[fnID]) {
			return true
		}
		for cid := range a.thisMethodCallsSet[fnID] {
			push(cid)
		}
		for virtName := range a.thisVirtualCallsSet[fnID] {
			for _, dtd := range dynTypes {
				if ms := a.c.findMethod(dtd, virtName, "method"); ms != nil {
					push(ms.FunctionID)
				}
				if gs := a.c.findMethod(dtd, virtName, "getter"); gs != nil {
					push(gs.FunctionID)
				}
			}
		}
	}
	return false
}

func (a *tsfgReadonlyMutAnalysis) methodMutatesOnBase(baseTD *schema.TypeDecl, methodName, targetID string) bool {
	return a.methodMutatesOnBaseView(baseTD, methodName, targetID, false)
}

func (a *tsfgReadonlyMutAnalysis) methodMutatesOnBaseView(baseTD *schema.TypeDecl, methodName, targetID string, deepView bool) bool {
	if targetID != "" {
		if tf := a.c.fnByID[targetID]; tf != nil && tf.Kind == "setter" {
			return true
		}
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	if targetID != "" {
		seeds = append(seeds, targetID)
	}
	hasUnimplemented := false
	for _, dtd := range dynTypes {
		if ms := a.c.findMethod(dtd, methodName, "method"); ms != nil {
			if ms.FunctionID != "" {
				seeds = append(seeds, ms.FunctionID)
			} else {
				hasUnimplemented = true
			}
		}
		if gs := a.c.findMethod(dtd, methodName, "getter"); gs != nil {
			if gs.FunctionID != "" {
				seeds = append(seeds, gs.FunctionID)
			} else {
				hasUnimplemented = true
			}
		}
	}
	if len(seeds) == 0 && hasUnimplemented {
		return true
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

func (a *tsfgReadonlyMutAnalysis) fieldClosureMutatesOnBase(baseTD *schema.TypeDecl, propName string) bool {
	return a.fieldClosureMutatesOnBaseView(baseTD, propName, false)
}

func (a *tsfgReadonlyMutAnalysis) fieldClosureMutatesOnBaseView(baseTD *schema.TypeDecl, propName string, deepView bool) bool {
	if baseTD == nil || a.collectFieldClosures == nil {
		return false
	}
	dynTypes := a.possibleDynTypes(baseTD)
	var seeds []string
	for _, dtd := range dynTypes {
		targets, isDyn := a.collectFieldClosures(dtd, propName)
		if isDyn {
			return true
		}
		seeds = append(seeds, targets...)
	}
	return a.fnSetMutatesForDynTypes(seeds, dynTypes, deepView)
}

// buildReadonlyMutationAnalysis runs the shared field-closure index + readonly mutation fixed-point
// analysis for LSP completion filtering without running full finalizeProgram hashing.
func (c *hirCompiler) buildReadonlyMutationAnalysis() *tsfgReadonlyMutAnalysis {
	c.populateInterfaceImplementors()
	fieldIdx := c.buildFieldClosureIndex()
	return c.analyzeReadonlyMutations(fieldIdx)
}
