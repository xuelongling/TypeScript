// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	tsjson "github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
)

// This test only parses Source and publishes complete facts. It does not run
// the Source functions, lower HIR/Core, establish GPU legality or use a device.
func TestCommonProgramGpuVoidPair39(t *testing.T) {
	source, err := os.ReadFile("testdata/common-program-v3/gpu-void-pair.ts")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	program := commonMethodProgram37q(t, text)
	file := program.GetSourceFile("/src/main.ts")
	check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
	t.Cleanup(release)
	rangeOf := func(node *ast.Node) span {
		start := scanner.SkipTrivia(text, node.Pos())
		return span{len(utf16.Encode([]rune(text[:start]))), len(utf16.Encode([]rune(text[:node.End()])))}
	}
	identity := func(domain string, raw []byte) string {
		canonical := tsjson.Value(raw)
		if err := canonical.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(append([]byte(domain+"\x00"), canonical...))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	bindingID := func(node *ast.Node) string {
		raw, err := json.Marshal(struct {
			SourcePath string `json:"sourcePath"`
			NameRange  span   `json:"nameRange"`
		}{"/src/main.ts", rangeOf(node.Name())})
		if err != nil {
			t.Fatal(err)
		}
		return identity("tsfg.array-facts.binding.v1", raw)
	}
	statements := file.Statements.Nodes
	if len(statements) != 4 || statements[0].Kind != ast.KindVariableStatement || statements[1].Kind != ast.KindVariableStatement || statements[2].Kind != ast.KindFunctionDeclaration || statements[3].Kind != ast.KindFunctionDeclaration {
		t.Fatal("complete original inventory must be two globals and two exported functions")
	}
	globals := []*ast.Node{}
	globalIDs := []string{}
	for i, name := range []string{"leftTotal", "rightTotal"} {
		declarations := statements[i].AsVariableStatement().DeclarationList.AsVariableDeclarationList()
		if statements[i].AsVariableStatement().DeclarationList.Flags&ast.NodeFlagsLet == 0 || len(declarations.Declarations.Nodes) != 1 {
			t.Fatal("each original mutable global must remain one let declaration")
		}
		declaration := declarations.Declarations.Nodes[0]
		if declaration.Name().Text() != name || declaration.Type() == nil || declaration.Initializer() == nil || text[scanner.SkipTrivia(text, declaration.Type().Pos()):declaration.Type().End()] != "i32" || declaration.Initializer().Text() != "0" || check.GetTypeFromTypeNode(declaration.Type()).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("original i32 global annotation/zero initializer differs", name)
		}
		globals = append(globals, declaration)
		globalIDs = append(globalIDs, bindingID(declaration))
	}
	type functionOracle struct {
		Name             string `json:"name"`
		FunctionID       string `json:"functionId"`
		SourceRange      span   `json:"sourceRange"`
		NameRange        span   `json:"nameRange"`
		ReturnType       string `json:"returnType"`
		ReturnAnnotation span   `json:"returnAnnotation"`
		ParameterID      string `json:"parameterId"`
		ParameterRange   span   `json:"parameterRange"`
		ParameterName    span   `json:"parameterName"`
		GlobalID         string `json:"globalId"`
		Assignment       span   `json:"assignment"`
		AssignmentValue  span   `json:"assignmentValue"`
		Target           span   `json:"target"`
		Operand          span   `json:"operand"`
		Return           span   `json:"return"`
		ReturnExpression *span  `json:"returnExpression"`
	}
	oracles := []functionOracle{}
	oracleByName := map[string]functionOracle{}
	exports := check.GetExportsOfModule(file.AsNode().Symbol())
	if len(exports) != 2 {
		t.Fatal("official module must export exactly the two real Source functions")
	}
	for i, name := range []string{"sink", "right"} {
		function := statements[i+2]
		parameters := function.AsFunctionDeclaration().Parameters.Nodes
		body := function.Body().AsBlock().Statements.Nodes
		if function.Name().Text() != name || function.ModifierFlags()&ast.ModifierFlagsExport == 0 || len(parameters) != 1 || len(body) != 2 || body[0].Kind != ast.KindExpressionStatement || body[1].Kind != ast.KindReturnStatement {
			t.Fatal("original exported function/ordered straight-line body differs", name)
		}
		parameter := parameters[0]
		if parameter.Name().Text() != "x" || parameter.Type() == nil || text[scanner.SkipTrivia(text, parameter.Type().Pos()):parameter.Type().End()] != "i32" || check.GetTypeFromTypeNode(parameter.Type()).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("original parameter must have the real i32 annotation/type", name)
		}
		found := false
		for _, exported := range exports {
			if exported.Name == name && len(exported.Declarations) == 1 && exported.Declarations[0] == function {
				found = true
			}
		}
		if !found {
			t.Fatal("official export must resolve to the original function Symbol", name)
		}
		assignment := body[0].AsExpressionStatement().Expression
		if assignment.Kind != ast.KindBinaryExpression || assignment.AsBinaryExpression().OperatorToken.Kind != ast.KindPlusEqualsToken {
			t.Fatal("original arithmetic effect must remain compound addition", name)
		}
		binary := assignment.AsBinaryExpression()
		if check.GetSymbolAtLocation(binary.Left) != check.GetSymbolAtLocation(globals[i].Name()) || check.GetSymbolAtLocation(binary.Right) != check.GetSymbolAtLocation(parameter.Name()) || check.GetTypeAtLocation(binary.Left).Flags()&checker.TypeFlagsNumberLike == 0 || check.GetTypeAtLocation(binary.Right).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("original global and incoming parameter operands/types differ", name)
		}
		returnType, returnFlags := "void", checker.TypeFlagsVoid
		returned := body[1].AsReturnStatement().Expression
		var returnExpression *span
		if i == 0 {
			if returned != nil {
				t.Fatal("sink must retain its explicit bare return")
			}
		} else {
			returnType, returnFlags = "i32", checker.TypeFlagsNumberLike
			if returned == nil || returned.Kind != ast.KindIdentifier || check.GetSymbolAtLocation(returned) != check.GetSymbolAtLocation(globals[i].Name()) {
				t.Fatal("right must return its actual global read after the assignment")
			}
			valueRange := rangeOf(returned)
			returnExpression = &valueRange
		}
		if function.Type() == nil || text[scanner.SkipTrivia(text, function.Type().Pos()):function.Type().End()] != returnType || check.GetTypeFromTypeNode(function.Type()).Flags()&returnFlags == 0 {
			t.Fatal("official declared return annotation/type differs", name)
		}
		raw, err := json.Marshal(struct {
			SourcePath       string `json:"sourcePath"`
			DeclarationRange span   `json:"declarationRange"`
		}{"/src/main.ts", rangeOf(function)})
		if err != nil {
			t.Fatal(err)
		}
		original := functionOracle{
			Name: name, FunctionID: identity("tsfg.array-facts.function.v8", raw), SourceRange: rangeOf(function),
			NameRange: rangeOf(function.Name()), ReturnType: returnType, ReturnAnnotation: rangeOf(function.Type()),
			ParameterID: bindingID(parameter), ParameterRange: rangeOf(parameter), ParameterName: rangeOf(parameter.Name()),
			GlobalID: globalIDs[i], Assignment: rangeOf(body[0]), AssignmentValue: rangeOf(assignment),
			Target: rangeOf(binary.Left), Operand: rangeOf(binary.Right), Return: rangeOf(body[1]), ReturnExpression: returnExpression,
		}
		oracles = append(oracles, original)
		oracleByName[name] = original
	}

	// Roots are caller intent in the public input. Only the actual producer may
	// resolve them to FunctionIds/ranges; no output DTO is edited or re-tagged.
	var request commonProgramRequest
	if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
		t.Fatal(err)
	}
	request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
	request.Input.HostImports = []commonProgramHostImport{}
	request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
	roots := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "right"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "sink"}}
	request.Input.CompilationClosure = &closureConfiguration{Roots: append(append([]closureRoot{}, roots...), closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"}), RequiredRoots: roots}
	input, err := arrayFactsCanonical(request)
	if err != nil {
		t.Fatal(err)
	}
	input = append(input, '\n')
	if arrayFactsSHA(input) != "022710481dd95e9226b3c790e9cde5973e7f16b734d413983599116a09625652" {
		t.Fatal("frozen public request differs", arrayFactsSHA(input))
	}
	oracleBytes, err := json.Marshal(struct {
		SourceSHA256 string           `json:"sourceSha256"`
		SourceRange  span             `json:"sourceRange"`
		Functions    []functionOracle `json:"functions"`
	}{arrayFactsSHA(source), span{0, len(utf16.Encode([]rune(text)))}, oracles})
	if err != nil {
		t.Fatal(err)
	}
	save := func(name string, data []byte) {
		if root := os.Getenv("TSFG_GPU_VOID_CAPTURE_ROOT"); root != "" {
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(root, name)
			if old, err := os.ReadFile(output); err == nil {
				if !bytes.Equal(old, data) {
					t.Fatal("retained original capture differs", output)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			} else if err := os.WriteFile(output, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	save("source.ts", source)
	save("request.json", input)
	save("official-oracle.json", append(oracleBytes, '\n'))
	t.Logf("independent official diagnostics/type/Symbol/UTF16 oracle established; request SHA256 %s", arrayFactsSHA(input))
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output); err != nil {
		save("failure-output.bin", output.Bytes())
		var failure *arrayFactsFailure
		if errors.As(err, &failure) {
			data, encodeErr := json.Marshal(failure)
			if encodeErr != nil {
				t.Fatal(encodeErr)
			}
			save("failure.json", append(data, '\n'))
		}
		t.Fatal("real public facts producer failed", err)
	}
	save("package.json", output.Bytes())
	var packet commonProgramPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	p := packet.Payload
	if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) || p.SourceRoot != request.Input.SourceRoot || p.RootFile != request.Input.RootFile || p.PositionUnit != "utf16" || p.Config != request.Input.Config || p.Target != *request.Input.Target || len(p.Diagnostics) != 0 || len(p.Files) != 2 || len(p.Functions) != 2 || len(p.Globals) != 2 || len(p.Modules) != 1 || len(p.HostImports) != 0 || len(p.TypeAliases) != 0 {
		t.Fatal("complete original Program inventory or exact public identity differs")
	}
	var raw struct{ Payload json.RawMessage }
	if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
		t.Fatal("actual complete package payload/domain differs", err)
	}
	types := map[string]string{}
	for _, typ := range p.Types {
		types[typ.ID] = typ.Kind
	}
	if types["i32"] != "scalar" || types["void"] != "void" {
		t.Fatal("complete real type directory must retain i32 and void")
	}
	for i, original := range request.Input.Files {
		owned := p.Files[i]
		if owned.Path != original.Path || owned.Content != original.Content || owned.SHA256 != original.SHA256 || owned.ByteLength != len(original.Content) || owned.UTF16Length != len(utf16.Encode([]rune(original.Content))) {
			t.Fatal("the complete original Source or unchanged library was replaced", original.Path)
		}
	}
	module := p.Modules[0]
	if module.SourcePath != "/src/main.ts" || !module.External || len(module.Imports) != 0 || len(module.Exports) != 2 || !slices.Equal(module.Globals, globalIDs) || len(module.Initialization) != 2 || len(p.Closure.Roots) != 3 || len(p.Closure.RequiredRoots) != 2 {
		t.Fatal("complete source module, ordered globals/init or actual root group differs")
	}
	for i, original := range globals {
		global, initialization := p.Globals[i], module.Initialization[i]
		if global.SourcePath != "/src/main.ts" || global.BindingKind != "let" || global.Binding.ID != globalIDs[i] || global.Binding.Name != original.Name().Text() || global.Binding.DeclaredType != "i32" || !global.Binding.Writable || global.Binding.DeclarationRange != rangeOf(original) || global.Binding.NameRange != rangeOf(original.Name()) || initialization.Kind != "initialize" || initialization.Binding != globalIDs[i] || initialization.Range != rangeOf(original) || initialization.Initializer == nil || initialization.Initializer.Kind != "numericLiteral" || initialization.Initializer.Type != "i32" || initialization.Initializer.FlowType != "i32" || initialization.Initializer.Decimal != "0" || initialization.Initializer.Range != rangeOf(original.Initializer()) {
			t.Fatal("original global identity/anchors/ordered initialization differs")
		}
	}
	functions := map[string]arrayGenericFunction{}
	for _, fn := range p.Functions {
		functions[fn.Name] = fn
	}
	for _, original := range oracles {
		if !slices.ContainsFunc(module.Exports, func(exported commonProgramExport) bool {
			return exported.Name == original.Name && exported.Kind == "function" && exported.Target == original.FunctionID && exported.TargetSourcePath == "/src/main.ts" && exported.DefinitionRange == original.SourceRange
		}) {
			t.Fatal("source module export must join the original official function", original.Name)
		}
		fn := functions[original.Name]
		if fn.ID != original.FunctionID || fn.SourcePath != "/src/main.ts" || fn.DeclarationRange != original.SourceRange || fn.NameRange != original.NameRange || fn.ReturnType != original.ReturnType || fn.ReturnAnnotationRange == nil || *fn.ReturnAnnotationRange != original.ReturnAnnotation || len(fn.Parameters) != 1 || fn.Parameters[0].ID != original.ParameterID || fn.Parameters[0].DeclaredType != "i32" || fn.Parameters[0].DeclarationRange != original.ParameterRange || fn.Parameters[0].NameRange != original.ParameterName || len(fn.Body) != 2 {
			t.Fatal("original function/parameter/void-or-i32 signature differs", original.Name)
		}
		assignment, returned := fn.Body[0], fn.Body[1]
		value := assignment.Value
		if assignment.Kind != "expression" || assignment.Range != original.Assignment || value == nil || value.Kind != "bindingAssignment" || value.Operator != "+=" || value.Type != "i32" || value.FlowType != "i32" || value.Range != original.AssignmentValue || value.Target == nil || value.Target.Kind != "bindingTarget" || value.Target.Type != "i32" || value.Target.Binding != original.GlobalID || value.Target.Range != original.Target || value.Value == nil || value.Value.Kind != "bindingReference" || value.Value.Type != "i32" || value.Value.FlowType != "i32" || value.Value.Binding != original.ParameterID || value.Value.Range != original.Operand || returned.Kind != "return" || returned.Range != original.Return {
			t.Fatal("source compound assignment and original operand/order/anchors differ", original.Name)
		}
		if original.ReturnExpression == nil {
			if returned.Value != nil {
				t.Fatal("void return gained a fabricated output value")
			}
		} else if returned.Value == nil || returned.Value.Kind != "bindingReference" || returned.Value.Type != "i32" || returned.Value.FlowType != "i32" || returned.Value.Binding != original.GlobalID || returned.Value.Range != *original.ReturnExpression {
			t.Fatal("right must retain its second original global read at return")
		}
	}
	for i, name := range []string{"right", "sink"} {
		original := oracleByName[name]
		for _, root := range []commonProgramRoot{p.Closure.Roots[i], p.Closure.RequiredRoots[i]} {
			if root.Kind != "kernel" || root.Name != name || root.SourcePath != "/src/main.ts" || root.Target != original.FunctionID || root.Range != original.SourceRange {
				t.Fatal("producer must resolve the two requested roots to real official exports", name)
			}
		}
	}
	init := p.Closure.Roots[2]
	if init.Kind != "module-initialization" || init.Name != "$moduleInit" || init.SourcePath != "/src/main.ts" || init.Target != "/src/main.ts" || init.Range != (span{0, len(utf16.Encode([]rune(text)))}) {
		t.Fatal("real complete module-initialization root was lost")
	}
}
