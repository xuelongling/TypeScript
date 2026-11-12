// SPDX-License-Identifier: Apache-2.0
package main

import (
	"os"
	"testing"
)

func TestSystemQueryFactsPrototype38c(t *testing.T) {
	r := systemRequest38c(t)
	r.Target = &integerTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128", PointerBits: "64"}
	payload, e := projectSystemQueries(t.Context(), r)
	if e != nil {
		t.Fatal(e)
	}
	if len(payload.Systems) != 1 || len(payload.Systems[0].Parameters) != 2 || len(payload.Systems[0].Parameters[0].Query.Items) != 2 {
		t.Fatal("complete architecture access inventory differs")
	}
	raw, e := arrayFactsCanonical(payload)
	if e != nil {
		t.Fatal(e)
	}
	if path := os.Getenv("TSFG_QUERY38_PROTOTYPE"); path != "" {
		if e = os.WriteFile(path, append(raw, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("actual original Program query payload bytes=%d types=%d nodes=%d", len(raw)+1, len(payload.Types), len(payload.Nodes))
}

func TestSystemQueryExplicitDerivedConstructorAccess38c(t *testing.T) {
	r := systemRequest38c(t)
	r.Files[0].Content = "class Base {\n" +
		"  value: i32 = 0;\n" +
		"  protected constructor(seed: i32) { this.value = seed; }\n" +
		"}\n" +
		"class Derived extends Base {\n" +
		"  constructor(seed: i32) { super(seed); }\n" +
		"  make(seed: i32): Base { return new Base(seed); }\n" +
		"}\n" +
		"@component export class Destination { n: i32 = 0; }\n" +
		"@component export class Origin { n: i32 = 0; }\n" +
		"@system export function transfer(q: Query<[Write<Destination>, Read<Origin>]>): void {\n" +
		"  for (const [destination, origin] of q) { destination.n = origin.n; }\n}\n"

	packet, err, _ := systemScalarRun38g(t, r, "protected-super")
	if err != nil {
		t.Fatal(err)
	}
	types := make(map[string]arrayGenericType)
	for _, row := range packet.Payload.Types {
		types[row.Name] = row
	}
	for name, access := range map[string]string{"Base": "protected", "Derived": "public"} {
		row := types[name]
		if row.Construction == nil || row.Constructor == nil {
			t.Fatalf("%s has no explicit construction and body", name)
		}
		if row.Construction.Access != access || row.Constructor.Access != access {
			t.Fatalf("%s constructor metadata=%q body=%q, want %q", name, row.Construction.Access, row.Constructor.Access, access)
		}
	}
	derived := types["Derived"].Constructor
	if len(derived.Body) != 1 || derived.Body[0].Value == nil || derived.Body[0].Value.Kind != "superConstruct" ||
		derived.Body[0].Value.Callee != types["Base"].ID {
		t.Fatal("derived constructor must retain its original direct base invocation")
	}
}
