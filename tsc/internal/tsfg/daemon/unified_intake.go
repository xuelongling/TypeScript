// SPDX-License-Identifier: Apache-2.0
// Single-pass module-graph discovery + cached HIR compilation over disk root, dirty overlays, and .tpkg .d.ts headers.
package daemon

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/parser"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tspath"
)

// OverlayInput supplies an unsaved/dirty file buffer (or in-memory deletion tombstone) for a compile request.
type OverlayInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Deleted bool   `json:"deleted,omitempty"`
}

// PackageDtsInput injects a precompiled .tpkg declaration header into the virtual program namespace.
type PackageDtsInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// CompileRequest is the UTF-8 JSON payload for TSFGIPC1 OpCompileHirBin (1) and OpCompileHirJson (2).
type CompileRequest struct {
	ProjectRoot    string             `json:"projectRoot,omitempty"`
	RootFile       string             `json:"rootFile"`
	Target         string             `json:"target,omitempty"`
	Overlays       []OverlayInput     `json:"overlays,omitempty"`
	PackageDts     []PackageDtsInput  `json:"packageDts,omitempty"`
	PackageSources []PackageDtsInput  `json:"packageSources,omitempty"`
	Files          []schema.InputFile `json:"files,omitempty"`
}

// TimingsMs captures stage durations in milliseconds when FlagEmitTimings is set.
type TimingsMs struct {
	Intake  float64 `json:"intake"`
	Program float64 `json:"program"`
	Compile float64 `json:"compile"`
	Encode  float64 `json:"encode,omitempty"`
	Total   float64 `json:"total"`
}

// CompileResponse is the UTF-8 JSON payload returned by TSFGIPC1 OpCompileHirJson (2).
// It is a backwards-compatible superset of schema.Response.
type CompileResponse struct {
	Status          string              `json:"status"`
	Program         *schema.Program     `json:"program,omitempty"`
	Diagnostics     []schema.Diagnostic `json:"diagnostics,omitempty"`
	RootVirtualPath string              `json:"rootVirtualPath,omitempty"`
	ImportOrder     []string            `json:"importOrder,omitempty"`
	Files           []string            `json:"files,omitempty"`
	TimingsMs       *TimingsMs          `json:"timingsMs,omitempty"`
}

// InvalidateRequest is the UTF-8 JSON payload for TSFGIPC1 OpInvalidatePaths (3).
type InvalidateRequest struct {
	Paths    []string `json:"paths,omitempty"`
	ClearAll bool     `json:"clearAll,omitempty"`
}

// InvalidateResponse is the UTF-8 JSON payload returned by TSFGIPC1 OpInvalidatePaths (3).
type InvalidateResponse struct {
	Status      string `json:"status"`
	Invalidated int    `json:"invalidated"`
}

// PingResponse is the UTF-8 JSON payload returned by TSFGIPC1 OpPing (4).
type PingResponse struct {
	Status           string `json:"status"`
	Protocol         string `json:"protocol"`
	PID              int    `json:"pid"`
	CacheEntries     int    `json:"cacheEntries"`
	CacheWeightBytes int64  `json:"cacheWeightBytes"`
	CacheHits        int64  `json:"cacheHits"`
	CacheMisses      int64  `json:"cacheMisses"`
}

type intakeError struct {
	code    string
	ruleID  string
	phase   string
	message string
	file    string
}

func hasForbiddenJSExt(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".js", ".mjs", ".cjs", ".jsx":
		return true
	}
	return false
}

// Engine holds persistent cross-request incremental frontend caches for the native daemon.
type Engine struct {
	ParseCache *cache.ParseCache
	DiskCache  *cache.DiskStatCache
}

// NewEngine creates an Engine backed by the process-level ParseCache and a fresh DiskStatCache.
func NewEngine() *Engine {
	return &Engine{
		ParseCache: cache.DefaultParseCache(),
		DiskCache:  cache.NewDiskStatCache(),
	}
}

// NewIsolatedEngine creates an Engine with its own isolated ParseCache and DiskStatCache (useful for tests).
func NewIsolatedEngine(maxFiles int, maxWeightBytes int64) *Engine {
	return &Engine{
		ParseCache: cache.NewParseCache(maxFiles, maxWeightBytes),
		DiskCache:  cache.NewDiskStatCache(),
	}
}

