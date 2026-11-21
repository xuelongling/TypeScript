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

func arrayStringLengthRequest(t *testing.T, source string, profile arrayGenericProfile) []byte {
	t.Helper()
	path := "/src/" + profile.declarationsVersion + ".d.ts"
	r := arrayFactsRequest{Family: "tsfg.array-facts-request-candidate", Version: profile.version,
		Input: arrayFactsInput{SourceRoot: "/src", RootFile: "/src/main.ts", Config: arrayFactsConfig{Strict: true, NoEmit: true},
			Declarations: arrayFactsDeclarations{Version: profile.declarationsVersion, Paths: []string{path}},
			Files:        []arrayFactsInputFile{{Path: "/src/main.ts", Content: source, SHA256: arrayFactsSHA([]byte(source))}, {Path: path, Content: string(profile.declarations), SHA256: arrayFactsSHA(profile.declarations)}}}}
	raw, err := arrayFactsCanonical(r)
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

func TestArrayV9StringLength(t *testing.T) {
	const source = "export function parameter(s:string):f64 { return s.length; }\n" +
		"export function empty():f64 { return \"\".length; }\n" +
		"export function units():f64 { return \"\\uD800😀\".length; }\n" +
		"function echo(s:string):string { return s; }\n" +
		"export function once(s:string):f64 { return echo(s).length; }\n" +
		"class Named { length:f64=3; } export function nominal(n:Named):f64 { return n.length; }\n"
	input := arrayStringLengthRequest(t, source, arrayGenericV9)
	var out bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v9"}, bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	var packet arrayGenericPackage
	if err := json.Unmarshal(out.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	if packet.Version != 9 || packet.SchemaHash != "sha256:"+arrayFactsSHA(arrayGenericV9Schema) {
		t.Fatalf("v9 identity: %+v", packet)
	}
	builtin := packet.Payload.StringLength
	if builtin == nil || builtin.Kind != "property" || builtin.Name != "length" || builtin.OwnerType != "string" || builtin.OfficialType != "number" || builtin.ReadType != "f64" || !builtin.Readonly {
		t.Fatalf("actual builtin: %+v", builtin)
	}
	path := "/src/minimal-arrays-v9.d.ts"
	id, err := arrayFactsBindingID(path, builtin.NameRange)
	if err != nil {
		t.Fatal(err)
	}
	if builtin.ID != id || builtin.SourcePath != path {
		t.Fatal("original builtin identity")
	}
	dts := string(arrayGenericV9Declarations)
	if dts[builtin.NameRange.Start:builtin.NameRange.End] != "length" || dts[builtin.TypeRange.Start:builtin.TypeRange.End] != "number" {
		t.Fatal("builtin original ranges")
	}
	found := map[string]*arrayGenericExpression{}
	for _, fn := range packet.Payload.Functions {
		if len(fn.Body) == 1 && fn.Body[0].Value != nil {
			found[fn.Name] = fn.Body[0].Value
		}
	}
	for _, name := range []string{"parameter", "empty", "units", "once"} {
		value := found[name]
		if value == nil || value.Kind != "stringLength" || value.Type != "f64" || value.FlowType != "f64" || value.Property != builtin.ID || value.Receiver == nil || value.Receiver.FlowType != "string" {
			t.Fatalf("actual %s length: %+v", name, value)
		}
	}
	if found["once"].Receiver.Kind != "call" || found["once"].Receiver.Callee == "" {
		t.Fatal("original receiver call")
	}
	if found["empty"].Receiver.Kind != "stringLiteral" || found["empty"].Receiver.CodeUnits == nil || len(*found["empty"].Receiver.CodeUnits) != 0 {
		t.Fatal("empty literal")
	}
	units := *found["units"].Receiver.CodeUnits
	if len(units) != 3 || units[0] != 0xd800 || units[1] != 0xd83d || units[2] != 0xde00 {
		t.Fatalf("actual UTF16 units: %v", units)
	}
	if found["nominal"] == nil || found["nominal"].Kind != "fieldAccess" || found["nominal"].Property == builtin.ID {
		t.Fatal("nominal length kept separate")
	}
	if root := os.Getenv("TSFG_ARRAY_V9_CAPTURE_ROOT"); root != "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{"source.ts": []byte(source), "request.json": input, "package.json": out.Bytes()} {
			if err := os.WriteFile(filepath.Join(root, "string-length-"+name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("v8-original-diagnosis", func(t *testing.T) {
		raw := arrayStringLengthRequest(t, "export function f(s:string):f64 { return s.length; }", arrayGenericV8)
		var old bytes.Buffer
		err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v8"}, bytes.NewReader(raw), &old)
		var failed *arrayFactsFailure
		if !errors.As(err, &failed) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0].UpstreamCode != 2339 || old.Len() != 0 {
			t.Fatalf("original v8 diagnostic: %v", err)
		}
		diagnosis, _ := json.Marshal(failed.Diagnostics[0])
		t.Logf("original diagnosis: %s", diagnosis)
	})
	t.Run("v8-preserved", func(t *testing.T) {
		raw := arrayStringLengthRequest(t, "export function f(a:i32[],i:u32):i32 { return a[i]; }", arrayGenericV8)
		var old bytes.Buffer
		if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v8"}, bytes.NewReader(raw), &old); err != nil {
			t.Fatal(err)
		}
		var kept map[string]any
		if err := json.Unmarshal(old.Bytes(), &kept); err != nil {
			t.Fatal(err)
		}
		if kept["version"] != float64(8) || kept["schemaHash"] != "sha256:"+arrayFactsSHA(arrayGenericSchema) {
			t.Fatal("v8 identity changed")
		}
		if _, ok := kept["payload"].(map[string]any)["stringLength"]; ok {
			t.Fatal("v9 builtin appeared in v8")
		}
	})
	t.Run("mixed-profile-rejected", func(t *testing.T) {
		for _, row := range []struct {
			command string
			raw     []byte
		}{{"--array-facts-io-v8", input}, {"--array-facts-io-v9", arrayStringLengthRequest(t, "export function f():i32{return 1;}", arrayGenericV8)}} {
			var bad bytes.Buffer
			if err := runFrontendCommand(t.Context(), []string{row.command}, bytes.NewReader(row.raw), &bad); err == nil || bad.Len() != 0 {
				t.Fatal("mixed profile accepted")
			}
		}
	})
	t.Run("readonly-and-pinned-declaration", func(t *testing.T) {
		var bad bytes.Buffer
		raw := arrayStringLengthRequest(t, "export function f(s:string):f64 { s.length=1; return s.length; }", arrayGenericV9)
		err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v9"}, bytes.NewReader(raw), &bad)
		var failed *arrayFactsFailure
		if !errors.As(err, &failed) || len(failed.Diagnostics) == 0 || failed.Diagnostics[0].UpstreamCode != 2540 || bad.Len() != 0 {
			t.Fatalf("readonly String length: %v", err)
		}
		changed := arrayGenericV9
		changed.declarations = []byte(strings.Replace(string(changed.declarations), "readonly length: number", "length: number", 1))
		raw = arrayStringLengthRequest(t, "export function f(s:string):f64{return s.length;}", changed)
		bad.Reset()
		if err := runFrontendCommand(t.Context(), []string{"--array-facts-io-v9"}, bytes.NewReader(raw), &bad); err == nil || bad.Len() != 0 {
			t.Fatal("foreign String declaration accepted")
		}
	})
}
