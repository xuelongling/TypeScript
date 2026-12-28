// SPDX-License-Identifier: Apache-2.0
// Pure HIR AST traversal and TypeScript AST span/property helpers shared across tsfg packages.
package schema

import (
	"fmt"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/scanner"
)

// AssignRHS returns the right-hand side value expression of an assignment or elem_set expression.
func AssignRHS(e *Expr) *Expr {
	if e == nil {
		return nil
	}
	if e.Right != nil {
		return e.Right
	}
	if e.Kind == "elem_set" && len(e.Args) > 0 {
		return e.Args[len(e.Args)-1]
	}
	return nil
}

// FindFieldIndex returns the field index on td matching name, or -1 if absent.
func FindFieldIndex(td *TypeDecl, name string) int {
	if td == nil {
		return -1
	}
	for _, f := range td.Fields {
		if f.Name == name {
			return f.Index
		}
	}
	return -1
}

// WalkExpr visits e and all nested expressions in pre-order.
func WalkExpr(e *Expr, fn func(*Expr)) {
	if e == nil || fn == nil {
		return
	}
	fn(e)
	WalkExpr(e.Left, fn)
	WalkExpr(e.Right, fn)
	WalkExpr(e.Cond, fn)
	WalkExpr(e.Then, fn)
	WalkExpr(e.Else, fn)
	WalkExpr(e.Receiver, fn)
	for _, a := range e.Args {
		WalkExpr(a, fn)
	}
	for _, p := range e.Props {
		WalkExpr(p.Value, fn)
	}
}

// WalkStmts visits all statements and expressions in stmts recursively without copying statement nodes.
func WalkStmts(stmts []Stmt, onStmt func(*Stmt), onExpr func(*Expr)) {
	for i := range stmts {
		walkStmt(&stmts[i], onStmt, onExpr)
	}
}

func walkStmt(st *Stmt, onStmt func(*Stmt), onExpr func(*Expr)) {
	if st == nil {
		return
	}
	if onStmt != nil {
		onStmt(st)
	}
	if onExpr != nil {
		WalkExpr(st.Expr, onExpr)
		WalkExpr(st.Cond, onExpr)
		WalkExpr(st.Update, onExpr)
	}
	if st.Init != nil {
		walkStmt(st.Init, onStmt, onExpr)
	}
	WalkStmts(st.Then, onStmt, onExpr)
	WalkStmts(st.Else, onStmt, onExpr)
	WalkStmts(st.Body, onStmt, onExpr)
	WalkStmts(st.CatchBody, onStmt, onExpr)
	WalkStmts(st.Finally, onStmt, onExpr)
	for ci := range st.Cases {
		if onExpr != nil {
			WalkExpr(st.Cases[ci].Test, onExpr)
		}
		WalkStmts(st.Cases[ci].Body, onStmt, onExpr)
	}
}

// StmtsContainsMatchingBreak reports whether stmts contains a break targeting targetLabel or unlabeled.
func StmtsContainsMatchingBreak(stmts []Stmt, targetLabel string, matchUnlabeled bool) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "break":
			if st.Label == "" && matchUnlabeled {
				return true
			}
			if targetLabel != "" && st.Label == targetLabel {
				return true
			}
		case "if":
			if StmtsContainsMatchingBreak(st.Then, targetLabel, matchUnlabeled) || StmtsContainsMatchingBreak(st.Else, targetLabel, matchUnlabeled) {
				return true
			}
		case "block", "labeled", "scratch_scope":
			if StmtsContainsMatchingBreak(st.Body, targetLabel, matchUnlabeled) {
				return true
			}
		case "try":
			if StmtsContainsMatchingBreak(st.Body, targetLabel, matchUnlabeled) ||
				StmtsContainsMatchingBreak(st.CatchBody, targetLabel, matchUnlabeled) ||
				StmtsContainsMatchingBreak(st.Finally, targetLabel, matchUnlabeled) {
				return true
			}
		case "for", "while", "do_while", "for_of":
			if targetLabel != "" && StmtsContainsMatchingBreak(st.Body, targetLabel, false) {
				return true
			}
		case "switch":
			if targetLabel != "" {
				for ci := range st.Cases {
					if StmtsContainsMatchingBreak(st.Cases[ci].Body, targetLabel, false) {
						return true
					}
				}
			}
		}
	}
	return false
}

