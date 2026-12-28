// SPDX-License-Identifier: Apache-2.0
// HIR lowering and type inference for E1 ScratchArena/ScratchSpan and E2 SIMD value-plane math & binary codec builtins.
package hir

import (
	"fmt"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

type scratchReturnCtx struct {
	resVar     string
	resType    string
	label      string
	usingDepth int
	inferred   []string
}

// isWithScratchInlineCallback reports whether n is an inline arrow or function expression passed directly
// as the body argument to the prelude `withScratch(...)` intrinsic.
// Returning true excludes n as a closure capture boundary in prescanAllCaptures so inline scratch scopes
// incur ZERO env/closure GC allocation while preserving normal capture detection for any nested closures inside n.
func (c *hirCompiler) isWithScratchInlineCallback(n *ast.Node) bool {
	if n == nil || (n.Kind != ast.KindArrowFunction && n.Kind != ast.KindFunctionExpression) {
		return false
	}
	cur := n
	for cur.Parent != nil && cur.Parent.Kind == ast.KindParenthesizedExpression {
		cur = cur.Parent
	}
	if cur.Parent == nil || cur.Parent.Kind != ast.KindCallExpression {
		return false
	}
	ce := cur.Parent.AsCallExpression()
	if ce.QuestionDotToken != nil || ce.Arguments == nil || len(ce.Arguments.Nodes) != 1 || ce.Arguments.Nodes[0] != cur {
		return false
	}
	if ce.Expression == nil || ce.Expression.Kind != ast.KindIdentifier || ce.Expression.Text() != "withScratch" {
		return false
	}
	return c.isPreludeBuiltin(ce.Expression)
}

// lowerExprWithInlineStmts evaluates expr with a fresh per-statement inlineStmtBuf so inline `withScratch`
// calls inside expressions emit zero-GC `scratch_scope` statements immediately before the enclosing statement.
func (c *hirCompiler) lowerExprWithInlineStmts(fb *hirFnBuild, expr *ast.Node, expected string, scope *hirScope) ([]schema.Stmt, *schema.Expr) {
	if expr == nil {
		return nil, nil
	}
	prev := fb.inlineStmtBuf
	var buf []schema.Stmt
	fb.inlineStmtBuf = &buf
	res := c.lowerExpr(expr, expected, scope)
	fb.inlineStmtBuf = prev
	return buf, res
}

func (c *hirCompiler) astContainsWithScratchCall(n *ast.Node) bool {
	if n == nil {
		return false
	}
	found := false
	var walk func(cur *ast.Node)
	walk = func(cur *ast.Node) {
		if cur == nil || found {
			return
		}
		if cur.Kind == ast.KindCallExpression {
			ce := cur.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier && ce.Expression.Text() == "withScratch" && c.isPreludeBuiltin(ce.Expression) {
				found = true
				return
			}
		}
		// Do not descend into real nested closure bodies (they have their own hirFnBuild).
		if (cur.Kind == ast.KindArrowFunction || cur.Kind == ast.KindFunctionExpression || cur.Kind == ast.KindFunctionDeclaration) && !c.isWithScratchInlineCallback(cur) {
			return
		}
		cur.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return found
		})
	}
	walk(n)
	return found
}

// lowerConditionalWithScratch hoists a conditional expression whose branch contains `withScratch`
// into an `if` statement in `*fb.inlineStmtBuf` so branches only execute when selected.
func (c *hirCompiler) lowerConditionalWithScratch(ce *ast.ConditionalExpression, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	sf := fb.file
	cond := c.lowerExpr(ce.Condition, "bool", scope)

	thenPre, thenE := c.lowerExprWithInlineStmts(fb, ce.WhenTrue, expectedType, scope)
	elsePre, elseE := c.lowerExprWithInlineStmts(fb, ce.WhenFalse, expectedType, scope)

	if expectedType != "" {
		c.checkScalarCompat(expectedType, thenE.Type, sf, ce.WhenTrue)
		c.checkScalarCompat(expectedType, elseE.Type, sf, ce.WhenFalse)
	} else if prelude.ScalarTypes[thenE.Type] && prelude.ScalarTypes[elseE.Type] && thenE.Type != elseE.Type {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("conditional expression cannot mix distinct fixed-width scalar types '%s' and '%s'", thenE.Type, elseE.Type), sf, ce.AsNode())
	}

	resType := expectedType
	if resType == "" {
		if thenE.Type == elseE.Type {
			resType = thenE.Type
		} else if thenE.Type != "" && elseE.Type != "" {
			resType = mergeHirUnionTypes(thenE.Type, elseE.Type)
		} else {
			resType = c.resolveCheckerType(c.check.GetTypeAtLocation(ce.AsNode()), fb.checkerSubst, 0)
		}
	}
	if resType == "void" {
		thenBody := append(thenPre, schema.Stmt{Kind: "expr", Expr: thenE, Span: sp})
		elseBody := append(elsePre, schema.Stmt{Kind: "expr", Expr: elseE, Span: sp})
		*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
			Kind: "if", Cond: cond, Then: thenBody, Else: elseBody, Span: sp,
		})
		return &schema.Expr{Kind: "undef", Type: "void", Span: sp}
	}

	tmpName := fb.freshTemp("scratch_tern")
	*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
		Kind: "var", Name: tmpName, Type: resType, Mutable: true, Span: sp,
	})
	lhsRef := &schema.Expr{Kind: "local", Name: tmpName, Type: resType, Span: sp}
	thenBody := append(thenPre, schema.Stmt{
		Kind: "expr",
		Expr: &schema.Expr{Kind: "assign", Op: "=", Type: resType, Left: lhsRef, Right: thenE, Span: sp},
		Span: sp,
	})
	elseBody := append(elsePre, schema.Stmt{
		Kind: "expr",
		Expr: &schema.Expr{Kind: "assign", Op: "=", Type: resType, Left: lhsRef, Right: elseE, Span: sp},
		Span: sp,
	})
	*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
		Kind: "if", Cond: cond, Then: thenBody, Else: elseBody, Span: sp,
	})
	return &schema.Expr{Kind: "local", Name: tmpName, Type: resType, Span: sp}
}

