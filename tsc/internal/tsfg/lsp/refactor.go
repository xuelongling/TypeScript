// SPDX-License-Identifier: Apache-2.0
// LSP cross-file references (includeDeclaration), safe rename (prepareRename/rename), and call hierarchy.
package lsp

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

// TextEdit represents an LSP TextEdit.
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// WorkspaceEdit represents an LSP WorkspaceEdit mapping document URIs to TextEdits.
type WorkspaceEdit struct {
	Changes map[string][]TextEdit `json:"changes"`
}

// PrepareRenameResult matches the LSP PrepareRenameResult shape.
type PrepareRenameResult struct {
	Range       Range  `json:"range"`
	Placeholder string `json:"placeholder"`
}

// CallHierarchyData stores stateless lookup metadata attached to a CallHierarchyItem.
type CallHierarchyData struct {
	URI       string `json:"uri"`
	Name      string `json:"name"`
	Line      int    `json:"line"`
	Character int    `json:"character"`
}

// CallHierarchyItem represents an LSP CallHierarchyItem.
type CallHierarchyItem struct {
	Name           string             `json:"name"`
	Kind           int                `json:"kind"`
	Detail         string             `json:"detail,omitempty"`
	URI            string             `json:"uri"`
	Range          Range              `json:"range"`
	SelectionRange Range              `json:"selectionRange"`
	Data           *CallHierarchyData `json:"data,omitempty"`
}

// CallHierarchyIncomingCall represents an LSP CallHierarchyIncomingCall.
type CallHierarchyIncomingCall struct {
	From       CallHierarchyItem `json:"from"`
	FromRanges []Range           `json:"fromRanges"`
}

// CallHierarchyOutgoingCall represents an LSP CallHierarchyOutgoingCall.
type CallHierarchyOutgoingCall struct {
	To         CallHierarchyItem `json:"to"`
	FromRanges []Range           `json:"fromRanges"`
}

var reservedRenameKeywords = map[string]bool{
	"abstract": true, "any": true, "as": true, "asserts": true, "async": true, "await": true,
	"bigint": true, "boolean": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "constructor": true, "continue": true, "debugger": true, "declare": true,
	"default": true, "delete": true, "do": true, "else": true, "enum": true, "export": true,
	"extends": true, "false": true, "finally": true, "for": true, "from": true, "function": true,
	"get": true, "if": true, "implements": true, "import": true, "in": true, "infer": true,
	"instanceof": true, "interface": true, "is": true, "keyof": true, "let": true, "module": true,
	"namespace": true, "never": true, "new": true, "null": true, "number": true, "object": true,
	"of": true, "override": true, "package": true, "private": true, "protected": true,
	"public": true, "readonly": true, "require": true, "return": true, "satisfies": true,
	"set": true, "static": true, "string": true, "super": true, "switch": true, "symbol": true,
	"this": true, "throw": true, "true": true, "try": true, "type": true, "typeof": true,
	"undefined": true, "unique": true, "unknown": true, "using": true, "var": true, "void": true,
	"while": true, "with": true, "yield": true,
}

func isValidRenameIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if r != '_' && r != '$' && !unicode.IsLetter(r) {
				return false
			}
		} else {
			if r != '_' && r != '$' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func isValidPrivateIdentifier(name string) bool {
	return strings.HasPrefix(name, "#") && isValidRenameIdentifier(name[1:])
}

func validateNewIdentifierName(newName string, isPrivate bool) error {
	if isPrivate {
		if !isValidPrivateIdentifier(newName) {
			return fmt.Errorf("invalid private identifier name %q (must start with '#' followed by a valid identifier)", newName)
		}
		return nil
	}
	if strings.HasPrefix(newName, "#") {
		return fmt.Errorf("cannot rename non-private symbol to private identifier %q", newName)
	}
	if !isValidRenameIdentifier(newName) {
		return fmt.Errorf("invalid identifier name %q", newName)
	}
	if reservedRenameKeywords[newName] {
		return fmt.Errorf("cannot rename symbol to reserved keyword %q", newName)
	}
	if prelude.ScalarTypes[newName] {
		return fmt.Errorf("cannot rename symbol to tsfg builtin scalar/type %q", newName)
	}
	if _, isConv := prelude.ConversionFuncs[newName]; isConv {
		return fmt.Errorf("cannot rename symbol to tsfg prelude builtin %q", newName)
	}
	return nil
}

func isSymbolDeclNameNode(sym *ast.Symbol, node *ast.Node) bool {
	if sym == nil || node == nil {
		return false
	}
	sf := ast.GetSourceFileOfNode(node)
	for _, decl := range sym.Declarations {
		if decl == nil || ast.GetSourceFileOfNode(decl) != sf {
			continue
		}
		dn := decl.Name()
		if dn != nil && dn.Pos() == node.Pos() && dn.End() == node.End() {
			return true
		}
		if decl.Kind == ast.KindImportSpecifier {
			is := decl.AsImportSpecifier()
			if is.Name() != nil && is.Name().Pos() == node.Pos() && is.Name().End() == node.End() {
				return true
			}
		}
	}
	return false
}

func lspReferencesWithOptions(prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int, includeDeclaration bool) []Location {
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
					if !includeDeclaration && isSymbolDeclNameNode(targetSym, n) {
						return
					}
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

func resolveRenameTarget(check *checker.Checker, sf *ast.SourceFile, line, character int) (node *ast.Node, sym *ast.Symbol, oldName string, isPrivate bool, err error) {
	pos := lspOffsetFromLineChar(sf, line, character)
	node = findNodeStrictlyAtPosition(sf, pos)
	if node == nil {
		node = tsfghir.FindNodeAtPosition(sf, pos)
	}
	if node == nil || (node.Kind != ast.KindIdentifier && node.Kind != ast.KindPrivateIdentifier) {
		return nil, nil, "", false, fmt.Errorf("cannot rename: cursor is not on an identifier")
	}
	oldName = node.Text()
	isPrivate = node.Kind == ast.KindPrivateIdentifier

	// If renaming an import alias name (`import { orig as alias }`), rename the local alias symbol directly.
	if node.Parent != nil && node.Parent.Kind == ast.KindImportSpecifier {
		is := node.Parent.AsImportSpecifier()
		if is.PropertyName != nil && is.Name() == node {
			rawSym := check.GetSymbolAtLocation(node)
			if rawSym != nil {
				return node, rawSym, oldName, isPrivate, nil
			}
		}
	}

	sym = resolveCanonicalSymbol(check, node)
	if sym == nil {
		return nil, nil, "", false, fmt.Errorf("cannot rename: unable to resolve symbol %q", oldName)
	}
	if len(sym.Declarations) == 0 && sym.ValueDeclaration == nil {
		return nil, nil, "", false, fmt.Errorf("cannot rename builtin or ambient symbol %q", oldName)
	}
	for _, decl := range sym.Declarations {
		if decl == nil {
			continue
		}
		df := ast.GetSourceFileOfNode(decl)
		if df == nil {
			continue
		}
		dfn := df.FileName()
		if prelude.IsPath(dfn) {
			return nil, nil, "", false, fmt.Errorf("cannot rename prelude/builtin symbol %q", oldName)
		}
		if strings.HasPrefix(dfn, "/__tpkg__/") {
			return nil, nil, "", false, fmt.Errorf("cannot rename external package symbol %q", oldName)
		}
	}
	if sym.ValueDeclaration != nil {
		if df := ast.GetSourceFileOfNode(sym.ValueDeclaration); df != nil {
			dfn := df.FileName()
			if prelude.IsPath(dfn) {
				return nil, nil, "", false, fmt.Errorf("cannot rename prelude/builtin symbol %q", oldName)
			}
			if strings.HasPrefix(dfn, "/__tpkg__/") {
				return nil, nil, "", false, fmt.Errorf("cannot rename external package symbol %q", oldName)
			}
		}
	}
	return node, sym, oldName, isPrivate, nil
}

func lspPrepareRename(check *checker.Checker, sf *ast.SourceFile, line, character int) (*PrepareRenameResult, error) {
	node, _, oldName, _, err := resolveRenameTarget(check, sf, line, character)
	if err != nil {
		return nil, err
	}
	return &PrepareRenameResult{
		Range:       lspRangeFromNode(sf, node),
		Placeholder: oldName,
	}, nil
}

func scopeContainerOf(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindBlock, ast.KindSourceFile, ast.KindModuleBlock,
			ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindClassDeclaration, ast.KindClassExpression, ast.KindInterfaceDeclaration,
			ast.KindEnumDeclaration, ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement,
			ast.KindCatchClause:
			return cur
		}
	}
	return nil
}

