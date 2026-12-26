// SPDX-License-Identifier: Apache-2.0
// TSFGHIR2 binary writer: deduplicated sorted UTF-8 string pool, 4-byte aligned sections, SHA-256 sealing, and top-level encoders.
package binhir

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

type spanKey struct {
	fileStr   uint32
	start     int32
	end       int32
	startLine int32
	startCol  int32
	endLine   int32
	endCol    int32
}

type encoder struct {
	// Provisional string pool (index 0 is always ""); sorted and remapped before serialization.
	strIndex map[string]uint32
	strings  []string

	spanIndex map[spanKey]uint32
	spans     []spanRec
	diags     []diagRec
	types     []typeDeclRec
	globals   []globalRec
	modules   []moduleRec
	functions []functionRec
	stmts     []stmtRec
	exprs     []exprRec
	program   []programRec

	strRefs     []uint32
	kvPairs     []kvPairRec
	fields      []fieldRec
	methods     []methodSlotRec
	params      []paramRec
	captures    []captureRec
	ecsSystems  []ecsSystemRec
	ecsAccesses []ecsQueryParamRec
	ecsFilters  []ecsFilterCompRec
	gpuKernels  []gpuKernelRec
	gpuBindings []gpuBindingRec
	gpuShared   []gpuSharedRec
	switchCases []switchCaseRec
	objProps    []objPropRec
	stmtRefs      []uint32
	exprRefs      []uint32
	codeUnits     []uint16
	ecsSystemsV3  []ecsSystemV3Rec
	fieldMetas    []fieldMetaRec
	fnMetas       []fnMetaRec
	unionVariants []unionVariantRec
	exprTypeArgs  []exprTypeArgsRec
}

func newEncoder() *encoder {
	return &encoder{
		strIndex:  map[string]uint32{"": 0},
		strings:   []string{""},
		spanIndex: make(map[spanKey]uint32, 64),
	}
}

