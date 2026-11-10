// Package wasm decodes and validates WebAssembly binary modules.
package wasm

import "fmt"

// ValType is a value type, encoded as in the binary format.
type ValType byte

const (
	I32       ValType = 0x7f
	I64       ValType = 0x7e
	F32       ValType = 0x7d
	F64       ValType = 0x7c
	V128      ValType = 0x7b
	FuncRef   ValType = 0x70
	ExternRef ValType = 0x6f

	// unknownType is the bottom type of unreachable code.
	unknownType ValType = 0
)

// IsRef reports whether t is a reference type.
func (t ValType) IsRef() bool { return t == FuncRef || t == ExternRef }

func (t ValType) valid() bool {
	switch t {
	case I32, I64, F32, F64, V128, FuncRef, ExternRef:
		return true
	}
	return false
}

func (t ValType) String() string {
	switch t {
	case I32:
		return "i32"
	case I64:
		return "i64"
	case F32:
		return "f32"
	case F64:
		return "f64"
	case V128:
		return "v128"
	case FuncRef:
		return "funcref"
	case ExternRef:
		return "externref"
	case unknownType:
		return "unknown"
	}
	return fmt.Sprintf("valtype(%#x)", byte(t))
}

// FuncType is a function signature.
type FuncType struct {
	Params, Results []ValType
}

func equalTypes(a, b []ValType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Limits bounds a table or memory.
type Limits struct {
	Min, Max uint32
	HasMax   bool
}

// TableType describes a table.
type TableType struct {
	Elem ValType
	Limits
}

// GlobalType describes a global.
type GlobalType struct {
	Type    ValType
	Mutable bool
}

// ExternKind classifies imports and exports.
type ExternKind byte

const (
	ExternFunc ExternKind = iota
	ExternTable
	ExternMemory
	ExternGlobal
)

// Import is one import. The field matching Kind is meaningful.
type Import struct {
	Module, Name string
	Kind         ExternKind
	Func         uint32
	Table        TableType
	Memory       Limits
	Global       GlobalType
}

// Export is one export.
type Export struct {
	Name  string
	Kind  ExternKind
	Index uint32
}

// ConstExpr is a constant initializer: exactly one constant instruction.
type ConstExpr struct {
	Op    Opcode
	Bits  uint64
	V128  [16]byte
	Index uint32
	Ref   ValType
}

// Global is a defined global.
type Global struct {
	Type GlobalType
	Init ConstExpr
}

// SegmentMode says when a segment is applied.
type SegmentMode byte

const (
	SegmentActive SegmentMode = iota
	SegmentPassive
	SegmentDeclarative
)

// Elem is an element segment.
type Elem struct {
	Mode   SegmentMode
	Table  uint32
	Offset ConstExpr
	Type   ValType
	Init   []ConstExpr
}

// Data is a data segment.
type Data struct {
	Mode   SegmentMode
	Memory uint32
	Offset ConstExpr
	Bytes  []byte
}

// LocalDecl is a run of locals of one type.
type LocalDecl struct {
	Count uint32
	Type  ValType
}

// Code is a defined function's body. Body includes the final end opcode and
// BodyOffset is its position in the module.
type Code struct {
	Locals     []LocalDecl
	Body       []byte
	BodyOffset int
}

// CustomSection is an uninterpreted custom section.
type CustomSection struct {
	Name string
	Data []byte
}

// Module is a decoded module. Index spaces are filled from Decode, in import
// order followed by definitions; indices are checked by Validate.
type Module struct {
	Types    []FuncType
	Imports  []Import
	Funcs    []uint32 // type index of each defined function
	Tables   []TableType
	Memories []Limits
	Globals  []Global
	Exports  []Export
	Start    *uint32
	Elems    []Elem
	// DataCount is the data count section, which memory.init needs.
	DataCount *uint32
	Code      []Code
	Data      []Data
	Custom    []CustomSection

	funcSpace   []uint32
	tableSpace  []TableType
	memorySpace []Limits
	globalSpace []GlobalType

	importedFuncs, importedGlobals int
}

// IsRelocatable reports whether m is a relocatable object rather than a fully
// linked module.
func (m *Module) IsRelocatable() bool {
	for i := range m.Custom {
		if m.Custom[i].Name == "linking" {
			return true
		}
	}
	return false
}

// ImportedFuncs returns the number of imported functions.
func (m *Module) ImportedFuncs() int { return m.importedFuncs }
