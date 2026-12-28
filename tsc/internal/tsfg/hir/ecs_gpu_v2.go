// SPDX-License-Identifier: Apache-2.0
// E5 ECS v2 (With/Without/Changed filters, CommandBuffer) and E6 GPU Compute v2 (3D workgroupSize,
// workgroup/local invocation built-ins, WorkgroupShared<T>, gpuWorkgroupBarrier, 9 32-bit integer atomics).
package hir

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const (
	gpuMaxWorkgroupInvocations   = 1024
	gpuMaxWorkgroupSharedBytes   = 16384
	gpuConstIntRecursionMaxDepth = 16
)

// extractEcsSystemMetaV2 extracts `@system` metadata including E5 With/Without/Changed filters and CommandBuffer.
func (c *hirCompiler) extractEcsSystemMetaV2(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function) {
	fd := stmt.AsFunctionDeclaration()
	sys := &schema.EcsSystem{Name: hf.Name}
	seenAccess := map[string]string{}
	seenWith := map[string]bool{}
	seenWithout := map[string]bool{}
	seenChanged := map[string]bool{}
	queryCount := 0
	cmdCount := 0

	for idx, p := range schema.RuntimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		pType := ""
		if idx < len(hf.Params) {
			pType = hf.Params[idx].Type
		}
		if queryInner, isQuery := types.ParseGenericArg(pType, "Query"); isQuery {
			queryCount++
			if queryCount > 1 {
				c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
					fmt.Sprintf("@system %s may declare at most one Query<...> parameter", hf.Name), sf, p)
				continue
			}
			sys.QueryParam = paramName(pd)
			elems := types.ParseTupleTypes(queryInner)
			if len(elems) == 0 {
				c.addError("r10-component-nonvalue", "r01-kernel", "types",
					fmt.Sprintf("@system %s Query argument '%s' must be a tuple of Read<C>/Write<C>/With<C>/Without<C>/Changed<C>", hf.Name, queryInner), sf, p)
				continue
			}
			accessIdx := 0
			for _, elem := range elems {
				if ct, ok := types.ParseGenericArg(elem, "Read"); ok {
					compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
					if prevMode, dup := seenAccess[compKey]; dup && prevMode == "write" {
						c.addError("r10-query-alias-conflict", "r01-kernel", "types",
							fmt.Sprintf("@system %s aliases component '%s' with conflicting %s/read access", hf.Name, canonicalName, prevMode), sf, p)
					}
					if seenAccess[compKey] == "" {
						seenAccess[compKey] = "read"
					}
					if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
						c.addError("r10-component-nonvalue", "r01-kernel", "types",
							fmt.Sprintf("@system %s Query component '%s' must be a @component or @value type", hf.Name, canonicalName), sf, p)
					}
					sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
						ParamIndex:  accessIdx,
						Component:   canonicalName,
						ComponentID: compID,
						Access:      "read",
					})
					c.recordEcsPairIfPresent(ct, sys)
					accessIdx++
					continue
				}
				if ct, ok := types.ParseGenericArg(elem, "Write"); ok {
					compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
					if prevMode, dup := seenAccess[compKey]; dup {
						c.addError("r10-query-alias-conflict", "r01-kernel", "types",
							fmt.Sprintf("@system %s aliases component '%s' with conflicting %s/write access", hf.Name, canonicalName, prevMode), sf, p)
					}
					seenAccess[compKey] = "write"
					if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
						c.addError("r10-component-nonvalue", "r01-kernel", "types",
							fmt.Sprintf("@system %s Query component '%s' must be a @component or @value type", hf.Name, canonicalName), sf, p)
					}
					sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
						ParamIndex:  accessIdx,
						Component:   canonicalName,
						ComponentID: compID,
						Access:      "write",
					})
					c.recordEcsPairIfPresent(ct, sys)
					accessIdx++
					continue
				}
				if ct, ok := types.ParseGenericArg(elem, "With"); ok {
					compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
					if compTD == nil || compTD.Kind != "component" {
						if _, _, isPair := types.ParseTwoGenericArgs(ct, "Pair"); !isPair {
							c.addError("r10-component-nonvalue", "r01-kernel", "types",
								fmt.Sprintf("@system %s With<%s> filter requires a @component type", hf.Name, canonicalName), sf, p)
						}
					}
					if !seenWith[compKey] {
						seenWith[compKey] = true
						sys.WithComponents = append(sys.WithComponents, schema.EcsFilterComponent{
							Component:   canonicalName,
							ComponentID: compID,
						})
					}
					c.recordEcsPairIfPresent(ct, sys)
					continue
				}
				if ct, ok := types.ParseGenericArg(elem, "Without"); ok {
					compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
					if compTD == nil || compTD.Kind != "component" {
						if _, _, isPair := types.ParseTwoGenericArgs(ct, "Pair"); !isPair {
							c.addError("r10-component-nonvalue", "r01-kernel", "types",
								fmt.Sprintf("@system %s Without<%s> filter requires a @component type", hf.Name, canonicalName), sf, p)
						}
					}
					if !seenWithout[compKey] {
						seenWithout[compKey] = true
						sys.WithoutComponents = append(sys.WithoutComponents, schema.EcsFilterComponent{
							Component:   canonicalName,
							ComponentID: compID,
						})
					}
					c.recordEcsPairIfPresent(ct, sys)
					continue
				}
				if ct, ok := types.ParseGenericArg(elem, "Changed"); ok {
					compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
					if compTD == nil || compTD.Kind != "component" {
						if _, _, isPair := types.ParseTwoGenericArgs(ct, "Pair"); !isPair {
							c.addError("r10-component-nonvalue", "r01-kernel", "types",
								fmt.Sprintf("@system %s Changed<%s> filter requires a @component type", hf.Name, canonicalName), sf, p)
						}
					}
					if !seenChanged[compKey] {
						seenChanged[compKey] = true
						sys.ChangedComponents = append(sys.ChangedComponents, schema.EcsFilterComponent{
							Component:   canonicalName,
							ComponentID: compID,
						})
					}
					c.recordEcsPairIfPresent(ct, sys)
					continue
				}
				if c.tryExtractQueryAccumulateElem(sf, p, elem, seenAccess, &accessIdx, hf, sys) {
					continue
				}
				c.addError("r10-component-nonvalue", "r01-kernel", "types",
					fmt.Sprintf("@system %s Query element '%s' must be Read<C>, Write<C>, Accumulate<C>, With<C>, Without<C>, or Changed<C>", hf.Name, elem), sf, p)
			}
			continue
		}
		if pType == "CommandBuffer" {
			cmdCount++
			if cmdCount > 1 {
				c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
					fmt.Sprintf("@system %s may declare at most one CommandBuffer parameter", hf.Name), sf, p)
				continue
			}
			sys.CommandParam = paramName(pd)
			continue
		}
		v3Idx := idx
		if c.extractEcsSystemV3Param(sf, p, pType, &v3Idx, hf, sys) {
			continue
		}
		if idx < len(hf.Params) {
			_, isHandle := types.ParseGenericArg(hf.Params[idx].Type, "Handle")
			if !c.isValuePlaneType(hf.Params[idx].Type) && !isHandle {
				c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
					fmt.Sprintf("@system %s parameter '%s' cannot have managed type '%s'", hf.Name, hf.Params[idx].Name, hf.Params[idx].Type), sf, p)
			}
			sys.ScalarParam = append(sys.ScalarParam, hf.Params[idx])
		}
	}
	c.populateEcsSystemV3Decorators(sf, stmt, hf, sys)
	hf.EcsSystem = sys
}

