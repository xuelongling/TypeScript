// SPDX-License-Identifier: Apache-2.0
// Canonical type string inspection, decomposition, and construction helpers for tsfg.
package types

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

// SingleArgContainers lists built-in single-parameter container types.
var SingleArgContainers = []string{
	"Array", "ReadonlyArray", "ReadSpan", "Span", "ReadScratchSpan", "ScratchSpan", "Set", "ReadonlySet",
	"StorageReadBuffer", "StorageBuffer", "UniformBuffer", "WorkgroupShared", "BindlessBuffers", "BindlessTextures2D", "PushConstants", "GpuTexture2D", "Handle", "Promise", "PromiseLike",
	"Lookup", "EventWriter", "EventReader", "Res", "ResMut", "DecodeResult", "BitSet",
}

// TwoArgContainers lists built-in two-parameter container types.
var TwoArgContainers = []string{
	"Map", "ReadonlyMap", "Record", "FixedArray", "Pair", "CoroStep", "SmallVec", "FixedSet",
}

// ThreeArgContainers lists built-in three-parameter container types.
var ThreeArgContainers = []string{
	"FixedMap",
}

// UnwrapOuterParens strips balanced outer parentheses wrapping the entire expression.
func UnwrapOuterParens(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		matchedEnd := false
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(', '<', '[':
				depth++
			case '>':
				if i > 0 && s[i-1] == '-' {
					continue
				}
				depth--
			case ')', ']':
				depth--
				if depth == 0 && i == len(s)-1 {
					matchedEnd = true
				}
			}
			if depth == 0 && i < len(s)-1 {
				break
			}
		}
		if !matchedEnd {
			break
		}
		s = s[1 : len(s)-1]
	}
	return s
}

// FormatFnSigType formats canonical HIR function signature text (`fn(p1,p2)->R`).
func FormatFnSigType(params []string, ret string) string {
	if len(SplitUnionTopLevel(ret)) > 1 {
		return "fn(" + strings.Join(params, ",") + ")->(" + ret + ")"
	}
	return "fn(" + strings.Join(params, ",") + ")->" + ret
}

// SplitUnionTopLevel splits top-level `|` union arms while respecting balanced delimiters and `->`.
func SplitUnionTopLevel(t string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && t[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
		case ')', ']':
			depth--
		case '|':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(t[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(t[start:]))
	return parts
}

// CanonicalUnion flattens, deduplicates, and sorts union arms into canonical HIR form.
func CanonicalUnion(parts []string) string {
	seen := map[string]bool{}
	var uniq []string
	for _, p := range parts {
		for _, sub := range SplitUnionTopLevel(p) {
			if sub != "" && !seen[sub] {
				seen[sub] = true
				uniq = append(uniq, sub)
			}
		}
	}
	if len(uniq) == 0 {
		return "unknown"
	}
	sort.Strings(uniq)
	return strings.Join(uniq, "|")
}

// AddUndefinedUnion adds `undefined` to a type string in sorted canonical union order.
func AddUndefinedUnion(t string) string {
	parts := SplitUnionTopLevel(t)
	if slices.Contains(parts, "undefined") {
		return t
	}
	parts = append(parts, "undefined")
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// RemoveNullishUnion removes `null` and `undefined` arms from a union, returning `never` if empty.
func RemoveNullishUnion(t string) string {
	var out []string
	for _, p := range SplitUnionTopLevel(t) {
		if p != "null" && p != "undefined" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return "never"
	}
	return strings.Join(out, "|")
}

// IsNullishUnion reports whether t is a multi-arm union containing `null` or `undefined`.
func IsNullishUnion(t string) bool {
	parts := SplitUnionTopLevel(t)
	return len(parts) > 1 && (slices.Contains(parts, "null") || slices.Contains(parts, "undefined"))
}

// ParseGenericArg extracts the single type argument from `wrapper<T>` respecting balanced angle brackets.
func ParseGenericArg(t, wrapper string) (string, bool) {
	prefix := wrapper + "<"
	if !strings.HasPrefix(t, prefix) || !strings.HasSuffix(t, ">") {
		return "", false
	}
	inner := t[len(prefix) : len(t)-1]
	depth := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
			if depth < 0 {
				return "", false
			}
		}
	}
	if depth != 0 {
		return "", false
	}
	return inner, true
}

// ParseTwoGenericArgs extracts both type arguments from `wrapper<K,V>` respecting balanced delimiters.
func ParseTwoGenericArgs(t, wrapper string) (string, string, bool) {
	inner, ok := ParseGenericArg(t, wrapper)
	if !ok {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
		case ')', ']':
			depth--
		case ',':
			if depth == 0 {
				return strings.TrimSpace(inner[:i]), strings.TrimSpace(inner[i+1:]), true
			}
		}
	}
	return "", "", false
}

