// SPDX-License-Identifier: Apache-2.0
// Unified Official Go TypeScript 7.0.2 -> Canonical Typed HIR (`tsfg.hir.v1`) Compiler.
// Replaces all ad-hoc JS source rewriting and regex validation with genuine TS 7.0.2 AST,
// Binder, TypeChecker, Control-Flow Narrowing, Module Resolution, and Monomorphization.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
	"github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/locale"
	"github.com/microsoft/typescript-go/internal/scanner"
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
	clExpr   *tsfgHirExpr
}

type hirScope struct {
	parent    *hirScope
	fn        *hirFnBuild
	bindings  map[*ast.Symbol]*hirLocalBinding
	byName    map[string]*hirLocalBinding
	isLoop    bool
	loopEnv   bool
}

type typeNodeBinding struct {
	node  *ast.Node
	subst map[string]string
	lit   map[string][]string
	nodes map[string]typeNodeBinding
}

type hirFnBuild struct {
	fn           *tsfgHirFunction
	parent       *hirFnBuild
	file         *ast.SourceFile
	ownerClass   string
	typeSubst    map[string]string
	checkerSubst map[*checker.Type]*checker.Type
	envSlots     []tsfgHirCapture
	envBySym     map[*ast.Symbol]int
	captures     []tsfgHirCapture
	capBySym     map[*ast.Symbol]tsfgHirCapture
	closureSeq   int
	tempSeq      int
	tempDecls    []tsfgHirStmt
	effects      map[string]bool
	directCalls  map[string]bool
}

type hirCompiler struct {
	ctx     context.Context
	req     tsfgHirRequest
	program *compiler.Program
	check   *checker.Checker
	target  string

	userFiles        []*ast.SourceFile
	allNonPrelude    []*ast.SourceFile // includes user .d.ts files for prohibition validation
	fileByPath       map[string]*ast.SourceFile

	diags                  []tsfgHirDiagnostic
	rootDiags              []tsfgHirDiagnostic
	otherDiags             []tsfgHirDiagnostic
	rootPath               string
	continueForLsp         bool
	rootUpstreamDiagCount  int
	otherUpstreamDiagCount int
	speculativeDepth       int
	speculativeErrors      int
	speculativeDiags       []tsfgHirDiagnostic

	// Symbol -> lowered IDs & declarations
	typeAliases  map[*ast.Symbol]*ast.Node
	enumDecls    map[*ast.Symbol]*ast.Node
	classDecls       map[*ast.Symbol]*ast.Node
	ifaceDecls       map[*ast.Symbol]*ast.Node
	ifaceMergedDecls map[*ast.Symbol][]*ast.Node
	funcDecls        map[*ast.Symbol]*ast.Node
	ambientFuncDecls map[*ast.Symbol]*ast.Node
	globalDecls      map[*ast.Symbol]*tsfgHirGlobal
	globalByID       map[string]*tsfgHirGlobal

	// Anonymous `export default function/class` and `export default <expr>` lookup by AST node
	anonClassByNode    map[*ast.Node]*tsfgHirTypeDecl
	anonFnByNode       map[*ast.Node]*tsfgHirFunction
	exportAssignByNode map[*ast.Node]*tsfgHirGlobal

	// On-demand lowering lookup for unannotated forward-called functions/methods/globals/nested-fns
	fnDeclByID       map[string]*ast.Node
	methodDeclByID   map[string]*ast.Node
	globalDeclByID   map[string]*ast.Node
	activeScope      *hirScope
	loweringFn       map[string]bool
	preInferredRet   map[string]string
	widenedPreInfer  map[string]bool
	inferringGlobal  map[string]bool
	populatingType     map[string]bool
	populatedType      map[string]bool
	circularClassDecls map[*ast.Node]bool
	compatInvOk        map[string]bool
	fnHeaderDone           map[string]bool
	lspInferringNodes      map[*ast.Node]bool
	lspIncompleteTemplates map[string]bool
	lspActiveTemplates     map[string]bool
	lspHitActiveTemplate   int
	lspQueryActive         bool
	inferringPreScan       bool
	fnExprBySym      map[*ast.Symbol]*tsfgHirFunction
	pendingNestedFns map[*ast.Symbol]*pendingHoistedFn

	// Symbol-keyed pre-scan of all captured bindings, captured `this` methods, env-needing fns, & loop fresh-env markers
	capturedSyms    map[*ast.Symbol]bool
	capturedDecls   map[*ast.Node]bool
	thisCapturedFns map[*ast.Node]bool
	fnNeedsEnv      map[*ast.Node]bool
	loopFreshEnvs   map[*ast.Node]bool

	// Lowered tables
	types            []*tsfgHirTypeDecl
	typeByID         map[string]*tsfgHirTypeDecl
	typeBySym        map[*ast.Symbol]*tsfgHirTypeDecl
	structLits       map[string]*tsfgHirTypeDecl
	readonlyViewBase       map[string]string
	readonlyGuardedMembers map[string]map[string]bool
	pendingMappedTypes     map[string][]*pendingMappedType
	declInjectiveTPs       map[*ast.Node]map[string]bool
	declInjectiveActive    map[*ast.Node]bool
	nextTypeID             int

	globals     []*tsfgHirGlobal
	functions   []*tsfgHirFunction
	fnByID      map[string]*tsfgHirFunction
	fnBySym     map[*ast.Symbol]*tsfgHirFunction
	staticGetterBySym map[*ast.Symbol]*tsfgHirFunction
	staticSetterBySym map[*ast.Symbol]*tsfgHirFunction
	fnBuilds    map[string]*hirFnBuild
	modules     []*tsfgHirModule
	moduleByPth map[string]*tsfgHirModule

	// Generic monomorphization caches & per-class type parameter substitutions
	monoFnCache        map[string]string // key -> functionId
	monoClassCache     map[string]string // key -> classId
	monoIfaceCache     map[string]string // key -> ifaceId
	classDeclByTypeID  map[string]*ast.Node
	classTypeSubst     map[string]map[string]string
	classCheckSubst    map[string]map[*checker.Type]*checker.Type
	fnTypeSubst        map[string]map[string]string
	fnCheckSubst       map[string]map[*checker.Type]*checker.Type
	symbolicDeclByBase map[string]*ast.Node
	unannotatedFnIDs        map[string]bool
	pendingMonoClasses      []pendingMonoClass
	monoVirtualGenericSpecs    []monoVirtualGenericSpec
	monoVirtualSpecSeen        map[string]bool
	monoVirtualOverrideChecked map[string]bool
	compatActive               map[string]bool
	downcastActive             map[string]bool
	subActive                  map[string]bool
	mutInvActive               map[string]bool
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
	structLitOpenVal            map[string]string
	borrowObjLitScanned         bool
	borrowObjLitCallables       map[string][]string
	borrowObjLitCallableUnknown map[string]bool
	monoDepth                   int
	monoCount                   int
	anonSeq                     int
	compatFallbackNode          *ast.Node
}

type tupleOptEntry struct {
	armType string
	mask    []bool
}

type pendingMappedType struct {
	td            *tsfgHirTypeDecl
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
	for _, arm := range splitUnionTopLevel(t) {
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
	baseTD     *tsfgHirTypeDecl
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
	td       *tsfgHirTypeDecl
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

func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && isAsciiDrivePrefix(p) && p[2] == '/'
}

func isTsfgSourcePath(p string) bool {
	base := strings.ToLower(path.Base(p))
	return strings.HasSuffix(base, ".ts") && base != ".ts" && base != ".d.ts"
}

func isThisParamNode(p *ast.Node) bool {
	return p != nil && ast.IsThisParameter(p)
}

func filterThisParamNodes(nodes []*ast.Node) []*ast.Node {
	if len(nodes) == 0 {
		return nil
	}
	hasThis := false
	for _, p := range nodes {
		if isThisParamNode(p) {
			hasThis = true
			break
		}
	}
	if !hasThis {
		return nodes
	}
	out := make([]*ast.Node, 0, len(nodes))
	for _, p := range nodes {
		if !isThisParamNode(p) {
			out = append(out, p)
		}
	}
	return out
}

func runtimeParamNodes(pl *ast.NodeList) []*ast.Node {
	if pl == nil {
		return nil
	}
	return filterThisParamNodes(pl.Nodes)
}

func isTsfgPreludePath(p string) bool {
	if p == tsfgUnifiedPreludePath {
		return true
	}
	return isWindowsDrivePath(p) && strings.EqualFold(p[2:], tsfgUnifiedPreludePath)
}

func normalizeVirtualPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if isWindowsDrivePath(p) {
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
	if isWindowsDrivePath(p) {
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
	if isWindowsDrivePath(a) && isWindowsDrivePath(b) {
		return strings.EqualFold(a, b)
	}
	return false
}

func stripUtf8Bom(s string) string {
	return strings.TrimPrefix(s, "\uFEFF")
}

func writeHirResp(output io.Writer, resp tsfgHirResponse) error {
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
		return writeHirResp(output, tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("failed to read stdin: %v", err),
			}},
		})
	}
	if len(raw) > tsfgMaxHirRequestBytes {
		return writeHirResp(output, tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("request exceeds maximum size of %d bytes", tsfgMaxHirRequestBytes),
			}},
		})
	}
	var req tsfgHirRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return writeHirResp(output, tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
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

func buildTsfgProgram(req tsfgHirRequest) (*compiler.Program, map[string]*ast.SourceFile, []tsfgHirDiagnostic) {
	var preDiags []tsfgHirDiagnostic
	winDrive := ""
	if !isInvalidVirtualFilePath(req.RootFile) {
		if rn := normalizeVirtualPath(req.RootFile); isWindowsDrivePath(rn) {
			winDrive = rn[:2]
		}
	}
	for _, f := range req.Files {
		if !isJsFilePath(f.Path) && !isInvalidVirtualFilePath(f.Path) {
			if np := normalizeVirtualPath(f.Path); isWindowsDrivePath(np) && winDrive == "" {
				winDrive = np[:2]
			}
		}
	}
	preludePath := tsfgUnifiedPreludePath
	hostRoot := "/src"
	if winDrive != "" {
		preludePath = winDrive + tsfgUnifiedPreludePath
		hostRoot = winDrive + "/"
	}
	contents := map[string]string{
		preludePath: tsfgUnifiedPreludeDts,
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
	}
	var candidates []validVfsEntry

	for _, f := range req.Files {
		if isInvalidVirtualFilePath(f.Path) {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid virtual file path '%s'", f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		if isJsFilePath(f.Path) {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-forbid-js-file",
				RuleID:   "r01-forbid-js-file",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("JS input file '%s' is forbidden in tsfg", f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		np := normalizeVirtualPath(f.Path)
		if isInvalidNormalizedVfsPath(np) {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid normalized file path '%s' (from '%s')", np, f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		if !isTsfgSourcePath(np) {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("unsupported input file extension '%s'; only '.ts' and '.d.ts' files are supported", f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		if isTsfgPreludePath(np) {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-reserved-path",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("input path '%s' collides with reserved tsfg prelude path '%s'", f.Path, tsfgUnifiedPreludePath),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		vfsPath := np
		if winDrive != "" && !isWindowsDrivePath(vfsPath) {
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
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("invalid virtual VFS path '%s' (from '%s')", vfsPath, f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		sk := seenKey(vfsPath)
		if seen[sk] {
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-duplicate-file",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("duplicate normalized input path '%s' (from '%s')", np, f.Path),
				Span:     tsfgHirSpan{File: f.Path},
			})
			continue
		}
		seen[sk] = true
		candidates = append(candidates, validVfsEntry{
			rawPath: f.Path,
			np:      np,
			vfsPath: vfsPath,
			sk:      sk,
			content: stripUtf8Bom(f.Content),
		})
	}

	// Collect all ancestor directory prefixes of every valid file (including prelude) to reject
	// file-vs-directory collisions deterministically before vfstest.FromMap can panic.
	ancestorDirs := map[string]bool{}
	recordAncestors := func(p string) {
		cur := p
		for {
			dir := path.Dir(cur)
			if dir == "" || dir == cur || dir == "/" || dir == "." || (isWindowsDrivePath(dir) && len(dir) <= 3) {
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
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("input path '%s' collides with a directory prefix of another file", ent.rawPath),
				Span:     tsfgHirSpan{File: ent.rawPath},
			})
			continue
		}
		contents[ent.vfsPath] = ent.content
		fileNames = append(fileNames, ent.vfsPath)
	}
	slices.Sort(fileNames)

	// Windows drive paths use case-insensitive VFS matching (e.g. `E:/Work/App/lib.ts` vs `e:/work/app/lib.ts`).
	fs := vfstest.FromMap(contents, winDrive == "")
	forceConsistentCasing := core.TSTrue
	if winDrive != "" {
		forceConsistentCasing = core.TSFalse
	}
	prog := compiler.NewProgram(compiler.ProgramOptions{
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
		Host:           compiler.NewCompilerHost(hostRoot, fs, hostRoot, nil, nil),
		SingleThreaded: core.TSTrue,
	})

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
			preDiags = append(preDiags, tsfgHirDiagnostic{
				Code:     "r01-d-input",
				RuleID:   "r01-input-boundary",
				Phase:    "input",
				Severity: "error",
				Message:  fmt.Sprintf("failed to load input file '%s' into TypeScript program", ent.rawPath),
				Span:     tsfgHirSpan{File: ent.rawPath},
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

func compileTsfgHirV1(ctx context.Context, req tsfgHirRequest) tsfgHirResponse {
	if isUnsupportedTargetTriple(req.Target) {
		return tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
				Code: "r01-d-input", RuleID: "r01-input-boundary", Phase: "input", Severity: "error",
				Message: fmt.Sprintf("unsupported target '%s'; tsfg requires a 64-bit target architecture (isize/usize are 64-bit)", req.Target),
			}},
		}
	}
	if len(req.Files) == 0 {
		return tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
				Code: "r01-d-input", RuleID: "r01-input", Phase: "input", Severity: "error",
				Message: "at least one TypeScript source file is required",
			}},
		}
	}

	prog, fileMap, preDiags := buildTsfgProgram(req)
	if len(preDiags) > tsfgMaxDiagnostics {
		preDiags = preDiags[:tsfgMaxDiagnostics]
	}
	if len(preDiags) > 0 {
		return tsfgHirResponse{Status: "error", Diagnostics: preDiags}
	}
	return compileTsfgHirWithProgram(ctx, prog, fileMap, req, false)
}

// compileTsfgHirWithProgram runs AST prohibition validation, upstream TypeScript 7.0.2 checks,
// and canonical HIR lowering on an already-constructed Program. When continueForLsp is true,
// declaration-local R01/@value/kernel diagnostics are still collected even if another declaration
// has syntax/type/prohibition errors.
func newHirCompiler(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, req tsfgHirRequest, rootPath string, continueForLsp bool) *hirCompiler {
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
		globalDecls:                map[*ast.Symbol]*tsfgHirGlobal{},
		globalByID:                 map[string]*tsfgHirGlobal{},
		anonClassByNode:            map[*ast.Node]*tsfgHirTypeDecl{},
		anonFnByNode:               map[*ast.Node]*tsfgHirFunction{},
		exportAssignByNode:         map[*ast.Node]*tsfgHirGlobal{},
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
		fnExprBySym:                map[*ast.Symbol]*tsfgHirFunction{},
		pendingNestedFns:           map[*ast.Symbol]*pendingHoistedFn{},
		capturedSyms:               map[*ast.Symbol]bool{},
		capturedDecls:              map[*ast.Node]bool{},
		thisCapturedFns:            map[*ast.Node]bool{},
		fnNeedsEnv:                 map[*ast.Node]bool{},
		loopFreshEnvs:              map[*ast.Node]bool{},
		typeByID:                   map[string]*tsfgHirTypeDecl{},
		typeBySym:                  map[*ast.Symbol]*tsfgHirTypeDecl{},
		structLits:                 map[string]*tsfgHirTypeDecl{},
		readonlyViewBase:           map[string]string{},
		readonlyGuardedMembers:     map[string]map[string]bool{},
		pendingMappedTypes:         map[string][]*pendingMappedType{},
		declInjectiveTPs:           map[*ast.Node]map[string]bool{},
		declInjectiveActive:        map[*ast.Node]bool{},
		nextTypeID:                 100,
		fnByID:                     map[string]*tsfgHirFunction{},
		fnBySym:                    map[*ast.Symbol]*tsfgHirFunction{},
		staticGetterBySym:          map[*ast.Symbol]*tsfgHirFunction{},
		staticSetterBySym:          map[*ast.Symbol]*tsfgHirFunction{},
		fnBuilds:                   map[string]*hirFnBuild{},
		moduleByPth:                map[string]*tsfgHirModule{},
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
		compatActive:               map[string]bool{},
		downcastActive:             map[string]bool{},
		subActive:                  map[string]bool{},
		mutInvActive:               map[string]bool{},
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
	// Collect user source files (and all non-prelude files including user .d.ts for prohibition checks) in deterministic order.
	for _, f := range req.Files {
		np := normalizeVirtualPath(f.Path)
		sf := lookupFileMap(fileMap, np)
		if sf == nil || isTsfgPreludePath(np) {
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

func compileTsfgHirWithProgram(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, req tsfgHirRequest, continueForLsp bool) tsfgHirResponse {
	rootPath := normalizeVirtualPath(req.RootFile)
	if req.RootFile == "" && len(req.Files) > 0 {
		rootPath = normalizeVirtualPath(req.Files[0].Path)
	}
	rootFile := lookupFileMap(fileMap, rootPath)
	if rootFile == nil {
		return tsfgHirResponse{
			Status: "error",
			Diagnostics: []tsfgHirDiagnostic{{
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

	// 1. Run AST-based static-subset prohibition validation on ALL non-prelude files (including user .d.ts).
	for _, sf := range orderedNonPrelude {
		for _, d := range validateTsfgProhibitedAST(sf) {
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
		for _, sf := range orderedNonPrelude {
			if syntaxBrokenFiles[sf.FileName()] {
				continue
			}
			for _, d := range prog.GetSemanticDiagnostics(ctx, sf) {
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
			c.check = check
			c.runSpeculative(func() {
				c.indexUserDeclarations()
				c.prescanAllCaptures()
				c.lowerAllDeclarations()
			})
			hirProg := &tsfgHirProgram{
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
			return tsfgHirResponse{Status: "error", Program: hirProg, Diagnostics: c.diags}
		}
		c.sortDiags()
		return tsfgHirResponse{Status: "error", Diagnostics: c.diags}
	}
	// Keep secondary files with syntax errors indexed so intact exported declarations
	// (functions, classes, aliases, constants) remain resolved for the active file, while skipping
	// body lowering of broken secondary files in Passes 3-5.
	if len(syntaxBrokenFiles) > 0 {
		c.syntaxBrokenFiles = syntaxBrokenFiles
	}

	check, release := prog.GetTypeCheckerForFileExclusive(ctx, rootFile)
	defer release()
	c.check = check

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
		if continueForLsp {
			return tsfgHirResponse{Status: "error", Program: hirProg, Diagnostics: c.diags}
		}
		return tsfgHirResponse{Status: "error", Diagnostics: c.diags}
	}
	return tsfgHirResponse{Status: "ok", Program: hirProg}
}

func (c *hirCompiler) validateProhibitedSymbolRefs(files []*ast.SourceFile) {
	if c == nil || c.check == nil {
		return
	}
	isProhibitedName := func(nm string) bool {
		return nm == "Reflect" || nm == "Proxy" || nm == "eval" || nm == "Function"
	}
	isProhibitedDecl := func(sym *ast.Symbol) bool {
		if sym == nil {
			return false
		}
		if len(sym.Declarations) == 0 && sym.ValueDeclaration == nil {
			return true
		}
		for _, d := range sym.Declarations {
			if d == nil {
				continue
			}
			switch d.Kind {
			case ast.KindVariableDeclaration, ast.KindFunctionDeclaration, ast.KindInterfaceDeclaration,
				ast.KindExportAssignment, ast.KindExportSpecifier, ast.KindImportClause, ast.KindImportSpecifier:
				// Exclude non-top-level local variable declarations unless ambient/exported.
				if d.Kind == ast.KindVariableDeclaration && !isAmbientNode(d) {
					if d.Parent != nil && d.Parent.Parent != nil && d.Parent.Parent.Parent != nil {
						pk := d.Parent.Parent.Parent.Kind
						if pk != ast.KindSourceFile && pk != ast.KindModuleBlock {
							continue
						}
					}
				}
				return true
			}
		}
		return false
	}
	var resolveProhibitedOrigin func(sym *ast.Symbol, seen map[*ast.Symbol]bool, depth int) string
	resolveProhibitedOrigin = func(sym *ast.Symbol, seen map[*ast.Symbol]bool, depth int) string {
		if sym == nil || seen[sym] || depth > 16 {
			return ""
		}
		seen[sym] = true
		if isProhibitedName(sym.Name) && isProhibitedDecl(sym) {
			return sym.Name
		}
		if sym.Flags&ast.SymbolFlagsAlias != 0 {
			if target := c.check.GetAliasedSymbol(sym); target != nil && target != sym {
				if orig := resolveProhibitedOrigin(target, seen, depth+1); orig != "" {
					return orig
				}
			}
		}
		for _, d := range sym.Declarations {
			if d == nil {
				continue
			}
			switch d.Kind {
			case ast.KindExportAssignment:
				if expr := unwrapProhibitedCallee(d.AsExportAssignment().Expression); expr != nil {
					if expr.Kind == ast.KindIdentifier && isProhibitedName(expr.Text()) {
						return expr.Text()
					}
					if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(expr), seen, depth+1); orig != "" {
						return orig
					}
				}
			case ast.KindExportSpecifier:
				es := d.AsExportSpecifier()
				if es.PropertyName != nil && isProhibitedName(es.PropertyName.Text()) {
					return es.PropertyName.Text()
				}
				if es.Name() != nil && isProhibitedName(es.Name().Text()) {
					return es.Name().Text()
				}
				if es.PropertyName != nil {
					if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(es.PropertyName), seen, depth+1); orig != "" {
						return orig
					}
				}
			case ast.KindVariableDeclaration:
				if init := d.AsVariableDeclaration().Initializer; init != nil {
					if expr := unwrapProhibitedCallee(init); expr != nil && expr.Kind == ast.KindIdentifier {
						if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(expr), seen, depth+1); orig != "" {
							return orig
						}
					}
				}
			}
		}
		return ""
	}
	for _, sf := range files {
		if sf == nil || isTsfgPreludePath(sf.FileName()) || sf.IsDeclarationFile {
			continue
		}
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				if !isAmbientNode(n) && isValueExprIdentifier(n) && !isProhibitedName(n.Text()) {
					if sym := c.check.GetSymbolAtLocation(n); sym != nil {
						if orig := resolveProhibitedOrigin(sym, map[*ast.Symbol]bool{}, 0); orig != "" {
							if d, okD := prohibitedGlobalDiag(orig, n.Text(), sf, n); okD {
								c.appendDiag(d)
							}
						}
					}
				}
			case ast.KindPropertyAccessExpression:
				if !isAmbientNode(n) {
					pa := n.AsPropertyAccessExpression()
					if sym := c.check.GetSymbolAtLocation(pa.Name()); sym != nil {
						if orig := resolveProhibitedOrigin(sym, map[*ast.Symbol]bool{}, 0); orig != "" {
							if d, okD := prohibitedGlobalDiag(orig, trimmedNodeText(sf, n), sf, n); okD {
								c.appendDiag(d)
							}
						}
					}
				}
			case ast.KindElementAccessExpression:
				if !isAmbientNode(n) {
					ea := n.AsElementAccessExpression()
					if ea.ArgumentExpression != nil && (ea.ArgumentExpression.Kind == ast.KindStringLiteral || ea.ArgumentExpression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
						if objT := c.check.GetTypeAtLocation(ea.Expression); objT != nil {
							if propSym := c.check.GetPropertyOfType(objT, ea.ArgumentExpression.Text()); propSym != nil {
								if orig := resolveProhibitedOrigin(propSym, map[*ast.Symbol]bool{}, 0); orig != "" {
									if d, okD := prohibitedGlobalDiag(orig, trimmedNodeText(sf, n), sf, n); okD {
										c.appendDiag(d)
									}
								}
							}
						}
					}
				}
			}
			n.ForEachChild(walk)
			return false
		}
		sf.AsNode().ForEachChild(walk)
	}
}

const (
	tsfgMaxDiagnostics         = 256
	tsfgMaxInternalDiagnostics = tsfgMaxDiagnostics * 4
)

func (c *hirCompiler) isRootDiagFile(file string) bool {
	return file == "" || c.rootPath == "" || file == c.rootPath
}

func (c *hirCompiler) hasDiags() bool {
	return len(c.diags) > 0 || len(c.rootDiags) > 0 || len(c.otherDiags) > 0
}

func (c *hirCompiler) diagCount() int {
	if c.speculativeDepth > 0 {
		return c.speculativeErrors
	}
	return len(c.diags) + len(c.rootDiags) + len(c.otherDiags)
}

func (c *hirCompiler) diagBufferFullForFile(file string) bool {
	if c.speculativeDepth > 0 {
		return false
	}
	if c.isRootDiagFile(file) {
		return len(c.rootDiags) >= tsfgMaxInternalDiagnostics
	}
	return len(c.otherDiags) >= tsfgMaxInternalDiagnostics
}

func (c *hirCompiler) appendDiag(d tsfgHirDiagnostic) {
	if c.speculativeDepth > 0 {
		if d.Severity == "" || d.Severity == "error" {
			c.speculativeErrors++
		}
		if len(c.speculativeDiags) < tsfgMaxDiagnostics {
			c.speculativeDiags = append(c.speculativeDiags, d)
		}
		return
	}
	if c.isRootDiagFile(d.Span.File) {
		if len(c.rootDiags) < tsfgMaxInternalDiagnostics {
			c.rootDiags = append(c.rootDiags, d)
		}
		return
	}
	if len(c.otherDiags) < tsfgMaxInternalDiagnostics {
		c.otherDiags = append(c.otherDiags, d)
	}
}

// runSpeculative executes fn with an isolated diagnostic collector so speculative probes
// never saturate against tsfgMaxDiagnostics and never mutate c.diags unless committed.
func (c *hirCompiler) runSpeculative(fn func()) (bool, []tsfgHirDiagnostic) {
	prevErrors := c.speculativeErrors
	prevDiags := c.speculativeDiags
	c.speculativeDepth++
	c.speculativeErrors = 0
	c.speculativeDiags = nil
	fn()
	hadErr := c.speculativeErrors > 0
	captured := c.speculativeDiags
	c.speculativeDepth--
	c.speculativeErrors = prevErrors
	c.speculativeDiags = prevDiags
	return hadErr, captured
}

func nodeCleanOfSyntaxDiags(sf *ast.SourceFile, node *ast.Node, synDiags []*ast.Diagnostic) bool {
	if node == nil || sf == nil || len(synDiags) == 0 {
		return true
	}
	start := scanner.SkipTrivia(sf.Text(), node.Pos())
	end := node.End()
	for _, d := range synDiags {
		if d == nil {
			continue
		}
		dStart, dEnd := d.Pos(), d.End()
		if dEnd < dStart {
			dEnd = dStart
		}
		if (dStart < end && dEnd > start) || (dStart == dEnd && dStart >= start && dStart <= end) {
			return false
		}
	}
	return true
}

func (c *hirCompiler) isNodeSyntaxClean(sf *ast.SourceFile, node *ast.Node) bool {
	if sf == nil || node == nil {
		return true
	}
	synDs := c.synDiagsByFile[sf.FileName()]
	if len(synDs) == 0 {
		return true
	}
	return nodeCleanOfSyntaxDiags(sf, node, synDs)
}

func isSupersededProhibitedOrStdlibDiag(ctx context.Context, prog *compiler.Program, sf *ast.SourceFile, d *ast.Diagnostic) bool {
	if prog == nil || sf == nil || d == nil {
		return false
	}
	node := findNodeAtPosition(sf, d.Pos())
	if node == nil {
		return false
	}
	switch d.Code() {
	case 2307:
		// Suppress TS2307 on dynamic `import("./x")` already diagnosed with r01-forbid-dynamic-import / r01-forbid-js-import.
		for cur := node; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindCallExpression && cur.AsCallExpression().Expression != nil &&
				unwrapProhibitedCallee(cur.AsCallExpression().Expression).Kind == ast.KindImportKeyword {
				return true
			}
		}
		return false
	case 2304, 2583:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) {
			switch node.Text() {
			case "Reflect", "Proxy", "eval", "Function", "JSON", "Date", "BigInt":
				return true
			}
		}
		return false
	case 2693:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) {
			if (node.Text() == "Object" || node.Text() == "Array") && node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression && node.Parent.AsPropertyAccessExpression().Expression == node {
				return true
			}
		}
		return false
	case 2585:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) && node.Text() == "Promise" {
			return true
		}
		return false
	case 2349:
		if node.Kind == ast.KindIdentifier && node.Text() == "Symbol" && node.Parent != nil && node.Parent.Kind == ast.KindCallExpression && node.Parent.AsCallExpression().Expression == node {
			chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
			defer rel()
			sym := chk.GetSymbolAtLocation(node)
			if sym == nil {
				return true
			}
			for _, decl := range sym.Declarations {
				if decl != nil && isTsfgPreludePath(ast.GetSourceFileOfNode(decl).FileName()) {
					return true
				}
			}
		}
		return false
	}
	return false
}

func (c *hirCompiler) isUnshadowedUnsupportedGlobal(id *ast.Node, name string) bool {
	if id == nil || id.Kind != ast.KindIdentifier || id.Text() != name {
		return false
	}
	if c == nil || c.check == nil {
		return false
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(id))
	return sym == nil || c.isPreludeSymbol(sym)
}

func (c *hirCompiler) isDiagnosedProhibitedOrUnsupportedCallee(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	cal := unwrapProhibitedCallee(expr)
	if cal == nil {
		return false
	}
	switch cal.Kind {
	case ast.KindIdentifier:
		switch cal.Text() {
		case "eval", "Function", "Proxy", "Reflect":
			return true
		case "BigInt", "Symbol":
			return c.isUnshadowedUnsupportedGlobal(cal, cal.Text())
		}
	case ast.KindPropertyAccessExpression:
		pa := cal.AsPropertyAccessExpression()
		recv := unwrapProhibitedCallee(pa.Expression)
		if recv != nil && recv.Kind == ast.KindIdentifier {
			switch recv.Text() {
			case "Reflect", "Proxy":
				return true
			case "JSON", "Date", "BigInt", "Symbol", "Object", "Array", "Promise":
				return c.isUnshadowedUnsupportedGlobal(recv, recv.Text())
			}
		}
	}
	return false
}

func (c *hirCompiler) validateUnsupportedStdlibRefs(files []*ast.SourceFile) {
	if c == nil || c.check == nil {
		return
	}
	for _, sf := range files {
		if sf == nil || isTsfgPreludePath(sf.FileName()) || sf.IsDeclarationFile {
			continue
		}
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil || isAmbientNode(n) {
				return false
			}
			switch n.Kind {
			case ast.KindCallExpression:
				ce := n.AsCallExpression()
				cal := unwrapProhibitedCallee(ce.Expression)
				if cal != nil && cal.Kind == ast.KindIdentifier {
					if cal.Text() == "BigInt" && c.isUnshadowedUnsupportedGlobal(cal, "BigInt") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `BigInt` is not supported in tsfg; use fixed-width i64/u64 scalars", sf, n)
						return false
					}
					if cal.Text() == "Symbol" && c.isUnshadowedUnsupportedGlobal(cal, "Symbol") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `Symbol` is not supported in tsfg", sf, n)
						return false
					}
				}
			case ast.KindNewExpression:
				ne := n.AsNewExpression()
				ctor := unwrapProhibitedCallee(ne.Expression)
				if ctor != nil && ctor.Kind == ast.KindIdentifier {
					if ctor.Text() == "Date" && c.isUnshadowedUnsupportedGlobal(ctor, "Date") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `Date` is not supported in tsfg; pass timestamps explicitly from the host", sf, n)
						return false
					}
					if ctor.Text() == "Promise" && c.isUnshadowedUnsupportedGlobal(ctor, "Promise") {
						c.addError("r01-unsupported-async", "r01-async", "semantic",
							"JS `Promise` runtime API is not supported in tsfg", sf, n)
						return false
					}
				}
			case ast.KindPropertyAccessExpression:
				pa := n.AsPropertyAccessExpression()
				recv := unwrapProhibitedCallee(pa.Expression)
				if recv != nil && recv.Kind == ast.KindIdentifier {
					propName, _ := safePropNameText(pa.Name())
					switch recv.Text() {
					case "JSON":
						if c.isUnshadowedUnsupportedGlobal(recv, "JSON") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `JSON.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Date":
						if c.isUnshadowedUnsupportedGlobal(recv, "Date") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Date.%s` is not supported in tsfg; pass timestamps explicitly from the host", propName), sf, n)
							return false
						}
					case "BigInt":
						if c.isUnshadowedUnsupportedGlobal(recv, "BigInt") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `BigInt.%s` is not supported in tsfg; use fixed-width i64/u64 scalars", propName), sf, n)
							return false
						}
					case "Symbol":
						if c.isUnshadowedUnsupportedGlobal(recv, "Symbol") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Symbol.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Object":
						if propName != "setPrototypeOf" && c.isUnshadowedUnsupportedGlobal(recv, "Object") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Object.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Array":
						if c.isUnshadowedUnsupportedGlobal(recv, "Array") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Array.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Promise":
						if c.isUnshadowedUnsupportedGlobal(recv, "Promise") {
							c.addError("r01-unsupported-async", "r01-async", "semantic",
								fmt.Sprintf("JS `Promise.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					}
				}
			case ast.KindIdentifier:
				if isValueExprIdentifier(n) {
					nm := n.Text()
					if nm == "JSON" || nm == "Date" || nm == "BigInt" {
						alreadyHandled := false
						if p := n.Parent; p != nil {
							switch p.Kind {
							case ast.KindCallExpression:
								alreadyHandled = p.AsCallExpression().Expression == n && nm == "BigInt"
							case ast.KindNewExpression:
								alreadyHandled = p.AsNewExpression().Expression == n && nm == "Date"
							case ast.KindPropertyAccessExpression:
								alreadyHandled = p.AsPropertyAccessExpression().Expression == n
							}
						}
						if !alreadyHandled && c.isUnshadowedUnsupportedGlobal(n, nm) {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS global `%s` is not supported in tsfg", nm), sf, n)
						}
					}
				}
			}
			n.ForEachChild(walk)
			return false
		}
		sf.AsNode().ForEachChild(walk)
	}
}

func isNullNarrowedOptionalChainDiag(ctx context.Context, prog *compiler.Program, sf *ast.SourceFile, d *ast.Diagnostic) bool {
	if prog == nil || sf == nil || d == nil {
		return false
	}
	node := findNodeAtPosition(sf, d.Pos())
	if node == nil {
		return false
	}
	if d.Code() == 2349 || d.Code() == 2721 || d.Code() == 2722 {
		var callNode *ast.Node
		for cur := node; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindCallExpression {
				callNode = cur
				break
			}
		}
		if callNode == nil {
			return false
		}
		ce := callNode.AsCallExpression()
		if ce.QuestionDotToken == nil && !ast.IsOptionalChain(callNode) {
			return false
		}
		callee := ce.Expression
		for callee != nil && callee.Kind == ast.KindParenthesizedExpression {
			callee = callee.AsParenthesizedExpression().Expression
		}
		if callee == nil || callee.Kind != ast.KindIdentifier {
			return false
		}
		chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer rel()
		sym := chk.GetSymbolAtLocation(callee)
		if sym == nil {
			return false
		}
		declT := chk.GetTypeOfSymbol(sym)
		if declT == nil {
			return false
		}
		nonNullDecl := chk.GetNonNullableType(declT)
		if nonNullDecl == nil || nonNullDecl.Flags()&checker.TypeFlagsNever != 0 {
			return false
		}
		return len(chk.GetSignaturesOfType(nonNullDecl, checker.SignatureKindCall)) > 0
	}
	var paNode *ast.Node
	for cur := node; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindPropertyAccessExpression {
			paNode = cur
			break
		}
	}
	if paNode == nil {
		return false
	}
	pa := paNode.AsPropertyAccessExpression()
	if pa.QuestionDotToken == nil && !ast.IsOptionalChain(paNode) {
		return false
	}
	propName, ok := safePropNameText(pa.Name())
	if !ok || propName == "" {
		return false
	}
	recv := pa.Expression
	for recv != nil && recv.Kind == ast.KindParenthesizedExpression {
		recv = recv.AsParenthesizedExpression().Expression
	}
	if recv == nil || recv.Kind != ast.KindIdentifier {
		return false
	}
	chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
	defer rel()
	sym := chk.GetSymbolAtLocation(recv)
	if sym == nil {
		return false
	}
	declT := chk.GetTypeOfSymbol(sym)
	if declT == nil {
		return false
	}
	nonNullDecl := chk.GetNonNullableType(declT)
	if nonNullDecl == nil || nonNullDecl.Flags()&checker.TypeFlagsNever != 0 {
		return false
	}
	return chk.GetPropertyOfType(nonNullDecl, propName) != nil
}

func (c *hirCompiler) addUpstreamDiag(d *ast.Diagnostic, phase string) {
	if d == nil {
		return
	}
	sf := d.File()
	isRoot := sf == nil || c.rootPath == "" || sf.FileName() == c.rootPath
	if c.speculativeDepth == 0 {
		if isRoot && c.rootUpstreamDiagCount >= tsfgMaxDiagnostics {
			return
		}
		if !isRoot && c.otherUpstreamDiagCount >= tsfgMaxDiagnostics {
			return
		}
	}
	sp := tsfgHirSpan{}
	if sf != nil {
		pm := sf.GetPositionMap()
		startB := d.Pos()
		endB := d.End()
		if startB < 0 {
			startB = 0
		}
		if endB < startB {
			endB = startB
		}
		if endB > len(sf.Text()) {
			endB = len(sf.Text())
		}
		sl, sc := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, startB)
		el, ec := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, endB)
		sp = tsfgHirSpan{
			File:      sf.FileName(),
			Start:     pm.UTF8ToUTF16(startB),
			End:       pm.UTF8ToUTF16(endB),
			StartLine: sl,
			StartCol:  int(sc),
			EndLine:   el,
			EndCol:    int(ec),
		}
	}
	code := fmt.Sprintf("TS%d", d.Code())
	ruleID := "r01-typescript-baseline"
	msg := sanitizeTsfgScalarBrandInMsg(d.Localize(locale.Default))
	// Map upstream TS scalar/shift/super diagnostics to canonical R01 codes where applicable.
	if d.Code() == 17009 || d.Code() == 17011 {
		code = "r01-ctor-super"
		ruleID = "r01-classes"
	} else if d.Code() == 2363 && sf != nil {
		// Check if diagnostic falls inside a shift expression (`<<`, `>>`, `>>>`)
		if node := findNodeAtPosition(sf, d.Pos()); node != nil {
			for cur := node; cur != nil; cur = cur.Parent {
				if cur.Kind == ast.KindBinaryExpression {
					op := cur.AsBinaryExpression().OperatorToken.Kind
					if op == ast.KindLessThanLessThanToken || op == ast.KindGreaterThanGreaterThanToken || op == ast.KindGreaterThanGreaterThanGreaterThanToken {
						code = "r01-d-shift-count-type"
						ruleID = "r01-shifts"
					}
					break
				}
			}
		}
	} else if d.Code() == 2540 && sf != nil {
		if node := findNodeAtPosition(sf, d.Pos()); node != nil {
			for cur := node; cur != nil; cur = cur.Parent {
				if cur.Kind == ast.KindFunctionDeclaration && hasAstDecoratorName(cur, "system") {
					code = "r10-kernel-illegal-effect"
					ruleID = "r01-kernel"
					break
				}
			}
		}
	} else if litCode, litRule := c.classifyUpstreamLiteralScalarMismatch(d, sf, msg); litCode != "" {
		code = litCode
		ruleID = litRule
	} else if isBoolNum, isScalarPair := classifyUpstreamScalarMismatch(d, msg); isBoolNum {
		code = "r01-d-scalar-type"
		ruleID = "r01-bool"
	} else if isScalarPair {
		code = "r01-d-scalar-type"
		ruleID = "r01-conversions"
	}
	if c.speculativeDepth == 0 {
		if isRoot {
			c.rootUpstreamDiagCount++
		} else {
			c.otherUpstreamDiagCount++
		}
	}
	c.appendDiag(tsfgHirDiagnostic{
		Code:         code,
		RuleID:       ruleID,
		Phase:        phase,
		Severity:     "error",
		Message:      msg,
		Span:         sp,
		UpstreamCode: d.Code(),
	})
}

func sanitizeTsfgScalarBrandInMsg(msg string) string {
	if !strings.Contains(msg, "__tsfgScalarBrand") {
		return msg
	}
	for _, sc := range []string{"i8", "i16", "i32", "i64", "isize", "u8", "u16", "u32", "u64", "usize", "f16", "f32", "f64"} {
		for _, pat := range []string{
			`number & { readonly [__tsfgScalarBrand]: "` + sc + `"; }`,
			`number & { readonly [__tsfgScalarBrand]: "` + sc + `" }`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `"; } & number`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `" } & number`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `"; }`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `" }`,
		} {
			if strings.Contains(msg, pat) {
				msg = strings.ReplaceAll(msg, pat, sc)
			}
		}
	}
	return msg
}

func (c *hirCompiler) isDeclaredEnumTypeText(src string) bool {
	if c == nil || src == "" {
		return false
	}
	base := src
	if idx := strings.LastIndex(base, ")."); idx >= 0 {
		base = base[idx+2:]
	}
	firstSeg := base
	if dot := strings.IndexByte(firstSeg, '.'); dot >= 0 {
		firstSeg = firstSeg[:dot]
	}
	lastSeg := base
	if dot := strings.LastIndexByte(lastSeg, '.'); dot >= 0 {
		lastSeg = lastSeg[dot+1:]
	}
	for _, f := range c.allNonPrelude {
		found := false
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if found || n == nil {
				return true
			}
			if n.Kind == ast.KindEnumDeclaration && n.Name() != nil {
				nm := n.Name().Text()
				if nm == base || nm == firstSeg || nm == lastSeg {
					found = true
					return true
				}
			}
			n.ForEachChild(walk)
			return false
		}
		f.AsNode().ForEachChild(walk)
		if found {
			return true
		}
	}
	return false
}

func (c *hirCompiler) classifyUpstreamLiteralScalarMismatch(d *ast.Diagnostic, sf *ast.SourceFile, topMsg string) (string, string) {
	if d == nil || (d.Code() != 2322 && d.Code() != 2345) {
		return "", ""
	}
	var quoted []string
	for i := 0; i < len(topMsg); i++ {
		if topMsg[i] != '\'' {
			continue
		}
		end := strings.IndexByte(topMsg[i+1:], '\'')
		if end < 0 {
			break
		}
		quoted = append(quoted, topMsg[i+1:i+1+end])
		i = i + 1 + end
	}
	if len(quoted) != 2 {
		return "", ""
	}
	src, dst := strings.TrimSpace(quoted[0]), strings.TrimSpace(quoted[1])
	if !tsfgScalarTypes[dst] || dst == "bool" {
		return "", ""
	}
	// Check whether src is a numeric literal string (e.g. "128", "-1", "1.5", "65520", "2147483648"),
	// or widened 'number' from a numeric literal expression in the AST at d.Pos().
	classifyRawLit := func(rawTok string, negated bool) (string, string) {
		isHex := strings.HasPrefix(rawTok, "0x") || strings.HasPrefix(rawTok, "0X")
		isFloat := !isHex && strings.ContainsAny(rawTok, ".eE")
		if dst == "f16" || dst == "f32" || dst == "f64" {
			if _, _, ok := parseFloatLiteralToTarget(rawTok, negated, dst); !ok {
				return "r01-d-float-overflow", "r01-literals"
			}
			return "r01-d-scalar-type", "r01-conversions"
		}
		if _, isInt := tsfgIntScalars[dst]; isInt {
			if isFloat {
				return "r01-d-scalar-type", "r01-conversions"
			}
			return "r01-d-integer-range", "r01-literals"
		}
		return "", ""
	}
	numStr := src
	neg := false
	if strings.HasPrefix(numStr, "-") {
		neg = true
		numStr = numStr[1:]
	} else if strings.HasPrefix(numStr, "+") {
		numStr = numStr[1:]
	}
	isNumLitSrc := false
	if len(numStr) > 0 && numStr[0] >= '0' && numStr[0] <= '9' {
		if _, err := strconv.ParseFloat(src, 64); err == nil {
			isNumLitSrc = true
		}
	}
	if sf != nil {
		if node := findNodeAtPosition(sf, d.Pos()); node != nil {
			var expr *ast.Node
			for cur := node; cur != nil; cur = cur.Parent {
				switch cur.Kind {
				case ast.KindReturnStatement:
					expr = cur.AsReturnStatement().Expression
				case ast.KindVariableDeclaration:
					expr = cur.AsVariableDeclaration().Initializer
				case ast.KindParameter:
					expr = cur.AsParameterDeclaration().Initializer
				case ast.KindPropertyDeclaration:
					expr = cur.AsPropertyDeclaration().Initializer
				case ast.KindPropertyAssignment:
					expr = cur.AsPropertyAssignment().Initializer
				case ast.KindShorthandPropertyAssignment:
					expr = cur.AsShorthandPropertyAssignment().ObjectAssignmentInitializer
				case ast.KindBinaryExpression:
					if cur.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						expr = cur.AsBinaryExpression().Right
					}
				case ast.KindNumericLiteral, ast.KindPrefixUnaryExpression:
					expr = cur
				}
				if expr != nil {
					break
				}
			}
			if (src == "number" || isNumLitSrc) && expr != nil {
				litNeg := false
				litExpr := expr
				for litExpr != nil {
					if litExpr.Kind == ast.KindParenthesizedExpression {
						litExpr = litExpr.AsParenthesizedExpression().Expression
						continue
					}
					if litExpr.Kind == ast.KindPrefixUnaryExpression {
						pu := litExpr.AsPrefixUnaryExpression()
						if pu.Operator == ast.KindMinusToken {
							litNeg = !litNeg
							litExpr = pu.Operand
							continue
						}
						if pu.Operator == ast.KindPlusToken {
							litExpr = pu.Operand
							continue
						}
					}
					break
				}
				if litExpr != nil && litExpr.Kind == ast.KindNumericLiteral {
					rawTok := trimmedNodeText(sf, litExpr)
					return classifyRawLit(rawTok, litNeg)
				}
			}
		}
	}
	if isNumLitSrc {
		return classifyRawLit(numStr, neg)
	}
	if c.isDeclaredEnumTypeText(src) {
		return "r01-d-scalar-type", "r01-conversions"
	}
	return "", ""
}

func hasAstDecoratorName(node *ast.Node, target string) bool {
	if node == nil {
		return false
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr != nil && expr.Kind == ast.KindIdentifier && expr.Text() == target {
			return true
		}
	}
	return false
}

func classifyUpstreamScalarMismatch(d *ast.Diagnostic, topMsg string) (isBoolNum bool, isScalarPair bool) {
	if d == nil {
		return false, false
	}
	switch d.Code() {
	case 2322, 2345, 2352, 2367, 2415, 2416, 2420, 2430, 2326, 2365, 2678:
	default:
		return false, false
	}
	isIdentChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
	}
	checkMsg := func(msg string) (bool, bool) {
		hasBool := false
		hasNeverTarget := strings.Contains(msg, "to type 'never'") || strings.Contains(msg, "parameter of type 'never'")
		numScalars := map[string]bool{}
		// Inspect tokens inside single-quoted type snippets ('...').
		for i := 0; i < len(msg); i++ {
			if msg[i] != '\'' {
				continue
			}
			end := strings.IndexByte(msg[i+1:], '\'')
			if end < 0 {
				break
			}
			snip := msg[i+1 : i+1+end]
			i = i + 1 + end
			for j := 0; j < len(snip); {
				if !isIdentChar(snip[j]) {
					j++
					continue
				}
				k := j
				for k < len(snip) && isIdentChar(snip[k]) {
					k++
				}
				tok := snip[j:k]
				j = k
				if tok == "boolean" || tok == "bool" {
					hasBool = true
				} else if tok == "number" {
					numScalars["number"] = true
				} else if tsfgScalarTypes[tok] && tok != "bool" {
					numScalars[tok] = true
				}
			}
		}
		if hasBool && len(numScalars) > 0 {
			return true, false
		}
		if hasNeverTarget && len(numScalars) > 0 {
			return false, true
		}
		if len(numScalars) >= 2 {
			// `number` and `f64` are synonyms; distinct numeric widths are mismatches.
			if len(numScalars) == 2 && numScalars["number"] && numScalars["f64"] {
				return false, false
			}
			return false, true
		}
		return false, false
	}
	if bn, sp := checkMsg(topMsg); bn || sp {
		return bn, sp
	}
	var walkChain func(chain []*ast.Diagnostic) (bool, bool)
	walkChain = func(chain []*ast.Diagnostic) (bool, bool) {
		for _, sub := range chain {
			if sub == nil {
				continue
			}
			if bn, sp := checkMsg(sub.Localize(locale.Default)); bn || sp {
				return bn, sp
			}
			if bn, sp := walkChain(sub.MessageChain()); bn || sp {
				return bn, sp
			}
		}
		return false, false
	}
	return walkChain(d.MessageChain())
}

func (c *hirCompiler) addError(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node) {
	if (node == nil || (file != nil && ast.GetSourceFileOfNode(node) != file)) &&
		c.compatFallbackNode != nil && (file == nil || ast.GetSourceFileOfNode(c.compatFallbackNode) == file) {
		node = c.compatFallbackNode
	}
	c.appendDiag(makeHirDiag(code, ruleID, phase, msg, file, node, 0))
}

func unwrapOuterParens(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		matchedEnd := false
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(', '<', '[':
				depth++
			case '>':
				if i > 0 && s[i-1] == '-' {
					continue
				}
				depth--
			case ')', ']':
				depth--
				if depth == 0 && i == len(s)-1 {
					matchedEnd = true
				}
			}
			if depth == 0 && i < len(s)-1 {
				break
			}
		}
		if !matchedEnd {
			break
		}
		s = s[1 : len(s)-1]
	}
	return s
}

func formatFnSigType(params []string, ret string) string {
	if len(splitUnionTopLevel(ret)) > 1 {
		return "fn(" + strings.Join(params, ",") + ")->(" + ret + ")"
	}
	return "fn(" + strings.Join(params, ",") + ")->" + ret
}

func canonicalUnion(parts []string) string {
	seen := map[string]bool{}
	var uniq []string
	for _, p := range parts {
		for _, sub := range splitUnionTopLevel(p) {
			if sub != "" && !seen[sub] {
				seen[sub] = true
				uniq = append(uniq, sub)
			}
		}
	}
	if len(uniq) == 0 {
		return "unknown"
	}
	sort.Strings(uniq)
	return strings.Join(uniq, "|")
}

func sortAndDedupDiags(ds []tsfgHirDiagnostic) []tsfgHirDiagnostic {
	sort.SliceStable(ds, func(i, j int) bool {
		a, b := ds[i], ds[j]
		if a.Span.File != b.Span.File {
			return a.Span.File < b.Span.File
		}
		if a.Span.Start != b.Span.Start {
			return a.Span.Start < b.Span.Start
		}
		if a.Span.End != b.Span.End {
			return a.Span.End < b.Span.End
		}
		return a.Code < b.Code
	})
	if len(ds) <= 1 {
		return ds
	}
	type diagKey struct {
		file  string
		start int
		end   int
		code  string
		msg   string
	}
	seen := make(map[diagKey]bool, len(ds))
	dedup := ds[:0]
	for _, d := range ds {
		k := diagKey{file: d.Span.File, start: d.Span.Start, end: d.Span.End, code: d.Code, msg: d.Message}
		if seen[k] {
			continue
		}
		seen[k] = true
		dedup = append(dedup, d)
	}
	return dedup
}

func (c *hirCompiler) sortDiags() {
	rootDs := append([]tsfgHirDiagnostic(nil), c.rootDiags...)
	otherDs := append([]tsfgHirDiagnostic(nil), c.otherDiags...)
	for _, d := range c.diags {
		if c.isRootDiagFile(d.Span.File) {
			rootDs = append(rootDs, d)
		} else {
			otherDs = append(otherDs, d)
		}
	}
	rootDs = sortAndDedupDiags(rootDs)
	otherDs = sortAndDedupDiags(otherDs)
	c.rootDiags = nil
	c.otherDiags = nil
	if len(rootDs) >= tsfgMaxDiagnostics {
		c.diags = rootDs[:tsfgMaxDiagnostics]
		return
	}
	need := tsfgMaxDiagnostics - len(rootDs)
	if need > len(otherDs) {
		need = len(otherDs)
	}
	c.diags = sortAndDedupDiags(append(rootDs, otherDs[:need]...))
}

func (c *hirCompiler) resolveSymbol(sym *ast.Symbol) *ast.Symbol {
	if sym == nil {
		return nil
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := c.check.GetAliasedSymbol(sym); aliased != nil {
			return aliased
		}
	}
	return sym
}

func hasExportModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsExport != 0
}

func hasDefaultModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsDefault != 0
}

func hasStaticModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsStatic != 0
}

func hasReadonlyModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsReadonly != 0
}

func hasOverrideModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsOverride != 0
}

// isOwnedPreludeSymbol verifies that sym's declarations all originate in tsfgUnifiedPreludePath,
// preventing user-defined local functions from spoofing tsfg compile-time decorators.
func isOwnedPreludeSymbol(check *checker.Checker, ident *ast.Node) bool {
	if check == nil || ident == nil {
		return false
	}
	sym := check.GetSymbolAtLocation(ident)
	if sym == nil {
		return false
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := check.GetAliasedSymbol(sym); aliased != nil {
			sym = aliased
		}
	}
	if sym == nil || len(sym.Declarations) == 0 {
		return false
	}
	for _, decl := range sym.Declarations {
		sf := ast.GetSourceFileOfNode(decl)
		if sf == nil || !isTsfgPreludePath(sf.FileName()) {
			return false
		}
	}
	return true
}

func extractOwnedDecorators(check *checker.Checker, node *ast.Node) ([]string, map[string]*ast.Node) {
	var names []string
	args := map[string]*ast.Node{}
	if node == nil {
		return names, args
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil {
			continue
		}
		var callee *ast.Node
		var firstArg *ast.Node
		isCall := false
		if expr.Kind == ast.KindIdentifier {
			callee = expr
		} else if expr.Kind == ast.KindCallExpression {
			isCall = true
			ce := expr.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier {
				callee = ce.Expression
				if ce.Arguments != nil && len(ce.Arguments.Nodes) > 0 {
					firstArg = ce.Arguments.Nodes[0]
				}
			}
		}
		if callee == nil || !isOwnedPreludeSymbol(check, callee) {
			continue
		}
		name := callee.Text()
		if isCall && name != "gpu_kernel" {
			continue // only @gpu_kernel accepts call arguments
		}
		if name == "tsfgValue" {
			name = "value"
		} else if name == "tsfgComponent" {
			name = "component"
		}
		names = append(names, name)
		if firstArg != nil {
			args[name] = firstArg
		}
	}
	return names, args
}

func hasDecorator(names []string, target string) bool {
	return slices.Contains(names, target)
}

func (c *hirCompiler) validateNodeDecorators(sf *ast.SourceFile, node *ast.Node, targetKind string) ([]string, map[string]*ast.Node) {
	names, args := extractOwnedDecorators(c.check, node)
	if node == nil {
		return names, args
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		var callee *ast.Node
		isCall := false
		if expr != nil {
			if expr.Kind == ast.KindIdentifier {
				callee = expr
			} else if expr.Kind == ast.KindCallExpression && expr.AsCallExpression().Expression != nil && expr.AsCallExpression().Expression.Kind == ast.KindIdentifier {
				callee = expr.AsCallExpression().Expression
				isCall = true
			}
		}
		if callee == nil || !isOwnedPreludeSymbol(c.check, callee) {
			dText := trimmedNodeText(sf, dec)
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				fmt.Sprintf("unsupported or shadowed decorator '%s'; only tsfg prelude decorators (@value, @component, @system, @gpu_kernel, @abi) are supported", dText), sf, dec)
		} else if isCall && callee.Text() != "gpu_kernel" {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				fmt.Sprintf("decorator '@%s' does not accept call arguments", callee.Text()), sf, dec)
		}
	}
	switch targetKind {
	case "class":
		if hasDecorator(names, "value") && hasDecorator(names, "component") {
			c.addError("r01-conflicting-decorators", "r01-decorators", "types",
				"a class cannot combine both @value and @component decorators", sf, node)
		}
		if hasDecorator(names, "system") {
			c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
				"@system can only decorate top-level functions, not classes", sf, node)
		}
		if hasDecorator(names, "gpu_kernel") {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
				"@gpu_kernel can only decorate top-level functions, not classes", sf, node)
		}
	case "function":
		if hasDecorator(names, "system") && hasDecorator(names, "gpu_kernel") {
			c.addError("r01-conflicting-decorators", "r01-decorators", "types",
				"a function cannot combine both @system and @gpu_kernel decorators", sf, node)
		}
		if hasDecorator(names, "value") || hasDecorator(names, "component") {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@value and @component can only decorate classes, not functions", sf, node)
		}
	case "member":
		if len(names) > 0 {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"tsfg compile-time decorators are not supported on class members", sf, node)
		}
	}
	return names, args
}

func (c *hirCompiler) internStructLit(fields []tsfgHirField) string {
	return c.internStructLitWithOpenVal(fields, nil, "")
}

func (c *hirCompiler) internStructLitWithMethods(fields []tsfgHirField, methods []tsfgHirMethodSlot) string {
	return c.internStructLitWithOpenVal(fields, methods, "")
}

func (c *hirCompiler) internStructLitWithOpenVal(fields []tsfgHirField, methods []tsfgHirMethodSlot, openRecordVal string) string {
	sorted := make([]tsfgHirField, len(fields))
	copy(sorted, fields)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	sortedMethods := make([]tsfgHirMethodSlot, len(methods))
	copy(sortedMethods, methods)
	sort.Slice(sortedMethods, func(i, j int) bool {
		if sortedMethods[i].Kind != sortedMethods[j].Kind {
			return sortedMethods[i].Kind < sortedMethods[j].Kind
		}
		return sortedMethods[i].Name < sortedMethods[j].Name
	})
	keyParts := make([]string, 0, len(sorted)+len(sortedMethods)+1)
	for _, f := range sorted {
		opt := ""
		if f.Optional {
			opt = "?"
		}
		ro := ""
		if f.Readonly {
			ro = "ro:"
		}
		keyParts = append(keyParts, ro+f.Name+opt+":"+f.Type)
	}
	for _, m := range sortedMethods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		keyParts = append(keyParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	if openRecordVal != "" {
		keyParts = append(keyParts, "[string]:"+openRecordVal)
	}
	key := "{" + strings.Join(keyParts, ";") + "}"
	if existing, ok := c.structLits[key]; ok {
		return existing.ID
	}
	id := fmt.Sprintf("struct_lit:%s", sha256Prefixed("tsfg.struct_lit.v1\x00", key)[7:19])
	td := &tsfgHirTypeDecl{
		ID:            id,
		Name:          "__Struct_" + id[11:],
		Kind:          "struct_lit",
		NumericTypeID: c.nextTypeID,
		LayoutHash:    sha256Prefixed("tsfg.layout.v1\x00", key),
	}
	c.nextTypeID++
	for i, f := range sorted {
		f.Index = i
		td.Fields = append(td.Fields, f)
	}
	for i, m := range sortedMethods {
		m.VtableSlot = i
		td.Methods = append(td.Methods, m)
	}
	c.structLits[key] = td
	c.typeByID[id] = td
	if openRecordVal != "" {
		c.structLitOpenVal[id] = openRecordVal
	}
	if !strings.Contains(key, "__tsfg_mtp_") {
		c.types = append(c.types, td)
	}
	return id
}

func (c *hirCompiler) emptyObjectTypeID() string {
	return c.internStructLit(nil)
}

func (c *hirCompiler) ensureBuiltinErrorType(sym *ast.Symbol) *tsfgHirTypeDecl {
	const errID = "class:tsfg:Error"
	const ctorID = "ctor:tsfg:Error"
	if existing, ok := c.typeByID[errID]; ok {
		if sym != nil {
			c.typeBySym[sym] = existing
		}
		return existing
	}
	sp := tsfgHirSpan{File: tsfgUnifiedPreludePath}
	td := &tsfgHirTypeDecl{
		ID:            errID,
		Name:          "Error",
		Kind:          "class",
		ModulePath:    tsfgUnifiedPreludePath,
		NumericTypeID: c.nextTypeID,
		ConstructorID: ctorID,
		LayoutHash:    sha256Prefixed("tsfg.layout.v1\x00", "class:tsfg:Error{name:string;message:string}"),
		Fields: []tsfgHirField{
			{Name: "name", Type: "string", Index: 0},
			{Name: "message", Type: "string", Index: 1},
		},
	}
	c.nextTypeID++
	c.typeByID[errID] = td
	if sym != nil {
		c.typeBySym[sym] = td
	}
	c.types = append(c.types, td)
	if _, hasCtor := c.fnByID[ctorID]; !hasCtor {
		msgParam := &tsfgHirExpr{Kind: "local", Type: "string|undefined", Name: "message", Span: sp}
		msgInit := &tsfgHirExpr{
			Kind: "ternary", Type: "string",
			Cond: &tsfgHirExpr{
				Kind: "binary", Op: "===", Type: "bool",
				Left:  msgParam,
				Right: &tsfgHirExpr{Kind: "undef", Type: "undefined", Span: sp},
				Span:  sp,
			},
			Then: &tsfgHirExpr{Kind: "str_lit", Type: "string", StrVal: "", Span: sp},
			Else: &tsfgHirExpr{Kind: "cast", Type: "string", Left: msgParam, Span: sp},
			Span: sp,
		}
		ctorFn := &tsfgHirFunction{
			ID:         ctorID,
			Name:       "Error#constructor",
			Kind:       "constructor",
			ModulePath: tsfgUnifiedPreludePath,
			OwnerClass: errID,
			Params: []tsfgHirParam{
				{Name: "this", Type: errID, Span: sp},
				{Name: "message", Type: "string|undefined", Span: sp},
			},
			ReturnType:        "void",
			SignatureKey:      "Error#constructor(class:tsfg:Error,string|undefined)->void",
			SignatureHash:     sha256Prefixed("tsfg.sig.v1\x00", "Error#constructor(class:tsfg:Error,string|undefined)->void"),
			CaptureLayoutHash: sha256Prefixed("tsfg.capture.v1\x00top-level:0"),
			Body: []tsfgHirStmt{
				{
					Kind: "expr",
					Expr: &tsfgHirExpr{
						Kind: "prop_set", Type: "string", Op: "=", Name: "name", OwnerType: errID, FieldIndex: 0,
						Receiver: &tsfgHirExpr{Kind: "this", Type: errID, Span: sp},
						Right:    &tsfgHirExpr{Kind: "str_lit", Type: "string", StrVal: "Error", Span: sp},
						Span:     sp,
					},
					Span: sp,
				},
				{
					Kind: "expr",
					Expr: &tsfgHirExpr{
						Kind: "prop_set", Type: "string", Op: "=", Name: "message", OwnerType: errID, FieldIndex: 1,
						Receiver: &tsfgHirExpr{Kind: "this", Type: errID, Span: sp},
						Right:    msgInit,
						Span:     sp,
					},
					Span: sp,
				},
			},
			Effects: []string{"managed_ref"},
			Span:    sp,
		}
		c.fnByID[ctorID] = ctorFn
		c.functions = append(c.functions, ctorFn)
	}
	return td
}

func isAmbientNode(n *ast.Node) bool {
	if n == nil {
		return false
	}
	if sf := ast.GetSourceFileOfNode(n); sf != nil && strings.HasSuffix(strings.ToLower(sf.FileName()), ".d.ts") {
		return true
	}
	for cur := n; cur != nil; cur = cur.Parent {
		if cur.ModifierFlags()&ast.ModifierFlagsAmbient != 0 {
			return true
		}
	}
	return false
}

func unwrapModuleBody(md *ast.ModuleDeclaration, nsPrefix string) ([]*ast.Node, string) {
	sub := nsPrefix
	cur := md
	for cur != nil {
		if cur.Name() != nil && cur.Name().Kind == ast.KindIdentifier {
			if sub != "" {
				sub = sub + "." + cur.Name().Text()
			} else {
				sub = cur.Name().Text()
			}
		}
		if cur.Body == nil {
			return nil, sub
		}
		if cur.Body.Kind == ast.KindModuleBlock {
			return cur.Body.AsModuleBlock().Statements.Nodes, sub
		}
		if cur.Body.Kind == ast.KindModuleDeclaration {
			cur = cur.Body.AsModuleDeclaration()
			continue
		}
		return nil, sub
	}
	return nil, sub
}

func (c *hirCompiler) collectReadableTypeProps(td *tsfgHirTypeDecl) []tsfgHirField {
	if td == nil {
		return nil
	}
	c.ensureTypePopulated(td)
	out := make([]tsfgHirField, 0, len(td.Fields)+len(td.Methods))
	seen := map[string]bool{}
	for _, f := range td.Fields {
		if strings.HasPrefix(f.Name, "#") {
			continue
		}
		seen[f.Name] = true
		out = append(out, f)
	}
	// Prototype accessors on classes / @value / @component types are non-enumerable
	// and are NOT copied by object spread (`{ ...inst }`). Own object-literal and
	// interface getters remain enumerable own properties.
	isClassLike := td.Kind == "class" || td.Kind == "value" || td.Kind == "component"
	if !isClassLike {
		if baseID := c.readonlyViewBase[td.ID]; baseID != "" {
			if baseTD := c.typeByID[baseID]; baseTD != nil {
				isClassLike = baseTD.Kind == "class" || baseTD.Kind == "value" || baseTD.Kind == "component"
			}
		}
	}
	if !isClassLike {
		for _, m := range td.Methods {
			if m.Kind != "getter" || strings.HasPrefix(m.Name, "#") || seen[m.Name] {
				continue
			}
			gt := m.ReturnType
			if gFn := c.fnByID[m.FunctionID]; gFn != nil {
				if r := c.ensureFunctionReturnType(gFn); r != "" && r != "unknown" {
					gt = r
				}
			}
			if gt == "" {
				gt = "unknown"
			}
			seen[m.Name] = true
			out = append(out, tsfgHirField{
				Name:     m.Name,
				Type:     gt,
				Readonly: c.findMethod(td, m.Name, "setter") == nil,
			})
		}
	}
	return out
}

func (c *hirCompiler) ensureTypePopulated(td *tsfgHirTypeDecl) {
	if td == nil || c.populatedType[td.ID] || c.populatingType[td.ID] {
		return
	}
	if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
		baseTD := c.typeByID[baseID]
		if baseTD == nil || c.populatingType[baseID] {
			return
		}
		c.ensureTypePopulated(baseTD)
		c.populateReadonlyView(td, baseTD)
		return
	}
	decl := c.classDeclByTypeID[td.ID]
	if decl == nil {
		return
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil {
		return
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = c.classLitSubst[td.ID]
	defer func() { c.activeLitSubst = prevLit }()
	switch decl.Kind {
	case ast.KindClassDeclaration:
		c.populateSingleClassHeader(sf, decl, td, c.classTypeSubst[td.ID], c.classCheckSubst[td.ID])
	case ast.KindInterfaceDeclaration:
		c.populateSingleInterfaceHeader(sf, decl, td, c.classTypeSubst[td.ID], c.classCheckSubst[td.ID])
	}
}

func (c *hirCompiler) populateReadonlyView(roTD, baseTD *tsfgHirTypeDecl) {
	if roTD == nil || baseTD == nil || c.populatedType[roTD.ID] || c.populatingType[roTD.ID] {
		return
	}
	c.populatingType[roTD.ID] = true
	defer delete(c.populatingType, roTD.ID)
	isDeep := strings.HasPrefix(roTD.ID, "ro:deep:")
	roTD.Fields = make([]tsfgHirField, len(baseTD.Fields))
	for i, f := range baseTD.Fields {
		f.Readonly = true
		if isDeep && f.Type != "" {
			f.Type = c.makeDeepReadonlyType(f.Type, 0)
		}
		roTD.Fields[i] = f
	}
	roTD.Methods = nil
	for _, m := range baseTD.Methods {
		if m.Kind == "setter" || m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
			continue
		}
		slot := m
		if fn := c.fnByID[m.FunctionID]; fn != nil && len(slot.ParamTypes) == 0 && len(fn.Params) > 1 {
			for pi := 1; pi < len(fn.Params); pi++ {
				slot.ParamTypes = append(slot.ParamTypes, fn.Params[pi].Type)
			}
			if slot.ReturnType == "" {
				slot.ReturnType = c.ensureFunctionReturnType(fn)
			}
		}
		if isDeep && slot.ReturnType != "" {
			slot.ReturnType = c.makeDeepReadonlyType(slot.ReturnType, 0)
		}
		roTD.Methods = append(roTD.Methods, slot)
	}
	if ov := c.structLitOpenVal[baseTD.ID]; ov != "" {
		if isDeep {
			c.structLitOpenVal[roTD.ID] = c.makeDeepReadonlyType(ov, 0)
		} else {
			c.structLitOpenVal[roTD.ID] = ov
		}
	}
	var lParts []string
	if isDeep {
		lParts = append(lParts, "ro:deep:"+baseTD.Name)
	} else {
		lParts = append(lParts, "ro:"+baseTD.Name)
	}
	for _, f := range roTD.Fields {
		lParts = append(lParts, fmt.Sprintf("%d:%s:%s:true:%v", f.Index, f.Name, f.Type, f.Optional))
	}
	for _, m := range roTD.Methods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		lParts = append(lParts, fmt.Sprintf("m:%d:%s:%s%s(%s)->%s", m.VtableSlot, m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	roTD.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
	c.populatedType[roTD.ID] = true
}

const (
	tsfgMaxTypeStringLen    = 8192
	tsfgMaxTypeResolveSteps = 4096
)

func (c *hirCompiler) checkTypeStringBudget(res string, node *ast.Node) string {
	if len(res) > tsfgMaxTypeStringLen {
		if !c.typeBudgetReported {
			c.typeBudgetReported = true
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("expanded type expression exceeded maximum size budget (%d bytes)", tsfgMaxTypeStringLen), ast.GetSourceFileOfNode(node), node)
		}
		return "unknown"
	}
	return res
}

// resolveTypeNode resolves an explicit AST TypeNode into a canonical tsfg type string
// while preserving fixed-width scalars (i8..u64, isize, usize, f16, f32, f64, bool),
// ReadSpan<T>, Span<T>, StringView, Handle<T>, Array<T>, Map<K,V>, Set<T>, tuples, unions, and nominal classes.
func (c *hirCompiler) resolveTypeNode(node *ast.Node, subst map[string]string, depth int) string {
	if node == nil {
		return "unknown"
	}
	if c.typeResolveDepth == 0 {
		c.typeResolveSteps = 0
		c.typeBudgetReported = false
	}
	c.typeResolveDepth++
	defer func() { c.typeResolveDepth-- }()
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = subst
	defer func() { c.activeTypeSubst = prevTS }()
	c.typeResolveSteps++
	if c.typeResolveSteps > tsfgMaxTypeResolveSteps {
		if !c.typeBudgetReported {
			c.typeBudgetReported = true
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("type expression exceeded maximum expansion budget (%d steps)", tsfgMaxTypeResolveSteps), ast.GetSourceFileOfNode(node), node)
		}
		return "unknown"
	}
	if depth > 64 {
		c.addError("r01-generic-budget", "r01-generics", "types",
			"type expression exceeded maximum resolution nesting depth (64)", ast.GetSourceFileOfNode(node), node)
		return "unknown"
	}
	switch node.Kind {
	case ast.KindParenthesizedType:
		return c.resolveTypeNode(node.AsParenthesizedTypeNode().Type, subst, depth+1)
	case ast.KindNumberKeyword:
		return "f64"
	case ast.KindBooleanKeyword:
		return "bool"
	case ast.KindStringKeyword:
		return "string"
	case ast.KindVoidKeyword:
		return "void"
	case ast.KindUndefinedKeyword:
		return "undefined"
	case ast.KindNullKeyword:
		return "null"
	case ast.KindNeverKeyword:
		return "never"
	case ast.KindUnknownKeyword:
		return "unknown"
	case ast.KindObjectKeyword:
		return c.emptyObjectTypeID()
	case ast.KindTypeQuery:
		tq := node.AsTypeQueryNode()
		if qt, ok := c.resolveTypeQueryEntity(tq.ExprName, subst, depth); ok {
			return qt
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindLiteralType:
		lt := node.AsLiteralTypeNode()
		if lt.Literal != nil {
			switch lt.Literal.Kind {
			case ast.KindNullKeyword:
				return "null"
			case ast.KindTrueKeyword, ast.KindFalseKeyword:
				return "bool"
			case ast.KindStringLiteral:
				return "string"
			case ast.KindNumericLiteral:
				sf := ast.GetSourceFileOfNode(lt.Literal)
				if sf != nil {
					raw := trimmedNodeText(sf, lt.Literal)
					if bi, ok := parseExactIntLiteral(raw, false); ok && bi.IsInt64() {
						v := bi.Int64()
						if v >= -2147483648 && v <= 2147483647 {
							return "i32"
						}
					}
				}
				return "f64"
			case ast.KindPrefixUnaryExpression:
				pu := lt.Literal.AsPrefixUnaryExpression()
				neg := pu.Operator == ast.KindMinusToken
				sf := ast.GetSourceFileOfNode(pu.Operand)
				if sf != nil && pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral {
					raw := trimmedNodeText(sf, pu.Operand)
					if bi, ok := parseExactIntLiteral(raw, neg); ok && bi.IsInt64() {
						v := bi.Int64()
						if v >= -2147483648 && v <= 2147483647 {
							return "i32"
						}
					}
				}
				return "f64"
			}
		}
		return "unknown"
	case ast.KindArrayType:
		elem := c.resolveTypeNode(node.AsArrayTypeNode().ElementType, subst, depth+1)
		return c.checkTypeStringBudget("Array<"+elem+">", node)
	case ast.KindTypeOperator:
		to := node.AsTypeOperatorNode()
		if to.Operator == ast.KindReadonlyKeyword {
			res := c.resolveTypeNode(to.Type, subst, depth+1)
			if el, ok := parseGenericTypeArg(res, "Array"); ok {
				return c.checkTypeStringBudget("ReadonlyArray<"+el+">", node)
			}
			if strings.HasPrefix(res, "[") && strings.HasSuffix(res, "]") {
				return c.checkTypeStringBudget("ro:"+res, node)
			}
			return res
		}
		if to.Operator == ast.KindKeyOfKeyword {
			if res, ok := c.resolveKeyOfType(to.Type, subst, depth+1); ok {
				return res
			}
		}
		if ct := c.check.GetTypeFromTypeNode(node); ct != nil {
			return c.resolveCheckerType(ct, nil, depth+1)
		}
		return "unknown"
	case ast.KindConditionalType:
		return c.resolveConditionalType(node.AsConditionalTypeNode(), subst, depth+1)
	case ast.KindMappedType:
		return c.resolveMappedType(node.AsMappedTypeNode(), subst, depth+1)
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		parts := make([]string, 0, len(ut.Types.Nodes))
		seen := map[string]bool{}
		for _, member := range ut.Types.Nodes {
			t := c.resolveTypeNode(member, subst, depth+1)
			for _, sub := range splitUnionTopLevel(t) {
				if !seen[sub] {
					seen[sub] = true
					parts = append(parts, sub)
				}
			}
		}
		sort.Strings(parts)
		return c.checkTypeStringBudget(strings.Join(parts, "|"), node)
	case ast.KindOptionalType:
		return addUndefinedUnion(c.resolveTypeNode(node.AsOptionalTypeNode().Type, subst, depth+1))
	case ast.KindTupleType:
		tt := node.AsTupleTypeNode()
		elems := make([]string, 0, len(tt.Elements.Nodes))
		for _, el := range tt.Elements.Nodes {
			if el.Kind == ast.KindNamedTupleMember {
				ntm := el.AsNamedTupleMember()
				et := c.resolveTypeNode(ntm.Type, subst, depth+1)
				if ntm.QuestionToken != nil {
					et = addUndefinedUnion(et)
				}
				elems = append(elems, et)
			} else {
				elems = append(elems, c.resolveTypeNode(el, subst, depth+1))
			}
		}
		return c.checkTypeStringBudget("["+strings.Join(elems, ",")+"]", node)
	case ast.KindFunctionType:
		ft := node.AsFunctionTypeNode()
		ftParams := runtimeParamNodes(ft.Parameters)
		ps := make([]string, 0, len(ftParams))
		for _, p := range ftParams {
			pd := p.AsParameterDeclaration()
			pt := c.resolveTypeNode(pd.Type, subst, depth+1)
			if pd.QuestionToken != nil {
				pt = addUndefinedUnion(pt)
			}
			ps = append(ps, pt)
		}
		rt := c.resolveTypeNode(ft.Type, subst, depth+1)
		return c.checkTypeStringBudget(formatFnSigType(ps, rt), node)
	case ast.KindTypeLiteral:
		// Structural inline object type (`{ x: f32, y?: i8, get val(): i8, foo(): i8 }`):
		// lower AST properties, methods, getters, and setters directly via resolveTypeNode
		// so fixed-width scalars NEVER erase to f64 through TS checker's `type f32 = number`!
		tl := node.AsTypeLiteralNode()
		var fields []tsfgHirField
		var methods []tsfgHirMethodSlot
		fieldLits := map[string][]string{}
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				switch m.Kind {
				case ast.KindPropertySignature:
					ps := m.AsPropertySignatureDeclaration()
					fname, ok := safePropNameText(ps.Name())
					if !ok {
						continue
					}
					ft := c.resolveTypeNode(ps.Type, subst, depth+1)
					if ps.QuestionToken() != nil {
						ft = addUndefinedUnion(ft)
					}
					if tags, okLit := c.extractTypeNodeLiteralTags(ps.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
						fieldLits[fname] = tags
					}
					fields = append(fields, tsfgHirField{
						Name:     fname,
						Type:     ft,
						Readonly: hasReadonlyModifier(m),
						Optional: ps.QuestionToken() != nil,
						Span:     nodeHirSpan(ast.GetSourceFileOfNode(m), m),
					})
				case ast.KindMethodSignature:
					ms := m.AsMethodSignatureDeclaration()
					mname, ok := safePropNameText(ms.Name())
					if !ok {
						continue
					}
					if ms.TypeParameters != nil && len(ms.TypeParameters.Nodes) > 0 {
						c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
							fmt.Sprintf("generic type-literal method '%s' cannot be dynamically dispatched in tsfg", mname), ast.GetSourceFileOfNode(m), m)
						continue
					}
					var pTypes []string
					for _, p := range runtimeParamNodes(ms.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, subst, depth+1)
						}
						if pd.QuestionToken != nil {
							pt = addUndefinedUnion(pt)
						}
						pTypes = append(pTypes, pt)
					}
					retT := "void"
					if ms.Type != nil {
						retT = c.resolveTypeNode(ms.Type, subst, depth+1)
					}
					methods = append(methods, tsfgHirMethodSlot{
						Name:       mname,
						Kind:       "method",
						Optional:   ms.QuestionToken() != nil,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				case ast.KindGetAccessor:
					ga := m.AsGetAccessorDeclaration()
					if mname, ok := safePropNameText(ga.Name()); ok {
						retT := "unknown"
						if ga.Type != nil {
							retT = c.resolveTypeNode(ga.Type, subst, depth+1)
						}
						methods = append(methods, tsfgHirMethodSlot{
							Name:       mname,
							Kind:       "getter",
							ReturnType: retT,
						})
					}
				case ast.KindCallSignature:
					cs := m.AsCallSignatureDeclaration()
					if cs.TypeParameters != nil && len(cs.TypeParameters.Nodes) > 0 {
						c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
							"generic call signature cannot be dynamically dispatched in tsfg", ast.GetSourceFileOfNode(m), m)
						continue
					}
					var pTypes []string
					for _, p := range runtimeParamNodes(cs.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, subst, depth+1)
						}
						if pd.QuestionToken != nil {
							pt = addUndefinedUnion(pt)
						}
						pTypes = append(pTypes, pt)
					}
					retT := "void"
					if cs.Type != nil {
						retT = c.resolveTypeNode(cs.Type, subst, depth+1)
					}
					methods = append(methods, tsfgHirMethodSlot{
						Name:       "__call__",
						Kind:       "call_sig",
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				case ast.KindSetAccessor:
					sa := m.AsSetAccessorDeclaration()
					if mname, ok := safePropNameText(sa.Name()); ok {
						var pTypes []string
						for _, p := range runtimeParamNodes(sa.Parameters) {
							pd := p.AsParameterDeclaration()
							pt := "unknown"
							if pd.Type != nil {
								pt = c.resolveTypeNode(pd.Type, subst, depth+1)
							}
							pTypes = append(pTypes, pt)
						}
						methods = append(methods, tsfgHirMethodSlot{
							Name:       mname,
							Kind:       "setter",
							ParamTypes: pTypes,
							ReturnType: "void",
						})
					}
				}
			}
		}
		if len(fields) > 0 || len(methods) > 0 {
			id := c.internStructLitWithMethods(fields, methods)
			c.recordTypeFieldLiterals(id, fields, fieldLits)
			return id
		}
		return c.emptyObjectTypeID()
	case ast.KindIntersectionType:
		it := node.AsIntersectionTypeNode()
		memberTypes := make([]string, 0, len(it.Types.Nodes))
		for _, member := range it.Types.Nodes {
			mt := c.resolveTypeNode(member, subst, depth+1)
			if mt == "" || mt == "unknown" {
				continue
			}
			memberTypes = append(memberTypes, mt)
		}
		if res := c.intersectResolvedMembers(memberTypes, node, depth); res != "" {
			return res
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindIndexedAccessType:
		iat := node.AsIndexedAccessTypeNode()
		objT := c.resolveTypeNode(iat.ObjectType, subst, depth+1)
		if res := c.resolveIndexedAccessType(objT, iat.IndexType, subst, depth+1); res != "" {
			return res
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := entityNameText(tr.TypeName)
		if subst != nil {
			if mapped, ok := subst[refName]; ok {
				return mapped
			}
		}
		refSym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
		isPreludeRef := c.isPreludeSymbol(refSym)
		if isPreludeRef {
			if tsfgScalarTypes[refName] {
				return refName
			}
			if refName == "StringView" {
				return "StringView"
			}
			if refName == "Object" {
				return c.emptyObjectTypeID()
			}
			if refName == "Function" || refName == "CallableFunction" || refName == "NewableFunction" {
				return "Function"
			}
			if refName == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				return c.makeReadonlyType(inner, 0)
			}
			if refName == "DeepReadonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				return c.makeDeepReadonlyType(inner, 0)
			}
			if refName == "NonNullable" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				return removeNullishUnion(c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1))
			}
		}
		var typeArgs []string
		if tr.TypeArguments != nil {
			for _, ta := range tr.TypeArguments.Nodes {
				typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
			}
		}
		if isPreludeRef {
			switch refName {
			case "Array":
				if len(typeArgs) == 1 {
					return "Array<" + typeArgs[0] + ">"
				}
			case "ReadonlyArray":
				if len(typeArgs) == 1 {
					return "ReadonlyArray<" + typeArgs[0] + ">"
				}
			case "ReadSpan":
				if len(typeArgs) == 1 {
					return "ReadSpan<" + typeArgs[0] + ">"
				}
			case "Span":
				if len(typeArgs) == 1 {
					return "Span<" + typeArgs[0] + ">"
				}
			case "Handle":
				if len(typeArgs) == 1 {
					return "Handle<" + typeArgs[0] + ">"
				}
			case "Map":
				if len(typeArgs) == 2 {
					return "Map<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Error":
				if trSym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); trSym != nil && c.isPreludeSymbol(trSym) {
					return c.ensureBuiltinErrorType(trSym).ID
				}
			case "ReadonlyMap":
				if len(typeArgs) == 2 {
					return "ReadonlyMap<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Set":
				if len(typeArgs) == 1 {
					return "Set<" + typeArgs[0] + ">"
				}
			case "ReadonlySet":
				if len(typeArgs) == 1 {
					return "ReadonlySet<" + typeArgs[0] + ">"
				}
			case "Promise", "PromiseLike":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			case "Partial":
				if len(typeArgs) == 1 {
					var argNode *ast.Node
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
						argNode = tr.TypeArguments.Nodes[0]
					}
					if res, ok := c.makePartialOrRequiredType(typeArgs[0], true, argNode, subst, 0); ok {
						return res
					}
				}
			case "Required":
				if len(typeArgs) == 1 {
					var argNode *ast.Node
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
						argNode = tr.TypeArguments.Nodes[0]
					}
					if res, ok := c.makePartialOrRequiredType(typeArgs[0], false, argNode, subst, 0); ok {
						return res
					}
				}
			case "Record":
				if len(typeArgs) == 2 {
					if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
						if keys, allLit := c.extractLiteralStringKeySet(tr.TypeArguments.Nodes[0], subst, 0); allLit && len(keys) > 0 {
							sortedKeys := make([]string, 0, len(keys))
							for k := range keys {
								sortedKeys = append(sortedKeys, k)
							}
							sort.Strings(sortedKeys)
							fields := make([]tsfgHirField, len(sortedKeys))
							for i, k := range sortedKeys {
								fields[i] = tsfgHirField{Name: k, Type: typeArgs[1]}
							}
							return c.internStructLit(fields)
						}
					}
					return "Record<" + typeArgs[0] + "," + typeArgs[1] + ">"
				}
			case "Pick", "Omit":
				if len(typeArgs) == 2 && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
					if keys, allLit := c.extractLiteralStringKeySet(tr.TypeArguments.Nodes[1], subst, 0); allLit {
						if built, ok := c.resolvePickOrOmitType(typeArgs[0], keys, refName == "Omit"); ok {
							return built
						}
					}
				}
			case "StorageReadBuffer", "StorageBuffer", "UniformBuffer":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			case "Query":
				if len(typeArgs) == 1 {
					return "Query<" + typeArgs[0] + ">"
				}
			case "Read", "Write":
				if len(typeArgs) == 1 {
					return refName + "<" + typeArgs[0] + ">"
				}
			}
		}
		// Resolve symbol to check user type alias, enum, generic class, or nominal class/interface
		if resolved, ok := c.resolveNamedTypeSym(refSym, typeArgs, tr.TypeArguments, subst, depth); ok {
			return resolved
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	case ast.KindImportType:
		it := node.AsImportTypeNode()
		if it.Qualifier != nil {
			if it.IsTypeOf {
				if qt, ok := c.resolveTypeQueryEntity(it.Qualifier, subst, depth); ok {
					return qt
				}
			} else if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); sym != nil {
				var typeArgs []string
				if it.TypeArguments != nil {
					for _, ta := range it.TypeArguments.Nodes {
						typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
					}
				}
				if resolved, ok := c.resolveNamedTypeSym(sym, typeArgs, it.TypeArguments, subst, depth); ok {
					return resolved
				}
			}
		}
		t := c.check.GetTypeFromTypeNode(node)
		return c.resolveCheckerType(t, nil, depth+1)
	}
	t := c.check.GetTypeFromTypeNode(node)
	return c.resolveCheckerType(t, nil, depth+1)
}

func (c *hirCompiler) resolveTypeQueryEntity(exprName *ast.Node, subst map[string]string, depth int) (string, bool) {
	if exprName == nil {
		return "", false
	}
	// Resolve qualified member queries (`typeof b.val`, `typeof a.b.c`, `typeof import("./mod").obj.a`)
	// through the instantiated receiver HIR type FIRST so generic fields, getters, and object literals preserve exact scalars!
	if exprName.Kind == ast.KindQualifiedName {
		var resolveEntityHirType func(en *ast.Node, d int) string
		resolveEntityHirType = func(en *ast.Node, d int) string {
			if en == nil || d > 10 {
				return ""
			}
			if en.Kind == ast.KindQualifiedName {
				qn := en.AsQualifiedName()
				lt := resolveEntityHirType(qn.Left, d+1)
				if lt != "" && lt != "unknown" {
					prop := qn.Right.Text()
					if ft, _ := c.resolveMemberField(lt, prop); ft != "" && ft != "unknown" {
						return ft
					}
					baseLT := removeNullishUnion(lt)
					if ft, _, ok := resolveBuiltinField(baseLT, prop); ok && ft != "" && ft != "unknown" {
						return ft
					}
					if td := c.typeByID[baseLT]; td != nil {
						c.ensureTypePopulated(td)
						if m := c.findMethod(td, prop, "method"); m != nil {
							var mp []string
							var mr string
							if fn := c.fnByID[m.FunctionID]; fn != nil {
								for i := 1; i < len(fn.Params); i++ {
									mp = append(mp, fn.Params[i].Type)
								}
								mr = c.ensureFunctionReturnType(fn)
							} else {
								mp, mr = m.ParamTypes, m.ReturnType
							}
							if mr != "" {
								return formatFnSigType(mp, mr)
							}
						}
					}
					if mp, mr, ok := resolveBuiltinMethod(baseLT, prop); ok && mr != "" {
						return formatFnSigType(mp, mr)
					}
				}
				return ""
			}
			if s := c.resolveSymbol(c.check.GetSymbolAtLocation(en)); s != nil {
				if c.activeScope != nil {
					if b, _ := c.activeScope.lookup(s, en.Text()); b != nil && b.typ != "" && b.typ != "unknown" {
						return b.typ
					}
				}
				if g, ok := c.globalDecls[s]; ok {
					if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
						return gt
					}
				}
				if hf, ok := c.fnBySym[s]; ok {
					c.ensureFunctionReturnType(hf)
					return fnSignatureType(hf)
				}
				if ambDecl, ok := c.ambientFuncDecls[s]; ok {
					sigT, _, _ := c.ambientFuncSignature(ambDecl)
					return sigT
				}
				decl := s.ValueDeclaration
				if decl == nil && len(s.Declarations) > 0 {
					decl = s.Declarations[0]
				}
				if decl != nil {
					switch decl.Kind {
					case ast.KindParameter:
						pd := decl.AsParameterDeclaration()
						if pd.Type != nil {
							pt := c.resolveTypeNode(pd.Type, subst, depth+1)
							if pd.QuestionToken != nil {
								pt = addUndefinedUnion(pt)
							}
							if pt != "" && pt != "unknown" {
								return pt
							}
						}
						if pd.Initializer != nil {
							if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pd.Initializer, subst); it != "" && it != "unknown" {
								return it
							}
						}
					case ast.KindVariableDeclaration:
						vd := decl.AsVariableDeclaration()
						if vd.Type != nil {
							if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
								return vt
							}
						}
						if vd.Initializer != nil {
							if c.activeScope != nil {
								if it := c.inferExprHirType(vd.Initializer, c.activeScope); it != "" && it != "unknown" {
									return it
								}
							}
							if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), vd.Initializer, subst); it != "" && it != "unknown" {
								return it
							}
						}
					}
				}
			}
			return ""
		}
		if qt := resolveEntityHirType(exprName, 0); qt != "" && qt != "unknown" {
			return qt, true
		}
	}
	if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(exprName)); sym != nil {
		if c.activeScope != nil {
			if b, _ := c.activeScope.lookup(sym, entityNameText(exprName)); b != nil && b.typ != "" && b.typ != "unknown" {
				return b.typ, true
			}
		}
		if g, ok := c.globalDecls[sym]; ok {
			if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
				return gt, true
			}
		}
		if hf, ok := c.fnBySym[sym]; ok {
			c.ensureFunctionReturnType(hf)
			return fnSignatureType(hf), true
		}
		if ambDecl, ok := c.ambientFuncDecls[sym]; ok {
			sigT, _, _ := c.ambientFuncSignature(ambDecl)
			return sigT, true
		}
		decl := sym.ValueDeclaration
		if decl == nil && len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		if decl != nil {
			switch decl.Kind {
			case ast.KindParameter:
				if pd := decl.AsParameterDeclaration(); pd.Type != nil {
					pt := c.resolveTypeNode(pd.Type, subst, depth+1)
					if pd.QuestionToken != nil {
						pt = addUndefinedUnion(pt)
					}
					if pt != "" && pt != "unknown" {
						return pt, true
					}
				}
			case ast.KindVariableDeclaration:
				vd := decl.AsVariableDeclaration()
				if vd.Type != nil {
					if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
						return vt, true
					}
				}
				if vd.Initializer != nil {
					if c.activeScope != nil {
						if it := c.inferExprHirType(vd.Initializer, c.activeScope); it != "" && it != "unknown" {
							return it, true
						}
					}
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), vd.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindPropertyAssignment:
				pa := decl.AsPropertyAssignment()
				if pa.Initializer != nil {
					if c.activeScope != nil {
						if it := c.inferExprHirType(pa.Initializer, c.activeScope); it != "" && it != "unknown" {
							return it, true
						}
					}
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pa.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindShorthandPropertyAssignment:
				if valSym := c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(decl)); valSym != nil {
					if c.activeScope != nil {
						if b, _ := c.activeScope.lookup(valSym, decl.AsShorthandPropertyAssignment().Name().Text()); b != nil && b.typ != "" && b.typ != "unknown" {
							return b.typ, true
						}
					}
					if g, ok := c.globalDecls[valSym]; ok {
						if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
							return gt, true
						}
					}
					if vdecl := valSym.ValueDeclaration; vdecl != nil {
						if vdecl.Kind == ast.KindParameter {
							if pd := vdecl.AsParameterDeclaration(); pd.Type != nil {
								if pt := c.resolveTypeNode(pd.Type, subst, depth+1); pt != "" && pt != "unknown" {
									return pt, true
								}
							}
						} else if vdecl.Kind == ast.KindVariableDeclaration {
							vd := vdecl.AsVariableDeclaration()
							if vd.Type != nil {
								if vt := c.resolveTypeNode(vd.Type, subst, depth+1); vt != "" && vt != "unknown" {
									return vt, true
								}
							}
							if vd.Initializer != nil {
								if it := c.inferStaticInitType(ast.GetSourceFileOfNode(vdecl), vd.Initializer, subst); it != "" && it != "unknown" {
									return it, true
								}
							}
						}
					}
				}
			case ast.KindPropertyDeclaration:
				pd := decl.AsPropertyDeclaration()
				if pd.Type != nil {
					if pt := c.resolveTypeNode(pd.Type, subst, depth+1); pt != "" && pt != "unknown" {
						return pt, true
					}
				}
				if pd.Initializer != nil {
					if it := c.inferStaticInitType(ast.GetSourceFileOfNode(decl), pd.Initializer, subst); it != "" && it != "unknown" {
						return it, true
					}
				}
			case ast.KindPropertySignature:
				ps := decl.AsPropertySignatureDeclaration()
				if ps.Type != nil {
					pt := c.resolveTypeNode(ps.Type, subst, depth+1)
					if ps.QuestionToken() != nil {
						pt = addUndefinedUnion(pt)
					}
					if pt != "" && pt != "unknown" {
						return pt, true
					}
				}
			case ast.KindGetAccessor:
				ga := decl.AsGetAccessorDeclaration()
				if ga.Type != nil {
					if gt := c.resolveTypeNode(ga.Type, subst, depth+1); gt != "" && gt != "unknown" {
						return gt, true
					}
				}
				if gFn, ok := c.fnBySym[sym]; ok {
					if rt := c.ensureFunctionReturnType(gFn); rt != "" && rt != "unknown" {
						return rt, true
					}
				}
			case ast.KindEnumMember:
				if g, ok := c.globalDecls[sym]; ok {
					if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
						return gt, true
					}
				}
				return enumMemberBackingType(c, c.check, decl), true
			}
		}
	}
	return "", false
}

func (c *hirCompiler) isRecursiveTypeAlias(rootSym *ast.Symbol) bool {
	if rootSym == nil {
		return false
	}
	if cached, ok := c.recursiveAliasMemo[rootSym]; ok {
		return cached
	}
	rootDecl, ok := c.typeAliases[rootSym]
	if !ok || rootDecl == nil {
		return false
	}
	seen := map[*ast.Symbol]bool{}
	found := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || found {
			return
		}
		switch n.Kind {
		case ast.KindTypeReference:
			tr := n.AsTypeReferenceNode()
			if s := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); s != nil {
				if s == rootSym {
					found = true
					return
				}
				if nextDecl, isAlias := c.typeAliases[s]; isAlias && !seen[s] {
					seen[s] = true
					walk(nextDecl.AsTypeAliasDeclaration().Type)
					if found {
						return
					}
				}
			}
		case ast.KindImportType:
			it := n.AsImportTypeNode()
			if !it.IsTypeOf && it.Qualifier != nil {
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); s != nil {
					if s == rootSym {
						found = true
						return
					}
					if nextDecl, isAlias := c.typeAliases[s]; isAlias && !seen[s] {
						seen[s] = true
						walk(nextDecl.AsTypeAliasDeclaration().Type)
						if found {
							return
						}
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return found
		})
	}
	walk(rootDecl.AsTypeAliasDeclaration().Type)
	c.recursiveAliasMemo[rootSym] = found
	return found
}

func formatTupleOptMask(m []bool) string {
	b := make([]byte, len(m))
	for i, v := range m {
		if v {
			b[i] = '1'
		} else {
			b[i] = '0'
		}
	}
	return string(b)
}

func (c *hirCompiler) extractTupleOptMask(node *ast.Node, subst map[string]string, optSubst map[string][]bool, depth int) []bool {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindTypeOperator:
		to := node.AsTypeOperatorNode()
		if to.Operator == ast.KindReadonlyKeyword {
			return c.extractTupleOptMask(to.Type, subst, optSubst, depth+1)
		}
	case ast.KindTupleType:
		els := node.AsTupleTypeNode().Elements.Nodes
		mask := make([]bool, len(els))
		for i, el := range els {
			if el.Kind == ast.KindOptionalType || (el.Kind == ast.KindNamedTupleMember && el.AsNamedTupleMember().QuestionToken != nil) {
				mask[i] = true
			}
		}
		return mask
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := entityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && optSubst != nil {
			if m, ok := optSubst[refName]; ok {
				return m
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch refName {
			case "Readonly":
				return c.extractTupleOptMask(tr.TypeArguments.Nodes[0], subst, optSubst, depth+1)
			case "Partial":
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				if elems, _, isTup := parseTupleOrEmpty(inner); isTup {
					mask := make([]bool, len(elems))
					for i := range mask {
						mask[i] = true
					}
					return mask
				}
				return nil
			case "Required":
				inner := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
				if elems, _, isTup := parseTupleOrEmpty(inner); isTup {
					return make([]bool, len(elems))
				}
				return nil
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childOpt := map[string][]bool{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractTupleOptMask(rawArg, subst, optSubst, depth+1); m != nil {
								childOpt[tpName] = m
							}
						}
					}
				}
				return c.extractTupleOptMask(ad.Type, childSubst, childOpt, depth+1)
			}
		}
	case ast.KindMappedType:
		mt := node.AsMappedTypeNode()
		if mt.TypeParameter != nil {
			constraint := mt.TypeParameter.AsTypeParameterDeclaration().Constraint
			if constraint != nil && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
				addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
				removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken
				innerNode := constraint.AsTypeOperatorNode().Type
				if addOpt || removeOpt {
					innerT := c.resolveTypeNode(innerNode, subst, depth+1)
					if elems, _, isTup := parseTupleOrEmpty(innerT); isTup {
						mask := make([]bool, len(elems))
						if addOpt {
							for i := range mask {
								mask[i] = true
							}
						}
						return mask
					}
					return nil
				}
				return c.extractTupleOptMask(innerNode, subst, optSubst, depth+1)
			}
		}
	}
	return nil
}

func (c *hirCompiler) extractTupleOptUnion(node *ast.Node, subst map[string]string, optSubst map[string][]bool, unionSubst map[string][]tupleOptEntry, depth int) []tupleOptEntry {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindUnionType:
		uNodes := node.AsUnionTypeNode().Types.Nodes
		var out []tupleOptEntry
		hasAnyTupleMask := false
		for _, arm := range uNodes {
			if sub := c.extractTupleOptUnion(arm, subst, optSubst, unionSubst, depth+1); len(sub) > 0 {
				for _, e := range sub {
					if e.mask != nil {
						hasAnyTupleMask = true
					}
					out = append(out, e)
				}
				continue
			}
			armT := c.resolveTypeNode(arm, subst, depth+1)
			m := c.extractTupleOptMask(arm, subst, optSubst, depth+1)
			if m != nil {
				hasAnyTupleMask = true
			}
			out = append(out, tupleOptEntry{armType: armT, mask: m})
		}
		if hasAnyTupleMask {
			return out
		}
		return nil
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := entityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && unionSubst != nil {
			if ents, ok := unionSubst[refName]; ok {
				return ents
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch refName {
			case "Readonly":
				if sub := c.extractTupleOptUnion(tr.TypeArguments.Nodes[0], subst, optSubst, unionSubst, depth+1); len(sub) > 0 {
					out := make([]tupleOptEntry, len(sub))
					for i, ent := range sub {
						out[i] = tupleOptEntry{armType: c.makeReadonlyType(ent.armType, 0), mask: ent.mask}
					}
					return out
				}
				return nil
			case "Partial", "Required":
				isP := refName == "Partial"
				sub := c.extractTupleOptUnion(tr.TypeArguments.Nodes[0], subst, optSubst, unionSubst, depth+1)
				if len(sub) == 0 {
					innerT := c.resolveTypeNode(tr.TypeArguments.Nodes[0], subst, depth+1)
					if arms := splitUnionTopLevel(innerT); len(arms) > 1 {
						hasTup := false
						for _, arm := range arms {
							if elems, _, isTup := parseTupleOrEmpty(arm); isTup && len(elems) > 0 {
								hasTup = true
								sub = append(sub, tupleOptEntry{armType: arm, mask: make([]bool, len(elems))})
							} else {
								sub = append(sub, tupleOptEntry{armType: arm})
							}
						}
						if !hasTup {
							sub = nil
						}
					}
				}
				if len(sub) > 0 {
					out := make([]tupleOptEntry, 0, len(sub))
					for _, ent := range sub {
						if elems, isRO, isTup := parseTupleOrEmpty(ent.armType); isTup && len(elems) > 0 {
							mapped := make([]string, len(elems))
							newMask := make([]bool, len(elems))
							for i, el := range elems {
								if isP {
									mapped[i] = addUndefinedUnion(el)
									newMask[i] = true
								} else if i < len(ent.mask) && ent.mask[i] {
									mapped[i] = removeUndefinedUnion(el)
								} else {
									mapped[i] = el
								}
							}
							res := "[" + strings.Join(mapped, ",") + "]"
							if isRO {
								res = "ro:" + res
							}
							out = append(out, tupleOptEntry{armType: res, mask: newMask})
						} else if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
							out = append(out, tupleOptEntry{armType: ent.armType})
						} else if mapped, okM := c.makePartialOrRequiredType(ent.armType, isP, nil, subst, depth+1); okM {
							out = append(out, tupleOptEntry{armType: mapped})
						} else {
							out = append(out, tupleOptEntry{armType: ent.armType})
						}
					}
					return out
				}
				return nil
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childOpt := map[string][]bool{}
				childUnion := map[string][]tupleOptEntry{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractTupleOptMask(rawArg, subst, optSubst, depth+1); m != nil {
								childOpt[tpName] = m
							}
							if u := c.extractTupleOptUnion(rawArg, subst, optSubst, unionSubst, depth+1); len(u) > 0 {
								childUnion[tpName] = u
							}
						}
					}
				}
				return c.extractTupleOptUnion(ad.Type, childSubst, childOpt, childUnion, depth+1)
			}
		}
	case ast.KindMappedType:
		mt := node.AsMappedTypeNode()
		if mt.TypeParameter != nil && mt.NameType == nil {
			tp := mt.TypeParameter.AsTypeParameterDeclaration()
			constraint := tp.Constraint
			for constraint != nil && constraint.Kind == ast.KindParenthesizedType {
				constraint = constraint.AsParenthesizedTypeNode().Type
			}
			if constraint != nil && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
				addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
				removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken
				addRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken
				removeRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind == ast.KindMinusToken
				innerNode := constraint.AsTypeOperatorNode().Type
				for innerNode != nil && innerNode.Kind == ast.KindParenthesizedType {
					innerNode = innerNode.AsParenthesizedTypeNode().Type
				}
				sub := c.extractTupleOptUnion(innerNode, subst, optSubst, unionSubst, depth+1)
				if len(sub) == 0 && (addOpt || removeOpt || addRO || removeRO) {
					innerT := c.resolveTypeNode(innerNode, subst, depth+1)
					if arms := splitUnionTopLevel(innerT); len(arms) > 1 {
						hasTup := false
						for _, arm := range arms {
							if elems, _, isTup := parseTupleOrEmpty(arm); isTup && len(elems) > 0 {
								hasTup = true
								sub = append(sub, tupleOptEntry{armType: arm, mask: make([]bool, len(elems))})
							} else {
								sub = append(sub, tupleOptEntry{armType: arm})
							}
						}
						if !hasTup {
							sub = nil
						}
					}
				}
				if len(sub) > 0 {
					kpName := ""
					if tp.Name() != nil {
						kpName = tp.Name().Text()
					}
					innerParam := ""
					if innerNode != nil && innerNode.Kind == ast.KindTypeReference {
						itr := innerNode.AsTypeReferenceNode()
						if itr.TypeArguments == nil || len(itr.TypeArguments.Nodes) == 0 {
							innerParam = entityNameText(itr.TypeName)
						}
					}
					isIdentityVal := false
					if mt.Type != nil && kpName != "" && innerParam != "" {
						vn := mt.Type
						for vn != nil && vn.Kind == ast.KindParenthesizedType {
							vn = vn.AsParenthesizedTypeNode().Type
						}
						if vn != nil && vn.Kind == ast.KindIndexedAccessType {
							ia := vn.AsIndexedAccessTypeNode()
							obj, idx := ia.ObjectType, ia.IndexType
							for obj != nil && obj.Kind == ast.KindParenthesizedType {
								obj = obj.AsParenthesizedTypeNode().Type
							}
							for idx != nil && idx.Kind == ast.KindParenthesizedType {
								idx = idx.AsParenthesizedTypeNode().Type
							}
							if obj != nil && idx != nil && obj.Kind == ast.KindTypeReference && idx.Kind == ast.KindTypeReference {
								otr, itr := obj.AsTypeReferenceNode(), idx.AsTypeReferenceNode()
								if (otr.TypeArguments == nil || len(otr.TypeArguments.Nodes) == 0) &&
									(itr.TypeArguments == nil || len(itr.TypeArguments.Nodes) == 0) &&
									entityNameText(otr.TypeName) == innerParam && entityNameText(itr.TypeName) == kpName {
									isIdentityVal = true
								}
							}
						}
					}
					out := make([]tupleOptEntry, 0, len(sub))
					for _, ent := range sub {
						if elems, isRO, isTup := parseTupleOrEmpty(ent.armType); isTup && len(elems) > 0 {
							newMask := make([]bool, len(elems))
							if addOpt {
								for i := range newMask {
									newMask[i] = true
								}
							} else if !removeOpt {
								for i := 0; i < len(newMask) && i < len(ent.mask); i++ {
									newMask[i] = ent.mask[i]
								}
							}
							if isIdentityVal {
								mapped := make([]string, len(elems))
								for i, el := range elems {
									if addOpt {
										mapped[i] = addUndefinedUnion(el)
									} else if removeOpt && i < len(ent.mask) && ent.mask[i] {
										mapped[i] = removeUndefinedUnion(el)
									} else {
										mapped[i] = el
									}
								}
								outRO := isRO
								if addRO {
									outRO = true
								} else if removeRO {
									outRO = false
								}
								res := "[" + strings.Join(mapped, ",") + "]"
								if outRO {
									res = "ro:" + res
								}
								out = append(out, tupleOptEntry{armType: res, mask: newMask})
							} else if innerParam != "" {
								armSubst := map[string]string{}
								for k, v := range subst {
									armSubst[k] = v
								}
								armSubst[innerParam] = ent.armType
								prevOpt, prevUnion := c.activeTupleOptSubst, c.activeTupleOptUnion
								armOpt := map[string][]bool{}
								for k, v := range prevOpt {
									armOpt[k] = v
								}
								if ent.mask != nil {
									armOpt[innerParam] = ent.mask
								}
								c.activeTupleOptSubst = armOpt
								c.activeTupleOptUnion = nil
								res := c.resolveMappedType(mt, armSubst, depth+1)
								c.activeTupleOptSubst = prevOpt
								c.activeTupleOptUnion = prevUnion
								if res != "" && res != "never" {
									out = append(out, tupleOptEntry{armType: res, mask: newMask})
								}
							}
						} else {
							armT := ent.armType
							if armT != "null" && armT != "undefined" && armT != "never" && armT != "void" {
								if isIdentityVal {
									if addOpt {
										if mapped, okM := c.makePartialOrRequiredType(armT, true, nil, subst, depth+1); okM {
											armT = mapped
										}
									} else if removeOpt {
										if mapped, okM := c.makePartialOrRequiredType(armT, false, nil, subst, depth+1); okM {
											armT = mapped
										}
									}
									if addRO {
										armT = c.makeReadonlyType(armT, 0)
									} else if removeRO {
										if base := c.readonlyViewBase[armT]; base != "" {
											armT = base
										}
									}
								} else if innerParam != "" {
									armSubst := map[string]string{}
									for k, v := range subst {
										armSubst[k] = v
									}
									armSubst[innerParam] = armT
									if res := c.resolveMappedType(mt, armSubst, depth+1); res != "" && res != "never" {
										armT = res
									}
								}
							}
							out = append(out, tupleOptEntry{armType: armT})
						}
					}
					return out
				}
			}
		}
	}
	return nil
}

func (c *hirCompiler) resolvePickOrOmitType(srcType string, keys map[string]bool, isOmit bool) (string, bool) {
	arms := splitUnionTopLevel(srcType)
	if len(arms) == 0 {
		return "", false
	}
	tds := make([]*tsfgHirTypeDecl, 0, len(arms))
	for _, arm := range arms {
		td := c.typeByID[arm]
		if td == nil {
			return "", false
		}
		c.ensureTypePopulated(td)
		tds = append(tds, td)
	}
	pickSingle := func(td *tsfgHirTypeDecl, filter map[string]bool, omit bool) string {
		var fields []tsfgHirField
		var methods []tsfgHirMethodSlot
		fieldLits := map[string][]string{}
		for _, f := range td.Fields {
			want := filter[f.Name]
			if omit {
				want = !want
			}
			if want {
				fields = append(fields, tsfgHirField{Name: f.Name, Type: f.Type, Readonly: f.Readonly, Optional: f.Optional})
				if !c.typeFieldHasNonLit[td.ID][f.Name] {
					if lset := c.typeFieldLiterals[td.ID][f.Name]; len(lset) > 0 {
						var tags []string
						for tg := range lset {
							tags = append(tags, tg)
						}
						sort.Strings(tags)
						fieldLits[f.Name] = tags
					}
				}
			}
		}
		for _, m := range td.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
				continue
			}
			want := filter[m.Name]
			if omit {
				want = !want
			}
			if want {
				ps, rt := c.resolveMethodSlotSig(m)
				methods = append(methods, tsfgHirMethodSlot{
					Name:       m.Name,
					Kind:       m.Kind,
					Optional:   m.Optional,
					ParamTypes: ps,
					ReturnType: rt,
				})
			}
		}
		if len(fields) > 0 || len(methods) > 0 {
			id := c.internStructLitWithMethods(fields, methods)
			c.recordTypeFieldLiterals(id, fields, fieldLits)
			return id
		}
		return c.emptyObjectTypeID()
	}
	if len(tds) == 1 {
		return pickSingle(tds[0], keys, isOmit), true
	}
	hasInstanceMember := func(td *tsfgHirTypeDecl, name string) bool {
		if findFieldIndex(td, name) >= 0 {
			return true
		}
		for _, m := range td.Methods {
			if m.Name == name && (m.Kind == "method" || m.Kind == "getter" || m.Kind == "setter") {
				return true
			}
		}
		return false
	}
	var orderedNames []string
	seenName := map[string]bool{}
	for _, f := range tds[0].Fields {
		if !seenName[f.Name] {
			seenName[f.Name] = true
			orderedNames = append(orderedNames, f.Name)
		}
	}
	for _, m := range tds[0].Methods {
		if (m.Kind == "method" || m.Kind == "getter" || m.Kind == "setter") && !seenName[m.Name] {
			seenName[m.Name] = true
			orderedNames = append(orderedNames, m.Name)
		}
	}
	var selectedNames []string
	selectedSet := map[string]bool{}
	for _, name := range orderedNames {
		want := keys[name]
		if isOmit {
			want = !want
		}
		if !want {
			continue
		}
		inAll := true
		for _, td := range tds[1:] {
			if !hasInstanceMember(td, name) {
				inAll = false
				break
			}
		}
		if inAll {
			selectedNames = append(selectedNames, name)
			selectedSet[name] = true
		}
	}
	var fields []tsfgHirField
	var methods []tsfgHirMethodSlot
	fieldLits := map[string][]string{}
	needDistribute := false
	for _, name := range selectedNames {
		allMethod := true
		anyMethod := false
		sameParams := true
		anyMethodOpt := false
		var firstParams []string
		var methodRets []string
		allGetterOnly := true
		allSetter := true
		anySetter := false
		anyField := false
		anyAccessor := false
		var getterRets []string
		var setterParam string
		sameSetterParam := true
		var fieldTypes []string
		anyRO := false
		anyOpt := false
		litUnion := map[string]bool{}
		allHaveLit := true
		for i, td := range tds {
			fIdx := findFieldIndex(td, name)
			mSlot := c.findMethod(td, name, "method")
			gSlot := c.findMethod(td, name, "getter")
			sSlot := c.findMethod(td, name, "setter")
			if mSlot != nil {
				anyMethod = true
				allGetterOnly = false
				allSetter = false
				allHaveLit = false
				ps, rt := c.resolveMethodSlotSig(*mSlot)
				if i == 0 {
					firstParams = ps
				} else if !slices.Equal(firstParams, ps) {
					sameParams = false
				}
				if mSlot.Optional {
					anyMethodOpt = true
					anyOpt = true
				}
				methodRets = append(methodRets, rt)
				sigT := formatFnSigType(ps, rt)
				if mSlot.Optional {
					sigT = addUndefinedUnion(sigT)
				}
				fieldTypes = append(fieldTypes, sigT)
			} else {
				allMethod = false
				if fIdx >= 0 {
					anyField = true
					allGetterOnly = false
					allSetter = false
					f := td.Fields[fIdx]
					fieldTypes = append(fieldTypes, f.Type)
					if f.Readonly {
						anyRO = true
					}
					if f.Optional {
						anyOpt = true
					}
					if c.typeFieldHasNonLit[td.ID][name] || len(c.typeFieldLiterals[td.ID][name]) == 0 {
						allHaveLit = false
					} else {
						for tg := range c.typeFieldLiterals[td.ID][name] {
							litUnion[tg] = true
						}
					}
				} else {
					allHaveLit = false
					if gSlot != nil || sSlot != nil {
						anyAccessor = true
					}
					if gSlot != nil {
						_, rt := c.resolveMethodSlotSig(*gSlot)
						getterRets = append(getterRets, rt)
						fieldTypes = append(fieldTypes, rt)
					} else {
						allGetterOnly = false
						if sSlot != nil {
							needDistribute = true
						}
					}
					if sSlot != nil {
						anySetter = true
						ps, _ := c.resolveMethodSlotSig(*sSlot)
						if len(ps) > 0 {
							if i == 0 {
								setterParam = ps[0]
							} else if setterParam != ps[0] {
								sameSetterParam = false
							}
						} else {
							allSetter = false
						}
					} else {
						allSetter = false
						anyRO = true
					}
				}
			}
		}
		if needDistribute || (anyMethod && (!allMethod || !sameParams)) || (anyField && anyAccessor) || (anySetter && (!allSetter || !sameSetterParam)) {
			needDistribute = true
			break
		}
		if allMethod && sameParams {
			methods = append(methods, tsfgHirMethodSlot{
				Name:       name,
				Kind:       "method",
				Optional:   anyMethodOpt,
				ParamTypes: firstParams,
				ReturnType: canonicalUnion(methodRets),
			})
		} else if allGetterOnly && len(getterRets) == len(tds) {
			methods = append(methods, tsfgHirMethodSlot{
				Name:       name,
				Kind:       "getter",
				ReturnType: canonicalUnion(getterRets),
			})
			if allSetter && sameSetterParam && setterParam != "" {
				methods = append(methods, tsfgHirMethodSlot{
					Name:       name,
					Kind:       "setter",
					ParamTypes: []string{setterParam},
					ReturnType: "void",
				})
			}
		} else if len(fieldTypes) > 0 {
			fields = append(fields, tsfgHirField{
				Name:     name,
				Type:     canonicalUnion(fieldTypes),
				Readonly: anyRO,
				Optional: anyOpt,
			})
			if allHaveLit && len(litUnion) > 0 {
				var tags []string
				for tg := range litUnion {
					tags = append(tags, tg)
				}
				sort.Strings(tags)
				fieldLits[name] = tags
			}
		}
	}
	if needDistribute {
		outArms := make([]string, 0, len(tds))
		for _, td := range tds {
			outArms = append(outArms, pickSingle(td, selectedSet, false))
		}
		return canonicalUnion(outArms), true
	}
	if len(fields) > 0 || len(methods) > 0 {
		id := c.internStructLitWithMethods(fields, methods)
		c.recordTypeFieldLiterals(id, fields, fieldLits)
		return id, true
	}
	return c.emptyObjectTypeID(), true
}

func (c *hirCompiler) extractFnOptParamMask(node *ast.Node, subst map[string]string, fnOptSubst map[string][]bool, depth int) []bool {
	if node == nil || depth > 16 {
		return nil
	}
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindFunctionType:
		ft := node.AsFunctionTypeNode()
		ftParams := runtimeParamNodes(ft.Parameters)
		mask := make([]bool, 0, len(ftParams))
		for _, p := range ftParams {
			pd := p.AsParameterDeclaration()
			if pd.DotDotDotToken != nil {
				break
			}
			mask = append(mask, pd.QuestionToken != nil || pd.Initializer != nil)
		}
		return mask
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		refName := entityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && fnOptSubst != nil {
			if m, ok := fnOptSubst[refName]; ok {
				return m
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				ad := aliasDecl.AsTypeAliasDeclaration()
				childSubst := map[string]string{}
				childFnOpt := map[string][]bool{}
				if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
					var typeArgs []string
					if tr.TypeArguments != nil {
						for _, ta := range tr.TypeArguments.Nodes {
							typeArgs = append(typeArgs, c.resolveTypeNode(ta, subst, depth+1))
						}
					}
					filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
					for i, tp := range ad.TypeParameters.Nodes {
						if tp.Name() == nil {
							continue
						}
						tpName := tp.Name().Text()
						if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
							childSubst[tpName] = filled[i]
						}
						var rawArg *ast.Node
						if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
							rawArg = tr.TypeArguments.Nodes[i]
						} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
							rawArg = def
						}
						if rawArg != nil {
							if m := c.extractFnOptParamMask(rawArg, subst, fnOptSubst, depth+1); m != nil {
								childFnOpt[tpName] = m
							}
						}
					}
				}
				return c.extractFnOptParamMask(ad.Type, childSubst, childFnOpt, depth+1)
			}
		}
	}
	return nil
}

func (c *hirCompiler) resolveMethodSlotSig(m tsfgHirMethodSlot) ([]string, string) {
	if fn := c.fnByID[m.FunctionID]; fn != nil {
		var ps []string
		for i := 1; i < len(fn.Params); i++ {
			ps = append(ps, fn.Params[i].Type)
		}
		return ps, c.ensureFunctionReturnType(fn)
	}
	return m.ParamTypes, m.ReturnType
}

func (c *hirCompiler) makePartialOrRequiredType(t string, isPartial bool, argNode *ast.Node, subst map[string]string, depth int) (string, bool) {
	if t == "" || depth > 16 {
		return "", false
	}
	if parts := splitUnionTopLevel(t); len(parts) > 1 {
		if argNode != nil {
			if entries := c.extractTupleOptUnion(argNode, subst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(entries) > 0 {
				out := make([]string, 0, len(entries))
				for _, ent := range entries {
					if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
						out = append(out, ent.armType)
						continue
					}
					if elems, isRO, isTup := parseTupleOrEmpty(ent.armType); isTup {
						if len(elems) == 0 {
							out = append(out, ent.armType)
							continue
						}
						mapped := make([]string, len(elems))
						for i, el := range elems {
							if isPartial {
								mapped[i] = addUndefinedUnion(el)
							} else if i < len(ent.mask) && ent.mask[i] {
								mapped[i] = removeUndefinedUnion(el)
							} else {
								mapped[i] = el
							}
						}
						res := "[" + strings.Join(mapped, ",") + "]"
						if isRO {
							res = "ro:" + res
						}
						out = append(out, res)
						continue
					}
					if mapped, okM := c.makePartialOrRequiredType(ent.armType, isPartial, nil, subst, depth+1); okM {
						out = append(out, mapped)
					} else {
						out = append(out, ent.armType)
					}
				}
				return canonicalUnion(out), true
			}
		}
		unwrapped := argNode
		armSubst := subst
		prevTupleOpt := c.activeTupleOptSubst
		prevTupleUnion := c.activeTupleOptUnion
		restoreOpt := false
		for step := 0; step < 8 && unwrapped != nil; step++ {
			for unwrapped != nil && unwrapped.Kind == ast.KindParenthesizedType {
				unwrapped = unwrapped.AsParenthesizedTypeNode().Type
			}
			if unwrapped == nil || unwrapped.Kind != ast.KindTypeReference {
				break
			}
			tr := unwrapped.AsTypeReferenceNode()
			refName := entityNameText(tr.TypeName)
			if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && c.activeTupleOptUnion != nil {
				if entries, ok := c.activeTupleOptUnion[refName]; ok && len(entries) > 0 {
					out := make([]string, 0, len(entries))
					for _, ent := range entries {
						if ent.armType == "null" || ent.armType == "undefined" || ent.armType == "never" || ent.armType == "void" {
							out = append(out, ent.armType)
							continue
						}
						subOpt := map[string][]bool{}
						for k, v := range c.activeTupleOptSubst {
							subOpt[k] = v
						}
						if ent.mask != nil {
							subOpt[refName] = ent.mask
						} else {
							delete(subOpt, refName)
						}
						subUnion := map[string][]tupleOptEntry{}
						for k, v := range c.activeTupleOptUnion {
							if k != refName {
								subUnion[k] = v
							}
						}
						savedO, savedU := c.activeTupleOptSubst, c.activeTupleOptUnion
						c.activeTupleOptSubst = subOpt
						c.activeTupleOptUnion = subUnion
						mapped, okM := c.makePartialOrRequiredType(ent.armType, isPartial, unwrapped, armSubst, depth+1)
						c.activeTupleOptSubst = savedO
						c.activeTupleOptUnion = savedU
						if okM {
							out = append(out, mapped)
						} else {
							out = append(out, ent.armType)
						}
					}
					if restoreOpt {
						c.activeTupleOptSubst = prevTupleOpt
						c.activeTupleOptUnion = prevTupleUnion
					}
					return canonicalUnion(out), true
				}
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
			if sym == nil {
				break
			}
			aliasDecl, ok := c.typeAliases[sym]
			if !ok {
				break
			}
			ad := aliasDecl.AsTypeAliasDeclaration()
			nextSubst := map[string]string{}
			nextOpt := map[string][]bool{}
			nextUnion := map[string][]tupleOptEntry{}
			if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
				var taStrs []string
				if tr.TypeArguments != nil {
					for _, ta := range tr.TypeArguments.Nodes {
						taStrs = append(taStrs, c.resolveTypeNode(ta, armSubst, depth+1))
					}
				}
				filled, _ := c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, taStrs, nil, armSubst, nil)
				for i, tp := range ad.TypeParameters.Nodes {
					if tp.Name() == nil {
						continue
					}
					tpName := tp.Name().Text()
					if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
						nextSubst[tpName] = filled[i]
					}
					var rawArg *ast.Node
					if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
						rawArg = tr.TypeArguments.Nodes[i]
					} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
						rawArg = def
					}
					if rawArg != nil {
						if m := c.extractTupleOptMask(rawArg, armSubst, c.activeTupleOptSubst, 0); m != nil {
							nextOpt[tpName] = m
						}
						if u := c.extractTupleOptUnion(rawArg, armSubst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(u) > 0 {
							nextUnion[tpName] = u
						}
					}
				}
			}
			armSubst = nextSubst
			c.activeTupleOptSubst = nextOpt
			c.activeTupleOptUnion = nextUnion
			restoreOpt = true
			unwrapped = ad.Type
		}
		if restoreOpt {
			defer func() {
				c.activeTupleOptSubst = prevTupleOpt
				c.activeTupleOptUnion = prevTupleUnion
			}()
		}
		if unwrapped != nil && unwrapped.Kind == ast.KindUnionType {
			uNodes := unwrapped.AsUnionTypeNode().Types.Nodes
			out := make([]string, 0, len(uNodes))
			for _, uArm := range uNodes {
				armT := c.resolveTypeNode(uArm, armSubst, depth+1)
				if armT == "null" || armT == "undefined" || armT == "never" || armT == "void" {
					out = append(out, armT)
				} else if mapped, ok := c.makePartialOrRequiredType(armT, isPartial, uArm, armSubst, depth+1); ok {
					out = append(out, mapped)
				} else {
					out = append(out, armT)
				}
			}
			return canonicalUnion(out), true
		}
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else if mapped, ok := c.makePartialOrRequiredType(p, isPartial, nil, subst, depth+1); ok {
				out[i] = mapped
			} else {
				out[i] = p
			}
		}
		return canonicalUnion(out), true
	}
	if el, isRO, isArr := parseArrayLikeElem(t); isArr {
		mappedEl := removeUndefinedUnion(el)
		if isPartial {
			mappedEl = addUndefinedUnion(el)
		}
		if isRO {
			return "ReadonlyArray<" + mappedEl + ">", true
		}
		return "Array<" + mappedEl + ">", true
	}
	if elems, isRO, isTup := parseTupleOrEmpty(t); isTup {
		if len(elems) == 0 {
			return t, true
		}
		var optMask []bool
		if !isPartial {
			optMask = c.extractTupleOptMask(argNode, subst, c.activeTupleOptSubst, 0)
		}
		mapped := make([]string, len(elems))
		for i, el := range elems {
			if isPartial {
				mapped[i] = addUndefinedUnion(el)
			} else if i < len(optMask) && optMask[i] {
				mapped[i] = removeUndefinedUnion(el)
			} else {
				mapped[i] = el
			}
		}
		res := "[" + strings.Join(mapped, ",") + "]"
		if isRO {
			return "ro:" + res, true
		}
		return res, true
	}
	if td := c.typeByID[t]; td != nil {
		c.ensureTypePopulated(td)
		var fields []tsfgHirField
		var methods []tsfgHirMethodSlot
		seenField := map[string]bool{}
		for _, f := range td.Fields {
			seenField[f.Name] = true
			if isPartial {
				fields = append(fields, tsfgHirField{Name: f.Name, Type: addUndefinedUnion(f.Type), Readonly: f.Readonly, Optional: true})
			} else {
				ft := f.Type
				if f.Optional {
					ft = removeUndefinedUnion(ft)
				}
				fields = append(fields, tsfgHirField{Name: f.Name, Type: ft, Readonly: f.Readonly, Optional: false})
			}
		}
		for _, m := range td.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
				continue
			}
			ps, rt := c.resolveMethodSlotSig(m)
			if m.Kind == "method" {
				methods = append(methods, tsfgHirMethodSlot{
					Name:       m.Name,
					Kind:       "method",
					Optional:   isPartial,
					ParamTypes: ps,
					ReturnType: rt,
				})
				continue
			}
			if isPartial {
				switch m.Kind {
				case "getter":
					if !seenField[m.Name] {
						seenField[m.Name] = true
						gt := rt
						if gt == "" {
							gt = "unknown"
						}
						fields = append(fields, tsfgHirField{
							Name:     m.Name,
							Type:     addUndefinedUnion(gt),
							Readonly: c.findMethod(td, m.Name, "setter") == nil,
							Optional: true,
						})
					}
				case "setter":
					if !seenField[m.Name] && c.findMethod(td, m.Name, "getter") == nil {
						seenField[m.Name] = true
						st := "unknown"
						if len(ps) > 0 && ps[0] != "" {
							st = ps[0]
						}
						methods = append(methods, tsfgHirMethodSlot{
							Name:       m.Name,
							Kind:       "setter",
							Optional:   true,
							ParamTypes: []string{addUndefinedUnion(st)},
							ReturnType: "void",
						})
					}
				}
			} else {
				reqPs := ps
				if m.Kind == "setter" && m.Optional && len(ps) > 0 {
					reqPs = make([]string, len(ps))
					for i, p := range ps {
						reqPs[i] = removeUndefinedUnion(p)
					}
				}
				methods = append(methods, tsfgHirMethodSlot{
					Name:       m.Name,
					Kind:       m.Kind,
					ParamTypes: reqPs,
					ReturnType: rt,
				})
			}
		}
		if len(fields) > 0 || len(methods) > 0 || c.structLitOpenVal[td.ID] != "" {
			return c.internStructLitWithOpenVal(fields, methods, c.structLitOpenVal[td.ID]), true
		}
		if td.Kind == "struct_lit" {
			return t, true
		}
	}
	return "", false
}

func (c *hirCompiler) makeReadonlyType(t string, depth int) string {
	if t == "" || depth > 16 {
		return t
	}
	if strings.HasPrefix(t, "ro:") {
		return t
	}
	if parts := splitUnionTopLevel(t); len(parts) > 1 {
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else {
				out[i] = c.makeReadonlyType(p, depth+1)
			}
		}
		return canonicalUnion(out)
	}
	if el, ok := parseGenericTypeArg(t, "Array"); ok {
		return "ReadonlyArray<" + el + ">"
	}
	if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
		return "ro:" + t
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return t
		}
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" || td.Kind == "interface" || td.Kind == "struct_lit" {
			roID := "ro:" + td.ID
			if existing := c.typeByID[roID]; existing != nil {
				if !c.populatedType[roID] && !c.populatingType[td.ID] {
					c.ensureTypePopulated(td)
					c.populateReadonlyView(existing, td)
				}
				return roID
			}
			roTD := &tsfgHirTypeDecl{
				ID:            roID,
				Name:          "Readonly<" + td.Name + ">",
				Kind:          "interface",
				ModulePath:    td.ModulePath,
				NumericTypeID: c.nextTypeID,
				Span:          td.Span,
			}
			c.nextTypeID++
			c.typeByID[roID] = roTD
			c.readonlyViewBase[roID] = td.ID
			c.types = append(c.types, roTD)
			if !c.populatingType[td.ID] {
				c.ensureTypePopulated(td)
				c.populateReadonlyView(roTD, td)
			}
			return roID
		}
	}
	return t
}

func (c *hirCompiler) makeDeepReadonlyType(t string, depth int) string {
	if t == "" || depth > 16 {
		return t
	}
	if strings.HasPrefix(t, "ro:deep:") {
		return t
	}
	if tsfgScalarTypes[t] || t == "string" || t == "void" || t == "null" || t == "undefined" || t == "never" || t == "unknown" || t == "StringView" {
		return t
	}
	if _, ok := parseGenericTypeArg(t, "Handle"); ok {
		return t
	}
	if parts := splitUnionTopLevel(t); len(parts) > 1 {
		out := make([]string, len(parts))
		for i, p := range parts {
			if p == "null" || p == "undefined" || p == "never" || p == "void" {
				out[i] = p
			} else {
				out[i] = c.makeDeepReadonlyType(p, depth+1)
			}
		}
		return canonicalUnion(out)
	}
	if params, ret, ok := parseFnSigType(t); ok {
		return formatFnSigType(params, c.makeDeepReadonlyType(ret, depth+1))
	}
	if strings.HasPrefix(t, "ro:") {
		if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
			return c.makeDeepReadonlyType(baseID, depth+1)
		}
		rest := t[3:]
		if elems, _, isTuple := parseTupleOrEmpty(rest); isTuple {
			if len(elems) == 0 {
				return "ro:[]"
			}
			out := make([]string, len(elems))
			for i, el := range elems {
				out[i] = c.makeDeepReadonlyType(el, depth+1)
			}
			return "ro:[" + strings.Join(out, ",") + "]"
		}
		return t
	}
	if el, ok := parseGenericTypeArg(t, "Array"); ok {
		return "ReadonlyArray<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "ReadonlyArray"); ok {
		return "ReadonlyArray<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "Span"); ok {
		return "ReadSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "ReadSpan"); ok {
		return "ReadSpan<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "StorageBuffer"); ok {
		return "StorageReadBuffer<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "StorageReadBuffer"); ok {
		return "StorageReadBuffer<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if k, v, ok := parseTwoGenericTypeArgs(t, "Map"); ok {
		return "ReadonlyMap<" + c.makeDeepReadonlyType(k, depth+1) + "," + c.makeDeepReadonlyType(v, depth+1) + ">"
	}
	if k, v, ok := parseTwoGenericTypeArgs(t, "ReadonlyMap"); ok {
		return "ReadonlyMap<" + c.makeDeepReadonlyType(k, depth+1) + "," + c.makeDeepReadonlyType(v, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "Set"); ok {
		return "ReadonlySet<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if el, ok := parseGenericTypeArg(t, "ReadonlySet"); ok {
		return "ReadonlySet<" + c.makeDeepReadonlyType(el, depth+1) + ">"
	}
	if elems, _, isTuple := parseTupleOrEmpty(t); isTuple {
		if len(elems) == 0 {
			return "ro:[]"
		}
		out := make([]string, len(elems))
		for i, el := range elems {
			out[i] = c.makeDeepReadonlyType(el, depth+1)
		}
		return "ro:[" + strings.Join(out, ",") + "]"
	}
	if td := c.typeByID[t]; td != nil {
		if td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return t
		}
		if td.Kind == "class" || td.Kind == "value" || td.Kind == "component" || td.Kind == "interface" || td.Kind == "struct_lit" {
			roID := "ro:deep:" + td.ID
			if existing := c.typeByID[roID]; existing != nil {
				if !c.populatedType[roID] && !c.populatingType[roID] && !c.populatingType[td.ID] {
					c.ensureTypePopulated(td)
					c.populateReadonlyView(existing, td)
				}
				return roID
			}
			roTD := &tsfgHirTypeDecl{
				ID:            roID,
				Name:          "DeepReadonly<" + td.Name + ">",
				Kind:          "interface",
				ModulePath:    td.ModulePath,
				NumericTypeID: c.nextTypeID,
				Span:          td.Span,
			}
			c.nextTypeID++
			c.typeByID[roID] = roTD
			c.readonlyViewBase[roID] = td.ID
			c.types = append(c.types, roTD)
			if !c.populatingType[td.ID] {
				c.ensureTypePopulated(td)
				c.populateReadonlyView(roTD, td)
			}
			return roID
		}
	}
	return t
}

func (c *hirCompiler) makeExprDeepReadonly(e *tsfgHirExpr, depth int) {
	if e == nil || depth > 16 {
		return
	}
	switch e.Kind {
	case "object_lit":
		propTypes := map[string]string{}
		for i := range e.Props {
			c.makeExprDeepReadonly(e.Props[i].Value, depth+1)
			if !e.Props[i].Spread && e.Props[i].Key != "" && e.Props[i].Value != nil {
				propTypes[e.Props[i].Key] = e.Props[i].Value.Type
			}
		}
		if td := c.typeByID[e.Type]; td != nil && td.Kind == "struct_lit" && (len(td.Fields) > 0 || len(td.Methods) > 0) {
			roFields := make([]tsfgHirField, len(td.Fields))
			for i, f := range td.Fields {
				f.Readonly = true
				if pt, ok := propTypes[f.Name]; ok && pt != "" {
					f.Type = pt
				}
				roFields[i] = f
			}
			e.Type = c.internStructLitWithOpenVal(roFields, td.Methods, c.structLitOpenVal[td.ID])
		}
	case "spread":
		c.makeExprDeepReadonly(e.Left, depth+1)
		if e.Left != nil {
			e.Type = e.Left.Type
		}
	case "array_lit", "tuple_lit":
		for _, a := range e.Args {
			c.makeExprDeepReadonly(a, depth+1)
		}
		if e.Kind == "tuple_lit" || (e.Kind == "array_lit" && len(e.Args) == 0) {
			var ts []string
			for _, a := range e.Args {
				if a.Kind == "spread" {
					if tupElems, _, isTup := parseTupleOrEmpty(removeNullishUnion(a.Type)); isTup {
						ts = append(ts, tupElems...)
						continue
					}
				}
				ts = append(ts, a.Type)
			}
			e.Type = "ro:[" + strings.Join(ts, ",") + "]"
		} else if el, ok := parseGenericTypeArg(e.Type, "Array"); ok {
			var elemTypes []string
			for _, a := range e.Args {
				if a.Kind == "spread" {
					if se := extractIndexableElems(removeNullishUnion(a.Type)); len(se) > 0 {
						elemTypes = append(elemTypes, se...)
						continue
					}
				}
				if a.Type != "" {
					elemTypes = append(elemTypes, a.Type)
				}
			}
			if len(elemTypes) > 0 {
				e.Type = "ReadonlyArray<" + canonicalUnion(elemTypes) + ">"
			} else {
				e.Type = "ReadonlyArray<" + el + ">"
			}
		} else if el, ok := parseGenericTypeArg(e.Type, "ReadonlyArray"); ok {
			e.Type = "ReadonlyArray<" + el + ">"
		}
	case "ternary":
		c.makeExprDeepReadonly(e.Then, depth+1)
		c.makeExprDeepReadonly(e.Else, depth+1)
		if e.Then != nil && e.Else != nil {
			e.Type = canonicalUnion([]string{e.Then.Type, e.Else.Type})
		}
	}
}

func isAnonObjectLikeTypeNode(tn *ast.Node) bool {
	for tn != nil {
		switch tn.Kind {
		case ast.KindParenthesizedType:
			tn = tn.AsParenthesizedTypeNode().Type
		case ast.KindTypeOperator:
			to := tn.AsTypeOperatorNode()
			if to.Operator == ast.KindReadonlyKeyword {
				tn = to.Type
			} else {
				return false
			}
		case ast.KindTypeReference:
			tr := tn.AsTypeReferenceNode()
			if entityNameText(tr.TypeName) == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				tn = tr.TypeArguments.Nodes[0]
				continue
			}
			return false
		case ast.KindTypeLiteral, ast.KindIntersectionType:
			return true
		default:
			return false
		}
	}
	return false
}

func (c *hirCompiler) pruneUnreferencedScratchStructLits(rootTD *tsfgHirTypeDecl, beforeIdx int) {
	if rootTD == nil || beforeIdx >= len(c.types) {
		return
	}
	isScratch := func(nt *tsfgHirTypeDecl) bool {
		return nt.Kind == "struct_lit" || strings.HasPrefix(nt.ID, "ro:struct_lit:")
	}
	candSet := map[string]*tsfgHirTypeDecl{}
	for _, nt := range c.types[beforeIdx:] {
		if isScratch(nt) {
			candSet[nt.ID] = nt
		}
	}
	if len(candSet) == 0 {
		return
	}
	reachable := map[string]bool{}
	var markFromStr func(s string)
	var markFromTD func(td *tsfgHirTypeDecl)
	markFromStr = func(s string) {
		if s == "" || !strings.Contains(s, "struct_lit:") {
			return
		}
		for cid, ctd := range candSet {
			if !reachable[cid] && containsExactTypeToken(s, cid) {
				reachable[cid] = true
				markFromTD(ctd)
			}
		}
	}
	markFromTD = func(td *tsfgHirTypeDecl) {
		if td == nil {
			return
		}
		if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
			if ctd := candSet[baseID]; ctd != nil && !reachable[baseID] {
				reachable[baseID] = true
				markFromTD(ctd)
			}
		}
		for _, f := range td.Fields {
			markFromStr(f.Type)
		}
		for _, m := range td.Methods {
			for _, pt := range m.ParamTypes {
				markFromStr(pt)
			}
			markFromStr(m.ReturnType)
		}
		if ov := c.structLitOpenVal[td.ID]; ov != "" {
			markFromStr(ov)
		}
	}
	markFromTD(rootTD)
	kept := c.types[:beforeIdx]
	for _, nt := range c.types[beforeIdx:] {
		if isScratch(nt) && !reachable[nt.ID] {
			delete(c.typeByID, nt.ID)
			delete(c.structLitOpenVal, nt.ID)
			delete(c.readonlyViewBase, nt.ID)
			delete(c.populatedType, nt.ID)
			for sk, st := range c.structLits {
				if st == nt {
					delete(c.structLits, sk)
					break
				}
			}
			continue
		}
		kept = append(kept, nt)
	}
	c.types = kept
}

func (c *hirCompiler) aliasBodyIsObjectLike(tn *ast.Node, seen map[*ast.Symbol]bool) bool {
	for tn != nil {
		switch tn.Kind {
		case ast.KindParenthesizedType:
			tn = tn.AsParenthesizedTypeNode().Type
		case ast.KindTypeOperator:
			to := tn.AsTypeOperatorNode()
			if to.Operator == ast.KindReadonlyKeyword {
				tn = to.Type
			} else {
				return false
			}
		case ast.KindTypeLiteral, ast.KindIntersectionType:
			return true
		case ast.KindTypeReference:
			tr := tn.AsTypeReferenceNode()
			if entityNameText(tr.TypeName) == "Readonly" && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
				tn = tr.TypeArguments.Nodes[0]
				continue
			}
			s := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
			if s != nil && !seen[s] {
				if nextDecl, ok := c.typeAliases[s]; ok {
					seen[s] = true
					tn = nextDecl.AsTypeAliasDeclaration().Type
					continue
				}
			}
			return false
		case ast.KindImportType:
			it := tn.AsImportTypeNode()
			if !it.IsTypeOf && it.Qualifier != nil {
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(it.Qualifier)); s != nil && !seen[s] {
					if nextDecl, ok := c.typeAliases[s]; ok {
						seen[s] = true
						tn = nextDecl.AsTypeAliasDeclaration().Type
						continue
					}
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

func isTypeTokenDelimiter(b byte) bool {
	switch b {
	case '<', '>', ',', '|', '(', ')', '[', ']', ';', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

func containsExactTypeToken(s, tok string) bool {
	if tok == "" || len(s) < len(tok) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(s[start:], tok)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(tok)
		leftOK := abs == 0 || isTypeTokenDelimiter(s[abs-1]) || (abs >= 2 && s[abs-2] == '-' && s[abs-1] == '>')
		rightOK := end == len(s) || isTypeTokenDelimiter(s[end]) || (end+2 <= len(s) && s[end] == '-' && s[end+1] == '>')
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func replaceExactTypeToken(s, tok, repl string) string {
	if tok == "" || len(s) < len(tok) {
		return s
	}
	var b strings.Builder
	start := 0
	for start < len(s) {
		idx := strings.Index(s[start:], tok)
		if idx < 0 {
			b.WriteString(s[start:])
			break
		}
		abs := start + idx
		end := abs + len(tok)
		leftOK := abs == 0 || isTypeTokenDelimiter(s[abs-1]) || (abs >= 2 && s[abs-2] == '-' && s[abs-1] == '>')
		rightOK := end == len(s) || isTypeTokenDelimiter(s[end]) || (end+2 <= len(s) && s[end] == '-' && s[end+1] == '>')
		if leftOK && rightOK {
			b.WriteString(s[start:abs])
			b.WriteString(repl)
			start = end
		} else {
			b.WriteString(s[start : abs+1])
			start = abs + 1
		}
	}
	return b.String()
}

func computeAliasLayoutHash(td *tsfgHirTypeDecl) {
	if td == nil {
		return
	}
	var lParts []string
	lParts = append(lParts, "alias:"+td.Name)
	for _, f := range td.Fields {
		lParts = append(lParts, fmt.Sprintf("%s:%s:%v:%v", f.Name, f.Type, f.Readonly, f.Optional))
	}
	for _, m := range td.Methods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		lParts = append(lParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	td.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
}

func computeStructLitKey(fields []tsfgHirField, methods []tsfgHirMethodSlot, openRecordVal string) string {
	sorted := make([]tsfgHirField, len(fields))
	copy(sorted, fields)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	sortedMethods := make([]tsfgHirMethodSlot, len(methods))
	copy(sortedMethods, methods)
	sort.Slice(sortedMethods, func(i, j int) bool {
		if sortedMethods[i].Kind != sortedMethods[j].Kind {
			return sortedMethods[i].Kind < sortedMethods[j].Kind
		}
		return sortedMethods[i].Name < sortedMethods[j].Name
	})
	keyParts := make([]string, 0, len(sorted)+len(sortedMethods)+1)
	for _, f := range sorted {
		opt := ""
		if f.Optional {
			opt = "?"
		}
		ro := ""
		if f.Readonly {
			ro = "ro:"
		}
		keyParts = append(keyParts, ro+f.Name+opt+":"+f.Type)
	}
	for _, m := range sortedMethods {
		opt := ""
		if m.Optional {
			opt = "?"
		}
		keyParts = append(keyParts, fmt.Sprintf("m:%s:%s%s(%s)->%s", m.Kind, m.Name, opt, strings.Join(m.ParamTypes, ","), m.ReturnType))
	}
	if openRecordVal != "" {
		keyParts = append(keyParts, "[string]:"+openRecordVal)
	}
	return "{" + strings.Join(keyParts, ";") + "}"
}

func computeStructLitLayoutHash(fields []tsfgHirField, methods []tsfgHirMethodSlot, openRecordVal string) string {
	return sha256Prefixed("tsfg.layout.v1\x00", computeStructLitKey(fields, methods, openRecordVal))
}

func (c *hirCompiler) aliasCanonicalID(aliasDecl *ast.Node, filled []string) (string, string) {
	declSF := ast.GetSourceFileOfNode(aliasDecl)
	ad := aliasDecl.AsTypeAliasDeclaration()
	baseName := "alias"
	if ad.Name() != nil {
		baseName = ad.Name().Text()
	}
	fullName := baseName
	if ns := qualifiedDeclPrefix(aliasDecl); ns != "" {
		fullName = ns + "." + baseName
	}
	if aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock {
		fullName = fmt.Sprintf("%s@%d", fullName, aliasDecl.Pos())
	}
	fileName := ""
	if declSF != nil {
		fileName = declSF.FileName()
	}
	if len(filled) > 0 {
		suffix := monoSpecSuffix(filled)
		return fmt.Sprintf("alias:%s:%s__%s", fileName, fullName, suffix), fmt.Sprintf("%s__%s", fullName, suffix)
	}
	return fmt.Sprintf("alias:%s:%s", fileName, fullName), fullName
}

func (c *hirCompiler) resolveNamedTypeSym(sym *ast.Symbol, typeArgs []string, taList *ast.NodeList, subst map[string]string, depth int) (string, bool) {
	if sym == nil {
		return "", false
	}
	aliasDecl, ok := c.typeAliases[sym]
	if !ok {
		for _, d := range sym.Declarations {
			if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
				if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !isTsfgPreludePath(dsf.FileName()) {
					aliasDecl, ok = d, true
					break
				}
			}
		}
	}
	if ok {
		ad := aliasDecl.AsTypeAliasDeclaration()
		childSubst := map[string]string{}
		isLocalAlias := aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock
		if isLocalAlias {
			for k, v := range subst {
				childSubst[k] = v
			}
		}
		var filled []string
		childLitSubst := map[string][]string{}
		if isLocalAlias && len(c.activeLitSubst) > 0 {
			for k, v := range c.activeLitSubst {
				childLitSubst[k] = v
			}
		}
		childNodeSubst := map[string]typeNodeBinding{}
		if isLocalAlias && len(c.activeTypeNodeSubst) > 0 {
			for k, v := range c.activeTypeNodeSubst {
				childNodeSubst[k] = v
			}
		}
		childTupleOptSubst := map[string][]bool{}
		if isLocalAlias && len(c.activeTupleOptSubst) > 0 {
			for k, v := range c.activeTupleOptSubst {
				childTupleOptSubst[k] = v
			}
		}
		childTupleOptUnion := map[string][]tupleOptEntry{}
		if isLocalAlias && len(c.activeTupleOptUnion) > 0 {
			for k, v := range c.activeTupleOptUnion {
				childTupleOptUnion[k] = v
			}
		}
		childFnOptSubst := map[string][]bool{}
		if isLocalAlias && len(c.activeFnOptParamSubst) > 0 {
			for k, v := range c.activeFnOptParamSubst {
				childFnOptSubst[k] = v
			}
		}
		if ad.TypeParameters != nil && len(ad.TypeParameters.Nodes) > 0 {
			filled, _ = c.fillDefaultTypeArgs(ad.TypeParameters.Nodes, typeArgs, nil, subst, nil)
			for i, tp := range ad.TypeParameters.Nodes {
				if tp.Name() == nil {
					continue
				}
				tpName := tp.Name().Text()
				if i < len(filled) && filled[i] != "" && filled[i] != "unknown" {
					childSubst[tpName] = filled[i]
				}
				var rawArg *ast.Node
				if taList != nil && i < len(taList.Nodes) {
					rawArg = taList.Nodes[i]
				} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
					rawArg = def
				}
				if rawArg != nil {
					childNodeSubst[tpName] = typeNodeBinding{
						node:  rawArg,
						subst: subst,
						lit:   c.activeLitSubst,
						nodes: c.activeTypeNodeSubst,
					}
					if tags, okLit := c.extractTypeNodeLiteralTags(rawArg, c.activeLitSubst, 0); okLit && len(tags) > 0 {
						childLitSubst[tpName] = tags
					}
					if mask := c.extractTupleOptMask(rawArg, subst, c.activeTupleOptSubst, 0); mask != nil {
						childTupleOptSubst[tpName] = mask
					}
					if ents := c.extractTupleOptUnion(rawArg, subst, c.activeTupleOptSubst, c.activeTupleOptUnion, 0); len(ents) > 0 {
						childTupleOptUnion[tpName] = ents
					}
					if fnMask := c.extractFnOptParamMask(rawArg, subst, c.activeFnOptParamSubst, 0); fnMask != nil {
						childFnOptSubst[tpName] = fnMask
					}
				}
			}
		}
		var keyParts []string
		keyParts = append(keyParts, fmt.Sprintf("%p", aliasDecl))
		keyParts = append(keyParts, filled...)
		if len(childLitSubst) > 0 {
			var lks []string
			for k := range childLitSubst {
				lks = append(lks, k)
			}
			sort.Strings(lks)
			for _, k := range lks {
				keyParts = append(keyParts, "lit:"+k+"="+strings.Join(childLitSubst[k], "|"))
			}
		}
		if len(childNodeSubst) > 0 {
			var nks []string
			for k := range childNodeSubst {
				nks = append(nks, k)
			}
			sort.Strings(nks)
			for _, k := range nks {
				b := childNodeSubst[k]
				if c.typeNodeHasNumericLiteral(b.node, b.nodes, 0) {
					keyParts = append(keyParts, "node:"+k+"="+c.serializeTypeNodeWithSubst(b.node, b.subst, b.lit, b.nodes, 0))
				}
			}
		}
		if len(childTupleOptSubst) > 0 {
			var tks []string
			for k := range childTupleOptSubst {
				tks = append(tks, k)
			}
			sort.Strings(tks)
			for _, k := range tks {
				keyParts = append(keyParts, "topt:"+k+"="+formatTupleOptMask(childTupleOptSubst[k]))
			}
		}
		if len(childTupleOptUnion) > 0 {
			var uks []string
			for k := range childTupleOptUnion {
				uks = append(uks, k)
			}
			sort.Strings(uks)
			for _, k := range uks {
				var ep []string
				for _, ent := range childTupleOptUnion[k] {
					ep = append(ep, ent.armType+"="+formatTupleOptMask(ent.mask))
				}
				keyParts = append(keyParts, "toptu:"+k+"="+strings.Join(ep, "|"))
			}
		}
		if len(childFnOptSubst) > 0 {
			var fks []string
			for k := range childFnOptSubst {
				fks = append(fks, k)
			}
			sort.Strings(fks)
			for _, k := range fks {
				keyParts = append(keyParts, "fnopt:"+k+"="+formatTupleOptMask(childFnOptSubst[k]))
			}
		}
		prevLitSubst := c.activeLitSubst
		c.activeLitSubst = childLitSubst
		defer func() { c.activeLitSubst = prevLitSubst }()
		prevNodeSubst := c.activeTypeNodeSubst
		c.activeTypeNodeSubst = childNodeSubst
		defer func() { c.activeTypeNodeSubst = prevNodeSubst }()
		prevTupleOptSubst := c.activeTupleOptSubst
		c.activeTupleOptSubst = childTupleOptSubst
		defer func() { c.activeTupleOptSubst = prevTupleOptSubst }()
		prevTupleOptUnion := c.activeTupleOptUnion
		c.activeTupleOptUnion = childTupleOptUnion
		defer func() { c.activeTupleOptUnion = prevTupleOptUnion }()
		prevFnOptSubst := c.activeFnOptParamSubst
		c.activeFnOptParamSubst = childFnOptSubst
		defer func() { c.activeFnOptParamSubst = prevFnOptSubst }()
		if isLocalAlias && len(subst) > 0 {
			var sk []string
			for k := range subst {
				sk = append(sk, k)
			}
			sort.Strings(sk)
			for _, k := range sk {
				keyParts = append(keyParts, k+"="+subst[k])
			}
		}
		aliasKey := strings.Join(keyParts, "\x00")
		if cached, ok := c.aliasCache[aliasKey]; ok {
			return cached, true
		}
		if activeID, ok := c.aliasActive[aliasKey]; ok {
			c.aliasActiveHit[aliasKey] = true
			return activeID, true
		}
		if c.aliasSymActiveCount[sym] >= 16 {
			c.addError("r01-generic-budget", "r01-generics", "types",
				fmt.Sprintf("recursive type alias '%s' exceeded maximum polymorphic instantiation depth (16)", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
			return "unknown", true
		}
		c.aliasSymActiveCount[sym]++
		defer func() { c.aliasSymActiveCount[sym]-- }()

		aliasID, specName := c.aliasCanonicalID(aliasDecl, filled)
		if isLocalAlias && len(subst) > 0 {
			aliasID += "__" + sha256Prefixed("tsfg.local-alias.v1\x00", aliasKey)[7:15]
		}
		if c.isRecursiveTypeAlias(sym) && c.aliasBodyIsObjectLike(ad.Type, map[*ast.Symbol]bool{sym: true}) {
			if existingTD := c.typeByID[aliasID]; existingTD != nil {
				c.aliasCache[aliasKey] = existingTD.ID
				return existingTD.ID, true
			}
			declSF := ast.GetSourceFileOfNode(aliasDecl)
			fileName := ""
			if declSF != nil {
				fileName = declSF.FileName()
			}
			td := &tsfgHirTypeDecl{
				ID:         aliasID,
				Name:       specName,
				Kind:       "interface",
				ModulePath: fileName,
				Span:       nodeHirSpan(declSF, aliasDecl),
			}
			c.typeByID[aliasID] = td
			c.classDeclByTypeID[aliasID] = aliasDecl
			c.classTypeSubst[aliasID] = childSubst
			c.populatingType[aliasID] = true
			c.types = append(c.types, td)
			c.aliasCache[aliasKey] = aliasID
			c.aliasActive[aliasKey] = aliasID
			beforeBodyTypes := len(c.types)
			bodyID := c.resolveTypeNode(ad.Type, childSubst, depth+1)
			delete(c.aliasActive, aliasKey)
			delete(c.aliasActiveHit, aliasKey)
			if bodyTD := c.typeByID[bodyID]; bodyTD != nil && bodyTD.ID != td.ID {
				c.ensureTypePopulated(bodyTD)
				td.Fields = append([]tsfgHirField(nil), bodyTD.Fields...)
				td.Methods = append([]tsfgHirMethodSlot(nil), bodyTD.Methods...)
				if ov := c.structLitOpenVal[bodyTD.ID]; ov != "" {
					c.structLitOpenVal[td.ID] = ov
				}
				if strings.HasPrefix(bodyID, "ro:") || c.readonlyViewBase[bodyID] != "" {
					allFieldsRO := true
					for _, f := range td.Fields {
						if !f.Readonly {
							allFieldsRO = false
							break
						}
					}
					if allFieldsRO {
						c.readonlyViewBase[td.ID] = td.ID
					}
				}
				if g := c.readonlyGuardedMembers[bodyID]; len(g) > 0 {
					c.readonlyGuardedMembers[td.ID] = g
				}
				c.copyTypeFieldLiterals(td.ID, bodyTD.ID)
				// Prune all unreferenced scratch `struct_lit`s created while populating this recursive alias
				// (including both outer `bodyTD` and inner mutable scratch structs from `Readonly<{...}>`).
				c.pruneUnreferencedScratchStructLits(td, beforeBodyTypes)
				computeAliasLayoutHash(td)
			}
			delete(c.populatingType, aliasID)
			c.populatedType[aliasID] = true
			if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
				c.populateReadonlyView(roTD, td)
			}
			c.flushPendingMappedTypes(td.ID)
			return aliasID, true
		}
		// Materialize anonymous object-like union arms of recursive union aliases (e.g. `type Node = { val: i32; next: Node } | null`
		// or `type Node = { inner: { back: Node }; v: i32 } | null`) as nominal `alias:<file>:<Name>$<armIdx>` types BEFORE
		// resolving their bodies so nested `struct_lit`s immediately hash against the final canonical union with zero stale IDs!
		unwrappedAliasType := ad.Type
		for unwrappedAliasType != nil && unwrappedAliasType.Kind == ast.KindParenthesizedType {
			unwrappedAliasType = unwrappedAliasType.AsParenthesizedTypeNode().Type
		}
		if c.isRecursiveTypeAlias(sym) && unwrappedAliasType != nil && unwrappedAliasType.Kind == ast.KindUnionType {
			uNodes := unwrappedAliasType.AsUnionTypeNode().Types.Nodes
			hasAnonObjArm := false
			for _, uArm := range uNodes {
				if isAnonObjectLikeTypeNode(uArm) {
					hasAnonObjArm = true
					break
				}
			}
			if hasAnonObjArm {
				type pendingArm struct {
					td      *tsfgHirTypeDecl
					armNode *ast.Node
				}
				var armParts []string
				var pending []pendingArm
				declSF := ast.GetSourceFileOfNode(aliasDecl)
				fileName := ""
				if declSF != nil {
					fileName = declSF.FileName()
				}
				c.aliasActive[aliasKey] = aliasID
				delete(c.aliasActiveHit, aliasKey)
				nonObjFailed := false
				for i, uArm := range uNodes {
					if isAnonObjectLikeTypeNode(uArm) {
						armID := fmt.Sprintf("%s$%d", aliasID, i)
						armName := fmt.Sprintf("%s$%d", specName, i)
						if existing := c.typeByID[armID]; existing != nil {
							armParts = append(armParts, existing.ID)
						} else {
							armTD := &tsfgHirTypeDecl{
								ID:         armID,
								Name:       armName,
								Kind:       "interface",
								ModulePath: fileName,
								Span:       nodeHirSpan(declSF, uArm),
							}
							c.typeByID[armID] = armTD
							c.classDeclByTypeID[armID] = aliasDecl
							c.classTypeSubst[armID] = childSubst
							c.populatingType[armID] = true
							c.types = append(c.types, armTD)
							armParts = append(armParts, armID)
							pending = append(pending, pendingArm{td: armTD, armNode: uArm})
						}
					} else {
						armRes := c.resolveTypeNode(uArm, childSubst, depth+1)
						if c.aliasActiveHit[aliasKey] && containsExactTypeToken(armRes, aliasID) {
							nonObjFailed = true
						}
						armParts = append(armParts, armRes)
					}
				}
				delete(c.aliasActive, aliasKey)
				delete(c.aliasActiveHit, aliasKey)
				if nonObjFailed {
					for _, pa := range pending {
						delete(c.populatingType, pa.td.ID)
					}
					c.addError("r01-unsupported-type", "r01-types", "types",
						fmt.Sprintf("non-object recursive type alias '%s' is unsupported in tsfg; wrap the recursive reference in a class, interface, or object type", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
					c.aliasCache[aliasKey] = "unknown"
					return "unknown", true
				}
				res := c.checkTypeStringBudget(canonicalUnion(armParts), aliasDecl)
				c.aliasCache[aliasKey] = res
				for _, pa := range pending {
					beforeBodyTypes := len(c.types)
					bodyID := c.resolveTypeNode(pa.armNode, childSubst, depth+1)
					if bodyTD := c.typeByID[bodyID]; bodyTD != nil && bodyTD.ID != pa.td.ID {
						c.ensureTypePopulated(bodyTD)
						pa.td.Fields = append([]tsfgHirField(nil), bodyTD.Fields...)
						pa.td.Methods = append([]tsfgHirMethodSlot(nil), bodyTD.Methods...)
						if ov := c.structLitOpenVal[bodyTD.ID]; ov != "" {
							c.structLitOpenVal[pa.td.ID] = ov
						}
						if strings.HasPrefix(bodyID, "ro:") || c.readonlyViewBase[bodyID] != "" {
							allFieldsRO := true
							for _, f := range pa.td.Fields {
								if !f.Readonly {
									allFieldsRO = false
									break
								}
							}
							if allFieldsRO {
								c.readonlyViewBase[pa.td.ID] = pa.td.ID
							}
						}
						if g := c.readonlyGuardedMembers[bodyID]; len(g) > 0 {
							c.readonlyGuardedMembers[pa.td.ID] = g
						}
						c.copyTypeFieldLiterals(pa.td.ID, bodyTD.ID)
						c.pruneUnreferencedScratchStructLits(pa.td, beforeBodyTypes)
						computeAliasLayoutHash(pa.td)
					}
					delete(c.populatingType, pa.td.ID)
					c.populatedType[pa.td.ID] = true
					if roTD := c.typeByID["ro:"+pa.td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
						c.populateReadonlyView(roTD, pa.td)
					}
					c.flushPendingMappedTypes(pa.td.ID)
				}
				return res, true
			}
		}
		typesStart := len(c.types)
		c.aliasActive[aliasKey] = aliasID
		delete(c.aliasActiveHit, aliasKey)
		res := c.resolveTypeNode(ad.Type, childSubst, depth+1)
		wasCycleHit := c.aliasActiveHit[aliasKey]
		delete(c.aliasActive, aliasKey)
		delete(c.aliasActiveHit, aliasKey)
		res = c.checkTypeStringBudget(res, aliasDecl)
		if wasCycleHit && containsExactTypeToken(res, aliasID) {
			c.addError("r01-unsupported-type", "r01-types", "types",
				fmt.Sprintf("non-object recursive type alias '%s' is unsupported in tsfg; wrap the recursive reference in a class, interface, or object type", ad.Name().Text()), ast.GetSourceFileOfNode(aliasDecl), aliasDecl)
			c.aliasCache[aliasKey] = "unknown"
			return "unknown", true
		}
		c.aliasCache[aliasKey] = res
		if wasCycleHit && res != "" && res != aliasID && len(c.types) > typesStart {
			replaceTypeRef := func(t string) string {
				if !containsExactTypeToken(t, aliasID) {
					return t
				}
				replaced := replaceExactTypeToken(t, aliasID, res)
				if parts := splitUnionTopLevel(replaced); len(parts) > 1 {
					return canonicalUnion(parts)
				}
				return replaced
			}
			for _, nt := range c.types[typesStart:] {
				for fi := range nt.Fields {
					nt.Fields[fi].Type = replaceTypeRef(nt.Fields[fi].Type)
				}
				for mi := range nt.Methods {
					for pi := range nt.Methods[mi].ParamTypes {
						nt.Methods[mi].ParamTypes[pi] = replaceTypeRef(nt.Methods[mi].ParamTypes[pi])
					}
					nt.Methods[mi].ReturnType = replaceTypeRef(nt.Methods[mi].ReturnType)
				}
			}
			// Fixed-point re-hash/re-intern any modified `struct_lit`s in `c.types[typesStart:]`
			// so nested anonymous structs always converge to their canonical ID and LayoutHash.
			maxIters := len(c.types[typesStart:]) + 4
			for iter := 0; iter < maxIters; iter++ {
				rehashed := false
				for i := typesStart; i < len(c.types); i++ {
					nt := c.types[i]
					if strings.HasPrefix(nt.ID, "alias:") {
						computeAliasLayoutHash(nt)
						continue
					}
					if nt.Kind != "struct_lit" {
						continue
					}
					openVal := c.structLitOpenVal[nt.ID]
					newKey := computeStructLitKey(nt.Fields, nt.Methods, openVal)
					newID := fmt.Sprintf("struct_lit:%s", sha256Prefixed("tsfg.struct_lit.v1\x00", newKey)[7:19])
					nt.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", newKey)
					if newID == nt.ID {
						c.structLits[newKey] = nt
						continue
					}
					oldID := nt.ID
					// Skip re-keying a directly self-referential struct_lit (would diverge under content hashing)
					selfRef := false
					for _, f := range nt.Fields {
						if containsExactTypeToken(f.Type, oldID) {
							selfRef = true
							break
						}
					}
					if selfRef {
						c.structLits[newKey] = nt
						continue
					}
					delete(c.typeByID, oldID)
					for sk, st := range c.structLits {
						if st == nt {
							delete(c.structLits, sk)
							break
						}
					}
					if openVal != "" {
						delete(c.structLitOpenVal, oldID)
						c.structLitOpenVal[newID] = openVal
					}
					existingTarget := c.typeByID[newID]
					if existingTarget == nil || existingTarget == nt {
						nt.ID = newID
						nt.Name = "__Struct_" + newID[11:]
						c.typeByID[newID] = nt
						c.structLits[newKey] = nt
					} else {
						c.types = append(c.types[:i], c.types[i+1:]...)
						i--
					}
					oldRoID := "ro:" + oldID
					newRoID := "ro:" + newID
					if roTD := c.typeByID[oldRoID]; roTD != nil {
						delete(c.typeByID, oldRoID)
						delete(c.readonlyViewBase, oldRoID)
						delete(c.populatedType, oldRoID)
						if openVal != "" {
							delete(c.structLitOpenVal, oldRoID)
							c.structLitOpenVal[newRoID] = openVal
						}
						if existingRo := c.typeByID[newRoID]; existingRo == nil || existingRo == roTD {
							roTD.ID = newRoID
							if baseTD := c.typeByID[newID]; baseTD != nil {
								roTD.Name = "Readonly<" + baseTD.Name + ">"
							}
							c.typeByID[newRoID] = roTD
							c.readonlyViewBase[newRoID] = newID
						} else {
							for ri := typesStart; ri < len(c.types); ri++ {
								if c.types[ri] == roTD {
									c.types = append(c.types[:ri], c.types[ri+1:]...)
									if ri <= i {
										i--
									}
									break
								}
							}
						}
					}
					for _, other := range c.types[typesStart:] {
						for fi := range other.Fields {
							other.Fields[fi].Type = replaceExactTypeToken(replaceExactTypeToken(other.Fields[fi].Type, oldID, newID), oldRoID, newRoID)
						}
						for mi := range other.Methods {
							for pi := range other.Methods[mi].ParamTypes {
								other.Methods[mi].ParamTypes[pi] = replaceExactTypeToken(replaceExactTypeToken(other.Methods[mi].ParamTypes[pi], oldID, newID), oldRoID, newRoID)
							}
							other.Methods[mi].ReturnType = replaceExactTypeToken(replaceExactTypeToken(other.Methods[mi].ReturnType, oldID, newID), oldRoID, newRoID)
						}
					}
					res = replaceExactTypeToken(replaceExactTypeToken(res, oldID, newID), oldRoID, newRoID)
					c.aliasCache[aliasKey] = res
					rehashed = true
				}
				if !rehashed {
					break
				}
			}
			for _, nt := range c.types[typesStart:] {
				if strings.HasPrefix(nt.ID, "alias:") {
					computeAliasLayoutHash(nt)
				} else if nt.Kind == "struct_lit" {
					newKey := computeStructLitKey(nt.Fields, nt.Methods, c.structLitOpenVal[nt.ID])
					nt.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", newKey)
					c.structLits[newKey] = nt
				} else if baseID := c.readonlyViewBase[nt.ID]; baseID != "" && baseID != nt.ID {
					if baseTD := c.typeByID[baseID]; baseTD != nil {
						delete(c.populatedType, nt.ID)
						c.populateReadonlyView(nt, baseTD)
					}
				}
			}
		}
		return res, true
	}
	if _, ok := c.enumDecls[sym]; ok {
		return c.enumBackingType(sym), true
	}
	if sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindEnumMember {
		if g, ok := c.globalDecls[sym]; ok {
			return c.ensureGlobalType(g), true
		}
		return enumMemberBackingType(c, c.check, sym.ValueDeclaration), true
	}
	if classDecl, ok := c.classDecls[sym]; ok {
		cd := classDecl.AsClassDeclaration()
		if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
			var chkArgs []*checker.Type
			if taList != nil {
				for _, ta := range taList.Nodes {
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
			}
			filled, filledChk := c.fillDefaultTypeArgs(cd.TypeParameters.Nodes, typeArgs, chkArgs, subst, nil)
			if len(filled) == len(cd.TypeParameters.Nodes) {
				childLitSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, taList, filledChk)
				resID := c.monomorphizeClass(sym, classDecl, filled, filledChk, childLitSubst)
				return resID, true
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID, true
		}
	}
	if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
		idDecl := ifaceDecl.AsInterfaceDeclaration()
		if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
			var chkArgs []*checker.Type
			if taList != nil {
				for _, ta := range taList.Nodes {
					chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
				}
			}
			filled, filledChk := c.fillDefaultTypeArgs(idDecl.TypeParameters.Nodes, typeArgs, chkArgs, subst, nil)
			if len(filled) == len(idDecl.TypeParameters.Nodes) {
				childLitSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, taList, filledChk)
				resID := c.monomorphizeInterface(sym, ifaceDecl, filled, filledChk, childLitSubst)
				return resID, true
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID, true
		}
	}
	if td, ok := c.typeBySym[sym]; ok {
		return td.ID, true
	}
	return "", false
}

func (c *hirCompiler) extractHirTypeKeys(t string) (keys []string, fieldInfo map[string]tsfgHirField, methodInfo map[string]tsfgHirMethodSlot, ok bool) {
	if t == "" || t == "unknown" || isSyntheticMtp(t) {
		return nil, nil, nil, false
	}
	if t == "never" {
		return nil, map[string]tsfgHirField{}, map[string]tsfgHirMethodSlot{}, true
	}
	if parts := splitUnionTopLevel(t); len(parts) > 1 {
		var common []string
		commonFields := map[string]tsfgHirField{}
		commonMethods := map[string]tsfgHirMethodSlot{}
		for i, p := range parts {
			pKeys, pFields, pMethods, pOk := c.extractHirTypeKeys(p)
			if !pOk {
				return nil, nil, nil, false
			}
			if i == 0 {
				common = pKeys
				commonFields = pFields
				commonMethods = pMethods
				continue
			}
			pSet := map[string]bool{}
			for _, k := range pKeys {
				pSet[k] = true
			}
			var next []string
			for _, k := range common {
				if pSet[k] {
					next = append(next, k)
					if f1, ok1 := commonFields[k]; ok1 {
						if f2, ok2 := pFields[k]; ok2 {
							f1.Type = canonicalUnion([]string{f1.Type, f2.Type})
							f1.Readonly = f1.Readonly || f2.Readonly
							f1.Optional = f1.Optional || f2.Optional
							commonFields[k] = f1
						}
					}
				} else {
					delete(commonFields, k)
					delete(commonMethods, k)
				}
			}
			common = next
		}
		return common, commonFields, commonMethods, true
	}
	td := c.typeByID[t]
	if td == nil {
		return nil, nil, nil, false
	}
	c.ensureTypePopulated(td)
	isROView := strings.HasPrefix(t, "ro:") || (c.readonlyViewBase[t] != "" && c.readonlyViewBase[t] != t)
	fieldInfo = map[string]tsfgHirField{}
	methodInfo = map[string]tsfgHirMethodSlot{}
	seen := map[string]bool{}
	for _, f := range td.Fields {
		if !seen[f.Name] {
			seen[f.Name] = true
			keys = append(keys, f.Name)
		}
		fc := f
		if isROView {
			fc.Readonly = true
		}
		fieldInfo[f.Name] = fc
	}
	for _, m := range td.Methods {
		if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" || m.Kind == "call_sig" {
			continue
		}
		if isROView && m.Kind == "setter" {
			continue
		}
		if !seen[m.Name] {
			seen[m.Name] = true
			keys = append(keys, m.Name)
		}
		if prev, exists := methodInfo[m.Name]; !exists || (prev.Kind == "setter" && m.Kind == "getter") {
			methodInfo[m.Name] = m
		}
	}
	return keys, fieldInfo, methodInfo, true
}

func (c *hirCompiler) resolveKeyOfType(targetNode *ast.Node, subst map[string]string, depth int) (string, bool) {
	if targetNode == nil || depth > 24 {
		return "", false
	}
	innerT := c.resolveTypeNode(targetNode, subst, depth+1)
	if innerT == "" || innerT == "unknown" || isSyntheticMtp(innerT) {
		return "", false
	}
	if keys, _, _, ok := c.extractHirTypeKeys(innerT); ok {
		if len(keys) == 0 {
			if td := c.typeByID[innerT]; td != nil && c.structLitOpenVal[td.ID] != "" {
				return "string", true
			}
			return "never", true
		}
		return "string", true
	}
	if elems := parseTupleTypes(innerT); len(elems) > 0 {
		return "string", true
	}
	if _, ok := extractIndexableElem(innerT); ok {
		return "string", true
	}
	if k, _, ok := parseTwoGenericTypeArgs(innerT, "Record"); ok && k != "" {
		return k, true
	}
	return "", false
}

func (c *hirCompiler) hirTypeExtends(sub, sup string) bool {
	if sub == "" || sup == "" {
		return false
	}
	if sub == "never" || sup == "unknown" || sub == sup {
		return true
	}
	if sub == "null" || sub == "undefined" {
		return slices.Contains(splitUnionTopLevel(sup), sub)
	}
	if sub == "unknown" {
		return sup == "unknown"
	}
	if subParts := splitUnionTopLevel(sub); len(subParts) > 1 {
		for _, arm := range subParts {
			if !c.hirTypeExtends(arm, sup) {
				return false
			}
		}
		return true
	}
	if supParts := splitUnionTopLevel(sup); len(supParts) > 1 {
		for _, arm := range supParts {
			if c.hirTypeExtends(sub, arm) {
				return true
			}
		}
		return false
	}
	if sup == "null" || sup == "undefined" || sup == "never" {
		return sub == sup
	}
	if tsfgScalarTypes[sub] || tsfgScalarTypes[sup] {
		return sub == sup
	}
	hadErr, _ := c.runSpeculative(func() {
		c.checkScalarCompat(sup, sub, nil, nil)
	})
	return !hadErr
}

func hasInferTypeNode(n *ast.Node) bool {
	if n == nil {
		return false
	}
	found := false
	var walk func(cur *ast.Node) bool
	walk = func(cur *ast.Node) bool {
		if cur == nil || found {
			return true
		}
		if cur.Kind == ast.KindInferType {
			found = true
			return true
		}
		cur.ForEachChild(walk)
		return found
	}
	walk(n)
	return found
}

type aliasNodeBinding struct {
	node *ast.Node
	env  map[string]aliasNodeBinding
}

func hasInferTypeNodeInEnv(n *ast.Node, aliasEnv map[string]aliasNodeBinding, depth int) bool {
	if n == nil || depth > 12 {
		return false
	}
	found := false
	var walk func(cur *ast.Node) bool
	walk = func(cur *ast.Node) bool {
		if cur == nil || found {
			return true
		}
		if cur.Kind == ast.KindInferType {
			found = true
			return true
		}
		if cur.Kind == ast.KindTypeReference && aliasEnv != nil {
			tr := cur.AsTypeReferenceNode()
			if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
				if b, ok := aliasEnv[entityNameText(tr.TypeName)]; ok && b.node != nil {
					if hasInferTypeNodeInEnv(b.node, b.env, depth+1) {
						found = true
						return true
					}
				}
			}
		}
		cur.ForEachChild(walk)
		return found
	}
	walk(n)
	return found
}

func extractArrayRestInferElemPat(n *ast.Node) (*ast.Node, bool) {
	for n != nil && n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
	}
	if n == nil {
		return nil, false
	}
	switch n.Kind {
	case ast.KindArrayType:
		return n.AsArrayTypeNode().ElementType, true
	case ast.KindTypeOperator:
		if n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			return extractArrayRestInferElemPat(n.AsTypeOperatorNode().Type)
		}
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		nm := entityNameText(tr.TypeName)
		if (nm == "Array" || nm == "ReadonlyArray") && tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			return tr.TypeArguments.Nodes[0], true
		}
	}
	return nil, false
}

func (c *hirCompiler) matchInferTypePattern(pat *ast.Node, actual string, subst map[string]string, out map[string]string, depth int) bool {
	return c.matchInferTypePatternWithAlias(pat, actual, subst, nil, out, false, depth)
}

func (c *hirCompiler) matchInferTypePatternWithAlias(pat *ast.Node, actual string, subst map[string]string, aliasEnv map[string]aliasNodeBinding, out map[string]string, contra bool, depth int) bool {
	if pat == nil || actual == "" || depth > 16 {
		return false
	}
	for pat.Kind == ast.KindParenthesizedType {
		pat = pat.AsParenthesizedTypeNode().Type
		if pat == nil {
			return false
		}
	}
	matchRestParam := func(pd *ast.ParameterDeclaration, ps []string, i int) bool {
		if pd.Type == nil {
			return true
		}
		if elemPat, okArr := extractArrayRestInferElemPat(pd.Type); okArr && hasInferTypeNodeInEnv(elemPat, aliasEnv, 0) {
			elemActual := "never"
			if i < len(ps) {
				elemActual = canonicalUnion(ps[i:])
			}
			return c.matchInferTypePatternWithAlias(elemPat, elemActual, subst, aliasEnv, out, !contra, depth+1)
		}
		if pd.Type.Kind == ast.KindInferType || hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
			return c.matchInferTypePatternWithAlias(pd.Type, "["+strings.Join(ps[i:], ",")+"]", subst, aliasEnv, out, !contra, depth+1)
		}
		restT := c.resolveTypeNode(pd.Type, subst, depth+1)
		if restT != "" && restT != "unknown" {
			if el, okEl := extractIndexableElem(restT); okEl {
				if el != "unknown" {
					for j := i; j < len(ps); j++ {
						if !contra {
							if !c.hirTypeExtends(el, ps[j]) {
								return false
							}
						} else if !c.hirTypeExtends(ps[j], el) {
							return false
						}
					}
				}
			} else if tElems, _, isTup := parseTupleOrEmpty(restT); isTup {
				if len(ps)-i > len(tElems) {
					return false
				}
				for j := i; j < len(ps); j++ {
					if !contra {
						if !c.hirTypeExtends(tElems[j-i], ps[j]) {
							return false
						}
					} else if !c.hirTypeExtends(ps[j], tElems[j-i]) {
						return false
					}
				}
			}
		}
		return true
	}
	switch pat.Kind {
	case ast.KindInferType:
		it := pat.AsInferTypeNode()
		if it.TypeParameter != nil && it.TypeParameter.Name() != nil {
			tp := it.TypeParameter.AsTypeParameterDeclaration()
			if tp.Constraint != nil {
				ct := c.resolveTypeNode(tp.Constraint, subst, depth+1)
				if !c.hirTypeExtends(actual, ct) {
					return false
				}
			}
			name := it.TypeParameter.Name().Text()
			if prev, ok := out[name]; ok && prev != actual {
				out[name] = canonicalUnion([]string{prev, actual})
			} else {
				out[name] = actual
			}
			return true
		}
		return false
	case ast.KindArrayType:
		if el, ok := parseGenericTypeArg(actual, "Array"); ok {
			return c.matchInferTypePatternWithAlias(pat.AsArrayTypeNode().ElementType, el, subst, aliasEnv, out, contra, depth+1)
		}
		return false
	case ast.KindTypeOperator:
		if pat.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			inner := pat.AsTypeOperatorNode().Type
			for inner != nil && inner.Kind == ast.KindParenthesizedType {
				inner = inner.AsParenthesizedTypeNode().Type
			}
			if inner != nil && inner.Kind == ast.KindArrayType {
				if el, _, ok := parseArrayLikeElem(actual); ok {
					return c.matchInferTypePatternWithAlias(inner.AsArrayTypeNode().ElementType, el, subst, aliasEnv, out, contra, depth+1)
				}
				return false
			}
			return c.matchInferTypePatternWithAlias(inner, actual, subst, aliasEnv, out, contra, depth+1)
		}
		return false
	case ast.KindUnionType:
		ut := pat.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return false
		}
		var fixedPats []*ast.Node
		var inferPats []*ast.Node
		for _, m := range ut.Types.Nodes {
			if hasInferTypeNodeInEnv(m, aliasEnv, 0) {
				inferPats = append(inferPats, m)
			} else {
				fixedPats = append(fixedPats, m)
			}
		}
		if len(inferPats) > 0 {
			var fixedTypes []string
			for _, fp := range fixedPats {
				if ft := c.resolveTypeNodeWithAliasEnv(fp, subst, aliasEnv, depth+1); ft != "" {
					fixedTypes = append(fixedTypes, splitUnionTopLevel(ft)...)
				}
			}
			actArms := splitUnionTopLevel(actual)
			var remArms []string
			for _, arm := range actArms {
				matchedFixed := false
				for _, ft := range fixedTypes {
					if !contra {
						if c.hirTypeExtends(arm, ft) {
							matchedFixed = true
							break
						}
					} else if c.hirTypeExtends(ft, arm) {
						matchedFixed = true
						break
					}
				}
				if !matchedFixed {
					remArms = append(remArms, arm)
				}
			}
			if len(remArms) == 0 {
				return c.matchInferTypePatternWithAlias(inferPats[0], "never", subst, aliasEnv, out, contra, depth+1)
			}
			if len(inferPats) == 1 {
				return c.matchInferTypePatternWithAlias(inferPats[0], canonicalUnion(remArms), subst, aliasEnv, out, contra, depth+1)
			}
			for _, arm := range remArms {
				matchedAny := false
				for _, ip := range inferPats {
					trial := map[string]string{}
					for k, v := range out {
						trial[k] = v
					}
					if c.matchInferTypePatternWithAlias(ip, arm, subst, aliasEnv, trial, contra, depth+1) {
						for k, v := range trial {
							out[k] = v
						}
						matchedAny = true
						break
					}
				}
				if !matchedAny {
					return false
				}
			}
			return true
		}
	case ast.KindTupleType:
		tElems, _, isTup := parseTupleOrEmpty(actual)
		if !isTup {
			return false
		}
		pElems := pat.AsTupleTypeNode().Elements.Nodes
		isOptTuplePatElem := func(pe *ast.Node) bool {
			return pe.Kind == ast.KindOptionalType || (pe.Kind == ast.KindNamedTupleMember && pe.AsNamedTupleMember().QuestionToken != nil)
		}
		unwrapTuplePatElem := func(pe *ast.Node) *ast.Node {
			if pe.Kind == ast.KindNamedTupleMember {
				pe = pe.AsNamedTupleMember().Type
			}
			if pe.Kind == ast.KindOptionalType {
				pe = pe.AsOptionalTypeNode().Type
			}
			return pe
		}
		restIdx := -1
		for i, pe := range pElems {
			if pe.Kind == ast.KindRestType || (pe.Kind == ast.KindNamedTupleMember && pe.AsNamedTupleMember().DotDotDotToken != nil) {
				restIdx = i
				break
			}
		}
		if restIdx < 0 {
			minLen := 0
			for _, pe := range pElems {
				if !isOptTuplePatElem(pe) {
					minLen++
				}
			}
			if len(tElems) < minLen || len(tElems) > len(pElems) {
				return false
			}
			for i, pe := range pElems {
				actElem := "undefined"
				if i < len(tElems) {
					actElem = tElems[i]
				}
				if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pe), actElem, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
			}
			return true
		}
		preLen := restIdx
		sufLen := len(pElems) - restIdx - 1
		minPre := 0
		for i := 0; i < preLen; i++ {
			if !isOptTuplePatElem(pElems[i]) {
				minPre++
			}
		}
		if len(tElems) < minPre+sufLen {
			return false
		}
		usedPre := preLen
		if avail := len(tElems) - sufLen; avail < usedPre {
			usedPre = avail
		}
		for i := 0; i < usedPre; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[i]), tElems[i], subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		for i := usedPre; i < preLen; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[i]), "undefined", subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		for i := 0; i < sufLen; i++ {
			if !c.matchInferTypePatternWithAlias(unwrapTuplePatElem(pElems[restIdx+1+i]), tElems[len(tElems)-sufLen+i], subst, aliasEnv, out, contra, depth+1) {
				return false
			}
		}
		mid := tElems[usedPre : len(tElems)-sufLen]
		var restInner *ast.Node
		if pElems[restIdx].Kind == ast.KindRestType {
			restInner = pElems[restIdx].AsRestTypeNode().Type
		} else if pElems[restIdx].Kind == ast.KindNamedTupleMember {
			restInner = pElems[restIdx].AsNamedTupleMember().Type
		}
		if restInner == nil {
			return true
		}
		if elemPat, okArr := extractArrayRestInferElemPat(restInner); okArr && hasInferTypeNodeInEnv(elemPat, aliasEnv, 0) {
			elemActual := "never"
			if len(mid) > 0 {
				elemActual = canonicalUnion(mid)
			}
			return c.matchInferTypePatternWithAlias(elemPat, elemActual, subst, aliasEnv, out, contra, depth+1)
		}
		if restInner.Kind == ast.KindInferType || hasInferTypeNodeInEnv(restInner, aliasEnv, 0) {
			restVal := "[" + strings.Join(mid, ",") + "]"
			if usedPre < preLen && len(mid) == 0 {
				// Matches TS 7.0.2: when optional prefix consumes all source slots, rest `...infer R`
				// receives no candidate and defaults to its constraint (or `unknown[]`).
				restVal = "Array<unknown>"
				if restInner.Kind == ast.KindInferType {
					if tp := restInner.AsInferTypeNode().TypeParameter; tp != nil && tp.AsTypeParameterDeclaration().Constraint != nil {
						if ct := c.resolveTypeNodeWithAliasEnv(tp.AsTypeParameterDeclaration().Constraint, subst, aliasEnv, depth+1); ct != "" {
							restVal = ct
						}
					}
				}
			}
			return c.matchInferTypePatternWithAlias(restInner, restVal, subst, aliasEnv, out, contra, depth+1)
		}
		restT := c.resolveTypeNodeWithAliasEnv(restInner, subst, aliasEnv, depth+1)
		if restT == "" || restT == "unknown" {
			return false
		}
		if el, okEl := extractIndexableElem(restT); okEl {
			for _, m := range mid {
				if !contra {
					if !c.hirTypeExtends(m, el) {
						return false
					}
				} else if !c.hirTypeExtends(el, m) {
					return false
				}
			}
			return true
		}
		if rtElems, _, isRTup := parseTupleOrEmpty(restT); isRTup {
			if len(mid) != len(rtElems) {
				return false
			}
			for j := range mid {
				if !contra {
					if !c.hirTypeExtends(mid[j], rtElems[j]) {
						return false
					}
				} else if !c.hirTypeExtends(rtElems[j], mid[j]) {
					return false
				}
			}
			return true
		}
		return false
	case ast.KindTypeLiteral:
		tl := pat.AsTypeLiteralNode()
		td := c.typeByID[actual]
		_, _, isFnActual := parseFnSigType(actual)
		if td == nil && !isFnActual {
			return false
		}
		if td != nil {
			c.ensureTypePopulated(td)
		}
		if tl.Members == nil {
			return true
		}
		for _, m := range tl.Members.Nodes {
			switch m.Kind {
			case ast.KindCallSignature:
				cs := m.AsCallSignatureDeclaration()
				var cps []string
				var crt string
				hasSig := false
				if isFnActual {
					cps, crt, hasSig = parseFnSigType(actual)
				} else if td != nil {
					if slot := c.findMethod(td, "__call__", "call_sig"); slot != nil {
						if fn := c.fnByID[slot.FunctionID]; fn != nil {
							for pi := 0; pi < len(fn.Params); pi++ {
								cps = append(cps, fn.Params[pi].Type)
							}
							crt = c.ensureFunctionReturnType(fn)
						} else {
							cps, crt = slot.ParamTypes, slot.ReturnType
						}
						hasSig = true
					}
				}
				if !hasSig {
					return false
				}
				if cs.Type != nil && !c.matchInferTypePatternWithAlias(cs.Type, crt, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
				if csParams := runtimeParamNodes(cs.Parameters); len(csParams) > 0 {
					hasRest := false
					patCount := 0
					for pi, p := range csParams {
						pd := p.AsParameterDeclaration()
						if pd.DotDotDotToken != nil {
							hasRest = true
							if !matchRestParam(pd, cps, pi) {
								return false
							}
							break
						}
						patCount++
						if pi >= len(cps) {
							if contra {
								if pd.QuestionToken == nil && pd.Initializer == nil {
									return false
								}
								continue
							}
							if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
								if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
									return false
								}
							}
							continue
						}
						if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, cps[pi], subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					if !hasRest && !contra && len(cps) > patCount {
						for j := patCount; j < len(cps); j++ {
							if removeUndefinedUnion(cps[j]) == cps[j] {
								return false
							}
						}
					}
				}
			case ast.KindPropertySignature:
				if td == nil {
					return false
				}
				ps := m.AsPropertySignatureDeclaration()
				fname, ok := safePropNameText(ps.Name())
				if !ok {
					return false
				}
				ft, fIdx := c.resolveMemberField(actual, fname)
				if fIdx < 0 {
					if gs := c.findMethod(td, fname, "getter"); gs != nil {
						if fn := c.fnByID[gs.FunctionID]; fn != nil {
							ft = c.ensureFunctionReturnType(fn)
						} else {
							ft = gs.ReturnType
						}
						fIdx = 0
					}
				}
				if fIdx < 0 {
					if ps.QuestionToken() != nil {
						continue
					}
					return false
				}
				if ps.Type != nil && !c.matchInferTypePatternWithAlias(ps.Type, ft, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
			case ast.KindMethodSignature:
				if td == nil {
					return false
				}
				ms := m.AsMethodSignatureDeclaration()
				mname, ok := safePropNameText(ms.Name())
				if !ok {
					return false
				}
				slot := c.findMethod(td, mname, "method")
				var mFnSig string
				if slot != nil {
					var mps []string
					var mrt string
					if fn := c.fnByID[slot.FunctionID]; fn != nil {
						for pi := 1; pi < len(fn.Params); pi++ {
							mps = append(mps, fn.Params[pi].Type)
						}
						mrt = c.ensureFunctionReturnType(fn)
					} else {
						mps, mrt = slot.ParamTypes, slot.ReturnType
					}
					mFnSig = formatFnSigType(mps, mrt)
				} else if ft, fIdx := c.resolveMemberField(actual, mname); fIdx >= 0 {
					if _, _, okFn := parseFnSigType(ft); okFn {
						mFnSig = ft
					}
				}
				if mFnSig == "" {
					if ms.QuestionToken() != nil {
						continue
					}
					return false
				}
				mps, mrt, _ := parseFnSigType(mFnSig)
				if ms.Type != nil && !c.matchInferTypePatternWithAlias(ms.Type, mrt, subst, aliasEnv, out, contra, depth+1) {
					return false
				}
				if msParams := runtimeParamNodes(ms.Parameters); len(msParams) > 0 {
					hasRest := false
					patCount := 0
					for pi, p := range msParams {
						pd := p.AsParameterDeclaration()
						if pd.DotDotDotToken != nil {
							hasRest = true
							if !matchRestParam(pd, mps, pi) {
								return false
							}
							break
						}
						patCount++
						if pi >= len(mps) {
							if contra {
								if pd.QuestionToken == nil && pd.Initializer == nil {
									return false
								}
								continue
							}
							if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
								if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
									return false
								}
							}
							continue
						}
						if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, mps[pi], subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					if !hasRest && !contra && len(mps) > patCount {
						for j := patCount; j < len(mps); j++ {
							if removeUndefinedUnion(mps[j]) == mps[j] {
								return false
							}
						}
					}
				}
			}
		}
		return true
	case ast.KindFunctionType:
		ft := pat.AsFunctionTypeNode()
		ps, rt, ok := parseFnSigType(actual)
		if !ok {
			return false
		}
		fnOptMask := c.activeCheckFnOptMask
		c.activeCheckFnOptMask = nil
		defer func() { c.activeCheckFnOptMask = fnOptMask }()
		if ft.Type != nil && !c.matchInferTypePatternWithAlias(ft.Type, rt, subst, aliasEnv, out, contra, depth+1) {
			return false
		}
		hasRest := false
		patCount := 0
		if ftParams := runtimeParamNodes(ft.Parameters); len(ftParams) > 0 {
			for i, p := range ftParams {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil {
					hasRest = true
					if !matchRestParam(pd, ps, i) {
						return false
					}
					break
				}
				patCount++
				if i >= len(ps) {
					if contra {
						if pd.QuestionToken == nil && pd.Initializer == nil {
							return false
						}
						continue
					}
					if pd.Type != nil && hasInferTypeNodeInEnv(pd.Type, aliasEnv, 0) {
						if !c.matchInferTypePatternWithAlias(pd.Type, "unknown", subst, aliasEnv, out, !contra, depth+1) {
							return false
						}
					}
					continue
				}
				if pd.Type != nil && !c.matchInferTypePatternWithAlias(pd.Type, ps[i], subst, aliasEnv, out, !contra, depth+1) {
					return false
				}
			}
		}
		if !hasRest && !contra && len(ps) > patCount {
			for j := patCount; j < len(ps); j++ {
				isOpt := false
				if fnOptMask != nil {
					isOpt = j < len(fnOptMask) && fnOptMask[j]
				} else {
					isOpt = removeUndefinedUnion(ps[j]) != ps[j]
				}
				if !isOpt {
					return false
				}
			}
		}
		return true
	case ast.KindTypeReference:
		tr := pat.AsTypeReferenceNode()
		nm := entityNameText(tr.TypeName)
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && aliasEnv != nil {
			if b, ok := aliasEnv[nm]; ok && b.node != nil {
				return c.matchInferTypePatternWithAlias(b.node, actual, subst, b.env, out, contra, depth+1)
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 {
			switch nm {
			case "Array":
				if el, ok := parseGenericTypeArg(actual, "Array"); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "ReadonlyArray":
				if el, _, ok := parseArrayLikeElem(actual); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "ReadSpan", "Span", "Set", "Handle", "Promise", "PromiseLike", "StorageReadBuffer", "StorageBuffer", "UniformBuffer":
				if el, ok := parseGenericTypeArg(actual, nm); ok {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], el, subst, aliasEnv, out, contra, depth+1)
				}
			case "Readonly":
				if strings.HasPrefix(actual, "ro:") {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], actual[3:], subst, aliasEnv, out, contra, depth+1)
				}
				if baseID := c.readonlyViewBase[actual]; baseID != "" {
					return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], baseID, subst, aliasEnv, out, contra, depth+1)
				}
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 && (nm == "Map" || nm == "Record") {
			if k, v, ok := parseTwoGenericTypeArgs(actual, nm); ok {
				return c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[0], k, subst, aliasEnv, out, contra, depth+1) &&
					c.matchInferTypePatternWithAlias(tr.TypeArguments.Nodes[1], v, subst, aliasEnv, out, contra, depth+1)
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
				ad := aliasDecl.AsTypeAliasDeclaration()
				if ad.Type != nil {
					nextEnv := map[string]aliasNodeBinding{}
					if ad.TypeParameters != nil {
						for i, tp := range ad.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
								nextEnv[tp.Name().Text()] = aliasNodeBinding{node: tr.TypeArguments.Nodes[i], env: aliasEnv}
							} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
								nextEnv[tp.Name().Text()] = aliasNodeBinding{node: def, env: nil}
							}
						}
					}
					return c.matchInferTypePatternWithAlias(ad.Type, actual, subst, nextEnv, out, contra, depth+1)
				}
			}
			var decl *ast.Node
			if d, ok := c.classDecls[sym]; ok {
				decl = d
			} else if d, ok := c.ifaceDecls[sym]; ok {
				decl = d
			}
			if decl != nil && c.classDeclByTypeID[actual] == decl && tr.TypeArguments != nil {
				actArgs := c.concreteTypeArgsInDeclOrder(actual, decl)
				if len(actArgs) == len(tr.TypeArguments.Nodes) {
					for i, argN := range tr.TypeArguments.Nodes {
						if !c.matchInferTypePatternWithAlias(argN, actArgs[i], subst, aliasEnv, out, contra, depth+1) {
							return false
						}
					}
					return true
				}
			}
		}
	}
	if !hasInferTypeNodeInEnv(pat, aliasEnv, 0) {
		pt := c.resolveTypeNodeWithAliasEnv(pat, subst, aliasEnv, depth+1)
		if contra {
			return c.hirTypeExtends(pt, actual)
		}
		return c.hirTypeExtends(actual, pt)
	}
	return false
}

func (c *hirCompiler) resolveTypeNodeWithAliasEnv(node *ast.Node, subst map[string]string, aliasEnv map[string]aliasNodeBinding, depth int) string {
	if len(aliasEnv) == 0 || depth > 20 {
		return c.resolveTypeNode(node, subst, depth)
	}
	extSubst := map[string]string{}
	for k, v := range subst {
		extSubst[k] = v
	}
	for k, b := range aliasEnv {
		if b.node != nil && !hasInferTypeNodeInEnv(b.node, b.env, 0) {
			extSubst[k] = c.resolveTypeNodeWithAliasEnv(b.node, subst, b.env, depth+1)
		}
	}
	return c.resolveTypeNode(node, extSubst, depth+1)
}

func (c *hirCompiler) resolveConditionalType(ct *ast.ConditionalTypeNode, subst map[string]string, depth int) string {
	if ct == nil || depth > 24 {
		return "unknown"
	}
	checkNode := ct.CheckType
	for checkNode != nil && checkNode.Kind == ast.KindParenthesizedType {
		checkNode = checkNode.AsParenthesizedTypeNode().Type
	}
	nakedTP := ""
	if checkNode != nil && checkNode.Kind == ast.KindTypeReference {
		tr := checkNode.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if subst != nil {
				if _, ok := subst[tr.TypeName.Text()]; ok {
					nakedTP = tr.TypeName.Text()
				}
			}
		}
	}
	checkT := c.resolveTypeNode(ct.CheckType, subst, depth+1)
	if checkT == "" || checkT == "unknown" || isSyntheticMtp(checkT) {
		return "unknown"
	}
	hasInfer := hasInferTypeNode(ct.ExtendsType)
	extTags, hasExtTags := c.extractTypeNodeLiteralTags(ct.ExtendsType, c.activeLitSubst, 0)
	checkTags, hasCheckTags := c.extractTypeNodeLiteralTags(ct.CheckType, c.activeLitSubst, 0)

	evalOne := func(armType string, armLitTags []string, armSubst map[string]string, armLit map[string][]string, armNodes map[string]typeNodeBinding) string {
		prevLit := c.activeLitSubst
		c.activeLitSubst = armLit
		defer func() { c.activeLitSubst = prevLit }()
		prevNodes := c.activeTypeNodeSubst
		c.activeTypeNodeSubst = armNodes
		defer func() { c.activeTypeNodeSubst = prevNodes }()
		if hasInfer {
			inferOut := map[string]string{}
			prevFnOptMask := c.activeCheckFnOptMask
			if armType == checkT {
				c.activeCheckFnOptMask = c.extractFnOptParamMask(ct.CheckType, armSubst, c.activeFnOptParamSubst, 0)
			} else {
				c.activeCheckFnOptMask = nil
			}
			matched := c.matchInferTypePattern(ct.ExtendsType, armType, armSubst, inferOut, depth+1)
			c.activeCheckFnOptMask = prevFnOptMask
			if matched {
				trueSubst := map[string]string{}
				for k, v := range armSubst {
					trueSubst[k] = v
				}
				for k, v := range inferOut {
					trueSubst[k] = v
				}
				return c.resolveTypeNode(ct.TrueType, trueSubst, depth+1)
			}
			return c.resolveTypeNode(ct.FalseType, armSubst, depth+1)
		}
		matched := false
		if hasExtTags {
			if len(armLitTags) > 0 {
				matched = true
				for _, tg := range armLitTags {
					if !litTagMatchesAnyExtTag(tg, extTags) {
						matched = false
						break
					}
				}
			}
		} else {
			if len(armLitTags) > 0 && allBareNumericLitTags(armLitTags) && !c.typeNodeHasNumericLiteral(ct.ExtendsType, armNodes, 0) {
				extT := c.resolveTypeNode(ct.ExtendsType, armSubst, depth+1)
				matched = true
				for _, tg := range armLitTags {
					if !c.hirNumericLitTagFitsType(tg, extT) {
						matched = false
						break
					}
				}
			} else if armType == checkT || armNodes != nil {
				matched = c.hirTypeNodeExtends(ct.CheckType, ct.ExtendsType, armSubst, armLit, armNodes, armSubst, armLit, armNodes, depth+1)
			} else if c.typeNodeHasNumericLiteral(ct.ExtendsType, c.activeTypeNodeSubst, 0) {
				extNodes := map[string]typeNodeBinding{}
				for k, v := range c.activeTypeNodeSubst {
					if k != nakedTP {
						extNodes[k] = v
					}
				}
				matched = c.hirTypeNodeExtends(ct.CheckType, ct.ExtendsType, armSubst, armLit, extNodes, armSubst, armLit, extNodes, depth+1)
			} else {
				extT := c.resolveTypeNode(ct.ExtendsType, armSubst, depth+1)
				matched = c.hirTypeExtends(armType, extT)
			}
		}
		if matched {
			return c.resolveTypeNode(ct.TrueType, armSubst, depth+1)
		}
		return c.resolveTypeNode(ct.FalseType, armSubst, depth+1)
	}

	if nakedTP != "" {
		if checkT == "never" {
			return "never"
		}
		// Distribute over literal tags when the naked type param carries a union of literal/enum tags (e.g. `"a" | 1`, `5 | 128`, or enum `E`).
		if hasCheckTags && len(checkTags) > 1 {
			var results []string
			for _, tg := range checkTags {
				armSubst := map[string]string{}
				for k, v := range subst {
					armSubst[k] = v
				}
				armType := c.hirTypeForLitTag(tg, checkT)
				armSubst[nakedTP] = armType
				armLit := map[string][]string{}
				for k, v := range c.activeLitSubst {
					armLit[k] = v
				}
				armLit[nakedTP] = []string{tg}
				armNodes := map[string]typeNodeBinding{}
				for k, v := range c.activeTypeNodeSubst {
					if k != nakedTP {
						armNodes[k] = v
					}
				}
				r := evalOne(armType, []string{tg}, armSubst, armLit, armNodes)
				if r != "" && r != "never" {
					results = append(results, r)
				}
			}
			if len(results) == 0 {
				return "never"
			}
			return canonicalUnion(results)
		}
		// Distribute over mixed AST union arms (e.g. `i8 | 5`, `i8 | 128`, or nested union aliases) before HIR erases literals to `i32`/`f64`.
		if tb, okTB := c.activeTypeNodeSubst[nakedTP]; okTB && c.typeNodeHasNumericLiteral(tb.node, tb.nodes, 0) {
			if uArms := c.expandUnionTypeNodeArms(tb.node, tb.subst, tb.lit, tb.nodes, 0); len(uArms) > 1 {
				var results []string
				for _, uArm := range uArms {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armResolved := c.resolveTypeNodeInCtx(uArm.node, uArm.subst, uArm.lit, uArm.nodes, depth+1)
					armSubst[nakedTP] = armResolved
					armLit := map[string][]string{}
					for k, v := range c.activeLitSubst {
						if k != nakedTP {
							armLit[k] = v
						}
					}
					var armTags []string
					if tgs, okT := c.extractTypeNodeLiteralTags(uArm.node, uArm.lit, 0); okT && len(tgs) > 0 {
						armLit[nakedTP] = tgs
						armTags = tgs
					}
					armNodes := map[string]typeNodeBinding{}
					for k, v := range c.activeTypeNodeSubst {
						armNodes[k] = v
					}
					armNodes[nakedTP] = uArm
					r := evalOne(armResolved, armTags, armSubst, armLit, armNodes)
					if r != "" && r != "never" {
						results = append(results, r)
					}
				}
				if len(results) == 0 {
					return "never"
				}
				return canonicalUnion(results)
			}
		}
		if arms := splitUnionTopLevel(checkT); len(arms) > 1 {
			var results []string
			for _, arm := range arms {
				armSubst := map[string]string{}
				for k, v := range subst {
					armSubst[k] = v
				}
				armSubst[nakedTP] = arm
				armLit := map[string][]string{}
				for k, v := range c.activeLitSubst {
					if k != nakedTP {
						armLit[k] = v
					}
				}
				r := evalOne(arm, nil, armSubst, armLit, nil)
				if r != "" && r != "never" {
					results = append(results, r)
				}
			}
			if len(results) == 0 {
				return "never"
			}
			return canonicalUnion(results)
		}
	}
	return evalOne(checkT, checkTags, subst, c.activeLitSubst, c.activeTypeNodeSubst)
}

func removeUndefinedUnion(t string) string {
	parts := splitUnionTopLevel(t)
	if len(parts) <= 1 {
		if t == "undefined" {
			return "never"
		}
		return t
	}
	var kept []string
	for _, p := range parts {
		if p != "undefined" {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return "never"
	}
	return canonicalUnion(kept)
}

func (c *hirCompiler) resolveMappedType(mt *ast.MappedTypeNode, subst map[string]string, depth int) string {
	if mt == nil || mt.TypeParameter == nil || depth > 24 {
		return "unknown"
	}
	tp := mt.TypeParameter.AsTypeParameterDeclaration()
	if tp.Name() == nil || tp.Constraint == nil {
		return "unknown"
	}
	kpName := tp.Name().Text()
	constraint := tp.Constraint
	for constraint != nil && constraint.Kind == ast.KindParenthesizedType {
		constraint = constraint.AsParenthesizedTypeNode().Type
	}
	if constraint == nil {
		return "unknown"
	}

	addRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken
	removeRO := mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind == ast.KindMinusToken
	addOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind != ast.KindMinusToken
	removeOpt := mt.QuestionToken != nil && mt.QuestionToken.Kind == ast.KindMinusToken

	var keys []string
	var origFields map[string]tsfgHirField
	var origMethods map[string]tsfgHirMethodSlot
	isHomomorphic := false
	sourceWasRO := false
	var sourceGuardedMembers map[string]bool
	remappedKeyMap := map[string]string{}
	if constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		targetNode := constraint.AsTypeOperatorNode().Type
		for targetNode != nil && targetNode.Kind == ast.KindParenthesizedType {
			targetNode = targetNode.AsParenthesizedTypeNode().Type
		}
		targetParamName := ""
		if targetNode != nil && targetNode.Kind == ast.KindTypeReference {
			tr := targetNode.AsTypeReferenceNode()
			if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
				nm := entityNameText(tr.TypeName)
				if _, ok := subst[nm]; ok {
					targetParamName = nm
				}
			}
		}
		targetT := c.resolveTypeNode(constraint.AsTypeOperatorNode().Type, subst, depth+1)
		if targetT == "" || targetT == "unknown" || isSyntheticMtp(targetT) {
			return "unknown"
		}
		// Homomorphic mapped types over naked type parameters distribute across union arms
		// (e.g., `DeepRO<Leaf | null>` -> `DeepRO<Leaf> | null`, `MyReq<[i8 | undefined, f32?] | null>` -> `[i8 | undefined, f32] | null`).
		if targetParamName != "" {
			if entries := c.activeTupleOptUnion[targetParamName]; len(entries) > 0 {
				var outArms []string
				prevOpt := c.activeTupleOptSubst
				prevUnion := c.activeTupleOptUnion
				for _, ent := range entries {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armSubst[targetParamName] = ent.armType
					armOpt := map[string][]bool{}
					for k, v := range prevOpt {
						armOpt[k] = v
					}
					if ent.mask != nil {
						armOpt[targetParamName] = ent.mask
					} else {
						delete(armOpt, targetParamName)
					}
					armUnion := map[string][]tupleOptEntry{}
					for k, v := range prevUnion {
						if k != targetParamName {
							armUnion[k] = v
						}
					}
					c.activeTupleOptSubst = armOpt
					c.activeTupleOptUnion = armUnion
					res := c.resolveMappedType(mt, armSubst, depth+1)
					c.activeTupleOptSubst = prevOpt
					c.activeTupleOptUnion = prevUnion
					if res != "" && res != "never" {
						outArms = append(outArms, res)
					}
				}
				if len(outArms) == 0 {
					return "never"
				}
				return canonicalUnion(outArms)
			}
			if arms := splitUnionTopLevel(targetT); len(arms) > 1 {
				var outArms []string
				for _, arm := range arms {
					armSubst := map[string]string{}
					for k, v := range subst {
						armSubst[k] = v
					}
					armSubst[targetParamName] = arm
					if res := c.resolveMappedType(mt, armSubst, depth+1); res != "" && res != "never" {
						outArms = append(outArms, res)
					}
				}
				if len(outArms) == 0 {
					return "never"
				}
				return canonicalUnion(outArms)
			}
		}
		// Homomorphic mapped types over primitives/fixed-width scalars/functions pass through unchanged,
		// and over arrays/tuples preserve array/tuple structure with mapped fixed-width element types.
		if mt.NameType == nil {
			if tsfgScalarTypes[targetT] || targetT == "bool" || targetT == "string" || targetT == "void" ||
				targetT == "null" || targetT == "undefined" || targetT == "never" || targetT == "bigint" || targetT == "StringView" {
				return targetT
			}
			if _, _, isFn := parseFnSigType(targetT); isFn {
				return targetT
			}
			if _, wasRO, isArr := parseArrayLikeElem(targetT); isArr {
				nextSubst := map[string]string{}
				for sk, sv := range subst {
					nextSubst[sk] = sv
				}
				nextSubst[kpName] = "f64"
				nextLit := map[string][]string{}
				for lk, lv := range c.activeLitSubst {
					nextLit[lk] = lv
				}
				nextLit[kpName] = []string{"n:0"}
				prevLit := c.activeLitSubst
				c.activeLitSubst = nextLit
				mappedEl := "unknown"
				if mt.Type != nil {
					mappedEl = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
				}
				c.activeLitSubst = prevLit
				if addOpt {
					mappedEl = addUndefinedUnion(mappedEl)
				} else if removeOpt {
					mappedEl = removeUndefinedUnion(mappedEl)
				}
				outRO := wasRO
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				if outRO {
					return "ReadonlyArray<" + mappedEl + ">"
				}
				return "Array<" + mappedEl + ">"
			}
			if targetT == "[]" || targetT == "ro:[]" {
				outRO := targetT == "ro:[]"
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				if outRO {
					return "ro:[]"
				}
				return "[]"
			}
			if elems := parseTupleTypes(targetT); len(elems) > 0 {
				var optMask []bool
				if removeOpt {
					optMask = c.extractTupleOptMask(constraint.AsTypeOperatorNode().Type, subst, c.activeTupleOptSubst, 0)
				}
				mappedElems := make([]string, len(elems))
				for i := range elems {
					nextSubst := map[string]string{}
					for sk, sv := range subst {
						nextSubst[sk] = sv
					}
					nextSubst[kpName] = "string"
					nextLit := map[string][]string{}
					for lk, lv := range c.activeLitSubst {
						nextLit[lk] = lv
					}
					nextLit[kpName] = []string{fmt.Sprintf("s:%d", i)}
					prevLit := c.activeLitSubst
					c.activeLitSubst = nextLit
					ft := "unknown"
					if mt.Type != nil {
						ft = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
					}
					c.activeLitSubst = prevLit
					if addOpt {
						ft = addUndefinedUnion(ft)
					} else if removeOpt && i < len(optMask) && optMask[i] {
						ft = removeUndefinedUnion(ft)
					}
					mappedElems[i] = ft
				}
				outRO := strings.HasPrefix(targetT, "ro:")
				if addRO {
					outRO = true
				} else if removeRO {
					outRO = false
				}
				res := "[" + strings.Join(mappedElems, ",") + "]"
				if outRO {
					return "ro:" + res
				}
				return res
			}
		}
		if activeBaseID, isActive := c.isTypeActivelyPopulating(targetT); isActive {
			// Defer mapped type expansion until the referenced enclosing class/interface/alias/mapped type finishes populating!
			// Mark `mID` itself as actively populating so outer `Readonly<IdMap<Node>>` and `IdMap<IdMap<Node>>`
			// also defer cleanly until `mID` is populated.
			c.anonSeq++
			mName := fmt.Sprintf("__Mapped_%d", c.anonSeq)
			mID := fmt.Sprintf("mapped:%d:%s", c.anonSeq, activeBaseID)
			mtd := &tsfgHirTypeDecl{
				ID:            mID,
				Name:          mName,
				Kind:          "interface",
				NumericTypeID: c.nextTypeID,
			}
			c.nextTypeID++
			c.typeByID[mID] = mtd
			c.populatingType[mID] = true
			c.types = append(c.types, mtd)
			subCopy := map[string]string{}
			for k, v := range subst {
				subCopy[k] = v
			}
			litCopy := map[string][]string{}
			for k, v := range c.activeLitSubst {
				litCopy[k] = v
			}
			tOptCopy := map[string][]bool{}
			for k, v := range c.activeTupleOptSubst {
				tOptCopy[k] = v
			}
			tUnionCopy := map[string][]tupleOptEntry{}
			for k, v := range c.activeTupleOptUnion {
				tUnionCopy[k] = v
			}
			c.pendingMappedTypes[activeBaseID] = append(c.pendingMappedTypes[activeBaseID], &pendingMappedType{
				td:            mtd,
				baseID:        activeBaseID,
				targetT:       targetT,
				mt:            mt,
				subst:         subCopy,
				litSubst:      litCopy,
				tupleOptSubst: tOptCopy,
				tupleOptUnion: tUnionCopy,
				depth:         depth + 1,
			})
			return mID
		}
		sourceWasRO = strings.HasPrefix(targetT, "ro:") || c.readonlyViewBase[targetT] != ""
		sourceGuardedMembers = c.readonlyGuardedMembers[targetT]
		if ks, fi, mi, ok := c.extractHirTypeKeys(targetT); ok {
			keys = ks
			origFields = fi
			origMethods = mi
			isHomomorphic = true
		} else if td := c.typeByID[targetT]; td != nil && c.structLitOpenVal[td.ID] != "" {
			nextSubst := map[string]string{}
			for k, v := range subst {
				nextSubst[k] = v
			}
			nextSubst[kpName] = "string"
			vt := "unknown"
			if mt.Type != nil {
				vt = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
			}
			id := c.internStructLitWithOpenVal(nil, nil, vt)
			if mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken {
				return c.makeReadonlyType(id, depth+1)
			}
			return id
		}
	} else if tags, okLit := c.extractTypeNodeLiteralTags(constraint, c.activeLitSubst, 0); okLit && len(tags) > 0 {
		for _, tg := range tags {
			if strings.HasPrefix(tg, "s:") {
				keys = append(keys, tg[2:])
			}
		}
	} else if c.resolveTypeNode(constraint, subst, depth+1) == "string" {
		nextSubst := map[string]string{}
		for k, v := range subst {
			nextSubst[k] = v
		}
		nextSubst[kpName] = "string"
		vt := "unknown"
		if mt.Type != nil {
			vt = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
		}
		id := c.internStructLitWithOpenVal(nil, nil, vt)
		if mt.ReadonlyToken != nil && mt.ReadonlyToken.Kind != ast.KindMinusToken {
			return c.makeReadonlyType(id, depth+1)
		}
		return id
	}

	if !isHomomorphic && len(keys) == 0 {
		return "unknown"
	}

	var homomorphicTargetT string
	var homomorphicTargetTD *tsfgHirTypeDecl
	if isHomomorphic && constraint.Kind == ast.KindTypeOperator && constraint.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		homomorphicTargetT = c.resolveTypeNode(constraint.AsTypeOperatorNode().Type, subst, depth+1)
		homomorphicTargetTD = c.typeByID[homomorphicTargetT]
	}
	isIdentityIndexedAccess := func(valNode *ast.Node, curSubst map[string]string) bool {
		if !isHomomorphic || homomorphicTargetT == "" || valNode == nil {
			return false
		}
		for valNode != nil && valNode.Kind == ast.KindParenthesizedType {
			valNode = valNode.AsParenthesizedTypeNode().Type
		}
		if valNode == nil || valNode.Kind != ast.KindIndexedAccessType {
			return false
		}
		iat := valNode.AsIndexedAccessTypeNode()
		idxN := iat.IndexType
		for idxN != nil && idxN.Kind == ast.KindParenthesizedType {
			idxN = idxN.AsParenthesizedTypeNode().Type
		}
		if idxN == nil || idxN.Kind != ast.KindTypeReference {
			return false
		}
		idxTR := idxN.AsTypeReferenceNode()
		if (idxTR.TypeArguments != nil && len(idxTR.TypeArguments.Nodes) > 0) || entityNameText(idxTR.TypeName) != kpName {
			return false
		}
		return c.resolveTypeNode(iat.ObjectType, curSubst, depth+1) == homomorphicTargetT
	}
	var fields []tsfgHirField
	var methods []tsfgHirMethodSlot
	for _, k := range keys {
		nextSubst := map[string]string{}
		for sk, sv := range subst {
			nextSubst[sk] = sv
		}
		nextSubst[kpName] = "string"
		nextLit := map[string][]string{}
		for lk, lv := range c.activeLitSubst {
			nextLit[lk] = lv
		}
		nextLit[kpName] = []string{"s:" + k}
		prevLit := c.activeLitSubst
		c.activeLitSubst = nextLit

		outKey := k
		skipKey := false
		if mt.NameType != nil {
			remapped := c.resolveTypeNode(mt.NameType, nextSubst, depth+1)
			if remapped == "never" {
				skipKey = true
			} else if rTags, okR := c.extractTypeNodeLiteralTags(mt.NameType, nextLit, 0); okR && len(rTags) == 1 && strings.HasPrefix(rTags[0], "s:") {
				outKey = rTags[0][2:]
			}
		}
		if skipKey {
			c.activeLitSubst = prevLit
			continue
		}
		remappedKeyMap[k] = outKey

		isRO := false
		wasOpt := false
		isOpt := false
		if orig, hasOrig := origFields[k]; hasOrig {
			isRO = orig.Readonly
			wasOpt = orig.Optional
			isOpt = orig.Optional
		} else if origM, isMeth := origMethods[k]; isMeth && origM.Kind == "getter" {
			if homomorphicTargetTD != nil && c.findMethod(homomorphicTargetTD, k, "setter") == nil {
				isRO = true
			}
		}
		if addRO {
			isRO = true
		} else if removeRO {
			isRO = false
		}
		if addOpt {
			isOpt = true
		} else if removeOpt {
			isOpt = false
		}

		if origM, isMeth := origMethods[k]; isMeth {
			if _, alsoField := origFields[k]; !alsoField && isIdentityIndexedAccess(mt.Type, nextSubst) {
				if origM.Kind == "method" {
					ps, rt := c.resolveMethodSlotSig(origM)
					mOpt := origM.Optional
					if addOpt {
						mOpt = true
					} else if removeOpt {
						mOpt = false
					}
					methods = append(methods, tsfgHirMethodSlot{
						Name:       outKey,
						Kind:       "method",
						Optional:   mOpt,
						ParamTypes: ps,
						ReturnType: rt,
					})
					c.activeLitSubst = prevLit
					continue
				}
				if !addOpt {
					if !(addRO && origM.Kind == "setter") {
						ps, rt := c.resolveMethodSlotSig(origM)
						methods = append(methods, tsfgHirMethodSlot{
							Name:       outKey,
							Kind:       origM.Kind,
							ParamTypes: ps,
							ReturnType: rt,
						})
						if origM.Kind == "getter" && !addRO && homomorphicTargetTD != nil {
							if pairedSet := c.findMethod(homomorphicTargetTD, k, "setter"); pairedSet != nil {
								sps, srt := c.resolveMethodSlotSig(*pairedSet)
								methods = append(methods, tsfgHirMethodSlot{
									Name:       outKey,
									Kind:       "setter",
									ParamTypes: sps,
									ReturnType: srt,
								})
							}
						}
					}
					c.activeLitSubst = prevLit
					continue
				}
			}
		}

		ft := "unknown"
		if mt.Type != nil {
			ft = c.resolveTypeNode(mt.Type, nextSubst, depth+1)
		}
		c.activeLitSubst = prevLit
		if isOpt {
			ft = addUndefinedUnion(ft)
		} else if removeOpt && wasOpt {
			ft = removeUndefinedUnion(ft)
		}
		fields = append(fields, tsfgHirField{
			Name:     outKey,
			Type:     ft,
			Index:    len(fields),
			Readonly: isRO,
			Optional: isOpt,
		})
	}
	if len(fields) == 0 && len(methods) == 0 {
		return c.emptyObjectTypeID()
	}
	id := c.internStructLitWithMethods(fields, methods)
	if !removeRO && len(sourceGuardedMembers) > 0 {
		if c.readonlyGuardedMembers[id] == nil {
			c.readonlyGuardedMembers[id] = map[string]bool{}
		}
		for k, v := range sourceGuardedMembers {
			if v {
				if mappedKey, ok := remappedKeyMap[k]; ok {
					c.readonlyGuardedMembers[id][mappedKey] = true
				}
			}
		}
	}
	if addRO || (sourceWasRO && !removeRO) {
		return c.makeReadonlyType(id, depth+1)
	}
	return id
}

func (c *hirCompiler) populateMappedTypeDecl(mtd *tsfgHirTypeDecl, targetT string, mt *ast.MappedTypeNode, subst map[string]string, litSubst map[string][]string, tupleOptSubst map[string][]bool, tupleOptUnion map[string][]tupleOptEntry, depth int) {
	if mtd == nil || mt == nil || c.populatedType[mtd.ID] {
		return
	}
	prevLit := c.activeLitSubst
	prevTupleOpt := c.activeTupleOptSubst
	prevTupleUnion := c.activeTupleOptUnion
	c.activeLitSubst = litSubst
	c.activeTupleOptSubst = tupleOptSubst
	c.activeTupleOptUnion = tupleOptUnion
	resolvedID := c.resolveMappedType(mt, subst, depth)
	c.activeLitSubst = prevLit
	c.activeTupleOptSubst = prevTupleOpt
	c.activeTupleOptUnion = prevTupleUnion
	if rtd := c.typeByID[resolvedID]; rtd != nil && rtd.ID != mtd.ID {
		c.ensureTypePopulated(rtd)
		mtd.Fields = append([]tsfgHirField(nil), rtd.Fields...)
		mtd.Methods = append([]tsfgHirMethodSlot(nil), rtd.Methods...)
		if ov := c.structLitOpenVal[rtd.ID]; ov != "" {
			c.structLitOpenVal[mtd.ID] = ov
		}
		if strings.HasPrefix(resolvedID, "ro:") || c.readonlyViewBase[resolvedID] != "" {
			allFieldsRO := true
			for _, f := range mtd.Fields {
				if !f.Readonly {
					allFieldsRO = false
					break
				}
			}
			if allFieldsRO {
				c.readonlyViewBase[mtd.ID] = mtd.ID
			}
		}
		if g := c.readonlyGuardedMembers[resolvedID]; len(g) > 0 {
			if c.readonlyGuardedMembers[mtd.ID] == nil {
				c.readonlyGuardedMembers[mtd.ID] = map[string]bool{}
			}
			for k, v := range g {
				if v {
					c.readonlyGuardedMembers[mtd.ID][k] = true
				}
			}
		}
		computeAliasLayoutHash(mtd)
	}
	delete(c.populatingType, mtd.ID)
	c.populatedType[mtd.ID] = true
	if roTD := c.typeByID["ro:"+mtd.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, mtd)
	}
	c.flushPendingMappedTypes(mtd.ID)
}

func (c *hirCompiler) resolveIndexedAccessType(objT string, idxN *ast.Node, subst map[string]string, depth int) string {
	if objT == "" || idxN == nil || depth > 12 {
		return ""
	}
	for idxN != nil && idxN.Kind == ast.KindParenthesizedType {
		idxN = idxN.AsParenthesizedTypeNode().Type
	}
	if idxN == nil {
		return ""
	}
	lookupMemberByName := func(prop string) string {
		if ft, _ := c.resolveMemberField(objT, prop); ft != "" && ft != "unknown" {
			return ft
		}
		if ft, _, ok := resolveBuiltinField(objT, prop); ok && ft != "" {
			return ft
		}
		if td := c.typeByID[objT]; td != nil {
			c.ensureTypePopulated(td)
			if ms := c.findMethod(td, prop, "method"); ms != nil {
				ps, rt := c.resolveMethodSlotSig(*ms)
				sig := formatFnSigType(ps, rt)
				if ms.Optional {
					return addUndefinedUnion(sig)
				}
				return sig
			}
			if gs := c.findMethod(td, prop, "getter"); gs != nil {
				if fn := c.fnByID[gs.FunctionID]; fn != nil {
					return c.ensureFunctionReturnType(fn)
				}
				if gs.ReturnType != "" {
					return gs.ReturnType
				}
			}
			if ss := c.findMethod(td, prop, "setter"); ss != nil {
				ps, _ := c.resolveMethodSlotSig(*ss)
				if len(ps) > 0 && ps[0] != "" {
					return ps[0]
				}
			}
		}
		return ""
	}
	if idxN.Kind == ast.KindUnionType {
		var parts []string
		for _, sub := range idxN.AsUnionTypeNode().Types.Nodes {
			rp := c.resolveIndexedAccessType(objT, sub, subst, depth+1)
			if rp == "" {
				return ""
			}
			parts = append(parts, rp)
		}
		if len(parts) > 0 {
			return canonicalUnion(parts)
		}
		return ""
	}
	if idxN.Kind == ast.KindTypeOperator && idxN.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
		keyTargetT := c.resolveTypeNode(idxN.AsTypeOperatorNode().Type, subst, depth+1)
		if keys, _, _, ok := c.extractHirTypeKeys(keyTargetT); ok && len(keys) > 0 {
			var parts []string
			for _, k := range keys {
				if ft := lookupMemberByName(k); ft != "" {
					parts = append(parts, ft)
				}
			}
			if len(parts) > 0 {
				return canonicalUnion(parts)
			}
		}
		return ""
	}
	if idxN.Kind == ast.KindTypeReference {
		if tags, okLit := c.extractTypeNodeLiteralTags(idxN, c.activeLitSubst, 0); okLit && len(tags) > 0 {
			var parts []string
			for _, tg := range tags {
				if strings.HasPrefix(tg, "s:") {
					if ft := lookupMemberByName(tg[2:]); ft != "" {
						parts = append(parts, ft)
					} else if idx, err := strconv.Atoi(tg[2:]); err == nil && idx >= 0 {
						if elems := parseTupleTypes(objT); idx < len(elems) {
							parts = append(parts, elems[idx])
						} else if el, ok := extractIndexableElem(objT); ok {
							parts = append(parts, el)
						}
					}
				} else if strings.HasPrefix(tg, "n:") {
					if idx, err := strconv.Atoi(tg[2:]); err == nil && idx >= 0 {
						if elems := parseTupleTypes(objT); idx < len(elems) {
							parts = append(parts, elems[idx])
						} else if el, ok := extractIndexableElem(objT); ok {
							parts = append(parts, el)
						}
					}
				}
			}
			if len(parts) > 0 {
				return canonicalUnion(parts)
			}
		}
		idxT := c.resolveTypeNode(idxN, subst, depth+1)
		if idxT == "string" {
			if ov := c.structLitOpenVal[objT]; ov != "" {
				return ov
			}
			if k, v, ok := parseTwoGenericTypeArgs(objT, "Record"); ok && k == "string" {
				return v
			}
		}
	}
	if idxN.Kind == ast.KindLiteralType {
		lit := idxN.AsLiteralTypeNode().Literal
		if lit != nil {
			switch lit.Kind {
			case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
				if ft := lookupMemberByName(lit.Text()); ft != "" {
					return ft
				}
			case ast.KindNumericLiteral:
				if idx, err := strconv.Atoi(lit.Text()); err == nil && idx >= 0 {
					if elems := parseTupleTypes(objT); idx < len(elems) {
						return elems[idx]
					}
					if el, ok := extractIndexableElem(objT); ok {
						return el
					}
				}
			}
		}
	}
	if idxN.Kind == ast.KindStringKeyword {
		if ov := c.structLitOpenVal[objT]; ov != "" {
			return ov
		}
		if k, v, ok := parseTwoGenericTypeArgs(objT, "Record"); ok && k == "string" {
			return v
		}
	}
	if idxN.Kind == ast.KindNumberKeyword {
		if el, ok := extractIndexableElem(objT); ok {
			return el
		}
		if elems := parseTupleTypes(objT); len(elems) > 0 {
			return canonicalUnion(elems)
		}
		if objT == "string" {
			return "string"
		}
	}
	return ""
}

func (c *hirCompiler) extractLiteralStringKeySet(node *ast.Node, subst map[string]string, depth int) (map[string]bool, bool) {
	if node == nil || depth > 8 {
		return nil, false
	}
	switch node.Kind {
	case ast.KindParenthesizedType:
		return c.extractLiteralStringKeySet(node.AsParenthesizedTypeNode().Type, subst, depth+1)
	case ast.KindLiteralType:
		lit := node.AsLiteralTypeNode().Literal
		if lit != nil && (lit.Kind == ast.KindStringLiteral || lit.Kind == ast.KindNoSubstitutionTemplateLiteral) {
			return map[string]bool{lit.Text(): true}, true
		}
		return nil, false
	case ast.KindTypeOperator:
		if node.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword {
			targetT := c.resolveTypeNode(node.AsTypeOperatorNode().Type, subst, depth+1)
			if keys, _, _, ok := c.extractHirTypeKeys(targetT); ok && len(keys) > 0 {
				out := map[string]bool{}
				for _, k := range keys {
					out[k] = true
				}
				return out, true
			}
		}
		return nil, false
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return nil, false
		}
		out := map[string]bool{}
		for _, m := range ut.Types.Nodes {
			sub, ok := c.extractLiteralStringKeySet(m, subst, depth+1)
			if !ok {
				return nil, false
			}
			for k := range sub {
				out[k] = true
			}
		}
		return out, len(out) > 0
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		if tags, okLit := c.extractTypeNodeLiteralTags(node, c.activeLitSubst, 0); okLit && len(tags) > 0 {
			out := map[string]bool{}
			for _, tg := range tags {
				if strings.HasPrefix(tg, "s:") {
					out[tg[2:]] = true
				}
			}
			if len(out) > 0 {
				return out, true
			}
		}
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
			if aliasDecl, ok := c.typeAliases[sym]; ok {
				return c.extractLiteralStringKeySet(aliasDecl.AsTypeAliasDeclaration().Type, subst, depth+1)
			}
		}
		return nil, false
	}
	return nil, false
}

func (c *hirCompiler) resolveCheckerType(t *checker.Type, checkerSubst map[*checker.Type]*checker.Type, depth int) string {
	if t == nil || depth > 48 {
		return "unknown"
	}
	if checkerSubst != nil {
		if rep, ok := checkerSubst[t]; ok && rep != nil && rep != t {
			return c.resolveCheckerType(rep, checkerSubst, depth+1)
		}
	}
	if c.checkerTypeActive[t] {
		return "unknown"
	}
	c.checkerTypeActive[t] = true
	defer delete(c.checkerTypeActive, t)
	// Preserve alias names for fixed-width tsfg scalars, Readonly<...>, and user type aliases (including recursive unions)!
	if alias := t.Alias(); alias != nil && alias.Symbol() != nil {
		aliasSym := c.resolveSymbol(alias.Symbol())
		name := alias.Symbol().Name
		if c.isPreludeSymbol(aliasSym) {
			if tsfgScalarTypes[name] {
				return name
			}
			if name == "Readonly" {
				if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
					return c.makeReadonlyType(c.resolveCheckerType(aArgs[0], checkerSubst, depth+1), 0)
				}
			}
			if name == "DeepReadonly" {
				if aArgs := alias.TypeArguments(); len(aArgs) == 1 && aArgs[0] != nil {
					return c.makeDeepReadonlyType(c.resolveCheckerType(aArgs[0], checkerSubst, depth+1), 0)
				}
			}
		}
		if aliasSym != nil {
			_, isUserAlias := c.typeAliases[aliasSym]
			if !isUserAlias {
				for _, d := range aliasSym.Declarations {
					if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
						if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !isTsfgPreludePath(dsf.FileName()) {
							isUserAlias = true
							break
						}
					}
				}
			}
			if isUserAlias {
				var strArgs []string
				for _, a := range alias.TypeArguments() {
					strArgs = append(strArgs, c.resolveCheckerType(a, checkerSubst, depth+1))
				}
				if res, okA := c.resolveNamedTypeSym(aliasSym, strArgs, nil, nil, depth+1); okA && res != "" {
					return res
				}
			}
		}
	}
	if sName, ok := c.check.TSFGScalarBrand(t); ok {
		return sName
	}
	flags := t.Flags()
	switch {
	case flags&checker.TypeFlagsVoid != 0:
		return "void"
	case flags&checker.TypeFlagsUndefined != 0:
		return "undefined"
	case flags&checker.TypeFlagsNull != 0:
		return "null"
	case flags&checker.TypeFlagsNever != 0:
		return "never"
	case flags&checker.TypeFlagsUnknown != 0:
		return "unknown"
	case flags&checker.TypeFlagsEnumLike != 0:
		if sym := c.resolveSymbol(t.Symbol()); sym != nil {
			if _, ok := c.enumDecls[sym]; ok {
				return c.enumBackingType(sym)
			}
			if sym.ValueDeclaration != nil {
				if sym.ValueDeclaration.Kind == ast.KindEnumMember {
					if g, ok := c.globalDecls[sym]; ok {
						return c.ensureGlobalType(g)
					}
					return enumMemberBackingType(c, c.check, sym.ValueDeclaration)
				}
				if sym.ValueDeclaration.Kind == ast.KindEnumDeclaration {
					return computeEnumBackingType(c, c.check, sym.ValueDeclaration.AsEnumDeclaration())
				}
			}
		}
		if flags&checker.TypeFlagsStringLike != 0 {
			return "string"
		}
		return "i32"
	case flags&checker.TypeFlagsBooleanLike != 0:
		return "bool"
	case flags&checker.TypeFlagsStringLike != 0:
		return "string"
	case flags&checker.TypeFlagsNumberLike != 0:
		return "f64"
	}
	if t.IsUnion() {
		parts := []string{}
		seen := map[string]bool{}
		for _, m := range t.Types() {
			mt := c.resolveCheckerType(m, checkerSubst, depth+1)
			for _, sub := range splitUnionTopLevel(mt) {
				if !seen[sub] {
					seen[sub] = true
					parts = append(parts, sub)
				}
			}
		}
		sort.Strings(parts)
		return strings.Join(parts, "|")
	}
	if checker.IsTupleType(t) {
		tArgs := c.check.TSFGTypeArguments(t)
		elems := make([]string, len(tArgs))
		for i, a := range tArgs {
			elems[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
		}
		res := "[" + strings.Join(elems, ",") + "]"
		if c.check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ro:" + res
		}
		return res
	}
	if c.check.IsArrayType(t) {
		elem := c.check.GetElementTypeOfArrayType(t)
		elemT := c.resolveCheckerType(elem, checkerSubst, depth+1)
		if c.check.GetPropertyOfType(t, "__tsfgWritable") == nil {
			return "ReadonlyArray<" + elemT + ">"
		}
		return "Array<" + elemT + ">"
	}
	if sym := t.Symbol(); sym != nil {
		sym = c.resolveSymbol(sym)
		// Module namespace objects or class constructor types are compile-time namespaces/ctors, NOT structural object records!
		if sym.Flags&(ast.SymbolFlagsValueModule|ast.SymbolFlagsNamespaceModule) != 0 {
			return "namespace:" + sym.Name
		}
		if c.isPreludeSymbol(sym) {
			switch sym.Name {
			case "StringView":
				return "StringView"
			case "Error":
				return c.ensureBuiltinErrorType(sym).ID
			case "Function", "CallableFunction", "NewableFunction":
				return "Function"
			case "ReadSpan":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "ReadSpan<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Span":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "Span<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Handle":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return "Handle<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "Map", "ReadonlyMap":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 2 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + "," + c.resolveCheckerType(args[1], checkerSubst, depth+1) + ">"
				}
			case "Set", "ReadonlySet":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			case "StorageReadBuffer", "StorageBuffer", "UniformBuffer", "Promise", "PromiseLike":
				args := c.check.TSFGTypeArguments(t)
				if len(args) == 1 {
					return sym.Name + "<" + c.resolveCheckerType(args[0], checkerSubst, depth+1) + ">"
				}
			}
		}
		if classDecl, ok := c.classDecls[sym]; ok {
			// Guard against `typeof ClassName` constructor types (which have construct signatures and are NOT TypeReferences).
			if len(c.check.GetConstructSignatures(t)) > 0 {
				return "ctor:" + sym.Name
			}
			cd := classDecl.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				args := c.check.TSFGTypeArguments(t)
				if len(args) == len(cd.TypeParameters.Nodes) {
					strArgs := make([]string, len(args))
					subChkArgs := make([]*checker.Type, len(args))
					for i, a := range args {
						if checkerSubst != nil {
							if rep, okR := checkerSubst[a]; okR && rep != nil {
								a = rep
							}
						}
						subChkArgs[i] = a
						strArgs[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
					}
					litSubst := c.buildLitSubstForArgs(cd.TypeParameters.Nodes, nil, subChkArgs)
					return c.monomorphizeClass(sym, classDecl, strArgs, subChkArgs, litSubst)
				}
			}
			if td, ok := c.typeBySym[sym]; ok {
				return td.ID
			}
		}
		if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
			idDecl := ifaceDecl.AsInterfaceDeclaration()
			if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
				args := c.check.TSFGTypeArguments(t)
				if len(args) == len(idDecl.TypeParameters.Nodes) {
					strArgs := make([]string, len(args))
					subChkArgs := make([]*checker.Type, len(args))
					for i, a := range args {
						if checkerSubst != nil {
							if rep, okR := checkerSubst[a]; okR && rep != nil {
								a = rep
							}
						}
						subChkArgs[i] = a
						strArgs[i] = c.resolveCheckerType(a, checkerSubst, depth+1)
					}
					litSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, nil, subChkArgs)
					return c.monomorphizeInterface(sym, ifaceDecl, strArgs, subChkArgs, litSubst)
				}
			}
			if td, ok := c.typeBySym[sym]; ok {
				return td.ID
			}
		}
		if td, ok := c.typeBySym[sym]; ok {
			return td.ID
		}
	}
	if len(c.check.GetConstructSignatures(t)) > 0 {
		return "ctor"
	}
	// Function type (call signature)
	sigs := c.check.GetCallSignatures(t)
	if len(sigs) > 0 {
		sig := sigs[0]
		ps := make([]string, 0, len(sig.Parameters()))
		for _, pSym := range sig.Parameters() {
			pt := c.check.GetTypeOfSymbol(pSym)
			ps = append(ps, c.resolveCheckerType(pt, checkerSubst, depth+1))
		}
		rt := c.resolveCheckerType(c.check.GetReturnTypeOfSignature(sig), checkerSubst, depth+1)
		return formatFnSigType(ps, rt)
	}
	// Structural object type -> synthesize canonical closed struct_lit type!
	props := c.check.GetPropertiesOfType(t)
	if len(props) > 0 {
		return c.ensureStructuralObjectType(t, props, checkerSubst, depth+1)
	}
	s := c.check.TypeToString(t)
	if s == "number" {
		return "f64"
	}
	if s == "boolean" {
		return "bool"
	}
	if s == "{}" || s == "Object" || s == "object" {
		return c.emptyObjectTypeID()
	}
	if tsfgScalarTypes[s] {
		return s
	}
	return "unknown"
}

func (c *hirCompiler) ensureStructuralObjectType(t *checker.Type, props []*ast.Symbol, checkerSubst map[*checker.Type]*checker.Type, depth int) string {
	fields := make([]tsfgHirField, 0, len(props))
	for _, p := range props {
		if p == nil || strings.HasPrefix(p.Name, "__tsfg") {
			continue
		}
		pt := c.check.GetTypeOfSymbol(p)
		fields = append(fields, tsfgHirField{
			Name:     p.Name,
			Type:     c.resolveCheckerType(pt, checkerSubst, depth+1),
			Readonly: c.check.TSFGIsReadonlySymbol(p),
			Optional: p.Flags&ast.SymbolFlagsOptional != 0,
		})
	}
	return c.internStructLit(fields)
}

func (c *hirCompiler) enumBackingType(sym *ast.Symbol) string {
	decl := c.enumDecls[sym]
	if decl == nil {
		return "i32"
	}
	ed := decl.AsEnumDeclaration()
	if ed == nil || ed.Members == nil || len(ed.Members.Nodes) == 0 {
		return "i32"
	}
	var types []string
	for _, m := range ed.Members.Nodes {
		if m.Kind == ast.KindEnumMember && c.check.GetConstantValue(m) == nil {
			em := m.AsEnumMember()
			if em.Name() != nil {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(em.Name())); mSym != nil {
					if g, ok := c.globalDecls[mSym]; ok {
						if gt := c.ensureGlobalType(g); gt != "" && gt != "unknown" {
							types = append(types, gt)
							continue
						}
					}
				}
			}
			if em.Initializer != nil {
				if it := c.inferStaticInitType(ast.GetSourceFileOfNode(m), em.Initializer, nil); it != "" && it != "unknown" {
					types = append(types, it)
					continue
				}
			}
		}
		types = append(types, enumMemberBackingType(c, c.check, m))
	}
	return canonicalUnion(types)
}

func entityNameText(n *ast.Node) string {
	if n == nil {
		return ""
	}
	switch n.Kind {
	case ast.KindIdentifier:
		return n.Text()
	case ast.KindQualifiedName:
		qn := n.AsQualifiedName()
		return entityNameText(qn.Left) + "." + qn.Right.Text()
	case ast.KindPropertyAccessExpression:
		pa := n.AsPropertyAccessExpression()
		return entityNameText(pa.Expression) + "." + pa.Name().Text()
	}
	return ""
}

func splitUnionTopLevel(t string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && t[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
		case ')', ']':
			depth--
		case '|':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(t[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(t[start:]))
	return parts
}

func addUndefinedUnion(t string) string {
	parts := splitUnionTopLevel(t)
	if slices.Contains(parts, "undefined") {
		return t
	}
	parts = append(parts, "undefined")
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

func removeNullishUnion(t string) string {
	var out []string
	for _, p := range splitUnionTopLevel(t) {
		if p != "null" && p != "undefined" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return "never"
	}
	return strings.Join(out, "|")
}

func isNullishUnion(t string) bool {
	parts := splitUnionTopLevel(t)
	return len(parts) > 1 && (slices.Contains(parts, "null") || slices.Contains(parts, "undefined"))
}

func parseGenericTypeArg(t, wrapper string) (string, bool) {
	prefix := wrapper + "<"
	if !strings.HasPrefix(t, prefix) || !strings.HasSuffix(t, ">") {
		return "", false
	}
	inner := t[len(prefix) : len(t)-1]
	depth := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
			if depth < 0 {
				return "", false
			}
		}
	}
	if depth != 0 {
		return "", false
	}
	return inner, true
}

func parseTwoGenericTypeArgs(t, wrapper string) (string, string, bool) {
	inner, ok := parseGenericTypeArg(t, wrapper)
	if !ok {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
		case ')', ']':
			depth--
		case ',':
			if depth == 0 {
				return strings.TrimSpace(inner[:i]), strings.TrimSpace(inner[i+1:]), true
			}
		}
	}
	return "", "", false
}

func (c *hirCompiler) indexAmbientStatements(stmts []*ast.Node, nsPrefix string) {
	qual := func(name string) string {
		if nsPrefix != "" {
			return nsPrefix + "." + name
		}
		return name
	}
	for _, st := range stmts {
		switch st.Kind {
		case ast.KindFunctionDeclaration:
			fd := st.AsFunctionDeclaration()
			if fd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name())); sym != nil {
					if prev, exists := c.ambientFuncDecls[sym]; exists && prev != st {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("ambient function overloads for '%s' are unsupported in tsfg; declare a single concrete signature", fd.Name().Text()), ast.GetSourceFileOfNode(st), st)
					} else {
						c.ambientFuncDecls[sym] = st
					}
				}
			}
		case ast.KindTypeAliasDeclaration:
			ta := st.AsTypeAliasDeclaration()
			if ta.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ta.Name())); sym != nil {
					c.typeAliases[sym] = st
				}
			}
		case ast.KindEnumDeclaration:
			ed := st.AsEnumDeclaration()
			if ed.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ed.Name())); sym != nil {
					c.enumDecls[sym] = st
				}
			}
		case ast.KindClassDeclaration:
			cd := st.AsClassDeclaration()
			if cd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name())); sym != nil {
					c.classDecls[sym] = st
					sf := ast.GetSourceFileOfNode(st)
					sfName := ""
					if sf != nil {
						sfName = sf.FileName()
					}
					qName := qual(cd.Name().Text())
					if cd.TypeParameters == nil || len(cd.TypeParameters.Nodes) == 0 {
						id := fmt.Sprintf("type:%s:%s", sfName, qName)
						if c.typeByID[id] == nil {
							td := &tsfgHirTypeDecl{
								ID:            id,
								Name:          qName,
								Kind:          "class",
								ModulePath:    sfName,
								NumericTypeID: c.nextTypeID,
								Span:          nodeHirSpan(sf, st),
							}
							c.nextTypeID++
							c.typeByID[id] = td
							c.typeBySym[sym] = td
							c.classDeclByTypeID[id] = st
							c.types = append(c.types, td)
						}
					} else if cd.Members != nil {
						// Hoist non-generic static methods, getters, and setters of generic ambient classes (`declare class GenNat<T> { static make(): i8; }`)!
						for _, m := range cd.Members.Nodes {
							if !hasStaticModifier(m) || m.Name() == nil {
								continue
							}
							if m.Kind == ast.KindMethodDeclaration {
								md := m.AsMethodDeclaration()
								if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
									continue
								}
							} else if m.Kind != ast.KindGetAccessor && m.Kind != ast.KindSetAccessor {
								continue
							}
							if mname, ok := safePropNameText(m.Name()); ok {
								kind := "static_method"
								externTag := mname
								if m.Kind == ast.KindGetAccessor {
									kind = "static_getter"
									externTag = "get:" + mname
								} else if m.Kind == ast.KindSetAccessor {
									kind = "static_setter"
									externTag = "set:" + mname
								}
								fnID := fmt.Sprintf("extern:%s:%s#%s", sfName, qName, externTag)
								hf := &tsfgHirFunction{
									ID:         fnID,
									Name:       qName + "#" + mname,
									Kind:       kind,
									ModulePath: sfName,
									Effects:    []string{"host_call"},
									Span:       nodeHirSpan(sf, m),
								}
								c.fnByID[fnID] = hf
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
									switch kind {
									case "static_getter":
										c.staticGetterBySym[mSym] = hf
									case "static_setter":
										c.staticSetterBySym[mSym] = hf
									default:
										c.fnBySym[mSym] = hf
									}
								}
							}
						}
					}
				}
			}
		case ast.KindInterfaceDeclaration:
			idDecl := st.AsInterfaceDeclaration()
			if idDecl.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name())); sym != nil {
					c.ifaceMergedDecls[sym] = append(c.ifaceMergedDecls[sym], st)
					if c.ifaceDecls[sym] != nil || c.classDecls[sym] != nil {
						continue
					}
					c.ifaceDecls[sym] = st
					if idDecl.TypeParameters == nil || len(idDecl.TypeParameters.Nodes) == 0 {
						sf := ast.GetSourceFileOfNode(st)
						sfName := ""
						if sf != nil {
							sfName = sf.FileName()
						}
						qName := qual(idDecl.Name().Text())
						id := fmt.Sprintf("iface:%s:%s", sfName, qName)
						if c.typeByID[id] == nil {
							td := &tsfgHirTypeDecl{
								ID:            id,
								Name:          qName,
								Kind:          "interface",
								ModulePath:    sfName,
								NumericTypeID: c.nextTypeID,
								Span:          nodeHirSpan(sf, st),
							}
							c.nextTypeID++
							c.typeByID[id] = td
							c.typeBySym[sym] = td
							c.classDeclByTypeID[id] = st
							c.types = append(c.types, td)
						}
					}
				}
			}
		case ast.KindVariableStatement:
			vs := st.AsVariableStatement()
			sf := ast.GetSourceFileOfNode(st)
			sfName := ""
			if sf != nil {
				sfName = sf.FileName()
			}
			isMut := vs.DeclarationList.Flags&ast.NodeFlagsConst == 0
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(vd.Name())); sym != nil {
						qName := qual(vd.Name().Text())
						gID := fmt.Sprintf("extern:%s:%s", sfName, qName)
						g := &tsfgHirGlobal{
							ID:         gID,
							Name:       qName,
							ModulePath: sfName,
							SlotIndex:  len(c.globals),
							Mutable:    isMut,
							Exported:   hasExportModifier(st),
							Span:       nodeHirSpan(sf, d),
						}
						c.globalDecls[sym] = g
						c.globalByID[gID] = g
						c.globalDeclByID[gID] = d
						c.globals = append(c.globals, g)
					}
				}
			}
		case ast.KindModuleDeclaration:
			md := st.AsModuleDeclaration()
			if bodyStmts, sub := unwrapModuleBody(md, nsPrefix); bodyStmts != nil {
				c.indexAmbientStatements(bodyStmts, sub)
			}
		}
	}
}

func (c *hirCompiler) indexUserDeclarations() {
	// Index ambient .d.ts declarations (e.g. .tpkg package headers) so calls preserve exact fixed-width scalars!
	for _, sf := range c.allNonPrelude {
		if strings.HasSuffix(strings.ToLower(sf.FileName()), ".d.ts") && sf.Statements != nil {
			c.indexAmbientStatements(sf.Statements.Nodes, "")
		}
	}
	for _, sf := range c.userFiles {
		mod := &tsfgHirModule{
			Path:     sf.FileName(),
			Exports:  map[string]string{},
			InitFnID: fmt.Sprintf("init:%s", sf.FileName()),
		}
		c.modules = append(c.modules, mod)
		c.moduleByPth[sf.FileName()] = mod

		c.indexStatements(sf, sf.Statements.Nodes, "")
	}
	c.validateMergedInterfaceOverloads()
}

func (c *hirCompiler) validateMergedInterfaceOverloads() {
	// Reject declaration merging onto prelude builtin interfaces/classes (including script-level & `declare global` augmentations).
	reportedAugment := map[*ast.Node]bool{}
	var scanPreludeAugment func(sf *ast.SourceFile, n *ast.Node)
	scanPreludeAugment = func(sf *ast.SourceFile, n *ast.Node) {
		if n == nil {
			return
		}
		if (n.Kind == ast.KindInterfaceDeclaration || n.Kind == ast.KindClassDeclaration) && n.Name() != nil && !reportedAugment[n] {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(n.Name())); sym != nil && len(sym.Declarations) > 1 {
				hasPrelude := false
				hasUser := false
				for _, d := range sym.Declarations {
					if d == nil {
						continue
					}
					if dsf := ast.GetSourceFileOfNode(d); dsf != nil {
						if isTsfgPreludePath(dsf.FileName()) {
							hasPrelude = true
						} else {
							hasUser = true
						}
					}
				}
				if hasPrelude && hasUser {
					reportedAugment[n] = true
					c.addError("r01-forbid-builtin-augment", "r01-dynamic", "types",
						fmt.Sprintf("declaration merging onto prelude builtin '%s' is forbidden in tsfg", sym.Name), sf, n)
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			scanPreludeAugment(sf, ch)
			return false
		})
	}
	for _, sf := range c.allNonPrelude {
		if sf != nil {
			scanPreludeAugment(sf, sf.AsNode())
		}
	}
	for sym, clsDecl := range c.classDecls {
		if decls := c.ifaceMergedDecls[sym]; len(decls) > 0 {
			name := ""
			if cd := clsDecl.AsClassDeclaration(); cd != nil && cd.Name() != nil {
				name = cd.Name().Text()
			}
			c.addError("r01-unsupported-class-interface-merge", "r01-classes", "types",
				fmt.Sprintf("declaration merging between class and interface '%s' is unsupported in tsfg; declare all members on the class or use 'implements'", name),
				ast.GetSourceFileOfNode(decls[0]), decls[0])
		}
	}
	for _, decls := range c.ifaceMergedDecls {
		if len(decls) <= 1 {
			continue
		}
		seenMethods := map[string]bool{}
		seenCallSigs := 0
		seenConstructSigs := 0
		for _, declStmt := range decls {
			idDecl := declStmt.AsInterfaceDeclaration()
			if idDecl == nil || idDecl.Members == nil {
				continue
			}
			curSF := ast.GetSourceFileOfNode(declStmt)
			ifaceName := ""
			if idDecl.Name() != nil {
				ifaceName = idDecl.Name().Text()
			}
			for _, member := range idDecl.Members.Nodes {
				switch member.Kind {
				case ast.KindMethodSignature:
					if mname, ok := safePropNameText(member.AsMethodSignatureDeclaration().Name()); ok {
						if seenMethods[mname] {
							c.addError("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("overloaded method signature '%s' on merged interface '%s' is unsupported in tsfg", mname, ifaceName), curSF, member)
						}
						seenMethods[mname] = true
					}
				case ast.KindCallSignature:
					seenCallSigs++
					if seenCallSigs > 1 {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("overloaded call signatures on merged interface '%s' are unsupported in tsfg", ifaceName), curSF, member)
					}
				case ast.KindConstructSignature:
					seenConstructSigs++
					if seenConstructSigs > 1 {
						c.addError("r01-unsupported-overload", "r01-functions", "types",
							fmt.Sprintf("overloaded construct signatures on merged interface '%s' are unsupported in tsfg", ifaceName), curSF, member)
					}
				}
			}
		}
	}
}

func (c *hirCompiler) indexStatements(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(stmt.Name()))
			if sym != nil {
				c.typeAliases[sym] = stmt
			}
		case ast.KindEnumDeclaration:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(stmt.Name()))
			if sym != nil {
				c.enumDecls[sym] = stmt
			}
			// Pre-register any computed (non-constant) enum members as module globals so forward reads resolve exact types!
			if !isAmbientNode(stmt) {
				ed := stmt.AsEnumDeclaration()
				if ed.Members != nil && ed.Name() != nil {
					enumName := ed.Name().Text()
					if nsPrefix != "" {
						enumName = nsPrefix + "." + enumName
					}
					for _, m := range ed.Members.Nodes {
						if m.Kind != ast.KindEnumMember {
							continue
						}
						em := m.AsEnumMember()
						if em.Initializer == nil || em.Name() == nil || c.check.GetConstantValue(m) != nil {
							continue
						}
						mName, ok := safePropNameText(em.Name())
						if !ok {
							continue
						}
						mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(em.Name()))
						if mSym == nil {
							continue
						}
						gName := "$enum_" + enumName + "_" + mName
						gID := fmt.Sprintf("global:%s:%s", sf.FileName(), gName)
						if _, exists := c.globalByID[gID]; !exists {
							g := &tsfgHirGlobal{
								ID:         gID,
								Name:       gName,
								ModulePath: sf.FileName(),
								SlotIndex:  len(c.globals),
								Type:       "",
								Mutable:    false,
								Exported:   false,
								Span:       nodeHirSpan(sf, m),
							}
							c.globalByID[gID] = g
							c.globalDeclByID[gID] = m
							c.globalDecls[mSym] = g
							c.globals = append(c.globals, g)
						}
					}
				}
			}
		case ast.KindModuleDeclaration:
			md := stmt.AsModuleDeclaration()
			if bodyStmts, subPrefix := unwrapModuleBody(md, nsPrefix); bodyStmts != nil {
				if isAmbientNode(stmt) {
					c.indexAmbientStatements(bodyStmts, subPrefix)
				} else {
					c.indexStatements(sf, bodyStmts, subPrefix)
				}
			}
		case ast.KindClassDeclaration:
			if isAmbientNode(stmt) {
				c.indexAmbientStatements([]*ast.Node{stmt}, nsPrefix)
				continue
			}
			cd := stmt.AsClassDeclaration()
			var sym *ast.Symbol
			name := ""
			if cd.Name() != nil {
				sym = c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
				name = cd.Name().Text()
			} else if hasDefaultModifier(stmt) {
				sym = c.resolveSymbol(stmt.Symbol())
				name = "default"
			} else {
				continue
			}
			if sym != nil {
				c.classDecls[sym] = stmt
			}
			decs, _ := c.validateNodeDecorators(sf, stmt, "class")
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				if hasDecorator(decs, "abi") {
					c.addError("r04-abi-generic-forbidden", "r01-generics", "types",
						fmt.Sprintf("@abi cannot decorate generic class '%s'; native ABI requires monomorphic layouts", name), sf, stmt)
				}
				fullName := name
				if nsPrefix != "" {
					fullName = nsPrefix + "." + name
				}
				if cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						c.validateNodeDecorators(sf, m, "member")
						// Hoist generic class static fields ONCE as unmangled globals shared across all monomorphizations!
						if m.Kind == ast.KindPropertyDeclaration && hasStaticModifier(m) {
							pd := m.AsPropertyDeclaration()
							if fname, ok := safePropNameText(pd.Name()); ok {
								gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), fullName, fname)
								g := &tsfgHirGlobal{
									ID:         gID,
									Name:       fullName + "." + fname,
									ModulePath: sf.FileName(),
									SlotIndex:  len(c.globals),
									Mutable:    !hasReadonlyModifier(m),
									Span:       nodeHirSpan(sf, m),
								}
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
									c.globalDecls[mSym] = g
								}
								c.globalByID[gID] = g
								c.globalDeclByID[gID] = m
								c.globals = append(c.globals, g)
							}
						} else if (m.Kind == ast.KindMethodDeclaration || m.Kind == ast.KindGetAccessor || m.Kind == ast.KindSetAccessor) && hasStaticModifier(m) {
							// Hoist non-generic static methods, getters, and setters of generic classes ONCE (`GenBox.make()`, `GenBox.s`)!
							if m.Kind == ast.KindMethodDeclaration {
								md := m.AsMethodDeclaration()
								if md.Body == nil || md.Name() == nil || (md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0) {
									continue
								}
							} else if m.Body() == nil || m.Name() == nil {
								continue
							}
							if mname, ok := safePropNameText(m.Name()); ok {
								prefix := "static"
								kind := "static_method"
								if m.Kind == ast.KindGetAccessor {
									prefix = "static_get"
									kind = "static_getter"
								} else if m.Kind == ast.KindSetAccessor {
									prefix = "static_set"
									kind = "static_setter"
								}
								fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), fullName, mname)
								hf := &tsfgHirFunction{
									ID:         fnID,
									Name:       fullName + "#" + mname,
									Kind:       kind,
									ModulePath: sf.FileName(),
									Span:       nodeHirSpan(sf, m),
								}
								c.fnByID[fnID] = hf
								c.methodDeclByID[fnID] = m
								if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(m.Name())); mSym != nil {
									switch kind {
									case "static_getter":
										c.staticGetterBySym[mSym] = hf
									case "static_setter":
										c.staticSetterBySym[mSym] = hf
									default:
										c.fnBySym[mSym] = hf
									}
								}
								c.functions = append(c.functions, hf)
							}
						}
					}
				}
				continue // instance layouts & methods are monomorphized on demand
			}
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			kind := "class"
			if hasDecorator(decs, "value") {
				kind = "value"
			} else if hasDecorator(decs, "component") {
				kind = "component"
			}
			id := fmt.Sprintf("type:%s:%s", sf.FileName(), name)
			td := &tsfgHirTypeDecl{
				ID:            id,
				Name:          name,
				Kind:          kind,
				ModulePath:    sf.FileName(),
				NumericTypeID: c.nextTypeID,
				IsAbi:         hasDecorator(decs, "abi"),
				Span:          nodeHirSpan(sf, stmt),
			}
			c.nextTypeID++
			c.typeByID[id] = td
			c.classDeclByTypeID[id] = stmt
			if sym != nil {
				c.typeBySym[sym] = td
			}
			if cd.Name() == nil {
				c.anonClassByNode[stmt] = td
			}
			c.types = append(c.types, td)
			// Pre-index static class fields so forward static field references (`class A { x = B.v; }`) resolve on demand!
			if cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m.Kind == ast.KindPropertyDeclaration && hasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if fname, ok := safePropNameText(pd.Name()); ok {
							gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), td.Name, fname)
							g := &tsfgHirGlobal{
								ID:         gID,
								Name:       td.Name + "." + fname,
								ModulePath: sf.FileName(),
								SlotIndex:  len(c.globals),
								Mutable:    !hasReadonlyModifier(m),
								Span:       nodeHirSpan(sf, m),
							}
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
								c.globalDecls[mSym] = g
							}
							c.globalByID[gID] = g
							c.globalDeclByID[gID] = m
							c.globals = append(c.globals, g)
						}
					}
				}
			}
		case ast.KindInterfaceDeclaration:
			idDecl := stmt.AsInterfaceDeclaration()
			if idDecl.Name() == nil {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name()))
			if sym == nil {
				continue
			}
			c.ifaceMergedDecls[sym] = append(c.ifaceMergedDecls[sym], stmt)
			if c.ifaceDecls[sym] != nil || c.classDecls[sym] != nil {
				continue
			}
			c.ifaceDecls[sym] = stmt
			if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
				continue
			}
			name := idDecl.Name().Text()
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			id := fmt.Sprintf("iface:%s:%s", sf.FileName(), name)
			td := &tsfgHirTypeDecl{
				ID:            id,
				Name:          name,
				Kind:          "interface",
				ModulePath:    sf.FileName(),
				NumericTypeID: c.nextTypeID,
				Span:          nodeHirSpan(sf, stmt),
			}
			c.nextTypeID++
			c.typeByID[id] = td
			c.classDeclByTypeID[id] = stmt
			c.typeBySym[sym] = td
			c.types = append(c.types, td)
		case ast.KindFunctionDeclaration:
			fd := stmt.AsFunctionDeclaration()
			if fd.Body == nil {
				if isAmbientNode(stmt) && fd.Name() != nil {
					if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name())); sym != nil {
						if prev, exists := c.ambientFuncDecls[sym]; exists && prev != stmt {
							c.addError("r01-unsupported-overload", "r01-functions", "types",
								fmt.Sprintf("ambient function overloads for '%s' are unsupported in tsfg; declare a single concrete signature", fd.Name().Text()), sf, stmt)
						} else {
							c.ambientFuncDecls[sym] = stmt
						}
					}
				}
				continue // overload signature or ambient decl
			}
			var sym *ast.Symbol
			name := ""
			if fd.Name() != nil {
				sym = c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				name = fd.Name().Text()
			} else if hasDefaultModifier(stmt) {
				sym = c.resolveSymbol(stmt.Symbol())
				name = "default"
			} else {
				continue
			}
			if sym != nil {
				c.funcDecls[sym] = stmt
			}
			decs, _ := c.validateNodeDecorators(sf, stmt, "function")
			if fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0 {
				if hasDecorator(decs, "system") {
					c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
						fmt.Sprintf("@system cannot decorate generic function '%s'", name), sf, stmt)
				}
				if hasDecorator(decs, "gpu_kernel") {
					c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
						fmt.Sprintf("@gpu_kernel cannot decorate generic function '%s'", name), sf, stmt)
				}
				if hasDecorator(decs, "abi") {
					c.addError("r04-abi-generic-forbidden", "r01-generics", "types",
						fmt.Sprintf("@abi cannot decorate generic function '%s'; native ABI requires monomorphic signatures", name), sf, stmt)
				}
				continue // monomorphized on demand
			}
			if nsPrefix != "" {
				name = nsPrefix + "." + name
			}
			fnID := fmt.Sprintf("fn:%s:%s", sf.FileName(), name)
			kind := "function"
			if hasDecorator(decs, "system") {
				kind = "ecs_system"
			} else if hasDecorator(decs, "gpu_kernel") {
				kind = "gpu_kernel"
			}
			hf := &tsfgHirFunction{
				ID:         fnID,
				Name:       name,
				Kind:       kind,
				ModulePath: sf.FileName(),
				Exported:   hasExportModifier(stmt) && nsPrefix == "",
				IsAbi:      hasDecorator(decs, "abi"),
				Span:       nodeHirSpan(sf, stmt),
			}
			c.fnByID[fnID] = hf
			c.fnDeclByID[fnID] = stmt
			if sym != nil {
				c.fnBySym[sym] = hf
			}
			if fd.Name() == nil {
				c.anonFnByNode[stmt] = hf
			}
			c.functions = append(c.functions, hf)
		case ast.KindExportAssignment:
			// Pre-index `export default <expr>` BEFORE lowering any module so alphabetical import order (a.ts -> z.ts) always resolves!
			ea := stmt.AsExportAssignment()
			if ea.Expression != nil && nsPrefix == "" {
				gID := fmt.Sprintf("global:%s:default", sf.FileName())
				g := &tsfgHirGlobal{
					ID:         gID,
					Name:       "default",
					ModulePath: sf.FileName(),
					SlotIndex:  len(c.globals),
					Mutable:    false,
					Exported:   true,
					Span:       nodeHirSpan(sf, stmt),
				}
				if eaSym := c.resolveSymbol(stmt.Symbol()); eaSym != nil {
					c.globalDecls[eaSym] = g
				}
				c.globalByID[gID] = g
				c.globalDeclByID[gID] = stmt
				c.exportAssignByNode[stmt] = g
				c.globals = append(c.globals, g)
			}
		case ast.KindVariableStatement:
			if isAmbientNode(stmt) {
				c.indexAmbientStatements([]*ast.Node{stmt}, nsPrefix)
				continue
			}
			vs := stmt.AsVariableStatement()
			isExport := hasExportModifier(stmt) && nsPrefix == ""
			isMut := vs.DeclarationList.Flags&ast.NodeFlagsConst == 0
			var registerGlobalPat func(pat *ast.Node, declNode *ast.Node)
			registerGlobalPat = func(pat *ast.Node, declNode *ast.Node) {
				if pat == nil {
					return
				}
				switch pat.Kind {
				case ast.KindIdentifier:
					sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
					if sym == nil {
						return
					}
					name := pat.Text()
					if nsPrefix != "" {
						name = nsPrefix + "." + name
					}
					gID := fmt.Sprintf("global:%s:%s", sf.FileName(), name)
					g := &tsfgHirGlobal{
						ID:         gID,
						Name:       name,
						ModulePath: sf.FileName(),
						SlotIndex:  len(c.globals),
						Mutable:    isMut,
						Exported:   isExport,
						Span:       nodeHirSpan(sf, pat),
					}
					c.globalDecls[sym] = g
					c.globalByID[gID] = g
					c.globalDeclByID[gID] = declNode
					c.globals = append(c.globals, g)
				case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
					for _, el := range pat.AsBindingPattern().Elements.Nodes {
						if el.Kind == ast.KindBindingElement {
							registerGlobalPat(el.AsBindingElement().Name(), declNode)
						}
					}
				}
			}
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				registerGlobalPat(vd.Name(), d)
			}
		}
	}
}

// prescanAllCaptures performs a whole-program AST + Symbol pre-pass before lowering any body.
// Every binding (parameter, const/let, for/for_of loop var, catch var, destructured binding)
// referenced from a lexically nested function/arrow/function-expression is marked captured by *ast.Symbol!
func (c *hirCompiler) prescanAllCaptures() {
	declOwner := map[*ast.Symbol]*ast.Node{}
	declLoop := map[*ast.Symbol]*ast.Node{}
	declNodeOwner := map[*ast.Node]*ast.Node{}
	declNodeLoop := map[*ast.Node]*ast.Node{}

	isFnBoundary := func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			return true
		}
		return false
	}

	var registerBinding func(nameNode *ast.Node, fnOwner *ast.Node, loopOwner *ast.Node)
	registerBinding = func(nameNode *ast.Node, fnOwner *ast.Node, loopOwner *ast.Node) {
		if nameNode == nil {
			return
		}
		switch nameNode.Kind {
		case ast.KindIdentifier:
			if nameNode.Parent != nil {
				declNodeOwner[nameNode.Parent] = fnOwner
				if loopOwner != nil {
					declNodeLoop[nameNode.Parent] = loopOwner
				}
			}
			declNodeOwner[nameNode] = fnOwner
			if loopOwner != nil {
				declNodeLoop[nameNode] = loopOwner
			}
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode)); sym != nil {
				if fnOwner != nil && fnOwner.Kind == ast.KindSourceFile {
					if _, isGlobal := c.globalDecls[sym]; isGlobal {
						return
					}
				}
				declOwner[sym] = fnOwner
				if loopOwner != nil {
					declLoop[sym] = loopOwner
				}
				if sym.ValueDeclaration != nil {
					declNodeOwner[sym.ValueDeclaration] = fnOwner
					if loopOwner != nil {
						declNodeLoop[sym.ValueDeclaration] = loopOwner
					}
				}
			}
		case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
			for _, el := range nameNode.AsBindingPattern().Elements.Nodes {
				if el.Kind == ast.KindBindingElement {
					registerBinding(el.AsBindingElement().Name(), fnOwner, loopOwner)
				}
			}
		}
	}

	// Pass 1: record owning function boundary (and enclosing for/for_of loop) for every local/param symbol.
	var collectDecls func(n *ast.Node, curFn *ast.Node)
	collectDecls = func(n *ast.Node, curFn *ast.Node) {
		if n == nil {
			return
		}
		nextFn := curFn
		if isFnBoundary(n) {
			if n.Kind == ast.KindFunctionDeclaration && curFn != nil && curFn.Kind != ast.KindSourceFile {
				if fdName := n.AsFunctionDeclaration().Name(); fdName != nil {
					registerBinding(fdName, curFn, nil)
				}
			}
			nextFn = n
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				for _, p := range runtimeParamNodes(n.AsFunctionDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindFunctionExpression:
				if feName := n.AsFunctionExpression().Name(); feName != nil {
					registerBinding(feName, nextFn, nil)
				}
				for _, p := range runtimeParamNodes(n.AsFunctionExpression().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindArrowFunction:
				for _, p := range runtimeParamNodes(n.AsArrowFunction().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindMethodDeclaration:
				for _, p := range runtimeParamNodes(n.AsMethodDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindConstructor:
				for _, p := range runtimeParamNodes(n.AsConstructorDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			case ast.KindSetAccessor:
				for _, p := range runtimeParamNodes(n.AsSetAccessorDeclaration().Parameters) {
					registerBinding(p.AsParameterDeclaration().Name(), nextFn, nil)
				}
			}
		} else if curFn != nil {
			switch n.Kind {
			case ast.KindVariableDeclaration:
				var loopOwner *ast.Node
				if n.Parent != nil && n.Parent.Kind == ast.KindVariableDeclarationList && n.Parent.Parent != nil {
					pp := n.Parent.Parent
					if pp.Kind == ast.KindForStatement && pp.AsForStatement().Initializer == n.Parent {
						loopOwner = pp
					} else if pp.Kind == ast.KindForOfStatement && pp.AsForInOrOfStatement().Initializer == n.Parent {
						loopOwner = pp
					}
				}
				registerBinding(n.AsVariableDeclaration().Name(), curFn, loopOwner)
			case ast.KindCatchClause:
				if vd := n.AsCatchClause().VariableDeclaration; vd != nil {
					registerBinding(vd.AsVariableDeclaration().Name(), curFn, nil)
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			collectDecls(ch, nextFn)
			return false
		})
	}
	for _, sf := range c.userFiles {
		collectDecls(sf.AsNode(), sf.AsNode())
	}

	// Pass 2: detect every identifier reference AND arrow-function `this`/`super` reference crossing a function boundary.
	var scanRefs func(n *ast.Node, curFn *ast.Node, fnStack []*ast.Node)
	scanRefs = func(n *ast.Node, curFn *ast.Node, fnStack []*ast.Node) {
		if n == nil {
			return
		}
		nextFn := curFn
		nextStack := fnStack
		if isFnBoundary(n) {
			nextFn = n
			nextStack = append(fnStack, n)
		}
		if (n.Kind == ast.KindThisKeyword || n.Kind == ast.KindSuperKeyword) && nextFn != nil && nextFn.Kind == ast.KindArrowFunction {
			// Walk back up enclosing functions to find the nearest non-arrow instance method/ctor/accessor owning `this`.
			for i := len(nextStack) - 2; i >= 0; i-- {
				anc := nextStack[i]
				if anc.Kind != ast.KindArrowFunction {
					if (anc.Kind == ast.KindMethodDeclaration || anc.Kind == ast.KindConstructor || anc.Kind == ast.KindGetAccessor || anc.Kind == ast.KindSetAccessor) && !hasStaticModifier(anc) {
						c.thisCapturedFns[anc] = true
						c.fnNeedsEnv[anc] = true
					}
					break
				}
			}
		}
		if n.Kind == ast.KindIdentifier && nextFn != nil {
			// Skip property access RHS names (`obj.prop`) and nested FunctionDeclaration/FunctionExpression own name header.
			isPropName := n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression && n.Parent.AsPropertyAccessExpression().Name() == n
			isFnDeclName := n.Parent != nil && n.Parent.Kind == ast.KindFunctionDeclaration && n.Parent.AsFunctionDeclaration().Name() == n
			isFnExprName := n.Parent != nil && n.Parent.Kind == ast.KindFunctionExpression && n.Parent.AsFunctionExpression().Name() == n
			if !isPropName && !isFnDeclName && !isFnExprName {
				var sym *ast.Symbol
				if n.Parent != nil && n.Parent.Kind == ast.KindShorthandPropertyAssignment && n.Parent.AsShorthandPropertyAssignment().Name() == n {
					// Shorthand `{ x }`: resolve lexical value binding symbol, NOT object property symbol!
					sym = c.resolveSymbol(c.check.GetShorthandAssignmentValueSymbol(n.Parent))
				} else {
					sym = c.resolveSymbol(c.check.GetSymbolAtLocation(n))
				}
				if sym != nil {
					ownerFn := declOwner[sym]
					var lp *ast.Node
					if ownerFn != nil {
						lp = declLoop[sym]
					} else if sym.ValueDeclaration != nil {
						ownerFn = declNodeOwner[sym.ValueDeclaration]
						lp = declNodeLoop[sym.ValueDeclaration]
					}
					if ownerFn != nil && ownerFn != nextFn {
						c.capturedSyms[sym] = true
						if sym.ValueDeclaration != nil {
							c.capturedDecls[sym.ValueDeclaration] = true
						}
						c.fnNeedsEnv[ownerFn] = true
						if lp != nil {
							c.loopFreshEnvs[lp] = true
						}
					}
				}
			}
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			scanRefs(ch, nextFn, nextStack)
			return false
		})
	}
	for _, sf := range c.userFiles {
		scanRefs(sf.AsNode(), sf.AsNode(), []*ast.Node{sf.AsNode()})
	}
}

func (c *hirCompiler) lowerAllDeclarations() {
	// Pass 0: Detect circular class inheritance across ALL class declarations (generic and non-generic)
	// BEFORE Pass 1b triggers generic monomorphization on parameter/return types.
	c.checkAllClassHeritageCycles()
	// Pass 1a: Resolve interface headers across ALL non-prelude files (including user `.d.ts` interfaces!).
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", true)
		}
	}
	// Pass 1b: Resolve ALL top-level & generic-class static function headers (including ambient `.d.ts` generic statics!)
	// BEFORE class field initializers so unannotated class fields see full function params/returns!
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateFuncHeadersOnly(sf, sf.Statements.Nodes, "")
		}
	}
	// Pass 1c: Resolve concrete class headers (including ambient `.d.ts` `declare class` headers!).
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", false)
		}
	}
	// Pass 2: Populate explicitly typed globals across ALL non-prelude files (including `.d.ts` ambient globals), then inferred globals!
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", true)
		}
	}
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", false)
		}
	}
	// Pass 2.5: Global fixed-point return-type pre-inference across ALL unannotated functions & methods
	// (handles mutual recursion across functions, methods, and modules BEFORE any body lowering starts!).
	c.preInferAllReturnTypes()
	orderedUserFiles := make([]*ast.SourceFile, 0, len(c.userFiles))
	if rootSF := lookupFileMap(c.fileByPath, c.rootPath); rootSF != nil && !strings.HasSuffix(strings.ToLower(rootSF.FileName()), ".d.ts") {
		orderedUserFiles = append(orderedUserFiles, rootSF)
	}
	for _, sf := range c.userFiles {
		if !sameVirtualPath(sf.FileName(), c.rootPath) {
			orderedUserFiles = append(orderedUserFiles, sf)
		}
	}
	// Pass 3: Lower all concrete class constructors, methods, getters, setters, and static methods (rootFile first).
	for _, sf := range orderedUserFiles {
		if c.syntaxBrokenFiles[sf.FileName()] {
			continue
		}
		c.lowerClassBodies(sf, sf.Statements.Nodes, "")
	}
	// Pass 3b: Validate fixed-width scalar compatibility for `implements` interfaces AND `extends` base overrides.
	for _, td := range c.types {
		if td.Kind != "class" && td.Kind != "value" && td.Kind != "component" {
			continue
		}
		if c.syntaxBrokenFiles[td.ModulePath] {
			continue
		}
		sf := lookupFileMap(c.fileByPath, td.ModulePath)
		if sf == nil {
			continue
		}
		if td.BaseClass != "" {
			c.checkScalarCompat(td.BaseClass, td.ID, sf, sf.AsNode())
		}
		for _, ifaceID := range td.Implements {
			c.checkScalarCompat(ifaceID, td.ID, sf, sf.AsNode())
		}
	}
	// Pass 4: Lower all top-level function bodies and module initializers (rootFile first, including top-level statements & export default).
	for _, sf := range orderedUserFiles {
		if c.syntaxBrokenFiles[sf.FileName()] {
			continue
		}
		c.lowerModuleFunctionsAndInit(sf)
	}
	// Pass 5: Drain any monomorphized classes or functions discovered during pre-scan that were deferred.
	for {
		progressed := false
		for len(c.pendingMonoClasses) > 0 {
			mc := c.pendingMonoClasses[0]
			c.pendingMonoClasses = c.pendingMonoClasses[1:]
			if mc.sf != nil && c.syntaxBrokenFiles[mc.sf.FileName()] {
				continue
			}
			c.preInferAllReturnTypes()
			c.lowerSingleClassBody(mc.sf, mc.decl, mc.td, mc.subst, mc.chkSubst)
			if mc.td.BaseClass != "" {
				c.checkScalarCompat(mc.td.BaseClass, mc.td.ID, mc.sf, mc.decl)
			}
			for _, ifaceID := range mc.td.Implements {
				c.checkScalarCompat(ifaceID, mc.td.ID, mc.sf, mc.decl)
			}
			progressed = true
		}
		for i := 0; i < len(c.functions); i++ {
			hf := c.functions[i]
			if hf == nil || c.fnBuilds[hf.ID] != nil || strings.HasPrefix(hf.ID, "extern:") || c.syntaxBrokenFiles[hf.ModulePath] {
				continue
			}
			if decl, ok := c.fnDeclByID[hf.ID]; ok && decl != nil {
				declSF := ast.GetSourceFileOfNode(decl)
				if !c.isNodeSyntaxClean(declSF, decl) {
					continue
				}
				c.preInferAllReturnTypes()
				c.lowerFunctionBody(declSF, decl, hf, c.fnTypeSubst[hf.ID], c.fnCheckSubst[hf.ID])
				if c.fnBuilds[hf.ID] != nil {
					progressed = true
				}
			} else if mDecl, ok := c.methodDeclByID[hf.ID]; ok && mDecl != nil {
				mSF := ast.GetSourceFileOfNode(mDecl)
				if !c.isNodeSyntaxClean(mSF, mDecl) {
					continue
				}
				tSubst := c.fnTypeSubst[hf.ID]
				if tSubst == nil {
					tSubst = c.classTypeSubst[hf.OwnerClass]
				}
				chSubst := c.fnCheckSubst[hf.ID]
				if chSubst == nil {
					chSubst = c.classCheckSubst[hf.OwnerClass]
				}
				c.preInferAllReturnTypes()
				c.lowerMethodBody(mSF, mDecl, hf, tSubst, chSubst)
				if c.fnBuilds[hf.ID] != nil {
					progressed = true
				}
			}
		}
		if c.syncVirtualGenericOverrides() {
			progressed = true
		}
		if !progressed {
			break
		}
	}
}

func nextVtableSlotFor(td *tsfgHirTypeDecl) int {
	if td == nil {
		return 0
	}
	maxSlot := -1
	for _, m := range td.Methods {
		if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
			continue
		}
		if m.VtableSlot > maxSlot {
			maxSlot = m.VtableSlot
		}
	}
	return maxSlot + 1
}

func (c *hirCompiler) ensureVirtualGenericMethodSlot(ownerTD *tsfgHirTypeDecl, specMName, fnID string, hf *tsfgHirFunction, pTypesOverride []string, retOverride string, forcedSlot int, isOptional bool) int {
	if ownerTD == nil {
		return -1
	}
	pTypes := pTypesOverride
	retT := retOverride
	if hf != nil {
		if len(pTypes) == 0 {
			for i := 1; i < len(hf.Params); i++ {
				pTypes = append(pTypes, hf.Params[i].Type)
			}
		}
		if hf.ReturnType != "" {
			retT = hf.ReturnType
		}
	}
	if retT == "" {
		retT = "void"
	}
	for i := range ownerTD.Methods {
		if ownerTD.Methods[i].Kind == "generic_method_spec" && ownerTD.Methods[i].Name == specMName {
			if fnID != "" {
				ownerTD.Methods[i].FunctionID = fnID
			}
			if forcedSlot >= 0 {
				ownerTD.Methods[i].VtableSlot = forcedSlot
			}
			if len(pTypes) > 0 {
				ownerTD.Methods[i].ParamTypes = pTypes
			}
			if retT != "" {
				ownerTD.Methods[i].ReturnType = retT
			}
			ownerTD.Methods[i].Optional = isOptional
			return ownerTD.Methods[i].VtableSlot
		}
	}
	slot := forcedSlot
	if slot < 0 {
		// First check if any ancestor already allocated a vtable slot for `specMName` so overrides always match!
		for cur := ownerTD; cur != nil && cur.BaseClass != ""; {
			baseTD := c.typeByID[cur.BaseClass]
			if baseTD == nil {
				break
			}
			if existing := c.findMethod(baseTD, specMName, "generic_method_spec"); existing != nil {
				slot = existing.VtableSlot
				break
			}
			cur = baseTD
		}
	}
	if slot < 0 {
		// Allocate strictly above the max vtable slot across the ENTIRE hierarchy (ownerTD + all descendants & ancestors)
		// so a lazily monomorphized generic method NEVER collides with subclass non-generic methods!
		maxSlot := -1
		considerTD := func(td *tsfgHirTypeDecl) {
			if td == nil {
				return
			}
			for _, m := range td.Methods {
				if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
					continue
				}
				if m.VtableSlot > maxSlot {
					maxSlot = m.VtableSlot
				}
			}
		}
		considerTD(ownerTD)
		for _, td := range c.types {
			if td == nil || td.ID == ownerTD.ID || td.Kind != "class" {
				continue
			}
			if c.isSubclassOf(td, ownerTD) || c.isSubclassOf(ownerTD, td) ||
				(ownerTD.Kind == "interface" && (slices.Contains(td.Implements, ownerTD.ID) || c.structurallyImplements(td, ownerTD))) {
				considerTD(td)
			}
		}
		slot = maxSlot + 1
	}
	ownerTD.Methods = append(ownerTD.Methods, tsfgHirMethodSlot{
		Name:       specMName,
		Kind:       "generic_method_spec",
		FunctionID: fnID,
		VtableSlot: slot,
		Optional:   isOptional,
		ParamTypes: pTypes,
		ReturnType: retT,
	})
	return slot
}

func (c *hirCompiler) classHierarchyDepth(td *tsfgHirTypeDecl) int {
	d := 0
	for cur := td; cur != nil && cur.BaseClass != "" && d < 32; d++ {
		cur = c.typeByID[cur.BaseClass]
	}
	return d
}

func (c *hirCompiler) syncVirtualGenericOverrides() bool {
	if c.inferringPreScan || len(c.monoVirtualGenericSpecs) == 0 {
		return false
	}
	progressed := false
	for si := 0; si < len(c.monoVirtualGenericSpecs); si++ {
		spec := &c.monoVirtualGenericSpecs[si]
		if spec.baseTD == nil {
			continue
		}
		// Refresh base return type once base body has been lowered
		if spec.baseFnID != "" {
			if bfn := c.fnByID[spec.baseFnID]; bfn != nil && bfn.ReturnType != "" {
				spec.returnType = bfn.ReturnType
			}
		}
		// Collect all derived classes in topological inheritance order (parent before child)
		// so inherited `generic_method_spec` slots propagate cleanly to leaf subclasses!
		var derived []*tsfgHirTypeDecl
		for ti := 0; ti < len(c.types); ti++ {
			subTD := c.types[ti]
			if subTD == nil || subTD.ID == spec.baseTD.ID || subTD.Kind != "class" {
				continue
			}
			isDerived := c.isSubclassOf(subTD, spec.baseTD)
			if !isDerived && spec.baseTD.Kind == "interface" {
				isDerived = slices.Contains(subTD.Implements, spec.baseTD.ID) || c.structurallyImplements(subTD, spec.baseTD)
			}
			if isDerived {
				derived = append(derived, subTD)
			}
		}
		sort.SliceStable(derived, func(i, j int) bool {
			return c.classHierarchyDepth(derived[i]) < c.classHierarchyDepth(derived[j])
		})
		for _, subTD := range derived {
			var overrideDecl *ast.Node
			if clsDecl := c.classDeclByTypeID[subTD.ID]; clsDecl != nil && clsDecl.Kind == ast.KindClassDeclaration {
				if cd := clsDecl.AsClassDeclaration(); cd.Members != nil {
					for _, m := range cd.Members.Nodes {
						if m.Kind != ast.KindMethodDeclaration || hasStaticModifier(m) || m.Name() == nil {
							continue
						}
						md := m.AsMethodDeclaration()
						if md.TypeParameters == nil || len(md.TypeParameters.Nodes) != len(spec.strArgs) {
							continue
						}
						if mn, ok := safePropNameText(md.Name()); ok && mn == spec.methodName {
							overrideDecl = m
							break
						}
					}
				}
			}
			if overrideDecl != nil {
				md := overrideDecl.AsMethodDeclaration()
				subSym := c.resolveSymbol(c.check.GetSymbolAtLocation(md.Name()))
				prevLen := len(c.functions)
				subFnID := c.monomorphizeFunctionWithSlot(subSym, overrideDecl, subTD, spec.strArgs, spec.chSubst, spec.vtableSlot)
				subFn := c.fnByID[subFnID]
				if subFnID != "" || (overrideDecl.ModifierFlags()&ast.ModifierFlagsAbstract != 0 && md.Body == nil) {
					var subParams []string
					subRet := ""
					if subFn != nil {
						for i := 1; i < len(subFn.Params); i++ {
							subParams = append(subParams, subFn.Params[i].Type)
						}
						subRet = c.ensureFunctionReturnType(subFn)
					} else if existing := c.findMethod(subTD, spec.specMName, "generic_method_spec"); existing != nil {
						subParams = existing.ParamTypes
						subRet = existing.ReturnType
					}
					c.ensureVirtualGenericMethodSlot(subTD, spec.specMName, subFnID, subFn, subParams, subRet, spec.vtableSlot, overrideDecl.QuestionToken() != nil)
					if len(c.functions) != prevLen {
						progressed = true
					}
					chkKey := spec.baseTD.ID + "=>" + subTD.ID + "#" + spec.specMName
					if !c.monoVirtualOverrideChecked[chkKey] && (subFn == nil || c.fnBuilds[subFnID] != nil || subFn.ReturnType != "") {
						c.monoVirtualOverrideChecked[chkKey] = true
						// Validate override signature (including unannotated inferred return types!) against base spec.
						baseParams := spec.paramTypes
						baseRet := spec.returnType
						if spec.baseFnID != "" {
							if bfn := c.fnByID[spec.baseFnID]; bfn != nil {
								baseParams = nil
								for i := 1; i < len(bfn.Params); i++ {
									baseParams = append(baseParams, bfn.Params[i].Type)
								}
								baseRet = c.ensureFunctionReturnType(bfn)
							}
						}
						if subRet != "" || len(subParams) > 0 {
							subSF := ast.GetSourceFileOfNode(overrideDecl)
							c.checkMethodSlotSigCompat(baseParams, baseRet, subParams, subRet, spec.baseTD.Name+"."+spec.methodName, subTD.Name+"."+spec.methodName, subSF, overrideDecl, 0)
						}
					}
				}
			} else {
				// Non-overriding subclass inherits its parent's specialized vtable entry at `spec.vtableSlot`!
				var parentSlot *tsfgHirMethodSlot
				if subTD.BaseClass != "" {
					if parentTD := c.typeByID[subTD.BaseClass]; parentTD != nil {
						parentSlot = c.findMethod(parentTD, spec.specMName, "generic_method_spec")
					}
				}
				if parentSlot == nil {
					parentSlot = c.findMethod(spec.baseTD, spec.specMName, "generic_method_spec")
				}
				if parentSlot != nil {
					prevCount := len(subTD.Methods)
					c.ensureVirtualGenericMethodSlot(subTD, spec.specMName, parentSlot.FunctionID, c.fnByID[parentSlot.FunctionID], parentSlot.ParamTypes, parentSlot.ReturnType, spec.vtableSlot, parentSlot.Optional)
					if len(subTD.Methods) != prevCount {
						progressed = true
					}
				}
			}
		}
	}
	return progressed
}

func (c *hirCompiler) checkAllClassHeritageCycles() {
	var walk func(sf *ast.SourceFile, stmts []*ast.Node)
	walk = func(sf *ast.SourceFile, stmts []*ast.Node) {
		for _, stmt := range stmts {
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if bodyStmts, _ := unwrapModuleBody(stmt.AsModuleDeclaration(), ""); bodyStmts != nil {
					walk(sf, bodyStmts)
				}
			case ast.KindClassDeclaration:
				c.checkClassHeritageCycle(sf, stmt)
			}
		}
	}
	for _, sf := range c.allNonPrelude {
		if sf.Statements != nil {
			walk(sf, sf.Statements.Nodes)
		}
	}
}

func (c *hirCompiler) checkClassHeritageCycle(sf *ast.SourceFile, stmt *ast.Node) bool {
	if stmt == nil || stmt.Kind != ast.KindClassDeclaration {
		return false
	}
	if c.circularClassDecls[stmt] {
		return true
	}
	cd := stmt.AsClassDeclaration()
	var startSym *ast.Symbol
	clsName := "default"
	if cd.Name() != nil {
		clsName = cd.Name().Text()
		startSym = c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
	} else {
		startSym = c.resolveSymbol(stmt.Symbol())
	}
	if startSym == nil {
		return false
	}
	extendsSymOf := func(clsNode *ast.Node) *ast.Symbol {
		if clsNode == nil || clsNode.Kind != ast.KindClassDeclaration {
			return nil
		}
		hcl := clsNode.AsClassDeclaration().HeritageClauses
		if hcl == nil {
			return nil
		}
		for _, hcNode := range hcl.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Token != ast.KindExtendsKeyword || hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				if ewt.Expression == nil {
					continue
				}
				expr := ast.SkipParentheses(ewt.Expression)
				if expr == nil {
					continue
				}
				if s := c.resolveSymbol(c.check.GetSymbolAtLocation(expr)); s != nil {
					return s
				}
			}
		}
		return nil
	}
	seen := map[*ast.Symbol]bool{}
	for cur := extendsSymOf(stmt); cur != nil; {
		if cur == startSym {
			c.circularClassDecls[stmt] = true
			c.addError("r01-d-circular-heritage", "r01-types", "types",
				fmt.Sprintf("circular class inheritance detected on '%s'", clsName), sf, stmt)
			return true
		}
		if seen[cur] {
			break
		}
		seen[cur] = true
		nextDecl := c.classDecls[cur]
		if nextDecl == nil {
			break
		}
		cur = extendsSymOf(nextDecl)
	}
	return false
}

func (c *hirCompiler) populateClassOrInterfaceHeaders(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string, interfacesOnly bool) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateClassOrInterfaceHeaders(sf, bodyStmts, sub, interfacesOnly)
			}
		case ast.KindClassDeclaration:
			if interfacesOnly {
				continue
			}
			cd := stmt.AsClassDeclaration()
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 {
				continue
			}
			var td *tsfgHirTypeDecl
			if cd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name()))
				td = c.typeBySym[sym]
			} else {
				td = c.anonClassByNode[stmt]
			}
			if td == nil {
				continue
			}
			c.populateSingleClassHeader(sf, stmt, td, nil, nil)
		case ast.KindInterfaceDeclaration:
			if !interfacesOnly {
				continue
			}
			idDecl := stmt.AsInterfaceDeclaration()
			if idDecl.Name() == nil || (idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0) {
				continue
			}
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name()))
			td := c.typeBySym[sym]
			if td == nil {
				continue
			}
			c.populateSingleInterfaceHeader(sf, stmt, td, nil, nil)
		}
	}
}

func (c *hirCompiler) populateSingleInterfaceHeader(sf *ast.SourceFile, stmt *ast.Node, td *tsfgHirTypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.populatedType[td.ID] {
		return
	}
	if c.populatingType[td.ID] {
		c.addError("r01-d-circular-heritage", "r01-types", "types",
			fmt.Sprintf("circular interface inheritance detected on '%s'", td.Name), sf, stmt)
		return
	}
	c.populatingType[td.ID] = true
	c.classDeclByTypeID[td.ID] = stmt
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = typeSubst
	defer func() {
		c.activeTypeSubst = prevTS
		delete(c.populatingType, td.ID)
		c.populatedType[td.ID] = true
		if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
			c.populateReadonlyView(roTD, td)
		}
		c.flushPendingMappedTypes(td.ID)
	}()

	idDecl := stmt.AsInterfaceDeclaration()
	decls := []*ast.Node{stmt}
	if idDecl.Name() != nil {
		if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(idDecl.Name())); sym != nil && len(c.ifaceMergedDecls[sym]) > 0 {
			decls = c.ifaceMergedDecls[sym]
		}
	}
	// Resolve transitive `interface SubI extends BaseI` across all merged interface declarations!
	for _, declStmt := range decls {
		curDecl := declStmt.AsInterfaceDeclaration()
		curSF := ast.GetSourceFileOfNode(declStmt)
		if curSF == nil {
			curSF = sf
		}
		if curDecl.HeritageClauses == nil {
			continue
		}
		for _, hcNode := range curDecl.HeritageClauses.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Token != ast.KindExtendsKeyword || hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
				if sym == nil {
					continue
				}
				var baseTD *tsfgHirTypeDecl
				if baseDecl, ok := c.ifaceDecls[sym]; ok {
					baseID := baseDecl.AsInterfaceDeclaration()
					if baseID.TypeParameters != nil && len(baseID.TypeParameters.Nodes) > 0 {
						var strArgs []string
						var chkArgs []*checker.Type
						if ewt.TypeArguments != nil {
							for _, ta := range ewt.TypeArguments.Nodes {
								strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
								chkArgs = append(chkArgs, c.check.GetTypeFromTypeNode(ta))
							}
						}
						strArgs, chkArgs = c.fillDefaultTypeArgs(baseID.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
						litSubst := c.buildLitSubstForArgs(baseID.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
						bID := c.monomorphizeInterface(sym, baseDecl, strArgs, chkArgs, litSubst)
						baseTD = c.typeByID[bID]
					} else if bt, ok := c.typeBySym[sym]; ok {
						c.populateSingleInterfaceHeader(ast.GetSourceFileOfNode(baseDecl), baseDecl, bt, nil, nil)
						baseTD = bt
					}
				}
				if baseTD != nil {
					for _, bf := range baseTD.Fields {
						if idx := findFieldIndex(td, bf.Name); idx >= 0 {
							if !td.Fields[idx].Readonly || !bf.Readonly {
								c.checkMutableSlotInvariant(td.Fields[idx].Type, bf.Type, curSF, tNode, 0)
							} else {
								c.checkScalarCompat(td.Fields[idx].Type, bf.Type, curSF, tNode)
							}
						} else {
							bf.Index = len(td.Fields)
							td.Fields = append(td.Fields, bf)
							c.inheritFieldLiterals(td.ID, baseTD.ID, bf.Name)
						}
					}
					for _, bm := range baseTD.Methods {
						if existing := c.findMethod(td, bm.Name, bm.Kind); existing != nil {
							if len(existing.ParamTypes) != len(bm.ParamTypes) {
								c.addError("r01-d-scalar-type", "r01-conversions", "types",
									fmt.Sprintf("interface method '%s.%s' has mismatched parameter arity (%d vs %d)", td.Name, bm.Name, len(existing.ParamTypes), len(bm.ParamTypes)), curSF, tNode)
							}
							for i := 0; i < len(existing.ParamTypes) && i < len(bm.ParamTypes); i++ {
								c.checkScalarCompat(existing.ParamTypes[i], bm.ParamTypes[i], curSF, tNode)
							}
							if existing.ReturnType != "" && existing.ReturnType != "void" && bm.ReturnType != "" {
								c.checkScalarCompat(existing.ReturnType, bm.ReturnType, curSF, tNode)
							}
						} else {
							bm.VtableSlot = len(td.Methods)
							td.Methods = append(td.Methods, bm)
						}
					}
				}
			}
		}
	}

	seenMergedMethods := map[string]bool{}
	seenMergedCallSigs := 0
	seenMergedConstructSigs := 0
	for _, declStmt := range decls {
		curDecl := declStmt.AsInterfaceDeclaration()
		curSF := ast.GetSourceFileOfNode(declStmt)
		if curSF == nil {
			curSF = sf
		}
		if curDecl.Members == nil {
			continue
		}
		for _, member := range curDecl.Members.Nodes {
			switch member.Kind {
			case ast.KindPropertySignature:
				ps := member.AsPropertySignatureDeclaration()
				fname, ok := safePropNameText(ps.Name())
				if !ok {
					continue
				}
				ft := c.resolveTypeNode(ps.Type, typeSubst, 0)
				if ps.QuestionToken() != nil {
					ft = addUndefinedUnion(ft)
				}
				if idx := findFieldIndex(td, fname); idx >= 0 {
					if !td.Fields[idx].Readonly {
						c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, curSF, member, 0)
						if hasReadonlyModifier(member) {
							c.addError("r01-d-scalar-type", "r01-conversions", "types",
								fmt.Sprintf("readonly property '%s.%s' cannot override mutable base property", td.Name, fname), curSF, member)
						}
					} else {
						c.checkScalarCompat(td.Fields[idx].Type, ft, curSF, member)
						td.Fields[idx].Type = ft
						td.Fields[idx].Readonly = hasReadonlyModifier(member)
					}
				} else {
					td.Fields = append(td.Fields, tsfgHirField{
						Name:     fname,
						Type:     ft,
						Index:    len(td.Fields),
						Readonly: hasReadonlyModifier(member),
						Optional: ps.QuestionToken() != nil,
						Span:     nodeHirSpan(curSF, member),
					})
				}
				if tags, okLit := c.extractTypeNodeLiteralTags(ps.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
					c.recordSingleFieldLiterals(td.ID, fname, tags)
				} else {
					c.recordSingleFieldLiterals(td.ID, fname, nil)
				}
			case ast.KindMethodSignature:
				ms := member.AsMethodSignatureDeclaration()
				mname, ok := safePropNameText(ms.Name())
				if !ok {
					continue
				}
				if seenMergedMethods[mname] {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded method signature '%s' on interface '%s' is unsupported in tsfg", mname, td.Name), curSF, member)
					continue
				}
				seenMergedMethods[mname] = true
				if ms.TypeParameters != nil && len(ms.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
						fmt.Sprintf("generic interface method '%s.%s' cannot be dynamically dispatched in tsfg; parameterize the interface or use a concrete class", td.Name, mname), curSF, member)
					continue
				}
				var pTypes []string
				for _, p := range runtimeParamNodes(ms.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
					}
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = addUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if ms.Type != nil {
					retT = c.resolveTypeNode(ms.Type, typeSubst, 0)
				}
				if existing := c.findMethod(td, mname, "method"); existing != nil {
					if len(existing.ParamTypes) != len(pTypes) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("interface method '%s.%s' has mismatched parameter arity (%d vs %d)", td.Name, mname, len(existing.ParamTypes), len(pTypes)), curSF, member)
					}
					for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
						c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
					}
					if existing.ReturnType != "" && existing.ReturnType != "void" && retT != "" {
						c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
					}
				} else {
					td.Methods = append(td.Methods, tsfgHirMethodSlot{
						Name:       mname,
						Kind:       "method",
						VtableSlot: len(td.Methods),
						Optional:   ms.QuestionToken() != nil,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
			case ast.KindGetAccessor:
				ga := member.AsGetAccessorDeclaration()
				if mname, ok := safePropNameText(ga.Name()); ok {
					retT := "unknown"
					if ga.Type != nil {
						retT = c.resolveTypeNode(ga.Type, typeSubst, 0)
					}
					if existing := c.findMethod(td, mname, "getter"); existing != nil {
						if existing.ReturnType != "" && retT != "unknown" {
							c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
						}
					} else {
						td.Methods = append(td.Methods, tsfgHirMethodSlot{
							Name:       mname,
							Kind:       "getter",
							VtableSlot: len(td.Methods),
							ReturnType: retT,
						})
					}
				}
			case ast.KindCallSignature:
				seenMergedCallSigs++
				if seenMergedCallSigs > 1 {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded call signatures on interface '%s' are unsupported in tsfg", td.Name), curSF, member)
					continue
				}
				cs := member.AsCallSignatureDeclaration()
				if cs.TypeParameters != nil && len(cs.TypeParameters.Nodes) > 0 {
					c.addError("r01-unsupported-generic-interface-method", "r01-generics", "types",
						fmt.Sprintf("generic call signature on interface '%s' cannot be dynamically dispatched in tsfg", td.Name), curSF, member)
					continue
				}
				var pTypes []string
				for _, p := range runtimeParamNodes(cs.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
					}
					if pd.QuestionToken != nil {
						pt = addUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if cs.Type != nil {
					retT = c.resolveTypeNode(cs.Type, typeSubst, 0)
				}
				if existing := c.findMethod(td, "__call__", "call_sig"); existing != nil {
					if len(existing.ParamTypes) != len(pTypes) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("interface call signature on '%s' has mismatched parameter arity (%d vs %d)", td.Name, len(existing.ParamTypes), len(pTypes)), curSF, member)
					}
					for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
						c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
					}
					if existing.ReturnType != "" && existing.ReturnType != "void" && retT != "" {
						c.checkScalarCompat(existing.ReturnType, retT, curSF, member)
					}
				} else {
					td.Methods = append(td.Methods, tsfgHirMethodSlot{
						Name:       "__call__",
						Kind:       "call_sig",
						VtableSlot: len(td.Methods),
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
			case ast.KindConstructSignature:
				seenMergedConstructSigs++
				if seenMergedConstructSigs > 1 {
					c.addError("r01-unsupported-overload", "r01-functions", "types",
						fmt.Sprintf("overloaded construct signatures on interface '%s' are unsupported in tsfg", td.Name), curSF, member)
				}
			case ast.KindSetAccessor:
				sa := member.AsSetAccessorDeclaration()
				if mname, ok := safePropNameText(sa.Name()); ok {
					var pTypes []string
					for _, p := range runtimeParamNodes(sa.Parameters) {
						pd := p.AsParameterDeclaration()
						pt := "unknown"
						if pd.Type != nil {
							pt = c.resolveTypeNode(pd.Type, typeSubst, 0)
						}
						pTypes = append(pTypes, pt)
					}
					if existing := c.findMethod(td, mname, "setter"); existing != nil {
						for i := 0; i < len(existing.ParamTypes) && i < len(pTypes); i++ {
							c.checkScalarCompat(existing.ParamTypes[i], pTypes[i], curSF, member)
						}
					} else {
						td.Methods = append(td.Methods, tsfgHirMethodSlot{
							Name:       mname,
							Kind:       "setter",
							VtableSlot: len(td.Methods),
							ParamTypes: pTypes,
							ReturnType: "void",
						})
					}
				}
			}
		}
	}
	if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, td)
	}
}

func (c *hirCompiler) canAssignBaseClass(tdID, baseID string) bool {
	if tdID == "" || baseID == "" || tdID == baseID || c.populatingType[baseID] {
		return false
	}
	seen := map[string]bool{tdID: true}
	for cur := c.typeByID[baseID]; cur != nil; cur = c.typeByID[cur.BaseClass] {
		if seen[cur.ID] {
			return false
		}
		seen[cur.ID] = true
		if cur.BaseClass == "" {
			break
		}
	}
	return true
}

func (c *hirCompiler) populateSingleClassHeader(sf *ast.SourceFile, stmt *ast.Node, td *tsfgHirTypeDecl, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.populatedType[td.ID] {
		return
	}
	if c.populatingType[td.ID] {
		c.addError("r01-d-circular-heritage", "r01-types", "types",
			fmt.Sprintf("circular class inheritance detected on '%s'", td.Name), sf, stmt)
		return
	}
	c.populatingType[td.ID] = true
	c.classDeclByTypeID[td.ID] = stmt
	prevTS := c.activeTypeSubst
	c.activeTypeSubst = typeSubst
	defer func() {
		c.activeTypeSubst = prevTS
		delete(c.populatingType, td.ID)
		c.populatedType[td.ID] = true
		if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
			c.populateReadonlyView(roTD, td)
		}
		c.flushPendingMappedTypes(td.ID)
	}()
	cd := stmt.AsClassDeclaration()
	isAmbientClass := isAmbientNode(stmt)
	// Heritage clauses: extends + implements
	if cd.HeritageClauses != nil {
		for _, hcNode := range cd.HeritageClauses.Nodes {
			hc := hcNode.AsHeritageClause()
			if hc.Types == nil {
				continue
			}
			for _, tNode := range hc.Types.Nodes {
				ewt := tNode.AsExpressionWithTypeArguments()
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
				if sym == nil {
					continue
				}
				if hc.Token == ast.KindExtendsKeyword {
					if td.Kind == "value" || td.Kind == "component" {
						c.addError("r01-d-value-extends", "r01-values", "types",
							fmt.Sprintf("@%s class '%s' cannot inherit from a base class", td.Kind, td.Name), sf, hcNode)
						continue
					}
					if td.IsAbi {
						c.addError("r04-abi-illegal-type", "r04-abi", "types",
							fmt.Sprintf("@abi class '%s' cannot inherit from a base class", td.Name), sf, hcNode)
						continue
					}
					if baseDecl, ok := c.classDecls[sym]; ok {
						var baseTD *tsfgHirTypeDecl
						baseCD := baseDecl.AsClassDeclaration()
						if baseCD.TypeParameters != nil && len(baseCD.TypeParameters.Nodes) > 0 {
							var strArgs []string
							var chkArgs []*checker.Type
							if ewt.TypeArguments != nil {
								for _, ta := range ewt.TypeArguments.Nodes {
									strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
									ct := c.check.GetTypeFromTypeNode(ta)
									if checkerSubst != nil {
										if rep, ok := checkerSubst[ct]; ok && rep != nil {
											ct = rep
										}
									}
									chkArgs = append(chkArgs, ct)
								}
							}
							strArgs, chkArgs = c.fillDefaultTypeArgs(baseCD.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
							litSubst := c.buildLitSubstForArgs(baseCD.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
							baseID := c.monomorphizeClass(sym, baseDecl, strArgs, chkArgs, litSubst)
							baseTD = c.typeByID[baseID]
						} else if bt, ok := c.typeBySym[sym]; ok {
							c.populateSingleClassHeader(ast.GetSourceFileOfNode(baseDecl), baseDecl, bt, nil, nil)
							baseTD = bt
						}
						if baseTD != nil && c.canAssignBaseClass(td.ID, baseTD.ID) {
							td.BaseClass = baseTD.ID
							// Inherit generic base class type substitutions onto derived class so inherited generic methods
							// (`class Sub extends Base<i8> {} s.pair<f32>(...)`) resolve base type params (`T -> i8`)!
							if baseSubst := c.classTypeSubst[baseTD.ID]; len(baseSubst) > 0 {
								merged := map[string]string{}
								for k, v := range baseSubst {
									merged[k] = v
								}
								for k, v := range c.classTypeSubst[td.ID] {
									merged[k] = v
								}
								c.classTypeSubst[td.ID] = merged
							}
							if baseChk := c.classCheckSubst[baseTD.ID]; len(baseChk) > 0 {
								mergedChk := map[*checker.Type]*checker.Type{}
								for k, v := range baseChk {
									mergedChk[k] = v
								}
								for k, v := range c.classCheckSubst[td.ID] {
									mergedChk[k] = v
								}
								c.classCheckSubst[td.ID] = mergedChk
							}
							// Inherit base instance fields at identical offsets!
							for _, bf := range baseTD.Fields {
								td.Fields = append(td.Fields, bf)
								c.inheritFieldLiterals(td.ID, baseTD.ID, bf.Name)
							}
							// Inherit base vtable slots!
							for _, bm := range baseTD.Methods {
								if bm.Kind != "static_method" && bm.Kind != "static_getter" && bm.Kind != "static_setter" {
									td.Methods = append(td.Methods, bm)
								}
							}
						}
					} else if c.isPreludeSymbol(sym) && sym.Name == "Error" {
						baseTD := c.ensureBuiltinErrorType(sym)
						td.BaseClass = baseTD.ID
						for _, bf := range baseTD.Fields {
							td.Fields = append(td.Fields, bf)
						}
					}
				} else if hc.Token == ast.KindImplementsKeyword {
					if ifaceDecl, ok := c.ifaceDecls[sym]; ok {
						idDecl := ifaceDecl.AsInterfaceDeclaration()
						if idDecl.TypeParameters != nil && len(idDecl.TypeParameters.Nodes) > 0 {
							var strArgs []string
							var chkArgs []*checker.Type
							if ewt.TypeArguments != nil {
								for _, ta := range ewt.TypeArguments.Nodes {
									strArgs = append(strArgs, c.resolveTypeNode(ta, typeSubst, 0))
									ct := c.check.GetTypeFromTypeNode(ta)
									if checkerSubst != nil {
										if rep, okR := checkerSubst[ct]; okR && rep != nil {
											ct = rep
										}
									}
									chkArgs = append(chkArgs, ct)
								}
							}
							strArgs, chkArgs = c.fillDefaultTypeArgs(idDecl.TypeParameters.Nodes, strArgs, chkArgs, typeSubst, checkerSubst)
							litSubst := c.buildLitSubstForArgs(idDecl.TypeParameters.Nodes, ewt.TypeArguments, chkArgs)
							if bID := c.monomorphizeInterface(sym, ifaceDecl, strArgs, chkArgs, litSubst); bID != "" && bID != "unknown" {
								td.Implements = append(td.Implements, bID)
							}
						} else if ifaceTD, ok := c.typeBySym[sym]; ok {
							c.populateSingleInterfaceHeader(ast.GetSourceFileOfNode(ifaceDecl), ifaceDecl, ifaceTD, nil, nil)
							td.Implements = append(td.Implements, ifaceTD.ID)
						}
					} else if ifaceTD, ok := c.typeBySym[sym]; ok {
						td.Implements = append(td.Implements, ifaceTD.ID)
					}
				}
			}
		}
	}

	fieldIndex := func(name string) int {
		for i, f := range td.Fields {
			if f.Name == name {
				return i
			}
		}
		return -1
	}

	// Constructor parameter properties (`constructor(public x: i32, readonly y: f64)`)
	if cd.Members != nil {
		for _, member := range cd.Members.Nodes {
			if member.Kind != ast.KindConstructor {
				continue
			}
			ctor := member.AsConstructorDeclaration()
			if ctor.Body == nil && !isAmbientClass {
				continue
			}
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					pd := p.AsParameterDeclaration()
					if p.ModifierFlags()&(ast.ModifierFlagsPublic|ast.ModifierFlagsPrivate|ast.ModifierFlagsProtected|ast.ModifierFlagsReadonly) != 0 {
						if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
							fname := pd.Name().Text()
							ft := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
							if pd.QuestionToken != nil {
								ft = addUndefinedUnion(ft)
							}
							if td.Kind == "component" || td.Kind == "value" {
								if !c.isValuePlaneType(ft) {
									code := "r10-component-nonvalue"
									if td.Kind == "value" {
										code = "r01-value-nonvalue"
									}
									c.addError(code, "r01-values", "types",
										fmt.Sprintf("@%s %s.%s cannot have managed type '%s'", td.Kind, td.Name, fname, ft), sf, p)
								}
							}
							if td.IsAbi && !c.isAbiSafeType(ft) {
								c.addError("r04-abi-illegal-type", "r04-abi", "types",
									fmt.Sprintf("@abi %s.%s cannot have non-ABI-safe type '%s'", td.Name, fname, ft), sf, p)
							}
							if idx := fieldIndex(fname); idx >= 0 {
								if !td.Fields[idx].Readonly {
									c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, sf, p, 0)
									if hasReadonlyModifier(p) {
										c.addError("r01-d-scalar-type", "r01-conversions", "types",
											fmt.Sprintf("readonly field '%s.%s' cannot override mutable base field", td.Name, fname), sf, p)
									}
								} else {
									c.checkScalarCompat(td.Fields[idx].Type, ft, sf, p)
									td.Fields[idx].Type = ft
									td.Fields[idx].Readonly = hasReadonlyModifier(p)
								}
							} else {
								td.Fields = append(td.Fields, tsfgHirField{
									Name:     fname,
									Type:     ft,
									Index:    len(td.Fields),
									Readonly: hasReadonlyModifier(p),
									Optional: pd.QuestionToken != nil,
									Span:     nodeHirSpan(sf, p),
								})
							}
							if tags, okLit := c.extractTypeNodeLiteralTags(pd.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
								c.recordSingleFieldLiterals(td.ID, fname, tags)
							} else {
								c.recordSingleFieldLiterals(td.ID, fname, nil)
							}
						}
					}
				}
			}
		}
	}

	// Properties, methods, getters, setters, statics
	var memberNodes []*ast.Node
	if cd.Members != nil {
		memberNodes = cd.Members.Nodes
	}
	for _, member := range memberNodes {
		c.validateNodeDecorators(sf, member, "member")
		switch member.Kind {
		case ast.KindSemicolonClassElement:
			continue
		case ast.KindPropertyDeclaration:
			pd := member.AsPropertyDeclaration()
			fname, ok := safePropNameText(pd.Name())
			if !ok {
				continue
			}
			fname = classMemberKey(stmt, fname)
			ft := c.resolveParamOrVarType(pd.Type, pd.Initializer, member, typeSubst, checkerSubst)
			if pd.QuestionToken() != nil {
				ft = addUndefinedUnion(ft)
			}
			if (td.Kind == "component" || td.Kind == "value") && !hasStaticModifier(member) {
				if !c.isValuePlaneType(ft) {
					code := "r10-component-nonvalue"
					if td.Kind == "value" {
						code = "r01-value-nonvalue"
					}
					c.addError(code, "r01-values", "types",
						fmt.Sprintf("@%s %s.%s cannot have managed type '%s'", td.Kind, td.Name, fname, ft), sf, member)
				}
			}
			if td.IsAbi && !hasStaticModifier(member) && !c.isAbiSafeType(ft) {
				c.addError("r04-abi-illegal-type", "r04-abi", "types",
					fmt.Sprintf("@abi %s.%s cannot have non-ABI-safe type '%s'", td.Name, fname, ft), sf, member)
			}
			if hasStaticModifier(member) {
				mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
				var g *tsfgHirGlobal
				if mSym != nil {
					g = c.globalDecls[mSym]
				}
				if g == nil {
					gID := fmt.Sprintf("global:%s:%s.%s", sf.FileName(), td.Name, fname)
					g = c.globalByID[gID]
					if g == nil {
						g = &tsfgHirGlobal{
							ID:         gID,
							Name:       td.Name + "." + fname,
							ModulePath: sf.FileName(),
							SlotIndex:  len(c.globals),
							Mutable:    !hasReadonlyModifier(member),
							Span:       nodeHirSpan(sf, member),
						}
						if mSym != nil {
							c.globalDecls[mSym] = g
						}
						c.globalByID[gID] = g
						c.globalDeclByID[gID] = member
						c.globals = append(c.globals, g)
					}
				}
				if g.Type == "" {
					g.Type = ft
				}
				td.StaticFields = append(td.StaticFields, tsfgHirField{
					Name:     fname,
					Type:     g.Type,
					Index:    g.SlotIndex,
					Readonly: hasReadonlyModifier(member),
					Static:   true,
					Span:     nodeHirSpan(sf, member),
				})
			} else if idx := fieldIndex(fname); idx >= 0 {
				if !td.Fields[idx].Readonly {
					c.checkMutableSlotInvariant(td.Fields[idx].Type, ft, sf, member, 0)
					if hasReadonlyModifier(member) {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("readonly field '%s.%s' cannot override mutable base field", td.Name, fname), sf, member)
					}
				} else {
					c.checkScalarCompat(td.Fields[idx].Type, ft, sf, member)
					td.Fields[idx].Type = ft
					td.Fields[idx].Readonly = hasReadonlyModifier(member)
				}
			} else {
				td.Fields = append(td.Fields, tsfgHirField{
					Name:     fname,
					Type:     ft,
					Index:    len(td.Fields),
					Readonly: hasReadonlyModifier(member),
					Optional: pd.QuestionToken() != nil,
					Span:     nodeHirSpan(sf, member),
				})
			}
			if !hasStaticModifier(member) {
				if tags, okLit := c.extractTypeNodeLiteralTags(pd.Type, c.activeLitSubst, 0); okLit && len(tags) > 0 {
					c.recordSingleFieldLiterals(td.ID, fname, tags)
				} else {
					c.recordSingleFieldLiterals(td.ID, fname, nil)
				}
			}
		case ast.KindConstructor:
			ctor := member.AsConstructorDeclaration()
			if ctor.Body == nil && !isAmbientClass {
				continue
			}
			ctorID := fmt.Sprintf("ctor:%s:%s", sf.FileName(), td.Name)
			ctorKind := "constructor"
			var ctorEffects []string
			if isAmbientClass && ctor.Body == nil {
				ctorID = fmt.Sprintf("extern:%s:%s.constructor", sf.FileName(), td.Name)
				ctorKind = "extern_constructor"
				ctorEffects = []string{"host_call"}
			}
			td.ConstructorID = ctorID
			hf := &tsfgHirFunction{
				ID:         ctorID,
				Name:       td.Name + ".constructor",
				Kind:       ctorKind,
				ModulePath: sf.FileName(),
				OwnerClass: td.ID,
				ReturnType: td.ID,
				Effects:    ctorEffects,
				Span:       nodeHirSpan(sf, member),
			}
			hf.Params = append(hf.Params, tsfgHirParam{Name: "this", Type: td.ID, Span: nodeHirSpan(sf, member)})
			for i, p := range runtimeParamNodes(ctor.Parameters) {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil && !isAmbientClass {
					c.addError("r01-unsupported-rest", "r01-parameters", "types",
						"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
				}
				pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
				if pd.QuestionToken != nil || pd.Initializer != nil {
					pt = addUndefinedUnion(pt)
				}
				hf.Params = append(hf.Params, tsfgHirParam{
					Name:     paramNameAt(pd, i),
					Type:     pt,
					Optional: pd.QuestionToken != nil || pd.Initializer != nil,
					Span:     nodeHirSpan(sf, p),
				})
			}
			c.fnByID[ctorID] = hf
			if !isAmbientClass || ctor.Body != nil {
				c.functions = append(c.functions, hf)
			}
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			if member.Name() == nil {
				continue
			}
			isAbstract := member.Body() == nil && member.ModifierFlags()&ast.ModifierFlagsAbstract != 0
			isAmbientMember := member.Body() == nil && isAmbientClass
			if member.Body() == nil && !isAbstract && !isAmbientMember {
				continue
			}
			// Skip generic class methods here; they are monomorphized at call sites.
			if member.Kind == ast.KindMethodDeclaration && member.AsMethodDeclaration().TypeParameters != nil && len(member.AsMethodDeclaration().TypeParameters.Nodes) > 0 {
				continue
			}
			mname, ok := safePropNameText(member.Name())
			if !ok {
				continue
			}
			mname = classMemberKey(stmt, mname)
			isStatic := hasStaticModifier(member)
			kind := "method"
			prefix := "method"
			if member.Kind == ast.KindGetAccessor {
				if isStatic {
					kind = "static_getter"
					prefix = "static_get"
				} else {
					kind = "getter"
					prefix = "get"
				}
			} else if member.Kind == ast.KindSetAccessor {
				if isStatic {
					kind = "static_setter"
					prefix = "static_set"
				} else {
					kind = "setter"
					prefix = "set"
				}
			} else if isStatic {
				kind = "static_method"
				prefix = "static"
			}
			var params []*ast.Node
			var retTypeNode *ast.Node
			switch member.Kind {
			case ast.KindMethodDeclaration:
				md := member.AsMethodDeclaration()
				params = runtimeParamNodes(md.Parameters)
				retTypeNode = md.Type
			case ast.KindGetAccessor:
				ga := member.AsGetAccessorDeclaration()
				retTypeNode = ga.Type
			case ast.KindSetAccessor:
				sa := member.AsSetAccessorDeclaration()
				params = runtimeParamNodes(sa.Parameters)
			}
			if isAbstract {
				var pTypes []string
				for _, p := range params {
					pd := p.AsParameterDeclaration()
					pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = addUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
				}
				retT := "void"
				if kind != "setter" && kind != "static_setter" && retTypeNode != nil {
					retT = c.resolveTypeNode(retTypeNode, typeSubst, 0)
				}
				isOptMember := member.QuestionToken() != nil
				replaced := false
				for i := range td.Methods {
					if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
						td.Methods[i].ParamTypes = pTypes
						td.Methods[i].ReturnType = retT
						td.Methods[i].Optional = isOptMember
						replaced = true
						break
					}
				}
				if !replaced {
					td.Methods = append(td.Methods, tsfgHirMethodSlot{
						Name:       mname,
						Kind:       kind,
						VtableSlot: nextVtableSlotFor(td),
						Optional:   isOptMember,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
				continue
			}
			if isAmbientMember {
				externTag := mname
				switch kind {
				case "getter", "static_getter":
					externTag = "get:" + mname
				case "setter", "static_setter":
					externTag = "set:" + mname
				}
				fnID := fmt.Sprintf("extern:%s:%s#%s", sf.FileName(), td.Name, externTag)
				hf := &tsfgHirFunction{
					ID:         fnID,
					Name:       td.Name + "#" + mname,
					Kind:       kind,
					ModulePath: sf.FileName(),
					OwnerClass: td.ID,
					Effects:    []string{"host_call"},
					Span:       nodeHirSpan(sf, member),
				}
				if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
					hf.Params = append(hf.Params, tsfgHirParam{Name: "this", Type: td.ID, Span: nodeHirSpan(sf, member)})
				}
				var pTypes []string
				for i, p := range params {
					pd := p.AsParameterDeclaration()
					pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
					if pd.QuestionToken != nil || pd.Initializer != nil {
						pt = addUndefinedUnion(pt)
					}
					pTypes = append(pTypes, pt)
					hf.Params = append(hf.Params, tsfgHirParam{
						Name:     paramNameAt(pd, i),
						Type:     pt,
						Optional: pd.QuestionToken != nil || pd.Initializer != nil,
						Span:     nodeHirSpan(sf, p),
					})
				}
				retT := "void"
				if kind != "setter" && kind != "static_setter" && retTypeNode != nil {
					retT = c.resolveTypeNode(retTypeNode, typeSubst, 0)
				}
				hf.ReturnType = retT
				c.fnByID[fnID] = hf
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					switch kind {
					case "static_getter":
						c.staticGetterBySym[mSym] = hf
					case "static_setter":
						c.staticSetterBySym[mSym] = hf
					}
				}
				isOptMember := member.QuestionToken() != nil
				replaced := false
				if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
					for i := range td.Methods {
						if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
							td.Methods[i].FunctionID = fnID
							td.Methods[i].ParamTypes = pTypes
							td.Methods[i].ReturnType = retT
							td.Methods[i].Optional = isOptMember
							replaced = true
							break
						}
					}
				}
				if !replaced {
					td.Methods = append(td.Methods, tsfgHirMethodSlot{
						Name:       mname,
						FunctionID: fnID,
						Kind:       kind,
						VtableSlot: nextVtableSlotFor(td),
						Optional:   isOptMember,
						ParamTypes: pTypes,
						ReturnType: retT,
					})
				}
				continue
			}
			if kind == "static_method" || kind == "static_getter" || kind == "static_setter" {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					var existing *tsfgHirFunction
					switch kind {
					case "static_getter":
						existing = c.staticGetterBySym[mSym]
					case "static_setter":
						existing = c.staticSetterBySym[mSym]
					default:
						existing = c.fnBySym[mSym]
					}
					if existing != nil {
						// Already hoisted once on the generic class; link slot without duplicating function!
						td.Methods = append(td.Methods, tsfgHirMethodSlot{
							Name:       mname,
							FunctionID: existing.ID,
							Kind:       kind,
							VtableSlot: nextVtableSlotFor(td),
						})
						continue
					}
				}
			}
			fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), td.Name, mname)
			hf := &tsfgHirFunction{
				ID:         fnID,
				Name:       td.Name + "#" + mname,
				Kind:       kind,
				ModulePath: sf.FileName(),
				OwnerClass: td.ID,
				Span:       nodeHirSpan(sf, member),
			}
			if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
				hf.Params = append(hf.Params, tsfgHirParam{Name: "this", Type: td.ID, Span: nodeHirSpan(sf, member)})
			}
			for i, p := range params {
				pd := p.AsParameterDeclaration()
				if pd.DotDotDotToken != nil {
					c.addError("r01-unsupported-rest", "r01-parameters", "types",
						"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
				}
				pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
				if pd.QuestionToken != nil || pd.Initializer != nil {
					pt = addUndefinedUnion(pt)
				}
				hf.Params = append(hf.Params, tsfgHirParam{
					Name:     paramNameAt(pd, i),
					Type:     pt,
					Optional: pd.QuestionToken != nil || pd.Initializer != nil,
					Span:     nodeHirSpan(sf, p),
				})
			}
			if kind == "setter" || kind == "static_setter" {
				hf.ReturnType = "void"
			} else if retTypeNode != nil {
				hf.ReturnType = c.resolveTypeNode(retTypeNode, typeSubst, 0)
			} else {
				hf.ReturnType = "" // infer exact fixed-width return type from lowered body
			}
			c.fnByID[fnID] = hf
			c.methodDeclByID[fnID] = member
			if kind == "static_getter" || kind == "static_setter" {
				if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(member.Name())); mSym != nil {
					if kind == "static_getter" {
						c.staticGetterBySym[mSym] = hf
					} else {
						c.staticSetterBySym[mSym] = hf
					}
				}
			}
			c.functions = append(c.functions, hf)

			// Update or append vtable slot
			isOptMember := member.QuestionToken() != nil
			replaced := false
			if kind != "static_method" && kind != "static_getter" && kind != "static_setter" {
				for i := range td.Methods {
					if td.Methods[i].Name == mname && td.Methods[i].Kind == kind {
						td.Methods[i].FunctionID = fnID
						td.Methods[i].Override = hasOverrideModifier(member)
						td.Methods[i].Optional = isOptMember
						replaced = true
						break
					}
				}
			}
			if !replaced {
				td.Methods = append(td.Methods, tsfgHirMethodSlot{
					Name:       mname,
					FunctionID: fnID,
					Kind:       kind,
					VtableSlot: nextVtableSlotFor(td),
					Override:   hasOverrideModifier(member),
					Optional:   isOptMember,
				})
			}
		}
	}

	// Ensure every concrete class has a default constructor if none declared,
	// inheriting base constructor parameters when extending a base class!
	if td.ConstructorID == "" {
		ctorID := fmt.Sprintf("ctor:%s:%s", sf.FileName(), td.Name)
		ctorKind := "constructor"
		var ctorEffects []string
		if isAmbientClass {
			ctorID = fmt.Sprintf("extern:%s:%s.constructor", sf.FileName(), td.Name)
			ctorKind = "extern_constructor"
			ctorEffects = []string{"host_call"}
		}
		td.ConstructorID = ctorID
		ctorParams := []tsfgHirParam{{Name: "this", Type: td.ID, Span: td.Span}}
		if td.BaseClass != "" {
			if baseTD := c.typeByID[td.BaseClass]; baseTD != nil && baseTD.ConstructorID != "" {
				if baseCtor := c.fnByID[baseTD.ConstructorID]; baseCtor != nil && len(baseCtor.Params) > 1 {
					for _, bp := range baseCtor.Params[1:] {
						ctorParams = append(ctorParams, tsfgHirParam{
							Name:     bp.Name,
							Type:     bp.Type,
							Optional: bp.Optional,
							Span:     td.Span,
						})
					}
				}
			}
		}
		hf := &tsfgHirFunction{
			ID:         ctorID,
			Name:       td.Name + ".constructor",
			Kind:       ctorKind,
			ModulePath: sf.FileName(),
			OwnerClass: td.ID,
			Params:     ctorParams,
			ReturnType: td.ID,
			Effects:    ctorEffects,
			Span:       td.Span,
		}
		c.fnByID[ctorID] = hf
		if !isAmbientClass {
			c.functions = append(c.functions, hf)
		}
	}

	// Compute deterministic layout hash for schema stability checks.
	var lParts []string
	lParts = append(lParts, td.Kind+":"+td.Name+":"+td.BaseClass)
	for _, f := range td.Fields {
		lParts = append(lParts, fmt.Sprintf("%d:%s:%s", f.Index, f.Name, f.Type))
	}
	td.LayoutHash = sha256Prefixed("tsfg.layout.v1\x00", strings.Join(lParts, ";"))
	if roTD := c.typeByID["ro:"+td.ID]; roTD != nil && !c.populatedType[roTD.ID] {
		c.populateReadonlyView(roTD, td)
	}
}

func (c *hirCompiler) isUniformManagedSpanElem(t string) bool {
	if t == "" || t == "unknown" || t == "void" || t == "never" || t == "null" || t == "undefined" {
		return false
	}
	hasRefArm := false
	for _, arm := range splitUnionTopLevel(t) {
		if arm == "null" || arm == "undefined" {
			continue
		}
		if arm == "" || arm == "unknown" || arm == "void" || arm == "never" || arm == "StringView" || arm == "bigint" || tsfgScalarTypes[arm] || c.isValuePlaneType(arm) {
			return false
		}
		if _, _, isTup := parseTupleOrEmpty(arm); isTup || strings.HasPrefix(arm, "Handle<") || strings.HasPrefix(arm, "ReadSpan<") || strings.HasPrefix(arm, "Span<") {
			return false
		}
		if arm == "string" || strings.HasPrefix(arm, "Array<") || strings.HasPrefix(arm, "ReadonlyArray<") ||
			strings.HasPrefix(arm, "Map<") || strings.HasPrefix(arm, "ReadonlyMap<") ||
			strings.HasPrefix(arm, "Set<") || strings.HasPrefix(arm, "ReadonlySet<") ||
			strings.HasPrefix(arm, "Record<") ||
			strings.HasPrefix(arm, "fn(") || strings.HasPrefix(arm, "Promise<") || strings.HasPrefix(arm, "PromiseLike<") {
			hasRefArm = true
			continue
		}
		base := arm
		if b := c.readonlyViewBase[base]; b != "" {
			base = b
		} else {
			base = strings.TrimPrefix(base, "ro:")
		}
		if td := c.typeByID[base]; td != nil && (td.Kind == "class" || td.Kind == "interface" || td.Kind == "struct_lit") {
			hasRefArm = true
			continue
		}
		return false
	}
	return hasRefArm
}

func (c *hirCompiler) isValuePlaneType(t string) bool {
	if tsfgScalarTypes[t] {
		return true
	}
	if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
		return c.isValuePlaneType(baseID)
	}
	if td, ok := c.typeByID[t]; ok && (td.Kind == "value" || td.Kind == "component") {
		return true
	}
	return false
}

func (c *hirCompiler) isPreludeSymbol(sym *ast.Symbol) bool {
	if sym == nil || len(sym.Declarations) == 0 {
		return false
	}
	for _, d := range sym.Declarations {
		if d == nil {
			continue
		}
		dsf := ast.GetSourceFileOfNode(d)
		if dsf == nil || !isTsfgPreludePath(dsf.FileName()) {
			return false
		}
	}
	return true
}

func (c *hirCompiler) isPreludeFunctionSym(sym *ast.Symbol) bool {
	if sym == nil || (sym.Name != "Function" && sym.Name != "CallableFunction" && sym.Name != "NewableFunction") {
		return false
	}
	return c.isPreludeSymbol(sym)
}

func classMemberKey(declClass *ast.Node, rawName string) string {
	if !strings.HasPrefix(rawName, "#") || declClass == nil {
		return rawName
	}
	sf := ast.GetSourceFileOfNode(declClass)
	if sf == nil {
		return rawName
	}
	return fmt.Sprintf("%s@%s:%d", rawName, sf.FileName(), declClass.Pos())
}

func (c *hirCompiler) propAccessMemberName(nameNode *ast.Node) string {
	if nameNode == nil {
		return ""
	}
	raw, ok := safePropNameText(nameNode)
	if !ok {
		return nameNode.Text()
	}
	if nameNode.Kind != ast.KindPrivateIdentifier && !strings.HasPrefix(raw, "#") {
		return raw
	}
	if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode)); sym != nil {
		var decl *ast.Node
		if sym.ValueDeclaration != nil {
			decl = sym.ValueDeclaration
		} else if len(sym.Declarations) > 0 {
			decl = sym.Declarations[0]
		}
		for cur := decl; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindClassExpression {
				return classMemberKey(cur, raw)
			}
		}
	}
	for cur := nameNode.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindClassDeclaration || cur.Kind == ast.KindClassExpression {
			var members *ast.NodeList
			if cur.Kind == ast.KindClassDeclaration {
				members = cur.AsClassDeclaration().Members
			} else {
				members = cur.AsClassExpression().Members
			}
			if members != nil {
				for _, m := range members.Nodes {
					if m != nil && m.Name() != nil && m.Name().Kind == ast.KindPrivateIdentifier && m.Name().Text() == raw {
						return classMemberKey(cur, raw)
					}
				}
			}
		}
	}
	return raw
}

func (c *hirCompiler) intersectResolvedMembers(memberTypes []string, node *ast.Node, depth int) string {
	if len(memberTypes) == 0 {
		return ""
	}
	// Distribute union constituents over intersection (`(A | B) & C` -> `(A & C) | (B & C)`).
	if depth < 8 {
		for idx, mt := range memberTypes {
			arms := splitUnionTopLevel(mt)
			if len(arms) > 1 {
				res := ""
				for _, arm := range arms {
					sub := make([]string, len(memberTypes))
					copy(sub, memberTypes)
					sub[idx] = arm
					r := c.intersectResolvedMembers(sub, node, depth+1)
					if r == "" || r == "never" {
						continue
					}
					if res == "" {
						res = r
					} else {
						res = mergeHirUnionTypes(res, r)
					}
				}
				if res == "" {
					return "never"
				}
				return res
			}
		}
	}
	var fields []tsfgHirField
	var methods []tsfgHirMethodSlot
	seenF := map[string]int{}
	seenM := map[string]int{}
	fieldLits := map[string][]string{}
	var nonObjTypes []string
	hasEmptyObj := false
	hasReadonlyConstituent := false
	roGuardedNames := map[string]bool{}
	for _, mt := range memberTypes {
		if mt == "" || mt == "unknown" {
			continue
		}
		memberIsRO := strings.HasPrefix(mt, "ro:") || c.readonlyViewBase[mt] != ""
		if memberIsRO {
			hasReadonlyConstituent = true
		}
		if td := c.typeByID[mt]; td != nil {
			c.ensureTypePopulated(td)
			if len(td.Fields) == 0 && len(td.Methods) == 0 {
				hasEmptyObj = true
				continue
			}
			for _, f := range td.Fields {
				if memberIsRO {
					roGuardedNames[f.Name] = true
				} else if g := c.readonlyGuardedMembers[mt]; g != nil && g[f.Name] {
					roGuardedNames[f.Name] = true
				}
				if idx, ok := seenF[f.Name]; ok {
					prevRO := fields[idx].Readonly
					prevOpt := fields[idx].Optional
					mergedT := c.intersectHirTypes(fields[idx].Type, f.Type, 0)
					fields[idx] = f
					fields[idx].Type = mergedT
					fields[idx].Optional = prevOpt && f.Optional
					if prevRO {
						fields[idx].Readonly = true
					}
				} else {
					seenF[f.Name] = len(fields)
					fields = append(fields, f)
				}
				if !c.typeFieldHasNonLit[td.ID][f.Name] {
					if lset := c.typeFieldLiterals[td.ID][f.Name]; len(lset) > 0 {
						var tags []string
						for tg := range lset {
							tags = append(tags, tg)
						}
						fieldLits[f.Name] = tags
					}
				} else {
					delete(fieldLits, f.Name)
				}
			}
			for _, ms := range td.Methods {
				if ms.Kind == "static_method" || ms.Kind == "static_getter" || ms.Kind == "static_setter" {
					continue
				}
				if memberIsRO {
					roGuardedNames[ms.Name] = true
				} else if g := c.readonlyGuardedMembers[mt]; g != nil && g[ms.Name] {
					roGuardedNames[ms.Name] = true
				}
				if (ms.ReturnType == "" || ms.ReturnType == "unknown") && ms.FunctionID != "" {
					if mfn := c.fnByID[ms.FunctionID]; mfn != nil {
						if rt := c.ensureFunctionReturnType(mfn); rt != "" && rt != "unknown" {
							ms.ReturnType = rt
						}
					}
				}
				mk := ms.Kind + ":" + ms.Name
				if mIdx, exists := seenM[mk]; !exists {
					seenM[mk] = len(methods)
					methods = append(methods, ms)
				} else {
					prev := &methods[mIdx]
					prev.Optional = prev.Optional && ms.Optional
					mergedRet := c.intersectHirTypes(prev.ReturnType, ms.ReturnType, 0)
					arityMismatch := len(prev.ParamTypes) != len(ms.ParamTypes)
					retConflict := prev.ReturnType != "" && ms.ReturnType != "" && prev.ReturnType != "never" && ms.ReturnType != "never" && mergedRet == "never"
					paramConflict := false
					if !arityMismatch {
						for pi := range prev.ParamTypes {
							pt1, pt2 := prev.ParamTypes[pi], ms.ParamTypes[pi]
							if pt1 != pt2 && pt1 != "unknown" && pt2 != "unknown" {
								err1, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(pt1, pt2, nil, nil, 0) })
								err2, _ := c.runSpeculative(func() { c.checkScalarCompatDepth(pt2, pt1, nil, nil, 0) })
								if err1 && err2 {
									paramConflict = true
									break
								}
							}
						}
					}
					if arityMismatch || retConflict || paramConflict {
						prev.ReturnType = "never"
						c.addError("r01-d-scalar-type", "r01-types", "types",
							fmt.Sprintf("conflicting %s signature '%s' in intersection type", ms.Kind, ms.Name), ast.GetSourceFileOfNode(node), node)
					} else if mergedRet != "" {
						prev.ReturnType = mergedRet
					}
				}
			}
		} else {
			nonObjTypes = append(nonObjTypes, mt)
		}
	}
	if len(nonObjTypes) > 0 {
		hasConcreteCallSig := false
		for _, m := range methods {
			if m.Kind == "call_sig" {
				hasConcreteCallSig = true
				break
			}
		}
		primary := ""
		onlyFunction := true
		for _, nt := range nonObjTypes {
			if nt != "Function" {
				onlyFunction = false
			}
			if primary == "" {
				primary = nt
			} else {
				primary = c.intersectHirTypes(primary, nt, 0)
			}
		}
		if onlyFunction && hasConcreteCallSig {
			goto buildObj
		}
		if (primary == "null" || primary == "undefined") && (hasEmptyObj || len(fields) > 0 || len(methods) > 0) {
			return "never"
		}
		if len(fields) > 0 || len(methods) > 0 {
			stripped := removeNullishUnion(primary)
			allPrimArms := stripped != "" && stripped != "never"
			for _, arm := range splitUnionTopLevel(stripped) {
				if !tsfgScalarTypes[arm] && arm != "string" && arm != "bigint" {
					allPrimArms = false
					break
				}
			}
			allReadonlyPhantomFields := len(methods) == 0 && len(fields) > 0
			for _, f := range fields {
				if !f.Readonly {
					allReadonlyPhantomFields = false
					break
				}
			}
			if !(allPrimArms && allReadonlyPhantomFields) {
				c.addError("r01-unsupported-intersection", "r01-types", "types",
					fmt.Sprintf("hybrid intersection of '%s' with object members is unsupported in tsfg", primary), ast.GetSourceFileOfNode(node), node)
			}
		}
		if hasEmptyObj || len(fields) > 0 || len(methods) > 0 {
			stripped := removeNullishUnion(primary)
			if stripped == "" {
				return "never"
			}
			primary = stripped
		}
		return primary
	}
buildObj:
	if len(fields) > 0 || len(methods) > 0 {
		id := c.internStructLitWithMethods(fields, methods)
		c.recordTypeFieldLiterals(id, fields, fieldLits)
		if hasReadonlyConstituent {
			allFieldsRO := true
			for _, f := range fields {
				if !f.Readonly {
					allFieldsRO = false
					break
				}
			}
			if allFieldsRO {
				return c.makeReadonlyType(id, depth+1)
			}
		}
		if len(roGuardedNames) > 0 {
			if c.readonlyGuardedMembers[id] == nil {
				c.readonlyGuardedMembers[id] = map[string]bool{}
			}
			for k := range roGuardedNames {
				c.readonlyGuardedMembers[id][k] = true
			}
		}
		return id
	}
	if hasEmptyObj {
		return c.emptyObjectTypeID()
	}
	return ""
}

func (c *hirCompiler) isManagedRefType(t string) bool {
	if t == "" || t == "unknown" || t == "void" || t == "undefined" || t == "null" || t == "never" {
		return false
	}
	for _, part := range splitUnionTopLevel(t) {
		if part == "" || part == "undefined" || part == "null" || part == "void" || part == "never" || part == "unknown" {
			continue
		}
		if tsfgScalarTypes[part] || part == "StringView" {
			continue
		}
		if part == "string" || part == "Function" || strings.HasPrefix(part, "Array<") || strings.HasPrefix(part, "ReadonlyArray<") ||
			strings.HasPrefix(part, "Map<") || strings.HasPrefix(part, "ReadonlyMap<") ||
			strings.HasPrefix(part, "Set<") || strings.HasPrefix(part, "ReadonlySet<") ||
			strings.HasPrefix(part, "Record<") || strings.HasPrefix(part, "Promise<") || strings.HasPrefix(part, "PromiseLike<") || strings.HasPrefix(part, "fn(") {
			return true
		}
		if el, ok := parseGenericTypeArg(part, "ReadSpan"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if el, ok := parseGenericTypeArg(part, "Span"); ok {
			if c.isManagedRefType(el) {
				return true
			}
			continue
		}
		if tup := parseTupleTypes(part); len(tup) > 0 {
			for _, el := range tup {
				if c.isManagedRefType(el) {
					return true
				}
			}
			continue
		}
		if td := c.typeByID[part]; td != nil {
			if baseID := c.readonlyViewBase[td.ID]; baseID != "" && baseID != td.ID {
				if c.isManagedRefType(baseID) {
					return true
				}
				continue
			}
			if td.Kind == "class" || td.Kind == "interface" || td.Kind == "struct_lit" {
				return true
			}
		}
	}
	return false
}

func (c *hirCompiler) isAbiSafeType(t string) bool {
	if tsfgScalarTypes[t] || t == "StringView" {
		return true
	}
	if baseID := c.readonlyViewBase[t]; baseID != "" && baseID != t {
		return c.isAbiSafeType(baseID)
	}
	if elem, ok := parseGenericTypeArg(t, "ReadSpan"); ok {
		return c.isAbiSafeType(elem)
	}
	if elem, ok := parseGenericTypeArg(t, "Span"); ok {
		return c.isAbiSafeType(elem)
	}
	if _, ok := parseGenericTypeArg(t, "Handle"); ok {
		return true
	}
	if td, ok := c.typeByID[t]; ok && (td.Kind == "value" || td.Kind == "component" || td.IsAbi) {
		return true
	}
	return false
}

func (c *hirCompiler) ensureGlobalType(g *tsfgHirGlobal) string {
	if g == nil {
		return "unknown"
	}
	if g.Type != "" {
		return g.Type
	}
	if c.inferringGlobal[g.ID] {
		return ""
	}
	decl := c.globalDeclByID[g.ID]
	if decl == nil {
		return "unknown"
	}
	c.inferringGlobal[g.ID] = true
	defer delete(c.inferringGlobal, g.ID)
	switch decl.Kind {
	case ast.KindVariableDeclaration:
		vd := decl.AsVariableDeclaration()
		if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
			g.Type = c.resolveParamOrVarType(vd.Type, vd.Initializer, decl, nil, nil)
		} else if vd.Name() != nil {
			srcT := c.resolveParamOrVarType(vd.Type, vd.Initializer, decl, nil, nil)
			if dt := c.findDestructuredBindingType(vd.Name(), srcT, g.Name, ast.GetSourceFileOfNode(decl)); dt != "" && dt != "unknown" {
				g.Type = dt
			} else if t := c.check.GetTypeAtLocation(decl); t != nil {
				g.Type = c.resolveCheckerType(t, nil, 0)
			} else {
				g.Type = "unknown"
			}
		}
	case ast.KindPropertyDeclaration:
		pd := decl.AsPropertyDeclaration()
		g.Type = c.resolveParamOrVarType(pd.Type, pd.Initializer, decl, nil, nil)
	case ast.KindExportAssignment:
		ea := decl.AsExportAssignment()
		g.Type = c.resolveParamOrVarType(nil, ea.Expression, nil, nil, nil)
	case ast.KindEnumMember:
		em := decl.AsEnumMember()
		g.Type = c.resolveParamOrVarType(nil, em.Initializer, decl, nil, nil)
	}
	return g.Type
}

func (c *hirCompiler) findDestructuredBindingType(pat *ast.Node, srcType, targetName string, sf *ast.SourceFile) string {
	if pat == nil {
		return ""
	}
	switch pat.Kind {
	case ast.KindIdentifier:
		if pat.Text() == targetName || strings.HasSuffix(targetName, "."+pat.Text()) {
			return srcType
		}
	case ast.KindArrayBindingPattern:
		for i, el := range pat.AsBindingPattern().Elements.Nodes {
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.Name() == nil {
				continue
			}
			elT := resolveIndexedSlotType(srcType, i)
			if be.Initializer != nil {
				elT = removeUndefinedUnion(elT)
			}
			if found := c.findDestructuredBindingType(be.Name(), elT, targetName, sf); found != "" {
				return found
			}
		}
	case ast.KindObjectBindingPattern:
		for _, el := range pat.AsBindingPattern().Elements.Nodes {
			if el.Kind != ast.KindBindingElement {
				continue
			}
			be := el.AsBindingElement()
			if be.Name() == nil {
				continue
			}
			propKey := ""
			if be.PropertyName != nil {
				propKey, _ = safePropNameText(be.PropertyName)
			} else if be.Name().Kind == ast.KindIdentifier {
				propKey = be.Name().Text()
			}
			fT, _ := c.resolveMemberField(srcType, propKey)
			if be.Initializer != nil {
				fT = removeUndefinedUnion(fT)
			}
			if found := c.findDestructuredBindingType(be.Name(), fT, targetName, sf); found != "" {
				return found
			}
		}
	}
	return ""
}

func paramName(pd *ast.ParameterDeclaration) string {
	if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
		return pd.Name().Text()
	}
	return "__param"
}

func paramNameAt(pd *ast.ParameterDeclaration, idx int) string {
	if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
		return pd.Name().Text()
	}
	return fmt.Sprintf("__param_%d", idx)
}

func (c *hirCompiler) inferStaticInitType(sf *ast.SourceFile, node *ast.Node, typeSubst map[string]string) string {
	if node == nil {
		return ""
	}
	if sf == nil {
		sf = ast.GetSourceFileOfNode(node)
	}
	// Delegate to the single canonical HIR expression type inferencer via a lightweight synthetic scope
	// so static/field/parameter initializers never drift from expression lowering!
	synthFn := &hirFnBuild{
		file:      sf,
		typeSubst: typeSubst,
	}
	synthScope := newHirScope(nil, synthFn, false)
	return c.inferExprHirType(node, synthScope)
}

func (c *hirCompiler) resolveParamOrVarType(typeNode, initNode, declNode *ast.Node, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) string {
	if typeNode != nil {
		return c.resolveTypeNode(typeNode, typeSubst, 0)
	}
	if initNode != nil {
		if t := c.inferStaticInitType(ast.GetSourceFileOfNode(initNode), initNode, typeSubst); t != "" {
			return t
		}
	}
	if declNode != nil {
		if t := c.check.GetTypeAtLocation(declNode); t != nil {
			res := c.resolveCheckerType(t, checkerSubst, 0)
			if res != "unknown" {
				return res
			}
		}
	}
	if initNode != nil {
		if t := c.check.GetTypeAtLocation(initNode); t != nil {
			return c.resolveCheckerType(t, checkerSubst, 0)
		}
	}
	return "unknown"
}

func (c *hirCompiler) populateFuncHeadersOnly(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateFuncHeadersOnly(sf, bodyStmts, sub)
			}
		case ast.KindClassDeclaration:
			cd := stmt.AsClassDeclaration()
			isAmbCls := isAmbientNode(stmt)
			if cd.TypeParameters != nil && len(cd.TypeParameters.Nodes) > 0 && cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if !hasStaticModifier(m) || m.Name() == nil || (m.Body() == nil && !isAmbCls) {
						continue
					}
					switch m.Kind {
					case ast.KindMethodDeclaration:
						md := m.AsMethodDeclaration()
						if md.TypeParameters != nil && len(md.TypeParameters.Nodes) > 0 {
							continue
						}
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(md.Name())); mSym != nil {
							if hf, ok := c.fnBySym[mSym]; ok && hf != nil && len(hf.Params) == 0 && hf.ReturnType == "" {
								for i, p := range runtimeParamNodes(md.Parameters) {
									pd := p.AsParameterDeclaration()
									pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, nil, nil)
									if pd.QuestionToken != nil || pd.Initializer != nil {
										pt = addUndefinedUnion(pt)
									}
									hf.Params = append(hf.Params, tsfgHirParam{
										Name:     paramNameAt(pd, i),
										Type:     pt,
										Optional: pd.QuestionToken != nil || pd.Initializer != nil,
										Span:     nodeHirSpan(sf, p),
									})
								}
								if md.Type != nil {
									hf.ReturnType = c.resolveTypeNode(md.Type, nil, 0)
								}
							}
						}
					case ast.KindGetAccessor:
						ga := m.AsGetAccessorDeclaration()
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ga.Name())); mSym != nil {
							if hf := c.staticGetterBySym[mSym]; hf != nil && hf.ReturnType == "" {
								if ga.Type != nil {
									hf.ReturnType = c.resolveTypeNode(ga.Type, nil, 0)
								}
							}
						}
					case ast.KindSetAccessor:
						sa := m.AsSetAccessorDeclaration()
						if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(sa.Name())); mSym != nil {
							if hf := c.staticSetterBySym[mSym]; hf != nil && len(hf.Params) == 0 {
								for i, p := range runtimeParamNodes(sa.Parameters) {
									pd := p.AsParameterDeclaration()
									pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, nil, nil)
									if pd.QuestionToken != nil || pd.Initializer != nil {
										pt = addUndefinedUnion(pt)
									}
									hf.Params = append(hf.Params, tsfgHirParam{
										Name:     paramNameAt(pd, i),
										Type:     pt,
										Optional: pd.QuestionToken != nil || pd.Initializer != nil,
										Span:     nodeHirSpan(sf, p),
									})
								}
								hf.ReturnType = "void"
							}
						}
					}
				}
			}
		case ast.KindFunctionDeclaration:
			fd := stmt.AsFunctionDeclaration()
			if fd.Body == nil || (fd.TypeParameters != nil && len(fd.TypeParameters.Nodes) > 0) {
				continue
			}
			var hf *tsfgHirFunction
			if fd.Name() != nil {
				sym := c.resolveSymbol(c.check.GetSymbolAtLocation(fd.Name()))
				hf = c.fnBySym[sym]
			} else {
				hf = c.anonFnByNode[stmt]
			}
			if hf == nil {
				continue
			}
			c.populateFuncHeader(sf, stmt, hf, nil, nil)
		}
	}
}

func (c *hirCompiler) populateGlobalHeadersOnly(sf *ast.SourceFile, stmts []*ast.Node, nsPrefix string, explicitOnly bool) {
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if bodyStmts, sub := unwrapModuleBody(stmt.AsModuleDeclaration(), nsPrefix); bodyStmts != nil {
				c.populateGlobalHeadersOnly(sf, bodyStmts, sub, explicitOnly)
			}
		case ast.KindVariableStatement:
			vs := stmt.AsVariableStatement()
			for _, d := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := d.AsVariableDeclaration()
				if vd.Name() == nil {
					continue
				}
				if explicitOnly && vd.Type == nil {
					continue
				}
				if !explicitOnly && vd.Type != nil {
					continue
				}
				var visitPat func(pat *ast.Node)
				visitPat = func(pat *ast.Node) {
					if pat == nil {
						return
					}
					switch pat.Kind {
					case ast.KindIdentifier:
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pat))
						if g := c.globalDecls[sym]; g != nil && g.Type == "" {
							c.ensureGlobalType(g)
						}
					case ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
						for _, el := range pat.AsBindingPattern().Elements.Nodes {
							if el.Kind == ast.KindBindingElement {
								visitPat(el.AsBindingElement().Name())
							}
						}
					}
				}
				visitPat(vd.Name())
			}
		case ast.KindClassDeclaration:
			cd := stmt.AsClassDeclaration()
			if cd.Members != nil {
				for _, m := range cd.Members.Nodes {
					if m.Kind == ast.KindPropertyDeclaration && hasStaticModifier(m) {
						pd := m.AsPropertyDeclaration()
						if explicitOnly && pd.Type == nil {
							continue
						}
						if !explicitOnly && pd.Type != nil {
							continue
						}
						if pd.Name() != nil {
							if mSym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name())); mSym != nil {
								if g := c.globalDecls[mSym]; g != nil && g.Type == "" {
									c.ensureGlobalType(g)
								}
							}
						}
					}
				}
			}
		case ast.KindExportAssignment:
			if explicitOnly {
				continue
			}
			ea := stmt.AsExportAssignment()
			if g := c.exportAssignByNode[stmt]; g != nil && g.Type == "" && ea.Expression != nil {
				c.ensureGlobalType(g)
			}
		}
	}
}

func (c *hirCompiler) populateFuncHeader(sf *ast.SourceFile, stmt *ast.Node, hf *tsfgHirFunction, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) {
	if c.fnHeaderDone[hf.ID] {
		return
	}
	c.fnHeaderDone[hf.ID] = true
	fd := stmt.AsFunctionDeclaration()
	for i, p := range runtimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		if pd.DotDotDotToken != nil {
			c.addError("r01-unsupported-rest", "r01-parameters", "types",
				"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
		}
		pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, typeSubst, checkerSubst)
		if pd.QuestionToken != nil || pd.Initializer != nil {
			pt = addUndefinedUnion(pt)
		}
		if hf.IsAbi && !c.isAbiSafeType(pt) {
			c.addError("r04-abi-illegal-type", "r04-abi", "types",
				fmt.Sprintf("@abi function '%s' parameter '%s' cannot have non-ABI-safe type '%s'", hf.Name, paramNameAt(pd, i), pt), sf, p)
		}
		hf.Params = append(hf.Params, tsfgHirParam{
			Name:     paramNameAt(pd, i),
			Type:     pt,
			Optional: pd.QuestionToken != nil || pd.Initializer != nil,
			Span:     nodeHirSpan(sf, p),
		})
	}
	if fd.Type != nil {
		hf.ReturnType = c.resolveTypeNode(fd.Type, typeSubst, 0)
		if hf.IsAbi && hf.ReturnType != "void" && !c.isAbiSafeType(hf.ReturnType) {
			c.addError("r04-abi-illegal-type", "r04-abi", "types",
				fmt.Sprintf("@abi function '%s' cannot return non-ABI-safe type '%s'", hf.Name, hf.ReturnType), sf, fd.Type)
		}
	} else {
		hf.ReturnType = "" // infer exact fixed-width return type from lowered body (NEVER erase i32/i8 to f64!)
	}

	// Extract `@system` ECS Query metadata directly from typed AST
	if hf.Kind == "ecs_system" {
		c.extractEcsSystemMeta(sf, stmt, hf)
	}
	// Extract `@gpu_kernel` GPU bindings & workgroupSize directly from typed AST
	if hf.Kind == "gpu_kernel" {
		c.extractGpuKernelMeta(sf, stmt, hf)
	}
}

func (c *hirCompiler) extractEcsSystemMeta(sf *ast.SourceFile, stmt *ast.Node, hf *tsfgHirFunction) {
	fd := stmt.AsFunctionDeclaration()
	sys := &tsfgHirEcsSystem{Name: hf.Name}
	seenAccess := map[string]string{}
	queryCount := 0
	for idx, p := range runtimeParamNodes(fd.Parameters) {
		pd := p.AsParameterDeclaration()
		pType := ""
		if idx < len(hf.Params) {
			pType = hf.Params[idx].Type
		}
			if queryInner, isQuery := parseGenericTypeArg(pType, "Query"); isQuery {
				queryCount++
				if queryCount > 1 {
					c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
						fmt.Sprintf("@system %s may declare at most one Query<...> parameter", hf.Name), sf, p)
					continue
				}
				sys.QueryParam = paramName(pd)
				elems := parseTupleTypes(queryInner)
				if len(elems) == 0 {
					c.addError("r10-component-nonvalue", "r01-kernel", "types",
						fmt.Sprintf("@system %s Query argument '%s' must be a tuple of Read<C>/Write<C> accesses", hf.Name, queryInner), sf, p)
					continue
				}
				for ai, elem := range elems {
					mode := ""
					compType := ""
					if ct, ok := parseGenericTypeArg(elem, "Read"); ok {
						mode, compType = "read", ct
					} else if ct, ok := parseGenericTypeArg(elem, "Write"); ok {
						mode, compType = "write", ct
					} else {
						c.addError("r10-component-nonvalue", "r01-kernel", "types",
							fmt.Sprintf("@system %s Query access '%s' must be Read<C> or Write<C>", hf.Name, elem), sf, p)
						continue
					}
					compTD := c.typeByID[compType]
					compKey := compType
					canonicalName := compType
					compID := ""
					if compTD != nil {
						compKey = compTD.ID
						canonicalName = compTD.Name
						compID = compTD.ID
					}
					if prevMode, dup := seenAccess[compKey]; dup && (prevMode == "write" || mode == "write") {
						c.addError("r10-query-alias-conflict", "r01-kernel", "types",
							fmt.Sprintf("@system %s aliases component '%s' with conflicting %s/%s access", hf.Name, canonicalName, prevMode, mode), sf, p)
					}
					seenAccess[compKey] = mode
					if compTD == nil || (compTD.Kind != "component" && compTD.Kind != "value") {
						c.addError("r10-component-nonvalue", "r01-kernel", "types",
							fmt.Sprintf("@system %s Query component '%s' must be a @component or @value type", hf.Name, canonicalName), sf, p)
					}
					sys.Accesses = append(sys.Accesses, tsfgHirEcsQueryParam{
						ParamIndex:  ai,
						Component:   canonicalName,
						ComponentID: compID,
						Access:      mode,
					})
				}
				continue
			}
		if idx < len(hf.Params) {
			if !c.isValuePlaneType(hf.Params[idx].Type) {
				c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
					fmt.Sprintf("@system %s parameter '%s' cannot have managed type '%s'", hf.Name, hf.Params[idx].Name, hf.Params[idx].Type), sf, p)
			}
			sys.ScalarParam = append(sys.ScalarParam, hf.Params[idx])
		}
	}
	hf.EcsSystem = sys
}

func (c *hirCompiler) intersectHirTypes(a, b string, depth int) string {
	if depth > 16 {
		return a
	}
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if a == "never" || b == "never" {
		return "never"
	}
	if a == "unknown" {
		return b
	}
	if b == "unknown" {
		return a
	}
	if a == b {
		return a
	}
	aParts := splitUnionTopLevel(a)
	bParts := splitUnionTopLevel(b)
	if len(aParts) > 1 || len(bParts) > 1 {
		var kept []string
		for _, ap := range aParts {
			for _, bp := range bParts {
				inter := c.intersectHirTypes(ap, bp, depth+1)
				if inter != "" && inter != "never" {
					kept = append(kept, inter)
				}
			}
		}
		if len(kept) == 0 {
			return "never"
		}
		return canonicalUnion(kept)
	}
	if a == "Function" && c.isCallableTypeString(b) {
		return b
	}
	if b == "Function" && c.isCallableTypeString(a) {
		return a
	}
	if c.isEmptyOrTopObject(a) {
		if b == "null" || b == "undefined" || b == "void" {
			return "never"
		}
		return b
	}
	if c.isEmptyOrTopObject(b) {
		if a == "null" || a == "undefined" || a == "void" {
			return "never"
		}
		return a
	}
	isPrim := func(t string) bool {
		return tsfgScalarTypes[t] || t == "string" || t == "bigint" || t == "null" || t == "undefined" || t == "void"
	}
	if isPrim(a) || isPrim(b) {
		if a == b {
			return a
		}
		return "never"
	}
	if tdA, tdB := c.typeByID[a], c.typeByID[b]; tdA != nil && tdB != nil {
		if c.isSubclassOf(tdA, tdB) {
			return a
		}
		if c.isSubclassOf(tdB, tdA) {
			return b
		}
		// Intersect compatible object/interface fields recursively; conflicting scalar fields become `never`.
		c.ensureTypePopulated(tdA)
		c.ensureTypePopulated(tdB)
		seen := map[string]int{}
		var fields []tsfgHirField
		for _, f := range tdA.Fields {
			seen[f.Name] = len(fields)
			fields = append(fields, f)
		}
		for _, f := range tdB.Fields {
			if idx, ok := seen[f.Name]; ok {
				prevRO := fields[idx].Readonly
				prevOpt := fields[idx].Optional
				mergedT := c.intersectHirTypes(fields[idx].Type, f.Type, depth+1)
				fields[idx] = f
				fields[idx].Type = mergedT
				fields[idx].Optional = prevOpt && f.Optional
				if prevRO {
					fields[idx].Readonly = true
				}
			} else {
				seen[f.Name] = len(fields)
				fields = append(fields, f)
			}
		}
		var methods []tsfgHirMethodSlot
		seenM := map[string]int{}
		for _, m := range tdA.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
				continue
			}
			seenM[m.Kind+":"+m.Name] = len(methods)
			methods = append(methods, m)
		}
		for _, m := range tdB.Methods {
			if m.Kind == "static_method" || m.Kind == "static_getter" || m.Kind == "static_setter" {
				continue
			}
			mk := m.Kind + ":" + m.Name
			if mIdx, exists := seenM[mk]; !exists {
				seenM[mk] = len(methods)
				methods = append(methods, m)
			} else {
				prev := &methods[mIdx]
				prev.Optional = prev.Optional && m.Optional
				mergedRet := c.intersectHirTypes(prev.ReturnType, m.ReturnType, depth+1)
				if len(prev.ParamTypes) != len(m.ParamTypes) || (prev.ReturnType != "" && m.ReturnType != "" && prev.ReturnType != "never" && m.ReturnType != "never" && mergedRet == "never") {
					prev.ReturnType = "never"
				} else if mergedRet != "" {
					prev.ReturnType = mergedRet
				}
			}
		}
		return c.internStructLitWithMethods(fields, methods)
	}
	if !c.typesCanOverlapNonScalar(a, b) {
		return "never"
	}
	return a
}

func (c *hirCompiler) checkValuePlaneLayoutCycles() {
	// Reject direct or mutual inline containment cycles among @value, @component, and @abi types.
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := map[string]int{}
	reported := map[string]bool{}
	var collectDeps func(t string, out *[]*tsfgHirTypeDecl)
	collectDeps = func(t string, out *[]*tsfgHirTypeDecl) {
		if t == "" {
			return
		}
		for _, part := range splitUnionTopLevel(t) {
			if part == "" || part == "null" || part == "undefined" || tsfgScalarTypes[part] {
				continue
			}
			if tup := parseTupleTypes(part); len(tup) > 0 {
				for _, el := range tup {
					collectDeps(el, out)
				}
				continue
			}
			for base := c.readonlyViewBase[part]; base != "" && base != part; base = c.readonlyViewBase[part] {
				part = base
			}
			if dep := c.typeByID[part]; dep != nil && (dep.Kind == "value" || dep.Kind == "component" || dep.IsAbi) {
				*out = append(*out, dep)
			}
		}
	}
	var dfs func(td *tsfgHirTypeDecl) bool
	dfs = func(td *tsfgHirTypeDecl) bool {
		if td == nil {
			return false
		}
		switch state[td.ID] {
		case visiting:
			return true
		case visited:
			return false
		}
		state[td.ID] = visiting
		hasCycle := false
		for _, f := range td.Fields {
			if f.Static {
				continue
			}
			var deps []*tsfgHirTypeDecl
			collectDeps(f.Type, &deps)
			for _, dep := range deps {
				if state[dep.ID] == visiting || dfs(dep) {
					hasCycle = true
				}
			}
		}
		state[td.ID] = visited
		if hasCycle && !reported[td.ID] {
			reported[td.ID] = true
			code := "r01-value-nonvalue"
			rule := "r01-values"
			if td.Kind == "component" {
				code = "r10-component-nonvalue"
			} else if td.IsAbi && td.Kind != "value" {
				code = "r04-abi-illegal-type"
				rule = "r04-abi"
			}
			c.appendDiag(tsfgHirDiagnostic{
				Code:     code,
				RuleID:   rule,
				Phase:    "types",
				Severity: "error",
				Message:  fmt.Sprintf("recursive inline value layout cycle detected for '%s'", td.Name),
				Span:     td.Span,
			})
		}
		return hasCycle
	}
	for _, td := range c.types {
		if td.Kind == "value" || td.Kind == "component" || td.IsAbi {
			dfs(td)
		}
	}
}

func (c *hirCompiler) extractGpuKernelMeta(sf *ast.SourceFile, stmt *ast.Node, hf *tsfgHirFunction) {
	wgSize := 64
	invalidOpt := ""
	seenGpuDec := false
	for _, dec := range stmt.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil {
			continue
		}
		var callee *ast.Node
		var callExpr *ast.CallExpression
		if expr.Kind == ast.KindIdentifier {
			callee = expr
		} else if expr.Kind == ast.KindCallExpression {
			ce := expr.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier {
				callee = ce.Expression
				callExpr = ce
			}
		}
		if callee == nil || callee.Text() != "gpu_kernel" || !isOwnedPreludeSymbol(c.check, callee) {
			continue
		}
		if seenGpuDec {
			invalidOpt = fmt.Sprintf("@gpu_kernel %s duplicate @gpu_kernel decorator is not allowed", hf.Name)
			break
		}
		seenGpuDec = true
		if callExpr == nil {
			continue
		}
		var argNodes []*ast.Node
		if callExpr.Arguments != nil {
			argNodes = callExpr.Arguments.Nodes
		}
		if len(argNodes) == 0 {
			continue
		}
		if len(argNodes) > 1 {
			invalidOpt = fmt.Sprintf("@gpu_kernel %s accepts at most 1 options object argument (got %d)", hf.Name, len(argNodes))
			break
		}
		optNode := argNodes[0]
		for optNode != nil && optNode.Kind == ast.KindParenthesizedExpression {
			optNode = optNode.AsParenthesizedExpression().Expression
		}
		if optNode == nil || optNode.Kind != ast.KindObjectLiteralExpression {
			wgSize = -1
			break
		}
		seenWg := false
		for _, prop := range optNode.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind != ast.KindPropertyAssignment {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s options only supports literal 'workgroupSize' property assignment", hf.Name)
				wgSize = -1
				break
			}
			pa := prop.AsPropertyAssignment()
			pname, ok := safePropNameText(pa.Name())
			if !ok || pname != "workgroupSize" {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s unsupported option '%s' (only 'workgroupSize' is allowed)", hf.Name, pname)
				wgSize = -1
				break
			}
			if seenWg {
				invalidOpt = fmt.Sprintf("@gpu_kernel %s duplicate 'workgroupSize' option", hf.Name)
				wgSize = -1
				break
			}
			seenWg = true
			initNode := pa.Initializer
			validCast := true
			var castTypes []string
			for initNode != nil {
				if initNode.Kind == ast.KindParenthesizedExpression {
					initNode = initNode.AsParenthesizedExpression().Expression
					continue
				}
				if initNode.Kind == ast.KindAsExpression {
					ae := initNode.AsAsExpression()
					castT := c.resolveTypeNode(ae.Type, nil, 0)
					if _, isInt := tsfgIntScalars[castT]; !isInt {
						validCast = false
						break
					}
					castTypes = append(castTypes, castT)
					initNode = ae.Expression
					continue
				}
				if initNode.Kind == ast.KindTypeAssertionExpression {
					ta := initNode.AsTypeAssertion()
					castT := c.resolveTypeNode(ta.Type, nil, 0)
					if _, isInt := tsfgIntScalars[castT]; !isInt {
						validCast = false
						break
					}
					castTypes = append(castTypes, castT)
					initNode = ta.Expression
					continue
				}
				break
			}
			if validCast && initNode != nil && initNode.Kind == ast.KindNumericLiteral {
				for i := 0; i+1 < len(castTypes); i++ {
					if castTypes[i] != castTypes[i+1] {
						c.addError("r01-d-scalar-type", "r01-conversions", "types",
							fmt.Sprintf("chained 'as %s' cast cannot launder scalar '%s'; use an explicit conversion call", castTypes[i], castTypes[i+1]), sf, pa.Initializer)
					}
				}
				rawTok := trimmedNodeText(sf, initNode)
				if v, ok := parseExactIntLiteral(rawTok, false); ok && v.IsInt64() {
					for _, ct := range castTypes {
						if !checkIntLiteralInRange(v, ct) {
							c.addError("r01-d-integer-range", "r01-numeric-literals", "types",
								fmt.Sprintf("integer literal '%s' (negated=false) out of range for %s", rawTok, ct), sf, pa.Initializer)
						}
					}
					wgSize = int(v.Int64())
				} else {
					wgSize = -1
				}
			} else {
				wgSize = -1
			}
		}
		if invalidOpt != "" {
			break
		}
	}
	if invalidOpt != "" {
		c.addError("r11-gpu-invalid-workgroup", "r01-gpu", "types", invalidOpt, sf, stmt)
	} else if wgSize <= 0 || wgSize > 1024 {
		c.addError("r11-gpu-invalid-workgroup", "r01-gpu", "types",
			fmt.Sprintf("@gpu_kernel %s workgroupSize must be an integer in 1..1024 (got %d)", hf.Name, wgSize), sf, stmt)
	}
	gk := &tsfgHirGpuKernel{
		Name:          hf.Name,
		WorkgroupSize: wgSize,
	}
	for i, p := range hf.Params {
		if elem, ok := parseGenericTypeArg(p.Type, "StorageReadBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageReadBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, tsfgHirGpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readonly", ElementType: elem,
			})
		} else if elem, ok := parseGenericTypeArg(p.Type, "StorageBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s StorageBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, tsfgHirGpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "storage_readwrite", ElementType: elem,
			})
		} else if elem, ok := parseGenericTypeArg(p.Type, "UniformBuffer"); ok {
			if !c.isValuePlaneType(elem) {
				c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
					fmt.Sprintf("@gpu_kernel %s UniformBuffer<%s> requires a value-plane element type", hf.Name, elem), sf, stmt)
			}
			gk.Bindings = append(gk.Bindings, tsfgHirGpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "uniform", ElementType: elem,
			})
		} else if c.isValuePlaneType(p.Type) {
			gk.Bindings = append(gk.Bindings, tsfgHirGpuBinding{
				ParamIndex: i, Name: p.Name, Binding: len(gk.Bindings),
				AddressSpace: "uniform", ElementType: p.Type,
			})
		} else {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
				fmt.Sprintf("@gpu_kernel %s parameter '%s' cannot have managed type '%s'", hf.Name, p.Name, p.Type), sf, stmt)
		}
	}
	hf.GpuKernel = gk
}

func qualifiedDeclPrefix(decl *ast.Node) string {
	var parts []string
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindModuleDeclaration {
			if name := cur.AsModuleDeclaration().Name(); name != nil {
				parts = append(parts, name.Text())
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Reverse(parts)
	return strings.Join(parts, ".")
}

func isPlainAlphaNum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')) {
			return false
		}
	}
	return true
}

func monoSpecSuffix(typeArgs []string) string {
	allClean := len(typeArgs) > 0
	for _, a := range typeArgs {
		if !isPlainAlphaNum(a) {
			allClean = false
			break
		}
	}
	joined := strings.Join(typeArgs, "__")
	if allClean {
		// Pure [A-Za-z0-9]+ args joined by "__" are mathematically injective & disjoint from hashed suffixes.
		return joined
	}
	var canonical strings.Builder
	for i, a := range typeArgs {
		if i > 0 {
			canonical.WriteByte(';')
		}
		fmt.Fprintf(&canonical, "%d:%s", len(a), a)
	}
	return sanitizeHirIdent(joined) + "_" + sha256Prefixed("tsfg.mono.v2\x00", canonical.String())[7:15]
}

func hasSyntheticMethodTypeParam(args []string) bool {
	for _, a := range args {
		if strings.Contains(a, "__tsfg_mtp_") {
			return true
		}
	}
	return false
}

// monomorphizeInterface specializes a generic interface declaration `interface I<T>` for concrete type arguments.
func (c *hirCompiler) monomorphizeInterface(sym *ast.Symbol, decl *ast.Node, typeArgs []string, checkerTypeArgs []*checker.Type, litSubst map[string][]string) string {
	if hasSyntheticMethodTypeParam(typeArgs) {
		sf := ast.GetSourceFileOfNode(decl)
		baseName := "Iface"
		if decl != nil && decl.Name() != nil {
			baseName = decl.Name().Text()
		}
		fileName := ""
		if sf != nil {
			fileName = sf.FileName()
		}
		symBase := fmt.Sprintf("sym:%s:%s", fileName, baseName)
		if decl != nil {
			c.symbolicDeclByBase[symBase] = decl
		}
		return fmt.Sprintf("%s<%s>", symBase, strings.Join(typeArgs, ","))
	}
	idDecl := decl.AsInterfaceDeclaration()
	var tpNodes []*ast.Node
	if idDecl.TypeParameters != nil {
		tpNodes = idDecl.TypeParameters.Nodes
	}
	canonKey := canonicalTypeArgsKey(typeArgs)
	litKey := canonicalLitSubstKey(tpNodes, litSubst)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%p<%s>", decl, canonKey)
	if existing, ok := c.monoIfaceCache[key]; ok {
		return existing
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return "unknown"
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	baseName := "Interface"
	if idDecl.Name() != nil {
		baseName = idDecl.Name().Text()
	}
	if ns := qualifiedDeclPrefix(decl); ns != "" {
		baseName = ns + "." + baseName
	}
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	specName := baseName + "__" + monoSpecSuffix(suffixArgs)
	id := fmt.Sprintf("iface:%s:%s", sf.FileName(), specName)
	c.monoIfaceCache[key] = id

	td := &tsfgHirTypeDecl{
		ID:            id,
		Name:          specName,
		Kind:          "interface",
		ModulePath:    sf.FileName(),
		NumericTypeID: c.nextTypeID,
		Span:          nodeHirSpan(sf, decl),
	}
	c.nextTypeID++
	c.typeByID[id] = td
	c.types = append(c.types, td)

	subst := map[string]string{}
	if idDecl.TypeParameters != nil {
		for i, tp := range idDecl.TypeParameters.Nodes {
			if i < len(typeArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = typeArgs[i]
			}
		}
	}
	chkSubst := map[*checker.Type]*checker.Type{}
	if tpTypes := c.check.TSFGClassTypeParams(decl); len(tpTypes) > 0 && len(checkerTypeArgs) > 0 {
		for i := 0; i < len(tpTypes) && i < len(checkerTypeArgs); i++ {
			if tpTypes[i] != nil && checkerTypeArgs[i] != nil {
				chkSubst[tpTypes[i]] = checkerTypeArgs[i]
			}
		}
	}
	c.classDeclByTypeID[id] = decl
	c.classTypeSubst[id] = subst
	c.classCheckSubst[id] = chkSubst
	if len(litSubst) > 0 {
		c.classLitSubst[id] = litSubst
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = litSubst
	c.populateSingleInterfaceHeader(sf, decl, td, subst, chkSubst)
	c.activeLitSubst = prevLit
	return id
}

func canonicalTypeArgsKey(typeArgs []string) string {
	var b strings.Builder
	for i, a := range typeArgs {
		if i > 0 {
			b.WriteByte(';')
		}
		fmt.Fprintf(&b, "%d:%s", len(a), a)
	}
	return b.String()
}

func (c *hirCompiler) fillDefaultTypeArgs(tpNodes []*ast.Node, strArgs []string, chkArgs []*checker.Type, parentSubst map[string]string, parentChkSubst map[*checker.Type]*checker.Type) ([]string, []*checker.Type) {
	if len(tpNodes) == 0 || len(strArgs) >= len(tpNodes) {
		return strArgs, chkArgs
	}
	localSubst := map[string]string{}
	for k, v := range parentSubst {
		localSubst[k] = v
	}
	outStr := make([]string, len(strArgs), len(tpNodes))
	copy(outStr, strArgs)
	outChk := make([]*checker.Type, len(chkArgs), len(tpNodes))
	copy(outChk, chkArgs)
	for i := 0; i < len(outStr) && i < len(tpNodes); i++ {
		if tpNodes[i].Name() != nil {
			localSubst[tpNodes[i].Name().Text()] = outStr[i]
		}
	}
	for i := len(outStr); i < len(tpNodes); i++ {
		tp := tpNodes[i].AsTypeParameterDeclaration()
		defStr := "unknown"
		var defChk *checker.Type
		if tp.DefaultType != nil {
			defStr = c.resolveTypeNode(tp.DefaultType, localSubst, 0)
			defChk = c.check.GetTypeFromTypeNode(tp.DefaultType)
			if parentChkSubst != nil {
				if rep, ok := parentChkSubst[defChk]; ok && rep != nil {
					defChk = rep
				}
			}
		}
		outStr = append(outStr, defStr)
		if len(outChk) < len(outStr) {
			outChk = append(outChk, defChk)
		}
		if tp.Name() != nil {
			localSubst[tp.Name().Text()] = defStr
		}
	}
	return outStr, outChk
}

// monomorphizeClass specializes a generic class declaration `class Box<T>` for concrete type arguments.
func (c *hirCompiler) monomorphizeClass(sym *ast.Symbol, decl *ast.Node, typeArgs []string, checkerTypeArgs []*checker.Type, litSubst map[string][]string) string {
	if decl != nil && c.circularClassDecls[decl] {
		return "unknown"
	}
	if hasSyntheticMethodTypeParam(typeArgs) {
		sf := ast.GetSourceFileOfNode(decl)
		baseName := "Class"
		if decl != nil && decl.Name() != nil {
			baseName = decl.Name().Text()
		}
		fileName := ""
		if sf != nil {
			fileName = sf.FileName()
		}
		symBase := fmt.Sprintf("sym:%s:%s", fileName, baseName)
		if decl != nil {
			c.symbolicDeclByBase[symBase] = decl
		}
		return fmt.Sprintf("%s<%s>", symBase, strings.Join(typeArgs, ","))
	}
	cd := decl.AsClassDeclaration()
	var tpNodes []*ast.Node
	if cd.TypeParameters != nil {
		tpNodes = cd.TypeParameters.Nodes
	}
	canonKey := canonicalTypeArgsKey(typeArgs)
	litKey := canonicalLitSubstKey(tpNodes, litSubst)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%p<%s>", decl, canonKey)
	if existing, ok := c.monoClassCache[key]; ok {
		return existing
	}
	if c.lspQueryActive {
		childSubst := map[string]string{}
		for i, tp := range tpNodes {
			if tp.Name() != nil && i < len(typeArgs) {
				childSubst[tp.Name().Text()] = typeArgs[i]
			}
		}
		if genTD := c.lspBuildGenericClassTemplate(ast.GetSourceFileOfNode(decl), decl, childSubst, nil); genTD != nil {
			return genTD.ID
		}
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return "unknown"
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	baseName := "Class"
	if cd.Name() != nil {
		baseName = cd.Name().Text()
	}
	if ns := qualifiedDeclPrefix(decl); ns != "" {
		baseName = ns + "." + baseName
	}
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	suffix := monoSpecSuffix(suffixArgs)
	specName := baseName + "__" + suffix
	id := fmt.Sprintf("type:%s:%s", sf.FileName(), specName)
	c.monoClassCache[key] = id

	decs, _ := extractOwnedDecorators(c.check, decl)
	kind := "class"
	if hasDecorator(decs, "value") {
		kind = "value"
	} else if hasDecorator(decs, "component") {
		kind = "component"
	}
	td := &tsfgHirTypeDecl{
		ID:            id,
		Name:          specName,
		Kind:          kind,
		ModulePath:    sf.FileName(),
		NumericTypeID: c.nextTypeID,
		IsAbi:         hasDecorator(decs, "abi"),
		Span:          nodeHirSpan(sf, decl),
	}
	c.nextTypeID++
	c.typeByID[id] = td
	c.types = append(c.types, td)

	subst := map[string]string{}
	if cd.TypeParameters != nil {
		for i, tp := range cd.TypeParameters.Nodes {
			if i < len(typeArgs) && tp.Name() != nil {
				subst[tp.Name().Text()] = typeArgs[i]
			}
		}
	}
	chkSubst := map[*checker.Type]*checker.Type{}
	if classTPs := c.check.TSFGClassTypeParams(decl); len(classTPs) > 0 && len(checkerTypeArgs) > 0 {
		for i := 0; i < len(classTPs) && i < len(checkerTypeArgs); i++ {
			if classTPs[i] != nil && checkerTypeArgs[i] != nil {
				chkSubst[classTPs[i]] = checkerTypeArgs[i]
			}
		}
	}
	c.classDeclByTypeID[id] = decl
	c.classTypeSubst[id] = subst
	c.classCheckSubst[id] = chkSubst
	if len(litSubst) > 0 {
		c.classLitSubst[id] = litSubst
	}
	prevLit := c.activeLitSubst
	c.activeLitSubst = litSubst
	defer func() { c.activeLitSubst = prevLit }()
	c.populateSingleClassHeader(sf, decl, td, subst, chkSubst)
	if !isAmbientNode(decl) {
		if c.inferringPreScan {
			c.pendingMonoClasses = append(c.pendingMonoClasses, pendingMonoClass{
				sf: sf, decl: decl, td: td, subst: subst, chkSubst: chkSubst,
			})
			return id
		}
		c.preInferAllReturnTypes()
		c.lowerSingleClassBody(sf, decl, td, subst, chkSubst)
	}
	if td.BaseClass != "" {
		c.checkScalarCompat(td.BaseClass, td.ID, sf, decl)
	}
	for _, ifaceID := range td.Implements {
		c.checkScalarCompat(ifaceID, td.ID, sf, decl)
	}
	return id
}

// monomorphizeFunction specializes a generic function or generic class method for concrete type arguments.
func (c *hirCompiler) monomorphizeFunction(sym *ast.Symbol, decl *ast.Node, ownerTD *tsfgHirTypeDecl, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type) string {
	return c.monomorphizeFunctionWithSlot(sym, decl, ownerTD, typeArgs, checkerSubst, -1)
}

func (c *hirCompiler) allocateRootVirtualGenericSlot(ownerTD *tsfgHirTypeDecl, baseMName, mname string, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type, forcedVtableSlot int) int {
	slotToUse := forcedVtableSlot
	if slotToUse < 0 && ownerTD != nil && ownerTD.BaseClass != "" {
		var rootTD *tsfgHirTypeDecl
		var rootDecl *ast.Node
		for cur := c.typeByID[ownerTD.BaseClass]; cur != nil; cur = c.typeByID[cur.BaseClass] {
			if cdNode := c.classDeclByTypeID[cur.ID]; cdNode != nil && cdNode.Kind == ast.KindClassDeclaration {
				if mlist := cdNode.AsClassDeclaration().Members; mlist != nil {
					for _, bm := range mlist.Nodes {
						if bm.Kind == ast.KindMethodDeclaration && !hasStaticModifier(bm) && bm.Name() != nil {
							bmd := bm.AsMethodDeclaration()
							if bmd.TypeParameters != nil && len(bmd.TypeParameters.Nodes) == len(typeArgs) {
								if bmn, ok := safePropNameText(bmd.Name()); ok && bmn == baseMName {
									rootTD = cur
									rootDecl = bm
								}
							}
						}
					}
				}
			}
		}
		if rootTD != nil && rootDecl != nil {
			if existingRoot := c.findMethod(rootTD, mname, "generic_method_spec"); existingRoot != nil {
				slotToUse = existingRoot.VtableSlot
			} else {
				rSym := c.resolveSymbol(c.check.GetSymbolAtLocation(rootDecl.Name()))
				c.monomorphizeFunctionWithSlot(rSym, rootDecl, rootTD, typeArgs, checkerSubst, -1)
				if existingRoot := c.findMethod(rootTD, mname, "generic_method_spec"); existingRoot != nil {
					slotToUse = existingRoot.VtableSlot
				}
			}
		}
	}
	return slotToUse
}

func (c *hirCompiler) monomorphizeFunctionWithSlot(sym *ast.Symbol, decl *ast.Node, ownerTD *tsfgHirTypeDecl, typeArgs []string, checkerSubst map[*checker.Type]*checker.Type, forcedVtableSlot int) string {
	if hasSyntheticMethodTypeParam(typeArgs) {
		return ""
	}
	ownerKey := ""
	if ownerTD != nil {
		ownerKey = ownerTD.ID + "#"
	}
	mergedCheckSubst := map[*checker.Type]*checker.Type{}
	if ownerTD != nil {
		for k, v := range c.classCheckSubst[ownerTD.ID] {
			mergedCheckSubst[k] = v
		}
	}
	for k, v := range checkerSubst {
		mergedCheckSubst[k] = v
	}
	var declTPs []*ast.Node
	if decl.Kind == ast.KindFunctionDeclaration && decl.AsFunctionDeclaration().TypeParameters != nil {
		declTPs = decl.AsFunctionDeclaration().TypeParameters.Nodes
	} else if decl.Kind == ast.KindMethodDeclaration && decl.AsMethodDeclaration().TypeParameters != nil {
		declTPs = decl.AsMethodDeclaration().TypeParameters.Nodes
	}
	fnLitSubst := map[string][]string{}
	if ownerTD != nil {
		for k, v := range c.classLitSubst[ownerTD.ID] {
			fnLitSubst[k] = v
		}
	}
	if len(declTPs) > 0 && len(mergedCheckSubst) > 0 {
		for tpType, concreteT := range mergedCheckSubst {
			if tpType == nil || concreteT == nil || tpType.Symbol() == nil {
				continue
			}
			if tags, ok := checkerTypeLiteralTags(concreteT); ok && len(tags) > 0 {
				cp := append([]string(nil), tags...)
				sort.Strings(cp)
				fnLitSubst[tpType.Symbol().Name] = cp
			}
		}
	}
	litKey := canonicalLitSubstKey(declTPs, fnLitSubst)
	canonKey := canonicalTypeArgsKey(typeArgs)
	if litKey != "" {
		canonKey += "#lit:" + litKey
	}
	key := fmt.Sprintf("%s%p<%s>", ownerKey, decl, canonKey)
	if existing, ok := c.monoFnCache[key]; ok {
		if !c.inferringPreScan && existing != "" {
			if hf := c.fnByID[existing]; hf != nil && hf.ReturnType == "" && c.preInferredRet[existing] == "" {
				c.preInferAllReturnTypes()
			}
		}
		return existing
	}
	if c.monoDepth >= tsfgMaxGenericDepth || c.monoCount >= tsfgMaxSpecializations || len(canonKey) > tsfgMaxGenericTypeLen {
		sf := ast.GetSourceFileOfNode(decl)
		c.addError("r01-generic-budget", "r01-generics", "types",
			"generic specialization exceeded depth, type-size, or instance budget", sf, decl)
		return ""
	}
	c.monoCount++
	c.monoDepth++
	defer func() { c.monoDepth-- }()

	sf := ast.GetSourceFileOfNode(decl)
	suffixArgs := typeArgs
	if litKey != "" {
		suffixArgs = append(append([]string(nil), typeArgs...), "lit:"+litKey)
	}
	suffix := monoSpecSuffix(suffixArgs)
	subst := map[string]string{}
	if ownerTD != nil {
		for k, v := range c.classTypeSubst[ownerTD.ID] {
			subst[k] = v
		}
	}
	prevLit := c.activeLitSubst
	if len(fnLitSubst) > 0 {
		c.activeLitSubst = fnLitSubst
	} else {
		c.activeLitSubst = nil
	}
	defer func() { c.activeLitSubst = prevLit }()

	isAmbDecl := isAmbientNode(decl)
	if decl.Kind == ast.KindFunctionDeclaration {
		fd := decl.AsFunctionDeclaration()
		if fd.TypeParameters != nil {
			for i, tp := range fd.TypeParameters.Nodes {
				if i < len(typeArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = typeArgs[i]
				}
			}
		}
		baseName := fd.Name().Text()
		if ns := qualifiedDeclPrefix(decl); ns != "" {
			baseName = ns + "." + baseName
		}
		specName := baseName + "__" + suffix
		fnID := fmt.Sprintf("fn:%s:%s", sf.FileName(), specName)
		if isAmbDecl {
			fnID = fmt.Sprintf("extern:%s:%s", sf.FileName(), specName)
		}
		if _, exists := c.fnByID[fnID]; exists {
			c.monoFnCache[key] = fnID
			return fnID
		}
		c.monoFnCache[key] = fnID
		hf := &tsfgHirFunction{
			ID:         fnID,
			Name:       specName,
			Kind:       "function",
			ModulePath: sf.FileName(),
			Span:       nodeHirSpan(sf, decl),
		}
		if isAmbDecl {
			hf.Effects = []string{"host_call"}
		}
		c.fnByID[fnID] = hf
		if !isAmbDecl {
			c.functions = append(c.functions, hf)
		}
		c.populateFuncHeader(sf, decl, hf, subst, mergedCheckSubst)
		if !isAmbDecl {
			c.fnDeclByID[fnID] = decl
			c.fnTypeSubst[fnID] = subst
			c.fnCheckSubst[fnID] = mergedCheckSubst
			if len(fnLitSubst) > 0 {
				c.fnLitSubst[fnID] = fnLitSubst
			}
			if fd.Type == nil {
				hf.ReturnType = "" // infer exact fixed-width return type from lowered body
				c.unannotatedFnIDs[fnID] = true
			}
			if !c.inferringPreScan {
				if hf.ReturnType == "" && c.preInferredRet[fnID] == "" {
					c.preInferAllReturnTypes()
				}
				c.lowerFunctionBody(sf, decl, hf, subst, mergedCheckSubst)
			}
		}
		return fnID
	}

	if decl.Kind == ast.KindMethodDeclaration && (ownerTD != nil || hasStaticModifier(decl)) {
		md := decl.AsMethodDeclaration()
		if md.TypeParameters != nil {
			for i, tp := range md.TypeParameters.Nodes {
				if i < len(typeArgs) && tp.Name() != nil {
					subst[tp.Name().Text()] = typeArgs[i]
				}
			}
		}
		baseMName, _ := safePropNameText(md.Name())
		baseMName = classMemberKey(decl.Parent, baseMName)
		mname := baseMName + "__" + suffix
		prefix := "method"
		if hasStaticModifier(decl) {
			prefix = "static"
		}
		if isAmbDecl {
			prefix = "extern"
		}
		ownerName := ""
		ownerID := ""
		if ownerTD != nil {
			ownerName = ownerTD.Name
			ownerID = ownerTD.ID
		} else if decl.Parent != nil && decl.Parent.Kind == ast.KindClassDeclaration {
			cd := decl.Parent.AsClassDeclaration()
			if cd.Name() != nil {
				ownerName = cd.Name().Text()
			} else {
				ownerName = "default"
			}
			if ns := qualifiedDeclPrefix(decl.Parent); ns != "" {
				ownerName = ns + "." + ownerName
			}
		}
		fnID := fmt.Sprintf("%s:%s:%s#%s", prefix, sf.FileName(), ownerName, mname)
		if _, exists := c.fnByID[fnID]; exists {
			c.monoFnCache[key] = fnID
			return fnID
		}
		c.monoFnCache[key] = fnID
		hf := &tsfgHirFunction{
			ID:         fnID,
			Name:       ownerName + "#" + mname,
			Kind:       "method",
			ModulePath: sf.FileName(),
			OwnerClass: ownerID,
			Span:       nodeHirSpan(sf, decl),
		}
		if isAmbDecl {
			hf.Effects = []string{"host_call"}
		}
		if !hasStaticModifier(decl) {
			hf.Params = append(hf.Params, tsfgHirParam{Name: "this", Type: ownerID, Span: nodeHirSpan(sf, decl)})
		} else {
			hf.Kind = "static_method"
		}
		for i, p := range runtimeParamNodes(md.Parameters) {
			pd := p.AsParameterDeclaration()
			if pd.DotDotDotToken != nil && !isAmbDecl {
				c.addError("r01-unsupported-rest", "r01-parameters", "types",
					"rest parameters (...args) are not supported in tsfg; pass an explicit Array<T> or ReadSpan<T>", sf, p)
			}
			pt := c.resolveParamOrVarType(pd.Type, pd.Initializer, p, subst, mergedCheckSubst)
			if pd.QuestionToken != nil || pd.Initializer != nil {
				pt = addUndefinedUnion(pt)
			}
			hf.Params = append(hf.Params, tsfgHirParam{
				Name:     paramNameAt(pd, i),
				Type:     pt,
				Optional: pd.QuestionToken != nil || pd.Initializer != nil,
				Span:     nodeHirSpan(sf, p),
			})
		}
		if md.Type != nil {
			hf.ReturnType = c.resolveTypeNode(md.Type, subst, 0)
		} else if !isAmbDecl {
			hf.ReturnType = "" // infer exact fixed-width return type from lowered body
		} else {
			hf.ReturnType = "void"
		}
		// Abstract generic methods (`abstract m<T>(x: T): R;`) register an abstract vtable slot
		// without emitting an empty concrete function body into `Program.Functions`.
		isAbstractMethod := !isAmbDecl && decl.ModifierFlags()&ast.ModifierFlagsAbstract != 0 && md.Body == nil
		if isAbstractMethod {
			c.monoFnCache[key] = ""
			if !hasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
				var pTypes []string
				for i := 1; i < len(hf.Params); i++ {
					pTypes = append(pTypes, hf.Params[i].Type)
				}
				slotToUse := c.allocateRootVirtualGenericSlot(ownerTD, baseMName, mname, typeArgs, checkerSubst, forcedVtableSlot)
				vslot := c.ensureVirtualGenericMethodSlot(ownerTD, mname, "", nil, pTypes, hf.ReturnType, slotToUse, decl.QuestionToken() != nil)
				specKey := ownerTD.ID + "#" + mname
				if !c.monoVirtualSpecSeen[specKey] {
					c.monoVirtualSpecSeen[specKey] = true
					c.monoVirtualGenericSpecs = append(c.monoVirtualGenericSpecs, monoVirtualGenericSpec{
						baseTD:     ownerTD,
						methodName: baseMName,
						specMName:  mname,
						baseFnID:   "",
						paramTypes: pTypes,
						returnType: hf.ReturnType,
						vtableSlot: vslot,
						strArgs:    append([]string(nil), typeArgs...),
						chSubst:    checkerSubst,
					})
				}
				if !c.inferringPreScan {
					c.syncVirtualGenericOverrides()
				}
			}
			return ""
		}
		c.fnByID[fnID] = hf
		if !isAmbDecl {
			c.methodDeclByID[fnID] = decl
			c.fnTypeSubst[fnID] = subst
			c.fnCheckSubst[fnID] = mergedCheckSubst
			if len(fnLitSubst) > 0 {
				c.fnLitSubst[fnID] = fnLitSubst
			}
			if md.Type == nil {
				c.unannotatedFnIDs[fnID] = true
			}
			c.functions = append(c.functions, hf)
			if !hasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
				var pTypes []string
				for i := 1; i < len(hf.Params); i++ {
					pTypes = append(pTypes, hf.Params[i].Type)
				}
				// Allocate any root ancestor generic method slot unconditionally (even during pre-scan)
				// so Base and all sibling/derived subclasses always share the exact same vtable slot!
				slotToUse := c.allocateRootVirtualGenericSlot(ownerTD, baseMName, mname, typeArgs, checkerSubst, forcedVtableSlot)
				vslot := c.ensureVirtualGenericMethodSlot(ownerTD, mname, fnID, hf, pTypes, hf.ReturnType, slotToUse, decl.QuestionToken() != nil)
				specKey := ownerTD.ID + "#" + mname
				if !c.monoVirtualSpecSeen[specKey] {
					c.monoVirtualSpecSeen[specKey] = true
					c.monoVirtualGenericSpecs = append(c.monoVirtualGenericSpecs, monoVirtualGenericSpec{
						baseTD:     ownerTD,
						methodName: baseMName,
						specMName:  mname,
						baseFnID:   fnID,
						paramTypes: pTypes,
						returnType: hf.ReturnType,
						vtableSlot: vslot,
						strArgs:    append([]string(nil), typeArgs...),
						chSubst:    checkerSubst,
					})
				}
			}
			if !c.inferringPreScan {
				if hf.ReturnType == "" && c.preInferredRet[fnID] == "" {
					c.preInferAllReturnTypes()
				}
				if md.Body != nil {
					c.lowerMethodBody(sf, decl, hf, subst, mergedCheckSubst)
				}
				if !hasStaticModifier(decl) && ownerTD != nil && ownerTD.Kind == "class" {
					c.ensureVirtualGenericMethodSlot(ownerTD, mname, fnID, hf, nil, hf.ReturnType, forcedVtableSlot, decl.QuestionToken() != nil)
					c.syncVirtualGenericOverrides()
				}
			}
		}
		return fnID
	}
	return ""
}

func canonicalLitSubstKey(tps []*ast.Node, litSubst map[string][]string) string {
	if len(litSubst) == 0 {
		return ""
	}
	var b strings.Builder
	wrote := false
	for _, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		k := tp.Name().Text()
		tags := litSubst[k]
		if len(tags) == 0 {
			continue
		}
		if wrote {
			b.WriteByte(';')
		}
		wrote = true
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strings.Join(tags, "|"))
	}
	return b.String()
}

func (c *hirCompiler) buildLitSubstForArgs(tps []*ast.Node, taList *ast.NodeList, chkArgs []*checker.Type) map[string][]string {
	if len(tps) == 0 {
		return nil
	}
	out := map[string][]string{}
	for i, tp := range tps {
		if tp.Name() == nil {
			continue
		}
		var tags []string
		var ok bool
		if taList != nil && i < len(taList.Nodes) {
			tags, ok = c.extractTypeNodeLiteralTags(taList.Nodes[i], c.activeLitSubst, 0)
			if (!ok || len(tags) == 0) && i < len(chkArgs) && chkArgs[i] != nil {
				tags, ok = checkerTypeLiteralTagsWithCheck(c.check, chkArgs[i])
			}
		} else if i < len(chkArgs) && chkArgs[i] != nil {
			tags, ok = checkerTypeLiteralTagsWithCheck(c.check, chkArgs[i])
		} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
			tags, ok = c.extractTypeNodeLiteralTags(def, c.activeLitSubst, 0)
		}
		if ok && len(tags) > 0 {
			cp := append([]string(nil), tags...)
			sort.Strings(cp)
			out[tp.Name().Text()] = cp
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *hirCompiler) inheritFieldLiterals(dstTypeID, srcTypeID, fieldName string) {
	if dstTypeID == "" || srcTypeID == "" || fieldName == "" {
		return
	}
	if c.typeFieldHasNonLit[srcTypeID] != nil && c.typeFieldHasNonLit[srcTypeID][fieldName] {
		c.recordSingleFieldLiterals(dstTypeID, fieldName, nil)
	}
	if c.typeFieldLiterals[srcTypeID] != nil {
		if litSet := c.typeFieldLiterals[srcTypeID][fieldName]; len(litSet) > 0 {
			tags := make([]string, 0, len(litSet))
			for tg := range litSet {
				tags = append(tags, tg)
			}
			sort.Strings(tags)
			c.recordSingleFieldLiterals(dstTypeID, fieldName, tags)
		}
	}
}

func allBareNumericLitTags(tags []string) bool {
	if len(tags) == 0 {
		return false
	}
	for _, tg := range tags {
		if !strings.HasPrefix(tg, "n:") {
			return false
		}
	}
	return true
}

func (c *hirCompiler) typeNodeHasNumericLiteral(n *ast.Node, nodeSubst map[string]typeNodeBinding, depth int) bool {
	if n == nil || depth > 12 {
		return false
	}
	switch n.Kind {
	case ast.KindLiteralType:
		lt := n.AsLiteralTypeNode()
		if lt.Literal != nil {
			if lt.Literal.Kind == ast.KindNumericLiteral {
				return true
			}
			if lt.Literal.Kind == ast.KindPrefixUnaryExpression {
				pu := lt.Literal.AsPrefixUnaryExpression()
				return pu.Operand != nil && pu.Operand.Kind == ast.KindNumericLiteral
			}
		}
		return false
	case ast.KindParenthesizedType:
		return c.typeNodeHasNumericLiteral(n.AsParenthesizedTypeNode().Type, nodeSubst, depth+1)
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if b, ok := nodeSubst[tr.TypeName.Text()]; ok && b.node != nil {
				return c.typeNodeHasNumericLiteral(b.node, b.nodes, depth+1)
			}
		}
		if tr.TypeArguments != nil {
			for _, ta := range tr.TypeArguments.Nodes {
				if c.typeNodeHasNumericLiteral(ta, nodeSubst, depth+1) {
					return true
				}
			}
		}
		if c != nil && c.check != nil && tr.TypeName != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				if ad := c.findUserTypeAliasDecl(sym); ad != nil {
					return c.typeNodeHasNumericLiteral(ad.AsTypeAliasDeclaration().Type, nil, depth+1)
				}
			}
		}
		return false
	}
	found := false
	n.ForEachChild(func(ch *ast.Node) bool {
		if !found && c.typeNodeHasNumericLiteral(ch, nodeSubst, depth+1) {
			found = true
			return true
		}
		return false
	})
	return found
}

func (c *hirCompiler) findUserTypeAliasDecl(sym *ast.Symbol) *ast.Node {
	if c == nil || sym == nil {
		return nil
	}
	if ad, ok := c.typeAliases[sym]; ok && ad != nil {
		return ad
	}
	for _, d := range sym.Declarations {
		if d != nil && d.Kind == ast.KindTypeAliasDeclaration {
			if dsf := ast.GetSourceFileOfNode(d); dsf != nil && !isTsfgPreludePath(dsf.FileName()) {
				return d
			}
		}
	}
	return nil
}

func (c *hirCompiler) expandTypeNodeAliasOnce(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) (*ast.Node, map[string]string, map[string][]string, map[string]typeNodeBinding, bool) {
	if n == nil || depth > 16 {
		return n, subst, lit, nodes, false
	}
	unwrapped := false
	for n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
		unwrapped = true
		if n == nil {
			return nil, subst, lit, nodes, unwrapped
		}
	}
	if n.Kind != ast.KindTypeReference {
		return n, subst, lit, nodes, unwrapped
	}
	tr := n.AsTypeReferenceNode()
	if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
		if b, ok := nodes[tr.TypeName.Text()]; ok && b.node != nil {
			return b.node, b.subst, b.lit, b.nodes, true
		}
	}
	if c == nil || c.check == nil || tr.TypeName == nil {
		return n, subst, lit, nodes, unwrapped
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName))
	if sym == nil {
		return n, subst, lit, nodes, unwrapped
	}
	aliasDecl := c.findUserTypeAliasDecl(sym)
	if aliasDecl == nil {
		return n, subst, lit, nodes, unwrapped
	}
	ad := aliasDecl.AsTypeAliasDeclaration()
	if ad.Type == nil {
		return n, subst, lit, nodes, unwrapped
	}
	childSubst := map[string]string{}
	childLit := map[string][]string{}
	childNodes := map[string]typeNodeBinding{}
	isLocal := aliasDecl.Parent != nil && aliasDecl.Parent.Kind != ast.KindSourceFile && aliasDecl.Parent.Kind != ast.KindModuleBlock
	if isLocal {
		for k, v := range subst {
			childSubst[k] = v
		}
		for k, v := range lit {
			childLit[k] = v
		}
		for k, v := range nodes {
			childNodes[k] = v
		}
	}
	if ad.TypeParameters != nil {
		for i, tp := range ad.TypeParameters.Nodes {
			if tp.Name() == nil {
				continue
			}
			tpName := tp.Name().Text()
			var rawArg *ast.Node
			if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
				rawArg = tr.TypeArguments.Nodes[i]
			} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
				rawArg = def
			}
			if rawArg != nil {
				childNodes[tpName] = typeNodeBinding{node: rawArg, subst: subst, lit: lit, nodes: nodes}
				if rt := c.resolveTypeNodeInCtx(rawArg, subst, lit, nodes, depth+1); rt != "" && rt != "unknown" {
					childSubst[tpName] = rt
				}
				if tags, okL := c.extractTypeNodeLiteralTags(rawArg, lit, 0); okL && len(tags) > 0 {
					childLit[tpName] = tags
				}
			}
		}
	}
	return ad.Type, childSubst, childLit, childNodes, true
}

func (c *hirCompiler) serializeTypeNodeWithSubst(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) string {
	if n == nil || depth > 16 {
		return ""
	}
	for n.Kind == ast.KindParenthesizedType {
		n = n.AsParenthesizedTypeNode().Type
		if n == nil {
			return ""
		}
	}
	switch n.Kind {
	case ast.KindLiteralType:
		return trimmedNodeText(ast.GetSourceFileOfNode(n), n)
	case ast.KindUnionType:
		ut := n.AsUnionTypeNode()
		if ut.Types == nil {
			return ""
		}
		parts := make([]string, 0, len(ut.Types.Nodes))
		for _, arm := range ut.Types.Nodes {
			parts = append(parts, c.serializeTypeNodeWithSubst(arm, subst, lit, nodes, depth+1))
		}
		return "(" + strings.Join(parts, "|") + ")"
	case ast.KindIntersectionType:
		it := n.AsIntersectionTypeNode()
		if it.Types == nil {
			return ""
		}
		parts := make([]string, 0, len(it.Types.Nodes))
		for _, arm := range it.Types.Nodes {
			parts = append(parts, c.serializeTypeNodeWithSubst(arm, subst, lit, nodes, depth+1))
		}
		return "(" + strings.Join(parts, "&") + ")"
	case ast.KindTupleType:
		tt := n.AsTupleTypeNode()
		var parts []string
		if tt.Elements != nil {
			for _, el := range tt.Elements.Nodes {
				if el.Kind == ast.KindNamedTupleMember {
					nm := el.AsNamedTupleMember()
					q := ""
					if nm.QuestionToken != nil {
						q = "?"
					}
					parts = append(parts, q+c.serializeTypeNodeWithSubst(nm.Type, subst, lit, nodes, depth+1))
				} else if el.Kind == ast.KindOptionalType {
					parts = append(parts, "?"+c.serializeTypeNodeWithSubst(el.AsOptionalTypeNode().Type, subst, lit, nodes, depth+1))
				} else if el.Kind == ast.KindRestType {
					parts = append(parts, "..."+c.serializeTypeNodeWithSubst(el.AsRestTypeNode().Type, subst, lit, nodes, depth+1))
				} else {
					parts = append(parts, c.serializeTypeNodeWithSubst(el, subst, lit, nodes, depth+1))
				}
			}
		}
		return "[" + strings.Join(parts, ",") + "]"
	case ast.KindArrayType:
		return c.serializeTypeNodeWithSubst(n.AsArrayTypeNode().ElementType, subst, lit, nodes, depth+1) + "[]"
	case ast.KindTypeOperator:
		to := n.AsTypeOperatorNode()
		return fmt.Sprintf("op%d(%s)", to.Operator, c.serializeTypeNodeWithSubst(to.Type, subst, lit, nodes, depth+1))
	case ast.KindTypeLiteral:
		tl := n.AsTypeLiteralNode()
		var parts []string
		if tl.Members != nil {
			for _, m := range tl.Members.Nodes {
				if m.Kind == ast.KindPropertySignature {
					ps := m.AsPropertySignatureDeclaration()
					nm, _ := safePropNameText(ps.Name())
					ro := ""
					if m.ModifierFlags()&ast.ModifierFlagsReadonly != 0 {
						ro = "ro:"
					}
					q := ""
					if ps.QuestionToken() != nil {
						q = "?"
					}
					parts = append(parts, ro+nm+q+":"+c.serializeTypeNodeWithSubst(ps.Type, subst, lit, nodes, depth+1))
				} else {
					parts = append(parts, trimmedNodeText(ast.GetSourceFileOfNode(m), m))
				}
			}
		}
		return "{" + strings.Join(parts, ";") + "}"
	case ast.KindTypeReference:
		tr := n.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			nm := tr.TypeName.Text()
			if b, ok := nodes[nm]; ok && b.node != nil {
				return c.serializeTypeNodeWithSubst(b.node, b.subst, b.lit, b.nodes, depth+1)
			}
			if tags, ok := lit[nm]; ok && len(tags) > 0 {
				return "lit(" + strings.Join(tags, "|") + ")"
			}
			if st, ok := subst[nm]; ok && st != "" {
				return st
			}
		}
		nameTxt := trimmedNodeText(ast.GetSourceFileOfNode(n), tr.TypeName)
		if tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0 {
			return nameTxt
		}
		args := make([]string, 0, len(tr.TypeArguments.Nodes))
		for _, ta := range tr.TypeArguments.Nodes {
			args = append(args, c.serializeTypeNodeWithSubst(ta, subst, lit, nodes, depth+1))
		}
		return nameTxt + "<" + strings.Join(args, ",") + ">"
	case ast.KindConditionalType:
		ct := n.AsConditionalTypeNode()
		return "(" + c.serializeTypeNodeWithSubst(ct.CheckType, subst, lit, nodes, depth+1) +
			"?" + c.serializeTypeNodeWithSubst(ct.ExtendsType, subst, lit, nodes, depth+1) +
			":" + c.serializeTypeNodeWithSubst(ct.TrueType, subst, lit, nodes, depth+1) +
			":" + c.serializeTypeNodeWithSubst(ct.FalseType, subst, lit, nodes, depth+1) + ")"
	}
	return trimmedNodeText(ast.GetSourceFileOfNode(n), n)
}

func (c *hirCompiler) expandUnionTypeNodeArms(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) []typeNodeBinding {
	if n == nil || depth > 16 {
		return nil
	}
	for step := 0; step < 12 && n != nil; step++ {
		for n != nil && n.Kind == ast.KindParenthesizedType {
			n = n.AsParenthesizedTypeNode().Type
		}
		if n == nil {
			return nil
		}
		if n.Kind == ast.KindUnionType {
			ut := n.AsUnionTypeNode()
			if ut.Types == nil || len(ut.Types.Nodes) == 0 {
				return nil
			}
			var out []typeNodeBinding
			for _, arm := range ut.Types.Nodes {
				sub := c.expandUnionTypeNodeArms(arm, subst, lit, nodes, depth+1)
				if len(sub) > 0 {
					out = append(out, sub...)
				} else {
					out = append(out, typeNodeBinding{node: arm, subst: subst, lit: lit, nodes: nodes})
				}
			}
			return out
		}
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(n, subst, lit, nodes, depth+step)
		if !expanded || next == n {
			break
		}
		n, subst, lit, nodes = next, ns, nl, nn
	}
	return []typeNodeBinding{{node: n, subst: subst, lit: lit, nodes: nodes}}
}

func (c *hirCompiler) resolveTypeNodeInCtx(n *ast.Node, subst map[string]string, lit map[string][]string, nodes map[string]typeNodeBinding, depth int) string {
	prevLit := c.activeLitSubst
	prevNodes := c.activeTypeNodeSubst
	c.activeLitSubst = lit
	c.activeTypeNodeSubst = nodes
	res := c.resolveTypeNode(n, subst, depth)
	c.activeLitSubst = prevLit
	c.activeTypeNodeSubst = prevNodes
	return res
}

func litTagMatchesExtTag(chk, ext string) bool {
	if chk == ext {
		return true
	}
	if strings.HasPrefix(chk, "en:") && strings.HasPrefix(ext, "n:") && chk[3:] == ext[2:] {
		return true
	}
	if strings.HasPrefix(chk, "n:") && strings.HasPrefix(ext, "en:") && chk[2:] == ext[3:] {
		return true
	}
	return false
}

func litTagMatchesAnyExtTag(chk string, extTags []string) bool {
	for _, et := range extTags {
		if litTagMatchesExtTag(chk, et) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) hirTypeForLitTag(tag, fallbackType string) string {
	switch {
	case strings.HasPrefix(tag, "s:"):
		return "string"
	case strings.HasPrefix(tag, "b:"):
		return "bool"
	case strings.HasPrefix(tag, "en:"):
		if fallbackType != "" && len(splitUnionTopLevel(fallbackType)) == 1 && tsfgScalarTypes[fallbackType] {
			return fallbackType
		}
		raw := tag[3:]
		if bi, ok := new(big.Int).SetString(raw, 10); ok {
			if checkIntLiteralInRange(bi, "i32") {
				return "i32"
			}
			if checkIntLiteralInRange(bi, "i64") {
				return "i64"
			}
		}
		return "f64"
	case strings.HasPrefix(tag, "n:"):
		raw := tag[2:]
		if bi, ok := new(big.Int).SetString(raw, 10); ok {
			if checkIntLiteralInRange(bi, "i32") {
				return "i32"
			}
			if checkIntLiteralInRange(bi, "i64") {
				return "i64"
			}
		}
		return "f64"
	}
	return fallbackType
}

func (c *hirCompiler) hirLitTagExtendsNode(
	tag string,
	checkFallbackType string,
	extNode *ast.Node,
	extSubst map[string]string, extLit map[string][]string, extNodes map[string]typeNodeBinding,
	depth int,
) bool {
	if tag == "" || extNode == nil || depth > 24 {
		return false
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(extNode, extSubst, extLit, extNodes, depth+step)
		if !expanded || next == extNode {
			break
		}
		extNode, extSubst, extLit, extNodes = next, ns, nl, nn
	}
	if extNode == nil {
		return false
	}
	if extNode.Kind == ast.KindUnionType {
		ut := extNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if c.hirLitTagExtendsNode(tag, checkFallbackType, arm, extSubst, extLit, extNodes, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if extTags, okExt := c.extractTypeNodeLiteralTags(extNode, extLit, 0); okExt && len(extTags) > 0 {
		return litTagMatchesAnyExtTag(tag, extTags)
	}
	if strings.HasPrefix(tag, "n:") {
		extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
		return c.hirNumericLitTagFitsType(tag, extT)
	}
	extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
	if strings.HasPrefix(tag, "en:") {
		if checkFallbackType != "" {
			return c.hirTypeExtends(checkFallbackType, extT)
		}
		return false
	}
	if strings.HasPrefix(tag, "s:") {
		return c.hirTypeExtends("string", extT)
	}
	if strings.HasPrefix(tag, "b:") {
		return c.hirTypeExtends("bool", extT)
	}
	return false
}

func (c *hirCompiler) hirTypeNodeExtends(
	checkNode, extNode *ast.Node,
	checkSubst map[string]string, checkLit map[string][]string, checkNodes map[string]typeNodeBinding,
	extSubst map[string]string, extLit map[string][]string, extNodes map[string]typeNodeBinding,
	depth int,
) bool {
	if checkNode == nil || extNode == nil || depth > 24 {
		return false
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(checkNode, checkSubst, checkLit, checkNodes, depth+step)
		if !expanded || next == checkNode {
			break
		}
		checkNode, checkSubst, checkLit, checkNodes = next, ns, nl, nn
	}
	for step := 0; step < 12; step++ {
		next, ns, nl, nn, expanded := c.expandTypeNodeAliasOnce(extNode, extSubst, extLit, extNodes, depth+step)
		if !expanded || next == extNode {
			break
		}
		extNode, extSubst, extLit, extNodes = next, ns, nl, nn
	}
	if checkNode == nil || extNode == nil {
		return false
	}
	if checkNode.Kind == ast.KindUnionType {
		ut := checkNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if !c.hirTypeNodeExtends(arm, extNode, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
					return false
				}
			}
			return true
		}
	}
	if checkTags, okChk := c.extractTypeNodeLiteralTags(checkNode, checkLit, 0); okChk && len(checkTags) > 0 {
		checkFallbackType := ""
		for _, tg := range checkTags {
			if strings.HasPrefix(tg, "en:") {
				checkFallbackType = c.resolveTypeNodeInCtx(checkNode, checkSubst, checkLit, checkNodes, depth+1)
				break
			}
		}
		for _, tg := range checkTags {
			if !c.hirLitTagExtendsNode(tg, checkFallbackType, extNode, extSubst, extLit, extNodes, depth+1) {
				return false
			}
		}
		return true
	}
	if extNode.Kind == ast.KindUnionType {
		ut := extNode.AsUnionTypeNode()
		if ut.Types != nil && len(ut.Types.Nodes) > 0 {
			for _, arm := range ut.Types.Nodes {
				if c.hirTypeNodeExtends(checkNode, arm, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
					return true
				}
			}
			return false
		}
	}
	if extTags, okExt := c.extractTypeNodeLiteralTags(extNode, extLit, 0); okExt && len(extTags) > 0 {
		return false
	}
	unwrapTuple := func(n *ast.Node) (*ast.Node, bool) {
		isRO := false
		if n.Kind == ast.KindTypeOperator && n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			isRO = true
			n = n.AsTypeOperatorNode().Type
			for n != nil && n.Kind == ast.KindParenthesizedType {
				n = n.AsParenthesizedTypeNode().Type
			}
		}
		if n != nil && n.Kind == ast.KindTupleType {
			return n, isRO
		}
		return nil, false
	}
	if cTup, cRO := unwrapTuple(checkNode); cTup != nil {
		if eTup, eRO := unwrapTuple(extNode); eTup != nil {
			if cRO && !eRO {
				return false
			}
			var cElems, eElems []*ast.Node
			if cTup.AsTupleTypeNode().Elements != nil {
				cElems = cTup.AsTupleTypeNode().Elements.Nodes
			}
			if eTup.AsTupleTypeNode().Elements != nil {
				eElems = eTup.AsTupleTypeNode().Elements.Nodes
			}
			hasComplex := false
			for _, el := range cElems {
				if el.Kind == ast.KindRestType || el.Kind == ast.KindOptionalType {
					hasComplex = true
					break
				}
			}
			for _, el := range eElems {
				if el.Kind == ast.KindRestType || el.Kind == ast.KindOptionalType {
					hasComplex = true
					break
				}
			}
			if !hasComplex {
				if len(cElems) != len(eElems) {
					return false
				}
				unwrapElem := func(el *ast.Node) *ast.Node {
					if el.Kind == ast.KindNamedTupleMember {
						return el.AsNamedTupleMember().Type
					}
					return el
				}
				for i := range cElems {
					if !c.hirTypeNodeExtends(unwrapElem(cElems[i]), unwrapElem(eElems[i]), checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
						return false
					}
				}
				return true
			}
		}
	}
	unwrapArray := func(n *ast.Node) (*ast.Node, bool, bool) {
		isRO := false
		if n.Kind == ast.KindTypeOperator && n.AsTypeOperatorNode().Operator == ast.KindReadonlyKeyword {
			isRO = true
			n = n.AsTypeOperatorNode().Type
			for n != nil && n.Kind == ast.KindParenthesizedType {
				n = n.AsParenthesizedTypeNode().Type
			}
		}
		if n == nil {
			return nil, false, false
		}
		if n.Kind == ast.KindArrayType {
			return n.AsArrayTypeNode().ElementType, isRO, true
		}
		if n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				switch tr.TypeName.Text() {
				case "Array":
					return tr.TypeArguments.Nodes[0], isRO, true
				case "ReadonlyArray":
					return tr.TypeArguments.Nodes[0], true, true
				}
			}
		}
		return nil, false, false
	}
	if cElem, cRO, cIsArr := unwrapArray(checkNode); cIsArr {
		if eElem, eRO, eIsArr := unwrapArray(extNode); eIsArr {
			if cRO && !eRO {
				return false
			}
			return c.hirTypeNodeExtends(cElem, eElem, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
		}
	}
	unwrapROWrapper := func(n *ast.Node) (*ast.Node, string) {
		if n != nil && n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 1 && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				nm := tr.TypeName.Text()
				if nm == "Readonly" || nm == "DeepReadonly" {
					return tr.TypeArguments.Nodes[0], nm
				}
			}
		}
		return nil, ""
	}
	if eInner, eWrap := unwrapROWrapper(extNode); eInner != nil {
		if cInner, cWrap := unwrapROWrapper(checkNode); cInner != nil {
			if cWrap == eWrap || (cWrap == "Readonly" && eWrap == "DeepReadonly") {
				return c.hirTypeNodeExtends(cInner, eInner, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
			}
		} else {
			return c.hirTypeNodeExtends(checkNode, eInner, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1)
		}
	}
	if checkNode.Kind == ast.KindTypeLiteral && extNode.Kind == ast.KindTypeLiteral {
		cProps := map[string]*ast.PropertySignatureDeclaration{}
		cOk := true
		if cMems := checkNode.AsTypeLiteralNode().Members; cMems != nil {
			for _, m := range cMems.Nodes {
				if m.Kind != ast.KindPropertySignature {
					cOk = false
					break
				}
				ps := m.AsPropertySignatureDeclaration()
				nm, okN := safePropNameText(ps.Name())
				if !okN || ps.Type == nil {
					cOk = false
					break
				}
				cProps[nm] = ps
			}
		}
		eOk := cOk
		if eOk {
			if eMems := extNode.AsTypeLiteralNode().Members; eMems != nil {
				for _, m := range eMems.Nodes {
					if m.Kind != ast.KindPropertySignature {
						eOk = false
						break
					}
					ep := m.AsPropertySignatureDeclaration()
					nm, okN := safePropNameText(ep.Name())
					if !okN || ep.Type == nil {
						eOk = false
						break
					}
					cp, exists := cProps[nm]
					if !exists {
						if ep.QuestionToken() == nil {
							return false
						}
						continue
					}
					if cp.QuestionToken() != nil && ep.QuestionToken() == nil {
						return false
					}
					if !c.hirTypeNodeExtends(cp.Type, ep.Type, checkSubst, checkLit, checkNodes, extSubst, extLit, extNodes, depth+1) {
						return false
					}
				}
			}
			if eOk {
				return true
			}
		}
	}
	checkT := c.resolveTypeNodeInCtx(checkNode, checkSubst, checkLit, checkNodes, depth+1)
	extT := c.resolveTypeNodeInCtx(extNode, extSubst, extLit, extNodes, depth+1)
	return c.hirTypeExtends(checkT, extT)
}

func (c *hirCompiler) hirNumericLitTagFitsType(tag string, extT string) bool {
	if !strings.HasPrefix(tag, "n:") || extT == "" {
		return false
	}
	raw := tag[2:]
	bi, isExactInt := new(big.Int).SetString(raw, 10)
	for _, arm := range splitUnionTopLevel(extT) {
		if arm == "unknown" {
			return true
		}
		if td := c.typeByID[arm]; td != nil && td.Kind == "struct_lit" && len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return true
		}
		if !tsfgScalarTypes[arm] || arm == "bool" {
			continue
		}
		if arm == "f16" || arm == "f32" || arm == "f64" {
			neg := strings.HasPrefix(raw, "-")
			magRaw := raw
			if neg {
				magRaw = raw[1:]
			} else if strings.HasPrefix(magRaw, "+") {
				magRaw = magRaw[1:]
			}
			if _, _, ok := parseFloatLiteralToTarget(magRaw, neg, arm); ok {
				return true
			}
			continue
		}
		if isExactInt {
			if _, isIntScalar := tsfgIntScalars[arm]; isIntScalar {
				if checkIntLiteralInRange(bi, arm) {
					return true
				}
			}
			continue
		}
		if mag, _, valid := estimateDecimalMag(raw); valid && mag > 30 {
			continue
		}
		if r, okR := new(big.Rat).SetString(raw); okR && r.IsInt() {
			if checkIntLiteralInRange(r.Num(), arm) {
				return true
			}
		}
	}
	return false
}

func formatExactNumericLitTag(raw string, neg bool) (string, bool) {
	if bi, ok := parseExactIntLiteral(raw, neg); ok {
		return "n:" + bi.String(), true
	}
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "_", "")
	if cleaned == "" {
		return "", false
	}
	if neg {
		cleaned = "-" + cleaned
	}
	if mag, isZero, valid := estimateDecimalMag(cleaned); valid {
		if isZero {
			return "n:0", true
		}
		if mag <= 16 && mag >= 0 {
			if r, okR := new(big.Rat).SetString(cleaned); okR && r.IsInt() {
				return "n:" + r.Num().String(), true
			}
		}
	}
	return "n:" + cleaned, true
}

func (c *hirCompiler) extractTypeNodeLiteralTags(node *ast.Node, litSubst map[string][]string, depth int) ([]string, bool) {
	if node == nil || depth > 12 {
		return nil, false
	}
	for node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
		if node == nil {
			return nil, false
		}
	}
	switch node.Kind {
	case ast.KindLiteralType:
		lt := node.AsLiteralTypeNode()
		if lt.Literal == nil {
			return nil, false
		}
		switch lt.Literal.Kind {
		case ast.KindStringLiteral:
			return []string{"s:" + lt.Literal.Text()}, true
		case ast.KindTrueKeyword:
			return []string{"b:true"}, true
		case ast.KindFalseKeyword:
			return []string{"b:false"}, true
		case ast.KindNumericLiteral:
			raw := scanner.GetTextOfNode(lt.Literal)
			if raw == "" {
				raw = lt.Literal.Text()
			}
			if tg, ok := formatExactNumericLitTag(raw, false); ok {
				return []string{tg}, true
			}
		case ast.KindPrefixUnaryExpression:
			pue := lt.Literal.AsPrefixUnaryExpression()
			if pue.Operand != nil && pue.Operand.Kind == ast.KindNumericLiteral && (pue.Operator == ast.KindMinusToken || pue.Operator == ast.KindPlusToken) {
				raw := scanner.GetTextOfNode(pue.Operand)
				if raw == "" {
					raw = pue.Operand.Text()
				}
				if tg, ok := formatExactNumericLitTag(raw, pue.Operator == ast.KindMinusToken); ok {
					return []string{tg}, true
				}
			}
		}
	case ast.KindUnionType:
		ut := node.AsUnionTypeNode()
		if ut.Types == nil || len(ut.Types.Nodes) == 0 {
			return nil, false
		}
		seen := map[string]bool{}
		var out []string
		for _, arm := range ut.Types.Nodes {
			armTags, ok := c.extractTypeNodeLiteralTags(arm, litSubst, depth+1)
			if !ok || len(armTags) == 0 {
				return nil, false
			}
			for _, tg := range armTags {
				if !seen[tg] {
					seen[tg] = true
					out = append(out, tg)
				}
			}
		}
		sort.Strings(out)
		return out, len(out) > 0
	case ast.KindConditionalType:
		ct := node.AsConditionalTypeNode()
		checkNode := ct.CheckType
		for checkNode != nil && checkNode.Kind == ast.KindParenthesizedType {
			checkNode = checkNode.AsParenthesizedTypeNode().Type
		}
		nakedTP := ""
		if checkNode != nil && checkNode.Kind == ast.KindTypeReference {
			tr := checkNode.AsTypeReferenceNode()
			if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
				if _, ok := litSubst[tr.TypeName.Text()]; ok {
					nakedTP = tr.TypeName.Text()
				}
			}
		}
		checkTags, okCheck := c.extractTypeNodeLiteralTags(ct.CheckType, litSubst, depth+1)
		extTags, okExt := c.extractTypeNodeLiteralTags(ct.ExtendsType, litSubst, depth+1)
		if okCheck && okExt {
			if nakedTP != "" {
				seen := map[string]bool{}
				var out []string
				for _, tg := range checkTags {
					armLit := map[string][]string{}
					for k, v := range litSubst {
						armLit[k] = v
					}
					armLit[nakedTP] = []string{tg}
					branch := ct.FalseType
					if litTagMatchesAnyExtTag(tg, extTags) {
						branch = ct.TrueType
					}
					if branch == nil || branch.Kind == ast.KindNeverKeyword {
						continue
					}
					if bTags, okB := c.extractTypeNodeLiteralTags(branch, armLit, depth+1); okB {
						for _, bt := range bTags {
							if !seen[bt] {
								seen[bt] = true
								out = append(out, bt)
							}
						}
					} else {
						return nil, false
					}
				}
				sort.Strings(out)
				return out, true
			}
			allIn := true
			for _, tg := range checkTags {
				if !litTagMatchesAnyExtTag(tg, extTags) {
					allIn = false
					break
				}
			}
			branch := ct.FalseType
			if allIn {
				branch = ct.TrueType
			}
			if branch == nil || branch.Kind == ast.KindNeverKeyword {
				return nil, true
			}
			return c.extractTypeNodeLiteralTags(branch, litSubst, depth+1)
		}
		if okCheck && !okExt && allBareNumericLitTags(checkTags) && c != nil {
			extT := c.resolveTypeNode(ct.ExtendsType, c.activeTypeSubst, depth+1)
			if nakedTP != "" {
				seen := map[string]bool{}
				var out []string
				for _, tg := range checkTags {
					armLit := map[string][]string{}
					for k, v := range litSubst {
						armLit[k] = v
					}
					armLit[nakedTP] = []string{tg}
					branch := ct.FalseType
					if c.hirNumericLitTagFitsType(tg, extT) {
						branch = ct.TrueType
					}
					if branch == nil || branch.Kind == ast.KindNeverKeyword {
						continue
					}
					if bTags, okB := c.extractTypeNodeLiteralTags(branch, armLit, depth+1); okB {
						for _, bt := range bTags {
							if !seen[bt] {
								seen[bt] = true
								out = append(out, bt)
							}
						}
					} else {
						return nil, false
					}
				}
				sort.Strings(out)
				return out, true
			}
			allIn := true
			for _, tg := range checkTags {
				if !c.hirNumericLitTagFitsType(tg, extT) {
					allIn = false
					break
				}
			}
			branch := ct.FalseType
			if allIn {
				branch = ct.TrueType
			}
			if branch == nil || branch.Kind == ast.KindNeverKeyword {
				return nil, true
			}
			return c.extractTypeNodeLiteralTags(branch, litSubst, depth+1)
		}
		return nil, false
	case ast.KindTypeOperator:
		if node.AsTypeOperatorNode().Operator == ast.KindKeyOfKeyword && c != nil {
			targetT := c.resolveTypeNode(node.AsTypeOperatorNode().Type, c.activeTypeSubst, depth+1)
			if keys, _, _, ok := c.extractHirTypeKeys(targetT); ok && len(keys) > 0 {
				out := make([]string, len(keys))
				for i, k := range keys {
					out[i] = "s:" + k
				}
				sort.Strings(out)
				return out, true
			}
		}
	case ast.KindTypeReference:
		tr := node.AsTypeReferenceNode()
		if (tr.TypeArguments == nil || len(tr.TypeArguments.Nodes) == 0) && tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier {
			if tags := litSubst[tr.TypeName.Text()]; len(tags) > 0 {
				return tags, true
			}
		}
		if tr.TypeArguments != nil && len(tr.TypeArguments.Nodes) == 2 {
			nm := entityNameText(tr.TypeName)
			if nm == "Exclude" || nm == "Extract" {
				tTags, okT := c.extractTypeNodeLiteralTags(tr.TypeArguments.Nodes[0], litSubst, depth+1)
				uTags, okU := c.extractTypeNodeLiteralTags(tr.TypeArguments.Nodes[1], litSubst, depth+1)
				if okT && okU {
					uSet := map[string]bool{}
					for _, tg := range uTags {
						uSet[tg] = true
					}
					var out []string
					for _, tg := range tTags {
						inU := uSet[tg]
						if (nm == "Exclude" && !inU) || (nm == "Extract" && inU) {
							out = append(out, tg)
						}
					}
					sort.Strings(out)
					return out, true
				}
			}
		}
		if c != nil && c.check != nil && tr.TypeName != nil {
			if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(tr.TypeName)); sym != nil {
				if aliasDecl, ok := c.typeAliases[sym]; ok && aliasDecl != nil {
					ad := aliasDecl.AsTypeAliasDeclaration()
					nextLit := map[string][]string{}
					nextTypeSubst := map[string]string{}
					if ad.TypeParameters != nil {
						for i, tp := range ad.TypeParameters.Nodes {
							if tp.Name() == nil {
								continue
							}
							var rawArg *ast.Node
							if tr.TypeArguments != nil && i < len(tr.TypeArguments.Nodes) {
								rawArg = tr.TypeArguments.Nodes[i]
							} else if def := tp.AsTypeParameterDeclaration().DefaultType; def != nil {
								rawArg = def
							}
							if rawArg != nil {
								if tags, okArg := c.extractTypeNodeLiteralTags(rawArg, litSubst, depth+1); okArg && len(tags) > 0 {
									nextLit[tp.Name().Text()] = tags
								}
								if rt := c.resolveTypeNode(rawArg, c.activeTypeSubst, depth+1); rt != "" && rt != "unknown" {
									nextTypeSubst[tp.Name().Text()] = rt
								}
							}
						}
					}
					prevTS := c.activeTypeSubst
					c.activeTypeSubst = nextTypeSubst
					tags, okBody := c.extractTypeNodeLiteralTags(ad.Type, nextLit, depth+1)
					c.activeTypeSubst = prevTS
					if okBody {
						return tags, true
					}
				}
			}
			// Fallback to checker type for `const enum` / enum member literal types (`Kind.A`, `Kind.B`).
			if ct := c.check.GetTypeFromTypeNode(node); ct != nil {
				if tags, okCT := checkerTypeLiteralTagsWithCheck(c.check, ct); okCT && len(tags) > 0 {
					return tags, true
				}
			}
		}
	}
	return nil, false
}

func (c *hirCompiler) recordSingleFieldLiterals(typeID, fieldName string, tags []string) {
	if typeID == "" || fieldName == "" {
		return
	}
	if len(tags) == 0 {
		if c.typeFieldHasNonLit[typeID] == nil {
			c.typeFieldHasNonLit[typeID] = map[string]bool{}
		}
		c.typeFieldHasNonLit[typeID][fieldName] = true
		return
	}
	if c.typeFieldLiterals[typeID] == nil {
		c.typeFieldLiterals[typeID] = map[string]map[string]bool{}
	}
	if c.typeFieldLiterals[typeID][fieldName] == nil {
		c.typeFieldLiterals[typeID][fieldName] = map[string]bool{}
	}
	for _, tg := range tags {
		c.typeFieldLiterals[typeID][fieldName][tg] = true
	}
}

func (c *hirCompiler) recordTypeFieldLiterals(typeID string, fields []tsfgHirField, fieldLits map[string][]string) {
	for _, f := range fields {
		c.recordSingleFieldLiterals(typeID, f.Name, fieldLits[f.Name])
	}
}

func (c *hirCompiler) copyTypeFieldLiterals(dstID, srcID string) {
	if dstID == "" || srcID == "" || dstID == srcID {
		return
	}
	if nonLits := c.typeFieldHasNonLit[srcID]; len(nonLits) > 0 {
		if c.typeFieldHasNonLit[dstID] == nil {
			c.typeFieldHasNonLit[dstID] = map[string]bool{}
		}
		for fname, v := range nonLits {
			if v {
				c.typeFieldHasNonLit[dstID][fname] = true
			}
		}
	}
	if lits := c.typeFieldLiterals[srcID]; len(lits) > 0 {
		if c.typeFieldLiterals[dstID] == nil {
			c.typeFieldLiterals[dstID] = map[string]map[string]bool{}
		}
		for fname, tags := range lits {
			if len(tags) == 0 {
				continue
			}
			if c.typeFieldLiterals[dstID][fname] == nil {
				c.typeFieldLiterals[dstID][fname] = map[string]bool{}
			}
			for tg, v := range tags {
				if v {
					c.typeFieldLiterals[dstID][fname][tg] = true
				}
			}
		}
	}
}

// newLspHirResolver creates a read-only hirCompiler sharing the caller's Program, fileMap, and Checker
// with diagnostics suppressed, so LSP hover, completion, signatureHelp, and documentSymbol share the
// exact same canonical HIR type-resolution and expression-inference core as the compiler.
func newLspHirResolver(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, check *checker.Checker, files []inputFile, rootPath string, lowerBodies bool) *hirCompiler {
	if prog == nil || check == nil {
		return nil
	}
	c := newHirCompiler(ctx, prog, fileMap, tsfgHirRequest{RootFile: rootPath, Files: files}, rootPath, true)
	c.check = check
	for _, sf := range c.allNonPrelude {
		if synDs := prog.GetSyntacticDiagnostics(ctx, sf); len(synDs) > 0 {
			c.synDiagsByFile[sf.FileName()] = synDs
		}
	}
	c.runSpeculative(func() {
		c.indexUserDeclarations()
		if lowerBodies {
			c.prescanAllCaptures()
			c.lowerAllDeclarations()
			return
		}
		c.checkAllClassHeritageCycles()
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", true)
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateFuncHeadersOnly(sf, sf.Statements.Nodes, "")
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateClassOrInterfaceHeaders(sf, sf.Statements.Nodes, "", false)
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", true)
			}
		}
		for _, sf := range c.allNonPrelude {
			if sf.Statements != nil {
				c.populateGlobalHeadersOnly(sf, sf.Statements.Nodes, "", false)
			}
		}
		c.preInferAllReturnTypes()
	})
	return c
}

func (c *hirCompiler) lspBuildLexicalScope(sf *ast.SourceFile, anchor *ast.Node) *hirScope {
	fb := &hirFnBuild{
		file:      sf,
		typeSubst: map[string]string{},
		effects:   map[string]bool{},
		directCalls: map[string]bool{},
	}
	// Collect lexical ancestors outermost -> innermost so inner declarations shadow outer ones.
	var ancestors []*ast.Node
	for cur := anchor; cur != nil; cur = cur.Parent {
		ancestors = append(ancestors, cur)
	}
	slices.Reverse(ancestors)

	scope := newHirScope(nil, fb, false)
	anchorPos := 0
	if anchor != nil {
		anchorPos = anchor.Pos()
	}

	var declareBinding func(nameNode *ast.Node, typ string)
	declareBinding = func(nameNode *ast.Node, typ string) {
		if nameNode == nil || typ == "" {
			return
		}
		switch nameNode.Kind {
		case ast.KindIdentifier:
			sym := c.resolveSymbol(c.check.GetSymbolAtLocation(nameNode))
			scope.declare(sym, nameNode.Text(), typ, true)
		case ast.KindArrayBindingPattern:
			cleanT := removeNullishUnion(typ)
			elems, _, _ := parseTupleOrEmpty(cleanT)
			elemT, _ := extractIndexableElem(cleanT)
			abp := nameNode.AsBindingPattern()
			if abp.Elements != nil {
				for idx, el := range abp.Elements.Nodes {
					if el.Kind != ast.KindBindingElement {
						continue
					}
					be := el.AsBindingElement()
					et := elemT
					if idx < len(elems) {
						et = elems[idx]
					}
					if be.Initializer != nil {
						if et != "" && et != "unknown" {
							et = removeUndefinedUnion(et)
						} else {
							et = c.inferExprHirType(be.Initializer, scope)
						}
					}
					if et != "" && et != "unknown" && be.Name() != nil {
						declareBinding(be.Name(), et)
					}
				}
			}
		case ast.KindObjectBindingPattern:
			cleanT := removeNullishUnion(typ)
			obp := nameNode.AsBindingPattern()
			if obp.Elements != nil {
				for _, el := range obp.Elements.Nodes {
					if el.Kind != ast.KindBindingElement {
						continue
					}
					be := el.AsBindingElement()
					propName := ""
					if be.PropertyName != nil {
						propName, _ = safePropNameText(be.PropertyName)
					} else if be.Name() != nil && be.Name().Kind == ast.KindIdentifier {
						propName = be.Name().Text()
					}
					if propName == "" || be.Name() == nil {
						continue
					}
					ft, _ := c.resolveMemberField(cleanT, propName)
					if be.Initializer != nil {
						if ft != "" && ft != "unknown" {
							ft = removeUndefinedUnion(ft)
						} else {
							ft = c.inferExprHirType(be.Initializer, scope)
						}
					}
					if ft != "" && ft != "unknown" {
						declareBinding(be.Name(), ft)
					}
				}
			}
		}
	}

	declareParams := func(params *ast.NodeList) {
		for _, p := range runtimeParamNodes(params) {
			pd := p.AsParameterDeclaration()
			pt := ""
			if pd.Type != nil {
				pt = c.resolveTypeNode(pd.Type, fb.typeSubst, 0)
			} else if pd.Initializer != nil {
				pt = c.inferExprHirType(pd.Initializer, scope)
			}
			if pd.QuestionToken != nil && pt != "" {
				pt = addUndefinedUnion(pt)
			}
			declareBinding(pd.Name(), pt)
		}
	}

	declareVarList := func(vdl *ast.VariableDeclarationList, limitPos int) {
		if vdl == nil || vdl.Declarations == nil {
			return
		}
		for _, d := range vdl.Declarations.Nodes {
			if limitPos > 0 && d.Pos() >= limitPos {
				break
			}
			vd := d.AsVariableDeclaration()
			vt := ""
			if vd.Type != nil {
				vt = c.resolveTypeNode(vd.Type, fb.typeSubst, 0)
			} else if vd.Initializer != nil {
				vt = c.inferExprHirType(vd.Initializer, scope)
			}
			declareBinding(vd.Name(), vt)
		}
	}

	for _, anc := range ancestors {
		switch anc.Kind {
		case ast.KindClassDeclaration:
			cd := anc.AsClassDeclaration()
			if cd.TypeParameters != nil {
				for _, tp := range cd.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			if cd.Name() != nil {
				if sym := c.resolveSymbol(c.check.GetSymbolAtLocation(cd.Name())); sym != nil {
					if td := c.typeBySym[sym]; td != nil {
						fb.ownerClass = td.ID
						scope.declare(nil, "this", td.ID, false)
					} else if genTD := c.lspBuildGenericClassTemplate(sf, anc, fb.typeSubst, scope); genTD != nil {
						fb.ownerClass = genTD.ID
						scope.declare(nil, "this", genTD.ID, false)
					}
				}
			}
		case ast.KindFunctionDeclaration:
			fb.ownerClass = ""
			delete(scope.byName, "this")
			fd := anc.AsFunctionDeclaration()
			if fd.TypeParameters != nil {
				for _, tp := range fd.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(fd.Parameters)
		case ast.KindMethodDeclaration:
			md := anc.AsMethodDeclaration()
			if hasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
			if md.TypeParameters != nil {
				for _, tp := range md.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(md.Parameters)
		case ast.KindConstructor:
			declareParams(anc.AsConstructorDeclaration().Parameters)
		case ast.KindGetAccessor:
			if hasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
		case ast.KindSetAccessor:
			if hasStaticModifier(anc) || (anc.Parent != nil && anc.Parent.Kind == ast.KindObjectLiteralExpression) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
			declareParams(anc.AsSetAccessorDeclaration().Parameters)
		case ast.KindPropertyDeclaration:
			if hasStaticModifier(anc) {
				fb.ownerClass = ""
				delete(scope.byName, "this")
			}
		case ast.KindClassStaticBlockDeclaration:
			fb.ownerClass = ""
			delete(scope.byName, "this")
		case ast.KindArrowFunction:
			af := anc.AsArrowFunction()
			if af.TypeParameters != nil {
				for _, tp := range af.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(af.Parameters)
		case ast.KindFunctionExpression:
			fb.ownerClass = ""
			delete(scope.byName, "this")
			fe := anc.AsFunctionExpression()
			if fe.TypeParameters != nil {
				for _, tp := range fe.TypeParameters.Nodes {
					if tp.Name() != nil {
						fb.typeSubst[tp.Name().Text()] = tp.Name().Text()
					}
				}
			}
			declareParams(fe.Parameters)
		case ast.KindForOfStatement:
			fos := anc.AsForInOrOfStatement()
			if fos.Initializer != nil && fos.Initializer.Kind == ast.KindVariableDeclarationList && fos.Expression != nil {
				iterT := removeNullishUnion(c.inferExprHirType(fos.Expression, scope))
				elemT := ""
				if qArg, ok := parseGenericTypeArg(iterT, "Query"); ok {
					qParts := parseTupleTypes(qArg)
					if len(qParts) == 0 {
						qParts = []string{qArg}
					}
					rowElems := make([]string, 0, len(qParts))
					for _, qp := range qParts {
						if rArg, okR := parseGenericTypeArg(qp, "Read"); okR {
							rowElems = append(rowElems, c.makeDeepReadonlyType(rArg, 0))
						} else if wArg, okW := parseGenericTypeArg(qp, "Write"); okW {
							rowElems = append(rowElems, wArg)
						} else {
							rowElems = append(rowElems, qp)
						}
					}
					elemT = "[" + strings.Join(rowElems, ",") + "]"
				} else if el, ok := extractIndexableElem(iterT); ok {
					elemT = el
				} else if k, v, ok := parseTwoGenericTypeArgs(iterT, "Map"); ok {
					elemT = "[" + k + "," + v + "]"
				} else if k, v, ok := parseTwoGenericTypeArgs(iterT, "ReadonlyMap"); ok {
					elemT = "[" + k + "," + v + "]"
				} else if el, ok := parseGenericTypeArg(iterT, "Set"); ok {
					elemT = el
				} else if el, ok := parseGenericTypeArg(iterT, "ReadonlySet"); ok {
					elemT = el
				} else if iterT == "string" {
					elemT = "string"
				}
				if elemT != "" {
					vdl := fos.Initializer.AsVariableDeclarationList()
					if vdl.Declarations != nil && len(vdl.Declarations.Nodes) > 0 {
						declareBinding(vdl.Declarations.Nodes[0].AsVariableDeclaration().Name(), elemT)
					}
				}
			}
		case ast.KindForStatement:
			fs := anc.AsForStatement()
			if fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList {
				declareVarList(fs.Initializer.AsVariableDeclarationList(), anchorPos)
			}
		case ast.KindBlock:
			blk := anc.AsBlock()
			if blk.Statements != nil {
				for _, st := range blk.Statements.Nodes {
					if anchorPos > 0 && st.Pos() >= anchorPos {
						break
					}
					if st.Kind == ast.KindVariableStatement {
						declareVarList(st.AsVariableStatement().DeclarationList.AsVariableDeclarationList(), anchorPos)
					}
				}
			}
		}
	}
	return scope
}

func (c *hirCompiler) lspBuildGenericClassTemplate(sf *ast.SourceFile, clsNode *ast.Node, typeSubst map[string]string, scope *hirScope) *tsfgHirTypeDecl {
	if c == nil || sf == nil || clsNode == nil || clsNode.Kind != ast.KindClassDeclaration {
		return nil
	}
	cd := clsNode.AsClassDeclaration()
	if cd.Name() == nil {
		return nil
	}
	clsName := cd.Name().Text()
	var tpNames []string
	var keyArgs []string
	localSubst := map[string]string{}
	for k, v := range typeSubst {
		localSubst[k] = v
	}
	if cd.TypeParameters != nil {
		for _, tp := range cd.TypeParameters.Nodes {
			if tp.Name() != nil {
				tn := tp.Name().Text()
				tpNames = append(tpNames, tn)
				if v, ok := localSubst[tn]; ok && v != "" {
					keyArgs = append(keyArgs, v)
				} else {
					localSubst[tn] = tn
					keyArgs = append(keyArgs, tn)
				}
			}
		}
	}
	displayName := clsName
	if len(keyArgs) > 0 {
		displayName = clsName + "<" + strings.Join(keyArgs, ", ") + ">"
	}
	genID := fmt.Sprintf("lsp_gen:%s:%s", sf.FileName(), displayName)
	if c.lspActiveTemplates[genID] {
		c.lspHitActiveTemplate++
		return c.typeByID[genID]
	}
	if existing := c.typeByID[genID]; existing != nil && !c.lspIncompleteTemplates[genID] {
		return existing
	}
	prevTD := c.typeByID[genID]
	prevQueryActive := c.lspQueryActive
	c.lspQueryActive = true
	defer func() { c.lspQueryActive = prevQueryActive }()
	td := &tsfgHirTypeDecl{
		ID:         genID,
		Name:       displayName,
		Kind:       "class",
		ModulePath: sf.FileName(),
	}
	prevFieldType := func(name string) string {
		if prevTD == nil {
			return "unknown"
		}
		for _, f := range prevTD.Fields {
			if f.Name == name && f.Type != "" && f.Type != "unknown" {
				return f.Type
			}
		}
		return "unknown"
	}
	prevMethodRet := func(name, kind string) string {
		if prevTD == nil {
			return "unknown"
		}
		for _, m := range prevTD.Methods {
			if m.Name == name && m.Kind == kind && m.ReturnType != "" && m.ReturnType != "unknown" {
				return m.ReturnType
			}
		}
		return "unknown"
	}
	c.typeByID[genID] = td
	c.populatedType[genID] = true
	if c.lspIncompleteTemplates == nil {
		c.lspIncompleteTemplates = map[string]bool{}
	}
	if c.lspActiveTemplates == nil {
		c.lspActiveTemplates = map[string]bool{}
	}
	c.lspIncompleteTemplates[genID] = true
	c.lspActiveTemplates[genID] = true
	defer delete(c.lspActiveTemplates, genID)
	activeHitsBefore := c.lspHitActiveTemplate

	// Copy inherited fields/methods if `extends Base<...>` is present.
	if cd.HeritageClauses != nil {
		for _, hc := range cd.HeritageClauses.Nodes {
			clause := hc.AsHeritageClause()
			if clause.Token != ast.KindExtendsKeyword || clause.Types == nil || len(clause.Types.Nodes) == 0 {
				continue
			}
			ewt := clause.Types.Nodes[0].AsExpressionWithTypeArguments()
			if ewt.Expression == nil {
				continue
			}
			baseSym := c.resolveSymbol(c.check.GetSymbolAtLocation(ewt.Expression))
			if baseSym == nil {
				continue
			}
			if baseTD := c.typeBySym[baseSym]; baseTD != nil {
				c.ensureTypePopulated(baseTD)
				if c.canAssignBaseClass(td.ID, baseTD.ID) {
					td.BaseClass = baseTD.ID
					td.Fields = append(td.Fields, baseTD.Fields...)
					td.Methods = append(td.Methods, baseTD.Methods...)
				}
			} else if baseDecl := c.classDecls[baseSym]; baseDecl != nil && baseDecl != clsNode {
				baseSF := ast.GetSourceFileOfNode(baseDecl)
				baseSubst := map[string]string{}
				if bcd := baseDecl.AsClassDeclaration(); bcd.TypeParameters != nil {
					for i, btp := range bcd.TypeParameters.Nodes {
						if btp.Name() == nil {
							continue
						}
						if ewt.TypeArguments != nil && i < len(ewt.TypeArguments.Nodes) {
							baseSubst[btp.Name().Text()] = c.resolveTypeNode(ewt.TypeArguments.Nodes[i], localSubst, 0)
						} else if def := btp.AsTypeParameterDeclaration().DefaultType; def != nil {
							baseSubst[btp.Name().Text()] = c.resolveTypeNode(def, baseSubst, 0)
						} else {
							baseSubst[btp.Name().Text()] = btp.Name().Text()
						}
					}
				}
				if baseGen := c.lspBuildGenericClassTemplate(baseSF, baseDecl, baseSubst, scope); baseGen != nil && c.canAssignBaseClass(td.ID, baseGen.ID) {
					td.BaseClass = baseGen.ID
					td.Fields = append(td.Fields, baseGen.Fields...)
					td.Methods = append(td.Methods, baseGen.Methods...)
				}
			}
		}
	}

	addOrReplaceField := func(name, ty string, readonly, optional bool) {
		if name == "" {
			return
		}
		if ty == "" {
			ty = "unknown"
		}
		for i := range td.Fields {
			if td.Fields[i].Name == name {
				td.Fields[i].Type = ty
				td.Fields[i].Readonly = readonly
				td.Fields[i].Optional = optional
				return
			}
		}
		td.Fields = append(td.Fields, tsfgHirField{
			Name:     name,
			Type:     ty,
			Readonly: readonly,
			Optional: optional,
		})
	}
	addOrReplaceMethod := func(slot tsfgHirMethodSlot) int {
		for i := range td.Methods {
			if td.Methods[i].Name == slot.Name && td.Methods[i].Kind == slot.Kind {
				td.Methods[i] = slot
				return i
			}
		}
		td.Methods = append(td.Methods, slot)
		return len(td.Methods) - 1
	}
	clsFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: localSubst, effects: map[string]bool{}}
	clsScope := newHirScope(nil, clsFB, false)
	clsScope.declare(nil, "this", genID, false)

	type pendingFieldInfer struct {
		name     string
		init     *ast.Node
		readonly bool
		optional bool
	}
	var pendingFields []pendingFieldInfer
	type pendingMethodInfer struct {
		node    *ast.Node
		body    *ast.Node
		params  *ast.NodeList
		tps     *ast.NodeList
		slotIdx int
	}
	var pendingInfers []pendingMethodInfer
	if cd.Members != nil {
		// Pass 1a: Register all explicitly typed fields and constructor parameter properties first.
		for _, m := range cd.Members.Nodes {
			if hasStaticModifier(m) {
				continue
			}
			switch m.Kind {
			case ast.KindPropertyDeclaration:
				pd := m.AsPropertyDeclaration()
				fname, ok := safePropNameText(pd.Name())
				if !ok {
					continue
				}
				fname = classMemberKey(clsNode, fname)
				if pd.Type != nil {
					ft := c.resolveTypeNode(pd.Type, localSubst, 0)
					if pd.QuestionToken() != nil {
						ft = addUndefinedUnion(ft)
					}
					addOrReplaceField(fname, ft, hasReadonlyModifier(m), pd.QuestionToken() != nil)
				} else if pd.Initializer != nil {
					addOrReplaceField(fname, prevFieldType(fname), hasReadonlyModifier(m), pd.QuestionToken() != nil)
					pendingFields = append(pendingFields, pendingFieldInfer{
						name: fname, init: pd.Initializer, readonly: hasReadonlyModifier(m), optional: pd.QuestionToken() != nil,
					})
				} else {
					addOrReplaceField(fname, prevFieldType(fname), hasReadonlyModifier(m), pd.QuestionToken() != nil)
				}
			case ast.KindConstructor:
				ctor := m.AsConstructorDeclaration()
				if ctor.Parameters != nil {
					for _, p := range ctor.Parameters.Nodes {
						if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier == 0 {
							continue
						}
						pd := p.AsParameterDeclaration()
						if pd.Name() == nil || pd.Name().Kind != ast.KindIdentifier {
							continue
						}
						if pd.Type != nil {
							ft := c.resolveTypeNode(pd.Type, localSubst, 0)
							if pd.QuestionToken != nil {
								ft = addUndefinedUnion(ft)
							}
							addOrReplaceField(pd.Name().Text(), ft, hasReadonlyModifier(p), pd.QuestionToken != nil)
						} else if pd.Initializer != nil {
							addOrReplaceField(pd.Name().Text(), prevFieldType(pd.Name().Text()), hasReadonlyModifier(p), pd.QuestionToken != nil)
							pendingFields = append(pendingFields, pendingFieldInfer{
								name: pd.Name().Text(), init: pd.Initializer, readonly: hasReadonlyModifier(p), optional: pd.QuestionToken != nil,
							})
						} else {
							addOrReplaceField(pd.Name().Text(), prevFieldType(pd.Name().Text()), hasReadonlyModifier(p), pd.QuestionToken != nil)
						}
					}
				}
			}
		}
		// Pass 2: Register getters and methods before running the combined field+method fixed-point loop.
		for _, m := range cd.Members.Nodes {
			if hasStaticModifier(m) {
				continue
			}
			switch m.Kind {
			case ast.KindGetAccessor:
				ga := m.AsGetAccessorDeclaration()
				gname, ok := safePropNameText(ga.Name())
				if !ok {
					continue
				}
				gname = classMemberKey(clsNode, gname)
				rt := prevMethodRet(gname, "getter")
				if ga.Type != nil {
					rt = c.resolveTypeNode(ga.Type, localSubst, 0)
				}
				idx := addOrReplaceMethod(tsfgHirMethodSlot{
					Name:       gname,
					Kind:       "getter",
					ReturnType: rt,
				})
				if ga.Type == nil && ga.Body != nil {
					pendingInfers = append(pendingInfers, pendingMethodInfer{node: m, body: ga.Body, slotIdx: idx})
				}
			case ast.KindMethodDeclaration:
				md := m.AsMethodDeclaration()
				mname, ok := safePropNameText(md.Name())
				if !ok {
					continue
				}
				mname = classMemberKey(clsNode, mname)
				mSubst := map[string]string{}
				for k, v := range localSubst {
					mSubst[k] = v
				}
				if md.TypeParameters != nil {
					for _, tp := range md.TypeParameters.Nodes {
						if tp.Name() != nil {
							mSubst[tp.Name().Text()] = tp.Name().Text()
						}
					}
				}
				mInitFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: mSubst, effects: map[string]bool{}}
				mInitScope := newHirScope(nil, mInitFB, false)
				mInitScope.declare(nil, "this", genID, false)
				var pTypes []string
				for _, p := range runtimeParamNodes(md.Parameters) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, mSubst, 0)
					} else if pd.Initializer != nil {
						pt = c.inferExprHirType(pd.Initializer, mInitScope)
					}
					pTypes = append(pTypes, pt)
				}
				rt := prevMethodRet(mname, "method")
				if md.Type != nil {
					rt = c.resolveTypeNode(md.Type, mSubst, 0)
				}
				idx := addOrReplaceMethod(tsfgHirMethodSlot{
					Name:       mname,
					Kind:       "method",
					Optional:   m.QuestionToken() != nil,
					ParamTypes: pTypes,
					ReturnType: rt,
				})
				if md.Type == nil && md.Body != nil {
					pendingInfers = append(pendingInfers, pendingMethodInfer{
						node: m, body: md.Body, params: md.Parameters, tps: md.TypeParameters, slotIdx: idx,
					})
				}
			}
		}
	}
	// Pass 3: Combined fixed-point inference over unannotated field initializers and unannotated methods/getters.
	skippedActive := false
	if len(pendingFields) > 0 || len(pendingInfers) > 0 {
		if c.lspInferringNodes == nil {
			c.lspInferringNodes = map[*ast.Node]bool{}
		}
		maxPasses := len(pendingFields) + len(pendingInfers) + 2
		for pass := 0; pass < maxPasses; pass++ {
			progressed := false
			for _, pf := range pendingFields {
				ft := c.inferExprHirType(pf.init, clsScope)
				if pf.optional && ft != "" {
					ft = addUndefinedUnion(ft)
				}
				if ft != "" && ft != "unknown" {
					for i := range td.Fields {
						if td.Fields[i].Name == pf.name && td.Fields[i].Type != ft {
							td.Fields[i].Type = ft
							progressed = true
							break
						}
					}
				}
			}
			for _, pm := range pendingInfers {
				if c.lspInferringNodes[pm.node] {
					skippedActive = true
					continue
				}
				c.lspInferringNodes[pm.node] = true
				mSubst := map[string]string{}
				for k, v := range localSubst {
					mSubst[k] = v
				}
				if pm.tps != nil {
					for _, tp := range pm.tps.Nodes {
						if tp.Name() != nil {
							mSubst[tp.Name().Text()] = tp.Name().Text()
						}
					}
				}
				mFB := &hirFnBuild{file: sf, ownerClass: genID, typeSubst: mSubst, effects: map[string]bool{}}
				mScope := newHirScope(nil, mFB, false)
				mScope.declare(nil, "this", genID, false)
				for pi, p := range runtimeParamNodes(pm.params) {
					pd := p.AsParameterDeclaration()
					pt := "unknown"
					if pd.Type != nil {
						pt = c.resolveTypeNode(pd.Type, mSubst, 0)
					} else if pd.Initializer != nil {
						pt = c.inferExprHirType(pd.Initializer, mScope)
						if pt != "" && pt != "unknown" && pi < len(td.Methods[pm.slotIdx].ParamTypes) && td.Methods[pm.slotIdx].ParamTypes[pi] != pt {
							td.Methods[pm.slotIdx].ParamTypes[pi] = pt
							progressed = true
						}
					}
					if pd.QuestionToken != nil {
						pt = addUndefinedUnion(pt)
					}
					if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
						sym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
						mScope.declare(sym, pd.Name().Text(), pt, true)
					}
				}
				if inferred := c.inferBodyReturnHirType(pm.body, mScope); inferred != "" && inferred != "unknown" {
					if td.Methods[pm.slotIdx].ReturnType != inferred {
						td.Methods[pm.slotIdx].ReturnType = inferred
						progressed = true
					}
				}
				delete(c.lspInferringNodes, pm.node)
			}
			if !progressed {
				break
			}
		}
	}
	if !skippedActive && c.lspHitActiveTemplate == activeHitsBefore {
		delete(c.lspIncompleteTemplates, genID)
	}
	return td
}

func (c *hirCompiler) lspInferExprType(sf *ast.SourceFile, expr *ast.Node) string {
	if c == nil || sf == nil || expr == nil {
		return ""
	}
	var out string
	c.runSpeculative(func() {
		prev := c.lspQueryActive
		c.lspQueryActive = true
		defer func() { c.lspQueryActive = prev }()
		scope := c.lspBuildLexicalScope(sf, expr)
		out = c.inferExprHirType(expr, scope)
	})
	return out
}

func (c *hirCompiler) lspInferBodyReturn(sf *ast.SourceFile, declOrBody *ast.Node) string {
	if c == nil || sf == nil || declOrBody == nil {
		return ""
	}
	if c.lspInferringNodes == nil {
		c.lspInferringNodes = map[*ast.Node]bool{}
	}
	if c.lspInferringNodes[declOrBody] {
		return ""
	}
	c.lspInferringNodes[declOrBody] = true
	defer delete(c.lspInferringNodes, declOrBody)
	var out string
	c.runSpeculative(func() {
		prev := c.lspQueryActive
		c.lspQueryActive = true
		defer func() { c.lspQueryActive = prev }()
		var body *ast.Node
		switch declOrBody.Kind {
		case ast.KindFunctionDeclaration:
			body = declOrBody.AsFunctionDeclaration().Body
		case ast.KindMethodDeclaration:
			body = declOrBody.AsMethodDeclaration().Body
		case ast.KindGetAccessor:
			body = declOrBody.AsGetAccessorDeclaration().Body
		case ast.KindArrowFunction:
			body = declOrBody.AsArrowFunction().Body
		case ast.KindFunctionExpression:
			body = declOrBody.AsFunctionExpression().Body
		case ast.KindBlock:
			body = declOrBody
		default:
			return
		}
		if body == nil {
			return
		}
		scope := c.lspBuildLexicalScope(sf, body)
		out = c.inferBodyReturnHirType(body, scope)
		if out != "" && out != "unknown" && scope != nil && scope.fn != nil && strings.HasPrefix(scope.fn.ownerClass, "lsp_gen:") {
			if td := c.typeByID[scope.fn.ownerClass]; td != nil {
				var mname, mkind string
				switch declOrBody.Kind {
				case ast.KindMethodDeclaration:
					mname, _ = safePropNameText(declOrBody.AsMethodDeclaration().Name())
					mname = classMemberKey(declOrBody.Parent, mname)
					mkind = "method"
				case ast.KindGetAccessor:
					mname, _ = safePropNameText(declOrBody.AsGetAccessorDeclaration().Name())
					mname = classMemberKey(declOrBody.Parent, mname)
					mkind = "getter"
				}
				if mname != "" && mkind != "" {
					for i := range td.Methods {
						if td.Methods[i].Name == mname && td.Methods[i].Kind == mkind {
							td.Methods[i].ReturnType = out
							break
						}
					}
				}
			}
		}
	})
	return out
}
