// SPDX-License-Identifier: Apache-2.0
// TSFGHIR2 encoding and serialization for TypeDecl, Field, MethodSlot, Global, Module, Param, Capture, ECS, and GPU tables.
package binhir

import (
	"encoding/binary"
	"math"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func (e *encoder) encodeModule(m *schema.Module) {
	impFirst, impCount := e.encodeStrSlice(m.Imports)
	expFirst, expCount := e.encodeKvMap(m.Exports)
	globFirst, globCount := e.encodeStrSlice(m.GlobalIDs)
	e.modules = append(e.modules, moduleRec{
		pathStr:        e.intern(m.Path),
		importsFirst:   impFirst,
		importsCount:   impCount,
		exportsFirst:   expFirst,
		exportsCount:   expCount,
		initFnIDStr:    e.intern(m.InitFnID),
		globalIDsFirst: globFirst,
		globalIDsCount: globCount,
	})
}

func (e *encoder) encodeFieldList(list []schema.Field) (uint32, uint32, error) {
	if len(list) == 0 {
		return 0, 0, nil
	}
	local := make([]fieldRec, len(list))
	for i := range list {
		f := &list[i]
		defID, err := e.encodeExpr(f.DefaultVal, 0)
		if err != nil {
			return 0, 0, err
		}
		var flags uint32
		if f.Readonly {
			flags |= FieldFlagReadonly
		}
		if f.Optional {
			flags |= FieldFlagOptional
		}
		if f.Static {
			flags |= FieldFlagStatic
		}
		fieldID := uint32(len(e.fields) + i)
		var metaFlags uint32
		if f.NetSync {
			metaFlags |= FieldMetaNetSync
		}
		if f.HasNetBits {
			metaFlags |= FieldMetaHasNetBits
		}
		if f.HasNetQuantize {
			metaFlags |= FieldMetaHasNetQuantize
		}
		if metaFlags != 0 {
			e.fieldMetas = append(e.fieldMetas, fieldMetaRec{
				fieldID:   fieldID,
				flags:     metaFlags,
				netBits:   f.NetBits,
				quantMin:  f.QuantMin,
				quantMax:  f.QuantMax,
				quantStep: f.QuantStep,
			})
		}
		local[i] = fieldRec{
			nameStr:       e.intern(f.Name),
			typeStr:       e.intern(f.Type),
			index:         int32(f.Index),
			flags:         flags,
			defaultExprID: defID,
			spanID:        e.encodeSpan(f.Span),
		}
	}
	first := uint32(len(e.fields))
	e.fields = append(e.fields, local...)
	return first, uint32(len(local)), nil
}

func (e *encoder) encodeMethodList(list []schema.MethodSlot) (uint32, uint32) {
	if len(list) == 0 {
		return 0, 0
	}
	local := make([]methodSlotRec, len(list))
	for i := range list {
		ms := &list[i]
		ptFirst, ptCount := e.encodeStrSlice(ms.ParamTypes)
		var flags uint32
		if ms.Override {
			flags |= MethodFlagOverride
		}
		if ms.Optional {
			flags |= MethodFlagOptional
		}
		local[i] = methodSlotRec{
			nameStr:         e.intern(ms.Name),
			functionIDStr:   e.intern(ms.FunctionID),
			kindStr:         e.intern(ms.Kind),
			vtableSlot:      int32(ms.VtableSlot),
			flags:           flags,
			paramTypesFirst: ptFirst,
			paramTypesCount: ptCount,
			returnTypeStr:   e.intern(ms.ReturnType),
		}
	}
	first := uint32(len(e.methods))
	e.methods = append(e.methods, local...)
	return first, uint32(len(local))
}

func (e *encoder) encodeTypeDecl(td *schema.TypeDecl) error {
	implFirst, implCount := e.encodeStrSlice(td.Implements)
	fFirst, fCount, err := e.encodeFieldList(td.Fields)
	if err != nil {
		return err
	}
	sfFirst, sfCount, err := e.encodeFieldList(td.StaticFields)
	if err != nil {
		return err
	}
	mFirst, mCount := e.encodeMethodList(td.Methods)
	icFirst, icCount := e.encodeStrSlice(td.ImplementingID)
	var flags uint32
	if td.IsAbi {
		flags |= TypeFlagIsAbi
	}
	typeID := uint32(len(e.types))
	e.types = append(e.types, typeDeclRec{
		idStr:             e.intern(td.ID),
		nameStr:           e.intern(td.Name),
		kindStr:           e.intern(td.Kind),
		modulePathStr:     e.intern(td.ModulePath),
		numericTypeID:     int32(td.NumericTypeID),
		baseClassStr:      e.intern(td.BaseClass),
		implementsFirst:   implFirst,
		implementsCount:   implCount,
		flags:             flags,
		fieldsFirst:       fFirst,
		fieldsCount:       fCount,
		staticFieldsFirst: sfFirst,
		staticFieldsCount: sfCount,
		methodsFirst:      mFirst,
		methodsCount:      mCount,
		constructorIDStr:  e.intern(td.ConstructorID),
		implClassesFirst:  icFirst,
		implClassesCount:  icCount,
		layoutHashStr:     e.intern(td.LayoutHash),
		spanID:            e.encodeSpan(td.Span),
	})
	if len(td.Variants) > 0 {
		discStr := e.intern(td.DiscriminantField)
		discBits := td.DiscriminantBits
		if discBits == 0 {
			discBits = 8
		}
		for vi, v := range td.Variants {
			e.unionVariants = append(e.unionVariants, unionVariantRec{
				typeID:           typeID,
				discriminantStr:  discStr,
				discriminantBits: discBits,
				variantIndex:     uint16(vi),
				variantNameStr:   e.intern(v.Name),
				tagValue:         v.TagValue,
				variantTypeStr:   e.intern(v.Type),
			})
		}
	}
	return nil
}

func (e *encoder) encodeGlobal(g *schema.Global) error {
	initID, err := e.encodeExpr(g.InitExpr, 0)
	if err != nil {
		return err
	}
	var flags uint32
	if g.Mutable {
		flags |= GlobalFlagMutable
	}
	if g.Exported {
		flags |= GlobalFlagExported
	}
	e.globals = append(e.globals, globalRec{
		idStr:         e.intern(g.ID),
		nameStr:       e.intern(g.Name),
		modulePathStr: e.intern(g.ModulePath),
		slotIndex:     int32(g.SlotIndex),
		typeStr:       e.intern(g.Type),
		flags:         flags,
		initExprID:    initID,
		spanID:        e.encodeSpan(g.Span),
	})
	return nil
}

func (e *encoder) encodeParamList(list []schema.Param) (uint32, uint32, error) {
	if len(list) == 0 {
		return 0, 0, nil
	}
	local := make([]paramRec, len(list))
	for i := range list {
		p := &list[i]
		defID, err := e.encodeExpr(p.DefaultVal, 0)
		if err != nil {
			return 0, 0, err
		}
		var flags uint32
		if p.Optional {
			flags |= ParamFlagOptional
		}
		if p.Captured {
			flags |= ParamFlagCaptured
		}
		envSlot := int32(p.EnvSlot)
		if !p.Captured && envSlot == 0 {
			envSlot = -1
		}
		local[i] = paramRec{
			nameStr:       e.intern(p.Name),
			typeStr:       e.intern(p.Type),
			flags:         flags,
			envSlot:       envSlot,
			defaultExprID: defID,
			spanID:        e.encodeSpan(p.Span),
		}
	}
	first := uint32(len(e.params))
	e.params = append(e.params, local...)
	return first, uint32(len(local)), nil
}

func (e *encoder) encodeCaptureList(list []schema.Capture) (uint32, uint32) {
	if len(list) == 0 {
		return 0, 0
	}
	first := uint32(len(e.captures))
	for i := range list {
		c := &list[i]
		var flags uint32
		if c.Mutable {
			flags |= CaptureFlagMutable
		}
		e.captures = append(e.captures, captureRec{
			nameStr:   e.intern(c.Name),
			typeStr:   e.intern(c.Type),
			slotIndex: int32(c.SlotIndex),
			flags:     flags,
			depth:     int32(c.Depth),
		})
	}
	return first, uint32(len(list))
}

func (e *encoder) encodeEcsFilterList(list []schema.EcsFilterComponent) (uint32, uint32) {
	if len(list) == 0 {
		return 0, 0
	}
	first := uint32(len(e.ecsFilters))
	for i := range list {
		e.ecsFilters = append(e.ecsFilters, ecsFilterCompRec{
			componentStr:   e.intern(list[i].Component),
			componentIDStr: e.intern(list[i].ComponentID),
		})
	}
	return first, uint32(len(list))
}

func (e *encoder) encodeEcsSystem(es *schema.EcsSystem) (uint32, error) {
	if es == nil {
		return InvalidID, nil
	}
	accFirst, accCount := uint32(0), uint32(len(es.Accesses))
	if accCount > 0 {
		accFirst = uint32(len(e.ecsAccesses))
		for i := range es.Accesses {
			a := &es.Accesses[i]
			e.ecsAccesses = append(e.ecsAccesses, ecsQueryParamRec{
				paramIndex:     int32(a.ParamIndex),
				componentStr:   e.intern(a.Component),
				componentIDStr: e.intern(a.ComponentID),
				accessStr:      e.intern(a.Access),
			})
		}
	}
	withFirst, withCount := e.encodeEcsFilterList(es.WithComponents)
	withoutFirst, withoutCount := e.encodeEcsFilterList(es.WithoutComponents)
	changedFirst, changedCount := e.encodeEcsFilterList(es.ChangedComponents)
	spFirst, spCount, err := e.encodeParamList(es.ScalarParam)
	if err != nil {
		return InvalidID, err
	}
	id := uint32(len(e.ecsSystems))
	e.ecsSystems = append(e.ecsSystems, ecsSystemRec{
		nameStr:           e.intern(es.Name),
		queryParamStr:     e.intern(es.QueryParam),
		commandParamStr:   e.intern(es.CommandParam),
		accessesFirst:     accFirst,
		accessesCount:     accCount,
		withFirst:         withFirst,
		withCount:         withCount,
		withoutFirst:      withoutFirst,
		withoutCount:      withoutCount,
		changedFirst:      changedFirst,
		changedCount:      changedCount,
		scalarParamsFirst: spFirst,
		scalarParamsCount: spCount,
	})
	if es.Stage != "" || len(es.Before) > 0 || len(es.After) > 0 ||
		es.OnAdd != "" || es.OnRemove != "" || es.HierarchyRelation != "" ||
		len(es.Pairs) > 0 || es.RollbackSafe {
		beforeFirst, beforeCount := e.encodeStrSlice(es.Before)
		afterFirst, afterCount := e.encodeStrSlice(es.After)
		pairsFirst, pairsCount := e.encodeEcsFilterList(es.Pairs)
		var v3Flags uint32
		if es.RollbackSafe {
			v3Flags |= EcsV3FlagRollbackSafe
		}
		e.ecsSystemsV3 = append(e.ecsSystemsV3, ecsSystemV3Rec{
			ecsSystemID:     id,
			stageStr:        e.intern(es.Stage),
			beforeFirst:     beforeFirst,
			beforeCount:     beforeCount,
			afterFirst:      afterFirst,
			afterCount:      afterCount,
			onAddStr:        e.intern(es.OnAdd),
			onRemoveStr:     e.intern(es.OnRemove),
			hierarchyRelStr: e.intern(es.HierarchyRelation),
			pairsFirst:      pairsFirst,
			pairsCount:      pairsCount,
			flags:           v3Flags,
		})
	}
	return id, nil
}

func (e *encoder) encodeGpuKernel(gk *schema.GpuKernel) uint32 {
	if gk == nil {
		return InvalidID
	}
	bFirst, bCount := uint32(0), uint32(len(gk.Bindings))
	if bCount > 0 {
		bFirst = uint32(len(e.gpuBindings))
		for i := range gk.Bindings {
			b := &gk.Bindings[i]
			e.gpuBindings = append(e.gpuBindings, gpuBindingRec{
				paramIndex:      int32(b.ParamIndex),
				nameStr:         e.intern(b.Name),
				binding:         int32(b.Binding),
				addressSpaceStr: e.intern(b.AddressSpace),
				elementTypeStr:  e.intern(b.ElementType),
			})
		}
	}
	sFirst, sCount := uint32(0), uint32(len(gk.SharedBuffers))
	if sCount > 0 {
		sFirst = uint32(len(e.gpuShared))
		for i := range gk.SharedBuffers {
			sb := &gk.SharedBuffers[i]
			e.gpuShared = append(e.gpuShared, gpuSharedRec{
				nameStr:        e.intern(sb.Name),
				elementTypeStr: e.intern(sb.ElementType),
				count:          int32(sb.Count),
				byteSize:       int32(sb.ByteSize),
				spanID:         e.encodeSpan(sb.Span),
			})
		}
	}
	var dx, dy, dz int32
	if len(gk.WorkgroupDims) >= 3 {
		dx, dy, dz = int32(gk.WorkgroupDims[0]), int32(gk.WorkgroupDims[1]), int32(gk.WorkgroupDims[2])
	} else if len(gk.WorkgroupDims) == 2 {
		dx, dy, dz = int32(gk.WorkgroupDims[0]), int32(gk.WorkgroupDims[1]), 1
	} else if len(gk.WorkgroupDims) == 1 {
		dx, dy, dz = int32(gk.WorkgroupDims[0]), 1, 1
	}
	id := uint32(len(e.gpuKernels))
	e.gpuKernels = append(e.gpuKernels, gpuKernelRec{
		nameStr:          e.intern(gk.Name),
		workgroupSize:    int32(gk.WorkgroupSize),
		workgroupDimX:    dx,
		workgroupDimY:    dy,
		workgroupDimZ:    dz,
		bindingsFirst:    bFirst,
		bindingsCount:    bCount,
		sharedFirst:      sFirst,
		sharedCount:      sCount,
		totalSharedBytes: int32(gk.TotalSharedBytes),
	})
	return id
}

func (e *encoder) serializeFields() []byte {
	buf := make([]byte, len(e.fields)*FieldRecBytes)
	for i, f := range e.fields {
		o := i * FieldRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], f.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], f.typeStr)
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(f.index))
		binary.LittleEndian.PutUint32(buf[o+12:], f.flags)
		binary.LittleEndian.PutUint32(buf[o+16:], f.defaultExprID)
		binary.LittleEndian.PutUint32(buf[o+20:], f.spanID)
	}
	return buf
}