func (c *hirCompiler) resolveEcsComponentRef(compType string) (td *schema.TypeDecl, compKey, canonicalName, compID string) {
	clean := compType
	if base := c.readonlyViewBase[clean]; base != "" && base != clean {
		clean = base
	}
	clean = strings.TrimPrefix(strings.TrimPrefix(clean, "ro:deep:"), "ro:")
	if base := c.readonlyViewBase[clean]; base != "" && base != clean {
		clean = base
	}
	td = c.typeByID[clean]
	compKey = clean
	canonicalName = clean
	if td != nil {
		compKey = td.ID
		canonicalName = td.Name
		compID = td.ID
	}
	return td, compKey, canonicalName, compID
}

// extractGpuKernelMetaV2 extracts `@gpu_kernel` metadata supporting both 1D scalar `workgroupSize: N`
// and 3D tuple `workgroupSize: [x, y, z]` (`1 <= x*y*z <= 1024`).
func (c *hirCompiler) extractGpuKernelMetaV2(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function) {
	wgX, wgY, wgZ := 64, 1, 1
	wgSize := 64
	invalidOpt := ""
	wgSizeErr := ""
	seenGpuDec := false

	for _, dec := range stmt.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil {
			continue
		}
		var callee *ast.Node
		var callExpr *ast.CallExpression
		if expr.Kind == ast.KindIdentifier {
			callee = expr
		} else if expr.Kind == ast.KindCallExpression {
			ce := expr.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier {
				callee = ce.Expression
				callExpr = ce
			}
		}
		if callee == nil || callee.Text() != "gpu_kernel" || !isOwnedPreludeSymbol(c.check, callee) {
			continue
		}
		if seenGpuDec {
			invalidOpt = fmt.Sprintf("@gpu_kernel %s duplicate @gpu_kernel decorator is not allowed", hf.Name)
			break
		}
		seenGpuDec = true
		if callExpr == nil {
			continue
		}
		var argNodes []*ast.Node
		if callExpr.Arguments != nil {
			argNodes = callExpr.Arguments.Nodes
		}
		if len(argNodes) == 0 {
			continue
		}
		if len(argNodes) > 1 {
			invalidOpt = fmt.Sprintf("@gpu_kernel %s accepts at most 1 options object argument (got %d)", hf.Name, len(argNodes))
			break
		}
		optNode := argNodes[0]
		for optNode != nil && optNode.Kind == ast.KindParenthesizedExpression {
			optNode = optNode.AsParenthesizedExpression().Expression
		}
		if optNode == nil || optNode.Kind != ast.KindObjectLiteralExpression {
			wgSize = -1
			break
		}
		seenWg := false
		for _, prop := range optNode.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind != ast.KindPropertyAssignment {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s options only supports literal 'workgroupSize' property assignment", hf.Name)
				wgSize = -1
				break
			}
			pa := prop.AsPropertyAssignment()
			pname, ok := schema.SafePropNameText(pa.Name())
			if !ok || pname != "workgroupSize" {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s unsupported option '%s' (only 'workgroupSize' is allowed)", hf.Name, pname)
				wgSize = -1
				break
			}
			if seenWg {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s duplicate 'workgroupSize' option", hf.Name)
				wgSize = -1
				break
			}
			seenWg = true

			valNode := unwrapParensAndAsConst(pa.Initializer)
			if valNode != nil && valNode.Kind == ast.KindArrayLiteralExpression {
				elems := valNode.AsArrayLiteralExpression().Elements.Nodes
				if len(elems) != 3 {
					wgSizeErr = fmt.Sprintf("@gpu_kernel %s 3D workgroupSize tuple must have exactly 3 positive integer dimensions [x, y, z] (got %d)", hf.Name, len(elems))
					break
				}
				var dims [3]int64
				badDim := false
				for di := 0; di < 3; di++ {
					v, okDim := c.parseGpuLiteralInt(elems[di], sf)
					if !okDim || v < 1 {
						wgSizeErr = fmt.Sprintf("@gpu_kernel %s 3D workgroupSize dimension %d must be a positive integer constant >= 1", hf.Name, di)
						badDim = true
						break
					}
					dims[di] = v
				}
				if badDim {
					break
				}
				if dims[0] > gpuMaxWorkgroupInvocations || dims[1] > gpuMaxWorkgroupInvocations || dims[2] > gpuMaxWorkgroupInvocations ||
					dims[0]*dims[1] > gpuMaxWorkgroupInvocations || dims[0]*dims[1]*dims[2] > gpuMaxWorkgroupInvocations {
					wgSizeErr = fmt.Sprintf("@gpu_kernel %s 3D workgroupSize [%d, %d, %d] exceeds maximum %d invocations per workgroup",
						hf.Name, dims[0], dims[1], dims[2], gpuMaxWorkgroupInvocations)
					break
				}
				wgX, wgY, wgZ = int(dims[0]), int(dims[1]), int(dims[2])
				wgSize = wgX * wgY * wgZ
				continue
			}

			v, okScalar := c.parseGpuLiteralInt(pa.Initializer, sf)
			if !okScalar {
				wgSize = -1
			} else if v > gpuMaxWorkgroupInvocations {
				wgSizeErr = fmt.Sprintf("@gpu_kernel %s workgroupSize %d exceeds maximum %d invocations per workgroup",
					hf.Name, v, gpuMaxWorkgroupInvocations)
			} else if v <= 0 {
				wgSize = int(v)
			} else {
				wgX, wgY, wgZ = int(v), 1, 1
				wgSize = int(v)
			}
		}
		if invalidOpt != "" || wgSizeErr != "" {
			break
		}
	}

	if invalidOpt != "" {
		c.addError("r11-gpu-invalid-workgroup", "r01-gpu", "types", invalidOpt, sf, stmt)
	} else if wgSizeErr != "" {
		c.addError("r11-gpu-workgroup-size", "r01-gpu", "types", wgSizeErr, sf, stmt)
	} else if wgSize <= 0 {
		c.addError("r11-gpu-invalid-workgroup", "r01-gpu", "types",
			fmt.Sprintf("@gpu_kernel %s workgroupSize must be an integer in 1..%d (got %d)", hf.Name, gpuMaxWorkgroupInvocations, wgSize), sf, stmt)
	}

	gk := &schema.GpuKernel{
		Name:          hf.Name,
		WorkgroupSize: wgSize,
		WorkgroupDims: []int{wgX, wgY, wgZ},
	}
	for i, p := range hf.Params {
		if elem, ok := types.ParseGenericArg(p.Type, "StorageReadBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageReadBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readonly", ElementType: elem,
			})
		} else if elem, ok := types.ParseGenericArg(p.Type, "StorageBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readwrite", ElementType: elem,
			})
		} else if elem, ok := types.ParseGenericArg(p.Type, "UniformBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s UniformBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "uniform", ElementType: elem,
			})
		} else if c.isValuePlaneType(p.Type) {
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "uniform", ElementType: p.Type,
			})
		} else {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
				fmt.Sprintf("@gpu_kernel %s parameter '%s' cannot have managed type '%s'", hf.Name, p.Name, p.Type), sf, stmt)
		}
	}
	hf.GpuKernel = gk
}

