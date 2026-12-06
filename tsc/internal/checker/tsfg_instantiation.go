// Copyright xuelongling. Licensed under the Apache License, Version 2.0.
// SPDX-License-Identifier: Apache-2.0

// Instantiates body facts using this checker's resolved call mapper. The mapper
// remains private and cannot become an owned-package or Product type calculator.
package checker

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/internal/scanner"
)

type tsfgPreludePathProvider interface {
	TsfgPreludePath() string
}

func (c *Checker) isTsfgUnifiedProgram() bool {
	if c == nil || c.program == nil {
		return false
	}
	if p, ok := c.program.(tsfgPreludePathProvider); ok {
		return strings.HasSuffix(p.TsfgPreludePath(), "/stdlib/tsfg.d.ts")
	}
	return false
}

func tsfgBrandFromObjectType(m *Type) (string, bool) {
	if m == nil || m.flags&TypeFlagsObject == 0 || m.symbol == nil {
		return "", false
	}
	decl := m.symbol.ValueDeclaration
	if decl == nil && len(m.symbol.Declarations) > 0 {
		decl = m.symbol.Declarations[0]
	}
	if decl == nil || decl.Kind != ast.KindTypeLiteral || decl.Parent == nil || decl.Parent.Kind != ast.KindIntersectionType {
		return "", false
	}
	aliasDecl := decl.Parent.Parent
	if aliasDecl == nil || aliasDecl.Kind != ast.KindTypeAliasDeclaration || aliasDecl.Name() == nil {
		return "", false
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil || !strings.HasSuffix(sf.FileName(), "/stdlib/tsfg.d.ts") {
		return "", false
	}
	name := aliasDecl.Name().Text()
	switch name {
	case "i8", "i16", "i32", "i64", "isize", "u8", "u16", "u32", "u64", "usize", "f16", "f32", "f64":
		return name, true
	}
	return "", false
}

// TSFGExtractBrandComponents splits a branded tsfg scalar intersection into its
// fixed-width scalar name and any extra user intersection constituents (e.g.
// `{ readonly __brand: "Id" }`), filtering out the internal `number` and
// `{ readonly [__tsfgScalarBrand]: "<scalar>" }` members.
func (c *Checker) TSFGExtractBrandComponents(t *Type) (string, []*Type, bool) {
	if t == nil || t.flags&TypeFlagsIntersection == 0 || !c.isTsfgUnifiedProgram() {
		return "", nil, false
	}
	hasNumber := false
	brand := ""
	var extras []*Type
	for _, m := range t.Types() {
		if m == nil {
			continue
		}
		if m.flags&TypeFlagsNumber != 0 {
			hasNumber = true
			continue
		}
		if b, ok := tsfgBrandFromObjectType(m); ok {
			if brand != "" && brand != b {
				return "", nil, false
			}
			brand = b
			continue
		}
		if m.flags&TypeFlagsObject != 0 && c.IsEmptyAnonymousObjectType(m) {
			continue
		}
		extras = append(extras, m)
	}
	if hasNumber && brand != "" {
		return brand, extras, true
	}
	return "", nil, false
}

// TSFGScalarBrand returns the fixed-width numeric scalar name ("i8".."f64")
// when t is a branded tsfg scalar intersection (including user-branded scalars).
func (c *Checker) TSFGScalarBrand(t *Type) (string, bool) {
	if t == nil || t.flags&TypeFlagsIntersection == 0 || !c.isTsfgUnifiedProgram() {
		return "", false
	}
	hasNumber := false
	brand := ""
	for _, m := range t.Types() {
		if m == nil {
			continue
		}
		if m.flags&TypeFlagsNumber != 0 {
			hasNumber = true
			continue
		}
		if b, ok := tsfgBrandFromObjectType(m); ok {
			if brand != "" && brand != b {
				return "", false
			}
			brand = b
		}
	}
	if hasNumber && brand != "" {
		return brand, true
	}
	return "", false
}

// TSFGPureScalarBrand returns the fixed-width scalar name ONLY when t has no
// additional user brand/object constituents (so user phantom brands such as
// `i8 & { readonly __brand: "Id" }` are not treated as bare scalars).
func (c *Checker) TSFGPureScalarBrand(t *Type) (string, bool) {
	if t == nil || t.flags&TypeFlagsIntersection == 0 || !c.isTsfgUnifiedProgram() {
		return "", false
	}
	hasNumber := false
	brand := ""
	for _, m := range t.Types() {
		if m == nil {
			continue
		}
		if m.flags&TypeFlagsNumber != 0 {
			hasNumber = true
			continue
		}
		if b, ok := tsfgBrandFromObjectType(m); ok {
			if brand != "" && brand != b {
				return "", false
			}
			brand = b
			continue
		}
		if m.flags&TypeFlagsObject != 0 && c.IsEmptyAnonymousObjectType(m) {
			continue
		}
		return "", false
	}
	if hasNumber && brand != "" {
		return brand, true
	}
	return "", false
}

func (c *Checker) tsfgScalarTypeByName(name string) *Type {
	sym := c.getGlobalSymbol(name, ast.SymbolFlagsTypeAlias, nil)
	if sym == nil {
		return nil
	}
	return c.getDeclaredTypeOfTypeAlias(sym)
}

func (c *Checker) tsfgExtractSinglePureScalar(t *Type) *Type {
	if t == nil {
		return nil
	}
	if b, ok := c.TSFGPureScalarBrand(t); ok {
		return c.tsfgScalarTypeByName(b)
	}
	if t.IsUnion() {
		var found string
		for _, arm := range t.Types() {
			if arm == nil || arm.flags&(TypeFlagsNull|TypeFlagsUndefined|TypeFlagsNever) != 0 {
				continue
			}
			if b, ok := c.TSFGPureScalarBrand(arm); ok {
				if found != "" && found != b {
					return nil
				}
				found = b
			}
		}
		if found != "" {
			return c.tsfgScalarTypeByName(found)
		}
	}
	return nil
}

func (c *Checker) tsfgContextualScalarType(node *ast.Node) *Type {
	if node == nil || !c.isTsfgUnifiedProgram() {
		return nil
	}
	cur := node
	for depth := 0; depth < 16 && cur != nil; depth++ {
		if ctx := c.getContextualType(cur, ContextFlagsNone); ctx != nil {
			if sc := c.tsfgExtractSinglePureScalar(ctx); sc != nil {
				return sc
			}
		}
		p := cur.Parent
		if p == nil {
			break
		}
		switch p.Kind {
		case ast.KindParenthesizedExpression:
			cur = p
		case ast.KindPrefixUnaryExpression:
			op := p.AsPrefixUnaryExpression().Operator
			if op == ast.KindMinusToken || op == ast.KindPlusToken || op == ast.KindTildeToken {
				cur = p
				continue
			}
			return nil
		case ast.KindBinaryExpression:
			op := p.AsBinaryExpression().OperatorToken.Kind
			switch op {
			case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken, ast.KindPercentToken,
				ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken,
				ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanGreaterThanToken:
				cur = p
				continue
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

var (
	tsfgBigMinI8      = big.NewInt(-128)
	tsfgBigMaxI8      = big.NewInt(127)
	tsfgBigMinI16     = big.NewInt(-32768)
	tsfgBigMaxI16     = big.NewInt(32767)
	tsfgBigMinI32     = big.NewInt(math.MinInt32)
	tsfgBigMaxI32     = big.NewInt(math.MaxInt32)
	tsfgBigMaxU8      = big.NewInt(255)
	tsfgBigMaxU16     = big.NewInt(65535)
	tsfgBigMaxU32     = big.NewInt(math.MaxUint32)
	tsfgBigMinI64     = new(big.Int).SetInt64(math.MinInt64)
	tsfgBigMaxI64     = new(big.Int).SetInt64(math.MaxInt64)
	tsfgBigMaxU64     = new(big.Int).SetUint64(math.MaxUint64)
	tsfgBigZero       = big.NewInt(0)
	tsfgBigMaxSafe    = big.NewInt(9007199254740991)
	tsfgRatF16Halfway = big.NewRat(65520, 1)
)

func tsfgEstimateDecimalMag(cleaned string) (mag int64, isZero bool, ok bool) {
	s := cleaned
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, false, false
	}
	mant := s
	var exp int64
	if eIdx := strings.IndexAny(s, "eE"); eIdx >= 0 {
		mant = s[:eIdx]
		expStr := s[eIdx+1:]
		if expStr == "" {
			return 0, false, false
		}
		negExp := false
		if strings.HasPrefix(expStr, "-") {
			negExp = true
			expStr = expStr[1:]
		} else if strings.HasPrefix(expStr, "+") {
			expStr = expStr[1:]
		}
		if expStr == "" {
			return 0, false, false
		}
		const clampExp int64 = 1_000_000_000
		for i := 0; i < len(expStr); i++ {
			ch := expStr[i]
			if ch < '0' || ch > '9' {
				return 0, false, false
			}
			if exp < clampExp {
				exp = exp*10 + int64(ch-'0')
			}
		}
		if negExp {
			exp = -exp
		}
	}
	dotIdx := strings.IndexByte(mant, '.')
	intPart := mant
	fracPart := ""
	if dotIdx >= 0 {
		intPart = mant[:dotIdx]
		fracPart = mant[dotIdx+1:]
		if strings.ContainsRune(fracPart, '.') {
			return 0, false, false
		}
	}
	firstNZ := -1
	for i := 0; i < len(intPart); i++ {
		ch := intPart[i]
		if ch < '0' || ch > '9' {
			return 0, false, false
		}
		if firstNZ < 0 && ch != '0' {
			firstNZ = i
		}
	}
	if firstNZ >= 0 {
		return exp + int64(len(intPart)-firstNZ-1), false, true
	}
	for i := 0; i < len(fracPart); i++ {
		ch := fracPart[i]
		if ch < '0' || ch > '9' {
			return 0, false, false
		}
		if firstNZ < 0 && ch != '0' {
			firstNZ = i
		}
	}
	if firstNZ >= 0 {
		return exp - int64(firstNZ+1), false, true
	}
	return 0, true, true
}

// tsfgDirectFitsF16 checks whether a cleaned decimal/scientific numeric string rounds
// directly to a finite IEEE binary16 value (matching ratToF16Bits: |val| < 65520),
// without passing through an intermediate float64.
func tsfgDirectFitsF16(cleaned string) bool {
	if mag, isZero, valid := tsfgEstimateDecimalMag(cleaned); valid {
		if isZero || mag < -20 {
			return true
		}
		if mag > 10 {
			return false
		}
	}
	r, ok := new(big.Rat).SetString(cleaned)
	if !ok {
		return false
	}
	return new(big.Rat).Abs(r).Cmp(tsfgRatF16Halfway) < 0
}

// tsfgDirectFitsF32 checks whether a cleaned decimal/scientific numeric string rounds
// directly to a finite IEEE binary32 value (R01 §4.1, zero float64 double-rounding).
func tsfgDirectFitsF32(cleaned string) bool {
	if mag, isZero, valid := tsfgEstimateDecimalMag(cleaned); valid {
		if isZero || mag < -55 {
			return true
		}
		if mag > 45 {
			return false
		}
	}
	v32, err := strconv.ParseFloat(cleaned, 32)
	if err != nil {
		if !errors.Is(err, strconv.ErrRange) || math.IsInf(v32, 0) {
			return false
		}
	}
	return !math.IsInf(float64(float32(v32)), 0)
}

// tsfgDirectFitsF64 checks whether a cleaned decimal/scientific numeric string rounds
// directly to a finite IEEE binary64 value (R01 §4.1).
func tsfgDirectFitsF64(cleaned string) bool {
	if mag, isZero, valid := tsfgEstimateDecimalMag(cleaned); valid {
		if isZero || mag < -340 {
			return true
		}
		if mag > 320 {
			return false
		}
	}
	v64, err := strconv.ParseFloat(cleaned, 64)
	if err != nil {
		if !errors.Is(err, strconv.ErrRange) || math.IsInf(v64, 0) {
			return false
		}
	}
	return !math.IsInf(v64, 0)
}

func tsfgBigIntFitsScalar(bi *big.Int, scalar string) bool {
	switch scalar {
	case "i8":
		return bi.Cmp(tsfgBigMinI8) >= 0 && bi.Cmp(tsfgBigMaxI8) <= 0
	case "i16":
		return bi.Cmp(tsfgBigMinI16) >= 0 && bi.Cmp(tsfgBigMaxI16) <= 0
	case "i32":
		return bi.Cmp(tsfgBigMinI32) >= 0 && bi.Cmp(tsfgBigMaxI32) <= 0
	case "u8":
		return bi.Cmp(tsfgBigZero) >= 0 && bi.Cmp(tsfgBigMaxU8) <= 0
	case "u16":
		return bi.Cmp(tsfgBigZero) >= 0 && bi.Cmp(tsfgBigMaxU16) <= 0
	case "u32":
		return bi.Cmp(tsfgBigZero) >= 0 && bi.Cmp(tsfgBigMaxU32) <= 0
	case "i64", "isize":
		return bi.Cmp(tsfgBigMinI64) >= 0 && bi.Cmp(tsfgBigMaxI64) <= 0
	case "u64", "usize":
		return bi.Cmp(tsfgBigZero) >= 0 && bi.Cmp(tsfgBigMaxU64) <= 0
	}
	return false
}

func tsfgParseExactBigInt(raw string, negated bool) (*big.Int, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "_", "")
	if cleaned == "" {
		return nil, false
	}
	isHex := strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X")
	if !isHex && strings.ContainsAny(cleaned, ".eE") {
		return nil, false
	}
	val := new(big.Int)
	var ok bool
	switch {
	case isHex:
		_, ok = val.SetString(cleaned[2:], 16)
	case strings.HasPrefix(cleaned, "0b") || strings.HasPrefix(cleaned, "0B"):
		_, ok = val.SetString(cleaned[2:], 2)
	case strings.HasPrefix(cleaned, "0o") || strings.HasPrefix(cleaned, "0O"):
		_, ok = val.SetString(cleaned[2:], 8)
	default:
		_, ok = val.SetString(cleaned, 10)
	}
	if !ok {
		return nil, false
	}
	if negated {
		val.Neg(val)
	}
	return val, true
}

func (c *Checker) tsfgInternExactLiteral(key, exactText string, numVal jsnum.Number) *Type {
	if c.tsfgExactLitByText == nil {
		c.tsfgExactLitByText = make(map[string]*Type)
		c.tsfgExactLitText = make(map[*Type]string)
	}
	t := c.tsfgExactLitByText[key]
	if t == nil {
		t = c.newLiteralType(TypeFlagsNumberLiteral, numVal, nil)
		c.tsfgExactLitByText[key] = t
		c.tsfgExactLitText[t] = exactText
	}
	fresh := c.getFreshTypeOfLiteralType(t)
	c.tsfgExactLitText[fresh] = exactText
	return fresh
}

func (c *Checker) tsfgExactNumberLiteralType(litNode *ast.Node, negated bool) *Type {
	if !c.isTsfgUnifiedProgram() || litNode == nil {
		return nil
	}
	raw := scanner.GetTextOfNode(litNode)
	if raw == "" {
		raw = litNode.Text()
	}
	if bi, ok := tsfgParseExactBigInt(raw, negated); ok {
		abs := new(big.Int).Abs(bi)
		if abs.Cmp(tsfgBigMaxSafe) <= 0 {
			return nil
		}
		canon := bi.String()
		return c.tsfgInternExactLiteral("i:"+canon, canon, jsnum.FromString(canon))
	}
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "_", "")
	if cleaned == "" {
		return nil
	}
	if negated {
		cleaned = "-" + cleaned
	}
	v64 := float64(jsnum.FromString(cleaned))
	f64Fits16 := !math.IsNaN(v64) && !math.IsInf(v64, 0) && math.Abs(v64) < 65520
	f64Fits32 := !math.IsNaN(v64) && !math.IsInf(v64, 0) && !math.IsInf(float64(float32(v64)), 0)
	f64Fits64 := !math.IsNaN(v64) && !math.IsInf(v64, 0)
	// Intern exact decimal/scientific text whenever direct IEEE rounding to f16/f32/f64
	// differs from intermediate f64 conversion (e.g. `65519.99999999999999`, `3.4028235677973366e+38`, `1e400`).
	if tsfgDirectFitsF16(cleaned) != f64Fits16 ||
		tsfgDirectFitsF32(cleaned) != f64Fits32 ||
		tsfgDirectFitsF64(cleaned) != f64Fits64 ||
		math.IsInf(v64, 0) {
		return c.tsfgInternExactLiteral("f:"+cleaned, cleaned, jsnum.FromString(cleaned))
	}
	return nil
}

// TSFGExactLiteralText returns the exact signed decimal/scientific text for a
// boundary-sensitive numeric literal interned by the tsfg unified checker, if any.
func (c *Checker) TSFGExactLiteralText(t *Type) (string, bool) {
	if c == nil || t == nil || c.tsfgExactLitText == nil {
		return "", false
	}
	s, ok := c.tsfgExactLitText[t]
	return s, ok
}

func tsfgLiteralValueFitsScalar(v float64, scalar string) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return scalar == "f32" || scalar == "f64"
	}
	switch scalar {
	case "f64":
		return true
	case "f32":
		return !math.IsInf(float64(float32(v)), 0)
	case "f16":
		return math.Abs(v) < 65520
	case "i8":
		return math.Trunc(v) == v && v >= -128 && v <= 127
	case "i16":
		return math.Trunc(v) == v && v >= -32768 && v <= 32767
	case "i32":
		return math.Trunc(v) == v && v >= math.MinInt32 && v <= math.MaxInt32
	case "u8":
		return math.Trunc(v) == v && v >= 0 && v <= 255
	case "u16":
		return math.Trunc(v) == v && v >= 0 && v <= 65535
	case "u32":
		return math.Trunc(v) == v && v >= 0 && v <= math.MaxUint32
	case "i64", "isize":
		// Strict `< 2^63` because float64(MaxInt64) rounds up to 2^63 (`9223372036854775808.0`).
		return math.Trunc(v) == v && v >= -9223372036854775808.0 && v < 9223372036854775808.0
	case "u64", "usize":
		// Strict `< 2^64` because float64(MaxUint64) rounds up to 2^64 (`18446744073709551616.0`).
		return math.Trunc(v) == v && v >= 0 && v < 18446744073709551616.0
	}
	return false
}

