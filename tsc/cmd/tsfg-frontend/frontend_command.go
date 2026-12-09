// Copyright xuelongling. Licensed under the Apache License, Version 2.0.
// SPDX-License-Identifier: Apache-2.0

// Command selection for tsfg-frontend unified CLI modes (--tsfg-hir-v1 and --tsfg-lsp-v1).
package main

import (
	"context"
	"errors"
	"io"
)

func runFrontendCommand(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	if len(args) == 1 && args[0] == "--tsfg-hir-v1" {
		return runTsfgHirV1(ctx, input, output)
	}
	if len(args) == 1 && args[0] == "--tsfg-lsp-v1" {
		return runTsfgLspV1(ctx, input, output, false)
	}
	if len(args) == 2 && args[0] == "--tsfg-lsp-v1" && args[1] == "--serve" {
		return runTsfgLspV1(ctx, input, output, true)
	}
	return errors.New("tsfg-frontend requires --tsfg-hir-v1 or --tsfg-lsp-v1 [--serve]")
}
