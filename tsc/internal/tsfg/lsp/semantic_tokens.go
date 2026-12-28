// SPDX-License-Identifier: Apache-2.0
// LSP textDocument/semanticTokens/full encoder covering tsfg decorators, types, callables, fields, params, locals, and readonly/mut modifiers.
package lsp

import (
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

// SemanticTokenTypes defines the authoritative legend order published in serverCapabilities.
var SemanticTokenTypes = []string{
	"namespace",
	"type",
	"class",
	"enum",
	"interface",
	"struct",
	"typeParameter",
	"parameter",
	"variable",
	"property",
	"enumMember",
	"function",
	"method",
	"decorator",
}

// SemanticTokenModifiers defines the authoritative modifier bitset order published in serverCapabilities.
var SemanticTokenModifiers = []string{
	"declaration",
	"readonly",
	"static",
	"modification",
	"defaultLibrary",
}

const (
	semTokNamespace     = 0
	semTokType          = 1
	semTokClass         = 2
	semTokEnum          = 3
	semTokInterface     = 4
	semTokStruct        = 5
	semTokTypeParameter = 6
	semTokParameter     = 7
	semTokVariable      = 8
	semTokProperty      = 9
	semTokEnumMember    = 10
	semTokFunction      = 11
	semTokMethod        = 12
	semTokDecorator     = 13

	semModDeclaration    = 1 << 0
	semModReadonly       = 1 << 1
	semModStatic         = 1 << 2
	semModModification   = 1 << 3
	semModDefaultLibrary = 1 << 4
)

// SemanticTokens represents an LSP SemanticTokens response payload.
type SemanticTokens struct {
	Data []int `json:"data"`
}

// SemanticTokensLegend is advertised in serverCapabilities.semanticTokensProvider.
func SemanticTokensLegend() map[string]any {
	return map[string]any{
		"tokenTypes":     SemanticTokenTypes,
		"tokenModifiers": SemanticTokenModifiers,
	}
}

type rawSemToken struct {
	line      int
	character int
	length    int
	tokenType int
	modifiers int
}

func isDeclName(decl, node *ast.Node) bool {
	if decl == nil || node == nil {
		return false
	}
	return decl.Name() == node
}

func hasModifierKind(node *ast.Node, kind ast.Kind) bool {
	if node == nil {
		return false
	}
	mods := node.Modifiers()
	if mods == nil {
		return false
	}
	for _, m := range mods.Nodes {
		if m.Kind == kind {
			return true
		}
	}
	return false
}

func isConstVarDecl(decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration {
		return false
	}
	if decl.Parent != nil && decl.Parent.Kind == ast.KindVariableDeclarationList {
		return decl.Parent.Flags&ast.NodeFlagsConst != 0
	}
	return false
}

func isStructLikeClass(check *checker.Checker, decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindClassDeclaration {
		return false
	}
	return lspHasDec(check, decl, "component", "tsfgComponent", "value", "tsfgValue", "abi", "coroutine")
}

func lspSemanticTokensFull(check *checker.Checker, sf *ast.SourceFile) *SemanticTokens {
	if sf == nil {
		return &SemanticTokens{Data: []int{}}
	}
	text := sf.Text()
	var tokens []rawSemToken
	addSpan := func(startByte, endByte, tokType, mods int) {
		if startByte < 0 || endByte <= startByte || endByte > len(text) {
			return
		}
		seg := text[startByte:endByte]
		if strings.ContainsAny(seg, "\r\n") {
			return
		}
		pos := lspPositionFromOffset(sf, startByte)
		u16Len := lspUTF16Len(seg)
		if u16Len <= 0 {
			return
		}
		tokens = append(tokens, rawSemToken{
			line:      pos.Line,
			character: pos.Character,
			length:    u16Len,
			tokenType: tokType,
			modifiers: mods,
		})
	}
	addNode := func(n *ast.Node, tokType, mods int) {
		if n == nil {
			return
		}
		start := lspTokenStartOffset(sf, n)
		addSpan(start, n.End(), tokType, mods)
	}

	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if n.Kind == ast.KindDecorator {
			dec := n.AsDecorator()
			if dec != nil && dec.Expression != nil {
				start := lspTokenStartOffset(sf, n)
				expr := dec.Expression
				if expr.Kind == ast.KindCallExpression {
					expr = expr.AsCallExpression().Expression
				}
				if expr != nil && expr.Kind == ast.KindIdentifier {
					addSpan(start, expr.End(), semTokDecorator, 0)
				} else if expr != nil && expr.Kind == ast.KindPropertyAccessExpression {
					addSpan(start, expr.End(), semTokDecorator, 0)
				}
			}
			// Still traverse call arguments inside `@stage(...)`, `@interpreted(...)`, etc.
			if dec != nil && dec.Expression != nil && dec.Expression.Kind == ast.KindCallExpression {
				ce := dec.Expression.AsCallExpression()
				if ce.Arguments != nil {
					for _, arg := range ce.Arguments.Nodes {
						walk(arg)
					}
				}
			}
			return
		}

		if n.Kind == ast.KindIdentifier || n.Kind == ast.KindPrivateIdentifier {
			tokType := -1
			mods := 0
			sym := resolveCanonicalSymbol(check, n)
			var decl *ast.Node
			if sym != nil {
				decl = sym.ValueDeclaration
				if decl == nil && len(sym.Declarations) > 0 {
					decl = sym.Declarations[0]
				}
			}

			// Handle type references to tsfg scalars even when resolved to prelude aliases.
			if n.Kind == ast.KindIdentifier && prelude.ScalarTypes[n.Text()] &&
				(n.Parent != nil && n.Parent.Kind == ast.KindTypeReference) {
				tokType = semTokType
				mods |= semModDefaultLibrary
			} else if decl != nil {
				if df := ast.GetSourceFileOfNode(decl); df != nil && prelude.IsPath(df.FileName()) {
					mods |= semModDefaultLibrary
				}
				if isDeclName(decl, n) {
					mods |= semModDeclaration
				}
				switch decl.Kind {
				case ast.KindModuleDeclaration:
					tokType = semTokNamespace
				case ast.KindClassDeclaration, ast.KindClassExpression:
					if isStructLikeClass(check, decl) {
						tokType = semTokStruct
					} else {
						tokType = semTokClass
					}
				case ast.KindInterfaceDeclaration:
					tokType = semTokInterface
				case ast.KindEnumDeclaration:
					tokType = semTokEnum
				case ast.KindEnumMember:
					tokType = semTokEnumMember
					mods |= semModReadonly
				case ast.KindTypeAliasDeclaration:
					tokType = semTokType
				case ast.KindTypeParameter:
					tokType = semTokTypeParameter
				case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
					tokType = semTokFunction
				case ast.KindMethodDeclaration, ast.KindMethodSignature:
					tokType = semTokMethod
					if hasModifierKind(decl, ast.KindStaticKeyword) {
						mods |= semModStatic
					}
				case ast.KindPropertyDeclaration, ast.KindPropertySignature, ast.KindGetAccessor, ast.KindSetAccessor:
					tokType = semTokProperty
					if hasModifierKind(decl, ast.KindStaticKeyword) {
						mods |= semModStatic
					}
					if hasModifierKind(decl, ast.KindReadonlyKeyword) || decl.Kind == ast.KindGetAccessor {
						mods |= semModReadonly
					} else {
						mods |= semModModification
					}
				case ast.KindParameter:
					tokType = semTokParameter
					if pType := decl.AsParameterDeclaration().Type; pType != nil {
						pt := strings.TrimSpace(text[lspTokenStartOffset(sf, pType):pType.End()])
						if strings.HasPrefix(pt, "Read<") || strings.HasPrefix(pt, "Readonly<") || strings.HasPrefix(pt, "ReadSpan<") || strings.HasPrefix(pt, "ReadScratchSpan<") {
							mods |= semModReadonly
						} else if strings.HasPrefix(pt, "Write<") || strings.HasPrefix(pt, "Span<") || strings.HasPrefix(pt, "ScratchSpan<") {
							mods |= semModModification
						}
					}
				case ast.KindVariableDeclaration, ast.KindBindingElement:
					tokType = semTokVariable
					if isConstVarDecl(decl) {
						mods |= semModReadonly
					} else {
						mods |= semModModification
					}
				case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
					tokType = semTokProperty
				}
			}

			if tokType >= 0 {
				addNode(n, tokType, mods)
				return
			}
		}

		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(sf.AsNode())

	sort.Slice(tokens, func(i, j int) bool {
		if tokens[i].line != tokens[j].line {
			return tokens[i].line < tokens[j].line
		}
		if tokens[i].character != tokens[j].character {
			return tokens[i].character < tokens[j].character
		}
		return tokens[i].length > tokens[j].length
	})

	data := make([]int, 0, len(tokens)*5)
	prevLine := 0
	prevChar := 0
	lastLine := -1
	lastChar := -1
	for _, tok := range tokens {
		if tok.line == lastLine && tok.character == lastChar {
			continue
		}
		deltaLine := tok.line - prevLine
		deltaChar := tok.character
		if deltaLine == 0 {
			deltaChar = tok.character - prevChar
		}
		if deltaLine < 0 || deltaChar < 0 {
			continue
		}
		data = append(data, deltaLine, deltaChar, tok.length, tok.tokenType, tok.modifiers)
		prevLine = tok.line
		prevChar = tok.character
		lastLine = tok.line
		lastChar = tok.character
	}
	return &SemanticTokens{Data: data}
}
