package wasm

import (
	"errors"
	"fmt"
	"sort"
)

const maxMemoryPages = 65536

// Validate type-checks the module following the specification's validation
// algorithm.
func (m *Module) Validate() error {
	v := &validator{m: m}
	v.module()
	if v.err != nil {
		return v.err
	}
	for i := range m.Code {
		if err := v.function(i); err != nil {
			return err
		}
	}
	return nil
}

type ctrl struct {
	op          Opcode
	start, end  []ValType
	height      int
	unreachable bool
}

type validator struct {
	m        *Module
	vals     []ValType
	ctrls    []ctrl
	tmp      []ValType
	results  []ValType
	params   []ValType
	declEnds []uint64 // cumulative local counts after the parameters
	decls    []LocalDecl
	declared []bool
	offset   int
	err      error
}

func (v *validator) fail(format string, args ...any) {
	if v.err == nil {
		v.err = &Error{Offset: v.offset, Msg: fmt.Sprintf(format, args...)}
	}
}

func (v *validator) funcType(index uint32) *FuncType {
	if int64(index) >= int64(len(v.m.funcSpace)) {
		v.fail("unknown function %d", index)
		return &FuncType{}
	}
	return v.typeAt(v.m.funcSpace[index])
}

func (v *validator) typeAt(index uint32) *FuncType {
	if int64(index) >= int64(len(v.m.Types)) {
		v.fail("unknown type %d", index)
		return &FuncType{}
	}
	return &v.m.Types[index]
}

func (v *validator) table(index uint32) *TableType {
	if int64(index) >= int64(len(v.m.tableSpace)) {
		v.fail("unknown table %d", index)
		return &TableType{}
	}
	return &v.m.tableSpace[index]
}

func (v *validator) needMemory() {
	if len(v.m.memorySpace) == 0 {
		v.fail("unknown memory 0")
	}
}

func (v *validator) limits(l Limits, bound uint64, what string) {
	if l.HasMax && l.Min > l.Max {
		v.fail("%s size minimum must not be greater than maximum", what)
	}
	if bound != 0 && (uint64(l.Min) > bound || (l.HasMax && uint64(l.Max) > bound)) {
		v.fail("%s size must be at most %d", what, bound)
	}
}

func (v *validator) module() {
	m := v.m
	v.declared = make([]bool, len(m.funcSpace))
	for i := range m.Imports {
		if m.Imports[i].Kind == ExternFunc {
			v.typeAt(m.Imports[i].Func)
		}
	}
	for _, t := range m.Funcs {
		v.typeAt(t)
	}
	for i := range m.tableSpace {
		v.limits(m.tableSpace[i].Limits, 0, "table")
	}
	if len(m.memorySpace) > 1 {
		v.fail("multiple memories")
	}
	for _, l := range m.memorySpace {
		v.limits(l, maxMemoryPages, "memory")
	}
	for i := range m.Globals {
		v.constExpr(&m.Globals[i].Init, m.Globals[i].Type.Type)
	}
	seen := make(map[string]bool, len(m.Exports))
	for i := range m.Exports {
		e := &m.Exports[i]
		if seen[e.Name] {
			v.fail("duplicate export name %q", e.Name)
		}
		seen[e.Name] = true
		var count int
		switch e.Kind {
		case ExternFunc:
			count = len(m.funcSpace)
		case ExternTable:
			count = len(m.tableSpace)
		case ExternMemory:
			count = len(m.memorySpace)
		case ExternGlobal:
			count = len(m.globalSpace)
		}
		if int64(e.Index) >= int64(count) {
			v.fail("unknown export target %d", e.Index)
		} else if e.Kind == ExternFunc {
			v.declared[e.Index] = true
		}
	}
	if m.Start != nil {
		if t := v.funcType(*m.Start); len(t.Params) != 0 || len(t.Results) != 0 {
			v.fail("start function must have type [] -> []")
		}
	}
	for i := range m.Elems {
		e := &m.Elems[i]
		if e.Mode == SegmentActive {
			if t := v.table(e.Table); v.err == nil && t.Elem != e.Type {
				v.fail("element segment type mismatch")
			}
			v.constExpr(&e.Offset, I32)
		}
		for j := range e.Init {
			v.constExpr(&e.Init[j], e.Type)
		}
	}
	for i := range m.Data {
		d := &m.Data[i]
		if d.Mode == SegmentActive {
			if int64(d.Memory) >= int64(len(m.memorySpace)) {
				v.fail("unknown memory %d", d.Memory)
			}
			v.constExpr(&d.Offset, I32)
		}
	}
}

