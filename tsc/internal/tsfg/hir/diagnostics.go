// SPDX-License-Identifier: Apache-2.0
// Upstream diagnostic filtering, prohibited-symbol/stdlib checks, and decorator validation.
package hir

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/compiler"
	"github.com/microsoft/typescript-go/internal/locale"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/internal/tsfg/compat"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func (c *hirCompiler) validateProhibitedSymbolRefs(files []*ast.SourceFile) {
	if c == nil || c.check == nil {
		return
	}
	isProhibitedName := func(nm string) bool {
		return nm == "Reflect" || nm == "Proxy" || nm == "eval" || nm == "Function"
	}
	isProhibitedDecl := func(sym *ast.Symbol) bool {
		if sym == nil {
			return false
		}
		if len(sym.Declarations) == 0 && sym.ValueDeclaration == nil {
			return true
		}
		for _, d := range sym.Declarations {
			if d == nil {
				continue
			}
			switch d.Kind {
			case ast.KindVariableDeclaration, ast.KindFunctionDeclaration, ast.KindInterfaceDeclaration,
				ast.KindExportAssignment, ast.KindExportSpecifier, ast.KindImportClause, ast.KindImportSpecifier:
				// Exclude non-top-level local variable declarations unless ambient/exported.
				if d.Kind == ast.KindVariableDeclaration && !schema.IsAmbientNode(d) {
					if d.Parent != nil && d.Parent.Parent != nil && d.Parent.Parent.Parent != nil {
						pk := d.Parent.Parent.Parent.Kind
						if pk != ast.KindSourceFile && pk != ast.KindModuleBlock {
							continue
						}
					}
				}
				return true
			}
		}
		return false
	}
	var resolveProhibitedOrigin func(sym *ast.Symbol, seen map[*ast.Symbol]bool, depth int) string
	resolveProhibitedOrigin = func(sym *ast.Symbol, seen map[*ast.Symbol]bool, depth int) string {
		if sym == nil || seen[sym] || depth > 16 {
			return ""
		}
		seen[sym] = true
		if isProhibitedName(sym.Name) && isProhibitedDecl(sym) {
			return sym.Name
		}
		if sym.Flags&ast.SymbolFlagsAlias != 0 {
			if target := c.check.GetAliasedSymbol(sym); target != nil && target != sym {
				if orig := resolveProhibitedOrigin(target, seen, depth+1); orig != "" {
					return orig
				}
			}
		}
		for _, d := range sym.Declarations {
			if d == nil {
				continue
			}
			switch d.Kind {
			case ast.KindExportAssignment:
				if expr := unwrapProhibitedCallee(d.AsExportAssignment().Expression); expr != nil {
					if expr.Kind == ast.KindIdentifier && isProhibitedName(expr.Text()) {
						return expr.Text()
					}
					if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(expr), seen, depth+1); orig != "" {
						return orig
					}
				}
			case ast.KindExportSpecifier:
				es := d.AsExportSpecifier()
				if es.PropertyName != nil && isProhibitedName(es.PropertyName.Text()) {
					return es.PropertyName.Text()
				}
				if es.Name() != nil && isProhibitedName(es.Name().Text()) {
					return es.Name().Text()
				}
				if es.PropertyName != nil {
					if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(es.PropertyName), seen, depth+1); orig != "" {
						return orig
					}
				}
			case ast.KindVariableDeclaration:
				if init := d.AsVariableDeclaration().Initializer; init != nil {
					if expr := unwrapProhibitedCallee(init); expr != nil && expr.Kind == ast.KindIdentifier {
						if orig := resolveProhibitedOrigin(c.check.GetSymbolAtLocation(expr), seen, depth+1); orig != "" {
							return orig
						}
					}
				}
			}
		}
		return ""
	}
	for _, sf := range files {
		if sf == nil || prelude.IsPath(sf.FileName()) || sf.IsDeclarationFile {
			continue
		}
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindIdentifier:
				if !schema.IsAmbientNode(n) && isValueExprIdentifier(n) && !isProhibitedName(n.Text()) {
					if sym := c.check.GetSymbolAtLocation(n); sym != nil {
						if orig := resolveProhibitedOrigin(sym, map[*ast.Symbol]bool{}, 0); orig != "" {
							if d, okD := prohibitedGlobalDiag(orig, n.Text(), sf, n); okD {
								c.appendDiag(d)
							}
						}
					}
				}
			case ast.KindPropertyAccessExpression:
				if !schema.IsAmbientNode(n) {
					pa := n.AsPropertyAccessExpression()
					if sym := c.check.GetSymbolAtLocation(pa.Name()); sym != nil {
						if orig := resolveProhibitedOrigin(sym, map[*ast.Symbol]bool{}, 0); orig != "" {
							if d, okD := prohibitedGlobalDiag(orig, schema.TrimmedNodeText(sf, n), sf, n); okD {
								c.appendDiag(d)
							}
						}
					}
				}
			case ast.KindElementAccessExpression:
				if !schema.IsAmbientNode(n) {
					ea := n.AsElementAccessExpression()
					if ea.ArgumentExpression != nil && (ea.ArgumentExpression.Kind == ast.KindStringLiteral || ea.ArgumentExpression.Kind == ast.KindNoSubstitutionTemplateLiteral) {
						if objT := c.check.GetTypeAtLocation(ea.Expression); objT != nil {
							if propSym := c.check.GetPropertyOfType(objT, ea.ArgumentExpression.Text()); propSym != nil {
								if orig := resolveProhibitedOrigin(propSym, map[*ast.Symbol]bool{}, 0); orig != "" {
									if d, okD := prohibitedGlobalDiag(orig, schema.TrimmedNodeText(sf, n), sf, n); okD {
										c.appendDiag(d)
									}
								}
							}
						}
					}
				}
			}
			n.ForEachChild(walk)
			return false
		}
		sf.AsNode().ForEachChild(walk)
	}
}

