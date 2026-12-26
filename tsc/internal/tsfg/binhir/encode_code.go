// SPDX-License-Identifier: Apache-2.0
// TSFGHIR2 pre-order flattening and serialization for Function, Stmt, SwitchCase, Expr, and ObjProp tables.
package binhir

import (
	"encoding/binary"
	"fmt"

	"github.com/microsoft/typescript-go/internal/tsfg/schema"
)

func (e *encoder) encodeFunction(fn *schema.Function) error {
	pFirst, pCount, err := e.encodeParamList(fn.Params)
	if err != nil {
		return err
	}
	capFirst, capCount := e.encodeCaptureList(fn.Captures)
	envFirst, envCount := e.encodeCaptureList(fn.OwnEnvSlots)
	mkFirst, mkCount := e.encodeStrSlice(fn.Markers)
	efFirst, efCount := e.encodeStrSlice(fn.Effects)
	dcFirst, dcCount := e.encodeStrSlice(fn.DirectCalls)
	ecsID, err := e.encodeEcsSystem(fn.EcsSystem)
	if err != nil {
		return err
	}
	gpuID := e.encodeGpuKernel(fn.GpuKernel)
	bodyFirst, bodyCount, err := e.encodeStmtList(fn.Body, 0)
	if err != nil {
		return err
	}

	var flags uint32
	if fn.Exported {
		flags |= FnFlagExported
	}
	if fn.IsAbi {
		flags |= FnFlagIsAbi
	}
	if fn.NeedsEnv {
		flags |= FnFlagNeedsEnv
	}
	if fn.IsGenerator {
		flags |= FnFlagGenerator
	}

	fnID := uint32(len(e.functions))
	e.functions = append(e.functions, functionRec{
		idStr:                e.intern(fn.ID),
		nameStr:              e.intern(fn.Name),
		kindStr:              e.intern(fn.Kind),
		modulePathStr:        e.intern(fn.ModulePath),
		ownerClassStr:        e.intern(fn.OwnerClass),
		parentFnIDStr:        e.intern(fn.ParentFnID),
		flags:                flags,
		paramsFirst:          pFirst,
		paramsCount:          pCount,
		returnTypeStr:        e.intern(fn.ReturnType),
		capturesFirst:        capFirst,
		capturesCount:        capCount,
		ownEnvFirst:          envFirst,
		ownEnvCount:          envCount,
		markersFirst:         mkFirst,
		markersCount:         mkCount,
		effectsFirst:         efFirst,
		effectsCount:         efCount,
		directCallsFirst:     dcFirst,
		directCallsCount:     dcCount,
		sigKeyStr:            e.intern(fn.SignatureKey),
		sigHashStr:           e.intern(fn.SignatureHash),
		effectHashStr:        e.intern(fn.EffectHash),
		captureLayoutHashStr: e.intern(fn.CaptureLayoutHash),
		ecsSystemID:          ecsID,
		gpuKernelID:          gpuID,
		bodyFirst:            bodyFirst,
		bodyCount:            bodyCount,
		spanID:               e.encodeSpan(fn.Span),
	})
	if fn.FnMeta != nil {
		m := fn.FnMeta
		var mFlags uint32
		if m.IsTest {
			mFlags |= FnMetaIsTest
		}
		if m.TestDualTier {
			mFlags |= FnMetaTestDualTier
		}
		if m.HasMaxFuel {
			mFlags |= FnMetaHasMaxFuel
		}
		if m.HasMaxAllocBytes {
			mFlags |= FnMetaHasMaxAllocBytes
		}
		if m.IsPropertyTest {
			mFlags |= FnMetaIsPropertyTest
		}
		if m.RollbackSafe {
			mFlags |= FnMetaRollbackSafe
		}
		if m.IsCoroutine {
			mFlags |= FnMetaIsCoroutine
		}
		if m.IsValueCoroutine {
			mFlags |= FnMetaIsValueCoroutine
		}
		if mFlags != 0 || m.MaxFuel != 0 || m.MaxAllocBytes != 0 || m.PropertyRuns != 0 {
			e.fnMetas = append(e.fnMetas, fnMetaRec{
				fnID:          fnID,
				flags:         mFlags,
				maxFuel:       m.MaxFuel,
				maxAllocBytes: m.MaxAllocBytes,
				propertyRuns:  m.PropertyRuns,
			})
		}
	}
	return nil
}

