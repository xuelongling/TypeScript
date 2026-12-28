// SPDX-License-Identifier: Apache-2.0
// Wave P4-4A GPU Compute v3: Typed u32-indexed BindlessBuffers<T>, BindlessTextures2D<F>,
// PushConstants<P>, IndirectDispatchArgs, gpuSubgroupAdd/Broadcast, packed Vec4f/f16 helpers,
// static 64-bit BDA pointer rejection, and WebGPU 1.0 multi-texture Bindless rejection.
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const gpuMaxPushConstantBytes = 128

func isForbiddenBdaTypeName(raw string) bool {
	clean := strings.TrimSpace(raw)
	if idx := strings.LastIndexByte(clean, ':'); idx >= 0 {
		clean = clean[idx+1:]
	}
	if idx := strings.IndexByte(clean, '<'); idx > 0 {
		clean = clean[:idx]
	}
	if idx := strings.Index(clean, "__"); idx > 0 {
		clean = clean[:idx]
	}
	switch clean {
	case "GpuPointer", "DevicePointer", "DevicePtr", "RawPointer", "RawPtr",
		"BufferDeviceAddress", "PhysicalStorageBuffer", "Pointer", "bda", "BDA":
		return true
	}
	return false
}

func isForbiddenBdaIntrinsic(name string) bool {
	switch name {
	case "gpuLoadPtr", "gpuStorePtr", "bdaLoad", "bdaStore", "gpuPtrOffset", "gpuPtrAdd", "ptrAdd":
		return true
	}
	return false
}

func (c *hirCompiler) isWebGpuTarget() bool {
	t := strings.ToLower(strings.TrimSpace(c.target))
	return strings.HasPrefix(t, "wasm32") || strings.Contains(t, "webgpu") || strings.Contains(t, "wgsl")
}

