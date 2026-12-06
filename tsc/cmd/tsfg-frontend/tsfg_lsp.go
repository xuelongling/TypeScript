// SPDX-License-Identifier: Apache-2.0
// Real TypeScript 7.0.2 Language Service Backend (`--tsfg-lsp-v1`) for tsfg-lsp.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
)

type tsfgLspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type tsfgLspRange struct {
	Start tsfgLspPosition `json:"start"`
	End   tsfgLspPosition `json:"end"`
}

type tsfgLspLocation struct {
	File  string       `json:"file"`
	Range tsfgLspRange `json:"range"`
}

type tsfgLspDiagnostic struct {
	Code     string       `json:"code"`
	RuleID   string       `json:"ruleId,omitempty"`
	Message  string       `json:"message"`
	Range    tsfgLspRange `json:"range"`
	Severity int          `json:"severity"` // 1=Error, 2=Warning, 3=Info
	Source   string       `json:"source"`
}

type tsfgLspHover struct {
	Contents string        `json:"contents"`
	Range    *tsfgLspRange `json:"range,omitempty"`
}

type tsfgLspCompletionItem struct {
	Label  string `json:"label"`
	Kind   int    `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

type tsfgLspDocumentSymbol struct {
	Name           string                  `json:"name"`
	Detail         string                  `json:"detail,omitempty"`
	Kind           int                     `json:"kind"`
	Range          tsfgLspRange            `json:"range"`
	SelectionRange tsfgLspRange            `json:"selectionRange"`
	Children       []tsfgLspDocumentSymbol `json:"children,omitempty"`
}

type tsfgLspParamInfo struct {
	Label string `json:"label"`
}

type tsfgLspSignatureInfo struct {
	Label      string             `json:"label"`
	Parameters []tsfgLspParamInfo `json:"parameters"`
}

type tsfgLspSignatureHelp struct {
	Signatures      []tsfgLspSignatureInfo `json:"signatures"`
	ActiveSignature int                    `json:"activeSignature"`
	ActiveParameter int                    `json:"activeParameter"`
}

type tsfgLspRequest struct {
	Action         string            `json:"action"` // "diagnostics", "hover", "definition", "completion", "documentSymbol", "signatureHelp", "references"
	File           string            `json:"file"`
	Files          map[string]string `json:"files"`
	Line           int               `json:"line,omitempty"`
	Character      int               `json:"character,omitempty"`
	PrevSignatures map[string]string `json:"prevSignatures,omitempty"`
}

type tsfgLspResponse struct {
	Status        string                  `json:"status"`
	Diagnostics   []tsfgLspDiagnostic     `json:"diagnostics,omitempty"`
	Hover         *tsfgLspHover           `json:"hover,omitempty"`
	Definition    *tsfgLspLocation        `json:"definition,omitempty"`
	Completions   []tsfgLspCompletionItem `json:"completions,omitempty"`
	Symbols       []tsfgLspDocumentSymbol `json:"symbols,omitempty"`
	SignatureHelp *tsfgLspSignatureHelp   `json:"signatureHelp,omitempty"`
	References    []tsfgLspLocation       `json:"references,omitempty"`
	Signatures    map[string]string       `json:"signatures,omitempty"`
	Error         string                  `json:"error,omitempty"`
}

func lspWriteJSON(output io.Writer, resp tsfgLspResponse) error {
	encoded, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = output.Write(encoded)
	return err
}

func lspHasDec(check *checker.Checker, node *ast.Node, names ...string) bool {
	decs, _ := extractOwnedDecorators(check, node)
	for _, n := range names {
		if hasDecorator(decs, n) {
			return true
		}
	}
	return false
}

func lspPropNameText(node *ast.Node) string {
	if node == nil {
		return ""
	}
	if s, ok := safePropNameText(node); ok {
		return s
	}
	return "<computed>"
}

// readBoundedLine reads a newline-delimited record while capping buffered memory at maxBytes.
// Any bytes beyond maxBytes are streamed and discarded until '\n' or EOF without allocating RAM.
func readBoundedLine(reader *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	for {
		frag, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > maxBytes {
				tooLong = true
				buf = nil // release accumulated buffer immediately
			} else if len(frag) > 0 {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return buf, tooLong, err
	}
}

func runTsfgLspV1(ctx context.Context, input io.Reader, output io.Writer, serve bool) error {
	if !serve {
		raw, err := io.ReadAll(io.LimitReader(input, tsfgMaxHirRequestBytes+1))
		if err != nil {
			return lspWriteJSON(output, tsfgLspResponse{Status: "error", Error: fmt.Sprintf("failed to read stdin: %v", err)})
		}
		if len(raw) > tsfgMaxHirRequestBytes {
			return lspWriteJSON(output, tsfgLspResponse{Status: "error", Error: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfgMaxHirRequestBytes)})
		}
		var req tsfgLspRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return lspWriteJSON(output, tsfgLspResponse{Status: "error", Error: err.Error()})
		}
		resp := handleTsfgLspRequest(ctx, &req)
		return lspWriteJSON(output, resp)
	}

	// Persistent line-delimited JSON server mode with strictly bounded per-line memory.
	reader := bufio.NewReaderSize(input, 64*1024)
	for {
		line, tooLong, err := readBoundedLine(reader, tsfgMaxHirRequestBytes)
		if tooLong {
			if werr := lspWriteJSON(output, tsfgLspResponse{Status: "error", Error: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfgMaxHirRequestBytes)}); werr != nil {
				return werr
			}
		} else if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var req tsfgLspRequest
				if jerr := json.Unmarshal([]byte(trimmed), &req); jerr != nil {
					if werr := lspWriteJSON(output, tsfgLspResponse{Status: "error", Error: jerr.Error()}); werr != nil {
						return werr
					}
				} else {
					resp := handleTsfgLspRequest(ctx, &req)
					if werr := lspWriteJSON(output, resp); werr != nil {
						return werr
					}
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func handleTsfgLspRequest(ctx context.Context, req *tsfgLspRequest) tsfgLspResponse {
	if len(req.Files) == 0 {
		return tsfgLspResponse{Status: "error", Error: "files map is empty"}
	}
	hirFiles := make([]inputFile, 0, len(req.Files))
	var paths []string
	for k := range req.Files {
		paths = append(paths, k)
	}
	sort.Strings(paths)
	for _, k := range paths {
		hirFiles = append(hirFiles, inputFile{Path: k, Content: req.Files[k]})
	}
	targetFile := req.File
	if req.File != "" {
		if !isInvalidVirtualFilePath(req.File) {
			targetFile = normalizeVirtualPath(req.File)
		}
	} else if len(paths) > 0 {
		if !isInvalidVirtualFilePath(paths[0]) {
			targetFile = normalizeVirtualPath(paths[0])
		} else {
			targetFile = paths[0]
		}
	}

	prog, fileMap, preDiags := buildTsfgProgram(tsfgHirRequest{
		RootFile: targetFile,
		Files:    hirFiles,
	})
	sf := lookupFileMap(fileMap, targetFile)
	if sf == nil && req.File == "" && len(paths) > 0 && !isInvalidVirtualFilePath(paths[0]) {
		sf = lookupFileMap(fileMap, normalizeVirtualPath(paths[0]))
	}
	if sf != nil {
		targetFile = sf.FileName()
	}
	preDiagMatchesTarget := func(diagFile, resolvedTarget string) bool {
		if diagFile == "" {
			return req.File == ""
		}
		if diagFile == resolvedTarget || (req.File != "" && diagFile == req.File) {
			return true
		}
		if !isInvalidVirtualFilePath(diagFile) && !isInvalidVirtualFilePath(resolvedTarget) {
			np := normalizeVirtualPath(diagFile)
			if sameVirtualPath(np, resolvedTarget) {
				return true
			}
			if isWindowsDrivePath(resolvedTarget) && !isWindowsDrivePath(np) {
				winNp := normalizeVirtualPath(resolvedTarget[:2] + "/" + strings.TrimPrefix(np, "/"))
				if sameVirtualPath(winNp, resolvedTarget) {
					return true
				}
			}
		}
		return false
	}
	if sf == nil {
		isDiagAction := req.Action == "" || req.Action == "diagnostics"
		reqFilePresent := req.File == ""
		if !reqFilePresent {
			for _, k := range paths {
				if k == req.File || (!isInvalidVirtualFilePath(k) && !isInvalidVirtualFilePath(req.File) && sameVirtualPath(normalizeVirtualPath(k), targetFile)) {
					reqFilePresent = true
					break
				}
			}
		}
		if reqFilePresent && isDiagAction && len(preDiags) > 0 {
			var diags []tsfgLspDiagnostic
			for _, pd := range preDiags {
				if req.File != "" && !preDiagMatchesTarget(pd.Span.File, targetFile) {
					continue
				}
				diags = append(diags, tsfgLspDiagnostic{
					Code: pd.Code, RuleID: pd.RuleID, Message: pd.Message, Severity: 1, Source: "tsfg-lsp",
				})
			}
			if len(diags) > 0 {
				return tsfgLspResponse{Status: "ok", Diagnostics: diags}
			}
		}
		return tsfgLspResponse{Status: "error", Error: "failed to resolve target file in TypeScript program"}
	}
	switch req.Action {
	case "", "diagnostics":
		// Reuse the single already-built Program via compileTsfgHirWithProgram so IDE diagnostics
		// are 100% identical to the real compiler without constructing a duplicate Program!
		hirResp := compileTsfgHirWithProgram(ctx, prog, fileMap, tsfgHirRequest{
			RootFile: targetFile,
			Files:    hirFiles,
		}, true)
		var diags []tsfgLspDiagnostic
		seenDiag := map[string]bool{}
		addDiag := func(d tsfgLspDiagnostic) {
			k := fmt.Sprintf("%s:%d:%d:%s", d.Code, d.Range.Start.Line, d.Range.Start.Character, d.Message)
			if seenDiag[k] {
				return
			}
			seenDiag[k] = true
			diags = append(diags, d)
		}
		for _, pd := range preDiags {
			if !preDiagMatchesTarget(pd.Span.File, sf.FileName()) {
				continue
			}
			addDiag(tsfgLspDiagnostic{
				Code: pd.Code, RuleID: pd.RuleID, Message: pd.Message, Range: lspRangeFromSpan(pd.Span), Severity: 1, Source: "tsfg-lsp",
			})
		}
		for _, hd := range hirResp.Diagnostics {
			if hd.Span.File != "" && hd.Span.File != sf.FileName() {
				continue
			}
			sev := 1
			if hd.Severity == "warning" {
				sev = 2
			}
			addDiag(tsfgLspDiagnostic{
				Code: hd.Code, RuleID: hd.RuleID, Message: hd.Message, Range: lspRangeFromSpan(hd.Span), Severity: sev, Source: "tsfg-lsp",
			})
		}
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		anySyntaxBroken := false
		for _, pf := range prog.GetSourceFiles() {
			if pf != nil && !isTsfgPreludePath(pf.FileName()) && len(prog.GetSyntacticDiagnostics(ctx, pf)) > 0 {
				anySyntaxBroken = true
				break
			}
		}
		hir := newLspHirResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		sigs, hrWarnings := lspCollectHotReloadSignatures(hir, check, sf, prog.GetSyntacticDiagnostics(ctx, sf), anySyntaxBroken, req.PrevSignatures, hirResp.Program)
		for _, w := range hrWarnings {
			addDiag(w)
		}
		sort.Slice(diags, func(i, j int) bool {
			if diags[i].Range.Start.Line != diags[j].Range.Start.Line {
				return diags[i].Range.Start.Line < diags[j].Range.Start.Line
			}
			if diags[i].Range.Start.Character != diags[j].Range.Start.Character {
				return diags[i].Range.Start.Character < diags[j].Range.Start.Character
			}
			return diags[i].Code < diags[j].Code
		})
		return tsfgLspResponse{Status: "ok", Diagnostics: diags, Signatures: sigs}
	case "hover":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := newLspHirResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return tsfgLspResponse{Status: "ok", Hover: lspHover(hir, check, sf, req.Line, req.Character)}
	case "definition":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		return tsfgLspResponse{Status: "ok", Definition: lspDefinition(check, sf, req.Line, req.Character)}
	case "completion":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := newLspHirResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return tsfgLspResponse{Status: "ok", Completions: lspCompletion(hir, prog, check, sf, req.Line, req.Character)}
	case "documentSymbol":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := newLspHirResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return tsfgLspResponse{Status: "ok", Symbols: lspDocumentSymbols(hir, check, sf)}
	case "signatureHelp":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := newLspHirResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return tsfgLspResponse{Status: "ok", SignatureHelp: lspSignatureHelp(hir, check, sf, req.Line, req.Character)}
	case "references":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		return tsfgLspResponse{Status: "ok", References: lspReferences(prog, check, sf, req.Line, req.Character)}
	default:
		return tsfgLspResponse{Status: "error", Error: "unknown LSP action: " + req.Action}
	}
}

func lspRangeFromSpan(sp tsfgHirSpan) tsfgLspRange {
	endCol := sp.EndCol
	if sp.EndLine == sp.StartLine && endCol <= sp.StartCol {
		endCol = sp.StartCol + 1
	}
	return tsfgLspRange{
		Start: tsfgLspPosition{Line: sp.StartLine, Character: sp.StartCol},
		End:   tsfgLspPosition{Line: sp.EndLine, Character: endCol},
	}
}

func lspRangeFromNode(sf *ast.SourceFile, node *ast.Node) tsfgLspRange {
	if sf == nil || node == nil {
		return tsfgLspRange{}
	}
	return lspRangeFromSpan(nodeHirSpan(sf, node))
}

func lspOffsetFromLineChar(sf *ast.SourceFile, line, character int) int {
	if sf == nil {
		return 0
	}
	text := sf.Text()
	if line < 0 {
		return 0
	}
	curLine := 0
	lineStart := 0
	for i := 0; i < len(text) && curLine < line; {
		if text[i] == '\n' {
			curLine++
			i++
			lineStart = i
			continue
		}
		if text[i] == '\r' {
			if i+1 < len(text) && text[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			curLine++
			lineStart = i
			continue
		}
		if text[i] >= 0x80 {
			r, size := utf8.DecodeRuneInString(text[i:])
			if r == '\u2028' || r == '\u2029' {
				curLine++
				i += size
				lineStart = i
				continue
			}
			i += size
			continue
		}
		i++
	}
	if curLine < line {
		return len(text)
	}
	// Advance by UTF-16 code units along the line using safe UTF-8 rune decoding.
	utf16Col := 0
	pos := lineStart
	for pos < len(text) && text[pos] != '\n' && text[pos] != '\r' && utf16Col < character {
		r, size := utf8.DecodeRuneInString(text[pos:])
		if size <= 0 || r == '\u2028' || r == '\u2029' {
			break
		}
		pos += size
		if r > 0xFFFF {
			utf16Col += 2
		} else {
			utf16Col++
		}
	}
	if pos > len(text) {
		pos = len(text)
	}
	return pos
}

func lspSplitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '(', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue // skip `->` and `=>` arrows
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

func lspStripOuterParens(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		matchedEnd := false
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(', '<', '[', '{':
				depth++
			case '>':
				if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
					continue
				}
				depth--
			case ')', ']', '}':
				depth--
				if depth == 0 && i == len(s)-1 {
					matchedEnd = true
				}
			}
			if depth == 0 && i < len(s)-1 {
				break
			}
		}
		if !matchedEnd {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func lspNormalizeTypeText(s string) string {
	return lspNormalizeTypeTextDepth(s, 0, false)
}

func lspIsParamNameLhs(lhs string) bool {
	lhs = strings.TrimSpace(lhs)
	lhs = strings.TrimPrefix(lhs, "...")
	lhs = strings.TrimSpace(lhs)
	lhs = strings.TrimSuffix(lhs, "?")
	lhs = strings.TrimSpace(lhs)
	if lhs == "" {
		return false
	}
	if (strings.HasPrefix(lhs, "{") && strings.HasSuffix(lhs, "}")) || (strings.HasPrefix(lhs, "[") && strings.HasSuffix(lhs, "]")) {
		return true
	}
	for i := 0; i < len(lhs); i++ {
		ch := lhs[i]
		if i == 0 && ch >= '0' && ch <= '9' {
			return false
		}
		if !lspIsWordByte(ch) {
			return false
		}
	}
	return true
}

func lspStripParamNamePrefix(p string, allowInternalTokens bool) (string, bool) {
	p = strings.TrimSpace(p)
	if colon := lspFindTopLevelColon(p); colon >= 0 && (!allowInternalTokens || !lspIsInternalHirTypeToken(p, colon)) {
		lhs := strings.TrimSpace(p[:colon])
		if lspIsParamNameLhs(lhs) {
			isOpt := strings.HasSuffix(lhs, "?")
			return strings.TrimSpace(p[colon+1:]), isOpt
		}
	}
	return p, false
}

func lspNormalizeHotReloadParam(p string) string {
	p, isOpt := lspStripParamNamePrefix(p, true)
	if isOpt {
		p = lspNormalizeTypeTextDepth(p, 0, true) + "|undefined"
	}
	return lspNormalizeTypeTextDepth(p, 0, true)
}

func lspSplitGenericSigPrefix(sig string) (string, string) {
	sig = strings.TrimSpace(sig)
	if !strings.HasPrefix(sig, "<") {
		return "", sig
	}
	depth := 0
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case '<':
			depth++
		case '>':
			if i > 0 && sig[i-1] == '=' {
				continue
			}
			depth--
			if depth == 0 {
				return strings.TrimSpace(sig[:i+1]), strings.TrimSpace(sig[i+1:])
			}
		}
	}
	return "", sig
}

func lspNormalizeHotReloadSig(sig string) string {
	tpPrefix, rest := lspSplitGenericSigPrefix(sig)
	ps, rt, ok := lspParseSigParts(rest)
	if !ok {
		return lspNormalizeTypeTextDepth(sig, 0, true)
	}
	normPs := make([]string, len(ps))
	for i, p := range ps {
		normPs[i] = lspNormalizeHotReloadParam(p)
	}
	return tpPrefix + formatFnSigType(normPs, lspNormalizeTypeTextDepth(rt, 0, true))
}

func lspNormalizeTypeTextDepth(s string, depth int, allowInternalTokens bool) string {
	s = strings.TrimSpace(s)
	if s == "" || depth > 12 {
		return s
	}
	s = lspStripOuterParens(s)
	// Parse TS arrow function types (`(x: i32) => i8 | undefined`, `(x: i32) => i8[]`) and HIR `fn(...)`
	// BEFORE union `|` splitting and trailing `[]` because `=>` has lower precedence than `|` and `[]` in TS!
	if strings.HasPrefix(s, "fn(") {
		if ps, rt, ok := parseFnSigType(s); ok {
			for i, p := range ps {
				ps[i] = lspNormalizeTypeTextDepth(p, depth+1, allowInternalTokens)
			}
			return formatFnSigType(ps, lspNormalizeTypeTextDepth(rt, depth+1, allowInternalTokens))
		}
	}
	if strings.HasPrefix(s, "(") {
		if closeParen, arrowIdx := lspFindTopLevelArrow(s); closeParen > 0 && arrowIdx > closeParen {
			paramsPart := strings.TrimSpace(s[1:closeParen])
			retPart := strings.TrimSpace(s[arrowIdx+2:])
			var pTypes []string
			if paramsPart != "" {
				for _, p := range lspSplitTopLevel(paramsPart, ',') {
					p, isOpt := lspStripParamNamePrefix(p, allowInternalTokens)
					if isOpt {
						p = lspNormalizeTypeTextDepth(p, depth+1, allowInternalTokens) + "|undefined"
					}
					pTypes = append(pTypes, lspNormalizeTypeTextDepth(p, depth+1, allowInternalTokens))
				}
			}
			return formatFnSigType(pTypes, lspNormalizeTypeTextDepth(retPart, depth+1, allowInternalTokens))
		}
	}
	// Top-level union canonicalization (`T | undefined` / `undefined | T` -> sorted `T|undefined`).
	if uParts := lspSplitTopLevel(s, '|'); len(uParts) > 1 {
		seen := map[string]bool{}
		normParts := make([]string, 0, len(uParts))
		for _, p := range uParts {
			np := lspNormalizeTypeTextDepth(p, depth+1, allowInternalTokens)
			if np != "" && !seen[np] {
				seen[np] = true
				normParts = append(normParts, np)
			}
		}
		sort.Strings(normParts)
		return strings.Join(normParts, "|")
	}
	// Canonicalize `readonly T[]` as `ReadonlyArray<T>` and `readonly [A, B]` / HIR `ro:[A,B]` as `readonly [A,B]`
	// (avoiding any colon in the canonical LSP tuple spelling so TS param `ro: [A, B]` never collides!).
	if rest, isRO := lspTrimReadonlyKeyword(s); isRO {
		norm := lspNormalizeTypeTextDepth(rest, depth+1, allowInternalTokens)
		if el, ok := parseGenericTypeArg(norm, "Array"); ok {
			return "ReadonlyArray<" + el + ">"
		}
		if strings.HasPrefix(norm, "[") && strings.HasSuffix(norm, "]") {
			return "readonly " + norm
		}
		return norm
	}
	if strings.HasPrefix(s, "ro:[") && strings.HasSuffix(s, "]") {
		return "readonly " + lspNormalizeTypeTextDepth(s[3:], depth+1, allowInternalTokens)
	}
	// Trailing `[]` array shorthand -> canonical `Array<T>` matching HIR (bare `[]` is an empty tuple!).
	if len(s) > 2 && strings.HasSuffix(s, "[]") {
		base := strings.TrimSpace(s[:len(s)-2])
		return "Array<" + lspNormalizeTypeTextDepth(base, depth+1, allowInternalTokens) + ">"
	}
	// Tuple `[A, B]` / named tuple `[a: A, b?: B]` -> `[A,B]` / `[A,B|undefined]`.
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "[]"
		}
		elems := lspSplitTopLevel(inner, ',')
		for i, el := range elems {
			el, isOpt := lspStripParamNamePrefix(el, allowInternalTokens)
			if !isOpt && strings.HasSuffix(el, "?") {
				isOpt = true
				el = strings.TrimSpace(el[:len(el)-1])
			}
			nel := lspNormalizeTypeTextDepth(el, depth+1, allowInternalTokens)
			if isOpt {
				nel = lspNormalizeTypeTextDepth(nel+"|undefined", depth+1, allowInternalTokens)
			}
			elems[i] = nel
		}
		return "[" + strings.Join(elems, ",") + "]"
	}
	// Generic `Name<A, B>` -> canonical `Name<A,B>` (preserving `ReadonlyArray<T>`).
	if lt := strings.IndexByte(s, '<'); lt > 0 && strings.HasSuffix(s, ">") {
		name := strings.TrimSpace(s[:lt])
		if !strings.ContainsAny(name, " ([{|") {
			inner := s[lt+1 : len(s)-1]
			args := lspSplitTopLevel(inner, ',')
			for i, a := range args {
				args[i] = lspNormalizeTypeTextDepth(a, depth+1, allowInternalTokens)
			}
			return name + "<" + strings.Join(args, ",") + ">"
		}
	}
	// Inline object type literal `{ b: number, a: boolean }` -> canonical sorted `{a:bool;b:f64}`.
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "{}"
		}
		var rawMembers []string
		mDepth := 0
		mStart := 0
		for i := 0; i < len(inner); i++ {
			switch inner[i] {
			case '(', '<', '[', '{':
				mDepth++
			case '>':
				if i > 0 && (inner[i-1] == '-' || inner[i-1] == '=') {
					continue
				}
				if mDepth > 0 {
					mDepth--
				}
			case ')', ']', '}':
				if mDepth > 0 {
					mDepth--
				}
			case ';', ',':
				if mDepth == 0 {
					if part := strings.TrimSpace(inner[mStart:i]); part != "" {
						rawMembers = append(rawMembers, part)
					}
					mStart = i + 1
				}
			}
		}
		if tail := strings.TrimSpace(inner[mStart:]); tail != "" {
			rawMembers = append(rawMembers, tail)
		}
		normParamList := func(pPart string) []string {
			var pNorms []string
			if pPart == "" {
				return pNorms
			}
			for _, mp := range lspSplitTopLevel(pPart, ',') {
				mp, mpOpt := lspStripParamNamePrefix(mp, allowInternalTokens)
				np := lspNormalizeTypeTextDepth(mp, depth+1, allowInternalTokens)
				if mpOpt {
					np = lspNormalizeTypeTextDepth(np+"|undefined", depth+1, allowInternalTokens)
				}
				pNorms = append(pNorms, np)
			}
			return pNorms
		}
		getterTypes := map[string]string{}
		setterTypes := map[string]string{}
		normMembers := make([]string, 0, len(rawMembers))
		for _, m := range rawMembers {
			if m == "..." {
				normMembers = append(normMembers, "...")
				continue
			}
			if colon := lspFindTopLevelColon(m); colon > 0 {
				lhs := strings.TrimSpace(m[:colon])
				rhs := strings.TrimSpace(m[colon+1:])
				if strings.HasPrefix(lhs, "get ") || strings.HasPrefix(lhs, "get\t") || strings.HasPrefix(lhs, "get\n") {
					gRest := strings.TrimSpace(lhs[len("get"):])
					if lp := strings.IndexByte(gRest, '('); lp > 0 && strings.HasSuffix(gRest, ")") {
						gName := strings.TrimSpace(gRest[:lp])
						if gName != "" {
							getterTypes[gName] = lspNormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
							continue
						}
					}
				}
				if lp := strings.IndexByte(lhs, '('); lp >= 0 && strings.HasSuffix(lhs, ")") {
					mName := strings.TrimSpace(lhs[:lp])
					pPart := strings.TrimSpace(lhs[lp+1 : len(lhs)-1])
					pNorms := normParamList(pPart)
					retNorm := lspNormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
					normMembers = append(normMembers, mName+"("+strings.Join(pNorms, ",")+"):"+retNorm)
					continue
				}
				roPrefix := ""
				if rest, isRO := lspTrimReadonlyKeyword(lhs); isRO {
					roPrefix = "readonly "
					lhs = rest
				}
				optSuffix := ""
				if strings.HasSuffix(lhs, "?") {
					optSuffix = "?"
					lhs = strings.TrimSpace(strings.TrimSuffix(lhs, "?"))
				}
				valNorm := lspNormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
				if optSuffix != "" {
					valNorm = lspNormalizeTypeTextDepth(valNorm+"|undefined", depth+1, allowInternalTokens)
				}
				normMembers = append(normMembers, roPrefix+lhs+optSuffix+":"+valNorm)
				continue
			}
			if strings.HasPrefix(m, "set ") || strings.HasPrefix(m, "set\t") || strings.HasPrefix(m, "set\n") {
				sRest := strings.TrimSpace(m[len("set"):])
				if lp := strings.IndexByte(sRest, '('); lp > 0 && strings.HasSuffix(sRest, ")") {
					sName := strings.TrimSpace(sRest[:lp])
					pPart := strings.TrimSpace(sRest[lp+1 : len(sRest)-1])
					pNorms := normParamList(pPart)
					if sName != "" {
						setterTypes[sName] = strings.Join(pNorms, ",")
						continue
					}
				}
			}
			normMembers = append(normMembers, lspNormalizeTypeTextDepth(m, depth+1, allowInternalTokens))
		}
		for gName, gt := range getterTypes {
			if _, hasSet := setterTypes[gName]; hasSet {
				normMembers = append(normMembers, gName+":"+gt)
			} else {
				normMembers = append(normMembers, "readonly "+gName+":"+gt)
			}
		}
		for sName, st := range setterTypes {
			if _, hasGet := getterTypes[sName]; !hasGet {
				normMembers = append(normMembers, "set "+sName+"("+st+")")
			}
		}
		sort.Strings(normMembers)
		return "{" + strings.Join(normMembers, ";") + "}"
	}
	return lspNormalizeTypeTextLeaf(s)
}

func lspIsInternalHirTypeToken(p string, colon int) bool {
	if colon <= 0 || colon+1 >= len(p) {
		return false
	}
	if p[colon-1] == ' ' || p[colon-1] == '\t' || p[colon+1] == ' ' || p[colon+1] == '\t' || p[colon+1] == '\n' || p[colon+1] == '\r' {
		return false
	}
	lhs := p[:colon]
	rhs := p[colon+1:]
	switch lhs {
	case "ro":
		if c2 := strings.IndexByte(rhs, ':'); c2 > 0 {
			return lspIsInternalHirTypeToken(rhs, c2)
		}
		return false
	case "struct_lit":
		end := len(rhs)
		for i := 0; i < len(rhs); i++ {
			switch rhs[i] {
			case '|', '&', '[', ']', ')', '>', ',', ' ', '\t':
				end = i
				goto checkHex
			}
		}
	checkHex:
		tok := rhs[:end]
		if len(tok) != 12 {
			return false
		}
		for i := 0; i < len(tok); i++ {
			ch := tok[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				return false
			}
		}
		return true
	case "type", "iface", "alias", "lsp_gen", "sym":
		if strings.HasPrefix(rhs, "/") {
			return strings.Contains(rhs[1:], ":")
		}
		if len(rhs) > 3 && ((rhs[0] >= 'a' && rhs[0] <= 'z') || (rhs[0] >= 'A' && rhs[0] <= 'Z')) && rhs[1] == ':' && (rhs[2] == '/' || rhs[2] == '\\') {
			return strings.Contains(rhs[3:], ":")
		}
		return false
	}
	return false
}

func lspTrimReadonlyKeyword(s string) (string, bool) {
	if len(s) > len("readonly") && strings.HasPrefix(s, "readonly") {
		switch s[len("readonly")] {
		case ' ', '\t', '\n', '\r':
			return strings.TrimSpace(s[len("readonly"):]), true
		}
	}
	return s, false
}

func lspFindTopLevelColon(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func lspIsWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func lspCollapseTypeWhitespace(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			prev := fields[i-1]
			if len(prev) > 0 && len(f) > 0 && lspIsWordByte(prev[len(prev)-1]) && lspIsWordByte(f[0]) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(f)
	}
	return b.String()
}

func lspNormalizeTypeTextLeaf(s string) string {
	norm := lspCollapseTypeWhitespace(s)
	switch norm {
	case "number":
		return "f64"
	case "boolean":
		return "bool"
	}
	return norm
}

func lspFindTopLevelArrow(s string) (int, int) {
	depth := 0
	for i := 0; i < len(s)-1; i++ {
		switch s[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
			if depth == 0 && s[i] == ')' {
				rest := strings.TrimSpace(s[i+1:])
				if strings.HasPrefix(rest, "=>") {
					idx := strings.Index(s[i+1:], "=>")
					if idx >= 0 {
						return i, i + 1 + idx
					}
				}
				return -1, -1
			}
		}
	}
	return -1, -1
}

// lspFormatType formats a TypeScript checker type preserving fixed-width tsfg scalar aliases
// (`i8`..`u64`, `isize`, `usize`, `f16`, `f32`, `f64`, `bool`) instead of erasing them to `number`/`boolean`.
func lspFormatType(check *checker.Checker, t *checker.Type) string {
	return lspFormatTypeDepth(check, t, 0)
}

func lspFormatTypeDepth(check *checker.Checker, t *checker.Type, depth int) string {
	if check == nil || t == nil || depth > 8 {
		return "unknown"
	}
	if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
		name := alias.Symbol().Name
		if tsfgScalarTypes[name] {
			return name
		}
		if name == "Readonly" || name == "DeepReadonly" {
			if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
				return name + "<" + lspFormatTypeDepth(check, aArgs[0], depth+1) + ">"
			}
		}
	}
	if sName, ok := check.TSFGPureScalarBrand(t); ok {
		return sName
	}
	if sName, extras, ok := check.TSFGExtractBrandComponents(t); ok && len(extras) > 0 {
		parts := make([]string, 0, 1+len(extras))
		parts = append(parts, sName)
		for _, ex := range extras {
			parts = append(parts, lspFormatTypeDepth(check, ex, depth+1))
		}
		return strings.Join(parts, " & ")
	}
	if t.IsIntersection() {
		parts := make([]string, 0, len(t.Types()))
		for _, m := range t.Types() {
			parts = append(parts, lspFormatTypeDepth(check, m, depth+1))
		}
		return strings.Join(parts, " & ")
	}
	if t.IsUnion() {
		parts := make([]string, 0, len(t.Types()))
		seen := map[string]bool{}
		for _, m := range t.Types() {
			s := lspFormatTypeDepth(check, m, depth+1)
			if _, arrowIdx := lspFindTopLevelArrow(s); arrowIdx > 0 {
				s = "(" + s + ")"
			}
			if !seen[s] {
				seen[s] = true
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " | ")
	}
	flags := t.Flags()
	switch {
	case flags&checker.TypeFlagsVoid != 0:
		return "void"
	case flags&checker.TypeFlagsUndefined != 0:
		return "undefined"
	case flags&checker.TypeFlagsNull != 0:
		return "null"
	case flags&checker.TypeFlagsNever != 0:
		return "never"
	case flags&checker.TypeFlagsUnknown != 0 || flags&checker.TypeFlagsAny != 0:
		return "unknown"
	case flags&checker.TypeFlagsBooleanLike != 0:
		return "bool"
	case flags&checker.TypeFlagsStringLike != 0:
		return "string"
	case flags&checker.TypeFlagsNumberLike != 0:
		return "f64"
	}
	if checker.IsTupleType(t) {
		tArgs := check.TSFGTypeArguments(t)
		elems := make([]string, len(tArgs))
		for i, a := range tArgs {
			elems[i] = lspFormatTypeDepth(check, a, depth+1)
		}
		res := "[" + strings.Join(elems, ", ") + "]"
		if check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "readonly " + res
		}
		return res
	}
	if check.IsArrayType(t) {
		elem := check.GetElementTypeOfArrayType(t)
		if check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ReadonlyArray<" + lspFormatTypeDepth(check, elem, depth+1) + ">"
		}
		return "Array<" + lspFormatTypeDepth(check, elem, depth+1) + ">"
	}
	if sym := t.Symbol(); sym != nil {
		if tArgs := check.TSFGTypeArguments(t); len(tArgs) > 0 {
			argStrs := make([]string, len(tArgs))
			for i, a := range tArgs {
				argStrs[i] = lspFormatTypeDepth(check, a, depth+1)
			}
			if sym.Name == "Array" {
				return "Array<" + argStrs[0] + ">"
			}
			if sym.Name == "ReadonlyArray" {
				return "ReadonlyArray<" + argStrs[0] + ">"
			}
			return sym.Name + "<" + strings.Join(argStrs, ", ") + ">"
		}
	}
	if callSigs := check.GetSignaturesOfType(t, checker.SignatureKindCall); len(callSigs) > 0 && t.Symbol() == nil {
		sig := callSigs[0]
		ps := make([]string, 0, len(sig.Parameters()))
		for _, p := range sig.Parameters() {
			pt := check.GetTypeOfSymbol(p)
			optMark := ""
			if p.ValueDeclaration != nil && p.ValueDeclaration.Kind == ast.KindParameter {
				pd := p.ValueDeclaration.AsParameterDeclaration()
				if pd.QuestionToken != nil && pd.Initializer == nil {
					optMark = "?"
				}
			} else if p.Flags&ast.SymbolFlagsOptional != 0 {
				optMark = "?"
			}
			ps = append(ps, p.Name+optMark+": "+lspFormatTypeDepth(check, pt, depth+1))
		}
		rt := lspFormatTypeDepth(check, check.GetReturnTypeOfSignature(sig), depth+1)
		return fmt.Sprintf("(%s) => %s", strings.Join(ps, ", "), rt)
	}
	return check.TypeToString(t)
}

func lspFormatDeclType(check *checker.Checker, sf *ast.SourceFile, typeNode *ast.Node, fallback *checker.Type) string {
	if typeNode != nil {
		return lspNormalizeTypeText(trimmedNodeText(sf, typeNode))
	}
	if fallback != nil {
		return lspNormalizeTypeText(lspFormatType(check, fallback))
	}
	return "unknown"
}

func inferUntypedNumericLiteralType(tok string, negated bool) string {
	if strings.ContainsAny(tok, ".eE") && !strings.HasPrefix(tok, "0x") && !strings.HasPrefix(tok, "0X") {
		return "f64"
	}
	if val, ok := parseExactIntLiteral(tok, negated); !ok || !checkIntLiteralInRange(val, "i32") {
		return "unknown"
	}
	return "i32"
}

func lspInferUntypedLiteralType(sf *ast.SourceFile, initNode *ast.Node) string {
	if sf == nil || initNode == nil {
		return ""
	}
	for initNode.Kind == ast.KindParenthesizedExpression {
		initNode = initNode.AsParenthesizedExpression().Expression
	}
	switch initNode.Kind {
	case ast.KindNumericLiteral:
		return inferUntypedNumericLiteralType(trimmedNodeText(sf, initNode), false)
	case ast.KindPrefixUnaryExpression:
		pu := initNode.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindMinusToken && pu.Operand != nil {
			opnd := pu.Operand
			for opnd != nil && opnd.Kind == ast.KindParenthesizedExpression {
				opnd = opnd.AsParenthesizedExpression().Expression
			}
			if opnd != nil && opnd.Kind == ast.KindNumericLiteral {
				return inferUntypedNumericLiteralType(trimmedNodeText(sf, opnd), true)
			}
		}
	case ast.KindAsExpression:
		ae := initNode.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return ""
		}
		return trimmedNodeText(sf, ae.Type)
	case ast.KindTypeAssertionExpression:
		ta := initNode.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return ""
		}
		return trimmedNodeText(sf, ta.Type)
	case ast.KindArrayLiteralExpression:
		al := initNode.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) > 0 {
			first := lspInferUntypedLiteralType(sf, al.Elements.Nodes[0])
			if first != "" {
				allSame := true
				for _, el := range al.Elements.Nodes[1:] {
					if lspInferUntypedLiteralType(sf, el) != first {
						allSame = false
						break
					}
				}
				if allSame {
					return "Array<" + first + ">"
				}
			}
		}
	}
	return ""
}

func lspTypeParamsOfOwner(decl *ast.Node) []*ast.Node {
	if decl == nil {
		return nil
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindClassDeclaration:
			if cd := cur.AsClassDeclaration(); cd.TypeParameters != nil {
				return cd.TypeParameters.Nodes
			}
			return nil
		case ast.KindInterfaceDeclaration:
			if id := cur.AsInterfaceDeclaration(); id.TypeParameters != nil {
				return id.TypeParameters.Nodes
			}
			return nil
		}
	}
	return nil
}

func lspParseNamedGeneric(s string) (string, []string, bool) {
	s = strings.TrimSpace(lspStripOuterParens(s))
	lt := strings.IndexByte(s, '<')
	if lt <= 0 || !strings.HasSuffix(s, ">") {
		return "", nil, false
	}
	base := strings.TrimSpace(s[:lt])
	if base == "" || strings.ContainsAny(base, " ([{|") {
		return "", nil, false
	}
	inner := strings.TrimSpace(s[lt+1 : len(s)-1])
	if inner == "" {
		return base, nil, true
	}
	return base, lspSplitTopLevel(inner, ','), true
}

func lspMatchTypePattern(pattern, actual string, tpSet map[string]bool, out map[string]string) {
	lspMatchTypePatternDepth(pattern, actual, tpSet, out, false, 0)
}

func lspMatchTypePatternDepth(pattern, actual string, tpSet map[string]bool, out map[string]string, allowUnknown bool, depth int) {
	if depth > 10 || pattern == "" || actual == "" || (actual == "unknown" && !allowUnknown) {
		return
	}
	p := lspNormalizeTypeText(pattern)
	a := lspNormalizeTypeText(actual)
	if p == "" || a == "" || (a == "unknown" && !allowUnknown) {
		return
	}
	if tpSet[p] {
		if out[p] == "" {
			out[p] = a
		}
		return
	}
	// Strip optional/nullish union wrappers when matching single non-nullish arm
	pNonNull := removeNullishUnion(p)
	aNonNull := removeNullishUnion(a)
	if pNonNull != p && pNonNull != "" && pNonNull != "never" {
		lspMatchTypePatternDepth(pNonNull, aNonNull, tpSet, out, allowUnknown, depth+1)
		return
	}
	if e1, ok1 := extractIndexableElem(p); ok1 {
		if e2, ok2 := extractIndexableElem(a); ok2 {
			lspMatchTypePatternDepth(e1, e2, tpSet, out, allowUnknown, depth+1)
			return
		}
		if tup := parseTupleTypes(a); len(tup) > 0 {
			lspMatchTypePatternDepth(e1, canonicalUnion(tup), tpSet, out, allowUnknown, depth+1)
			return
		}
	}
	if t1 := parseTupleTypes(p); len(t1) > 0 {
		if t2 := parseTupleTypes(a); len(t2) == len(t1) {
			for i := range t1 {
				lspMatchTypePatternDepth(t1[i], t2[i], tpSet, out, allowUnknown, depth+1)
			}
			return
		}
	}
	if p1, r1, ok1 := parseFnSigType(p); ok1 {
		if p2, r2, ok2 := parseFnSigType(a); ok2 {
			for i := 0; i < len(p1) && i < len(p2); i++ {
				lspMatchTypePatternDepth(p1[i], p2[i], tpSet, out, allowUnknown, depth+1)
			}
			lspMatchTypePatternDepth(r1, r2, tpSet, out, allowUnknown, depth+1)
			return
		}
	}
	if b1, args1, ok1 := lspParseNamedGeneric(p); ok1 {
		if b2, args2, ok2 := lspParseNamedGeneric(a); ok2 && b1 == b2 && len(args1) == len(args2) {
			for i := range args1 {
				lspMatchTypePatternDepth(args1[i], args2[i], tpSet, out, allowUnknown, depth+1)
			}
			return
		}
	}
	if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") && strings.HasPrefix(a, "{") && strings.HasSuffix(a, "}") {
		inner := strings.TrimSpace(p[1 : len(p)-1])
		for _, member := range lspSplitTopLevel(inner, ';') {
			member = strings.TrimSpace(member)
			if rest, isRO := lspTrimReadonlyKeyword(member); isRO {
				member = rest
			}
			colon := lspFindTopLevelColon(member)
			if colon <= 0 {
				continue
			}
			k := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(member[:colon]), "?"))
			vp := strings.TrimSpace(member[colon+1:])
			if va := lspLookupObjectTypeLitProp(a, k); va != "" {
				lspMatchTypePatternDepth(vp, va, tpSet, out, allowUnknown, depth+1)
			}
		}
	}
}

func lspFindCtorParams(check *checker.Checker, cd *ast.ClassDeclaration, depth int) ([]*ast.Node, *ast.SourceFile) {
	if cd == nil || depth > 8 {
		return nil, nil
	}
	if cd.Members != nil {
		for _, m := range cd.Members.Nodes {
			if m.Kind == ast.KindConstructor && m.AsConstructorDeclaration().Parameters != nil {
				return m.AsConstructorDeclaration().Parameters.Nodes, ast.GetSourceFileOfNode(m)
			}
		}
	}
	if cd.HeritageClauses != nil {
		for _, hc := range cd.HeritageClauses.Nodes {
			h := hc.AsHeritageClause()
			if h.Token == ast.KindExtendsKeyword && h.Types != nil {
				for _, bt := range h.Types.Nodes {
					ext := bt.AsExpressionWithTypeArguments()
					if ext == nil || ext.Expression == nil {
						continue
					}
					if sym := resolveCanonicalSymbol(check, ext.Expression); sym != nil {
						bDecl := sym.ValueDeclaration
						if bDecl == nil && len(sym.Declarations) > 0 {
							bDecl = sym.Declarations[0]
						}
						if bDecl != nil && bDecl.Kind == ast.KindClassDeclaration {
							if ps, bsf := lspFindCtorParams(check, bDecl.AsClassDeclaration(), depth+1); len(ps) > 0 {
								return ps, bsf
							}
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func lspExtractTypeArgTextsFromExpr(hir *hirCompiler, check *checker.Checker, expr *ast.Node) []string {
	if expr == nil {
		return nil
	}
	for expr != nil {
		switch expr.Kind {
		case ast.KindParenthesizedExpression:
			expr = expr.AsParenthesizedExpression().Expression
			continue
		case ast.KindNonNullExpression:
			expr = expr.AsNonNullExpression().Expression
			continue
		case ast.KindAsExpression:
			ae := expr.AsAsExpression()
			if !ast.IsConstTypeReference(ae.Type) {
				if args := lspExtractTypeArgTextsFromTypeNode(ast.GetSourceFileOfNode(expr), ae.Type); len(args) > 0 {
					return args
				}
			}
			expr = ae.Expression
			continue
		case ast.KindTypeAssertionExpression:
			ta := expr.AsTypeAssertion()
			if !ast.IsConstTypeReference(ta.Type) {
				if args := lspExtractTypeArgTextsFromTypeNode(ast.GetSourceFileOfNode(expr), ta.Type); len(args) > 0 {
					return args
				}
			}
			expr = ta.Expression
			continue
		}
		break
	}
	if expr == nil {
		return nil
	}
	sf := ast.GetSourceFileOfNode(expr)
	extractFromInferred := func(e *ast.Node) []string {
		if e == nil || hir == nil {
			return nil
		}
		eSF := ast.GetSourceFileOfNode(e)
		if t := removeNullishUnion(hir.lspInferExprType(eSF, e)); t != "" && t != "unknown" {
			t = lspDisplayHirType(hir, t)
			for unwrap := 0; unwrap < 8; unwrap++ {
				if strings.HasPrefix(t, "ro:deep:") {
					t = t[8:]
					continue
				}
				if strings.HasPrefix(t, "ro:") {
					t = t[3:]
					continue
				}
				if gName, gargs, ok := lspParseNamedGeneric(t); ok && len(gargs) == 1 &&
					(gName == "Readonly" || gName == "DeepReadonly" || gName == "Partial" || gName == "Required" || gName == "NonNullable") {
					t = strings.TrimSpace(gargs[0])
					continue
				}
				break
			}
			if _, gargs, ok := lspParseNamedGeneric(t); ok && len(gargs) > 0 {
				out := make([]string, len(gargs))
				for i, ga := range gargs {
					out[i] = lspDisplayHirType(hir, strings.TrimSpace(ga))
				}
				return out
			}
		}
		return nil
	}
	switch expr.Kind {
	case ast.KindNewExpression:
		ne := expr.AsNewExpression()
		if ne.TypeArguments != nil && len(ne.TypeArguments.Nodes) > 0 {
			out := make([]string, len(ne.TypeArguments.Nodes))
			for i, ta := range ne.TypeArguments.Nodes {
				out[i] = trimmedNodeText(sf, ta)
			}
			return out
		}
		// Infer fixed-width scalar type arguments for unannotated `new Box(5 as i8)` / `new Wrap([1 as i8])`!
		if sym := resolveCanonicalSymbol(check, ne.Expression); sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindClassDeclaration {
			cd := sym.ValueDeclaration.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				declSF := ast.GetSourceFileOfNode(sym.ValueDeclaration)
				tpNames := make([]string, len(cd.TypeParameters.Nodes))
				tpSet := map[string]bool{}
				for i, tp := range cd.TypeParameters.Nodes {
					if tp.Name() != nil {
						tpNames[i] = tp.Name().Text()
						tpSet[tpNames[i]] = true
					}
				}
				matched := map[string]string{}
				if ne.Arguments != nil {
					ctorParams, ctorSF := lspFindCtorParams(check, cd, 0)
					if ctorSF == nil {
						ctorSF = declSF
					}
					for i, arg := range ne.Arguments.Nodes {
						if i >= len(ctorParams) {
							break
						}
						pd := ctorParams[i].AsParameterDeclaration()
						if pd.Type == nil {
							continue
						}
						at := hir.lspInferExprType(sf, arg)
						if at == "" || at == "unknown" {
							at = lspInferArgTypeText(hir, check, sf, arg)
						}
						if at != "" && at != "unknown" {
							lspMatchTypePattern(trimmedNodeText(ctorSF, pd.Type), at, tpSet, matched)
						}
					}
				}
				inferred := make([]string, len(cd.TypeParameters.Nodes))
				subst := map[string]string{}
				anySet := false
				for i, tp := range cd.TypeParameters.Nodes {
					if v := matched[tpNames[i]]; v != "" {
						inferred[i] = lspDisplayHirType(hir, v)
						subst[tpNames[i]] = inferred[i]
						anySet = true
					} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil && declSF != nil {
						inferred[i] = lspSubstituteTypeText(trimmedNodeText(declSF, def), subst)
						subst[tpNames[i]] = inferred[i]
						anySet = true
					}
				}
				if anySet {
					return inferred
				}
			}
		}
	case ast.KindIdentifier:
		if sym := resolveCanonicalSymbol(check, expr); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if decl != nil {
				declSF := ast.GetSourceFileOfNode(decl)
				var tn *ast.Node
				var init *ast.Node
				switch decl.Kind {
				case ast.KindParameter:
					tn = decl.AsParameterDeclaration().Type
					init = decl.AsParameterDeclaration().Initializer
				case ast.KindVariableDeclaration:
					tn = decl.AsVariableDeclaration().Type
					init = decl.AsVariableDeclaration().Initializer
				case ast.KindPropertyDeclaration:
					tn = decl.AsPropertyDeclaration().Type
					init = decl.AsPropertyDeclaration().Initializer
				case ast.KindPropertySignature:
					tn = decl.AsPropertySignatureDeclaration().Type
				case ast.KindPropertyAssignment:
					init = decl.AsPropertyAssignment().Initializer
				case ast.KindShorthandPropertyAssignment:
					if valSym := lspResolveShorthandValueSym(check, decl); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != decl {
							vSF := ast.GetSourceFileOfNode(vDecl)
							switch vDecl.Kind {
							case ast.KindVariableDeclaration:
								tn = vDecl.AsVariableDeclaration().Type
								init = vDecl.AsVariableDeclaration().Initializer
								declSF = vSF
							case ast.KindParameter:
								tn = vDecl.AsParameterDeclaration().Type
								init = vDecl.AsParameterDeclaration().Initializer
								declSF = vSF
							}
						}
					}
				case ast.KindGetAccessor:
					ga := decl.AsGetAccessorDeclaration()
					tn = ga.Type
					if tn == nil && ga.Body != nil {
						if rt := removeNullishUnion(hir.lspInferBodyReturn(declSF, decl)); rt != "" && rt != "unknown" {
							if _, gargs, ok := lspParseNamedGeneric(lspDisplayHirType(hir, rt)); ok && len(gargs) > 0 {
								out := make([]string, len(gargs))
								for i, ga := range gargs {
									out[i] = lspDisplayHirType(hir, ga)
								}
								return out
							}
						}
					}
				}
				if args := lspExtractTypeArgTextsFromTypeNode(declSF, tn); len(args) > 0 {
					return args
				}
				if init != nil {
					if args := lspExtractTypeArgTextsFromExpr(hir, check, init); len(args) > 0 {
						return args
					}
				}
			}
		}
		return extractFromInferred(expr)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return extractFromInferred(expr)
	case ast.KindCallExpression:
		ce := expr.AsCallExpression()
		if sym := resolveCanonicalSymbol(check, ce.Expression); sym != nil && sym.ValueDeclaration != nil {
			decl := sym.ValueDeclaration
			declSF := ast.GetSourceFileOfNode(decl)
			var retNode *ast.Node
			if decl.Kind == ast.KindFunctionDeclaration {
				retNode = decl.AsFunctionDeclaration().Type
			} else if decl.Kind == ast.KindMethodDeclaration {
				retNode = decl.AsMethodDeclaration().Type
			}
			if args := lspExtractTypeArgTextsFromTypeNode(declSF, retNode); len(args) > 0 {
				// Only return raw retNode args if they don't contain unsubstituted type parameter names
				allConcrete := true
				tpSet := map[string]bool{}
				if decl.Kind == ast.KindFunctionDeclaration && decl.AsFunctionDeclaration().TypeParameters != nil {
					for _, tp := range decl.AsFunctionDeclaration().TypeParameters.Nodes {
						if tp.Name() != nil {
							tpSet[tp.Name().Text()] = true
						}
					}
				} else if decl.Kind == ast.KindMethodDeclaration && decl.AsMethodDeclaration().TypeParameters != nil {
					for _, tp := range decl.AsMethodDeclaration().TypeParameters.Nodes {
						if tp.Name() != nil {
							tpSet[tp.Name().Text()] = true
						}
					}
				}
				for _, tp := range lspTypeParamsOfOwner(decl) {
					if tp.Name() != nil {
						tpSet[tp.Name().Text()] = true
					}
				}
				for _, a := range args {
					if tpSet[strings.TrimSpace(a)] {
						allConcrete = false
						break
					}
				}
				if allConcrete {
					return args
				}
			}
		}
		return extractFromInferred(expr)
	}
	return nil
}

func lspSubstituteTypeText(typeStr string, subst map[string]string) string {
	if len(subst) == 0 || typeStr == "" {
		return typeStr
	}
	type subFrame struct {
		delim          byte
		condDepth      int
		inTemplateExpr bool
	}
	stack := []subFrame{{delim: 0}}
	top := func() *subFrame { return &stack[len(stack)-1] }
	var b strings.Builder
	i := 0
	scanTemplateChunk := func() {
		for i < len(typeStr) {
			ch := typeStr[i]
			if ch == '\\' && i+1 < len(typeStr) {
				b.WriteByte(typeStr[i])
				b.WriteByte(typeStr[i+1])
				i += 2
				continue
			}
			if ch == '`' {
				b.WriteByte(ch)
				i++
				return
			}
			if ch == '$' && i+1 < len(typeStr) && typeStr[i+1] == '{' {
				b.WriteString("${")
				i += 2
				stack = append(stack, subFrame{delim: '{', inTemplateExpr: true})
				return
			}
			b.WriteByte(ch)
			i++
		}
	}
	for i < len(typeStr) {
		ch := typeStr[i]
		// Skip single/double-quoted string literal types verbatim (`"T"`, `'T'`).
		if ch == '"' || ch == '\'' {
			quote := ch
			b.WriteByte(ch)
			i++
			for i < len(typeStr) {
				c2 := typeStr[i]
				b.WriteByte(c2)
				i++
				if c2 == '\\' && i < len(typeStr) {
					b.WriteByte(typeStr[i])
					i++
					continue
				}
				if c2 == quote {
					break
				}
			}
			continue
		}
		// Skip template literal text verbatim while still substituting inside `${...}` interpolations.
		if ch == '`' {
			b.WriteByte(ch)
			i++
			scanTemplateChunk()
			continue
		}
		if isIdentChar(ch) {
			start := i
			for i < len(typeStr) && isIdentChar(typeStr[i]) {
				i++
			}
			tok := typeStr[start:i]
			// Do not substitute property-access suffixes (`.T`), parameter labels (`(T: i8)`),
			// object/interface property keys (`{ x: i8 }`, `{ readonly x?: i8 }`), or named tuple labels (`[T: i8]`),
			// while STILL substituting conditional true-branch types (`T extends i8 ? T : f32`)!
			prevIdx := start - 1
			for prevIdx >= 0 && (typeStr[prevIdx] == ' ' || typeStr[prevIdx] == '\t') {
				prevIdx--
			}
			isAfterDot := prevIdx >= 0 && typeStr[prevIdx] == '.'
			nextIdx := i
			for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
				nextIdx++
			}
			if nextIdx < len(typeStr) && typeStr[nextIdx] == '?' {
				nextIdx++
				for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
					nextIdx++
				}
			}
			cur := top()
			isLabelBeforeColon := nextIdx < len(typeStr) && typeStr[nextIdx] == ':' &&
				cur.condDepth == 0 && (cur.delim == '(' || cur.delim == '{' || cur.delim == '[')
			if !isAfterDot && !isLabelBeforeColon {
				if rep, ok := subst[tok]; ok {
					b.WriteString(rep)
					continue
				}
			}
			b.WriteString(tok)
			continue
		}
		switch ch {
		case '(', '{', '[', '<':
			stack = append(stack, subFrame{delim: ch})
			b.WriteByte(ch)
			i++
		case ')', ']', '}':
			b.WriteByte(ch)
			i++
			wasTemplate := false
			if len(stack) > 1 {
				fr := stack[len(stack)-1]
				if (ch == ')' && fr.delim == '(') || (ch == ']' && fr.delim == '[') || (ch == '}' && fr.delim == '{') {
					wasTemplate = fr.inTemplateExpr
					stack = stack[:len(stack)-1]
				}
			}
			if wasTemplate {
				scanTemplateChunk()
			}
		case '>':
			b.WriteByte(ch)
			isArrow := i > 0 && (typeStr[i-1] == '=' || typeStr[i-1] == '-')
			i++
			if !isArrow && len(stack) > 1 && stack[len(stack)-1].delim == '<' {
				stack = stack[:len(stack)-1]
			}
		case '?':
			b.WriteByte(ch)
			nextIdx := i + 1
			for nextIdx < len(typeStr) && (typeStr[nextIdx] == ' ' || typeStr[nextIdx] == '\t') {
				nextIdx++
			}
			isOptionalMarker := nextIdx >= len(typeStr) ||
				typeStr[nextIdx] == ':' || typeStr[nextIdx] == ')' || typeStr[nextIdx] == ']' ||
				typeStr[nextIdx] == ',' || typeStr[nextIdx] == ';'
			if !isOptionalMarker {
				top().condDepth++
			}
			i++
		case ':':
			b.WriteByte(ch)
			if top().condDepth > 0 {
				top().condDepth--
			}
			i++
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

func lspExtractTypeArgTextsFromTypeNode(sf *ast.SourceFile, tn *ast.Node) []string {
	if tn == nil || sf == nil {
		return nil
	}
	for tn.Kind == ast.KindParenthesizedType {
		tn = tn.AsParenthesizedTypeNode().Type
	}
	if tn.Kind == ast.KindUnionType {
		var nonNull []*ast.Node
		for _, m := range tn.AsUnionTypeNode().Types.Nodes {
			if m.Kind == ast.KindUndefinedKeyword || m.Kind == ast.KindNullKeyword ||
				(m.Kind == ast.KindLiteralType && m.AsLiteralTypeNode().Literal != nil && m.AsLiteralTypeNode().Literal.Kind == ast.KindNullKeyword) {
				continue
			}
			nonNull = append(nonNull, m)
		}
		if len(nonNull) == 1 {
			return lspExtractTypeArgTextsFromTypeNode(sf, nonNull[0])
		}
		return nil
	}
	if tn.Kind == ast.KindTypeReference {
		if tr := tn.AsTypeReferenceNode(); tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) > 0 {
			refName := entityNameText(tr.TypeName)
			if (refName == "Readonly" || refName == "Partial" || refName == "Required" || refName == "NonNullable" || refName == "Read" || refName == "Write") && len(tr.TypeArguments.Nodes) == 1 {
				return lspExtractTypeArgTextsFromTypeNode(sf, tr.TypeArguments.Nodes[0])
			}
			out := make([]string, len(tr.TypeArguments.Nodes))
			for i, ta := range tr.TypeArguments.Nodes {
				out[i] = trimmedNodeText(sf, ta)
			}
			return out
		}
	}
	return nil
}

