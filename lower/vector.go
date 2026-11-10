package lower

import (
	"encoding/binary"

	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/wasm"
)

// The v128 operations nyanjit's engine has native forms for are lowered to
// its vector IR, and each v128 local the frame does not hold is one vector
// Var. A v128 still crosses labels, calls and globals as two words: a native
// result is pushed as a vector whose words are extracted only where something
// reads them, and a native operation on words builds the vector from them.

// nvec is a native vector on the operand stack.
type nvec struct {
	id    int
	t     ir.Type
	words [2]int
	block ir.Block
}

// nativeWords is a native vector built from a pair of words in block.
type nativeWords struct {
	id    int
	block ir.Block
}

var (
	v8x16 = ir.Vec(16, 8)
	v16x8 = ir.Vec(8, 16)
	v32x4 = ir.Vec(4, 32)
	v64x2 = ir.Vec(2, 64)
)

func vtype(s shape) ir.Type { return ir.Vec(uint16(s.lanes), s.bits) }

func (f *function) vop(in ir.Instruction) int {
	if in.Bits == 0 {
		in.Bits = in.Type.LaneBits
	}
	return f.op(in)
}

func (f *function) reinterpret(id int, from, to ir.Type) int {
	if from == to {
		return id
	}
	return f.vop(ir.Instruction{Op: ir.OpVReinterpret, Type: to, A: id})
}

// vecWord extracts word k of n in the current block.
func (f *function) vecWord(n *nvec, k int) int {
	if n.block != f.cur {
		n.words, n.block = [2]int{-1, -1}, f.cur
	}
	if n.words[k] < 0 {
		w := f.reinterpret(n.id, n.t, v64x2)
		n.words[k] = f.vop(ir.Instruction{Op: ir.OpVExtract, Bits: 64, A: w, Imm: uint64(k)})
	}
	return n.words[k]
}

func (f *function) pushN(id int, t ir.Type) {
	n := &nvec{id: id, t: t, words: [2]int{-1, -1}, block: f.cur}
	f.stack = append(f.stack, val{id: -1, t: wasm.V128, vn: n}, val{id: -1, t: wasm.V128, vn: n, part: 1})
}

// popN pops a v128 as a native vector of type t.
func (f *function) popN(t ir.Type) int {
	hi, lo := f.pop(), f.pop()
	if lo.vn != nil && lo.vn == hi.vn {
		return f.reinterpret(lo.vn.id, lo.vn.t, t)
	}
	f.materialize(&lo)
	f.materialize(&hi)
	return f.reinterpret(f.fromWords(lo.id, hi.id), v64x2, t)
}

// fromWords builds a vector from its words.
func (f *function) fromWords(lo, hi int) int {
	key := [2]int{lo, hi}
	if c, ok := f.nativeOf[key]; ok && c.block == f.cur {
		return c.id
	}
	var id int
	clo, okLo := f.wordConsts[lo]
	chi, okHi := f.wordConsts[hi]
	switch {
	case okLo && okHi:
		data := make([]byte, 16)
		binary.LittleEndian.PutUint64(data, clo)
		binary.LittleEndian.PutUint64(data[8:], chi)
		id = f.vconst(data)
	case lo == hi:
		id = f.vop(ir.Instruction{Op: ir.OpVSplat, Type: v64x2, A: lo})
	default:
		zero := f.vop(ir.Instruction{Op: ir.OpVZero, Type: v64x2})
		id = f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: v64x2, A: zero, B: lo})
		id = f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: v64x2, A: id, B: hi, Imm: 1})
	}
	f.nativeOf[key] = nativeWords{id, f.cur}
	return id
}

// vconst is a 16-byte constant as a vector of 64-bit lanes.
func (f *function) vconst(data []byte) int {
	return f.reinterpret(f.vop(ir.Instruction{Op: ir.OpVConst, Type: v8x16, Data: data}), v8x16, v64x2)
}

func (f *function) splatConst(b byte) int {
	data := make([]byte, 16)
	for i := range data {
		data[i] = b
	}
	return f.vconst(data)
}

