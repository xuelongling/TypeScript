// SPDX-License-Identifier: Apache-2.0
// TSFGHIR2 compact deterministic binary HIR wire format constants, bitflags, and fixed-size record definitions.
// Wire-identical to tcfg/compiler/core-ir/unified/binhir/binhir-format.h.
package binhir

const (
	// Magic is the 8-byte ASCII file signature for TSFGHIR2 binaries.
	Magic = "TSFGHIR2"
	// VersionMajor and VersionMinor lock the wire format version to 2.0.
	VersionMajor uint16 = 2
	VersionMinor uint16 = 0

	// InvalidID marks absent optional expressions, statements, spans, ECS systems, or GPU kernels.
	InvalidID uint32 = 0xFFFFFFFF

	// FlagHasErrorDiags is set in FileHeader.Flags (bit 0) when compilation status is "error".
	FlagHasErrorDiags uint64 = 1 << 0

	// Fixed header/directory sizes and safety limits matching binhir-format.h.
	HeaderBytes          = 64
	SectionEntryBytes    = 16
	MaxFileBytes         = 128 * 1024 * 1024
	MaxSectionCount      = 64
	MaxRecordsPerSection = 4000000
	MaxAstDepth          = 512

	// Section directory IDs (1..27).
	SectStrings     uint32 = 1
	SectSpans       uint32 = 2
	SectDiags       uint32 = 3
	SectTypes       uint32 = 4
	SectGlobals     uint32 = 5
	SectModules     uint32 = 6
	SectFunctions   uint32 = 7
	SectStmts       uint32 = 8
	SectExprs       uint32 = 9
	SectProgram     uint32 = 10
	SectStrRefs     uint32 = 11
	SectKvPairs     uint32 = 12
	SectFields      uint32 = 13
	SectMethods     uint32 = 14
	SectParams      uint32 = 15
	SectCaptures    uint32 = 16
	SectEcsSystems  uint32 = 17
	SectEcsAccesses uint32 = 18
	SectEcsFilters  uint32 = 19
	SectGpuKernels  uint32 = 20
	SectGpuBindings uint32 = 21
	SectGpuShared   uint32 = 22
	SectSwitchCases uint32 = 23
	SectObjProps    uint32 = 24
	SectStmtRefs    uint32 = 25
	SectExprRefs      uint32 = 26
	SectCodeUnits     uint32 = 27
	SectEcsSystemV3   uint32 = 28
	SectFieldMeta     uint32 = 29
	SectFnMeta        uint32 = 30
	SectUnionVariants uint32 = 31
	SectExprTypeArgs  uint32 = 32
	SectMaxID         uint32 = 32

	// Diagnostic phase hints.
	DiagPhaseUnknown   uint8 = 0
	DiagPhaseParse     uint8 = 1
	DiagPhaseTypecheck uint8 = 2
	DiagPhaseHir       uint8 = 3
	DiagPhaseBorrow    uint8 = 4
	DiagPhaseEffect    uint8 = 5
	DiagPhaseVerify    uint8 = 6
	DiagPhaseModule    uint8 = 7

	// Diagnostic severity hints.
	DiagSevError   uint8 = 0
	DiagSevWarning uint8 = 1
	DiagSevInfo    uint8 = 2
	DiagSevHint    uint8 = 3

	// Per-record flag bitmasks matching binhir-format.h verbatim.
	FieldFlagReadonly uint32 = 1 << 0
	FieldFlagOptional uint32 = 1 << 1
	FieldFlagStatic   uint32 = 1 << 2

	MethodFlagOverride uint32 = 1 << 0
	MethodFlagOptional uint32 = 1 << 1

	TypeFlagIsAbi uint32 = 1 << 0

	GlobalFlagMutable  uint32 = 1 << 0
	GlobalFlagExported uint32 = 1 << 1

	ParamFlagOptional uint32 = 1 << 0
	ParamFlagCaptured uint32 = 1 << 1

	CaptureFlagMutable uint32 = 1 << 0

	FnFlagExported  uint32 = 1 << 0
	FnFlagIsAbi     uint32 = 1 << 1
	FnFlagNeedsEnv  uint32 = 1 << 2
	FnFlagGenerator uint32 = 1 << 3

	StmtFlagMutable  uint32 = 1 << 0
	StmtFlagCaptured uint32 = 1 << 1
	StmtFlagHasCatch uint32 = 1 << 2
	StmtFlagFreshEnv uint32 = 1 << 3

	ObjPropFlagSpread uint32 = 1 << 0

	ExprFlagBoolVal  uint32 = 1 << 0
	ExprFlagPrefix   uint32 = 1 << 1
	ExprFlagOptional uint32 = 1 << 2
	ExprFlagDelegate uint32 = 1 << 3

	EcsV3FlagRollbackSafe uint32 = 1 << 0

	FieldMetaNetSync        uint32 = 1 << 0
	FieldMetaHasNetBits     uint32 = 1 << 1
	FieldMetaHasNetQuantize uint32 = 1 << 2

	FnMetaIsTest           uint32 = 1 << 0
	FnMetaTestDualTier     uint32 = 1 << 1
	FnMetaHasMaxFuel       uint32 = 1 << 2
	FnMetaHasMaxAllocBytes uint32 = 1 << 3
	FnMetaIsPropertyTest   uint32 = 1 << 4
	FnMetaRollbackSafe     uint32 = 1 << 5
	FnMetaIsCoroutine      uint32 = 1 << 6
	FnMetaIsValueCoroutine uint32 = 1 << 7
)

