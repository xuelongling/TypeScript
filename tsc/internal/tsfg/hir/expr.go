// SPDX-License-Identifier: Apache-2.0
// Expression, Call, Method, Literal, and Closure Capture Lowering
// for the official Go TypeScript 7.0.2 -> `tsfg.hir.v1` Compiler.
package hir

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/internal/stringutil"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)


func (c *hirCompiler) findTypeByName(name string) *schema.TypeDecl {
	for _, td := range c.types {
		if td.Name == name {
			return td
		}
	}
	return nil
}

func checkerTypeLiteralTags(t *checker.Type) ([]string, bool) {
	return checkerTypeLiteralTagsWithCheck(nil, t)
}

func checkerTypeLiteralTagsWithCheck(check *checker.Checker, t *checker.Type) ([]string, bool) {
	if t == nil {
		return nil, false
	}
	if t.IsUnion() {
		seen := map[string]bool{}
		var out []string
		for _, arm := range t.Types() {
			if arm == nil || arm.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
				continue
			}
			armTags, ok := checkerTypeLiteralTagsWithCheck(check, arm)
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
	}
	if t.IsStringLiteral() {
		if s, ok := t.AsLiteralType().Value().(string); ok {
			return []string{"s:" + s}, true
		}
	}
	if t.IsNumberLiteral() {
		prefix := "n:"
		if t.Flags()&checker.TypeFlagsEnumLiteral != 0 {
			prefix = "en:"
		}
		if check != nil && prefix == "n:" {
			if exact, ok := check.TSFGExactLiteralText(t); ok {
				return []string{prefix + exact}, true
			}
		}
		switch v := t.AsLiteralType().Value().(type) {
		case jsnum.Number:
			fv := float64(v)
			if !math.IsNaN(fv) && !math.IsInf(fv, 0) && math.Trunc(fv) == fv && math.Abs(fv) <= 9007199254740991 {
				return []string{prefix + strconv.FormatInt(int64(fv), 10)}, true
			}
			return []string{prefix + strconv.FormatFloat(fv, 'g', -1, 64)}, true
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v && math.Abs(v) <= 9007199254740991 {
				return []string{prefix + strconv.FormatInt(int64(v), 10)}, true
			}
			return []string{prefix + strconv.FormatFloat(v, 'g', -1, 64)}, true
		}
	}
	if t.Flags()&checker.TypeFlagsBooleanLiteral != 0 {
		if b, ok := t.AsLiteralType().Value().(bool); ok {
			if b {
				return []string{"b:true"}, true
			}
			return []string{"b:false"}, true
		}
	}
	return nil, false
}

