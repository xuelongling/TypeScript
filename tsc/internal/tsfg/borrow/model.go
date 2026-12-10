// SPDX-License-Identifier: Apache-2.0
// Borrow checker Host/Config/Checker types, span/alias predicates, and lexical-key helpers.
package borrow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/tsfg/prelude"
	"github.com/microsoft/typescript-go/internal/tsfg/schema"
	"github.com/microsoft/typescript-go/internal/tsfg/types"
)

// Host provides the narrow compiler queries required by borrow analysis without importing internal/tsfg/hir.
type Host interface {
	Types() []*schema.TypeDecl
	Functions() []*schema.Function
	Globals() []*schema.Global
	EnsureTypePopulated(td *schema.TypeDecl)
	IsSubclassOf(sub, super *schema.TypeDecl) bool
	TypeStructurallyHasShape(act, exp *schema.TypeDecl) bool
	ExtractCallableArms(t string) (arms []schema.CallableArm, hasNonCallable, hasNullish, hasUnknown bool)
	FindMethod(td *schema.TypeDecl, name, kind string) *schema.MethodSlot
	ResolveMethodSlotSig(m schema.MethodSlot) ([]string, string)
	AmbientFuncSignature(decl *ast.Node) (string, string, string)
	AppendDiag(d schema.Diagnostic)
	DiagCount() int
}

// Config binds shared read-only compiler index maps into a borrow Checker.
type Config struct {
	TypeByID         map[string]*schema.TypeDecl
	FnByID           map[string]*schema.Function
	GlobalByID       map[string]*schema.Global
	AmbientFuncDecls map[*ast.Symbol]*ast.Node
	ReadonlyViewBase map[string]string
	StructLitOpenVal map[string]string
}

// Checker executes interprocedural Span/ReadSpan escape and active-borrow conflict checking.
type Checker struct {
	host                        Host
	typeByID                    map[string]*schema.TypeDecl
	fnByID                      map[string]*schema.Function
	globalByID                  map[string]*schema.Global
	ambientFuncDecls            map[*ast.Symbol]*ast.Node
	readonlyViewBase            map[string]string
	structLitOpenVal            map[string]string
	borrowObjLitScanned         bool
	borrowObjLitCallables       map[string][]string
	borrowObjLitCallableUnknown map[string]bool
}

// NewChecker constructs a borrow Checker bound to host and shared index maps.
func NewChecker(host Host, cfg Config) *Checker {
	return &Checker{
		host:             host,
		typeByID:         cfg.TypeByID,
		fnByID:           cfg.FnByID,
		globalByID:       cfg.GlobalByID,
		ambientFuncDecls: cfg.AmbientFuncDecls,
		readonlyViewBase: cfg.ReadonlyViewBase,
		structLitOpenVal: cfg.StructLitOpenVal,
	}
}

type spanBorrowInfo struct {
	owners   map[string]bool
	isMut    bool
	heapKeys []string
	varKey   string
	span     schema.Span
}

type fnBorrowSummary struct {
	structMutatesParam       map[int]bool
	mutBorrowsParam          map[int]bool
	readBorrowsParam         map[int]bool
	elemAccessParam          map[int]bool
	structMutatesCapture     map[string]bool
	mutBorrowsCapture        map[string]bool
	readBorrowsCapture       map[string]bool
	elemAccessCapture        map[string]bool
	structMutatesGlobal      map[string]bool
	mutBorrowsGlobal         map[string]bool
	readBorrowsGlobal        map[string]bool
	elemAccessGlobal         map[string]bool
	mutBorrowsHeapKeys       map[string]bool
	readBorrowsHeapKeys      map[string]bool
	structMutatesHeap        bool
	elemAccessHeap           bool
	storesParam              map[int]bool
	escapesCapture           map[string]bool
	usesSpanCapture          map[string]bool
	writesSpanCapture        map[string]bool
	assignsSpanCapture       map[string]map[string]bool // spanCapName -> source capture names or "*"
	assignsSpanCaptureMut    map[string]bool
	callsParam               map[int]bool
	callsCapture             map[string]bool
	callsParamArgParams      map[int]map[int]map[int]bool // fnParamIdx -> cbArgIdx -> callerParamIdx set
	callsParamHasNonParamArg map[int]map[int]bool         // fnParamIdx -> cbArgIdx -> non-param arg passed
}

type fnTargetSet struct {
	fns             map[string]bool
	hasUnknown      bool
	nonParamUnknown bool
}

type syncClosureParentCtx struct {
	parentVarOwners map[string]map[string]bool
	parentSpanVars  map[string]*spanBorrowInfo
	liveAtExit      map[string]bool
}

type livenessFlowCtx struct {
	returnOut        map[string]bool
	throwOut         map[string]bool
	breakOut         map[string]bool
	continueOut      map[string]bool
	labelBreakOut    map[string]map[string]bool
	labelContinueOut map[string]map[string]bool
}

func cloneLivenessFlow(f livenessFlowCtx) livenessFlowCtx {
	out := f
	out.labelBreakOut = make(map[string]map[string]bool, len(f.labelBreakOut))
	for k, v := range f.labelBreakOut {
		out.labelBreakOut[k] = v
	}
	out.labelContinueOut = make(map[string]map[string]bool, len(f.labelContinueOut))
	for k, v := range f.labelContinueOut {
		out.labelContinueOut[k] = v
	}
	return out
}