const (
	tsfgMaxDiagnostics         = 256
	tsfgMaxInternalDiagnostics = tsfgMaxDiagnostics * 4
)

func (c *hirCompiler) isRootDiagFile(file string) bool {
	return file == "" || c.rootPath == "" || file == c.rootPath
}

func (c *hirCompiler) hasDiags() bool {
	return len(c.diags) > 0 || len(c.rootDiags) > 0 || len(c.otherDiags) > 0
}

func isErrorDiag(d schema.Diagnostic) bool {
	return d.Severity == "" || d.Severity == "error"
}

func (c *hirCompiler) hasErrorDiags() bool {
	for _, d := range c.diags {
		if isErrorDiag(d) {
			return true
		}
	}
	for _, d := range c.rootDiags {
		if isErrorDiag(d) {
			return true
		}
	}
	for _, d := range c.otherDiags {
		if isErrorDiag(d) {
			return true
		}
	}
	return false
}

func (c *hirCompiler) diagCount() int {
	if c.speculativeDepth > 0 {
		return c.speculativeErrors
	}
	return len(c.diags) + len(c.rootDiags) + len(c.otherDiags)
}

func (c *hirCompiler) diagBufferFullForFile(file string) bool {
	if c.speculativeDepth > 0 {
		return false
	}
	if c.isRootDiagFile(file) {
		return len(c.rootDiags) >= tsfgMaxInternalDiagnostics
	}
	return len(c.otherDiags) >= tsfgMaxInternalDiagnostics
}

func (c *hirCompiler) appendDiag(d schema.Diagnostic) {
	if c.speculativeDepth > 0 {
		if d.Severity == "" || d.Severity == "error" {
			c.speculativeErrors++
		}
		if len(c.speculativeDiags) < tsfgMaxDiagnostics {
			c.speculativeDiags = append(c.speculativeDiags, d)
		}
		return
	}
	if c.isRootDiagFile(d.Span.File) {
		if len(c.rootDiags) < tsfgMaxInternalDiagnostics {
			c.rootDiags = append(c.rootDiags, d)
		}
		return
	}
	if len(c.otherDiags) < tsfgMaxInternalDiagnostics {
		c.otherDiags = append(c.otherDiags, d)
	}
}

// runSpeculative executes fn with an isolated diagnostic collector so speculative probes
// never saturate against tsfgMaxDiagnostics and never mutate c.diags unless committed.
func (c *hirCompiler) runSpeculative(fn func()) (bool, []schema.Diagnostic) {
	prevErrors := c.speculativeErrors
	prevDiags := c.speculativeDiags
	c.speculativeDepth++
	c.speculativeErrors = 0
	c.speculativeDiags = nil
	fn()
	hadErr := c.speculativeErrors > 0
	captured := c.speculativeDiags
	c.speculativeDepth--
	c.speculativeErrors = prevErrors
	c.speculativeDiags = prevDiags
	return hadErr, captured
}

func nodeCleanOfSyntaxDiags(sf *ast.SourceFile, node *ast.Node, synDiags []*ast.Diagnostic) bool {
	if node == nil || sf == nil || len(synDiags) == 0 {
		return true
	}
	start := scanner.SkipTrivia(sf.Text(), node.Pos())
	end := node.End()
	for _, d := range synDiags {
		if d == nil {
			continue
		}
		dStart, dEnd := d.Pos(), d.End()
		if dEnd < dStart {
			dEnd = dStart
		}
		if (dStart < end && dEnd > start) || (dStart == dEnd && dStart >= start && dStart <= end) {
			return false
		}
	}
	return true
}

func (c *hirCompiler) isNodeSyntaxClean(sf *ast.SourceFile, node *ast.Node) bool {
	if sf == nil || node == nil {
		return true
	}
	synDs := c.synDiagsByFile[sf.FileName()]
	if len(synDs) == 0 {
		return true
	}
	return nodeCleanOfSyntaxDiags(sf, node, synDs)
}

func isSupersededProhibitedOrStdlibDiag(ctx context.Context, prog *compiler.Program, sf *ast.SourceFile, d *ast.Diagnostic) bool {
	if prog == nil || sf == nil || d == nil {
		return false
	}
	node := FindNodeAtPosition(sf, d.Pos())
	if node == nil {
		return false
	}
	switch d.Code() {
	case 2307:
		// Suppress TS2307 on dynamic `import("./x")` already diagnosed with r01-forbid-dynamic-import / r01-forbid-js-import.
		for cur := node; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindCallExpression && cur.AsCallExpression().Expression != nil &&
				unwrapProhibitedCallee(cur.AsCallExpression().Expression).Kind == ast.KindImportKeyword {
				return true
			}
		}
		return false
	case 2304, 2583:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) {
			switch node.Text() {
			case "Reflect", "Proxy", "eval", "Function", "JSON", "Date", "BigInt":
				return true
			}
		}
		return false
	case 2693:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) {
			if (node.Text() == "Object" || node.Text() == "Array") && node.Parent != nil && node.Parent.Kind == ast.KindPropertyAccessExpression && node.Parent.AsPropertyAccessExpression().Expression == node {
				return true
			}
		}
		return false
	case 2585:
		if node.Kind == ast.KindIdentifier && isValueExprIdentifier(node) && node.Text() == "Promise" {
			return true
		}
		return false
	case 2349:
		if node.Kind == ast.KindIdentifier && node.Text() == "Symbol" && node.Parent != nil && node.Parent.Kind == ast.KindCallExpression && node.Parent.AsCallExpression().Expression == node {
			chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
			defer rel()
			sym := chk.GetSymbolAtLocation(node)
			if sym == nil {
				return true
			}
			for _, decl := range sym.Declarations {
				if decl != nil && prelude.IsPath(ast.GetSourceFileOfNode(decl).FileName()) {
					return true
				}
			}
		}
		return false
	}
	return false
}