// Invalidate evicts cached disk stats and parsed ASTs for the requested paths (or everything when clearAll is true).
func (e *Engine) Invalidate(req InvalidateRequest) int {
	if req.ClearAll {
		prev := 0
		if e.DiskCache != nil {
			prev += e.DiskCache.Stats().Entries
			e.DiskCache.Clear()
		}
		if e.ParseCache != nil {
			prev += e.ParseCache.Stats().Entries
			e.ParseCache.Clear()
		}
		return prev
	}
	total := 0
	if e.DiskCache != nil {
		total += e.DiskCache.Invalidate(req.Paths...)
	}
	if e.ParseCache != nil {
		for _, p := range req.Paths {
			total += e.ParseCache.InvalidatePath(p)
		}
	}
	return total
}

// CompileUnified performs single-pass module-graph discovery (over DiskCache + Overlays + PackageDts)
// and canonical HIR compilation in one invocation without spawning a separate module-graph pass.
func (e *Engine) CompileUnified(ctx context.Context, req CompileRequest, flags uint16) CompileResponse {
	tStart := time.Now()
	strictCold := flags&FlagStrictColdVerify != 0
	buildCfg := cache.ProgramBuildConfig{
		ParseCache:      e.ParseCache,
		UsePreludeCache: true,
		SingleThreaded:  false,
	}
	if strictCold {
		buildCfg = cache.ColdSingleThreadedConfig()
	}

	var (
		hirReq      schema.Request
		rootVPath   string
		importOrder []string
		fileList    []string
		intakeErr   *intakeError
	)

	if len(req.Files) > 0 && strings.TrimSpace(req.ProjectRoot) == "" && len(req.Overlays) == 0 {
		// Direct virtual-file mode (preserves compatibility with pure virtual inputs).
		allFiles := make([]schema.InputFile, 0, len(req.Files)+len(req.PackageDts)+len(req.PackageSources))
		seenPaths := make(map[string]bool, len(req.Files)+len(req.PackageDts)+len(req.PackageSources))
		for _, f := range req.Files {
			allFiles = append(allFiles, f)
			seenPaths[f.Path] = true
		}
		for _, pkg := range [][]PackageDtsInput{req.PackageDts, req.PackageSources} {
			for _, dts := range pkg {
				dp := strings.TrimSpace(dts.Path)
				if dp == "" || seenPaths[dp] {
					continue
				}
				seenPaths[dp] = true
				allFiles = append(allFiles, schema.InputFile{Path: dp, Content: dts.Content})
			}
		}
		hirReq = schema.Request{
			RootFile: req.RootFile,
			Target:   req.Target,
			Files:    allFiles,
		}
		rootVPath = req.RootFile
		for _, f := range allFiles {
			fileList = append(fileList, f.Path)
		}
	} else {
		hirReq, rootVPath, importOrder, fileList, intakeErr = e.discoverModuleGraph(req, strictCold)
		buildCfg.TrustInputSHA256 = !strictCold
	}
	tIntake := time.Now()

	if intakeErr != nil {
		resp := CompileResponse{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code:     intakeErr.code,
				RuleID:   intakeErr.ruleID,
				Phase:    intakeErr.phase,
				Severity: "error",
				Message:  intakeErr.message,
				Span:     schema.Span{File: intakeErr.file},
			}},
		}
		if flags&FlagEmitTimings != 0 {
			resp.TimingsMs = &TimingsMs{
				Intake: msSince(tStart, tIntake),
				Total:  msSince(tStart, tIntake),
			}
		}
		return resp
	}

	prog, fileMap, preDiags := hir.BuildProgramWithConfig(hirReq, buildCfg)
	tProgram := time.Now()

	var hirResp schema.Response
	if len(preDiags) > 0 {
		if len(preDiags) > hir.MaxDiagnostics {
			preDiags = preDiags[:hir.MaxDiagnostics]
		}
		hirResp = schema.Response{Status: "error", Diagnostics: preDiags}
	} else {
		hirResp = hir.CompileWithProgram(ctx, prog, fileMap, hirReq, false)
	}
	tCompile := time.Now()

	out := CompileResponse{
		Status:      hirResp.Status,
		Program:     hirResp.Program,
		Diagnostics: hirResp.Diagnostics,
	}
	if flags&FlagIncludeModuleGraph != 0 {
		out.RootVirtualPath = rootVPath
		out.ImportOrder = importOrder
		out.Files = fileList
	}
	if flags&FlagEmitTimings != 0 {
		out.TimingsMs = &TimingsMs{
			Intake:  msSince(tStart, tIntake),
			Program: msSince(tIntake, tProgram),
			Compile: msSince(tProgram, tCompile),
			Total:   msSince(tStart, tCompile),
		}
	}
	return out
}