func (c *Checker) containsSpanType(ty string, active map[string]bool, memo map[string]bool) bool {
	if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" || ty == "string" || prelude.ScalarTypes[ty] {
		return false
	}
	if cached, ok := memo[ty]; ok {
		return cached
	}
	if active[ty] {
		return false
	}
	active[ty] = true
	res := false
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if arm == "" || arm == "null" || arm == "undefined" || arm == "never" || arm == "void" || arm == "unknown" || arm == "string" || prelude.ScalarTypes[arm] {
			continue
		}
		if _, _, ok := types.IsDirectSpanType(arm); ok {
			res = true
			break
		}
		if _, retT, isFn := types.ParseFnSigType(arm); isFn {
			if c.containsSpanType(retT, active, memo) {
				res = true
				break
			}
			continue
		}
		matchedContainer := false
		for _, wrap := range types.SingleArgContainers {
			if wrap == "ReadSpan" || wrap == "Span" {
				continue
			}
			if el, ok := types.ParseGenericArg(arm, wrap); ok {
				matchedContainer = true
				if c.containsSpanType(el, active, memo) {
					res = true
				}
				break
			}
		}
		if res {
			break
		}
		if matchedContainer {
			continue
		}
		for _, twoWrap := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(arm, twoWrap); ok {
				matchedContainer = true
				if c.containsSpanType(k, active, memo) || c.containsSpanType(v, active, memo) {
					res = true
				}
				break
			}
		}
		if res {
			break
		}
		if matchedContainer {
			continue
		}
		if elems := types.ParseTupleTypes(arm); len(elems) > 0 {
			for _, el := range elems {
				if c.containsSpanType(el, active, memo) {
					res = true
					break
				}
			}
			if res {
				break
			}
			continue
		}
		if td := c.typeByID[arm]; td != nil {
			if cachedArm, ok := memo[arm]; ok {
				if cachedArm {
					res = true
					break
				}
				continue
			}
			if active[arm] && arm != ty {
				continue
			}
			active[arm] = true
			c.host.EnsureTypePopulated(td)
			armRes := false
			for _, f := range td.Fields {
				if c.containsSpanType(f.Type, active, memo) {
					armRes = true
					break
				}
			}
			if !armRes {
				if ov := c.structLitOpenVal[td.ID]; ov != "" && c.containsSpanType(ov, active, memo) {
					armRes = true
				}
			}
			delete(active, arm)
			memo[arm] = armRes
			if armRes {
				res = true
				break
			}
		}
	}
	delete(active, ty)
	memo[ty] = res
	return res
}

// isSpanInHeapContainer reports true when `ty` embeds a ReadSpan/Span inside any composite/heap container
// (Array, ReadonlyArray, Tuple, Map, Set, Record, Handle, Promise, GPU buffer, or object/class field).
func (c *Checker) isSpanInHeapContainer(ty string, memo map[string]bool) bool {
	if ty == "" {
		return false
	}
	for _, arm := range types.SplitUnionTopLevel(ty) {
		if _, _, ok := types.IsDirectSpanType(arm); ok {
			continue
		}
		if _, _, isFn := types.ParseFnSigType(arm); isFn {
			continue
		}
		if elems := types.ParseTupleTypes(arm); len(elems) > 0 {
			for _, el := range elems {
				if c.containsSpanType(el, map[string]bool{}, memo) {
					return true
				}
			}
			continue
		}
		for _, wrap := range types.SingleArgContainers {
			if wrap == "ReadSpan" || wrap == "Span" {
				continue
			}
			if el, ok := types.ParseGenericArg(arm, wrap); ok {
				if c.containsSpanType(el, map[string]bool{}, memo) {
					return true
				}
			}
		}
		for _, twoWrap := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(arm, twoWrap); ok {
				if c.containsSpanType(k, map[string]bool{}, memo) || c.containsSpanType(v, map[string]bool{}, memo) {
					return true
				}
			}
		}
		if td := c.typeByID[arm]; td != nil {
			if c.containsSpanType(arm, map[string]bool{}, memo) {
				return true
			}
		}
	}
	return false
}

func isStructuralArrayMutOp(op string) bool {
	switch op {
	case "push", "pop", "shift", "unshift", "splice", "reverse", "sort", "fill":
		return true
	}
	return false
}

func isSyncHofArrayOp(op string) bool {
	switch op {
	case "forEach", "map", "filter", "find", "findIndex", "some", "every", "flatMap", "reduce", "reduceRight", "sort":
		return true
	}
	return false
}

func syncHofCallbackShape(kind, op string) (elemParams []int, selfParam int) {
	switch kind {
	case "arr_op":
		if !isSyncHofArrayOp(op) {
			return nil, -1
		}
		switch op {
		case "reduce", "reduceRight":
			return []int{0, 1}, 3
		case "sort":
			return []int{0, 1}, -1
		default:
			return []int{0}, 2
		}
	case "map_op":
		if op == "forEach" {
			return []int{0, 1}, -1
		}
	case "set_op":
		if op == "forEach" {
			return []int{0, 1}, -1
		}
	}
	return nil, -1
}

func syncHofElemTypesForParam(kind, op, recvType string, pIdx int) []string {
	var out []string
	for _, arm := range types.SplitUnionTopLevel(recvType) {
		arm = strings.TrimSpace(arm)
		if arm == "" || arm == "null" || arm == "undefined" {
			continue
		}
		switch kind {
		case "arr_op":
			if el, _, ok := types.ParseArrayLikeElem(arm); ok {
				out = append(out, el)
			} else if elems := types.ParseTupleTypes(arm); len(elems) > 0 {
				out = append(out, elems...)
			}
		case "map_op":
			if kT, vT, ok := types.ParseTwoGenericArgs(arm, "Map"); ok {
				if pIdx == 0 {
					out = append(out, vT)
				} else if pIdx == 1 {
					out = append(out, kT)
				}
			} else if kT, vT, ok := types.ParseTwoGenericArgs(arm, "ReadonlyMap"); ok {
				if pIdx == 0 {
					out = append(out, vT)
				} else if pIdx == 1 {
					out = append(out, kT)
				}
			}
		case "set_op":
			if el, ok := types.ParseGenericArg(arm, "Set"); ok {
				out = append(out, el)
			} else if el, ok := types.ParseGenericArg(arm, "ReadonlySet"); ok {
				out = append(out, el)
			}
		}
	}
	return out
}

