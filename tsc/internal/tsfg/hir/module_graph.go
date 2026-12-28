// SPDX-License-Identifier: Apache-2.0
// User/ambient declaration indexing, capture pre-scanning, and declaration lowering orchestration.
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func isPackageDepModulePath(p string) bool {
	lower := strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	return strings.HasPrefix(lower, "/node_modules/") ||
		strings.Contains(lower, ":/node_modules/") ||
		strings.HasPrefix(lower, "/__tpkg__/") ||
		strings.Contains(lower, ":/__tpkg__/")
}

func (c *hirCompiler) indexAmbientStatements(stmts []*ast.Node, nsPrefix string) {
	qual := func(name string) string {
		if nsPrefix != "" {
			return nsPrefix + "." + name
		}
		return name
	}
	for _, st := range stmts {
		switch st.Kind {
		case ast.KindFunctionDeclaration:
			fd := st.AsFunctionDeclaration()
			if fd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name())); sym != nil {
					if prev, exists := c.ambientFuncDecls[sym]; exists && prev != st {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("ambient function overloads for '%s' are unsupported in tsfg; declare a single concrete signature", fd.Name().Text()), ast.GetSourceFileOfNode(st), st)
					} else {
						c.ambientFuncDecls[sym] = st
					}
				}
			}
		case ast.KindTypeAliasDeclaration:
			ta := st.AsTypeAliasDeclaration()
			if ta.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ta.Name())); sym != nil {
					c.typeAliases[sym] = st
				}
			}
		case ast.KindEnumDeclaration:
			ed := st.AsEnumDeclaration()
			if ed.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ed.Name())); sym != nil {
					c.enumDecls[sym] = st
				}
			}
		case ast.KindClassDeclaration:
			cd := st.AsClassDeclaration()
			if cd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name())); sym != nil {
					c.classDecls[sym] = st
					sf := ast.GetSourceFileOfNode(st)
					sfName := ""
					if sf != nil {
						sfName = sf.FileName()
					}
					qName := qual(cd.Name().Text())
					if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
						id := fmt.Sprintf("type:%s:%s", sfName, qName)
						if c.typeByID[id] == nil {
							td := &schema.TypeDecl{
								ID:            id,
								Name:          qName,
								Kind:          "class",
								ModulePath:    sfName,
								NumericTypeID: c.nextTypeID,
								Span:          schema.NodeSpan(sf, st),
							}
							c.nextTypeID++
							c.typeByID[id] = td
							c.typeBySym[sym] = td
							c.classDeclByTypeID[id] = st
							c.types = append(c.types, td)
						}
					} else if cd.Members != nil {
						// Hoist non-generic static methods, getters, and setters of generic ambient classes (`declare class GenNat<T> { static make(): i8; }`)!
						for _, m := range cd.Members.Nodes {
							if !schema.HasStaticModifier(m) || m.Name() == nil {
								continue
							}
							if m.Kind == ast.KindMethodDeclaration {
								md := m.AsMethodDeclaration()
								if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
									continue
								}
							} else if m.Kind != ast.KindGetAccessor && m.Kind != ast.KindSetAccessor {
								continue
							}
							if mname, ok := schema.SafePropNameText(m.Name()); ok {
								kind := "static_method"
								externTag := mname
								if m.Kind == ast.KindGetAccessor {
									kind = "static_getter"
									externTag = "get:" + mname
								} else if m.Kind == ast.KindSetAccessor {
									kind = "static_setter"
									externTag = "set:" + mname
								}
								fnID := fmt.Sprintf("extern:%s:%s#%s", sfName, qName, externTag)
								hf := &schema.Function{
									ID:         fnID,
									Name:       qName + "#" + mname,
									Kind:       kind,
									ModulePath: sfName,
									Effects:    []string{"host_call"},
									Span:       schema.NodeSpan(sf, m),
								}
								c.fnByID[fnID] = hf
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
									switch kind {
									case "static_getter":
										c.staticGetterBySym[mSym] = hf
									case "static_setter":
										c.staticSetterBySym[mSym] = hf
									default:
										c.fnBySym[mSym] = hf
									}
								}
							}
						}
					}
				}
			}
		case ast.KindInterfaceDeclaration:
			idDecl := st.AsInterfaceDeclaration()
			if idDecl.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name())); sym != nil {
					c.ifaceMergedDecls[sym] = append(c.ifaceMergedDecls[sym], st)
					if c.ifaceDecls[sym] != nil || c.classDecls[sym] != nil {
						continue
					}
					c.ifaceDecls[sym] = st
					if idDecl.TypeParameters == nil || len(idDecl.TypeParameters.Nodes) == 0 {
						sf := ast.GetSourceFileOfNode(st)
						sfName := ""
						if sf != nil {
							sfName = sf.FileName()
						}
						qName := qual(idDecl.Name().Text())
						id := fmt.Sprintf("iface:%s:%s", sfName, qName)
						if c.typeByID[id] == nil {
							td := &schema.TypeDecl{
								ID:            id,
								Name:          qName,
								Kind:          "interface",
								ModulePath:    sfName,
								NumericTypeID: c.nextTypeID,
								Span:          schema.NodeSpan(sf, st),
							}
							c.nextTypeID++
							c.typeByID[id] = td
							c.typeBySym[sym] = td
							c.classDeclByTypeID[id] = st
							c.types = append(c.types, td)
						}
					}
				}
			}
		case ast.KindVariableStatement:
			vs := st.AsVariableStatement()
			sf := ast.GetSourceFileOfNode(st)
			sfName := ""
			if sf != nil {
				sfName = sf.FileName()
			}
			isMut := vs.DeclarationList.Flags&ast.NodeFlagsConst == 0
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name())); sym != nil {
						qName := qual(vd.Name().Text())
						gID := fmt.Sprintf("extern:%s:%s", sfName, qName)
						g := &schema.Global{
							ID:         gID,
							Name:       qName,
							ModulePath: sfName,
							SlotIndex:  len(c.globals),
							Mutable:    isMut,
							Exported:   hasExportModifier(st),
							Span:       schema.NodeSpan(sf, d),
						}
						c.globalDecls[sym] = g
						c.globalByID[gID] = g
						c.globalDeclByID[gID] = d
						c.globals = append(c.globals, g)
					}
				}
			}
		case ast.KindModuleDeclaration:
			md := st.AsModuleDeclaration()
			if bodyStmts, sub := unwrapModuleBody(md, nsPrefix); bodyStmts != nil {
				c.indexAmbientStatements(bodyStmts, sub)
			}
		}
	}
}

