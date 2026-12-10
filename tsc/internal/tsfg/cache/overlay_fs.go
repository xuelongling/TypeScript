// SPDX-License-Identifier: Apache-2.0
// Two-layer OverlayFS (real disk stat cache + in-memory dirty overlays) and CachingCompilerHost.
package cache

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/binder"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/diagnostics"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsoptions"
	"github.com/microsoft/typescript-go/internal/tspath"
	"github.com/microsoft/typescript-go/internal/vfs"
)

// DiskStatStats reports fast-path `(mtimeNs, size)` stat cache hit/miss counts.
type DiskStatStats struct {
	Hits    int64
	Misses  int64
	Entries int
}

type diskCacheEntry struct {
	mtimeNs int64
	size    int64
	content string
	hash    [32]byte
}

// DiskStatCache caches file contents and SHA-256 hashes keyed by normalized OS path,
// validated on each access via `(mtimeNs, size)` so unchanged disk files avoid both disk reads and re-hashing.
type DiskStatCache struct {
	mu      sync.RWMutex
	entries map[string]diskCacheEntry
	hits    atomic.Int64
	misses  atomic.Int64
}

// NewDiskStatCache creates an empty DiskStatCache.
func NewDiskStatCache() *DiskStatCache {
	return &DiskStatCache{
		entries: make(map[string]diskCacheEntry, 128),
	}
}

func diskCacheKey(osPath string) string {
	norm := strings.ReplaceAll(filepath.Clean(osPath), "\\", "/")
	if prelude.IsWindowsDrivePath(norm) {
		return strings.ToLower(norm)
	}
	return norm
}

// ReadFileWithHash reads osPath using `(mtimeNs, size)` fast-path validation, stripping UTF-8 BOM if stripBOM is true.
func (d *DiskStatCache) ReadFileWithHash(osPath string, stripBOM bool) (string, [32]byte, bool) {
	info, err := os.Stat(osPath)
	if err != nil || info.IsDir() {
		return "", [32]byte{}, false
	}
	mtimeNs := info.ModTime().UnixNano()
	size := info.Size()
	key := diskCacheKey(osPath)

	d.mu.RLock()
	if ent, ok := d.entries[key]; ok && ent.mtimeNs == mtimeNs && ent.size == size {
		d.mu.RUnlock()
		d.hits.Add(1)
		return ent.content, ent.hash, true
	}
	d.mu.RUnlock()

	raw, err := os.ReadFile(osPath)
	if err != nil {
		return "", [32]byte{}, false
	}
	content := string(raw)
	if stripBOM {
		content = strings.TrimPrefix(content, "\uFEFF")
	}
	hash := sha256.Sum256([]byte(content))

	d.mu.Lock()
	d.entries[key] = diskCacheEntry{
		mtimeNs: mtimeNs,
		size:    size,
		content: content,
		hash:    hash,
	}
	d.mu.Unlock()
	d.misses.Add(1)
	return content, hash, true
}

// Invalidate removes specific OS paths from the disk stat cache.
func (d *DiskStatCache) Invalidate(osPaths ...string) int {
	if len(osPaths) == 0 {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	removed := 0
	for _, p := range osPaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		key := diskCacheKey(p)
		if _, ok := d.entries[key]; ok {
			delete(d.entries, key)
			removed++
		}
	}
	return removed
}

// Clear drops all cached disk file entries.
func (d *DiskStatCache) Clear() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.entries)
}

// Stats returns hit/miss/entry counts for this DiskStatCache.
func (d *DiskStatCache) Stats() DiskStatStats {
	d.mu.RLock()
	n := len(d.entries)
	d.mu.RUnlock()
	return DiskStatStats{
		Hits:    d.hits.Load(),
		Misses:  d.misses.Load(),
		Entries: n,
	}
}

type overlayEntry struct {
	canonicalPath string
	content       string
	hash          [32]byte
	version       int64
	deleted       bool
	modTime       time.Time
}

// OverlayPatch describes a single in-memory file overlay or deletion applied onto an OverlayFS.
type OverlayPatch struct {
	Path    string
	Content string
	Version int64
	Deleted bool
}

