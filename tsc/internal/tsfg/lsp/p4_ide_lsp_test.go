// SPDX-License-Identifier: Apache-2.0
// Tests for Wave P4-4.1 Subtrack C: cross-file references (includeDeclaration), safe rename,
// call hierarchy, semantic tokens, DOD layout inlay hints, and field-reorder QuickFix (> 8 B padding).
package lsp_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/tsfg/lsp"
)

type decodedSemToken struct {
	line      int
	character int
	length    int
	tokenType string
	modifiers []string
	text      string
}

func decodeSemanticTokens(t *testing.T, src string, caps map[string]any, rawData []any) []decodedSemToken {
	t.Helper()
	semProv := caps["semanticTokensProvider"].(map[string]any)
	legend := semProv["legend"].(map[string]any)
	tokTypesRaw := legend["tokenTypes"].([]any)
	tokModsRaw := legend["tokenModifiers"].([]any)
	tokTypes := make([]string, len(tokTypesRaw))
	for i, v := range tokTypesRaw {
		tokTypes[i] = v.(string)
	}
	tokMods := make([]string, len(tokModsRaw))
	for i, v := range tokModsRaw {
		tokMods[i] = v.(string)
	}
	lines := strings.Split(src, "\n")
	if len(rawData)%5 != 0 {
		t.Fatalf("semanticTokens data length %d is not a multiple of 5", len(rawData))
	}
	out := make([]decodedSemToken, 0, len(rawData)/5)
	curLine := 0
	curChar := 0
	for i := 0; i < len(rawData); i += 5 {
		dLine := int(rawData[i].(float64))
		dChar := int(rawData[i+1].(float64))
		length := int(rawData[i+2].(float64))
		tIdx := int(rawData[i+3].(float64))
		mBits := int(rawData[i+4].(float64))
		curLine += dLine
		if dLine == 0 {
			curChar += dChar
		} else {
			curChar = dChar
		}
		var mods []string
		for bi, mn := range tokMods {
			if (mBits & (1 << bi)) != 0 {
				mods = append(mods, mn)
			}
		}
		snippet := ""
		if curLine >= 0 && curLine < len(lines) && curChar >= 0 && curChar+length <= len(lines[curLine]) {
			snippet = lines[curLine][curChar : curChar+length]
		}
		out = append(out, decodedSemToken{
			line:      curLine,
			character: curChar,
			length:    length,
			tokenType: tokTypes[tIdx],
			modifiers: mods,
			text:      snippet,
		})
	}
	return out
}

func hasMod(tok decodedSemToken, want string) bool {
	for _, m := range tok.modifiers {
		if m == want {
			return true
		}
	}
	return false
}

func applyWorkspaceTextEdits(t *testing.T, orig string, rawEdits []any) string {
	t.Helper()
	events := make([]lsp.TextDocumentContentChangeEvent, 0, len(rawEdits))
	for _, re := range rawEdits {
		em := re.(map[string]any)
		rm := em["range"].(map[string]any)
		sm := rm["start"].(map[string]any)
		enm := rm["end"].(map[string]any)
		events = append(events, lsp.TextDocumentContentChangeEvent{
			Range: &lsp.Range{
				Start: lsp.Position{Line: int(sm["line"].(float64)), Character: int(sm["character"].(float64))},
				End:   lsp.Position{Line: int(enm["line"].(float64)), Character: int(enm["character"].(float64))},
			},
			Text: em["newText"].(string),
		})
	}
	// Apply in reverse document order so earlier offsets stay valid.
	for i := 0; i < len(events); i++ {
		for j := i + 1; j < len(events); j++ {
			a, b := events[i].Range.Start, events[j].Range.Start
			if b.Line > a.Line || (b.Line == a.Line && b.Character > a.Character) {
				events[i], events[j] = events[j], events[i]
			}
		}
	}
	return lsp.ApplyContentChanges(orig, events)
}

