// SPDX-License-Identifier: Apache-2.0
// LSP hover, go-to-definition, document symbols, signature help, and find-references.
package lsp

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	tsfgtypes "github.com/microsoft/typescript-go/internal/tsfg/types"
)

// findNodeStrictlyAtPosition descends only into children whose exclusive range strictly covers `pos`
// (`pos >= ch.Pos() && pos < ch.End()`), preventing delimiter offsets (`]`, `)`, `!`) on
// ElementAccessExpression / CallExpression / ParenthesizedExpression from descending into the last inner child.
func findNodeStrictlyAtPosition(sf *ast.SourceFile, pos int) *ast.Node {
	var best *ast.Node
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if pos < n.Pos() || pos >= n.End() {
			return
		}
		best = n
		n.ForEachChild(func(ch *ast.Node) bool {
			if pos >= ch.Pos() && pos < ch.End() {
				walk(ch)
			}
			return false
		})
	}
	walk(sf.AsNode())
	return best
}

func resolveCanonicalSymbol(check *checker.Checker, node *ast.Node) *ast.Symbol {
	if node == nil {
		return nil
	}
	sym := check.GetSymbolAtLocation(node)
	if sym == nil && node.Parent != nil {
		sym = check.GetSymbolAtLocation(node.Parent)
	}
	if sym == nil {
		return nil
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := check.GetAliasedSymbol(sym); aliased != nil {
			return aliased
		}
	}
	return sym
}

