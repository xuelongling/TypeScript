// SPDX-License-Identifier: Apache-2.0
// Class/interface header layout, vtable slot assignment, and inheritance cycle validation.
package hir

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func nextVtableSlotFor(td *schema.TypeDecl) int {
	if td == nil {
		return 0
	}
	maxSlot := -1
	for _, m := range td.Methods {
		if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
			continue
		}
		if m.VtableSlot > maxSlot {
			maxSlot = m.VtableSlot
		}
	}
	return maxSlot + 1
}

func (c *hirCompiler) ensureVirtualGenericMethodSlot(ownerTD *schema.TypeDecl, specMName, fnID string, hf *schema.Function, pTypesOverride []string, retOverride string, forcedSlot int, isOptional bool) int {
	if ownerTD == nil {
		return -1
	}
	pTypes := pTypesOverride
	retT := retOverride
	if hf != nil {
		if len(pTypes) == 0 {
			for i := 1; i < len(hf.Params); i++ {
				pTypes = append(pTypes, hf.Params[i].Type)
			}
		}
		if hf.ReturnType != "" {
			retT = hf.ReturnType
		}
	}
	if retT == "" {
		retT = "void"
	}
	for i := range ownerTD.Methods {
		if ownerTD.Methods[i].Kind == "generic_method_spec" && ownerTD.Methods[i].Name == specMName {
			if fnID != "" {
				ownerTD.Methods[i].FunctionID = fnID
			}
			if forcedSlot >= 0 {
				ownerTD.Methods[i].VtableSlot = forcedSlot
			}
			if len(pTypes) > 0 {
				ownerTD.Methods[i].ParamTypes = pTypes
			}
			if retT != "" {
				ownerTD.Methods[i].ReturnType = retT
			}
			ownerTD.Methods[i].Optional = isOptional
			return ownerTD.Methods[i].VtableSlot
		}
	}
	slot := forcedSlot
	if slot < 0 {
		// First check if any ancestor already allocated a vtable slot for `specMName` so overrides always match!
		for cur := ownerTD; cur != nil && cur.BaseClass != ""; {
			baseTD := c.typeByID[cur.BaseClass]
			if baseTD == nil {
				break
			}
			if existing := c.findMethod(baseTD, specMName, "generic_method_spec"); existing != nil {
				slot = existing.VtableSlot
				break
			}
			cur = baseTD
		}
	}
	if slot < 0 {
		// Allocate strictly above the max vtable slot across the ENTIRE hierarchy (ownerTD + all descendants & ancestors)
		// so a lazily monomorphized generic method NEVER collides with subclass non-generic methods!
		maxSlot := -1
		considerTD := func(td *schema.TypeDecl) {
			if td == nil {
				return
			}
			for _, m := range td.Methods {
				if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
					continue
				}
				if m.VtableSlot > maxSlot {
					maxSlot = m.VtableSlot
				}
			}
		}
		considerTD(ownerTD)
		for _, td := range c.types {
			if td == nil || td.ID == ownerTD.ID || td.Kind != "class" {
				continue
			}
			if c.isSubclassOf(td, ownerTD) || c.isSubclassOf(ownerTD, td) ||
				(ownerTD.Kind == "interface" && (slices.Contains(td.Implements, ownerTD.ID) || c.structurallyImplements(td, ownerTD))) {
				considerTD(td)
			}
		}
		slot = maxSlot + 1
	}
	ownerTD.Methods = append(ownerTD.Methods, schema.MethodSlot{
		Name:       specMName,
		Kind:       "generic_method_spec",
		FunctionID: fnID,
		VtableSlot: slot,
		Optional:   isOptional,
		ParamTypes: pTypes,
		ReturnType: retT,
	})
	return slot
}

func (c *hirCompiler) classHierarchyDepth(td *schema.TypeDecl) int {
	d := 0
	for cur := td; cur != nil && cur.BaseClass != "" && d < 32; d++ {
		cur = c.typeByID[cur.BaseClass]
	}
	return d
}

