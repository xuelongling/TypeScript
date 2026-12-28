// SPDX-License-Identifier: Apache-2.0
// Compiler session state, virtual filesystem program construction, and HIR v1 entrypoint.
package hir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/tsfg/borrow"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
	"github.com/microsoft/typescript-go/internal/tsoptions"
	"github.com/microsoft/typescript-go/internal/tspath"
	"github.com/microsoft/typescript-go/internal/vfs/vfstest"
)

const (
	tsfgMaxGenericDepth    = 32
	tsfgMaxSpecializations = 512
	tsfgMaxGenericTypeLen  = 512
	tsfgMaxHirRequestBytes = 32 * 1024 * 1024
)

type hirLocalBinding struct {
	name     string
	typ      string
	narrowed string
	mutable  bool
	captured bool
	envSlot  int
	depth    int // lexical scope depth for closures
}

type pendingHoistedFn struct {
	stmt     *ast.Node
	name     string
	sym      *ast.Symbol
	bind     *hirLocalBinding
	scope    *hirScope
	preScope *hirScope
	lowered  bool
	lowering bool
	clExpr   *schema.Expr
}

type hirScope struct {
	parent   *hirScope
	fn       *hirFnBuild
	bindings map[*ast.Symbol]*hirLocalBinding
	byName   map[string]*hirLocalBinding
	isLoop   bool
	loopEnv  bool
}

type typeNodeBinding struct {
	node  *ast.Node
	subst map[string]string
	lit   map[string][]string
	nodes map[string]typeNodeBinding
}

type hirFnBuild struct {
	fn              *schema.Function
	parent          *hirFnBuild
	file            *ast.SourceFile
	ownerClass      string
	typeSubst       map[string]string
	checkerSubst    map[*checker.Type]*checker.Type
	envSlots        []schema.Capture
	envBySym        map[*ast.Symbol]int
	captures        []schema.Capture
	capBySym        map[*ast.Symbol]schema.Capture
	closureSeq      int
	tempSeq         int
	tempDecls       []schema.Stmt
	inlineStmtBuf   *[]schema.Stmt
	scratchRetStack []*scratchReturnCtx
	scratchScopeSeq int
	usingFrames     []usingFrame
	effects         map[string]bool
	directCalls     map[string]bool
}

