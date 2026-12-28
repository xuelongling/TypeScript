// SPDX-License-Identifier: Apache-2.0
// Fixed-width numeric literal validation, width queries, and binary result typing for tsfg.
package compat

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// NumericWidth returns bit width, signedness, and float kind for a fixed-width tsfg numeric scalar.
func NumericWidth(scalar string) (bits int, signed bool, isFloat bool, ok bool) {
	if spec, isInt := prelude.IntScalars[scalar]; isInt {
		return spec.Bits, spec.Signed, false, true
	}
	switch scalar {
	case "f16":
		return 16, true, true, true
	case "f32":
		return 32, true, true, true
	case "f64":
		return 64, true, true, true
	}
	return 0, false, false, false
}

// ScalarSliceSubset reports whether every element of sub is contained in sup.
func ScalarSliceSubset(sub, sup []string) bool {
	for _, s := range sub {
		if !slices.Contains(sup, s) {
			return false
		}
	}
	return true
}

// ParseExactIntLiteral parses an exact mathematical integer token (decimal, 0x, 0b, 0o, with `_` separators)
// using math/big -- never going through host float64 (R01 Section 4.1).
func ParseExactIntLiteral(rawToken string, negated bool) (*big.Int, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(rawToken), "_", "")
	if cleaned == "" {
		return nil, false
	}
	if strings.ContainsAny(cleaned, ".eE") && !strings.HasPrefix(cleaned, "0x") && !strings.HasPrefix(cleaned, "0X") {
		return nil, false
	}
	val := new(big.Int)
	var ok bool
	switch {
	case strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X"):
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

// CheckIntLiteralInRange verifies an exact mathematical integer fits in the target fixed-width scalar (R01 Section 4.1).
func CheckIntLiteralInRange(val *big.Int, scalar string) bool {
	spec, ok := prelude.IntScalars[scalar]
	if !ok {
		return false
	}
	if spec.Signed {
		minV := new(big.Int).Lsh(big.NewInt(-1), uint(spec.Bits-1))
		maxV := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(spec.Bits-1)), big.NewInt(1))
		return val.Cmp(minV) >= 0 && val.Cmp(maxV) <= 0
	}
	if val.Sign() < 0 {
		return false
	}
	maxV := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(spec.Bits)), big.NewInt(1))
	return val.Cmp(maxV) <= 0
}

// ratToF16Bits converts an exact mathematical rational number directly into IEEE 754 binary16
// using round-to-nearest-even with zero double-rounding through f64 (R01 Section 4.1).
func ratToF16Bits(r *big.Rat, neg bool) (uint16, bool) {
	sign := uint16(0)
	if neg {
		sign = 0x8000
	}
	if r.Sign() == 0 {
		return sign, false
	}
	absR := new(big.Rat).Abs(r)

	maxHalfway := big.NewRat(65520, 1)
	if absR.Cmp(maxHalfway) >= 0 {
		return sign | 0x7C00, true
	}

	minNormal := big.NewRat(1, 1<<14)
	if absR.Cmp(minNormal) < 0 {
		scaled := new(big.Rat).Mul(absR, big.NewRat(1<<24, 1))
		q := roundRatToNearestEvenUint64(scaled)
		if q >= 0x0400 {
			return sign | 0x0400, false
		}
		return sign | uint16(q), false
	}

	num := absR.Num()
	den := absR.Denom()
	e := num.BitLen() - den.BitLen()
	cmpPow2 := func(exp int) int {
		if exp >= 0 {
			rhs := new(big.Int).Lsh(den, uint(exp))
			return num.Cmp(rhs)
		}
		lhs := new(big.Int).Lsh(num, uint(-exp))
		return lhs.Cmp(den)
	}
	for cmpPow2(e) < 0 {
		e--
	}
	for cmpPow2(e+1) >= 0 {
		e++
	}

	shift := 10 - e
	scaled := new(big.Rat).Set(absR)
	if shift > 0 {
		scaled.Mul(scaled, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(shift))))
	} else if shift < 0 {
		scaled.Quo(scaled, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), uint(-shift))))
	}
	sig := roundRatToNearestEvenUint64(scaled)
	if sig >= 2048 {
		sig >>= 1
		e++
	}
	if e > 15 {
		return sign | 0x7C00, true
	}
	hExp := uint16(e + 15)
	frac := uint16(sig & 0x03FF)
	return sign | (hExp << 10) | frac, false
}

func roundRatToNearestEvenUint64(r *big.Rat) uint64 {
	num := r.Num()
	den := r.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	twoRem := new(big.Int).Lsh(rem, 1)
	cmp := twoRem.Cmp(den)
	qu := q.Uint64()
	if cmp > 0 || (cmp == 0 && (qu&1) != 0) {
		qu++
	}
	return qu
}

