package wasm

import "math"

const (
	sectionCustom byte = iota
	sectionType
	sectionImport
	sectionFunction
	sectionTable
	sectionMemory
	sectionGlobal
	sectionExport
	sectionStart
	sectionElem
	sectionCode
	sectionData
	sectionDataCount
	sectionTag
)

// sectionRank orders the known sections; the data count section sits before code.
var sectionRank = [...]int{
	sectionType: 1, sectionImport: 2, sectionFunction: 3, sectionTable: 4, sectionMemory: 5,
	sectionGlobal: 6, sectionExport: 7, sectionStart: 8, sectionElem: 9, sectionDataCount: 10,
	sectionCode: 11, sectionData: 12,
}

// Decode parses a binary module. It reads function bodies only as far as their
// bounds and locals; Validate checks the instructions.
func Decode(data []byte) (*Module, error) {
	r := &reader{b: data}
	if len(data) < 4 || string(data[:4]) != "\x00asm" {
		return nil, &Error{Msg: "magic header not detected"}
	}
	if len(data) < 8 || string(data[4:8]) != "\x01\x00\x00\x00" {
		return nil, &Error{Offset: 4, Msg: "unknown binary version"}
	}
	r.p = 8
	m := &Module{}
	rank, sawFuncs := 0, 0
	for r.p < len(r.b) && r.err == nil {
		id := r.byte()
		size := r.u32()
		if r.err != nil {
			break
		}
		if uint64(size) > uint64(r.remaining()) {
			r.fail("section out of bounds")
			break
		}
		end := r.p + int(size)
		s := &reader{b: r.b[:end], p: r.p}
		if id == sectionTag {
			s.unsupported("exception handling (tag section)")
		} else if id == sectionCustom {
			name := s.name()
			if s.err == nil {
				m.Custom = append(m.Custom, CustomSection{Name: name, Data: s.bytes(s.remaining())})
			}
		} else {
			if int(id) >= len(sectionRank) || sectionRank[id] == 0 {
				s.fail("malformed section id %d", id)
			} else if sectionRank[id] <= rank {
				s.fail("unexpected content after last section: section %d out of order", id)
			} else {
				rank = sectionRank[id]
				m.section(s, id)
			}
		}
		if s.err == nil && s.p != end {
			s.fail("section size mismatch")
		}
		if s.err != nil {
			r.setErr(s.err)
			break
		}
		r.p = end
		if id == sectionFunction {
			sawFuncs = len(m.Funcs)
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if sawFuncs != len(m.Code) {
		r.fail("function and code section have inconsistent lengths")
		return nil, r.err
	}
	if m.DataCount != nil && int(*m.DataCount) != len(m.Data) {
		r.fail("data count and data section have inconsistent lengths")
		return nil, r.err
	}
	m.buildSpaces()
	return m, nil
}

func (m *Module) buildSpaces() {
	for i := range m.Imports {
		im := &m.Imports[i]
		switch im.Kind {
		case ExternFunc:
			m.funcSpace = append(m.funcSpace, im.Func)
			m.importedFuncs++
		case ExternTable:
			m.tableSpace = append(m.tableSpace, im.Table)
		case ExternMemory:
			m.memorySpace = append(m.memorySpace, im.Memory)
		case ExternGlobal:
			m.globalSpace = append(m.globalSpace, im.Global)
			m.importedGlobals++
		}
	}
	m.funcSpace = append(m.funcSpace, m.Funcs...)
	m.tableSpace = append(m.tableSpace, m.Tables...)
	m.memorySpace = append(m.memorySpace, m.Memories...)
	for i := range m.Globals {
		m.globalSpace = append(m.globalSpace, m.Globals[i].Type)
	}
}

func (m *Module) section(s *reader, id byte) {
	switch id {
	case sectionType:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Types = append(m.Types, s.funcType())
		}
	case sectionImport:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Imports = append(m.Imports, s.importEntry())
		}
	case sectionFunction:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Funcs = append(m.Funcs, s.u32())
		}
	case sectionTable:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Tables = append(m.Tables, s.tableType())
		}
	case sectionMemory:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Memories = append(m.Memories, s.memoryType())
		}
	case sectionGlobal:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			t := s.globalType()
			m.Globals = append(m.Globals, Global{Type: t, Init: s.constExpr()})
		}
	case sectionExport:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			name := s.name()
			kind := s.byte()
			if kind > byte(ExternGlobal) {
				s.fail("malformed export kind")
			}
			m.Exports = append(m.Exports, Export{Name: name, Kind: ExternKind(kind), Index: s.u32()})
		}
	case sectionStart:
		start := s.u32()
		m.Start = &start
	case sectionElem:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Elems = append(m.Elems, s.elem())
		}
	case sectionDataCount:
		count := s.u32()
		m.DataCount = &count
	case sectionCode:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Code = append(m.Code, s.code())
		}
	case sectionData:
		for i, n := 0, s.count(); i < n && s.err == nil; i++ {
			m.Data = append(m.Data, s.data())
		}
	}
}

