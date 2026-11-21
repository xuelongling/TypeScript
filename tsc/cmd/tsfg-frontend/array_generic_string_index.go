// SPDX-License-Identifier: Apache-2.0
package main

import (
	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
)

func (p *arrayGenericProjection) stringIndexOrigin(node *ast.Node) error {
	if node.Kind != ast.KindIndexSignature || node.ModifierFlags()&ast.ModifierFlagsReadonly == 0 {
		return p.fail(node, "v11 original readonly String numeric index required")
	}
	index := node.AsIndexSignatureDeclaration()
	if index.Parameters == nil || len(index.Parameters.Nodes) != 1 || index.Type == nil {
		return p.fail(node, "v11 original String index signature required")
	}
	parameter := index.Parameters.Nodes[0]
	decl := parameter.AsParameterDeclaration()
	if parameter.Name() == nil || parameter.Name().Text() != "index" || decl.QuestionToken != nil || decl.DotDotDotToken != nil || decl.Initializer != nil || decl.Type == nil || decl.Type.Kind != ast.KindNumberKeyword || p.check.GetTypeFromTypeNode(decl.Type) != p.check.GetNumberType() {
		return p.fail(parameter, "v11 original numeric index parameter required")
	}
	value := p.check.GetUnionType([]*checker.Type{p.check.GetStringType(), p.check.GetUndefinedType()})
	info := p.check.GetIndexInfoOfType(p.check.GetApparentType(p.check.GetStringType()), p.check.GetNumberType())
	if info == nil || info.Declaration() != node || info.KeyType() != p.check.GetNumberType() || info.ValueType() != value || !info.IsReadonly() || p.check.GetTypeFromTypeNode(index.Type) != value {
		return p.fail(node, "v11 exact official String numeric IndexInfo required")
	}
	id, err := arrayFactsBindingID(p.dts.FileName(), *genericSpan(parameter.Name()))
	if err != nil {
		return err
	}
	p.payload.StringIndex = &arrayFactsStringIndex{ID: id, Kind: "indexSignature", Name: "index", OwnerType: "string", SourcePath: p.dts.FileName(), DeclarationRange: *genericSpan(node), NameRange: *genericSpan(parameter.Name())}
	return nil
}

func (p *arrayGenericProjection) stringIndexAccess(node *ast.Node, receiver *arrayGenericExpression, state *arrayGenericState, depth int) (*arrayGenericExpression, error) {
	access := node.AsElementAccessExpression()
	actual := p.check.GetTypeAtLocation(access.Expression)
	if access.QuestionDotToken != nil || access.ArgumentExpression == nil || receiver.FlowType != "string" || actual.Flags()&checker.TypeFlagsStringLike == 0 {
		return nil, p.fail(node, "v11 ordinary primitive String bracket access required")
	}
	original := p.stringNode.AsInterfaceDeclaration().Members.Nodes[2]
	info := p.check.GetIndexInfoOfType(p.check.GetApparentType(actual), p.check.GetNumberType())
	value := p.check.GetUnionType([]*checker.Type{p.check.GetStringType(), p.check.GetUndefinedType()})
	if info == nil || info.Declaration() != original || info.KeyType() != p.check.GetNumberType() || info.ValueType() != value || !info.IsReadonly() || p.check.GetTypeAtLocation(node) != value {
		return nil, p.fail(node, "v11 access must join the original numeric String IndexInfo")
	}
	if !p.check.IsTypeAssignableTo(p.check.GetTypeAtLocation(access.ArgumentExpression), p.check.GetNumberType()) {
		return nil, p.fail(access.ArgumentExpression, "v11 actual numeric String index required")
	}
	literal := access.ArgumentExpression
	for literal.Kind == ast.KindParenthesizedExpression {
		if err := p.annotationWork(); err != nil {
			return nil, err
		}
		literal = literal.AsParenthesizedExpression().Expression
	}
	expected := ""
	if literal.Kind == ast.KindNumericLiteral || literal.Kind == ast.KindPrefixUnaryExpression && (literal.AsPrefixUnaryExpression().Operator == ast.KindMinusToken || literal.AsPrefixUnaryExpression().Operator == ast.KindPlusToken) && literal.AsPrefixUnaryExpression().Operand.Kind == ast.KindNumericLiteral {
		expected = p.scalarType("f64")
	}
	index, err := p.expression(access.ArgumentExpression, expected, state, depth+1)
	if err != nil {
		return nil, err
	}
	if !integerKind(index.FlowType) && !floatKind(index.FlowType) {
		return nil, p.fail(access.ArgumentExpression, "v11 index must retain one numeric scalar representation")
	}
	undefined := p.addType(arrayGenericType{ID: "undefined", Kind: "undefined"}, p.check.GetUndefinedType())
	result, err := p.union([]string{p.stringType(), undefined}, value)
	if err != nil {
		return nil, err
	}
	return &arrayGenericExpression{Kind: "stringIndex", Type: result, FlowType: result, Range: *genericSpan(node), Receiver: receiver, Index: index, Property: p.payload.StringIndex.ID}, nil
}
