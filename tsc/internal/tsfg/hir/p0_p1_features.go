// SPDX-License-Identifier: Apache-2.0
// P0-P1 lowering, decorator metadata extraction, FixedArray, tagged unions, ECS v3, codecs, det-math, and coroutines.
package hir

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const (
	MarkerCoroutine    = "coroutine"
	MarkerComponent    = "component"
	MarkerRollbackSafe = "rollback_safe"
	maxFixedArrayLen   = 65536
)

func isP0P1BareDecorator(name string) bool {
	switch name {
	case "coroutine", "rollback_safe", "net_sync", "test", "test_dual_tier":
		return true
	}
	return false
}

func isP0P1CallableDecorator(name string) bool {
	switch name {
	case "system", "stage", "on_add", "on_remove", "hierarchy_propagate",
		"net_bits", "net_quantize", "test_dual_tier",
		"max_fuel", "max_alloc_bytes", "property_test":
		return true
	}
	return false
}

func isOwnedCallableDecorator(name string) bool {
	return name == "gpu_kernel" || name == "interpreted" || isP0P1CallableDecorator(name)
}

func extractOwnedDecoratorCalls(check *checker.Checker, node *ast.Node) map[string][]*ast.CallExpression {
	out := map[string][]*ast.CallExpression{}
	if node == nil {
		return out
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil || expr.Kind != ast.KindCallExpression {
			continue
		}
		ce := expr.AsCallExpression()
		if ce.Expression == nil || ce.Expression.Kind != ast.KindIdentifier {
			continue
		}
		if !isOwnedPreludeSymbol(check, ce.Expression) {
			continue
		}
		name := ce.Expression.Text()
		if isOwnedCallableDecorator(name) {
			out[name] = append(out[name], ce)
		}
	}
	return out
}

func isEcsSystemDecoratorSet(decs []string) bool {
	return hasDecorator(decs, "system") ||
		hasDecorator(decs, "stage") ||
		hasDecorator(decs, "on_add") ||
		hasDecorator(decs, "on_remove") ||
		hasDecorator(decs, "hierarchy_propagate")
}

func (c *hirCompiler) parseConstIntArg(node *ast.Node, sf *ast.SourceFile) (int64, bool) {
	if node == nil {
		return 0, false
	}
	return c.evalGpuConstInt(node, sf, 0)
}

func (c *hirCompiler) parseConstFloatArg(node *ast.Node, sf *ast.SourceFile) (float64, bool) {
	n := unwrapParensAndAsConst(node)
	neg := false
	for n != nil {
		if n.Kind == ast.KindParenthesizedExpression {
			n = n.AsParenthesizedExpression().Expression
			continue
		}
		if n.Kind == ast.KindPrefixUnaryExpression {
			pu := n.AsPrefixUnaryExpression()
			if pu.Operator == ast.KindMinusToken {
				neg = !neg
				n = pu.Operand
				continue
			}
			if pu.Operator == ast.KindPlusToken {
				n = pu.Operand
				continue
			}
		}
		if n.Kind == ast.KindAsExpression {
			n = n.AsAsExpression().Expression
			continue
		}
		if n.Kind == ast.KindTypeAssertionExpression {
			n = n.AsTypeAssertion().Expression
			continue
		}
		break
	}
	if n == nil || n.Kind != ast.KindNumericLiteral {
		return 0, false
	}
	raw := schema.TrimmedNodeText(sf, n)
	v, err := strconv.ParseFloat(strings.ReplaceAll(raw, "_", ""), 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

func stageNameFromInt(v int64) (string, bool) {
	switch v {
	case 0:
		return "PreUpdate", true
	case 1:
		return "FixedUpdate", true
	case 2:
		return "Update", true
	case 3:
		return "PostUpdate", true
	case 4:
		return "ExportRender", true
	default:
		return "", false
	}
}

func isValidStageName(s string) bool {
	switch s {
	case "PreUpdate", "FixedUpdate", "Update", "PostUpdate", "ExportRender":
		return true
	}
	return false
}

func (c *hirCompiler) parseStageExpr(node *ast.Node, sf *ast.SourceFile) (string, bool) {
	n := unwrapParensAndAsConst(node)
	if n == nil {
		return "", false
	}
	if n.Kind == ast.KindStringLiteral || n.Kind == ast.KindNoSubstitutionTemplateLiteral {
		name := n.Text()
		return name, isValidStageName(name)
	}
	if n.Kind == ast.KindPropertyAccessExpression {
		pa := n.AsPropertyAccessExpression()
		if pa.Expression != nil && pa.Expression.Kind == ast.KindIdentifier && pa.Expression.Text() == "Stage" {
			if prop, ok := schema.SafePropNameText(pa.Name()); ok && isValidStageName(prop) {
				return prop, true
			}
		}
	}
	if v, ok := c.parseConstIntArg(n, sf); ok {
		return stageNameFromInt(v)
	}
	return "", false
}

func (c *hirCompiler) parseStringArrayLiteral(node *ast.Node) ([]string, bool) {
	n := unwrapParensAndAsConst(node)
	if n == nil || n.Kind != ast.KindArrayLiteralExpression {
		return nil, false
	}
	elems := n.AsArrayLiteralExpression().Elements.Nodes
	out := make([]string, 0, len(elems))
	for _, el := range elems {
		lit := unwrapParensAndAsConst(el)
		if lit == nil || (lit.Kind != ast.KindStringLiteral && lit.Kind != ast.KindNoSubstitutionTemplateLiteral) {
			return nil, false
		}
		out = append(out, lit.Text())
	}
	return out, true
}

func (c *hirCompiler) parseDecoratorTargetTypeName(node *ast.Node, sf *ast.SourceFile) (string, bool) {
	n := unwrapParensAndAsConst(node)
	if n == nil {
		return "", false
	}
	if n.Kind == ast.KindStringLiteral || n.Kind == ast.KindNoSubstitutionTemplateLiteral {
		return n.Text(), n.Text() != ""
	}
	if n.Kind == ast.KindIdentifier {
		return n.Text(), n.Text() != ""
	}
	if n.Kind == ast.KindPropertyAccessExpression {
		txt := schema.TrimmedNodeText(sf, n)
		return txt, txt != ""
	}
	return "", false
}

func (c *hirCompiler) populateFieldNetMeta(sf *ast.SourceFile, member *ast.Node, field *schema.Field) {
	if member == nil || field == nil || len(member.Decorators()) == 0 {
		return
	}
	decs, _ := extractOwnedDecorators(c.check, member)
	calls := extractOwnedDecoratorCalls(c.check, member)
	if hasDecorator(decs, "net_sync") {
		field.NetSync = true
	}
	if bitCalls := calls["net_bits"]; len(bitCalls) > 0 {
		ce := bitCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@net_bits expects exactly 1 integer literal argument in 1..64", sf, ce.AsNode())
		} else if bits, ok := c.parseConstIntArg(ce.Arguments.Nodes[0], sf); !ok || bits < 1 || bits > 64 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@net_bits argument must be a compile-time integer in 1..64", sf, ce.Arguments.Nodes[0])
		} else {
			field.NetSync = true
			field.HasNetBits = true
			field.NetBits = uint32(bits)
		}
	}
	if qCalls := calls["net_quantize"]; len(qCalls) > 0 {
		ce := qCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 3 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@net_quantize expects exactly 3 numeric literal arguments (min, max, step)", sf, ce.AsNode())
		} else {
			minV, okMin := c.parseConstFloatArg(ce.Arguments.Nodes[0], sf)
			maxV, okMax := c.parseConstFloatArg(ce.Arguments.Nodes[1], sf)
			stepV, okStep := c.parseConstFloatArg(ce.Arguments.Nodes[2], sf)
			if !okMin || !okMax || !okStep || stepV <= 0 || maxV < minV {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					"@net_quantize requires numeric literals with max >= min and step > 0", sf, ce.AsNode())
			} else {
				field.NetSync = true
				field.HasNetQuantize = true
				field.QuantMin = minV
				field.QuantMax = maxV
				field.QuantStep = stepV
			}
		}
	}
}

