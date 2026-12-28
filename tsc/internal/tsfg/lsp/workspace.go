// SPDX-License-Identifier: Apache-2.0
// Persistent LSP workspace backed by cache.OverlayFS, UTF-16 incremental edits, .tpkg auto-discovery, and cached Program reuse.
package lsp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tspath"
)

// TextDocumentContentChangeEvent represents one LSP didChange incremental or full edit.
type TextDocumentContentChangeEvent struct {
	Range *Range `json:"range,omitempty"`
	Text  string `json:"text"`
}

type openDocState struct {
	uri         string
	vpath       string
	text        string
	hash        [32]byte
	version     int64
	diagnostics []Diagnostic
	signatures  map[string]string
}

type packageDeclEntry struct {
	name        string
	uri         string
	vpath       string
	modVpath    string
	ambientText string
	moduleText  string
}

type cachedDocProgram struct {
	generation uint64
	targetPath string
	prog       *compiler.Program
	fileMap    map[string]*ast.SourceFile
	hirFiles   []schema.InputFile
	preDiags   []schema.Diagnostic
}

// Workspace holds persistent open documents, OverlayFS, ParseCache, `.tpkg` declarations,
// and an incrementally reused `*compiler.Program` for native `--lsp` stdio sessions.
type Workspace struct {
	mu         sync.RWMutex
	rootDir    string
	overlayFS  *cache.OverlayFS
	parseCache *cache.ParseCache
	diskCache  *cache.DiskStatCache

	docs       map[string]*openDocState // uri -> state
	vpathToURI map[string]string        // lower(vpath) -> uri
	packages   map[string]packageDeclEntry

	generation uint64
	lastProg   *cachedDocProgram
}

// NewWorkspace constructs a persistent native LSP workspace using isolated or shared caches.
func NewWorkspace(parseCache *cache.ParseCache) *Workspace {
	if parseCache == nil {
		parseCache = cache.DefaultParseCache()
	}
	dc := cache.NewDiskStatCache()
	return &Workspace{
		overlayFS: cache.NewOverlayFS(cache.OverlayFSOptions{
			UseCaseSensitiveFileNames: false,
			StripBOM:                  true,
			DiskCache:                 dc,
		}),
		parseCache: parseCache,
		diskCache:  dc,
		docs:       make(map[string]*openDocState, 32),
		vpathToURI: make(map[string]string, 64),
		packages:   make(map[string]packageDeclEntry, 8),
	}
}

// SetRoot configures the workspace root directory, binds OverlayFS to it, and auto-loads `.tpkg` `.d.ts` headers.
func (w *Workspace) SetRoot(rootURI, rootPath string) {
	dir := strings.TrimSpace(rootPath)
	if dir == "" && strings.TrimSpace(rootURI) != "" {
		dir = URIToDiskPath(rootURI)
	}
	if dir == "" {
		return
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	w.mu.Lock()
	w.rootDir = dir
	// Re-bind OverlayFS to disk root while preserving any already-open overlays.
	newFS := cache.NewOverlayFS(cache.OverlayFSOptions{
		DiskRoot:                  dir,
		VirtualMount:              "",
		UseCaseSensitiveFileNames: !prelude.IsWindowsDrivePath(strings.ReplaceAll(dir, "\\", "/") + "/"),
		StripBOM:                  true,
		DiskCache:                 w.diskCache,
	})
	for _, doc := range w.docs {
		newFS.SetOverlayWithHash(doc.vpath, doc.text, doc.hash, doc.version)
	}
	w.overlayFS = newFS
	w.generation++
	w.lastProg = nil
	w.mu.Unlock()

	w.ReloadProjectPackages()
}

// URIToDiskPath converts a file:// URI (or raw path) into an OS filesystem path.
func URIToDiskPath(uri string) string {
	vp := URIToVirtualPath(uri)
	if prelude.IsWindowsDrivePath(vp) {
		return filepath.FromSlash(vp)
	}
	return filepath.FromSlash(vp)
}

// URIToVirtualPath converts an LSP document URI (`file://`, `tsfg-pkg:///`, or raw path) into a normalized tsfg path.
func URIToVirtualPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/src/main.ts"
	}
	if strings.HasPrefix(raw, "tsfg-pkg:///") {
		return "/__tpkg__/" + strings.TrimPrefix(raw, "tsfg-pkg:///")
	}
	if strings.HasPrefix(raw, "file://") {
		if u, err := url.Parse(raw); err == nil {
			p := u.Path
			// Handle Windows file:///E:/a/b.ts -> E:/a/b.ts
			if len(p) >= 4 && p[0] == '/' && ((p[1] >= 'A' && p[1] <= 'Z') || (p[1] >= 'a' && p[1] <= 'z')) && p[2] == ':' && p[3] == '/' {
				p = strings.ToUpper(p[1:2]) + p[2:]
			} else if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			return tsfghir.NormalizeVirtualPath(p)
		}
	}
	norm := strings.ReplaceAll(raw, "\\", "/")
	if prelude.IsWindowsDrivePath(norm) || strings.HasPrefix(norm, "/") {
		return tsfghir.NormalizeVirtualPath(norm)
	}
	return tsfghir.NormalizeVirtualPath("/" + norm)
}