func (e *encoder) serializeMethods() []byte {
	buf := make([]byte, len(e.methods)*MethodSlotRecBytes)
	for i, m := range e.methods {
		o := i * MethodSlotRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], m.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], m.functionIDStr)
		binary.LittleEndian.PutUint32(buf[o+8:], m.kindStr)
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(m.vtableSlot))
		binary.LittleEndian.PutUint32(buf[o+16:], m.flags)
		binary.LittleEndian.PutUint32(buf[o+20:], m.paramTypesFirst)
		binary.LittleEndian.PutUint32(buf[o+24:], m.paramTypesCount)
		binary.LittleEndian.PutUint32(buf[o+28:], m.returnTypeStr)
	}
	return buf
}

func (e *encoder) serializeTypes() []byte {
	buf := make([]byte, len(e.types)*TypeDeclRecBytes)
	for i, td := range e.types {
		o := i * TypeDeclRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], td.idStr)
		binary.LittleEndian.PutUint32(buf[o+4:], td.nameStr)
		binary.LittleEndian.PutUint32(buf[o+8:], td.kindStr)
		binary.LittleEndian.PutUint32(buf[o+12:], td.modulePathStr)
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(td.numericTypeID))
		binary.LittleEndian.PutUint32(buf[o+20:], td.baseClassStr)
		binary.LittleEndian.PutUint32(buf[o+24:], td.implementsFirst)
		binary.LittleEndian.PutUint32(buf[o+28:], td.implementsCount)
		binary.LittleEndian.PutUint32(buf[o+32:], td.flags)
		binary.LittleEndian.PutUint32(buf[o+36:], td.fieldsFirst)
		binary.LittleEndian.PutUint32(buf[o+40:], td.fieldsCount)
		binary.LittleEndian.PutUint32(buf[o+44:], td.staticFieldsFirst)
		binary.LittleEndian.PutUint32(buf[o+48:], td.staticFieldsCount)
		binary.LittleEndian.PutUint32(buf[o+52:], td.methodsFirst)
		binary.LittleEndian.PutUint32(buf[o+56:], td.methodsCount)
		binary.LittleEndian.PutUint32(buf[o+60:], td.constructorIDStr)
		binary.LittleEndian.PutUint32(buf[o+64:], td.implClassesFirst)
		binary.LittleEndian.PutUint32(buf[o+68:], td.implClassesCount)
		binary.LittleEndian.PutUint32(buf[o+72:], td.layoutHashStr)
		binary.LittleEndian.PutUint32(buf[o+76:], td.spanID)
	}
	return buf
}

