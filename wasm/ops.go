package wasm

import (
	"encoding/binary"
)

// Opcode is an instruction's opcode. Prefixed instructions carry the prefix in
// the high byte.
type Opcode uint16

const (
	OpUnreachable        Opcode = 0x00
	OpNop                Opcode = 0x01
	OpBlock              Opcode = 0x02
	OpLoop               Opcode = 0x03
	OpIf                 Opcode = 0x04
	OpElse               Opcode = 0x05
	OpEnd                Opcode = 0x0b
	OpBr                 Opcode = 0x0c
	OpBrIf               Opcode = 0x0d
	OpBrTable            Opcode = 0x0e
	OpReturn             Opcode = 0x0f
	OpCall               Opcode = 0x10
	OpCallIndirect       Opcode = 0x11
	OpReturnCall         Opcode = 0x12
	OpReturnCallIndirect Opcode = 0x13
	OpDrop               Opcode = 0x1a
	OpSelect             Opcode = 0x1b
	OpSelectTyped        Opcode = 0x1c
	OpLocalGet           Opcode = 0x20
	OpLocalSet           Opcode = 0x21
	OpLocalTee           Opcode = 0x22
	OpGlobalGet          Opcode = 0x23
	OpGlobalSet          Opcode = 0x24
	OpTableGet           Opcode = 0x25
	OpTableSet           Opcode = 0x26
	OpMemorySize         Opcode = 0x3f
	OpMemoryGrow         Opcode = 0x40
	OpI32Const           Opcode = 0x41
	OpI64Const           Opcode = 0x42
	OpF32Const           Opcode = 0x43
	OpF64Const           Opcode = 0x44
	OpRefNull            Opcode = 0xd0
	OpRefIsNull          Opcode = 0xd1
	OpRefFunc            Opcode = 0xd2

	OpMemoryInit Opcode = 0xfc08
	OpDataDrop   Opcode = 0xfc09
	OpMemoryCopy Opcode = 0xfc0a
	OpMemoryFill Opcode = 0xfc0b
	OpTableInit  Opcode = 0xfc0c
	OpElemDrop   Opcode = 0xfc0d
	OpTableCopy  Opcode = 0xfc0e
	OpTableGrow  Opcode = 0xfc0f
	OpTableSize  Opcode = 0xfc10
	OpTableFill  Opcode = 0xfc11

	OpV128Const    Opcode = 0xfd0c
	OpI8x16Shuffle Opcode = 0xfd0d
)

// Instr is one decoded instruction. A reader reuses Labels between calls.
type Instr struct {
	Op     Opcode
	Offset int
	// Block is a block type: a non-negative type index, or a negative
	// single-byte encoding of a value type or of the empty type.
	Block int64
	// Index and Index2 are the instruction's index immediates.
	Index, Index2 uint32
	Align         uint32
	MemOffset     uint32
	Bits          uint64
	V128          [16]byte
	Lane          byte
	Type          ValType
	Labels        []uint32
	Default       uint32
}

// BlockEmpty is the block type with no parameters and no results.
const BlockEmpty int64 = -64

// opSig is the type of an instruction with no type-dependent behaviour.
type opSig struct {
	in    [3]ValType
	nin   uint8
	out   ValType
	mem   uint8 // natural alignment log2 + 1; 0 when not a memory access
	lanes uint8
	valid bool
}

var oneByteSigs, prefixFCSigs, prefixFDSigs = buildSigs()

