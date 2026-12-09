// SPDX-License-Identifier: Apache-2.0
package compat

import (
	"reflect"
	"testing"
)

func TestNumericWidthAndRanges(t *testing.T) {
	t.Parallel()
	if bits, signed, isFloat, ok := NumericWidth("i16"); !ok || bits != 16 || !signed || isFloat {
		t.Fatalf("i16 width unexpected: %d %v %v %v", bits, signed, isFloat, ok)
	}
	if bits, signed, isFloat, ok := NumericWidth("u64"); !ok || bits != 64 || signed || isFloat {
		t.Fatalf("u64 width unexpected: %d %v %v %v", bits, signed, isFloat, ok)
	}
	if bits, signed, isFloat, ok := NumericWidth("f16"); !ok || bits != 16 || !signed || !isFloat {
		t.Fatalf("f16 width unexpected: %d %v %v %v", bits, signed, isFloat, ok)
	}

	v, ok := ParseExactIntLiteral("0xFF", false)
	if !ok || !CheckIntLiteralInRange(v, "u8") || CheckIntLiteralInRange(v, "i8") {
		t.Fatalf("0xFF range check failed")
	}
	neg128, ok := ParseExactIntLiteral("128", true)
	if !ok || !CheckIntLiteralInRange(neg128, "i8") || CheckIntLiteralInRange(neg128, "u8") {
		t.Fatalf("-128 range check failed")
	}
	if _, bitsHex, ok := ParseFloatLiteralToTarget("1.5", false, "f16"); !ok || bitsHex != "3e00" {
		t.Fatalf("f16 1.5 bits = %q ok=%v, want 3e00", bitsHex, ok)
	}
	if _, _, ok := ParseFloatLiteralToTarget("65520", false, "f16"); ok {
		t.Fatalf("f16 overflow 65520 should be rejected")
	}
}

func TestBinaryNumericResultType(t *testing.T) {
	t.Parallel()
	if got := BinaryNumericResultType("+", "i32", "i32", false, false, nil, nil); got != "i32" {
		t.Fatalf("i32 + i32 = %q", got)
	}
	if got := BinaryNumericResultType("+", "i32", "f64", false, false, nil, nil); got != "unknown" {
		t.Fatalf("mixed i32 + f64 should be unknown, got %q", got)
	}
	if got := BinaryNumericResultType("+", "string", "i32", false, false, nil, nil); got != "string" {
		t.Fatalf("string + i32 = %q", got)
	}
	if got := BinaryNumericResultType("<<", "u64", "i32", false, false, nil, nil); got != "u64" {
		t.Fatalf("u64 << i32 = %q", got)
	}
}

func TestResolveBuiltinMembers(t *testing.T) {
	t.Parallel()
	if ty, ro, ok := ResolveBuiltinField("Array<i32>", "length"); !ok || ro || ty != "u32" {
		t.Fatalf("Array<i32>.length = (%q, %v, %v)", ty, ro, ok)
	}
	if ty, ro, ok := ResolveBuiltinField("ReadonlyArray<i32>", "length"); !ok || !ro || ty != "u32" {
		t.Fatalf("ReadonlyArray<i32>.length = (%q, %v, %v)", ty, ro, ok)
	}
	if ty, ro, ok := ResolveBuiltinField("ro:[i32,string]", "1"); !ok || !ro || ty != "string" {
		t.Fatalf("ro:[i32,string][1] = (%q, %v, %v)", ty, ro, ok)
	}
	if ps, rt, ok := ResolveBuiltinMethod("Map<string,i32>", "get"); !ok || !reflect.DeepEqual(ps, []string{"string"}) || rt != "i32|undefined" {
		t.Fatalf("Map.get = (%v, %q, %v)", ps, rt, ok)
	}
	if _, _, ok := ResolveBuiltinMethod("ReadonlyArray<i32>", "push"); ok {
		t.Fatalf("ReadonlyArray.push should be rejected")
	}
}