func (e *encoder) serializeGlobals() []byte {
	buf := make([]byte, len(e.globals)*GlobalRecBytes)
	for i, g := range e.globals {
		o := i * GlobalRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], g.idStr)
		binary.LittleEndian.PutUint32(buf[o+4:], g.nameStr)
		binary.LittleEndian.PutUint32(buf[o+8:], g.modulePathStr)
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(g.slotIndex))
		binary.LittleEndian.PutUint32(buf[o+16:], g.typeStr)
		binary.LittleEndian.PutUint32(buf[o+20:], g.flags)
		binary.LittleEndian.PutUint32(buf[o+24:], g.initExprID)
		binary.LittleEndian.PutUint32(buf[o+28:], g.spanID)
	}
	return buf
}

func (e *encoder) serializeModules() []byte {
	buf := make([]byte, len(e.modules)*ModuleRecBytes)
	for i, m := range e.modules {
		o := i * ModuleRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], m.pathStr)
		binary.LittleEndian.PutUint32(buf[o+4:], m.importsFirst)
		binary.LittleEndian.PutUint32(buf[o+8:], m.importsCount)
		binary.LittleEndian.PutUint32(buf[o+12:], m.exportsFirst)
		binary.LittleEndian.PutUint32(buf[o+16:], m.exportsCount)
		binary.LittleEndian.PutUint32(buf[o+20:], m.initFnIDStr)
		binary.LittleEndian.PutUint32(buf[o+24:], m.globalIDsFirst)
		binary.LittleEndian.PutUint32(buf[o+28:], m.globalIDsCount)
	}
	return buf
}