// VpathToURI maps a compiler virtual path back to the client's original URI or a canonical `file://` / `tsfg-pkg:///` URI.
func (w *Workspace) VpathToURI(vpath, fallbackURI string) string {
	if vpath == "" {
		return fallbackURI
	}
	norm := strings.ReplaceAll(vpath, "\\", "/")
	w.mu.RLock()
	mapped := w.vpathToURI[strings.ToLower(norm)]
	w.mu.RUnlock()
	if mapped != "" {
		return mapped
	}
	if strings.HasPrefix(norm, "/__tpkg__/") {
		fname := strings.TrimPrefix(norm, "/__tpkg__/")
		fname = strings.TrimSuffix(fname, ".mod.d.ts")
		if !strings.HasSuffix(fname, ".d.ts") {
			fname += ".d.ts"
		}
		return "tsfg-pkg:///" + fname
	}
	if prelude.IsWindowsDrivePath(norm) {
		return "file:///" + norm
	}
	if !strings.HasPrefix(norm, "/") {
		norm = "/" + norm
	}
	return "file://" + norm
}

var (
	reDeclareModule = regexp.MustCompile(`\bdeclare\s+module\s+['"]`)
	reExportDeclare = regexp.MustCompile(`(?m)^([ \t]*)export\s+declare\s+`)
	reExportDecl    = regexp.MustCompile(`(?m)^([ \t]*)export\s+(interface|type|class|enum|function|const|let|var)\s+`)
	reDeclareType   = regexp.MustCompile(`(?m)^([ \t]*)declare\s+(interface|type)\s+`)
	reUnsafePkgChar = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
)

func makeAmbientDeclarationTwin(dtsText string) string {
	s := reExportDeclare.ReplaceAllString(dtsText, "${1}declare ")
	s = reExportDecl.ReplaceAllString(s, "${1}declare ${2} ")
	s = reDeclareType.ReplaceAllString(s, "${1}${2} ")
	return s
}

// RegisterPackageDeclarations registers `.d.ts` declarations for a `.tpkg` package under `/__tpkg__/`.
func (w *Workspace) RegisterPackageDeclarations(pkgName, dtsText string) {
	pkgName = strings.TrimSpace(pkgName)
	if pkgName == "" || strings.TrimSpace(dtsText) == "" {
		return
	}
	safeName := reUnsafePkgChar.ReplaceAllString(pkgName, "_")
	uri := "tsfg-pkg:///" + safeName + ".d.ts"
	vpath := "/__tpkg__/" + safeName + ".d.ts"
	modVpath := "/__tpkg__/" + safeName + ".mod.d.ts"
	hasDeclareMod := reDeclareModule.MatchString(dtsText)
	ambientText := dtsText
	moduleText := ""
	if !hasDeclareMod {
		ambientText = makeAmbientDeclarationTwin(dtsText)
		quotedPkg, _ := json.Marshal(pkgName)
		moduleText = fmt.Sprintf("declare module %s {\n%s\n}\n", string(quotedPkg), dtsText)
	}
	w.mu.Lock()
	w.packages[pkgName] = packageDeclEntry{
		name:        pkgName,
		uri:         uri,
		vpath:       vpath,
		modVpath:    modVpath,
		ambientText: ambientText,
		moduleText:  moduleText,
	}
	w.vpathToURI[strings.ToLower(vpath)] = uri
	w.vpathToURI[strings.ToLower(modVpath)] = uri
	w.generation++
	w.lastProg = nil
	w.mu.Unlock()
}