type hirCompiler struct {
	ctx     context.Context
	req     schema.Request
	program *compiler.Program
	check   *checker.Checker
	target  string

	userFiles     []*ast.SourceFile
	allNonPrelude []*ast.SourceFile // includes user .d.ts files for prohibition validation
	fileByPath    map[string]*ast.SourceFile

	diags                  []schema.Diagnostic
	rootDiags              []schema.Diagnostic
	otherDiags             []schema.Diagnostic
	rootPath               string
	continueForLsp         bool
	rootUpstreamDiagCount  int
	otherUpstreamDiagCount int
	speculativeDepth       int
	speculativeErrors      int
	speculativeDiags       []schema.Diagnostic

	// Symbol -> lowered IDs & declarations
	typeAliases      map[*ast.Symbol]*ast.Node
	enumDecls        map[*ast.Symbol]*ast.Node
	classDecls       map[*ast.Symbol]*ast.Node
	ifaceDecls       map[*ast.Symbol]*ast.Node
	ifaceMergedDecls map[*ast.Symbol][]*ast.Node
	funcDecls        map[*ast.Symbol]*ast.Node
	ambientFuncDecls map[*ast.Symbol]*ast.Node
	globalDecls      map[*ast.Symbol]*schema.Global
	globalByID       map[string]*schema.Global

	// Anonymous `export default function/class` and `export default <expr>` lookup by AST node
	anonClassByNode    map[*ast.Node]*schema.TypeDecl
	anonFnByNode       map[*ast.Node]*schema.Function
	exportAssignByNode map[*ast.Node]*schema.Global

	// On-demand lowering lookup for unannotated forward-called functions/methods/globals/nested-fns
	fnDeclByID             map[string]*ast.Node
	methodDeclByID         map[string]*ast.Node
	globalDeclByID         map[string]*ast.Node
	activeScope            *hirScope
	loweringFn             map[string]bool
	preInferredRet         map[string]string
	widenedPreInfer        map[string]bool
	inferringGlobal        map[string]bool
	populatingType         map[string]bool
	populatedType          map[string]bool
	circularClassDecls     map[*ast.Node]bool
	fnHeaderDone           map[string]bool
	lspInferringNodes      map[*ast.Node]bool
	lspIncompleteTemplates map[string]bool
	lspActiveTemplates     map[string]bool
	lspHitActiveTemplate   int
	lspQueryActive         bool
	lspEffectsReady        bool
	inferringPreScan       bool
	fnExprBySym            map[*ast.Symbol]*schema.Function
	pendingNestedFns       map[*ast.Symbol]*pendingHoistedFn

	// Symbol-keyed pre-scan of all captured bindings, captured `this` methods, env-needing fns, & loop fresh-env markers
	capturedSyms    map[*ast.Symbol]bool
	capturedDecls   map[*ast.Node]bool
	thisCapturedFns map[*ast.Node]bool
	fnNeedsEnv      map[*ast.Node]bool
	loopFreshEnvs   map[*ast.Node]bool

	// Lowered tables
	types                  []*schema.TypeDecl
	typeByID               map[string]*schema.TypeDecl
	typeBySym              map[*ast.Symbol]*schema.TypeDecl
	structLits             map[string]*schema.TypeDecl
	readonlyViewBase       map[string]string
	readonlyGuardedMembers map[string]map[string]bool
	pendingMappedTypes     map[string][]*pendingMappedType
	nextTypeID             int

	globals           []*schema.Global
	functions         []*schema.Function
	fnByID            map[string]*schema.Function
	fnBySym           map[*ast.Symbol]*schema.Function
	staticGetterBySym map[*ast.Symbol]*schema.Function
	staticSetterBySym map[*ast.Symbol]*schema.Function
	fnBuilds          map[string]*hirFnBuild
	modules           []*schema.Module
	moduleByPth       map[string]*schema.Module

	// Generic monomorphization caches & per-class type parameter substitutions
	monoFnCache                map[string]string // key -> functionId
	monoClassCache             map[string]string // key -> classId
	monoIfaceCache             map[string]string // key -> ifaceId
	classDeclByTypeID          map[string]*ast.Node
	classTypeSubst             map[string]map[string]string
	classCheckSubst            map[string]map[*checker.Type]*checker.Type
	fnTypeSubst                map[string]map[string]string
	fnCheckSubst               map[string]map[*checker.Type]*checker.Type
	symbolicDeclByBase         map[string]*ast.Node
	unannotatedFnIDs           map[string]bool
	pendingMonoClasses         []pendingMonoClass
	monoVirtualGenericSpecs    []monoVirtualGenericSpec
	monoVirtualSpecSeen        map[string]bool
	monoVirtualOverrideChecked map[string]bool
	checkerTypeActive          map[*checker.Type]bool
	syntaxBrokenFiles          map[string]bool
	synDiagsByFile             map[string][]*ast.Diagnostic
	activeTypeSubst            map[string]string
	activeLitSubst             map[string][]string
	activeTypeNodeSubst        map[string]typeNodeBinding
	activeTupleOptSubst        map[string][]bool
	activeTupleOptUnion        map[string][]tupleOptEntry
	activeFnOptParamSubst      map[string][]bool
	activeCheckFnOptMask       []bool
	classLitSubst              map[string]map[string][]string
	fnLitSubst                 map[string]map[string][]string
	typeFieldLiterals          map[string]map[string]map[string]bool
	typeFieldHasNonLit         map[string]map[string]bool
	aliasCache                 map[string]string
	aliasActive                map[string]string
	aliasActiveHit             map[string]bool
	aliasSymActiveCount        map[*ast.Symbol]int
	recursiveAliasMemo         map[*ast.Symbol]bool
	typeResolveDepth           int
	typeResolveSteps           int
	typeBudgetReported         bool
	synthInferDepth            int
	structLitOpenVal           map[string]string
	monoDepth                  int
	monoCount                  int
	anonSeq                    int
	compatChecker              *compat.Checker
	borrowChecker              *borrow.Checker
}

type tupleOptEntry struct {
	armType string
	mask    []bool
}

type pendingMappedType struct {
	td            *schema.TypeDecl
	baseID        string
	targetT       string
	mt            *ast.MappedTypeNode
	subst         map[string]string
	litSubst      map[string][]string
	tupleOptSubst map[string][]bool
	tupleOptUnion map[string][]tupleOptEntry
	depth         int
}

func (c *hirCompiler) isTypeActivelyPopulating(t string) (string, bool) {
	if t == "" {
		return "", false
	}
	for _, arm := range types.SplitUnionTopLevel(t) {
		if c.populatingType[arm] {
			return arm, true
		}
		if baseID := c.readonlyViewBase[arm]; baseID != "" && c.populatingType[baseID] {
			return baseID, true
		}
	}
	return "", false
}

func (c *hirCompiler) flushPendingMappedTypes(baseID string) {
	if baseID == "" {
		return
	}
	for {
		pending := c.pendingMappedTypes[baseID]
		if len(pending) == 0 {
			return
		}
		delete(c.pendingMappedTypes, baseID)
		for _, pm := range pending {
			c.populateMappedTypeDecl(pm.td, pm.targetT, pm.mt, pm.subst, pm.litSubst, pm.tupleOptSubst, pm.tupleOptUnion, pm.depth)
		}
	}
}