func (c *hirCompiler) indexUserDeclarations() {
	// Index ambient .d.ts declarations (e.g. .tpkg package headers) so calls preserve exact fixed-width scalars!
	for _, sf := range c.allNonPrelude {
		if strings.HasSuffix(strings.ToLower(sf.FileName()), ".d.ts") && sf.Statements != nil {
			c.indexAmbientStatements(sf.Statements.Nodes, "")
		}
	}
	for _, sf := range c.userFiles {
		mod := &schema.Module{
			Path:     sf.FileName(),
			Exports:  map[string]string{},
			InitFnID: fmt.Sprintf("init:%s", sf.FileName()),
		}
		c.modules = append(c.modules, mod)
		c.moduleByPth[sf.FileName()] = mod

		c.indexStatements(sf, sf.Statements.Nodes, "")
	}
	c.validateMergedInterfaceOverloads()
}

func (c *hirCompiler) validateMergedInterfaceOverloads() {
	// Reject declaration merging onto prelude builtin interfaces/classes (including script-level & `declare global` augmentations).
	reportedAugment := map[*ast.Node]bool{}
	var scanPreludeAugment func(sf *ast.SourceFile, n *ast.Node)
	scanPreludeAugment = func(sf *ast.SourceFile, n *ast.Node) {
		if n == nil {
			return
		}
		if (n.Kind == ast.KindInterfaceDeclaration || n.Kind == ast.KindClassDeclaration) && n.Name() != nil && !reportedAugment[n] {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(n.Name())); sym != nil && len(sym.Declarations) > 1 {
				hasPrelude := false
				hasUser := false
				for _, d := range sym.Declarations {
					if d == nil {
						continue
					}
					if dsf := ast.GetSourceFileOfNode(d); dsf != nil {
						if prelude.IsPath(dsf.FileName()) {
							hasPrelude = true
						} else {
							hasUser = true
						}
					}
				}
				if hasPrelude && hasUser {
					reportedAugment[n] = true
					c.addError("r01-forbid-builtin-augment", "r01-dynamic", "types",
						fmt.Sprintf("declaration merging onto prelude builtin '%s' is forbidden in tsfg", sym.Name), sf, n)
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			scanPreludeAugment(sf, ch)
			return false
		})
	}
	for _, sf := range c.allNonPrelude {
		if sf != nil {
			scanPreludeAugment(sf, sf.AsNode())
		}
	}
	for sym, clsDecl := range c.classDecls {
		if decls := c.ifaceMergedDecls[sym]; len(decls) > 0 {
			name := ""
			if cd := clsDecl.AsClassDeclaration(); cd != nil && cd.Name() != nil {
				name = cd.Name().Text()
			}
			c.addError("r01-unsupported-class-interface-merge", "r01-classes", "types",
				fmt.Sprintf("declaration merging between class and interface '%s' is unsupported in tsfg; declare all members on the class or use 'implements'", name),
				ast.GetSourceFileOfNode(decls[0]), decls[0])
		}
	}
	for _, decls := range c.ifaceMergedDecls {
		if len(decls) <= 1 {
			continue
		}
		seenMethods := map[string]bool{}
		seenCallSigs := 0
		seenConstructSigs := 0
		for _, declStmt := range decls {
			idDecl := declStmt.AsInterfaceDeclaration()
			if idDecl == nil || idDecl.Members == nil {
				continue
			}
			curSF := ast.GetSourceFileOfNode(declStmt)
			ifaceName := ""
			if idDecl.Name() != nil {
				ifaceName = idDecl.Name().Text()
			}
			for _, member := range idDecl.Members.Nodes {
				switch member.Kind {
				case ast.KindMethodSignature:
					if mname, ok := schema.SafePropNameText(member.AsMethodSignatureDeclaration().Name()); ok {
						if seenMethods[mname] {
							c.addError("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("overloaded method signature '%s' on merged interface '%s' is unsupported in tsfg", mname, ifaceName), curSF, member)
						}
						seenMethods[mname] = true
					}
				case ast.KindCallSignature:
					seenCallSigs++
					if seenCallSigs > 1 {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("overloaded call signatures on merged interface '%s' are unsupported in tsfg", ifaceName), curSF, member)
					}
				case ast.KindConstructSignature:
					seenConstructSigs++
					if seenConstructSigs > 1 {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("overloaded construct signatures on merged interface '%s' are unsupported in tsfg", ifaceName), curSF, member)
					}
				}
			}
		}
	}
}

