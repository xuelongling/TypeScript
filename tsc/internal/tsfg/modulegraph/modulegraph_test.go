// SPDX-License-Identifier: Apache-2.0
package modulegraph

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/typescript-go/internal/json"
)

func writeTestFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestCollectTransitiveAndIgnoresStringAndTemplateFakeImports(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "util/index.ts", `
export function inc(x: i32): i32 { return x + 1; }
`)
	writeTestFile(t, dir, "math.ts", `
import { inc } from "./util";
export const fake1: string = "import './does-not-exist'; export * from './nope.js';";
export const fake2: string = `+"`"+`
import { bogus } from "./missing-template";
export { x } from "./also-missing.mjs";
`+"`"+`;
// import "./commented-out";
/* export * from "./block-commented.js"; */
export function addOne(x: i32): i32 { return inc(x); }
`)
	rootFile := writeTestFile(t, dir, "main.ts", `
import { addOne } from "./math";
export { inc } from "./util";
import { externalIgnored } from "some-pkg";
export function run(): i32 { return addOne(41); }
`)

	resp := Collect(Request{ProjectRoot: dir, RootFile: rootFile})
	if resp.Status != "ok" {
		t.Fatalf("expected ok, got %+v", resp)
	}
	if resp.RootVirtualPath != "/src/main.ts" {
		t.Fatalf("rootVirtualPath = %q, want /src/main.ts", resp.RootVirtualPath)
	}
	wantOrder := []string{"/src/util/index.ts", "/src/math.ts", "/src/main.ts"}
	if !reflect.DeepEqual(resp.ImportOrder, wantOrder) {
		t.Fatalf("importOrder = %v, want %v", resp.ImportOrder, wantOrder)
	}
	if len(resp.Files) != 3 {
		t.Fatalf("expected 3 files, got %d", len(resp.Files))
	}
}

func TestCollectHandlesCyclesCleanly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := writeTestFile(t, dir, "a.ts", `import { b } from "./b"; export const a: i32 = 1;`)
	writeTestFile(t, dir, "b.ts", `import { a } from "./a"; export const b: i32 = 2;`)
	resp := Collect(Request{ProjectRoot: dir, RootFile: a})
	if resp.Status != "ok" || len(resp.Files) != 2 || len(resp.ImportOrder) != 2 {
		t.Fatalf("cyclic graph failed: %+v", resp)
	}
}

func TestCollectEnforcesSecurityAndSubsetRules(t *testing.T) {
	t.Parallel()

	t.Run("forbid_js_import", func(t *testing.T) {
		t.Parallel()
		for _, spec := range []string{"./bad.js", "./bad.mjs", "./bad.cjs", "./bad.jsx"} {
			dir := t.TempDir()
			root := writeTestFile(t, dir, "main.ts", `import { x } from "`+spec+`";`)
			resp := Collect(Request{ProjectRoot: dir, RootFile: root})
			if resp.Status != "error" || resp.Code != "r01-forbid-js-import" {
				t.Fatalf("spec %s: expected r01-forbid-js-import, got %+v", spec, resp)
			}
		}
	})

	t.Run("module_escape", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		writeTestFile(t, parent, "secret.ts", `export const s: i32 = 9;`)
		proj := filepath.Join(parent, "proj")
		root := writeTestFile(t, proj, "main.ts", `import { s } from "../secret";`)
		resp := Collect(Request{ProjectRoot: proj, RootFile: root})
		if resp.Status != "error" || resp.Code != "r05-module-escape" {
			t.Fatalf("expected r05-module-escape, got %+v", resp)
		}
	})

	t.Run("module_not_found", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		root := writeTestFile(t, dir, "main.ts", `import { missing } from "./nope";`)
		resp := Collect(Request{ProjectRoot: dir, RootFile: root})
		if resp.Status != "error" || resp.Code != "r05-module-not-found" {
			t.Fatalf("expected r05-module-not-found, got %+v", resp)
		}
	})
}

func TestRunV1StdioProtocol(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := writeTestFile(t, dir, "main.ts", `export const ok: i32 = 7;`)
	var in bytes.Buffer
	if err := json.NewLegacyEncoder(&in).Encode(Request{ProjectRoot: dir, RootFile: root}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RunV1(context.Background(), &in, &out); err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "ok" || resp.RootVirtualPath != "/src/main.ts" || len(resp.Files) != 1 {
		t.Fatalf("unexpected stdio response: %+v", resp)
	}

	var badOut bytes.Buffer
	if err := RunV1(context.Background(), strings.NewReader("{bad"), &badOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(badOut.String(), `"code":"r05-module-invalid-json"`) {
		t.Fatalf("expected invalid JSON error, got %s", badOut.String())
	}
}