type monoVirtualGenericSpec struct {
	baseTD     *schema.TypeDecl
	methodName string
	specMName  string
	baseFnID   string
	paramTypes []string
	returnType string
	vtableSlot int
	strArgs    []string
	chSubst    map[*checker.Type]*checker.Type
}

type pendingMonoClass struct {
	sf       *ast.SourceFile
	decl     *ast.Node
	td       *schema.TypeDecl
	subst    map[string]string
	chkSubst map[*checker.Type]*checker.Type
}

func sha256Prefixed(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func sanitizeHirIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" {
		return "T"
	}
	return res
}

func isAsciiDrivePrefix(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func isTsfgSourcePath(p string) bool {
	base := strings.ToLower(path.Base(p))
	return strings.HasSuffix(base, ".ts") && base != ".ts" && base != ".d.ts"
}

func normalizeVirtualPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if prelude.IsWindowsDrivePath(p) {
		n := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(p))
		if len(n) >= 2 {
			n = strings.ToUpper(n[:1]) + n[1:]
		}
		return n
	}
	if strings.HasPrefix(p, "//") {
		return tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(p))
	}
	if !strings.HasPrefix(p, "/") {
		p = "/src/" + strings.TrimPrefix(p, "./")
	}
	return path.Clean(p)
}

func lookupFileMap(fileMap map[string]*ast.SourceFile, p string) *ast.SourceFile {
	if sf := fileMap[p]; sf != nil {
		return sf
	}
	if prelude.IsWindowsDrivePath(p) {
		for k, sf := range fileMap {
			if strings.EqualFold(k, p) {
				return sf
			}
		}
	}
	return nil
}

func sameVirtualPath(a, b string) bool {
	if a == b {
		return true
	}
	if prelude.IsWindowsDrivePath(a) && prelude.IsWindowsDrivePath(b) {
		return strings.EqualFold(a, b)
	}
	return false
}

func stripUtf8Bom(s string) string {
	return strings.TrimPrefix(s, "\uFEFF")
}

func writeHirResp(output io.Writer, resp schema.Response) error {
	encoded, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("tsfg-hir-v1: failed to encode response: %w", err)
	}
	encoded = append(encoded, '\n')
	_, err = output.Write(encoded)
	return err
}

func runTsfgHirV1(ctx context.Context, input io.Reader, output io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(input, tsfgMaxHirRequestBytes+1))
	if err != nil {
		return writeHirResp(output, schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("failed to read stdin: %v", err),
			}},
		})
	}
	if len(raw) > tsfgMaxHirRequestBytes {
		return writeHirResp(output, schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfgMaxHirRequestBytes),
			}},
		})
	}
	var req schema.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return writeHirResp(output, schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("invalid JSON request: %v", err),
			}},
		})
	}
	resp := compileTsfgHirV1(ctx, req)
	return writeHirResp(output, resp)
}

func isInvalidVirtualFilePath(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed != raw || strings.ContainsRune(trimmed, 0) {
		return true
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if norm == "." || norm == ".." || norm == "/" || strings.HasPrefix(norm, "//") ||
		strings.HasSuffix(norm, "/") || strings.HasSuffix(norm, "/.") || strings.HasSuffix(norm, "/..") {
		return true
	}
	if isAsciiDrivePrefix(norm) {
		if len(norm) <= 3 || norm[2] != '/' {
			return true
		}
	}
	return false
}

func isInvalidNormalizedVfsPath(p string) bool {
	if p == "" || p == "/" || p == "." || p == ".." || strings.HasPrefix(p, "//") || strings.HasSuffix(p, "/") || strings.ContainsRune(p, 0) {
		return true
	}
	if isAsciiDrivePrefix(p) && (len(p) <= 3 || p[2] != '/') {
		return true
	}
	base := path.Base(p)
	if base == "" || base == "/" || base == "." || base == ".." {
		return true
	}
	if isAsciiDrivePrefix(base) {
		return true
	}
	return false
}

func parsePrefixedSHA256(s string) ([32]byte, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "sha256:")
	if len(s) != 64 {
		return [32]byte{}, false
	}
	decoded, err := hex.DecodeString(s)
	if err != nil || len(decoded) != 32 {
		return [32]byte{}, false
	}
	var out [32]byte
	copy(out[:], decoded)
	return out, true
}

func buildTsfgProgram(req schema.Request) (*compiler.Program, map[string]*ast.SourceFile, []schema.Diagnostic) {
	return buildTsfgProgramWithConfig(req, cache.DefaultWarmConfig())
}

