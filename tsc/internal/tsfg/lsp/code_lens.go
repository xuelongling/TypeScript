// SPDX-License-Identifier: Apache-2.0
// Single-pass native LSP CodeLens provider emitting inferred function effects and hot-reload compatibility.
package lsp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
)

// CodeLensCommand describes the command attached to a CodeLens item.
type CodeLensCommand struct {
	Title     string `json:"title"`
	Command   string `json:"command"`
	Arguments []any  `json:"arguments,omitempty"`
}

// CodeLensData carries structured effect and hot-reload compatibility metadata.
type CodeLensData struct {
	Symbol              string `json:"symbol"`
	EffectsSummary      string `json:"effectsSummary"`
	HotReloadCompatible bool   `json:"hotReloadCompatible"`
	HotReloadStatus     string `json:"hotReloadStatus"`
}

// CodeLens represents a standard LSP CodeLens item for a callable declaration.
type CodeLens struct {
	Range   Range            `json:"range"`
	Command *CodeLensCommand `json:"command,omitempty"`
	Data    *CodeLensData    `json:"data,omitempty"`
}

func collectCallableDocumentSymbols(syms []DocumentSymbol, out *[]DocumentSymbol) {
	for _, sym := range syms {
		// LSP SymbolKind: 12 = Function, 6 = Method.
		if sym.Kind == 12 || sym.Kind == 6 {
			*out = append(*out, sym)
		}
		if len(sym.Children) > 0 {
			collectCallableDocumentSymbols(sym.Children, out)
		}
	}
}

func rangesOverlapLines(a, b Range) bool {
	if a.End.Line < b.Start.Line || b.End.Line < a.Start.Line {
		return false
	}
	return true
}

func extractEffectsFromHover(hoverText string) string {
	for _, line := range strings.Split(hoverText, "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 8 && strings.EqualFold(trimmed[:8], "Effects:") {
			eff := strings.TrimSpace(trimmed[8:])
			if eff != "" {
				return eff
			}
		}
	}
	return "pure"
}

// CollectCodeLenses computes effect & hot-reload CodeLenses for every function/method in uri
// using a single pass over the cached Program and TypeChecker.
func (w *Workspace) CollectCodeLenses(ctx context.Context, uri string) []CodeLens {
	prog, fileMap, hirFiles, _, sf, targetFile := w.AcquireProgram(uri, "")
	if prog == nil || sf == nil {
		return []CodeLens{}
	}
	check, release := prog.GetTypeCheckerForFileExclusive(ctx, sf)
	defer release()

	hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
	symbols := lspDocumentSymbols(hirRes, check, sf)
	var callables []DocumentSymbol
	collectCallableDocumentSymbols(symbols, &callables)
	if len(callables) == 0 {
		return []CodeLens{}
	}

	docDiags := w.DocDiagnostics(uri)
	lenses := make([]CodeLens, 0, len(callables))
	for _, sym := range callables {
		pos := sym.SelectionRange.Start
		if pos.Line == 0 && pos.Character == 0 && (sym.Range.Start.Line > 0 || sym.Range.Start.Character > 0) {
			pos = sym.Range.Start
		}
		hoverText := ""
		if hov := lspHover(hirRes, check, sf, pos.Line, pos.Character); hov != nil {
			hoverText = hov.Contents
		}
		effectsSummary := extractEffectsFromHover(hoverText)
		isGpuKernel := strings.Contains(hoverText, "@gpu_kernel")
		isEcsSystem := strings.Contains(hoverText, "@system")
		isInterpreted := strings.Contains(hoverText, "@interpreted")

		codeSet := map[string]bool{}
		var hrCodes []string
		for _, d := range docDiags {
			if !strings.HasPrefix(d.Code, "r09-hot-reload") {
				continue
			}
			if rangesOverlapLines(d.Range, sym.Range) || strings.Contains(d.Message, sym.Name) {
				if !codeSet[d.Code] {
					codeSet[d.Code] = true
					hrCodes = append(hrCodes, d.Code)
				}
			}
		}
		sort.Strings(hrCodes)

		hrCompat := len(hrCodes) == 0
		hrStatus := "hot-reload: compatible"
		if !hrCompat {
			hrStatus = fmt.Sprintf("hot-reload: incompatible (%s)", strings.Join(hrCodes, ", "))
		} else if isGpuKernel {
			hrStatus = "hot-reload: gpu-pipeline"
		} else if isInterpreted && isEcsSystem {
			hrStatus = "hot-reload: compatible (vm-interpreted, ecs-system)"
		} else if isInterpreted {
			hrStatus = "hot-reload: compatible (vm-interpreted)"
		} else if isEcsSystem {
			hrStatus = "hot-reload: compatible (ecs-system)"
		}

		lenses = append(lenses, CodeLens{
			Range: sym.Range,
			Command: &CodeLensCommand{
				Title:     fmt.Sprintf("tsfg effects: %s | %s", effectsSummary, hrStatus),
				Command:   "tsfg.inspectBytecode",
				Arguments: []any{uri, sym.Name},
			},
			Data: &CodeLensData{
				Symbol:              sym.Name,
				EffectsSummary:      effectsSummary,
				HotReloadCompatible: hrCompat,
				HotReloadStatus:     hrStatus,
			},
		})
	}
	return lenses
}
