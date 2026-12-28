// SPDX-License-Identifier: Apache-2.0
// Property access, static member resolution, and optional-chain method guard lowering.
package hir

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) resolveNarrowedMemberField(baseType, propName string, recvNode *ast.Node, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) (string, int) {
	clean := types.RemoveNullishUnion(c.narrowUnionTypeByCFA(baseType, recvNode, typeSubst, checkerSubst))
	parts := types.SplitUnionTopLevel(clean)
	if len(parts) <= 1 {
		return c.resolveMemberField(clean, propName)
	}
	type candArm struct {
		armID string
		fType string
		fIdx  int
	}
	var withProp []candArm
	for _, p := range parts {
		ft, fi := c.resolveMemberField(p, propName)
		if ft != "" && ft != "unknown" {
			withProp = append(withProp, candArm{armID: p, fType: ft, fIdx: fi})
		}
	}
	if len(withProp) == 0 {
		return "unknown", -1
	}
	if len(withProp) == 1 {
		if c.symMayBeMutatedByInterveningCall(recvNode) && len(withProp) < len(parts) {
			return "unknown", -1
		}
		return withProp[0].fType, withProp[0].fIdx
	}
	// Multiple union arms define `propName`; refine arm-by-arm using TS control-flow narrowed receiver type
	// (handling single-arm narrowing, partial `N -> K` narrowing, and generic tagged unions!).
	if recvNode != nil && c.check != nil && !c.symMayBeMutatedByInterveningCall(recvNode) {
		if recvCT := c.check.GetTypeAtLocation(recvNode); recvCT != nil {
			narrowed := c.check.GetNonNullableType(recvCT)
			if narrowed != nil {
				var narrowedArms []*checker.Type
				if narrowed.IsUnion() {
					for _, nt := range narrowed.Types() {
						if nt.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
							narrowedArms = append(narrowedArms, nt)
						}
					}
				} else {
					narrowedArms = []*checker.Type{narrowed}
				}
				if len(narrowedArms) > 0 {
					matchedSet := map[string]bool{}
					var matchedCands []candArm
					allResolved := true
					for _, nArm := range narrowedArms {
						var armCands []candArm
						for _, ca := range withProp {
							td := c.typeByID[ca.armID]
							if td == nil {
								armCands = append(armCands, ca)
								continue
							}
							c.ensureTypePopulated(td)
							allPresent := true
							for _, f := range td.Fields {
								if !f.Optional && c.check.GetPropertyOfType(nArm, f.Name) == nil {
									allPresent = false
									break
								}
							}
							if allPresent {
								armCands = append(armCands, ca)
							}
						}
						if len(armCands) > 1 {
							// Disambiguate arms sharing identical field names first by exact AST declaration span
							// (preserving generic type arguments like `TaggedGen<i16>` even when TS erases `i16` to `number`),
							// then by instantiated checker property type + AST annotation.
							if pSym := c.check.GetPropertyOfType(nArm, propName); pSym != nil && pSym.ValueDeclaration != nil {
								declSpan := schema.NodeSpan(ast.GetSourceFileOfNode(pSym.ValueDeclaration), pSym.ValueDeclaration)
								if declSpan.File != "" && declSpan.End > declSpan.Start {
									var spanMatched []candArm
									for _, ca := range armCands {
										if td := c.typeByID[ca.armID]; td != nil && ca.fIdx >= 0 && ca.fIdx < len(td.Fields) && td.Fields[ca.fIdx].Span == declSpan {
											spanMatched = append(spanMatched, ca)
										}
									}
									if len(spanMatched) > 0 && len(spanMatched) < len(armCands) {
										armCands = spanMatched
									}
								}
							}
						}
						if len(armCands) > 1 {
							resolvedProp := ""
							if propCT := c.check.GetTypeOfPropertyOfType(nArm, propName); propCT != nil {
								if rp := c.resolveCheckerType(propCT, checkerSubst, 0); rp != "" && rp != "unknown" {
									for _, ca := range armCands {
										if ca.fType == rp {
											resolvedProp = rp
											break
										}
									}
								}
							}
							if resolvedProp == "" {
								if pSym := c.check.GetPropertyOfType(nArm, propName); pSym != nil && pSym.ValueDeclaration != nil {
									var astT *ast.Node
									switch pSym.ValueDeclaration.Kind {
									case ast.KindPropertySignature:
										astT = pSym.ValueDeclaration.AsPropertySignatureDeclaration().Type
									case ast.KindPropertyDeclaration:
										astT = pSym.ValueDeclaration.AsPropertyDeclaration().Type
									}
									if astT != nil {
										if rp := c.resolveTypeNode(astT, typeSubst, 0); rp != "" && rp != "unknown" {
											for _, ca := range armCands {
												if ca.fType == rp {
													resolvedProp = rp
													break
												}
											}
										}
									}
								}
							}
							if resolvedProp != "" {
								var refined []candArm
								for _, ca := range armCands {
									if ca.fType == resolvedProp {
										refined = append(refined, ca)
									}
								}
								if len(refined) > 0 {
									armCands = refined
								}
							}
						}
						if len(armCands) == 0 {
							allResolved = false
							break
						}
						for _, ca := range armCands {
							if !matchedSet[ca.armID] {
								matchedSet[ca.armID] = true
								matchedCands = append(matchedCands, ca)
							}
						}
					}
					if allResolved && len(matchedCands) > 0 && len(matchedCands) < len(withProp) {
						withProp = matchedCands
					}
					if len(withProp) == 1 {
						return withProp[0].fType, withProp[0].fIdx
					}
				}
			}
		}
	}
	armTypes := make([]string, len(withProp))
	for i, ca := range withProp {
		armTypes[i] = ca.fType
	}
	return types.CanonicalUnion(armTypes), -1
}

func (c *hirCompiler) resolveMemberField(ownerType, propName string) (string, int) {
	ownerType = types.RemoveNullishUnion(ownerType)
	if parts := types.SplitUnionTopLevel(ownerType); len(parts) > 1 {
		var armTypes []string
		for _, p := range parts {
			ft, _ := c.resolveMemberField(p, propName)
			if ft == "" || ft == "unknown" {
				return "unknown", -1
			}
			armTypes = append(armTypes, ft)
		}
		return types.CanonicalUnion(armTypes), -1
	}
	if td := c.typeByID[ownerType]; td != nil {
		c.ensureTypePopulated(td)
		for _, f := range td.Fields {
			if f.Name == propName {
				return f.Type, f.Index
			}
		}
		if getter := c.findMethod(td, propName, "getter"); getter != nil {
			if gfn := c.fnByID[getter.FunctionID]; gfn != nil {
				if r := c.ensureFunctionReturnType(gfn); r != "" && r != "unknown" {
					if strings.HasPrefix(td.ID, "ro:deep:") {
						r = c.makeDeepReadonlyType(r, 0)
					}
					return r, -1
				}
			}
			if getter.ReturnType != "" {
				r := getter.ReturnType
				if strings.HasPrefix(td.ID, "ro:deep:") {
					r = c.makeDeepReadonlyType(r, 0)
				}
				return r, -1
			}
		}
		if setter := c.findMethod(td, propName, "setter"); setter != nil {
			if sfn := c.fnByID[setter.FunctionID]; sfn != nil && len(sfn.Params) >= 2 {
				return sfn.Params[1].Type, -1
			}
			if len(setter.ParamTypes) > 0 {
				return setter.ParamTypes[0], -1
			}
		}
		if ov := c.structLitOpenVal[td.ID]; ov != "" {
			return ov, -1
		}
	}
	if _, v, ok := types.ParseTwoGenericArgs(ownerType, "Record"); ok {
		return v, -1
	}
	return "unknown", -1
}

