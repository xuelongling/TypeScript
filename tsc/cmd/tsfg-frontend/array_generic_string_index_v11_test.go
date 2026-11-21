// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func arrayStringIndexCapture(t *testing.T, name string, data []byte) {
	t.Helper()
	if root := os.Getenv("TSFG_ARRAY_V11_CAPTURE_ROOT"); root != "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "string-index-"+name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestArrayV11StringIndex(t *testing.T) {
	const source = "export function zero(s:string):string|undefined {return s[0];}\n" +
		"export function negative(s:string):string|undefined {return s[-1.5];}\n" +
		"export function signedZero(s:string):string|undefined {return s[-0.0];}\n" +
		"export function empty():string|undefined {return \"\"[0];}\n" +
		"export function beyond(s:string):string|undefined {return s[100];}\n" +
		"export function high():string|undefined {return \"😀\"[0];}\n" +
		"export function low():string|undefined {return \"😀\"[1];}\n" +
		"export function lone():string|undefined {return \"\\uD800\"[0];}\n" +
		"export function dynamic(s:string,index:f64):string|undefined {return s[index];}\n" +
		"export function small(s:string,index:u32):string|undefined {return s[index];}\n" +
		"export function wide(s:string,index:i64):string|undefined {return s[index];}\n" +
		"export function float32(s:string,index:f32):string|undefined {return s[index];}\n" +
		"function receiver(s:string):string {return s;}\n" +
		"function indexArg(index:f64):f64 {return index;}\n" +
		"export function ordered(s:string,index:f64):string|undefined {return receiver(s)[indexArg(index)];}\n" +
		"export function trivia(s:string,index:u32):string|undefined {return s /* r */ [ /* i */ index /* end */ ];}\n" +
		"export function arrayRead(a:i32[],index:u32):i32 {return a[index];}\n" +
		"export function slice(s:string):string {return s.slice(1);}\n" +
		"export function length(s:string):f64 {return s.length;}\n" +
		"export function defaulted(s:string,index:f64):string {return s[index] ?? \"\";}\n" +
		"export function narrowed(s:string,index:f64|undefined):string|undefined {if(index!==undefined){return s[index];}return undefined;}\n"
	input := arrayStringLengthRequest(t, source, arrayGenericV11)
	arrayStringIndexCapture(t, "source.ts", []byte(source))
	arrayStringIndexCapture(t, "request.json", input)
	var out bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v11"}, bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	arrayStringIndexCapture(t, "package.json", out.Bytes())
	var packet arrayGenericPackage
	if err := json.Unmarshal(out.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	if packet.Version != 11 || packet.SchemaHash != "sha256:"+arrayFactsSHA(arrayGenericV11Schema) {
		t.Fatal("v11 exact profile identity")
	}
	builtin := packet.Payload.StringIndex
	if builtin == nil || builtin.Kind != "indexSignature" || builtin.Name != "index" || builtin.OwnerType != "string" || builtin.SourcePath != "/src/minimal-arrays-v11.d.ts" {
		t.Fatalf("actual String numeric index: %+v", builtin)
	}
	id, err := arrayFactsBindingID(builtin.SourcePath, builtin.NameRange)
	if err != nil || id != builtin.ID {
		t.Fatal("original index parameter identity")
	}
	dts := string(arrayGenericV11Declarations)
	if dts[builtin.NameRange.Start:builtin.NameRange.End] != "index" || dts[builtin.DeclarationRange.Start:builtin.DeclarationRange.End] != "readonly [index: number]: string | undefined;" {
		t.Fatalf("original index declaration anchors: %+v", builtin)
	}
	functions, values := map[string]arrayGenericFunction{}, map[string]*arrayGenericExpression{}
	for _, fn := range packet.Payload.Functions {
		functions[fn.Name] = fn
		if len(fn.Body) == 1 {
			values[fn.Name] = fn.Body[0].Value
		}
	}
	for _, name := range []string{"zero", "negative", "signedZero", "empty", "beyond", "high", "low", "lone", "dynamic", "small", "wide", "float32", "ordered", "trivia"} {
		value := values[name]
		if value == nil || value.Kind != "stringIndex" || value.Type != "union<string,undefined>" || value.FlowType != value.Type || value.Property != builtin.ID || value.Receiver == nil || value.Receiver.FlowType != "string" || value.Index == nil || value.NameRange != nil || value.Arguments != nil {
			t.Fatalf("actual %s bracket access: %+v", name, value)
		}
	}
	for name, kind := range map[string]string{"dynamic": "f64", "small": "u32", "wide": "i64", "float32": "f32", "trivia": "u32"} {
		index := values[name].Index
		if index.Kind != "bindingReference" || index.Type != kind || index.FlowType != kind {
			t.Fatalf("preserved %s scalar index: %+v", name, index)
		}
	}
	for name, bits := range map[string]string{"zero": "0000000000000000", "negative": "bff8000000000000", "signedZero": "8000000000000000", "low": "3ff0000000000000"} {
		index := values[name].Index
		if index.Type != "f64" || index.FlowType != "f64" || index.Bits != bits {
			t.Fatalf("exact contextual %s index: %+v", name, index)
		}
	}
	if units := values["empty"].Receiver.CodeUnits; units == nil || len(*units) != 0 {
		t.Fatal("empty original String literal")
	}
	for _, name := range []string{"high", "low"} {
		units := values[name].Receiver.CodeUnits
		if units == nil || len(*units) != 2 || (*units)[0] != 0xd83d || (*units)[1] != 0xde00 {
			t.Fatalf("original supplementary receiver: %+v", units)
		}
	}
	if units := values["lone"].Receiver.CodeUnits; units == nil || len(*units) != 1 || (*units)[0] != 0xd800 {
		t.Fatal("original lone surrogate receiver")
	}
	ordered := values["ordered"]
	if ordered.Receiver.Kind != "call" || ordered.Receiver.Callee != functions["receiver"].ID || ordered.Index.Kind != "call" || ordered.Index.Callee != functions["indexArg"].ID || ordered.Receiver.Range.End > ordered.Index.Range.Start {
		t.Fatal("receiver then index original call order")
	}
	units := utf16.Encode([]rune(source))
	trivia := values["trivia"]
	if string(utf16.Decode(units[trivia.Range.Start:trivia.Range.End])) != "s /* r */ [ /* i */ index /* end */ ]" || string(utf16.Decode(units[trivia.Index.Range.Start:trivia.Index.Range.End])) != "index" {
		t.Fatal("original bracket and index ranges with trivia")
	}
	if value := values["arrayRead"]; value.Kind != "checkedElementAccess" || value.Type != "i32" || value.Index.Type != "u32" || value.Property != "" {
		t.Fatal("original Array index contract changed")
	}
	if values["slice"].Kind != "stringSlice" || values["length"].Kind != "stringLength" {
		t.Fatal("Source10 String members lost")
	}
	defaulted := values["defaulted"]
	if defaulted.Kind != "binary" || defaulted.Operator != "??" || defaulted.Type != "string" || defaulted.Left.Kind != "stringIndex" || defaulted.Left.Type != "union<string,undefined>" || defaulted.Right.Kind != "stringLiteral" {
		t.Fatalf("original missing read then default: %+v", defaulted)
	}
	narrowed := (*functions["narrowed"].Body[0].Then)[0].Value
	if narrowed.Kind != "stringIndex" || narrowed.Index.Type != "union<f64,undefined>" || narrowed.Index.FlowType != "f64" {
		t.Fatalf("original narrowed numeric index: %+v", narrowed)
	}
}

