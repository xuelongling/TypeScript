// SPDX-License-Identifier: Apache-2.0
// Official tsfg Standard Prelude & Fixed-Width Type Classification for Go TypeScript 7.0.2 Frontend.
package prelude

import (
	"fmt"
	"strings"
)

const Path = "/stdlib/tsfg.d.ts"

var Dts = tsfgUnifiedPreludeBaseDts

const tsfgUnifiedPreludeBaseDts = `// SPDX-License-Identifier: MIT
// Official tsfg Core Prelude (TypeScript 7.0.2 Go Frontend).

declare const __tsfgFunctionBrand: unique symbol;
interface Object {}
interface Function {
  readonly [__tsfgFunctionBrand]: true;
}
interface CallableFunction extends Function {}
interface NewableFunction extends Function {}
interface IArguments {}
interface RegExp {}
interface Symbol {}
interface PropertyKey {}

interface IteratorYieldResult<TYield> {
  done?: false;
  value: TYield;
}
interface IteratorReturnResult<TReturn> {
  done: true;
  value: TReturn;
}
type IteratorResult<T, TReturn = unknown> = IteratorYieldResult<T> | IteratorReturnResult<TReturn>;
interface Iterator<T, TReturn = unknown, TNext = unknown> {
  next(...args: [] | [TNext]): IteratorResult<T, TReturn>;
}
interface Iterable<T, TReturn = unknown, TNext = unknown> {
  [Symbol.iterator](): Iterator<T, TReturn, TNext>;
}
interface IterableIterator<T, TReturn = unknown, TNext = unknown> extends Iterator<T, TReturn, TNext> {
  [Symbol.iterator](): IterableIterator<T, TReturn, TNext>;
}
interface SymbolConstructor {
  readonly iterator: unique symbol;
  readonly dispose: unique symbol;
}
interface Disposable {
  [Symbol.dispose](): void;
}
declare const Symbol: SymbolConstructor;

declare const __tsfgScalarBrand: unique symbol;
type i8 = number & { readonly [__tsfgScalarBrand]: "i8" };
type i16 = number & { readonly [__tsfgScalarBrand]: "i16" };
type i32 = number & { readonly [__tsfgScalarBrand]: "i32" };
type i64 = number & { readonly [__tsfgScalarBrand]: "i64" };
type isize = number & { readonly [__tsfgScalarBrand]: "isize" };
type u8 = number & { readonly [__tsfgScalarBrand]: "u8" };
type u16 = number & { readonly [__tsfgScalarBrand]: "u16" };
type u32 = number & { readonly [__tsfgScalarBrand]: "u32" };
type u64 = number & { readonly [__tsfgScalarBrand]: "u64" };
type usize = number & { readonly [__tsfgScalarBrand]: "usize" };
type f16 = number & { readonly [__tsfgScalarBrand]: "f16" };
type f32 = number & { readonly [__tsfgScalarBrand]: "f32" };
type f64 = number & { readonly [__tsfgScalarBrand]: "f64" };
type bool = boolean;

interface Number {
  toString(radix?: i32): string;
  toFixed(fractionDigits?: i32): string;
}
interface Boolean {
  toString(): string;
}
interface String {
  readonly length: i32;
  readonly [index: number]: string;
  charAt(pos?: i32): string;
  charCodeAt(index: i32): i32;
  slice(start?: i32, end?: i32): string;
  substring(start: i32, end?: i32): string;
  indexOf(searchString: string, position?: i32): i32;
  lastIndexOf(searchString: string, position?: i32): i32;
  startsWith(searchString: string, position?: i32): boolean;
  endsWith(searchString: string, endPosition?: i32): boolean;
  includes(searchString: string, position?: i32): boolean;
  repeat(count: i32): string;
  padStart(maxLength: i32, fillString?: string): string;
  padEnd(maxLength: i32, fillString?: string): string;
  replace(searchValue: string, replaceValue: string): string;
  replaceAll(searchValue: string, replaceValue: string): string;
  trim(): string;
  toUpperCase(): string;
  toLowerCase(): string;
  concat(...strings: string[]): string;
  split(separator: string): string[];
}

interface StringView {
  readonly byteLength: u32;
  byteAt(index: u32): u8;
}
declare function stringView(s: string): StringView;
declare function stringViewLossy(s: string): StringView;
declare function stringFromUtf8(v: StringView): string;
declare function stringViewToString(v: StringView): string;

declare class Error {
  name: string;
  message: string;
  constructor(message?: string);
}

interface ReadonlyArray<T> {
  readonly length: u32;
  readonly [n: number]: T;
  slice(start?: i32, end?: i32): T[];
  concat(...items: (T | ReadonlyArray<T>)[]): T[];
  indexOf(searchElement: T, fromIndex?: i32): i32;
  lastIndexOf(searchElement: T, fromIndex?: i32): i32;
  includes(searchElement: T, fromIndex?: i32): boolean;
  map<U>(callbackfn: (value: T, index: i32) => U): U[];
  filter(predicate: (value: T, index: i32) => boolean): T[];
  reduce(callbackfn: (acc: T, value: T, index: i32) => T): T;
  reduce<U>(callbackfn: (acc: U, value: T, index: i32) => U, initialValue: U): U;
  find(predicate: (value: T, index: i32) => boolean): T | undefined;
  findIndex(predicate: (value: T, index: i32) => boolean): i32;
  every(predicate: (value: T, index: i32) => boolean): boolean;
  some(predicate: (value: T, index: i32) => boolean): boolean;
  forEach(callbackfn: (value: T, index: i32) => void): void;
  join(separator?: string): string;
  [Symbol.iterator](): Iterator<T>;
}

interface Array<T> {
  length: u32;
  [n: number]: T;
  push(...items: T[]): u32;
  pop(): T | undefined;
  shift(): T | undefined;
  unshift(...items: T[]): u32;
  slice(start?: i32, end?: i32): T[];
  splice(start: i32, deleteCount?: i32, ...items: T[]): T[];
  concat(...items: (T | ReadonlyArray<T>)[]): T[];
  reverse(): T[];
  sort(compareFn?: (a: T, b: T) => number): T[];
  fill(value: T, start?: i32, end?: i32): T[];
  indexOf(searchElement: T, fromIndex?: i32): i32;
  lastIndexOf(searchElement: T, fromIndex?: i32): i32;
  includes(searchElement: T, fromIndex?: i32): boolean;
  map<U>(callbackfn: (value: T, index: i32) => U): U[];
  filter(predicate: (value: T, index: i32) => boolean): T[];
  reduce(callbackfn: (acc: T, value: T, index: i32) => T): T;
  reduce<U>(callbackfn: (acc: U, value: T, index: i32) => U, initialValue: U): U;
  find(predicate: (value: T, index: i32) => boolean): T | undefined;
  findIndex(predicate: (value: T, index: i32) => boolean): i32;
  every(predicate: (value: T, index: i32) => boolean): boolean;
  some(predicate: (value: T, index: i32) => boolean): boolean;
  forEach(callbackfn: (value: T, index: i32) => void): void;
  join(separator?: string): string;
  readonly __tsfgWritable: true;
  [Symbol.iterator](): Iterator<T>;
}

interface ReadSpan<T> {
  readonly [n: number]: T;
  readonly length: u32;
}
interface Span<T> {
  [n: number]: T;
  readonly length: u32;
  readonly __tsfgWritable: true;
}
declare function readSpan<T>(owner: ReadonlyArray<T>, start: u32, length: u32): ReadSpan<T>;
declare function readSpan<T, N extends number>(source: FixedArray<T, N>, start?: u32, length?: u32): ReadSpan<T>;
declare function mutSpan<T>(owner: T[], start: u32, length: u32): Span<T>;
declare function mutSpan<T, N extends number>(source: FixedArray<T, N>, start?: u32, length?: u32): Span<T>;

// Stack/Frame Scratch Arena (E1 — zero-GC, non-escaping, fixed-width scalar elements only)
interface ReadScratchSpan<T> {
  readonly [n: number]: T;
  readonly length: u32;
  readonly __tsfgScratch: true;
}
interface ScratchSpan<T> {
  [n: number]: T;
  readonly length: u32;
  readonly __tsfgScratch: true;
  readonly __tsfgWritable: true;
}
interface ScratchArena {
  allocSpan<T>(length: u32): ScratchSpan<T>;
  allocReadSpan<T>(source: ReadSpan<T> | ReadScratchSpan<T> | ReadonlyArray<T>): ReadScratchSpan<T>;
  scopeMark(): ScratchMarkGuard;
  format(fmt: string, ...args: (i8 | i16 | i32 | i64 | isize | u8 | u16 | u32 | u64 | usize | f16 | f32 | f64 | fx32 | fx64 | bool | StringView | string)[]): StringView;
  readonly __tsfgScratchArena: true;
}
interface ScratchMarkGuard {
  dispose(): void;
  [Symbol.dispose](): void;
  readonly __tsfgScratchMarkGuard: true;
}
interface ProfilerZoneGuard {
  dispose(): void;
  [Symbol.dispose](): void;
  readonly __tsfgProfilerZoneGuard: true;
}
declare function profilerZone(label: string): ProfilerZoneGuard;
declare function withScratch<R>(body: (arena: ScratchArena) => R): R;

// Value-plane SIMD math & binary codec types (E2 — zero-GC, pure value plane)
interface Vec2f {
  readonly x: f32;
  readonly y: f32;
  readonly xy: Vec2f;
  add(b: Vec2f): Vec2f;
  sub(b: Vec2f): Vec2f;
  mul(b: Vec2f): Vec2f;
  div(b: Vec2f): Vec2f;
  scale(s: f32): Vec2f;
  dot(b: Vec2f): f32;
  len(): f32;
  lenSq(): f32;
  norm(): Vec2f;
  lerp(b: Vec2f, t: f32): Vec2f;
  clamp(min: Vec2f, max: Vec2f): Vec2f;
  min(b: Vec2f): Vec2f;
  max(b: Vec2f): Vec2f;
  readonly __tsfgVecKind: "Vec2f";
}
interface Vec3f {
  readonly x: f32;
  readonly y: f32;
  readonly z: f32;
  readonly xy: Vec2f;
  readonly xyz: Vec3f;
  add(b: Vec3f): Vec3f;
  sub(b: Vec3f): Vec3f;
  mul(b: Vec3f): Vec3f;
  div(b: Vec3f): Vec3f;
  scale(s: f32): Vec3f;
  dot(b: Vec3f): f32;
  cross(b: Vec3f): Vec3f;
  len(): f32;
  lenSq(): f32;
  norm(): Vec3f;
  lerp(b: Vec3f, t: f32): Vec3f;
  clamp(min: Vec3f, max: Vec3f): Vec3f;
  min(b: Vec3f): Vec3f;
  max(b: Vec3f): Vec3f;
  readonly __tsfgVecKind: "Vec3f";
}
interface Vec4f {
  readonly x: f32;
  readonly y: f32;
  readonly z: f32;
  readonly w: f32;
  readonly xy: Vec2f;
  readonly xyz: Vec3f;
  readonly zw: Vec2f;
  add(b: Vec4f): Vec4f;
  sub(b: Vec4f): Vec4f;
  mul(b: Vec4f): Vec4f;
  div(b: Vec4f): Vec4f;
  scale(s: f32): Vec4f;
  dot(b: Vec4f): f32;
  len(): f32;
  lenSq(): f32;
  norm(): Vec4f;
  lerp(b: Vec4f, t: f32): Vec4f;
  clamp(min: Vec4f, max: Vec4f): Vec4f;
  min(b: Vec4f): Vec4f;
  max(b: Vec4f): Vec4f;
  readonly __tsfgVecKind: "Vec4f";
}
interface Quatf {
  readonly x: f32;
  readonly y: f32;
  readonly z: f32;
  readonly w: f32;
  mul(b: Quatf): Quatf;
  rot(v: Vec3f): Vec3f;
  norm(): Quatf;
  lerp(b: Quatf, t: f32): Quatf;
  slerp(b: Quatf, t: f32): Quatf;
  readonly __tsfgVecKind: "Quatf";
}
interface Mat4f {
  readonly c0: Vec4f;
  readonly c1: Vec4f;
  readonly c2: Vec4f;
  readonly c3: Vec4f;
  mul(b: Mat4f): Mat4f;
  transformVec4(v: Vec4f): Vec4f;
  transformPoint3(p: Vec3f): Vec3f;
  transpose(): Mat4f;
  readonly __tsfgVecKind: "Mat4f";
}
declare function vec2f(x: f32, y: f32): Vec2f;
declare function vec3f(x: f32, y: f32, z: f32): Vec3f;
declare function vec4f(x: f32, y: f32, z: f32, w: f32): Vec4f;
declare function quatfIdentity(): Quatf;
declare function quatfFromAxisAngle(axis: Vec3f, angleRad: f32): Quatf;
declare function mat4fIdentity(): Mat4f;
declare function mat4fPerspective(fovYRad: f32, aspect: f32, near: f32, far: f32): Mat4f;
declare function mat4fTRS(translation: Vec3f, rotation: Quatf, scale: Vec3f): Mat4f;
declare function vecAdd<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V;
declare function vecSub<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V;
declare function vecMul<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): V;
declare function vecScale<V extends Vec2f | Vec3f | Vec4f>(v: V, s: f32): V;
declare function vecDot<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V): f32;
declare function vecCross(a: Vec3f, b: Vec3f): Vec3f;
declare function vecLength<V extends Vec2f | Vec3f | Vec4f>(v: V): f32;
declare function vecLengthSq<V extends Vec2f | Vec3f | Vec4f>(v: V): f32;
declare function vecNormalize<V extends Vec2f | Vec3f | Vec4f>(v: V): V;
declare function vecLerp<V extends Vec2f | Vec3f | Vec4f>(a: V, b: V, t: f32): V;
declare function vecClamp<V extends Vec2f | Vec3f | Vec4f>(v: V, min: V, max: V): V;
declare function quatMul(a: Quatf, b: Quatf): Quatf;
declare function quatSlerp(a: Quatf, b: Quatf, t: f32): Quatf;
declare function quatRotateVec3(q: Quatf, v: Vec3f): Vec3f;
declare function mat4Mul(a: Mat4f, b: Mat4f): Mat4f;
declare function mat4Transpose(m: Mat4f): Mat4f;
declare function mat4TransformVec4(m: Mat4f, v: Vec4f): Vec4f;

interface ByteReader {
  readonly offset: u32;
  readonly remaining: u32;
  seek(offset: u32): void;
  readU8(): u8;
  readI8(): i8;
  readU16LE(): u16;
  readU16BE(): u16;
  readI16LE(): i16;
  readI16BE(): i16;
  readI32LE(): i32;
  readI32BE(): i32;
  readU32LE(): u32;
  readU32BE(): u32;
  readI64LE(): i64;
  readI64BE(): i64;
  readU64LE(): u64;
  readU64BE(): u64;
  readF32LE(): f32;
  readF32BE(): f32;
  readF64LE(): f64;
  readF64BE(): f64;
  readonly __tsfgByteReader: true;
}
interface ByteWriter {
  readonly offset: u32;
  readonly remaining: u32;
  seek(offset: u32): void;
  writeU8(value: u8): void;
  writeI8(value: i8): void;
  writeU16LE(value: u16): void;
  writeU16BE(value: u16): void;
  writeI16LE(value: i16): void;
  writeI16BE(value: i16): void;
  writeI32LE(value: i32): void;
  writeI32BE(value: i32): void;
  writeU32LE(value: u32): void;
  writeU32BE(value: u32): void;
  writeI64LE(value: i64): void;
  writeI64BE(value: i64): void;
  writeU64LE(value: u64): void;
  writeU64BE(value: u64): void;
  writeF32LE(value: f32): void;
  writeF32BE(value: f32): void;
  writeF64LE(value: f64): void;
  writeF64BE(value: f64): void;
  writeUtf8(value: string): u32;
  reset(): void;
  dispose(): void;
  [Symbol.dispose](): void;
  readonly __tsfgByteWriter: true;
  readonly __tsfgWritable: true;
}
type ScratchByteWriter = ByteWriter;
declare function byteReader(view: ReadSpan<u8> | ReadScratchSpan<u8>): ByteReader;
declare function byteWriter(view: Span<u8> | ScratchSpan<u8>): ByteWriter;
declare function scratchByteWriter(view: ScratchSpan<u8>): ScratchByteWriter;
declare function scratchWriteU8(span: ScratchSpan<u8>, offset: u32, val: u8): u32;
declare function scratchWriteU16LE(span: ScratchSpan<u8>, offset: u32, val: u16): u32;
declare function scratchWriteU32LE(span: ScratchSpan<u8>, offset: u32, val: u32): u32;
declare function scratchWriteU64LE(span: ScratchSpan<u8>, offset: u32, val: u64): u32;
declare function scratchWriteF32LE(span: ScratchSpan<u8>, offset: u32, val: f32): u32;
declare function scratchWriteF64LE(span: ScratchSpan<u8>, offset: u32, val: f64): u32;
declare function scratchWriteUtf8(span: ScratchSpan<u8>, offset: u32, s: string): u32;

interface Handle<T> {
  readonly index: u32;
  readonly generation: u32;
  readonly __tsfgHandleTarget?: T;
}

interface ReadonlyMap<K, V> {
  readonly size: i32;
  get(key: K): V | undefined;
  has(key: K): boolean;
  keys(): K[];
  values(): V[];
  entries(): [K, V][];
  [Symbol.iterator](): Iterator<[K, V]>;
}
declare class Map<K, V> {
  constructor();
  readonly size: i32;
  get(key: K): V | undefined;
  set(key: K, value: V): Map<K, V>;
  has(key: K): boolean;
  delete(key: K): boolean;
  clear(): void;
  keys(): K[];
  values(): V[];
  entries(): [K, V][];
  [Symbol.iterator](): Iterator<[K, V]>;
}

interface ReadonlySet<T> {
  readonly size: i32;
  has(value: T): boolean;
  keys(): T[];
  values(): T[];
  entries(): [T, T][];
  [Symbol.iterator](): Iterator<T>;
}
declare class Set<T> {
  constructor();
  readonly size: i32;
  add(value: T): Set<T>;
  has(value: T): boolean;
  delete(value: T): boolean;
  clear(): void;
  keys(): T[];
  values(): T[];
  entries(): [T, T][];
  [Symbol.iterator](): Iterator<T>;
}

// Explicit checked range conversions (R01 Section 4.3)
declare function toI8(v: number): i8;
declare function toU8(v: number): u8;
declare function toI16(v: number): i16;
declare function toU16(v: number): u16;
declare function toI32(v: number): i32;
declare function toU32(v: number): u32;
declare function toI64(v: number): i64;
declare function toU64(v: number): u64;
declare function toIsize(v: number): isize;
declare function toUsize(v: number): usize;
declare function toF16(v: number): f16;
declare function toF32(v: number): f32;
declare function toF64(v: number): f64;
declare function i8Checked(v: number): i8;
declare function u8Checked(v: number): u8;
declare function i16Checked(v: number): i16;
declare function u16Checked(v: number): u16;
declare function i32Checked(v: number): i32;
declare function u32Checked(v: number): u32;
declare function i64Checked(v: number): i64;
declare function u64Checked(v: number): u64;
declare function isizeChecked(v: number): isize;
declare function usizeChecked(v: number): usize;
declare function f16Checked(v: number): f16;
declare function f32Checked(v: number): f32;
declare function f64Checked(v: number): f64;

// Explicit wrapping integer conversions (R01 Section 4.3)
declare function wrapI8(v: number): i8;
declare function wrapU8(v: number): u8;
declare function wrapI16(v: number): i16;
declare function wrapU16(v: number): u16;
declare function wrapI32(v: number): i32;
declare function wrapU32(v: number): u32;
declare function wrapI64(v: number): i64;
declare function wrapU64(v: number): u64;
declare function wrapIsize(v: number): isize;
declare function wrapUsize(v: number): usize;

// Explicit equal-width scalar bit reinterpretations (R01 Section 4.3)
declare function f16ToU16Bits(v: f16): u16;
declare function u16BitsToF16(v: u16): f16;
declare function f32ToU32Bits(v: f32): u32;
declare function u32BitsToF32(v: u32): f32;
declare function f64ToU64Bits(v: f64): u64;
declare function u64BitsToF64(v: u64): f64;

declare const Math: {
  readonly PI: f64;
  readonly E: f64;
  readonly SQRT2: f64;
  readonly LN2: f64;
  readonly LN10: f64;
  abs(x: number): number;
  min(...values: number[]): number;
  max(...values: number[]): number;
  floor(x: number): number;
  ceil(x: number): number;
  round(x: number): number;
  trunc(x: number): number;
  sqrt(x: number): number;
  pow(x: number, y: number): number;
  sin(x: number): number;
  cos(x: number): number;
  tan(x: number): number;
  atan2(y: number, x: number): number;
  log(x: number): number;
  exp(x: number): number;
  imul(a: number, b: number): i32;
  clz32(x: number): i32;
  fround(x: number): f32;
  sign(x: number): number;
};

declare const Number: {
  readonly NaN: f64;
  readonly POSITIVE_INFINITY: f64;
  readonly NEGATIVE_INFINITY: f64;
  readonly MAX_SAFE_INTEGER: f64;
  readonly MIN_SAFE_INTEGER: f64;
  isNaN(x: unknown): boolean;
  isFinite(x: unknown): boolean;
  isInteger(x: unknown): boolean;
};

declare const Infinity: f64;
declare const NaN: f64;
declare function isNaN(x: number): boolean;
declare function isFinite(x: number): boolean;

declare const console: {
  log(...args: unknown[]): void;
  warn(...args: unknown[]): void;
  error(...args: unknown[]): void;
  assert(cond?: boolean, ...args: unknown[]): void;
};

// ECS Query & Component access markers (R10 + E5)
interface Read<T> { readonly __tsfgEcsRead?: T; }
interface Write<T> { readonly __tsfgEcsWrite?: T; }
interface With<T> { readonly __tsfgEcsFilter: "with"; readonly __tsfgEcsWith?: T; }
interface Without<T> { readonly __tsfgEcsFilter: "without"; readonly __tsfgEcsWithout?: T; }
interface Changed<T> { readonly __tsfgEcsFilter: "changed"; readonly __tsfgEcsChanged?: T; }
type DeepReadonly<T> =
  T extends number | string | boolean | bigint | symbol | void | null | undefined | Handle<unknown> | StringView | Vec2f | Vec3f | Vec4f | Quatf | Mat4f | ByteReader ? T :
  T extends (...args: infer A) => infer R ? (...args: A) => DeepReadonly<R> :
  T extends readonly unknown[] ? { readonly [P in keyof T]: DeepReadonly<T[P]> } :
  T extends ReadonlyMap<infer K, infer V> ? ReadonlyMap<DeepReadonly<K>, DeepReadonly<V>> :
  T extends ReadonlySet<infer V> ? ReadonlySet<DeepReadonly<V>> :
  T extends ReadScratchSpan<infer V> ? ReadScratchSpan<DeepReadonly<V>> :
  T extends ReadSpan<infer V> ? ReadSpan<DeepReadonly<V>> :
  T extends StorageReadBuffer<infer V> ? StorageReadBuffer<DeepReadonly<V>> :
  T extends SpatialGrid2D | SpatialGrid3D | StaticBVH ? T :
  { readonly [P in keyof T]: DeepReadonly<T[P]> };
type UnwrapAccess<A> = A extends Read<infer T> ? DeepReadonly<T> : A extends Write<infer T> ? T : A extends Accumulate<infer T> ? T : A;
type QueryRow<T extends readonly unknown[]> =
  T extends readonly [infer Head, ...infer Tail]
    ? Head extends With<unknown> | Without<unknown> | Changed<unknown>
      ? QueryRow<Tail>
      : [UnwrapAccess<Head>, ...QueryRow<Tail>]
    : [];
interface Query<T extends readonly unknown[]> {
  [Symbol.iterator](): Iterator<QueryRow<T>>;
}
interface CommandBuffer {
  spawn(...components: readonly unknown[]): Handle<unknown>;
  despawn(entity: Handle<unknown>): void;
  addComponent<T>(entity: Handle<unknown>, component: T): void;
  removeComponent<T>(entity: Handle<unknown>): void;
  readonly __tsfgCommandBuffer: true;
}
type Readonly<T> = { readonly [P in keyof T]: T[P] };
type Partial<T> = { [P in keyof T]?: T[P] };
type Required<T> = { [P in keyof T]-?: T[P] };
type Record<K extends string | number, T> = { [P in K]: T };
type Pick<T, K extends keyof T> = T extends unknown ? { [P in K]: T[P] } : never;
type Omit<T, K extends string | number> = T extends unknown ? Pick<T, Exclude<keyof T, K>> : never;
type Exclude<T, U> = T extends U ? never : T;
type Extract<T, U> = T extends U ? T : never;
type NonNullable<T> = T & {};

// GPU Compute Kernel resource views (R11 + E6)
interface StorageReadBuffer<T> {
  readonly [index: number]: T;
  readonly length: u32;
}
interface StorageBuffer<T> {
  [index: number]: T;
  readonly length: u32;
  readonly __tsfgWritable: true;
}
interface UniformBuffer<T> {
  readonly value: T;
}
interface WorkgroupShared<T> {
  [index: number]: T;
  readonly length: u32;
  readonly __tsfgWorkgroupShared: true;
  readonly __tsfgWritable: true;
}

// Minimal Promise surface so async/await parses & typechecks cleanly before tsfg's kernel/async legality errors fire
interface PromiseLike<T> {
  then<TResult1 = T, TResult2 = never>(
    onfulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | undefined | null,
    onrejected?: ((reason: unknown) => TResult2 | PromiseLike<TResult2>) | undefined | null
  ): PromiseLike<TResult1 | TResult2>;
}
interface Promise<T> {
  then<TResult1 = T, TResult2 = never>(
    onfulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | undefined | null,
    onrejected?: ((reason: unknown) => TResult2 | PromiseLike<TResult2>) | undefined | null
  ): Promise<TResult1 | TResult2>;
}
declare function gpuGlobalInvocationIdX(): u32;
declare function gpuGlobalInvocationIdY(): u32;
declare function gpuGlobalInvocationIdZ(): u32;
declare function gpuLocalInvocationIdX(): u32;
declare function gpuLocalInvocationIdY(): u32;
declare function gpuLocalInvocationIdZ(): u32;
declare function gpuWorkgroupIdX(): u32;
declare function gpuWorkgroupIdY(): u32;
declare function gpuWorkgroupIdZ(): u32;
declare function gpuLocalInvocationIndex(): u32;
declare function declareWorkgroupShared<T>(count: u32): WorkgroupShared<T>;
declare function gpuWorkgroupBarrier(): void;
declare function gpuAtomicAdd<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicSub<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicMin<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicMax<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicAnd<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicOr<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicXor<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicExchange<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, value: T): T;
declare function gpuAtomicCompareExchange<T extends i32 | u32>(target: StorageBuffer<T> | WorkgroupShared<T>, index: u32, expected: T, desired: T): T;

// P4-4A: GPU Compute v3 Typed Bindless, PushConstants, IndirectDispatchArgs & Subgroups (non-deterministic opt-in)
interface IndirectDispatchArgs {
  groupCountX: u32;
  groupCountY: u32;
  groupCountZ: u32;
}
interface GpuTexture2D<F = Vec4f> {
  readonly __tsfgGpuTexture2D?: F;
}
interface BindlessBuffers<T> {
  readonly [index: number]: StorageBuffer<T>;
  readonly length: u32;
  readonly __tsfgBindlessBuffers?: T;
}
interface BindlessTextures2D<F = Vec4f> {
  readonly [index: number]: GpuTexture2D<F>;
  readonly length: u32;
  readonly __tsfgBindlessTextures?: F;
}
interface PushConstants<P> {
  readonly value: P;
  readonly __tsfgPushConstants?: P;
}
declare function indirectDispatchArgs(groupCountX: u32, groupCountY: u32, groupCountZ: u32): IndirectDispatchArgs;
declare function gpuSubgroupAdd<T extends f32 | i32 | u32>(value: T): T;
declare function gpuSubgroupBroadcast<T extends f32 | i32 | u32>(value: T, lane: u32): T;
declare function gpuTextureLoad2D<F = Vec4f>(tex: GpuTexture2D<F>, x: u32, y: u32): Vec4f;
declare function gpuTextureSample2D<F = Vec4f>(tex: GpuTexture2D<F>, u: f32, v: f32): Vec4f;
declare function gpuUnpackHalf2x16(packed: u32): Vec2f;
declare function gpuPackHalf2x16(v: Vec2f): u32;

// Compile-time Markers (R01 Section 2.4, R04, R10, R11)
interface ClassDecoratorContext<C = unknown> {
  readonly Kind: "class";
  readonly name: string | undefined;
  addInitializer(initializer: (this: C) => void): void;
}
declare function value<C>(Target: C, context?: ClassDecoratorContext<C>): void;
declare function tsfgValue<C>(Target: C, context?: ClassDecoratorContext<C>): void;
declare function component<C>(Target: C, context?: ClassDecoratorContext<C>): void;
declare function tsfgComponent<C>(Target: C, context?: ClassDecoratorContext<C>): void;
declare function abi(Target: unknown, context?: unknown): void;
declare function system(Target: unknown, context?: unknown): void;
declare function system(options: { readonly stage?: StageName | u32; readonly before?: readonly string[]; readonly after?: readonly string[] }): (Target: unknown, context?: unknown) => void;
declare function gpu_kernel(optionsOrTarget?: unknown, context?: unknown): void;
declare function gpu_kernel(options: { readonly workgroupSize?: u32 | readonly [u32, u32, u32]; readonly nonDeterministic?: bool; readonly indirect?: bool }): (Target: unknown, context?: unknown) => void;
declare function no_alloc<F>(target: F, context?: unknown): void;
declare function no_gc<F>(target: F, context?: unknown): void;
declare function no_host_io<F>(target: F, context?: unknown): void;
declare function must_use<F>(target: F, context?: unknown): void;
declare function interpreted(options?: { readonly reason?: string; readonly allowInHotLoop?: boolean }): (target: unknown, context?: unknown) => void;
declare function interpreted<F>(target: F, context: unknown): void;
declare function fast_math<F>(target: F, context?: unknown): void;
declare function fastMath<F>(target: F, context?: unknown): void;
declare function assertNever(value: never, message?: string): never;

// P0-A: Frame-driven stackless coroutines
interface YieldWait {
  readonly kind: u8;
  readonly argU32: u32;
  readonly argF32: f32;
  readonly __tsfgYieldWait: true;
}
interface CoroStep<Y, R> {
  readonly done: bool;
  readonly yielded: Y;
  readonly returned: R;
  readonly __tsfgCoroStep: true;
}
interface Coroutine<Y = YieldWait, R = void, N = void> {
  readonly state: u16;
  readonly isDone: bool;
  stepRaw(input: N): CoroStep<Y, R>;
  tickIfReady(currentTick: u32, input: N): CoroStep<Y, R>;
  cancel(): void;
  readonly __tsfgCoroutine: true;
}
declare function waitNextTick(): YieldWait;
declare function waitTicks(ticks: u32): YieldWait;
declare function waitFixedSeconds(sec: f32): YieldWait;
declare function waitSignal(signalId: u32): YieldWait;
declare function waitTicksOrSignal(ticks: u32, signalMask: u32): YieldWait;
declare function stepCoro<Y, R, N>(coro: Coroutine<Y, R, N>, currentTick: u32, input?: N): CoroStep<Y, R>;

// P0-A: ECS v3 (Lookup, Pair relations, Events, Resources, Stage ordering)
interface Lookup<T> {
  get(entity: Handle<unknown>): UnwrapAccess<T> | undefined;
  getOrTrap(entity: Handle<unknown>): UnwrapAccess<T>;
  readonly __tsfgEcsLookup?: T;
}
interface Pair<R, T> {
  readonly __tsfgEcsPair?: [R, T];
}
interface ChildOf {
  readonly __tsfgEcsRelation: "ChildOf";
}
interface PrefabOf {
  readonly __tsfgEcsRelation: "PrefabOf";
}
interface EventWriter<E> {
  send(event: E): void;
  readonly __tsfgEcsEventWriter?: E;
}
interface EventReader<E> {
  [Symbol.iterator](): Iterator<DeepReadonly<E>>;
  readonly __tsfgEcsEventReader?: E;
}
interface Res<T> {
  readonly value: DeepReadonly<T>;
  readonly __tsfgEcsRes?: T;
}
interface ResMut<T> {
  value: T;
  readonly __tsfgEcsResMut?: T;
}
// ECS v4: Deterministic Parallel Accumulate<C>, SIMD CoW Spatial Indices & Form B Structured Concurrency
interface Accumulate<T> {
  add(entity: Handle<unknown>, delta: T): void;
  sub(entity: Handle<unknown>, delta: T): void;
  mul(entity: Handle<unknown>, delta: T): void;
  min(entity: Handle<unknown>, value: T): void;
  max(entity: Handle<unknown>, value: T): void;
  and(entity: Handle<unknown>, value: T): void;
  or(entity: Handle<unknown>, value: T): void;
  xor(entity: Handle<unknown>, value: T): void;
  readonly __tsfgEcsAccumulate?: T;
}
interface SpatialGrid2D {
  clear(cellSize: f32): void;
  insert(entityId: u64, x: f32, y: f32): void;
  build(): u32;
  queryRadius(cx: f32, cy: f32, radius: f32, arena: ScratchArena): ReadScratchSpan<u64>;
  readonly count: u32;
  readonly __tsfgEcsResource: "SpatialGrid2D";
}
interface SpatialGrid3D {
  clear(cellSize: f32): void;
  insert(entityId: u64, x: f32, y: f32, z: f32): void;
  build(): u32;
  queryRadius(cx: f32, cy: f32, cz: f32, radius: f32, arena: ScratchArena): ReadScratchSpan<u64>;
  readonly count: u32;
  readonly __tsfgEcsResource: "SpatialGrid3D";
}
interface StaticBVH {
  clear(): void;
  insertAabb(entityId: u64, minX: f32, minY: f32, minZ: f32, maxX: f32, maxY: f32, maxZ: f32): void;
  build(): u32;
  raycast(ox: f32, oy: f32, oz: f32, dx: f32, dy: f32, dz: f32, maxDist: f32, arena: ScratchArena): ReadScratchSpan<u64>;
  readonly count: u32;
  readonly __tsfgEcsResource: "StaticBVH";
}
declare function spatialSnapshot(tick: u64): bool;
declare function spatialRestore(tick: u64): bool;
declare function accReset(): void;
declare function accSetF32(entityId: u64, fieldId: u32, val: f32): void;
declare function accGetF32(entityId: u64, fieldId: u32): f32;
declare function accSetI32(entityId: u64, fieldId: u32, val: i32): void;
declare function accGetI32(entityId: u64, fieldId: u32): i32;
declare function accEmitF32(sysIdx: u32, chunkOrder: u64, localSeq: u32, entityId: u64, fieldId: u32, opKind: u32, delta: f32): void;
declare function accEmitI32(sysIdx: u32, chunkOrder: u64, localSeq: u32, entityId: u64, fieldId: u32, opKind: u32, delta: i32): void;
declare function accFlush(): u32;
declare function all<R = void>(...branches: readonly Coroutine<YieldWait, R, u32>[]): Coroutine<YieldWait, void, u32>;
declare function race<R>(...branches: readonly Coroutine<YieldWait, R, u32>[]): Coroutine<YieldWait, R, u32>;
type StageName = "PreUpdate" | "FixedUpdate" | "Update" | "PostUpdate" | "ExportRender";
interface StageEnum {
  readonly PreUpdate: 0;
  readonly FixedUpdate: 1;
  readonly Update: 2;
  readonly PostUpdate: 3;
  readonly ExportRender: 4;
}
declare var Stage: StageEnum;

// P0-B: Value-plane closure (FixedArray, SchemaCodec, TypedArray views)
interface FixedArray<T, N extends number> {
  [n: number]: T;
  readonly length: N;
  readonly __tsfgFixedArray?: [T, N];
}
interface DecodeResult<T> {
  readonly ok: bool;
  readonly value: T;
  readonly errorOffset: u32;
  readonly errorPath: string;
}
interface JsonCodec {
  decode<T>(utf8: ReadSpan<u8> | StringView): DecodeResult<T>;
}
declare var JsonCodec: JsonCodec;
interface BinaryCodec {
  encode<T>(val: T, writer: ByteWriter): void;
  decode<T>(reader: ByteReader): T;
}
declare var BinaryCodec: BinaryCodec;
interface VersionedCodec {
  encode<T>(val: T, writer: ByteWriter): void;
  decode<T>(reader: ByteReader): T;
  schemaHash<T>(): u64;
}
declare var VersionedCodec: VersionedCodec;
interface Uint8ArrayView {
  [n: number]: u8;
  readonly length: u32;
  readonly __tsfgTypedArrayView?: "u8";
}
interface Int32ArrayView {
  [n: number]: i32;
  readonly length: u32;
  readonly __tsfgTypedArrayView?: "i32";
}
interface Float32ArrayView {
  [n: number]: f32;
  readonly length: u32;
  readonly __tsfgTypedArrayView?: "f32";
}

// P1-A: Deterministic transcendentals, fixed-point scalars/vectors & value-plane PRNGs
type fx32 = number & {
  readonly [__tsfgScalarBrand]: "fx32";
  add(b: fx32): fx32;
  sub(b: fx32): fx32;
  mul(b: fx32): fx32;
  div(b: fx32): fx32;
  scale(s: fx32): fx32;
  dot(b: fx32): fx32;
  len(): fx32;
  lenSq(): fx32;
};
type fx64 = number & {
  readonly [__tsfgScalarBrand]: "fx64";
  add(b: fx64): fx64;
  sub(b: fx64): fx64;
  mul(b: fx64): fx64;
  div(b: fx64): fx64;
  scale(s: fx64): fx64;
  dot(b: fx64): fx64;
  len(): fx64;
  lenSq(): fx64;
};
type Fx32 = fx32;
type Fx64 = fx64;
interface Vec2fx {
  readonly x: fx32;
  readonly y: fx32;
  add(b: Vec2fx): Vec2fx;
  sub(b: Vec2fx): Vec2fx;
  mul(b: Vec2fx): Vec2fx;
  div(b: Vec2fx): Vec2fx;
  scale(s: fx32): Vec2fx;
  dot(b: Vec2fx): fx32;
  len(): fx32;
  lenSq(): fx32;
  readonly __tsfgVecKind: "Vec2fx";
}
interface Vec3fx {
  readonly x: fx32;
  readonly y: fx32;
  readonly z: fx32;
  add(b: Vec3fx): Vec3fx;
  sub(b: Vec3fx): Vec3fx;
  mul(b: Vec3fx): Vec3fx;
  div(b: Vec3fx): Vec3fx;
  scale(s: fx32): Vec3fx;
  dot(b: Vec3fx): fx32;
  len(): fx32;
  lenSq(): fx32;
  readonly __tsfgVecKind: "Vec3fx";
}
declare function detSinF32(x: f32): f32;
declare function detSinF64(x: f64): f64;
declare function detCosF32(x: f32): f32;
declare function detCosF64(x: f64): f64;
declare function detSinCosF32(x: f32): Vec2f;
declare function detAtan2F32(y: f32, x: f32): f32;
declare function detAtan2F64(y: f64, x: f64): f64;
declare function detAcosF32(x: f32): f32;
declare function detExpF32(x: f32): f32;
declare function detLog2F32(x: f32): f32;
declare function fx32FromI32(v: i32): fx32;
declare function fx32ToI32(v: fx32): i32;
declare function fx32FromRaw(raw: i32): fx32;
declare function fx32ToRaw(v: fx32): i32;
declare function fx64FromI64(v: i64): fx64;
declare function fx64ToI64(v: fx64): i64;
declare function fx64FromRaw(raw: i64): fx64;
declare function fx64ToRaw(v: fx64): i64;
declare function fxMul(a: fx32, b: fx32): fx32;
declare function fxDiv(a: fx32, b: fx32): fx32;
declare function fxSqrt(a: fx32): fx32;
declare function fxSin(angle: fx32): fx32;
declare function fxCos(angle: fx32): fx32;
declare function fx64Mul(a: fx64, b: fx64): fx64;
declare function fx64Div(a: fx64, b: fx64): fx64;
declare function fx64Sqrt(v: fx64): fx64;
declare function vec2fx(x: fx32, y: fx32): Vec2fx;
declare function vec3fx(x: fx32, y: fx32, z: fx32): Vec3fx;
interface Pcg32 {
  state: u64;
  inc: u64;
  nextU32(): u32;
  readonly __tsfgPrngKind: "Pcg32";
}
interface Xoroshiro128Plus {
  s0: u64;
  s1: u64;
  nextU64(): u64;
  readonly __tsfgPrngKind: "Xoroshiro128Plus";
}
declare function pcg32Seed(seed: u64, seq: u64): Pcg32;
declare function xoroshiro128PlusSeed(s0: u64, s1: u64): Xoroshiro128Plus;

// P4-2: Zero-GC Value-Plane Containers
declare class SmallVec<T, Cap extends number> {
  constructor();
  readonly length: u32;
  readonly capacity: u32;
  push(value: T): void;
  pop(): T;
  get(index: u32): T;
  set(index: u32, value: T): void;
  clear(): void;
  readSpan(): ReadSpan<T>;
  readonly __tsfgSmallVec?: [T, Cap];
}
declare class FixedMap<K, V, Cap extends number> {
  constructor();
  readonly size: u32;
  set(key: K, value: V): void;
  get(key: K): V | undefined;
  has(key: K): bool;
  delete(key: K): bool;
  clear(): void;
  keyAt(slot: u32): K | undefined;
  valueAt(slot: u32): V | undefined;
  slotCount(): u32;
  readonly __tsfgFixedMap?: [K, V, Cap];
}
declare class FixedSet<K, Cap extends number> {
  constructor();
  readonly size: u32;
  add(key: K): bool;
  has(key: K): bool;
  delete(key: K): bool;
  clear(): void;
  keyAt(slot: u32): K | undefined;
  slotCount(): u32;
  readonly __tsfgFixedSet?: [K, Cap];
}
declare class BitSet<N extends number> {
  constructor();
  readonly capacity: u32;
  set(index: u32): void;
  clear(index: u32): void;
  has(index: u32): bool;
  toggle(index: u32): void;
  count(): u32;
  nextSetBit(from: u32): i32;
  unionWith(other: BitSet<N>): void;
  intersectWith(other: BitSet<N>): void;
  differenceWith(other: BitSet<N>): void;
  reset(): void;
  readonly __tsfgBitSet?: N;
}
declare function smallVec<T, Cap extends number>(): SmallVec<T, Cap>;
declare function fixedMap<K, V, Cap extends number>(): FixedMap<K, V, Cap>;
declare function fixedSet<K, Cap extends number>(): FixedSet<K, Cap>;
declare function bitSet<N extends number>(): BitSet<N>;

// P0-P1 compile-time decorators
declare function coroutine<F>(target: F, context?: unknown): void;
declare function stage(stage: StageName | u32, options?: { readonly before?: readonly string[]; readonly after?: readonly string[] }): (target: unknown, context?: unknown) => void;
declare function on_add(component: unknown): (target: unknown, context?: unknown) => void;
declare function on_remove(component: unknown): (target: unknown, context?: unknown) => void;
declare function hierarchy_propagate(relation: unknown): (target: unknown, context?: unknown) => void;
declare function rollback_safe<F>(target: F, context?: unknown): void;
declare function net_sync(target: unknown, context?: unknown): void;
declare function net_bits(bits: u32): (target: unknown, context?: unknown) => void;
declare function net_quantize(min: f64, max: f64, step: f64): (target: unknown, context?: unknown) => void;
declare function test<F>(target: F, context?: unknown): void;
declare function test_dual_tier(options?: { readonly enabled?: bool }): (target: unknown, context?: unknown) => void;
declare function test_dual_tier<F>(target: F, context?: unknown): void;
declare function max_fuel(limit: u64): (target: unknown, context?: unknown) => void;
declare function max_alloc_bytes(limit: u64): (target: unknown, context?: unknown) => void;
declare function property_test(options?: { readonly runs?: u32; readonly seed?: u64 }): (target: unknown, context?: unknown) => void;
`