func unwrapParensAndAsConst(n *ast.Node) *ast.Node {
	for n != nil {
		if n.Kind == ast.KindParenthesizedExpression {
			n = n.AsParenthesizedExpression().Expression
			continue
		}
		if n.Kind == ast.KindAsExpression {
			ae := n.AsAsExpression()
			if ae.Type != nil && ae.Type.Kind == ast.KindTypeReference && schema.EntityNameText(ae.Type.AsTypeReferenceNode().TypeName) == "const" {
				n = ae.Expression
				continue
			}
		}
		break
	}
	return n
}

func (c *hirCompiler) parseGpuLiteralInt(exprNode *ast.Node, sf *ast.SourceFile) (int64, bool) {
	initNode := exprNode
	validCast := true
	var castTypes []string
	for initNode != nil {
		if initNode.Kind == ast.KindParenthesizedExpression {
			initNode = initNode.AsParenthesizedExpression().Expression
			continue
		}
		if initNode.Kind == ast.KindAsExpression {
			ae := initNode.AsAsExpression()
			castT := c.resolveTypeNode(ae.Type, nil, 0)
			if _, isInt := prelude.IntScalars[castT]; !isInt {
				validCast = false
				break
			}
			castTypes = append(castTypes, castT)
			initNode = ae.Expression
			continue
		}
		if initNode.Kind == ast.KindTypeAssertionExpression {
			ta := initNode.AsTypeAssertion()
			castT := c.resolveTypeNode(ta.Type, nil, 0)
			if _, isInt := prelude.IntScalars[castT]; !isInt {
				validCast = false
				break
			}
			castTypes = append(castTypes, castT)
			initNode = ta.Expression
			continue
		}
		break
	}
	if !validCast || initNode == nil || initNode.Kind != ast.KindNumericLiteral {
		return 0, false
	}
	for i := 0; i+1 < len(castTypes); i++ {
		if castTypes[i] != castTypes[i+1] {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("chained 'as %s' cast cannot launder scalar '%s'; use an explicit conversion call", castTypes[i], castTypes[i+1]), sf, exprNode)
		}
	}
	rawTok := schema.TrimmedNodeText(sf, initNode)
	v, ok := compat.ParseExactIntLiteral(rawTok, false)
	if !ok || !v.IsInt64() {
		return 0, false
	}
	for _, ct := range castTypes {
		if !compat.CheckIntLiteralInRange(v, ct) {
			c.addError("r01-d-integer-range", "r01-numeric-literals", "types",
				fmt.Sprintf("integer literal '%s' (negated=false) out of range for %s", rawTok, ct), sf, exprNode)
		}
	}
	return v.Int64(), true
}