func (e *encoder) serializeParams() []byte {
	buf := make([]byte, len(e.params)*ParamRecBytes)
	for i, p := range e.params {
		o := i * ParamRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], p.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], p.typeStr)
		binary.LittleEndian.PutUint32(buf[o+8:], p.flags)
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(p.envSlot))
		binary.LittleEndian.PutUint32(buf[o+16:], p.defaultExprID)
		binary.LittleEndian.PutUint32(buf[o+20:], p.spanID)
	}
	return buf
}

func (e *encoder) serializeCaptures() []byte {
	buf := make([]byte, len(e.captures)*CaptureRecBytes)
	for i, c := range e.captures {
		o := i * CaptureRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], c.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], c.typeStr)
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(c.slotIndex))
		binary.LittleEndian.PutUint32(buf[o+12:], c.flags)
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(c.depth))
	}
	return buf
}

func (e *encoder) serializeEcsSystems() []byte {
	buf := make([]byte, len(e.ecsSystems)*EcsSystemRecBytes)
	for i, es := range e.ecsSystems {
		o := i * EcsSystemRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], es.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], es.queryParamStr)
		binary.LittleEndian.PutUint32(buf[o+8:], es.commandParamStr)
		binary.LittleEndian.PutUint32(buf[o+12:], es.accessesFirst)
		binary.LittleEndian.PutUint32(buf[o+16:], es.accessesCount)
		binary.LittleEndian.PutUint32(buf[o+20:], es.withFirst)
		binary.LittleEndian.PutUint32(buf[o+24:], es.withCount)
		binary.LittleEndian.PutUint32(buf[o+28:], es.withoutFirst)
		binary.LittleEndian.PutUint32(buf[o+32:], es.withoutCount)
		binary.LittleEndian.PutUint32(buf[o+36:], es.changedFirst)
		binary.LittleEndian.PutUint32(buf[o+40:], es.changedCount)
		binary.LittleEndian.PutUint32(buf[o+44:], es.scalarParamsFirst)
		binary.LittleEndian.PutUint32(buf[o+48:], es.scalarParamsCount)
	}
	return buf
}