func (c *Checker) tsfgLiteralTypeFitsScalar(litType *Type, scalar string) bool {
	if litType == nil || litType.flags&TypeFlagsNumberLiteral == 0 {
		return false
	}
	if exact, ok := c.TSFGExactLiteralText(litType); ok {
		switch scalar {
		case "f16":
			return tsfgDirectFitsF16(exact)
		case "f32":
			return tsfgDirectFitsF32(exact)
		case "f64":
			return tsfgDirectFitsF64(exact)
		}
		if bi, okB := new(big.Int).SetString(exact, 10); okB {
			return tsfgBigIntFitsScalar(bi, scalar)
		}
		if mag, _, valid := tsfgEstimateDecimalMag(exact); valid && mag > 30 {
			return false
		}
		if r, okR := new(big.Rat).SetString(exact); okR && r.IsInt() {
			return tsfgBigIntFitsScalar(r.Num(), scalar)
		}
		return false
	}
	v, ok := litType.AsLiteralType().value.(jsnum.Number)
	if !ok {
		return false
	}
	return tsfgLiteralValueFitsScalar(float64(v), scalar)
}

func (c *Checker) tsfgEnumMemberBackingScalar(memberDecl *ast.Node) string {
	if memberDecl == nil {
		return "i32"
	}
	if cv := c.GetConstantValue(memberDecl); cv != nil {
		switch v := cv.(type) {
		case string:
			return ""
		case jsnum.Number:
			fv := float64(v)
			if !math.IsNaN(fv) && !math.IsInf(fv, 0) && math.Trunc(fv) == fv && fv >= math.MinInt32 && fv <= math.MaxInt32 {
				return "i32"
			}
			return "f64"
		}
	}
	if memberDecl.Kind == ast.KindEnumMember {
		if init := memberDecl.AsEnumMember().Initializer; init != nil {
			it := c.GetTypeAtLocation(init)
			if b, ok := c.tsfgEffectiveScalarBrand(it); ok {
				return b
			}
			if it != nil {
				if it.flags&TypeFlagsStringLike != 0 {
					return ""
				}
				if it.flags&TypeFlagsNumberLiteral != 0 {
					if v, ok := it.AsLiteralType().value.(jsnum.Number); ok {
						fv := float64(v)
						if !math.IsNaN(fv) && !math.IsInf(fv, 0) && math.Trunc(fv) == fv && fv >= math.MinInt32 && fv <= math.MaxInt32 {
							return "i32"
						}
						return "f64"
					}
				}
				if it.flags&TypeFlagsNumber != 0 {
					return "f64"
				}
			}
		}
	}
	return "i32"
}