// symMayBeMutatedByInterveningCall returns true when `recvNode` is a mutable captured local/param,
// mutable module global, or mutable property/element access chain whose enclosing narrowing guard
// or initializer was separated from `recvNode` by an intervening call, constructor, await, or accessor
// invocation (closing TS issue #9998 optimism).
func (c *hirCompiler) symMayBeMutatedByInterveningCall(recvNode *ast.Node) bool {
	if recvNode == nil || c.check == nil {
		return false
	}
	targetNode := recvNode
	for targetNode != nil && targetNode.Kind == ast.KindParenthesizedExpression {
		targetNode = targetNode.AsParenthesizedExpression().Expression
	}
	if targetNode == nil {
		return false
	}
	var targetPathKey func(n *ast.Node) (string, bool)
	targetPathKey = func(n *ast.Node) (string, bool) {
		for n != nil && (n.Kind == ast.KindParenthesizedExpression || n.Kind == ast.KindNonNullExpression) {
			if n.Kind == ast.KindParenthesizedExpression {
				n = n.AsParenthesizedExpression().Expression
			} else {
				n = n.AsNonNullExpression().Expression
			}
		}
		if n == nil {
			return "", false
		}
		switch n.Kind {
		case ast.KindIdentifier:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(n))
			if sym == nil {
				return "", false
			}
			return fmt.Sprintf("sym:%p", sym), true
		case ast.KindThisKeyword:
			return "this", true
		case ast.KindPropertyAccessExpression:
			pa := n.AsPropertyAccessExpression()
			if pa.Name() == nil {
				return "", false
			}
			baseK, ok := targetPathKey(pa.Expression)
			if !ok {
				return "", false
			}
			return baseK + "." + c.propAccessMemberName(pa.Name()), true
		case ast.KindElementAccessExpression:
			ea := n.AsElementAccessExpression()
			baseK, ok := targetPathKey(ea.Expression)
			if !ok || ea.ArgumentExpression == nil {
				return "", false
			}
			idx := ea.ArgumentExpression
			for idx != nil && idx.Kind == ast.KindParenthesizedExpression {
				idx = idx.AsParenthesizedExpression().Expression
			}
			if idx == nil {
				return "", false
			}
			switch idx.Kind {
			case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
				return baseK + "[" + idx.Text() + "]", true
			case ast.KindIdentifier:
				if isym := c.resolveSymbol(c.check.GetSymbolAtLocation(idx)); isym != nil {
					return baseK + fmt.Sprintf("[sym:%p]", isym), true
				}
			}
		}
		return "", false
	}
	wantKey, okKey := targetPathKey(targetNode)
	if !okKey {
		return false
	}
	var rootSym *ast.Symbol
	if targetNode.Kind == ast.KindIdentifier {
		recvSym := c.resolveSymbol(c.check.GetSymbolAtLocation(targetNode))
		if recvSym == nil {
			return false
		}
		isConstBinding := recvSym.ValueDeclaration != nil && recvSym.ValueDeclaration.Kind == ast.KindVariableDeclaration &&
			recvSym.ValueDeclaration.Parent != nil && recvSym.ValueDeclaration.Parent.Kind == ast.KindVariableDeclarationList &&
			recvSym.ValueDeclaration.Parent.Flags&ast.NodeFlagsConst != 0
		if isConstBinding {
			return false
		}
		canBeMutated := c.capturedSyms[recvSym] || (recvSym.ValueDeclaration != nil && c.capturedDecls[recvSym.ValueDeclaration])
		if !canBeMutated {
			if g, ok := c.globalDecls[recvSym]; ok && g != nil && g.Mutable {
				canBeMutated = true
			}
		}
		if !canBeMutated {
			return false
		}
		rootSym = recvSym
	} else if targetNode.Kind == ast.KindPropertyAccessExpression || targetNode.Kind == ast.KindElementAccessExpression {
		// Property/element chains on heap objects can be mutated through aliases by any intervening call,
		// unless every step in the chain is a concrete class `readonly` property rooted at a non-mutable binding.
		allReadonlyClassFields := true
		cur := targetNode
		for cur != nil {
			for cur != nil && (cur.Kind == ast.KindParenthesizedExpression || cur.Kind == ast.KindNonNullExpression) {
				if cur.Kind == ast.KindParenthesizedExpression {
					cur = cur.AsParenthesizedExpression().Expression
				} else {
					cur = cur.AsNonNullExpression().Expression
				}
			}
			if cur == nil {
				break
			}
			if cur.Kind == ast.KindPropertyAccessExpression {
				pa := cur.AsPropertyAccessExpression()
				isROField := false
				if pa.Name() != nil {
					if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); ps != nil && ps.ValueDeclaration != nil &&
						ps.ValueDeclaration.Kind == ast.KindPropertyDeclaration && ps.ValueDeclaration.ModifierFlags()&ast.ModifierFlagsReadonly != 0 {
						isROField = true
					}
				}
				if !isROField {
					allReadonlyClassFields = false
				}
				cur = pa.Expression
				continue
			}
			if cur.Kind == ast.KindElementAccessExpression {
				allReadonlyClassFields = false
				cur = cur.AsElementAccessExpression().Expression
				continue
			}
			if cur.Kind == ast.KindIdentifier {
				rootSym = c.resolveSymbol(c.check.GetSymbolAtLocation(cur))
			}
			break
		}
		if allReadonlyClassFields {
			// Only immutable if root binding itself cannot be reassigned by a call.
			rootMutableByCall := false
			if rootSym != nil {
				isConst := rootSym.ValueDeclaration != nil && rootSym.ValueDeclaration.Kind == ast.KindVariableDeclaration &&
					rootSym.ValueDeclaration.Parent != nil && rootSym.ValueDeclaration.Parent.Kind == ast.KindVariableDeclarationList &&
					rootSym.ValueDeclaration.Parent.Flags&ast.NodeFlagsConst != 0
				if !isConst {
					if c.capturedSyms[rootSym] || (rootSym.ValueDeclaration != nil && c.capturedDecls[rootSym.ValueDeclaration]) {
						rootMutableByCall = true
					} else if g, ok := c.globalDecls[rootSym]; ok && g != nil && g.Mutable {
						rootMutableByCall = true
					}
				}
			}
			if !rootMutableByCall {
				return false
			}
		}
	} else {
		return false
	}
	recvCT := c.check.GetTypeAtLocation(recvNode)
	var declCT *checker.Type
	var rootDeclCT *checker.Type
	if targetNode.Kind == ast.KindIdentifier && rootSym != nil {
		declCT = c.check.GetTypeOfSymbol(rootSym)
	} else if targetNode.Kind == ast.KindPropertyAccessExpression {
		pa := targetNode.AsPropertyAccessExpression()
		if pa.Name() != nil && (pa.Expression.Kind == ast.KindIdentifier || pa.Expression.Kind == ast.KindThisKeyword) {
			if propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); propSym != nil {
				declCT = c.check.GetTypeOfSymbol(propSym)
			}
			if rootSym != nil {
				rootDeclCT = c.check.GetTypeOfSymbol(rootSym)
			}
		}
	}
	propMayInvokeAccessor := func(pa *ast.PropertyAccessExpression) bool {
		if pa == nil || pa.Name() == nil {
			return false
		}
		if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); ps != nil && ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
			return true
		}
		if rt := c.check.GetTypeAtLocation(pa.Expression); rt != nil {
			propName := pa.Name().Text()
			checkT := func(t *checker.Type) bool {
				if t == nil {
					return false
				}
				if ps := c.check.GetPropertyOfType(t, propName); ps != nil && ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
					return true
				}
				return false
			}
			if rt.IsUnion() {
				for _, arm := range rt.Types() {
					if checkT(arm) {
						return true
					}
				}
			} else if checkT(rt) {
				return true
			}
		}
		return false
	}
	nodeInvokesCall := func(n *ast.Node) bool {
		switch n.Kind {
		case ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression, ast.KindAwaitExpression:
			return true
		case ast.KindPropertyAccessExpression:
			return propMayInvokeAccessor(n.AsPropertyAccessExpression())
		case ast.KindBindingElement:
			be := n.AsBindingElement()
			propNode := be.PropertyName
			if propNode == nil {
				propNode = be.Name()
			}
			if propNode != nil {
				if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(propNode)); ps != nil && ps.Flags&ast.SymbolFlagsGetAccessor != 0 {
					return true
				}
			}
		}
		return false
	}
	var stmtInvokesCall func(n *ast.Node) bool
	stmtInvokesCall = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if nodeInvokesCall(n) {
			return true
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if stmtInvokesCall(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	exprInvokesCallBefore := func(root, target *ast.Node) bool {
		if root == nil || root == target {
			return false
		}
		reached := false
		called := false
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil || reached || called {
				return
			}
			if n == target {
				reached = true
				return
			}
			if nodeInvokesCall(n) {
				// Only count `n` as calling before `target` if `target` is NOT inside `n`!
				if n != root {
					var containsTarget func(x *ast.Node) bool
					containsTarget = func(x *ast.Node) bool {
						if x == nil {
							return false
						}
						if x == target {
							return true
						}
						hit := false
						x.ForEachChild(func(c2 *ast.Node) bool {
							if containsTarget(c2) {
								hit = true
								return true
							}
							return false
						})
						return hit
					}
					if !containsTarget(n) {
						called = true
						return
					}
				}
			}
			switch n.Kind {
			case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
				ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
				return
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return reached || called
			})
		}
		walk(root)
		return called
	}
	var guardNarrowsTarget func(n *ast.Node) bool
	guardNarrowsTarget = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if k, ok := targetPathKey(n); ok && k == wantKey {
			if recvCT == nil {
				return true
			}
			if subCT := c.check.GetTypeAtLocation(n); subCT != nil && subCT != recvCT {
				return true
			}
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if guardNarrowsTarget(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	declIsTwoArmNullable := func(wantKind string) bool {
		if declCT == nil || !declCT.IsUnion() {
			return false
		}
		hasNull := false
		hasUndef := false
		for _, m := range declCT.Types() {
			if m == nil {
				continue
			}
			if m.Flags()&checker.TypeFlagsNull != 0 {
				hasNull = true
			} else if m.Flags()&checker.TypeFlagsUndefined != 0 {
				hasUndef = true
			}
		}
		if hasNull == hasUndef {
			return false
		}
		nonNullDecl := c.check.GetNonNullableType(declCT)
		if nonNullDecl == nil || nonNullDecl.IsUnion() {
			return false
		}
		return (wantKind == "null" && hasNull) || (wantKind == "undefined" && hasUndef) || wantKind == "any_nullish"
	}
	nodeComparedToNullish := func(n *ast.Node) string {
		p := n.Parent
		for p != nil && p.Kind == ast.KindParenthesizedExpression {
			p = p.Parent
		}
		if p == nil || p.Kind != ast.KindBinaryExpression {
			return ""
		}
		be := p.AsBinaryExpression()
		if be.OperatorToken == nil {
			return ""
		}
		op := be.OperatorToken.Kind
		isStrictEq := op == ast.KindEqualsEqualsEqualsToken || op == ast.KindExclamationEqualsEqualsToken
		isLooseEq := op == ast.KindEqualsEqualsToken || op == ast.KindExclamationEqualsToken
		if !isStrictEq && !isLooseEq {
			return ""
		}
		other := be.Right
		if other == n || (other != nil && other.Pos() <= n.Pos() && other.End() >= n.End()) {
			other = be.Left
		}
		for other != nil && other.Kind == ast.KindParenthesizedExpression {
			other = other.AsParenthesizedExpression().Expression
		}
		if other == nil {
			return ""
		}
		if other.Kind == ast.KindNullKeyword {
			if isLooseEq {
				return "any_nullish"
			}
			return "null"
		}
		if other.Kind == ast.KindIdentifier && other.Text() == "undefined" {
			if isLooseEq {
				return "any_nullish"
			}
			return "undefined"
		}
		return ""
	}
	var guardRestoresFreshFromDecl func(n *ast.Node) bool
	guardRestoresFreshFromDecl = func(n *ast.Node) bool {
		if n == nil || declCT == nil || recvCT == nil {
			return false
		}
		if k, ok := targetPathKey(n); ok && k == wantKey {
			subCT := c.check.GetTypeAtLocation(n)
			if subCT != nil && subCT != recvCT {
				fullOrExhaustive := c.check.IsTypeAssignableTo(declCT, subCT)
				if !fullOrExhaustive {
					if nk := nodeComparedToNullish(n); nk != "" && declIsTwoArmNullable(nk) {
						fullOrExhaustive = true
					}
				}
				if fullOrExhaustive {
					if rootDeclCT != nil && n.Kind == ast.KindPropertyAccessExpression {
						rootSubCT := c.check.GetTypeAtLocation(n.AsPropertyAccessExpression().Expression)
						if rootSubCT == nil || !c.check.IsTypeAssignableTo(rootDeclCT, rootSubCT) {
							return false
						}
					}
					return true
				}
			}
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if guardRestoresFreshFromDecl(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var lhsMatchesTargetOrRoot func(n *ast.Node) bool
	lhsMatchesTargetOrRoot = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if k, ok := targetPathKey(n); ok && k == wantKey {
			return true
		}
		if rootSym != nil && n.Kind == ast.KindIdentifier && c.resolveSymbol(c.check.GetSymbolAtLocation(n)) == rootSym {
			return true
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if lhsMatchesTargetOrRoot(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var stmtAssignsOrInitsSym func(n *ast.Node) bool
	stmtAssignsOrInitsSym = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false
		case ast.KindVariableDeclaration:
			vd := n.AsVariableDeclaration()
			if vd.Initializer != nil && vd.Name() != nil && lhsMatchesTargetOrRoot(vd.Name()) {
				return true
			}
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) && lhsMatchesTargetOrRoot(be.Left) {
				return true
			}
		case ast.KindForOfStatement, ast.KindForInStatement:
			if lhsMatchesTargetOrRoot(n.AsForInOrOfStatement().Initializer) {
				return true
			}
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if stmtAssignsOrInitsSym(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	// stmtHasIntraCallAfterNarrowOrAssign traces forward through a preceding compound statement `ps`
	// to detect cases like `if (h.x === undefined) { h.x = 1; clear(h); }`,
	// `try { h.x = 1; } finally { clear(h); }`, `do { h.x = 1; clear(h); } while (false);`,
	// or `if (h.x === undefined) { h.x = 1; } else { clear(h); }` where a call mutates the target
	// after an intra-statement narrowing/assignment on a non-terminating path.
	var stmtAssignsOrClobbers func(n *ast.Node, inGuarded bool) (assigned bool, clobbered bool)
	stmtAssignsOrClobbers = func(n *ast.Node, inGuarded bool) (bool, bool) {
		if n == nil {
			return false, false
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			return false, false
		case ast.KindBlock:
			assigned := false
			clobbered := false
			for _, st := range n.AsBlock().Statements.Nodes {
				a, cl := stmtAssignsOrClobbers(st, inGuarded || assigned)
				if a {
					assigned = true
					clobbered = cl
				} else if cl {
					clobbered = true
				}
				if astStmtAlwaysTerminates(st) {
					return false, false
				}
			}
			return assigned, clobbered
		case ast.KindLabeledStatement:
			return stmtAssignsOrClobbers(n.AsLabeledStatement().Statement, inGuarded)
		case ast.KindExpressionStatement:
			expr := n.AsExpressionStatement().Expression
			var evalExpr func(e *ast.Node, guarded bool) (bool, bool)
			evalExpr = func(e *ast.Node, guarded bool) (bool, bool) {
				for e != nil && e.Kind == ast.KindParenthesizedExpression {
					e = e.AsParenthesizedExpression().Expression
				}
				if e == nil {
					return false, false
				}
				if e.Kind == ast.KindBinaryExpression {
					be := e.AsBinaryExpression()
					if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindCommaToken {
						a1, c1 := evalExpr(be.Left, guarded)
						a2, c2 := evalExpr(be.Right, guarded || a1)
						if a2 {
							return true, c2
						}
						return a1, c1 || c2
					}
					if be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) && lhsMatchesTargetOrRoot(be.Left) {
						// RHS evaluates before storing into target; the store establishes a fresh un-clobbered value!
						return true, false
					}
				}
				if stmtInvokesCall(e) {
					return false, guarded
				}
				return false, false
			}
			return evalExpr(expr, inGuarded)
		case ast.KindVariableStatement:
			assigned := false
			clobbered := false
			if vdl := n.AsVariableStatement().DeclarationList; vdl != nil {
				for _, d := range vdl.AsVariableDeclarationList().Declarations.Nodes {
					vd := d.AsVariableDeclaration()
					if vd.Initializer != nil && vd.Name() != nil && lhsMatchesTargetOrRoot(vd.Name()) {
						assigned = true
						clobbered = false
					} else if stmtInvokesCall(d) {
						if inGuarded || assigned {
							clobbered = true
						}
					}
				}
			}
			return assigned, clobbered
		case ast.KindIfStatement:
			ifs := n.AsIfStatement()
			condNarrows := guardNarrowsTarget(ifs.Expression)
			condClobbers := (inGuarded || condNarrows) && stmtInvokesCall(ifs.Expression)
			branchGuarded := inGuarded || condNarrows
			aT, cT := stmtAssignsOrClobbers(ifs.ThenStatement, branchGuarded)
			if astStmtAlwaysTerminates(ifs.ThenStatement) {
				aT, cT = false, false
			}
			aE, cE := false, false
			if ifs.ElseStatement != nil {
				aE, cE = stmtAssignsOrClobbers(ifs.ElseStatement, branchGuarded)
				if astStmtAlwaysTerminates(ifs.ElseStatement) {
					aE, cE = false, false
				}
			}
			return aT || aE || condNarrows, condClobbers || cT || cE
		case ast.KindTryStatement:
			ts := n.AsTryStatement()
			aTry, cTry := stmtAssignsOrClobbers(ts.TryBlock, inGuarded)
			aCat, cCat := false, false
			if ts.CatchClause != nil {
				aCat, cCat = stmtAssignsOrClobbers(ts.CatchClause.AsCatchClause().Block, inGuarded || aTry)
			}
			assigned := aTry || aCat
			clobbered := cTry || cCat
			if ts.FinallyBlock != nil {
				aFin, cFin := stmtAssignsOrClobbers(ts.FinallyBlock, inGuarded || assigned)
				if aFin {
					assigned = true
					clobbered = cFin
				} else if cFin {
					clobbered = true
				}
			}
			return assigned, clobbered
		case ast.KindDoStatement:
			ds := n.AsDoStatement()
			condNarrows := guardNarrowsTarget(ds.Expression)
			aB, cB := stmtAssignsOrClobbers(ds.Statement, inGuarded || condNarrows)
			condClob := (inGuarded || aB || condNarrows) && stmtInvokesCall(ds.Expression)
			return aB || condNarrows, cB || condClob
		case ast.KindWhileStatement:
			ws := n.AsWhileStatement()
			condNarrows := guardNarrowsTarget(ws.Expression)
			aB, cB := stmtAssignsOrClobbers(ws.Statement, inGuarded || condNarrows)
			condClob := (inGuarded || aB || condNarrows) && stmtInvokesCall(ws.Expression)
			return aB || condNarrows, cB || condClob
		case ast.KindForStatement:
			fs := n.AsForStatement()
			initA := stmtAssignsOrInitsSym(fs.Initializer)
			condNarrows := guardNarrowsTarget(fs.Condition)
			aB, cB := stmtAssignsOrClobbers(fs.Statement, inGuarded || initA || condNarrows)
			incClob := (inGuarded || initA || aB || condNarrows) && (stmtInvokesCall(fs.Incrementor) || stmtInvokesCall(fs.Condition))
			return initA || aB || condNarrows, cB || incClob
		case ast.KindForOfStatement, ast.KindForInStatement:
			f := n.AsForInOrOfStatement()
			initA := lhsMatchesTargetOrRoot(f.Initializer)
			aB, cB := stmtAssignsOrClobbers(f.Statement, inGuarded || initA)
			return initA || aB, cB || ((inGuarded || initA || aB) && stmtInvokesCall(f.Expression))
		case ast.KindSwitchStatement:
			sw := n.AsSwitchStatement()
			condNarrows := guardNarrowsTarget(sw.Expression)
			anyA := condNarrows
			anyC := (inGuarded || condNarrows) && stmtInvokesCall(sw.Expression)
			if sw.CaseBlock != nil {
				for _, clNode := range sw.CaseBlock.AsCaseBlock().Clauses.Nodes {
					clA := false
					clC := false
					for _, st := range clNode.AsCaseOrDefaultClause().Statements.Nodes {
						a, c := stmtAssignsOrClobbers(st, inGuarded || condNarrows || clA)
						if a {
							clA = true
							clC = c
						} else if c {
							clC = true
						}
						if astStmtAlwaysTerminates(st) {
							clA, clC = false, false
							break
						}
					}
					anyA = anyA || clA
					anyC = anyC || clC
				}
			}
			return anyA, anyC
		}
		if stmtInvokesCall(n) {
			return false, inGuarded
		}
		return false, false
	}
	sawCall := false
	sawFreshGuard := false
	scanList := func(stmts []*ast.Node, cur *ast.Node) bool {
		idx := -1
		for i, s := range stmts {
			if s == cur {
				idx = i
				break
			}
		}
		for i := idx - 1; i >= 0; i-- {
			ps := stmts[i]
			if !sawFreshGuard {
				if _, intraClob := stmtAssignsOrClobbers(ps, false); intraClob {
					return true
				}
			}
			if ps.Kind == ast.KindIfStatement && guardNarrowsTarget(ps.AsIfStatement().Expression) {
				if sawCall || stmtInvokesCall(ps.AsIfStatement().Expression) {
					return true
				}
				if !stmtInvokesCall(ps) && guardRestoresFreshFromDecl(ps.AsIfStatement().Expression) {
					sawFreshGuard = true
				}
			} else if sawCall && !sawFreshGuard && stmtAssignsOrInitsSym(ps) {
				return true
			}
			if stmtInvokesCall(ps) {
				sawCall = true
			}
		}
		return false
	}
	for cur := recvNode; cur != nil && cur.Parent != nil; cur = cur.Parent {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor,
			ast.KindClassDeclaration, ast.KindClassExpression:
			return false
		case ast.KindSourceFile:
			return scanList(parent.AsSourceFile().Statements.Nodes, cur)
		case ast.KindWhileStatement:
			ws := parent.AsWhileStatement()
			if stmtInvokesCall(parent) {
				sawCall = true
			}
			if cur == ws.Statement && guardNarrowsTarget(ws.Expression) {
				if sawCall {
					return true
				}
				if guardRestoresFreshFromDecl(ws.Expression) {
					sawFreshGuard = true
				}
			}
		case ast.KindDoStatement:
			ds := parent.AsDoStatement()
			if stmtInvokesCall(parent) {
				sawCall = true
			}
			if cur == ds.Statement && guardNarrowsTarget(ds.Expression) {
				if sawCall {
					return true
				}
				if guardRestoresFreshFromDecl(ds.Expression) {
					sawFreshGuard = true
				}
			}
		case ast.KindForStatement:
			fs := parent.AsForStatement()
			if stmtInvokesCall(parent) {
				sawCall = true
			}
			if guardNarrowsTarget(fs.Condition) {
				if sawCall {
					return true
				}
				if guardRestoresFreshFromDecl(fs.Condition) {
					sawFreshGuard = true
				}
			} else if sawCall && !sawFreshGuard && stmtAssignsOrInitsSym(fs.Initializer) {
				return true
			}
		case ast.KindForOfStatement, ast.KindForInStatement:
			if stmtInvokesCall(parent) {
				sawCall = true
			}
			if sawCall && !sawFreshGuard && lhsMatchesTargetOrRoot(parent.AsForInOrOfStatement().Initializer) {
				return true
			}
		case ast.KindIfStatement:
			ifs := parent.AsIfStatement()
			if cur == ifs.ThenStatement || cur == ifs.ElseStatement {
				if stmtInvokesCall(ifs.Expression) {
					sawCall = true
				}
				if guardNarrowsTarget(ifs.Expression) {
					if sawCall {
						return true
					}
					if guardRestoresFreshFromDecl(ifs.Expression) {
						sawFreshGuard = true
					}
				}
			}
		case ast.KindConditionalExpression:
			ce := parent.AsConditionalExpression()
			if cur == ce.WhenTrue || cur == ce.WhenFalse {
				if stmtInvokesCall(ce.Condition) {
					sawCall = true
				}
				if guardNarrowsTarget(ce.Condition) {
					if sawCall {
						return true
					}
					if guardRestoresFreshFromDecl(ce.Condition) {
						sawFreshGuard = true
					}
				}
			}
		case ast.KindBinaryExpression:
			be := parent.AsBinaryExpression()
			if cur == be.Right && be.OperatorToken != nil {
				if stmtInvokesCall(be.Left) {
					sawCall = true
				}
				op := be.OperatorToken.Kind
				if (op == ast.KindAmpersandAmpersandToken || op == ast.KindBarBarToken || op == ast.KindQuestionQuestionToken) && guardNarrowsTarget(be.Left) {
					if sawCall {
						return true
					}
					if guardRestoresFreshFromDecl(be.Left) {
						sawFreshGuard = true
					}
				} else if sawCall && !sawFreshGuard && stmtAssignsOrInitsSym(be.Left) {
					return true
				}
			}
		case ast.KindTryStatement:
			ts := parent.AsTryStatement()
			if cur == ts.CatchClause && stmtInvokesCall(ts.TryBlock) {
				sawCall = true
			} else if cur == ts.FinallyBlock && (stmtInvokesCall(ts.TryBlock) || (ts.CatchClause != nil && stmtInvokesCall(ts.CatchClause))) {
				sawCall = true
			}
		case ast.KindBlock:
			if scanList(parent.AsBlock().Statements.Nodes, cur) {
				return true
			}
		case ast.KindSwitchStatement:
			sw := parent.AsSwitchStatement()
			if cur == sw.CaseBlock {
				if stmtInvokesCall(sw.Expression) {
					sawCall = true
				}
				if guardNarrowsTarget(sw.Expression) {
					if sawCall {
						return true
					}
					if guardRestoresFreshFromDecl(sw.Expression) {
						sawFreshGuard = true
					}
				}
			}
		case ast.KindCaseBlock:
		case ast.KindCaseClause, ast.KindDefaultClause:
			clauseNode := parent.AsCaseOrDefaultClause()
			if cur != clauseNode.Expression {
				if scanList(clauseNode.Statements.Nodes, cur) {
					return true
				}
				if parent.Parent != nil && parent.Parent.Kind == ast.KindCaseBlock {
					clauses := parent.Parent.AsCaseBlock().Clauses.Nodes
					ci := -1
					for i, cl := range clauses {
						if cl == parent {
							ci = i
							break
						}
					}
					if ci >= 0 {
						maxExprIdx := ci
						if parent.Kind == ast.KindDefaultClause {
							maxExprIdx = len(clauses) - 1
						}
						for k := 0; k <= maxExprIdx; k++ {
							if clauses[k].Kind == ast.KindCaseClause && stmtInvokesCall(clauses[k].AsCaseOrDefaultClause().Expression) {
								sawCall = true
							}
						}
						for k := ci - 1; k >= 0; k-- {
							stList := clauses[k].AsCaseOrDefaultClause().Statements.Nodes
							exits := false
							for m := len(stList) - 1; m >= 0; m-- {
								knd := stList[m].Kind
								if knd == ast.KindReturnStatement || knd == ast.KindThrowStatement || knd == ast.KindBreakStatement || knd == ast.KindContinueStatement {
									exits = true
									break
								}
							}
							if exits {
								break
							}
							if stmtInvokesCall(clauses[k]) {
								sawCall = true
							}
						}
					}
				}
			}
		default:
			if exprInvokesCallBefore(parent, cur) {
				sawCall = true
			}
		}
	}
	return false
}

func (c *hirCompiler) narrowUnionTypeByCFA(baseType string, recvNode *ast.Node, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) string {
	if baseType == "" || recvNode == nil || c.check == nil {
		return baseType
	}
	clean := types.RemoveNullishUnion(baseType)
	parts := types.SplitUnionTopLevel(clean)
	if c.symMayBeMutatedByInterveningCall(recvNode) {
		return baseType
	}
	recvCT := c.check.GetTypeAtLocation(recvNode)
	if recvCT == nil {
		return baseType
	}
	preserveNullish := func(out string) string {
		origParts := types.SplitUnionTopLevel(baseType)
		hasNull := slices.Contains(origParts, "null")
		hasUndef := slices.Contains(origParts, "undefined")
		if hasNull || hasUndef {
			ctHasNull := recvCT.Flags()&checker.TypeFlagsNull != 0
			ctHasUndef := recvCT.Flags()&checker.TypeFlagsUndefined != 0
			if recvCT.IsUnion() {
				for _, nt := range recvCT.Types() {
					if nt.Flags()&checker.TypeFlagsNull != 0 {
						ctHasNull = true
					}
					if nt.Flags()&checker.TypeFlagsUndefined != 0 {
						ctHasUndef = true
					}
				}
			}
			if hasNull && ctHasNull {
				out = types.CanonicalUnion([]string{out, "null"})
			}
			if hasUndef && ctHasUndef {
				out = types.CanonicalUnion([]string{out, "undefined"})
			}
		}
		return out
	}
	if len(parts) <= 1 {
		// Narrow `unknown` (e.g. `unknown` params, `unknown` properties, and `catch (e)` bindings) via `instanceof` / `typeof` / type guards.
		// Only run when the underlying declaration is genuinely `unknown` (never on unresolved pre-scan or error-tainted locals).
		if clean == "unknown" {
			if c.inferringPreScan || recvCT.Flags()&(checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0 {
				return baseType
			}
			isDeclaredUnknown := false
			unwrappedNode := recvNode
			for unwrappedNode != nil && unwrappedNode.Kind == ast.KindParenthesizedExpression {
				unwrappedNode = unwrappedNode.AsParenthesizedExpression().Expression
			}
			var declSym *ast.Symbol
			if unwrappedNode != nil {
				switch unwrappedNode.Kind {
				case ast.KindIdentifier:
					declSym = c.resolveSymbol(c.check.GetSymbolAtLocation(unwrappedNode))
				case ast.KindPropertyAccessExpression:
					declSym = c.resolveSymbol(c.check.GetSymbolAtLocation(unwrappedNode.AsPropertyAccessExpression().Name()))
				}
			}
			if declSym != nil {
				decl := declSym.ValueDeclaration
				if decl == nil && len(declSym.Declarations) > 0 {
					decl = declSym.Declarations[0]
				}
				if decl != nil {
					if decl.Kind == ast.KindVariableDeclaration && decl.Parent != nil && decl.Parent.Kind == ast.KindCatchClause {
						isDeclaredUnknown = true
					} else if dt := c.check.GetTypeOfSymbolAtLocation(declSym, decl); dt != nil && dt.Flags()&checker.TypeFlagsUnknown != 0 {
						isDeclaredUnknown = true
					}
				}
			}
			if !isDeclaredUnknown {
				return baseType
			}
			if resolved := c.resolveCheckerType(recvCT, checkerSubst, 0); resolved != "" && resolved != "unknown" {
				return resolved
			}
			return baseType
		}
		// Narrow single class/interface/struct/Readonly views (e.g. `Base -> Derived`, `I -> Impl`, `Readonly<Base> -> Readonly<Derived>`).
		if len(parts) != 1 || prelude.ScalarTypes[clean] || clean == "string" || clean == "void" || clean == "never" || clean == "bigint" {
			return baseType
		}
		isDeepRO := strings.HasPrefix(clean, "ro:deep:")
		isRO := isDeepRO
		rawClean := clean
		if b := c.readonlyViewBase[clean]; b != "" {
			isRO = true
			rawClean = b
		}
		baseTD := c.typeByID[rawClean]
		if baseTD == nil {
			return baseType
		}
		narrowedSingle := c.check.GetNonNullableType(recvCT)
		if narrowedSingle == nil || narrowedSingle.Flags()&(checker.TypeFlagsUnknown|checker.TypeFlagsAny|checker.TypeFlagsNever) != 0 {
			return baseType
		}
		var singleArms []*checker.Type
		if narrowedSingle.IsUnion() {
			for _, nt := range narrowedSingle.Types() {
				if nt != nil && nt.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
					singleArms = append(singleArms, nt)
				}
			}
		} else if narrowedSingle.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
			singleArms = []*checker.Type{narrowedSingle}
		}
		if len(singleArms) == 0 {
			return baseType
		}
		wrapRO := func(tid string) string {
			if isDeepRO {
				return c.makeDeepReadonlyType(tid, 0)
			}
			if isRO {
				return c.makeReadonlyType(tid, 0)
			}
			return tid
		}
		var refineSingleArm func(nArm *checker.Type, depth int) (string, bool, bool)
		refineSingleArm = func(nArm *checker.Type, depth int) (string, bool, bool) {
			if nArm == nil || depth > 8 {
				return "", false, false
			}
			if nArm.Flags()&checker.TypeFlagsIntersection != 0 {
				var bestClass, bestOther string
				for _, m := range nArm.Types() {
					if r, refined, ok := refineSingleArm(m, depth+1); ok && refined {
						rawR := r
						if b := c.readonlyViewBase[r]; b != "" {
							rawR = b
						}
						if td := c.typeByID[rawR]; td != nil && td.Kind == "class" {
							bestClass = r
						} else if bestOther == "" {
							bestOther = r
						}
					}
				}
				if bestClass != "" {
					return bestClass, true, true
				}
				if bestOther != "" {
					return bestOther, true, true
				}
				return clean, false, true
			}
			sym := nArm.Symbol()
			if sym == nil || nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) == 0 {
				return clean, false, true
			}
			nDecl := sym.ValueDeclaration
			if nDecl == nil && len(sym.Declarations) > 0 {
				nDecl = sym.Declarations[0]
			}
			// Preserve existing monomorphized generic scalar args when declaration is unchanged (e.g. `Box<i8>`).
			if nDecl != nil && c.classDeclByTypeID[baseTD.ID] != nil && c.classDeclByTypeID[baseTD.ID] == nDecl {
				return clean, false, true
			}
			nTD := c.typeBySym[sym]
			if nTD != nil && nTD.ID == baseTD.ID {
				return clean, false, true
			}
			var candID string
			if nTD != nil && (nArm.ObjectFlags()&checker.ObjectFlagsReference == 0 || len(c.check.GetTypeArguments(nArm)) == 0) {
				candID = nTD.ID
			} else {
				candID = c.resolveCheckerType(nArm, checkerSubst, 0)
			}
			if candID == "" || candID == "unknown" {
				return clean, false, true
			}
			rawCand := candID
			if b := c.readonlyViewBase[candID]; b != "" {
				rawCand = b
			}
			candTD := c.typeByID[rawCand]
			if candTD == nil || candTD.ID == baseTD.ID {
				return clean, false, true
			}
			isSubtype := c.isSubclassOf(candTD, baseTD) ||
				slices.Contains(candTD.Implements, baseTD.ID) ||
				(baseTD.Kind != "class" && c.typeStructurallyHasShape(candTD, baseTD))
			if !isSubtype {
				return clean, false, true
			}
			return wrapRO(candTD.ID), true, true
		}
		var refinedArms []string
		refinedSet := map[string]bool{}
		refinedAny := false
		for _, arm := range singleArms {
			r, refined, ok := refineSingleArm(arm, 0)
			if !ok || r == "" {
				return baseType
			}
			if refined {
				refinedAny = true
			}
			if !refinedSet[r] {
				refinedSet[r] = true
				refinedArms = append(refinedArms, r)
			}
		}
		if !refinedAny || len(refinedArms) == 0 {
			return baseType
		}
		return preserveNullish(types.CanonicalUnion(refinedArms))
	}
	narrowed := c.check.GetNonNullableType(recvCT)
	if narrowed == nil {
		return baseType
	}
	var narrowedArms []*checker.Type
	if narrowed.IsUnion() {
		for _, nt := range narrowed.Types() {
			if nt != nil && nt.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
				narrowedArms = append(narrowedArms, nt)
			}
		}
	} else if narrowed.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
		narrowedArms = []*checker.Type{narrowed}
	}
	if len(narrowedArms) == 0 {
		return baseType
	}
	partSet := map[string]bool{}
	for _, p := range parts {
		partSet[p] = true
	}
	var matchCheckerArm func(nArm *checker.Type, depth int) ([]string, bool)
	matchCheckerArm = func(nArm *checker.Type, depth int) ([]string, bool) {
		if nArm == nil || depth > 8 {
			return nil, false
		}
		if nArm.Flags()&checker.TypeFlagsNever != 0 {
			return nil, true
		}
		if nArm.IsUnion() {
			seen := map[string]bool{}
			var out []string
			for _, uArm := range nArm.Types() {
				if uArm == nil || uArm.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
					continue
				}
				ms, ok := matchCheckerArm(uArm, depth+1)
				if !ok {
					return nil, false
				}
				for _, m := range ms {
					if !seen[m] {
						seen[m] = true
						out = append(out, m)
					}
				}
			}
			return out, true
		}
		if sName, ok := c.check.TSFGScalarBrand(nArm); ok {
			if partSet[sName] {
				return []string{sName}, true
			}
			return nil, true
		}
		if nArm.Flags()&checker.TypeFlagsTypeParameter != 0 {
			if checkerSubst != nil {
				if sub, ok := checkerSubst[nArm]; ok && sub != nil && sub != nArm {
					return matchCheckerArm(sub, depth+1)
				}
			}
			if sym := nArm.Symbol(); sym != nil && typeSubst != nil {
				if st, ok := typeSubst[sym.Name]; ok && st != "" {
					var out []string
					seen := map[string]bool{}
					for _, sp := range types.SplitUnionTopLevel(types.RemoveNullishUnion(st)) {
						if partSet[sp] && !seen[sp] {
							seen[sp] = true
							out = append(out, sp)
						}
					}
					if len(out) > 0 {
						return out, true
					}
				}
			}
			return nil, false
		}
		if nArm.Flags()&checker.TypeFlagsIntersection != 0 {
			var curSet map[string]bool
			resolvedAny := false
			for _, m := range nArm.Types() {
				ms, ok := matchCheckerArm(m, depth+1)
				if !ok {
					return nil, false
				}
				resolvedAny = true
				nextSet := map[string]bool{}
				for _, p := range ms {
					if curSet == nil || curSet[p] {
						nextSet[p] = true
					}
				}
				curSet = nextSet
			}
			if !resolvedAny {
				return nil, false
			}
			var out []string
			for _, p := range parts {
				if curSet[p] {
					out = append(out, p)
				}
			}
			return out, true
		}
		var armMatches []string
		// 1. Zero-side-effect nominal / primitive match (never calls resolveCheckerType on objects
		//    so CFA narrowing never interns throwaway struct_lits or bogus `Box__f64` monomorphizations!).
		if nArm.Flags()&checker.TypeFlagsStringLike != 0 {
			if partSet["string"] {
				armMatches = append(armMatches, "string")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsBooleanLike != 0 {
			if partSet["bool"] {
				armMatches = append(armMatches, "bool")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsBigIntLike != 0 {
			if partSet["bigint"] {
				armMatches = append(armMatches, "bigint")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNull != 0 {
			if partSet["null"] {
				armMatches = append(armMatches, "null")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsUndefined != 0 {
			if partSet["undefined"] {
				armMatches = append(armMatches, "undefined")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNumberLike != 0 {
			for _, p := range parts {
				if prelude.ScalarTypes[p] && p != "bool" {
					armMatches = append(armMatches, p)
				}
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNonPrimitive != 0 {
			for _, p := range parts {
				if !prelude.ScalarTypes[p] && p != "string" && p != "bigint" && p != "null" && p != "undefined" && p != "void" && p != "never" {
					armMatches = append(armMatches, p)
				}
			}
			return armMatches, true
		} else if checker.IsTupleType(nArm) {
			for _, p := range parts {
				if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
					armMatches = append(armMatches, p)
				}
			}
		} else if c.check.IsArrayType(nArm) {
			wantRO := c.check.GetPropertyOfType(nArm, "__tsfgWritable") == nil
			if wantRO {
				for _, p := range parts {
					if strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
			}
			if len(armMatches) == 0 {
				for _, p := range parts {
					if strings.HasPrefix(p, "Array<") || strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
			}
			// In TypeScript, tuple types `[T, ...]` are subtype-absorbed into `T[]` inside unions
			// (e.g., `i8[] | [f32, f32]` reduces to `number[]` in the checker), so preserve tuple arms too!
			for _, p := range parts {
				if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
					armMatches = append(armMatches, p)
				}
			}
		} else if sym := nArm.Symbol(); sym != nil && nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) != 0 {
			switch sym.Name {
			case "ReadonlyArray":
				for _, p := range parts {
					if strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
				if len(armMatches) == 0 {
					for _, p := range parts {
						if strings.HasPrefix(p, "Array<") {
							armMatches = append(armMatches, p)
						}
					}
				}
			case "Map", "Set", "ReadSpan", "Span", "Handle", "StorageBuffer", "StorageReadBuffer", "UniformBuffer", "Promise", "PromiseLike":
				pref := sym.Name + "<"
				for _, p := range parts {
					if strings.HasPrefix(p, pref) {
						armMatches = append(armMatches, p)
					}
				}
			case "StringView":
				if partSet["StringView"] {
					armMatches = append(armMatches, "StringView")
				}
			case "Function", "CallableFunction", "NewableFunction":
				if c.isPreludeFunctionSym(sym) {
					if partSet["Function"] {
						armMatches = append(armMatches, "Function")
					}
					for _, p := range parts {
						if p != "Function" && c.isCallableTypeString(p) {
							armMatches = append(armMatches, p)
						}
					}
					return armMatches, true
				}
			}
			if len(armMatches) == 0 {
				nDecl := sym.ValueDeclaration
				if nDecl == nil && len(sym.Declarations) > 0 {
					nDecl = sym.Declarations[0]
				}
				if nDecl != nil {
					var declMatched []string
					for _, p := range parts {
						baseID := p
						if b := c.readonlyViewBase[p]; b != "" {
							baseID = b
						}
						if c.classDeclByTypeID[baseID] == nDecl {
							declMatched = append(declMatched, p)
						}
					}
					if len(declMatched) == 1 {
						armMatches = declMatched
					}
				}
			}
			if len(armMatches) == 0 {
				if nTD := c.typeBySym[sym]; nTD != nil {
					for _, p := range parts {
						pTD := c.typeByID[p]
						if pTD == nil {
							continue
						}
						if p == nTD.ID || c.isSubclassOf(nTD, pTD) {
							armMatches = append(armMatches, p)
							continue
						}
						if c.typeStructurallyHasShape(nTD, pTD) || c.typeHasShapeAllowingMethodTearoff(nTD, pTD) {
							hadErr, _ := c.runSpeculative(func() {
								c.checkScalarCompatDepth(pTD.ID, nTD.ID, nil, nil, 0)
							})
							if !hadErr {
								armMatches = append(armMatches, p)
							}
						}
					}
				}
			}
		}
		if len(armMatches) == 0 && len(c.check.GetSignaturesOfType(nArm, checker.SignatureKindCall)) > 0 {
			for _, p := range parts {
				if _, _, isFn := types.ParseFnSigType(p); isFn {
					armMatches = append(armMatches, p)
				}
			}
		}
		// 2. Structural & literal-discriminant filtering (handles generic tagged templates `Tagged<"a", i8> | Tagged<"b", i16>`,
		// generic classes `A<"a", i8> | A<"b", f32>`, and anonymous discriminated object unions where TS erases scalars to `number`).
		if len(armMatches) == 0 {
			for _, p := range parts {
				td := c.typeByID[p]
				if td == nil {
					continue
				}
				c.ensureTypePopulated(td)
				baseTD := td
				if bID := c.readonlyViewBase[td.ID]; bID != "" {
					if btd := c.typeByID[bID]; btd != nil {
						baseTD = btd
					}
				}
				if sym := nArm.Symbol(); sym != nil && nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) != 0 {
					nDecl := sym.ValueDeclaration
					if nDecl == nil && len(sym.Declarations) > 0 {
						nDecl = sym.Declarations[0]
					}
					if nDecl != nil && c.classDeclByTypeID[baseTD.ID] != nil && c.classDeclByTypeID[baseTD.ID] != nDecl {
						continue
					}
				}
				okArm := true
				for _, f := range td.Fields {
					if !f.Optional && c.check.GetPropertyOfType(nArm, f.Name) == nil {
						okArm = false
						break
					}
					if !c.typeFieldHasNonLit[baseTD.ID][f.Name] {
						if expLits := c.typeFieldLiterals[baseTD.ID][f.Name]; len(expLits) > 0 {
							if pCT := c.check.GetTypeOfPropertyOfType(nArm, f.Name); pCT != nil {
								if actLits, okLit := checkerTypeLiteralTags(pCT); okLit && len(actLits) > 0 {
									overlap := false
									for _, al := range actLits {
										if expLits[al] {
											overlap = true
											break
										}
									}
									if !overlap {
										okArm = false
										break
									}
								}
							}
						}
					}
				}
				if okArm {
					for _, m := range td.Methods {
						if m.Kind == "call_sig" {
							if len(c.check.GetSignaturesOfType(nArm, checker.SignatureKindCall)) == 0 {
								okArm = false
								break
							}
						} else if (m.Kind == "method" || m.Kind == "getter") && !m.Optional {
							if c.check.GetPropertyOfType(nArm, m.Name) == nil {
								okArm = false
								break
							}
						}
					}
				}
				if okArm {
					armMatches = append(armMatches, p)
				}
			}
		}
		if len(armMatches) == 0 {
			return nil, false
		}
		return armMatches, true
	}
	matchedSet := map[string]bool{}
	var matched []string
	allResolved := true
	for _, nArm := range narrowedArms {
		armMatches, ok := matchCheckerArm(nArm, 0)
		if !ok {
			allResolved = false
			break
		}
		for _, m := range armMatches {
			if !matchedSet[m] {
				matchedSet[m] = true
				matched = append(matched, m)
			}
		}
	}
	if !allResolved || len(matched) == 0 || len(matched) >= len(parts) {
		if fallback := c.narrowUnionByEnclosingDiscriminant(parts, recvNode); len(fallback) > 0 && len(fallback) < len(parts) {
			matched = fallback
		} else {
			return baseType
		}
	}
	out := types.CanonicalUnion(matched)
	// Preserve any null/undefined arms from baseType that TS CFA did NOT narrow away.
	origParts := types.SplitUnionTopLevel(baseType)
	hasNull := slices.Contains(origParts, "null")
	hasUndef := slices.Contains(origParts, "undefined")
	if hasNull || hasUndef {
		ctHasNull := recvCT.Flags()&checker.TypeFlagsNull != 0
		ctHasUndef := recvCT.Flags()&checker.TypeFlagsUndefined != 0
		if recvCT.IsUnion() {
			for _, nt := range recvCT.Types() {
				if nt.Flags()&checker.TypeFlagsNull != 0 {
					ctHasNull = true
				}
				if nt.Flags()&checker.TypeFlagsUndefined != 0 {
					ctHasUndef = true
				}
			}
		}
		if hasNull && ctHasNull {
			out = types.CanonicalUnion([]string{out, "null"})
		}
		if hasUndef && ctHasUndef {
			out = types.CanonicalUnion([]string{out, "undefined"})
		}
	}
	return out
}

// narrowUnionByEnclosingDiscriminant narrows a structural union with disjoint `typeFieldLiterals`
// (such as distributed `Pick<A | B, "kind" | "m">`) using enclosing AST discriminant guards when
// TypeScript's checker leaves the non-distributive alias unnarrowed.
func (c *hirCompiler) narrowUnionByEnclosingDiscriminant(parts []string, recvNode *ast.Node) []string {
	if len(parts) <= 1 || recvNode == nil || c.check == nil {
		return nil
	}
	idNode := recvNode
	for idNode != nil && idNode.Kind == ast.KindParenthesizedExpression {
		idNode = idNode.AsParenthesizedExpression().Expression
	}
	if idNode == nil || idNode.Kind != ast.KindIdentifier {
		return nil
	}
	recvSym := c.resolveSymbol(c.check.GetSymbolAtLocation(idNode))
	if recvSym == nil {
		return nil
	}
	hasAnyLit := false
	for _, p := range parts {
		baseID := p
		if b := c.readonlyViewBase[p]; b != "" {
			baseID = b
		}
		if len(c.typeFieldLiterals[baseID]) > 0 {
			hasAnyLit = true
			break
		}
	}
	if !hasAnyLit {
		return nil
	}
	type discrimConstraint struct {
		field     string
		tags      []string
		wantMatch bool
	}
	var extractChecks func(cond *ast.Node, positive bool) []discrimConstraint
	extractChecks = func(cond *ast.Node, positive bool) []discrimConstraint {
		for cond != nil && cond.Kind == ast.KindParenthesizedExpression {
			cond = cond.AsParenthesizedExpression().Expression
		}
		if cond == nil {
			return nil
		}
		if cond.Kind == ast.KindPrefixUnaryExpression && cond.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken {
			return extractChecks(cond.AsPrefixUnaryExpression().Operand, !positive)
		}
		if cond.Kind != ast.KindBinaryExpression {
			return nil
		}
		be := cond.AsBinaryExpression()
		if be.OperatorToken == nil {
			return nil
		}
		switch be.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			if positive {
				return append(extractChecks(be.Left, true), extractChecks(be.Right, true)...)
			}
			return nil
		case ast.KindBarBarToken:
			if !positive {
				return append(extractChecks(be.Left, false), extractChecks(be.Right, false)...)
			}
			return nil
		case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken:
			isEq := be.OperatorToken.Kind == ast.KindEqualsEqualsEqualsToken || be.OperatorToken.Kind == ast.KindEqualsEqualsToken
			want := isEq == positive
			tryPair := func(propSide, litSide *ast.Node) []discrimConstraint {
				for propSide != nil && propSide.Kind == ast.KindParenthesizedExpression {
					propSide = propSide.AsParenthesizedExpression().Expression
				}
				if propSide == nil || propSide.Kind != ast.KindPropertyAccessExpression {
					return nil
				}
				pa := propSide.AsPropertyAccessExpression()
				obj := pa.Expression
				for obj != nil && obj.Kind == ast.KindParenthesizedExpression {
					obj = obj.AsParenthesizedExpression().Expression
				}
				if obj == nil || obj.Kind != ast.KindIdentifier || c.resolveSymbol(c.check.GetSymbolAtLocation(obj)) != recvSym {
					return nil
				}
				if pa.Name() == nil {
					return nil
				}
				tags, ok := checkerTypeLiteralTags(c.check.GetTypeAtLocation(litSide))
				if !ok || len(tags) == 0 {
					return nil
				}
				return []discrimConstraint{{field: pa.Name().Text(), tags: tags, wantMatch: want}}
			}
			if cs := tryPair(be.Left, be.Right); len(cs) > 0 {
				return cs
			}
			return tryPair(be.Right, be.Left)
		}
		return nil
	}
	var stmtAlwaysExits func(st *ast.Node) bool
	stmtAlwaysExits = func(st *ast.Node) bool {
		if st == nil {
			return false
		}
		switch st.Kind {
		case ast.KindReturnStatement, ast.KindThrowStatement, ast.KindBreakStatement, ast.KindContinueStatement:
			return true
		case ast.KindBlock:
			stmts := st.AsBlock().Statements.Nodes
			for i := len(stmts) - 1; i >= 0; i-- {
				if stmtAlwaysExits(stmts[i]) {
					return true
				}
			}
		case ast.KindIfStatement:
			ifs := st.AsIfStatement()
			return ifs.ElseStatement != nil && stmtAlwaysExits(ifs.ThenStatement) && stmtAlwaysExits(ifs.ElseStatement)
		}
		return false
	}
	var lhsTargetsSym func(lhs *ast.Node) bool
	lhsTargetsSym = func(lhs *ast.Node) bool {
		if lhs == nil {
			return false
		}
		switch lhs.Kind {
		case ast.KindParenthesizedExpression:
			return lhsTargetsSym(lhs.AsParenthesizedExpression().Expression)
		case ast.KindIdentifier:
			return c.resolveSymbol(c.check.GetSymbolAtLocation(lhs)) == recvSym
		case ast.KindBinaryExpression:
			be := lhs.AsBinaryExpression()
			if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken {
				return lhsTargetsSym(be.Left)
			}
		case ast.KindArrayLiteralExpression:
			for _, el := range lhs.AsArrayLiteralExpression().Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					if lhsTargetsSym(el.AsSpreadElement().Expression) {
						return true
					}
				} else if lhsTargetsSym(el) {
					return true
				}
			}
		case ast.KindObjectLiteralExpression:
			for _, prop := range lhs.AsObjectLiteralExpression().Properties.Nodes {
				switch prop.Kind {
				case ast.KindShorthandPropertyAssignment:
					if lhsTargetsSym(prop.AsShorthandPropertyAssignment().Name()) {
						return true
					}
				case ast.KindPropertyAssignment:
					if lhsTargetsSym(prop.AsPropertyAssignment().Initializer) {
						return true
					}
				case ast.KindSpreadAssignment:
					if lhsTargetsSym(prop.AsSpreadAssignment().Expression) {
						return true
					}
				}
			}
		}
		return false
	}
	isConstBinding := recvSym.ValueDeclaration != nil && recvSym.ValueDeclaration.Kind == ast.KindVariableDeclaration &&
		recvSym.ValueDeclaration.Parent != nil && recvSym.ValueDeclaration.Parent.Kind == ast.KindVariableDeclarationList &&
		recvSym.ValueDeclaration.Parent.Flags&ast.NodeFlagsConst != 0
	canBeMutatedByCall := false
	if !isConstBinding {
		if c.capturedSyms[recvSym] || (recvSym.ValueDeclaration != nil && c.capturedDecls[recvSym.ValueDeclaration]) {
			canBeMutatedByCall = true
		} else if g, ok := c.globalDecls[recvSym]; ok && g != nil && g.Mutable {
			canBeMutatedByCall = true
		}
	}
	propAccessMayInvokeAccessor := func(pa *ast.PropertyAccessExpression) bool {
		if pa == nil || pa.Name() == nil {
			return false
		}
		if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); ps != nil {
			if ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
				return true
			}
		}
		if rt := c.check.GetTypeAtLocation(pa.Expression); rt != nil {
			propName := pa.Name().Text()
			checkType := func(t *checker.Type) bool {
				if t == nil {
					return false
				}
				if ps := c.check.GetPropertyOfType(t, propName); ps != nil && ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
					return true
				}
				return false
			}
			if rt.IsUnion() {
				for _, arm := range rt.Types() {
					if checkType(arm) {
						return true
					}
				}
			} else if checkType(rt) {
				return true
			}
		}
		return false
	}
	nodeMayMutateSym := func(n *ast.Node) bool {
		switch n.Kind {
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) && lhsTargetsSym(be.Left) {
				return true
			}
		case ast.KindPrefixUnaryExpression:
			pue := n.AsPrefixUnaryExpression()
			if (pue.Operator == ast.KindPlusPlusToken || pue.Operator == ast.KindMinusMinusToken) && lhsTargetsSym(pue.Operand) {
				return true
			}
		case ast.KindPostfixUnaryExpression:
			poe := n.AsPostfixUnaryExpression()
			if (poe.Operator == ast.KindPlusPlusToken || poe.Operator == ast.KindMinusMinusToken) && lhsTargetsSym(poe.Operand) {
				return true
			}
		case ast.KindForOfStatement:
			if lhsTargetsSym(n.AsForInOrOfStatement().Initializer) {
				return true
			}
		case ast.KindForInStatement:
			if lhsTargetsSym(n.AsForInOrOfStatement().Initializer) {
				return true
			}
		case ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression, ast.KindAwaitExpression:
			if canBeMutatedByCall {
				return true
			}
		case ast.KindPropertyAccessExpression:
			if canBeMutatedByCall && propAccessMayInvokeAccessor(n.AsPropertyAccessExpression()) {
				return true
			}
		case ast.KindBindingElement:
			if canBeMutatedByCall {
				be := n.AsBindingElement()
				propNode := be.PropertyName
				if propNode == nil {
					propNode = be.Name()
				}
				if propNode != nil {
					if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(propNode)); ps != nil && ps.Flags&ast.SymbolFlagsGetAccessor != 0 {
						return true
					}
				}
			}
		}
		return false
	}
	var stmtAssignsSym func(n *ast.Node) bool
	stmtAssignsSym = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if nodeMayMutateSym(n) {
			return true
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if stmtAssignsSym(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var exprAssignsSymBefore func(root, target *ast.Node) bool
	exprAssignsSymBefore = func(root, target *ast.Node) bool {
		if root == nil || root == target {
			return false
		}
		reached := false
		assigned := false
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil || reached || assigned {
				return
			}
			if n == target {
				reached = true
				return
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return reached || assigned
			})
			if reached || assigned {
				return
			}
			if nodeMayMutateSym(n) {
				assigned = true
			}
		}
		walk(root)
		return assigned
	}
	var constraints []discrimConstraint
	scanPrecedingStmts := func(stmts []*ast.Node, cur *ast.Node) bool {
		idx := -1
		for i, s := range stmts {
			if s == cur {
				idx = i
				break
			}
		}
		for i := idx - 1; i >= 0; i-- {
			ps := stmts[i]
			if stmtAssignsSym(ps) {
				return false
			}
			if ps.Kind == ast.KindIfStatement {
				ifs := ps.AsIfStatement()
				if stmtAlwaysExits(ifs.ThenStatement) && ifs.ElseStatement == nil {
					constraints = append(constraints, extractChecks(ifs.Expression, false)...)
				} else if ifs.ElseStatement != nil && stmtAlwaysExits(ifs.ElseStatement) && !stmtAlwaysExits(ifs.ThenStatement) {
					constraints = append(constraints, extractChecks(ifs.Expression, true)...)
				}
			}
		}
		return true
	}
	for cur := recvNode; cur != nil && cur.Parent != nil; cur = cur.Parent {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor,
			ast.KindClassDeclaration, ast.KindClassExpression:
			goto doneWalk
		case ast.KindSourceFile:
			scanPrecedingStmts(parent.AsSourceFile().Statements.Nodes, cur)
			goto doneWalk
		case ast.KindWhileStatement, ast.KindDoStatement, ast.KindForStatement,
			ast.KindForOfStatement, ast.KindForInStatement:
			if stmtAssignsSym(parent) {
				goto doneWalk
			}
		case ast.KindIfStatement:
			ifs := parent.AsIfStatement()
			if cur == ifs.ThenStatement {
				if stmtAssignsSym(ifs.Expression) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ifs.Expression, true)...)
			} else if cur == ifs.ElseStatement {
				if stmtAssignsSym(ifs.Expression) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ifs.Expression, false)...)
			}
		case ast.KindConditionalExpression:
			ce := parent.AsConditionalExpression()
			if cur == ce.WhenTrue {
				if stmtAssignsSym(ce.Condition) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ce.Condition, true)...)
			} else if cur == ce.WhenFalse {
				if stmtAssignsSym(ce.Condition) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ce.Condition, false)...)
			}
		case ast.KindBinaryExpression:
			be := parent.AsBinaryExpression()
			if cur == be.Right && be.OperatorToken != nil {
				if stmtAssignsSym(be.Left) {
					goto doneWalk
				}
				if be.OperatorToken.Kind == ast.KindAmpersandAmpersandToken {
					constraints = append(constraints, extractChecks(be.Left, true)...)
				} else if be.OperatorToken.Kind == ast.KindBarBarToken {
					constraints = append(constraints, extractChecks(be.Left, false)...)
				}
			} else if cur == be.Left && be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) &&
				(be.Left.Kind == ast.KindArrayLiteralExpression || be.Left.Kind == ast.KindObjectLiteralExpression) {
				if stmtAssignsSym(be.Right) {
					goto doneWalk
				}
			}
		case ast.KindVariableDeclaration:
			vd := parent.AsVariableDeclaration()
			if cur == vd.Name() && stmtAssignsSym(vd.Initializer) {
				goto doneWalk
			}
		case ast.KindTryStatement:
			ts := parent.AsTryStatement()
			if cur == ts.CatchClause {
				if stmtAssignsSym(ts.TryBlock) {
					goto doneWalk
				}
			} else if cur == ts.FinallyBlock {
				if stmtAssignsSym(ts.TryBlock) || (ts.CatchClause != nil && stmtAssignsSym(ts.CatchClause)) {
					goto doneWalk
				}
			}
		case ast.KindBlock:
			if !scanPrecedingStmts(parent.AsBlock().Statements.Nodes, cur) {
				goto doneWalk
			}
		case ast.KindSwitchStatement:
			sw := parent.AsSwitchStatement()
			if cur == sw.CaseBlock && stmtAssignsSym(sw.Expression) {
				goto doneWalk
			}
		case ast.KindCaseBlock:
			// Handled precisely by CaseClause/DefaultClause (including fallthrough and case expressions).
		case ast.KindCaseClause, ast.KindDefaultClause:
			clauseNode := parent.AsCaseOrDefaultClause()
			if cur == clauseNode.Expression {
				if parent.Parent != nil && parent.Parent.Kind == ast.KindCaseBlock {
					for _, cl := range parent.Parent.AsCaseBlock().Clauses.Nodes {
						if cl == parent {
							break
						}
						if cl.Kind == ast.KindCaseClause && stmtAssignsSym(cl.AsCaseOrDefaultClause().Expression) {
							goto doneWalk
						}
					}
				}
				break
			}
			clauseStmts := clauseNode.Statements.Nodes
			if !scanPrecedingStmts(clauseStmts, cur) {
				goto doneWalk
			}
			if parent.Parent != nil && parent.Parent.Kind == ast.KindCaseBlock {
				clauses := parent.Parent.AsCaseBlock().Clauses.Nodes
				ci := -1
				for i, cl := range clauses {
					if cl == parent {
						ci = i
						break
					}
				}
				clauseExits := func(cl *ast.Node) bool {
					stList := cl.AsCaseOrDefaultClause().Statements.Nodes
					for k := len(stList) - 1; k >= 0; k-- {
						if stmtAlwaysExits(stList[k]) {
							return true
						}
					}
					return false
				}
				if ci >= 0 {
					maxExprIdx := ci
					if parent.Kind == ast.KindDefaultClause {
						maxExprIdx = len(clauses) - 1
					}
					for k := 0; k <= maxExprIdx; k++ {
						if clauses[k].Kind == ast.KindCaseClause && stmtAssignsSym(clauses[k].AsCaseOrDefaultClause().Expression) {
							goto doneWalk
						}
					}
					for k := ci - 1; k >= 0; k-- {
						if clauseExits(clauses[k]) {
							break
						}
						if stmtAssignsSym(clauses[k]) {
							goto doneWalk
						}
					}
					if parent.Parent.Parent != nil && parent.Parent.Parent.Kind == ast.KindSwitchStatement {
						sw := parent.Parent.Parent.AsSwitchStatement()
						if stmtAssignsSym(sw.Expression) {
							goto doneWalk
						}
						swExpr := sw.Expression
						for swExpr != nil && swExpr.Kind == ast.KindParenthesizedExpression {
							swExpr = swExpr.AsParenthesizedExpression().Expression
						}
						if swExpr != nil && swExpr.Kind == ast.KindPropertyAccessExpression {
							pa := swExpr.AsPropertyAccessExpression()
							obj := pa.Expression
							for obj != nil && obj.Kind == ast.KindParenthesizedExpression {
								obj = obj.AsParenthesizedExpression().Expression
							}
							if obj != nil && obj.Kind == ast.KindIdentifier && c.resolveSymbol(c.check.GetSymbolAtLocation(obj)) == recvSym && pa.Name() != nil {
								fname := pa.Name().Text()
								if parent.Kind == ast.KindCaseClause {
									// Walk backward across fallthrough clauses to collect all possible case tags reaching `ci`.
									var matchTags []string
									fellFromDefault := false
									okCase := true
									for k := ci; k >= 0; k-- {
										cl := clauses[k]
										if k < ci && clauseExits(cl) {
											break
										}
										if cl.Kind == ast.KindDefaultClause {
											fellFromDefault = true
											break
										}
										tgs, okT := checkerTypeLiteralTags(c.check.GetTypeAtLocation(cl.AsCaseOrDefaultClause().Expression))
										if !okT || len(tgs) == 0 {
											okCase = false
											break
										}
										matchTags = append(matchTags, tgs...)
									}
									if okCase && !fellFromDefault && len(matchTags) > 0 {
										constraints = append(constraints, discrimConstraint{field: fname, tags: matchTags, wantMatch: true})
									}
								} else {
									// Default clause: exclude every preceding case that cannot fall through into default.
									canFallIntoDefault := false
									for k := ci - 1; k >= 0; k-- {
										cl := clauses[k]
										if !clauseExits(cl) {
											canFallIntoDefault = true
											continue
										}
										if !canFallIntoDefault && cl.Kind == ast.KindCaseClause {
											if tgs, okT := checkerTypeLiteralTags(c.check.GetTypeAtLocation(cl.AsCaseOrDefaultClause().Expression)); okT && len(tgs) == 1 {
												constraints = append(constraints, discrimConstraint{field: fname, tags: tgs, wantMatch: false})
											}
										}
										canFallIntoDefault = false
									}
								}
							}
						}
					}
				}
			}
		default:
			if exprAssignsSymBefore(parent, cur) {
				goto doneWalk
			}
		}
	}