func (c *hirCompiler) evalGpuConstInt(node *ast.Node, sf *ast.SourceFile, depth int) (int64, bool) {
	if node == nil || depth > gpuConstIntRecursionMaxDepth {
		return 0, false
	}
	for node != nil && node.Kind == ast.KindParenthesizedExpression {
		node = node.AsParenthesizedExpression().Expression
	}
	if node == nil {
		return 0, false
	}
	switch node.Kind {
	case ast.KindNumericLiteral, ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if v, ok := c.parseGpuLiteralInt(node, sf); ok {
			return v, true
		}
		// Allow cast around a const expression like `(TILE * TILE) as u32`.
		if node.Kind == ast.KindAsExpression {
			ae := node.AsAsExpression()
			castT := c.resolveTypeNode(ae.Type, nil, 0)
			if _, isInt := prelude.IntScalars[castT]; isInt {
				return c.evalGpuConstInt(ae.Expression, sf, depth+1)
			}
		} else if node.Kind == ast.KindTypeAssertionExpression {
			ta := node.AsTypeAssertion()
			castT := c.resolveTypeNode(ta.Type, nil, 0)
			if _, isInt := prelude.IntScalars[castT]; isInt {
				return c.evalGpuConstInt(ta.Expression, sf, depth+1)
			}
		}
		return 0, false
	case ast.KindPrefixUnaryExpression:
		pu := node.AsPrefixUnaryExpression()
		v, ok := c.evalGpuConstInt(pu.Operand, sf, depth+1)
		if !ok {
			return 0, false
		}
		switch pu.Operator {
		case ast.KindPlusToken:
			return v, true
		case ast.KindMinusToken:
			if v == math.MinInt64 {
				return 0, false
			}
			return -v, true
		}
		return 0, false
	case ast.KindBinaryExpression:
		be := node.AsBinaryExpression()
		lv, okL := c.evalGpuConstInt(be.Left, sf, depth+1)
		rv, okR := c.evalGpuConstInt(be.Right, sf, depth+1)
		if !okL || !okR {
			return 0, false
		}
		switch be.OperatorToken.Kind {
		case ast.KindPlusToken:
			if (rv > 0 && lv > math.MaxInt64-rv) || (rv < 0 && lv < math.MinInt64-rv) {
				return 0, false
			}
			return lv + rv, true
		case ast.KindMinusToken:
			if (rv < 0 && lv > math.MaxInt64+rv) || (rv > 0 && lv < math.MinInt64+rv) {
				return 0, false
			}
			return lv - rv, true
		case ast.KindAsteriskToken:
			if lv != 0 && rv != 0 {
				res := lv * rv
				if res/lv != rv {
					return 0, false
				}
				return res, true
			}
			return 0, true
		}
		return 0, false
	case ast.KindIdentifier:
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
		if sym == nil {
			return 0, false
		}
		decl := sym.ValueDeclaration
		if decl == nil && len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		if decl == nil || decl.Kind != ast.KindVariableDeclaration {
			return 0, false
		}
		if decl.Parent == nil || decl.Parent.Kind != ast.KindVariableDeclarationList || decl.Parent.Flags&ast.NodeFlagsConst == 0 {
			return 0, false
		}
		vd := decl.AsVariableDeclaration()
		if vd.Initializer == nil {
			return 0, false
		}
		declSF := ast.GetSourceFileOfNode(decl)
		if declSF == nil {
			declSF = sf
		}
		return c.evalGpuConstInt(vd.Initializer, declSF, depth+1)
	}
	return 0, false
}