func buildSigs() (o, fc, fd *[256]opSig) {
	o, fc, fd = new([256]opSig), new([256]opSig), new([256]opSig)
	def := func(t *[256]opSig, from, to int, out ValType, in ...ValType) {
		for op := from; op <= to; op++ {
			s := opSig{nin: uint8(len(in)), out: out, valid: true}
			copy(s.in[:], in)
			t[op] = s
		}
	}
	mem := func(t *[256]opSig, op, natural int, out ValType, in ...ValType) {
		def(t, op, op, out, in...)
		t[op].mem = uint8(natural + 1)
	}

	def(o, 0x45, 0x45, I32, I32)
	def(o, 0x46, 0x4f, I32, I32, I32)
	def(o, 0x50, 0x50, I32, I64)
	def(o, 0x51, 0x5a, I32, I64, I64)
	def(o, 0x5b, 0x60, I32, F32, F32)
	def(o, 0x61, 0x66, I32, F64, F64)
	def(o, 0x67, 0x69, I32, I32)
	def(o, 0x6a, 0x78, I32, I32, I32)
	def(o, 0x79, 0x7b, I64, I64)
	def(o, 0x7c, 0x8a, I64, I64, I64)
	def(o, 0x8b, 0x91, F32, F32)
	def(o, 0x92, 0x98, F32, F32, F32)
	def(o, 0x99, 0x9f, F64, F64)
	def(o, 0xa0, 0xa6, F64, F64, F64)
	def(o, 0xa7, 0xa7, I32, I64)
	def(o, 0xa8, 0xa9, I32, F32)
	def(o, 0xaa, 0xab, I32, F64)
	def(o, 0xac, 0xad, I64, I32)
	def(o, 0xae, 0xaf, I64, F32)
	def(o, 0xb0, 0xb1, I64, F64)
	def(o, 0xb2, 0xb3, F32, I32)
	def(o, 0xb4, 0xb5, F32, I64)
	def(o, 0xb6, 0xb6, F32, F64)
	def(o, 0xb7, 0xb8, F64, I32)
	def(o, 0xb9, 0xba, F64, I64)
	def(o, 0xbb, 0xbb, F64, F32)
	def(o, 0xbc, 0xbc, I32, F32)
	def(o, 0xbd, 0xbd, I64, F64)
	def(o, 0xbe, 0xbe, F32, I32)
	def(o, 0xbf, 0xbf, F64, I64)
	def(o, 0xc0, 0xc1, I32, I32)
	def(o, 0xc2, 0xc4, I64, I64)

	for _, l := range []struct {
		op, natural int
		t           ValType
	}{
		{0x28, 2, I32}, {0x29, 3, I64}, {0x2a, 2, F32}, {0x2b, 3, F64}, {0x2c, 0, I32}, {0x2d, 0, I32},
		{0x2e, 1, I32}, {0x2f, 1, I32}, {0x30, 0, I64}, {0x31, 0, I64}, {0x32, 1, I64}, {0x33, 1, I64},
		{0x34, 2, I64}, {0x35, 2, I64},
	} {
		mem(o, l.op, l.natural, l.t, I32)
	}
	for _, s := range []struct {
		op, natural int
		t           ValType
	}{
		{0x36, 2, I32}, {0x37, 3, I64}, {0x38, 2, F32}, {0x39, 3, F64}, {0x3a, 0, I32}, {0x3b, 1, I32},
		{0x3c, 0, I64}, {0x3d, 1, I64}, {0x3e, 2, I64},
	} {
		mem(o, s.op, s.natural, 0, I32, s.t)
	}

	def(fc, 0, 1, I32, F32)
	def(fc, 2, 3, I32, F64)
	def(fc, 4, 5, I64, F32)
	def(fc, 6, 7, I64, F64)

	// SIMD, in the numbering of the fixed-width SIMD proposal.
	for _, l := range [][2]int{{0, 4}, {1, 3}, {2, 3}, {3, 3}, {4, 3}, {5, 3}, {6, 3}, {7, 0}, {8, 1}, {9, 2}, {10, 3}, {92, 2}, {93, 3}} {
		mem(fd, l[0], l[1], V128, I32)
	}
	mem(fd, 11, 4, 0, I32, V128)
	for i, lanes := range []int{16, 8, 4, 2} {
		mem(fd, 84+i, i, V128, I32, V128)
		fd[84+i].lanes = uint8(lanes)
		mem(fd, 88+i, i, 0, I32, V128)
		fd[88+i].lanes = uint8(lanes)
	}
	def(fd, 15, 17, V128, I32)
	def(fd, 18, 18, V128, I64)
	def(fd, 19, 19, V128, F32)
	def(fd, 20, 20, V128, F64)
	for _, l := range []struct {
		from, to, lanes int
		t               ValType
	}{
		{21, 22, 16, I32}, {24, 25, 8, I32}, {27, 27, 4, I32}, {29, 29, 2, I64}, {31, 31, 4, F32}, {33, 33, 2, F64},
	} {
		def(fd, l.from, l.to, l.t, V128)
		def(fd, l.to+1, l.to+1, V128, V128, l.t)
		for op := l.from; op <= l.to+1; op++ {
			fd[op].lanes = uint8(l.lanes)
		}
	}
	for _, r := range [][2]int{
		{14, 14}, {35, 76}, {78, 81}, {101, 102}, {110, 115}, {118, 121}, {123, 123}, {130, 130}, {133, 134},
		{142, 147}, {149, 153}, {155, 159}, {174, 174}, {177, 177}, {181, 186}, {188, 191}, {206, 206},
		{209, 209}, {213, 223}, {228, 235}, {240, 247},
	} {
		def(fd, r[0], r[1], V128, V128, V128)
	}
	for _, r := range [][2]int{
		{77, 77}, {94, 98}, {103, 106}, {116, 117}, {122, 122}, {124, 129}, {135, 138}, {148, 148}, {160, 161},
		{167, 170}, {192, 193}, {199, 202}, {224, 225}, {227, 227}, {236, 237}, {239, 239}, {248, 255},
	} {
		def(fd, r[0], r[1], V128, V128)
	}
	def(fd, 82, 82, V128, V128, V128, V128)
	for _, op := range []int{83, 99, 100, 131, 132, 163, 164, 195, 196} {
		def(fd, op, op, I32, V128)
	}
	for _, r := range [][2]int{{107, 109}, {139, 141}, {171, 173}, {203, 205}} {
		def(fd, r[0], r[1], V128, V128, I32)
	}
	return o, fc, fd
}