func lspOwnerDeclOfMember(decl *ast.Node) *ast.Node {
	for cur := decl; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindInterfaceDeclaration || cur.Kind == ast.KindTypeAliasDeclaration {
			return cur
		}
	}
	return nil
}

func lspTypeParamsOfDecl(decl *ast.Node) []*ast.Node {
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindClassDeclaration:
		if cd := decl.AsClassDeclaration(); cd.TypeParameters != nil {
			return cd.TypeParameters.Nodes
		}
	case ast.KindInterfaceDeclaration:
		if id := decl.AsInterfaceDeclaration(); id.TypeParameters != nil {
			return id.TypeParameters.Nodes
		}
	case ast.KindFunctionDeclaration:
		if fd := decl.AsFunctionDeclaration(); fd.TypeParameters != nil {
			return fd.TypeParameters.Nodes
		}
	case ast.KindMethodDeclaration:
		if md := decl.AsMethodDeclaration(); md.TypeParameters != nil {
			return md.TypeParameters.Nodes
		}
	case ast.KindMethodSignature:
		if ms := decl.AsMethodSignatureDeclaration(); ms.TypeParameters != nil {
			return ms.TypeParameters.Nodes
		}
	case ast.KindArrowFunction:
		if af := decl.AsArrowFunction(); af.TypeParameters != nil {
			return af.TypeParameters.Nodes
		}
	case ast.KindFunctionExpression:
		if fe := decl.AsFunctionExpression(); fe.TypeParameters != nil {
			return fe.TypeParameters.Nodes
		}
	case ast.KindTypeAliasDeclaration:
		if ad := decl.AsTypeAliasDeclaration(); ad.TypeParameters != nil {
			return ad.TypeParameters.Nodes
		}
	case ast.KindCallSignature:
		if cs := decl.AsCallSignatureDeclaration(); cs.TypeParameters != nil {
			return cs.TypeParameters.Nodes
		}
	case ast.KindConstructSignature:
		if cs := decl.AsConstructSignatureDeclaration(); cs.TypeParameters != nil {
			return cs.TypeParameters.Nodes
		}
	case ast.KindConstructorType:
		if ct := decl.AsConstructorTypeNode(); ct.TypeParameters != nil {
			return ct.TypeParameters.Nodes
		}
	case ast.KindFunctionType:
		if ft := decl.AsFunctionTypeNode(); ft.TypeParameters != nil {
			return ft.TypeParameters.Nodes
		}
	}
	return nil
}