// lowerShortCircuitWithScratch hoists `a && b`, `a || b`, or `a ?? b` when `b` contains `withScratch`
// so `b` only executes when the short-circuit condition evaluates it.
func (c *hirCompiler) lowerShortCircuitWithScratch(be *ast.BinaryExpression, op, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	lhs := c.lowerExpr(be.Left, "", scope)
	rhsPre, rhs := c.lowerExprWithInlineStmts(fb, be.Right, expectedType, scope)

	resType := expectedType
	if resType == "" {
		if op == "??" {
			lNonNull := types.RemoveNullishUnion(lhs.Type)
			if lNonNull == "never" || lNonNull == "" {
				resType = rhs.Type
			} else if lNonNull == rhs.Type {
				resType = rhs.Type
			} else {
				resType = mergeHirUnionTypes(lNonNull, rhs.Type)
			}
		} else if lhs.Type == rhs.Type {
			resType = lhs.Type
		} else {
			resType = mergeHirUnionTypes(lhs.Type, rhs.Type)
		}
	}
	tmpName := fb.freshTemp("scratch_sc")
	*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
		Kind: "var", Name: tmpName, Type: resType, Mutable: true, Expr: lhs, Span: sp,
	})
	tmpRef := &schema.Expr{Kind: "local", Name: tmpName, Type: resType, Span: sp}
	var cond *schema.Expr
	switch op {
	case "&&":
		cond = tmpRef
	case "||":
		cond = &schema.Expr{Kind: "unary", Op: "!", Type: "bool", Left: tmpRef, Span: sp}
	case "??":
		isNull := &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: tmpRef, Right: &schema.Expr{Kind: "null", Type: "null", Span: sp}, Span: sp}
		isUndef := &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: tmpRef, Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Span: sp}
		cond = &schema.Expr{Kind: "binary", Op: "||", Type: "bool", Left: isNull, Right: isUndef, Span: sp}
	}
	thenBody := append(rhsPre, schema.Stmt{
		Kind: "expr",
		Expr: &schema.Expr{Kind: "assign", Op: "=", Type: resType, Left: tmpRef, Right: rhs, Span: sp},
		Span: sp,
	})
	*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
		Kind: "if", Cond: cond, Then: thenBody, Span: sp,
	})
	return &schema.Expr{Kind: "local", Name: tmpName, Type: resType, Span: sp}
}

// lowerWithScratchReturn rewrites `return expr` inside an inline `withScratch` callback body into
// `__scratch_res_N = expr; break __scratch_scope_N;` targeting the active scratch scope.
func (c *hirCompiler) lowerWithScratchReturn(rs *ast.ReturnStatement, scope *hirScope, sp schema.Span) []schema.Stmt {
	fb := scope.fn
	sf := fb.file
	sctx := fb.scratchRetStack[len(fb.scratchRetStack)-1]
	var out []schema.Stmt
	if rs.Expression != nil {
		expT := sctx.resType
		if expT == "void" {
			expT = ""
		}
		pre, ex := c.lowerExprWithInlineStmts(fb, rs.Expression, expT, scope)
		out = append(out, pre...)
		if expT != "" {
			c.checkScalarCompat(expT, ex.Type, sf, rs.Expression)
		}
		if ex.Type != "" && ex.Type != "never" {
			sctx.inferred = append(sctx.inferred, ex.Type)
		}
		if sctx.resVar != "" {
			dstT := sctx.resType
			if dstT == "" {
				dstT = ex.Type
			}
			out = append(out, schema.Stmt{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:  "assign",
					Op:    "=",
					Type:  dstT,
					Left:  &schema.Expr{Kind: "local", Name: sctx.resVar, Type: dstT, Span: sp},
					Right: ex,
					Span:  sp,
				},
				Span: sp,
			})
		}
	}
	out = append(out, emitUsingCleanupsFrom(fb, sctx.usingDepth)...)
	out = append(out, schema.Stmt{Kind: "break", Label: sctx.label, Span: sp})
	return out
}