func buildTsfgProgramWithConfig(req schema.Request, cfg cache.ProgramBuildConfig) (*compiler.Program, map[string]*ast.SourceFile, []schema.Diagnostic) {
	var preDiags []schema.Diagnostic
	winDrive := ""
	if !isInvalidVirtualFilePath(req.RootFile) {
		if rn := normalizeVirtualPath(req.RootFile); prelude.IsWindowsDrivePath(rn) {
			winDrive = rn[:2]
		}
	}
	for _, f := range req.Files {
		if !isJsFilePath(f.Path) && !isInvalidVirtualFilePath(f.Path) {
			if np := normalizeVirtualPath(f.Path); prelude.IsWindowsDrivePath(np) && winDrive == "" {
				winDrive = np[:2]
			}
		}
	}
	preludePath := prelude.Path
	hostRoot := "/src"
	if winDrive != "" {
		preludePath = winDrive + prelude.Path
		hostRoot = winDrive + "/"
	}
	contents := map[string]string{
		preludePath: prelude.Dts,
	}
	fileNames := []string{preludePath}
	seenKey := func(p string) string {
		if winDrive != "" {
			return strings.ToLower(p)
		}
		return p
	}
	seen := map[string]bool{seenKey(preludePath): true}
	vfsAlias := map[string]string{}

	type validVfsEntry struct {
		rawPath string
		np      string
		vfsPath string
		sk      string
		content string
		hash    [32]byte
		hasHash bool
	}
	var candidates []validVfsEntry

	for _, f := range req.Files {
		if isInvalidVirtualFilePath(f.Path) {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid virtual file path '%s'", f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		if isJsFilePath(f.Path) {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-forbid-js-file",
				RuleID:   "r01-forbid-js-file",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("JS input file '%s' is forbidden in tsfg", f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		np := normalizeVirtualPath(f.Path)
		if isInvalidNormalizedVfsPath(np) {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid normalized file path '%s' (from '%s')", np, f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		if !isTsfgSourcePath(np) {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("unsupported input file extension '%s'; only '.ts' and '.d.ts' files are supported", f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		if prelude.IsPath(np) {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-reserved-path",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("input path '%s' collides with reserved tsfg prelude path '%s'", f.Path, prelude.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		vfsPath := np
		if winDrive != "" && !prelude.IsWindowsDrivePath(vfsPath) {
			// Ensure vfstest.FromMap never receives mixed POSIX and Windows paths.
			vfsPath = tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(winDrive + "/" + strings.TrimPrefix(vfsPath, "/")))
		}
		// Canonicalize mixed/uppercase `.TS`/`.D.TS` suffixes to lowercase so TypeScript's
		// case-sensitive POSIX VFS loads them consistently with Windows paths.
		lowerVfs := strings.ToLower(vfsPath)
		if strings.HasSuffix(lowerVfs, ".d.ts") && !strings.HasSuffix(vfsPath, ".d.ts") {
			vfsPath = vfsPath[:len(vfsPath)-5] + ".d.ts"
		} else if strings.HasSuffix(lowerVfs, ".ts") && !strings.HasSuffix(vfsPath, ".ts") {
			vfsPath = vfsPath[:len(vfsPath)-3] + ".ts"
		}
		if vfsPath != np {
			vfsAlias[np] = vfsPath
		}
		if isInvalidNormalizedVfsPath(vfsPath) || !tspath.IsRootedDiskPath(vfsPath) || tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(vfsPath)) != vfsPath {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid virtual VFS path '%s' (from '%s')", vfsPath, f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		sk := seenKey(vfsPath)
		if seen[sk] {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-duplicate-file",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("duplicate normalized input path '%s' (from '%s')", np, f.Path),
				Span:     schema.Span{File: f.Path},
			})
			continue
		}
		seen[sk] = true
		stripped := stripUtf8Bom(f.Content)
		var parsedHash [32]byte
		var hasHash bool
		if cfg.TrustInputSHA256 {
			parsedHash, hasHash = parsePrefixedSHA256(f.SHA256)
			if hasHash && stripped != f.Content {
				hasHash = false
			}
		}
		candidates = append(candidates, validVfsEntry{
			rawPath: f.Path,
			np:      np,
			vfsPath: vfsPath,
			sk:      sk,
			content: stripped,
			hash:    parsedHash,
			hasHash: hasHash,
		})
	}

	// Collect all ancestor directory prefixes of every valid file (including prelude) to reject
	// file-vs-directory collisions deterministically before vfstest.FromMap can panic.
	ancestorDirs := map[string]bool{}
	recordAncestors := func(p string) {
		cur := p
		for {
			dir := path.Dir(cur)
			if dir == "" || dir == cur || dir == "/" || dir == "." || (prelude.IsWindowsDrivePath(dir) && len(dir) <= 3) {
				break
			}
			ancestorDirs[seenKey(dir)] = true
			cur = dir
		}
	}
	recordAncestors(preludePath)
	for _, ent := range candidates {
		recordAncestors(ent.vfsPath)
	}
	for _, ent := range candidates {
		if ancestorDirs[ent.sk] {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("input path '%s' collides with a directory prefix of another file", ent.rawPath),
				Span:     schema.Span{File: ent.rawPath},
			})
			continue
		}
		contents[ent.vfsPath] = ent.content
		fileNames = append(fileNames, ent.vfsPath)
	}
	slices.Sort(fileNames)

	// Windows drive paths use case-insensitive VFS matching (e.g. `E:/Work/App/lib.ts` vs `e:/work/app/lib.ts`).
	forceConsistentCasing := core.TSTrue
	if winDrive != "" {
		forceConsistentCasing = core.TSFalse
	}
	var host compiler.CompilerHost
	if cfg.UsePreludeCache || cfg.ParseCache != nil {
		ofs := cache.NewOverlayFS(cache.OverlayFSOptions{
			UseCaseSensitiveFileNames: winDrive == "",
			StripBOM:                  false,
		})
		ofs.SetOverlayWithHash(preludePath, prelude.Dts, cache.PreludeVersionHash(), 0)
		for _, ent := range candidates {
			if ancestorDirs[ent.sk] {
				continue
			}
			if ent.hasHash {
				ofs.SetOverlayWithHash(ent.vfsPath, ent.content, ent.hash, 0)
			} else {
				ofs.SetOverlay(ent.vfsPath, ent.content, 0)
			}
		}
		host = cache.NewCachingCompilerHost(hostRoot, ofs, cfg.ParseCache, cfg.UsePreludeCache, core.ScriptTargetESNext)
	} else {
		fs := vfstest.FromMap(contents, winDrive == "")
		host = compiler.NewCompilerHost(hostRoot, fs, hostRoot, nil, nil)
	}
	progOpts := compiler.ProgramOptions{
		OwnedSystemDeclarationPath: preludePath,
		Config: &tsoptions.ParsedCommandLine{
			ParsedConfig: &core.ParsedOptions{
				FileNames: fileNames,
				CompilerOptions: &core.CompilerOptions{
					NoLib:                            core.TSTrue,
					NoEmit:                           core.TSTrue,
					Strict:                           core.TSTrue,
					StrictNullChecks:                 core.TSTrue,
					NoImplicitAny:                    core.TSTrue,
					AllowJs:                          core.TSFalse,
					ForceConsistentCasingInFileNames: forceConsistentCasing,
					Target:                           core.ScriptTargetESNext,
					Module:                           core.ModuleKindESNext,
					ModuleResolution:                 core.ModuleResolutionKindBundler,
				},
			},
		},
		Host:           host,
		SingleThreaded: core.TSTrue,
	}
	userFileCount := len(fileNames) - 1
	if userFileCount < 0 {
		userFileCount = 0
	}
	cache.ConfigureProgramOptions(&progOpts, cfg, userFileCount)
	prog := compiler.NewProgram(progOpts)

	fileMap := map[string]*ast.SourceFile{}
	for _, sf := range prog.GetSourceFiles() {
		fileMap[sf.FileName()] = sf
	}
	for orig, vfsP := range vfsAlias {
		if sf := fileMap[vfsP]; sf != nil {
			fileMap[orig] = sf
		}
	}
	for _, ent := range candidates {
		if ancestorDirs[ent.sk] {
			continue
		}
		if lookupFileMap(fileMap, ent.vfsPath) == nil && lookupFileMap(fileMap, ent.np) == nil {
			preDiags = append(preDiags, schema.Diagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("failed to load input file '%s' into TypeScript program", ent.rawPath),
				Span:     schema.Span{File: ent.rawPath},
			})
		}
	}
	return prog, fileMap, preDiags
}