func (e *encoder) encodeStmtList(list []schema.Stmt, depth int) (uint32, uint32, error) {
	if len(list) == 0 {
		return 0, 0, nil
	}
	ids := make([]uint32, len(list))
	for i := range list {
		id, err := e.encodeStmt(&list[i], depth)
		if err != nil {
			return 0, 0, err
		}
		ids[i] = id
	}
	first := uint32(len(e.stmtRefs))
	e.stmtRefs = append(e.stmtRefs, ids...)
	return first, uint32(len(ids)), nil
}

func (e *encoder) encodeStmt(st *schema.Stmt, depth int) (uint32, error) {
	if st == nil {
		return InvalidID, nil
	}
	if depth > MaxAstDepth {
		return InvalidID, fmt.Errorf("binhir: statement nesting depth exceeds %d", MaxAstDepth)
	}
	// Reserve pre-order slot BEFORE encoding children so parent ID < child IDs.
	id := uint32(len(e.stmts))
	e.stmts = append(e.stmts, stmtRec{})

	exprID, err := e.encodeExpr(st.Expr, depth+1)
	if err != nil {
		return InvalidID, err
	}
	initID, err := e.encodeStmt(st.Init, depth+1)
	if err != nil {
		return InvalidID, err
	}
	condID, err := e.encodeExpr(st.Cond, depth+1)
	if err != nil {
		return InvalidID, err
	}
	updID, err := e.encodeExpr(st.Update, depth+1)
	if err != nil {
		return InvalidID, err
	}
	thenFirst, thenCount, err := e.encodeStmtList(st.Then, depth+1)
	if err != nil {
		return InvalidID, err
	}
	elseFirst, elseCount, err := e.encodeStmtList(st.Else, depth+1)
	if err != nil {
		return InvalidID, err
	}
	bodyFirst, bodyCount, err := e.encodeStmtList(st.Body, depth+1)
	if err != nil {
		return InvalidID, err
	}

	var casesFirst, casesCount uint32
	if len(st.Cases) > 0 {
		localCases := make([]switchCaseRec, len(st.Cases))
		for i := range st.Cases {
			sc := &st.Cases[i]
			testID, tErr := e.encodeExpr(sc.Test, depth+1)
			if tErr != nil {
				return InvalidID, tErr
			}
			cbFirst, cbCount, bErr := e.encodeStmtList(sc.Body, depth+1)
			if bErr != nil {
				return InvalidID, bErr
			}
			localCases[i] = switchCaseRec{
				testExprID: testID,
				bodyFirst:  cbFirst,
				bodyCount:  cbCount,
				spanID:     e.encodeSpan(sc.Span),
			}
		}
		casesFirst = uint32(len(e.switchCases))
		casesCount = uint32(len(localCases))
		e.switchCases = append(e.switchCases, localCases...)
	}

	catchFirst, catchCount, err := e.encodeStmtList(st.CatchBody, depth+1)
	if err != nil {
		return InvalidID, err
	}
	finFirst, finCount, err := e.encodeStmtList(st.Finally, depth+1)
	if err != nil {
		return InvalidID, err
	}
	ivFirst, ivCount := e.encodeStrSlice(st.IterVars)
	itFirst, itCount := e.encodeStrSlice(st.IterTypes)

	var flags uint32
	if st.Mutable {
		flags |= StmtFlagMutable
	}
	if st.Captured {
		flags |= StmtFlagCaptured
	}
	if st.HasCatch {
		flags |= StmtFlagHasCatch
	}
	if st.FreshEnv {
		flags |= StmtFlagFreshEnv
	}
	envSlot := int32(st.EnvSlot)
	if !st.Captured && envSlot == 0 {
		envSlot = -1
	}

	e.stmts[id] = stmtRec{
		kindStr:        e.intern(st.Kind),
		nameStr:        e.intern(st.Name),
		typeStr:        e.intern(st.Type),
		flags:          flags,
		envSlot:        envSlot,
		labelStr:       e.intern(st.Label),
		exprID:         exprID,
		initStmtID:     initID,
		condExprID:     condID,
		updateExprID:   updID,
		thenFirst:      thenFirst,
		thenCount:      thenCount,
		elseFirst:      elseFirst,
		elseCount:      elseCount,
		bodyFirst:      bodyFirst,
		bodyCount:      bodyCount,
		casesFirst:     casesFirst,
		casesCount:     casesCount,
		catchVarStr:    e.intern(st.CatchVar),
		catchTypeStr:   e.intern(st.CatchType),
		catchBodyFirst: catchFirst,
		catchBodyCount: catchCount,
		finallyFirst:   finFirst,
		finallyCount:   finCount,
		iterVarsFirst:  ivFirst,
		iterVarsCount:  ivCount,
		iterTypesFirst: itFirst,
		iterTypesCount: itCount,
		spanID:         e.encodeSpan(st.Span),
	}
	return id, nil
}

