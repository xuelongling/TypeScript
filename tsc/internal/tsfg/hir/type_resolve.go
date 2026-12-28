// SPDX-License-Identifier: Apache-2.0
// Structural literal interning, builtin Error layout, and TypeNode/typeof resolution.
package hir

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) internStructLit(fields []schema.Field) string {
	return c.internStructLitWithOpenVal(fields, nil, "")
}

func (c *hirCompiler) internStructLitWithMethods(fields []schema.Field, methods []schema.MethodSlot) string {
	return c.internStructLitWithOpenVal(fields, methods, "")
}

func (c *hirCompiler) internStructLitWithOpenVal(fields []schema.Field, methods []schema.MethodSlot, openRecordVal string) string {
	sorted := make([]schema.Field, len(fields))
	copy(sorted, fields)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	sortedMethods := make([]schema.MethodSlot, len(methods))
	copy(sortedMethods, methods)
	sort.Slice(sortedMethods, func(i, j int) bool {
		if sortedMethods[i].Kind != sortedMethods[j].Kind {
			return sortedMethods[i].Kind < sortedMethods[j].Kind
		}
		return sortedMethods[i].Name < sortedMethods[j].Name
	})
	keyParts := make([]string, 0, len(sorted)+len(sortedMethods)+1)
	for _, f := range sorted {
		opt := ""
		if f.Optional {
			opt = "?"
		}
		ro := ""
		if f.Readonly {
			ro = "ro:"
		}
		keyParts = append(keyParts, ro+f.Name+opt+":"+f.Type)
	}
	for _, m := range sortedMethods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		keyParts = append(keyParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	if openRecordVal != "" {
		keyParts = append(keyParts, "[string]:"+openRecordVal)
	}
	key := "{" + strings.Join(keyParts, ";") + "}"
	if existing, ok := c.structLits[key]; ok {
		return existing.ID
	}
	id := fmt.Sprintf("struct_lit:%s", sha256Prefixed("tsfg.struct_lit.v1\x00", key)[7:19])
	td := &schema.TypeDecl{
		ID:            id,
		Name:          "__Struct_" + id[11:],
		Kind:          "struct_lit",
		NumericTypeID: c.nextTypeID,
		LayoutHash:    sha256Prefixed("tsfg.layout.v1\x00", key),
	}
	c.nextTypeID++
	for i, f := range sorted {
		f.Index = i
		td.Fields = append(td.Fields, f)
	}
	for i, m := range sortedMethods {
		m.VtableSlot = i
		td.Methods = append(td.Methods, m)
	}
	c.structLits[key] = td
	c.typeByID[id] = td
	if openRecordVal != "" {
		c.structLitOpenVal[id] = openRecordVal
	}
	if !strings.Contains(key, "__tsfg_mtp_") {
		c.types = append(c.types, td)
	}
	return id
}

func (c *hirCompiler) emptyObjectTypeID() string {
	return c.internStructLit(nil)
}

func (c *hirCompiler) ensureBuiltinErrorType(sym *ast.Symbol) *schema.TypeDecl {
	const errID = "class:tsfg:Error"
	const ctorID = "ctor:tsfg:Error"
	if existing, ok := c.typeByID[errID]; ok {
		if sym != nil {
			c.typeBySym[sym] = existing
		}
		return existing
	}
	sp := schema.Span{File: prelude.Path}
	td := &schema.TypeDecl{
		ID:            errID,
		Name:          "Error",
		Kind:          "class",
		ModulePath:    prelude.Path,
		NumericTypeID: c.nextTypeID,
		ConstructorID: ctorID,
		LayoutHash:    sha256Prefixed("tsfg.layout.v1\x00", "class:tsfg:Error{name:string;message:string}"),
		Fields: []schema.Field{
			{Name: "name", Type: "string", Index: 0},
			{Name: "message", Type: "string", Index: 1},
		},
	}
	c.nextTypeID++
	c.typeByID[errID] = td
	if sym != nil {
		c.typeBySym[sym] = td
	}
	c.types = append(c.types, td)
	if _, hasCtor := c.fnByID[ctorID]; !hasCtor {
		msgParam := &schema.Expr{Kind: "local", Type: "string|undefined", Name: "message", Span: sp}
		msgInit := &schema.Expr{
			Kind: "ternary", Type: "string",
			Cond: &schema.Expr{
				Kind: "binary", Op: "===", Type: "bool",
				Left:  msgParam,
				Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp},
				Span:  sp,
			},
			Then: &schema.Expr{Kind: "str_lit", Type: "string", StrVal: "", Span: sp},
			Else: &schema.Expr{Kind: "cast", Type: "string", Left: msgParam, Span: sp},
			Span: sp,
		}
		ctorFn := &schema.Function{
			ID:         ctorID,
			Name:       "Error#constructor",
			Kind:       "constructor",
			ModulePath: prelude.Path,
			OwnerClass: errID,
			Params: []schema.Param{
				{Name: "this", Type: errID, Span: sp},
				{Name: "message", Type: "string|undefined", Span: sp},
			},
			ReturnType:        "void",
			SignatureKey:      "Error#constructor(class:tsfg:Error,string|undefined)->void",
			SignatureHash:     sha256Prefixed("tsfg.sig.v1\x00", "Error#constructor(class:tsfg:Error,string|undefined)->void"),
			CaptureLayoutHash: sha256Prefixed("tsfg.capture.v1\x00top-level:0"),
			Body: []schema.Stmt{
				{
					Kind: "expr",
					Expr: &schema.Expr{
						Kind: "prop_set", Type: "string", Op: "=", Name: "name", OwnerType: errID, FieldIndex: 0,
						Receiver: &schema.Expr{Kind: "this", Type: errID, Span: sp},
						Right:    &schema.Expr{Kind: "str_lit", Type: "string", StrVal: "Error", Span: sp},
						Span:     sp,
					},
					Span: sp,
				},
				{
					Kind: "expr",
					Expr: &schema.Expr{
						Kind: "prop_set", Type: "string", Op: "=", Name: "message", OwnerType: errID, FieldIndex: 1,
						Receiver: &schema.Expr{Kind: "this", Type: errID, Span: sp},
						Right:    msgInit,
						Span:     sp,
					},
					Span: sp,
				},
			},
			Effects: []string{"managed_ref"},
			Span:    sp,
		}
		c.fnByID[ctorID] = ctorFn
		c.functions = append(c.functions, ctorFn)
	}
	return td
}

