// SPDX-License-Identifier: Apache-2.0
// Structured TsfgType AST, canonical parser, and formatter for the tsfg Go frontend.
package types

import (
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
)

// Kind classifies a structured TsfgType node.
type Kind uint8

const (
	KindInvalid Kind = iota
	KindPrimitive
	KindNamed
	KindGeneric
	KindTuple
	KindFn
	KindUnion
)

// Type is the structured, canonical AST representation of a tsfg HIR type.
type Type struct {
	Kind     Kind
	Name     string   // Primitive/Named/Generic base name (e.g. "i32", "Array", "Map", "T0")
	Args     []*Type  // Generic type arguments (KindGeneric)
	Elems    []*Type  // Tuple element types (KindTuple)
	Readonly bool     // Readonly tuple (`ro:[...]`)
	Params   []*Type  // Function parameter types (KindFn)
	Return   *Type    // Function return type (KindFn)
	Members  []*Type  // Union arms (KindUnion)
}

var primitiveNames = map[string]bool{
	"i8": true, "u8": true, "i16": true, "u16": true,
	"i32": true, "u32": true, "i64": true, "u64": true,
	"isize": true, "usize": true,
	"f16": true, "f32": true, "f64": true,
	"bool": true, "string": true, "void": true, "never": true,
	"null": true, "undefined": true, "unknown": true, "any": true,
	"number": true, "object": true,
}

// Parse parses a canonical tsfg HIR type string into a structured *Type AST.
func Parse(s string) *Type {
	s = strings.TrimSpace(s)
	if s == "" {
		return &Type{Kind: KindInvalid}
	}
	s = UnwrapOuterParens(s)

	// 1. Top-level union (`A|B|C`)
	if parts := SplitUnionTopLevel(s); len(parts) > 1 {
		members := make([]*Type, 0, len(parts))
		for _, p := range parts {
			if p != "" {
				members = append(members, Parse(p))
			}
		}
		return &Type{Kind: KindUnion, Members: members}
	}

	// 2. Function signature (`fn(P1,P2)->R` or `fn(P1,P2)->(R1|R2)`)
	if params, ret, ok := ParseFnSigType(s); ok {
		pt := make([]*Type, len(params))
		for i, p := range params {
			pt[i] = Parse(p)
		}
		return &Type{Kind: KindFn, Params: pt, Return: Parse(ret)}
	}

	// 3. Tuple (`[T1,T2]`, `[]`, `ro:[T1,T2]`, `ro:[]`)
	if elems, isRO, ok := ParseTupleOrEmpty(s); ok {
		et := make([]*Type, len(elems))
		for i, e := range elems {
			et[i] = Parse(e)
		}
		return &Type{Kind: KindTuple, Elems: et, Readonly: isRO}
	}

	// 4. Generic type (`Wrapper<Arg1,Arg2,...>`)
	if name, args, ok := parseAnyGeneric(s); ok {
		at := make([]*Type, len(args))
		for i, a := range args {
			at[i] = Parse(a)
		}
		return &Type{Kind: KindGeneric, Name: name, Args: at}
	}

	// 5. Primitive or Named nominal type
	if primitiveNames[s] {
		return &Type{Kind: KindPrimitive, Name: s}
	}
	return &Type{Kind: KindNamed, Name: s}
}

func parseAnyGeneric(s string) (string, []string, bool) {
	lt := strings.IndexByte(s, '<')
	if lt <= 0 || !strings.HasSuffix(s, ">") {
		return "", nil, false
	}
	name := strings.TrimSpace(s[:lt])
	if name == "" || strings.ContainsAny(name, " ([{|") {
		return "", nil, false
	}
	inner := s[lt+1 : len(s)-1]
	depth := 0
	start := 0
	var args []string
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			depth++
		case '>':
			if i > 0 && inner[i-1] == '-' {
				continue
			}
			depth--
			if depth < 0 {
				return "", nil, false
			}
		case ')', ']':
			depth--
			if depth < 0 {
				return "", nil, false
			}
		case ',':
			if depth == 0 {
				args = append(args, strings.TrimSpace(inner[start:i]))
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return "", nil, false
	}
	args = append(args, strings.TrimSpace(inner[start:]))
	return name, args, true
}