// constExpr checks a constant expression's type and records ref.func targets.
func (v *validator) constExpr(e *ConstExpr, want ValType) {
	m := v.m
	var got ValType
	switch e.Op {
	case OpI32Const:
		got = I32
	case OpI64Const:
		got = I64
	case OpF32Const:
		got = F32
	case OpF64Const:
		got = F64
	case OpV128Const:
		got = V128
	case OpRefNull:
		got = e.Ref
	case OpRefFunc:
		got = FuncRef
		if int64(e.Index) >= int64(len(m.funcSpace)) {
			v.fail("unknown function %d", e.Index)
			return
		}
		v.declared[e.Index] = true
	case OpGlobalGet:
		// Only imported globals exist in a constant expression's context.
		if int64(e.Index) >= int64(m.importedGlobals) {
			v.fail("unknown global %d in constant expression", e.Index)
			return
		}
		if m.globalSpace[e.Index].Mutable {
			v.fail("constant expression required: global %d is mutable", e.Index)
			return
		}
		got = m.globalSpace[e.Index].Type
	default:
		v.fail("constant expression required")
		return
	}
	if got != want {
		v.fail("type mismatch in constant expression: have %s, want %s", got, want)
	}
}

func (v *validator) pushCtrl(op Opcode, start, end []ValType) {
	v.ctrls = append(v.ctrls, ctrl{op: op, start: start, end: end, height: len(v.vals)})
	v.pushAll(start)
}

func (v *validator) popCtrl() ctrl {
	f := v.ctrls[len(v.ctrls)-1]
	v.popAll(f.end)
	if len(v.vals) != f.height {
		v.fail("type mismatch: values remaining on stack at end of block")
		v.vals = v.vals[:f.height]
	}
	v.ctrls = v.ctrls[:len(v.ctrls)-1]
	return f
}

func (v *validator) push(t ValType) { v.vals = append(v.vals, t) }

func (v *validator) pushAll(types []ValType) { v.vals = append(v.vals, types...) }

func (v *validator) popAny() ValType {
	f := &v.ctrls[len(v.ctrls)-1]
	if len(v.vals) == f.height {
		if !f.unreachable {
			v.fail("type mismatch: operand stack underflow")
		}
		return unknownType
	}
	t := v.vals[len(v.vals)-1]
	v.vals = v.vals[:len(v.vals)-1]
	return t
}

func (v *validator) pop(want ValType) ValType {
	got := v.popAny()
	if got != want && got != unknownType && want != unknownType {
		v.fail("type mismatch: have %s, want %s", got, want)
	}
	return got
}

func (v *validator) popAll(types []ValType) {
	for i := len(types) - 1; i >= 0; i-- {
		v.pop(types[i])
	}
}

func (v *validator) setUnreachable() {
	f := &v.ctrls[len(v.ctrls)-1]
	v.vals = v.vals[:f.height]
	f.unreachable = true
}

func (v *validator) labelTypes(depth uint32) []ValType {
	if int64(depth) >= int64(len(v.ctrls)) {
		v.fail("unknown label %d", depth)
		return nil
	}
	f := &v.ctrls[len(v.ctrls)-1-int(depth)]
	if f.op == OpLoop {
		return f.start
	}
	return f.end
}

var singleResults = map[int64][]ValType{
	BlockEmpty: nil,
	-1:         {I32},
	-2:         {I64},
	-3:         {F32},
	-4:         {F64},
	-5:         {V128},
	-16:        {FuncRef},
	-17:        {ExternRef},
}

func (v *validator) blockType(block int64) (start, end []ValType) {
	if block >= 0 {
		if block > 0xffffffff {
			v.fail("unknown type %d", block)
			return nil, nil
		}
		t := v.typeAt(uint32(block))
		return t.Params, t.Results
	}
	results, ok := singleResults[block]
	if !ok {
		v.fail("malformed block type %d", block)
	}
	return nil, results
}

func (v *validator) local(index uint32) ValType {
	if int(index) < len(v.params) && int64(index) < int64(len(v.params)) {
		return v.params[index]
	}
	rel := uint64(index) - uint64(len(v.params))
	i := sort.Search(len(v.declEnds), func(i int) bool { return v.declEnds[i] > rel })
	if i == len(v.declEnds) {
		v.fail("unknown local %d", index)
		return unknownType
	}
	return v.decls[i].Type
}

func (v *validator) global(index uint32) *GlobalType {
	if int64(index) >= int64(len(v.m.globalSpace)) {
		v.fail("unknown global %d", index)
		return &GlobalType{}
	}
	return &v.m.globalSpace[index]
}

