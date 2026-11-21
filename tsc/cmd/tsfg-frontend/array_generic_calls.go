// SPDX-License-Identifier: Apache-2.0
// Calls retain one resolved original signature and ordered original arguments.
package main

import (
	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
)

func (p *arrayGenericProjection) call(node *ast.Node, state *arrayGenericState, depth int) (*arrayGenericExpression, error) {
	var callee *ast.Node
	var args []*ast.Node
	kind := "call"
	if node.Kind == ast.KindCallExpression {
		call := node.AsCallExpression()
		if call.QuestionDotToken != nil {
			return nil, p.fail(node, "ordinary call required")
		}
		callee, args = call.Expression, call.Arguments.Nodes
	} else {
		call := node.AsNewExpression()
		callee = call.Expression
		if call.Arguments != nil {
			args = call.Arguments.Nodes
		}
		kind = "new"
	}
	var receiver *arrayGenericExpression
	receiverExpected := ""
	if callee.Kind == ast.KindSuperKeyword {
		return p.superConstruct(node, state, depth)
	}
	if p.common != nil && kind == "call" {
		var original *ast.Symbol
		if callee.Kind == ast.KindIdentifier {
			original = p.commonOriginalSymbol(p.check.GetSymbolAtLocation(callee))
		}
		if _, local := state.bindings[original]; local || callee.Kind != ast.KindIdentifier && callee.Kind != ast.KindPropertyAccessExpression {
			return p.commonIndirectCall(node, callee, args, state, depth)
		}
		if callee.Kind == ast.KindPropertyAccessExpression {
			// Callable fields are stored values; methods and namespace functions
			// retain their original declaration route.
			field, owned := p.fields[p.check.GetSymbolAtLocation(callee.Name())]
			if owned && p.types[field.Type].Kind == "function" {
				return p.commonIndirectCall(node, callee, args, state, depth)
			}
		}
	}
	if callee.Kind != ast.KindIdentifier && callee.Kind != ast.KindPropertyAccessExpression {
		return nil, p.fail(callee, "callee requires actual ordinary function/class binding")
	}
	calleeBinding := callee
	if callee.Kind == ast.KindPropertyAccessExpression {
		calleeBinding = callee.Name()
	}
	symbol := p.check.GetSymbolAtLocation(calleeBinding)
	if symbol != nil && symbol.Flags&ast.SymbolFlagsAlias != 0 {
		symbol = p.check.GetAliasedSymbol(symbol)
	}
	resolved := p.check.GetResolvedSignature(node)
	if symbol == nil || resolved == nil {
		return nil, p.fail(node, "resolved original signature required")
	}
	decl := resolved.Declaration()
	if kind == "call" && p.profile.version >= 10 && p.payload.StringSlice != nil && decl == p.stringNode.AsInterfaceDeclaration().Members.Nodes[1] {
		return p.stringSliceCall(node, callee, args, symbol, resolved, state, depth)
	}
	parameters := []string{}
	result, calleeID := "", ""
	var selected *arrayGenericSignature
	var projectedOwner *arrayGenericExpression
	if kind == "new" {
		result = p.classes[symbol]
		if result == "" {
			return nil, p.fail(node, "new must target a closed original nominal class")
		}
		calleeID = result
		signature, err := p.constructorSignature(result, resolved, p.check.GetTypeAtLocation(callee), node)
		if err != nil {
			return nil, err
		}
		selected = &signature
		parameters = signature.Parameters
	} else if decl == p.intrinsicNode {
		if len(args) != 3 {
			return nil, p.fail(node, "readSpan requires three original arguments")
		}
		owner, err := p.expression(args[0], "", state, depth+1)
		if err != nil {
			return nil, err
		}
		projectedOwner = owner
		typ := p.types[owner.FlowType]
		if typ.Kind != "array" {
			return nil, p.fail(args[0], "readSpan requires actual Array<T> owner")
		}
		result, err = p.composite("readSpan", typ.ElementType, p.check.GetTypeAtLocation(node))
		if err != nil {
			return nil, err
		}
		parameters = []string{owner.FlowType, p.scalarType("u32"), p.scalarType("u32")}
		calleeID = p.payload.ReadSpanIntrinsic.ID
	} else if p.common != nil && p.common.hostNodes[symbol] != nil {
		host := p.common.hosts[symbol]
		if decl != p.common.hostNodes[symbol] {
			return nil, p.fail(node, "Host call must join its original declaration")
		}
		kind, calleeID, result = "hostCall", host.ID, host.ReturnType
		parameters = host.ParameterTypes
	} else {
		header := p.headers[symbol]
		if header == nil {
			// Mirror M12's original-declaration join for instantiated method
			// symbols; the resolved signature must still name that exact node.
			roots := p.check.GetRootSymbols(symbol)
			if len(roots) == 1 {
				header = p.headers[roots[0]]
			}
		}
		if header == nil || decl != header.node {
			return nil, p.fail(node, "call signature must join its owned function declaration")
		}
		calleeID, result = header.function.ID, header.function.ReturnType
		receiverExpected = header.function.OwnerType
		for _, param := range header.function.Parameters {
			parameters = append(parameters, param.DeclaredType)
		}
	}
	minimum := len(parameters)
	if selected != nil && selected.MinimumArgumentCount != nil {
		minimum = *selected.MinimumArgumentCount
	}
	if len(args) < minimum || len(args) > len(parameters) || len(resolved.Parameters()) != len(parameters) {
		return nil, p.fail(node, "all original call parameters required")
	}
	if callee.Kind == ast.KindPropertyAccessExpression && (p.common == nil || receiverExpected != "") {
		var err error
		receiver, err = p.expression(callee.AsPropertyAccessExpression().Expression, receiverExpected, state, depth+1)
		if err != nil {
			return nil, err
		}
	}
	values, err := p.argumentValues(args, resolved, parameters, minimum, state, depth, projectedOwner)
	if err != nil {
		return nil, err
	}
	if !p.check.IsTypeAssignableTo(p.check.GetReturnTypeOfSignature(resolved), p.actual[result]) {
		return nil, p.fail(node, "actual resolved call result identity")
	}
	if selected == nil {
		signatureID, err := genericNodeID("tsfg.array-facts.signature.v8\x00", decl)
		if err != nil {
			return nil, err
		}
		selected = &arrayGenericSignature{ID: signatureID, SourcePath: ast.GetSourceFileOfNode(decl).FileName(), DeclarationRange: *genericSpan(decl), Parameters: parameters, ReturnType: result}
	}
	v := &arrayGenericExpression{Kind: kind, Type: result, FlowType: result, Range: *genericSpan(node), Callee: calleeID, CalleeRange: genericSpan(callee), Signature: selected, Arguments: &values}
	v.Receiver = receiver
	if kind == "new" {
		v.AllocationSite, err = genericNodeID("tsfg.array-facts.allocation.v8\x00", node)
		if err != nil {
			return nil, err
		}
	}
	// A call can mutate any aliased owner. Loss of a static length only adds a
	// runtime check; it must never become a proof that a gap or read is safe.
	if decl != p.intrinsicNode {
		state.invalidateLengths()
	}
	return v, nil
}