doneWalk:
	if len(constraints) == 0 {
		return nil
	}
	var filtered []string
	for _, p := range parts {
		baseID := p
		if b := c.readonlyViewBase[p]; b != "" {
			baseID = b
		}
		keep := true
		for _, cs := range constraints {
			if c.typeFieldHasNonLit[baseID][cs.field] {
				continue
			}
			expLits := c.typeFieldLiterals[baseID][cs.field]
			if len(expLits) == 0 {
				continue
			}
			if cs.wantMatch {
				overlap := false
				for _, tg := range cs.tags {
					if expLits[tg] {
						overlap = true
						break
					}
				}
				if !overlap {
					keep = false
					break
				}
			} else if len(cs.tags) == 1 && len(expLits) == 1 && expLits[cs.tags[0]] {
				// Never eliminate an arm on `x.field !== "tag"` when `field` is optional, nullable, or absent on that arm.
				fieldCanBeMissing := false
				if baseTD := c.typeByID[baseID]; baseTD != nil {
					if fIdx := schema.FindFieldIndex(baseTD, cs.field); fIdx >= 0 {
						f := baseTD.Fields[fIdx]
						if f.Optional || types.RemoveNullishUnion(f.Type) != f.Type {
							fieldCanBeMissing = true
						}
					} else if gSlot := c.findMethod(baseTD, cs.field, "getter"); gSlot != nil {
						_, gt := c.resolveMethodSlotSig(*gSlot)
						if types.RemoveNullishUnion(gt) != gt {
							fieldCanBeMissing = true
						}
					} else {
						fieldCanBeMissing = true
					}
				}
				if !fieldCanBeMissing {
					keep = false
					break
				}
			}
		}
		if keep {
			filtered = append(filtered, p)
		}
	}
	if len(filtered) > 0 && len(filtered) < len(parts) {
		return filtered
	}
	return nil
}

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
				if prelude.ScalarTypes[p] && p != "bool" {
					numMembers = append(numMembers, p)
				}
			}
			if len(numMembers) == 1 {
				target = numMembers[0]
			} else if isFloatTok {
				var floatMembers []string
				for _, p := range numMembers {
					if p == "f16" || p == "f32" || p == "f64" {
						floatMembers = append(floatMembers, p)
					}
				}
				if len(floatMembers) == 1 {
					target = floatMembers[0]
				}
			}
		}
	}
	if target == "" || (!prelude.ScalarTypes[target] || target == "bool") {
		if isFloatTok {
			target = "f64"
		} else {
			// R01 Section 4.1: Untyped integer literals default to i32.
			target = "i32"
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
		switch n {
		case "readSpan", "mutSpan", "stringView", "stringViewLossy", "stringFromUtf8", "stringViewToString",
			"gpuGlobalInvocationIdX", "gpuGlobalInvocationIdY", "gpuGlobalInvocationIdZ",
			"isNaN", "isFinite":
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


func extractUniqueNumericScalarHint(t string) string {
	if prelude.ScalarTypes[t] && t != "bool" {
		return t
	}
	parts := types.SplitUnionTopLevel(t)
	if len(parts) <= 1 {
		return ""
	}
	var numMembers []string
	for _, p := range parts {
		if prelude.ScalarTypes[p] && p != "bool" {
			numMembers = append(numMembers, p)
		}
	}
	if len(numMembers) == 1 {
		return numMembers[0]
	}
	// If union contains multiple numeric scalars, pass full union so lowerNumericLiteral can disambiguate float vs int!
	if len(numMembers) > 1 {
		return t
	}
	return ""
}


func logicalAssignResultType(op, lhsType, rhsType string) string {
	if op == "??=" || op == "||=" {
		nonNull := types.RemoveNullishUnion(lhsType)
		if nonNull == "never" {
			return rhsType
		}
		if rhsType == "" || rhsType == "never" {
			return nonNull
		}
		if nonNull == "unknown" || rhsType == "unknown" {
			return "unknown"
		}
		return mergeHirUnionTypes(nonNull, rhsType)
	}
	return lhsType
}

func (c *hirCompiler) checkReadonlyPropertyWrite(recvType, prop string, recvNode *ast.Node, fb *hirFnBuild, sf *ast.SourceFile, diagNode *ast.Node) {
	if recvType == "" || prop == "" {
		return
	}
	isDirectThis := false
	if recvNode != nil {
		un := recvNode
		for un != nil && un.Kind == ast.KindParenthesizedExpression {
			un = un.AsParenthesizedExpression().Expression
		}
		if un != nil && un.Kind == ast.KindThisKeyword {
			isDirectThis = true
		}
	}
	code := "r01-d-scalar-type"
	rule := "r01-conversions"
	if fb != nil && fb.fn != nil && fb.fn.Kind == "ecs_system" {
		code = "r10-kernel-illegal-effect"
		rule = "r01-kernel"
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)) {
		if baseID := c.readonlyViewBase[arm]; baseID != "" {
			baseName := baseID
			if btd := c.typeByID[baseID]; btd != nil {
				baseName = btd.Name
			}
			c.addError(code, rule, "types",
				fmt.Sprintf("cannot assign to property '%s' on Readonly<%s>", prop, baseName), sf, diagNode)
			return
		}
		if guarded := c.readonlyGuardedMembers[arm]; guarded != nil && guarded[prop] {
			baseName := arm
			if td := c.typeByID[arm]; td != nil {
				baseName = td.Name
			}
			c.addError(code, rule, "types",
				fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, baseName), sf, diagNode)
			return
		}
		if td := c.typeByID[arm]; td != nil {
			if fIdx := schema.FindFieldIndex(td, prop); fIdx >= 0 && td.Fields[fIdx].Readonly {
				if !(fb != nil && fb.fn != nil && fb.fn.Kind == "constructor" && isDirectThis) {
					c.addError(code, rule, "types",
						fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, td.Name), sf, diagNode)
					return
				}
			}
		}
	}
}

func (c *hirCompiler) checkInterveningCallPropWrite(recv *schema.Expr, recvType, prop string, recvNode *ast.Node, sf *ast.SourceFile, diagNode *ast.Node) {
	if recv == nil || recvNode == nil || prop == "" || !c.symMayBeMutatedByInterveningCall(recvNode) {
		return
	}
	if types.RemoveNullishUnion(recv.Type) != recv.Type {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot access property '%s' on nullable captured/global '%s' after an intervening call; re-check nullability or bind to a local const", prop, recv.Type), sf, diagNode)
		return
	}
	if uParts := types.SplitUnionTopLevel(recvType); len(uParts) > 1 {
		missingOnArm := false
		for _, p := range uParts {
			if p == "null" || p == "undefined" {
				continue
			}
			if _, _, okB := compat.ResolveBuiltinField(p, prop); okB {
				continue
			}
			if ft, fIdx := c.resolveMemberField(p, prop); (ft != "" && ft != "unknown") || fIdx >= 0 {
				continue
			}
			if pTD := c.typeByID[p]; pTD != nil {
				c.ensureTypePopulated(pTD)
				if c.findMethod(pTD, prop, "setter") != nil || c.findMethod(pTD, prop, "getter") != nil {
					continue
				}
			}
			missingOnArm = true
			break
		}
		if missingOnArm {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot rely on narrowed variant property '%s' of mutable captured/global union '%s' across an intervening call; re-check discriminant or bind to a local const", prop, recvType), sf, diagNode)
		}
		return
	}
	if cleanBase := types.RemoveNullishUnion(recvType); cleanBase != "" {
		hasOnBase := false
		if _, _, okB := compat.ResolveBuiltinField(cleanBase, prop); okB {
			hasOnBase = true
		} else if ft, fIdx := c.resolveMemberField(cleanBase, prop); (ft != "" && ft != "unknown") || fIdx >= 0 {
			hasOnBase = true
		} else if pTD := c.typeByID[cleanBase]; pTD != nil {
			c.ensureTypePopulated(pTD)
			if c.findMethod(pTD, prop, "setter") != nil || c.findMethod(pTD, prop, "getter") != nil || c.structLitOpenVal[pTD.ID] != "" {
				hasOnBase = true
			}
		}
		if !hasOnBase && (cleanBase == "unknown" || c.typeByID[cleanBase] != nil) {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot rely on narrowed property '%s' of mutable captured/global/field '%s' across an intervening call; re-check narrowing or bind to a local const", prop, recvType), sf, diagNode)
		}
	}
}

