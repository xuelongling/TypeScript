// SPDX-License-Identifier: Apache-2.0
package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Raw LS/PS are official String values, independently distinct from the
// zero-code-unit LineContinuation cases in the companion capture test.
func TestCommonProgramRawStringSeparator24m(t *testing.T) {
	root := os.Getenv("TSFG_COMMON_STRING_CONTINUATION_ROOT")
	for _, separator := range []struct{ name, text string }{{"ls", "\u2028"}, {"ps", "\u2029"}} {
		for _, quote := range []struct{ name, text string }{{"double", "\""}, {"single", "'"}} {
			name := "raw-" + separator.name + "-" + quote.name
			t.Run(name, func(t *testing.T) {
				value := "A" + separator.text + "B"
				token := quote.text + value + quote.text
				text := "// SPDX-License-Identifier: Apache-2.0\n// 😀 Preserve original UTF16 and raw separator spelling.\nexport function concatValue(x: string): string {\n  return x + " + token + ";\n}\n\nexport function leftKernel(x: i32): i32 { return x; }\nexport function rightKernel(x: i32): i32 { return x; }\n"
				directory := ""
				if root != "" {
					directory = filepath.Join(root, name)
				}
				captureStringContinuation24m(t, []byte(text), token, value, directory)
			})
		}
	}
}