func lspHeritageClausesOfDecl(decl *ast.Node) *ast.NodeList {
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindClassDeclaration:
		return decl.AsClassDeclaration().HeritageClauses
	case ast.KindInterfaceDeclaration:
		return decl.AsInterfaceDeclaration().HeritageClauses
	}
	return nil
}

func lspBindTypeParams(tps []*ast.Node, argTexts []string, declSF *ast.SourceFile, outerSubst map[string]string) map[string]string {
	subst := map[string]string{}
	for i, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		if i < len(argTexts) && argTexts[i] != "" {
			val := argTexts[i]
			if len(outerSubst) > 0 {
				val = lspSubstituteTypeText(val, outerSubst)
			}
			subst[tp.Name().Text()] = val
		} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil && declSF != nil {
			rawDef := trimmedNodeText(declSF, def)
			if len(outerSubst) > 0 {
				rawDef = lspSubstituteTypeText(rawDef, outerSubst)
			}
			subst[tp.Name().Text()] = lspSubstituteTypeText(rawDef, subst)
		}
	}
	return subst
}

func lspWalkHeritageToOwner(check *checker.Checker, curDecl, ownerDecl *ast.Node, curSubst map[string]string, depth int) (map[string]string, bool) {
	if curDecl == nil || ownerDecl == nil || depth > 8 {
		return nil, false
	}
	if curDecl == ownerDecl {
		return curSubst, true
	}
	hcs := lspHeritageClausesOfDecl(curDecl)
	if hcs == nil {
		return nil, false
	}
	curSF := ast.GetSourceFileOfNode(curDecl)
	for _, hcNode := range hcs.Nodes {
		hc := hcNode.AsHeritageClause()
		if hc.Types == nil {
			continue
		}
		for _, tNode := range hc.Types.Nodes {
			ewt := tNode.AsExpressionWithTypeArguments()
			sym := resolveCanonicalSymbol(check, ewt.Expression)
			if sym == nil {
				continue
			}
			baseDecl := sym.ValueDeclaration
			if baseDecl == nil && len(sym.Declarations) > 0 {
				baseDecl = sym.Declarations[0]
			}
			if baseDecl == nil {
				continue
			}
			var argTexts []string
			if ewt.TypeArguments != nil && curSF != nil {
				for _, ta := range ewt.TypeArguments.Nodes {
					argTexts = append(argTexts, trimmedNodeText(curSF, ta))
				}
			}
			baseSubst := lspBindTypeParams(lspTypeParamsOfDecl(baseDecl), argTexts, ast.GetSourceFileOfNode(baseDecl), curSubst)
			if found, ok := lspWalkHeritageToOwner(check, baseDecl, ownerDecl, baseSubst, depth+1); ok {
				return found, true
			}
		}
	}
	return nil, false
}

func lspResolveOwnerTypeSubst(hir *hirCompiler, check *checker.Checker, recvNode *ast.Node, decl *ast.Node) map[string]string {
	ownerDecl := lspOwnerDeclOfMember(decl)
	ownerTPs := lspTypeParamsOfDecl(ownerDecl)
	if len(ownerTPs) == 0 || recvNode == nil {
		return nil
	}
	var recvDecl *ast.Node
	var recvT *checker.Type
	if rt := check.GetTypeAtLocation(recvNode); rt != nil {
		recvT = check.GetNonNullableType(rt)
		for unwrapDepth := 0; unwrapDepth < 8 && recvT != nil; unwrapDepth++ {
			if alias := recvT.Alias(); alias != nil && alias.Symbol() != nil {
				aname := alias.Symbol().Name
				if (aname == "Readonly" || aname == "Partial" || aname == "Required" || aname == "NonNullable") && len(alias.TypeArguments()) == 1 && alias.TypeArguments()[0] != nil {
					recvT = check.GetNonNullableType(alias.TypeArguments()[0])
					continue
				}
			}
			break
		}
		if recvT != nil {
			if sym := recvT.Symbol(); sym != nil {
				recvDecl = sym.ValueDeclaration
				if recvDecl == nil && len(sym.Declarations) > 0 {
					recvDecl = sym.Declarations[0]
				}
			}
		}
	}
	argTexts := lspExtractTypeArgTextsFromExpr(hir, check, recvNode)
	if recvDecl != nil && recvDecl != ownerDecl {
		recvTPs := lspTypeParamsOfDecl(recvDecl)
		if len(argTexts) == 0 && recvT != nil {
			if tArgs := check.TSFGTypeArguments(recvT); len(tArgs) > 0 {
				for _, ta := range tArgs {
					argTexts = append(argTexts, lspFormatType(check, ta))
				}
			}
		}
		recvSubst := lspBindTypeParams(recvTPs, argTexts, ast.GetSourceFileOfNode(recvDecl), nil)
		if found, ok := lspWalkHeritageToOwner(check, recvDecl, ownerDecl, recvSubst, 0); ok {
			return found
		}
	}
	if len(argTexts) > 0 {
		return lspBindTypeParams(ownerTPs, argTexts, ast.GetSourceFileOfNode(ownerDecl), nil)
	}
	if recvT != nil {
		tArgs := check.TSFGTypeArguments(recvT)
		if len(tArgs) == 0 && recvT.Alias() != nil {
			tArgs = recvT.Alias().TypeArguments()
		}
		if len(tArgs) > 0 {
			subst := map[string]string{}
			for i, tp := range ownerTPs {
				if i < len(tArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = lspFormatType(check, tArgs[i])
				}
			}
			return subst
		}
	}
	return nil
}

func lspTextMentionsAnyTP(text string, tps []*ast.Node) bool {
	if text == "" || len(tps) == 0 {
		return false
	}
	tpSet := map[string]bool{}
	for _, tp := range tps {
		if tp != nil && tp.Name() != nil {
			tpSet[tp.Name().Text()] = true
		}
	}
	isIdStart := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
	}
	isIdPart := func(b byte) bool {
		return isIdStart(b) || (b >= '0' && b <= '9')
	}
	for i := 0; i < len(text); {
		if isIdStart(text[i]) {
			j := i + 1
			for j < len(text) && isIdPart(text[j]) {
				j++
			}
			if tpSet[text[i:j]] {
				return true
			}
			i = j
			continue
		}
		i++
	}
	return false
}

