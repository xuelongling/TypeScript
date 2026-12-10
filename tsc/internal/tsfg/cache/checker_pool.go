// SPDX-License-Identifier: Apache-2.0
// Bounded multi-core checker pool configuration and deterministic per-file parallel fan-out helpers.
package cache

import (
	"context"
	"runtime"
	"sync"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
)

// MaxDefaultCheckers caps the default concurrent TypeScript checker count (`min(GOMAXPROCS, 4)`).
const MaxDefaultCheckers = 4

// ProgramBuildConfig selects between warm cached multi-core compilation and cold single-threaded compilation.
type ProgramBuildConfig struct {
	ParseCache       *ParseCache
	UsePreludeCache  bool
	SingleThreaded   bool
	MaxCheckers      int  // 0 = auto BoundedWorkerCount
	TrustInputSHA256 bool // true ONLY when InputFile.SHA256 was computed internally by OverlayFS/Workspace
}

// DefaultWarmConfig returns the production warm-cached, bounded multi-core build configuration.
func DefaultWarmConfig() ProgramBuildConfig {
	return ProgramBuildConfig{
		ParseCache:      DefaultParseCache(),
		UsePreludeCache: true,
		SingleThreaded:  false,
		MaxCheckers:     0,
	}
}

// ColdSingleThreadedConfig returns a completely uncached, single-threaded build configuration
// for differential determinism verification against warm multi-core runs.
func ColdSingleThreadedConfig() ProgramBuildConfig {
	return ProgramBuildConfig{
		ParseCache:      nil,
		UsePreludeCache: false,
		SingleThreaded:  true,
		MaxCheckers:     1,
	}
}

// BoundedWorkerCount returns the deterministic bounded worker count for fileCount work items,
// capped at `min(GOMAXPROCS, MaxDefaultCheckers)` (or 1 when singleThreaded or fileCount <= 1).
func BoundedWorkerCount(fileCount int, singleThreaded bool, maxOverride int) int {
	if singleThreaded || fileCount <= 1 {
		return 1
	}
	limit := MaxDefaultCheckers
	if maxOverride > 0 && maxOverride < limit {
		limit = maxOverride
	}
	procs := runtime.GOMAXPROCS(0)
	if procs < limit {
		limit = procs
	}
	if fileCount < limit {
		limit = fileCount
	}
	if limit < 1 {
		return 1
	}
	return limit
}

// ConfigureProgramOptions applies SingleThreaded and bounded Checker count to compiler.ProgramOptions
// based on userFileCount (excluding the built-in prelude so single-file compiles avoid idle duplicate checkers).
func ConfigureProgramOptions(opts *compiler.ProgramOptions, cfg ProgramBuildConfig, userFileCount int) {
	workers := BoundedWorkerCount(userFileCount, cfg.SingleThreaded, cfg.MaxCheckers)
	if cfg.SingleThreaded || workers <= 1 {
		opts.SingleThreaded = core.TSTrue
		one := 1
		opts.Config.CompilerOptions().Checkers = &one
		return
	}
	opts.SingleThreaded = core.TSFalse
	opts.Config.CompilerOptions().Checkers = &workers
}

// CollectPerFileParallel runs fn over each file in files using at most BoundedWorkerCount goroutines,
// writing each file's result into its exact input index so downstream merging is 100% deterministic.
func CollectPerFileParallel[T any](
	files []*ast.SourceFile,
	singleThreaded bool,
	maxOverride int,
	fn func(sf *ast.SourceFile) T,
) []T {
	n := len(files)
	if n == 0 {
		return nil
	}
	results := make([]T, n)
	workers := BoundedWorkerCount(n, singleThreaded, maxOverride)
	if workers <= 1 {
		for i, sf := range files {
			results[i] = fn(sf)
		}
		return results
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, workers)
	for i, sf := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, file *ast.SourceFile) {
			defer func() {
				<-sem
				wg.Done()
			}()
			results[idx] = fn(file)
		}(i, sf)
	}
	wg.Wait()
	return results
}

// CollectSemanticDiagnosticsParallel collects official TypeScript semantic diagnostics across files
// concurrently using the program's bounded checkerPool while returning results strictly indexed by files order.
func CollectSemanticDiagnosticsParallel(
	ctx context.Context,
	prog *compiler.Program,
	files []*ast.SourceFile,
) [][]*ast.Diagnostic {
	if prog == nil || len(files) == 0 {
		return nil
	}
	return CollectPerFileParallel(files, prog.SingleThreaded(), 0, func(sf *ast.SourceFile) []*ast.Diagnostic {
		if sf == nil {
			return nil
		}
		return prog.GetSemanticDiagnostics(ctx, sf)
	})
}
