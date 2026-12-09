// SPDX-License-Identifier: Apache-2.0
// Canonical Typed HIR Schema (`tsfg.hir.v1`) emitted by the official Go TypeScript 7.0.2 Frontend.
// Consumed directly by the unified C++ MLIR Core IR (`tsfg-core-ir.exe --tsfg-unified-v1`).
package main

type inputFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	SHA256  string `json:"sha256,omitempty"`
}

type tsfgHirRequest struct {
	RootFile string      `json:"rootFile"`
	Files    []inputFile `json:"files"`
	Target   string      `json:"target,omitempty"`
}

type tsfgHirSpan struct {
	File      string `json:"file"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
	StartLine int    `json:"startLine"`
	StartCol  int    `json:"startCol"`
	EndLine   int    `json:"endLine"`
	EndCol    int    `json:"endCol"`
}

type tsfgHirDiagnostic struct {
	Code         string      `json:"code"`
	RuleID       string      `json:"ruleId"`
	Phase        string      `json:"phase"`
	Severity     string      `json:"severity"`
	Message      string      `json:"message"`
	Span         tsfgHirSpan `json:"span"`
	UpstreamCode int32       `json:"upstreamCode,omitempty"`
}

type tsfgHirField struct {
	Name       string       `json:"name"`
	Type       string       `json:"type"`
	Index      int          `json:"index"`
	Readonly   bool         `json:"readonly,omitempty"`
	Optional   bool         `json:"optional,omitempty"`
	Static     bool         `json:"static,omitempty"`
	DefaultVal *tsfgHirExpr `json:"defaultVal,omitempty"`
	Span       tsfgHirSpan  `json:"span"`
}

type tsfgHirMethodSlot struct {
	Name       string   `json:"name"`
	FunctionID string   `json:"functionId"`
	Kind       string   `json:"kind"` // "method" | "getter" | "setter" | "static_method"
	VtableSlot int      `json:"vtableSlot"`
	Override   bool     `json:"override,omitempty"`
	Optional   bool     `json:"optional,omitempty"`
	ParamTypes []string `json:"paramTypes,omitempty"`
	ReturnType string   `json:"returnType,omitempty"`
}

type tsfgHirTypeDecl struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Kind           string              `json:"kind"` // "class" | "value" | "component" | "interface" | "struct_lit" | "tuple"
	ModulePath     string              `json:"modulePath"`
	NumericTypeID  int                 `json:"numericTypeId"`
	BaseClass      string              `json:"baseClass,omitempty"`
	Implements     []string            `json:"implements,omitempty"`
	IsAbi          bool                `json:"isAbi,omitempty"`
	Fields         []tsfgHirField      `json:"fields"`
	StaticFields   []tsfgHirField      `json:"staticFields,omitempty"`
	Methods        []tsfgHirMethodSlot `json:"methods,omitempty"`
	ConstructorID  string              `json:"constructorId,omitempty"`
	ImplementingID []string            `json:"implementingClasses,omitempty"` // for interfaces: concrete class IDs
	LayoutHash     string              `json:"layoutHash"`
	Span           tsfgHirSpan         `json:"span"`
}

type tsfgHirGlobal struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	ModulePath string       `json:"modulePath"`
	SlotIndex  int          `json:"slotIndex"`
	Type       string       `json:"type"`
	Mutable    bool         `json:"mutable"`
	Exported   bool         `json:"exported,omitempty"`
	InitExpr   *tsfgHirExpr `json:"initExpr,omitempty"`
	Span       tsfgHirSpan  `json:"span"`
}

type tsfgHirParam struct {
	Name       string       `json:"name"`
	Type       string       `json:"type"`
	Optional   bool         `json:"optional,omitempty"`
	Captured   bool         `json:"captured,omitempty"`
	EnvSlot    int          `json:"envSlot,omitempty"`
	DefaultVal *tsfgHirExpr `json:"defaultVal,omitempty"`
	Span       tsfgHirSpan  `json:"span"`
}

type tsfgHirCapture struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	SlotIndex int    `json:"slotIndex"`
	Mutable   bool   `json:"mutable"`
	Depth     int    `json:"depth"` // 0 = immediate parent real env frame, 1 = next enclosing real env frame (skipping empty-env intermediates)
}

type tsfgHirEcsQueryParam struct {
	ParamIndex  int    `json:"paramIndex"`
	Component   string `json:"component"`
	ComponentID string `json:"componentId,omitempty"`
	Access      string `json:"access"` // "read" | "write"
}

type tsfgHirEcsSystem struct {
	Name        string                 `json:"name"`
	QueryParam  string                 `json:"queryParam"`
	Accesses    []tsfgHirEcsQueryParam `json:"accesses"`
	ScalarParam []tsfgHirParam         `json:"scalarParams,omitempty"`
}

type tsfgHirGpuBinding struct {
	ParamIndex   int    `json:"paramIndex"`
	Name         string `json:"name"`
	Binding      int    `json:"binding"`
	AddressSpace string `json:"addressSpace"` // "storage_readonly" | "storage_readwrite" | "uniform"
	ElementType  string `json:"elementType"`
}

type tsfgHirGpuKernel struct {
	Name          string              `json:"name"`
	WorkgroupSize int                 `json:"workgroupSize"`
	Bindings      []tsfgHirGpuBinding `json:"bindings"`
}

type tsfgHirFunction struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Kind              string            `json:"kind"` // "function" | "method" | "getter" | "setter" | "constructor" | "static_method" | "closure" | "module_init" | "ecs_system" | "gpu_kernel"
	ModulePath        string            `json:"modulePath"`
	OwnerClass        string            `json:"ownerClass,omitempty"`
	ParentFnID        string            `json:"parentFnId,omitempty"`
	Exported          bool              `json:"exported,omitempty"`
	IsAbi             bool              `json:"isAbi,omitempty"`
	Params            []tsfgHirParam    `json:"params"`
	ReturnType        string            `json:"returnType"`
	Captures          []tsfgHirCapture  `json:"captures,omitempty"`
	NeedsEnv          bool              `json:"needsEnv,omitempty"`
	OwnEnvSlots       []tsfgHirCapture  `json:"ownEnvSlots,omitempty"`
	Effects           []string          `json:"effects"`
	DirectCalls       []string          `json:"directCalls,omitempty"`
	SignatureKey      string            `json:"signatureKey"`
	SignatureHash     string            `json:"signatureHash"`
	EffectHash        string            `json:"effectHash"`
	CaptureLayoutHash string            `json:"captureLayoutHash"`
	EcsSystem         *tsfgHirEcsSystem `json:"ecsSystem,omitempty"`
	GpuKernel         *tsfgHirGpuKernel `json:"gpuKernel,omitempty"`
	Body              []tsfgHirStmt     `json:"body"`
	Span              tsfgHirSpan       `json:"span"`
}

type tsfgHirSwitchCase struct {
	Test *tsfgHirExpr  `json:"test,omitempty"` // nil = default
	Body []tsfgHirStmt `json:"body"`
	Span tsfgHirSpan   `json:"span"`
}

type tsfgHirStmt struct {
	Kind       string              `json:"kind"` // "var" | "expr" | "return" | "if" | "while" | "do_while" | "for" | "for_of" | "switch" | "break" | "continue" | "try" | "throw" | "block" | "labeled" | "ecs_for_query"
	Name       string              `json:"name,omitempty"`
	Type       string              `json:"type,omitempty"`
	Mutable    bool                `json:"mutable,omitempty"`
	Captured   bool                `json:"captured,omitempty"`
	EnvSlot    int                 `json:"envSlot,omitempty"`
	Label      string              `json:"label,omitempty"`
	Expr       *tsfgHirExpr        `json:"expr,omitempty"`
	Init       *tsfgHirStmt        `json:"init,omitempty"`
	Cond       *tsfgHirExpr        `json:"cond,omitempty"`
	Update     *tsfgHirExpr        `json:"update,omitempty"`
	Then       []tsfgHirStmt       `json:"then,omitempty"`
	Else       []tsfgHirStmt       `json:"else,omitempty"`
	Body       []tsfgHirStmt       `json:"body,omitempty"`
	Cases      []tsfgHirSwitchCase `json:"cases,omitempty"`
	CatchVar   string              `json:"catchVar,omitempty"`
	CatchType  string              `json:"catchType,omitempty"`
	HasCatch   bool                `json:"hasCatch,omitempty"`
	CatchBody  []tsfgHirStmt       `json:"catchBody,omitempty"`
	Finally    []tsfgHirStmt       `json:"finally,omitempty"`
	IterVars   []string            `json:"iterVars,omitempty"`
	IterTypes  []string            `json:"iterTypes,omitempty"`
	FreshEnv   bool                `json:"freshEnv,omitempty"` // true when loop body creates closures capturing loop vars
	Span       tsfgHirSpan         `json:"span"`
}

type tsfgHirObjProp struct {
	Key    string       `json:"key"`
	Value  *tsfgHirExpr `json:"value"`
	Spread bool         `json:"spread,omitempty"`
}

type tsfgHirExpr struct {
	Kind        string           `json:"kind"` // "int_lit"|"float_lit"|"bool_lit"|"str_lit"|"undef"|"null"|"this"|"local"|"env_var"|"global"|"fn_ref"|"binary"|"unary"|"assign"|"ternary"|"call"|"call_indirect"|"method_call"|"super_ctor"|"super_method"|"new"|"prop_get"|"prop_set"|"elem_get"|"elem_set"|"array_lit"|"object_lit"|"tuple_lit"|"closure"|"typeof"|"instanceof"|"cast"|"non_null"|"opt_prop"|"opt_elem"|"opt_call"|"nullish"|"convert"|"read_span"|"mut_span"|"string_view"|"math_op"|"str_op"|"arr_op"|"map_op"|"set_op"|"gpu_builtin"|"seq"|"spread"
	Type        string           `json:"type"`
	Op          string           `json:"op,omitempty"`
	Name        string           `json:"name,omitempty"`
	Target      string           `json:"target,omitempty"` // functionId, globalId, classId, etc.
	IntVal      string           `json:"intVal,omitempty"`
	FloatVal    string           `json:"floatVal,omitempty"`
	FloatBits   string           `json:"floatBits,omitempty"`
	BoolVal     bool             `json:"boolVal,omitempty"`
	StrVal      string           `json:"strVal,omitempty"`
	CodeUnits   []uint16         `json:"codeUnits,omitempty"`
	EnvDepth    int              `json:"envDepth,omitempty"`
	EnvSlot     int              `json:"envSlot,omitempty"`
	FieldIndex  int              `json:"fieldIndex,omitempty"`
	VtableSlot  int              `json:"vtableSlot,omitempty"`
	OwnerType   string           `json:"ownerType,omitempty"`
	Left        *tsfgHirExpr     `json:"left,omitempty"`
	Right       *tsfgHirExpr     `json:"right,omitempty"`
	Cond        *tsfgHirExpr     `json:"cond,omitempty"`
	Then        *tsfgHirExpr     `json:"then,omitempty"`
	Else        *tsfgHirExpr     `json:"else,omitempty"`
	Receiver    *tsfgHirExpr     `json:"receiver,omitempty"`
	Args        []*tsfgHirExpr   `json:"args,omitempty"`
	Props       []tsfgHirObjProp `json:"props,omitempty"`
	Prefix      bool             `json:"prefix,omitempty"`
	Optional    bool             `json:"optional,omitempty"`
	ConvKind    string           `json:"convKind,omitempty"` // "checked"|"wrap"|"reinterpret"
	Span        tsfgHirSpan      `json:"span"`
}

type tsfgHirModule struct {
	Path      string            `json:"path"`
	Imports   []string          `json:"imports"`
	Exports   map[string]string `json:"exports"` // exportedName -> targetId (fnId or globalId or typeId)
	InitFnID  string            `json:"initFnId"`
	GlobalIDs []string          `json:"globalIds"`
}

type tsfgHirProgram struct {
	SchemaVersion    string              `json:"schemaVersion"`
	Target           string              `json:"target"`
	RootFile         string              `json:"rootFile"`
	Modules          []tsfgHirModule     `json:"modules"`
	InitOrder        []string            `json:"initOrder"` // module initFnIds in topological dependency order
	Types            []tsfgHirTypeDecl   `json:"types"`
	Globals          []tsfgHirGlobal     `json:"globals"`
	Functions        []tsfgHirFunction   `json:"functions"`
	Exports          map[string]string   `json:"exports"` // root module exported fn/global name -> ID
	StaticSchemaKey  string              `json:"staticSchemaKey"`
	StaticSchemaHash string              `json:"staticSchemaHash"`
	AbiHash          string              `json:"abiHash"`
	Diagnostics      []tsfgHirDiagnostic `json:"diagnostics,omitempty"`
}

type tsfgHirResponse struct {
	Status      string              `json:"status"` // "ok" | "error"
	Program     *tsfgHirProgram     `json:"program,omitempty"`
	Diagnostics []tsfgHirDiagnostic `json:"diagnostics,omitempty"`
}