// IsSymbolDisposeComputedName reports whether node is the computed property name `[Symbol.dispose]`.
func IsSymbolDisposeComputedName(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindComputedPropertyName {
		return false
	}
	expr := node.AsComputedPropertyName().Expression
	if expr == nil || expr.Kind != ast.KindPropertyAccessExpression {
		return false
	}
	pa := expr.AsPropertyAccessExpression()
	return pa.Expression != nil && pa.Expression.Kind == ast.KindIdentifier && pa.Expression.Text() == "Symbol" &&
		pa.Name() != nil && pa.Name().Text() == "dispose"
}

// SafePropNameText extracts a property name string from an AST property name node.
func SafePropNameText(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindPrivateIdentifier:
		return node.Text(), true
	case ast.KindComputedPropertyName:
		if IsSymbolDisposeComputedName(node) {
			return "__symbol_dispose", true
		}
		cpn := node.AsComputedPropertyName()
		if cpn.Expression != nil && (cpn.Expression.Kind == ast.KindStringLiteral || cpn.Expression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
			return cpn.Expression.Text(), false
		}
		return "", false
	default:
		return "", false
	}
}

// TrimmedNodeText returns the trivia-skipped trimmed source text of node within sf.
func TrimmedNodeText(sf *ast.SourceFile, node *ast.Node) string {
	if sf == nil || node == nil {
		return ""
	}
	text := sf.Text()
	start := scanner.SkipTrivia(text, node.Pos())
	end := node.End()
	if start < 0 {
		start = 0
	}
	if end > len(text) {
		end = len(text)
	}
	if start >= end {
		return ""
	}
	return strings.TrimSpace(text[start:end])
}

// NodeSpan computes the UTF-16 HIR Span for an AST node.
func NodeSpan(file *ast.SourceFile, node *ast.Node) Span {
	if node == nil {
		return Span{}
	}
	if nodeSF := ast.GetSourceFileOfNode(node); nodeSF != nil && (file == nil || nodeSF != file) {
		file = nodeSF
	}
	if file == nil {
		return Span{}
	}
	text := file.Text()
	startPos := node.Pos()
	if startPos < 0 {
		startPos = 0
	}
	if startPos > len(text) {
		startPos = len(text)
	}
	startByte := scanner.SkipTrivia(text, startPos)
	endByte := node.End()
	if endByte < startByte {
		endByte = startByte
	}
	if endByte > len(text) {
		endByte = len(text)
	}
	if startByte > endByte {
		startByte = endByte
	}
	pm := file.GetPositionMap()
	startU16 := pm.UTF8ToUTF16(startByte)
	endU16 := pm.UTF8ToUTF16(endByte)
	sl, sc := scanner.GetECMALineAndUTF16CharacterOfPosition(file, startByte)
	el, ec := scanner.GetECMALineAndUTF16CharacterOfPosition(file, endByte)
	return Span{
		File:      file.FileName(),
		Start:     startU16,
		End:       endU16,
		StartLine: sl,
		StartCol:  int(sc),
		EndLine:   el,
		EndCol:    int(ec),
	}
}

// MakeDiag creates a structured error Diagnostic anchored at node.
func MakeDiag(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node, upstreamCode int32) Diagnostic {
	return Diagnostic{
		Code:         code,
		RuleID:       ruleID,
		Phase:        phase,
		Severity:     "error",
		Message:      msg,
		Span:         NodeSpan(file, node),
		UpstreamCode: upstreamCode,
	}
}