// tryLowerVecScratchDirectCall lowers prelude direct calls for E1 (`withScratch`) and E2
// (25 pure SIMD math builtins + `byteReader`/`byteWriter`).
func (c *hirCompiler) tryLowerVecScratchDirectCall(cname string, ce *ast.CallExpression, expectedType string, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file
	var argNodes []*ast.Node
	if ce.Arguments != nil {
		argNodes = ce.Arguments.Nodes
	}

	// 1. E1 `withScratch<R>(body: (arena: ScratchArena) => R): R`
	if cname == "withScratch" && len(argNodes) == 1 {
		return c.lowerWithScratchCall(ce, argNodes[0], expectedType, scope, sp), true
	}

	// 2. E2 Binary codec constructors `byteReader` / `byteWriter` / `scratchByteWriter`
	if cname == "byteReader" && len(argNodes) == 1 {
		view := c.lowerExpr(argNodes[0], "ReadScratchSpan<u8>|ReadSpan<u8>", scope)
		c.checkScalarCompat("ReadScratchSpan<u8>|ReadSpan<u8>", view.Type, sf, argNodes[0])
		return &schema.Expr{
			Kind:      "byte_op",
			Op:        "reader_new",
			Type:      "ByteReader",
			OwnerType: view.Type,
			Receiver:  view,
			Span:      sp,
		}, true
	}
	if cname == "byteWriter" && len(argNodes) == 1 {
		view := c.lowerExpr(argNodes[0], "ScratchSpan<u8>|Span<u8>", scope)
		c.checkScalarCompat("ScratchSpan<u8>|Span<u8>", view.Type, sf, argNodes[0])
		return &schema.Expr{
			Kind:      "byte_op",
			Op:        "writer_new",
			Type:      "ByteWriter",
			OwnerType: view.Type,
			Receiver:  view,
			Span:      sp,
		}, true
	}
	if cname == "scratchByteWriter" && len(argNodes) == 1 {
		view := c.lowerExpr(argNodes[0], "ScratchSpan<u8>", scope)
		c.checkScalarCompat("ScratchSpan<u8>", view.Type, sf, argNodes[0])
		return &schema.Expr{
			Kind:      "byte_op",
			Op:        "writer_new",
			Type:      "ByteWriter",
			OwnerType: view.Type,
			Receiver:  view,
			Span:      sp,
		}, true
	}

	// 2b. Fast zero-alloc binary write intrinsics on `ScratchSpan<u8>`
	if opName, valType, ok := scratchWriteIntrinsicSpec(cname); ok && len(argNodes) == 3 {
		spanExpr := c.lowerExpr(argNodes[0], "ScratchSpan<u8>", scope)
		c.checkScalarCompat("ScratchSpan<u8>", spanExpr.Type, sf, argNodes[0])
		offExpr := c.lowerExpr(argNodes[1], "u32", scope)
		c.checkScalarCompat("u32", offExpr.Type, sf, argNodes[1])
		valExpr := c.lowerExpr(argNodes[2], valType, scope)
		c.checkScalarCompat(valType, valExpr.Type, sf, argNodes[2])
		return &schema.Expr{
			Kind:      "scratch_op",
			Op:        opName,
			Type:      "u32",
			OwnerType: "u8",
			Receiver:  spanExpr,
			Args:      []*schema.Expr{offExpr, valExpr},
			Span:      sp,
		}, true
	}

	// 3. E2 Pure SIMD value-plane math constructors & operations (all 25 builtins)
	if res, ok := c.tryLowerVecMathCall(cname, argNodes, scope, sp); ok {
		return res, true
	}

	return nil, false
}