func (e *encoder) encodeExpr(ex *schema.Expr, depth int) (uint32, error) {
	if ex == nil {
		return InvalidID, nil
	}
	if depth > MaxAstDepth {
		return InvalidID, fmt.Errorf("binhir: expression nesting depth exceeds %d", MaxAstDepth)
	}
	// Reserve pre-order slot BEFORE encoding children so parent ID < child IDs.
	id := uint32(len(e.exprs))
	e.exprs = append(e.exprs, exprRec{})

	leftID, err := e.encodeExpr(ex.Left, depth+1)
	if err != nil {
		return InvalidID, err
	}
	rightID, err := e.encodeExpr(ex.Right, depth+1)
	if err != nil {
		return InvalidID, err
	}
	condID, err := e.encodeExpr(ex.Cond, depth+1)
	if err != nil {
		return InvalidID, err
	}
	thenID, err := e.encodeExpr(ex.Then, depth+1)
	if err != nil {
		return InvalidID, err
	}
	elseID, err := e.encodeExpr(ex.Else, depth+1)
	if err != nil {
		return InvalidID, err
	}
	recvID, err := e.encodeExpr(ex.Receiver, depth+1)
	if err != nil {
		return InvalidID, err
	}

	var argsFirst, argsCount uint32
	if len(ex.Args) > 0 {
		argIDs := make([]uint32, len(ex.Args))
		for i, a := range ex.Args {
			aid, aErr := e.encodeExpr(a, depth+1)
			if aErr != nil {
				return InvalidID, aErr
			}
			argIDs[i] = aid
		}
		argsFirst = uint32(len(e.exprRefs))
		argsCount = uint32(len(argIDs))
		e.exprRefs = append(e.exprRefs, argIDs...)
	}

	var propsFirst, propsCount uint32
	if len(ex.Props) > 0 {
		localProps := make([]objPropRec, len(ex.Props))
		for i := range ex.Props {
			p := &ex.Props[i]
			valID, vErr := e.encodeExpr(p.Value, depth+1)
			if vErr != nil {
				return InvalidID, vErr
			}
			var pFlags uint32
			if p.Spread {
				pFlags |= ObjPropFlagSpread
			}
			localProps[i] = objPropRec{
				keyStr:      e.intern(p.Key),
				valueExprID: valID,
				flags:       pFlags,
			}
		}
		propsFirst = uint32(len(e.objProps))
		propsCount = uint32(len(localProps))
		e.objProps = append(e.objProps, localProps...)
	}

	var cuFirst, cuCount uint32
	if len(ex.CodeUnits) > 0 {
		cuFirst = uint32(len(e.codeUnits))
		cuCount = uint32(len(ex.CodeUnits))
		e.codeUnits = append(e.codeUnits, ex.CodeUnits...)
	}

	var flags uint32
	if ex.BoolVal {
		flags |= ExprFlagBoolVal
	}
	if ex.Prefix {
		flags |= ExprFlagPrefix
	}
	if ex.Optional {
		flags |= ExprFlagOptional
	}
	if ex.Delegate {
		flags |= ExprFlagDelegate
	}
	if len(ex.TypeArgs) > 0 {
		taFirst, taCount := e.encodeStrSlice(ex.TypeArgs)
		e.exprTypeArgs = append(e.exprTypeArgs, exprTypeArgsRec{
			exprID:        id,
			typeArgsFirst: taFirst,
			typeArgsCount: taCount,
		})
	}

	e.exprs[id] = exprRec{
		kindStr:        e.intern(ex.Kind),
		typeStr:        e.intern(ex.Type),
		opStr:          e.intern(ex.Op),
		nameStr:        e.intern(ex.Name),
		targetStr:      e.intern(ex.Target),
		intValStr:      e.intern(ex.IntVal),
		floatValStr:    e.intern(ex.FloatVal),
		floatBitsStr:   e.intern(ex.FloatBits),
		flags:          flags,
		strValStr:      e.intern(ex.StrVal),
		codeUnitsFirst: cuFirst,
		codeUnitsCount: cuCount,
		envDepth:       int32(ex.EnvDepth),
		envSlot:        int32(ex.EnvSlot),
		fieldIndex:     int32(ex.FieldIndex),
		vtableSlot:     int32(ex.VtableSlot),
		ownerTypeStr:   e.intern(ex.OwnerType),
		leftExprID:     leftID,
		rightExprID:    rightID,
		condExprID:     condID,
		thenExprID:     thenID,
		elseExprID:     elseID,
		receiverExprID: recvID,
		argsFirst:      argsFirst,
		argsCount:      argsCount,
		propsFirst:     propsFirst,
		propsCount:     propsCount,
		convKindStr:    e.intern(ex.ConvKind),
		spanID:         e.encodeSpan(ex.Span),
	}
	return id, nil
}