func (c *hirCompiler) isUnshadowedUnsupportedGlobal(id *ast.Node, name string) bool {
	if id == nil || id.Kind != ast.KindIdentifier || id.Text() != name {
		return false
	}
	if c == nil || c.check == nil {
		return false
	}
	sym := c.resolveSymbol(c.check.GetSymbolAtLocation(id))
	return sym == nil || c.isPreludeSymbol(sym)
}

func (c *hirCompiler) isDiagnosedProhibitedOrUnsupportedCallee(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	cal := unwrapProhibitedCallee(expr)
	if cal == nil {
		return false
	}
	switch cal.Kind {
	case ast.KindIdentifier:
		switch cal.Text() {
		case "eval", "Function", "Proxy", "Reflect":
			return true
		case "BigInt", "Symbol":
			return c.isUnshadowedUnsupportedGlobal(cal, cal.Text())
		}
	case ast.KindPropertyAccessExpression:
		pa := cal.AsPropertyAccessExpression()
		recv := unwrapProhibitedCallee(pa.Expression)
		if recv != nil && recv.Kind == ast.KindIdentifier {
			switch recv.Text() {
			case "Reflect", "Proxy":
				return true
			case "JSON", "Date", "BigInt", "Symbol", "Object", "Array", "Promise":
				return c.isUnshadowedUnsupportedGlobal(recv, recv.Text())
			}
		}
	}
	return false
}

