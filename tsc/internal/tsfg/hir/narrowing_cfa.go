// SPDX-License-Identifier: Apache-2.0
// Control-flow union narrowing and enclosing discriminant narrowing.
package hir

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

func (c *hirCompiler) narrowUnionTypeByCFA(baseType string, recvNode *ast.Node, typeSubst map[string]string, checkerSubst map[*checker.Type]*checker.Type) string {
	if baseType == "" || recvNode == nil || c.check == nil {
		return baseType
	}
	clean := types.RemoveNullishUnion(baseType)
	parts := types.SplitUnionTopLevel(clean)
	if c.symMayBeMutatedByInterveningCall(recvNode) {
		return baseType
	}
	recvCT := c.check.GetTypeAtLocation(recvNode)
	if recvCT == nil {
		return baseType
	}
	preserveNullish := func(out string) string {
		origParts := types.SplitUnionTopLevel(baseType)
		hasNull := slices.Contains(origParts, "null")
		hasUndef := slices.Contains(origParts, "undefined")
		if hasNull || hasUndef {
			ctHasNull := recvCT.Flags()&checker.TypeFlagsNull != 0
			ctHasUndef := recvCT.Flags()&checker.TypeFlagsUndefined != 0
			if recvCT.IsUnion() {
				for _, nt := range recvCT.Types() {
					if nt.Flags()&checker.TypeFlagsNull != 0 {
						ctHasNull = true
					}
					if nt.Flags()&checker.TypeFlagsUndefined != 0 {
						ctHasUndef = true
					}
				}
			}
			if hasNull && ctHasNull {
				out = types.CanonicalUnion([]string{out, "null"})
			}
			if hasUndef && ctHasUndef {
				out = types.CanonicalUnion([]string{out, "undefined"})
			}
		}
		return out
	}
	if len(parts) <= 1 {
		// Narrow `unknown` (e.g. `unknown` params, `unknown` properties, and `catch (e)` bindings) via `instanceof` / `typeof` / type guards.
		// Only run when the underlying declaration is genuinely `unknown` (never on unresolved pre-scan or error-tainted locals).
		if clean == "unknown" {
			if c.inferringPreScan || recvCT.Flags()&(checker.TypeFlagsUnknown|checker.TypeFlagsAny) != 0 {
				return baseType
			}
			isDeclaredUnknown := false
			unwrappedNode := recvNode
			for unwrappedNode != nil && unwrappedNode.Kind == ast.KindParenthesizedExpression {
				unwrappedNode = unwrappedNode.AsParenthesizedExpression().Expression
			}
			var declSym *ast.Symbol
			if unwrappedNode != nil {
				switch unwrappedNode.Kind {
				case ast.KindIdentifier:
					declSym = c.resolveSymbol(c.check.GetSymbolAtLocation(unwrappedNode))
				case ast.KindPropertyAccessExpression:
					declSym = c.resolveSymbol(c.check.GetSymbolAtLocation(unwrappedNode.AsPropertyAccessExpression().Name()))
				}
			}
			if declSym != nil {
				decl := declSym.ValueDeclaration
				if decl == nil && len(declSym.Declarations) > 0 {
					decl = declSym.Declarations[0]
				}
				if decl != nil {
					if decl.Kind == ast.KindVariableDeclaration && decl.Parent != nil && decl.Parent.Kind == ast.KindCatchClause {
						isDeclaredUnknown = true
					} else if dt := c.check.GetTypeOfSymbolAtLocation(declSym, decl); dt != nil && dt.Flags()&checker.TypeFlagsUnknown != 0 {
						isDeclaredUnknown = true
					}
				}
			}
			if !isDeclaredUnknown {
				return baseType
			}
			if resolved := c.resolveCheckerType(recvCT, checkerSubst, 0); resolved != "" && resolved != "unknown" {
				return resolved
			}
			return baseType
		}
		// Narrow single class/interface/struct/Readonly views (e.g. `Base -> Derived`, `I -> Impl`, `Readonly<Base> -> Readonly<Derived>`).
		if len(parts) != 1 || prelude.ScalarTypes[clean] || clean == "string" || clean == "void" || clean == "never" || clean == "bigint" {
			return baseType
		}
		isDeepRO := strings.HasPrefix(clean, "ro:deep:")
		isRO := isDeepRO
		rawClean := clean
		if b := c.readonlyViewBase[clean]; b != "" {
			isRO = true
			rawClean = b
		}
		baseTD := c.typeByID[rawClean]
		if baseTD == nil {
			return baseType
		}
		narrowedSingle := c.check.GetNonNullableType(recvCT)
		if narrowedSingle == nil || narrowedSingle.Flags()&(checker.TypeFlagsUnknown|checker.TypeFlagsAny|checker.TypeFlagsNever) != 0 {
			return baseType
		}
		var singleArms []*checker.Type
		if narrowedSingle.IsUnion() {
			for _, nt := range narrowedSingle.Types() {
				if nt != nil && nt.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
					singleArms = append(singleArms, nt)
				}
			}
		} else if narrowedSingle.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
			singleArms = []*checker.Type{narrowedSingle}
		}
		if len(singleArms) == 0 {
			return baseType
		}
		wrapRO := func(tid string) string {
			if isDeepRO {
				return c.makeDeepReadonlyType(tid, 0)
			}
			if isRO {
				return c.makeReadonlyType(tid, 0)
			}
			return tid
		}
		var refineSingleArm func(nArm *checker.Type, depth int) (string, bool, bool)
		refineSingleArm = func(nArm *checker.Type, depth int) (string, bool, bool) {
			if nArm == nil || depth > 8 {
				return "", false, false
			}
			if nArm.Flags()&checker.TypeFlagsIntersection != 0 {
				var bestClass, bestOther string
				for _, m := range nArm.Types() {
					if r, refined, ok := refineSingleArm(m, depth+1); ok && refined {
						rawR := r
						if b := c.readonlyViewBase[r]; b != "" {
							rawR = b
						}
						if td := c.typeByID[rawR]; td != nil && td.Kind == "class" {
							bestClass = r
						} else if bestOther == "" {
							bestOther = r
						}
					}
				}
				if bestClass != "" {
					return bestClass, true, true
				}
				if bestOther != "" {
					return bestOther, true, true
				}
				return clean, false, true
			}
			sym := nArm.Symbol()
			if sym == nil || nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) == 0 {
				return clean, false, true
			}
			nDecl := sym.ValueDeclaration
			if nDecl == nil && len(sym.Declarations) > 0 {
				nDecl = sym.Declarations[0]
			}
			// Preserve existing monomorphized generic scalar args when declaration is unchanged (e.g. `Box<i8>`).
			if nDecl != nil && c.classDeclByTypeID[baseTD.ID] != nil && c.classDeclByTypeID[baseTD.ID] == nDecl {
				return clean, false, true
			}
			nTD := c.typeBySym[sym]
			if nTD != nil && nTD.ID == baseTD.ID {
				return clean, false, true
			}
			var candID string
			if nTD != nil && (nArm.ObjectFlags()&checker.ObjectFlagsReference == 0 || len(c.check.GetTypeArguments(nArm)) == 0) {
				candID = nTD.ID
			} else {
				candID = c.resolveCheckerType(nArm, checkerSubst, 0)
			}
			if candID == "" || candID == "unknown" {
				return clean, false, true
			}
			rawCand := candID
			if b := c.readonlyViewBase[candID]; b != "" {
				rawCand = b
			}
			candTD := c.typeByID[rawCand]
			if candTD == nil || candTD.ID == baseTD.ID {
				return clean, false, true
			}
			isSubtype := c.isSubclassOf(candTD, baseTD) ||
				slices.Contains(candTD.Implements, baseTD.ID) ||
				(baseTD.Kind != "class" && c.typeStructurallyHasShape(candTD, baseTD))
			if !isSubtype {
				return clean, false, true
			}
			return wrapRO(candTD.ID), true, true
		}
		var refinedArms []string
		refinedSet := map[string]bool{}
		refinedAny := false
		for _, arm := range singleArms {
			r, refined, ok := refineSingleArm(arm, 0)
			if !ok || r == "" {
				return baseType
			}
			if refined {
				refinedAny = true
			}
			if !refinedSet[r] {
				refinedSet[r] = true
				refinedArms = append(refinedArms, r)
			}
		}
		if !refinedAny || len(refinedArms) == 0 {
			return baseType
		}
		return preserveNullish(types.CanonicalUnion(refinedArms))
	}
	narrowed := c.check.GetNonNullableType(recvCT)
	if narrowed == nil {
		return baseType
	}
	var narrowedArms []*checker.Type
	if narrowed.IsUnion() {
		for _, nt := range narrowed.Types() {
			if nt != nil && nt.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
				narrowedArms = append(narrowedArms, nt)
			}
		}
	} else if narrowed.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) == 0 {
		narrowedArms = []*checker.Type{narrowed}
	}
	if len(narrowedArms) == 0 {
		return baseType
	}
	partSet := map[string]bool{}
	for _, p := range parts {
		partSet[p] = true
	}
	var matchCheckerArm func(nArm *checker.Type, depth int) ([]string, bool)
	matchCheckerArm = func(nArm *checker.Type, depth int) ([]string, bool) {
		if nArm == nil || depth > 8 {
			return nil, false
		}
		if nArm.Flags()&checker.TypeFlagsNever != 0 {
			return nil, true
		}
		if nArm.IsUnion() {
			seen := map[string]bool{}
			var out []string
			for _, uArm := range nArm.Types() {
				if uArm == nil || uArm.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
					continue
				}
				ms, ok := matchCheckerArm(uArm, depth+1)
				if !ok {
					return nil, false
				}
				for _, m := range ms {
					if !seen[m] {
						seen[m] = true
						out = append(out, m)
					}
				}
			}
			return out, true
		}
		if sName, ok := c.check.TSFGScalarBrand(nArm); ok {
			if partSet[sName] {
				return []string{sName}, true
			}
			return nil, true
		}
		if nArm.Flags()&checker.TypeFlagsTypeParameter != 0 {
			if checkerSubst != nil {
				if sub, ok := checkerSubst[nArm]; ok && sub != nil && sub != nArm {
					return matchCheckerArm(sub, depth+1)
				}
			}
			if sym := nArm.Symbol(); sym != nil && typeSubst != nil {
				if st, ok := typeSubst[sym.Name]; ok && st != "" {
					var out []string
					seen := map[string]bool{}
					for _, sp := range types.SplitUnionTopLevel(types.RemoveNullishUnion(st)) {
						if partSet[sp] && !seen[sp] {
							seen[sp] = true
							out = append(out, sp)
						}
					}
					if len(out) > 0 {
						return out, true
					}
				}
			}
			return nil, false
		}
		if nArm.Flags()&checker.TypeFlagsIntersection != 0 {
			var curSet map[string]bool
			resolvedAny := false
			for _, m := range nArm.Types() {
				ms, ok := matchCheckerArm(m, depth+1)
				if !ok {
					return nil, false
				}
				resolvedAny = true
				nextSet := map[string]bool{}
				for _, p := range ms {
					if curSet == nil || curSet[p] {
						nextSet[p] = true
					}
				}
				curSet = nextSet
			}
			if !resolvedAny {
				return nil, false
			}
			var out []string
			for _, p := range parts {
				if curSet[p] {
					out = append(out, p)
				}
			}
			return out, true
		}
		var armMatches []string
		// 1. Zero-side-effect nominal / primitive match (never calls resolveCheckerType on objects
		//    so CFA narrowing never interns throwaway struct_lits or bogus `Box__f64` monomorphizations!).
		if nArm.Flags()&checker.TypeFlagsStringLike != 0 {
			if partSet["string"] {
				armMatches = append(armMatches, "string")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsBooleanLike != 0 {
			if partSet["bool"] {
				armMatches = append(armMatches, "bool")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsBigIntLike != 0 {
			if partSet["bigint"] {
				armMatches = append(armMatches, "bigint")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNull != 0 {
			if partSet["null"] {
				armMatches = append(armMatches, "null")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsUndefined != 0 {
			if partSet["undefined"] {
				armMatches = append(armMatches, "undefined")
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNumberLike != 0 {
			for _, p := range parts {
				if prelude.ScalarTypes[p] && p != "bool" {
					armMatches = append(armMatches, p)
				}
			}
			return armMatches, true
		} else if nArm.Flags()&checker.TypeFlagsNonPrimitive != 0 {
			for _, p := range parts {
				if !prelude.ScalarTypes[p] && p != "string" && p != "bigint" && p != "null" && p != "undefined" && p != "void" && p != "never" {
					armMatches = append(armMatches, p)
				}
			}
			return armMatches, true
		} else if checker.IsTupleType(nArm) {
			for _, p := range parts {
				if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
					armMatches = append(armMatches, p)
				}
			}
		} else if c.check.IsArrayType(nArm) {
			wantRO := c.check.GetPropertyOfType(nArm, "__tsfgWritable") == nil
			if wantRO {
				for _, p := range parts {
					if strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
			}
			if len(armMatches) == 0 {
				for _, p := range parts {
					if strings.HasPrefix(p, "Array<") || strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
			}
			// In TypeScript, tuple types `[T, ...]` are subtype-absorbed into `T[]` inside unions
			// (e.g., `i8[] | [f32, f32]` reduces to `number[]` in the checker), so preserve tuple arms too!
			for _, p := range parts {
				if _, _, isTup := types.ParseTupleOrEmpty(p); isTup {
					armMatches = append(armMatches, p)
				}
			}
		} else if sym := nArm.Symbol(); sym != nil && nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) != 0 {
			switch sym.Name {
			case "ReadonlyArray":
				for _, p := range parts {
					if strings.HasPrefix(p, "ReadonlyArray<") {
						armMatches = append(armMatches, p)
					}
				}
				if len(armMatches) == 0 {
					for _, p := range parts {
						if strings.HasPrefix(p, "Array<") {
							armMatches = append(armMatches, p)
						}
					}
				}
			case "Map", "Set", "ReadSpan", "Span", "Handle", "StorageBuffer", "StorageReadBuffer", "UniformBuffer", "WorkgroupShared", "BindlessBuffers", "BindlessTextures2D", "PushConstants", "GpuTexture2D", "Promise", "PromiseLike":
				pref := sym.Name + "<"
				for _, p := range parts {
					if strings.HasPrefix(p, pref) {
						armMatches = append(armMatches, p)
					}
				}
			case "StringView":
				if partSet["StringView"] {
					armMatches = append(armMatches, "StringView")
				}
			case "Function", "CallableFunction", "NewableFunction":
				if c.isPreludeFunctionSym(sym) {
					if partSet["Function"] {
						armMatches = append(armMatches, "Function")
					}
					for _, p := range parts {
						if p != "Function" && c.isCallableTypeString(p) {
							armMatches = append(armMatches, p)
						}
					}
					return armMatches, true
				}
			}
			if len(armMatches) == 0 {
				nDecl := sym.ValueDeclaration
				if nDecl == nil && len(sym.Declarations) > 0 {
					nDecl = sym.Declarations[0]
				}
				if nDecl != nil {
					var declMatched []string
					for _, p := range parts {
						baseID := p
						if b := c.readonlyViewBase[p]; b != "" {
							baseID = b
						}
						if c.classDeclByTypeID[baseID] == nDecl {
							declMatched = append(declMatched, p)
						}
					}
					if len(declMatched) == 1 {
						armMatches = declMatched
					}
				}
			}
			if len(armMatches) == 0 {
				if nTD := c.typeBySym[sym]; nTD != nil {
					for _, p := range parts {
						pTD := c.typeByID[p]
						if pTD == nil {
							continue
						}
						if p == nTD.ID || c.isSubclassOf(nTD, pTD) {
							armMatches = append(armMatches, p)
							continue
						}
						if c.typeStructurallyHasShape(nTD, pTD) || c.typeHasShapeAllowingMethodTearoff(nTD, pTD) {
							hadErr, _ := c.runSpeculative(func() {
								c.checkScalarCompatDepth(pTD.ID, nTD.ID, nil, nil, 0)
							})
							if !hadErr {
								armMatches = append(armMatches, p)
							}
						}
					}
				}
			}
		}
		if len(armMatches) == 0 && len(c.check.GetSignaturesOfType(nArm, checker.SignatureKindCall)) > 0 {
			for _, p := range parts {
				if _, _, isFn := types.ParseFnSigType(p); isFn {
					armMatches = append(armMatches, p)
				}
			}
		}
		// 2. Structural & literal-discriminant filtering (handles generic tagged templates `Tagged<"a", i8> | Tagged<"b", i16>`,
		// generic classes `A<"a", i8> | A<"b", f32>`, and anonymous discriminated object unions where TS erases scalars to `number`).
		if len(armMatches) == 0 {
			for _, p := range parts {
				td := c.typeByID[p]
				if td == nil {
					continue
				}
				c.ensureTypePopulated(td)
				baseTD := td
				if bID := c.readonlyViewBase[td.ID]; bID != "" {
					if btd := c.typeByID[bID]; btd != nil {
						baseTD = btd
					}
				}
				if sym := nArm.Symbol(); sym != nil && nArm.ObjectFlags()&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) != 0 {
					nDecl := sym.ValueDeclaration
					if nDecl == nil && len(sym.Declarations) > 0 {
						nDecl = sym.Declarations[0]
					}
					if nDecl != nil && c.classDeclByTypeID[baseTD.ID] != nil && c.classDeclByTypeID[baseTD.ID] != nDecl {
						continue
					}
				}
				okArm := true
				for _, f := range td.Fields {
					if !f.Optional && c.check.GetPropertyOfType(nArm, f.Name) == nil {
						okArm = false
						break
					}
					if !c.typeFieldHasNonLit[baseTD.ID][f.Name] {
						if expLits := c.typeFieldLiterals[baseTD.ID][f.Name]; len(expLits) > 0 {
							if pCT := c.check.GetTypeOfPropertyOfType(nArm, f.Name); pCT != nil {
								if actLits, okLit := checkerTypeLiteralTags(pCT); okLit && len(actLits) > 0 {
									overlap := false
									for _, al := range actLits {
										if expLits[al] {
											overlap = true
											break
										}
									}
									if !overlap {
										okArm = false
										break
									}
								}
							}
						}
					}
				}
				if okArm {
					for _, m := range td.Methods {
						if m.Kind == "call_sig" {
							if len(c.check.GetSignaturesOfType(nArm, checker.SignatureKindCall)) == 0 {
								okArm = false
								break
							}
						} else if (m.Kind == "method" || m.Kind == "getter") && !m.Optional {
							if c.check.GetPropertyOfType(nArm, m.Name) == nil {
								okArm = false
								break
							}
						}
					}
				}
				if okArm {
					armMatches = append(armMatches, p)
				}
			}
		}
		if len(armMatches) == 0 {
			return nil, false
		}
		return armMatches, true
	}
	matchedSet := map[string]bool{}
	var matched []string
	allResolved := true
	for _, nArm := range narrowedArms {
		armMatches, ok := matchCheckerArm(nArm, 0)
		if !ok {
			allResolved = false
			break
		}
		for _, m := range armMatches {
			if !matchedSet[m] {
				matchedSet[m] = true
				matched = append(matched, m)
			}
		}
	}
	if !allResolved || len(matched) == 0 || len(matched) >= len(parts) {
		if fallback := c.narrowUnionByEnclosingDiscriminant(parts, recvNode); len(fallback) > 0 && len(fallback) < len(parts) {
			matched = fallback
		} else {
			return baseType
		}
	}
	out := types.CanonicalUnion(matched)
	// Preserve any null/undefined arms from baseType that TS CFA did NOT narrow away.
	origParts := types.SplitUnionTopLevel(baseType)
	hasNull := slices.Contains(origParts, "null")
	hasUndef := slices.Contains(origParts, "undefined")
	if hasNull || hasUndef {
		ctHasNull := recvCT.Flags()&checker.TypeFlagsNull != 0
		ctHasUndef := recvCT.Flags()&checker.TypeFlagsUndefined != 0
		if recvCT.IsUnion() {
			for _, nt := range recvCT.Types() {
				if nt.Flags()&checker.TypeFlagsNull != 0 {
					ctHasNull = true
				}
				if nt.Flags()&checker.TypeFlagsUndefined != 0 {
					ctHasUndef = true
				}
			}
		}
		if hasNull && ctHasNull {
			out = types.CanonicalUnion([]string{out, "null"})
		}
		if hasUndef && ctHasUndef {
			out = types.CanonicalUnion([]string{out, "undefined"})
		}
	}
	return out
}

// narrowUnionByEnclosingDiscriminant narrows a structural union with disjoint `typeFieldLiterals`
// (such as distributed `Pick<A | B, "kind" | "m">`) using enclosing AST discriminant guards when
// TypeScript's checker leaves the non-distributive alias unnarrowed.
func (c *hirCompiler) narrowUnionByEnclosingDiscriminant(parts []string, recvNode *ast.Node) []string {
	if len(parts) <= 1 || recvNode == nil || c.check == nil {
		return nil
	}
	idNode := recvNode
	for idNode != nil && idNode.Kind == ast.KindParenthesizedExpression {
		idNode = idNode.AsParenthesizedExpression().Expression
	}
	if idNode == nil || idNode.Kind != ast.KindIdentifier {
		return nil
	}
	recvSym := c.resolveSymbol(c.check.GetSymbolAtLocation(idNode))
	if recvSym == nil {
		return nil
	}
	hasAnyLit := false
	for _, p := range parts {
		baseID := p
		if b := c.readonlyViewBase[p]; b != "" {
			baseID = b
		}
		if len(c.typeFieldLiterals[baseID]) > 0 {
			hasAnyLit = true
			break
		}
	}
	if !hasAnyLit {
		return nil
	}
	type discrimConstraint struct {
		field     string
		tags      []string
		wantMatch bool
	}
	var extractChecks func(cond *ast.Node, positive bool) []discrimConstraint
	extractChecks = func(cond *ast.Node, positive bool) []discrimConstraint {
		for cond != nil && cond.Kind == ast.KindParenthesizedExpression {
			cond = cond.AsParenthesizedExpression().Expression
		}
		if cond == nil {
			return nil
		}
		if cond.Kind == ast.KindPrefixUnaryExpression && cond.AsPrefixUnaryExpression().Operator == ast.KindExclamationToken {
			return extractChecks(cond.AsPrefixUnaryExpression().Operand, !positive)
		}
		if cond.Kind != ast.KindBinaryExpression {
			return nil
		}
		be := cond.AsBinaryExpression()
		if be.OperatorToken == nil {
			return nil
		}
		switch be.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			if positive {
				return append(extractChecks(be.Left, true), extractChecks(be.Right, true)...)
			}
			return nil
		case ast.KindBarBarToken:
			if !positive {
				return append(extractChecks(be.Left, false), extractChecks(be.Right, false)...)
			}
			return nil
		case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken:
			isEq := be.OperatorToken.Kind == ast.KindEqualsEqualsEqualsToken || be.OperatorToken.Kind == ast.KindEqualsEqualsToken
			want := isEq == positive
			tryPair := func(propSide, litSide *ast.Node) []discrimConstraint {
				for propSide != nil && propSide.Kind == ast.KindParenthesizedExpression {
					propSide = propSide.AsParenthesizedExpression().Expression
				}
				if propSide == nil || propSide.Kind != ast.KindPropertyAccessExpression {
					return nil
				}
				pa := propSide.AsPropertyAccessExpression()
				obj := pa.Expression
				for obj != nil && obj.Kind == ast.KindParenthesizedExpression {
					obj = obj.AsParenthesizedExpression().Expression
				}
				if obj == nil || obj.Kind != ast.KindIdentifier || c.resolveSymbol(c.check.GetSymbolAtLocation(obj)) != recvSym {
					return nil
				}
				if pa.Name() == nil {
					return nil
				}
				tags, ok := checkerTypeLiteralTags(c.check.GetTypeAtLocation(litSide))
				if !ok || len(tags) == 0 {
					return nil
				}
				return []discrimConstraint{{field: pa.Name().Text(), tags: tags, wantMatch: want}}
			}
			if cs := tryPair(be.Left, be.Right); len(cs) > 0 {
				return cs
			}
			return tryPair(be.Right, be.Left)
		}
		return nil
	}
	var stmtAlwaysExits func(st *ast.Node) bool
	stmtAlwaysExits = func(st *ast.Node) bool {
		if st == nil {
			return false
		}
		switch st.Kind {
		case ast.KindReturnStatement, ast.KindThrowStatement, ast.KindBreakStatement, ast.KindContinueStatement:
			return true
		case ast.KindBlock:
			stmts := st.AsBlock().Statements.Nodes
			for i := len(stmts) - 1; i >= 0; i-- {
				if stmtAlwaysExits(stmts[i]) {
					return true
				}
			}
		case ast.KindIfStatement:
			ifs := st.AsIfStatement()
			return ifs.ElseStatement != nil && stmtAlwaysExits(ifs.ThenStatement) && stmtAlwaysExits(ifs.ElseStatement)
		}
		return false
	}
	var lhsTargetsSym func(lhs *ast.Node) bool
	lhsTargetsSym = func(lhs *ast.Node) bool {
		if lhs == nil {
			return false
		}
		switch lhs.Kind {
		case ast.KindParenthesizedExpression:
			return lhsTargetsSym(lhs.AsParenthesizedExpression().Expression)
		case ast.KindIdentifier:
			return c.resolveSymbol(c.check.GetSymbolAtLocation(lhs)) == recvSym
		case ast.KindBinaryExpression:
			be := lhs.AsBinaryExpression()
			if be.OperatorToken != nil && be.OperatorToken.Kind == ast.KindEqualsToken {
				return lhsTargetsSym(be.Left)
			}
		case ast.KindArrayLiteralExpression:
			for _, el := range lhs.AsArrayLiteralExpression().Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					if lhsTargetsSym(el.AsSpreadElement().Expression) {
						return true
					}
				} else if lhsTargetsSym(el) {
					return true
				}
			}
		case ast.KindObjectLiteralExpression:
			for _, prop := range lhs.AsObjectLiteralExpression().Properties.Nodes {
				switch prop.Kind {
				case ast.KindShorthandPropertyAssignment:
					if lhsTargetsSym(prop.AsShorthandPropertyAssignment().Name()) {
						return true
					}
				case ast.KindPropertyAssignment:
					if lhsTargetsSym(prop.AsPropertyAssignment().Initializer) {
						return true
					}
				case ast.KindSpreadAssignment:
					if lhsTargetsSym(prop.AsSpreadAssignment().Expression) {
						return true
					}
				}
			}
		}
		return false
	}
	isConstBinding := recvSym.ValueDeclaration != nil && recvSym.ValueDeclaration.Kind == ast.KindVariableDeclaration &&
		recvSym.ValueDeclaration.Parent != nil && recvSym.ValueDeclaration.Parent.Kind == ast.KindVariableDeclarationList &&
		recvSym.ValueDeclaration.Parent.Flags&ast.NodeFlagsConst != 0
	canBeMutatedByCall := false
	if !isConstBinding {
		if c.capturedSyms[recvSym] || (recvSym.ValueDeclaration != nil && c.capturedDecls[recvSym.ValueDeclaration]) {
			canBeMutatedByCall = true
		} else if g, ok := c.globalDecls[recvSym]; ok && g != nil && g.Mutable {
			canBeMutatedByCall = true
		}
	}
	propAccessMayInvokeAccessor := func(pa *ast.PropertyAccessExpression) bool {
		if pa == nil || pa.Name() == nil {
			return false
		}
		if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(pa.Name())); ps != nil {
			if ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
				return true
			}
		}
		if rt := c.check.GetTypeAtLocation(pa.Expression); rt != nil {
			propName := pa.Name().Text()
			checkType := func(t *checker.Type) bool {
				if t == nil {
					return false
				}
				if ps := c.check.GetPropertyOfType(t, propName); ps != nil && ps.Flags&(ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
					return true
				}
				return false
			}
			if rt.IsUnion() {
				for _, arm := range rt.Types() {
					if checkType(arm) {
						return true
					}
				}
			} else if checkType(rt) {
				return true
			}
		}
		return false
	}
	nodeMayMutateSym := func(n *ast.Node) bool {
		switch n.Kind {
		case ast.KindBinaryExpression:
			be := n.AsBinaryExpression()
			if be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) && lhsTargetsSym(be.Left) {
				return true
			}
		case ast.KindPrefixUnaryExpression:
			pue := n.AsPrefixUnaryExpression()
			if (pue.Operator == ast.KindPlusPlusToken || pue.Operator == ast.KindMinusMinusToken) && lhsTargetsSym(pue.Operand) {
				return true
			}
		case ast.KindPostfixUnaryExpression:
			poe := n.AsPostfixUnaryExpression()
			if (poe.Operator == ast.KindPlusPlusToken || poe.Operator == ast.KindMinusMinusToken) && lhsTargetsSym(poe.Operand) {
				return true
			}
		case ast.KindForOfStatement:
			if lhsTargetsSym(n.AsForInOrOfStatement().Initializer) {
				return true
			}
		case ast.KindForInStatement:
			if lhsTargetsSym(n.AsForInOrOfStatement().Initializer) {
				return true
			}
		case ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression, ast.KindAwaitExpression:
			if canBeMutatedByCall {
				return true
			}
		case ast.KindPropertyAccessExpression:
			if canBeMutatedByCall && propAccessMayInvokeAccessor(n.AsPropertyAccessExpression()) {
				return true
			}
		case ast.KindBindingElement:
			if canBeMutatedByCall {
				be := n.AsBindingElement()
				propNode := be.PropertyName
				if propNode == nil {
					propNode = be.Name()
				}
				if propNode != nil {
					if ps := c.resolveSymbol(c.check.GetSymbolAtLocation(propNode)); ps != nil && ps.Flags&ast.SymbolFlagsGetAccessor != 0 {
						return true
					}
				}
			}
		}
		return false
	}
	var stmtAssignsSym func(n *ast.Node) bool
	stmtAssignsSym = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if nodeMayMutateSym(n) {
			return true
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if stmtAssignsSym(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var exprAssignsSymBefore func(root, target *ast.Node) bool
	exprAssignsSymBefore = func(root, target *ast.Node) bool {
		if root == nil || root == target {
			return false
		}
		reached := false
		assigned := false
		var walk func(n *ast.Node)
		walk = func(n *ast.Node) {
			if n == nil || reached || assigned {
				return
			}
			if n == target {
				reached = true
				return
			}
			n.ForEachChild(func(ch *ast.Node) bool {
				walk(ch)
				return reached || assigned
			})
			if reached || assigned {
				return
			}
			if nodeMayMutateSym(n) {
				assigned = true
			}
		}
		walk(root)
		return assigned
	}
	var constraints []discrimConstraint
	scanPrecedingStmts := func(stmts []*ast.Node, cur *ast.Node) bool {
		idx := -1
		for i, s := range stmts {
			if s == cur {
				idx = i
				break
			}
		}
		for i := idx - 1; i >= 0; i-- {
			ps := stmts[i]
			if stmtAssignsSym(ps) {
				return false
			}
			if ps.Kind == ast.KindIfStatement {
				ifs := ps.AsIfStatement()
				if stmtAlwaysExits(ifs.ThenStatement) && ifs.ElseStatement == nil {
					constraints = append(constraints, extractChecks(ifs.Expression, false)...)
				} else if ifs.ElseStatement != nil && stmtAlwaysExits(ifs.ElseStatement) && !stmtAlwaysExits(ifs.ThenStatement) {
					constraints = append(constraints, extractChecks(ifs.Expression, true)...)
				}
			}
		}
		return true
	}
	for cur := recvNode; cur != nil && cur.Parent != nil; cur = cur.Parent {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindArrowFunction,
			ast.KindFunctionExpression, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor,
			ast.KindClassDeclaration, ast.KindClassExpression:
			goto doneWalk
		case ast.KindSourceFile:
			scanPrecedingStmts(parent.AsSourceFile().Statements.Nodes, cur)
			goto doneWalk
		case ast.KindWhileStatement, ast.KindDoStatement, ast.KindForStatement,
			ast.KindForOfStatement, ast.KindForInStatement:
			if stmtAssignsSym(parent) {
				goto doneWalk
			}
		case ast.KindIfStatement:
			ifs := parent.AsIfStatement()
			if cur == ifs.ThenStatement {
				if stmtAssignsSym(ifs.Expression) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ifs.Expression, true)...)
			} else if cur == ifs.ElseStatement {
				if stmtAssignsSym(ifs.Expression) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ifs.Expression, false)...)
			}
		case ast.KindConditionalExpression:
			ce := parent.AsConditionalExpression()
			if cur == ce.WhenTrue {
				if stmtAssignsSym(ce.Condition) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ce.Condition, true)...)
			} else if cur == ce.WhenFalse {
				if stmtAssignsSym(ce.Condition) {
					goto doneWalk
				}
				constraints = append(constraints, extractChecks(ce.Condition, false)...)
			}
		case ast.KindBinaryExpression:
			be := parent.AsBinaryExpression()
			if cur == be.Right && be.OperatorToken != nil {
				if stmtAssignsSym(be.Left) {
					goto doneWalk
				}
				if be.OperatorToken.Kind == ast.KindAmpersandAmpersandToken {
					constraints = append(constraints, extractChecks(be.Left, true)...)
				} else if be.OperatorToken.Kind == ast.KindBarBarToken {
					constraints = append(constraints, extractChecks(be.Left, false)...)
				}
			} else if cur == be.Left && be.OperatorToken != nil && ast.IsAssignmentOperator(be.OperatorToken.Kind) &&
				(be.Left.Kind == ast.KindArrayLiteralExpression || be.Left.Kind == ast.KindObjectLiteralExpression) {
				if stmtAssignsSym(be.Right) {
					goto doneWalk
				}
			}
		case ast.KindVariableDeclaration:
			vd := parent.AsVariableDeclaration()
			if cur == vd.Name() && stmtAssignsSym(vd.Initializer) {
				goto doneWalk
			}
		case ast.KindTryStatement:
			ts := parent.AsTryStatement()
			if cur == ts.CatchClause {
				if stmtAssignsSym(ts.TryBlock) {
					goto doneWalk
				}
			} else if cur == ts.FinallyBlock {
				if stmtAssignsSym(ts.TryBlock) || (ts.CatchClause != nil && stmtAssignsSym(ts.CatchClause)) {
					goto doneWalk
				}
			}
		case ast.KindBlock:
			if !scanPrecedingStmts(parent.AsBlock().Statements.Nodes, cur) {
				goto doneWalk
			}
		case ast.KindSwitchStatement:
			sw := parent.AsSwitchStatement()
			if cur == sw.CaseBlock && stmtAssignsSym(sw.Expression) {
				goto doneWalk
			}
		case ast.KindCaseBlock:
			// Handled precisely by CaseClause/DefaultClause (including fallthrough and case expressions).
		case ast.KindCaseClause, ast.KindDefaultClause:
			clauseNode := parent.AsCaseOrDefaultClause()
			if cur == clauseNode.Expression {
				if parent.Parent != nil && parent.Parent.Kind == ast.KindCaseBlock {
					for _, cl := range parent.Parent.AsCaseBlock().Clauses.Nodes {
						if cl == parent {
							break
						}
						if cl.Kind == ast.KindCaseClause && stmtAssignsSym(cl.AsCaseOrDefaultClause().Expression) {
							goto doneWalk
						}
					}
				}
				break
			}
			clauseStmts := clauseNode.Statements.Nodes
			if !scanPrecedingStmts(clauseStmts, cur) {
				goto doneWalk
			}
			if parent.Parent != nil && parent.Parent.Kind == ast.KindCaseBlock {
				clauses := parent.Parent.AsCaseBlock().Clauses.Nodes
				ci := -1
				for i, cl := range clauses {
					if cl == parent {
						ci = i
						break
					}
				}
				clauseExits := func(cl *ast.Node) bool {
					stList := cl.AsCaseOrDefaultClause().Statements.Nodes
					for k := len(stList) - 1; k >= 0; k-- {
						if stmtAlwaysExits(stList[k]) {
							return true
						}
					}
					return false
				}
				if ci >= 0 {
					maxExprIdx := ci
					if parent.Kind == ast.KindDefaultClause {
						maxExprIdx = len(clauses) - 1
					}
					for k := 0; k <= maxExprIdx; k++ {
						if clauses[k].Kind == ast.KindCaseClause && stmtAssignsSym(clauses[k].AsCaseOrDefaultClause().Expression) {
							goto doneWalk
						}
					}
					for k := ci - 1; k >= 0; k-- {
						if clauseExits(clauses[k]) {
							break
						}
						if stmtAssignsSym(clauses[k]) {
							goto doneWalk
						}
					}
					if parent.Parent.Parent != nil && parent.Parent.Parent.Kind == ast.KindSwitchStatement {
						sw := parent.Parent.Parent.AsSwitchStatement()
						if stmtAssignsSym(sw.Expression) {
							goto doneWalk
						}
						swExpr := sw.Expression
						for swExpr != nil && swExpr.Kind == ast.KindParenthesizedExpression {
							swExpr = swExpr.AsParenthesizedExpression().Expression
						}
						if swExpr != nil && swExpr.Kind == ast.KindPropertyAccessExpression {
							pa := swExpr.AsPropertyAccessExpression()
							obj := pa.Expression
							for obj != nil && obj.Kind == ast.KindParenthesizedExpression {
								obj = obj.AsParenthesizedExpression().Expression
							}
							if obj != nil && obj.Kind == ast.KindIdentifier && c.resolveSymbol(c.check.GetSymbolAtLocation(obj)) == recvSym && pa.Name() != nil {
								fname := pa.Name().Text()
								if parent.Kind == ast.KindCaseClause {
									// Walk backward across fallthrough clauses to collect all possible case tags reaching `ci`.
									var matchTags []string
									fellFromDefault := false
									okCase := true
									for k := ci; k >= 0; k-- {
										cl := clauses[k]
										if k < ci && clauseExits(cl) {
											break
										}
										if cl.Kind == ast.KindDefaultClause {
											fellFromDefault = true
											break
										}
										tgs, okT := checkerTypeLiteralTags(c.check.GetTypeAtLocation(cl.AsCaseOrDefaultClause().Expression))
										if !okT || len(tgs) == 0 {
											okCase = false
											break
										}
										matchTags = append(matchTags, tgs...)
									}
									if okCase && !fellFromDefault && len(matchTags) > 0 {
										constraints = append(constraints, discrimConstraint{field: fname, tags: matchTags, wantMatch: true})
									}
								} else {
									// Default clause: exclude every preceding case that cannot fall through into default.
									canFallIntoDefault := false
									for k := ci - 1; k >= 0; k-- {
										cl := clauses[k]
										if !clauseExits(cl) {
											canFallIntoDefault = true
											continue
										}
										if !canFallIntoDefault && cl.Kind == ast.KindCaseClause {
											if tgs, okT := checkerTypeLiteralTags(c.check.GetTypeAtLocation(cl.AsCaseOrDefaultClause().Expression)); okT && len(tgs) == 1 {
												constraints = append(constraints, discrimConstraint{field: fname, tags: tgs, wantMatch: false})
											}
										}
										canFallIntoDefault = false
									}
								}
							}
						}
					}
				}
			}
		default:
			if exprAssignsSymBefore(parent, cur) {
				goto doneWalk
			}
		}
	}
