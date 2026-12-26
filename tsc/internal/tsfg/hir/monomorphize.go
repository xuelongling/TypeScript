// SPDX-License-Identifier: Apache-2.0
// Generic class, interface, and function/method monomorphization.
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

func qualifiedDeclPrefix(decl *ast.Node) string {
	var parts []string
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindModuleDeclaration {
			if ast.IsGlobalScopeAugmentation(cur) {
				continue
			}
			if name := cur.AsModuleDeclaration().Name(); name != nil {
				parts = append(parts, name.Text())
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Reverse(parts)
	return strings.Join(parts, ".")
}

func isPlainAlphaNum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')) {
			return false
		}
	}
	return true
}

func monoSpecSuffix(typeArgs []string) string {
	allClean := len(typeArgs) > 0
	for _, a := range typeArgs {
		if !isPlainAlphaNum(a) {
			allClean = false
			break
		}
	}
	joined := strings.Join(typeArgs, "__")
	if allClean {
		// Pure [A-Za-z0-9]+ args joined by "__" are mathematically injective & disjoint from hashed suffixes.
		return joined
	}
	var canonical strings.Builder
	for i, a := range typeArgs {
		if i > 0 {
			canonical.WriteByte(';')
		}
		fmt.Fprintf(&canonical, "%d:%s", len(a), a)
	}
	return sanitizeHirIdent(joined) + "_" + sha256Prefixed("tsfg.mono.v2\x00", canonical.String())[7:15]
}

func hasSyntheticMethodTypeParam(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, "__tsfg_mtp_") {
			return true
		}
	}
	return false
}