// Fixed wire record byte sizes verified against binhir-format.h static_asserts.
const (
	SpanRecBytes       = 28
	DiagRecBytes       = 32
	KvPairRecBytes     = 8
	FieldRecBytes      = 24
	MethodSlotRecBytes = 32
	TypeDeclRecBytes   = 80
	GlobalRecBytes     = 32
	ModuleRecBytes     = 32
	ParamRecBytes      = 24
	CaptureRecBytes    = 20
	EcsQueryRecBytes   = 16
	EcsFilterRecBytes  = 8
	EcsSystemRecBytes  = 52
	GpuBindingRecBytes = 20
	GpuSharedRecBytes  = 20
	GpuKernelRecBytes  = 40
	FunctionRecBytes   = 116
	SwitchCaseRecBytes = 16
	StmtRecBytes       = 116
	ObjPropRecBytes    = 12
	ExprRecBytes         = 116
	ProgramRecBytes      = 44
	EcsSystemV3RecBytes  = 52
	FieldMetaRecBytes    = 40
	FnMetaRecBytes       = 32
	UnionVariantRecBytes = 24
	ExprTypeArgsRecBytes = 12
)

type spanRec struct {
	fileStr   uint32
	start     int32
	end       int32
	startLine int32
	startCol  int32
	endLine   int32
	endCol    int32
}

type diagRec struct {
	codeStr      uint32
	ruleStr      uint32
	phaseStr     uint32
	severityStr  uint32
	messageStr   uint32
	spanID       uint32
	upstreamCode int32
	phaseU8      uint8
	severityU8   uint8
	reserved     uint16
}

type kvPairRec struct {
	keyStr uint32
	valStr uint32
}

type fieldRec struct {
	nameStr       uint32
	typeStr       uint32
	index         int32
	flags         uint32
	defaultExprID uint32
	spanID        uint32
}

type methodSlotRec struct {
	nameStr         uint32
	functionIDStr   uint32
	kindStr         uint32
	vtableSlot      int32
	flags           uint32
	paramTypesFirst uint32
	paramTypesCount uint32
	returnTypeStr   uint32
}

type typeDeclRec struct {
	idStr             uint32
	nameStr           uint32
	kindStr           uint32
	modulePathStr     uint32
	numericTypeID     int32
	baseClassStr      uint32
	implementsFirst   uint32
	implementsCount   uint32
	flags             uint32
	fieldsFirst       uint32
	fieldsCount       uint32
	staticFieldsFirst uint32
	staticFieldsCount uint32
	methodsFirst      uint32
	methodsCount      uint32
	constructorIDStr  uint32
	implClassesFirst  uint32
	implClassesCount  uint32
	layoutHashStr     uint32
	spanID            uint32
}

type globalRec struct {
	idStr         uint32
	nameStr       uint32
	modulePathStr uint32
	slotIndex     int32
	typeStr       uint32
	flags         uint32
	initExprID    uint32
	spanID        uint32
}

type moduleRec struct {
	pathStr        uint32
	importsFirst   uint32
	importsCount   uint32
	exportsFirst   uint32
	exportsCount   uint32
	initFnIDStr    uint32
	globalIDsFirst uint32
	globalIDsCount uint32
}

type paramRec struct {
	nameStr       uint32
	typeStr       uint32
	flags         uint32
	envSlot       int32
	defaultExprID uint32
	spanID        uint32
}

type captureRec struct {
	nameStr   uint32
	typeStr   uint32
	slotIndex int32
	flags     uint32
	depth     int32
}

type ecsQueryParamRec struct {
	paramIndex     int32
	componentStr   uint32
	componentIDStr uint32
	accessStr      uint32
}

type ecsFilterCompRec struct {
	componentStr   uint32
	componentIDStr uint32
}

type ecsSystemRec struct {
	nameStr           uint32
	queryParamStr     uint32
	commandParamStr   uint32
	accessesFirst     uint32
	accessesCount     uint32
	withFirst         uint32
	withCount         uint32
	withoutFirst      uint32
	withoutCount      uint32
	changedFirst      uint32
	changedCount      uint32
	scalarParamsFirst uint32
	scalarParamsCount uint32
}

type gpuBindingRec struct {
	paramIndex      int32
	nameStr         uint32
	binding         int32
	addressSpaceStr uint32
	elementTypeStr  uint32
}

type gpuSharedRec struct {
	nameStr        uint32
	elementTypeStr uint32
	count          int32
	byteSize       int32
	spanID         uint32
}

type gpuKernelRec struct {
	nameStr          uint32
	workgroupSize    int32
	workgroupDimX    int32
	workgroupDimY    int32
	workgroupDimZ    int32
	bindingsFirst    uint32
	bindingsCount    uint32
	sharedFirst      uint32
	sharedCount      uint32
	totalSharedBytes int32
}