func (c *hirCompiler) syncVirtualGenericOverrides() bool {
	if c.inferringPreScan || len(c.monoVirtualGenericSpecs) == 0 {
		return false
	}
	progressed := false
	for si := 0; si < len(c.monoVirtualGenericSpecs); si++ {
		spec := &c.monoVirtualGenericSpecs[si]
		if spec.baseTD == nil {
			continue
		}
		// Refresh base return type once base body has been lowered
		if spec.baseFnID != "" {
			if bfn := c.fnByID[spec.baseFnID]; bfn != nil && bfn.ReturnType != "" {
				spec.returnType = bfn.ReturnType
			}
		}
		// Collect all derived classes in topological inheritance order (parent before child)
		// so inherited `generic_method_spec` slots propagate cleanly to leaf subclasses!
		var derived []*schema.TypeDecl
		for ti := 0; ti < len(c.types); ti++ {
			subTD := c.types[ti]
			if subTD == nil || subTD.ID == spec.baseTD.ID || subTD.Kind != "class" {
				continue
			}
			isDerived := c.isSubclassOf(subTD, spec.baseTD)
			if !isDerived && spec.baseTD.Kind == "interface" {
				isDerived = slices.Contains(subTD.Implements, spec.baseTD.ID) || c.structurallyImplements(subTD, spec.baseTD)
			}
			if isDerived {
				derived = append(derived, subTD)
			}
		}
		sort.SliceStable(derived, func(i, j int) bool {
			return c.classHierarchyDepth(derived[i]) < c.classHierarchyDepth(derived[j])
		})
		for _, subTD := range derived {
			var overrideDecl *ast.Node
			if clsDecl := c.classDeclByTypeID[subTD.ID]; clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration {
				if cd := clsDecl.AsClassDeclaration(); cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						if m.Kind != ast.KindMethodDeclaration || schema.HasStaticModifier(m) || m.Name() == nil {
							continue
						}
						md := m.AsMethodDeclaration()
						if md.TypeParameters == nil || len(md.TypeParameters.Nodes) != len(spec.strArgs) {
							continue
						}
						if mn, ok := schema.SafePropNameText(md.Name()); ok && mn == spec.methodName {
							overrideDecl = m
							break
						}
					}
				}
			}
			if overrideDecl != nil {
				md := overrideDecl.AsMethodDeclaration()
				subSym := c.resolveSymbol(c.check.GetSymbolAtLocation(md.Name()))
				prevLen := len(c.functions)
				subFnID := c.monomorphizeFunctionWithSlot(subSym, overrideDecl, subTD, spec.strArgs, spec.chSubst, spec.vtableSlot)
				subFn := c.fnByID[subFnID]
				if subFnID != "" || (overrideDecl.ModifierFlags()&ast.ModifierFlagsAbstract != 0 && md.Body == nil) {
					var subParams []string
					subRet := ""
					if subFn != nil {
						for i := 1; i < len(subFn.Params); i++ {
							subParams = append(subParams, subFn.Params[i].Type)
						}
						subRet = c.ensureFunctionReturnType(subFn)
					} else if existing := c.findMethod(subTD, spec.specMName, "generic_method_spec"); existing != nil {
						subParams = existing.ParamTypes
						subRet = existing.ReturnType
					}
					c.ensureVirtualGenericMethodSlot(subTD, spec.specMName, subFnID, subFn, subParams, subRet, spec.vtableSlot, overrideDecl.QuestionToken() != nil)
					if len(c.functions) != prevLen {
						progressed = true
					}
					chkKey := spec.baseTD.ID + "=>" + subTD.ID + "#" + spec.specMName
					if !c.monoVirtualOverrideChecked[chkKey] && (subFn == nil || c.fnBuilds[subFnID] != nil || subFn.ReturnType != "") {
						c.monoVirtualOverrideChecked[chkKey] = true
						// Validate override signature (including unannotated inferred return types!) against base spec.
						baseParams := spec.paramTypes
						baseRet := spec.returnType
						if spec.baseFnID != "" {
							if bfn := c.fnByID[spec.baseFnID]; bfn != nil {
								baseParams = nil
								for i := 1; i < len(bfn.Params); i++ {
									baseParams = append(baseParams, bfn.Params[i].Type)
								}
								baseRet = c.ensureFunctionReturnType(bfn)
							}
						}
						if subRet != "" || len(subParams) > 0 {
							subSF := ast.GetSourceFileOfNode(overrideDecl)
							c.checkMethodSlotSigCompat(baseParams, baseRet, subParams, subRet, spec.baseTD.Name+"."+spec.methodName, subTD.Name+"."+spec.methodName, subSF, overrideDecl, 0)
						}
					}
				}
			} else {
				// Non-overriding subclass inherits its parent's specialized vtable entry at `spec.vtableSlot`!
				var parentSlot *schema.MethodSlot
				if subTD.BaseClass != "" {
					if parentTD := c.typeByID[subTD.BaseClass]; parentTD != nil {
						parentSlot = c.findMethod(parentTD, spec.specMName, "generic_method_spec")
					}
				}
				if parentSlot == nil {
					parentSlot = c.findMethod(spec.baseTD, spec.specMName, "generic_method_spec")
				}
				if parentSlot != nil {
					prevCount := len(subTD.Methods)
					c.ensureVirtualGenericMethodSlot(subTD, spec.specMName, parentSlot.FunctionID, c.fnByID[parentSlot.FunctionID], parentSlot.ParamTypes, parentSlot.ReturnType, spec.vtableSlot, parentSlot.Optional)
					if len(subTD.Methods) != prevCount {
						progressed = true
					}
				}
			}
		}
	}
	return progressed
}

func (c *hirCompiler) checkAllClassHeritageCycles() {
	var walk func(sf *ast.SourceFile, stmts []*ast.Node)
	walk = func(sf *ast.SourceFile, stmts []*ast.Node) {
		for _, stmt := range stmts {
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if bodyStmts, _ := unwrapModuleBody(stmt.AsModuleDeclaration(), ""); bodyStmts != nil {
					walk(sf, bodyStmts)
				}
			case ast.KindClassDeclaration:
				c.checkClassHeritageCycle(sf, stmt)
			}
		}
	}
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			walk(sf, sf.Statements.Nodes)
		}
	}
}

func (c *hirCompiler) checkClassHeritageCycle(sf *ast.SourceFile, stmt *ast.Node) bool {
	if stmt == nil || stmt.Kind != ast.KindClassDeclaration {
		return false
	}
	if c.circularClassDecls[stmt] {
		return true
	}
	cd := stmt.AsClassDeclaration()
	var startSym *ast.Symbol
	clsName := "default"
	if cd.Name() != nil {
		clsName = cd.Name().Text()
		startSym = c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
	} else {
		startSym = c.resolveSymbol(stmt.Symbol())
	}
	if startSym == nil {
		return false
	}
	extendsSymOf := func(clsNode *ast.Node) *ast.Symbol {
		if clsNode == nil || clsNode.Kind != ast.KindClassDeclaration {
			return nil
		}
		hcl := clsNode.AsClassDeclaration().HeritageClauses
		if hcl == nil {
			return nil
		}
		for _, hcNode := range hcl.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Token != ast.KindExtendsKeyword || hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				if ewt.Expression == nil {
					continue
				}
				expr := ast.SkipParentheses(ewt.Expression)
				if expr == nil {
					continue
				}
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(expr)); s != nil {
					return s
				}
			}
		}
		return nil
	}
	seen := map[*ast.Symbol]bool{}
	for cur := extendsSymOf(stmt); cur != nil; {
		if cur == startSym {
			c.circularClassDecls[stmt] = true
			c.addError("r01-d-circular-heritage", "r01-types", "types",
				fmt.Sprintf("circular class inheritance detected on '%s'", clsName), sf, stmt)
			return true
		}
		if seen[cur] {
			break
		}
		seen[cur] = true
		nextDecl := c.classDecls[cur]
		if nextDecl == nil {
			break
		}
		cur = extendsSymOf(nextDecl)
	}
	return false
}

