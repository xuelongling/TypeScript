// SPDX-License-Identifier: Apache-2.0
// Canonical TypeScript & HIR display type text normalization shared by compat, hir, and lsp.
package types

import (
	"sort"
	"strings"
)

// NormalizeTypeText normalizes TypeScript/HIR type syntax into canonical tsfg form.
func NormalizeTypeText(s string) string {
	return NormalizeTypeTextDepth(s, 0, false)
}

// IsParamNameLhs reports whether lhs is a valid parameter name or destructuring pattern before `:`.
func IsParamNameLhs(lhs string) bool {
	lhs = strings.TrimSpace(lhs)
	lhs = strings.TrimPrefix(lhs, "...")
	lhs = strings.TrimSpace(lhs)
	lhs = strings.TrimSuffix(lhs, "?")
	lhs = strings.TrimSpace(lhs)
	if lhs == "" {
		return false
	}
	if (strings.HasPrefix(lhs, "{") && strings.HasSuffix(lhs, "}")) || (strings.HasPrefix(lhs, "[") && strings.HasSuffix(lhs, "]")) {
		return true
	}
	for i := 0; i < len(lhs); i++ {
		ch := lhs[i]
		if i == 0 && ch >= '0' && ch <= '9' {
			return false
		}
		if !IsWordByte(ch) {
			return false
		}
	}
	return true
}

// StripParamNamePrefix strips an optional parameter name prefix (`x?: T` -> `T`, true).
func StripParamNamePrefix(p string, allowInternalTokens bool) (string, bool) {
	p = strings.TrimSpace(p)
	if colon := FindTopLevelColon(p); colon >= 0 && (!allowInternalTokens || !IsInternalHirTypeToken(p, colon)) {
		lhs := strings.TrimSpace(p[:colon])
		if IsParamNameLhs(lhs) {
			isOpt := strings.HasSuffix(lhs, "?")
			return strings.TrimSpace(p[colon+1:]), isOpt
		}
	}
	return p, false
}

// NormalizeHotReloadParam normalizes a single parameter for hot-reload signature diffing.
func NormalizeHotReloadParam(p string) string {
	p, isOpt := StripParamNamePrefix(p, true)
	if isOpt {
		p = NormalizeTypeTextDepth(p, 0, true) + "|undefined"
	}
	return NormalizeTypeTextDepth(p, 0, true)
}

// SplitGenericSigPrefix splits a leading `<T, U>` type parameter list from a signature string.
func SplitGenericSigPrefix(sig string) (string, string) {
	sig = strings.TrimSpace(sig)
	if !strings.HasPrefix(sig, "<") {
		return "", sig
	}
	depth := 0
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case '<':
			depth++
		case '>':
			if i > 0 && sig[i-1] == '=' {
				continue
			}
			depth--
			if depth == 0 {
				return strings.TrimSpace(sig[:i+1]), strings.TrimSpace(sig[i+1:])
			}
		}
	}
	return "", sig
}

// ParseSigParts parses `(p1, p2) => R` (with optional leading `<T>` generic prefix).
func ParseSigParts(sig string) ([]string, string, bool) {
	_, sig = SplitGenericSigPrefix(sig)
	if !strings.HasPrefix(sig, "(") {
		return nil, "", false
	}
	closeParen, arrowIdx := FindTopLevelArrow(sig)
	if closeParen <= 0 || arrowIdx < closeParen {
		return nil, "", false
	}
	pPart := strings.TrimSpace(sig[1:closeParen])
	rPart := strings.TrimSpace(sig[arrowIdx+2:])
	var params []string
	if pPart != "" {
		params = SplitTopLevel(pPart, ',')
	}
	return params, rPart, true
}

// NormalizeHotReloadSig canonicalizes a full function signature for hot-reload ABI comparison.
func NormalizeHotReloadSig(sig string) string {
	tpPrefix, rest := SplitGenericSigPrefix(sig)
	ps, rt, ok := ParseSigParts(rest)
	if !ok {
		return NormalizeTypeTextDepth(sig, 0, true)
	}
	normPs := make([]string, len(ps))
	for i, p := range ps {
		normPs[i] = NormalizeHotReloadParam(p)
	}
	return tpPrefix + FormatFnSigType(normPs, NormalizeTypeTextDepth(rt, 0, true))
}

