// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"errors"
	"testing"
)

func TestArrayGenericV8KnownPresenceFixed25f(t *testing.T) {
	const source = "function put(values:Array<i32>,n:i32):boolean {values[0]=n;return n>(0 as i32);}\n" +
		"export function fixed(n:i32):i32 {const x:i32|null=1 as i32;const a:Array<i32>=[1 as i32];if(x!==null && put(a,n)){return a[0]!;}return a[0]!;}\n"
	payload := genericArrayPublic25f(t, source)
	for _, item := range payload["functions"].([]any) {
		fn := item.(map[string]any)
		if fn["name"] != "fixed" {
			continue
		}
		body := fn["body"].([]any)
		comparison := body[2].(map[string]any)["condition"].(map[string]any)["left"].(map[string]any)
		left, right := comparison["left"].(map[string]any), comparison["right"].(map[string]any)
		if comparison["operator"] != "!==" || left["kind"] != "bindingReference" || left["type"] != "union<i32,null>" || left["flowType"] != "i32" || right["kind"] != "nullLiteral" || right["type"] != "null" || right["flowType"] != "null" {
			t.Fatalf("original singleton presence operands: %+v", comparison)
		}
		rangeValue := right["range"].(map[string]any)
		if rangeValue["start"] != float64(178) || rangeValue["end"] != float64(182) {
			t.Fatalf("original absence range: %+v", rangeValue)
		}
		return
	}
	t.Fatal("original fixed function missing")
}

func TestArrayGenericV8KnownPresenceOperands25f(t *testing.T) {
	for _, row := range []struct {
		name, declaration, left, right, operator, absence string
	}{
		{"direct-null", "i32|null", "(x)", "(null)", "!==", "null"},
		{"mirrored-null", "i32|null", "(null)", "(x)", "===", "null"},
		{"direct-undefined", "i32|undefined", "(x)", "(undefined)", "===", "undefined"},
		{"mirrored-undefined", "i32|undefined", "(undefined)", "(x)", "!==", "undefined"},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := "export function f():bool {const x:" + row.declaration + "=1 as i32;return " + row.left + row.operator + row.right + ";}\n"
			payload := genericArrayPublic25f(t, source)
			value := payload["functions"].([]any)[0].(map[string]any)["body"].([]any)[1].(map[string]any)["value"].(map[string]any)
			left, right := value["left"].(map[string]any), value["right"].(map[string]any)
			if value["operator"] != row.operator || left["kind"] != "parentheses" || right["kind"] != "parentheses" {
				t.Fatalf("original operand groups/order: %+v", value)
			}
			binding, absence := left["expression"].(map[string]any), right["expression"].(map[string]any)
			if row.left != "(x)" {
				binding, absence = absence, binding
			}
			if binding["kind"] != "bindingReference" || binding["type"] != "union<i32,"+row.absence+">" || binding["flowType"] != "i32" || absence["kind"] != row.absence+"Literal" || absence["type"] != row.absence || absence["flowType"] != row.absence {
				t.Fatalf("original declared/flow and literal identities: %+v", value)
			}
			for _, operand := range []map[string]any{left, right} {
				rangeValue := operand["range"].(map[string]any)
				text := source[int(rangeValue["start"].(float64)):int(rangeValue["end"].(float64))]
				if text != row.left && text != row.right {
					t.Fatalf("original parenthesis range: %q", text)
				}
			}
		})
	}
}

func TestArrayGenericV8KnownPresenceBoundaries25f(t *testing.T) {
	for _, row := range []struct{ name, source string }{
		{"nonnullable-binding", "export function f(x:i32):bool {return x!==null;}"},
		{"cast-expression", "export function f(x:i32|null):bool {return (x as i32)!==null;}"},
		{"shadow-undefined", "export function f(undefined:undefined):bool {const x:i32|undefined=1 as i32;return x!==undefined;}"},
		{"escaped-undefined", "export function f():bool {const x:i32|undefined=1 as i32;return x!==\\u0075ndefined;}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := genericArrayRequest25f(t, row.source)
			var out bytes.Buffer
			err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v8"}, bytes.NewReader(input), &out)
			var failure *arrayFactsFailure
			if !errors.As(err, &failure) || failure.Code != "r03-array-facts-capability" || failure.Detail != "logical member variant does not preserve its declared representation" || out.Len() != 0 {
				t.Fatalf("ordinary compatibility boundary changed: %v", err)
			}
		})
	}
	t.Run("numeric-equality", func(t *testing.T) {
		payload := genericArrayPublic25f(t, "export function f(x:i32):bool {return x===(1 as i32);}")
		value := payload["functions"].([]any)[0].(map[string]any)["body"].([]any)[0].(map[string]any)["value"].(map[string]any)
		right := value["right"].(map[string]any)["expression"].(map[string]any)
		if value["operator"] != "===" || right["kind"] != "as" || right["type"] != "i32" || right["flowType"] != "i32" {
			t.Fatalf("original numeric equality context: %+v", value)
		}
	})
}