// ParseThreeGenericArgs extracts three type arguments from `wrapper<K,V,Cap>` respecting balanced delimiters.
func ParseThreeGenericArgs(t, wrapper string) (string, string, string, bool) {
	inner, ok := ParseGenericArg(t, wrapper)
	if !ok {
		return "", "", "", false
	}
	parts := SplitTopLevel(inner, ',')
	if len(parts) != 3 {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// IsValueContainerType reports whether t is SmallVec<...>, FixedMap<...>, FixedSet<...>, or BitSet<...>.
func IsValueContainerType(t string) bool {
	if _, ok := ParseGenericArg(t, "BitSet"); ok {
		return true
	}
	if _, _, ok := ParseTwoGenericArgs(t, "SmallVec"); ok {
		return true
	}
	if _, _, ok := ParseTwoGenericArgs(t, "FixedSet"); ok {
		return true
	}
	if _, _, _, ok := ParseThreeGenericArgs(t, "FixedMap"); ok {
		return true
	}
	return false
}

// ParseTupleOrEmpty parses `[T1,T2]`, `[]`, `ro:[T1,T2]`, or `ro:[]`.
func ParseTupleOrEmpty(t string) ([]string, bool, bool) {
	isRO := strings.HasPrefix(t, "ro:")
	raw := strings.TrimPrefix(t, "ro:")
	if raw == "[]" {
		return nil, isRO, true
	}
	if elems := ParseTupleTypes(raw); len(elems) > 0 {
		return elems, isRO, true
	}
	return nil, false, false
}

// ParseTupleTypes parses a non-empty tuple `[T1,T2]` or `ro:[T1,T2]`.
func ParseTupleTypes(t string) []string {
	t = strings.TrimPrefix(t, "ro:")
	if !strings.HasPrefix(t, "[") || !strings.HasSuffix(t, "]") {
		return nil
	}
	inner := t[1 : len(t)-1]
	if inner == "" {
		return nil
	}
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue // skip `->` arrow in `fn(...)->R`
			}
			depth--
			if depth < 0 {
				return nil
			}
		case ')', ']':
			depth--
			if depth < 0 {
				return nil
			}
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil
	}
	out = append(out, strings.TrimSpace(inner[start:]))
	return out
}