// EstimateDecimalMag estimates floor(log10(|val|)) of a decimal float string in O(N) time
// without arbitrary-precision allocation.
func EstimateDecimalMag(cleaned string) (mag int64, isZero bool, ok bool) {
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

// ParseFloatLiteralToTarget parses a numeric literal directly into target IEEE f16/f32/f64 bits,
// rejecting finite literals that round to infinity and permitting underflow to signed zero (R01 Section 4.1).
func ParseFloatLiteralToTarget(rawToken string, negated bool, target string) (string, string, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(rawToken), "_", "")
	if strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X") ||
		strings.HasPrefix(cleaned, "0b") || strings.HasPrefix(cleaned, "0B") ||
		strings.HasPrefix(cleaned, "0o") || strings.HasPrefix(cleaned, "0O") {
		iv, ok := ParseExactIntLiteral(cleaned, negated)
		if !ok {
			return "", "", false
		}
		if iv.Sign() == 0 && negated {
			cleaned = "-0"
		} else {
			cleaned = iv.String()
		}
	} else if negated {
		cleaned = "-" + cleaned
	}
	if mag, isZero, valid := EstimateDecimalMag(cleaned); valid && !isZero {
		switch target {
		case "f16":
			if mag > 10 {
				return "", "", false
			}
			if mag < -20 {
				if negated {
					return "-0", "8000", true
				}
				return "0", "0000", true
			}
		case "f32":
			if mag > 45 {
				return "", "", false
			}
			if mag < -55 {
				if negated {
					return "-0", "80000000", true
				}
				return "0", "00000000", true
			}
		default: // f64
			if mag > 320 {
				return "", "", false
			}
			if mag < -340 {
				if negated {
					return "-0", "8000000000000000", true
				}
				return "0", "0000000000000000", true
			}
		}
	}
	switch target {
	case "f32":
		v32, err := strconv.ParseFloat(cleaned, 32)
		if err != nil {
			if !errors.Is(err, strconv.ErrRange) || math.IsInf(v32, 0) {
				return "", "", false
			}
		}
		f := float32(v32)
		if math.IsInf(float64(f), 0) {
			return "", "", false
		}
		bits := math.Float32bits(f)
		return strconv.FormatFloat(float64(f), 'g', -1, 32), fmt.Sprintf("%08x", bits), true
	case "f16":
		r, ok := new(big.Rat).SetString(cleaned)
		if !ok {
			return "", "", false
		}
		bits, overflow := ratToF16Bits(r, negated)
		if overflow {
			return "", "", false
		}
		return cleaned, fmt.Sprintf("%04x", bits), true
	default: // f64
		v64, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			if !errors.Is(err, strconv.ErrRange) || math.IsInf(v64, 0) {
				return "", "", false
			}
		}
		if math.IsInf(v64, 0) {
			return "", "", false
		}
		bits := math.Float64bits(v64)
		return strconv.FormatFloat(v64, 'g', -1, 64), fmt.Sprintf("%016x", bits), true
	}
}

// ParseFixedPointLiteralToRaw converts an exact mathematical numeric literal directly into a Q16.16 (`fx32`)
// or Q32.32 (`fx64`) signed raw integer using round-to-nearest-even with zero float64 double-rounding.
func ParseFixedPointLiteralToRaw(rawToken string, negated bool, target string) (string, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(rawToken), "_", "")
	if cleaned == "" {
		return "", false
	}
	var fracBits uint
	var minRaw, maxRaw *big.Int
	switch target {
	case "fx32":
		fracBits = 16
		minRaw = big.NewInt(-1 << 31)
		maxRaw = big.NewInt((1 << 31) - 1)
	case "fx64":
		fracBits = 32
		minRaw = new(big.Int).Lsh(big.NewInt(-1), 63)
		maxRaw = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 63), big.NewInt(1))
	default:
		return "", false
	}
	var r *big.Rat
	if strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X") ||
		strings.HasPrefix(cleaned, "0b") || strings.HasPrefix(cleaned, "0B") ||
		strings.HasPrefix(cleaned, "0o") || strings.HasPrefix(cleaned, "0O") {
		iv, ok := ParseExactIntLiteral(cleaned, negated)
		if !ok {
			return "", false
		}
		r = new(big.Rat).SetInt(iv)
	} else {
		if negated {
			cleaned = "-" + cleaned
		}
		var ok bool
		r, ok = new(big.Rat).SetString(cleaned)
		if !ok {
			return "", false
		}
	}
	scale := new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), fracBits))
	scaled := new(big.Rat).Mul(r, scale)
	isNeg := scaled.Sign() < 0
	absScaled := new(big.Rat).Abs(scaled)
	// Handle exact 2^63 magnitude for `-2147483648.0` in fx64 cleanly via big.Int.
	num := absScaled.Num()
	den := absScaled.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	twoRem := new(big.Int).Lsh(rem, 1)
	cmp := twoRem.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}
	if isNeg {
		q.Neg(q)
	}
	if q.Cmp(minRaw) < 0 || q.Cmp(maxRaw) > 0 {
		return "", false
	}
	return q.String(), true
}

// InferUntypedNumericLiteralType infers the default tsfg type (`i32` or `f64`, or `unknown` on int overflow) for an untyped numeric literal.
func InferUntypedNumericLiteralType(tok string, negated bool) string {
	if strings.ContainsAny(tok, ".eE") && !strings.HasPrefix(tok, "0x") && !strings.HasPrefix(tok, "0X") {
		return "f64"
	}
	if val, ok := ParseExactIntLiteral(tok, negated); !ok || !CheckIntLiteralInRange(val, "i32") {
		return "unknown"
	}
	return "i32"
}

