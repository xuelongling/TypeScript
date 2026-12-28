// SPDX-License-Identifier: Apache-2.0
// Real-time DOD DataLayout inlay hints and deterministic field-reorder QuickFix (> 8 B wasted padding).
package lsp

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

const (
	minPaddingBytesForQuickFix = 8
	cacheLineBytes             = 64
	fixedArrayMinLen           = 1
	fixedArrayMaxLen           = 65536
)

// InlayHint matches the LSP InlayHint shape.
type InlayHint struct {
	Position    Position `json:"position"`
	Label       string   `json:"label"`
	Kind        int      `json:"kind,omitempty"`
	PaddingLeft bool     `json:"paddingLeft,omitempty"`
}

// CodeAction represents an LSP CodeAction (quickfix).
type CodeAction struct {
	Title       string         `json:"title"`
	Kind        string         `json:"kind"`
	IsPreferred bool           `json:"isPreferred,omitempty"`
	Edit        *WorkspaceEdit `json:"edit,omitempty"`
}

type dodFieldMetrics struct {
	name    string
	typeStr string
	size    int
	align   int
	offset  int
	origIdx int
	node    *ast.Node
}

type dodStructLayout struct {
	name         string
	isComponent  bool
	byteSize     int
	align        int
	paddingBytes int
	soaCols      int
	rowsPerLine  float64
	fields       []dodFieldMetrics
	known        bool
}

func alignUpDOD(v, align int) int {
	if align <= 1 {
		return v
	}
	rem := v % align
	if rem == 0 {
		return v
	}
	return v + (align - rem)
}

func stripNullishType(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "|") {
		return s
	}
	parts := strings.Split(s, "|")
	var kept []string
	for _, p := range parts {
		pt := strings.TrimSpace(p)
		if pt == "" || pt == "undefined" || pt == "null" {
			continue
		}
		kept = append(kept, pt)
	}
	if len(kept) == 1 {
		return kept[0]
	}
	return s
}

func parseFixedArrayType(raw string) (elem string, count int, ok bool) {
	t := strings.TrimSpace(raw)
	if !strings.HasPrefix(t, "FixedArray<") || !strings.HasSuffix(t, ">") {
		return "", 0, false
	}
	inner := t[len("FixedArray<") : len(t)-1]
	depth := 0
	comma := -1
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '<', '(', '[':
			depth++
		case '>', ')', ']':
			depth--
		case ',':
			if depth == 0 {
				comma = i
			}
		}
		if comma >= 0 {
			break
		}
	}
	if comma < 0 {
		return "", 0, false
	}
	elem = strings.TrimSpace(inner[:comma])
	nStr := strings.TrimSpace(inner[comma+1:])
	nVal, err := strconv.Atoi(nStr)
	if err != nil || nVal < fixedArrayMinLen || nVal > fixedArrayMaxLen {
		return "", 0, false
	}
	return elem, nVal, true
}

func stripDODTypeDecorations(raw string) string {
	s := stripNullishType(raw)
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "ro:deep:") {
		s = strings.TrimSpace(s[len("ro:deep:"):])
	} else if strings.HasPrefix(s, "ro:") {
		s = strings.TrimSpace(s[len("ro:"):])
	}
	return s
}

