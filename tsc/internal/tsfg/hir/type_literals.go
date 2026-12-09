// SPDX-License-Identifier: Apache-2.0
// Literal type-tag propagation, TypeNode extends checks, and alias expansion.
package hir

import (
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func canonicalLitSubstKey(tps []*ast.Node, litSubst map[string][]string) string {
	if len(litSubst) == 0 {
		return ""
	}
	var b strings.Builder
	wrote := false
	for _, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		k := tp.Name().Text()
		tags := litSubst[k]
		if len(tags) == 0 {
			continue
		}
		if wrote {
			b.WriteByte(';')
		}
		wrote = true
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strings.Join(tags, "|"))
	}
	return b.String()
}

func (c *hirCompiler) buildLitSubstForArgs(tps []*ast.Node, taList *ast.NodeList, chkArgs []*checker.Type) map[string][]string {
	if len(tps) == 0 {
		return nil
	}
	out := map[string][]string{}
	for i, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		var tags []string
		var ok bool
		if taList != nil && i < len(taList.Nodes) {
			tags, ok = c.extractTypeNodeLiteralTags(taList.Nodes[i], c.activeLitSubst, 0)
			if (!ok || len(tags) == 0) && i < len(chkArgs) && chkArgs[i] != nil {
				tags, ok = checkerTypeLiteralTagsWithCheck(c.check, chkArgs[i])
			}
		} else if i < len(chkArgs) && chkArgs[i] != nil {
			tags, ok = checkerTypeLiteralTagsWithCheck(c.check, chkArgs[i])
		} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
			tags, ok = c.extractTypeNodeLiteralTags(def, c.activeLitSubst, 0)
		}
		if ok && len(tags) > 0 {
			cp := append([]string(nil), tags...)
			sort.Strings(cp)
			out[tp.Name().Text()] = cp
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *hirCompiler) inheritFieldLiterals(dstTypeID, srcTypeID, fieldName string) {
	if dstTypeID == "" || srcTypeID == "" || fieldName == "" {
		return
	}
	if c.typeFieldHasNonLit[srcTypeID] != nil && c.typeFieldHasNonLit[srcTypeID][fieldName] {
		c.recordSingleFieldLiterals(dstTypeID, fieldName, nil)
	}
	if c.typeFieldLiterals[srcTypeID] != nil {
		if litSet := c.typeFieldLiterals[srcTypeID][fieldName]; len(litSet) > 0 {
			tags := make([]string, 0, len(litSet))
			for tg := range litSet {
				tags = append(tags, tg)
			}
			sort.Strings(tags)
			c.recordSingleFieldLiterals(dstTypeID, fieldName, tags)
		}
	}
}

func allBareNumericLitTags(tags []string) bool {
	if len(tags) == 0 {
		return false
	}
	for _, tg := range tags {
		if !strings.HasPrefix(tg, "n:") {
			return false
		}
	}
	return true
}

func (c *hirCompiler) typeNodeHasNumericLiteral(n *ast.Node, nodeSubst map[string]typeNodeBinding, depth int) bool {
	if n == nil || depth > 12 {
		return false
	}
	switch n.Kind {
	case ast.KindLiteralType:
		lt := n.AsLiteralTypeNode()
		if lt.Literal != nil {
			if lt.Literal.Kind == ast.KindNumericLiteral {
				return true
			}
			if lt.Literal.Kind == ast.KindPrefixUnaryExpression {
				pu := lt.Literal.AsPrefixUnaryExpression()
				return pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral
			}
		}
		return false
	case ast.KindParenthesizedType:
		return c.typeNodeHasNumericLiteral(n.AsParenthesizedTypeNode().Type, nodeSubst, depth+1)
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if b, ok := nodeSubst[tr.TypeName.Text()]; ok && b.node != nil {
				return c.typeNodeHasNumericLiteral(b.node, b.nodes, depth+1)
			}
		}
		if tr.TypeArguments != nil {
			for _, ta := range tr.TypeArguments.Nodes {
				if c.typeNodeHasNumericLiteral(ta, nodeSubst, depth+1) {
					return true
				}
			}
		}
		if c != nil && c.check != nil && tr.TypeName != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				if ad := c.findUserTypeAliasDecl(sym); ad != nil {
					return c.typeNodeHasNumericLiteral(ad.AsTypeAliasDeclaration().Type, nil, depth+1)
				}
			}
		}
		return false
	}
	found := false
	n.ForEachChild(func(ch *ast.Node) bool {
		if !found && c.typeNodeHasNumericLiteral(ch, nodeSubst, depth+1) {
			found = true
			return true
		}
		return false
	})
	return found
}

