// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/scanner"
)

func TestSystemQueryI32FieldLiteral38z(t *testing.T) {
	original, err := os.ReadFile("testdata/system-query-v6/i32-field-copy.ts")
	if err != nil {
		t.Fatal(err)
	}
	previous := []byte("dst.n = src.n;")
	if bytes.Count(original, previous) != 1 {
		t.Fatal("original Query copy fixture differs")
	}
	text := string(bytes.Replace(original, previous, []byte("dst.n = -2147483648;\n    dst.n = 0X7fff_ffff;"), 1))
	r := request{SourceRoot: "/src", RootFile: "/src/main.ts"}
	r.Config.Strict, r.Config.NoEmit = true, true
	r.Declarations.Version = "minimal-arrays-v8"
	r.Declarations.Paths = []string{"/src/minimal-arrays-v8.d.ts", systemQueryProfilePath}
	r.Files = []inputFile{{Path: r.RootFile, Content: text}, {Path: "/src/minimal-arrays-v8.d.ts", Content: string(arrayGenericDeclarations)}, {Path: systemQueryProfilePath, Content: systemQueryDeclarations}}
	input := systemPublicRequest38c(t, r)
	save := commonProgramCaptureWriter(t, os.Getenv("TSFG_QUERY_I32_LITERAL_ROOT"))
	save("source.ts", []byte(text))
	save("request.json", input)
	program, _, consumed, failure := newOwnedSystemProgram(r)
	if failure != nil || len(consumed) != len(r.Files) || len(systemDiagnosticCodes38c(t, program)) != 0 {
		t.Fatal("complete official Query Program and empty diagnostics required", failure, consumed)
	}
	file := program.GetSourceFile(r.RootFile)
	check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
	t.Cleanup(release)
	rangeOf := func(node *ast.Node) span {
		return span{len(utf16.Encode([]rune(text[:scanner.SkipTrivia(text, node.Pos())]))), len(utf16.Encode([]rune(text[:node.End()])))}
	}
	loop := file.Statements.Nodes[2].Body().AsBlock().Statements.Nodes[0].AsForInOrOfStatement()
	binding := loop.Initializer.AsVariableDeclarationList().Declarations.Nodes[0].Name().AsBindingPattern().Elements.Nodes[0]
	field := file.Statements.Nodes[0].AsClassDeclaration().Members.Nodes[1]
	statements := loop.Statement.AsBlock().Statements.Nodes
	type literalOracle struct {
		Token      string `json:"token"`
		Decimal    string `json:"decimal"`
		Assignment span   `json:"assignment"`
		Operator   span   `json:"operator"`
		Target     span   `json:"target"`
		Literal    span   `json:"literal"`
	}
	oracles := []literalOracle{{Token: "-2147483648", Decimal: "-2147483648"}, {Token: "0X7fff_ffff", Decimal: "2147483647"}}
	if len(statements) != len(oracles) {
		t.Fatal("official assignment count differs")
	}
	for i, statement := range statements {
		expression := statement.AsExpressionStatement().Expression
		assignment := expression.AsBinaryExpression()
		left, right := assignment.Left, assignment.Right
		receiver := left.AsPropertyAccessExpression().Expression
		receiverSymbol, fieldSymbol := check.GetSymbolAtLocation(receiver), check.GetSymbolAtLocation(left.Name())
		spelling := text[scanner.SkipTrivia(text, right.Pos()):right.End()]
		rightKind := right.Kind == ast.KindNumericLiteral || right.Kind == ast.KindPrefixUnaryExpression && right.AsPrefixUnaryExpression().Operator == ast.KindMinusToken && right.AsPrefixUnaryExpression().Operand.Kind == ast.KindNumericLiteral
		if assignment.OperatorToken.Kind != ast.KindEqualsToken || !rightKind || spelling != oracles[i].Token ||
			receiverSymbol == nil || len(receiverSymbol.Declarations) != 1 || receiverSymbol.Declarations[0] != binding ||
			fieldSymbol == nil || len(fieldSymbol.Declarations) != 1 || fieldSymbol.Declarations[0] != field ||
			check.GetTypeAtLocation(left).Flags()&checker.TypeFlagsNumberLike == 0 || check.GetTypeAtLocation(right).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("official Source assignment, field Symbol or literal type differs", i)
		}
		oracles[i].Assignment, oracles[i].Operator = rangeOf(expression), rangeOf(assignment.OperatorToken)
		oracles[i].Target, oracles[i].Literal = rangeOf(left), rangeOf(right)
	}
	raw, err := json.Marshal(struct {
		SourceSHA256 string          `json:"sourceSha256"`
		Assignments  []literalOracle `json:"assignments"`
	}{arrayFactsSHA([]byte(text)), oracles})
	if err != nil {
		t.Fatal(err)
	}
	save("official-oracle.json", append(raw, '\n'))
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--system-query-facts-io-v6"}, bytes.NewReader(input), &output); err != nil {
		save("failure-output.bin", output.Bytes())
		var rejected *arrayFactsFailure
		if errors.As(err, &rejected) {
			raw, encodeError := json.Marshal(rejected)
			if encodeError != nil {
				t.Fatal(encodeError)
			}
			save("failure.json", append(raw, '\n'))
		}
		t.Fatal("the official v6 literal assignment failed", err)
	}
	save("package.json", output.Bytes())
	var packet systemQueryPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	if packet.Version != 6 || len(packet.Payload.Systems) != 1 || len(packet.Payload.Systems[0].Loops) != 1 {
		t.Fatal("official package/loop inventory differs")
	}
	rows := packet.Payload.Systems[0].Loops[0].Statements
	if len(rows) != len(oracles) {
		t.Fatal("official packet assignment count differs")
	}
	for i, row := range rows {
		expected := oracles[i]
		value := row.Value
		if value == nil || value.Kind != "fieldAssignment" || value.Operator != "=" || value.Type != "i32" || value.Range != expected.Assignment ||
			value.OperatorRange == nil || *value.OperatorRange != expected.Operator || value.Target == nil || value.Target.Kind != "fieldTarget" || value.Target.Type != "i32" || value.Target.Range != expected.Target ||
			value.Value == nil || value.Value.Kind != "numericLiteral" || value.Value.Type != "i32" || value.Value.FlowType != "i32" ||
			value.Value.Range != expected.Literal || value.Value.Token != expected.Token || value.Value.Decimal != expected.Decimal || value.Value.Bits != "" {
			t.Fatal("official packet differs from checked AST, token or exact i32 value", i)
		}
	}
}
