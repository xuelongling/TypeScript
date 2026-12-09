// SPDX-License-Identifier: Apache-2.0
// Literal tag extraction and intervening-call mutation analysis for control-flow narrowing.
package hir

import (
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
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