func (c *hirCompiler) findUserTypeAliasDecl(sym *ast.Symbol) *ast.Node {
	if c == nil || sym == nil {
		return nil
	}
	if ad, ok := c.typeAliases[sym]; ok && ad != nil {
		return ad
	}
	for _, d := range sym.Declarations {
		if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
			if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !prelude.IsPath(dsf.FileName()) {
				return d
			}
		}
	}
	return nil
}

func (c *hirCompiler) expandTypeNodeAliasOnce(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) (*ast.Node, map[string]string, map[string][]string, map[string]typeNodeBinding, bool) {
	if n == nil || depth > 16 {
		return n, subst, lit, nodes, false
	}
	unwrapped := false
	for n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
		unwrapped = true
		if n == nil {
			return nil, subst, lit, nodes, unwrapped
		}
	}
	if n.Kind != ast.KindTypeReference {
		return n, subst, lit, nodes, unwrapped
	}
	tr := n.AsTypeReferenceNode()
	if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
		if b, ok := nodes[tr.TypeName.Text()]; ok && b.node != nil {
			return b.node, b.subst, b.lit, b.nodes, true
		}
	}
	if c == nil || c.check == nil || tr.TypeName == nil {
		return n, subst, lit, nodes, unwrapped
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
	if sym == nil {
		return n, subst, lit, nodes, unwrapped
	}
	aliasDecl := c.findUserTypeAliasDecl(sym)
	if aliasDecl == nil {
		return n, subst, lit, nodes, unwrapped
	}
	ad := aliasDecl.AsTypeAliasDeclaration()
	if ad.Type == nil {
		return n, subst, lit, nodes, unwrapped
	}
	childSubst := map[string]string{}
	childLit := map[string][]string{}
	childNodes := map[string]typeNodeBinding{}
	isLocal := aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock
	if isLocal {
		for k, v := range subst {
			childSubst[k] = v
		}
		for k, v := range lit {
			childLit[k] = v
		}
		for k, v := range nodes {
			childNodes[k] = v
		}
	}
	if ad.TypeParameters != nil {
		for i, tp := range ad.TypeParameters.Nodes {
			if tp.Name() == nil {
				continue
			}
			tpName := tp.Name().Text()
			var rawArg *ast.Node
			if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
				rawArg = tr.TypeArguments.Nodes[i]
			} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
				rawArg = def
			}
			if rawArg != nil {
				childNodes[tpName] = typeNodeBinding{node: rawArg, subst: subst, lit: lit, nodes: nodes}
				if rt := c.resolveTypeNodeInCtx(rawArg, subst, lit, nodes, depth+1); rt != "" && rt != "unknown" {
					childSubst[tpName] = rt
				}
				if tags, okL := c.extractTypeNodeLiteralTags(rawArg, lit, 0); okL && len(tags) > 0 {
					childLit[tpName] = tags
				}
			}
		}
	}
	return ad.Type, childSubst, childLit, childNodes, true
}