func (c *hirCompiler) gpuV3ElemLayout(ty string, visiting map[string]bool) (int, int, bool) {
	if base := c.readonlyViewBase[ty]; base != "" && base != ty {
		ty = base
	}
	switch ty {
	case "f16":
		return 2, 2, true
	case "IndirectDispatchArgs":
		return 12, 4, true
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
	return c.gpuWorkgroupSharedElemLayout(ty, visiting)
}

func (c *hirCompiler) gpuV3ParamIsAllowed(ty string) bool {
	if ty == "IndirectDispatchArgs" || ty == "f16" {
		return true
	}
	return c.isValuePlaneType(ty)
}

// extractGpuKernelMetaV3 handles @gpu_kernel options (workgroupSize, nonDeterministic, indirect)
// and v3 resource bindings (BindlessBuffers<T>, BindlessTextures2D<F>, PushConstants<P>).
func (c *hirCompiler) extractGpuKernelMetaV3(sf *ast.SourceFile, stmt *ast.Node, hf *schema.Function) {
	wgX, wgY, wgZ := 64, 1, 1
	wgSize := 64
	invalidOpt := ""
	wgSizeErr := ""
	seenGpuDec := false
	nonDetOpt := false
	indirectOpt := false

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
				invalidOpt = fmt.Sprintf("@gpu_kernel %s options only supports literal property assignments", hf.Name)
				wgSize = -1
				break
			}
			pa := prop.AsPropertyAssignment()
			pname, ok := schema.SafePropNameText(pa.Name())
			if !ok {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s invalid option name", hf.Name)
				wgSize = -1
				break
			}
			switch pname {
			case "nonDeterministic":
				vn := unwrapParensAndAsConst(pa.Initializer)
				if vn != nil && vn.Kind == ast.KindTrueKeyword {
					nonDetOpt = true
				} else if vn == nil || vn.Kind != ast.KindFalseKeyword {
					invalidOpt = fmt.Sprintf("@gpu_kernel %s option 'nonDeterministic' must be a boolean literal", hf.Name)
					wgSize = -1
				}
			case "indirect":
				vn := unwrapParensAndAsConst(pa.Initializer)
				if vn != nil && vn.Kind == ast.KindTrueKeyword {
					indirectOpt = true
				} else if vn == nil || vn.Kind != ast.KindFalseKeyword {
					invalidOpt = fmt.Sprintf("@gpu_kernel %s option 'indirect' must be a boolean literal", hf.Name)
					wgSize = -1
				}
			case "workgroupSize":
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
			default:
				invalidOpt = fmt.Sprintf("@gpu_kernel %s unsupported option '%s' (allowed: workgroupSize, nonDeterministic, indirect)", hf.Name, pname)
				wgSize = -1
			}
			if invalidOpt != "" || wgSizeErr != "" {
				break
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

	if nonDetOpt {
		hf.Markers = append(hf.Markers, "gpu_nondeterministic")
	}
	if indirectOpt {
		hf.Markers = append(hf.Markers, "gpu_indirect")
	}

	gk := &schema.GpuKernel{
		Name:          hf.Name,
		WorkgroupSize: wgSize,
		WorkgroupDims: []int{wgX, wgY, wgZ},
	}
	for i, p := range hf.Params {
		if isForbiddenBdaTypeName(p.Type) {
			c.addError("r11-gpu-forbid-bda", "r01-gpu", "types",
				fmt.Sprintf("@gpu_kernel %s parameter '%s' forbids raw 64-bit BDA pointer type '%s'; use typed u32-indexed BindlessBuffers<T>", hf.Name, p.Name, p.Type), sf, stmt)
			continue
		}
		if elem, ok := types.ParseGenericArg(p.Type, "StorageReadBuffer"); ok {
			if isForbiddenBdaTypeName(elem) {
				c.addError("r11-gpu-forbid-bda", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageReadBuffer<%s> forbids raw 64-bit BDA pointer element type", hf.Name, elem), sf, stmt)
			} else if !c.gpuV3ParamIsAllowed(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageReadBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readonly", ElementType: elem,
			})
		} else if elem, ok := types.ParseGenericArg(p.Type, "StorageBuffer"); ok {
			if isForbiddenBdaTypeName(elem) {
				c.addError("r11-gpu-forbid-bda", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageBuffer<%s> forbids raw 64-bit BDA pointer element type", hf.Name, elem), sf, stmt)
			} else if !c.gpuV3ParamIsAllowed(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readwrite", ElementType: elem,
			})
		} else if elem, ok := types.ParseGenericArg(p.Type, "UniformBuffer"); ok {
			if !c.gpuV3ParamIsAllowed(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s UniformBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "uniform", ElementType: elem,
			})
		} else if elem, ok := types.ParseGenericArg(p.Type, "BindlessBuffers"); ok {
			if isForbiddenBdaTypeName(elem) {
				c.addError("r11-gpu-forbid-bda", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s BindlessBuffers<%s> forbids raw 64-bit BDA pointer element type", hf.Name, elem), sf, stmt)
			} else if !c.gpuV3ParamIsAllowed(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s BindlessBuffers<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "bindless_buffer_array", ElementType: elem,
			})
		} else if fmtArg, ok := types.ParseGenericArg(p.Type, "BindlessTextures2D"); ok {
			if c.isWebGpuTarget() {
				c.addError("r11-gpu-webgpu-no-bindless-textures", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s BindlessTextures2D<%s> is not supported on target '%s' (WebGPU 1.0 forbids multi-texture bindless arrays)", hf.Name, fmtArg, c.target), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "bindless_texture_2d_array", ElementType: fmtArg,
			})
		} else if pcElem, ok := types.ParseGenericArg(p.Type, "PushConstants"); ok {
			if !c.gpuV3ParamIsAllowed(pcElem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s PushConstants<%s> requires a value-plane struct or scalar type", hf.Name, pcElem), sf, stmt)
			} else if sz, al, okLay := c.gpuV3ElemLayout(pcElem, map[string]bool{}); okLay {
				aligned := alignUpInt(sz, al)
				if aligned > gpuMaxPushConstantBytes {
					c.addError("r11-gpu-push-constant-limit", "r01-gpu", "types",
						fmt.Sprintf("@gpu_kernel %s PushConstants<%s> size %d bytes exceeds %d byte limit", hf.Name, pcElem, aligned, gpuMaxPushConstantBytes), sf, stmt)
				}
			}
			gk.Bindings = append(gk.Bindings, schema.GpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "push_constant", ElementType: pcElem,
			})
		} else if c.gpuV3ParamIsAllowed(p.Type) {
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

func (c *hirCompiler) isBindlessType(t string) bool {
	if _, ok := types.ParseGenericArg(t, "BindlessBuffers"); ok {
		return true
	}
	if _, ok := types.ParseGenericArg(t, "BindlessTextures2D"); ok {
		return true
	}
	return false
}

func (c *hirCompiler) validateGpuV3BindlessIndex(baseType string, idx *schema.Expr, sf *ast.SourceFile, idxNode *ast.Node) {
	if !c.isBindlessType(baseType) || idx == nil {
		return
	}
	t := idx.Type
	if t == "u64" || t == "i64" || t == "usize" || t == "isize" || isForbiddenBdaTypeName(t) {
		c.addError("r11-gpu-forbid-bda", "r01-gpu", "types",
			fmt.Sprintf("Bindless table '%s' forbids 64-bit / BDA pointer index type '%s'; use typed u32 index", baseType, t), sf, idxNode)
		return
	}
	if t != "" && t != "unknown" && t != "u32" {
		c.addError("r11-gpu-bindless-index-type", "r01-gpu", "types",
			fmt.Sprintf("Bindless table '%s' requires a u32 descriptor index, got '%s'", baseType, t), sf, idxNode)
	}
}

func (c *hirCompiler) tryLowerGpuV3DirectCall(
	cname string,
	ce *ast.CallExpression,
	scope *hirScope,
	sp schema.Span,
) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file

	if isForbiddenBdaIntrinsic(cname) {
		c.addError("r11-gpu-forbid-bda", "r01-gpu", "lowering",
			fmt.Sprintf("raw 64-bit BDA pointer intrinsic '%s' is strictly forbidden in tsfg @gpu_kernel", cname), sf, ce.AsNode())
		return &schema.Expr{Kind: "gpu_bda", Op: cname, Type: "u32", Span: sp}, true
	}

	var rawArgs []*ast.Node
	if ce.Arguments != nil {
		rawArgs = ce.Arguments.Nodes
	}

	switch cname {
	case "indirectDispatchArgs":
		if len(rawArgs) != 3 {
			c.addError("r11-gpu-indirect-args", "r01-gpu", "types",
				fmt.Sprintf("indirectDispatchArgs expects 3 u32 arguments, got %d", len(rawArgs)), sf, ce.AsNode())
			return &schema.Expr{Kind: "gpu_indirect_args", Op: cname, Type: "IndirectDispatchArgs", Span: sp}, true
		}
		gx := c.lowerExpr(rawArgs[0], "u32", scope)
		gy := c.lowerExpr(rawArgs[1], "u32", scope)
		gz := c.lowerExpr(rawArgs[2], "u32", scope)
		c.checkScalarCompat("u32", gx.Type, sf, rawArgs[0])
		c.checkScalarCompat("u32", gy.Type, sf, rawArgs[1])
		c.checkScalarCompat("u32", gz.Type, sf, rawArgs[2])
		return &schema.Expr{
			Kind: "gpu_indirect_args",
			Op:   "construct",
			Type: "IndirectDispatchArgs",
			Args: []*schema.Expr{gx, gy, gz},
			Span: sp,
		}, true

	case "gpuSubgroupAdd", "gpuSubgroupBroadcast":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				fmt.Sprintf("%s() is only permitted inside @gpu_kernel functions", cname), sf, ce.AsNode())
		}
		wantArgs := 1
		if cname == "gpuSubgroupBroadcast" {
			wantArgs = 2
		}
		if len(rawArgs) != wantArgs {
			c.addError("r11-gpu-subgroup-type", "r01-gpu", "types",
				fmt.Sprintf("%s expects %d argument(s), got %d", cname, wantArgs, len(rawArgs)), sf, ce.AsNode())
			return &schema.Expr{Kind: "gpu_subgroup", Op: cname, Type: "f32", Span: sp}, true
		}
		valHint := ""
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			valHint = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
		}
		valExpr := c.lowerExpr(rawArgs[0], valHint, scope)
		elemT := valExpr.Type
		if elemT != "f32" && elemT != "i32" && elemT != "u32" {
			c.addError("r11-gpu-subgroup-type", "r01-gpu", "types",
				fmt.Sprintf("%s only supports f32, i32, or u32 values, got '%s'", cname, elemT), sf, rawArgs[0])
			elemT = "f32"
		}
		args := []*schema.Expr{valExpr}
		if cname == "gpuSubgroupBroadcast" {
			laneExpr := c.lowerExpr(rawArgs[1], "u32", scope)
			c.checkScalarCompat("u32", laneExpr.Type, sf, rawArgs[1])
			args = append(args, laneExpr)
		}
		return &schema.Expr{Kind: "gpu_subgroup", Op: cname, Type: elemT, Args: args, Span: sp}, true

	case "gpuTextureLoad2D", "gpuTextureSample2D":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				fmt.Sprintf("%s() is only permitted inside @gpu_kernel functions", cname), sf, ce.AsNode())
		}
		if c.isWebGpuTarget() {
			c.addError("r11-gpu-webgpu-no-bindless-textures", "r01-gpu", "lowering",
				fmt.Sprintf("%s() over BindlessTextures2D is rejected on WebGPU 1.0 target '%s'", cname, c.target), sf, ce.AsNode())
		}
		if len(rawArgs) != 3 {
			c.addError("r11-gpu-texture-args", "r01-gpu", "types",
				fmt.Sprintf("%s expects 3 arguments, got %d", cname, len(rawArgs)), sf, ce.AsNode())
			return &schema.Expr{Kind: "gpu_tex", Op: cname, Type: "Vec4f", Span: sp}, true
		}
		texExpr := c.lowerExpr(rawArgs[0], "", scope)
		if _, isTex := types.ParseGenericArg(texExpr.Type, "GpuTexture2D"); !isTex {
			c.addError("r11-gpu-texture-args", "r01-gpu", "types",
				fmt.Sprintf("%s requires GpuTexture2D<F> argument, got '%s'", cname, texExpr.Type), sf, rawArgs[0])
		}
		coordHint := "f32"
		if cname == "gpuTextureLoad2D" {
			coordHint = "u32"
		}
		c0 := c.lowerExpr(rawArgs[1], coordHint, scope)
		c1 := c.lowerExpr(rawArgs[2], coordHint, scope)
		c.checkScalarCompat(coordHint, c0.Type, sf, rawArgs[1])
		c.checkScalarCompat(coordHint, c1.Type, sf, rawArgs[2])
		return &schema.Expr{
			Kind:     "gpu_tex",
			Op:       cname,
			Type:     "Vec4f",
			Receiver: texExpr,
			Args:     []*schema.Expr{c0, c1},
			Span:     sp,
		}, true

	case "gpuUnpackHalf2x16":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				"gpuUnpackHalf2x16() is only permitted inside @gpu_kernel functions", sf, ce.AsNode())
		}
		if len(rawArgs) == 1 {
			a := c.lowerExpr(rawArgs[0], "u32", scope)
			c.checkScalarCompat("u32", a.Type, sf, rawArgs[0])
			return &schema.Expr{Kind: "gpu_packed", Op: "unpackHalf2x16", Type: "Vec2f", Args: []*schema.Expr{a}, Span: sp}, true
		}

	case "gpuPackHalf2x16":
		if fb.fn.Kind != "gpu_kernel" {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "lowering",
				"gpuPackHalf2x16() is only permitted inside @gpu_kernel functions", sf, ce.AsNode())
		}
		if len(rawArgs) == 1 {
			a := c.lowerExpr(rawArgs[0], "Vec2f", scope)
			return &schema.Expr{Kind: "gpu_packed", Op: "packHalf2x16", Type: "u32", Args: []*schema.Expr{a}, Span: sp}, true
		}
	}
	return nil, false
}