func (e *Engine) discoverModuleGraph(req CompileRequest, strictCold bool) (schema.Request, string, []string, []string, *intakeError) {
	if strings.TrimSpace(req.RootFile) == "" {
		return schema.Request{}, "", nil, nil, &intakeError{
			code:    "r05-module-invalid-request",
			ruleID:  "r01-input-boundary",
			phase:   "input",
			message: "rootFile is required",
		}
	}
	rootAbs, err := filepath.Abs(req.RootFile)
	if err != nil {
		return schema.Request{}, "", nil, nil, &intakeError{
			code:    "r05-module-invalid-request",
			ruleID:  "r01-input-boundary",
			phase:   "input",
			message: fmt.Sprintf("cannot resolve rootFile '%s': %v", req.RootFile, err),
			file:    req.RootFile,
		}
	}
	if hasForbiddenJSExt(rootAbs) {
		return schema.Request{}, "", nil, nil, &intakeError{
			code:    "r01-forbid-js-file",
			ruleID:  "r01-forbid-js-file",
			phase:   "input",
			message: fmt.Sprintf("JS input file '%s' is forbidden in tsfg", req.RootFile),
			file:    req.RootFile,
		}
	}

	projRoot := req.ProjectRoot
	if strings.TrimSpace(projRoot) == "" {
		projRoot = filepath.Dir(rootAbs)
	}
	normRoot, err := filepath.Abs(projRoot)
	if err != nil {
		return schema.Request{}, "", nil, nil, &intakeError{
			code:    "r05-module-invalid-request",
			ruleID:  "r01-input-boundary",
			phase:   "input",
			message: fmt.Sprintf("cannot resolve projectRoot '%s': %v", projRoot, err),
		}
	}

	toVirtual := func(absPath string) (string, *intakeError) {
		rel, relErr := filepath.Rel(normRoot, absPath)
		if relErr != nil {
			return "", &intakeError{
				code:    "r05-module-escape",
				ruleID:  "r05-module-boundary",
				phase:   "module",
				message: fmt.Sprintf("imported module '%s' escapes project root '%s'", absPath, normRoot),
				file:    absPath,
			}
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".." || strings.HasPrefix(slashRel, "../") || filepath.IsAbs(rel) {
			return "", &intakeError{
				code:    "r05-module-escape",
				ruleID:  "r05-module-boundary",
				phase:   "module",
				message: fmt.Sprintf("imported module '%s' escapes project root '%s'", absPath, normRoot),
				file:    absPath,
			}
		}
		return "/src/" + slashRel, nil
	}

	diskCache := e.DiskCache
	if strictCold {
		diskCache = cache.NewDiskStatCache()
	}
	ofs := cache.NewOverlayFS(cache.OverlayFSOptions{
		DiskRoot:                  normRoot,
		VirtualMount:              "/src",
		UseCaseSensitiveFileNames: true,
		StripBOM:                  true,
		DiskCache:                 diskCache,
	})

	// Apply caller overlays into the request-scoped OverlayFS.
	for _, ov := range req.Overlays {
		ovPath := strings.TrimSpace(ov.Path)
		if ovPath == "" {
			continue
		}
		slashP := strings.ReplaceAll(ovPath, "\\", "/")
		vpath := slashP
		if !strings.HasPrefix(slashP, "/src/") && !strings.HasPrefix(slashP, "/__tpkg__/") && !strings.HasPrefix(slashP, "/node_modules/") {
			var absOv string
			if filepath.IsAbs(ovPath) || prelude.IsWindowsDrivePath(slashP) {
				absOv, _ = filepath.Abs(ovPath)
			} else {
				absOv = filepath.Join(normRoot, filepath.FromSlash(slashP))
			}
			if vp, vErr := toVirtual(absOv); vErr == nil {
				vpath = vp
			}
		}
		if ov.Deleted {
			ofs.MarkDeleted(vpath)
		} else {
			ofs.SetOverlay(vpath, ov.Content, 1)
		}
	}

	resolveImport := func(fromAbs, spec string) (string, *intakeError) {
		if hasForbiddenJSExt(spec) {
			return "", &intakeError{
				code:    "r01-forbid-js-import",
				ruleID:  "r01-forbid-js-import",
				phase:   "module",
				message: fmt.Sprintf("JS module import '%s' is forbidden in tsfg", spec),
				file:    fromAbs,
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
			absCand, absErr := filepath.Abs(cand)
			if absErr != nil {
				absCand = cand
			}
			if vcand, vErr := toVirtual(absCand); vErr == nil {
				if ofs.FileExists(vcand) {
					return absCand, nil
				}
			} else if info, statErr := os.Stat(absCand); statErr == nil && !info.IsDir() {
				// Preserve exact r05-module-escape diagnosis when an existing file lies outside projectRoot.
				return absCand, nil
			}
		}
		return "", &intakeError{
			code:    "r05-module-not-found",
			ruleID:  "r05-module-resolution",
			phase:   "module",
			message: fmt.Sprintf("cannot resolve import '%s' from '%s'", spec, fromAbs),
			file:    fromAbs,
		}
	}

	visited := map[string]bool{}
	var hirFiles []schema.InputFile
	var importOrder []string
	var fileList []string

	var visit func(absPath string) *intakeError
	visit = func(absPath string) *intakeError {
		resolved, absErr := filepath.Abs(absPath)
		if absErr != nil {
			return &intakeError{
				code:    "r05-module-not-found",
				ruleID:  "r05-module-resolution",
				phase:   "module",
				message: fmt.Sprintf("cannot resolve module path '%s': %v", absPath, absErr),
				file:    absPath,
			}
		}
		vpath, vErr := toVirtual(resolved)
		if vErr != nil {
			return vErr
		}
		if visited[vpath] {
			return nil
		}
		content, hash, ok := ofs.ReadFileWithHash(vpath)
		if !ok {
			return &intakeError{
				code:    "r05-module-not-found",
				ruleID:  "r05-module-resolution",
				phase:   "module",
				message: fmt.Sprintf("cannot read module '%s'", resolved),
				file:    resolved,
			}
		}
		visited[vpath] = true
		hirFiles = append(hirFiles, schema.InputFile{
			Path:    vpath,
			Content: content,
			SHA256:  "sha256:" + hex.EncodeToString(hash[:]),
		})
		fileList = append(fileList, vpath)

		parseOpts := ast.SourceFileParseOptions{
			FileName: vpath,
			Path:     tspath.Path(vpath),
		}
		var sf *ast.SourceFile
		if !strictCold && e.ParseCache != nil {
			sf = e.ParseCache.GetOrParse(parseOpts, content, hash, core.ScriptTargetESNext, core.ScriptKindTS)
		} else {
			sf = parser.ParseSourceFile(parseOpts, content, core.ScriptKindTS)
		}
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

	if err := visit(rootAbs); err != nil {
		return schema.Request{}, "", nil, nil, err
	}

	// Attach precompiled .tpkg declaration headers and real .ts package modules into the virtual program.
	seenPkg := make(map[string]bool, len(req.PackageDts)+len(req.PackageSources))
	for _, pkgList := range [][]PackageDtsInput{req.PackageDts, req.PackageSources} {
		for _, dts := range pkgList {
			dp := strings.TrimSpace(dts.Path)
			if dp == "" || seenPkg[dp] {
				continue
			}
			seenPkg[dp] = true
			hirFiles = append(hirFiles, schema.InputFile{
				Path:    dp,
				Content: dts.Content,
			})
			fileList = append(fileList, dp)
		}
	}

	rootVPath, _ := toVirtual(rootAbs)
	return schema.Request{
		RootFile: rootVPath,
		Target:   req.Target,
		Files:    hirFiles,
	}, rootVPath, importOrder, fileList, nil
}

func msSince(start, end time.Time) float64 {
	return float64(end.Sub(start).Microseconds()) / 1000.0
}