func lspHover(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, line, character int) *Hover {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := tsfghir.FindNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindSourceFile || node.Kind == ast.KindEndOfFile {
		return nil
	}
	if node.Kind == ast.KindThisKeyword && tsfghir.IsDisallowedThisNode(node) {
		r := lspRangeFromNode(sf, node)
		return &Hover{
			Contents: "```ts\nthis: unknown\n```",
			Range:    &r,
		}
	}
	sym := resolveCanonicalSymbol(check, node)
	t := check.GetTypeAtLocation(node)
	if sym == nil && t == nil {
		return nil
	}

	var detail string
	if sym != nil {
		decl := sym.ValueDeclaration
		if decl == nil || decl.Kind == ast.KindSetAccessor {
			for _, d := range sym.Declarations {
				if d.Kind == ast.KindGetAccessor || d.Kind == ast.KindPropertyDeclaration || d.Kind == ast.KindPropertySignature {
					decl = d
					break
				}
			}
		}
		if decl == nil && len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		prefix := ""
		if decl != nil {
			var tags []string
			if lspHasDec(check, decl, "component", "tsfgComponent") {
				tags = append(tags, "@component")
			}
			if lspHasDec(check, decl, "value", "tsfgValue") {
				tags = append(tags, "@value")
			}
			if lspHasDec(check, decl, "system") {
				tags = append(tags, "@system")
			}
			if lspHasDec(check, decl, "gpu_kernel") {
				tags = append(tags, "@gpu_kernel")
			}
			if lspHasDec(check, decl, "abi") {
				tags = append(tags, "@abi")
			}
			if lspHasDec(check, decl, "no_alloc") {
				tags = append(tags, "@no_alloc")
			}
			if lspHasDec(check, decl, "no_gc") {
				tags = append(tags, "@no_gc")
			}
			if lspHasDec(check, decl, "no_host_io") {
				tags = append(tags, "@no_host_io")
			}
			if lspHasDec(check, decl, "must_use") {
				tags = append(tags, "@must_use")
			}
			if lspHasDec(check, decl, "interpreted") {
				tags = append(tags, "@interpreted")
			}
			if len(tags) > 0 {
				prefix = strings.Join(tags, " ") + " "
			}
		}
		name := lspCleanSymbolName(sym, decl, node)
		var typeStr string
		if node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression && node.Parent.AsPropertyAccessExpression().Name() == node {
			paNode := node.Parent
			typeStr = lspFormatMemberTypeWithReceiver(hir, check, paNode.AsPropertyAccessExpression().Expression, decl, t)
			// Respect DeepReadonly / Readonly mapped views on property accesses (e.g. `d.inner`, `if (d instanceof SubOuter) { d.subInner }`).
			if hir != nil {
				if hirPropT := hir.LspInferExprType(sf, paNode); hirPropT != "" && hirPropT != "unknown" {
					hasROView := false
					for _, arm := range tsfgtypes.SplitUnionTopLevel(tsfgtypes.RemoveNullishUnion(hirPropT)) {
						if strings.HasPrefix(arm, "ro:") || hir.ReadonlyViewBase(arm) != "" {
							hasROView = true
							break
						}
						if (strings.HasPrefix(arm, "ReadonlyArray<") || strings.HasPrefix(arm, "ReadonlyMap<") || strings.HasPrefix(arm, "ReadonlySet<")) && !strings.Contains(typeStr, "Readonly") {
							hasROView = true
							break
						}
					}
					if hasROView {
						typeStr = lspDisplayHirType(hir, hirPropT)
					}
				}
			}
			// Respect CFA narrowing on property accesses (e.g. `if (typeof b.f === "number") { b.f }`, `if (b.x instanceof Derived)`, `if (w.rb instanceof D)`).
			paT := check.GetTypeAtLocation(paNode)
			rawMemberT := check.GetTypeOfSymbolAtLocation(sym, paNode.AsPropertyAccessExpression().Expression)
			rawNarrowable := rawMemberT != nil && (rawMemberT.IsUnion() || rawMemberT.Flags()&checker.TypeFlagsUnknown != 0 ||
				(rawMemberT.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference|checker.ObjectFlagsAnonymous|checker.ObjectFlagsMapped) != 0 &&
					rawMemberT.Flags()&checker.TypeFlagsNumberLike == 0))
			if paT != nil && rawMemberT != nil && paT != rawMemberT && rawNarrowable {
				appliedNarrow := false
				if hir != nil {
					if narrowedProp := hir.LspInferExprType(sf, paNode); narrowedProp != "" && narrowedProp != "unknown" {
						typeStr = lspDisplayHirType(hir, narrowedProp)
						appliedNarrow = true
					}
				}
				if !appliedNarrow {
					if rawMemberT.Flags()&checker.TypeFlagsUnknown != 0 && paT.Flags()&checker.TypeFlagsUnknown == 0 {
						typeStr = lspFormatType(check, paT)
					} else if paT.Flags()&checker.TypeFlagsNumberLike == 0 {
						typeStr = lspFormatType(check, paT)
					}
				}
			}
		} else {
			typeStr = lspFormatDeclOrCheckerType(hir, check, decl, t)
			// Respect CFA narrowing at usage sites (params, locals, destructured bindings)
			// while preserving declared fixed-width scalar names (`i8`..`u64`, `f16`/`f32`, `bool`).
			if decl != nil && t != nil && node != decl && node != decl.Name() &&
				(decl.Kind == ast.KindParameter || decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindBindingElement) {
				declT := check.GetTypeOfSymbolAtLocation(sym, decl)
				declNarrowable := declT != nil && (declT.IsUnion() || declT.Flags()&checker.TypeFlagsUnknown != 0 ||
					(declT.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference|checker.ObjectFlagsAnonymous|checker.ObjectFlagsMapped) != 0 &&
						declT.Flags()&checker.TypeFlagsNumberLike == 0))
				if declT != nil && t != declT && declNarrowable {
					appliedNarrow := false
					if hir != nil {
						if narrowed := hir.LspInferExprType(sf, node); narrowed != "" && narrowed != "unknown" {
							typeStr = lspDisplayHirType(hir, narrowed)
							appliedNarrow = true
						}
					}
					if !appliedNarrow {
						if declT.Flags()&checker.TypeFlagsUnknown != 0 && t.Flags()&checker.TypeFlagsUnknown == 0 {
							typeStr = lspFormatType(check, t)
						} else if t.Flags()&checker.TypeFlagsNumberLike == 0 {
							typeStr = lspFormatType(check, t)
						}
					}
				}
			}
		}
		switch {
		case decl != nil && decl.Kind == ast.KindFunctionDeclaration:
			detail = fmt.Sprintf("%sfunction %s: %s", prefix, name, typeStr)
		case decl != nil && decl.Kind == ast.KindClassDeclaration:
			detail = fmt.Sprintf("%sclass %s", prefix, name)
		case decl != nil && decl.Kind == ast.KindInterfaceDeclaration:
			detail = fmt.Sprintf("interface %s", name)
		case decl != nil && decl.Kind == ast.KindEnumDeclaration:
			detail = fmt.Sprintf("enum %s", name)
		case decl != nil && decl.Kind == ast.KindEnumMember:
			detail = fmt.Sprintf("(enum member) %s: %s", name, tsfghir.EnumMemberBackingType(hir, check, decl))
		case decl != nil && decl.Kind == ast.KindTypeAliasDeclaration:
			if prelude.ScalarTypes[name] {
				detail = fmt.Sprintf("type %s (tsfg fixed-width scalar)", name)
			} else if tad := decl.AsTypeAliasDeclaration(); tad.Type != nil {
				aliasSF := ast.GetSourceFileOfNode(decl)
				detail = fmt.Sprintf("type %s = %s", name, schema.TrimmedNodeText(aliasSF, tad.Type))
			} else {
				detail = fmt.Sprintf("type %s", name)
			}
		case decl != nil && decl.Kind == ast.KindMethodDeclaration:
			detail = fmt.Sprintf("%s(method) %s: %s", prefix, name, typeStr)
		case decl != nil && (decl.Kind == ast.KindPropertyDeclaration || decl.Kind == ast.KindGetAccessor):
			detail = fmt.Sprintf("(property) %s: %s", name, typeStr)
		case decl != nil && decl.Kind == ast.KindParameter:
			detail = fmt.Sprintf("(parameter) %s: %s", name, typeStr)
		default:
			if typeStr != "" {
				detail = fmt.Sprintf("%s%s: %s", prefix, name, typeStr)
			} else {
				detail = prefix + name
			}
		}
	} else if t != nil {
		if ast.IsPunctuationKind(node.Kind) {
			return nil
		}
		detail = lspFormatType(check, t)
	}

	effectSummary := ""
	tierSummary := ""
	if sym != nil {
		decl := sym.ValueDeclaration
		if decl == nil && len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		if decl != nil && (decl.Kind == ast.KindFunctionDeclaration || decl.Kind == ast.KindMethodDeclaration) {
			if hir != nil {
				if sum, ok := hir.LspFunctionEffectSummary(decl); ok && sum != "" {
					effectSummary = sum
				}
			}
			if hasInterp, allowHot, reason := tsfghir.ExtractInterpretedOptions(check, decl); hasInterp {
				parts := []string{"vm (@interpreted)"}
				if allowHot {
					parts = append(parts, "allowInHotLoop: true")
				}
				if reason != "" {
					parts = append(parts, fmt.Sprintf("reason: %q", reason))
				}
				tierSummary = strings.Join(parts, "; ")
			}
		}
	}

	contents := "```ts\n" + detail + "\n```"
	if effectSummary != "" {
		contents += "\n\nEffects: " + effectSummary
	}
	if tierSummary != "" {
		contents += "\n\nTier: " + tierSummary
	}
	r := lspRangeFromNode(sf, node)
	return &Hover{
		Contents: contents,
		Range:    &r,
	}
}