func (c *hirCompiler) lowerWithScratchCall(ce *ast.CallExpression, bodyArg *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	sf := fb.file

	// Explicit type argument `withScratch<R>(...)` overrides contextual expectedType when present.
	retHint := expectedType
	if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
		retHint = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
	}

	unwrapped := bodyArg
	for unwrapped != nil && unwrapped.Kind == ast.KindParenthesizedExpression {
		unwrapped = unwrapped.AsParenthesizedExpression().Expression
	}

	// Inline arrow or function expression: lower directly into enclosing function (ZERO closure / ZERO GC env alloc!).
	if unwrapped != nil && (unwrapped.Kind == ast.KindArrowFunction || unwrapped.Kind == ast.KindFunctionExpression) {
		var params []*ast.Node
		var fnBody *ast.Node
		var explicitRetNode *ast.Node
		if unwrapped.Kind == ast.KindArrowFunction {
			af := unwrapped.AsArrowFunction()
			params = schema.RuntimeParamNodes(af.Parameters)
			fnBody = af.Body
			explicitRetNode = af.Type
		} else {
			fe := unwrapped.AsFunctionExpression()
			params = schema.RuntimeParamNodes(fe.Parameters)
			fnBody = fe.Body
			explicitRetNode = fe.Type
		}
		if explicitRetNode != nil {
			retHint = c.resolveTypeNode(explicitRetNode, fb.typeSubst, 0)
		}

		arenaName := "__scratch_arena"
		var arenaSym *ast.Symbol
		if len(params) >= 1 {
			pd := params[0].AsParameterDeclaration()
			if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
				arenaName = pd.Name().Text()
				arenaSym = c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			}
		}

		bodyScope := newHirScope(scope, fb, false)
		c.declareBinding(bodyScope, arenaSym, arenaName, "ScratchArena", false)

		// Pure expression position where no inlineStmtBuf is active (e.g. `while (withScratch((a) => ...))`):
		if fb.inlineStmtBuf == nil {
			if fnBody != nil && fnBody.Kind != ast.KindBlock {
				bodyExpr := c.lowerExpr(fnBody, retHint, bodyScope)
				retT := retHint
				if retT == "" {
					retT = bodyExpr.Type
				} else if retT != "void" {
					c.checkScalarCompat(retT, bodyExpr.Type, sf, fnBody)
				}
				return &schema.Expr{
					Kind: "scratch_op",
					Op:   "with_scratch_expr",
					Type: retT,
					Name: arenaName,
					Left: bodyExpr,
					Span: sp,
				}
			}
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				"block-bodied 'withScratch' is not supported directly inside a loop condition/update expression; bind its result in a statement or use an expression body", sf, ce.AsNode())
			return &schema.Expr{Kind: "undef", Type: "void", Span: sp}
		}

		fb.scratchScopeSeq++
		seq := fb.scratchScopeSeq
		label := fmt.Sprintf("__scratch_scope_%d", seq)
		resVar := fmt.Sprintf("__scratch_res_%d", seq)

		if fnBody != nil && fnBody.Kind != ast.KindBlock {
			// Inline expression-body `withScratch((arena) => expr)` lowered to `scratch_scope` for uniform zero-GC backend handling.
			preStmts, bodyExpr := c.lowerExprWithInlineStmts(fb, fnBody, retHint, bodyScope)
			retT := retHint
			if retT == "" {
				retT = bodyExpr.Type
			} else if retT != "void" {
				c.checkScalarCompat(retT, bodyExpr.Type, sf, fnBody)
			}
			if retT == "" || retT == "void" {
				scopeBody := append(preStmts, schema.Stmt{Kind: "expr", Expr: bodyExpr, Span: sp})
				*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
					Kind: "scratch_scope", Name: arenaName, Label: label, Type: "void", Body: scopeBody, Span: sp,
				})
				return &schema.Expr{Kind: "undef", Type: "void", Span: sp}
			}
			*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
				Kind: "var", Name: resVar, Type: retT, Mutable: true, Span: sp,
			})
			scopeBody := append(preStmts, schema.Stmt{
				Kind: "expr",
				Expr: &schema.Expr{
					Kind:  "assign",
					Op:    "=",
					Type:  retT,
					Left:  &schema.Expr{Kind: "local", Name: resVar, Type: retT, Span: sp},
					Right: bodyExpr,
					Span:  sp,
				},
				Span: sp,
			})
			*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
				Kind: "scratch_scope", Name: arenaName, Label: label, Type: retT, Body: scopeBody, Span: sp,
			})
			return &schema.Expr{Kind: "local", Name: resVar, Type: retT, Span: sp}
		}

		// Inline block-body `withScratch((arena) => { ... })`
		sctx := &scratchReturnCtx{
			resVar:     resVar,
			resType:    retHint,
			label:      label,
			usingDepth: len(fb.usingFrames),
		}
		if retHint == "void" {
			sctx.resVar = ""
		}

		// Reserve slot for optional result var declaration before `scratch_scope`.
		resVarIdx := -1
		if sctx.resVar != "" {
			resVarIdx = len(*fb.inlineStmtBuf)
			*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
				Kind: "var", Name: resVar, Type: retHint, Mutable: true, Span: sp,
			})
		}

		// Lower block statements with `inlineStmtBuf = nil` so child statements manage their own per-statement buffers.
		savedBuf := fb.inlineStmtBuf
		fb.inlineStmtBuf = nil
		fb.scratchRetStack = append(fb.scratchRetStack, sctx)
		var bodyStmts []schema.Stmt
		if fnBody != nil && fnBody.Kind == ast.KindBlock {
			bodyStmts = c.lowerBlockStmts(fnBody.AsBlock().Statements.Nodes, bodyScope)
		}
		fb.scratchRetStack = fb.scratchRetStack[:len(fb.scratchRetStack)-1]
		fb.inlineStmtBuf = savedBuf

		retT := retHint
		if retT == "" {
			if len(sctx.inferred) == 0 {
				retT = "void"
			} else {
				retT = types.CanonicalUnion(sctx.inferred)
			}
		}

		if retT == "void" {
			if resVarIdx >= 0 {
				// Remove unused result variable declaration if callback returned void.
				buf := *fb.inlineStmtBuf
				*fb.inlineStmtBuf = append(buf[:resVarIdx], buf[resVarIdx+1:]...)
			}
			*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
				Kind: "scratch_scope", Name: arenaName, Label: label, Type: "void", Body: bodyStmts, Span: sp,
			})
			return &schema.Expr{Kind: "undef", Type: "void", Span: sp}
		}

		if resVarIdx >= 0 {
			(*fb.inlineStmtBuf)[resVarIdx].Type = retT
			// Patch any early inferred result assignments whose LHS type was still empty.
			schema.WalkStmts(bodyStmts, nil, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && e.Left.Kind == "local" && e.Left.Name == resVar {
					e.Left.Type = retT
					e.Type = retT
				}
			})
		}
		*fb.inlineStmtBuf = append(*fb.inlineStmtBuf, schema.Stmt{
			Kind: "scratch_scope", Name: arenaName, Label: label, Type: retT, Body: bodyStmts, Span: sp,
		})
		return &schema.Expr{Kind: "local", Name: resVar, Type: retT, Span: sp}
	}

	// Non-inline function reference `withScratch(helperFn)`:
	if unwrapped != nil && unwrapped.Kind == ast.KindIdentifier {
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(unwrapped))
		if sym != nil {
			if hf, ok := c.fnBySym[sym]; ok && hf != nil && len(hf.Captures) == 0 {
				fb.directCalls[hf.ID] = true
				retT := c.ensureFunctionReturnType(hf)
				if retT == "" {
					retT = retHint
				}
				if retT == "" {
					retT = "void"
				}
				if len(hf.Params) >= 1 {
					c.checkScalarCompat("ScratchArena", hf.Params[0].Type, sf, bodyArg)
				}
				return &schema.Expr{
					Kind:   "scratch_op",
					Op:     "with_scratch_call",
					Type:   retT,
					Name:   hf.Name,
					Target: hf.ID,
					Span:   sp,
				}
			}
		}
	}

	fnExpr := c.lowerExpr(bodyArg, "", scope)
	retT := retHint
	if _, fnRet, ok := types.ParseFnSigType(fnExpr.Type); ok && fnRet != "" {
		retT = fnRet
	}
	if retT == "" {
		retT = "void"
	}
	fb.effects["indirect_call"] = true
	return &schema.Expr{
		Kind:     "scratch_op",
		Op:       "with_scratch_call",
		Type:     retT,
		Receiver: fnExpr,
		Span:     sp,
	}
}

