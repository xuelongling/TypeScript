// SPDX-License-Identifier: Apache-2.0
// Process-level immutable AST singleton cache for the built-in tsfg standard prelude (`/stdlib/tsfg.d.ts`).
package cache

import (
	"crypto/sha256"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/binder"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tspath"
)

type preludeCacheKey struct {
	versionHash [32]byte
	opts        ast.SourceFileParseOptions
}

type preludeSlot struct {
	once sync.Once
	sf   *ast.SourceFile
}

// PreludeCacheStats reports lifetime hits and misses against the process-level prelude singleton cache.
type PreludeCacheStats struct {
	Hits   int64
	Misses int64
}

var (
	preludeVersionOnce sync.Once
	preludeVersionHash [32]byte
	preludeSlots       sync.Map // preludeCacheKey -> *preludeSlot
	preludeHits        atomic.Int64
	preludeMisses      atomic.Int64
)

// PreludeVersionHash returns the SHA-256 digest of the built-in tsfg standard prelude text.
func PreludeVersionHash() [32]byte {
	preludeVersionOnce.Do(func() {
		preludeVersionHash = sha256.Sum256([]byte(prelude.Source()))
	})
	return preludeVersionHash
}

// GetPreludeSourceFile returns a frozen, already-bound *ast.SourceFile for the built-in
// tsfg standard prelude (`/stdlib/tsfg.d.ts` or Windows drive-prefixed root such as `E:/stdlib/tsfg.d.ts`).
// Concurrent callers share the exact same immutable *ast.SourceFile pointer zero-copy.
func GetPreludeSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	key := preludeCacheKey{
		versionHash: PreludeVersionHash(),
		opts:        opts,
	}
	if existing, ok := preludeSlots.Load(key); ok {
		slot := existing.(*preludeSlot)
		slot.once.Do(func() {
			slot.sf = parseAndFreezePrelude(opts)
		})
		preludeHits.Add(1)
		return slot.sf
	}
	fresh := &preludeSlot{}
	actual, loaded := preludeSlots.LoadOrStore(key, fresh)
	slot := actual.(*preludeSlot)
	created := false
	slot.once.Do(func() {
		slot.sf = parseAndFreezePrelude(opts)
		created = true
	})
	if loaded || !created {
		preludeHits.Add(1)
	} else {
		preludeMisses.Add(1)
	}
	return slot.sf
}

// GetPreludeForRoot returns the frozen prelude *ast.SourceFile for a POSIX root (`winDrive == ""`)
// or Windows drive root (e.g. `winDrive == "E:"`).
func GetPreludeForRoot(winDrive string) *ast.SourceFile {
	fileName := prelude.Path
	pathKey := tspath.Path(prelude.Path)
	if winDrive != "" {
		drive := strings.ToUpper(winDrive[:1]) + ":"
		fileName = drive + prelude.Path
		pathKey = tspath.Path(strings.ToLower(fileName))
	}
	return GetPreludeSourceFile(ast.SourceFileParseOptions{
		FileName: fileName,
		Path:     pathKey,
	})
}

func parseAndFreezePrelude(opts ast.SourceFileParseOptions) *ast.SourceFile {
	sf := parser.ParseSourceFile(opts, prelude.Source(), core.ScriptKindTS)
	binder.BindSourceFile(sf)
	// Warm thread-safe lazy maps once so subsequent concurrent readers hit fast paths without lock contention.
	sf.GetPositionMap()
	sf.ECMALineMap()
	return sf
}

// PreludeStats returns cumulative hit/miss counters for the built-in prelude singleton cache.
func PreludeStats() PreludeCacheStats {
	return PreludeCacheStats{
		Hits:   preludeHits.Load(),
		Misses: preludeMisses.Load(),
	}
}
