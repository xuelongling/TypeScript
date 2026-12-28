// SPDX-License-Identifier: Apache-2.0
// P4-2 ergonomics lowering: chained vector/fixed-point methods & swizzles, zero-closure `using` cleanup,
// zero-GC value-plane containers (SmallVec/FixedMap/FixedSet/BitSet), and compile-time validated arena.format.
package hir

import (
	"fmt"
	"strconv"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

const maxValueContainerCap = 65536

type usingEntry struct {
	guardName     string
	guardType     string
	disposeKind   string // "scratch_mark" | "profiler_zone" | "byte_writer" | "method"
	disposeOp     string
	disposeTarget string
	ownerType     string
	vtableSlot    int
	sp            schema.Span
}

type usingFrame struct {
	kind    string // "block" | "loop" | "switch" | "scratch" | "fn"
	label   string
	entries []usingEntry
}

func (c *hirCompiler) parsePositiveCapTypeArg(node *ast.Node, sf *ast.SourceFile, kindName string) (string, bool) {
	n := node
	for n != nil && n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
	}
	var val int64
	ok := false
	if n != nil && n.Kind == ast.KindLiteralType {
		lit := n.AsLiteralTypeNode().Literal
		if lit != nil && lit.Kind == ast.KindNumericLiteral && sf != nil {
			raw := schema.TrimmedNodeText(sf, lit)
			if bi, okI := compat.ParseExactIntLiteral(raw, false); okI && bi.IsInt64() {
				val = bi.Int64()
				ok = true
			}
		} else if lit != nil && lit.Kind == ast.KindPrefixUnaryExpression {
			pu := lit.AsPrefixUnaryExpression()
			neg := pu.Operator == ast.KindMinusToken
			if pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral && sf != nil {
				raw := schema.TrimmedNodeText(sf, pu.Operand)
				if bi, okI := compat.ParseExactIntLiteral(raw, neg); okI && bi.IsInt64() {
					val = bi.Int64()
					ok = true
				}
			}
		}
	}
	if !ok || val < 1 || val > maxValueContainerCap {
		c.addError("r01-d-integer-range", "r01-types", "types",
			fmt.Sprintf("%s capacity must be a compile-time positive integer literal in 1..%d", kindName, maxValueContainerCap), sf, node)
		if !ok || val < 1 {
			return "1", false
		}
		return strconv.Itoa(maxValueContainerCap), false
	}
	return strconv.FormatInt(val, 10), true
}

func isValidFixedContainerKey(keyType string) bool {
	if prelude.ScalarTypes[keyType] || prelude.IsFixedPointType(keyType) {
		return true
	}
	_, isHandle := types.ParseGenericArg(keyType, "Handle")
	return isHandle
}

func (c *hirCompiler) validateFixedContainerKey(kindName, keyType string, sf *ast.SourceFile, node *ast.Node) {
	if keyType == "" || keyType == "unknown" || !isValidFixedContainerKey(keyType) {
		c.addError("r01-d-scalar-type", "r01-types", "types",
			fmt.Sprintf("%s key type '%s' must be a fixed-width scalar, fx32, fx64, or Handle<T>", kindName, keyType), sf, node)
	}
}

func (c *hirCompiler) resolveValueContainerTypeNode(refName string, tr *ast.TypeReferenceNode, subst map[string]string, depth int) (string, bool) {
	if !prelude.IsValueContainerTypeName(refName) {
		return "", false
	}
	node := tr.AsNode()
	sf := ast.GetSourceFileOfNode(node)
	var ta []*ast.Node
	if tr.TypeArguments != nil {
		ta = tr.TypeArguments.Nodes
	}
	switch refName {
	case "SmallVec":
		if len(ta) != 2 {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"SmallVec<T, Cap> requires exactly 2 type arguments: element type T and integer capacity Cap (1..65536)", sf, node)
			return "SmallVec<unknown,1>", true
		}
		elem := c.resolveTypeNode(ta[0], subst, depth+1)
		capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "SmallVec")
		return "SmallVec<" + elem + "," + capStr + ">", true
	case "FixedMap":
		if len(ta) != 3 {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"FixedMap<K, V, Cap> requires exactly 3 type arguments: key K, value V, and integer capacity Cap (1..65536)", sf, node)
			return "FixedMap<i32,unknown,1>", true
		}
		k := c.resolveTypeNode(ta[0], subst, depth+1)
		v := c.resolveTypeNode(ta[1], subst, depth+1)
		c.validateFixedContainerKey("FixedMap", k, sf, ta[0])
		capStr, _ := c.parsePositiveCapTypeArg(ta[2], sf, "FixedMap")
		return "FixedMap<" + k + "," + v + "," + capStr + ">", true
	case "FixedSet":
		if len(ta) != 2 {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"FixedSet<K, Cap> requires exactly 2 type arguments: key K and integer capacity Cap (1..65536)", sf, node)
			return "FixedSet<i32,1>", true
		}
		k := c.resolveTypeNode(ta[0], subst, depth+1)
		c.validateFixedContainerKey("FixedSet", k, sf, ta[0])
		capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "FixedSet")
		return "FixedSet<" + k + "," + capStr + ">", true
	case "BitSet":
		if len(ta) != 1 {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"BitSet<N> requires exactly 1 type argument: positive integer bit count N (1..65536)", sf, node)
			return "BitSet<64>", true
		}
		nStr, _ := c.parsePositiveCapTypeArg(ta[0], sf, "BitSet")
		return "BitSet<" + nStr + ">", true
	}
	return "", false
}

