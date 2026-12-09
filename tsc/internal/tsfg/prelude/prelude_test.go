// SPDX-License-Identifier: Apache-2.0
package prelude

import (
	"strings"
	"testing"
)

func TestSourceAndPathHelpers(t *testing.T) {
	t.Parallel()
	src := Source()
	if src == "" || src != Dts {
		t.Fatalf("Source() must return non-empty Dts")
	}
	for _, want := range []string{
		"type i32 =",
		"type f64 =",
		"interface Span<T>",
		"interface ReadSpan<T>",
		"interface StringView",
		"declare function checked_i32_from_f64(",
		"declare function wrap_u8_from_i32(",
		"declare function reinterpret_u32_from_f32(",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Source() missing expected declaration %q", want)
		}
	}
	if !IsPath(Path) || !IsPath("C:"+Path) || IsPath("/src/main.ts") {
		t.Fatalf("IsPath checks failed")
	}
}