var ScalarTypes = map[string]bool{
	"i8": true, "u8": true,
	"i16": true, "u16": true,
	"i32": true, "u32": true,
	"i64": true, "u64": true,
	"isize": true, "usize": true,
	"f16": true, "f32": true, "f64": true,
	"bool": true,
}

type IntScalarInfo struct {
	Bits   int
	Signed bool
}

var IntScalars = map[string]IntScalarInfo{
	"i8":    {8, true},
	"u8":    {8, false},
	"i16":   {16, true},
	"u16":   {16, false},
	"i32":   {32, true},
	"u32":   {32, false},
	"i64":   {64, true},
	"u64":   {64, false},
	"isize": {64, true},
	"usize": {64, false},
}

var FloatScalars = map[string]bool{
	"f16": true,
	"f32": true,
	"f64": true,
}

// VecMathTypes lists the nominal built-in SIMD value-plane math types (E2).
var VecMathTypes = map[string]bool{
	"Vec2f": true,
	"Vec3f": true,
	"Vec4f": true,
	"Quatf": true,
	"Mat4f": true,
}

// IsVecMathType reports whether name is one of Vec2f, Vec3f, Vec4f, Quatf, or Mat4f.
func IsVecMathType(name string) bool {
	return VecMathTypes[name]
}