func (e *encoder) intern(s string) uint32 {
	if s == "" {
		return 0
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if id, ok := e.strIndex[s]; ok {
		return id
	}
	id := uint32(len(e.strings))
	e.strIndex[s] = id
	e.strings = append(e.strings, s)
	return id
}

func (e *encoder) encodeSpan(sp schema.Span) uint32 {
	if sp == (schema.Span{}) {
		return InvalidID
	}
	key := spanKey{
		fileStr:   e.intern(sp.File),
		start:     int32(sp.Start),
		end:       int32(sp.End),
		startLine: int32(sp.StartLine),
		startCol:  int32(sp.StartCol),
		endLine:   int32(sp.EndLine),
		endCol:    int32(sp.EndCol),
	}
	if id, ok := e.spanIndex[key]; ok {
		return id
	}
	id := uint32(len(e.spans))
	e.spanIndex[key] = id
	e.spans = append(e.spans, spanRec(key))
	return id
}

func (e *encoder) encodeStrSlice(vals []string) (uint32, uint32) {
	if len(vals) == 0 {
		return 0, 0
	}
	first := uint32(len(e.strRefs))
	for _, s := range vals {
		e.strRefs = append(e.strRefs, e.intern(s))
	}
	return first, uint32(len(vals))
}

func (e *encoder) encodeKvMap(m map[string]string) (uint32, uint32) {
	if len(m) == 0 {
		return 0, 0
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	first := uint32(len(e.kvPairs))
	for _, k := range keys {
		e.kvPairs = append(e.kvPairs, kvPairRec{
			keyStr: e.intern(k),
			valStr: e.intern(m[k]),
		})
	}
	return first, uint32(len(keys))
}

func (e *encoder) encodeDiagnostics(diags []schema.Diagnostic) {
	for _, d := range diags {
		e.diags = append(e.diags, diagRec{
			codeStr:      e.intern(d.Code),
			ruleStr:      e.intern(d.RuleID),
			phaseStr:     e.intern(d.Phase),
			severityStr:  e.intern(d.Severity),
			messageStr:   e.intern(d.Message),
			spanID:       e.encodeSpan(d.Span),
			upstreamCode: d.UpstreamCode,
			phaseU8:      encodeDiagPhase(d.Phase),
			severityU8:   encodeDiagSeverity(d.Severity),
		})
	}
}

// EncodeResponse encodes a canonical schema.Response (`status`, `program`, `diagnostics`) into TSFGHIR2 binary bytes.
func EncodeResponse(resp schema.Response) ([]byte, error) {
	e := newEncoder()
	var hdrFlags uint64

	diags := resp.Diagnostics
	if len(diags) == 0 && resp.Program != nil && len(resp.Program.Diagnostics) > 0 {
		diags = resp.Program.Diagnostics
	}
	e.encodeDiagnostics(diags)

	if resp.Status != "ok" || resp.Program == nil {
		hdrFlags |= FlagHasErrorDiags
	}
	if resp.Program != nil && resp.Status == "ok" {
		if err := e.encodeProgram(resp.Program); err != nil {
			return nil, err
		}
	}
	return e.finish(hdrFlags)
}

// EncodeProgram encodes a valid schema.Program directly into TSFGHIR2 binary bytes.
func EncodeProgram(prog *schema.Program) ([]byte, error) {
	if prog == nil {
		return nil, fmt.Errorf("binhir: program is nil")
	}
	return EncodeResponse(schema.Response{
		Status:      "ok",
		Program:     prog,
		Diagnostics: prog.Diagnostics,
	})
}

func (e *encoder) encodeProgram(p *schema.Program) error {
	initFirst, initCount := e.encodeStrSlice(p.InitOrder)
	expFirst, expCount := e.encodeKvMap(p.Exports)

	for i := range p.Modules {
		e.encodeModule(&p.Modules[i])
	}
	for i := range p.Types {
		if err := e.encodeTypeDecl(&p.Types[i]); err != nil {
			return err
		}
	}
	for i := range p.Globals {
		if err := e.encodeGlobal(&p.Globals[i]); err != nil {
			return err
		}
	}
	for i := range p.Functions {
		if err := e.encodeFunction(&p.Functions[i]); err != nil {
			return err
		}
	}

	e.program = []programRec{{
		schemaVersionStr:    e.intern(p.SchemaVersion),
		targetStr:           e.intern(p.Target),
		rootFileStr:         e.intern(p.RootFile),
		initOrderFirst:      initFirst,
		initOrderCount:      initCount,
		exportsFirst:        expFirst,
		exportsCount:        expCount,
		staticSchemaKeyStr:  e.intern(p.StaticSchemaKey),
		staticSchemaHashStr: e.intern(p.StaticSchemaHash),
		abiHashStr:          e.intern(p.AbiHash),
		reserved:            0,
	}}
	return nil
}

// sortAndRemapStrings sorts strings[1:] lexicographically (keeping index 0 == "")
// and remaps every string ID across all section tables for 100% deterministic output.
func (e *encoder) sortAndRemapStrings() {
	n := len(e.strings)
	if n <= 2 {
		return
	}
	order := make([]uint32, n-1)
	for i := range order {
		order[i] = uint32(i + 1)
	}
	sort.Slice(order, func(i, j int) bool {
		return e.strings[order[i]] < e.strings[order[j]]
	})
	remap := make([]uint32, n)
	sorted := make([]string, n)
	sorted[0] = ""
	remap[0] = 0
	for newIdx, oldID := range order {
		newID := uint32(newIdx + 1)
		sorted[newID] = e.strings[oldID]
		remap[oldID] = newID
	}
	e.strings = sorted

	m := func(id uint32) uint32 { return remap[id] }
	for i := range e.spans {
		e.spans[i].fileStr = m(e.spans[i].fileStr)
	}
	for i := range e.diags {
		d := &e.diags[i]
		d.codeStr, d.ruleStr, d.phaseStr, d.severityStr, d.messageStr = m(d.codeStr), m(d.ruleStr), m(d.phaseStr), m(d.severityStr), m(d.messageStr)
	}
	for i := range e.strRefs {
		e.strRefs[i] = m(e.strRefs[i])
	}
	for i := range e.kvPairs {
		e.kvPairs[i].keyStr = m(e.kvPairs[i].keyStr)
		e.kvPairs[i].valStr = m(e.kvPairs[i].valStr)
	}
	for i := range e.fields {
		e.fields[i].nameStr = m(e.fields[i].nameStr)
		e.fields[i].typeStr = m(e.fields[i].typeStr)
	}
	for i := range e.methods {
		ms := &e.methods[i]
		ms.nameStr, ms.functionIDStr, ms.kindStr, ms.returnTypeStr = m(ms.nameStr), m(ms.functionIDStr), m(ms.kindStr), m(ms.returnTypeStr)
	}
	for i := range e.types {
		td := &e.types[i]
		td.idStr, td.nameStr, td.kindStr, td.modulePathStr = m(td.idStr), m(td.nameStr), m(td.kindStr), m(td.modulePathStr)
		td.baseClassStr, td.constructorIDStr, td.layoutHashStr = m(td.baseClassStr), m(td.constructorIDStr), m(td.layoutHashStr)
	}
	for i := range e.globals {
		g := &e.globals[i]
		g.idStr, g.nameStr, g.modulePathStr, g.typeStr = m(g.idStr), m(g.nameStr), m(g.modulePathStr), m(g.typeStr)
	}
	for i := range e.modules {
		mod := &e.modules[i]
		mod.pathStr, mod.initFnIDStr = m(mod.pathStr), m(mod.initFnIDStr)
	}
	for i := range e.params {
		e.params[i].nameStr = m(e.params[i].nameStr)
		e.params[i].typeStr = m(e.params[i].typeStr)
	}
	for i := range e.captures {
		e.captures[i].nameStr = m(e.captures[i].nameStr)
		e.captures[i].typeStr = m(e.captures[i].typeStr)
	}
	for i := range e.ecsAccesses {
		a := &e.ecsAccesses[i]
		a.componentStr, a.componentIDStr, a.accessStr = m(a.componentStr), m(a.componentIDStr), m(a.accessStr)
	}
	for i := range e.ecsFilters {
		f := &e.ecsFilters[i]
		f.componentStr, f.componentIDStr = m(f.componentStr), m(f.componentIDStr)
	}
	for i := range e.ecsSystems {
		es := &e.ecsSystems[i]
		es.nameStr, es.queryParamStr, es.commandParamStr = m(es.nameStr), m(es.queryParamStr), m(es.commandParamStr)
	}
	for i := range e.ecsSystemsV3 {
		es := &e.ecsSystemsV3[i]
		es.stageStr, es.onAddStr, es.onRemoveStr, es.hierarchyRelStr = m(es.stageStr), m(es.onAddStr), m(es.onRemoveStr), m(es.hierarchyRelStr)
	}
	for i := range e.unionVariants {
		uv := &e.unionVariants[i]
		uv.discriminantStr, uv.variantNameStr, uv.variantTypeStr = m(uv.discriminantStr), m(uv.variantNameStr), m(uv.variantTypeStr)
	}
	for i := range e.gpuBindings {
		gb := &e.gpuBindings[i]
		gb.nameStr, gb.addressSpaceStr, gb.elementTypeStr = m(gb.nameStr), m(gb.addressSpaceStr), m(gb.elementTypeStr)
	}
	for i := range e.gpuShared {
		gs := &e.gpuShared[i]
		gs.nameStr, gs.elementTypeStr = m(gs.nameStr), m(gs.elementTypeStr)
	}
	for i := range e.gpuKernels {
		e.gpuKernels[i].nameStr = m(e.gpuKernels[i].nameStr)
	}
	for i := range e.functions {
		fn := &e.functions[i]
		fn.idStr, fn.nameStr, fn.kindStr, fn.modulePathStr = m(fn.idStr), m(fn.nameStr), m(fn.kindStr), m(fn.modulePathStr)
		fn.ownerClassStr, fn.parentFnIDStr, fn.returnTypeStr = m(fn.ownerClassStr), m(fn.parentFnIDStr), m(fn.returnTypeStr)
		fn.sigKeyStr, fn.sigHashStr, fn.effectHashStr, fn.captureLayoutHashStr = m(fn.sigKeyStr), m(fn.sigHashStr), m(fn.effectHashStr), m(fn.captureLayoutHashStr)
	}
	for i := range e.stmts {
		st := &e.stmts[i]
		st.kindStr, st.nameStr, st.typeStr, st.labelStr = m(st.kindStr), m(st.nameStr), m(st.typeStr), m(st.labelStr)
		st.catchVarStr, st.catchTypeStr = m(st.catchVarStr), m(st.catchTypeStr)
	}
	for i := range e.objProps {
		e.objProps[i].keyStr = m(e.objProps[i].keyStr)
	}
	for i := range e.exprs {
		ex := &e.exprs[i]
		ex.kindStr, ex.typeStr, ex.opStr, ex.nameStr = m(ex.kindStr), m(ex.typeStr), m(ex.opStr), m(ex.nameStr)
		ex.targetStr, ex.intValStr, ex.floatValStr, ex.floatBitsStr = m(ex.targetStr), m(ex.intValStr), m(ex.floatValStr), m(ex.floatBitsStr)
		ex.strValStr, ex.ownerTypeStr, ex.convKindStr = m(ex.strValStr), m(ex.ownerTypeStr), m(ex.convKindStr)
	}
	for i := range e.program {
		pr := &e.program[i]
		pr.schemaVersionStr, pr.targetStr, pr.rootFileStr = m(pr.schemaVersionStr), m(pr.targetStr), m(pr.rootFileStr)
		pr.staticSchemaKeyStr, pr.staticSchemaHashStr, pr.abiHashStr = m(pr.staticSchemaKeyStr), m(pr.staticSchemaHashStr), m(pr.abiHashStr)
	}
}

type sectionBlob struct {
	id        uint32
	itemCount uint32
	data      []byte
}

func (e *encoder) finish(hdrFlags uint64) ([]byte, error) {
	e.sortAndRemapStrings()

	var blobs []sectionBlob
	add := func(id uint32, count int, data []byte) {
		if count == 0 && id != SectStrings {
			return
		}
		blobs = append(blobs, sectionBlob{
			id:        id,
			itemCount: uint32(count),
			data:      data,
		})
	}

	add(SectStrings, len(e.strings), e.serializeStrings())
	add(SectSpans, len(e.spans), e.serializeSpans())
	add(SectDiags, len(e.diags), e.serializeDiags())
	add(SectTypes, len(e.types), e.serializeTypes())
	add(SectGlobals, len(e.globals), e.serializeGlobals())
	add(SectModules, len(e.modules), e.serializeModules())
	add(SectFunctions, len(e.functions), e.serializeFunctions())
	add(SectStmts, len(e.stmts), e.serializeStmts())
	add(SectExprs, len(e.exprs), e.serializeExprs())
	add(SectProgram, len(e.program), e.serializeProgram())
	add(SectStrRefs, len(e.strRefs), serializeUint32s(e.strRefs))
	add(SectKvPairs, len(e.kvPairs), e.serializeKvPairs())
	add(SectFields, len(e.fields), e.serializeFields())
	add(SectMethods, len(e.methods), e.serializeMethods())
	add(SectParams, len(e.params), e.serializeParams())
	add(SectCaptures, len(e.captures), e.serializeCaptures())
	add(SectEcsSystems, len(e.ecsSystems), e.serializeEcsSystems())
	add(SectEcsAccesses, len(e.ecsAccesses), e.serializeEcsAccesses())
	add(SectEcsFilters, len(e.ecsFilters), e.serializeEcsFilters())
	add(SectGpuKernels, len(e.gpuKernels), e.serializeGpuKernels())
	add(SectGpuBindings, len(e.gpuBindings), e.serializeGpuBindings())
	add(SectGpuShared, len(e.gpuShared), e.serializeGpuShared())
	add(SectSwitchCases, len(e.switchCases), e.serializeSwitchCases())
	add(SectObjProps, len(e.objProps), e.serializeObjProps())
	add(SectStmtRefs, len(e.stmtRefs), serializeUint32s(e.stmtRefs))
	add(SectExprRefs, len(e.exprRefs), serializeUint32s(e.exprRefs))
	add(SectCodeUnits, len(e.codeUnits), serializeUint16s(e.codeUnits))
	add(SectEcsSystemV3, len(e.ecsSystemsV3), e.serializeEcsSystemsV3())
	add(SectFieldMeta, len(e.fieldMetas), e.serializeFieldMetas())
	add(SectFnMeta, len(e.fnMetas), e.serializeFnMetas())
	add(SectUnionVariants, len(e.unionVariants), e.serializeUnionVariants())
	add(SectExprTypeArgs, len(e.exprTypeArgs), e.serializeExprTypeArgs())

	// Compute 4-byte aligned offsets and total size.
	dirBytes := len(blobs) * SectionEntryBytes
	curOffset := uint64(HeaderBytes + dirBytes)
	offsets := make([]uint32, len(blobs))
	for i, b := range blobs {
		if pad := (4 - (curOffset & 3)) & 3; pad > 0 {
			curOffset += pad
		}
		offsets[i] = uint32(curOffset)
		curOffset += uint64(len(b.data))
	}
	if curOffset > MaxFileBytes {
		return nil, fmt.Errorf("binhir: encoded TSFGHIR2 size %d exceeds %d byte cap", curOffset, MaxFileBytes)
	}

	out := make([]byte, curOffset)
	// Write section directory at offset 64.
	pos := HeaderBytes
	for i, b := range blobs {
		binary.LittleEndian.PutUint32(out[pos+0:], b.id)
		binary.LittleEndian.PutUint32(out[pos+4:], b.itemCount)
		binary.LittleEndian.PutUint32(out[pos+8:], offsets[i])
		binary.LittleEndian.PutUint32(out[pos+12:], uint32(len(b.data)))
		pos += SectionEntryBytes
	}
	// Copy section bodies (inter-section padding bytes remain 0).
	for i, b := range blobs {
		copy(out[offsets[i]:], b.data)
	}

	// Seal 64-byte FileHeader with SHA-256 over bytes [64..total_byte_len).
	payloadHash := sha256.Sum256(out[HeaderBytes:])
	copy(out[0:8], Magic)
	binary.LittleEndian.PutUint16(out[8:10], VersionMajor)
	binary.LittleEndian.PutUint16(out[10:12], VersionMinor)
	binary.LittleEndian.PutUint32(out[12:16], uint32(len(blobs)))
	binary.LittleEndian.PutUint64(out[16:24], curOffset)
	copy(out[24:56], payloadHash[:])
	binary.LittleEndian.PutUint64(out[56:64], hdrFlags)
	return out, nil
}

func (e *encoder) serializeStrings() []byte {
	totalText := 0
	for _, s := range e.strings {
		totalText += len(s)
	}
	count := len(e.strings)
	buf := make([]byte, 4+(count+1)*4+totalText)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(count))
	offPos := 4
	dataPos := 4 + (count+1)*4
	curOff := uint32(0)
	binary.LittleEndian.PutUint32(buf[offPos:], 0)
	offPos += 4
	for _, s := range e.strings {
		copy(buf[dataPos+int(curOff):], s)
		curOff += uint32(len(s))
		binary.LittleEndian.PutUint32(buf[offPos:], curOff)
		offPos += 4
	}
	return buf
}

func (e *encoder) serializeSpans() []byte {
	buf := make([]byte, len(e.spans)*SpanRecBytes)
	for i, sp := range e.spans {
		o := i * SpanRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], sp.fileStr)
		binary.LittleEndian.PutUint32(buf[o+4:], uint32(sp.start))
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(sp.end))
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(sp.startLine))
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(sp.startCol))
		binary.LittleEndian.PutUint32(buf[o+20:], uint32(sp.endLine))
		binary.LittleEndian.PutUint32(buf[o+24:], uint32(sp.endCol))
	}
	return buf
}

