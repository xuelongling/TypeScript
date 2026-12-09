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
		"declare function no_alloc<F>(target: F, context?: unknown): void;",
		"declare function no_gc<F>(target: F, context?: unknown): void;",
		"declare function no_host_io<F>(target: F, context?: unknown): void;",
		"declare function must_use<F>(target: F, context?: unknown): void;",
		"declare function assertNever(value: never, message?: string): never;",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Source() missing expected declaration %q", want)
		}
	}
	if !IsPath(Path) || !IsPath("C:"+Path) || IsPath("/src/main.ts") {
		t.Fatalf("IsPath checks failed")
	}
}