// narrowLane truncates an i32 or i64 lane value to the lane width.
func (f *function) narrowLane(s shape, x int) int {
	if s.bits < 32 {
		return f.castU(x, s.bits)
	}
	return x
}

func (f *function) binN(op ir.Opcode, t ir.Type) {
	b := f.popN(t)
	a := f.popN(t)
	f.pushN(f.vop(ir.Instruction{Op: op, Type: t, A: a, B: b}), t)
}

// maskN turns a comparison's mask into a vector of t.
func (f *function) maskN(mask int, t ir.Type) int {
	return f.vop(ir.Instruction{Op: ir.OpVMaskVector, Type: t, A: mask})
}

func (f *function) vcompare(t ir.Type, a int, cond ir.BranchCondition, b int) int {
	return f.op(ir.Instruction{Op: ir.OpVCompare, Type: ir.Mask(t.Lanes), Bits: t.LaneBits, A: a, B: b, Imm: uint64(cond)})
}

func (f *function) vfcompare(t ir.Type, a int, cond ir.FloatCondition, b int) int {
	return f.op(ir.Instruction{Op: ir.OpVFCompare, Type: ir.Mask(t.Lanes), Bits: t.LaneBits, A: a, B: b, Imm: uint64(cond)})
}

func (f *function) vselect(t ir.Type, mask, a, b int) int {
	return f.vop(ir.Instruction{Op: ir.OpSelect, Type: t, A: mask, B: a, C: b})
}

func (f *function) vzero(t ir.Type) int {
	return f.vop(ir.Instruction{Op: ir.OpVZero, Type: t})
}

var laneConditions = []ir.BranchCondition{
	ir.BranchEqual, ir.BranchNotEqual, ir.BranchLess, ir.BranchBelow, ir.BranchGreater,
	ir.BranchAbove, ir.BranchLessEqual, ir.BranchBelowEqual, ir.BranchGreaterEqual, ir.BranchAboveEqual,
}

var laneFloatConditions = []ir.FloatCondition{
	ir.FloatEqual, ir.FloatNotEqual, ir.FloatLess, ir.FloatGreater, ir.FloatLessEqual, ir.FloatGreaterEqual,
}