func unwrapModuleBody(md *ast.ModuleDeclaration, nsPrefix string) ([]*ast.Node, string) {
	sub := nsPrefix
	cur := md
	for cur != nil {
		if cur.Keyword != ast.KindGlobalKeyword && cur.Name() != nil && cur.Name().Kind == ast.KindIdentifier {
			if sub != "" {
				sub = sub + "." + cur.Name().Text()
			} else {
				sub = cur.Name().Text()
			}
		}
		if cur.Body == nil {
			return nil, sub
		}
		if cur.Body.Kind == ast.KindModuleBlock {
			return cur.Body.AsModuleBlock().Statements.Nodes, sub
		}
		if cur.Body.Kind == ast.KindModuleDeclaration {
			cur = cur.Body.AsModuleDeclaration()
			continue
		}
		return nil, sub
	}
	return nil, sub
}

func (c *hirCompiler) collectReadableTypeProps(td *schema.TypeDecl) []schema.Field {
	if td == nil {
		return nil
	}
	c.ensureTypePopulated(td)
	out := make([]schema.Field, 0, len(td.Fields)+len(td.Methods))
	seen := map[string]bool{}
	for _, f := range td.Fields {
		if strings.HasPrefix(f.Name, "#") {
			continue
		}
		seen[f.Name] = true
		out = append(out, f)
	}
	// Prototype accessors on classes / @value / @component types are non-enumerable
	// and are NOT copied by object spread (`{ ...inst }`). Own object-literal and
	// interface getters remain enumerable own properties.
	isClassLike := td.Kind == "class" || td.Kind == "value" || td.Kind == "component"
	if !isClassLike {
		if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
			if baseTD := c.typeByID[baseID]; baseTD != nil {
				isClassLike = baseTD.Kind == "class" || baseTD.Kind == "value" || baseTD.Kind == "component"
			}
		}
	}
	if !isClassLike {
		for _, m := range td.Methods {
			if m.Kind != "getter" || strings.HasPrefix(m.Name, "#") || seen[m.Name] {
				continue
			}
			gt := m.ReturnType
			if gFn := c.fnByID[m.FunctionID]; gFn != nil {
				if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
					gt = r
				}
			}
			if gt == "" {
				gt = "unknown"
			}
			seen[m.Name] = true
			out = append(out, schema.Field{
				Name:     m.Name,
				Type:     gt,
				Readonly: c.findMethod(td, m.Name, "setter") == nil,
			})
		}
	}
	return out
}