func (c *hirCompiler) lowerBinaryExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	be := node.AsBinaryExpression()
	op := schema.TokenToOpStr(be.OperatorToken.Kind)
	fb := scope.fn
	sf := fb.file

	if op == "instanceof" {
		lhs := c.lowerExpr(be.Left, "", scope)
		sym := c.resolveStaticClassAliasSym(be.Right, 0)
		if td, ok := c.typeBySym[sym]; ok && td != nil {
			return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: td.ID, Span: sp}
		}
		if clsDecl, isGenCls := c.classDecls[sym]; isGenCls && clsDecl != nil {
			clsName := ""
			if cd := clsDecl.AsClassDeclaration(); cd.Name() != nil {
				clsName = cd.Name().Text()
			}
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("'instanceof' on generic class '%s' is unsupported because specializations are monomorphized; use a concrete non-generic base class or discriminant tag", clsName), sf, node)
			return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp}
		}
		rhsNode := be.Right
		for rhsNode != nil && rhsNode.Kind == ast.KindParenthesizedExpression {
			rhsNode = rhsNode.AsParenthesizedExpression().Expression
		}
		if rhsNode != nil && rhsNode.Kind == ast.KindIdentifier && c.isPreludeBuiltin(rhsNode) {
			if rhsName := rhsNode.Text(); rhsName == "Map" || rhsName == "Set" {
				return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: "builtin:" + rhsName, Span: sp}
			} else if rhsName == "Error" {
				errTD := c.ensureBuiltinErrorType(c.resolveSymbol(c.check.GetSymbolAtLocation(rhsNode)))
				return &schema.Expr{Kind: "instanceof", Type: "bool", Left: lhs, Target: errTD.ID, Span: sp}
			}
		}
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			"'instanceof' requires a concrete non-generic class constructor", sf, node)
		return &schema.Expr{Kind: "bool_lit", Type: "bool", BoolVal: false, Span: sp}
	}

	// Comma operator (`(a, b)`) -> evaluate left then right, yielding right's value and type!
	if be.OperatorToken.Kind == ast.KindCommaToken {
		lhs := c.lowerExpr(be.Left, "", scope)
		rhs := c.lowerExpr(be.Right, expectedType, scope)
		return &schema.Expr{Kind: "seq", Type: rhs.Type, Args: []*schema.Expr{lhs, rhs}, Span: sp}
	}

	if op == "??" {
		lhsExpected := ""
		if expectedType != "" && expectedType != "unknown" {
			lhsExpected = mergeHirUnionTypes(expectedType, "null|undefined")
		}
		lhs := c.lowerExpr(be.Left, lhsExpected, scope)
		nonNull := types.RemoveNullishUnion(lhs.Type)
		hasUnknown := nonNull == "unknown" || slices.Contains(types.SplitUnionTopLevel(nonNull), "unknown")
		rhsTarget := expectedType
		if rhsTarget == "" || rhsTarget == "unknown" {
			if nonNull != "never" && !hasUnknown {
				rhsTarget = nonNull
			}
		}
		rhs := c.lowerExpr(be.Right, rhsTarget, scope)
		rhsHasUnknown := rhs.Type == "unknown" || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "unknown")
		var resType string
		if hasUnknown || rhsHasUnknown {
			resType = "unknown"
		} else if nonNull == "never" {
			resType = rhs.Type
		} else if rhs.Type == "never" {
			resType = nonNull
		} else if nonNull == rhs.Type {
			resType = nonNull
		} else {
			rhsNonNull := types.RemoveNullishUnion(rhs.Type)
			if rhsNonNull != "never" && rhsNonNull != "" {
				rhsToLhsErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(nonNull, rhsNonNull, nil, nil, 0) })
				if !rhsToLhsErr {
					resType = nonNull
					for _, rp := range types.SplitUnionTopLevel(rhs.Type) {
						if (rp == "null" || rp == "undefined") && !slices.Contains(types.SplitUnionTopLevel(resType), rp) {
							resType = mergeHirUnionTypes(resType, rp)
						}
					}
				} else {
					lhsToRhsErr, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(rhsNonNull, nonNull, nil, nil, 0) })
					if !lhsToRhsErr {
						resType = rhs.Type
					} else {
						resType = mergeHirUnionTypes(nonNull, rhs.Type)
					}
				}
			} else {
				resType = mergeHirUnionTypes(nonNull, rhs.Type)
			}
		}
		return &schema.Expr{Kind: "nullish", Type: resType, Left: lhs, Right: rhs, Span: sp}
	}

	if schema.IsAssignOp(op) {
		isShiftAssign := op == "<<=" || op == ">>=" || op == ">>>="
		isBitAssign := op == "&=" || op == "|=" || op == "^="
		lhsNode := be.Left
		for lhsNode != nil && lhsNode.Kind == ast.KindParenthesizedExpression {
			lhsNode = lhsNode.AsParenthesizedExpression().Expression
		}
		// Destructuring assignment (`[a, b] = [b, a]`, `({ a, b } = o)`) -> evaluate RHS once into a temp local, then assign targets in sequence!
		if op == "=" && lhsNode != nil && (lhsNode.Kind == ast.KindArrayLiteralExpression || lhsNode.Kind == ast.KindObjectLiteralExpression) {
			return c.lowerDestructuringAssign(lhsNode, be.Right, scope, sp)
		}
		// Handle `super.prop <op>= v` setter invocation (including compound `super.val += 5`!)
		if lhsNode != nil && lhsNode.Kind == ast.KindPropertyAccessExpression && lhsNode.AsPropertyAccessExpression().Expression.Kind == ast.KindSuperKeyword {
			pa := lhsNode.AsPropertyAccessExpression()
			prop := pa.Name().Text()
			if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
				if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
					if setter := c.findMethod(baseTD, prop, "setter"); setter != nil {
						paramT := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							paramT = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							paramT = setter.ParamTypes[0]
						}
						if paramT == "" {
							paramT, _ = c.resolveMemberField(baseTD.ID, prop)
						}
						rhsTarget := paramT
						if isShiftAssign {
							rhsTarget = "i32"
						}
						rhs := c.lowerExpr(be.Right, rhsTarget, scope)
						c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
						}
						var recvExpr *schema.Expr
						if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
							recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
						} else {
							recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
						}
						tmpNew := fb.allocTemp("val", paramT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
						var steps []*schema.Expr
						if op != "=" {
							var curVal *schema.Expr
							if getter := c.findMethod(baseTD, prop, "getter"); getter != nil {
								if getter.FunctionID != "" {
									fb.directCalls[getter.FunctionID] = true
									if strings.HasPrefix(getter.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								getRet := paramT
								if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
									if r := c.ensureFunctionReturnType(gFn); r != "" && r != "void" {
										getRet = r
									}
								} else if getter.ReturnType != "" {
									getRet = getter.ReturnType
								}
								curVal = &schema.Expr{
									Kind: "super_method", Type: getRet, Name: prop, Target: getter.FunctionID,
									OwnerType: baseTD.ID, Receiver: recvExpr, Span: schema.NodeSpan(sf, be.Left),
								}
							} else {
								if c.checkWriteOnlySetterRead(baseTD.ID, prop, sf, be.Left) {
									return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
								}
								fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
								curVal = &schema.Expr{
									Kind: "prop_get", Type: fType, Name: prop, OwnerType: baseTD.ID,
									FieldIndex: fIdx, Receiver: recvExpr, Span: schema.NodeSpan(sf, be.Left),
								}
							}
							binOp := strings.TrimSuffix(op, "=")
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
							var computed *schema.Expr
							if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
								fb.effects["alloc"] = true
								fb.effects["managed_ref"] = true
								computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
							} else if binOp == "**" {
								computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
							} else if binOp == "??" {
								computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
							} else {
								computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
							}
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
						} else {
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
						}
						steps = append(steps,
							&schema.Expr{Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID, OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{newLocal}, Span: sp},
							newLocal,
						)
						return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
					}
				}
			}
		}
		// Handle property assignment BEFORE calling lowerExpr(be.Left) so getter+setter properties
		// evaluate receiver ONCE via temp local and lower to setter method_call returning the assigned value!
		if lhsNode != nil && lhsNode.Kind == ast.KindPropertyAccessExpression {
			pa := lhsNode.AsPropertyAccessExpression()
			prop := c.propAccessMemberName(pa.Name())
			propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
			if _, isGlobal := c.globalDecls[propSym]; !isGlobal {
				// Static setter (`Vec.s = v`, `Vec.s += v`, `GenBox.s = v`, ambient static setter)
				if sGetterFn, sSetterFn, sGetterSlot, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
					paramT := ""
					setterID := ""
					if sSetterFn != nil {
						setterID = sSetterFn.ID
						if len(sSetterFn.Params) >= 1 {
							paramT = sSetterFn.Params[0].Type
						}
					} else if sSetterSlot != nil {
						setterID = sSetterSlot.FunctionID
						if len(sSetterSlot.ParamTypes) > 0 {
							paramT = sSetterSlot.ParamTypes[0]
						}
					}
					rhsTarget := paramT
					if isShiftAssign {
						rhsTarget = "i32"
					}
					rhs := c.lowerExpr(be.Right, rhsTarget, scope)
					c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
					if setterID != "" {
						fb.directCalls[setterID] = true
						if strings.HasPrefix(setterID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					tmpNew := fb.allocTemp("val", paramT, sp)
					newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
					var steps []*schema.Expr
					if op != "=" {
						var curVal *schema.Expr
						if sGetterFn != nil || sGetterSlot != nil {
							getterID := ""
							getRet := paramT
							if sGetterFn != nil {
								getterID = sGetterFn.ID
								if r := c.ensureFunctionReturnType(sGetterFn); r != "" && r != "void" && r != "unknown" {
									getRet = r
								}
							} else if sGetterSlot != nil {
								getterID = sGetterSlot.FunctionID
								if sGetterSlot.ReturnType != "" {
									getRet = sGetterSlot.ReturnType
								}
							}
							if getterID != "" {
								fb.directCalls[getterID] = true
								if strings.HasPrefix(getterID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							curVal = &schema.Expr{Kind: "call", Type: getRet, Name: prop, Target: getterID, Span: schema.NodeSpan(sf, be.Left)}
						} else {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("cannot read write-only static setter property '%s'", prop), sf, be.Left)
							return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
						}
						binOp := strings.TrimSuffix(op, "=")
						if curVal.Type != "undefined" {
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
						}
						var computed *schema.Expr
						if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
							fb.effects["alloc"] = true
							fb.effects["managed_ref"] = true
							computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
						} else if binOp == "**" {
							computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
						} else if binOp == "??" {
							computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
						} else {
							computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
						}
						steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
					} else {
						steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
					}
					steps = append(steps,
						&schema.Expr{Kind: "call", Type: "void", Name: prop, Target: setterID, Args: []*schema.Expr{newLocal}, Span: sp},
						newLocal,
					)
					return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				if c.isManagedRefType(recv.Type) {
					fb.effects["managed_ref"] = true
				}
				recvType := c.narrowUnionTypeByCFA(recv.Type, pa.Expression, fb.typeSubst, fb.checkerSubst)
				c.checkReadonlyPropertyWrite(recvType, prop, pa.Expression, fb, sf, be.Left)
				c.checkInterveningCallPropWrite(recv, recvType, prop, pa.Expression, sf, be.Left)
				if td := c.typeByID[recvType]; td != nil {
					if setter := c.findMethod(td, prop, "setter"); setter != nil {
						paramT := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							paramT = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							paramT = setter.ParamTypes[0]
						}
						if paramT == "" {
							paramT, _ = c.resolveMemberField(td.ID, prop)
						}
						rhsTarget := paramT
						if isShiftAssign {
							rhsTarget = "i32"
						}
						rhs := c.lowerExpr(be.Right, rhsTarget, scope)
						c.validateAssignOpScalars(op, paramT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
							if strings.HasPrefix(setter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						// Evaluate receiver ONCE into a temp local so side-effecting receivers (`getH(h).val += 5`)
						// are NEVER double-evaluated, and yield the assigned value (not setter's `void`)!
						tmpRecv := fb.allocTemp("recv", td.ID, sp)
						recvLocal := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
						recvAssign := &schema.Expr{Kind: "assign", Type: td.ID, Op: "=", Left: recvLocal, Right: recv, Span: sp}

						tmpNew := fb.allocTemp("val", paramT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
						steps := []*schema.Expr{recvAssign}

						if op != "=" {
							var curVal *schema.Expr
							if getter := c.findMethod(td, prop, "getter"); getter != nil {
								if getter.FunctionID != "" {
									fb.directCalls[getter.FunctionID] = true
									if strings.HasPrefix(getter.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								getRet := ""
								if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
									getRet = c.ensureFunctionReturnType(gFn)
								}
								if getRet == "" || getRet == "void" || getRet == "unknown" {
									getRet = getter.ReturnType
								}
								if getRet == "" || getRet == "void" {
									getRet = paramT
								}
								curVal = &schema.Expr{
									Kind: "method_call", Type: getRet, Name: prop, Target: getter.FunctionID,
									OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: recvLocal,
									Span: schema.NodeSpan(sf, be.Left),
								}
							} else {
								if c.checkWriteOnlySetterRead(td.ID, prop, sf, be.Left) {
									return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
								}
								fType, fIdx := c.resolveMemberField(td.ID, prop)
								curVal = &schema.Expr{
									Kind: "prop_get", Type: fType, Name: prop, OwnerType: td.ID,
									FieldIndex: fIdx, Receiver: recvLocal, Span: schema.NodeSpan(sf, be.Left),
								}
							}
							binOp := strings.TrimSuffix(op, "=")
							if binOp == "??" {
								c.checkScalarCompat(paramT, types.RemoveNullishUnion(curVal.Type), sf, be.Left)
							} else {
								c.validateAssignOpScalars(op, curVal.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
								c.checkScalarCompat(paramT, curVal.Type, sf, be.Left)
							}
							var computed *schema.Expr
							if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
								fb.effects["alloc"] = true
								fb.effects["managed_ref"] = true
								computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
							} else if binOp == "**" {
								computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
							} else if binOp == "??" {
								computed = &schema.Expr{Kind: "nullish", Type: paramT, Left: curVal, Right: rhs, Span: sp}
							} else {
								computed = &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
							}
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: computed, Span: sp})
						} else {
							steps = append(steps, &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: rhs, Span: sp})
						}
						setterCall := &schema.Expr{
							Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
							OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recvLocal,
							Args: []*schema.Expr{newLocal}, Span: sp,
						}
						steps = append(steps, setterCall, newLocal)
						return &schema.Expr{Kind: "seq", Type: paramT, Args: steps, Span: sp}
					}
				}
				// Plain property assignment (including union receivers, builtin `.length`, & compound `+=`, `-=`, etc.)!
				fType, fIdx := c.resolveMemberField(recvType, prop)
				if fType == "unknown" || fType == "" {
					if bt, ro, ok := compat.ResolveBuiltinField(types.RemoveNullishUnion(recvType), prop); ok {
						fType = bt
						if ro {
							c.addError("r01-span-readonly", "r01-spans", "types",
								fmt.Sprintf("cannot assign to read-only property '%s' on '%s'", prop, recvType), sf, be.Left)
						}
					}
				}
				if fType == "unknown" {
					fType = c.resolveCheckerType(c.check.GetTypeAtLocation(be.Left), fb.checkerSubst, 0)
				}
				rhsTarget := fType
				if isShiftAssign {
					rhsTarget = "i32"
				} else if op == "??=" || op == "||=" {
					if nn := types.RemoveNullishUnion(fType); nn != "" && nn != "never" {
						rhsTarget = nn
					}
				}
				rhs := c.lowerExpr(be.Right, rhsTarget, scope)
				if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)); len(unionParts) > 1 {
					if op != "=" && c.checkWriteOnlySetterRead(recvType, prop, sf, be.Left) {
						return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
					}
					anyAccessor := false
					for _, arm := range unionParts {
						armT := ""
						if armTD := c.typeByID[arm]; armTD != nil {
							c.ensureTypePopulated(armTD)
							if ss := c.findMethod(armTD, prop, "setter"); ss != nil {
								anyAccessor = true
								if ss.FunctionID != "" {
									fb.directCalls[ss.FunctionID] = true
									if strings.HasPrefix(ss.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								if sFn := c.fnByID[ss.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
									armT = sFn.Params[1].Type
								} else if len(ss.ParamTypes) > 0 {
									armT = ss.ParamTypes[0]
								}
							}
							if sg := c.findMethod(armTD, prop, "getter"); sg != nil {
								anyAccessor = true
								if op != "=" {
									if sg.FunctionID != "" {
										fb.directCalls[sg.FunctionID] = true
										if strings.HasPrefix(sg.FunctionID, "extern:") {
											fb.effects["host_call"] = true
										}
									}
									armReadT := ""
									if gFn := c.fnByID[sg.FunctionID]; gFn != nil {
										armReadT = c.ensureFunctionReturnType(gFn)
									}
									if armReadT == "" || armReadT == "void" || armReadT == "unknown" {
										armReadT = sg.ReturnType
									}
									if armReadT != "" && armReadT != "unknown" {
										if strings.TrimSuffix(op, "=") == "??" {
											if armT != "" {
												c.checkScalarCompat(armT, types.RemoveNullishUnion(armReadT), sf, be.Left)
											}
										} else {
											c.validateAssignOpScalars(op, armReadT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
											if armT != "" {
												c.checkScalarCompat(armT, armReadT, sf, be.Left)
											}
										}
									}
								}
							}
						}
						if armT == "" {
							armT, _ = c.resolveMemberField(arm, prop)
						}
						c.validateAssignOpScalars(op, armT, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
					}
					if anyAccessor && op != "=" {
						tmpRecv := fb.allocTemp("recv", recvType, sp)
						recvLocal := &schema.Expr{Kind: "local", Type: recvType, Name: tmpRecv, Span: sp}
						recvAssign := &schema.Expr{Kind: "assign", Type: recvType, Op: "=", Left: recvLocal, Right: recv, Span: sp}
						curVal := &schema.Expr{Kind: "method_call", Type: fType, Name: prop, OwnerType: recvType, Receiver: recvLocal, Span: schema.NodeSpan(sf, be.Left)}
						binOp := strings.TrimSuffix(op, "=")
						resT := logicalAssignResultType(op, fType, rhs.Type)
						var computed *schema.Expr
						if binOp == "+" && (curVal.Type == "string" || rhs.Type == "string") {
							fb.effects["alloc"] = true
							fb.effects["managed_ref"] = true
							computed = &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: curVal, Right: rhs, Span: sp}
						} else if binOp == "**" {
							computed = &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{curVal, rhs}, Span: sp}
						} else if binOp == "??" {
							computed = &schema.Expr{Kind: "nullish", Type: resT, Left: curVal, Right: rhs, Span: sp}
						} else {
							computed = &schema.Expr{Kind: "binary", Type: resT, Op: binOp, Left: curVal, Right: rhs, Span: sp}
						}
						tmpNew := fb.allocTemp("val", resT, sp)
						newLocal := &schema.Expr{Kind: "local", Type: resT, Name: tmpNew, Span: sp}
						newAssign := &schema.Expr{Kind: "assign", Type: resT, Op: "=", Left: newLocal, Right: computed, Span: sp}
						writeExpr := &schema.Expr{Kind: "prop_set", Type: resT, Op: "=", Name: prop, OwnerType: recvType, FieldIndex: -1, Receiver: recvLocal, Right: newLocal, Span: sp}
						return &schema.Expr{Kind: "seq", Type: resT, Args: []*schema.Expr{recvAssign, newAssign, writeExpr, newLocal}, Span: sp}
					}
				} else {
					c.validateAssignOpScalars(op, fType, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
				}
				if op == "+=" && (fType == "string" || rhs.Type == "string") {
					fb.effects["alloc"] = true
				}
				propResT := logicalAssignResultType(op, fType, rhs.Type)
				return &schema.Expr{
					Kind: "prop_set", Type: propResT, Op: op, Name: prop, OwnerType: recvType,
					FieldIndex: fIdx, Receiver: recv, Right: rhs, Span: sp,
				}
			}
		}

		var lhs *schema.Expr
		if op == "=" {
			lhs = c.lowerAssignTargetExpr(be.Left, scope)
		} else {
			lhs = c.lowerExpr(be.Left, "", scope)
		}
		c.recordWriteEffect(lhs, fb)
		rhsTarget := lhs.Type
		if isShiftAssign {
			rhsTarget = "i32"
		} else if op == "??=" || op == "||=" {
			if nn := types.RemoveNullishUnion(lhs.Type); nn != "" && nn != "never" {
				rhsTarget = nn
			}
		}
		rhs := c.lowerExpr(be.Right, rhsTarget, scope)
		if lhs.Kind == "elem_get" {
			c.validateElemWrite(lhs, op, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
		} else {
			c.validateAssignOpScalars(op, lhs.Type, rhs.Type, isShiftAssign, isBitAssign, sf, be.Left, be.Right)
		}
		if op == "+=" && (lhs.Type == "string" || rhs.Type == "string") {
			fb.effects["alloc"] = true
		}
		assignResT := logicalAssignResultType(op, lhs.Type, rhs.Type)
		if lhs.Kind == "elem_get" {
			return &schema.Expr{
				Kind: "elem_set", Type: assignResT, Op: op, Receiver: lhs.Receiver,
				Args: append(lhs.Args, rhs), Span: sp,
			}
		}
		return &schema.Expr{Kind: "assign", Type: assignResT, Op: op, Left: lhs, Right: rhs, Span: sp}
	}

	// Bidirectional contextual typing for untyped numeric literals (`a + 1` where `a: i8`, `1 + a`, `x < 3.5` where `x: f32`, `a + (c ? 1.0 : 2.0)`)!
	var lhs, rhs *schema.Expr
	leftLit := schema.IsNumericLiteralExprNode(be.Left)
	rightLit := schema.IsNumericLiteralExprNode(be.Right)
	isShift := op == "<<" || op == ">>" || op == ">>>"
	isBitwise := op == "&" || op == "|" || op == "^"
	if isShift {
		lhs = c.lowerExpr(be.Left, expectedType, scope)
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				c.addError("r01-d-scalar-type", "r01-shifts", "types",
					fmt.Sprintf("shift operand must be an integer scalar, got '%s'", lhs.Type), sf, be.Left)
			}
		}
		rhs = c.lowerExpr(be.Right, "i32", scope)
		if rhs.Type != "i32" {
			c.addError("r01-d-shift-count-type", "r01-shifts", "types",
				fmt.Sprintf("shift count must have type i32, got '%s'", rhs.Type), sf, be.Right)
		}
	} else if op == "**" {
		lhs = c.lowerExpr(be.Left, "f64", scope)
		rhs = c.lowerExpr(be.Right, "f64", scope)
	} else if leftLit && !rightLit {
		rhs = c.lowerExpr(be.Right, expectedType, scope)
		lExp := expectedType
		if hint := extractUniqueNumericScalarHint(rhs.Type); hint != "" {
			lExp = hint
		}
		lhs = c.lowerExpr(be.Left, lExp, scope)
	} else if rightLit && !leftLit {
		lhs = c.lowerExpr(be.Left, expectedType, scope)
		rExp := expectedType
		if hint := extractUniqueNumericScalarHint(lhs.Type); hint != "" {
			rExp = hint
		}
		rhs = c.lowerExpr(be.Right, rExp, scope)
	} else {
		lExp := expectedType
		rExp := expectedType
		if op == "<" || op == "<=" || op == ">" || op == ">=" || op == "===" || op == "!==" || op == "&&" || op == "||" {
			lExp = ""
			rExp = ""
		}
		lhs = c.lowerExpr(be.Left, lExp, scope)
		rhs = c.lowerExpr(be.Right, rExp, scope)
	}

	scalarMismatch := false
	if isShift {
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				scalarMismatch = true
			}
		}
		if rhs.Type != "i32" {
			scalarMismatch = true
		}
	}
	if isBitwise {
		if lhs.Type != "" && lhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[lhs.Type]; !isInt {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, lhs.Type), sf, be.Left)
			}
		}
		if rhs.Type != "" && rhs.Type != "unknown" {
			if _, isInt := prelude.IntScalars[rhs.Type]; !isInt {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, rhs.Type), sf, be.Right)
			}
		}
	}

	// Enforce R01 Section 4.1/4.2 no implicit mixed fixed-width numeric operations (including symmetric scalar vs scalar-union comparisons!)
	if !isShift && op != "&&" && op != "||" && op != "+" {
		if op == "===" || op == "!==" {
			lParts := types.SplitUnionTopLevel(lhs.Type)
			rParts := types.SplitUnionTopLevel(rhs.Type)
			var lScalars, rScalars []string
			for _, p := range lParts {
				if prelude.ScalarTypes[p] {
					lScalars = append(lScalars, p)
				}
			}
			for _, p := range rParts {
				if prelude.ScalarTypes[p] {
					rScalars = append(rScalars, p)
				}
			}
			if len(lScalars) > 0 && len(rScalars) > 0 {
				hasCommon := false
				for _, ls := range lScalars {
					if slices.Contains(rScalars, ls) {
						hasCommon = true
						break
					}
				}
				if !hasCommon {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot compare distinct fixed-width scalar types '%s' and '%s' with '%s'; use an explicit conversion", lhs.Type, rhs.Type, op), sf, node)
				}
			} else {
				lBase := types.RemoveNullishUnion(lhs.Type)
				rBase := types.RemoveNullishUnion(rhs.Type)
				if lBase != "" && rBase != "" && lBase != "never" && rBase != "never" && lBase != "undefined" && lBase != "null" && rBase != "undefined" && rBase != "null" && lBase != rBase {
					errLR, _ := c.runSpeculative(func() {
						c.checkScalarCompat(lBase, rBase, sf, node)
					})
					if errLR {
						errRL, _ := c.runSpeculative(func() {
							c.checkScalarCompat(rBase, lBase, sf, node)
						})
						if errRL {
							armOverlap := false
							for _, lp := range types.SplitUnionTopLevel(lBase) {
								for _, rp := range types.SplitUnionTopLevel(rBase) {
									if lp == rp {
										armOverlap = true
										break
									}
									e1, _ := c.runSpeculative(func() { c.checkScalarCompat(lp, rp, sf, node) })
									if !e1 {
										armOverlap = true
										break
									}
									e2, _ := c.runSpeculative(func() { c.checkScalarCompat(rp, lp, sf, node) })
									if !e2 {
										armOverlap = true
										break
									}
								}
								if armOverlap {
									break
								}
							}
							if !armOverlap {
								c.checkScalarCompat(lBase, rBase, sf, node)
							}
						}
					}
				}
			}
		} else if prelude.ScalarTypes[lhs.Type] && prelude.ScalarTypes[rhs.Type] {
			if (op == "<" || op == "<=" || op == ">" || op == ">=" || op == "-" || op == "*" || op == "/" || op == "%" || op == "**") && (lhs.Type == "bool" || rhs.Type == "bool") {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '%s' is not allowed on 'bool' operands ('%s' and '%s')", op, lhs.Type, rhs.Type), sf, node)
			} else if lhs.Type != rhs.Type && lhs.Type != "bool" && rhs.Type != "bool" {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '%s'; use an explicit conversion", lhs.Type, rhs.Type, op), sf, node)
			}
		} else if (prelude.ScalarTypes[lhs.Type] || len(types.SplitUnionTopLevel(lhs.Type)) > 1) && (prelude.ScalarTypes[rhs.Type] || len(types.SplitUnionTopLevel(rhs.Type)) > 1) {
			prevDiags := c.diagCount()
			if (op == "<" || op == "<=" || op == ">" || op == ">=" || op == "-" || op == "*" || op == "/" || op == "%" || op == "**") &&
				(slices.Contains(types.SplitUnionTopLevel(lhs.Type), "bool") || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "bool")) {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '%s' is not allowed on 'bool' operands ('%s' and '%s')", op, lhs.Type, rhs.Type), sf, node)
			}
			c.checkBinaryScalarOperands(op, lhs.Type, rhs.Type, sf, node)
			if c.diagCount() == prevDiags {
				c.checkScalarCompat(lhs.Type, rhs.Type, sf, node)
				c.checkScalarCompat(rhs.Type, lhs.Type, sf, node)
			}
			if c.diagCount() > prevDiags {
				scalarMismatch = true
			}
		}
	}

	// String concatenation (`+`)
	if op == "+" && (lhs.Type == "string" || rhs.Type == "string") {
		fb.effects["alloc"] = true
		fb.effects["managed_ref"] = true
		if lhs.Type != "string" {
			if lhs.Type == "void" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					"cannot concatenate 'void' with 'string'", sf, be.Left)
			} else if types.SpanTypeHasAny(lhs.Type) {
				c.addError("r01-span-escape", "r01-spans", "types",
					fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", lhs.Type), sf, be.Left)
			}
			lhs = &schema.Expr{Kind: "str_op", Op: "to_string", Type: "string", Left: lhs, Span: lhs.Span}
		}
		if rhs.Type != "string" {
			if rhs.Type == "void" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					"cannot concatenate 'void' with 'string'", sf, be.Right)
			} else if types.SpanTypeHasAny(rhs.Type) {
				c.addError("r01-span-escape", "r01-spans", "types",
					fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", rhs.Type), sf, be.Right)
			}
			rhs = &schema.Expr{Kind: "str_op", Op: "to_string", Type: "string", Left: rhs, Span: rhs.Span}
		}
		return &schema.Expr{Kind: "str_op", Op: "concat", Type: "string", Left: lhs, Right: rhs, Span: sp}
	}
	if op == "+" {
		if prelude.ScalarTypes[lhs.Type] && prelude.ScalarTypes[rhs.Type] {
			if lhs.Type == "bool" || rhs.Type == "bool" {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '+' is not allowed on 'bool' operands ('%s' and '%s')", lhs.Type, rhs.Type), sf, node)
			} else if lhs.Type != rhs.Type {
				scalarMismatch = true
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '+'; use an explicit conversion", lhs.Type, rhs.Type), sf, node)
			}
		} else if (prelude.ScalarTypes[lhs.Type] || len(types.SplitUnionTopLevel(lhs.Type)) > 1) && (prelude.ScalarTypes[rhs.Type] || len(types.SplitUnionTopLevel(rhs.Type)) > 1) {
			prevDiags := c.diagCount()
			if slices.Contains(types.SplitUnionTopLevel(lhs.Type), "bool") || slices.Contains(types.SplitUnionTopLevel(rhs.Type), "bool") {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("operator '+' is not allowed on 'bool' operands ('%s' and '%s')", lhs.Type, rhs.Type), sf, node)
			}
			c.checkBinaryScalarOperands("+", lhs.Type, rhs.Type, sf, node)
			if c.diagCount() == prevDiags {
				c.checkScalarCompat(lhs.Type, rhs.Type, sf, node)
				c.checkScalarCompat(rhs.Type, lhs.Type, sf, node)
			}
			if c.diagCount() > prevDiags {
				scalarMismatch = true
			}
		}
	}

	// Exponentiation (`**`) -> native IEEE Math.pow (`f64` operands -> `f64`)
	if op == "**" {
		c.checkScalarCompat("f64", lhs.Type, sf, be.Left)
		c.checkScalarCompat("f64", rhs.Type, sf, be.Right)
		return &schema.Expr{Kind: "math_op", Op: "pow", Type: "f64", Args: []*schema.Expr{lhs, rhs}, Span: sp}
	}

	resType := lhs.Type
	switch op {
	case "<", "<=", ">", ">=", "===", "!==":
		resType = "bool"
	case "&&", "||":
		if lhs.Type == "unknown" || rhs.Type == "unknown" ||
			slices.Contains(types.SplitUnionTopLevel(lhs.Type), "unknown") ||
			slices.Contains(types.SplitUnionTopLevel(rhs.Type), "unknown") {
			resType = "unknown"
		} else if lhs.Type == "bool" && rhs.Type == "bool" {
			resType = "bool"
		} else if lhs.Type != "" && rhs.Type != "" {
			resType = mergeHirUnionTypes(lhs.Type, rhs.Type)
		} else {
			resType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
		}
	default:
		if scalarMismatch || lhs.Type == "unknown" || rhs.Type == "unknown" {
			resType = "unknown"
		}
	}
	return &schema.Expr{Kind: "binary", Type: resType, Op: op, Left: lhs, Right: rhs, Span: sp}
}

func (c *hirCompiler) checkBinaryScalarOperands(op, lhsType, rhsType string, sf *ast.SourceFile, node *ast.Node) {
	lScalars := types.ExtractScalarMembers(lhsType)
	rScalars := types.ExtractScalarMembers(rhsType)
	if len(lScalars) == 0 || len(rScalars) == 0 {
		return
	}
	for _, ls := range lScalars {
		for _, rs := range rScalars {
			if ls != rs && ls != "bool" && rs != "bool" {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("cannot mix distinct fixed-width numeric types '%s' and '%s' with '%s'; narrow first or use an explicit conversion", lhsType, rhsType, op), sf, node)
				return
			}
		}
	}
}