func (r *reader) valType() ValType {
	t := ValType(r.byte())
	if r.err == nil && !t.valid() {
		r.p--
		r.fail("malformed value type %#x", byte(t))
	}
	return t
}

func (r *reader) refType() ValType {
	t := ValType(r.byte())
	if r.err == nil && !t.IsRef() {
		r.p--
		r.fail("malformed reference type %#x", byte(t))
	}
	return t
}

func (r *reader) valTypes() []ValType {
	n := r.count()
	if n == 0 || r.err != nil {
		return nil
	}
	out := make([]ValType, n)
	for i := range out {
		out[i] = r.valType()
	}
	return out
}

func (r *reader) funcType() FuncType {
	if form := r.byte(); r.err == nil && form != 0x60 {
		r.p--
		r.fail("malformed function type form %#x", form)
		return FuncType{}
	}
	params := r.valTypes()
	return FuncType{Params: params, Results: r.valTypes()}
}

func (r *reader) limits(flag byte) Limits {
	var l Limits
	l.Min = r.u32()
	if flag&1 != 0 {
		l.HasMax = true
		l.Max = r.u32()
	}
	return l
}

func (r *reader) tableType() TableType {
	elem := r.refType()
	flag := r.byte()
	if r.err == nil && flag > 1 {
		r.p--
		r.fail("malformed limits flags %#x", flag)
	}
	return TableType{Elem: elem, Limits: r.limits(flag)}
}

func (r *reader) memoryType() Limits {
	flag := r.byte()
	if r.err != nil {
		return Limits{}
	}
	switch {
	case flag <= 1:
	case flag == 3:
		r.p--
		r.unsupported("threads (shared memory)")
	case flag >= 4 && flag <= 7:
		r.p--
		r.unsupported("memory64")
	default:
		r.p--
		r.fail("malformed limits flags %#x", flag)
	}
	return r.limits(flag)
}

func (r *reader) globalType() GlobalType {
	t := r.valType()
	mutable := r.byte()
	if r.err == nil && mutable > 1 {
		r.p--
		r.fail("malformed mutability %#x", mutable)
	}
	return GlobalType{Type: t, Mutable: mutable == 1}
}

func (r *reader) importEntry() Import {
	im := Import{Module: r.name(), Name: r.name()}
	kind := r.byte()
	if r.err != nil {
		return im
	}
	im.Kind = ExternKind(kind)
	switch im.Kind {
	case ExternFunc:
		im.Func = r.u32()
	case ExternTable:
		im.Table = r.tableType()
	case ExternMemory:
		im.Memory = r.memoryType()
	case ExternGlobal:
		im.Global = r.globalType()
	default:
		r.p--
		r.fail("malformed import kind %#x", kind)
	}
	return im
}