type tpkgEnvelope struct {
	Family  string `json:"family"`
	Version int    `json:"version"`
	Payload string `json:"payload"`
}

type tpkgPayload struct {
	Name            string `json:"name"`
	DtsDeclarations string `json:"dtsDeclarations"`
}

func loadTpkgDeclarationsFromFile(filePath string) (string, string, bool) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", "", false
	}
	lower := strings.ToLower(filePath)
	if strings.HasSuffix(lower, ".d.ts") {
		base := strings.TrimSuffix(filepath.Base(filePath), ".d.ts")
		return base, string(raw), true
	}
	var env tpkgEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Family != "tsfg.package" || env.Payload == "" {
		return "", "", false
	}
	var payload tpkgPayload
	if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil || payload.DtsDeclarations == "" {
		return "", "", false
	}
	name := payload.Name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	}
	return name, payload.DtsDeclarations, true
}

// ReloadProjectPackages scans `tsfg.project.json` under rootDir and loads `.tpkg` / `.d.ts` dependencies into `/__tpkg__/`.
func (w *Workspace) ReloadProjectPackages() {
	w.mu.RLock()
	rootDir := w.rootDir
	w.mu.RUnlock()
	if rootDir == "" {
		return
	}
	manifestPath := filepath.Join(rootDir, "tsfg.project.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return
	}

	resolveAndRegister := func(fallbackName, rawSpec string) {
		spec := strings.TrimSpace(rawSpec)
		if spec == "" {
			return
		}
		cand := spec
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(rootDir, filepath.FromSlash(spec))
		}
		info, sErr := os.Stat(cand)
		if sErr != nil {
			return
		}
		if !info.IsDir() {
			if name, dts, ok := loadTpkgDeclarationsFromFile(cand); ok {
				if fallbackName != "" {
					name = fallbackName
				}
				w.RegisterPackageDeclarations(name, dts)
			}
			return
		}
		// Directory dependency: look for *.tpkg or index.d.ts / *.d.ts inside directory and dist/.
		searchDirs := []string{cand, filepath.Join(cand, "dist")}
		for _, sd := range searchDirs {
			entries, rErr := os.ReadDir(sd)
			if rErr != nil {
				continue
			}
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				ln := strings.ToLower(ent.Name())
				if strings.HasSuffix(ln, ".tpkg") || strings.HasSuffix(ln, ".d.ts") {
					if name, dts, ok := loadTpkgDeclarationsFromFile(filepath.Join(sd, ent.Name())); ok {
						if fallbackName != "" {
							name = fallbackName
						}
						w.RegisterPackageDeclarations(name, dts)
						return
					}
				}
			}
		}
	}

	if deps, ok := manifest["dependencies"].(map[string]any); ok {
		var keys []string
		for k := range deps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, depName := range keys {
			switch val := deps[depName].(type) {
			case string:
				resolveAndRegister(depName, val)
			case map[string]any:
				for _, field := range []string{"tpkg", "dts", "path"} {
					if s, ok := val[field].(string); ok && s != "" {
						resolveAndRegister(depName, s)
						break
					}
				}
			}
		}
	}
	if pkgs, ok := manifest["packages"].([]any); ok {
		for _, item := range pkgs {
			if s, ok := item.(string); ok {
				resolveAndRegister("", s)
			}
		}
	}
	// Also discover sealed .tpkg archives inside standard local package cache folders.
	for _, sub := range []string{".tsfg/packages", "packages", "deps"} {
		dir := filepath.Join(rootDir, filepath.FromSlash(sub))
		entries, rErr := os.ReadDir(dir)
		if rErr != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".tpkg") {
				if name, dts, ok := loadTpkgDeclarationsFromFile(filepath.Join(dir, ent.Name())); ok {
					w.RegisterPackageDeclarations(name, dts)
				}
			}
		}
	}
}