// nativeSIMD lowers in natively, or returns false to leave it to the word
// lowering.
func (f *function) nativeSIMD(in *wasm.Instr, sub int) bool {
	switch {
	case sub == 0x00: // v128.load
		address := f.effectiveAddress(in, 16, false)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVLoad, Type: v8x16, A: address}), v8x16)
	case sub >= 0x01 && sub <= 0x06: // v128.load8x8_s and the other widening loads
		s := []shape{i8x16, i16x8, i32x4}[(sub-1)/2]
		address := f.effectiveAddress(in, 8, false)
		w := f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: v64x2, A: f.vzero(v64x2), B: f.load64(address)})
		f.pushN(f.extendN(s, f.reinterpret(w, v64x2, vtype(s)), false, sub%2 == 1), vtype(shape{s.lanes / 2, s.bits * 2}))
	case sub >= 0x07 && sub <= 0x0a: // load splats
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x07]
		address := f.effectiveAddress(in, uint64(s.bits/8), false)
		x := f.narrowLane(s, f.loadLane(s, address))
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVSplat, Type: vtype(s), A: x}), vtype(s))
	case sub == 0x0b: // v128.store
		v := f.popN(v8x16)
		address := f.effectiveAddress(in, 16, true)
		f.vop(ir.Instruction{Op: ir.OpVStore, Type: v8x16, A: address, B: v})
	case sub == 0x0d: // i8x16.shuffle
		b := f.popN(v8x16)
		a := f.popN(v8x16)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVShuffle, Type: v8x16, A: a, B: b, Data: append([]byte(nil), in.V128[:]...)}), v8x16)
	case sub >= 0x0f && sub <= 0x14: // splats
		s := []shape{i8x16, i16x8, i32x4, i64x2, i32x4, i64x2}[sub-0x0f]
		x := f.narrowLane(s, f.popID())
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVSplat, Type: vtype(s), A: x}), vtype(s))
	case sub >= 0x15 && sub <= 0x22:
		f.laneAccessN(in, sub)
	case sub >= 0x23 && sub <= 0x40: // integer comparisons
		s := []shape{i8x16, i16x8, i32x4}[(sub-0x23)/10]
		t := vtype(s)
		b, a := f.popN(t), f.popN(t)
		f.pushN(f.maskN(f.vcompare(t, a, laneConditions[(sub-0x23)%10], b), t), t)
	case sub >= 0x41 && sub <= 0x4c: // float comparisons
		t, n := v32x4, sub-0x41
		if sub >= 0x47 {
			t, n = v64x2, sub-0x47
		}
		b, a := f.popN(t), f.popN(t)
		f.pushN(f.maskN(f.vfcompare(t, a, laneFloatConditions[n], b), t), t)
	case sub == 0x4d: // v128.not
		a := f.popN(v64x2)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpXor, Type: v64x2, A: a, B: f.splatConst(0xff)}), v64x2)
	case sub == 0x4e:
		f.binN(ir.OpAnd, v64x2)
	case sub == 0x4f: // v128.andnot
		b := f.popN(v64x2)
		a := f.popN(v64x2)
		notB := f.vop(ir.Instruction{Op: ir.OpXor, Type: v64x2, A: b, B: f.splatConst(0xff)})
		f.pushN(f.vop(ir.Instruction{Op: ir.OpAnd, Type: v64x2, A: a, B: notB}), v64x2)
	case sub == 0x50:
		f.binN(ir.OpOr, v64x2)
	case sub == 0x51:
		f.binN(ir.OpXor, v64x2)
	case sub == 0x52: // v128.bitselect
		c := f.popN(v64x2)
		b := f.popN(v64x2)
		a := f.popN(v64x2)
		x := f.vop(ir.Instruction{Op: ir.OpXor, Type: v64x2, A: a, B: b})
		x = f.vop(ir.Instruction{Op: ir.OpAnd, Type: v64x2, A: x, B: c})
		f.pushN(f.vop(ir.Instruction{Op: ir.OpXor, Type: v64x2, A: b, B: x}), v64x2)
	case sub >= 0x54 && sub <= 0x57: // load lane
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x54]
		v := f.popN(vtype(s))
		address := f.effectiveAddress(in, uint64(s.bits/8), false)
		x := f.narrowLane(s, f.loadLane(s, address))
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: vtype(s), A: v, B: x, Imm: uint64(in.Lane)}), vtype(s))
	case sub >= 0x58 && sub <= 0x5b: // store lane
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x58]
		v := f.popN(vtype(s))
		address := f.effectiveAddress(in, uint64(s.bits/8), true)
		x := f.vop(ir.Instruction{Op: ir.OpVExtract, Bits: s.bits, A: v, Imm: uint64(in.Lane)})
		store := []ir.Opcode{ir.OpStore8, ir.OpStore16, ir.OpStore32, ir.OpStore64}[sub-0x58]
		f.op(ir.Instruction{Op: store, Bits: s.bits, A: address, B: x})
	case sub == 0x5c || sub == 0x5d: // load32_zero, load64_zero
		s := map[int]shape{0x5c: i32x4, 0x5d: i64x2}[sub]
		address := f.effectiveAddress(in, uint64(s.bits/8), false)
		x := f.loadLane(s, address)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: vtype(s), A: f.vzero(vtype(s)), B: x}), vtype(s))
	case sub >= 0x60 && sub <= 0xdf:
		return f.integerN(sub)
	case sub >= 0xe0 && sub <= 0xf7:
		return f.floatN(sub)
	case sub >= 0xf8 && sub <= 0xfb:
		op := []ir.Opcode{ir.OpFToSigned, ir.OpFToUnsigned, ir.OpFFromSigned, ir.OpFFromUnsigned}[sub-0xf8]
		a := f.popN(v32x4)
		// Imm 0 is ConversionSaturate, Wasm's trunc_sat.
		f.pushN(f.vop(ir.Instruction{Op: op, Type: v32x4, A: a}), v32x4)
	default:
		return false
	}
	return true
}