func computeDODTypeMetrics(rawType string, typeDecls map[string]*ast.Node, check *checker.Checker, visiting map[string]bool) (size, align int, ok bool) {
	t := stripDODTypeDecorations(rawType)
	if t == "" || t == "void" || t == "undefined" || t == "null" {
		return 0, 1, false
	}
	switch t {
	case "bool", "boolean", "i8", "u8":
		return 1, 1, true
	case "i16", "u16", "f16":
		return 2, 2, true
	case "i32", "u32", "f32", "fx32":
		return 4, 4, true
	case "i64", "u64", "f64", "number", "isize", "usize", "fx64":
		return 8, 8, true
	case "Vec2f", "Vec2fx":
		return 8, 4, true
	case "Vec3f", "Vec3fx":
		return 12, 4, true
	case "Vec4f", "Quatf":
		return 16, 4, true
	case "Pcg32", "Xoroshiro128Plus":
		return 16, 8, true
	case "Mat4f":
		return 64, 4, true
	case "StringView":
		return 16, 8, true
	}
	if strings.HasPrefix(t, "Handle<") && strings.HasSuffix(t, ">") {
		return 8, 4, true
	}
	if (strings.HasPrefix(t, "Span<") || strings.HasPrefix(t, "ReadSpan<") ||
		strings.HasPrefix(t, "ScratchSpan<") || strings.HasPrefix(t, "ReadScratchSpan<")) &&
		strings.HasSuffix(t, ">") {
		return 16, 8, true
	}
	if elem, count, isFA := parseFixedArrayType(t); isFA {
		eSz, eAl, eOk := computeDODTypeMetrics(elem, typeDecls, check, visiting)
		if !eOk {
			return 0, 1, false
		}
		return alignUpDOD(eSz, eAl) * count, eAl, true
	}
	// Resolve local or imported @value/@component/@abi/@coroutine class, interface, struct_lit, or alias declarations.
	decl := typeDecls[t]
	if decl == nil {
		return 0, 1, false
	}
	if visiting[t] {
		return 0, 1, false
	}
	visiting[t] = true
	defer delete(visiting, t)

	if decl.Kind == ast.KindTypeAliasDeclaration {
		ta := decl.AsTypeAliasDeclaration()
		if ta == nil || ta.Type == nil {
			return 0, 1, false
		}
		dsf := ast.GetSourceFileOfNode(decl)
		if ta.Type.Kind == ast.KindTypeLiteral {
			tl := ta.Type.AsTypeLiteralNode()
			if tl == nil || tl.Members == nil {
				return 0, 1, false
			}
			nested := computeMembersDODLayout(t, false, tl.Members.Nodes, dsf, typeDecls, check, visiting)
			if !nested.known {
				return 0, 1, false
			}
			return nested.byteSize, nested.align, true
		}
		return computeDODTypeMetrics(schema.TrimmedNodeText(dsf, ta.Type), typeDecls, check, visiting)
	}
	if decl.Kind == ast.KindInterfaceDeclaration {
		id := decl.AsInterfaceDeclaration()
		if id == nil || id.Members == nil {
			return 0, 1, false
		}
		dsf := ast.GetSourceFileOfNode(decl)
		nested := computeMembersDODLayout(t, false, id.Members.Nodes, dsf, typeDecls, check, visiting)
		if !nested.known {
			return 0, 1, false
		}
		return nested.byteSize, nested.align, true
	}
	if decl.Kind != ast.KindClassDeclaration {
		return 0, 1, false
	}
	nested := computeClassDODLayout(decl, typeDecls, check, visiting)
	if !nested.known {
		return 0, 1, false
	}
	return nested.byteSize, nested.align, true
}

func collectDODTypeDecls(sf *ast.SourceFile, allFiles []*ast.SourceFile) map[string]*ast.Node {
	decls := map[string]*ast.Node{}
	addFromFile := func(f *ast.SourceFile) {
		if f == nil || f.Statements == nil {
			return
		}
		for _, stmt := range f.Statements.Nodes {
			switch stmt.Kind {
			case ast.KindClassDeclaration:
				if dn := stmt.AsClassDeclaration().Name(); dn != nil {
					if _, exists := decls[dn.Text()]; !exists {
						decls[dn.Text()] = stmt
					}
				}
			case ast.KindInterfaceDeclaration:
				if dn := stmt.AsInterfaceDeclaration().Name(); dn != nil {
					if _, exists := decls[dn.Text()]; !exists {
						decls[dn.Text()] = stmt
					}
				}
			case ast.KindTypeAliasDeclaration:
				if dn := stmt.AsTypeAliasDeclaration().Name(); dn != nil {
					if _, exists := decls[dn.Text()]; !exists {
						decls[dn.Text()] = stmt
					}
				}
			}
		}
	}
	// Prefer current file declarations first, then imported workspace files.
	addFromFile(sf)
	for _, f := range allFiles {
		if f != sf {
			addFromFile(f)
		}
	}
	return decls
}