func isPolyVecKind(t string) bool {
	return t == "Vec2f" || t == "Vec3f" || t == "Vec4f"
}

func scratchWriteIntrinsicSpec(cname string) (opName string, valType string, ok bool) {
	switch cname {
	case "scratchWriteU8":
		return "write_u8", "u8", true
	case "scratchWriteU16LE":
		return "write_u16_le", "u16", true
	case "scratchWriteU32LE":
		return "write_u32_le", "u32", true
	case "scratchWriteU64LE":
		return "write_u64_le", "u64", true
	case "scratchWriteF32LE":
		return "write_f32_le", "f32", true
	case "scratchWriteF64LE":
		return "write_f64_le", "f64", true
	case "scratchWriteUtf8":
		return "write_utf8", "string", true
	default:
		return "", "", false
	}
}

func (c *hirCompiler) tryLowerVecMathCall(cname string, argNodes []*ast.Node, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	sf := scope.fn.file
	lowerFixed := func(expected []string, owner, retT string) *schema.Expr {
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
		return &schema.Expr{
			Kind:      "vec_op",
			Op:        cname,
			Type:      retT,
			OwnerType: owner,
			Args:      args,
			Span:      sp,
		}
	}

	switch cname {
	// Fixed-signature constructors & ops
	case "vec2f":
		return lowerFixed([]string{"f32", "f32"}, "Vec2f", "Vec2f"), true
	case "vec3f":
		return lowerFixed([]string{"f32", "f32", "f32"}, "Vec3f", "Vec3f"), true
	case "vec4f":
		return lowerFixed([]string{"f32", "f32", "f32", "f32"}, "Vec4f", "Vec4f"), true
	case "quatfIdentity":
		return lowerFixed(nil, "Quatf", "Quatf"), true
	case "quatfFromAxisAngle":
		return lowerFixed([]string{"Vec3f", "f32"}, "Quatf", "Quatf"), true
	case "mat4fIdentity":
		return lowerFixed(nil, "Mat4f", "Mat4f"), true
	case "mat4fPerspective":
		return lowerFixed([]string{"f32", "f32", "f32", "f32"}, "Mat4f", "Mat4f"), true
	case "mat4fTRS":
		return lowerFixed([]string{"Vec3f", "Quatf", "Vec3f"}, "Mat4f", "Mat4f"), true
	case "vecCross":
		return lowerFixed([]string{"Vec3f", "Vec3f"}, "Vec3f", "Vec3f"), true
	case "quatMul":
		return lowerFixed([]string{"Quatf", "Quatf"}, "Quatf", "Quatf"), true
	case "quatSlerp":
		return lowerFixed([]string{"Quatf", "Quatf", "f32"}, "Quatf", "Quatf"), true
	case "quatRotateVec3":
		return lowerFixed([]string{"Quatf", "Vec3f"}, "Quatf", "Vec3f"), true
	case "mat4Mul":
		return lowerFixed([]string{"Mat4f", "Mat4f"}, "Mat4f", "Mat4f"), true
	case "mat4Transpose":
		return lowerFixed([]string{"Mat4f"}, "Mat4f", "Mat4f"), true
	case "mat4TransformVec4":
		return lowerFixed([]string{"Mat4f", "Vec4f"}, "Mat4f", "Vec4f"), true

	// Polymorphic vector ops `<V extends Vec2f | Vec3f | Vec4f>`
	case "vecAdd", "vecSub", "vecMul", "vecDot", "vecScale", "vecLength", "vecLengthSq", "vecNormalize", "vecLerp", "vecClamp":
		if len(argNodes) == 0 {
			return &schema.Expr{Kind: "vec_op", Op: cname, Type: "f32", Span: sp}, true
		}
		a0 := c.lowerExpr(argNodes[0], "", scope)
		vecKind := a0.Type
		if !isPolyVecKind(vecKind) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("'%s' requires Vec2f, Vec3f, or Vec4f operand, got '%s'", cname, vecKind), sf, argNodes[0])
			vecKind = "Vec3f"
		}
		args := []*schema.Expr{a0}
		retT := vecKind
		switch cname {
		case "vecAdd", "vecSub", "vecMul":
			if len(argNodes) >= 2 {
				a1 := c.lowerExpr(argNodes[1], vecKind, scope)
				c.checkScalarCompat(vecKind, a1.Type, sf, argNodes[1])
				args = append(args, a1)
			}
		case "vecDot":
			retT = "f32"
			if len(argNodes) >= 2 {
				a1 := c.lowerExpr(argNodes[1], vecKind, scope)
				c.checkScalarCompat(vecKind, a1.Type, sf, argNodes[1])
				args = append(args, a1)
			}
		case "vecScale":
			if len(argNodes) >= 2 {
				a1 := c.lowerExpr(argNodes[1], "f32", scope)
				c.checkScalarCompat("f32", a1.Type, sf, argNodes[1])
				args = append(args, a1)
			}
		case "vecLength", "vecLengthSq":
			retT = "f32"
		case "vecNormalize":
		case "vecLerp":
			if len(argNodes) >= 2 {
				a1 := c.lowerExpr(argNodes[1], vecKind, scope)
				c.checkScalarCompat(vecKind, a1.Type, sf, argNodes[1])
				args = append(args, a1)
			}
			if len(argNodes) >= 3 {
				a2 := c.lowerExpr(argNodes[2], "f32", scope)
				c.checkScalarCompat("f32", a2.Type, sf, argNodes[2])
				args = append(args, a2)
			}
		case "vecClamp":
			if len(argNodes) >= 2 {
				a1 := c.lowerExpr(argNodes[1], vecKind, scope)
				c.checkScalarCompat(vecKind, a1.Type, sf, argNodes[1])
				args = append(args, a1)
			}
			if len(argNodes) >= 3 {
				a2 := c.lowerExpr(argNodes[2], vecKind, scope)
				c.checkScalarCompat(vecKind, a2.Type, sf, argNodes[2])
				args = append(args, a2)
			}
		}
		return &schema.Expr{
			Kind:      "vec_op",
			Op:        cname,
			Type:      retT,
			OwnerType: vecKind,
			Args:      args,
			Span:      sp,
		}, true
	}
	return nil, false
}

