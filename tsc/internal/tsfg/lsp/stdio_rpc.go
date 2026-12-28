// SPDX-License-Identifier: Apache-2.0
// Native Go `--lsp` standard JSON-RPC 2.0 `Content-Length` stdio server with zero 8 MiB IPC cap.
package lsp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

// MaxStdioRpcMessageBytes caps a single LSP JSON-RPC message payload at 128 MiB (eliminating the legacy 8 MiB SharedArrayBuffer cap).
const MaxStdioRpcMessageBytes = 128 * 1024 * 1024

type rpcRawMessage struct {
	JSONRPC string     `json:"jsonrpc"`
	ID      json.Value `json:"id,omitempty"`
	Method  string     `json:"method,omitempty"`
	Params  json.Value `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string     `json:"jsonrpc"`
	ID      json.Value `json:"id"`
	Result  any        `json:"result"`
}

type rpcErrorResponse struct {
	JSONRPC string     `json:"jsonrpc"`
	ID      json.Value `json:"id"`
	Error   *rpcError  `json:"error"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type lspLocation struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

type lspMarkupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type lspHoverResult struct {
	Contents lspMarkupContent `json:"contents"`
	Range    *Range           `json:"range,omitempty"`
}

type lspCompletionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []CompletionItem `json:"items"`
}

type initializeParams struct {
	RootURI          string `json:"rootUri"`
	RootPath         string `json:"rootPath"`
	WorkspaceFolders []struct {
		URI  string `json:"uri"`
		Name string `json:"name"`
	} `json:"workspaceFolders"`
}

type didOpenParams struct {
	TextDocument struct {
		URI        string `json:"uri"`
		LanguageID string `json:"languageId"`
		Version    int64  `json:"version"`
		Text       string `json:"text"`
	} `json:"textDocument"`
}

type didChangeParams struct {
	TextDocument struct {
		URI     string `json:"uri"`
		Version int64  `json:"version"`
	} `json:"textDocument"`
	ContentChanges []TextDocumentContentChangeEvent `json:"contentChanges"`
}

type didSaveParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Text *string `json:"text,omitempty"`
}

type didCloseParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

type didChangeWatchedFilesParams struct {
	Changes []struct {
		URI  string `json:"uri"`
		Type int    `json:"type"`
	} `json:"changes"`
}

type textDocPositionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position Position `json:"position"`
}

type textDocOnlyParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

type referenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

type referencesParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position Position          `json:"position"`
	Context  *referenceContext `json:"context,omitempty"`
}

type renameParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position Position `json:"position"`
	NewName  string   `json:"newName"`
}

type callHierarchyItemParams struct {
	Item CallHierarchyItem `json:"item"`
}

type inlayHintParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Range *Range `json:"range,omitempty"`
}

type codeActionContext struct {
	Only []string `json:"only,omitempty"`
}

type codeActionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Range   *Range             `json:"range,omitempty"`
	Context *codeActionContext `json:"context,omitempty"`
}

type registerPkgParams struct {
	Name string `json:"name"`
	Dts  string `json:"dts"`
}

// StdioServer implements the native standard LSP JSON-RPC 2.0 `Content-Length` stdio server.
type StdioServer struct {
	Workspace         *Workspace
	shutdownRequested bool
	writeMu           sync.Mutex
}

// NewStdioServer creates a native LSP server backed by the given ParseCache (or process default if nil).
func NewStdioServer(parseCache *cache.ParseCache) *StdioServer {
	return &StdioServer{
		Workspace: NewWorkspace(parseCache),
	}
}

// RunStdioLsp runs `tsfg-frontend --lsp` over standard input and standard output.
func RunStdioLsp(ctx context.Context, input io.Reader, output io.Writer) error {
	srv := NewStdioServer(cache.DefaultParseCache())
	return srv.Serve(ctx, input, output)
}

// ReadContentLengthFrame reads a single LSP `Content-Length` framed JSON payload from br.
func ReadContentLengthFrame(br *bufio.Reader) ([]byte, error) {
	contentLen := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) == 0 && contentLen < 0 {
				return nil, io.EOF
			}
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if contentLen >= 0 {
				break
			}
			continue
		}
		if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
			name := strings.TrimSpace(trimmed[:colon])
			val := strings.TrimSpace(trimmed[colon+1:])
			if strings.EqualFold(name, "Content-Length") {
				n, pErr := strconv.Atoi(val)
				if pErr != nil || n < 0 {
					return nil, fmt.Errorf("invalid Content-Length header %q", val)
				}
				contentLen = n
			}
		}
	}
	if contentLen > MaxStdioRpcMessageBytes {
		_, _ = io.CopyN(io.Discard, br, int64(contentLen))
		return nil, fmt.Errorf("LSP message exceeds %d bytes (%d)", MaxStdioRpcMessageBytes, contentLen)
	}
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(br, body); err != nil {
		return nil, err
	}
	return body, nil
}