func unwrapBorrowRecv(recv *schema.Expr) *schema.Expr {
	for recv != nil {
		if recv.Kind == "cast" || recv.Kind == "non_null" {
			recv = recv.Left
		} else if recv.Kind == "assign" {
			recv = recv.Right
		} else if recv.Kind == "seq" && len(recv.Args) > 0 {
			recv = recv.Args[len(recv.Args)-1]
		} else {
			break
		}
	}
	return recv
}

func (c *Checker) isEmptyTopObjType(t string) bool {
	if t == "" || t == "any" || t == "unknown" || t == "{}" {
		return true
	}
	if td := c.typeByID[t]; td != nil && !isConcreteClassLikeType(td) {
		c.host.EnsureTypePopulated(td)
		if len(td.Fields) == 0 && len(td.Methods) == 0 && c.structLitOpenVal[td.ID] == "" {
			return true
		}
	}
	return false
}

func (c *Checker) heapElemTypesMayAlias(a, b string, depth int) bool {
	if depth > 6 {
		return true
	}
	if armsA := types.SplitUnionTopLevel(a); len(armsA) > 1 {
		for _, armA := range armsA {
			if c.heapElemTypesMayAlias(armA, b, depth+1) {
				return true
			}
		}
		return false
	}
	if armsB := types.SplitUnionTopLevel(b); len(armsB) > 1 {
		for _, armB := range armsB {
			if c.heapElemTypesMayAlias(a, armB, depth+1) {
				return true
			}
		}
		return false
	}
	if base := c.readonlyViewBase[a]; base != "" {
		a = base
	} else {
		a = strings.TrimPrefix(a, "ro:")
	}
	if base := c.readonlyViewBase[b]; base != "" {
		b = base
	} else {
		b = strings.TrimPrefix(b, "ro:")
	}
	if a == b || c.isEmptyTopObjType(a) || c.isEmptyTopObjType(b) {
		return true
	}
	isPrim := func(t string) bool {
		return prelude.ScalarTypes[t] || t == "bool" || t == "string" || t == "void" || t == "null" || t == "undefined" || t == "never" || t == "bigint" || t == "StringView"
	}
	if isPrim(a) || isPrim(b) {
		return a == b
	}
	if elA, _, okA := types.ParseArrayLikeElem(a); okA {
		if elB, _, okB := types.ParseArrayLikeElem(b); okB {
			return c.heapElemTypesMayAlias(elA, elB, depth+1)
		}
		if elemsB := types.ParseTupleTypes(b); len(elemsB) > 0 {
			for _, eb := range elemsB {
				if !c.heapElemTypesMayAlias(elA, eb, depth+1) {
					return false
				}
			}
			return true
		}
		return false
	}
	if elB, _, okB := types.ParseArrayLikeElem(b); okB {
		if elemsA := types.ParseTupleTypes(a); len(elemsA) > 0 {
			for _, ea := range elemsA {
				if !c.heapElemTypesMayAlias(ea, elB, depth+1) {
					return false
				}
			}
			return true
		}
		return false
	}
	if elemsA := types.ParseTupleTypes(a); len(elemsA) > 0 {
		elemsB := types.ParseTupleTypes(b)
		if len(elemsA) != len(elemsB) {
			return false
		}
		for i := range elemsA {
			if !c.heapElemTypesMayAlias(elemsA[i], elemsB[i], depth+1) {
				return false
			}
		}
		return true
	}
	isCallableType := func(t string) bool {
		if _, _, ok := types.ParseFnSigType(t); ok {
			return true
		}
		if td := c.typeByID[t]; td != nil && !isConcreteClassLikeType(td) {
			c.host.EnsureTypePopulated(td)
			if c.host.FindMethod(td, "__call__", "call_sig") != nil {
				return true
			}
		}
		return false
	}
	if _, _, isFnA := types.ParseFnSigType(a); isFnA {
		return isCallableType(b)
	}
	if _, _, isFnB := types.ParseFnSigType(b); isFnB {
		return isCallableType(a)
	}
	parseSingleWrapperFamily := func(t string) (string, string, bool) {
		if el, ok := types.ParseGenericArg(t, "Handle"); ok {
			return "Handle", el, true
		}
		if el, ok := types.ParseGenericArg(t, "Promise"); ok {
			return "Promise", el, true
		}
		if el, ok := types.ParseGenericArg(t, "PromiseLike"); ok {
			return "Promise", el, true
		}
		if el, ok := types.ParseGenericArg(t, "StorageReadBuffer"); ok {
			return "StorageBuffer", el, true
		}
		if el, ok := types.ParseGenericArg(t, "StorageBuffer"); ok {
			return "StorageBuffer", el, true
		}
		if el, ok := types.ParseGenericArg(t, "UniformBuffer"); ok {
			return "UniformBuffer", el, true
		}
		if el, ok := types.ParseGenericArg(t, "Set"); ok {
			return "Set", el, true
		}
		if el, ok := types.ParseGenericArg(t, "ReadonlySet"); ok {
			return "Set", el, true
		}
		if el, ok := types.ParseGenericArg(t, "Span"); ok {
			return "Span", el, true
		}
		if el, ok := types.ParseGenericArg(t, "ReadSpan"); ok {
			return "Span", el, true
		}
		return "", "", false
	}
	if famA, elA, okA := parseSingleWrapperFamily(a); okA {
		if famB, elB, okB := parseSingleWrapperFamily(b); okB {
			return famA == famB && c.heapElemTypesMayAlias(elA, elB, depth+1)
		}
		return false
	}
	if _, _, okB := parseSingleWrapperFamily(b); okB {
		return false
	}
	parsePairWrapperFamily := func(t string) (string, string, string, bool) {
		if k, v, ok := types.ParseTwoGenericArgs(t, "Map"); ok {
			return "Map", k, v, true
		}
		if k, v, ok := types.ParseTwoGenericArgs(t, "ReadonlyMap"); ok {
			return "Map", k, v, true
		}
		if k, v, ok := types.ParseTwoGenericArgs(t, "Record"); ok {
			return "Record", k, v, true
		}
		return "", "", "", false
	}
	if famA, kA, vA, okA := parsePairWrapperFamily(a); okA {
		if famB, kB, vB, okB := parsePairWrapperFamily(b); okB {
			return famA == famB && c.heapElemTypesMayAlias(kA, kB, depth+1) && c.heapElemTypesMayAlias(vA, vB, depth+1)
		}
		return false
	}
	if _, _, _, okB := parsePairWrapperFamily(b); okB {
		return false
	}
	tdA := c.typeByID[a]
	tdB := c.typeByID[b]
	if tdA == nil || tdB == nil {
		return false
	}
	c.host.EnsureTypePopulated(tdA)
	c.host.EnsureTypePopulated(tdB)
	aCls := isConcreteClassLikeType(tdA)
	bCls := isConcreteClassLikeType(tdB)
	if aCls && bCls {
		if c.host.IsSubclassOf(tdA, tdB) || c.host.IsSubclassOf(tdB, tdA) {
			return true
		}
		if tdA.Kind == "class" && tdB.Kind == "class" {
			return c.host.TypeStructurallyHasShape(tdA, tdB) || c.host.TypeStructurallyHasShape(tdB, tdA)
		}
		return false
	}
	if aCls && !bCls {
		return slices.Contains(tdA.Implements, tdB.ID) || c.host.TypeStructurallyHasShape(tdA, tdB)
	}
	if !aCls && bCls {
		return slices.Contains(tdB.Implements, tdA.ID) || c.host.TypeStructurallyHasShape(tdB, tdA)
	}
	if c.host.TypeStructurallyHasShape(tdA, tdB) || c.host.TypeStructurallyHasShape(tdB, tdA) {
		return true
	}
	for _, clsTD := range c.host.Types() {
		if !isConcreteClassLikeType(clsTD) || strings.HasPrefix(clsTD.ID, "ro:") {
			continue
		}
		if (slices.Contains(clsTD.Implements, tdA.ID) || c.host.TypeStructurallyHasShape(clsTD, tdA)) &&
			(slices.Contains(clsTD.Implements, tdB.ID) || c.host.TypeStructurallyHasShape(clsTD, tdB)) {
			return true
		}
	}
	return false
}