func (c *hirCompiler) validateUnsupportedStdlibRefs(files []*ast.SourceFile) {
	if c == nil || c.check == nil {
		return
	}
	for _, sf := range files {
		if sf == nil || prelude.IsPath(sf.FileName()) || sf.IsDeclarationFile {
			continue
		}
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n == nil || schema.IsAmbientNode(n) {
				return false
			}
			switch n.Kind {
			case ast.KindCallExpression:
				ce := n.AsCallExpression()
				cal := unwrapProhibitedCallee(ce.Expression)
				if cal != nil && cal.Kind == ast.KindIdentifier {
					if cal.Text() == "BigInt" && c.isUnshadowedUnsupportedGlobal(cal, "BigInt") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `BigInt` is not supported in tsfg; use fixed-width i64/u64 scalars", sf, n)
						return false
					}
					if cal.Text() == "Symbol" && c.isUnshadowedUnsupportedGlobal(cal, "Symbol") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `Symbol` is not supported in tsfg", sf, n)
						return false
					}
				}
			case ast.KindNewExpression:
				ne := n.AsNewExpression()
				ctor := unwrapProhibitedCallee(ne.Expression)
				if ctor != nil && ctor.Kind == ast.KindIdentifier {
					if ctor.Text() == "Date" && c.isUnshadowedUnsupportedGlobal(ctor, "Date") {
						c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
							"JS `Date` is not supported in tsfg; pass timestamps explicitly from the host", sf, n)
						return false
					}
					if ctor.Text() == "Promise" && c.isUnshadowedUnsupportedGlobal(ctor, "Promise") {
						c.addError("r01-unsupported-async", "r01-async", "semantic",
							"JS `Promise` runtime API is not supported in tsfg", sf, n)
						return false
					}
				}
			case ast.KindPropertyAccessExpression:
				pa := n.AsPropertyAccessExpression()
				recv := unwrapProhibitedCallee(pa.Expression)
				if recv != nil && recv.Kind == ast.KindIdentifier {
					propName, _ := schema.SafePropNameText(pa.Name())
					switch recv.Text() {
					case "JSON":
						if c.isUnshadowedUnsupportedGlobal(recv, "JSON") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `JSON.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Date":
						if c.isUnshadowedUnsupportedGlobal(recv, "Date") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Date.%s` is not supported in tsfg; pass timestamps explicitly from the host", propName), sf, n)
							return false
						}
					case "BigInt":
						if c.isUnshadowedUnsupportedGlobal(recv, "BigInt") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `BigInt.%s` is not supported in tsfg; use fixed-width i64/u64 scalars", propName), sf, n)
							return false
						}
					case "Symbol":
						if propName != "dispose" && c.isUnshadowedUnsupportedGlobal(recv, "Symbol") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Symbol.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Object":
						if propName != "setPrototypeOf" && c.isUnshadowedUnsupportedGlobal(recv, "Object") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Object.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Array":
						if c.isUnshadowedUnsupportedGlobal(recv, "Array") {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS `Array.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					case "Promise":
						if c.isUnshadowedUnsupportedGlobal(recv, "Promise") {
							c.addError("r01-unsupported-async", "r01-async", "semantic",
								fmt.Sprintf("JS `Promise.%s` is not supported in tsfg", propName), sf, n)
							return false
						}
					}
				}
			case ast.KindIdentifier:
				if isValueExprIdentifier(n) {
					nm := n.Text()
					if nm == "JSON" || nm == "Date" || nm == "BigInt" {
						alreadyHandled := false
						if p := n.Parent; p != nil {
							switch p.Kind {
							case ast.KindCallExpression:
								alreadyHandled = p.AsCallExpression().Expression == n && nm == "BigInt"
							case ast.KindNewExpression:
								alreadyHandled = p.AsNewExpression().Expression == n && nm == "Date"
							case ast.KindPropertyAccessExpression:
								alreadyHandled = p.AsPropertyAccessExpression().Expression == n
							}
						}
						if !alreadyHandled && c.isUnshadowedUnsupportedGlobal(n, nm) {
							c.addError("r01-unsupported-stdlib", "r01-stdlib", "semantic",
								fmt.Sprintf("JS global `%s` is not supported in tsfg", nm), sf, n)
						}
					}
				}
			}
			n.ForEachChild(walk)
			return false
		}
		sf.AsNode().ForEachChild(walk)
	}
}

func isNullNarrowedOptionalChainDiag(ctx context.Context, prog *compiler.Program, sf *ast.SourceFile, d *ast.Diagnostic) bool {
	if prog == nil || sf == nil || d == nil {
		return false
	}
	node := FindNodeAtPosition(sf, d.Pos())
	if node == nil {
		return false
	}
	if d.Code() == 2349 || d.Code() == 2721 || d.Code() == 2722 {
		var callNode *ast.Node
		for cur := node; cur != nil; cur = cur.Parent {
			if cur.Kind == ast.KindCallExpression {
				callNode = cur
				break
			}
		}
		if callNode == nil {
			return false
		}
		ce := callNode.AsCallExpression()
		if ce.QuestionDotToken == nil && !ast.IsOptionalChain(callNode) {
			return false
		}
		callee := ce.Expression
		for callee != nil && callee.Kind == ast.KindParenthesizedExpression {
			callee = callee.AsParenthesizedExpression().Expression
		}
		if callee == nil || callee.Kind != ast.KindIdentifier {
			return false
		}
		chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
		defer rel()
		sym := chk.GetSymbolAtLocation(callee)
		if sym == nil {
			return false
		}
		declT := chk.GetTypeOfSymbol(sym)
		if declT == nil {
			return false
		}
		nonNullDecl := chk.GetNonNullableType(declT)
		if nonNullDecl == nil || nonNullDecl.Flags()&checker.TypeFlagsNever != 0 {
			return false
		}
		return len(chk.GetSignaturesOfType(nonNullDecl, checker.SignatureKindCall)) > 0
	}
	var paNode *ast.Node
	for cur := node; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindPropertyAccessExpression {
			paNode = cur
			break
		}
	}
	if paNode == nil {
		return false
	}
	pa := paNode.AsPropertyAccessExpression()
	if pa.QuestionDotToken == nil && !ast.IsOptionalChain(paNode) {
		return false
	}
	propName, ok := schema.SafePropNameText(pa.Name())
	if !ok || propName == "" {
		return false
	}
	recv := pa.Expression
	for recv != nil && recv.Kind == ast.KindParenthesizedExpression {
		recv = recv.AsParenthesizedExpression().Expression
	}
	if recv == nil || recv.Kind != ast.KindIdentifier {
		return false
	}
	chk, rel := prog.GetTypeCheckerForFileExclusive(ctx, sf)
	defer rel()
	sym := chk.GetSymbolAtLocation(recv)
	if sym == nil {
		return false
	}
	declT := chk.GetTypeOfSymbol(sym)
	if declT == nil {
		return false
	}
	nonNullDecl := chk.GetNonNullableType(declT)
	if nonNullDecl == nil || nonNullDecl.Flags()&checker.TypeFlagsNever != 0 {
		return false
	}
	return chk.GetPropertyOfType(nonNullDecl, propName) != nil
}

func (c *hirCompiler) addUpstreamDiag(d *ast.Diagnostic, phase string) {
	if d == nil {
		return
	}
	sf := d.File()
	isRoot := sf == nil || c.rootPath == "" || sf.FileName() == c.rootPath
	if c.speculativeDepth == 0 {
		if isRoot && c.rootUpstreamDiagCount >= tsfgMaxDiagnostics {
			return
		}
		if !isRoot && c.otherUpstreamDiagCount >= tsfgMaxDiagnostics {
			return
		}
	}
	sp := schema.Span{}
	if sf != nil {
		pm := sf.GetPositionMap()
		startB := d.Pos()
		endB := d.End()
		if startB < 0 {
			startB = 0
		}
		if endB < startB {
			endB = startB
		}
		if endB > len(sf.Text()) {
			endB = len(sf.Text())
		}
		sl, sc := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, startB)
		el, ec := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, endB)
		sp = schema.Span{
			File:      sf.FileName(),
			Start:     pm.UTF8ToUTF16(startB),
			End:       pm.UTF8ToUTF16(endB),
			StartLine: sl,
			StartCol:  int(sc),
			EndLine:   el,
			EndCol:    int(ec),
		}
	}
	code := fmt.Sprintf("TS%d", d.Code())
	ruleID := "r01-typescript-baseline"
	msg := sanitizeTsfgScalarBrandInMsg(d.Localize(locale.Default))
	// Map upstream TS scalar/shift/super diagnostics to canonical R01 codes where applicable.
	if d.Code() == 17009 || d.Code() == 17011 {
		code = "r01-ctor-super"
		ruleID = "r01-classes"
	} else if d.Code() == 2363 && sf != nil {
		// Check if diagnostic falls inside a shift expression (`<<`, `>>`, `>>>`)
		if node := FindNodeAtPosition(sf, d.Pos()); node != nil {
			for cur := node; cur != nil; cur = cur.Parent {
				if cur.Kind == ast.KindBinaryExpression {
					op := cur.AsBinaryExpression().OperatorToken.Kind
					if op == ast.KindLessThanLessThanToken || op == ast.KindGreaterThanGreaterThanToken || op == ast.KindGreaterThanGreaterThanGreaterThanToken {
						code = "r01-d-shift-count-type"
						ruleID = "r01-shifts"
					}
					break
				}
			}
		}
	} else if d.Code() == 2540 && sf != nil {
		if node := FindNodeAtPosition(sf, d.Pos()); node != nil {
			for cur := node; cur != nil; cur = cur.Parent {
				if cur.Kind == ast.KindFunctionDeclaration && hasAstDecoratorName(cur, "system") {
					code = "r10-kernel-illegal-effect"
					ruleID = "r01-kernel"
					break
				}
			}
		}
	} else if litCode, litRule := c.classifyUpstreamLiteralScalarMismatch(d, sf, msg); litCode != "" {
		code = litCode
		ruleID = litRule
	} else if isBoolNum, isScalarPair := classifyUpstreamScalarMismatch(d, msg); isBoolNum {
		code = "r01-d-scalar-type"
		ruleID = "r01-bool"
	} else if isScalarPair {
		code = "r01-d-scalar-type"
		ruleID = "r01-conversions"
	}
	if c.speculativeDepth == 0 {
		if isRoot {
			c.rootUpstreamDiagCount++
		} else {
			c.otherUpstreamDiagCount++
		}
	}
	c.appendDiag(schema.Diagnostic{
		Code:         code,
		RuleID:       ruleID,
		Phase:        phase,
		Severity:     "error",
		Message:      msg,
		Span:         sp,
		UpstreamCode: d.Code(),
	})
}

func sanitizeTsfgScalarBrandInMsg(msg string) string {
	if !strings.Contains(msg, "__tsfgScalarBrand") {
		return msg
	}
	for _, sc := range []string{"i8", "i16", "i32", "i64", "isize", "u8", "u16", "u32", "u64", "usize", "f16", "f32", "f64", "fx32", "fx64"} {
		for _, pat := range []string{
			`number & { readonly [__tsfgScalarBrand]: "` + sc + `"; }`,
			`number & { readonly [__tsfgScalarBrand]: "` + sc + `" }`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `"; } & number`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `" } & number`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `"; }`,
			`{ readonly [__tsfgScalarBrand]: "` + sc + `" }`,
		} {
			if strings.Contains(msg, pat) {
				msg = strings.ReplaceAll(msg, pat, sc)
			}
		}
	}
	return msg
}