// EntityNameText renders an AST Identifier or QualifiedName as dot-separated text.
func EntityNameText(n *ast.Node) string {
	if n == nil {
		return ""
	}
	switch n.Kind {
	case ast.KindIdentifier:
		return n.Text()
	case ast.KindQualifiedName:
		qn := n.AsQualifiedName()
		return EntityNameText(qn.Left) + "." + EntityNameText(qn.Right)
	case ast.KindPropertyAccessExpression:
		pa := n.AsPropertyAccessExpression()
		return EntityNameText(pa.Expression) + "." + pa.Name().Text()
	default:
		return ""
	}
}

// HasStaticModifier reports whether node carries a `static` modifier.
func HasStaticModifier(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return node.ModifierFlags()&ast.ModifierFlagsStatic != 0
}

// HasReadonlyModifier reports whether node carries a `readonly` modifier.
func HasReadonlyModifier(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return node.ModifierFlags()&ast.ModifierFlagsReadonly != 0
}

// HasDefaultModifier reports whether node carries a `default` modifier.
func HasDefaultModifier(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return node.ModifierFlags()&ast.ModifierFlagsDefault != 0
}

// IsAmbientNode reports whether node is declared ambient (`declare` or inside a `.d.ts` file).
func IsAmbientNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if sf := ast.GetSourceFileOfNode(node); sf != nil && strings.HasSuffix(strings.ToLower(sf.FileName()), ".d.ts") {
		return true
	}
	for cur := node; cur != nil; cur = cur.Parent {
		if cur.ModifierFlags()&ast.ModifierFlagsAmbient != 0 {
			return true
		}
	}
	return false
}

// ClassMemberKey returns a class-scoped key for `#private` members or the raw name for public/protected members.
func ClassMemberKey(declClass *ast.Node, rawName string) string {
	if !strings.HasPrefix(rawName, "#") || declClass == nil {
		return rawName
	}
	sf := ast.GetSourceFileOfNode(declClass)
	if sf == nil {
		return rawName
	}
	return fmt.Sprintf("%s@%s:%d", rawName, sf.FileName(), declClass.Pos())
}

// IsThisParamNode reports whether p is a TypeScript `this: T` fake parameter declaration.
func IsThisParamNode(p *ast.Node) bool {
	if p == nil || p.Kind != ast.KindParameter {
		return false
	}
	pd := p.AsParameterDeclaration()
	return pd.Name() != nil && (pd.Name().Kind == ast.KindThisKeyword || (pd.Name().Kind == ast.KindIdentifier && pd.Name().Text() == "this"))
}

// FilterThisParamNodes removes leading/embedded `this` parameter declarations from a parameter list.
func FilterThisParamNodes(nodes []*ast.Node) []*ast.Node {
	if len(nodes) == 0 {
		return nil
	}
	hasThis := false
	for _, p := range nodes {
		if IsThisParamNode(p) {
			hasThis = true
			break
		}
	}
	if !hasThis {
		return nodes
	}
	out := make([]*ast.Node, 0, len(nodes)-1)
	for _, p := range nodes {
		if !IsThisParamNode(p) {
			out = append(out, p)
		}
	}
	return out
}

// RuntimeParamNodes returns the runtime parameters of pl with `this` parameter removed.
func RuntimeParamNodes(pl *ast.NodeList) []*ast.Node {
	if pl == nil {
		return nil
	}
	return FilterThisParamNodes(pl.Nodes)
}