func (c *Checker) tsfgEnumBackingScalar(source *Type) (string, bool) {
	if source == nil {
		return "", false
	}
	sf := source.flags
	if sf&TypeFlagsNumberLiteral != 0 && sf&TypeFlagsEnumLiteral != 0 {
		if source.symbol != nil && source.symbol.ValueDeclaration != nil {
			b := c.tsfgEnumMemberBackingScalar(source.symbol.ValueDeclaration)
			return b, b != ""
		}
		if v, ok := source.AsLiteralType().value.(jsnum.Number); ok {
			fv := float64(v)
			if !math.IsNaN(fv) && !math.IsInf(fv, 0) && math.Trunc(fv) == fv && fv >= math.MinInt32 && fv <= math.MaxInt32 {
				return "i32", true
			}
			return "f64", true
		}
		return "i32", true
	}
	if sf&TypeFlagsEnumLiteral != 0 && source.IsUnion() {
		found := ""
		for _, arm := range source.Types() {
			ab, okA := c.tsfgEnumBackingScalar(arm)
			if !okA || ab == "" {
				return "", false
			}
			if found != "" && found != ab {
				return "", false
			}
			found = ab
		}
		return found, found != ""
	}
	if sf&TypeFlagsEnum != 0 {
		sym := source.symbol
		if sym == nil {
			return "i32", true
		}
		if c.tsfgEnumBackingActive[sym] {
			return "i32", true
		}
		if c.tsfgEnumBackingActive == nil {
			c.tsfgEnumBackingActive = make(map[*ast.Symbol]bool)
		}
		c.tsfgEnumBackingActive[sym] = true
		defer delete(c.tsfgEnumBackingActive, sym)
		found := ""
		hasAny := false
		for _, decl := range sym.Declarations {
			if decl == nil {
				continue
			}
			if decl.Kind == ast.KindEnumMember {
				hasAny = true
				mb := c.tsfgEnumMemberBackingScalar(decl)
				if mb == "" {
					return "", false
				}
				if found != "" && found != mb {
					return "", false
				}
				found = mb
				continue
			}
			if decl.Kind != ast.KindEnumDeclaration {
				continue
			}
			ed := decl.AsEnumDeclaration()
			if ed == nil || ed.Members == nil {
				continue
			}
			for _, m := range ed.Members.Nodes {
				if m == nil || m.Kind != ast.KindEnumMember {
					continue
				}
				hasAny = true
				mb := c.tsfgEnumMemberBackingScalar(m)
				if mb == "" {
					return "", false
				}
				if found != "" && found != mb {
					return "", false
				}
				found = mb
			}
		}
		if !hasAny {
			return "i32", true
		}
		return found, found != ""
	}
	return "", false
}