func (p *arrayGenericProjection) argumentValues(args []*ast.Node, resolved *checker.Signature, parameters []string, minimum int, state *arrayGenericState, depth int, projectedOwner *arrayGenericExpression) ([]arrayGenericExpression, error) {
	if len(args) < minimum || len(args) > len(parameters) || len(parameters) != len(resolved.Parameters()) {
		return nil, arrayFactsError("identity", "original argument/parameter arity differs", nil)
	}
	values := []arrayGenericExpression{}
	for i, arg := range args {
		if err := p.annotationWork(); err != nil {
			return nil, err
		}
		expected := parameters[i]
		actualParameter := p.check.GetTypeOfSymbolAtLocation(resolved.Parameters()[i], arg)
		if p.common != nil && p.common.version == 3 && resolved.Declaration() != nil && resolved.Declaration().Kind == ast.KindConstructor {
			var err error
			expected, err = p.constructorArgumentType(resolved.Parameters()[i].Declarations[0], expected)
			if err != nil {
				return nil, err
			}
			actualParameter = p.actual[expected]
		}
		if !p.check.IsTypeAssignableTo(p.check.GetTypeAtLocation(arg), actualParameter) {
			return nil, p.fail(arg, "actual resolved signature argument assignability")
		}
		var value *arrayGenericExpression
		var err error
		if i == 0 && projectedOwner != nil {
			value = projectedOwner
		} else if projectedOwner != nil {
			value, err = p.index(arg, true, state, depth+1)
		} else {
			value, err = p.expression(arg, expected, state, depth+1)
		}
		if err != nil {
			return nil, err
		}
		values = append(values, *value)
	}
	return values, nil
}

