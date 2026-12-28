// SPDX-License-Identifier: Apache-2.0
// Workspace-wide NameTable-filtered disk scanning and UTF-16 position helpers for LSP refactors.
package lsp

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/ast"
	tsfghir "github.com/microsoft/typescript-go/internal/tsfg/hir"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

const (
	maxWorkspaceScanFiles     = 4096
	maxWorkspaceScanFileBytes = 16 * 1024 * 1024
)

func shouldSkipWorkspaceDir(name string) bool {
	switch name {
	case ".git", "node_modules", "dist", "build", ".tsfg", "zig-out", "zig-cache", "out":
		return true
	}
	return false
}

// collectWorkspaceFilesForIdent walks rootDir (bounded) and returns files whose cached AST NameTable
// mentions identName. Already-open documents are checked via the caller's openDocs slice.
func (w *Workspace) collectWorkspaceFilesForIdent(identName string, alreadyAdded map[string]bool, keyOf func(string) string) []schema.InputFile {
	if identName == "" {
		return nil
	}
	w.mu.RLock()
	rootDir := w.rootDir
	snap := w.overlayFS.Snapshot()
	w.mu.RUnlock()
	if rootDir == "" {
		return nil
	}

	var matched []schema.InputFile
	scanned := 0
	_ = filepath.WalkDir(rootDir, func(diskPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if diskPath != rootDir && shouldSkipWorkspaceDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if scanned >= maxWorkspaceScanFiles {
			return filepath.SkipAll
		}
		lowerName := strings.ToLower(d.Name())
		if !strings.HasSuffix(lowerName, ".ts") && !strings.HasSuffix(lowerName, ".tsx") {
			return nil
		}
		scanned++
		vpath := tsfghir.NormalizeVirtualPath(strings.ReplaceAll(diskPath, "\\", "/"))
		k := keyOf(vpath)
		if alreadyAdded[k] {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.Size() > maxWorkspaceScanFileBytes {
			return nil
		}
		content, hash, ok := snap.ReadFileWithHash(vpath)
		if !ok {
			raw, rErr := os.ReadFile(diskPath)
			if rErr != nil {
				return nil
			}
			content = strings.TrimPrefix(string(raw), "\uFEFF")
			hash = sha256.Sum256([]byte(content))
		}
		sf := w.parseCachedSourceFile(vpath, content, hash)
		if sf == nil {
			return nil
		}
		if _, mentions := sf.GetNameTable()[identName]; !mentions {
			return nil
		}
		alreadyAdded[k] = true
		matched = append(matched, schema.InputFile{
			Path:    vpath,
			Content: content,
			SHA256:  "sha256:" + hex.EncodeToString(hash[:]),
		})
		return nil
	})
	return matched
}

// lspPositionFromOffset converts a byte offset in sf.Text() into a 0-based UTF-16 Position.
func lspPositionFromOffset(sf *ast.SourceFile, off int) Position {
	if sf == nil || off <= 0 {
		return Position{}
	}
	text := sf.Text()
	if off > len(text) {
		off = len(text)
	}
	line := 0
	col := 0
	for i := 0; i < off; {
		b := text[i]
		if b == '\n' {
			line++
			col = 0
			i++
			continue
		}
		if b == '\r' {
			if i+1 < len(text) && text[i+1] == '\n' {
				if i+1 < off {
					i += 2
				} else {
					i++
				}
			} else {
				i++
			}
			line++
			col = 0
			continue
		}
		if b >= 0x80 {
			r, sz := utf8.DecodeRuneInString(text[i:])
			if r == '\u2028' || r == '\u2029' {
				line++
				col = 0
				i += sz
				continue
			}
			if r > 0xFFFF {
				col += 2
			} else {
				col++
			}
			i += sz
			continue
		}
		col++
		i++
	}
	return Position{Line: line, Character: col}
}

func lspRangeFromByteSpan(sf *ast.SourceFile, start, end int) Range {
	if end < start {
		end = start
	}
	return Range{
		Start: lspPositionFromOffset(sf, start),
		End:   lspPositionFromOffset(sf, end),
	}
}

func lspTokenStartOffset(sf *ast.SourceFile, n *ast.Node) int {
	if sf == nil || n == nil {
		return 0
	}
	text := sf.Text()
	pos := n.Pos()
	end := n.End()
	if pos < 0 {
		pos = 0
	}
	if end > len(text) {
		end = len(text)
	}
	for pos < end {
		ch := text[pos]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			pos++
			continue
		}
		if ch == '/' && pos+1 < end && text[pos+1] == '/' {
			pos += 2
			for pos < end && text[pos] != '\n' && text[pos] != '\r' {
				pos++
			}
			continue
		}
		if ch == '/' && pos+1 < end && text[pos+1] == '*' {
			pos += 2
			for pos+1 < end && !(text[pos] == '*' && text[pos+1] == '/') {
				pos++
			}
			if pos+1 < end {
				pos += 2
			} else {
				pos = end
			}
			continue
		}
		break
	}
	return pos
}

func lspUTF16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if sz <= 0 {
			break
		}
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
		i += sz
	}
	return n
}

func isVirtualNonEditablePath(p string) bool {
	return prelude.IsPath(p) || strings.HasPrefix(p, "/__tpkg__/")
}