// OverlayFSOptions configures an OverlayFS instance.
type OverlayFSOptions struct {
	// DiskRoot is an optional real OS directory backing the lower layer (empty = pure virtual FS).
	DiskRoot string
	// VirtualMount maps virtual paths under VirtualMount (e.g. "/src") to DiskRoot.
	// If empty and DiskRoot is set, normalized disk paths under DiskRoot are served directly.
	VirtualMount string
	// UseCaseSensitiveFileNames controls VFS path matching sensitivity.
	UseCaseSensitiveFileNames bool
	// StripBOM strips leading UTF-8 BOM from loaded contents (default true when unset via helper).
	StripBOM bool
	// DiskCache allows multiple OverlayFS views to share a single `(mtimeNs, size)` stat cache.
	DiskCache *DiskStatCache
}

// OverlayFS implements vfs.FS with an in-memory dirty overlay layer over an optional cached disk root.
type OverlayFS struct {
	mu            sync.RWMutex
	caseSensitive bool
	stripBOM      bool
	diskRoot      string // normalized slash OS path, no trailing slash (except root)
	virtualMount  string // e.g. "/src" or ""
	diskCache     *DiskStatCache
	overlays      map[string]overlayEntry // key -> entry
	overlayDirs   map[string]int          // dir key -> active overlay file refcount
}

var _ vfs.FS = (*OverlayFS)(nil)

// NewOverlayFS constructs a two-layer OverlayFS.
func NewOverlayFS(opts OverlayFSOptions) *OverlayFS {
	diskRoot := ""
	if strings.TrimSpace(opts.DiskRoot) != "" {
		if abs, err := filepath.Abs(opts.DiskRoot); err == nil {
			diskRoot = strings.TrimRight(filepath.ToSlash(abs), "/")
		} else {
			diskRoot = strings.TrimRight(strings.ReplaceAll(opts.DiskRoot, "\\", "/"), "/")
		}
		if prelude.IsWindowsDrivePath(diskRoot + "/") {
			diskRoot = strings.ToUpper(diskRoot[:1]) + diskRoot[1:]
		}
	}
	vmount := strings.TrimRight(strings.ReplaceAll(opts.VirtualMount, "\\", "/"), "/")
	dc := opts.DiskCache
	if dc == nil {
		dc = NewDiskStatCache()
	}
	return &OverlayFS{
		caseSensitive: opts.UseCaseSensitiveFileNames,
		stripBOM:      opts.StripBOM,
		diskRoot:      diskRoot,
		virtualMount:  vmount,
		diskCache:     dc,
		overlays:      make(map[string]overlayEntry, 32),
		overlayDirs:   make(map[string]int, 32),
	}
}

// NewMemoryOverlayFS creates a pure in-memory OverlayFS pre-populated with normalized virtual files.
func NewMemoryOverlayFS(files map[string]string, useCaseSensitive bool) *OverlayFS {
	ofs := NewOverlayFS(OverlayFSOptions{
		UseCaseSensitiveFileNames: useCaseSensitive,
		StripBOM:                  false, // callers already stripped BOM or control exact text
	})
	for p, content := range files {
		ofs.SetOverlay(p, content, 0)
	}
	return ofs
}

// Snapshot returns a read-isolated OverlayFS clone sharing the same DiskStatCache
// so concurrent overlay edits never race with an in-flight compilation.
func (o *OverlayFS) Snapshot(extra ...OverlayPatch) *OverlayFS {
	o.mu.RLock()
	clone := &OverlayFS{
		caseSensitive: o.caseSensitive,
		stripBOM:      o.stripBOM,
		diskRoot:      o.diskRoot,
		virtualMount:  o.virtualMount,
		diskCache:     o.diskCache,
		overlays:      make(map[string]overlayEntry, len(o.overlays)+len(extra)),
		overlayDirs:   make(map[string]int, len(o.overlayDirs)+len(extra)*2),
	}
	for k, v := range o.overlays {
		clone.overlays[k] = v
	}
	for k, v := range o.overlayDirs {
		clone.overlayDirs[k] = v
	}
	o.mu.RUnlock()
	for _, patch := range extra {
		if patch.Deleted {
			clone.MarkDeleted(patch.Path)
		} else {
			clone.SetOverlay(patch.Path, patch.Content, patch.Version)
		}
	}
	return clone
}

// DiskCache returns the underlying DiskStatCache.
func (o *OverlayFS) DiskCache() *DiskStatCache {
	return o.diskCache
}