func functionParamsAndBodyOf(fn *ast.Node) (params []*ast.Node, body *ast.Node) {
	if fn == nil {
		return nil, nil
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		d := fn.AsFunctionDeclaration()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	case ast.KindFunctionExpression:
		d := fn.AsFunctionExpression()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	case ast.KindArrowFunction:
		d := fn.AsArrowFunction()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	case ast.KindMethodDeclaration:
		d := fn.AsMethodDeclaration()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	case ast.KindConstructor:
		d := fn.AsConstructorDeclaration()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	case ast.KindSetAccessor:
		d := fn.AsSetAccessorDeclaration()
		if d.Parameters != nil {
			params = d.Parameters.Nodes
		}
		body = d.Body
	}
	return params, body
}

func isNonBindingPropertyName(n *ast.Node) bool {
	if n == nil || n.Parent == nil {
		return false
	}
	p := n.Parent
	switch p.Kind {
	case ast.KindPropertyAccessExpression:
		return p.AsPropertyAccessExpression().Name() == n
	case ast.KindPropertyAssignment:
		return p.AsPropertyAssignment().Name() == n
	case ast.KindBindingElement:
		return p.AsBindingElement().PropertyName == n
	case ast.KindImportSpecifier:
		return p.AsImportSpecifier().PropertyName == n
	case ast.KindExportSpecifier:
		es := p.AsExportSpecifier()
		return es.PropertyName == n || (es.PropertyName != nil && es.Name() == n)
	case ast.KindPropertyDeclaration, ast.KindMethodDeclaration, ast.KindGetAccessor,
		ast.KindSetAccessor, ast.KindPropertySignature, ast.KindMethodSignature, ast.KindEnumMember:
		return p.Name() == n
	case ast.KindQualifiedName:
		return p.AsQualifiedName().Right == n
	}
	return false
}