// sigOf returns the table entry for op, or nil for an instruction the
// validator handles individually.
func sigOf(op Opcode) *opSig {
	var s *opSig
	switch op >> 8 {
	case 0:
		s = &oneByteSigs[op]
	case 0xfc:
		s = &prefixFCSigs[op&0xff]
	case 0xfd:
		s = &prefixFDSigs[op&0xff]
	}
	if s == nil || !s.valid {
		return nil
	}
	return s
}

// Operands returns how many operands op pops and whether it pushes a result,
// for an instruction whose operand types do not depend on its immediates or
// context. ok is false for the others: control, locals, globals, calls,
// tables, select, drop and references.
func (op Opcode) Operands() (pops int, push, ok bool) {
	s := sigOf(op)
	if s == nil {
		return 0, false, false
	}
	return int(s.nin), s.out != 0, true
}

// OpReader decodes a function body one instruction at a time.
type OpReader struct {
	r reader
}

// NewOpReader returns a reader over body. Error offsets are relative to it.
func NewOpReader(body []byte) *OpReader { return &OpReader{r: reader{b: body}} }

// Done reports whether every byte has been consumed.
func (o *OpReader) Done() bool { return o.r.p >= len(o.r.b) }

func (r *reader) zeroByte() {
	if c := r.byte(); r.err == nil && c != 0 {
		r.p--
		r.fail("zero byte expected")
	}
}