// NumericLiteralNodeFitsScalar reports whether a numeric literal AST node fits within targetScalar.
func NumericLiteralNodeFitsScalar(expr *ast.Node, targetScalar string) bool {
	if expr == nil || !prelude.ScalarTypes[targetScalar] || targetScalar == "bool" {
		return false
	}
	cur, neg, ok := schema.UnwrapNumericLiteralNode(expr)
	if !ok || cur == nil {
		return false
	}
	sf := ast.GetSourceFileOfNode(cur)
	raw := schema.TrimmedNodeText(sf, cur)
	if raw == "" {
		raw = cur.Text()
	}
	if _, isInt := prelude.IntScalars[targetScalar]; isInt {
		bi, okInt := ParseExactIntLiteral(raw, neg)
		return okInt && CheckIntLiteralInRange(bi, targetScalar)
	}
	if prelude.IsFixedPointType(targetScalar) {
		_, okFx := ParseFixedPointLiteralToRaw(raw, neg, targetScalar)
		return okFx
	}
	_, _, okFlt := ParseFloatLiteralToTarget(raw, neg, targetScalar)
	return okFlt
}

func splitNormalizedUnionArms(t string) []string {
	raw := types.SplitUnionTopLevel(t)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// BinaryNumericResultType infers the resulting fixed-width scalar type of a binary operator expression.
func BinaryNumericResultType(op, lt, rt string, leftLit, rightLit bool, leftNode, rightNode *ast.Node) string {
	lt = strings.TrimSpace(lt)
	rt = strings.TrimSpace(rt)
	if op == "+" && (lt == "string" || rt == "string") {
		return "string"
	}
	lParts := splitNormalizedUnionArms(lt)
	rParts := splitNormalizedUnionArms(rt)
	hasUnknownOrBool := func(parts []string) bool {
		for _, p := range parts {
			if p == "unknown" || p == "bool" {
				return true
			}
		}
		return false
	}
	if hasUnknownOrBool(lParts) || hasUnknownOrBool(rParts) {
		return "unknown"
	}
	isShift := op == "<<" || op == ">>" || op == ">>>"
	if isShift {
		if lt != "" {
			if len(lParts) != 1 {
				return "unknown"
			}
			if _, ok := prelude.IntScalars[lParts[0]]; !ok {
				return "unknown"
			}
		}
		if rightLit {
			if !NumericLiteralNodeFitsScalar(rightNode, "i32") {
				return "unknown"
			}
		} else if rt != "" && rt != "i32" {
			return "unknown"
		}
		if lt != "" {
			return lParts[0]
		}
		return "unknown"
	}
	isBitwise := op == "&" || op == "|" || op == "^"
	if isBitwise {
		if !leftLit && lt != "" {
			if len(lParts) != 1 {
				return "unknown"
			}
			if _, ok := prelude.IntScalars[lParts[0]]; !ok {
				return "unknown"
			}
		}
		if !rightLit && rt != "" {
			if len(rParts) != 1 {
				return "unknown"
			}
			if _, ok := prelude.IntScalars[rParts[0]]; !ok {
				return "unknown"
			}
		}
	}
	var lScalars, rScalars []string
	for _, p := range lParts {
		if prelude.ScalarTypes[p] || prelude.IsFixedPointType(p) {
			lScalars = append(lScalars, p)
		}
	}
	for _, p := range rParts {
		if prelude.ScalarTypes[p] || prelude.IsFixedPointType(p) {
			rScalars = append(rScalars, p)
		}
	}
	if leftLit && !rightLit && rt != "" {
		if len(rParts) != 1 || len(rScalars) != 1 {
			if len(rParts) > 1 || len(rScalars) > 0 {
				return "unknown"
			}
			return rt
		}
		if !NumericLiteralNodeFitsScalar(leftNode, rScalars[0]) {
			return "unknown"
		}
		return rScalars[0]
	}
	if !leftLit && rightLit && lt != "" {
		if len(lParts) != 1 || len(lScalars) != 1 {
			if len(lParts) > 1 || len(lScalars) > 0 {
				return "unknown"
			}
			return lt
		}
		if !NumericLiteralNodeFitsScalar(rightNode, lScalars[0]) {
			return "unknown"
		}
		return lScalars[0]
	}
	if len(lScalars) > 0 && len(rScalars) > 0 {
		for _, ls := range lScalars {
			for _, rs := range rScalars {
				if ls != rs {
					return "unknown"
				}
			}
		}
		if len(lParts) > 1 || len(rParts) > 1 {
			return "unknown"
		}
		return lScalars[0]
	}
	if len(lParts) > 1 && len(lScalars) > 0 && rt != "" {
		return "unknown"
	}
	if len(rParts) > 1 && len(rScalars) > 0 && lt != "" {
		return "unknown"
	}
	if lt != "" {
		if !leftLit || rightLit {
			return lt
		}
	}
	if rt != "" {
		return rt
	}
	return lt
}