func (c *hirCompiler) lowerContainerCtor(kindName string, typeArgNodes *ast.NodeList, expectedType string, sf *ast.SourceFile, node *ast.Node, fb *hirFnBuild, sp schema.Span) *schema.Expr {
	var ta []*ast.Node
	if typeArgNodes != nil {
		ta = typeArgNodes.Nodes
	}
	cleanExp := types.RemoveNullishUnion(expectedType)
	var op, fullType string
	var typeArgs []string
	switch kindName {
	case "SmallVec", "smallVec":
		op = "small_vec_new"
		var elem, capStr string
		if len(ta) == 2 {
			elem = c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ = c.parsePositiveCapTypeArg(ta[1], sf, "SmallVec")
		} else if e, cp, ok := types.ParseTwoGenericArgs(cleanExp, "SmallVec"); ok {
			elem, capStr = e, cp
		} else {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"SmallVec<T, Cap> constructor requires explicit type arguments <T, Cap>", sf, node)
			elem, capStr = "unknown", "1"
		}
		fullType = "SmallVec<" + elem + "," + capStr + ">"
		typeArgs = []string{elem, capStr}
	case "FixedMap", "fixedMap":
		op = "fixed_map_new"
		var k, v, capStr string
		var kNode *ast.Node = node
		if len(ta) == 3 {
			k = c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			v = c.resolveTypeNode(ta[1], fb.typeSubst, 0)
			capStr, _ = c.parsePositiveCapTypeArg(ta[2], sf, "FixedMap")
			kNode = ta[0]
		} else if ek, ev, cp, ok := types.ParseThreeGenericArgs(cleanExp, "FixedMap"); ok {
			k, v, capStr = ek, ev, cp
		} else {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"FixedMap<K, V, Cap> constructor requires explicit type arguments <K, V, Cap>", sf, node)
			k, v, capStr = "i32", "unknown", "1"
		}
		c.validateFixedContainerKey("FixedMap", k, sf, kNode)
		fullType = "FixedMap<" + k + "," + v + "," + capStr + ">"
		typeArgs = []string{k, v, capStr}
	case "FixedSet", "fixedSet":
		op = "fixed_set_new"
		var k, capStr string
		var kNode *ast.Node = node
		if len(ta) == 2 {
			k = c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ = c.parsePositiveCapTypeArg(ta[1], sf, "FixedSet")
			kNode = ta[0]
		} else if ek, cp, ok := types.ParseTwoGenericArgs(cleanExp, "FixedSet"); ok {
			k, capStr = ek, cp
		} else {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"FixedSet<K, Cap> constructor requires explicit type arguments <K, Cap>", sf, node)
			k, capStr = "i32", "1"
		}
		c.validateFixedContainerKey("FixedSet", k, sf, kNode)
		fullType = "FixedSet<" + k + "," + capStr + ">"
		typeArgs = []string{k, capStr}
	case "BitSet", "bitSet":
		op = "bit_set_new"
		var nStr string
		if len(ta) == 1 {
			nStr, _ = c.parsePositiveCapTypeArg(ta[0], sf, "BitSet")
		} else if en, ok := types.ParseGenericArg(cleanExp, "BitSet"); ok {
			nStr = en
		} else {
			c.addError("r01-unsupported-type", "r01-types", "types",
				"BitSet<N> constructor requires explicit type argument <N>", sf, node)
			nStr = "64"
		}
		fullType = "BitSet<" + nStr + ">"
		typeArgs = []string{nStr}
	default:
		return nil
	}
	return &schema.Expr{
		Kind:     "call",
		Op:       op,
		Name:     op,
		Target:   "builtin:" + op,
		Type:     fullType,
		TypeArgs: typeArgs,
		Span:     sp,
	}
}

func (c *hirCompiler) tryLowerP4DirectCall(cname string, ce *ast.CallExpression, expectedType string, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file
	switch cname {
	case "smallVec", "fixedMap", "fixedSet", "bitSet":
		if ce.Arguments != nil && len(ce.Arguments.Nodes) != 0 {
			c.addError("r01-unsupported-expr", "r01-expressions", "types",
				fmt.Sprintf("%s() takes zero runtime arguments", cname), sf, ce.AsNode())
		}
		return c.lowerContainerCtor(cname, ce.TypeArguments, expectedType, sf, ce.AsNode(), fb, sp), true
	case "profilerZone":
		var args []*schema.Expr
		if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
			lbl := c.lowerExpr(ce.Arguments.Nodes[0], "string", scope)
			c.checkScalarCompat("string", lbl.Type, sf, ce.Arguments.Nodes[0])
			args = []*schema.Expr{lbl}
		} else {
			c.addError("r01-unsupported-expr", "r01-expressions", "types",
				"profilerZone(label) requires exactly 1 string argument", sf, ce.AsNode())
		}
		return &schema.Expr{
			Kind:   "call",
			Op:     "profile_zone_begin",
			Name:   "profile_zone_begin",
			Target: "builtin:profile_zone_begin",
			Type:   "ProfilerZoneGuard",
			Args:   args,
			Span:   sp,
		}, true
	case "fx64Mul", "fx64Div", "fx64Sqrt":
		exp := []string{"fx64", "fx64"}
		if cname == "fx64Sqrt" {
			exp = []string{"fx64"}
		}
		var args []*schema.Expr
		if ce.Arguments != nil {
			for i, an := range ce.Arguments.Nodes {
				e := ""
				if i < len(exp) {
					e = exp[i]
				}
				ae := c.lowerExpr(an, e, scope)
				if e != "" {
					c.checkScalarCompat(e, ae.Type, sf, an)
				}
				args = append(args, ae)
			}
		}
		return &schema.Expr{
			Kind:   "math_op",
			Op:     cname,
			Name:   cname,
			Target: "builtin:" + cname,
			Type:   "fx64",
			Args:   args,
			Span:   sp,
		}, true
	}
	return nil, false
}

