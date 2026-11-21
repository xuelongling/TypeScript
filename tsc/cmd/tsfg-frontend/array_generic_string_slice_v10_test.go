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
)

func arrayStringSliceCapture(t *testing.T, name string, data []byte) {
	t.Helper()
	if root := os.Getenv("TSFG_ARRAY_V10_CAPTURE_ROOT"); root != "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "string-slice-"+name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestArrayV10StringSlice(t *testing.T) {
	const source = "export function zero(s:string):string { return s.slice(); }\n" +
		"export function one(s:string):string { return s.slice(1); }\n" +
		"export function two(s:string):string { return s.slice(1,3); }\n" +
		"export function fraction(s:string):string { return s.slice(-2.75,4.5); }\n" +
		"export function explicitUndefined(s:string):string { return s.slice(undefined,undefined); }\n" +
		"export function missingStart(s:string,end:f64):string { return s.slice(undefined,end); }\n" +
		"export function dynamic(s:string,start:f64,end:f64):string { return s.slice(start,end); }\n" +
		"export function optional(s:string,start:f64|undefined,end:f64|undefined):string { return s.slice(start,end); }\n" +
		"export function unicode():string { return \"\\uD800😀Z\".slice(1,3); }\n" +
		"export function length(s:string):f64 { return s.length; }\n" +
		"function receiver(s:string):string { return s; }\n" +
		"function startArg(a:f64):f64 { return a; }\n" +
		"function endArg(b:f64):f64 { return b; }\n" +
		"export function ordered(s:string,a:f64,b:f64):string { return receiver(s).slice(startArg(a),endArg(b)); }\n" +
		"class Named { slice(start:f64,end:f64):string { return \"decoy\"; } }\n" +
		"export function nominal(n:Named):string { return n.slice(1,2); }\n" +
		"export function narrowed(s:string,x:f64|null):string {if(x!==null){return s.slice(x);}return s;}\n"
	input := arrayStringLengthRequest(t, source, arrayGenericV10)
	arrayStringSliceCapture(t, "source.ts", []byte(source))
	arrayStringSliceCapture(t, "request.json", input)
	var out bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v10"}, bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	arrayStringSliceCapture(t, "package.json", out.Bytes())
	var packet arrayGenericPackage
	if err := json.Unmarshal(out.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	if packet.Version != 10 || packet.SchemaHash != "sha256:"+arrayFactsSHA(arrayGenericV10Schema) {
		t.Fatal("v10 exact profile identity")
	}
	builtin := packet.Payload.StringSlice
	if builtin == nil || builtin.Kind != "method" || builtin.Name != "slice" || builtin.OwnerType != "string" || builtin.SourcePath != "/src/minimal-arrays-v10.d.ts" {
		t.Fatalf("actual String slice method: %+v", builtin)
	}
	id, err := arrayFactsBindingID(builtin.SourcePath, builtin.NameRange)
	if err != nil || id != builtin.ID {
		t.Fatal("actual method name identity")
	}
	dts := string(arrayGenericV10Declarations)
	if dts[builtin.NameRange.Start:builtin.NameRange.End] != "slice" || dts[builtin.DeclarationRange.Start:builtin.DeclarationRange.End] != "slice(start?: number, end?: number): string;" {
		t.Fatalf("actual method declaration anchors: %+v", builtin)
	}
	functions := map[string]arrayGenericFunction{}
	values := map[string]*arrayGenericExpression{}
	for _, fn := range packet.Payload.Functions {
		functions[fn.Name] = fn
		if len(fn.Body) == 1 {
			values[fn.Name] = fn.Body[0].Value
		}
	}
	for name, arity := range map[string]int{"zero": 0, "one": 1, "two": 2, "fraction": 2, "explicitUndefined": 2, "missingStart": 2, "dynamic": 2, "optional": 2, "unicode": 2, "ordered": 2} {
		value := values[name]
		if value == nil || value.Kind != "stringSlice" || value.Type != "string" || value.FlowType != "string" || value.Property != builtin.ID || value.Receiver == nil || value.Receiver.FlowType != "string" || value.NameRange == nil || value.Arguments == nil || len(*value.Arguments) != arity {
			t.Fatalf("actual %s slice: %+v", name, value)
		}
	}
	fraction := *values["fraction"].Arguments
	if fraction[0].Type != "f64" || fraction[0].FlowType != "f64" || fraction[0].Token != "-2.75" || fraction[0].Bits != "c006000000000000" || fraction[1].Type != "f64" || fraction[1].Bits != "4012000000000000" {
		t.Fatalf("exact f64 endpoints: %+v", fraction)
	}
	for _, endpoint := range *values["explicitUndefined"].Arguments {
		if endpoint.Kind != "undefinedLiteral" || endpoint.Type != "undefined" || endpoint.FlowType != "undefined" {
			t.Fatal("explicit undefined endpoint changed")
		}
	}
	missing := *values["missingStart"].Arguments
	if missing[0].Kind != "undefinedLiteral" || missing[1].Kind != "bindingReference" || missing[1].Type != "f64" {
		t.Fatal("omitted start and dynamic end changed")
	}
	for _, endpoint := range *values["optional"].Arguments {
		if endpoint.Kind != "bindingReference" || endpoint.Type != "union<f64,undefined>" || endpoint.FlowType != "union<f64,undefined>" {
			t.Fatalf("actual optional number endpoint: %+v", endpoint)
		}
	}
	units := values["unicode"].Receiver.CodeUnits
	if units == nil || len(*units) != 4 || (*units)[0] != 0xd800 || (*units)[1] != 0xd83d || (*units)[2] != 0xde00 || (*units)[3] != 'Z' {
		t.Fatalf("original UTF16 receiver: %v", units)
	}
	ordered := values["ordered"]
	if ordered.Receiver.Kind != "call" || ordered.Receiver.Callee != functions["receiver"].ID {
		t.Fatal("original receiver call missing")
	}
	for i, name := range []string{"startArg", "endArg"} {
		arg := (*ordered.Arguments)[i]
		if arg.Kind != "call" || arg.Callee != functions[name].ID || arg.Type != "f64" {
			t.Fatalf("original ordered endpoint %s: %+v", name, arg)
		}
	}
	if ordered.Receiver.Range.End > (*ordered.Arguments)[0].Range.Start || (*ordered.Arguments)[0].Range.End > (*ordered.Arguments)[1].Range.Start {
		t.Fatal("receiver/argument lexical evaluation order changed")
	}
	if values["nominal"] == nil || values["nominal"].Kind != "call" || values["nominal"].Callee == builtin.ID || values["nominal"].Property != "" {
		t.Fatal("ordinary nominal method must retain its call identity")
	}
	if values["length"] == nil || values["length"].Kind != "stringLength" || values["length"].Property != packet.Payload.StringLength.ID {
		t.Fatal("v9 String length lost in v10")
	}
	narrowed := (*functions["narrowed"].Body[0].Then)[0].Value
	if narrowed.Kind != "stringSlice" || narrowed.Arguments == nil || len(*narrowed.Arguments) != 1 || (*narrowed.Arguments)[0].Type != "union<f64,null>" || (*narrowed.Arguments)[0].FlowType != "f64" {
		t.Fatalf("actual narrowed endpoint: %+v", narrowed)
	}
}

func TestArrayV10StringSliceProfiles(t *testing.T) {
	for _, profile := range []arrayGenericProfile{arrayGenericV8, arrayGenericV9} {
		t.Run(profile.declarationsVersion, func(t *testing.T) {
			input := arrayStringLengthRequest(t, "export function f(s:string):string {return s.slice();}", profile)
			var out bytes.Buffer
			err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, profile)
			var failed *arrayFactsFailure
			if !errors.As(err, &failed) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0].UpstreamCode != 2339 || out.Len() != 0 {
				t.Fatalf("original profile String slice diagnosis: %v", err)
			}
			t.Logf("original profile diagnostic: %+v", failed.Diagnostics[0])
		})
	}
	t.Run("mixed-profile-rejected", func(t *testing.T) {
		for _, row := range []struct {
			command string
			profile arrayGenericProfile
		}{{"--array-facts-io-v10", arrayGenericV9}, {"--array-facts-io-v9", arrayGenericV10}} {
			input := arrayStringLengthRequest(t, "export function f():i32{return 1;}", row.profile)
			var out bytes.Buffer
			if err := runFrontendCommand(t.Context(), []string{row.command}, bytes.NewReader(input), &out); err == nil || out.Len() != 0 {
				t.Fatal("mixed Source profile accepted")
			}
		}
	})
	t.Run("optional-method-declaration-required", func(t *testing.T) {
		profile := arrayGenericV10
		profile.declarations = []byte(strings.Replace(string(profile.declarations), "slice(start?: number", "slice(start: number", 1))
		input := arrayStringLengthRequest(t, "export function f(s:string):string{return s.slice(1);}", profile)
		var out bytes.Buffer
		if err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, profile); err == nil || out.Len() != 0 {
			t.Fatal("changed original optional method accepted")
		}
	})
	for _, row := range []struct {
		name, arguments string
		code            int32
	}{{"arity", "1,2,3", 2554}, {"null", "null", 2345}, {"text", "\"1\"", 2345}} {
		t.Run(row.name, func(t *testing.T) {
			input := arrayStringLengthRequest(t, "export function f(s:string):string{return s.slice("+row.arguments+");}", arrayGenericV10)
			var out bytes.Buffer
			err := runArrayGenericProfile(t.Context(), bytes.NewReader(input), &out, arrayGenericV10)
			var failed *arrayFactsFailure
			if !errors.As(err, &failed) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0].UpstreamCode != row.code || out.Len() != 0 {
				t.Fatalf("original invalid method call diagnosis: %v", err)
			}
		})
	}
}