func isUnsupportedTargetTriple(target string) bool {
	if target == "" {
		return false
	}
	tl := strings.ToLower(target)
	if tl == "wasm32-web" || tl == "wasm32-unknown-emscripten" || tl == "webgpu" || tl == "wgsl" {
		return false
	}
	for _, abi32 := range []string{"arm64_32", "aarch64_32", "ilp32", "gnux32", "muslx32"} {
		if strings.Contains(tl, abi32) {
			return true
		}
	}
	tokens := strings.FieldsFunc(tl, func(r rune) bool { return r == '-' || r == '/' })
	for _, tok := range tokens {
		if tok == "x32" || strings.HasSuffix(tok, "x32") {
			return true
		}
	}
	for _, tok := range tokens {
		switch tok {
		case "x86_64", "amd64", "aarch64", "arm64", "riscv64", "wasm64", "ppc64", "ppc64le", "s390x", "loongarch64":
			return false
		}
	}
	return true
}

func compileTsfgHirV1(ctx context.Context, req schema.Request) schema.Response {
	return compileTsfgHirV1WithConfig(ctx, req, cache.DefaultWarmConfig())
}

func compileTsfgHirV1WithConfig(ctx context.Context, req schema.Request, cfg cache.ProgramBuildConfig) schema.Response {
	if isUnsupportedTargetTriple(req.Target) {
		return schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("unsupported target '%s'; tsfg requires a 64-bit target architecture (isize/usize are 64-bit)", req.Target),
			}},
		}
	}
	if len(req.Files) == 0 {
		return schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input", Phase: "input", Severity: "error",
				Message: "at least one TypeScript source file is required",
			}},
		}
	}

	prog, fileMap, preDiags := buildTsfgProgramWithConfig(req, cfg)
	if len(preDiags) > tsfgMaxDiagnostics {
		preDiags = preDiags[:tsfgMaxDiagnostics]
	}
	if len(preDiags) > 0 {
		return schema.Response{Status: "error", Diagnostics: preDiags}
	}
	return compileTsfgHirWithProgram(ctx, prog, fileMap, req, false)
}