// checkWriteOnlySetterRead rejects reading a property that only declares a setter (no field and no getter)
// on `ownerType` (or any arm of a union `ownerType`), preventing bogus `prop_get(..., fieldIndex: -1)`.
func (c *hirCompiler) checkWriteOnlySetterRead(ownerType, prop string, sf *ast.SourceFile, node *ast.Node) bool {
	clean := types.RemoveNullishUnion(ownerType)
	parts := types.SplitUnionTopLevel(clean)
	for _, p := range parts {
		td := c.typeByID[p]
		if td == nil {
			continue
		}
		c.ensureTypePopulated(td)
		if schema.FindFieldIndex(td, prop) < 0 && c.findMethod(td, prop, "getter") == nil && c.findMethod(td, prop, "setter") != nil {
			if len(parts) > 1 {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot read write-only setter property '%s.%s' on union '%s'", td.Name, prop, ownerType), sf, node)
			} else {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot read write-only setter property '%s.%s'", td.Name, prop), sf, node)
			}
			return true
		}
	}
	return false
}

// lowerMemberReadForDestr lowers a destructuring property read (`const { x } = src` or `({ x } = src)`),
// rejecting write-only setters and dispatching both single and union getters via `method_call` + `directCalls`.
func (c *hirCompiler) lowerMemberReadForDestr(srcExpr *schema.Expr, srcType, propName string, fb *hirFnBuild, sf *ast.SourceFile, node *ast.Node) (*schema.Expr, string, bool) {
	if c.checkWriteOnlySetterRead(srcType, propName, sf, node) {
		return nil, "undefined", true
	}
	sp := schema.NodeSpan(sf, node)
	clean := types.RemoveNullishUnion(srcType)
	if td := c.typeByID[clean]; td != nil {
		c.ensureTypePopulated(td)
		if getter := c.findMethod(td, propName, "getter"); getter != nil {
			if getter.FunctionID != "" {
				fb.directCalls[getter.FunctionID] = true
				if strings.HasPrefix(getter.FunctionID, "extern:") {
					fb.effects["host_call"] = true
				}
			}
			gRet := "unknown"
			if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
				if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
					gRet = r
				}
			} else if getter.ReturnType != "" {
				gRet = getter.ReturnType
			}
			if strings.HasPrefix(td.ID, "ro:deep:") && gRet != "" && gRet != "unknown" {
				gRet = c.makeDeepReadonlyType(gRet, 0)
			}
			return &schema.Expr{
				Kind: "method_call", Type: gRet, Name: propName, Target: getter.FunctionID,
				OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: srcExpr, Span: sp,
			}, gRet, false
		}
	} else if parts := types.SplitUnionTopLevel(clean); len(parts) > 1 {
		anyGetter := false
		allValid := true
		var armTypes []string
		for _, p := range parts {
			pTD := c.typeByID[p]
			if pTD == nil {
				allValid = false
				break
			}
			c.ensureTypePopulated(pTD)
			if getter := c.findMethod(pTD, propName, "getter"); getter != nil {
				anyGetter = true
				if getter.FunctionID != "" {
					fb.directCalls[getter.FunctionID] = true
					if strings.HasPrefix(getter.FunctionID, "extern:") {
						fb.effects["host_call"] = true
					}
				}
				rt := getter.ReturnType
				if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
					if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
						rt = r
					}
				}
				if strings.HasPrefix(pTD.ID, "ro:deep:") && rt != "" && rt != "unknown" {
					rt = c.makeDeepReadonlyType(rt, 0)
				}
				if rt == "" || rt == "unknown" {
					allValid = false
					break
				}
				armTypes = append(armTypes, rt)
			} else if ft, _ := c.resolveMemberField(pTD.ID, propName); ft != "" && ft != "unknown" {
				armTypes = append(armTypes, ft)
			} else {
				allValid = false
				break
			}
		}
		if allValid && anyGetter && len(armTypes) > 0 {
			retT := types.CanonicalUnion(armTypes)
			return &schema.Expr{
				Kind: "method_call", Type: retT, Name: propName, OwnerType: clean,
				Receiver: srcExpr, Span: sp,
			}, retT, false
		}
	}
	fType, fIdx := c.resolveMemberField(srcType, propName)
	if fIdx < 0 {
		if td := c.typeByID[clean]; td != nil && td.Kind == "struct_lit" && c.structLitOpenVal[td.ID] == "" {
			c.addError("r01-d-scalar-type", "r01-expressions", "types",
				fmt.Sprintf("property '%s' does not exist on object layout '%s'", propName, td.Name), sf, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, "undefined", true
		}
	}
	return &schema.Expr{
		Kind: "prop_get", Type: fType, Name: propName, OwnerType: srcType, FieldIndex: fIdx,
		Receiver: srcExpr, Span: sp,
	}, fType, false
}

// lowerAssignTargetExpr lowers a write-only assignment LHS (`p = other`, `[p] = [other]`),
// preserving the declared slot type of identifier bindings instead of CFA-narrowed read types.
func (c *hirCompiler) lowerAssignTargetExpr(node *ast.Node, scope *hirScope) *schema.Expr {
	unwrapped := node
	for unwrapped != nil && unwrapped.Kind == ast.KindParenthesizedExpression {
		unwrapped = unwrapped.AsParenthesizedExpression().Expression
	}
	if unwrapped != nil && unwrapped.Kind == ast.KindIdentifier {
		fb := scope.fn
		sp := schema.NodeSpan(fb.file, unwrapped)
		sym := c.resolveSymbol(c.check.GetSymbolAtLocation(unwrapped))
		name := unwrapped.Text()
		if b, defScope := scope.lookup(sym, name); b != nil {
			if defScope.fn != fb {
				capExpr := c.captureBinding(sym, b, defScope, fb, sp)
				capExpr.Type = b.typ
				return capExpr
			}
			if b.captured {
				return &schema.Expr{Kind: "env_var", Type: b.typ, Name: b.name, EnvDepth: 0, EnvSlot: b.envSlot, Span: sp}
			}
			return &schema.Expr{Kind: "local", Type: b.typ, Name: b.name, Span: sp}
		}
		if sym != nil {
			if g, ok := c.globalDecls[sym]; ok {
				gType := c.ensureGlobalType(g)
				if c.isManagedRefType(gType) {
					fb.effects["managed_ref"] = true
				}
				return &schema.Expr{Kind: "global", Type: gType, Name: g.Name, Target: g.ID, Span: sp}
			}
		}
	}
	return c.lowerExpr(node, "", scope)
}

