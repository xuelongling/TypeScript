// SPDX-License-Identifier: Apache-2.0
// Array v8 describes logical checked source; consumers own storage and effects.
package main

import _ "embed"

//go:embed testdata/array-facts-v8/schema.json
var arrayGenericSchema []byte

//go:embed testdata/array-facts-v8/minimal-arrays-v8.d.ts
var arrayGenericDeclarations []byte

//go:embed testdata/array-facts-v9/schema.json
var arrayGenericV9Schema []byte

//go:embed testdata/array-facts-v9/minimal-arrays-v9.d.ts
var arrayGenericV9Declarations []byte

//go:embed testdata/array-facts-v10/schema.json
var arrayGenericV10Schema []byte

//go:embed testdata/array-facts-v10/minimal-arrays-v10.d.ts
var arrayGenericV10Declarations []byte

//go:embed testdata/array-facts-v11/schema.json
var arrayGenericV11Schema []byte

//go:embed testdata/array-facts-v11/minimal-arrays-v11.d.ts
var arrayGenericV11Declarations []byte

type arrayFactsStringIndex struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	OwnerType        string `json:"ownerType"`
	SourcePath       string `json:"sourcePath"`
	DeclarationRange span   `json:"declarationRange"`
	NameRange        span   `json:"nameRange"`
}

type arrayFactsStringSlice struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	OwnerType        string `json:"ownerType"`
	SourcePath       string `json:"sourcePath"`
	DeclarationRange span   `json:"declarationRange"`
	NameRange        span   `json:"nameRange"`
}