func (c *hirCompiler) isDeclaredEnumTypeText(src string) bool {
	if c == nil || src == "" {
		return false
	}
	base := src
	if idx := strings.LastIndex(base, ")."); idx >= 0 {
		base = base[idx+2:]
	}
	firstSeg := base
	if dot := strings.IndexByte(firstSeg, '.'); dot >= 0 {
		firstSeg = firstSeg[:dot]
	}
	lastSeg := base
	if dot := strings.LastIndexByte(lastSeg, '.'); dot >= 0 {
		lastSeg = lastSeg[dot+1:]
	}
	for _, f := range c.allNonPrelude {
		found := false
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if found || n == nil {
				return true
			}
			if n.Kind == ast.KindEnumDeclaration && n.Name() != nil {
				nm := n.Name().Text()
				if nm == base || nm == firstSeg || nm == lastSeg {
					found = true
					return true
				}
			}
			n.ForEachChild(walk)
			return false
		}
		f.AsNode().ForEachChild(walk)
		if found {
			return true
		}
	}
	return false
}

func (c *hirCompiler) classifyUpstreamLiteralScalarMismatch(d *ast.Diagnostic, sf *ast.SourceFile, topMsg string) (string, string) {
	if d == nil || (d.Code() != 2322 && d.Code() != 2345) {
		return "", ""
	}
	var quoted []string
	for i := 0; i < len(topMsg); i++ {
		if topMsg[i] != '\'' {
			continue
		}
		end := strings.IndexByte(topMsg[i+1:], '\'')
		if end < 0 {
			break
		}
		quoted = append(quoted, topMsg[i+1:i+1+end])
		i = i + 1 + end
	}
	if len(quoted) != 2 {
		return "", ""
	}
	src, dst := strings.TrimSpace(quoted[0]), strings.TrimSpace(quoted[1])
	if !prelude.ScalarTypes[dst] || dst == "bool" {
		return "", ""
	}
	// Check whether src is a numeric literal string (e.g. "128", "-1", "1.5", "65520", "2147483648"),
	// or widened 'number' from a numeric literal expression in the AST at d.Pos().
	classifyRawLit := func(rawTok string, negated bool) (string, string) {
		isHex := strings.HasPrefix(rawTok, "0x") || strings.HasPrefix(rawTok, "0X")
		isFloat := !isHex && strings.ContainsAny(rawTok, ".eE")
		if dst == "f16" || dst == "f32" || dst == "f64" {
			if _, _, ok := compat.ParseFloatLiteralToTarget(rawTok, negated, dst); !ok {
				return "r01-d-float-overflow", "r01-literals"
			}
			return "r01-d-scalar-type", "r01-conversions"
		}
		if _, isInt := prelude.IntScalars[dst]; isInt {
			if isFloat {
				return "r01-d-scalar-type", "r01-conversions"
			}
			return "r01-d-integer-range", "r01-literals"
		}
		return "", ""
	}
	numStr := src
	neg := false
	if strings.HasPrefix(numStr, "-") {
		neg = true
		numStr = numStr[1:]
	} else if strings.HasPrefix(numStr, "+") {
		numStr = numStr[1:]
	}
	isNumLitSrc := false
	if len(numStr) > 0 && numStr[0] >= '0' && numStr[0] <= '9' {
		if _, err := strconv.ParseFloat(src, 64); err == nil {
			isNumLitSrc = true
		}
	}
	if sf != nil {
		if node := FindNodeAtPosition(sf, d.Pos()); node != nil {
			var expr *ast.Node
			for cur := node; cur != nil; cur = cur.Parent {
				switch cur.Kind {
				case ast.KindReturnStatement:
					expr = cur.AsReturnStatement().Expression
				case ast.KindVariableDeclaration:
					expr = cur.AsVariableDeclaration().Initializer
				case ast.KindParameter:
					expr = cur.AsParameterDeclaration().Initializer
				case ast.KindPropertyDeclaration:
					expr = cur.AsPropertyDeclaration().Initializer
				case ast.KindPropertyAssignment:
					expr = cur.AsPropertyAssignment().Initializer
				case ast.KindShorthandPropertyAssignment:
					expr = cur.AsShorthandPropertyAssignment().ObjectAssignmentInitializer
				case ast.KindBinaryExpression:
					if cur.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						expr = cur.AsBinaryExpression().Right
					}
				case ast.KindNumericLiteral, ast.KindPrefixUnaryExpression:
					expr = cur
				}
				if expr != nil {
					break
				}
			}
			if (src == "number" || isNumLitSrc) && expr != nil {
				litNeg := false
				litExpr := expr
				for litExpr != nil {
					if litExpr.Kind == ast.KindParenthesizedExpression {
						litExpr = litExpr.AsParenthesizedExpression().Expression
						continue
					}
					if litExpr.Kind == ast.KindPrefixUnaryExpression {
						pu := litExpr.AsPrefixUnaryExpression()
						if pu.Operator == ast.KindMinusToken {
							litNeg = !litNeg
							litExpr = pu.Operand
							continue
						}
						if pu.Operator == ast.KindPlusToken {
							litExpr = pu.Operand
							continue
						}
					}
					break
				}
				if litExpr != nil && litExpr.Kind == ast.KindNumericLiteral {
					rawTok := schema.TrimmedNodeText(sf, litExpr)
					return classifyRawLit(rawTok, litNeg)
				}
			}
		}
	}
	if isNumLitSrc {
		return classifyRawLit(numStr, neg)
	}
	if c.isDeclaredEnumTypeText(src) {
		return "r01-d-scalar-type", "r01-conversions"
	}
	return "", ""
}