func alignUpInt(v, align int) int {
	if align <= 1 {
		return v
	}
	rem := v % align
	if rem == 0 {
		return v
	}
	return v + (align - rem)
}

// gpuWorkgroupSharedElemLayout returns (byteSize, align, ok) for a WorkgroupShared<T> element type.
// Allowed types: 32-bit fixed-width scalars (i32, u32, f32), SIMD f32 value vectors/matrices (Vec2f..Mat4f),
// and fixed-layout `@value` / `@component` structs composed recursively of those types.
func (c *hirCompiler) gpuWorkgroupSharedElemLayout(ty string, visiting map[string]bool) (int, int, bool) {
	if base := c.readonlyViewBase[ty]; base != "" && base != ty {
		ty = base
	}
	switch ty {
	case "i32", "u32", "f32":
		return 4, 4, true
	case "Vec2f":
		return 8, 8, true
	case "Vec3f":
		return 12, 16, true
	case "Vec4f", "Quatf":
		return 16, 16, true
	case "Mat4f":
		return 64, 16, true
	}
	if visiting[ty] {
		return 0, 0, false
	}
	td := c.typeByID[ty]
	if td == nil || (td.Kind != "value" && td.Kind != "component") {
		return 0, 0, false
	}
	c.ensureTypePopulated(td)
	if len(td.Fields) == 0 {
		return 0, 0, false
	}
	visiting[ty] = true
	defer delete(visiting, ty)
	offset := 0
	maxAlign := 4
	for _, f := range td.Fields {
		fSize, fAlign, ok := c.gpuWorkgroupSharedElemLayout(f.Type, visiting)
		if !ok || fSize <= 0 {
			return 0, 0, false
		}
		offset = alignUpInt(offset, fAlign)
		offset += fSize
		if fAlign > maxAlign {
			maxAlign = fAlign
		}
	}
	return alignUpInt(offset, maxAlign), maxAlign, true
}

