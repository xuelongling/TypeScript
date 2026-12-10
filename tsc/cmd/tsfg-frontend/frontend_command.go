// Copyright xuelongling. Licensed under the Apache License, Version 2.0.
// SPDX-License-Identifier: Apache-2.0

// Command selection for tsfg-frontend unified CLI modes (--tsfg-hir-v1, --tsfg-hir-bin-v2, --tsfg-lsp-v1, --lsp, --tsfg-prelude-v1, --tsfg-module-graph-v1, --serve-native).
package main

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/daemon"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/lsp"
	"github.com/microsoft/typescript-go/internal/tsfg/modulegraph"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

func runFrontendCommand(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) == 1 && args[0] == "--tsfg-hir-v1" {
		return hir.RunV1(ctx, input, output)
	}
	if len(args) == 1 && args[0] == "--tsfg-hir-bin-v2" {
		return daemon.RunHirBinV2(ctx, input, output)
	}
	if len(args) == 1 && args[0] == "--tsfg-lsp-v1" {
		return lsp.RunV1(ctx, input, output, false)
	}
	if len(args) == 2 && args[0] == "--tsfg-lsp-v1" && args[1] == "--serve" {
		return lsp.RunV1(ctx, input, output, true)
	}
	if len(args) == 1 && args[0] == "--lsp" {
		return lsp.RunStdioLsp(ctx, input, output)
	}
	if len(args) == 1 && args[0] == "--tsfg-prelude-v1" {
		_, err := io.WriteString(output, prelude.Source())
		return err
	}
	if len(args) == 1 && args[0] == "--tsfg-module-graph-v1" {
		return modulegraph.RunV1(ctx, input, output)
	}
	if len(args) == 1 && args[0] == "--serve-native" {
		return daemon.RunServeNative(ctx, "", input, output)
	}
	if len(args) == 2 && args[0] == "--serve-native" && strings.HasPrefix(args[1], "--listen=") {
		addr := strings.TrimPrefix(args[1], "--listen=")
		if addr == "" {
			return errors.New("--listen requires a non-empty pipe or socket path")
		}
		return daemon.RunServeNative(ctx, addr, input, output)
	}
	return errors.New("tsfg-frontend requires --tsfg-hir-v1, --tsfg-hir-bin-v2, --tsfg-lsp-v1 [--serve], --lsp, --tsfg-prelude-v1, --tsfg-module-graph-v1, or --serve-native")
}