// ParseFnSigType parses canonical `fn(P1,P2)->R` function signatures, rejecting top-level unions.
func ParseFnSigType(sig string) ([]string, string, bool) {
	if !strings.HasPrefix(sig, "fn(") {
		return nil, "", false
	}
	depth := 0
	closeIdx := -1
	for i := 2; i < len(sig); i++ {
		switch sig[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && sig[i-1] == '-' {
				continue
			}
			depth--
			if depth < 0 {
				return nil, "", false
			}
		case ')', ']':
			depth--
			if depth == 0 && sig[i] == ')' {
				closeIdx = i
				break
			}
			if depth < 0 {
				return nil, "", false
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 3 || closeIdx+3 > len(sig) || sig[closeIdx:closeIdx+3] != ")->" {
		return nil, "", false
	}
	ret := sig[closeIdx+3:]
	rDepth := 0
	for i := 0; i < len(ret); i++ {
		switch ret[i] {
		case '<', '(', '[':
			rDepth++
		case '>':
			if i > 0 && ret[i-1] == '-' {
				continue
			}
			rDepth--
		case ')', ']':
			rDepth--
		case '|':
			if rDepth == 0 {
				return nil, "", false
			}
		}
	}
	ret = UnwrapOuterParens(ret)
	inner := sig[3:closeIdx]
	if inner == "" {
		return nil, ret, true
	}
	var params []string
	pDepth := 0
	start := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			pDepth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue
			}
			pDepth--
		case ')', ']':
			pDepth--
		case ',':
			if pDepth == 0 {
				params = append(params, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	params = append(params, strings.TrimSpace(inner[start:]))
	return params, ret, true
}

// ParseArrayLikeElem extracts element type and readonly flag for Array<T> / ReadonlyArray<T>.
func ParseArrayLikeElem(t string) (elem string, isReadonly bool, ok bool) {
	if el, okA := ParseGenericArg(t, "Array"); okA {
		return el, false, true
	}
	if el, okR := ParseGenericArg(t, "ReadonlyArray"); okR {
		return el, true, true
	}
	return "", false, false
}

// IsReadOnlyIndexableType reports whether t is a read-only indexed container or tuple.
func IsReadOnlyIndexableType(t string) bool {
	if strings.HasPrefix(t, "ro:[") {
		return true
	}
	if _, ok := ParseGenericArg(t, "ReadonlyArray"); ok {
		return true
	}
	if _, ok := ParseGenericArg(t, "ReadSpan"); ok {
		return true
	}
	if _, ok := ParseGenericArg(t, "ReadScratchSpan"); ok {
		return true
	}
	if _, ok := ParseGenericArg(t, "StorageReadBuffer"); ok {
		return true
	}
	if _, ok := ParseGenericArg(t, "BindlessBuffers"); ok {
		return true
	}
	if _, ok := ParseGenericArg(t, "BindlessTextures2D"); ok {
		return true
	}
	return false
}

// IsKnownBuiltinContainer reports whether t is a known built-in container, value-plane builtin, view, string, or tuple.
func IsKnownBuiltinContainer(t string) bool {
	if t == "string" || t == "StringView" || t == "ScratchArena" || t == "ScratchMarkGuard" || t == "ProfilerZoneGuard" ||
		t == "CommandBuffer" || t == "IndirectDispatchArgs" || prelude.IsByteViewType(t) || prelude.IsVecMathType(t) || prelude.IsVecFxType(t) {
		return true
	}
	for _, wrap := range SingleArgContainers {
		if _, ok := ParseGenericArg(t, wrap); ok {
			return true
		}
	}
	for _, wrap := range TwoArgContainers {
		if _, _, ok := ParseTwoGenericArgs(t, wrap); ok {
			return true
		}
	}
	for _, wrap := range ThreeArgContainers {
		if _, _, _, ok := ParseThreeGenericArgs(t, wrap); ok {
			return true
		}
	}
	_, _, isTup := ParseTupleOrEmpty(t)
	return isTup
}

// IsParameterizedContainerOrFn reports whether t is a parameterized container, tuple, or function signature.
func IsParameterizedContainerOrFn(t string) bool {
	if _, ok := ExtractIndexableElem(t); ok {
		return true
	}
	for _, wrap := range []string{"Set", "Handle", "UniformBuffer", "PushConstants", "GpuTexture2D", "Promise", "PromiseLike"} {
		if _, ok := ParseGenericArg(t, wrap); ok {
			return true
		}
	}
	for _, wrap := range TwoArgContainers {
		if _, _, ok := ParseTwoGenericArgs(t, wrap); ok {
			return true
		}
	}
	if _, _, isTup := ParseTupleOrEmpty(t); isTup {
		return true
	}
	if _, _, ok := ParseFnSigType(t); ok {
		return true
	}
	return false
}

// ExtractPromiseElem extracts T from Promise<T> or PromiseLike<T>.
func ExtractPromiseElem(t string) (string, bool) {
	if el, ok := ParseGenericArg(t, "Promise"); ok {
		return el, true
	}
	return ParseGenericArg(t, "PromiseLike")
}

// ExtractIndexableElem extracts element type from Array, ReadonlyArray, Span, ReadSpan, ScratchSpan, ReadScratchSpan, StorageBuffer, StorageReadBuffer, WorkgroupShared, FixedArray, or TypedArrayView.
func ExtractIndexableElem(t string) (string, bool) {
	for _, wrap := range []string{"Array", "ReadonlyArray", "Span", "ReadSpan", "ScratchSpan", "ReadScratchSpan", "StorageBuffer", "StorageReadBuffer", "WorkgroupShared"} {
		if el, ok := ParseGenericArg(t, wrap); ok {
			return el, true
		}
	}
	if el, ok := ParseGenericArg(t, "BindlessBuffers"); ok {
		return "StorageBuffer<" + el + ">", true
	}
	if el, ok := ParseGenericArg(t, "BindlessTextures2D"); ok {
		return "GpuTexture2D<" + el + ">", true
	}
	if el, _, ok := ParseTwoGenericArgs(t, "FixedArray"); ok {
		return el, true
	}
	if el, ok := prelude.TypedArrayViewElem(t); ok {
		return el, true
	}
	return "", false
}

// ExtractIndexableElems returns all element types for an indexable container or tuple.
func ExtractIndexableElems(t string) []string {
	if el, ok := ExtractIndexableElem(t); ok {
		return []string{el}
	}
	if elems := ParseTupleTypes(t); len(elems) > 0 {
		return elems
	}
	return nil
}

// ExtractScalarMembers extracts all scalar arms from a type or union.
func ExtractScalarMembers(t string) []string {
	if prelude.ScalarTypes[t] {
		return []string{t}
	}
	var out []string
	for _, p := range SplitUnionTopLevel(t) {
		if prelude.ScalarTypes[p] {
			out = append(out, p)
		}
	}
	return out
}

// IsDirectSpanType extracts element type and mutability from ReadSpan<T>, Span<T>, StringView, ByteReader, or ByteWriter.
// Note: ScratchSpan<T> and ReadScratchSpan<T> are intentionally excluded here so scratch escape diagnostics
// always emit `r03-scratch-escape` via dedicated scratch checks rather than `r01-span-escape`.
func IsDirectSpanType(t string) (elem string, isMut bool, ok bool) {
	if el, okR := ParseGenericArg(t, "ReadSpan"); okR {
		return el, false, true
	}
	if el, okM := ParseGenericArg(t, "Span"); okM {
		return el, true, true
	}
	if t == "StringView" {
		return "string", false, true
	}
	if t == "ByteReader" {
		return "u8", false, true
	}
	if t == "ByteWriter" {
		return "u8", true, true
	}
	return "", false, false
}

// IsDirectScratchSpanType extracts element type and mutability from ReadScratchSpan<T> or ScratchSpan<T>.
func IsDirectScratchSpanType(t string) (elem string, isMut bool, ok bool) {
	if el, okR := ParseGenericArg(t, "ReadScratchSpan"); okR {
		return el, false, true
	}
	if el, okM := ParseGenericArg(t, "ScratchSpan"); okM {
		return el, true, true
	}
	return "", false, false
}

// IsScratchType reports whether a single non-union type is ScratchArena, ScratchMarkGuard, ScratchSpan<T>, or ReadScratchSpan<T>.
func IsScratchType(t string) bool {
	if t == "ScratchArena" || t == "ScratchMarkGuard" {
		return true
	}
	_, _, ok := IsDirectScratchSpanType(t)
	return ok
}

// ScratchTypeHasAny reports whether any union arm of ty is ScratchArena, ScratchSpan<T>, or ReadScratchSpan<T>.
func ScratchTypeHasAny(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if IsScratchType(arm) {
			return true
		}
	}
	return false
}

// IsDirectByteViewType extracts mutability for ByteReader (false) or ByteWriter (true).
func IsDirectByteViewType(t string) (isMut bool, ok bool) {
	switch t {
	case "ByteReader":
		return false, true
	case "ByteWriter":
		return true, true
	default:
		return false, false
	}
}

// ByteViewTypeHasAny reports whether any union arm of ty is ByteReader or ByteWriter.
func ByteViewTypeHasAny(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if _, ok := IsDirectByteViewType(arm); ok {
			return true
		}
	}
	return false
}

// IsVecMathType reports whether t is a built-in value-plane math type (Vec2f..Mat4f).
func IsVecMathType(t string) bool {
	return prelude.IsVecMathType(t)
}

// IsCommandBufferType reports whether a single non-union type is CommandBuffer.
func IsCommandBufferType(t string) bool {
	return t == "CommandBuffer"
}

// CommandBufferTypeHasAny reports whether any union arm of ty is CommandBuffer.
func CommandBufferTypeHasAny(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if IsCommandBufferType(arm) {
			return true
		}
	}
	return false
}

// IsDirectWorkgroupSharedType extracts element type T from WorkgroupShared<T>.
func IsDirectWorkgroupSharedType(t string) (string, bool) {
	return ParseGenericArg(t, "WorkgroupShared")
}

// IsWorkgroupSharedType reports whether a single non-union type is WorkgroupShared<T>.
func IsWorkgroupSharedType(t string) bool {
	_, ok := IsDirectWorkgroupSharedType(t)
	return ok
}

// WorkgroupSharedTypeHasAny reports whether any union arm of ty is WorkgroupShared<T>.
func WorkgroupSharedTypeHasAny(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if IsWorkgroupSharedType(arm) {
			return true
		}
	}
	return false
}

