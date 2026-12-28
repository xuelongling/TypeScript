// SPDX-License-Identifier: Apache-2.0
// Primary expression dispatch, literals, identifiers, closure captures, and type casts.
package hir

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/stringutil"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// utf16Units decodes official TypeScript WTF-8 / JS-string bytes losslessly into UTF-16 code units,
// preserving lone surrogates (0xD800..0xDFFF) without U+FFFD replacement (R01 Section 5.4 / R03 Q10).
func utf16Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for at := 0; at < len(s); {
		r, size := stringutil.DecodeJSStringRune(s[at:])
		if size <= 0 {
			break
		}
		if r <= 0xFFFF {
			out = append(out, uint16(r))
		} else {
			hi, lo := utf16.EncodeRune(r)
			out = append(out, uint16(hi), uint16(lo))
		}
		at += size
	}
	return out
}

func makeStrLitExpr(raw string, sp schema.Span) *schema.Expr {
	strVal := raw
	if !utf8.ValidString(raw) {
		// Lone surrogates are represented losslessly in CodeUnits; omit UTF-8 StrVal so JSON never emits U+FFFD.
		strVal = ""
	}
	return &schema.Expr{Kind: "str_lit", Type: "string", StrVal: strVal, CodeUnits: utf16Units(raw), Span: sp}
}

func mergeHirUnionTypes(a, b string) string {
	if a == b {
		return a
	}
	seen := map[string]bool{}
	var parts []string
	for _, src := range []string{a, b} {
		for _, p := range types.SplitUnionTopLevel(src) {
			if p != "" && !seen[p] {
				seen[p] = true
				parts = append(parts, p)
			}
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

func optionalChainHasInnerNonNull(node *ast.Node) bool {
	for cur := node; cur != nil && ast.IsOptionalChain(cur); {
		switch cur.Kind {
		case ast.KindNonNullExpression:
			return true
		case ast.KindPropertyAccessExpression:
			cur = cur.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			cur = cur.AsElementAccessExpression().Expression
		case ast.KindCallExpression:
			cur = cur.AsCallExpression().Expression
		default:
			return false
		}
	}
	return false
}

// lowerOptionalChainWithNonNull lowers optional chains containing mid-chain non-null assertions
// (`w?.sub!.val`, `w?.sub!.om!<i32>(1)`, `p?.cb!()`, `p?.gcbReq!()`, `arr?.[0]!.x`) by short-circuiting
// each `?.` step on nullish receivers before evaluating any downstream `non_null`, property, index, or call.
func (c *hirCompiler) lowerOptionalChainWithNonNull(node *ast.Node, expectedType string, scope *hirScope) *schema.Expr {
	fb := scope.fn
	sf := fb.file
	var revSteps []*ast.Node
	cur := node
	for cur != nil && ast.IsOptionalChain(cur) {
		revSteps = append(revSteps, cur)
		switch cur.Kind {
		case ast.KindNonNullExpression:
			cur = cur.AsNonNullExpression().Expression
		case ast.KindPropertyAccessExpression:
			cur = cur.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			cur = cur.AsElementAccessExpression().Expression
		case ast.KindCallExpression:
			cur = cur.AsCallExpression().Expression
		default:
			cur = nil
		}
	}
	steps := make([]*ast.Node, len(revSteps))
	for i := range revSteps {
		steps[i] = revSteps[len(revSteps)-1-i]
	}
	baseExpr := c.lowerExpr(cur, "", scope)

	wrapNullGuard := func(recvExpr *schema.Expr, sp schema.Span, buildElse func(nonNullRecv *schema.Expr) *schema.Expr) *schema.Expr {
		if types.RemoveNullishUnion(recvExpr.Type) == recvExpr.Type {
			return buildElse(recvExpr)
		}
		tmp := fb.allocTemp("opt", recvExpr.Type, sp)
		tmpLocal := &schema.Expr{Kind: "local", Type: recvExpr.Type, Name: tmp, Span: sp}
		tmpAssign := &schema.Expr{Kind: "assign", Type: recvExpr.Type, Op: "=", Left: tmpLocal, Right: recvExpr, Span: sp}
		isNullCond := &schema.Expr{
			Kind: "binary", Op: "||", Type: "bool",
			Left:  &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: tmpLocal, Right: &schema.Expr{Kind: "null", Type: "null", Span: sp}, Span: sp},
			Right: &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: tmpLocal, Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Span: sp},
			Span:  sp,
		}
		nonNullLocal := &schema.Expr{Kind: "local", Type: types.RemoveNullishUnion(recvExpr.Type), Name: tmp, Span: sp}
		elseExpr := buildElse(nonNullLocal)
		retT := types.AddUndefinedUnion(elseExpr.Type)
		tern := &schema.Expr{
			Kind: "ternary", Type: retT,
			Cond: isNullCond, Then: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Else: elseExpr,
			Span: sp,
		}
		return &schema.Expr{Kind: "seq", Type: retT, Args: []*schema.Expr{tmpAssign, tern}, Span: sp}
	}

	var buildStep func(curExpr *schema.Expr, idx int) *schema.Expr
	buildStep = func(curExpr *schema.Expr, idx int) *schema.Expr {
		if idx >= len(steps) {
			return curExpr
		}
		st := steps[idx]
		sp := schema.NodeSpan(sf, st)
		// Fuse `PropertyAccess [+ NonNull...] + CallExpression` so method/getter/callable-field calls
		// keep their receiver binding without triggering illegal method tearoff.
		if st.Kind == ast.KindPropertyAccessExpression {
			pa := st.AsPropertyAccessExpression()
			k := idx + 1
			for k < len(steps) && steps[k].Kind == ast.KindNonNullExpression {
				k++
			}
			if k < len(steps) && steps[k].Kind == ast.KindCallExpression {
				ceNode := steps[k]
				ceSp := schema.NodeSpan(sf, ceNode)
				termExp := ""
				if k+1 >= len(steps) {
					termExp = types.RemoveNullishUnion(expectedType)
				}
				runCall := func(recv *schema.Expr) *schema.Expr {
					res := c.lowerCallExprWithRecv(ceNode, termExp, scope, ceSp, recv, true)
					return buildStep(res, k+1)
				}
				if pa.QuestionDotToken != nil {
					return wrapNullGuard(curExpr, sp, runCall)
				}
				return runCall(curExpr)
			}
			runProp := func(recv *schema.Expr) *schema.Expr {
				res := c.lowerPropAccessWithRecv(st, scope, sp, recv, true)
				return buildStep(res, idx+1)
			}
			if pa.QuestionDotToken != nil {
				return wrapNullGuard(curExpr, sp, runProp)
			}
			return runProp(curExpr)
		}
		switch st.Kind {
		case ast.KindNonNullExpression:
			if types.RemoveNullishUnion(curExpr.Type) != curExpr.Type {
				curExpr = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(curExpr.Type), Left: curExpr, Span: sp}
			}
			return buildStep(curExpr, idx+1)
		case ast.KindElementAccessExpression:
			ea := st.AsElementAccessExpression()
			runElem := func(recv *schema.Expr) *schema.Expr {
				res := c.lowerElemAccessWithRecv(st, scope, sp, recv, true)
				return buildStep(res, idx+1)
			}
			if ea.QuestionDotToken != nil {
				return wrapNullGuard(curExpr, sp, runElem)
			}
			return runElem(curExpr)
		case ast.KindCallExpression:
			ce := st.AsCallExpression()
			runIndir := func(callee *schema.Expr) *schema.Expr {
				res := c.lowerIndirectCall(callee, ce.Arguments, false, scope, sp, st)
				return buildStep(res, idx+1)
			}
			if ce.QuestionDotToken != nil {
				return wrapNullGuard(curExpr, sp, runIndir)
			}
			return runIndir(curExpr)
		}
		return buildStep(curExpr, idx+1)
	}
	return buildStep(baseExpr, 0)
}

