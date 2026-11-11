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
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	tsjson "github.com/microsoft/typescript-go/internal/json"
	"github.com/microsoft/typescript-go/internal/scanner"
)

// This is a same-shape Query capability extension. It captures official facts;
// neither the Source loop nor a Runtime/native/VM consumer is executed here.
func TestSystemQueryI32FieldCopy38q(t *testing.T) {
	testSystemQueryI32FieldAssignment(t, queryI32ArithmeticCase{})
}

type queryI32ArithmeticCase struct {
	name                        string
	operator                    ast.Kind
	rightSource, token, decimal string
}

func TestSystemQueryI32FieldAddition38t(t *testing.T) {
	for _, sample := range []queryI32ArithmeticCase{
		{"add-one", ast.KindPlusToken, "1", "1", "1"},
		{"add-min", ast.KindPlusToken, "-2147483648", "-2147483648", "-2147483648"},
		{"add-max", ast.KindPlusToken, "0x7fff_ffff", "0x7fff_ffff", "2147483647"},
		{"add-octal-trivia", ast.KindPlusToken, "- /*gap*/ 0O7", "-0O7", "-7"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			testSystemQueryI32FieldAssignment(t, sample)
		})
	}
}

func TestSystemQueryI32FieldWrapArithmetic38v(t *testing.T) {
	for _, sample := range []queryI32ArithmeticCase{
		{"add-fields", ast.KindPlusToken, "dst.n", "", ""},
		{"sub-fields", ast.KindMinusToken, "dst.n", "", ""},
		{"sub-literal", ast.KindMinusToken, "-2147483648", "-2147483648", "-2147483648"},
		{"mul-fields", ast.KindAsteriskToken, "dst.n", "", ""},
		{"mul-literal", ast.KindAsteriskToken, "0X7fff_ffff", "0X7fff_ffff", "2147483647"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			testSystemQueryI32FieldAssignment(t, sample)
		})
	}
}

func TestSystemQueryI32FieldWrapCompound38x(t *testing.T) {
	for _, sample := range []queryI32ArithmeticCase{
		{"add-field", ast.KindPlusEqualsToken, "src.n", "", ""},
		{"add-literal", ast.KindPlusEqualsToken, "1", "1", "1"},
		{"sub-field", ast.KindMinusEqualsToken, "src.n", "", ""},
		{"sub-literal", ast.KindMinusEqualsToken, "- /*gap*/ 0O7", "-0O7", "-7"},
		{"mul-field", ast.KindAsteriskEqualsToken, "src.n", "", ""},
		{"mul-literal", ast.KindAsteriskEqualsToken, "-2147483648", "-2147483648", "-2147483648"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			testSystemQueryI32FieldAssignment(t, sample)
		})
	}
}