// NormalizeTypeTextDepth recursively normalizes TS/HIR type text up to a bounded depth.
func NormalizeTypeTextDepth(s string, depth int, allowInternalTokens bool) string {
	s = strings.TrimSpace(s)
	if s == "" || depth > 12 {
		return s
	}
	s = StripOuterParens(s)
	if strings.HasPrefix(s, "fn(") {
		if ps, rt, ok := ParseFnSigType(s); ok {
			for i, p := range ps {
				ps[i] = NormalizeTypeTextDepth(p, depth+1, allowInternalTokens)
			}
			return FormatFnSigType(ps, NormalizeTypeTextDepth(rt, depth+1, allowInternalTokens))
		}
	}
	if strings.HasPrefix(s, "(") {
		if closeParen, arrowIdx := FindTopLevelArrow(s); closeParen > 0 && arrowIdx > closeParen {
			paramsPart := strings.TrimSpace(s[1:closeParen])
			retPart := strings.TrimSpace(s[arrowIdx+2:])
			var pTypes []string
			if paramsPart != "" {
				for _, p := range SplitTopLevel(paramsPart, ',') {
					p, isOpt := StripParamNamePrefix(p, allowInternalTokens)
					if isOpt {
						p = NormalizeTypeTextDepth(p, depth+1, allowInternalTokens) + "|undefined"
					}
					pTypes = append(pTypes, NormalizeTypeTextDepth(p, depth+1, allowInternalTokens))
				}
			}
			return FormatFnSigType(pTypes, NormalizeTypeTextDepth(retPart, depth+1, allowInternalTokens))
		}
	}
	if uParts := SplitTopLevel(s, '|'); len(uParts) > 1 {
		seen := map[string]bool{}
		normParts := make([]string, 0, len(uParts))
		for _, p := range uParts {
			np := NormalizeTypeTextDepth(p, depth+1, allowInternalTokens)
			if np != "" && !seen[np] {
				seen[np] = true
				normParts = append(normParts, np)
			}
		}
		sort.Strings(normParts)
		return strings.Join(normParts, "|")
	}
	if rest, isRO := TrimReadonlyKeyword(s); isRO {
		norm := NormalizeTypeTextDepth(rest, depth+1, allowInternalTokens)
		if el, ok := ParseGenericArg(norm, "Array"); ok {
			return "ReadonlyArray<" + el + ">"
		}
		if strings.HasPrefix(norm, "[") && strings.HasSuffix(norm, "]") {
			return "readonly " + norm
		}
		return norm
	}
	if strings.HasPrefix(s, "ro:[") && strings.HasSuffix(s, "]") {
		return "readonly " + NormalizeTypeTextDepth(s[3:], depth+1, allowInternalTokens)
	}
	if len(s) > 2 && strings.HasSuffix(s, "[]") {
		base := strings.TrimSpace(s[:len(s)-2])
		return "Array<" + NormalizeTypeTextDepth(base, depth+1, allowInternalTokens) + ">"
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "[]"
		}
		elems := SplitTopLevel(inner, ',')
		for i, el := range elems {
			el, isOpt := StripParamNamePrefix(el, allowInternalTokens)
			if !isOpt && strings.HasSuffix(el, "?") {
				isOpt = true
				el = strings.TrimSpace(el[:len(el)-1])
			}
			nel := NormalizeTypeTextDepth(el, depth+1, allowInternalTokens)
			if isOpt {
				nel = NormalizeTypeTextDepth(nel+"|undefined", depth+1, allowInternalTokens)
			}
			elems[i] = nel
		}
		return "[" + strings.Join(elems, ",") + "]"
	}
	if lt := strings.IndexByte(s, '<'); lt > 0 && strings.HasSuffix(s, ">") {
		name := strings.TrimSpace(s[:lt])
		if !strings.ContainsAny(name, " ([{|") {
			inner := s[lt+1 : len(s)-1]
			args := SplitTopLevel(inner, ',')
			for i, a := range args {
				args[i] = NormalizeTypeTextDepth(a, depth+1, allowInternalTokens)
			}
			return name + "<" + strings.Join(args, ",") + ">"
		}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return "{}"
		}
		var rawMembers []string
		mDepth := 0
		mStart := 0
		for i := 0; i < len(inner); i++ {
			switch inner[i] {
			case '(', '<', '[', '{':
				mDepth++
			case '>':
				if i > 0 && (inner[i-1] == '-' || inner[i-1] == '=') {
					continue
				}
				if mDepth > 0 {
					mDepth--
				}
			case ')', ']', '}':
				if mDepth > 0 {
					mDepth--
				}
			case ';', ',':
				if mDepth == 0 {
					if part := strings.TrimSpace(inner[mStart:i]); part != "" {
						rawMembers = append(rawMembers, part)
					}
					mStart = i + 1
				}
			}
		}
		if tail := strings.TrimSpace(inner[mStart:]); tail != "" {
			rawMembers = append(rawMembers, tail)
		}
		normParamList := func(pPart string) []string {
			var pNorms []string
			if pPart == "" {
				return pNorms
			}
			for _, mp := range SplitTopLevel(pPart, ',') {
				mp, mpOpt := StripParamNamePrefix(mp, allowInternalTokens)
				np := NormalizeTypeTextDepth(mp, depth+1, allowInternalTokens)
				if mpOpt {
					np = NormalizeTypeTextDepth(np+"|undefined", depth+1, allowInternalTokens)
				}
				pNorms = append(pNorms, np)
			}
			return pNorms
		}
		getterTypes := map[string]string{}
		setterTypes := map[string]string{}
		normMembers := make([]string, 0, len(rawMembers))
		for _, m := range rawMembers {
			if m == "..." {
				normMembers = append(normMembers, "...")
				continue
			}
			if colon := FindTopLevelColon(m); colon > 0 {
				lhs := strings.TrimSpace(m[:colon])
				rhs := strings.TrimSpace(m[colon+1:])
				if strings.HasPrefix(lhs, "get ") || strings.HasPrefix(lhs, "get\t") || strings.HasPrefix(lhs, "get\n") {
					gRest := strings.TrimSpace(lhs[len("get"):])
					if lp := strings.IndexByte(gRest, '('); lp > 0 && strings.HasSuffix(gRest, ")") {
						gName := strings.TrimSpace(gRest[:lp])
						if gName != "" {
							getterTypes[gName] = NormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
							continue
						}
					}
				}
				if lp := strings.IndexByte(lhs, '('); lp >= 0 && strings.HasSuffix(lhs, ")") {
					mName := strings.TrimSpace(lhs[:lp])
					pPart := strings.TrimSpace(lhs[lp+1 : len(lhs)-1])
					pNorms := normParamList(pPart)
					retNorm := NormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
					normMembers = append(normMembers, mName+"("+strings.Join(pNorms, ",")+"):"+retNorm)
					continue
				}
				roPrefix := ""
				if rest, isRO := TrimReadonlyKeyword(lhs); isRO {
					roPrefix = "readonly "
					lhs = rest
				}
				optSuffix := ""
				if strings.HasSuffix(lhs, "?") {
					optSuffix = "?"
					lhs = strings.TrimSpace(strings.TrimSuffix(lhs, "?"))
				}
				valNorm := NormalizeTypeTextDepth(rhs, depth+1, allowInternalTokens)
				if optSuffix != "" {
					valNorm = NormalizeTypeTextDepth(valNorm+"|undefined", depth+1, allowInternalTokens)
				}
				normMembers = append(normMembers, roPrefix+lhs+optSuffix+":"+valNorm)
				continue
			}
			if strings.HasPrefix(m, "set ") || strings.HasPrefix(m, "set\t") || strings.HasPrefix(m, "set\n") {
				sRest := strings.TrimSpace(m[len("set"):])
				if lp := strings.IndexByte(sRest, '('); lp > 0 && strings.HasSuffix(sRest, ")") {
					sName := strings.TrimSpace(sRest[:lp])
					pPart := strings.TrimSpace(sRest[lp+1 : len(sRest)-1])
					pNorms := normParamList(pPart)
					if sName != "" {
						setterTypes[sName] = strings.Join(pNorms, ",")
						continue
					}
				}
			}
			normMembers = append(normMembers, NormalizeTypeTextDepth(m, depth+1, allowInternalTokens))
		}
		for gName, gt := range getterTypes {
			if _, hasSet := setterTypes[gName]; hasSet {
				normMembers = append(normMembers, gName+":"+gt)
			} else {
				normMembers = append(normMembers, "readonly "+gName+":"+gt)
			}
		}
		for sName, st := range setterTypes {
			if _, hasGet := getterTypes[sName]; !hasGet {
				normMembers = append(normMembers, "set "+sName+"("+st+")")
			}
		}
		sort.Strings(normMembers)
		return "{" + strings.Join(normMembers, ";") + "}"
	}
	return NormalizeTypeTextLeaf(s)
}

