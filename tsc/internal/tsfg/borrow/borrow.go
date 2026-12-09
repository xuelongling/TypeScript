// SPDX-License-Identifier: Apache-2.0
// Static ReadSpan<T> / Span<T> Non-Escape & Active-Borrow Stability Analyzer (R01 Section 5.4 / ADR-0020).
package borrow

import (
	"fmt"
	"slices"
	"sort"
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
		case "break":
			if st.Label == "" || !innerLabels[st.Label] {
				return true
			}
		case "block", "labeled":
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
		case "block", "labeled":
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

func (c *Checker) resolveCtorTarget(e *schema.Expr) string {
	if e == nil {
		return ""
	}
	if e.Target != "" && c.fnByID[e.Target] != nil {
		return e.Target
	}
	classID := e.OwnerType
	if classID == "" {
		classID = e.Type
	}
	for cur := c.typeByID[classID]; cur != nil; cur = c.typeByID[cur.BaseClass] {
		if cur.ConstructorID != "" && c.fnByID[cur.ConstructorID] != nil {
			return cur.ConstructorID
		}
		if m := c.host.FindMethod(cur, "constructor", "constructor"); m != nil && c.fnByID[m.FunctionID] != nil {
			return m.FunctionID
		}
		if cur.BaseClass == "" {
			break
		}
	}
	return ""
}

// resolveCallTargets returns all concrete HIR function IDs reachable from a direct, super, or virtual/interface call.
func (c *Checker) findCallMethodsOnType(td *schema.TypeDecl, methodName string, targetID string, argCount int) ([]string, bool) {
	if td == nil {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	hasUnk := false
	addSlot := func(m *schema.MethodSlot) {
		if m == nil {
			return
		}
		id := m.FunctionID
		if id != "" && c.fnByID[id] != nil && !strings.HasPrefix(id, "extern:") {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		} else if id != "" {
			hasUnk = true
		}
	}
	methodKind := "method"
	if targetID != "" {
		if fn := c.fnByID[targetID]; fn != nil && (fn.Kind == "getter" || fn.Kind == "setter") {
			methodKind = fn.Kind
		} else if strings.HasPrefix(targetID, "get:") || strings.HasPrefix(targetID, "getter:") {
			methodKind = "getter"
		} else if strings.HasPrefix(targetID, "set:") || strings.HasPrefix(targetID, "setter:") {
			methodKind = "setter"
		}
	}
	addSlot(c.host.FindMethod(td, methodName, methodKind))
	if targetID == "" {
		if argCount == 0 {
			addSlot(c.host.FindMethod(td, methodName, "getter"))
		} else if argCount == 1 {
			addSlot(c.host.FindMethod(td, methodName, "setter"))
		}
	}
	if methodKind == "method" {
		specName := ""
		if idx := strings.LastIndex(targetID, "#"); idx >= 0 {
			specName = targetID[idx+1:]
		}
		if specName != "" && specName != methodName {
			addSlot(c.host.FindMethod(td, specName, "generic_method_spec"))
		} else if methodName != "" {
			for i := range td.Methods {
				m := &td.Methods[i]
				if m.Kind == "generic_method_spec" && (m.Name == methodName || strings.HasPrefix(m.Name, methodName+"__")) {
					addSlot(m)
				}
			}
		}
	}
	return out, hasUnk
}

func (c *Checker) resolveAccessorTargets(e *schema.Expr, kind string) ([]string, bool) {
	if e == nil || e.Receiver == nil || e.Name == "" {
		return nil, false
	}
	recvT := types.RemoveNullishUnion(e.Receiver.Type)
	if recvT == "" || recvT == "unknown" {
		return nil, true
	}
	targetSet := map[string]bool{}
	hasUnknown := false
	addMethod := func(m *schema.MethodSlot) {
		if m == nil {
			return
		}
		if m.FunctionID != "" && c.fnByID[m.FunctionID] != nil && !strings.HasPrefix(m.FunctionID, "extern:") {
			targetSet[m.FunctionID] = true
		} else {
			hasUnknown = true
		}
	}
	for _, rawArm := range types.SplitUnionTopLevel(recvT) {
		arm := rawArm
		if base := c.readonlyViewBase[arm]; base != "" {
			arm = base
		}
		if arm == "" || arm == "unknown" {
			hasUnknown = true
			continue
		}
		td := c.typeByID[arm]
		if td == nil {
			if strings.HasPrefix(arm, "type:") {
				hasUnknown = true
			}
			continue
		}
		c.host.EnsureTypePopulated(td)
		if isConcreteClassLikeType(td) {
			addMethod(c.host.FindMethod(td, e.Name, kind))
			for _, subTD := range c.host.Types() {
				if !isConcreteClassLikeType(subTD) || subTD.ID == td.ID || strings.HasPrefix(subTD.ID, "ro:") {
					continue
				}
				if c.host.IsSubclassOf(subTD, td) {
					addMethod(c.host.FindMethod(subTD, e.Name, kind))
				}
			}
		} else {
			addMethod(c.host.FindMethod(td, e.Name, kind))
			for _, implTD := range c.host.Types() {
				if (!isConcreteClassLikeType(implTD) && implTD.Kind != "struct_lit") || implTD.ID == td.ID || strings.HasPrefix(implTD.ID, "ro:") {
					continue
				}
				if slices.Contains(implTD.Implements, td.ID) || slices.Contains(td.ImplementingID, implTD.ID) || c.host.TypeStructurallyHasShape(implTD, td) {
					addMethod(c.host.FindMethod(implTD, e.Name, kind))
				}
			}
		}
	}
	out := make([]string, 0, len(targetSet))
	for id := range targetSet {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, hasUnknown
}

func (c *Checker) ensureBorrowObjLitCallables() {
	if c == nil || c.borrowObjLitScanned {
		return
	}
	c.borrowObjLitScanned = true
	c.borrowObjLitCallables = map[string][]string{}
	c.borrowObjLitCallableUnknown = map[string]bool{}

	recordCallable := func(typeIDs []string, propName string, val *schema.Expr) {
		if propName == "" || val == nil {
			return
		}
		var walkVal func(ex *schema.Expr, depth int)
		walkVal = func(ex *schema.Expr, depth int) {
			if ex == nil || depth > 12 {
				return
			}
			switch ex.Kind {
			case "closure", "fn_ref":
				if ex.Target != "" && c.fnByID[ex.Target] != nil && !strings.HasPrefix(ex.Target, "extern:") {
					for _, tid := range typeIDs {
						if tid == "" {
							continue
						}
						k := tid + "#" + propName
						if !slices.Contains(c.borrowObjLitCallables[k], ex.Target) {
							c.borrowObjLitCallables[k] = append(c.borrowObjLitCallables[k], ex.Target)
						}
					}
					return
				}
				for _, tid := range typeIDs {
					if tid != "" {
						c.borrowObjLitCallableUnknown[tid+"#"+propName] = true
					}
				}
			case "cast", "non_null":
				walkVal(ex.Left, depth+1)
			case "ternary":
				walkVal(ex.Then, depth+1)
				walkVal(ex.Else, depth+1)
			case "nullish":
				walkVal(ex.Left, depth+1)
				walkVal(ex.Right, depth+1)
			case "binary":
				if ex.Op == "&&" || ex.Op == "||" {
					walkVal(ex.Left, depth+1)
					walkVal(ex.Right, depth+1)
				}
			case "seq":
				if len(ex.Args) > 0 {
					walkVal(ex.Args[len(ex.Args)-1], depth+1)
				}
			default:
				ft := types.RemoveNullishUnion(ex.Type)
				arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
				if len(arms) > 0 || hasUnk || ft == "unknown" {
					for _, tid := range typeIDs {
						if tid != "" {
							c.borrowObjLitCallableUnknown[tid+"#"+propName] = true
						}
					}
				}
			}
		}
		walkVal(val, 0)
	}

	var scanObjLit func(targetType string, rhs *schema.Expr, depth int)
	scanObjLit = func(targetType string, rhs *schema.Expr, depth int) {
		if rhs == nil || depth > 16 {
			return
		}
		switch rhs.Kind {
		case "cast", "non_null":
			if rhs.Kind == "cast" && rhs.Type != "" {
				scanObjLit(rhs.Type, rhs.Left, depth+1)
			}
			scanObjLit(targetType, rhs.Left, depth+1)
			return
		case "ternary":
			scanObjLit(targetType, rhs.Then, depth+1)
			scanObjLit(targetType, rhs.Else, depth+1)
			return
		case "nullish":
			scanObjLit(targetType, rhs.Left, depth+1)
			scanObjLit(targetType, rhs.Right, depth+1)
			return
		case "binary":
			if rhs.Op == "&&" || rhs.Op == "||" {
				scanObjLit(targetType, rhs.Left, depth+1)
				scanObjLit(targetType, rhs.Right, depth+1)
			}
			return
		case "seq":
			if len(rhs.Args) > 0 {
				scanObjLit(targetType, rhs.Args[len(rhs.Args)-1], depth+1)
			}
			return
		case "tuple_lit":
			tupT := targetType
			if tupT == "" {
				tupT = rhs.Type
			}
			elems := types.ParseTupleTypes(tupT)
			for i, a := range rhs.Args {
				elT := ""
				if i < len(elems) {
					elT = elems[i]
				}
				scanObjLit(elT, a, depth+1)
			}
			return
		case "array_lit":
			arrT := targetType
			if arrT == "" {
				arrT = rhs.Type
			}
			elT, _, _ := types.ParseArrayLikeElem(arrT)
			for _, a := range rhs.Args {
				scanObjLit(elT, a, depth+1)
			}
			return
		case "object_lit":
		default:
			return
		}
		var typeIDs []string
		addTypeIDs := func(t string) {
			for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
				if base := c.readonlyViewBase[arm]; base != "" {
					arm = base
				}
				if arm != "" && !slices.Contains(typeIDs, arm) {
					typeIDs = append(typeIDs, arm)
				}
			}
		}
		addTypeIDs(rhs.Type)
		addTypeIDs(targetType)
		for _, p := range rhs.Props {
			if p.Value == nil {
				continue
			}
			recordCallable(typeIDs, p.Key, p.Value)
			propTarget := ""
			for _, tid := range typeIDs {
				if td := c.typeByID[tid]; td != nil {
					if fi := schema.FindFieldIndex(td, p.Key); fi >= 0 {
						propTarget = td.Fields[fi].Type
						break
					}
				}
			}
			scanObjLit(propTarget, p.Value, depth+1)
		}
	}

	for _, g := range c.host.Globals() {
		if g != nil && g.InitExpr != nil {
			scanObjLit(g.Type, g.InitExpr, 0)
		}
	}
	for _, hf := range c.host.Functions() {
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "var":
				if st.Expr != nil {
					scanObjLit(st.Type, st.Expr, 0)
				}
			case "return":
				if st.Expr != nil {
					scanObjLit(hf.ReturnType, st.Expr, 0)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "object_lit":
				scanObjLit(e.Type, e, 0)
			case "assign":
				if e.Left != nil && e.Right != nil {
					scanObjLit(e.Left.Type, e.Right, 0)
				}
			case "prop_set":
				if e.Right != nil {
					scanObjLit(e.Type, e.Right, 0)
					var recvIDs []string
					addIDs := func(t string) {
						for _, arm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(t)) {
							if base := c.readonlyViewBase[arm]; base != "" {
								arm = base
							}
							if arm != "" && !slices.Contains(recvIDs, arm) {
								recvIDs = append(recvIDs, arm)
							}
						}
					}
					addIDs(e.OwnerType)
					if e.Receiver != nil {
						addIDs(e.Receiver.Type)
					}
					recordCallable(recvIDs, e.Name, e.Right)
				}
			case "elem_set":
				if rhs := schema.AssignRHS(e); rhs != nil {
					elT := e.Type
					if e.Receiver != nil {
						if ae, _, ok := types.ParseArrayLikeElem(e.Receiver.Type); ok && ae != "" {
							elT = ae
						}
					}
					scanObjLit(elT, rhs, 0)
				}
			case "cast":
				if e.Left != nil {
					scanObjLit(e.Type, e.Left, 0)
				}
			case "call", "method_call", "super_method", "new":
				if callee := c.fnByID[e.Target]; callee != nil {
					off := 0
					if callee.OwnerClass != "" && len(callee.Params) > 0 && callee.Params[0].Name == "this" {
						off = 1
					}
					for i, a := range e.Args {
						if i+off < len(callee.Params) {
							scanObjLit(callee.Params[i+off].Type, a, 0)
						}
					}
				}
			}
		})
	}
}

func (c *Checker) calleeParamOffset(fnID string, defaultOff int) int {
	if defaultOff == 0 {
		return 0
	}
	if tf := c.fnByID[fnID]; tf != nil {
		if len(tf.Params) > 0 && tf.Params[0].Name == "this" {
			return 1
		}
		return 0
	}
	return defaultOff
}

func (c *Checker) resolveCallTargets(e *schema.Expr) ([]string, bool) {
	if e == nil {
		return nil, true
	}
	switch e.Kind {
	case "call", "super_method":
		if e.Target != "" && c.fnByID[e.Target] != nil && !strings.HasPrefix(e.Target, "extern:") {
			return []string{e.Target}, false
		}
		return nil, true
	case "new", "super_ctor":
		if cid := c.resolveCtorTarget(e); cid != "" && !strings.HasPrefix(cid, "extern:") {
			return []string{cid}, false
		}
		return nil, true
	case "method_call":
		c.ensureBorrowObjLitCallables()
		targetSet := map[string]bool{}
		hasUnknown := false
		if e.Target != "" {
			if c.fnByID[e.Target] != nil && !strings.HasPrefix(e.Target, "extern:") {
				targetSet[e.Target] = true
			} else {
				hasUnknown = true
			}
		}
		ownerType := e.OwnerType
		if ownerType == "" && e.Receiver != nil {
			ownerType = e.Receiver.Type
		}
		addObjLitTargetsFor := func(tid string) bool {
			k := tid + "#" + e.Name
			added := false
			if c.borrowObjLitCallableUnknown[k] {
				hasUnknown = true
				added = true
			}
			for _, fid := range c.borrowObjLitCallables[k] {
				targetSet[fid] = true
				added = true
			}
			return added
		}
		if ownerType == "" || ownerType == "unknown" {
			hasUnknown = true
		} else {
			for _, rawArm := range types.SplitUnionTopLevel(types.RemoveNullishUnion(ownerType)) {
				arm := rawArm
				if base := c.readonlyViewBase[arm]; base != "" {
					arm = base
				}
				td := c.typeByID[arm]
				if td == nil {
					hasUnknown = true
					continue
				}
				c.host.EnsureTypePopulated(td)
				if isConcreteClassLikeType(td) {
					foundClassImpl := false
					fids, armUnk := c.findCallMethodsOnType(td, e.Name, e.Target, len(e.Args))
					if armUnk {
						hasUnknown = true
					}
					for _, fid := range fids {
						targetSet[fid] = true
						foundClassImpl = true
					}
					if addObjLitTargetsFor(td.ID) {
						foundClassImpl = true
					}
					for _, subTD := range c.host.Types() {
						if !isConcreteClassLikeType(subTD) || subTD.ID == td.ID || strings.HasPrefix(subTD.ID, "ro:") {
							continue
						}
						if c.host.IsSubclassOf(subTD, td) {
							subFids, subUnk := c.findCallMethodsOnType(subTD, e.Name, e.Target, len(e.Args))
							if subUnk {
								hasUnknown = true
							}
							for _, fid := range subFids {
								targetSet[fid] = true
								foundClassImpl = true
							}
							if addObjLitTargetsFor(subTD.ID) {
								foundClassImpl = true
							}
						}
					}
					if !foundClassImpl {
						if fi := schema.FindFieldIndex(td, e.Name); fi >= 0 {
							ft := types.RemoveNullishUnion(td.Fields[fi].Type)
							arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
							if len(arms) > 0 || hasUnk || ft == "unknown" {
								hasUnknown = true
							}
						} else {
							hasUnknown = true
						}
					}
				} else {
					foundImpl := false
					addedSelfObj := addObjLitTargetsFor(td.ID)
					if addedSelfObj {
						foundImpl = true
					}
					if td.Kind == "struct_lit" {
						fids, armUnk := c.findCallMethodsOnType(td, e.Name, e.Target, len(e.Args))
						if armUnk {
							hasUnknown = true
						}
						for _, fid := range fids {
							if addedSelfObj && !c.borrowObjLitCallableUnknown[td.ID+"#"+e.Name] && strings.HasSuffix(fid, "$bridge") {
								continue
							}
							targetSet[fid] = true
							foundImpl = true
						}
					}
					for _, implTD := range c.host.Types() {
						if (!isConcreteClassLikeType(implTD) && implTD.Kind != "struct_lit") || implTD.ID == td.ID || strings.HasPrefix(implTD.ID, "ro:") {
							continue
						}
						if slices.Contains(implTD.Implements, td.ID) || slices.Contains(td.ImplementingID, implTD.ID) || c.host.TypeStructurallyHasShape(implTD, td) {
							fids, implUnk := c.findCallMethodsOnType(implTD, e.Name, e.Target, len(e.Args))
							if implUnk {
								hasUnknown = true
							}
							addedObj := addObjLitTargetsFor(implTD.ID)
							if len(fids) > 0 || addedObj {
								for _, fid := range fids {
									if implTD.Kind == "struct_lit" && addedObj && !c.borrowObjLitCallableUnknown[implTD.ID+"#"+e.Name] && strings.HasSuffix(fid, "$bridge") {
										continue
									}
									targetSet[fid] = true
								}
								foundImpl = true
							} else if fi := schema.FindFieldIndex(implTD, e.Name); fi >= 0 {
								ft := types.RemoveNullishUnion(implTD.Fields[fi].Type)
								arms, _, _, hasUnk := c.host.ExtractCallableArms(ft)
								if len(arms) > 0 || hasUnk || ft == "unknown" {
									hasUnknown = true
								} else {
									foundImpl = true
								}
							}
						}
					}
					if !foundImpl {
						hasUnknown = true
					}
				}
			}
		}
		out := make([]string, 0, len(targetSet))
		for id := range targetSet {
			out = append(out, id)
		}
		sort.Strings(out)
		return out, hasUnknown
	}
	return nil, true
}

func (c *Checker) collectFnValueTargets(hf *schema.Function, lex *hirLexicalMap) (map[string]*fnTargetSet, func(e *schema.Expr) ([]string, bool), func(e *schema.Expr) bool) {
	fnVars := map[string]*fnTargetSet{}
	for _, p := range hf.Params {
		arms, _, _, hasUnk := c.host.ExtractCallableArms(p.Type)
		if len(arms) > 0 || hasUnk || p.Type == "unknown" {
			fnVars[p.Name] = &fnTargetSet{fns: map[string]bool{}, hasUnknown: true, nonParamUnknown: false}
		}
	}
	for _, capVar := range hf.Captures {
		arms, _, _, hasUnk := c.host.ExtractCallableArms(capVar.Type)
		if len(arms) > 0 || hasUnk || capVar.Type == "unknown" {
			fnVars[capVar.Name] = &fnTargetSet{fns: map[string]bool{}, hasUnknown: true, nonParamUnknown: true}
		}
	}

	var exprTargetsFull func(e *schema.Expr) ([]string, bool, bool)
	exprTargetsFull = func(e *schema.Expr) ([]string, bool, bool) {
		if e == nil {
			return nil, true, true
		}
		switch e.Kind {
		case "closure":
			if e.Target != "" && c.fnByID[e.Target] != nil {
				return []string{e.Target}, false, false
			}
			return nil, true, true
		case "fn_ref":
			if e.Target != "" && c.fnByID[e.Target] != nil {
				return []string{e.Target}, false, false
			}
			return nil, true, true
		case "cast", "non_null":
			return exprTargetsFull(e.Left)
		case "assign":
			return exprTargetsFull(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprTargetsFull(e.Args[len(e.Args)-1])
			}
			return nil, true, true
		case "local", "env_var":
			if ts := fnVars[lex.varKeyOfExpr(e)]; ts != nil {
				out := make([]string, 0, len(ts.fns))
				for id := range ts.fns {
					out = append(out, id)
				}
				sort.Strings(out)
				return out, ts.hasUnknown, ts.nonParamUnknown
			}
			return nil, true, true
		case "ternary":
			t1, u1, np1 := exprTargetsFull(e.Then)
			t2, u2, np2 := exprTargetsFull(e.Else)
			m := map[string]bool{}
			for _, id := range t1 {
				m[id] = true
			}
			for _, id := range t2 {
				m[id] = true
			}
			out := make([]string, 0, len(m))
			for id := range m {
				out = append(out, id)
			}
			sort.Strings(out)
			return out, u1 || u2, np1 || np2
		case "nullish":
			t1, u1, np1 := exprTargetsFull(e.Left)
			t2, u2, np2 := exprTargetsFull(e.Right)
			m := map[string]bool{}
			for _, id := range t1 {
				m[id] = true
			}
			for _, id := range t2 {
				m[id] = true
			}
			out := make([]string, 0, len(m))
			for id := range m {
				out = append(out, id)
			}
			sort.Strings(out)
			return out, u1 || u2, np1 || np2
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				t1, u1, np1 := exprTargetsFull(e.Left)
				t2, u2, np2 := exprTargetsFull(e.Right)
				m := map[string]bool{}
				for _, id := range t1 {
					m[id] = true
				}
				for _, id := range t2 {
					m[id] = true
				}
				out := make([]string, 0, len(m))
				for id := range m {
					out = append(out, id)
				}
				sort.Strings(out)
				return out, u1 || u2, np1 || np2
			}
			return nil, true, true
		default:
			return nil, true, true
		}
	}

	mergeInto := func(name string, fns []string, unk bool, nonParamUnk bool) bool {
		changed := false
		cur := fnVars[name]
		if cur == nil {
			cur = &fnTargetSet{fns: map[string]bool{}}
			fnVars[name] = cur
			changed = true
		}
		for _, id := range fns {
			if !cur.fns[id] {
				cur.fns[id] = true
				changed = true
			}
		}
		if unk && !cur.hasUnknown {
			cur.hasUnknown = true
			changed = true
		}
		if nonParamUnk && !cur.nonParamUnknown {
			cur.nonParamUnknown = true
			changed = true
		}
		return changed
	}

	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Expr != nil {
				if _, _, isFn := types.ParseFnSigType(types.RemoveNullishUnion(st.Type)); isFn || exprIsFnValue(st.Expr) {
					fns, unk, npu := exprTargetsFull(st.Expr)
					if mergeInto(lex.varKeyOfStmt(st), fns, unk, npu) {
						changed = true
					}
				}
			}
		}, func(e *schema.Expr) {
			if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
				if _, _, isFn := types.ParseFnSigType(types.RemoveNullishUnion(e.Left.Type)); isFn || exprIsFnValue(e.Right) {
					fns, unk, npu := exprTargetsFull(e.Right)
					if mergeInto(lex.varKeyOfExpr(e.Left), fns, unk, npu) {
						changed = true
					}
				}
			}
		})
		if !changed {
			break
		}
	}
	exprTargets := func(e *schema.Expr) ([]string, bool) {
		t, u, _ := exprTargetsFull(e)
		return t, u
	}
	hasNonParamUnknown := func(e *schema.Expr) bool {
		_, _, npu := exprTargetsFull(e)
		return npu
	}
	return fnVars, exprTargets, hasNonParamUnknown
}