// tryLowerVecScratchMethodCall lowers methods on `ScratchArena`, `ByteReader`, and `ByteWriter`.
func (c *hirCompiler) tryLowerVecScratchMethodCall(baseType, mname string, recv *schema.Expr, ce *ast.CallExpression, isOpt bool, scope *hirScope, sp schema.Span) (*schema.Expr, bool) {
	fb := scope.fn
	sf := fb.file
	var argNodes []*ast.Node
	if ce.Arguments != nil {
		argNodes = ce.Arguments.Nodes
	}

	if baseType == "ScratchArena" {
		switch mname {
		case "allocSpan":
			elemT := "unknown"
			if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
				elemT = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
			} else if ct := c.check.GetTypeAtLocation(ce.AsNode()); ct != nil {
				if el, _, ok := types.IsDirectScratchSpanType(c.resolveCheckerType(ct, fb.checkerSubst, 0)); ok {
					elemT = el
				}
			}
			var args []*schema.Expr
			if len(argNodes) >= 1 {
				lenExpr := c.lowerExpr(argNodes[0], "u32", scope)
				c.checkScalarCompat("u32", lenExpr.Type, sf, argNodes[0])
				args = []*schema.Expr{lenExpr}
			}
			retT := "ScratchSpan<" + elemT + ">"
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{
				Kind:      "scratch_op",
				Op:        "alloc_span",
				Type:      retT,
				OwnerType: elemT,
				Receiver:  recv,
				Args:      args,
				Optional:  isOpt,
				Span:      sp,
			}, true
		case "allocReadSpan":
			elemT := ""
			if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
				elemT = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
			}
			var srcExpr *schema.Expr
			if len(argNodes) >= 1 {
				ctxExp := ""
				if elemT != "" && elemT != "unknown" {
					ctxExp = fmt.Sprintf("ReadScratchSpan<%s>|ReadSpan<%s>|ReadonlyArray<%s>", elemT, elemT, elemT)
				}
				srcExpr = c.lowerExpr(argNodes[0], ctxExp, scope)
			}
			srcElem := ""
			if srcExpr != nil {
				if el, ok := types.ExtractIndexableElem(srcExpr.Type); ok {
					srcElem = el
				}
			}
			if elemT == "" {
				elemT = srcElem
			}
			if elemT == "" {
				if ct := c.check.GetTypeAtLocation(ce.AsNode()); ct != nil {
					if el, _, ok := types.IsDirectScratchSpanType(c.resolveCheckerType(ct, fb.checkerSubst, 0)); ok {
						elemT = el
					}
				}
			}
			if elemT == "" {
				elemT = "unknown"
			}
			if srcExpr != nil && srcElem != "" && elemT != "unknown" {
				c.checkScalarCompat(elemT, srcElem, sf, argNodes[0])
			} else if srcExpr != nil && srcElem == "" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("allocReadSpan source must be a ReadSpan, ReadScratchSpan, or array, got '%s'", srcExpr.Type), sf, argNodes[0])
			}
			var args []*schema.Expr
			if srcExpr != nil {
				args = []*schema.Expr{srcExpr}
			}
			retT := "ReadScratchSpan<" + elemT + ">"
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{
				Kind:      "scratch_op",
				Op:        "alloc_read_span",
				Type:      retT,
				OwnerType: elemT,
				Receiver:  recv,
				Args:      args,
				Optional:  isOpt,
				Span:      sp,
			}, true
		}
		return nil, false
	}

	if prelude.IsByteViewType(baseType) {
		paramTypes, retT, ok := compat.ResolveVecOrBinaryBuiltinMethod(baseType, mname)
		if !ok {
			return nil, false
		}
		args := make([]*schema.Expr, 0, len(argNodes))
		for i, an := range argNodes {
			exp := ""
			if i < len(paramTypes) {
				exp = paramTypes[i]
			}
			ae := c.lowerExpr(an, exp, scope)
			if exp != "" {
				c.checkScalarCompat(exp, ae.Type, sf, an)
			}
			args = append(args, ae)
		}
		if isOpt {
			retT = types.AddUndefinedUnion(retT)
		}
		return &schema.Expr{
			Kind:      "byte_op",
			Op:        mname,
			Type:      retT,
			OwnerType: baseType,
			Receiver:  recv,
			Args:      args,
			Optional:  isOpt,
			Span:      sp,
		}, true
	}

	return nil, false
}