func layoutFromFields(fields []dodFieldMetrics) (byteSize, align, paddingBytes int, withOffsets []dodFieldMetrics) {
	cur := 0
	maxAlign := 1
	sumSizes := 0
	withOffsets = make([]dodFieldMetrics, len(fields))
	for i, f := range fields {
		aligned := alignUpDOD(cur, f.align)
		f.offset = aligned
		withOffsets[i] = f
		cur = aligned + f.size
		sumSizes += f.size
		if f.align > maxAlign {
			maxAlign = f.align
		}
	}
	total := alignUpDOD(cur, maxAlign)
	return total, maxAlign, total - sumSizes, withOffsets
}

func propertyFieldTypeText(sf *ast.SourceFile, prop *ast.Node, check *checker.Checker) string {
	pd := prop.AsPropertyDeclaration()
	if pd.Type != nil {
		return schema.TrimmedNodeText(sf, pd.Type)
	}
	if pd.Initializer != nil {
		if lit := lspInferUntypedLiteralType(sf, pd.Initializer); lit != "" {
			return lit
		}
		if pd.Initializer.Kind == ast.KindTrueKeyword || pd.Initializer.Kind == ast.KindFalseKeyword {
			return "bool"
		}
	}
	if check != nil {
		if ct := check.GetTypeAtLocation(prop); ct != nil {
			return lspFormatType(check, ct)
		}
	}
	return ""
}

func computeMembersDODLayout(name string, isComp bool, members []*ast.Node, sf *ast.SourceFile, typeDecls map[string]*ast.Node, check *checker.Checker, visiting map[string]bool) dodStructLayout {
	var fields []dodFieldMetrics
	origIdx := 0
	for _, m := range members {
		var tStr string
		switch m.Kind {
		case ast.KindPropertyDeclaration:
			if schema.HasStaticModifier(m) {
				continue
			}
			tStr = propertyFieldTypeText(sf, m, check)
		case ast.KindPropertySignature:
			ps := m.AsPropertySignatureDeclaration()
			if ps == nil || ps.Type == nil {
				continue
			}
			tStr = schema.TrimmedNodeText(sf, ps.Type)
		default:
			continue
		}
		fSz, fAl, ok := computeDODTypeMetrics(tStr, typeDecls, check, visiting)
		if !ok {
			return dodStructLayout{name: name, isComponent: isComp, known: false}
		}
		fields = append(fields, dodFieldMetrics{
			name:    lspPropNameText(m.Name()),
			typeStr: tStr,
			size:    fSz,
			align:   fAl,
			origIdx: origIdx,
			node:    m,
		})
		origIdx++
	}
	byteSize, maxAlign, pad, withOffsets := layoutFromFields(fields)
	rows := 0.0
	if byteSize > 0 {
		rows = math.Floor((float64(cacheLineBytes)/float64(byteSize))*10.0) / 10.0
	}
	return dodStructLayout{
		name:         name,
		isComponent:  isComp,
		byteSize:     byteSize,
		align:        maxAlign,
		paddingBytes: pad,
		soaCols:      len(fields),
		rowsPerLine:  rows,
		fields:       withOffsets,
		known:        true,
	}
}

func computeClassDODLayout(classNode *ast.Node, typeDecls map[string]*ast.Node, check *checker.Checker, visiting map[string]bool) dodStructLayout {
	cd := classNode.AsClassDeclaration()
	if cd == nil {
		return dodStructLayout{}
	}
	name := ""
	if cd.Name() != nil {
		name = cd.Name().Text()
	}
	sf := ast.GetSourceFileOfNode(classNode)
	isComp := lspHasDec(check, classNode, "component", "tsfgComponent")
	var members []*ast.Node
	if cd.Members != nil {
		members = cd.Members.Nodes
	}
	return computeMembersDODLayout(name, isComp, members, sf, typeDecls, check, visiting)
}

func formatDODInlayLabel(l dodStructLayout) string {
	base := fmt.Sprintf("%d B | align %d | padding %d B | %.1f rows/64B-cacheline",
		l.byteSize, l.align, l.paddingBytes, l.rowsPerLine)
	if l.isComponent {
		return fmt.Sprintf("%s | SoA %d cols", base, l.soaCols)
	}
	return base
}