func TestArrayV11StringIndexProfiles(t *testing.T) {
	t.Run("ReadSpan-preserved", func(t *testing.T) {
		const source = "export function spanRead(a:ReadSpan<i32>,index:u32):i32 {return a[index];}\n"
		input := arrayStringLengthRequest(t, source, arrayGenericV11)
		var out bytes.Buffer
		if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v11"}, bytes.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		var packet arrayGenericPackage
		if err := json.Unmarshal(out.Bytes(), &packet); err != nil {
			t.Fatal(err)
		}
		value := packet.Payload.Functions[0].Body[0].Value
		if len(packet.Payload.Functions) != 1 || value.Kind != "checkedElementAccess" || value.Type != "i32" || value.Index.Type != "u32" || value.Property != "" {
			t.Fatal("original ReadSpan index contract changed")
		}
		arrayStringIndexCapture(t, "span-control-source.ts", []byte(source))
		arrayStringIndexCapture(t, "span-control-request.json", input)
		arrayStringIndexCapture(t, "span-control-package.json", out.Bytes())
	})
	t.Run("v10-original-diagnostic", func(t *testing.T) {
		input := arrayStringLengthRequest(t, "export function f(s:string):string|undefined{return s[0];}", arrayGenericV10)
		var out bytes.Buffer
		err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, arrayGenericV10)
		var failed *arrayFactsFailure
		if !errors.As(err, &failed) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0].UpstreamCode != 7053 || out.Len() != 0 {
			t.Fatalf("original String bracket diagnosis: %v", err)
		}
		t.Logf("original v10 diagnosis: %+v", failed.Diagnostics[0])
	})
	t.Run("mixed-profile-rejected", func(t *testing.T) {
		for _, row := range []struct {
			command string
			profile arrayGenericProfile
		}{{"--array-facts-io-v11", arrayGenericV10}, {"--array-facts-io-v10", arrayGenericV11}} {
			input := arrayStringLengthRequest(t, "export function f():i32{return 1;}", row.profile)
			var out bytes.Buffer
			if err := runFrontendCommand(t.Context(), []string{row.command}, bytes.NewReader(input), &out); err == nil || out.Len() != 0 {
				t.Fatal("mixed Source profile accepted")
			}
		}
	})
	t.Run("readonly-declaration-required", func(t *testing.T) {
		profile := arrayGenericV11
		profile.declarations = []byte(strings.Replace(string(profile.declarations), "readonly [index:", "[index:", 1))
		input := arrayStringLengthRequest(t, "export function f(s:string):string|undefined{return s[0];}", profile)
		var out bytes.Buffer
		if err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, profile); err == nil || out.Len() != 0 {
			t.Fatal("changed readonly String index accepted")
		}
	})
	for _, row := range []struct {
		name, source string
		code         int32
	}{{"readonly-write", "export function f(s:string):string {s[0]=\"x\";return s;}", 2542}, {"bool", "export function f(s:string,i:bool):string|undefined{return s[i];}", 2538}, {"text", "export function f(s:string,i:string):string|undefined{return s[i];}", 7015}} {
		t.Run(row.name, func(t *testing.T) {
			input := arrayStringLengthRequest(t, row.source, arrayGenericV11)
			var out bytes.Buffer
			err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, arrayGenericV11)
			var failed *arrayFactsFailure
			if !errors.As(err, &failed) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0].UpstreamCode != row.code || out.Len() != 0 {
				t.Fatalf("original invalid index diagnosis: %v", err)
			}
		})
	}
	t.Run("tagged-index-rejected", func(t *testing.T) {
		input := arrayStringLengthRequest(t, "export function f(s:string,i:f64|u32):string|undefined {return s[i];}", arrayGenericV11)
		var out bytes.Buffer
		if err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, arrayGenericV11); err == nil || !strings.Contains(err.Error(), "one numeric scalar representation") || out.Len() != 0 {
			t.Fatalf("tagged index representation: %v", err)
		}
	})
}