// laneAccessN lowers extract_lane and replace_lane.
func (f *function) laneAccessN(in *wasm.Instr, sub int) {
	type access struct {
		s       shape
		t       wasm.ValType
		replace bool
		signed  bool
	}
	a := map[int]access{
		0x15: {i8x16, wasm.I32, false, true}, 0x16: {i8x16, wasm.I32, false, false}, 0x17: {i8x16, wasm.I32, true, false},
		0x18: {i16x8, wasm.I32, false, true}, 0x19: {i16x8, wasm.I32, false, false}, 0x1a: {i16x8, wasm.I32, true, false},
		0x1b: {i32x4, wasm.I32, false, false}, 0x1c: {i32x4, wasm.I32, true, false},
		0x1d: {i64x2, wasm.I64, false, false}, 0x1e: {i64x2, wasm.I64, true, false},
		0x1f: {i32x4, wasm.F32, false, false}, 0x20: {i32x4, wasm.F32, true, false},
		0x21: {i64x2, wasm.F64, false, false}, 0x22: {i64x2, wasm.F64, true, false},
	}[sub]
	t := vtype(a.s)
	if a.replace {
		x := f.narrowLane(a.s, f.popID())
		v := f.popN(t)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpVInsertZero, Type: t, A: v, B: x, Imm: uint64(in.Lane)}), t)
		return
	}
	v := f.popN(t)
	x := f.vop(ir.Instruction{Op: ir.OpVExtract, Bits: a.s.bits, A: v, Imm: uint64(in.Lane)})
	switch {
	case a.s.bits >= 32:
	case a.signed:
		x = f.sext(x, uint64(a.s.bits), 32)
	default:
		x = f.castU(x, 32)
	}
	f.push(x, a.t)
}

// extendN widens the low or high half of a's lanes of shape s.
func (f *function) extendN(s shape, a int, high, signed bool) int {
	op := ir.OpVExtendUnsigned
	if signed {
		op = ir.OpVExtendSigned
	}
	var imm uint64
	if high {
		imm = 1
	}
	return f.vop(ir.Instruction{Op: op, Type: vtype(shape{s.lanes / 2, s.bits * 2}), A: a, Imm: imm})
}