func (c *Checker) ownersOverlap(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if a["heap:any"] && ownerSetTouchesHeap(b) {
		return true
	}
	if b["heap:any"] && ownerSetTouchesHeap(a) {
		return true
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	for kA := range a {
		if !strings.HasPrefix(kA, "heap:") {
			continue
		}
		tA := kA[len("heap:"):]
		for kB := range b {
			if !strings.HasPrefix(kB, "heap:") {
				continue
			}
			tB := kB[len("heap:"):]
			if c.heapElemTypesMayAlias(tA, tB, 0) {
				return true
			}
		}
	}
	return false
}

func copyStringBoolMap(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}

func mergeOwnerSets(dst, src map[string]bool) bool {
	changed := false
	for k, v := range src {
		if v && !dst[k] {
			dst[k] = true
			changed = true
		}
	}
	return changed
}

func hasAnyArrayLikeArm(ty string) bool {
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
		if _, _, ok := types.ParseArrayLikeElem(arm); ok {
			return true
		}
	}
	return false
}

func (c *Checker) arrayElemHeapKeys(ty string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	addElemType := func(el string) {
		for _, rawArm := range types.SplitUnionTopLevel(el) {
			eArm := rawArm
			if base := c.readonlyViewBase[eArm]; base != "" {
				eArm = base
			} else {
				eArm = strings.TrimPrefix(eArm, "ro:")
			}
			if c.isEmptyTopObjType(eArm) {
				add("heap:any")
				continue
			}
			add("heap:" + eArm)
		}
	}
	for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ty)) {
		if arm == "unknown" {
			add("heap:any")
			continue
		}
		if arm == "string" {
			add("heap:string")
			continue
		}
		if el, _, ok := types.ParseArrayLikeElem(arm); ok && el != "" {
			addElemType(el)
			continue
		}
		if el, _, ok := types.IsDirectSpanType(arm); ok && el != "" {
			addElemType(el)
			continue
		}
	}
	return out
}

func addHeapKeys(dst map[string]bool, keys []string) bool {
	if dst == nil {
		return false
	}
	changed := false
	for _, k := range keys {
		if k != "" && !dst[k] {
			dst[k] = true
			changed = true
		}
	}
	return changed
}

func isConcreteClassLikeType(td *schema.TypeDecl) bool {
	return td != nil && (td.Kind == "class" || td.Kind == "value" || td.Kind == "component")
}

func ownerSetTouchesHeap(owners map[string]bool) bool {
	for k := range owners {
		if strings.HasPrefix(k, "heap:") || strings.HasPrefix(k, "global:") || strings.HasPrefix(k, "this.") || strings.HasPrefix(k, "field:") {
			return true
		}
	}
	return false
}

func blockMustTerminate(stmts []schema.Stmt) bool {
	return blockMustTerminateWithLabels(stmts, nil)
}

