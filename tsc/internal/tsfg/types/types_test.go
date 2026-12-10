// SPDX-License-Identifier: Apache-2.0
package types

import (
	"reflect"
	"testing"
)

func TestParseAndFormatRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		kind Kind
		want string
	}{
		{"i32", KindPrimitive, "i32"},
		{"bool", KindPrimitive, "bool"},
		{"Array<i32>", KindGeneric, "Array<i32>"},
		{"Map<string,Array<f64>>", KindGeneric, "Map<string,Array<f64>>"},
		{"Span<u8>", KindGeneric, "Span<u8>"},
		{"ReadSpan<i32>", KindGeneric, "ReadSpan<i32>"},
		{"[i32,string]", KindTuple, "[i32,string]"},
		{"ro:[i32,bool]", KindTuple, "ro:[i32,bool]"},
		{"[]", KindTuple, "[]"},
		{"ro:[]", KindTuple, "ro:[]"},
		{"fn(i32,string)->bool", KindFn, "fn(i32,string)->bool"},
		{"fn(i32)->(i8|undefined)", KindFn, "fn(i32)->(i8|undefined)"},
		{"fn()->void", KindFn, "fn()->void"},
		{"undefined|i32|null", KindUnion, "i32|null|undefined"},
		{"Array<fn(i32)->(bool|undefined)>|undefined", KindUnion, "Array<fn(i32)->(bool|undefined)>|undefined"},
		{"type:/src/main.ts:Foo", KindNamed, "type:/src/main.ts:Foo"},
	}
	for _, tc := range cases {
		parsed := Parse(tc.in)
		if parsed.Kind != tc.kind {
			t.Errorf("Parse(%q).Kind = %v, want %v", tc.in, parsed.Kind, tc.kind)
		}
		if got := parsed.Format(); got != tc.want {
			t.Errorf("Parse(%q).Format() = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStructuredHelpers(t *testing.T) {
	t.Parallel()
	arr := Parse("ReadonlyArray<i16>")
	if el, isRO, ok := arr.ArrayLikeElem(); !ok || !isRO || el.Format() != "i16" {
		t.Fatalf("ArrayLikeElem failed: el=%v isRO=%v ok=%v", el, isRO, ok)
	}
	sp := Parse("Span<f32>")
	if el, isMut, ok := sp.DirectSpan(); !ok || !isMut || el.Format() != "f32" {
		t.Fatalf("DirectSpan failed: el=%v isMut=%v ok=%v", el, isMut, ok)
	}
	m := Parse("Map<string,Array<i32>>")
	if k, v, ok := m.TwoGenericArgs("Map"); !ok || k.Format() != "string" || v.Format() != "Array<i32>" {
		t.Fatalf("TwoGenericArgs failed: k=%v v=%v ok=%v", k, v, ok)
	}
	if !Parse("i32").IsScalar() || !Parse("i32").IsIntScalar() || Parse("i32").IsFloatScalar() {
		t.Fatalf("scalar predicates failed for i32")
	}
	if !Parse("f64").IsFloatScalar() || Parse("f64").IsIntScalar() {
		t.Fatalf("scalar predicates failed for f64")
	}
	if got := RemoveNullishUnion("i32|null|undefined"); got != "i32" {
		t.Fatalf("RemoveNullishUnion = %q", got)
	}
	if got := AddUndefinedUnion("i32"); got != "i32|undefined" {
		t.Fatalf("AddUndefinedUnion = %q", got)
	}
	if elems, anyRO, allArr := ParseSpanOwnerArrayType("Array<i32>|ReadonlyArray<i32>"); !allArr || !anyRO || !reflect.DeepEqual(elems, []string{"i32"}) {
		t.Fatalf("ParseSpanOwnerArrayType = (%v, %v, %v)", elems, anyRO, allArr)
	}
}

func TestNormalizeTypeText(t *testing.T) {
	t.Parallel()
	if got := NormalizeTypeText("(x: i32) => i8 | undefined"); got != "fn(i32)->(i8|undefined)" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeTypeText("(x: i32) => i8[]"); got != "fn(i32)->Array<i8>" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeTypeText("((x: i32) => i8) | undefined"); got != "fn(i32)->i8|undefined" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizeTypeText("((type:{x:i32})=>void)"); got != "fn({x:i32})->void" {
		t.Fatalf("got %q", got)
	}
}

func TestScratchVecAndByteViewHelpers(t *testing.T) {
	t.Parallel()
	if el, isMut, ok := IsDirectScratchSpanType("ScratchSpan<f32>"); !ok || !isMut || el != "f32" {
		t.Fatalf("ScratchSpan<f32> = (%q, %v, %v)", el, isMut, ok)
	}
	if el, isMut, ok := IsDirectScratchSpanType("ReadScratchSpan<u8>"); !ok || isMut || el != "u8" {
		t.Fatalf("ReadScratchSpan<u8> = (%q, %v, %v)", el, isMut, ok)
	}
	if !IsReadOnlyIndexableType("ReadScratchSpan<u8>") || IsReadOnlyIndexableType("ScratchSpan<u8>") {
		t.Fatalf("ReadScratchSpan/ScratchSpan readonly indexable mismatch")
	}
	if el, ok := ExtractIndexableElem("ScratchSpan<i32>"); !ok || el != "i32" {
		t.Fatalf("ExtractIndexableElem(ScratchSpan<i32>) = (%q, %v)", el, ok)
	}
	if SpanTypeHasAny("ScratchSpan<f32>") || !ScratchTypeHasAny("ScratchSpan<f32>|undefined") || !ScratchTypeHasAny("ScratchArena") {
		t.Fatalf("ScratchTypeHasAny/SpanTypeHasAny separation mismatch")
	}
	if el, isMut, ok := IsDirectSpanType("ByteReader"); !ok || isMut || el != "u8" {
		t.Fatalf("ByteReader IsDirectSpanType = (%q, %v, %v)", el, isMut, ok)
	}
	if el, isMut, ok := IsDirectSpanType("ByteWriter"); !ok || !isMut || el != "u8" {
		t.Fatalf("ByteWriter IsDirectSpanType = (%q, %v, %v)", el, isMut, ok)
	}
	if !IsKnownBuiltinContainer("Vec3f") || !IsKnownBuiltinContainer("Mat4f") || !IsKnownBuiltinContainer("ScratchArena") || !IsKnownBuiltinContainer("ByteReader") {
		t.Fatalf("IsKnownBuiltinContainer missing E1/E2 builtins")
	}
}