func (c *hirCompiler) indexStatements(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(stmt.Name()))
			if sym != nil {
				c.typeAliases[sym] = stmt
			}
		case ast.KindEnumDeclaration:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(stmt.Name()))
			if sym != nil {
				c.enumDecls[sym] = stmt
			}
			// Pre-register any computed (non-constant) enum members as module globals so forward reads resolve exact types!
			if !schema.IsAmbientNode(stmt) {
				ed := stmt.AsEnumDeclaration()
				if ed.Members != nil && ed.Name() != nil {
					enumName := ed.Name().Text()
					if nsPrefix != "" {
						enumName = nsPrefix + "." + enumName
					}
					for _, m := range ed.Members.Nodes {
						if m.Kind != ast.KindEnumMember {
							continue
						}
						em := m.AsEnumMember()
						if em.Initializer == nil || em.Name() == nil || c.check.GetConstantValue(m) != nil {
							continue
						}
						mName, ok := schema.SafePropNameText(em.Name())
						if !ok {
							continue
						}
						mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(em.Name()))
						if mSym == nil {
							continue
						}
						gName := "$enum_" + enumName + "_" + mName
						gID := fmt.Sprintf("global:%s:%s", sf.FileName(), gName)
						if _, exists := c.globalByID[gID]; !exists {
							g := &schema.Global{
								ID:         gID,
								Name:       gName,
								ModulePath: sf.FileName(),
								SlotIndex:  len(c.globals),
								Type:       "",
								Mutable:    false,
								Exported:   false,
								Span:       schema.NodeSpan(sf, m),
							}
							c.globalByID[gID] = g
							c.globalDeclByID[gID] = m
							c.globalDecls[mSym] = g
							c.globals = append(c.globals, g)
						}
					}
				}
			}
		case ast.KindModuleDeclaration:
			md := stmt.AsModuleDeclaration()
			if bodyStmts, subPrefix := unwrapModuleBody(md, nsPrefix); bodyStmts != nil {
				if schema.IsAmbientNode(stmt) {
					c.indexAmbientStatements(bodyStmts, subPrefix)
				} else {
					c.indexStatements(sf, bodyStmts, subPrefix)
				}
			}
		case ast.KindClassDeclaration:
			if schema.IsAmbientNode(stmt) {
				c.indexAmbientStatements([]*ast.Node{stmt}, nsPrefix)
				continue
			}
			cd := stmt.AsClassDeclaration()
			var sym *ast.Symbol
			name := ""
			if cd.Name() != nil {
				sym = c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
				name = cd.Name().Text()
			} else if schema.HasDefaultModifier(stmt) {
				sym = c.resolveSymbol(stmt.Symbol())
				name = "default"
			} else {
				continue
			}
			if sym != nil {
				c.classDecls[sym] = stmt
			}
			decs, _ := c.validateNodeDecorators(sf, stmt, "class")
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if hasDecorator(decs, "abi") {
					c.addError("r04-abi-generic-forbidden", "r01-generics", "types",
						fmt.Sprintf("@abi cannot decorate generic class '%s'; native ABI requires monomorphic layouts", name), sf, stmt)
				}
				fullName := name
				if nsPrefix != "" {
					fullName = nsPrefix + "." + name
				}
				if cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						c.validateNodeDecorators(sf, m, "member")
						// Hoist generic class static fields ONCE as unmangled globals shared across all monomorphizations!
						if m.Kind == ast.KindPropertyDeclaration && schema.HasStaticModifier(m) {
							pd := m.AsPropertyDeclaration()
							if fname, ok := schema.SafePropNameText(pd.Name()); ok {
								gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), fullName, fname)
								g := &schema.Global{
									ID:         gID,
									Name:       fullName + "." + fname,
									ModulePath: sf.FileName(),
									SlotIndex:  len(c.globals),
									Mutable:    !schema.HasReadonlyModifier(m),
									Span:       schema.NodeSpan(sf, m),
								}
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
									c.globalDecls[mSym] = g
								}
								c.globalByID[gID] = g
								c.globalDeclByID[gID] = m
								c.globals = append(c.globals, g)
							}
						} else if (m.Kind == ast.KindMethodDeclaration || m.Kind == ast.KindGetAccessor || m.Kind == ast.KindSetAccessor) && schema.HasStaticModifier(m) {
							// Hoist non-generic static methods, getters, and setters of generic classes ONCE (`GenBox.make()`, `GenBox.s`)!
							if m.Kind == ast.KindMethodDeclaration {
								md := m.AsMethodDeclaration()
								if md.Body == nil || md.Name() == nil || (md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0) {
									continue
								}
							} else if m.Body() == nil || m.Name() == nil {
								continue
							}
							if mname, ok := schema.SafePropNameText(m.Name()); ok {
								prefix := "static"
								kind := "static_method"
								if m.Kind == ast.KindGetAccessor {
									prefix = "static_get"
									kind = "static_getter"
								} else if m.Kind == ast.KindSetAccessor {
									prefix = "static_set"
									kind = "static_setter"
								}
								fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), fullName, mname)
								var markers []string
								if kind == "static_method" {
									mDecs, _ := extractOwnedDecorators(c.check, m)
									markers = extractFunctionMarkersForNode(c.check, m, mDecs)
								}
								hf := &schema.Function{
									ID:         fnID,
									Name:       fullName + "#" + mname,
									Kind:       kind,
									ModulePath: sf.FileName(),
									Markers:    markers,
									Span:       schema.NodeSpan(sf, m),
								}
								c.fnByID[fnID] = hf
								c.methodDeclByID[fnID] = m
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
									switch kind {
									case "static_getter":
										c.staticGetterBySym[mSym] = hf
									case "static_setter":
										c.staticSetterBySym[mSym] = hf
									default:
										c.fnBySym[mSym] = hf
									}
								}
								c.functions = append(c.functions, hf)
							}
						}
					}
				}
				continue // instance layouts & methods are monomorphized on demand
			}
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			kind := "class"
			if hasDecorator(decs, "value") {
				kind = "value"
			} else if hasDecorator(decs, "component") {
				kind = "component"
			}
			id := fmt.Sprintf("type:%s:%s", sf.FileName(), name)
			td := &schema.TypeDecl{
				ID:            id,
				Name:          name,
				Kind:          kind,
				ModulePath:    sf.FileName(),
				NumericTypeID: c.nextTypeID,
				IsAbi:         hasDecorator(decs, "abi"),
				Span:          schema.NodeSpan(sf, stmt),
			}
			c.nextTypeID++
			c.typeByID[id] = td
			c.classDeclByTypeID[id] = stmt
			if sym != nil {
				c.typeBySym[sym] = td
			}
			if cd.Name() == nil {
				c.anonClassByNode[stmt] = td
			}
			c.types = append(c.types, td)
			// Pre-index static class fields so forward static field references (`class A { x = B.v; }`) resolve on demand!
			if cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m.Kind == ast.KindPropertyDeclaration && schema.HasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if fname, ok := schema.SafePropNameText(pd.Name()); ok {
							gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), td.Name, fname)
							g := &schema.Global{
								ID:         gID,
								Name:       td.Name + "." + fname,
								ModulePath: sf.FileName(),
								SlotIndex:  len(c.globals),
								Mutable:    !schema.HasReadonlyModifier(m),
								Span:       schema.NodeSpan(sf, m),
							}
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
								c.globalDecls[mSym] = g
							}
							c.globalByID[gID] = g
							c.globalDeclByID[gID] = m
							c.globals = append(c.globals, g)
						}
					}
				}
			}
		case ast.KindInterfaceDeclaration:
			idDecl := stmt.AsInterfaceDeclaration()
			if idDecl.Name() == nil {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name()))
			if sym == nil {
				continue
			}
			c.ifaceMergedDecls[sym] = append(c.ifaceMergedDecls[sym], stmt)
			if c.ifaceDecls[sym] != nil || c.classDecls[sym] != nil {
				continue
			}
			c.ifaceDecls[sym] = stmt
			if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
				continue
			}
			name := idDecl.Name().Text()
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			id := fmt.Sprintf("iface:%s:%s", sf.FileName(), name)
			td := &schema.TypeDecl{
				ID:            id,
				Name:          name,
				Kind:          "interface",
				ModulePath:    sf.FileName(),
				NumericTypeID: c.nextTypeID,
				Span:          schema.NodeSpan(sf, stmt),
			}
			c.nextTypeID++
			c.typeByID[id] = td
			c.classDeclByTypeID[id] = stmt
			c.typeBySym[sym] = td
			c.types = append(c.types, td)
		case ast.KindFunctionDeclaration:
			fd := stmt.AsFunctionDeclaration()
			if fd.Body == nil {
				if schema.IsAmbientNode(stmt) && fd.Name() != nil {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name())); sym != nil {
						if prev, exists := c.ambientFuncDecls[sym]; exists && prev != stmt {
							c.addError("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("ambient function overloads for '%s' are unsupported in tsfg; declare a single concrete signature", fd.Name().Text()), sf, stmt)
						} else {
							c.ambientFuncDecls[sym] = stmt
						}
					}
				}
				continue // overload signature or ambient decl
			}
			var sym *ast.Symbol
			name := ""
			if fd.Name() != nil {
				sym = c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				name = fd.Name().Text()
			} else if schema.HasDefaultModifier(stmt) {
				sym = c.resolveSymbol(stmt.Symbol())
				name = "default"
			} else {
				continue
			}
			if sym != nil {
				c.funcDecls[sym] = stmt
			}
			decs, _ := c.validateNodeDecorators(sf, stmt, "function")
			if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
				if hasDecorator(decs, "system") {
					c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
						fmt.Sprintf("@system cannot decorate generic function '%s'", name), sf, stmt)
				}
				if hasDecorator(decs, "gpu_kernel") {
					c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
						fmt.Sprintf("@gpu_kernel cannot decorate generic function '%s'", name), sf, stmt)
				}
				if hasDecorator(decs, "abi") {
					c.addError("r04-abi-generic-forbidden", "r01-generics", "types",
						fmt.Sprintf("@abi cannot decorate generic function '%s'; native ABI requires monomorphic signatures", name), sf, stmt)
				}
				continue // monomorphized on demand
			}
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			fnID := fmt.Sprintf("fn:%s:%s", sf.FileName(), name)
			kind := "function"
			if isEcsSystemDecoratorSet(decs) {
				kind = "ecs_system"
			} else if hasDecorator(decs, "gpu_kernel") {
				kind = "gpu_kernel"
			}
			isGen := fd.AsteriskToken != nil
			hf := &schema.Function{
				ID:          fnID,
				Name:        name,
				Kind:        kind,
				ModulePath:  sf.FileName(),
				Exported:    hasExportModifier(stmt) && nsPrefix == "" && !isPackageDepModulePath(sf.FileName()),
				IsAbi:       hasDecorator(decs, "abi"),
				IsGenerator: isGen,
				Markers:     extractFunctionMarkersForNode(c.check, stmt, decs),
				FnMeta:      c.extractFunctionMeta(sf, stmt, decs, isGen),
				Span:        schema.NodeSpan(sf, stmt),
			}
			c.fnByID[fnID] = hf
			c.fnDeclByID[fnID] = stmt
			if sym != nil {
				c.fnBySym[sym] = hf
			}
			if fd.Name() == nil {
				c.anonFnByNode[stmt] = hf
			}
			c.functions = append(c.functions, hf)
		case ast.KindExportAssignment:
			// Pre-index `export default <expr>` BEFORE lowering any module so alphabetical import order (a.ts -> z.ts) always resolves!
			ea := stmt.AsExportAssignment()
			if ea.Expression != nil && nsPrefix == "" {
				gID := fmt.Sprintf("global:%s:default", sf.FileName())
				g := &schema.Global{
					ID:         gID,
					Name:       "default",
					ModulePath: sf.FileName(),
					SlotIndex:  len(c.globals),
					Mutable:    false,
					Exported:   !isPackageDepModulePath(sf.FileName()),
					Span:       schema.NodeSpan(sf, stmt),
				}
				if eaSym := c.resolveSymbol(stmt.Symbol()); eaSym != nil {
					c.globalDecls[eaSym] = g
				}
				c.globalByID[gID] = g
				c.globalDeclByID[gID] = stmt
				c.exportAssignByNode[stmt] = g
				c.globals = append(c.globals, g)
			}
		case ast.KindVariableStatement:
			if schema.IsAmbientNode(stmt) {
				c.indexAmbientStatements([]*ast.Node{stmt}, nsPrefix)
				continue
			}
			vs := stmt.AsVariableStatement()
			isExport := hasExportModifier(stmt) && nsPrefix == "" && !isPackageDepModulePath(sf.FileName())
			isMut := vs.DeclarationList.Flags&ast.NodeFlagsConst == 0
			var registerGlobalPat func(pat *ast.Node, declNode *ast.Node)
			registerGlobalPat = func(pat *ast.Node, declNode *ast.Node) {
				if pat == nil {
					return
				}
				switch pat.Kind {
				case ast.KindIdentifier:
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
					if sym == nil {
						return
					}
					name := pat.Text()
					if nsPrefix != "" {
						name = nsPrefix + "." + name
					}
					gID := fmt.Sprintf("global:%s:%s", sf.FileName(), name)
					g := &schema.Global{
						ID:         gID,
						Name:       name,
						ModulePath: sf.FileName(),
						SlotIndex:  len(c.globals),
						Mutable:    isMut,
						Exported:   isExport,
						Span:       schema.NodeSpan(sf, pat),
					}
					c.globalDecls[sym] = g
					c.globalByID[gID] = g
					c.globalDeclByID[gID] = declNode
					c.globals = append(c.globals, g)
				case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
					for _, el := range pat.AsBindingPattern().Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							registerGlobalPat(el.AsBindingElement().Name(), declNode)
						}
					}
				}
			}
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				registerGlobalPat(vd.Name(), d)
			}
		}
	}
}