func (c *hirCompiler) inferGpuV3DirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	switch cname {
	case "indirectDispatchArgs":
		return "IndirectDispatchArgs", true
	case "gpuSubgroupAdd", "gpuSubgroupBroadcast":
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			return c.resolveTypeNode(ce.TypeArguments.Nodes[0], scope.fn.typeSubst, 0), true
		}
		if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
			return c.inferExprHirType(ce.Arguments.Nodes[0], scope), true
		}
		return "f32", true
	case "gpuTextureLoad2D", "gpuTextureSample2D":
		return "Vec4f", true
	case "gpuUnpackHalf2x16":
		return "Vec2f", true
	case "gpuPackHalf2x16":
		return "u32", true
	}
	if isForbiddenBdaIntrinsic(cname) {
		return "u32", true
	}
	return "", false
}

func (c *hirCompiler) tryLowerGpuV3PropAccess(
	baseType, prop string,
	recv *schema.Expr,
	optional bool,
	sp schema.Span,
) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	if prop == "value" {
		if elem, ok := types.ParseGenericArg(baseType, "PushConstants"); ok {
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt(elem), Name: "value", OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if baseType == "IndirectDispatchArgs" {
		switch prop {
		case "groupCountX":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}, true
		case "groupCountY":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}, true
		case "groupCountZ":
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: 2, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	return nil, false
}

func (c *hirCompiler) inferGpuV3PropAccessType(baseT, pname string) (string, bool) {
	if pname == "value" {
		if elem, ok := types.ParseGenericArg(baseT, "PushConstants"); ok {
			return elem, true
		}
	}
	if baseT == "IndirectDispatchArgs" {
		if pname == "groupCountX" || pname == "groupCountY" || pname == "groupCountZ" {
			return "u32", true
		}
	}
	return "", false
}

// validateGpuKernelV3Body checks for raw 64-bit BDA pointer arithmetic / casts inside @gpu_kernel bodies.
func (c *hirCompiler) validateGpuKernelV3Body(hf *schema.Function) {
	if hf == nil || hf.GpuKernel == nil {
		return
	}
	var scanExpr func(e *schema.Expr)
	scanExpr = func(e *schema.Expr) {
		if e == nil {
			return
		}
		if e.Kind == "call" {
			name := e.Name
			if name == "" && e.Target != "" {
				name = e.Target
				if idx := strings.LastIndexByte(name, ':'); idx >= 0 {
					name = name[idx+1:]
				}
			}
			if isForbiddenBdaIntrinsic(name) {
				c.appendDiag(schema.Diagnostic{
					Code: "r11-gpu-forbid-bda", RuleID: "r01-gpu", Phase: "semantic", Severity: "error",
					Message: fmt.Sprintf("@gpu_kernel '%s' forbids raw 64-bit BDA pointer intrinsic '%s'", hf.Name, name),
					Span:    e.Span,
				})
			}
		}
		if e.Kind == "convert" || e.Kind == "cast" {
			if isForbiddenBdaTypeName(e.Type) {
				c.appendDiag(schema.Diagnostic{
					Code: "r11-gpu-forbid-bda", RuleID: "r01-gpu", Phase: "semantic", Severity: "error",
					Message: fmt.Sprintf("@gpu_kernel '%s' forbids casting to raw 64-bit BDA pointer type '%s'", hf.Name, e.Type),
					Span:    e.Span,
				})
			}
		}
		if e.Kind == "binary" && (e.Op == "+" || e.Op == "-") && e.Left != nil && e.Right != nil {
			if isForbiddenBdaTypeName(e.Left.Type) || isForbiddenBdaTypeName(e.Right.Type) {
				c.appendDiag(schema.Diagnostic{
					Code: "r11-gpu-forbid-bda", RuleID: "r01-gpu", Phase: "semantic", Severity: "error",
					Message: fmt.Sprintf("@gpu_kernel '%s' forbids pointer arithmetic on raw 64-bit BDA pointer", hf.Name),
					Span:    e.Span,
				})
			}
		}
		if e.Kind == "local" && isForbiddenBdaTypeName(e.Type) {
			c.appendDiag(schema.Diagnostic{
				Code: "r11-gpu-forbid-bda", RuleID: "r01-gpu", Phase: "semantic", Severity: "error",
				Message: fmt.Sprintf("@gpu_kernel '%s' forbids raw 64-bit BDA pointer variable '%s'", hf.Name, e.Name),
				Span:    e.Span,
			})
		}
		scanExpr(e.Left)
		scanExpr(e.Right)
		scanExpr(e.Cond)
		scanExpr(e.Then)
		scanExpr(e.Else)
		scanExpr(e.Receiver)
		for _, a := range e.Args {
			scanExpr(a)
		}
		for _, p := range e.Props {
			scanExpr(p.Value)
		}
	}
	var scanStmt func(st schema.Stmt)
	scanStmt = func(st schema.Stmt) {
		if st.Kind == "var" && isForbiddenBdaTypeName(st.Type) {
			c.appendDiag(schema.Diagnostic{
				Code: "r11-gpu-forbid-bda", RuleID: "r01-gpu", Phase: "semantic", Severity: "error",
				Message: fmt.Sprintf("@gpu_kernel '%s' forbids raw 64-bit BDA pointer local '%s'", hf.Name, st.Name),
				Span:    st.Span,
			})
		}
		scanExpr(st.Expr)
		if st.Init != nil {
			scanStmt(*st.Init)
		}
		scanExpr(st.Cond)
		scanExpr(st.Update)
		for _, s2 := range st.Then {
			scanStmt(s2)
		}
		for _, s2 := range st.Else {
			scanStmt(s2)
		}
		for _, s2 := range st.Body {
			scanStmt(s2)
		}
		for _, cs := range st.Cases {
			scanExpr(cs.Test)
			for _, s2 := range cs.Body {
				scanStmt(s2)
			}
		}
		for _, s2 := range st.CatchBody {
			scanStmt(s2)
		}
		for _, s2 := range st.Finally {
			scanStmt(s2)
		}
	}
	for _, st := range hf.Body {
		scanStmt(st)
	}
	_ = prelude.ScalarTypes
}