func lspDefinition(check *checker.Checker, sf *ast.SourceFile, line, character int) *Location {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := tsfghir.FindNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindThisKeyword && tsfghir.IsDisallowedThisNode(node) {
		return nil
	}
	sym := resolveCanonicalSymbol(check, node)
	if sym == nil {
		return nil
	}
	decl := sym.ValueDeclaration
	if decl == nil && len(sym.Declarations) > 0 {
		decl = sym.Declarations[0]
	}
	if decl == nil {
		return nil
	}
	declFile := ast.GetSourceFileOfNode(decl)
	if declFile == nil {
		return nil
	}
	nameNode := decl
	if decl.Name() != nil {
		nameNode = decl.Name()
	}
	return &Location{
		File:  declFile.FileName(),
		Range: lspRangeFromNode(declFile, nameNode),
	}
}

func lspDocumentSymbols(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile) []DocumentSymbol {
	if sf.Statements == nil {
		return nil
	}
	var collectStmts func(stmts []*ast.Node) []DocumentSymbol
	collectStmts = func(stmts []*ast.Node) []DocumentSymbol {
		var out []DocumentSymbol
		for _, stmt := range stmts {
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				md := stmt.AsModuleDeclaration()
				if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
					sym := DocumentSymbol{
						Name:           md.Name().Text(),
						Detail:         "namespace",
						Kind:           3, // Namespace
						Range:          lspRangeFromNode(sf, stmt),
						SelectionRange: lspRangeFromNode(sf, md.Name()),
					}
					if md.Body != nil {
						if md.Body.Kind == ast.KindModuleBlock && md.Body.AsModuleBlock().Statements != nil {
							sym.Children = collectStmts(md.Body.AsModuleBlock().Statements.Nodes)
						} else if md.Body.Kind == ast.KindModuleDeclaration {
							sym.Children = collectStmts([]*ast.Node{md.Body})
						}
					}
					out = append(out, sym)
				}
			case ast.KindTypeAliasDeclaration:
				td := stmt.AsTypeAliasDeclaration()
				if td.Name() != nil {
					out = append(out, DocumentSymbol{
						Name:           td.Name().Text(),
						Detail:         "type",
						Kind:           26, // TypeParameter / Type alias
						Range:          lspRangeFromNode(sf, stmt),
						SelectionRange: lspRangeFromNode(sf, td.Name()),
					})
				}
			case ast.KindClassDeclaration:
				cd := stmt.AsClassDeclaration()
				clsName := "default"
				selNode := stmt
				if cd.Name() != nil {
					clsName = cd.Name().Text()
					selNode = cd.Name()
				} else if !schema.HasDefaultModifier(stmt) {
					continue
				}
				sym := DocumentSymbol{
					Name:           clsName,
					Detail:         "class",
					Kind:           5, // Class
					Range:          lspRangeFromNode(sf, stmt),
					SelectionRange: lspRangeFromNode(sf, selNode),
				}
				if cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						switch m.Kind {
						case ast.KindMethodDeclaration:
							md := m.AsMethodDeclaration()
							if md.Name() != nil {
								sym.Children = append(sym.Children, DocumentSymbol{
									Name:           lspPropNameText(md.Name()),
									Kind:           6, // Method
									Range:          lspRangeFromNode(sf, m),
									SelectionRange: lspRangeFromNode(sf, md.Name()),
								})
							}
						case ast.KindPropertyDeclaration:
							pd := m.AsPropertyDeclaration()
							if pd.Name() != nil {
								sym.Children = append(sym.Children, DocumentSymbol{
									Name:           lspPropNameText(pd.Name()),
									Kind:           7, // Property
									Range:          lspRangeFromNode(sf, m),
									SelectionRange: lspRangeFromNode(sf, pd.Name()),
								})
							}
						case ast.KindGetAccessor:
							ga := m.AsGetAccessorDeclaration()
							if ga.Name() != nil {
								sym.Children = append(sym.Children, DocumentSymbol{
									Name:           lspPropNameText(ga.Name()),
									Detail:         "get",
									Kind:           7, // Property
									Range:          lspRangeFromNode(sf, m),
									SelectionRange: lspRangeFromNode(sf, ga.Name()),
								})
							}
						case ast.KindSetAccessor:
							sa := m.AsSetAccessorDeclaration()
							if sa.Name() != nil {
								sym.Children = append(sym.Children, DocumentSymbol{
									Name:           lspPropNameText(sa.Name()),
									Detail:         "set",
									Kind:           7, // Property
									Range:          lspRangeFromNode(sf, m),
									SelectionRange: lspRangeFromNode(sf, sa.Name()),
								})
							}
						case ast.KindConstructor:
							sym.Children = append(sym.Children, DocumentSymbol{
								Name:           "constructor",
								Kind:           9, // Constructor
								Range:          lspRangeFromNode(sf, m),
								SelectionRange: lspRangeFromNode(sf, m),
							})
						}
					}
				}
				out = append(out, sym)
			case ast.KindInterfaceDeclaration:
				id := stmt.AsInterfaceDeclaration()
				if id.Name() != nil {
					out = append(out, DocumentSymbol{
						Name:           id.Name().Text(),
						Detail:         "interface",
						Kind:           11, // Interface
						Range:          lspRangeFromNode(sf, stmt),
						SelectionRange: lspRangeFromNode(sf, id.Name()),
					})
				}
			case ast.KindFunctionDeclaration:
				fd := stmt.AsFunctionDeclaration()
				fnName := "default"
				selNode := stmt
				if fd.Name() != nil {
					fnName = fd.Name().Text()
					selNode = fd.Name()
				} else if !schema.HasDefaultModifier(stmt) {
					continue
				}
				detail := lspFormatDeclOrCheckerType(hir, check, stmt, check.GetTypeAtLocation(stmt))
				out = append(out, DocumentSymbol{
					Name:           fnName,
					Detail:         detail,
					Kind:           12, // Function
					Range:          lspRangeFromNode(sf, stmt),
					SelectionRange: lspRangeFromNode(sf, selNode),
				})
			case ast.KindExportAssignment:
				out = append(out, DocumentSymbol{
					Name:           "default",
					Detail:         "export default",
					Kind:           13, // Variable
					Range:          lspRangeFromNode(sf, stmt),
					SelectionRange: lspRangeFromNode(sf, stmt),
				})
			case ast.KindEnumDeclaration:
				ed := stmt.AsEnumDeclaration()
				if ed.Name() != nil {
					out = append(out, DocumentSymbol{
						Name:           ed.Name().Text(),
						Detail:         "enum",
						Kind:           10, // Enum
						Range:          lspRangeFromNode(sf, stmt),
						SelectionRange: lspRangeFromNode(sf, ed.Name()),
					})
				}
			case ast.KindVariableStatement:
				vs := stmt.AsVariableStatement()
				if vs.DeclarationList != nil {
					for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
						vd := d.AsVariableDeclaration()
						if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
							out = append(out, DocumentSymbol{
								Name:           vd.Name().Text(),
								Kind:           13, // Variable
								Range:          lspRangeFromNode(sf, d),
								SelectionRange: lspRangeFromNode(sf, vd.Name()),
							})
						}
					}
				}
			}
		}
		return out
	}
	return collectStmts(sf.Statements.Nodes)
}