// TSFGLiteralFitsScalar reports whether a numeric literal type fits within the
// target pure fixed-width scalar type (width + integrality).
func (c *Checker) TSFGLiteralFitsScalar(litType, scalarType *Type) bool {
	if litType == nil || scalarType == nil || litType.flags&TypeFlagsNumberLiteral == 0 {
		return false
	}
	brand, ok := c.TSFGPureScalarBrand(scalarType)
	if !ok {
		return false
	}
	return c.tsfgLiteralTypeFitsScalar(litType, brand)
}

func (c *Checker) tsfgScalarSimpleRelatedTo(source, target *Type, relation *Relation) bool {
	if source == nil || target == nil || target.flags&TypeFlagsIntersection == 0 || !c.isTsfgUnifiedProgram() {
		return false
	}
	if relation != c.assignableRelation && relation != c.subtypeRelation && relation != c.comparableRelation {
		return false
	}
	tBrand, ok := c.TSFGPureScalarBrand(target)
	if !ok {
		return false
	}
	sf := source.flags
	if sf&TypeFlagsEnum != 0 {
		if eb, okE := c.tsfgEnumBackingScalar(source); okE {
			return eb == tBrand
		}
		return false
	}
	if sf&TypeFlagsNumberLiteral != 0 {
		if sf&TypeFlagsEnumLiteral != 0 {
			if eb, okE := c.tsfgEnumBackingScalar(source); okE {
				return eb == tBrand
			}
			return false
		}
		return c.tsfgLiteralTypeFitsScalar(source, tBrand)
	}
	if sf&TypeFlagsNumber != 0 && tBrand == "f64" {
		return true
	}
	return false
}