// DidOpen registers an opened document in the OverlayFS and pre-populates its parsed AST in ParseCache.
func (w *Workspace) DidOpen(uri, text string, version int64) string {
	vpath := URIToVirtualPath(uri)
	text = strings.TrimPrefix(text, "\uFEFF")
	hash := sha256.Sum256([]byte(text))

	w.mu.Lock()
	w.vpathToURI[strings.ToLower(vpath)] = uri
	w.docs[uri] = &openDocState{
		uri:        uri,
		vpath:      vpath,
		text:       text,
		hash:       hash,
		version:    version,
		signatures: map[string]string{},
	}
	w.overlayFS.SetOverlayWithHash(vpath, text, hash, version)
	w.generation++
	w.lastProg = nil
	w.mu.Unlock()
	return vpath
}

// DidChange applies incremental UTF-16 Range edits (or full text replacement) to an open document.
func (w *Workspace) DidChange(uri string, version int64, changes []TextDocumentContentChangeEvent) (string, map[string]string) {
	w.mu.Lock()
	doc := w.docs[uri]
	var prevText string
	var prevSigs map[string]string
	vpath := URIToVirtualPath(uri)
	if doc != nil {
		prevText = doc.text
		vpath = doc.vpath
		if len(doc.signatures) > 0 {
			prevSigs = make(map[string]string, len(doc.signatures))
			for k, v := range doc.signatures {
				prevSigs[k] = v
			}
		}
	}
	nextText := ApplyContentChanges(prevText, changes)
	hash := sha256.Sum256([]byte(nextText))
	if doc == nil {
		doc = &openDocState{
			uri:        uri,
			vpath:      vpath,
			signatures: map[string]string{},
		}
		w.docs[uri] = doc
		w.vpathToURI[strings.ToLower(vpath)] = uri
	}
	doc.text = nextText
	doc.hash = hash
	doc.version = version
	w.overlayFS.SetOverlayWithHash(vpath, nextText, hash, version)
	w.generation++
	w.lastProg = nil
	w.mu.Unlock()
	return vpath, prevSigs
}

// DidSave updates text if supplied and invalidates the disk stat cache entry for uri.
func (w *Workspace) DidSave(uri string, text *string) {
	vpath := URIToVirtualPath(uri)
	w.mu.Lock()
	w.overlayFS.InvalidatePaths([]string{vpath})
	if text != nil {
		clean := strings.TrimPrefix(*text, "\uFEFF")
		hash := sha256.Sum256([]byte(clean))
		if doc := w.docs[uri]; doc != nil {
			doc.text = clean
			doc.hash = hash
			w.overlayFS.SetOverlayWithHash(doc.vpath, clean, hash, doc.version)
		}
		w.generation++
		w.lastProg = nil
	}
	w.mu.Unlock()
}

// DidClose removes the open document overlay (reverting to disk if present).
func (w *Workspace) DidClose(uri string) {
	w.mu.Lock()
	if doc := w.docs[uri]; doc != nil {
		w.overlayFS.DeleteOverlay(doc.vpath)
		delete(w.docs, uri)
		w.generation++
		w.lastProg = nil
	}
	w.mu.Unlock()
}