func (c *hirCompiler) validateAssignOpScalars(op, lhsType, rhsType string, isShiftAssign, isBitAssign bool, sf *ast.SourceFile, lhsNode, rhsNode *ast.Node) {
	if isShiftAssign {
		if lhsType != "" && lhsType != "unknown" {
			if _, isInt := prelude.IntScalars[lhsType]; !isInt {
				c.addError("r01-d-scalar-type", "r01-shifts", "types",
					fmt.Sprintf("shift operand must be an integer scalar, got '%s'", lhsType), sf, lhsNode)
			}
		}
		if rhsType != "i32" {
			c.addError("r01-d-shift-count-type", "r01-shifts", "types",
				fmt.Sprintf("shift count must have type i32, got '%s'", rhsType), sf, rhsNode)
		}
	} else if isBitAssign {
		if lhsType != "" && lhsType != "unknown" {
			if _, isInt := prelude.IntScalars[lhsType]; !isInt {
				c.addError("r01-d-scalar-type", "r01-conversions", "types",
					fmt.Sprintf("bitwise '%s' operand must be an integer scalar, got '%s'", op, lhsType), sf, lhsNode)
			}
		}
		c.checkBinaryScalarOperands(strings.TrimSuffix(op, "="), lhsType, rhsType, sf, rhsNode)
		c.checkScalarCompat(lhsType, rhsType, sf, rhsNode)
	} else if op == "**=" {
		c.checkScalarCompat("f64", lhsType, sf, lhsNode)
		c.checkScalarCompat("f64", rhsType, sf, rhsNode)
	} else if op == "+=" && lhsType == "string" {
		// String concatenation `s += <scalar|string|...>` coerces RHS via string concat, matching `s = s + rhs`.
		if rhsType == "void" {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				"cannot concatenate 'void' onto 'string'", sf, rhsNode)
		} else if types.SpanTypeHasAny(rhsType) {
			c.addError("r01-span-escape", "r01-spans", "types",
				fmt.Sprintf("cannot coerce non-escaping view type '%s' to string", rhsType), sf, rhsNode)
		}
	} else {
		if op != "=" {
			c.checkBinaryScalarOperands(strings.TrimSuffix(op, "="), lhsType, rhsType, sf, rhsNode)
		}
		c.checkScalarCompat(lhsType, rhsType, sf, rhsNode)
	}
}

func spreadElemTypes(spreadType string) []string {
	base := types.RemoveNullishUnion(spreadType)
	var out []string
	for _, part := range types.SplitUnionTopLevel(base) {
		if elems := types.ExtractIndexableElems(part); len(elems) > 0 {
			out = append(out, elems...)
		} else if el, ok := types.ParseGenericArg(part, "Set"); ok {
			out = append(out, el)
		} else if el, ok := types.ParseGenericArg(part, "ReadonlySet"); ok {
			out = append(out, el)
		} else if k, v, ok := types.ParseTwoGenericArgs(part, "Map"); ok {
			out = append(out, "["+k+","+v+"]")
		} else if k, v, ok := types.ParseTwoGenericArgs(part, "ReadonlyMap"); ok {
			out = append(out, "["+k+","+v+"]")
		}
	}
	return out
}

func resolveIndexedSlotType(srcType string, idx int) string {
	base := types.RemoveNullishUnion(srcType)
	parts := types.SplitUnionTopLevel(base)
	var slotTypes []string
	for _, p := range parts {
		if tup := types.ParseTupleTypes(p); len(tup) > 0 {
			if idx < len(tup) {
				slotTypes = append(slotTypes, tup[idx])
			} else {
				return "unknown"
			}
		} else if el, ok := types.ExtractIndexableElem(p); ok {
			slotTypes = append(slotTypes, el)
		} else {
			return "unknown"
		}
	}
	if len(slotTypes) == 0 {
		return "unknown"
	}
	return types.CanonicalUnion(slotTypes)
}

func (c *hirCompiler) lowerArrayLiteral(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	al := node.AsArrayLiteralExpression()
	sf := scope.fn.file
	nonNullExp := types.RemoveNullishUnion(expectedType)
	tupleElems, _, isTupleExp := types.ParseTupleOrEmpty(nonNullExp)
	tupleTarget := nonNullExp
	elemExp, hasElem := types.ExtractIndexableElem(nonNullExp)
	// Handle non-nullish union contextual expectations (e.g. `i8[] | string`, `ReadSpan<i8> | string`, `[i8, f32] | string`, `[] | string`)
	// when all matching array/indexable/tuple arms agree on the element type!
	if !isTupleExp && !hasElem && nonNullExp != "" {
		if expParts := types.SplitUnionTopLevel(nonNullExp); len(expParts) > 1 {
			var arrElems []string
			var matchedTuples []string
			litHasSpread := false
			for _, el := range al.Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					litHasSpread = true
					break
				}
			}
			for _, p := range expParts {
				if ae, ok := types.ExtractIndexableElem(p); ok {
					arrElems = append(arrElems, ae)
				} else if te, _, isTup := types.ParseTupleOrEmpty(p); isTup && (litHasSpread || len(te) == len(al.Elements.Nodes)) {
					matchedTuples = append(matchedTuples, p)
				}
			}
			elemCompatibleWithTarget := func(el *ast.Node, targetT string) bool {
				if el == nil || el.Kind == ast.KindSpreadElement || targetT == "" || targetT == "unknown" {
					return true
				}
				if cur, negated, okNum := schema.UnwrapNumericLiteralNode(el); okNum {
					rawTok := schema.TrimmedNodeText(sf, cur)
					if rawTok == "" {
						rawTok = cur.Text()
					}
					isFloatTok := strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
					for _, arm := range types.SplitUnionTopLevel(targetT) {
						if arm == "unknown" || arm == "any" {
							return true
						}
						if !prelude.ScalarTypes[arm] || arm == "bool" {
							continue
						}
						if isFloatTok {
							if arm == "f16" || arm == "f32" || arm == "f64" {
								if _, _, okF := compat.ParseFloatLiteralToTarget(rawTok, negated, arm); okF {
									return true
								}
							}
						} else {
							if _, isInt := prelude.IntScalars[arm]; isInt {
								if val, okI := compat.ParseExactIntLiteral(rawTok, negated); okI && compat.CheckIntLiteralInRange(val, arm) {
									return true
								}
							} else if arm == "f16" || arm == "f32" || arm == "f64" {
								if _, _, okF := compat.ParseFloatLiteralToTarget(rawTok, negated, arm); okF {
									return true
								}
							}
						}
					}
					return false
				}
				et := c.inferExprHirType(el, scope)
				if et == "" || et == "unknown" {
					return true
				}
				if targetT != et && !slices.Contains(types.SplitUnionTopLevel(targetT), et) {
					if prelude.ScalarTypes[targetT] || prelude.ScalarTypes[et] || targetT == "string" || et == "string" {
						return false
					}
				}
				return true
			}
			litIsFloat := func(el *ast.Node) bool {
				cur, _, okNum := schema.UnwrapNumericLiteralNode(el)
				if !okNum {
					return false
				}
				rawTok := schema.TrimmedNodeText(sf, cur)
				if rawTok == "" {
					rawTok = cur.Text()
				}
				return strings.ContainsAny(rawTok, ".eE") && !strings.HasPrefix(rawTok, "0x") && !strings.HasPrefix(rawTok, "0X")
			}
			pickBestArrElem := func(cands []string) string {
				if len(cands) == 0 {
					return ""
				}
				hasFloat := false
				for _, el := range al.Elements.Nodes {
					if litIsFloat(el) {
						hasFloat = true
						break
					}
				}
				pref := "i32"
				if hasFloat {
					pref = "f64"
				}
				if slices.Contains(cands, pref) {
					return pref
				}
				return cands[0]
			}
			pickBestTuple := func(cands []string) string {
				if len(cands) == 0 {
					return ""
				}
				if len(cands) == 1 {
					return cands[0]
				}
				for _, cand := range cands {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					allDefault := true
					for i, el := range al.Elements.Nodes {
						if _, _, okNum := schema.UnwrapNumericLiteralNode(el); okNum {
							want := "i32"
							if litIsFloat(el) {
								want = "f64"
							}
							if ct[i] != want && !slices.Contains(types.SplitUnionTopLevel(ct[i]), want) {
								allDefault = false
								break
							}
						}
					}
					if allDefault {
						return cand
					}
				}
				return cands[0]
			}
			if len(al.Elements.Nodes) == 0 && len(matchedTuples) > 0 {
				tupleTarget = matchedTuples[0]
				for _, mt := range matchedTuples {
					if mt == "[]" {
						tupleTarget = mt
						break
					}
				}
				tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
			} else if len(arrElems) > 0 && len(matchedTuples) == 0 {
				var compatArr []string
				for _, ae := range arrElems {
					compat := true
					for _, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ae) {
							compat = false
							break
						}
					}
					if compat {
						compatArr = append(compatArr, ae)
					}
				}
				if len(compatArr) > 0 {
					elemExp = pickBestArrElem(compatArr)
					hasElem = true
				} else {
					agreed := arrElems[0]
					allSame := true
					for _, ae := range arrElems[1:] {
						if ae != agreed {
							allSame = false
							break
						}
					}
					if allSame {
						elemExp = agreed
						hasElem = true
					}
				}
			} else if len(arrElems) == 0 && len(matchedTuples) == 1 {
				tupleTarget = matchedTuples[0]
				tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
			} else if len(arrElems) == 0 && len(matchedTuples) > 1 {
				// Narrow candidate tuple union arms (`[bool, string] | [i32, f32]`, `[i8, string] | [f32, string]`) using inferred element types and literal ranges!
				var narrowed []string
				for _, cand := range matchedTuples {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					compat := true
					for i, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ct[i]) {
							compat = false
							break
						}
					}
					if compat {
						narrowed = append(narrowed, cand)
					}
				}
				if len(narrowed) > 0 {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				} else if !litHasSpread {
					// Emit an exact tuple literal (never fall through to homogeneous array literal!).
					args := make([]*schema.Expr, len(al.Elements.Nodes))
					elemTypes := make([]string, len(al.Elements.Nodes))
					for i, el := range al.Elements.Nodes {
						le := c.lowerExpr(el, "", scope)
						args[i] = le
						elemTypes[i] = le.Type
					}
					return &schema.Expr{Kind: "tuple_lit", Type: "[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
				}
			} else if len(arrElems) > 0 && len(matchedTuples) > 0 {
				var narrowed []string
				for _, cand := range matchedTuples {
					ct, _, _ := types.ParseTupleOrEmpty(cand)
					if len(ct) != len(al.Elements.Nodes) {
						continue
					}
					compat := true
					for i, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ct[i]) {
							compat = false
							break
						}
					}
					if compat {
						narrowed = append(narrowed, cand)
					}
				}
				var compatArrElems []string
				for _, ae := range arrElems {
					compat := true
					for _, el := range al.Elements.Nodes {
						if !elemCompatibleWithTarget(el, ae) {
							compat = false
							break
						}
					}
					if compat {
						compatArrElems = append(compatArrElems, ae)
					}
				}
				if len(narrowed) > 0 && (len(compatArrElems) == 0 || checker.IsTupleType(c.check.GetTypeAtLocation(node))) {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				} else if len(compatArrElems) > 0 {
					elemExp = pickBestArrElem(compatArrElems)
					hasElem = true
				} else if len(narrowed) > 0 {
					tupleTarget = pickBestTuple(narrowed)
					tupleElems, _, isTupleExp = types.ParseTupleOrEmpty(tupleTarget)
				}
			}
		}
	}
	if isTupleExp {
		args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
		slotIdx := 0
		for _, el := range al.Elements.Nodes {
			et := ""
			if slotIdx < len(tupleElems) && el.Kind != ast.KindSpreadElement {
				et = tupleElems[slotIdx]
			}
			le := c.lowerExpr(el, et, scope)
			if le.Kind == "spread" {
				if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(le.Type)); len(sTuple) > 0 {
					for _, se := range sTuple {
						if slotIdx < len(tupleElems) {
							c.checkScalarCompat(tupleElems[slotIdx], se, sf, el)
						}
						slotIdx++
					}
				} else if sElems := spreadElemTypes(le.Type); len(sElems) > 0 {
					for j := slotIdx; j < len(tupleElems); j++ {
						for _, se := range sElems {
							c.checkScalarCompat(tupleElems[j], se, sf, el)
						}
					}
				}
			} else {
				if et != "" {
					c.checkScalarCompat(et, le.Type, sf, el)
				}
				slotIdx++
			}
			args = append(args, le)
		}
		return &schema.Expr{Kind: "tuple_lit", Type: tupleTarget, Args: args, Span: sp}
	}
	if !hasElem && len(al.Elements.Nodes) == 0 {
		// Empty array literal with no indexable contextual annotation (`const a = []`, `const a: unknown = []`, `g([])`):
		// inspect checker type and never fabricate `Array<f64>`.
		t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), scope.fn.checkerSubst, 0)
		if _, _, isTup := types.ParseTupleOrEmpty(t); isTup {
			return &schema.Expr{Kind: "tuple_lit", Type: t, Span: sp}
		}
		if ae, ok := types.ExtractIndexableElem(t); ok {
			elemExp = ae
			hasElem = true
		} else {
			elemExp = "never"
			hasElem = true
		}
	}
	if !hasElem && len(al.Elements.Nodes) > 0 {
		// Check if checker says this is a tuple (e.g. `as const` or inferred tuple context) when unannotated
		if expectedType == "" && checker.IsTupleType(c.check.GetTypeAtLocation(node)) {
			args := make([]*schema.Expr, len(al.Elements.Nodes))
			elemTypes := make([]string, len(al.Elements.Nodes))
			for i, el := range al.Elements.Nodes {
				le := c.lowerExpr(el, "", scope)
				args[i] = le
				elemTypes[i] = le.Type
			}
			return &schema.Expr{Kind: "tuple_lit", Type: "[" + strings.Join(elemTypes, ",") + "]", Args: args, Span: sp}
		}
		// Uncontextualized or non-indexable target (e.g. `const xs = [x]`, `[1, ...xs]`, `Object = [1 as i8, 2.5 as f32]`):
		// preserve exact fixed-width scalars and ALWAYS enforce scalar-mixing checks!
		litHint := ""
		for _, el := range al.Elements.Nodes {
			if schema.IsNumericLiteralNode(el) {
				continue
			}
			if el.Kind == ast.KindSpreadElement {
				if se := spreadElemTypes(c.inferExprHirType(el.AsSpreadElement().Expression, scope)); len(se) > 0 {
					if se[0] != "" && se[0] != "unknown" {
						litHint = se[0]
						break
					}
				}
				continue
			}
			if ht := c.inferExprHirType(el, scope); ht != "" && ht != "unknown" {
				litHint = ht
				break
			}
		}
		args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
		inferredElem := ""
		for _, el := range al.Elements.Nodes {
			hint := ""
			if schema.IsNumericLiteralNode(el) && prelude.ScalarTypes[litHint] && litHint != "bool" {
				hint = litHint
			}
			le := c.lowerExpr(el, hint, scope)
			elTypes := []string{le.Type}
			if le.Kind == "spread" {
				if tupElems, _, isTup := types.ParseTupleOrEmpty(types.RemoveNullishUnion(le.Type)); isTup && len(tupElems) == 0 {
					elTypes = nil
				} else if se := spreadElemTypes(le.Type); len(se) > 0 {
					elTypes = se
				}
			}
			for _, elType := range elTypes {
				if elType == "unknown" || slices.Contains(types.SplitUnionTopLevel(elType), "unknown") {
					inferredElem = "unknown"
					continue
				}
				if elType != "" && inferredElem != "unknown" {
					if inferredElem == "" {
						inferredElem = elType
					} else if inferredElem != elType {
						if prelude.ScalarTypes[inferredElem] && prelude.ScalarTypes[elType] && inferredElem != "bool" && elType != "bool" {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("array literal cannot mix distinct fixed-width scalar types '%s' and '%s'", inferredElem, elType), sf, el)
						} else {
							inferredElem = mergeHirUnionTypes(inferredElem, elType)
						}
					}
				}
			}
			args = append(args, le)
		}
		if inferredElem == "" {
			inferredElem = "never"
		}
		scope.fn.effects["alloc"] = true
		return &schema.Expr{Kind: "array_lit", Type: "Array<" + inferredElem + ">", Args: args, Span: sp}
	}
	args := make([]*schema.Expr, 0, len(al.Elements.Nodes))
	inferredElem := elemExp
	for _, el := range al.Elements.Nodes {
		elHint := elemExp
		if el.Kind == ast.KindSpreadElement {
			elHint = ""
		}
		le := c.lowerExpr(el, elHint, scope)
		if hasElem && elemExp != "" {
			if le.Kind == "spread" {
				for _, se := range spreadElemTypes(le.Type) {
					c.checkScalarCompat(elemExp, se, sf, el)
				}
			} else {
				c.checkScalarCompat(elemExp, le.Type, sf, el)
			}
		}
		args = append(args, le)
	}
	if inferredElem == "" {
		inferredElem = "never"
	}
	scope.fn.effects["alloc"] = true
	return &schema.Expr{Kind: "array_lit", Type: "Array<" + inferredElem + ">", Args: args, Span: sp}
}

func (c *hirCompiler) collectSpreadProps(spreadType string) []schema.Field {
	base := types.RemoveNullishUnion(spreadType)
	if td := c.typeByID[base]; td != nil {
		return c.collectReadableTypeProps(td)
	}
	parts := types.SplitUnionTopLevel(base)
	if len(parts) <= 1 {
		return nil
	}
	propOrder := []string{}
	propTypes := map[string][]string{}
	propCount := map[string]int{}
	validArms := 0
	for _, p := range parts {
		td := c.typeByID[p]
		if td == nil {
			continue
		}
		validArms++
		for _, f := range c.collectReadableTypeProps(td) {
			if _, ok := propTypes[f.Name]; !ok {
				propOrder = append(propOrder, f.Name)
			}
			propTypes[f.Name] = append(propTypes[f.Name], f.Type)
			propCount[f.Name]++
		}
	}
	if validArms == 0 {
		return nil
	}
	out := make([]schema.Field, 0, len(propOrder))
	for _, k := range propOrder {
		ft := types.CanonicalUnion(propTypes[k])
		opt := propCount[k] < validArms
		if opt {
			ft = types.AddUndefinedUnion(ft)
		}
		out = append(out, schema.Field{Name: k, Type: ft, Optional: opt})
	}
	return out
}

func (c *hirCompiler) lowerObjectLiteral(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	ol := node.AsObjectLiteralExpression()
	sf := scope.fn.file
	scope.fn.effects["alloc"] = true
	props := make([]schema.ObjProp, 0, len(ol.Properties.Nodes))
	nonNullExp := types.RemoveNullishUnion(expectedType)
	isMultiUnionExp := expectedType != "" && len(types.SplitUnionTopLevel(nonNullExp)) > 1
	propCtxExp := expectedType
	var multiUnionFieldHint map[string]string
	if isMultiUnionExp {
		// Do not contextualize object literal properties with an arbitrary union arm;
		// infer agreed field types ONLY when all structurally matching arms share the exact same field type!
		propCtxExp = ""
		litHasSpread := false
		litKeys := map[string]bool{}
		for _, p := range ol.Properties.Nodes {
			switch p.Kind {
			case ast.KindPropertyAssignment:
				if k, ok := schema.SafePropNameText(p.AsPropertyAssignment().Name()); ok {
					litKeys[k] = true
				}
			case ast.KindShorthandPropertyAssignment:
				if k, ok := schema.SafePropNameText(p.AsShorthandPropertyAssignment().Name()); ok {
					litKeys[k] = true
				}
			case ast.KindSpreadAssignment:
				litHasSpread = true
			}
		}
		if !litHasSpread && len(litKeys) > 0 {
			var candArms []*schema.TypeDecl
			for _, part := range types.SplitUnionTopLevel(nonNullExp) {
				td := c.typeByID[part]
				if td == nil {
					continue
				}
				c.ensureTypePopulated(td)
				armMatch := true
				for k := range litKeys {
					if schema.FindFieldIndex(td, k) < 0 && c.findMethod(td, k, "setter") == nil {
						armMatch = false
						break
					}
				}
				if armMatch {
					for _, f := range td.Fields {
						if !f.Optional && !litKeys[f.Name] {
							armMatch = false
							break
						}
					}
				}
				if armMatch {
					candArms = append(candArms, td)
				}
			}
			if len(candArms) > 0 {
				multiUnionFieldHint = map[string]string{}
				for k := range litKeys {
					agreed := ""
					ok := true
					for _, td := range candArms {
						ft, _ := c.resolveMemberField(td.ID, k)
						if ft == "" || ft == "unknown" {
							ok = false
							break
						}
						if agreed == "" {
							agreed = ft
						} else if agreed != ft {
							ok = false
							break
						}
					}
					if ok && agreed != "" {
						multiUnionFieldHint[k] = agreed
					}
				}
			}
		}
	}
	fieldOrder := []string{}
	fieldMap := map[string]string{}
	setField := func(k, t string) {
		if _, exists := fieldMap[k]; !exists {
			fieldOrder = append(fieldOrder, k)
		}
		fieldMap[k] = t
	}
	hasSpread := false
	explicitKeys := map[string]bool{}
	var spreadRecordVals []string
	collectRecordSpreadVals := func(t string) bool {
		found := false
		for _, part := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
			if _, rv, isRec := types.ParseTwoGenericArgs(part, "Record"); isRec && rv != "" {
				spreadRecordVals = append(spreadRecordVals, rv)
				found = true
			} else if ov := c.structLitOpenVal[part]; ov != "" {
				spreadRecordVals = append(spreadRecordVals, ov)
				found = true
			}
		}
		return found
	}
	resolvePropCtxType := func(ownerT, k string) string {
		if ft, _ := c.resolveMemberField(ownerT, k); ft != "" && ft != "unknown" {
			return ft
		}
		if td := c.typeByID[types.RemoveNullishUnion(ownerT)]; td != nil {
			c.ensureTypePopulated(td)
			if ms := c.findMethod(td, k, "method"); ms != nil {
				ps, rt := c.resolveMethodSlotSig(*ms)
				sig := types.FormatFnSigType(ps, rt)
				if ms.Optional {
					return types.AddUndefinedUnion(sig)
				}
				return sig
			}
			if ss := c.findMethod(td, k, "setter"); ss != nil {
				ps, _ := c.resolveMethodSlotSig(*ss)
				if len(ps) > 0 && ps[0] != "" {
					return ps[0]
				}
			}
		}
		return ""
	}
	// Preserve strict source evaluation order!
	for _, p := range ol.Properties.Nodes {
		switch p.Kind {
		case ast.KindPropertyAssignment:
			pa := p.AsPropertyAssignment()
			k, ok := schema.SafePropNameText(pa.Name())
			if !ok {
				if k != "__proto__" {
					c.addError("r01-forbid-computed-prop", "r01-input-boundary", "semantic",
						"computed property names are forbidden in tsfg", sf, pa.Name())
				}
				continue
			}
			fType := resolvePropCtxType(propCtxExp, k)
			if fType == "" && multiUnionFieldHint != nil {
				fType = multiUnionFieldHint[k]
			}
			val := c.lowerExpr(pa.Initializer, fType, scope)
			recordedT := val.Type
			if fType != "" {
				hadErr, captured := c.runSpeculative(func() {
					c.checkScalarCompat(fType, val.Type, sf, pa.Initializer)
				})
				for _, d := range captured {
					c.appendDiag(d)
				}
				// For fresh unaliased object literals targeting a union field (e.g. optional `b?: f32` -> `f32|undefined`
				// or nullable `next: Node | null`), preserve the contextual slot union type once validated so
				// downstream `checkMutableSlotInvariant` does not spuriously reject the fresh literal.
				if !hadErr && val.Type != "unknown" && len(types.SplitUnionTopLevel(fType)) > 1 {
					recordedT = fType
				}
			}
			setField(k, recordedT)
			explicitKeys[k] = true
			props = append(props, schema.ObjProp{Key: k, Value: val})
		case ast.KindShorthandPropertyAssignment:
			spa := p.AsShorthandPropertyAssignment()
			k, ok := schema.SafePropNameText(spa.Name())
			if !ok {
				continue
			}
			// Use GetShorthandAssignmentValueSymbol so `{ x }` resolves to the lexical variable `x`
			// instead of the object property symbol (fixing outer-variable closure capture!).
			valSym := c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(p))
			val := c.lowerIdentifierWithSym(valSym, k, spa.Name(), scope, schema.NodeSpan(sf, p))
			recordedT := val.Type
			fType := resolvePropCtxType(propCtxExp, k)
			if fType == "" && multiUnionFieldHint != nil {
				fType = multiUnionFieldHint[k]
			}
			if fType != "" {
				hadErr, captured := c.runSpeculative(func() {
					c.checkScalarCompat(fType, val.Type, sf, p)
				})
				for _, d := range captured {
					c.appendDiag(d)
				}
				if !hadErr && val.Type != "unknown" && len(types.SplitUnionTopLevel(fType)) > 1 {
					recordedT = fType
				}
			}
			setField(k, recordedT)
			explicitKeys[k] = true
			props = append(props, schema.ObjProp{Key: k, Value: val})
		case ast.KindSpreadAssignment:
			hasSpread = true
			sa := p.AsSpreadAssignment()
			val := c.lowerExpr(sa.Expression, "", scope)
			// Reject spreading non-object/builtin/container/primitive values (`{ ...arr }`, `{ ...map }`, `{ ...123 }`, `{ ...str }`).
			spreadNonNull := types.RemoveNullishUnion(val.Type)
			if spreadNonNull != "" && spreadNonNull != "never" {
				for _, arm := range types.SplitUnionTopLevel(spreadNonNull) {
					if arm == "" || arm == "never" || arm == "null" || arm == "undefined" {
						continue
					}
					if types.SpanTypeHasAny(arm) {
						c.addError("r01-span-escape", "r01-spans", "types",
							fmt.Sprintf("cannot spread non-escaping borrow view '%s' into an object literal", arm), sf, p)
						continue
					}
					if c.typeByID[arm] != nil {
						continue
					}
					if _, _, isRec := types.ParseTwoGenericArgs(arm, "Record"); isRec {
						continue
					}
					c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
						fmt.Sprintf("object spread '...expr' requires a class, interface, struct, or Record type, got '%s'", arm), sf, p)
				}
			}
			if collectRecordSpreadVals(val.Type) {
				// A later open Record<K, V> spread can overwrite any previously specified explicit key!
				for k := range explicitKeys {
					delete(explicitKeys, k)
				}
			}
			for _, sfField := range c.collectSpreadProps(val.Type) {
				setField(sfField.Name, sfField.Type)
			}
			props = append(props, schema.ObjProp{Spread: true, Value: val})
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			c.addError("r01-unsupported-obj-method", "r01-expressions", "lowering",
				"object literal methods and accessors are not supported in tsfg; declare a class instead", sf, p)
		default:
			c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
				fmt.Sprintf("unsupported object literal element '%s' in tsfg", p.Kind.String()), sf, p)
		}
	}
	// Resolve nominal or synthesized struct_lit type preserving exact fixed-width field scalars
	// (including open Record<K, V> spreads & non-nullish union targets so caller checkScalarCompat validates the actual literal!).
	objType := expectedType
	_, _, isRecordExp := types.ParseTwoGenericArgs(types.RemoveNullishUnion(objType), "Record")
	expHasMethodSlots := false
	if expTD := c.typeByID[objType]; expTD != nil && len(expTD.Methods) > 0 {
		expHasMethodSlots = true
	}
	_, isPromiseExp := types.ExtractPromiseElem(types.RemoveNullishUnion(objType))
	isBuiltinExp := types.IsKnownBuiltinContainer(types.RemoveNullishUnion(objType)) || isPromiseExp
	// Align fresh object literals targeting an interface or struct_lit layout (e.g. `interface O { a: i32; b?: i32; }`)
	// with the target's exact field order and slot count so omitted optional fields initialize to `undefined`.
	adoptTargetID := ""
	if !hasSpread && !isMultiUnionExp && !isRecordExp && !isBuiltinExp && !expHasMethodSlots && len(spreadRecordVals) == 0 && nonNullExp != "" {
		candID := nonNullExp
		if baseID := c.readonlyViewBase[candID]; baseID != "" {
			candID = baseID
		}
		if expTD := c.typeByID[candID]; expTD != nil && (expTD.Kind == "interface" || expTD.Kind == "struct_lit") && len(expTD.Fields) > 0 && len(expTD.Methods) == 0 {
			c.ensureTypePopulated(expTD)
			allReqPresent := true
			for _, ef := range expTD.Fields {
				if !ef.Optional && !explicitKeys[ef.Name] {
					allReqPresent = false
					break
				}
			}
			allLitInExp := allReqPresent
			if allLitInExp {
				for k := range explicitKeys {
					if schema.FindFieldIndex(expTD, k) < 0 {
						allLitInExp = false
						break
					}
				}
			}
			if allReqPresent && allLitInExp {
				adoptTargetID = candID
			}
		}
	}
	if len(spreadRecordVals) > 0 {
		rvUnion := types.CanonicalUnion(spreadRecordVals)
		spreadRecType := "Record<string," + rvUnion + ">"
		if len(fieldOrder) == 0 {
			objType = spreadRecType
		} else {
			// Widen any key that can be overwritten by a later open Record spread
			for _, k := range fieldOrder {
				if !explicitKeys[k] {
					fieldMap[k] = types.CanonicalUnion([]string{fieldMap[k], rvUnion})
				}
			}
			if expectedType != "" {
				expClean := types.RemoveNullishUnion(expectedType)
				if _, _, isRec := types.ParseTwoGenericArgs(expClean, "Record"); isRec || len(types.SplitUnionTopLevel(expectedType)) > 1 {
					c.checkScalarCompat(expectedType, spreadRecType, sf, node)
				} else if expTD := c.typeByID[expClean]; expTD != nil {
					c.ensureTypePopulated(expTD)
					for _, f := range expTD.Fields {
						if !explicitKeys[f.Name] {
							c.checkScalarCompat(f.Type, rvUnion, sf, node)
						}
					}
				}
			}
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
			}
			objType = c.internStructLitWithOpenVal(fields, nil, rvUnion)
		}
	} else if adoptTargetID != "" {
		objType = adoptTargetID
	} else if objType == "" || strings.HasPrefix(objType, "iface:") || types.IsNullishUnion(objType) || isMultiUnionExp || hasSpread || isRecordExp || isBuiltinExp || expHasMethodSlots {
		if _, recV, isRec := types.ParseTwoGenericArgs(types.RemoveNullishUnion(expectedType), "Record"); isRec && recV == "unknown" && !hasSpread {
			objType = "Record<string,unknown>"
		} else if len(fieldOrder) > 0 {
			fields := make([]schema.Field, len(fieldOrder))
			for i, k := range fieldOrder {
				fields[i] = schema.Field{Name: k, Type: fieldMap[k]}
			}
			objType = c.internStructLit(fields)
		} else if hasSpread {
			objType = c.emptyObjectTypeID()
		} else {
			ct := c.check.GetTypeAtLocation(node)
			objType = c.resolveCheckerType(ct, scope.fn.checkerSubst, 0)
		}
	}
	return &schema.Expr{Kind: "object_lit", Type: objType, Props: props, Span: sp}
}