func (c *Checker) tsfgHasPureScalarArm(t *Type) bool {
	if t == nil {
		return false
	}
	if _, ok := c.TSFGPureScalarBrand(t); ok {
		return true
	}
	if t.IsUnion() {
		for _, arm := range t.Types() {
			if c.tsfgHasPureScalarArm(arm) {
				return true
			}
		}
	}
	return false
}

func (c *Checker) tsfgHasPureScalarOrNumberArm(t *Type) bool {
	if t == nil {
		return false
	}
	if t.flags&(TypeFlagsNumberLike|TypeFlagsEnumLike) != 0 {
		return true
	}
	if _, ok := c.TSFGPureScalarBrand(t); ok {
		return true
	}
	if t.IsUnion() {
		for _, arm := range t.Types() {
			if c.tsfgHasPureScalarOrNumberArm(arm) {
				return true
			}
		}
	}
	return false
}

func (c *Checker) tsfgIsScalarCast(source, target *Type) bool {
	if source == nil || target == nil || !c.isTsfgUnifiedProgram() {
		return false
	}
	return c.tsfgHasPureScalarOrNumberArm(source) && c.tsfgHasPureScalarOrNumberArm(target)
}

func (c *Checker) tsfgEffectiveScalarBrand(t *Type) (string, bool) {
	if t == nil {
		return "", false
	}
	if b, ok := c.TSFGScalarBrand(t); ok {
		return b, true
	}
	if t.IsUnion() {
		brand := ""
		for _, arm := range t.Types() {
			if arm == nil {
				continue
			}
			if b, ok := c.TSFGScalarBrand(arm); ok {
				if brand != "" && brand != b {
					return "", false
				}
				brand = b
				continue
			}
			if arm.flags&(TypeFlagsNumberLiteral|TypeFlagsEnumLike) != 0 {
				continue
			}
			return "", false
		}
		if brand != "" {
			return brand, true
		}
	}
	return "", false
}