// resolveEnvVarOwnerFrame resolves the owning function ID of an outer `env_var` (with EnvDepth > 0)
// by walking enclosing closures while skipping empty-env intermediate frames (matching `captureBinding`),
// and returns all strictly-inner frame IDs whose lifetimes are shorter than the owning frame.
func (c *Checker) ResolveEnvVarOwnerFrame(fnID string, envDepth int, closureParent map[string]string) (ownerID string, innerFnIDs []string) {
	if envDepth <= 0 {
		return fnID, nil
	}
	curID := fnID
	seen := map[string]bool{curID: true}
	innerFnIDs = append(innerFnIDs, curID)
	hopsRemaining := envDepth
	for hopsRemaining > 0 && curID != "" {
		parentID := ""
		if curFn := c.fnByID[curID]; curFn != nil && curFn.ParentFnID != "" {
			parentID = curFn.ParentFnID
		} else if closureParent != nil {
			parentID = closureParent[curID]
		}
		if parentID == "" || seen[parentID] {
			break
		}
		seen[parentID] = true
		pFn := c.fnByID[parentID]
		hasEnv := pFn == nil || pFn.NeedsEnv || len(pFn.OwnEnvSlots) > 0
		if hasEnv {
			hopsRemaining--
			if hopsRemaining == 0 {
				return parentID, innerFnIDs
			}
		}
		innerFnIDs = append(innerFnIDs, parentID)
		curID = parentID
	}
	return fnID, innerFnIDs
}

func (c *Checker) CheckSpanBorrowSafety() {
	emitEscape := func(msg string, sp schema.Span) {
		c.host.AppendDiag(schema.Diagnostic{
			Code:     "r01-span-escape",
			RuleID:   "r01-spans",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}
	emitConflict := func(msg string, sp schema.Span) {
		c.host.AppendDiag(schema.Diagnostic{
			Code:     "r01-span-borrow-conflict",
			RuleID:   "r01-spans",
			Phase:    "semantic",
			Severity: "error",
			Message:  msg,
			Span:     sp,
		})
	}

	spanTypeMemo := map[string]bool{}
	hasSpanType := func(ty string) bool {
		return c.containsSpanType(ty, map[string]bool{}, spanTypeMemo)
	}
	cleanFnSigMemo := map[string]bool{}
	var checkTypeForEscapingFnSig func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool)
	checkTypeForEscapingFnSig = func(ty, ctxDesc string, sp schema.Span, visiting map[string]bool) {
		if ty == "" || ty == "unknown" || ty == "void" || ty == "never" || ty == "null" || ty == "undefined" {
			return
		}
		if cleanFnSigMemo[ty] || visiting[ty] {
			return
		}
		visiting[ty] = true
		beforeDiags := c.host.DiagCount()
		defer func() {
			if c.host.DiagCount() == beforeDiags {
				cleanFnSigMemo[ty] = true
			}
		}()
		if parts := types.SplitUnionTopLevel(ty); len(parts) > 1 {
			for _, p := range parts {
				checkTypeForEscapingFnSig(p, ctxDesc, sp, visiting)
			}
			return
		}
		if base := c.readonlyViewBase[ty]; base != "" && base != ty {
			checkTypeForEscapingFnSig(base, ctxDesc, sp, visiting)
			return
		}
		if strings.HasPrefix(ty, "ro:") {
			checkTypeForEscapingFnSig(strings.TrimPrefix(strings.TrimPrefix(ty, "ro:deep:"), "ro:"), ctxDesc, sp, visiting)
			return
		}
		if elems := types.ParseTupleTypes(ty); len(elems) > 0 {
			for _, el := range elems {
				checkTypeForEscapingFnSig(el, ctxDesc, sp, visiting)
			}
			return
		}
		if pTypes, rType, ok := types.ParseFnSigType(ty); ok {
			if hasSpanType(rType) {
				emitEscape(fmt.Sprintf("callable type '%s' in %s cannot return non-escaping borrow type '%s'", ty, ctxDesc, rType), sp)
			}
			for _, pt := range pTypes {
				if c.isSpanInHeapContainer(pt, spanTypeMemo) {
					emitEscape(fmt.Sprintf("callable type '%s' in %s cannot embed non-escaping borrow inside parameter container '%s'", ty, ctxDesc, pt), sp)
				}
				checkTypeForEscapingFnSig(pt, ctxDesc, sp, visiting)
			}
			checkTypeForEscapingFnSig(rType, ctxDesc, sp, visiting)
			return
		}
		for _, w := range types.SingleArgContainers {
			if el, ok := types.ParseGenericArg(ty, w); ok {
				checkTypeForEscapingFnSig(el, ctxDesc, sp, visiting)
				return
			}
		}
		for _, w := range types.TwoArgContainers {
			if k, v, ok := types.ParseTwoGenericArgs(ty, w); ok {
				checkTypeForEscapingFnSig(k, ctxDesc, sp, visiting)
				checkTypeForEscapingFnSig(v, ctxDesc, sp, visiting)
				return
			}
		}
		if td := c.typeByID[ty]; td != nil && !prelude.IsPath(td.ModulePath) {
			for _, f := range td.Fields {
				checkTypeForEscapingFnSig(f.Type, ctxDesc, sp, visiting)
			}
			for _, m := range td.Methods {
				mp, mr := c.host.ResolveMethodSlotSig(m)
				if hasSpanType(mr) {
					emitEscape(fmt.Sprintf("method '%s.%s' in %s cannot return non-escaping borrow type '%s'", td.Name, m.Name, ctxDesc, mr), sp)
				}
				for _, pt := range mp {
					checkTypeForEscapingFnSig(pt, ctxDesc, sp, visiting)
				}
				checkTypeForEscapingFnSig(mr, ctxDesc, sp, visiting)
			}
		}
	}

	// 1. Static type-level non-escape checks: persistent object/class/value/component/struct fields, methods, globals & externs.
	for _, td := range c.host.Types() {
		if td == nil || strings.HasPrefix(td.ID, "ro:") || prelude.IsPath(td.ModulePath) {
			continue
		}
		if td.Kind == "struct_lit" && td.Span.File == "" {
			continue
		}
		for _, f := range td.Fields {
			sp := f.Span
			if sp.File == "" {
				sp = td.Span
			}
			if hasSpanType(f.Type) {
				emitEscape(fmt.Sprintf("non-escaping borrow type '%s' cannot be stored in field '%s.%s'", f.Type, td.Name, f.Name), sp)
			}
			checkTypeForEscapingFnSig(f.Type, fmt.Sprintf("field '%s.%s'", td.Name, f.Name), sp, map[string]bool{})
		}
		for _, m := range td.Methods {
			if m.FunctionID != "" {
				if mfn := c.fnByID[m.FunctionID]; mfn != nil && (prelude.IsPath(mfn.Span.File) || prelude.IsPath(mfn.ModulePath)) {
					continue
				}
			}
			mp, mr := c.host.ResolveMethodSlotSig(m)
			if hasSpanType(mr) {
				emitEscape(fmt.Sprintf("method '%s.%s' cannot return non-escaping borrow type '%s'", td.Name, m.Name, mr), td.Span)
			}
			checkTypeForEscapingFnSig(mr, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			for _, pt := range mp {
				if c.isSpanInHeapContainer(pt, spanTypeMemo) {
					emitEscape(fmt.Sprintf("method '%s.%s' parameter cannot embed non-escaping borrow inside container '%s'", td.Name, m.Name, pt), td.Span)
				}
				checkTypeForEscapingFnSig(pt, fmt.Sprintf("method '%s.%s'", td.Name, m.Name), td.Span, map[string]bool{})
			}
		}
	}
	for _, g := range c.host.Globals() {
		if g == nil || prelude.IsPath(g.Span.File) {
			continue
		}
		if hasSpanType(g.Type) {
			emitEscape(fmt.Sprintf("non-escaping borrow type '%s' cannot be stored in global '%s'", g.Type, g.Name), g.Span)
		}
		checkTypeForEscapingFnSig(g.Type, fmt.Sprintf("global '%s'", g.Name), g.Span, map[string]bool{})
	}
	// Check ambient/extern functions registered in fnByID (not only lowered c.host.Functions()).
	inLoweredFns := make(map[string]bool, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf != nil {
			inLoweredFns[hf.ID] = true
		}
	}
	var extraFnIDs []string
	for id, hf := range c.fnByID {
		if hf == nil || inLoweredFns[id] || prelude.IsPath(hf.Span.File) || prelude.IsPath(hf.ModulePath) {
			continue
		}
		extraFnIDs = append(extraFnIDs, id)
	}
	sort.Strings(extraFnIDs)
	for _, id := range extraFnIDs {
		hf := c.fnByID[id]
		if hasSpanType(hf.ReturnType) {
			emitEscape(fmt.Sprintf("function '%s' cannot return non-escaping borrow type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkTypeForEscapingFnSig(hf.ReturnType, fmt.Sprintf("function '%s'", hf.Name), hf.Span, map[string]bool{})
		for _, p := range hf.Params {
			if c.isSpanInHeapContainer(p.Type, spanTypeMemo) {
				emitEscape(fmt.Sprintf("parameter '%s' of '%s' cannot embed non-escaping borrow inside container '%s'", p.Name, hf.Name, p.Type), hf.Span)
			}
			checkTypeForEscapingFnSig(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), hf.Span, map[string]bool{})
		}
	}
	// Check ambient `declare function` declarations in c.ambientFuncDecls (whether called or uncalled).
	type ambBorrowEntry struct {
		key  string
		decl *ast.Node
	}
	var ambEntries []ambBorrowEntry
	for _, ambDecl := range c.ambientFuncDecls {
		if ambDecl == nil {
			continue
		}
		asf := ast.GetSourceFileOfNode(ambDecl)
		if asf == nil || prelude.IsPath(asf.FileName()) {
			continue
		}
		ambEntries = append(ambEntries, ambBorrowEntry{
			key:  fmt.Sprintf("%s:%d", asf.FileName(), ambDecl.Pos()),
			decl: ambDecl,
		})
	}
	sort.Slice(ambEntries, func(i, j int) bool { return ambEntries[i].key < ambEntries[j].key })
	for _, ent := range ambEntries {
		sigT, ambName, _ := c.host.AmbientFuncSignature(ent.decl)
		asf := ast.GetSourceFileOfNode(ent.decl)
		checkTypeForEscapingFnSig(sigT, fmt.Sprintf("ambient function '%s'", ambName), schema.NodeSpan(asf, ent.decl), map[string]bool{})
	}

	// Compute transitive closure captures across nested closure literals (handling multi-hop capture skipping).
	transitiveCaptures := c.computeTransitiveClosureCaptures()

	// 2. Compute interprocedural borrow & escape summaries across all HIR functions (monotone fixed point).
	summaries := make(map[string]*fnBorrowSummary, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		summaries[hf.ID] = &fnBorrowSummary{
			structMutatesParam:       map[int]bool{},
			mutBorrowsParam:          map[int]bool{},
			readBorrowsParam:         map[int]bool{},
			elemAccessParam:          map[int]bool{},
			structMutatesCapture:     map[string]bool{},
			mutBorrowsCapture:        map[string]bool{},
			readBorrowsCapture:       map[string]bool{},
			elemAccessCapture:        map[string]bool{},
			structMutatesGlobal:      map[string]bool{},
			mutBorrowsGlobal:         map[string]bool{},
			readBorrowsGlobal:        map[string]bool{},
			elemAccessGlobal:         map[string]bool{},
			mutBorrowsHeapKeys:       map[string]bool{},
			readBorrowsHeapKeys:      map[string]bool{},
			storesParam:              map[int]bool{},
			escapesCapture:           map[string]bool{},
			usesSpanCapture:          map[string]bool{},
			writesSpanCapture:        map[string]bool{},
			assignsSpanCapture:       map[string]map[string]bool{},
			assignsSpanCaptureMut:    map[string]bool{},
			callsParam:               map[int]bool{},
			callsCapture:             map[string]bool{},
			callsParamArgParams:      map[int]map[int]map[int]bool{},
			callsParamHasNonParamArg: map[int]map[int]bool{},
		}
	}
	c.computeInterproceduralBorrowSummaries(summaries, transitiveCaptures)

	// 3. Per-function non-escape + real-last-use-point active-borrow stability & exclusive mutSpan verification.
	// Process functions in topological parent-before-child order so multi-level inline sync-HOF closures
	// inherit exact ancestor capture owners (ADR-0020 precision).
	syncParentCtx := map[string]*syncClosureParentCtx{}
	fnDepth := func(hf *schema.Function) int {
		d := 0
		cur := hf
		seen := map[string]bool{}
		for cur != nil && cur.ParentFnID != "" && !seen[cur.ParentFnID] {
			seen[cur.ParentFnID] = true
			d++
			cur = c.fnByID[cur.ParentFnID]
		}
		if d == 0 && hf != nil && hf.Kind == "closure" {
			return 1
		}
		return d
	}
	orderedFns := make([]*schema.Function, 0, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf != nil {
			orderedFns = append(orderedFns, hf)
		}
	}
	sort.SliceStable(orderedFns, func(i, j int) bool {
		return fnDepth(orderedFns[i]) < fnDepth(orderedFns[j])
	})

	for _, hf := range orderedFns {
		if hf == nil || prelude.IsPath(hf.Span.File) || prelude.IsPath(hf.ModulePath) {
			continue
		}
		retEscapes := hasSpanType(hf.ReturnType)
		if retEscapes {
			emitEscape(fmt.Sprintf("function '%s' cannot return non-escaping borrow type '%s'", hf.Name, hf.ReturnType), hf.Span)
		}
		checkTypeForEscapingFnSig(hf.ReturnType, fmt.Sprintf("function '%s'", hf.Name), hf.Span, map[string]bool{})
		for _, p := range hf.Params {
			if c.isSpanInHeapContainer(p.Type, spanTypeMemo) {
				emitEscape(fmt.Sprintf("parameter '%s' of '%s' cannot embed non-escaping borrow inside container '%s'", p.Name, hf.Name, p.Type), hf.Span)
			}
			checkTypeForEscapingFnSig(p.Type, fmt.Sprintf("parameter '%s' of '%s'", p.Name, hf.Name), hf.Span, map[string]bool{})
		}
		var checkBodyFnSigTypes func(stmts []schema.Stmt)
		checkBodyFnSigTypes = func(stmts []schema.Stmt) {
			for _, st := range stmts {
				if st.Kind == "var" && st.Type != "" {
					checkTypeForEscapingFnSig(st.Type, fmt.Sprintf("local '%s' in '%s'", st.Name, hf.Name), st.Span, map[string]bool{})
				}
				if st.Init != nil {
					checkBodyFnSigTypes([]schema.Stmt{*st.Init})
				}
				checkBodyFnSigTypes(st.Then)
				checkBodyFnSigTypes(st.Else)
				checkBodyFnSigTypes(st.Body)
				for _, sc := range st.Cases {
					checkBodyFnSigTypes(sc.Body)
				}
				checkBodyFnSigTypes(st.CatchBody)
				checkBodyFnSigTypes(st.Finally)
			}
		}
		checkBodyFnSigTypes(hf.Body)

		// Resolve lexical variable keys so shadowed inner declarations never collapse outer bindings.
		lex := resolveHirLexicalKeys(hf, transitiveCaptures)

		// Track local variables carrying a span (including spans widened to `unknown` or wrapped in composites).
		spanTaintedLocals := map[string]bool{}
		for _, p := range hf.Params {
			if hasSpanType(p.Type) {
				spanTaintedLocals[p.Name] = true
			}
		}
		for _, capVar := range transitiveCaptures[hf.ID] {
			if hasSpanType(capVar.Type) {
				spanTaintedLocals[capVar.Name] = true
			}
		}
		var exprCarriesSpan func(e *schema.Expr) bool
		exprCarriesSpan = func(e *schema.Expr) bool {
			if e == nil {
				return false
			}
			if e.Kind == "read_span" || e.Kind == "mut_span" || (e.Kind == "string_view" && types.SpanTypeHasAny(e.Type)) || hasSpanType(e.Type) {
				return true
			}
			switch e.Kind {
			case "local", "env_var":
				return spanTaintedLocals[lex.varKeyOfExpr(e)]
			case "cast", "non_null", "spread":
				return exprCarriesSpan(e.Left)
			case "ternary":
				return exprCarriesSpan(e.Then) || exprCarriesSpan(e.Else)
			case "nullish":
				return exprCarriesSpan(e.Left) || exprCarriesSpan(e.Right)
			case "binary":
				if e.Op == "||" || e.Op == "&&" {
					return exprCarriesSpan(e.Left) || exprCarriesSpan(e.Right)
				}
			case "seq":
				if len(e.Args) > 0 {
					return exprCarriesSpan(e.Args[len(e.Args)-1])
				}
			case "assign":
				return exprCarriesSpan(e.Right)
			case "array_lit", "tuple_lit":
				for _, a := range e.Args {
					if exprCarriesSpan(a) {
						return true
					}
				}
			case "object_lit":
				for _, p := range e.Props {
					if exprCarriesSpan(p.Value) {
						return true
					}
				}
			}
			return false
		}
		for {
			changed := false
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" && (hasSpanType(st.Type) || exprCarriesSpan(st.Expr)) {
					k := lex.varKeyOfStmt(st)
					if !spanTaintedLocals[k] {
						spanTaintedLocals[k] = true
						changed = true
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && exprCarriesSpan(e.Right) {
					k := lex.varKeyOfExpr(e.Left)
					if !spanTaintedLocals[k] {
						spanTaintedLocals[k] = true
						changed = true
					}
				}
			})
			if !changed {
				break
			}
		}

		// Collect closures proven to be synchronously invoked (non-escaping).
		syncClosures := map[*schema.Expr]bool{}
		syncClosureIDs := map[string]bool{}
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e == nil {
				return
			}
			markSync := func(cl *schema.Expr) {
				if cl != nil && cl.Kind == "closure" {
					syncClosures[cl] = true
					syncClosureIDs[cl.Target] = true
				}
			}
			switch e.Kind {
			case "arr_op":
				if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 {
					markSync(e.Args[0])
				}
			case "map_op", "set_op":
				if e.Op == "forEach" && len(e.Args) > 0 {
					markSync(e.Args[0])
				}
			case "call_indirect", "opt_call":
				markSync(e.Receiver)
			case "call":
				if sum := summaries[e.Target]; sum != nil && !strings.HasPrefix(e.Target, "extern:") {
					for i, a := range e.Args {
						if a != nil && a.Kind == "closure" && !sum.storesParam[i] {
							markSync(a)
						}
					}
				}
			case "method_call", "super_method", "new", "super_ctor":
				targets, hasUnk := c.resolveCallTargets(e)
				if !hasUnk && len(targets) > 0 {
					for i, a := range e.Args {
						if a == nil || a.Kind != "closure" {
							continue
						}
						stores := false
						for _, tid := range targets {
							pOff := c.calleeParamOffset(tid, 1)
							if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[i+pOff] {
								stores = true
								break
							}
						}
						if !stores {
							markSync(a)
						}
					}
				}
			}
		})

		// Check statement/expression-level span escapes inside `hf`.
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			switch st.Kind {
			case "return":
				if !retEscapes && exprCarriesSpan(st.Expr) {
					emitEscape(fmt.Sprintf("cannot return non-escaping borrow from '%s'", hf.Name), st.Span)
				}
			case "throw":
				if exprCarriesSpan(st.Expr) {
					emitEscape("cannot throw non-escaping borrow value", st.Span)
				}
			case "var":
				if c.isSpanInHeapContainer(st.Type, spanTypeMemo) {
					emitEscape(fmt.Sprintf("local '%s' cannot store non-escaping borrow inside composite/container type '%s'", st.Name, st.Type), st.Span)
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "assign":
				if e.Left != nil && e.Left.Kind == "global" && exprCarriesSpan(e.Right) {
					emitEscape(fmt.Sprintf("cannot store non-escaping borrow into global '%s'", e.Left.Target), e.Span)
				}
			case "cast":
				if exprCarriesSpan(e.Left) && !hasSpanType(e.Type) {
					emitEscape(fmt.Sprintf("cannot cast non-escaping borrow to non-span type '%s'", e.Type), e.Span)
				}
			case "prop_set", "elem_set":
				if rhs := schema.AssignRHS(e); exprCarriesSpan(rhs) {
					emitEscape("cannot store non-escaping borrow into heap object or container", e.Span)
				}
			case "arr_op":
				if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape(fmt.Sprintf("cannot store non-escaping borrow into array via '%s'", e.Op), e.Span)
						}
					}
				}
			case "map_op":
				if e.Op == "set" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot store non-escaping borrow into Map", e.Span)
						}
					}
				}
			case "set_op":
				if e.Op == "add" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot store non-escaping borrow into Set", e.Span)
						}
					}
				}
			case "array_lit", "tuple_lit", "object_lit":
				if c.isSpanInHeapContainer(e.Type, spanTypeMemo) {
					emitEscape(fmt.Sprintf("cannot embed non-escaping borrow inside composite literal '%s'", e.Type), e.Span)
				} else if e.Kind == "array_lit" || e.Kind == "tuple_lit" {
					for _, a := range e.Args {
						if exprCarriesSpan(a) {
							emitEscape("cannot embed non-escaping borrow inside array or tuple literal", e.Span)
							break
						}
					}
				} else if e.Kind == "object_lit" {
					for _, p := range e.Props {
						if exprCarriesSpan(p.Value) {
							emitEscape("cannot embed non-escaping borrow inside object literal", e.Span)
							break
						}
					}
				}
			case "closure":
				if !syncClosures[e] {
					clScope := lex.closureScopeKeys[e.Target]
					for _, capVar := range transitiveCaptures[e.Target] {
						k := capVar.Name
						if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
							k = mapped
						}
						if hasSpanType(capVar.Type) || spanTaintedLocals[k] {
							emitEscape(fmt.Sprintf("escaping closure cannot capture non-escaping borrow '%s' (%s)", capVar.Name, capVar.Type), e.Span)
						}
					}
				}
			}
		})

		// Run intraprocedural points-to + backward last-use-point liveness + active-borrow conflict check.
		c.checkFunctionActiveBorrows(hf, summaries, transitiveCaptures, lex, syncClosureIDs, syncParentCtx, emitConflict, emitEscape)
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

