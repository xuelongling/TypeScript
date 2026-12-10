// SPDX-License-Identifier: Apache-2.0
// Public package entry points, LSP resolver exports, and compat/borrow host adapters for internal/tsfg/hir.
package hir

import (
	"context"
	"io"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/tsfg/borrow"
	"github.com/microsoft/typescript-go/internal/tsfg/cache"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

// Compiler is the exported HIR compiler / LSP type-resolution session.
type Compiler = hirCompiler

// ReadonlyMutAnalysis exposes readonly mutation analysis for LSP completion filtering.
type ReadonlyMutAnalysis = tsfgReadonlyMutAnalysis

// MaxHirRequestBytes is the bounded JSON request size limit for --tsfg-hir-v1 and --tsfg-lsp-v1.
const MaxHirRequestBytes = tsfgMaxHirRequestBytes

// MaxDiagnostics is the per-compilation diagnostic cap.
const MaxDiagnostics = tsfgMaxDiagnostics

// RunV1 runs the `--tsfg-hir-v1` JSON stdin/stdout command.
func RunV1(ctx context.Context, input io.Reader, output io.Writer) error {
	return runTsfgHirV1(ctx, input, output)
}

// CompileV1 compiles a Request into a canonical HIR Response.
func CompileV1(ctx context.Context, req schema.Request) schema.Response {
	return compileTsfgHirV1(ctx, req)
}

// CompileV1WithConfig compiles a Request using an explicit cache/threading ProgramBuildConfig.
func CompileV1WithConfig(ctx context.Context, req schema.Request, cfg cache.ProgramBuildConfig) schema.Response {
	return compileTsfgHirV1WithConfig(ctx, req, cfg)
}

// BuildProgram constructs a TypeScript compiler.Program and normalized file map from a Request.
func BuildProgram(req schema.Request) (*compiler.Program, map[string]*ast.SourceFile, []schema.Diagnostic) {
	return buildTsfgProgram(req)
}

// BuildProgramWithConfig constructs a TypeScript compiler.Program using an explicit cache/threading config.
func BuildProgramWithConfig(req schema.Request, cfg cache.ProgramBuildConfig) (*compiler.Program, map[string]*ast.SourceFile, []schema.Diagnostic) {
	return buildTsfgProgramWithConfig(req, cfg)
}

// CompileWithProgram compiles an already-built TypeScript Program into a canonical HIR Response.
func CompileWithProgram(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, req schema.Request, continueForLsp bool) schema.Response {
	return compileTsfgHirWithProgram(ctx, prog, fileMap, req, continueForLsp)
}

// NewLspResolver creates a lightweight Compiler session for LSP type/symbol/completion queries.
func NewLspResolver(ctx context.Context, prog *compiler.Program, fileMap map[string]*ast.SourceFile, check *checker.Checker, files []schema.InputFile, rootFile string, lowerBodies bool) *Compiler {
	return newLspHirResolver(ctx, prog, fileMap, check, files, rootFile, lowerBodies)
}

// FindNodeAtPosition returns the deepest AST node whose span covers pos.
func FindNodeAtPosition(sf *ast.SourceFile, pos int) *ast.Node {
	var best *ast.Node
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		if pos < n.Pos() || pos > n.End() {
			return
		}
		best = n
		n.ForEachChild(func(ch *ast.Node) bool {
			if pos >= ch.Pos() && pos <= ch.End() {
				walk(ch)
			}
			return false
		})
	}
	walk(sf.AsNode())
	return best
}

// Exported helpers shared with internal/tsfg/lsp.
func ComputeStructLitKey(fields []schema.Field, methods []schema.MethodSlot, openRecordVal string) string {
	return computeStructLitKey(fields, methods, openRecordVal)
}

func LookupFileMap(fileMap map[string]*ast.SourceFile, path string) *ast.SourceFile {
	return lookupFileMap(fileMap, path)
}
func NormalizeVirtualPath(p string) string   { return normalizeVirtualPath(p) }
func SameVirtualPath(a, b string) bool       { return sameVirtualPath(a, b) }
func IsInvalidVirtualFilePath(p string) bool { return isInvalidVirtualFilePath(p) }
func ExtractOwnedDecorators(check *checker.Checker, node *ast.Node) ([]string, map[string]*ast.Node) {
	return extractOwnedDecorators(check, node)
}
func HasDecorator(decs []string, name string) bool { return hasDecorator(decs, name) }
func IsOwnedPreludeSymbol(check *checker.Checker, ident *ast.Node) bool {
	return isOwnedPreludeSymbol(check, ident)
}
func IsDisallowedThisNode(n *ast.Node) bool { return isDisallowedThisNode(n) }
func NodeCleanOfSyntaxDiags(sf *ast.SourceFile, n *ast.Node, synDiags []*ast.Diagnostic) bool {
	return nodeCleanOfSyntaxDiags(sf, n, synDiags)
}
func ParamName(p *ast.ParameterDeclaration) string { return paramName(p) }
func QualifiedDeclPrefix(node *ast.Node) string    { return qualifiedDeclPrefix(node) }
func RemoveUndefinedUnion(t string) string         { return removeUndefinedUnion(t) }
func UnwrapModuleBody(md *ast.ModuleDeclaration, nsPrefix string) ([]*ast.Node, string) {
	return unwrapModuleBody(md, nsPrefix)
}
func EnumMemberBackingType(c *Compiler, check *checker.Checker, member *ast.Node) string {
	return enumMemberBackingType(c, check, member)
}