// monomorphizeInterface specializes a generic interface declaration `interface I<T>` for concrete type arguments.
func (c *hirCompiler) monomorphizeInterface(sym *ast.Symbol, decl *ast.Node, typeArgs []string, checkerTypeArgs []*checker.Type, litSubst map[string][]string) string {
	if hasSyntheticMethodTypeParam(typeArgs) {
		sf := ast.GetSourceFileOfNode(decl)
		baseName := "Iface"
		if decl != nil && decl.Name() != nil {
			baseName = decl.Name().Text()
		}
		fileName := ""
		if sf != nil {
			fileName = sf.FileName()
		}
		symBase := fmt.Sprintf("sym:%s:%s", fileName, baseName)
		if decl != nil {
			c.symbolicDeclByBase[symBase] = decl
		}
		return fmt.Sprintf("%s<%s>", symBase, strings.Join(typeArgs, ","))
	}
	idDecl := decl.AsInterfaceDeclaration()
	var tpNodes []*ast.Node
	if idDecl.TypeParameters != nil {
		tpNodes = idDecl.TypeParameters.Nodes
	}
	canonKey := canonicalTypeArgsKey(typeArgs)
	litKey := canonicalLitSubstKey(tpNodes, litSubst)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%p<%s>", decl, canonKey)
	if existing, ok := c.monoIfaceCache[key]; ok {
		return existing
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return "unknown"
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	baseName := "Interface"
	if idDecl.Name() != nil {
		baseName = idDecl.Name().Text()
	}
	if ns := qualifiedDeclPrefix(decl); ns != "" {
		baseName = ns + "." + baseName
	}
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	specName := baseName + "__" + monoSpecSuffix(suffixArgs)
	id := fmt.Sprintf("iface:%s:%s", sf.FileName(), specName)
	c.monoIfaceCache[key] = id

	td := &schema.TypeDecl{
		ID:            id,
		Name:          specName,
		Kind:          "interface",
		ModulePath:    sf.FileName(),
		NumericTypeID: c.nextTypeID,
		Span:          schema.NodeSpan(sf, decl),
	}
	c.nextTypeID++
	c.typeByID[id] = td
	c.types = append(c.types, td)

	subst := map[string]string{}
	if idDecl.TypeParameters != nil {
		for i, tp := range idDecl.TypeParameters.Nodes {
			if i < len(typeArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = typeArgs[i]
			}
		}
	}
	chkSubst := map[*checker.Type]*checker.Type{}
	if tpTypes := c.check.TSFGClassTypeParams(decl); len(tpTypes) > 0 && len(checkerTypeArgs) > 0 {
		for i := 0; i < len(tpTypes) && i < len(checkerTypeArgs); i++ {
			if tpTypes[i] != nil && checkerTypeArgs[i] != nil {
				chkSubst[tpTypes[i]] = checkerTypeArgs[i]
			}
		}
	}
	c.classDeclByTypeID[id] = decl
	c.classTypeSubst[id] = subst
	c.classCheckSubst[id] = chkSubst
	if len(litSubst) > 0 {
		c.classLitSubst[id] = litSubst
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = litSubst
	c.populateSingleInterfaceHeader(sf, decl, td, subst, chkSubst)
	c.activeLitSubst = prevLit
	return id
}

func canonicalTypeArgsKey(typeArgs []string) string {
	var b strings.Builder
	for i, a := range typeArgs {
		if i > 0 {
			b.WriteByte(';')
		}
		fmt.Fprintf(&b, "%d:%s", len(a), a)
	}
	return b.String()
}

func (c *hirCompiler) fillDefaultTypeArgs(tpNodes []*ast.Node, strArgs []string, chkArgs []*checker.Type, parentSubst map[string]string, parentChkSubst map[*checker.Type]*checker.Type) ([]string, []*checker.Type) {
	if len(tpNodes) == 0 || len(strArgs) >= len(tpNodes) {
		return strArgs, chkArgs
	}
	localSubst := map[string]string{}
	for k, v := range parentSubst {
		localSubst[k] = v
	}
	outStr := make([]string, len(strArgs), len(tpNodes))
	copy(outStr, strArgs)
	outChk := make([]*checker.Type, len(chkArgs), len(tpNodes))
	copy(outChk, chkArgs)
	for i := 0; i < len(outStr) && i < len(tpNodes); i++ {
		if tpNodes[i].Name() != nil {
			localSubst[tpNodes[i].Name().Text()] = outStr[i]
		}
	}
	for i := len(outStr); i < len(tpNodes); i++ {
		tp := tpNodes[i].AsTypeParameterDeclaration()
		defStr := "unknown"
		var defChk *checker.Type
		if tp.DefaultType != nil {
			defStr = c.resolveTypeNode(tp.DefaultType, localSubst, 0)
			defChk = c.check.GetTypeFromTypeNode(tp.DefaultType)
			if parentChkSubst != nil {
				if rep, ok := parentChkSubst[defChk]; ok && rep != nil {
					defChk = rep
				}
			}
		}
		outStr = append(outStr, defStr)
		if len(outChk) < len(outStr) {
			outChk = append(outChk, defChk)
		}
		if tp.Name() != nil {
			localSubst[tp.Name().Text()] = defStr
		}
	}
	return outStr, outChk
}

// monomorphizeClass specializes a generic class declaration `class Box<T>` for concrete type arguments.
func (c *hirCompiler) monomorphizeClass(sym *ast.Symbol, decl *ast.Node, typeArgs []string, checkerTypeArgs []*checker.Type, litSubst map[string][]string) string {
	if decl != nil && c.circularClassDecls[decl] {
		return "unknown"
	}
	if hasSyntheticMethodTypeParam(typeArgs) {
		sf := ast.GetSourceFileOfNode(decl)
		baseName := "Class"
		if decl != nil && decl.Name() != nil {
			baseName = decl.Name().Text()
		}
		fileName := ""
		if sf != nil {
			fileName = sf.FileName()
		}
		symBase := fmt.Sprintf("sym:%s:%s", fileName, baseName)
		if decl != nil {
			c.symbolicDeclByBase[symBase] = decl
		}
		return fmt.Sprintf("%s<%s>", symBase, strings.Join(typeArgs, ","))
	}
	cd := decl.AsClassDeclaration()
	var tpNodes []*ast.Node
	if cd.TypeParameters != nil {
		tpNodes = cd.TypeParameters.Nodes
	}
	canonKey := canonicalTypeArgsKey(typeArgs)
	litKey := canonicalLitSubstKey(tpNodes, litSubst)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%p<%s>", decl, canonKey)
	if existing, ok := c.monoClassCache[key]; ok {
		return existing
	}
	if c.lspQueryActive {
		childSubst := map[string]string{}
		for i, tp := range tpNodes {
			if tp.Name() != nil && i < len(typeArgs) {
				childSubst[tp.Name().Text()] = typeArgs[i]
			}
		}
		if genTD := c.lspBuildGenericClassTemplate(ast.GetSourceFileOfNode(decl), decl, childSubst, nil); genTD != nil {
			return genTD.ID
		}
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return "unknown"
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	baseName := "Class"
	if cd.Name() != nil {
		baseName = cd.Name().Text()
	}
	if ns := qualifiedDeclPrefix(decl); ns != "" {
		baseName = ns + "." + baseName
	}
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	suffix := monoSpecSuffix(suffixArgs)
	specName := baseName + "__" + suffix
	id := fmt.Sprintf("type:%s:%s", sf.FileName(), specName)
	c.monoClassCache[key] = id

	decs, _ := extractOwnedDecorators(c.check, decl)
	kind := "class"
	if hasDecorator(decs, "value") {
		kind = "value"
	} else if hasDecorator(decs, "component") {
		kind = "component"
	}
	td := &schema.TypeDecl{
		ID:            id,
		Name:          specName,
		Kind:          kind,
		ModulePath:    sf.FileName(),
		NumericTypeID: c.nextTypeID,
		IsAbi:         hasDecorator(decs, "abi"),
		Span:          schema.NodeSpan(sf, decl),
	}
	c.nextTypeID++
	c.typeByID[id] = td
	c.types = append(c.types, td)

	subst := map[string]string{}
	if cd.TypeParameters != nil {
		for i, tp := range cd.TypeParameters.Nodes {
			if i < len(typeArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = typeArgs[i]
			}
		}
	}
	chkSubst := map[*checker.Type]*checker.Type{}
	if classTPs := c.check.TSFGClassTypeParams(decl); len(classTPs) > 0 && len(checkerTypeArgs) > 0 {
		for i := 0; i < len(classTPs) && i < len(checkerTypeArgs); i++ {
			if classTPs[i] != nil && checkerTypeArgs[i] != nil {
				chkSubst[classTPs[i]] = checkerTypeArgs[i]
			}
		}
	}
	c.classDeclByTypeID[id] = decl
	c.classTypeSubst[id] = subst
	c.classCheckSubst[id] = chkSubst
	if len(litSubst) > 0 {
		c.classLitSubst[id] = litSubst
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = litSubst
	defer func() { c.activeLitSubst = prevLit }()
	c.populateSingleClassHeader(sf, decl, td, subst, chkSubst)
	if !schema.IsAmbientNode(decl) {
		if c.inferringPreScan {
			c.pendingMonoClasses = append(c.pendingMonoClasses, pendingMonoClass{
				sf: sf, decl: decl, td: td, subst: subst, chkSubst: chkSubst,
			})
			return id
		}
		c.preInferAllReturnTypes()
		c.lowerSingleClassBody(sf, decl, td, subst, chkSubst)
	}
	if td.BaseClass != "" {
		c.checkScalarCompat(td.BaseClass, td.ID, sf, decl)
	}
	for _, ifaceID := range td.Implements {
		c.checkScalarCompat(ifaceID, td.ID, sf, decl)
	}
	return id
}

// monomorphizeFunction specializes a generic function or generic class method for concrete type arguments.
func (c *hirCompiler) monomorphizeFunction(sym *ast.Symbol, decl *ast.Node, ownerTD *schema.TypeDecl, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type) string {
	return c.monomorphizeFunctionWithSlot(sym, decl, ownerTD, typeArgs, checkerSubst, -1)
}

func (c *hirCompiler) allocateRootVirtualGenericSlot(ownerTD *schema.TypeDecl, baseMName, mname string, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type, forcedVtableSlot int) int {
	slotToUse := forcedVtableSlot
	if slotToUse < 0 && ownerTD != nil && ownerTD.BaseClass != "" {
		var rootTD *schema.TypeDecl
		var rootDecl *ast.Node
		for cur := c.typeByID[ownerTD.BaseClass]; cur != nil; cur = c.typeByID[cur.BaseClass] {
			if cdNode := c.classDeclByTypeID[cur.ID]; cdNode != nil && cdNode.Kind == ast.KindClassDeclaration {
				if mlist := cdNode.AsClassDeclaration().Members; mlist != nil {
					for _, bm := range mlist.Nodes {
						if bm.Kind == ast.KindMethodDeclaration && !schema.HasStaticModifier(bm) && bm.Name() != nil {
							bmd := bm.AsMethodDeclaration()
							if bmd.TypeParameters != nil && len(bmd.TypeParameters.Nodes) == len(typeArgs) {
								if bmn, ok := schema.SafePropNameText(bmd.Name()); ok && bmn == baseMName {
									rootTD = cur
									rootDecl = bm
								}
							}
						}
					}
				}
			}
		}
		if rootTD != nil && rootDecl != nil {
			if existingRoot := c.findMethod(rootTD, mname, "generic_method_spec"); existingRoot != nil {
				slotToUse = existingRoot.VtableSlot
			} else {
				rSym := c.resolveSymbol(c.check.GetSymbolAtLocation(rootDecl.Name()))
				c.monomorphizeFunctionWithSlot(rSym, rootDecl, rootTD, typeArgs, checkerSubst, -1)
				if existingRoot := c.findMethod(rootTD, mname, "generic_method_spec"); existingRoot != nil {
					slotToUse = existingRoot.VtableSlot
				}
			}
		}
	}
	return slotToUse
}

func (c *hirCompiler) monomorphizeFunctionWithSlot(sym *ast.Symbol, decl *ast.Node, ownerTD *schema.TypeDecl, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type, forcedVtableSlot int) string {
	if hasSyntheticMethodTypeParam(typeArgs) {
		return ""
	}
	ownerKey := ""
	if ownerTD != nil {
		ownerKey = ownerTD.ID + "#"
	}
	mergedCheckSubst := map[*checker.Type]*checker.Type{}
	if ownerTD != nil {
		for k, v := range c.classCheckSubst[ownerTD.ID] {
			mergedCheckSubst[k] = v
		}
	}
	for k, v := range checkerSubst {
		mergedCheckSubst[k] = v
	}
	var declTPs []*ast.Node
	if decl.Kind == ast.KindFunctionDeclaration && decl.AsFunctionDeclaration().TypeParameters != nil {
		declTPs = decl.AsFunctionDeclaration().TypeParameters.Nodes
	} else if decl.Kind == ast.KindMethodDeclaration && decl.AsMethodDeclaration().TypeParameters != nil {
		declTPs = decl.AsMethodDeclaration().TypeParameters.Nodes
	}
	fnLitSubst := map[string][]string{}
	if ownerTD != nil {
		for k, v := range c.classLitSubst[ownerTD.ID] {
			fnLitSubst[k] = v
		}
	}
	if len(declTPs) > 0 && len(mergedCheckSubst) > 0 {
		for tpType, concreteT := range mergedCheckSubst {
			if tpType == nil || concreteT == nil || tpType.Symbol() == nil {
				continue
			}
			if tags, ok := checkerTypeLiteralTags(concreteT); ok && len(tags) > 0 {
				cp := append([]string(nil), tags...)
				sort.Strings(cp)
				fnLitSubst[tpType.Symbol().Name] = cp
			}
		}
	}
	litKey := canonicalLitSubstKey(declTPs, fnLitSubst)
	canonKey := canonicalTypeArgsKey(typeArgs)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%s%p<%s>", ownerKey, decl, canonKey)
	if existing, ok := c.monoFnCache[key]; ok {
		if !c.inferringPreScan && existing != "" {
			if hf := c.fnByID[existing]; hf != nil && hf.ReturnType == "" && c.preInferredRet[existing] == "" {
				c.preInferAllReturnTypes()
			}
		}
		return existing
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return ""
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	suffix := monoSpecSuffix(suffixArgs)
	subst := map[string]string{}
	if ownerTD != nil {
		for k, v := range c.classTypeSubst[ownerTD.ID] {
			subst[k] = v
		}
	}
	prevLit := c.activeLitSubst
	if len(fnLitSubst) > 0 {
		c.activeLitSubst = fnLitSubst
	} else {
		c.activeLitSubst = nil
	}
	defer func() { c.activeLitSubst = prevLit }()

	isAmbDecl := schema.IsAmbientNode(decl)
	if decl.Kind == ast.KindFunctionDeclaration {
		fd := decl.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			for i, tp := range fd.TypeParameters.Nodes {
				if i < len(typeArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = typeArgs[i]
				}
			}
		}
		baseName := fd.Name().Text()
		if ns := qualifiedDeclPrefix(decl); ns != "" {
			baseName = ns + "." + baseName
		}
		specName := baseName + "__" + suffix
		fnID := fmt.Sprintf("fn:%s:%s", sf.FileName(), specName)
		if isAmbDecl {
			fnID = fmt.Sprintf("extern:%s:%s", sf.FileName(), specName)
		}
		if _, exists := c.fnByID[fnID]; exists {
			c.monoFnCache[key] = fnID
			return fnID
		}
		c.monoFnCache[key] = fnID
		fDecs, _ := extractOwnedDecorators(c.check, decl)
		isGen := fd.AsteriskToken != nil
		hf := &schema.Function{
			ID:          fnID,
			Name:        specName,
			Kind:        "function",
			ModulePath:  sf.FileName(),
			IsGenerator: isGen,
			Markers:     extractFunctionMarkersForNode(c.check, decl, fDecs),
			FnMeta:      c.extractFunctionMeta(sf, decl, fDecs, isGen),
			Span:        schema.NodeSpan(sf, decl),
		}
		if isAmbDecl {
			hf.Effects = []string{"host_call"}
		}
		c.fnByID[fnID] = hf
		if !isAmbDecl {
			c.functions = append(c.functions, hf)
		}
		c.populateFuncHeader(sf, decl, hf, subst, mergedCheckSubst)
		if !isAmbDecl {
			c.fnDeclByID[fnID] = decl
			c.fnTypeSubst[fnID] = subst
			c.fnCheckSubst[fnID] = mergedCheckSubst
			if len(fnLitSubst) > 0 {
				c.fnLitSubst[fnID] = fnLitSubst
			}
			if fd.Type == nil {
				hf.ReturnType = "" // infer exact fixed-width return type from lowered body
				c.unannotatedFnIDs[fnID] = true
			}
			if !c.inferringPreScan {
				if hf.ReturnType == "" && c.preInferredRet[fnID] == "" {
					c.preInferAllReturnTypes()
				}
				c.lowerFunctionBody(sf, decl, hf, subst, mergedCheckSubst)
			}
		}
		return fnID
	}

	if decl.Kind == ast.KindMethodDeclaration && (ownerTD != nil || schema.HasStaticModifier(decl)) {
		md := decl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			for i, tp := range md.TypeParameters.Nodes {
				if i < len(typeArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = typeArgs[i]
				}
			}
		}
		baseMName, _ := schema.SafePropNameText(md.Name())
		baseMName = schema.ClassMemberKey(decl.Parent, baseMName)
		mname := baseMName + "__" + suffix
		prefix := "method"
		if schema.HasStaticModifier(decl) {
			prefix = "static"
		}
		if isAmbDecl {
			prefix = "extern"
		}
		ownerName := ""
		ownerID := ""
		if ownerTD != nil {
			ownerName = ownerTD.Name
			ownerID = ownerTD.ID
		} else if decl.Parent != nil && decl.Parent.Kind == ast.KindClassDeclaration {
			cd := decl.Parent.AsClassDeclaration()
			if cd.Name() != nil {
				ownerName = cd.Name().Text()
			} else {
				ownerName = "default"
			}
			if ns := qualifiedDeclPrefix(decl.Parent); ns != "" {
				ownerName = ns + "." + ownerName
			}
		}
		fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), ownerName, mname)
		if _, exists := c.fnByID[fnID]; exists {
			c.monoFnCache[key] = fnID
			return fnID
		}
		c.monoFnCache[key] = fnID
		mDecs, _ := extractOwnedDecorators(c.check, decl)
		mMarkers := extractFunctionMarkersForNode(c.check, decl, mDecs)
		isGen := md.AsteriskToken != nil
		hf := &schema.Function{
			ID:          fnID,
			Name:        ownerName + "#" + mname,
			Kind:        "method",
			ModulePath:  sf.FileName(),
			OwnerClass:  ownerID,
			IsGenerator: isGen,
			Markers:     mMarkers,
			FnMeta:      c.extractFunctionMeta(sf, decl, mDecs, isGen),
			Span:        schema.NodeSpan(sf, decl),
		}
		if isAmbDecl {
			hf.Effects = []string{"host_call"}
		}
		if !schema.HasStaticModifier(decl) {
			hf.Params = append(hf.Params, schema.Param{Name: "this", Type: ownerID, Span: schema.NodeSpan(sf, decl)})
		} else {
			hf.Kind = "static_method"
		}
		for i, p := range schema.RuntimeParamNodes(md.Parameters) {
			pd := p.AsParameterDeclaration()
			if pd.DotDotDotToken != nil && !isAmbDecl {
				c.addError("r01-unsupported-rest", "r01-parameters", "types",
					"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
			}
			pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, subst, mergedCheckSubst)
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = types.AddUndefinedUnion(pt)
			}
			pName := paramNameAt(pd, i)
			hf.Params = append(hf.Params, schema.Param{
				Name:     pName,
				Type:     pt,
				Optional: pd.QuestionToken != nil || pd.Initializer != nil,
				NoEscape: hasNoEscapeParamMarker(sf, decl, p, pName),
				Span:     schema.NodeSpan(sf, p),
			})
		}
		if md.Type != nil {
			hf.ReturnType = c.resolveTypeNode(md.Type, subst, 0)
		} else if !isAmbDecl {
			hf.ReturnType = "" // infer exact fixed-width return type from lowered body
		} else {
			hf.ReturnType = "void"
		}
		// Abstract generic methods (`abstract m<T>(x: T): R;`) register an abstract vtable slot
		// without emitting an empty concrete function body into `Program.Functions`.
		isAbstractMethod := !isAmbDecl && decl.ModifierFlags()&ast.ModifierFlagsAbstract != 0 && md.Body == nil
		if isAbstractMethod {
			c.monoFnCache[key] = ""
			if !schema.HasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
				var pTypes []string
				for i := 1; i < len(hf.Params); i++ {
					pTypes = append(pTypes, hf.Params[i].Type)
				}
				slotToUse := c.allocateRootVirtualGenericSlot(ownerTD, baseMName, mname, typeArgs, checkerSubst, forcedVtableSlot)
				vslot := c.ensureVirtualGenericMethodSlot(ownerTD, mname, "", nil, pTypes, hf.ReturnType, slotToUse, decl.QuestionToken() != nil)
				specKey := ownerTD.ID + "#" + mname
				if !c.monoVirtualSpecSeen[specKey] {
					c.monoVirtualSpecSeen[specKey] = true
					c.monoVirtualGenericSpecs = append(c.monoVirtualGenericSpecs, monoVirtualGenericSpec{
						baseTD:     ownerTD,
						methodName: baseMName,
						specMName:  mname,
						baseFnID:   "",
						paramTypes: pTypes,
						returnType: hf.ReturnType,
						vtableSlot: vslot,
						strArgs:    append([]string(nil), typeArgs...),
						chSubst:    checkerSubst,
					})
				}
				if !c.inferringPreScan {
					c.syncVirtualGenericOverrides()
				}
			}
			return ""
		}
		c.fnByID[fnID] = hf
		if !isAmbDecl {
			c.methodDeclByID[fnID] = decl
			c.fnTypeSubst[fnID] = subst
			c.fnCheckSubst[fnID] = mergedCheckSubst
			if len(fnLitSubst) > 0 {
				c.fnLitSubst[fnID] = fnLitSubst
			}
			if md.Type == nil {
				c.unannotatedFnIDs[fnID] = true
			}
			c.functions = append(c.functions, hf)
			if !schema.HasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
				var pTypes []string
				for i := 1; i < len(hf.Params); i++ {
					pTypes = append(pTypes, hf.Params[i].Type)
				}
				// Allocate any root ancestor generic method slot unconditionally (even during pre-scan)
				// so Base and all sibling/derived subclasses always share the exact same vtable slot!
				slotToUse := c.allocateRootVirtualGenericSlot(ownerTD, baseMName, mname, typeArgs, checkerSubst, forcedVtableSlot)
				vslot := c.ensureVirtualGenericMethodSlot(ownerTD, mname, fnID, hf, pTypes, hf.ReturnType, slotToUse, decl.QuestionToken() != nil)
				specKey := ownerTD.ID + "#" + mname
				if !c.monoVirtualSpecSeen[specKey] {
					c.monoVirtualSpecSeen[specKey] = true
					c.monoVirtualGenericSpecs = append(c.monoVirtualGenericSpecs, monoVirtualGenericSpec{
						baseTD:     ownerTD,
						methodName: baseMName,
						specMName:  mname,
						baseFnID:   fnID,
						paramTypes: pTypes,
						returnType: hf.ReturnType,
						vtableSlot: vslot,
						strArgs:    append([]string(nil), typeArgs...),
						chSubst:    checkerSubst,
					})
				}
			}
			if !c.inferringPreScan {
				if hf.ReturnType == "" && c.preInferredRet[fnID] == "" {
					c.preInferAllReturnTypes()
				}
				if md.Body != nil {
					c.lowerMethodBody(sf, decl, hf, subst, mergedCheckSubst)
				}
				if !schema.HasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
					c.ensureVirtualGenericMethodSlot(ownerTD, mname, fnID, hf, nil, hf.ReturnType, forcedVtableSlot, decl.QuestionToken() != nil)
					c.syncVirtualGenericOverrides()
				}
			}
		}
		return fnID
	}
	return ""
}