func (c *Checker) computeTransitiveClosureCaptures() map[string][]schema.Capture {
	// Record exact lexically in-scope local declarations at each closure expression site
	// (pre-registering all block-scoped bindings per lexical block so hoisted functions and
	// forward closures match JS/TS block scoping while sibling blocks never suppress outer captures).
	type closureSite struct {
		target  string
		inScope map[string]bool
	}
	closureSites := make(map[string][]closureSite, len(c.host.Functions()))
	capMap := make(map[string]map[string]schema.Capture, len(c.host.Functions()))
	for _, hf := range c.host.Functions() {
		if hf == nil {
			continue
		}
		cm := map[string]schema.Capture{}
		for _, cv := range hf.Captures {
			cm[cv.Name] = cv
		}
		capMap[hf.ID] = cm

		rootScope := map[string]bool{}
		for _, p := range hf.Params {
			if p.Name != "" {
				rootScope[p.Name] = true
			}
		}
		cloneScope := func(s map[string]bool) map[string]bool {
			cp := make(map[string]bool, len(s))
			for k, v := range s {
				cp[k] = v
			}
			return cp
		}
		predeclareScope := func(stmts []schema.Stmt, sc map[string]bool) {
			for i := range stmts {
				if stmts[i].Kind == "var" && stmts[i].Name != "" {
					sc[stmts[i].Name] = true
				}
			}
		}
		var sites []closureSite
		scanExpr := func(e *schema.Expr, sc map[string]bool) {
			schema.WalkExpr(e, func(sub *schema.Expr) {
				if sub.Kind == "closure" && sub.Target != "" {
					sites = append(sites, closureSite{target: sub.Target, inScope: cloneScope(sc)})
				}
			})
		}
		var scanStmts func(stmts []schema.Stmt, sc map[string]bool)
		var scanStmt func(st *schema.Stmt, sc map[string]bool)
		scanStmts = func(stmts []schema.Stmt, sc map[string]bool) {
			predeclareScope(stmts, sc)
			for i := range stmts {
				scanStmt(&stmts[i], sc)
			}
		}
		scanStmt = func(st *schema.Stmt, sc map[string]bool) {
			if st == nil {
				return
			}
			switch st.Kind {
			case "var":
				if st.Name != "" {
					sc[st.Name] = true
				}
				scanExpr(st.Expr, sc)
			case "expr", "return", "throw":
				scanExpr(st.Expr, sc)
			case "block", "labeled":
				scanStmts(st.Body, cloneScope(sc))
			case "if":
				scanExpr(st.Cond, sc)
				scanStmts(st.Then, cloneScope(sc))
				scanStmts(st.Else, cloneScope(sc))
			case "while":
				scanExpr(st.Cond, sc)
				scanStmts(st.Body, cloneScope(sc))
			case "do_while":
				scanStmts(st.Body, cloneScope(sc))
				scanExpr(st.Cond, sc)
			case "for":
				loopSc := cloneScope(sc)
				if st.Init != nil {
					if st.Init.Kind == "block" {
						scanStmts(st.Init.Body, loopSc)
					} else {
						if st.Init.Kind == "var" && st.Init.Name != "" {
							loopSc[st.Init.Name] = true
						}
						scanStmt(st.Init, loopSc)
					}
				}
				scanExpr(st.Cond, loopSc)
				scanExpr(st.Update, loopSc)
				scanStmts(st.Body, cloneScope(loopSc))
			case "for_of", "ecs_for_query":
				scanExpr(st.Expr, sc)
				loopSc := cloneScope(sc)
				if st.Name != "" {
					loopSc[st.Name] = true
				}
				for _, iv := range st.IterVars {
					if iv != "" {
						loopSc[iv] = true
					}
				}
				scanStmts(st.Body, cloneScope(loopSc))
			case "switch":
				scanExpr(st.Expr, sc)
				swSc := cloneScope(sc)
				for i := range st.Cases {
					predeclareScope(st.Cases[i].Body, swSc)
				}
				for i := range st.Cases {
					scanExpr(st.Cases[i].Test, swSc)
					for j := range st.Cases[i].Body {
						scanStmt(&st.Cases[i].Body[j], swSc)
					}
				}
			case "try":
				scanStmts(st.Body, cloneScope(sc))
				if st.HasCatch {
					catchSc := cloneScope(sc)
					if st.CatchVar != "" {
						catchSc[st.CatchVar] = true
					}
					scanStmts(st.CatchBody, cloneScope(catchSc))
				}
				scanStmts(st.Finally, cloneScope(sc))
			}
		}
		scanStmts(hf.Body, rootScope)
		closureSites[hf.ID] = sites
	}
	for {
		changed := false
		for _, hf := range c.host.Functions() {
			if hf == nil {
				continue
			}
			cm := capMap[hf.ID]
			for _, site := range closureSites[hf.ID] {
				for name, cv := range capMap[site.target] {
					if !site.inScope[name] {
						if _, exists := cm[name]; !exists {
							cm[name] = cv
							changed = true
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	out := make(map[string][]schema.Capture, len(c.host.Functions()))
	for id, cm := range capMap {
		names := make([]string, 0, len(cm))
		for n := range cm {
			names = append(names, n)
		}
		sort.Strings(names)
		list := make([]schema.Capture, 0, len(names))
		for _, n := range names {
			list = append(list, cm[n])
		}
		out[id] = list
	}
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

func (c *Checker) computeInterproceduralBorrowSummaries(summaries map[string]*fnBorrowSummary, transitiveCaptures map[string][]schema.Capture) {
	fnLex := make(map[string]*hirLexicalMap, len(c.host.Functions()))
	fnParamAliases := make(map[string]map[string]map[int]bool, len(c.host.Functions()))
	fnGlobalAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnCaptureAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnEscapedCapAliases := make(map[string]map[string]map[string]bool, len(c.host.Functions()))
	fnHeapAliases := make(map[string]map[string]bool, len(c.host.Functions()))
	fnLocalTypes := make(map[string]map[string]string, len(c.host.Functions()))
	fnTargetResolvers := make(map[string]func(e *schema.Expr) ([]string, bool), len(c.host.Functions()))
	fnNonParamUnkChecks := make(map[string]func(e *schema.Expr) bool, len(c.host.Functions()))

	for _, hf := range c.host.Functions() {
		lex := resolveHirLexicalKeys(hf, transitiveCaptures)
		fnLex[hf.ID] = lex

		_, resolver, nonParamCheck := c.collectFnValueTargets(hf, lex)
		fnTargetResolvers[hf.ID] = resolver
		fnNonParamUnkChecks[hf.ID] = nonParamCheck

		pa := map[string]map[int]bool{}
		ga := map[string]map[string]bool{}
		ca := map[string]map[string]bool{}
		eca := map[string]map[string]bool{}
		ha := map[string]bool{}
		lt := map[string]string{}
		for i, p := range hf.Params {
			pa[p.Name] = map[int]bool{i: true}
			if p.Type != "" {
				lt[p.Name] = p.Type
			}
		}
		for _, cv := range transitiveCaptures[hf.ID] {
			if lt[cv.Name] == "" && cv.Type != "" {
				lt[cv.Name] = cv.Type
			}
		}
		for {
			changed := false
			bindAlias := func(key string, rhs *schema.Expr) {
				if ps := extractExprParams(rhs, pa, lex); len(ps) > 0 {
					if pa[key] == nil {
						pa[key] = map[int]bool{}
					}
					for idx := range ps {
						if !pa[key][idx] {
							pa[key][idx] = true
							changed = true
						}
					}
				}
				if gs := extractExprGlobals(rhs, ga, lex); len(gs) > 0 {
					if ga[key] == nil {
						ga[key] = map[string]bool{}
					}
					if mergeOwnerSets(ga[key], gs) {
						changed = true
					}
				}
				if cs := extractExprCaps(rhs, ca, lex); len(cs) > 0 {
					if ca[key] == nil {
						ca[key] = map[string]bool{}
					}
					if mergeOwnerSets(ca[key], cs) {
						changed = true
					}
				}
				if ecs := extractExprEscapedCaps(rhs, ca, eca, transitiveCaptures, lex); len(ecs) > 0 {
					if eca[key] == nil {
						eca[key] = map[string]bool{}
					}
					if mergeOwnerSets(eca[key], ecs) {
						changed = true
					}
				}
				if !ha[key] && exprMayPointToHeap(rhs, ha, lex) {
					ha[key] = true
					changed = true
				}
			}
			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "var" {
					k := lex.varKeyOfStmt(st)
					if st.Type != "" {
						lt[k] = st.Type
					} else if st.Expr != nil && st.Expr.Type != "" && lt[k] == "" {
						lt[k] = st.Expr.Type
					}
					if st.Expr != nil {
						bindAlias(k, st.Expr)
					}
				} else if st.Kind == "for_of" {
					if st.Name != "" {
						k := lex.varKeyOfStmt(st)
						if st.Type != "" {
							lt[k] = st.Type
						} else if st.Expr != nil && lt[k] == "" {
							if elts := syncHofElemTypesForParam("arr_op", "forEach", st.Expr.Type, 0); len(elts) > 0 {
								lt[k] = types.CanonicalUnion(elts)
							}
						}
						if !ha[k] {
							ha[k] = true
							changed = true
						}
						if st.Expr != nil {
							bindAlias(k, st.Expr)
						}
					}
					for _, ik := range lex.iterKeys[st] {
						if !ha[ik] {
							ha[ik] = true
							changed = true
						}
						if st.Expr != nil {
							bindAlias(ik, st.Expr)
						}
					}
				}
			}, func(e *schema.Expr) {
				if e.Kind == "assign" && e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0)) && e.Right != nil {
					k := lex.varKeyOfExpr(e.Left)
					if lt[k] == "" {
						if e.Left.Type != "" {
							lt[k] = e.Left.Type
						} else if e.Right.Type != "" {
							lt[k] = e.Right.Type
						}
					}
					bindAlias(k, e.Right)
				}
			})
			if !changed {
				break
			}
		}
		fnParamAliases[hf.ID] = pa
		fnGlobalAliases[hf.ID] = ga
		fnCaptureAliases[hf.ID] = ca
		fnEscapedCapAliases[hf.ID] = eca
		fnHeapAliases[hf.ID] = ha
		fnLocalTypes[hf.ID] = lt
	}

	for {
		changed := false
		for _, hf := range c.host.Functions() {
			sum := summaries[hf.ID]
			lex := fnLex[hf.ID]
			ownKeys := lex.ownKeys
			pa := fnParamAliases[hf.ID]
			ga := fnGlobalAliases[hf.ID]
			ca := fnCaptureAliases[hf.ID]
			eca := fnEscapedCapAliases[hf.ID]
			ha := fnHeapAliases[hf.ID]
			lt := fnLocalTypes[hf.ID]
			resolveFnVal := fnTargetResolvers[hf.ID]
			hasNonParamUnk := fnNonParamUnkChecks[hf.ID]
			paramIndexByName := map[string]int{}
			for i, p := range hf.Params {
				paramIndexByName[p.Name] = i
			}
			for _, capVar := range transitiveCaptures[hf.ID] {
				if types.SpanTypeHasAny(capVar.Type) && !sum.usesSpanCapture[capVar.Name] {
					sum.usesSpanCapture[capVar.Name] = true
					changed = true
				}
			}
			exprParams := func(e *schema.Expr) map[int]bool { return extractExprParams(e, pa, lex) }
			exprGlobals := func(e *schema.Expr) map[string]bool { return extractExprGlobals(e, ga, lex) }
			exprCaps := func(e *schema.Expr) map[string]bool { return extractExprCaps(e, ca, lex) }
			markCapEscape := func(e *schema.Expr) {
				for cn := range extractExprEscapedCaps(e, ca, eca, transitiveCaptures, lex) {
					if !sum.escapesCapture[cn] {
						sum.escapesCapture[cn] = true
						changed = true
					}
				}
			}

			unwrapRecv := func(recv *schema.Expr) *schema.Expr {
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

			exprHasHeapRoot := func(e *schema.Expr) bool {
				return exprMayPointToHeap(e, ha, lex)
			}

			markElemAccess := func(recv *schema.Expr) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				if exprHasHeapRoot(recv) {
					if !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
				}
				for g := range exprGlobals(recv) {
					if !sum.elemAccessGlobal[g] {
						sum.elemAccessGlobal[g] = true
						changed = true
					}
					if !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
				}
				for cn := range exprCaps(recv) {
					if !sum.elemAccessCapture[cn] {
						sum.elemAccessCapture[cn] = true
						changed = true
					}
				}
				for idx := range exprParams(recv) {
					if !sum.elemAccessParam[idx] {
						sum.elemAccessParam[idx] = true
						changed = true
					}
				}
			}

			markStructMut := func(recv *schema.Expr) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				markElemAccess(recv)
				if exprHasHeapRoot(recv) {
					if !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
				}
				for g := range exprGlobals(recv) {
					if !sum.structMutatesGlobal[g] {
						sum.structMutatesGlobal[g] = true
						changed = true
					}
					if !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
				}
				for cn := range exprCaps(recv) {
					if !sum.structMutatesCapture[cn] {
						sum.structMutatesCapture[cn] = true
						changed = true
					}
				}
				for idx := range exprParams(recv) {
					if !sum.structMutatesParam[idx] {
						sum.structMutatesParam[idx] = true
						changed = true
					}
				}
			}

			markBorrowOp := func(recv *schema.Expr, isMut bool) {
				recv = unwrapRecv(recv)
				if recv == nil {
					return
				}
				if exprHasHeapRoot(recv) {
					hks := c.arrayElemHeapKeys(recv.Type)
					if len(hks) == 0 {
						hks = []string{"heap:any"}
					}
					if isMut {
						if addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
							changed = true
						}
					} else {
						if addHeapKeys(sum.readBorrowsHeapKeys, hks) {
							changed = true
						}
					}
				}
				for g := range exprGlobals(recv) {
					if isMut {
						if !sum.mutBorrowsGlobal[g] {
							sum.mutBorrowsGlobal[g] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsGlobal[g] {
							sum.readBorrowsGlobal[g] = true
							changed = true
						}
					}
				}
				for cn := range exprCaps(recv) {
					if isMut {
						if !sum.mutBorrowsCapture[cn] {
							sum.mutBorrowsCapture[cn] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsCapture[cn] {
							sum.readBorrowsCapture[cn] = true
							changed = true
						}
					}
				}
				for idx := range exprParams(recv) {
					if isMut {
						if !sum.mutBorrowsParam[idx] {
							sum.mutBorrowsParam[idx] = true
							changed = true
						}
					} else {
						if !sum.readBorrowsParam[idx] {
							sum.readBorrowsParam[idx] = true
							changed = true
						}
					}
				}
			}

			recordCallsParamArg := func(fnParamIdx int, cbArgIdx int, argExpr *schema.Expr) {
				if argExpr == nil {
					return
				}
				ps := exprParams(argExpr)
				if len(ps) > 0 {
					if sum.callsParamArgParams[fnParamIdx] == nil {
						sum.callsParamArgParams[fnParamIdx] = map[int]map[int]bool{}
					}
					if sum.callsParamArgParams[fnParamIdx][cbArgIdx] == nil {
						sum.callsParamArgParams[fnParamIdx][cbArgIdx] = map[int]bool{}
					}
					for pIdx := range ps {
						if !sum.callsParamArgParams[fnParamIdx][cbArgIdx][pIdx] {
							sum.callsParamArgParams[fnParamIdx][cbArgIdx][pIdx] = true
							changed = true
						}
					}
				} else {
					if sum.callsParamHasNonParamArg[fnParamIdx] == nil {
						sum.callsParamHasNonParamArg[fnParamIdx] = map[int]bool{}
					}
					if !sum.callsParamHasNonParamArg[fnParamIdx][cbArgIdx] {
						sum.callsParamHasNonParamArg[fnParamIdx][cbArgIdx] = true
						changed = true
					}
				}
			}

			propagateCaptureName := func(calleeID string, capName string, dstParam map[int]bool, dstGlobal map[string]bool, dstCap map[string]bool, setHeapStruct bool, setHeapElem bool, dstHeapBorrow map[string]bool) {
				lk := capName
				if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
					if mapped, ok := clScope[capName]; ok && mapped != "" {
						lk = mapped
					}
				}
				capHeapKeys := func() []string {
					ty := lt[lk]
					if ty == "" {
						for _, cv := range transitiveCaptures[calleeID] {
							if cv.Name == capName && cv.Type != "" {
								ty = cv.Type
								break
							}
						}
					}
					if hks := c.arrayElemHeapKeys(ty); len(hks) > 0 {
						return hks
					}
					return []string{"heap:any"}
				}
				if dstParam != nil {
					if pIdx, isP := paramIndexByName[lk]; isP {
						if !dstParam[pIdx] {
							dstParam[pIdx] = true
							changed = true
						}
					}
					for idx := range pa[lk] {
						if !dstParam[idx] {
							dstParam[idx] = true
							changed = true
						}
					}
				}
				for g := range ga[lk] {
					if dstGlobal != nil && !dstGlobal[g] {
						dstGlobal[g] = true
						changed = true
					}
					if setHeapStruct && !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
					if setHeapElem && !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
					if dstHeapBorrow != nil {
						if addHeapKeys(dstHeapBorrow, capHeapKeys()) {
							changed = true
						}
					}
				}
				if ha[lk] {
					if setHeapStruct && !sum.structMutatesHeap {
						sum.structMutatesHeap = true
						changed = true
					}
					if setHeapElem && !sum.elemAccessHeap {
						sum.elemAccessHeap = true
						changed = true
					}
					if dstHeapBorrow != nil {
						if addHeapKeys(dstHeapBorrow, capHeapKeys()) {
							changed = true
						}
					}
				}
				for cn := range ca[lk] {
					if !dstCap[cn] {
						dstCap[cn] = true
						changed = true
					}
				}
				if !ownKeys[lk] && !dstCap[capName] {
					dstCap[capName] = true
					changed = true
				}
			}

			var propagateCalleeSummary func(calleeID string, calleeSum *fnBorrowSummary, recv *schema.Expr, args []*schema.Expr, argOffset int, depth int)
			propagateCalleeSummary = func(calleeID string, calleeSum *fnBorrowSummary, recv *schema.Expr, args []*schema.Expr, argOffset int, depth int) {
				if calleeSum == nil || depth > 8 {
					return
				}
				argForParam := func(pIdx int) *schema.Expr {
					if argOffset == 1 && pIdx == 0 {
						return recv
					}
					ai := pIdx - argOffset
					if ai >= 0 && ai < len(args) {
						return args[ai]
					}
					return nil
				}
				if argOffset == 1 && recv != nil {
					if calleeSum.structMutatesParam[0] {
						markStructMut(recv)
					}
					if calleeSum.elemAccessParam[0] {
						markElemAccess(recv)
					}
					if calleeSum.mutBorrowsParam[0] {
						markBorrowOp(recv, true)
					}
					if calleeSum.readBorrowsParam[0] {
						markBorrowOp(recv, false)
					}
					if calleeSum.storesParam[0] {
						markCapEscape(recv)
						for idx := range exprParams(recv) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				for ai, a := range args {
					pIdx := ai + argOffset
					if calleeSum.structMutatesParam[pIdx] {
						markStructMut(a)
					}
					if calleeSum.elemAccessParam[pIdx] {
						markElemAccess(a)
					}
					if calleeSum.mutBorrowsParam[pIdx] {
						markBorrowOp(a, true)
					}
					if calleeSum.readBorrowsParam[pIdx] {
						markBorrowOp(a, false)
					}
					if calleeSum.storesParam[pIdx] {
						markCapEscape(a)
						for idx := range exprParams(a) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				for capName := range calleeSum.structMutatesCapture {
					propagateCaptureName(calleeID, capName, sum.structMutatesParam, sum.structMutatesGlobal, sum.structMutatesCapture, true, true, nil)
				}
				for capName := range calleeSum.elemAccessCapture {
					propagateCaptureName(calleeID, capName, sum.elemAccessParam, sum.elemAccessGlobal, sum.elemAccessCapture, false, true, nil)
				}
				for capName := range calleeSum.mutBorrowsCapture {
					propagateCaptureName(calleeID, capName, sum.mutBorrowsParam, sum.mutBorrowsGlobal, sum.mutBorrowsCapture, false, false, sum.mutBorrowsHeapKeys)
				}
				for capName := range calleeSum.readBorrowsCapture {
					propagateCaptureName(calleeID, capName, sum.readBorrowsParam, sum.readBorrowsGlobal, sum.readBorrowsCapture, false, false, sum.readBorrowsHeapKeys)
				}
				for capName := range calleeSum.escapesCapture {
					propagateCaptureName(calleeID, capName, sum.storesParam, nil, sum.escapesCapture, false, false, nil)
				}
				for capName := range calleeSum.usesSpanCapture {
					propagateCaptureName(calleeID, capName, nil, nil, sum.usesSpanCapture, false, false, nil)
				}
				for capName := range calleeSum.writesSpanCapture {
					propagateCaptureName(calleeID, capName, nil, nil, sum.writesSpanCapture, false, false, nil)
				}
				for spanCap, srcs := range calleeSum.assignsSpanCapture {
					sk := spanCap
					if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
						if mapped, ok := clScope[spanCap]; ok && mapped != "" {
							sk = mapped
						}
					}
					if !ownKeys[sk] {
						if sum.assignsSpanCapture[spanCap] == nil {
							sum.assignsSpanCapture[spanCap] = map[string]bool{}
						}
						for src := range srcs {
							if !sum.assignsSpanCapture[spanCap][src] {
								sum.assignsSpanCapture[spanCap][src] = true
								changed = true
							}
						}
					}
				}
				for spanCap := range calleeSum.assignsSpanCaptureMut {
					sk := spanCap
					if clScope := lex.closureScopeKeys[calleeID]; clScope != nil {
						if mapped, ok := clScope[spanCap]; ok && mapped != "" {
							sk = mapped
						}
					}
					if !ownKeys[sk] && !sum.assignsSpanCaptureMut[spanCap] {
						sum.assignsSpanCaptureMut[spanCap] = true
						changed = true
					}
				}
				for capName := range calleeSum.callsCapture {
					propagateCaptureName(calleeID, capName, sum.callsParam, nil, sum.callsCapture, false, false, nil)
				}
				for g := range calleeSum.structMutatesGlobal {
					if !sum.structMutatesGlobal[g] {
						sum.structMutatesGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.elemAccessGlobal {
					if !sum.elemAccessGlobal[g] {
						sum.elemAccessGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.mutBorrowsGlobal {
					if !sum.mutBorrowsGlobal[g] {
						sum.mutBorrowsGlobal[g] = true
						changed = true
					}
				}
				for g := range calleeSum.readBorrowsGlobal {
					if !sum.readBorrowsGlobal[g] {
						sum.readBorrowsGlobal[g] = true
						changed = true
					}
				}
				if mergeOwnerSets(sum.mutBorrowsHeapKeys, calleeSum.mutBorrowsHeapKeys) {
					changed = true
				}
				if mergeOwnerSets(sum.readBorrowsHeapKeys, calleeSum.readBorrowsHeapKeys) {
					changed = true
				}
				if calleeSum.structMutatesHeap && !sum.structMutatesHeap {
					sum.structMutatesHeap = true
					changed = true
				}
				if calleeSum.elemAccessHeap && !sum.elemAccessHeap {
					sum.elemAccessHeap = true
					changed = true
				}
				// Propagate callbacks invoked synchronously via calleeSum.callsParam!
				for pIdx := range calleeSum.callsParam {
					cbArg := argForParam(pIdx)
					if cbArg == nil {
						continue
					}
					cbTargets, cbUnk := resolveFnVal(cbArg)
					cbArgParams := calleeSum.callsParamArgParams[pIdx]
					cbHasNonParam := calleeSum.callsParamHasNonParamArg[pIdx]
					for _, cbTid := range cbTargets {
						cbSum := summaries[cbTid]
						if cbSum == nil {
							continue
						}
						propagateCalleeSummary(cbTid, cbSum, nil, nil, 0, depth+1)
						for cbArgIdx, callerParamSet := range cbArgParams {
							for outerPIdx := range callerParamSet {
								actualArg := argForParam(outerPIdx)
								if actualArg == nil {
									continue
								}
								if cbSum.structMutatesParam[cbArgIdx] {
									markStructMut(actualArg)
								}
								if cbSum.elemAccessParam[cbArgIdx] {
									markElemAccess(actualArg)
								}
								if cbSum.mutBorrowsParam[cbArgIdx] {
									markBorrowOp(actualArg, true)
								}
								if cbSum.readBorrowsParam[cbArgIdx] {
									markBorrowOp(actualArg, false)
								}
							}
						}
						cbFn := c.fnByID[cbTid]
						for cbArgIdx := range cbHasNonParam {
							if cbSum.structMutatesParam[cbArgIdx] && !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if cbSum.elemAccessParam[cbArgIdx] && !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							if cbSum.mutBorrowsParam[cbArgIdx] || cbSum.readBorrowsParam[cbArgIdx] {
								var hks []string
								if cbFn != nil && cbArgIdx >= 0 && cbArgIdx < len(cbFn.Params) {
									hks = c.arrayElemHeapKeys(cbFn.Params[cbArgIdx].Type)
								}
								if len(hks) == 0 {
									hks = []string{"heap:any"}
								}
								if cbSum.mutBorrowsParam[cbArgIdx] && addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
									changed = true
								}
								if cbSum.readBorrowsParam[cbArgIdx] && addHeapKeys(sum.readBorrowsHeapKeys, hks) {
									changed = true
								}
							}
						}
					}
					if cbUnk {
						if ps := exprParams(cbArg); len(ps) > 0 {
							for outerFnIdx := range ps {
								if !sum.callsParam[outerFnIdx] {
									sum.callsParam[outerFnIdx] = true
									changed = true
								}
								for cbArgIdx, callerParamSet := range cbArgParams {
									for outerPIdx := range callerParamSet {
										recordCallsParamArg(outerFnIdx, cbArgIdx, argForParam(outerPIdx))
									}
								}
								for cbArgIdx := range cbHasNonParam {
									if sum.callsParamHasNonParamArg[outerFnIdx] == nil {
										sum.callsParamHasNonParamArg[outerFnIdx] = map[int]bool{}
									}
									if !sum.callsParamHasNonParamArg[outerFnIdx][cbArgIdx] {
										sum.callsParamHasNonParamArg[outerFnIdx][cbArgIdx] = true
										changed = true
									}
								}
							}
						}
						for cn := range exprCaps(cbArg) {
							if !sum.callsCapture[cn] {
								sum.callsCapture[cn] = true
								changed = true
							}
						}
						if hasNonParamUnk(cbArg) {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							for _, callerParamSet := range cbArgParams {
								for outerPIdx := range callerParamSet {
									if actualArg := argForParam(outerPIdx); actualArg != nil {
										if hasAnyArrayLikeArm(actualArg.Type) || types.RemoveNullishUnion(actualArg.Type) == "unknown" {
											markStructMut(actualArg)
										}
									}
								}
							}
						}
					}
				}
			}

			propagateSyncHof := func(e *schema.Expr) {
				if e == nil || len(e.Args) == 0 || e.Args[0] == nil {
					return
				}
				elemParams, selfParam := syncHofCallbackShape(e.Kind, e.Op)
				if len(elemParams) == 0 && selfParam < 0 {
					return
				}
				cbExpr := e.Args[0]
				recv := unwrapBorrowRecv(e.Receiver)
				isLitArr := e.Kind == "arr_op" && recv != nil && (recv.Kind == "array_lit" || recv.Kind == "tuple_lit")
				recvType := ""
				if e.Receiver != nil {
					recvType = e.Receiver.Type
				}
				applyCbParamToExpr := func(cbSum *fnBorrowSummary, pIdx int, actual *schema.Expr) {
					if cbSum == nil || actual == nil {
						return
					}
					if cbSum.structMutatesParam[pIdx] {
						markStructMut(actual)
					}
					if cbSum.elemAccessParam[pIdx] {
						markElemAccess(actual)
					}
					if cbSum.mutBorrowsParam[pIdx] {
						markBorrowOp(actual, true)
					}
					if cbSum.readBorrowsParam[pIdx] {
						markBorrowOp(actual, false)
					}
					if cbSum.storesParam[pIdx] {
						markCapEscape(actual)
						for idx := range exprParams(actual) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				}
				targets, hasUnk := resolveFnVal(cbExpr)
				for _, tid := range targets {
					cbSum := summaries[tid]
					propagateCalleeSummary(tid, cbSum, nil, nil, 0, 0)
					if cbSum == nil {
						continue
					}
					if isLitArr {
						for _, pIdx := range elemParams {
							for _, elArg := range recv.Args {
								applyCbParamToExpr(cbSum, pIdx, elArg)
							}
						}
					} else {
						cbFn := c.fnByID[tid]
						for _, pIdx := range elemParams {
							if cbSum.structMutatesParam[pIdx] {
								if !sum.structMutatesHeap {
									sum.structMutatesHeap = true
									changed = true
								}
								if !sum.elemAccessHeap {
									sum.elemAccessHeap = true
									changed = true
								}
							}
							if cbSum.elemAccessParam[pIdx] && !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
							if cbSum.mutBorrowsParam[pIdx] || cbSum.readBorrowsParam[pIdx] {
								var hks []string
								for _, elT := range syncHofElemTypesForParam(e.Kind, e.Op, recvType, pIdx) {
									hks = append(hks, c.arrayElemHeapKeys(elT)...)
								}
								if len(hks) == 0 && cbFn != nil && pIdx >= 0 && pIdx < len(cbFn.Params) {
									hks = c.arrayElemHeapKeys(cbFn.Params[pIdx].Type)
								}
								if len(hks) == 0 {
									hks = []string{"heap:any"}
								}
								if cbSum.mutBorrowsParam[pIdx] && addHeapKeys(sum.mutBorrowsHeapKeys, hks) {
									changed = true
								}
								if cbSum.readBorrowsParam[pIdx] && addHeapKeys(sum.readBorrowsHeapKeys, hks) {
									changed = true
								}
							}
						}
					}
					if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
						applyCbParamToExpr(cbSum, 0, e.Args[1])
					}
					if selfParam >= 0 && e.Receiver != nil {
						applyCbParamToExpr(cbSum, selfParam, e.Receiver)
					}
				}
				if hasUnk {
					for idx := range exprParams(cbExpr) {
						if !sum.callsParam[idx] {
							sum.callsParam[idx] = true
							changed = true
						}
						if isLitArr {
							for _, pIdx := range elemParams {
								for _, elArg := range recv.Args {
									recordCallsParamArg(idx, pIdx, elArg)
								}
							}
						} else {
							for _, pIdx := range elemParams {
								if sum.callsParamHasNonParamArg[idx] == nil {
									sum.callsParamHasNonParamArg[idx] = map[int]bool{}
								}
								if !sum.callsParamHasNonParamArg[idx][pIdx] {
									sum.callsParamHasNonParamArg[idx][pIdx] = true
									changed = true
								}
							}
						}
						if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
							recordCallsParamArg(idx, 0, e.Args[1])
						}
						if selfParam >= 0 && e.Receiver != nil {
							recordCallsParamArg(idx, selfParam, e.Receiver)
						}
					}
					for cn := range exprCaps(cbExpr) {
						if !sum.callsCapture[cn] {
							sum.callsCapture[cn] = true
							changed = true
						}
					}
					if hasNonParamUnk(cbExpr) {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if isLitArr {
							for _, elArg := range recv.Args {
								if elArg != nil && (hasAnyArrayLikeArm(elArg.Type) || types.RemoveNullishUnion(elArg.Type) == "unknown") {
									markStructMut(elArg)
								}
							}
						}
						if selfParam >= 0 && e.Receiver != nil {
							markStructMut(e.Receiver)
						}
					}
				}
			}

			schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
				if st.Kind == "return" || st.Kind == "throw" {
					markCapEscape(st.Expr)
					for idx := range exprParams(st.Expr) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				} else if st.Kind == "for_of" && st.Expr != nil {
					if hasAnyArrayLikeArm(st.Expr.Type) {
						markElemAccess(st.Expr)
					}
				}
			}, func(e *schema.Expr) {
				switch e.Kind {
				case "arr_op":
					if isStructuralArrayMutOp(e.Op) {
						markStructMut(e.Receiver)
					} else if e.Op != "length" {
						markElemAccess(e.Receiver)
					}
					if e.Op == "concat" {
						for _, a := range e.Args {
							if a != nil && (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") {
								markElemAccess(a)
							}
						}
					}
					if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
					if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
				case "prop_get", "opt_prop":
					accTargets, accUnk := c.resolveAccessorTargets(e, "getter")
					for _, tid := range accTargets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							accUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, nil, 1, 0)
					}
					if accUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
					}
				case "prop_set":
					if e.Name == "length" && e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markStructMut(e.Receiver)
						}
					}
					if e.Op != "" && e.Op != "=" {
						getTargets, getUnk := c.resolveAccessorTargets(e, "getter")
						for _, tid := range getTargets {
							if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
								getUnk = true
								continue
							}
							propagateCalleeSummary(tid, summaries[tid], e.Receiver, nil, 1, 0)
						}
						if getUnk {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
						}
					}
					accTargets, accUnk := c.resolveAccessorTargets(e, "setter")
					var setArgs []*schema.Expr
					if e.Right != nil {
						setArgs = []*schema.Expr{e.Right}
					}
					for _, tid := range accTargets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							accUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, setArgs, 1, 0)
					}
					if accUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if e.Right != nil && (hasAnyArrayLikeArm(e.Right.Type) || types.RemoveNullishUnion(e.Right.Type) == "unknown") {
							markStructMut(e.Right)
						}
					}
					markCapEscape(e.Right)
					for idx := range exprParams(e.Right) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				case "unary":
					if (e.Op == "++" || e.Op == "--") && e.Left != nil {
						if e.Left.Kind == "arr_op" && e.Left.Op == "length" {
							markStructMut(e.Left.Receiver)
						} else if e.Left.Kind == "prop_get" || e.Left.Kind == "opt_prop" {
							if e.Left.Name == "length" && e.Left.Receiver != nil && hasAnyArrayLikeArm(e.Left.Receiver.Type) {
								markStructMut(e.Left.Receiver)
							}
							setTargets, setUnk := c.resolveAccessorTargets(e.Left, "setter")
							for _, tid := range setTargets {
								if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
									setUnk = true
									continue
								}
								propagateCalleeSummary(tid, summaries[tid], e.Left.Receiver, nil, 1, 0)
							}
							if setUnk {
								if !sum.structMutatesHeap {
									sum.structMutatesHeap = true
									changed = true
								}
								if !sum.elemAccessHeap {
									sum.elemAccessHeap = true
									changed = true
								}
							}
						}
					}
				case "elem_set":
					if e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markElemAccess(e.Receiver)
						} else if types.SpanTypeHasAny(e.Receiver.Type) {
							for cn := range exprCaps(e.Receiver) {
								if !sum.usesSpanCapture[cn] {
									sum.usesSpanCapture[cn] = true
									changed = true
								}
								if !sum.writesSpanCapture[cn] {
									sum.writesSpanCapture[cn] = true
									changed = true
								}
							}
						}
					}
					rhs := schema.AssignRHS(e)
					markCapEscape(rhs)
					for idx := range exprParams(rhs) {
						if !sum.storesParam[idx] {
							sum.storesParam[idx] = true
							changed = true
						}
					}
				case "elem_get", "opt_elem":
					if e.Receiver != nil {
						if hasAnyArrayLikeArm(e.Receiver.Type) {
							markElemAccess(e.Receiver)
						} else if types.SpanTypeHasAny(e.Receiver.Type) {
							for cn := range exprCaps(e.Receiver) {
								if !sum.usesSpanCapture[cn] {
									sum.usesSpanCapture[cn] = true
									changed = true
								}
							}
						}
					}
				case "spread":
					if e.Left != nil && hasAnyArrayLikeArm(e.Left.Type) {
						markElemAccess(e.Left)
					}
				case "assign":
					if e.Left != nil && (e.Left.Kind == "global" || (e.Left.Kind == "env_var" && e.Left.EnvDepth > 0)) {
						markCapEscape(e.Right)
						if e.Left.Kind == "env_var" {
							markCapEscape(e.Left)
							if e.Right != nil && (types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type)) {
								var collectSpanSrcs func(ex *schema.Expr)
								collectSpanSrcs = func(ex *schema.Expr) {
									for ex != nil && (ex.Kind == "cast" || ex.Kind == "non_null") {
										ex = ex.Left
									}
									if ex == nil {
										return
									}
									switch ex.Kind {
									case "read_span", "mut_span":
										collectSpanSrcs(ex.Receiver)
										return
									case "string_view":
										if types.SpanTypeHasAny(ex.Type) {
											collectSpanSrcs(ex.Left)
										}
										return
									case "seq":
										if len(ex.Args) > 0 {
											collectSpanSrcs(ex.Args[len(ex.Args)-1])
										}
										return
									case "ternary":
										collectSpanSrcs(ex.Then)
										collectSpanSrcs(ex.Else)
										return
									case "nullish":
										collectSpanSrcs(ex.Left)
										collectSpanSrcs(ex.Right)
										return
									}
									if sum.assignsSpanCapture[e.Left.Name] == nil {
										sum.assignsSpanCapture[e.Left.Name] = map[string]bool{}
									}
									cs := exprCaps(ex)
									if len(cs) > 0 {
										for cn := range cs {
											if !sum.assignsSpanCapture[e.Left.Name][cn] {
												sum.assignsSpanCapture[e.Left.Name][cn] = true
												changed = true
											}
										}
									} else {
										if !sum.assignsSpanCapture[e.Left.Name]["*"] {
											sum.assignsSpanCapture[e.Left.Name]["*"] = true
											changed = true
										}
									}
								}
								collectSpanSrcs(e.Right)
								if types.SpanTypeIsMut(e.Left.Type) || types.SpanTypeIsMut(e.Right.Type) {
									if !sum.assignsSpanCaptureMut[e.Left.Name] {
										sum.assignsSpanCaptureMut[e.Left.Name] = true
										changed = true
									}
								}
							}
						}
						for idx := range exprParams(e.Right) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "string_view":
					if types.SpanTypeHasAny(e.Type) {
						markBorrowOp(e.Left, false)
					}
				case "mut_span":
					markBorrowOp(e.Receiver, true)
				case "read_span":
					markBorrowOp(e.Receiver, false)
				case "map_op":
					if e.Op == "set" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
					if e.Op == "forEach" && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
				case "set_op":
					if e.Op == "add" {
						for _, a := range e.Args {
							markCapEscape(a)
							for idx := range exprParams(a) {
								if !sum.storesParam[idx] {
									sum.storesParam[idx] = true
									changed = true
								}
							}
						}
					}
					if e.Op == "forEach" && len(e.Args) > 0 {
						propagateSyncHof(e)
					}
				case "array_lit", "tuple_lit":
					for _, a := range e.Args {
						markCapEscape(a)
						for idx := range exprParams(a) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "object_lit":
					for _, p := range e.Props {
						markCapEscape(p.Value)
						for idx := range exprParams(p.Value) {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "closure":
					clScope := lex.closureScopeKeys[e.Target]
					for _, capVar := range transitiveCaptures[e.Target] {
						lk := capVar.Name
						if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
							lk = mapped
						}
						for idx := range pa[lk] {
							if !sum.storesParam[idx] {
								sum.storesParam[idx] = true
								changed = true
							}
						}
					}
				case "call", "method_call", "super_method", "new", "super_ctor":
					targets, hasUnk := c.resolveCallTargets(e)
					if e.Kind == "new" && hasUnk && (strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")) {
						hasUnk = false
					}
					argOffset := 0
					if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
						argOffset = 1
					}
					for _, tid := range targets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							hasUnk = true
							continue
						}
						pOff := c.calleeParamOffset(tid, argOffset)
						propagateCalleeSummary(tid, summaries[tid], e.Receiver, e.Args, pOff, 0)
						if calleeFn := c.fnByID[tid]; calleeFn != nil {
							for ai, a := range e.Args {
								if ai+pOff < len(calleeFn.Params) {
									pt := calleeFn.Params[ai+pOff].Type
									if types.SpanTypeHasAny(pt) {
										markBorrowOp(a, types.SpanTypeIsMut(pt))
										if a != nil && types.SpanTypeHasAny(a.Type) {
											for cn := range exprCaps(a) {
												if !sum.usesSpanCapture[cn] {
													sum.usesSpanCapture[cn] = true
													changed = true
												}
												if types.SpanTypeIsMut(pt) && !sum.writesSpanCapture[cn] {
													sum.writesSpanCapture[cn] = true
													changed = true
												}
											}
										}
									}
								}
							}
						}
					}
					if hasUnk {
						if !sum.structMutatesHeap {
							sum.structMutatesHeap = true
							changed = true
						}
						if !sum.elemAccessHeap {
							sum.elemAccessHeap = true
							changed = true
						}
						if e.Receiver != nil {
							if hasAnyArrayLikeArm(e.Receiver.Type) || types.RemoveNullishUnion(e.Receiver.Type) == "unknown" {
								markStructMut(e.Receiver)
							}
						}
						for _, a := range e.Args {
							if a != nil {
								markCapEscape(a)
								if hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown" {
									markStructMut(a)
								}
								if exprIsFnValue(a) {
									cbTargets, _ := resolveFnVal(a)
									for _, cbTid := range cbTargets {
										propagateCalleeSummary(cbTid, summaries[cbTid], nil, nil, 0, 0)
									}
									for idx := range exprParams(a) {
										if !sum.callsParam[idx] {
											sum.callsParam[idx] = true
											changed = true
										}
									}
								}
								for idx := range exprParams(a) {
									if !sum.storesParam[idx] {
										sum.storesParam[idx] = true
										changed = true
									}
								}
							}
						}
					}
				case "call_indirect", "opt_call":
					targets, hasUnk := resolveFnVal(e.Receiver)
					for _, tid := range targets {
						if summaries[tid] == nil || strings.HasPrefix(tid, "extern:") {
							hasUnk = true
							continue
						}
						propagateCalleeSummary(tid, summaries[tid], nil, e.Args, 0, 0)
					}
					if hasUnk {
						for idx := range exprParams(e.Receiver) {
							if !sum.callsParam[idx] {
								sum.callsParam[idx] = true
								changed = true
							}
							for ai, a := range e.Args {
								recordCallsParamArg(idx, ai, a)
							}
						}
						for cn := range exprCaps(e.Receiver) {
							if !sum.callsCapture[cn] {
								sum.callsCapture[cn] = true
								changed = true
							}
						}
						if hasNonParamUnk(e.Receiver) {
							if !sum.structMutatesHeap {
								sum.structMutatesHeap = true
								changed = true
							}
							if !sum.elemAccessHeap {
								sum.elemAccessHeap = true
								changed = true
							}
						}
						for _, a := range e.Args {
							if a != nil {
								if hasNonParamUnk(e.Receiver) {
									markCapEscape(a)
								}
								if (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") && hasNonParamUnk(e.Receiver) {
									markStructMut(a)
								}
								if exprIsFnValue(a) {
									cbTargets, _ := resolveFnVal(a)
									for _, cbTid := range cbTargets {
										propagateCalleeSummary(cbTid, summaries[cbTid], nil, nil, 0, 0)
									}
								}
								for idx := range exprParams(a) {
									if !sum.storesParam[idx] {
										sum.storesParam[idx] = true
										changed = true
									}
								}
							}
						}
					}
				}
			})
		}
		if !changed {
			break
		}
	}
}

