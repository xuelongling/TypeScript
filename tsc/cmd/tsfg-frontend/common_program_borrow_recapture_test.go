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
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	tsjson "github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
)

func commonProgramCaptureWriter(t *testing.T, directory string) func(string, []byte) {
	return func(name string, data []byte) {
		t.Helper()
		if directory == "" {
			return
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		filename := filepath.Join(directory, name)
		file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if os.IsExist(err) {
			old, err := os.ReadFile(filename)
			if err != nil || !bytes.Equal(old, data) {
				t.Fatal("retained capture differs; original was not overwritten", filename, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		n, writeError := file.Write(data)
		closeError := file.Close()
		if writeError != nil || closeError != nil || n != len(data) {
			t.Fatal("capture write failed; partial original retained", filename, n, writeError, closeError)
		}
	}
}

// Only the existing public Common3 facts function is called. All nine Source
// programs are projection positives; Q11 acceptance/conflicts belong to the
// downstream compiler, not to this official parser/checker oracle.
func TestCommonProgramBorrowRecapture26(t *testing.T) {
	samples := []struct {
		name string
		sha  string
	}{
		{"valid", "133a1e04233a39737c873f32b5cc0af441469b8517774b9d1624f9411b85dd1f"},
		{"conflict", "be46b711c8c8e8a499ea32363987d67884991c0aa7c4d5f3d7501c0edab8d394"},
		{"last-use", "ce8c95dbc4c54768852e211561b57a95ab9498c683d62e2d50b108f4e8d8c8cf"},
		{"fresh-disjoint", "027ba10a9c06f57d370d534eaa32dc88b90c83777cbe6daa8f98c4d1953549e0"},
		{"owner-alias-conflict", "69c4a1f710a8375b4bbf669141b162ae3771563d5d61fc8372f9553f269b92de"},
		{"field-replacement", "20741d54337ae9bfb16916ee5acc79cbc6fdca4ae3624d7832b02282e663377c"},
		{"unreachable-resize", "46f529bce839a4553f017a74b6b05e83e93a1e5a24cb9312e208a247db3b3f5f"},
		{"exact-no-change", "89cde7adc0a327f87e6c8e2d62117d25ecb60ab2d91bc73f23d6c6d517063ec2"},
		{"value-snapshot", "082cdbea9cfbd279f2ea2e62a03ec6c9ddb08d791b400e66f6c6f8f303d019c1"},
	}
	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {
			original, err := os.ReadFile(filepath.Join("testdata", "common-program-v3", "borrow-recapture26", sample.name+".ts"))
			if err != nil {
				t.Fatal(err)
			}
			if arrayFactsSHA(original) != sample.sha || arrayFactsSHA(arrayGenericDeclarations) != "0d30a2f626bb7455decf36f5a7a8d3308d4254100d2cb10e7c0d2353d28b141e" {
				t.Fatal("original complete Source or original declaration library changed")
			}
			text := string(original)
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
			bindingID := func(node *ast.Node) string {
				return identity("tsfg.array-facts.binding.v1", struct {
					SourcePath string `json:"sourcePath"`
					NameRange  span   `json:"nameRange"`
				}{"/src/main.ts", rangeOf(node.Name())})
			}
			functionID := func(node *ast.Node) string {
				return identity("tsfg.array-facts.function.v8", struct {
					SourcePath       string `json:"sourcePath"`
					DeclarationRange span   `json:"declarationRange"`
				}{"/src/main.ts", rangeOf(node)})
			}
			symbolIs := func(node, declaration *ast.Node) bool {
				symbol := check.GetSymbolAtLocation(node)
				return symbol != nil && len(symbol.Declarations) == 1 && symbol.Declarations[0] == declaration
			}
			type memberOracle struct {
				Name          string `json:"name"`
				QualifiedName string `json:"qualifiedName"`
				ID            string `json:"id"`
				Range         span   `json:"range"`
				NameRange     span   `json:"nameRange"`
				Exported      bool   `json:"exported"`
			}
			members := []memberOracle{}
			functions := map[string]*ast.Node{}
			var walkFunctions func(*ast.Node)
			walkFunctions = func(node *ast.Node) {
				if node.Kind == ast.KindFunctionDeclaration {
					name := node.Name().Text()
					for owner := commonLexicalOwnerForOracle26i(node); owner != nil; owner = commonLexicalOwnerForOracle26i(owner) {
						name = owner.Name().Text() + "." + name
					}
					functions[name] = node
					members = append(members, memberOracle{node.Name().Text(), name, functionID(node), rangeOf(node), rangeOf(node.Name()), node.ModifierFlags()&ast.ModifierFlagsExport != 0})
				}
				node.ForEachChild(func(child *ast.Node) bool { walkFunctions(child); return false })
			}
			walkFunctions(file.AsNode())
			borrow := functions["borrowOrdinary"]
			if borrow == nil || len(members) != 12 {
				t.Fatal("original whole Program must retain all twelve ordinary/nested functions")
			}
			var holder *ast.Node
			for _, node := range file.Statements.Nodes {
				if node.Kind == ast.KindClassDeclaration && node.Name().Text() == "SpanHolder" {
					holder = node
				}
			}
			if holder == nil || len(holder.Members()) != 1 || holder.Members()[0].Kind != ast.KindConstructor {
				t.Fatal("original SpanHolder constructor missing")
			}
			constructor := holder.Members()[0]
			parameters := constructor.AsConstructorDeclaration().Parameters.Nodes
			if len(parameters) != 1 || parameters[0].Name().Text() != "span" || parameters[0].ModifierFlags()&ast.ModifierFlagsPublic == 0 {
				t.Fatal("original public span parameter-property missing")
			}
			spanParameter := parameters[0]
			holderSymbol := check.GetSymbolAtLocation(holder.Name())
			holderType := check.GetDeclaredTypeOfSymbol(holderSymbol)
			if holderType == nil || !holderType.IsClass() || check.GetPropertyOfType(holderType, "span") == nil {
				t.Fatal("original official class and field types missing")
			}
			holderKind := "reference"
			if holder.Modifiers() != nil {
				for _, modifier := range holder.Modifiers().Nodes {
					if modifier.Kind != ast.KindDecorator {
						continue
					}
					expression := modifier.AsDecorator().Expression
					symbol := check.GetSymbolAtLocation(expression)
					if expression.Kind != ast.KindIdentifier || expression.Text() != "tsfgValue" || symbol == nil || len(symbol.Declarations) != 1 || ast.GetSourceFileOfNode(symbol.Declarations[0]).FileName() != "/src/minimal-arrays-v8.d.ts" {
						t.Fatal("original standard value marker does not resolve to the pinned declaration")
					}
					holderKind = "value"
				}
			}
			if (sample.name == "value-snapshot") != (holderKind == "value") {
				t.Fatal("the original value/reference distinction changed")
			}
			nominalHash := identity("tsfg.array-facts.nominal.v8", struct {
				SourcePath      string   `json:"sourcePath"`
				DeclarationPath []string `json:"declarationPath"`
				Category        string   `json:"category"`
			}{"/src/main.ts", []string{"SpanHolder"}, holderKind})
			holderID := "nominal:" + strings.TrimPrefix(nominalHash, "sha256:")
			fieldID := identity("tsfg.array-facts.field.v8", struct {
				SourcePath string `json:"sourcePath"`
				NameRange  span   `json:"nameRange"`
			}{"/src/main.ts", rangeOf(spanParameter.Name())})
			type localOracle struct {
				Name      string `json:"name"`
				Binding   string `json:"binding"`
				Type      string `json:"type"`
				Range     span   `json:"range"`
				NameRange span   `json:"nameRange"`
			}
			locals := []localOracle{}
			declarations := map[string]*ast.Node{}
			var outer *ast.Node
			mutationNodes := []*ast.Node{}
			conditions := []span{}
			var walkBorrow func(*ast.Node)
			walkBorrow = func(node *ast.Node) {
				if node.Kind == ast.KindVariableDeclaration {
					name := node.Name().Text()
					annotation := node.AsVariableDeclaration().Type
					if annotation == nil {
						t.Fatal("original local annotation missing", name)
					}
					typ := text[scanner.SkipTrivia(text, annotation.Pos()):annotation.End()]
					switch typ {
					case "i32[]":
						typ = "array<i32>"
					case "SpanHolder":
						typ = holderID
					case "SpanHolder[]":
						typ = "array<" + holderID + ">"
					case "i32":
					default:
						t.Fatal("unexpected original local type", typ)
					}
					declarations[name] = node
					locals = append(locals, localOracle{name, bindingID(node), typ, rangeOf(node), rangeOf(node.Name())})
				}
				if node.Kind == ast.KindElementAccessExpression {
					receiver := node.AsElementAccessExpression().Expression
					if receiver.Kind == ast.KindPropertyAccessExpression && receiver.Name().Text() == "span" && receiver.AsPropertyAccessExpression().Expression.Kind == ast.KindElementAccessExpression {
						if outer != nil {
							t.Fatal("one original holder-array to span chain required")
						}
						outer = node
					}
				}
				if node.Kind == ast.KindBinaryExpression && node.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
					left := node.AsBinaryExpression().Left
					if left.Kind != ast.KindPropertyAccessExpression || left.Name().Text() != "span" && left.Name().Text() != "length" {
						t.Fatal("unexpected original mutation form")
					}
					mutationNodes = append(mutationNodes, node)
				}
				if node.Kind == ast.KindIfStatement {
					conditions = append(conditions, rangeOf(node))
				}
				node.ForEachChild(func(child *ast.Node) bool { walkBorrow(child); return false })
			}
			walkBorrow(borrow.Body())
			if outer == nil || declarations["a"] == nil || declarations["h"] == nil || declarations["holders"] == nil {
				t.Fatal("the complete original borrow locals and nested access must exist")
			}
			property := outer.AsElementAccessExpression().Expression
			inner := property.AsPropertyAccessExpression().Expression
			arrayReceiver := inner.AsElementAccessExpression().Expression
			arrayType := check.GetTypeAtLocation(arrayReceiver)
			if !symbolIs(arrayReceiver, declarations["holders"]) || !check.IsArrayType(arrayType) || len(check.GetTypeArguments(arrayType)) != 1 || check.GetTypeArguments(arrayType)[0].Symbol() != holderSymbol || check.GetTypeAtLocation(inner).Symbol() != holderSymbol || !symbolIs(property.Name(), spanParameter) {
				t.Fatal("official Array<SpanHolder> element and original field Symbol chain differs")
			}
			spanType := check.GetTypeAtLocation(property)
			spanArguments := check.GetTypeArguments(spanType)
			spanIndex := check.GetIndexInfoOfType(spanType, check.GetNumberType())
			spanSymbol := spanType.Target().Symbol()
			if spanSymbol == nil || spanSymbol.Name != "ReadSpan" || len(spanSymbol.Declarations) != 1 || ast.GetSourceFileOfNode(spanSymbol.Declarations[0]).FileName() != "/src/minimal-arrays-v8.d.ts" || len(spanArguments) != 1 || spanArguments[0].Flags()&checker.TypeFlagsNumberLike == 0 || spanIndex == nil || !spanIndex.IsReadonly() || spanIndex.ValueType() != spanArguments[0] || check.GetTypeAtLocation(outer).Flags()&checker.TypeFlagsNumberLike == 0 {
				t.Fatal("official pinned ReadSpan<i32> and final numeric element differ")
			}
			for _, index := range []*ast.Node{inner.AsElementAccessExpression().ArgumentExpression, outer.AsElementAccessExpression().ArgumentExpression} {
				if index.Kind != ast.KindNumericLiteral || index.Text() != "0" {
					t.Fatal("both original nested indices must be zero")
				}
			}
			hInitializer := declarations["h"].Initializer()
			if hInitializer.Kind != ast.KindNewExpression || len(hInitializer.AsNewExpression().Arguments.Nodes) != 1 || !symbolIs(hInitializer.AsNewExpression().Expression, holder) {
				t.Fatal("original construction must resolve to SpanHolder")
			}
			view := hInitializer.AsNewExpression().Arguments.Nodes[0]
			if view.Kind != ast.KindCallExpression || view.AsCallExpression().Expression.Text() != "readSpan" || len(view.AsCallExpression().Arguments.Nodes) != 3 || !symbolIs(view.AsCallExpression().Arguments.Nodes[0], declarations["a"]) {
				t.Fatal("original constructor argument must borrow its actual array owner")
			}
			holdersInitializer := declarations["holders"].Initializer()
			if holdersInitializer.Kind != ast.KindArrayLiteralExpression || len(holdersInitializer.AsArrayLiteralExpression().Elements.Nodes) != 1 || !symbolIs(holdersInitializer.AsArrayLiteralExpression().Elements.Nodes[0], declarations["h"]) {
				t.Fatal("original one-element holder array must contain that same h binding")
			}
			type mutationOracle struct {
				Range    span   `json:"range"`
				Target   span   `json:"target"`
				Operator span   `json:"operator"`
				Value    span   `json:"value"`
				Receiver string `json:"receiver"`
				Binding  string `json:"binding"`
				Property string `json:"property"`
			}
			mutations := []mutationOracle{}
			for _, node := range mutationNodes {
				binary := node.AsBinaryExpression()
				left := binary.Left.AsPropertyAccessExpression()
				propertyName := binary.Left.Name()
				declaration := declarations[left.Expression.Text()]
				if declaration == nil || !symbolIs(left.Expression, declaration) || propertyName.Text() == "span" && !symbolIs(propertyName, spanParameter) {
					t.Fatal("mutation target must retain its actual original binding/field Symbol")
				}
				mutations = append(mutations, mutationOracle{rangeOf(node), rangeOf(binary.Left), rangeOf(binary.OperatorToken), rangeOf(binary.Right), left.Expression.Text(), bindingID(declaration), propertyName.Text()})
			}

			// These are new caller requests. Only the original root intentions are
			// reused; the public producer resolves every target ID and range again.
			var request commonProgramRequest
			if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
				t.Fatal(err)
			}
			request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
			request.Input.HostImports = []commonProgramHostImport{}
			request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
			roots := []closureRoot{}
			for _, name := range []string{"arrayOrdinary", "borrowOrdinary", "closureEntry", "ordinary", "valueOrdinary"} {
				roots = append(roots, closureRoot{Kind: "application", SourcePath: "/src/main.ts", Name: name})
			}
			kernels := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "left"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "right"}}
			roots = append(roots, kernels...)
			roots = append(roots, closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"})
			request.Input.CompilationClosure = &closureConfiguration{Roots: roots, RequiredRoots: kernels}
			input, err := arrayFactsCanonical(request)
			if err != nil {
				t.Fatal(err)
			}
			input = append(input, '\n')
			type holderOracle struct {
				Kind             string `json:"kind"`
				ID               string `json:"id"`
				Range            span   `json:"range"`
				Constructor      span   `json:"constructor"`
				Parameter        span   `json:"parameter"`
				FieldID          string `json:"fieldId"`
				ParameterBinding string `json:"parameterBinding"`
			}
			type chainOracle struct {
				Range         span   `json:"range"`
				Field         span   `json:"field"`
				FieldName     span   `json:"fieldName"`
				ArrayElement  span   `json:"arrayElement"`
				ArrayReceiver span   `json:"arrayReceiver"`
				ArrayBinding  string `json:"arrayBinding"`
				ArrayIndex    span   `json:"arrayIndex"`
				SpanIndex     span   `json:"spanIndex"`
			}
			oracle, err := json.Marshal(struct {
				Scenario      string           `json:"scenario"`
				SourceSHA256  string           `json:"sourceSha256"`
				SourceRange   span             `json:"sourceRange"`
				Functions     []memberOracle   `json:"functions"`
				RootIntents   []closureRoot    `json:"rootIntents"`
				RequiredRoots []closureRoot    `json:"requiredRootIntents"`
				Holder        holderOracle     `json:"holder"`
				Locals        []localOracle    `json:"locals"`
				Chain         chainOracle      `json:"chain"`
				Mutations     []mutationOracle `json:"mutations"`
				Conditions    []span           `json:"conditions"`
			}{Scenario: sample.name, SourceSHA256: sample.sha, SourceRange: span{0, len(utf16.Encode([]rune(text)))}, Functions: members,
				RootIntents: roots, RequiredRoots: kernels, Locals: locals, Mutations: mutations, Conditions: conditions,
				Holder: holderOracle{holderKind, holderID, rangeOf(holder), rangeOf(constructor), rangeOf(spanParameter), fieldID, bindingID(spanParameter)},
				Chain:  chainOracle{rangeOf(outer), rangeOf(property), rangeOf(property.Name()), rangeOf(inner), rangeOf(arrayReceiver), bindingID(declarations["holders"]), rangeOf(inner.AsElementAccessExpression().ArgumentExpression), rangeOf(outer.AsElementAccessExpression().ArgumentExpression)},
			})
			if err != nil {
				t.Fatal(err)
			}
			directory := os.Getenv("TSFG_COMMON_BORROW_RECAPTURE_ROOT")
			if directory != "" {
				directory = filepath.Join(directory, sample.name)
			}
			save := commonProgramCaptureWriter(t, directory)
			save("source.ts", original)
			save("request.json", input)
			save("official-oracle.json", append(oracle, '\n'))
			t.Log("official diagnostics/AST/type/Symbol/UTF16 oracle established", sample.name, sample.sha)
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
				t.Fatal("actual public Common3 projection failed; no packet invented", err)
			}
			save("package.json", output.Bytes())
			var packet commonProgramPackage
			if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
				t.Fatal(err)
			}
			p := packet.Payload
			if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) || p.SourceRoot != "/src" || p.RootFile != "/src/main.ts" || p.PositionUnit != "utf16" || p.Config != request.Input.Config || p.Target != *request.Input.Target || len(p.Diagnostics) != 0 || len(p.Files) != 2 || len(p.Functions) != len(members) || len(p.Globals) != 2 || len(p.Modules) != 1 || len(p.HostImports) != 0 || len(p.TypeAliases) != 1 {
				t.Fatal("complete original Program inventory or current public identity differs")
			}
			var raw struct{ Payload json.RawMessage }
			if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
				t.Fatal("actual complete payload/domain differs", err)
			}
			for i, wanted := range request.Input.Files {
				actual := p.Files[i]
				if actual.Path != wanted.Path || actual.Content != wanted.Content || actual.SHA256 != wanted.SHA256 || actual.ByteLength != len(wanted.Content) || actual.UTF16Length != len(utf16.Encode([]rune(wanted.Content))) {
					t.Fatal("original Source/library file was replaced", wanted.Path)
				}
			}
			byID := map[string]arrayGenericFunction{}
			for _, fn := range p.Functions {
				byID[fn.ID] = fn
			}
			module := p.Modules[0]
			if module.SourcePath != "/src/main.ts" || !module.External || len(module.Imports) != 0 || len(module.Exports) != 7 || len(module.Globals) != 2 || len(module.Initialization) != 2 {
				t.Fatal("complete source module/globals/initialization/exports lost")
			}
			for _, member := range members {
				fn, ok := byID[member.ID]
				if !ok || fn.Name != member.Name || fn.SourcePath != "/src/main.ts" || fn.DeclarationRange != member.Range || fn.NameRange != member.NameRange {
					t.Fatal("original ordinary/nested function membership differs", member.Name)
				}
				if member.Exported && !slices.ContainsFunc(module.Exports, func(e commonProgramExport) bool {
					return e.Kind == "function" && e.Name == member.Name && e.Target == member.ID && e.DefinitionRange == member.Range
				}) {
					t.Fatal("original official export lost", member.Name)
				}
			}
			for _, pair := range []struct {
				actual  []commonProgramRoot
				intents []closureRoot
			}{{p.Closure.Roots, roots}, {p.Closure.RequiredRoots, kernels}} {
				if len(pair.actual) != len(pair.intents) {
					t.Fatal("complete original root intent group differs")
				}
				for i, intent := range pair.intents {
					actual := pair.actual[i]
					wantedID, wantedRange := "/src/main.ts", span{0, len(utf16.Encode([]rune(text)))}
					if intent.Kind != "module-initialization" {
						wantedID, wantedRange = functionID(functions[intent.Name]), rangeOf(functions[intent.Name])
					}
					if actual.Kind != intent.Kind || actual.Name != intent.Name || actual.SourcePath != intent.SourcePath || actual.Target != wantedID || actual.Range != wantedRange {
						t.Fatal("producer root must resolve its original AST, not copied old IDs/ranges", intent.Name)
					}
				}
			}
			types := map[string]arrayGenericType{}
			for _, typ := range p.Types {
				types[typ.ID] = typ
			}
			h := types[holderID]
			if h.Kind != holderKind || h.SourcePath != "/src/main.ts" || h.DeclarationRange == nil || *h.DeclarationRange != rangeOf(holder) || h.Fields == nil || len(*h.Fields) != 1 || h.Constructor == nil || h.Construction == nil {
				t.Fatal("original holder kind/constructor/field directory lost")
			}
			field := (*h.Fields)[0]
			if field.ID != fieldID || field.Name != "span" || field.Type != "readSpan<i32>" || field.ParameterBinding != bindingID(spanParameter) || field.Origin.Start != rangeOf(spanParameter).Start || field.Origin.End != rangeOf(spanParameter).End || h.Constructor.DeclarationRange != rangeOf(constructor) || len(h.Constructor.Parameters) != 1 || h.Constructor.Parameters[0].ID != bindingID(spanParameter) || types[field.Type].Kind != "readSpan" || types[field.Type].ElementType != "i32" || types["array<"+holderID+">"].ElementType != holderID {
				t.Fatal("typed holder array/ReadSpan parameter-property must retain the official field identity")
			}
			fn := byID[functionID(borrow)]
			for _, local := range locals {
				if !slices.ContainsFunc(fn.Bindings, func(b arrayFactsBinding) bool {
					return b.ID == local.Binding && b.Name == local.Name && b.DeclaredType == local.Type && b.DeclarationRange == local.Range && b.NameRange == local.NameRange
				}) {
					t.Fatal("original local binding/type/source lost", local.Name)
				}
			}
			expressions := []*arrayGenericExpression{}
			var visitExpression func(*arrayGenericExpression)
			visitExpression = func(e *arrayGenericExpression) {
				if e == nil {
					return
				}
				expressions = append(expressions, e)
				for _, child := range []*arrayGenericExpression{e.Receiver, e.Index, e.Expression, e.Value, e.Left, e.Right} {
					visitExpression(child)
				}
				for _, children := range []*[]arrayGenericExpression{e.Arguments, e.Elements} {
					if children != nil {
						for i := range *children {
							visitExpression(&(*children)[i])
						}
					}
				}
				if e.Target != nil {
					visitExpression(e.Target.Receiver)
					visitExpression(e.Target.Index)
				}
			}
			var visitStatements func([]arrayGenericStatement)
			visitStatements = func(statements []arrayGenericStatement) {
				for _, s := range statements {
					visitExpression(s.Initializer)
					visitExpression(s.Value)
					visitExpression(s.Condition)
					for _, children := range []*[]arrayGenericStatement{s.Then, s.Else, s.Body} {
						if children != nil {
							visitStatements(*children)
						}
					}
				}
			}
			visitStatements(fn.Body)
			find := func(kind string, at span) *arrayGenericExpression {
				t.Helper()
				matches := []*arrayGenericExpression{}
				for _, e := range expressions {
					if e.Kind == kind && e.Range == at {
						matches = append(matches, e)
					}
				}
				if len(matches) != 1 {
					t.Fatal("one original typed expression required", kind, at, len(matches))
				}
				return matches[0]
			}
			read := find("checkedElementAccess", rangeOf(outer))
			if read.Type != "i32" || read.Receiver == nil || read.Receiver.Kind != "fieldAccess" || read.Receiver.Range != rangeOf(property) || read.Receiver.Property != fieldID || read.Receiver.Type != "readSpan<i32>" || read.Receiver.Receiver == nil || read.Receiver.Receiver.Kind != "checkedElementAccess" || read.Receiver.Receiver.Range != rangeOf(inner) || read.Receiver.Receiver.Type != holderID || read.Receiver.Receiver.Receiver == nil || read.Receiver.Receiver.Receiver.Binding != bindingID(declarations["holders"]) || read.Index == nil || read.Index.Decimal != "0" || read.Receiver.Receiver.Index == nil || read.Receiver.Receiver.Index.Decimal != "0" {
				t.Fatal("actual nested holder-array/field/span DTO chain differs from the independent official AST")
			}
			made := find("new", rangeOf(hInitializer))
			if made.Type != holderID || made.Arguments == nil || len(*made.Arguments) != 1 || (*made.Arguments)[0].Callee != p.ReadSpanIntrinsic.ID || (*made.Arguments)[0].Arguments == nil || (*(*made.Arguments)[0].Arguments)[0].Binding != bindingID(declarations["a"]) {
				t.Fatal("original construction/readSpan owner was replaced")
			}
			array := find("arrayLiteral", rangeOf(holdersInitializer))
			if array.Elements == nil || len(*array.Elements) != 1 || (*array.Elements)[0].Binding != bindingID(declarations["h"]) {
				t.Fatal("original holder array element changed")
			}
			for _, mutation := range mutations {
				kind, targetKind, propertyID := "lengthAssignment", "lengthTarget", p.ArrayLength.ID
				if mutation.Property == "span" {
					kind, targetKind, propertyID = "fieldAssignment", "fieldTarget", fieldID
				}
				value := find(kind, mutation.Range)
				if value.Target == nil || value.Target.Kind != targetKind || value.Target.Range != mutation.Target || value.Target.Property != propertyID || value.Target.Receiver == nil || value.Target.Receiver.Binding != mutation.Binding || value.Value == nil || value.Value.Range != mutation.Value {
					t.Fatal("original source mutation/alias identity/anchor lost", mutation.Receiver, mutation.Property)
				}
			}
			t.Log("complete actual Common3 projection retained; Q11 consumer outcome not evaluated", sample.name, packet.PackageID)
		})
	}
}