func lspFormatMemberTypeWithReceiver(hir *hirCompiler, check *checker.Checker, recvNode *ast.Node, decl *ast.Node, fallback *checker.Type) string {
	raw := lspFormatDeclOrCheckerType(hir, check, decl, fallback)
	tps := lspTypeParamsOfOwner(decl)
	if len(tps) == 0 || recvNode == nil {
		return raw
	}
	unwrappedRecv := recvNode
	for unwrappedRecv != nil && unwrappedRecv.Kind == ast.KindParenthesizedExpression {
		unwrappedRecv = unwrappedRecv.AsParenthesizedExpression().Expression
	}
	if unwrappedRecv != nil && (unwrappedRecv.Kind == ast.KindThisKeyword || unwrappedRecv.Kind == ast.KindSuperKeyword) {
		ownerDecl := lspOwnerDeclOfMember(decl)
		var enclosingCls *ast.Node
		for cur := unwrappedRecv.Parent; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindClassDeclaration {
				enclosingCls = cur
				break
			}
		}
		if enclosingCls == nil || ownerDecl == nil || enclosingCls == ownerDecl {
			return raw
		}
		encSubst := map[string]string{}
		for _, tp := range lspTypeParamsOfDecl(enclosingCls) {
			if tp != nil && tp.Name() != nil {
				encSubst[tp.Name().Text()] = tp.Name().Text()
			}
		}
		if found, ok := lspWalkHeritageToOwner(check, enclosingCls, ownerDecl, encSubst, 0); ok && len(found) > 0 {
			return lspSubstituteTypeText(raw, found)
		}
		return raw
	}
	if subst := lspResolveOwnerTypeSubst(hir, check, recvNode, decl); len(subst) > 0 {
		return lspSubstituteTypeText(raw, subst)
	}
	if raw != "" && !lspTextMentionsAnyTP(raw, tps) {
		return raw
	}
	if fallback != nil {
		return lspFormatType(check, fallback)
	}
	return raw
}

func lspFormatLiteralTagList(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tags))
	for _, tg := range tags {
		switch {
		case strings.HasPrefix(tg, "s:"):
			parts = append(parts, fmt.Sprintf("%q", tg[2:]))
		case strings.HasPrefix(tg, "b:"):
			parts = append(parts, tg[2:])
		case strings.HasPrefix(tg, "n:"):
			parts = append(parts, tg[2:])
		case strings.HasPrefix(tg, "en:"):
			parts = append(parts, tg[3:])
		}
	}
	return strings.Join(parts, " | ")
}

func lspDisplayHirType(hir *hirCompiler, s string) string {
	budget := 2048
	return lspDisplayHirTypeDepth(hir, s, 0, map[string]bool{}, &budget)
}

func lspDisplayHirTypeDepth(hir *hirCompiler, s string, depth int, active map[string]bool, budget *int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if depth > 6 || *budget <= 0 {
		if strings.HasPrefix(s, "struct_lit:") {
			return "{...}"
		}
		if strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:") {
			if lastColon := strings.LastIndexByte(s, ':'); lastColon >= 0 && lastColon+1 < len(s) {
				return s[lastColon+1:]
			}
		}
		return s
	}
	*budget -= len(s)
	if uParts := lspSplitTopLevel(s, '|'); len(uParts) > 1 {
		seen := map[string]bool{}
		out := make([]string, 0, len(uParts))
		for _, p := range uParts {
			fp := lspDisplayHirTypeDepth(hir, p, depth+1, active, budget)
			if fp != "" {
				if _, _, isFn := parseFnSigType(strings.TrimSpace(p)); isFn {
					fp = "(" + fp + ")"
				}
				if !seen[fp] {
					seen[fp] = true
					out = append(out, fp)
				}
			}
		}
		return strings.Join(out, " | ")
	}
	if strings.HasPrefix(s, "ro:deep:") {
		rest := s[8:]
		if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
			return "readonly " + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget)
		}
		return "DeepReadonly<" + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget) + ">"
	}
	if strings.HasPrefix(s, "ro:") {
		rest := s[3:]
		if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
			return "readonly " + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget)
		}
		return "Readonly<" + lspDisplayHirTypeDepth(hir, rest, depth+1, active, budget) + ">"
	}
	if strings.HasPrefix(s, "lsp_gen:") && hir != nil {
		if td := hir.typeByID[s]; td != nil && td.Name != "" {
			if gName, gArgs, ok := lspParseNamedGeneric(td.Name); ok && len(gArgs) > 0 {
				out := make([]string, len(gArgs))
				for i, a := range gArgs {
					out[i] = lspDisplayHirTypeDepth(hir, a, depth+1, active, budget)
				}
				return gName + "<" + strings.Join(out, ", ") + ">"
			}
			return td.Name
		}
	}
	if strings.HasPrefix(s, "struct_lit:") && hir != nil {
		if active[s] || depth >= 4 || *budget <= 0 {
			return "{...}"
		}
		if td := hir.typeByID[s]; td != nil {
			active[s] = true
			defer delete(active, s)
			var parts []string
			for _, f := range td.Fields {
				ro := ""
				if f.Readonly {
					ro = "readonly "
				}
				opt := ""
				if f.Optional {
					opt = "?"
				}
				parts = append(parts, fmt.Sprintf("%s%s%s: %s", ro, f.Name, opt, lspDisplayHirTypeDepth(hir, f.Type, depth+1, active, budget)))
			}
			hasGetter := map[string]bool{}
			hasSetter := map[string]bool{}
			for _, m := range td.Methods {
				if m.Kind == "getter" {
					hasGetter[m.Name] = true
				} else if m.Kind == "setter" {
					hasSetter[m.Name] = true
				}
			}
			for _, m := range td.Methods {
				switch m.Kind {
				case "getter":
					if hasSetter[m.Name] {
						parts = append(parts, fmt.Sprintf("%s: %s", m.Name, lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
					} else {
						parts = append(parts, fmt.Sprintf("readonly %s: %s", m.Name, lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
					}
				case "setter":
					if !hasGetter[m.Name] {
						pt := "unknown"
						if len(m.ParamTypes) > 0 {
							pt = lspDisplayHirTypeDepth(hir, m.ParamTypes[0], depth+1, active, budget)
						}
						parts = append(parts, fmt.Sprintf("set %s(arg0: %s)", m.Name, pt))
					}
				case "call_sig":
					pStrs := make([]string, len(m.ParamTypes))
					for i, pt := range m.ParamTypes {
						pStrs[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, pt, depth+1, active, budget))
					}
					parts = append(parts, fmt.Sprintf("(%s): %s", strings.Join(pStrs, ", "), lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
				case "method":
					pStrs := make([]string, len(m.ParamTypes))
					for i, pt := range m.ParamTypes {
						pStrs[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, pt, depth+1, active, budget))
					}
					opt := ""
					if m.Optional {
						opt = "?"
					}
					parts = append(parts, fmt.Sprintf("%s%s(%s): %s", m.Name, opt, strings.Join(pStrs, ", "), lspDisplayHirTypeDepth(hir, m.ReturnType, depth+1, active, budget)))
				}
			}
			if len(parts) == 0 {
				return "{}"
			}
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "{}"
		}
		parts := lspSplitTopLevel(inner, ';')
		var formatted []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if colon := lspFindTopLevelColon(p); colon > 0 {
				k := strings.TrimSpace(p[:colon])
				v := lspDisplayHirTypeDepth(hir, strings.TrimSpace(p[colon+1:]), depth+1, active, budget)
				formatted = append(formatted, k+": "+v)
			} else {
				formatted = append(formatted, lspDisplayHirTypeDepth(hir, p, depth+1, active, budget))
			}
		}
		if len(formatted) > 0 {
			return "{ " + strings.Join(formatted, "; ") + " }"
		}
	}
	if ps, rt, ok := parseFnSigType(s); ok {
		dParams := make([]string, len(ps))
		for i, p := range ps {
			dParams[i] = fmt.Sprintf("arg%d: %s", i, lspDisplayHirTypeDepth(hir, p, depth+1, active, budget))
		}
		return fmt.Sprintf("(%s) => %s", strings.Join(dParams, ", "), lspDisplayHirTypeDepth(hir, rt, depth+1, active, budget))
	}
	if elems := parseTupleTypes(s); len(elems) > 0 {
		out := make([]string, len(elems))
		for i, el := range elems {
			out[i] = lspDisplayHirTypeDepth(hir, el, depth+1, active, budget)
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	if hir != nil && (strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:")) {
		if td := hir.typeByID[s]; td != nil {
			if decl := hir.classDeclByTypeID[s]; decl != nil && decl.Name() != nil {
				baseName := decl.Name().Text()
				if ns := qualifiedDeclPrefix(decl); ns != "" {
					baseName = ns + "." + baseName
				}
				if active[s] {
					return baseName
				}
				active[s] = true
				defer delete(active, s)
				tps := lspTypeParamsOfDecl(decl)
				if len(tps) > 0 {
					subst := hir.classTypeSubst[s]
					litSubst := hir.classLitSubst[s]
					args := make([]string, 0, len(tps))
					for _, tp := range tps {
						if tp.Name() != nil {
							tpName := tp.Name().Text()
							if litStr := lspFormatLiteralTagList(litSubst[tpName]); litStr != "" {
								args = append(args, litStr)
							} else if v := subst[tpName]; v != "" {
								args = append(args, lspDisplayHirTypeDepth(hir, v, depth+1, active, budget))
							} else {
								args = append(args, tpName)
							}
						}
					}
					if len(args) > 0 {
						return baseName + "<" + strings.Join(args, ", ") + ">"
					}
				}
				return baseName
			}
			if td.Name != "" {
				return td.Name
			}
		}
	}
	if gName, gArgs, ok := lspParseNamedGeneric(s); ok && len(gArgs) > 0 {
		out := make([]string, len(gArgs))
		for i, a := range gArgs {
			out[i] = lspDisplayHirTypeDepth(hir, a, depth+1, active, budget)
		}
		return gName + "<" + strings.Join(out, ", ") + ">"
	}
	if strings.HasPrefix(s, "type:") || strings.HasPrefix(s, "iface:") || strings.HasPrefix(s, "alias:") {
		if lastColon := strings.LastIndexByte(s, ':'); lastColon >= 0 && lastColon+1 < len(s) {
			return s[lastColon+1:]
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '|':
			b.WriteString(" | ")
		case ',':
			b.WriteString(", ")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func lspFormatFuncSig(hir *hirCompiler, check *checker.Checker, decl *ast.Node) string {
	if decl == nil {
		return ""
	}
	declSF := ast.GetSourceFileOfNode(decl)
	var params []*ast.Node
	var retNode *ast.Node
	var bodyNode *ast.Node
	switch decl.Kind {
	case ast.KindFunctionDeclaration:
		fd := decl.AsFunctionDeclaration()
		params = runtimeParamNodes(fd.Parameters)
		retNode = fd.Type
		bodyNode = fd.Body
	case ast.KindMethodDeclaration:
		md := decl.AsMethodDeclaration()
		params = runtimeParamNodes(md.Parameters)
		retNode = md.Type
		bodyNode = md.Body
	case ast.KindMethodSignature:
		ms := decl.AsMethodSignatureDeclaration()
		params = runtimeParamNodes(ms.Parameters)
		retNode = ms.Type
	case ast.KindArrowFunction:
		af := decl.AsArrowFunction()
		params = runtimeParamNodes(af.Parameters)
		retNode = af.Type
		bodyNode = af.Body
	case ast.KindFunctionExpression:
		fe := decl.AsFunctionExpression()
		params = runtimeParamNodes(fe.Parameters)
		retNode = fe.Type
		bodyNode = fe.Body
	default:
		return ""
	}
	var ps []string
	for _, p := range params {
		pd := p.AsParameterDeclaration()
		pt := ""
		if pd.Type == nil && pd.Initializer != nil {
			pt = lspFormatInitDisplayType(hir, check, declSF, pd.Initializer)
		}
		if pt == "" {
			if pd.Type != nil {
				pt = trimmedNodeText(declSF, pd.Type)
			} else if t := check.GetTypeAtLocation(p); t != nil {
				pt = lspFormatType(check, t)
			} else {
				pt = "unknown"
			}
		}
		optMark := ""
		if pd.QuestionToken != nil && pd.Initializer == nil {
			optMark = "?"
		}
		ps = append(ps, paramName(pd)+optMark+": "+pt)
	}
	rt := "void"
	if retNode != nil {
		rt = trimmedNodeText(declSF, retNode)
	} else {
		inferred := ""
		inferredRaw := ""
		if bodyNode != nil {
			inferredRaw = hir.lspInferBodyReturn(declSF, decl)
			if inferredRaw != "" && !strings.Contains(inferredRaw, "unknown") {
				inferred = lspDisplayHirType(hir, inferredRaw)
			}
		}
		if inferred != "" {
			rt = inferred
		} else if sig := check.GetSignatureFromDeclaration(decl); sig != nil {
			retCT := check.GetReturnTypeOfSignature(sig)
			if inferredRaw != "" && strings.Contains(inferredRaw, "unknown") &&
				(retCT == nil || retCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0) {
				rt = lspDisplayHirType(hir, inferredRaw)
			} else {
				rt = lspFormatType(check, retCT)
			}
		} else if inferredRaw != "" {
			rt = lspDisplayHirType(hir, inferredRaw)
		}
	}
	return fmt.Sprintf("(%s) => %s", strings.Join(ps, ", "), rt)
}

func lspInferArgTypeText(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, arg *ast.Node) string {
	return lspInferArgTypeTextDepth(hir, check, sf, arg, 0)
}

func lspInferConstDisplayType(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, expr *ast.Node, depth int) string {
	if expr == nil || depth > 8 {
		return ""
	}
	for expr.Kind == ast.KindParenthesizedExpression {
		expr = expr.AsParenthesizedExpression().Expression
	}
	switch expr.Kind {
	case ast.KindArrayLiteralExpression:
		al := expr.AsArrayLiteralExpression()
		elems := make([]string, len(al.Elements.Nodes))
		for i, el := range al.Elements.Nodes {
			elems[i] = lspInferConstDisplayType(hir, check, sf, el, depth+1)
		}
		return "readonly [" + strings.Join(elems, ", ") + "]"
	case ast.KindObjectLiteralExpression:
		ol := expr.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return "{}"
		}
		parts := make([]string, 0, len(ol.Properties.Nodes))
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := safePropNameText(pa.Name()); ok {
					vt := lspInferConstDisplayType(hir, check, sf, pa.Initializer, depth+1)
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, "readonly "+pname+": "+vt)
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := safePropNameText(sa.Name()); ok {
					vt := ""
					if valSym := lspResolveShorthandValueSym(check, prop); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != prop {
							vt = lspFormatDeclOrCheckerType(hir, check, vDecl, check.GetTypeAtLocation(prop))
						}
					}
					if vt == "" {
						vt = lspInferArgTypeTextDepth(hir, check, sf, sa.Name(), depth+1)
					}
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, "readonly "+pname+": "+vt)
				}
			}
		}
		if len(parts) > 0 {
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	case ast.KindConditionalExpression:
		ce := expr.AsConditionalExpression()
		tt := lspInferConstDisplayType(hir, check, sf, ce.WhenTrue, depth+1)
		et := lspInferConstDisplayType(hir, check, sf, ce.WhenFalse, depth+1)
		if tt != "" && et != "" {
			if tt == et {
				return tt
			}
			return tt + " | " + et
		}
		if tt != "" {
			return tt
		}
		return et
	}
	return lspInferArgTypeTextDepth(hir, check, sf, expr, depth+1)
}

func lspInferArgTypeTextDepth(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, arg *ast.Node, depth int) string {
	if arg == nil || depth > 8 {
		return ""
	}
	for arg.Kind == ast.KindParenthesizedExpression {
		arg = arg.AsParenthesizedExpression().Expression
	}
	if lit := lspInferUntypedLiteralType(sf, arg); lit != "" {
		return lit
	}
	switch arg.Kind {
	case ast.KindNewExpression:
		if nt := lspFormatNewExprType(hir, check, arg); nt != "" {
			return nt
		}
	case ast.KindPrefixUnaryExpression:
		pu := arg.AsPrefixUnaryExpression()
		if pu.Operator == ast.KindExclamationToken {
			return "bool"
		}
		return lspInferArgTypeTextDepth(hir, check, sf, pu.Operand, depth+1)
	case ast.KindPostfixUnaryExpression:
		return lspInferArgTypeTextDepth(hir, check, sf, arg.AsPostfixUnaryExpression().Operand, depth+1)
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
		return "string"
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return "bool"
	case ast.KindBinaryExpression:
		be := arg.AsBinaryExpression()
		op := tokenToOpStr(be.OperatorToken.Kind)
		if op == "<" || op == "<=" || op == ">" || op == ">=" || op == "===" || op == "!==" || op == "instanceof" {
			return "bool"
		}
		if op == "+" {
			lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
			rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
			if lt == "string" || rt == "string" {
				return "string"
			}
			lLit := isNumericLiteralNode(be.Left)
			rLit := isNumericLiteralNode(be.Right)
			if res := binaryNumericResultType("+", lt, rt, lLit, rLit, be.Left, be.Right); res != "" {
				return res
			}
		}
		if op == "&&" || op == "||" {
			lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
			rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
			if lt == "bool" && rt == "bool" {
				return "bool"
			}
			if lt != "" && rt != "" {
				if lt == rt {
					return lt
				}
				return lt + " | " + rt
			}
		}
		lt := lspInferArgTypeTextDepth(hir, check, sf, be.Left, depth+1)
		rt := lspInferArgTypeTextDepth(hir, check, sf, be.Right, depth+1)
		lLit := isNumericLiteralNode(be.Left)
		rLit := isNumericLiteralNode(be.Right)
		if res := binaryNumericResultType(op, lt, rt, lLit, rLit, be.Left, be.Right); res != "" {
			return res
		}
	case ast.KindAsExpression:
		ae := arg.AsAsExpression()
		if ast.IsConstTypeReference(ae.Type) {
			return lspInferConstDisplayType(hir, check, sf, ae.Expression, depth+1)
		}
		return trimmedNodeText(sf, ae.Type)
	case ast.KindTypeAssertionExpression:
		ta := arg.AsTypeAssertion()
		if ast.IsConstTypeReference(ta.Type) {
			return lspInferConstDisplayType(hir, check, sf, ta.Expression, depth+1)
		}
		return trimmedNodeText(sf, ta.Type)
	case ast.KindArrayLiteralExpression:
		al := arg.AsArrayLiteralExpression()
		if len(al.Elements.Nodes) > 0 {
			elems := make([]string, len(al.Elements.Nodes))
			allSame := true
			for i, el := range al.Elements.Nodes {
				elems[i] = lspInferArgTypeTextDepth(hir, check, sf, el, depth+1)
				if i > 0 && elems[i] != elems[0] {
					allSame = false
				}
			}
			if allSame && elems[0] != "" {
				return "Array<" + elems[0] + ">"
			}
			return "[" + strings.Join(elems, ", ") + "]"
		}
	case ast.KindObjectLiteralExpression:
		ol := arg.AsObjectLiteralExpression()
		if ol.Properties == nil || len(ol.Properties.Nodes) == 0 {
			return "{}"
		}
		parts := make([]string, 0, len(ol.Properties.Nodes))
		for _, prop := range ol.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pname, ok := safePropNameText(pa.Name()); ok {
					vt := lspInferArgTypeTextDepth(hir, check, sf, pa.Initializer, depth+1)
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, pname+": "+vt)
				} else {
					parts = nil
				}
			case ast.KindShorthandPropertyAssignment:
				sa := prop.AsShorthandPropertyAssignment()
				if pname, ok := safePropNameText(sa.Name()); ok {
					vt := ""
					if valSym := lspResolveShorthandValueSym(check, prop); valSym != nil {
						vDecl := valSym.ValueDeclaration
						if vDecl == nil && len(valSym.Declarations) > 0 {
							vDecl = valSym.Declarations[0]
						}
						if vDecl != nil && vDecl != prop {
							vt = lspFormatDeclOrCheckerType(hir, check, vDecl, check.GetTypeAtLocation(prop))
						}
					}
					if vt == "" {
						vt = lspInferArgTypeTextDepth(hir, check, sf, sa.Name(), depth+1)
					}
					if vt == "" {
						vt = "unknown"
					}
					parts = append(parts, pname+": "+vt)
				} else {
					parts = nil
				}
			default:
				parts = nil
			}
			if parts == nil {
				break
			}
		}
		if len(parts) > 0 {
			return "{ " + strings.Join(parts, "; ") + " }"
		}
	case ast.KindCallExpression:
		ce := arg.AsCallExpression()
		if ce.Expression.Kind == ast.KindIdentifier {
			if conv, ok := tsfgConversionFuncs[ce.Expression.Text()]; ok && isOwnedPreludeSymbol(check, ce.Expression) {
				return conv.target
			}
		}
		if sym := resolveCanonicalSymbol(check, ce.Expression); sym != nil && sym.ValueDeclaration != nil {
			decl := sym.ValueDeclaration
			declSF := ast.GetSourceFileOfNode(decl)
			var tps, params []*ast.Node
			var retNode, bodyNode *ast.Node
			switch decl.Kind {
			case ast.KindFunctionDeclaration:
				fd := decl.AsFunctionDeclaration()
				if fd.TypeParameters != nil {
					tps = fd.TypeParameters.Nodes
				}
				params = runtimeParamNodes(fd.Parameters)
				retNode = fd.Type
				bodyNode = fd.Body
			case ast.KindMethodDeclaration:
				md := decl.AsMethodDeclaration()
				if md.TypeParameters != nil {
					tps = md.TypeParameters.Nodes
				}
				params = runtimeParamNodes(md.Parameters)
				retNode = md.Type
				bodyNode = md.Body
			case ast.KindMethodSignature:
				ms := decl.AsMethodSignatureDeclaration()
				if ms.TypeParameters != nil {
					tps = ms.TypeParameters.Nodes
				}
				params = runtimeParamNodes(ms.Parameters)
				retNode = ms.Type
			}
			subst := map[string]string{}
			// First merge declaring class/interface type parameter substitutions from receiver (walking extends/implements heritage)!
			if ce.Expression.Kind == ast.KindPropertyAccessExpression {
				recvNode := ce.Expression.AsPropertyAccessExpression().Expression
				for k, v := range lspResolveOwnerTypeSubst(hir, check, recvNode, decl) {
					subst[k] = v
				}
			}
			if len(tps) > 0 && declSF != nil {
				tpIdx := map[string]int{}
				tpNames := make([]string, len(tps))
				for i, tp := range tps {
					if tp.Name() != nil {
						tpNames[i] = tp.Name().Text()
						tpIdx[tpNames[i]] = i
					}
				}
				if ce.TypeArguments != nil && len(ce.TypeArguments.Nodes) > 0 {
					for i, ta := range ce.TypeArguments.Nodes {
						if i < len(tpNames) && tpNames[i] != "" {
							subst[tpNames[i]] = trimmedNodeText(sf, ta)
						}
					}
				} else if ce.Arguments != nil {
					tpSet := map[string]bool{}
					for _, nm := range tpNames {
						if nm != "" {
							tpSet[nm] = true
						}
					}
					matched := map[string]string{}
					for i, a := range ce.Arguments.Nodes {
						if i >= len(params) {
							break
						}
						pd := params[i].AsParameterDeclaration()
						if pd.Type != nil {
							at := hir.lspInferExprType(sf, a)
							if at == "" || at == "unknown" {
								at = lspInferArgTypeTextDepth(hir, check, sf, a, depth+1)
							}
							if at != "" && at != "unknown" {
								lspMatchTypePattern(trimmedNodeText(declSF, pd.Type), at, tpSet, matched)
							}
						}
					}
					for k, v := range matched {
						if subst[k] == "" && v != "" {
							subst[k] = lspDisplayHirType(hir, v)
						}
					}
				}
				for i, tp := range tps {
					if tpNames[i] != "" && subst[tpNames[i]] == "" {
						if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							subst[tpNames[i]] = lspSubstituteTypeText(trimmedNodeText(declSF, def), subst)
						}
					}
				}
			}
			if retNode != nil && declSF != nil {
				raw := trimmedNodeText(declSF, retNode)
				if len(subst) > 0 {
					return lspSubstituteTypeText(raw, subst)
				}
				return raw
			}
			if bodyNode != nil && declSF != nil {
				var found string
				var walkRet func(n *ast.Node)
				walkRet = func(n *ast.Node) {
					if n == nil || found != "" {
						return
					}
					if n.Kind == ast.KindArrowFunction || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindFunctionDeclaration {
						return
					}
					if n.Kind == ast.KindReturnStatement && n.AsReturnStatement().Expression != nil {
						if rt := lspInferArgTypeTextDepth(hir, check, declSF, n.AsReturnStatement().Expression, depth+1); rt != "" {
							found = rt
						}
						return
					}
					n.ForEachChild(func(ch *ast.Node) bool {
						walkRet(ch)
						return false
					})
				}
				walkRet(bodyNode)
				if found != "" {
					if len(subst) > 0 {
						return lspSubstituteTypeText(found, subst)
					}
					return found
				}
			}
		}
	case ast.KindConditionalExpression:
		ce := arg.AsConditionalExpression()
		if tt := lspInferArgTypeTextDepth(hir, check, sf, ce.WhenTrue, depth+1); tt != "" {
			return tt
		}
		if et := lspInferArgTypeTextDepth(hir, check, sf, ce.WhenFalse, depth+1); et != "" {
			return et
		}
	case ast.KindIdentifier:
		if sym := resolveCanonicalSymbol(check, arg); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if s := lspFormatDeclOrCheckerType(hir, check, decl, check.GetTypeAtLocation(arg)); s != "" {
				return s
			}
		}
	case ast.KindPropertyAccessExpression:
		pa := arg.AsPropertyAccessExpression()
		if sym := resolveCanonicalSymbol(check, pa.Name()); sym != nil {
			decl := sym.ValueDeclaration
			if decl == nil && len(sym.Declarations) > 0 {
				decl = sym.Declarations[0]
			}
			if s := lspFormatMemberTypeWithReceiver(hir, check, pa.Expression, decl, check.GetTypeAtLocation(arg)); s != "" {
				return s
			}
		}
	}
	if t := check.GetTypeAtLocation(arg); t != nil {
		return lspFormatType(check, t)
	}
	return ""
}