func (c *hirCompiler) tryLowerP4NewExpr(cname string, ne *ast.NewExpression, expectedType string, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	if !prelude.IsValueContainerTypeName(cname) {
		return nil, false
	}
	fb := scope.fn
	sf := fb.file
	if ne.Arguments != nil && len(ne.Arguments.Nodes) != 0 {
		c.addError("r01-unsupported-expr", "r01-expressions", "types",
			fmt.Sprintf("new %s() takes zero runtime arguments", cname), sf, ne.AsNode())
	}
	return c.lowerContainerCtor(cname, ne.TypeArguments, expectedType, sf, ne.AsNode(), fb, sp), true
}

func isPureRecvExpr(e *schema.Expr) bool {
	if e == nil {
		return true
	}
	switch e.Kind {
	case "local", "this", "global", "env_var", "int_lit", "float_lit", "bool_lit":
		return true
	}
	return false
}

func bindTempIfImpure(fb *hirFnBuild, recv *schema.Expr, recvType string, sp schema.Span) (*schema.Expr, *schema.Expr) {
	if isPureRecvExpr(recv) {
		return nil, recv
	}
	tmp := fb.allocTemp("recv", recvType, sp)
	ref := &schema.Expr{Kind: "local", Type: recvType, Name: tmp, Span: sp}
	assign := &schema.Expr{Kind: "assign", Type: recvType, Op: "=", Left: ref, Right: recv, Span: sp}
	return assign, ref
}

func wrapWithAssign(assign, body *schema.Expr, sp schema.Span) *schema.Expr {
	if assign == nil {
		return body
	}
	return &schema.Expr{Kind: "seq", Type: body.Type, Args: []*schema.Expr{assign, body}, Span: sp}
}

func countFormatPlaceholders(fmtStr string) (int, string, bool) {
	count := 0
	for i := 0; i < len(fmtStr); i++ {
		ch := fmtStr[i]
		if ch == '{' {
			if i+1 < len(fmtStr) && fmtStr[i+1] == '{' {
				i++
				continue
			}
			if i+1 < len(fmtStr) && fmtStr[i+1] == '}' {
				count++
				i++
				continue
			}
			return 0, fmt.Sprintf("invalid format placeholder near byte %d in arena.format (expected '{}' or escaped '{{')", i), false
		}
		if ch == '}' {
			if i+1 < len(fmtStr) && fmtStr[i+1] == '}' {
				i++
				continue
			}
			return 0, fmt.Sprintf("unmatched '}' near byte %d in arena.format (escape literal '}' as '}}')", i), false
		}
	}
	return count, "", true
}

func isValidFormatArgType(t string) bool {
	return prelude.ScalarTypes[t] || prelude.IsFixedPointType(t) || t == "StringView" || t == "string"
}

