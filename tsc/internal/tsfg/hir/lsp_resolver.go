// SPDX-License-Identifier: Apache-2.0
// Lightweight HIR resolver session and generic template inference for LSP queries.
package hir

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// newLspHirResolver creates a read-only hirCompiler sharing the caller's Program, fileMap, and Checker
// with diagnostics suppressed, so LSP hover, completion, signatureHelp, and documentSymbol share the
// exact same canonical HIR type-resolution and expression-inference core as the compiler.
func newLspHirResolver(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, check *checker.Checker, files []schema.InputFile, rootPath string, lowerBodies bool) *hirCompiler {
	if prog == nil || check == nil {
		return nil
	}
	c := newHirCompiler(ctx, prog, fileMap, schema.Request{RootFile: rootPath, Files: files}, rootPath, true)
	c.setCheck(check)
	for _, sf := range c.allNonPrelude {
		if synDs := prog.GetSyntacticDiagnostics(ctx, sf); len(synDs) > 0 {
			c.synDiagsByFile[sf.FileName()] = synDs
		}
	}
	c.runSpeculative(func() {
		c.indexUserDeclarations()
		if lowerBodies {
			c.prescanAllCaptures()
			c.lowerAllDeclarations()
			return
		}
		c.checkAllClassHeritageCycles()
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", true)
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateFuncHeadersOnly(sf, sf.Statements.Nodes, "")
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", false)
			}
		}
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
		c.preInferAllReturnTypes()
	})
	return c
}