func (c *Checker) tsfgUnaryScalarResult(operandType *Type) *Type {
	if operandType == nil || !c.isTsfgUnifiedProgram() {
		return nil
	}
	if b, ok := c.tsfgEffectiveScalarBrand(operandType); ok {
		return c.tsfgScalarTypeByName(b)
	}
	return nil
}

func (c *Checker) tsfgPrefixUnaryScalarResult(node *ast.Node, op ast.Kind, operandType *Type) *Type {
	if operandType == nil || !c.isTsfgUnifiedProgram() {
		return nil
	}
	if res := c.tsfgUnaryScalarResult(operandType); res != nil {
		return res
	}
	if operandType.flags&(TypeFlagsNumberLiteral|TypeFlagsEnumLike) != 0 {
		if ctx := c.tsfgContextualScalarType(node); ctx != nil {
			return ctx
		}
		if op == ast.KindTildeToken {
			return c.tsfgScalarTypeByName("i32")
		}
	}
	return nil
}

func tsfgHasFloatSpelling(text string) bool {
	if len(text) >= 2 && text[0] == '0' && (text[1] == 'x' || text[1] == 'X' || text[1] == 'b' || text[1] == 'B' || text[1] == 'o' || text[1] == 'O') {
		return false
	}
	return strings.ContainsAny(text, ".eE")
}

func (c *Checker) tsfgNumericLiteralType(node *ast.Node, litNode *ast.Node) *Type {
	if !c.isTsfgUnifiedProgram() || node == nil || litNode == nil {
		return nil
	}
	raw := scanner.GetTextOfNode(litNode)
	if !tsfgHasFloatSpelling(raw) {
		return nil
	}
	// Only default unannotated float-spelled literals (e.g. `let x = 1.0;` or `[1.0, 2.0]`)
	// to `f64` when directly initializing an unannotated binding/element/return.
	// Keep literals inside binary/call expressions as NumberLiteral so `f32 += 1.0` and `f32 === 1.0` work.
	p := node.Parent
	for p != nil && p.Kind == ast.KindParenthesizedExpression {
		p = p.Parent
	}
	if p == nil {
		return nil
	}
	switch p.Kind {
	case ast.KindVariableDeclaration:
		if p.AsVariableDeclaration().Type != nil {
			return nil
		}
	case ast.KindPropertyDeclaration:
		if p.AsPropertyDeclaration().Type != nil {
			return nil
		}
	case ast.KindArrayLiteralExpression, ast.KindPropertyAssignment, ast.KindReturnStatement:
	default:
		return nil
	}
	if c.getContextualType(node, ContextFlagsNone) != nil || c.tsfgContextualScalarType(node) != nil {
		return nil
	}
	return c.tsfgScalarTypeByName("f64")
}

func tsfgIsInt32LiteralType(t *Type) bool {
	if t == nil {
		return false
	}
	if t.flags&TypeFlagsEnum != 0 {
		return true
	}
	if t.flags&TypeFlagsNumberLiteral != 0 {
		if v, ok := t.AsLiteralType().value.(jsnum.Number); ok {
			f := float64(v)
			return !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && f >= math.MinInt32 && f <= math.MaxInt32
		}
	}
	return false
}