func (c *hirCompiler) extractFunctionMeta(sf *ast.SourceFile, node *ast.Node, decs []string, isGen bool) *schema.FnMeta {
	if node == nil && !isGen {
		return nil
	}
	calls := extractOwnedDecoratorCalls(c.check, node)
	var m schema.FnMeta
	any := false

	if isGen || hasDecorator(decs, MarkerCoroutine) {
		m.IsCoroutine = true
		any = true
		if hasDecorator(decs, MarkerComponent) {
			m.IsValueCoroutine = true
		}
	}
	if hasDecorator(decs, MarkerRollbackSafe) {
		m.RollbackSafe = true
		any = true
	}
	if hasDecorator(decs, "test") {
		m.IsTest = true
		any = true
	}
	if hasDecorator(decs, "test_dual_tier") {
		m.IsTest = true
		m.TestDualTier = true
		any = true
		if tCalls := calls["test_dual_tier"]; len(tCalls) > 0 && tCalls[0].Arguments != nil && len(tCalls[0].Arguments.Nodes) == 1 {
			opt := unwrapParensAndAsConst(tCalls[0].Arguments.Nodes[0])
			if opt == nil || opt.Kind != ast.KindObjectLiteralExpression {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					"@test_dual_tier options must be an object literal { enabled?: bool }", sf, tCalls[0].Arguments.Nodes[0])
			} else {
				for _, prop := range opt.AsObjectLiteralExpression().Properties.Nodes {
					if prop.Kind != ast.KindPropertyAssignment {
						continue
					}
					pa := prop.AsPropertyAssignment()
					if pname, ok := schema.SafePropNameText(pa.Name()); ok && pname == "enabled" {
						val := unwrapParensAndAsConst(pa.Initializer)
						if val != nil && val.Kind == ast.KindFalseKeyword {
							m.TestDualTier = false
						}
					}
				}
			}
		}
	}
	if fCalls := calls["max_fuel"]; len(fCalls) > 0 {
		ce := fCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@max_fuel expects exactly 1 non-negative integer argument", sf, ce.AsNode())
		} else if v, ok := c.parseConstIntArg(ce.Arguments.Nodes[0], sf); !ok || v < 0 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@max_fuel argument must be a compile-time non-negative integer", sf, ce.Arguments.Nodes[0])
		} else {
			m.HasMaxFuel = true
			m.MaxFuel = uint64(v)
			any = true
		}
	}
	if aCalls := calls["max_alloc_bytes"]; len(aCalls) > 0 {
		ce := aCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@max_alloc_bytes expects exactly 1 non-negative integer argument", sf, ce.AsNode())
		} else if v, ok := c.parseConstIntArg(ce.Arguments.Nodes[0], sf); !ok || v < 0 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@max_alloc_bytes argument must be a compile-time non-negative integer", sf, ce.Arguments.Nodes[0])
		} else {
			m.HasMaxAllocBytes = true
			m.MaxAllocBytes = uint64(v)
			any = true
		}
	}
	if pCalls := calls["property_test"]; len(pCalls) > 0 {
		ce := pCalls[0]
		m.IsTest = true
		m.IsPropertyTest = true
		any = true
		if ce.Arguments != nil && len(ce.Arguments.Nodes) > 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@property_test accepts at most 1 options object argument", sf, ce.AsNode())
		} else if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
			opt := unwrapParensAndAsConst(ce.Arguments.Nodes[0])
			if opt == nil || opt.Kind != ast.KindObjectLiteralExpression {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					"@property_test options must be an object literal { runs?: u32, seed?: u64 }", sf, ce.Arguments.Nodes[0])
			} else {
				for _, prop := range opt.AsObjectLiteralExpression().Properties.Nodes {
					if prop.Kind != ast.KindPropertyAssignment {
						continue
					}
					pa := prop.AsPropertyAssignment()
					pname, ok := schema.SafePropNameText(pa.Name())
					if !ok {
						continue
					}
					switch pname {
					case "runs":
						if v, okR := c.parseConstIntArg(pa.Initializer, sf); !okR || v < 1 {
							c.addError("r01-unsupported-decorator", "r01-decorators", "types",
								"@property_test 'runs' must be a positive integer constant", sf, pa.Initializer)
						} else {
							m.PropertyRuns = uint32(v)
						}
					case "seed":
						if _, okS := c.parseConstIntArg(pa.Initializer, sf); !okS {
							c.addError("r01-unsupported-decorator", "r01-decorators", "types",
								"@property_test 'seed' must be an integer constant", sf, pa.Initializer)
						}
					default:
						c.addError("r01-unsupported-decorator", "r01-decorators", "types",
							fmt.Sprintf("@property_test unsupported option '%s'", pname), sf, prop)
					}
				}
			}
		}
	} else if hasDecorator(decs, "property_test") {
		m.IsTest = true
		m.IsPropertyTest = true
		any = true
	}
	if !any {
		return nil
	}
	return &m
}