// compileTsfgHirWithProgram runs AST prohibition validation, upstream TypeScript 7.0.2 checks,
// and canonical HIR lowering on an already-constructed Program. When continueForLsp is true,
// declaration-local R01/@value/kernel diagnostics are still collected even if another declaration
// has syntax/type/prohibition errors.
func newHirCompiler(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, req schema.Request, rootPath string, continueForLsp bool) *hirCompiler {
	target := req.Target
	if target == "" {
		target = "windows-x86_64-msvc"
	}
	c := &hirCompiler{
		ctx:                        ctx,
		req:                        req,
		program:                    prog,
		target:                     target,
		rootPath:                   rootPath,
		continueForLsp:             continueForLsp,
		fileByPath:                 fileMap,
		typeAliases:                map[*ast.Symbol]*ast.Node{},
		enumDecls:                  map[*ast.Symbol]*ast.Node{},
		classDecls:                 map[*ast.Symbol]*ast.Node{},
		ifaceDecls:                 map[*ast.Symbol]*ast.Node{},
		ifaceMergedDecls:           map[*ast.Symbol][]*ast.Node{},
		funcDecls:                  map[*ast.Symbol]*ast.Node{},
		ambientFuncDecls:           map[*ast.Symbol]*ast.Node{},
		globalDecls:                map[*ast.Symbol]*schema.Global{},
		globalByID:                 map[string]*schema.Global{},
		anonClassByNode:            map[*ast.Node]*schema.TypeDecl{},
		anonFnByNode:               map[*ast.Node]*schema.Function{},
		exportAssignByNode:         map[*ast.Node]*schema.Global{},
		fnDeclByID:                 map[string]*ast.Node{},
		methodDeclByID:             map[string]*ast.Node{},
		globalDeclByID:             map[string]*ast.Node{},
		loweringFn:                 map[string]bool{},
		preInferredRet:             map[string]string{},
		widenedPreInfer:            map[string]bool{},
		inferringGlobal:            map[string]bool{},
		populatingType:             map[string]bool{},
		populatedType:              map[string]bool{},
		circularClassDecls:         map[*ast.Node]bool{},
		fnHeaderDone:               map[string]bool{},
		fnExprBySym:                map[*ast.Symbol]*schema.Function{},
		pendingNestedFns:           map[*ast.Symbol]*pendingHoistedFn{},
		capturedSyms:               map[*ast.Symbol]bool{},
		capturedDecls:              map[*ast.Node]bool{},
		thisCapturedFns:            map[*ast.Node]bool{},
		fnNeedsEnv:                 map[*ast.Node]bool{},
		loopFreshEnvs:              map[*ast.Node]bool{},
		typeByID:                   map[string]*schema.TypeDecl{},
		typeBySym:                  map[*ast.Symbol]*schema.TypeDecl{},
		structLits:                 map[string]*schema.TypeDecl{},
		readonlyViewBase:           map[string]string{},
		readonlyGuardedMembers:     map[string]map[string]bool{},
		pendingMappedTypes:         map[string][]*pendingMappedType{},
		nextTypeID:                 100,
		fnByID:                     map[string]*schema.Function{},
		fnBySym:                    map[*ast.Symbol]*schema.Function{},
		staticGetterBySym:          map[*ast.Symbol]*schema.Function{},
		staticSetterBySym:          map[*ast.Symbol]*schema.Function{},
		fnBuilds:                   map[string]*hirFnBuild{},
		moduleByPth:                map[string]*schema.Module{},
		monoFnCache:                map[string]string{},
		monoClassCache:             map[string]string{},
		monoIfaceCache:             map[string]string{},
		classDeclByTypeID:          map[string]*ast.Node{},
		classTypeSubst:             map[string]map[string]string{},
		classCheckSubst:            map[string]map[*checker.Type]*checker.Type{},
		fnTypeSubst:                map[string]map[string]string{},
		fnCheckSubst:               map[string]map[*checker.Type]*checker.Type{},
		symbolicDeclByBase:         map[string]*ast.Node{},
		unannotatedFnIDs:           map[string]bool{},
		monoVirtualSpecSeen:        map[string]bool{},
		monoVirtualOverrideChecked: map[string]bool{},
		checkerTypeActive:          map[*checker.Type]bool{},
		syntaxBrokenFiles:          map[string]bool{},
		synDiagsByFile:             map[string][]*ast.Diagnostic{},
		classLitSubst:              map[string]map[string][]string{},
		fnLitSubst:                 map[string]map[string][]string{},
		typeFieldLiterals:          map[string]map[string]map[string]bool{},
		typeFieldHasNonLit:         map[string]map[string]bool{},
		aliasCache:                 map[string]string{},
		aliasActive:                map[string]string{},
		aliasActiveHit:             map[string]bool{},
		aliasSymActiveCount:        map[*ast.Symbol]int{},
		recursiveAliasMemo:         map[*ast.Symbol]bool{},
		structLitOpenVal:           map[string]string{},
	}
	c.initSubCheckers()
	// Collect user source files (and all non-prelude files including user .d.ts for prohibition checks) in deterministic order.
	for _, f := range req.Files {
		np := normalizeVirtualPath(f.Path)
		sf := lookupFileMap(fileMap, np)
		if sf == nil || prelude.IsPath(np) {
			continue
		}
		c.allNonPrelude = append(c.allNonPrelude, sf)
		if strings.HasSuffix(strings.ToLower(np), ".d.ts") {
			continue
		}
		c.userFiles = append(c.userFiles, sf)
	}
	sort.Slice(c.allNonPrelude, func(i, j int) bool {
		return c.allNonPrelude[i].FileName() < c.allNonPrelude[j].FileName()
	})
	sort.Slice(c.userFiles, func(i, j int) bool {
		return c.userFiles[i].FileName() < c.userFiles[j].FileName()
	})
	return c
}