func (p *arrayGenericProjection) property(node *ast.Node, state *arrayGenericState, depth int) (*arrayGenericExpression, error) {
	access := node.AsPropertyAccessExpression()
	if p.common != nil {
		symbol := p.commonOriginalSymbol(p.check.GetSymbolAtLocation(node.Name()))
		if binding, ok := p.common.globals[symbol]; ok {
			flow, err := p.flow(p.check.GetTypeAtLocation(node), binding.DeclaredType)
			return &arrayGenericExpression{Kind: "bindingReference", Type: binding.DeclaredType, FlowType: flow,
				Binding: binding.ID, Range: *genericSpan(node)}, err
		}
	}
	if access.QuestionDotToken != nil {
		return nil, p.fail(node, "ordinary property access required")
	}
	receiver, err := p.expression(access.Expression, "", state, depth+1)
	if err != nil {
		return nil, err
	}
	owner := p.types[receiver.FlowType]
	symbol := p.check.GetSymbolAtLocation(node.Name())
	if symbol == nil {
		return nil, p.fail(node.Name(), "original property symbol required")
	}
	v := &arrayGenericExpression{Range: *genericSpan(node), Receiver: receiver, NameRange: genericSpan(node.Name())}
	if owner.Kind == "array" || owner.Kind == "readSpan" {
		property := p.payload.ArrayLength.ID
		length := p.arrayNode.AsInterfaceDeclaration().Members.Nodes[1]
		kind := "arrayLength"
		if owner.Kind == "readSpan" {
			property = p.payload.ReadSpanLength.ID
			length = p.viewNode.AsInterfaceDeclaration().Members.Nodes[1]
			kind = "readSpanLength"
		}
		if node.Name().Text() != "length" || len(symbol.Declarations) != 1 || symbol.Declarations[0] != length {
			return nil, p.fail(node, "actual pinned length property required")
		}
		v.Kind, v.Type, v.FlowType, v.Property = kind, p.scalarType("u32"), "u32", property
		return v, nil
	}
	if owner.Kind == "string" && p.profile.version >= 9 {
		length := p.stringNode.AsInterfaceDeclaration().Members.Nodes[0]
		if node.Name().Text() != "length" || len(symbol.Declarations) != 1 || symbol.Declarations[0] != length || p.check.GetTypeAtLocation(node) != p.check.GetNumberType() {
			return nil, p.fail(node, "actual pinned String length property required")
		}
		v.Kind, v.Type, v.FlowType, v.Property = "stringLength", p.scalarType("f64"), "f64", p.payload.StringLength.ID
		return v, nil
	}
	field, ok := p.fields[symbol]
	if !ok {
		return nil, p.fail(node, "property must join actual nominal field")
	}
	v.Kind, v.Type, v.Property = "fieldAccess", field.Type, field.ID
	v.FlowType, err = p.flow(p.check.GetTypeAtLocation(node), field.Type)
	return v, err
}
