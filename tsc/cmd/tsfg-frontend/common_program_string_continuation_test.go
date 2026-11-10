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
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/core"
	tsjson "github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/internal/tsoptions"
	"github.com/microsoft/typescript-go/internal/vfs/vfstest"
)

// Official compiler-data capture only: no Source, Core, VM or native evaluation.
func TestCommonProgramStringLineContinuation24m(t *testing.T) {
	root := os.Getenv("TSFG_COMMON_STRING_CONTINUATION_ROOT")
	for _, line := range []struct{ name, text string }{{"lf", "\n"}, {"crlf", "\r\n"}, {"cr", "\r"}, {"ls", "\u2028"}, {"ps", "\u2029"}} {
		for _, quote := range []struct{ name, text string }{{"double", "\""}, {"single", "'"}} {
			name := line.name + "-" + quote.name
			t.Run(name, func(t *testing.T) {
				token := quote.text + "A\\" + line.text + "B" + quote.text
				text := "// SPDX-License-Identifier: Apache-2.0\n// 😀 Preserve original UTF16 and continuation spelling.\nexport function concatValue(x: string): string {\n  return x + " + token + ";\n}\n\nexport function leftKernel(x: i32): i32 { return x; }\nexport function rightKernel(x: i32): i32 { return x; }\n"
				directory := ""
				if root != "" {
					directory = filepath.Join(root, name)
				}
				captureStringContinuation24m(t, []byte(text), token, "AB", directory)
			})
		}
	}
}