func (c *hirCompiler) lowerExpr(node *ast.Node, expectedType string, scope *hirScope) *schema.Expr {
	if node == nil {
		return &schema.Expr{Kind: "undef", Type: "undefined"}
	}
	prevScope := c.activeScope
	c.activeScope = scope
	defer func() { c.activeScope = prevScope }()
	fb := scope.fn
	sf := fb.file
	sp := schema.NodeSpan(sf, node)

	// Unwrap parenthesized expressions while propagating expected contextual scalar type!
	if node.Kind == ast.KindParenthesizedExpression {
		return c.lowerExpr(node.AsParenthesizedExpression().Expression, expectedType, scope)
	}
	if ast.IsOptionalChain(node) && node.Kind != ast.KindNonNullExpression && optionalChainHasInnerNonNull(node) {
		return c.lowerOptionalChainWithNonNull(node, expectedType, scope)
	}

	switch node.Kind {
	case ast.KindUndefinedKeyword:
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	case ast.KindNullKeyword:
		return &schema.Expr{Kind: "null", Type: "null", Span: sp}
	case ast.KindTrueKeyword:
		return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: true, Span: sp}
	case ast.KindFalseKeyword:
		return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp}
	case ast.KindThisKeyword:
		if fb.ownerClass == "" {
			if !isDisallowedThisNode(node) {
				c.addError("r01-unsupported-this", "r01-expressions", "lowering",
					"dynamic 'this' outside an instance class method or arrow function is unsupported in tsfg", sf, node)
			}
			return &schema.Expr{Kind: "this", Type: "unknown", Span: sp}
		}
		// If inside an arrow function that captures outer `this`, resolve via captured env var!
		if b, defScope := scope.lookup(nil, "this"); b != nil {
			if defScope.fn != fb {
				return c.captureBinding(nil, b, defScope, fb, sp)
			}
			return &schema.Expr{Kind: "this", Type: b.typ, Span: sp}
		}
		return &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		fb.effects["managed_ref"] = true
		return makeStrLitExpr(node.Text(), sp)
	case ast.KindNumericLiteral:
		return c.lowerNumericLiteral(node, false, expectedType, sf, sp)
	case ast.KindPrefixUnaryExpression:
		pue := node.AsPrefixUnaryExpression()
		// Special case: unary `-`/`+` directly applied to numeric literal (including nested unary/parens) checks combined mathematical range (R01 Section 4.1)!
		if (pue.Operator == ast.KindMinusToken || pue.Operator == ast.KindPlusToken) && pue.Operand != nil {
			if litNode, neg, ok := schema.UnwrapNumericLiteralNode(node); ok {
				return c.lowerNumericLiteral(litNode, neg, expectedType, sf, sp)
			}
		}
		if pue.Operator == ast.KindPlusPlusToken || pue.Operator == ast.KindMinusMinusToken {
			op := "++"
			if pue.Operator == ast.KindMinusMinusToken {
				op = "--"
			}
			if setterExpr := c.tryLowerSetterIncDec(pue.Operand, op, true, scope, sp); setterExpr != nil {
				return setterExpr
			}
			target := c.lowerExpr(pue.Operand, expectedType, scope)
			if lenExpr := c.tryLowerArrayLengthIncDec(target, op, true, scope, pue.Operand, sp); lenExpr != nil {
				return lenExpr
			}
			if target.Kind == "prop_get" {
				var recvNode *ast.Node
				un := pue.Operand
				for un != nil && un.Kind == ast.KindParenthesizedExpression {
					un = un.AsParenthesizedExpression().Expression
				}
				if un != nil && un.Kind == ast.KindPropertyAccessExpression {
					recvNode = un.AsPropertyAccessExpression().Expression
				}
				c.checkReadonlyPropertyWrite(target.OwnerType, target.Name, recvNode, fb, sf, pue.Operand)
			}
			c.recordWriteEffect(target, fb)
			c.checkBinaryScalarOperands(op[:1], target.Type, target.Type, sf, node)
			return &schema.Expr{Kind: "unary", Type: target.Type, Op: op, Prefix: true, Left: target, Span: sp}
		}
		opStr := schema.TokenToOpStr(pue.Operator)
		subExpected := expectedType
		if opStr == "!" {
			subExpected = "bool"
		}
		arg := c.lowerExpr(pue.Operand, subExpected, scope)
		if opStr == "~" && arg.Type != "" && arg.Type != "unknown" {
			if _, isInt := prelude.IntScalars[arg.Type]; !isInt {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '~' operand must be an integer scalar, got '%s'", arg.Type), sf, pue.Operand)
			}
		}
		if opStr == "+" && arg.Type != "" && arg.Type != "unknown" && (!prelude.ScalarTypes[arg.Type] || arg.Type == "bool") {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("unary '+' implicit conversion from '%s' to number is forbidden; use an explicit conversion", arg.Type), sf, node)
		}
		resType := arg.Type
		if opStr == "!" {
			resType = "bool"
		}
		return &schema.Expr{Kind: "unary", Type: resType, Op: opStr, Prefix: true, Left: arg, Span: sp}
	case ast.KindPostfixUnaryExpression:
		poe := node.AsPostfixUnaryExpression()
		op := "++"
		if poe.Operator == ast.KindMinusMinusToken {
			op = "--"
		}
		if setterExpr := c.tryLowerSetterIncDec(poe.Operand, op, false, scope, sp); setterExpr != nil {
			return setterExpr
		}
		target := c.lowerExpr(poe.Operand, expectedType, scope)
		if lenExpr := c.tryLowerArrayLengthIncDec(target, op, false, scope, poe.Operand, sp); lenExpr != nil {
			return lenExpr
		}
		if target.Kind == "prop_get" {
			var recvNode *ast.Node
			un := poe.Operand
			for un != nil && un.Kind == ast.KindParenthesizedExpression {
				un = un.AsParenthesizedExpression().Expression
			}
			if un != nil && un.Kind == ast.KindPropertyAccessExpression {
				recvNode = un.AsPropertyAccessExpression().Expression
			}
			c.checkReadonlyPropertyWrite(target.OwnerType, target.Name, recvNode, fb, sf, poe.Operand)
		}
		c.recordWriteEffect(target, fb)
		c.checkBinaryScalarOperands(op[:1], target.Type, target.Type, sf, node)
		return &schema.Expr{Kind: "unary", Type: target.Type, Op: op, Prefix: false, Left: target, Span: sp}
	case ast.KindTypeOfExpression:
		fb.effects["managed_ref"] = true
		arg := c.lowerExpr(node.AsTypeOfExpression().Expression, "", scope)
		return &schema.Expr{Kind: "typeof", Type: "string", Left: arg, Span: sp}
	case ast.KindVoidExpression:
		arg := c.lowerExpr(node.AsVoidExpression().Expression, "", scope)
		return &schema.Expr{Kind: "seq", Type: "undefined", Args: []*schema.Expr{arg, {Kind: "undef", Type: "undefined", Span: sp}}, Span: sp}
	case ast.KindNonNullExpression:
		arg := c.lowerExpr(node.AsNonNullExpression().Expression, "", scope)
		return &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(arg.Type), Left: arg, Span: sp}
	case ast.KindAsExpression:
		ae := node.AsAsExpression()
		return c.lowerTypeCastExpr(ae.Type, ae.Expression, expectedType, scope, sp, node)
	case ast.KindTypeAssertionExpression:
		ta := node.AsTypeAssertion()
		return c.lowerTypeCastExpr(ta.Type, ta.Expression, expectedType, scope, sp, node)
	case ast.KindSatisfiesExpression:
		se := node.AsSatisfiesExpression()
		satTarget := c.resolveTypeNode(se.Type, fb.typeSubst, 0)
		innerExp := satTarget
		if innerExp == "" || innerExp == "unknown" {
			innerExp = expectedType
		}
		inner := c.lowerExpr(se.Expression, innerExp, scope)
		if satTarget != "" && satTarget != "unknown" {
			c.checkScalarCompat(satTarget, inner.Type, sf, se.Expression)
		}
		return inner
	case ast.KindAwaitExpression:
		fb.effects["await"] = true
		innerExp := ""
		if expectedType != "" && expectedType != "unknown" && expectedType != "void" {
			innerExp = "Promise<" + expectedType + ">"
		}
		inner := c.lowerExpr(node.AsAwaitExpression().Expression, innerExp, scope)
		var unwrapPromise func(t string, depth int) string
		unwrapPromise = func(t string, depth int) string {
			if t == "" || depth > 8 {
				return t
			}
			parts := types.SplitUnionTopLevel(t)
			if len(parts) > 1 {
				out := make([]string, 0, len(parts))
				for _, p := range parts {
					out = append(out, unwrapPromise(p, depth+1))
				}
				return types.CanonicalUnion(out)
			}
			if elem, ok := types.ExtractPromiseElem(t); ok {
				return unwrapPromise(elem, depth+1)
			}
			return t
		}
		return &schema.Expr{Kind: "await", Type: unwrapPromise(inner.Type, 0), Left: inner, Span: sp}
	case ast.KindYieldExpression:
		return c.lowerYieldExpr(node, expectedType, scope, sp)
	case ast.KindIdentifier:
		res := c.lowerIdentifier(node, scope, sp)
		return c.maybeCoerceExplicitNumericLitBinding(node, res, expectedType, sp)
	case ast.KindTemplateExpression:
		te := node.AsTemplateExpression()
		cur := makeStrLitExpr(te.Head.Text(), schema.NodeSpan(sf, te.Head))
		for _, spanNode := range te.TemplateSpans.Nodes {
			ts := spanNode.AsTemplateSpan()
			val := c.lowerExpr(ts.Expression, "", scope)
			if val.Type == "void" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					"cannot interpolate 'void' in template literal", sf, ts.Expression)
			} else if types.ScratchTypeHasAny(val.Type) {
				c.addError("r03-scratch-escape", "r03-scratch", "semantic",
					fmt.Sprintf("cannot interpolate non-escaping scratch type '%s' in template literal", val.Type), sf, ts.Expression)
			} else if types.SpanTypeHasAny(val.Type) {
				c.addError("r01-span-escape", "r01-spans", "types",
					fmt.Sprintf("cannot interpolate non-escaping view type '%s' in template literal", val.Type), sf, ts.Expression)
			}
			if val.Type != "string" {
				val = &schema.Expr{Kind: "str_op", Op: "to_string", Type: "string", Left: val, Span: val.Span}
			}
			fb.effects["alloc"] = true
			cur = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: cur, Right: val, Span: schema.NodeSpan(sf, spanNode)}
			litTxt := ts.Literal.Text()
			if litTxt != "" {
				lit := makeStrLitExpr(litTxt, schema.NodeSpan(sf, ts.Literal))
				cur = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: cur, Right: lit, Span: schema.NodeSpan(sf, spanNode)}
			}
		}
		return cur
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		if fb.inlineStmtBuf != nil && (c.astContainsWithScratchCall(ce.WhenTrue) || c.astContainsWithScratchCall(ce.WhenFalse)) {
			return c.lowerConditionalWithScratch(ce, expectedType, scope, sp)
		}
		cond := c.lowerExpr(ce.Condition, "bool", scope)
		var thenE, elseE *schema.Expr
		if expectedType == "" && schema.IsNumericLiteralNode(ce.WhenTrue) && !schema.IsNumericLiteralNode(ce.WhenFalse) {
			elseE = c.lowerExpr(ce.WhenFalse, "", scope)
			tExp := singleNullishScalarInUnion(elseE.Type)
			thenE = c.lowerExpr(ce.WhenTrue, tExp, scope)
		} else if expectedType == "" && schema.IsNumericLiteralNode(ce.WhenFalse) && !schema.IsNumericLiteralNode(ce.WhenTrue) {
			thenE = c.lowerExpr(ce.WhenTrue, "", scope)
			eExp := singleNullishScalarInUnion(thenE.Type)
			elseE = c.lowerExpr(ce.WhenFalse, eExp, scope)
		} else {
			thenE = c.lowerExpr(ce.WhenTrue, expectedType, scope)
			elseE = c.lowerExpr(ce.WhenFalse, expectedType, scope)
		}
		if expectedType != "" {
			c.checkScalarCompat(expectedType, thenE.Type, sf, ce.WhenTrue)
			c.checkScalarCompat(expectedType, elseE.Type, sf, ce.WhenFalse)
		} else if prelude.ScalarTypes[thenE.Type] && prelude.ScalarTypes[elseE.Type] && thenE.Type != elseE.Type {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("conditional expression cannot mix distinct fixed-width scalar types '%s' and '%s'", thenE.Type, elseE.Type), sf, node)
		}
		resType := expectedType
		if resType == "" {
			if thenE.Type == "unknown" || elseE.Type == "unknown" ||
				slices.Contains(types.SplitUnionTopLevel(thenE.Type), "unknown") ||
				slices.Contains(types.SplitUnionTopLevel(elseE.Type), "unknown") {
				resType = "unknown"
			} else if thenE.Type == elseE.Type {
				resType = thenE.Type
			} else if thenE.Type != "" && elseE.Type != "" {
				resType = mergeHirUnionTypes(thenE.Type, elseE.Type)
			} else {
				resType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			}
		}
		return &schema.Expr{Kind: "ternary", Type: resType, Cond: cond, Then: thenE, Else: elseE, Span: sp}
	case ast.KindBinaryExpression:
		return c.lowerBinaryExpr(node, expectedType, scope, sp)
	case ast.KindArrayLiteralExpression:
		return c.lowerArrayLiteral(node, expectedType, scope, sp)
	case ast.KindObjectLiteralExpression:
		return c.lowerObjectLiteral(node, expectedType, scope, sp)
	case ast.KindPropertyAccessExpression:
		return c.lowerPropAccess(node, scope, sp)
	case ast.KindElementAccessExpression:
		return c.lowerElemAccess(node, scope, sp)
	case ast.KindNewExpression:
		return c.lowerNewExpr(node, expectedType, scope, sp)
	case ast.KindCallExpression:
		return c.lowerCallExpr(node, expectedType, scope, sp)
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		name := ""
		if node.Kind == ast.KindFunctionExpression && node.AsFunctionExpression().Name() != nil {
			name = node.AsFunctionExpression().Name().Text()
		}
		return c.lowerClosureExpr(node, name, expectedType, scope)
	case ast.KindSpreadElement:
		inner := c.lowerExpr(node.AsSpreadElement().Expression, "", scope)
		return &schema.Expr{Kind: "spread", Type: inner.Type, Left: inner, Span: sp}
	default:
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			fmt.Sprintf("unsupported expression kind '%s' in tsfg", node.Kind.String()), sf, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
}