func (c *Checker) checkFunctionActiveBorrows(
	hf *schema.Function,
	summaries map[string]*fnBorrowSummary,
	transitiveCaptures map[string][]schema.Capture,
	lex *hirLexicalMap,
	syncClosureIDs map[string]bool,
	syncParentCtx map[string]*syncClosureParentCtx,
	emitConflict func(msg string, sp schema.Span),
	emitEscape func(msg string, sp schema.Span),
) {
	pCtx := syncParentCtx[hf.ID]
	hasAnySpan := false
	for _, p := range hf.Params {
		if types.SpanTypeHasAny(p.Type) {
			hasAnySpan = true
			break
		}
	}
	if !hasAnySpan {
		for _, capVar := range transitiveCaptures[hf.ID] {
			if types.SpanTypeHasAny(capVar.Type) {
				hasAnySpan = true
				break
			}
		}
	}
	if !hasAnySpan {
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && types.SpanTypeHasAny(st.Type) {
				hasAnySpan = true
			}
		}, func(e *schema.Expr) {
			if hasAnySpan {
				return
			}
			if e.Kind == "read_span" || e.Kind == "mut_span" || (e.Kind == "string_view" && types.SpanTypeHasAny(e.Type)) || types.SpanTypeHasAny(e.Type) {
				hasAnySpan = true
				return
			}
			switch e.Kind {
			case "call", "method_call", "super_method", "new", "super_ctor":
				targets, _ := c.resolveCallTargets(e)
				for _, tid := range targets {
					if calleeFn := c.fnByID[tid]; calleeFn != nil {
						for _, p := range calleeFn.Params {
							if types.SpanTypeHasAny(p.Type) {
								hasAnySpan = true
								return
							}
						}
					}
				}
			case "call_indirect", "opt_call":
				if e.Receiver != nil {
					if ps, _, ok := types.ParseFnSigType(types.RemoveNullishUnion(e.Receiver.Type)); ok {
						for _, pt := range ps {
							if types.SpanTypeHasAny(pt) {
								hasAnySpan = true
								return
							}
						}
					}
				}
			}
		})
	}
	if !hasAnySpan && len(syncClosureIDs) == 0 {
		return
	}

	// 1. Points-to / owner-root analysis for arrays, spans, and function values inside `hf`.
	_, resolveFnVal, _ := c.collectFnValueTargets(hf, lex)
	allocIDs := map[*schema.Expr]string{}
	allocHeapKeys := map[string][]string{}
	heapEscapedAllocs := map[string]bool{}
	allocSeq := 0
	varOwners := map[string]map[string]bool{}
	spanVars := map[string]*spanBorrowInfo{}

	for _, p := range hf.Params {
		if hasAnyArrayLikeArm(p.Type) {
			o := map[string]bool{"var:" + p.Name: true}
			addHeapKeys(o, c.arrayElemHeapKeys(p.Type))
			varOwners[p.Name] = o
		} else if types.SpanTypeHasAny(p.Type) {
			hks := c.arrayElemHeapKeys(p.Type)
			o := map[string]bool{"span_param:" + hf.ID + ":" + p.Name: true}
			addHeapKeys(o, hks)
			spanVars[p.Name] = &spanBorrowInfo{
				owners:   o,
				isMut:    types.SpanTypeIsMut(p.Type),
				heapKeys: hks,
				span:     hf.Span,
			}
		}
	}
	for _, capVar := range transitiveCaptures[hf.ID] {
		if hasAnyArrayLikeArm(capVar.Type) {
			if pCtx != nil && len(pCtx.parentVarOwners[capVar.Name]) > 0 {
				varOwners[capVar.Name] = copyStringBoolMap(pCtx.parentVarOwners[capVar.Name])
			} else {
				o := map[string]bool{"var:" + capVar.Name: true}
				addHeapKeys(o, c.arrayElemHeapKeys(capVar.Type))
				varOwners[capVar.Name] = o
			}
		} else if types.SpanTypeHasAny(capVar.Type) {
			hks := c.arrayElemHeapKeys(capVar.Type)
			if pCtx != nil && pCtx.parentSpanVars[capVar.Name] != nil {
				ps := pCtx.parentSpanVars[capVar.Name]
				if len(ps.heapKeys) > 0 {
					hks = slices.Clone(ps.heapKeys)
				}
				spanVars[capVar.Name] = &spanBorrowInfo{
					owners:   copyStringBoolMap(ps.owners),
					isMut:    ps.isMut || types.SpanTypeIsMut(capVar.Type),
					heapKeys: hks,
					span:     hf.Span,
				}
			} else {
				o := map[string]bool{"span_cap:" + capVar.Name: true}
				addHeapKeys(o, hks)
				spanVars[capVar.Name] = &spanBorrowInfo{
					owners:   o,
					isMut:    types.SpanTypeIsMut(capVar.Type),
					heapKeys: hks,
					span:     hf.Span,
				}
			}
		}
	}

	var exprMayHoldArray func(e *schema.Expr) bool
	exprMayHoldArray = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		if hasAnyArrayLikeArm(e.Type) || types.RemoveNullishUnion(e.Type) == "unknown" || types.RemoveNullishUnion(e.Type) == "any" {
			return true
		}
		switch e.Kind {
		case "array_lit":
			return true
		case "local", "env_var":
			return len(varOwners[lex.varKeyOfExpr(e)]) > 0
		case "cast", "non_null", "spread":
			return exprMayHoldArray(e.Left)
		case "ternary":
			return exprMayHoldArray(e.Then) || exprMayHoldArray(e.Else)
		case "nullish":
			return exprMayHoldArray(e.Left) || exprMayHoldArray(e.Right)
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				return exprMayHoldArray(e.Left) || exprMayHoldArray(e.Right)
			}
		case "seq":
			if len(e.Args) > 0 {
				return exprMayHoldArray(e.Args[len(e.Args)-1])
			}
			return false
		case "assign":
			return exprMayHoldArray(e.Right)
		case "prop_get", "opt_prop", "elem_get", "opt_elem", "global":
			return types.RemoveNullishUnion(e.Type) == "unknown"
		}
		return false
	}

	heapKeysOrAny := func(ty string) []string {
		hks := c.arrayElemHeapKeys(ty)
		if len(hks) == 0 {
			return []string{"heap:any"}
		}
		return hks
	}

	var exprOwners func(e *schema.Expr) map[string]bool
	exprOwners = func(e *schema.Expr) map[string]bool {
		if e == nil {
			return nil
		}
		switch e.Kind {
		case "int_lit", "float_lit", "bool_lit", "str_lit", "null", "undef":
			return nil
		case "cast", "non_null", "spread":
			return exprOwners(e.Left)
		case "assign":
			return exprOwners(e.Right)
		case "seq":
			if len(e.Args) > 0 {
				return exprOwners(e.Args[len(e.Args)-1])
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "array_lit", "str_op":
			if e.Kind == "str_op" && e.Type != "string" {
				out := map[string]bool{}
				addHeapKeys(out, heapKeysOrAny(e.Type))
				return out
			}
			id, ok := allocIDs[e]
			if !ok {
				allocSeq++
				id = fmt.Sprintf("alloc:%s:%d", hf.ID, allocSeq)
				allocIDs[e] = id
				allocHeapKeys[id] = heapKeysOrAny(e.Type)
			}
			out := map[string]bool{id: true}
			if heapEscapedAllocs[id] {
				addHeapKeys(out, allocHeapKeys[id])
			}
			return out
		case "local", "env_var":
			k := lex.varKeyOfExpr(e)
			if o := varOwners[k]; len(o) > 0 {
				return copyStringBoolMap(o)
			}
			if sv := spanVars[k]; sv != nil {
				return copyStringBoolMap(sv.owners)
			}
			out := map[string]bool{"var:" + k: true}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "global":
			out := map[string]bool{"global:" + e.Target: true}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "prop_get", "opt_prop":
			root := "field:" + e.Name
			if e.Receiver != nil && e.Receiver.Kind == "this" {
				root = "this." + e.Name
			} else if e.Receiver != nil && e.Receiver.Kind == "global" {
				root = "global:" + e.Receiver.Target + "." + e.Name
			} else if e.Receiver != nil && (e.Receiver.Kind == "local" || e.Receiver.Kind == "env_var") {
				root = "var:" + lex.varKeyOfExpr(e.Receiver) + "." + e.Name
			}
			out := map[string]bool{root: true}
			if e.Receiver != nil && e.Receiver.Kind == "global" {
				out["global:"+e.Receiver.Target] = true
			}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "ternary":
			out := map[string]bool{}
			mergeOwnerSets(out, exprOwners(e.Then))
			mergeOwnerSets(out, exprOwners(e.Else))
			return out
		case "nullish":
			out := map[string]bool{}
			mergeOwnerSets(out, exprOwners(e.Left))
			mergeOwnerSets(out, exprOwners(e.Right))
			return out
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				out := map[string]bool{}
				mergeOwnerSets(out, exprOwners(e.Left))
				mergeOwnerSets(out, exprOwners(e.Right))
				return out
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		case "read_span", "mut_span":
			return exprOwners(e.Receiver)
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				return exprOwners(e.Left)
			}
			if e.Type == "string" {
				id, ok := allocIDs[e]
				if !ok {
					allocSeq++
					id = fmt.Sprintf("alloc:%s:%d", hf.ID, allocSeq)
					allocIDs[e] = id
					allocHeapKeys[id] = heapKeysOrAny(e.Type)
				}
				out := map[string]bool{id: true}
				if heapEscapedAllocs[id] {
					addHeapKeys(out, allocHeapKeys[id])
				}
				return out
			}
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		default:
			out := map[string]bool{}
			addHeapKeys(out, heapKeysOrAny(e.Type))
			return out
		}
	}

	var exprSpanInfo func(e *schema.Expr, targetType string) (*spanBorrowInfo, bool)
	exprSpanInfo = func(e *schema.Expr, targetType string) (*spanBorrowInfo, bool) {
		if e == nil {
			return nil, false
		}
		switch e.Kind {
		case "read_span":
			return &spanBorrowInfo{owners: exprOwners(e.Receiver), isMut: false, span: e.Span}, true
		case "mut_span":
			return &spanBorrowInfo{owners: exprOwners(e.Receiver), isMut: true, span: e.Span}, true
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				return &spanBorrowInfo{owners: exprOwners(e.Left), isMut: false, span: e.Span}, true
			}
		case "cast", "non_null":
			if info, ok := exprSpanInfo(e.Left, e.Type); ok {
				return info, true
			}
		case "assign":
			return exprSpanInfo(e.Right, targetType)
		case "seq":
			if len(e.Args) > 0 {
				return exprSpanInfo(e.Args[len(e.Args)-1], targetType)
			}
		case "local", "env_var":
			if sv := spanVars[lex.varKeyOfExpr(e)]; sv != nil {
				return &spanBorrowInfo{owners: copyStringBoolMap(sv.owners), isMut: sv.isMut || types.SpanTypeIsMut(targetType), span: e.Span}, true
			}
		case "ternary":
			i1, ok1 := exprSpanInfo(e.Then, targetType)
			i2, ok2 := exprSpanInfo(e.Else, targetType)
			if ok1 || ok2 {
				out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
				if ok1 {
					mergeOwnerSets(out.owners, i1.owners)
					out.isMut = out.isMut || i1.isMut
				}
				if ok2 {
					mergeOwnerSets(out.owners, i2.owners)
					out.isMut = out.isMut || i2.isMut
				}
				return out, true
			}
		case "nullish":
			i1, ok1 := exprSpanInfo(e.Left, targetType)
			i2, ok2 := exprSpanInfo(e.Right, targetType)
			if ok1 || ok2 {
				out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
				if ok1 {
					mergeOwnerSets(out.owners, i1.owners)
					out.isMut = out.isMut || i1.isMut
				}
				if ok2 {
					mergeOwnerSets(out.owners, i2.owners)
					out.isMut = out.isMut || i2.isMut
				}
				return out, true
			}
		case "binary":
			if e.Op == "||" || e.Op == "&&" {
				i1, ok1 := exprSpanInfo(e.Left, targetType)
				i2, ok2 := exprSpanInfo(e.Right, targetType)
				if ok1 || ok2 {
					out := &spanBorrowInfo{owners: map[string]bool{}, span: e.Span}
					if ok1 {
						mergeOwnerSets(out.owners, i1.owners)
						out.isMut = out.isMut || i1.isMut
					}
					if ok2 {
						mergeOwnerSets(out.owners, i2.owners)
						out.isMut = out.isMut || i2.isMut
					}
					return out, true
				}
			}
		}
		if types.SpanTypeHasAny(targetType) || types.SpanTypeHasAny(e.Type) {
			if hasAnyArrayLikeArm(e.Type) {
				return &spanBorrowInfo{owners: exprOwners(e), isMut: types.SpanTypeIsMut(targetType), span: e.Span}, true
			}
		}
		return nil, false
	}

	escapingCapturedVars := map[string]bool{}
	schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
		if e != nil && e.Kind == "closure" {
			clScope := lex.closureScopeKeys[e.Target]
			mapKey := func(name string) string {
				if mapped, ok := clScope[name]; ok && mapped != "" {
					return mapped
				}
				return name
			}
			if !syncClosureIDs[e.Target] {
				for _, capVar := range transitiveCaptures[e.Target] {
					escapingCapturedVars[mapKey(capVar.Name)] = true
				}
			} else if clSum := summaries[e.Target]; clSum != nil {
				for capName := range clSum.escapesCapture {
					escapingCapturedVars[mapKey(capName)] = true
				}
			}
		}
	})

	markOwnersEscapedToHeap := func(owners map[string]bool, changed *bool) {
		for k := range owners {
			if strings.HasPrefix(k, "alloc:") && !heapEscapedAllocs[k] {
				heapEscapedAllocs[k] = true
				*changed = true
			}
		}
	}

	for {
		changed := false
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			if st.Kind == "var" && st.Expr != nil {
				stKey := lex.varKeyOfStmt(st)
				if types.SpanTypeHasAny(st.Type) || types.SpanTypeHasAny(st.Expr.Type) {
					if info, ok := exprSpanInfo(st.Expr, st.Type); ok {
						hks := c.arrayElemHeapKeys(st.Type)
						if len(hks) == 0 {
							hks = c.arrayElemHeapKeys(st.Expr.Type)
						}
						cur := spanVars[stKey]
						if cur == nil {
							spanVars[stKey] = &spanBorrowInfo{owners: copyStringBoolMap(info.owners), isMut: info.isMut, heapKeys: hks, span: st.Span}
							changed = true
						} else {
							if mergeOwnerSets(cur.owners, info.owners) {
								changed = true
							}
							if info.isMut && !cur.isMut {
								cur.isMut = true
								changed = true
							}
							if len(cur.heapKeys) == 0 && len(hks) > 0 {
								cur.heapKeys = hks
							}
						}
					} else if types.SpanTypeHasAny(st.Type) && spanVars[stKey] == nil {
						spanVars[stKey] = &spanBorrowInfo{owners: map[string]bool{}, isMut: types.SpanTypeIsMut(st.Type), heapKeys: c.arrayElemHeapKeys(st.Type), span: st.Span}
						changed = true
					}
				} else if hasAnyArrayLikeArm(st.Type) || exprMayHoldArray(st.Expr) || slices.Contains(types.SplitUnionTopLevel(types.RemoveNullishUnion(st.Type)), "string") {
					o := exprOwners(st.Expr)
					if escapingCapturedVars[stKey] {
						if o == nil {
							o = map[string]bool{}
						}
						markOwnersEscapedToHeap(o, &changed)
						addHeapKeys(o, heapKeysOrAny(st.Type))
					}
					if varOwners[stKey] == nil {
						varOwners[stKey] = map[string]bool{}
					}
					if mergeOwnerSets(varOwners[stKey], o) {
						changed = true
					}
				}
			}
		}, func(e *schema.Expr) {
			switch e.Kind {
			case "assign":
				if e.Left != nil && (e.Left.Kind == "local" || e.Left.Kind == "env_var") && e.Right != nil {
					lKey := lex.varKeyOfExpr(e.Left)
					if types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type) {
						if info, ok := exprSpanInfo(e.Right, e.Left.Type); ok {
							hks := c.arrayElemHeapKeys(e.Left.Type)
							if len(hks) == 0 {
								hks = c.arrayElemHeapKeys(e.Right.Type)
							}
							cur := spanVars[lKey]
							if cur == nil {
								spanVars[lKey] = &spanBorrowInfo{owners: copyStringBoolMap(info.owners), isMut: info.isMut, heapKeys: hks, span: e.Span}
								changed = true
							} else {
								if mergeOwnerSets(cur.owners, info.owners) {
									changed = true
								}
								if info.isMut && !cur.isMut {
									cur.isMut = true
									changed = true
								}
								if len(cur.heapKeys) == 0 && len(hks) > 0 {
									cur.heapKeys = hks
								}
							}
						}
					} else if hasAnyArrayLikeArm(e.Left.Type) || exprMayHoldArray(e.Right) || slices.Contains(types.SplitUnionTopLevel(types.RemoveNullishUnion(e.Left.Type)), "string") {
						o := exprOwners(e.Right)
						if escapingCapturedVars[lKey] || (e.Left.Kind == "env_var" && e.Left.EnvDepth > 0) {
							if o == nil {
								o = map[string]bool{}
							}
							markOwnersEscapedToHeap(o, &changed)
							addHeapKeys(o, heapKeysOrAny(e.Left.Type))
						}
						if varOwners[lKey] == nil {
							varOwners[lKey] = map[string]bool{}
						}
						if mergeOwnerSets(varOwners[lKey], o) {
							changed = true
						}
					}
				} else if e.Left != nil && e.Left.Kind == "global" && e.Right != nil {
					if exprMayHoldArray(e.Right) {
						markOwnersEscapedToHeap(exprOwners(e.Right), &changed)
					}
				}
			case "closure":
				if clSum := summaries[e.Target]; clSum != nil {
					clScope := lex.closureScopeKeys[e.Target]
					mapKey := func(name string) string {
						if mapped, ok := clScope[name]; ok && mapped != "" {
							return mapped
						}
						return name
					}
					for spanCap, srcs := range clSum.assignsSpanCapture {
						sk := mapKey(spanCap)
						if sv := spanVars[sk]; sv != nil {
							for src := range srcs {
								if src == "*" {
									hks := sv.heapKeys
									if len(hks) == 0 {
										hks = []string{"heap:any"}
									}
									if addHeapKeys(sv.owners, hks) {
										changed = true
									}
								} else {
									srcK := mapKey(src)
									if o := varOwners[srcK]; len(o) > 0 {
										if mergeOwnerSets(sv.owners, o) {
											changed = true
										}
									} else if sv2 := spanVars[srcK]; sv2 != nil {
										if mergeOwnerSets(sv.owners, sv2.owners) {
											changed = true
										}
									} else if !sv.owners["var:"+srcK] {
										sv.owners["var:"+srcK] = true
										changed = true
									}
								}
							}
							if clSum.assignsSpanCaptureMut[spanCap] && !sv.isMut {
								sv.isMut = true
								changed = true
							}
						}
					}
				}
			case "prop_set", "elem_set":
				if rhs := schema.AssignRHS(e); rhs != nil && exprMayHoldArray(rhs) {
					markOwnersEscapedToHeap(exprOwners(rhs), &changed)
				}
			case "array_lit", "tuple_lit":
				for _, a := range e.Args {
					if exprMayHoldArray(a) {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			case "object_lit":
				for _, p := range e.Props {
					if exprMayHoldArray(p.Value) {
						markOwnersEscapedToHeap(exprOwners(p.Value), &changed)
					}
				}
			case "arr_op":
				if e.Op == "push" || e.Op == "unshift" || e.Op == "splice" || e.Op == "fill" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "map_op":
				if e.Op == "set" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "set_op":
				if e.Op == "add" {
					for _, a := range e.Args {
						if exprMayHoldArray(a) {
							markOwnersEscapedToHeap(exprOwners(a), &changed)
						}
					}
				}
			case "new", "super_ctor", "call", "method_call", "super_method":
				targets, hasUnk := c.resolveCallTargets(e)
				argOffset := 0
				if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
					argOffset = 1
				}
				for ai, a := range e.Args {
					if !exprMayHoldArray(a) {
						continue
					}
					stored := hasUnk
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, argOffset)
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[ai+pOff] {
							stored = true
							break
						}
					}
					if stored {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			case "call_indirect", "opt_call":
				targets, hasUnk := resolveFnVal(e.Receiver)
				for ai, a := range e.Args {
					if !exprMayHoldArray(a) {
						continue
					}
					stored := hasUnk
					for _, tid := range targets {
						if s := summaries[tid]; s == nil || strings.HasPrefix(tid, "extern:") || s.storesParam[ai] {
							stored = true
							break
						}
					}
					if stored {
						markOwnersEscapedToHeap(exprOwners(a), &changed)
					}
				}
			}
		})
		// Propagate heap-taint to all vars & spans referencing any heap-escaped local allocation!
		for vName := range escapingCapturedVars {
			if owners := varOwners[vName]; len(owners) > 0 {
				markOwnersEscapedToHeap(owners, &changed)
			}
		}
		for _, owners := range varOwners {
			for k := range owners {
				if heapEscapedAllocs[k] {
					if addHeapKeys(owners, allocHeapKeys[k]) {
						changed = true
					}
				}
			}
		}
		for _, sv := range spanVars {
			for k := range sv.owners {
				if heapEscapedAllocs[k] {
					if addHeapKeys(sv.owners, allocHeapKeys[k]) {
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	// 2. Exact backward liveness analysis on structured HIR statements (`liveAfterStmt[st]` & `liveAfterCond[st]`).
	exprSpanUses := func(e *schema.Expr) map[string]bool {
		uses := map[string]bool{}
		schema.WalkExpr(e, func(sub *schema.Expr) {
			if sub.Kind == "local" || sub.Kind == "env_var" {
				k := lex.varKeyOfExpr(sub)
				if spanVars[k] != nil {
					uses[k] = true
				}
			} else if sub.Kind == "closure" {
				clScope := lex.closureScopeKeys[sub.Target]
				for _, capVar := range transitiveCaptures[sub.Target] {
					k := capVar.Name
					if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
						k = mapped
					}
					if spanVars[k] != nil {
						uses[k] = true
					}
				}
			}
		})
		return uses
	}
	unionSets := func(a, b map[string]bool) map[string]bool {
		out := copyStringBoolMap(a)
		for k, v := range b {
			if v {
				out[k] = true
			}
		}
		return out
	}
	stringBoolMapsEqual := func(a, b map[string]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for k, va := range a {
			if vb, ok := b[k]; !ok || va != vb {
				return false
			}
		}
		return true
	}

	var exprMayThrow func(e *schema.Expr) bool
	exprMayThrow = func(e *schema.Expr) bool {
		if e == nil {
			return false
		}
		switch e.Kind {
		case "closure":
			// Constructing a closure value allocates a closure without executing its body.
			return false
		case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor",
			"arr_op", "map_op", "set_op", "str_op",
			"prop_get", "prop_set", "opt_prop", "elem_get", "elem_set", "opt_elem",
			"read_span", "mut_span", "string_view", "await", "yield":
			return true
		case "binary":
			if e.Op == "/" || e.Op == "%" || e.Op == "<<" || e.Op == ">>" || e.Op == ">>>" {
				return true
			}
		case "assign":
			if e.Op == "/=" || e.Op == "%=" || e.Op == "<<=" || e.Op == ">>=" || e.Op == ">>>=" {
				return true
			}
		}
		if exprMayThrow(e.Receiver) || exprMayThrow(e.Left) || exprMayThrow(e.Right) ||
			exprMayThrow(e.Cond) || exprMayThrow(e.Then) || exprMayThrow(e.Else) {
			return true
		}
		for _, a := range e.Args {
			if exprMayThrow(a) {
				return true
			}
		}
		for _, p := range e.Props {
			if exprMayThrow(p.Value) {
				return true
			}
		}
		return false
	}

	liveAfterStmt := map[*schema.Stmt]map[string]bool{}
	liveAfterCond := map[*schema.Stmt]map[string]bool{}
	throwLiveStmt := map[*schema.Stmt]map[string]bool{}
	var computeBlockLiveness func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool
	var computeStmtLiveness func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool

	computeBlockLiveness = func(stmts []schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		live := copyStringBoolMap(liveOut)
		for i := len(stmts) - 1; i >= 0; i-- {
			live = computeStmtLiveness(&stmts[i], live, flow)
		}
		return live
	}

	computeStmtLiveness = func(st *schema.Stmt, liveOut map[string]bool, flow livenessFlowCtx) map[string]bool {
		if st == nil {
			return liveOut
		}
		withThrow := func(base map[string]bool, e *schema.Expr) map[string]bool {
			if len(flow.throwOut) > 0 && exprMayThrow(e) {
				return unionSets(base, flow.throwOut)
			}
			return copyStringBoolMap(base)
		}
		if len(flow.throwOut) > 0 {
			throwLiveStmt[st] = copyStringBoolMap(flow.throwOut)
		}
		liveAfterStmt[st] = copyStringBoolMap(liveOut)
		switch st.Kind {
		case "return":
			retOut := withThrow(flow.returnOut, st.Expr)
			liveAfterStmt[st] = retOut
			return unionSets(retOut, exprSpanUses(st.Expr))
		case "throw":
			thrOut := copyStringBoolMap(flow.throwOut)
			liveAfterStmt[st] = thrOut
			return unionSets(thrOut, exprSpanUses(st.Expr))
		case "break":
			target := flow.breakOut
			if st.Label != "" {
				if lb, ok := flow.labelBreakOut[st.Label]; ok {
					target = lb
				}
			}
			brkOut := copyStringBoolMap(target)
			liveAfterStmt[st] = brkOut
			return brkOut
		case "continue":
			target := flow.continueOut
			if st.Label != "" {
				if lc, ok := flow.labelContinueOut[st.Label]; ok {
					target = lc
				}
			}
			cntOut := copyStringBoolMap(target)
			liveAfterStmt[st] = cntOut
			return cntOut
		case "var":
			liveAfterStmt[st] = withThrow(liveOut, st.Expr)
			live := copyStringBoolMap(liveOut)
			delete(live, lex.varKeyOfStmt(st))
			live = withThrow(live, st.Expr)
			return unionSets(live, exprSpanUses(st.Expr))
		case "expr":
			if st.Expr != nil && st.Expr.Kind == "assign" && st.Expr.Op == "=" && st.Expr.Left != nil && (st.Expr.Left.Kind == "local" || (st.Expr.Left.Kind == "env_var" && st.Expr.Left.EnvDepth == 0)) {
				liveAfterStmt[st] = withThrow(liveOut, st.Expr.Right)
				live := copyStringBoolMap(liveOut)
				delete(live, lex.varKeyOfExpr(st.Expr.Left))
				live = withThrow(live, st.Expr.Right)
				return unionSets(live, exprSpanUses(st.Expr.Right))
			}
			live := withThrow(liveOut, st.Expr)
			liveAfterStmt[st] = live
			return unionSets(live, exprSpanUses(st.Expr))
		case "block", "labeled":
			subFlow := flow
			if st.Label != "" {
				subFlow = cloneLivenessFlow(flow)
				subFlow.labelBreakOut[st.Label] = liveOut
			}
			return computeBlockLiveness(st.Body, liveOut, subFlow)
		case "if":
			thenIn := computeBlockLiveness(st.Then, liveOut, flow)
			elseIn := computeBlockLiveness(st.Else, liveOut, flow)
			afterCond := withThrow(unionSets(thenIn, elseIn), st.Cond)
			liveAfterCond[st] = afterCond
			return unionSets(exprSpanUses(st.Cond), afterCond)
		case "while":
			headerLive := map[string]bool{}
			for {
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = headerLive
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = headerLive
				}
				bodyIn := computeBlockLiveness(st.Body, headerLive, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Cond)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "do_while":
			headerLive := map[string]bool{}
			for {
				afterCond := withThrow(unionSets(liveOut, headerLive), st.Cond)
				liveAfterCond[st] = afterCond
				afterBody := unionSets(afterCond, exprSpanUses(st.Cond))
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = afterBody
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = afterBody
				}
				next := computeBlockLiveness(st.Body, afterBody, loopFlow)
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterCond[st] = withThrow(unionSets(liveOut, headerLive), st.Cond)
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "for":
			headerLive := map[string]bool{}
			for {
				afterUpdate := withThrow(headerLive, st.Update)
				afterBody := unionSets(afterUpdate, exprSpanUses(st.Update))
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = afterBody
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = afterBody
				}
				bodyIn := computeBlockLiveness(st.Body, afterBody, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Cond)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Cond))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = withThrow(headerLive, st.Update)
			if st.Init != nil {
				return computeStmtLiveness(st.Init, headerLive, flow)
			}
			return headerLive
		case "for_of", "ecs_for_query":
			headerLive := map[string]bool{}
			for {
				loopFlow := cloneLivenessFlow(flow)
				loopFlow.breakOut = liveOut
				loopFlow.continueOut = headerLive
				if st.Label != "" {
					loopFlow.labelBreakOut[st.Label] = liveOut
					loopFlow.labelContinueOut[st.Label] = headerLive
				}
				bodyIn := computeBlockLiveness(st.Body, headerLive, loopFlow)
				afterCond := withThrow(unionSets(liveOut, bodyIn), st.Expr)
				liveAfterCond[st] = afterCond
				next := unionSets(afterCond, exprSpanUses(st.Expr))
				if stringBoolMapsEqual(next, headerLive) {
					headerLive = next
					break
				}
				headerLive = next
			}
			liveAfterStmt[st] = copyStringBoolMap(headerLive)
			return headerLive
		case "switch":
			swFlow := cloneLivenessFlow(flow)
			swFlow.breakOut = liveOut
			if st.Label != "" {
				swFlow.labelBreakOut[st.Label] = liveOut
			}
			allCasesIn := copyStringBoolMap(liveOut)
			fallthroughLive := copyStringBoolMap(liveOut)
			for i := len(st.Cases) - 1; i >= 0; i-- {
				caseOut := copyStringBoolMap(liveOut)
				if i < len(st.Cases)-1 && !blockMustTerminate(st.Cases[i].Body) {
					caseOut = unionSets(caseOut, fallthroughLive)
				}
				cIn := computeBlockLiveness(st.Cases[i].Body, caseOut, swFlow)
				fallthroughLive = cIn
				testAfter := withThrow(cIn, st.Cases[i].Test)
				allCasesIn = unionSets(allCasesIn, unionSets(exprSpanUses(st.Cases[i].Test), testAfter))
			}
			afterSwitchExpr := withThrow(allCasesIn, st.Expr)
			liveAfterCond[st] = afterSwitchExpr
			return unionSets(exprSpanUses(st.Expr), afterSwitchExpr)
		case "try":
			finOut := copyStringBoolMap(liveOut)
			if len(st.Finally) > 0 {
				var exits escapingExitsInfo
				collectEscapingExits(st.Body, false, false, nil, &exits)
				if st.HasCatch {
					exits.hasThrow = false
					collectEscapingExits(st.CatchBody, false, false, nil, &exits)
				}
				if exits.hasReturn {
					finOut = unionSets(finOut, flow.returnOut)
				}
				if exits.hasThrow || !st.HasCatch || len(st.CatchBody) > 0 {
					finOut = unionSets(finOut, flow.throwOut)
				}
				if exits.hasBreak {
					finOut = unionSets(finOut, flow.breakOut)
				}
				if exits.hasContinue {
					finOut = unionSets(finOut, flow.continueOut)
				}
				for lbl := range exits.breakLabels {
					if lb, ok := flow.labelBreakOut[lbl]; ok {
						finOut = unionSets(finOut, lb)
					}
				}
				for lbl := range exits.continueLabels {
					if lc, ok := flow.labelContinueOut[lbl]; ok {
						finOut = unionSets(finOut, lc)
					}
				}
			}
			finIn := computeBlockLiveness(st.Finally, finOut, flow)
			catchFlow := cloneLivenessFlow(flow)
			if len(st.Finally) > 0 {
				catchFlow.returnOut = unionSets(flow.returnOut, finIn)
				catchFlow.throwOut = unionSets(flow.throwOut, finIn)
				catchFlow.breakOut = unionSets(flow.breakOut, finIn)
				catchFlow.continueOut = unionSets(flow.continueOut, finIn)
				for lbl, lb := range flow.labelBreakOut {
					catchFlow.labelBreakOut[lbl] = unionSets(lb, finIn)
				}
				for lbl, lc := range flow.labelContinueOut {
					catchFlow.labelContinueOut[lbl] = unionSets(lc, finIn)
				}
			}
			catchIn := finIn
			if st.HasCatch {
				catchIn = computeBlockLiveness(st.CatchBody, finIn, catchFlow)
			}
			tryFlow := cloneLivenessFlow(catchFlow)
			if st.HasCatch {
				tryFlow.throwOut = unionSets(catchIn, finIn)
			} else if len(st.Finally) > 0 {
				tryFlow.throwOut = unionSets(flow.throwOut, finIn)
			}
			return computeBlockLiveness(st.Body, finIn, tryFlow)
		default:
			return liveOut
		}
	}
	exitLive := map[string]bool{}
	if pCtx != nil {
		for k := range pCtx.liveAtExit {
			if spanVars[k] != nil {
				exitLive[k] = true
			}
		}
	}
	if hf.Kind == "closure" && pCtx == nil {
		// Conservative exit liveness when a closure assigns to a captured outer span outside a known syncParentCtx.
		schema.WalkStmts(hf.Body, nil, func(e *schema.Expr) {
			if e != nil && e.Kind == "assign" && e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0 {
				k := lex.varKeyOfExpr(e.Left)
				if spanVars[k] != nil {
					exitLive[k] = true
				}
			}
		})
	}
	computeBlockLiveness(hf.Body, exitLive, livenessFlowCtx{
		returnOut: copyStringBoolMap(exitLive),
		throwOut:  copyStringBoolMap(exitLive),
	})

	// Register parent owner context & post-call exit liveness for inline sync-HOF closures so disjoint local
	// arrays stay precise and captured outer spans remain live through nested sync callbacks.
	if len(syncClosureIDs) > 0 {
		baseVO := make(map[string]map[string]bool, len(varOwners))
		baseSV := make(map[string]*spanBorrowInfo, len(spanVars))
		if pCtx != nil {
			for k, v := range pCtx.parentVarOwners {
				baseVO[k] = copyStringBoolMap(v)
			}
			for k, v := range pCtx.parentSpanVars {
				baseSV[k] = &spanBorrowInfo{owners: copyStringBoolMap(v.owners), isMut: v.isMut, heapKeys: slices.Clone(v.heapKeys), span: v.span}
			}
		}
		for k, v := range varOwners {
			baseVO[k] = copyStringBoolMap(v)
			delete(baseSV, k)
		}
		for k, v := range spanVars {
			baseSV[k] = &spanBorrowInfo{owners: copyStringBoolMap(v.owners), isMut: v.isMut, heapKeys: slices.Clone(v.heapKeys), span: v.span}
			delete(baseVO, k)
		}
		clLiveAtExit := map[string]map[string]bool{}
		recordSyncClLive := func(e *schema.Expr, liveAfter map[string]bool) {
			schema.WalkExpr(e, func(sub *schema.Expr) {
				if sub.Kind == "closure" && syncClosureIDs[sub.Target] {
					if clLiveAtExit[sub.Target] == nil {
						clLiveAtExit[sub.Target] = map[string]bool{}
					}
					clScope := lex.closureScopeKeys[sub.Target]
					for lk := range liveAfter {
						for capName, outerKey := range clScope {
							if outerKey == lk {
								clLiveAtExit[sub.Target][capName] = true
							}
						}
					}
				}
			})
		}
		schema.WalkStmts(hf.Body, func(st *schema.Stmt) {
			la := liveAfterStmt[st]
			lac := liveAfterCond[st]
			if lac == nil {
				lac = la
			}
			switch st.Kind {
			case "var", "expr", "return", "throw":
				recordSyncClLive(st.Expr, la)
			case "if", "while", "do_while":
				recordSyncClLive(st.Cond, lac)
			case "for":
				recordSyncClLive(st.Cond, lac)
				recordSyncClLive(st.Update, la)
			case "for_of", "ecs_for_query":
				recordSyncClLive(st.Expr, lac)
			case "switch":
				recordSyncClLive(st.Expr, lac)
				for ci := range st.Cases {
					recordSyncClLive(st.Cases[ci].Test, lac)
				}
			}
		}, nil)
		for clID := range syncClosureIDs {
			voSnap := map[string]map[string]bool{}
			svSnap := map[string]*spanBorrowInfo{}
			for capName, outerKey := range lex.closureScopeKeys[clID] {
				if v, ok := baseVO[outerKey]; ok {
					voSnap[capName] = copyStringBoolMap(v)
				} else if sv, ok := baseSV[outerKey]; ok {
					svSnap[capName] = &spanBorrowInfo{owners: copyStringBoolMap(sv.owners), isMut: sv.isMut, heapKeys: slices.Clone(sv.heapKeys), span: sv.span}
				}
			}
			syncParentCtx[clID] = &syncClosureParentCtx{
				parentVarOwners: voSnap,
				parentSpanVars:  svSnap,
				liveAtExit:      clLiveAtExit[clID],
			}
		}
	}
	if !hasAnySpan {
		return
	}

	// 3. Forward conflict checker using exact real-last-use-point liveness.
	reported := map[string]bool{}
	reportOnce := func(msg string, sp schema.Span) {
		key := fmt.Sprintf("%s:%d:%d:%s", sp.File, sp.StartLine, sp.StartCol, msg)
		if reported[key] {
			return
		}
		reported[key] = true
		emitConflict(msg, sp)
	}

	checkActiveConflict := func(
		opKind string, // "struct_mut" | "mut_borrow" | "read_borrow" | "arr_access"
		targetOwners map[string]bool,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		excludeVar string,
		sp schema.Span,
	) {
		checkOne := func(b *spanBorrowInfo, label string) {
			if b == nil || !c.ownersOverlap(b.owners, targetOwners) {
				return
			}
			switch opKind {
			case "struct_mut":
				reportOnce(fmt.Sprintf("cannot structurally mutate borrowed container while span '%s' is active", label), sp)
			case "mut_borrow":
				reportOnce(fmt.Sprintf("cannot create overlapping mutable Span while span '%s' is active on the same container", label), sp)
			case "read_borrow":
				if b.isMut {
					reportOnce(fmt.Sprintf("cannot create ReadSpan while mutable Span '%s' is active on the same container", label), sp)
				}
			case "arr_access":
				if b.isMut {
					reportOnce(fmt.Sprintf("cannot access underlying array directly while exclusive mutable Span '%s' is active", label), sp)
				}
			}
		}
		for vName := range liveVars {
			if vName == excludeVar || !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil {
				checkOne(sv, vName)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && excludeVar != "" && tb.varKey == excludeVar {
				continue
			}
			checkOne(tb, "temporary")
		}
	}

	checkHeapConflict := func(callLabel string, liveVars map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, sp schema.Span) {
		for vName := range liveVars {
			if !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil && ownerSetTouchesHeap(sv.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may structurally mutate container borrowed by active span '%s'", callLabel, vName), sp)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && ownerSetTouchesHeap(tb.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may structurally mutate container borrowed by active temporary span", callLabel), sp)
			}
		}
	}

	checkHeapElemAccessConflict := func(callLabel string, liveVars map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, sp schema.Span) {
		for vName := range liveVars {
			if !initialized[vName] {
				continue
			}
			if sv := spanVars[vName]; sv != nil && sv.isMut && ownerSetTouchesHeap(sv.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may access underlying array while exclusive mutable Span '%s' is active", callLabel, vName), sp)
			}
		}
		for _, tb := range tempBorrows {
			if tb != nil && tb.isMut && ownerSetTouchesHeap(tb.owners) {
				reportOnce(fmt.Sprintf("call to '%s' may access underlying array while exclusive mutable temporary Span is active", callLabel), sp)
			}
		}
	}

	var checkTargetsAgainstBorrows func(
		targets []string,
		hasUnknown bool,
		callLabel string,
		recv *schema.Expr,
		args []*schema.Expr,
		argOffset int,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		sp schema.Span,
		depth int,
	)
	checkTargetsAgainstBorrows = func(
		targets []string,
		hasUnknown bool,
		callLabel string,
		recv *schema.Expr,
		args []*schema.Expr,
		argOffset int,
		liveVars map[string]bool,
		initialized map[string]bool,
		tempBorrows []*spanBorrowInfo,
		sp schema.Span,
		depth int,
	) {
		if depth > 8 {
			return
		}
		capOwnersOf := func(tid string, capName string) map[string]bool {
			k := capName
			if clScope := lex.closureScopeKeys[tid]; clScope != nil {
				if mapped, ok := clScope[capName]; ok && mapped != "" {
					k = mapped
				}
			}
			if o := varOwners[k]; len(o) > 0 {
				return o
			}
			return map[string]bool{"var:" + k: true}
		}
		for _, tid := range targets {
			sum := summaries[tid]
			if sum == nil || strings.HasPrefix(tid, "extern:") {
				hasUnknown = true
				continue
			}
			tOff := c.calleeParamOffset(tid, argOffset)
			argForParam := func(pIdx int) *schema.Expr {
				if tOff == 1 && pIdx == 0 {
					return recv
				}
				ai := pIdx - tOff
				if ai >= 0 && ai < len(args) {
					return args[ai]
				}
				return nil
			}
			if tOff == 1 && recv != nil {
				if sum.structMutatesParam[0] {
					checkActiveConflict("struct_mut", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.elemAccessParam[0] {
					checkActiveConflict("arr_access", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.mutBorrowsParam[0] && exprMayHoldArray(recv) {
					checkActiveConflict("mut_borrow", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.readBorrowsParam[0] && exprMayHoldArray(recv) {
					checkActiveConflict("read_borrow", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for i, a := range args {
				pIdx := i + tOff
				if sum.structMutatesParam[pIdx] {
					checkActiveConflict("struct_mut", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.elemAccessParam[pIdx] {
					checkActiveConflict("arr_access", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.mutBorrowsParam[pIdx] && exprMayHoldArray(a) {
					checkActiveConflict("mut_borrow", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
				if sum.readBorrowsParam[pIdx] && exprMayHoldArray(a) {
					checkActiveConflict("read_borrow", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for capName := range sum.structMutatesCapture {
				checkActiveConflict("struct_mut", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.elemAccessCapture {
				checkActiveConflict("arr_access", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.mutBorrowsCapture {
				checkActiveConflict("mut_borrow", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			for capName := range sum.readBorrowsCapture {
				checkActiveConflict("read_borrow", capOwnersOf(tid, capName), liveVars, initialized, tempBorrows, "", sp)
			}
			globalOwnersOf := func(g string) map[string]bool {
				out := map[string]bool{"global:" + g: true}
				if gl := c.globalByID[g]; gl != nil {
					if hks := c.arrayElemHeapKeys(gl.Type); len(hks) > 0 {
						addHeapKeys(out, hks)
					} else if hasAnyArrayLikeArm(gl.Type) || types.RemoveNullishUnion(gl.Type) == "unknown" {
						out["heap:any"] = true
					}
				} else {
					out["heap:any"] = true
				}
				return out
			}
			for g := range sum.structMutatesGlobal {
				checkActiveConflict("struct_mut", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.elemAccessGlobal {
				checkActiveConflict("arr_access", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.mutBorrowsGlobal {
				checkActiveConflict("mut_borrow", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			for g := range sum.readBorrowsGlobal {
				checkActiveConflict("read_borrow", globalOwnersOf(g), liveVars, initialized, tempBorrows, "", sp)
			}
			if len(sum.mutBorrowsHeapKeys) > 0 {
				checkActiveConflict("mut_borrow", sum.mutBorrowsHeapKeys, liveVars, initialized, tempBorrows, "", sp)
			}
			if len(sum.readBorrowsHeapKeys) > 0 {
				checkActiveConflict("read_borrow", sum.readBorrowsHeapKeys, liveVars, initialized, tempBorrows, "", sp)
			}
			if sum.structMutatesHeap {
				checkHeapConflict(callLabel, liveVars, initialized, tempBorrows, sp)
			}
			if sum.elemAccessHeap {
				checkHeapElemAccessConflict(callLabel, liveVars, initialized, tempBorrows, sp)
			}
			// Check synchronous callback arguments invoked by callee via `callsParam`.
			for pIdx := range sum.callsParam {
				cbArg := argForParam(pIdx)
				if cbArg == nil {
					continue
				}
				cbTargets, cbUnk := resolveFnVal(cbArg)
				cbLive := unionSets(liveVars, exprSpanUses(cbArg))
				checkTargetsAgainstBorrows(cbTargets, cbUnk, callLabel+" callback", nil, nil, 0, cbLive, initialized, tempBorrows, sp, depth+1)
				cbArgParams := sum.callsParamArgParams[pIdx]
				cbHasNonParam := sum.callsParamHasNonParamArg[pIdx]
				for _, cbTid := range cbTargets {
					cbSum := summaries[cbTid]
					if cbSum == nil {
						continue
					}
					for cbArgIdx, callerParamSet := range cbArgParams {
						for outerPIdx := range callerParamSet {
							actualArg := argForParam(outerPIdx)
							if actualArg == nil {
								continue
							}
							if cbSum.structMutatesParam[cbArgIdx] {
								checkActiveConflict("struct_mut", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.elemAccessParam[cbArgIdx] {
								checkActiveConflict("arr_access", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.mutBorrowsParam[cbArgIdx] && exprMayHoldArray(actualArg) {
								checkActiveConflict("mut_borrow", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.readBorrowsParam[cbArgIdx] && exprMayHoldArray(actualArg) {
								checkActiveConflict("read_borrow", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
							}
						}
					}
					cbFn := c.fnByID[cbTid]
					for cbArgIdx := range cbHasNonParam {
						if cbSum.structMutatesParam[cbArgIdx] {
							checkHeapConflict(callLabel+" callback", cbLive, initialized, tempBorrows, sp)
						}
						if cbSum.elemAccessParam[cbArgIdx] {
							checkHeapElemAccessConflict(callLabel+" callback", cbLive, initialized, tempBorrows, sp)
						}
						if cbSum.mutBorrowsParam[cbArgIdx] || cbSum.readBorrowsParam[cbArgIdx] {
							ow := map[string]bool{}
							var hks []string
							if cbFn != nil && cbArgIdx >= 0 && cbArgIdx < len(cbFn.Params) {
								hks = c.arrayElemHeapKeys(cbFn.Params[cbArgIdx].Type)
							}
							if len(hks) == 0 {
								hks = []string{"heap:any"}
							}
							addHeapKeys(ow, hks)
							if cbSum.mutBorrowsParam[cbArgIdx] {
								checkActiveConflict("mut_borrow", ow, cbLive, initialized, tempBorrows, "", sp)
							}
							if cbSum.readBorrowsParam[cbArgIdx] {
								checkActiveConflict("read_borrow", ow, cbLive, initialized, tempBorrows, "", sp)
							}
						}
					}
				}
				if cbUnk {
					for _, callerParamSet := range cbArgParams {
						for outerPIdx := range callerParamSet {
							if actualArg := argForParam(outerPIdx); actualArg != nil {
								if exprMayHoldArray(actualArg) {
									checkActiveConflict("struct_mut", exprOwners(actualArg), cbLive, initialized, tempBorrows, "", sp)
								}
							}
						}
					}
				}
			}
		}
		if hasUnknown {
			if recv != nil {
				if exprMayHoldArray(recv) {
					checkActiveConflict("struct_mut", exprOwners(recv), liveVars, initialized, tempBorrows, "", sp)
				}
			}
			for _, a := range args {
				if a != nil {
					if exprMayHoldArray(a) {
						checkActiveConflict("struct_mut", exprOwners(a), liveVars, initialized, tempBorrows, "", sp)
					}
					if exprIsFnValue(a) {
						cbTargets, cbUnk := resolveFnVal(a)
						cbLive := unionSets(liveVars, exprSpanUses(a))
						checkTargetsAgainstBorrows(cbTargets, cbUnk, callLabel+" callback", nil, nil, 0, cbLive, initialized, tempBorrows, sp, depth+1)
					}
				}
			}
			checkHeapConflict(callLabel, liveVars, initialized, tempBorrows, sp)
		}
	}

	checkSyncHofCallback := func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo) {
		if e == nil || len(e.Args) == 0 || e.Args[0] == nil {
			return
		}
		elemParams, selfParam := syncHofCallbackShape(e.Kind, e.Op)
		if len(elemParams) == 0 && selfParam < 0 {
			return
		}
		hofLive := unionSets(liveAfter, exprSpanUses(e.Args[0]))
		cbTargets, cbUnk := resolveFnVal(e.Args[0])
		checkTargetsAgainstBorrows(cbTargets, cbUnk, e.Op+" callback", nil, nil, 0, hofLive, initialized, tempBorrows, e.Span, 0)
		recv := unwrapBorrowRecv(e.Receiver)
		isLitArr := e.Kind == "arr_op" && recv != nil && (recv.Kind == "array_lit" || recv.Kind == "tuple_lit")
		recvType := ""
		if e.Receiver != nil {
			recvType = e.Receiver.Type
		}
		checkCbParamOnOwners := func(cbSum *fnBorrowSummary, pIdx int, owners map[string]bool) {
			if cbSum == nil || len(owners) == 0 {
				return
			}
			if cbSum.structMutatesParam[pIdx] {
				checkActiveConflict("struct_mut", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.elemAccessParam[pIdx] {
				checkActiveConflict("arr_access", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.mutBorrowsParam[pIdx] {
				checkActiveConflict("mut_borrow", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
			if cbSum.readBorrowsParam[pIdx] {
				checkActiveConflict("read_borrow", owners, hofLive, initialized, tempBorrows, "", e.Span)
			}
		}
		for _, cbTid := range cbTargets {
			cbSum := summaries[cbTid]
			if cbSum == nil {
				continue
			}
			if isLitArr {
				for _, pIdx := range elemParams {
					for _, elArg := range recv.Args {
						checkCbParamOnOwners(cbSum, pIdx, exprOwners(elArg))
					}
				}
			} else {
				cbFn := c.fnByID[cbTid]
				for _, pIdx := range elemParams {
					if !cbSum.structMutatesParam[pIdx] && !cbSum.elemAccessParam[pIdx] && !cbSum.mutBorrowsParam[pIdx] && !cbSum.readBorrowsParam[pIdx] {
						continue
					}
					var hks []string
					for _, elT := range syncHofElemTypesForParam(e.Kind, e.Op, recvType, pIdx) {
						hks = append(hks, c.arrayElemHeapKeys(elT)...)
					}
					if len(hks) == 0 && cbFn != nil && pIdx >= 0 && pIdx < len(cbFn.Params) {
						hks = c.arrayElemHeapKeys(cbFn.Params[pIdx].Type)
					}
					if len(hks) == 0 {
						hks = []string{"heap:any"}
					}
					ow := map[string]bool{}
					addHeapKeys(ow, hks)
					checkCbParamOnOwners(cbSum, pIdx, ow)
				}
			}
			if e.Kind == "arr_op" && (e.Op == "reduce" || e.Op == "reduceRight") && len(e.Args) >= 2 && e.Args[1] != nil {
				checkCbParamOnOwners(cbSum, 0, exprOwners(e.Args[1]))
			}
			if selfParam >= 0 && e.Receiver != nil {
				checkCbParamOnOwners(cbSum, selfParam, exprOwners(e.Receiver))
			}
		}
		if cbUnk {
			if isLitArr {
				for _, elArg := range recv.Args {
					if elArg != nil && exprMayHoldArray(elArg) {
						checkActiveConflict("struct_mut", exprOwners(elArg), hofLive, initialized, tempBorrows, "", e.Span)
					}
				}
			}
			if selfParam >= 0 && e.Receiver != nil && exprMayHoldArray(e.Receiver) {
				checkActiveConflict("struct_mut", exprOwners(e.Receiver), hofLive, initialized, tempBorrows, "", e.Span)
			}
		}
	}

	var curThrowLive map[string]bool
	var checkExprReborrow func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string, allowSelfReborrow bool)
	checkExpr := func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string) {
		checkExprReborrow(e, liveAfter, initialized, tempBorrows, expectedType, false)
	}
	checkExprReborrow = func(e *schema.Expr, liveAfter map[string]bool, initialized map[string]bool, tempBorrows []*spanBorrowInfo, expectedType string, allowSelfReborrow bool) {
		if e == nil {
			return
		}
		switch e.Kind {
		case "binary":
			liveForLeft := unionSets(liveAfter, exprSpanUses(e.Right))
			if e.Op == "||" || e.Op == "&&" {
				checkExprReborrow(e.Left, liveForLeft, initialized, tempBorrows, expectedType, allowSelfReborrow)
				checkExprReborrow(e.Right, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
			} else {
				checkExpr(e.Left, liveForLeft, initialized, tempBorrows, "")
				checkExpr(e.Right, liveAfter, initialized, tempBorrows, "")
			}
		case "nullish":
			liveForLeft := unionSets(liveAfter, exprSpanUses(e.Right))
			checkExprReborrow(e.Left, liveForLeft, initialized, tempBorrows, expectedType, allowSelfReborrow)
			checkExprReborrow(e.Right, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
		case "unary":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
			if (e.Op == "++" || e.Op == "--") && e.Left != nil {
				if e.Left.Kind == "arr_op" && e.Left.Op == "length" {
					checkActiveConflict("struct_mut", exprOwners(e.Left.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				} else if e.Left.Kind == "prop_get" || e.Left.Kind == "opt_prop" {
					if e.Left.Name == "length" && e.Left.Receiver != nil && hasAnyArrayLikeArm(e.Left.Receiver.Type) {
						checkActiveConflict("struct_mut", exprOwners(e.Left.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
					}
					if setTargets, setUnk := c.resolveAccessorTargets(e.Left, "setter"); len(setTargets) > 0 || setUnk {
						checkTargetsAgainstBorrows(setTargets, setUnk, "set "+e.Left.Name, e.Left.Receiver, nil, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
					}
				}
			}
		case "typeof", "instanceof", "convert":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
		case "spread":
			checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
			if e.Left != nil && hasAnyArrayLikeArm(e.Left.Type) {
				checkActiveConflict("arr_access", exprOwners(e.Left), liveAfter, initialized, tempBorrows, "", e.Span)
			}
		case "cast", "non_null":
			nextExp := expectedType
			if nextExp == "" && e.Kind == "cast" && types.SpanTypeHasAny(e.Type) && (e.Left == nil || !types.SpanTypeHasAny(e.Left.Type)) {
				nextExp = e.Type
			}
			checkExprReborrow(e.Left, liveAfter, initialized, tempBorrows, nextExp, allowSelfReborrow)
		case "ternary":
			liveForCond := unionSets(liveAfter, unionSets(exprSpanUses(e.Then), exprSpanUses(e.Else)))
			checkExpr(e.Cond, liveForCond, initialized, tempBorrows, "")
			checkExprReborrow(e.Then, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
			checkExprReborrow(e.Else, liveAfter, initialized, tempBorrows, expectedType, allowSelfReborrow)
		case "seq":
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				exp := ""
				reborrow := false
				if i == len(e.Args)-1 {
					exp = expectedType
					reborrow = allowSelfReborrow
				}
				checkExprReborrow(a, rem, initialized, tempBorrows, exp, reborrow)
			}
		case "assign":
			checkExpr(e.Left, unionSets(liveAfter, exprSpanUses(e.Right)), initialized, tempBorrows, "")
			tgt := ""
			rhsLive := liveAfter
			isLocalOrOwnEnv := e.Left != nil && (e.Left.Kind == "local" || (e.Left.Kind == "env_var" && e.Left.EnvDepth == 0))
			isOuterEnv := e.Left != nil && e.Left.Kind == "env_var" && e.Left.EnvDepth > 0
			lKey := ""
			if e.Left != nil {
				tgt = e.Left.Type
				lKey = lex.varKeyOfExpr(e.Left)
				if e.Op == "=" && (isLocalOrOwnEnv || isOuterEnv) && spanVars[lKey] != nil {
					isDirectSafeRebind := func(rhs *schema.Expr) bool {
						if rhs == nil || (rhs.Kind != "read_span" && rhs.Kind != "mut_span" && rhs.Kind != "string_view") {
							return false
						}
						if exprMayThrow(rhs.Receiver) || exprMayThrow(rhs.Left) {
							return false
						}
						for _, a := range rhs.Args {
							if exprMayThrow(a) {
								return false
							}
						}
						return true
					}
					if !(curThrowLive[lKey] && exprMayThrow(e.Right) && !isDirectSafeRebind(e.Right)) {
						rhsLive = copyStringBoolMap(liveAfter)
						delete(rhsLive, lKey)
					}
				}
			}
			checkExpr(e.Right, rhsLive, initialized, tempBorrows, tgt)
			if isOuterEnv && e.Right != nil && (types.SpanTypeHasAny(e.Left.Type) || types.SpanTypeHasAny(e.Right.Type)) {
				if info, ok := exprSpanInfo(e.Right, e.Left.Type); ok {
					_, innerFnIDs := c.ResolveEnvVarOwnerFrame(hf.ID, e.Left.EnvDepth, nil)
					escaped := false
					for ow := range info.owners {
						for _, innerID := range innerFnIDs {
							if strings.HasPrefix(ow, "alloc:"+innerID+":") || strings.HasPrefix(ow, "span_param:"+innerID+":") {
								emitEscape(fmt.Sprintf("cannot store borrow of closure-local container into outer variable '%s'", e.Left.Name), e.Span)
								escaped = true
								break
							}
						}
						if escaped {
							break
						}
					}
				}
			}
			if (isLocalOrOwnEnv || isOuterEnv) && spanVars[lKey] != nil {
				initialized[lKey] = true
			}
		case "read_span":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			checkActiveConflict("read_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
		case "string_view":
			if types.SpanTypeHasAny(e.Type) {
				checkExpr(e.Left, liveAfter, initialized, tempBorrows, "")
				checkActiveConflict("read_borrow", exprOwners(e.Left), liveAfter, initialized, tempBorrows, "", e.Span)
			} else {
				liveForRecv := copyStringBoolMap(liveAfter)
				if e.Left != nil {
					liveForRecv = unionSets(liveForRecv, exprSpanUses(e.Left))
				}
				for _, a := range e.Args {
					liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
				}
				checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
				if e.Left != nil {
					rem := copyStringBoolMap(liveAfter)
					for _, a := range e.Args {
						rem = unionSets(rem, exprSpanUses(a))
					}
					checkExpr(e.Left, rem, initialized, tempBorrows, "")
				}
				for i, a := range e.Args {
					rem := copyStringBoolMap(liveAfter)
					for j := i + 1; j < len(e.Args); j++ {
						rem = unionSets(rem, exprSpanUses(e.Args[j]))
					}
					checkExpr(a, rem, initialized, tempBorrows, "")
				}
			}
		case "mut_span":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			checkActiveConflict("mut_borrow", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
		case "arr_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if isStructuralArrayMutOp(e.Op) {
				checkActiveConflict("struct_mut", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
			} else if e.Op != "length" {
				arrAccessLive := liveAfter
				if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 && e.Args[0] != nil {
					arrAccessLive = unionSets(liveAfter, exprSpanUses(e.Args[0]))
				}
				checkActiveConflict("arr_access", exprOwners(e.Receiver), arrAccessLive, initialized, tempBorrows, "", e.Span)
			}
			if e.Op == "concat" {
				for _, a := range e.Args {
					if a != nil && (hasAnyArrayLikeArm(a.Type) || types.RemoveNullishUnion(a.Type) == "unknown") {
						checkActiveConflict("arr_access", exprOwners(a), liveAfter, initialized, tempBorrows, "", e.Span)
					}
				}
			}
			if isSyncHofArrayOp(e.Op) && len(e.Args) > 0 && e.Args[0] != nil {
				checkSyncHofCallback(e, liveAfter, initialized, tempBorrows)
			}
		case "map_op", "set_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if e.Op == "forEach" && len(e.Args) > 0 && e.Args[0] != nil {
				checkSyncHofCallback(e, liveAfter, initialized, tempBorrows)
			}
		case "prop_set":
			liveForRecv := unionSets(liveAfter, exprSpanUses(e.Right))
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			if e.Op != "" && e.Op != "=" {
				if getTargets, getUnk := c.resolveAccessorTargets(e, "getter"); len(getTargets) > 0 || getUnk {
					checkTargetsAgainstBorrows(getTargets, getUnk, "get "+e.Name, e.Receiver, nil, 1, liveForRecv, initialized, tempBorrows, e.Span, 0)
				}
			}
			checkExpr(e.Right, liveAfter, initialized, tempBorrows, "")
			if e.Name == "length" && e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("struct_mut", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
			if accTargets, accUnk := c.resolveAccessorTargets(e, "setter"); len(accTargets) > 0 || accUnk {
				var setArgs []*schema.Expr
				if e.Right != nil {
					setArgs = []*schema.Expr{e.Right}
				}
				checkTargetsAgainstBorrows(accTargets, accUnk, "set "+e.Name, e.Receiver, setArgs, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
			}
		case "elem_set":
			rhs := schema.AssignRHS(e)
			liveForRecv := unionSets(liveAfter, exprSpanUses(rhs))
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			recvSpanUses := exprSpanUses(e.Receiver)
			subTempBorrows := tempBorrows
			if e.Receiver != nil && types.SpanTypeHasAny(e.Receiver.Type) {
				directRecvKey := ""
				curRecv := e.Receiver
				for curRecv != nil && (curRecv.Kind == "non_null" || curRecv.Kind == "cast") {
					curRecv = curRecv.Left
				}
				if curRecv != nil && (curRecv.Kind == "local" || curRecv.Kind == "env_var") {
					if k := lex.varKeyOfExpr(curRecv); spanVars[k] != nil {
						directRecvKey = k
					}
				}
				if info, ok := exprSpanInfo(e.Receiver, e.Receiver.Type); ok {
					tb := &spanBorrowInfo{
						owners:   info.owners,
						isMut:    info.isMut,
						heapKeys: info.heapKeys,
						varKey:   directRecvKey,
						span:     e.Receiver.Span,
					}
					subTempBorrows = append(append([]*spanBorrowInfo(nil), tempBorrows...), tb)
				}
			}
			for i, a := range e.Args {
				rem := unionSets(liveAfter, recvSpanUses)
				if e.Right != nil {
					rem = unionSets(rem, exprSpanUses(e.Right))
				}
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, subTempBorrows, "")
			}
			if e.Right != nil {
				checkExpr(e.Right, unionSets(liveAfter, recvSpanUses), initialized, subTempBorrows, "")
			}
			// Direct element write through underlying array conflicts with active exclusive mutable Span<T>
			// (while remaining allowed during ReadSpan<T> per ADR-0020 serial element write visibility).
			if e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("arr_access", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
		case "elem_get", "opt_elem":
			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			recvSpanUses := exprSpanUses(e.Receiver)
			subTempBorrows := tempBorrows
			if e.Receiver != nil && types.SpanTypeHasAny(e.Receiver.Type) {
				directRecvKey := ""
				curRecv := e.Receiver
				for curRecv != nil && (curRecv.Kind == "non_null" || curRecv.Kind == "cast") {
					curRecv = curRecv.Left
				}
				if curRecv != nil && (curRecv.Kind == "local" || curRecv.Kind == "env_var") {
					if k := lex.varKeyOfExpr(curRecv); spanVars[k] != nil {
						directRecvKey = k
					}
				}
				if info, ok := exprSpanInfo(e.Receiver, e.Receiver.Type); ok {
					tb := &spanBorrowInfo{
						owners:   info.owners,
						isMut:    info.isMut,
						heapKeys: info.heapKeys,
						varKey:   directRecvKey,
						span:     e.Receiver.Span,
					}
					subTempBorrows = append(append([]*spanBorrowInfo(nil), tempBorrows...), tb)
				}
			}
			for i, a := range e.Args {
				rem := unionSets(liveAfter, recvSpanUses)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, subTempBorrows, "")
			}
			if e.Receiver != nil {
				if hasAnyArrayLikeArm(e.Receiver.Type) {
					checkActiveConflict("arr_access", exprOwners(e.Receiver), liveAfter, initialized, tempBorrows, "", e.Span)
				}
			}
		case "prop_get", "opt_prop", "math_op", "str_op":
			liveForRecv := copyStringBoolMap(liveAfter)
			if e.Left != nil {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(e.Left))
			}
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")
			if e.Left != nil {
				rem := copyStringBoolMap(liveAfter)
				for _, a := range e.Args {
					rem = unionSets(rem, exprSpanUses(a))
				}
				checkExpr(e.Left, rem, initialized, tempBorrows, "")
			}
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
			if e.Kind == "prop_get" || e.Kind == "opt_prop" {
				if accTargets, accUnk := c.resolveAccessorTargets(e, "getter"); len(accTargets) > 0 || accUnk {
					checkTargetsAgainstBorrows(accTargets, accUnk, "get "+e.Name, e.Receiver, nil, 1, liveAfter, initialized, tempBorrows, e.Span, 0)
				}
			}
		case "array_lit", "tuple_lit":
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				checkExpr(a, rem, initialized, tempBorrows, "")
			}
		case "object_lit":
			for i, p := range e.Props {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Props); j++ {
					rem = unionSets(rem, exprSpanUses(e.Props[j].Value))
				}
				checkExpr(p.Value, rem, initialized, tempBorrows, "")
			}
		case "call", "method_call", "super_method", "call_indirect", "opt_call", "new", "super_ctor":
			var targets []string
			var hasUnk bool
			argOffset := 0
			callLabel := e.Name
			if e.Kind == "call_indirect" || e.Kind == "opt_call" {
				targets, hasUnk = resolveFnVal(e.Receiver)
				if callLabel == "" {
					callLabel = "indirect call"
				}
			} else {
				targets, hasUnk = c.resolveCallTargets(e)
				if e.Kind == "method_call" || e.Kind == "super_method" || e.Kind == "new" || e.Kind == "super_ctor" {
					argOffset = 1
				}
				if callLabel == "" {
					callLabel = e.Target
				}
				// Builtin `new Map()` / `new Set()` have no user constructor and do not mutate arbitrary heap arrays.
				if e.Kind == "new" && hasUnk && (strings.HasPrefix(e.Type, "Map<") || strings.HasPrefix(e.Type, "Set<")) {
					hasUnk = false
				}
			}
			var singleCallee *schema.Function
			if len(targets) == 1 && !hasUnk {
				singleCallee = c.fnByID[targets[0]]
			}
			var indirectParamTypes []string
			if (e.Kind == "call_indirect" || e.Kind == "opt_call") && e.Receiver != nil {
				if ps, _, ok := types.ParseFnSigType(types.RemoveNullishUnion(e.Receiver.Type)); ok {
					indirectParamTypes = ps
				}
			}

			liveForRecv := copyStringBoolMap(liveAfter)
			for _, a := range e.Args {
				liveForRecv = unionSets(liveForRecv, exprSpanUses(a))
			}
			checkExpr(e.Receiver, liveForRecv, initialized, tempBorrows, "")

			callTemps := append([]*spanBorrowInfo(nil), tempBorrows...)
			var callArrArgs []map[string]bool
			type callFnSpanCap struct {
				caps map[string]bool
				span schema.Span
			}
			var callFnArgs []callFnSpanCap
			collectSpanCapsFromTargets := func(tids []string) map[string]bool {
				out := map[string]bool{}
				for _, tid := range tids {
					clScope := lex.closureScopeKeys[tid]
					mapKey := func(name string) string {
						if mapped, ok := clScope[name]; ok && mapped != "" {
							return mapped
						}
						return name
					}
					if sum := summaries[tid]; sum != nil {
						for cn := range sum.usesSpanCapture {
							k := mapKey(cn)
							if spanVars[k] != nil {
								out[k] = true
							}
						}
					}
					for _, capVar := range transitiveCaptures[tid] {
						k := mapKey(capVar.Name)
						if spanVars[k] != nil {
							out[k] = true
						}
					}
				}
				return out
			}
			unwrapDirectSpanVar := func(ex *schema.Expr) (string, bool) {
				cur := ex
				for cur != nil && (cur.Kind == "non_null" || cur.Kind == "cast") {
					cur = cur.Left
				}
				if cur != nil && (cur.Kind == "local" || cur.Kind == "env_var") {
					k := lex.varKeyOfExpr(cur)
					if spanVars[k] != nil {
						return k, true
					}
				}
				return "", false
			}
			if e.Receiver != nil {
				if exprMayHoldArray(e.Receiver) {
					callArrArgs = append(callArrArgs, exprOwners(e.Receiver))
				}
			}
			checkMutSpanAgainstArrArgs := func(owners map[string]bool, sp schema.Span) {
				for _, arrOwners := range callArrArgs {
					if c.ownersOverlap(owners, arrOwners) {
						reportOnce("cannot pass exclusive mutable Span alongside an alias to its underlying array", sp)
						return
					}
				}
			}
			callLive := copyStringBoolMap(liveAfter)
			if e.Kind == "call_indirect" || e.Kind == "opt_call" {
				callLive = unionSets(callLive, exprSpanUses(e.Receiver))
			}
			for i, a := range e.Args {
				rem := copyStringBoolMap(liveAfter)
				for j := i + 1; j < len(e.Args); j++ {
					rem = unionSets(rem, exprSpanUses(e.Args[j]))
				}
				paramT := ""
				if singleCallee != nil {
					pOff := c.calleeParamOffset(singleCallee.ID, argOffset)
					if i+pOff < len(singleCallee.Params) {
						paramT = singleCallee.Params[i+pOff].Type
					}
				} else if len(targets) > 0 {
					for _, tid := range targets {
						pOff := c.calleeParamOffset(tid, argOffset)
						if cf := c.fnByID[tid]; cf != nil && i+pOff < len(cf.Params) {
							pt := cf.Params[i+pOff].Type
							if types.SpanTypeHasAny(pt) {
								if paramT == "" || types.SpanTypeIsMut(pt) {
									paramT = pt
								}
							}
						}
					}
				} else if i < len(indirectParamTypes) {
					paramT = indirectParamTypes[i]
				}
				if a != nil && exprIsFnValue(a) {
					callLive = unionSets(callLive, exprSpanUses(a))
					cbTargets, _ := resolveFnVal(a)
					if caps := collectSpanCapsFromTargets(cbTargets); len(caps) > 0 {
						callFnArgs = append(callFnArgs, callFnSpanCap{caps: caps, span: a.Span})
					}
				}
				if directKey, isDirectSpanVar := unwrapDirectSpanVar(a); isDirectSpanVar {
					checkExpr(a, rem, initialized, callTemps, "")
					if info, ok := exprSpanInfo(a, paramT); ok {
						argIsMut := info.isMut
						if types.SpanTypeHasAny(paramT) {
							argIsMut = types.SpanTypeIsMut(paramT)
						}
						argInfo := &spanBorrowInfo{owners: info.owners, isMut: argIsMut, span: a.Span}
						if argIsMut {
							checkActiveConflict("mut_borrow", argInfo.owners, rem, initialized, callTemps, directKey, a.Span)
							checkMutSpanAgainstArrArgs(argInfo.owners, a.Span)
						} else {
							checkActiveConflict("read_borrow", argInfo.owners, rem, initialized, callTemps, directKey, a.Span)
						}
						for _, tid := range targets {
							clScope := lex.closureScopeKeys[tid]
							for _, capVar := range transitiveCaptures[tid] {
								ck := capVar.Name
								if mapped, ok := clScope[capVar.Name]; ok && mapped != "" {
									ck = mapped
								}
								if ck == directKey && (argIsMut || spanVars[directKey].isMut) {
									reportOnce(fmt.Sprintf("cannot pass span '%s' to closure that also captures it", capVar.Name), a.Span)
									break
								}
							}
						}
						callTemps = append(callTemps, argInfo)
					}
				} else {
					checkExprReborrow(a, rem, initialized, callTemps, paramT, true)
					if info, ok := exprSpanInfo(a, paramT); ok {
						argIsMut := info.isMut
						if types.SpanTypeHasAny(paramT) {
							argIsMut = types.SpanTypeIsMut(paramT)
						}
						argInfo := &spanBorrowInfo{owners: info.owners, isMut: argIsMut, span: a.Span}
						if argIsMut {
							checkMutSpanAgainstArrArgs(argInfo.owners, a.Span)
						}
						callTemps = append(callTemps, argInfo)
					} else if exprMayHoldArray(a) {
						arrO := exprOwners(a)
						checkActiveConflict("arr_access", arrO, map[string]bool{}, initialized, callTemps, "", a.Span)
						callArrArgs = append(callArrArgs, arrO)
					}
				}
			}
			// Enforce mutual exclusion for sibling callable arguments (and direct closure callees)
			// capturing exclusive mutable Span<T> against span args, array args, and other callables.
			if calleeCaps := collectSpanCapsFromTargets(targets); len(calleeCaps) > 0 {
				callFnArgs = append(callFnArgs, callFnSpanCap{caps: calleeCaps, span: e.Span})
			}
			for fi, fa := range callFnArgs {
				for capName := range fa.caps {
					sv := spanVars[capName]
					if sv == nil {
						continue
					}
					for _, tb := range callTemps {
						if tb != nil && c.ownersOverlap(sv.owners, tb.owners) && (sv.isMut || tb.isMut) {
							reportOnce(fmt.Sprintf("cannot pass span alongside callable capturing overlapping exclusive mutable Span '%s'", capName), fa.span)
						}
					}
					if sv.isMut {
						for _, arrO := range callArrArgs {
							if c.ownersOverlap(sv.owners, arrO) {
								reportOnce(fmt.Sprintf("cannot pass underlying array alongside callable capturing exclusive mutable Span '%s'", capName), fa.span)
							}
						}
					}
					for fj := fi + 1; fj < len(callFnArgs); fj++ {
						for capB := range callFnArgs[fj].caps {
							svB := spanVars[capB]
							if svB != nil && c.ownersOverlap(sv.owners, svB.owners) && (sv.isMut || svB.isMut) {
								reportOnce(fmt.Sprintf("cannot pass multiple callables capturing overlapping exclusive mutable Span '%s'", capName), callFnArgs[fj].span)
							}
						}
					}
				}
			}

			checkTargetsAgainstBorrows(targets, hasUnk, callLabel, e.Receiver, e.Args, argOffset, callLive, initialized, callTemps, e.Span, 0)
		}

		isShortCircuit := e.Kind == "binary" && (e.Op == "||" || e.Op == "&&")
		if types.SpanTypeHasAny(expectedType) && e.Kind != "read_span" && e.Kind != "mut_span" && e.Kind != "string_view" && e.Kind != "ternary" && e.Kind != "nullish" && !isShortCircuit && e.Kind != "seq" && e.Kind != "cast" && e.Kind != "non_null" {
			isArr := hasAnyArrayLikeArm(e.Type)
			_, isSpanExpr := exprSpanInfo(e, expectedType)
			if isArr || isSpanExpr {
				selfKey := ""
				if allowSelfReborrow && (e.Kind == "local" || e.Kind == "env_var") {
					if k := lex.varKeyOfExpr(e); spanVars[k] != nil {
						selfKey = k
					}
				}
				if types.SpanTypeIsMut(expectedType) {
					checkActiveConflict("mut_borrow", exprOwners(e), liveAfter, initialized, tempBorrows, selfKey, e.Span)
				} else {
					checkActiveConflict("read_borrow", exprOwners(e), liveAfter, initialized, tempBorrows, selfKey, e.Span)
				}
			}
		}
	}

	var checkStmt func(st *schema.Stmt, initialized map[string]bool)
	var checkStmts func(stmts []schema.Stmt, initialized map[string]bool)
	checkStmts = func(stmts []schema.Stmt, initialized map[string]bool) {
		for i := range stmts {
			checkStmt(&stmts[i], initialized)
		}
	}
	checkStmt = func(st *schema.Stmt, initialized map[string]bool) {
		if st == nil {
			return
		}
		prevThrowLive := curThrowLive
		curThrowLive = throwLiveStmt[st]
		defer func() { curThrowLive = prevThrowLive }()
		la := liveAfterStmt[st]
		if la == nil {
			la = map[string]bool{}
		}
		lac := liveAfterCond[st]
		if lac == nil {
			lac = la
		}
		switch st.Kind {
		case "var":
			checkExpr(st.Expr, la, initialized, nil, st.Type)
			stKey := lex.varKeyOfStmt(st)
			if spanVars[stKey] != nil {
				initialized[stKey] = true
			}
		case "expr", "return", "throw":
			checkExpr(st.Expr, la, initialized, nil, "")
		case "block", "labeled":
			checkStmts(st.Body, initialized)
		case "if":
			checkExpr(st.Cond, lac, initialized, nil, "")
			thenInit := copyStringBoolMap(initialized)
			elseInit := copyStringBoolMap(initialized)
			checkStmts(st.Then, thenInit)
			checkStmts(st.Else, elseInit)
			for k := range thenInit {
				initialized[k] = true
			}
			for k := range elseInit {
				initialized[k] = true
			}
		case "while":
			checkExpr(st.Cond, lac, initialized, nil, "")
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
		case "do_while":
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
			checkExpr(st.Cond, lac, initialized, nil, "")
		case "for":
			if st.Init != nil {
				checkStmt(st.Init, initialized)
			}
			checkExpr(st.Cond, lac, initialized, nil, "")
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
			checkExpr(st.Update, la, initialized, nil, "")
		case "for_of", "ecs_for_query":
			checkExpr(st.Expr, lac, initialized, nil, "")
			if st.Kind == "for_of" && st.Expr != nil {
				if exprMayHoldArray(st.Expr) {
					checkActiveConflict("arr_access", exprOwners(st.Expr), lac, initialized, nil, "", st.Span)
				}
			}
			bodyInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, bodyInit)
			for k := range bodyInit {
				initialized[k] = true
			}
		case "switch":
			checkExpr(st.Expr, lac, initialized, nil, "")
			mergedInit := copyStringBoolMap(initialized)
			for ci := range st.Cases {
				checkExpr(st.Cases[ci].Test, lac, initialized, nil, "")
				caseInit := copyStringBoolMap(initialized)
				checkStmts(st.Cases[ci].Body, caseInit)
				for k := range caseInit {
					mergedInit[k] = true
				}
			}
			for k := range mergedInit {
				initialized[k] = true
			}
		case "try":
			tryInit := copyStringBoolMap(initialized)
			checkStmts(st.Body, tryInit)
			for k := range tryInit {
				initialized[k] = true
			}
			if st.HasCatch {
				catchInit := copyStringBoolMap(initialized)
				checkStmts(st.CatchBody, catchInit)
				for k := range catchInit {
					initialized[k] = true
				}
			}
			checkStmts(st.Finally, initialized)
		}
	}

	initMap := map[string]bool{}
	for _, p := range hf.Params {
		if spanVars[p.Name] != nil {
			initMap[p.Name] = true
		}
	}
	for _, capVar := range transitiveCaptures[hf.ID] {
		if spanVars[capVar.Name] != nil {
			initMap[capVar.Name] = true
		}
	}
	checkStmts(hf.Body, initMap)
}