func captureStringContinuation24m(t *testing.T, inputSource []byte, literalToken, literalValue, directory string) {
	t.Helper()
	save := commonProgramCaptureWriter(t, directory)
	save("source.ts", inputSource)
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
		Name                string  `json:"name"`
		ID                  string  `json:"id"`
		SourcePath          string  `json:"sourcePath"`
		Range               span    `json:"range"`
		NameRange           span    `json:"nameRange"`
		ParameterID         string  `json:"parameterId"`
		ParameterRange      span    `json:"parameterRange"`
		ParameterName       span    `json:"parameterName"`
		ParameterAnnotation span    `json:"parameterAnnotation"`
		ReturnType          string  `json:"returnType"`
		ReturnAnnotation    span    `json:"returnAnnotation"`
		Return              span    `json:"return"`
		Expression          span    `json:"expression"`
		ParameterUse        span    `json:"parameterUse"`
		Operator            string  `json:"operator,omitempty"`
		OperatorRange       *span   `json:"operatorRange"`
		Literal             *span   `json:"literal"`
		LiteralToken        string  `json:"literalToken,omitempty"`
		LiteralCodeUnits    []int32 `json:"literalCodeUnits"`
	}
	oracles := []functionOracle{}
	exports := check.GetExportsOfModule(file.AsNode().Symbol())
	if len(file.Statements.Nodes) != 3 || len(exports) != 3 || len(inputSource) <= len(utf16.Encode([]rune(text))) {
		t.Fatal("complete three-function Source with a non-BMP UTF16 witness required")
	}
	for index, name := range []string{"concatValue", "leftKernel", "rightKernel"} {
		node := file.Statements.Nodes[index]
		if node.Kind != ast.KindFunctionDeclaration || node.Name().Text() != name || node.ModifierFlags()&ast.ModifierFlagsExport == 0 {
			t.Fatal("original exported function differs", name)
		}
		if !slices.ContainsFunc(exports, func(symbol *ast.Symbol) bool {
			return symbol.Name == name && len(symbol.Declarations) == 1 && symbol.Declarations[0] == node
		}) {
			t.Fatal("original official export Symbol differs", name)
		}
		parameters, body := node.AsFunctionDeclaration().Parameters.Nodes, node.Body().AsBlock().Statements.Nodes
		if len(parameters) != 1 || len(body) != 1 || body[0].Kind != ast.KindReturnStatement {
			t.Fatal("one original parameter and return required", name)
		}
		parameter := parameters[0]
		typeName, typeFlag := "i32", checker.TypeFlagsNumberLike
		if name == "concatValue" {
			typeName, typeFlag = "string", checker.TypeFlagsStringLike
		}
		if parameter.Name().Text() != "x" || parameter.Type() == nil || node.Type() == nil ||
			text[scanner.SkipTrivia(text, parameter.Type().Pos()):parameter.Type().End()] != typeName ||
			text[scanner.SkipTrivia(text, node.Type().Pos()):node.Type().End()] != typeName ||
			check.GetTypeFromTypeNode(parameter.Type()).Flags()&typeFlag == 0 || check.GetTypeFromTypeNode(node.Type()).Flags()&typeFlag == 0 {
			t.Fatal("official parameter/return annotation and type differ", name)
		}
		signatures := check.GetSignaturesOfType(check.GetTypeOfSymbol(check.GetSymbolAtLocation(node.Name())), checker.SignatureKindCall)
		if len(signatures) != 1 || signatures[0].Declaration() != node || check.GetReturnTypeOfSignature(signatures[0]).Flags()&typeFlag == 0 {
			t.Fatal("actual official signature must belong to the original declaration", name)
		}
		returned := body[0]
		expression := returned.AsReturnStatement().Expression
		use := expression
		var operator, literal *span
		units := []int32{}
		if name == "concatValue" {
			if expression.Kind != ast.KindBinaryExpression || expression.AsBinaryExpression().OperatorToken.Kind != ast.KindPlusToken ||
				check.GetTypeAtLocation(expression).Flags()&checker.TypeFlagsStringLike == 0 {
				t.Fatal("official String concatenation and result required")
			}
			binary := expression.AsBinaryExpression()
			if binary.Right.Kind != ast.KindStringLiteral || binary.Right.Text() != literalValue ||
				text[scanner.SkipTrivia(text, binary.Right.Pos()):binary.Right.End()] != literalToken ||
				check.GetTypeAtLocation(binary.Left).Flags()&checker.TypeFlagsStringLike == 0 ||
				check.GetTypeAtLocation(binary.Right).Flags()&checker.TypeFlagsStringLike == 0 {
				t.Fatal("two original String operands and the actual literal required")
			}
			use = binary.Left
			operatorAt, literalAt := rangeOf(binary.OperatorToken), rangeOf(binary.Right)
			operator, literal = &operatorAt, &literalAt
			for _, unit := range utf16.Encode([]rune(binary.Right.Text())) {
				units = append(units, int32(unit))
			}
		}
		symbol := check.GetSymbolAtLocation(use)
		if use.Kind != ast.KindIdentifier || symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != parameter {
			t.Fatal("original operand/return must use its own x Symbol", name)
		}
		if rangeOf(node).Start == scanner.SkipTrivia(text, node.Pos()) {
			t.Fatal("UTF16 anchors must not use raw UTF8 byte offsets", name)
		}
		functionID := identity("tsfg.array-facts.function.v8", struct {
			SourcePath       string `json:"sourcePath"`
			DeclarationRange span   `json:"declarationRange"`
		}{"/src/main.ts", rangeOf(node)})
		parameterID := identity("tsfg.array-facts.binding.v1", struct {
			SourcePath string `json:"sourcePath"`
			NameRange  span   `json:"nameRange"`
		}{"/src/main.ts", rangeOf(parameter.Name())})
		original := functionOracle{Name: name, ID: functionID, SourcePath: ast.GetSourceFileOfNode(node).FileName(), Range: rangeOf(node), NameRange: rangeOf(node.Name()),
			ParameterID: parameterID, ParameterRange: rangeOf(parameter), ParameterName: rangeOf(parameter.Name()), ParameterAnnotation: rangeOf(parameter.Type()),
			ReturnType: typeName, ReturnAnnotation: rangeOf(node.Type()), Return: rangeOf(returned), Expression: rangeOf(expression), ParameterUse: rangeOf(use),
			OperatorRange: operator, Literal: literal, LiteralCodeUnits: units}
		if literal != nil {
			original.Operator, original.LiteralToken = "+", text[scanner.SkipTrivia(text, expression.AsBinaryExpression().Right.Pos()):expression.AsBinaryExpression().Right.End()]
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
	kernels := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "leftKernel"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "rightKernel"}}
	roots := append([]closureRoot{{Kind: "application", SourcePath: "/src/main.ts", Name: "concatValue"}}, kernels...)
	roots = append(roots, closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"})
	request.Input.CompilationClosure = &closureConfiguration{Roots: roots, RequiredRoots: kernels}
	input, err := arrayFactsCanonical(request)
	if err != nil {
		t.Fatal(err)
	}
	input = append(input, '\n')
	oracle, err := json.Marshal(struct {
		SourceSHA256  string           `json:"sourceSha256"`
		SourceRange   span             `json:"sourceRange"`
		Functions     []functionOracle `json:"functions"`
		RootIntents   []closureRoot    `json:"rootIntents"`
		RequiredRoots []closureRoot    `json:"requiredRootIntents"`
	}{arrayFactsSHA(inputSource), span{0, len(utf16.Encode([]rune(text)))}, oracles, roots, kernels})
	if err != nil {
		t.Fatal(err)
	}
	save("request.json", input)
	save("official-oracle.json", append(oracle, '\n'))
	t.Log("independent official AST/type/Symbol/UTF16 oracle established before public projection")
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
		t.Fatal("actual public Common3 String projection failed", err)
	}
	save("package.json", output.Bytes())
	var packet commonProgramPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	p := packet.Payload
	if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash ||
		packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) ||
		p.SourceRoot != "/src" || p.RootFile != "/src/main.ts" || p.PositionUnit != "utf16" || p.Config != request.Input.Config || p.Target != *request.Input.Target ||
		len(p.Diagnostics) != 0 || len(p.Files) != 2 || len(p.Functions) != 3 || len(p.Globals) != 0 || len(p.Modules) != 1 || len(p.HostImports) != 0 || len(p.TypeAliases) != 0 {
		t.Fatal("complete original three-function Program/current request identity differs")
	}
	var raw struct{ Payload json.RawMessage }
	if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
		t.Fatal("actual complete payload/domain differs", err)
	}
	for index, original := range request.Input.Files {
		actual := p.Files[index]
		if actual.Path != original.Path || actual.Content != original.Content || actual.SHA256 != original.SHA256 || actual.ByteLength != len(original.Content) || actual.UTF16Length != len(utf16.Encode([]rune(original.Content))) {
			t.Fatal("complete Source/declaration bytes lost")
		}
	}
	module := p.Modules[0]
	if module.SourcePath != "/src/main.ts" || !module.External || len(module.Imports) != 0 || len(module.Exports) != 3 || len(module.Globals) != 0 || len(module.Initialization) != 0 ||
		len(p.Closure.Roots) != len(roots) || len(p.Closure.RequiredRoots) != len(kernels) {
		t.Fatal("whole original module and root group differ")
	}
	for _, original := range oracles {
		var fn *arrayGenericFunction
		for i := range p.Functions {
			if p.Functions[i].ID == original.ID {
				fn = &p.Functions[i]
			}
		}
		if fn == nil || fn.Name != original.Name || fn.SourcePath != "/src/main.ts" || fn.DeclarationRange != original.Range || fn.NameRange != original.NameRange ||
			fn.ReturnType != original.ReturnType || fn.ReturnAnnotationRange == nil || *fn.ReturnAnnotationRange != original.ReturnAnnotation ||
			len(fn.Parameters) != 1 || len(fn.Bindings) != 0 || fn.Parameters[0].ID != original.ParameterID || fn.Parameters[0].DeclaredType != original.ReturnType ||
			fn.Parameters[0].DeclarationRange != original.ParameterRange || fn.Parameters[0].NameRange != original.ParameterName ||
			fn.Parameters[0].AnnotationRange == nil || *fn.Parameters[0].AnnotationRange != original.ParameterAnnotation ||
			len(fn.Body) != 1 || fn.Body[0].Kind != "return" || fn.Body[0].Range != original.Return || fn.Body[0].Value == nil {
			t.Fatal("original function/signature/parameter/return facts differ", original.Name)
		}
		value := fn.Body[0].Value
		if value.Type != original.ReturnType || value.FlowType != original.ReturnType || value.Range != original.Expression {
			t.Fatal("original expression type/range differs", original.Name)
		}
		if original.Literal != nil {
			if value.Kind != "stringConcat" || value.Operator != original.Operator || value.OperatorRange == nil || *value.OperatorRange != *original.OperatorRange || value.Left == nil || value.Right == nil ||
				value.Left.Kind != "bindingReference" || value.Left.Binding != original.ParameterID || value.Left.Type != "string" || value.Left.FlowType != "string" || value.Left.Range != original.ParameterUse ||
				value.Right.Kind != "stringLiteral" || value.Right.Type != "string" || value.Right.FlowType != "string" || value.Right.Range != *original.Literal || value.Right.CodeUnits == nil || !slices.Equal(*value.Right.CodeUnits, original.LiteralCodeUnits) {
				t.Fatal("actual Source StringConcat/operands/literal/UTF16 relation differs")
			}
		} else if value.Kind != "bindingReference" || value.Binding != original.ParameterID || value.Range != original.ParameterUse {
			t.Fatal("original kernel return differs", original.Name)
		}
		if !slices.ContainsFunc(module.Exports, func(exported commonProgramExport) bool {
			return exported.Name == original.Name && exported.Kind == "function" && exported.Target == original.ID && exported.TargetSourcePath == "/src/main.ts" && exported.DefinitionRange == original.Range
		}) {
			t.Fatal("official original export lost", original.Name)
		}
	}
	for _, pair := range []struct {
		actual   []commonProgramRoot
		expected []closureRoot
	}{{p.Closure.Roots, roots}, {p.Closure.RequiredRoots, kernels}} {
		for index, expected := range pair.expected {
			actual := pair.actual[index]
			if actual.Kind != expected.Kind || actual.Name != expected.Name || actual.SourcePath != expected.SourcePath {
				t.Fatal("original root intention changed")
			}
			if expected.Kind == "module-initialization" {
				if actual.Target != "/src/main.ts" || actual.Range != (span{0, len(utf16.Encode([]rune(text)))}) {
					t.Fatal("whole module-initialization root lost")
				}
			} else {
				found := false
				for _, original := range oracles {
					if original.Name == expected.Name && actual.Target == original.ID && actual.Range == original.Range {
						found = true
					}
				}
				if !found {
					t.Fatal("root must join the real official original function", expected.Name)
				}
			}
		}
	}
	t.Log("complete actual Common3 StringConcat package retained; no Source/C++/VM/numerical/device execution", packet.PackageID)
}