func (c *hirCompiler) populateEcsSystemV3Decorators(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function, sys *schema.EcsSystem) {
	if stmt == nil || sys == nil {
		return
	}
	calls := extractOwnedDecoratorCalls(c.check, stmt)
	parseOrderObj := func(objNode *ast.Node, decName string) {
		opt := unwrapParensAndAsConst(objNode)
		if opt == nil || opt.Kind != ast.KindObjectLiteralExpression {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				fmt.Sprintf("@%s options must be an object literal", decName), sf, objNode)
			return
		}
		for _, prop := range opt.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind != ast.KindPropertyAssignment {
				continue
			}
			pa := prop.AsPropertyAssignment()
			pname, ok := schema.SafePropNameText(pa.Name())
			if !ok {
				continue
			}
			switch pname {
			case "stage":
				st, okSt := c.parseStageExpr(pa.Initializer, sf)
				if !okSt {
					c.addError("r01-unsupported-decorator", "r01-decorators", "types",
						fmt.Sprintf("@%s 'stage' must be one of PreUpdate, FixedUpdate, Update, PostUpdate, ExportRender", decName), sf, pa.Initializer)
				} else {
					sys.Stage = st
				}
			case "before":
				list, okL := c.parseStringArrayLiteral(pa.Initializer)
				if !okL {
					c.addError("r01-unsupported-decorator", "r01-decorators", "types",
						fmt.Sprintf("@%s 'before' must be an array of string literals", decName), sf, pa.Initializer)
				} else {
					sys.Before = append(sys.Before, list...)
				}
			case "after":
				list, okL := c.parseStringArrayLiteral(pa.Initializer)
				if !okL {
					c.addError("r01-unsupported-decorator", "r01-decorators", "types",
						fmt.Sprintf("@%s 'after' must be an array of string literals", decName), sf, pa.Initializer)
				} else {
					sys.After = append(sys.After, list...)
				}
			default:
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					fmt.Sprintf("@%s unsupported option '%s'", decName, pname), sf, prop)
			}
		}
	}
	if sCalls := calls["system"]; len(sCalls) > 0 && sCalls[0].Arguments != nil && len(sCalls[0].Arguments.Nodes) == 1 {
		parseOrderObj(sCalls[0].Arguments.Nodes[0], "system")
	}
	if stCalls := calls["stage"]; len(stCalls) > 0 {
		ce := stCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) < 1 || len(ce.Arguments.Nodes) > 2 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@stage expects (stageName, { before?, after? }?)", sf, ce.AsNode())
		} else {
			if st, okSt := c.parseStageExpr(ce.Arguments.Nodes[0], sf); !okSt {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					"@stage first argument must be PreUpdate, FixedUpdate, Update, PostUpdate, ExportRender, or Stage.*", sf, ce.Arguments.Nodes[0])
			} else {
				sys.Stage = st
			}
			if len(ce.Arguments.Nodes) == 2 {
				parseOrderObj(ce.Arguments.Nodes[1], "stage")
			}
		}
	}
	if oaCalls := calls["on_add"]; len(oaCalls) > 0 {
		ce := oaCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@on_add expects exactly 1 component argument", sf, ce.AsNode())
		} else if name, ok := c.parseDecoratorTargetTypeName(ce.Arguments.Nodes[0], sf); !ok {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@on_add argument must be a component type identifier or string literal", sf, ce.Arguments.Nodes[0])
		} else {
			sys.OnAdd = name
		}
	}
	if orCalls := calls["on_remove"]; len(orCalls) > 0 {
		ce := orCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@on_remove expects exactly 1 component argument", sf, ce.AsNode())
		} else if name, ok := c.parseDecoratorTargetTypeName(ce.Arguments.Nodes[0], sf); !ok {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@on_remove argument must be a component type identifier or string literal", sf, ce.Arguments.Nodes[0])
		} else {
			sys.OnRemove = name
		}
	}
	if hpCalls := calls["hierarchy_propagate"]; len(hpCalls) > 0 {
		ce := hpCalls[0]
		if ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@hierarchy_propagate expects exactly 1 relation argument", sf, ce.AsNode())
		} else if name, ok := c.parseDecoratorTargetTypeName(ce.Arguments.Nodes[0], sf); !ok {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@hierarchy_propagate argument must be a relation type identifier or string literal", sf, ce.Arguments.Nodes[0])
		} else {
			sys.HierarchyRelation = name
		}
	}
	if hasFunctionMarker(hf, MarkerRollbackSafe) || (hf.FnMeta != nil && hf.FnMeta.RollbackSafe) {
		sys.RollbackSafe = true
	}
}