// IsScratchTypeName reports whether name is ScratchArena, ScratchSpan, ReadScratchSpan, or ScratchMarkGuard.
func IsScratchTypeName(name string) bool {
	return name == "ScratchArena" || name == "ScratchSpan" || name == "ReadScratchSpan" || name == "ScratchMarkGuard"
}

// IsDisposableGuardType reports whether name is a built-in deterministic resource guard type.
func IsDisposableGuardType(name string) bool {
	return name == "ScratchMarkGuard" || name == "ProfilerZoneGuard" || name == "ByteWriter"
}

// IsValueContainerTypeName reports whether name is SmallVec, FixedMap, FixedSet, or BitSet.
func IsValueContainerTypeName(name string) bool {
	switch name {
	case "SmallVec", "FixedMap", "FixedSet", "BitSet":
		return true
	}
	return false
}

// IsByteViewType reports whether name is ByteReader or ByteWriter.
func IsByteViewType(name string) bool {
	return name == "ByteReader" || name == "ByteWriter"
}

// IsFixedPointType reports whether name is fx32 or fx64.
func IsFixedPointType(name string) bool {
	return name == "fx32" || name == "fx64"
}

// IsVecFxType reports whether name is Vec2fx or Vec3fx.
func IsVecFxType(name string) bool {
	return name == "Vec2fx" || name == "Vec3fx"
}