func lspCallArgsState(text string, callNode *ast.Node, pos int) (hasOpenParen bool, closedBeforePos bool, activeParam int) {
	if callNode == nil || pos <= 0 {
		return false, false, 0
	}
	var expr *ast.Node
	var callTypeArgs *ast.NodeList
	var args []*ast.Node
	if callNode.Kind == ast.KindCallExpression {
		ce := callNode.AsCallExpression()
		expr = ce.Expression
		callTypeArgs = ce.TypeArguments
		if ce.Arguments != nil {
			args = ce.Arguments.Nodes
		}
	} else if callNode.Kind == ast.KindNewExpression {
		ne := callNode.AsNewExpression()
		expr = ne.Expression
		callTypeArgs = ne.TypeArguments
		if ne.Arguments != nil {
			args = ne.Arguments.Nodes
		}
	} else {
		return false, false, 0
	}
	if expr == nil {
		return false, false, 0
	}
	if pos > len(text) {
		pos = len(text)
	}
	scanStart := expr.End()
	if callTypeArgs != nil && callTypeArgs.End() > scanStart {
		scanStart = callTypeArgs.End()
	}
	if scanStart < 0 {
		scanStart = 0
	}
	if scanStart >= pos {
		return false, false, 0
	}
	// Find this call's own opening `(` strictly before pos, skipping whitespace, comments, `?.`, and closing `>` of TypeArguments.
	skipWsAndComments := func(i, limit int) int {
		for i < limit {
			ch := text[i]
			if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
				i++
				continue
			}
			if ch == '/' && i+1 < limit && text[i+1] == '/' {
				i += 2
				for i < limit && text[i] != '\n' && text[i] != '\r' {
					i++
				}
				continue
			}
			if ch == '/' && i+1 < limit && text[i+1] == '*' {
				i += 2
				for i+1 < limit && !(text[i] == '*' && text[i+1] == '/') {
					i++
				}
				if i+1 < limit {
					i += 2
				} else {
					i = limit
				}
				continue
			}
			break
		}
		return i
	}
	i := skipWsAndComments(scanStart, pos)
	if i < pos && text[i] == '>' {
		i = skipWsAndComments(i+1, pos)
	}
	if i+1 < pos && text[i] == '?' && text[i+1] == '.' {
		i = skipWsAndComments(i+2, pos)
	}
	if i >= pos || text[i] != '(' {
		return false, false, 0
	}
	openParen := i
	argStarts := make([]int, len(args))
	argEnds := make([]int, len(args))
	for ai, a := range args {
		s := a.Pos()
		if s < 0 {
			s = 0
		}
		e := a.End()
		if e > len(text) {
			e = len(text)
		}
		argStarts[ai] = skipWsAndComments(s, e)
		argEnds[ai] = e
	}
	isInsideParsedArg := func(offset int) bool {
		for ai := range args {
			if offset >= argStarts[ai] && offset < argEnds[ai] {
				return true
			}
		}
		return false
	}

	parenDepth := 1
	bracketDepth := 0
	braceDepth := 0
	var tmplBraceStack []int
	inTemplate := false
	for i = openParen + 1; i < pos; i++ {
		if inTemplate {
			ch := text[i]
			if ch == '\\' {
				i++
				continue
			}
			if ch == '`' {
				inTemplate = false
				continue
			}
			if ch == '$' && i+1 < pos && text[i+1] == '{' {
				tmplBraceStack = append(tmplBraceStack, braceDepth)
				braceDepth++
				inTemplate = false
				i++
				continue
			}
			continue
		}
		ch := text[i]
		if ch == '/' && i+1 < pos && text[i+1] == '/' {
			i += 2
			for i < pos && text[i] != '\n' && text[i] != '\r' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < pos && text[i+1] == '*' {
			i += 2
			for i+1 < pos && !(text[i] == '*' && text[i+1] == '/') {
				i++
			}
			if i+1 < pos {
				i++
			} else {
				break
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote := ch
			i++
			for i < pos {
				if text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == quote {
					break
				}
				i++
			}
			continue
		}
		if ch == '`' {
			inTemplate = true
			continue
		}
		switch ch {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth == 0 {
				return true, true, 0
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case '{':
			braceDepth++
		case '}':
			if braceDepth == 0 {
				return true, true, 0
			}
			braceDepth--
			if len(tmplBraceStack) > 0 && tmplBraceStack[len(tmplBraceStack)-1] == braceDepth {
				tmplBraceStack = tmplBraceStack[:len(tmplBraceStack)-1]
				inTemplate = true
			}
		case ';':
			if parenDepth == 1 && bracketDepth == 0 && braceDepth == 0 {
				return true, true, 0
			}
		case ',':
			if parenDepth == 1 && bracketDepth == 0 && braceDepth == 0 && !isInsideParsedArg(i) {
				activeParam++
			}
		}
	}
	return true, false, activeParam
}

func lspSignatureHelp(hir *tsfghir.Compiler, check *checker.Checker, sf *ast.SourceFile, line, character int) *SignatureHelp {
	pos := lspOffsetFromLineChar(sf, line, character)
	text := sf.Text()
	findOpenCallFrom := func(p int, requireOpenParen bool) (*ast.Node, int) {
		n := tsfghir.FindNodeAtPosition(sf, p)
		for cur := n; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindCallExpression || cur.Kind == ast.KindNewExpression {
				hasOpen, closed, ap := lspCallArgsState(text, cur, pos)
				if closed {
					continue
				}
				if requireOpenParen && !hasOpen {
					continue
				}
				return cur, ap
			}
		}
		return nil, 0
	}
	callNode, activeParam := findOpenCallFrom(pos, true)
	if callNode == nil {
		// When the cursor sits on trailing whitespace or block/line comments after an incomplete call's
		// parsed end (e.g. `pair<i8, f32>(1 as i8, /*c*/ ` or `pair<i8, f32>(id<i8>(1 as i8) `), find
		// the innermost AST CallExpression/NewExpression whose opening `(` precedes pos and remains unclosed.
		bestPos := -1
		var walkCalls func(n *ast.Node) bool
		walkCalls = func(n *ast.Node) bool {
			if n == nil || n.Pos() >= pos {
				return false
			}
			if n.Kind == ast.KindCallExpression || n.Kind == ast.KindNewExpression {
				if hasOpen, closed, ap := lspCallArgsState(text, n, pos); hasOpen && !closed && n.Pos() >= bestPos {
					bestPos = n.Pos()
					callNode = n
					activeParam = ap
				}
			}
			n.ForEachChild(walkCalls)
			return false
		}
		walkCalls(sf.AsNode())
	}
	if callNode == nil {
		return nil
	}

	var expr *ast.Node
	var args []*ast.Node
	var callTypeArgs *ast.NodeList
	if callNode.Kind == ast.KindCallExpression {
		ce := callNode.AsCallExpression()
		expr = ce.Expression
		callTypeArgs = ce.TypeArguments
		if ce.Arguments != nil {
			args = ce.Arguments.Nodes
		}
	} else {
		ne := callNode.AsNewExpression()
		expr = ne.Expression
		callTypeArgs = ne.TypeArguments
		if ne.Arguments != nil {
			args = ne.Arguments.Nodes
		}
	}

	var sigs []*checker.Signature
	if sig := check.GetResolvedSignature(callNode); sig != nil {
		sigs = append(sigs, sig)
	} else if expr != nil {
		if t := check.GetTypeAtLocation(expr); t != nil {
			kind := checker.SignatureKindCall
			if callNode.Kind == ast.KindNewExpression {
				kind = checker.SignatureKindConstruct
			}
			sigs = check.GetSignaturesOfType(t, kind)
		}
	}
	if len(sigs) == 0 {
		return nil
	}

	calleeName := schema.TrimmedNodeText(sf, expr)
	var outSigs []SignatureInfo
	for _, s := range sigs {
		var pInfos []ParamInfo
		var pLabels []string
		decl := s.Declaration()
		var declSF *ast.SourceFile
		if decl != nil {
			declSF = ast.GetSourceFileOfNode(decl)
		}
		subst := map[string]string{}
		if expr != nil && decl != nil {
			if expr.Kind == ast.KindPropertyAccessExpression {
				for k, v := range lspResolveOwnerTypeSubst(hir, check, expr.AsPropertyAccessExpression().Expression, decl) {
					subst[k] = v
				}
				if decl.Kind == ast.KindConstructSignature || decl.Kind == ast.KindCallSignature ||
					decl.Kind == ast.KindConstructorType || decl.Kind == ast.KindFunctionType {
					for k, v := range lspResolveOwnerTypeSubst(hir, check, expr, decl) {
						if subst[k] == "" {
							subst[k] = v
						}
					}
				}
			} else if decl.Kind == ast.KindConstructSignature || decl.Kind == ast.KindCallSignature ||
				decl.Kind == ast.KindConstructorType || decl.Kind == ast.KindFunctionType {
				for k, v := range lspResolveOwnerTypeSubst(hir, check, expr, decl) {
					subst[k] = v
				}
			}
		}
		var ownerDecl *ast.Node
		var callTPs []*ast.Node
		if callNode.Kind == ast.KindNewExpression {
			if decl != nil && (decl.Kind == ast.KindConstructSignature || decl.Kind == ast.KindConstructorType) {
				callTPs = lspTypeParamsOfDecl(decl)
			} else {
				if decl != nil && decl.Kind == ast.KindConstructor {
					ownerDecl = lspOwnerDeclOfMember(decl)
				} else if decl != nil && decl.Kind == ast.KindClassDeclaration {
					ownerDecl = decl
				} else if expr != nil {
					if sym := resolveCanonicalSymbol(check, expr); sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindClassDeclaration {
						ownerDecl = sym.ValueDeclaration
					}
				}
				if ownerDecl != nil {
					callTPs = lspTypeParamsOfDecl(ownerDecl)
				}
			}
		} else {
			callTPs = lspTypeParamsOfDecl(decl)
		}
		if len(callTPs) > 0 {
			tpNames := make([]string, len(callTPs))
			tpSet := map[string]bool{}
			for i, tp := range callTPs {
				if tp.Name() != nil {
					tpNames[i] = tp.Name().Text()
					tpSet[tpNames[i]] = true
				}
			}
			if callTypeArgs != nil && len(callTypeArgs.Nodes) > 0 {
				for i, ta := range callTypeArgs.Nodes {
					if i < len(tpNames) && tpNames[i] != "" {
						subst[tpNames[i]] = schema.TrimmedNodeText(sf, ta)
					}
				}
			}
			if len(args) > 0 && declSF != nil {
				sParams := s.Parameters()
				matched := map[string]string{}
				for i, a := range args {
					if i >= len(sParams) {
						break
					}
					pSym := sParams[i]
					if pSym.ValueDeclaration != nil && pSym.ValueDeclaration.Kind == ast.KindParameter {
						if pd := pSym.ValueDeclaration.AsParameterDeclaration(); pd.Type != nil {
							at := hir.LspInferExprType(sf, a)
							isAuthoritativeUnknown := false
							if at == "unknown" {
								if aCT := check.GetTypeAtLocation(a); aCT == nil || aCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0 {
									isAuthoritativeUnknown = true
								}
							}
							if at == "" || (at == "unknown" && !isAuthoritativeUnknown) {
								if fallback := lspInferArgTypeText(hir, check, sf, a); fallback != "" {
									at = fallback
									if fallback == "unknown" {
										isAuthoritativeUnknown = true
									}
								}
							}
							if at != "" && (at != "unknown" || isAuthoritativeUnknown) {
								lspMatchTypePatternDepth(schema.TrimmedNodeText(declSF, pd.Type), at, tpSet, matched, isAuthoritativeUnknown, 0)
							}
						}
					}
				}
				for k, v := range matched {
					if subst[k] == "" && v != "" {
						subst[k] = lspDisplayHirType(hir, v)
					}
				}
			}
			if _, cta := check.TSFGResolvedCallTypeArgs(callNode); len(cta) > 0 {
				for i, ct := range cta {
					if i < len(tpNames) && tpNames[i] != "" && subst[tpNames[i]] == "" && ct != nil {
						if ft := lspFormatType(check, ct); ft != "" && ft != "unknown" {
							subst[tpNames[i]] = ft
						}
					}
				}
			}
			tpSF := declSF
			if ownerDecl != nil {
				tpSF = ast.GetSourceFileOfNode(ownerDecl)
			}
			for i, tp := range callTPs {
				if tpNames[i] != "" && subst[tpNames[i]] == "" && tpSF != nil {
					if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
						subst[tpNames[i]] = lspSubstituteTypeText(schema.TrimmedNodeText(tpSF, def), subst)
					}
				}
			}
		}
		hasRestParam := false
		for _, p := range s.Parameters() {
			var typeStr string
			optMark := ""
			restPrefix := ""
			pName := p.Name
			isRest := false
			if p.ValueDeclaration != nil && p.ValueDeclaration.Kind == ast.KindParameter {
				pd := p.ValueDeclaration.AsParameterDeclaration()
				if pd.DotDotDotToken != nil {
					restPrefix = "..."
					hasRestParam = true
					isRest = true
				}
				if pd.QuestionToken != nil && pd.Initializer == nil {
					optMark = "?"
				}
				if pd.Name() != nil && pd.Name().Kind != ast.KindIdentifier && declSF != nil {
					if dn := schema.TrimmedNodeText(declSF, pd.Name()); dn != "" {
						pName = dn
					}
				}
				if pd.Type != nil && declSF != nil {
					typeStr = schema.TrimmedNodeText(declSF, pd.Type)
				}
			}
			if typeStr == "" {
				pt := check.GetTypeOfSymbolAtLocation(p, callNode)
				typeStr = lspFormatType(check, pt)
			}
			if len(subst) > 0 {
				typeStr = lspSubstituteTypeText(typeStr, subst)
			}
			pl := fmt.Sprintf("%s%s%s: %s", restPrefix, pName, optMark, typeStr)
			pInfos = append(pInfos, ParamInfo{Label: pl})
			pLabels = append(pLabels, pl)
			if isRest {
				// TypeScript's resolved signature can repeat rest parameter symbols per trailing argument; emit once.
				break
			}
		}
		if len(outSigs) == 0 && hasRestParam && len(pInfos) > 0 && activeParam >= len(pInfos) {
			activeParam = len(pInfos) - 1
		}
		var retStr string
		if callNode.Kind == ast.KindNewExpression {
			if decl != nil && declSF != nil {
				switch decl.Kind {
				case ast.KindConstructSignature:
					if decl.AsConstructSignatureDeclaration().Type != nil {
						retStr = schema.TrimmedNodeText(declSF, decl.AsConstructSignatureDeclaration().Type)
					}
				case ast.KindConstructorType:
					if decl.AsConstructorTypeNode().Type != nil {
						retStr = schema.TrimmedNodeText(declSF, decl.AsConstructorTypeNode().Type)
					}
				}
			}
			if retStr == "" {
				clsName := calleeName
				if ownerDecl != nil && ownerDecl.Kind == ast.KindClassDeclaration && ownerDecl.AsClassDeclaration().Name() != nil {
					clsName = ownerDecl.AsClassDeclaration().Name().Text()
				}
				if clsName != "" {
					if len(callTPs) > 0 {
						instArgs := make([]string, 0, len(callTPs))
						for _, tp := range callTPs {
							tn := ""
							if tp.Name() != nil {
								tn = tp.Name().Text()
							}
							if v := subst[tn]; v != "" {
								instArgs = append(instArgs, v)
							} else if tn != "" {
								instArgs = append(instArgs, tn)
							}
						}
						retStr = fmt.Sprintf("%s<%s>", clsName, strings.Join(instArgs, ", "))
					} else {
						retStr = clsName
					}
				}
			}
		} else if decl != nil && declSF != nil {
			switch decl.Kind {
			case ast.KindFunctionDeclaration:
				if decl.AsFunctionDeclaration().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsFunctionDeclaration().Type)
				}
			case ast.KindMethodDeclaration:
				if decl.AsMethodDeclaration().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsMethodDeclaration().Type)
				}
			case ast.KindMethodSignature:
				if decl.AsMethodSignatureDeclaration().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsMethodSignatureDeclaration().Type)
				}
			case ast.KindArrowFunction:
				if decl.AsArrowFunction().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsArrowFunction().Type)
				}
			case ast.KindFunctionExpression:
				if decl.AsFunctionExpression().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsFunctionExpression().Type)
				}
			case ast.KindCallSignature:
				if decl.AsCallSignatureDeclaration().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsCallSignatureDeclaration().Type)
				}
			case ast.KindFunctionType:
				if decl.AsFunctionTypeNode().Type != nil {
					retStr = schema.TrimmedNodeText(declSF, decl.AsFunctionTypeNode().Type)
				}
			}
		}
		if retStr != "" && len(subst) > 0 {
			retStr = lspSubstituteTypeText(retStr, subst)
		}
		inferredRaw := ""
		if retStr == "" && decl != nil && declSF != nil {
			inferredRaw = hir.LspInferBodyReturn(declSF, decl)
			if inferredRaw != "" && !strings.Contains(inferredRaw, "unknown") {
				retStr = lspDisplayHirType(hir, inferredRaw)
				if len(subst) > 0 {
					retStr = lspSubstituteTypeText(retStr, subst)
				}
			}
		}
		if retStr == "" {
			retCT := check.GetReturnTypeOfSignature(s)
			if inferredRaw != "" && strings.Contains(inferredRaw, "unknown") &&
				(retCT == nil || retCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0) {
				retStr = lspDisplayHirType(hir, inferredRaw)
			} else {
				retStr = lspFormatType(check, retCT)
			}
		}
		label := fmt.Sprintf("%s(%s): %s", calleeName, strings.Join(pLabels, ", "), retStr)
		outSigs = append(outSigs, SignatureInfo{
			Label:      label,
			Parameters: pInfos,
		})
	}
	return &SignatureHelp{
		Signatures:      outSigs,
		ActiveSignature: 0,
		ActiveParameter: activeParam,
	}
}