// tryLowerEcsGpuV2DirectCall lowers E6 GPU v2 direct intrinsics:
// local/workgroup index built-ins, `gpuWorkgroupBarrier`, `declareWorkgroupShared<T>(count)`, and 9 `gpuAtomic*` ops.
func (c *hirCompiler) tryLowerEcsGpuV2DirectCall(
	cname string,
	ce *ast.CallExpression,
	expectedType string,
	scope *hirScope,
	sp schema.Span,
) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file

	switch cname {
	case "gpuLocalInvocationIdX", "gpuLocalInvocationIdY", "gpuLocalInvocationIdZ",
		"gpuWorkgroupIdX", "gpuWorkgroupIdY", "gpuWorkgroupIdZ",
		"gpuLocalInvocationIndex":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				fmt.Sprintf("%s() is only permitted inside @gpu_kernel functions", cname), sf, ce.AsNode())
		}
		return &schema.Expr{Kind: "gpu_builtin", Op: cname, Type: "u32", Span: sp}, true

	case "gpuWorkgroupBarrier":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				"gpuWorkgroupBarrier() is only permitted inside @gpu_kernel functions", sf, ce.AsNode())
		}
		return &schema.Expr{Kind: "gpu_builtin", Op: "gpuWorkgroupBarrier", Type: "void", Span: sp}, true

	case "declareWorkgroupShared":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				"declareWorkgroupShared<T>(count) is only permitted inside @gpu_kernel functions", sf, ce.AsNode())
		}
		elemT := ""
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			elemT = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
		}
		if elemT == "" || elemT == "unknown" {
			if el, ok := types.IsDirectWorkgroupSharedType(expectedType); ok {
				elemT = el
			}
		}
		elemSize, elemAlign, validElem := c.gpuWorkgroupSharedElemLayout(elemT, map[string]bool{})
		elemStride := alignUpInt(elemSize, elemAlign)
		if !validElem || elemStride <= 0 {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
				fmt.Sprintf("declareWorkgroupShared<%s> requires a 32-bit scalar (i32, u32, f32), Vec2f..Mat4f, or fixed-layout @value struct", elemT), sf, ce.AsNode())
			if elemT == "" {
				elemT = "u32"
			}
			elemStride = 4
		}

		var count int64
		countOK := false
		if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
			count, countOK = c.evalGpuConstInt(ce.Arguments.Nodes[0], sf, 0)
		}
		if !countOK || count <= 0 {
			c.addError("r11-gpu-shared-limit", "r01-gpu", "types",
				"declareWorkgroupShared(count) requires a compile-time positive integer constant length", sf, ce.AsNode())
			count = 1
		}

		var byteSize int
		if count > int64(gpuMaxWorkgroupSharedBytes) || count*int64(elemStride) > math.MaxInt32 {
			byteSize = gpuMaxWorkgroupSharedBytes + 1
		} else {
			byteSize = int(count) * elemStride
		}

		bufName := "shared_0"
		if fb.fn.GpuKernel != nil {
			bufName = fmt.Sprintf("shared_%d", len(fb.fn.GpuKernel.SharedBuffers))
			fb.fn.GpuKernel.SharedBuffers = append(fb.fn.GpuKernel.SharedBuffers, schema.GpuWorkgroupShared{
				Name:        bufName,
				ElementType: elemT,
				Count:       int(count),
				ByteSize:    byteSize,
				Span:        sp,
			})
			if fb.fn.GpuKernel.TotalSharedBytes <= gpuMaxWorkgroupSharedBytes {
				fb.fn.GpuKernel.TotalSharedBytes += byteSize
			} else if byteSize > 0 && fb.fn.GpuKernel.TotalSharedBytes <= math.MaxInt32-byteSize {
				fb.fn.GpuKernel.TotalSharedBytes += byteSize
			}
		}
		return &schema.Expr{
			Kind:      "gpu_shared",
			Op:        "declare",
			Name:      bufName,
			Type:      "WorkgroupShared<" + elemT + ">",
			OwnerType: elemT,
			IntVal:    strconv.FormatInt(count, 10),
			Span:      sp,
		}, true
	}

	if prelude.IsGpuAtomicFunc(cname) {
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				fmt.Sprintf("%s() is only permitted inside @gpu_kernel functions", cname), sf, ce.AsNode())
		}
		wantArgs := 3
		if cname == "gpuAtomicCompareExchange" {
			wantArgs = 4
		}
		var rawArgs []*ast.Node
		if ce.Arguments != nil {
			rawArgs = ce.Arguments.Nodes
		}
		if len(rawArgs) != wantArgs {
			c.addError("r11-gpu-atomic-type", "r01-gpu", "types",
				fmt.Sprintf("%s expects %d arguments, got %d", cname, wantArgs, len(rawArgs)), sf, ce.AsNode())
			return &schema.Expr{Kind: "gpu_atomic", Op: cname, Type: "u32", Span: sp}, true
		}

		targetExpr := c.lowerExpr(rawArgs[0], "", scope)
		elem := ""
		if el, ok := types.ParseGenericArg(targetExpr.Type, "StorageBuffer"); ok {
			elem = el
		} else if el, ok := types.IsDirectWorkgroupSharedType(targetExpr.Type); ok {
			elem = el
		} else if _, isRO := types.ParseGenericArg(targetExpr.Type, "StorageReadBuffer"); isRO {
			c.addError("r11-gpu-atomic-type", "r01-gpu", "types",
				fmt.Sprintf("%s requires mutable StorageBuffer<i32 | u32> or WorkgroupShared<i32 | u32>, got read-only '%s'", cname, targetExpr.Type), sf, rawArgs[0])
		} else {
			c.addError("r11-gpu-atomic-type", "r01-gpu", "types",
				fmt.Sprintf("%s requires StorageBuffer<i32 | u32> or WorkgroupShared<i32 | u32>, got '%s'", cname, targetExpr.Type), sf, rawArgs[0])
		}

		explicitElem := ""
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			explicitElem = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
			if explicitElem != "i32" && explicitElem != "u32" {
				c.addError("r11-gpu-atomic-type", "r01-gpu", "types",
					fmt.Sprintf("%s only supports 32-bit integer atomic element types i32 or u32, got '%s'", cname, explicitElem), sf, ce.TypeArguments.Nodes[0])
			}
		}

		if elem != "" && elem != "i32" && elem != "u32" {
			c.addError("r11-gpu-atomic-type", "r01-gpu", "types",
				fmt.Sprintf("%s only supports 32-bit integer atomic element types i32 or u32, got '%s'", cname, elem), sf, rawArgs[0])
		}
		if elem == "" {
			if explicitElem == "i32" || explicitElem == "u32" {
				elem = explicitElem
			} else {
				elem = "u32"
			}
		}

		idxExpr := c.lowerExpr(rawArgs[1], "u32", scope)
		c.checkScalarCompat("u32", idxExpr.Type, sf, rawArgs[1])

		valExpr := c.lowerExpr(rawArgs[2], elem, scope)
		if elem == "i32" || elem == "u32" {
			c.checkScalarCompat(elem, valExpr.Type, sf, rawArgs[2])
		}

		atomicArgs := []*schema.Expr{idxExpr, valExpr}
		if cname == "gpuAtomicCompareExchange" {
			desExpr := c.lowerExpr(rawArgs[3], elem, scope)
			if elem == "i32" || elem == "u32" {
				c.checkScalarCompat(elem, desExpr.Type, sf, rawArgs[3])
			}
			atomicArgs = append(atomicArgs, desExpr)
		}

		return &schema.Expr{
			Kind:      "gpu_atomic",
			Op:        cname,
			Type:      elem,
			OwnerType: elem,
			Receiver:  targetExpr,
			Args:      atomicArgs,
			Span:      sp,
		}, true
	}

	return nil, false
}