func (e *encoder) serializeEcsAccesses() []byte {
	buf := make([]byte, len(e.ecsAccesses)*EcsQueryRecBytes)
	for i, a := range e.ecsAccesses {
		o := i * EcsQueryRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], uint32(a.paramIndex))
		binary.LittleEndian.PutUint32(buf[o+4:], a.componentStr)
		binary.LittleEndian.PutUint32(buf[o+8:], a.componentIDStr)
		binary.LittleEndian.PutUint32(buf[o+12:], a.accessStr)
	}
	return buf
}

func (e *encoder) serializeEcsFilters() []byte {
	buf := make([]byte, len(e.ecsFilters)*EcsFilterRecBytes)
	for i, f := range e.ecsFilters {
		o := i * EcsFilterRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], f.componentStr)
		binary.LittleEndian.PutUint32(buf[o+4:], f.componentIDStr)
	}
	return buf
}

func (e *encoder) serializeGpuKernels() []byte {
	buf := make([]byte, len(e.gpuKernels)*GpuKernelRecBytes)
	for i, gk := range e.gpuKernels {
		o := i * GpuKernelRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], gk.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], uint32(gk.workgroupSize))
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(gk.workgroupDimX))
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(gk.workgroupDimY))
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(gk.workgroupDimZ))
		binary.LittleEndian.PutUint32(buf[o+20:], gk.bindingsFirst)
		binary.LittleEndian.PutUint32(buf[o+24:], gk.bindingsCount)
		binary.LittleEndian.PutUint32(buf[o+28:], gk.sharedFirst)
		binary.LittleEndian.PutUint32(buf[o+32:], gk.sharedCount)
		binary.LittleEndian.PutUint32(buf[o+36:], uint32(gk.totalSharedBytes))
	}
	return buf
}

