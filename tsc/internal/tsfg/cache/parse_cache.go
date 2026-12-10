// SPDX-License-Identifier: Apache-2.0
// Content-addressed bounded LRU *ast.SourceFile cache with eager binding and singleflight deduplication.
package cache

import (
	"container/list"
	"crypto/sha256"
	"strings"
	"sync"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/binder"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tspath"
)

const (
	// DefaultMaxParseFiles caps the number of cached SourceFiles in the default LRU cache.
	DefaultMaxParseFiles = 4096
	// DefaultMaxParseWeightBytes caps the estimated AST memory weight (256 MiB) in the default LRU cache.
	DefaultMaxParseWeightBytes int64 = 256 * 1024 * 1024
)

// ParseKey uniquely identifies an immutable parsed and bound *ast.SourceFile.
type ParseKey struct {
	NormalizedPath string
	Path           tspath.Path
	ContentSHA256  [32]byte
	ScriptTarget   core.ScriptTarget
	ScriptKind     core.ScriptKind
	ExternalMod    ast.ExternalModuleIndicatorOptions
}

// ParseCacheStats reports observability metrics for a ParseCache instance.
type ParseCacheStats struct {
	Hits           int64
	Misses         int64
	Evictions      int64
	Entries        int
	WeightBytes    int64
	MaxFiles       int
	MaxWeightBytes int64
}

type parseEntry struct {
	key    ParseKey
	sf     *ast.SourceFile
	weight int64
}

type parseFlight struct {
	done chan struct{}
	sf   *ast.SourceFile
}

// ParseCache is a concurrency-safe, content-addressed bounded LRU cache of immutable bound *ast.SourceFile values.
type ParseCache struct {
	mu          sync.Mutex
	maxFiles    int
	maxWeight   int64
	totalWeight int64
	entries     map[ParseKey]*list.Element
	lru         *list.List
	inflight    map[ParseKey]*parseFlight

	hits      int64
	misses    int64
	evictions int64
}

var (
	defaultParseCacheOnce sync.Once
	defaultParseCache     *ParseCache
)

// DefaultParseCache returns the process-wide bounded ParseCache singleton (4,096 files / 256 MiB).
func DefaultParseCache() *ParseCache {
	defaultParseCacheOnce.Do(func() {
		defaultParseCache = NewParseCache(DefaultMaxParseFiles, DefaultMaxParseWeightBytes)
	})
	return defaultParseCache
}

// NewParseCache constructs a bounded LRU ParseCache with the given file count and estimated weight limits.
func NewParseCache(maxFiles int, maxWeightBytes int64) *ParseCache {
	if maxFiles <= 0 {
		maxFiles = DefaultMaxParseFiles
	}
	if maxWeightBytes <= 0 {
		maxWeightBytes = DefaultMaxParseWeightBytes
	}
	return &ParseCache{
		maxFiles:  maxFiles,
		maxWeight: maxWeightBytes,
		entries:   make(map[ParseKey]*list.Element, min(maxFiles, 256)),
		lru:       list.New(),
		inflight:  make(map[ParseKey]*parseFlight),
	}
}

// EstimateSourceFileWeight returns a deterministic memory weight estimate (in bytes) for LRU accounting.
func EstimateSourceFileWeight(sf *ast.SourceFile, contentLen int) int64 {
	var nodes, syms int64
	if sf != nil {
		nodes = int64(sf.NodeCount)
		syms = int64(sf.SymbolCount)
	}
	w := int64(contentLen)*4 + nodes*192 + syms*128 + 4096
	if w < 4096 {
		return 4096
	}
	return w
}

