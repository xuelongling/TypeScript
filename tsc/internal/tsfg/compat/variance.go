// SPDX-License-Identifier: Apache-2.0
// Generic type parameter variance, invariance detection, and symbolic subclass argument mapping.
package compat

import (
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func IsSyntheticMtp(t string) bool {
	return strings.HasPrefix(t, "__tsfg_mtp_")
}

func (c *Checker) ConcreteTypeArgsInDeclOrder(typeID string, decl *ast.Node) []string {
	subst := c.classTypeSubst[typeID]
	if len(subst) == 0 || decl == nil {
		return nil
	}
	var tpNodes []*ast.Node
	switch decl.Kind {
	case ast.KindClassDeclaration:
		if decl.AsClassDeclaration().TypeParameters != nil {
			tpNodes = decl.AsClassDeclaration().TypeParameters.Nodes
		}
	case ast.KindInterfaceDeclaration:
		if decl.AsInterfaceDeclaration().TypeParameters != nil {
			tpNodes = decl.AsInterfaceDeclaration().TypeParameters.Nodes
		}
	}
	if len(tpNodes) == 0 {
		return nil
	}
	out := make([]string, len(tpNodes))
	for i, tp := range tpNodes {
		if tp.Name() != nil {
			out[i] = subst[tp.Name().Text()]
		}
	}
	return out
}

func (c *Checker) typeNodeReferencesAnyTP(tn *ast.Node, tpSet map[string]bool) bool {
	if tn == nil || len(tpSet) == 0 {
		return false
	}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		if n.Kind == ast.KindTypeReference {
			if tpSet[schema.EntityNameText(n.AsTypeReferenceNode().TypeName)] {
				found = true
				return
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(tn)
	return found
}

func (c *Checker) typeNodeContainsMutableContainer(tn *ast.Node, tpSet map[string]bool, depth int) bool {
	if tn == nil || !c.typeNodeReferencesAnyTP(tn, tpSet) {
		return false
	}
	if depth > 24 {
		return true // fail closed (require invariance) when type nesting exceeds depth cap
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	switch tn.Kind {
	case ast.KindArrayType, ast.KindTupleType:
		return true
	case ast.KindOptionalType:
		return c.typeNodeContainsMutableContainer(tn.AsOptionalTypeNode().Type, tpSet, depth+1)
	case ast.KindRestType:
		return c.typeNodeContainsMutableContainer(tn.AsRestTypeNode().Type, tpSet, depth+1)
	case ast.KindNamedTupleMember:
		return c.typeNodeContainsMutableContainer(tn.AsNamedTupleMember().Type, tpSet, depth+1)
	case ast.KindFunctionType:
		ft := tn.AsFunctionTypeNode()
		if ft.Parameters != nil {
			for _, p := range ft.Parameters.Nodes {
				if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
					return true
				}
			}
		}
		return c.typeNodeContainsMutableContainer(ft.Type, tpSet, depth+1)
	case ast.KindTypeOperator:
		if tn.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			inner := tn.AsTypeOperatorNode().Type
			if inner != nil && inner.Kind == ast.KindArrayType {
				return c.typeNodeContainsMutableContainer(inner.AsArrayTypeNode().ElementType, tpSet, depth+1)
			}
			if inner != nil && inner.Kind == ast.KindTupleType {
				for _, el := range inner.AsTupleTypeNode().Elements.Nodes {
					if c.typeNodeContainsMutableContainer(el, tpSet, depth+1) {
						return true
					}
				}
				return false
			}
			return c.typeNodeContainsMutableContainer(inner, tpSet, depth+1)
		}
		return true
	case ast.KindTypeLiteral:
		tl := tn.AsTypeLiteralNode()
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					if !schema.HasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(ps.Type, tpSet) {
						return true
					}
					if c.typeNodeContainsMutableContainer(ps.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindGetAccessor:
					if c.typeNodeContainsMutableContainer(m.AsGetAccessorDeclaration().Type, tpSet, depth+1) {
						return true
					}
				case ast.KindSetAccessor:
					if c.typeNodeReferencesAnyTP(m, tpSet) {
						return true
					}
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					if ms.Parameters != nil {
						for _, p := range ms.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(ms.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.Parameters != nil {
						for _, p := range cs.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(cs.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
		return false
	case ast.KindUnionType:
		for _, m := range tn.AsUnionTypeNode().Types.Nodes {
			if c.typeNodeContainsMutableContainer(m, tpSet, depth+1) {
				return true
			}
		}
		return false
	case ast.KindIntersectionType:
		for _, m := range tn.AsIntersectionTypeNode().Types.Nodes {
			if c.typeNodeContainsMutableContainer(m, tpSet, depth+1) {
				return true
			}
		}
		return false
	case ast.KindIndexedAccessType, ast.KindConditionalType, ast.KindMappedType:
		return true
	case ast.KindTypeReference:
		tr := tn.AsTypeReferenceNode()
		nm := schema.EntityNameText(tr.TypeName)
		if tpSet[nm] {
			return false
		}
		switch nm {
		case "Array", "Span", "ScratchSpan", "StorageBuffer", "WorkgroupShared", "Set", "Map", "Record":
			return true
		case "ReadonlyArray", "ReadSpan", "ReadScratchSpan", "StorageReadBuffer", "UniformBuffer", "Handle", "Promise", "PromiseLike", "Readonly", "NonNullable", "With", "Without", "Changed":
			if tr.TypeArguments != nil {
				for _, a := range tr.TypeArguments.Nodes {
					if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
						return true
					}
				}
			}
			return false
		}
		if sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			d := sym.ValueDeclaration
			if d == nil && len(sym.Declarations) > 0 {
				d = sym.Declarations[0]
			}
			if d != nil {
				if d.Kind == ast.KindTypeParameter {
					return false
				}
				if d.Kind == ast.KindTypeAliasDeclaration {
					if tad := d.AsTypeAliasDeclaration(); tad.Type != nil {
						aliasTPSet := map[string]bool{}
						if tad.TypeParameters != nil {
							for i, atp := range tad.TypeParameters.Nodes {
								if atp.Name() == nil {
									continue
								}
								atpName := atp.Name().Text()
								if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
									if c.typeNodeReferencesAnyTP(tr.TypeArguments.Nodes[i], tpSet) {
										aliasTPSet[atpName] = true
									}
								} else if def := atp.AsTypeParameterDeclaration().DefaultType; def != nil {
									if c.typeNodeReferencesAnyTP(tad.Type, map[string]bool{atpName: true}) && c.typeNodeContainsMutableContainer(def, aliasTPSet, depth+1) {
										return true
									}
									if c.typeNodeReferencesAnyTP(def, aliasTPSet) {
										aliasTPSet[atpName] = true
									}
								}
							}
						}
						if len(aliasTPSet) > 0 && c.typeNodeContainsMutableContainer(tad.Type, aliasTPSet, depth+1) {
							return true
						}
						if tr.TypeArguments != nil {
							for _, a := range tr.TypeArguments.Nodes {
								if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
									return true
								}
							}
						}
					}
					return false
				}
				var declTPs []*ast.Node
				if d.Kind == ast.KindClassDeclaration && d.AsClassDeclaration().TypeParameters != nil {
					declTPs = d.AsClassDeclaration().TypeParameters.Nodes
				} else if d.Kind == ast.KindInterfaceDeclaration && d.AsInterfaceDeclaration().TypeParameters != nil {
					declTPs = d.AsInterfaceDeclaration().TypeParameters.Nodes
				}
				declRefTPSet := map[string]bool{}
				for i, dtp := range declTPs {
					if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
						a := tr.TypeArguments.Nodes[i]
						if c.typeNodeContainsMutableContainer(a, tpSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(a, tpSet) {
							if dtp.Name() != nil {
								declRefTPSet[dtp.Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(d, i, depth+1) {
								return true
							}
						}
					} else if def := dtp.AsTypeParameterDeclaration().DefaultType; def != nil {
						if c.typeNodeContainsMutableContainer(def, declRefTPSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(def, declRefTPSet) {
							if dtp.Name() != nil {
								declRefTPSet[dtp.Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(d, i, depth+1) {
								return true
							}
						}
					}
				}
				return false
			}
		}
	}
	return false
}

func typeStringContainsIdent(s, ident string) bool {
	if s == "" || ident == "" {
		return false
	}
	for i := 0; i < len(s); {
		if types.IsIdentChar(s[i]) {
			start := i
			for i < len(s) && types.IsIdentChar(s[i]) {
				i++
			}
			if s[start:i] == ident {
				return true
			}
		} else {
			i++
		}
	}
	return false
}

func (c *Checker) checkerTypeRequiresInvarianceForTP(t *checker.Type, tpName string, isMutableSlot bool) bool {
	if t == nil {
		return true
	}
	s := strings.TrimSpace(c.check.TypeToString(t))
	if s == "" || s == "any" || s == "error" {
		return true
	}
	if !typeStringContainsIdent(s, tpName) {
		return false
	}
	if isMutableSlot {
		return true
	}
	// Readonly/covariant slot referencing `tpName`: allow ONLY bare `tpName` (optionally nullable `tpName | undefined | null`).
	parts := types.SplitUnionTopLevel(types.NormalizeTypeText(s))
	if len(parts) == 0 {
		return true
	}
	for _, p := range parts {
		if p == "null" || p == "undefined" || p == tpName {
			continue
		}
		if typeStringContainsIdent(p, tpName) {
			return true
		}
	}
	return false
}

func (c *Checker) symbolicDeclParamRequiresInvariance(decl *ast.Node, tpIndex int) bool {
	return c.symbolicDeclParamRequiresInvarianceDepth(decl, tpIndex, 0)
}

func (c *Checker) symbolicDeclParamRequiresInvarianceDepth(decl *ast.Node, tpIndex int, depth int) bool {
	if decl == nil || depth > 8 || tpIndex < 0 {
		return true
	}
	var tps []*ast.Node
	var hcs *ast.NodeList
	if decl.Kind == ast.KindClassDeclaration {
		cd := decl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			tps = cd.TypeParameters.Nodes
		}
		hcs = cd.HeritageClauses
	} else if decl.Kind == ast.KindInterfaceDeclaration {
		id := decl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			tps = id.TypeParameters.Nodes
		}
		hcs = id.HeritageClauses
	} else {
		return true
	}
	if tpIndex >= len(tps) || tps[tpIndex].Name() == nil {
		return true
	}
	tpName := tps[tpIndex].Name().Text()
	tpSet := map[string]bool{tpName: true}
	if decl.Kind == ast.KindClassDeclaration {
		cd := decl.AsClassDeclaration()
		if c.host.HasValueOrComponentDecorator(decl) {
			return true
		}
		if cd.Members != nil {
			for _, m := range cd.Members.Nodes {
				if schema.HasStaticModifier(m) {
					continue
				}
				switch m.Kind {
				case ast.KindPropertyDeclaration:
					pd := m.AsPropertyDeclaration()
					if pd.Type == nil {
						if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(m), tpName, !schema.HasReadonlyModifier(m)) {
							return true
						}
					} else {
						if !schema.HasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(pd.Type, tpSet) {
							return true
						}
						if c.typeNodeContainsMutableContainer(pd.Type, tpSet, depth+1) {
							return true
						}
					}
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if ga.Type == nil {
						if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(m), tpName, false) {
							return true
						}
					} else if c.typeNodeContainsMutableContainer(ga.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindConstructor:
					ct := m.AsConstructorDeclaration()
					if ct.Parameters != nil {
						for _, p := range ct.Parameters.Nodes {
							if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier != 0 {
								pd := p.AsParameterDeclaration()
								if pd.Type == nil {
									if c.checkerTypeRequiresInvarianceForTP(c.check.GetTypeAtLocation(p), tpName, !schema.HasReadonlyModifier(p)) {
										return true
									}
								} else if (!schema.HasReadonlyModifier(p) && c.typeNodeReferencesAnyTP(pd.Type, tpSet)) ||
									c.typeNodeContainsMutableContainer(pd.Type, tpSet, depth+1) {
									return true
								}
							}
						}
					}
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if sa.Parameters != nil {
						for _, p := range sa.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
				case ast.KindMethodDeclaration:
					md := m.AsMethodDeclaration()
					if md.Parameters != nil {
						for _, p := range md.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if md.Type == nil {
						if sig := c.check.GetSignatureFromDeclaration(m); sig != nil {
							if c.checkerTypeRequiresInvarianceForTP(c.check.GetReturnTypeOfSignature(sig), tpName, false) {
								return true
							}
						}
					} else if c.typeNodeContainsMutableContainer(md.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
	} else {
		id := decl.AsInterfaceDeclaration()
		if id.Members != nil {
			for _, m := range id.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					if (!schema.HasReadonlyModifier(m) && c.typeNodeReferencesAnyTP(ps.Type, tpSet)) ||
						c.typeNodeContainsMutableContainer(ps.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if c.typeNodeContainsMutableContainer(ga.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if sa.Parameters != nil {
						for _, p := range sa.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					if ms.Parameters != nil {
						for _, p := range ms.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(ms.Type, tpSet, depth+1) {
						return true
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.Parameters != nil {
						for _, p := range cs.Parameters.Nodes {
							if c.typeNodeReferencesAnyTP(p.AsParameterDeclaration().Type, tpSet) {
								return true
							}
						}
					}
					if c.typeNodeContainsMutableContainer(cs.Type, tpSet, depth+1) {
						return true
					}
				}
			}
		}
	}
	// Check heritage type arguments unconditionally (including omitted defaulted base type params!):
	// 1. Mutable containers passed to ANY base (`RSub<T, U> extends CovWrap<T[]>`) make T invariant.
	// 2. Any argument referencing T passed into an invariant base parameter makes T invariant.
	if hcs != nil {
		for _, hc := range hcs.Nodes {
			h := hc.AsHeritageClause()
			if h.Types == nil {
				continue
			}
			for _, bt := range h.Types.Nodes {
				ext := bt.AsExpressionWithTypeArguments()
				if ext == nil || ext.Expression == nil || ext.TypeArguments == nil {
					continue
				}
				var baseDecl *ast.Node
				if sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(ext.Expression)); sym != nil {
					baseDecl = sym.ValueDeclaration
					if baseDecl == nil && len(sym.Declarations) > 0 {
						baseDecl = sym.Declarations[0]
					}
				}
				var baseTPs []*ast.Node
				if baseDecl != nil {
					if baseDecl.Kind == ast.KindClassDeclaration && baseDecl.AsClassDeclaration().TypeParameters != nil {
						baseTPs = baseDecl.AsClassDeclaration().TypeParameters.Nodes
					} else if baseDecl.Kind == ast.KindInterfaceDeclaration && baseDecl.AsInterfaceDeclaration().TypeParameters != nil {
						baseTPs = baseDecl.AsInterfaceDeclaration().TypeParameters.Nodes
					}
				}
				baseRefTPSet := map[string]bool{}
				for argIdx, ta := range ext.TypeArguments.Nodes {
					if c.typeNodeContainsMutableContainer(ta, tpSet, depth+1) {
						return true
					}
					if c.typeNodeReferencesAnyTP(ta, tpSet) {
						if argIdx < len(baseTPs) && baseTPs[argIdx].Name() != nil {
							baseRefTPSet[baseTPs[argIdx].Name().Text()] = true
						}
						if baseDecl == nil || c.symbolicDeclParamRequiresInvarianceDepth(baseDecl, argIdx, depth+1) {
							return true
						}
					}
				}
				for argIdx := len(ext.TypeArguments.Nodes); argIdx < len(baseTPs); argIdx++ {
					if def := baseTPs[argIdx].AsTypeParameterDeclaration().DefaultType; def != nil {
						if c.typeNodeContainsMutableContainer(def, baseRefTPSet, depth+1) {
							return true
						}
						if c.typeNodeReferencesAnyTP(def, baseRefTPSet) {
							if baseTPs[argIdx].Name() != nil {
								baseRefTPSet[baseTPs[argIdx].Name().Text()] = true
							}
							if c.symbolicDeclParamRequiresInvarianceDepth(baseDecl, argIdx, depth+1) {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

func (c *Checker) mapSymbolicSubclassArgsToBase(subDecl *ast.Node, subArgs []string, baseDecl *ast.Node, depth int) ([]string, bool) {
	if subDecl == nil || baseDecl == nil || depth > 8 {
		return nil, false
	}
	if subDecl == baseDecl {
		return subArgs, true
	}
	curSubst := map[string]string{}
	var curTPs []*ast.Node
	var hcs *ast.NodeList
	if subDecl.Kind == ast.KindClassDeclaration {
		cd := subDecl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			curTPs = cd.TypeParameters.Nodes
		}
		hcs = cd.HeritageClauses
	} else if subDecl.Kind == ast.KindInterfaceDeclaration {
		id := subDecl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			curTPs = id.TypeParameters.Nodes
		}
		hcs = id.HeritageClauses
	}
	for i, tp := range curTPs {
		if i < len(subArgs) && tp.Name() != nil {
			curSubst[tp.Name().Text()] = subArgs[i]
		}
	}
	if hcs == nil {
		return nil, false
	}
	for _, hc := range hcs.Nodes {
		h := hc.AsHeritageClause()
		if h.Types == nil {
			continue
		}
		for _, bt := range h.Types.Nodes {
			ext := bt.AsExpressionWithTypeArguments()
			if ext == nil || ext.Expression == nil {
				continue
			}
			sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(ext.Expression))
			if sym == nil {
				continue
			}
			parentDecl := sym.ValueDeclaration
			if parentDecl == nil && len(sym.Declarations) > 0 {
				parentDecl = sym.Declarations[0]
			}
			if parentDecl == nil {
				continue
			}
			var parentTPs []*ast.Node
			if parentDecl.Kind == ast.KindClassDeclaration && parentDecl.AsClassDeclaration().TypeParameters != nil {
				parentTPs = parentDecl.AsClassDeclaration().TypeParameters.Nodes
			} else if parentDecl.Kind == ast.KindInterfaceDeclaration && parentDecl.AsInterfaceDeclaration().TypeParameters != nil {
				parentTPs = parentDecl.AsInterfaceDeclaration().TypeParameters.Nodes
			}
			nextArgs := make([]string, len(parentTPs))
			for i, ptp := range parentTPs {
				if ext.TypeArguments != nil && i < len(ext.TypeArguments.Nodes) {
					nextArgs[i] = c.host.ResolveTypeNode(ext.TypeArguments.Nodes[i], curSubst, 0)
				} else if def := ptp.AsTypeParameterDeclaration().DefaultType; def != nil {
					nextArgs[i] = c.host.ResolveTypeNode(def, curSubst, 0)
				} else {
					nextArgs[i] = "unknown"
				}
			}
			if mapped, ok := c.mapSymbolicSubclassArgsToBase(parentDecl, nextArgs, baseDecl, depth+1); ok {
				return mapped, true
			}
		}
	}
	return nil, false
}

func (c *Checker) collectInvariantlyFixedTypeParams(tn *ast.Node, curTPs map[string]bool, fixed map[string]bool, isMutableSlot bool, depth int) {
	if tn == nil || depth > 12 {
		return
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	switch tn.Kind {
	case ast.KindTypeReference:
		tr := tn.AsTypeReferenceNode()
		nm := schema.EntityNameText(tr.TypeName)
		if curTPs[nm] {
			if isMutableSlot {
				fixed[nm] = true
			}
			return
		}
		// Type aliases propagate invariance ONLY for parameters used invariantly under `isMutableSlot`.
		if sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
				tad := aliasDecl.AsTypeAliasDeclaration()
				if tad.Type != nil && tad.TypeParameters != nil && tr.TypeArguments != nil {
					aliasTPs := map[string]bool{}
					aliasNames := make([]string, len(tad.TypeParameters.Nodes))
					for i, tp := range tad.TypeParameters.Nodes {
						if tp.Name() != nil {
							aliasNames[i] = tp.Name().Text()
							aliasTPs[aliasNames[i]] = true
						}
					}
					aliasFixed := map[string]bool{}
					c.collectInvariantlyFixedTypeParams(tad.Type, aliasTPs, aliasFixed, isMutableSlot, depth+1)
					for i, aname := range aliasNames {
						if aliasFixed[aname] && i < len(tr.TypeArguments.Nodes) {
							c.collectInvariantlyFixedTypeParams(tr.TypeArguments.Nodes[i], curTPs, fixed, true, depth+1)
						}
					}
				}
				return
			}
		}
		// ONLY strictly invariant mutable builtin containers (`Array`, `Span`, `Set`, `Map`, `StorageBuffer`, `Write`)
		// fix type parameters against widening/narrowing upcasts. Covariant/read-only wrappers (`ReadonlyArray`,
		// `ReadSpan`, `StorageReadBuffer`, `UniformBuffer`, `Handle`, `Promise`, `PromiseLike`, `Read`, `Query`,
		// `Readonly`, `Partial`, `Required`, etc.) are NOT invariant and MUST NOT fix type parameters!
		switch nm {
		case "Array", "Span", "ScratchSpan", "Set", "Map", "StorageBuffer", "WorkgroupShared", "Write":
			if tr.TypeArguments != nil {
				for _, arg := range tr.TypeArguments.Nodes {
					c.collectInvariantlyFixedTypeParams(arg, curTPs, fixed, true, depth+1)
				}
			}
			return
		}
		if tr.TypeArguments != nil {
			if sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				var targetDecl *ast.Node
				var targetTPs []*ast.Node
				if d := c.classDecls[sym]; d != nil {
					targetDecl = d
					if tp := d.AsClassDeclaration().TypeParameters; tp != nil {
						targetTPs = tp.Nodes
					}
				} else if d := c.ifaceDecls[sym]; d != nil {
					targetDecl = d
					if tp := d.AsInterfaceDeclaration().TypeParameters; tp != nil {
						targetTPs = tp.Nodes
					}
				}
				if targetDecl != nil && len(targetTPs) > 0 {
					invUsed := c.declTypeParamsInjectivelyUsed(targetDecl, depth+1)
					for i, tp := range targetTPs {
						if tp.Name() != nil && invUsed[tp.Name().Text()] && i < len(tr.TypeArguments.Nodes) {
							c.collectInvariantlyFixedTypeParams(tr.TypeArguments.Nodes[i], curTPs, fixed, true, depth+1)
						}
					}
				}
			}
		}
	case ast.KindArrayType:
		c.collectInvariantlyFixedTypeParams(tn.AsArrayTypeNode().ElementType, curTPs, fixed, true, depth+1)
	case ast.KindTupleType:
		for _, el := range tn.AsTupleTypeNode().Elements.Nodes {
			c.collectInvariantlyFixedTypeParams(el, curTPs, fixed, true, depth+1)
		}
		// TypeOperator (`readonly T[]` / `readonly [T]` / `keyof T`), UnionType (`T | i8`), IntersectionType,
		// ConditionalType, IndexedAccessType, MappedType, and FunctionType are NOT invariant and intentionally NOT propagated!
	}
}

// declTypeParamsInjectivelyUsed returns the subset of a class or interface declaration's type parameters
// that appear in a strictly INVARIANT position in its own required non-readonly fields, invariant container
// members, or invariant heritage clauses (preventing covariant/bivariant upcast -> unsafe downcast confusion).
func (c *Checker) declTypeParamsInjectivelyUsed(decl *ast.Node, depth int) map[string]bool {
	if decl == nil || depth > 12 {
		return nil
	}
	if cached, ok := c.declInjectiveTPs[decl]; ok {
		return cached
	}
	if c.declInjectiveActive[decl] {
		return nil
	}
	c.declInjectiveActive[decl] = true
	defer delete(c.declInjectiveActive, decl)

	tpSet := map[string]bool{}
	var members []*ast.Node
	var hcs []*ast.Node
	switch decl.Kind {
	case ast.KindClassDeclaration:
		cd := decl.AsClassDeclaration()
		if cd.TypeParameters != nil {
			for _, tp := range cd.TypeParameters.Nodes {
				if tp.Name() != nil {
					tpSet[tp.Name().Text()] = true
				}
			}
		}
		if cd.Members != nil {
			members = cd.Members.Nodes
		}
		if cd.HeritageClauses != nil {
			hcs = cd.HeritageClauses.Nodes
		}
	case ast.KindInterfaceDeclaration:
		id := decl.AsInterfaceDeclaration()
		if id.TypeParameters != nil {
			for _, tp := range id.TypeParameters.Nodes {
				if tp.Name() != nil {
					tpSet[tp.Name().Text()] = true
				}
			}
		}
		if id.Members != nil {
			members = id.Members.Nodes
		}
		if id.HeritageClauses != nil {
			hcs = id.HeritageClauses.Nodes
		}
	default:
		return nil
	}
	if len(tpSet) == 0 {
		return nil
	}
	used := map[string]bool{}
	for _, m := range members {
		if schema.HasStaticModifier(m) {
			continue
		}
		switch m.Kind {
		case ast.KindPropertyDeclaration:
			pd := m.AsPropertyDeclaration()
			if pd.QuestionToken() == nil && pd.Type != nil {
				c.collectInvariantlyFixedTypeParams(pd.Type, tpSet, used, !schema.HasReadonlyModifier(m), depth+1)
			}
		case ast.KindPropertySignature:
			ps := m.AsPropertySignatureDeclaration()
			if ps.QuestionToken() == nil && ps.Type != nil {
				c.collectInvariantlyFixedTypeParams(ps.Type, tpSet, used, !schema.HasReadonlyModifier(m), depth+1)
			}
		case ast.KindConstructor:
			ctor := m.AsConstructorDeclaration()
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					pd := p.AsParameterDeclaration()
					if p.ModifierFlags()&(ast.ModifierFlagsPublic|ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected|ast.ModifierFlagsReadonly) != 0 &&
						pd.QuestionToken == nil && pd.Type != nil {
						isMut := p.ModifierFlags()&ast.ModifierFlagsReadonly == 0
						c.collectInvariantlyFixedTypeParams(pd.Type, tpSet, used, isMut, depth+1)
					}
				}
			}
		case ast.KindGetAccessor:
			// Getters are covariant at the top level, so only nested invariant containers (e.g. `get arr(): Array<T>`) fix T.
			ga := m.AsGetAccessorDeclaration()
			if ga.Type != nil {
				c.collectInvariantlyFixedTypeParams(ga.Type, tpSet, used, false, depth+1)
			}
			// SetAccessor, MethodDeclaration, and MethodSignature are contravariant/covariant/bivariant in TS
			// and NEVER establish invariant type-parameter equality for generic downcasts!
		}
	}
	for _, hcNode := range hcs {
		hc := hcNode.AsHeritageClause()
		if hc.Types == nil {
			continue
		}
		for _, tNode := range hc.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			if ewt == nil || ewt.Expression == nil || ewt.TypeArguments == nil {
				continue
			}
			sym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if sym == nil {
				continue
			}
			var bDecl *ast.Node
			var bTPs []*ast.Node
			if d := c.classDecls[sym]; d != nil {
				bDecl = d
				if tp := d.AsClassDeclaration().TypeParameters; tp != nil {
					bTPs = tp.Nodes
				}
			} else if d := c.ifaceDecls[sym]; d != nil {
				bDecl = d
				if tp := d.AsInterfaceDeclaration().TypeParameters; tp != nil {
					bTPs = tp.Nodes
				}
			}
			if bDecl != nil && len(bTPs) > 0 {
				bUsed := c.declTypeParamsInjectivelyUsed(bDecl, depth+1)
				for i, tp := range bTPs {
					if tp.Name() != nil && bUsed[tp.Name().Text()] && i < len(ewt.TypeArguments.Nodes) {
						c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[i], tpSet, used, true, depth+1)
					}
				}
			}
		}
	}
	c.declInjectiveTPs[decl] = used
	return used
}

func (c *Checker) fixedIfaceTypeParamsFromTarget(ifaceDecl *ast.Node, targetIfaceDecl *ast.Node, targetFixed map[string]bool, depth int) (map[string]bool, bool) {
	if ifaceDecl == nil || targetIfaceDecl == nil || depth > 16 {
		return nil, false
	}
	if ifaceDecl == targetIfaceDecl {
		out := map[string]bool{}
		for k, v := range targetFixed {
			out[k] = v
		}
		return out, true
	}
	if ifaceDecl.Kind != ast.KindInterfaceDeclaration {
		return nil, false
	}
	idDecl := ifaceDecl.AsInterfaceDeclaration()
	curTPSet := map[string]bool{}
	if idDecl.TypeParameters != nil {
		for _, tp := range idDecl.TypeParameters.Nodes {
			if tp.Name() != nil {
				curTPSet[tp.Name().Text()] = true
			}
		}
	}
	if idDecl.HeritageClauses == nil {
		return nil, false
	}
	for _, hc := range idDecl.HeritageClauses.Nodes {
		h := hc.AsHeritageClause()
		if h.Token != ast.KindExtendsKeyword || h.Types == nil {
			continue
		}
		for _, tNode := range h.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			if ewt == nil || ewt.Expression == nil {
				continue
			}
			bSym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if bSym == nil {
				continue
			}
			bDecl := c.ifaceDecls[bSym]
			if bDecl == nil {
				continue
			}
			parentFixed, ok := c.fixedIfaceTypeParamsFromTarget(bDecl, targetIfaceDecl, targetFixed, depth+1)
			if !ok {
				continue
			}
			out := map[string]bool{}
			if bTPs := bDecl.AsInterfaceDeclaration().TypeParameters; bTPs != nil && ewt.TypeArguments != nil {
				for j, tp := range bTPs.Nodes {
					if tp.Name() != nil && parentFixed[tp.Name().Text()] && j < len(ewt.TypeArguments.Nodes) {
						c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[j], curTPSet, out, true, 0)
					}
				}
			}
			return out, true
		}
	}
	return nil, false
}

func (c *Checker) allClassTypeParamsFixedByInterface(subTD, ifaceTD *schema.TypeDecl) bool {
	if subTD == nil || ifaceTD == nil {
		return false
	}
	if len(c.classTypeSubst[subTD.ID]) == 0 {
		return true
	}
	if ifaceTD.Kind != "interface" {
		return false
	}
	targetIfaceDecl := c.classDeclByTypeID[ifaceTD.ID]
	if targetIfaceDecl == nil || targetIfaceDecl.Kind != ast.KindInterfaceDeclaration {
		return false
	}
	subDecl := c.classDeclByTypeID[subTD.ID]
	if subDecl == nil || subDecl.Kind != ast.KindClassDeclaration {
		return false
	}
	cd := subDecl.AsClassDeclaration()
	if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
		return true
	}
	targetFixed := map[string]bool{}
	for k, v := range c.declTypeParamsInjectivelyUsed(targetIfaceDecl, 0) {
		targetFixed[k] = v
	}
	type heritageStep struct {
		curTPs  map[string]bool
		baseTPs []string
		extArgs []*ast.Node
	}
	var steps []heritageStep
	cur := subTD
	for depth := 0; depth < 16 && cur != nil; depth++ {
		curDecl := c.classDeclByTypeID[cur.ID]
		if curDecl == nil || curDecl.Kind != ast.KindClassDeclaration {
			return false
		}
		curCD := curDecl.AsClassDeclaration()
		curTPSet := map[string]bool{}
		if curCD.TypeParameters != nil {
			for _, tp := range curCD.TypeParameters.Nodes {
				if tp.Name() != nil {
					curTPSet[tp.Name().Text()] = true
				}
			}
		}
		// Check if `cur` declares `implements ...` reaching `targetIfaceDecl` AND fixing type params!
		if curCD.HeritageClauses != nil {
			for _, hc := range curCD.HeritageClauses.Nodes {
				h := hc.AsHeritageClause()
				if h.Token != ast.KindImplementsKeyword || h.Types == nil {
					continue
				}
				for _, tNode := range h.Types.Nodes {
					ewt := tNode.AsExpressionWithTypeArguments()
					if ewt == nil || ewt.Expression == nil {
						continue
					}
					iSym := c.host.ResolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
					if iSym == nil {
						continue
					}
					iDecl := c.ifaceDecls[iSym]
					if iDecl == nil {
						continue
					}
					ifaceFixed, ok := c.fixedIfaceTypeParamsFromTarget(iDecl, targetIfaceDecl, targetFixed, 0)
					if !ok {
						continue
					}
					fixed := map[string]bool{}
					if iTPs := iDecl.AsInterfaceDeclaration().TypeParameters; iTPs != nil && ewt.TypeArguments != nil {
						for j, tp := range iTPs.Nodes {
							if tp.Name() != nil && ifaceFixed[tp.Name().Text()] && j < len(ewt.TypeArguments.Nodes) {
								c.collectInvariantlyFixedTypeParams(ewt.TypeArguments.Nodes[j], curTPSet, fixed, true, 0)
							}
						}
					}
					for i := len(steps) - 1; i >= 0; i-- {
						st := steps[i]
						nextFixed := map[string]bool{}
						for j, bname := range st.baseTPs {
							if bname != "" && fixed[bname] && j < len(st.extArgs) {
								c.collectInvariantlyFixedTypeParams(st.extArgs[j], st.curTPs, nextFixed, true, 0)
							}
						}
						fixed = nextFixed
					}
					allOk := true
					for _, tp := range cd.TypeParameters.Nodes {
						if tp.Name() != nil && !fixed[tp.Name().Text()] {
							allOk = false
							break
						}
					}
					if allOk {
						return true
					}
				}
			}
		}
		if cur.BaseClass == "" {
			break
		}
		baseTD := c.typeByID[cur.BaseClass]
		if baseTD == nil {
			break
		}
		baseDecl := c.classDeclByTypeID[baseTD.ID]
		if baseDecl == nil || baseDecl.Kind != ast.KindClassDeclaration {
			break
		}
		var baseTPNames []string
		if btp := baseDecl.AsClassDeclaration().TypeParameters; btp != nil {
			for _, tp := range btp.Nodes {
				if tp.Name() != nil {
					baseTPNames = append(baseTPNames, tp.Name().Text())
				} else {
					baseTPNames = append(baseTPNames, "")
				}
			}
		}
		var extArgs []*ast.Node
		if curCD.HeritageClauses != nil {
			for _, hc := range curCD.HeritageClauses.Nodes {
				h := hc.AsHeritageClause()
				if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
					if ext := h.Types.Nodes[0].AsExpressionWithTypeArguments(); ext != nil && ext.TypeArguments != nil {
						extArgs = ext.TypeArguments.Nodes
					}
					break
				}
			}
		}
		steps = append(steps, heritageStep{curTPs: curTPSet, baseTPs: baseTPNames, extArgs: extArgs})
		cur = baseTD
	}
	return false
}

func (c *Checker) allClassTypeParamsFixedByAncestor(subTD, ancTD *schema.TypeDecl) bool {
	if subTD == nil || ancTD == nil {
		return false
	}
	if len(c.classTypeSubst[subTD.ID]) == 0 {
		return true
	}
	subDecl := c.classDeclByTypeID[subTD.ID]
	if subDecl == nil || subDecl.Kind != ast.KindClassDeclaration {
		return false
	}
	cd := subDecl.AsClassDeclaration()
	if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
		return true
	}
	type heritageStep struct {
		curTPs  map[string]bool
		baseTPs []string
		extArgs []*ast.Node
	}
	var steps []heritageStep
	cur := subTD
	for depth := 0; depth < 16 && cur != nil && cur.ID != ancTD.ID; depth++ {
		if cur.BaseClass == "" {
			return false
		}
		curDecl := c.classDeclByTypeID[cur.ID]
		baseTD := c.typeByID[cur.BaseClass]
		if curDecl == nil || curDecl.Kind != ast.KindClassDeclaration || baseTD == nil {
			return false
		}
		baseDecl := c.classDeclByTypeID[baseTD.ID]
		if baseDecl == nil || baseDecl.Kind != ast.KindClassDeclaration {
			return false
		}
		curTPSet := map[string]bool{}
		if ctp := curDecl.AsClassDeclaration().TypeParameters; ctp != nil {
			for _, tp := range ctp.Nodes {
				if tp.Name() != nil {
					curTPSet[tp.Name().Text()] = true
				}
			}
		}
		var baseTPNames []string
		if btp := baseDecl.AsClassDeclaration().TypeParameters; btp != nil {
			for _, tp := range btp.Nodes {
				if tp.Name() != nil {
					baseTPNames = append(baseTPNames, tp.Name().Text())
				} else {
					baseTPNames = append(baseTPNames, "")
				}
			}
		}
		var extArgs []*ast.Node
		if hcs := curDecl.AsClassDeclaration().HeritageClauses; hcs != nil {
			for _, hc := range hcs.Nodes {
				h := hc.AsHeritageClause()
				if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
					if ext := h.Types.Nodes[0].AsExpressionWithTypeArguments(); ext != nil && ext.TypeArguments != nil {
						extArgs = ext.TypeArguments.Nodes
					}
					break
				}
			}
		}
		steps = append(steps, heritageStep{curTPs: curTPSet, baseTPs: baseTPNames, extArgs: extArgs})
		cur = baseTD
	}
	if cur == nil || cur.ID != ancTD.ID {
		return false
	}
	// Propagate injectively-fixed type parameters BACKWARD from concrete ancTD (using ONLY its injectively-used params) down to subTD.
	fixed := map[string]bool{}
	if ancDecl := c.classDeclByTypeID[ancTD.ID]; ancDecl != nil && ancDecl.Kind == ast.KindClassDeclaration {
		for k, v := range c.declTypeParamsInjectivelyUsed(ancDecl, 0) {
			fixed[k] = v
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		st := steps[i]
		nextFixed := map[string]bool{}
		for j, bname := range st.baseTPs {
			if bname != "" && fixed[bname] && j < len(st.extArgs) {
				c.collectInvariantlyFixedTypeParams(st.extArgs[j], st.curTPs, nextFixed, true, 0)
			}
		}
		fixed = nextFixed
	}
	for _, tp := range cd.TypeParameters.Nodes {
		if tp.Name() != nil && !fixed[tp.Name().Text()] {
			return false
		}
	}
	return true
}