func (c *hirCompiler) tryLowerP4MethodCall(baseType, mname string, recv *schema.Expr, ce *ast.CallExpression, isOpt bool, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file
	var argNodes []*ast.Node
	if ce.Arguments != nil {
		argNodes = ce.Arguments.Nodes
	}
	wrapOpt := func(t string) string {
		if isOpt {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	lowerTypedArgs := func(expected []string) []*schema.Expr {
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

	// 1. ScratchArena.scopeMark & ScratchArena.format
	if baseType == "ScratchArena" {
		switch mname {
		case "scopeMark":
			return &schema.Expr{
				Kind:     "scratch_op",
				Op:       "scope_mark",
				Type:     wrapOpt("ScratchMarkGuard"),
				Receiver: recv,
				Optional: isOpt,
				Span:     sp,
			}, true
		case "format":
			if len(argNodes) < 1 {
				c.addError("r01-unsupported-expr", "r01-format", "types",
					"arena.format requires a string literal format argument", sf, ce.AsNode())
				return &schema.Expr{Kind: "undef", Type: "StringView", Span: sp}, true
			}
			fmtNode := argNodes[0]
			for fmtNode != nil && fmtNode.Kind == ast.KindParenthesizedExpression {
				fmtNode = fmtNode.AsParenthesizedExpression().Expression
			}
			if fmtNode == nil || (fmtNode.Kind != ast.KindStringLiteral && fmtNode.Kind != ast.KindNoSubstitutionTemplateLiteral) {
				c.addError("r01-format-nonliteral", "r01-format", "types",
					"arena.format format string must be a compile-time string literal", sf, argNodes[0])
				return &schema.Expr{Kind: "undef", Type: "StringView", Span: sp}, true
			}
			fmtStr := fmtNode.Text()
			phCount, errMsg, okFmt := countFormatPlaceholders(fmtStr)
			if !okFmt {
				c.addError("r01-format-placeholder", "r01-format", "types", errMsg, sf, argNodes[0])
			} else if phCount != len(argNodes)-1 {
				c.addError("r01-format-placeholder", "r01-format", "types",
					fmt.Sprintf("arena.format expects %d argument(s) for '{}' placeholders, got %d", phCount, len(argNodes)-1), sf, ce.AsNode())
			}
			fmtExpr := makeStrLitExpr(fmtStr, schema.NodeSpan(sf, argNodes[0]))
			args := make([]*schema.Expr, 1, len(argNodes))
			args[0] = fmtExpr
			for _, an := range argNodes[1:] {
				ae := c.lowerExpr(an, "", scope)
				if !isValidFormatArgType(ae.Type) {
					c.addError("r01-format-arg-type", "r01-format", "types",
						fmt.Sprintf("arena.format argument type '%s' is not supported; expected scalar, fx32, fx64, bool, StringView, or string", ae.Type), sf, an)
				}
				args = append(args, ae)
			}
			return &schema.Expr{
				Kind:      "scratch_op",
				Op:        "format",
				Type:      wrapOpt("StringView"),
				OwnerType: "StringView",
				Receiver:  recv,
				Args:      args,
				Optional:  isOpt,
				Span:      sp,
			}, true
		}
		return nil, false
	}

	// 2. Built-in guard .dispose()
	if mname == "dispose" {
		switch baseType {
		case "ScratchMarkGuard":
			return &schema.Expr{Kind: "scratch_op", Op: "scope_restore", Type: wrapOpt("void"), Receiver: recv, Optional: isOpt, Span: sp}, true
		case "ProfilerZoneGuard":
			return &schema.Expr{Kind: "call", Op: "profile_zone_end", Name: "profile_zone_end", Target: "builtin:profile_zone_end", Type: wrapOpt("void"), Args: []*schema.Expr{recv}, Optional: isOpt, Span: sp}, true
		case "ByteWriter":
			return &schema.Expr{Kind: "byte_op", Op: "reset", OwnerType: "ByteWriter", Type: wrapOpt("void"), Receiver: recv, Optional: isOpt, Span: sp}, true
		}
	}

	// 3. Chained Vec2f / Vec3f / Vec4f methods -> 1:1 `vec_op`
	if isPolyVecKind(baseType) {
		var op, retT string
		var exp []string
		switch mname {
		case "add":
			op, exp, retT = "vecAdd", []string{baseType}, baseType
		case "sub":
			op, exp, retT = "vecSub", []string{baseType}, baseType
		case "mul":
			op, exp, retT = "vecMul", []string{baseType}, baseType
		case "div":
			op, exp, retT = "vecDiv", []string{baseType}, baseType
		case "min":
			op, exp, retT = "vecMin", []string{baseType}, baseType
		case "max":
			op, exp, retT = "vecMax", []string{baseType}, baseType
		case "scale":
			op, exp, retT = "vecScale", []string{"f32"}, baseType
		case "dot":
			op, exp, retT = "vecDot", []string{baseType}, "f32"
		case "cross":
			if baseType != "Vec3f" {
				return nil, false
			}
			op, exp, retT = "vecCross", []string{"Vec3f"}, "Vec3f"
		case "len":
			op, retT = "vecLength", "f32"
		case "lenSq":
			op, retT = "vecLengthSq", "f32"
		case "norm":
			op, retT = "vecNormalize", baseType
		case "lerp":
			op, exp, retT = "vecLerp", []string{baseType, "f32"}, baseType
		case "clamp":
			op, exp, retT = "vecClamp", []string{baseType, baseType}, baseType
		default:
			return nil, false
		}
		args := append([]*schema.Expr{recv}, lowerTypedArgs(exp)...)
		return &schema.Expr{
			Kind:      "vec_op",
			Op:        op,
			Type:      wrapOpt(retT),
			OwnerType: baseType,
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true
	}

	// 4. Chained Quatf methods -> 1:1 `vec_op`
	if baseType == "Quatf" {
		var op, retT string
		var exp []string
		switch mname {
		case "mul":
			op, exp, retT = "quatMul", []string{"Quatf"}, "Quatf"
		case "rot":
			op, exp, retT = "quatRotateVec3", []string{"Vec3f"}, "Vec3f"
		case "norm":
			op, retT = "quatNormalize", "Quatf"
		case "lerp":
			op, exp, retT = "quatLerp", []string{"Quatf", "f32"}, "Quatf"
		case "slerp":
			op, exp, retT = "quatSlerp", []string{"Quatf", "f32"}, "Quatf"
		default:
			return nil, false
		}
		args := append([]*schema.Expr{recv}, lowerTypedArgs(exp)...)
		return &schema.Expr{
			Kind:      "vec_op",
			Op:        op,
			Type:      wrapOpt(retT),
			OwnerType: "Quatf",
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true
	}

	// 5. Chained Mat4f methods -> 1:1 `vec_op`
	if baseType == "Mat4f" {
		var op, retT string
		var exp []string
		switch mname {
		case "mul":
			op, exp, retT = "mat4Mul", []string{"Mat4f"}, "Mat4f"
		case "transformVec4":
			op, exp, retT = "mat4TransformVec4", []string{"Vec4f"}, "Vec4f"
		case "transformPoint3":
			op, exp, retT = "mat4TransformPoint3", []string{"Vec3f"}, "Vec3f"
		case "transpose":
			op, retT = "mat4Transpose", "Mat4f"
		default:
			return nil, false
		}
		args := append([]*schema.Expr{recv}, lowerTypedArgs(exp)...)
		return &schema.Expr{
			Kind:      "vec_op",
			Op:        op,
			Type:      wrapOpt(retT),
			OwnerType: "Mat4f",
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true
	}

	// 6. Chained fx32 / fx64 methods -> existing binary +/- and fx* math_op intrinsics
	if prelude.IsFixedPointType(baseType) {
		mulOp, divOp, sqrtOp := "fxMul", "fxDiv", "fxSqrt"
		if baseType == "fx64" {
			mulOp, divOp, sqrtOp = "fx64Mul", "fx64Div", "fx64Sqrt"
		}
		mkFxMath := func(op string, args ...*schema.Expr) *schema.Expr {
			return &schema.Expr{Kind: "math_op", Op: op, Name: op, Target: "builtin:" + op, Type: baseType, Args: args, Span: sp}
		}
		switch mname {
		case "add":
			args := lowerTypedArgs([]string{baseType})
			if len(args) == 1 {
				return &schema.Expr{Kind: "binary", Op: "+", Type: wrapOpt(baseType), Left: recv, Right: args[0], Span: sp}, true
			}
		case "sub":
			args := lowerTypedArgs([]string{baseType})
			if len(args) == 1 {
				return &schema.Expr{Kind: "binary", Op: "-", Type: wrapOpt(baseType), Left: recv, Right: args[0], Span: sp}, true
			}
		case "mul", "scale", "dot":
			args := lowerTypedArgs([]string{baseType})
			if len(args) == 1 {
				return mkFxMath(mulOp, recv, args[0]), true
			}
		case "div":
			args := lowerTypedArgs([]string{baseType})
			if len(args) == 1 {
				return mkFxMath(divOp, recv, args[0]), true
			}
		case "lenSq":
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			return wrapWithAssign(assign, mkFxMath(mulOp, ref, ref), sp), true
		case "len":
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			return wrapWithAssign(assign, mkFxMath(sqrtOp, mkFxMath(mulOp, ref, ref)), sp), true
		}
		return nil, false
	}

	// 7. Chained Vec2fx / Vec3fx methods -> existing binary +/-, fxMul/fxDiv/fxSqrt, and vec2fx/vec3fx
	if prelude.IsVecFxType(baseType) {
		n := 2
		ctor := "vec2fx"
		if baseType == "Vec3fx" {
			n = 3
			ctor = "vec3fx"
		}
		fNames := []string{"x", "y", "z"}
		getF := func(e *schema.Expr, idx int) *schema.Expr {
			return &schema.Expr{Kind: "prop_get", Type: "fx32", Name: fNames[idx], OwnerType: baseType, FieldIndex: idx, Receiver: e, Span: sp}
		}
		mkFx := func(op string, a, b *schema.Expr) *schema.Expr {
			args := []*schema.Expr{a}
			if b != nil {
				args = append(args, b)
			}
			return &schema.Expr{Kind: "math_op", Op: op, Name: op, Target: "builtin:" + op, Type: "fx32", Args: args, Span: sp}
		}
		mkVec := func(elems []*schema.Expr) *schema.Expr {
			return &schema.Expr{Kind: "vec_op", Op: ctor, Type: wrapOpt(baseType), OwnerType: baseType, Args: elems, Span: sp}
		}
		switch mname {
		case "add", "sub", "mul", "div":
			args := lowerTypedArgs([]string{baseType})
			if len(args) != 1 {
				return nil, false
			}
			aAssign, aRef := bindTempIfImpure(fb, recv, baseType, sp)
			bAssign, bRef := bindTempIfImpure(fb, args[0], baseType, sp)
			elems := make([]*schema.Expr, n)
			for i := 0; i < n; i++ {
				fa, fbE := getF(aRef, i), getF(bRef, i)
				switch mname {
				case "add":
					elems[i] = &schema.Expr{Kind: "binary", Op: "+", Type: "fx32", Left: fa, Right: fbE, Span: sp}
				case "sub":
					elems[i] = &schema.Expr{Kind: "binary", Op: "-", Type: "fx32", Left: fa, Right: fbE, Span: sp}
				case "mul":
					elems[i] = mkFx("fxMul", fa, fbE)
				case "div":
					elems[i] = mkFx("fxDiv", fa, fbE)
				}
			}
			res := mkVec(elems)
			var pre []*schema.Expr
			if aAssign != nil {
				pre = append(pre, aAssign)
			}
			if bAssign != nil {
				pre = append(pre, bAssign)
			}
			if len(pre) == 0 {
				return res, true
			}
			return &schema.Expr{Kind: "seq", Type: res.Type, Args: append(pre, res), Span: sp}, true
		case "scale":
			args := lowerTypedArgs([]string{"fx32"})
			if len(args) != 1 {
				return nil, false
			}
			aAssign, aRef := bindTempIfImpure(fb, recv, baseType, sp)
			sAssign, sRef := bindTempIfImpure(fb, args[0], "fx32", sp)
			elems := make([]*schema.Expr, n)
			for i := 0; i < n; i++ {
				elems[i] = mkFx("fxMul", getF(aRef, i), sRef)
			}
			res := mkVec(elems)
			var pre []*schema.Expr
			if aAssign != nil {
				pre = append(pre, aAssign)
			}
			if sAssign != nil {
				pre = append(pre, sAssign)
			}
			if len(pre) == 0 {
				return res, true
			}
			return &schema.Expr{Kind: "seq", Type: res.Type, Args: append(pre, res), Span: sp}, true
		case "dot", "lenSq", "len":
			var aAssign, bAssign *schema.Expr
			aRef := recv
			var bRef *schema.Expr
			if mname == "dot" {
				args := lowerTypedArgs([]string{baseType})
				if len(args) != 1 {
					return nil, false
				}
				aAssign, aRef = bindTempIfImpure(fb, recv, baseType, sp)
				bAssign, bRef = bindTempIfImpure(fb, args[0], baseType, sp)
			} else {
				aAssign, aRef = bindTempIfImpure(fb, recv, baseType, sp)
				bRef = aRef
			}
			sum := mkFx("fxMul", getF(aRef, 0), getF(bRef, 0))
			for i := 1; i < n; i++ {
				term := mkFx("fxMul", getF(aRef, i), getF(bRef, i))
				sum = &schema.Expr{Kind: "binary", Op: "+", Type: "fx32", Left: sum, Right: term, Span: sp}
			}
			if mname == "len" {
				sum = mkFx("fxSqrt", sum, nil)
			}
			var pre []*schema.Expr
			if aAssign != nil {
				pre = append(pre, aAssign)
			}
			if bAssign != nil {
				pre = append(pre, bAssign)
			}
			if len(pre) == 0 {
				return sum, true
			}
			return &schema.Expr{Kind: "seq", Type: "fx32", Args: append(pre, sum), Span: sp}, true
		}
		return nil, false
	}

	// 8. Value-plane container methods: SmallVec, FixedMap, FixedSet, BitSet
	if elem, _, ok := types.ParseTwoGenericArgs(baseType, "SmallVec"); ok {
		var op, retT string
		var exp []string
		switch mname {
		case "push":
			op, exp, retT = "push", []string{elem}, "void"
		case "pop":
			op, retT = "pop", elem
		case "get":
			op, exp, retT = "get", []string{"u32"}, elem
		case "set":
			op, exp, retT = "set", []string{"u32", elem}, "void"
		case "clear":
			op, retT = "clear", "void"
		case "readSpan":
			op, retT = "readSpan", "ReadSpan<" + elem + ">"
		default:
			return nil, false
		}
		return &schema.Expr{Kind: "method_call", Op: op, Name: mname, OwnerType: baseType, Type: wrapOpt(retT), Receiver: recv, Args: lowerTypedArgs(exp), Optional: isOpt, Span: sp}, true
	}
	if k, v, _, ok := types.ParseThreeGenericArgs(baseType, "FixedMap"); ok {
		var op, retT string
		var exp []string
		switch mname {
		case "set":
			op, exp, retT = "set", []string{k, v}, "void"
		case "get":
			op, exp, retT = "get", []string{k}, types.AddUndefinedUnion(v)
		case "has":
			op, exp, retT = "has", []string{k}, "bool"
		case "delete":
			op, exp, retT = "delete", []string{k}, "bool"
		case "clear":
			op, retT = "clear", "void"
		case "keyAt":
			op, exp, retT = "key_at", []string{"u32"}, types.AddUndefinedUnion(k)
		case "valueAt":
			op, exp, retT = "value_at", []string{"u32"}, types.AddUndefinedUnion(v)
		case "slotCount":
			op, retT = "slot_count", "u32"
		default:
			return nil, false
		}
		return &schema.Expr{Kind: "method_call", Op: op, Name: mname, OwnerType: baseType, Type: wrapOpt(retT), Receiver: recv, Args: lowerTypedArgs(exp), Optional: isOpt, Span: sp}, true
	}
	if k, _, ok := types.ParseTwoGenericArgs(baseType, "FixedSet"); ok {
		var op, retT string
		var exp []string
		switch mname {
		case "add":
			op, exp, retT = "add", []string{k}, "bool"
		case "has":
			op, exp, retT = "has", []string{k}, "bool"
		case "delete":
			op, exp, retT = "delete", []string{k}, "bool"
		case "clear":
			op, retT = "clear", "void"
		case "keyAt":
			op, exp, retT = "key_at", []string{"u32"}, types.AddUndefinedUnion(k)
		case "slotCount":
			op, retT = "slot_count", "u32"
		default:
			return nil, false
		}
		return &schema.Expr{Kind: "method_call", Op: op, Name: mname, OwnerType: baseType, Type: wrapOpt(retT), Receiver: recv, Args: lowerTypedArgs(exp), Optional: isOpt, Span: sp}, true
	}
	if _, ok := types.ParseGenericArg(baseType, "BitSet"); ok {
		var op, retT string
		var exp []string
		switch mname {
		case "set":
			op, exp, retT = "set", []string{"u32"}, "void"
		case "clear":
			op, exp, retT = "clear", []string{"u32"}, "void"
		case "has":
			op, exp, retT = "has", []string{"u32"}, "bool"
		case "toggle":
			op, exp, retT = "toggle", []string{"u32"}, "void"
		case "count":
			op, retT = "count", "u32"
		case "nextSetBit":
			op, exp, retT = "next_set_bit", []string{"u32"}, "i32"
		case "unionWith":
			op, exp, retT = "union_with", []string{baseType}, "void"
		case "intersectWith":
			op, exp, retT = "intersect_with", []string{baseType}, "void"
		case "differenceWith":
			op, exp, retT = "difference_with", []string{baseType}, "void"
		case "reset":
			op, retT = "reset", "void"
		default:
			return nil, false
		}
		return &schema.Expr{Kind: "method_call", Op: op, Name: mname, OwnerType: baseType, Type: wrapOpt(retT), Receiver: recv, Args: lowerTypedArgs(exp), Optional: isOpt, Span: sp}, true
	}

	return nil, false
}

func (c *hirCompiler) tryLowerP4PropAccess(baseType, prop string, recv *schema.Expr, optional bool, sp schema.Span, fb *hirFnBuild) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	mkField := func(r *schema.Expr, name string, idx int) *schema.Expr {
		return &schema.Expr{Kind: "prop_get", Type: "f32", Name: name, OwnerType: baseType, FieldIndex: idx, Receiver: r, Span: sp}
	}
	switch baseType {
	case "Vec2f":
		if prop == "xy" {
			return recv, true
		}
	case "Vec3f":
		if prop == "xyz" {
			return recv, true
		}
		if prop == "xy" {
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			res := &schema.Expr{
				Kind:      "vec_op",
				Op:        "vec2f",
				Type:      wrapOpt("Vec2f"),
				OwnerType: "Vec2f",
				Args:      []*schema.Expr{mkField(ref, "x", 0), mkField(ref, "y", 1)},
				Optional:  optional,
				Span:      sp,
			}
			return wrapWithAssign(assign, res, sp), true
		}
	case "Vec4f":
		switch prop {
		case "xy":
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			res := &schema.Expr{
				Kind:      "vec_op",
				Op:        "vec2f",
				Type:      wrapOpt("Vec2f"),
				OwnerType: "Vec2f",
				Args:      []*schema.Expr{mkField(ref, "x", 0), mkField(ref, "y", 1)},
				Optional:  optional,
				Span:      sp,
			}
			return wrapWithAssign(assign, res, sp), true
		case "zw":
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			res := &schema.Expr{
				Kind:      "vec_op",
				Op:        "vec2f",
				Type:      wrapOpt("Vec2f"),
				OwnerType: "Vec2f",
				Args:      []*schema.Expr{mkField(ref, "z", 2), mkField(ref, "w", 3)},
				Optional:  optional,
				Span:      sp,
			}
			return wrapWithAssign(assign, res, sp), true
		case "xyz":
			assign, ref := bindTempIfImpure(fb, recv, baseType, sp)
			res := &schema.Expr{
				Kind:      "vec_op",
				Op:        "vec3f",
				Type:      wrapOpt("Vec3f"),
				OwnerType: "Vec3f",
				Args:      []*schema.Expr{mkField(ref, "x", 0), mkField(ref, "y", 1), mkField(ref, "z", 2)},
				Optional:  optional,
				Span:      sp,
			}
			return wrapWithAssign(assign, res, sp), true
		}
	}
	if _, _, ok := types.ParseTwoGenericArgs(baseType, "SmallVec"); ok {
		if prop == "length" || prop == "capacity" {
			return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: prop, OwnerType: baseType, FieldIndex: -1, Receiver: recv, Optional: optional, Span: sp}, true
		}
	}
	if _, _, _, ok := types.ParseThreeGenericArgs(baseType, "FixedMap"); ok && prop == "size" {
		return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: "size", OwnerType: baseType, FieldIndex: -1, Receiver: recv, Optional: optional, Span: sp}, true
	}
	if _, _, ok := types.ParseTwoGenericArgs(baseType, "FixedSet"); ok && prop == "size" {
		return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: "size", OwnerType: baseType, FieldIndex: -1, Receiver: recv, Optional: optional, Span: sp}, true
	}
	if _, ok := types.ParseGenericArg(baseType, "BitSet"); ok && prop == "capacity" {
		return &schema.Expr{Kind: "prop_get", Type: wrapOpt("u32"), Name: "capacity", OwnerType: baseType, FieldIndex: -1, Receiver: recv, Optional: optional, Span: sp}, true
	}
	return nil, false
}

func (c *hirCompiler) inferP4DirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	fb := scope.fn
	sf := fb.file
	var ta []*ast.Node
	if ce.TypeArguments != nil {
		ta = ce.TypeArguments.Nodes
	}
	switch cname {
	case "profilerZone":
		return "ProfilerZoneGuard", true
	case "fx64Mul", "fx64Div", "fx64Sqrt":
		return "fx64", true
	case "smallVec":
		if len(ta) == 2 {
			elem := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "SmallVec")
			return "SmallVec<" + elem + "," + capStr + ">", true
		}
	case "fixedMap":
		if len(ta) == 3 {
			k := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			v := c.resolveTypeNode(ta[1], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[2], sf, "FixedMap")
			return "FixedMap<" + k + "," + v + "," + capStr + ">", true
		}
	case "fixedSet":
		if len(ta) == 2 {
			k := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "FixedSet")
			return "FixedSet<" + k + "," + capStr + ">", true
		}
	case "bitSet":
		if len(ta) == 1 {
			nStr, _ := c.parsePositiveCapTypeArg(ta[0], sf, "BitSet")
			return "BitSet<" + nStr + ">", true
		}
	}
	return "", false
}