// DiskRoot returns the normalized disk root directory (empty for pure virtual FS).
func (o *OverlayFS) DiskRoot() string {
	return o.diskRoot
}

func (o *OverlayFS) normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" {
		return ""
	}
	n := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(p))
	if prelude.IsWindowsDrivePath(n) {
		n = strings.ToUpper(n[:1]) + n[1:]
	}
	return n
}

func (o *OverlayFS) keyFor(normPath string) string {
	if !o.caseSensitive {
		return strings.ToLower(normPath)
	}
	return normPath
}

func (o *OverlayFS) adjustDirCountsLocked(normPath string, delta int) {
	cur := normPath
	for {
		dir := path.Dir(cur)
		if dir == "" || dir == cur || dir == "." {
			break
		}
		if prelude.IsWindowsDrivePath(cur) && len(cur) <= 3 {
			break
		}
		k := o.keyFor(dir)
		o.overlayDirs[k] += delta
		if o.overlayDirs[k] <= 0 {
			delete(o.overlayDirs, k)
		}
		if dir == "/" || (prelude.IsWindowsDrivePath(dir+"/") && len(dir) <= 2) {
			break
		}
		cur = dir
	}
}

// SetOverlay sets or replaces an in-memory dirty file overlay.
func (o *OverlayFS) SetOverlay(rawPath, content string, version int64) {
	if o.stripBOM {
		content = strings.TrimPrefix(content, "\uFEFF")
	}
	hash := sha256.Sum256([]byte(content))
	o.SetOverlayWithHash(rawPath, content, hash, version)
}

// SetOverlayWithHash sets or replaces an in-memory overlay using a caller-supplied SHA-256 digest
// so callers that already validated `(mtimeNs, size)` in DiskStatCache avoid re-hashing unchanged files.
func (o *OverlayFS) SetOverlayWithHash(rawPath, content string, hash [32]byte, version int64) {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return
	}
	k := o.keyFor(norm)

	o.mu.Lock()
	prev, existed := o.overlays[k]
	wasActive := existed && !prev.deleted
	o.overlays[k] = overlayEntry{
		canonicalPath: norm,
		content:       content,
		hash:          hash,
		version:       version,
		deleted:       false,
		modTime:       time.Now(),
	}
	if !wasActive {
		o.adjustDirCountsLocked(norm, +1)
	}
	o.mu.Unlock()
}

// DeleteOverlay removes an in-memory overlay so reads revert to the disk layer.
func (o *OverlayFS) DeleteOverlay(rawPath string) {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return
	}
	k := o.keyFor(norm)
	o.mu.Lock()
	if prev, existed := o.overlays[k]; existed {
		if !prev.deleted {
			o.adjustDirCountsLocked(prev.canonicalPath, -1)
		}
		delete(o.overlays, k)
	}
	o.mu.Unlock()
}

// MarkDeleted shadows a file as non-existent in memory even if it exists on disk.
func (o *OverlayFS) MarkDeleted(rawPath string) {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return
	}
	k := o.keyFor(norm)
	o.mu.Lock()
	if prev, existed := o.overlays[k]; existed && !prev.deleted {
		o.adjustDirCountsLocked(prev.canonicalPath, -1)
	}
	o.overlays[k] = overlayEntry{
		canonicalPath: norm,
		deleted:       true,
		modTime:       time.Now(),
	}
	o.mu.Unlock()
}

// HasOverlay reports whether rawPath currently has an active (non-deleted) in-memory overlay.
func (o *OverlayFS) HasOverlay(rawPath string) bool {
	norm := o.normalizePath(rawPath)
	o.mu.RLock()
	ent, ok := o.overlays[o.keyFor(norm)]
	o.mu.RUnlock()
	return ok && !ent.deleted
}

// OverlayPaths returns a sorted list of active (non-deleted) overlay canonical paths.
func (o *OverlayFS) OverlayPaths() []string {
	o.mu.RLock()
	out := make([]string, 0, len(o.overlays))
	for _, ent := range o.overlays {
		if !ent.deleted {
			out = append(out, ent.canonicalPath)
		}
	}
	o.mu.RUnlock()
	sort.Strings(out)
	return out
}