// SpanTypeIsMut reports whether any arm of ty is a mutable Span<T>.
func SpanTypeIsMut(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if _, isMut, ok := IsDirectSpanType(arm); ok && isMut {
			return true
		}
	}
	return false
}

// SpanTypeHasAny reports whether any arm of ty is a Span<T> or ReadSpan<T>.
func SpanTypeHasAny(ty string) bool {
	for _, arm := range SplitUnionTopLevel(ty) {
		if _, _, ok := IsDirectSpanType(arm); ok {
			return true
		}
	}
	return false
}

// ParseSpanOwnerArrayType decomposes a span owner type into unique array element types and readonly/all-array flags.
func ParseSpanOwnerArrayType(ownerType string) (elems []string, anyRO bool, allArrays bool) {
	arms := SplitUnionTopLevel(ownerType)
	if len(arms) == 0 {
		return nil, false, false
	}
	allArrays = true
	seen := map[string]bool{}
	for _, arm := range arms {
		el, isRO, ok := ParseArrayLikeElem(arm)
		if !ok {
			allArrays = false
			continue
		}
		if isRO {
			anyRO = true
		}
		if el != "" && !seen[el] {
			seen[el] = true
			elems = append(elems, el)
		}
	}
	return elems, anyRO, allArrays
}

// ParseSymbolicGenericArgs parses `sym:<base><arg1,arg2,...>`.
func ParseSymbolicGenericArgs(t string) (string, []string, bool) {
	if !strings.HasPrefix(t, "sym:") || !strings.HasSuffix(t, ">") {
		return "", nil, false
	}
	lt := strings.IndexByte(t, '<')
	if lt <= 4 {
		return "", nil, false
	}
	return t[:lt], SplitTopLevel(t[lt+1:len(t)-1], ','), true
}

// IsIdentChar reports whether b is a TypeScript identifier byte.
func IsIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

// IsWordByte reports whether b is an ASCII word byte.
func IsWordByte(b byte) bool {
	return IsIdentChar(b)
}

// SplitTopLevel splits s on sep at delimiter nesting depth 0, skipping `->` and `=>` arrows.
func SplitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<', '(', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue // skip `->` and `=>` arrows
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

// StripOuterParens strips balanced outer parentheses wrapping the entire string (handling `{}` and `=>`).
func StripOuterParens(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		matchedEnd := false
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(', '<', '[', '{':
				depth++
			case '>':
				if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
					continue
				}
				depth--
			case ')', ']', '}':
				depth--
				if depth == 0 && i == len(s)-1 {
					matchedEnd = true
				}
			}
			if depth == 0 && i < len(s)-1 {
				break
			}
		}
		if !matchedEnd {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}
