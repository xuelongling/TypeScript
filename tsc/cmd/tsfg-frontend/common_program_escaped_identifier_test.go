// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func escapedIdentifierInput13b(t *testing.T, text, hostSource string) (commonProgramRequest, []byte) {
	t.Helper()
	var request commonProgramRequest
	if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
		t.Fatal(err)
	}
	request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
	request.Input.HostImports = []commonProgramHostImport{}
	if hostSource != "" {
		request.Input.Files = append(request.Input.Files, arrayFactsInputFile{Path: "/src/host.d.ts", Content: hostSource, SHA256: arrayFactsSHA([]byte(hostSource))})
		slices.SortFunc(request.Input.Files, func(a, b arrayFactsInputFile) int { return strings.Compare(a.Path, b.Path) })
		request.Input.HostImports = []commonProgramHostImport{{SourcePath: "/src/host.d.ts", Name: "record", CapabilityID: 31, ParameterTypes: []string{"i32"}, ReturnType: "i32"}}
	}
	request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
	kernels := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "leftKernel"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "rightKernel"}}
	roots := append([]closureRoot{{Kind: "application", SourcePath: "/src/main.ts", Name: "escapedValue"}}, kernels...)
	roots = append(roots, closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"})
	request.Input.CompilationClosure = &closureConfiguration{Roots: roots, RequiredRoots: kernels}
	input, err := arrayFactsCanonical(request)
	if err != nil {
		t.Fatal(err)
	}
	return request, append(input, '\n')
}

func escapedIdentifierProgram13b(t *testing.T, text, hostSource string) (*compiler.Program, []map[string]interface{}) {
	t.Helper()
	files := map[string]string{"/src/main.ts": text, "/src/minimal-arrays-v8.d.ts": string(arrayGenericDeclarations)}
	paths := []string{"/src/main.ts", "/src/minimal-arrays-v8.d.ts"}
	if hostSource != "" {
		files["/src/host.d.ts"] = hostSource
		paths = append(paths, "/src/host.d.ts")
		slices.Sort(paths)
	}
	program := compiler.NewProgram(compiler.ProgramOptions{Config: &tsoptions.ParsedCommandLine{ParsedConfig: &core.ParsedOptions{FileNames: paths, CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, NoEmit: core.TSTrue, Strict: core.TSTrue, Target: core.ScriptTargetESNext}}}, Host: compiler.NewCompilerHost("/src", vfstest.FromMap(files, true), "/src", nil, nil), SingleThreaded: core.TSTrue})
	rows := []map[string]interface{}{}
	for _, group := range []struct {
		name string
		rows []*ast.Diagnostic
	}{{"syntax", program.GetSyntacticDiagnostics(t.Context(), nil)}, {"semantic", program.GetSemanticDiagnostics(t.Context(), nil)}, {"program", program.GetProgramDiagnostics()}, {"global", program.GetGlobalDiagnostics(t.Context())}} {
		for _, d := range group.rows {
			row := map[string]interface{}{"group": group.name, "upstreamCode": int(d.Code()), "utf8Start": d.Pos(), "utf8End": d.End()}
			if d.File() != nil {
				row["file"] = d.File().FileName()
				row["range"] = span{d.File().GetPositionMap().UTF8ToUTF16(d.Pos()), d.File().GetPositionMap().UTF8ToUTF16(d.End())}
			}
			rows = append(rows, row)
		}
	}
	return program, rows
}