func lspFormatNewExprType(hir *hirCompiler, check *checker.Checker, init *ast.Node) string {
	if init == nil {
		return ""
	}
	for init.Kind == ast.KindParenthesizedExpression {
		init = init.AsParenthesizedExpression().Expression
	}
	if init.Kind != ast.KindNewExpression {
		return ""
	}
	ne := init.AsNewExpression()
	args := lspExtractTypeArgTextsFromExpr(hir, check, init)
	if len(args) == 0 {
		return ""
	}
	sf := ast.GetSourceFileOfNode(init)
	clsName := trimmedNodeText(sf, ne.Expression)
	if clsName == "" {
		return ""
	}
	return clsName + "<" + strings.Join(args, ", ") + ">"
}

func lspFormatInitDisplayType(hir *hirCompiler, check *checker.Checker, declSF *ast.SourceFile, init *ast.Node) string {
	if init == nil {
		return ""
	}
	unwrapped := init
	for unwrapped.Kind == ast.KindParenthesizedExpression {
		unwrapped = unwrapped.AsParenthesizedExpression().Expression
	}
	if unwrapped.Kind == ast.KindArrowFunction || unwrapped.Kind == ast.KindFunctionExpression {
		if s := lspFormatFuncSig(hir, check, unwrapped); s != "" {
			return s
		}
	}
	if lit := lspInferUntypedLiteralType(declSF, init); lit != "" {
		return lit
	}
	if nt := lspFormatNewExprType(hir, check, init); nt != "" {
		return nt
	}
	if check != nil {
		if ct := check.GetTypeAtLocation(init); ct != nil {
			if _, extras, ok := check.TSFGExtractBrandComponents(ct); ok && len(extras) > 0 {
				return lspFormatType(check, ct)
			}
		}
	}
	if hir != nil {
		if ir := hir.lspInferExprType(declSF, init); ir != "" {
			if ir == "unknown" {
				return "unknown"
			}
			return lspDisplayHirType(hir, ir)
		}
	}
	if inferred := lspInferArgTypeText(hir, check, declSF, init); inferred != "" {
		return inferred
	}
	return ""
}