func (c *hirCompiler) inferP4NewExprType(cname string, ne *ast.NewExpression, fb *hirFnBuild) (string, bool) {
	sf := fb.file
	var ta []*ast.Node
	if ne.TypeArguments != nil {
		ta = ne.TypeArguments.Nodes
	}
	switch cname {
	case "SmallVec":
		if len(ta) == 2 {
			elem := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "SmallVec")
			return "SmallVec<" + elem + "," + capStr + ">", true
		}
	case "FixedMap":
		if len(ta) == 3 {
			k := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			v := c.resolveTypeNode(ta[1], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[2], sf, "FixedMap")
			return "FixedMap<" + k + "," + v + "," + capStr + ">", true
		}
	case "FixedSet":
		if len(ta) == 2 {
			k := c.resolveTypeNode(ta[0], fb.typeSubst, 0)
			capStr, _ := c.parsePositiveCapTypeArg(ta[1], sf, "FixedSet")
			return "FixedSet<" + k + "," + capStr + ">", true
		}
	case "BitSet":
		if len(ta) == 1 {
			nStr, _ := c.parsePositiveCapTypeArg(ta[0], sf, "BitSet")
			return "BitSet<" + nStr + ">", true
		}
	}
	return "", false
}

func (c *hirCompiler) inferP4MethodCallType(baseType, mname string) (string, bool) {
	if _, retT, ok := compat.ResolveVecOrBinaryBuiltinMethod(baseType, mname); ok && retT != "" {
		return retT, true
	}
	return "", false
}