// IsInternalHirTypeToken reports whether p at colon index represents an internal HIR type ID token.
func IsInternalHirTypeToken(p string, colon int) bool {
	if colon <= 0 || colon+1 >= len(p) {
		return false
	}
	if p[colon-1] == ' ' || p[colon-1] == '\t' || p[colon+1] == ' ' || p[colon+1] == '\t' || p[colon+1] == '\n' || p[colon+1] == '\r' {
		return false
	}
	lhs := p[:colon]
	rhs := p[colon+1:]
	switch lhs {
	case "ro":
		if c2 := strings.IndexByte(rhs, ':'); c2 > 0 {
			return IsInternalHirTypeToken(rhs, c2)
		}
		return false
	case "struct_lit":
		end := len(rhs)
		for i := 0; i < len(rhs); i++ {
			switch rhs[i] {
			case '|', '&', '[', ']', ')', '>', ',', ' ', '\t':
				end = i
				goto checkHex
			}
		}
	checkHex:
		tok := rhs[:end]
		if len(tok) != 12 {
			return false
		}
		for i := 0; i < len(tok); i++ {
			ch := tok[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				return false
			}
		}
		return true
	case "type", "iface", "alias", "lsp_gen", "sym":
		if strings.HasPrefix(rhs, "/") {
			return strings.Contains(rhs[1:], ":")
		}
		if len(rhs) > 3 && ((rhs[0] >= 'a' && rhs[0] <= 'z') || (rhs[0] >= 'A' && rhs[0] <= 'Z')) && rhs[1] == ':' && (rhs[2] == '/' || rhs[2] == '\\') {
			return strings.Contains(rhs[3:], ":")
		}
		return false
	}
	return false
}