func (v *validator) function(i int) error {
	m := v.m
	code := &m.Code[i]
	t := v.typeAt(m.Funcs[i])
	v.offset = code.BodyOffset
	v.vals, v.ctrls = v.vals[:0], v.ctrls[:0]
	v.params, v.results, v.decls = t.Params, t.Results, code.Locals
	v.declEnds = v.declEnds[:0]
	var total uint64
	for _, d := range code.Locals {
		total += uint64(d.Count)
		v.declEnds = append(v.declEnds, total)
	}
	if total+uint64(len(t.Params)) > 0xffffffff {
		v.fail("too many locals")
		return v.err
	}
	v.pushCtrl(OpBlock, nil, t.Results)

	ops := NewOpReader(code.Body)
	var in Instr
	for len(v.ctrls) > 0 && v.err == nil {
		if ops.Done() {
			v.offset = code.BodyOffset + len(code.Body)
			v.fail("unexpected end of function body")
			break
		}
		if err := ops.Next(&in); err != nil {
			v.rebase(err, code.BodyOffset)
			break
		}
		v.offset = code.BodyOffset + in.Offset
		v.instr(&in)
	}
	if v.err == nil && !ops.Done() {
		v.offset = code.BodyOffset + in.Offset
		v.fail("instructions remain after the end of the function")
	}
	return v.err
}

// rebase records a reader error, moving its body-relative offset into the module.
func (v *validator) rebase(err error, base int) {
	var malformed *Error
	var unsupported *UnsupportedError
	switch {
	case errors.As(err, &malformed):
		malformed.Offset += base
	case errors.As(err, &unsupported):
		unsupported.Offset += base
	}
	v.err = err
}

func isNumeric(t ValType) bool {
	return t == I32 || t == I64 || t == F32 || t == F64 || t == unknownType
}

func isVector(t ValType) bool { return t == V128 || t == unknownType }

func (v *validator) instr(in *Instr) {
	if s := sigOf(in.Op); s != nil {
		if s.mem != 0 {
			v.needMemory()
			if uint64(in.Align) > uint64(s.mem-1) {
				v.fail("alignment must not be larger than natural")
			}
		}
		if s.lanes != 0 && in.Lane >= s.lanes {
			v.fail("invalid lane index %d", in.Lane)
		}
		for i := int(s.nin) - 1; i >= 0; i-- {
			v.pop(s.in[i])
		}
		if s.out != 0 {
			v.push(s.out)
		}
		return
	}
	switch in.Op {
	case OpUnreachable:
		v.setUnreachable()
	case OpNop:
	case OpBlock, OpLoop:
		start, end := v.blockType(in.Block)
		v.popAll(start)
		v.pushCtrl(in.Op, start, end)
	case OpIf:
		start, end := v.blockType(in.Block)
		v.pop(I32)
		v.popAll(start)
		v.pushCtrl(OpIf, start, end)
	case OpElse:
		if v.ctrls[len(v.ctrls)-1].op != OpIf {
			v.fail("else does not match an if")
			return
		}
		f := v.popCtrl()
		v.pushCtrl(OpElse, f.start, f.end)
	case OpEnd:
		f := v.popCtrl()
		if f.op == OpIf && !equalTypes(f.start, f.end) {
			v.fail("type mismatch: if without else must have matching parameter and result types")
		}
		v.pushAll(f.end)
	case OpBr:
		v.popAll(v.labelTypes(in.Index))
		v.setUnreachable()
	case OpBrIf:
		v.pop(I32)
		types := v.labelTypes(in.Index)
		v.popAll(types)
		v.pushAll(types)
	case OpBrTable:
		v.brTable(in)
	case OpReturn:
		v.popAll(v.results)
		v.setUnreachable()
	case OpCall:
		t := v.funcType(in.Index)
		v.popAll(t.Params)
		v.pushAll(t.Results)
	case OpCallIndirect:
		t := v.indirect(in)
		v.popAll(t.Params)
		v.pushAll(t.Results)
	case OpReturnCall:
		v.tailCall(v.funcType(in.Index))
	case OpReturnCallIndirect:
		v.tailCall(v.indirect(in))
	case OpDrop:
		v.popAny()
	case OpSelect:
		v.pop(I32)
		a := v.popAny()
		b := v.popAny()
		if !(isNumeric(a) && isNumeric(b)) && !(isVector(a) && isVector(b)) {
			v.fail("type mismatch: select needs numeric or vector operands")
		}
		if a != b && a != unknownType && b != unknownType {
			v.fail("type mismatch: select operands differ")
		}
		if a == unknownType {
			a = b
		}
		v.push(a)
	case OpSelectTyped:
		v.pop(I32)
		v.pop(in.Type)
		v.pop(in.Type)
		v.push(in.Type)
	case OpLocalGet:
		v.push(v.local(in.Index))
	case OpLocalSet:
		v.pop(v.local(in.Index))
	case OpLocalTee:
		t := v.local(in.Index)
		v.pop(t)
		v.push(t)
	case OpGlobalGet:
		v.push(v.global(in.Index).Type)
	case OpGlobalSet:
		g := v.global(in.Index)
		if !g.Mutable && v.err == nil {
			v.fail("global %d is immutable", in.Index)
		}
		v.pop(g.Type)
	case OpTableGet:
		t := v.table(in.Index)
		v.pop(I32)
		v.push(t.Elem)
	case OpTableSet:
		t := v.table(in.Index)
		v.pop(t.Elem)
		v.pop(I32)
	case OpMemorySize:
		v.needMemory()
		v.push(I32)
	case OpMemoryGrow:
		v.needMemory()
		v.pop(I32)
		v.push(I32)
	case OpI32Const:
		v.push(I32)
	case OpI64Const:
		v.push(I64)
	case OpF32Const:
		v.push(F32)
	case OpF64Const:
		v.push(F64)
	case OpV128Const:
		v.push(V128)
	case OpI8x16Shuffle:
		for _, lane := range in.V128 {
			if lane >= 32 {
				v.fail("invalid lane index %d", lane)
			}
		}
		v.pop(V128)
		v.pop(V128)
		v.push(V128)
	case OpRefNull:
		v.push(in.Type)
	case OpRefIsNull:
		if t := v.popAny(); !t.IsRef() && t != unknownType {
			v.fail("type mismatch: ref.is_null needs a reference, have %s", t)
		}
		v.push(I32)
	case OpRefFunc:
		if int64(in.Index) >= int64(len(v.m.funcSpace)) {
			v.fail("unknown function %d", in.Index)
			return
		}
		if !v.declared[in.Index] {
			v.fail("undeclared function reference %d", in.Index)
		}
		v.push(FuncRef)
	case OpMemoryInit:
		v.needMemory()
		v.dataIndex(in.Index)
		v.popThreeI32()
	case OpDataDrop:
		v.dataIndex(in.Index)
	case OpMemoryCopy, OpMemoryFill:
		v.needMemory()
		v.popThreeI32()
	case OpTableInit:
		if int64(in.Index) >= int64(len(v.m.Elems)) {
			v.fail("unknown element segment %d", in.Index)
			return
		}
		if t := v.table(in.Index2); v.err == nil && t.Elem != v.m.Elems[in.Index].Type {
			v.fail("type mismatch: table.init element type")
		}
		v.popThreeI32()
	case OpElemDrop:
		if int64(in.Index) >= int64(len(v.m.Elems)) {
			v.fail("unknown element segment %d", in.Index)
		}
	case OpTableCopy:
		dst, src := v.table(in.Index), v.table(in.Index2)
		if v.err == nil && dst.Elem != src.Elem {
			v.fail("type mismatch: table.copy element type")
		}
		v.popThreeI32()
	case OpTableGrow:
		t := v.table(in.Index)
		v.pop(I32)
		v.pop(t.Elem)
		v.push(I32)
	case OpTableSize:
		v.table(in.Index)
		v.push(I32)
	case OpTableFill:
		t := v.table(in.Index)
		v.pop(I32)
		v.pop(t.Elem)
		v.pop(I32)
	default:
		v.fail("illegal opcode %#x", uint16(in.Op))
	}
}