func TestStdioLspCrossFileReferencesRenameAndCallHierarchy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	mathPath := filepath.Join(dir, "math_util.ts")
	entryPath := filepath.Join(dir, "entry.ts")
	diskCallerPath := filepath.Join(dir, "disk_caller.ts")

	mathSrc := strings.Join([]string{
		`export function leaf(v: i32): i32 {`,
		`  return v + 1;`,
		`}`,
		`export function computeScore(x: i32): i32 {`,
		`  return leaf(x) * 2;`,
		`}`,
		``,
	}, "\n")
	entrySrc := strings.Join([]string{
		`import { computeScore } from "./math_util";`,
		`export function runGame(n: i32): i32 {`,
		`  return computeScore(n);`,
		`}`,
		``,
	}, "\n")
	// Leave disk_caller.ts unopened on disk to verify workspace-wide NameTable disk discovery.
	diskCallerSrc := strings.Join([]string{
		`import { computeScore as scoreAlias } from "./math_util";`,
		`export function bonus(k: i32): i32 {`,
		`  return scoreAlias(k) + 10;`,
		`}`,
		``,
	}, "\n")

	for p, src := range map[string]string{
		mathPath:       mathSrc,
		entryPath:      entrySrc,
		diskCallerPath: diskCallerSrc,
	} {
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	h := startRpcHarness(t)
	defer h.shutdownAndClose()

	initResp := h.request("initialize", map[string]any{"rootUri": toFileURI(dir)})
	caps := initResp["result"].(map[string]any)["capabilities"].(map[string]any)
	if caps["callHierarchyProvider"] != true || caps["renameProvider"] == nil || caps["inlayHintProvider"] != true || caps["codeActionProvider"] == nil || caps["semanticTokensProvider"] == nil {
		t.Fatalf("missing P4-4.1 LSP capabilities: %+v", caps)
	}
	h.notify("initialized", map[string]any{})

	mathURI := toFileURI(mathPath)
	entryURI := toFileURI(entryPath)
	diskURI := toFileURI(diskCallerPath)

	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": mathURI, "languageId": "typescript", "version": 1, "text": mathSrc},
	})
	_ = h.readMsg()
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": entryURI, "languageId": "typescript", "version": 1, "text": entrySrc},
	})
	_ = h.readMsg()

	// 1. Cross-file references with includeDeclaration=true vs false (includes unopened disk_caller.ts!).
	refsWithDecl := h.request("textDocument/references", map[string]any{
		"textDocument": map[string]any{"uri": mathURI},
		"position":     map[string]any{"line": 3, "character": 17},
		"context":      map[string]any{"includeDeclaration": true},
	})["result"].([]any)
	refsNoDecl := h.request("textDocument/references", map[string]any{
		"textDocument": map[string]any{"uri": mathURI},
		"position":     map[string]any{"line": 3, "character": 17},
		"context":      map[string]any{"includeDeclaration": false},
	})["result"].([]any)

	if len(refsWithDecl) != len(refsNoDecl)+1 {
		t.Fatalf("includeDeclaration delta mismatch: with=%d without=%d (with=%+v, without=%+v)", len(refsWithDecl), len(refsNoDecl), refsWithDecl, refsNoDecl)
	}
	seenFiles := map[string]bool{}
	for _, r := range refsWithDecl {
		seenFiles[strings.ToLower(r.(map[string]any)["uri"].(string))] = true
	}
	if !seenFiles[strings.ToLower(mathURI)] || !seenFiles[strings.ToLower(entryURI)] || !seenFiles[strings.ToLower(diskURI)] {
		t.Fatalf("expected references across math_util, entry, and unopened disk_caller, got %+v", seenFiles)
	}

	// 2. prepareRename (positive) & rename (positive cross-file, preserves import alias `scoreAlias`).
	prep := h.request("textDocument/prepareRename", map[string]any{
		"textDocument": map[string]any{"uri": mathURI},
		"position":     map[string]any{"line": 3, "character": 17},
	})
	if prep["error"] != nil {
		t.Fatalf("prepareRename failed unexpectedly: %+v", prep["error"])
	}
	if prep["result"].(map[string]any)["placeholder"] != "computeScore" {
		t.Fatalf("unexpected prepareRename placeholder: %+v", prep["result"])
	}

	renResp := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": mathURI},
		"position":     map[string]any{"line": 3, "character": 17},
		"newName":      "calcScore",
	})
	if renResp["error"] != nil {
		t.Fatalf("rename failed unexpectedly: %+v", renResp["error"])
	}
	changes := renResp["result"].(map[string]any)["changes"].(map[string]any)
	if len(changes) != 3 {
		t.Fatalf("expected multi-file WorkspaceEdit across 3 files, got %+v", changes)
	}
	for u, raw := range changes {
		var orig string
		switch strings.ToLower(u) {
		case strings.ToLower(mathURI):
			orig = mathSrc
		case strings.ToLower(entryURI):
			orig = entrySrc
		case strings.ToLower(diskURI):
			orig = diskCallerSrc
		default:
			t.Fatalf("unexpected URI in rename WorkspaceEdit: %s", u)
		}
		updated := applyWorkspaceTextEdits(t, orig, raw.([]any))
		if !strings.Contains(updated, "calcScore") {
			t.Fatalf("expected calcScore in renamed %s:\n%s", u, updated)
		}
		if strings.Contains(updated, "computeScore") {
			t.Fatalf("leftover computeScore in renamed %s:\n%s", u, updated)
		}
		if strings.EqualFold(u, diskURI) && !strings.Contains(updated, "scoreAlias") {
			t.Fatalf("import alias scoreAlias must be preserved in %s:\n%s", u, updated)
		}
	}

	// 3. Safe rename rejections: invalid, keyword, scalar builtin, prelude symbol, collision/shadowing.
	badNames := []struct {
		newName string
		wantErr string
	}{
		{"123invalid", "invalid identifier"},
		{"return", "reserved keyword"},
		{"i32", "builtin scalar"},
		{"toI32", "prelude builtin"},
		{"leaf", "already declared"},
	}
	for _, tc := range badNames {
		bad := h.request("textDocument/rename", map[string]any{
			"textDocument": map[string]any{"uri": mathURI},
			"position":     map[string]any{"line": 3, "character": 17},
			"newName":      tc.newName,
		})
		if bad["error"] == nil {
			t.Fatalf("expected rename to %q to be rejected, got result %+v", tc.newName, bad["result"])
		}
		msg := bad["error"].(map[string]any)["message"].(string)
		if !strings.Contains(strings.ToLower(msg), strings.ToLower(tc.wantErr)) {
			t.Fatalf("rename %q error %q did not mention %q", tc.newName, msg, tc.wantErr)
		}
	}

	// Prelude symbol rename rejection
	preludePath := filepath.Join(dir, "prelude_use.ts")
	preludeSrc := "export function f(x: f32): i32 {\n  return toI32(x);\n}\n"
	preludeURI := toFileURI(preludePath)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": preludeURI, "languageId": "typescript", "version": 1, "text": preludeSrc},
	})
	_ = h.readMsg()
	preludeReject := h.request("textDocument/prepareRename", map[string]any{
		"textDocument": map[string]any{"uri": preludeURI},
		"position":     map[string]any{"line": 1, "character": 10},
	})
	if preludeReject["error"] == nil || !strings.Contains(preludeReject["error"].(map[string]any)["message"].(string), "prelude") {
		t.Fatalf("expected prelude prepareRename rejection, got %+v", preludeReject)
	}

	// Shadowing rejection (inner block binding shadows outer local reference).
	shadowPath := filepath.Join(dir, "shadow.ts")
	shadowSrc := strings.Join([]string{
		`export function demo(): i32 {`,
		`  const outerVal: i32 = 1;`,
		`  {`,
		`    const innerVal: i32 = 2;`,
		`    return outerVal + innerVal;`,
		`  }`,
		`}`,
		``,
	}, "\n")
	shadowURI := toFileURI(shadowPath)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": shadowURI, "languageId": "typescript", "version": 1, "text": shadowSrc},
	})
	_ = h.readMsg()
	shadowReject := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": shadowURI},
		"position":     map[string]any{"line": 1, "character": 10},
		"newName":      "innerVal",
	})
	if shadowReject["error"] == nil || !strings.Contains(strings.ToLower(shadowReject["error"].(map[string]any)["message"].(string)), "shadow") {
		t.Fatalf("expected shadowing rejection, got %+v", shadowReject)
	}

	// 4. Call Hierarchy: prepareCallHierarchy + incomingCalls + outgoingCalls across files.
	prepCH := h.request("textDocument/prepareCallHierarchy", map[string]any{
		"textDocument": map[string]any{"uri": mathURI},
		"position":     map[string]any{"line": 3, "character": 17},
	})["result"].([]any)
	if len(prepCH) != 1 {
		t.Fatalf("expected 1 callHierarchy item for computeScore, got %+v", prepCH)
	}
	chItem := prepCH[0].(map[string]any)
	if chItem["name"] != "computeScore" {
		t.Fatalf("unexpected callHierarchy item name: %+v", chItem)
	}

	incoming := h.request("callHierarchy/incomingCalls", map[string]any{
		"item": chItem,
	})["result"].([]any)
	callerNames := map[string]bool{}
	for _, c := range incoming {
		from := c.(map[string]any)["from"].(map[string]any)
		callerNames[from["name"].(string)] = true
	}
	if !callerNames["runGame"] || !callerNames["bonus"] {
		t.Fatalf("expected incoming callers runGame and bonus (disk), got %+v", callerNames)
	}

	outgoing := h.request("callHierarchy/outgoingCalls", map[string]any{
		"item": chItem,
	})["result"].([]any)
	calleeNames := map[string]bool{}
	for _, c := range outgoing {
		to := c.(map[string]any)["to"].(map[string]any)
		calleeNames[to["name"].(string)] = true
	}
	if !calleeNames["leaf"] {
		t.Fatalf("expected outgoing callee leaf, got %+v", calleeNames)
	}
}