// Format serializes a structured *Type into its canonical tsfg HIR string representation.
func (t *Type) Format() string {
	if t == nil {
		return ""
	}
	switch t.Kind {
	case KindPrimitive, KindNamed:
		return t.Name
	case KindGeneric:
		args := make([]string, len(t.Args))
		for i, a := range t.Args {
			args[i] = a.Format()
		}
		return t.Name + "<" + strings.Join(args, ",") + ">"
	case KindTuple:
		elems := make([]string, len(t.Elems))
		for i, e := range t.Elems {
			elems[i] = e.Format()
		}
		prefix := ""
		if t.Readonly {
			prefix = "ro:"
		}
		return prefix + "[" + strings.Join(elems, ",") + "]"
	case KindFn:
		params := make([]string, len(t.Params))
		for i, p := range t.Params {
			params[i] = p.Format()
		}
		ret := ""
		if t.Return != nil {
			ret = t.Return.Format()
		}
		return FormatFnSigType(params, ret)
	case KindUnion:
		parts := make([]string, 0, len(t.Members))
		for _, m := range t.Members {
			if f := m.Format(); f != "" {
				parts = append(parts, f)
			}
		}
		return CanonicalUnion(parts)
	default:
		return ""
	}
}

// String implements fmt.Stringer via canonical Format.
func (t *Type) String() string {
	return t.Format()
}

// IsScalar reports whether t is a fixed-width numeric scalar or bool.
func (t *Type) IsScalar() bool {
	return t != nil && t.Kind == KindPrimitive && prelude.ScalarTypes[t.Name]
}

// IsIntScalar reports whether t is a fixed-width integer scalar.
func (t *Type) IsIntScalar() bool {
	if t == nil || t.Kind != KindPrimitive {
		return false
	}
	_, ok := prelude.IntScalars[t.Name]
	return ok
}

// IsFloatScalar reports whether t is a fixed-width floating-point scalar.
func (t *Type) IsFloatScalar() bool {
	return t != nil && t.Kind == KindPrimitive && prelude.FloatScalars[t.Name]
}

// IsNullish reports whether t is null or undefined.
func (t *Type) IsNullish() bool {
	return t != nil && t.Kind == KindPrimitive && (t.Name == "null" || t.Name == "undefined")
}

// GenericArg returns the single type argument if t is `wrapper<T>`.
func (t *Type) GenericArg(wrapper string) (*Type, bool) {
	if t != nil && t.Kind == KindGeneric && t.Name == wrapper && len(t.Args) == 1 {
		return t.Args[0], true
	}
	return nil, false
}

// TwoGenericArgs returns both type arguments if t is `wrapper<K, V>`.
func (t *Type) TwoGenericArgs(wrapper string) (*Type, *Type, bool) {
	if t != nil && t.Kind == KindGeneric && t.Name == wrapper && len(t.Args) == 2 {
		return t.Args[0], t.Args[1], true
	}
	return nil, nil, false
}

// ArrayLikeElem returns the element type and readonly flag if t is Array<T> or ReadonlyArray<T>.
func (t *Type) ArrayLikeElem() (*Type, bool, bool) {
	if el, ok := t.GenericArg("Array"); ok {
		return el, false, true
	}
	if el, ok := t.GenericArg("ReadonlyArray"); ok {
		return el, true, true
	}
	return nil, false, false
}

// DirectSpan returns the element type and mutability if t is Span<T> or ReadSpan<T>.
func (t *Type) DirectSpan() (*Type, bool, bool) {
	if el, ok := t.GenericArg("Span"); ok {
		return el, true, true
	}
	if el, ok := t.GenericArg("ReadSpan"); ok {
		return el, false, true
	}
	return nil, false, false
}

// MakeUnion builds a canonical sorted, flattened, deduplicated union *Type.
func MakeUnion(members ...*Type) *Type {
	parts := make([]string, 0, len(members))
	for _, m := range members {
		if m != nil {
			parts = append(parts, m.Format())
		}
	}
	return Parse(CanonicalUnion(parts))
}

// MakeGeneric constructs a generic *Type.
func MakeGeneric(name string, args ...*Type) *Type {
	return &Type{Kind: KindGeneric, Name: name, Args: args}
}

// MakeTuple constructs a tuple *Type.
func MakeTuple(readonly bool, elems ...*Type) *Type {
	return &Type{Kind: KindTuple, Readonly: readonly, Elems: elems}
}

// MakeFn constructs a function signature *Type.
func MakeFn(params []*Type, ret *Type) *Type {
	return &Type{Kind: KindFn, Params: params, Return: ret}
}

// Ensure slices/sort are available for helper files in package types.
var _ = slices.Contains[[]string, string]
var _ = sort.Strings