func isDODDecoratedClass(check *checker.Checker, stmt *ast.Node) bool {
	if stmt == nil || stmt.Kind != ast.KindClassDeclaration {
		return false
	}
	return lspHasDec(check, stmt, "component", "tsfgComponent", "value", "tsfgValue", "abi", "coroutine")
}

func rangeOverlaps(a, b Range) bool {
	if a.End.Line < b.Start.Line || b.End.Line < a.Start.Line {
		return false
	}
	return true
}

func lspInlayHints(allFiles []*ast.SourceFile, check *checker.Checker, sf *ast.SourceFile, reqRange *Range) []InlayHint {
	if sf == nil || sf.Statements == nil {
		return []InlayHint{}
	}
	typeDecls := collectDODTypeDecls(sf, allFiles)
	hints := []InlayHint{}
	for _, stmt := range sf.Statements.Nodes {
		if !isDODDecoratedClass(check, stmt) {
			continue
		}
		cd := stmt.AsClassDeclaration()
		if cd.Name() == nil {
			continue
		}
		declRange := lspRangeFromNode(sf, stmt)
		if reqRange != nil && !rangeOverlaps(declRange, *reqRange) {
			continue
		}
		visiting := map[string]bool{cd.Name().Text(): true}
		layout := computeClassDODLayout(stmt, typeDecls, check, visiting)
		if !layout.known {
			continue
		}
		endPos := lspPositionFromOffset(sf, cd.Name().End())
		hints = append(hints, InlayHint{
			Position:    endPos,
			Label:       formatDODInlayLabel(layout),
			Kind:        1, // Type
			PaddingLeft: true,
		})
	}
	return hints
}

func fieldAttachedSpan(sf *ast.SourceFile, text string, node *ast.Node, floor int) (start, end int) {
	tokStart := lspTokenStartOffset(sf, node)
	end = node.End()
	if floor < 0 {
		floor = 0
	}
	if floor > tokStart {
		floor = tokStart
	}

	// Trailing inline comment on the same line (stopping before newline, `}`, or non-comment code).
	scan := end
	for scan < len(text) && (text[scan] == ' ' || text[scan] == '\t') {
		scan++
	}
	if scan+1 < len(text) && text[scan] == '/' && text[scan+1] == '/' {
		eol := scan + 2
		for eol < len(text) && text[eol] != '\r' && text[eol] != '\n' {
			eol++
		}
		end = eol
	} else {
		cur := scan
		for cur+1 < len(text) && text[cur] == '/' && text[cur+1] == '*' {
			closeIdx := strings.Index(text[cur+2:], "*/")
			if closeIdx < 0 {
				break
			}
			after := cur + 2 + closeIdx + 2
			if strings.ContainsAny(text[cur:after], "\r\n") {
				break
			}
			end = after
			cur = after
			for cur < len(text) && (text[cur] == ' ' || text[cur] == '\t') {
				cur++
			}
			if cur+1 < len(text) && text[cur] == '/' && text[cur+1] == '/' {
				eol := cur + 2
				for eol < len(text) && text[eol] != '\r' && text[eol] != '\n' {
					eol++
				}
				end = eol
				break
			}
		}
	}

	// Leading contiguous comment lines immediately above the field (only when field starts on its own line).
	lineStart := tokStart
	for lineStart > floor && text[lineStart-1] != '\n' && text[lineStart-1] != '\r' {
		lineStart--
	}
	if lineStart < floor || strings.TrimSpace(text[lineStart:tokStart]) != "" {
		return tokStart, end
	}
	start = lineStart
	inBlockComment := false
	pos := lineStart
	for pos > floor {
		prevEnd := pos
		if text[prevEnd-1] == '\n' {
			prevEnd--
		}
		if prevEnd > floor && text[prevEnd-1] == '\r' {
			prevEnd--
		}
		if prevEnd == pos {
			break
		}
		prevStart := prevEnd
		for prevStart > floor && text[prevStart-1] != '\n' && text[prevStart-1] != '\r' {
			prevStart--
		}
		trimmed := strings.TrimSpace(text[prevStart:prevEnd])
		if trimmed == "" {
			break
		}
		if inBlockComment {
			start = prevStart
			if strings.HasPrefix(trimmed, "/*") {
				inBlockComment = false
			}
			pos = prevStart
			continue
		}
		if strings.HasPrefix(trimmed, "//") {
			start = prevStart
			pos = prevStart
			continue
		}
		if strings.HasPrefix(trimmed, "/*") && strings.HasSuffix(trimmed, "*/") {
			start = prevStart
			pos = prevStart
			continue
		}
		if strings.HasSuffix(trimmed, "*/") && !strings.Contains(trimmed, ";") && !strings.Contains(trimmed, "{") {
			inBlockComment = true
			start = prevStart
			pos = prevStart
			continue
		}
		break
	}
	return start, end
}