// prescanAllCaptures performs a whole-program AST + Symbol pre-pass before lowering any body.
// Every binding (parameter, const/let, for/for_of loop var, catch var, destructured binding)
// referenced from a lexically nested function/arrow/function-expression is marked captured by *ast.Symbol!
func (c *hirCompiler) prescanAllCaptures() {
	declOwner := map[*ast.Symbol]*ast.Node{}
	declLoop := map[*ast.Symbol]*ast.Node{}
	declNodeOwner := map[*ast.Node]*ast.Node{}
	declNodeLoop := map[*ast.Node]*ast.Node{}

	isFnBoundary := func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			return true
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			return !c.isWithScratchInlineCallback(n)
		}
		return false
	}

	var registerBinding func(nameNode *ast.Node, fnOwner *ast.Node, loopOwner *ast.Node)
	registerBinding = func(nameNode *ast.Node, fnOwner *ast.Node, loopOwner *ast.Node) {
		if nameNode == nil {
			return
		}
		switch nameNode.Kind {
		case ast.KindIdentifier:
			if nameNode.Parent != nil {
				declNodeOwner[nameNode.Parent] = fnOwner
				if loopOwner != nil {
					declNodeLoop[nameNode.Parent] = loopOwner
				}
			}
			declNodeOwner[nameNode] = fnOwner
			if loopOwner != nil {
				declNodeLoop[nameNode] = loopOwner
			}
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode)); sym != nil {
				if fnOwner != nil && fnOwner.Kind == ast.KindSourceFile {
					if _, isGlobal := c.globalDecls[sym]; isGlobal {
						return
					}
				}
				declOwner[sym] = fnOwner
				if loopOwner != nil {
					declLoop[sym] = loopOwner
				}
				if sym.ValueDeclaration != nil {
					declNodeOwner[sym.ValueDeclaration] = fnOwner
					if loopOwner != nil {
						declNodeLoop[sym.ValueDeclaration] = loopOwner
					}
				}
			}
		case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
			for _, el := range nameNode.AsBindingPattern().Elements.Nodes {
				if el.Kind == ast.KindBindingElement {
					registerBinding(el.AsBindingElement().Name(), fnOwner, loopOwner)
				}
			}
		}
	}

	// Pass 1: record owning function boundary (and enclosing for/for_of loop) for every local/param symbol.
	var collectDecls func(n *ast.Node, curFn *ast.Node)
	collectDecls = func(n *ast.Node, curFn *ast.Node) {
		if n == nil {
			return
		}
		nextFn := curFn
		if isFnBoundary(n) {
			if n.Kind == ast.KindFunctionDeclaration && curFn != nil && curFn.Kind != ast.KindSourceFile {
				if fdName := n.AsFunctionDeclaration().Name(); fdName != nil {
					registerBinding(fdName, curFn, nil)
				}
			}
			nextFn = n
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				for _, p := range schema.RuntimeParamNodes(n.AsFunctionDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindFunctionExpression:
				if feName := n.AsFunctionExpression().Name(); feName != nil {
					registerBinding(feName, nextFn, nil)
				}
				for _, p := range schema.RuntimeParamNodes(n.AsFunctionExpression().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindArrowFunction:
				for _, p := range schema.RuntimeParamNodes(n.AsArrowFunction().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindMethodDeclaration:
				for _, p := range schema.RuntimeParamNodes(n.AsMethodDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindConstructor:
				for _, p := range schema.RuntimeParamNodes(n.AsConstructorDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindSetAccessor:
				for _, p := range schema.RuntimeParamNodes(n.AsSetAccessorDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			}
		} else if curFn != nil {
			switch n.Kind {
			case ast.KindVariableDeclaration:
				var loopOwner *ast.Node
				if n.Parent != nil && n.Parent.Kind == ast.KindVariableDeclarationList && n.Parent.Parent != nil {
					pp := n.Parent.Parent
					if pp.Kind == ast.KindForStatement && pp.AsForStatement().Initializer == n.Parent {
						loopOwner = pp
					} else if pp.Kind == ast.KindForOfStatement && pp.AsForInOrOfStatement().Initializer == n.Parent {
						loopOwner = pp
					}
				}
				registerBinding(n.AsVariableDeclaration().Name(), curFn, loopOwner)
			case ast.KindParameter:
				registerBinding(n.AsParameterDeclaration().Name(), curFn, nil)
			case ast.KindCatchClause:
				if vd := n.AsCatchClause().VariableDeclaration; vd != nil {
					registerBinding(vd.AsVariableDeclaration().Name(), curFn, nil)
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			collectDecls(ch, nextFn)
			return false
		})
	}
	for _, sf := range c.userFiles {
		collectDecls(sf.AsNode(), sf.AsNode())
	}

	// Pass 2: detect every identifier reference AND arrow-function `this`/`super` reference crossing a function boundary.
	var scanRefs func(n *ast.Node, curFn *ast.Node, fnStack []*ast.Node)
	scanRefs = func(n *ast.Node, curFn *ast.Node, fnStack []*ast.Node) {
		if n == nil {
			return
		}
		nextFn := curFn
		nextStack := fnStack
		if isFnBoundary(n) {
			nextFn = n
			nextStack = append(fnStack, n)
		}
		if (n.Kind == ast.KindThisKeyword || n.Kind == ast.KindSuperKeyword) && nextFn != nil && nextFn.Kind == ast.KindArrowFunction {
			// Walk back up enclosing functions to find the nearest non-arrow instance method/ctor/accessor owning `this`.
			for i := len(nextStack) - 2; i >= 0; i-- {
				anc := nextStack[i]
				if anc.Kind != ast.KindArrowFunction {
					if (anc.Kind == ast.KindMethodDeclaration || anc.Kind == ast.KindConstructor || anc.Kind == ast.KindGetAccessor || anc.Kind == ast.KindSetAccessor) && !schema.HasStaticModifier(anc) {
						c.thisCapturedFns[anc] = true
						c.fnNeedsEnv[anc] = true
					}
					break
				}
			}
		}
		if n.Kind == ast.KindIdentifier && nextFn != nil {
			// Skip property access RHS names (`obj.prop`) and nested FunctionDeclaration/FunctionExpression own name header.
			isPropName := n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression && n.Parent.AsPropertyAccessExpression().Name() == n
			isFnDeclName := n.Parent != nil && n.Parent.Kind == ast.KindFunctionDeclaration && n.Parent.AsFunctionDeclaration().Name() == n
			isFnExprName := n.Parent != nil && n.Parent.Kind == ast.KindFunctionExpression && n.Parent.AsFunctionExpression().Name() == n
			if !isPropName && !isFnDeclName && !isFnExprName {
				var sym *ast.Symbol
				if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
					// Shorthand `{ x }`: resolve lexical value binding symbol, NOT object property symbol!
					sym = c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(n.Parent))
				} else {
					sym = c.resolveSymbol(c.check.GetSymbolAtLocation(n))
				}
				if sym != nil {
					ownerFn := declOwner[sym]
					var lp *ast.Node
					if ownerFn != nil {
						lp = declLoop[sym]
					} else if sym.ValueDeclaration != nil {
						ownerFn = declNodeOwner[sym.ValueDeclaration]
						lp = declNodeLoop[sym.ValueDeclaration]
					}
					if ownerFn != nil && ownerFn != nextFn {
						c.capturedSyms[sym] = true
						if sym.ValueDeclaration != nil {
							c.capturedDecls[sym.ValueDeclaration] = true
						}
						c.fnNeedsEnv[ownerFn] = true
						if lp != nil {
							c.loopFreshEnvs[lp] = true
						}
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			scanRefs(ch, nextFn, nextStack)
			return false
		})
	}
	for _, sf := range c.userFiles {
		scanRefs(sf.AsNode(), sf.AsNode(), []*ast.Node{sf.AsNode()})
	}
}

func (c *hirCompiler) lowerAllDeclarations() {
	// Pass 0: Detect circular class inheritance across ALL class declarations (generic and non-generic)
	// BEFORE Pass 1b triggers generic monomorphization on parameter/return types.
	c.checkAllClassHeritageCycles()
	// Pass 1a: Resolve interface headers across ALL non-prelude files (including user `.d.ts` interfaces!).
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", true)
		}
	}
	// Pass 1b: Resolve ALL top-level & generic-class static function headers (including ambient `.d.ts` generic statics!)
	// BEFORE class field initializers so unannotated class fields see full function params/returns!
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateFuncHeadersOnly(sf, sf.Statements.Nodes, "")
		}
	}
	// Pass 1c: Resolve concrete class headers (including ambient `.d.ts` `declare class` headers!).
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", false)
		}
	}
	c.validateEcsV4AccumulatePostPass()
	// Pass 2: Populate explicitly typed globals across ALL non-prelude files (including `.d.ts` ambient globals), then inferred globals!
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", true)
		}
	}
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", false)
		}
	}
	// Pass 2.5: Global fixed-point return-type pre-inference across ALL unannotated functions & methods
	// (handles mutual recursion across functions, methods, and modules BEFORE any body lowering starts!).
	c.preInferAllReturnTypes()
	orderedUserFiles := make([]*ast.SourceFile, 0, len(c.userFiles))
	if rootSF := lookupFileMap(c.fileByPath, c.rootPath); rootSF != nil && !strings.HasSuffix(strings.ToLower(rootSF.FileName()), ".d.ts") {
		orderedUserFiles = append(orderedUserFiles, rootSF)
	}
	for _, sf := range c.userFiles {
		if !sameVirtualPath(sf.FileName(), c.rootPath) {
			orderedUserFiles = append(orderedUserFiles, sf)
		}
	}
	// Pass 3: Lower all concrete class constructors, methods, getters, setters, and static methods (rootFile first).
	for _, sf := range orderedUserFiles {
		if c.syntaxBrokenFiles[sf.FileName()] {
			continue
		}
		c.lowerClassBodies(sf, sf.Statements.Nodes, "")
	}
	// Pass 3b: Validate fixed-width scalar compatibility for `implements` interfaces AND `extends` base overrides.
	for _, td := range c.types {
		if td.Kind != "class" && td.Kind != "value" && td.Kind != "component" {
			continue
		}
		if c.syntaxBrokenFiles[td.ModulePath] {
			continue
		}
		sf := lookupFileMap(c.fileByPath, td.ModulePath)
		if sf == nil {
			continue
		}
		if td.BaseClass != "" {
			c.checkScalarCompat(td.BaseClass, td.ID, sf, sf.AsNode())
		}
		for _, ifaceID := range td.Implements {
			c.checkScalarCompat(ifaceID, td.ID, sf, sf.AsNode())
		}
	}
	// Pass 4: Lower all top-level function bodies and module initializers (rootFile first, including top-level statements & export default).
	for _, sf := range orderedUserFiles {
		if c.syntaxBrokenFiles[sf.FileName()] {
			continue
		}
		c.lowerModuleFunctionsAndInit(sf)
	}
	// Pass 5: Drain any monomorphized classes or functions discovered during pre-scan that were deferred.
	for {
		progressed := false
		for len(c.pendingMonoClasses) > 0 {
			mc := c.pendingMonoClasses[0]
			c.pendingMonoClasses = c.pendingMonoClasses[1:]
			if mc.sf != nil && c.syntaxBrokenFiles[mc.sf.FileName()] {
				continue
			}
			c.preInferAllReturnTypes()
			c.lowerSingleClassBody(mc.sf, mc.decl, mc.td, mc.subst, mc.chkSubst)
			if mc.td.BaseClass != "" {
				c.checkScalarCompat(mc.td.BaseClass, mc.td.ID, mc.sf, mc.decl)
			}
			for _, ifaceID := range mc.td.Implements {
				c.checkScalarCompat(ifaceID, mc.td.ID, mc.sf, mc.decl)
			}
			progressed = true
		}
		for i := 0; i < len(c.functions); i++ {
			hf := c.functions[i]
			if hf == nil || c.fnBuilds[hf.ID] != nil || strings.HasPrefix(hf.ID, "extern:") || c.syntaxBrokenFiles[hf.ModulePath] {
				continue
			}
			if decl, ok := c.fnDeclByID[hf.ID]; ok && decl != nil {
				declSF := ast.GetSourceFileOfNode(decl)
				if !c.isNodeSyntaxClean(declSF, decl) {
					continue
				}
				c.preInferAllReturnTypes()
				c.lowerFunctionBody(declSF, decl, hf, c.fnTypeSubst[hf.ID], c.fnCheckSubst[hf.ID])
				if c.fnBuilds[hf.ID] != nil {
					progressed = true
				}
			} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok && mDecl != nil {
				mSF := ast.GetSourceFileOfNode(mDecl)
				if !c.isNodeSyntaxClean(mSF, mDecl) {
					continue
				}
				tSubst := c.fnTypeSubst[hf.ID]
				if tSubst == nil {
					tSubst = c.classTypeSubst[hf.OwnerClass]
				}
				chSubst := c.fnCheckSubst[hf.ID]
				if chSubst == nil {
					chSubst = c.classCheckSubst[hf.OwnerClass]
				}
				c.preInferAllReturnTypes()
				c.lowerMethodBody(mSF, mDecl, hf, tSubst, chSubst)
				if c.fnBuilds[hf.ID] != nil {
					progressed = true
				}
			}
		}
		if c.syncVirtualGenericOverrides() {
			progressed = true
		}
		if !progressed {
			break
		}
	}
}
