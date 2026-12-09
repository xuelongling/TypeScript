// SPDX-License-Identifier: Apache-2.0
// Compatibility Checker struct, Host interface, and callable member/arm extraction.
package compat

import (
	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// Host supplies compiler symbol/type/diagnostic callbacks required by compat.Checker without circular imports.
type Host interface {
	Types() []*schema.TypeDecl
	AddError(code, ruleID, phase, msg string, file *ast.SourceFile, node *ast.Node)
	AppendDiag(d schema.Diagnostic)
	DiagCount() int
	DiagBufferFullForFile(file string) bool
	RunSpeculative(fn func()) (bool, []schema.Diagnostic)
	EnsureTypePopulated(td *schema.TypeDecl)
	EnsureFunctionReturnType(hf *schema.Function) string
	EmptyObjectTypeID() string
	FindMethod(td *schema.TypeDecl, name, kind string) *schema.MethodSlot
	ResolveMemberField(ownerType, propName string) (string, int)
	ResolveMethodSlotSig(m schema.MethodSlot) ([]string, string)
	ResolveSymbol(sym *ast.Symbol) *ast.Symbol
	ResolveTypeNode(tn *ast.Node, subst map[string]string, depth int) string
	InferGenericMethodBodyReturn(sf *ast.SourceFile, ownerID string, subst map[string]string, params []*ast.Node, paramTypes []string, body *ast.Node) string
	HasValueOrComponentDecorator(decl *ast.Node) bool
}

// Config binds shared compiler index maps into compat.Checker.
type Config struct {
	Check                  *checker.Checker
	TypeByID               map[string]*schema.TypeDecl
	TypeBySym              map[*ast.Symbol]*schema.TypeDecl
	FnByID                 map[string]*schema.Function
	ClassDeclByTypeID      map[string]*ast.Node
	ClassDecls             map[*ast.Symbol]*ast.Node
	IfaceDecls             map[*ast.Symbol]*ast.Node
	TypeAliases            map[*ast.Symbol]*ast.Node
	ClassTypeSubst         map[string]map[string]string
	MethodDeclByID         map[string]*ast.Node
	ReadonlyViewBase       map[string]string
	StructLitOpenVal       map[string]string
	ReadonlyGuardedMembers map[string]map[string]bool
	SymbolicDeclByBase     map[string]*ast.Node
	TypeFieldLiterals      map[string]map[string]map[string]bool
	TypeFieldHasNonLit     map[string]map[string]bool
}

// Checker executes type compatibility, variance, callable matching, and cast soundness checks.
type Checker struct {
	host                   Host
	check                  *checker.Checker
	typeByID               map[string]*schema.TypeDecl
	typeBySym              map[*ast.Symbol]*schema.TypeDecl
	fnByID                 map[string]*schema.Function
	classDeclByTypeID      map[string]*ast.Node
	classDecls             map[*ast.Symbol]*ast.Node
	ifaceDecls             map[*ast.Symbol]*ast.Node
	typeAliases            map[*ast.Symbol]*ast.Node
	classTypeSubst         map[string]map[string]string
	methodDeclByID         map[string]*ast.Node
	readonlyViewBase       map[string]string
	structLitOpenVal       map[string]string
	readonlyGuardedMembers map[string]map[string]bool
	symbolicDeclByBase     map[string]*ast.Node
	typeFieldLiterals      map[string]map[string]map[string]bool
	typeFieldHasNonLit     map[string]map[string]bool

	compatInvOk         map[string]bool
	declInjectiveTPs    map[*ast.Node]map[string]bool
	declInjectiveActive map[*ast.Node]bool
	compatActive        map[string]bool
	downcastActive      map[string]bool
	subActive           map[string]bool
	mutInvActive        map[string]bool
	compatFallbackNode  *ast.Node
}

// NewChecker creates a compat Checker bound to host and shared compiler index maps.
func NewChecker(host Host, cfg Config) *Checker {
	return &Checker{
		host:                   host,
		check:                  cfg.Check,
		typeByID:               cfg.TypeByID,
		typeBySym:              cfg.TypeBySym,
		fnByID:                 cfg.FnByID,
		classDeclByTypeID:      cfg.ClassDeclByTypeID,
		classDecls:             cfg.ClassDecls,
		ifaceDecls:             cfg.IfaceDecls,
		typeAliases:            cfg.TypeAliases,
		classTypeSubst:         cfg.ClassTypeSubst,
		methodDeclByID:         cfg.MethodDeclByID,
		readonlyViewBase:       cfg.ReadonlyViewBase,
		structLitOpenVal:       cfg.StructLitOpenVal,
		readonlyGuardedMembers: cfg.ReadonlyGuardedMembers,
		symbolicDeclByBase:     cfg.SymbolicDeclByBase,
		typeFieldLiterals:      cfg.TypeFieldLiterals,
		typeFieldHasNonLit:     cfg.TypeFieldHasNonLit,
		declInjectiveTPs:       map[*ast.Node]map[string]bool{},
		declInjectiveActive:    map[*ast.Node]bool{},
		compatActive:           map[string]bool{},
		downcastActive:         map[string]bool{},
		subActive:              map[string]bool{},
		mutInvActive:           map[string]bool{},
	}
}

// SetCheck updates the active TypeScript checker bound to compat.Checker.
func (c *Checker) SetCheck(check *checker.Checker) {
	c.check = check
}

// FallbackNode returns the active compatibility fallback AST node for diagnostic anchoring.
func (c *Checker) FallbackNode() *ast.Node {
	return c.compatFallbackNode
}

// extractCallableArms parses a single function signature, a callable object/interface (`call_sig`),
// or a union of callables after stripping `null`/`undefined`.
func (c *Checker) ExtractCallableArms(t string) (arms []schema.CallableArm, hasNonCallable bool, hasNullish bool, hasUnknown bool) {
	if t == "" {
		return nil, false, false, false
	}
	nonNull := types.RemoveNullishUnion(t)
	hasNullish = nonNull != t
	if nonNull == "" || nonNull == "never" {
		return nil, false, hasNullish, false
	}
	for _, arm := range types.SplitUnionTopLevel(nonNull) {
		if arm == "never" {
			continue
		}
		if arm == "unknown" {
			hasUnknown = true
			continue
		}
		if p, r, ok := types.ParseFnSigType(arm); ok {
			arms = append(arms, schema.CallableArm{Params: p, Ret: r})
			continue
		}
		if armTD := c.typeByID[arm]; armTD != nil {
			c.host.EnsureTypePopulated(armTD)
			if cs := c.host.FindMethod(armTD, "__call__", "call_sig"); cs != nil {
				ps, rt := c.host.ResolveMethodSlotSig(*cs)
				arms = append(arms, schema.CallableArm{Params: ps, Ret: rt})
				continue
			}
		}
		hasNonCallable = true
	}
	return arms, hasNonCallable, hasNullish, hasUnknown
}

func (c *Checker) IsCallableTypeString(t string) bool {
	arms, hasNonCallable, _, _ := c.ExtractCallableArms(t)
	return !hasNonCallable && len(arms) > 0
}

// resolveCallableMemberField resolves a field or getter named `name` on `td` and extracts its callable arms.
func (c *Checker) ResolveCallableMemberField(td *schema.TypeDecl, name string) (found bool, fType string, fIdx int, getterSlot *schema.MethodSlot, arms []schema.CallableArm, hasNonCallable bool, hasNullish bool, hasUnknown bool) {
	if td == nil {
		return false, "", -1, nil, nil, false, false, false
	}
	c.host.EnsureTypePopulated(td)
	fType, fIdx = c.host.ResolveMemberField(td.ID, name)
	if fIdx < 0 {
		getterSlot = c.host.FindMethod(td, name, "getter")
		if getterSlot != nil && (fType == "" || fType == "unknown") {
			_, fType = c.host.ResolveMethodSlotSig(*getterSlot)
		}
	}
	if fIdx < 0 && getterSlot == nil {
		return false, "", -1, nil, nil, false, false, false
	}
	arms, hasNonCallable, hasNullish, hasUnknown = c.ExtractCallableArms(fType)
	return true, fType, fIdx, getterSlot, arms, hasNonCallable, hasNullish, hasUnknown
}

func (c *Checker) genericClassTypeParamMentioned(clsDecl *ast.Node, tpName string) bool {
	if clsDecl == nil || tpName == "" {
		return false
	}
	var nodeMentionsTP func(n *ast.Node) bool
	nodeMentionsTP = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if n.Kind == ast.KindTypeReference {
			tr := n.AsTypeReferenceNode()
			if tr.TypeName != nil && tr.TypeName.Kind == ast.KindIdentifier && tr.TypeName.Text() == tpName {
				return true
			}
		}
		found := false
		n.ForEachChild(func(ch *ast.Node) bool {
			if nodeMentionsTP(ch) {
				found = true
				return true
			}
			return false
		})
		return found
	}
	var heritage *ast.NodeList
	var members *ast.NodeList
	if clsDecl.Kind == ast.KindClassDeclaration {
		cd := clsDecl.AsClassDeclaration()
		heritage = cd.HeritageClauses
		members = cd.Members
	} else if clsDecl.Kind == ast.KindClassExpression {
		ce := clsDecl.AsClassExpression()
		heritage = ce.HeritageClauses
		members = ce.Members
	} else {
		return false
	}
	if heritage != nil {
		for _, hc := range heritage.Nodes {
			if hc.AsHeritageClause().Token == ast.KindExtendsKeyword && nodeMentionsTP(hc) {
				return true
			}
		}
	}
	if members == nil {
		return false
	}
	for _, m := range members.Nodes {
		if m == nil || schema.HasStaticModifier(m) {
			continue
		}
		switch m.Kind {
		case ast.KindPropertyDeclaration:
			pd := m.AsPropertyDeclaration()
			if nodeMentionsTP(pd.Type) || nodeMentionsTP(pd.Initializer) {
				return true
			}
		case ast.KindConstructor:
			ctor := m.AsConstructorDeclaration()
			if ctor.Parameters != nil {
				for _, p := range ctor.Parameters.Nodes {
					if p.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier != 0 && nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		case ast.KindMethodDeclaration:
			md := m.AsMethodDeclaration()
			shadowed := false
			if md.TypeParameters != nil {
				for _, mtp := range md.TypeParameters.Nodes {
					if mtp.Name() != nil && mtp.Name().Text() == tpName {
						shadowed = true
						break
					}
				}
			}
			if shadowed {
				continue
			}
			if nodeMentionsTP(md.Type) {
				return true
			}
			if md.Parameters != nil {
				for _, p := range md.Parameters.Nodes {
					if nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		case ast.KindGetAccessor:
			if nodeMentionsTP(m.AsGetAccessorDeclaration().Type) {
				return true
			}
		case ast.KindSetAccessor:
			sa := m.AsSetAccessorDeclaration()
			if sa.Parameters != nil {
				for _, p := range sa.Parameters.Nodes {
					if nodeMentionsTP(p.AsParameterDeclaration().Type) {
						return true
					}
				}
			}
		}
	}
	return false
}