// constExpr reads one constant instruction and its end opcode. Longer
// sequences are never valid without the extended-const proposal.
func (r *reader) constExpr() ConstExpr {
	var e ConstExpr
	ops := OpReader{r: reader{b: r.b, p: r.p}}
	var in Instr
	if err := ops.Next(&in); err != nil {
		r.setErr(err)
		return e
	}
	e.Op = in.Op
	switch in.Op {
	case OpI32Const, OpI64Const, OpF32Const, OpF64Const:
		e.Bits = in.Bits
	case OpV128Const:
		e.V128 = in.V128
	case OpGlobalGet, OpRefFunc:
		e.Index = in.Index
	case OpRefNull:
		e.Ref = in.Type
	default:
		r.p = in.Offset
		r.fail("constant expression required")
		return e
	}
	if err := ops.Next(&in); err != nil {
		r.setErr(err)
		return e
	}
	if in.Op != OpEnd {
		r.p = in.Offset
		r.fail("constant expression must be a single instruction")
		return e
	}
	r.p = ops.r.p
	return e
}

func (r *reader) funcIndices() []ConstExpr {
	n := r.count()
	if n == 0 || r.err != nil {
		return nil
	}
	init := make([]ConstExpr, n)
	for i := range init {
		init[i] = ConstExpr{Op: OpRefFunc, Index: r.u32()}
	}
	return init
}

func (r *reader) constExprs() []ConstExpr {
	n := r.count()
	if n == 0 || r.err != nil {
		return nil
	}
	init := make([]ConstExpr, n)
	for i := range init {
		init[i] = r.constExpr()
	}
	return init
}

func (r *reader) elemKind() ValType {
	if kind := r.byte(); r.err == nil && kind != 0 {
		r.p--
		r.fail("malformed element kind %#x", kind)
	}
	return FuncRef
}

func (r *reader) elem() Elem {
	e := Elem{Type: FuncRef}
	flags := r.u32()
	if r.err != nil {
		return e
	}
	if flags > 7 {
		r.fail("malformed element segment flags %d", flags)
		return e
	}
	// Bit 0: not active. Bit 1: explicit table, or declarative when not active.
	// Bit 2: initializers are expressions.
	switch {
	case flags&1 == 0:
		e.Mode = SegmentActive
		if flags&2 != 0 {
			e.Table = r.u32()
		}
		e.Offset = r.constExpr()
	case flags&2 != 0:
		e.Mode = SegmentDeclarative
	default:
		e.Mode = SegmentPassive
	}
	explicit := flags&3 != 0
	if flags&4 != 0 {
		if explicit {
			e.Type = r.refType()
		}
		e.Init = r.constExprs()
		return e
	}
	if explicit {
		e.Type = r.elemKind()
	}
	e.Init = r.funcIndices()
	return e
}

func (r *reader) code() Code {
	size := r.u32()
	if r.err != nil {
		return Code{}
	}
	if uint64(size) > uint64(r.remaining()) {
		r.fail("code entry out of bounds")
		return Code{}
	}
	end := r.p + int(size)
	body := &reader{b: r.b[:end], p: r.p}
	var c Code
	var total uint64
	n := body.count()
	for i := 0; i < n && body.err == nil; i++ {
		count := body.u32()
		t := body.valType()
		total += uint64(count)
		if total > math.MaxUint32 {
			body.fail("too many locals")
			break
		}
		c.Locals = append(c.Locals, LocalDecl{Count: count, Type: t})
	}
	if body.err != nil {
		r.setErr(body.err)
		return Code{}
	}
	c.BodyOffset = body.p
	c.Body = body.bytes(body.remaining())
	r.p = end
	return c
}

func (r *reader) data() Data {
	var d Data
	flags := r.u32()
	if r.err != nil {
		return d
	}
	switch flags {
	case 0:
		d.Offset = r.constExpr()
	case 1:
		d.Mode = SegmentPassive
	case 2:
		d.Memory = r.u32()
		d.Offset = r.constExpr()
	default:
		r.fail("malformed data segment flags %d", flags)
		return d
	}
	n := r.u32()
	if uint64(n) > uint64(r.remaining()) {
		r.fail("unexpected end of data segment")
		return d
	}
	d.Bytes = r.bytes(int(n))
	return d
}
