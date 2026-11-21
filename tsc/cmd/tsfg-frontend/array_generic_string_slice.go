// SPDX-License-Identifier: Apache-2.0
package main

import (
	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
)

func (p *arrayGenericProjection) stringSliceOrigin(node *ast.Node) error {
	if node.Kind != ast.KindMethodSignature || node.Name() == nil || node.Name().Text() != "slice" {
		return p.fail(node, "v10 original String slice method required")
	}
	method := node.AsMethodSignatureDeclaration()
	if method.TypeParameters != nil || method.PostfixToken != nil || method.Parameters == nil || len(method.Parameters.Nodes) != 2 || method.Type == nil || method.Type.Kind != ast.KindStringKeyword || p.check.GetTypeFromTypeNode(method.Type) != p.check.GetStringType() {
		return p.fail(node, "v10 original String slice signature required")
	}
	for i, parameter := range method.Parameters.Nodes {
		decl := parameter.AsParameterDeclaration()
		if parameter.Name() == nil || parameter.Name().Text() != []string{"start", "end"}[i] || decl.QuestionToken == nil || decl.DotDotDotToken != nil || decl.Initializer != nil || decl.Type == nil || decl.Type.Kind != ast.KindNumberKeyword || p.check.GetTypeFromTypeNode(decl.Type) != p.check.GetNumberType() {
			return p.fail(parameter, "v10 original optional number endpoint required")
		}
	}
	id, err := arrayFactsBindingID(p.dts.FileName(), *genericSpan(node.Name()))
	if err != nil {
		return err
	}
	p.payload.StringSlice = &arrayFactsStringSlice{ID: id, Kind: "method", Name: "slice", OwnerType: "string", SourcePath: p.dts.FileName(), DeclarationRange: *genericSpan(node), NameRange: *genericSpan(node.Name())}
	return nil
}

func (p *arrayGenericProjection) stringSliceCall(node, callee *ast.Node, args []*ast.Node, symbol *ast.Symbol, resolved *checker.Signature, state *arrayGenericState, depth int) (*arrayGenericExpression, error) {
	method := p.stringNode.AsInterfaceDeclaration().Members.Nodes[1]
	if callee.Kind != ast.KindPropertyAccessExpression || callee.AsPropertyAccessExpression().QuestionDotToken != nil || callee.Name().Text() != "slice" || len(symbol.Declarations) != 1 || symbol.Declarations[0] != method || resolved.Declaration() != method || len(resolved.Parameters()) != 2 || len(args) > 2 || p.check.GetReturnTypeOfSignature(resolved) != p.check.GetStringType() {
		return nil, p.fail(node, "v10 call must join the exact original String slice method")
	}
	receiver, err := p.expression(callee.AsPropertyAccessExpression().Expression, "string", state, depth+1)
	if err != nil {
		return nil, err
	}
	if receiver.FlowType != "string" {
		return nil, p.fail(callee, "v10 actual primitive String receiver required")
	}
	values := []arrayGenericExpression{}
	for i, arg := range args {
		if err := p.annotationWork(); err != nil {
			return nil, err
		}
		actual := p.check.GetTypeOfSymbolAtLocation(resolved.Parameters()[i], arg)
		if !p.check.IsTypeAssignableTo(p.check.GetTypeAtLocation(arg), actual) {
			return nil, p.fail(arg, "v10 original optional endpoint assignability required")
		}
		number := p.scalarType("f64")
		undefined := p.addType(arrayGenericType{ID: "undefined", Kind: "undefined"}, p.check.GetUndefinedType())
		expected, err := p.union([]string{number, undefined}, actual)
		if err != nil {
			return nil, err
		}
		value, err := p.expression(arg, expected, state, depth+1)
		if err != nil {
			return nil, err
		}
		if !p.fits(value.FlowType, expected) {
			return nil, p.fail(arg, "v10 slice endpoint must retain f64 or undefined")
		}
		values = append(values, *value)
	}
	return &arrayGenericExpression{Kind: "stringSlice", Type: p.stringType(), FlowType: "string", Range: *genericSpan(node), Receiver: receiver, Property: p.payload.StringSlice.ID, NameRange: genericSpan(callee.Name()), Arguments: &values}, nil
}