func (c *Checker) tsfgBinaryScalarResult(left *ast.Node, leftType *Type, op ast.Kind, right *ast.Node, rightType *Type, errorNode *ast.Node) *Type {
	if leftType == nil || rightType == nil || !c.isTsfgUnifiedProgram() {
		return nil
	}
	isIntBrand := func(b string) bool {
		switch b {
		case "i8", "i16", "i32", "i64", "isize", "u8", "u16", "u32", "u64", "usize":
			return true
		}
		return false
	}
	isAllNumericLiteralUnion := func(t *Type) ([]*Type, bool) {
		if t == nil {
			return nil, false
		}
		if t.flags&TypeFlagsNumberLiteral != 0 {
			return []*Type{t}, true
		}
		if t.IsUnion() {
			ut := t.AsUnionType()
			if ut == nil || len(ut.types) == 0 {
				return nil, false
			}
			for _, m := range ut.types {
				if m == nil || m.flags&TypeFlagsNumberLiteral == 0 {
					return nil, false
				}
			}
			return ut.types, true
		}
		return nil, false
	}
	allLiteralsFitScalar := func(members []*Type, brand string) bool {
		for _, m := range members {
			if !c.tsfgLiteralTypeFitsScalar(m, brand) {
				return false
			}
		}
		return len(members) > 0
	}
	var nodeFloatSpelling func(n *ast.Node, depth int) bool
	nodeFloatSpelling = func(n *ast.Node, depth int) bool {
		if n == nil || depth > 8 {
			return false
		}
		for n != nil {
			switch n.Kind {
			case ast.KindParenthesizedExpression:
				n = n.AsParenthesizedExpression().Expression
			case ast.KindPrefixUnaryExpression:
				pe := n.AsPrefixUnaryExpression()
				if pe.Operator == ast.KindMinusToken || pe.Operator == ast.KindPlusToken {
					n = pe.Operand
					continue
				}
				return false
			case ast.KindNumericLiteral:
				return tsfgHasFloatSpelling(scanner.GetTextOfNode(n))
			case ast.KindConditionalExpression:
				ce := n.AsConditionalExpression()
				return nodeFloatSpelling(ce.WhenTrue, depth+1) || nodeFloatSpelling(ce.WhenFalse, depth+1)
			case ast.KindBinaryExpression:
				be := n.AsBinaryExpression()
				if be.OperatorToken != nil {
					switch be.OperatorToken.Kind {
					case ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindQuestionQuestionToken:
						return nodeFloatSpelling(be.Left, depth+1) || nodeFloatSpelling(be.Right, depth+1)
					case ast.KindCommaToken:
						return nodeFloatSpelling(be.Right, depth+1)
					}
				}
				return false
			case ast.KindIdentifier:
				sym := c.GetSymbolAtLocation(n)
				if sym != nil && sym.ValueDeclaration != nil && sym.ValueDeclaration.Kind == ast.KindVariableDeclaration {
					vd := sym.ValueDeclaration.AsVariableDeclaration()
					if vd.Type == nil && vd.Initializer != nil {
						vdl := sym.ValueDeclaration.Parent
						if vdl != nil && vdl.Kind == ast.KindVariableDeclarationList && vdl.Flags&ast.NodeFlagsConst != 0 {
							return nodeFloatSpelling(vd.Initializer, depth+1)
						}
					}
				}
				return false
			default:
				return false
			}
		}
		return false
	}
	switch op {
	case ast.KindAsteriskAsteriskToken, ast.KindAsteriskAsteriskEqualsToken:
		return c.tsfgScalarTypeByName("f64")
	case ast.KindLessThanLessThanToken, ast.KindLessThanLessThanEqualsToken,
		ast.KindGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanEqualsToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
		if rightType.flags&TypeFlagsBooleanLike != 0 {
			return nil
		}
		if rLits, okR := isAllNumericLiteralUnion(rightType); okR {
			if nodeFloatSpelling(right, 0) || !allLiteralsFitScalar(rLits, "i32") {
				return nil
			}
		} else if rightType.IsUnion() {
			return nil
		} else if rb, rOk := c.tsfgEffectiveScalarBrand(rightType); rOk && rb != "i32" {
			return nil
		}
		if lb, ok := c.tsfgEffectiveScalarBrand(leftType); ok {
			if !isIntBrand(lb) {
				return nil
			}
			return c.tsfgScalarTypeByName(lb)
		}
		if lLits, okL := isAllNumericLiteralUnion(leftType); okL {
			if nodeFloatSpelling(left, 0) {
				return nil
			}
			if ctx := c.tsfgContextualScalarType(errorNode); ctx != nil {
				if cb, cOk := c.tsfgEffectiveScalarBrand(ctx); cOk && isIntBrand(cb) && allLiteralsFitScalar(lLits, cb) {
					return ctx
				}
			}
			if allLiteralsFitScalar(lLits, "i32") {
				return c.tsfgScalarTypeByName("i32")
			}
			return nil
		}
		if leftType.flags&TypeFlagsEnumLike != 0 {
			if ctx := c.tsfgContextualScalarType(errorNode); ctx != nil {
				return ctx
			}
			return c.tsfgScalarTypeByName("i32")
		}
		return nil
	}
	lb, lHas := c.tsfgEffectiveScalarBrand(leftType)
	if !lHas && leftType.flags&TypeFlagsEnumLike != 0 {
		lb, lHas = c.tsfgEnumBackingScalar(leftType)
	}
	rb, rHas := c.tsfgEffectiveScalarBrand(rightType)
	if !rHas && rightType.flags&TypeFlagsEnumLike != 0 {
		rb, rHas = c.tsfgEnumBackingScalar(rightType)
	}
	if lHas && rHas {
		if lb == rb {
			return c.tsfgScalarTypeByName(lb)
		}
		return nil
	}
	if lHas {
		if rightType.flags&TypeFlagsEnumLike != 0 {
			if eb, okE := c.tsfgEnumBackingScalar(rightType); okE && eb == lb {
				return c.tsfgScalarTypeByName(lb)
			}
			return nil
		}
		if rLits, okR := isAllNumericLiteralUnion(rightType); okR {
			if isIntBrand(lb) && nodeFloatSpelling(right, 0) {
				return nil
			}
			if !allLiteralsFitScalar(rLits, lb) {
				return nil
			}
			return c.tsfgScalarTypeByName(lb)
		}
		if lb == "f64" && rightType.flags&TypeFlagsNumber != 0 {
			return c.tsfgScalarTypeByName(lb)
		}
		return nil
	}
	if rHas {
		if leftType.flags&TypeFlagsEnumLike != 0 {
			if eb, okE := c.tsfgEnumBackingScalar(leftType); okE && eb == rb {
				return c.tsfgScalarTypeByName(rb)
			}
			return nil
		}
		if lLits, okL := isAllNumericLiteralUnion(leftType); okL {
			if isIntBrand(rb) && nodeFloatSpelling(left, 0) {
				return nil
			}
			if !allLiteralsFitScalar(lLits, rb) {
				return nil
			}
			return c.tsfgScalarTypeByName(rb)
		}
		if rb == "f64" && leftType.flags&TypeFlagsNumber != 0 {
			return c.tsfgScalarTypeByName(rb)
		}
		return nil
	}
	lLits, lIsLit := isAllNumericLiteralUnion(leftType)
	rLits, rIsLit := isAllNumericLiteralUnion(rightType)
	if (lIsLit || leftType.flags&TypeFlagsEnumLike != 0) && (rIsLit || rightType.flags&TypeFlagsEnumLike != 0) {
		if ctx := c.tsfgContextualScalarType(errorNode); ctx != nil {
			return ctx
		}
		lInt32 := !lIsLit || allLiteralsFitScalar(lLits, "i32")
		rInt32 := !rIsLit || allLiteralsFitScalar(rLits, "i32")
		lFloat := nodeFloatSpelling(left, 0) || !lInt32
		rFloat := nodeFloatSpelling(right, 0) || !rInt32
		if !lFloat && !rFloat {
			return c.tsfgScalarTypeByName("i32")
		}
		if lFloat && rFloat {
			return c.tsfgScalarTypeByName("f64")
		}
		// Mixed integer + float literals (e.g. `1 + 2.0`): leave as non-scalar `number`
		// so HIR rejects mixed `i32`/`f64` consistently across CLI and LSP.
		return nil
	}
	return nil
}