func checkScopeDirectCollision(check *checker.Checker, scope *ast.Node, targetSym *ast.Symbol, newName string, sf *ast.SourceFile) error {
	if scope == nil || sf == nil {
		return nil
	}
	checkName := func(n *ast.Node) error {
		if n == nil || (n.Kind != ast.KindIdentifier && n.Kind != ast.KindPrivateIdentifier) {
			return nil
		}
		if n.Text() != newName {
			return nil
		}
		other := resolveCanonicalSymbol(check, n)
		if other != nil && other != targetSym {
			pos := lspPositionFromOffset(sf, lspTokenStartOffset(sf, n))
			return fmt.Errorf("rename rejected: name %q already declared in the same scope (%s:%d:%d)", newName, sf.FileName(), pos.Line+1, pos.Character+1)
		}
		return nil
	}
	checkBinding := func(nameNode *ast.Node) error {
		var err error
		var walkPat func(n *ast.Node)
		walkPat = func(n *ast.Node) {
			if n == nil || err != nil {
				return
			}
			if n.Kind == ast.KindIdentifier {
				err = checkName(n)
				return
			}
			if n.Kind == ast.KindObjectBindingPattern || n.Kind == ast.KindArrayBindingPattern {
				bp := n.AsBindingPattern()
				if bp != nil && bp.Elements != nil {
					for _, el := range bp.Elements.Nodes {
						if el != nil && el.Kind == ast.KindBindingElement {
							walkPat(el.AsBindingElement().Name())
						}
					}
				}
			}
		}
		walkPat(nameNode)
		return err
	}

	var stmts []*ast.Node
	switch scope.Kind {
	case ast.KindSourceFile:
		if scope.AsSourceFile().Statements != nil {
			stmts = scope.AsSourceFile().Statements.Nodes
		}
	case ast.KindBlock:
		if pParams, pBody := functionParamsAndBodyOf(scope.Parent); pBody == scope {
			for _, p := range pParams {
				if p != nil && p.Kind == ast.KindParameter {
					if err := checkBinding(p.AsParameterDeclaration().Name()); err != nil {
						return err
					}
				}
			}
		}
		if scope.AsBlock().Statements != nil {
			stmts = scope.AsBlock().Statements.Nodes
		}
	case ast.KindModuleBlock:
		if scope.AsModuleBlock().Statements != nil {
			stmts = scope.AsModuleBlock().Statements.Nodes
		}
	case ast.KindClassDeclaration:
		if scope.AsClassDeclaration().Members != nil {
			for _, m := range scope.AsClassDeclaration().Members.Nodes {
				if err := checkName(m.Name()); err != nil {
					return err
				}
			}
		}
		return nil
	case ast.KindInterfaceDeclaration:
		if scope.AsInterfaceDeclaration().Members != nil {
			for _, m := range scope.AsInterfaceDeclaration().Members.Nodes {
				if err := checkName(m.Name()); err != nil {
					return err
				}
			}
		}
		return nil
	case ast.KindEnumDeclaration:
		if scope.AsEnumDeclaration().Members != nil {
			for _, m := range scope.AsEnumDeclaration().Members.Nodes {
				if err := checkName(m.Name()); err != nil {
					return err
				}
			}
		}
		return nil
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindConstructor, ast.KindSetAccessor:
		params, body := functionParamsAndBodyOf(scope)
		for _, p := range params {
			if p != nil && p.Kind == ast.KindParameter {
				if err := checkBinding(p.AsParameterDeclaration().Name()); err != nil {
					return err
				}
			}
		}
		if body != nil && body.Kind == ast.KindBlock && body.AsBlock().Statements != nil {
			stmts = body.AsBlock().Statements.Nodes
			break
		}
		return nil
	case ast.KindForStatement:
		if init := scope.AsForStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
			for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
				if err := checkBinding(d.AsVariableDeclaration().Name()); err != nil {
					return err
				}
			}
		}
		return nil
	case ast.KindForInStatement, ast.KindForOfStatement:
		if init := scope.AsForInOrOfStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
			for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
				if err := checkBinding(d.AsVariableDeclaration().Name()); err != nil {
					return err
				}
			}
		}
		return nil
	case ast.KindCatchClause:
		if vd := scope.AsCatchClause().VariableDeclaration; vd != nil {
			return checkBinding(vd.AsVariableDeclaration().Name())
		}
		return nil
	}
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindVariableStatement:
			if dl := stmt.AsVariableStatement().DeclarationList; dl != nil {
				for _, d := range dl.AsVariableDeclarationList().Declarations.Nodes {
					if err := checkBinding(d.AsVariableDeclaration().Name()); err != nil {
						return err
					}
				}
			}
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration, ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindEnumDeclaration, ast.KindModuleDeclaration:
			if err := checkName(stmt.Name()); err != nil {
				return err
			}
		case ast.KindImportDeclaration:
			if ic := stmt.AsImportDeclaration().ImportClause; ic != nil {
				if ic.Name() != nil {
					if err := checkName(ic.Name()); err != nil {
						return err
					}
				}
				if nb := ic.AsImportClause().NamedBindings; nb != nil {
					if nb.Kind == ast.KindNamespaceImport {
						if err := checkName(nb.AsNamespaceImport().Name()); err != nil {
							return err
						}
					} else if nb.Kind == ast.KindNamedImports && nb.AsNamedImports().Elements != nil {
						for _, el := range nb.AsNamedImports().Elements.Nodes {
							if err := checkName(el.AsImportSpecifier().Name()); err != nil {
								return err
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func checkReferenceShadowing(check *checker.Checker, targetSym *ast.Symbol, refNode *ast.Node, newName string, sf *ast.SourceFile) error {
	if refNode == nil || refNode.Parent == nil {
		return nil
	}
	// Property access names (`obj.foo`) and declaration names don't capture outer bindings.
	if refNode.Parent.Kind == ast.KindPropertyAccessExpression && refNode.Parent.AsPropertyAccessExpression().Name() == refNode {
		return nil
	}
	if isSymbolDeclNameNode(targetSym, refNode) {
		return nil
	}
	targetDeclScopes := map[*ast.Node]bool{}
	for _, decl := range targetSym.Declarations {
		if sc := scopeContainerOf(decl); sc != nil {
			targetDeclScopes[sc] = true
		}
	}
	for cur := scopeContainerOf(refNode); cur != nil; cur = scopeContainerOf(cur) {
		if targetDeclScopes[cur] {
			break
		}
		if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindInterfaceDeclaration || cur.Kind == ast.KindEnumDeclaration {
			continue
		}
		if err := checkScopeDirectCollision(check, cur, targetSym, newName, sf); err != nil {
			return fmt.Errorf("rename rejected due to shadowing: %w", err)
		}
	}
	return nil
}

func checkWouldShadowOuterRef(check *checker.Checker, targetSym *ast.Symbol, declNode *ast.Node, newName string, sf *ast.SourceFile) error {
	scope := scopeContainerOf(declNode)
	if scope == nil || scope.Kind == ast.KindSourceFile {
		return nil
	}
	if scope.Kind == ast.KindClassDeclaration || scope.Kind == ast.KindInterfaceDeclaration || scope.Kind == ast.KindEnumDeclaration {
		return nil
	}
	ancestors := map[*ast.Node]bool{}
	for a := scopeContainerOf(scope); a != nil; a = scopeContainerOf(a) {
		ancestors[a] = true
	}
	var conflict error
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || conflict != nil {
			return
		}
		if n.Kind == ast.KindIdentifier && n.Text() == newName {
			if isNonBindingPropertyName(n) {
				return
			}
			other := resolveCanonicalSymbol(check, n)
			if other != nil && other != targetSym {
				otherOuter := false
				for _, od := range other.Declarations {
					osc := scopeContainerOf(od)
					if osc == nil || osc == scope || ancestors[osc] {
						otherOuter = true
						break
					}
				}
				if otherOuter {
					pos := lspPositionFromOffset(sf, lspTokenStartOffset(sf, n))
					conflict = fmt.Errorf("rename rejected: %q would shadow existing binding at %s:%d:%d", newName, sf.FileName(), pos.Line+1, pos.Character+1)
					return
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(scope)
	return conflict
}

func lspRename(w *Workspace, prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int, newName, fallbackURI string) (*WorkspaceEdit, error) {
	node, targetSym, oldName, isPrivate, err := resolveRenameTarget(check, sf, line, character)
	if err != nil {
		return nil, err
	}
	if err := validateNewIdentifierName(newName, isPrivate); err != nil {
		return nil, err
	}
	if newName == oldName {
		return nil, fmt.Errorf("new name %q matches current symbol name", newName)
	}

	isImportAliasRename := node.Parent != nil && node.Parent.Kind == ast.KindImportSpecifier &&
		node.Parent.AsImportSpecifier().PropertyName != nil && node.Parent.AsImportSpecifier().Name() == node

	// Check direct declaration-scope collisions and shadowing of outer references inside declaration scope.
	for _, decl := range targetSym.Declarations {
		if decl == nil {
			continue
		}
		df := ast.GetSourceFileOfNode(decl)
		if df == nil || isVirtualNonEditablePath(df.FileName()) {
			continue
		}
		if err := checkScopeDirectCollision(check, scopeContainerOf(decl), targetSym, newName, df); err != nil {
			return nil, err
		}
		if err := checkWouldShadowOuterRef(check, targetSym, decl, newName, df); err != nil {
			return nil, err
		}
	}

	editsByURI := map[string][]TextEdit{}
	seenEdits := map[string]bool{}
	for _, f := range prog.GetSourceFiles() {
		fn := f.FileName()
		if isVirtualNonEditablePath(fn) {
			continue
		}
		uri := w.VpathToURI(fn, fallbackURI)
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil {
				return
			}
			if n.Kind == ast.KindIdentifier || n.Kind == ast.KindPrivateIdentifier {
				match := false
				newText := newName
				if isImportAliasRename {
					// Rename only references bound directly to the local alias symbol in its own file.
					if f == sf {
						if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
							if s := check.GetShorthandAssignmentValueSymbol(n.Parent); s == targetSym {
								match = true
								newText = n.Text() + ": " + newName
							}
						} else if check.GetSymbolAtLocation(n) == targetSym {
							match = true
						}
					}
				} else if n.Parent != nil && n.Parent.Kind == ast.KindImportSpecifier {
					is := n.Parent.AsImportSpecifier()
					if is.PropertyName != nil {
						// `import { old as local }`: rename only the exported property name, preserve local alias.
						if is.PropertyName == n && resolveCanonicalSymbol(check, n) == targetSym {
							match = true
						}
					} else if resolveCanonicalSymbol(check, n) == targetSym {
						match = true
					}
				} else if n.Parent != nil && n.Parent.Kind == ast.KindExportSpecifier {
					es := n.Parent.AsExportSpecifier()
					if es.PropertyName != nil {
						if es.PropertyName == n && resolveCanonicalSymbol(check, n) == targetSym {
							match = true
						}
					} else if resolveCanonicalSymbol(check, n) == targetSym {
						match = true
					}
				} else if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
					s := check.GetShorthandAssignmentValueSymbol(n.Parent)
					if s != nil && s.Flags&ast.SymbolFlagsAlias != 0 {
						if aliased := check.GetAliasedSymbol(s); aliased != nil {
							s = aliased
						}
					}
					if s == targetSym {
						match = true
						newText = n.Text() + ": " + newName
					}
				} else if resolveCanonicalSymbol(check, n) == targetSym {
					match = true
				}
				if match {
					if err == nil {
						if sErr := checkReferenceShadowing(check, targetSym, n, newName, f); sErr != nil {
							err = sErr
							return
						}
					}
					r := lspRangeFromNode(f, n)
					key := fmt.Sprintf("%s:%d:%d:%d:%d", uri, r.Start.Line, r.Start.Character, r.End.Line, r.End.Character)
					if !seenEdits[key] {
						seenEdits[key] = true
						editsByURI[uri] = append(editsByURI[uri], TextEdit{Range: r, NewText: newText})
					}
				}
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				if err != nil {
					return true
				}
				walk(ch)
				return false
			})
		}
		walk(f.AsNode())
		if err != nil {
			return nil, err
		}
	}

	if len(editsByURI) == 0 {
		return nil, fmt.Errorf("cannot rename symbol %q: no editable occurrences found", oldName)
	}
	for u := range editsByURI {
		list := editsByURI[u]
		sort.Slice(list, func(i, j int) bool {
			if list[i].Range.Start.Line != list[j].Range.Start.Line {
				return list[i].Range.Start.Line < list[j].Range.Start.Line
			}
			return list[i].Range.Start.Character < list[j].Range.Start.Character
		})
		editsByURI[u] = list
	}
	return &WorkspaceEdit{Changes: editsByURI}, nil
}

func isCallableDeclNode(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor,
		ast.KindGetAccessor, ast.KindSetAccessor, ast.KindArrowFunction, ast.KindFunctionExpression:
		return true
	case ast.KindVariableDeclaration:
		init := decl.AsVariableDeclaration().Initializer
		return init != nil && (init.Kind == ast.KindArrowFunction || init.Kind == ast.KindFunctionExpression)
	}
	return false
}

func makeCallHierarchyItem(w *Workspace, decl *ast.Node, fallbackURI string) *CallHierarchyItem {
	if decl == nil {
		return nil
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil {
		return nil
	}
	uri := w.VpathToURI(sf.FileName(), fallbackURI)
	name := "<anonymous>"
	kind := 12 // Function
	selNode := decl
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		if dn := decl.AsFunctionDeclaration().Name(); dn != nil {
			name = dn.Text()
			selNode = dn
		}
		kind = 12
	case ast.KindMethodDeclaration:
		if mn := decl.AsMethodDeclaration().Name(); mn != nil {
			name = lspPropNameText(mn)
			selNode = mn
		}
		kind = 6
	case ast.KindConstructor:
		name = "constructor"
		kind = 9
	case ast.KindGetAccessor:
		if gn := decl.AsGetAccessorDeclaration().Name(); gn != nil {
			name = "get " + lspPropNameText(gn)
			selNode = gn
		}
		kind = 6
	case ast.KindSetAccessor:
		if sn := decl.AsSetAccessorDeclaration().Name(); sn != nil {
			name = "set " + lspPropNameText(sn)
			selNode = sn
		}
		kind = 6
	case ast.KindVariableDeclaration:
		if vn := decl.AsVariableDeclaration().Name(); vn != nil && vn.Kind == ast.KindIdentifier {
			name = vn.Text()
			selNode = vn
		}
		kind = 12
	case ast.KindSourceFile:
		name = "<module>"
		kind = 2 // Module
	}
	selRange := lspRangeFromNode(sf, selNode)
	return &CallHierarchyItem{
		Name:           name,
		Kind:           kind,
		URI:            uri,
		Range:          lspRangeFromNode(sf, decl),
		SelectionRange: selRange,
		Data: &CallHierarchyData{
			URI:       uri,
			Name:      name,
			Line:      selRange.Start.Line,
			Character: selRange.Start.Character,
		},
	}
}

func enclosingCallableDecl(n *ast.Node) *ast.Node {
	for cur := n.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor:
			return cur
		case ast.KindArrowFunction, ast.KindFunctionExpression:
			if cur.Parent != nil && cur.Parent.Kind == ast.KindVariableDeclaration {
				return cur.Parent
			}
			return cur
		case ast.KindSourceFile:
			return cur
		}
	}
	return nil
}

func calleeNodeOfCall(n *ast.Node) *ast.Node {
	switch n.Kind {
	case ast.KindCallExpression:
		return n.AsCallExpression().Expression
	case ast.KindNewExpression:
		return n.AsNewExpression().Expression
	}
	return nil
}

func lspPrepareCallHierarchy(w *Workspace, check *checker.Checker, sf *ast.SourceFile, line, character int, fallbackURI string) []CallHierarchyItem {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := findNodeStrictlyAtPosition(sf, pos)
	if node == nil {
		node = tsfghir.FindNodeAtPosition(sf, pos)
	}
	if node == nil {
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
	if !isCallableDeclNode(decl) {
		return nil
	}
	item := makeCallHierarchyItem(w, decl, fallbackURI)
	if item == nil {
		return nil
	}
	return []CallHierarchyItem{*item}
}

func lspCallHierarchyIncomingCalls(w *Workspace, prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, item *CallHierarchyItem) []CallHierarchyIncomingCall {
	if item == nil {
		return []CallHierarchyIncomingCall{}
	}
	line, char := item.SelectionRange.Start.Line, item.SelectionRange.Start.Character
	if item.Data != nil {
		line, char = item.Data.Line, item.Data.Character
	}
	pos := lspOffsetFromLineChar(sf, line, char)
	node := findNodeStrictlyAtPosition(sf, pos)
	if node == nil {
		node = tsfghir.FindNodeAtPosition(sf, pos)
	}
	if node == nil {
		return []CallHierarchyIncomingCall{}
	}
	targetSym := resolveCanonicalSymbol(check, node)
	if targetSym == nil {
		return []CallHierarchyIncomingCall{}
	}

	type group struct {
		item   CallHierarchyItem
		ranges []Range
	}
	groups := map[string]*group{}
	var order []string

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
			if n.Kind == ast.KindCallExpression || n.Kind == ast.KindNewExpression {
				callee := calleeNodeOfCall(n)
				if callee != nil {
					if sym := resolveCanonicalSymbol(check, callee); sym == targetSym {
						caller := enclosingCallableDecl(n)
						if caller != nil {
							ci := makeCallHierarchyItem(w, caller, item.URI)
							if ci != nil {
								key := fmt.Sprintf("%s:%d:%d:%s", ci.URI, ci.SelectionRange.Start.Line, ci.SelectionRange.Start.Character, ci.Name)
								g := groups[key]
								if g == nil {
									g = &group{item: *ci}
									groups[key] = g
									order = append(order, key)
								}
								rNode := callee
								if callee.Kind == ast.KindPropertyAccessExpression {
									rNode = callee.AsPropertyAccessExpression().Name()
								}
								g.ranges = append(g.ranges, lspRangeFromNode(f, rNode))
							}
						}
					}
				}
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return false
			})
		}
		walk(f.AsNode())
	}

	sort.Strings(order)
	out := make([]CallHierarchyIncomingCall, 0, len(order))
	for _, k := range order {
		g := groups[k]
		out = append(out, CallHierarchyIncomingCall{From: g.item, FromRanges: g.ranges})
	}
	return out
}

