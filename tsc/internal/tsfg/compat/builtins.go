// SPDX-License-Identifier: Apache-2.0
// Built-in container field/method typing and AST mutation helpers for tsfg compatibility checks.
package compat

import (
	"strconv"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// ResolveBuiltinField resolves a property field type and readonly flag on a built-in container/string/tuple.
func ResolveBuiltinField(actualType, name string) (string, bool, bool) {
	switch actualType {
	case "string":
		if name == "length" {
			return "i32", true, true
		}
		return "", false, false
	case "StringView":
		if name == "byteLength" {
			return "u32", true, true
		}
		return "", false, false
	}
	if _, ok := types.ParseGenericArg(actualType, "Array"); ok {
		if name == "length" {
			return "u32", false, true
		}
		return "", false, false
	}
	for _, wrap := range []string{"ReadonlyArray", "ReadSpan", "Span", "StorageReadBuffer", "StorageBuffer"} {
		if _, ok := types.ParseGenericArg(actualType, wrap); ok {
			if name == "length" {
				return "u32", true, true
			}
			return "", false, false
		}
	}
	if elem, ok := types.ParseGenericArg(actualType, "UniformBuffer"); ok {
		if name == "value" {
			return elem, true, true
		}
		return "", false, false
	}
	if elem, ok := types.ParseGenericArg(actualType, "Handle"); ok {
		switch name {
		case "index", "generation":
			return "u32", true, true
		case "__tsfgHandleTarget":
			return elem, true, true
		}
		return "", false, false
	}
	if _, _, ok := types.ParseTwoGenericArgs(actualType, "Map"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, _, ok := types.ParseTwoGenericArgs(actualType, "ReadonlyMap"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, ok := types.ParseGenericArg(actualType, "Set"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if _, ok := types.ParseGenericArg(actualType, "ReadonlySet"); ok {
		if name == "size" {
			return "i32", true, true
		}
		return "", false, false
	}
	if elems, isRO, isTup := types.ParseTupleOrEmpty(actualType); isTup {
		if name == "length" {
			return "u32", true, true
		}
		if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(elems) {
			return elems[idx], isRO, true
		}
	}
	if ty, ro, ok := ResolveVecOrBinaryBuiltinField(actualType, name); ok {
		return ty, ro, true
	}
	return "", false, false
}

// ResolveBuiltinMethod resolves a method signature on a built-in container or string type.
func ResolveBuiltinMethod(actualType, name string) ([]string, string, bool) {
	switch actualType {
	case "string":
		switch name {
		case "charCodeAt":
			return []string{"i32"}, "i32", true
		case "repeat":
			return []string{"i32"}, "string", true
		case "substring":
			return []string{"i32"}, "string", true
		case "indexOf", "lastIndexOf":
			return []string{"string"}, "i32", true
		case "startsWith", "endsWith", "includes":
			return []string{"string"}, "bool", true
		case "slice", "trim", "toUpperCase", "toLowerCase", "concat":
			return nil, "string", true
		}
		return nil, "", false
	case "StringView":
		if name == "byteAt" {
			return []string{"u32"}, "u8", true
		}
		return nil, "", false
	}
	if elem, isRO, ok := types.ParseArrayLikeElem(actualType); ok {
		switch name {
		case "push", "unshift":
			if isRO {
				return nil, "", false
			}
			return []string{elem}, "u32", true
		case "pop", "shift":
			if isRO {
				return nil, "", false
			}
			return nil, types.AddUndefinedUnion(elem), true
		case "reverse":
			if isRO {
				return nil, "", false
			}
			return nil, "Array<" + elem + ">", true
		case "slice", "concat":
			return nil, "Array<" + elem + ">", true
		case "indexOf", "lastIndexOf":
			return []string{elem}, "i32", true
		case "includes":
			return []string{elem}, "bool", true
		case "filter":
			return []string{"fn(" + elem + ",i32)->bool"}, "Array<" + elem + ">", true
		case "find":
			return []string{"fn(" + elem + ",i32)->bool"}, types.AddUndefinedUnion(elem), true
		case "every", "some":
			return []string{"fn(" + elem + ",i32)->bool"}, "bool", true
		case "forEach":
			return []string{"fn(" + elem + ",i32)->void"}, "void", true
		case "join":
			return nil, "string", true
		case "map", "reduce":
			return nil, "", true
		}
		return nil, "", false
	}
	if k, v, ok := types.ParseTwoGenericArgs(actualType, "Map"); ok {
		switch name {
		case "get":
			return []string{k}, types.AddUndefinedUnion(v), true
		case "set":
			return []string{k, v}, actualType, true
		case "has", "delete":
			return []string{k}, "bool", true
		case "clear":
			return nil, "void", true
		}
		return nil, "", false
	}
	if k, v, ok := types.ParseTwoGenericArgs(actualType, "ReadonlyMap"); ok {
		switch name {
		case "get":
			return []string{k}, types.AddUndefinedUnion(v), true
		case "has":
			return []string{k}, "bool", true
		}
		return nil, "", false
	}
	if elem, ok := types.ParseGenericArg(actualType, "Set"); ok {
		switch name {
		case "add":
			return []string{elem}, actualType, true
		case "has", "delete":
			return []string{elem}, "bool", true
		case "clear":
			return nil, "void", true
		}
		return nil, "", false
	}
	if elem, ok := types.ParseGenericArg(actualType, "ReadonlySet"); ok {
		if name == "has" {
			return []string{elem}, "bool", true
		}
		return nil, "", false
	}
	if ps, rt, ok := ResolveVecOrBinaryBuiltinMethod(actualType, name); ok {
		return ps, rt, true
	}
	return nil, "", false
}

// ResolveBuiltinMethodForTarget resolves overloaded/generic built-in method signatures against expected target signature.
func ResolveBuiltinMethodForTarget(actualType, name string, expParams []string, expRet string) ([]string, string, bool) {
	if elem, _, ok := types.ParseArrayLikeElem(actualType); ok {
		switch name {
		case "map":
			cbRet := ""
			if len(expParams) > 0 {
				if _, r, okCb := types.ParseFnSigType(expParams[0]); okCb {
					cbRet = r
				}
			}
			retT := ""
			if cbRet != "" {
				retT = "Array<" + cbRet + ">"
			}
			return []string{types.FormatFnSigType([]string{elem, "i32"}, cbRet)}, retT, true
		case "reduce":
			accT := expRet
			if len(expParams) > 1 && expParams[1] != "" {
				accT = expParams[1]
			}
			if accT == "" {
				accT = elem
			}
			return []string{types.FormatFnSigType([]string{accT, elem, "i32"}, accT), accT}, accT, true
		}
	}
	if actualType == "string" {
		switch name {
		case "slice":
			if len(expParams) >= 2 {
				return []string{"i32|undefined", "i32|undefined"}, "string", true
			}
			if len(expParams) == 1 {
				return []string{"i32|undefined"}, "string", true
			}
		case "substring":
			if len(expParams) >= 2 {
				return []string{"i32", "i32|undefined"}, "string", true
			}
		case "indexOf", "lastIndexOf":
			if len(expParams) >= 2 {
				return []string{"string", "i32|undefined"}, "i32", true
			}
		case "startsWith", "endsWith", "includes":
			if len(expParams) >= 2 {
				return []string{"string", "i32|undefined"}, "bool", true
			}
		}
	}
	return ResolveBuiltinMethod(actualType, name)
}

// AstBodyMayMutateThis conservatively checks whether an AST function/getter body contains mutations or calls.
func AstBodyMayMutateThis(body *ast.Node) bool {
	if body == nil {
		return true
	}
	mut := false
	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || mut {
			return
		}
		switch n.Kind {
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && schema.IsAssignOp(schema.TokenToOpStr(be.OperatorToken.Kind)) {
				mut = true
				return
			}
		case ast.KindPrefixUnaryExpression:
			op := n.AsPrefixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				mut = true
				return
			}
		case ast.KindPostfixUnaryExpression:
			op := n.AsPostfixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				mut = true
				return
			}
		case ast.KindCallExpression, ast.KindNewExpression, ast.KindDeleteExpression:
			mut = true
			return
		}
		n.ForEachChild(func(ch *ast.Node) bool {
			walk(ch)
			return mut
		})
	}
	walk(body)
	return mut
}
