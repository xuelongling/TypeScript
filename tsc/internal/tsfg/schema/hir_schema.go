// SPDX-License-Identifier: Apache-2.0
// Canonical Typed HIR Schema (`tsfg.hir.v1`) emitted by the official Go TypeScript 7.0.2 Frontend.
// Consumed directly by the unified C++ MLIR Core IR (`tsfg-core-ir.exe --tsfg-unified-v1`).
package schema

type InputFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	SHA256  string `json:"sha256,omitempty"`
}

type Request struct {
	RootFile string      `json:"rootFile"`
	Files    []InputFile `json:"files"`
	Target   string      `json:"target,omitempty"`
}

type Span struct {
	File      string `json:"file"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
	StartLine int    `json:"startLine"`
	StartCol  int    `json:"startCol"`
	EndLine   int    `json:"endLine"`
	EndCol    int    `json:"endCol"`
}

type Diagnostic struct {
	Code         string `json:"code"`
	RuleID       string `json:"ruleId"`
	Phase        string `json:"phase"`
	Severity     string `json:"severity"`
	Message      string `json:"message"`
	Span         Span   `json:"span"`
	UpstreamCode int32  `json:"upstreamCode,omitempty"`
}

type Field struct {
	Name           string  `json:"name"`
	Type           string  `json:"type"`
	Index          int     `json:"index"`
	Readonly       bool    `json:"readonly,omitempty"`
	Optional       bool    `json:"optional,omitempty"`
	Static         bool    `json:"static,omitempty"`
	NetSync        bool    `json:"netSync,omitempty"`
	HasNetBits     bool    `json:"hasNetBits,omitempty"`
	NetBits        uint32  `json:"netBits,omitempty"`
	HasNetQuantize bool    `json:"hasNetQuantize,omitempty"`
	QuantMin       float64 `json:"quantMin,omitempty"`
	QuantMax       float64 `json:"quantMax,omitempty"`
	QuantStep      float64 `json:"quantStep,omitempty"`
	DefaultVal     *Expr   `json:"defaultVal,omitempty"`
	Span           Span    `json:"span"`
}

type UnionVariant struct {
	Name     string `json:"name"`
	TagValue int32  `json:"tagValue"`
	Type     string `json:"type"`
}

type FnMeta struct {
	IsTest           bool   `json:"isTest,omitempty"`
	TestDualTier     bool   `json:"testDualTier,omitempty"`
	HasMaxFuel       bool   `json:"hasMaxFuel,omitempty"`
	MaxFuel          uint64 `json:"maxFuel,omitempty"`
	HasMaxAllocBytes bool   `json:"hasMaxAllocBytes,omitempty"`
	MaxAllocBytes    uint64 `json:"maxAllocBytes,omitempty"`
	IsPropertyTest   bool   `json:"isPropertyTest,omitempty"`
	PropertyRuns     uint32 `json:"propertyRuns,omitempty"`
	RollbackSafe     bool   `json:"rollbackSafe,omitempty"`
	IsCoroutine      bool   `json:"isCoroutine,omitempty"`
	IsValueCoroutine bool   `json:"isValueCoroutine,omitempty"`
}

type MethodSlot struct {
	Name       string   `json:"name"`
	FunctionID string   `json:"functionId"`
	Kind       string   `json:"kind"` // "method" | "getter" | "setter" | "static_method"
	VtableSlot int      `json:"vtableSlot"`
	Override   bool     `json:"override,omitempty"`
	Optional   bool     `json:"optional,omitempty"`
	ParamTypes []string `json:"paramTypes,omitempty"`
	ReturnType string   `json:"returnType,omitempty"`
}

type TypeDecl struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Kind              string         `json:"kind"` // "class" | "value" | "component" | "interface" | "struct_lit" | "tuple" | "tagged_union"
	ModulePath        string         `json:"modulePath"`
	NumericTypeID     int            `json:"numericTypeId"`
	BaseClass         string         `json:"baseClass,omitempty"`
	Implements        []string       `json:"implements,omitempty"`
	IsAbi             bool           `json:"isAbi,omitempty"`
	Fields            []Field        `json:"fields"`
	StaticFields      []Field        `json:"staticFields,omitempty"`
	Methods           []MethodSlot   `json:"methods,omitempty"`
	ConstructorID     string         `json:"constructorId,omitempty"`
	ImplementingID    []string       `json:"implementingClasses,omitempty"` // for interfaces: concrete class IDs
	DiscriminantField string         `json:"discriminantField,omitempty"`
	DiscriminantBits  uint16         `json:"discriminantBits,omitempty"`
	Variants          []UnionVariant `json:"variants,omitempty"`
	LayoutHash        string         `json:"layoutHash"`
	Span              Span           `json:"span"`
}

type Global struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ModulePath string `json:"modulePath"`
	SlotIndex  int    `json:"slotIndex"`
	Type       string `json:"type"`
	Mutable    bool   `json:"mutable"`
	Exported   bool   `json:"exported,omitempty"`
	InitExpr   *Expr  `json:"initExpr,omitempty"`
	Span       Span   `json:"span"`
}

type Param struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Optional   bool   `json:"optional,omitempty"`
	NoEscape   bool   `json:"noEscape,omitempty"`
	Captured   bool   `json:"captured,omitempty"`
	EnvSlot    int    `json:"envSlot,omitempty"`
	DefaultVal *Expr  `json:"defaultVal,omitempty"`
	Span       Span   `json:"span"`
}

type Capture struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	SlotIndex int    `json:"slotIndex"`
	Mutable   bool   `json:"mutable"`
	Depth     int    `json:"depth"` // 0 = immediate parent real env frame, 1 = next enclosing real env frame (skipping empty-env intermediates)
}

type EcsQueryParam struct {
	ParamIndex  int    `json:"paramIndex"`
	Component   string `json:"component"`
	ComponentID string `json:"componentId,omitempty"`
	Access      string `json:"access"` // "read" | "write"
}

type EcsFilterComponent struct {
	Component   string `json:"component"`
	ComponentID string `json:"componentId,omitempty"`
}

type EcsSystem struct {
	Name              string               `json:"name"`
	QueryParam        string               `json:"queryParam"`
	CommandParam      string               `json:"commandParam,omitempty"`
	Accesses          []EcsQueryParam      `json:"accesses"`
	WithComponents    []EcsFilterComponent `json:"withComponents,omitempty"`
	WithoutComponents []EcsFilterComponent `json:"withoutComponents,omitempty"`
	ChangedComponents []EcsFilterComponent `json:"changedComponents,omitempty"`
	ScalarParam       []Param              `json:"scalarParams,omitempty"`
	Stage             string               `json:"stage,omitempty"`
	Before            []string             `json:"before,omitempty"`
	After             []string             `json:"after,omitempty"`
	OnAdd             string               `json:"onAdd,omitempty"`
	OnRemove          string               `json:"onRemove,omitempty"`
	HierarchyRelation string               `json:"hierarchyRelation,omitempty"`
	Pairs             []EcsFilterComponent `json:"pairs,omitempty"`
	RollbackSafe      bool                 `json:"rollbackSafe,omitempty"`
}

type GpuBinding struct {
	ParamIndex   int    `json:"paramIndex"`
	Name         string `json:"name"`
	Binding      int    `json:"binding"`
	AddressSpace string `json:"addressSpace"` // "storage_readonly" | "storage_readwrite" | "uniform"
	ElementType  string `json:"elementType"`
}

type GpuWorkgroupShared struct {
	Name        string `json:"name,omitempty"`
	ElementType string `json:"elementType"`
	Count       int    `json:"count"`
	ByteSize    int    `json:"byteSize"`
	Span        Span   `json:"span"`
}

type GpuKernel struct {
	Name             string               `json:"name"`
	WorkgroupSize    int                  `json:"workgroupSize"`
	WorkgroupDims    []int                `json:"workgroupDims,omitempty"`
	Bindings         []GpuBinding         `json:"bindings"`
	SharedBuffers    []GpuWorkgroupShared `json:"sharedBuffers,omitempty"`
	TotalSharedBytes int                  `json:"totalSharedBytes,omitempty"`
}

type Function struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Kind              string     `json:"kind"` // "function" | "method" | "getter" | "setter" | "constructor" | "static_method" | "closure" | "module_init" | "ecs_system" | "gpu_kernel"
	ModulePath        string     `json:"modulePath"`
	OwnerClass        string     `json:"ownerClass,omitempty"`
	ParentFnID        string     `json:"parentFnId,omitempty"`
	Exported          bool       `json:"exported,omitempty"`
	IsAbi             bool       `json:"isAbi,omitempty"`
	IsGenerator       bool       `json:"isGenerator,omitempty"`
	Params            []Param    `json:"params"`
	ReturnType        string     `json:"returnType"`
	Captures          []Capture  `json:"captures,omitempty"`
	NeedsEnv          bool       `json:"needsEnv,omitempty"`
	OwnEnvSlots       []Capture  `json:"ownEnvSlots,omitempty"`
	Markers           []string   `json:"markers,omitempty"`
	Effects           []string   `json:"effects"`
	DirectCalls       []string   `json:"directCalls,omitempty"`
	SignatureKey      string     `json:"signatureKey"`
	SignatureHash     string     `json:"signatureHash"`
	EffectHash        string     `json:"effectHash"`
	CaptureLayoutHash string     `json:"captureLayoutHash"`
	EcsSystem         *EcsSystem `json:"ecsSystem,omitempty"`
	GpuKernel         *GpuKernel `json:"gpuKernel,omitempty"`
	FnMeta            *FnMeta    `json:"fnMeta,omitempty"`
	Body              []Stmt     `json:"body"`
	Span              Span       `json:"span"`
}

type SwitchCase struct {
	Test *Expr  `json:"test,omitempty"` // nil = default
	Body []Stmt `json:"body"`
	Span Span   `json:"span"`
}

type Stmt struct {
	Kind      string       `json:"kind"` // "var" | "expr" | "return" | "if" | "while" | "do_while" | "for" | "for_of" | "switch" | "break" | "continue" | "try" | "throw" | "block" | "labeled" | "ecs_for_query"
	Name      string       `json:"name,omitempty"`
	Type      string       `json:"type,omitempty"`
	Mutable   bool         `json:"mutable,omitempty"`
	Captured  bool         `json:"captured,omitempty"`
	EnvSlot   int          `json:"envSlot,omitempty"`
	Label     string       `json:"label,omitempty"`
	Expr      *Expr        `json:"expr,omitempty"`
	Init      *Stmt        `json:"init,omitempty"`
	Cond      *Expr        `json:"cond,omitempty"`
	Update    *Expr        `json:"update,omitempty"`
	Then      []Stmt       `json:"then,omitempty"`
	Else      []Stmt       `json:"else,omitempty"`
	Body      []Stmt       `json:"body,omitempty"`
	Cases     []SwitchCase `json:"cases,omitempty"`
	CatchVar  string       `json:"catchVar,omitempty"`
	CatchType string       `json:"catchType,omitempty"`
	HasCatch  bool         `json:"hasCatch,omitempty"`
	CatchBody []Stmt       `json:"catchBody,omitempty"`
	Finally   []Stmt       `json:"finally,omitempty"`
	IterVars  []string     `json:"iterVars,omitempty"`
	IterTypes []string     `json:"iterTypes,omitempty"`
	FreshEnv  bool         `json:"freshEnv,omitempty"` // true when loop body creates closures capturing loop vars
	Span      Span         `json:"span"`
}

type ObjProp struct {
	Key    string `json:"key"`
	Value  *Expr  `json:"value"`
	Spread bool   `json:"spread,omitempty"`
}

type Expr struct {
	Kind       string    `json:"kind"` // "int_lit"|"float_lit"|"bool_lit"|"str_lit"|"undef"|"null"|"this"|"local"|"env_var"|"global"|"fn_ref"|"binary"|"unary"|"assign"|"ternary"|"call"|"call_indirect"|"method_call"|"super_ctor"|"super_method"|"new"|"prop_get"|"prop_set"|"elem_get"|"elem_set"|"array_lit"|"object_lit"|"tuple_lit"|"closure"|"typeof"|"instanceof"|"cast"|"non_null"|"opt_prop"|"opt_elem"|"opt_call"|"nullish"|"convert"|"read_span"|"mut_span"|"string_view"|"math_op"|"str_op"|"arr_op"|"map_op"|"set_op"|"vec_op"|"byte_op"|"scratch_op"|"ecs_cmd"|"gpu_builtin"|"gpu_shared"|"gpu_atomic"|"seq"|"spread"
	Type       string    `json:"type"`
	Op         string    `json:"op,omitempty"`
	Name       string    `json:"name,omitempty"`
	Target     string    `json:"target,omitempty"` // functionId, globalId, classId, etc.
	IntVal     string    `json:"intVal,omitempty"`
	FloatVal   string    `json:"floatVal,omitempty"`
	FloatBits  string    `json:"floatBits,omitempty"`
	BoolVal    bool      `json:"boolVal,omitempty"`
	StrVal     string    `json:"strVal,omitempty"`
	CodeUnits  []uint16  `json:"codeUnits,omitempty"`
	EnvDepth   int       `json:"envDepth,omitempty"`
	EnvSlot    int       `json:"envSlot,omitempty"`
	FieldIndex int       `json:"fieldIndex,omitempty"`
	VtableSlot int       `json:"vtableSlot,omitempty"`
	OwnerType  string    `json:"ownerType,omitempty"`
	Left       *Expr     `json:"left,omitempty"`
	Right      *Expr     `json:"right,omitempty"`
	Cond       *Expr     `json:"cond,omitempty"`
	Then       *Expr     `json:"then,omitempty"`
	Else       *Expr     `json:"else,omitempty"`
	Receiver   *Expr     `json:"receiver,omitempty"`
	Args       []*Expr   `json:"args,omitempty"`
	Props      []ObjProp `json:"props,omitempty"`
	Prefix     bool      `json:"prefix,omitempty"`
	Optional   bool      `json:"optional,omitempty"`
	Delegate   bool      `json:"delegate,omitempty"`
	ConvKind   string    `json:"convKind,omitempty"` // "checked"|"wrap"|"reinterpret"
	TypeArgs   []string  `json:"typeArgs,omitempty"`
	Span       Span      `json:"span"`
}

type Module struct {
	Path      string            `json:"path"`
	Imports   []string          `json:"imports"`
	Exports   map[string]string `json:"exports"` // exportedName -> targetId (fnId or globalId or typeId)
	InitFnID  string            `json:"initFnId"`
	GlobalIDs []string          `json:"globalIds"`
}

type Program struct {
	SchemaVersion    string            `json:"schemaVersion"`
	Target           string            `json:"target"`
	RootFile         string            `json:"rootFile"`
	Modules          []Module          `json:"modules"`
	InitOrder        []string          `json:"initOrder"` // module initFnIds in topological dependency order
	Types            []TypeDecl        `json:"types"`
	Globals          []Global          `json:"globals"`
	Functions        []Function        `json:"functions"`
	Exports          map[string]string `json:"exports"` // root module exported fn/global name -> ID
	StaticSchemaKey  string            `json:"staticSchemaKey"`
	StaticSchemaHash string            `json:"staticSchemaHash"`
	AbiHash          string            `json:"abiHash"`
	Diagnostics      []Diagnostic      `json:"diagnostics,omitempty"`
}

type Response struct {
	Status      string       `json:"status"` // "ok" | "error"
	Program     *Program     `json:"program,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// CallableArm describes a single callable signature arm (shared by compat, borrow, and hir).
type CallableArm struct {
	Params []string
	Ret    string
}