// Capture complete compiler facts. No generated function is invoked.
func TestCommonProgramEscapedIdentifiers13b(t *testing.T) {
	for _, sample := range []struct {
		name, parameter, annotation, prefix, cooked string
		units                                       []uint16
		expectDiagnostic                            bool
	}{
		{"fixed-four", `\u0078`, "i32", "", "x", []uint16{120}, false},
		{"alias-annotation", "x", `\u004Eum`, "type \\u004Eum = i32;\n", "x", []uint16{120}, false},
		{"nominal-alias", "x", `\u0041lias`, "@tsfgValue\nclass Delta { n: i32 = 0; }\ntype \\u0041lias = Delta;\n", "x", []uint16{120}, false},
		{"escaped-field", "x", "Delta", "@tsfgValue\nclass Delta { \\u006e: i32 = 0; }\n", "x", []uint16{120}, false},
		{"escaped-array", "x", `\u0041rray<i32>`, "", "x", []uint16{120}, false},
		{"braced-bmp", `\u{78}`, "i32", "", "x", []uint16{120}, false},
		{"fixed-continue", `x\u0030`, "i32", "", "x0", []uint16{120, 48}, false},
		{"braced-leading-zero", `\u{0000078}`, "i32", "", "x", []uint16{120}, false},
		{"braced-astral", `\u{10400}`, "i32", "", "𐐀", []uint16{0xd801, 0xdc00}, false},
		{"mixed-astral", `𐐀\u0078`, "i32", "", "𐐀x", []uint16{0xd801, 0xdc00, 120}, false},
		{"dollar-underscore", `\u0024\u005F`, "i32", "", "$_", []uint16{36, 95}, false},
		{"joiner-continue", `x\u200D`, "i32", "", "x‍", []uint16{120, 0x200d}, false},
		{"paired-surrogate", `\uD801\uDC00`, "i32", "", "𐐀", []uint16{0xd801, 0xdc00}, true},
		{"malformed-short", `\u00`, "i32", "", "", []uint16{}, true},
		{"invalid-start", `\u0030`, "i32", "", "", []uint16{}, true},
		// Separate13c Source control; it grants no13b Product capability credit.
		{"plain-scalar-alias13c", "x", "Num", "type Num = i32;\n", "x", []uint16{120}, false},
		{"function-label", "f", `(\u0078: i32) => i32`, "", "f", []uint16{102}, false},
		{"host-label", "x", "i32", "", "x", []uint16{120}, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			hostSource := ""
			if sample.name == "host-label" {
				hostSource = "// SPDX-License-Identifier: Apache-2.0\n// 😀 Ambient declaration only; no host call.\ndeclare function record(\\u0078: i32): i32;\n"
			}
			valueClass := sample.name == "nominal-alias" || sample.name == "escaped-field"
			unusedArray := sample.name == "escaped-array"
			unusedFunction := sample.name == "function-label"
			unused := unusedArray || unusedFunction
			fieldSpelling := "n"
			if sample.name == "escaped-field" {
				fieldSpelling = `\u006e`
			}
			resultAnnotation, receiver := sample.annotation, sample.parameter
			if valueClass {
				resultAnnotation, receiver = "i32", sample.parameter+"."+fieldSpelling
			}
			expressionSource := receiver + " + 7"
			if unused {
				resultAnnotation, expressionSource = "i32", "7"
			}
			text := `// SPDX-License-Identifier: Apache-2.0
// 😀 Original spelling and UTF16 are retained.
` + sample.prefix + fmt.Sprintf("export function escapedValue(%s: %s): %s { return %s; }\n", sample.parameter, sample.annotation, resultAnnotation, expressionSource) + `export function leftKernel(x: i32): i32 { return x; }
export function rightKernel(x: i32): i32 { return x; }
`
			if arrayFactsSHA(arrayGenericDeclarations) != "0d30a2f626bb7455decf36f5a7a8d3308d4254100d2cb10e7c0d2353d28b141e" {
				t.Fatal("pinned declaration library changed")
			}
			directory := os.Getenv("TSFG_COMMON_ESCAPED_IDENTIFIER_ROOT")
			if directory != "" {
				directory = filepath.Join(directory, sample.name)
			}
			save := commonProgramCaptureWriter(t, directory)
			encode := func(name string, value interface{}) {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				save(name, append(raw, '\n'))
			}
			save("source.ts", []byte(text))
			if hostSource != "" {
				save("host.d.ts", []byte(hostSource))
			}
			program, diagnostics := escapedIdentifierProgram13b(t, text, hostSource)
			encode("official-diagnostics.json", diagnostics)
			request, input := escapedIdentifierInput13b(t, text, hostSource)
			save("request.json", input)
			if len(diagnostics) > 0 {
				encode("official-oracle.json", map[string]interface{}{"sourceSha256": arrayFactsSHA([]byte(text)), "sourceRange": span{0, len(utf16.Encode([]rune(text)))}, "attemptedSpelling": sample.parameter, "diagnostics": diagnostics})
				if !sample.expectDiagnostic {
					t.Fatal("official valid Source unexpectedly diagnosed", diagnostics)
				}
				var output bytes.Buffer
				err := runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output)
				save("output.bin", output.Bytes())
				var failure *arrayFactsFailure
				if !errors.As(err, &failure) {
					t.Fatal("actual public diagnostic failure missing", err)
				}
				encode("failure.json", failure)
				save("failure-error.txt", []byte(err.Error()))
				if output.Len() != 0 || failure.Code != "r03-array-facts-syntax" || len(failure.Diagnostics) == 0 {
					t.Fatal("official invalid Source must retain its real public rejection", failure)
				}
				joined := false
				for _, actual := range failure.Diagnostics {
					for _, official := range diagnostics {
						if int(actual.UpstreamCode) == official["upstreamCode"] && actual.File == official["file"] && actual.Range == official["range"] {
							joined = true
						}
					}
				}
				if !joined {
					t.Fatal("public diagnostics do not join original official code/Source/UTF16", failure.Diagnostics)
				}
				encode("qualification.json", map[string]interface{}{"outcome": "OFFICIAL_DIAGNOSTIC_REJECTION", "spelling": sample.parameter, "code": failure.Code, "diagnostics": diagnostics, "executionAuthority": false})
				return
			}
			if sample.expectDiagnostic || sample.cooked == "" {
				t.Fatal("official invalid control unexpectedly admitted without diagnostics")
			}
			file := program.GetSourceFile("/src/main.ts")
			check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
			t.Cleanup(release)
			anchor := func(node *ast.Node) span {
				return span{len(utf16.Encode([]rune(text[:scanner.SkipTrivia(text, node.Pos())]))), len(utf16.Encode([]rune(text[:node.End()])))}
			}
			spelling := func(node *ast.Node) string { return text[scanner.SkipTrivia(text, node.Pos()):node.End()] }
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
			functionTypeID := identity("tsfg.program.function-type.v2", map[string]interface{}{"parameters": []string{"i32"}, "returnType": "i32"})
			var hostOracle *commonProgramHost
			var hostParameterOracle map[string]interface{}
			if hostSource != "" {
				hostFile := program.GetSourceFile("/src/host.d.ts")
				if len(hostFile.Statements.Nodes) != 1 {
					t.Fatal("original ambient declaration inventory differs")
				}
				decl := hostFile.Statements.Nodes[0]
				if decl.Kind != ast.KindFunctionDeclaration || decl.Body() != nil || decl.Name().Text() != "record" {
					t.Fatal("official ambient Counter declaration differs")
				}
				d := decl.AsFunctionDeclaration()
				if len(d.Parameters.Nodes) != 1 || d.Type == nil {
					t.Fatal("official ambient Counter signature shape differs")
				}
				parameter := d.Parameters.Nodes[0]
				symbol := check.GetSymbolAtLocation(decl.Name())
				parameterSymbol := check.GetSymbolAtLocation(parameter.Name())
				signature := check.GetSignatureFromDeclaration(decl)
				if symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != decl || parameter.Name().Text() != "x" || hostSource[scanner.SkipTrivia(hostSource, parameter.Name().Pos()):parameter.Name().End()] != `\u0078` || parameterSymbol == nil || len(parameterSymbol.Declarations) != 1 || parameterSymbol.Declarations[0] != parameter || signature == nil || signature.Declaration() != decl || len(signature.Parameters()) != 1 || signature.Parameters()[0] != parameterSymbol || check.GetTypeOfSymbol(parameterSymbol) != check.GetTypeFromTypeNode(parameter.Type()) || check.GetReturnTypeOfSignature(signature) != check.GetTypeFromTypeNode(d.Type) {
					t.Fatal("official ambient escaped parameter Symbol/signature differs")
				}
				rangeOf := func(n *ast.Node) span {
					return span{hostFile.GetPositionMap().UTF8ToUTF16(scanner.SkipTrivia(hostSource, n.Pos())), hostFile.GetPositionMap().UTF8ToUTF16(n.End())}
				}
				id := identity("tsfg.array-facts.binding.v1", map[string]interface{}{"sourcePath": "/src/host.d.ts", "nameRange": rangeOf(decl.Name())})
				signatureID := identity("tsfg.array-facts.signature.v8", map[string]interface{}{"sourcePath": "/src/host.d.ts", "declarationRange": rangeOf(decl)})
				hostOracle = &commonProgramHost{ID: id, SourcePath: "/src/host.d.ts", Name: "record", CapabilityID: 31, ParameterTypes: []string{"i32"}, ReturnType: "i32", DeclarationRange: rangeOf(decl), NameRange: rangeOf(decl.Name()), Signature: arrayGenericSignature{ID: signatureID, SourcePath: "/src/host.d.ts", DeclarationRange: rangeOf(decl), Parameters: []string{"i32"}, ReturnType: "i32"}}
				hostParameterOracle = map[string]interface{}{"sourcePath": "/src/host.d.ts", "sourceSha256": arrayFactsSHA([]byte(hostSource)), "sourceRange": span{0, len(utf16.Encode([]rune(hostSource)))}, "range": rangeOf(parameter), "nameRange": rangeOf(parameter.Name()), "rawName": `\u0078`, "cookedName": "x", "codeUnits": []uint16{120}, "typeRange": rangeOf(parameter.Type()), "returnTypeRange": rangeOf(d.Type), "calls": 0}
			}
			type functionOracle struct {
				Name               string  `json:"name"`
				ID                 string  `json:"id"`
				Range              span    `json:"range"`
				NameRange          span    `json:"nameRange"`
				ParameterID        string  `json:"parameterId"`
				ParameterRange     span    `json:"parameterRange"`
				ParameterNameRange span    `json:"parameterNameRange"`
				Return             span    `json:"return"`
				Expression         span    `json:"expression"`
				ParameterUse       *span   `json:"parameterUse"`
				RawDeclaration     string  `json:"rawDeclaration"`
				RawUse             *string `json:"rawUse"`
				CookedName         string  `json:"cookedName"`
				Literal            *span   `json:"literal"`
			}
			oracles := []functionOracle{}
			offset := 0
			classID, fieldID := "", ""
			var classNode, fieldNode *ast.Node
			classRows, fieldRows := []map[string]interface{}{}, []map[string]interface{}{}
			if valueClass {
				offset = 1
				classNode = file.Statements.Nodes[0]
				if classNode.Kind != ast.KindClassDeclaration || classNode.Name().Text() != "Delta" || len(classNode.AsClassDeclaration().Members.Nodes) != 1 {
					t.Fatal("official value class differs")
				}
				if classNode.Modifiers() == nil || len(classNode.Modifiers().Nodes) != 1 || classNode.Modifiers().Nodes[0].Kind != ast.KindDecorator {
					t.Fatal("official value marker missing")
				}
				marker := check.GetSymbolAtLocation(classNode.Modifiers().Nodes[0].AsDecorator().Expression)
				if marker == nil || marker.Name != "tsfgValue" || len(marker.Declarations) != 1 || ast.GetSourceFileOfNode(marker.Declarations[0]).FileName() != "/src/minimal-arrays-v8.d.ts" {
					t.Fatal("official value marker Symbol differs")
				}
				fieldNode = classNode.AsClassDeclaration().Members.Nodes[0]
				if fieldNode.Kind != ast.KindPropertyDeclaration || fieldNode.Name().Text() != "n" || spelling(fieldNode.Name()) != fieldSpelling || spelling(fieldNode.Type()) != "i32" || fieldNode.AsPropertyDeclaration().Initializer == nil || fieldNode.AsPropertyDeclaration().Initializer.Kind != ast.KindNumericLiteral || fieldNode.AsPropertyDeclaration().Initializer.Text() != "0" {
					t.Fatal("official initialized fixed field differs")
				}
				classID = "nominal:" + strings.TrimPrefix(identity("tsfg.array-facts.nominal.v8", map[string]interface{}{"sourcePath": "/src/main.ts", "declarationPath": []string{"Delta"}, "category": "value"}), "sha256:")
				fieldID = identity("tsfg.array-facts.field.v8", map[string]interface{}{"sourcePath": "/src/main.ts", "nameRange": anchor(fieldNode.Name())})
				classRows = append(classRows, map[string]interface{}{"id": classID, "name": "Delta", "kind": "value", "range": anchor(classNode), "nameRange": anchor(classNode.Name()), "fields": []interface{}{map[string]interface{}{"id": fieldID, "name": "n", "rawName": spelling(fieldNode.Name()), "range": anchor(fieldNode), "nameRange": anchor(fieldNode.Name()), "type": "i32", "initializer": anchor(fieldNode.AsPropertyDeclaration().Initializer), "initializerDecimal": "0"}}})
			}
			var alias *commonProgramTypeAlias
			var aliasSymbol *ast.Symbol
			aliasName, aliasType := "Num", "i32"
			if valueClass {
				aliasName, aliasType = "Alias", classID
			}
			if sample.name == "alias-annotation" || sample.name == "nominal-alias" || sample.name == "plain-scalar-alias13c" {
				node := file.Statements.Nodes[offset]
				offset++
				annotationSpelling := "i32"
				if valueClass {
					annotationSpelling = "Delta"
				}
				if node.Kind != ast.KindTypeAliasDeclaration || node.Name().Text() != aliasName || spelling(node.Name()) != sample.annotation || spelling(node.AsTypeAliasDeclaration().Type) != annotationSpelling {
					t.Fatal("official transparent alias spelling differs")
				}
				aliasSymbol = check.GetSymbolAtLocation(node.Name())
				if aliasSymbol == nil || len(aliasSymbol.Declarations) != 1 || aliasSymbol.Declarations[0] != node {
					t.Fatal("official alias declaration Symbol differs")
				}
				aliasID := identity("tsfg.array-facts.binding.v1", struct {
					SourcePath string `json:"sourcePath"`
					NameRange  span   `json:"nameRange"`
				}{"/src/main.ts", anchor(node.Name())})
				alias = &commonProgramTypeAlias{ID: aliasID, Name: aliasName, SourcePath: "/src/main.ts", DeclarationRange: anchor(node), NameRange: anchor(node.Name()), AnnotationRange: anchor(node.AsTypeAliasDeclaration().Type), Type: aliasType}
			}
			annotationRows := []map[string]interface{}{}
			if len(file.Statements.Nodes) != 3+offset || len(check.GetExportsOfModule(file.AsNode().Symbol())) != 3 {
				t.Fatal("three complete actual exported functions required")
			}
			for index, name := range []string{"escapedValue", "leftKernel", "rightKernel"} {
				node := file.Statements.Nodes[index+offset]
				if node.Kind != ast.KindFunctionDeclaration || node.Name().Text() != name || node.ModifierFlags()&ast.ModifierFlagsExport == 0 {
					t.Fatal("official function differs", name)
				}
				parameters, body := node.AsFunctionDeclaration().Parameters.Nodes, node.Body().AsBlock().Statements.Nodes
				if len(parameters) != 1 || len(body) != 1 || body[0].Kind != ast.KindReturnStatement {
					t.Fatal("single original parameter and return required")
				}
				parameter := parameters[0]
				annotation := "i32"
				if index == 0 {
					annotation = sample.annotation
				}
				returnedAnnotation := annotation
				if index == 0 {
					returnedAnnotation = resultAnnotation
				}
				cooked, units := "x", []uint16{120}
				if index == 0 {
					cooked, units = sample.cooked, sample.units
				}
				if parameter.Name().Text() != cooked || !slices.Equal(utf16.Encode([]rune(parameter.Name().Text())), units) || parameter.Type() == nil || spelling(parameter.Type()) != annotation || spelling(node.Type()) != returnedAnnotation || (!((valueClass || unused) && index == 0) && check.GetTypeFromTypeNode(parameter.Type()).Flags()&checker.TypeFlagsNumberLike == 0) {
					t.Fatal("official cooked x/i32 parameter differs")
				}
				if unusedArray && index == 0 {
					if parameter.Type().Kind != ast.KindTypeReference {
						t.Fatal("official Array type reference required")
					}
					ref := parameter.Type().AsTypeReferenceNode()
					symbol := check.GetSymbolAtLocation(ref.TypeName)
					if ref.TypeName.Text() != "Array" || spelling(ref.TypeName) != `\u0041rray` || symbol == nil || symbol.Name != "Array" || len(symbol.Declarations) != 1 || ast.GetSourceFileOfNode(symbol.Declarations[0]).FileName() != "/src/minimal-arrays-v8.d.ts" || ref.TypeArguments == nil || len(ref.TypeArguments.Nodes) != 1 || spelling(ref.TypeArguments.Nodes[0]) != "i32" {
						t.Fatal("official escaped builtin generic/type argument differs")
					}
					annotationRows = append(annotationRows, map[string]interface{}{"role": "parameter", "range": anchor(parameter.Type()), "nameRange": anchor(ref.TypeName), "raw": spelling(parameter.Type()), "rawName": spelling(ref.TypeName), "cookedName": "Array", "elementRange": anchor(ref.TypeArguments.Nodes[0]), "elementName": "i32", "builtinSource": "/src/minimal-arrays-v8.d.ts"})
				}
				if unusedFunction && index == 0 {
					annotationNode := parameter.Type()
					if annotationNode.Kind != ast.KindFunctionType {
						t.Fatal("official FunctionTypeNode required")
					}
					functionType := annotationNode.AsFunctionTypeNode()
					if len(functionType.Parameters.Nodes) != 1 || spelling(functionType.Type) != "i32" {
						t.Fatal("official function type signature differs")
					}
					label := functionType.Parameters.Nodes[0]
					labelSymbol := check.GetSymbolAtLocation(label.Name())
					signature := check.GetSignatureFromDeclaration(annotationNode)
					if label.Name().Text() != "x" || spelling(label.Name()) != `\u0078` || spelling(label.Type()) != "i32" || labelSymbol == nil || len(labelSymbol.Declarations) != 1 || labelSymbol.Declarations[0] != label || signature == nil || signature.Declaration() != annotationNode || len(signature.Parameters()) != 1 || signature.Parameters()[0] != labelSymbol || check.GetTypeOfSymbol(labelSymbol) != check.GetTypeFromTypeNode(label.Type()) || check.GetReturnTypeOfSignature(signature) != check.GetTypeFromTypeNode(functionType.Type) {
						t.Fatal("official escaped function label/Symbol/signature differs")
					}
					annotationRows = append(annotationRows, map[string]interface{}{"role": "parameter", "kind": "function", "range": anchor(annotationNode), "raw": spelling(annotationNode), "functionTypeId": functionTypeID, "labelRange": anchor(label), "labelNameRange": anchor(label.Name()), "labelRawName": spelling(label.Name()), "labelCookedName": "x", "labelCodeUnits": []uint16{120}, "labelTypeRange": anchor(label.Type()), "returnTypeRange": anchor(functionType.Type)})
				}
				if index == 0 && alias != nil {
					for _, occurrence := range []struct {
						role string
						node *ast.Node
					}{{"parameter", parameter.Type()}, {"return", node.Type()}} {
						if valueClass && occurrence.role == "return" {
							continue
						}
						if occurrence.node.Kind != ast.KindTypeReference || occurrence.node.AsTypeReferenceNode().TypeName.Text() != aliasName || check.GetSymbolAtLocation(occurrence.node.AsTypeReferenceNode().TypeName) != aliasSymbol {
							t.Fatal("official annotation alias Symbol differs")
						}
						annotationRows = append(annotationRows, map[string]interface{}{"role": occurrence.role, "range": anchor(occurrence.node), "raw": spelling(occurrence.node), "cookedName": aliasName, "aliasId": alias.ID})
					}
				}
				returned := body[0]
				expression := returned.AsReturnStatement().Expression
				use := expression
				var literal *span
				if index == 0 && unused {
					if expression.Kind != ast.KindNumericLiteral || expression.Text() != "7" || check.GetTypeAtLocation(expression).Flags()&checker.TypeFlagsNumberLike == 0 {
						t.Fatal("official unused-Array constant return differs")
					}
					r := anchor(expression)
					literal = &r
					use = nil
				} else if index == 0 {
					if expression.Kind != ast.KindBinaryExpression || expression.AsBinaryExpression().OperatorToken.Kind != ast.KindPlusToken {
						t.Fatal("actual x+7 expression required")
					}
					binary := expression.AsBinaryExpression()
					if binary.Right.Kind != ast.KindNumericLiteral || binary.Right.Text() != "7" || check.GetTypeAtLocation(binary.Right).Flags()&checker.TypeFlagsNumberLike == 0 || check.GetTypeAtLocation(expression).Flags()&checker.TypeFlagsNumberLike == 0 {
						t.Fatal("official literal 7/result type differs")
					}
					use = binary.Left
					if valueClass {
						if use.Kind != ast.KindPropertyAccessExpression || use.Name().Text() != "n" || spelling(use.Name()) != fieldSpelling {
							t.Fatal("official field access differs")
						}
						symbol := check.GetSymbolAtLocation(use.Name())
						if symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != fieldNode {
							t.Fatal("official field access Symbol differs")
						}
						fieldRows = append(fieldRows, map[string]interface{}{"range": anchor(use), "nameRange": anchor(use.Name()), "rawName": spelling(use.Name()), "cookedName": "n", "fieldId": fieldID})
						use = use.AsPropertyAccessExpression().Expression
					}
					r := anchor(binary.Right)
					literal = &r
				}
				rawName := "x"
				if index == 0 {
					rawName = sample.parameter
				}
				parameterSymbol := check.GetSymbolAtLocation(parameter.Name())
				if spelling(parameter.Name()) != rawName || parameterSymbol == nil || len(parameterSymbol.Declarations) != 1 || parameterSymbol.Declarations[0] != parameter {
					t.Fatal("official parameter declaration Symbol differs")
				}
				var parameterUse *span
				var rawUse *string
				if use != nil {
					symbol := check.GetSymbolAtLocation(use)
					if use.Kind != ast.KindIdentifier || use.Text() != cooked || !slices.Equal(utf16.Encode([]rune(use.Text())), units) || spelling(use) != rawName || symbol == nil || symbol != parameterSymbol || len(symbol.Declarations) != 1 || symbol.Declarations[0] != parameter {
						t.Fatal("raw spelling, cooked Text and original parameter Symbol must agree")
					}
					r := anchor(use)
					parameterUse = &r
					rawUse = &rawName
				}
				functionID := identity("tsfg.array-facts.function.v8", struct {
					SourcePath       string `json:"sourcePath"`
					DeclarationRange span   `json:"declarationRange"`
				}{"/src/main.ts", anchor(node)})
				parameterID := identity("tsfg.array-facts.binding.v1", struct {
					SourcePath string `json:"sourcePath"`
					NameRange  span   `json:"nameRange"`
				}{"/src/main.ts", anchor(parameter.Name())})
				oracles = append(oracles, functionOracle{name, functionID, anchor(node), anchor(node.Name()), parameterID, anchor(parameter), anchor(parameter.Name()), anchor(returned), anchor(expression), parameterUse, rawName, rawUse, cooked, literal})
			}
			oracle := map[string]interface{}{"sourceSha256": arrayFactsSHA([]byte(text)), "sourceRange": span{0, len(utf16.Encode([]rune(text)))}, "functions": oracles, "expectedCookedCodeUnits": sample.units, "diagnostics": diagnostics}
			if alias != nil {
				oracle["aliases"] = []interface{}{map[string]interface{}{"declaration": alias, "rawName": sample.annotation, "cookedName": aliasName}}
				oracle["annotations"] = annotationRows
			}
			if valueClass {
				oracle["classes"], oracle["fieldReads"] = classRows, fieldRows
			}
			if unusedArray {
				oracle["annotations"], oracle["unusedParameter"], oracle["expectedParameterType"] = annotationRows, true, "array<i32>"
			}
			if unusedFunction {
				oracle["annotations"], oracle["unusedParameter"], oracle["expectedParameterType"] = annotationRows, true, functionTypeID
			}
			if hostOracle != nil {
				oracle["hostDeclaration"], oracle["hostParameter"] = hostOracle, hostParameterOracle
			}
			encode("official-oracle.json", oracle)
			var output bytes.Buffer
			if err := runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output); err != nil {
				save("failure-output.bin", output.Bytes())
				var failure *arrayFactsFailure
				if errors.As(err, &failure) {
					encode("failure.json", failure)
				}
				t.Fatal("actual complete public Common3 projection failed", err)
			}
			save("package.json", output.Bytes())
			var packet commonProgramPackage
			if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
				t.Fatal(err)
			}
			p := packet.Payload
			aliasCount := 0
			if alias != nil {
				aliasCount = 1
			}
			fileCount, hostCount := 2, 0
			if hostOracle != nil {
				fileCount, hostCount = 3, 1
			}
			if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) || p.SourceRoot != "/src" || p.RootFile != "/src/main.ts" || p.PositionUnit != "utf16" || p.Config != request.Input.Config || p.Target != *request.Input.Target || len(p.Diagnostics) != 0 || len(p.Files) != fileCount || len(p.Functions) != 3 || len(p.Globals) != 0 || len(p.Modules) != 1 || len(p.HostImports) != hostCount || len(p.TypeAliases) != aliasCount {
				t.Fatal("complete original three-function Program/current identity differs")
			}
			if hostOracle != nil {
				a := p.HostImports[0]
				b := *hostOracle
				if a.ID != b.ID || a.SourcePath != b.SourcePath || a.Name != b.Name || a.CapabilityID != 31 || !slices.Equal(a.ParameterTypes, b.ParameterTypes) || a.ReturnType != "i32" || a.DeclarationRange != b.DeclarationRange || a.NameRange != b.NameRange || a.Signature.ID != b.Signature.ID || a.Signature.SourcePath != b.Signature.SourcePath || a.Signature.DeclarationRange != b.Signature.DeclarationRange || !slices.Equal(a.Signature.Parameters, b.Signature.Parameters) || a.Signature.ReturnType != "i32" {
					t.Fatal("original complete ambient Counter facts differ")
				}
			}
			if alias != nil && p.TypeAliases[0] != *alias {
				t.Fatal("complete alias ID/type/original UTF16 facts differ")
			}
			if valueClass {
				found := false
				for _, typ := range p.Types {
					if typ.ID == classID {
						if typ.Name != "Delta" || typ.Kind != "value" || typ.Fields == nil || len(*typ.Fields) != 1 || typ.DeclarationRange == nil || *typ.DeclarationRange != anchor(classNode) {
							t.Fatal("original complete value class differs")
						}
						f := (*typ.Fields)[0]
						r := anchor(fieldNode)
						if f.ID != fieldID || f.Name != "n" || f.Type != "i32" || f.Origin.Source != "/src/main.ts" || f.Origin.Start != r.Start || f.Origin.End != r.End || f.Initializer == nil || f.Initializer.Kind != "numericLiteral" || f.Initializer.Decimal != "0" {
							t.Fatal("original fixed field/init facts differ")
						}
						found = true
					}
				}
				if !found {
					t.Fatal("complete value type missing")
				}
			}
			if unusedFunction {
				found := false
				for _, typ := range p.Types {
					if typ.ID == functionTypeID {
						if typ.Kind != "function" || typ.Parameters == nil || !slices.Equal(*typ.Parameters, []string{"i32"}) || typ.ReturnType != "i32" {
							t.Fatal("original complete function type facts differ")
						}
						found = true
					}
				}
				if !found {
					t.Fatal("function type missing from complete Program")
				}
			}
			var raw struct{ Payload json.RawMessage }
			if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
				t.Fatal("actual complete canonical payload/domain differs", err)
			}
			for index, original := range request.Input.Files {
				actual := p.Files[index]
				if actual.Path != original.Path || actual.Content != original.Content || actual.SHA256 != original.SHA256 || actual.ByteLength != len(original.Content) || actual.UTF16Length != len(utf16.Encode([]rune(original.Content))) {
					t.Fatal("original Source/library bytes lost")
				}
			}
			module := p.Modules[0]
			if module.SourcePath != "/src/main.ts" || !module.External || len(module.Imports) != 0 || len(module.Exports) != 3 || len(module.Globals) != 0 || len(module.Initialization) != 0 || len(p.Closure.Roots) != 4 || len(p.Closure.RequiredRoots) != 2 {
				t.Fatal("whole module/root group differs")
			}
			for _, original := range oracles {
				var fn *arrayGenericFunction
				for i := range p.Functions {
					if p.Functions[i].ID == original.ID {
						fn = &p.Functions[i]
					}
				}
				parameterType := "i32"
				if valueClass && original.Name == "escapedValue" {
					parameterType = classID
				}
				if unusedArray && original.Name == "escapedValue" {
					parameterType = "array<i32>"
				}
				if unusedFunction && original.Name == "escapedValue" {
					parameterType = functionTypeID
				}
				if fn == nil || fn.Name != original.Name || fn.DeclarationRange != original.Range || fn.NameRange != original.NameRange || fn.ReturnType != "i32" || len(fn.Parameters) != 1 || fn.Parameters[0].ID != original.ParameterID || fn.Parameters[0].DeclaredType != parameterType || fn.Parameters[0].DeclarationRange != original.ParameterRange || len(fn.Body) != 1 || fn.Body[0].Kind != "return" || fn.Body[0].Range != original.Return || fn.Body[0].Value == nil {
					t.Fatal("original function/parameter/return facts differ", original.Name)
				}
				value := fn.Body[0].Value
				if value.Range != original.Expression || value.Type != "i32" || value.FlowType != "i32" {
					t.Fatal("original expression range/type differs")
				}
				if unused && original.Name == "escapedValue" {
					if original.ParameterUse != nil || value.Kind != "numericLiteral" || value.Decimal != "7" || value.Token != "7" || value.Range != *original.Literal {
						t.Fatal("original unused parameter and constant result differ")
					}
				} else {
					if original.Literal != nil {
						if value.Kind != "binary" || value.Operator != "+" || value.Left == nil || value.Right == nil || value.Right.Kind != "numericLiteral" || value.Right.Range != *original.Literal || value.Right.Type != "i32" || value.Right.FlowType != "i32" || value.Right.Decimal != "7" || value.Right.Token != "7" {
							t.Fatal("original literal 7 facts differ")
						}
						value = value.Left
						if valueClass {
							fieldRead := fieldRows[0]
							if value.Kind != "fieldAccess" || value.Property != fieldID || value.Range != fieldRead["range"] || value.NameRange == nil || *value.NameRange != fieldRead["nameRange"] || value.Receiver == nil {
								t.Fatal("original field access facts differ")
							}
							value = value.Receiver
						}
					}
					if original.ParameterUse == nil || value.Kind != "bindingReference" || value.Binding != original.ParameterID || value.Range != *original.ParameterUse {
						t.Fatal("original cooked x Symbol/range reference differs")
					}
				}
				found := false
				for _, exported := range module.Exports {
					if exported.Kind == "function" && exported.Name == original.Name && exported.Target == original.ID && exported.TargetSourcePath == "/src/main.ts" && exported.DefinitionRange == original.Range {
						found = true
					}
				}
				if !found {
					t.Fatal("original complete export lost")
				}
			}
			for index, original := range request.Input.CompilationClosure.Roots {
				actual := p.Closure.Roots[index]
				if actual.Kind != original.Kind || actual.Name != original.Name || actual.SourcePath != original.SourcePath {
					t.Fatal("original complete roots differ")
				}
				if original.Kind == "module-initialization" {
					if actual.Target != "/src/main.ts" || actual.Range != (span{0, len(utf16.Encode([]rune(text)))}) {
						t.Fatal("module root identity differs")
					}
				} else {
					found := false
					for _, fn := range oracles {
						if fn.Name == original.Name && actual.Target == fn.ID && actual.Range == fn.Range {
							found = true
						}
					}
					if !found {
						t.Fatal("function root identity differs")
					}
				}
			}
			for index, expected := range p.Closure.RequiredRoots {
				original := oracles[index+1]
				if expected.Kind != "kernel" || expected.Name != original.Name || expected.Target != original.ID || expected.Range != original.Range || expected.SourcePath != "/src/main.ts" {
					t.Fatal("required kernels differ")
				}
			}
			encode("qualification.json", map[string]interface{}{"outcome": "PACKET", "completeFunctions": 3, "officialCookedName": sample.cooked, "originalSpelling": sample.parameter, "packageId": packet.PackageID, "executionAuthority": false})
			t.Log("official AST/Symbol/raw spelling/UTF16 established before complete Common3 projection", packet.PackageID)
		})
	}
}
