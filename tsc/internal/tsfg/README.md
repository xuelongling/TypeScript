<!-- SPDX-License-Identifier: Apache-2.0 -->

# `tsc/internal/tsfg/` — Unified TypeScript 7.0.2 Frontend Architecture

This tree houses the first-party Go frontend implementation backing `tsfg-frontend.exe` (`--tsfg-hir-v1`, `--tsfg-hir-bin-v2`, `--tsfg-lsp-v1 [--serve]`, `--lsp`, `--tsfg-prelude-v1`, `--tsfg-module-graph-v1`, and `--serve-native [--listen=<addr>]`). The CLI binary entrypoint under `tsc/cmd/tsfg-frontend/` is a thin transport adapter that dispatches argv/stdin/stdout into these packages. Every `.go` file across `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` adheres to the hard cap of `<= 1,500` lines.

## Package Dependency DAG (Strictly Acyclic)

```text
cmd/tsfg-frontend
 ├── internal/tsfg/daemon
 │    ├── internal/tsfg/binhir
 │    │    └── internal/tsfg/schema
 │    ├── internal/tsfg/cache
 │    │    └── internal/tsfg/prelude
 │    ├── internal/tsfg/hir
 │    ├── internal/tsfg/schema
 │    └── internal/tsfg/prelude
 ├── internal/tsfg/hir
 │    ├── internal/tsfg/cache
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
 │    ├── internal/tsfg/cache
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
| `internal/tsfg/prelude` | `prelude.go`, `prelude_test.go` | Built-in `tsfg.d.ts` standard prelude declarations (`Source()` / `--tsfg-prelude-v1`), fixed-width scalar registries (`i8`..`f64`, `bool`), explicit conversion families (`checked_*`, `wrap_*`, `reinterpret_*`), E1 scratch arena/spans (`ScratchArena`, `ScratchSpan<T>`, `ReadScratchSpan<T>`, `withScratch`), E2 value-plane SIMD math (`Vec2f`..`Mat4f` and pure ops) & explicit-endian binary cursors (`ByteReader`, `ByteWriter`, `byteReader`, `byteWriter`), E5 ECS v2 filters (`With<T>`, `Without<T>`, `Changed<T>`, filter-stripping `QueryRow<T>`) & `CommandBuffer`, E6 GPU Compute v2 (3D `workgroupSize`, local/workgroup index built-ins, `WorkgroupShared<T>`, `declareWorkgroupShared`, `gpuWorkgroupBarrier`, 9 32-bit integer `gpuAtomic*` intrinsics), P0–P1 declarations (`FixedArray<T, N>`, `JsonCodec`/`BinaryCodec`, `Lookup`/`Pair`/`EventWriter`/`EventReader`/`Res`/`ResMut`, `Pcg32`/`Xoroshiro128Plus`, `fx32`/`fx64`, `det*`), P4 productivity/ECS v4/GPU v3 declarations (`using` guards `ScratchMarkGuard`/`ProfilerZoneGuard`/`ByteWriter`, chained math & `.xy`/`.xyz`/`.zw` swizzles, `SmallVec`/`FixedMap`/`FixedSet`/`BitSet`, `arena.format`, `VersionedCodec<T>`, `Accumulate<T>`, `SpatialGrid2D`/`SpatialGrid3D`, `StaticBVH`, Form B `race`/`all`, `BindlessBuffers`/`BindlessTextures2D`/`PushConstants`/`IndirectDispatchArgs`, `gpuSubgroupAdd`/`gpuSubgroupBroadcast`, `gpuPackHalf2x16`/`gpuUnpackHalf2x16`), and prelude path identification. |
| `internal/tsfg/cache` | `prelude_cache.go`, `parse_cache.go`, `overlay_fs.go`, `checker_pool.go`, `cache_test.go` | Process-level frozen singleton `*ast.SourceFile` for `/stdlib/tsfg.d.ts` (POSIX and Windows drive roots), content-addressed bounded LRU `ParseCache` (`4,096` files / `256 MiB`, singleflight + eager binding), two-layer `OverlayFS` (`(mtimeNs, size)` disk stat cache + in-memory dirty overlays + `CachingCompilerHost`), and bounded multi-core `checkerPool` (`min(GOMAXPROCS, 4)`) with deterministic indexed fan-out. |
| `internal/tsfg/binhir` | `spec.go`, `writer.go`, `encode_types.go`, `encode_code.go`, `binhir_test.go`, `p0_p1_test.go` | Compact deterministic `TSFGHIR2` v2.0 binary HIR encoder (64B SHA-256-sealed header, 4-byte aligned sections `1..27` plus sparse P0-P1 sections `28..32`: `SECT_ECS_SYSTEM_V3`, `SECT_FIELD_META`, `SECT_FN_META`, `SECT_UNION_VARIANTS`, `SECT_EXPR_TYPE_ARGS`, deduplicated lexicographically sorted UTF-8 string pool, pre-order non-aliased `Stmt`/`Expr` flattening, UTF-16 `CodeUnits` and IEEE `FloatBits`) wire-compatible with `tcfg/compiler/core-ir/unified/binhir/binhir-decode.cpp`. |
| `internal/tsfg/daemon` | `framing.go`, `unified_intake.go`, `server.go`, `listen_windows.go`, `listen_unix.go`, `daemon_test.go` | Persistent `--serve-native` 16B little-endian `TSFGIPC1` binary-framed daemon (stdio + Windows named pipes / Unix sockets, 128 MiB streaming discard), single-pass module-graph+HIR unified intake (`r01-forbid-js-file`, `r01-forbid-js-import`, `r05-module-escape`, `r05-module-not-found`, overlays, `.tpkg` `.d.ts`), and one-shot `--tsfg-hir-bin-v2` CLI entrypoint. |
| `internal/tsfg/types` | `type.go`, `helpers.go`, `normalize.go`, `types_test.go` | Structured `Type` AST (`Parse`/`Format`), canonical union/generic/tuple/fn-signature/span/scratch/byte-view/vec-math/`CommandBuffer`/`WorkgroupShared`/container decomposition, and TS/HIR type text normalization. |
| `internal/tsfg/schema` | `hir_schema.go`, `walk.go` | Canonical `tsfg.hir.v1` JSON DTOs (`Request`, `Response`, `Program`, `TypeDecl`, `Function`, `EcsSystem` + `EcsFilterComponent`, `GpuKernel` + `GpuWorkgroupShared`, `Stmt` incl. `scratch_scope`, `Expr` incl. `scratch_op`/`vec_op`/`byte_op`/`ecs_cmd`/`gpu_shared`/`gpu_atomic`, `Diagnostic`, `Span`), pure HIR tree walkers, and AST span/modifier/operator helpers. |
| `internal/tsfg/compat` | `checker.go`, `numeric.go`, `builtins.go`, `builtins_vec_binary.go`, `builtins_vec_binary_test.go`, `assignability.go`, `object_shape.go`, `variance.go`, `subtyping.go`, `cast_check.go`, `compat_test.go` | Fixed-width numeric width/range/IEEE literal engine, built-in container member typing, nominal/capability typing and cast soundness for E1 scratch views, E2 SIMD math & `ByteReader`/`ByteWriter`, E5 `CommandBuffer`, and E6 `WorkgroupShared<T>`, plus `Checker` enforcing assignability, structural shape, generic variance, subtyping, callable matching, and `as`-cast soundness via `Host`. |
| `internal/tsfg/borrow` | `model.go`, `targets.go`, `escape_check.go`, `dataflow.go`, `liveness.go`, `conflict_check.go`, `scratch_escape.go`, `scratch_escape_test.go`, `byte_view_conflict.go`, `ecs_gpu_escape.go`, `ecs_gpu_escape_test.go` | Static `ReadSpan<T>` / `Span<T>` / `StringView` non-escape analysis, call-target resolution, interprocedural borrow summaries, backward real-last-use-point liveness, forward active-borrow conflict checking (ADR-0020), E1 `ScratchSpan<T>` fixed-width scalar element & lexical non-escape checks (`r01-scratch-managed-elem`, `r03-scratch-escape`), E2 `ByteReader`/`ByteWriter` active-borrow conflict tracking over `ReadSpan<u8>`/`Span<u8>`/`ScratchSpan<u8>`, and E5/E6 non-escape enforcement for `CommandBuffer` (`r10-cmdbuf-escape`) and `WorkgroupShared<T>` (`r11-gpu-illegal-effect`) via `Host`. |
| `internal/tsfg/hir` | `session.go`, `diagnostics.go`, `validate.go`, `p0_p1_features.go`, `p0_p1_test.go`, `p4_ergonomics{,_test}.go`, `p4_gpu_v3{,_test}.go`, `p4_ecs_v4_coro{,_test}.go`, `host_adapters.go`, `module_graph.go`, `monomorphize.go`, `layout_class.go`, `layout_members.go`, `type_{resolve,utility,readonly_layout,named,conditional,mapped,literals}.go`, `infer_{body,expr}.go`, `narrowing_{call,cfa}.go`, `expr_{primary,ops,literals,member,elem_new,call,call_helpers}.go`, `vec_scratch_calls.go`, `vec_scratch_calls_test.go`, `ecs_gpu_v2.go`, `ecs_gpu_v2_test.go`, `stmt_{scope,fn_body,control}.go`, `field_closure_index.go`, `effect_guards.go`, `effect_guards_test.go`, `finalize.go`, `readonly_mut_{setup,pass,check}.go`, `ctor_super_cfg.go`, `lsp_resolver.go` | Official TS 7.0.2 `Program` construction, prohibited-AST validation, generator coroutine (`function*`/`yield`/`yield*`/`@coroutine @component`), ECS v3 (`Lookup`/`Pair`/`EventWriter`/`EventReader`/`Res`/`ResMut`/`@stage`/`@on_add`/`@on_remove`/`@hierarchy_propagate`), value-plane closure (`FixedArray<T, N>`, `@value` tagged unions, `JsonCodec`/`BinaryCodec`, optional-branded `*ArrayView`), P1 metadata (`@net_*`, `@rollback_safe`, `@test*`), P4 lowering (chained vector/fixed-point methods & swizzles, zero-closure `using` cleanup, `SmallVec`/`FixedMap`/`FixedSet`/`BitSet`, compile-time validated `arena.format`, `VersionedCodec<T>`, `Accumulate<C>`, SIMD CoW `SpatialGrid2D/3D`/`StaticBVH`, Form B `yield* race`/`all`, typed `u32`-indexed `BindlessBuffers<T>`/`BindlessTextures2D<F>`/`PushConstants<P>`/`IndirectDispatchArgs`/subgroups/half2x16 with static 64-bit BDA & WebGPU 1.0 multi-texture bindless rejection), `fast_math`/`fastMath` decorator parity, generic monomorphization, class/interface/closure layout, CFA narrowing, statement/expression lowering, type inference, E1/E2/E5/E6 lowering, static call-graph effect guards, `@must_use` checking, readonly-receiver mutation analysis, derived-ctor `super()` CFG verification, and `tsfg.hir.v1` emission. |
| `internal/tsfg/lsp` | `server.go`, `workspace.go`, `workspace_scan.go`, `refactor.go`, `semantic_tokens.go`, `dod_layout.go`, `code_lens.go`, `stdio_rpc.go`, `type_format.go`, `type_display.go`, `hot_reload_diff.go`, `hover_def.go`, `completion.go`, `stdio_rpc_test.go`, `effect_guards_lsp_test.go`, `vec_scratch_lsp_test.go`, `ecs_gpu_v2_lsp_test.go`, `p4_ide_lsp_test.go` | Native `--lsp` standard JSON-RPC 2.0 `Content-Length` stdio server backed by `cache.OverlayFS` (UTF-16 incremental edits, `.tpkg` auto-discovery from `tsfg.project.json`, zero 8 MiB IPC cap, single-pass `codeLens` for effects & hot-reload compatibility, workspace-wide `NameTable`-filtered cross-file references, safe rename via `prepareRename`/`rename`, call hierarchy, semantic tokens, DOD layout inlay hints & deterministic field-reorder QuickFix for `> 8 B` padding, shared `withTypedFile` checker acquisition helper) plus backwards-compatible `--tsfg-lsp-v1 [--serve]`. |
| `internal/tsfg/modulegraph` | `modulegraph.go`, `modulegraph_test.go` | Official TS 7.0.2 AST-based transitive `.ts` module graph collector (`--tsfg-module-graph-v1`) enforcing `r01-forbid-js-import`, `r05-module-escape`, and `r05-module-not-found` without regex scraping. |

## Invariants

1. **No circular dependencies**: `prelude`, `types`, and `schema` are pure leaf packages; `compat` and `borrow` depend only on leaves + upstream `internal/ast`/`internal/checker` and interact with `hir` strictly through narrow `Host` interfaces.
2. **Single source of truth for type parsing**: All union splitting, generic unwrapping, tuple/fn-signature parsing, span/scratch/byte-view/`CommandBuffer`/`WorkgroupShared` detection, and display normalization flow through `internal/tsfg/types`.
3. **Thin CLI boundary**: `tsc/cmd/tsfg-frontend/` holds no compiler or LSP logic—only flag dispatch (`native.go`, `frontend_command.go`) and integration tests (`hir_core_test.go`, `frontend_command_test.go`, `regressions_*_test.go`).
4. **File-size cap**: All production and test `.go` files under `tsc/cmd/tsfg-frontend/` and `tsc/internal/tsfg/` remain strictly `<= 1,500` LOC.
5. **Minimal upstream diff**: Upstream `tsc/internal/**` remains untouched outside `tsc/internal/checker/tsfg_instantiation.go`, its narrow hooks in `tsc/internal/checker/checker.go` (`tsfgCoroutineTypeArgs`), `tsc/internal/checker/grammarchecks.go` (`isOwnedSystemDecorator`), and the narrow `IsOwnedTsfgFunctionDecorator` / `TsfgPreludePath` prelude hooks in `tsc/internal/compiler/program.go`.