func (c *hirCompiler) ensureTypePopulated(td *schema.TypeDecl) {
	if td == nil || c.populatedType[td.ID] || c.populatingType[td.ID] {
		return
	}
	if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
		baseTD := c.typeByID[baseID]
		if baseTD == nil || c.populatingType[baseID] {
			return
		}
		c.ensureTypePopulated(baseTD)
		c.populateReadonlyView(td, baseTD)
		return
	}
	decl := c.classDeclByTypeID[td.ID]
	if decl == nil {
		return
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil {
		return
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = c.classLitSubst[td.ID]
	defer func() { c.activeLitSubst = prevLit }()
	switch decl.Kind {
	case ast.KindClassDeclaration:
		c.populateSingleClassHeader(sf, decl, td, c.classTypeSubst[td.ID], c.classCheckSubst[td.ID])
	case ast.KindInterfaceDeclaration:
		c.populateSingleInterfaceHeader(sf, decl, td, c.classTypeSubst[td.ID], c.classCheckSubst[td.ID])
	}
}

func (c *hirCompiler) populateReadonlyView(roTD, baseTD *schema.TypeDecl) {
	if roTD == nil || baseTD == nil || c.populatedType[roTD.ID] || c.populatingType[roTD.ID] {
		return
	}
	c.populatingType[roTD.ID] = true
	defer delete(c.populatingType, roTD.ID)
	isDeep := strings.HasPrefix(roTD.ID, "ro:deep:")
	roTD.Fields = make([]schema.Field, len(baseTD.Fields))
	for i, f := range baseTD.Fields {
		f.Readonly = true
		if isDeep && f.Type != "" {
			f.Type = c.makeDeepReadonlyType(f.Type, 0)
		}
		roTD.Fields[i] = f
	}
	roTD.Methods = nil
	for _, m := range baseTD.Methods {
		if m.Kind == "setter" || m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
			continue
		}
		slot := m
		if fn := c.fnByID[m.FunctionID]; fn != nil && len(slot.ParamTypes) == 0 && len(fn.Params) > 1 {
			for pi := 1; pi < len(fn.Params); pi++ {
				slot.ParamTypes = append(slot.ParamTypes, fn.Params[pi].Type)
			}
			if slot.ReturnType == "" {
				slot.ReturnType = c.ensureFunctionReturnType(fn)
			}
		}
		if isDeep && slot.ReturnType != "" {
			slot.ReturnType = c.makeDeepReadonlyType(slot.ReturnType, 0)
		}
		roTD.Methods = append(roTD.Methods, slot)
	}
	if ov := c.structLitOpenVal[baseTD.ID]; ov != "" {
		if isDeep {
			c.structLitOpenVal[roTD.ID] = c.makeDeepReadonlyType(ov, 0)
		} else {
			c.structLitOpenVal[roTD.ID] = ov
		}
	}
	var lParts []string
	if isDeep {
		lParts = append(lParts, "ro:deep:"+baseTD.Name)
	} else {
		lParts = append(lParts, "ro:"+baseTD.Name)
	}
	for _, f := range roTD.Fields {
		lParts = append(lParts, fmt.Sprintf("%d:%s:%s:true:%v", f.Index, f.Name, f.Type, f.Optional))
	}
	for _, m := range roTD.Methods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		lParts = append(lParts, fmt.Sprintf("m:%d:%s:%s%s(%s)->%s", m.VtableSlot, m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	roTD.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
	c.populatedType[roTD.ID] = true
}

const (
	tsfgMaxTypeStringLen    = 8192
	tsfgMaxTypeResolveSteps = 4096
)

func (c *hirCompiler) checkTypeStringBudget(res string, node *ast.Node) string {
	if len(res) > tsfgMaxTypeStringLen {
		if !c.typeBudgetReported {
			c.typeBudgetReported = true
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("expanded type expression exceeded maximum size budget (%d bytes)", tsfgMaxTypeStringLen), ast.GetSourceFileOfNode(node), node)
		}
		return "unknown"
	}
	return res
}

// resolveTypeNode resolves an explicit AST TypeNode into a canonical tsfg type string
// while preserving fixed-width scalars (i8..u64, isize, usize, f16, f32, f64, bool),
// ReadSpan<T>, Span<T>, StringView, Handle<T>, Array<T>, Map<K,V>, Set<T>, tuples, unions, and nominal classes.
func (c *hirCompiler) resolveTypeNode(node *ast.Node, subst map[string]string, depth int) string {
	if node == nil {
		return "unknown"
	}
	if c.typeResolveDepth == 0 {
		c.typeResolveSteps = 0
		c.typeBudgetReported = false
	}
	c.typeResolveDepth++
	defer func() { c.typeResolveDepth-- }()
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = subst
	defer func() { c.activeTypeSubst = prevTS }()
	c.typeResolveSteps++
	if c.typeResolveSteps > tsfgMaxTypeResolveSteps {
		if !c.typeBudgetReported {
			c.typeBudgetReported = true
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("type expression exceeded maximum expansion budget (%d steps)", tsfgMaxTypeResolveSteps), ast.GetSourceFileOfNode(node), node)
		}
		return "unknown"
	}
	if depth > 64 {
		c.addError("r01-generic-budget", "r01-generics", "types",
			"type expression exceeded maximum resolution nesting depth (64)", ast.GetSourceFileOfNode(node), node)
		return "unknown"
	}
	switch node.Kind {
	case ast.KindParenthesizedType:
		return c.resolveTypeNode(node.AsParenthesizedTypeNode().Type, subst, depth+1)
	case ast.KindNumberKeyword:
		return "f64"
	case ast.KindBooleanKeyword:
		return "bool"
	case ast.KindStringKeyword:
		return "string"
	case ast.KindVoidKeyword:
		return "void"
	case ast.KindUndefinedKeyword:
		return "undefined"
	case ast.KindNullKeyword:
		return "null"
	case ast.KindNeverKeyword:
		return "never"
	case ast.KindUnknownKeyword:
		return "unknown"
	case ast.KindObjectKeyword:
		return c.emptyObjectTypeID()
	case ast.KindTypeQuery:
		tq := node.AsTypeQueryNode()
		if qt, ok := c.resolveTypeQueryEntity(tq.ExprName, subst, depth); ok {
			return qt
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindLiteralType:
		lt := node.AsLiteralTypeNode()
		if lt.Literal != nil {
			switch lt.Literal.Kind {
			case ast.KindNullKeyword:
				return "null"
			case ast.KindTrueKeyword, ast.KindFalseKeyword:
				return "bool"
			case ast.KindStringLiteral:
				return "string"
			case ast.KindNumericLiteral:
				sf := ast.GetSourceFileOfNode(lt.Literal)
				if sf != nil {
					raw := schema.TrimmedNodeText(sf, lt.Literal)
					if bi, ok := compat.ParseExactIntLiteral(raw, false); ok && bi.IsInt64() {
						v := bi.Int64()
						if v >= -2147483648 && v <= 2147483647 {
							return "i32"
						}
					}
				}
				return "f64"
			case ast.KindPrefixUnaryExpression:
				pu := lt.Literal.AsPrefixUnaryExpression()
				neg := pu.Operator == ast.KindMinusToken
				sf := ast.GetSourceFileOfNode(pu.Operand)
				if sf != nil && pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral {
					raw := schema.TrimmedNodeText(sf, pu.Operand)
					if bi, ok := compat.ParseExactIntLiteral(raw, neg); ok && bi.IsInt64() {
						v := bi.Int64()
						if v >= -2147483648 && v <= 2147483647 {
							return "i32"
						}
					}
				}
				return "f64"
			}
		}
		return "unknown"
	case ast.KindArrayType:
		elem := c.resolveTypeNode(node.AsArrayTypeNode().ElementType, subst, depth+1)
		return c.checkTypeStringBudget("Array<"+elem+">", node)
	case ast.KindTypeOperator:
		to := node.AsTypeOperatorNode()
		if to.Operator == ast.KindReadonlyKeyword {
			res := c.resolveTypeNode(to.Type, subst, depth+1)
			if el, ok := types.ParseGenericArg(res, "Array"); ok {
				return c.checkTypeStringBudget("ReadonlyArray<"+el+">", node)
			}
			if strings.HasPrefix(res, "[") && strings.HasSuffix(res, "]") {
				return c.checkTypeStringBudget("ro:"+res, node)
			}
			return res
		}
		if to.Operator == ast.KindKeyOfKeyword {
			if res, ok := c.resolveKeyOfType(to.Type, subst, depth+1); ok {
				return res
			}
		}
		if ct := c.check.GetTypeFromTypeNode(node); ct != nil {
			return c.resolveCheckerType(ct, nil, depth+1)
		}
		return "unknown"
	case ast.KindConditionalType:
		return c.resolveConditionalType(node.AsConditionalTypeNode(), subst, depth+1)
	case ast.KindMappedType:
		return c.resolveMappedType(node.AsMappedTypeNode(), subst, depth+1)
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		parts := make([]string, 0, len(ut.Types.Nodes))
		seen := map[string]bool{}
		for _, member := range ut.Types.Nodes {
			t := c.resolveTypeNode(member, subst, depth+1)
			for _, sub := range types.SplitUnionTopLevel(t) {
				if !seen[sub] {
					seen[sub] = true
					parts = append(parts, sub)
				}
			}
		}
		sort.Strings(parts)
		return c.checkTypeStringBudget(strings.Join(parts, "|"), node)
	case ast.KindOptionalType:
		return types.AddUndefinedUnion(c.resolveTypeNode(node.AsOptionalTypeNode().Type, subst, depth+1))
	case ast.KindTupleType:
		tt := node.AsTupleTypeNode()
		elems := make([]string, 0, len(tt.Elements.Nodes))
		for _, el := range tt.Elements.Nodes {
			if el.Kind == ast.KindNamedTupleMember {
				ntm := el.AsNamedTupleMember()
				et := c.resolveTypeNode(ntm.Type, subst, depth+1)
				if ntm.QuestionToken != nil {
					et = types.AddUndefinedUnion(et)
				}
				elems = append(elems, et)
			} else {
				elems = append(elems, c.resolveTypeNode(el, subst, depth+1))
			}
		}
		return c.checkTypeStringBudget("["+strings.Join(elems, ",")+"]", node)
	case ast.KindFunctionType:
		ft := node.AsFunctionTypeNode()
		ftParams := schema.RuntimeParamNodes(ft.Parameters)
		ps := make([]string, 0, len(ftParams))
		for _, p := range ftParams {
			pd := p.AsParameterDeclaration()
			pt := c.resolveTypeNode(pd.Type, subst, depth+1)
			if pd.QuestionToken != nil {
				pt = types.AddUndefinedUnion(pt)
			}
			ps = append(ps, pt)
		}
		rt := c.resolveTypeNode(ft.Type, subst, depth+1)
		return c.checkTypeStringBudget(types.FormatFnSigType(ps, rt), node)
	case ast.KindTypeLiteral:
		// Structural inline object type (`{ x: f32, y?: i8, get val(): i8, foo(): i8 }`):
		// lower AST properties, methods, getters, and setters directly via resolveTypeNode
		// so fixed-width scalars NEVER erase to f64 through TS checker's `type f32 = number`!
		tl := node.AsTypeLiteralNode()
		var fields []schema.Field
		var methods []schema.MethodSlot
		fieldLits := map[string][]string{}
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					fname, ok := schema.SafePropNameText(ps.Name())
					if !ok {
						continue
					}
					ft := c.resolveTypeNode(ps.Type, subst, depth+1)
					if ps.QuestionToken() != nil {
						ft = types.AddUndefinedUnion(ft)
					}
					if tags, okLit := c.extractTypeNodeLiteralTags(ps.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
						fieldLits[fname] = tags
					}
					fields = append(fields, schema.Field{
						Name:     fname,
						Type:     ft,
						Readonly: schema.HasReadonlyModifier(m),
						Optional: ps.QuestionToken() != nil,
						Span:     schema.NodeSpan(ast.GetSourceFileOfNode(m), m),
					})
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					mname, ok := schema.SafePropNameText(ms.Name())
					if !ok {
						continue
					}
					if ms.TypeParameters != nil && len(ms.TypeParameters.Nodes) > 0 {
						c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
							fmt.Sprintf("generic type-literal method '%s' cannot be dynamically dispatched in tsfg", mname), ast.GetSourceFileOfNode(m), m)
						continue
					}
					var pTypes []string
					for _, p := range schema.RuntimeParamNodes(ms.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, subst, depth+1)
						}
						if pd.QuestionToken != nil {
							pt = types.AddUndefinedUnion(pt)
						}
						pTypes = append(pTypes, pt)
					}
					retT := "void"
					if ms.Type != nil {
						retT = c.resolveTypeNode(ms.Type, subst, depth+1)
					}
					methods = append(methods, schema.MethodSlot{
						Name:       mname,
						Kind:       "method",
						Optional:   ms.QuestionToken() != nil,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if mname, ok := schema.SafePropNameText(ga.Name()); ok {
						retT := "unknown"
						if ga.Type != nil {
							retT = c.resolveTypeNode(ga.Type, subst, depth+1)
						}
						methods = append(methods, schema.MethodSlot{
							Name:       mname,
							Kind:       "getter",
							ReturnType: retT,
						})
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.TypeParameters != nil && len(cs.TypeParameters.Nodes) > 0 {
						c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
							"generic call signature cannot be dynamically dispatched in tsfg", ast.GetSourceFileOfNode(m), m)
						continue
					}
					var pTypes []string
					for _, p := range schema.RuntimeParamNodes(cs.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, subst, depth+1)
						}
						if pd.QuestionToken != nil {
							pt = types.AddUndefinedUnion(pt)
						}
						pTypes = append(pTypes, pt)
					}
					retT := "void"
					if cs.Type != nil {
						retT = c.resolveTypeNode(cs.Type, subst, depth+1)
					}
					methods = append(methods, schema.MethodSlot{
						Name:       "__call__",
						Kind:       "call_sig",
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if mname, ok := schema.SafePropNameText(sa.Name()); ok {
						var pTypes []string
						for _, p := range schema.RuntimeParamNodes(sa.Parameters) {
							pd := p.AsParameterDeclaration()
							pt := "unknown"
							if pd.Type != nil {
								pt = c.resolveTypeNode(pd.Type, subst, depth+1)
							}
							pTypes = append(pTypes, pt)
						}
						methods = append(methods, schema.MethodSlot{
							Name:       mname,
							Kind:       "setter",
							ParamTypes: pTypes,
							ReturnType: "void",
						})
					}
				}
			}
		}
		if len(fields) > 0 || len(methods) > 0 {
			id := c.internStructLitWithMethods(fields, methods)
			c.recordTypeFieldLiterals(id, fields, fieldLits)
			return id
		}
		return c.emptyObjectTypeID()
	case ast.KindIntersectionType:
		it := node.AsIntersectionTypeNode()
		memberTypes := make([]string, 0, len(it.Types.Nodes))
		for _, member := range it.Types.Nodes {
			mt := c.resolveTypeNode(member, subst, depth+1)
			if mt == "" || mt == "unknown" {
				continue
			}
			memberTypes = append(memberTypes, mt)
		}
		if res := c.intersectResolvedMembers(memberTypes, node, depth); res != "" {
			return res
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindIndexedAccessType:
		iat := node.AsIndexedAccessTypeNode()
		objT := c.resolveTypeNode(iat.ObjectType, subst, depth+1)
		if res := c.resolveIndexedAccessType(objT, iat.IndexType, subst, depth+1); res != "" {
			return res
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := schema.EntityNameText(tr.TypeName)
		if subst != nil {
			if mapped, ok := subst[refName]; ok {
				return mapped
			}
		}
		refSym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
		isPreludeRef := c.isPreludeSymbol(refSym)
		if isPreludeRef {
			if prelude.ScalarTypes[refName] {
				return refName
			}
			if refName == "ScratchByteWriter" {
				return "ByteWriter"
			}
			if refName == "Fx32" {
				return "fx32"
			}
			if refName == "Fx64" {
				return "fx64"
			}
			if refName == "StringView" || refName == "ScratchArena" || refName == "ScratchMarkGuard" || refName == "ProfilerZoneGuard" || refName == "CommandBuffer" ||
				refName == "IndirectDispatchArgs" || refName == "SpatialGrid2D" || refName == "SpatialGrid3D" || refName == "StaticBVH" ||
				refName == "YieldWait" || refName == "ChildOf" || refName == "PrefabOf" ||
				refName == "Uint8ArrayView" || refName == "Int32ArrayView" || refName == "Float32ArrayView" ||
				prelude.IsFixedPointType(refName) || prelude.IsVecFxType(refName) || prelude.IsPrngType(refName) ||
				prelude.IsByteViewType(refName) || prelude.IsVecMathType(refName) {
				return refName
			}
			if refName == "FixedArray" {
				return c.resolveFixedArrayTypeNode(tr, subst, depth)
			}
			if vc, okVC := c.resolveValueContainerTypeNode(refName, tr, subst, depth); okVC {
				return vc
			}
			if refName == "Object" {
				return c.emptyObjectTypeID()
			}
			if refName == "Function" || refName == "CallableFunction" || refName == "NewableFunction" {
				return "Function"
			}
			if refName == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				return c.makeReadonlyType(inner, 0)
			}
			if refName == "DeepReadonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				return c.makeDeepReadonlyType(inner, 0)
			}
			if refName == "NonNullable" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				return types.RemoveNullishUnion(c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1))
			}
		}
		var typeArgs []string
		if tr.TypeArguments != nil {
			for _, ta := range tr.TypeArguments.Nodes {
				typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
			}
		}
		if isPreludeRef {
			switch refName {
			case "Array":
				if len(typeArgs) == 1 {
					return "Array<" + typeArgs[0] + ">"
				}
			case "ReadonlyArray":
				if len(typeArgs) == 1 {
					return "ReadonlyArray<" + typeArgs[0] + ">"
				}
			case "ReadSpan":
				if len(typeArgs) == 1 {
					return "ReadSpan<" + typeArgs[0] + ">"
				}
			case "Span":
				if len(typeArgs) == 1 {
					return "Span<" + typeArgs[0] + ">"
				}
			case "ReadScratchSpan":
				if len(typeArgs) == 1 {
					return "ReadScratchSpan<" + typeArgs[0] + ">"
				}
			case "ScratchSpan":
				if len(typeArgs) == 1 {
					return "ScratchSpan<" + typeArgs[0] + ">"
				}
			case "Handle":
				if len(typeArgs) == 1 {
					return "Handle<" + typeArgs[0] + ">"
				}
			case "Map":
				if len(typeArgs) == 2 {
					return "Map<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Error":
				if trSym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); trSym != nil && c.isPreludeSymbol(trSym) {
					return c.ensureBuiltinErrorType(trSym).ID
				}
			case "ReadonlyMap":
				if len(typeArgs) == 2 {
					return "ReadonlyMap<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Set":
				if len(typeArgs) == 1 {
					return "Set<" + typeArgs[0] + ">"
				}
			case "ReadonlySet":
				if len(typeArgs) == 1 {
					return "ReadonlySet<" + typeArgs[0] + ">"
				}
			case "Promise", "PromiseLike":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			case "Partial":
				if len(typeArgs) == 1 {
					var argNode *ast.Node
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
						argNode = tr.TypeArguments.Nodes[0]
					}
					if res, ok := c.makePartialOrRequiredType(typeArgs[0], true, argNode, subst, 0); ok {
						return res
					}
				}
			case "Required":
				if len(typeArgs) == 1 {
					var argNode *ast.Node
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
						argNode = tr.TypeArguments.Nodes[0]
					}
					if res, ok := c.makePartialOrRequiredType(typeArgs[0], false, argNode, subst, 0); ok {
						return res
					}
				}
			case "Record":
				if len(typeArgs) == 2 {
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
						if keys, allLit := c.extractLiteralStringKeySet(tr.TypeArguments.Nodes[0], subst, 0); allLit && len(keys) > 0 {
							sortedKeys := make([]string, 0, len(keys))
							for k := range keys {
								sortedKeys = append(sortedKeys, k)
							}
							sort.Strings(sortedKeys)
							fields := make([]schema.Field, len(sortedKeys))
							for i, k := range sortedKeys {
								fields[i] = schema.Field{Name: k, Type: typeArgs[1]}
							}
							return c.internStructLit(fields)
						}
					}
					return "Record<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Pick", "Omit":
				if len(typeArgs) == 2 && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
					if keys, allLit := c.extractLiteralStringKeySet(tr.TypeArguments.Nodes[1], subst, 0); allLit {
						if built, ok := c.resolvePickOrOmitType(typeArgs[0], keys, refName == "Omit"); ok {
							return built
						}
					}
				}
			case "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "WorkgroupShared", "BindlessBuffers", "BindlessTextures2D", "PushConstants", "GpuTexture2D":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			case "Query":
				if len(typeArgs) == 1 {
					return "Query<" + typeArgs[0] + ">"
				}
			case "Read", "Write", "Accumulate", "With", "Without", "Changed",
				"Lookup", "EventWriter", "EventReader", "Res", "ResMut", "DecodeResult":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			case "Pair", "CoroStep":
				if len(typeArgs) == 2 {
					return refName + "<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Coroutine":
				switch len(typeArgs) {
				case 0:
					return "Coroutine<YieldWait,void,void>"
				case 1:
					return "Coroutine<" + typeArgs[0] + ",void,void>"
				case 2:
					return "Coroutine<" + typeArgs[0] + "," + typeArgs[1] + ",void>"
				default:
					return "Coroutine<" + typeArgs[0] + "," + typeArgs[1] + "," + typeArgs[2] + ">"
				}
			}
		}
		// Resolve symbol to check user type alias, enum, generic class, or nominal class/interface
		if resolved, ok := c.resolveNamedTypeSym(refSym, typeArgs, tr.TypeArguments, subst, depth); ok {
			return resolved
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindImportType:
		it := node.AsImportTypeNode()
		if it.Qualifier != nil {
			if it.IsTypeOf {
				if qt, ok := c.resolveTypeQueryEntity(it.Qualifier, subst, depth); ok {
					return qt
				}
			} else if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); sym != nil {
				var typeArgs []string
				if it.TypeArguments != nil {
					for _, ta := range it.TypeArguments.Nodes {
						typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
					}
				}
				if resolved, ok := c.resolveNamedTypeSym(sym, typeArgs, it.TypeArguments, subst, depth); ok {
					return resolved
				}
			}
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	}
	t := c.check.GetTypeFromTypeNode(node)
	return c.resolveCheckerType(t, nil, depth+1)
}

