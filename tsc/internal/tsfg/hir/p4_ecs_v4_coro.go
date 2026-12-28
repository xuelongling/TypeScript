// SPDX-License-Identifier: Apache-2.0
// Wave P4-4 Frontend Support:
//   - Deterministic parallel `Accumulate<C>` parameter & Query<[Accumulate<C>, ...]> extraction/lowering
//   - Built-in SIMD CoW `SpatialGrid2D` / `SpatialGrid3D` / `StaticBVH` (`Res<T>` / `ResMut<T>`) lowering
//   - Form B `@coroutine @component` structured concurrency `yield* race(...)` / `yield* all(...)`
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func isP4AccumulateOp(mname string) bool {
	switch mname {
	case "add", "sub", "mul", "min", "max", "and", "or", "xor":
		return true
	}
	return false
}

func isP4SpatialResourceType(baseType string) bool {
	switch baseType {
	case "SpatialGrid2D", "SpatialGrid3D", "StaticBVH":
		return true
	}
	return false
}

func isP4NumericOrVecType(rawTy string) bool {
	t := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rawTy), "ro:deep:"), "ro:")
	switch t {
	case "i8", "i16", "i32", "i64", "isize", "u8", "u16", "u32", "u64", "usize",
		"f16", "f32", "f64", "number", "Vec2f", "Vec3f", "Vec4f":
		return true
	}
	return false
}

func (c *hirCompiler) validateAccumulateComponentType(sf *ast.SourceFile, node *ast.Node, hf *schema.Function, ct string) (*schema.TypeDecl, string, string, string) {
	compTD, compKey, canonicalName, compID := c.resolveEcsComponentRef(ct)
	if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
		c.addError("r10-component-nonvalue", "r01-kernel", "types",
			fmt.Sprintf("@system %s Accumulate<%s> requires a @component or @value type", hf.Name, canonicalName), sf, node)
		return compTD, compKey, canonicalName, compID
	}
	return compTD, compKey, canonicalName, compID
}

// validateEcsV4AccumulatePostPass runs right after Pass 1c populates concrete class fields,
// rejecting `Accumulate<C>` components that have zero numeric or vector fields.
func (c *hirCompiler) validateEcsV4AccumulatePostPass() {
	for _, hf := range c.functions {
		if hf.EcsSystem == nil {
			continue
		}
		for _, acc := range hf.EcsSystem.Accesses {
			if acc.Access != "accumulate" {
				continue
			}
			key := acc.ComponentID
			if key == "" {
				key = acc.Component
			}
			compTD := c.typeByID[key]
			if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
				continue
			}
			hasNumeric := false
			for _, f := range compTD.Fields {
				if f.Static {
					continue
				}
				if isP4NumericOrVecType(f.Type) {
					hasNumeric = true
					break
				}
			}
			if !hasNumeric {
				c.addError("r10-ecs-accumulate-nonnumeric", "r01-kernel", "types",
					fmt.Sprintf("@system %s Accumulate<%s> requires at least one numeric or vector field", hf.Name, compTD.Name),
					nil, nil)
			}
		}
	}
}

// tryExtractQueryAccumulateElem handles `Accumulate<C>` inside `Query<[...]>`.
func (c *hirCompiler) tryExtractQueryAccumulateElem(sf *ast.SourceFile, p *ast.Node, elem string, seenAccess map[string]string, accessIdx *int, hf *schema.Function, sys *schema.EcsSystem) bool {
	ct, ok := types.ParseGenericArg(elem, "Accumulate")
	if !ok {
		return false
	}
	_, compKey, canonicalName, compID := c.validateAccumulateComponentType(sf, p, hf, ct)
	if prevMode, dup := seenAccess[compKey]; dup && (prevMode == "write" || prevMode == "lookup_write") {
		c.addError("r10-query-alias-conflict", "r01-kernel", "types",
			fmt.Sprintf("@system %s aliases component '%s' with conflicting %s/accumulate access", hf.Name, canonicalName, prevMode), sf, p)
	}
	if seenAccess[compKey] == "" {
		seenAccess[compKey] = "accumulate"
	}
	sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
		ParamIndex:  *accessIdx,
		Component:   canonicalName,
		ComponentID: compID,
		Access:      "accumulate",
	})
	c.recordEcsPairIfPresent(ct, sys)
	*accessIdx++
	return true
}