// DidChangeWatchedFiles invalidates changed disk paths and reloads `.tpkg` declarations when manifest/package files change.
func (w *Workspace) DidChangeWatchedFiles(uris []string) {
	reloadPkgs := false
	paths := make([]string, 0, len(uris))
	for _, u := range uris {
		vp := URIToVirtualPath(u)
		paths = append(paths, vp)
		lower := strings.ToLower(vp)
		if strings.HasSuffix(lower, "tsfg.project.json") || strings.HasSuffix(lower, ".tpkg") || strings.HasSuffix(lower, ".d.ts") {
			reloadPkgs = true
		}
	}
	w.mu.Lock()
	w.overlayFS.InvalidatePaths(paths)
	for _, p := range paths {
		w.parseCache.InvalidatePath(p)
	}
	w.generation++
	w.lastProg = nil
	w.mu.Unlock()
	if reloadPkgs {
		w.ReloadProjectPackages()
	}
}

// StoreDocAnalysis caches the latest diagnostics and hot-reload signatures on an open document.
func (w *Workspace) StoreDocAnalysis(uri string, diags []Diagnostic, sigs map[string]string) {
	w.mu.Lock()
	if doc := w.docs[uri]; doc != nil {
		doc.diagnostics = diags
		if len(sigs) > 0 {
			doc.signatures = sigs
		}
	}
	w.mu.Unlock()
}

// DocDiagnostics returns the most recently published diagnostics for uri.
func (w *Workspace) DocDiagnostics(uri string) []Diagnostic {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if doc := w.docs[uri]; doc != nil {
		out := make([]Diagnostic, len(doc.diagnostics))
		copy(out, doc.diagnostics)
		return out
	}
	return nil
}

// HasOpenDoc reports whether uri is currently open in the workspace.
func (w *Workspace) HasOpenDoc(uri string) bool {
	w.mu.RLock()
	_, ok := w.docs[uri]
	w.mu.RUnlock()
	return ok
}

// ApplyContentChanges applies a slice of LSP ContentChanges (UTF-16 ranges or full replacements) to text.
func ApplyContentChanges(text string, changes []TextDocumentContentChangeEvent) string {
	cur := text
	for _, ch := range changes {
		if ch.Range == nil {
			cur = ch.Text
			continue
		}
		startOff := utf16LineCharToByteOffset(cur, ch.Range.Start.Line, ch.Range.Start.Character)
		endOff := utf16LineCharToByteOffset(cur, ch.Range.End.Line, ch.Range.End.Character)
		if endOff < startOff {
			endOff = startOff
		}
		var b strings.Builder
		b.Grow(startOff + len(ch.Text) + len(cur) - endOff)
		b.WriteString(cur[:startOff])
		b.WriteString(ch.Text)
		b.WriteString(cur[endOff:])
		cur = b.String()
	}
	return cur
}

func utf16LineCharToByteOffset(text string, targetLine, targetUTF16Col int) int {
	if targetLine < 0 {
		return 0
	}
	line := 0
	pos := 0
	n := len(text)
	for pos < n && line < targetLine {
		switch text[pos] {
		case '\n':
			line++
			pos++
		case '\r':
			if pos+1 < n && text[pos+1] == '\n' {
				pos += 2
			} else {
				pos++
			}
			line++
		default:
			if text[pos] >= 0x80 {
				r, sz := utf8.DecodeRuneInString(text[pos:])
				if r == '\u2028' || r == '\u2029' {
					line++
				}
				pos += sz
			} else {
				pos++
			}
		}
	}
	if line < targetLine {
		return n
	}
	utf16Col := 0
	for pos < n && text[pos] != '\n' && text[pos] != '\r' && utf16Col < targetUTF16Col {
		r, sz := utf8.DecodeRuneInString(text[pos:])
		if sz <= 0 || r == '\u2028' || r == '\u2029' {
			break
		}
		pos += sz
		if r > 0xFFFF {
			utf16Col += 2
		} else {
			utf16Col++
		}
	}
	if pos > n {
		return n
	}
	return pos
}