func (c *hirCompiler) lowerDestructuringAssign(lhsNode, rhsNode *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	rhs := c.lowerExpr(rhsNode, "", scope)
	tmpSrc := fb.allocTemp("dsrc", rhs.Type, sp)
	srcLocal := &schema.Expr{Kind: "local", Type: rhs.Type, Name: tmpSrc, Span: sp}
	steps := []*schema.Expr{
		{Kind: "assign", Type: rhs.Type, Op: "=", Left: srcLocal, Right: rhs, Span: sp},
	}
	steps = append(steps, c.lowerDestructuringAssignFromExpr(lhsNode, srcLocal, rhs.Type, scope, sp)...)
	steps = append(steps, srcLocal)
	return &schema.Expr{Kind: "seq", Type: rhs.Type, Args: steps, Span: sp}
}

func (c *hirCompiler) lowerDestructuringAssignFromExpr(lhsNode *ast.Node, srcExpr *schema.Expr, srcType string, scope *hirScope, sp schema.Span) []*schema.Expr {
	fb := scope.fn
	sf := fb.file
	var steps []*schema.Expr
	var assignTarget func(target *ast.Node, val *schema.Expr, valType string)
	assignTarget = func(target *ast.Node, val *schema.Expr, valType string) {
		if target == nil || target.Kind == ast.KindOmittedExpression {
			return
		}
		for target.Kind == ast.KindParenthesizedExpression {
			target = target.AsParenthesizedExpression().Expression
		}
		if target.Kind == ast.KindSpreadElement || target.Kind == ast.KindSpreadAssignment {
			c.addError("r01-unsupported-rest", "r01-destructuring", "types",
				"rest elements (...rest) in destructuring assignment are not supported in tsfg", sf, target)
			return
		}
		if target.Kind == ast.KindBinaryExpression && target.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
			be := target.AsBinaryExpression()
			val = c.lowerDefaultOnUndefined(fb, val, valType, be.Right, scope, sf, schema.NodeSpan(sf, target))
			valType = val.Type
			target = be.Left
		}
		switch target.Kind {
		case ast.KindArrayLiteralExpression:
			al := target.AsArrayLiteralExpression()
			nestedTmp := fb.allocTemp("darr", valType, schema.NodeSpan(sf, target))
			nestedLocal := &schema.Expr{Kind: "local", Type: valType, Name: nestedTmp, Span: schema.NodeSpan(sf, target)}
			steps = append(steps, &schema.Expr{Kind: "assign", Type: valType, Op: "=", Left: nestedLocal, Right: val, Span: schema.NodeSpan(sf, target)})
			for i, el := range al.Elements.Nodes {
				if el.Kind == ast.KindOmittedExpression {
					continue
				}
				if el.Kind == ast.KindSpreadElement {
					se := el.AsSpreadElement()
					restT := resolveArrayRestSliceType(valType, i)
					fb.effects["alloc"] = true
					sliceExpr := &schema.Expr{
						Kind: "arr_op", Op: "slice", Type: restT, Receiver: nestedLocal,
						Args: []*schema.Expr{{Kind: "int_lit", Type: "i32", IntVal: strconv.Itoa(i), Span: schema.NodeSpan(sf, el)}},
						Span: schema.NodeSpan(sf, el),
					}
					assignTarget(se.Expression, sliceExpr, restT)
					continue
				}
				elT := resolveIndexedSlotType(valType, i)
				unwrappedEl := el
				for unwrappedEl.Kind == ast.KindParenthesizedExpression {
					unwrappedEl = unwrappedEl.AsParenthesizedExpression().Expression
				}
				hasDefault := unwrappedEl.Kind == ast.KindBinaryExpression && unwrappedEl.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken
				elemExpr, elemT := c.lowerBoundedArrayDestrElem(nestedLocal, valType, i, elT, hasDefault, schema.NodeSpan(sf, el))
				assignTarget(el, elemExpr, elemT)
			}
		case ast.KindObjectLiteralExpression:
			ol := target.AsObjectLiteralExpression()
			nestedTmp := fb.allocTemp("dobj", valType, schema.NodeSpan(sf, target))
			nestedLocal := &schema.Expr{Kind: "local", Type: valType, Name: nestedTmp, Span: schema.NodeSpan(sf, target)}
			steps = append(steps, &schema.Expr{Kind: "assign", Type: valType, Op: "=", Left: nestedLocal, Right: val, Span: schema.NodeSpan(sf, target)})
			for _, prop := range ol.Properties.Nodes {
				switch prop.Kind {
				case ast.KindSpreadAssignment:
					c.addError("r01-unsupported-rest", "r01-destructuring", "types",
						"rest elements (...rest) in destructuring assignment are not supported in tsfg", sf, prop)
				case ast.KindShorthandPropertyAssignment:
					spa := prop.AsShorthandPropertyAssignment()
					key, ok := schema.SafePropNameText(spa.Name())
					if !ok {
						continue
					}
					propExpr, fT, writeOnly := c.lowerMemberReadForDestr(nestedLocal, valType, key, fb, sf, prop)
					if writeOnly {
						continue
					}
					if spa.ObjectAssignmentInitializer != nil {
						propExpr = c.lowerDefaultOnUndefined(fb, propExpr, fT, spa.ObjectAssignmentInitializer, scope, sf, schema.NodeSpan(sf, prop))
						fT = propExpr.Type
					}
					assignTarget(spa.Name(), propExpr, fT)
				case ast.KindPropertyAssignment:
					pa := prop.AsPropertyAssignment()
					key, ok := schema.SafePropNameText(pa.Name())
					if !ok {
						continue
					}
					propExpr, fT, writeOnly := c.lowerMemberReadForDestr(nestedLocal, valType, key, fb, sf, prop)
					if writeOnly {
						continue
					}
					assignTarget(pa.Initializer, propExpr, fT)
				}
			}
		case ast.KindPropertyAccessExpression:
			pa := target.AsPropertyAccessExpression()
			prop := c.propAccessMemberName(pa.Name())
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
						if setter := c.findMethod(baseTD, prop, "setter"); setter != nil {
							paramT := ""
							if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
								paramT = sFn.Params[1].Type
							} else if len(setter.ParamTypes) > 0 {
								paramT = setter.ParamTypes[0]
							}
							if paramT == "" {
								paramT, _ = c.resolveMemberField(baseTD.ID, prop)
							}
							c.checkScalarCompat(paramT, valType, sf, target)
							if setter.FunctionID != "" {
								fb.directCalls[setter.FunctionID] = true
								if strings.HasPrefix(setter.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							steps = append(steps, &schema.Expr{
								Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID,
								OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
							})
							return
						}
						fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
						c.checkScalarCompat(fType, valType, sf, target)
						steps = append(steps, &schema.Expr{
							Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: baseTD.ID,
							FieldIndex: fIdx, Receiver: recvExpr, Right: val, Span: schema.NodeSpan(sf, target),
						})
						return
					}
				}
			}
			propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
			if _, isGlobal := c.globalDecls[propSym]; !isGlobal {
				if _, sSetterFn, _, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
					paramT := ""
					setterID := ""
					if sSetterFn != nil {
						setterID = sSetterFn.ID
						if len(sSetterFn.Params) >= 1 {
							paramT = sSetterFn.Params[0].Type
						}
					} else if sSetterSlot != nil {
						setterID = sSetterSlot.FunctionID
						if len(sSetterSlot.ParamTypes) > 0 {
							paramT = sSetterSlot.ParamTypes[0]
						}
					}
					c.checkScalarCompat(paramT, valType, sf, target)
					if setterID != "" {
						fb.directCalls[setterID] = true
						if strings.HasPrefix(setterID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					steps = append(steps, &schema.Expr{
						Kind: "call", Type: "void", Name: prop, Target: setterID,
						Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
					})
					return
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				recvType := c.narrowUnionTypeByCFA(recv.Type, pa.Expression, fb.typeSubst, fb.checkerSubst)
				c.checkReadonlyPropertyWrite(recvType, prop, pa.Expression, fb, sf, target)
				c.checkInterveningCallPropWrite(recv, recvType, prop, pa.Expression, sf, target)
				if td := c.typeByID[recvType]; td != nil {
					if setter := c.findMethod(td, prop, "setter"); setter != nil {
						paramT := ""
						if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
							paramT = sFn.Params[1].Type
						} else if len(setter.ParamTypes) > 0 {
							paramT = setter.ParamTypes[0]
						}
						c.checkScalarCompat(paramT, valType, sf, target)
						if setter.FunctionID != "" {
							fb.directCalls[setter.FunctionID] = true
							if strings.HasPrefix(setter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						steps = append(steps, &schema.Expr{
							Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
							OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recv,
							Args: []*schema.Expr{val}, Span: schema.NodeSpan(sf, target),
						})
						return
					}
				}
				if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvType)); len(unionParts) > 1 {
					for _, arm := range unionParts {
						armT := ""
						if armTD := c.typeByID[arm]; armTD != nil {
							c.ensureTypePopulated(armTD)
							if ss := c.findMethod(armTD, prop, "setter"); ss != nil {
								if ss.FunctionID != "" {
									fb.directCalls[ss.FunctionID] = true
									if strings.HasPrefix(ss.FunctionID, "extern:") {
										fb.effects["host_call"] = true
									}
								}
								if sFn := c.fnByID[ss.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
									armT = sFn.Params[1].Type
								} else if len(ss.ParamTypes) > 0 {
									armT = ss.ParamTypes[0]
								}
							}
						}
						if armT == "" {
							armT, _ = c.resolveMemberField(arm, prop)
						}
						c.checkScalarCompat(armT, valType, sf, target)
					}
					fType, _ := c.resolveMemberField(recvType, prop)
					steps = append(steps, &schema.Expr{
						Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
						FieldIndex: -1, Receiver: recv, Right: val, Span: schema.NodeSpan(sf, target),
					})
					return
				}
				fType, fIdx := c.resolveMemberField(recvType, prop)
				c.checkScalarCompat(fType, valType, sf, target)
				steps = append(steps, &schema.Expr{
					Kind: "prop_set", Type: fType, Op: "=", Name: prop, OwnerType: recvType,
					FieldIndex: fIdx, Receiver: recv, Right: val, Span: schema.NodeSpan(sf, target),
				})
				return
			}
			lhs := c.lowerAssignTargetExpr(target, scope)
			c.recordWriteEffect(lhs, fb)
			c.checkScalarCompat(lhs.Type, valType, sf, target)
			steps = append(steps, &schema.Expr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: val, Span: schema.NodeSpan(sf, target)})
		default:
			lhs := c.lowerAssignTargetExpr(target, scope)
			c.recordWriteEffect(lhs, fb)
			if lhs.Kind == "elem_get" {
				c.validateElemWrite(lhs, "=", valType, false, false, sf, target, target)
				steps = append(steps, &schema.Expr{
					Kind: "elem_set", Type: lhs.Type, Op: "=", Receiver: lhs.Receiver,
					Args: append(lhs.Args, val), Span: schema.NodeSpan(sf, target),
				})
			} else {
				c.checkScalarCompat(lhs.Type, valType, sf, target)
				steps = append(steps, &schema.Expr{Kind: "assign", Type: lhs.Type, Op: "=", Left: lhs, Right: val, Span: schema.NodeSpan(sf, target)})
			}
		}
	}
	assignTarget(lhsNode, srcExpr, srcType)
	return steps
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
			if baseName == "Math" || baseName == "Number" || baseName == "console" {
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

func (c *hirCompiler) resolveElemAccessType(baseType string, constIdx int, hasConstIdx bool) (string, bool, bool, bool, bool) {
	clean := types.RemoveNullishUnion(baseType)
	if clean == "" || clean == "unknown" {
		return "unknown", false, false, false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	var armElems []string
	isIndexed := false
	hasArray := false
	hasString := false
	hasRecord := false
	allArmsResolved := len(parts) > 0
	for _, arm := range parts {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if elem, ok := types.ParseGenericArg(arm, "Array"); ok {
			isIndexed = true
			hasArray = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ReadonlyArray"); ok {
			isIndexed = true
			hasArray = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "ReadSpan"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "Span"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "StorageReadBuffer"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if elem, ok := types.ParseGenericArg(arm, "StorageBuffer"); ok {
			isIndexed = true
			armElems = append(armElems, elem)
		} else if arm == "string" {
			isIndexed = true
			hasString = true
			armElems = append(armElems, "string")
		} else if tup, _, isTup := types.ParseTupleOrEmpty(arm); isTup {
			isIndexed = true
			if len(tup) == 0 {
				armElems = append(armElems, "undefined")
			} else if hasConstIdx && constIdx >= 0 && constIdx < len(tup) {
				armElems = append(armElems, tup[constIdx])
			} else if hasConstIdx {
				armElems = append(armElems, "undefined")
			} else {
				armElems = append(armElems, tup...)
			}
		} else if _, _, isRec := types.ParseTwoGenericArgs(arm, "Record"); isRec {
			hasRecord = true
			allArmsResolved = false
		} else {
			allArmsResolved = false
		}
	}
	if allArmsResolved && len(armElems) > 0 {
		return types.CanonicalUnion(armElems), isIndexed, hasArray, hasString, hasRecord
	}
	return "unknown", isIndexed, hasArray, hasString, hasRecord
}

func extractAllArrayElemUnion(t string) ([]string, string, bool, bool) {
	clean := types.RemoveNullishUnion(t)
	if clean == "" || clean == "unknown" {
		return nil, "", false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	if len(parts) == 0 {
		return nil, "", false, false
	}
	var elems []string
	hasRO := false
	for _, p := range parts {
		if el, isRO, ok := types.ParseArrayLikeElem(p); ok {
			elems = append(elems, el)
			if isRO {
				hasRO = true
			}
		} else {
			return nil, "", false, false
		}
	}
	return elems, types.CanonicalUnion(elems), hasRO, true
}

func allArmsIndexableLength(t string) (bool, bool) {
	clean := types.RemoveNullishUnion(t)
	if clean == "" || clean == "unknown" {
		return false, false
	}
	parts := types.SplitUnionTopLevel(clean)
	if len(parts) == 0 {
		return false, false
	}
	allIndexable := true
	allStrings := true
	for _, p := range parts {
		if p == "string" {
			allIndexable = false
			continue
		}
		allStrings = false
		if _, ok := types.ExtractIndexableElem(p); ok || len(types.ParseTupleTypes(p)) > 0 || p == "[]" || p == "ro:[]" {
			continue
		}
		allIndexable = false
	}
	return allIndexable, allStrings
}

func (c *hirCompiler) validateElemWrite(lhs *schema.Expr, op, rhsType string, isShiftAssign, isBitAssign bool, sf *ast.SourceFile, lhsNode, rhsNode *ast.Node) {
	if lhs == nil || lhs.Receiver == nil {
		c.validateAssignOpScalars(op, "", rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
		return
	}
	constIdx := -1
	hasConstIdx := false
	if len(lhs.Args) > 0 && lhs.Args[0] != nil && lhs.Args[0].Kind == "int_lit" {
		if n, err := strconv.Atoi(lhs.Args[0].IntVal); err == nil {
			constIdx = n
			hasConstIdx = true
		}
	}
	parts := types.SplitUnionTopLevel(types.RemoveNullishUnion(lhs.Receiver.Type))
	checkedAny := false
	for _, arm := range parts {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if types.IsReadOnlyIndexableType(arm) {
			c.addError("r01-span-readonly", "r01-spans", "types",
				fmt.Sprintf("cannot write element into read-only view '%s'", arm), sf, lhsNode)
			continue
		}
		if tup := types.ParseTupleTypes(arm); len(tup) > 0 && !hasConstIdx {
			for _, slotT := range tup {
				if slotT != "" && slotT != "unknown" {
					checkedAny = true
					if op == "=" && c.isUnsafeScalarDowncast(slotT, rhsType, 0) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("cannot write '%s' into tuple slot expecting '%s'", rhsType, slotT), sf, rhsNode)
					} else {
						c.validateAssignOpScalars(op, slotT, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
					}
				}
			}
			continue
		}
		if len(parts) > 1 {
			armElem, isIdx, _, _, _ := c.resolveElemAccessType(arm, constIdx, hasConstIdx)
			if isIdx && armElem != "" && armElem != "unknown" {
				checkedAny = true
				if op == "=" && c.isUnsafeScalarDowncast(armElem, rhsType, 0) {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("cannot write '%s' into container arm expecting '%s'", rhsType, armElem), sf, rhsNode)
				} else {
					c.validateAssignOpScalars(op, armElem, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
				}
			}
		}
	}
	if checkedAny {
		return
	}
	c.validateAssignOpScalars(op, lhs.Type, rhsType, isShiftAssign, isBitAssign, sf, lhsNode, rhsNode)
}

func (c *hirCompiler) lowerElemAccess(node *ast.Node, scope *hirScope, sp schema.Span) *schema.Expr {
	return c.lowerElemAccessWithRecv(node, scope, sp, nil, false)
}

func (c *hirCompiler) lowerElemAccessWithRecv(node *ast.Node, scope *hirScope, sp schema.Span, recvOverride *schema.Expr, outerChainGuarded bool) *schema.Expr {
	ea := node.AsElementAccessExpression()
	sf := scope.fn.file
	var recv *schema.Expr
	if recvOverride != nil {
		recv = recvOverride
	} else {
		recv = c.lowerExpr(ea.Expression, "", scope)
	}
	optional := !outerChainGuarded && (ea.QuestionDotToken != nil || ast.IsOptionalChain(node))
	baseType := recv.Type
	if optional {
		baseType = types.RemoveNullishUnion(baseType)
	}
	baseType = c.narrowUnionTypeByCFA(baseType, ea.Expression, scope.fn.typeSubst, scope.fn.checkerSubst)
	if optional && (baseType == "" || baseType == "never" || baseType == "null" || baseType == "undefined") {
		return &schema.Expr{
			Kind: "seq",
			Type: "undefined",
			Args: []*schema.Expr{recv, {Kind: "undef", Type: "undefined", Span: sp}},
			Span: sp,
		}
	}
	if recvOverride == nil && !optional && types.RemoveNullishUnion(recv.Type) != recv.Type && c.symMayBeMutatedByInterveningCall(ea.Expression) {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot index nullable captured/global '%s' after an intervening call; re-check nullability or bind to a local const", recv.Type), sf, node)
	}
	idx := c.lowerExpr(ea.ArgumentExpression, "i32", scope)
	constIdx := -1
	hasConstIdx := false
	if idx.Kind == "int_lit" {
		if n, err := strconv.Atoi(idx.IntVal); err == nil {
			constIdx = n
			hasConstIdx = true
		}
	}
	resType, isIndexedContainer, hasArray, hasString, hasRecord := c.resolveElemAccessType(baseType, constIdx, hasConstIdx)
	if hasArray {
		scope.fn.effects["managed_ref"] = true
	}
	if baseType == "string" {
		if idx.Type != "" && idx.Type != "unknown" {
			if _, isInt := prelude.IntScalars[idx.Type]; !isInt {
				c.addError("r01-d-index-type", "r01-indexing", "types",
					fmt.Sprintf("string index must be an integer scalar, got '%s'", idx.Type), sf, ea.ArgumentExpression)
			}
		}
		if !optional {
			scope.fn.effects["alloc"] = true
			scope.fn.effects["managed_ref"] = true
			return &schema.Expr{Kind: "str_op", Op: "index", Type: "string", Receiver: recv, Args: []*schema.Expr{idx}, Span: sp}
		}
	} else if hasString {
		scope.fn.effects["alloc"] = true
		scope.fn.effects["managed_ref"] = true
	}
	if hasRecord {
		c.addError("r01-forbid-indexed-write", "r01-dynamic", "types",
			"dynamic indexed property access on Record<K, V> is forbidden in tsfg; use Map<K, V>", sf, node)
	} else if !isIndexedContainer && idx.Type == "string" {
		c.addError("r01-forbid-indexed-write", "r01-dynamic", "types",
			"dynamic string-keyed property indexing is forbidden in tsfg; use Map<K, V> or fixed field access", sf, node)
	}
	if isIndexedContainer && idx.Type != "" && idx.Type != "unknown" {
		if _, isInt := prelude.IntScalars[idx.Type]; !isInt {
			c.addError("r01-d-index-type", "r01-indexing", "types",
				fmt.Sprintf("container element index must be an integer scalar, got '%s'", idx.Type), sf, ea.ArgumentExpression)
		}
	}
	if resType == "unknown" {
		resType = c.resolveCheckerType(c.check.GetTypeAtLocation(node), scope.fn.checkerSubst, 0)
	}
	if c.isManagedRefType(resType) {
		scope.fn.effects["managed_ref"] = true
	}
	kind := "elem_get"
	if optional {
		kind = "opt_elem"
		resType = types.AddUndefinedUnion(resType)
	} else {
		resType = c.narrowNullishByCFA(node, resType)
	}
	return &schema.Expr{Kind: kind, Type: resType, Receiver: recv, Args: []*schema.Expr{idx}, Optional: optional, Span: sp}
}

func (c *hirCompiler) resolveNewClassID(node *ast.Node, scope *hirScope) string {
	ne := node.AsNewExpression()
	fb := scope.fn
	sym := c.resolveStaticClassAliasSym(ne.Expression, 0)
	if classDecl, ok := c.classDecls[sym]; ok {
		cd := classDecl.AsClassDeclaration()
		if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
			var strArgs []string
			var chkArgs []*checker.Type
			ct := c.check.GetTypeAtLocation(node)
			chkArgs = c.check.TSFGTypeArguments(ct)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) > 0 {
				chkArgs = nil
				for _, ta := range ne.TypeArguments.Nodes {
					strArgs = append(strArgs, c.resolveTypeNode(ta, fb.typeSubst, 0))
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
				strArgs, chkArgs = c.fillDefaultTypeArgs(cd.TypeParameters.Nodes, strArgs, chkArgs, fb.typeSubst, fb.checkerSubst)
			} else {
				// Start from checker's constructed type args, then refine with exact fixed-width HIR types from constructor arguments!
				for _, ta := range chkArgs {
					strArgs = append(strArgs, c.resolveCheckerType(ta, fb.checkerSubst, 0))
				}
				if len(strArgs) < len(cd.TypeParameters.Nodes) {
					grown := make([]string, len(cd.TypeParameters.Nodes))
					copy(grown, strArgs)
					strArgs = grown
				}
				inferred := map[string]string{}
				if ne.Arguments != nil {
					type extendsStep struct {
						childCD  *ast.ClassDeclaration
						parentCD *ast.ClassDeclaration
						extNode  *ast.ExpressionWithTypeArguments
					}
					var chain []extendsStep
					curCD := cd
					var ctorParams []*ast.Node
					for depth := 0; depth < 16 && curCD != nil; depth++ {
						if curCD.Members != nil {
							for _, m := range curCD.Members.Nodes {
								if m.Kind == ast.KindConstructor && m.AsConstructorDeclaration().Parameters != nil {
									ctorParams = m.AsConstructorDeclaration().Parameters.Nodes
									break
								}
							}
						}
						if len(ctorParams) > 0 || curCD.HeritageClauses == nil {
							break
						}
						var nextCD *ast.ClassDeclaration
						var nextExt *ast.ExpressionWithTypeArguments
						for _, hc := range curCD.HeritageClauses.Nodes {
							h := hc.AsHeritageClause()
							if h.Token == ast.KindExtendsKeyword && h.Types != nil && len(h.Types.Nodes) > 0 {
								ext := h.Types.Nodes[0].AsExpressionWithTypeArguments()
								if ext != nil && ext.Expression != nil {
									bSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ext.Expression))
									if bSym != nil {
										if bDecl, ok := c.classDecls[bSym]; ok && bDecl != nil {
											nextCD = bDecl.AsClassDeclaration()
											nextExt = ext
										} else if bSym.ValueDeclaration != nil && bSym.ValueDeclaration.Kind == ast.KindClassDeclaration {
											nextCD = bSym.ValueDeclaration.AsClassDeclaration()
											nextExt = ext
										}
									}
								}
							}
						}
						if nextCD == nil {
							break
						}
						chain = append(chain, extendsStep{childCD: curCD, parentCD: nextCD, extNode: nextExt})
						curCD = nextCD
					}
					if len(ctorParams) > 0 && curCD != nil && curCD.TypeParameters != nil {
						curTpIdx := map[string]int{}
						for i, tp := range curCD.TypeParameters.Nodes {
							if tp.Name() != nil {
								curTpIdx[tp.Name().Text()] = i
							}
						}
						curBound := map[string]string{}
						paramIdx := 0
						for _, a := range ne.Arguments.Nodes {
							if paramIdx >= len(ctorParams) {
								break
							}
							if a.Kind == ast.KindSpreadElement {
								spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
								if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
									for _, se := range sTuple {
										if paramIdx >= len(ctorParams) {
											break
										}
										if pd := ctorParams[paramIdx].AsParameterDeclaration(); pd.Type != nil {
											c.unifyTypePattern(pd.Type, se, curTpIdx, curBound)
										}
										paramIdx++
									}
								} else if sElems := spreadElemTypes(spType); len(sElems) > 0 {
									seUnion := types.CanonicalUnion(sElems)
									for j := paramIdx; j < len(ctorParams); j++ {
										if pd := ctorParams[j].AsParameterDeclaration(); pd.Type != nil {
											c.unifyTypePattern(pd.Type, seUnion, curTpIdx, curBound)
										}
									}
									paramIdx = len(ctorParams)
								}
								continue
							}
							pd := ctorParams[paramIdx].AsParameterDeclaration()
							if pd.Type != nil {
								c.unifyTypePattern(pd.Type, c.inferExprHirType(a, scope), curTpIdx, curBound)
							}
							paramIdx++
						}
						for stepIdx := len(chain) - 1; stepIdx >= 0; stepIdx-- {
							st := chain[stepIdx]
							childTpIdx := map[string]int{}
							if st.childCD.TypeParameters != nil {
								for i, tp := range st.childCD.TypeParameters.Nodes {
									if tp.Name() != nil {
										childTpIdx[tp.Name().Text()] = i
									}
								}
							}
							childBound := map[string]string{}
							if st.parentCD.TypeParameters != nil && st.extNode != nil && st.extNode.TypeArguments != nil {
								for j, btp := range st.parentCD.TypeParameters.Nodes {
									if btp.Name() == nil || j >= len(st.extNode.TypeArguments.Nodes) {
										continue
									}
									if boundVal, ok := curBound[btp.Name().Text()]; ok {
										c.unifyTypePattern(st.extNode.TypeArguments.Nodes[j], boundVal, childTpIdx, childBound)
									}
								}
							}
							curBound = childBound
						}
						for i, tp := range cd.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							name := tp.Name().Text()
							if refined, ok := curBound[name]; ok && refined != "" && refined != "unknown" {
								strArgs[i] = refined
								inferred[name] = refined
							}
						}
					}
				}
				// Apply declared DefaultType for un-inferred type parameters even when parens are omitted (`new DefPair`)!
				localSubst := map[string]string{}
				for k, v := range fb.typeSubst {
					localSubst[k] = v
				}
				for i, tp := range cd.TypeParameters.Nodes {
					if tp.Name() == nil {
						continue
					}
					name := tp.Name().Text()
					if _, wasInferred := inferred[name]; !wasInferred {
						if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							strArgs[i] = c.resolveTypeNode(def, localSubst, 0)
						}
					}
					localSubst[name] = strArgs[i]
				}
			}
			if fb.checkerSubst != nil {
				subChk := make([]*checker.Type, len(chkArgs))
				for i, a := range chkArgs {
					if rep, okR := fb.checkerSubst[a]; okR && rep != nil {
						subChk[i] = rep
					} else {
						subChk[i] = a
					}
				}
				chkArgs = subChk
			}
			litSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, ne.TypeArguments, chkArgs)
			return c.monomorphizeClass(sym, classDecl, strArgs, chkArgs, litSubst)
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID
		}
	}
	return ""
}

