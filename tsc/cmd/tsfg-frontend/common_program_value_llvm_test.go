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

// These are compiler-data fixtures for a separate formal LLVM consumer. The
// official Program is inspected before the public producer; no Source executes.
func TestCommonProgramValueLLVM28(t *testing.T) {
	const delta = "@tsfgValue\nclass Delta { n: i32 = 0; }\n"
	const nested = "@tsfgValue\nclass Nested { inner: Delta = new Delta(); tag: i32 = 0; }\n"
	const padded = "@tsfgValue\nclass Padded { flag: bool = true; n: i64 = 7; }\n"
	const constructed = "@tsfgValue\nclass Constructed { n: i32 = 17; guard: i32 = 23; }\n"
	type sample struct {
		name, target, extra, body string
		diagnosticCode            int
		fieldMutations            map[string]string
		constructedType           string
		newSites                  int
		catchControl              string
		orderedCalls              []string
	}
	cases := []sample{
		{name: "value-copy", target: "valueCopy", body: "export function valueCopy(d: Delta): Delta { const copy: Delta = d; copy.n = 7; return copy; }"},
		{name: "copy-original", target: "valueCopyOriginal", body: "export function valueCopyOriginal(d: Delta): i32 { const copy: Delta = d; copy.n = 7; return d.n; }"},
		{name: "nested-read", target: "nestedRead", extra: nested, body: "export function nestedRead(d: Nested): i32 { return d.inner.n; }"},
		{name: "nested-copy", target: "nestedCopy", extra: nested, body: "export function nestedCopy(d: Nested): Nested { const copy: Nested = d; copy.inner.n = 7; copy.tag = 9; return copy; }"},
		{name: "value-equal", target: "valueEqual", extra: nested, body: "export function valueEqual(a: Nested, b: Nested): bool { return a === b; }"},
		{name: "value-not-equal", target: "valueNotEqual", extra: nested, body: "export function valueNotEqual(a: Nested, b: Nested): bool { return a !== b; }"},
		{name: "value-call", target: "valueCall", body: "export function valueCall(d: Delta): i32 { return valueOrdinary(d); }"},
		{name: "value-void-call", target: "valueVoidCall", extra: "function touch(d: Delta): void { d.n = 7; }\n", body: "export function valueVoidCall(d: Delta): i32 { touch(d); return d.n; }"},
		{name: "managed-catch-control", target: "catchManaged", catchControl: "managed", extra: "class Box { n: i32 = 0; }\nfunction failManaged(): i32 { throw new Box(); }\n", body: "export function catchManaged(): i32 { try { return failManaged(); } catch (caught) { return caught as i32; } }"},
		{name: "native-catch-control", target: "catchNative", catchControl: "native", extra: "class Box { n: i32 = 0; }\nfunction failNative(): i32 { throw 7; }\n", body: "export function catchNative(): i32 { try { return failNative(); } catch (caught) { return caught as i32; } }"},
		{name: "managed-ordered-roots", target: "orderedRoots", orderedCalls: []string{"makeReceiver", "makeArgument", "consume"}, extra: "class RootReceiver { n: i32 = 0; }\nfunction makeReceiver(): RootReceiver { return new RootReceiver(); }\nfunction makeArgument(): i32[] { return [0]; }\nfunction consume(receiver: RootReceiver, array: i32[]): i32 { return receiver.n + array[0]; }\n", body: "export function orderedRoots(): i32 { return consume(makeReceiver(), makeArgument()); }"},
		{name: "written-catch-control", target: "catchWritten", catchControl: "written", extra: "class Box { n: i32 = 0; }\n", body: "export function catchWritten(): i32 { try { throw 7; } catch (caught) { caught = new Box(); return caught as i32; } }"},
		{name: "value-branch", target: "valueBranch", body: "export function valueBranch(d: Delta, flag: bool): Delta { if (flag) { const copy: Delta = d; copy.n = 4; return copy; } return d; }"},
		{name: "value-loop", target: "valueLoop", body: "export function valueLoop(d: Delta, flag: bool): i32 { while (flag) { d.n = 7; flag = false; } return d.n; }"},
		{name: "value-loop-copy", target: "valueLoopCopy", body: "export function valueLoopCopy(d: Delta, run: bool, again: bool): Delta { let saved: Delta = d; while (run) { const copy: Delta = d; if (again) { saved = copy; } d.n = 9; run = again; again = false; } return saved; }"},
		{name: "value-loop-receiver", target: "valueLoopReceiver", extra: "function mark(x: Delta): i32 { return 7; }\n", body: "export function valueLoopReceiver(d: Delta, run: bool, again: bool): i32 { let current: Delta = d; while (run) { current.n = mark(current = d); run = again; again = false; } return current.n; }"},
		{name: "nested-loop-copy", target: "nestedLoopCopy", extra: nested, body: "export function nestedLoopCopy(d: Nested, run: bool, again: bool): Nested { let saved: Nested = d; while (run) { const copy: Nested = d; let inner: bool = true; while (inner) { if (again) { saved = copy; } copy.inner.n = 7; copy.tag = 9; inner = false; } d.inner.n = 4; d.tag = 5; run = again; again = false; } return saved; }"},
		{name: "value-loop-call", target: "valueLoopCall", extra: "function relay(d: Delta): Delta { return d; }\n", body: "export function valueLoopCall(d: Delta, run: bool, again: bool): Delta { let saved: Delta = d; while (run) { saved = relay(d); d.n = 9; run = again; again = false; } return saved; }"},
		{name: "value-i32-arithmetic", target: "valueI32Arithmetic", body: "export function valueI32Arithmetic(d: Delta, a: i32, count: i32, choose: bool): i32 { let x: i32 = +d.n; x = -x; x = ~x; x = (x + a) - (x * a); if (choose) { x = x / a; } else { x = x % a; } x = ((x << count) ^ (x >> count)) | (x >>> count); x = x & a; if (!choose) { if (x < a) { return x; } if (x <= a) { return x; } } else { if (x > a) { return x; } if (x >= a) { return x; } } return x; }"},
		{name: "value-u32-arithmetic", target: "valueU32Arithmetic", extra: "@tsfgValue\nclass Unsigned { n: u32 = 0; }\n", body: "export function valueU32Arithmetic(d: Unsigned, a: u32, choose: bool): u32 { let x: u32 = +d.n; x = -x; x = ~x; x = (x + a) - (x * a); if (choose) { x = x / a; } else { x = x % a; } x = (x & a) | (x ^ a); if (!choose) { if (x < a) { return x; } if (x <= a) { return x; } } else { if (x > a) { return x; } if (x >= a) { return x; } } return x; }"},
		{name: "value-floating-arithmetic", target: "valueF32Arithmetic", extra: "@tsfgValue\nclass Floating { single: f32 = 0.0; wide: f64 = -0.0; }\nexport function valueF64Arithmetic(d: Floating, a: f64, choose: bool): f64 { let x: f64 = +d.wide; x = -x; x = (x + a) - (x * a); if (choose) { x = x / a; } else { x = x % a; } if (x < a) { return x; } if (x <= a) { return x; } if (x > a) { return x; } if (x >= a) { return x; } return x; }\n", body: "export function valueF32Arithmetic(d: Floating, a: f32, choose: bool): f32 { let x: f32 = +d.single; x = -x; x = (x + a) - (x * a); if (choose) { x = x / a; } else { x = x % a; } if (x < a) { return x; } if (x <= a) { return x; } if (x > a) { return x; } if (x >= a) { return x; } return x; }"},
		{name: "value-floating-copy-equal", target: "valueFloatingEqual", extra: "@tsfgValue\nclass Floating { single: f32 = 0.0; wide: f64 = -0.0; }\nexport function valueFloatingCopy(d: Floating): Floating { return d; }\n", body: "export function valueFloatingEqual(left: Floating, right: Floating): bool { return left === right; }"},
		{name: "value-recursive", target: "valueRecursive", body: "export function valueRecursive(d: Delta): i32 { return valueRecursive(d); }"},
		{name: "value-mutual-recursive", target: "valueMutualA", extra: "function valueMutualB(d: Delta, stop: bool): i32 { if (stop) { return d.n; } return valueMutualA(d, true); }\nclass Box { n: i32 = 0; }\nfunction allocating(): i32 { const box: Box = new Box(); return box.n; }\nexport function valueRecursiveGc(d: Delta, stop: bool): i32 { if (stop) { const prior: i32 = valueRecursiveGc(d, false); return allocating() + prior; } return d.n; }\n", body: "export function valueMutualA(d: Delta, stop: bool): i32 { if (stop) { return d.n; } return valueMutualB(d, true); }"},
		{name: "value-recursive-aggregate", target: "valueRecursiveAggregate", extra: "@tsfgValue\nclass RecursiveFloating { n: i32 = 0; wide: f64 = -0.0; }\n", body: "export function valueRecursiveAggregate(d: RecursiveFloating, stop: bool): RecursiveFloating { const copy: RecursiveFloating = d; copy.n = 7; if (stop) { return copy; } const result: RecursiveFloating = valueRecursiveAggregate(copy, true); result.n = 9; return result; }"},
		{name: "value-bottom-normal", target: "mixedBottom", extra: "function mutualBottomB(d: Delta): i32 { return mutualBottomA(d); }\nexport function mutualBottomA(d: Delta): i32 { return mutualBottomB(d); }\nclass Box { n: i32 = 0; }\nfunction allocating(): i32 { const box: Box = new Box(); return box.n; }\nexport function bottomManaged(d: Delta): i32 { const prior: i32 = mutualBottomA(d); return allocating() + prior; }\n", body: "export function mixedBottom(d: Delta, run: bool): i32 { if (run) { return mutualBottomA(d); } return d.n; }"},
		{name: "value-numeric-presence", target: "valueNumericMaybe", extra: "function keep(x: i32): i32 { return x; }\nexport function valueNumericOnlyUndefined(d: Delta): i32 { const u: i32 = undefined as unknown as i32; return -u; }\n", body: "export function valueNumericMaybe(d: Delta, b: bool): i32 { if (b) { d.n = undefined as unknown as i32; } const alias: i32 = d.n as i32; return keep(alias) + 7; }"},
		{name: "value-numeric-absence-call", target: "valueAbsenceReturn", extra: "function keepUndefined(): i32 { return undefined as unknown as i32; }\nexport function valueAbsenceConsume(d: Delta): i32 { const u: i32 = keepUndefined(); return -u; }\n", body: "export function valueAbsenceReturn(d: Delta): i32 { const u: i32 = keepUndefined(); return u as i32; }"},
		{name: "value-field-updates", target: "valueCompoundRebind",
			extra: "function mark(x: Delta): i32 { return x.n; }\n" +
				"export function valueFieldPostfix(d: Delta): i32 { return d.n++; }\n" +
				"export function valueFieldPrefix(d: Delta): i32 { return --d.n; }\n" +
				"export function valueCompoundRhsTrap(d: Delta): i32 { const absent: i32 = undefined as unknown as i32; return d.n += -absent; }\n",
			body:           "export function valueCompoundRebind(d: Delta, replacement: Delta): i32 { let current: Delta = d; return current.n -= mark(current = replacement); }",
			fieldMutations: map[string]string{"valueCompoundRebind": "-=", "valueFieldPostfix": "++", "valueFieldPrefix": "--", "valueCompoundRhsTrap": "+="}},
		{name: "value-implicit-construction", target: "valueConstruct", constructedType: "Constructed", newSites: 3,
			extra: constructed + "export function valueConstructIndependent(): i32 { const first: Constructed = new Constructed(); const second: Constructed = new Constructed(); first.n = 41; return second.n; }\n",
			body:  "export function valueConstruct(): Constructed { return new Constructed(); }"},
		{name: "value-loop-construction", target: "valueConstructLoop", constructedType: "Constructed", newSites: 1,
			extra: constructed, body: "export function valueConstructLoop(run: bool, again: bool): i32 { let result: i32 = 0; while (run) { const current: Constructed = new Constructed(); result = current.n + current.guard; current.n = 41; run = again; again = false; } return result; }"},
		{name: "gc-callee", target: "valueGcCall", extra: "class Box { n: i32 = 0; }\nfunction allocating(): i32 { const box: Box = new Box(); return box.n; }\n", body: "export function valueGcCall(d: Delta): i32 { return allocating() + d.n; }"},
		{name: "empty-uninitialized", target: "emptyRead", extra: "@tsfgValue\nclass Empty { n: i32; }\n", body: "export function emptyRead(e: Empty): i32 { return e.n; }", diagnosticCode: 2564},
		{name: "empty-asserted", target: "emptyAssertedRead", extra: "@tsfgValue\nclass Empty { n!: i32; }\n", body: "export function emptyAssertedRead(e: Empty): i32 { return e.n; }"},
		{name: "poison-direct", target: "poisonWrite", body: "export function poisonWrite(d: Delta): i32 { d.n = undefined as i32; return d.n; }", diagnosticCode: 2352},
		{name: "poison-unknown", target: "poisonUnknownWrite", body: "export function poisonUnknownWrite(d: Delta): i32 { d.n = undefined as unknown as i32; return d.n; }"},
		{name: "padded-equal", target: "paddedEqual", extra: padded, body: "export function paddedEqual(a: Padded, b: Padded): bool { return a === b; }"},
	}
	for _, sample := range cases {
		t.Run(sample.name, func(t *testing.T) {
			text := "// SPDX-License-Identifier: Apache-2.0\n// 😀 Complete official value Program and original UTF16.\n" + delta + sample.extra +
				"export function valueOrdinary(d: Delta): i32 { return d.n; }\n" + sample.body + "\n" +
				"export function leftKernel(x: i32): i32 { return x; }\nexport function rightKernel(x: i32): i32 { return x; }\n"
			directory := ""
			if root := os.Getenv("TSFG_VALUE_LLVM_CAPTURE_ROOT"); root != "" {
				directory = filepath.Join(root, sample.name)
			}
			save := commonProgramCaptureWriter(t, directory)
			save("source.ts", []byte(text))
			files := map[string]string{"/src/main.ts": text, "/src/minimal-arrays-v8.d.ts": string(arrayGenericDeclarations)}
			program := compiler.NewProgram(compiler.ProgramOptions{Config: &tsoptions.ParsedCommandLine{ParsedConfig: &core.ParsedOptions{FileNames: []string{"/src/main.ts", "/src/minimal-arrays-v8.d.ts"}, CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, NoEmit: core.TSTrue, Strict: core.TSTrue, Target: core.ScriptTargetESNext}}}, Host: compiler.NewCompilerHost("/src", vfstest.FromMap(files, true), "/src", nil, nil), SingleThreaded: core.TSTrue})
			diagnostics := []map[string]interface{}{}
			for _, group := range []struct {
				name string
				rows []*ast.Diagnostic
			}{{"syntax", program.GetSyntacticDiagnostics(t.Context(), nil)}, {"semantic", program.GetSemanticDiagnostics(t.Context(), nil)}, {"program", program.GetProgramDiagnostics()}, {"global", program.GetGlobalDiagnostics(t.Context())}} {
				for _, item := range group.rows {
					diagnostics = append(diagnostics, map[string]interface{}{"group": group.name, "upstreamCode": int(item.Code()), "start": item.Pos(), "end": item.End()})
				}
			}
			encode := func(name string, value interface{}) {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				save(name, append(raw, '\n'))
			}
			encode("official-diagnostics.json", diagnostics)
			if sample.diagnosticCode == 0 && len(diagnostics) != 0 || sample.diagnosticCode != 0 &&
				!slices.ContainsFunc(diagnostics, func(row map[string]interface{}) bool { return row["upstreamCode"] == sample.diagnosticCode }) {
				t.Fatal("official Source diagnostic outcome differs", diagnostics)
			}
			file := program.GetSourceFile("/src/main.ts")
			check, release := program.GetTypeCheckerForFileExclusive(t.Context(), file)
			defer release()
			anchor := func(node *ast.Node) span {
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
			bindingIdentity := func(name *ast.Node) string {
				return identity("tsfg.array-facts.binding.v1", struct {
					SourcePath string `json:"sourcePath"`
					NameRange  span   `json:"nameRange"`
				}{"/src/main.ts", anchor(name)})
			}
			type declaration struct {
				name   string
				node   *ast.Node
				kind   string
				fields []*ast.Node
			}
			classes := []declaration{}
			functions := []*ast.Node{}
			for _, node := range file.Statements.Nodes {
				if node.Kind == ast.KindClassDeclaration {
					kind := "reference"
					if node.Modifiers() != nil {
						for _, modifier := range node.Modifiers().Nodes {
							if modifier.Kind == ast.KindDecorator {
								symbol := check.GetSymbolAtLocation(modifier.AsDecorator().Expression)
								if symbol == nil || symbol.Name != "tsfgValue" || len(symbol.Declarations) != 1 || ast.GetSourceFileOfNode(symbol.Declarations[0]).FileName() != "/src/minimal-arrays-v8.d.ts" {
									t.Fatal("original value marker Symbol differs")
								}
								kind = "value"
							}
						}
					}
					fields := []*ast.Node{}
					for _, member := range node.Members() {
						if member.Kind == ast.KindPropertyDeclaration {
							fields = append(fields, member)
						}
					}
					classes = append(classes, declaration{node.Name().Text(), node, kind, fields})
				} else if node.Kind == ast.KindFunctionDeclaration {
					functions = append(functions, node)
				}
			}
			functionRows := []map[string]interface{}{}
			classRows := []map[string]interface{}{}
			bindingRows := map[*ast.Symbol]map[string]interface{}{}
			type constructionInitializer struct {
				Name        string `json:"name"`
				Field       span   `json:"field"`
				Initializer span   `json:"initializer"`
				Text        string `json:"text"`
			}
			type constructionSite struct {
				Function    string `json:"function"`
				Range       span   `json:"range"`
				CalleeRange span   `json:"calleeRange"`
				LoopRange   *span  `json:"loopRange,omitempty"`
			}
			var constructedClass *ast.Node
			initializers := []constructionInitializer{}
			constructionSites := []constructionSite{}
			type fieldMutation struct {
				Kind            string `json:"kind"`
				Operator        string `json:"operator"`
				Range           span   `json:"range"`
				OperatorRange   span   `json:"operatorRange"`
				TargetRange     span   `json:"targetRange"`
				NameRange       span   `json:"nameRange"`
				ReceiverRange   span   `json:"receiverRange"`
				ReceiverBinding string `json:"receiverBinding"`
				FieldRange      span   `json:"fieldRange"`
				RightRange      *span  `json:"rightRange,omitempty"`
				Prefix          *bool  `json:"prefix,omitempty"`
			}
			mutations := map[string]fieldMutation{}
			callOrder := []map[string]interface{}{}
			for _, fn := range functions {
				symbol := check.GetSymbolAtLocation(fn.Name())
				signatures := check.GetSignaturesOfType(check.GetTypeAtLocation(fn.Name()), 0)
				if symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != fn || len(signatures) != 1 || signatures[0].Declaration() != fn {
					t.Fatal("official function Symbol/signature differs")
				}
				id := identity("tsfg.array-facts.function.v8", struct {
					SourcePath       string `json:"sourcePath"`
					DeclarationRange span   `json:"declarationRange"`
				}{"/src/main.ts", anchor(fn)})
				parameters := []map[string]interface{}{}
				for _, parameter := range fn.AsFunctionDeclaration().Parameters.Nodes {
					ps := check.GetSymbolAtLocation(parameter.Name())
					if ps == nil || len(ps.Declarations) != 1 || ps.Declarations[0] != parameter {
						t.Fatal("original parameter Symbol differs")
					}
					pid := bindingIdentity(parameter.Name())
					row := map[string]interface{}{"id": pid, "name": parameter.Name().Text(), "range": anchor(parameter), "nameRange": anchor(parameter.Name()), "typeText": text[scanner.SkipTrivia(text, parameter.Type().Pos()):parameter.Type().End()]}
					parameters = append(parameters, row)
					bindingRows[ps] = row
				}
				functionRows = append(functionRows, map[string]interface{}{"name": fn.Name().Text(), "id": id, "range": anchor(fn), "nameRange": anchor(fn.Name()), "returnTypeText": text[scanner.SkipTrivia(text, fn.Type().Pos()):fn.Type().End()], "parameters": parameters})
				if len(sample.orderedCalls) > 0 && fn.Name().Text() == sample.target {
					statements := fn.Body().AsBlock().Statements.Nodes
					if len(statements) != 1 || statements[0].Kind != ast.KindReturnStatement || statements[0].AsReturnStatement().Expression.Kind != ast.KindCallExpression {
						t.Fatal("official ordered root target must retain its single returned call")
					}
					outer := statements[0].AsReturnStatement().Expression
					if len(outer.AsCallExpression().Arguments.Nodes) != 2 {
						t.Fatal("official ordered call must retain its two arguments")
					}
					for index, node := range []*ast.Node{outer.AsCallExpression().Arguments.Nodes[0], outer.AsCallExpression().Arguments.Nodes[1], outer} {
						if node.Kind != ast.KindCallExpression || node.AsCallExpression().Expression.Text() != sample.orderedCalls[index] {
							t.Fatal("official receiver, array, and consume call order differs")
						}
						declaration := check.GetResolvedSignature(node).Declaration()
						callOrder = append(callOrder, map[string]interface{}{"name": sample.orderedCalls[index], "range": anchor(node), "targetRange": anchor(declaration), "calleeRange": anchor(node.AsCallExpression().Expression)})
					}
				}
				if expected, ok := sample.fieldMutations[fn.Name().Text()]; ok {
					statements := fn.Body().AsBlock().Statements.Nodes
					returned := statements[len(statements)-1]
					if returned.Kind != ast.KindReturnStatement || returned.AsReturnStatement().Expression == nil {
						t.Fatal("official field mutation must be returned")
					}
					expression := returned.AsReturnStatement().Expression
					row := fieldMutation{Range: anchor(expression)}
					var target *ast.Node
					switch expression.Kind {
					case ast.KindBinaryExpression:
						binary := expression.AsBinaryExpression()
						if !ast.IsCompoundAssignmentOperator(binary.OperatorToken.Kind) {
							t.Fatal("official field mutation must retain the compound operator")
						}
						right := anchor(binary.Right)
						target = binary.Left
						row.Kind, row.Operator, row.OperatorRange, row.RightRange = "fieldAssignment", scanner.TokenToString(binary.OperatorToken.Kind), anchor(binary.OperatorToken), &right
					case ast.KindPrefixUnaryExpression, ast.KindPostfixUnaryExpression:
						prefix := expression.Kind == ast.KindPrefixUnaryExpression
						var operator ast.Kind
						start := scanner.SkipTrivia(text, expression.Pos())
						if prefix {
							unary := expression.AsPrefixUnaryExpression()
							target, operator = unary.Operand, unary.Operator
						} else {
							unary := expression.AsPostfixUnaryExpression()
							target, operator = unary.Operand, unary.Operator
							start = scanner.SkipTrivia(text, target.End())
						}
						token := scanner.TokenToString(operator)
						if operator != ast.KindPlusPlusToken && operator != ast.KindMinusMinusToken || text[start:start+len(token)] != token {
							t.Fatal("official update token differs")
						}
						position := len(utf16.Encode([]rune(text[:start])))
						row.Kind, row.Operator, row.OperatorRange, row.Prefix = "fieldUpdate", token, span{position, position + len(token)}, &prefix
					default:
						t.Fatal("official property mutation AST missing")
					}
					if row.Operator != expected || target.Kind != ast.KindPropertyAccessExpression || check.GetTypeAtLocation(target).Flags()&checker.TypeFlagsNumberLike == 0 {
						t.Fatal("official property mutation operator or type differs")
					}
					receiver := target.AsPropertyAccessExpression().Expression
					field, binding := check.GetSymbolAtLocation(target.Name()), check.GetSymbolAtLocation(receiver)
					if receiver.Kind != ast.KindIdentifier || field == nil || binding == nil || len(field.Declarations) != 1 || len(binding.Declarations) != 1 {
						t.Fatal("official field mutation receiver and property Symbols differ")
					}
					declaration := field.Declarations[0]
					if declaration.Kind != ast.KindPropertyDeclaration || declaration.ModifierFlags()&ast.ModifierFlagsReadonly != 0 ||
						declaration.Type() == nil || text[scanner.SkipTrivia(text, declaration.Type().Pos()):declaration.Type().End()] != "i32" {
						t.Fatal("official field mutation must select the writable i32 declaration")
					}
					row.TargetRange, row.NameRange, row.ReceiverRange = anchor(target), anchor(target.Name()), anchor(receiver)
					row.ReceiverBinding, row.FieldRange = bindingIdentity(binding.Declarations[0].Name()), anchor(declaration)
					mutations[fn.Name().Text()] = row
				}
			}
			if len(mutations) != len(sample.fieldMutations) {
				t.Fatal("official field mutation selector inventory differs")
			}
			for _, class := range classes {
				fields := []map[string]interface{}{}
				for _, field := range class.fields {
					symbol := check.GetPropertyOfType(check.GetDeclaredTypeOfSymbol(check.GetSymbolAtLocation(class.node.Name())), field.Name().Text())
					if symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != field {
						t.Fatal("original field Symbol differs")
					}
					fields = append(fields, map[string]interface{}{"name": field.Name().Text(), "range": anchor(field), "nameRange": anchor(field.Name()), "typeText": text[scanner.SkipTrivia(text, field.Type().Pos()):field.Type().End()]})
				}
				classRows = append(classRows, map[string]interface{}{"name": class.name, "kind": class.kind, "range": anchor(class.node), "fields": fields})
				if class.name == sample.constructedType {
					if class.kind != "value" || ast.GetExtendsHeritageClauseElement(class.node) != nil || len(class.fields) != len(class.node.Members()) {
						t.Fatal("official fixed construction requires the original field-only value class")
					}
					constructedClass = class.node
					for _, field := range class.fields {
						initializer := field.Initializer()
						if initializer == nil || initializer.Kind != ast.KindNumericLiteral {
							t.Fatal("official fixed construction requires original numeric field initializers")
						}
						initializers = append(initializers, constructionInitializer{field.Name().Text(), anchor(field), anchor(initializer), text[scanner.SkipTrivia(text, initializer.Pos()):initializer.End()]})
					}
				}
			}
			occurrences := []map[string]interface{}{}
			var catchBinding *ast.Node
			var catchRange span
			catchWrites := []map[string]interface{}{}
			languageThrows := []map[string]interface{}{}
			var visit func(*ast.Node)
			visit = func(node *ast.Node) {
				if sample.catchControl != "" {
					switch node.Kind {
					case ast.KindCatchClause:
						clause := node.AsCatchClause()
						if catchBinding != nil || clause.VariableDeclaration == nil || clause.VariableDeclaration.Name().Text() != "caught" {
							t.Fatal("official catch binding inventory differs")
						}
						catchBinding, catchRange = clause.VariableDeclaration.Name(), anchor(node)
						symbol := check.GetSymbolAtLocation(catchBinding)
						if symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != clause.VariableDeclaration || check.GetTypeAtLocation(catchBinding).Flags()&checker.TypeFlagsUnknown == 0 {
							t.Fatal("official catch Symbol or original unknown type differs")
						}
						bindingRows[symbol] = map[string]interface{}{"id": bindingIdentity(catchBinding)}
					case ast.KindThrowStatement:
						expression := node.AsThrowStatement().Expression
						if expression == nil {
							t.Fatal("official language throw expression missing")
						}
						languageThrows = append(languageThrows, map[string]interface{}{"range": anchor(node), "expressionRange": anchor(expression), "text": text[scanner.SkipTrivia(text, expression.Pos()):expression.End()]})
					case ast.KindBinaryExpression:
						expression := node.AsBinaryExpression()
						if expression.OperatorToken.Kind == ast.KindEqualsToken && expression.Left.Kind == ast.KindIdentifier && expression.Left.Text() == "caught" {
							if catchBinding == nil || check.GetSymbolAtLocation(expression.Left) != check.GetSymbolAtLocation(catchBinding) || expression.Right.Kind != ast.KindNewExpression || expression.Right.AsNewExpression().Expression.Text() != "Box" {
								t.Fatal("official catch assignment must target the original binding and new Box")
							}
							catchWrites = append(catchWrites, map[string]interface{}{"range": anchor(node), "targetRange": anchor(expression.Left), "valueRange": anchor(expression.Right)})
						}
					}
				}
				if node.Kind == ast.KindNumericLiteral || node.Kind == ast.KindTrueKeyword || node.Kind == ast.KindFalseKeyword {
					occurrences = append(occurrences, map[string]interface{}{"kind": "literal", "text": text[scanner.SkipTrivia(text, node.Pos()):node.End()], "range": anchor(node)})
				}
				if node.Kind == ast.KindReturnStatement && node.AsReturnStatement().Expression != nil {
					expression := node.AsReturnStatement().Expression
					occurrences = append(occurrences, map[string]interface{}{"kind": "return", "range": anchor(node), "expressionRange": anchor(expression), "expressionText": text[scanner.SkipTrivia(text, expression.Pos()):expression.End()]})
				}
				if node.Kind == ast.KindIdentifier {
					if row := bindingRows[check.GetSymbolAtLocation(node)]; row != nil {
						occurrences = append(occurrences, map[string]interface{}{"binding": row["id"], "range": anchor(node)})
					}
				}
				if node.Kind == ast.KindPropertyAccessExpression {
					symbol := check.GetSymbolAtLocation(node.Name())
					if symbol == nil || len(symbol.Declarations) != 1 {
						t.Fatal("official member Symbol missing")
					}
					occurrences = append(occurrences, map[string]interface{}{"kind": "field", "name": node.Name().Text(), "range": anchor(node), "fieldRange": anchor(symbol.Declarations[0])})
				}
				if node.Kind == ast.KindCallExpression {
					call := node.AsCallExpression()
					symbol := check.GetSymbolAtLocation(call.Expression)
					signature := check.GetResolvedSignature(node)
					if symbol == nil || len(symbol.Declarations) != 1 || signature == nil || signature.Declaration() != symbol.Declarations[0] {
						t.Fatal("official direct call target/signature differs")
					}
					occurrences = append(occurrences, map[string]interface{}{"kind": "call", "name": call.Expression.Text(), "range": anchor(node), "targetRange": anchor(signature.Declaration())})
				}
				if sample.constructedType != "" && node.Kind == ast.KindNewExpression {
					expression := node.AsNewExpression()
					symbol := check.GetSymbolAtLocation(expression.Expression)
					signature := check.GetResolvedSignature(node)
					if expression.Expression.Kind != ast.KindIdentifier || symbol == nil || len(symbol.Declarations) != 1 || symbol.Declarations[0] != constructedClass ||
						check.GetTypeAtLocation(node).Symbol() != symbol || signature == nil || signature.Declaration() != nil && signature.Declaration() != constructedClass ||
						expression.Arguments == nil || len(expression.Arguments.Nodes) != 0 || len(signature.Parameters()) != 0 {
						t.Fatal("official new must select the original implicit zero-argument value constructor")
					}
					owner := node.Parent
					var loopRange *span
					for owner != nil && owner.Kind != ast.KindFunctionDeclaration {
						if loopRange == nil && owner.Kind == ast.KindWhileStatement {
							loop := anchor(owner)
							loopRange = &loop
						}
						owner = owner.Parent
					}
					if owner == nil {
						t.Fatal("official construction must have a function owner")
					}
					constructionSites = append(constructionSites, constructionSite{owner.Name().Text(), anchor(node), anchor(expression.Expression), loopRange})
				}
				node.ForEachChild(func(child *ast.Node) bool { visit(child); return false })
			}
			if len(diagnostics) == 0 {
				visit(file.AsNode())
			}
			oracle := map[string]interface{}{"sourceSha256": arrayFactsSHA([]byte(text)), "sourceRange": span{0, len(utf16.Encode([]rune(text)))}, "target": sample.target, "classes": classRows, "functions": functionRows, "occurrences": occurrences, "diagnostics": diagnostics}
			if len(sample.orderedCalls) > 0 {
				if len(callOrder) != 3 {
					t.Fatal("official ordered call inventory differs")
				}
				oracle["orderedCalls"] = callOrder
			}
			if sample.catchControl != "" && len(diagnostics) == 0 {
				expectedThrow, expectedWrites := "7", 0
				if sample.catchControl == "managed" {
					expectedThrow = "new Box()"
				}
				if sample.catchControl == "written" {
					expectedWrites = 1
				}
				if catchBinding == nil || len(languageThrows) != 1 || len(catchWrites) != expectedWrites || languageThrows[0]["text"] != expectedThrow {
					t.Fatal("official managed or written catch control shape differs")
				}
				oracle["catchControl"] = map[string]interface{}{"kind": sample.catchControl, "range": catchRange, "binding": bindingIdentity(catchBinding), "nameRange": anchor(catchBinding), "declaredType": "unknown", "writes": catchWrites, "throws": languageThrows}
			}
			if len(mutations) != 0 {
				oracle["fieldMutations"] = mutations
			}
			if sample.constructedType != "" {
				if constructedClass == nil || len(initializers) != 2 || len(constructionSites) != sample.newSites {
					t.Fatal("official ordered fields and independent new site inventory differ")
				}
				oracle["construction"] = map[string]interface{}{"class": sample.constructedType, "classRange": anchor(constructedClass), "initializers": initializers, "sites": constructionSites}
			}
			encode("official-oracle.json", oracle)
			var request commonProgramRequest
			if err := json.Unmarshal(genericArrayRequest25f(t, text), &request); err != nil {
				t.Fatal(err)
			}
			request.Family, request.Version, request.SchemaHash = "tsfg.program-facts-request-candidate", 3, "sha256:"+arrayFactsSHA(commonProgramConstructorSchema)
			request.Input.HostImports = []commonProgramHostImport{}
			request.Input.Target = &commonProgramTarget{Target: "windows-x86_64-msvc", Triple: "x86_64-pc-windows-msvc", PointerBits: "64", LLVMDataLayout: "e-m:w-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"}
			kernels := []closureRoot{{Kind: "kernel", SourcePath: "/src/main.ts", Name: "leftKernel"}, {Kind: "kernel", SourcePath: "/src/main.ts", Name: "rightKernel"}}
			roots := append([]closureRoot{{Kind: "application", SourcePath: "/src/main.ts", Name: sample.target}}, kernels...)
			roots = append(roots, closureRoot{Kind: "module-initialization", SourcePath: "/src/main.ts", Name: "$moduleInit"})
			request.Input.CompilationClosure = &closureConfiguration{Roots: roots, RequiredRoots: kernels}
			input, err := arrayFactsCanonical(request)
			if err != nil {
				t.Fatal(err)
			}
			input = append(input, '\n')
			save("request.json", input)
			var output bytes.Buffer
			err = runFrontendCommand(t.Context(), []string{"--program-facts-io-v3"}, bytes.NewReader(input), &output)
			if err != nil {
				var failure *arrayFactsFailure
				if !errors.As(err, &failure) || output.Len() != 0 {
					t.Fatal("public failure must retain original diagnostics without partial packet", err)
				}
				encode("failure.json", failure)
				save("output.bin", output.Bytes())
				if len(diagnostics) > 0 && sample.diagnosticCode != 0 && failure.Code == "r03-array-facts-types" && len(failure.Diagnostics) > 0 {
					encode("qualification.json", map[string]interface{}{"outcome": "OFFICIAL_DIAGNOSTIC_REJECTION", "target": sample.target, "code": failure.Code})
					return
				}
				if sample.catchControl == "written" && len(diagnostics) == 0 && failure.Code == "r03-array-facts-capability" && failure.Detail == "logical member variant does not preserve its declared representation" && len(failure.Diagnostics) == 1 && failure.Diagnostics[0].File == "/src/main.ts" && failure.Diagnostics[0].Range == catchWrites[0]["valueRange"] {
					encode("qualification.json", map[string]interface{}{"outcome": "PUBLIC_CAPABILITY_REJECTION", "target": sample.target, "code": failure.Code, "detail": failure.Detail, "range": failure.Diagnostics[0].Range})
					return
				}
				t.Fatal("actual public Source capability missing", err)
			}
			if sample.catchControl == "written" {
				t.Fatal("written catch control unexpectedly passed the public capability boundary")
			}
			if len(diagnostics) > 0 {
				t.Fatal("official invalid Source unexpectedly published")
			}
			save("package.json", output.Bytes())
			var packet commonProgramPackage
			if err := json.Unmarshal(output.Bytes(), &packet); err != nil {
				t.Fatal(err)
			}
			p := packet.Payload
			if packet.Family != "tsfg.program-facts-package-candidate" || packet.Version != 3 || packet.SchemaHash != request.SchemaHash || packet.RequestID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.request.v3\x00"), input...)) || len(p.Diagnostics) != 0 || len(p.Files) != 2 || len(p.Modules) != 1 || len(p.Functions) != len(functions) {
				t.Fatal("complete original Common3 Program differs")
			}
			var raw struct{ Payload json.RawMessage }
			if err := json.Unmarshal(output.Bytes(), &raw); err != nil || packet.PackageID != "sha256:"+arrayFactsSHA(append([]byte("tsfg.program-facts.package.v3\x00"+packet.SchemaHash+"\x00"), raw.Payload...)) {
				t.Fatal("complete canonical payload identity differs", err)
			}
			for index, original := range request.Input.Files {
				actual := p.Files[index]
				if actual.Path != original.Path || actual.Content != original.Content || actual.SHA256 != original.SHA256 || actual.ByteLength != len(original.Content) || actual.UTF16Length != len(utf16.Encode([]rune(original.Content))) {
					t.Fatal("complete source/library bytes differ")
				}
			}
			types := map[string]string{"i32": "i32", "i64": "i64", "u32": "u32", "f32": "f32", "f64": "f64", "bool": "bool", "void": "void"}
			for _, typ := range p.Types {
				if typ.Kind == "array" && typ.ElementType == "i32" {
					types["i32[]"] = typ.ID
				}
			}
			for _, class := range classes {
				found := false
				for _, typ := range p.Types {
					if typ.SourcePath == "/src/main.ts" && typ.DeclarationRange != nil && *typ.DeclarationRange == anchor(class.node) {
						if typ.Kind != class.kind || typ.Name != class.name || typ.Fields == nil || len(*typ.Fields) != len(class.fields) {
							t.Fatal("original class marker/field inventory differs")
						}
						types[class.name] = typ.ID
						found = true
					}
				}
				if !found {
					t.Fatal("original class declaration missing", class.name)
				}
			}
			fieldIDs := map[span]string{}
			var construction *arrayGenericConstruction
			for _, class := range classes {
				for _, typ := range p.Types {
					if typ.ID != types[class.name] {
						continue
					}
					for index, original := range class.fields {
						field := (*typ.Fields)[index]
						r := anchor(original)
						wanted := text[scanner.SkipTrivia(text, original.Type().Pos()):original.Type().End()]
						if field.Name != original.Name().Text() || field.Type != types[wanted] || field.Origin.Source != "/src/main.ts" || field.Origin.Start != r.Start || field.Origin.End != r.End {
							t.Fatal("official nested/scalar field type and UTF16 identity differ")
						}
						fieldIDs[r] = field.ID
					}
					if class.node == constructedClass {
						construction = typ.Construction
						if typ.Base != "" || typ.Constructor != nil || construction == nil || construction.Kind != "implicit-base" ||
							construction.ImplicitForward != nil || construction.InitializationPhase != "before-body" ||
							len(construction.InitializationFields) != len(initializers) || len(construction.Signature.Parameters) != 0 {
							t.Fatal("public implicit fixed construction plan differs")
						}
						for index, original := range initializers {
							field := (*typ.Fields)[index]
							initializer := field.Initializer
							if construction.InitializationFields[index] != fieldIDs[original.Field] ||
								initializer == nil || initializer.Kind != "numericLiteral" || initializer.Type != "i32" ||
								initializer.Range != original.Initializer || initializer.Token != original.Text || initializer.Decimal != original.Text {
								t.Fatal("public fixed construction initializer order, identity or value differs")
							}
						}
					}
				}
			}
			seenNew := map[span]bool{}
			checkNewSites := func(name string, statements []arrayGenericStatement, loopRange *span) {
				for _, statement := range statements {
					value := statement.Initializer
					if value == nil {
						value = statement.Value
					}
					if value == nil || value.Kind != "new" {
						continue
					}
					original := slices.ContainsFunc(constructionSites, func(site constructionSite) bool {
						inSameLoop := site.LoopRange == nil && loopRange == nil || site.LoopRange != nil && loopRange != nil && *site.LoopRange == *loopRange
						return site.Function == name && site.Range == value.Range && value.CalleeRange != nil && site.CalleeRange == *value.CalleeRange && inSameLoop
					})
					if seenNew[value.Range] || value.Callee != types[sample.constructedType] || value.Type != value.Callee || value.FlowType != value.Type ||
						value.Signature == nil || value.Signature.ID != construction.Signature.ID || value.Arguments == nil || len(*value.Arguments) != 0 || !original {
						t.Fatal("public new differs from its official site, owner, arguments or signature")
					}
					seenNew[value.Range] = true
				}
			}
			for index, original := range functions {
				row := functionRows[index]
				found := false
				for _, fn := range p.Functions {
					if fn.ID != row["id"] {
						continue
					}
					found = true
					if fn.Name != original.Name().Text() || fn.DeclarationRange != anchor(original) || fn.NameRange != anchor(original.Name()) || fn.ReturnType != types[row["returnTypeText"].(string)] || len(fn.Parameters) != len(original.AsFunctionDeclaration().Parameters.Nodes) {
						t.Fatal("original function signature/UTF16 differs")
					}
					for i, parameter := range original.AsFunctionDeclaration().Parameters.Nodes {
						want := row["parameters"].([]map[string]interface{})[i]
						if fn.Parameters[i].ID != want["id"] || fn.Parameters[i].Name != parameter.Name().Text() || fn.Parameters[i].DeclaredType != types[want["typeText"].(string)] || fn.Parameters[i].DeclarationRange != anchor(parameter) {
							t.Fatal("original parameter Symbol/type differs")
						}
					}
					if want, ok := mutations[fn.Name]; ok {
						statement := fn.Body[len(fn.Body)-1]
						value := statement.Value
						if statement.Kind != "return" || value == nil || value.Kind != want.Kind || value.Type != "i32" || value.FlowType != "i32" ||
							value.Range != want.Range || value.Operator != want.Operator || value.OperatorRange == nil || *value.OperatorRange != want.OperatorRange ||
							value.Target == nil || value.Target.Kind != "fieldTarget" || value.Target.Type != "i32" || value.Target.Range != want.TargetRange ||
							value.Target.NameRange == nil || *value.Target.NameRange != want.NameRange || fieldIDs[want.FieldRange] == "" || value.Target.Property != fieldIDs[want.FieldRange] ||
							value.Target.Receiver == nil || value.Target.Receiver.Range != want.ReceiverRange || value.Target.Receiver.Binding != want.ReceiverBinding {
							t.Fatal("public field mutation differs from its official receiver, field, operator or UTF16 facts", fn.Name)
						}
						if want.RightRange != nil && (value.Value == nil || value.Value.Range != *want.RightRange) ||
							want.Prefix != nil && (value.Prefix == nil || *value.Prefix != *want.Prefix) {
							t.Fatal("public field mutation RHS or prefix form differs", fn.Name)
						}
					}
					if construction != nil {
						checkNewSites(fn.Name, fn.Body, nil)
						for _, statement := range fn.Body {
							if statement.Kind == "while" && statement.Body != nil {
								checkNewSites(fn.Name, *statement.Body, &statement.Range)
							}
						}
					}
					if sample.catchControl != "" && fn.Name == sample.target {
						if len(fn.Body) != 1 || fn.Body[0].Kind != "try" || fn.Body[0].TryBlock == nil || fn.Body[0].CatchClause == nil {
							t.Fatal("public catch control must retain the original try and catch")
						}
						clause := fn.Body[0].CatchClause
						if clause.Range != catchRange || clause.Binding == nil || clause.Binding.ID != bindingIdentity(catchBinding) || clause.Binding.DeclaredType != "unknown" || len(clause.Block.Body) != 1 {
							t.Fatal("public catch binding, unknown view, or ordered body differs")
						}
						returned := clause.Block.Body[len(clause.Block.Body)-1]
						if returned.Kind != "return" || returned.Value == nil || returned.Value.Kind != "as" || returned.Value.Type != "i32" || returned.Value.Expression == nil || returned.Value.Expression.Kind != "bindingReference" || returned.Value.Expression.Binding != clause.Binding.ID {
							t.Fatal("public catch return must preserve the unknown binding through its original assertion")
						}
						if len(fn.Body[0].TryBlock.Body) != 1 || fn.Body[0].TryBlock.Body[0].Kind != "return" {
							t.Fatal("public protected body must retain its original returned call")
						}
						call := fn.Body[0].TryBlock.Body[0].Value
						originalCall := original.Body().AsBlock().Statements.Nodes[0].AsTryStatement().TryBlock.AsBlock().Statements.Nodes[0].AsReturnStatement().Expression
						if call == nil || call.Kind != "call" || call.Range != anchor(originalCall) || !slices.ContainsFunc(functionRows, func(row map[string]interface{}) bool {
							return row["name"] == originalCall.AsCallExpression().Expression.Text() && row["id"] == call.Callee
						}) {
							t.Fatal("public protected call target and original UTF16 differ")
						}
					}
					if sample.catchControl != "" && (fn.Name == "failManaged" || fn.Name == "failNative") {
						if len(fn.Body) != 1 || fn.Body[0].Kind != "throw" || fn.Body[0].Range != languageThrows[0]["range"] || fn.Body[0].Value == nil || fn.Body[0].Value.Range != languageThrows[0]["expressionRange"] {
							t.Fatal("public language throw must preserve its original expression")
						}
						value := fn.Body[0].Value
						if sample.catchControl == "managed" && (value.Kind != "new" || value.Callee != types["Box"]) || sample.catchControl == "native" && (value.Kind != "numericLiteral" || value.Type != "i32" || value.Token != "7" || value.Decimal != "7") {
							t.Fatal("public language throw payload kind or value differs")
						}
					}
				}
				if !found {
					t.Fatal("original function missing")
				}
			}
			if len(seenNew) != len(constructionSites) {
				t.Fatal("public fixed construction site inventory differs")
			}
			exports := check.GetExportsOfModule(file.AsNode().Symbol())
			expectedExports := 0
			for _, fn := range functions {
				if fn.ModifierFlags()&ast.ModifierFlagsExport == 0 {
					continue
				}
				expectedExports++
				if !slices.ContainsFunc(exports, func(symbol *ast.Symbol) bool {
					return symbol.Name == fn.Name().Text() && len(symbol.Declarations) == 1 && symbol.Declarations[0] == fn
				}) {
					t.Fatal("original official export Symbol differs")
				}
			}
			if len(p.Modules[0].Exports) != expectedExports || len(p.Closure.Roots) != len(roots) || len(p.Closure.RequiredRoots) != 2 {
				t.Fatal("complete module/export/root closure differs")
			}
			encode("qualification.json", map[string]interface{}{"outcome": "PACKET", "target": sample.target, "packageId": packet.PackageID, "functions": len(functions), "classes": len(classes), "sourceExecution": false})
		})
	}
}