// tryLowerVecScratchPropAccess lowers field accesses on `Vec2f..Mat4f` and `ByteReader`/`ByteWriter`.
func (c *hirCompiler) tryLowerVecScratchPropAccess(baseType, prop string, recv *schema.Expr, optional bool, sp schema.Span) (*schema.Expr, bool) {
	wrapOpt := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	if prelude.IsByteViewType(baseType) && (prop == "offset" || prop == "remaining") {
		return &schema.Expr{
			Kind:      "byte_op",
			Op:        prop,
			Type:      wrapOpt("u32"),
			OwnerType: baseType,
			Receiver:  recv,
			Optional:  optional,
			Span:      sp,
		}, true
	}
	if types.IsVecMathType(baseType) {
		fType, fIdx, ok := vecMathFieldIndex(baseType, prop)
		if !ok {
			return nil, false
		}
		kind := "prop_get"
		if optional {
			kind = "opt_prop"
		}
		return &schema.Expr{
			Kind:       kind,
			Type:       wrapOpt(fType),
			Name:       prop,
			OwnerType:  baseType,
			FieldIndex: fIdx,
			Receiver:   recv,
			Optional:   optional,
			Span:       sp,
		}, true
	}
	return nil, false
}

func vecMathFieldIndex(vecType, prop string) (string, int, bool) {
	switch vecType {
	case "Vec2f":
		switch prop {
		case "x":
			return "f32", 0, true
		case "y":
			return "f32", 1, true
		}
	case "Vec3f":
		switch prop {
		case "x":
			return "f32", 0, true
		case "y":
			return "f32", 1, true
		case "z":
			return "f32", 2, true
		}
	case "Vec4f", "Quatf":
		switch prop {
		case "x":
			return "f32", 0, true
		case "y":
			return "f32", 1, true
		case "z":
			return "f32", 2, true
		case "w":
			return "f32", 3, true
		}
	case "Mat4f":
		switch prop {
		case "c0":
			return "Vec4f", 0, true
		case "c1":
			return "Vec4f", 1, true
		case "c2":
			return "Vec4f", 2, true
		case "c3":
			return "Vec4f", 3, true
		}
	}
	return "", -1, false
}

// inferVecScratchDirectCallType infers canonical HIR return types for E1/E2 direct builtin calls without side effects.
func (c *hirCompiler) inferVecScratchDirectCallType(cname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	fb := scope.fn
	var argNodes []*ast.Node
	if ce.Arguments != nil {
		argNodes = ce.Arguments.Nodes
	}
	switch cname {
	case "withScratch":
		if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
			return c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0), true
		}
		if len(argNodes) == 1 {
			arg := argNodes[0]
			for arg != nil && arg.Kind == ast.KindParenthesizedExpression {
				arg = arg.AsParenthesizedExpression().Expression
			}
			if arg != nil && (arg.Kind == ast.KindArrowFunction || arg.Kind == ast.KindFunctionExpression) {
				var params []*ast.Node
				var body *ast.Node
				var retNode *ast.Node
				if arg.Kind == ast.KindArrowFunction {
					af := arg.AsArrowFunction()
					params = schema.RuntimeParamNodes(af.Parameters)
					body = af.Body
					retNode = af.Type
				} else {
					fe := arg.AsFunctionExpression()
					params = schema.RuntimeParamNodes(fe.Parameters)
					body = fe.Body
					retNode = fe.Type
				}
				if retNode != nil {
					return c.resolveTypeNode(retNode, fb.typeSubst, 0), true
				}
				subScope := newHirScope(scope, fb, false)
				if len(params) >= 1 {
					pd := params[0].AsParameterDeclaration()
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						subScope.declare(sym, pd.Name().Text(), "ScratchArena", false)
					}
				}
				if body != nil && body.Kind != ast.KindBlock {
					return c.inferExprHirType(body, subScope), true
				}
				if body != nil && body.Kind == ast.KindBlock {
					return c.inferBlockReturnTypePure(body.AsBlock().Statements.Nodes, subScope), true
				}
			}
			if arg != nil {
				fnT := c.inferExprHirType(arg, scope)
				if _, retT, ok := types.ParseFnSigType(fnT); ok && retT != "" {
					return retT, true
				}
			}
		}
		return "void", true
	case "byteReader":
		return "ByteReader", true
	case "byteWriter", "scratchByteWriter":
		return "ByteWriter", true
	case "scratchWriteU8", "scratchWriteU16LE", "scratchWriteU32LE", "scratchWriteU64LE", "scratchWriteF32LE", "scratchWriteF64LE", "scratchWriteUtf8":
		return "u32", true
	case "vec2f":
		return "Vec2f", true
	case "vec3f", "vecCross", "quatRotateVec3":
		return "Vec3f", true
	case "vec4f", "mat4TransformVec4":
		return "Vec4f", true
	case "quatfIdentity", "quatfFromAxisAngle", "quatMul", "quatSlerp":
		return "Quatf", true
	case "mat4fIdentity", "mat4fPerspective", "mat4fTRS", "mat4Mul", "mat4Transpose":
		return "Mat4f", true
	case "vecDot", "vecLength", "vecLengthSq":
		return "f32", true
	case "vecAdd", "vecSub", "vecMul", "vecScale", "vecNormalize", "vecLerp", "vecClamp":
		if len(argNodes) >= 1 {
			if vt := c.inferExprHirType(argNodes[0], scope); isPolyVecKind(vt) {
				return vt, true
			}
		}
		return "Vec3f", true
	}
	return "", false
}