// tryExtractAccumulateParam handles standalone `acc: Accumulate<C>` parameters on `@system`.
func (c *hirCompiler) tryExtractAccumulateParam(sf *ast.SourceFile, p *ast.Node, pType string, accessIdx *int, hf *schema.Function, sys *schema.EcsSystem) bool {
	inner, ok := types.ParseGenericArg(pType, "Accumulate")
	if !ok {
		return false
	}
	_, _, canonicalName, compID := c.validateAccumulateComponentType(sf, p, hf, inner)
	sys.Accesses = append(sys.Accesses, schema.EcsQueryParam{
		ParamIndex:  *accessIdx,
		Component:   canonicalName,
		ComponentID: compID,
		Access:      "accumulate",
	})
	*accessIdx++
	return true
}

func (c *hirCompiler) tryLowerP4EcsCoroDirectCall(cname string, ce *ast.CallExpression, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	sf := scope.fn.file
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

	switch cname {
	case "race", "all":
		if len(argNodes) == 0 {
			c.addError("r03-coro-combinator-empty", "r03-coro-value", "lowering",
				fmt.Sprintf("%s(...) requires at least one @coroutine @component branch", cname), sf, ce.AsNode())
		}
		args := lowerArgs(nil)
		retT := "void"
		if cname == "race" && len(args) > 0 {
			if _, rT, _, ok := parseCoroutineArgs(args[0].Type); ok && rT != "" {
				retT = rT
			}
		}
		return &schema.Expr{
			Kind:   "call",
			Op:     "coro_" + cname,
			Name:   "coro_" + cname,
			Target: "builtin:coro_" + cname,
			Type:   "Coroutine<YieldWait," + retT + ",u32>",
			Args:   args,
			Span:   sp,
		}, true
	case "spatialSnapshot":
		return &schema.Expr{Kind: "call", Op: "spatial_snapshot", Name: "spatial_snapshot", Target: "extern:__tsfg_p4_spatial_snapshot", Type: "bool", Args: lowerArgs([]string{"u64"}), Span: sp}, true
	case "spatialRestore":
		return &schema.Expr{Kind: "call", Op: "spatial_restore", Name: "spatial_restore", Target: "extern:__tsfg_p4_spatial_restore", Type: "bool", Args: lowerArgs([]string{"u64"}), Span: sp}, true
	case "accReset":
		return &schema.Expr{Kind: "call", Op: "acc_reset", Name: "acc_reset", Target: "extern:__tsfg_p4_acc_reset", Type: "void", Args: lowerArgs(nil), Span: sp}, true
	case "accSetF32":
		return &schema.Expr{Kind: "call", Op: "acc_set_f32", Name: "acc_set_f32", Target: "extern:__tsfg_p4_acc_set_f32", Type: "void", Args: lowerArgs([]string{"u64", "u32", "f32"}), Span: sp}, true
	case "accGetF32":
		return &schema.Expr{Kind: "call", Op: "acc_get_f32", Name: "acc_get_f32", Target: "extern:__tsfg_p4_acc_get_f32", Type: "f32", Args: lowerArgs([]string{"u64", "u32"}), Span: sp}, true
	case "accSetI32":
		return &schema.Expr{Kind: "call", Op: "acc_set_i32", Name: "acc_set_i32", Target: "extern:__tsfg_p4_acc_set_i32", Type: "void", Args: lowerArgs([]string{"u64", "u32", "i32"}), Span: sp}, true
	case "accGetI32":
		return &schema.Expr{Kind: "call", Op: "acc_get_i32", Name: "acc_get_i32", Target: "extern:__tsfg_p4_acc_get_i32", Type: "i32", Args: lowerArgs([]string{"u64", "u32"}), Span: sp}, true
	case "accEmitF32":
		return &schema.Expr{Kind: "call", Op: "acc_emit_f32", Name: "acc_emit_f32", Target: "extern:__tsfg_p4_acc_emit_f32", Type: "void", Args: lowerArgs([]string{"u32", "u64", "u32", "u64", "u32", "u32", "f32"}), Span: sp}, true
	case "accEmitI32":
		return &schema.Expr{Kind: "call", Op: "acc_emit_i32", Name: "acc_emit_i32", Target: "extern:__tsfg_p4_acc_emit_i32", Type: "void", Args: lowerArgs([]string{"u32", "u64", "u32", "u64", "u32", "u32", "i32"}), Span: sp}, true
	case "accFlush":
		return &schema.Expr{Kind: "call", Op: "acc_flush", Name: "acc_flush", Target: "extern:__tsfg_p4_acc_flush", Type: "u32", Args: lowerArgs(nil), Span: sp}, true
	}
	return nil, false
}