func testSystemQueryI32FieldAssignment(t *testing.T, sample queryI32ArithmeticCase) {
	t.Helper()
	original, err := os.ReadFile("testdata/system-query-v6/i32-field-copy.ts")
	if err != nil {
		t.Fatal(err)
	}
	directory := os.Getenv("TSFG_QUERY_I32_COPY_ROOT")
	operator := scanner.TokenToString(sample.operator)
	compound := ast.IsCompoundAssignmentOperator(sample.operator)
	assignmentOperator := ast.KindEqualsToken
	if sample.rightSource != "" {
		const copyStatement = "dst.n = src.n;"
		if bytes.Count(original, []byte(copyStatement)) != 1 {
			t.Fatal("the complete original Query Source differs")
		}
		replacement := "dst.n = src.n " + operator + " " + sample.rightSource + ";"
		if compound {
			assignmentOperator = sample.operator
			replacement = "dst.n " + operator + " " + sample.rightSource + ";"
		}
		original = bytes.Replace(original, []byte(copyStatement), []byte(replacement), 1)
		directory = os.Getenv("TSFG_QUERY_I32_ADD_ROOT")
		if directory != "" {
			if compound {
				directory = filepath.Join(directory, "compound")
			}
			directory = filepath.Join(directory, filepath.Base(t.Name()))
		}
	}
	if arrayFactsSHA(arrayGenericDeclarations) != "0d30a2f626bb7455decf36f5a7a8d3308d4254100d2cb10e7c0d2353d28b141e" || arrayFactsSHA([]byte(systemQueryDeclarations)) != "7fefda1fbc86170ff7c6479a4f3646ff8194b8dc5f7476107763c3c11fab604b" {
		t.Fatal("the existing declaration context changed")
	}
	text := string(original)
	r := request{SourceRoot: "/src", RootFile: "/src/main.ts"}
	r.Config.Strict, r.Config.NoEmit = true, true
	r.Declarations.Version = "minimal-arrays-v8"
	r.Declarations.Paths = []string{"/src/minimal-arrays-v8.d.ts", systemQueryProfilePath}
	r.Files = []inputFile{{Path: r.RootFile, Content: text}, {Path: "/src/minimal-arrays-v8.d.ts", Content: string(arrayGenericDeclarations)}, {Path: systemQueryProfilePath, Content: systemQueryDeclarations}}
	input := systemPublicRequest38c(t, r)
	var expectedRequest systemQueryRequest
	if err := json.Unmarshal(input, &expectedRequest); err != nil {
		t.Fatal(err)
	}
	save := commonProgramCaptureWriter(t, directory)
	save("source.ts", original)
	save("request.json", input)
	program, _, consumed, failure := newOwnedSystemProgram(r)
	if failure != nil || len(consumed) != len(r.Files) {
		t.Fatal("the complete official Program must own all three original files", failure, consumed)
	}
	codes := systemDiagnosticCodes38c(t, program)
	diagnostics, err := json.Marshal(codes)
	if err != nil {
		t.Fatal(err)
	}
	save("official-diagnostics.json", append(diagnostics, '\n'))
	if len(codes) != 0 {
		t.Fatal("the original i32 copy requires all four official diagnostic groups to be empty", codes)
	}
	file := program.GetSourceFile(r.RootFile)
	check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
	t.Cleanup(release)
	rangeOf := func(node *ast.Node) span {
		return span{len(utf16.Encode([]rune(text[:scanner.SkipTrivia(text, node.Pos())]))), len(utf16.Encode([]rune(text[:node.End()])))}
	}
	identity := func(domain string, nameRange span) string {
		raw, err := json.Marshal(struct {
			SourcePath string `json:"sourcePath"`
			NameRange  span   `json:"nameRange"`
		}{r.RootFile, nameRange})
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
		return identity("tsfg.array-facts.binding.v1", rangeOf(node.Name()))
	}
	type memberOracle struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Range     span   `json:"range"`
		NameRange span   `json:"nameRange"`
	}
	type fieldOracle struct {
		Component    memberOracle `json:"component"`
		Field        memberOracle `json:"field"`
		FieldID      string       `json:"fieldId"`
		BindingID    string       `json:"bindingId"`
		BindingRange span         `json:"bindingRange"`
		Mode         string       `json:"mode"`
		Access       *span        `json:"access,omitempty"`
		Receiver     *span        `json:"receiver,omitempty"`
		NameRange    *span        `json:"nameRange,omitempty"`
	}
	members := []memberOracle{}
	if len(file.Statements.Nodes) != 5 || len(original) <= len(utf16.Encode([]rune(text))) {
		t.Fatal("the complete five-member Source and non-BMP UTF16 witness are required")
	}
	for index, name := range []string{"CopyDestination", "CopySource", "copyI32", "unused", "Box"} {
		node := file.Statements.Nodes[index]
		if node.Name() == nil || node.Name().Text() != name {
			t.Fatal("original top-level member inventory differs", name)
		}
		members = append(members, memberOracle{name, node.Kind.String(), rangeOf(node), rangeOf(node.Name())})
	}
	function := file.Statements.Nodes[2]
	if function.Kind != ast.KindFunctionDeclaration || len(function.AsFunctionDeclaration().Parameters.Nodes) != 1 || len(function.Body().AsBlock().Statements.Nodes) != 1 {
		t.Fatal("one original system parameter and loop required")
	}
	parameter := function.AsFunctionDeclaration().Parameters.Nodes[0]
	annotation := parameter.Type()
	if parameter.Name().Text() != "q" || annotation == nil || text[scanner.SkipTrivia(text, annotation.Pos()):annotation.End()] != "Query<[Write<CopyDestination>, Read<CopySource>]>" || check.GetTypeFromTypeNode(annotation).Flags()&checker.TypeFlagsObject == 0 {
		t.Fatal("the official Query annotation must preserve ordered Write/Read component roles")
	}
	loopNode := function.Body().AsBlock().Statements.Nodes[0]
	if loopNode.Kind != ast.KindForOfStatement {
		t.Fatal("the original Source must contain a for-of loop")
	}
	loop := loopNode.AsForInOrOfStatement()
	querySymbol := check.GetSymbolAtLocation(loop.Expression)
	if querySymbol == nil || len(querySymbol.Declarations) != 1 || querySymbol.Declarations[0] != parameter || loop.Initializer.Kind != ast.KindVariableDeclarationList || loop.Initializer.Flags&ast.NodeFlagsConst == 0 || loop.Statement.Kind != ast.KindBlock {
		t.Fatal("the official loop must join the actual Query parameter and const tuple")
	}
	declarations := loop.Initializer.AsVariableDeclarationList().Declarations.Nodes
	if len(declarations) != 1 || declarations[0].Name().Kind != ast.KindArrayBindingPattern || len(loop.Statement.AsBlock().Statements.Nodes) != 1 {
		t.Fatal("one complete tuple and copy statement required")
	}
	elements := declarations[0].Name().AsBindingPattern().Elements.Nodes
	statement := loop.Statement.AsBlock().Statements.Nodes[0]
	if len(elements) != 2 || statement.Kind != ast.KindExpressionStatement {
		t.Fatal("two original component bindings and one expression required")
	}
	expression := statement.AsExpressionStatement().Expression
	if expression.Kind != ast.KindBinaryExpression || expression.AsBinaryExpression().OperatorToken.Kind != assignmentOperator {
		t.Fatal("original field assignment operator differs")
	}
	binary := expression.AsBinaryExpression()
	type arithmeticOracle struct {
		Range      span         `json:"range"`
		Operator   span         `json:"operator"`
		Literal    *span        `json:"literal,omitempty"`
		Token      string       `json:"token,omitempty"`
		Decimal    string       `json:"decimal,omitempty"`
		RightField *fieldOracle `json:"rightField,omitempty"`
	}
	var arithmetic *arithmeticOracle
	var rightField *ast.Node
	sourceAccess := binary.Right
	if sample.rightSource != "" {
		operation := binary
		operationRange := rangeOf(expression)
		if !compound {
			if sourceAccess.Kind != ast.KindBinaryExpression || sourceAccess.AsBinaryExpression().OperatorToken.Kind != sample.operator || check.GetTypeAtLocation(sourceAccess).Flags()&checker.TypeFlagsNumberLike == 0 {
				t.Fatal("original typed arithmetic required")
			}
			operation = sourceAccess.AsBinaryExpression()
			operationRange = rangeOf(sourceAccess)
			sourceAccess = operation.Left
		}
		right := operation.Right
		if text[scanner.SkipTrivia(text, right.Pos()):right.End()] != sample.rightSource || check.GetTypeAtLocation(right).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("original checked right operand differs")
		}
		arithmetic = &arithmeticOracle{Range: operationRange, Operator: rangeOf(operation.OperatorToken)}
		if sample.token == "" {
			if !compound {
				rightField = right
			}
		} else {
			literalKind := ast.KindNumericLiteral
			if strings.HasPrefix(sample.token, "-") {
				literalKind = ast.KindPrefixUnaryExpression
			}
			if right.Kind != literalKind || literalKind == ast.KindPrefixUnaryExpression && (right.AsPrefixUnaryExpression().Operator != ast.KindMinusToken || right.AsPrefixUnaryExpression().Operand.Kind != ast.KindNumericLiteral) {
				t.Fatal("original checked integer literal differs")
			}
			literal := rangeOf(right)
			arithmetic.Literal, arithmetic.Token, arithmetic.Decimal = &literal, sample.token, sample.decimal
			if compound {
				sourceAccess = nil
			}
		}
	}
	checkedField := func(access *ast.Node, index int) fieldOracle {
		component := file.Statements.Nodes[index]
		if component.Kind != ast.KindClassDeclaration || elements[index].Kind != ast.KindBindingElement {
			t.Fatal("original component/property/tuple syntax differs")
		}
		properties := component.AsClassDeclaration().Members.Nodes
		field := properties[len(properties)-1]
		if field.Kind != ast.KindPropertyDeclaration || field.Name().Text() != "n" || field.Type() == nil || text[scanner.SkipTrivia(text, field.Type().Pos()):field.Type().End()] != "i32" || check.GetTypeFromTypeNode(field.Type()).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("the field declaration must retain official i32 typing")
		}
		mode := "write"
		if index == 1 {
			mode = "read"
		}
		fieldID := identity("tsfg.array-facts.field.v8", rangeOf(field.Name()))
		row := fieldOracle{Component: members[index], Field: memberOracle{"n", field.Kind.String(), rangeOf(field), rangeOf(field.Name())}, FieldID: fieldID, BindingID: bindingID(elements[index]), BindingRange: rangeOf(elements[index]), Mode: mode}
		if access == nil {
			return row
		}
		if access.Kind != ast.KindPropertyAccessExpression || check.GetTypeAtLocation(access).Flags()&checker.TypeFlagsNumberLike == 0 {
			t.Fatal("the actual property access must retain official i32 typing")
		}
		receiver := access.AsPropertyAccessExpression().Expression
		receiverSymbol, fieldSymbol := check.GetSymbolAtLocation(receiver), check.GetSymbolAtLocation(access.Name())
		if receiver.Kind != ast.KindIdentifier || receiverSymbol == nil || len(receiverSymbol.Declarations) != 1 || receiverSymbol.Declarations[0] != elements[index] || fieldSymbol == nil || len(fieldSymbol.Declarations) != 1 || fieldSymbol.Declarations[0] != field {
			t.Fatal("each access must join its own actual tuple binding and original component field Symbol")
		}
		accessRange, receiverRange, nameRange := rangeOf(access), rangeOf(receiver), rangeOf(access.Name())
		row.Access, row.Receiver, row.NameRange = &accessRange, &receiverRange, &nameRange
		return row
	}
	fields := []fieldOracle{checkedField(binary.Left, 0), checkedField(sourceAccess, 1)}
	if rightField != nil {
		field := checkedField(rightField, 0)
		arithmetic.RightField = &field
	}
	var addition, wrapArithmetic, compoundAssignment *arithmeticOracle
	switch {
	case compound:
		compoundAssignment = arithmetic
		if sourceAccess != nil {
			compoundAssignment.RightField = &fields[1]
		}
	case sample.operator == ast.KindPlusToken && sample.token != "":
		addition = arithmetic
	default:
		wrapArithmetic = arithmetic
	}
	oracle, err := json.Marshal(struct {
		SourceSHA256 string            `json:"sourceSha256"`
		SourceRange  span              `json:"sourceRange"`
		Members      []memberOracle    `json:"members"`
		SystemID     string            `json:"systemId"`
		QueryBinding string            `json:"queryBinding"`
		Loop         span              `json:"loop"`
		Statement    span              `json:"statement"`
		Expression   span              `json:"expression"`
		Operator     span              `json:"operator"`
		Fields       []fieldOracle     `json:"fields"`
		Addition     *arithmeticOracle `json:"addition,omitempty"`
		Arithmetic   *arithmeticOracle `json:"arithmetic,omitempty"`
		Compound     *arithmeticOracle `json:"compound,omitempty"`
	}{arrayFactsSHA(original), span{0, len(utf16.Encode([]rune(text)))}, members, bindingID(function), bindingID(parameter), rangeOf(loopNode), rangeOf(statement), rangeOf(expression), rangeOf(binary.OperatorToken), fields, addition, wrapArithmetic, compoundAssignment})
	if err != nil {
		t.Fatal(err)
	}
	save("official-oracle.json", append(oracle, '\n'))
	t.Log("official diagnostics/AST/type/Symbol/UTF16 i32 field assignment oracle established")
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--system-query-facts-io-v6"}, bytes.NewReader(input), &output); err != nil {
		save("failure-output.bin", output.Bytes())
		var failure *arrayFactsFailure
		if errors.As(err, &failure) {
			raw, encodeError := json.Marshal(failure)
			if encodeError != nil {
				t.Fatal(encodeError)
			}
			save("failure.json", append(raw, '\n'))
		}
		t.Fatal("actual public Query i32 field assignment capability is missing; original failure retained", err)
	}
	save("package.json", output.Bytes())
	var packet systemQueryPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	schema, err := systemQuerySchemaID()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := arrayFactsCanonical(packet.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if packet.Family != "tsfg.system-query-facts-package-candidate" || packet.Version != 6 || packet.SchemaHash != schema || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.system-query.request.v6\x00"), input...)) || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.system-query.package.v6\x00"+schema+"\x00"), payload...)) || len(packet.Payload.Program.Files) != len(r.Files) || len(packet.Payload.Program.Diagnostics) != 0 || len(packet.Payload.Systems) != 1 || len(packet.Payload.ScalarHelpers) != 0 {
		t.Fatal("complete original v6 packet identity or system/helper inventory differs")
	}
	p := packet.Payload.Program
	if p.SourceRoot != r.SourceRoot || p.RootFile != r.RootFile || p.PositionUnit != "utf16" || p.Config != expectedRequest.Input.Config || p.Target == nil || *p.Target != *expectedRequest.Input.Target || p.Declarations.Version != r.Declarations.Version || len(p.Declarations.Paths) != 2 || p.Declarations.Paths[0] != r.Declarations.Paths[0] || p.Declarations.Paths[1] != r.Declarations.Paths[1] || packet.Payload.ProfilePath != systemQueryProfilePath || packet.Payload.ProfileSHA256 != "7fefda1fbc86170ff7c6479a4f3646ff8194b8dc5f7476107763c3c11fab604b" {
		t.Fatal("original Program configuration, target or declaration context differs")
	}
	for _, expected := range r.Files {
		found := false
		for _, actual := range p.Files {
			found = found || actual.Path == expected.Path && actual.Content == expected.Content && actual.SHA256 == arrayFactsSHA([]byte(expected.Content)) && actual.ByteLength == len([]byte(expected.Content)) && actual.UTF16Length == len(utf16.Encode([]rune(expected.Content)))
		}
		if !found {
			t.Fatal("original Source/context file was changed or removed", expected.Path)
		}
	}
	for _, member := range members {
		count := 0
		for _, node := range packet.Payload.Nodes {
			if node.SourcePath == r.RootFile && node.Kind == member.Kind && node.Range == member.Range {
				count++
			}
		}
		if count != 1 {
			t.Fatal("complete official top-level AST membership differs", member.Name, count)
		}
	}
	componentTypes := [2]string{}
	for index, expected := range fields {
		for _, actual := range packet.Payload.Types {
			if actual.Name == expected.Component.Name && actual.DeclarationRange != nil && *actual.DeclarationRange == expected.Component.Range && actual.NameRange != nil && *actual.NameRange == expected.Component.NameRange && actual.NominalKey != nil && actual.NominalKey.Category == "component" && actual.Fields != nil {
				for _, field := range *actual.Fields {
					if field.ID == expected.FieldID && field.Name == "n" && field.Type == "i32" && !field.Readonly && field.Origin.Source == r.RootFile && field.Origin.Start == expected.Field.Range.Start && field.Origin.End == expected.Field.Range.End {
						componentTypes[index] = actual.ID
					}
				}
			}
		}
		if componentTypes[index] == "" {
			t.Fatal("original owning component/i32 field identity differs", expected.Component.Name)
		}
	}
	system := packet.Payload.Systems[0]
	if system.Declaration.ID != bindingID(function) || system.Declaration.Range != rangeOf(function) || len(system.Parameters) != 1 || system.Parameters[0].Binding.ID != bindingID(parameter) || system.Parameters[0].Query == nil || len(system.Parameters[0].Query.Items) != 2 || len(system.Loops) != 1 {
		t.Fatal("original system/Query/loop identity differs")
	}
	actualLoop := system.Loops[0]
	if actualLoop.Range != rangeOf(loopNode) || actualLoop.QueryBinding != bindingID(parameter) || len(actualLoop.Bindings) != 2 || len(actualLoop.LocalBindings) != 0 || len(actualLoop.Statements) != 1 || actualLoop.Statements[0].Kind != "expression" || actualLoop.Statements[0].Range != rangeOf(statement) {
		t.Fatal("complete original loop/copy statement differs")
	}
	for index, expected := range fields {
		item, binding := system.Parameters[0].Query.Items[index], actualLoop.Bindings[index]
		if item.Mode != expected.Mode || item.ComponentType != componentTypes[index] || binding.Index != index || binding.Mode != expected.Mode || binding.ComponentType != componentTypes[index] || binding.Declaration.ID != expected.BindingID || binding.Declaration.Range != expected.BindingRange {
			t.Fatal("original ordered component roles or tuple bindings differ")
		}
	}
	value := actualLoop.Statements[0].Value
	if value == nil || value.Kind != "fieldAssignment" || value.Type != "i32" || value.FlowType != "i32" || value.Operator != scanner.TokenToString(assignmentOperator) || value.Range != rangeOf(expression) || value.OperatorRange == nil || *value.OperatorRange != rangeOf(binary.OperatorToken) || value.Target == nil || value.Value == nil {
		t.Fatal("original same-i32 assignment differs")
	}
	target, rhs := value.Target, value.Value
	matchesFieldRead := func(actual *arrayGenericExpression, expected fieldOracle) bool {
		return actual.Kind == "fieldAccess" && actual.Type == "i32" && actual.FlowType == "i32" && actual.Property == expected.FieldID && actual.Range == *expected.Access && actual.NameRange != nil && *actual.NameRange == *expected.NameRange && actual.Receiver != nil && actual.Receiver.Binding == expected.BindingID && actual.Receiver.Range == *expected.Receiver
	}
	if arithmetic != nil {
		right := rhs
		if !compound {
			if rhs.Kind != "binary" || rhs.Type != "i32" || rhs.FlowType != "i32" || rhs.Operator != operator || rhs.Range != arithmetic.Range || rhs.OperatorRange == nil || *rhs.OperatorRange != arithmetic.Operator || rhs.Left == nil || rhs.Right == nil {
				t.Fatal("original i32 arithmetic facts differ")
			}
			right, rhs = rhs.Right, rhs.Left
		}
		if arithmetic.RightField != nil {
			if !matchesFieldRead(right, *arithmetic.RightField) {
				t.Fatal("original right i32 field Symbol differs")
			}
		} else if right.Kind != "numericLiteral" || right.Type != "i32" || right.FlowType != "i32" || right.Range != *arithmetic.Literal || right.Token != arithmetic.Token || right.Decimal != arithmetic.Decimal {
			t.Fatal("original exact i32 literal facts differ")
		}
	}
	if target.Kind != "fieldTarget" || target.Type != "i32" || target.Property != fields[0].FieldID || target.Range != *fields[0].Access || target.NameRange == nil || *target.NameRange != *fields[0].NameRange || target.Receiver == nil || target.Receiver.Binding != fields[0].BindingID || target.Receiver.Range != *fields[0].Receiver || !compound && !matchesFieldRead(rhs, fields[1]) {
		t.Fatal("original destination/source field and operand Symbol relationships differ")
	}
	t.Logf("actual complete public v6 i32 field assignment packet=%dB; Source/VM/native/device execution=false", output.Len())
}

