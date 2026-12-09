<!-- SPDX-License-Identifier: Apache-2.0 -->

# `tsc/internal/tsfg/` — Unified TypeScript 7.0.2 Frontend Architecture

This tree houses the first-party Go frontend implementation backing `tsfg-frontend.exe` (`--tsfg-hir-v1`, `--tsfg-lsp-v1 [--serve]`, `--tsfg-prelude-v1`, and `--tsfg-module-graph-v1`). The CLI binary entrypoint under `tsc/cmd/tsfg-frontend/` is a thin transport adapter (56 prod LOC) that dispatches argv/stdin/stdout into these packages. Every `.go` file across `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` adheres to the hard cap of `<= 1,500` lines.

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
 ├── internal/tsfg/prelude
 └── internal/tsfg/modulegraph
```

## Package & File Layout

| Package | Files | Responsibility |
| :--- | :--- | :--- |
| `internal/tsfg/prelude` | `prelude.go`, `prelude_test.go` | Built-in `tsfg.d.ts` standard prelude declarations (`Source()` / `--tsfg-prelude-v1`), fixed-width scalar registries (`i8`..`f64`, `bool`), explicit conversion families (`checked_*`, `wrap_*`, `reinterpret_*`), and prelude path identification. |
| `internal/tsfg/types` | `type.go`, `helpers.go`, `normalize.go`, `types_test.go` | Structured `Type` AST (`Parse`/`Format`), canonical union/generic/tuple/fn-signature/span/container decomposition, and TS/HIR type text normalization. |
| `internal/tsfg/schema` | `hir_schema.go`, `walk.go` | Canonical `tsfg.hir.v1` JSON DTOs (`Request`, `Response`, `Program`, `TypeDecl`, `Function`, `Stmt`, `Expr`, `Diagnostic`, `Span`), pure HIR tree walkers, and AST span/modifier/operator helpers. |
| `internal/tsfg/compat` | `checker.go`, `numeric.go`, `builtins.go`, `assignability.go`, `object_shape.go`, `variance.go`, `subtyping.go`, `cast_check.go`, `compat_test.go` | Fixed-width numeric width/range/IEEE literal engine, built-in container member typing, and `Checker` enforcing assignability, structural shape, generic variance, subtyping, callable matching, and `as`-cast soundness via `Host`. |
| `internal/tsfg/borrow` | `model.go`, `targets.go`, `escape_check.go`, `dataflow.go`, `liveness.go`, `conflict_check.go` | Static `ReadSpan<T>` / `Span<T>` / `StringView` non-escape analysis, call-target resolution, interprocedural borrow summaries, backward real-last-use-point liveness, and forward active-borrow conflict checking (ADR-0020) via `Host`. |
| `internal/tsfg/hir` | `session.go`, `diagnostics.go`, `validate.go`, `host_adapters.go`, `module_graph.go`, `monomorphize.go`, `layout_class.go`, `layout_members.go`, `type_{resolve,utility,readonly_layout,named,conditional,mapped,literals}.go`, `infer_{body,expr}.go`, `narrowing_{call,cfa}.go`, `expr_{primary,ops,literals,member,elem_new,call,call_helpers}.go`, `stmt_{scope,fn_body,control}.go`, `field_closure_index.go`, `effect_guards.go`, `effect_guards_test.go`, `finalize.go`, `readonly_mut_{setup,pass,check}.go`, `ctor_super_cfg.go`, `lsp_resolver.go` | Official TS 7.0.2 `Program` construction, prohibited-AST validation, generic monomorphization, class/interface/closure layout, CFA narrowing, statement/expression lowering, type inference, static call-graph effect guards (`@no_alloc`/`@no_gc`/`@no_host_io`), `@must_use` checking, readonly-receiver mutation analysis, derived-ctor `super()` CFG verification, and `tsfg.hir.v1` emission. |
| `internal/tsfg/lsp` | `server.go`, `type_format.go`, `type_display.go`, `hot_reload_diff.go`, `hover_def.go`, `completion.go`, `effect_guards_lsp_test.go` | Persistent (`--serve`) and one-shot `--tsfg-lsp-v1` language service providing merged diagnostics, hover (including inferred function effect summaries), go-to-definition, completion, document symbols, signature help, references, and hot-reload ABI signature diffing. |
| `internal/tsfg/modulegraph` | `modulegraph.go`, `modulegraph_test.go` | Official TS 7.0.2 AST-based transitive `.ts` module graph collector (`--tsfg-module-graph-v1`) enforcing `r01-forbid-js-import`, `r05-module-escape`, and `r05-module-not-found` without regex scraping. |

## Invariants

1. **No circular dependencies**: `prelude`, `types`, and `schema` are pure leaf packages; `compat` and `borrow` depend only on leaves + upstream `internal/ast`/`internal/checker` and interact with `hir` strictly through narrow `Host` interfaces.
2. **Single source of truth for type parsing**: All union splitting, generic unwrapping, tuple/fn-signature parsing, span detection, and display normalization flow through `internal/tsfg/types`.
3. **Thin CLI boundary**: `tsc/cmd/tsfg-frontend/` holds no compiler or LSP logic—only flag dispatch (`native.go`, `frontend_command.go`) and integration tests (`hir_core_test.go`, `frontend_command_test.go`, `regressions_*_test.go`).
4. **File-size cap**: All production and test `.go` files under `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` remain `<= 1,500` LOC.
5. **Minimal upstream diff**: Upstream `tsc/internal/**` remains untouched outside `tsc/internal/checker/tsfg_instantiation.go`, its narrow hooks in `tsc/internal/checker/checker.go`, and the narrow `IsOwnedTsfgFunctionDecorator` / `TsfgPreludePath` prelude hooks in `tsc/internal/compiler/program.go`.