// IsPrngType reports whether name is Pcg32 or Xoroshiro128Plus.
func IsPrngType(name string) bool {
	return name == "Pcg32" || name == "Xoroshiro128Plus"
}

// IsTypedArrayViewType reports whether name is Uint8ArrayView, Int32ArrayView, or Float32ArrayView.
func IsTypedArrayViewType(name string) bool {
	return name == "Uint8ArrayView" || name == "Int32ArrayView" || name == "Float32ArrayView"
}

// TypedArrayViewElem returns the fixed-width scalar element type for a TypedArrayView name.
func TypedArrayViewElem(name string) (string, bool) {
	switch name {
	case "Uint8ArrayView":
		return "u8", true
	case "Int32ArrayView":
		return "i32", true
	case "Float32ArrayView":
		return "f32", true
	default:
		return "", false
	}
}

// IsCoroWaitFunc reports whether name is a coroutine yield wait token constructor.
func IsCoroWaitFunc(name string) bool {
	switch name {
	case "waitNextTick", "waitTicks", "waitFixedSeconds", "waitSignal", "waitTicksOrSignal":
		return true
	}
	return false
}

// IsDetMathFunc reports whether name is a deterministic transcendental, fixed-point, or PRNG builtin.
func IsDetMathFunc(name string) bool {
	switch name {
	case "detSinF32", "detSinF64", "detCosF32", "detCosF64", "detSinCosF32",
		"detAtan2F32", "detAtan2F64", "detAcosF32", "detExpF32", "detLog2F32",
		"fx32FromI32", "fx32ToI32", "fx32FromRaw", "fx32ToRaw",
		"fx64FromI64", "fx64ToI64", "fx64FromRaw", "fx64ToRaw",
		"fxMul", "fxDiv", "fxSqrt", "fxSin", "fxCos",
		"fx64Mul", "fx64Div", "fx64Sqrt",
		"vec2fx", "vec3fx",
		"pcg32Seed", "xoroshiro128PlusSeed":
		return true
	}
	return false
}