func (e *encoder) serializeDiags() []byte {
	buf := make([]byte, len(e.diags)*DiagRecBytes)
	for i, d := range e.diags {
		o := i * DiagRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], d.codeStr)
		binary.LittleEndian.PutUint32(buf[o+4:], d.ruleStr)
		binary.LittleEndian.PutUint32(buf[o+8:], d.phaseStr)
		binary.LittleEndian.PutUint32(buf[o+12:], d.severityStr)
		binary.LittleEndian.PutUint32(buf[o+16:], d.messageStr)
		binary.LittleEndian.PutUint32(buf[o+20:], d.spanID)
		binary.LittleEndian.PutUint32(buf[o+24:], uint32(d.upstreamCode))
		buf[o+28] = d.phaseU8
		buf[o+29] = d.severityU8
		binary.LittleEndian.PutUint16(buf[o+30:], d.reserved)
	}
	return buf
}

func (e *encoder) serializeProgram() []byte {
	buf := make([]byte, len(e.program)*ProgramRecBytes)
	for i, p := range e.program {
		o := i * ProgramRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], p.schemaVersionStr)
		binary.LittleEndian.PutUint32(buf[o+4:], p.targetStr)
		binary.LittleEndian.PutUint32(buf[o+8:], p.rootFileStr)
		binary.LittleEndian.PutUint32(buf[o+12:], p.initOrderFirst)
		binary.LittleEndian.PutUint32(buf[o+16:], p.initOrderCount)
		binary.LittleEndian.PutUint32(buf[o+20:], p.exportsFirst)
		binary.LittleEndian.PutUint32(buf[o+24:], p.exportsCount)
		binary.LittleEndian.PutUint32(buf[o+28:], p.staticSchemaKeyStr)
		binary.LittleEndian.PutUint32(buf[o+32:], p.staticSchemaHashStr)
		binary.LittleEndian.PutUint32(buf[o+36:], p.abiHashStr)
		binary.LittleEndian.PutUint32(buf[o+40:], p.reserved)
	}
	return buf
}

func (e *encoder) serializeKvPairs() []byte {
	buf := make([]byte, len(e.kvPairs)*KvPairRecBytes)
	for i, kv := range e.kvPairs {
		o := i * KvPairRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], kv.keyStr)
		binary.LittleEndian.PutUint32(buf[o+4:], kv.valStr)
	}
	return buf
}

func serializeUint32s(vals []uint32) []byte {
	buf := make([]byte, len(vals)*4)
	for i, v := range vals {
		binary.LittleEndian.PutUint32(buf[i*4:], v)
	}
	return buf
}

func serializeUint16s(vals []uint16) []byte {
	buf := make([]byte, len(vals)*2)
	for i, v := range vals {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return buf
}