func hasAstDecoratorName(node *ast.Node, target string) bool {
	if node == nil {
		return false
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr != nil && expr.Kind == ast.KindIdentifier && expr.Text() == target {
			return true
		}
	}
	return false
}

func classifyUpstreamScalarMismatch(d *ast.Diagnostic, topMsg string) (isBoolNum bool, isScalarPair bool) {
	if d == nil {
		return false, false
	}
	switch d.Code() {
	case 2322, 2345, 2352, 2367, 2415, 2416, 2420, 2430, 2326, 2365, 2678:
	default:
		return false, false
	}
	isIdentChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
	}
	checkMsg := func(msg string) (bool, bool) {
		hasBool := false
		hasNeverTarget := strings.Contains(msg, "to type 'never'") || strings.Contains(msg, "parameter of type 'never'")
		numScalars := map[string]bool{}
		// Inspect tokens inside single-quoted type snippets ('...').
		for i := 0; i < len(msg); i++ {
			if msg[i] != '\'' {
				continue
			}
			end := strings.IndexByte(msg[i+1:], '\'')
			if end < 0 {
				break
			}
			snip := msg[i+1 : i+1+end]
			i = i + 1 + end
			for j := 0; j < len(snip); {
				if !isIdentChar(snip[j]) {
					j++
					continue
				}
				k := j
				for k < len(snip) && isIdentChar(snip[k]) {
					k++
				}
				tok := snip[j:k]
				j = k
				if tok == "boolean" || tok == "bool" {
					hasBool = true
				} else if tok == "number" {
					numScalars["number"] = true
				} else if prelude.ScalarTypes[tok] && tok != "bool" {
					numScalars[tok] = true
				}
			}
		}
		if hasBool && len(numScalars) > 0 {
			return true, false
		}
		if hasNeverTarget && len(numScalars) > 0 {
			return false, true
		}
		if len(numScalars) >= 2 {
			// `number` and `f64` are synonyms; distinct numeric widths are mismatches.
			if len(numScalars) == 2 && numScalars["number"] && numScalars["f64"] {
				return false, false
			}
			return false, true
		}
		return false, false
	}
	if bn, sp := checkMsg(topMsg); bn || sp {
		return bn, sp
	}
	var walkChain func(chain []*ast.Diagnostic) (bool, bool)
	walkChain = func(chain []*ast.Diagnostic) (bool, bool) {
		for _, sub := range chain {
			if sub == nil {
				continue
			}
			if bn, sp := checkMsg(sub.Localize(locale.Default)); bn || sp {
				return bn, sp
			}
			if bn, sp := walkChain(sub.MessageChain()); bn || sp {
				return bn, sp
			}
		}
		return false, false
	}
	return walkChain(d.MessageChain())
}