func lspReferences(prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int) []Location {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := tsfghir.FindNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	targetSym := resolveCanonicalSymbol(check, node)
	if targetSym == nil {
		return nil
	}

	var refs []Location
	for _, f := range prog.GetSourceFiles() {
		fn := f.FileName()
		if prelude.IsPath(fn) {
			continue
		}
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil {
				return
			}
			if n.Kind == ast.KindIdentifier || n.Kind == ast.KindPrivateIdentifier {
				var sym *ast.Symbol
				if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
					sym = check.GetShorthandAssignmentValueSymbol(n.Parent)
					if sym != nil && sym.Flags&ast.SymbolFlagsAlias != 0 {
						if aliased := check.GetAliasedSymbol(sym); aliased != nil {
							sym = aliased
						}
					}
				} else {
					sym = resolveCanonicalSymbol(check, n)
				}
				if sym == targetSym {
					refs = append(refs, Location{
						File:  fn,
						Range: lspRangeFromNode(f, n),
					})
				}
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return false
			})
		}
		walk(f.AsNode())
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].File != refs[j].File {
			return refs[i].File < refs[j].File
		}
		if refs[i].Range.Start.Line != refs[j].Range.Start.Line {
			return refs[i].Range.Start.Line < refs[j].Range.Start.Line
		}
		return refs[i].Range.Start.Character < refs[j].Range.Start.Character
	})
	return refs
}

func lspCleanSymbolName(sym *ast.Symbol, decl *ast.Node, node *ast.Node) string {
	if decl != nil {
		if dn := decl.Name(); dn != nil && dn.Kind == ast.KindPrivateIdentifier {
			return dn.Text()
		}
	}
	if node != nil && node.Kind == ast.KindPrivateIdentifier {
		return node.Text()
	}
	if sym == nil {
		return ""
	}
	name := sym.Name
	if idx := strings.Index(name, "@#"); idx >= 0 && (strings.HasPrefix(name, ast.InternalSymbolNamePrefix+"#") || strings.HasPrefix(name, "\ufffd#") || strings.HasPrefix(name, "\xff#")) {
		return name[idx+1:]
	}
	if strings.HasPrefix(name, ast.InternalSymbolNamePrefix) || strings.HasPrefix(name, "\ufffd") || strings.HasPrefix(name, "\xff") {
		if trimmed := strings.TrimLeft(name, ast.InternalSymbolNamePrefix+"\ufffd\xff"); trimmed != "" {
			return trimmed
		}
	}
	return name
}