func (c *hirCompiler) lspBuildLexicalScope(sf *ast.SourceFile, anchor *ast.Node) *hirScope {
	fb := &hirFnBuild{
		file:      sf,
		typeSubst: map[string]string{},
		effects:   map[string]bool{},
		directCalls: map[string]bool{},
	}
	// Collect lexical ancestors outermost -> innermost so inner declarations shadow outer ones.
	var ancestors []*ast.Node
	for cur := anchor; cur != nil; cur = cur.Parent {
		ancestors = append(ancestors, cur)
	}
	slices.Reverse(ancestors)

	scope := newHirScope(nil, fb, false)
	anchorPos := 0
	if anchor != nil {
		anchorPos = anchor.Pos()
	}

	var declareBinding func(nameNode *ast.Node, typ string)
	declareBinding = func(nameNode *ast.Node, typ string) {
		if nameNode == nil || typ == "" {
			return
		}
		switch nameNode.Kind {
		case ast.KindIdentifier:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode))
			scope.declare(sym, nameNode.Text(), typ, true)
		case ast.KindArrayBindingPattern:
			cleanT := types.RemoveNullishUnion(typ)
			elems, _, _ := types.ParseTupleOrEmpty(cleanT)
			elemT, _ := types.ExtractIndexableElem(cleanT)
			abp := nameNode.AsBindingPattern()
			if abp.Elements != nil {
				for idx, el := range abp.Elements.Nodes {
					if el.Kind != ast.KindBindingElement {
						continue
					}
					be := el.AsBindingElement()
					et := elemT
					if idx < len(elems) {
						et = elems[idx]
					}
					if be.Initializer != nil {
						if et != "" && et != "unknown" {
							et = removeUndefinedUnion(et)
						} else {
							et = c.inferExprHirType(be.Initializer, scope)
						}
					}
					if et != "" && et != "unknown" && be.Name() != nil {
						declareBinding(be.Name(), et)
					}
				}
			}
		case ast.KindObjectBindingPattern:
			cleanT := types.RemoveNullishUnion(typ)
			obp := nameNode.AsBindingPattern()
			if obp.Elements != nil {
				for _, el := range obp.Elements.Nodes {
					if el.Kind != ast.KindBindingElement {
						continue
					}
					be := el.AsBindingElement()
					propName := ""
					if be.PropertyName != nil {
						propName, _ = schema.SafePropNameText(be.PropertyName)
					} else if be.Name() != nil && be.Name().Kind == ast.KindIdentifier {
						propName = be.Name().Text()
					}
					if propName == "" || be.Name() == nil {
						continue
					}
					ft, _ := c.resolveMemberField(cleanT, propName)
					if be.Initializer != nil {
						if ft != "" && ft != "unknown" {
							ft = removeUndefinedUnion(ft)
						} else {
							ft = c.inferExprHirType(be.Initializer, scope)
						}
					}
					if ft != "" && ft != "unknown" {
						declareBinding(be.Name(), ft)
					}
				}
			}
		}
	}

	declareParams := func(params *ast.NodeList) {
		for _, p := range schema.RuntimeParamNodes(params) {
			pd := p.AsParameterDeclaration()
			pt := ""
			if pd.Type != nil {
				pt = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
			} else if pd.Initializer != nil {
				pt = c.inferExprHirType(pd.Initializer, scope)
			}
			if pd.QuestionToken != nil && pt != "" {
				pt = types.AddUndefinedUnion(pt)
			}
			declareBinding(pd.Name(), pt)
		}
	}

	declareVarList := func(vdl *ast.VariableDeclarationList, limitPos int) {
		if vdl == nil || vdl.Declarations == nil {
			return
		}
		for _, d := range vdl.Declarations.Nodes {
			if limitPos > 0 && d.Pos() >= limitPos {
				break
			}
			vd := d.AsVariableDeclaration()
			vt := ""
			if vd.Type != nil {
				vt = c.resolveTypeNode(vd.Type, fb.typeSubst, 0)
			} else if vd.Initializer != nil {
				vt = c.inferExprHirType(vd.Initializer, scope)
			}
			declareBinding(vd.Name(), vt)
		}
	}

	for _, anc := range ancestors {
		switch anc.Kind {
		case ast.KindClassDeclaration:
			cd := anc.AsClassDeclaration()
			if cd.TypeParameters != nil {
				for _, tp := range cd.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			if cd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name())); sym != nil {
					if td := c.typeBySym[sym]; td != nil {
						fb.ownerClass = td.ID
						scope.declare(nil, "this", td.ID, false)
					} else if genTD := c.lspBuildGenericClassTemplate(sf, anc, fb.typeSubst, scope); genTD != nil {
						fb.ownerClass = genTD.ID
						scope.declare(nil, "this", genTD.ID, false)
					}
				}
			}
		case ast.KindFunctionDeclaration:
			fb.ownerClass = ""
			delete(scope.byName, "this")
			fd := anc.AsFunctionDeclaration()
			if fd.TypeParameters != nil {
				for _, tp := range fd.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(fd.Parameters)
		case ast.KindMethodDeclaration:
			md := anc.AsMethodDeclaration()
			if schema.HasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
			if md.TypeParameters != nil {
				for _, tp := range md.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(md.Parameters)
		case ast.KindConstructor:
			declareParams(anc.AsConstructorDeclaration().Parameters)
		case ast.KindGetAccessor:
			if schema.HasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
		case ast.KindSetAccessor:
			if schema.HasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
			declareParams(anc.AsSetAccessorDeclaration().Parameters)
		case ast.KindPropertyDeclaration:
			if schema.HasStaticModifier(anc) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
		case ast.KindClassStaticBlockDeclaration:
			fb.ownerClass = ""
			delete(scope.byName, "this")
		case ast.KindArrowFunction:
			af := anc.AsArrowFunction()
			if af.TypeParameters != nil {
				for _, tp := range af.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(af.Parameters)
		case ast.KindFunctionExpression:
			fb.ownerClass = ""
			delete(scope.byName, "this")
			fe := anc.AsFunctionExpression()
			if fe.TypeParameters != nil {
				for _, tp := range fe.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(fe.Parameters)
		case ast.KindForOfStatement:
			fos := anc.AsForInOrOfStatement()
			if fos.Initializer != nil && fos.Initializer.Kind == ast.KindVariableDeclarationList && fos.Expression != nil {
				iterT := types.RemoveNullishUnion(c.inferExprHirType(fos.Expression, scope))
				elemT := ""
				if qArg, ok := types.ParseGenericArg(iterT, "Query"); ok {
					qParts := types.ParseTupleTypes(qArg)
					if len(qParts) == 0 {
						qParts = []string{qArg}
					}
					rowElems := make([]string, 0, len(qParts))
					for _, qp := range qParts {
						if rArg, okR := types.ParseGenericArg(qp, "Read"); okR {
							rowElems = append(rowElems, c.makeDeepReadonlyType(rArg, 0))
						} else if wArg, okW := types.ParseGenericArg(qp, "Write"); okW {
							rowElems = append(rowElems, wArg)
						} else {
							rowElems = append(rowElems, qp)
						}
					}
					elemT = "[" + strings.Join(rowElems, ",") + "]"
				} else if el, ok := types.ExtractIndexableElem(iterT); ok {
					elemT = el
				} else if k, v, ok := types.ParseTwoGenericArgs(iterT, "Map"); ok {
					elemT = "[" + k + "," + v + "]"
				} else if k, v, ok := types.ParseTwoGenericArgs(iterT, "ReadonlyMap"); ok {
					elemT = "[" + k + "," + v + "]"
				} else if el, ok := types.ParseGenericArg(iterT, "Set"); ok {
					elemT = el
				} else if el, ok := types.ParseGenericArg(iterT, "ReadonlySet"); ok {
					elemT = el
				} else if iterT == "string" {
					elemT = "string"
				}
				if elemT != "" {
					vdl := fos.Initializer.AsVariableDeclarationList()
					if vdl.Declarations != nil && len(vdl.Declarations.Nodes) > 0 {
						declareBinding(vdl.Declarations.Nodes[0].AsVariableDeclaration().Name(), elemT)
					}
				}
			}
		case ast.KindForStatement:
			fs := anc.AsForStatement()
			if fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList {
				declareVarList(fs.Initializer.AsVariableDeclarationList(), anchorPos)
			}
		case ast.KindBlock:
			blk := anc.AsBlock()
			if blk.Statements != nil {
				for _, st := range blk.Statements.Nodes {
					if anchorPos > 0 && st.Pos() >= anchorPos {
						break
					}
					if st.Kind == ast.KindVariableStatement {
						declareVarList(st.AsVariableStatement().DeclarationList.AsVariableDeclarationList(), anchorPos)
					}
				}
			}
		}
	}
	return scope
}

func (c *hirCompiler) lspBuildGenericClassTemplate(sf *ast.SourceFile, clsNode *ast.Node, typeSubst map[string]string, scope *hirScope) *schema.TypeDecl {
	if c == nil || sf == nil || clsNode == nil || clsNode.Kind != ast.KindClassDeclaration {
		return nil
	}
	cd := clsNode.AsClassDeclaration()
	if cd.Name() == nil {
		return nil
	}
	clsName := cd.Name().Text()
	var tpNames []string
	var keyArgs []string
	localSubst := map[string]string{}
	for k, v := range typeSubst {
		localSubst[k] = v
	}
	if cd.TypeParameters != nil {
		for _, tp := range cd.TypeParameters.Nodes {
			if tp.Name() != nil {
				tn := tp.Name().Text()
				tpNames = append(tpNames, tn)
				if v, ok := localSubst[tn]; ok && v != "" {
					keyArgs = append(keyArgs, v)
				} else {
					localSubst[tn] = tn
					keyArgs = append(keyArgs, tn)
				}
			}
		}
	}
	displayName := clsName
	if len(keyArgs) > 0 {
		displayName = clsName + "<" + strings.Join(keyArgs, ", ") + ">"
	}
	genID := fmt.Sprintf("lsp_gen:%s:%s", sf.FileName(), displayName)
	if c.lspActiveTemplates[genID] {
		c.lspHitActiveTemplate++
		return c.typeByID[genID]
	}
	if existing := c.typeByID[genID]; existing != nil && !c.lspIncompleteTemplates[genID] {
		return existing
	}
	prevTD := c.typeByID[genID]
	prevQueryActive := c.lspQueryActive
	c.lspQueryActive = true
	defer func() { c.lspQueryActive = prevQueryActive }()
	td := &schema.TypeDecl{
		ID:         genID,
		Name:       displayName,
		Kind:       "class",
		ModulePath: sf.FileName(),
	}
	prevFieldType := func(name string) string {
		if prevTD == nil {
			return "unknown"
		}
		for _, f := range prevTD.Fields {
			if f.Name == name && f.Type != "" && f.Type != "unknown" {
				return f.Type
			}
		}
		return "unknown"
	}
	prevMethodRet := func(name, kind string) string {
		if prevTD == nil {
			return "unknown"
		}
		for _, m := range prevTD.Methods {
			if m.Name == name && m.Kind == kind && m.ReturnType != "" && m.ReturnType != "unknown" {
				return m.ReturnType
			}
		}
		return "unknown"
	}
	c.typeByID[genID] = td
	c.populatedType[genID] = true
	if c.lspIncompleteTemplates == nil {
		c.lspIncompleteTemplates = map[string]bool{}
	}
	if c.lspActiveTemplates == nil {
		c.lspActiveTemplates = map[string]bool{}
	}
	c.lspIncompleteTemplates[genID] = true
	c.lspActiveTemplates[genID] = true
	defer delete(c.lspActiveTemplates, genID)
	activeHitsBefore := c.lspHitActiveTemplate

	// Copy inherited fields/methods if `extends Base<...>` is present.
	if cd.HeritageClauses != nil {
		for _, hc := range cd.HeritageClauses.Nodes {
			clause := hc.AsHeritageClause()
			if clause.Token != ast.KindExtendsKeyword || clause.Types == nil || len(clause.Types.Nodes) == 0 {
				continue
			}
			ewt := clause.Types.Nodes[0].AsExpressionWithTypeArguments()
			if ewt.Expression == nil {
				continue
			}
			baseSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if baseSym == nil {
				continue
			}
			if baseTD := c.typeBySym[baseSym]; baseTD != nil {
				c.ensureTypePopulated(baseTD)
				if c.canAssignBaseClass(td.ID, baseTD.ID) {
					td.BaseClass = baseTD.ID
					td.Fields = append(td.Fields, baseTD.Fields...)
					td.Methods = append(td.Methods, baseTD.Methods...)
				}
			} else if baseDecl := c.classDecls[baseSym]; baseDecl != nil && baseDecl != clsNode {
				baseSF := ast.GetSourceFileOfNode(baseDecl)
				baseSubst := map[string]string{}
				if bcd := baseDecl.AsClassDeclaration(); bcd.TypeParameters != nil {
					for i, btp := range bcd.TypeParameters.Nodes {
						if btp.Name() == nil {
							continue
						}
						if ewt.TypeArguments != nil && i < len(ewt.TypeArguments.Nodes) {
							baseSubst[btp.Name().Text()] = c.resolveTypeNode(ewt.TypeArguments.Nodes[i], localSubst, 0)
						} else if def := btp.AsTypeParameterDeclaration().DefaultType; def != nil {
							baseSubst[btp.Name().Text()] = c.resolveTypeNode(def, baseSubst, 0)
						} else {
							baseSubst[btp.Name().Text()] = btp.Name().Text()
						}
					}
				}
				if baseGen := c.lspBuildGenericClassTemplate(baseSF, baseDecl, baseSubst, scope); baseGen != nil && c.canAssignBaseClass(td.ID, baseGen.ID) {
					td.BaseClass = baseGen.ID
					td.Fields = append(td.Fields, baseGen.Fields...)
					td.Methods = append(td.Methods, baseGen.Methods...)
				}
			}
		}
	}

	addOrReplaceField := func(name, ty string, readonly, optional bool) {
		if name == "" {
			return
		}
		if ty == "" {
			ty = "unknown"
		}
		for i := range td.Fields {
			if td.Fields[i].Name == name {
				td.Fields[i].Type = ty
				td.Fields[i].Readonly = readonly
				td.Fields[i].Optional = optional
				return
			}
		}
		td.Fields = append(td.Fields, schema.Field{
			Name:     name,
			Type:     ty,
			Readonly: readonly,
			Optional: optional,
		})
	}
	addOrReplaceMethod := func(slot schema.MethodSlot) int {
		for i := range td.Methods {
			if td.Methods[i].Name == slot.Name && td.Methods[i].Kind == slot.Kind {
				td.Methods[i] = slot
				return i
			}
		}
		td.Methods = append(td.Methods, slot)
		return len(td.Methods) - 1
	}
	clsFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: localSubst, effects: map[string]bool{}}
	clsScope := newHirScope(nil, clsFB, false)
	clsScope.declare(nil, "this", genID, false)

	type pendingFieldInfer struct {
		name     string
		init     *ast.Node
		readonly bool
		optional bool
	}
	var pendingFields []pendingFieldInfer
	type pendingMethodInfer struct {
		node    *ast.Node
		body    *ast.Node
		params  *ast.NodeList
		tps     *ast.NodeList
		slotIdx int
	}
	var pendingInfers []pendingMethodInfer
	if cd.Members != nil {
		// Pass 1a: Register all explicitly typed fields and constructor parameter properties first.
		for _, m := range cd.Members.Nodes {
			if schema.HasStaticModifier(m) {
				continue
			}
			switch m.Kind {
			case ast.KindPropertyDeclaration:
				pd := m.AsPropertyDeclaration()
				fname, ok := schema.SafePropNameText(pd.Name())
				if !ok {
					continue
				}
				fname = schema.ClassMemberKey(clsNode, fname)
				if pd.Type != nil {
					ft := c.resolveTypeNode(pd.Type, localSubst, 0)
					if pd.QuestionToken() != nil {
						ft = types.AddUndefinedUnion(ft)
					}
					addOrReplaceField(fname, ft, schema.HasReadonlyModifier(m), pd.QuestionToken() != nil)
				} else if pd.Initializer != nil {
					addOrReplaceField(fname, prevFieldType(fname), schema.HasReadonlyModifier(m), pd.QuestionToken() != nil)
					pendingFields = append(pendingFields, pendingFieldInfer{
						name: fname, init: pd.Initializer, readonly: schema.HasReadonlyModifier(m), optional: pd.QuestionToken() != nil,
					})
				} else {
					addOrReplaceField(fname, prevFieldType(fname), schema.HasReadonlyModifier(m), pd.QuestionToken() != nil)
				}
			case ast.KindConstructor:
				ctor := m.AsConstructorDeclaration()
				if ctor.Parameters != nil {
					for _, p := range ctor.Parameters.Nodes {
						if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier == 0 {
							continue
						}
						pd := p.AsParameterDeclaration()
						if pd.Name() == nil || pd.Name().Kind != ast.KindIdentifier {
							continue
						}
						if pd.Type != nil {
							ft := c.resolveTypeNode(pd.Type, localSubst, 0)
							if pd.QuestionToken != nil {
								ft = types.AddUndefinedUnion(ft)
							}
							addOrReplaceField(pd.Name().Text(), ft, schema.HasReadonlyModifier(p), pd.QuestionToken != nil)
						} else if pd.Initializer != nil {
							addOrReplaceField(pd.Name().Text(), prevFieldType(pd.Name().Text()), schema.HasReadonlyModifier(p), pd.QuestionToken != nil)
							pendingFields = append(pendingFields, pendingFieldInfer{
								name: pd.Name().Text(), init: pd.Initializer, readonly: schema.HasReadonlyModifier(p), optional: pd.QuestionToken != nil,
							})
						} else {
							addOrReplaceField(pd.Name().Text(), prevFieldType(pd.Name().Text()), schema.HasReadonlyModifier(p), pd.QuestionToken != nil)
						}
					}
				}
			}
		}
		// Pass 2: Register getters and methods before running the combined field+method fixed-point loop.
		for _, m := range cd.Members.Nodes {
			if schema.HasStaticModifier(m) {
				continue
			}
			switch m.Kind {
			case ast.KindGetAccessor:
				ga := m.AsGetAccessorDeclaration()
				gname, ok := schema.SafePropNameText(ga.Name())
				if !ok {
					continue
				}
				gname = schema.ClassMemberKey(clsNode, gname)
				rt := prevMethodRet(gname, "getter")
				if ga.Type != nil {
					rt = c.resolveTypeNode(ga.Type, localSubst, 0)
				}
				idx := addOrReplaceMethod(schema.MethodSlot{
					Name:       gname,
					Kind:       "getter",
					ReturnType: rt,
				})
				if ga.Type == nil && ga.Body != nil {
					pendingInfers = append(pendingInfers, pendingMethodInfer{node: m, body: ga.Body, slotIdx: idx})
				}
			case ast.KindMethodDeclaration:
				md := m.AsMethodDeclaration()
				mname, ok := schema.SafePropNameText(md.Name())
				if !ok {
					continue
				}
				mname = schema.ClassMemberKey(clsNode, mname)
				mSubst := map[string]string{}
				for k, v := range localSubst {
					mSubst[k] = v
				}
				if md.TypeParameters != nil {
					for _, tp := range md.TypeParameters.Nodes {
						if tp.Name() != nil {
							mSubst[tp.Name().Text()] = tp.Name().Text()
						}
					}
				}
				mInitFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: mSubst, effects: map[string]bool{}}
				mInitScope := newHirScope(nil, mInitFB, false)
				mInitScope.declare(nil, "this", genID, false)
				var pTypes []string
				for _, p := range schema.RuntimeParamNodes(md.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, mSubst, 0)
					} else if pd.Initializer != nil {
						pt = c.inferExprHirType(pd.Initializer, mInitScope)
					}
					pTypes = append(pTypes, pt)
				}
				rt := prevMethodRet(mname, "method")
				if md.Type != nil {
					rt = c.resolveTypeNode(md.Type, mSubst, 0)
				}
				idx := addOrReplaceMethod(schema.MethodSlot{
					Name:       mname,
					Kind:       "method",
					Optional:   m.QuestionToken() != nil,
					ParamTypes: pTypes,
					ReturnType: rt,
				})
				if md.Type == nil && md.Body != nil {
					pendingInfers = append(pendingInfers, pendingMethodInfer{
						node: m, body: md.Body, params: md.Parameters, tps: md.TypeParameters, slotIdx: idx,
					})
				}
			}
		}
	}
	// Pass 3: Combined fixed-point inference over unannotated field initializers and unannotated methods/getters.
	skippedActive := false
	if len(pendingFields) > 0 || len(pendingInfers) > 0 {
		if c.lspInferringNodes == nil {
			c.lspInferringNodes = map[*ast.Node]bool{}
		}
		maxPasses := len(pendingFields) + len(pendingInfers) + 2
		for pass := 0; pass < maxPasses; pass++ {
			progressed := false
			for _, pf := range pendingFields {
				ft := c.inferExprHirType(pf.init, clsScope)
				if pf.optional && ft != "" {
					ft = types.AddUndefinedUnion(ft)
				}
				if ft != "" && ft != "unknown" {
					for i := range td.Fields {
						if td.Fields[i].Name == pf.name && td.Fields[i].Type != ft {
							td.Fields[i].Type = ft
							progressed = true
							break
						}
					}
				}
			}
			for _, pm := range pendingInfers {
				if c.lspInferringNodes[pm.node] {
					skippedActive = true
					continue
				}
				c.lspInferringNodes[pm.node] = true
				mSubst := map[string]string{}
				for k, v := range localSubst {
					mSubst[k] = v
				}
				if pm.tps != nil {
					for _, tp := range pm.tps.Nodes {
						if tp.Name() != nil {
							mSubst[tp.Name().Text()] = tp.Name().Text()
						}
					}
				}
				mFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: mSubst, effects: map[string]bool{}}
				mScope := newHirScope(nil, mFB, false)
				mScope.declare(nil, "this", genID, false)
				for pi, p := range schema.RuntimeParamNodes(pm.params) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, mSubst, 0)
					} else if pd.Initializer != nil {
						pt = c.inferExprHirType(pd.Initializer, mScope)
						if pt != "" && pt != "unknown" && pi < len(td.Methods[pm.slotIdx].ParamTypes) && td.Methods[pm.slotIdx].ParamTypes[pi] != pt {
							td.Methods[pm.slotIdx].ParamTypes[pi] = pt
							progressed = true
						}
					}
					if pd.QuestionToken != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						mScope.declare(sym, pd.Name().Text(), pt, true)
					}
				}
				if inferred := c.inferBodyReturnHirType(pm.body, mScope); inferred != "" && inferred != "unknown" {
					if td.Methods[pm.slotIdx].ReturnType != inferred {
						td.Methods[pm.slotIdx].ReturnType = inferred
						progressed = true
					}
				}
				delete(c.lspInferringNodes, pm.node)
			}
			if !progressed {
				break
			}
		}
	}
	if !skippedActive && c.lspHitActiveTemplate == activeHitsBefore {
		delete(c.lspIncompleteTemplates, genID)
	}
	return td
}

