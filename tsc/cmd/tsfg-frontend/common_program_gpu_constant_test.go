// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	tsjson "github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
)

// This is a new Source sample, not an edited GPU artifact or a replay of the
// older Source2/3 fixtures. The public API projects facts without running x+7.
func TestCommonProgramGpuConstant39(t *testing.T) {
	inputSource, err := os.ReadFile("testdata/common-program-v3/gpu-constant-kernel.ts")
	if err != nil {
		t.Fatal(err)
	}
	if arrayFactsSHA(arrayGenericDeclarations) != "0d30a2f626bb7455decf36f5a7a8d3308d4254100d2cb10e7c0d2353d28b141e" {
		t.Fatal("pinned declaration library changed")
	}
	text := string(inputSource)
	program := commonMethodProgram37q(t, text)
	file := program.GetSourceFile("/src/main.ts")
	check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
	t.Cleanup(release)
	rangeOf := func(node *ast.Node) span {
		return span{len(utf16.Encode([]rune(text[:scanner.SkipTrivia(text, node.Pos())]))), len(utf16.Encode([]rune(text[:node.End()])))}
	}
	identity := func(domain string, value interface{}) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		canonical := tsjson.Value(raw)
		if err := canonical.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(append([]byte(domain+"\x00"), canonical...))
		return "sha256:" + hex.EncodeToString(hash[:])
	}
	type functionOracle struct {
		Name           string `json:"name"`
		ID             string `json:"id"`
		Range          span   `json:"range"`
		NameRange      span   `json:"nameRange"`
		ParameterID    string `json:"parameterId"`
		ParameterRange span   `json:"parameterRange"`
		Return         span   `json:"return"`
		Expression     span   `json:"expression"`
		ParameterUse   span   `json:"parameterUse"`
		Literal        *span  `json:"literal"`
		Operator       string `json:"operator,omitempty"`
		LiteralToken   string `json:"literalToken,omitempty"`
	}
	oracles := []functionOracle{}
	if len(file.Statements.Nodes) != 2 || len(check.GetExportsOfModule(file.AsNode().Symbol())) != 2 {
		t.Fatal("two actual exported kernels required")
	}
	for index, name := range []string{"constantKernel", "otherKernel"} {
		node := file.Statements.Nodes[index]
		if node.Kind != ast.KindFunctionDeclaration || node.Name().Text() != name || node.ModifierFlags()&ast.ModifierFlagsExport == 0 {
			t.Fatal("original exported function differs", name)
		}
		parameters := node.AsFunctionDeclaration().Parameters.Nodes
		body := node.Body().AsBlock().Statements.Nodes
		if len(parameters) != 1 || len(body) != 1 || body[0].Kind != ast.KindReturnStatement {
			t.Fatal("original single parameter/return required", name)
		}
		parameter := parameters[0]
		if parameter.Name().Text() != "x" || parameter.Type() == nil || text[scanner.SkipTrivia(text, parameter.Type().Pos()):parameter.Type().End()] != "i32" || check.GetTypeFromTypeNode(parameter.Type()).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("official i32 parameter differs")
		}
		returned := body[0]
		expression := returned.AsReturnStatement().Expression
		use := expression
		var literal *span
		if name == "constantKernel" {
			if expression.Kind != ast.KindBinaryExpression || expression.AsBinaryExpression().OperatorToken.Kind != ast.KindPlusToken {
				t.Fatal("actual Source x+7 required")
			}
			binary := expression.AsBinaryExpression()
			if binary.Right.Kind != ast.KindNumericLiteral || binary.Right.Text() != "7" || check.GetTypeAtLocation(binary.Right).Flags()&checker.TypeFlagsNumberLike == 0 || check.GetTypeAtLocation(expression).Flags()&checker.TypeFlagsNumberLike == 0 {
				t.Fatal("official numeric literal 7 and addition result required")
			}
			use = binary.Left
			at := rangeOf(binary.Right)
			literal = &at
		}
		symbol := check.GetSymbolAtLocation(use)
		if use.Kind != ast.KindIdentifier || symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != parameter {
			t.Fatal("return/add operand must use the real x Symbol")
		}
		functionID := identity("tsfg.array-facts.function.v8", struct {
			SourcePath       string `json:"sourcePath"`
			DeclarationRange span   `json:"declarationRange"`
		}{"/src/main.ts", rangeOf(node)})
		parameterID := identity("tsfg.array-facts.binding.v1", struct {
			SourcePath string `json:"sourcePath"`
			NameRange  span   `json:"nameRange"`
		}{"/src/main.ts", rangeOf(parameter.Name())})
		original := functionOracle{Name: name, ID: functionID, Range: rangeOf(node), NameRange: rangeOf(node.Name()), ParameterID: parameterID, ParameterRange: rangeOf(parameter), Return: rangeOf(returned), Expression: rangeOf(expression), ParameterUse: rangeOf(use), Literal: literal}
		if literal != nil {
			original.Operator = "+"
			original.LiteralToken = expression.AsBinaryExpression().Right.Text()
		}
		oracles = append(oracles, original)
	}
	var request commonProgramRequest
	if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
		t.Fatal(err)
	}
	request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
	request.Input.HostImports = []commonProgramHostImport{}
	request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
	roots := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "constantKernel"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "otherKernel"}}
	request.Input.CompilationClosure = &closureConfiguration{Roots: append(append([]closureRoot{}, roots...), closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"}), RequiredRoots: roots}
	input, err := arrayFactsCanonical(request)
	if err != nil {
		t.Fatal(err)
	}
	input = append(input, '\n')
	oracle, err := json.Marshal(struct {
		SourceSHA256 string           `json:"sourceSha256"`
		SourceRange  span             `json:"sourceRange"`
		Functions    []functionOracle `json:"functions"`
	}{arrayFactsSHA(inputSource), span{0, len(utf16.Encode([]rune(text)))}, oracles})
	if err != nil {
		t.Fatal(err)
	}
	save := commonProgramCaptureWriter(t, os.Getenv("TSFG_COMMON_GPU_CONSTANT_ROOT"))
	save("source.ts", inputSource)
	save("request.json", input)
	save("official-oracle.json", append(oracle, '\n'))
	t.Log("independent official diagnostics/AST/Symbol/UTF16 literal oracle established")
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output); err != nil {
		save("failure-output.bin", output.Bytes())
		var failure *arrayFactsFailure
		if errors.As(err, &failure) {
			raw, encodeError := json.Marshal(failure)
			if encodeError != nil {
				t.Fatal(encodeError)
			}
			save("failure.json", append(raw, '\n'))
		}
		t.Fatal("actual public Common3 literal projection failed", err)
	}
	save("package.json", output.Bytes())
	var packet commonProgramPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	p := packet.Payload
	if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) || p.SourceRoot != "/src" || p.RootFile != "/src/main.ts" || p.PositionUnit != "utf16" || p.Config != request.Input.Config || p.Target != *request.Input.Target || len(p.Diagnostics) != 0 || len(p.Files) != 2 || len(p.Functions) != 2 || len(p.Globals) != 0 || len(p.Modules) != 1 || len(p.HostImports) != 0 || len(p.TypeAliases) != 0 {
		t.Fatal("complete original two-kernel Program/current identity differs")
	}
	var raw struct{ Payload json.RawMessage }
	if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
		t.Fatal("actual complete payload/domain differs", err)
	}
	for index, original := range request.Input.Files {
		actual := p.Files[index]
		if actual.Path != original.Path || actual.Content != original.Content || actual.SHA256 != original.SHA256 || actual.ByteLength != len(original.Content) || actual.UTF16Length != len(utf16.Encode([]rune(original.Content))) {
			t.Fatal("original Source/library bytes lost")
		}
	}
	module := p.Modules[0]
	if module.SourcePath != "/src/main.ts" || !module.External || len(module.Imports) != 0 || len(module.Exports) != 2 || len(module.Globals) != 0 || len(module.Initialization) != 0 || len(p.Closure.Roots) != 3 || len(p.Closure.RequiredRoots) != 2 {
		t.Fatal("whole module/root group differs")
	}
	for index, original := range oracles {
		var fn *arrayGenericFunction
		for i := range p.Functions {
			if p.Functions[i].ID == original.ID {
				fn = &p.Functions[i]
			}
		}
		if fn == nil || fn.Name != original.Name || fn.DeclarationRange != original.Range || fn.NameRange != original.NameRange || fn.ReturnType != "i32" || len(fn.Parameters) != 1 || fn.Parameters[0].ID != original.ParameterID || fn.Parameters[0].DeclaredType != "i32" || fn.Parameters[0].DeclarationRange != original.ParameterRange || len(fn.Body) != 1 || fn.Body[0].Kind != "return" || fn.Body[0].Range != original.Return || fn.Body[0].Value == nil {
			t.Fatal("original function/parameter/return facts differ", original.Name)
		}
		value := fn.Body[0].Value
		if value.Range != original.Expression || value.Type != "i32" || value.FlowType != "i32" {
			t.Fatal("original return expression range/type differs")
		}
		if original.Literal != nil {
			if value.Kind != "binary" || value.Operator != "+" || value.Left == nil || value.Right == nil || value.Left.Kind != "bindingReference" || value.Left.Binding != original.ParameterID || value.Left.Range != original.ParameterUse || value.Right.Kind != "numericLiteral" || value.Right.Range != *original.Literal || value.Right.Type != "i32" || value.Right.FlowType != "i32" || value.Right.Decimal != "7" || value.Right.Token != "7" {
				t.Fatal("literal 7 must survive actual Source projection, not an artifact mutation")
			}
		} else if value.Kind != "bindingReference" || value.Binding != original.ParameterID || value.Range != original.ParameterUse {
			t.Fatal("other original kernel return differs")
		}
		for _, root := range []commonProgramRoot{p.Closure.Roots[index], p.Closure.RequiredRoots[index]} {
			if root.Kind != "kernel" || root.Name != original.Name || root.SourcePath != "/src/main.ts" || root.Target != original.ID || root.Range != original.Range {
				t.Fatal("two real declared kernel roots required")
			}
		}
		exported := false
		for _, entry := range module.Exports {
			if entry.Kind == "function" && entry.Name == original.Name && entry.Target == original.ID && entry.TargetSourcePath == "/src/main.ts" && entry.DefinitionRange == original.Range {
				exported = true
			}
		}
		if !exported {
			t.Fatal("original official module export lost", original.Name)
		}
	}
	init := p.Closure.Roots[2]
	if init.Kind != "module-initialization" || init.Name != "$moduleInit" || init.SourcePath != "/src/main.ts" || init.Target != "/src/main.ts" || init.Range != (span{0, len(utf16.Encode([]rune(text)))}) {
		t.Fatal("complete original module-initialization root lost")
	}
	t.Log("complete actual Common3 literal packet retained; no Source/numerical/device execution", packet.PackageID)
}