// InvalidatePaths evicts matching paths from the disk stat cache (accepts virtual or OS paths).
func (o *OverlayFS) InvalidatePaths(paths []string) int {
	if o.diskCache == nil || len(paths) == 0 {
		return 0
	}
	var osPaths []string
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		norm := o.normalizePath(p)
		if diskP, ok := o.virtualToDisk(norm); ok {
			osPaths = append(osPaths, diskP)
		} else {
			osPaths = append(osPaths, p)
		}
	}
	return o.diskCache.Invalidate(osPaths...)
}

func (o *OverlayFS) virtualToDisk(normPath string) (string, bool) {
	if o.diskRoot == "" || normPath == "" {
		return "", false
	}
	if o.virtualMount != "" {
		if normPath == o.virtualMount {
			return filepath.FromSlash(o.diskRoot), true
		}
		prefix := o.virtualMount + "/"
		if strings.HasPrefix(normPath, prefix) {
			rel := normPath[len(prefix):]
			return filepath.FromSlash(o.diskRoot + "/" + rel), true
		}
		if !o.caseSensitive && len(normPath) >= len(prefix) && strings.EqualFold(normPath[:len(prefix)], prefix) {
			rel := normPath[len(prefix):]
			return filepath.FromSlash(o.diskRoot + "/" + rel), true
		}
	}
	// Direct disk-path mapping when normPath is inside diskRoot.
	if o.caseSensitive {
		if normPath == o.diskRoot || strings.HasPrefix(normPath, o.diskRoot+"/") {
			return filepath.FromSlash(normPath), true
		}
	} else {
		if strings.EqualFold(normPath, o.diskRoot) ||
			(len(normPath) > len(o.diskRoot) && strings.EqualFold(normPath[:len(o.diskRoot)], o.diskRoot) && normPath[len(o.diskRoot)] == '/') {
			return filepath.FromSlash(normPath), true
		}
	}
	return "", false
}

// ReadFileWithHash resolves rawPath from overlays first, then the cached disk layer, returning content and SHA-256.
func (o *OverlayFS) ReadFileWithHash(rawPath string) (string, [32]byte, bool) {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return "", [32]byte{}, false
	}
	k := o.keyFor(norm)
	o.mu.RLock()
	if ent, ok := o.overlays[k]; ok {
		o.mu.RUnlock()
		if ent.deleted {
			return "", [32]byte{}, false
		}
		return ent.content, ent.hash, true
	}
	o.mu.RUnlock()

	if diskPath, ok := o.virtualToDisk(norm); ok && o.diskCache != nil {
		return o.diskCache.ReadFileWithHash(diskPath, o.stripBOM)
	}
	return "", [32]byte{}, false
}

// UseCaseSensitiveFileNames implements vfs.FS.
func (o *OverlayFS) UseCaseSensitiveFileNames() bool {
	return o.caseSensitive
}

// FileExists implements vfs.FS.
func (o *OverlayFS) FileExists(rawPath string) bool {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return false
	}
	k := o.keyFor(norm)
	o.mu.RLock()
	if ent, ok := o.overlays[k]; ok {
		o.mu.RUnlock()
		return !ent.deleted
	}
	o.mu.RUnlock()

	if diskPath, ok := o.virtualToDisk(norm); ok {
		info, err := os.Stat(diskPath)
		return err == nil && !info.IsDir()
	}
	return false
}

// ReadFile implements vfs.FS.
func (o *OverlayFS) ReadFile(rawPath string) (string, bool) {
	content, _, ok := o.ReadFileWithHash(rawPath)
	return content, ok
}

// WriteFile implements vfs.FS by recording an in-memory overlay.
func (o *OverlayFS) WriteFile(rawPath string, data string) error {
	o.SetOverlay(rawPath, data, 0)
	return nil
}

// AppendFile implements vfs.FS.
func (o *OverlayFS) AppendFile(rawPath string, data string) error {
	prev, _ := o.ReadFile(rawPath)
	o.SetOverlay(rawPath, prev+data, 0)
	return nil
}

// Remove implements vfs.FS by marking the path deleted in the overlay layer.
func (o *OverlayFS) Remove(rawPath string) error {
	o.MarkDeleted(rawPath)
	return nil
}

// Chtimes implements vfs.FS.
func (o *OverlayFS) Chtimes(rawPath string, _ time.Time, mTime time.Time) error {
	norm := o.normalizePath(rawPath)
	k := o.keyFor(norm)
	o.mu.Lock()
	if ent, ok := o.overlays[k]; ok {
		ent.modTime = mTime
		o.overlays[k] = ent
	}
	o.mu.Unlock()
	return nil
}