func (a *ReadonlyMutAnalysis) FieldClosureMutatesOnBaseView(td *schema.TypeDecl, fieldName string, deepView bool) bool {
	return a.fieldClosureMutatesOnBaseView(td, fieldName, deepView)
}
func (a *ReadonlyMutAnalysis) MethodMutatesOnBaseView(td *schema.TypeDecl, methodName, targetID string, deepView bool) bool {
	return a.methodMutatesOnBaseView(td, methodName, targetID, deepView)
}

// Exported Compiler methods & read-only accessors for internal/tsfg/lsp.
func (c *Compiler) LowerAllDeclarations() { c.lowerAllDeclarations() }
func (c *Compiler) PrescanAllCaptures()   { c.prescanAllCaptures() }
func (c *Compiler) BuildReadonlyMutationAnalysis() *ReadonlyMutAnalysis {
	return c.buildReadonlyMutationAnalysis()
}

// BuildReadonlyMutationAnalysisForLsp speculatively lowers declarations (ignoring transient syntax errors
// on the active edit line) and computes readonly mutation analysis for LSP completion filtering.
func (c *Compiler) BuildReadonlyMutationAnalysisForLsp() *ReadonlyMutAnalysis {
	prevSyn := c.synDiagsByFile
	c.synDiagsByFile = map[string][]*ast.Diagnostic{}
	c.runSpeculative(func() {
		c.prescanAllCaptures()
		c.lowerAllDeclarations()
	})
	c.synDiagsByFile = prevSyn
	return c.buildReadonlyMutationAnalysis()
}
func (c *Compiler) LspInferExprType(sf *ast.SourceFile, expr *ast.Node) string {
	return c.lspInferExprType(sf, expr)
}
func (c *Compiler) LspInferBodyReturn(sf *ast.SourceFile, decl *ast.Node) string {
	return c.lspInferBodyReturn(sf, decl)
}
func (c *Compiler) LspFunctionEffectSummary(decl *ast.Node) (string, bool) {
	return c.lspFunctionEffectSummary(decl)
}
func (c *Compiler) TypeByID(id string) *schema.TypeDecl         { return c.typeByID[id] }
func (c *Compiler) TypeBySym(sym *ast.Symbol) *schema.TypeDecl  { return c.typeBySym[sym] }
func (c *Compiler) ClassDeclByTypeID(id string) *ast.Node       { return c.classDeclByTypeID[id] }
func (c *Compiler) ClassTypeSubst(id string) map[string]string  { return c.classTypeSubst[id] }
func (c *Compiler) ClassLitSubst(id string) map[string][]string { return c.classLitSubst[id] }
func (c *Compiler) FnDeclByID(id string) *ast.Node              { return c.fnDeclByID[id] }
func (c *Compiler) ReadonlyViewBase(id string) string           { return c.readonlyViewBase[id] }
func (c *Compiler) SynDiagsByFile(file string) []*ast.Diagnostic {
	return c.synDiagsByFile[file]
}

func (c *Compiler) setCheck(check *checker.Checker) {
	c.check = check
	if c.compatChecker != nil {
		c.compatChecker.SetCheck(check)
	}
}

// initSubCheckers wires compat.Checker and borrow.Checker onto Compiler.
func (c *Compiler) initSubCheckers() {
	c.compatChecker = compat.NewChecker(c, compat.Config{
		Check:                  c.check,
		TypeByID:               c.typeByID,
		TypeBySym:              c.typeBySym,
		FnByID:                 c.fnByID,
		ClassDeclByTypeID:      c.classDeclByTypeID,
		ClassDecls:             c.classDecls,
		IfaceDecls:             c.ifaceDecls,
		TypeAliases:            c.typeAliases,
		ClassTypeSubst:         c.classTypeSubst,
		MethodDeclByID:         c.methodDeclByID,
		ReadonlyViewBase:       c.readonlyViewBase,
		StructLitOpenVal:       c.structLitOpenVal,
		ReadonlyGuardedMembers: c.readonlyGuardedMembers,
		SymbolicDeclByBase:     c.symbolicDeclByBase,
		TypeFieldLiterals:      c.typeFieldLiterals,
		TypeFieldHasNonLit:     c.typeFieldHasNonLit,
	})
	c.borrowChecker = borrow.NewChecker(c, borrow.Config{
		TypeByID:         c.typeByID,
		FnByID:           c.fnByID,
		GlobalByID:       c.globalByID,
		AmbientFuncDecls: c.ambientFuncDecls,
		ReadonlyViewBase: c.readonlyViewBase,
		StructLitOpenVal: c.structLitOpenVal,
	})
}