func compileTsfgHirWithProgram(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, req schema.Request, continueForLsp bool) schema.Response {
	rootPath := normalizeVirtualPath(req.RootFile)
	if req.RootFile == "" && len(req.Files) > 0 {
		rootPath = normalizeVirtualPath(req.Files[0].Path)
	}
	rootFile := lookupFileMap(fileMap, rootPath)
	if rootFile == nil {
		return schema.Response{
			Status: "error",
			Diagnostics: []schema.Diagnostic{{
				Code: "r01-d-input", RuleID: "r01-input", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("root file '%s' not found in input files", rootPath),
			}},
		}
	}
	rootPath = rootFile.FileName()

	c := newHirCompiler(ctx, prog, fileMap, req, rootPath, continueForLsp)

	// Collect diagnostics for rootFile FIRST so large error bursts in earlier-alphabetical
	// dependencies never starve or drop diagnostics in the active/root file.
	orderedNonPrelude := make([]*ast.SourceFile, 0, len(c.allNonPrelude))
	if rootFile != nil {
		orderedNonPrelude = append(orderedNonPrelude, rootFile)
	}
	for _, sf := range c.allNonPrelude {
		if sf != rootFile {
			orderedNonPrelude = append(orderedNonPrelude, sf)
		}
	}

	// 1. Run AST-based static-subset prohibition validation on ALL non-prelude files (including user .d.ts),
	// fanning out across bounded workers while merging diagnostics in exact orderedNonPrelude order.
	prohibByFile := cache.CollectPerFileParallel(orderedNonPrelude, prog.SingleThreaded(), 0, validateTsfgProhibitedAST)
	for _, ds := range prohibByFile {
		for _, d := range ds {
			c.appendDiag(d)
		}
	}

	// 2. Collect official TypeScript 7.0.2 syntactic & semantic diagnostics BEFORE acquiring the exclusive checker lock.
	syntaxBrokenFiles := map[string]bool{}
	tooComplexFiles := map[string]bool{}
	for _, sf := range orderedNonPrelude {
		synDs := prog.GetSyntacticDiagnostics(ctx, sf)
		if len(synDs) > 0 {
			syntaxBrokenFiles[sf.FileName()] = true
			c.synDiagsByFile[sf.FileName()] = synDs
			for _, d := range synDs {
				c.addUpstreamDiag(d, "syntax")
			}
		}
	}
	rootSyntaxBroken := syntaxBrokenFiles[rootPath]
	if !rootSyntaxBroken {
		cleanFiles := make([]*ast.SourceFile, 0, len(orderedNonPrelude))
		for _, sf := range orderedNonPrelude {
			if !syntaxBrokenFiles[sf.FileName()] {
				cleanFiles = append(cleanFiles, sf)
			}
		}
		semByFile := cache.CollectSemanticDiagnosticsParallel(ctx, prog, cleanFiles)
		for idx, sf := range cleanFiles {
			for _, d := range semByFile[idx] {
				// Treat TS2589 (excessively deep type instantiation) and TS2590 (union too complex)
				// as fatal to HIR lowering even in LSP mode so exponential type DAGs never hang diagnostics.
				if d.Code() == 2589 || d.Code() == 2590 {
					tooComplexFiles[sf.FileName()] = true
					syntaxBrokenFiles[sf.FileName()] = true
					if sf.FileName() == rootPath {
						rootSyntaxBroken = true
					}
				}
				if d.Code() == 1101 || d.Code() == 2410 || d.Code() == 2712 {
					continue
				}
				if (d.Code() == 2304 || d.Code() == 2307 || d.Code() == 2349 || d.Code() == 2583 || d.Code() == 2585 || d.Code() == 2693) &&
					isSupersededProhibitedOrStdlibDiag(ctx, prog, sf, d) {
					continue
				}
				if (d.Code() == 2339 || d.Code() == 2349 || d.Code() == 2721 || d.Code() == 2722) && isNullNarrowedOptionalChainDiag(ctx, prog, sf, d) {
					continue
				}
				c.addUpstreamDiag(d, "types")
			}
		}
	}
	if c.hasDiags() && (rootSyntaxBroken || tooComplexFiles[rootPath]) {
		if continueForLsp && rootSyntaxBroken && !tooComplexFiles[rootPath] {
			// Broken-parse LSP signature recovery: reuse the exact canonical hirCompiler Passes 1-5
			// in speculative mode (skipping only individual AST nodes overlapping syntax errors) so
			// intact declarations always produce bit-for-bit identical canonical signatures to clean HIR!
			check, release := prog.GetTypeCheckerForFileExclusive(ctx, rootFile)
			defer release()
			c.setCheck(check)
			c.runSpeculative(func() {
				c.indexUserDeclarations()
				c.prescanAllCaptures()
				c.lowerAllDeclarations()
			})
			hirProg := &schema.Program{
				SchemaVersion: "tsfg.hir.v1",
				Target:        c.target,
				RootFile:      rootPath,
			}
			for _, hf := range c.functions {
				if hf != nil {
					if hf.ReturnType == "" && c.preInferredRet[hf.ID] != "" {
						hf.ReturnType = c.preInferredRet[hf.ID]
					}
					hirProg.Functions = append(hirProg.Functions, *hf)
				}
			}
			c.sortDiags()
			return schema.Response{Status: "error", Program: hirProg, Diagnostics: c.diags}
		}
		c.sortDiags()
		return schema.Response{Status: "error", Diagnostics: c.diags}
	}
	// Keep secondary files with syntax errors indexed so intact exported declarations
	// (functions, classes, aliases, constants) remain resolved for the active file, while skipping
	// body lowering of broken secondary files in Passes 3-5.
	if len(syntaxBrokenFiles) > 0 {
		c.syntaxBrokenFiles = syntaxBrokenFiles
	}

	check, release := prog.GetTypeCheckerForFileExclusive(ctx, rootFile)
	defer release()
	c.setCheck(check)

	// 2b. Validate imported/re-exported/aliased references to prohibited globals (`Reflect`, `Proxy`, `eval`, `Function`)
	// across `.d.ts` and `.ts` boundaries via official TS 7.0.2 symbol alias resolution.
	c.validateProhibitedSymbolRefs(orderedNonPrelude)
	// 2c. Emit deterministic r01-unsupported-stdlib / r01-unsupported-async diagnostics for unshadowed JS stdlib globals.
	c.validateUnsupportedStdlibRefs(orderedNonPrelude)

	// 3. Index declarations across all user files & pre-scan closure captures by *ast.Symbol identity.
	c.indexUserDeclarations()
	c.prescanAllCaptures()

	// 4. Lower all non-generic classes, interfaces, globals, functions, and module initializers.
	c.lowerAllDeclarations()

	// 5. Finalize polymorphic interface dispatch tables, transitive effects, kernel legality, and canonical contracts.
	hirProg := c.finalizeProgram(rootPath)
	if c.hasDiags() {
		c.sortDiags()
		if c.hasErrorDiags() {
			if continueForLsp {
				return schema.Response{Status: "error", Program: hirProg, Diagnostics: c.diags}
			}
			return schema.Response{Status: "error", Diagnostics: c.diags}
		}
		hirProg.Diagnostics = c.diags
		return schema.Response{Status: "ok", Program: hirProg, Diagnostics: c.diags}
	}
	return schema.Response{Status: "ok", Program: hirProg}
}