// DirectoryExists implements vfs.FS.
func (o *OverlayFS) DirectoryExists(rawPath string) bool {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return false
	}
	if norm == "/" || (prelude.IsWindowsDrivePath(norm+"/") && len(norm) <= 3) {
		return true
	}
	k := o.keyFor(norm)
	o.mu.RLock()
	if _, hasDir := o.overlayDirs[k]; hasDir {
		o.mu.RUnlock()
		return true
	}
	o.mu.RUnlock()
	if diskPath, ok := o.virtualToDisk(norm); ok {
		info, err := os.Stat(diskPath)
		return err == nil && info.IsDir()
	}
	return false
}

// GetAccessibleEntries implements vfs.FS.
func (o *OverlayFS) GetAccessibleEntries(rawPath string) vfs.Entries {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return vfs.Entries{}
	}
	fileSet := make(map[string]string)
	dirSet := make(map[string]string)
	deletedSet := make(map[string]bool)

	prefix := norm
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	o.mu.RLock()
	for _, ent := range o.overlays {
		cp := ent.canonicalPath
		if o.caseSensitive {
			if !strings.HasPrefix(cp, prefix) {
				continue
			}
		} else if len(cp) <= len(prefix) || !strings.EqualFold(cp[:len(prefix)], prefix) {
			continue
		}
		rest := cp[len(prefix):]
		if rest == "" {
			continue
		}
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			if !ent.deleted {
				sub := rest[:slash]
				dirSet[o.keyFor(sub)] = sub
			}
		} else {
			nk := o.keyFor(rest)
			if ent.deleted {
				deletedSet[nk] = true
			} else {
				fileSet[nk] = rest
			}
		}
	}
	o.mu.RUnlock()

	if diskPath, ok := o.virtualToDisk(norm); ok {
		if entries, err := os.ReadDir(diskPath); err == nil {
			for _, de := range entries {
				name := de.Name()
				nk := o.keyFor(name)
				if deletedSet[nk] {
					continue
				}
				if de.IsDir() {
					if _, exists := dirSet[nk]; !exists {
						dirSet[nk] = name
					}
				} else {
					if _, exists := fileSet[nk]; !exists {
						fileSet[nk] = name
					}
				}
			}
		}
	}

	files := make([]string, 0, len(fileSet))
	for _, f := range fileSet {
		files = append(files, f)
	}
	dirs := make([]string, 0, len(dirSet))
	for _, d := range dirSet {
		dirs = append(dirs, d)
	}
	slices.Sort(files)
	slices.Sort(dirs)
	return vfs.Entries{Files: files, Directories: dirs}
}

type syntheticFileInfo struct {
	name    string
	size    int64
	isDir   bool
	modTime time.Time
}

func (fi syntheticFileInfo) Name() string { return fi.name }
func (fi syntheticFileInfo) Size() int64  { return fi.size }
func (fi syntheticFileInfo) Mode() fs.FileMode {
	if fi.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (fi syntheticFileInfo) ModTime() time.Time { return fi.modTime }
func (fi syntheticFileInfo) IsDir() bool        { return fi.isDir }
func (fi syntheticFileInfo) Sys() any           { return nil }

// Stat implements vfs.FS.
func (o *OverlayFS) Stat(rawPath string) vfs.FileInfo {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return nil
	}
	k := o.keyFor(norm)
	o.mu.RLock()
	if ent, ok := o.overlays[k]; ok {
		o.mu.RUnlock()
		if ent.deleted {
			return nil
		}
		return syntheticFileInfo{
			name:    path.Base(ent.canonicalPath),
			size:    int64(len(ent.content)),
			modTime: ent.modTime,
		}
	}
	if _, hasDir := o.overlayDirs[k]; hasDir {
		o.mu.RUnlock()
		return syntheticFileInfo{name: path.Base(norm), isDir: true}
	}
	o.mu.RUnlock()
	if norm == "/" || (prelude.IsWindowsDrivePath(norm+"/") && len(norm) <= 3) {
		return syntheticFileInfo{name: norm, isDir: true}
	}
	if diskPath, ok := o.virtualToDisk(norm); ok {
		if info, err := os.Stat(diskPath); err == nil {
			return info
		}
	}
	return nil
}