func (c *hirCompiler) addError(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node) {
	if (node == nil || (file != nil && ast.GetSourceFileOfNode(node) != file)) &&
		c.compatChecker.FallbackNode() != nil && (file == nil || ast.GetSourceFileOfNode(c.compatChecker.FallbackNode()) == file) {
		node = c.compatChecker.FallbackNode()
	}
	c.appendDiag(schema.MakeDiag(code, ruleID, phase, msg, file, node, 0))
}

func sortAndDedupDiags(ds []schema.Diagnostic) []schema.Diagnostic {
	sort.SliceStable(ds, func(i, j int) bool {
		a, b := ds[i], ds[j]
		if a.Span.File != b.Span.File {
			return a.Span.File < b.Span.File
		}
		if a.Span.Start != b.Span.Start {
			return a.Span.Start < b.Span.Start
		}
		if a.Span.End != b.Span.End {
			return a.Span.End < b.Span.End
		}
		return a.Code < b.Code
	})
	if len(ds) <= 1 {
		return ds
	}
	type diagKey struct {
		file  string
		start int
		end   int
		code  string
		msg   string
	}
	seen := make(map[diagKey]bool, len(ds))
	dedup := ds[:0]
	for _, d := range ds {
		k := diagKey{file: d.Span.File, start: d.Span.Start, end: d.Span.End, code: d.Code, msg: d.Message}
		if seen[k] {
			continue
		}
		seen[k] = true
		dedup = append(dedup, d)
	}
	return dedup
}

func (c *hirCompiler) sortDiags() {
	rootDs := append([]schema.Diagnostic(nil), c.rootDiags...)
	otherDs := append([]schema.Diagnostic(nil), c.otherDiags...)
	for _, d := range c.diags {
		if c.isRootDiagFile(d.Span.File) {
			rootDs = append(rootDs, d)
		} else {
			otherDs = append(otherDs, d)
		}
	}
	rootDs = sortAndDedupDiags(rootDs)
	otherDs = sortAndDedupDiags(otherDs)
	c.rootDiags = nil
	c.otherDiags = nil
	if len(rootDs) >= tsfgMaxDiagnostics {
		c.diags = rootDs[:tsfgMaxDiagnostics]
		return
	}
	need := tsfgMaxDiagnostics - len(rootDs)
	if need > len(otherDs) {
		need = len(otherDs)
	}
	c.diags = sortAndDedupDiags(append(rootDs, otherDs[:need]...))
}

func (c *hirCompiler) resolveSymbol(sym *ast.Symbol) *ast.Symbol {
	if sym == nil {
		return nil
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := c.check.GetAliasedSymbol(sym); aliased != nil {
			return aliased
		}
	}
	return sym
}

func hasExportModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsExport != 0
}

func hasOverrideModifier(node *ast.Node) bool {
	return node != nil && node.ModifierFlags()&ast.ModifierFlagsOverride != 0
}

// isOwnedPreludeSymbol verifies that sym's declarations all originate in prelude.Path,
// preventing user-defined local functions from spoofing tsfg compile-time decorators.
func isOwnedPreludeSymbol(check *checker.Checker, ident *ast.Node) bool {
	if check == nil || ident == nil {
		return false
	}
	sym := check.GetSymbolAtLocation(ident)
	if sym == nil {
		return false
	}
	if sym.Flags&ast.SymbolFlagsAlias != 0 {
		if aliased := check.GetAliasedSymbol(sym); aliased != nil {
			sym = aliased
		}
	}
	if sym == nil || len(sym.Declarations) == 0 {
		return false
	}
	for _, decl := range sym.Declarations {
		sf := ast.GetSourceFileOfNode(decl)
		if sf == nil || !prelude.IsPath(sf.FileName()) {
			return false
		}
	}
	return true
}

func extractOwnedDecorators(check *checker.Checker, node *ast.Node) ([]string, map[string]*ast.Node) {
	var names []string
	args := map[string]*ast.Node{}
	if node == nil {
		return names, args
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		if expr == nil {
			continue
		}
		var callee *ast.Node
		var firstArg *ast.Node
		isCall := false
		if expr.Kind == ast.KindIdentifier {
			callee = expr
		} else if expr.Kind == ast.KindCallExpression {
			isCall = true
			ce := expr.AsCallExpression()
			if ce.Expression != nil && ce.Expression.Kind == ast.KindIdentifier {
				callee = ce.Expression
				if ce.Arguments != nil && len(ce.Arguments.Nodes) > 0 {
					firstArg = ce.Arguments.Nodes[0]
				}
			}
		}
		if callee == nil || !isOwnedPreludeSymbol(check, callee) {
			continue
		}
		name := callee.Text()
		if isCall && !isOwnedCallableDecorator(name) {
			continue
		}
		if !isCall && !isP0P1BareDecorator(name) {
			switch name {
			case "value", "tsfgValue", "component", "tsfgComponent", "abi", "system", "gpu_kernel",
				"no_alloc", "no_gc", "no_host_io", "must_use", "interpreted", "fast_math", "fastMath":
			default:
				continue
			}
		}
		if name == "tsfgValue" {
			name = "value"
		} else if name == "tsfgComponent" {
			name = "component"
		} else if name == "fastMath" {
			name = "fast_math"
		}
		names = append(names, name)
		if firstArg != nil {
			args[name] = firstArg
		}
	}
	return names, args
}

func hasDecorator(names []string, target string) bool {
	return slices.Contains(names, target)
}