func (c *hirCompiler) populateClassOrInterfaceHeaders(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string, interfacesOnly bool) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateClassOrInterfaceHeaders(sf, bodyStmts, sub, interfacesOnly)
			}
		case ast.KindClassDeclaration:
			if interfacesOnly {
				continue
			}
			cd := stmt.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				continue
			}
			var td *schema.TypeDecl
			if cd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
				td = c.typeBySym[sym]
			} else {
				td = c.anonClassByNode[stmt]
			}
			if td == nil {
				continue
			}
			c.populateSingleClassHeader(sf, stmt, td, nil, nil)
		case ast.KindInterfaceDeclaration:
			if !interfacesOnly {
				continue
			}
			idDecl := stmt.AsInterfaceDeclaration()
			if idDecl.Name() == nil || (idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0) {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name()))
			td := c.typeBySym[sym]
			if td == nil {
				continue
			}
			c.populateSingleInterfaceHeader(sf, stmt, td, nil, nil)
		}
	}
}

func (c *hirCompiler) populateSingleInterfaceHeader(sf *ast.SourceFile, stmt *ast.Node, td *schema.TypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.populatedType[td.ID] {
		return
	}
	if c.populatingType[td.ID] {
		c.addError("r01-d-circular-heritage", "r01-types", "types",
			fmt.Sprintf("circular interface inheritance detected on '%s'", td.Name), sf, stmt)
		return
	}
	c.populatingType[td.ID] = true
	c.classDeclByTypeID[td.ID] = stmt
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = typeSubst
	defer func() {
		c.activeTypeSubst = prevTS
		delete(c.populatingType, td.ID)
		c.populatedType[td.ID] = true
		if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
			c.populateReadonlyView(roTD, td)
		}
		c.flushPendingMappedTypes(td.ID)
	}()

	idDecl := stmt.AsInterfaceDeclaration()
	decls := []*ast.Node{stmt}
	if idDecl.Name() != nil {
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name())); sym != nil && len(c.ifaceMergedDecls[sym]) > 0 {
			decls = c.ifaceMergedDecls[sym]
		}
	}
	// Resolve transitive `interface SubI extends BaseI` across all merged interface declarations!
	for _, declStmt := range decls {
		curDecl := declStmt.AsInterfaceDeclaration()
		curSF := ast.GetSourceFileOfNode(declStmt)
		if curSF == nil {
			curSF = sf
		}
		if curDecl.HeritageClauses == nil {
			continue
		}
		for _, hcNode := range curDecl.HeritageClauses.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Token != ast.KindExtendsKeyword || hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
				if sym == nil {
					continue
				}
				var baseTD *schema.TypeDecl
				if baseDecl, ok := c.ifaceDecls[sym]; ok {
					baseID := baseDecl.AsInterfaceDeclaration()
					if baseID.TypeParameters != nil && len(baseID.TypeParameters.Nodes) > 0 {
						var strArgs []string
						var chkArgs []*checker.Type
						if ewt.TypeArguments != nil {
							for _, ta := range ewt.TypeArguments.Nodes {
								strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
								chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
							}
						}
						strArgs, chkArgs = c.fillDefaultTypeArgs(baseID.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
						litSubst := c.buildLitSubstForArgs(baseID.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
						bID := c.monomorphizeInterface(sym, baseDecl, strArgs, chkArgs, litSubst)
						baseTD = c.typeByID[bID]
					} else if bt, ok := c.typeBySym[sym]; ok {
						c.populateSingleInterfaceHeader(ast.GetSourceFileOfNode(baseDecl), baseDecl, bt, nil, nil)
						baseTD = bt
					}
				}
				if baseTD != nil {
					for _, bf := range baseTD.Fields {
						if idx := schema.FindFieldIndex(td, bf.Name); idx >= 0 {
							if !td.Fields[idx].Readonly || !bf.Readonly {
								c.checkMutableSlotInvariant(td.Fields[idx].Type, bf.Type, curSF, tNode, 0)
							} else {
								c.checkScalarCompat(td.Fields[idx].Type, bf.Type, curSF, tNode)
							}
						} else {
							bf.Index = len(td.Fields)
							td.Fields = append(td.Fields, bf)
							c.inheritFieldLiterals(td.ID, baseTD.ID, bf.Name)
						}
					}
					for _, bm := range baseTD.Methods {
						if existing := c.findMethod(td, bm.Name, bm.Kind); existing != nil {
							if len(existing.ParamTypes) != len(bm.ParamTypes) {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("interface method '%s.%s' has mismatched parameter arity (%d vs %d)", td.Name, bm.Name, len(existing.ParamTypes), len(bm.ParamTypes)), curSF, tNode)
							}
							for i := 0; i < len(existing.ParamTypes) && i < len(bm.ParamTypes); i++ {
								c.checkScalarCompat(existing.ParamTypes[i], bm.ParamTypes[i], curSF, tNode)
							}
							if existing.ReturnType != "" && existing.ReturnType != "void" && bm.ReturnType != "" {
								c.checkScalarCompat(existing.ReturnType, bm.ReturnType, curSF, tNode)
							}
						} else {
							bm.VtableSlot = len(td.Methods)
							td.Methods = append(td.Methods, bm)
						}
					}
				}
			}
		}
	}

	seenMergedMethods := map[string]bool{}
	seenMergedCallSigs := 0
	seenMergedConstructSigs := 0
	for _, declStmt := range decls {
		curDecl := declStmt.AsInterfaceDeclaration()
		curSF := ast.GetSourceFileOfNode(declStmt)
		if curSF == nil {
			curSF = sf
		}
		if curDecl.Members == nil {
			continue
		}
		for _, member := range curDecl.Members.Nodes {
			switch member.Kind {
			case ast.KindPropertySignature:
				ps := member.AsPropertySignatureDeclaration()
				fname, ok := schema.SafePropNameText(ps.Name())
				if !ok {
					continue
				}
				ft := c.resolveTypeNode(ps.Type, typeSubst, 0)
				if ps.QuestionToken() != nil {
					ft = types.AddUndefinedUnion(ft)
				}
				if idx := schema.FindFieldIndex(td, fname); idx >= 0 {
					if !td.Fields[idx].Readonly {
						c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, curSF, member, 0)
						if schema.HasReadonlyModifier(member) {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("readonly property '%s.%s' cannot override mutable base property", td.Name, fname), curSF, member)
						}
					} else {
						c.checkScalarCompat(td.Fields[idx].Type, ft, curSF, member)
						td.Fields[idx].Type = ft
						td.Fields[idx].Readonly = schema.HasReadonlyModifier(member)
					}
				} else {
					td.Fields = append(td.Fields, schema.Field{
						Name:     fname,
						Type:     ft,
						Index:    len(td.Fields),
						Readonly: schema.HasReadonlyModifier(member),
						Optional: ps.QuestionToken() != nil,
						Span:     schema.NodeSpan(curSF, member),
					})
				}
				if tags, okLit := c.extractTypeNodeLiteralTags(ps.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
					c.recordSingleFieldLiterals(td.ID, fname, tags)
				} else {
					c.recordSingleFieldLiterals(td.ID, fname, nil)
				}
			case ast.KindMethodSignature:
				ms := member.AsMethodSignatureDeclaration()
				mname, ok := schema.SafePropNameText(ms.Name())
				if !ok {
					continue
				}
				if seenMergedMethods[mname] {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded method signature '%s' on interface '%s' is unsupported in tsfg", mname, td.Name), curSF, member)
					continue
				}
				seenMergedMethods[mname] = true
				if ms.TypeParameters != nil && len(ms.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
						fmt.Sprintf("generic interface method '%s.%s' cannot be dynamically dispatched in tsfg; parameterize the interface or use a concrete class", td.Name, mname), curSF, member)
					continue
				}
				var pTypes []string
				for _, p := range schema.RuntimeParamNodes(ms.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
					}
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if ms.Type != nil {
					retT = c.resolveTypeNode(ms.Type, typeSubst, 0)
				}
				if existing := c.findMethod(td, mname, "method"); existing != nil {
					if len(existing.ParamTypes) != len(pTypes) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("interface method '%s.%s' has mismatched parameter arity (%d vs %d)", td.Name, mname, len(existing.ParamTypes), len(pTypes)), curSF, member)
					}
					for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
						c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
					}
					if existing.ReturnType != "" && existing.ReturnType != "void" && retT != "" {
						c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
					}
				} else {
					td.Methods = append(td.Methods, schema.MethodSlot{
						Name:       mname,
						Kind:       "method",
						VtableSlot: len(td.Methods),
						Optional:   ms.QuestionToken() != nil,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
			case ast.KindGetAccessor:
				ga := member.AsGetAccessorDeclaration()
				if mname, ok := schema.SafePropNameText(ga.Name()); ok {
					retT := "unknown"
					if ga.Type != nil {
						retT = c.resolveTypeNode(ga.Type, typeSubst, 0)
					}
					if existing := c.findMethod(td, mname, "getter"); existing != nil {
						if existing.ReturnType != "" && retT != "unknown" {
							c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
						}
					} else {
						td.Methods = append(td.Methods, schema.MethodSlot{
							Name:       mname,
							Kind:       "getter",
							VtableSlot: len(td.Methods),
							ReturnType: retT,
						})
					}
				}
			case ast.KindCallSignature:
				seenMergedCallSigs++
				if seenMergedCallSigs > 1 {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded call signatures on interface '%s' are unsupported in tsfg", td.Name), curSF, member)
					continue
				}
				cs := member.AsCallSignatureDeclaration()
				if cs.TypeParameters != nil && len(cs.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
						fmt.Sprintf("generic call signature on interface '%s' cannot be dynamically dispatched in tsfg", td.Name), curSF, member)
					continue
				}
				var pTypes []string
				for _, p := range schema.RuntimeParamNodes(cs.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
					}
					if pd.QuestionToken != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if cs.Type != nil {
					retT = c.resolveTypeNode(cs.Type, typeSubst, 0)
				}
				if existing := c.findMethod(td, "__call__", "call_sig"); existing != nil {
					if len(existing.ParamTypes) != len(pTypes) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("interface call signature on '%s' has mismatched parameter arity (%d vs %d)", td.Name, len(existing.ParamTypes), len(pTypes)), curSF, member)
					}
					for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
						c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
					}
					if existing.ReturnType != "" && existing.ReturnType != "void" && retT != "" {
						c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
					}
				} else {
					td.Methods = append(td.Methods, schema.MethodSlot{
						Name:       "__call__",
						Kind:       "call_sig",
						VtableSlot: len(td.Methods),
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
			case ast.KindConstructSignature:
				seenMergedConstructSigs++
				if seenMergedConstructSigs > 1 {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded construct signatures on interface '%s' are unsupported in tsfg", td.Name), curSF, member)
				}
			case ast.KindSetAccessor:
				sa := member.AsSetAccessorDeclaration()
				if mname, ok := schema.SafePropNameText(sa.Name()); ok {
					var pTypes []string
					for _, p := range schema.RuntimeParamNodes(sa.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
						}
						pTypes = append(pTypes, pt)
					}
					if existing := c.findMethod(td, mname, "setter"); existing != nil {
						for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
							c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
						}
					} else {
						td.Methods = append(td.Methods, schema.MethodSlot{
							Name:       mname,
							Kind:       "setter",
							VtableSlot: len(td.Methods),
							ParamTypes: pTypes,
							ReturnType: "void",
						})
					}
				}
			}
		}
	}
	if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, td)
	}
}

