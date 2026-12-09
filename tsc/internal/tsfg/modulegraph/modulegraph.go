// SPDX-License-Identifier: Apache-2.0
// Official Go TypeScript 7.0.2 AST-based relative `.ts` module graph collector (`--tsfg-module-graph-v1`).
// Replaces ad-hoc JS comment-stripping and regex scraping in tcfg/compiler/ts-driver.mjs.
package modulegraph

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/tspath"
)

const maxRequestBytes = 4 * 1024 * 1024

// Request is the JSON stdin payload accepted by `--tsfg-module-graph-v1`.
type Request struct {
	ProjectRoot string `json:"projectRoot"`
	RootFile    string `json:"rootFile"`
}

// FileEntry describes one discovered `.ts` module on disk.
type FileEntry struct {
	VirtualPath string `json:"virtualPath"`
	AbsPath     string `json:"absPath"`
	Content     string `json:"content"`
}

// Response is the JSON stdout payload emitted by `--tsfg-module-graph-v1`.
type Response struct {
	Status          string      `json:"status"` // "ok" | "error"
	RootVirtualPath string      `json:"rootVirtualPath,omitempty"`
	Files           []FileEntry `json:"files,omitempty"`
	ImportOrder     []string    `json:"importOrder,omitempty"`
	Code            string      `json:"code,omitempty"`
	Message         string      `json:"message,omitempty"`
}

type graphError struct {
	code    string
	message string
}

func (e *graphError) Error() string { return e.code + ": " + e.message }

// RunV1 decodes one Request from input, collects the AST module graph, and writes one JSON Response to output.
func RunV1(ctx context.Context, input io.Reader, output io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxRequestBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxRequestBytes {
		return writeResp(output, Response{
			Status:  "error",
			Code:    "r05-module-request-too-large",
			Message: fmt.Sprintf("module-graph request exceeds %d bytes", maxRequestBytes),
		})
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return writeResp(output, Response{
			Status:  "error",
			Code:    "r05-module-invalid-json",
			Message: fmt.Sprintf("invalid JSON request: %v", err),
		})
	}
	return writeResp(output, Collect(req))
}

func writeResp(output io.Writer, resp Response) error {
	encoded, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = output.Write(encoded)
	return err
}

func hasForbiddenJSExt(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".js", ".mjs", ".cjs", ".jsx":
		return true
	}
	return false
}

// Collect walks relative `.ts` imports transitively from req.RootFile using the official TypeScript AST parser.
func Collect(req Request) Response {
	if strings.TrimSpace(req.RootFile) == "" {
		return Response{
			Status:  "error",
			Code:    "r05-module-invalid-request",
			Message: "rootFile is required",
		}
	}
	rootAbs, err := filepath.Abs(req.RootFile)
	if err != nil {
		return Response{
			Status:  "error",
			Code:    "r05-module-invalid-request",
			Message: fmt.Sprintf("cannot resolve rootFile '%s': %v", req.RootFile, err),
		}
	}
	if hasForbiddenJSExt(rootAbs) {
		return Response{
			Status:  "error",
			Code:    "r01-forbid-js-file",
			Message: fmt.Sprintf("JS input file '%s' is forbidden in tsfg", req.RootFile),
		}
	}
	projRoot := req.ProjectRoot
	if strings.TrimSpace(projRoot) == "" {
		projRoot = filepath.Dir(rootAbs)
	}
	normRoot, err := filepath.Abs(projRoot)
	if err != nil {
		return Response{
			Status:  "error",
			Code:    "r05-module-invalid-request",
			Message: fmt.Sprintf("cannot resolve projectRoot '%s': %v", projRoot, err),
		}
	}

	toVirtual := func(absPath string) (string, *graphError) {
		rel, relErr := filepath.Rel(normRoot, absPath)
		if relErr != nil {
			return "", &graphError{
				code:    "r05-module-escape",
				message: fmt.Sprintf("imported module '%s' escapes project root '%s'", absPath, normRoot),
			}
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".." || strings.HasPrefix(slashRel, "../") || filepath.IsAbs(rel) {
			return "", &graphError{
				code:    "r05-module-escape",
				message: fmt.Sprintf("imported module '%s' escapes project root '%s'", absPath, normRoot),
			}
		}
		return "/src/" + slashRel, nil
	}

	resolveImport := func(fromAbs, spec string) (string, *graphError) {
		if hasForbiddenJSExt(spec) {
			return "", &graphError{
				code:    "r01-forbid-js-import",
				message: fmt.Sprintf("JS module import '%s' is forbidden in tsfg", spec),
			}
		}
		if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
			return "", nil
		}
		base := filepath.Clean(filepath.Join(filepath.Dir(fromAbs), filepath.FromSlash(spec)))
		var candidates []string
		if strings.HasSuffix(strings.ToLower(spec), ".ts") {
			candidates = []string{base}
		} else {
			candidates = []string{base + ".ts", filepath.Join(base, "index.ts")}
		}
		for _, cand := range candidates {
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				absCand, absErr := filepath.Abs(cand)
				if absErr == nil {
					return absCand, nil
				}
				return cand, nil
			}
		}
		return "", &graphError{
			code:    "r05-module-not-found",
			message: fmt.Sprintf("cannot resolve import '%s' from '%s'", spec, fromAbs),
		}
	}

	visited := map[string]bool{}
	var files []FileEntry
	var importOrder []string

	var visit func(absPath string) *graphError
	visit = func(absPath string) *graphError {
		resolved, absErr := filepath.Abs(absPath)
		if absErr != nil {
			return &graphError{
				code:    "r05-module-not-found",
				message: fmt.Sprintf("cannot resolve module path '%s': %v", absPath, absErr),
			}
		}
		vpath, vErr := toVirtual(resolved)
		if vErr != nil {
			return vErr
		}
		if visited[vpath] {
			return nil
		}
		rawBytes, readErr := os.ReadFile(resolved)
		if readErr != nil {
			return &graphError{
				code:    "r05-module-not-found",
				message: fmt.Sprintf("cannot read module '%s': %v", resolved, readErr),
			}
		}
		content := string(rawBytes)
		visited[vpath] = true
		files = append(files, FileEntry{
			VirtualPath: vpath,
			AbsPath:     resolved,
			Content:     content,
		})

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: vpath,
			Path:     tspath.Path(vpath),
		}, content, core.ScriptKindTS)

		if sf != nil && sf.Statements != nil {
			for _, stmt := range sf.Statements.Nodes {
				var modSpec *ast.Node
				switch stmt.Kind {
				case ast.KindImportDeclaration:
					modSpec = stmt.AsImportDeclaration().ModuleSpecifier
				case ast.KindExportDeclaration:
					modSpec = stmt.AsExportDeclaration().ModuleSpecifier
				}
				if modSpec == nil || modSpec.Kind != ast.KindStringLiteral {
					continue
				}
				targetAbs, rErr := resolveImport(resolved, modSpec.Text())
				if rErr != nil {
					return rErr
				}
				if targetAbs != "" {
					if err := visit(targetAbs); err != nil {
						return err
					}
				}
			}
		}
		importOrder = append(importOrder, vpath)
		return nil
	}

	if gErr := visit(rootAbs); gErr != nil {
		return Response{
			Status:  "error",
			Code:    gErr.code,
			Message: gErr.message,
		}
	}
	rootVPath, _ := toVirtual(rootAbs)
	return Response{
		Status:          "ok",
		RootVirtualPath: rootVPath,
		Files:           files,
		ImportOrder:     importOrder,
	}
}