// --- Zero-closure `using` deterministic LIFO cleanup ---

func (c *hirCompiler) resolveUsingDisposeEntry(guardName, guardType string, sf *ast.SourceFile, node *ast.Node, sp schema.Span) (usingEntry, bool) {
	clean := types.RemoveNullishUnion(guardType)
	switch clean {
	case "ScratchMarkGuard":
		return usingEntry{guardName: guardName, guardType: clean, disposeKind: "scratch_mark", disposeOp: "scope_restore", sp: sp}, true
	case "ProfilerZoneGuard":
		return usingEntry{guardName: guardName, guardType: clean, disposeKind: "profiler_zone", disposeOp: "profile_zone_end", sp: sp}, true
	case "ByteWriter":
		return usingEntry{guardName: guardName, guardType: clean, disposeKind: "byte_writer", disposeOp: "reset", ownerType: "ByteWriter", sp: sp}, true
	}
	if td := c.typeByID[clean]; td != nil {
		c.ensureTypePopulated(td)
		for _, mName := range []string{"__symbol_dispose", "dispose"} {
			if m := c.findMethod(td, mName, "method"); m != nil {
				return usingEntry{
					guardName:     guardName,
					guardType:     clean,
					disposeKind:   "method",
					disposeOp:     mName,
					disposeTarget: m.FunctionID,
					ownerType:     td.ID,
					vtableSlot:    m.VtableSlot,
					sp:            sp,
				}, true
			}
		}
	}
	c.addError("r01-unsupported-using", "r01-statements", "types",
		fmt.Sprintf("'using' initializer type '%s' is not disposable; expected ScratchMarkGuard, ProfilerZoneGuard, ByteWriter, or a type implementing [Symbol.dispose]() / dispose()", guardType), sf, node)
	return usingEntry{}, false
}

