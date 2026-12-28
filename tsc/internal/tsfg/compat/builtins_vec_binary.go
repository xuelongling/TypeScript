// SPDX-License-Identifier: Apache-2.0
// Typing, member resolution, assignability, and cast soundness for E1 scratch views and E2 SIMD math / binary codec builtins.
package compat

import (
	"fmt"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// ResolveVecOrBinaryBuiltinField resolves readonly fields on Vec2f..Mat4f, ScratchSpan/ReadScratchSpan, and ByteReader/ByteWriter.
func ResolveVecOrBinaryBuiltinField(actualType, name string) (string, bool, bool) {
	switch actualType {
	case "Vec2f":
		switch name {
		case "x", "y":
			return "f32", true, true
		case "xy":
			return "Vec2f", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Vec3f":
		switch name {
		case "x", "y", "z":
			return "f32", true, true
		case "xy":
			return "Vec2f", true, true
		case "xyz":
			return "Vec3f", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Vec4f":
		switch name {
		case "x", "y", "z", "w":
			return "f32", true, true
		case "xy", "zw":
			return "Vec2f", true, true
		case "xyz":
			return "Vec3f", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Quatf":
		switch name {
		case "x", "y", "z", "w":
			return "f32", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Vec2fx":
		switch name {
		case "x", "y":
			return "fx32", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Vec3fx":
		switch name {
		case "x", "y", "z":
			return "fx32", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "Mat4f":
		switch name {
		case "c0", "c1", "c2", "c3":
			return "Vec4f", true, true
		case "__tsfgVecKind":
			return "string", true, true
		}
		return "", false, false
	case "ByteReader", "ByteWriter":
		if name == "offset" || name == "remaining" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, _, ok := types.IsDirectScratchSpanType(actualType); ok {
		if name == "length" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, ok := types.IsDirectWorkgroupSharedType(actualType); ok {
		if name == "length" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, _, ok := types.ParseTwoGenericArgs(actualType, "SmallVec"); ok {
		if name == "length" || name == "capacity" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, _, _, ok := types.ParseThreeGenericArgs(actualType, "FixedMap"); ok {
		if name == "size" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, _, ok := types.ParseTwoGenericArgs(actualType, "FixedSet"); ok {
		if name == "size" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, ok := types.ParseGenericArg(actualType, "BitSet"); ok {
		if name == "capacity" {
			return "u32", true, true
		}
		return "", false, false
	}
	return "", false, false
}

// ResolveVecOrBinaryBuiltinMethod resolves method signatures on ScratchArena, ByteReader, and ByteWriter.
func ResolveVecOrBinaryBuiltinMethod(actualType, name string) ([]string, string, bool) {
	switch actualType {
	case "ScratchArena":
		switch name {
		case "allocSpan":
			return []string{"u32"}, "", true
		case "allocReadSpan":
			return nil, "", true
		case "scopeMark":
			return nil, "ScratchMarkGuard", true
		case "format":
			return nil, "StringView", true
		}
		return nil, "", false
	case "ScratchMarkGuard", "ProfilerZoneGuard":
		if name == "dispose" {
			return nil, "void", true
		}
		return nil, "", false
	case "Vec2f", "Vec3f", "Vec4f":
		switch name {
		case "add", "sub", "mul", "div", "min", "max":
			return []string{actualType}, actualType, true
		case "scale":
			return []string{"f32"}, actualType, true
		case "dot":
			return []string{actualType}, "f32", true
		case "cross":
			if actualType == "Vec3f" {
				return []string{"Vec3f"}, "Vec3f", true
			}
		case "len", "lenSq":
			return nil, "f32", true
		case "norm":
			return nil, actualType, true
		case "lerp":
			return []string{actualType, "f32"}, actualType, true
		case "clamp":
			return []string{actualType, actualType}, actualType, true
		}
		return nil, "", false
	case "Quatf":
		switch name {
		case "mul":
			return []string{"Quatf"}, "Quatf", true
		case "rot":
			return []string{"Vec3f"}, "Vec3f", true
		case "norm":
			return nil, "Quatf", true
		case "lerp", "slerp":
			return []string{"Quatf", "f32"}, "Quatf", true
		}
		return nil, "", false
	case "Mat4f":
		switch name {
		case "mul":
			return []string{"Mat4f"}, "Mat4f", true
		case "transformVec4":
			return []string{"Vec4f"}, "Vec4f", true
		case "transformPoint3":
			return []string{"Vec3f"}, "Vec3f", true
		case "transpose":
			return nil, "Mat4f", true
		}
		return nil, "", false
	case "fx32", "fx64":
		switch name {
		case "add", "sub", "mul", "div", "scale", "dot":
			return []string{actualType}, actualType, true
		case "len", "lenSq":
			return nil, actualType, true
		}
		return nil, "", false
	case "Vec2fx", "Vec3fx":
		switch name {
		case "add", "sub", "mul", "div":
			return []string{actualType}, actualType, true
		case "scale":
			return []string{"fx32"}, actualType, true
		case "dot":
			return []string{actualType}, "fx32", true
		case "len", "lenSq":
			return nil, "fx32", true
		}
		return nil, "", false
	case "ByteReader":
		switch name {
		case "seek":
			return []string{"u32"}, "void", true
		case "readU8":
			return nil, "u8", true
		case "readI8":
			return nil, "i8", true
		case "readU16LE", "readU16BE":
			return nil, "u16", true
		case "readI16LE", "readI16BE":
			return nil, "i16", true
		case "readI32LE", "readI32BE":
			return nil, "i32", true
		case "readU32LE", "readU32BE":
			return nil, "u32", true
		case "readI64LE", "readI64BE":
			return nil, "i64", true
		case "readU64LE", "readU64BE":
			return nil, "u64", true
		case "readF32LE", "readF32BE":
			return nil, "f32", true
		case "readF64LE", "readF64BE":
			return nil, "f64", true
		}
		return nil, "", false
	case "CommandBuffer":
		switch name {
		case "spawn":
			return nil, "Handle<unknown>", true
		case "despawn":
			return []string{"Handle<unknown>"}, "void", true
		case "addComponent":
			return nil, "void", true
		case "removeComponent":
			return []string{"Handle<unknown>"}, "void", true
		}
		return nil, "", false
	case "ByteWriter":
		switch name {
		case "seek":
			return []string{"u32"}, "void", true
		case "writeU8":
			return []string{"u8"}, "void", true
		case "writeI8":
			return []string{"i8"}, "void", true
		case "writeU16LE", "writeU16BE":
			return []string{"u16"}, "void", true
		case "writeI16LE", "writeI16BE":
			return []string{"i16"}, "void", true
		case "writeI32LE", "writeI32BE":
			return []string{"i32"}, "void", true
		case "writeU32LE", "writeU32BE":
			return []string{"u32"}, "void", true
		case "writeI64LE", "writeI64BE":
			return []string{"i64"}, "void", true
		case "writeU64LE", "writeU64BE":
			return []string{"u64"}, "void", true
		case "writeF32LE", "writeF32BE":
			return []string{"f32"}, "void", true
		case "writeF64LE", "writeF64BE":
			return []string{"f64"}, "void", true
		case "writeUtf8":
			return []string{"string"}, "u32", true
		case "reset", "dispose":
			return nil, "void", true
		}
		return nil, "", false
	}
	if elem, _, ok := types.ParseTwoGenericArgs(actualType, "SmallVec"); ok {
		switch name {
		case "push":
			return []string{elem}, "void", true
		case "pop":
			return nil, elem, true
		case "get":
			return []string{"u32"}, elem, true
		case "set":
			return []string{"u32", elem}, "void", true
		case "clear":
			return nil, "void", true
		case "readSpan":
			return nil, "ReadSpan<" + elem + ">", true
		}
		return nil, "", false
	}
	if k, v, _, ok := types.ParseThreeGenericArgs(actualType, "FixedMap"); ok {
		switch name {
		case "set":
			return []string{k, v}, "void", true
		case "get":
			return []string{k}, types.AddUndefinedUnion(v), true
		case "has", "delete":
			return []string{k}, "bool", true
		case "clear":
			return nil, "void", true
		case "keyAt":
			return []string{"u32"}, types.AddUndefinedUnion(k), true
		case "valueAt":
			return []string{"u32"}, types.AddUndefinedUnion(v), true
		case "slotCount":
			return nil, "u32", true
		}
		return nil, "", false
	}
	if k, _, ok := types.ParseTwoGenericArgs(actualType, "FixedSet"); ok {
		switch name {
		case "add", "has", "delete":
			return []string{k}, "bool", true
		case "clear":
			return nil, "void", true
		case "keyAt":
			return []string{"u32"}, types.AddUndefinedUnion(k), true
		case "slotCount":
			return nil, "u32", true
		}
		return nil, "", false
	}
	if _, ok := types.ParseGenericArg(actualType, "BitSet"); ok {
		switch name {
		case "set", "clear", "toggle":
			return []string{"u32"}, "void", true
		case "has":
			return []string{"u32"}, "bool", true
		case "count":
			return nil, "u32", true
		case "nextSetBit":
			return []string{"u32"}, "i32", true
		case "unionWith", "intersectWith", "differenceWith":
			return []string{actualType}, "void", true
		case "reset":
			return nil, "void", true
		}
		return nil, "", false
	}
	return nil, "", false
}

// CheckVecScratchBinaryErasure rejects widening/erasing ScratchArena, ScratchSpan<T>, or ReadScratchSpan<T>
// into any non-scratch target (including `unknown`, `{}`, `Span<T>`, `ReadSpan<T>`, or `Array<T>`).
func (c *Checker) CheckVecScratchBinaryErasure(expected, actual string, sf *ast.SourceFile, node *ast.Node) bool {
	if types.ScratchTypeHasAny(actual) && expected != "never" && !types.ScratchTypeHasAny(expected) {
		c.host.AddError("r03-scratch-escape", "r03-scratch", "semantic",
			fmt.Sprintf("non-escaping scratch type '%s' cannot be widened or converted to non-scratch type '%s'", actual, expected), sf, node)
		return true
	}
	if types.IsScratchType(expected) && !types.ScratchTypeHasAny(actual) && actual != "never" && len(types.SplitUnionTopLevel(actual)) == 1 {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign non-scratch type '%s' to scratch type '%s'", actual, expected), sf, node)
		return true
	}
	if types.CommandBufferTypeHasAny(actual) && expected != "never" && !types.CommandBufferTypeHasAny(expected) {
		c.host.AddError("r10-cmdbuf-escape", "r01-kernel", "semantic",
			fmt.Sprintf("non-escaping CommandBuffer '%s' cannot be widened or converted to '%s'", actual, expected), sf, node)
		return true
	}
	if types.IsCommandBufferType(expected) && !types.CommandBufferTypeHasAny(actual) && actual != "never" && len(types.SplitUnionTopLevel(actual)) == 1 {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to CommandBuffer", actual), sf, node)
		return true
	}
	if types.WorkgroupSharedTypeHasAny(actual) && expected != "never" && !types.WorkgroupSharedTypeHasAny(expected) {
		c.host.AddError("r11-gpu-illegal-effect", "r01-gpu", "semantic",
			fmt.Sprintf("non-escaping WorkgroupShared view '%s' cannot be widened or converted to '%s'", actual, expected), sf, node)
		return true
	}
	if types.IsWorkgroupSharedType(expected) && !types.WorkgroupSharedTypeHasAny(actual) && actual != "never" && len(types.SplitUnionTopLevel(actual)) == 1 {
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot assign '%s' to WorkgroupShared type '%s'", actual, expected), sf, node)
		return true
	}
	return false
}

// IsVecScratchBinaryUnionArmMatch restricts union arm matching so scratch views, byte views, and nominal vec math types
// only match compatible arms (preventing spurious cross-arm diagnostics between ScratchSpan<T> and GC Span<T>).
func (c *Checker) IsVecScratchBinaryUnionArmMatch(expectedArm, actual string) (matched bool, handled bool) {
	expScratch := types.IsScratchType(expectedArm)
	actScratch := types.IsScratchType(actual)
	if expScratch || actScratch {
		if !expScratch || !actScratch {
			return false, true
		}
		if expectedArm == "ScratchArena" || actual == "ScratchArena" || expectedArm == "ScratchMarkGuard" || actual == "ScratchMarkGuard" {
			return expectedArm == actual, true
		}
		_, _, ok1 := types.IsDirectScratchSpanType(expectedArm)
		_, _, ok2 := types.IsDirectScratchSpanType(actual)
		return ok1 && ok2, true
	}
	if prelude.IsFixedPointType(expectedArm) || prelude.IsFixedPointType(actual) ||
		prelude.IsVecFxType(expectedArm) || prelude.IsVecFxType(actual) ||
		expectedArm == "ProfilerZoneGuard" || actual == "ProfilerZoneGuard" ||
		types.IsValueContainerType(expectedArm) || types.IsValueContainerType(actual) {
		return expectedArm == actual, true
	}
	if prelude.IsByteViewType(expectedArm) || prelude.IsByteViewType(actual) {
		return expectedArm == actual || (expectedArm == "ByteWriter" && actual == "ByteReader"), true
	}
	if types.IsCommandBufferType(expectedArm) || types.IsCommandBufferType(actual) {
		return expectedArm == actual, true
	}
	if types.IsWorkgroupSharedType(expectedArm) || types.IsWorkgroupSharedType(actual) {
		return types.IsWorkgroupSharedType(expectedArm) && types.IsWorkgroupSharedType(actual), true
	}
	if types.IsVecMathType(expectedArm) {
		return expectedArm == actual, true
	}
	if types.IsVecMathType(actual) {
		if pTD := c.typeByID[expectedArm]; pTD != nil {
			return c.BuiltinHasStructuralShape(actual, pTD), true
		}
		return expectedArm == actual, true
	}
	return false, false
}

// CheckVecScratchBinarySingleArm enforces exact nominal/capability rules for single-arm E1/E2 types.
func (c *Checker) CheckVecScratchBinarySingleArm(expected, actual string, sf *ast.SourceFile, node *ast.Node, depth int) bool {
	// 1. ScratchArena, ScratchMarkGuard & ScratchSpan<T> / ReadScratchSpan<T>
	if expected == "ScratchArena" || actual == "ScratchArena" || expected == "ScratchMarkGuard" || actual == "ScratchMarkGuard" {
		if expected != actual && actual != "never" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert '%s' to '%s'", actual, expected), sf, node)
		}
		return true
	}
	if e1, mut1, ok1 := types.IsDirectScratchSpanType(expected); ok1 {
		if e2, mut2, ok2 := types.IsDirectScratchSpanType(actual); ok2 {
			if mut1 && !mut2 {
				c.host.AddError("r01-span-readonly", "r01-spans", "types",
					fmt.Sprintf("cannot assign read-only scratch span '%s' to mutable target '%s'", actual, expected), sf, node)
				return true
			}
			if mut1 {
				c.CheckMutableSlotInvariant(e1, e2, sf, node, depth)
			} else {
				c.CheckScalarCompatDepth(e1, e2, sf, node, depth+1)
			}
			return true
		}
		if actual != "never" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot assign non-scratch type '%s' to scratch span '%s'", actual, expected), sf, node)
		}
		return true
	}
	if _, _, ok2 := types.IsDirectScratchSpanType(actual); ok2 {
		c.host.AddError("r03-scratch-escape", "r03-scratch", "semantic",
			fmt.Sprintf("non-escaping scratch type '%s' cannot be converted to '%s'", actual, expected), sf, node)
		return true
	}

	// 2. ByteReader & ByteWriter (nominal non-escaping binary cursor views)
	if prelude.IsByteViewType(expected) || prelude.IsByteViewType(actual) {
		if expected == actual || actual == "never" {
			return true
		}
		if expected == "ByteWriter" && actual == "ByteReader" {
			c.host.AddError("r01-span-readonly", "r01-spans", "types",
				"cannot assign read-only 'ByteReader' to mutable 'ByteWriter'", sf, node)
			return true
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to '%s'", actual, expected), sf, node)
		return true
	}

	// 2b. ProfilerZoneGuard, fixed-point scalars, Vec*fx, and value-plane containers
	if prelude.IsFixedPointType(expected) || prelude.IsFixedPointType(actual) {
		if expected == actual || actual == "never" {
			return true
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("implicit conversion from '%s' to '%s' is forbidden; use an explicit fixed-point conversion", actual, expected), sf, node)
		return true
	}
	if prelude.IsVecFxType(expected) || prelude.IsVecFxType(actual) || expected == "ProfilerZoneGuard" || actual == "ProfilerZoneGuard" {
		if expected == actual || actual == "never" {
			return true
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to '%s'", actual, expected), sf, node)
		return true
	}
	if types.IsValueContainerType(expected) || types.IsValueContainerType(actual) {
		if expected == actual || actual == "never" {
			return true
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to '%s'", actual, expected), sf, node)
		return true
	}

	// 3. Nominal value-plane math types: Vec2f, Vec3f, Vec4f, Quatf, Mat4f
	if types.IsVecMathType(expected) {
		if actual != expected && actual != "never" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot convert '%s' to nominal value-plane math type '%s'", actual, expected), sf, node)
		}
		return true
	}
	if types.IsVecMathType(actual) {
		if expected == actual || expected == "unknown" || c.IsEmptyOrTopObject(expected) {
			return true
		}
		if c.typeByID[expected] != nil {
			// Delegate to assignability's builtin-vs-TypeDecl check (rejects nominal class/value/component and mutable properties).
			return false
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert value-plane math type '%s' to '%s'", actual, expected), sf, node)
		return true
	}

	// 4. ECS CommandBuffer (nominal non-escaping @system context handle)
	if types.IsCommandBufferType(expected) || types.IsCommandBufferType(actual) {
		if expected == actual || actual == "never" {
			return true
		}
		if types.IsCommandBufferType(actual) {
			c.host.AddError("r10-cmdbuf-escape", "r01-kernel", "semantic",
				fmt.Sprintf("non-escaping CommandBuffer cannot be converted to '%s'", expected), sf, node)
			return true
		}
		c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
			fmt.Sprintf("cannot convert '%s' to CommandBuffer", actual), sf, node)
		return true
	}

	// 5. GPU WorkgroupShared<T> (nominal non-escaping workgroup shared buffer)
	if e1, ok1 := types.IsDirectWorkgroupSharedType(expected); ok1 {
		if e2, ok2 := types.IsDirectWorkgroupSharedType(actual); ok2 {
			c.CheckMutableSlotInvariant(e1, e2, sf, node, depth)
			return true
		}
		if actual != "never" {
			c.host.AddError("r01-d-scalar-type", "r01-conversions", "types",
				fmt.Sprintf("cannot assign '%s' to WorkgroupShared '%s'", actual, expected), sf, node)
		}
		return true
	}
	if _, ok2 := types.IsDirectWorkgroupSharedType(actual); ok2 {
		c.host.AddError("r11-gpu-illegal-effect", "r01-gpu", "semantic",
			fmt.Sprintf("non-escaping WorkgroupShared view '%s' cannot be converted to '%s'", actual, expected), sf, node)
		return true
	}

	return false
}

// CheckVecScratchBinaryCast validates `as` casts involving scratch views, byte views, and nominal SIMD math types.
func (c *Checker) CheckVecScratchBinaryCast(targetType, actual string, sf *ast.SourceFile, node *ast.Node) bool {
	if types.ScratchTypeHasAny(actual) && targetType != "never" && !types.ScratchTypeHasAny(targetType) {
		c.host.AddError("r03-scratch-escape", "r03-scratch", "semantic",
			fmt.Sprintf("'as %s' cannot widen or erase non-escaping scratch type '%s'", targetType, actual), sf, node)
		return true
	}
	if types.CommandBufferTypeHasAny(actual) && targetType != "never" && !types.CommandBufferTypeHasAny(targetType) {
		c.host.AddError("r10-cmdbuf-escape", "r01-kernel", "semantic",
			fmt.Sprintf("'as %s' cannot widen or erase non-escaping CommandBuffer '%s'", targetType, actual), sf, node)
		return true
	}
	if types.WorkgroupSharedTypeHasAny(actual) && targetType != "never" && !types.WorkgroupSharedTypeHasAny(targetType) {
		c.host.AddError("r11-gpu-illegal-effect", "r01-gpu", "semantic",
			fmt.Sprintf("'as %s' cannot widen or erase non-escaping WorkgroupShared view '%s'", targetType, actual), sf, node)
		return true
	}
	if len(types.SplitUnionTopLevel(targetType)) > 1 || len(types.SplitUnionTopLevel(actual)) > 1 {
		return false
	}
	if types.IsScratchType(targetType) || types.IsScratchType(actual) ||
		prelude.IsByteViewType(targetType) || prelude.IsByteViewType(actual) ||
		prelude.IsFixedPointType(targetType) || prelude.IsFixedPointType(actual) ||
		prelude.IsVecFxType(targetType) || prelude.IsVecFxType(actual) ||
		targetType == "ProfilerZoneGuard" || actual == "ProfilerZoneGuard" ||
		types.IsValueContainerType(targetType) || types.IsValueContainerType(actual) ||
		types.IsVecMathType(targetType) || types.IsVecMathType(actual) ||
		types.IsCommandBufferType(targetType) || types.IsCommandBufferType(actual) ||
		types.IsWorkgroupSharedType(targetType) || types.IsWorkgroupSharedType(actual) {
		return c.CheckVecScratchBinarySingleArm(targetType, actual, sf, node, 0)
	}
	return false
}

// CanVecScratchBinaryOverlap reports whether two non-scalar types involving E1/E2 builtins can overlap at runtime.
func (c *Checker) CanVecScratchBinaryOverlap(a, b string) (overlap bool, handled bool) {
	if types.IsScratchType(a) || types.IsScratchType(b) {
		if !types.IsScratchType(a) || !types.IsScratchType(b) {
			return false, true
		}
		if a == "ScratchArena" || b == "ScratchArena" || a == "ScratchMarkGuard" || b == "ScratchMarkGuard" {
			return a == b, true
		}
		e1, _, ok1 := types.IsDirectScratchSpanType(a)
		e2, _, ok2 := types.IsDirectScratchSpanType(b)
		return ok1 && ok2 && e1 == e2, true
	}
	if prelude.IsByteViewType(a) || prelude.IsByteViewType(b) {
		return a == b, true
	}
	if types.IsCommandBufferType(a) || types.IsCommandBufferType(b) {
		return a == b, true
	}
	if types.IsWorkgroupSharedType(a) || types.IsWorkgroupSharedType(b) {
		e1, ok1 := types.IsDirectWorkgroupSharedType(a)
		e2, ok2 := types.IsDirectWorkgroupSharedType(b)
		return ok1 && ok2 && e1 == e2, true
	}
	if types.IsVecMathType(a) || types.IsVecMathType(b) {
		if a == b {
			return true, true
		}
		if types.IsVecMathType(a) && c.typeByID[b] != nil {
			return c.BuiltinHasStructuralShape(a, c.typeByID[b]), true
		}
		if types.IsVecMathType(b) && c.typeByID[a] != nil {
			return c.BuiltinHasStructuralShape(b, c.typeByID[a]), true
		}
		return false, true
	}
	return false, false
}

// IsVecScratchBinarySubtype implements structural/nominal subtyping for E1/E2 builtins.
func (c *Checker) IsVecScratchBinarySubtype(superT, subT string, depth int) (isSub bool, handled bool) {
	if types.IsScratchType(superT) || types.IsScratchType(subT) {
		if !types.IsScratchType(superT) || !types.IsScratchType(subT) {
			return false, true
		}
		if superT == "ScratchArena" || subT == "ScratchArena" || superT == "ScratchMarkGuard" || subT == "ScratchMarkGuard" {
			return superT == subT, true
		}
		e1, mut1, ok1 := types.IsDirectScratchSpanType(superT)
		e2, mut2, ok2 := types.IsDirectScratchSpanType(subT)
		if !ok1 || !ok2 || (mut1 && !mut2) {
			return false, true
		}
		return c.isTsCovariantSubtype(e1, e2, depth+1), true
	}
	if prelude.IsByteViewType(superT) || prelude.IsByteViewType(subT) ||
		prelude.IsFixedPointType(superT) || prelude.IsFixedPointType(subT) ||
		prelude.IsVecFxType(superT) || prelude.IsVecFxType(subT) ||
		superT == "ProfilerZoneGuard" || subT == "ProfilerZoneGuard" ||
		types.IsValueContainerType(superT) || types.IsValueContainerType(subT) {
		return superT == subT, true
	}
	if types.IsCommandBufferType(superT) || types.IsCommandBufferType(subT) {
		return superT == subT, true
	}
	if types.IsWorkgroupSharedType(superT) || types.IsWorkgroupSharedType(subT) {
		e1, ok1 := types.IsDirectWorkgroupSharedType(superT)
		e2, ok2 := types.IsDirectWorkgroupSharedType(subT)
		return ok1 && ok2 && e1 == e2, true
	}
	if types.IsVecMathType(superT) {
		return superT == subT, true
	}
	if types.IsVecMathType(subT) {
		if superT == subT {
			return true, true
		}
		if td1 := c.typeByID[superT]; td1 != nil && td1.Kind != "class" && td1.Kind != "value" && td1.Kind != "component" {
			return c.BuiltinHasStructuralShape(subT, td1), true
		}
		return false, true
	}
	return false, false
}

// IsVecScratchBinaryUnsafeDowncast reports whether casting `ap` to `tp` is an unsafe downcast for E1/E2 builtins.
func (c *Checker) IsVecScratchBinaryUnsafeDowncast(tp, ap string, depth int) (unsafe bool, handled bool) {
	if types.IsScratchType(tp) {
		if tp == ap {
			return false, true
		}
		if e1, mut1, ok1 := types.IsDirectScratchSpanType(tp); ok1 {
			if e2, mut2, ok2 := types.IsDirectScratchSpanType(ap); ok2 {
				if mut1 && !mut2 {
					return true, true
				}
				return e1 != e2 && c.IsUnsafeScalarDowncast(e1, e2, depth+1), true
			}
		}
		return true, true
	}
	if prelude.IsByteViewType(tp) || types.IsVecMathType(tp) || types.IsCommandBufferType(tp) ||
		prelude.IsFixedPointType(tp) || prelude.IsVecFxType(tp) || tp == "ProfilerZoneGuard" ||
		types.IsValueContainerType(tp) {
		return ap != tp, true
	}
	if e1, ok1 := types.IsDirectWorkgroupSharedType(tp); ok1 {
		if e2, ok2 := types.IsDirectWorkgroupSharedType(ap); ok2 {
			return e1 != e2, true
		}
		return true, true
	}
	return false, false
}

// VecScratchBinaryHasDeepMutableSurface reports mutability for E1/E2 builtin types under DeepReadonly checks.
func VecScratchBinaryHasDeepMutableSurface(ty string) (hasMut bool, handled bool) {
	if types.IsVecMathType(ty) || ty == "ByteReader" || prelude.IsFixedPointType(ty) || prelude.IsVecFxType(ty) {
		return false, true
	}
	if ty == "ByteWriter" || ty == "ScratchArena" || ty == "ScratchMarkGuard" || ty == "ProfilerZoneGuard" || ty == "CommandBuffer" || types.IsValueContainerType(ty) {
		return true, true
	}
	if _, ok := types.IsDirectWorkgroupSharedType(ty); ok {
		return true, true
	}
	if _, isMut, ok := types.IsDirectScratchSpanType(ty); ok {
		return isMut, true
	}
	return false, false
}