func (e *encoder) serializeFunctions() []byte {
	buf := make([]byte, len(e.functions)*FunctionRecBytes)
	for i, fn := range e.functions {
		o := i * FunctionRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], fn.idStr)
		binary.LittleEndian.PutUint32(buf[o+4:], fn.nameStr)
		binary.LittleEndian.PutUint32(buf[o+8:], fn.kindStr)
		binary.LittleEndian.PutUint32(buf[o+12:], fn.modulePathStr)
		binary.LittleEndian.PutUint32(buf[o+16:], fn.ownerClassStr)
		binary.LittleEndian.PutUint32(buf[o+20:], fn.parentFnIDStr)
		binary.LittleEndian.PutUint32(buf[o+24:], fn.flags)
		binary.LittleEndian.PutUint32(buf[o+28:], fn.paramsFirst)
		binary.LittleEndian.PutUint32(buf[o+32:], fn.paramsCount)
		binary.LittleEndian.PutUint32(buf[o+36:], fn.returnTypeStr)
		binary.LittleEndian.PutUint32(buf[o+40:], fn.capturesFirst)
		binary.LittleEndian.PutUint32(buf[o+44:], fn.capturesCount)
		binary.LittleEndian.PutUint32(buf[o+48:], fn.ownEnvFirst)
		binary.LittleEndian.PutUint32(buf[o+52:], fn.ownEnvCount)
		binary.LittleEndian.PutUint32(buf[o+56:], fn.markersFirst)
		binary.LittleEndian.PutUint32(buf[o+60:], fn.markersCount)
		binary.LittleEndian.PutUint32(buf[o+64:], fn.effectsFirst)
		binary.LittleEndian.PutUint32(buf[o+68:], fn.effectsCount)
		binary.LittleEndian.PutUint32(buf[o+72:], fn.directCallsFirst)
		binary.LittleEndian.PutUint32(buf[o+76:], fn.directCallsCount)
		binary.LittleEndian.PutUint32(buf[o+80:], fn.sigKeyStr)
		binary.LittleEndian.PutUint32(buf[o+84:], fn.sigHashStr)
		binary.LittleEndian.PutUint32(buf[o+88:], fn.effectHashStr)
		binary.LittleEndian.PutUint32(buf[o+92:], fn.captureLayoutHashStr)
		binary.LittleEndian.PutUint32(buf[o+96:], fn.ecsSystemID)
		binary.LittleEndian.PutUint32(buf[o+100:], fn.gpuKernelID)
		binary.LittleEndian.PutUint32(buf[o+104:], fn.bodyFirst)
		binary.LittleEndian.PutUint32(buf[o+108:], fn.bodyCount)
		binary.LittleEndian.PutUint32(buf[o+112:], fn.spanID)
	}
	return buf
}