func blockMustTerminateWithLabels(stmts []schema.Stmt, innerLabels map[string]bool) bool {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "return", "throw", "continue":
			return true
		case "expr":
			if st.Expr != nil && st.Expr.Kind == "call" && st.Expr.Type == "never" {
				return true
			}
		case "break":
			if st.Label == "" || !innerLabels[st.Label] {
				return true
			}
		case "block", "labeled", "scratch_scope":
			nextLabels := innerLabels
			if st.Label != "" {
				if schema.StmtsContainsMatchingBreak(st.Body, st.Label, false) {
					continue
				}
				nextLabels = copyStringBoolMap(innerLabels)
				nextLabels[st.Label] = true
			}
			if blockMustTerminateWithLabels(st.Body, nextLabels) {
				return true
			}
		case "if":
			if len(st.Else) > 0 && blockMustTerminateWithLabels(st.Then, innerLabels) && blockMustTerminateWithLabels(st.Else, innerLabels) {
				return true
			}
		case "try":
			if blockMustTerminateWithLabels(st.Finally, innerLabels) {
				return true
			}
			if blockMustTerminateWithLabels(st.Body, innerLabels) && (!st.HasCatch || blockMustTerminateWithLabels(st.CatchBody, innerLabels)) {
				return true
			}
		}
	}
	return false
}

type escapingExitsInfo struct {
	hasReturn      bool
	hasThrow       bool
	hasBreak       bool
	hasContinue    bool
	breakLabels    map[string]bool
	continueLabels map[string]bool
}

func collectEscapingExits(stmts []schema.Stmt, inLoop, inSwitch bool, innerLabels map[string]bool, out *escapingExitsInfo) {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case "return":
			out.hasReturn = true
		case "throw":
			out.hasThrow = true
		case "break":
			if st.Label == "" {
				if !inLoop && !inSwitch {
					out.hasBreak = true
				}
			} else if !innerLabels[st.Label] {
				if out.breakLabels == nil {
					out.breakLabels = map[string]bool{}
				}
				out.breakLabels[st.Label] = true
			}
		case "continue":
			if st.Label == "" {
				if !inLoop {
					out.hasContinue = true
				}
			} else if !innerLabels[st.Label] {
				if out.continueLabels == nil {
					out.continueLabels = map[string]bool{}
				}
				out.continueLabels[st.Label] = true
			}
		case "block", "labeled", "scratch_scope":
			nextLabels := innerLabels
			if st.Label != "" {
				nextLabels = copyStringBoolMap(innerLabels)
				nextLabels[st.Label] = true
			}
			collectEscapingExits(st.Body, inLoop, inSwitch, nextLabels, out)
		case "if":
			collectEscapingExits(st.Then, inLoop, inSwitch, innerLabels, out)
			collectEscapingExits(st.Else, inLoop, inSwitch, innerLabels, out)
		case "while", "do_while", "for", "for_of", "ecs_for_query":
			nextLabels := innerLabels
			if st.Label != "" {
				nextLabels = copyStringBoolMap(innerLabels)
				nextLabels[st.Label] = true
			}
			if st.Init != nil {
				collectEscapingExits([]schema.Stmt{*st.Init}, inLoop, inSwitch, innerLabels, out)
			}
			collectEscapingExits(st.Body, true, inSwitch, nextLabels, out)
		case "switch":
			nextLabels := innerLabels
			if st.Label != "" {
				nextLabels = copyStringBoolMap(innerLabels)
				nextLabels[st.Label] = true
			}
			for ci := range st.Cases {
				collectEscapingExits(st.Cases[ci].Body, inLoop, true, nextLabels, out)
			}
		case "try":
			prevThrow := out.hasThrow
			collectEscapingExits(st.Body, inLoop, inSwitch, innerLabels, out)
			if st.HasCatch {
				out.hasThrow = prevThrow
				collectEscapingExits(st.CatchBody, inLoop, inSwitch, innerLabels, out)
			}
			collectEscapingExits(st.Finally, inLoop, inSwitch, innerLabels, out)
		}
	}
}

type hirLexicalScope struct {
	parent *hirLexicalScope
	binds  map[string]string
}

func (s *hirLexicalScope) lookup(name string) string {
	for cur := s; cur != nil; cur = cur.parent {
		if k, ok := cur.binds[name]; ok {
			return k
		}
	}
	return name
}

type hirLexicalMap struct {
	stmtKey          map[*schema.Stmt]string
	iterKeys         map[*schema.Stmt][]string
	exprKey          map[*schema.Expr]string
	closureScopeKeys map[string]map[string]string
	ownKeys          map[string]bool
}

func (m *hirLexicalMap) varKeyOfStmt(st *schema.Stmt) string {
	if m != nil && st != nil {
		if k, ok := m.stmtKey[st]; ok && k != "" {
			return k
		}
	}
	if st != nil {
		return st.Name
	}
	return ""
}

func (m *hirLexicalMap) varKeyOfExpr(e *schema.Expr) string {
	if m != nil && e != nil {
		if k, ok := m.exprKey[e]; ok && k != "" {
			return k
		}
	}
	if e != nil {
		return e.Name
	}
	return ""
}