// Next decodes one instruction into in.
func (o *OpReader) Next(in *Instr) error {
	r := &o.r
	in.Offset = r.p
	b := r.byte()
	in.Op = Opcode(b)
	switch b {
	case 0x00, 0x01, 0x05, 0x0b, 0x0f, 0x1a, 0x1b, 0xd1:
	case 0x02, 0x03, 0x04:
		in.Block = r.sleb(33)
	case 0x0c, 0x0d, 0x10, 0x12, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0xd2:
		in.Index = r.u32()
	case 0x0e:
		n := r.count()
		in.Labels = in.Labels[:0]
		for i := 0; i < n && r.err == nil; i++ {
			in.Labels = append(in.Labels, r.u32())
		}
		in.Default = r.u32()
	case 0x11, 0x13:
		in.Index = r.u32()
		in.Index2 = r.u32()
	case 0x1c:
		if n := r.u32(); r.err == nil && n != 1 {
			r.fail("invalid result arity")
		}
		in.Type = r.valType()
	case 0x3f, 0x40:
		r.zeroByte()
	case 0x41:
		in.Bits = uint64(uint32(r.sleb(32)))
	case 0x42:
		in.Bits = uint64(r.sleb(64))
	case 0x43:
		if s := r.bytes(4); r.err == nil {
			in.Bits = uint64(binary.LittleEndian.Uint32(s))
		}
	case 0x44:
		if s := r.bytes(8); r.err == nil {
			in.Bits = binary.LittleEndian.Uint64(s)
		}
	case 0xd0:
		in.Type = r.refType()
	case 0xfc:
		o.prefixFC(in)
	case 0xfd:
		o.prefixFD(in)
	case 0x06, 0x07, 0x08, 0x09, 0x18, 0x19, 0x1f:
		r.p--
		r.unsupported("exception handling")
	case 0x14, 0x15:
		r.p--
		r.unsupported("typed function references")
	case 0xfb:
		r.p--
		r.unsupported("garbage collection")
	case 0xfe:
		r.p--
		r.unsupported("threads (atomics)")
	default:
		if r.err != nil {
			break
		}
		if !oneByteSigs[b].valid {
			r.p--
			r.fail("illegal opcode %#x", b)
			break
		}
		o.sigImmediates(in, &oneByteSigs[b])
	}
	return r.err
}

func (o *OpReader) sigImmediates(in *Instr, s *opSig) {
	r := &o.r
	if s.mem != 0 {
		in.Align = r.u32()
		in.MemOffset = r.u32()
	}
	if s.lanes != 0 {
		in.Lane = r.byte()
	}
}

func (o *OpReader) prefixFC(in *Instr) {
	r := &o.r
	sub := r.u32()
	if r.err != nil {
		return
	}
	if sub > 0xff {
		r.fail("illegal opcode 0xfc %#x", sub)
		return
	}
	in.Op = 0xfc00 | Opcode(sub)
	switch in.Op {
	case OpMemoryInit:
		in.Index = r.u32()
		r.zeroByte()
	case OpDataDrop, OpElemDrop, OpTableGrow, OpTableSize, OpTableFill:
		in.Index = r.u32()
	case OpMemoryCopy:
		r.zeroByte()
		r.zeroByte()
	case OpMemoryFill:
		r.zeroByte()
	case OpTableInit, OpTableCopy:
		in.Index = r.u32()
		in.Index2 = r.u32()
	default:
		if !prefixFCSigs[sub].valid {
			r.fail("illegal opcode 0xfc %#x", sub)
		}
	}
}

func (o *OpReader) prefixFD(in *Instr) {
	r := &o.r
	sub := r.u32()
	if r.err != nil {
		return
	}
	if sub > 0xff {
		r.unsupported("relaxed SIMD")
		return
	}
	in.Op = 0xfd00 | Opcode(sub)
	switch in.Op {
	case OpV128Const, OpI8x16Shuffle:
		copy(in.V128[:], r.bytes(16))
	default:
		if !prefixFDSigs[sub].valid {
			r.fail("illegal opcode 0xfd %#x", sub)
			return
		}
		o.sigImmediates(in, &prefixFDSigs[sub])
	}
}