func TestSystemQueryI32FieldCopyBoundaries38q(t *testing.T) {
	original, err := os.ReadFile("testdata/system-query-v6/i32-field-copy.ts")
	if err != nil {
		t.Fatal(err)
	}
	const copyStatement = "dst.n = src.n;"
	for _, sample := range []struct {
		name, statement, old, replacement, suffix, detail string
		diagnostic                                        int
	}{
		{name: "read-write", statement: "src.n = dst.n;", diagnostic: 2540},
		{name: "declared-readonly", statement: copyStatement, old: "pad: f32 = 0; n: i32 = 0;", replacement: "pad: f32 = 0; readonly n: i32 = 0;", diagnostic: 2540},
		{name: "mixed-source", statement: copyStatement, old: "class CopySource { n: i32", replacement: "class CopySource { n: f32", detail: "Query assignment requires same-type f32/f64 operands"},
		{name: "mixed-target", statement: copyStatement, old: "pad: f32 = 0; n: i32 = 0;", replacement: "pad: f32 = 0; n: f32 = 0;", detail: "Query assignment requires same-type f32/f64 operands"},
		{name: "division-compound", statement: "dst.n /= src.n;", detail: "supported direct i32 field assignment"},
		{name: "nested-compound", statement: "dst.n = (dst.n -= src.n);", detail: "supported direct i32 field assignment"},
		{name: "grouped-compound", statement: "dst.n *= (src.n);", detail: "supported direct i32 field assignment"},
		{name: "mixed-compound", statement: "dst.n += dst.pad;", detail: "supported direct i32 field assignment"},
		{name: "compound-overflow", statement: "dst.n *= 2147483648;", detail: "exact literal outside scalar integer domain"},
		{name: "read-compound", statement: "src.n -= dst.n;", diagnostic: 2540},
		{name: "readonly-compound", statement: "dst.n *= src.n;", old: "pad: f32 = 0; n: i32 = 0;", replacement: "pad: f32 = 0; readonly n: i32 = 0;", diagnostic: 2540},
		{name: "grouped-literal", statement: "dst.n = (7);", detail: "Query literal requires original floating-point context"},
		{name: "literal-overflow", statement: "dst.n = 2147483648;", detail: "exact literal outside scalar integer domain"},
		{name: "read-literal", statement: "src.n = 7;", diagnostic: 2540},
		{name: "readonly-literal", statement: "dst.n = 7;", old: "pad: f32 = 0; n: i32 = 0;", replacement: "pad: f32 = 0; readonly n: i32 = 0;", diagnostic: 2540},
		{name: "division-fields", statement: "dst.n = src.n / dst.n;", detail: "direct same-type i32 field arithmetic"},
		{name: "local", statement: "const value: i32 = src.n; dst.n = value;", detail: "Query local initializer must preserve f32/f64 width"},
		{name: "helper", statement: "dst.n = pick(src);", suffix: "\nfunction pick(value: Read<CopySource>): i32 { return value.n; }\n", detail: "scalar helper requires native f32/f64 return and at most32 scalar parameters"},
		{name: "read-add", statement: "src.n = dst.n + 1;", diagnostic: 2540},
		{name: "readonly-add", statement: "dst.n = src.n + 1;", old: "pad: f32 = 0; n: i32 = 0;", replacement: "pad: f32 = 0; readonly n: i32 = 0;", diagnostic: 2540},
		{name: "mixed-add", statement: "dst.n = src.n + 1;", old: "class CopySource { n: i32", replacement: "class CopySource { n: f32", detail: "Query binary must preserve same-width f32/f64 operands"},
		{name: "add-overflow-literal", statement: "dst.n = src.n + 2147483648;", detail: "exact literal outside scalar integer domain"},
		{name: "grouped-right-field", statement: "dst.n = src.n * (dst.n);", detail: "direct same-type i32 field arithmetic"},
		{name: "mixed-right-field", statement: "dst.n = src.n + dst.pad;", detail: "direct same-type i32 field arithmetic"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			text := string(original)
			if strings.Count(text, copyStatement) != 1 {
				t.Fatal("the complete original copy Source differs")
			}
			text = strings.Replace(text, copyStatement, sample.statement, 1)
			if sample.old != "" {
				if strings.Count(text, sample.old) != 1 {
					t.Fatal("the original declaration selected for this boundary differs")
				}
				text = strings.Replace(text, sample.old, sample.replacement, 1)
			}
			text += sample.suffix
			r := request{SourceRoot: "/src", RootFile: "/src/main.ts"}
			r.Config.Strict, r.Config.NoEmit = true, true
			r.Declarations.Version = "minimal-arrays-v8"
			r.Declarations.Paths = []string{"/src/minimal-arrays-v8.d.ts", systemQueryProfilePath}
			r.Files = []inputFile{{Path: r.RootFile, Content: text}, {Path: "/src/minimal-arrays-v8.d.ts", Content: string(arrayGenericDeclarations)}, {Path: systemQueryProfilePath, Content: systemQueryDeclarations}}
			input := systemPublicRequest38c(t, r)
			directory := os.Getenv("TSFG_QUERY_I32_COPY_ROOT")
			if directory != "" {
				directory = filepath.Join(directory, "negative", sample.name)
			}
			save := commonProgramCaptureWriter(t, directory)
			save("source.ts", []byte(text))
			save("request.json", input)
			program, _, consumed, failure := newOwnedSystemProgram(r)
			if failure != nil || len(consumed) != len(r.Files) {
				t.Fatal("the complete boundary Program must own its original files", failure, consumed)
			}
			codes := systemDiagnosticCodes38c(t, program)
			raw, err := json.Marshal(codes)
			if err != nil {
				t.Fatal(err)
			}
			save("official-diagnostics.json", append(raw, '\n'))
			matched := sample.diagnostic == 0 && len(codes) == 0
			for _, code := range codes {
				matched = matched || sample.diagnostic != 0 && code == sample.diagnostic
			}
			if !matched {
				t.Fatal("the independent official diagnostic premise differs", sample.diagnostic, codes)
			}
			var output bytes.Buffer
			err = runFrontendCommand(t.Context(), []string{"--system-query-facts-io-v6"}, bytes.NewReader(input), &output)
			if err == nil {
				save("package.json", output.Bytes())
				t.Fatal("an unsupported i32 or readonly boundary produced a successful packet")
			}
			save("failure-output.bin", output.Bytes())
			var actual *arrayFactsFailure
			if !errors.As(err, &actual) {
				t.Fatal("the public boundary returned an unrelated error", err)
			}
			raw, encodeError := json.Marshal(actual)
			if encodeError != nil {
				t.Fatal(encodeError)
			}
			save("failure.json", append(raw, '\n'))
			if output.Len() != 0 {
				t.Fatal("a rejected public boundary emitted partial facts", err, output.Len())
			}
			if sample.diagnostic == 0 {
				if actual.Code != "r03-array-facts-capability" || !strings.Contains(actual.Detail, sample.detail) {
					t.Fatal("the specific compiler capability boundary differs", err)
				}
			} else {
				matched = false
				for _, diagnostic := range actual.Diagnostics {
					matched = matched || int(diagnostic.UpstreamCode) == sample.diagnostic && diagnostic.File == r.RootFile
				}
				if actual.Code != "r03-array-facts-types" || !matched {
					t.Fatal("the public boundary did not preserve the official readonly diagnostic", err)
				}
			}
			t.Logf("actual original public Query refusal %s: %v", sample.name, err)
		})
	}
}