func resolveHirLexicalKeys(hf *schema.Function, transitiveCaptures map[string][]schema.Capture) *hirLexicalMap {
	out := &hirLexicalMap{
		stmtKey:          map[*schema.Stmt]string{},
		iterKeys:         map[*schema.Stmt][]string{},
		exprKey:          map[*schema.Expr]string{},
		closureScopeKeys: map[string]map[string]string{},
		ownKeys:          map[string]bool{},
	}
	if hf == nil {
		return out
	}
	captureRoot := &hirLexicalScope{binds: map[string]string{}}
	usedKeys := map[string]bool{}
	seq := 0
	for _, cv := range transitiveCaptures[hf.ID] {
		captureRoot.binds[cv.Name] = cv.Name
		usedKeys[cv.Name] = true
	}
	declare := func(sc *hirLexicalScope, name string) string {
		if name == "" {
			return ""
		}
		if existing, ok := sc.binds[name]; ok {
			return existing
		}
		if !usedKeys[name] {
			usedKeys[name] = true
			sc.binds[name] = name
			out.ownKeys[name] = true
			return name
		}
		seq++
		k := fmt.Sprintf("%s#%d", name, seq)
		usedKeys[k] = true
		sc.binds[name] = k
		out.ownKeys[k] = true
		return k
	}
	newChild := func(parent *hirLexicalScope) *hirLexicalScope {
		return &hirLexicalScope{parent: parent, binds: map[string]string{}}
	}
	fnScope := newChild(captureRoot)
	for _, p := range hf.Params {
		if p.Name != "" {
			declare(fnScope, p.Name)
		}
	}
	predeclareBlock := func(stmts []schema.Stmt, sc *hirLexicalScope) {
		for i := range stmts {
			st := &stmts[i]
			if st.Kind == "var" && st.Name != "" {
				out.stmtKey[st] = declare(sc, st.Name)
			}
		}
	}
	resolveExpr := func(e *schema.Expr, sc *hirLexicalScope) {
		schema.WalkExpr(e, func(sub *schema.Expr) {
			switch sub.Kind {
			case "local":
				out.exprKey[sub] = sc.lookup(sub.Name)
			case "env_var":
				if sub.EnvDepth == 0 {
					out.exprKey[sub] = sc.lookup(sub.Name)
				} else {
					out.exprKey[sub] = sub.Name
				}
			case "closure":
				m := map[string]string{}
				for _, cv := range transitiveCaptures[sub.Target] {
					m[cv.Name] = sc.lookup(cv.Name)
				}
				out.closureScopeKeys[sub.Target] = m
			}
		})
	}
	var resolveStmts func(stmts []schema.Stmt, sc *hirLexicalScope)
	var resolveStmt func(st *schema.Stmt, sc *hirLexicalScope)
	resolveStmts = func(stmts []schema.Stmt, sc *hirLexicalScope) {
		predeclareBlock(stmts, sc)
		for i := range stmts {
			resolveStmt(&stmts[i], sc)
		}
	}
	resolveStmt = func(st *schema.Stmt, sc *hirLexicalScope) {
		if st == nil {
			return
		}
		switch st.Kind {
		case "var":
			if st.Name != "" && out.stmtKey[st] == "" {
				out.stmtKey[st] = declare(sc, st.Name)
			}
			resolveExpr(st.Expr, sc)
		case "expr", "return", "throw":
			resolveExpr(st.Expr, sc)
		case "block", "labeled":
			resolveStmts(st.Body, newChild(sc))
		case "scratch_scope":
			bodySc := newChild(sc)
			if st.Name != "" {
				out.stmtKey[st] = declare(bodySc, st.Name)
			}
			resolveStmts(st.Body, bodySc)
		case "if":
			resolveExpr(st.Cond, sc)
			resolveStmts(st.Then, newChild(sc))
			resolveStmts(st.Else, newChild(sc))
		case "while":
			resolveExpr(st.Cond, sc)
			resolveStmts(st.Body, newChild(sc))
		case "do_while":
			resolveStmts(st.Body, newChild(sc))
			resolveExpr(st.Cond, sc)
		case "for":
			loopSc := newChild(sc)
			if st.Init != nil {
				if st.Init.Kind == "block" {
					resolveStmts(st.Init.Body, loopSc)
				} else {
					if st.Init.Kind == "var" && st.Init.Name != "" {
						out.stmtKey[st.Init] = declare(loopSc, st.Init.Name)
					}
					resolveStmt(st.Init, loopSc)
				}
			}
			resolveExpr(st.Cond, loopSc)
			resolveExpr(st.Update, loopSc)
			resolveStmts(st.Body, newChild(loopSc))
		case "for_of", "ecs_for_query":
			resolveExpr(st.Expr, sc)
			loopSc := newChild(sc)
			if st.Name != "" {
				out.stmtKey[st] = declare(loopSc, st.Name)
			}
			for _, iv := range st.IterVars {
				if iv != "" {
					out.iterKeys[st] = append(out.iterKeys[st], declare(loopSc, iv))
				}
			}
			resolveStmts(st.Body, newChild(loopSc))
		case "switch":
			resolveExpr(st.Expr, sc)
			swSc := newChild(sc)
			for i := range st.Cases {
				predeclareBlock(st.Cases[i].Body, swSc)
			}
			for i := range st.Cases {
				resolveExpr(st.Cases[i].Test, swSc)
				for j := range st.Cases[i].Body {
					resolveStmt(&st.Cases[i].Body[j], swSc)
				}
			}
		case "try":
			resolveStmts(st.Body, newChild(sc))
			if st.HasCatch {
				catchSc := newChild(sc)
				if st.CatchVar != "" {
					out.stmtKey[st] = declare(catchSc, st.CatchVar)
				}
				resolveStmts(st.CatchBody, newChild(catchSc))
			}
			resolveStmts(st.Finally, newChild(sc))
		}
	}
	resolveStmts(hf.Body, fnScope)
	return out
}