func (c *hirCompiler) serializeTypeNodeWithSubst(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) string {
	if n == nil || depth > 16 {
		return ""
	}
	for n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
		if n == nil {
			return ""
		}
	}
	switch n.Kind {
	case ast.KindLiteralType:
		return schema.TrimmedNodeText(ast.GetSourceFileOfNode(n), n)
	case ast.KindUnionType:
		ut := n.AsUnionTypeNode()
		if ut.Types == nil {
			return ""
		}
		parts := make([]string, 0, len(ut.Types.Nodes))
		for _, arm := range ut.Types.Nodes {
			parts = append(parts, c.serializeTypeNodeWithSubst(arm, subst, lit, nodes, depth+1))
		}
		return "(" + strings.Join(parts, "|") + ")"
	case ast.KindIntersectionType:
		it := n.AsIntersectionTypeNode()
		if it.Types == nil {
			return ""
		}
		parts := make([]string, 0, len(it.Types.Nodes))
		for _, arm := range it.Types.Nodes {
			parts = append(parts, c.serializeTypeNodeWithSubst(arm, subst, lit, nodes, depth+1))
		}
		return "(" + strings.Join(parts, "&") + ")"
	case ast.KindTupleType:
		tt := n.AsTupleTypeNode()
		var parts []string
		if tt.Elements != nil {
			for _, el := range tt.Elements.Nodes {
				if el.Kind == ast.KindNamedTupleMember {
					nm := el.AsNamedTupleMember()
					q := ""
					if nm.QuestionToken != nil {
						q = "?"
					}
					parts = append(parts, q+c.serializeTypeNodeWithSubst(nm.Type, subst, lit, nodes, depth+1))
				} else if el.Kind == ast.KindOptionalType {
					parts = append(parts, "?"+c.serializeTypeNodeWithSubst(el.AsOptionalTypeNode().Type, subst, lit, nodes, depth+1))
				} else if el.Kind == ast.KindRestType {
					parts = append(parts, "..."+c.serializeTypeNodeWithSubst(el.AsRestTypeNode().Type, subst, lit, nodes, depth+1))
				} else {
					parts = append(parts, c.serializeTypeNodeWithSubst(el, subst, lit, nodes, depth+1))
				}
			}
		}
		return "[" + strings.Join(parts, ",") + "]"
	case ast.KindArrayType:
		return c.serializeTypeNodeWithSubst(n.AsArrayTypeNode().ElementType, subst, lit, nodes, depth+1) + "[]"
	case ast.KindTypeOperator:
		to := n.AsTypeOperatorNode()
		return fmt.Sprintf("op%d(%s)", to.Operator, c.serializeTypeNodeWithSubst(to.Type, subst, lit, nodes, depth+1))
	case ast.KindTypeLiteral:
		tl := n.AsTypeLiteralNode()
		var parts []string
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				if m.Kind == ast.KindPropertySignature {
					ps := m.AsPropertySignatureDeclaration()
					nm, _ := schema.SafePropNameText(ps.Name())
					ro := ""
					if m.ModifierFlags()&ast.ModifierFlagsReadonly != 0 {
						ro = "ro:"
					}
					q := ""
					if ps.QuestionToken() != nil {
						q = "?"
					}
					parts = append(parts, ro+nm+q+":"+c.serializeTypeNodeWithSubst(ps.Type, subst, lit, nodes, depth+1))
				} else {
					parts = append(parts, schema.TrimmedNodeText(ast.GetSourceFileOfNode(m), m))
				}
			}
		}
		return "{" + strings.Join(parts, ";") + "}"
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			nm := tr.TypeName.Text()
			if b, ok := nodes[nm]; ok && b.node != nil {
				return c.serializeTypeNodeWithSubst(b.node, b.subst, b.lit, b.nodes, depth+1)
			}
			if tags, ok := lit[nm]; ok && len(tags) > 0 {
				return "lit(" + strings.Join(tags, "|") + ")"
			}
			if st, ok := subst[nm]; ok && st != "" {
				return st
			}
		}
		nameTxt := schema.TrimmedNodeText(ast.GetSourceFileOfNode(n), tr.TypeName)
		if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
			return nameTxt
		}
		args := make([]string, 0, len(tr.TypeArguments.Nodes))
		for _, ta := range tr.TypeArguments.Nodes {
			args = append(args, c.serializeTypeNodeWithSubst(ta, subst, lit, nodes, depth+1))
		}
		return nameTxt + "<" + strings.Join(args, ",") + ">"
	case ast.KindConditionalType:
		ct := n.AsConditionalTypeNode()
		return "(" + c.serializeTypeNodeWithSubst(ct.CheckType, subst, lit, nodes, depth+1) +
			"?" + c.serializeTypeNodeWithSubst(ct.ExtendsType, subst, lit, nodes, depth+1) +
			":" + c.serializeTypeNodeWithSubst(ct.TrueType, subst, lit, nodes, depth+1) +
			":" + c.serializeTypeNodeWithSubst(ct.FalseType, subst, lit, nodes, depth+1) + ")"
	}
	return schema.TrimmedNodeText(ast.GetSourceFileOfNode(n), n)
}

func (c *hirCompiler) expandUnionTypeNodeArms(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) []typeNodeBinding {
	if n == nil || depth > 16 {
		return nil
	}
	for step := 0; step < 12 && n != nil; step++ {
		for n != nil && n.Kind == ast.KindParenthesizedType {
			n = n.AsParenthesizedTypeNode().Type
		}
		if n == nil {
			return nil
		}
		if n.Kind == ast.KindUnionType {
			ut := n.AsUnionTypeNode()
			if ut.Types == nil || len(ut.Types.Nodes) == 0 {
				return nil
			}
			var out []typeNodeBinding
			for _, arm := range ut.Types.Nodes {
				sub := c.expandUnionTypeNodeArms(arm, subst, lit, nodes, depth+1)
				if len(sub) > 0 {
					out = append(out, sub...)
				} else {
					out = append(out, typeNodeBinding{node: arm, subst: subst, lit: lit, nodes: nodes})
				}
			}
			return out
		}
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(n, subst, lit, nodes, depth+step)
		if !expanded || next == n {
			break
		}
		n, subst, lit, nodes = next, ns, nl, nn
	}
	return []typeNodeBinding{{node: n, subst: subst, lit: lit, nodes: nodes}}
}

func (c *hirCompiler) resolveTypeNodeInCtx(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) string {
	prevLit := c.activeLitSubst
	prevNodes := c.activeTypeNodeSubst
	c.activeLitSubst = lit
	c.activeTypeNodeSubst = nodes
	res := c.resolveTypeNode(n, subst, depth)
	c.activeLitSubst = prevLit
	c.activeTypeNodeSubst = prevNodes
	return res
}