func (w *Workspace) parseCachedSourceFile(vpath, content string, hash [32]byte) *ast.SourceFile {
	pathKey := tspath.Path(vpath)
	if prelude.IsWindowsDrivePath(vpath) {
		pathKey = tspath.Path(strings.ToLower(vpath))
	}
	return w.parseCache.GetOrParse(ast.SourceFileParseOptions{
		FileName: vpath,
		Path:     pathKey,
	}, content, hash, core.ScriptTargetESNext, core.GetScriptKindFromFileName(vpath))
}

// collectReachableInputs collects the transitive relative-import closure of targetVpath
// plus all registered `.tpkg` and open `.d.ts` declarations. Scoping to the reachable closure
// prevents unrelated files in `> 16 MiB` workspaces from slowing incremental edits.
func (w *Workspace) collectReachableInputs(targetVpath string, includeImportersForIdent string) []schema.InputFile {
	w.mu.RLock()
	snap := w.overlayFS.Snapshot()
	pkgs := make([]packageDeclEntry, 0, len(w.packages))
	for _, p := range w.packages {
		pkgs = append(pkgs, p)
	}
	openDocs := make([]*openDocState, 0, len(w.docs))
	for _, d := range w.docs {
		openDocs = append(openDocs, &openDocState{
			uri:     d.uri,
			vpath:   d.vpath,
			text:    d.text,
			hash:    d.hash,
			version: d.version,
		})
	}
	w.mu.RUnlock()

	added := make(map[string]bool, 16)
	var files []schema.InputFile
	keyOf := func(p string) string {
		if prelude.IsWindowsDrivePath(p) {
			return strings.ToLower(p)
		}
		return p
	}
	addFile := func(vp, content string, hash [32]byte) {
		k := keyOf(vp)
		if added[k] {
			return
		}
		added[k] = true
		files = append(files, schema.InputFile{
			Path:    vp,
			Content: content,
			SHA256:  "sha256:" + hex.EncodeToString(hash[:]),
		})
	}

	var walk func(vp string)
	walk = func(vp string) {
		k := keyOf(vp)
		if added[k] {
			return
		}
		content, hash, ok := snap.ReadFileWithHash(vp)
		if !ok {
			return
		}
		addFile(vp, content, hash)
		sf := w.parseCachedSourceFile(vp, content, hash)
		if sf == nil || sf.Statements == nil {
			return
		}
		dir := path.Dir(vp)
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
			spec := modSpec.Text()
			if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
				continue
			}
			base := path.Clean(dir + "/" + spec)
			if prelude.IsWindowsDrivePath(vp) && !prelude.IsWindowsDrivePath(base) {
				base = vp[:2] + "/" + strings.TrimPrefix(base, "/")
			}
			var cands []string
			if strings.HasSuffix(strings.ToLower(spec), ".ts") {
				cands = []string{base}
			} else {
				cands = []string{base + ".ts", base + "/index.ts", base + ".d.ts"}
			}
			for _, cand := range cands {
				if snap.FileExists(cand) {
					walk(cand)
					break
				}
			}
		}
	}

	walk(targetVpath)

	// Include all registered `.tpkg` `.d.ts` files and open `.d.ts` declaration files.
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].name < pkgs[j].name })
	for _, pkg := range pkgs {
		h1 := sha256.Sum256([]byte(pkg.ambientText))
		addFile(pkg.vpath, pkg.ambientText, h1)
		if pkg.moduleText != "" {
			h2 := sha256.Sum256([]byte(pkg.moduleText))
			addFile(pkg.modVpath, pkg.moduleText, h2)
		}
	}
	for _, doc := range openDocs {
		if strings.HasSuffix(strings.ToLower(doc.vpath), ".d.ts") {
			addFile(doc.vpath, doc.text, doc.hash)
		}
	}

	// For workspace-wide references, rename, and call hierarchy, use cached AST NameTable O(1)
	// filtering across both open documents and workspace disk files under rootDir.
	if includeImportersForIdent != "" {
		for _, doc := range openDocs {
			if added[keyOf(doc.vpath)] {
				continue
			}
			sf := w.parseCachedSourceFile(doc.vpath, doc.text, doc.hash)
			if sf != nil {
				if _, mentions := sf.GetNameTable()[includeImportersForIdent]; mentions {
					walk(doc.vpath)
				}
			}
		}
		for _, diskFile := range w.collectWorkspaceFilesForIdent(includeImportersForIdent, added, keyOf) {
			files = append(files, diskFile)
		}
	}

	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