func extractExprParams(e *schema.Expr, pa map[string]map[int]bool, lex *hirLexicalMap) map[int]bool {
	for e != nil && (e.Kind == "cast" || e.Kind == "non_null" || e.Kind == "spread") {
		e = e.Left
	}
	if e == nil {
		return nil
	}
	switch e.Kind {
	case "local":
		return pa[lex.varKeyOfExpr(e)]
	case "env_var":
		if e.EnvDepth == 0 {
			return pa[lex.varKeyOfExpr(e)]
		}
		return nil
	case "this":
		return pa["this"]
	case "assign":
		return extractExprParams(e.Right, pa, lex)
	case "seq":
		if len(e.Args) > 0 {
			return extractExprParams(e.Args[len(e.Args)-1], pa, lex)
		}
		return nil
	case "elem_get", "opt_elem", "prop_get", "opt_prop":
		return extractExprParams(e.Receiver, pa, lex)
	case "tuple_lit", "array_lit":
		out := map[int]bool{}
		for _, a := range e.Args {
			for k := range extractExprParams(a, pa, lex) {
				out[k] = true
			}
		}
		return out
	case "object_lit":
		out := map[int]bool{}
		for _, p := range e.Props {
			for k := range extractExprParams(p.Value, pa, lex) {
				out[k] = true
			}
		}
		return out
	case "ternary":
		out := map[int]bool{}
		for k := range extractExprParams(e.Then, pa, lex) {
			out[k] = true
		}
		for k := range extractExprParams(e.Else, pa, lex) {
			out[k] = true
		}
		return out
	case "nullish":
		out := map[int]bool{}
		for k := range extractExprParams(e.Left, pa, lex) {
			out[k] = true
		}
		for k := range extractExprParams(e.Right, pa, lex) {
			out[k] = true
		}
		return out
	case "binary":
		if e.Op == "||" || e.Op == "&&" {
			out := map[int]bool{}
			for k := range extractExprParams(e.Left, pa, lex) {
				out[k] = true
			}
			for k := range extractExprParams(e.Right, pa, lex) {
				out[k] = true
			}
			return out
		}
	}
	return nil
}

func extractExprGlobals(e *schema.Expr, ga map[string]map[string]bool, lex *hirLexicalMap) map[string]bool {
	for e != nil && (e.Kind == "cast" || e.Kind == "non_null" || e.Kind == "spread") {
		e = e.Left
	}
	if e == nil {
		return nil
	}
	switch e.Kind {
	case "global":
		return map[string]bool{e.Target: true}
	case "local":
		return ga[lex.varKeyOfExpr(e)]
	case "env_var":
		if e.EnvDepth == 0 {
			return ga[lex.varKeyOfExpr(e)]
		}
		return nil
	case "assign":
		return extractExprGlobals(e.Right, ga, lex)
	case "seq":
		if len(e.Args) > 0 {
			return extractExprGlobals(e.Args[len(e.Args)-1], ga, lex)
		}
		return nil
	case "elem_get", "opt_elem", "prop_get", "opt_prop":
		return extractExprGlobals(e.Receiver, ga, lex)
	case "array_lit", "tuple_lit":
		out := map[string]bool{}
		for _, a := range e.Args {
			mergeOwnerSets(out, extractExprGlobals(a, ga, lex))
		}
		return out
	case "object_lit":
		out := map[string]bool{}
		for _, p := range e.Props {
			mergeOwnerSets(out, extractExprGlobals(p.Value, ga, lex))
		}
		return out
	case "ternary":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprGlobals(e.Then, ga, lex))
		mergeOwnerSets(out, extractExprGlobals(e.Else, ga, lex))
		return out
	case "nullish":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprGlobals(e.Left, ga, lex))
		mergeOwnerSets(out, extractExprGlobals(e.Right, ga, lex))
		return out
	case "binary":
		if e.Op == "||" || e.Op == "&&" {
			out := map[string]bool{}
			mergeOwnerSets(out, extractExprGlobals(e.Left, ga, lex))
			mergeOwnerSets(out, extractExprGlobals(e.Right, ga, lex))
			return out
		}
	}
	return nil
}

func extractExprCaps(e *schema.Expr, ca map[string]map[string]bool, lex *hirLexicalMap) map[string]bool {
	for e != nil && (e.Kind == "cast" || e.Kind == "non_null" || e.Kind == "spread") {
		e = e.Left
	}
	if e == nil {
		return nil
	}
	switch e.Kind {
	case "env_var":
		if e.EnvDepth > 0 {
			return map[string]bool{e.Name: true}
		}
		return ca[lex.varKeyOfExpr(e)]
	case "local":
		return ca[lex.varKeyOfExpr(e)]
	case "assign":
		return extractExprCaps(e.Right, ca, lex)
	case "seq":
		if len(e.Args) > 0 {
			return extractExprCaps(e.Args[len(e.Args)-1], ca, lex)
		}
		return nil
	case "elem_get", "opt_elem", "prop_get", "opt_prop":
		return extractExprCaps(e.Receiver, ca, lex)
	case "array_lit", "tuple_lit":
		out := map[string]bool{}
		for _, a := range e.Args {
			mergeOwnerSets(out, extractExprCaps(a, ca, lex))
		}
		return out
	case "object_lit":
		out := map[string]bool{}
		for _, p := range e.Props {
			mergeOwnerSets(out, extractExprCaps(p.Value, ca, lex))
		}
		return out
	case "ternary":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprCaps(e.Then, ca, lex))
		mergeOwnerSets(out, extractExprCaps(e.Else, ca, lex))
		return out
	case "nullish":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprCaps(e.Left, ca, lex))
		mergeOwnerSets(out, extractExprCaps(e.Right, ca, lex))
		return out
	case "binary":
		if e.Op == "||" || e.Op == "&&" {
			out := map[string]bool{}
			mergeOwnerSets(out, extractExprCaps(e.Left, ca, lex))
			mergeOwnerSets(out, extractExprCaps(e.Right, ca, lex))
			return out
		}
	}
	return nil
}