func (e *encoder) serializeGpuBindings() []byte {
	buf := make([]byte, len(e.gpuBindings)*GpuBindingRecBytes)
	for i, b := range e.gpuBindings {
		o := i * GpuBindingRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], uint32(b.paramIndex))
		binary.LittleEndian.PutUint32(buf[o+4:], b.nameStr)
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(b.binding))
		binary.LittleEndian.PutUint32(buf[o+12:], b.addressSpaceStr)
		binary.LittleEndian.PutUint32(buf[o+16:], b.elementTypeStr)
	}
	return buf
}

func (e *encoder) serializeGpuShared() []byte {
	buf := make([]byte, len(e.gpuShared)*GpuSharedRecBytes)
	for i, s := range e.gpuShared {
		o := i * GpuSharedRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], s.nameStr)
		binary.LittleEndian.PutUint32(buf[o+4:], s.elementTypeStr)
		binary.LittleEndian.PutUint32(buf[o+8:], uint32(s.count))
		binary.LittleEndian.PutUint32(buf[o+12:], uint32(s.byteSize))
		binary.LittleEndian.PutUint32(buf[o+16:], s.spanID)
	}
	return buf
}

func (e *encoder) serializeEcsSystemsV3() []byte {
	buf := make([]byte, len(e.ecsSystemsV3)*EcsSystemV3RecBytes)
	for i, r := range e.ecsSystemsV3 {
		o := i * EcsSystemV3RecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], r.ecsSystemID)
		binary.LittleEndian.PutUint32(buf[o+4:], r.stageStr)
		binary.LittleEndian.PutUint32(buf[o+8:], r.beforeFirst)
		binary.LittleEndian.PutUint32(buf[o+12:], r.beforeCount)
		binary.LittleEndian.PutUint32(buf[o+16:], r.afterFirst)
		binary.LittleEndian.PutUint32(buf[o+20:], r.afterCount)
		binary.LittleEndian.PutUint32(buf[o+24:], r.onAddStr)
		binary.LittleEndian.PutUint32(buf[o+28:], r.onRemoveStr)
		binary.LittleEndian.PutUint32(buf[o+32:], r.hierarchyRelStr)
		binary.LittleEndian.PutUint32(buf[o+36:], r.pairsFirst)
		binary.LittleEndian.PutUint32(buf[o+40:], r.pairsCount)
		binary.LittleEndian.PutUint32(buf[o+44:], r.flags)
		binary.LittleEndian.PutUint32(buf[o+48:], r.reserved)
	}
	return buf
}