// AcquireProgram returns a cached or freshly built `*compiler.Program` for uri's reachable import closure.
func (w *Workspace) AcquireProgram(uri string, includeIdentForRefs string) (*compiler.Program, map[string]*ast.SourceFile, []schema.InputFile, []schema.Diagnostic, *ast.SourceFile, string) {
	vpath := URIToVirtualPath(uri)

	w.mu.RLock()
	gen := w.generation
	cached := w.lastProg
	w.mu.RUnlock()

	if includeIdentForRefs == "" && cached != nil && cached.generation == gen && tsfghir.SameVirtualPath(cached.targetPath, vpath) {
		sf := tsfghir.LookupFileMap(cached.fileMap, cached.targetPath)
		return cached.prog, cached.fileMap, cached.hirFiles, cached.preDiags, sf, cached.targetPath
	}

	hirFiles := w.collectReachableInputs(vpath, includeIdentForRefs)
	if len(hirFiles) == 0 {
		return nil, nil, nil, nil, nil, vpath
	}
	cfg := cache.ProgramBuildConfig{
		ParseCache:       w.parseCache,
		UsePreludeCache:  true,
		SingleThreaded:   false,
		TrustInputSHA256: true,
	}
	prog, fileMap, preDiags := tsfghir.BuildProgramWithConfig(schema.Request{
		RootFile: vpath,
		Files:    hirFiles,
	}, cfg)
	sf := tsfghir.LookupFileMap(fileMap, vpath)
	resolvedPath := vpath
	if sf != nil {
		resolvedPath = sf.FileName()
	}

	if includeIdentForRefs == "" && prog != nil {
		w.mu.Lock()
		if w.generation == gen {
			w.lastProg = &cachedDocProgram{
				generation: gen,
				targetPath: resolvedPath,
				prog:       prog,
				fileMap:    fileMap,
				hirFiles:   hirFiles,
				preDiags:   preDiags,
			}
		}
		w.mu.Unlock()
	}
	return prog, fileMap, hirFiles, preDiags, sf, resolvedPath
}

// AnalyzeDocument runs merged TS 7.0.2 + tsfg diagnostics and hot-reload ABI signature diffing for uri.
func (w *Workspace) AnalyzeDocument(ctx context.Context, uri string, prevSignatures map[string]string) ([]Diagnostic, map[string]string, error) {
	prog, fileMap, hirFiles, preDiags, sf, targetFile := w.AcquireProgram(uri, "")
	if sf == nil {
		if len(preDiags) > 0 {
			var out []Diagnostic
			for _, pd := range preDiags {
				out = append(out, Diagnostic{
					Code: pd.Code, RuleID: pd.RuleID, Message: pd.Message, Range: lspRangeFromSpan(pd.Span), Severity: 1, Source: "tsfg-lsp",
				})
			}
			w.StoreDocAnalysis(uri, out, nil)
			return out, nil, nil
		}
		return nil, nil, nil
	}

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
		if pd.Span.File != "" && !tsfghir.SameVirtualPath(tsfghir.NormalizeVirtualPath(pd.Span.File), sf.FileName()) {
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
	hirRes := tsfghir.NewLspResolver(ctx, prog, fileMap, check, hirFiles, targetFile, false)
	sigs, hrWarnings := lspCollectHotReloadSignatures(hirRes, check, sf, prog.GetSyntacticDiagnostics(ctx, sf), anySyntaxBroken, prevSignatures, hirResp.Program)
	for _, hw := range hrWarnings {
		addDiag(hw)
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
	w.StoreDocAnalysis(uri, diags, sigs)
	return diags, sigs, nil
}