// inferBlockReturnTypePure infers the canonical HIR return type of a block body side-effect-freely
// (used for unannotated `withScratch((arena) => { ... return expr; })` inference).
func (c *hirCompiler) inferBlockReturnTypePure(stmts []*ast.Node, scope *hirScope) string {
	var rets []string
	var walkStmts func(nodes []*ast.Node, sc *hirScope)
	walkStmts = func(nodes []*ast.Node, sc *hirScope) {
		for _, st := range nodes {
			if st == nil {
				continue
			}
			switch st.Kind {
			case ast.KindVariableStatement:
				vdl := st.AsVariableStatement().DeclarationList.AsVariableDeclarationList()
				for _, d := range vdl.Declarations.Nodes {
					vd := d.AsVariableDeclaration()
					if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
						t := ""
						if vd.Type != nil {
							t = c.resolveTypeNode(vd.Type, sc.fn.typeSubst, 0)
						} else if vd.Initializer != nil {
							t = c.inferExprHirType(vd.Initializer, sc)
						}
						if t == "" {
							t = "unknown"
						}
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name()))
						sc.declare(sym, vd.Name().Text(), t, true)
					}
				}
			case ast.KindReturnStatement:
				rs := st.AsReturnStatement()
				if rs.Expression != nil {
					rt := c.inferExprHirType(rs.Expression, sc)
					if rt != "" && rt != "never" {
						rets = append(rets, rt)
					}
				}
			case ast.KindBlock:
				walkStmts(st.AsBlock().Statements.Nodes, newHirScope(sc, sc.fn, false))
			case ast.KindIfStatement:
				ifs := st.AsIfStatement()
				walkStmts([]*ast.Node{ifs.ThenStatement}, newHirScope(sc, sc.fn, false))
				if ifs.ElseStatement != nil {
					walkStmts([]*ast.Node{ifs.ElseStatement}, newHirScope(sc, sc.fn, false))
				}
			case ast.KindWhileStatement:
				walkStmts([]*ast.Node{st.AsWhileStatement().Statement}, newHirScope(sc, sc.fn, false))
			case ast.KindDoStatement:
				walkStmts([]*ast.Node{st.AsDoStatement().Statement}, newHirScope(sc, sc.fn, false))
			case ast.KindForStatement:
				fs := st.AsForStatement()
				loopSc := newHirScope(sc, sc.fn, false)
				walkStmts([]*ast.Node{fs.Statement}, loopSc)
			case ast.KindForOfStatement:
				walkStmts([]*ast.Node{st.AsForInOrOfStatement().Statement}, newHirScope(sc, sc.fn, false))
			case ast.KindSwitchStatement:
				sw := st.AsSwitchStatement()
				if sw.CaseBlock != nil {
					for _, cl := range sw.CaseBlock.AsCaseBlock().Clauses.Nodes {
						walkStmts(cl.AsCaseOrDefaultClause().Statements.Nodes, newHirScope(sc, sc.fn, false))
					}
				}
			case ast.KindTryStatement:
				ts := st.AsTryStatement()
				if ts.TryBlock != nil {
					walkStmts(ts.TryBlock.AsBlock().Statements.Nodes, newHirScope(sc, sc.fn, false))
				}
				if ts.CatchClause != nil && ts.CatchClause.AsCatchClause().Block != nil {
					walkStmts(ts.CatchClause.AsCatchClause().Block.AsBlock().Statements.Nodes, newHirScope(sc, sc.fn, false))
				}
				if ts.FinallyBlock != nil {
					walkStmts(ts.FinallyBlock.AsBlock().Statements.Nodes, newHirScope(sc, sc.fn, false))
				}
			case ast.KindLabeledStatement:
				walkStmts([]*ast.Node{st.AsLabeledStatement().Statement}, sc)
			}
		}
	}
	walkStmts(stmts, scope)
	if len(rets) == 0 {
		return "void"
	}
	return types.CanonicalUnion(rets)
}

// inferVecScratchMethodCallType infers canonical HIR return types for `ScratchArena`, `ByteReader`, and `ByteWriter` method calls.
func (c *hirCompiler) inferVecScratchMethodCallType(baseType, mname string, ce *ast.CallExpression, scope *hirScope) (string, bool) {
	fb := scope.fn
	if baseType == "ScratchArena" {
		switch mname {
		case "allocSpan":
			if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
				return "ScratchSpan<" + c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0) + ">", true
			}
			return "ScratchSpan<unknown>", true
		case "allocReadSpan":
			if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) == 1 {
				return "ReadScratchSpan<" + c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0) + ">", true
			}
			if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 {
				srcT := c.inferExprHirType(ce.Arguments.Nodes[0], scope)
				if el, ok := types.ExtractIndexableElem(srcT); ok && el != "" {
					return "ReadScratchSpan<" + el + ">", true
				}
			}
			return "ReadScratchSpan<unknown>", true
		}
		return "", false
	}
	if prelude.IsByteViewType(baseType) {
		if _, retT, ok := compat.ResolveVecOrBinaryBuiltinMethod(baseType, mname); ok {
			return retT, true
		}
	}
	return "", false
}

// inferVecScratchPropType infers canonical HIR field types for `Vec2f..Mat4f` and `ByteReader`/`ByteWriter`.
func inferVecScratchPropType(baseType, pname string) (string, bool) {
	if ty, _, ok := compat.ResolveVecOrBinaryBuiltinField(baseType, pname); ok {
		return ty, true
	}
	return "", false
}