func (c *hirCompiler) wrapOptionalMethodCallWithGuard(fb *hirFnBuild, recv *schema.Expr, ownerType, mname, fnSig string, mCall *schema.Expr, isOpt, unwrappedNonNull, optional bool, sp schema.Span) *schema.Expr {
	if !isOpt {
		if recv != nil && recv.Kind == "local" && strings.HasPrefix(recv.Name, "__opt_") {
			slotCheck := &schema.Expr{
				Kind: "non_null", Type: fnSig,
				Left: &schema.Expr{
					Kind: "prop_get", Type: types.AddUndefinedUnion(fnSig), Name: mname, OwnerType: ownerType, FieldIndex: -1,
					Receiver: recv, Span: sp,
				},
				Span: sp,
			}
			mCall.Receiver = recv
			mCall.Optional = false
			return &schema.Expr{Kind: "seq", Type: mCall.Type, Args: []*schema.Expr{slotCheck, mCall}, Span: sp}
		}
		tmpRecv := fb.allocTemp("recv", ownerType, sp)
		recvLocal := &schema.Expr{Kind: "local", Type: ownerType, Name: tmpRecv, Span: sp}
		recvAssign := &schema.Expr{Kind: "assign", Type: ownerType, Op: "=", Left: recvLocal, Right: recv, Span: sp}
		slotCheck := &schema.Expr{
			Kind: "non_null", Type: fnSig,
			Left: &schema.Expr{
				Kind: "prop_get", Type: types.AddUndefinedUnion(fnSig), Name: mname, OwnerType: ownerType, FieldIndex: -1,
				Receiver: recvLocal, Span: sp,
			},
			Span: sp,
		}
		mCall.Receiver = recvLocal
		mCall.Optional = false
		return &schema.Expr{Kind: "seq", Type: mCall.Type, Args: []*schema.Expr{recvAssign, slotCheck, mCall}, Span: sp}
	}
	if unwrappedNonNull && !optional {
		// `p?.om!()`: short-circuit to `undefined` when `p` is nullish, but trap via `non_null` slot check if `p` is present and `om` is missing!
		tmpRecv := fb.allocTemp("recv", recv.Type, sp)
		recvLocal := &schema.Expr{Kind: "local", Type: recv.Type, Name: tmpRecv, Span: sp}
		recvAssign := &schema.Expr{Kind: "assign", Type: recv.Type, Op: "=", Left: recvLocal, Right: recv, Span: sp}
		isNullCond := &schema.Expr{
			Kind: "binary", Op: "||", Type: "bool",
			Left:  &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "null", Type: "null", Span: sp}, Span: sp},
			Right: &schema.Expr{Kind: "binary", Op: "===", Type: "bool", Left: recvLocal, Right: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Span: sp},
			Span:  sp,
		}
		nonNullRecv := &schema.Expr{Kind: "local", Type: ownerType, Name: tmpRecv, Span: sp}
		slotCheck := &schema.Expr{
			Kind: "non_null", Type: fnSig,
			Left: &schema.Expr{
				Kind: "prop_get", Type: types.AddUndefinedUnion(fnSig), Name: mname, OwnerType: ownerType, FieldIndex: -1,
				Receiver: nonNullRecv, Span: sp,
			},
			Span: sp,
		}
		innerRet := removeUndefinedUnion(mCall.Type)
		if innerRet == "" || innerRet == "never" {
			innerRet = mCall.Type
		}
		mCall.Receiver = nonNullRecv
		mCall.Optional = false
		mCall.Type = innerRet
		elseBranch := &schema.Expr{Kind: "seq", Type: innerRet, Args: []*schema.Expr{slotCheck, mCall}, Span: sp}
		retT := types.AddUndefinedUnion(innerRet)
		tern := &schema.Expr{
			Kind: "ternary", Type: retT,
			Cond: isNullCond, Then: &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}, Else: elseBranch,
			Span: sp,
		}
		return &schema.Expr{Kind: "seq", Type: retT, Args: []*schema.Expr{recvAssign, tern}, Span: sp}
	}
	return mCall
}

func (c *hirCompiler) findMethod(td *schema.TypeDecl, name, kind string) *schema.MethodSlot {
	if td == nil {
		return nil
	}
	c.ensureTypePopulated(td)
	for i := range td.Methods {
		if td.Methods[i].Name == name && td.Methods[i].Kind == kind {
			return &td.Methods[i]
		}
	}
	return nil
}

func (c *hirCompiler) findStaticMethodInHierarchy(td *schema.TypeDecl, name, kind string) *schema.MethodSlot {
	visited := map[string]bool{}
	for cur := td; cur != nil && !visited[cur.ID]; {
		visited[cur.ID] = true
		c.ensureTypePopulated(cur)
		if m := c.findMethod(cur, name, kind); m != nil {
			return m
		}
		if cur.BaseClass == "" {
			break
		}
		cur = c.typeByID[cur.BaseClass]
	}
	return nil
}

func (c *hirCompiler) findStaticMemberOnClassDecl(clsDecl *ast.Node, prop, kind string) (*schema.Function, *schema.MethodSlot) {
	visited := map[*ast.Node]bool{}
	for cur := clsDecl; cur != nil && !visited[cur]; {
		visited[cur] = true
		if cur.Kind != ast.KindClassDeclaration {
			break
		}
		cd := cur.AsClassDeclaration()
		if cd.Name() != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name())); sym != nil {
				if td, ok := c.typeBySym[sym]; ok && td != nil {
					if slot := c.findStaticMethodInHierarchy(td, prop, kind); slot != nil {
						return c.fnByID[slot.FunctionID], slot
					}
					return nil, nil
				}
			}
		}
		// Generic class declaration: check its own static members first!
		if cd.Members != nil {
			for _, m := range cd.Members.Nodes {
				if !schema.HasStaticModifier(m) || m.Name() == nil {
					continue
				}
				mname, ok := schema.SafePropNameText(m.Name())
				if !ok {
					continue
				}
				mname = schema.ClassMemberKey(cur, mname)
				if mname != prop {
					continue
				}
				switch kind {
				case "static_getter":
					if m.Kind == ast.KindGetAccessor {
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
							if hf := c.staticGetterBySym[mSym]; hf != nil {
								return hf, nil
							}
						}
					}
				case "static_setter":
					if m.Kind == ast.KindSetAccessor {
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
							if hf := c.staticSetterBySym[mSym]; hf != nil {
								return hf, nil
							}
						}
					}
				case "static_method":
					if m.Kind == ast.KindMethodDeclaration {
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
							if hf := c.fnBySym[mSym]; hf != nil {
								return hf, nil
							}
						}
					}
				}
			}
		}
		// Walk `extends` base class declaration (supports `class GenSub<T> extends Base`!)
		var nextBase *ast.Node
		if cd.HeritageClauses != nil {
			for _, hcNode := range cd.HeritageClauses.Nodes {
				hc := hcNode.AsHeritageClause()
				if hc.Token == ast.KindExtendsKeyword && hc.Types != nil && len(hc.Types.Nodes) > 0 {
					ewt := hc.Types.Nodes[0].AsExpressionWithTypeArguments()
					if bSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression)); bSym != nil {
						nextBase = c.classDecls[bSym]
					}
				}
			}
		}
		cur = nextBase
	}
	return nil, nil
}