// tryLowerEcsGpuV2MethodCall lowers E5 `CommandBuffer` methods (`spawn`, `despawn`, `addComponent`, `removeComponent`)
// with zero `alloc`, zero `managed_ref`, and zero `host_call` effects.
func (c *hirCompiler) tryLowerEcsGpuV2MethodCall(
	baseType, mname string,
	recv *schema.Expr,
	ce *ast.CallExpression,
	isOpt bool,
	scope *hirScope,
	sp schema.Span,
) (*schema.Expr, bool) {
	if baseType != "CommandBuffer" {
		return nil, false
	}
	fb := scope.fn
	sf := fb.file
	wrapOpt := func(t string) string {
		if isOpt {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	var rawArgs []*ast.Node
	if ce.Arguments != nil {
		rawArgs = ce.Arguments.Nodes
	}

	switch mname {
	case "spawn":
		compNodes := rawArgs
		if len(rawArgs) == 1 {
			unwrapped := rawArgs[0]
			for unwrapped != nil && unwrapped.Kind == ast.KindParenthesizedExpression {
				unwrapped = unwrapped.AsParenthesizedExpression().Expression
			}
			if unwrapped != nil && unwrapped.Kind == ast.KindArrayLiteralExpression {
				compNodes = unwrapped.AsArrayLiteralExpression().Elements.Nodes
			}
		}
		args := make([]*schema.Expr, 0, len(compNodes))
		for _, cn := range compNodes {
			ae := c.lowerExpr(cn, "", scope)
			compTD, _, canonicalName, _ := c.resolveEcsComponentRef(ae.Type)
			if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
				c.addError("r10-component-nonvalue", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.spawn component argument '%s' must be a @component or @value type", canonicalName), sf, cn)
			}
			args = append(args, ae)
		}
		return &schema.Expr{
			Kind:     "ecs_cmd",
			Op:       "spawn",
			Type:     wrapOpt("Handle<unknown>"),
			Receiver: recv,
			Args:     args,
			Optional: isOpt,
			Span:     sp,
		}, true

	case "despawn":
		var args []*schema.Expr
		if len(rawArgs) >= 1 {
			ent := c.lowerExpr(rawArgs[0], "Handle<unknown>", scope)
			if _, ok := types.ParseGenericArg(ent.Type, "Handle"); !ok {
				c.addError("r01-d-scalar-type", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.despawn requires a Handle<T> entity argument, got '%s'", ent.Type), sf, rawArgs[0])
			}
			args = append(args, ent)
		}
		return &schema.Expr{
			Kind:     "ecs_cmd",
			Op:       "despawn",
			Type:     wrapOpt("void"),
			Receiver: recv,
			Args:     args,
			Optional: isOpt,
			Span:     sp,
		}, true

	case "addComponent":
		var args []*schema.Expr
		ownerID := ""
		targetName := ""
		if len(rawArgs) >= 1 {
			ent := c.lowerExpr(rawArgs[0], "Handle<unknown>", scope)
			if _, ok := types.ParseGenericArg(ent.Type, "Handle"); !ok {
				c.addError("r01-d-scalar-type", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.addComponent requires a Handle<T> entity argument, got '%s'", ent.Type), sf, rawArgs[0])
			}
			args = append(args, ent)
		}
		if len(rawArgs) >= 2 {
			expComp := ""
			if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
				expComp = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
			}
			compExpr := c.lowerExpr(rawArgs[1], expComp, scope)
			if expComp != "" && expComp != "unknown" {
				c.checkScalarCompat(expComp, compExpr.Type, sf, rawArgs[1])
			}
			compTD, _, canonicalName, compID := c.resolveEcsComponentRef(compExpr.Type)
			if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
				c.addError("r10-component-nonvalue", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.addComponent component argument '%s' must be a @component or @value type", canonicalName), sf, rawArgs[1])
			}
			ownerID = compID
			targetName = canonicalName
			args = append(args, compExpr)
		}
		return &schema.Expr{
			Kind:      "ecs_cmd",
			Op:        "add_component",
			Type:      wrapOpt("void"),
			OwnerType: ownerID,
			Target:    targetName,
			Receiver:  recv,
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true

	case "removeComponent":
		var args []*schema.Expr
		ownerID := ""
		targetName := ""
		if len(rawArgs) >= 1 {
			ent := c.lowerExpr(rawArgs[0], "Handle<unknown>", scope)
			if _, ok := types.ParseGenericArg(ent.Type, "Handle"); !ok {
				c.addError("r01-d-scalar-type", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.removeComponent requires a Handle<T> entity argument, got '%s'", ent.Type), sf, rawArgs[0])
			}
			args = append(args, ent)
		}
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			compT := c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
			compTD, _, canonicalName, compID := c.resolveEcsComponentRef(compT)
			if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
				c.addError("r10-component-nonvalue", "r01-kernel", "types",
					fmt.Sprintf("CommandBuffer.removeComponent<%s> requires a @component or @value type", canonicalName), sf, ce.TypeArguments.Nodes[0])
			}
			ownerID = compID
			targetName = canonicalName
		} else {
			c.addError("r10-component-nonvalue", "r01-kernel", "types",
				"CommandBuffer.removeComponent<T>(entity) requires an explicit component type argument <T>", sf, ce.AsNode())
		}
		return &schema.Expr{
			Kind:      "ecs_cmd",
			Op:        "remove_component",
			Type:      wrapOpt("void"),
			OwnerType: ownerID,
			Target:    targetName,
			Receiver:  recv,
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true
	}

	return nil, false
}

// inferEcsGpuV2DirectCallType infers canonical HIR return types for E6 GPU v2 direct calls.
func (c *hirCompiler) inferEcsGpuV2DirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	switch cname {
	case "gpuLocalInvocationIdX", "gpuLocalInvocationIdY", "gpuLocalInvocationIdZ",
		"gpuWorkgroupIdX", "gpuWorkgroupIdY", "gpuWorkgroupIdZ",
		"gpuLocalInvocationIndex":
		return "u32", true
	case "gpuWorkgroupBarrier":
		return "void", true
	case "declareWorkgroupShared":
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			return "WorkgroupShared<" + c.resolveTypeNode(ce.TypeArguments.Nodes[0], scope.fn.typeSubst, 0) + ">", true
		}
		return "WorkgroupShared<unknown>", true
	}
	if prelude.IsGpuAtomicFunc(cname) {
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			return c.resolveTypeNode(ce.TypeArguments.Nodes[0], scope.fn.typeSubst, 0), true
		}
		if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
			targetT := c.inferExprHirType(ce.Arguments.Nodes[0], scope)
			if el, ok := types.ParseGenericArg(targetT, "StorageBuffer"); ok {
				return el, true
			}
			if el, ok := types.IsDirectWorkgroupSharedType(targetT); ok {
				return el, true
			}
		}
		return "u32", true
	}
	return "", false
}