func (c *hirCompiler) resolveTypeQueryEntity(exprName *ast.Node, subst map[string]string, depth int) (string, bool) {
	if exprName == nil {
		return "", false
	}
	// Resolve qualified member queries (`typeof b.val`, `typeof a.b.c`, `typeof import("./mod").obj.a`)
	// through the instantiated receiver HIR type FIRST so generic fields, getters, and object literals preserve exact scalars!
	if exprName.Kind == ast.KindQualifiedName {
		var resolveEntityHirType func(en *ast.Node, d int) string
		resolveEntityHirType = func(en *ast.Node, d int) string {
			if en == nil || d > 10 {
				return ""
			}
			if en.Kind == ast.KindQualifiedName {
				qn := en.AsQualifiedName()
				lt := resolveEntityHirType(qn.Left, d+1)
				if lt != "" && lt != "unknown" {
					prop := qn.Right.Text()
					if ft, _ := c.resolveMemberField(lt, prop); ft != "" && ft != "unknown" {
						return ft
					}
					baseLT := types.RemoveNullishUnion(lt)
					if ft, _, ok := compat.ResolveBuiltinField(baseLT, prop); ok && ft != "" && ft != "unknown" {
						return ft
					}
					if td := c.typeByID[baseLT]; td != nil {
						c.ensureTypePopulated(td)
						if m := c.findMethod(td, prop, "method"); m != nil {
							var mp []string
							var mr string
							if fn := c.fnByID[m.FunctionID]; fn != nil {
								for i := 1; i < len(fn.Params); i++ {
									mp = append(mp, fn.Params[i].Type)
								}
								mr = c.ensureFunctionReturnType(fn)
							} else {
								mp, mr = m.ParamTypes, m.ReturnType
							}
							if mr != "" {
								return types.FormatFnSigType(mp, mr)
							}
						}
					}
					if mp, mr, ok := compat.ResolveBuiltinMethod(baseLT, prop); ok && mr != "" {
						return types.FormatFnSigType(mp, mr)
					}
				}
				return ""
			}
			if s := c.resolveSymbol(c.check.GetSymbolAtLocation(en)); s != nil {
				if c.activeScope != nil {
					if b, _ := c.activeScope.lookup(s, en.Text()); b != nil && b.typ != "" && b.typ != "unknown" {
						return b.typ
					}
				}
				if g, ok := c.globalDecls[s]; ok {
					if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
						return gt
					}
				}
				if hf, ok := c.fnBySym[s]; ok {
					c.ensureFunctionReturnType(hf)
					return fnSignatureType(hf)
				}
				if ambDecl, ok := c.ambientFuncDecls[s]; ok {
					sigT, _, _ := c.ambientFuncSignature(ambDecl)
					return sigT
				}
				decl := s.ValueDeclaration
				if decl == nil && len(s.Declarations) > 0 {
					decl = s.Declarations[0]
				}
				if decl != nil {
					switch decl.Kind {
					case ast.KindParameter:
						pd := decl.AsParameterDeclaration()
						if pd.Type != nil {
							pt := c.resolveTypeNode(pd.Type, subst, depth+1)
							if pd.QuestionToken != nil {
								pt = types.AddUndefinedUnion(pt)
							}
							if pt != "" && pt != "unknown" {
								return pt
							}
						}
						if pd.Initializer != nil {
							if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pd.Initializer, subst); it != "" && it != "unknown" {
								return it
							}
						}
					case ast.KindVariableDeclaration:
						vd := decl.AsVariableDeclaration()
						if vd.Type != nil {
							if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
								return vt
							}
						}
						if vd.Initializer != nil {
							if c.activeScope != nil {
								if it := c.inferExprHirType(vd.Initializer, c.activeScope); it != "" && it != "unknown" {
									return it
								}
							}
							if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), vd.Initializer, subst); it != "" && it != "unknown" {
								return it
							}
						}
					}
				}
			}
			return ""
		}
		if qt := resolveEntityHirType(exprName, 0); qt != "" && qt != "unknown" {
			return qt, true
		}
	}
	if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(exprName)); sym != nil {
		if c.activeScope != nil {
			if b, _ := c.activeScope.lookup(sym, schema.EntityNameText(exprName)); b != nil && b.typ != "" && b.typ != "unknown" {
				return b.typ, true
			}
		}
		if g, ok := c.globalDecls[sym]; ok {
			if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
				return gt, true
			}
		}
		if hf, ok := c.fnBySym[sym]; ok {
			c.ensureFunctionReturnType(hf)
			return fnSignatureType(hf), true
		}
		if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
			sigT, _, _ := c.ambientFuncSignature(ambDecl)
			return sigT, true
		}
		decl := sym.ValueDeclaration
		if decl == nil && len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		if decl != nil {
			switch decl.Kind {
			case ast.KindParameter:
				if pd := decl.AsParameterDeclaration(); pd.Type != nil {
					pt := c.resolveTypeNode(pd.Type, subst, depth+1)
					if pd.QuestionToken != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					if pt != "" && pt != "unknown" {
						return pt, true
					}
				}
			case ast.KindVariableDeclaration:
				vd := decl.AsVariableDeclaration()
				if vd.Type != nil {
					if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
						return vt, true
					}
				}
				if vd.Initializer != nil {
					if c.activeScope != nil {
						if it := c.inferExprHirType(vd.Initializer, c.activeScope); it != "" && it != "unknown" {
							return it, true
						}
					}
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), vd.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindPropertyAssignment:
				pa := decl.AsPropertyAssignment()
				if pa.Initializer != nil {
					if c.activeScope != nil {
						if it := c.inferExprHirType(pa.Initializer, c.activeScope); it != "" && it != "unknown" {
							return it, true
						}
					}
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pa.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindShorthandPropertyAssignment:
				if valSym := c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(decl)); valSym != nil {
					if c.activeScope != nil {
						if b, _ := c.activeScope.lookup(valSym, decl.AsShorthandPropertyAssignment().Name().Text()); b != nil && b.typ != "" && b.typ != "unknown" {
							return b.typ, true
						}
					}
					if g, ok := c.globalDecls[valSym]; ok {
						if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
							return gt, true
						}
					}
					if vdecl := valSym.ValueDeclaration; vdecl != nil {
						if vdecl.Kind == ast.KindParameter {
							if pd := vdecl.AsParameterDeclaration(); pd.Type != nil {
								if pt := c.resolveTypeNode(pd.Type, subst, depth+1); pt != "" && pt != "unknown" {
									return pt, true
								}
							}
						} else if vdecl.Kind == ast.KindVariableDeclaration {
							vd := vdecl.AsVariableDeclaration()
							if vd.Type != nil {
								if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
									return vt, true
								}
							}
							if vd.Initializer != nil {
								if it := c.inferStaticInitType(ast.GetSourceFileOfNode(vdecl), vd.Initializer, subst); it != "" && it != "unknown" {
									return it, true
								}
							}
						}
					}
				}
			case ast.KindPropertyDeclaration:
				pd := decl.AsPropertyDeclaration()
				if pd.Type != nil {
					if pt := c.resolveTypeNode(pd.Type, subst, depth+1); pt != "" && pt != "unknown" {
						return pt, true
					}
				}
				if pd.Initializer != nil {
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pd.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindPropertySignature:
				ps := decl.AsPropertySignatureDeclaration()
				if ps.Type != nil {
					pt := c.resolveTypeNode(ps.Type, subst, depth+1)
					if ps.QuestionToken() != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					if pt != "" && pt != "unknown" {
						return pt, true
					}
				}
			case ast.KindGetAccessor:
				ga := decl.AsGetAccessorDeclaration()
				if ga.Type != nil {
					if gt := c.resolveTypeNode(ga.Type, subst, depth+1); gt != "" && gt != "unknown" {
						return gt, true
					}
				}
				if gFn, ok := c.fnBySym[sym]; ok {
					if rt := c.ensureFunctionReturnType(gFn); rt != "" && rt != "unknown" {
						return rt, true
					}
				}
			case ast.KindEnumMember:
				if g, ok := c.globalDecls[sym]; ok {
					if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
						return gt, true
					}
				}
				return enumMemberBackingType(c, c.check, decl), true
			}
		}
	}
	return "", false
}