func isPureStaticClassPath(expr *ast.Node) bool {
	for expr != nil && expr.Kind == ast.KindParenthesizedExpression {
		expr = expr.AsParenthesizedExpression().Expression
	}
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		return true
	case ast.KindPropertyAccessExpression:
		return isPureStaticClassPath(expr.AsPropertyAccessExpression().Expression)
	default:
		return false
	}
}

func hasCtorTypeArm(t string) bool {
	for _, arm := range types.SplitUnionTopLevel(t) {
		if strings.HasPrefix(arm, "ctor:") {
			return true
		}
	}
	return false
}

// resolveStaticClassAliasSym resolves a pure, side-effect-free class reference or immutable `const` class alias
// (`Counter`, `(Counter)`, `ns.Counter`, `const C = Counter; C`) to its class symbol.
// Call expressions, conditionals, and mutable `let` bindings always return nil.
func (c *hirCompiler) resolveStaticClassAliasSym(expr *ast.Node, depth int) *ast.Symbol {
	if expr == nil || depth > 8 {
		return nil
	}
	for expr != nil && expr.Kind == ast.KindParenthesizedExpression {
		expr = expr.AsParenthesizedExpression().Expression
	}
	if expr == nil || !isPureStaticClassPath(expr) {
		return nil
	}
	var sym *ast.Symbol
	if expr.Kind == ast.KindPropertyAccessExpression {
		pa := expr.AsPropertyAccessExpression()
		sym = c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
		if sym == nil {
			sym = c.resolveSymbol(c.check.GetSymbolAtLocation(expr))
		}
	} else {
		sym = c.resolveSymbol(c.check.GetSymbolAtLocation(expr))
	}
	if sym == nil {
		return nil
	}
	if _, ok := c.typeBySym[sym]; ok {
		return sym
	}
	if _, ok := c.classDecls[sym]; ok {
		return sym
	}
	if sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindVariableDeclaration {
		vd := sym.ValueDeclaration.AsVariableDeclaration()
		if vd.Initializer != nil && sym.ValueDeclaration.Parent != nil &&
			sym.ValueDeclaration.Parent.Kind == ast.KindVariableDeclarationList &&
			sym.ValueDeclaration.Parent.Flags&ast.NodeFlagsConst != 0 {
			return c.resolveStaticClassAliasSym(vd.Initializer, depth+1)
		}
	}
	return nil
}

func (c *hirCompiler) resolveStaticAccessor(pa *ast.PropertyAccessExpression, prop string) (*schema.Function, *schema.Function, *schema.MethodSlot, *schema.MethodSlot) {
	var getterFn, setterFn *schema.Function
	var getterSlot, setterSlot *schema.MethodSlot
	recvSym := c.resolveStaticClassAliasSym(pa.Expression, 0)
	if recvSym == nil {
		return nil, nil, nil, nil
	}
	if td, ok := c.typeBySym[recvSym]; ok && td != nil {
		if sg := c.findStaticMethodInHierarchy(td, prop, "static_getter"); sg != nil {
			getterSlot = sg
			getterFn = c.fnByID[sg.FunctionID]
		}
		if ss := c.findStaticMethodInHierarchy(td, prop, "static_setter"); ss != nil {
			setterSlot = ss
			setterFn = c.fnByID[ss.FunctionID]
		}
	} else if clsDecl, ok := c.classDecls[recvSym]; ok && clsDecl != nil {
		getterFn, getterSlot = c.findStaticMemberOnClassDecl(clsDecl, prop, "static_getter")
		setterFn, setterSlot = c.findStaticMemberOnClassDecl(clsDecl, prop, "static_setter")
	}
	if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); mSym != nil {
		if getterFn == nil && getterSlot == nil {
			if g := c.staticGetterBySym[mSym]; g != nil {
				getterFn = g
			}
		}
		if setterFn == nil && setterSlot == nil {
			if s := c.staticSetterBySym[mSym]; s != nil {
				setterFn = s
			}
		}
	}
	return getterFn, setterFn, getterSlot, setterSlot
}

func (c *hirCompiler) lowerPropAccess(node *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	return c.lowerPropAccessWithRecv(node, scope, sp, nil, false)
}