// integerN lowers the integer lane operations from 0x60 to 0xdf it can.
func (f *function) integerN(sub int) bool {
	s := []shape{i8x16, i16x8, i32x4, i64x2}[(sub-0x60)/0x20]
	t := vtype(s)
	op := (sub - 0x60) % 0x20
	switch op {
	case 0x00: // abs
		a := f.popN(t)
		neg := f.vop(ir.Instruction{Op: ir.OpSub, Type: t, A: f.vzero(t), B: a})
		f.pushN(f.vselect(t, f.vcompare(t, a, ir.BranchLess, f.vzero(t)), neg, a), t)
	case 0x01: // neg
		a := f.popN(t)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpSub, Type: t, A: f.vzero(t), B: a}), t)
	case 0x03: // all_true
		a := f.popN(t)
		bits := f.op(ir.Instruction{Op: ir.OpVMaskBits, Bits: 32, A: f.vcompare(t, a, ir.BranchNotEqual, f.vzero(t))})
		f.push(f.icmp(32, bits, ir.BranchEqual, f.constant(32, 1<<s.lanes-1)), wasm.I32)
	case 0x04: // bitmask
		a := f.popN(t)
		f.push(f.op(ir.Instruction{Op: ir.OpVMaskBits, Bits: 32, A: f.vcompare(t, a, ir.BranchLess, f.vzero(t))}), wasm.I32)
	case 0x05, 0x06: // narrow_s, narrow_u to s from twice the width
		if s.bits > 16 || !f.nativeNarrow(s, op == 0x05) {
			return false
		}
		wide := vtype(shape{s.lanes / 2, s.bits * 2})
		b, a := f.popN(wide), f.popN(wide)
		narrow := ir.OpVNarrowUnsigned
		if op == 0x05 {
			narrow = ir.OpVNarrowSigned
		}
		f.pushN(f.vop(ir.Instruction{Op: narrow, Type: t, A: a, B: b}), t)
	case 0x07, 0x08, 0x09, 0x0a: // extend_low_s, extend_high_s, extend_low_u, extend_high_u
		if s.bits == 8 {
			return false
		}
		narrow := shape{s.lanes * 2, s.bits / 2}
		a := f.popN(vtype(narrow))
		f.pushN(f.extendN(narrow, a, op%2 == 0, op <= 0x08), t)
	case 0x0b, 0x0c, 0x0d: // shl, shr_s, shr_u by a constant
		n := f.stack[len(f.stack)-1]
		c, ok := f.consts[n.id]
		if n.cmp != nil || !ok {
			return false
		}
		if !f.nativeShift(s, op-0x0b) {
			// Shift the words by the constant instead.
			return f.shiftWordsImm(s, op-0x0b, c&uint64(s.bits-1))
		}
		f.pop()
		a := f.popN(t)
		shift := []ir.Opcode{ir.OpShiftLeft, ir.OpShiftRightArithmetic, ir.OpShiftRight}[op-0x0b]
		f.pushN(f.vop(ir.Instruction{Op: shift, Type: t, A: a, Imm: c & uint64(s.bits-1)}), t)
	case 0x0e: // add
		f.binN(ir.OpAdd, t)
	case 0x11: // sub
		f.binN(ir.OpSub, t)
	case 0x15: // mul
		if s.bits == 8 || s.bits == 64 {
			return false
		}
		f.binN(ir.OpMul, t)
	case 0x16, 0x17, 0x18, 0x19: // min_s, min_u, max_s, max_u, or i64x2 comparisons
		if s.bits == 64 {
			return f.i64CompareN(sub)
		}
		b, a := f.popN(t), f.popN(t)
		if f.c.opt.Arch == "arm64" {
			minMax := []ir.Opcode{ir.OpMinSigned, ir.OpMinUnsigned, ir.OpMaxSigned, ir.OpMaxUnsigned}[op-0x16]
			f.pushN(f.vop(ir.Instruction{Op: minMax, Type: t, A: a, B: b}), t)
			return true
		}
		cond := []ir.BranchCondition{ir.BranchLess, ir.BranchBelow, ir.BranchGreater, ir.BranchAbove}[op-0x16]
		f.pushN(f.vselect(t, f.vcompare(t, a, cond, b), a, b), t)
	case 0x1a, 0x1b:
		if s.bits == 64 {
			return f.i64CompareN(sub)
		}
		return false
	case 0x1c, 0x1d, 0x1e, 0x1f: // extmul_low_s, extmul_high_s, extmul_low_u, extmul_high_u
		if s.bits == 8 || s.bits == 64 {
			return false
		}
		narrow := shape{s.lanes * 2, s.bits / 2}
		b, a := f.popN(vtype(narrow)), f.popN(vtype(narrow))
		high, signed := op%2 == 1, op <= 0x1d
		xa, xb := f.extendN(narrow, a, high, signed), f.extendN(narrow, b, high, signed)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpMul, Type: t, A: xa, B: xb}), t)
	default:
		return false
	}
	return true
}

// i64CompareN lowers the i64x2 comparisons eq, ne, lt_s, gt_s, le_s and ge_s.
func (f *function) i64CompareN(sub int) bool {
	if sub < 0xd6 || sub > 0xdb {
		return false
	}
	cond := []ir.BranchCondition{ir.BranchEqual, ir.BranchNotEqual, ir.BranchLess, ir.BranchGreater, ir.BranchLessEqual, ir.BranchGreaterEqual}[sub-0xd6]
	b, a := f.popN(v64x2), f.popN(v64x2)
	f.pushN(f.maskN(f.vcompare(v64x2, a, cond, b), v64x2), v64x2)
	return true
}