func (c *hirCompiler) extractEcsSystemV3Param(sf *ast.SourceFile, p *ast.Node, pType string, accessIdx *int, hf *schema.Function, sys *schema.EcsSystem) bool {
	if inner, ok := types.ParseGenericArg(pType, "Lookup"); ok {
		access := "lookup_read"
		compType := inner
		if ct, isR := types.ParseGenericArg(inner, "Read"); isR {
			access = "lookup_read"
			compType = ct
		} else if ct, isW := types.ParseGenericArg(inner, "Write"); isW {
			access = "lookup_write"
			compType = ct
		}
		_, _, canonicalName, compID := c.resolveEcsComponentRef(compType)
		sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
			ParamIndex:  *accessIdx,
			Component:   canonicalName,
			ComponentID: compID,
			Access:      access,
		})
		*accessIdx++
		return true
	}
	if inner, ok := types.ParseGenericArg(pType, "EventReader"); ok {
		_, _, canonicalName, compID := c.resolveEcsComponentRef(inner)
		sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
			ParamIndex:  *accessIdx,
			Component:   canonicalName,
			ComponentID: compID,
			Access:      "event_reader",
		})
		*accessIdx++
		return true
	}
	if inner, ok := types.ParseGenericArg(pType, "EventWriter"); ok {
		_, _, canonicalName, compID := c.resolveEcsComponentRef(inner)
		sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
			ParamIndex:  *accessIdx,
			Component:   canonicalName,
			ComponentID: compID,
			Access:      "event_writer",
		})
		*accessIdx++
		return true
	}
	if inner, ok := types.ParseGenericArg(pType, "Res"); ok {
		_, _, canonicalName, compID := c.resolveEcsComponentRef(inner)
		sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
			ParamIndex:  *accessIdx,
			Component:   canonicalName,
			ComponentID: compID,
			Access:      "res",
		})
		*accessIdx++
		return true
	}
	if c.tryExtractAccumulateParam(sf, p, pType, accessIdx, hf, sys) {
		return true
	}
	if inner, ok := types.ParseGenericArg(pType, "ResMut"); ok {
		_, _, canonicalName, compID := c.resolveEcsComponentRef(inner)
		sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
			ParamIndex:  *accessIdx,
			Component:   canonicalName,
			ComponentID: compID,
			Access:      "res_mut",
		})
		*accessIdx++
		return true
	}
	_ = sf
	_ = p
	_ = hf
	return false
}

func (c *hirCompiler) recordEcsPairIfPresent(compType string, sys *schema.EcsSystem) {
	if sys == nil {
		return
	}
	if rel, tgt, ok := types.ParseTwoGenericArgs(compType, "Pair"); ok {
		_, _, relName, _ := c.resolveEcsComponentRef(rel)
		_, _, tgtName, tgtID := c.resolveEcsComponentRef(tgt)
		if tgtID != "" {
			tgtName = tgtID
		}
		sys.Pairs = append(sys.Pairs, schema.EcsFilterComponent{
			Component:   relName,
			ComponentID: tgtName,
		})
	}
}

func (c *hirCompiler) resolveFixedArrayTypeNode(tr *ast.TypeReferenceNode, subst map[string]string, depth int) string {
	node := tr.AsNode()
	sf := ast.GetSourceFileOfNode(node)
	if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) != 2 {
		c.addError("r01-unsupported-type", "r01-types", "types",
			"FixedArray<T, N> requires exactly 2 type arguments: element type T and integer length N (1..65536)", sf, node)
		return "FixedArray<unknown,1>"
	}
	elem := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
	lenNode := tr.TypeArguments.Nodes[1]
	for lenNode != nil && lenNode.Kind == ast.KindParenthesizedType {
		lenNode = lenNode.AsParenthesizedTypeNode().Type
	}
	var length int64
	ok := false
	if lenNode != nil && lenNode.Kind == ast.KindLiteralType {
		lit := lenNode.AsLiteralTypeNode().Literal
		if lit != nil && lit.Kind == ast.KindNumericLiteral && sf != nil {
			raw := schema.TrimmedNodeText(sf, lit)
			if bi, okI := compat.ParseExactIntLiteral(raw, false); okI && bi.IsInt64() {
				length = bi.Int64()
				ok = true
			}
		} else if lit != nil && lit.Kind == ast.KindPrefixUnaryExpression {
			pu := lit.AsPrefixUnaryExpression()
			neg := pu.Operator == ast.KindMinusToken
			if pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral && sf != nil {
				raw := schema.TrimmedNodeText(sf, pu.Operand)
				if bi, okI := compat.ParseExactIntLiteral(raw, neg); okI && bi.IsInt64() {
					length = bi.Int64()
					ok = true
				}
			}
		}
	}
	if !ok || length < 1 || length > maxFixedArrayLen {
		c.addError("r01-d-integer-range", "r01-types", "types",
			fmt.Sprintf("FixedArray length N must be a compile-time integer literal in 1..%d", maxFixedArrayLen), sf, lenNode)
		if !ok || length < 1 {
			length = 1
		} else if length > maxFixedArrayLen {
			length = maxFixedArrayLen
		}
	}
	return "FixedArray<" + elem + "," + strconv.FormatInt(length, 10) + ">"
}

func (c *hirCompiler) lowerYieldExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	sf := fb.file
	ye := node.AsYieldExpression()
	if fb.fn.Kind == "gpu_kernel" {
		c.addError("r03-coro-gpu-forbidden", "r01-gpu", "lowering",
			"yield expressions are forbidden inside @gpu_kernel functions", sf, node)
	}
	isDelegate := ye.AsteriskToken != nil
	var operand *schema.Expr
	if ye.Expression != nil {
		operand = c.lowerExpr(ye.Expression, "", scope)
	}
	resT := "unknown"
	if ct := c.check.GetTypeAtLocation(node); ct != nil {
		if resolved := c.resolveCheckerType(ct, fb.checkerSubst, 0); resolved != "" && resolved != "unknown" {
			resT = resolved
		}
	}
	if resT == "unknown" && expectedType != "" && expectedType != "unknown" {
		resT = expectedType
	}
	if resT == "unknown" && isDelegate && operand != nil {
		if _, retT, _, ok := parseCoroutineArgs(operand.Type); ok && retT != "" {
			resT = retT
		}
	}
	if resT == "unknown" && !isDelegate {
		if _, _, nextT, ok := parseCoroutineArgs(fb.fn.ReturnType); ok && nextT != "" {
			resT = nextT
		} else {
			resT = "void"
		}
	}
	return &schema.Expr{
		Kind:     "yield",
		Type:     resT,
		Left:     operand,
		Delegate: isDelegate,
		Span:     sp,
	}
}