func (c *hirCompiler) lowerPropAccessWithRecv(node *ast.Node, scope *hirScope, sp schema.Span, recvOverride *schema.Expr, outerChainGuarded bool) *schema.Expr {
	pa := node.AsPropertyAccessExpression()
	fb := scope.fn
	prop := c.propAccessMemberName(pa.Name())
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))

	if recvOverride == nil {
		// 0. `super.<getter>` access (including inside arrow closures capturing outer `this`!)
		if pa.Expression.Kind == ast.KindSuperKeyword {
			if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
				if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
					if getter := c.findMethod(baseTD, prop, "getter"); getter != nil {
						if getter.FunctionID != "" {
							fb.directCalls[getter.FunctionID] = true
						}
						retT := "unknown"
						if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
							retT = c.ensureFunctionReturnType(gFn)
						} else if getter.ReturnType != "" {
							retT = getter.ReturnType
						}
						var recvExpr *schema.Expr
						if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
							recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
						} else {
							recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
						}
						return &schema.Expr{
							Kind: "super_method", Type: retT, Name: prop, Target: getter.FunctionID,
							OwnerType: baseTD.ID, Receiver: recvExpr, Span: sp,
						}
					}
				}
			}
		}

		// 1. Constant enum member folding (`Dir.Down`, `Tag.Ok`, `ns.Dir.Up`)
		constVal := c.check.GetConstantValue(node)
		if constVal == nil {
			if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); mSym != nil && mSym.ValueDeclaration != nil && mSym.ValueDeclaration.Kind == ast.KindEnumMember {
				constVal = c.check.GetConstantValue(mSym.ValueDeclaration)
			}
		}
		if constVal != nil {
			switch v := constVal.(type) {
			case string:
				fb.effects["managed_ref"] = true
				return makeStrLitExpr(v, sp)
			case jsnum.Number:
				fv := float64(v)
				if float64(int64(fv)) == fv && fv >= -2147483648 && fv <= 2147483647 {
					return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: strconv.FormatInt(int64(fv), 10), Span: sp}
				}
				return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: strconv.FormatFloat(fv, 'g', -1, 64), FloatBits: fmt.Sprintf("%016x", math.Float64bits(fv)), Span: sp}
			case float64:
				if float64(int64(v)) == v && v >= -2147483648 && v <= 2147483647 {
					return &schema.Expr{Kind: "int_lit", Type: "i32", IntVal: strconv.FormatInt(int64(v), 10), Span: sp}
				}
				return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: strconv.FormatFloat(v, 'g', -1, 64), FloatBits: fmt.Sprintf("%016x", math.Float64bits(v)), Span: sp}
			}
		}

		// 2. Builtin Math / Number constants (ONLY when not lexically shadowed!)
		if pa.Expression.Kind == ast.KindIdentifier {
			baseName := pa.Expression.Text()
			baseSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Expression))
			if b, _ := scope.lookup(baseSym, baseName); b == nil && c.isPreludeBuiltin(pa.Expression) {
				if baseName == "Math" {
					switch prop {
					case "PI":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "3.141592653589793", FloatBits: "400921fb54442d18", Span: sp}
					case "E":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "2.718281828459045", FloatBits: "4005bf0a8b145769", Span: sp}
					case "SQRT2":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "1.4142135623730951", FloatBits: "3ff6a09e667f3bcc", Span: sp}
					case "LN2":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "0.6931471805599453", FloatBits: "3fe62e42fefa39ef", Span: sp}
					case "LN10":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "2.302585092994046", FloatBits: "40026bb1bbb55516", Span: sp}
					}
				}
				if baseName == "Number" {
					switch prop {
					case "NaN":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "NaN", FloatBits: "7ff8000000000000", Span: sp}
					case "POSITIVE_INFINITY":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "Infinity", FloatBits: "7ff0000000000000", Span: sp}
					case "NEGATIVE_INFINITY":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "-Infinity", FloatBits: "fff0000000000000", Span: sp}
					case "MAX_SAFE_INTEGER":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "9007199254740991", FloatBits: "433fffffffffffff", Span: sp}
					case "MIN_SAFE_INTEGER":
						return &schema.Expr{Kind: "float_lit", Type: "f64", FloatVal: "-9007199254740991", FloatBits: "c33fffffffffffff", Span: sp}
					}
				}
				if baseName == "Stage" {
					if res, ok := c.tryLowerStageConst(prop, sp); ok {
						return res
					}
				}
				if baseName == "Math" || baseName == "Number" || baseName == "console" || baseName == "JsonCodec" || baseName == "BinaryCodec" || baseName == "VersionedCodec" {
					c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
						fmt.Sprintf("prelude intrinsic '%s.%s' must be called directly, not passed as a first-class value", baseName, prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
			}
		}

		// 3. Static class property/getter or namespace member (`Counter.base`, `Vec.s`, `GenBox.s`, `ns.foo`, `pkg.extFn`)
		if sGetterFn, _, sGetterSlot, _ := c.resolveStaticAccessor(pa, prop); sGetterFn != nil || sGetterSlot != nil {
			getterID := ""
			retT := "unknown"
			if sGetterFn != nil {
				getterID = sGetterFn.ID
				if r := c.ensureFunctionReturnType(sGetterFn); r != "" && r != "unknown" {
					retT = r
				}
			} else if sGetterSlot != nil {
				getterID = sGetterSlot.FunctionID
				if sGetterSlot.ReturnType != "" {
					retT = sGetterSlot.ReturnType
				}
			}
			if getterID != "" {
				fb.directCalls[getterID] = true
				if strings.HasPrefix(getterID, "extern:") {
					fb.effects["host_call"] = true
				}
			}
			if c.isManagedRefType(retT) {
				fb.effects["managed_ref"] = true
			}
			optStatic := pa.QuestionDotToken != nil || ast.IsOptionalChain(node)
			if optStatic {
				retT = types.AddUndefinedUnion(retT)
			} else {
				retT = c.narrowNullishByCFA(node, retT)
			}
			return &schema.Expr{Kind: "call", Type: retT, Name: prop, Target: getterID, Optional: optStatic, Span: sp}
		}
		if node != nil && c.resolveStaticClassAliasSym(node, 0) != nil {
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("class constructor '%s' cannot be used as a runtime first-class value; construct directly with 'new' or access static members", prop), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		if sym != nil {
			if g, ok := c.globalDecls[sym]; ok {
				if decl := c.globalDeclByID[g.ID]; decl != nil && decl.Kind == ast.KindPropertyDeclaration && schema.HasStaticModifier(decl) && c.resolveStaticClassAliasSym(pa.Expression, 0) == nil {
					c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
						fmt.Sprintf("dynamic static field access '.%s' on non-constant class expression is unsupported", prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
				gType := c.ensureGlobalType(g)
				fb.effects["read:"+g.Name] = true
				if c.isManagedRefType(gType) {
					fb.effects["managed_ref"] = true
				}
				return &schema.Expr{Kind: "global", Type: gType, Name: g.Name, Target: g.ID, Span: sp}
			}
			if fnDecl, ok := c.funcDecls[sym]; ok {
				if fd := fnDecl.AsFunctionDeclaration(); fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
						fmt.Sprintf("generic function '%s' cannot be detached as an uninstantiated first-class value; wrap in an arrow function", prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
			}
			if hf, ok := c.fnBySym[sym]; ok {
				c.ensureFunctionReturnType(hf)
				fb.directCalls[hf.ID] = true
				fb.effects["managed_ref"] = true
				return &schema.Expr{Kind: "fn_ref", Type: fnSignatureType(hf), Name: hf.Name, Target: hf.ID, Span: sp}
			}
			if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
				if fd := ambDecl.AsFunctionDeclaration(); fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
						fmt.Sprintf("generic function '%s' cannot be detached as an uninstantiated first-class value; wrap in an arrow function", prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
				sigT, ambName, ambID := c.ambientFuncSignature(ambDecl)
				fb.effects["host_call"] = true
				fb.effects["managed_ref"] = true
				return &schema.Expr{Kind: "fn_ref", Type: sigT, Name: ambName, Target: ambID, Span: sp}
			}
			if sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(sym.ValueDeclaration) {
				if md := sym.ValueDeclaration.AsMethodDeclaration(); md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
						fmt.Sprintf("generic static method '%s' cannot be detached as an uninstantiated first-class value; wrap in an arrow function", prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
			}
		}
		// Static class method reference (`Counter.check`, `(Counter).check`, `const C = Counter; C.check`, `Sub.baseStatic`, `GenBox.make`) -> first-class `fn_ref`
		emitStaticFnRef := func(sFn *schema.Function, sSlot *schema.MethodSlot) *schema.Expr {
			targetID, fnName, sigT := "", prop, ""
			if sFn != nil {
				c.ensureFunctionReturnType(sFn)
				targetID, fnName, sigT = sFn.ID, sFn.Name, fnSignatureType(sFn)
			} else if sSlot != nil {
				targetID, fnName = sSlot.FunctionID, sSlot.Name
				sigT = types.FormatFnSigType(sSlot.ParamTypes, sSlot.ReturnType)
			}
			if targetID != "" {
				fb.directCalls[targetID] = true
				if strings.HasPrefix(targetID, "extern:") {
					fb.effects["host_call"] = true
				}
				fb.effects["managed_ref"] = true
				return &schema.Expr{Kind: "fn_ref", Type: sigT, Name: fnName, Target: targetID, Span: sp}
			}
			return nil
		}
		tryStaticOwnerSym := func(ownerSym *ast.Symbol) *schema.Expr {
			if ownerSym == nil {
				return nil
			}
			if td, ok := c.typeBySym[ownerSym]; ok {
				c.ensureTypePopulated(td)
				if sm := c.findStaticMethodInHierarchy(td, prop, "static_method"); sm != nil {
					if res := emitStaticFnRef(c.fnByID[sm.FunctionID], sm); res != nil {
						return res
					}
				}
			} else if clsDecl, isGenCls := c.classDecls[ownerSym]; isGenCls && clsDecl != nil {
				if sFn, sSlot := c.findStaticMemberOnClassDecl(clsDecl, prop, "static_method"); sFn != nil || sSlot != nil {
					if res := emitStaticFnRef(sFn, sSlot); res != nil {
						return res
					}
				}
			}
			return nil
		}
		if ownerSym := c.resolveStaticClassAliasSym(pa.Expression, 0); ownerSym != nil {
			if res := tryStaticOwnerSym(ownerSym); res != nil {
				return res
			}
		}
		if sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindMethodDeclaration && schema.HasStaticModifier(sym.ValueDeclaration) {
			c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
				fmt.Sprintf("static method '%s' cannot be detached from a dynamic or non-constant class expression; reference the class directly or wrap in an arrow function", prop), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}

	}

	var recv *schema.Expr
	if recvOverride != nil {
		recv = recvOverride
	} else {
		recv = c.lowerExpr(pa.Expression, "", scope)
	}
	optional := !outerChainGuarded && (pa.QuestionDotToken != nil || ast.IsOptionalChain(node))
	baseType := recv.Type
	if optional {
		baseType = types.RemoveNullishUnion(baseType)
	}
	baseType = c.narrowUnionTypeByCFA(baseType, pa.Expression, fb.typeSubst, fb.checkerSubst)
	if optional && (baseType == "" || baseType == "never" || baseType == "null" || baseType == "undefined") {
		return &schema.Expr{
			Kind: "seq",
			Type: "undefined",
			Args: []*schema.Expr{recv, {Kind: "undef", Type: "undefined", Span: sp}},
			Span: sp,
		}
	}
	if recvOverride == nil && c.symMayBeMutatedByInterveningCall(pa.Expression) {
		if !optional && types.RemoveNullishUnion(recv.Type) != recv.Type {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot access property '%s' on nullable captured/global '%s' after an intervening call; re-check nullability or bind to a local const", prop, recv.Type), fb.file, node)
		} else if uParts := types.SplitUnionTopLevel(baseType); len(uParts) > 1 {
			missingOnArm := false
			for _, p := range uParts {
				if p == "null" || p == "undefined" {
					continue
				}
				if _, _, okB := compat.ResolveBuiltinField(p, prop); okB {
					continue
				}
				if ft, _ := c.resolveMemberField(p, prop); ft != "" && ft != "unknown" {
					continue
				}
				if pTD := c.typeByID[p]; pTD != nil {
					c.ensureTypePopulated(pTD)
					if c.findMethod(pTD, prop, "getter") != nil || c.findMethod(pTD, prop, "method") != nil {
						continue
					}
				}
				missingOnArm = true
				break
			}
			if missingOnArm {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot rely on narrowed variant property '%s' of mutable captured/global union '%s' across an intervening call; re-check discriminant or bind to a local const", prop, baseType), fb.file, node)
			}
		} else if cleanBase := types.RemoveNullishUnion(baseType); cleanBase != "" {
			hasOnBase := false
			if _, _, okB := compat.ResolveBuiltinField(cleanBase, prop); okB {
				hasOnBase = true
			} else if ft, fIdx := c.resolveMemberField(cleanBase, prop); (ft != "" && ft != "unknown") || fIdx >= 0 {
				hasOnBase = true
			} else if pTD := c.typeByID[cleanBase]; pTD != nil {
				c.ensureTypePopulated(pTD)
				if c.findMethod(pTD, prop, "getter") != nil || c.findMethod(pTD, prop, "method") != nil || c.structLitOpenVal[pTD.ID] != "" {
					hasOnBase = true
				}
			} else if types.IsKnownBuiltinContainer(cleanBase) {
				if _, _, okBM := compat.ResolveBuiltinMethod(cleanBase, prop); okBM {
					hasOnBase = true
				}
			}
			if !hasOnBase && (cleanBase == "unknown" || c.typeByID[cleanBase] != nil) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot rely on narrowed property '%s' of mutable captured/global/field '%s' across an intervening call; re-check narrowing or bind to a local const", prop, baseType), fb.file, node)
			}
		}
	}
	if c.isManagedRefType(baseType) {
		fb.effects["managed_ref"] = true
	}

	// Builtin `.length`, `.byteLength`, `.size`, `.value` (UniformBuffer)
	wrapOptType := func(t string) string {
		if optional {
			return types.AddUndefinedUnion(t)
		}
		return t
	}
	if prop == "length" {
		allIdx, allStr := allArmsIndexableLength(baseType)
		if allStr {
			return &schema.Expr{Kind: "str_op", Op: "length", Type: wrapOptType("i32"), Receiver: recv, Optional: optional, Span: sp}
		}
		if allIdx {
			return &schema.Expr{Kind: "arr_op", Op: "length", Type: wrapOptType("u32"), Receiver: recv, Optional: optional, Span: sp}
		}
	}
	if res, ok := c.tryLowerVecScratchPropAccess(baseType, prop, recv, optional, sp); ok {
		return res
	}
	if res, ok := c.tryLowerP0P1PropAccess(baseType, prop, recv, optional, sp); ok {
		return res
	}
	if res, ok := c.tryLowerP4PropAccess(baseType, prop, recv, optional, sp, fb); ok {
		return res
	}
	if prop == "byteLength" && baseType == "StringView" {
		return &schema.Expr{Kind: "string_view", Op: "byte_length", Type: wrapOptType("u32"), Receiver: recv, Optional: optional, Span: sp}
	}
	if prop == "size" {
		if _, _, ok := types.ParseTwoGenericArgs(baseType, "Map"); ok {
			return &schema.Expr{Kind: "map_op", Op: "size", Type: wrapOptType("i32"), Receiver: recv, Optional: optional, Span: sp}
		}
		if _, _, ok := types.ParseTwoGenericArgs(baseType, "ReadonlyMap"); ok {
			return &schema.Expr{Kind: "map_op", Op: "size", Type: wrapOptType("i32"), Receiver: recv, Optional: optional, Span: sp}
		}
		if _, ok := types.ParseGenericArg(baseType, "Set"); ok {
			return &schema.Expr{Kind: "set_op", Op: "size", Type: wrapOptType("i32"), Receiver: recv, Optional: optional, Span: sp}
		}
		if _, ok := types.ParseGenericArg(baseType, "ReadonlySet"); ok {
			return &schema.Expr{Kind: "set_op", Op: "size", Type: wrapOptType("i32"), Receiver: recv, Optional: optional, Span: sp}
		}
	}
	if prop == "value" {
		if elem, ok := types.ParseGenericArg(baseType, "UniformBuffer"); ok {
			return &schema.Expr{Kind: "prop_get", Type: wrapOptType(elem), Name: "value", OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}
		}
	}
	if res, ok := c.tryLowerGpuV3PropAccess(baseType, prop, recv, optional, sp); ok {
		return res
	}
	if _, ok := types.ParseGenericArg(baseType, "Handle"); ok {
		if prop == "index" {
			return &schema.Expr{Kind: "prop_get", Type: wrapOptType("u32"), Name: "index", OwnerType: baseType, FieldIndex: 0, Receiver: recv, Optional: optional, Span: sp}
		}
		if prop == "generation" {
			return &schema.Expr{Kind: "prop_get", Type: wrapOptType("u32"), Name: "generation", OwnerType: baseType, FieldIndex: 1, Receiver: recv, Optional: optional, Span: sp}
		}
	}

	// Getter invocation (`h.val` and optional `h?.val`, including inherited, interface, union, & abstract getters!)
	if td := c.typeByID[baseType]; td != nil {
		c.ensureTypePopulated(td)
		if getter := c.findMethod(td, prop, "getter"); getter != nil {
			if getter.FunctionID != "" {
				fb.directCalls[getter.FunctionID] = true
				if strings.HasPrefix(getter.FunctionID, "extern:") {
					fb.effects["host_call"] = true
				}
			}
			gFn := c.fnByID[getter.FunctionID]
			retT := "unknown"
			if gFn != nil {
				retT = c.ensureFunctionReturnType(gFn)
			} else if getter.ReturnType != "" {
				retT = getter.ReturnType
			}
			if strings.HasPrefix(td.ID, "ro:deep:") && retT != "" && retT != "unknown" {
				retT = c.makeDeepReadonlyType(retT, 0)
			}
			if optional {
				retT = types.AddUndefinedUnion(retT)
			} else {
				retT = c.narrowNullishByCFA(node, retT)
			}
			return &schema.Expr{
				Kind: "method_call", Type: retT, Name: prop, Target: getter.FunctionID,
				OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: recv, Optional: optional, Span: sp,
			}
		}
		if c.checkWriteOnlySetterRead(td.ID, prop, fb.file, node) {
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
	} else if parts := types.SplitUnionTopLevel(baseType); len(parts) > 1 {
		if c.checkWriteOnlySetterRead(baseType, prop, fb.file, node) {
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		anyGetter := false
		allValid := true
		var armTypes []string
		for _, p := range parts {
			pTD := c.typeByID[p]
			if pTD == nil {
				allValid = false
				break
			}
			c.ensureTypePopulated(pTD)
			if getter := c.findMethod(pTD, prop, "getter"); getter != nil {
				anyGetter = true
				if getter.FunctionID != "" {
					fb.directCalls[getter.FunctionID] = true
					if strings.HasPrefix(getter.FunctionID, "extern:") {
						fb.effects["host_call"] = true
					}
				}
				rt := getter.ReturnType
				if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
					if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
						rt = r
					}
				}
				if strings.HasPrefix(pTD.ID, "ro:deep:") && rt != "" && rt != "unknown" {
					rt = c.makeDeepReadonlyType(rt, 0)
				}
				if rt == "" || rt == "unknown" {
					allValid = false
					break
				}
				armTypes = append(armTypes, rt)
			} else if ft, _ := c.resolveMemberField(pTD.ID, prop); ft != "" && ft != "unknown" {
				armTypes = append(armTypes, ft)
			} else {
				allValid = false
				break
			}
		}
		if allValid && anyGetter && len(armTypes) > 0 {
			retT := types.CanonicalUnion(armTypes)
			if optional {
				retT = types.AddUndefinedUnion(retT)
			} else {
				retT = c.narrowNullishByCFA(node, retT)
			}
			return &schema.Expr{
				Kind: "method_call", Type: retT, Name: prop, OwnerType: baseType,
				Receiver: recv, Optional: optional, Span: sp,
			}
		}
	}

	// Reject detached instance/interface/union/builtin method tear-offs (`const f = c.check;`, `run(arr.push)`)
	// instead of silently emitting a bogus `prop_get` (`fieldIndex: -1`) that drops `this`!
	// Exception: pure presence guards (`if (p.m !== undefined)`, `if (p.m)`, `!p.m`, `typeof p.m`) on optional method slots.
	var isOptionalMethodPresenceCheck func(n *ast.Node) bool
	isOptionalMethodPresenceCheck = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		cur := n
		for cur.Parent != nil && cur.Parent.Kind == ast.KindParenthesizedExpression {
			cur = cur.Parent
		}
		parent := cur.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindBinaryExpression:
			be := parent.AsBinaryExpression()
			switch be.OperatorToken.Kind {
			case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
				ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
				other := be.Right
				if cur == be.Right {
					other = be.Left
				}
				for other != nil && other.Kind == ast.KindParenthesizedExpression {
					other = other.AsParenthesizedExpression().Expression
				}
				return other != nil && (other.Kind == ast.KindNullKeyword || other.Kind == ast.KindVoidExpression || (other.Kind == ast.KindIdentifier && other.Text() == "undefined"))
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
				return isOptionalMethodPresenceCheck(parent)
			}
		case ast.KindPrefixUnaryExpression:
			return parent.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken
		case ast.KindIfStatement:
			return parent.AsIfStatement().Expression == cur
		case ast.KindWhileStatement:
			return parent.AsWhileStatement().Expression == cur
		case ast.KindDoStatement:
			return parent.AsDoStatement().Expression == cur
		case ast.KindForStatement:
			return parent.AsForStatement().Condition == cur
		case ast.KindConditionalExpression:
			return parent.AsConditionalExpression().Condition == cur
		case ast.KindTypeOfExpression:
			return true
		}
		return false
	}
	if td := c.typeByID[baseType]; td != nil {
		mSlot := c.findMethod(td, prop, "method")
		if mSlot != nil && (mSlot.Optional || optional) && isOptionalMethodPresenceCheck(node) {
			ps, rt := c.resolveMethodSlotSig(*mSlot)
			kind := "prop_get"
			if optional {
				kind = "opt_prop"
			}
			return &schema.Expr{
				Kind: kind, Type: types.AddUndefinedUnion(types.FormatFnSigType(ps, rt)), Name: prop, OwnerType: baseType, FieldIndex: -1,
				Receiver: recv, Optional: optional, Span: sp,
			}
		}
		isDetachedMethod := mSlot != nil
		if !isDetachedMethod && schema.FindFieldIndex(td, prop) < 0 && sym != nil && sym.ValueDeclaration != nil {
			if (sym.ValueDeclaration.Kind == ast.KindMethodDeclaration && !schema.HasStaticModifier(sym.ValueDeclaration)) ||
				sym.ValueDeclaration.Kind == ast.KindMethodSignature {
				isDetachedMethod = true
			}
		}
		if isDetachedMethod {
			c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
				fmt.Sprintf("instance method '%s.%s' cannot be detached as a first-class function value; wrap in an arrow function", td.Name, prop), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
	} else if parts := types.SplitUnionTopLevel(baseType); len(parts) > 1 {
		var armMethodTypes []string
		var armGetterSlots []*schema.MethodSlot
		sawMethod := false
		anyOptionalOrNullable := optional
		allCallableOrNullish := true
		firstMethodOwner := ""
		for _, p := range parts {
			if p == "null" || p == "undefined" {
				anyOptionalOrNullable = true
				armMethodTypes = append(armMethodTypes, p)
				continue
			}
			if pTD := c.typeByID[p]; pTD != nil {
				c.ensureTypePopulated(pTD)
				if ms := c.findMethod(pTD, prop, "method"); ms != nil {
					sawMethod = true
					if firstMethodOwner == "" {
						firstMethodOwner = pTD.Name
					}
					ps, rt := c.resolveMethodSlotSig(*ms)
					sigT := types.FormatFnSigType(ps, rt)
					if ms.Optional {
						anyOptionalOrNullable = true
						sigT = types.AddUndefinedUnion(sigT)
					}
					armMethodTypes = append(armMethodTypes, sigT)
				} else if found, fType, _, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown := c.resolveCallableMemberField(pTD, prop); found {
					if hasNonCallable || hasUnknown {
						allCallableOrNullish = false
					} else {
						if getterSlot != nil {
							armGetterSlots = append(armGetterSlots, getterSlot)
						}
						if hasNullish {
							anyOptionalOrNullable = true
						}
						if len(arms) > 0 {
							armMethodTypes = append(armMethodTypes, fType)
						} else if hasNullish {
							armMethodTypes = append(armMethodTypes, "undefined")
						}
					}
				} else {
					anyOptionalOrNullable = true
					armMethodTypes = append(armMethodTypes, "undefined")
				}
			} else if types.IsKnownBuiltinContainer(p) {
				if _, _, okBM := compat.ResolveBuiltinMethod(p, prop); okBM {
					c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
						fmt.Sprintf("builtin method '%s.%s' cannot be detached as a first-class function value; wrap in an arrow function", p, prop), fb.file, node)
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
				allCallableOrNullish = false
			} else {
				allCallableOrNullish = false
			}
		}
		if sawMethod {
			if allCallableOrNullish && anyOptionalOrNullable && isOptionalMethodPresenceCheck(node) {
				for _, gs := range armGetterSlots {
					if gs.FunctionID != "" {
						fb.directCalls[gs.FunctionID] = true
						if strings.HasPrefix(gs.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
				}
				kind := "prop_get"
				if optional {
					kind = "opt_prop"
				}
				return &schema.Expr{
					Kind: kind, Type: types.CanonicalUnion(armMethodTypes), Name: prop, OwnerType: baseType, FieldIndex: -1,
					Receiver: recv, Optional: optional, Span: sp,
				}
			}
			c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
				fmt.Sprintf("instance method '%s.%s' cannot be detached as a first-class function value; wrap in an arrow function", firstMethodOwner, prop), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
	} else if types.IsKnownBuiltinContainer(baseType) {
		if _, _, okBM := compat.ResolveBuiltinMethod(baseType, prop); okBM {
			c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
				fmt.Sprintf("builtin method '%s.%s' cannot be detached as a first-class function value; wrap in an arrow function", baseType, prop), fb.file, node)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
	}

	if baseType == "unknown" {
		c.addError("r01-unknown-narrowing", "r01-types", "types",
			fmt.Sprintf("cannot access property '%s' on unnarrowed 'unknown' value; narrow with 'instanceof' or 'typeof' first", prop), fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
	}

	fType, fIdx := c.resolveNarrowedMemberField(baseType, prop, pa.Expression, fb.typeSubst, fb.checkerSubst)
	if fType == "unknown" {
		fType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
	}
	if hasCtorTypeArm(baseType) && fIdx < 0 {
		c.addError("r01-unsupported-method-tearoff", "r01-expressions", "lowering",
			fmt.Sprintf("constructor member '%s.%s' cannot be detached dynamically as a property access; reference the class directly or wrap in an arrow function", baseType, prop), fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	kind := "prop_get"
	if optional {
		kind = "opt_prop"
		fType = types.AddUndefinedUnion(fType)
	} else {
		fType = c.narrowNullishByCFA(node, fType)
	}
	if fIdx < 0 && prelude.ScalarTypes[types.RemoveNullishUnion(baseType)] {
		c.addError("r01-d-scalar-type", "r01-expressions", "types",
			fmt.Sprintf("cannot access property '%s' on fixed-width scalar '%s'", prop, baseType), fb.file, node)
	} else if fIdx < 0 {
		if td := c.typeByID[types.RemoveNullishUnion(baseType)]; td != nil && td.Kind == "struct_lit" && c.structLitOpenVal[td.ID] == "" {
			c.addError("r01-d-scalar-type", "r01-expressions", "types",
				fmt.Sprintf("property '%s' does not exist on object layout '%s'", prop, td.Name), fb.file, node)
		}
	}
	return &schema.Expr{
		Kind: kind, Type: fType, Name: prop, OwnerType: baseType, FieldIndex: fIdx,
		Receiver: recv, Optional: optional, Span: sp,
	}
}