func (c *hirCompiler) lspInferExprType(sf *ast.SourceFile, expr *ast.Node) string {
	if c == nil || sf == nil || expr == nil {
		return ""
	}
	var out string
	c.runSpeculative(func() {
		prev := c.lspQueryActive
		c.lspQueryActive = true
		defer func() { c.lspQueryActive = prev }()
		scope := c.lspBuildLexicalScope(sf, expr)
		out = c.inferExprHirType(expr, scope)
	})
	return out
}

func (c *hirCompiler) lspInferBodyReturn(sf *ast.SourceFile, declOrBody *ast.Node) string {
	if c == nil || sf == nil || declOrBody == nil {
		return ""
	}
	if c.lspInferringNodes == nil {
		c.lspInferringNodes = map[*ast.Node]bool{}
	}
	if c.lspInferringNodes[declOrBody] {
		return ""
	}
	c.lspInferringNodes[declOrBody] = true
	defer delete(c.lspInferringNodes, declOrBody)
	var out string
	c.runSpeculative(func() {
		prev := c.lspQueryActive
		c.lspQueryActive = true
		defer func() { c.lspQueryActive = prev }()
		var body *ast.Node
		switch declOrBody.Kind {
		case ast.KindFunctionDeclaration:
			body = declOrBody.AsFunctionDeclaration().Body
		case ast.KindMethodDeclaration:
			body = declOrBody.AsMethodDeclaration().Body
		case ast.KindGetAccessor:
			body = declOrBody.AsGetAccessorDeclaration().Body
		case ast.KindArrowFunction:
			body = declOrBody.AsArrowFunction().Body
		case ast.KindFunctionExpression:
			body = declOrBody.AsFunctionExpression().Body
		case ast.KindBlock:
			body = declOrBody
		default:
			return
		}
		if body == nil {
			return
		}
		scope := c.lspBuildLexicalScope(sf, body)
		out = c.inferBodyReturnHirType(body, scope)
		if out != "" && out != "unknown" && scope != nil && scope.fn != nil && strings.HasPrefix(scope.fn.ownerClass, "lsp_gen:") {
			if td := c.typeByID[scope.fn.ownerClass]; td != nil {
				var mname, mkind string
				switch declOrBody.Kind {
				case ast.KindMethodDeclaration:
					mname, _ = schema.SafePropNameText(declOrBody.AsMethodDeclaration().Name())
					mname = schema.ClassMemberKey(declOrBody.Parent, mname)
					mkind = "method"
				case ast.KindGetAccessor:
					mname, _ = schema.SafePropNameText(declOrBody.AsGetAccessorDeclaration().Name())
					mname = schema.ClassMemberKey(declOrBody.Parent, mname)
					mkind = "getter"
				}
				if mname != "" && mkind != "" {
					for i := range td.Methods {
						if td.Methods[i].Name == mname && td.Methods[i].Kind == mkind {
							td.Methods[i].ReturnType = out
							break
						}
					}
				}
			}
		}
	})
	return out
}