// --- compat.Host & borrow.Host interface implementations on *Compiler ---

func (c *Compiler) Types() []*schema.TypeDecl     { return c.types }
func (c *Compiler) Functions() []*schema.Function { return c.functions }
func (c *Compiler) Globals() []*schema.Global     { return c.globals }
func (c *Compiler) AddError(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node) {
	c.addError(code, ruleID, phase, msg, file, node)
}
func (c *Compiler) AppendDiag(d schema.Diagnostic)         { c.appendDiag(d) }
func (c *Compiler) DiagCount() int                         { return c.diagCount() }
func (c *Compiler) DiagBufferFullForFile(file string) bool { return c.diagBufferFullForFile(file) }
func (c *Compiler) RunSpeculative(fn func()) (bool, []schema.Diagnostic) {
	return c.runSpeculative(fn)
}
func (c *Compiler) EnsureTypePopulated(td *schema.TypeDecl) { c.ensureTypePopulated(td) }
func (c *Compiler) EnsureFunctionReturnType(hf *schema.Function) string {
	return c.ensureFunctionReturnType(hf)
}
func (c *Compiler) EmptyObjectTypeID() string { return c.emptyObjectTypeID() }
func (c *Compiler) FindMethod(td *schema.TypeDecl, name, kind string) *schema.MethodSlot {
	return c.findMethod(td, name, kind)
}
func (c *Compiler) ResolveMemberField(ownerType, propName string) (string, int) {
	return c.resolveMemberField(ownerType, propName)
}
func (c *Compiler) ResolveMethodSlotSig(m schema.MethodSlot) ([]string, string) {
	return c.resolveMethodSlotSig(m)
}
func (c *Compiler) ResolveSymbol(sym *ast.Symbol) *ast.Symbol { return c.resolveSymbol(sym) }
func (c *Compiler) ResolveTypeNode(tn *ast.Node, subst map[string]string, depth int) string {
	return c.resolveTypeNode(tn, subst, depth)
}
func (c *Compiler) AmbientFuncSignature(decl *ast.Node) (string, string, string) {
	return c.ambientFuncSignature(decl)
}
func (c *Compiler) HasValueOrComponentDecorator(decl *ast.Node) bool {
	decs, _ := extractOwnedDecorators(c.check, decl)
	return hasDecorator(decs, "value") || hasDecorator(decs, "component")
}
func (c *Compiler) InferGenericMethodBodyReturn(sf *ast.SourceFile, ownerID string, subst map[string]string, params []*ast.Node, paramTypes []string, body *ast.Node) string {
	tempFB := &hirFnBuild{
		file:       sf,
		ownerClass: ownerID,
		typeSubst:  subst,
	}
	tempScope := newHirScope(nil, tempFB, true)
	if ownerID != "" {
		tempScope.declare(nil, "this", ownerID, false)
	}
	for i, p := range params {
		pd := p.AsParameterDeclaration()
		if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier && i < len(paramTypes) {
			psym := c.resolveSymbol(c.check.GetSymbolAtLocation(pd.Name()))
			tempScope.declare(psym, pd.Name().Text(), paramTypes[i], true)
		}
	}
	savedPreScan := c.inferringPreScan
	c.inferringPreScan = true
	c.synthInferDepth++
	var rt string
	c.runSpeculative(func() {
		rt = c.inferBodyReturnHirType(body, tempScope)
	})
	c.synthInferDepth--
	c.inferringPreScan = savedPreScan
	if rt == "" || rt == "unknown" {
		return ""
	}
	return rt
}

// borrow.Host methods satisfied by delegating to c.compatChecker:
func (c *Compiler) IsSubclassOf(sub, super *schema.TypeDecl) bool {
	return c.compatChecker.IsSubclassOf(sub, super)
}
func (c *Compiler) TypeStructurallyHasShape(act, exp *schema.TypeDecl) bool {
	return c.compatChecker.TypeStructurallyHasShape(act, exp)
}
func (c *Compiler) ExtractCallableArms(t string) ([]schema.CallableArm, bool, bool, bool) {
	return c.compatChecker.ExtractCallableArms(t)
}

// --- Internal delegating helpers on *Compiler into compat.Checker & borrow.Checker ---