// WalkDir implements vfs.FS.
func (o *OverlayFS) WalkDir(root string, walkFn vfs.WalkDirFunc) error {
	norm := o.normalizePath(root)
	var walk func(cur string) error
	walk = func(cur string) error {
		info := o.Stat(cur)
		if info == nil {
			return walkFn(cur, nil, vfs.ErrNotExist)
		}
		de := fs.FileInfoToDirEntry(info)
		if err := walkFn(cur, de, nil); err != nil {
			if err == vfs.SkipDir && info.IsDir() {
				return nil
			}
			return err
		}
		if !info.IsDir() {
			return nil
		}
		ents := o.GetAccessibleEntries(cur)
		prefix := cur
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		for _, f := range ents.Files {
			if err := walk(prefix + f); err != nil {
				if err == vfs.SkipAll {
					return vfs.SkipAll
				}
				return err
			}
		}
		for _, d := range ents.Directories {
			if err := walk(prefix + d); err != nil {
				if err == vfs.SkipAll {
					return vfs.SkipAll
				}
				return err
			}
		}
		return nil
	}
	err := walk(norm)
	if err == vfs.SkipAll {
		return nil
	}
	return err
}

// Realpath implements vfs.FS.
func (o *OverlayFS) Realpath(rawPath string) string {
	norm := o.normalizePath(rawPath)
	if norm == "" {
		return rawPath
	}
	o.mu.RLock()
	if ent, ok := o.overlays[o.keyFor(norm)]; ok && !ent.deleted {
		o.mu.RUnlock()
		return ent.canonicalPath
	}
	o.mu.RUnlock()
	return norm
}

// CachingCompilerHost implements compiler.CompilerHost backed by OverlayFS, PreludeCache, and ParseCache.
type CachingCompilerHost struct {
	currentDirectory   string
	defaultLibraryPath string
	fs                 *OverlayFS
	parseCache         *ParseCache
	usePreludeCache    bool
	scriptTarget       core.ScriptTarget
	trace              func(msg *diagnostics.Message, args ...any)
}

var _ compiler.CompilerHost = (*CachingCompilerHost)(nil)

// NewCachingCompilerHost creates a compiler.CompilerHost backed by OverlayFS and optional ParseCache/PreludeCache.
func NewCachingCompilerHost(
	currentDirectory string,
	fs *OverlayFS,
	parseCache *ParseCache,
	usePreludeCache bool,
	scriptTarget core.ScriptTarget,
) *CachingCompilerHost {
	return &CachingCompilerHost{
		currentDirectory:   currentDirectory,
		defaultLibraryPath: currentDirectory,
		fs:                 fs,
		parseCache:         parseCache,
		usePreludeCache:    usePreludeCache,
		scriptTarget:       scriptTarget,
		trace:              func(*diagnostics.Message, ...any) {},
	}
}

func (h *CachingCompilerHost) FS() vfs.FS                  { return h.fs }
func (h *CachingCompilerHost) DefaultLibraryPath() string  { return h.defaultLibraryPath }
func (h *CachingCompilerHost) GetCurrentDirectory() string { return h.currentDirectory }
func (h *CachingCompilerHost) Trace(msg *diagnostics.Message, args ...any) {
	h.trace(msg, args...)
}

func (h *CachingCompilerHost) GetSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	if h.usePreludeCache && prelude.IsPath(opts.FileName) {
		return GetPreludeSourceFile(opts)
	}
	content, hash, ok := h.fs.ReadFileWithHash(opts.FileName)
	if !ok {
		return nil
	}
	kind := core.GetScriptKindFromFileName(opts.FileName)
	if h.parseCache != nil {
		return h.parseCache.GetOrParse(opts, content, hash, h.scriptTarget, kind)
	}
	sf := parser.ParseSourceFile(opts, content, kind)
	if sf != nil {
		binder.BindSourceFile(sf)
	}
	return sf
}

func (h *CachingCompilerHost) GetResolvedProjectReference(fileName string, p tspath.Path) *tsoptions.ParsedCommandLine {
	commandLine, _ := tsoptions.GetParsedCommandLineOfConfigFilePath(fileName, p, nil, nil, h, nil)
	return commandLine
}