// GpuAtomicFuncs lists the 9 E6 32-bit integer GPU atomic intrinsics.
var GpuAtomicFuncs = map[string]bool{
	"gpuAtomicAdd":             true,
	"gpuAtomicSub":             true,
	"gpuAtomicMin":             true,
	"gpuAtomicMax":             true,
	"gpuAtomicAnd":             true,
	"gpuAtomicOr":              true,
	"gpuAtomicXor":             true,
	"gpuAtomicExchange":        true,
	"gpuAtomicCompareExchange": true,
}

// IsGpuAtomicFunc reports whether name is one of the 9 E6 GPU atomic built-ins.
func IsGpuAtomicFunc(name string) bool {
	return GpuAtomicFuncs[name]
}

// IsGpuIndexBuiltin reports whether name is a built-in GPU invocation/workgroup index intrinsic.
func IsGpuIndexBuiltin(name string) bool {
	switch name {
	case "gpuGlobalInvocationIdX", "gpuGlobalInvocationIdY", "gpuGlobalInvocationIdZ",
		"gpuLocalInvocationIdX", "gpuLocalInvocationIdY", "gpuLocalInvocationIdZ",
		"gpuWorkgroupIdX", "gpuWorkgroupIdY", "gpuWorkgroupIdZ",
		"gpuLocalInvocationIndex":
		return true
	}
	return false
}