// TokenToOpStr maps a TypeScript operator token kind to its canonical operator string.
func TokenToOpStr(k ast.Kind) string {
	switch k {
	case ast.KindPlusToken:
		return "+"
	case ast.KindMinusToken:
		return "-"
	case ast.KindAsteriskToken:
		return "*"
	case ast.KindAsteriskAsteriskToken:
		return "**"
	case ast.KindSlashToken:
		return "/"
	case ast.KindPercentToken:
		return "%"
	case ast.KindAmpersandToken:
		return "&"
	case ast.KindBarToken:
		return "|"
	case ast.KindCaretToken:
		return "^"
	case ast.KindTildeToken:
		return "~"
	case ast.KindExclamationToken:
		return "!"
	case ast.KindLessThanLessThanToken:
		return "<<"
	case ast.KindGreaterThanGreaterThanToken:
		return ">>"
	case ast.KindGreaterThanGreaterThanGreaterThanToken:
		return ">>>"
	case ast.KindLessThanToken:
		return "<"
	case ast.KindLessThanEqualsToken:
		return "<="
	case ast.KindGreaterThanToken:
		return ">"
	case ast.KindGreaterThanEqualsToken:
		return ">="
	case ast.KindEqualsEqualsEqualsToken:
		return "==="
	case ast.KindExclamationEqualsEqualsToken:
		return "!=="
	case ast.KindAmpersandAmpersandToken:
		return "&&"
	case ast.KindBarBarToken:
		return "||"
	case ast.KindQuestionQuestionToken:
		return "??"
	case ast.KindInstanceOfKeyword:
		return "instanceof"
	case ast.KindEqualsToken:
		return "="
	case ast.KindPlusEqualsToken:
		return "+="
	case ast.KindMinusEqualsToken:
		return "-="
	case ast.KindAsteriskEqualsToken:
		return "*="
	case ast.KindAsteriskAsteriskEqualsToken:
		return "**="
	case ast.KindSlashEqualsToken:
		return "/="
	case ast.KindPercentEqualsToken:
		return "%="
	case ast.KindAmpersandEqualsToken:
		return "&="
	case ast.KindBarEqualsToken:
		return "|="
	case ast.KindCaretEqualsToken:
		return "^="
	case ast.KindLessThanLessThanEqualsToken:
		return "<<="
	case ast.KindGreaterThanGreaterThanEqualsToken:
		return ">>="
	case ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
		return ">>>="
	case ast.KindAmpersandAmpersandEqualsToken:
		return "&&="
	case ast.KindBarBarEqualsToken:
		return "||="
	case ast.KindQuestionQuestionEqualsToken:
		return "??="
	}
	return k.String()
}

// IsAssignOp reports whether op is an assignment operator (`=`, `+=`, etc.).
func IsAssignOp(op string) bool {
	switch op {
	case "=", "+=", "-=", "*=", "**=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", ">>>=", "&&=", "||=", "??=":
		return true
	}
	return false
}

// UnwrapNumericLiteralNode unwraps parentheses and unary +/- around a numeric literal AST node.
func UnwrapNumericLiteralNode(n *ast.Node) (*ast.Node, bool, bool) {
	negated := false
	cur := n
	for cur != nil {
		switch cur.Kind {
		case ast.KindParenthesizedExpression:
			cur = cur.AsParenthesizedExpression().Expression
		case ast.KindPrefixUnaryExpression:
			pue := cur.AsPrefixUnaryExpression()
			if pue.Operator == ast.KindMinusToken {
				negated = !negated
				cur = pue.Operand
			} else if pue.Operator == ast.KindPlusToken {
				cur = pue.Operand
			} else {
				return nil, false, false
			}
		case ast.KindNumericLiteral:
			return cur, negated, true
		default:
			return nil, false, false
		}
	}
	return nil, false, false
}

// IsNumericLiteralNode reports whether n is a numeric literal (possibly parenthesized or signed).
func IsNumericLiteralNode(n *ast.Node) bool {
	_, _, ok := UnwrapNumericLiteralNode(n)
	return ok
}

// IsNumericLiteralExprNode reports whether n is a numeric literal or ternary of numeric literals.
func IsNumericLiteralExprNode(n *ast.Node) bool {
	if n == nil {
		return false
	}
	for n != nil && n.Kind == ast.KindParenthesizedExpression {
		n = n.AsParenthesizedExpression().Expression
	}
	if n == nil {
		return false
	}
	if IsNumericLiteralNode(n) {
		return true
	}
	if n.Kind == ast.KindConditionalExpression {
		ce := n.AsConditionalExpression()
		return IsNumericLiteralExprNode(ce.WhenTrue) && IsNumericLiteralExprNode(ce.WhenFalse)
	}
	return false
}