func (e *encoder) serializeSwitchCases() []byte {
	buf := make([]byte, len(e.switchCases)*SwitchCaseRecBytes)
	for i, sc := range e.switchCases {
		o := i * SwitchCaseRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], sc.testExprID)
		binary.LittleEndian.PutUint32(buf[o+4:], sc.bodyFirst)
		binary.LittleEndian.PutUint32(buf[o+8:], sc.bodyCount)
		binary.LittleEndian.PutUint32(buf[o+12:], sc.spanID)
	}
	return buf
}

func (e *encoder) serializeStmts() []byte {
	buf := make([]byte, len(e.stmts)*StmtRecBytes)
	for i, st := range e.stmts {
		o := i * StmtRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], st.kindStr)
		binary.LittleEndian.PutUint32(buf[o+4:], st.nameStr)
		binary.LittleEndian.PutUint32(buf[o+8:], st.typeStr)
		binary.LittleEndian.PutUint32(buf[o+12:], st.flags)
		binary.LittleEndian.PutUint32(buf[o+16:], uint32(st.envSlot))
		binary.LittleEndian.PutUint32(buf[o+20:], st.labelStr)
		binary.LittleEndian.PutUint32(buf[o+24:], st.exprID)
		binary.LittleEndian.PutUint32(buf[o+28:], st.initStmtID)
		binary.LittleEndian.PutUint32(buf[o+32:], st.condExprID)
		binary.LittleEndian.PutUint32(buf[o+36:], st.updateExprID)
		binary.LittleEndian.PutUint32(buf[o+40:], st.thenFirst)
		binary.LittleEndian.PutUint32(buf[o+44:], st.thenCount)
		binary.LittleEndian.PutUint32(buf[o+48:], st.elseFirst)
		binary.LittleEndian.PutUint32(buf[o+52:], st.elseCount)
		binary.LittleEndian.PutUint32(buf[o+56:], st.bodyFirst)
		binary.LittleEndian.PutUint32(buf[o+60:], st.bodyCount)
		binary.LittleEndian.PutUint32(buf[o+64:], st.casesFirst)
		binary.LittleEndian.PutUint32(buf[o+68:], st.casesCount)
		binary.LittleEndian.PutUint32(buf[o+72:], st.catchVarStr)
		binary.LittleEndian.PutUint32(buf[o+76:], st.catchTypeStr)
		binary.LittleEndian.PutUint32(buf[o+80:], st.catchBodyFirst)
		binary.LittleEndian.PutUint32(buf[o+84:], st.catchBodyCount)
		binary.LittleEndian.PutUint32(buf[o+88:], st.finallyFirst)
		binary.LittleEndian.PutUint32(buf[o+92:], st.finallyCount)
		binary.LittleEndian.PutUint32(buf[o+96:], st.iterVarsFirst)
		binary.LittleEndian.PutUint32(buf[o+100:], st.iterVarsCount)
		binary.LittleEndian.PutUint32(buf[o+104:], st.iterTypesFirst)
		binary.LittleEndian.PutUint32(buf[o+108:], st.iterTypesCount)
		binary.LittleEndian.PutUint32(buf[o+112:], st.spanID)
	}
	return buf
}