func TestStdioLspSemanticTokensDODInlayHintsAndReorderQuickFix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "ecs_dod.ts")
	src := strings.Join([]string{
		`@component`,
		`export class PackedPos {`,
		`  x: f64 = 0;`,
		`  y: f64 = 0;`,
		`  z: f64 = 0;`,
		`}`,
		``,
		`@component`,
		`export class PaddedStats {`,
		`  flag: u8 = 0;`,
		`  score: f64 = 0;`,
		`  tag: u8 = 0;`,
		`  entityId: u64 = 0;`,
		`}`,
		``,
		`@value`,
		`export class TransformPair {`,
		`  pos: Vec3f = vec3f(0, 0, 0);`,
		`  samples: FixedArray<f32, 4> = [0, 0, 0, 0];`,
		`  active: bool = false;`,
		`}`,
		``,
		`@abi`,
		`export class WireHeader {`,
		`  version: u16 = 1;`,
		`  readonly magic: u32 = 1;`,
		`}`,
		``,
		`@coroutine`,
		`export class AiCoro {`,
		`  step: u8 = 0;`,
		`  timer: f64 = 0;`,
		`}`,
		``,
		`@system`,
		`@stage(Stage.Update)`,
		`export function updateStats(q: Query<[Read<PackedPos>, Write<PaddedStats>]>): void {`,
		`  const k: f32 = 1;`,
		`  let acc: f32 = k;`,
		`  for (const [p, s] of q) {`,
		`    acc = acc + toF32(p.x);`,
		`    s.flag = toU8(acc);`,
		`  }`,
		`}`,
		``,
		`@gpu_kernel`,
		`export function noopKernel(): void {}`,
		``,
	}, "\n")
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	h := startRpcHarness(t)
	defer h.shutdownAndClose()

	initResp := h.request("initialize", map[string]any{"rootUri": toFileURI(dir)})
	caps := initResp["result"].(map[string]any)["capabilities"].(map[string]any)
	h.notify("initialized", map[string]any{})

	uri := toFileURI(srcPath)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": "typescript", "version": 1, "text": src},
	})
	_ = h.readMsg()

	// 1. Semantic tokens covering decorators, struct/class, function, property readonly/modification, local readonly/modification.
	semResp := h.request("textDocument/semanticTokens/full", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})
	rawToks := semResp["result"].(map[string]any)["data"].([]any)
	toks := decodeSemanticTokens(t, src, caps, rawToks)
	wantDecs := map[string]bool{
		"@component": false, "@value": false, "@abi": false,
		"@coroutine": false, "@system": false, "@stage": false, "@gpu_kernel": false,
	}
	foundReadonlyConst := false
	foundMutLet := false
	foundReadonlyProp := false
	foundMutProp := false
	foundStruct := false
	foundFn := false
	for _, tk := range toks {
		if tk.tokenType == "decorator" {
			if _, ok := wantDecs[tk.text]; ok {
				wantDecs[tk.text] = true
			}
		}
		if tk.text == "PackedPos" && tk.tokenType == "struct" && hasMod(tk, "declaration") {
			foundStruct = true
		}
		if tk.text == "updateStats" && tk.tokenType == "function" && hasMod(tk, "declaration") {
			foundFn = true
		}
		if tk.text == "k" && tk.tokenType == "variable" && hasMod(tk, "readonly") {
			foundReadonlyConst = true
		}
		if tk.text == "acc" && tk.tokenType == "variable" && hasMod(tk, "modification") {
			foundMutLet = true
		}
		if tk.text == "magic" && tk.tokenType == "property" && hasMod(tk, "readonly") {
			foundReadonlyProp = true
		}
		if tk.text == "flag" && tk.tokenType == "property" && hasMod(tk, "modification") {
			foundMutProp = true
		}
	}
	for dec, seen := range wantDecs {
		if !seen {
			t.Fatalf("missing semantic decorator token %s (total tokens=%d)", dec, len(toks))
		}
	}
	if !foundStruct || !foundFn || !foundReadonlyConst || !foundMutLet || !foundReadonlyProp || !foundMutProp {
		t.Fatalf("missing expected semantic tokens: struct=%v fn=%v constRO=%v letMut=%v propRO=%v propMut=%v",
			foundStruct, foundFn, foundReadonlyConst, foundMutLet, foundReadonlyProp, foundMutProp)
	}

	// 2. DOD Layout inlay hints on @component, @value, @abi, and @coroutine.
	hints := h.request("textDocument/inlayHint", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})["result"].([]any)
	hintByLine := map[int]string{}
	for _, hr := range hints {
		hm := hr.(map[string]any)
		pm := hm["position"].(map[string]any)
		hintByLine[int(pm["line"].(float64))] = hm["label"].(string)
	}
	wantPacked := "24 B | align 8 | padding 0 B | 2.6 rows/64B-cacheline | SoA 3 cols"
	if got := hintByLine[1]; got != wantPacked {
		t.Fatalf("PackedPos inlay hint mismatch:\ngot:  %q\nwant: %q\nall:  %+v", got, wantPacked, hintByLine)
	}
	wantPadded := "32 B | align 8 | padding 14 B | 2.0 rows/64B-cacheline | SoA 4 cols"
	if got := hintByLine[8]; got != wantPadded {
		t.Fatalf("PaddedStats inlay hint mismatch:\ngot:  %q\nwant: %q\nall:  %+v", got, wantPadded, hintByLine)
	}
	// TransformPair: Vec3f(12,4) + FixedArray<f32,4>(16,4) + bool(1,1) -> 29 aligned to 4 = 32 B, pad 3 B
	wantValue := "32 B | align 4 | padding 3 B | 2.0 rows/64B-cacheline"
	if got := hintByLine[16]; got != wantValue {
		t.Fatalf("TransformPair inlay hint mismatch:\ngot:  %q\nwant: %q", got, wantValue)
	}
	// WireHeader (@abi): u16(2,2) + u32(4,4) -> 8 B, align 4, pad 2 B
	if got := hintByLine[23]; got != "8 B | align 4 | padding 2 B | 8.0 rows/64B-cacheline" {
		t.Fatalf("WireHeader inlay hint mismatch: %q", got)
	}
	// AiCoro (@coroutine): u8(1,1) + f64(8,8) -> 16 B, align 8, pad 7 B
	if got := hintByLine[29]; got != "16 B | align 8 | padding 7 B | 4.0 rows/64B-cacheline" {
		t.Fatalf("AiCoro inlay hint mismatch: %q", got)
	}

	// 3. Field-reorder QuickFix only fires for PaddedStats (14 B > 8 B).
	filteredOut := h.request("textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range": map[string]any{
			"start": map[string]any{"line": 0, "character": 0},
			"end":   map[string]any{"line": 40, "character": 0},
		},
		"context": map[string]any{"only": []string{"refactor"}},
	})["result"].([]any)
	if len(filteredOut) != 0 {
		t.Fatalf("expected 0 actions when context.only=['refactor'], got %+v", filteredOut)
	}

	actions := h.request("textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range": map[string]any{
			"start": map[string]any{"line": 0, "character": 0},
			"end":   map[string]any{"line": 40, "character": 0},
		},
		"context": map[string]any{"only": []string{"quickfix"}},
	})["result"].([]any)
	if len(actions) != 1 {
		t.Fatalf("expected exactly 1 QuickFix (for PaddedStats 14 B > 8 B), got %+v", actions)
	}
	act := actions[0].(map[string]any)
	if act["kind"] != "quickfix" || !strings.Contains(act["title"].(string), "PaddedStats") || !strings.Contains(act["title"].(string), "14 B -> 6 B") {
		t.Fatalf("unexpected QuickFix metadata: %+v", act)
	}

	// Apply QuickFix edit and verify post-edit DOD inlay hint drops padding 14 B -> 6 B (32 B -> 24 B)!
	edits := act["edit"].(map[string]any)["changes"].(map[string]any)[uri].([]any)
	reorderedSrc := applyWorkspaceTextEdits(t, src, edits)
	h.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": 2},
		"contentChanges": []map[string]any{{"text": reorderedSrc}},
	})
	_ = h.readMsg()

	postHints := h.request("textDocument/inlayHint", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})["result"].([]any)
	postHintLine8 := ""
	for _, hr := range postHints {
		hm := hr.(map[string]any)
		if int(hm["position"].(map[string]any)["line"].(float64)) == 8 {
			postHintLine8 = hm["label"].(string)
		}
	}
	wantPost := "24 B | align 8 | padding 6 B | 2.6 rows/64B-cacheline | SoA 4 cols"
	if postHintLine8 != wantPost {
		t.Fatalf("post-QuickFix PaddedStats hint mismatch:\ngot:  %q\nwant: %q\nreordered:\n%s", postHintLine8, wantPost, reorderedSrc)
	}

	postActions := h.request("textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range": map[string]any{
			"start": map[string]any{"line": 0, "character": 0},
			"end":   map[string]any{"line": 40, "character": 0},
		},
	})["result"].([]any)
	if len(postActions) != 0 {
		t.Fatalf("expected 0 QuickFixes after reordering (6 B <= 8 B), got %+v", postActions)
	}
}

