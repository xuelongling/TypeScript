<!-- SPDX-License-Identifier: Apache-2.0 -->

# `tsc/internal/tsfg/` — Unified TypeScript 7.0.2 Frontend Architecture

This tree houses the first-party Go frontend implementation backing `tsfg-frontend.exe` (`--tsfg-hir-v1`, `--tsfg-lsp-v1 [--serve]`, `--tsfg-prelude-v1`, and `--tsfg-module-graph-v1`). The CLI binary entrypoint under `tsc/cmd/tsfg-frontend/` is a thin transport adapter (56 prod LOC) that dispatches argv/stdin/stdout into these packages. Every `.go` file across `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` (115 `.go` files total, current max 1,457 LOC) adheres to the hard cap of `<= 1,500` lines.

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
 ├── internal/tsfg/lsp
 │    ├── internal/tsfg/hir
 │    ├── internal/tsfg/compat
 │    ├── internal/tsfg/schema
 │    ├── internal/tsfg/types
 │    └── internal/tsfg/prelude
 ├── internal/tsfg/prelude
 └── internal/tsfg/modulegraph
```

## Package & File Layout

| Package | Files | Responsibility |
| :--- | :--- | :--- |
| `internal/tsfg/prelude` | `prelude.go`, `prelude_test.go` | Built-in `tsfg.d.ts` standard prelude declarations (`Source()` / `--tsfg-prelude-v1`), fixed-width scalar registries (`i8`..`f64`, `bool`), explicit conversion families (`checked_*`, `wrap_*`, `reinterpret_*`), E1 scratch arena/spans (`ScratchArena`, `ScratchSpan<T>`, `ReadScratchSpan<T>`, `withScratch`), E2 value-plane SIMD math (`Vec2f`..`Mat4f` and pure ops) & explicit-endian binary cursors (`ByteReader`, `ByteWriter`, `byteReader`, `byteWriter`), E5 ECS v2 filters (`With<T>`, `Without<T>`, `Changed<T>`, filter-stripping `QueryRow<T>`) & `CommandBuffer`, E6 GPU Compute v2 (3D `workgroupSize`, local/workgroup index built-ins, `WorkgroupShared<T>`, `declareWorkgroupShared`, `gpuWorkgroupBarrier`, 9 32-bit integer `gpuAtomic*` intrinsics), and prelude path identification. |
| `internal/tsfg/types` | `type.go`, `helpers.go`, `normalize.go`, `types_test.go` | Structured `Type` AST (`Parse`/`Format`), canonical union/generic/tuple/fn-signature/span/scratch/byte-view/vec-math/`CommandBuffer`/`WorkgroupShared`/container decomposition, and TS/HIR type text normalization. |
| `internal/tsfg/schema` | `hir_schema.go`, `walk.go` | Canonical `tsfg.hir.v1` JSON DTOs (`Request`, `Response`, `Program`, `TypeDecl`, `Function`, `EcsSystem` + `EcsFilterComponent`, `GpuKernel` + `GpuWorkgroupShared`, `Stmt` incl. `scratch_scope`, `Expr` incl. `scratch_op`/`vec_op`/`byte_op`/`ecs_cmd`/`gpu_shared`/`gpu_atomic`, `Diagnostic`, `Span`), pure HIR tree walkers, and AST span/modifier/operator helpers. |
| `internal/tsfg/compat` | `checker.go`, `numeric.go`, `builtins.go`, `builtins_vec_binary.go`, `builtins_vec_binary_test.go`, `assignability.go`, `object_shape.go`, `variance.go`, `subtyping.go`, `cast_check.go`, `compat_test.go` | Fixed-width numeric width/range/IEEE literal engine, built-in container member typing, nominal/capability typing and cast soundness for E1 scratch views, E2 SIMD math & `ByteReader`/`ByteWriter`, E5 `CommandBuffer`, and E6 `WorkgroupShared<T>`, plus `Checker` enforcing assignability, structural shape, generic variance, subtyping, callable matching, and `as`-cast soundness via `Host`. |
| `internal/tsfg/borrow` | `model.go`, `targets.go`, `escape_check.go`, `dataflow.go`, `liveness.go`, `conflict_check.go`, `scratch_escape.go`, `scratch_escape_test.go`, `byte_view_conflict.go`, `ecs_gpu_escape.go`, `ecs_gpu_escape_test.go` | Static `ReadSpan<T>` / `Span<T>` / `StringView` non-escape analysis, call-target resolution, interprocedural borrow summaries, backward real-last-use-point liveness, forward active-borrow conflict checking (ADR-0020), E1 `ScratchSpan<T>` fixed-width scalar element & lexical non-escape checks (`r01-scratch-managed-elem`, `r03-scratch-escape`), E2 `ByteReader`/`ByteWriter` active-borrow conflict tracking over `ReadSpan<u8>`/`Span<u8>`/`ScratchSpan<u8>`, and E5/E6 non-escape enforcement for `CommandBuffer` (`r10-cmdbuf-escape`) and `WorkgroupShared<T>` (`r11-gpu-illegal-effect`) via `Host`. |
| `internal/tsfg/hir` | `session.go`, `diagnostics.go`, `validate.go`, `host_adapters.go`, `module_graph.go`, `monomorphize.go`, `layout_class.go`, `layout_members.go`, `type_{resolve,utility,readonly_layout,named,conditional,mapped,literals}.go`, `infer_{body,expr}.go`, `narrowing_{call,cfa}.go`, `expr_{primary,ops,literals,member,elem_new,call,call_helpers}.go`, `vec_scratch_calls.go`, `vec_scratch_calls_test.go`, `ecs_gpu_v2.go`, `ecs_gpu_v2_test.go`, `stmt_{scope,fn_body,control}.go`, `field_closure_index.go`, `effect_guards.go`, `effect_guards_test.go`, `finalize.go`, `readonly_mut_{setup,pass,check}.go`, `ctor_super_cfg.go`, `lsp_resolver.go` | Official TS 7.0.2 `Program` construction, prohibited-AST validation, generic monomorphization, class/interface/closure layout, CFA narrowing, statement/expression lowering, type inference, E1/E2 zero-GC scratch/SIMD-math/binary-codec lowering (`vec_scratch_calls.go`), E5 ECS v2 query filter & zero-alloc `CommandBuffer` lowering and E6 GPU v2 3D workgroup (`<= 1024`, `r11-gpu-workgroup-size`), `WorkgroupShared<T>` (`<= 16,384` B, `r11-gpu-shared-limit`), barrier, and 9 `i32`/`u32` `gpuAtomic*` lowering (`r11-gpu-atomic-type`, `ecs_gpu_v2.go`), static call-graph effect guards (`@no_alloc`/`@no_gc`/`@no_host_io`), `@must_use` checking, readonly-receiver mutation analysis, derived-ctor `super()` CFG verification, and `tsfg.hir.v1` emission. |
| `internal/tsfg/lsp` | `server.go`, `type_format.go`, `type_display.go`, `hot_reload_diff.go`, `hover_def.go`, `completion.go`, `effect_guards_lsp_test.go`, `vec_scratch_lsp_test.go`, `ecs_gpu_v2_lsp_test.go` | Persistent (`--serve`) and one-shot `--tsfg-lsp-v1` language service providing merged diagnostics (including E1/E2/E5/E6 rules), hover (including inferred function effect summaries), go-to-definition, completion (filtering internal `__tsfg*` brands), document symbols, signature help, references, and hot-reload ABI signature diffing. |
| `internal/tsfg/modulegraph` | `modulegraph.go`, `modulegraph_test.go` | Official TS 7.0.2 AST-based transitive `.ts` module graph collector (`--tsfg-module-graph-v1`) enforcing `r01-forbid-js-import`, `r05-module-escape`, and `r05-module-not-found` without regex scraping. |

## Invariants

1. **No circular dependencies**: `prelude`, `types`, and `schema` are pure leaf packages; `compat` and `borrow` depend only on leaves + upstream `internal/ast`/`internal/checker` and interact with `hir` strictly through narrow `Host` interfaces.
2. **Single source of truth for type parsing**: All union splitting, generic unwrapping, tuple/fn-signature parsing, span/scratch/byte-view/`CommandBuffer`/`WorkgroupShared` detection, and display normalization flow through `internal/tsfg/types`.
3. **Thin CLI boundary**: `tsc/cmd/tsfg-frontend/` holds no compiler or LSP logic—only flag dispatch (`native.go`, `frontend_command.go`) and integration tests (`hir_core_test.go`, `frontend_command_test.go`, `regressions_*_test.go`).
4. **File-size cap**: All production and test `.go` files under `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` remain strictly `<= 1,500` LOC.
5. **Minimal upstream diff**: Upstream `tsc/internal/**` remains untouched outside `tsc/internal/checker/tsfg_instantiation.go`, its narrow hooks in `tsc/internal/checker/checker.go`, and the narrow `IsOwnedTsfgFunctionDecorator` / `TsfgPreludePath` prelude hooks in `tsc/internal/compiler/program.go`.