type arrayGenericType struct {
	Parameters          *[]string                 `json:"parameters,omitzero"`
	ReturnType          string                    `json:"returnType,omitempty"`
	ID                  string                    `json:"id"`
	Kind                string                    `json:"kind"`
	Name                string                    `json:"name,omitempty"`
	ElementType         string                    `json:"elementType,omitempty"`
	Members             []string                  `json:"members,omitempty"`
	SourcePath          string                    `json:"sourcePath,omitempty"`
	DeclarationRange    *span                     `json:"declarationRange,omitempty"`
	NameRange           *span                     `json:"nameRange,omitempty"`
	IndexSignatureRange *span                     `json:"indexSignatureRange,omitempty"`
	NominalKey          *nominalKey               `json:"nominalKey,omitempty"`
	MarkerOrigin        *markerOrigin             `json:"markerOrigin,omitempty"`
	RuntimeKey          string                    `json:"runtimeKey,omitempty"`
	Base                string                    `json:"base,omitempty"`
	Methods             []string                  `json:"methods,omitempty"`
	Fields              *[]arrayGenericField      `json:"fields,omitzero"`
	Constructor         *arrayGenericFunction     `json:"constructor"`
	Construction        *arrayGenericConstruction `json:"construction,omitempty"`
}
type arrayGenericConstruction struct {
	ID                   string                `json:"id"`
	Kind                 string                `json:"kind"`
	Access               string                `json:"access"`
	Signature            arrayGenericSignature `json:"signature"`
	Parameters           []classParameter      `json:"parameters"`
	ImplicitForward      *classImplicitForward `json:"implicitForward"`
	InitializationPhase  string                `json:"initializationPhase"`
	InitializationFields []string              `json:"initializationFields"`
	Origin               classAnchor           `json:"origin"`
}
type arrayGenericField struct {
	Access           string                  `json:"access,omitempty"`
	ParameterBinding string                  `json:"parameterBinding,omitempty"`
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	Type             string                  `json:"type"`
	Readonly         bool                    `json:"readonly"`
	Origin           classAnchor             `json:"origin"`
	Initializer      *arrayGenericExpression `json:"initializer,omitempty"`
}
type arrayGenericSignature struct {
	MinimumArgumentCount *int     `json:"minimumArgumentCount,omitempty"`
	ID                   string   `json:"id"`
	SourcePath           string   `json:"sourcePath"`
	DeclarationRange     span     `json:"declarationRange"`
	Parameters           []string `json:"parameters"`
	ReturnType           string   `json:"returnType"`
}
type arrayGenericCompatibilityDependency struct {
	SourceType string `json:"sourceType"`
	TargetType string `json:"targetType"`
}
type arrayGenericCompatibilityWitness struct {
	Compatibility classCompatibility                    `json:"compatibility"`
	Dependencies  []arrayGenericCompatibilityDependency `json:"dependencies"`
}
type arrayGenericEntryCompatibilityRoots struct {
	FunctionID       string                                `json:"functionId"`
	ParameterBinding string                                `json:"parameterBinding"`
	ViewType         string                                `json:"viewType"`
	Origin           classAnchor                           `json:"origin"`
	Roots            []arrayGenericCompatibilityDependency `json:"roots"`
}
type arrayGenericTarget struct {
	Kind      string                  `json:"kind"`
	Type      string                  `json:"type"`
	Range     span                    `json:"range"`
	Receiver  *arrayGenericExpression `json:"receiver,omitempty"`
	Index     *arrayGenericExpression `json:"index,omitempty"`
	Binding   string                  `json:"binding,omitempty"`
	Property  string                  `json:"property,omitempty"`
	NameRange *span                   `json:"nameRange,omitempty"`
}
type arrayGenericExpression struct {
	FunctionID         string                                `json:"functionId,omitempty"`
	CompatibilityRoots []arrayGenericCompatibilityDependency `json:"compatibilityRoots,omitempty"`
	Kind               string                                `json:"kind"`
	Type               string                                `json:"type"`
	FlowType           string                                `json:"flowType"`
	Range              span                                  `json:"range"`
	Token              string                                `json:"token,omitempty"`
	Decimal            string                                `json:"decimal,omitempty"`
	Bits               string                                `json:"bits,omitempty"`
	CodeUnits          *[]int32                              `json:"codeUnits,omitzero"`
	Binding            string                                `json:"binding,omitempty"`
	Callee             string                                `json:"callee,omitempty"`
	CalleeRange        *span                                 `json:"calleeRange,omitempty"`
	Signature          *arrayGenericSignature                `json:"signature,omitempty"`
	Arguments          *[]arrayGenericExpression             `json:"arguments,omitzero"`
	AllocationSite     string                                `json:"allocationSite,omitempty"`
	Elements           *[]arrayGenericExpression             `json:"elements,omitzero"`
	Receiver           *arrayGenericExpression               `json:"receiver,omitempty"`
	Index              *arrayGenericExpression               `json:"index,omitempty"`
	Expression         *arrayGenericExpression               `json:"expression,omitempty"`
	AnnotationRange    *span                                 `json:"annotationRange,omitempty"`
	Operator           string                                `json:"operator,omitempty"`
	OperatorRange      *span                                 `json:"operatorRange,omitempty"`
	Prefix             *bool                                 `json:"prefix,omitempty"`
	Target             *arrayGenericTarget                   `json:"target,omitempty"`
	Value              *arrayGenericExpression               `json:"value,omitempty"`
	Left               *arrayGenericExpression               `json:"left,omitempty"`
	Right              *arrayGenericExpression               `json:"right,omitempty"`
	Property           string                                `json:"property,omitempty"`
	NameRange          *span                                 `json:"nameRange,omitempty"`
}
type arrayGenericStatement struct {
	NameRange       *span                    `json:"nameRange,omitempty"`
	AnnotationRange *span                    `json:"annotationRange,omitempty"`
	FunctionID      string                   `json:"functionId,omitempty"`
	TryBlock        *commonProgramBlock      `json:"tryBlock,omitempty"`
	CatchClause     *commonProgramCatch      `json:"catchClause,omitempty"`
	FinallyBlock    *commonProgramBlock      `json:"finallyBlock,omitempty"`
	Kind            string                   `json:"kind"`
	Range           span                     `json:"range"`
	Binding         string                   `json:"binding,omitempty"`
	Initializer     *arrayGenericExpression  `json:"initializer,omitempty"`
	Value           *arrayGenericExpression  `json:"value,omitempty"`
	Condition       *arrayGenericExpression  `json:"condition,omitempty"`
	Then            *[]arrayGenericStatement `json:"then,omitzero"`
	Else            *[]arrayGenericStatement `json:"else,omitzero"`
	Body            *[]arrayGenericStatement `json:"body,omitzero"`
}
type arrayGenericFunction struct {
	ParameterInitialization *commonProgramParameterInitialization `json:"parameterInitialization,omitempty"`
	LexicalParent           **string                              `json:"lexicalParent,omitzero"`
	DeclarationScope        *span                                 `json:"declarationScope,omitempty"`
	Captures                *[]commonProgramCapture               `json:"captures,omitzero"`
	Access                  string                                `json:"access,omitempty"`
	OwnerType               string                                `json:"ownerType,omitempty"`
	OverrideTarget          string                                `json:"overrideTarget,omitempty"`
	ID                      string                                `json:"id"`
	Name                    string                                `json:"name"`
	SourcePath              string                                `json:"sourcePath"`
	DeclarationRange        span                                  `json:"declarationRange"`
	NameRange               span                                  `json:"nameRange"`
	ReturnType              string                                `json:"returnType"`
	ReturnAnnotationRange   *span                                 `json:"returnAnnotationRange"`
	Parameters              []arrayFactsBinding                   `json:"parameters"`
	Bindings                []arrayFactsBinding                   `json:"bindings"`
	Body                    []arrayGenericStatement               `json:"body"`
}
type arrayGenericPayload struct {
	CompatibilityWitnesses  []arrayGenericCompatibilityWitness    `json:"compatibilityWitnesses"`
	EntryCompatibilityRoots []arrayGenericEntryCompatibilityRoots `json:"entryCompatibilityRoots"`
	SourceRoot              string                                `json:"sourceRoot"`
	RootFile                string                                `json:"rootFile"`
	PositionUnit            string                                `json:"positionUnit"`
	Config                  arrayFactsConfig                      `json:"config"`
	Declarations            arrayFactsDeclarations                `json:"declarations"`
	Files                   []arrayFactsOwnedFile                 `json:"files"`
	Types                   []arrayGenericType                    `json:"types"`
	ArrayLength             arrayFactsLengthProperty              `json:"arrayLength"`
	ReadSpanLength          arrayFactsReadSpanLength              `json:"readSpanLength"`
	StringLength            *arrayFactsReadSpanLength             `json:"stringLength,omitempty"`
	StringSlice             *arrayFactsStringSlice                `json:"stringSlice,omitempty"`
	StringIndex             *arrayFactsStringIndex                `json:"stringIndex,omitempty"`
	ReadSpanIntrinsic       arrayFactsIntrinsic                   `json:"readSpanIntrinsic"`
	Functions               []arrayGenericFunction                `json:"functions"`
	Exports                 []arrayFactsExport                    `json:"exports"`
	Diagnostics             []diagnostic                          `json:"diagnostics"`
}
type arrayGenericPackage struct {
	Family     string              `json:"family"`
	Version    int                 `json:"version"`
	SchemaHash string              `json:"schemaHash"`
	RequestID  string              `json:"requestId"`
	PackageID  string              `json:"packageId"`
	Payload    arrayGenericPayload `json:"payload"`
}