func emitUsingDisposeStmt(e usingEntry) schema.Stmt {
	recv := &schema.Expr{Kind: "local", Name: e.guardName, Type: e.guardType, Span: e.sp}
	var ex *schema.Expr
	switch e.disposeKind {
	case "scratch_mark":
		ex = &schema.Expr{Kind: "scratch_op", Op: "scope_restore", Type: "void", Receiver: recv, Span: e.sp}
	case "profiler_zone":
		ex = &schema.Expr{Kind: "call", Op: "profile_zone_end", Name: "profile_zone_end", Target: "builtin:profile_zone_end", Type: "void", Args: []*schema.Expr{recv}, Span: e.sp}
	case "byte_writer":
		ex = &schema.Expr{Kind: "byte_op", Op: "reset", OwnerType: "ByteWriter", Type: "void", Receiver: recv, Span: e.sp}
	case "method":
		ex = &schema.Expr{Kind: "method_call", Op: e.disposeOp, Name: e.disposeOp, Target: e.disposeTarget, OwnerType: e.ownerType, VtableSlot: e.vtableSlot, Type: "void", Receiver: recv, Span: e.sp}
	}
	return schema.Stmt{Kind: "expr", Expr: ex, Span: e.sp}
}

func emitUsingCleanupsFrom(fb *hirFnBuild, fromFrameIdx int) []schema.Stmt {
	if fromFrameIdx < 0 {
		fromFrameIdx = 0
	}
	var out []schema.Stmt
	for fi := len(fb.usingFrames) - 1; fi >= fromFrameIdx; fi-- {
		entries := fb.usingFrames[fi].entries
		for ei := len(entries) - 1; ei >= 0; ei-- {
			out = append(out, emitUsingDisposeStmt(entries[ei]))
		}
	}
	return out
}