func lspCodeActions(allFiles []*ast.SourceFile, check *checker.Checker, sf *ast.SourceFile, docURI string, reqRange *Range, onlyKinds []string) []CodeAction {
	if sf == nil || sf.Statements == nil {
		return []CodeAction{}
	}
	if len(onlyKinds) > 0 {
		allowsQuickFix := false
		for _, k := range onlyKinds {
			if k == "quickfix" || strings.HasPrefix(k, "quickfix.") {
				allowsQuickFix = true
				break
			}
		}
		if !allowsQuickFix {
			return []CodeAction{}
		}
	}

	typeDecls := collectDODTypeDecls(sf, allFiles)
	text := sf.Text()
	actions := []CodeAction{}
	for _, stmt := range sf.Statements.Nodes {
		if !isDODDecoratedClass(check, stmt) {
			continue
		}
		declRange := lspRangeFromNode(sf, stmt)
		if reqRange != nil && !rangeOverlaps(declRange, *reqRange) {
			continue
		}
		cd := stmt.AsClassDeclaration()
		name := ""
		if cd.Name() != nil {
			name = cd.Name().Text()
		}
		visiting := map[string]bool{}
		if name != "" {
			visiting[name] = true
		}
		layout := computeClassDODLayout(stmt, typeDecls, check, visiting)
		if !layout.known || layout.paddingBytes <= minPaddingBytesForQuickFix || len(layout.fields) < 2 {
			continue
		}

		// Deterministic reorder: descending alignment, stable tie-break by original index.
		sortedFields := make([]dodFieldMetrics, len(layout.fields))
		copy(sortedFields, layout.fields)
		sort.SliceStable(sortedFields, func(i, j int) bool {
			if sortedFields[i].align != sortedFields[j].align {
				return sortedFields[i].align > sortedFields[j].align
			}
			return sortedFields[i].origIdx < sortedFields[j].origIdx
		})

		_, _, newPad, _ := layoutFromFields(sortedFields)
		if newPad >= layout.paddingBytes {
			continue
		}

		origRanges := make([]Range, len(layout.fields))
		origTexts := make([]string, len(layout.fields))
		floor := stmt.Pos()
		if braceIdx := strings.IndexByte(text[stmt.Pos():stmt.End()], '{'); braceIdx >= 0 {
			floor = stmt.Pos() + braceIdx + 1
		}
		for i, f := range layout.fields {
			s, e := fieldAttachedSpan(sf, text, f.node, floor)
			origRanges[i] = lspRangeFromByteSpan(sf, s, e)
			origTexts[i] = text[s:e]
			floor = e
		}
		edits := make([]TextEdit, 0, len(layout.fields))
		for i, sfField := range sortedFields {
			if sfField.origIdx == i {
				continue
			}
			edits = append(edits, TextEdit{
				Range:   origRanges[i],
				NewText: origTexts[sfField.origIdx],
			})
		}
		if len(edits) == 0 {
			continue
		}

		saved := layout.paddingBytes - newPad
		actions = append(actions, CodeAction{
			Title:       fmt.Sprintf("Reorder fields in '%s' to save %d B padding (%d B -> %d B)", name, saved, layout.paddingBytes, newPad),
			Kind:        "quickfix",
			IsPreferred: true,
			Edit: &WorkspaceEdit{
				Changes: map[string][]TextEdit{
					docURI: edits,
				},
			},
		})
	}
	return actions
}