type ConvSpec struct {
	Kind   string // "checked" | "wrap" | "reinterpret"
	Target string
	Source string // optional exact required source scalar (for *_from_* official R03 forms)
}

var ConversionFuncs = map[string]ConvSpec{
	"toI8": {Kind: "checked", Target: "i8"}, "i8Checked": {Kind: "checked", Target: "i8"},
	"toU8": {Kind: "checked", Target: "u8"}, "u8Checked": {Kind: "checked", Target: "u8"},
	"toI16": {Kind: "checked", Target: "i16"}, "i16Checked": {Kind: "checked", Target: "i16"},
	"toU16": {Kind: "checked", Target: "u16"}, "u16Checked": {Kind: "checked", Target: "u16"},
	"toI32": {Kind: "checked", Target: "i32"}, "i32Checked": {Kind: "checked", Target: "i32"},
	"toU32": {Kind: "checked", Target: "u32"}, "u32Checked": {Kind: "checked", Target: "u32"},
	"toI64": {Kind: "checked", Target: "i64"}, "i64Checked": {Kind: "checked", Target: "i64"},
	"toU64": {Kind: "checked", Target: "u64"}, "u64Checked": {Kind: "checked", Target: "u64"},
	"toIsize": {Kind: "checked", Target: "isize"}, "isizeChecked": {Kind: "checked", Target: "isize"},
	"toUsize": {Kind: "checked", Target: "usize"}, "usizeChecked": {Kind: "checked", Target: "usize"},
	"toF16": {Kind: "checked", Target: "f16"}, "f16Checked": {Kind: "checked", Target: "f16"},
	"toF32": {Kind: "checked", Target: "f32"}, "f32Checked": {Kind: "checked", Target: "f32"},
	"toF64": {Kind: "checked", Target: "f64"}, "f64Checked": {Kind: "checked", Target: "f64"},
	"wrapI8":       {Kind: "wrap", Target: "i8"},
	"wrapU8":       {Kind: "wrap", Target: "u8"},
	"wrapI16":      {Kind: "wrap", Target: "i16"},
	"wrapU16":      {Kind: "wrap", Target: "u16"},
	"wrapI32":      {Kind: "wrap", Target: "i32"},
	"wrapU32":      {Kind: "wrap", Target: "u32"},
	"wrapI64":      {Kind: "wrap", Target: "i64"},
	"wrapU64":      {Kind: "wrap", Target: "u64"},
	"wrapIsize":    {Kind: "wrap", Target: "isize"},
	"wrapUsize":    {Kind: "wrap", Target: "usize"},
	"f16ToU16Bits": {Kind: "reinterpret", Target: "u16", Source: "f16"},
	"u16BitsToF16": {Kind: "reinterpret", Target: "f16", Source: "u16"},
	"f32ToU32Bits": {Kind: "reinterpret", Target: "u32", Source: "f32"},
	"u32BitsToF32": {Kind: "reinterpret", Target: "f32", Source: "u32"},
	"f64ToU64Bits": {Kind: "reinterpret", Target: "u64", Source: "f64"},
	"u64BitsToF64": {Kind: "reinterpret", Target: "f64", Source: "u64"},
}