func (c *hirCompiler) tryLowerArrayLengthIncDec(target *schema.Expr, op string, prefix bool, scope *hirScope, operandNode *ast.Node, sp schema.Span) *schema.Expr {
	if target == nil || target.Receiver == nil {
		return nil
	}
	if !((target.Kind == "arr_op" || target.Kind == "str_op") && target.Op == "length") {
		return nil
	}
	fb := scope.fn
	sf := fb.file
	recvT := types.RemoveNullishUnion(target.Receiver.Type)
	if _, ro, ok := compat.ResolveBuiltinField(recvT, "length"); ok && ro {
		c.addError("r01-span-readonly", "r01-spans", "types",
			fmt.Sprintf("cannot mutate read-only property 'length' on '%s'", target.Receiver.Type), sf, operandNode)
	}
	binOp := "+"
	if op == "--" {
		binOp = "-"
	}
	tmpRecv := fb.allocTemp("recv", target.Receiver.Type, sp)
	recvLocal := &schema.Expr{Kind: "local", Type: target.Receiver.Type, Name: tmpRecv, Span: sp}
	recvAssign := &schema.Expr{Kind: "assign", Type: target.Receiver.Type, Op: "=", Left: recvLocal, Right: target.Receiver, Span: sp}
	curLen := &schema.Expr{Kind: "arr_op", Op: "length", Type: "u32", Receiver: recvLocal, Span: sp}
	oneLit := &schema.Expr{Kind: "int_lit", Type: "u32", IntVal: "1", Span: sp}
	if prefix {
		tmpNew := fb.allocTemp("len", "u32", sp)
		newLocal := &schema.Expr{Kind: "local", Type: "u32", Name: tmpNew, Span: sp}
		newAssign := &schema.Expr{Kind: "assign", Type: "u32", Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: "u32", Op: binOp, Left: curLen, Right: oneLit, Span: sp}, Span: sp}
		writeExpr := &schema.Expr{Kind: "prop_set", Type: "u32", Op: "=", Name: "length", OwnerType: target.Receiver.Type, FieldIndex: -1, Receiver: recvLocal, Right: newLocal, Span: sp}
		return &schema.Expr{Kind: "seq", Type: "u32", Args: []*schema.Expr{recvAssign, newAssign, writeExpr, newLocal}, Span: sp}
	}
	tmpOld := fb.allocTemp("oldlen", "u32", sp)
	oldLocal := &schema.Expr{Kind: "local", Type: "u32", Name: tmpOld, Span: sp}
	oldAssign := &schema.Expr{Kind: "assign", Type: "u32", Op: "=", Left: oldLocal, Right: curLen, Span: sp}
	nextVal := &schema.Expr{Kind: "binary", Type: "u32", Op: binOp, Left: oldLocal, Right: oneLit, Span: sp}
	writeExpr := &schema.Expr{Kind: "prop_set", Type: "u32", Op: "=", Name: "length", OwnerType: target.Receiver.Type, FieldIndex: -1, Receiver: recvLocal, Right: nextVal, Span: sp}
	return &schema.Expr{Kind: "seq", Type: "u32", Args: []*schema.Expr{recvAssign, oldAssign, writeExpr, oldLocal}, Span: sp}
}