func (e *encoder) serializeFieldMetas() []byte {
	buf := make([]byte, len(e.fieldMetas)*FieldMetaRecBytes)
	for i, r := range e.fieldMetas {
		o := i * FieldMetaRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], r.fieldID)
		binary.LittleEndian.PutUint32(buf[o+4:], r.flags)
		binary.LittleEndian.PutUint32(buf[o+8:], r.netBits)
		binary.LittleEndian.PutUint32(buf[o+12:], r.reserved)
		binary.LittleEndian.PutUint64(buf[o+16:], math.Float64bits(r.quantMin))
		binary.LittleEndian.PutUint64(buf[o+24:], math.Float64bits(r.quantMax))
		binary.LittleEndian.PutUint64(buf[o+32:], math.Float64bits(r.quantStep))
	}
	return buf
}

func (e *encoder) serializeFnMetas() []byte {
	buf := make([]byte, len(e.fnMetas)*FnMetaRecBytes)
	for i, r := range e.fnMetas {
		o := i * FnMetaRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], r.fnID)
		binary.LittleEndian.PutUint32(buf[o+4:], r.flags)
		binary.LittleEndian.PutUint64(buf[o+8:], r.maxFuel)
		binary.LittleEndian.PutUint64(buf[o+16:], r.maxAllocBytes)
		binary.LittleEndian.PutUint32(buf[o+24:], r.propertyRuns)
		binary.LittleEndian.PutUint32(buf[o+28:], r.reserved)
	}
	return buf
}

func (e *encoder) serializeUnionVariants() []byte {
	buf := make([]byte, len(e.unionVariants)*UnionVariantRecBytes)
	for i, r := range e.unionVariants {
		o := i * UnionVariantRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], r.typeID)
		binary.LittleEndian.PutUint32(buf[o+4:], r.discriminantStr)
		binary.LittleEndian.PutUint16(buf[o+8:], r.discriminantBits)
		binary.LittleEndian.PutUint16(buf[o+10:], r.variantIndex)
		binary.LittleEndian.PutUint32(buf[o+12:], r.variantNameStr)
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(r.tagValue))
		binary.LittleEndian.PutUint32(buf[o+20:], r.variantTypeStr)
	}
	return buf
}

func (e *encoder) serializeExprTypeArgs() []byte {
	buf := make([]byte, len(e.exprTypeArgs)*ExprTypeArgsRecBytes)
	for i, r := range e.exprTypeArgs {
		o := i * ExprTypeArgsRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], r.exprID)
		binary.LittleEndian.PutUint32(buf[o+4:], r.typeArgsFirst)
		binary.LittleEndian.PutUint32(buf[o+8:], r.typeArgsCount)
	}
	return buf
}