func init() {
	// Register all official R03 checked_<dst>_from_<src>, wrap_<dst>_from_<src>, and equal-width reinterpret_<dst>_from_<src>
	// conversion families into both tsfgConversionFuncs and tsfgUnifiedPreludeDts.
	numericTypes := []struct {
		name  string
		bits  int
		isInt bool
	}{
		{"i8", 8, true}, {"u8", 8, true},
		{"i16", 16, true}, {"u16", 16, true}, {"f16", 16, false},
		{"i32", 32, true}, {"u32", 32, true}, {"f32", 32, false},
		{"i64", 64, true}, {"u64", 64, true}, {"isize", 64, true}, {"usize", 64, true}, {"f64", 64, false},
	}
	var sb strings.Builder
	sb.WriteString("\n// Official R03 explicit scalar conversion families\n")
	for _, dst := range numericTypes {
		for _, src := range numericTypes {
			chk := fmt.Sprintf("checked_%s_from_%s", dst.name, src.name)
			ConversionFuncs[chk] = ConvSpec{Kind: "checked", Target: dst.name, Source: src.name}
			sb.WriteString(fmt.Sprintf("declare function %s(value: %s): %s;\n", chk, src.name, dst.name))

			if dst.isInt && src.isInt {
				wrp := fmt.Sprintf("wrap_%s_from_%s", dst.name, src.name)
				ConversionFuncs[wrp] = ConvSpec{Kind: "wrap", Target: dst.name, Source: src.name}
				sb.WriteString(fmt.Sprintf("declare function %s(value: %s): %s;\n", wrp, src.name, dst.name))
			}

			if dst.bits == src.bits {
				rei := fmt.Sprintf("reinterpret_%s_from_%s", dst.name, src.name)
				ConversionFuncs[rei] = ConvSpec{Kind: "reinterpret", Target: dst.name, Source: src.name}
				sb.WriteString(fmt.Sprintf("declare function %s(value: %s): %s;\n", rei, src.name, dst.name))
			}
		}
	}
	Dts = tsfgUnifiedPreludeBaseDts + sb.String()
}