type functionRec struct {
	idStr                uint32
	nameStr              uint32
	kindStr              uint32
	modulePathStr        uint32
	ownerClassStr        uint32
	parentFnIDStr        uint32
	flags                uint32
	paramsFirst          uint32
	paramsCount          uint32
	returnTypeStr        uint32
	capturesFirst        uint32
	capturesCount        uint32
	ownEnvFirst          uint32
	ownEnvCount          uint32
	markersFirst         uint32
	markersCount         uint32
	effectsFirst         uint32
	effectsCount         uint32
	directCallsFirst     uint32
	directCallsCount     uint32
	sigKeyStr            uint32
	sigHashStr           uint32
	effectHashStr        uint32
	captureLayoutHashStr uint32
	ecsSystemID          uint32
	gpuKernelID          uint32
	bodyFirst            uint32
	bodyCount            uint32
	spanID               uint32
}

type switchCaseRec struct {
	testExprID uint32
	bodyFirst  uint32
	bodyCount  uint32
	spanID     uint32
}

type stmtRec struct {
	kindStr        uint32
	nameStr        uint32
	typeStr        uint32
	flags          uint32
	envSlot        int32
	labelStr       uint32
	exprID         uint32
	initStmtID     uint32
	condExprID     uint32
	updateExprID   uint32
	thenFirst      uint32
	thenCount      uint32
	elseFirst      uint32
	elseCount      uint32
	bodyFirst      uint32
	bodyCount      uint32
	casesFirst     uint32
	casesCount     uint32
	catchVarStr    uint32
	catchTypeStr   uint32
	catchBodyFirst uint32
	catchBodyCount uint32
	finallyFirst   uint32
	finallyCount   uint32
	iterVarsFirst  uint32
	iterVarsCount  uint32
	iterTypesFirst uint32
	iterTypesCount uint32
	spanID         uint32
}

type objPropRec struct {
	keyStr      uint32
	valueExprID uint32
	flags       uint32
}

type exprRec struct {
	kindStr        uint32
	typeStr        uint32
	opStr          uint32
	nameStr        uint32
	targetStr      uint32
	intValStr      uint32
	floatValStr    uint32
	floatBitsStr   uint32
	flags          uint32
	strValStr      uint32
	codeUnitsFirst uint32
	codeUnitsCount uint32
	envDepth       int32
	envSlot        int32
	fieldIndex     int32
	vtableSlot     int32
	ownerTypeStr   uint32
	leftExprID     uint32
	rightExprID    uint32
	condExprID     uint32
	thenExprID     uint32
	elseExprID     uint32
	receiverExprID uint32
	argsFirst      uint32
	argsCount      uint32
	propsFirst     uint32
	propsCount     uint32
	convKindStr    uint32
	spanID         uint32
}

type programRec struct {
	schemaVersionStr    uint32
	targetStr           uint32
	rootFileStr         uint32
	initOrderFirst      uint32
	initOrderCount      uint32
	exportsFirst        uint32
	exportsCount        uint32
	staticSchemaKeyStr  uint32
	staticSchemaHashStr uint32
	abiHashStr          uint32
	reserved            uint32
}

type ecsSystemV3Rec struct {
	ecsSystemID     uint32
	stageStr        uint32
	beforeFirst     uint32
	beforeCount     uint32
	afterFirst      uint32
	afterCount      uint32
	onAddStr        uint32
	onRemoveStr     uint32
	hierarchyRelStr uint32
	pairsFirst      uint32
	pairsCount      uint32
	flags           uint32
	reserved        uint32
}

type fieldMetaRec struct {
	fieldID   uint32
	flags     uint32
	netBits   uint32
	reserved  uint32
	quantMin  float64
	quantMax  float64
	quantStep float64
}

type fnMetaRec struct {
	fnID          uint32
	flags         uint32
	maxFuel       uint64
	maxAllocBytes uint64
	propertyRuns  uint32
	reserved      uint32
}

type unionVariantRec struct {
	typeID           uint32
	discriminantStr  uint32
	discriminantBits uint16
	variantIndex     uint16
	variantNameStr   uint32
	tagValue         int32
	variantTypeStr   uint32
}

type exprTypeArgsRec struct {
	exprID         uint32
	typeArgsFirst  uint32
	typeArgsCount  uint32
}

func encodeDiagPhase(phase string) uint8 {
	switch phase {
	case "parse", "syntax":
		return DiagPhaseParse
	case "typecheck", "types":
		return DiagPhaseTypecheck
	case "hir", "semantic":
		return DiagPhaseHir
	case "borrow":
		return DiagPhaseBorrow
	case "effect":
		return DiagPhaseEffect
	case "verify":
		return DiagPhaseVerify
	case "module":
		return DiagPhaseModule
	default:
		return DiagPhaseUnknown
	}
}

func encodeDiagSeverity(sev string) uint8 {
	switch sev {
	case "warning":
		return DiagSevWarning
	case "info":
		return DiagSevInfo
	case "hint":
		return DiagSevHint
	default:
		return DiagSevError
	}
}