func (c *hirCompiler) lowerNumericLiteral(node *ast.Node, negated bool, expectedType string, sf *ast.SourceFile, sp schema.Span) *schema.Expr {
	rawTok := schema.TrimmedNodeText(sf, node)
	if rawTok == "" {
		rawTok = node.Text()
	}
	target := expectedType
	isFloatTok := strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
	if target != "" {
		if parts := types.SplitUnionTopLevel(target); len(parts) > 1 {
			var numMembers []string
			for _, p := range parts {
				if (prelude.ScalarTypes[p] && p != "bool") || prelude.IsFixedPointType(p) {
					numMembers = append(numMembers, p)
				}
			}
			if len(numMembers) == 1 {
				target = numMembers[0]
			} else if isFloatTok {
				var floatMembers []string
				for _, p := range numMembers {
					if p == "f16" || p == "f32" || p == "f64" || prelude.IsFixedPointType(p) {
						floatMembers = append(floatMembers, p)
					}
				}
				if len(floatMembers) == 1 {
					target = floatMembers[0]
				}
			}
		}
	}
	if target == "" || ((!prelude.ScalarTypes[target] && !prelude.IsFixedPointType(target)) || target == "bool") {
		if isFloatTok {
			target = "f64"
		} else {
			// R01 Section 4.1: Untyped integer literals default to i32.
			target = "i32"
		}
	}
	if prelude.IsFixedPointType(target) {
		rawStr, ok := compat.ParseFixedPointLiteralToRaw(rawTok, negated, target)
		if !ok {
			c.addError("r01-d-integer-range", "r01-literals", "types",
				fmt.Sprintf("fixed-point literal '%s' (negated=%v) out of range for %s", rawTok, negated, target), sf, node)
			rawStr = "0"
		}
		opName, intType := "fx32FromRaw", "i32"
		if target == "fx64" {
			opName, intType = "fx64FromRaw", "i64"
		}
		return &schema.Expr{
			Kind:   "math_op",
			Op:     opName,
			Name:   opName,
			Target: "builtin:" + opName,
			Type:   target,
			Args:   []*schema.Expr{{Kind: "int_lit", Type: intType, IntVal: rawStr, Span: sp}},
			Span:   sp,
		}
	}
	if isFloatTok {
		if _, isInt := prelude.IntScalars[target]; isInt {
			// Per R01 Section 4.1, decimal/exponential float forms (`1.5`, `1e2`) are float literals (`f64`),
			// not out-of-range integer literals; emit `f64` so callers enforce `r01-d-scalar-type` / `r01-d-index-type`.
			target = "f64"
		}
	}
	if _, isInt := prelude.IntScalars[target]; isInt {
		val, ok := compat.ParseExactIntLiteral(rawTok, negated)
		if !ok || !compat.CheckIntLiteralInRange(val, target) {
			c.addError("r01-d-integer-range", "r01-literals", "types",
				fmt.Sprintf("integer literal '%s' (negated=%v) out of range for %s", rawTok, negated, target), sf, node)
			errType := target
			if expectedType == "" {
				errType = "unknown"
			}
			return &schema.Expr{Kind: "int_lit", Type: errType, IntVal: "0", Span: sp}
		}
		return &schema.Expr{Kind: "int_lit", Type: target, IntVal: val.String(), Span: sp}
	}
	// Floating target (f16, f32, f64)
	valStr, bitsHex, ok := compat.ParseFloatLiteralToTarget(rawTok, negated, target)
	if !ok {
		c.addError("r01-d-float-overflow", "r01-literals", "types",
			fmt.Sprintf("floating-point literal '%s' overflows target type %s", rawTok, target), sf, node)
		return &schema.Expr{Kind: "float_lit", Type: target, FloatVal: "0", FloatBits: "0000000000000000", Span: sp}
	}
	return &schema.Expr{Kind: "float_lit", Type: target, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
}

func (c *hirCompiler) lowerIdentifier(node *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
	return c.lowerIdentifierWithSym(sym, node.Text(), node, scope, sp)
}

// maybeCoerceExplicitNumericLitBinding converts an explicitly literal-typed parameter or variable
// (e.g., `x: 5` or `x: KeepI8<5 | 128>`) to `expectedType` when every possible numeric literal arm
// in its official TS type fits `expectedType`. Unannotated `const x = 1` bindings are excluded so
// R01 §4.1 fixed default `i32` semantics are strictly preserved.
func (c *hirCompiler) maybeCoerceExplicitNumericLitBinding(node *ast.Node, expr *schema.Expr, expectedType string, sp schema.Span) *schema.Expr {
	if c == nil || c.check == nil || node == nil || expr == nil || expectedType == "" || expr.Type == expectedType {
		return expr
	}
	if !prelude.ScalarTypes[expectedType] || expectedType == "bool" {
		return expr
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(node))
	if sym == nil || sym.ValueDeclaration == nil {
		return expr
	}
	hasExplicitType := false
	switch sym.ValueDeclaration.Kind {
	case ast.KindParameter:
		hasExplicitType = sym.ValueDeclaration.AsParameterDeclaration().Type != nil
	case ast.KindVariableDeclaration:
		hasExplicitType = sym.ValueDeclaration.AsVariableDeclaration().Type != nil
	}
	if !hasExplicitType {
		return expr
	}
	ct := c.check.GetTypeAtLocation(node)
	if ct == nil {
		return expr
	}
	var arms []*checker.Type
	if ct.IsUnion() {
		arms = ct.Types()
	} else {
		arms = []*checker.Type{ct}
	}
	if len(arms) == 0 {
		return expr
	}
	sawBareLit := false
	for _, arm := range arms {
		if arm == nil {
			return expr
		}
		if b, okB := c.check.TSFGPureScalarBrand(arm); okB && b == expectedType {
			continue
		}
		if arm.Flags()&checker.TypeFlagsNumberLiteral != 0 && arm.Flags()&checker.TypeFlagsEnumLiteral == 0 {
			tags, okT := checkerTypeLiteralTagsWithCheck(c.check, arm)
			if !okT || len(tags) != 1 || !strings.HasPrefix(tags[0], "n:") || !c.hirNumericLitTagFitsType(tags[0], expectedType) {
				return expr
			}
			sawBareLit = true
			continue
		}
		return expr
	}
	if !sawBareLit {
		return expr
	}
	return &schema.Expr{Kind: "convert", Type: expectedType, ConvKind: "checked", Left: expr, Span: sp}
}

func (c *hirCompiler) narrowUnionByConstInit(unionType, initType string) string {
	parts := types.SplitUnionTopLevel(unionType)
	if len(parts) <= 1 || initType == "" || initType == "unknown" || initType == "never" {
		return ""
	}
	initParts := types.SplitUnionTopLevel(initType)
	matched := map[string]bool{}
	for _, ip := range initParts {
		if ip == "" || ip == "unknown" || ip == "never" {
			return ""
		}
		anyForIP := false
		for _, p := range parts {
			if p == ip {
				matched[p] = true
				anyForIP = true
				continue
			}
			if p == "unknown" || c.isEmptyOrTopObject(p) {
				matched[p] = true
				anyForIP = true
				continue
			}
			if p == "null" || p == "undefined" || p == "string" || prelude.ScalarTypes[p] {
				continue
			}
			if pTD := c.typeByID[p]; pTD != nil {
				if aTD := c.typeByID[ip]; aTD != nil {
					if !c.typeStructurallyHasShape(aTD, pTD) && !c.typeHasShapeAllowingMethodTearoff(aTD, pTD) {
						continue
					}
				} else if _, _, okFn := types.ParseFnSigType(ip); okFn {
					if c.findMethod(pTD, "__call__", "call_sig") == nil {
						continue
					}
				} else if !c.builtinHasStructuralShape(ip, pTD) {
					continue
				}
			} else if types.IsKnownBuiltinContainer(p) {
				if aTD := c.typeByID[ip]; aTD != nil {
					if !c.objectCanSatisfyBuiltin(aTD, p) {
						continue
					}
				} else if !c.typesCanOverlapNonScalar(p, ip) {
					continue
				}
			} else if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
				if _, _, isTup2 := types.ParseTupleOrEmpty(ip); !isTup2 {
					continue
				}
			} else if p == "Function" {
				if !c.isCallableTypeString(ip) {
					continue
				}
			} else if _, _, okFn := types.ParseFnSigType(p); okFn {
				if !c.isCallableTypeString(ip) {
					continue
				}
			} else {
				continue
			}
			hadErr, _ := c.runSpeculative(func() {
				c.checkScalarCompatDepth(p, ip, nil, nil, 0)
			})
			if !hadErr {
				matched[p] = true
				anyForIP = true
			}
		}
		if !anyForIP {
			return ""
		}
	}
	var kept []string
	for _, p := range parts {
		if matched[p] {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 || len(kept) >= len(parts) {
		return ""
	}
	return strings.Join(kept, "|")
}

func (c *hirCompiler) narrowNullishByCFA(node *ast.Node, curType string) string {
	if !types.IsNullishUnion(curType) || node == nil {
		return curType
	}
	if c.symMayBeMutatedByInterveningCall(node) {
		return curType
	}
	ct := c.check.GetTypeAtLocation(node)
	if ct == nil {
		return curType
	}
	if ct.Flags()&(checker.TypeFlagsUndefined|checker.TypeFlagsNull) != 0 {
		return curType
	}
	if ct.IsUnion() {
		for _, m := range ct.Types() {
			if m.Flags()&(checker.TypeFlagsUndefined|checker.TypeFlagsNull) != 0 {
				return curType
			}
		}
	}
	return types.RemoveNullishUnion(curType)
}

func (c *hirCompiler) ambientFuncSignature(ambDecl *ast.Node) (string, string, string) {
	fd := ambDecl.AsFunctionDeclaration()
	var pStrs []string
	for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		pt := "unknown"
		if pd.Type != nil {
			pt = c.resolveTypeNode(pd.Type, nil, 0)
		}
		pStrs = append(pStrs, pt)
	}
	retT := "void"
	if fd.Type != nil {
		retT = c.resolveTypeNode(fd.Type, nil, 0)
	}
	ambSF := ast.GetSourceFileOfNode(ambDecl)
	name := ""
	if fd.Name() != nil {
		name = fd.Name().Text()
	}
	if ns := qualifiedDeclPrefix(ambDecl); ns != "" {
		name = ns + "." + name
	}
	ambID := fmt.Sprintf("extern:%s:%s", ambSF.FileName(), name)
	return types.FormatFnSigType(pStrs, retT), name, ambID
}

func (c *hirCompiler) lowerIdentifierWithSym(sym *ast.Symbol, name string, node *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	// Ensure any forward-referenced hoisted nested function has its exact return type lowered on demand!
	if sym != nil {
		if pending, ok := c.pendingNestedFns[sym]; ok && !pending.lowered && !pending.lowering {
			c.ensureNestedFnLowered(pending)
		}
	}
	// Resolve local/parameter/captured bindings FIRST so shadowed names (`NaN`, `Infinity`, `undefined`) bind lexically!
	if b, defScope := scope.lookup(sym, name); b != nil {
		baseT := b.typ
		if b.narrowed != "" {
			baseT = b.narrowed
		}
		effType := c.narrowNullishByCFA(node, baseT)
		effType = c.narrowUnionTypeByCFA(effType, node, fb.typeSubst, fb.checkerSubst)
		if defScope.fn != fb {
			capExpr := c.captureBinding(sym, b, defScope, fb, sp)
			capExpr.Type = effType
			return capExpr
		}
		if b.captured {
			return &schema.Expr{Kind: "env_var", Type: effType, Name: b.name, EnvDepth: 0, EnvSlot: b.envSlot, Span: sp}
		}
		return &schema.Expr{Kind: "local", Type: effType, Name: b.name, Span: sp}
	}
	if node != nil && c.resolveStaticClassAliasSym(node, 0) != nil {
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			fmt.Sprintf("class constructor '%s' cannot be used as a runtime first-class value; construct directly with 'new' or access static members", name), fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	if sym != nil {
		if g, ok := c.globalDecls[sym]; ok {
			gType := c.narrowNullishByCFA(node, c.ensureGlobalType(g))
			gType = c.narrowUnionTypeByCFA(gType, node, fb.typeSubst, fb.checkerSubst)
			fb.effects["read:"+g.Name] = true
			if c.isManagedRefType(gType) {
				fb.effects["managed_ref"] = true
			}
			return &schema.Expr{Kind: "global", Type: gType, Name: g.Name, Target: g.ID, Span: sp}
		}
		if fnDecl, ok := c.funcDecls[sym]; ok {
			if fd := fnDecl.AsFunctionDeclaration(); fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
				c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
					fmt.Sprintf("generic function '%s' cannot be detached as an uninstantiated first-class value; wrap in an arrow function", name), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
		}
		if hf, ok := c.fnBySym[sym]; ok {
			c.ensureFunctionReturnType(hf)
			fb.directCalls[hf.ID] = true
			fb.effects["managed_ref"] = true
			return &schema.Expr{Kind: "fn_ref", Type: fnSignatureType(hf), Name: hf.Name, Target: hf.ID, Span: sp}
		}
		if hf, ok := c.fnExprBySym[sym]; ok {
			fb.directCalls[hf.ID] = true
			fb.effects["managed_ref"] = true
			return &schema.Expr{Kind: "fn_ref", Type: fnSignatureType(hf), Name: hf.Name, Target: hf.ID, Span: sp}
		}
		if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
			if fd := ambDecl.AsFunctionDeclaration(); fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
				c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
					fmt.Sprintf("generic function '%s' cannot be detached as an uninstantiated first-class value; wrap in an arrow function", name), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			sigT, ambName, ambID := c.ambientFuncSignature(ambDecl)
			fb.effects["host_call"] = true
			fb.effects["managed_ref"] = true
			return &schema.Expr{Kind: "fn_ref", Type: sigT, Name: ambName, Target: ambID, Span: sp}
		}
		if _, isEnum := c.enumDecls[sym]; isEnum || sym.Flags&(ast.SymbolFlagsConstEnum|ast.SymbolFlagsRegularEnum) != 0 {
			c.addError("r01-unsupported-expr", "r01-enums", "lowering",
				fmt.Sprintf("enum '%s' is a compile-time constant namespace and cannot be used as a runtime value or reverse-indexed", name), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		if sym.Flags&(ast.SymbolFlagsValueModule|ast.SymbolFlagsNamespaceModule) != 0 {
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("namespace '%s' is a compile-time scope and cannot be used as a runtime value", name), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
	}
	isPreludeIntrinsicFn := func(n string) bool {
		if _, ok := prelude.ConversionFuncs[n]; ok {
			return true
		}
		if prelude.IsGpuIndexBuiltin(n) || prelude.IsGpuAtomicFunc(n) {
			return true
		}
		switch n {
		case "readSpan", "mutSpan", "stringView", "stringViewLossy", "stringFromUtf8", "stringViewToString",
			"declareWorkgroupShared", "gpuWorkgroupBarrier",
			"isNaN", "isFinite", "assertNever":
			return true
		}
		return false
	}
	if isPreludeIntrinsicFn(name) && node != nil && c.isPreludeBuiltin(node) {
		c.addError("r01-unsupported-expr", "r01-conversions", "lowering",
			fmt.Sprintf("prelude intrinsic '%s' must be called directly, not passed as a first-class value", name), fb.file, node)
	}
	switch name {
	case "undefined":
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	case "Infinity":
		return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "Infinity", FloatBits: "7ff0000000000000", Span: sp}
	case "NaN":
		return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "NaN", FloatBits: "7ff8000000000000", Span: sp}
	}
	t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
	if hasCtorTypeArm(t) {
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			fmt.Sprintf("constructor value '%s' cannot be used as a runtime first-class value", name), fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	if strings.HasPrefix(t, "namespace:") {
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			fmt.Sprintf("namespace '%s' is a compile-time scope and cannot be used as a runtime value", name), fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	return &schema.Expr{Kind: "local", Type: t, Name: name, Span: sp}
}

func (c *hirCompiler) captureBinding(sym *ast.Symbol, b *hirLocalBinding, defScope *hirScope, curFn *hirFnBuild, sp schema.Span) *schema.Expr {
	// Mark loop-scoped captures so loops allocate a fresh env per iteration!
	for s := defScope; s != nil && s.fn == defScope.fn; s = s.parent {
		if s.isLoop {
			s.loopEnv = true
			break
		}
	}
	slot := defScope.fn.ensureEnvSlot(sym, b)
	// Walk enclosing functions from curFn.parent up to defScope.fn, counting ONLY real env-allocating frames!
	// envHops == 1 means immediate parent's real env (Capture.Depth = 0, env_var.EnvDepth = 1).
	// Intermediate closures without ownEnvSlots simply forward their captured parent env directly.
	envHops := 0
	for p := curFn.parent; p != nil; p = p.parent {
		if p == defScope.fn {
			envHops++
			break
		}
		if len(p.envSlots) > 0 || p.fn.NeedsEnv {
			envHops++
		}
	}
	if envHops == 0 {
		envHops = 1
	}
	capDepth := envHops - 1 // 0 = immediate parent real env, 1 = next enclosing real env, etc.
	capRec := schema.Capture{
		Name:      b.name,
		Type:      b.typ,
		SlotIndex: slot,
		Mutable:   b.mutable,
		Depth:     capDepth,
	}
	if sym != nil {
		if _, exists := curFn.capBySym[sym]; !exists {
			curFn.capBySym[sym] = capRec
			curFn.captures = append(curFn.captures, capRec)
		}
	} else {
		found := false
		for _, existing := range curFn.captures {
			if existing.Name == b.name && existing.Depth == capDepth && existing.SlotIndex == slot {
				found = true
				break
			}
		}
		if !found {
			curFn.captures = append(curFn.captures, capRec)
		}
	}
	return &schema.Expr{
		Kind: "env_var", Type: b.typ, Name: b.name, EnvDepth: envHops, EnvSlot: slot, Span: sp,
	}
}

func fnSignatureType(hf *schema.Function) string {
	ps := make([]string, len(hf.Params))
	for i, p := range hf.Params {
		ps[i] = p.Type
	}
	return types.FormatFnSigType(ps, hf.ReturnType)
}

func (c *hirCompiler) recordWriteEffect(lhs *schema.Expr, fb *hirFnBuild) {
	if lhs == nil {
		return
	}
	switch lhs.Kind {
	case "global":
		fb.effects["write:"+lhs.Name] = true
	case "prop_get", "elem_get":
		c.recordWriteEffect(lhs.Receiver, fb)
	}
}

func (c *hirCompiler) lowerTypeCastExpr(typeNode, exprNode *ast.Node, expectedType string, scope *hirScope, sp schema.Span, node *ast.Node) *schema.Expr {
	fb := scope.fn
	sf := fb.file
	if ast.IsConstTypeReference(typeNode) {
		constInner := exprNode
		for constInner != nil && constInner.Kind == ast.KindParenthesizedExpression {
			constInner = constInner.AsParenthesizedExpression().Expression
		}
		needsHeapArray := false
		var expTupleElems []string
		if expectedType != "" {
			nn := types.RemoveNullishUnion(expectedType)
			if nn != "" && nn != "unknown" && nn != "any" {
				if te, _, isTup := types.ParseTupleOrEmpty(nn); isTup {
					expTupleElems = te
				} else if _, ok := types.ExtractIndexableElem(nn); ok {
					needsHeapArray = true
				} else if parts := types.SplitUnionTopLevel(nn); len(parts) > 1 {
					hasTupOrTop := false
					hasArr := false
					for _, p := range parts {
						if p == "unknown" || p == "any" {
							hasTupOrTop = true
						} else if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
							hasTupOrTop = true
						} else if _, ok := types.ExtractIndexableElem(p); ok {
							hasArr = true
						}
					}
					if hasArr && !hasTupOrTop {
						needsHeapArray = true
					}
				}
			}
		}
		if constInner != nil && constInner.Kind == ast.KindArrayLiteralExpression && !needsHeapArray {
			al := constInner.AsArrayLiteralExpression()
			args := make([]*schema.Expr, len(al.Elements.Nodes))
			var elemTypes []string
			var dynElemTypes []string
			hasDynSpread := false
			slotIdx := 0
			for i, el := range al.Elements.Nodes {
				elExp := ""
				if el.Kind != ast.KindSpreadElement && !hasDynSpread && slotIdx < len(expTupleElems) {
					elExp = expTupleElems[slotIdx]
				}
				le := c.lowerExpr(el, elExp, scope)
				args[i] = le
				if el.Kind == ast.KindSpreadElement {
					if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(le.Type)); isTup {
						for _, te := range tupElems {
							elemTypes = append(elemTypes, te)
							dynElemTypes = append(dynElemTypes, te)
							slotIdx++
						}
					} else {
						hasDynSpread = true
						for _, se := range spreadElemTypes(le.Type) {
							dynElemTypes = append(dynElemTypes, se)
						}
					}
				} else {
					elemTypes = append(elemTypes, le.Type)
					dynElemTypes = append(dynElemTypes, le.Type)
					slotIdx++
				}
			}
			var res *schema.Expr
			if hasDynSpread {
				elemT := "never"
				if len(dynElemTypes) > 0 {
					elemT = types.CanonicalUnion(dynElemTypes)
				}
				res = &schema.Expr{Kind: "array_lit", Type: "ReadonlyArray<" + elemT + ">", Args: args, Span: sp}
			} else {
				res = &schema.Expr{Kind: "tuple_lit", Type: "ro:[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
			}
			c.makeExprDeepReadonly(res, 0)
			return res
		}
		res := c.lowerExpr(exprNode, expectedType, scope)
		c.makeExprDeepReadonly(res, 0)
		return res
	}
	targetType := c.resolveTypeNode(typeNode, fb.typeSubst, 0)
	targetScalars := types.ExtractScalarMembers(targetType)
	innerExpr := exprNode
	for innerExpr != nil && innerExpr.Kind == ast.KindParenthesizedExpression {
		innerExpr = innerExpr.AsParenthesizedExpression().Expression
	}
	// Only contextualize bare numeric literals (`1 as i32`, `1 as (f32 | undefined)`) and empty arrays (`[] as T[]`).
	// NEVER propagate `targetType` into compound expressions (`{ a: {} }`, `[{}]`, `() => {}`, `flag ? {} : {}`),
	// which would silently rewrite empty object literals or void closures into the asserted target type!
	hint := ""
	if schema.IsNumericLiteralNode(exprNode) {
		if len(targetScalars) == 1 {
			hint = targetScalars[0]
		} else {
			hint = targetType
		}
	} else if len(targetScalars) == 0 && innerExpr != nil && innerExpr.Kind == ast.KindArrayLiteralExpression {
		al := innerExpr.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) == 0 {
			if _, isArr := types.ParseGenericArg(types.RemoveNullishUnion(targetType), "Array"); isArr {
				hint = targetType
			}
		}
	}
	arg := c.lowerExpr(exprNode, hint, scope)
	c.checkAsScalarCast(arg.Type, targetType, sf, node)
	c.checkChainedAsScalarCast(arg, targetType, sf, node)
	if !prelude.ScalarTypes[targetType] {
		c.checkAsNonScalarCast(targetType, arg.Type, sf, node)
		c.checkAsReadonlyStripping(c.check.GetTypeAtLocation(exprNode), c.check.GetTypeFromTypeNode(typeNode), sf, node, 0)
	}
	return &schema.Expr{Kind: "cast", Type: targetType, Left: arg, Span: sp}
}
