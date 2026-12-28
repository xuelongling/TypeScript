// SPDX-License-Identifier: Apache-2.0
// LSP JSON protocol DTOs, bounded stdio server loop (--serve), request dispatch, and span/offset helpers.
package lsp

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
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
)

type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

type Location struct {
	File  string       `json:"file"`
	Range Range `json:"range"`
}

type Diagnostic struct {
	Code     string       `json:"code"`
	RuleID   string       `json:"ruleId,omitempty"`
	Message  string       `json:"message"`
	Range    Range `json:"range"`
	Severity int          `json:"severity"` // 1=Error, 2=Warning, 3=Info
	Source   string       `json:"source"`
}

type Hover struct {
	Contents string        `json:"contents"`
	Range    *Range `json:"range,omitempty"`
}

type CompletionItem struct {
	Label  string `json:"label"`
	Kind   int    `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

type DocumentSymbol struct {
	Name           string                  `json:"name"`
	Detail         string                  `json:"detail,omitempty"`
	Kind           int                     `json:"kind"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

type ParamInfo struct {
	Label string `json:"label"`
}

type SignatureInfo struct {
	Label      string             `json:"label"`
	Parameters []ParamInfo `json:"parameters"`
}

type SignatureHelp struct {
	Signatures      []SignatureInfo `json:"signatures"`
	ActiveSignature int                    `json:"activeSignature"`
	ActiveParameter int                    `json:"activeParameter"`
}

type Request struct {
	Action         string            `json:"action"` // "diagnostics", "hover", "definition", "completion", "documentSymbol", "signatureHelp", "references"
	File           string            `json:"file"`
	Files          map[string]string `json:"files"`
	Line           int               `json:"line,omitempty"`
	Character      int               `json:"character,omitempty"`
	PrevSignatures map[string]string `json:"prevSignatures,omitempty"`
}

type Response struct {
	Status        string                  `json:"status"`
	Diagnostics   []Diagnostic     `json:"diagnostics,omitempty"`
	Hover         *Hover           `json:"hover,omitempty"`
	Definition    *Location        `json:"definition,omitempty"`
	Completions   []CompletionItem `json:"completions,omitempty"`
	Symbols       []DocumentSymbol `json:"symbols,omitempty"`
	SignatureHelp *SignatureHelp   `json:"signatureHelp,omitempty"`
	References    []Location       `json:"references,omitempty"`
	Signatures    map[string]string       `json:"signatures,omitempty"`
	Error         string                  `json:"error,omitempty"`
}

func lspWriteJSON(output io.Writer, resp Response) error {
	encoded, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = output.Write(encoded)
	return err
}

func lspHasDec(check *checker.Checker, node *ast.Node, names ...string) bool {
	decs, _ := tsfghir.ExtractOwnedDecorators(check, node)
	for _, n := range names {
		if tsfghir.HasDecorator(decs, n) {
			return true
		}
	}
	return false
}

func lspPropNameText(node *ast.Node) string {
	if node == nil {
		return ""
	}
	if s, ok := schema.SafePropNameText(node); ok {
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

func RunV1(ctx context.Context, input io.Reader, output io.Writer, serve bool) error {
	if !serve {
		raw, err := io.ReadAll(io.LimitReader(input, tsfghir.MaxHirRequestBytes+1))
		if err != nil {
			return lspWriteJSON(output, Response{Status: "error", Error: fmt.Sprintf("failed to read stdin: %v", err)})
		}
		if len(raw) > tsfghir.MaxHirRequestBytes {
			return lspWriteJSON(output, Response{Status: "error", Error: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfghir.MaxHirRequestBytes)})
		}
		var req Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return lspWriteJSON(output, Response{Status: "error", Error: err.Error()})
		}
		resp := handleTsfgLspRequest(ctx, &req)
		return lspWriteJSON(output, resp)
	}

	// Persistent line-delimited JSON server mode with strictly bounded per-line memory.
	reader := bufio.NewReaderSize(input, 64*1024)
	for {
		line, tooLong, err := readBoundedLine(reader, tsfghir.MaxHirRequestBytes)
		if tooLong {
			if werr := lspWriteJSON(output, Response{Status: "error", Error: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfghir.MaxHirRequestBytes)}); werr != nil {
				return werr
			}
		} else if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var req Request
				if jerr := json.Unmarshal([]byte(trimmed), &req); jerr != nil {
					if werr := lspWriteJSON(output, Response{Status: "error", Error: jerr.Error()}); werr != nil {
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

// HandleRequest executes a single LSP request against a fresh TypeScript 7.0.2 Program.
func HandleRequest(ctx context.Context, req *Request) Response {
	return handleTsfgLspRequest(ctx, req)
}

func handleTsfgLspRequest(ctx context.Context, req *Request) Response {
	if len(req.Files) == 0 {
		return Response{Status: "error", Error: "files map is empty"}
	}
	hirFiles := make([]schema.InputFile, 0, len(req.Files))
	var paths []string
	for k := range req.Files {
		paths = append(paths, k)
	}
	sort.Strings(paths)
	for _, k := range paths {
		hirFiles = append(hirFiles, schema.InputFile{Path: k, Content: req.Files[k]})
	}
	targetFile := req.File
	if req.File != "" {
		if !tsfghir.IsInvalidVirtualFilePath(req.File) {
			targetFile = tsfghir.NormalizeVirtualPath(req.File)
		}
	} else if len(paths) > 0 {
		if !tsfghir.IsInvalidVirtualFilePath(paths[0]) {
			targetFile = tsfghir.NormalizeVirtualPath(paths[0])
		} else {
			targetFile = paths[0]
		}
	}

	prog, fileMap, preDiags := tsfghir.BuildProgram(schema.Request{
		RootFile: targetFile,
		Files:    hirFiles,
	})
	sf := tsfghir.LookupFileMap(fileMap, targetFile)
	if sf == nil && req.File == "" && len(paths) > 0 && !tsfghir.IsInvalidVirtualFilePath(paths[0]) {
		sf = tsfghir.LookupFileMap(fileMap, tsfghir.NormalizeVirtualPath(paths[0]))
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
		if !tsfghir.IsInvalidVirtualFilePath(diagFile) && !tsfghir.IsInvalidVirtualFilePath(resolvedTarget) {
			np := tsfghir.NormalizeVirtualPath(diagFile)
			if tsfghir.SameVirtualPath(np, resolvedTarget) {
				return true
			}
			if prelude.IsWindowsDrivePath(resolvedTarget) && !prelude.IsWindowsDrivePath(np) {
				winNp := tsfghir.NormalizeVirtualPath(resolvedTarget[:2] + "/" + strings.TrimPrefix(np, "/"))
				if tsfghir.SameVirtualPath(winNp, resolvedTarget) {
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
				if k == req.File || (!tsfghir.IsInvalidVirtualFilePath(k) && !tsfghir.IsInvalidVirtualFilePath(req.File) && tsfghir.SameVirtualPath(tsfghir.NormalizeVirtualPath(k), targetFile)) {
					reqFilePresent = true
					break
				}
			}
		}
		if reqFilePresent && isDiagAction && len(preDiags) > 0 {
			var diags []Diagnostic
			for _, pd := range preDiags {
				if req.File != "" && !preDiagMatchesTarget(pd.Span.File, targetFile) {
					continue
				}
				diags = append(diags, Diagnostic{
					Code: pd.Code, RuleID: pd.RuleID, Message: pd.Message, Severity: 1, Source: "tsfg-lsp",
				})
			}
			if len(diags) > 0 {
				return Response{Status: "ok", Diagnostics: diags}
			}
		}
		return Response{Status: "error", Error: "failed to resolve target file in TypeScript program"}
	}
	switch req.Action {
	case "", "diagnostics":
		// Reuse the single already-built Program via tsfghir.CompileWithProgram so IDE diagnostics
		// are 100% identical to the real compiler without constructing a duplicate Program!
		hirResp := tsfghir.CompileWithProgram(ctx, prog, fileMap, schema.Request{
			RootFile: targetFile,
			Files:    hirFiles,
		}, true)
		var diags []Diagnostic
		seenDiag := map[string]bool{}
		addDiag := func(d Diagnostic) {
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
			addDiag(Diagnostic{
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
			addDiag(Diagnostic{
				Code: hd.Code, RuleID: hd.RuleID, Message: hd.Message, Range: lspRangeFromSpan(hd.Span), Severity: sev, Source: "tsfg-lsp",
			})
		}
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		anySyntaxBroken := false
		for _, pf := range prog.GetSourceFiles() {
			if pf != nil && !prelude.IsPath(pf.FileName()) && len(prog.GetSyntacticDiagnostics(ctx, pf)) > 0 {
				anySyntaxBroken = true
				break
			}
		}
		hir := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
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
		return Response{Status: "ok", Diagnostics: diags, Signatures: sigs}
	case "hover":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return Response{Status: "ok", Hover: lspHover(hir, check, sf, req.Line, req.Character)}
	case "definition":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		return Response{Status: "ok", Definition: lspDefinition(check, sf, req.Line, req.Character)}
	case "completion":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return Response{Status: "ok", Completions: lspCompletion(hir, prog, check, sf, req.Line, req.Character)}
	case "documentSymbol":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return Response{Status: "ok", Symbols: lspDocumentSymbols(hir, check, sf)}
	case "signatureHelp":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		hir := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
		return Response{Status: "ok", SignatureHelp: lspSignatureHelp(hir, check, sf, req.Line, req.Character)}
	case "references":
		check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer release()
		return Response{Status: "ok", References: lspReferencesWithOptions(prog, check, sf, req.Line, req.Character, true)}
	default:
		return Response{Status: "error", Error: "unknown LSP action: " + req.Action}
	}
}

func lspRangeFromSpan(sp schema.Span) Range {
	endCol := sp.EndCol
	if sp.EndLine == sp.StartLine && endCol <= sp.StartCol {
		endCol = sp.StartCol + 1
	}
	return Range{
		Start: Position{Line: sp.StartLine, Character: sp.StartCol},
		End:   Position{Line: sp.EndLine, Character: endCol},
	}
}

func lspRangeFromNode(sf *ast.SourceFile, node *ast.Node) Range {
	if sf == nil || node == nil {
		return Range{}
	}
	return lspRangeFromSpan(schema.NodeSpan(sf, node))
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