func (c *hirCompiler) validateNodeDecorators(sf *ast.SourceFile, node *ast.Node, targetKind string) ([]string, map[string]*ast.Node) {
	names, args := extractOwnedDecorators(c.check, node)
	if node == nil {
		return names, args
	}
	for _, dec := range node.Decorators() {
		expr := dec.AsDecorator().Expression
		var callee *ast.Node
		isCall := false
		if expr != nil {
			if expr.Kind == ast.KindIdentifier {
				callee = expr
			} else if expr.Kind == ast.KindCallExpression && expr.AsCallExpression().Expression != nil && expr.AsCallExpression().Expression.Kind == ast.KindIdentifier {
				callee = expr.AsCallExpression().Expression
				isCall = true
			}
		}
		if callee == nil || !isOwnedPreludeSymbol(c.check, callee) {
			dText := schema.TrimmedNodeText(sf, dec)
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				fmt.Sprintf("unsupported or shadowed decorator '%s'; only tsfg prelude decorators are supported", dText), sf, dec)
		} else if isCall && !isOwnedCallableDecorator(callee.Text()) {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				fmt.Sprintf("decorator '@%s' does not accept call arguments", callee.Text()), sf, dec)
		}
	}
	if hasDecorator(names, MarkerInterpreted) {
		c.validateInterpretedDecorator(sf, node)
	}
	switch targetKind {
	case "class":
		if hasDecorator(names, "value") && hasDecorator(names, "component") {
			c.addError("r01-conflicting-decorators", "r01-decorators", "types",
				"a class cannot combine both @value and @component decorators", sf, node)
		}
		if hasDecorator(names, "system") {
			c.addError("r10-kernel-illegal-effect", "r01-kernel", "types",
				"@system can only decorate top-level functions, not classes", sf, node)
		}
		if hasDecorator(names, "gpu_kernel") {
			c.addError("r11-gpu-illegal-effect", "r01-gpu", "types",
				"@gpu_kernel can only decorate top-level functions, not classes", sf, node)
		}
		for _, fnMarker := range []string{"no_alloc", "no_gc", "no_host_io", "must_use", "fast_math", "coroutine", "stage", "on_add", "on_remove", "hierarchy_propagate", "rollback_safe", "test", "test_dual_tier", "max_fuel", "max_alloc_bytes", "property_test"} {
			if hasDecorator(names, fnMarker) {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					fmt.Sprintf("@%s can only decorate top-level functions or methods, not classes", fnMarker), sf, node)
			}
		}
		if hasDecorator(names, MarkerInterpreted) {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@interpreted can only decorate top-level functions or methods, not classes", sf, node)
		}
	case "function":
		if hasDecorator(names, "system") && hasDecorator(names, "gpu_kernel") {
			c.addError("r01-conflicting-decorators", "r01-decorators", "types",
				"a function cannot combine both @system and @gpu_kernel decorators", sf, node)
		}
		if hasDecorator(names, "gpu_kernel") && hasDecorator(names, MarkerInterpreted) {
			c.addError("TSFG-ERR-CONFLICTING-TIER", "r01-tier-execution", "types",
				"a function cannot combine both @gpu_kernel and @interpreted decorators (GPU SPIR-V kernels cannot execute in the VM interpreter)", sf, node)
		}
		if hasDecorator(names, "gpu_kernel") && hasDecorator(names, MarkerCoroutine) {
			c.addError("r03-coro-gpu-forbidden", "r01-gpu", "types",
				"a function cannot combine both @gpu_kernel and @coroutine decorators", sf, node)
		}
		if hasDecorator(names, "value") {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@value can only decorate classes, not functions", sf, node)
		}
		if hasDecorator(names, "component") && !hasDecorator(names, MarkerCoroutine) {
			c.addError("r01-unsupported-decorator", "r01-decorators", "types",
				"@component on a function requires @coroutine (use @component on classes or @coroutine @component on generators)", sf, node)
		}
		for _, netDec := range []string{"net_sync", "net_bits", "net_quantize"} {
			if hasDecorator(names, netDec) {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					fmt.Sprintf("@%s can only decorate component fields or classes, not functions", netDec), sf, node)
			}
		}
	case "member":
		if len(names) > 0 {
			isMethod := node.Kind == ast.KindMethodDeclaration
			isProp := node.Kind == ast.KindPropertyDeclaration
			isStaticMethod := isMethod && schema.HasStaticModifier(node)
			if isProp {
				for _, dname := range names {
					if dname != "net_sync" && dname != "net_bits" && dname != "net_quantize" {
						c.addError("r01-unsupported-decorator", "r01-decorators", "types",
							fmt.Sprintf("decorator '@%s' is not supported on fields; only @net_sync, @net_bits, and @net_quantize are allowed", dname), sf, node)
					}
				}
			} else if !isMethod {
				c.addError("r01-unsupported-decorator", "r01-decorators", "types",
					"tsfg compile-time decorators are only supported on top-level functions, classes, methods, and component fields", sf, node)
			} else if isStaticMethod {
				for _, dname := range names {
					if !isFunctionGuardMarker(dname) && dname != MarkerInterpreted && dname != MarkerCoroutine {
						c.addError("r01-unsupported-decorator", "r01-decorators", "types",
							fmt.Sprintf("decorator '@%s' is not supported on static methods; only @no_alloc, @no_gc, @no_host_io, @must_use, @interpreted, and @coroutine are allowed", dname), sf, node)
					}
				}
			} else {
				for _, dname := range names {
					if dname != MarkerInterpreted && dname != MarkerCoroutine {
						c.addError("r01-unsupported-decorator", "r01-decorators", "types",
							fmt.Sprintf("decorator '@%s' is not supported on instance methods; only @interpreted and @coroutine are allowed on instance methods", dname), sf, node)
					}
				}
			}
		}
	}
	return names, args
}