func (c *hirCompiler) lowerNewExpr(node *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	ne := node.AsNewExpression()
	fb := scope.fn

	// Handle `new Map<K, V>()` and `new Set<T>()`
	newCallee := ne.Expression
	for newCallee != nil && newCallee.Kind == ast.KindParenthesizedExpression {
		newCallee = newCallee.AsParenthesizedExpression().Expression
	}
	if newCallee != nil && newCallee.Kind == ast.KindIdentifier {
		switch newCallee.Text() {
		case "Proxy", "Function":
			return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
		case "Date", "Promise":
			if c.isUnshadowedUnsupportedGlobal(newCallee, newCallee.Text()) {
				return &schema.Expr{Kind: "undef", Type: "never", Span: sp}
			}
		}
	}
	if newCallee != nil && newCallee.Kind == ast.KindIdentifier && c.isPreludeSymbol(c.resolveSymbol(c.check.GetSymbolAtLocation(newCallee))) {
		cname := newCallee.Text()
		if cname == "Map" {
			fb.effects["alloc"] = true
			t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 2 {
				k := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				v := c.resolveTypeNode(ne.TypeArguments.Nodes[1], fb.typeSubst, 0)
				t = "Map<" + k + "," + v + ">"
			} else if k, v, ok := types.ParseTwoGenericArgs(types.RemoveNullishUnion(expectedType), "Map"); ok {
				t = "Map<" + k + "," + v + ">"
			}
			return &schema.Expr{Kind: "map_op", Op: "new", Type: t, Span: sp}
		}
		if cname == "Set" {
			fb.effects["alloc"] = true
			t := c.resolveCheckerType(c.check.GetTypeAtLocation(node), fb.checkerSubst, 0)
			if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) == 1 {
				el := c.resolveTypeNode(ne.TypeArguments.Nodes[0], fb.typeSubst, 0)
				t = "Set<" + el + ">"
			} else if el, ok := types.ParseGenericArg(types.RemoveNullishUnion(expectedType), "Set"); ok {
				t = "Set<" + el + ">"
			}
			return &schema.Expr{Kind: "set_op", Op: "new", Type: t, Span: sp}
		}
		if cname == "Error" {
			fb.effects["alloc"] = true
			fb.effects["managed_ref"] = true
			errTD := c.ensureBuiltinErrorType(c.resolveSymbol(c.check.GetSymbolAtLocation(newCallee)))
			ctorFn := c.fnByID[errTD.ConstructorID]
			fb.directCalls[errTD.ConstructorID] = true
			args := c.lowerCallArgs(ne.Arguments, ctorFn, 1, scope, sp)
			return &schema.Expr{Kind: "new", Type: errTD.ID, Target: errTD.ConstructorID, OwnerType: errTD.ID, Args: args, Span: sp}
		}
	}

	classID := c.resolveNewClassID(node, scope)
	td := c.typeByID[classID]
	if classID == "" || td == nil {
		c.addError("r01-unsupported-expr", "r01-expressions", "lowering",
			"dynamic constructor instantiation is unsupported; construct a concrete class directly", fb.file, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}
	c.ensureTypePopulated(td)
	ctorID := td.ConstructorID
	ctorFn := c.fnByID[ctorID]
	fb.directCalls[ctorID] = true
	if strings.HasPrefix(ctorID, "extern:") {
		fb.effects["host_call"] = true
	}
	if td.Kind == "class" {
		fb.effects["alloc"] = true
	}
	args := c.lowerCallArgs(ne.Arguments, ctorFn, 1, scope, sp)
	return &schema.Expr{Kind: "new", Type: classID, Target: ctorID, OwnerType: classID, Args: args, Span: sp}
}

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
							if types.SpanTypeHasAny(ae.Type) {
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
							if types.SpanTypeHasAny(ae.Type) {
								c.addError("r01-span-escape", "r01-spans", "types",
									fmt.Sprintf("cannot pass non-escaping view type '%s' to 'console.%s'", ae.Type, mname), fb.file, a)
							}
							args = append(args, ae)
						}
					}
					return &schema.Expr{Kind: "seq", Op: "console." + mname, Type: "void", Args: args, Span: sp}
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

func (c *hirCompiler) lowerAmbientFuncCall(ce *ast.CallExpression, ambDecl *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	fb.effects["host_call"] = true
	fd := ambDecl.AsFunctionDeclaration()
	var subst map[string]string
	if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
		strArgs, _ := c.extractCallTypeArgsWithExpected(ce, ambDecl, nil, expectedType, scope)
		subst = map[string]string{}
		for i, tp := range fd.TypeParameters.Nodes {
			if i < len(strArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = strArgs[i]
			}
		}
	}
	var ambParamTypes []string
	fixedParamCount := 0
	sawRest := false
	for _, p := range schema.RuntimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		pt := ""
		if pd.Type != nil {
			pt = c.resolveTypeNode(pd.Type, subst, 0)
		}
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = types.AddUndefinedUnion(pt)
		}
		ambParamTypes = append(ambParamTypes, pt)
		if pd.DotDotDotToken != nil {
			sawRest = true
		} else if !sawRest {
			fixedParamCount++
		}
	}
	args := c.lowerAndCheckCallArgs(ce.Arguments, ambParamTypes, scope, sp, !sawRest)
	if sawRest {
		hasSpread := false
		if ce.Arguments != nil {
			for _, a := range ce.Arguments.Nodes {
				if a.Kind == ast.KindSpreadElement {
					hasSpread = true
					break
				}
			}
		}
		if !hasSpread {
			for len(args) < fixedParamCount {
				args = append(args, &schema.Expr{Kind: "undef", Type: "undefined", Span: sp})
			}
		}
	}
	retT := "void"
	if fd.Type != nil {
		retT = c.resolveTypeNode(fd.Type, subst, 0)
	}
	ambSF := ast.GetSourceFileOfNode(ambDecl)
	name := fd.Name().Text()
	if ns := qualifiedDeclPrefix(ambDecl); ns != "" {
		name = ns + "." + name
	}
	ambID := fmt.Sprintf("extern:%s:%s", ambSF.FileName(), name)
	return &schema.Expr{Kind: "call", Type: retT, Name: name, Target: ambID, Args: args, Span: sp}
}

func (c *hirCompiler) tryLowerSetterIncDec(operand *ast.Node, op string, prefix bool, scope *hirScope, sp schema.Span) *schema.Expr {
	lhsNode := operand
	for lhsNode != nil && lhsNode.Kind == ast.KindParenthesizedExpression {
		lhsNode = lhsNode.AsParenthesizedExpression().Expression
	}
	if lhsNode == nil || lhsNode.Kind != ast.KindPropertyAccessExpression {
		return nil
	}
	pa := lhsNode.AsPropertyAccessExpression()
	prop := c.propAccessMemberName(pa.Name())
	fb := scope.fn
	sf := fb.file
	// Handle `++super.val` / `super.val++`
	if pa.Expression.Kind == ast.KindSuperKeyword {
		if td := c.typeByID[fb.ownerClass]; td != nil && td.BaseClass != "" {
			if baseTD := c.typeByID[td.BaseClass]; baseTD != nil {
				if setter := c.findMethod(baseTD, prop, "setter"); setter != nil {
					paramT := ""
					if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
						paramT = sFn.Params[1].Type
					} else if len(setter.ParamTypes) > 0 {
						paramT = setter.ParamTypes[0]
					}
					if paramT == "" {
						paramT, _ = c.resolveMemberField(baseTD.ID, prop)
					}
					c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)
					var recvExpr *schema.Expr
					if b, defScope := scope.lookup(nil, "this"); b != nil && defScope.fn != fb {
						recvExpr = c.captureBinding(nil, b, defScope, fb, sp)
					} else {
						recvExpr = &schema.Expr{Kind: "this", Type: fb.ownerClass, Span: sp}
					}
					var curRead *schema.Expr
					if getter := c.findMethod(baseTD, prop, "getter"); getter != nil {
						if getter.FunctionID != "" {
							fb.directCalls[getter.FunctionID] = true
							if strings.HasPrefix(getter.FunctionID, "extern:") {
								fb.effects["host_call"] = true
							}
						}
						getRet := paramT
						if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
							if r := c.ensureFunctionReturnType(gFn); r != "" && r != "void" {
								getRet = r
							}
						} else if getter.ReturnType != "" {
							getRet = getter.ReturnType
						}
						curRead = &schema.Expr{
							Kind: "super_method", Type: getRet, Name: prop, Target: getter.FunctionID,
							OwnerType: baseTD.ID, Receiver: recvExpr, Span: schema.NodeSpan(sf, operand),
						}
					} else {
						if c.checkWriteOnlySetterRead(baseTD.ID, prop, sf, operand) {
							return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
						}
						fType, fIdx := c.resolveMemberField(baseTD.ID, prop)
						curRead = &schema.Expr{
							Kind: "prop_get", Type: fType, Name: prop, OwnerType: baseTD.ID, FieldIndex: fIdx,
							Receiver: recvExpr, Span: schema.NodeSpan(sf, operand),
						}
					}
					c.checkScalarCompat(paramT, curRead.Type, sf, operand)
					c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
					tmpOld := fb.allocTemp("old", paramT, sp)
					oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
					binOp := "+"
					if op == "--" {
						binOp = "-"
					}
					var oneExpr *schema.Expr
					if paramT == "f16" || paramT == "f32" || paramT == "f64" {
						valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
						oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
					} else {
						t := paramT
						if t == "" {
							t = "i32"
						}
						oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
					}
					tmpNew := fb.allocTemp("new", paramT, sp)
					newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
					if setter.FunctionID != "" {
						fb.directCalls[setter.FunctionID] = true
						if strings.HasPrefix(setter.FunctionID, "extern:") {
							fb.effects["host_call"] = true
						}
					}
					resultLocal := oldLocal
					if prefix {
						resultLocal = newLocal
					}
					return &schema.Expr{
						Kind: "seq", Type: paramT, Prefix: prefix,
						Args: []*schema.Expr{
							{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp},
							{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp},
							{Kind: "super_method", Type: "void", Name: prop, Target: setter.FunctionID, OwnerType: baseTD.ID, Receiver: recvExpr, Args: []*schema.Expr{newLocal}, Span: sp},
							resultLocal,
						},
						Span: sp,
					}
				}
			}
		}
		return nil
	}
	propSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name()))
	if _, isGlobal := c.globalDecls[propSym]; isGlobal {
		return nil
	}
	// Handle static setter inc/dec (`Vec.s++`, `++Vec.s`, `GenBox.s++`, ambient static accessors)
	if sGetterFn, sSetterFn, sGetterSlot, sSetterSlot := c.resolveStaticAccessor(pa, prop); sSetterFn != nil || sSetterSlot != nil {
		paramT := ""
		setterID := ""
		if sSetterFn != nil {
			setterID = sSetterFn.ID
			if len(sSetterFn.Params) >= 1 {
				paramT = sSetterFn.Params[0].Type
			}
		} else if sSetterSlot != nil {
			setterID = sSetterSlot.FunctionID
			if len(sSetterSlot.ParamTypes) > 0 {
				paramT = sSetterSlot.ParamTypes[0]
			}
		}
		c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)
		var curRead *schema.Expr
		if sGetterFn != nil || sGetterSlot != nil {
			getterID := ""
			getRet := paramT
			if sGetterFn != nil {
				getterID = sGetterFn.ID
				if r := c.ensureFunctionReturnType(sGetterFn); r != "" && r != "void" && r != "unknown" {
					getRet = r
				}
			} else if sGetterSlot != nil {
				getterID = sGetterSlot.FunctionID
				if sGetterSlot.ReturnType != "" {
					getRet = sGetterSlot.ReturnType
				}
			}
			if getterID != "" {
				fb.directCalls[getterID] = true
				if strings.HasPrefix(getterID, "extern:") {
					fb.effects["host_call"] = true
				}
			}
			curRead = &schema.Expr{Kind: "call", Type: getRet, Name: prop, Target: getterID, Span: schema.NodeSpan(sf, operand)}
		} else {
			c.addError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot read write-only static setter property '%s'", prop), sf, operand)
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		if curRead.Type != "undefined" {
			c.checkScalarCompat(paramT, curRead.Type, sf, operand)
			c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
		}
		tmpOld := fb.allocTemp("old", paramT, sp)
		oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
		binOp := "+"
		if op == "--" {
			binOp = "-"
		}
		var oneExpr *schema.Expr
		if paramT == "f16" || paramT == "f32" || paramT == "f64" {
			valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
			oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
		} else {
			t := paramT
			if t == "" {
				t = "i32"
			}
			oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
		}
		tmpNew := fb.allocTemp("new", paramT, sp)
		newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
		if setterID != "" {
			fb.directCalls[setterID] = true
			if strings.HasPrefix(setterID, "extern:") {
				fb.effects["host_call"] = true
			}
		}
		resultExpr := oldLocal
		if prefix {
			resultExpr = newLocal
		}
		return &schema.Expr{
			Kind: "seq", Type: paramT, Prefix: prefix,
			Args: []*schema.Expr{
				{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp},
				{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp},
				{Kind: "call", Type: "void", Name: prop, Target: setterID, Args: []*schema.Expr{newLocal}, Span: sp},
				resultExpr,
			},
			Span: sp,
		}
	}
	// Check receiver type statically first before emitting side-effecting expressions
	recvT := c.narrowUnionTypeByCFA(c.inferExprHirType(pa.Expression, scope), pa.Expression, fb.typeSubst, fb.checkerSubst)
	td := c.typeByID[recvT]
	if td == nil {
		// Support union receivers `(A | B).val++` / `++(A | B).val` when any arm has a getter or setter!
		if unionParts := types.SplitUnionTopLevel(types.RemoveNullishUnion(recvT)); len(unionParts) > 1 {
			anyAccessor := false
			allSetters := true
			allValid := true
			for _, arm := range unionParts {
				armTD := c.typeByID[arm]
				if armTD == nil {
					allValid = false
					break
				}
				c.ensureTypePopulated(armTD)
				hasG := c.findMethod(armTD, prop, "getter") != nil
				hasS := c.findMethod(armTD, prop, "setter") != nil
				if hasG || hasS {
					anyAccessor = true
				}
				if !hasS {
					allSetters = false
				}
				if !hasG && !hasS && schema.FindFieldIndex(armTD, prop) < 0 {
					allValid = false
					break
				}
			}
			if allValid && anyAccessor {
				if c.checkWriteOnlySetterRead(recvT, prop, sf, operand) {
					return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
				}
				recv := c.lowerExpr(pa.Expression, "", scope)
				c.recordWriteEffect(recv, fb)
				c.checkReadonlyPropertyWrite(recvT, prop, pa.Expression, fb, sf, operand)
				c.checkInterveningCallPropWrite(recv, recvT, prop, pa.Expression, sf, operand)
				propT, _ := c.resolveMemberField(recvT, prop)
				for _, arm := range unionParts {
					if armTD := c.typeByID[arm]; armTD != nil {
						armReadT := ""
						armSetT := ""
						if g := c.findMethod(armTD, prop, "getter"); g != nil {
							if g.FunctionID != "" {
								fb.directCalls[g.FunctionID] = true
								if strings.HasPrefix(g.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							if gFn := c.fnByID[g.FunctionID]; gFn != nil {
								armReadT = c.ensureFunctionReturnType(gFn)
							}
							if armReadT == "" || armReadT == "void" || armReadT == "unknown" {
								armReadT = g.ReturnType
							}
						}
						if s := c.findMethod(armTD, prop, "setter"); s != nil {
							if s.FunctionID != "" {
								fb.directCalls[s.FunctionID] = true
								if strings.HasPrefix(s.FunctionID, "extern:") {
									fb.effects["host_call"] = true
								}
							}
							if sFn := c.fnByID[s.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
								armSetT = sFn.Params[1].Type
							} else if len(s.ParamTypes) > 0 {
								armSetT = s.ParamTypes[0]
							}
						}
						if armReadT == "" {
							armReadT, _ = c.resolveMemberField(armTD.ID, prop)
						}
						if armSetT == "" {
							armSetT = armReadT
						}
						if armReadT != "" && armSetT != "" {
							c.checkScalarCompat(armSetT, armReadT, sf, operand)
							c.checkBinaryScalarOperands(op[:1], armReadT, armSetT, sf, operand)
						}
					}
				}
				c.checkBinaryScalarOperands(op[:1], propT, propT, sf, operand)
				tmpRecv := fb.allocTemp("recv", recv.Type, sp)
				recvLocal := &schema.Expr{Kind: "local", Type: recv.Type, Name: tmpRecv, Span: sp}
				recvAssign := &schema.Expr{Kind: "assign", Type: recv.Type, Op: "=", Left: recvLocal, Right: recv, Span: sp}
				curRead := &schema.Expr{Kind: "method_call", Type: propT, Name: prop, OwnerType: recv.Type, Receiver: recvLocal, Span: schema.NodeSpan(sf, operand)}
				tmpOld := fb.allocTemp("old", propT, sp)
				oldLocal := &schema.Expr{Kind: "local", Type: propT, Name: tmpOld, Span: sp}
				oldAssign := &schema.Expr{Kind: "assign", Type: propT, Op: "=", Left: oldLocal, Right: curRead, Span: sp}
				binOp := "+"
				if op == "--" {
					binOp = "-"
				}
				var oneExpr *schema.Expr
				if propT == "f16" || propT == "f32" || propT == "f64" {
					valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, propT)
					oneExpr = &schema.Expr{Kind: "float_lit", Type: propT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
				} else {
					t := propT
					if t == "" {
						t = "i32"
					}
					oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
				}
				tmpNew := fb.allocTemp("new", propT, sp)
				newLocal := &schema.Expr{Kind: "local", Type: propT, Name: tmpNew, Span: sp}
				newAssign := &schema.Expr{Kind: "assign", Type: propT, Op: "=", Left: newLocal, Right: &schema.Expr{Kind: "binary", Type: propT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}, Span: sp}
				var writeExpr *schema.Expr
				if allSetters {
					writeExpr = &schema.Expr{Kind: "method_call", Type: "void", Name: prop, OwnerType: recv.Type, Receiver: recvLocal, Args: []*schema.Expr{newLocal}, Span: sp}
				} else {
					writeExpr = &schema.Expr{Kind: "prop_set", Type: propT, Op: "=", Name: prop, OwnerType: recv.Type, FieldIndex: -1, Receiver: recvLocal, Right: newLocal, Span: sp}
				}
				resultExpr := oldLocal
				if prefix {
					resultExpr = newLocal
				}
				return &schema.Expr{
					Kind: "seq", Type: propT, Prefix: prefix,
					Args: []*schema.Expr{recvAssign, oldAssign, newAssign, writeExpr, resultExpr},
					Span: sp,
				}
			}
		}
		return nil
	}
	setter := c.findMethod(td, prop, "setter")
	if setter == nil {
		return nil
	}
	recv := c.lowerExpr(pa.Expression, "", scope)
	c.recordWriteEffect(recv, fb)
	c.checkReadonlyPropertyWrite(td.ID, prop, pa.Expression, fb, sf, operand)
	c.checkInterveningCallPropWrite(recv, td.ID, prop, pa.Expression, sf, operand)
	paramT := ""
	if sFn := c.fnByID[setter.FunctionID]; sFn != nil && len(sFn.Params) >= 2 {
		paramT = sFn.Params[1].Type
	} else if len(setter.ParamTypes) > 0 {
		paramT = setter.ParamTypes[0]
	}
	if paramT == "" {
		paramT, _ = c.resolveMemberField(td.ID, prop)
	}
	c.checkBinaryScalarOperands(op[:1], paramT, paramT, sf, operand)

	// Evaluate receiver ONCE into temp local, save old value, compute next value, invoke void setter,
	// and yield `newVal` for prefix (`++h.val`) or `oldVal` for postfix (`h.val++`)!
	tmpRecv := fb.allocTemp("recv", td.ID, sp)
	recvLocal := &schema.Expr{Kind: "local", Type: td.ID, Name: tmpRecv, Span: sp}
	recvAssign := &schema.Expr{Kind: "assign", Type: td.ID, Op: "=", Left: recvLocal, Right: recv, Span: sp}

	var curRead *schema.Expr
	if getter := c.findMethod(td, prop, "getter"); getter != nil {
		if getter.FunctionID != "" {
			fb.directCalls[getter.FunctionID] = true
			if strings.HasPrefix(getter.FunctionID, "extern:") {
				fb.effects["host_call"] = true
			}
		}
		getRet := ""
		if gFn := c.fnByID[getter.FunctionID]; gFn != nil {
			getRet = c.ensureFunctionReturnType(gFn)
		}
		if getRet == "" || getRet == "void" || getRet == "unknown" {
			getRet = getter.ReturnType
		}
		if getRet == "" || getRet == "void" {
			getRet = paramT
		}
		curRead = &schema.Expr{
			Kind: "method_call", Type: getRet, Name: prop, Target: getter.FunctionID,
			OwnerType: td.ID, VtableSlot: getter.VtableSlot, Receiver: recvLocal, Span: schema.NodeSpan(sf, operand),
		}
	} else {
		if c.checkWriteOnlySetterRead(td.ID, prop, sf, operand) {
			return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
		}
		fType, fIdx := c.resolveMemberField(td.ID, prop)
		curRead = &schema.Expr{
			Kind: "prop_get", Type: fType, Name: prop, OwnerType: td.ID, FieldIndex: fIdx,
			Receiver: recvLocal, Span: schema.NodeSpan(sf, operand),
		}
	}
	c.checkScalarCompat(paramT, curRead.Type, sf, operand)
	c.checkBinaryScalarOperands(op[:1], curRead.Type, paramT, sf, operand)
	tmpOld := fb.allocTemp("old", paramT, sp)
	oldLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpOld, Span: sp}
	oldAssign := &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: oldLocal, Right: curRead, Span: sp}

	binOp := "+"
	if op == "--" {
		binOp = "-"
	}
	var oneExpr *schema.Expr
	if paramT == "f16" || paramT == "f32" || paramT == "f64" {
		valStr, bitsHex, _ := compat.ParseFloatLiteralToTarget("1", false, paramT)
		oneExpr = &schema.Expr{Kind: "float_lit", Type: paramT, FloatVal: valStr, FloatBits: bitsHex, Span: sp}
	} else {
		t := paramT
		if t == "" {
			t = "i32"
		}
		oneExpr = &schema.Expr{Kind: "int_lit", Type: t, IntVal: "1", Span: sp}
	}
	tmpNew := fb.allocTemp("new", paramT, sp)
	newLocal := &schema.Expr{Kind: "local", Type: paramT, Name: tmpNew, Span: sp}
	nextVal := &schema.Expr{Kind: "binary", Type: paramT, Op: binOp, Left: oldLocal, Right: oneExpr, Span: sp}
	newAssign := &schema.Expr{Kind: "assign", Type: paramT, Op: "=", Left: newLocal, Right: nextVal, Span: sp}

	if setter.FunctionID != "" {
		fb.directCalls[setter.FunctionID] = true
		if strings.HasPrefix(setter.FunctionID, "extern:") {
			fb.effects["host_call"] = true
		}
	}
	setterCall := &schema.Expr{
		Kind: "method_call", Type: "void", Name: prop, Target: setter.FunctionID,
		OwnerType: td.ID, VtableSlot: setter.VtableSlot, Receiver: recvLocal,
		Args: []*schema.Expr{newLocal}, Span: sp,
	}
	resultExpr := oldLocal
	if prefix {
		resultExpr = newLocal
	}
	return &schema.Expr{
		Kind: "seq", Type: paramT, Prefix: prefix,
		Args: []*schema.Expr{recvAssign, oldAssign, newAssign, setterCall, resultExpr},
		Span: sp,
	}
}

func (c *hirCompiler) extractCallTypeArgs(ce *ast.CallExpression, decl *ast.Node, ownerTD *schema.TypeDecl, scope *hirScope) ([]string, map[*checker.Type]*checker.Type) {
	return c.extractCallTypeArgsWithExpected(ce, decl, ownerTD, "", scope)
}