func litTagMatchesExtTag(chk, ext string) bool {
	if chk == ext {
		return true
	}
	if strings.HasPrefix(chk, "en:") && strings.HasPrefix(ext, "n:") && chk[3:] == ext[2:] {
		return true
	}
	if strings.HasPrefix(chk, "n:") && strings.HasPrefix(ext, "en:") && chk[2:] == ext[3:] {
		return true
	}
	return false
}

func litTagMatchesAnyExtTag(chk string, extTags []string) bool {
	for _, et := range extTags {
		if litTagMatchesExtTag(chk, et) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) hirTypeForLitTag(tag, fallbackType string) string {
	switch {
	case strings.HasPrefix(tag, "s:"):
		return "string"
	case strings.HasPrefix(tag, "b:"):
		return "bool"
	case strings.HasPrefix(tag, "en:"):
		if fallbackType != "" && len(types.SplitUnionTopLevel(fallbackType)) == 1 && prelude.ScalarTypes[fallbackType] {
			return fallbackType
		}
		raw := tag[3:]
		if bi, ok := new(big.Int).SetString(raw, 10); ok {
			if compat.CheckIntLiteralInRange(bi, "i32") {
				return "i32"
			}
			if compat.CheckIntLiteralInRange(bi, "i64") {
				return "i64"
			}
		}
		return "f64"
	case strings.HasPrefix(tag, "n:"):
		raw := tag[2:]
		if bi, ok := new(big.Int).SetString(raw, 10); ok {
			if compat.CheckIntLiteralInRange(bi, "i32") {
				return "i32"
			}
			if compat.CheckIntLiteralInRange(bi, "i64") {
				return "i64"
			}
		}
		return "f64"
	}
	return fallbackType
}

func (c *hirCompiler) hirLitTagExtendsNode(
	tag string,
	checkFallbackType string,
	extNode *ast.Node,
	extSubst map[string]string, extLit map[string][]string, extNodes map[string]typeNodeBinding,
	depth int,
) bool {
	if tag == "" || extNode == nil || depth > 24 {
		return false
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(extNode, extSubst, extLit, extNodes, depth+step)
		if !expanded || next == extNode {
			break
		}
		extNode, extSubst, extLit, extNodes = next, ns, nl, nn
	}
	if extNode == nil {
		return false
	}
	if extNode.Kind == ast.KindUnionType {
		ut := extNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if c.hirLitTagExtendsNode(tag, checkFallbackType, arm, extSubst, extLit, extNodes, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if extTags, okExt := c.extractTypeNodeLiteralTags(extNode, extLit, 0); okExt && len(extTags) > 0 {
		return litTagMatchesAnyExtTag(tag, extTags)
	}
	if strings.HasPrefix(tag, "n:") {
		extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
		return c.hirNumericLitTagFitsType(tag, extT)
	}
	extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
	if strings.HasPrefix(tag, "en:") {
		if checkFallbackType != "" {
			return c.hirTypeExtends(checkFallbackType, extT)
		}
		return false
	}
	if strings.HasPrefix(tag, "s:") {
		return c.hirTypeExtends("string", extT)
	}
	if strings.HasPrefix(tag, "b:") {
		return c.hirTypeExtends("bool", extT)
	}
	return false
}

func (c *hirCompiler) hirTypeNodeExtends(
	checkNode, extNode *ast.Node,
	checkSubst map[string]string, checkLit map[string][]string, checkNodes map[string]typeNodeBinding,
	extSubst map[string]string, extLit map[string][]string, extNodes map[string]typeNodeBinding,
	depth int,
) bool {
	if checkNode == nil || extNode == nil || depth > 24 {
		return false
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(checkNode, checkSubst, checkLit, checkNodes, depth+step)
		if !expanded || next == checkNode {
			break
		}
		checkNode, checkSubst, checkLit, checkNodes = next, ns, nl, nn
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(extNode, extSubst, extLit, extNodes, depth+step)
		if !expanded || next == extNode {
			break
		}
		extNode, extSubst, extLit, extNodes = next, ns, nl, nn
	}
	if checkNode == nil || extNode == nil {
		return false
	}
	if checkNode.Kind == ast.KindUnionType {
		ut := checkNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if !c.hirTypeNodeExtends(arm, extNode, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
					return false
				}
			}
			return true
		}
	}
	if checkTags, okChk := c.extractTypeNodeLiteralTags(checkNode, checkLit, 0); okChk && len(checkTags) > 0 {
		checkFallbackType := ""
		for _, tg := range checkTags {
			if strings.HasPrefix(tg, "en:") {
				checkFallbackType = c.resolveTypeNodeInCtx(checkNode, checkSubst, checkLit, checkNodes, depth+1)
				break
			}
		}
		for _, tg := range checkTags {
			if !c.hirLitTagExtendsNode(tg, checkFallbackType, extNode, extSubst, extLit, extNodes, depth+1) {
				return false
			}
		}
		return true
	}
	if extNode.Kind == ast.KindUnionType {
		ut := extNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if c.hirTypeNodeExtends(checkNode, arm, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if extTags, okExt := c.extractTypeNodeLiteralTags(extNode, extLit, 0); okExt && len(extTags) > 0 {
		return false
	}
	unwrapTuple := func(n *ast.Node) (*ast.Node, bool) {
		isRO := false
		if n.Kind == ast.KindTypeOperator && n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			isRO = true
			n = n.AsTypeOperatorNode().Type
			for n != nil && n.Kind == ast.KindParenthesizedType {
				n = n.AsParenthesizedTypeNode().Type
			}
		}
		if n != nil && n.Kind == ast.KindTupleType {
			return n, isRO
		}
		return nil, false
	}
	if cTup, cRO := unwrapTuple(checkNode); cTup != nil {
		if eTup, eRO := unwrapTuple(extNode); eTup != nil {
			if cRO && !eRO {
				return false
			}
			var cElems, eElems []*ast.Node
			if cTup.AsTupleTypeNode().Elements != nil {
				cElems = cTup.AsTupleTypeNode().Elements.Nodes
			}
			if eTup.AsTupleTypeNode().Elements != nil {
				eElems = eTup.AsTupleTypeNode().Elements.Nodes
			}
			hasComplex := false
			for _, el := range cElems {
				if el.Kind == ast.KindRestType || el.Kind == ast.KindOptionalType {
					hasComplex = true
					break
				}
			}
			for _, el := range eElems {
				if el.Kind == ast.KindRestType || el.Kind == ast.KindOptionalType {
					hasComplex = true
					break
				}
			}
			if !hasComplex {
				if len(cElems) != len(eElems) {
					return false
				}
				unwrapElem := func(el *ast.Node) *ast.Node {
					if el.Kind == ast.KindNamedTupleMember {
						return el.AsNamedTupleMember().Type
					}
					return el
				}
				for i := range cElems {
					if !c.hirTypeNodeExtends(unwrapElem(cElems[i]), unwrapElem(eElems[i]), checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
						return false
					}
				}
				return true
			}
		}
	}
	unwrapArray := func(n *ast.Node) (*ast.Node, bool, bool) {
		isRO := false
		if n.Kind == ast.KindTypeOperator && n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			isRO = true
			n = n.AsTypeOperatorNode().Type
			for n != nil && n.Kind == ast.KindParenthesizedType {
				n = n.AsParenthesizedTypeNode().Type
			}
		}
		if n == nil {
			return nil, false, false
		}
		if n.Kind == ast.KindArrayType {
			return n.AsArrayTypeNode().ElementType, isRO, true
		}
		if n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				switch tr.TypeName.Text() {
				case "Array":
					return tr.TypeArguments.Nodes[0], isRO, true
				case "ReadonlyArray":
					return tr.TypeArguments.Nodes[0], true, true
				}
			}
		}
		return nil, false, false
	}
	if cElem, cRO, cIsArr := unwrapArray(checkNode); cIsArr {
		if eElem, eRO, eIsArr := unwrapArray(extNode); eIsArr {
			if cRO && !eRO {
				return false
			}
			return c.hirTypeNodeExtends(cElem, eElem, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
		}
	}
	unwrapROWrapper := func(n *ast.Node) (*ast.Node, string) {
		if n != nil && n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				nm := tr.TypeName.Text()
				if nm == "Readonly" || nm == "DeepReadonly" {
					return tr.TypeArguments.Nodes[0], nm
				}
			}
		}
		return nil, ""
	}
	if eInner, eWrap := unwrapROWrapper(extNode); eInner != nil {
		if cInner, cWrap := unwrapROWrapper(checkNode); cInner != nil {
			if cWrap == eWrap || (cWrap == "Readonly" && eWrap == "DeepReadonly") {
				return c.hirTypeNodeExtends(cInner, eInner, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
			}
		} else {
			return c.hirTypeNodeExtends(checkNode, eInner, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
		}
	}
	if checkNode.Kind == ast.KindTypeLiteral && extNode.Kind == ast.KindTypeLiteral {
		cProps := map[string]*ast.PropertySignatureDeclaration{}
		cOk := true
		if cMems := checkNode.AsTypeLiteralNode().Members; cMems != nil {
			for _, m := range cMems.Nodes {
				if m.Kind != ast.KindPropertySignature {
					cOk = false
					break
				}
				ps := m.AsPropertySignatureDeclaration()
				nm, okN := schema.SafePropNameText(ps.Name())
				if !okN || ps.Type == nil {
					cOk = false
					break
				}
				cProps[nm] = ps
			}
		}
		eOk := cOk
		if eOk {
			if eMems := extNode.AsTypeLiteralNode().Members; eMems != nil {
				for _, m := range eMems.Nodes {
					if m.Kind != ast.KindPropertySignature {
						eOk = false
						break
					}
					ep := m.AsPropertySignatureDeclaration()
					nm, okN := schema.SafePropNameText(ep.Name())
					if !okN || ep.Type == nil {
						eOk = false
						break
					}
					cp, exists := cProps[nm]
					if !exists {
						if ep.QuestionToken() == nil {
							return false
						}
						continue
					}
					if cp.QuestionToken() != nil && ep.QuestionToken() == nil {
						return false
					}
					if !c.hirTypeNodeExtends(cp.Type, ep.Type, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
						return false
					}
				}
			}
			if eOk {
				return true
			}
		}
	}
	checkT := c.resolveTypeNodeInCtx(checkNode, checkSubst, checkLit, checkNodes, depth+1)
	extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
	return c.hirTypeExtends(checkT, extT)
}

func (c *hirCompiler) hirNumericLitTagFitsType(tag string, extT string) bool {
	if !strings.HasPrefix(tag, "n:") || extT == "" {
		return false
	}
	raw := tag[2:]
	bi, isExactInt := new(big.Int).SetString(raw, 10)
	for _, arm := range types.SplitUnionTopLevel(extT) {
		if arm == "unknown" {
			return true
		}
		if td := c.typeByID[arm]; td != nil && td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return true
		}
		if !prelude.ScalarTypes[arm] || arm == "bool" {
			continue
		}
		if arm == "f16" || arm == "f32" || arm == "f64" {
			neg := strings.HasPrefix(raw, "-")
			magRaw := raw
			if neg {
				magRaw = raw[1:]
			} else if strings.HasPrefix(magRaw, "+") {
				magRaw = magRaw[1:]
			}
			if _, _, ok := compat.ParseFloatLiteralToTarget(magRaw, neg, arm); ok {
				return true
			}
			continue
		}
		if isExactInt {
			if _, isIntScalar := prelude.IntScalars[arm]; isIntScalar {
				if compat.CheckIntLiteralInRange(bi, arm) {
					return true
				}
			}
			continue
		}
		if mag, _, valid := compat.EstimateDecimalMag(raw); valid && mag > 30 {
			continue
		}
		if r, okR := new(big.Rat).SetString(raw); okR && r.IsInt() {
			if compat.CheckIntLiteralInRange(r.Num(), arm) {
				return true
			}
		}
	}
	return false
}