func parseCoroutineArgs(ty string) (yieldT, retT, nextT string, ok bool) {
	inner, okC := types.ParseGenericArg(ty, "Coroutine")
	if !okC {
		return "", "", "", false
	}
	parts := types.SplitTopLevel(inner, ',')
	if len(parts) == 0 {
		return "YieldWait", "void", "void", true
	}
	yieldT = parts[0]
	retT = "void"
	nextT = "void"
	if len(parts) >= 2 {
		retT = parts[1]
	}
	if len(parts) >= 3 {
		nextT = parts[2]
	}
	return yieldT, retT, nextT, true
}

func (c *hirCompiler) tryLowerP0P1DirectCall(cname string, ce *ast.CallExpression, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file
	var argNodes []*ast.Node
	if ce.Arguments != nil {
		argNodes = ce.Arguments.Nodes
	}

	lowerArgs := func(expected []string) []*schema.Expr {
		args := make([]*schema.Expr, 0, len(argNodes))
		for i, an := range argNodes {
			exp := ""
			if i < len(expected) {
				exp = expected[i]
			}
			ae := c.lowerExpr(an, exp, scope)
			if exp != "" {
				c.checkScalarCompat(exp, ae.Type, sf, an)
			}
			args = append(args, ae)
		}
		return args
	}

	if prelude.IsCoroWaitFunc(cname) {
		switch cname {
		case "waitNextTick":
			return &schema.Expr{Kind: "call", Op: cname, Name: cname, Target: "builtin:" + cname, Type: "YieldWait", Args: lowerArgs(nil), Span: sp}, true
		case "waitTicks", "waitSignal":
			return &schema.Expr{Kind: "call", Op: cname, Name: cname, Target: "builtin:" + cname, Type: "YieldWait", Args: lowerArgs([]string{"u32"}), Span: sp}, true
		case "waitFixedSeconds":
			return &schema.Expr{Kind: "call", Op: cname, Name: cname, Target: "builtin:" + cname, Type: "YieldWait", Args: lowerArgs([]string{"f32"}), Span: sp}, true
		case "waitTicksOrSignal":
			return &schema.Expr{Kind: "call", Op: cname, Name: cname, Target: "builtin:" + cname, Type: "YieldWait", Args: lowerArgs([]string{"u32", "u32"}), Span: sp}, true
		}
	}

	if res, ok := c.tryLowerP4EcsCoroDirectCall(cname, ce, scope, sp); ok {
		return res, true
	}
	if cname == "stepCoro" {
		args := lowerArgs(nil)
		yT, rT := "YieldWait", "void"
		if len(args) > 0 {
			if y, r, _, ok := parseCoroutineArgs(args[0].Type); ok {
				yT, rT = y, r
			}
		}
		return &schema.Expr{
			Kind:   "call",
			Op:     "stepCoro",
			Name:   "stepCoro",
			Target: "builtin:stepCoro",
			Type:   "CoroStep<" + yT + "," + rT + ">",
			Args:   args,
			Span:   sp,
		}, true
	}

	if prelude.IsDetMathFunc(cname) {
		var exp []string
		retT := "f32"
		switch cname {
		case "detSinF32", "detCosF32", "detAcosF32", "detExpF32", "detLog2F32":
			exp, retT = []string{"f32"}, "f32"
		case "detSinF64", "detCosF64":
			exp, retT = []string{"f64"}, "f64"
		case "detSinCosF32":
			exp, retT = []string{"f32"}, "Vec2f"
		case "detAtan2F32":
			exp, retT = []string{"f32", "f32"}, "f32"
		case "detAtan2F64":
			exp, retT = []string{"f64", "f64"}, "f64"
		case "fx32FromI32", "fx32FromRaw":
			exp, retT = []string{"i32"}, "fx32"
		case "fx32ToI32", "fx32ToRaw":
			exp, retT = []string{"fx32"}, "i32"
		case "fx64FromI64", "fx64FromRaw":
			exp, retT = []string{"i64"}, "fx64"
		case "fx64ToI64", "fx64ToRaw":
			exp, retT = []string{"fx64"}, "i64"
		case "fxMul", "fxDiv":
			exp, retT = []string{"fx32", "fx32"}, "fx32"
		case "fxSqrt", "fxSin", "fxCos":
			exp, retT = []string{"fx32"}, "fx32"
		case "fx64Mul", "fx64Div":
			exp, retT = []string{"fx64", "fx64"}, "fx64"
		case "fx64Sqrt":
			exp, retT = []string{"fx64"}, "fx64"
		case "vec2fx":
			exp, retT = []string{"fx32", "fx32"}, "Vec2fx"
		case "vec3fx":
			exp, retT = []string{"fx32", "fx32", "fx32"}, "Vec3fx"
		case "pcg32Seed":
			exp, retT = []string{"u64", "u64"}, "Pcg32"
		case "xoroshiro128PlusSeed":
			exp, retT = []string{"u64", "u64"}, "Xoroshiro128Plus"
		}
		return &schema.Expr{
			Kind:   "math_op",
			Op:     cname,
			Name:   cname,
			Target: "builtin:" + cname,
			Type:   retT,
			Args:   lowerArgs(exp),
			Span:   sp,
		}, true
	}

	_ = fb
	return nil, false
}

func (c *hirCompiler) inferP0P1DirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	if prelude.IsCoroWaitFunc(cname) {
		return "YieldWait", true
	}
	if t, ok := c.tryInferP4EcsCoroDirectCallType(cname, ce, scope); ok {
		return t, true
	}
	if cname == "stepCoro" {
		if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
			if y, r, _, ok := parseCoroutineArgs(c.inferExprHirType(ce.Arguments.Nodes[0], scope)); ok {
				return "CoroStep<" + y + "," + r + ">", true
			}
		}
		return "CoroStep<YieldWait,void>", true
	}
	switch cname {
	case "detSinF32", "detCosF32", "detAtan2F32", "detAcosF32", "detExpF32", "detLog2F32":
		return "f32", true
	case "detSinF64", "detCosF64", "detAtan2F64":
		return "f64", true
	case "detSinCosF32":
		return "Vec2f", true
	case "fx32FromI32", "fx32FromRaw", "fxMul", "fxDiv", "fxSqrt", "fxSin", "fxCos":
		return "fx32", true
	case "fx32ToI32", "fx32ToRaw":
		return "i32", true
	case "fx64FromI64", "fx64FromRaw", "fx64Mul", "fx64Div", "fx64Sqrt":
		return "fx64", true
	case "fx64ToI64", "fx64ToRaw":
		return "i64", true
	case "vec2fx":
		return "Vec2fx", true
	case "vec3fx":
		return "Vec3fx", true
	case "pcg32Seed":
		return "Pcg32", true
	case "xoroshiro128PlusSeed":
		return "Xoroshiro128Plus", true
	}
	return "", false
}