// GetOrParse returns a cached, already-bound immutable *ast.SourceFile matching (opts, contentHash, target, kind),
// or parses and binds it once outside the cache lock with singleflight deduplication.
func (c *ParseCache) GetOrParse(
	opts ast.SourceFileParseOptions,
	content string,
	contentHash [32]byte,
	target core.ScriptTarget,
	kind core.ScriptKind,
) *ast.SourceFile {
	if prelude.IsPath(opts.FileName) {
		return GetPreludeSourceFile(opts)
	}
	if contentHash == ([32]byte{}) && len(content) > 0 {
		contentHash = sha256.Sum256([]byte(content))
	}
	key := ParseKey{
		NormalizedPath: opts.FileName,
		Path:           opts.Path,
		ContentSHA256:  contentHash,
		ScriptTarget:   target,
		ScriptKind:     kind,
		ExternalMod:    opts.ExternalModuleIndicatorOptions,
	}

	c.mu.Lock()
	if elem, ok := c.entries[key]; ok {
		c.lru.MoveToFront(elem)
		c.hits++
		sf := elem.Value.(*parseEntry).sf
		c.mu.Unlock()
		return sf
	}
	if flight, ok := c.inflight[key]; ok {
		c.hits++
		c.mu.Unlock()
		<-flight.done
		return flight.sf
	}
	flight := &parseFlight{done: make(chan struct{})}
	c.inflight[key] = flight
	c.misses++
	c.mu.Unlock()

	sf := parser.ParseSourceFile(opts, content, kind)
	if sf != nil {
		// Eagerly bind before publication so concurrent Programs sharing this *ast.SourceFile
		// never race on binder state and skip re-binding completely.
		binder.BindSourceFile(sf)
		sf.GetPositionMap()
	}
	weight := EstimateSourceFileWeight(sf, len(content))

	c.mu.Lock()
	flight.sf = sf
	delete(c.inflight, key)
	close(flight.done)

	if sf != nil && weight <= c.maxWeight {
		if existing, ok := c.entries[key]; ok {
			c.lru.MoveToFront(existing)
		} else {
			elem := c.lru.PushFront(&parseEntry{
				key:    key,
				sf:     sf,
				weight: weight,
			})
			c.entries[key] = elem
			c.totalWeight += weight
			c.evictLocked()
		}
	}
	c.mu.Unlock()
	return sf
}

// Lookup checks if a key is currently resident in the cache without parsing on miss.
func (c *ParseCache) Lookup(key ParseKey) (*ast.SourceFile, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.lru.MoveToFront(elem)
		return elem.Value.(*parseEntry).sf, true
	}
	return nil, false
}

// InvalidatePath evicts all cached entries matching normalizedPath (case-insensitive for Windows drive paths).
func (c *ParseCache) InvalidatePath(normalizedPath string) int {
	if normalizedPath == "" {
		return 0
	}
	target := strings.ReplaceAll(normalizedPath, "\\", "/")
	winPath := prelude.IsWindowsDrivePath(target)
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for key, elem := range c.entries {
		match := key.NormalizedPath == target || (winPath && strings.EqualFold(key.NormalizedPath, target))
		if match {
			ent := elem.Value.(*parseEntry)
			c.lru.Remove(elem)
			delete(c.entries, key)
			c.totalWeight -= ent.weight
			removed++
		}
	}
	if c.totalWeight < 0 {
		c.totalWeight = 0
	}
	return removed
}

// Clear drops all cached entries and resets resident byte accounting.
func (c *ParseCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.lru.Init()
	c.totalWeight = 0
}

// Stats returns a point-in-time snapshot of cache hit, miss, eviction, and occupancy metrics.
func (c *ParseCache) Stats() ParseCacheStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ParseCacheStats{
		Hits:           c.hits,
		Misses:         c.misses,
		Evictions:      c.evictions,
		Entries:        len(c.entries),
		WeightBytes:    c.totalWeight,
		MaxFiles:       c.maxFiles,
		MaxWeightBytes: c.maxWeight,
	}
}

func (c *ParseCache) evictLocked() {
	for c.lru.Len() > 1 && (c.lru.Len() > c.maxFiles || c.totalWeight > c.maxWeight) {
		tail := c.lru.Back()
		if tail == nil {
			break
		}
		ent := tail.Value.(*parseEntry)
		c.lru.Remove(tail)
		delete(c.entries, ent.key)
		c.totalWeight -= ent.weight
		c.evictions++
	}
	if c.totalWeight < 0 {
		c.totalWeight = 0
	}
}