// floatN lowers the f32x4 and f64x2 arithmetic from 0xe0 to 0xf7 it can.
func (f *function) floatN(sub int) bool {
	t, op, sign := v32x4, sub-0xe0, byte(0x80)
	signAt := 3
	if sub >= 0xec {
		t, op, signAt = v64x2, sub-0xec, 7
	}
	signs := func() []byte {
		data := make([]byte, 16)
		for i := signAt; i < 16; i += int(t.LaneBits / 8) {
			data[i] = sign
		}
		return data
	}
	switch op {
	case 0: // abs
		a := f.popN(t)
		mask := f.reinterpret(f.vop(ir.Instruction{Op: ir.OpXor, Type: v64x2, A: f.vconst(signs()), B: f.splatConst(0xff)}), v64x2, t)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpAnd, Type: t, A: a, B: mask}), t)
	case 1: // neg
		a := f.popN(t)
		f.pushN(f.vop(ir.Instruction{Op: ir.OpXor, Type: t, A: a, B: f.reinterpret(f.vconst(signs()), v64x2, t)}), t)
	case 3, 4, 5, 6, 7, 8, 9:
		if op == 3 { // sqrt
			f.pushN(f.vop(ir.Instruction{Op: ir.OpFSqrt, Type: t, A: f.popN(t)}), t)
			return true
		}
		// add, sub, mul, div, min, max
		f.binN([]ir.Opcode{ir.OpFAdd, ir.OpFSub, ir.OpFMul, ir.OpFDiv, ir.OpFMin, ir.OpFMax}[op-4], t)
	case 10, 11: // pmin: b < a ? b : a; pmax: a < b ? b : a
		b, a := f.popN(t), f.popN(t)
		if op == 10 {
			f.pushN(f.vselect(t, f.vfcompare(t, b, ir.FloatLess, a), b, a), t)
		} else {
			f.pushN(f.vselect(t, f.vfcompare(t, a, ir.FloatLess, b), b, a), t)
		}
	default:
		return false
	}
	return true
}

// shiftWordsImm shifts a's lanes by the constant n, popped with a, on its
// words: a logical shift crosses lanes only by bits a mask clears.
func (f *function) shiftWordsImm(s shape, kind int, n uint64) bool {
	if kind == 1 && s.bits != 64 {
		return false
	}
	f.pop()
	a := f.popV()
	switch {
	case n == 0:
		f.pushV(a)
	case s.bits == 64:
		op := []ir.Opcode{ir.OpShiftLeft, ir.OpShiftRightArithmetic, ir.OpShiftRight}[kind]
		f.pushV(f.words1(a, func(x int) int { return f.shiftImm(op, 64, x, n) }))
	case kind == 0:
		mask := f.c64(s.splatBits(s.laneMask() << n))
		f.pushV(f.words1(a, func(x int) int { return f.and64(f.shl64(x, n), mask) }))
	default:
		mask := f.c64(s.splatBits(s.laneMask() >> n))
		f.pushV(f.words1(a, func(x int) int { return f.and64(f.shr64(x, n), mask) }))
	}
	return true
}

// nativeShift says whether nyanjit's engine shifts lanes of s by a constant
// natively, kind indexing shl, shr_s and shr_u: every width on arm64, and on
// SSE2 all but byte shifts and 64-bit arithmetic ones.
func (f *function) nativeShift(s shape, kind int) bool {
	switch f.c.opt.Arch {
	case "arm64":
		return true
	case "amd64":
		return s.bits != 8 && !(kind == 1 && s.bits == 64)
	}
	return s.bits == 32
}

// nativeNarrow says whether nyanjit's engine narrows to lanes of s natively:
// every form on arm64, and on SSE2 all but unsigned to halfwords.
func (f *function) nativeNarrow(s shape, signed bool) bool {
	switch f.c.opt.Arch {
	case "arm64":
		return true
	case "amd64":
		return signed || s.bits == 8
	}
	return false
}