func (c *hirCompiler) canAssignBaseClass(tdID, baseID string) bool {
	if tdID == "" || baseID == "" || tdID == baseID || c.populatingType[baseID] {
		return false
	}
	seen := map[string]bool{tdID: true}
	for cur := c.typeByID[baseID]; cur != nil; cur = c.typeByID[cur.BaseClass] {
		if seen[cur.ID] {
			return false
		}
		seen[cur.ID] = true
		if cur.BaseClass == "" {
			break
		}
	}
	return true
}

func (c *hirCompiler) populateSingleClassHeader(sf *ast.SourceFile, stmt *ast.Node, td *schema.TypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.populatedType[td.ID] {
		return
	}
	if c.populatingType[td.ID] {
		c.addError("r01-d-circular-heritage", "r01-types", "types",
			fmt.Sprintf("circular class inheritance detected on '%s'", td.Name), sf, stmt)
		return
	}
	c.populatingType[td.ID] = true
	c.classDeclByTypeID[td.ID] = stmt
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = typeSubst
	defer func() {
		c.activeTypeSubst = prevTS
		delete(c.populatingType, td.ID)
		c.populatedType[td.ID] = true
		if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
			c.populateReadonlyView(roTD, td)
		}
		c.flushPendingMappedTypes(td.ID)
	}()
	cd := stmt.AsClassDeclaration()
	isAmbientClass := schema.IsAmbientNode(stmt)
	// Heritage clauses: extends + implements
	if cd.HeritageClauses != nil {
		for _, hcNode := range cd.HeritageClauses.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
				if sym == nil {
					continue
				}
				if hc.Token == ast.KindExtendsKeyword {
					if td.Kind == "value" || td.Kind == "component" {
						c.addError("r01-d-value-extends", "r01-values", "types",
							fmt.Sprintf("@%s class '%s' cannot inherit from a base class", td.Kind, td.Name), sf, hcNode)
						continue
					}
					if td.IsAbi {
						c.addError("r04-abi-illegal-type", "r04-abi", "types",
							fmt.Sprintf("@abi class '%s' cannot inherit from a base class", td.Name), sf, hcNode)
						continue
					}
					if baseDecl, ok := c.classDecls[sym]; ok {
						var baseTD *schema.TypeDecl
						baseCD := baseDecl.AsClassDeclaration()
						if baseCD.TypeParameters != nil && len(baseCD.TypeParameters.Nodes) > 0 {
							var strArgs []string
							var chkArgs []*checker.Type
							if ewt.TypeArguments != nil {
								for _, ta := range ewt.TypeArguments.Nodes {
									strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
									ct := c.check.GetTypeFromTypeNode(ta)
									if checkerSubst != nil {
										if rep, ok := checkerSubst[ct]; ok && rep != nil {
											ct = rep
										}
									}
									chkArgs = append(chkArgs, ct)
								}
							}
							strArgs, chkArgs = c.fillDefaultTypeArgs(baseCD.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
							litSubst := c.buildLitSubstForArgs(baseCD.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
							baseID := c.monomorphizeClass(sym, baseDecl, strArgs, chkArgs, litSubst)
							baseTD = c.typeByID[baseID]
						} else if bt, ok := c.typeBySym[sym]; ok {
							c.populateSingleClassHeader(ast.GetSourceFileOfNode(baseDecl), baseDecl, bt, nil, nil)
							baseTD = bt
						}
						if baseTD != nil && c.canAssignBaseClass(td.ID, baseTD.ID) {
							td.BaseClass = baseTD.ID
							// Inherit generic base class type substitutions onto derived class so inherited generic methods
							// (`class Sub extends Base<i8> {} s.pair<f32>(...)`) resolve base type params (`T -> i8`)!
							if baseSubst := c.classTypeSubst[baseTD.ID]; len(baseSubst) > 0 {
								merged := map[string]string{}
								for k, v := range baseSubst {
									merged[k] = v
								}
								for k, v := range c.classTypeSubst[td.ID] {
									merged[k] = v
								}
								c.classTypeSubst[td.ID] = merged
							}
							if baseChk := c.classCheckSubst[baseTD.ID]; len(baseChk) > 0 {
								mergedChk := map[*checker.Type]*checker.Type{}
								for k, v := range baseChk {
									mergedChk[k] = v
								}
								for k, v := range c.classCheckSubst[td.ID] {
									mergedChk[k] = v
								}
								c.classCheckSubst[td.ID] = mergedChk
							}
							// Inherit base instance fields at identical offsets!
							for _, bf := range baseTD.Fields {
								td.Fields = append(td.Fields, bf)
								c.inheritFieldLiterals(td.ID, baseTD.ID, bf.Name)
							}
							// Inherit base vtable slots!
							for _, bm := range baseTD.Methods {
								if bm.Kind != "static_method" && bm.Kind != "static_getter" && bm.Kind != "static_setter" {
									td.Methods = append(td.Methods, bm)
								}
							}
						}
					} else if c.isPreludeSymbol(sym) && sym.Name == "Error" {
						baseTD := c.ensureBuiltinErrorType(sym)
						td.BaseClass = baseTD.ID
						for _, bf := range baseTD.Fields {
							td.Fields = append(td.Fields, bf)
						}
					}
				} else if hc.Token == ast.KindImplementsKeyword {
					if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
						idDecl := ifaceDecl.AsInterfaceDeclaration()
						if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
							var strArgs []string
							var chkArgs []*checker.Type
							if ewt.TypeArguments != nil {
								for _, ta := range ewt.TypeArguments.Nodes {
									strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
									ct := c.check.GetTypeFromTypeNode(ta)
									if checkerSubst != nil {
										if rep, okR := checkerSubst[ct]; okR && rep != nil {
											ct = rep
										}
									}
									chkArgs = append(chkArgs, ct)
								}
							}
							strArgs, chkArgs = c.fillDefaultTypeArgs(idDecl.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
							litSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
							if bID := c.monomorphizeInterface(sym, ifaceDecl, strArgs, chkArgs, litSubst); bID != "" && bID != "unknown" {
								td.Implements = append(td.Implements, bID)
							}
						} else if ifaceTD, ok := c.typeBySym[sym]; ok {
							c.populateSingleInterfaceHeader(ast.GetSourceFileOfNode(ifaceDecl), ifaceDecl, ifaceTD, nil, nil)
							td.Implements = append(td.Implements, ifaceTD.ID)
						}
					} else if ifaceTD, ok := c.typeBySym[sym]; ok {
						td.Implements = append(td.Implements, ifaceTD.ID)
					}
				}
			}
		}
	}

	fieldIndex := func(name string) int {
		for i, f := range td.Fields {
			if f.Name == name {
				return i
			}
		}
		return -1
	}

	// Constructor parameter properties (`constructor(public x: i32, readonly y: f64)`)
	if cd.Members != nil {
		for _, member := range cd.Members.Nodes {
			if member.Kind != ast.KindConstructor {
				continue
			}
			ctor := member.AsConstructorDeclaration()
			if ctor.Body == nil && !isAmbientClass {
				continue
			}
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					pd := p.AsParameterDeclaration()
					if p.ModifierFlags()&(ast.ModifierFlagsPublic|ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected|ast.ModifierFlagsReadonly) != 0 {
						if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
							fname := pd.Name().Text()
							ft := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
							if pd.QuestionToken != nil {
								ft = types.AddUndefinedUnion(ft)
							}
							if td.Kind == "component" || td.Kind == "value" {
								if !c.isValuePlaneType(ft) {
									code := "r10-component-nonvalue"
									if td.Kind == "value" {
										code = "r01-value-nonvalue"
									}
									c.addError(code, "r01-values", "types",
										fmt.Sprintf("@%s %s.%s cannot have managed type '%s'", td.Kind, td.Name, fname, ft), sf, p)
								}
							}
							if td.IsAbi && !c.isAbiSafeType(ft) {
								c.addError("r04-abi-illegal-type", "r04-abi", "types",
									fmt.Sprintf("@abi %s.%s cannot have non-ABI-safe type '%s'", td.Name, fname, ft), sf, p)
							}
							if idx := fieldIndex(fname); idx >= 0 {
								if !td.Fields[idx].Readonly {
									c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, sf, p, 0)
									if schema.HasReadonlyModifier(p) {
										c.addError("r01-d-scalar-type", "r01-conversions", "types",
											fmt.Sprintf("readonly field '%s.%s' cannot override mutable base field", td.Name, fname), sf, p)
									}
								} else {
									c.checkScalarCompat(td.Fields[idx].Type, ft, sf, p)
									td.Fields[idx].Type = ft
									td.Fields[idx].Readonly = schema.HasReadonlyModifier(p)
								}
							} else {
								td.Fields = append(td.Fields, schema.Field{
									Name:     fname,
									Type:     ft,
									Index:    len(td.Fields),
									Readonly: schema.HasReadonlyModifier(p),
									Optional: pd.QuestionToken != nil,
									Span:     schema.NodeSpan(sf, p),
								})
							}
							if tags, okLit := c.extractTypeNodeLiteralTags(pd.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
								c.recordSingleFieldLiterals(td.ID, fname, tags)
							} else {
								c.recordSingleFieldLiterals(td.ID, fname, nil)
							}
						}
					}
				}
			}
		}
	}

	// Properties, methods, getters, setters, statics
	var memberNodes []*ast.Node
	if cd.Members != nil {
		memberNodes = cd.Members.Nodes
	}
	for _, member := range memberNodes {
		c.validateNodeDecorators(sf, member, "member")
		switch member.Kind {
		case ast.KindSemicolonClassElement:
			continue
		case ast.KindPropertyDeclaration:
			pd := member.AsPropertyDeclaration()
			fname, ok := schema.SafePropNameText(pd.Name())
			if !ok {
				continue
			}
			fname = schema.ClassMemberKey(stmt, fname)
			ft := c.resolveParamOrVarType(pd.Type, pd.Initializer, member, typeSubst, checkerSubst)
			if pd.QuestionToken() != nil {
				ft = types.AddUndefinedUnion(ft)
			}
			if (td.Kind == "component" || td.Kind == "value") && !schema.HasStaticModifier(member) {
				if !c.isValuePlaneType(ft) {
					code := "r10-component-nonvalue"
					if td.Kind == "value" {
						code = "r01-value-nonvalue"
					}
					c.addError(code, "r01-values", "types",
						fmt.Sprintf("@%s %s.%s cannot have managed type '%s'", td.Kind, td.Name, fname, ft), sf, member)
				}
			}
			if td.IsAbi && !schema.HasStaticModifier(member) && !c.isAbiSafeType(ft) {
				c.addError("r04-abi-illegal-type", "r04-abi", "types",
					fmt.Sprintf("@abi %s.%s cannot have non-ABI-safe type '%s'", td.Name, fname, ft), sf, member)
			}
			if schema.HasStaticModifier(member) {
				mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
				var g *schema.Global
				if mSym != nil {
					g = c.globalDecls[mSym]
				}
				if g == nil {
					gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), td.Name, fname)
					g = c.globalByID[gID]
					if g == nil {
						g = &schema.Global{
							ID:         gID,
							Name:       td.Name + "." + fname,
							ModulePath: sf.FileName(),
							SlotIndex:  len(c.globals),
							Mutable:    !schema.HasReadonlyModifier(member),
							Span:       schema.NodeSpan(sf, member),
						}
						if mSym != nil {
							c.globalDecls[mSym] = g
						}
						c.globalByID[gID] = g
						c.globalDeclByID[gID] = member
						c.globals = append(c.globals, g)
					}
				}
				if g.Type == "" {
					g.Type = ft
				}
				td.StaticFields = append(td.StaticFields, schema.Field{
					Name:     fname,
					Type:     g.Type,
					Index:    g.SlotIndex,
					Readonly: schema.HasReadonlyModifier(member),
					Static:   true,
					Span:     schema.NodeSpan(sf, member),
				})
			} else if idx := fieldIndex(fname); idx >= 0 {
				if !td.Fields[idx].Readonly {
					c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, sf, member, 0)
					if schema.HasReadonlyModifier(member) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("readonly field '%s.%s' cannot override mutable base field", td.Name, fname), sf, member)
					}
				} else {
					c.checkScalarCompat(td.Fields[idx].Type, ft, sf, member)
					td.Fields[idx].Type = ft
					td.Fields[idx].Readonly = schema.HasReadonlyModifier(member)
				}
			} else {
				fld := schema.Field{
					Name:     fname,
					Type:     ft,
					Index:    len(td.Fields),
					Readonly: schema.HasReadonlyModifier(member),
					Optional: pd.QuestionToken() != nil,
					Span:     schema.NodeSpan(sf, member),
				}
				c.populateFieldNetMeta(sf, member, &fld)
				td.Fields = append(td.Fields, fld)
			}
			if !schema.HasStaticModifier(member) {
				if tags, okLit := c.extractTypeNodeLiteralTags(pd.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
					c.recordSingleFieldLiterals(td.ID, fname, tags)
				} else {
					c.recordSingleFieldLiterals(td.ID, fname, nil)
				}
			}
		case ast.KindConstructor:
			ctor := member.AsConstructorDeclaration()
			if ctor.Body == nil && !isAmbientClass {
				continue
			}
			ctorID := fmt.Sprintf("ctor:%s:%s", sf.FileName(), td.Name)
			ctorKind := "constructor"
			var ctorEffects []string
			if isAmbientClass && ctor.Body == nil {
				ctorID = fmt.Sprintf("extern:%s:%s.constructor", sf.FileName(), td.Name)
				ctorKind = "extern_constructor"
				ctorEffects = []string{"host_call"}
			}
			td.ConstructorID = ctorID
			hf := &schema.Function{
				ID:         ctorID,
				Name:       td.Name + ".constructor",
				Kind:       ctorKind,
				ModulePath: sf.FileName(),
				OwnerClass: td.ID,
				ReturnType: td.ID,
				Effects:    ctorEffects,
				Span:       schema.NodeSpan(sf, member),
			}
			hf.Params = append(hf.Params, schema.Param{Name: "this", Type: td.ID, Span: schema.NodeSpan(sf, member)})
			for i, p := range schema.RuntimeParamNodes(ctor.Parameters) {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil && !isAmbientClass {
					c.addError("r01-unsupported-rest", "r01-parameters", "types",
						"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
				}
				pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
				if pd.QuestionToken != nil || pd.Initializer != nil {
					pt = types.AddUndefinedUnion(pt)
				}
				pName := paramNameAt(pd, i)
				hf.Params = append(hf.Params, schema.Param{
					Name:     pName,
					Type:     pt,
					Optional: pd.QuestionToken != nil || pd.Initializer != nil,
					NoEscape: hasNoEscapeParamMarker(sf, member, p, pName),
					Span:     schema.NodeSpan(sf, p),
				})
			}
			c.fnByID[ctorID] = hf
			if !isAmbientClass || ctor.Body != nil {
				c.functions = append(c.functions, hf)
			}
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			if member.Name() == nil {
				continue
			}
			isAbstract := member.Body() == nil && member.ModifierFlags()&ast.ModifierFlagsAbstract != 0
			isAmbientMember := member.Body() == nil && isAmbientClass
			if member.Body() == nil && !isAbstract && !isAmbientMember {
				continue
			}
			// Skip generic class methods here; they are monomorphized at call sites.
			if member.Kind == ast.KindMethodDeclaration && member.AsMethodDeclaration().TypeParameters != nil && len(member.AsMethodDeclaration().TypeParameters.Nodes) > 0 {
				continue
			}
			mname, ok := schema.SafePropNameText(member.Name())
			if !ok {
				continue
			}
			mname = schema.ClassMemberKey(stmt, mname)
			isStatic := schema.HasStaticModifier(member)
			kind := "method"
			prefix := "method"
			if member.Kind == ast.KindGetAccessor {
				if isStatic {
					kind = "static_getter"
					prefix = "static_get"
				} else {
					kind = "getter"
					prefix = "get"
				}
			} else if member.Kind == ast.KindSetAccessor {
				if isStatic {
					kind = "static_setter"
					prefix = "static_set"
				} else {
					kind = "setter"
					prefix = "set"
				}
			} else if isStatic {
				kind = "static_method"
				prefix = "static"
			}
			var params []*ast.Node
			var retTypeNode *ast.Node
			switch member.Kind {
			case ast.KindMethodDeclaration:
				md := member.AsMethodDeclaration()
				params = schema.RuntimeParamNodes(md.Parameters)
				retTypeNode = md.Type
			case ast.KindGetAccessor:
				ga := member.AsGetAccessorDeclaration()
				retTypeNode = ga.Type
			case ast.KindSetAccessor:
				sa := member.AsSetAccessorDeclaration()
				params = schema.RuntimeParamNodes(sa.Parameters)
			}
			if isAbstract {
				var pTypes []string
				for _, p := range params {
					pd := p.AsParameterDeclaration()
					pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if kind != "setter" && kind != "static_setter" && retTypeNode != nil {
					retT = c.resolveTypeNode(retTypeNode, typeSubst, 0)
				}
				isOptMember := member.QuestionToken() != nil
				replaced := false
				for i := range td.Methods {
					if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
						td.Methods[i].ParamTypes = pTypes
						td.Methods[i].ReturnType = retT
						td.Methods[i].Optional = isOptMember
						replaced = true
						break
					}
				}
				if !replaced {
					td.Methods = append(td.Methods, schema.MethodSlot{
						Name:       mname,
						Kind:       kind,
						VtableSlot: nextVtableSlotFor(td),
						Optional:   isOptMember,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
				continue
			}
			if isAmbientMember {
				externTag := mname
				switch kind {
				case "getter", "static_getter":
					externTag = "get:" + mname
				case "setter", "static_setter":
					externTag = "set:" + mname
				}
				fnID := fmt.Sprintf("extern:%s:%s#%s", sf.FileName(), td.Name, externTag)
				hf := &schema.Function{
					ID:         fnID,
					Name:       td.Name + "#" + mname,
					Kind:       kind,
					ModulePath: sf.FileName(),
					OwnerClass: td.ID,
					Effects:    []string{"host_call"},
					Span:       schema.NodeSpan(sf, member),
				}
				if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
					hf.Params = append(hf.Params, schema.Param{Name: "this", Type: td.ID, Span: schema.NodeSpan(sf, member)})
				}
				var pTypes []string
				for i, p := range params {
					pd := p.AsParameterDeclaration()
					pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
					hf.Params = append(hf.Params, schema.Param{
						Name:     paramNameAt(pd, i),
						Type:     pt,
						Optional: pd.QuestionToken != nil || pd.Initializer != nil,
						Span:     schema.NodeSpan(sf, p),
					})
				}
				retT := "void"
				if kind != "setter" && kind != "static_setter" && retTypeNode != nil {
					retT = c.resolveTypeNode(retTypeNode, typeSubst, 0)
				}
				hf.ReturnType = retT
				c.fnByID[fnID] = hf
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					switch kind {
					case "static_getter":
						c.staticGetterBySym[mSym] = hf
					case "static_setter":
						c.staticSetterBySym[mSym] = hf
					}
				}
				isOptMember := member.QuestionToken() != nil
				replaced := false
				if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
					for i := range td.Methods {
						if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
							td.Methods[i].FunctionID = fnID
							td.Methods[i].ParamTypes = pTypes
							td.Methods[i].ReturnType = retT
							td.Methods[i].Optional = isOptMember
							replaced = true
							break
						}
					}
				}
				if !replaced {
					td.Methods = append(td.Methods, schema.MethodSlot{
						Name:       mname,
						FunctionID: fnID,
						Kind:       kind,
						VtableSlot: nextVtableSlotFor(td),
						Optional:   isOptMember,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
				continue
			}
			if kind == "static_method" || kind == "static_getter" || kind == "static_setter" {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					var existing *schema.Function
					switch kind {
					case "static_getter":
						existing = c.staticGetterBySym[mSym]
					case "static_setter":
						existing = c.staticSetterBySym[mSym]
					default:
						existing = c.fnBySym[mSym]
					}
					if existing != nil {
						// Already hoisted once on the generic class; link slot without duplicating function!
						td.Methods = append(td.Methods, schema.MethodSlot{
							Name:       mname,
							FunctionID: existing.ID,
							Kind:       kind,
							VtableSlot: nextVtableSlotFor(td),
						})
						continue
					}
				}
			}
			fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), td.Name, mname)
			var markers []string
			var fnMeta *schema.FnMeta
			isGen := member.Kind == ast.KindMethodDeclaration && member.AsMethodDeclaration().AsteriskToken != nil
			if kind == "static_method" || kind == "method" {
				mDecs, _ := extractOwnedDecorators(c.check, member)
				markers = extractFunctionMarkersForNode(c.check, member, mDecs)
				fnMeta = c.extractFunctionMeta(sf, member, mDecs, isGen)
			}
			hf := &schema.Function{
				ID:          fnID,
				Name:        td.Name + "#" + mname,
				Kind:        kind,
				ModulePath:  sf.FileName(),
				OwnerClass:  td.ID,
				IsGenerator: isGen,
				Markers:     markers,
				FnMeta:      fnMeta,
				Span:        schema.NodeSpan(sf, member),
			}
			if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
				hf.Params = append(hf.Params, schema.Param{Name: "this", Type: td.ID, Span: schema.NodeSpan(sf, member)})
			}
			for i, p := range params {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil {
					c.addError("r01-unsupported-rest", "r01-parameters", "types",
						"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
				}
				pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
				if pd.QuestionToken != nil || pd.Initializer != nil {
					pt = types.AddUndefinedUnion(pt)
				}
				pName := paramNameAt(pd, i)
				hf.Params = append(hf.Params, schema.Param{
					Name:     pName,
					Type:     pt,
					Optional: pd.QuestionToken != nil || pd.Initializer != nil,
					NoEscape: hasNoEscapeParamMarker(sf, member, p, pName),
					Span:     schema.NodeSpan(sf, p),
				})
			}
			if kind == "setter" || kind == "static_setter" {
				hf.ReturnType = "void"
			} else if retTypeNode != nil {
				hf.ReturnType = c.resolveTypeNode(retTypeNode, typeSubst, 0)
			} else {
				hf.ReturnType = "" // infer exact fixed-width return type from lowered body
			}
			c.fnByID[fnID] = hf
			c.methodDeclByID[fnID] = member
			if kind == "static_getter" || kind == "static_setter" {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					if kind == "static_getter" {
						c.staticGetterBySym[mSym] = hf
					} else {
						c.staticSetterBySym[mSym] = hf
					}
				}
			}
			c.functions = append(c.functions, hf)

			// Update or append vtable slot
			isOptMember := member.QuestionToken() != nil
			replaced := false
			if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
				for i := range td.Methods {
					if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
						td.Methods[i].FunctionID = fnID
						td.Methods[i].Override = hasOverrideModifier(member)
						td.Methods[i].Optional = isOptMember
						replaced = true
						break
					}
				}
			}
			if !replaced {
				td.Methods = append(td.Methods, schema.MethodSlot{
					Name:       mname,
					FunctionID: fnID,
					Kind:       kind,
					VtableSlot: nextVtableSlotFor(td),
					Override:   hasOverrideModifier(member),
					Optional:   isOptMember,
				})
			}
		}
	}

	// Ensure every concrete class has a default constructor if none declared,
	// inheriting base constructor parameters when extending a base class!
	if td.ConstructorID == "" {
		ctorID := fmt.Sprintf("ctor:%s:%s", sf.FileName(), td.Name)
		ctorKind := "constructor"
		var ctorEffects []string
		if isAmbientClass {
			ctorID = fmt.Sprintf("extern:%s:%s.constructor", sf.FileName(), td.Name)
			ctorKind = "extern_constructor"
			ctorEffects = []string{"host_call"}
		}
		td.ConstructorID = ctorID
		ctorParams := []schema.Param{{Name: "this", Type: td.ID, Span: td.Span}}
		if td.BaseClass != "" {
			if baseTD := c.typeByID[td.BaseClass]; baseTD != nil && baseTD.ConstructorID != "" {
				if baseCtor := c.fnByID[baseTD.ConstructorID]; baseCtor != nil && len(baseCtor.Params) > 1 {
					for _, bp := range baseCtor.Params[1:] {
						ctorParams = append(ctorParams, schema.Param{
							Name:     bp.Name,
							Type:     bp.Type,
							Optional: bp.Optional,
							Span:     td.Span,
						})
					}
				}
			}
		}
		hf := &schema.Function{
			ID:         ctorID,
			Name:       td.Name + ".constructor",
			Kind:       ctorKind,
			ModulePath: sf.FileName(),
			OwnerClass: td.ID,
			Params:     ctorParams,
			ReturnType: td.ID,
			Effects:    ctorEffects,
			Span:       td.Span,
		}
		c.fnByID[ctorID] = hf
		if !isAmbientClass {
			c.functions = append(c.functions, hf)
		}
	}

	// Compute deterministic layout hash for schema stability checks.
	var lParts []string
	lParts = append(lParts, td.Kind+":"+td.Name+":"+td.BaseClass)
	for _, f := range td.Fields {
		lParts = append(lParts, fmt.Sprintf("%d:%s:%s", f.Index, f.Name, f.Type))
	}
	td.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
	if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, td)
	}
}