func (c *hirCompiler) tryLowerCodecCall(baseName, mname string, ce *ast.CallExpression, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	var typeArgs []string
	if ce.TypeArguments != nil {
		for _, ta := range ce.TypeArguments.Nodes {
			typeArgs = append(typeArgs, c.resolveTypeNode(ta, fb.typeSubst, 0))
		}
	}
	var args []*schema.Expr
	if ce.Arguments != nil {
		for _, an := range ce.Arguments.Nodes {
			args = append(args, c.lowerExpr(an, "", scope))
		}
	}
	switch baseName {
	case "JsonCodec":
		if mname != "decode" {
			return nil, false
		}
		targetT := "unknown"
		if len(typeArgs) == 1 {
			targetT = typeArgs[0]
		}
		return &schema.Expr{
			Kind:     "call",
			Op:       "JsonCodec.decode",
			Name:     "JsonCodec.decode",
			Target:   "builtin:JsonCodec.decode",
			Type:     "DecodeResult<" + targetT + ">",
			Args:     args,
			TypeArgs: typeArgs,
			Span:     sp,
		}, true
	case "BinaryCodec":
		switch mname {
		case "encode":
			if len(typeArgs) == 0 && len(args) > 0 && args[0].Type != "" {
				typeArgs = []string{args[0].Type}
			}
			return &schema.Expr{
				Kind:     "call",
				Op:       "BinaryCodec.encode",
				Name:     "BinaryCodec.encode",
				Target:   "builtin:BinaryCodec.encode",
				Type:     "void",
				Args:     args,
				TypeArgs: typeArgs,
				Span:     sp,
			}, true
		case "decode":
			targetT := "unknown"
			if len(typeArgs) == 1 {
				targetT = typeArgs[0]
			}
			return &schema.Expr{
				Kind:     "call",
				Op:       "BinaryCodec.decode",
				Name:     "BinaryCodec.decode",
				Target:   "builtin:BinaryCodec.decode",
				Type:     targetT,
				Args:     args,
				TypeArgs: typeArgs,
				Span:     sp,
			}, true
		}
	case "VersionedCodec":
		switch mname {
		case "encode":
			if len(typeArgs) == 0 && len(args) > 0 && args[0].Type != "" {
				typeArgs = []string{args[0].Type}
			}
			return &schema.Expr{
				Kind:     "call",
				Op:       "VersionedCodec.encode",
				Name:     "VersionedCodec.encode",
				Target:   "builtin:VersionedCodec.encode",
				Type:     "void",
				Args:     args,
				TypeArgs: typeArgs,
				Span:     sp,
			}, true
		case "decode":
			targetT := "unknown"
			if len(typeArgs) == 1 {
				targetT = typeArgs[0]
			}
			return &schema.Expr{
				Kind:     "call",
				Op:       "VersionedCodec.decode",
				Name:     "VersionedCodec.decode",
				Target:   "builtin:VersionedCodec.decode",
				Type:     targetT,
				Args:     args,
				TypeArgs: typeArgs,
				Span:     sp,
			}, true
		case "schemaHash":
			return &schema.Expr{
				Kind:     "call",
				Op:       "VersionedCodec.schemaHash",
				Name:     "VersionedCodec.schemaHash",
				Target:   "builtin:VersionedCodec.schemaHash",
				Type:     "u64",
				Args:     args,
				TypeArgs: typeArgs,
				Span:     sp,
			}, true
		}
	}
	return nil, false
}

func (c *hirCompiler) tryLowerStageConst(prop string, sp schema.Span) (*schema.Expr, bool) {
	switch prop {
	case "PreUpdate":
		return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: "0", Span: sp}, true
	case "FixedUpdate":
		return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: "1", Span: sp}, true
	case "Update":
		return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: "2", Span: sp}, true
	case "PostUpdate":
		return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: "3", Span: sp}, true
	case "ExportRender":
		return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: "4", Span: sp}, true
	}
	return nil, false
}