func (v *validator) popThreeI32() {
	v.pop(I32)
	v.pop(I32)
	v.pop(I32)
}

func (v *validator) dataIndex(index uint32) {
	if v.m.DataCount == nil {
		v.fail("data count section required")
		return
	}
	if index >= *v.m.DataCount {
		v.fail("unknown data segment %d", index)
	}
}

func (v *validator) indirect(in *Instr) *FuncType {
	if t := v.table(in.Index2); v.err == nil && t.Elem != FuncRef {
		v.fail("type mismatch: indirect call through a table of %s", t.Elem)
	}
	v.pop(I32)
	return v.typeAt(in.Index)
}

func (v *validator) tailCall(t *FuncType) {
	if v.err == nil && !equalTypes(t.Results, v.results) {
		v.fail("type mismatch: tail call results differ from the function's")
	}
	v.popAll(t.Params)
	v.setUnreachable()
}

func (v *validator) brTable(in *Instr) {
	v.pop(I32)
	def := v.labelTypes(in.Default)
	if v.err != nil {
		return
	}
	for _, label := range in.Labels {
		types := v.labelTypes(label)
		if v.err != nil {
			return
		}
		if len(types) != len(def) {
			v.fail("type mismatch: br_table targets differ in arity")
			return
		}
		// Popping and restoring keeps unreachable code's unknown types.
		v.tmp = v.tmp[:0]
		for i := len(types) - 1; i >= 0; i-- {
			v.tmp = append(v.tmp, v.pop(types[i]))
		}
		for i := len(v.tmp) - 1; i >= 0; i-- {
			v.push(v.tmp[i])
		}
	}
	v.popAll(def)
	v.setUnreachable()
}