func hasActiveUsingEntries(fb *hirFnBuild, fromFrameIdx int) bool {
	if fromFrameIdx < 0 {
		fromFrameIdx = 0
	}
	for fi := fromFrameIdx; fi < len(fb.usingFrames); fi++ {
		if len(fb.usingFrames[fi].entries) > 0 {
			return true
		}
	}
	return false
}

func findUsingCutoffForJump(fb *hirFnBuild, isContinue bool, label string) int {
	for i := len(fb.usingFrames) - 1; i >= 0; i-- {
		f := fb.usingFrames[i]
		if label != "" {
			if f.label == label {
				return i
			}
			continue
		}
		if isContinue {
			if f.kind == "loop" {
				return i
			}
		} else {
			if f.kind == "loop" || f.kind == "switch" {
				return i
			}
		}
	}
	return len(fb.usingFrames)
}

func (c *hirCompiler) lowerUsingDeclList(listNode *ast.Node, scope *hirScope) []schema.Stmt {
	fb := scope.fn
	sf := fb.file
	vdl := listNode.AsVariableDeclarationList()
	var out []schema.Stmt
	if len(fb.usingFrames) == 0 {
		fb.usingFrames = append(fb.usingFrames, usingFrame{kind: "fn"})
	}
	topFrame := &fb.usingFrames[len(fb.usingFrames)-1]
	for _, d := range vdl.Declarations.Nodes {
		vd := d.AsVariableDeclaration()
		sp := schema.NodeSpan(sf, d)
		if vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier {
			c.addError("r01-unsupported-using", "r01-statements", "syntax",
				"'using' declaration requires a simple identifier binding", sf, d)
			continue
		}
		if vd.Initializer == nil {
			c.addError("r01-unsupported-using", "r01-statements", "syntax",
				"'using' declaration requires an initializer expression", sf, d)
			continue
		}
		name := vd.Name().Text()
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
		var varType string
		if vd.Type != nil {
			varType = c.resolveTypeNode(vd.Type, fb.typeSubst, 0)
		}
		pre, initExpr := c.lowerExprWithInlineStmts(fb, vd.Initializer, varType, scope)
		out = append(out, pre...)
		if vd.Type != nil {
			c.checkScalarCompat(varType, initExpr.Type, sf, vd.Initializer)
		} else if initExpr.Type != "" && initExpr.Type != "unknown" {
			varType = initExpr.Type
		}
		b := c.declareBinding(scope, sym, name, varType, false)
		out = append(out, schema.Stmt{
			Kind: "var", Name: name, Type: varType, Mutable: false,
			Captured: b.captured, EnvSlot: b.envSlot, Expr: initExpr, Span: sp,
		})
		if entry, ok := c.resolveUsingDisposeEntry(name, varType, sf, d, sp); ok {
			topFrame.entries = append(topFrame.entries, entry)
			if entry.disposeTarget != "" {
				fb.directCalls[entry.disposeTarget] = true
			}
		}
	}
	return out
}