// TSFGInstantiateBodyType projects one expression or explicit type annotation in
// declaration under invocation's official resolved signature. Both syntax trees
// must belong to this checker, and node must be inside that exact declaration.
// No unchecked Signature or Type supplied by a caller enters the mapper.
func (c *Checker) TSFGInstantiateBodyType(invocation, declaration, node *ast.Node, typeNode bool) (*Type, bool) {
	if invocation == nil || invocation.Kind != ast.KindCallExpression || declaration == nil ||
		declaration.Kind != ast.KindFunctionDeclaration || node == nil {
		return nil, false
	}
	for _, candidate := range []*ast.Node{invocation, declaration, node} {
		file := ast.GetSourceFileOfNode(candidate)
		if file == nil || c.program.GetSourceFile(file.FileName()) != file {
			return nil, false
		}
	}
	inside := false
	for parent := node; parent != nil; parent = parent.Parent {
		if parent == declaration {
			inside = true
			break
		}
	}
	if !inside {
		return nil, false
	}
	call := invocation.AsCallExpression()
	if call.Expression.Kind != ast.KindIdentifier || call.TypeArguments == nil {
		return nil, false
	}
	sig := c.GetResolvedSignature(invocation)
	decl := declaration.AsFunctionDeclaration()
	if sig == nil || sig.declaration != declaration || sig.mapper == nil || decl.TypeParameters == nil ||
		len(call.TypeArguments.Nodes) != len(decl.TypeParameters.Nodes) ||
		c.GetSymbolAtLocation(call.Expression) != c.GetSymbolAtLocation(declaration.Name()) {
		return nil, false
	}
	var t *Type
	if typeNode {
		if !ast.IsTypeNode(node) {
			return nil, false
		}
		t = c.GetTypeFromTypeNode(node)
	} else {
		t = c.GetTypeAtLocation(node)
	}
	if t == nil {
		return nil, false
	}
	return c.instantiateType(t, sig.mapper), true
}

// TSFGResolvedCallTypeArgs returns the concrete inferred/explicit type arguments
// bound to a resolved generic call/new signature's target type parameters.
func (c *Checker) TSFGResolvedCallTypeArgs(call *ast.Node) ([]*Type, []*Type) {
	if call == nil {
		return nil, nil
	}
	sig := c.GetResolvedSignature(call)
	if sig == nil || sig.target == nil || sig.mapper == nil {
		return nil, nil
	}
	params := sig.target.TypeParameters()
	if len(params) == 0 {
		return nil, nil
	}
	args := make([]*Type, len(params))
	for i, tp := range params {
		args[i] = c.instantiateType(tp, sig.mapper)
	}
	return params, args
}

// TSFGTypeArguments safely returns the type arguments of a TypeReference type,
// returning nil instead of panicking for constructor, namespace, or non-reference object types.
func (c *Checker) TSFGTypeArguments(t *Type) []*Type {
	if t == nil || t.flags&TypeFlagsObject == 0 || t.ObjectFlags()&ObjectFlagsReference == 0 {
		return nil
	}
	return c.GetTypeArguments(t)
}

// TSFGIsReadonlySymbol reports whether sym is read-only according to the official checker.
func (c *Checker) TSFGIsReadonlySymbol(sym *ast.Symbol) bool {
	if c == nil || sym == nil {
		return false
	}
	return c.isReadonlySymbol(sym)
}

// TSFGClassTypeParams returns the declared type parameters of a class or interface declaration.
func (c *Checker) TSFGClassTypeParams(decl *ast.Node) []*Type {
	if decl == nil {
		return nil
	}
	sym := decl.Symbol()
	if sym == nil {
		return nil
	}
	t := c.GetDeclaredTypeOfSymbol(sym)
	if t == nil || t.flags&TypeFlagsObject == 0 || t.ObjectFlags()&ObjectFlagsClassOrInterface == 0 {
		return nil
	}
	return t.AsInterfaceType().LocalTypeParameters()
}