doneWalk:
	if len(constraints) == 0 {
		return nil
	}
	var filtered []string
	for _, p := range parts {
		baseID := p
		if b := c.readonlyViewBase[p]; b != "" {
			baseID = b
		}
		keep := true
		for _, cs := range constraints {
			if c.typeFieldHasNonLit[baseID][cs.field] {
				continue
			}
			expLits := c.typeFieldLiterals[baseID][cs.field]
			if len(expLits) == 0 {
				continue
			}
			if cs.wantMatch {
				overlap := false
				for _, tg := range cs.tags {
					if expLits[tg] {
						overlap = true
						break
					}
				}
				if !overlap {
					keep = false
					break
				}
			} else if len(cs.tags) == 1 && len(expLits) == 1 && expLits[cs.tags[0]] {
				// Never eliminate an arm on `x.field !== "tag"` when `field` is optional, nullable, or absent on that arm.
				fieldCanBeMissing := false
				if baseTD := c.typeByID[baseID]; baseTD != nil {
					if fIdx := schema.FindFieldIndex(baseTD, cs.field); fIdx >= 0 {
						f := baseTD.Fields[fIdx]
						if f.Optional || types.RemoveNullishUnion(f.Type) != f.Type {
							fieldCanBeMissing = true
						}
					} else if gSlot := c.findMethod(baseTD, cs.field, "getter"); gSlot != nil {
						_, gt := c.resolveMethodSlotSig(*gSlot)
						if types.RemoveNullishUnion(gt) != gt {
							fieldCanBeMissing = true
						}
					} else {
						fieldCanBeMissing = true
					}
				}
				if !fieldCanBeMissing {
					keep = false
					break
				}
			}
		}
		if keep {
			filtered = append(filtered, p)
		}
	}
	if len(filtered) > 0 && len(filtered) < len(parts) {
		return filtered
	}
	return nil
}