func TestStdioLspRfP4DodParityCommentsAndRenameCollisions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	depPath := filepath.Join(dir, "dep.ts")
	depSrc := "export const objKey: i32 = 1;\nexport const impProp: i32 = 2;\n"
	if err := os.WriteFile(depPath, []byte(depSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	dodPath := filepath.Join(dir, "dod_parity.ts")
	dodSrc := strings.Join([]string{
		`interface PairI { a: f32; b: u8; }`,
		`type LitBox = { x: i16; y: i32; };`,
		`@component`,
		`export class ParityComp {`,
		`  q: Quatf = vec4f(0, 0, 0, 1);`,
		`  rng: Pcg32 = pcg32(1);`,
		`  grid: FixedArray<FixedArray<f32, 2>, 2> = [[0, 0], [0, 0]];`,
		`  pi: PairI = { a: 0, b: 0 };`,
		`  lb: LitBox = { x: 0, y: 0 };`,
		`}`,
		`@component`,
		`export class CommentedPad {`,
		`  // section header`,
		``,
		`  // flag doc`,
		`  flag: u8 = 0; // flag inline`,
		`  big: f64 = 0; // big inline`,
		`  // tag doc`,
		`  tag: u8 = 0; // tag inline`,
		`  id: u64 = 0;`,
		`}`,
		``,
	}, "\n")
	if err := os.WriteFile(dodPath, []byte(dodSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	renPath := filepath.Join(dir, "ren_edge.ts")
	renSrc := strings.Join([]string{
		`import { impProp as impAlias } from "./dep";`,
		`export function collide(paramA: i32): i32 {`,
		`  const localB: i32 = paramA + 1;`,
		`  return localB;`,
		`}`,
		`export function okNames(val: i32): i32 {`,
		`  const o = { objKey: 1, mem: val };`,
		`  return val + o.objKey + impAlias;`,
		`}`,
		`export class Holder {`,
		`  memName: i32 = 0;`,
		`}`,
		`export function okMember(x: i32): i32 {`,
		`  const h = new Holder();`,
		`  return x + h.memName;`,
		`}`,
		``,
	}, "\n")
	if err := os.WriteFile(renPath, []byte(renSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	h := startRpcHarness(t)
	defer h.shutdownAndClose()
	_ = h.request("initialize", map[string]any{"rootUri": toFileURI(dir)})
	h.notify("initialized", map[string]any{})

	dodURI := toFileURI(dodPath)
	renURI := toFileURI(renPath)
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": dodURI, "languageId": "typescript", "version": 1, "text": dodSrc},
	})
	_ = h.readMsg()
	h.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": renURI, "languageId": "typescript", "version": 1, "text": renSrc},
	})
	_ = h.readMsg()

	// ParityComp: Quatf(16,4) + Pcg32(16,8) + FixedArray<FixedArray<f32,2>,2>(16,4) + PairI(8,4) + LitBox(8,4) = 64 B, align 8, pad 0 B
	hints := h.request("textDocument/inlayHint", map[string]any{
		"textDocument": map[string]any{"uri": dodURI},
	})["result"].([]any)
	foundParity := ""
	for _, hr := range hints {
		hm := hr.(map[string]any)
		if int(hm["position"].(map[string]any)["line"].(float64)) == 3 {
			foundParity = hm["label"].(string)
		}
	}
	wantParity := "64 B | align 8 | padding 0 B | 1.0 rows/64B-cacheline | SoA 5 cols"
	if foundParity != wantParity {
		t.Fatalf("ParityComp hint mismatch:\ngot:  %q\nwant: %q", foundParity, wantParity)
	}

	// QuickFix preserves leading & trailing comments and keeps blank-line-separated section header pinned.
	actions := h.request("textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": dodURI},
		"range": map[string]any{
			"start": map[string]any{"line": 10, "character": 0},
			"end":   map[string]any{"line": 22, "character": 0},
		},
		"context": map[string]any{"only": []string{"quickfix"}},
	})["result"].([]any)
	if len(actions) != 1 {
		t.Fatalf("expected 1 QuickFix for CommentedPad, got %+v", actions)
	}
	edits := actions[0].(map[string]any)["edit"].(map[string]any)["changes"].(map[string]any)[dodURI].([]any)
	updatedDod := applyWorkspaceTextEdits(t, dodSrc, edits)
	for _, want := range []string{
		"// section header\n\n  big: f64 = 0; // big inline",
		"  // flag doc\n  flag: u8 = 0; // flag inline",
		"  // tag doc\n  tag: u8 = 0; // tag inline",
	} {
		if !strings.Contains(updatedDod, want) {
			t.Fatalf("reordered CommentedPad lost/misplaced comment %q:\n%s", want, updatedDod)
		}
	}

	// Rename paramA -> localB MUST be rejected (body Block local collision).
	col1 := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": renURI},
		"position":     map[string]any{"line": 1, "character": 25},
		"newName":      "localB",
	})
	if col1["error"] == nil || !strings.Contains(strings.ToLower(col1["error"].(map[string]any)["message"].(string)), "already declared") {
		t.Fatalf("expected param->body-local collision rejection, got %+v", col1)
	}

	// Rename localB -> paramA MUST be rejected (enclosing function param collision).
	col2 := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": renURI},
		"position":     map[string]any{"line": 2, "character": 9},
		"newName":      "paramA",
	})
	if col2["error"] == nil || !strings.Contains(strings.ToLower(col2["error"].(map[string]any)["message"].(string)), "already declared") {
		t.Fatalf("expected body-local->param collision rejection, got %+v", col2)
	}

	// Rename val -> objKey (object literal key) and val -> impProp (import propertyName) MUST succeed!
	ok1 := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": renURI},
		"position":     map[string]any{"line": 5, "character": 25},
		"newName":      "objKey",
	})
	if ok1["error"] != nil {
		t.Fatalf("rename matching object literal key falsely rejected: %+v", ok1["error"])
	}
	ok2 := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": renURI},
		"position":     map[string]any{"line": 5, "character": 25},
		"newName":      "impProp",
	})
	if ok2["error"] != nil {
		t.Fatalf("rename matching import propertyName falsely rejected: %+v", ok2["error"])
	}
	ok3 := h.request("textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": renURI},
		"position":     map[string]any{"line": 12, "character": 25},
		"newName":      "memName",
	})
	if ok3["error"] != nil {
		t.Fatalf("rename matching member declaration falsely rejected: %+v", ok3["error"])
	}
}