func formatExactNumericLitTag(raw string, neg bool) (string, bool) {
	if bi, ok := compat.ParseExactIntLiteral(raw, neg); ok {
		return "n:" + bi.String(), true
	}
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "_", "")
	if cleaned == "" {
		return "", false
	}
	if neg {
		cleaned = "-" + cleaned
	}
	if mag, isZero, valid := compat.EstimateDecimalMag(cleaned); valid {
		if isZero {
			return "n:0", true
		}
		if mag <= 16 && mag >= 0 {
			if r, okR := new(big.Rat).SetString(cleaned); okR && r.IsInt() {
				return "n:" + r.Num().String(), true
			}
		}
	}
	return "n:" + cleaned, true
}

func (c *hirCompiler) extractTypeNodeLiteralTags(node *ast.Node, litSubst map[string][]string, depth int) ([]string, bool) {
	if node == nil || depth > 12 {
		return nil, false
	}
	for node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
		if node == nil {
			return nil, false
		}
	}
	switch node.Kind {
	case ast.KindLiteralType:
		lt := node.AsLiteralTypeNode()
		if lt.Literal == nil {
			return nil, false
		}
		switch lt.Literal.Kind {
		case ast.KindStringLiteral:
			return []string{"s:" + lt.Literal.Text()}, true
		case ast.KindTrueKeyword:
			return []string{"b:true"}, true
		case ast.KindFalseKeyword:
			return []string{"b:false"}, true
		case ast.KindNumericLiteral:
			raw := scanner.GetTextOfNode(lt.Literal)
			if raw == "" {
				raw = lt.Literal.Text()
			}
			if tg, ok := formatExactNumericLitTag(raw, false); ok {
				return []string{tg}, true
			}
		case ast.KindPrefixUnaryExpression:
			pue := lt.Literal.AsPrefixUnaryExpression()
			if pue.Operand != nil && pue.Operand.Kind == ast.KindNumericLiteral && (pue.Operator == ast.KindMinusToken || pue.Operator == ast.KindPlusToken) {
				raw := scanner.GetTextOfNode(pue.Operand)
				if raw == "" {
					raw = pue.Operand.Text()
				}
				if tg, ok := formatExactNumericLitTag(raw, pue.Operator == ast.KindMinusToken); ok {
					return []string{tg}, true
				}
			}
		}
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return nil, false
		}
		seen := map[string]bool{}
		var out []string
		for _, arm := range ut.Types.Nodes {
			armTags, ok := c.extractTypeNodeLiteralTags(arm, litSubst, depth+1)
			if !ok || len(armTags) == 0 {
				return nil, false
			}
			for _, tg := range armTags {
				if !seen[tg] {
					seen[tg] = true
					out = append(out, tg)
				}
			}
		}
		sort.Strings(out)
		return out, len(out) > 0
	case ast.KindConditionalType:
		ct := node.AsConditionalTypeNode()
		checkNode := ct.CheckType
		for checkNode != nil && checkNode.Kind == ast.KindParenthesizedType {
			checkNode = checkNode.AsParenthesizedTypeNode().Type
		}
		nakedTP := ""
		if checkNode != nil && checkNode.Kind == ast.KindTypeReference {
			tr := checkNode.AsTypeReferenceNode()
			if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				if _, ok := litSubst[tr.TypeName.Text()]; ok {
					nakedTP = tr.TypeName.Text()
				}
			}
		}
		checkTags, okCheck := c.extractTypeNodeLiteralTags(ct.CheckType, litSubst, depth+1)
		extTags, okExt := c.extractTypeNodeLiteralTags(ct.ExtendsType, litSubst, depth+1)
		if okCheck && okExt {
			if nakedTP != "" {
				seen := map[string]bool{}
				var out []string
				for _, tg := range checkTags {
					armLit := map[string][]string{}
					for k, v := range litSubst {
						armLit[k] = v
					}
					armLit[nakedTP] = []string{tg}
					branch := ct.FalseType
					if litTagMatchesAnyExtTag(tg, extTags) {
						branch = ct.TrueType
					}
					if branch == nil || branch.Kind == ast.KindNeverKeyword {
						continue
					}
					if bTags, okB := c.extractTypeNodeLiteralTags(branch, armLit, depth+1); okB {
						for _, bt := range bTags {
							if !seen[bt] {
								seen[bt] = true
								out = append(out, bt)
							}
						}
					} else {
						return nil, false
					}
				}
				sort.Strings(out)
				return out, true
			}
			allIn := true
			for _, tg := range checkTags {
				if !litTagMatchesAnyExtTag(tg, extTags) {
					allIn = false
					break
				}
			}
			branch := ct.FalseType
			if allIn {
				branch = ct.TrueType
			}
			if branch == nil || branch.Kind == ast.KindNeverKeyword {
				return nil, true
			}
			return c.extractTypeNodeLiteralTags(branch, litSubst, depth+1)
		}
		if okCheck && !okExt && allBareNumericLitTags(checkTags) && c != nil {
			extT := c.resolveTypeNode(ct.ExtendsType, c.activeTypeSubst, depth+1)
			if nakedTP != "" {
				seen := map[string]bool{}
				var out []string
				for _, tg := range checkTags {
					armLit := map[string][]string{}
					for k, v := range litSubst {
						armLit[k] = v
					}
					armLit[nakedTP] = []string{tg}
					branch := ct.FalseType
					if c.hirNumericLitTagFitsType(tg, extT) {
						branch = ct.TrueType
					}
					if branch == nil || branch.Kind == ast.KindNeverKeyword {
						continue
					}
					if bTags, okB := c.extractTypeNodeLiteralTags(branch, armLit, depth+1); okB {
						for _, bt := range bTags {
							if !seen[bt] {
								seen[bt] = true
								out = append(out, bt)
							}
						}
					} else {
						return nil, false
					}
				}
				sort.Strings(out)
				return out, true
			}
			allIn := true
			for _, tg := range checkTags {
				if !c.hirNumericLitTagFitsType(tg, extT) {
					allIn = false
					break
				}
			}
			branch := ct.FalseType
			if allIn {
				branch = ct.TrueType
			}
			if branch == nil || branch.Kind == ast.KindNeverKeyword {
				return nil, true
			}
			return c.extractTypeNodeLiteralTags(branch, litSubst, depth+1)
		}
		return nil, false
	case ast.KindTypeOperator:
		if node.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword && c != nil {
			targetT := c.resolveTypeNode(node.AsTypeOperatorNode().Type, c.activeTypeSubst, depth+1)
			if keys, _, _, ok := c.extractHirTypeKeys(targetT); ok && len(keys) > 0 {
				out := make([]string, len(keys))
				for i, k := range keys {
					out[i] = "s:" + k
				}
				sort.Strings(out)
				return out, true
			}
		}
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if tags := litSubst[tr.TypeName.Text()]; len(tags) > 0 {
				return tags, true
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
			nm := schema.EntityNameText(tr.TypeName)
			if nm == "Exclude" || nm == "Extract" {
				tTags, okT := c.extractTypeNodeLiteralTags(tr.TypeArguments.Nodes[0], litSubst, depth+1)
				uTags, okU := c.extractTypeNodeLiteralTags(tr.TypeArguments.Nodes[1], litSubst, depth+1)
				if okT && okU {
					uSet := map[string]bool{}
					for _, tg := range uTags {
						uSet[tg] = true
					}
					var out []string
					for _, tg := range tTags {
						inU := uSet[tg]
						if (nm == "Exclude" && !inU) || (nm == "Extract" && inU) {
							out = append(out, tg)
						}
					}
					sort.Strings(out)
					return out, true
				}
			}
		}
		if c != nil && c.check != nil && tr.TypeName != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
					ad := aliasDecl.AsTypeAliasDeclaration()
					nextLit := map[string][]string{}
					nextTypeSubst := map[string]string{}
					if ad.TypeParameters != nil {
						for i, tp := range ad.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							var rawArg *ast.Node
							if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
								rawArg = tr.TypeArguments.Nodes[i]
							} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
								rawArg = def
							}
							if rawArg != nil {
								if tags, okArg := c.extractTypeNodeLiteralTags(rawArg, litSubst, depth+1); okArg && len(tags) > 0 {
									nextLit[tp.Name().Text()] = tags
								}
								if rt := c.resolveTypeNode(rawArg, c.activeTypeSubst, depth+1); rt != "" && rt != "unknown" {
									nextTypeSubst[tp.Name().Text()] = rt
								}
							}
						}
					}
					prevTS := c.activeTypeSubst
					c.activeTypeSubst = nextTypeSubst
					tags, okBody := c.extractTypeNodeLiteralTags(ad.Type, nextLit, depth+1)
					c.activeTypeSubst = prevTS
					if okBody {
						return tags, true
					}
				}
			}
			// Fallback to checker type for `const enum` / enum member literal types (`Kind.A`, `Kind.B`).
			if ct := c.check.GetTypeFromTypeNode(node); ct != nil {
				if tags, okCT := checkerTypeLiteralTagsWithCheck(c.check, ct); okCT && len(tags) > 0 {
					return tags, true
				}
			}
		}
	}
	return nil, false
}