// inferEcsGpuV2MethodCallType infers canonical HIR return types for E5 `CommandBuffer` method calls.
func (c *hirCompiler) inferEcsGpuV2MethodCallType(baseType, mname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	_ = ce
	_ = scope
	if baseType != "CommandBuffer" {
		return "", false
	}
	switch mname {
	case "spawn":
		return "Handle<unknown>", true
	case "despawn", "addComponent", "removeComponent":
		return "void", true
	}
	return "", false
}

// validateGpuKernelV2Body verifies E6 per-kernel shared memory budget (`<= 16,384` bytes).
func (c *hirCompiler) validateGpuKernelV2Body(hf *schema.Function) {
	if hf == nil || hf.GpuKernel == nil {
		return
	}
	if hf.GpuKernel.TotalSharedBytes > gpuMaxWorkgroupSharedBytes {
		sp := hf.Span
		if len(hf.GpuKernel.SharedBuffers) > 0 {
			last := hf.GpuKernel.SharedBuffers[len(hf.GpuKernel.SharedBuffers)-1]
			if last.Span.File != "" {
				sp = last.Span
			}
		}
		c.appendDiag(schema.Diagnostic{
			Code:     "r11-gpu-shared-limit",
			RuleID:   "r01-gpu",
			Phase:    "semantic",
			Severity: "error",
			Message: fmt.Sprintf("@gpu_kernel '%s' total workgroup shared memory %d bytes exceeds maximum %d bytes (16 KiB)",
				hf.Name, hf.GpuKernel.TotalSharedBytes, gpuMaxWorkgroupSharedBytes),
			Span: sp,
		})
	}
}