func TestCommonProgramUnescapedLineBreak24m(t *testing.T) {
	root := os.Getenv("TSFG_COMMON_STRING_CONTINUATION_ROOT")
	for _, line := range []struct{ name, text string }{{"lf", "\n"}, {"cr", "\r"}} {
		for _, quote := range []struct{ name, text string }{{"double", "\""}, {"single", "'"}} {
			t.Run(line.name+"-"+quote.name, func(t *testing.T) {
				text := "// 😀 Original UTF16 diagnostic.\nexport function bad(): string { return " + quote.text + "A" + line.text + "B" + quote.text + "; }\n"
				directory := ""
				if root != "" {
					directory = filepath.Join(root, "unescaped-"+line.name+"-"+quote.name)
				}
				save := commonProgramCaptureWriter(t, directory)
				save("source.ts", []byte(text))
				files := map[string]string{"/src/main.ts": text, "/src/minimal-arrays-v8.d.ts": string(arrayGenericDeclarations)}
				program := compiler.NewProgram(compiler.ProgramOptions{Config: &tsoptions.ParsedCommandLine{ParsedConfig: &core.ParsedOptions{FileNames: []string{"/src/main.ts", "/src/minimal-arrays-v8.d.ts"}, CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, NoEmit: core.TSTrue, Strict: core.TSTrue, Target: core.ScriptTargetESNext}}}, Host: compiler.NewCompilerHost("/src", vfstest.FromMap(files, true), "/src", nil, nil), SingleThreaded: core.TSTrue})
				diagnostics := program.GetSyntacticDiagnostics(t.Context(), nil)
				rows := []map[string]interface{}{}
				found := false
				for _, diagnostic := range diagnostics {
					found = found || diagnostic.Code() == 1002
					rows = append(rows, map[string]interface{}{"upstreamCode": diagnostic.Code(), "utf8": []int{diagnostic.Pos(), diagnostic.End()}, "utf16": span{len(utf16.Encode([]rune(text[:diagnostic.Pos()]))), len(utf16.Encode([]rune(text[:diagnostic.End()])))}})
				}
				if !found {
					t.Fatal("official unterminated String diagnostic 1002 required", rows)
				}
				raw, err := json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				save("official-diagnostics.json", append(raw, '\n'))
				var request commonProgramRequest
				if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
					t.Fatal(err)
				}
				request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
				request.Input.HostImports = []commonProgramHostImport{}
				request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
				request.Input.CompilationClosure = &closureConfiguration{Roots: []closureRoot{{Kind: "application", SourcePath: "/src/main.ts", Name: "bad"}, {Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"}}, RequiredRoots: []closureRoot{}}
				input, err := arrayFactsCanonical(request)
				if err != nil {
					t.Fatal(err)
				}
				input = append(input, '\n')
				save("request.json", input)
				var output bytes.Buffer
				err = runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output)
				var failure *arrayFactsFailure
				if err == nil || !errors.As(err, &failure) || len(failure.Diagnostics) == 0 {
					t.Fatal("original public diagnostic rejection required", err)
				}
				raw, err = json.Marshal(failure)
				if err != nil {
					t.Fatal(err)
				}
				save("failure.json", append(raw, '\n'))
				save("output.bin", output.Bytes())
			})
		}
	}
}