func extractExprEscapedCaps(e *schema.Expr, ca map[string]map[string]bool, eca map[string]map[string]bool, transitiveCaptures map[string][]schema.Capture, lex *hirLexicalMap) map[string]bool {
	for e != nil && (e.Kind == "cast" || e.Kind == "non_null" || e.Kind == "spread") {
		e = e.Left
	}
	if e == nil {
		return nil
	}
	switch e.Kind {
	case "env_var":
		if e.EnvDepth > 0 {
			return map[string]bool{e.Name: true}
		}
		k := lex.varKeyOfExpr(e)
		out := map[string]bool{}
		mergeOwnerSets(out, ca[k])
		mergeOwnerSets(out, eca[k])
		if len(out) > 0 {
			return out
		}
		return nil
	case "local":
		k := lex.varKeyOfExpr(e)
		out := map[string]bool{}
		mergeOwnerSets(out, ca[k])
		mergeOwnerSets(out, eca[k])
		if len(out) > 0 {
			return out
		}
		return nil
	case "closure":
		if caps := transitiveCaptures[e.Target]; len(caps) > 0 {
			clScope := lex.closureScopeKeys[e.Target]
			out := map[string]bool{}
			for _, capVar := range caps {
				k := capVar.Name
				if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
					k = mapped
				}
				if lex == nil || !lex.ownKeys[k] {
					out[capVar.Name] = true
				}
				mergeOwnerSets(out, ca[k])
				mergeOwnerSets(out, eca[k])
			}
			if len(out) > 0 {
				return out
			}
		}
		return nil
	case "assign":
		return extractExprEscapedCaps(e.Right, ca, eca, transitiveCaptures, lex)
	case "seq":
		if len(e.Args) > 0 {
			return extractExprEscapedCaps(e.Args[len(e.Args)-1], ca, eca, transitiveCaptures, lex)
		}
		return nil
	case "elem_get", "opt_elem", "prop_get", "opt_prop":
		et := types.RemoveNullishUnion(e.Type)
		if prelude.ScalarTypes[et] || et == "bool" || et == "string" || et == "void" || et == "null" || et == "undefined" || et == "never" || et == "bigint" {
			return nil
		}
		return extractExprEscapedCaps(e.Receiver, ca, eca, transitiveCaptures, lex)
	case "array_lit", "tuple_lit":
		out := map[string]bool{}
		for _, a := range e.Args {
			mergeOwnerSets(out, extractExprEscapedCaps(a, ca, eca, transitiveCaptures, lex))
		}
		return out
	case "object_lit":
		out := map[string]bool{}
		for _, p := range e.Props {
			mergeOwnerSets(out, extractExprEscapedCaps(p.Value, ca, eca, transitiveCaptures, lex))
		}
		return out
	case "ternary":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprEscapedCaps(e.Then, ca, eca, transitiveCaptures, lex))
		mergeOwnerSets(out, extractExprEscapedCaps(e.Else, ca, eca, transitiveCaptures, lex))
		return out
	case "nullish":
		out := map[string]bool{}
		mergeOwnerSets(out, extractExprEscapedCaps(e.Left, ca, eca, transitiveCaptures, lex))
		mergeOwnerSets(out, extractExprEscapedCaps(e.Right, ca, eca, transitiveCaptures, lex))
		return out
	case "binary":
		if e.Op == "||" || e.Op == "&&" {
			out := map[string]bool{}
			mergeOwnerSets(out, extractExprEscapedCaps(e.Left, ca, eca, transitiveCaptures, lex))
			mergeOwnerSets(out, extractExprEscapedCaps(e.Right, ca, eca, transitiveCaptures, lex))
			return out
		}
	}
	return nil
}

func exprIsFnValue(e *schema.Expr) bool {
	for e != nil && (e.Kind == "cast" || e.Kind == "non_null") {
		e = e.Left
	}
	if e == nil {
		return false
	}
	if e.Kind == "closure" || e.Kind == "fn_ref" {
		return true
	}
	if e.Kind == "assign" {
		return exprIsFnValue(e.Right)
	}
	if e.Kind == "seq" && len(e.Args) > 0 {
		return exprIsFnValue(e.Args[len(e.Args)-1])
	}
	if e.Kind == "ternary" {
		return exprIsFnValue(e.Then) || exprIsFnValue(e.Else)
	}
	if e.Kind == "nullish" || (e.Kind == "binary" && (e.Op == "||" || e.Op == "&&")) {
		return exprIsFnValue(e.Left) || exprIsFnValue(e.Right)
	}
	if _, _, isFn := types.ParseFnSigType(types.RemoveNullishUnion(e.Type)); isFn {
		return true
	}
	return false
}

func exprMayPointToHeap(e *schema.Expr, ha map[string]bool, lex *hirLexicalMap) bool {
	for e != nil {
		if e.Kind == "cast" || e.Kind == "non_null" || e.Kind == "spread" {
			e = e.Left
		} else if e.Kind == "assign" {
			e = e.Right
		} else if e.Kind == "seq" && len(e.Args) > 0 {
			e = e.Args[len(e.Args)-1]
		} else {
			break
		}
	}
	if e == nil {
		return false
	}
	switch e.Kind {
	case "prop_get", "opt_prop", "elem_get", "opt_elem", "global",
		"call", "method_call", "super_method", "call_indirect", "opt_call":
		return true
	case "local":
		return ha[lex.varKeyOfExpr(e)]
	case "env_var":
		if e.EnvDepth == 0 {
			return ha[lex.varKeyOfExpr(e)]
		}
		return false
	case "ternary":
		return exprMayPointToHeap(e.Then, ha, lex) || exprMayPointToHeap(e.Else, ha, lex)
	case "nullish":
		return exprMayPointToHeap(e.Left, ha, lex) || exprMayPointToHeap(e.Right, ha, lex)
	case "binary":
		if e.Op == "||" || e.Op == "&&" {
			return exprMayPointToHeap(e.Left, ha, lex) || exprMayPointToHeap(e.Right, ha, lex)
		}
	}
	return false
}