func (c *hirCompiler) recordSingleFieldLiterals(typeID, fieldName string, tags []string) {
	if typeID == "" || fieldName == "" {
		return
	}
	if len(tags) == 0 {
		if c.typeFieldHasNonLit[typeID] == nil {
			c.typeFieldHasNonLit[typeID] = map[string]bool{}
		}
		c.typeFieldHasNonLit[typeID][fieldName] = true
		return
	}
	if c.typeFieldLiterals[typeID] == nil {
		c.typeFieldLiterals[typeID] = map[string]map[string]bool{}
	}
	if c.typeFieldLiterals[typeID][fieldName] == nil {
		c.typeFieldLiterals[typeID][fieldName] = map[string]bool{}
	}
	for _, tg := range tags {
		c.typeFieldLiterals[typeID][fieldName][tg] = true
	}
}

func (c *hirCompiler) recordTypeFieldLiterals(typeID string, fields []schema.Field, fieldLits map[string][]string) {
	for _, f := range fields {
		c.recordSingleFieldLiterals(typeID, f.Name, fieldLits[f.Name])
	}
}

func (c *hirCompiler) copyTypeFieldLiterals(dstID, srcID string) {
	if dstID == "" || srcID == "" || dstID == srcID {
		return
	}
	if nonLits := c.typeFieldHasNonLit[srcID]; len(nonLits) > 0 {
		if c.typeFieldHasNonLit[dstID] == nil {
			c.typeFieldHasNonLit[dstID] = map[string]bool{}
		}
		for fname, v := range nonLits {
			if v {
				c.typeFieldHasNonLit[dstID][fname] = true
			}
		}
	}
	if lits := c.typeFieldLiterals[srcID]; len(lits) > 0 {
		if c.typeFieldLiterals[dstID] == nil {
			c.typeFieldLiterals[dstID] = map[string]map[string]bool{}
		}
		for fname, tags := range lits {
			if len(tags) == 0 {
				continue
			}
			if c.typeFieldLiterals[dstID][fname] == nil {
				c.typeFieldLiterals[dstID][fname] = map[string]bool{}
			}
			for tg, v := range tags {
				if v {
					c.typeFieldLiterals[dstID][fname][tg] = true
				}
			}
		}
	}
}