func (c *hirCompiler) tryInferP4EcsCoroDirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	switch cname {
	case "all":
		return "Coroutine<YieldWait,void,u32>", true
	case "race":
		if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
			if _, rT, _, ok := parseCoroutineArgs(c.inferExprHirType(ce.Arguments.Nodes[0], scope)); ok && rT != "" {
				return "Coroutine<YieldWait," + rT + ",u32>", true
			}
		}
		return "Coroutine<YieldWait,void,u32>", true
	case "spatialSnapshot", "spatialRestore":
		return "bool", true
	case "accReset", "accSetF32", "accSetI32", "accEmitF32", "accEmitI32":
		return "void", true
	case "accGetF32":
		return "f32", true
	case "accGetI32":
		return "i32", true
	case "accFlush":
		return "u32", true
	}
	return "", false
}

func (c *hirCompiler) tryLowerP4EcsCoroMethodCall(baseType, mname string, recv *schema.Expr, ce *ast.CallExpression, isOpt bool, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if isOpt {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	lowerArgs := func(expected []string) []*schema.Expr {
		var args []*schema.Expr
		if ce.Arguments != nil {
			for i, an := range ce.Arguments.Nodes {
				exp := ""
				if i < len(expected) {
					exp = expected[i]
				}
				args = append(args, c.lowerExpr(an, exp, scope))
			}
		}
		return args
	}
	if _, ok := types.ParseGenericArg(baseType, "Accumulate"); ok && isP4AccumulateOp(mname) {
		return &schema.Expr{
			Kind:      "method_call",
			Op:        "accumulate_" + mname,
			Name:      mname,
			OwnerType: baseType,
			Type:      wrapOpt("void"),
			Receiver:  recv,
			Args:      lowerArgs(nil),
			Optional:  isOpt,
			Span:      sp,
		}, true
	}
	if baseType == "SpatialGrid2D" {
		switch mname {
		case "clear":
			return &schema.Expr{Kind: "call", Op: "g2_clear", Name: "g2_clear", Target: "extern:__tsfg_p4_g2_clear", Type: wrapOpt("void"), Args: lowerArgs([]string{"f32"}), Span: sp}, true
		case "insert":
			return &schema.Expr{Kind: "call", Op: "g2_insert", Name: "g2_insert", Target: "extern:__tsfg_p4_g2_insert", Type: wrapOpt("void"), Args: lowerArgs([]string{"u64", "f32", "f32"}), Span: sp}, true
		case "build":
			return &schema.Expr{Kind: "call", Op: "g2_build", Name: "g2_build", Target: "extern:__tsfg_p4_g2_build", Type: wrapOpt("u32"), Args: lowerArgs(nil), Span: sp}, true
		case "queryRadius":
			args := lowerArgs([]string{"f32", "f32", "f32"})
			if len(args) > 3 {
				args = args[:3]
			}
			return &schema.Expr{Kind: "call", Op: "g2_query_radius", Name: "g2_query_radius", Target: "extern:__tsfg_p4_g2_query_radius", Type: wrapOpt("ReadScratchSpan<u64>"), Args: args, Span: sp}, true
		}
	}
	if baseType == "SpatialGrid3D" {
		switch mname {
		case "clear":
			return &schema.Expr{Kind: "call", Op: "g3_clear", Name: "g3_clear", Target: "extern:__tsfg_p4_g3_clear", Type: wrapOpt("void"), Args: lowerArgs([]string{"f32"}), Span: sp}, true
		case "insert":
			return &schema.Expr{Kind: "call", Op: "g3_insert", Name: "g3_insert", Target: "extern:__tsfg_p4_g3_insert", Type: wrapOpt("void"), Args: lowerArgs([]string{"u64", "f32", "f32", "f32"}), Span: sp}, true
		case "build":
			return &schema.Expr{Kind: "call", Op: "g3_build", Name: "g3_build", Target: "extern:__tsfg_p4_g3_build", Type: wrapOpt("u32"), Args: lowerArgs(nil), Span: sp}, true
		case "queryRadius":
			args := lowerArgs([]string{"f32", "f32", "f32", "f32"})
			if len(args) > 4 {
				args = args[:4]
			}
			return &schema.Expr{Kind: "call", Op: "g3_query_radius", Name: "g3_query_radius", Target: "extern:__tsfg_p4_g3_query_radius", Type: wrapOpt("ReadScratchSpan<u64>"), Args: args, Span: sp}, true
		}
	}
	if baseType == "StaticBVH" {
		switch mname {
		case "clear":
			return &schema.Expr{Kind: "call", Op: "bvh_clear", Name: "bvh_clear", Target: "extern:__tsfg_p4_bvh_clear", Type: wrapOpt("void"), Args: lowerArgs(nil), Span: sp}, true
		case "insertAabb":
			return &schema.Expr{Kind: "call", Op: "bvh_insert_aabb", Name: "bvh_insert_aabb", Target: "extern:__tsfg_p4_bvh_insert_aabb", Type: wrapOpt("void"), Args: lowerArgs([]string{"u64", "f32", "f32", "f32", "f32", "f32", "f32"}), Span: sp}, true
		case "build":
			return &schema.Expr{Kind: "call", Op: "bvh_build", Name: "bvh_build", Target: "extern:__tsfg_p4_bvh_build", Type: wrapOpt("u32"), Args: lowerArgs(nil), Span: sp}, true
		case "raycast":
			args := lowerArgs([]string{"f32", "f32", "f32", "f32", "f32", "f32", "f32"})
			if len(args) > 7 {
				args = args[:7]
			}
			return &schema.Expr{Kind: "call", Op: "bvh_raycast", Name: "bvh_raycast", Target: "extern:__tsfg_p4_bvh_raycast", Type: wrapOpt("ReadScratchSpan<u64>"), Args: args, Span: sp}, true
		}
	}
	return nil, false
}

func (c *hirCompiler) tryLowerP4EcsCoroPropAccess(baseType, prop string, optional bool, sp schema.Span) (*schema.Expr, bool) {
	if !isP4SpatialResourceType(baseType) || prop != "count" {
		return nil, false
	}
	wrapOpt := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	tgt := "extern:__tsfg_p4_g2_count"
	op := "g2_count"
	if baseType == "SpatialGrid3D" {
		tgt = "extern:__tsfg_p4_g3_count"
		op = "g3_count"
	} else if baseType == "StaticBVH" {
		tgt = "extern:__tsfg_p4_bvh_count"
		op = "bvh_count"
	}
	return &schema.Expr{Kind: "call", Op: op, Name: op, Target: tgt, Type: wrapOpt("u32"), Span: sp}, true
}