func lspFormatDeclOrCheckerType(hir *hirCompiler, check *checker.Checker, decl *ast.Node, fallback *checker.Type) string {
	if decl != nil {
		declSF := ast.GetSourceFileOfNode(decl)
		switch decl.Kind {
		case ast.KindParameter:
			pd := decl.AsParameterDeclaration()
			if pd.Type != nil {
				return trimmedNodeText(declSF, pd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, pd.Initializer); s != "" {
				return s
			}
		case ast.KindPropertyDeclaration:
			pd := decl.AsPropertyDeclaration()
			if pd.Type != nil {
				return trimmedNodeText(declSF, pd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, pd.Initializer); s != "" {
				return s
			}
		case ast.KindPropertySignature:
			ps := decl.AsPropertySignatureDeclaration()
			if ps.Type != nil {
				return trimmedNodeText(declSF, ps.Type)
			}
		case ast.KindGetAccessor:
			ga := decl.AsGetAccessorDeclaration()
			if ga.Type != nil {
				return trimmedNodeText(declSF, ga.Type)
			}
			if ga.Body != nil {
				if ir := hir.lspInferBodyReturn(declSF, decl); ir != "" && ir != "unknown" {
					return lspDisplayHirType(hir, ir)
				}
			}
		case ast.KindPropertyAssignment:
			pa := decl.AsPropertyAssignment()
			if s := lspFormatInitDisplayType(hir, check, declSF, pa.Initializer); s != "" {
				return s
			}
		case ast.KindShorthandPropertyAssignment:
			if valSym := lspResolveShorthandValueSym(check, decl); valSym != nil {
				vDecl := valSym.ValueDeclaration
				if vDecl == nil && len(valSym.Declarations) > 0 {
					vDecl = valSym.Declarations[0]
				}
				if vDecl != nil && vDecl != decl {
					if s := lspFormatDeclOrCheckerType(hir, check, vDecl, fallback); s != "" {
						return s
					}
				}
			}
		case ast.KindVariableDeclaration:
			vd := decl.AsVariableDeclaration()
			if vd.Type != nil {
				return trimmedNodeText(declSF, vd.Type)
			}
			if s := lspFormatInitDisplayType(hir, check, declSF, vd.Initializer); s != "" {
				return s
			}
		case ast.KindBindingElement:
			// Destructured variable/parameter hover (single-level and arbitrary nesting:
			// `const [[n1], { n2 }] = ... as const`, `function f([[n1], { n2 }]: Tup)`, defaults, optional properties, `for (const [b] of q)`)!
			be := decl.AsBindingElement()
			type bindStep struct {
				isArray     bool
				arrIdx      int
				propKey     string
				defaultExpr *ast.Node
			}
			var steps []bindStep
			var rootTypeNode *ast.Node
			var rootInit *ast.Node
			var rootVDNode *ast.Node
			hasRoot := false
			cur := decl
			for cur != nil && cur.Kind == ast.KindBindingElement {
				pat := cur.Parent
				if pat == nil || (pat.Kind != ast.KindArrayBindingPattern && pat.Kind != ast.KindObjectBindingPattern) {
					break
				}
				cbe := cur.AsBindingElement()
				if pat.Kind == ast.KindArrayBindingPattern {
					idx := -1
					for i, el := range pat.AsBindingPattern().Elements.Nodes {
						if el == cur {
							idx = i
							break
						}
					}
					if idx < 0 {
						break
					}
					steps = append(steps, bindStep{isArray: true, arrIdx: idx, defaultExpr: cbe.Initializer})
				} else {
					key := ""
					if cbe.PropertyName != nil {
						key, _ = safePropNameText(cbe.PropertyName)
					} else if cbe.Name() != nil && cbe.Name().Kind == ast.KindIdentifier {
						key = cbe.Name().Text()
					}
					if key == "" {
						break
					}
					steps = append(steps, bindStep{isArray: false, propKey: key, defaultExpr: cbe.Initializer})
				}
				if pat.Parent == nil {
					break
				}
				if pat.Parent.Kind == ast.KindVariableDeclaration {
					rootVDNode = pat.Parent
					vd := pat.Parent.AsVariableDeclaration()
					rootTypeNode = vd.Type
					rootInit = vd.Initializer
					hasRoot = true
					break
				}
				if pat.Parent.Kind == ast.KindParameter {
					pd := pat.Parent.AsParameterDeclaration()
					rootTypeNode = pd.Type
					rootInit = pd.Initializer
					hasRoot = true
					break
				}
				cur = pat.Parent
			}
			if hasRoot && len(steps) > 0 {
				if rootVDNode != nil && rootInit == nil && rootVDNode.Parent != nil && rootVDNode.Parent.Kind == ast.KindVariableDeclarationList &&
					rootVDNode.Parent.Parent != nil && rootVDNode.Parent.Parent.Kind == ast.KindForOfStatement {
					if inferred := hir.lspInferExprType(declSF, be.Name()); inferred != "" && inferred != "unknown" {
						return lspDisplayHirType(hir, inferred)
					}
				}
				// Reverse steps so steps[0] is outermost and steps[len-1] is decl.
				for i, j := 0, len(steps)-1; i < j; i, j = i+1, j-1 {
					steps[i], steps[j] = steps[j], steps[i]
				}
				unwrapConst := func(n *ast.Node, isConst bool) (*ast.Node, bool) {
					for n != nil && (n.Kind == ast.KindParenthesizedExpression || n.Kind == ast.KindAsExpression || n.Kind == ast.KindTypeAssertionExpression) {
						if n.Kind == ast.KindParenthesizedExpression {
							n = n.AsParenthesizedExpression().Expression
						} else if n.Kind == ast.KindAsExpression && ast.IsConstTypeReference(n.AsAsExpression().Type) {
							isConst = true
							n = n.AsAsExpression().Expression
						} else if n.Kind == ast.KindTypeAssertionExpression && ast.IsConstTypeReference(n.AsTypeAssertion().Type) {
							isConst = true
							n = n.AsTypeAssertion().Expression
						} else {
							break
						}
					}
					return n, isConst
				}
				var expr *ast.Node
				var exprDefault *ast.Node
				exprHadDefault := false
				isConstInit := false
				hirCur := ""
				curType := ""
				if rootTypeNode != nil {
					if hir != nil {
						if ht := hir.resolveTypeNode(rootTypeNode, nil, 0); ht != "" && ht != "unknown" {
							hirCur = ht
						}
					}
					if hirCur == "" {
						curType = trimmedNodeText(declSF, rootTypeNode)
					}
				} else if rootInit != nil {
					expr = rootInit
				}
				for _, st := range steps {
					if expr != nil {
						expr, isConstInit = unwrapConst(expr, isConstInit)
						// Non-const type assertion (`... as { a?: { b: i16 } }` / `<Tup>...`) -> switch to HIR type descent!
						if expr != nil && (expr.Kind == ast.KindAsExpression || expr.Kind == ast.KindTypeAssertionExpression) {
							var castTypeNode *ast.Node
							if expr.Kind == ast.KindAsExpression {
								castTypeNode = expr.AsAsExpression().Type
							} else {
								castTypeNode = expr.AsTypeAssertion().Type
							}
							if hir != nil && castTypeNode != nil {
								if ht := hir.resolveTypeNode(castTypeNode, nil, 0); ht != "" && ht != "unknown" {
									hirCur = ht
									expr = nil
									exprHadDefault = false
									exprDefault = nil
								}
							}
						}
					}
					isUndefNode := func(n *ast.Node) bool {
						for n != nil && n.Kind == ast.KindParenthesizedExpression {
							n = n.AsParenthesizedExpression().Expression
						}
						if n == nil {
							return false
						}
						if n.Kind == ast.KindUndefinedKeyword || n.Kind == ast.KindVoidExpression ||
							(n.Kind == ast.KindIdentifier && n.Text() == "undefined") {
							return true
						}
						if hir != nil {
							if ht := hir.lspInferExprType(declSF, n); ht == "undefined" {
								return true
							}
						}
						return false
					}
					if expr != nil {
						if st.isArray && expr.Kind == ast.KindArrayLiteralExpression {
							initElems := expr.AsArrayLiteralExpression().Elements.Nodes
							if st.arrIdx < len(initElems) && initElems[st.arrIdx].Kind != ast.KindSpreadElement {
								if st.defaultExpr != nil && isUndefNode(initElems[st.arrIdx]) {
									expr = st.defaultExpr
									exprHadDefault = false
									exprDefault = nil
									isConstInit = false
								} else {
									expr = initElems[st.arrIdx]
									exprHadDefault = st.defaultExpr != nil
									exprDefault = st.defaultExpr
								}
								continue
							}
							if st.defaultExpr != nil {
								expr = st.defaultExpr
								exprHadDefault = false
								exprDefault = nil
								isConstInit = false
								continue
							}
						} else if !st.isArray && expr.Kind == ast.KindObjectLiteralExpression {
							matched := false
							for _, p := range expr.AsObjectLiteralExpression().Properties.Nodes {
								switch p.Kind {
								case ast.KindPropertyAssignment:
									pa := p.AsPropertyAssignment()
									if pk, ok := safePropNameText(pa.Name()); ok && pk == st.propKey && pa.Initializer != nil {
										if st.defaultExpr != nil && isUndefNode(pa.Initializer) {
											expr = st.defaultExpr
											exprHadDefault = false
											exprDefault = nil
											isConstInit = false
										} else {
											expr = pa.Initializer
											exprHadDefault = st.defaultExpr != nil
											exprDefault = st.defaultExpr
										}
										matched = true
									}
								case ast.KindShorthandPropertyAssignment:
									spa := p.AsShorthandPropertyAssignment()
									if spa.Name() != nil && spa.Name().Text() == st.propKey {
										if st.defaultExpr != nil && isUndefNode(spa.Name()) {
											expr = st.defaultExpr
											exprHadDefault = false
											exprDefault = nil
										} else {
											expr = spa.Name()
											exprHadDefault = st.defaultExpr != nil
											exprDefault = st.defaultExpr
										}
										isConstInit = false
										matched = true
									}
								}
								if matched {
									break
								}
							}
							if matched {
								continue
							}
							if st.defaultExpr != nil {
								expr = st.defaultExpr
								exprHadDefault = false
								exprDefault = nil
								isConstInit = false
								continue
							}
						}
						if !isConstInit && hir != nil {
							if ht := hir.lspInferExprType(declSF, expr); ht != "" && ht != "unknown" {
								hirCur = ht
							}
						}
						if hirCur == "" {
							if isConstInit {
								curType = lspInferConstDisplayType(hir, check, declSF, expr, 0)
							} else {
								curType = lspInferArgTypeText(hir, check, declSF, expr)
							}
						}
						expr = nil
						exprHadDefault = false
						exprDefault = nil
					}
					if hirCur != "" && hir != nil {
						cleanH := removeNullishUnion(hirCur)
						nextH := ""
						var armResults []string
						for _, arm := range splitUnionTopLevel(cleanH) {
							if arm == "" || arm == "never" {
								continue
							}
							if st.isArray {
								if tup, _, isTup := parseTupleOrEmpty(arm); isTup && st.arrIdx < len(tup) {
									armResults = append(armResults, tup[st.arrIdx])
								} else if el, _, isArr := parseArrayLikeElem(arm); isArr {
									armResults = append(armResults, el)
								}
							} else {
								ft, _ := hir.resolveMemberField(arm, st.propKey)
								if (ft == "" || ft == "unknown") && hir.typeByID[arm] != nil {
									tdArm := hir.typeByID[arm]
									if gs := hir.findMethod(tdArm, st.propKey, "getter"); gs != nil {
										if _, rt := hir.resolveMethodSlotSig(*gs); rt != "" && rt != "unknown" {
											ft = rt
										} else if clsDecl := hir.classDeclByTypeID[tdArm.ID]; clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration && clsDecl.AsClassDeclaration().Members != nil {
											for _, mem := range clsDecl.AsClassDeclaration().Members.Nodes {
												if mem.Kind == ast.KindGetAccessor && !hasStaticModifier(mem) {
													if mn, ok := safePropNameText(mem.Name()); ok && mn == st.propKey {
														if inf := hir.lspInferBodyReturn(ast.GetSourceFileOfNode(mem), mem); inf != "" && inf != "unknown" {
															ft = inf
														}
														break
													}
												}
											}
										}
									}
								}
								if ft != "" && ft != "unknown" {
									armResults = append(armResults, ft)
								}
							}
						}
						if len(armResults) > 0 {
							nextH = canonicalUnion(armResults)
						}
						if st.defaultExpr != nil {
							if nextH != "" && nextH != "undefined" {
								nextH = removeUndefinedUnion(nextH)
							} else {
								expr = st.defaultExpr
								hirCur = ""
								continue
							}
						}
						hirCur = nextH
						continue
					}
					if curType == "" {
						if st.defaultExpr != nil {
							expr = st.defaultExpr
							continue
						}
						break
					}
					if st.isArray {
						normSrc := lspNormalizeTypeText(curType)
						cleanSrc := removeNullishUnion(normSrc)
						var armResults []string
						for _, arm := range splitUnionTopLevel(cleanSrc) {
							if tup, _, isTup := parseTupleOrEmpty(arm); isTup && st.arrIdx < len(tup) && tup[st.arrIdx] != "" {
								armResults = append(armResults, tup[st.arrIdx])
							} else if arrElem, _, isArr := parseArrayLikeElem(arm); isArr && arrElem != "" {
								armResults = append(armResults, arrElem)
							}
						}
						if len(armResults) > 0 {
							curType = lspDisplayHirType(hir, canonicalUnion(armResults))
						} else {
							curType = ""
						}
					} else {
						curType = lspLookupObjectTypeLitProp(curType, st.propKey)
					}
					if st.defaultExpr != nil {
						if curType != "" && curType != "undefined" {
							curType = lspDisplayHirType(hir, removeUndefinedUnion(lspNormalizeTypeText(curType)))
						} else {
							expr = st.defaultExpr
						}
					}
				}
				if expr != nil {
					expr, isConstInit = unwrapConst(expr, isConstInit)
					var inferred string
					if isConstInit {
						inferred = lspInferConstDisplayType(hir, check, declSF, expr, 0)
					} else {
						inferred = lspInferArgTypeText(hir, check, declSF, expr)
					}
					if exprHadDefault && inferred != "" && strings.Contains(inferred, "undefined") {
						norm := removeUndefinedUnion(lspNormalizeTypeText(inferred))
						if norm != "" && norm != "never" && norm != "undefined" {
							inferred = lspDisplayHirType(hir, norm)
						} else if exprDefault != nil {
							inferred = lspInferArgTypeText(hir, check, declSF, exprDefault)
						}
					}
					if inferred != "" {
						return inferred
					}
				} else if hirCur != "" && hir != nil {
					return lspDisplayHirType(hir, hirCur)
				} else if curType != "" {
					return curType
				}
				// Checker fallback for single-level object destructuring from nominal class/interface instances.
				if len(steps) == 1 && !steps[0].isArray && rootInit != nil {
					init, _ := unwrapConst(rootInit, false)
					if initT := check.GetTypeAtLocation(init); initT != nil {
						if propSym := check.GetPropertyOfType(check.GetNonNullableType(initT), steps[0].propKey); propSym != nil {
							pDecl := propSym.ValueDeclaration
							if pDecl == nil && len(propSym.Declarations) > 0 {
								pDecl = propSym.Declarations[0]
							}
							if s := lspFormatMemberTypeWithReceiver(hir, check, init, pDecl, check.GetTypeOfSymbolAtLocation(propSym, init)); s != "" {
								return s
							}
						}
					}
				}
			}
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindMethodSignature:
			if s := lspFormatFuncSig(hir, check, decl); s != "" {
				return s
			}
		}
	}
	if fallback != nil {
		return lspFormatType(check, fallback)
	}
	return ""
}

func lspLookupObjectTypeLitProp(typeText, propName string) string {
	s := strings.TrimSpace(lspStripOuterParens(typeText))
	if parts := lspSplitTopLevel(s, '|'); len(parts) > 1 {
		var nonNull []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" && p != "undefined" && p != "null" {
				nonNull = append(nonNull, p)
			}
		}
		if len(nonNull) == 0 {
			return ""
		}
		if len(nonNull) == 1 {
			s = strings.TrimSpace(lspStripOuterParens(nonNull[0]))
		} else {
			var out []string
			seen := map[string]bool{}
			for _, arm := range nonNull {
				if v := lspLookupObjectTypeLitProp(arm, propName); v != "" && !seen[v] {
					seen[v] = true
					out = append(out, v)
				}
			}
			return strings.Join(out, " | ")
		}
	}
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return ""
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return ""
	}
	// Split top-level fields by `;` or `,`
	var members []string
	depth := 0
	start := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (inner[i-1] == '-' || inner[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ';', ',':
			if depth == 0 {
				members = append(members, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	members = append(members, strings.TrimSpace(inner[start:]))
	for _, m := range members {
		if m == "" {
			continue
		}
		if strings.HasPrefix(m, "get ") {
			rest := strings.TrimSpace(m[len("get "):])
			if lp := strings.Index(rest, "()"); lp > 0 {
				after := strings.TrimSpace(rest[lp+2:])
				if strings.HasPrefix(after, ":") && strings.TrimSpace(rest[:lp]) == propName {
					return strings.TrimSpace(after[1:])
				}
			}
			continue
		}
		if rest, isRO := lspTrimReadonlyKeyword(m); isRO {
			m = rest
		}
		colon := lspFindTopLevelColon(m)
		if colon <= 0 {
			continue
		}
		lhs := strings.TrimSpace(m[:colon])
		opt := strings.HasSuffix(lhs, "?")
		lhs = strings.TrimSpace(strings.TrimSuffix(lhs, "?"))
		if lhs == propName {
			val := strings.TrimSpace(m[colon+1:])
			if opt && val != "" {
				return val + " | undefined"
			}
			return val
		}
	}
	return ""
}

func lspParseSigParts(sig string) ([]string, string, bool) {
	_, sig = lspSplitGenericSigPrefix(sig)
	if !strings.HasPrefix(sig, "(") {
		return nil, "", false
	}
	closeParen, arrowIdx := lspFindTopLevelArrow(sig)
	if closeParen <= 0 || arrowIdx < closeParen {
		return nil, "", false
	}
	pPart := strings.TrimSpace(sig[1:closeParen])
	rPart := strings.TrimSpace(sig[arrowIdx+2:])
	var params []string
	if pPart != "" {
		params = lspSplitTopLevel(pPart, ',')
	}
	return params, rPart, true
}

func lspResolveShorthandValueSym(check *checker.Checker, decl *ast.Node) *ast.Symbol {
	if check == nil || decl == nil {
		return nil
	}
	sym := check.GetShorthandAssignmentValueSymbol(decl)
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

func lspReturnExprsAreClean(sf *ast.SourceFile, declNode *ast.Node, synDiags []*ast.Diagnostic) bool {
	if declNode == nil || sf == nil || len(synDiags) == 0 {
		return true
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	clean := true
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || !clean {
			return
		}
		if n != body && (n.Kind == ast.KindFunctionDeclaration || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindArrowFunction || n.Kind == ast.KindMethodDeclaration || n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor || n.Kind == ast.KindClassDeclaration) {
			return
		}
		if n.Kind == ast.KindReturnStatement {
			if expr := n.AsReturnStatement().Expression; expr != nil {
				exprStart := scanner.SkipTrivia(sf.Text(), expr.Pos())
				stmtEnd := n.End()
				for _, d := range synDiags {
					if d == nil {
						continue
					}
					dStart, dEnd := d.Pos(), d.End()
					if dEnd < dStart {
						dEnd = dStart
					}
					if (dStart < stmtEnd && dEnd > exprStart) || (dStart == dEnd && dStart >= exprStart && dStart <= stmtEnd) {
						clean = false
						return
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
	return clean
}

func lspBodyHasValueReturn(declNode *ast.Node) bool {
	if declNode == nil {
		return false
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		if n != body && (n.Kind == ast.KindFunctionDeclaration || n.Kind == ast.KindFunctionExpression || n.Kind == ast.KindArrowFunction || n.Kind == ast.KindMethodDeclaration || n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor || n.Kind == ast.KindClassDeclaration) {
			return
		}
		if n.Kind == ast.KindReturnStatement && n.AsReturnStatement().Expression != nil {
			found = true
			return
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return false
		})
	}
	walk(body)
	return found
}

func lspBodyIsClean(sf *ast.SourceFile, declNode *ast.Node, synDiags []*ast.Diagnostic) bool {
	if declNode == nil || sf == nil {
		return false
	}
	var body *ast.Node
	switch declNode.Kind {
	case ast.KindFunctionDeclaration:
		body = declNode.AsFunctionDeclaration().Body
	case ast.KindMethodDeclaration:
		body = declNode.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = declNode.AsGetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	return nodeCleanOfSyntaxDiags(sf, body, synDiags)
}

func lspCollectHotReloadSignatures(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, synDiags []*ast.Diagnostic, anySyntaxBroken bool, prevSigs map[string]string, hirProg *tsfgHirProgram) (map[string]string, []tsfgLspDiagnostic) {
	sigs := map[string]string{}
	var warnings []tsfgLspDiagnostic
	if sf.Statements == nil {
		return sigs, warnings
	}
	hirSigByKey := map[string]string{}
	if hirProg != nil {
		for _, fn := range hirProg.Functions {
			if fn.ModulePath != sf.FileName() || fn.Kind == "closure" || fn.Kind == "module_init" || strings.HasSuffix(fn.ID, "$bridge") {
				continue
			}
			startIdx := 0
			if len(fn.Params) > 0 && fn.Params[0].Name == "this" {
				startIdx = 1
			}
			pStrs := make([]string, 0, len(fn.Params)-startIdx)
			var declParams []*ast.Node
			var declRet *ast.Node
			if hir != nil {
				if fd := hir.fnDeclByID[fn.ID]; fd != nil {
					switch fd.Kind {
					case ast.KindFunctionDeclaration:
						f := fd.AsFunctionDeclaration()
						declParams = runtimeParamNodes(f.Parameters)
						declRet = f.Type
					case ast.KindMethodDeclaration:
						m := fd.AsMethodDeclaration()
						declParams = runtimeParamNodes(m.Parameters)
						declRet = m.Type
					case ast.KindConstructor:
						c := fd.AsConstructorDeclaration()
						declParams = runtimeParamNodes(c.Parameters)
					case ast.KindGetAccessor:
						g := fd.AsGetAccessorDeclaration()
						declRet = g.Type
					case ast.KindSetAccessor:
						s := fd.AsSetAccessorDeclaration()
						declParams = runtimeParamNodes(s.Parameters)
					}
				}
			}
			for i := startIdx; i < len(fn.Params); i++ {
				ptStr := lspNormalizeTypeText(lspDisplayHirType(hir, fn.Params[i].Type))
				pi := i - startIdx
				if check != nil && pi >= 0 && pi < len(declParams) {
					if pt := check.GetTypeAtLocation(declParams[pi]); pt != nil {
						if _, extras, ok := check.TSFGExtractBrandComponents(pt); ok && len(extras) > 0 {
							ptStr = lspNormalizeTypeText(lspFormatType(check, pt))
						}
					}
				}
				pStrs = append(pStrs, ptStr)
			}
			retT := lspNormalizeTypeText(lspDisplayHirType(hir, fn.ReturnType))
			if check != nil && declRet != nil {
				if rt := check.GetTypeFromTypeNode(declRet); rt != nil {
					if _, extras, ok := check.TSFGExtractBrandComponents(rt); ok && len(extras) > 0 {
						retT = lspNormalizeTypeText(lspFormatType(check, rt))
					}
				}
			}
			if retT == "" {
				retT = "void"
			}
			key := fn.Name
			if fn.Kind == "constructor" {
				if strings.HasSuffix(fn.Name, ".constructor") {
					key = strings.TrimSuffix(fn.Name, ".constructor") + "#constructor"
				} else if !strings.HasSuffix(fn.Name, "#constructor") {
					key = fn.Name + "#constructor"
				}
				retT = "void"
			} else if idx := strings.LastIndex(fn.Name, "#"); idx >= 0 {
				switch fn.Kind {
				case "getter":
					key = fn.Name[:idx] + "#get:" + fn.Name[idx+1:]
				case "setter":
					key = fn.Name[:idx] + "#set:" + fn.Name[idx+1:]
				case "static_method":
					key = fn.Name[:idx] + "#static:" + fn.Name[idx+1:]
				case "static_getter":
					key = fn.Name[:idx] + "#static_get:" + fn.Name[idx+1:]
				case "static_setter":
					key = fn.Name[:idx] + "#static_set:" + fn.Name[idx+1:]
				}
			}
			hirSigByKey[key] = fmt.Sprintf("(%s)=>%s", strings.Join(pStrs, ","), retT)
		}
	}
	buildFallbackSig := func(params []*ast.Node, retNode *ast.Node, declNode *ast.Node) string {
		var sigParts []string
		for _, p := range filterThisParamNodes(params) {
			pd := p.AsParameterDeclaration()
			var pt string
			if pd.Type == nil && pd.Initializer != nil {
				pt = lspFormatInitDisplayType(hir, check, sf, pd.Initializer)
			}
			if pt == "" {
				pt = lspFormatDeclType(check, sf, pd.Type, check.GetTypeAtLocation(p))
			}
			pt = lspNormalizeTypeText(pt)
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = lspNormalizeTypeText(pt + "|undefined")
			}
			sigParts = append(sigParts, pt)
		}
		retT := "void"
		if retNode != nil {
			retT = lspNormalizeTypeText(trimmedNodeText(sf, retNode))
		} else if declNode != nil && declNode.Kind != ast.KindSetAccessor && declNode.Kind != ast.KindConstructor {
			inferred := ""
			inferredRaw := ""
			if hir != nil {
				inferredRaw = hir.lspInferBodyReturn(sf, declNode)
				if inferredRaw != "" && !strings.Contains(inferredRaw, "unknown") {
					inferred = lspNormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
				}
			}
			if inferred != "" {
				retT = inferred
			} else if sig := check.GetSignatureFromDeclaration(declNode); sig != nil {
				retCT := check.GetReturnTypeOfSignature(sig)
				if inferredRaw != "" && strings.Contains(inferredRaw, "unknown") &&
					(retCT == nil || retCT.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0) {
					retT = lspNormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
				} else {
					retT = lspNormalizeTypeText(lspFormatType(check, retCT))
				}
			} else if inferredRaw != "" {
				retT = lspNormalizeTypeText(lspDisplayHirType(hir, inferredRaw))
			}
		}
		tpPrefix := ""
		if declNode != nil {
			var tps []*ast.Node
			switch declNode.Kind {
			case ast.KindFunctionDeclaration:
				if tl := declNode.AsFunctionDeclaration().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindMethodDeclaration:
				if tl := declNode.AsMethodDeclaration().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindArrowFunction:
				if tl := declNode.AsArrowFunction().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			case ast.KindFunctionExpression:
				if tl := declNode.AsFunctionExpression().TypeParameters; tl != nil {
					tps = tl.Nodes
				}
			}
			if len(tps) > 0 {
				tpNames := make([]string, 0, len(tps))
				for _, tp := range tps {
					if tp != nil {
						tpNames = append(tpNames, lspNormalizeTypeText(trimmedNodeText(sf, tp)))
					}
				}
				tpPrefix = "<" + strings.Join(tpNames, ",") + ">"
			}
		}
		return fmt.Sprintf("%s(%s)=>%s", tpPrefix, strings.Join(sigParts, ","), retT)
	}
	recordSig := func(key string, nameNode *ast.Node, params []*ast.Node, retNode *ast.Node, declNode *ast.Node) {
		sigStr, fromHir := hirSigByKey[key]
		if !fromHir {
			// Generic functions/classes are not lowered into concrete HIR entries; format their declared signature directly.
			// If HIR recovery was bypassed entirely (e.g. TS2589/TS2590), preserve any existing baseline cleanly.
			if hirProg == nil && prevSigs != nil {
				if old, ok := prevSigs[key]; ok {
					sigs[key] = old
					return
				}
			}
			sigStr = buildFallbackSig(params, retNode, declNode)
		}
		if prevSigs != nil {
			if old, ok := prevSigs[key]; ok && lspNormalizeHotReloadSig(old) != lspNormalizeHotReloadSig(sigStr) {
				paramsClean := true
				for _, p := range params {
					if !nodeCleanOfSyntaxDiags(sf, p, synDiags) {
						paramsClean = false
						break
					}
				}
				retNodeClean := retNode == nil || nodeCleanOfSyntaxDiags(sf, retNode, synDiags)
				if !paramsClean || !retNodeClean {
					sigs[key] = old
					return
				}
				retAnnotated := retNode != nil || (declNode != nil && (declNode.Kind == ast.KindSetAccessor || declNode.Kind == ast.KindConstructor))
				bodyClean := lspBodyIsClean(sf, declNode, synDiags)
				if !retAnnotated && (!bodyClean || anySyntaxBroken) {
					oldTP, _ := lspSplitGenericSigPrefix(old)
					newTP, _ := lspSplitGenericSigPrefix(sigStr)
					oldParams, _, okO := lspParseSigParts(old)
					newParams, newRet, okN := lspParseSigParts(sigStr)
					if okO && okN && lspNormalizeTypeText(oldTP) == lspNormalizeTypeText(newTP) && len(oldParams) == len(newParams) {
						sameParams := true
						for i := range oldParams {
							if lspNormalizeHotReloadParam(oldParams[i]) != lspNormalizeHotReloadParam(newParams[i]) {
								sameParams = false
								break
							}
						}
						if sameParams && (newRet == "unknown" || (newRet == "void" && (!bodyClean || lspBodyHasValueReturn(declNode))) || (!bodyClean && !lspReturnExprsAreClean(sf, declNode, synDiags))) {
							sigs[key] = old
							return
						}
					}
				}
				sigs[key] = sigStr
				warnings = append(warnings, tsfgLspDiagnostic{
					Code:     "r09-hot-reload-signature-change",
					RuleID:   "r09-hot-reload-signature-change",
					Message:  fmt.Sprintf("Hot-reload warning: signature of '%s' changed from %s to %s; function-level patch will be rejected unless module reload is used", key, old, sigStr),
					Range:    lspRangeFromNode(sf, nameNode),
					Severity: 2,
					Source:   "tsfg-lsp",
				})
				return
			}
		}
		sigs[key] = sigStr
	}
	var walk func(stmts []*ast.Node, prefix string)
	walk = func(stmts []*ast.Node, prefix string) {
		for _, stmt := range stmts {
			if stmt == nil {
				continue
			}
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), prefix); bodyStmts != nil {
					walk(bodyStmts, sub)
				}
			case ast.KindVariableStatement:
				vs := stmt.AsVariableStatement()
				if vs.DeclarationList == nil {
					continue
				}
				for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
					vd := d.AsVariableDeclaration()
					if vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier || vd.Initializer == nil {
						continue
					}
					init := vd.Initializer
					for init != nil && init.Kind == ast.KindParenthesizedExpression {
						init = init.AsParenthesizedExpression().Expression
					}
					if init == nil || (init.Kind != ast.KindArrowFunction && init.Kind != ast.KindFunctionExpression) {
						continue
					}
					key := vd.Name().Text()
					if prefix != "" {
						key = prefix + "." + key
					}
					if _, already := sigs[key]; already {
						continue
					}
					var params []*ast.Node
					var retNode *ast.Node
					if init.Kind == ast.KindArrowFunction {
						af := init.AsArrowFunction()
						if af.Parameters != nil {
							params = af.Parameters.Nodes
						}
						retNode = af.Type
					} else {
						fe := init.AsFunctionExpression()
						if fe.Parameters != nil {
							params = fe.Parameters.Nodes
						}
						retNode = fe.Type
					}
					recordSig(key, vd.Name(), params, retNode, init)
				}
			case ast.KindExportAssignment:
				ea := stmt.AsExportAssignment()
				if ea.IsExportEquals || ea.Expression == nil {
					continue
				}
				init := ea.Expression
				for init != nil && init.Kind == ast.KindParenthesizedExpression {
					init = init.AsParenthesizedExpression().Expression
				}
				if init == nil || (init.Kind != ast.KindArrowFunction && init.Kind != ast.KindFunctionExpression) {
					continue
				}
				key := "default"
				if prefix != "" {
					key = prefix + "." + key
				}
				if _, already := sigs[key]; already {
					continue
				}
				var params []*ast.Node
				var retNode *ast.Node
				if init.Kind == ast.KindArrowFunction {
					af := init.AsArrowFunction()
					if af.Parameters != nil {
						params = af.Parameters.Nodes
					}
					retNode = af.Type
				} else {
					fe := init.AsFunctionExpression()
					if fe.Parameters != nil {
						params = fe.Parameters.Nodes
					}
					retNode = fe.Type
				}
				recordSig(key, init, params, retNode, init)
			case ast.KindFunctionDeclaration:
				fd := stmt.AsFunctionDeclaration()
				if fd.Body == nil {
					continue
				}
				var key string
				var spanNode *ast.Node
				if fd.Name() != nil {
					key = fd.Name().Text()
					spanNode = fd.Name()
				} else if hasDefaultModifier(stmt) {
					key = "default"
					spanNode = stmt
				} else {
					continue
				}
				if prefix != "" {
					key = prefix + "." + key
				}
				if _, already := sigs[key]; already {
					continue
				}
				var params []*ast.Node
				if fd.Parameters != nil {
					params = fd.Parameters.Nodes
				}
				recordSig(key, spanNode, params, fd.Type, stmt)
			case ast.KindClassDeclaration:
				cd := stmt.AsClassDeclaration()
				if cd.Members == nil {
					continue
				}
				var clsKey string
				if cd.Name() != nil {
					clsKey = cd.Name().Text()
				} else if hasDefaultModifier(stmt) {
					clsKey = "default"
				} else {
					continue
				}
				if prefix != "" {
					clsKey = prefix + "." + clsKey
				}
				for _, m := range cd.Members.Nodes {
					switch m.Kind {
					case ast.KindConstructor:
						ctor := m.AsConstructorDeclaration()
						if ctor.Body == nil {
							continue
						}
						if _, already := sigs[clsKey+"#constructor"]; already {
							continue
						}
						var params []*ast.Node
						if ctor.Parameters != nil {
							params = ctor.Parameters.Nodes
						}
						recordSig(clsKey+"#constructor", m, params, nil, m)
					case ast.KindMethodDeclaration:
						md := m.AsMethodDeclaration()
						if md.Name() == nil || md.Body == nil {
							continue
						}
						var params []*ast.Node
						if md.Parameters != nil {
							params = md.Parameters.Nodes
						}
						sep := "#"
						if hasStaticModifier(m) {
							sep = "#static:"
						}
						mKey := clsKey + sep + lspPropNameText(md.Name())
						if _, already := sigs[mKey]; already {
							continue
						}
						recordSig(mKey, md.Name(), params, md.Type, m)
					case ast.KindGetAccessor:
						ga := m.AsGetAccessorDeclaration()
						if ga.Name() != nil && ga.Body != nil {
							sep := "#get:"
							if hasStaticModifier(m) {
								sep = "#static_get:"
							}
							gKey := clsKey + sep + lspPropNameText(ga.Name())
							if _, already := sigs[gKey]; !already {
								recordSig(gKey, ga.Name(), nil, ga.Type, m)
							}
						}
					case ast.KindSetAccessor:
						sa := m.AsSetAccessorDeclaration()
						if sa.Name() != nil && sa.Body != nil {
							var params []*ast.Node
							if sa.Parameters != nil {
								params = sa.Parameters.Nodes
							}
							sep := "#set:"
							if hasStaticModifier(m) {
								sep = "#static_set:"
							}
							sKey := clsKey + sep + lspPropNameText(sa.Name())
							if _, already := sigs[sKey]; !already {
								recordSig(sKey, sa.Name(), params, nil, m)
							}
						}
					}
				}
			}
		}
	}
	walk(sf.Statements.Nodes, "")
	return sigs, warnings
}

func findNodeAtPosition(sf *ast.SourceFile, pos int) *ast.Node {
	var best *ast.Node
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if pos < n.Pos() || pos > n.End() {
			return
		}
		// Skip trivia when matching token boundaries.
		best = n
		n.ForEachChild(func(ch *ast.Node) bool {
			if pos >= ch.Pos() && pos <= ch.End() {
				walk(ch)
			}
			return false
		})
	}
	walk(sf.AsNode())
	return best
}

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

func lspHover(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, line, character int) *tsfgLspHover {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := findNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindSourceFile || node.Kind == ast.KindEndOfFile {
		return nil
	}
	if node.Kind == ast.KindThisKeyword && isDisallowedThisNode(node) {
		r := lspRangeFromNode(sf, node)
		return &tsfgLspHover{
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
			switch {
			case lspHasDec(check, decl, "component", "tsfgComponent"):
				prefix = "@component "
			case lspHasDec(check, decl, "value", "tsfgValue"):
				prefix = "@value "
			case lspHasDec(check, decl, "system"):
				prefix = "@system "
			case lspHasDec(check, decl, "gpu_kernel"):
				prefix = "@gpu_kernel "
			case lspHasDec(check, decl, "abi"):
				prefix = "@abi "
			}
		}
		name := lspCleanSymbolName(sym, decl, node)
		var typeStr string
		if node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression && node.Parent.AsPropertyAccessExpression().Name() == node {
			paNode := node.Parent
			typeStr = lspFormatMemberTypeWithReceiver(hir, check, paNode.AsPropertyAccessExpression().Expression, decl, t)
			// Respect DeepReadonly / Readonly mapped views on property accesses (e.g. `d.inner`, `if (d instanceof SubOuter) { d.subInner }`).
			if hir != nil {
				if hirPropT := hir.lspInferExprType(sf, paNode); hirPropT != "" && hirPropT != "unknown" {
					hasROView := false
					for _, arm := range splitUnionTopLevel(removeNullishUnion(hirPropT)) {
						if strings.HasPrefix(arm, "ro:") || hir.readonlyViewBase[arm] != "" {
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
					if narrowedProp := hir.lspInferExprType(sf, paNode); narrowedProp != "" && narrowedProp != "unknown" {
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
						if narrowed := hir.lspInferExprType(sf, node); narrowed != "" && narrowed != "unknown" {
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
			detail = fmt.Sprintf("(enum member) %s: %s", name, enumMemberBackingType(hir, check, decl))
		case decl != nil && decl.Kind == ast.KindTypeAliasDeclaration:
			if tsfgScalarTypes[name] {
				detail = fmt.Sprintf("type %s (tsfg fixed-width scalar)", name)
			} else if tad := decl.AsTypeAliasDeclaration(); tad.Type != nil {
				aliasSF := ast.GetSourceFileOfNode(decl)
				detail = fmt.Sprintf("type %s = %s", name, trimmedNodeText(aliasSF, tad.Type))
			} else {
				detail = fmt.Sprintf("type %s", name)
			}
		case decl != nil && decl.Kind == ast.KindMethodDeclaration:
			detail = fmt.Sprintf("(method) %s: %s", name, typeStr)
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

	r := lspRangeFromNode(sf, node)
	return &tsfgLspHover{
		Contents: "```ts\n" + detail + "\n```",
		Range:    &r,
	}
}

func lspDefinition(check *checker.Checker, sf *ast.SourceFile, line, character int) *tsfgLspLocation {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := findNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindThisKeyword && isDisallowedThisNode(node) {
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
	return &tsfgLspLocation{
		File:  declFile.FileName(),
		Range: lspRangeFromNode(declFile, nameNode),
	}
}

var tsfgLspBuiltinCompletions = []tsfgLspCompletionItem{
	{Label: "i8", Kind: 25, Detail: "8-bit signed integer"},
	{Label: "i16", Kind: 25, Detail: "16-bit signed integer"},
	{Label: "i32", Kind: 25, Detail: "32-bit signed integer"},
	{Label: "i64", Kind: 25, Detail: "64-bit signed integer"},
	{Label: "u8", Kind: 25, Detail: "8-bit unsigned integer"},
	{Label: "u16", Kind: 25, Detail: "16-bit unsigned integer"},
	{Label: "u32", Kind: 25, Detail: "32-bit unsigned integer"},
	{Label: "u64", Kind: 25, Detail: "64-bit unsigned integer"},
	{Label: "isize", Kind: 25, Detail: "pointer-width signed integer"},
	{Label: "usize", Kind: 25, Detail: "pointer-width unsigned integer"},
	{Label: "f16", Kind: 25, Detail: "16-bit IEEE 754 binary16 float"},
	{Label: "f32", Kind: 25, Detail: "32-bit IEEE 754 binary32 float"},
	{Label: "f64", Kind: 25, Detail: "64-bit IEEE 754 binary64 float"},
	{Label: "bool", Kind: 25, Detail: "boolean"},
	{Label: "ReadSpan", Kind: 8, Detail: "ReadSpan<T> non-escaping readonly array borrow"},
	{Label: "Span", Kind: 8, Detail: "Span<T> non-escaping mutable array borrow"},
	{Label: "StringView", Kind: 8, Detail: "StringView non-escaping UTF-8 slice"},
	{Label: "Query", Kind: 8, Detail: "Query<[Write<T>, Read<U>]> ECS archetype query"},
	{Label: "Read", Kind: 8, Detail: "Read<T> immutable ECS component access"},
	{Label: "Write", Kind: 8, Detail: "Write<T> exclusive mutable ECS component access"},
	{Label: "Handle", Kind: 8, Detail: "Handle<T> generation-checked handle"},
	{Label: "@value", Kind: 14, Detail: "Value-semantics class decorator"},
	{Label: "@component", Kind: 14, Detail: "ECS SoA component decorator"},
	{Label: "@system", Kind: 14, Detail: "ECS parallel system decorator"},
	{Label: "@gpu_kernel", Kind: 14, Detail: "Vulkan 1.3 SPIR-V compute kernel decorator"},
	{Label: "@abi", Kind: 14, Detail: "Native C/Zig ABI boundary decorator"},
}

func lspCompletion(hir *hirCompiler, prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int) []tsfgLspCompletionItem {
	pos := lspOffsetFromLineChar(sf, line, character)
	text := sf.Text()
	// Check member completion right after '.' OR with partial identifier prefix after '.' (e.g. `p.val`)
	wordStart := pos
	for wordStart > 0 && isIdentChar(text[wordStart-1]) {
		wordStart--
	}
	if wordStart > 0 && text[wordStart-1] == '#' {
		wordStart--
	}
	memberPrefix := text[wordStart:pos]
	dotPos := wordStart - 1
	for dotPos >= 0 && (text[dotPos] == ' ' || text[dotPos] == '\t') {
		dotPos--
	}
	if dotPos >= 0 && text[dotPos] == '.' {
		lhsEnd := dotPos - 1
		if lhsEnd >= 0 && text[lhsEnd] == '?' {
			lhsEnd--
		}
		for lhsEnd >= 0 && (text[lhsEnd] == ' ' || text[lhsEnd] == '\t') {
			lhsEnd--
		}
		lhsNode := findNodeStrictlyAtPosition(sf, lhsEnd)
		if lhsNode == nil {
			lhsNode = findNodeAtPosition(sf, lhsEnd)
		}
		if lhsNode != nil && lhsNode.Parent != nil && lhsNode.Parent.Kind == ast.KindPropertyAccessExpression && lhsNode.Parent.AsPropertyAccessExpression().Name() == lhsNode {
			lhsNode = lhsNode.Parent
		}
		if lhsNode != nil {
			if lhsNode.Kind == ast.KindThisKeyword && isDisallowedThisNode(lhsNode) {
				return nil
			}
			t := check.GetTypeAtLocation(lhsNode)
			if t != nil {
				t = check.GetNonNullableType(t)
				hirRecvType := removeNullishUnion(hir.lspInferExprType(sf, lhsNode))
				isReadonlyRecv := false
				isDeepReadonlyRecv := false
				roArmCount := 0
				deepRoArmCount := 0
				var roBaseTDs []*tsfgHirTypeDecl
				for _, arm := range splitUnionTopLevel(hirRecvType) {
					if baseID := hir.readonlyViewBase[arm]; baseID != "" {
						isReadonlyRecv = true
						roArmCount++
						if strings.HasPrefix(arm, "ro:deep:") {
							deepRoArmCount++
						}
						if btd := hir.typeByID[baseID]; btd != nil {
							roBaseTDs = append(roBaseTDs, btd)
						}
					}
				}
				if roArmCount > 0 && roArmCount == deepRoArmCount {
					isDeepReadonlyRecv = true
				}
				if !isReadonlyRecv && t != nil {
					if alias := t.Alias(); alias != nil && alias.Symbol() != nil && (alias.Symbol().Name == "Readonly" || alias.Symbol().Name == "DeepReadonly") {
						isReadonlyRecv = true
						if alias.Symbol().Name == "DeepReadonly" {
							isDeepReadonlyRecv = true
						}
						if len(alias.TypeArguments()) == 1 && alias.TypeArguments()[0] != nil {
							if sym := check.GetNonNullableType(alias.TypeArguments()[0]).Symbol(); sym != nil && hir != nil {
								if btd := hir.typeBySym[sym]; btd != nil {
									roBaseTDs = append(roBaseTDs, btd)
								}
							}
						}
					}
				}
				if isReadonlyRecv && len(roBaseTDs) == 0 && hir != nil {
					for _, arm := range splitUnionTopLevel(hirRecvType) {
						if btd := hir.typeByID[arm]; btd != nil && (btd.Kind == "struct_lit" || btd.Kind == "interface") {
							roBaseTDs = append(roBaseTDs, btd)
						}
					}
				}
				var mutAnalysis *tsfgReadonlyMutAnalysis
				if isReadonlyRecv && hir != nil {
					prevSyn := hir.synDiagsByFile
					hir.synDiagsByFile = map[string][]*ast.Diagnostic{}
					hir.runSpeculative(func() {
						hir.prescanAllCaptures()
						hir.lowerAllDeclarations()
					})
					hir.synDiagsByFile = prevSyn
					mutAnalysis = hir.buildReadonlyMutationAnalysis()
				}
				var items []tsfgLspCompletionItem
				for _, prop := range check.GetPropertiesOfType(t) {
					if prop.Name == "" || !utf8.ValidString(prop.Name) ||
						strings.HasPrefix(prop.Name, "__tsfg") ||
						strings.HasPrefix(prop.Name, "\xfe") ||
						strings.HasPrefix(prop.Name, "\xff") ||
						strings.HasPrefix(prop.Name, "@") ||
						strings.HasPrefix(prop.Name, "__@") {
						continue
					}
					if memberPrefix != "" && !strings.HasPrefix(prop.Name, memberPrefix) {
						continue
					}
					pDecl := prop.ValueDeclaration
					hasReadableDecl := false
					hasSetterDecl := false
					for _, d := range prop.Declarations {
						if d.Kind == ast.KindSetAccessor {
							hasSetterDecl = true
						} else {
							hasReadableDecl = true
						}
					}
					if isReadonlyRecv {
						// Exclude setter-only members on Readonly<T> / Query<[Read<T>]>
						if hasSetterDecl && !hasReadableDecl {
							continue
						}
						// Exclude this-mutating methods, mutating getters, and mutating arrow-function properties
						// using the exact shared HIR readonly mutation analysis (plus object-literal AST fallback).
						hasObjLitInit := lspResolveObjectLiteral(check, lhsNode, prop) != nil
						if mutAnalysis != nil {
							mutates := false
							for _, btd := range roBaseTDs {
								if mutAnalysis.fieldClosureMutatesOnBaseView(btd, prop.Name, isDeepReadonlyRecv) {
									mutates = true
									break
								}
								if (!hasObjLitInit || btd.Kind == "class") && mutAnalysis.methodMutatesOnBaseView(btd, prop.Name, "", isDeepReadonlyRecv) {
									mutates = true
									break
								}
							}
							if mutates {
								continue
							}
						}
						if lspObjLitMemberMutatesThis(check, lhsNode, prop, prop.Name) {
							continue
						}
					}
					pt := check.GetTypeOfSymbolAtLocation(prop, lhsNode)
					kind := 5 // Field
					if len(check.GetSignaturesOfType(pt, checker.SignatureKindCall)) > 0 {
						kind = 2 // Method
					}
					if pDecl == nil || pDecl.Kind == ast.KindSetAccessor {
						for _, d := range prop.Declarations {
							if d.Kind == ast.KindGetAccessor || d.Kind == ast.KindPropertyDeclaration || d.Kind == ast.KindPropertySignature {
								pDecl = d
								break
							}
						}
						if pDecl == nil && len(prop.Declarations) > 0 {
							pDecl = prop.Declarations[0]
						}
					}
					items = append(items, tsfgLspCompletionItem{
						Label:  prop.Name,
						Kind:   kind,
						Detail: lspFormatMemberTypeWithReceiver(hir, check, lhsNode, pDecl, pt),
					})
				}
				seenMember := make(map[string]bool, len(items))
				for _, it := range items {
					seenMember[it.Label] = true
				}
				// Expose accessible ES `#private` members from enclosing classes on compatible instance/static receivers.
				isStaticRecv := len(check.GetConstructSignatures(t)) > 0
				for enc := lhsNode; enc != nil; enc = enc.Parent {
					if enc.Kind != ast.KindClassDeclaration && enc.Kind != ast.KindClassExpression {
						continue
					}
					var members *ast.NodeList
					if enc.Kind == ast.KindClassDeclaration {
						members = enc.AsClassDeclaration().Members
					} else {
						members = enc.AsClassExpression().Members
					}
					if members == nil {
						continue
					}
					clsSym := enc.Symbol()
					if clsSym == nil {
						continue
					}
					accessible := false
					if isStaticRecv {
						accessible = t.Symbol() == clsSym
					} else {
						instT := check.GetDeclaredTypeOfSymbol(clsSym)
						if instT != nil && t.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsNever) == 0 && (t == instT || t.Symbol() == clsSym || check.IsTypeAssignableTo(t, instT)) {
							accessible = true
						}
					}
					if !accessible {
						continue
					}
					for _, m := range members.Nodes {
						if m == nil || m.Name() == nil || m.Name().Kind != ast.KindPrivateIdentifier {
							continue
						}
						if hasStaticModifier(m) != isStaticRecv {
							continue
						}
						pname := m.Name().Text()
						if seenMember[pname] {
							continue
						}
						if memberPrefix != "" && !strings.HasPrefix(pname, memberPrefix) {
							continue
						}
						if isReadonlyRecv {
							if m.Kind == ast.KindSetAccessor {
								continue
							}
							if mutAnalysis != nil {
								mKey := classMemberKey(enc, pname)
								mutates := false
								for _, btd := range roBaseTDs {
									if mutAnalysis.fieldClosureMutatesOnBaseView(btd, mKey, isDeepReadonlyRecv) || mutAnalysis.methodMutatesOnBaseView(btd, mKey, "", isDeepReadonlyRecv) {
										mutates = true
										break
									}
								}
								if mutates {
									continue
								}
							}
						}
						kind := 5
						if m.Kind == ast.KindMethodDeclaration {
							kind = 2
						}
						seenMember[pname] = true
						items = append(items, tsfgLspCompletionItem{
							Label:  pname,
							Kind:   kind,
							Detail: lspFormatDeclOrCheckerType(hir, check, m, check.GetTypeAtLocation(m)),
						})
					}
				}
				sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
				return items
			}
		}
	}

	// Identifier/scope completion across current file, workspace files, package .d.ts, and builtins.
	prefix := ""
	p := pos
	for p > 0 && isIdentChar(text[p-1]) {
		p--
	}
	if p < pos {
		prefix = text[p:pos]
	}
	if p > 0 && text[p-1] == '@' {
		prefix = "@" + prefix
	}

	seen := map[string]bool{}
	var items []tsfgLspCompletionItem
	add := func(it tsfgLspCompletionItem) {
		if seen[it.Label] {
			return
		}
		if prefix != "" && !strings.HasPrefix(it.Label, prefix) {
			return
		}
		seen[it.Label] = true
		items = append(items, it)
	}

	// Collect lexically visible parameters, locals, catch bindings, loop vars, and nested declarations enclosing cursor.
	lspCollectEnclosingScopeCompletions(hir, check, sf, pos, p, add)

	for _, b := range tsfgLspBuiltinCompletions {
		add(b)
	}

	// Add symbols from all non-prelude program files (including workspace files and virtual .tpkg .d.ts files).
	for _, f := range prog.GetSourceFiles() {
		fn := f.FileName()
		if isTsfgPreludePath(fn) {
			continue
		}
		if f.Statements == nil {
			continue
		}
		for _, stmt := range f.Statements.Nodes {
			lspCollectDeclCompletions(hir, check, stmt, add)
		}
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func lspCollectBindingCompletions(hir *hirCompiler, check *checker.Checker, nameNode, declNode *ast.Node, add func(tsfgLspCompletionItem)) {
	if nameNode == nil {
		return
	}
	switch nameNode.Kind {
	case ast.KindIdentifier:
		detail := lspFormatDeclOrCheckerType(hir, check, declNode, check.GetTypeAtLocation(nameNode))
		if detail == "" {
			detail = "variable"
		}
		add(tsfgLspCompletionItem{Label: nameNode.Text(), Kind: 6, Detail: detail})
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		bp := nameNode.AsBindingPattern()
		if bp != nil && bp.Elements != nil {
			for _, el := range bp.Elements.Nodes {
				if el != nil && el.Kind == ast.KindBindingElement {
					be := el.AsBindingElement()
					lspCollectBindingCompletions(hir, check, be.Name(), el, add)
				}
			}
		}
	}
}

func lspCollectEnclosingScopeCompletions(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, pos, identStart int, add func(tsfgLspCompletionItem)) {
	if sf == nil {
		return
	}
	cur := findNodeAtPosition(sf, pos)
	if (cur == nil || cur == sf.AsNode()) && identStart >= 0 && identStart < pos {
		cur = findNodeAtPosition(sf, identStart)
	}
	if (cur == nil || cur == sf.AsNode()) && pos > 0 {
		cur = findNodeAtPosition(sf, pos-1)
	}
	for ; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor, ast.KindArrowFunction, ast.KindFunctionExpression:
			var params []*ast.Node
			switch cur.Kind {
			case ast.KindFunctionDeclaration:
				if p := cur.AsFunctionDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindMethodDeclaration:
				if p := cur.AsMethodDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindConstructor:
				if p := cur.AsConstructorDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindSetAccessor:
				if p := cur.AsSetAccessorDeclaration().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindArrowFunction:
				if p := cur.AsArrowFunction().Parameters; p != nil {
					params = p.Nodes
				}
			case ast.KindFunctionExpression:
				fe := cur.AsFunctionExpression()
				if fe.Parameters != nil {
					params = fe.Parameters.Nodes
				}
				if fe.Name() != nil && fe.Name().Kind == ast.KindIdentifier {
					add(tsfgLspCompletionItem{Label: fe.Name().Text(), Kind: 3, Detail: "function " + fe.Name().Text()})
				}
			}
			for _, param := range filterThisParamNodes(params) {
				if param != nil && param.Kind == ast.KindParameter {
					pd := param.AsParameterDeclaration()
					lspCollectBindingCompletions(hir, check, pd.Name(), param, add)
				}
			}
		case ast.KindCatchClause:
			if vd := cur.AsCatchClause().VariableDeclaration; vd != nil {
				lspCollectBindingCompletions(hir, check, vd.AsVariableDeclaration().Name(), vd, add)
			}
		case ast.KindForStatement:
			if init := cur.AsForStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
				for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
					lspCollectBindingCompletions(hir, check, d.AsVariableDeclaration().Name(), d, add)
				}
			}
		case ast.KindForOfStatement, ast.KindForInStatement:
			if init := cur.AsForInOrOfStatement().Initializer; init != nil && init.Kind == ast.KindVariableDeclarationList {
				for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
					lspCollectBindingCompletions(hir, check, d.AsVariableDeclaration().Name(), d, add)
				}
			}
		case ast.KindBlock, ast.KindCaseClause, ast.KindDefaultClause, ast.KindModuleBlock:
			var stmts []*ast.Node
			switch cur.Kind {
			case ast.KindBlock:
				if cur.AsBlock().Statements != nil {
					stmts = cur.AsBlock().Statements.Nodes
				}
			case ast.KindCaseClause, ast.KindDefaultClause:
				if cur.AsCaseOrDefaultClause().Statements != nil {
					stmts = cur.AsCaseOrDefaultClause().Statements.Nodes
				}
			case ast.KindModuleBlock:
				if cur.AsModuleBlock().Statements != nil {
					stmts = cur.AsModuleBlock().Statements.Nodes
				}
			}
			for _, stmt := range stmts {
				if stmt == nil {
					continue
				}
				if stmt.Kind == ast.KindFunctionDeclaration {
					lspCollectDeclCompletions(hir, check, stmt, add)
				} else if stmt.Pos() <= identStart {
					lspCollectDeclCompletions(hir, check, stmt, add)
				}
			}
		}
	}
}

func lspCollectDeclCompletions(hir *hirCompiler, check *checker.Checker, stmt *ast.Node, add func(tsfgLspCompletionItem)) {
	if stmt == nil {
		return
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		fd := stmt.AsFunctionDeclaration()
		if fd.Name() != nil {
			detail := lspFormatDeclOrCheckerType(hir, check, stmt, check.GetTypeAtLocation(stmt))
			if detail == "" {
				detail = "function " + fd.Name().Text()
			}
			add(tsfgLspCompletionItem{Label: fd.Name().Text(), Kind: 3, Detail: detail})
		}
	case ast.KindClassDeclaration:
		cd := stmt.AsClassDeclaration()
		if cd.Name() != nil {
			add(tsfgLspCompletionItem{Label: cd.Name().Text(), Kind: 7, Detail: "class " + cd.Name().Text()})
		}
	case ast.KindInterfaceDeclaration:
		id := stmt.AsInterfaceDeclaration()
		if id.Name() != nil {
			add(tsfgLspCompletionItem{Label: id.Name().Text(), Kind: 8, Detail: "interface " + id.Name().Text()})
		}
	case ast.KindEnumDeclaration:
		ed := stmt.AsEnumDeclaration()
		if ed.Name() != nil {
			add(tsfgLspCompletionItem{Label: ed.Name().Text(), Kind: 13, Detail: "enum " + ed.Name().Text()})
		}
	case ast.KindTypeAliasDeclaration:
		td := stmt.AsTypeAliasDeclaration()
		if td.Name() != nil {
			add(tsfgLspCompletionItem{Label: td.Name().Text(), Kind: 25, Detail: "type " + td.Name().Text()})
		}
	case ast.KindModuleDeclaration:
		md := stmt.AsModuleDeclaration()
		if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
			add(tsfgLspCompletionItem{Label: md.Name().Text(), Kind: 9, Detail: "namespace " + md.Name().Text()})
		}
	case ast.KindVariableStatement:
		vs := stmt.AsVariableStatement()
		if vs.DeclarationList != nil {
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				lspCollectBindingCompletions(hir, check, vd.Name(), d, add)
			}
		}
	}
}

func lspDocumentSymbols(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile) []tsfgLspDocumentSymbol {
	if sf.Statements == nil {
		return nil
	}
	var collectStmts func(stmts []*ast.Node) []tsfgLspDocumentSymbol
	collectStmts = func(stmts []*ast.Node) []tsfgLspDocumentSymbol {
		var out []tsfgLspDocumentSymbol
		for _, stmt := range stmts {
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				md := stmt.AsModuleDeclaration()
				if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
					sym := tsfgLspDocumentSymbol{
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
					out = append(out, tsfgLspDocumentSymbol{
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
			} else if !hasDefaultModifier(stmt) {
				continue
			}
			sym := tsfgLspDocumentSymbol{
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
							sym.Children = append(sym.Children, tsfgLspDocumentSymbol{
								Name:           lspPropNameText(md.Name()),
								Kind:           6, // Method
								Range:          lspRangeFromNode(sf, m),
								SelectionRange: lspRangeFromNode(sf, md.Name()),
							})
						}
					case ast.KindPropertyDeclaration:
						pd := m.AsPropertyDeclaration()
						if pd.Name() != nil {
							sym.Children = append(sym.Children, tsfgLspDocumentSymbol{
								Name:           lspPropNameText(pd.Name()),
								Kind:           7, // Property
								Range:          lspRangeFromNode(sf, m),
								SelectionRange: lspRangeFromNode(sf, pd.Name()),
							})
						}
					case ast.KindGetAccessor:
						ga := m.AsGetAccessorDeclaration()
						if ga.Name() != nil {
							sym.Children = append(sym.Children, tsfgLspDocumentSymbol{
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
							sym.Children = append(sym.Children, tsfgLspDocumentSymbol{
								Name:           lspPropNameText(sa.Name()),
								Detail:         "set",
								Kind:           7, // Property
								Range:          lspRangeFromNode(sf, m),
								SelectionRange: lspRangeFromNode(sf, sa.Name()),
							})
						}
					case ast.KindConstructor:
						sym.Children = append(sym.Children, tsfgLspDocumentSymbol{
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
				out = append(out, tsfgLspDocumentSymbol{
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
			} else if !hasDefaultModifier(stmt) {
				continue
			}
			detail := lspFormatDeclOrCheckerType(hir, check, stmt, check.GetTypeAtLocation(stmt))
			out = append(out, tsfgLspDocumentSymbol{
				Name:           fnName,
				Detail:         detail,
				Kind:           12, // Function
				Range:          lspRangeFromNode(sf, stmt),
				SelectionRange: lspRangeFromNode(sf, selNode),
			})
		case ast.KindExportAssignment:
			out = append(out, tsfgLspDocumentSymbol{
				Name:           "default",
				Detail:         "export default",
				Kind:           13, // Variable
				Range:          lspRangeFromNode(sf, stmt),
				SelectionRange: lspRangeFromNode(sf, stmt),
			})
		case ast.KindEnumDeclaration:
			ed := stmt.AsEnumDeclaration()
			if ed.Name() != nil {
				out = append(out, tsfgLspDocumentSymbol{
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
						out = append(out, tsfgLspDocumentSymbol{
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

func lspResolveObjectLiteral(check *checker.Checker, lhsNode *ast.Node, propSym *ast.Symbol) *ast.Node {
	if check == nil {
		return nil
	}
	if propSym != nil {
		for _, d := range propSym.Declarations {
			if d != nil && d.Parent != nil && d.Parent.Kind == ast.KindObjectLiteralExpression {
				return d.Parent
			}
		}
	}
	cur := lhsNode
	for cur != nil {
		if cur.Kind == ast.KindParenthesizedExpression {
			cur = cur.AsParenthesizedExpression().Expression
			continue
		}
		if cur.Kind == ast.KindAsExpression {
			cur = cur.AsAsExpression().Expression
			continue
		}
		if cur.Kind == ast.KindObjectLiteralExpression {
			return cur
		}
		if cur.Kind == ast.KindIdentifier {
			if sym := resolveCanonicalSymbol(check, cur); sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindVariableDeclaration {
				init := sym.ValueDeclaration.AsVariableDeclaration().Initializer
				if init != nil && init != cur {
					cur = init
					continue
				}
			}
		}
		break
	}
	return nil
}

func lspObjLitMemberMutatesThis(check *checker.Checker, lhsNode *ast.Node, propSym *ast.Symbol, propName string) bool {
	if check == nil || propName == "" {
		return false
	}
	objLit := lspResolveObjectLiteral(check, lhsNode, propSym)
	if objLit == nil || objLit.AsObjectLiteralExpression().Properties == nil {
		return false
	}
	memberBodies := map[string]*ast.Node{}
	getterNames := map[string]bool{}
	for _, p := range objLit.AsObjectLiteralExpression().Properties.Nodes {
		switch p.Kind {
		case ast.KindMethodDeclaration:
			md := p.AsMethodDeclaration()
			if pn, ok := safePropNameText(md.Name()); ok && md.Body != nil {
				memberBodies[pn] = md.Body
			}
		case ast.KindGetAccessor:
			ga := p.AsGetAccessorDeclaration()
			if pn, ok := safePropNameText(ga.Name()); ok && ga.Body != nil {
				memberBodies[pn] = ga.Body
				getterNames[pn] = true
			}
		case ast.KindPropertyAssignment:
			pa := p.AsPropertyAssignment()
			if pn, ok := safePropNameText(pa.Name()); ok && pa.Initializer != nil {
				if pa.Initializer.Kind == ast.KindArrowFunction {
					memberBodies[pn] = pa.Initializer.AsArrowFunction().Body
				} else if pa.Initializer.Kind == ast.KindFunctionExpression {
					memberBodies[pn] = pa.Initializer.AsFunctionExpression().Body
				}
			}
		}
	}
	isMutatorMethodName := func(name string) bool {
		switch name {
		case "push", "pop", "shift", "unshift", "splice", "reverse", "sort", "fill", "copyWithin", "set", "add", "delete", "clear":
			return true
		}
		return false
	}
	outerAliases := map[string]bool{}
	outerContainers := map[string]bool{}
	if objLit.Parent != nil {
		switch objLit.Parent.Kind {
		case ast.KindVariableDeclaration:
			if vn := objLit.Parent.AsVariableDeclaration().Name(); vn != nil && vn.Kind == ast.KindIdentifier {
				outerAliases[vn.Text()] = true
			}
		case ast.KindBinaryExpression:
			be := objLit.Parent.AsBinaryExpression()
			if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken && be.Right == objLit {
				if be.Left.Kind == ast.KindIdentifier {
					outerAliases[be.Left.Text()] = true
				} else if be.Left.Kind == ast.KindPropertyAccessExpression {
					if root := be.Left.AsPropertyAccessExpression().Expression; root != nil && root.Kind == ast.KindIdentifier {
						outerContainers[root.Text()] = true
					}
				}
			}
		}
		// Find enclosing function/source block to propagate aliases (`const p = o; p = o;`) into `outerAliases`.
		var scopeRoot *ast.Node
		for p := objLit.Parent; p != nil; p = p.Parent {
			switch p.Kind {
			case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindConstructor, ast.KindSourceFile:
				scopeRoot = p
			}
			if scopeRoot != nil {
				break
			}
		}
		if scopeRoot != nil && len(outerAliases) > 0 {
			for pass := 0; pass < 4; pass++ {
				changed := false
				var scan func(n *ast.Node) bool
				scan = func(n *ast.Node) bool {
					if n == nil {
						return false
					}
					switch n.Kind {
					case ast.KindVariableDeclaration:
						vd := n.AsVariableDeclaration()
						if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier && vd.Initializer != nil && vd.Initializer.Kind == ast.KindIdentifier {
							if outerAliases[vd.Initializer.Text()] && !outerAliases[vd.Name().Text()] {
								outerAliases[vd.Name().Text()] = true
								changed = true
							}
						}
					case ast.KindBinaryExpression:
						be := n.AsBinaryExpression()
						if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken && be.Left != nil && be.Right != nil {
							if be.Left.Kind == ast.KindIdentifier && be.Right.Kind == ast.KindIdentifier {
								if outerAliases[be.Right.Text()] && !outerAliases[be.Left.Text()] {
									outerAliases[be.Left.Text()] = true
									changed = true
								}
							}
						}
					}
					n.ForEachChild(scan)
					return false
				}
				scopeRoot.ForEachChild(scan)
				if !changed {
					break
				}
			}
		}
	}
	var memberMutates func(name string, visited map[string]bool) bool
	memberMutates = func(name string, visited map[string]bool) bool {
		if visited[name] {
			return false
		}
		body := memberBodies[name]
		if body == nil {
			return false
		}
		visited[name] = true
		thisAliases := map[string]bool{}
		for a := range outerAliases {
			thisAliases[a] = true
		}
		thisFieldAliases := map[string]bool{}
		thisContainers := map[string]bool{}
		for c := range outerContainers {
			thisContainers[c] = true
		}
		thisFieldContainers := map[string]bool{}
		var holdsThis func(n *ast.Node) bool
		var holdsThisField func(n *ast.Node) bool
		var isDirectThis func(n *ast.Node) bool
		isDirectThis = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindThisKeyword:
				return true
			case ast.KindIdentifier:
				return thisAliases[n.Text()]
			case ast.KindParenthesizedExpression:
				return isDirectThis(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return isDirectThis(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return isDirectThis(n.AsNonNullExpression().Expression)
			case ast.KindPropertyAccessExpression:
				return holdsThis(n.AsPropertyAccessExpression().Expression)
			case ast.KindElementAccessExpression:
				return holdsThis(n.AsElementAccessExpression().Expression)
			}
			return false
		}
		var isThisRooted func(n *ast.Node) bool
		isThisRooted = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			if isDirectThis(n) {
				return true
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisFieldAliases[n.Text()]
			case ast.KindParenthesizedExpression:
				return isThisRooted(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return isThisRooted(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return isThisRooted(n.AsNonNullExpression().Expression)
			case ast.KindPropertyAccessExpression:
				expr := n.AsPropertyAccessExpression().Expression
				return isThisRooted(expr) || holdsThis(expr) || holdsThisField(expr)
			case ast.KindElementAccessExpression:
				expr := n.AsElementAccessExpression().Expression
				return isThisRooted(expr) || holdsThis(expr) || holdsThisField(expr)
			}
			return false
		}
		holdsThis = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisContainers[n.Text()]
			case ast.KindParenthesizedExpression:
				return holdsThis(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return holdsThis(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return holdsThis(n.AsNonNullExpression().Expression)
			case ast.KindArrayLiteralExpression:
				ale := n.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						if isDirectThis(el) || holdsThis(el) {
							return true
						}
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := n.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							val := pr.AsPropertyAssignment().Initializer
							if isDirectThis(val) || holdsThis(val) {
								return true
							}
						case ast.KindShorthandPropertyAssignment:
							if name := pr.AsShorthandPropertyAssignment().Name(); isDirectThis(name) || holdsThis(name) {
								return true
							}
						case ast.KindSpreadAssignment:
							val := pr.AsSpreadAssignment().Expression
							if isDirectThis(val) || holdsThis(val) {
								return true
							}
						}
					}
				}
			}
			return false
		}
		holdsThisField = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				return thisFieldContainers[n.Text()] || thisContainers[n.Text()]
			case ast.KindParenthesizedExpression:
				return holdsThisField(n.AsParenthesizedExpression().Expression)
			case ast.KindAsExpression:
				return holdsThisField(n.AsAsExpression().Expression)
			case ast.KindNonNullExpression:
				return holdsThisField(n.AsNonNullExpression().Expression)
			case ast.KindArrayLiteralExpression:
				ale := n.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						if isThisRooted(el) || holdsThis(el) || holdsThisField(el) {
							return true
						}
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := n.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							val := pr.AsPropertyAssignment().Initializer
							if isThisRooted(val) || holdsThis(val) || holdsThisField(val) {
								return true
							}
						case ast.KindShorthandPropertyAssignment:
							if name := pr.AsShorthandPropertyAssignment().Name(); isThisRooted(name) || holdsThis(name) || holdsThisField(name) {
								return true
							}
						case ast.KindSpreadAssignment:
							val := pr.AsSpreadAssignment().Expression
							if isThisRooted(val) || holdsThis(val) || holdsThisField(val) {
								return true
							}
						}
					}
				}
			}
			return false
		}
		var bindTarget func(pat *ast.Node, directThis, containerOfThis, fieldOfThis, fieldContainerOfThis bool)
		bindTarget = func(pat *ast.Node, directThis, containerOfThis, fieldOfThis, fieldContainerOfThis bool) {
			if pat == nil {
				return
			}
			for pat.Kind == ast.KindParenthesizedExpression {
				pat = pat.AsParenthesizedExpression().Expression
				if pat == nil {
					return
				}
			}
			switch pat.Kind {
			case ast.KindIdentifier:
				name := pat.Text()
				if directThis {
					thisAliases[name] = true
				}
				if containerOfThis {
					thisContainers[name] = true
				}
				if fieldOfThis {
					thisFieldAliases[name] = true
				}
				if fieldContainerOfThis {
					thisFieldContainers[name] = true
				}
			case ast.KindObjectBindingPattern:
				obp := pat.AsBindingPattern()
				if obp.Elements != nil {
					for _, el := range obp.Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							be := el.AsBindingElement()
							bindTarget(be.Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			case ast.KindArrayBindingPattern:
				abp := pat.AsBindingPattern()
				if abp.Elements != nil {
					for _, el := range abp.Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							be := el.AsBindingElement()
							bindTarget(be.Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			case ast.KindArrayLiteralExpression:
				ale := pat.AsArrayLiteralExpression()
				if ale.Elements != nil {
					for _, el := range ale.Elements.Nodes {
						if el.Kind == ast.KindSpreadElement {
							el = el.AsSpreadElement().Expression
						}
						bindTarget(el, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
					}
				}
			case ast.KindObjectLiteralExpression:
				ole := pat.AsObjectLiteralExpression()
				if ole.Properties != nil {
					for _, pr := range ole.Properties.Nodes {
						switch pr.Kind {
						case ast.KindPropertyAssignment:
							bindTarget(pr.AsPropertyAssignment().Initializer, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						case ast.KindShorthandPropertyAssignment:
							bindTarget(pr.AsShorthandPropertyAssignment().Name(), containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						case ast.KindSpreadAssignment:
							bindTarget(pr.AsSpreadAssignment().Expression, containerOfThis, containerOfThis, directThis || fieldOfThis || containerOfThis || fieldContainerOfThis, containerOfThis || fieldContainerOfThis)
						}
					}
				}
			}
		}
		mutates := false
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil || mutates {
				return true
			}
			switch n.Kind {
			case ast.KindVariableDeclaration:
				vd := n.AsVariableDeclaration()
				if vd.Name() != nil && vd.Initializer != nil {
					bindTarget(vd.Name(), isDirectThis(vd.Initializer), holdsThis(vd.Initializer), isThisRooted(vd.Initializer), holdsThisField(vd.Initializer))
				}
			case ast.KindForOfStatement:
				fos := n.AsForInOrOfStatement()
				if fos.Initializer != nil && fos.Expression != nil {
					ht := holdsThis(fos.Expression)
					hf := holdsThisField(fos.Expression)
					rt := isThisRooted(fos.Expression)
					var target *ast.Node
					if fos.Initializer.Kind == ast.KindVariableDeclarationList {
						vdl := fos.Initializer.AsVariableDeclarationList()
						if vdl.Declarations != nil && len(vdl.Declarations.Nodes) > 0 {
							target = vdl.Declarations.Nodes[0].AsVariableDeclaration().Name()
						}
					} else {
						target = fos.Initializer
					}
					if target != nil {
						bindTarget(target, ht, ht, rt || ht || hf, ht || hf)
					}
				}
			case ast.KindBinaryExpression:
				be := n.AsBinaryExpression()
				if ast.IsAssignmentOperator(be.OperatorToken.Kind) {
					if isThisRooted(be.Left) {
						mutates = true
						return true
					}
					if be.Left != nil && be.Right != nil {
						bindTarget(be.Left, isDirectThis(be.Right), holdsThis(be.Right), isThisRooted(be.Right), holdsThisField(be.Right))
					}
				}
			case ast.KindPrefixUnaryExpression:
				pe := n.AsPrefixUnaryExpression()
				if (pe.Operator == ast.KindPlusPlusToken || pe.Operator == ast.KindMinusMinusToken) && isThisRooted(pe.Operand) {
					mutates = true
					return true
				}
			case ast.KindPostfixUnaryExpression:
				pe := n.AsPostfixUnaryExpression()
				if (pe.Operator == ast.KindPlusPlusToken || pe.Operator == ast.KindMinusMinusToken) && isThisRooted(pe.Operand) {
					mutates = true
					return true
				}
			case ast.KindPropertyAccessExpression:
				pa := n.AsPropertyAccessExpression()
				if isDirectThis(pa.Expression) && pa.Name() != nil {
					if gName := pa.Name().Text(); getterNames[gName] && memberMutates(gName, visited) {
						mutates = true
						return true
					}
				}
			case ast.KindCallExpression:
				ce := n.AsCallExpression()
				if ce.Expression != nil {
					if ce.Expression.Kind == ast.KindIdentifier && ce.Expression.Text() == "mutSpan" && ce.Arguments != nil && len(ce.Arguments.Nodes) > 0 {
						if isThisRooted(ce.Arguments.Nodes[0]) {
							mutates = true
							return true
						}
					}
					if ce.Expression.Kind == ast.KindPropertyAccessExpression {
						pa := ce.Expression.AsPropertyAccessExpression()
						if pa.Name() != nil {
							calleeName := pa.Name().Text()
							if isDirectThis(pa.Expression) && memberBodies[calleeName] != nil && memberMutates(calleeName, visited) {
								mutates = true
								return true
							}
							if isThisRooted(pa.Expression) && isMutatorMethodName(calleeName) {
								mutates = true
								return true
							}
							if ce.Arguments != nil && len(ce.Arguments.Nodes) >= 1 && (holdsThis(pa.Expression) || holdsThisField(pa.Expression) || isThisRooted(pa.Expression)) {
								switch calleeName {
								case "forEach", "map", "filter", "find", "findIndex", "some", "every", "flatMap", "reduce", "reduceRight", "sort":
									cb := ce.Arguments.Nodes[0]
									for cb != nil && cb.Kind == ast.KindParenthesizedExpression {
										cb = cb.AsParenthesizedExpression().Expression
									}
									var cbParams []*ast.Node
									if cb != nil && cb.Kind == ast.KindArrowFunction {
										cbParams = runtimeParamNodes(cb.AsArrowFunction().Parameters)
									} else if cb != nil && cb.Kind == ast.KindFunctionExpression {
										cbParams = runtimeParamNodes(cb.AsFunctionExpression().Parameters)
									}
									ht := holdsThis(pa.Expression)
									hf := holdsThisField(pa.Expression)
									rt := isThisRooted(pa.Expression)
									for pi, p := range cbParams {
										if (calleeName == "reduce" || calleeName == "reduceRight") && pi == 0 && len(ce.Arguments.Nodes) >= 2 {
											continue
										}
										if calleeName == "reduce" || calleeName == "reduceRight" {
											if pi <= 1 {
												bindTarget(p.AsParameterDeclaration().Name(), ht, ht, rt || ht || hf, ht || hf)
											} else if pi == 3 {
												// 4th arg to reduce/reduceRight is the container itself (`arr`).
												bindTarget(p.AsParameterDeclaration().Name(), false, ht, rt || ht || hf, ht || hf)
											}
										} else {
											if pi <= 1 {
												bindTarget(p.AsParameterDeclaration().Name(), ht, ht, rt || ht || hf, ht || hf)
											} else if pi == 2 {
												// 3rd arg to forEach/map/filter/find/some/every/flatMap is the container itself (`arr`/`map`/`set`).
												bindTarget(p.AsParameterDeclaration().Name(), false, ht, rt || ht || hf, ht || hf)
											}
										}
									}
								}
							}
						}
					}
					if ce.Arguments != nil && !(ce.Expression.Kind == ast.KindIdentifier && ce.Expression.Text() == "readSpan") {
						for _, a := range ce.Arguments.Nodes {
							if isDirectThis(a) || holdsThis(a) {
								mutates = true
								return true
							}
							if isThisRooted(a) || holdsThisField(a) {
								at := check.GetTypeAtLocation(a)
								_, isSc := check.TSFGScalarBrand(at)
								if at == nil || (!isSc && at.Flags()&(checker.TypeFlagsNumberLike|checker.TypeFlagsStringLike|checker.TypeFlagsBooleanLike|checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull) == 0) {
									mutates = true
									return true
								}
							}
						}
					}
				}
			case ast.KindReturnStatement:
				if rs := n.AsReturnStatement(); rs.Expression != nil {
					a := rs.Expression
					if isDirectThis(a) || holdsThis(a) {
						mutates = true
						return true
					}
					if isThisRooted(a) || holdsThisField(a) {
						at := check.GetTypeAtLocation(a)
						_, isSc := check.TSFGScalarBrand(at)
						if at == nil || (!isSc && at.Flags()&(checker.TypeFlagsNumberLike|checker.TypeFlagsStringLike|checker.TypeFlagsBooleanLike|checker.TypeFlagsVoid|checker.TypeFlagsUndefined|checker.TypeFlagsNull) == 0) {
							mutates = true
							return true
						}
					}
				}
			}
			n.ForEachChild(walk)
			return mutates
		}
		for pass := 0; pass < 64 && !mutates; pass++ {
			prevCount := len(thisAliases) + len(thisContainers) + len(thisFieldAliases) + len(thisFieldContainers)
			walk(body)
			curCount := len(thisAliases) + len(thisContainers) + len(thisFieldAliases) + len(thisFieldContainers)
			if curCount == prevCount {
				break
			}
		}
		return mutates
	}
	return memberMutates(propName, map[string]bool{})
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

func lspSignatureHelp(hir *hirCompiler, check *checker.Checker, sf *ast.SourceFile, line, character int) *tsfgLspSignatureHelp {
	pos := lspOffsetFromLineChar(sf, line, character)
	text := sf.Text()
	findOpenCallFrom := func(p int, requireOpenParen bool) (*ast.Node, int) {
		n := findNodeAtPosition(sf, p)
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

	calleeName := trimmedNodeText(sf, expr)
	var outSigs []tsfgLspSignatureInfo
	for _, s := range sigs {
		var pInfos []tsfgLspParamInfo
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
						subst[tpNames[i]] = trimmedNodeText(sf, ta)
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
							at := hir.lspInferExprType(sf, a)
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
								lspMatchTypePatternDepth(trimmedNodeText(declSF, pd.Type), at, tpSet, matched, isAuthoritativeUnknown, 0)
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
						subst[tpNames[i]] = lspSubstituteTypeText(trimmedNodeText(tpSF, def), subst)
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
					if dn := trimmedNodeText(declSF, pd.Name()); dn != "" {
						pName = dn
					}
				}
				if pd.Type != nil && declSF != nil {
					typeStr = trimmedNodeText(declSF, pd.Type)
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
			pInfos = append(pInfos, tsfgLspParamInfo{Label: pl})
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
						retStr = trimmedNodeText(declSF, decl.AsConstructSignatureDeclaration().Type)
					}
				case ast.KindConstructorType:
					if decl.AsConstructorTypeNode().Type != nil {
						retStr = trimmedNodeText(declSF, decl.AsConstructorTypeNode().Type)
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
					retStr = trimmedNodeText(declSF, decl.AsFunctionDeclaration().Type)
				}
			case ast.KindMethodDeclaration:
				if decl.AsMethodDeclaration().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsMethodDeclaration().Type)
				}
			case ast.KindMethodSignature:
				if decl.AsMethodSignatureDeclaration().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsMethodSignatureDeclaration().Type)
				}
			case ast.KindArrowFunction:
				if decl.AsArrowFunction().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsArrowFunction().Type)
				}
			case ast.KindFunctionExpression:
				if decl.AsFunctionExpression().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsFunctionExpression().Type)
				}
			case ast.KindCallSignature:
				if decl.AsCallSignatureDeclaration().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsCallSignatureDeclaration().Type)
				}
			case ast.KindFunctionType:
				if decl.AsFunctionTypeNode().Type != nil {
					retStr = trimmedNodeText(declSF, decl.AsFunctionTypeNode().Type)
				}
			}
		}
		if retStr != "" && len(subst) > 0 {
			retStr = lspSubstituteTypeText(retStr, subst)
		}
		inferredRaw := ""
		if retStr == "" && decl != nil && declSF != nil {
			inferredRaw = hir.lspInferBodyReturn(declSF, decl)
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
		outSigs = append(outSigs, tsfgLspSignatureInfo{
			Label:      label,
			Parameters: pInfos,
		})
	}
	return &tsfgLspSignatureHelp{
		Signatures:      outSigs,
		ActiveSignature: 0,
		ActiveParameter: activeParam,
	}
}

func lspReferences(prog *compiler.Program, check *checker.Checker, sf *ast.SourceFile, line, character int) []tsfgLspLocation {
	pos := lspOffsetFromLineChar(sf, line, character)
	node := findNodeAtPosition(sf, pos)
	if node == nil {
		return nil
	}
	targetSym := resolveCanonicalSymbol(check, node)
	if targetSym == nil {
		return nil
	}

	var refs []tsfgLspLocation
	for _, f := range prog.GetSourceFiles() {
		fn := f.FileName()
		if isTsfgPreludePath(fn) {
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
					refs = append(refs, tsfgLspLocation{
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