// Source returns the complete built-in tsfg standard prelude declaration text (`tsfg.d.ts`).
func Source() string {
	return Dts
}

// IsWindowsDrivePath reports whether p starts with an ASCII Windows drive prefix (e.g. C:/).
func IsWindowsDrivePath(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && p[2] == '/'
}

// IsPath reports whether p refers to the built-in tsfg standard prelude file.
func IsPath(p string) bool {
	if p == Path {
		return true
	}
	return IsWindowsDrivePath(p) && strings.EqualFold(p[2:], Path)
}

// IsOwnedFunctionDecoratorName reports whether name is an admitted tsfg
// compile-time function decorator declared in the built-in prelude.
func IsOwnedFunctionDecoratorName(name string) bool {
	switch name {
	case "system", "gpu_kernel", "abi", "no_alloc", "no_gc", "no_host_io", "must_use", "interpreted",
		"fast_math", "fastMath",
		"coroutine", "stage", "on_add", "on_remove", "hierarchy_propagate", "rollback_safe",
		"test", "test_dual_tier", "max_fuel", "max_alloc_bytes", "property_test":
		return true
	default:
		return false
	}
}

// IsOwnedCallableDecoratorName reports whether name is an admitted tsfg
// callable decorator factory declared in the built-in prelude.
func IsOwnedCallableDecoratorName(name string) bool {
	switch name {
	case "gpu_kernel", "interpreted", "system", "stage", "on_add", "on_remove",
		"hierarchy_propagate", "test_dual_tier", "max_fuel", "max_alloc_bytes", "property_test":
		return true
	default:
		return false
	}
}
