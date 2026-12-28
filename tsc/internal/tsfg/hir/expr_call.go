// SPDX-License-Identifier: Apache-2.0
// Direct, method, intrinsic, and builtin call expression lowering.
package hir

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) lowerCallExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	return c.lowerCallExprWithRecv(node, expectedType, scope, sp, nil, false)
}

func (c *hirCompiler) lowerCallExprWithRecv(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span, recvOverride *schema.Expr, outerChainGuarded bool) *schema.Expr {
	ce := node.AsCallExpression()
	fb := scope.fn
	optional := ce.QuestionDotToken != nil

	// 1. `super(...)` constructor call
	if recvOverride == nil && ce.Expression.Kind == ast.KindSuperKeyword {
		baseID := ""
		baseCtorID := ""
		if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
			if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
				baseID = baseTD.ID
				baseCtorID = baseTD.ConstructorID
			}
		}
		if baseCtorID != "" {
			fb.directCalls[baseCtorID] = true
		}
		baseFn := c.fnByID[baseCtorID]
		args := append([]*schema.Expr{{Kind: "this", Type: fb.ownerClass, Span: sp}}, c.lowerCallArgs(ce.Arguments, baseFn, 1, scope, sp)...)
		return &schema.Expr{Kind: "super_ctor", Type: baseID, Target: baseCtorID, Args: args, Span: sp}
	}

	// 1b. Dynamic `import(...)` (already diagnosed with r01-forbid-dynamic-import / r01-forbid-js-import)
	if recvOverride == nil && ce.Expression.Kind == ast.KindImportKeyword {
		return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
	}

	// 1c. Calls targeting already-diagnosed prohibited or unsupported JS stdlib globals:
	// short-circuit to `never` so callers do not emit cascading r01-d-scalar-type noise.
	if recvOverride == nil && c.isDiagnosedProhibitedOrUnsupportedCallee(ce.Expression) {
		return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
	}

	// 2. Direct builtin calls (`readSpan`, `mutSpan`, `stringView`, `stringViewLossy`, `stringFromUtf8`, `toI8..u64BitsToF64`, `checked_*_from_*`, `wrap_*_from_*`, `reinterpret_*_from_*`, `gpuGlobalInvocationId*`, `isNaN`, `isFinite`)
	if recvOverride == nil && ce.Expression.Kind == ast.KindIdentifier && !optional && c.isPreludeBuiltin(ce.Expression) {
		cname := ce.Expression.Text()
		if conv, ok := prelude.ConversionFuncs[cname]; ok && ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
			argNode := ce.Arguments.Nodes[0]
			srcHint := conv.Source
			wideIntTarget := conv.Target == "i64" || conv.Target == "u64" || conv.Target == "isize" || conv.Target == "usize" || conv.Target == "u32"
			if srcHint == "" && (conv.Kind == "wrap" || (conv.Kind == "checked" && wideIntTarget)) {
				// Allow wide untyped integer literals (`wrapI64(5000000000)`, `wrapI8(+5000000000)`, `toI64(5000000000)`)
				// while keeping float tokens (`1.5`, `1.0`, `1e2`) typed as f64.
				unwrapped := argNode
				neg := false
				for unwrapped != nil {
					if unwrapped.Kind == ast.KindParenthesizedExpression {
						unwrapped = unwrapped.AsParenthesizedExpression().Expression
						continue
					}
					if unwrapped.Kind == ast.KindPrefixUnaryExpression {
						pue := unwrapped.AsPrefixUnaryExpression()
						if (pue.Operator == ast.KindMinusToken || pue.Operator == ast.KindPlusToken) && pue.Operand != nil {
							if pue.Operator == ast.KindMinusToken {
								neg = !neg
							}
							unwrapped = pue.Operand
							continue
						}
					}
					break
				}
				if unwrapped != nil && unwrapped.Kind == ast.KindNumericLiteral {
					rawTok := schema.TrimmedNodeText(fb.file, unwrapped)
					if rawTok == "" {
						rawTok = unwrapped.Text()
					}
					isFloatTok := strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
					if !isFloatTok {
						if val, okInt := compat.ParseExactIntLiteral(rawTok, neg); okInt && !compat.CheckIntLiteralInRange(val, "i32") {
							if conv.Target == "u32" && compat.CheckIntLiteralInRange(val, "u32") {
								srcHint = "u32"
							} else if compat.CheckIntLiteralInRange(val, "i64") {
								srcHint = "i64"
							} else if compat.CheckIntLiteralInRange(val, "u64") {
								srcHint = "u64"
							}
						}
					}
				}
			}
			arg := c.lowerExpr(argNode, srcHint, scope)
			if conv.Source != "" && arg.Type != conv.Source {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("%s requires source scalar '%s', got '%s'", cname, conv.Source, arg.Type), fb.file, argNode)
			} else if conv.Kind == "wrap" && conv.Source == "" {
				if _, isInt := prelude.IntScalars[arg.Type]; !isInt {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("%s requires an integer source scalar, got '%s'", cname, arg.Type), fb.file, argNode)
				}
			}
			return &schema.Expr{Kind: "convert", Type: conv.Target, ConvKind: conv.Kind, Left: arg, Span: sp}
		}
		if res, ok := c.tryLowerVecScratchDirectCall(cname, ce, expectedType, scope, sp); ok {
			return res
		}
		if res, ok := c.tryLowerEcsGpuV2DirectCall(cname, ce, expectedType, scope, sp); ok {
			return res
		}
		if res, ok := c.tryLowerGpuV3DirectCall(cname, ce, scope, sp); ok {
			return res
		}
		if res, ok := c.tryLowerP0P1DirectCall(cname, ce, scope, sp); ok {
			return res
		}
		if res, ok := c.tryLowerP4DirectCall(cname, ce, expectedType, scope, sp); ok {
			return res
		}
		switch cname {
		case "readSpan", "mutSpan":
			if ce.Arguments != nil && len(ce.Arguments.Nodes) == 3 {
				owner := c.lowerExpr(ce.Arguments.Nodes[0], "", scope)
				start := c.lowerExpr(ce.Arguments.Nodes[1], "u32", scope)
				length := c.lowerExpr(ce.Arguments.Nodes[2], "u32", scope)
				c.checkScalarCompat("u32", start.Type, fb.file, ce.Arguments.Nodes[1])
				c.checkScalarCompat("u32", length.Type, fb.file, ce.Arguments.Nodes[2])
				elems, anyRO, allArrays := types.ParseSpanOwnerArrayType(owner.Type)
				if cname == "mutSpan" && anyRO {
					c.addError("r01-span-readonly", "r01-spans", "types",
						fmt.Sprintf("cannot create mutable Span from read-only array '%s'", owner.Type), fb.file, ce.Arguments.Nodes[0])
				}
				if !allArrays || len(elems) == 0 {
					c.addError("r01-d-scalar-type", "r01-spans", "types",
						fmt.Sprintf("%s requires an Array or ReadonlyArray owner, got '%s'", cname, owner.Type), fb.file, ce.Arguments.Nodes[0])
				} else if len(elems) > 1 {
					incompatibleLayout := cname == "mutSpan"
					if !incompatibleLayout {
						for _, el := range elems {
							if !c.isUniformManagedSpanElem(el) {
								incompatibleLayout = true
								break
							}
						}
					}
					if incompatibleLayout {
						c.addError("r01-d-scalar-type", "r01-spans", "types",
							fmt.Sprintf("%s cannot borrow union container '%s' with incompatible element layouts", cname, owner.Type), fb.file, ce.Arguments.Nodes[0])
					}
				}
				elem := "unknown"
				if len(elems) == 1 {
					elem = elems[0]
				} else if len(elems) > 1 {
					elem = types.CanonicalUnion(elems)
				}
				kind := "read_span"
				wrapper := "ReadSpan"
				if cname == "mutSpan" {
					kind = "mut_span"
					wrapper = "Span"
				}
				return &schema.Expr{Kind: kind, Type: wrapper + "<" + elem + ">", Receiver: owner, Args: []*schema.Expr{start, length}, Span: sp}
			}
		case "stringView", "stringViewLossy":
			if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
				arg := c.lowerExpr(ce.Arguments.Nodes[0], "string", scope)
				op := "from_string_strict"
				if cname == "stringViewLossy" {
					op = "from_string_lossy"
					fb.effects["alloc"] = true
				}
				return &schema.Expr{Kind: "string_view", Op: op, Type: "StringView", Left: arg, Span: sp}
			}
		case "stringFromUtf8", "stringViewToString":
			if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
				fb.effects["alloc"] = true
				arg := c.lowerExpr(ce.Arguments.Nodes[0], "StringView", scope)
				return &schema.Expr{Kind: "string_view", Op: "to_string", Type: "string", Left: arg, Span: sp}
			}
		case "gpuGlobalInvocationIdX", "gpuGlobalInvocationIdY", "gpuGlobalInvocationIdZ":
			return &schema.Expr{Kind: "gpu_builtin", Op: cname, Type: "u32", Span: sp}
		case "isNaN":
			if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
				arg := c.lowerExpr(ce.Arguments.Nodes[0], "f64", scope)
				c.checkScalarCompat("f64", arg.Type, fb.file, ce.Arguments.Nodes[0])
				return &schema.Expr{Kind: "math_op", Op: "isNaN", Type: "bool", Args: []*schema.Expr{arg}, Span: sp}
			}
		case "isFinite":
			if ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
				arg := c.lowerExpr(ce.Arguments.Nodes[0], "f64", scope)
				c.checkScalarCompat("f64", arg.Type, fb.file, ce.Arguments.Nodes[0])
				return &schema.Expr{Kind: "math_op", Op: "isFinite", Type: "bool", Args: []*schema.Expr{arg}, Span: sp}
			}
		case "assertNever":
			if ce.Arguments != nil && (len(ce.Arguments.Nodes) == 1 || len(ce.Arguments.Nodes) == 2) {
				valArg := c.lowerExpr(ce.Arguments.Nodes[0], "never", scope)
				args := []*schema.Expr{valArg}
				if len(ce.Arguments.Nodes) == 2 {
					msgArg := c.lowerExpr(ce.Arguments.Nodes[1], "string", scope)
					c.checkScalarCompat("string|undefined", msgArg.Type, fb.file, ce.Arguments.Nodes[1])
					args = append(args, msgArg)
				}
				return &schema.Expr{
					Kind:   "call",
					Type:   "never",
					Name:   "assertNever",
					Target: "builtin:assertNever",
					Args:   args,
					Span:   sp,
				}
			}
		}
	}

	// 3. Property / Method calls (`Math.*`, `Number.*`, `console.*`, `super.method()`, `str.*`, `arr.*`, `map.*`, `set.*`, `sv.byteAt()`, class/interface methods, static methods, namespace functions)
	calleeNode := ce.Expression
	unwrappedNonNull := false
	for calleeNode != nil && (calleeNode.Kind == ast.KindNonNullExpression || calleeNode.Kind == ast.KindParenthesizedExpression) {
		if calleeNode.Kind == ast.KindNonNullExpression {
			unwrappedNonNull = true
			calleeNode = calleeNode.AsNonNullExpression().Expression
		} else {
			calleeNode = calleeNode.AsParenthesizedExpression().Expression
		}
	}
	if calleeNode != nil && calleeNode.Kind == ast.KindPropertyAccessExpression {
		pa := calleeNode.AsPropertyAccessExpression()
		mname := c.propAccessMemberName(pa.Name())
		mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))

		if recvOverride == nil {
			// 3a. `super.method(...)` (including generic base methods & inside arrow closures capturing outer `this`!)
			if pa.Expression.Kind == ast.KindSuperKeyword {
				if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
					if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
						c.ensureTypePopulated(baseTD)
						var recvExpr *schema.Expr
						if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
							recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
						} else {
							recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
						}
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration {
							md := mSym.ValueDeclaration.AsMethodDeclaration()
							if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
								declOwnerTD := baseTD
								for cur := baseTD; cur != nil; {
									if c.classDeclByTypeID[cur.ID] == mSym.ValueDeclaration.Parent {
										declOwnerTD = cur
										break
									}
									if cur.BaseClass == "" {
										break
									}
									cur = c.typeByID[cur.BaseClass]
								}
								strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, mSym.ValueDeclaration, declOwnerTD, expectedType, scope)
								fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, declOwnerTD, strArgs, chSubst)
								fb.directCalls[fnID] = true
								if strings.HasPrefix(fnID, "extern:") {
									fb.effects["host_call"] = true
								}
								mfn := c.fnByID[fnID]
								args := c.lowerCallArgs(ce.Arguments, mfn, 1, scope, sp)
								retT := "void"
								if mfn != nil {
									retT = c.ensureFunctionReturnType(mfn)
								}
								return &schema.Expr{
									Kind: "super_method", Type: retT, Name: mname, Target: fnID,
									OwnerType: baseTD.ID, Receiver: recvExpr, Args: args, Span: sp,
								}
							}
						}
						if mslot := c.findMethod(baseTD, mname, "method"); mslot != nil {
							fb.directCalls[mslot.FunctionID] = true
							if strings.HasPrefix(mslot.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
							mfn := c.fnByID[mslot.FunctionID]
							args := c.lowerCallArgs(ce.Arguments, mfn, 1, scope, sp)
							retT := "void"
							if mfn != nil {
								retT = c.ensureFunctionReturnType(mfn)
							}
							return &schema.Expr{
								Kind: "super_method", Type: retT, Name: mname, Target: mslot.FunctionID,
								OwnerType: baseTD.ID, Receiver: recvExpr,
								Args: args, Span: sp,
							}
						}
					}
				}
			}

			// 3b. Builtin global namespaces: `Math.*`, `Number.*`, `console.*` (ONLY when not lexically shadowed!)
			if pa.Expression.Kind == ast.KindIdentifier {
				baseName := pa.Expression.Text()
				baseSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Expression))
				if b, _ := scope.lookup(baseSym, baseName); b == nil && c.isPreludeBuiltin(pa.Expression) {
					switch baseName {
					case "Math":
						argExpected := "f64"
						retT := "f64"
						if mname == "imul" || mname == "clz32" {
							argExpected = "i32"
							retT = "i32"
						} else if mname == "fround" {
							retT = "f32"
						}
						var args []*schema.Expr
						if ce.Arguments != nil {
							for _, a := range ce.Arguments.Nodes {
								if a.Kind == ast.KindSpreadElement {
									ae := c.lowerExpr(a, "", scope)
									for _, se := range spreadElemTypes(ae.Type) {
										c.checkScalarCompat(argExpected, se, fb.file, a)
									}
									args = append(args, ae)
									continue
								}
								ae := c.lowerExpr(a, argExpected, scope)
								c.checkScalarCompat(argExpected, ae.Type, fb.file, a)
								args = append(args, ae)
							}
						}
						return &schema.Expr{Kind: "math_op", Op: mname, Type: retT, Args: args, Span: sp}
					case "Number":
						switch mname {
						case "isNaN", "isFinite", "isInteger":
						default:
							c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
								fmt.Sprintf("unsupported builtin method 'Number.%s'", mname), fb.file, node)
							return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
						}
						var args []*schema.Expr
						if ce.Arguments != nil {
							for _, a := range ce.Arguments.Nodes {
								ae := c.lowerExpr(a, "", scope)
								if types.ScratchTypeHasAny(ae.Type) {
									c.addError("r03-scratch-escape", "r03-scratch", "semantic",
										fmt.Sprintf("cannot pass non-escaping scratch type '%s' to 'Number.%s'", ae.Type, mname), fb.file, a)
								} else if types.SpanTypeHasAny(ae.Type) {
									c.addError("r01-span-escape", "r01-spans", "types",
										fmt.Sprintf("cannot pass non-escaping view type '%s' to 'Number.%s'", ae.Type, mname), fb.file, a)
								}
								args = append(args, ae)
							}
						}
						return &schema.Expr{Kind: "math_op", Op: "Number." + mname, Type: "bool", Args: args, Span: sp}
					case "console":
						fb.effects["host_call"] = true
						var args []*schema.Expr
						if ce.Arguments != nil {
							for _, a := range ce.Arguments.Nodes {
								ae := c.lowerExpr(a, "", scope)
								if types.ScratchTypeHasAny(ae.Type) {
									c.addError("r03-scratch-escape", "r03-scratch", "semantic",
										fmt.Sprintf("cannot pass non-escaping scratch type '%s' to 'console.%s'", ae.Type, mname), fb.file, a)
								} else if types.SpanTypeHasAny(ae.Type) {
									c.addError("r01-span-escape", "r01-spans", "types",
										fmt.Sprintf("cannot pass non-escaping view type '%s' to 'console.%s'", ae.Type, mname), fb.file, a)
								}
								args = append(args, ae)
							}
						}
						return &schema.Expr{Kind: "seq", Op: "console." + mname, Type: "void", Args: args, Span: sp}
					case "JsonCodec", "BinaryCodec", "VersionedCodec":
						if res, ok := c.tryLowerCodecCall(baseName, mname, ce, scope, sp); ok {
							return res
						}
					}
				}
			}

			// 3c. Static class method (including generic class static methods `Box.make()`!), static generic method, namespace function, or ambient `.d.ts` namespace call
			staticOpt := optional || ast.IsOptionalChain(node) || (!unwrappedNonNull && pa.QuestionDotToken != nil)
			wrapStaticCall := func(e *schema.Expr) *schema.Expr {
				if staticOpt && e != nil {
					e.Kind = "opt_call"
					e.Optional = true
					e.Type = types.AddUndefinedUnion(e.Type)
				}
				return e
			}
			if mSym != nil {
				if fnDecl, ok := c.funcDecls[mSym]; ok {
					return wrapStaticCall(c.lowerDirectFuncCall(ce, mSym, fnDecl, expectedType, scope, sp))
				}
				if hf, ok := c.fnBySym[mSym]; ok && hf != nil {
					fb.directCalls[hf.ID] = true
					args := c.lowerCallArgs(ce.Arguments, hf, 0, scope, sp)
					retT := c.ensureFunctionReturnType(hf)
					return wrapStaticCall(&schema.Expr{Kind: "call", Type: retT, Name: hf.Name, Target: hf.ID, Args: args, Span: sp})
				}
				if ambDecl, ok := c.ambientFuncDecls[mSym]; ok {
					return wrapStaticCall(c.lowerAmbientFuncCall(ce, ambDecl, expectedType, scope, sp))
				}
			}
			if recvSym := c.resolveStaticClassAliasSym(pa.Expression, 0); recvSym != nil {
				if td, ok := c.typeBySym[recvSym]; ok {
					c.ensureTypePopulated(td)
					// Generic static method (`Util.id<T>(x)` or inferred `Util.id(x)`)
					if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(mSym.ValueDeclaration) {
						md := mSym.ValueDeclaration.AsMethodDeclaration()
						if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
							strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, mSym.ValueDeclaration, nil, expectedType, scope)
							fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, td, strArgs, chSubst)
							fb.directCalls[fnID] = true
							if strings.HasPrefix(fnID, "extern:") {
								fb.effects["host_call"] = true
							}
							mfn := c.fnByID[fnID]
							args := c.lowerCallArgs(ce.Arguments, mfn, 0, scope, sp)
							retT := "void"
							name := mname
							if mfn != nil {
								retT = c.ensureFunctionReturnType(mfn)
								name = mfn.Name
							}
							return wrapStaticCall(&schema.Expr{Kind: "call", Type: retT, Name: name, Target: fnID, Args: args, Span: sp})
						}
					}
					if sm := c.findStaticMethodInHierarchy(td, mname, "static_method"); sm != nil {
						fb.directCalls[sm.FunctionID] = true
						if strings.HasPrefix(sm.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
						mfn := c.fnByID[sm.FunctionID]
						var args []*schema.Expr
						if mfn != nil {
							args = c.lowerCallArgs(ce.Arguments, mfn, 0, scope, sp)
						} else {
							args = c.lowerAndCheckCallArgs(ce.Arguments, sm.ParamTypes, scope, sp, true)
						}
						retT := "void"
						callName := mname
						if mfn != nil {
							retT = c.ensureFunctionReturnType(mfn)
							callName = mfn.Name
						} else if sm.ReturnType != "" {
							retT = sm.ReturnType
						}
						return wrapStaticCall(&schema.Expr{Kind: "call", Type: retT, Name: callName, Target: sm.FunctionID, Args: args, Span: sp})
					}
				} else if clsDecl, isGenCls := c.classDecls[recvSym]; isGenCls && clsDecl != nil {
					if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(mSym.ValueDeclaration) {
						md := mSym.ValueDeclaration.AsMethodDeclaration()
						if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
							strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, mSym.ValueDeclaration, nil, expectedType, scope)
							fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, nil, strArgs, chSubst)
							fb.directCalls[fnID] = true
							if strings.HasPrefix(fnID, "extern:") {
								fb.effects["host_call"] = true
							}
							mfn := c.fnByID[fnID]
							args := c.lowerCallArgs(ce.Arguments, mfn, 0, scope, sp)
							retT := "void"
							name := mname
							if mfn != nil {
								retT = c.ensureFunctionReturnType(mfn)
								name = mfn.Name
							}
							return wrapStaticCall(&schema.Expr{Kind: "call", Type: retT, Name: name, Target: fnID, Args: args, Span: sp})
						}
					}
					if sFn, sSlot := c.findStaticMemberOnClassDecl(clsDecl, mname, "static_method"); sFn != nil || sSlot != nil {
						targetID := ""
						retT := "void"
						callName := mname
						if sFn != nil {
							targetID = sFn.ID
							callName = sFn.Name
							retT = c.ensureFunctionReturnType(sFn)
						} else if sSlot != nil {
							targetID = sSlot.FunctionID
							if sSlot.ReturnType != "" {
								retT = sSlot.ReturnType
							}
						}
						if targetID != "" {
							fb.directCalls[targetID] = true
							if strings.HasPrefix(targetID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						var args []*schema.Expr
						if sFn != nil {
							args = c.lowerCallArgs(ce.Arguments, sFn, 0, scope, sp)
						} else if sSlot != nil {
							args = c.lowerAndCheckCallArgs(ce.Arguments, sSlot.ParamTypes, scope, sp, true)
						}
						return wrapStaticCall(&schema.Expr{Kind: "call", Type: retT, Name: callName, Target: targetID, Args: args, Span: sp})
					}
				}
			}
		}

		// 3d. Instance / receiver method call (including chained optional chains `o?.x.getY()` and `(p?.a.m)!()`)
		var recv *schema.Expr
		if recvOverride != nil {
			recv = recvOverride
		} else {
			recv = c.lowerExpr(pa.Expression, "", scope)
		}
		propOpt := !outerChainGuarded && pa.QuestionDotToken != nil
		optChainPa := !outerChainGuarded && ast.IsOptionalChain(calleeNode)
		isOpt := optional || (!outerChainGuarded && ast.IsOptionalChain(node)) || (!unwrappedNonNull && (propOpt || optChainPa))
		baseType := recv.Type
		if isOpt || propOpt || optChainPa {
			baseType = types.RemoveNullishUnion(baseType)
		}
		if unwrappedNonNull && !isOpt && (propOpt || optChainPa) && types.RemoveNullishUnion(recv.Type) != recv.Type {
			recv = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(recv.Type), Left: recv, Span: recv.Span}
		}
		baseType = c.narrowUnionTypeByCFA(baseType, pa.Expression, fb.typeSubst, fb.checkerSubst)

		// String methods
		if baseType == "string" {
			fb.effects["managed_ref"] = true
			var paramTypes []string
			variadicType := ""
			switch mname {
			case "charCodeAt", "repeat":
				paramTypes = []string{"i32"}
			case "slice":
				paramTypes = []string{"i32|undefined", "i32|undefined"}
			case "charAt":
				paramTypes = []string{"i32|undefined"}
			case "substring":
				paramTypes = []string{"i32", "i32|undefined"}
			case "indexOf", "lastIndexOf", "startsWith", "endsWith", "includes":
				paramTypes = []string{"string", "i32|undefined"}
			case "padStart", "padEnd":
				paramTypes = []string{"i32", "string|undefined"}
			case "replace", "replaceAll":
				paramTypes = []string{"string", "string"}
			case "concat":
				variadicType = "string"
			case "trim", "toUpperCase", "toLowerCase":
			case "split":
				paramTypes = []string{"string"}
			default:
				c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
					fmt.Sprintf("unsupported builtin string method '%s'", mname), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			var args []*schema.Expr
			if ce.Arguments != nil {
				for i, a := range ce.Arguments.Nodes {
					argExp := variadicType
					if i < len(paramTypes) {
						argExp = paramTypes[i]
					}
					if a.Kind == ast.KindSpreadElement {
						ae := c.lowerExpr(a, "", scope)
						if argExp != "" {
							for _, se := range spreadElemTypes(ae.Type) {
								c.checkScalarCompat(argExp, se, fb.file, a)
							}
						}
						args = append(args, ae)
						continue
					}
					hint := argExp
					if hint == "i32|undefined" {
						hint = "i32"
					} else if hint == "string|undefined" {
						hint = "string"
					}
					ae := c.lowerExpr(a, hint, scope)
					if argExp != "" {
						c.checkScalarCompat(argExp, ae.Type, fb.file, a)
					}
					args = append(args, ae)
				}
			}
			retT := "string"
			switch mname {
			case "charCodeAt", "indexOf", "lastIndexOf":
				retT = "i32"
			case "startsWith", "endsWith", "includes":
				retT = "bool"
			case "split":
				fb.effects["alloc"] = true
				retT = "Array<string>"
			default:
				fb.effects["alloc"] = true
			}
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "str_op", Op: mname, Type: retT, Receiver: recv, Args: args, Optional: isOpt, Span: sp}
		}

		// E1 ScratchArena and E2 ByteReader/ByteWriter method calls
		if res, ok := c.tryLowerVecScratchMethodCall(baseType, mname, recv, ce, isOpt, scope, sp); ok {
			return res
		}
		// E5 CommandBuffer method calls
		if res, ok := c.tryLowerEcsGpuV2MethodCall(baseType, mname, recv, ce, isOpt, scope, sp); ok {
			return res
		}
		// P0-P1 Coroutine, Lookup, EventWriter, and PRNG method calls
		if res, ok := c.tryLowerP0P1MethodCall(baseType, mname, recv, ce, isOpt, scope, sp); ok {
			return res
		}
		// P4-2 chained vector/fixed-point methods, arena.scopeMark/format, guard.dispose, and value containers
		if res, ok := c.tryLowerP4MethodCall(baseType, mname, recv, ce, isOpt, scope, sp); ok {
			return res
		}

		// StringView.byteAt
		if baseType == "StringView" && mname == "byteAt" && ce.Arguments != nil && len(ce.Arguments.Nodes) == 1 {
			idx := c.lowerExpr(ce.Arguments.Nodes[0], "u32", scope)
			c.checkScalarCompat("u32", idx.Type, fb.file, ce.Arguments.Nodes[0])
			retT := "u8"
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "string_view", Op: "byte_at", Type: retT, Receiver: recv, Args: []*schema.Expr{idx}, Optional: isOpt, Span: sp}
		}

		// Scalar toString / toFixed
		if prelude.ScalarTypes[baseType] && (mname == "toString" || mname == "toFixed") {
			fb.effects["alloc"] = true
			fb.effects["managed_ref"] = true
			var args []*schema.Expr
			if ce.Arguments != nil {
				for i, a := range ce.Arguments.Nodes {
					if i == 0 {
						ae := c.lowerExpr(a, "i32", scope)
						c.checkScalarCompat("i32|undefined", ae.Type, fb.file, a)
						args = append(args, ae)
					} else {
						args = append(args, c.lowerExpr(a, "", scope))
					}
				}
			}
			retT := "string"
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "str_op", Op: "to_string", Type: retT, Left: recv, Args: args, Optional: isOpt, Span: sp}
		}

		// Array methods & HOFs (`push`, `pop`, `shift`, `slice`, `concat`, `reverse`, `indexOf`, `includes`, `map`, `filter`, `reduce`, `find`, `every`, `some`, `forEach`, `join`)
		if arrArmElems, elemType, hasROArr, ok := extractAllArrayElemUnion(baseType); ok {
			if hasROArr {
				switch mname {
				case "push", "pop", "shift", "unshift", "splice", "fill", "reverse", "sort", "copyWithin":
					c.addError("r01-span-readonly", "r01-spans", "types",
						fmt.Sprintf("cannot call mutating method '%s' on read-only array '%s'", mname, baseType), fb.file, node)
				}
			}
			checkPushElem := func(actualT string, argNode *ast.Node) {
				for _, armEl := range arrArmElems {
					c.checkScalarCompat(armEl, actualT, fb.file, argNode)
				}
			}
			var args []*schema.Expr
			if ce.Arguments != nil {
				switch mname {
				case "reduce":
					var initAccType string
					if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) >= 1 {
						initAccType = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
					} else if len(ce.Arguments.Nodes) >= 2 {
						initArg := ce.Arguments.Nodes[1]
						if expectedType != "" && expectedType != "unknown" && expectedType != "void" &&
							(schema.IsNumericLiteralNode(initArg) || initArg.Kind == ast.KindArrayLiteralExpression || initArg.Kind == ast.KindObjectLiteralExpression) {
							initAccType = expectedType
						} else {
							initAccType = c.inferExprHirType(initArg, scope)
						}
					} else if expectedType != "" && expectedType != "unknown" && expectedType != "void" {
						initAccType = expectedType
					} else {
						initAccType = elemType
					}
					if initAccType == "" || initAccType == "unknown" {
						initAccType = elemType
					}
					for i, a := range ce.Arguments.Nodes {
						argExp := ""
						if i == 0 {
							argExp = types.FormatFnSigType([]string{initAccType, elemType, "i32"}, initAccType)
						} else if i == 1 {
							argExp = initAccType
						}
						ae := c.lowerExpr(a, argExp, scope)
						if argExp != "" {
							c.checkScalarCompat(argExp, ae.Type, fb.file, a)
						}
						args = append(args, ae)
					}
				case "map":
					mapRetElem := ""
					if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) >= 1 {
						mapRetElem = c.resolveTypeNode(ce.TypeArguments.Nodes[0], fb.typeSubst, 0)
					} else if expectedType != "" {
						if et, _, ok := types.ParseArrayLikeElem(types.RemoveNullishUnion(expectedType)); ok {
							mapRetElem = et
						}
					}
					for i, a := range ce.Arguments.Nodes {
						argExp := ""
						if i == 0 {
							argExp = types.FormatFnSigType([]string{elemType, "i32"}, mapRetElem)
						}
						ae := c.lowerExpr(a, argExp, scope)
						if argExp != "" {
							c.checkScalarCompat(argExp, ae.Type, fb.file, a)
						}
						args = append(args, ae)
					}
				case "filter", "find", "findIndex", "every", "some":
					for i, a := range ce.Arguments.Nodes {
						argExp := ""
						if i == 0 {
							argExp = "fn(" + elemType + ",i32)->bool"
						}
						ae := c.lowerExpr(a, argExp, scope)
						if argExp != "" {
							c.checkScalarCompat(argExp, ae.Type, fb.file, a)
						}
						args = append(args, ae)
					}
				case "forEach":
					for i, a := range ce.Arguments.Nodes {
						argExp := ""
						if i == 0 {
							argExp = "fn(" + elemType + ",i32)->void"
						}
						ae := c.lowerExpr(a, argExp, scope)
						if argExp != "" {
							c.checkScalarCompat(argExp, ae.Type, fb.file, a)
						}
						args = append(args, ae)
					}
				case "sort":
					for i, a := range ce.Arguments.Nodes {
						argExp := ""
						if i == 0 {
							argExp = types.FormatFnSigType([]string{elemType, elemType}, "")
						}
						ae := c.lowerExpr(a, argExp, scope)
						if i == 0 && ae.Type != "undefined" && ae.Kind != "undef" {
							c.checkScalarCompat(argExp, ae.Type, fb.file, a)
						}
						args = append(args, ae)
					}
				default:
					for i, a := range ce.Arguments.Nodes {
						if a.Kind == ast.KindSpreadElement {
							argExpr := c.lowerExpr(a, "", scope)
							if mname == "push" || mname == "unshift" || mname == "concat" || (mname == "splice" && i >= 2) {
								for _, se := range spreadElemTypes(argExpr.Type) {
									if mname == "concat" {
										for _, part := range types.SplitUnionTopLevel(types.RemoveNullishUnion(se)) {
											if rhsElems := types.ExtractIndexableElems(part); len(rhsElems) > 0 {
												for _, re := range rhsElems {
													checkPushElem(re, a)
												}
											} else {
												checkPushElem(part, a)
											}
										}
									} else {
										checkPushElem(se, a)
									}
								}
							} else if (mname == "includes" || mname == "indexOf" || mname == "lastIndexOf") && i == 0 {
								if se := spreadElemTypes(argExpr.Type); len(se) > 0 {
									c.checkScalarCompat(elemType, se[0], fb.file, a)
								}
							}
							args = append(args, argExpr)
							continue
						}
						argExp := ""
						argHint := ""
						if mname == "push" || mname == "unshift" || (mname == "splice" && i >= 2) || (mname == "fill" && i == 0) {
							argExp = elemType
							argHint = elemType
						} else if mname == "splice" && i == 0 {
							argExp = "i32"
							argHint = "i32"
						} else if mname == "splice" && i == 1 {
							argExp = "i32|undefined"
							argHint = "i32"
						} else if mname == "fill" && (i == 1 || i == 2) {
							argExp = "i32|undefined"
							argHint = "i32"
						} else if (mname == "includes" || mname == "indexOf" || mname == "lastIndexOf") && i == 0 {
							argExp = elemType
							argHint = elemType
						} else if (mname == "includes" || mname == "indexOf" || mname == "lastIndexOf") && i == 1 {
							argExp = "i32|undefined"
							argHint = "i32"
						} else if mname == "slice" && i < 2 {
							argExp = "i32|undefined"
							argHint = "i32"
						} else if mname == "join" && i == 0 {
							argExp = "string|undefined"
							argHint = "string"
						} else if mname == "concat" {
							argExp = elemType + "|Array<" + elemType + ">"
							argHint = argExp
						}
						argExpr := c.lowerExpr(a, argHint, scope)
						if mname == "concat" {
							for _, part := range types.SplitUnionTopLevel(types.RemoveNullishUnion(argExpr.Type)) {
								if rhsElems := types.ExtractIndexableElems(part); len(rhsElems) > 0 {
									for _, re := range rhsElems {
										checkPushElem(re, a)
									}
								} else {
									checkPushElem(part, a)
								}
							}
						} else if mname == "push" || mname == "unshift" || (mname == "splice" && i >= 2) || (mname == "fill" && i == 0) {
							checkPushElem(argExpr.Type, a)
						} else if argExp != "" {
							c.checkScalarCompat(argExp, argExpr.Type, fb.file, a)
						}
						args = append(args, argExpr)
					}
				}
			}
			retT := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			switch mname {
			case "push", "unshift":
				fb.effects["alloc"] = true
				retT = "u32"
			case "pop", "shift", "find":
				retT = types.AddUndefinedUnion(elemType)
			case "slice", "concat", "reverse", "filter", "splice", "sort", "fill":
				fb.effects["alloc"] = true
				if len(arrArmElems) > 1 {
					retT = baseType
				} else {
					retT = "Array<" + elemType + ">"
				}
			case "map":
				fb.effects["alloc"] = true
				if len(args) > 0 {
					if _, cbRet, ok := types.ParseFnSigType(args[0].Type); ok && cbRet != "" && cbRet != "unknown" {
						retT = "Array<" + cbRet + ">"
					}
				}
			case "reduce":
				if len(args) > 0 {
					if _, cbRet, ok := types.ParseFnSigType(args[0].Type); ok && cbRet != "" && cbRet != "unknown" {
						retT = cbRet
					}
				}
			case "indexOf", "lastIndexOf", "findIndex":
				retT = "i32"
			case "includes", "every", "some":
				retT = "bool"
			case "forEach":
				retT = "void"
			case "join":
				fb.effects["alloc"] = true
				fb.effects["managed_ref"] = true
				retT = "string"
			default:
				c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
					fmt.Sprintf("unsupported builtin array method '%s'", mname), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "arr_op", Op: mname, Type: retT, Receiver: recv, Args: args, Optional: isOpt, Span: sp}
		}

		// Map<K, V> / ReadonlyMap<K, V> methods
		kType, vType, isMap := types.ParseTwoGenericArgs(baseType, "Map")
		isROMap := false
		if !isMap {
			kType, vType, isROMap = types.ParseTwoGenericArgs(baseType, "ReadonlyMap")
		}
		if isMap || isROMap {
			if isROMap && (mname == "set" || mname == "delete" || mname == "clear") {
				c.addError("r01-span-readonly", "r01-spans", "types",
					fmt.Sprintf("cannot call mutating method '%s' on read-only map '%s'", mname, baseType), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			switch mname {
			case "get", "set", "has", "delete", "clear", "keys", "values", "entries":
			default:
				c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
					fmt.Sprintf("unsupported builtin Map method '%s'", mname), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			var mapParams []string
			if mname == "set" {
				mapParams = []string{kType, vType}
			} else if mname == "get" || mname == "has" || mname == "delete" {
				mapParams = []string{kType}
			}
			args := c.lowerAndCheckCallArgs(ce.Arguments, mapParams, scope, sp, false)
			retT := "void"
			switch mname {
			case "get":
				retT = types.AddUndefinedUnion(vType)
			case "set":
				fb.effects["alloc"] = true
				retT = baseType
			case "has", "delete":
				retT = "bool"
			case "keys":
				fb.effects["alloc"] = true
				retT = "Array<" + kType + ">"
			case "values":
				fb.effects["alloc"] = true
				retT = "Array<" + vType + ">"
			case "entries":
				fb.effects["alloc"] = true
				retT = "Array<[" + kType + "," + vType + "]>"
			}
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "map_op", Op: mname, Type: retT, Receiver: recv, Args: args, Optional: isOpt, Span: sp}
		}

		// Set<T> / ReadonlySet<T> methods
		elemType, isSet := types.ParseGenericArg(baseType, "Set")
		isROSet := false
		if !isSet {
			elemType, isROSet = types.ParseGenericArg(baseType, "ReadonlySet")
		}
		if isSet || isROSet {
			if isROSet && (mname == "add" || mname == "delete" || mname == "clear") {
				c.addError("r01-span-readonly", "r01-spans", "types",
					fmt.Sprintf("cannot call mutating method '%s' on read-only set '%s'", mname, baseType), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			switch mname {
			case "add", "has", "delete", "clear", "keys", "values", "entries":
			default:
				c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
					fmt.Sprintf("unsupported builtin Set method '%s'", mname), fb.file, node)
				return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
			}
			var setParams []string
			if mname == "add" || mname == "has" || mname == "delete" {
				setParams = []string{elemType}
			}
			args := c.lowerAndCheckCallArgs(ce.Arguments, setParams, scope, sp, false)
			retT := "void"
			switch mname {
			case "add":
				fb.effects["alloc"] = true
				retT = baseType
			case "has", "delete":
				retT = "bool"
			case "keys", "values":
				fb.effects["alloc"] = true
				retT = "Array<" + elemType + ">"
			case "entries":
				fb.effects["alloc"] = true
				retT = "Array<[" + elemType + "," + elemType + "]>"
			}
			if isOpt {
				retT = types.AddUndefinedUnion(retT)
			}
			return &schema.Expr{Kind: "set_op", Op: mname, Type: retT, Receiver: recv, Args: args, Optional: isOpt, Span: sp}
		}

		// Class or polymorphic Interface method call (including generic class methods & imported `.d.ts` interfaces!)
		if td := c.typeByID[baseType]; td != nil {
			c.ensureTypePopulated(td)
			// Check if it is a generic method declared on the class (or a specialized base class!)
			if mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindMethodDeclaration {
				md := mSym.ValueDeclaration.AsMethodDeclaration()
				if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
					// Resolve the declaring specialized class in td's inheritance chain so a generic subclass
					// shadowing a base type parameter (`class Sub<T> extends Base<i8>`) uses Base<i8>'s subst!
					declOwnerTD := td
					if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
						if bTD := c.typeByID[baseID]; bTD != nil {
							declOwnerTD = bTD
						}
					}
					for cur := declOwnerTD; cur != nil; {
						if c.classDeclByTypeID[cur.ID] == mSym.ValueDeclaration.Parent {
							declOwnerTD = cur
							break
						}
						if cur.BaseClass == "" {
							break
						}
						cur = c.typeByID[cur.BaseClass]
					}
					strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, mSym.ValueDeclaration, declOwnerTD, expectedType, scope)
					fnID := c.monomorphizeFunction(mSym, mSym.ValueDeclaration, declOwnerTD, strArgs, chSubst)
					fb.directCalls[fnID] = true
					if strings.HasPrefix(fnID, "extern:") {
						fb.effects["host_call"] = true
					}
					mfn := c.fnByID[fnID]
					var args []*schema.Expr
					retT := "void"
					vslot := 0
					specMName := mname + "__" + monoSpecSuffix(strArgs)
					var genSlot *schema.MethodSlot
					if declOwnerTD != nil {
						genSlot = c.findMethod(declOwnerTD, specMName, "generic_method_spec")
					}
					if mfn != nil {
						args = c.lowerCallArgs(ce.Arguments, mfn, 1, scope, sp)
						retT = c.ensureFunctionReturnType(mfn)
						if genSlot != nil {
							vslot = genSlot.VtableSlot
						}
					} else if genSlot != nil {
						args = c.lowerAndCheckCallArgs(ce.Arguments, genSlot.ParamTypes, scope, sp, true)
						if genSlot.ReturnType != "" {
							retT = genSlot.ReturnType
						}
						vslot = genSlot.VtableSlot
					} else {
						args = c.lowerCallArgs(ce.Arguments, nil, 1, scope, sp)
					}
					if strings.HasPrefix(td.ID, "ro:deep:") && retT != "" && retT != "unknown" {
						retT = c.makeDeepReadonlyType(retT, 0)
					}
					if isOpt {
						retT = types.AddUndefinedUnion(retT)
					}
					mCall := &schema.Expr{
						Kind: "method_call", Type: retT, Name: mname, Target: fnID,
						OwnerType: td.ID, VtableSlot: vslot, Receiver: recv, Args: args, Optional: isOpt, Span: sp,
					}
					if mSym.ValueDeclaration.QuestionToken() != nil {
						var pSig []string
						if mfn != nil {
							for i := 1; i < len(mfn.Params); i++ {
								pSig = append(pSig, mfn.Params[i].Type)
							}
						} else if genSlot != nil {
							pSig = append(pSig, genSlot.ParamTypes...)
						}
						fnSig := types.FormatFnSigType(pSig, removeUndefinedUnion(retT))
						return c.wrapOptionalMethodCallWithGuard(fb, recv, td.ID, mname, fnSig, mCall, isOpt, unwrappedNonNull, optional, sp)
					}
					return mCall
				}
			}
			if mslot := c.findMethod(td, mname, "method"); mslot != nil {
				if mslot.FunctionID != "" {
					fb.directCalls[mslot.FunctionID] = true
					if strings.HasPrefix(mslot.FunctionID, "extern:") {
						fb.effects["host_call"] = true
					}
				}
				mfn := c.fnByID[mslot.FunctionID]
				var args []*schema.Expr
				if mfn != nil {
					args = c.lowerCallArgs(ce.Arguments, mfn, 1, scope, sp)
				} else {
					args = c.lowerAndCheckCallArgs(ce.Arguments, mslot.ParamTypes, scope, sp, true)
				}
				retT := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
				if mfn != nil {
					if r := c.ensureFunctionReturnType(mfn); r != "" {
						retT = r
					}
				} else if mslot.ReturnType != "" {
					retT = mslot.ReturnType
				}
				if strings.HasPrefix(td.ID, "ro:deep:") && retT != "" && retT != "unknown" {
					retT = c.makeDeepReadonlyType(retT, 0)
				}
				if isOpt {
					retT = types.AddUndefinedUnion(retT)
				}
				mCall := &schema.Expr{
					Kind: "method_call", Type: retT, Name: mname, Target: mslot.FunctionID,
					OwnerType: td.ID, VtableSlot: mslot.VtableSlot, Receiver: recv, Args: args,
					Optional: isOpt, Span: sp,
				}
				if mslot.Optional {
					ps, rtSig := c.resolveMethodSlotSig(*mslot)
					fnSig := types.FormatFnSigType(ps, rtSig)
					return c.wrapOptionalMethodCallWithGuard(fb, recv, td.ID, mname, fnSig, mCall, isOpt, unwrappedNonNull, optional, sp)
				}
				return mCall
			}
			// Property holding a closure (`holder.cb(x)`, `p?.cb?.()`, `(p?.cb)!()`, `p?.cb!()`)!
			if fIdx := schema.FindFieldIndex(td, mname); fIdx >= 0 {
				ft := td.Fields[fIdx].Type
				if unwrappedNonNull && isOpt && !optional && (propOpt || optChainPa) && types.RemoveNullishUnion(ft) != ft {
					if types.RemoveNullishUnion(recv.Type) != recv.Type {
						tmpRecv := fb.allocTemp("recv", recv.Type, sp)
						recvLocal := &schema.Expr{Kind: "local", Type: recv.Type, Name: tmpRecv, Span: sp}
						recvAssign := &schema.Expr{Kind: "assign", Type: recv.Type, Op: "=", Left: recvLocal, Right: recv, Span: sp}
						isNullCond := &schema.Expr{
							Kind: "binary", Op: "||", Type: "bool",
							Left:  &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "null", Type: "null", Span: sp}, Span: sp},
							Right: &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Span: sp},
							Span:  sp,
						}
						nonNullRecv := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
						propGet := &schema.Expr{
							Kind: "prop_get", Type: ft, Name: mname, OwnerType: td.ID, FieldIndex: fIdx,
							Receiver: nonNullRecv, Optional: false, Span: sp,
						}
						nnProp := &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(ft), Left: propGet, Span: sp}
						callExpr := c.lowerIndirectCall(nnProp, ce.Arguments, false, scope, sp, node)
						retT := types.AddUndefinedUnion(callExpr.Type)
						tern := &schema.Expr{
							Kind: "ternary", Type: retT,
							Cond: isNullCond, Then: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Else: callExpr,
							Span: sp,
						}
						return &schema.Expr{Kind: "seq", Type: retT, Args: []*schema.Expr{recvAssign, tern}, Span: sp}
					}
					propGet := &schema.Expr{
						Kind: "prop_get", Type: ft, Name: mname, OwnerType: td.ID, FieldIndex: fIdx,
						Receiver: recv, Optional: false, Span: sp,
					}
					nnProp := &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(ft), Left: propGet, Span: sp}
					return c.lowerIndirectCall(nnProp, ce.Arguments, false, scope, sp, node)
				}
				propKind := "prop_get"
				propIsOpt := false
				if isOpt && (propOpt || optChainPa) {
					propKind = "opt_prop"
					propIsOpt = true
					ft = types.AddUndefinedUnion(ft)
				}
				propExpr := &schema.Expr{
					Kind: propKind, Type: ft, Name: mname, OwnerType: td.ID, FieldIndex: fIdx,
					Receiver: recv, Optional: propIsOpt, Span: sp,
				}
				if unwrappedNonNull && !isOpt && types.RemoveNullishUnion(propExpr.Type) != propExpr.Type {
					propExpr = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(propExpr.Type), Left: propExpr, Span: sp}
				}
				return c.lowerIndirectCall(propExpr, ce.Arguments, isOpt, scope, sp, node)
			}
			// Getter returning a closure (`p?.gcb!()`, `p?.gcbReq!()`, `w?.sub!.gcb!()`):
			// short-circuit on nullish receiver, trap via `non_null` only if getter returns nullish!
			if gslot := c.findMethod(td, mname, "getter"); gslot != nil && (outerChainGuarded || (unwrappedNonNull && isOpt && !optional && (propOpt || optChainPa))) {
				if gslot.FunctionID != "" {
					fb.directCalls[gslot.FunctionID] = true
					if strings.HasPrefix(gslot.FunctionID, "extern:") {
						fb.effects["host_call"] = true
					}
				}
				getRet := gslot.ReturnType
				if gFn := c.fnByID[gslot.FunctionID]; gFn != nil {
					if r := c.ensureFunctionReturnType(gFn); r != "" {
						getRet = r
					}
				}
				if getRet == "" {
					getRet = c.resolveCheckerType(c.check.GetTypeAtLocation(calleeNode), fb.checkerSubst, 0)
				}
				if !outerChainGuarded && types.RemoveNullishUnion(recv.Type) != recv.Type {
					tmpRecv := fb.allocTemp("recv", recv.Type, sp)
					recvLocal := &schema.Expr{Kind: "local", Type: recv.Type, Name: tmpRecv, Span: sp}
					recvAssign := &schema.Expr{Kind: "assign", Type: recv.Type, Op: "=", Left: recvLocal, Right: recv, Span: sp}
					isNullCond := &schema.Expr{
						Kind: "binary", Op: "||", Type: "bool",
						Left:  &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "null", Type: "null", Span: sp}, Span: sp},
						Right: &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Span: sp},
						Span:  sp,
					}
					nonNullRecv := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
					getCall := &schema.Expr{
						Kind: "method_call", Type: getRet, Name: mname, Target: gslot.FunctionID,
						OwnerType: td.ID, VtableSlot: gslot.VtableSlot, Receiver: nonNullRecv, Optional: false, Span: sp,
					}
					calleeExpr := getCall
					if types.RemoveNullishUnion(getRet) != getRet {
						calleeExpr = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(getRet), Left: getCall, Span: sp}
					}
					callExpr := c.lowerIndirectCall(calleeExpr, ce.Arguments, false, scope, sp, node)
					retT := types.AddUndefinedUnion(callExpr.Type)
					tern := &schema.Expr{
						Kind: "ternary", Type: retT,
						Cond: isNullCond, Then: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Else: callExpr,
						Span: sp,
					}
					return &schema.Expr{Kind: "seq", Type: retT, Args: []*schema.Expr{recvAssign, tern}, Span: sp}
				}
				getCall := &schema.Expr{
					Kind: "method_call", Type: getRet, Name: mname, Target: gslot.FunctionID,
					OwnerType: td.ID, VtableSlot: gslot.VtableSlot, Receiver: recv, Optional: false, Span: sp,
				}
				calleeExpr := getCall
				if unwrappedNonNull && !isOpt && types.RemoveNullishUnion(getRet) != getRet {
					calleeExpr = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(getRet), Left: getCall, Span: sp}
				}
				return c.lowerIndirectCall(calleeExpr, ce.Arguments, isOpt, scope, sp, node)
			}
		} else if parts := types.SplitUnionTopLevel(baseType); len(parts) > 1 {
			// Method call on a union of classes/interfaces (`(A | B).foo()`), including mixed method-slot
			// and callable property/getter arms (`interface M1 { m?(): i8 } interface M2 { m?: () => i8 }`):
			// dispatch polymorphically keeping OwnerType as the full union and preserving exact scalar return types!
			var armSigs []schema.CallableArm
			firstVSlot := 0
			hasFirstVSlot := false
			hasCallableFieldArm := false
			anyOptOrNullishArm := false
			allHaveCallable := true
			for _, p := range parts {
				pTD := c.typeByID[p]
				if pTD == nil {
					allHaveCallable = false
					break
				}
				c.ensureTypePopulated(pTD)
				if ms := c.findMethod(pTD, mname, "method"); ms != nil {
					if ms.Optional {
						anyOptOrNullishArm = true
					}
					if ms.FunctionID != "" {
						fb.directCalls[ms.FunctionID] = true
						if strings.HasPrefix(ms.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					if !hasFirstVSlot {
						firstVSlot = ms.VtableSlot
						hasFirstVSlot = true
					}
					ps, rt := c.resolveMethodSlotSig(*ms)
					if strings.HasPrefix(pTD.ID, "ro:deep:") && rt != "" && rt != "unknown" {
						rt = c.makeDeepReadonlyType(rt, 0)
					}
					armSigs = append(armSigs, schema.CallableArm{Params: ps, Ret: rt})
				} else if found, _, _, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(pTD, mname); found && !hasNonCallable && !hasUnknown && (len(arms) > 0 || hasNullish) {
					hasCallableFieldArm = true
					if hasNullish {
						anyOptOrNullishArm = true
					}
					if getterSlot != nil && getterSlot.FunctionID != "" {
						fb.directCalls[getterSlot.FunctionID] = true
						if strings.HasPrefix(getterSlot.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					armSigs = append(armSigs, arms...)
				} else {
					allHaveCallable = false
					break
				}
			}
			if allHaveCallable && len(armSigs) > 0 {
				if hasCallableFieldArm {
					fb.effects["indirect_call"] = true
				}
				var retTypes []string
				for _, sig := range armSigs {
					if sig.Ret != "" && sig.Ret != "unknown" {
						retTypes = append(retTypes, sig.Ret)
					}
				}
				// Lower arguments using parameter hints from the first matching arm, then verify scalar compatibility against ALL arms!
				var args []*schema.Expr
				paramIdx := 0
				sawSpread := false
				armParamCount := func(si int) int {
					return len(armSigs[si].Params)
				}
				armParamType := func(si, idx int) string {
					if idx < len(armSigs[si].Params) {
						return armSigs[si].Params[idx]
					}
					return ""
				}
				if ce.Arguments != nil {
					for _, a := range ce.Arguments.Nodes {
						if a.Kind == ast.KindSpreadElement {
							sawSpread = true
							argExpr := c.lowerExpr(a, "", scope)
							if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(argExpr.Type)); len(sTuple) > 0 {
								for _, se := range sTuple {
									for si := range armSigs {
										if armPt := armParamType(si, paramIdx); armPt != "" {
											c.checkScalarCompat(armPt, se, fb.file, a)
										}
									}
									paramIdx++
								}
							} else if sElems := spreadElemTypes(argExpr.Type); len(sElems) > 0 {
								for si := range armSigs {
									maxP := armParamCount(si)
									for j := paramIdx; j < maxP; j++ {
										if armPt := armParamType(si, j); armPt != "" {
											for _, se := range sElems {
												c.checkScalarCompat(armPt, se, fb.file, a)
											}
										}
									}
								}
							}
							args = append(args, argExpr)
							continue
						}
						pt := armParamType(0, paramIdx)
						argExpr := c.lowerExpr(a, pt, scope)
						for si := range armSigs {
							if armPt := armParamType(si, paramIdx); armPt != "" {
								c.checkScalarCompat(armPt, argExpr.Type, fb.file, a)
							}
						}
						paramIdx++
						args = append(args, argExpr)
					}
				}
				// Verify uniform ABI arity across union method arms & pad trailing `undef` for omitted optional/default params!
				maxArmParams := 0
				minArmParams := -1
				for si := range armSigs {
					n := armParamCount(si)
					if n > maxArmParams {
						maxArmParams = n
					}
					if minArmParams < 0 || n < minArmParams {
						minArmParams = n
					}
				}
				if maxArmParams != minArmParams {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("union method '%s' on '%s' has mismatched parameter arity across arms (%d vs %d); narrow the receiver before calling", mname, baseType, minArmParams, maxArmParams), fb.file, node)
				} else if !sawSpread {
					for j := paramIdx; j < maxArmParams; j++ {
						args = append(args, &schema.Expr{Kind: "undef", Type: "undefined", Span: sp})
					}
				}
				retT := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
				if len(retTypes) > 0 {
					retT = types.CanonicalUnion(retTypes)
				}
				if isOpt {
					retT = types.AddUndefinedUnion(retT)
				}
				mCall := &schema.Expr{
					Kind: "method_call", Type: retT, Name: mname, Target: "",
					OwnerType: baseType, VtableSlot: firstVSlot, Receiver: recv, Args: args,
					Optional: isOpt, Span: sp,
				}
				if anyOptOrNullishArm {
					var sigParts []string
					for _, s := range armSigs {
						sigParts = append(sigParts, types.FormatFnSigType(s.Params, s.Ret))
					}
					fnUnion := types.CanonicalUnion(sigParts)
					return c.wrapOptionalMethodCallWithGuard(fb, recv, baseType, mname, fnUnion, mCall, isOpt, unwrappedNonNull, optional, sp)
				}
				return mCall
			}
		}
	}

	// 4. Direct top-level, ambient `.d.ts`/`.tpkg`, generic, or named FunctionExpression self-recursive call
	if recvOverride == nil && ce.Expression.Kind == ast.KindIdentifier && !optional {
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ce.Expression))
		if selfFn, ok := c.fnExprBySym[sym]; ok {
			fb.directCalls[selfFn.ID] = true
			args := c.lowerCallArgs(ce.Arguments, selfFn, 0, scope, sp)
			retT := selfFn.ReturnType
			return &schema.Expr{Kind: "call", Type: retT, Name: selfFn.Name, Target: selfFn.ID, Args: args, Span: sp}
		}
		if fnDecl, ok := c.funcDecls[sym]; ok {
			if _, defScope := scope.lookup(sym, ce.Expression.Text()); defScope == nil {
				return c.lowerDirectFuncCall(ce, sym, fnDecl, expectedType, scope, sp)
			}
		}
		if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
			if _, defScope := scope.lookup(sym, ce.Expression.Text()); defScope == nil {
				return c.lowerAmbientFuncCall(ce, ambDecl, expectedType, scope, sp)
			}
		}
	}

	// 5. Indirect closure call (`fn(x)`, `fn?.(x)`, `arr[0](x)`, `getFn()(x)`)
	callOpt := optional || (!outerChainGuarded && ast.IsOptionalChain(node))
	if recvOverride != nil && calleeNode != nil && calleeNode.Kind == ast.KindPropertyAccessExpression {
		callee := c.lowerPropAccessWithRecv(calleeNode, scope, sp, recvOverride, outerChainGuarded)
		if unwrappedNonNull && !callOpt && types.RemoveNullishUnion(callee.Type) != callee.Type {
			callee = &schema.Expr{Kind: "non_null", Type: types.RemoveNullishUnion(callee.Type), Left: callee, Span: sp}
		}
		return c.lowerIndirectCall(callee, ce.Arguments, callOpt, scope, sp, node)
	}
	callee := c.lowerExpr(ce.Expression, "", scope)
	return c.lowerIndirectCall(callee, ce.Arguments, callOpt, scope, sp, node)
}
