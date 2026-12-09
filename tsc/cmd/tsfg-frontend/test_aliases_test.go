// SPDX-License-Identifier: Apache-2.0
// Public-API type and entry-point bindings for cmd/tsfg-frontend end-to-end integration tests.
package main

import (
	"github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/lsp"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

type (
	inputFile         = schema.InputFile
	tsfgHirRequest    = schema.Request
	tsfgHirResponse   = schema.Response
	tsfgHirProgram    = schema.Program
	tsfgHirModule     = schema.Module
	tsfgHirTypeDecl   = schema.TypeDecl
	tsfgHirField      = schema.Field
	tsfgHirMethodSlot = schema.MethodSlot
	tsfgHirGlobal     = schema.Global
	tsfgHirParam      = schema.Param
	tsfgHirCapture    = schema.Capture
	tsfgHirFunction   = schema.Function
	tsfgHirStmt       = schema.Stmt
	tsfgHirSwitchCase = schema.SwitchCase
	tsfgHirExpr       = schema.Expr
	tsfgHirObjProp    = schema.ObjProp
	tsfgHirDiagnostic = schema.Diagnostic
	tsfgHirSpan       = schema.Span
	tsfgLspRequest    = lsp.Request
	tsfgLspResponse   = lsp.Response
	tsfgLspDiagnostic = lsp.Diagnostic
)

const (
	tsfgMaxHirRequestBytes = hir.MaxHirRequestBytes
	tsfgMaxDiagnostics     = hir.MaxDiagnostics
)

var (
	runTsfgHirV1              = hir.RunV1
	compileTsfgHirV1          = hir.CompileV1
	computeStructLitKey       = hir.ComputeStructLitKey
	runTsfgLspV1              = lsp.RunV1
	handleTsfgLspRequest      = lsp.HandleRequest
	lspNormalizeTypeText      = types.NormalizeTypeText
	lspIsInternalHirTypeToken = types.IsInternalHirTypeToken
	splitUnionTopLevel        = types.SplitUnionTopLevel
	walkHirStmts              = schema.WalkStmts
)