// TrimReadonlyKeyword trims a leading `readonly ` keyword followed by whitespace.
func TrimReadonlyKeyword(s string) (string, bool) {
	if len(s) > len("readonly") && strings.HasPrefix(s, "readonly") {
		switch s[len("readonly")] {
		case ' ', '\t', '\n', '\r':
			return strings.TrimSpace(s[len("readonly"):]), true
		}
	}
	return s, false
}

// FindTopLevelColon finds the first `:` at delimiter nesting depth 0.
func FindTopLevelColon(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// CollapseTypeWhitespace collapses redundant spaces while keeping word boundaries separated.
func CollapseTypeWhitespace(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			prev := fields[i-1]
			if len(prev) > 0 && len(f) > 0 && IsWordByte(prev[len(prev)-1]) && IsWordByte(f[0]) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(f)
	}
	return b.String()
}

// NormalizeTypeTextLeaf normalizes leaf type tokens (`number` -> `f64`, `boolean` -> `bool`).
func NormalizeTypeTextLeaf(s string) string {
	norm := CollapseTypeWhitespace(s)
	switch norm {
	case "number":
		return "f64"
	case "boolean":
		return "bool"
	}
	return norm
}

// FindTopLevelArrow finds the closing `)` and `=>` index of a top-level arrow function type.
func FindTopLevelArrow(s string) (int, int) {
	depth := 0
	for i := 0; i < len(s)-1; i++ {
		switch s[i] {
		case '(', '<', '[', '{':
			depth++
		case '>':
			if i > 0 && (s[i-1] == '-' || s[i-1] == '=') {
				continue
			}
			if depth > 0 {
				depth--
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
			if depth == 0 && s[i] == ')' {
				rest := strings.TrimSpace(s[i+1:])
				if strings.HasPrefix(rest, "=>") {
					idx := strings.Index(s[i+1:], "=>")
					if idx >= 0 {
						return i, i + 1 + idx
					}
				}
				return -1, -1
			}
		}
	}
	return -1, -1
}