func (e *encoder) serializeObjProps() []byte {
	buf := make([]byte, len(e.objProps)*ObjPropRecBytes)
	for i, op := range e.objProps {
		o := i * ObjPropRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], op.keyStr)
		binary.LittleEndian.PutUint32(buf[o+4:], op.valueExprID)
		binary.LittleEndian.PutUint32(buf[o+8:], op.flags)
	}
	return buf
}

func (e *encoder) serializeExprs() []byte {
	buf := make([]byte, len(e.exprs)*ExprRecBytes)
	for i, ex := range e.exprs {
		o := i * ExprRecBytes
		binary.LittleEndian.PutUint32(buf[o+0:], ex.kindStr)
		binary.LittleEndian.PutUint32(buf[o+4:], ex.typeStr)
		binary.LittleEndian.PutUint32(buf[o+8:], ex.opStr)
		binary.LittleEndian.PutUint32(buf[o+12:], ex.nameStr)
		binary.LittleEndian.PutUint32(buf[o+16:], ex.targetStr)
		binary.LittleEndian.PutUint32(buf[o+20:], ex.intValStr)
		binary.LittleEndian.PutUint32(buf[o+24:], ex.floatValStr)
		binary.LittleEndian.PutUint32(buf[o+28:], ex.floatBitsStr)
		binary.LittleEndian.PutUint32(buf[o+32:], ex.flags)
		binary.LittleEndian.PutUint32(buf[o+36:], ex.strValStr)
		binary.LittleEndian.PutUint32(buf[o+40:], ex.codeUnitsFirst)
		binary.LittleEndian.PutUint32(buf[o+44:], ex.codeUnitsCount)
		binary.LittleEndian.PutUint32(buf[o+48:], uint32(ex.envDepth))
		binary.LittleEndian.PutUint32(buf[o+52:], uint32(ex.envSlot))
		binary.LittleEndian.PutUint32(buf[o+56:], uint32(ex.fieldIndex))
		binary.LittleEndian.PutUint32(buf[o+60:], uint32(ex.vtableSlot))
		binary.LittleEndian.PutUint32(buf[o+64:], ex.ownerTypeStr)
		binary.LittleEndian.PutUint32(buf[o+68:], ex.leftExprID)
		binary.LittleEndian.PutUint32(buf[o+72:], ex.rightExprID)
		binary.LittleEndian.PutUint32(buf[o+76:], ex.condExprID)
		binary.LittleEndian.PutUint32(buf[o+80:], ex.thenExprID)
		binary.LittleEndian.PutUint32(buf[o+84:], ex.elseExprID)
		binary.LittleEndian.PutUint32(buf[o+88:], ex.receiverExprID)
		binary.LittleEndian.PutUint32(buf[o+92:], ex.argsFirst)
		binary.LittleEndian.PutUint32(buf[o+96:], ex.argsCount)
		binary.LittleEndian.PutUint32(buf[o+100:], ex.propsFirst)
		binary.LittleEndian.PutUint32(buf[o+104:], ex.propsCount)
		binary.LittleEndian.PutUint32(buf[o+108:], ex.convKindStr)
		binary.LittleEndian.PutUint32(buf[o+112:], ex.spanID)
	}
	return buf
}