// WriteContentLengthFrame writes one LSP `Content-Length` framed JSON payload to w.
func WriteContentLengthFrame(w io.Writer, msg any) error {
	body, err := json.Marshal(msg, json.Deterministic(true))
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	if bw, ok := w.(*bufio.Writer); ok {
		return bw.Flush()
	}
	return nil
}

func (s *StdioServer) emit(bw *bufio.Writer, msg any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteContentLengthFrame(bw, msg)
}

// Serve runs the native Content-Length JSON-RPC 2.0 loop until `exit`, EOF, or context cancellation.
func (s *StdioServer) Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	if s.Workspace == nil {
		s.Workspace = NewWorkspace(cache.DefaultParseCache())
	}
	br := bufio.NewReaderSize(input, 64*1024)
	bw := bufio.NewWriterSize(output, 64*1024)

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		raw, err := ReadContentLengthFrame(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var msg rpcRawMessage
		if jErr := json.Unmarshal(raw, &msg); jErr != nil {
			_ = s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      json.Value("null"),
				Error:   &rpcError{Code: -32700, Message: fmt.Sprintf("parse error: %v", jErr)},
			})
			continue
		}
		shouldExit, hErr := s.handleMessage(ctx, bw, &msg)
		if hErr != nil {
			return hErr
		}
		if shouldExit {
			return nil
		}
	}
}

func (s *StdioServer) withTypedFile(
	ctx context.Context,
	uri, identName string,
	fn func(prog *compiler.Program, fileMap map[string]*ast.SourceFile, hirFiles []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, targetFile string),
) bool {
	prog, fileMap, hirFiles, _, sf, targetFile := s.Workspace.AcquireProgram(uri, identName)
	if prog == nil || sf == nil {
		return false
	}
	check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
	defer release()
	fn(prog, fileMap, hirFiles, check, sf, targetFile)
	return true
}