func (c *hirCompiler) extractCallTypeArgsWithExpected(ce *ast.CallExpression, decl *ast.Node, ownerTD *schema.TypeDecl, expectedType string, scope *hirScope) ([]string, map[*checker.Type]*checker.Type) {
	fb := scope.fn
	chSubst := map[*checker.Type]*checker.Type{}
	for k, v := range fb.checkerSubst {
		chSubst[k] = v
	}
	if ownerTD != nil {
		for k, v := range c.classCheckSubst[ownerTD.ID] {
			chSubst[k] = v
		}
	}
	tParams, tArgs := c.check.TSFGResolvedCallTypeArgs(ce.AsNode())
	for i := 0; i < len(tParams) && i < len(tArgs); i++ {
		chSubst[tParams[i]] = tArgs[i]
	}
	var tpNodes []*ast.Node
	var paramNodes []*ast.Node
	var retTypeNode *ast.Node
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		fd := decl.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			tpNodes = fd.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(fd.Parameters)
		retTypeNode = fd.Type
	case ast.KindMethodDeclaration:
		md := decl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			tpNodes = md.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(md.Parameters)
		retTypeNode = md.Type
	case ast.KindFunctionType:
		ft := decl.AsFunctionTypeNode()
		if ft.TypeParameters != nil {
			tpNodes = ft.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(ft.Parameters)
		retTypeNode = ft.Type
	case ast.KindCallSignature:
		cs := decl.AsCallSignatureDeclaration()
		if cs.TypeParameters != nil {
			tpNodes = cs.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(cs.Parameters)
		retTypeNode = cs.Type
	case ast.KindMethodSignature:
		ms := decl.AsMethodSignatureDeclaration()
		if ms.TypeParameters != nil {
			tpNodes = ms.TypeParameters.Nodes
		}
		paramNodes = schema.RuntimeParamNodes(ms.Parameters)
		retTypeNode = ms.Type
	}
	// Build callee-scope substitution for resolving declared `DefaultType`s on method type parameters:
	// an inherited generic method (`Base<T>.pair<U = T>`) MUST resolve `T` from the declaring specialized class `ownerTD`,
	// NEVER from the caller's `fb.typeSubst` (which may be empty or shadow `T` in `Sub<T> extends Base<i8>`)!
	calleeBaseSubst := func() map[string]string {
		m := map[string]string{}
		if ownerTD != nil {
			for k, v := range c.classTypeSubst[ownerTD.ID] {
				m[k] = v
			}
		} else if decl.Kind != ast.KindMethodDeclaration {
			for k, v := range fb.typeSubst {
				m[k] = v
			}
		}
		return m
	}
	if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) > 0 {
		out := make([]string, len(ce.TypeArguments.Nodes))
		defaultSubst := calleeBaseSubst()
		for i, ta := range ce.TypeArguments.Nodes {
			out[i] = c.resolveTypeNode(ta, fb.typeSubst, 0)
			if i < len(tpNodes) && tpNodes[i].Name() != nil {
				defaultSubst[tpNodes[i].Name().Text()] = out[i]
			}
		}
		// Fill remaining type parameters from declared DefaultType (`function pair<T, U = i8>(x: T)`)!
		for i := len(out); i < len(tpNodes); i++ {
			tp := tpNodes[i].AsTypeParameterDeclaration()
			defT := "unknown"
			if tp.DefaultType != nil {
				defT = c.resolveTypeNode(tp.DefaultType, defaultSubst, 0)
			} else if i < len(tArgs) {
				defT = c.resolveCheckerType(tArgs[i], chSubst, 0)
			}
			out = append(out, defT)
			if tp.Name() != nil {
				defaultSubst[tp.Name().Text()] = defT
			}
		}
		return out, chSubst
	}
	// Start from TS TypeChecker inferred type arguments, then refine with exact fixed-width HIR types
	// by unifying declared parameter AST type patterns against the actual call argument HIR types!
	out := make([]string, len(tArgs))
	for i, ta := range tArgs {
		out[i] = c.resolveCheckerType(ta, chSubst, 0)
	}
	if len(tpNodes) > 0 {
		if len(out) < len(tpNodes) {
			grown := make([]string, len(tpNodes))
			copy(grown, out)
			out = grown
		}
		tpIdx := map[string]int{}
		for i, tp := range tpNodes {
			if tp.Name() != nil {
				tpIdx[tp.Name().Text()] = i
			}
		}
		inferred := map[string]string{}
		authUnknown := map[string]bool{}
		isAuthUnknownNode := func(n *ast.Node, argT string) bool {
			if argT != "unknown" || n == nil || c.check == nil {
				return false
			}
			ct := c.check.GetTypeAtLocation(n)
			return ct == nil || ct.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0
		}
		if ce.Arguments != nil {
			// Pass 1: unify all non-closure arguments (expanding spread tuples/arrays across paramNodes) so input type params resolve first.
			pIdx := 0
			for _, a := range ce.Arguments.Nodes {
				if pIdx >= len(paramNodes) {
					break
				}
				if a.Kind == ast.KindSpreadElement {
					spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
					if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
						for _, se := range sTuple {
							if pIdx >= len(paramNodes) {
								break
							}
							if pd := paramNodes[pIdx].AsParameterDeclaration(); pd.Type != nil {
								c.unifyTypePattern(pd.Type, se, tpIdx, inferred)
							}
							pIdx++
						}
					} else if sElems := spreadElemTypes(spType); len(sElems) > 0 {
						seUnion := types.CanonicalUnion(sElems)
						for j := pIdx; j < len(paramNodes); j++ {
							if pd := paramNodes[j].AsParameterDeclaration(); pd.Type != nil {
								c.unifyTypePattern(pd.Type, seUnion, tpIdx, inferred)
							}
						}
						pIdx = len(paramNodes)
					}
					continue
				}
				if a.Kind != ast.KindArrowFunction && a.Kind != ast.KindFunctionExpression {
					pd := paramNodes[pIdx].AsParameterDeclaration()
					if pd.Type != nil {
						argT := c.inferExprHirType(a, scope)
						if isAuthUnknownNode(a, argT) {
							c.unifyTypePatternEx(pd.Type, argT, tpIdx, inferred, authUnknown)
						} else {
							c.unifyTypePattern(pd.Type, argT, tpIdx, inferred)
						}
					}
				}
				pIdx++
			}
			// Pass 2: unify closure arguments with unannotated parameters contextually bound from Pass 1 `inferred` types!
			pIdx = 0
			for _, a := range ce.Arguments.Nodes {
				if pIdx >= len(paramNodes) {
					break
				}
				if a.Kind == ast.KindSpreadElement {
					spType := c.inferExprHirType(a.AsSpreadElement().Expression, scope)
					if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(spType)); len(sTuple) > 0 {
						pIdx += len(sTuple)
					} else {
						pIdx = len(paramNodes)
					}
					continue
				}
				if a.Kind == ast.KindArrowFunction || a.Kind == ast.KindFunctionExpression {
					pd := paramNodes[pIdx].AsParameterDeclaration()
					if pd.Type != nil {
						inferredSig := c.inferClosureArgSigWithContext(a, pd.Type, inferred, scope)
						c.unifyTypePattern(pd.Type, inferredSig, tpIdx, inferred)
					}
				}
				pIdx++
			}
		}
		// Pass 3: unify return type annotation against contextual `expectedType` for any unpinned type parameters
		// (e.g. `const a: i8[] = mkArr()` or `const b: Box<i8> = mkBox()`).
		if retTypeNode != nil && expectedType != "" && expectedType != "unknown" {
			retInferred := map[string]string{}
			c.unifyTypePattern(retTypeNode, expectedType, tpIdx, retInferred)
			for name, val := range retInferred {
				if val == "" || val == "unknown" || authUnknown[name] {
					continue
				}
				if prev, hasArg := inferred[name]; !hasArg || prev == "" || prev == "unknown" {
					inferred[name] = val
				}
			}
		}
		for name, idx := range tpIdx {
			if refined, ok := inferred[name]; ok && refined != "" && (refined != "unknown" || authUnknown[name]) {
				out[idx] = refined
			}
		}
		// Apply declared DefaultType for un-inferred type parameters (`function pair<T, U = i8>(x: T): [T, U]`, `Base<T>.pair<U = T>()`)!
		defaultSubst := calleeBaseSubst()
		for i, tp := range tpNodes {
			if tp.Name() == nil {
				continue
			}
			name := tp.Name().Text()
			if _, wasInferred := inferred[name]; !wasInferred {
				if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
					out[i] = c.resolveTypeNode(def, defaultSubst, 0)
				}
			}
			defaultSubst[name] = out[i]
		}
	}
	return out, chSubst
}

func (c *hirCompiler) inferClosureArgSigWithContext(closureNode *ast.Node, paramTypeNode *ast.Node, inferred map[string]string, scope *hirScope) string {
	fb := scope.fn
	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	if closureNode.Kind == ast.KindArrowFunction {
		af := closureNode.AsArrowFunction()
		params = schema.RuntimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	} else {
		fe := closureNode.AsFunctionExpression()
		params = schema.RuntimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	}
	// Merge enclosing typeSubst with already-inferred call type arguments.
	mergedSubst := map[string]string{}
	for k, v := range fb.typeSubst {
		mergedSubst[k] = v
	}
	for k, v := range inferred {
		mergedSubst[k] = v
	}
	var expectedFnParams []*ast.Node
	pt := paramTypeNode
	for pt != nil && pt.Kind == ast.KindParenthesizedType {
		pt = pt.AsParenthesizedTypeNode().Type
	}
	if pt != nil && pt.Kind == ast.KindFunctionType {
		expectedFnParams = schema.RuntimeParamNodes(pt.AsFunctionTypeNode().Parameters)
	}
	inferScope := newHirScope(scope, fb, false)
	pStrs := make([]string, len(params))
	for i, p := range params {
		pd := p.AsParameterDeclaration()
		var pType string
		if pd.Type != nil {
			pType = c.resolveTypeNode(pd.Type, mergedSubst, 0)
		} else if i < len(expectedFnParams) && expectedFnParams[i].AsParameterDeclaration().Type != nil {
			pType = c.resolveTypeNode(expectedFnParams[i].AsParameterDeclaration().Type, mergedSubst, 0)
		} else {
			pType = "unknown"
		}
		pStrs[i] = pType
		if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			inferScope.declare(sym, pd.Name().Text(), pType, true)
		}
	}
	retT := "unknown"
	if retNode != nil {
		retT = c.resolveTypeNode(retNode, mergedSubst, 0)
	} else if bodyNode != nil {
		retT = c.inferBodyReturnHirType(bodyNode, inferScope)
	}
	return types.FormatFnSigType(pStrs, retT)
}


func (c *hirCompiler) lowerDirectFuncCall(ce *ast.CallExpression, sym *ast.Symbol, fnDecl *ast.Node, expectedType string, scope *hirScope, sp schema.Span) *schema.Expr {
	fb := scope.fn
	fd := fnDecl.AsFunctionDeclaration()
	var fnID string
	if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
		strArgs, chSubst := c.extractCallTypeArgsWithExpected(ce, fnDecl, nil, expectedType, scope)
		fnID = c.monomorphizeFunction(sym, fnDecl, nil, strArgs, chSubst)
	} else if hf, ok := c.fnBySym[sym]; ok {
		fnID = hf.ID
	}
	hf := c.fnByID[fnID]
	if hf != nil {
		fb.directCalls[hf.ID] = true
	}
	args := c.lowerCallArgs(ce.Arguments, hf, 0, scope, sp)
	retT := "void"
	name := ""
	if hf != nil {
		retT = c.ensureFunctionReturnType(hf)
		name = hf.Name
	}
	return &schema.Expr{Kind: "call", Type: retT, Name: name, Target: fnID, Args: args, Span: sp}
}


func (c *hirCompiler) isPreludeBuiltin(ident *ast.Node) bool {
	if ident == nil {
		return false
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ident))
	if sym == nil {
		return true
	}
	decl := sym.ValueDeclaration
	if decl == nil && len(sym.Declarations) > 0 {
		decl = sym.Declarations[0]
	}
	if decl == nil {
		return true
	}
	declFile := ast.GetSourceFileOfNode(decl)
	return declFile != nil && prelude.IsPath(declFile.FileName())
}

func (c *hirCompiler) lowerAndCheckCallArgs(argList *ast.NodeList, paramTypes []string, scope *hirScope, sp schema.Span, padUndef bool) []*schema.Expr {
	var args []*schema.Expr
	sf := scope.fn.file
	paramIdx := 0
	sawSpread := false
	if argList != nil {
		for _, a := range argList.Nodes {
			if a.Kind == ast.KindSpreadElement {
				sawSpread = true
				argExpr := c.lowerExpr(a, "", scope)
				if sTuple := types.ParseTupleTypes(types.RemoveNullishUnion(argExpr.Type)); len(sTuple) > 0 {
					for _, se := range sTuple {
						if paramIdx < len(paramTypes) && paramTypes[paramIdx] != "" {
							c.checkScalarCompat(paramTypes[paramIdx], se, sf, a)
						}
						paramIdx++
					}
				} else if sElems := spreadElemTypes(argExpr.Type); len(sElems) > 0 {
					for j := paramIdx; j < len(paramTypes); j++ {
						if paramTypes[j] != "" {
							for _, se := range sElems {
								c.checkScalarCompat(paramTypes[j], se, sf, a)
							}
						}
					}
					paramIdx = len(paramTypes)
				}
				args = append(args, argExpr)
				continue
			}
			pType := ""
			if paramIdx < len(paramTypes) {
				pType = paramTypes[paramIdx]
			}
			argExpr := c.lowerExpr(a, pType, scope)
			if pType != "" {
				c.checkScalarCompat(pType, argExpr.Type, sf, a)
			}
			paramIdx++
			args = append(args, argExpr)
		}
	}
	if padUndef && !sawSpread {
		for i := paramIdx; i < len(paramTypes); i++ {
			args = append(args, &schema.Expr{Kind: "undef", Type: "undefined", Span: sp})
		}
	}
	return args
}

func (c *hirCompiler) lowerCallArgs(argList *ast.NodeList, hf *schema.Function, paramOffset int, scope *hirScope, sp schema.Span) []*schema.Expr {
	var paramTypes []string
	if hf != nil && paramOffset < len(hf.Params) {
		paramTypes = make([]string, len(hf.Params)-paramOffset)
		for i := paramOffset; i < len(hf.Params); i++ {
			paramTypes[i-paramOffset] = hf.Params[i].Type
		}
	}
	return c.lowerAndCheckCallArgs(argList, paramTypes, scope, sp, hf != nil)
}


func (c *hirCompiler) lowerIndirectCall(callee *schema.Expr, argList *ast.NodeList, optional bool, scope *hirScope, sp schema.Span, callNode *ast.Node) *schema.Expr {
	fb := scope.fn
	baseCallee := types.RemoveNullishUnion(callee.Type)
	if optional && (callee.Type == "null" || callee.Type == "undefined" || callee.Type == "null|undefined" || baseCallee == "never") {
		return &schema.Expr{
			Kind: "seq",
			Type: "undefined",
			Args: []*schema.Expr{callee, {Kind: "undef", Type: "undefined", Span: sp}},
			Span: sp,
		}
	}
	sigParams, sigRet, hasSig := types.ParseFnSigType(baseCallee)
	if !hasSig {
		if td := c.typeByID[baseCallee]; td != nil {
			c.ensureTypePopulated(td)
			if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
				sigParams, sigRet, hasSig = cs.ParamTypes, cs.ReturnType, true
			}
		}
	}
	// Instantiate generic function-typed fields/variables/call-signatures (`gcbReq?: <T>(x: T) => T`)
	// at call sites (`p?.gcbReq!<i32>(3)`, `w?.omMaybe?.<i32>(4)`) so HIR carries exact instantiated types!
	if callNode != nil && callNode.Kind == ast.KindCallExpression && c.check != nil {
		if resolvedSig := c.check.GetResolvedSignature(callNode); resolvedSig != nil && resolvedSig.Declaration() != nil {
			decl := resolvedSig.Declaration()
			var tpNodes, paramNodes []*ast.Node
			var retTypeNode *ast.Node
			switch decl.Kind {
			case ast.KindFunctionType:
				ft := decl.AsFunctionTypeNode()
				if ft.TypeParameters != nil {
					tpNodes = ft.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(ft.Parameters)
				retTypeNode = ft.Type
			case ast.KindCallSignature:
				cs := decl.AsCallSignatureDeclaration()
				if cs.TypeParameters != nil {
					tpNodes = cs.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(cs.Parameters)
				retTypeNode = cs.Type
			case ast.KindMethodSignature:
				ms := decl.AsMethodSignatureDeclaration()
				if ms.TypeParameters != nil {
					tpNodes = ms.TypeParameters.Nodes
				}
				paramNodes = schema.RuntimeParamNodes(ms.Parameters)
				retTypeNode = ms.Type
			}
			if len(tpNodes) > 0 {
				var ownerTD *schema.TypeDecl
				ownerID := callee.OwnerType
				if ownerID == "" && callee.Kind == "non_null" && callee.Left != nil {
					ownerID = callee.Left.OwnerType
				}
				if ownerID != "" {
					ownerTD = c.typeByID[ownerID]
				}
				strArgs, _ := c.extractCallTypeArgs(callNode.AsCallExpression(), decl, ownerTD, scope)
				callSubst := map[string]string{}
				for k, v := range fb.typeSubst {
					callSubst[k] = v
				}
				if ownerTD != nil {
					for k, v := range c.classTypeSubst[ownerTD.ID] {
						callSubst[k] = v
					}
				}
				for i, tp := range tpNodes {
					if i < len(strArgs) && tp.Name() != nil && strArgs[i] != "" && strArgs[i] != "unknown" {
						callSubst[tp.Name().Text()] = strArgs[i]
					}
				}
				instParams := make([]string, 0, len(paramNodes))
				for _, p := range paramNodes {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, callSubst, 0)
					}
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = types.AddUndefinedUnion(pt)
					}
					instParams = append(instParams, pt)
				}
				instRet := "void"
				if retTypeNode != nil {
					instRet = c.resolveTypeNode(retTypeNode, callSubst, 0)
				}
				sigParams, sigRet, hasSig = instParams, instRet, true
			}
		}
	}
	var args []*schema.Expr
	argsLowered := false
	retT := c.resolveCheckerType(c.check.GetTypeAtLocation(callNode), fb.checkerSubst, 0)
	if !hasSig {
		if parts := types.SplitUnionTopLevel(baseCallee); len(parts) > 1 {
			var armParams [][]string
			var armRets []string
			allCallable := true
			for _, p := range parts {
				if ps, rt, ok := types.ParseFnSigType(p); ok {
					armParams = append(armParams, ps)
					if rt != "" && rt != "unknown" {
						armRets = append(armRets, rt)
					}
					continue
				}
				if td := c.typeByID[p]; td != nil {
					c.ensureTypePopulated(td)
					if cs := c.findMethod(td, "__call__", "call_sig"); cs != nil {
						armParams = append(armParams, cs.ParamTypes)
						if cs.ReturnType != "" && cs.ReturnType != "unknown" {
							armRets = append(armRets, cs.ReturnType)
						}
						continue
					}
				}
				allCallable = false
				break
			}
			if allCallable && len(armParams) > 0 {
				minP, maxP := len(armParams[0]), len(armParams[0])
				for _, ps := range armParams[1:] {
					if len(ps) < minP {
						minP = len(ps)
					}
					if len(ps) > maxP {
						maxP = len(ps)
					}
				}
				if minP != maxP {
					c.addError("r01-d-scalar-type", "r01-conversions", "types",
						fmt.Sprintf("union callable '%s' has mismatched parameter arity across arms (%d vs %d)", baseCallee, minP, maxP), fb.file, callNode)
					args = c.lowerAndCheckCallArgs(argList, armParams[0], scope, sp, false)
				} else {
					args = c.lowerAndCheckCallArgs(argList, armParams[0], scope, sp, true)
					for ai := 1; ai < len(armParams); ai++ {
						for pi := 0; pi < len(args) && pi < len(armParams[ai]); pi++ {
							if args[pi].Kind != "spread" && armParams[ai][pi] != "" {
								c.checkScalarCompat(armParams[ai][pi], args[pi].Type, fb.file, callNode)
							}
						}
					}
				}
				argsLowered = true
				if len(armRets) > 0 {
					retT = types.CanonicalUnion(armRets)
				}
				hasSig = true
				sigRet = retT
			}
		}
	}
	if !argsLowered {
		args = c.lowerAndCheckCallArgs(argList, sigParams, scope, sp, hasSig)
	}
	if !hasSig && baseCallee != "never" {
		c.addError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("expression of type '%s' is not callable with a static tsfg function signature", callee.Type), fb.file, callNode)
	}
	if hasSig {
		if sigRet != "" {
			retT = sigRet
		} else {
			// Self-recursive unannotated nested function whose return type is still being inferred:
			// keep empty placeholder so inferReturnTypeFromBody ignores self-calls and backpatchSelfCallTypes fills the exact scalar!
			retT = ""
		}
	}
	kind := "call_indirect"
	if optional {
		kind = "opt_call"
		retT = types.AddUndefinedUnion(retT)
	}
	// Track indirect calls for sound kernel effect analysis (unless callee is a direct fn_ref/closure whose effects are already in directCalls).
	if callee.Kind != "fn_ref" && callee.Kind != "closure" {
		fb.effects["indirect_call"] = true
	}
	return &schema.Expr{Kind: kind, Type: retT, Receiver: callee, Args: args, Optional: optional, Span: sp}
}

func (c *hirCompiler) lowerClosureExpr(node *ast.Node, localName string, expectedType string, scope *hirScope) *schema.Expr {
	parentFb := scope.fn
	sf := parentFb.file
	sp := schema.NodeSpan(sf, node)
	parentFb.effects["alloc"] = true
	parentFb.closureSeq++

	clName := localName
	if clName == "" {
		clName = fmt.Sprintf("closure_%d", parentFb.closureSeq-1)
	}
	clID := fmt.Sprintf("closure:%s#%s", parentFb.fn.ID, clName)
	for c.fnByID[clID] != nil {
		c.anonSeq++
		clID = fmt.Sprintf("closure:%s#%s_%d", parentFb.fn.ID, clName, c.anonSeq)
	}

	clOwnerClass := ""
	if node.Kind == ast.KindArrowFunction {
		clOwnerClass = parentFb.ownerClass
	}
	hf := &schema.Function{
		ID:         clID,
		Name:       clName,
		Kind:       "closure",
		ModulePath: sf.FileName(),
		OwnerClass: clOwnerClass,
		ParentFnID: parentFb.fn.ID,
		Span:       sp,
	}

	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	var typeParams []*ast.Node
	switch node.Kind {
	case ast.KindArrowFunction:
		af := node.AsArrowFunction()
		if af.TypeParameters != nil {
			typeParams = af.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	case ast.KindFunctionExpression:
		fe := node.AsFunctionExpression()
		if fe.TypeParameters != nil {
			typeParams = fe.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	case ast.KindFunctionDeclaration:
		fd := node.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			typeParams = fd.TypeParameters.Nodes
		}
		params = schema.RuntimeParamNodes(fd.Parameters)
		retNode = fd.Type
		bodyNode = fd.Body
	}
	if len(typeParams) > 0 {
		c.addError("r01-unsupported-generic-closure", "r01-generics", "lowering",
			"generic closures and nested generic functions are unsupported in tsfg because closures require a single concrete monomorphic ABI; hoist to a top-level generic function or class method", sf, node)
		return &schema.Expr{Kind: "undef", Type: "undefined", Span: sp}
	}

	expParams, expRet, hasExpSig := types.ParseFnSigType(types.RemoveNullishUnion(expectedType))
	sig := c.check.GetSignatureFromDeclaration(node)
	for i, p := range params {
		pd := p.AsParameterDeclaration()
		if pd.DotDotDotToken != nil {
			c.addError("r01-unsupported-rest", "r01-parameters", "types",
				"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
		}
		var pt string
		if pd.Type != nil {
			pt = c.resolveTypeNode(pd.Type, parentFb.typeSubst, 0)
		} else if hasExpSig && i < len(expParams) && expParams[i] != "" && expParams[i] != "unknown" {
			pt = expParams[i]
		} else {
			pt = c.resolveParamOrVarType(pd.Type, pd.Initializer, p, parentFb.typeSubst, parentFb.checkerSubst)
			if pt == "unknown" && sig != nil && i < len(sig.Parameters()) {
				pt = c.resolveCheckerType(c.check.GetTypeOfSymbol(sig.Parameters()[i]), parentFb.checkerSubst, 0)
			}
		}
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = types.AddUndefinedUnion(pt)
		}
		hf.Params = append(hf.Params, schema.Param{
			Name:     paramNameAt(pd, i),
			Type:     pt,
			Optional: pd.QuestionToken != nil || pd.Initializer != nil,
			Span:     schema.NodeSpan(sf, p),
		})
	}
	explicitRet := false
	if retNode != nil {
		hf.ReturnType = c.resolveTypeNode(retNode, parentFb.typeSubst, 0)
		explicitRet = true
	} else if hasExpSig && expRet != "" && expRet != "unknown" {
		hf.ReturnType = expRet
		explicitRet = true
	} else {
		hf.ReturnType = "" // infer exact fixed-width return type from lowered body (NEVER erase i32/i8 to f64!)
	}

	c.fnByID[clID] = hf
	c.functions = append(c.functions, hf)

	clFb := c.newFnBuild(hf, parentFb, sf, parentFb.typeSubst, parentFb.checkerSubst)
	if c.fnNeedsEnv[node] {
		hf.NeedsEnv = true
	}
	if node.ModifierFlags()&ast.ModifierFlagsAsync != 0 {
		clFb.effects["await"] = true
	}
	clScope := newHirScope(scope, clFb, false)
	if node.Kind == ast.KindFunctionExpression && node.AsFunctionExpression().Name() != nil {
		if feSym := c.resolveSymbol(c.check.GetSymbolAtLocation(node.AsFunctionExpression().Name())); feSym != nil {
			c.fnExprBySym[feSym] = hf
			defer delete(c.fnExprBySym, feSym)
		}
	}
	hf.Body = append(hf.Body, c.bindFunctionParams(params, 0, hf, clScope, sf)...)
	prevActive := c.activeScope
	c.activeScope = clScope
	defer func() { c.activeScope = prevActive }()

	c.loweringFn[hf.ID] = true
	defer delete(c.loweringFn, hf.ID)

	if bodyNode != nil {
		if bodyNode.Kind == ast.KindBlock {
			preRet := ""
			if !explicitRet {
				preRet = c.preInferBodyReturnType(bodyNode, clScope)
				if preRet != "" {
					c.preInferredRet[hf.ID] = preRet
					defer delete(c.preInferredRet, hf.ID)
				}
			}
			hf.Body = append(hf.Body, c.lowerBlockStmts(bodyNode.AsBlock().Statements.Nodes, clScope)...)
			if !explicitRet {
				hf.ReturnType = inferReturnTypeFromBody(hf.Body)
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, preRet, hf.ReturnType, sf, node)
			}
		} else {
			retHint := hf.ReturnType
			if retHint == "void" {
				retHint = ""
			}
			ex := c.lowerExpr(bodyNode, retHint, clScope)
			if explicitRet && hf.ReturnType != "void" {
				c.checkScalarCompat(hf.ReturnType, ex.Type, sf, bodyNode)
			} else if !explicitRet {
				hf.ReturnType = ex.Type
				c.backpatchAndValidateSelfCalls(hf.Body, hf.ID, "", hf.ReturnType, sf, node)
			}
			hf.Body = append(hf.Body, schema.Stmt{Kind: "return", Expr: ex, Span: ex.Span})
		}
	} else if hf.ReturnType == "" {
		hf.ReturnType = "void"
	}
	c.finishFnBuild(clFb)
	parentFb.directCalls[clID] = true

	// Propagate closure effects into parent's transitive tracking if invoked, and link captured env!
	return &schema.Expr{
		Kind:   "closure",
		Type:   fnSignatureType(hf),
		Name:   clName,
		Target: clID,
		Span:   sp,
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

