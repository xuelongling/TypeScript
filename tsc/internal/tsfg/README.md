<!-- SPDX-License-Identifier: Apache-2.0 -->

# `tsc/internal/tsfg/` — Unified TypeScript 7.0.2 Frontend Architecture

This tree houses the first-party Go frontend implementation backing `tsfg-frontend.exe` (`--tsfg-hir-v1` and `--tsfg-lsp-v1 [--serve]`). The CLI binary entrypoint under `tsc/cmd/tsfg-frontend/` is a thin transport adapter (<100 prod LOC) that dispatches argv/stdin/stdout into these packages.

## Package Dependency DAG (Strictly Acyclic)

```text
cmd/tsfg-frontend
 ├── internal/tsfg/hir
 │    ├── internal/tsfg/borrow
 │    │    ├── internal/tsfg/schema
 │    │    ├── internal/tsfg/types
 │    │    └── internal/tsfg/prelude
 │    ├── internal/tsfg/compat
 │    │    ├── internal/tsfg/schema
 │    │    ├── internal/tsfg/types
 │    │    └── internal/tsfg/prelude
 │    ├── internal/tsfg/schema
 │    ├── internal/tsfg/types
 │    └── internal/tsfg/prelude
 └── internal/tsfg/lsp
      ├── internal/tsfg/hir
      ├── internal/tsfg/compat
      ├── internal/tsfg/schema
      ├── internal/tsfg/types
      └── internal/tsfg/prelude
```

## Package Responsibilities

| Package | Responsibility | Key Exports |
| :--- | :--- | :--- |
| `internal/tsfg/prelude` | Built-in `tsfg.d.ts` standard prelude declarations, fixed-width scalar registries (`i8`..`f64`, `bool`), explicit conversion families (`checked_*`, `wrap_*`, `reinterpret_*`), and prelude path identification. | `Path`, `Dts`, `ScalarTypes`, `IntScalars`, `FloatScalars`, `ConversionFuncs`, `IsPath` |
| `internal/tsfg/types` | Structured `Type` AST (`Parse`/`Format`), canonical union/generic/tuple/fn-signature/span/container decomposition, and TS/HIR type text normalization. | `Type`, `Kind`, `Parse`, `CanonicalUnion`, `ParseGenericArg`, `ParseTwoGenericArgs`, `ParseFnSigType`, `ParseTupleOrEmpty`, `IsDirectSpanType`, `NormalizeTypeText` |
| `internal/tsfg/schema` | Canonical `tsfg.hir.v1` JSON DTOs (`Request`, `Response`, `Program`, `TypeDecl`, `Function`, `Stmt`, `Expr`, `Diagnostic`, `Span`) plus pure HIR tree walkers and AST span/modifier/operator helpers. | `Request`, `Response`, `Program`, `TypeDecl`, `Function`, `Stmt`, `Expr`, `WalkStmts`, `WalkExpr`, `NodeSpan` |
| `internal/tsfg/compat` | Fixed-width numeric width/range/IEEE-f16/f32/f64 literal validation, built-in container member/method typing, and `Checker` enforcing assignability, variance, callable matching, and `as` cast soundness via narrow `Host` interface. | `NumericWidth`, `ParseExactIntLiteral`, `CheckIntLiteralInRange`, `ParseFloatLiteralToTarget`, `BinaryNumericResultType`, `ResolveBuiltinField`, `ResolveBuiltinMethod`, `Checker`, `Host` |
| `internal/tsfg/borrow` | Static `ReadSpan<T>` / `Span<T>` / `StringView` non-escape and interprocedural active-borrow conflict analysis (ADR-0020) via narrow `Host` interface. | `Checker`, `Host`, `Config` |
| `internal/tsfg/hir` | Official TypeScript 7.0.2 `Program` construction, prohibited-AST validation, generic monomorphization, class/closure layout, statement/expression lowering, type inference, and `tsfg.hir.v1` emission. | `RunV1`, `CompileV1`, `BuildProgram`, `CompileWithProgram`, `NewLspResolver`, `Compiler`, `FindNodeAtPosition` |
| `internal/tsfg/lsp` | Persistent (`--serve`) and one-shot `--tsfg-lsp-v1` language service providing merged diagnostics, hover, go-to-definition, completion, document symbols, signature help, references, and hot-reload ABI signature diffing. | `RunV1`, `Request`, `Response` |

## Invariants

1. **No circular dependencies**: `prelude`, `types`, and `schema` are pure leaf packages; `compat` and `borrow` depend only on leaves + upstream `internal/ast`/`internal/checker` and interact with `hir` strictly through `Host` interfaces.
2. **Single source of truth for type parsing**: All union splitting, generic unwrapping, tuple/fn-signature parsing, span detection, and display normalization flow through `internal/tsfg/types`.
3. **Thin CLI boundary**: `tsc/cmd/tsfg-frontend/` holds no compiler or LSP logic—only flag dispatch and stdin/stdout wiring.
4. **Minimal upstream diff**: Upstream `tsc/internal/**` remains untouched outside `tsc/internal/checker/tsfg_instantiation.go` and its narrow hooks in `checker.go`.