func (s *StdioServer) handleMessage(ctx context.Context, bw *bufio.Writer, msg *rpcRawMessage) (bool, error) {
	hasID := len(msg.ID) > 0 && string(msg.ID) != "null"

	switch msg.Method {
	case "initialize":
		var params initializeParams
		_ = json.Unmarshal(msg.Params, &params)
		rootURI := params.RootURI
		if rootURI == "" && len(params.WorkspaceFolders) > 0 {
			rootURI = params.WorkspaceFolders[0].URI
		}
		s.Workspace.SetRoot(rootURI, params.RootPath)
		result := map[string]any{
			"capabilities": map[string]any{
				"callHierarchyProvider":  true,
				"codeActionProvider":     map[string]any{"codeActionKinds": []string{"quickfix"}},
				"codeLensProvider":       map[string]any{"resolveProvider": false},
				"completionProvider":     map[string]any{"triggerCharacters": []string{"@", ".", "<"}},
				"definitionProvider":     true,
				"documentSymbolProvider": true,
				"hoverProvider":          true,
				"inlayHintProvider":      true,
				"referencesProvider":     true,
				"renameProvider":         map[string]any{"prepareProvider": true},
				"semanticTokensProvider": map[string]any{
					"legend": SemanticTokensLegend(),
					"full":   true,
				},
				"signatureHelpProvider": map[string]any{"triggerCharacters": []string{"(", ","}},
				"textDocumentSync":      2,
			},
			"serverInfo": map[string]any{
				"name":    "tsfg-lsp",
				"version": "2.1.0",
			},
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: result})

	case "initialized", "$/cancelRequest", "$/setTrace":
		return false, nil

	case "shutdown":
		s.shutdownRequested = true
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})

	case "exit":
		return true, nil

	case "tsfg/registerPackageDeclarations":
		var params registerPkgParams
		if err := json.Unmarshal(msg.Params, &params); err == nil {
			s.Workspace.RegisterPackageDeclarations(params.Name, params.Dts)
		}
		if hasID {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: map[string]any{"status": "ok"}})
		}
		return false, nil

	case "workspace/didChangeWatchedFiles":
		var params didChangeWatchedFilesParams
		if err := json.Unmarshal(msg.Params, &params); err == nil {
			uris := make([]string, 0, len(params.Changes))
			for _, ch := range params.Changes {
				uris = append(uris, ch.URI)
			}
			s.Workspace.DidChangeWatchedFiles(uris)
		}
		return false, nil

	case "textDocument/didOpen":
		var params didOpenParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, nil
		}
		s.Workspace.DidOpen(params.TextDocument.URI, params.TextDocument.Text, params.TextDocument.Version)
		diags, _, _ := s.Workspace.AnalyzeDocument(ctx, params.TextDocument.URI, nil)
		if diags == nil {
			diags = []Diagnostic{}
		}
		return false, s.emit(bw, rpcNotification{
			JSONRPC: "2.0",
			Method:  "textDocument/publishDiagnostics",
			Params: map[string]any{
				"uri":         params.TextDocument.URI,
				"diagnostics": diags,
			},
		})

	case "textDocument/didChange":
		var params didChangeParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, nil
		}
		_, prevSigs := s.Workspace.DidChange(params.TextDocument.URI, params.TextDocument.Version, params.ContentChanges)
		diags, _, _ := s.Workspace.AnalyzeDocument(ctx, params.TextDocument.URI, prevSigs)
		if diags == nil {
			diags = []Diagnostic{}
		}
		return false, s.emit(bw, rpcNotification{
			JSONRPC: "2.0",
			Method:  "textDocument/publishDiagnostics",
			Params: map[string]any{
				"uri":         params.TextDocument.URI,
				"diagnostics": diags,
			},
		})

	case "textDocument/didSave":
		var params didSaveParams
		if err := json.Unmarshal(msg.Params, &params); err == nil {
			s.Workspace.DidSave(params.TextDocument.URI, params.Text)
		}
		return false, nil

	case "textDocument/didClose":
		var params didCloseParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, nil
		}
		s.Workspace.DidClose(params.TextDocument.URI)
		return false, s.emit(bw, rpcNotification{
			JSONRPC: "2.0",
			Method:  "textDocument/publishDiagnostics",
			Params: map[string]any{
				"uri":         params.TextDocument.URI,
				"diagnostics": []Diagnostic{},
			},
		})

	case "textDocument/hover":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		var hov *Hover
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, fileMap map[string]*ast.SourceFile, hirFiles []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, targetFile string) {
			hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
			hov = lspHover(hirRes, check, sf, params.Position.Line, params.Position.Character)
		}) || hov == nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		return false, s.emit(bw, rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result: lspHoverResult{
				Contents: lspMarkupContent{Kind: "markdown", Value: hov.Contents},
				Range:    hov.Range,
			},
		})

	case "textDocument/definition":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		var def *Location
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(_ *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			def = lspDefinition(check, sf, params.Position.Line, params.Position.Character)
		}) || def == nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		return false, s.emit(bw, rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result: lspLocation{
				URI:   s.Workspace.VpathToURI(def.File, params.TextDocument.URI),
				Range: def.Range,
			},
		})

	case "textDocument/completion":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: lspCompletionList{Items: []CompletionItem{}}})
		}
		var items []CompletionItem
		s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, fileMap map[string]*ast.SourceFile, hirFiles []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, targetFile string) {
			hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
			items = lspCompletion(hirRes, prog, check, sf, params.Position.Line, params.Position.Character)
		})
		if items == nil {
			items = []CompletionItem{}
		}
		return false, s.emit(bw, rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result:  lspCompletionList{IsIncomplete: false, Items: items},
		})

	case "textDocument/documentSymbol":
		var params textDocOnlyParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []DocumentSymbol{}})
		}
		var syms []DocumentSymbol
		s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, fileMap map[string]*ast.SourceFile, hirFiles []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, targetFile string) {
			hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
			syms = lspDocumentSymbols(hirRes, check, sf)
		})
		if syms == nil {
			syms = []DocumentSymbol{}
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: syms})

	case "textDocument/signatureHelp":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		var sh *SignatureHelp
		s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, fileMap map[string]*ast.SourceFile, hirFiles []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, targetFile string) {
			hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
			sh = lspSignatureHelp(hirRes, check, sf, params.Position.Line, params.Position.Character)
		})
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: sh})

	case "textDocument/references":
		var params referencesParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []lspLocation{}})
		}
		includeDecl := true
		if params.Context != nil {
			includeDecl = params.Context.IncludeDeclaration
		}
		identName := s.cursorIdentName(params.TextDocument.URI, params.Position)
		var rawRefs []Location
		if !s.withTypedFile(ctx, params.TextDocument.URI, identName, func(prog *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			rawRefs = lspReferencesWithOptions(prog, check, sf, params.Position.Line, params.Position.Character, includeDecl)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []lspLocation{}})
		}
		locs := make([]lspLocation, 0, len(rawRefs))
		for _, r := range rawRefs {
			locs = append(locs, lspLocation{
				URI:   s.Workspace.VpathToURI(r.File, params.TextDocument.URI),
				Range: r.Range,
			})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: locs})

	case "textDocument/prepareRename":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32602, Message: fmt.Sprintf("invalid prepareRename params: %v", err)},
			})
		}
		var prep *PrepareRenameResult
		var pErr error
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(_ *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			prep, pErr = lspPrepareRename(check, sf, params.Position.Line, params.Position.Character)
		}) {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32000, Message: "document not loaded"},
			})
		}
		if pErr != nil {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32000, Message: pErr.Error()},
			})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: prep})

	case "textDocument/rename":
		var params renameParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32602, Message: fmt.Sprintf("invalid rename params: %v", err)},
			})
		}
		identName := s.cursorIdentName(params.TextDocument.URI, params.Position)
		var edit *WorkspaceEdit
		var rErr error
		if !s.withTypedFile(ctx, params.TextDocument.URI, identName, func(prog *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			edit, rErr = lspRename(s.Workspace, prog, check, sf, params.Position.Line, params.Position.Character, params.NewName, params.TextDocument.URI)
		}) {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32000, Message: "document not loaded"},
			})
		}
		if rErr != nil {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32000, Message: rErr.Error()},
			})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: edit})

	case "textDocument/prepareCallHierarchy":
		var params textDocPositionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		var items []CallHierarchyItem
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(_ *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			items = lspPrepareCallHierarchy(s.Workspace, check, sf, params.Position.Line, params.Position.Character, params.TextDocument.URI)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: nil})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: items})

	case "callHierarchy/incomingCalls":
		var params callHierarchyItemParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.Item.URI == "" {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CallHierarchyIncomingCall{}})
		}
		identName := params.Item.Name
		if params.Item.Data != nil && params.Item.Data.Name != "" {
			identName = params.Item.Data.Name
		}
		var calls []CallHierarchyIncomingCall
		if !s.withTypedFile(ctx, params.Item.URI, identName, func(prog *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			calls = lspCallHierarchyIncomingCalls(s.Workspace, prog, check, sf, &params.Item)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CallHierarchyIncomingCall{}})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: calls})

	case "callHierarchy/outgoingCalls":
		var params callHierarchyItemParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.Item.URI == "" {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CallHierarchyOutgoingCall{}})
		}
		var calls []CallHierarchyOutgoingCall
		if !s.withTypedFile(ctx, params.Item.URI, "", func(_ *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			calls = lspCallHierarchyOutgoingCalls(s.Workspace, check, sf, &params.Item)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CallHierarchyOutgoingCall{}})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: calls})

	case "textDocument/semanticTokens/full":
		var params textDocOnlyParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: &SemanticTokens{Data: []int{}}})
		}
		var tokens *SemanticTokens
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(_ *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			tokens = lspSemanticTokensFull(check, sf)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: &SemanticTokens{Data: []int{}}})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: tokens})

	case "textDocument/inlayHint":
		var params inlayHintParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []InlayHint{}})
		}
		var hints []InlayHint
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			hints = lspInlayHints(prog.GetSourceFiles(), check, sf, params.Range)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []InlayHint{}})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: hints})

	case "textDocument/codeAction":
		var params codeActionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CodeAction{}})
		}
		var onlyKinds []string
		if params.Context != nil {
			onlyKinds = params.Context.Only
		}
		var actions []CodeAction
		if !s.withTypedFile(ctx, params.TextDocument.URI, "", func(prog *compiler.Program, _ map[string]*ast.SourceFile, _ []schema.InputFile, check *checker.Checker, sf *ast.SourceFile, _ string) {
			actions = lspCodeActions(prog.GetSourceFiles(), check, sf, params.TextDocument.URI, params.Range, onlyKinds)
		}) {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CodeAction{}})
		}
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: actions})

	case "textDocument/codeLens":
		var params textDocOnlyParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: []CodeLens{}})
		}
		lenses := s.Workspace.CollectCodeLenses(ctx, params.TextDocument.URI)
		return false, s.emit(bw, rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: lenses})

	default:
		if hasID {
			return false, s.emit(bw, rpcErrorResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", msg.Method)},
			})
		}
		return false, nil
	}
}

func (s *StdioServer) cursorIdentName(uri string, pos Position) string {
	vpath := URIToVirtualPath(uri)
	s.Workspace.mu.RLock()
	content, hash, ok := s.Workspace.overlayFS.ReadFileWithHash(vpath)
	s.Workspace.mu.RUnlock()
	if !ok {
		return ""
	}
	sf := s.Workspace.parseCachedSourceFile(vpath, content, hash)
	if sf == nil {
		return ""
	}
	off := lspOffsetFromLineChar(sf, pos.Line, pos.Character)
	node := findNodeStrictlyAtPosition(sf, off)
	if node == nil {
		node = tsfghir.FindNodeAtPosition(sf, off)
	}
	if node != nil && (node.Kind == ast.KindIdentifier || node.Kind == ast.KindPrivateIdentifier) {
		return node.Text()
	}
	return ""
}