func lspCallHierarchyOutgoingCalls(w *Workspace, check *checker.Checker, sf *ast.SourceFile, item *CallHierarchyItem) []CallHierarchyOutgoingCall {
	if item == nil {
		return []CallHierarchyOutgoingCall{}
	}
	line, char := item.SelectionRange.Start.Line, item.SelectionRange.Start.Character
	if item.Data != nil {
		line, char = item.Data.Line, item.Data.Character
	}
	pos := lspOffsetFromLineChar(sf, line, char)
	node := findNodeStrictlyAtPosition(sf, pos)
	if node == nil {
		node = tsfghir.FindNodeAtPosition(sf, pos)
	}
	if node == nil {
		return []CallHierarchyOutgoingCall{}
	}
	targetSym := resolveCanonicalSymbol(check, node)
	if targetSym == nil {
		return []CallHierarchyOutgoingCall{}
	}
	decl := targetSym.ValueDeclaration
	if decl == nil && len(targetSym.Declarations) > 0 {
		decl = targetSym.Declarations[0]
	}
	if decl == nil {
		return []CallHierarchyOutgoingCall{}
	}
	var body *ast.Node
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		body = decl.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = decl.AsMethodDeclaration().Body
	case ast.KindConstructor:
		body = decl.AsConstructorDeclaration().Body
	case ast.KindGetAccessor:
		body = decl.AsGetAccessorDeclaration().Body
	case ast.KindSetAccessor:
		body = decl.AsSetAccessorDeclaration().Body
	case ast.KindVariableDeclaration:
		init := decl.AsVariableDeclaration().Initializer
		if init != nil && init.Kind == ast.KindArrowFunction {
			body = init.AsArrowFunction().Body
		} else if init != nil && init.Kind == ast.KindFunctionExpression {
			body = init.AsFunctionExpression().Body
		}
	}
	if body == nil {
		return []CallHierarchyOutgoingCall{}
	}

	type group struct {
		item   CallHierarchyItem
		ranges []Range
	}
	groups := map[string]*group{}
	var order []string
	declSF := ast.GetSourceFileOfNode(decl)

	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if n != body && (n.Kind == ast.KindFunctionDeclaration || n.Kind == ast.KindClassDeclaration) {
			return
		}
		if n.Kind == ast.KindCallExpression || n.Kind == ast.KindNewExpression {
			callee := calleeNodeOfCall(n)
			if callee != nil {
				if sym := resolveCanonicalSymbol(check, callee); sym != nil {
					cDecl := sym.ValueDeclaration
					if cDecl == nil && len(sym.Declarations) > 0 {
						cDecl = sym.Declarations[0]
					}
					if cDecl != nil && isCallableDeclNode(cDecl) {
						cSF := ast.GetSourceFileOfNode(cDecl)
						if cSF != nil && !prelude.IsPath(cSF.FileName()) {
							ci := makeCallHierarchyItem(w, cDecl, item.URI)
							if ci != nil {
								key := fmt.Sprintf("%s:%d:%d:%s", ci.URI, ci.SelectionRange.Start.Line, ci.SelectionRange.Start.Character, ci.Name)
								g := groups[key]
								if g == nil {
									g = &group{item: *ci}
									groups[key] = g
									order = append(order, key)
								}
								rNode := callee
								if callee.Kind == ast.KindPropertyAccessExpression {
									rNode = callee.AsPropertyAccessExpression().Name()
								}
								g.ranges = append(g.ranges, lspRangeFromNode(declSF, rNode))
							}
						}
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(body)

	sort.Strings(order)
	out := make([]CallHierarchyOutgoingCall, 0, len(order))
	for _, k := range order {
		g := groups[k]
		out = append(out, CallHierarchyOutgoingCall{To: g.item, FromRanges: g.ranges})
	}
	return out
}