// The official oracle establishes shared write intent, not an effects/conflict
// verdict. The two-system packet is consumed by the independent compiler test.
func TestSystemQueryI32FieldCopyConflict38q(t *testing.T) {
	original, err := os.ReadFile("testdata/system-query-v6/i32-field-copy-conflict.ts")
	if err != nil {
		t.Fatal(err)
	}
	text := string(original)
	r := request{SourceRoot: "/src", RootFile: "/src/main.ts"}
	r.Config.Strict, r.Config.NoEmit = true, true
	r.Declarations.Version = "minimal-arrays-v8"
	r.Declarations.Paths = []string{"/src/minimal-arrays-v8.d.ts", systemQueryProfilePath}
	r.Files = []inputFile{{Path: r.RootFile, Content: text}, {Path: "/src/minimal-arrays-v8.d.ts", Content: string(arrayGenericDeclarations)}, {Path: systemQueryProfilePath, Content: systemQueryDeclarations}}
	input := systemPublicRequest38c(t, r)
	directory := os.Getenv("TSFG_QUERY_I32_COPY_ROOT")
	if directory != "" {
		directory = filepath.Join(directory, "conflict")
	}
	save := commonProgramCaptureWriter(t, directory)
	save("source.ts", original)
	save("request.json", input)
	program, _, consumed, failure := newOwnedSystemProgram(r)
	if failure != nil || len(consumed) != len(r.Files) {
		t.Fatal("the complete two-system Program must own its original files", failure, consumed)
	}
	codes := systemDiagnosticCodes38c(t, program)
	raw, err := json.Marshal(codes)
	if err != nil {
		t.Fatal(err)
	}
	save("official-diagnostics.json", append(raw, '\n'))
	if len(codes) != 0 {
		t.Fatal("both original systems must pass all four official diagnostic groups", codes)
	}
	file := program.GetSourceFile(r.RootFile)
	check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
	t.Cleanup(release)
	rangeOf := func(node *ast.Node) span {
		return span{len(utf16.Encode([]rune(text[:scanner.SkipTrivia(text, node.Pos())]))), len(utf16.Encode([]rune(text[:node.End()])))}
	}
	identity := func(domain string, nameRange span) string {
		raw, err := json.Marshal(struct {
			SourcePath string `json:"sourcePath"`
			NameRange  span   `json:"nameRange"`
		}{r.RootFile, nameRange})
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
	bindingID := func(node *ast.Node) string { return identity("tsfg.array-facts.binding.v1", rangeOf(node.Name())) }
	type memberOracle struct {
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		SourcePath string `json:"sourcePath"`
		Range      span   `json:"range"`
		NameRange  span   `json:"nameRange"`
	}
	member := func(node *ast.Node) memberOracle {
		return memberOracle{node.Name().Text(), node.Kind.String(), r.RootFile, rangeOf(node), rangeOf(node.Name())}
	}
	type fieldOracle struct {
		Component    memberOracle `json:"component"`
		Field        memberOracle `json:"field"`
		FieldID      string       `json:"fieldId"`
		BindingID    string       `json:"bindingId"`
		BindingRange span         `json:"bindingRange"`
		Mode         string       `json:"mode"`
		Access       span         `json:"access"`
		Receiver     span         `json:"receiver"`
		NameRange    span         `json:"nameRange"`
	}
	type systemOracle struct {
		Declaration  memberOracle  `json:"declaration"`
		SystemID     string        `json:"systemId"`
		QueryBinding string        `json:"queryBinding"`
		QueryRange   span          `json:"queryRange"`
		Loop         span          `json:"loop"`
		Statement    span          `json:"statement"`
		Expression   span          `json:"expression"`
		Operator     span          `json:"operator"`
		Fields       []fieldOracle `json:"fields"`
	}
	members := []memberOracle{}
	if len(file.Statements.Nodes) != 6 || len(original) <= len(utf16.Encode([]rune(text))) {
		t.Fatal("the complete six-member Source and non-BMP UTF16 witness are required")
	}
	for index, name := range []string{"CopyDestination", "CopySource", "copyI32", "copyAgain", "unused", "Box"} {
		node := file.Statements.Nodes[index]
		if node.Name() == nil || node.Name().Text() != name {
			t.Fatal("original top-level membership differs", name)
		}
		members = append(members, member(node))
	}
	oracles := []systemOracle{}
	for _, function := range file.Statements.Nodes[2:4] {
		if function.Kind != ast.KindFunctionDeclaration || len(function.AsFunctionDeclaration().Parameters.Nodes) != 1 || len(function.Body().AsBlock().Statements.Nodes) != 1 {
			t.Fatal("one Query parameter and original loop required per system")
		}
		parameter := function.AsFunctionDeclaration().Parameters.Nodes[0]
		annotation := parameter.Type()
		if parameter.Name().Text() != "q" || annotation == nil || text[scanner.SkipTrivia(text, annotation.Pos()):annotation.End()] != "Query<[Write<CopyDestination>, Read<CopySource>]>" || check.GetTypeFromTypeNode(annotation).Flags()&checker.TypeFlagsObject == 0 {
			t.Fatal("the original ordered Write/Read component annotation differs")
		}
		loopNode := function.Body().AsBlock().Statements.Nodes[0]
		if loopNode.Kind != ast.KindForOfStatement {
			t.Fatal("the original system must contain its own for-of loop")
		}
		loop := loopNode.AsForInOrOfStatement()
		querySymbol := check.GetSymbolAtLocation(loop.Expression)
		if querySymbol == nil || len(querySymbol.Declarations) != 1 || querySymbol.Declarations[0] != parameter || loop.Initializer.Kind != ast.KindVariableDeclarationList || loop.Initializer.Flags&ast.NodeFlagsConst == 0 || loop.Statement.Kind != ast.KindBlock {
			t.Fatal("each loop must join its own original Query parameter and tuple")
		}
		declarations := loop.Initializer.AsVariableDeclarationList().Declarations.Nodes
		if len(declarations) != 1 || declarations[0].Name().Kind != ast.KindArrayBindingPattern || len(loop.Statement.AsBlock().Statements.Nodes) != 1 {
			t.Fatal("one complete tuple and copy statement required per system")
		}
		elements := declarations[0].Name().AsBindingPattern().Elements.Nodes
		statement := loop.Statement.AsBlock().Statements.Nodes[0]
		if len(elements) != 2 || statement.Kind != ast.KindExpressionStatement {
			t.Fatal("each original loop needs two bindings and one expression")
		}
		expression := statement.AsExpressionStatement().Expression
		if expression.Kind != ast.KindBinaryExpression || expression.AsBinaryExpression().OperatorToken.Kind != ast.KindEqualsToken {
			t.Fatal("both original operations must be simple field copies")
		}
		binary := expression.AsBinaryExpression()
		fields := []fieldOracle{}
		for index, access := range []*ast.Node{binary.Left, binary.Right} {
			component := file.Statements.Nodes[index]
			if component.Kind != ast.KindClassDeclaration || access.Kind != ast.KindPropertyAccessExpression || elements[index].Kind != ast.KindBindingElement {
				t.Fatal("original component/property/binding syntax differs")
			}
			properties := component.AsClassDeclaration().Members.Nodes
			if len(properties) != 2-index {
				t.Fatal("the complete destination/source field inventory differs")
			}
			field := properties[len(properties)-1]
			if field.Kind != ast.KindPropertyDeclaration || field.Name().Text() != "n" || field.Type() == nil || text[scanner.SkipTrivia(text, field.Type().Pos()):field.Type().End()] != "i32" || check.GetTypeFromTypeNode(field.Type()).Flags()&checker.TypeFlagsNumberLike == 0 || check.GetTypeAtLocation(access).Flags()&checker.TypeFlagsNumberLike == 0 {
				t.Fatal("the shared original field and each actual access must retain i32 typing")
			}
			receiver := access.AsPropertyAccessExpression().Expression
			receiverSymbol, fieldSymbol := check.GetSymbolAtLocation(receiver), check.GetSymbolAtLocation(access.Name())
			if receiver.Kind != ast.KindIdentifier || receiverSymbol == nil || len(receiverSymbol.Declarations) != 1 || receiverSymbol.Declarations[0] != elements[index] || fieldSymbol == nil || len(fieldSymbol.Declarations) != 1 || fieldSymbol.Declarations[0] != field {
				t.Fatal("accesses must join their own tuple Symbols and the same original component field Symbols")
			}
			mode := "write"
			if index == 1 {
				mode = "read"
			}
			fields = append(fields, fieldOracle{members[index], member(field), identity("tsfg.array-facts.field.v8", rangeOf(field.Name())), bindingID(elements[index]), rangeOf(elements[index]), mode, rangeOf(access), rangeOf(receiver), rangeOf(access.Name())})
		}
		oracles = append(oracles, systemOracle{member(function), bindingID(function), bindingID(parameter), rangeOf(parameter), rangeOf(loopNode), rangeOf(statement), rangeOf(expression), rangeOf(binary.OperatorToken), fields})
	}
	if oracles[0].SystemID == oracles[1].SystemID || oracles[0].QueryBinding == oracles[1].QueryBinding || oracles[0].Fields[0].BindingID == oracles[1].Fields[0].BindingID || oracles[0].Fields[0].FieldID != oracles[1].Fields[0].FieldID || oracles[0].Fields[1].FieldID != oracles[1].Fields[1].FieldID {
		t.Fatal("distinct systems/bindings must share the same original destination/source fields")
	}
	raw, err = json.Marshal(struct {
		SourceSHA256 string         `json:"sourceSha256"`
		SourceRange  span           `json:"sourceRange"`
		Members      []memberOracle `json:"members"`
		Systems      []systemOracle `json:"systems"`
	}{arrayFactsSHA(original), span{0, len(utf16.Encode([]rune(text)))}, members, oracles})
	if err != nil {
		t.Fatal(err)
	}
	save("official-oracle.json", append(raw, '\n'))
	var output bytes.Buffer
	if err := runFrontendCommand(t.Context(), []string{"--system-query-facts-io-v6"}, bytes.NewReader(input), &output); err != nil {
		save("failure-output.bin", output.Bytes())
		var failure *arrayFactsFailure
		if errors.As(err, &failure) {
			raw, encodeError := json.Marshal(failure)
			if encodeError != nil {
				t.Fatal(encodeError)
			}
			save("failure.json", append(raw, '\n'))
		}
		t.Fatal("the actual public two-system projection failed; no packet invented", err)
	}
	save("package.json", output.Bytes())
	var packet systemQueryPackage
	if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
		t.Fatal(err)
	}
	var expectedRequest systemQueryRequest
	if err := json.Unmarshal(input, &expectedRequest); err != nil {
		t.Fatal(err)
	}
	payload, err := arrayFactsCanonical(packet.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if packet.Family != "tsfg.system-query-facts-package-candidate" || packet.Version != 6 || packet.SchemaHash != expectedRequest.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.system-query.request.v6\x00"), input...)) || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.system-query.package.v6\x00"+packet.SchemaHash+"\x00"), payload...)) || len(packet.Payload.Systems) != 2 || len(packet.Payload.ScalarHelpers) != 0 {
		t.Fatal("complete v6 packet identity or two-system inventory differs")
	}
	p := packet.Payload.Program
	if p.SourceRoot != r.SourceRoot || p.RootFile != r.RootFile || p.PositionUnit != "utf16" || p.Config != expectedRequest.Input.Config || p.Target == nil || *p.Target != *expectedRequest.Input.Target || p.Declarations.Version != r.Declarations.Version || len(p.Declarations.Paths) != 2 || p.Declarations.Paths[0] != r.Declarations.Paths[0] || p.Declarations.Paths[1] != r.Declarations.Paths[1] || len(p.Files) != len(r.Files) || len(p.Diagnostics) != 0 {
		t.Fatal("complete original Program/context identity differs")
	}
	for _, expected := range r.Files {
		found := false
		for _, actual := range p.Files {
			found = found || actual.Path == expected.Path && actual.Content == expected.Content && actual.SHA256 == arrayFactsSHA([]byte(expected.Content)) && actual.ByteLength == len([]byte(expected.Content)) && actual.UTF16Length == len(utf16.Encode([]rune(expected.Content)))
		}
		if !found {
			t.Fatal("the complete original Source/context inventory was changed", expected.Path)
		}
	}
	for _, expected := range members {
		count := 0
		for _, actual := range packet.Payload.Nodes {
			if actual.SourcePath == r.RootFile && actual.Kind == expected.Kind && actual.Range == expected.Range {
				count++
			}
		}
		if count != 1 {
			t.Fatal("original top-level AST membership differs", expected.Name)
		}
	}
	componentTypes := [2]string{}
	for index, expected := range oracles[0].Fields {
		for _, actual := range packet.Payload.Types {
			if actual.Name == expected.Component.Name && actual.SourcePath == r.RootFile && actual.DeclarationRange != nil && *actual.DeclarationRange == expected.Component.Range && actual.NameRange != nil && *actual.NameRange == expected.Component.NameRange && actual.NominalKey != nil && actual.NominalKey.Category == "component" && actual.Fields != nil {
				for _, field := range *actual.Fields {
					if field.ID == expected.FieldID && field.Name == "n" && field.Type == "i32" && !field.Readonly && field.Origin.Source == r.RootFile && field.Origin.Start == expected.Field.Range.Start && field.Origin.End == expected.Field.Range.End {
						componentTypes[index] = actual.ID
					}
				}
			}
		}
		if componentTypes[index] == "" {
			t.Fatal("the shared original component/i32 field identity differs")
		}
	}
	for _, expected := range oracles {
		var system *systemQueryFunction
		for index := range packet.Payload.Systems {
			if packet.Payload.Systems[index].Declaration.ID == expected.SystemID {
				system = &packet.Payload.Systems[index]
			}
		}
		if system == nil || system.Declaration.Range != expected.Declaration.Range || len(system.Parameters) != 1 || system.Parameters[0].Binding.ID != expected.QueryBinding || system.Parameters[0].Query == nil || len(system.Parameters[0].Query.Items) != 2 || len(system.Loops) != 1 {
			t.Fatal("both actual systems must retain their own original Query/loop identities")
		}
		loop := system.Loops[0]
		if loop.Range != expected.Loop || loop.QueryBinding != expected.QueryBinding || len(loop.Bindings) != 2 || len(loop.LocalBindings) != 0 || len(loop.Statements) != 1 || loop.Statements[0].Kind != "expression" || loop.Statements[0].Range != expected.Statement {
			t.Fatal("an original system loop/copy statement was changed")
		}
		for index, field := range expected.Fields {
			item, binding := system.Parameters[0].Query.Items[index], loop.Bindings[index]
			if item.Mode != field.Mode || item.ComponentType != componentTypes[index] || item.Component.ID != bindingID(file.Statements.Nodes[index]) || binding.Index != index || binding.Mode != field.Mode || binding.ComponentType != componentTypes[index] || binding.Declaration.ID != field.BindingID || binding.Declaration.Range != field.BindingRange {
				t.Fatal("both systems must share the original components with their own Write/Read bindings")
			}
		}
		value := loop.Statements[0].Value
		if value == nil || value.Kind != "fieldAssignment" || value.Type != "i32" || value.FlowType != "i32" || value.Operator != "=" || value.Range != expected.Expression || value.OperatorRange == nil || *value.OperatorRange != expected.Operator || value.Target == nil || value.Value == nil {
			t.Fatal("both systems must retain their original same-i32 simple assignments")
		}
		target, rhs := value.Target, value.Value
		if target.Kind != "fieldTarget" || target.Type != "i32" || target.Property != expected.Fields[0].FieldID || target.Range != expected.Fields[0].Access || target.NameRange == nil || *target.NameRange != expected.Fields[0].NameRange || target.Receiver == nil || target.Receiver.Binding != expected.Fields[0].BindingID || target.Receiver.Range != expected.Fields[0].Receiver || rhs.Kind != "fieldAccess" || rhs.Type != "i32" || rhs.FlowType != "i32" || rhs.Property != expected.Fields[1].FieldID || rhs.Range != expected.Fields[1].Access || rhs.NameRange == nil || *rhs.NameRange != expected.Fields[1].NameRange || rhs.Receiver == nil || rhs.Receiver.Binding != expected.Fields[1].BindingID || rhs.Receiver.Range != expected.Fields[1].Receiver {
			t.Fatal("each original copy must retain its own operand Symbols and shared component field identities")
		}
	}
	t.Logf("actual complete public v6 two-system packet=%dB; effects/conflict/Source/VM/native/device execution not evaluated", output.Len())
}