func (c *Compiler) extractCallableArms(t string) ([]schema.CallableArm, bool, bool, bool) {
	return c.compatChecker.ExtractCallableArms(t)
}
func (c *Compiler) isCallableTypeString(t string) bool {
	return c.compatChecker.IsCallableTypeString(t)
}
func (c *Compiler) resolveCallableMemberField(td *schema.TypeDecl, name string) (bool, string, int, *schema.MethodSlot, []schema.CallableArm, bool, bool, bool) {
	return c.compatChecker.ResolveCallableMemberField(td, name)
}
func (c *Compiler) checkScalarCompat(expected, actual string, sf *ast.SourceFile, node *ast.Node) {
	c.compatChecker.CheckScalarCompat(expected, actual, sf, node)
}
func (c *Compiler) checkScalarCompatDepth(expected, actual string, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.compatChecker.CheckScalarCompatDepth(expected, actual, sf, node, depth)
}
func (c *Compiler) isSubclassOf(sub, super *schema.TypeDecl) bool {
	return c.compatChecker.IsSubclassOf(sub, super)
}
func (c *Compiler) builtinHasStructuralShape(actualType string, expectedTD *schema.TypeDecl) bool {
	return c.compatChecker.BuiltinHasStructuralShape(actualType, expectedTD)
}
func (c *Compiler) objectCanSatisfyBuiltin(td *schema.TypeDecl, builtinType string) bool {
	return c.compatChecker.ObjectCanSatisfyBuiltin(td, builtinType)
}
func (c *Compiler) typeHasShapeAllowingMethodTearoff(actualTD, expectedTD *schema.TypeDecl) bool {
	return c.compatChecker.TypeHasShapeAllowingMethodTearoff(actualTD, expectedTD)
}
func (c *Compiler) typeStructurallyHasShape(actualTD, expectedTD *schema.TypeDecl) bool {
	return c.compatChecker.TypeStructurallyHasShape(actualTD, expectedTD)
}
func (c *Compiler) typesCanOverlapNonScalar(targetType, armType string) bool {
	return c.compatChecker.TypesCanOverlapNonScalar(targetType, armType)
}
func (c *Compiler) isUnsafeScalarDowncast(tp, ap string, depth int) bool {
	return c.compatChecker.IsUnsafeScalarDowncast(tp, ap, depth)
}
func (c *Compiler) isEmptyOrTopObject(t string) bool {
	return c.compatChecker.IsEmptyOrTopObject(t)
}
func (c *Compiler) hasPolymorphicMutableRisk(srcTD, dstTD *schema.TypeDecl) bool {
	return c.compatChecker.HasPolymorphicMutableRisk(srcTD, dstTD)
}
func (c *Compiler) typeHasMutableSurfaceOrMethods(td *schema.TypeDecl) bool {
	return c.compatChecker.TypeHasMutableSurfaceOrMethods(td)
}
func (c *Compiler) checkAsScalarCast(actual, targetType string, sf *ast.SourceFile, node *ast.Node) {
	c.compatChecker.CheckAsScalarCast(actual, targetType, sf, node)
}
func (c *Compiler) checkChainedAsScalarCast(arg *schema.Expr, targetType string, sf *ast.SourceFile, node *ast.Node) {
	c.compatChecker.CheckChainedAsScalarCast(arg, targetType, sf, node)
}
func (c *Compiler) checkAsNonScalarCast(targetType, actual string, sf *ast.SourceFile, node *ast.Node) {
	c.compatChecker.CheckAsNonScalarCast(targetType, actual, sf, node)
}
func (c *Compiler) checkAsReadonlyStripping(actCT, tgtCT *checker.Type, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.compatChecker.CheckAsReadonlyStripping(actCT, tgtCT, sf, node, depth)
}
func (c *Compiler) checkMutableSlotInvariant(expElem, actElem string, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.compatChecker.CheckMutableSlotInvariant(expElem, actElem, sf, node, depth)
}
func (c *Compiler) checkMethodSlotSigCompat(p1 []string, r1 string, p2 []string, r2 string, expectedDesc, actualDesc string, sf *ast.SourceFile, node *ast.Node, depth int) {
	c.compatChecker.CheckMethodSlotSigCompat(p1, r1, p2, r2, expectedDesc, actualDesc, sf, node, depth)
}
func (c *Compiler) concreteTypeArgsInDeclOrder(typeID string, decl *ast.Node) []string {
	return c.compatChecker.ConcreteTypeArgsInDeclOrder(typeID, decl)
}
func isSyntheticMtp(t string) bool {
	return compat.IsSyntheticMtp(t)
}
func (c *Compiler) checkSpanBorrowSafety() {
	c.borrowChecker.CheckSpanBorrowSafety()
}
func (c *Compiler) resolveEnvVarOwnerFrame(fnID string, envDepth int, closureParent map[string]string) (string, []string) {
	return c.borrowChecker.ResolveEnvVarOwnerFrame(fnID, envDepth, closureParent)
}