func (c *hirCompiler) tryLowerP0P1MethodCall(baseType, mname string, recv *schema.Expr, ce *ast.CallExpression, isOpt bool, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if isOpt {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	var args []*schema.Expr
	lowerArgs := func() []*schema.Expr {
		if args != nil {
			return args
		}
		if ce.Arguments != nil {
			for _, an := range ce.Arguments.Nodes {
				args = append(args, c.lowerExpr(an, "", scope))
			}
		}
		return args
	}
	if y, r, _, ok := parseCoroutineArgs(baseType); ok {
		switch mname {
		case "stepRaw", "tickIfReady":
			return &schema.Expr{Kind: "method_call", Op: mname, Name: mname, OwnerType: baseType, Type: wrapOpt("CoroStep<" + y + "," + r + ">"), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
		case "cancel":
			return &schema.Expr{Kind: "method_call", Op: mname, Name: mname, OwnerType: baseType, Type: wrapOpt("void"), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
		}
	}
	if inner, ok := types.ParseGenericArg(baseType, "Lookup"); ok {
		compT := inner
		if ct, isR := types.ParseGenericArg(inner, "Read"); isR {
			compT = ct
		} else if ct, isW := types.ParseGenericArg(inner, "Write"); isW {
			compT = ct
		}
		switch mname {
		case "get":
			return &schema.Expr{Kind: "method_call", Op: "lookup_get", Name: mname, OwnerType: baseType, Type: wrapOpt(types.AddUndefinedUnion(compT)), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
		case "getOrTrap":
			return &schema.Expr{Kind: "method_call", Op: "lookup_get_or_trap", Name: mname, OwnerType: baseType, Type: wrapOpt(compT), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
		}
	}
	if _, ok := types.ParseGenericArg(baseType, "EventWriter"); ok && mname == "send" {
		return &schema.Expr{Kind: "method_call", Op: "event_send", Name: mname, OwnerType: baseType, Type: wrapOpt("void"), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
	}
	if res, ok := c.tryLowerP4EcsCoroMethodCall(baseType, mname, recv, ce, isOpt, scope, sp); ok {
		return res, true
	}
	if baseType == "Pcg32" && mname == "nextU32" {
		return &schema.Expr{Kind: "method_call", Op: "pcg32_next", Name: mname, OwnerType: baseType, Type: wrapOpt("u32"), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
	}
	if baseType == "Xoroshiro128Plus" && mname == "nextU64" {
		return &schema.Expr{Kind: "method_call", Op: "xoro_next", Name: mname, OwnerType: baseType, Type: wrapOpt("u64"), Receiver: recv, Args: lowerArgs(), Optional: isOpt, Span: sp}, true
	}
	return nil, false
}

func (c *hirCompiler) tryLowerP0P1PropAccess(baseType, prop string, recv *schema.Expr, optional bool, sp schema.Span) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	if elem, nStr, ok := types.ParseTwoGenericArgs(baseType, "FixedArray"); ok && prop == "length" {
		_ = elem
		return &schema.Expr{Kind: "int_lit", Type: wrapOpt("u32"), IntVal: nStr, Span: sp}, true
	}
	if prelude.IsTypedArrayViewType(baseType) && prop == "length" {
		return &schema.Expr{Kind: "arr_op", Op: "length", Type: wrapOpt("u32"), Receiver: recv, Optional: optional, Span: sp}, true
	}
	if baseType == "YieldWait" {
		switch prop {
		case "kind":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u8"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "argU32":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		case "argF32":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("f32"), Name: prop, OwnerType: baseType, FieldIndex: 2, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if y, r, ok := types.ParseTwoGenericArgs(baseType, "CoroStep"); ok {
		switch prop {
		case "done":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("bool"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "yielded":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt(y), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		case "returned":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt(r), Name: prop, OwnerType: baseType, FieldIndex: 2, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if _, _, _, ok := parseCoroutineArgs(baseType); ok {
		switch prop {
		case "state":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u16"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "isDone":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("bool"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if res, ok := c.tryLowerP4EcsCoroPropAccess(baseType, prop, optional, sp); ok {
		return res, true
	}
	if inner, ok := types.ParseGenericArg(baseType, "Res"); ok && prop == "value" {
		return &schema.Expr{Kind: "prop_get", Type: wrapOpt(inner), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
	}
	if inner, ok := types.ParseGenericArg(baseType, "ResMut"); ok && prop == "value" {
		return &schema.Expr{Kind: "prop_get", Type: wrapOpt(inner), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
	}
	if inner, ok := types.ParseGenericArg(baseType, "DecodeResult"); ok {
		switch prop {
		case "ok":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("bool"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "value":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt(inner), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		case "errorOffset":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: 2, Receiver: recv, Optional: optional, Span: sp}, true
		case "errorPath":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("string"), Name: prop, OwnerType: baseType, FieldIndex: 3, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if prelude.IsVecFxType(baseType) {
		switch prop {
		case "x":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("fx32"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "y":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("fx32"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		case "z":
			if baseType == "Vec3fx" {
				return &schema.Expr{Kind: "prop_get", Type: wrapOpt("fx32"), Name: prop, OwnerType: baseType, FieldIndex: 2, Receiver: recv, Optional: optional, Span: sp}, true
			}
		}
	}
	if baseType == "Pcg32" {
		switch prop {
		case "state":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u64"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "inc":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u64"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if baseType == "Xoroshiro128Plus" {
		switch prop {
		case "s0":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u64"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "s1":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u64"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	return nil, false
}

func (c *hirCompiler) isP0P1ValuePlaneType(t string) bool {
	if prelude.IsFixedPointType(t) || prelude.IsVecFxType(t) || prelude.IsPrngType(t) ||
		t == "YieldWait" || t == "ChildOf" || t == "PrefabOf" || t == "ProfilerZoneGuard" {
		return true
	}
	if elem, _, ok := types.ParseTwoGenericArgs(t, "FixedArray"); ok {
		if _, isHandle := types.ParseGenericArg(elem, "Handle"); isHandle {
			return true
		}
		return c.isValuePlaneType(elem)
	}
	if elem, _, ok := types.ParseTwoGenericArgs(t, "SmallVec"); ok {
		if _, isHandle := types.ParseGenericArg(elem, "Handle"); isHandle {
			return true
		}
		return c.isValuePlaneType(elem)
	}
	if k, v, _, ok := types.ParseThreeGenericArgs(t, "FixedMap"); ok {
		return isValidFixedContainerKey(k) && c.isValuePlaneType(v)
	}
	if k, _, ok := types.ParseTwoGenericArgs(t, "FixedSet"); ok {
		return isValidFixedContainerKey(k)
	}
	if _, ok := types.ParseGenericArg(t, "BitSet"); ok {
		return true
	}
	if _, _, ok := types.ParseTwoGenericArgs(t, "Pair"); ok {
		return true
	}
	if y, r, ok := types.ParseTwoGenericArgs(t, "CoroStep"); ok {
		return (y == "void" || c.isValuePlaneType(y)) && (r == "void" || c.isValuePlaneType(r))
	}
	if td := c.typeByID[t]; td != nil && td.Kind == "tagged_union" {
		return true
	}
	if parts := types.SplitUnionTopLevel(t); len(parts) > 1 {
		if _, _, _, ok := c.detectValueTaggedUnion(t); ok {
			return true
		}
	}
	return false
}

func (c *hirCompiler) detectValueTaggedUnion(unionStr string) (discField string, discBits uint16, variants []schema.UnionVariant, ok bool) {
	parts := types.SplitUnionTopLevel(unionStr)
	if len(parts) < 2 {
		return "", 0, nil, false
	}
	tds := make([]*schema.TypeDecl, 0, len(parts))
	for _, p := range parts {
		if p == "null" || p == "undefined" || p == "string" || prelude.ScalarTypes[p] {
			return "", 0, nil, false
		}
		td := c.typeByID[p]
		if td == nil || (td.Kind != "value" && td.Kind != "struct_lit" && td.Kind != "interface") {
			return "", 0, nil, false
		}
		c.ensureTypePopulated(td)
		for _, f := range td.Fields {
			if c.isManagedHeapRefType(f.Type) && f.Type != "string" {
				return "", 0, nil, false
			}
			// A pure-value tagged union cannot carry heap string fields other than its literal discriminant.
		}
		tds = append(tds, td)
	}

	// Find a shared literal-tagged readonly discriminant property (preferring "kind" / "tag").
	candidates := map[string]int{}
	for _, td := range tds {
		lits := c.typeFieldLiterals[td.ID]
		for fname, tags := range lits {
			if len(tags) == 1 {
				candidates[fname]++
			}
		}
	}
	var matchingFields []string
	for fname, cnt := range candidates {
		if cnt == len(tds) {
			// Verify no non-discriminant field carries a heap string reference.
			allFieldsPure := true
			for _, td := range tds {
				for _, f := range td.Fields {
					if f.Name == fname {
						continue
					}
					if c.isManagedHeapRefType(f.Type) {
						allFieldsPure = false
						break
					}
				}
				if !allFieldsPure {
					break
				}
			}
			if allFieldsPure {
				matchingFields = append(matchingFields, fname)
			}
		}
	}
	if len(matchingFields) > 0 {
		sort.Slice(matchingFields, func(i, j int) bool {
			rank := func(s string) int {
				switch s {
				case "kind":
					return 0
				case "tag":
					return 1
				case "type":
					return 2
				default:
					return 3
				}
			}
			ri, rj := rank(matchingFields[i]), rank(matchingFields[j])
			if ri != rj {
				return ri < rj
			}
			return matchingFields[i] < matchingFields[j]
		})
		chosen := matchingFields[0]
		seenTags := map[string]bool{}
		vars := make([]schema.UnionVariant, 0, len(tds))
		for i, td := range tds {
			var rawTag string
			for k := range c.typeFieldLiterals[td.ID][chosen] {
				rawTag = k
				break
			}
			if seenTags[rawTag] {
				matchingFields = nil
				break
			}
			seenTags[rawTag] = true
			vName := strings.TrimPrefix(strings.TrimPrefix(rawTag, "s:"), "n:")
			tagVal := int32(i)
			if strings.HasPrefix(rawTag, "n:") {
				if parsed, err := strconv.ParseInt(vName, 10, 32); err == nil {
					tagVal = int32(parsed)
				}
			}
			vars = append(vars, schema.UnionVariant{
				Name:     vName,
				TagValue: tagVal,
				Type:     td.ID,
			})
		}
		if len(matchingFields) > 0 {
			bits := uint16(8)
			if len(vars) > 256 {
				bits = 16
			}
			return chosen, bits, vars, true
		}
	}

	// Fallback: all arms are distinct nominal @value classes (implicit tag index discriminant).
	allValueClasses := true
	vars := make([]schema.UnionVariant, 0, len(tds))
	for i, td := range tds {
		if td.Kind != "value" {
			allValueClasses = false
			break
		}
		for _, f := range td.Fields {
			if c.isManagedHeapRefType(f.Type) {
				allValueClasses = false
				break
			}
		}
		if !allValueClasses {
			break
		}
		vars = append(vars, schema.UnionVariant{
			Name:     td.Name,
			TagValue: int32(i),
			Type:     td.ID,
		})
	}
	if allValueClasses {
		bits := uint16(8)
		if len(vars) > 256 {
			bits = 16
		}
		return "$tag", bits, vars, true
	}
	return "", 0, nil, false
}

func (c *hirCompiler) synthesizeValueTaggedUnions() {
	seen := map[string]bool{}
	for _, td := range c.types {
		if td != nil && td.Kind == "tagged_union" {
			seen[td.ID] = true
		}
	}
	consider := func(ty string) {
		if ty == "" || seen[ty] || len(types.SplitUnionTopLevel(ty)) < 2 {
			return
		}
		canon := types.CanonicalUnion(types.SplitUnionTopLevel(ty))
		if seen[canon] {
			return
		}
		discField, discBits, variants, ok := c.detectValueTaggedUnion(canon)
		if !ok {
			return
		}
		seen[canon] = true
		if c.typeByID[canon] != nil {
			return
		}
		varParts := make([]string, len(variants))
		for i, v := range variants {
			varParts[i] = fmt.Sprintf("%s=%d:%s", v.Name, v.TagValue, v.Type)
		}
		layoutKey := fmt.Sprintf("tagged_union:%s:%d:%s", discField, discBits, strings.Join(varParts, ","))
		tu := &schema.TypeDecl{
			ID:                "tagged_union:" + sha256Prefixed("tsfg.tagged_union.v1\x00", layoutKey)[7:19],
			Name:              "__TaggedUnion_" + sha256Prefixed("tsfg.tagged_union.v1\x00", layoutKey)[7:19],
			Kind:              "tagged_union",
			NumericTypeID:     c.nextTypeID,
			DiscriminantField: discField,
			DiscriminantBits:  discBits,
			Variants:          variants,
			LayoutHash:        sha256Prefixed("tsfg.layout.v1\x00", layoutKey),
		}
		c.nextTypeID++
		c.typeByID[tu.ID] = tu
		c.types = append(c.types, tu)
	}
	existingTypes := append([]*schema.TypeDecl(nil), c.types...)
	for _, td := range existingTypes {
		for _, f := range td.Fields {
			consider(f.Type)
		}
	}
	for _, g := range c.globals {
		consider(g.Type)
	}
	for _, fn := range c.functions {
		consider(fn.ReturnType)
		for _, p := range fn.Params {
			consider(p.Type)
		}
		schema.WalkStmts(fn.Body, func(st *schema.Stmt) {
			consider(st.Type)
		}, func(e *schema.Expr) {
			consider(e.Type)
		})
	}
}
