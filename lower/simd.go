package lower

import (
	"encoding/binary"

	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/wasm"
)

// SIMD lowers each v128 as two 64-bit words, low first. nyanjit's vectors do
// not help yet: it scalarizes them in any program with control flow or Vars,
// which is every Wasm function, and it has no floating-point lanes. So the
// common integer and bitwise operations work on the words directly, SWAR
// style, and the rest go lane by lane through the scalar lowering, which keeps
// NaN, rounding and saturation exactly as the scalar instructions have them.

// vec is a v128 as its two words.
type vec struct{ lo, hi int }

func (v vec) word(i int) int {
	if i == 0 {
		return v.lo
	}
	return v.hi
}

// shape is a lane interpretation: lanes of bits each.
type shape struct {
	lanes int
	bits  uint8
}

var (
	i8x16 = shape{16, 8}
	i16x8 = shape{8, 16}
	i32x4 = shape{4, 32}
	i64x2 = shape{2, 64}
)

// laneMask is the mask of one lane's bits.
func (s shape) laneMask() uint64 {
	if s.bits == 64 {
		return ^uint64(0)
	}
	return 1<<s.bits - 1
}

// splatBits repeats a lane's bits across a word.
func (s shape) splatBits(v uint64) uint64 {
	v &= s.laneMask()
	out := v
	for shift := uint(s.bits); shift < 64; shift += uint(s.bits) {
		out |= v << shift
	}
	return out
}

// laneType is the scalar type a lane computes in.
func (s shape) laneType() wasm.ValType {
	if s.bits == 64 {
		return wasm.I64
	}
	return wasm.I32
}

func (s shape) laneWidth() uint8 { return width(s.laneType()) }

func isVectorAccess(op wasm.Opcode) bool {
	return op >= 0xfd00 && op <= 0xfd0b || op >= 0xfd54 && op <= 0xfd5d
}

func (f *function) popV() vec {
	w := f.popWords(2)
	return vec{w[0].id, w[1].id}
}

func (f *function) pushV(v vec) {
	f.push(v.lo, wasm.V128)
	f.push(v.hi, wasm.V128)
}

func (f *function) c64(v uint64) int { return f.constant(64, v) }

func (f *function) and64(a, b int) int { return f.bin(ir.OpAnd, 64, a, b) }
func (f *function) or64(a, b int) int  { return f.bin(ir.OpOr, 64, a, b) }
func (f *function) xor64(a, b int) int { return f.bin(ir.OpXor, 64, a, b) }
func (f *function) shl64(a int, n uint64) int {
	if n == 0 {
		return a
	}
	return f.shiftImm(ir.OpShiftLeft, 64, a, n)
}
func (f *function) shr64(a int, n uint64) int {
	if n == 0 {
		return a
	}
	return f.shiftImm(ir.OpShiftRight, 64, a, n)
}

// words2 applies fn to each pair of words.
func (f *function) words2(a, b vec, fn func(x, y int) int) vec {
	return vec{fn(a.lo, b.lo), fn(a.hi, b.hi)}
}

func (f *function) words1(a vec, fn func(x int) int) vec {
	return vec{fn(a.lo), fn(a.hi)}
}

// lane returns lane i of v, zero-extended to the lane type, or sign-extended
// with signed.
func (f *function) lane(v vec, s shape, i int, signed bool) int {
	pos := i * int(s.bits)
	w := f.shr64(v.word(pos/64), uint64(pos%64))
	if s.bits == 64 {
		return w
	}
	x := f.castU(w, 32)
	switch {
	case s.bits == 32:
	case signed:
		x = f.sext(x, uint64(s.bits), 32)
	default:
		x = f.bin(ir.OpAnd, 32, x, f.constant(32, s.laneMask()))
	}
	return x
}

// laneKey names a vector's lanes of one width in function.lanesOf.
type laneKey struct {
	lo, hi int
	bits   uint8
}

// knownLanes are a vector's lanes, zero-extended. Lanes packed into a vector
// come from the block that defines its words, so they hold wherever the
// vector is used; lanes extracted from one hold only in the block they were
// extracted in.
type knownLanes struct {
	lanes    []int
	block    ir.Block
	anywhere bool
}

// lanes returns v's lanes. A chain of lane-wise operations reuses them
// rather than packing and extracting them again in between.
func (f *function) lanes(v vec, s shape, signed bool) []int {
	key := laneKey{v.lo, v.hi, s.bits}
	known, ok := f.lanesOf[key]
	if !ok || !known.anywhere && known.block != f.cur {
		known = knownLanes{lanes: make([]int, s.lanes), block: f.cur}
		for i := range known.lanes {
			known.lanes[i] = f.lane(v, s, i, false)
		}
		f.lanesOf[key] = known
	}
	out := append([]int(nil), known.lanes...)
	if signed && s.bits < 32 {
		for i, x := range out {
			out[i] = f.sext(x, uint64(s.bits), 32)
		}
	}
	return out
}

// pack builds a vector from lane values in the lane type, of which only the
// lane's bits count.
func (f *function) pack(s shape, lanes []int) vec {
	per := 64 / int(s.bits)
	var words [2]int
	clean := make([]int, len(lanes))
	for k := range words {
		acc := -1
		for j := range per {
			x := lanes[k*per+j]
			if s.bits < 32 {
				x = f.bin(ir.OpAnd, 32, x, f.constant(32, s.laneMask()))
			}
			clean[k*per+j] = x
			if s.bits < 64 {
				x = f.castU(x, 64)
			}
			x = f.shl64(x, uint64(j)*uint64(s.bits))
			if acc < 0 {
				acc = x
			} else {
				acc = f.or64(acc, x)
			}
		}
		words[k] = acc
	}
	f.lanesOf[laneKey{words[0], words[1], s.bits}] = knownLanes{lanes: clean, anywhere: true}
	return vec{words[0], words[1]}
}

// lanewise1 and lanewise2 apply fn to each lane.
func (f *function) lanewise1(s shape, a vec, signed bool, fn func(x int) int) vec {
	xs := f.lanes(a, s, signed)
	for i, x := range xs {
		xs[i] = fn(x)
	}
	return f.pack(s, xs)
}

func (f *function) lanewise2(s shape, a, b vec, signed bool, fn func(x, y int) int) vec {
	xs, ys := f.lanes(a, s, signed), f.lanes(b, s, signed)
	for i := range xs {
		xs[i] = fn(xs[i], ys[i])
	}
	return f.pack(s, xs)
}

// scalarOp applies scalar instruction op to args of type t through the
// scalar lowering, returning its result.
func (f *function) scalarOp(op wasm.Opcode, t wasm.ValType, args ...int) int {
	for _, a := range args {
		f.push(a, t)
	}
	f.numeric(op)
	return f.popID()
}

// SWAR forms. high has each lane's top bit.

func (f *function) swarAdd(s shape, a, b int) int {
	if s.bits == 64 {
		return f.bin(ir.OpAdd, 64, a, b)
	}
	high := s.splatBits(1 << (s.bits - 1))
	low := f.c64(^high)
	sum := f.bin(ir.OpAdd, 64, f.and64(a, low), f.and64(b, low))
	return f.xor64(sum, f.and64(f.xor64(a, b), f.c64(high)))
}

func (f *function) swarSub(s shape, a, b int) int {
	if s.bits == 64 {
		return f.bin(ir.OpSub, 64, a, b)
	}
	high := s.splatBits(1 << (s.bits - 1))
	diff := f.bin(ir.OpSub, 64, f.or64(a, f.c64(high)), f.and64(b, f.c64(^high)))
	return f.xor64(diff, f.and64(f.xor64(f.xor64(a, b), f.c64(high)), f.c64(high)))
}

// swarNonzero returns each lane's top bit set when the lane is nonzero, and
// every other bit clear.
func (f *function) swarNonzero(s shape, x int) int {
	high := s.splatBits(1 << (s.bits - 1))
	low := f.c64(^high)
	t := f.or64(f.bin(ir.OpAdd, 64, f.and64(x, low), low), x)
	return f.and64(t, f.c64(high))
}

// spread turns each lane's top bit into a full lane.
func (f *function) spread(s shape, tops int) int {
	ones := f.shr64(tops, uint64(s.bits-1))
	return f.bin(ir.OpMul, 64, ones, f.c64(s.laneMask()))
}

func (f *function) splat(s shape, x int) vec {
	var w int
	switch s.bits {
	case 64:
		w = x
	case 32:
		w = f.castU(x, 64)
		w = f.or64(w, f.shl64(w, 32))
	default:
		x = f.bin(ir.OpAnd, 32, x, f.constant(32, s.laneMask()))
		w = f.bin(ir.OpMul, 64, f.castU(x, 64), f.c64(s.splatBits(1)))
	}
	f.lanesOf[laneKey{w, w, s.bits}] = knownLanes{lanes: repeat(x, s.lanes), anywhere: true}
	return vec{w, w}
}

func repeat(x, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = x
	}
	return out
}

// splatLane returns the lane of v when every lane is known to be the same.
func (f *function) splatLane(v vec, s shape) (int, bool) {
	known, ok := f.lanesOf[laneKey{v.lo, v.hi, s.bits}]
	if !ok || !known.anywhere && known.block != f.cur {
		return 0, false
	}
	for _, x := range known.lanes {
		if x != known.lanes[0] {
			return 0, false
		}
	}
	return known.lanes[0], true
}

// splatLocals finds the v128 locals that only ever hold splats, by shape:
// every write takes a splat's result, and none is a parameter, whose value
// could be anything. A local never written holds zero, a splat of anything.
func splatLocals(body []byte, params int, types func(uint32) wasm.ValType) (map[uint32]shape, error) {
	shapes := map[uint32]shape{}
	bad := map[uint32]bool{}
	ops := wasm.NewOpReader(body)
	var in wasm.Instr
	var prev wasm.Opcode
	for !ops.Done() {
		if err := ops.Next(&in); err != nil {
			return nil, err
		}
		if (in.Op == wasm.OpLocalSet || in.Op == wasm.OpLocalTee) && types(in.Index) == wasm.V128 {
			s, isSplat := splatShapes[prev]
			if old, seen := shapes[in.Index]; !isSplat || seen && old != s {
				bad[in.Index] = true
			}
			shapes[in.Index] = s
		}
		prev = in.Op
	}
	for i := range shapes {
		if bad[i] || int(i) < params {
			delete(shapes, i)
		}
	}
	return shapes, nil
}

var splatShapes = map[wasm.Opcode]shape{0xfd0f: i8x16, 0xfd10: i16x8, 0xfd11: i32x4, 0xfd12: i64x2, 0xfd13: i32x4, 0xfd14: i64x2}

// gotSplatLocal records that the v128 just read from local i is a splat.
func (f *function) gotSplatLocal(i uint32) {
	s, ok := f.splats[i]
	if !ok {
		return
	}
	v := vec{f.stack[len(f.stack)-2].id, f.stack[len(f.stack)-1].id}
	f.lanesOf[laneKey{v.lo, v.hi, s.bits}] = knownLanes{lanes: repeat(f.lane(v, s, 0, false), s.lanes), block: f.cur}
}

// mask turns an i32 0 or 1 into a lane of all zeros or all ones.
func (f *function) laneMaskOf(s shape, c int) int {
	if s.bits == 64 {
		return f.bin(ir.OpSub, 64, f.c64(0), f.castU(c, 64))
	}
	return f.bin(ir.OpSub, 32, f.constant(32, 0), c)
}

func (f *function) simd(in *wasm.Instr) bool {
	sub := int(in.Op & 0xff)
	if f.nativeSIMD(in, sub) {
		return true
	}
	switch {
	case isVectorAccess(in.Op):
		f.vectorAccess(in, sub)
	case sub == 0x0c:
		lo, hi := binary.LittleEndian.Uint64(in.V128[:8]), binary.LittleEndian.Uint64(in.V128[8:])
		v := vec{f.c64(lo), f.c64(hi)}
		f.wordConsts[v.lo], f.wordConsts[v.hi] = lo, hi
		f.pushV(v)
	case sub == 0x0d:
		b, a := f.popV(), f.popV()
		f.pushV(f.shuffle(in.V128, [4]int{a.lo, a.hi, b.lo, b.hi}))
	case sub == 0x0e:
		b, a := f.popV(), f.popV()
		f.pushV(f.swizzle(a, b))
	case sub >= 0x0f && sub <= 0x14:
		s := []shape{i8x16, i16x8, i32x4, i64x2, i32x4, i64x2}[sub-0x0f]
		f.pushV(f.splat(s, f.popID()))
	case sub >= 0x15 && sub <= 0x22:
		f.laneAccess(in, sub)
	case sub >= 0x23 && sub <= 0x40:
		s := []shape{i8x16, i16x8, i32x4}[(sub-0x23)/10]
		f.intCompare128(s, (sub-0x23)%10)
	case sub >= 0x41 && sub <= 0x4c:
		ff, t := &format32, wasm.F32
		if sub >= 0x47 {
			ff, t = &format64, wasm.F64
		}
		cond := (sub - 0x41) % 6
		b, a := f.popV(), f.popV()
		f.pushV(f.floatLanes2(ff, a, b, func(x, y int) int {
			return f.laneMaskOf(floatShape(ff), f.scalarOp(floatCompareOp(t, cond), t, x, y))
		}))
	case sub == 0x4d:
		a := f.popV()
		f.pushV(f.words1(a, func(x int) int { return f.xor64(x, f.c64(^uint64(0))) }))
	case sub >= 0x4e && sub <= 0x51:
		b, a := f.popV(), f.popV()
		f.pushV(f.words2(a, b, func(x, y int) int {
			switch sub {
			case 0x4e:
				return f.and64(x, y)
			case 0x4f:
				return f.and64(x, f.xor64(y, f.c64(^uint64(0))))
			case 0x50:
				return f.or64(x, y)
			}
			return f.xor64(x, y)
		}))
	case sub == 0x52:
		c, b, a := f.popV(), f.popV(), f.popV()
		f.pushV(vec{f.xor64(b.lo, f.and64(f.xor64(a.lo, b.lo), c.lo)), f.xor64(b.hi, f.and64(f.xor64(a.hi, b.hi), c.hi))})
	case sub == 0x53:
		a := f.popV()
		f.push(f.castU(f.icmp(64, f.or64(a.lo, a.hi), ir.BranchNotEqual, f.c64(0)), 32), wasm.I32)
	case sub == 0x5e:
		// f32x4.demote_f64x2_zero
		a := f.popV()
		lanes := []int{f.scalarOp(0xb6, wasm.F64, a.lo), f.scalarOp(0xb6, wasm.F64, a.hi), f.constant(32, 0), f.constant(32, 0)}
		f.pushV(f.pack(i32x4, lanes))
	case sub == 0x5f:
		// f64x2.promote_low_f32x4
		a := f.popV()
		xs := f.lanes(a, i32x4, false)
		f.pushV(vec{f.scalarOp(0xbb, wasm.F32, xs[0]), f.scalarOp(0xbb, wasm.F32, xs[1])})
	case sub >= 0x60 && sub <= 0xdf:
		return f.integerSIMD(sub)
	case sub >= 0xe0 && sub <= 0xf7:
		return f.floatSIMD(sub)
	default:
		return f.conversionSIMD(sub)
	}
	return true
}

// floatShape is the integer shape of a float format's lanes.
func floatShape(ff *floatFormat) shape {
	if ff.bits == 32 {
		return i32x4
	}
	return i64x2
}

func floatCompareOp(t wasm.ValType, cond int) wasm.Opcode {
	if t == wasm.F32 {
		return wasm.Opcode(0x5b + cond)
	}
	return wasm.Opcode(0x61 + cond)
}

func (f *function) floatLanes1(ff *floatFormat, a vec, fn func(x int) int) vec {
	return f.lanewise1(floatShape(ff), a, false, fn)
}

func (f *function) floatLanes2(ff *floatFormat, a, b vec, fn func(x, y int) int) vec {
	return f.lanewise2(floatShape(ff), a, b, false, fn)
}

// vectorAccess lowers the vector loads and stores.
func (f *function) vectorAccess(in *wasm.Instr, sub int) {
	switch {
	case sub == 0x00:
		address := f.effectiveAddress(in, 16, false)
		f.pushV(vec{f.load64(address), f.load64(f.add64(address, 8))})
	case sub >= 0x01 && sub <= 0x06:
		// v128.load8x8_s and the other widening loads.
		address := f.effectiveAddress(in, 8, false)
		s := []shape{i8x16, i16x8, i32x4}[(sub-1)/2]
		f.pushV(f.extend(s, vec{f.load64(address), f.c64(0)}, false, sub%2 == 1))
	case sub >= 0x07 && sub <= 0x0a:
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x07]
		address := f.effectiveAddress(in, uint64(s.bits/8), false)
		f.pushV(f.splat(s, f.loadLane(s, address)))
	case sub == 0x0b:
		v := f.popV()
		address := f.effectiveAddress(in, 16, true)
		f.op(ir.Instruction{Op: ir.OpStore64, A: address, B: v.lo})
		f.op(ir.Instruction{Op: ir.OpStore64, A: f.add64(address, 8), B: v.hi})
	case sub >= 0x54 && sub <= 0x57:
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x54]
		v := f.popV()
		address := f.effectiveAddress(in, uint64(s.bits/8), false)
		f.pushV(f.replaceLane(v, s, int(in.Lane), f.loadLane(s, address)))
	case sub >= 0x58 && sub <= 0x5b:
		s := []shape{i8x16, i16x8, i32x4, i64x2}[sub-0x58]
		v := f.popV()
		address := f.effectiveAddress(in, uint64(s.bits/8), true)
		x := f.lane(v, s, int(in.Lane), false)
		store := []ir.Opcode{ir.OpStore8, ir.OpStore16, ir.OpStore32, ir.OpStore64}[sub-0x58]
		if s.bits < 32 {
			x = f.castU(x, s.bits)
		}
		f.op(ir.Instruction{Op: store, Bits: s.bits, A: address, B: x})
	case sub == 0x5c:
		address := f.effectiveAddress(in, 4, false)
		f.pushV(vec{f.castU(f.loadLane(i32x4, address), 64), f.c64(0)})
	case sub == 0x5d:
		address := f.effectiveAddress(in, 8, false)
		f.pushV(vec{f.load64(address), f.c64(0)})
	}
}

// loadLane loads one lane, zero-extended to the lane type.
func (f *function) loadLane(s shape, address int) int {
	switch s.bits {
	case 8:
		return f.castU(f.op(ir.Instruction{Op: ir.OpLoad8, Bits: 8, A: address}), 32)
	case 16:
		return f.castU(f.op(ir.Instruction{Op: ir.OpLoad16, Bits: 16, A: address}), 32)
	case 32:
		return f.op(ir.Instruction{Op: ir.OpLoad32, Bits: 32, A: address})
	}
	return f.load64(address)
}

// replaceLane returns v with lane i replaced by x.
func (f *function) replaceLane(v vec, s shape, i int, x int) vec {
	pos := i * int(s.bits)
	k, shift := pos/64, uint64(pos%64)
	if s.bits < 64 {
		if s.bits < 32 {
			x = f.bin(ir.OpAnd, 32, x, f.constant(32, s.laneMask()))
		}
		x = f.castU(x, 64)
	}
	w := x
	if s.bits < 64 {
		kept := f.and64(v.word(k), f.c64(^(s.laneMask() << shift)))
		w = f.or64(kept, f.shl64(x, shift))
	}
	if k == 0 {
		return vec{w, v.hi}
	}
	return vec{v.lo, w}
}

// laneAccess lowers extract_lane and replace_lane.
func (f *function) laneAccess(in *wasm.Instr, sub int) {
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
	if a.replace {
		x := f.popID()
		v := f.popV()
		f.pushV(f.replaceLane(v, a.s, int(in.Lane), x))
		return
	}
	v := f.popV()
	f.push(f.lane(v, a.s, int(in.Lane), a.signed), a.t)
}

// shuffle picks bytes from src, the words of two vectors, by index. Runs of
// bytes that stay adjacent move together.
func (f *function) shuffle(index [16]byte, src [4]int) vec {
	var out [2]int
	for k := range out {
		acc := -1
		for j := 0; j < 8; {
			from := int(index[8*k+j])
			n := 1
			for j+n < 8 && int(index[8*k+j+n]) == from+n && (from+n)/8 == from/8 {
				n++
			}
			var part int
			if n == 8 {
				part = src[from/8]
			} else {
				part = f.shr64(src[from/8], uint64(from%8)*8)
				if from%8+n < 8 {
					part = f.and64(part, f.c64(1<<(8*uint(n))-1))
				}
				part = f.shl64(part, uint64(j)*8)
			}
			if acc < 0 {
				acc = part
			} else {
				acc = f.or64(acc, part)
			}
			j += n
		}
		out[k] = acc
	}
	return vec{out[0], out[1]}
}

// swizzle picks a's bytes by the indices in b, with 0 for an index past 15.
func (f *function) swizzle(a, b vec) vec {
	lanes := make([]int, 16)
	for i := range lanes {
		index := f.castU(f.lane(b, i8x16, i, false), 64)
		word := f.sel(64, f.and64(index, f.c64(8)), a.hi, a.lo)
		shift := f.shiftImm(ir.OpShiftLeft, 64, f.and64(index, f.c64(7)), 3)
		x := f.bin(ir.OpShiftRightBy, 64, word, shift)
		inRange := f.icmp(64, index, ir.BranchBelow, f.c64(16))
		lanes[i] = f.castU(f.sel(64, inRange, x, f.c64(0)), 32)
	}
	return f.pack(i8x16, lanes)
}

// intCompare128 lowers the i8x16, i16x8 and i32x4 comparisons, n indexing
// eq, ne, lt_s, lt_u, gt_s, gt_u, le_s, le_u, ge_s, ge_u.
func (f *function) intCompare128(s shape, n int) {
	b, a := f.popV(), f.popV()
	if n <= 1 {
		// Equality: a lane is nonzero in a^b exactly when the lanes differ.
		ne := f.words2(a, b, func(x, y int) int { return f.spread(s, f.swarNonzero(s, f.xor64(x, y))) })
		if n == 0 {
			ne = f.words1(ne, func(x int) int { return f.xor64(x, f.c64(^uint64(0))) })
		}
		f.pushV(ne)
		return
	}
	signed := n%2 == 0
	f.pushV(f.words2(a, b, func(x, y int) int {
		switch (n - 2) / 2 {
		case 0: // lt
			return f.swarLess(s, x, y, signed)
		case 1: // gt
			return f.swarLess(s, y, x, signed)
		case 2: // le
			return f.not64(f.swarLess(s, y, x, signed))
		}
		return f.not64(f.swarLess(s, x, y, signed))
	}))
}

func (f *function) not64(x int) int { return f.xor64(x, f.c64(^uint64(0))) }

// swarLess returns full lanes where x's lane is below y's: the borrow out of
// each lane of x-y. Flipping the sign bits makes a signed comparison unsigned.
func (f *function) swarLess(s shape, x, y int, signed bool) int {
	high := f.c64(s.splatBits(1 << (s.bits - 1)))
	if signed {
		x, y = f.xor64(x, high), f.xor64(y, high)
	}
	d := f.swarSub(s, x, y)
	borrow := f.or64(f.and64(f.not64(x), y), f.and64(f.not64(f.xor64(x, y)), d))
	return f.spread(s, f.and64(borrow, high))
}

// extend widens the low or high half of a's lanes of shape s.
func (f *function) extend(s shape, a vec, high, signed bool) vec {
	if s.bits < 32 {
		// Spread each half word's lanes apart, then fill in the signs.
		w := a.lo
		if high {
			w = a.hi
		}
		return vec{f.widen(s, f.and64(w, f.c64(0xffffffff)), signed), f.widen(s, f.shr64(w, 32), signed)}
	}
	wide := shape{s.lanes / 2, s.bits * 2}
	xs := f.lanes(a, s, signed)
	if high {
		xs = xs[s.lanes/2:]
	}
	xs = xs[:s.lanes/2]
	if wide.bits == 64 {
		for i, x := range xs {
			if signed {
				xs[i] = f.sext(x, 32, 64)
			} else {
				xs[i] = f.castU(x, 64)
			}
		}
	}
	return f.pack(wide, xs)
}

// widen spreads the lanes of shape s in the low half of x, whose high half is
// zero, to twice their width.
func (f *function) widen(s shape, x int, signed bool) int {
	wide := shape{s.lanes / 2, s.bits * 2}
	x = f.and64(f.or64(x, f.shl64(x, 16)), f.c64(0x0000ffff0000ffff))
	if s.bits == 8 {
		x = f.and64(f.or64(x, f.shl64(x, 8)), f.c64(0x00ff00ff00ff00ff))
	}
	if signed {
		signs := f.and64(f.shr64(x, uint64(s.bits-1)), f.c64(wide.splatBits(1)))
		x = f.or64(x, f.bin(ir.OpMul, 64, signs, f.c64(wide.laneMask()&^s.laneMask())))
	}
	return x
}

// shiftCount masks a shift count to the lane width.
func (f *function) shiftCount(s shape, n int) int {
	return f.castU(f.bin(ir.OpAnd, 32, n, f.constant(32, uint64(s.bits-1))), 64)
}

func (f *function) shift(s shape, kind int, a vec, n int) vec {
	count := f.shiftCount(s, n)
	switch {
	case s.bits == 64:
		op := []ir.Opcode{ir.OpShiftLeftBy, ir.OpShiftRightArithmeticBy, ir.OpShiftRightBy}[kind]
		return f.words1(a, func(x int) int { return f.bin(op, 64, x, count) })
	case kind == 0 || kind == 2:
		// Shift the words, then clear the bits that crossed between lanes:
		// one lane's mask, shifted the same way, repeated in every lane.
		op := ir.OpShiftLeftBy
		if kind == 2 {
			op = ir.OpShiftRightBy
		}
		keep := f.and64(f.bin(op, 64, f.c64(s.laneMask()), count), f.c64(s.laneMask()))
		mask := f.bin(ir.OpMul, 64, keep, f.c64(s.splatBits(1)))
		return f.words1(a, func(x int) int { return f.and64(f.bin(op, 64, x, count), mask) })
	}
	if s.bits == 32 {
		// The high lane shifts in place; the low one as a sign-extended word.
		return f.words1(a, func(x int) int {
			high := f.and64(f.bin(ir.OpShiftRightArithmeticBy, 64, x, count), f.c64(0xffffffff00000000))
			low := f.bin(ir.OpShiftRightArithmeticBy, 64, f.sext(f.castU(x, 32), 32, 64), count)
			return f.or64(high, f.and64(low, f.c64(0xffffffff)))
		})
	}
	return f.lanewise1(s, a, true, func(x int) int {
		return f.bin(ir.OpShiftRightArithmeticBy, 32, x, f.castU(count, 32))
	})
}

// saturate clamps each signed lane of w, of shape s, to the range of a lane
// half as wide, signed or unsigned, leaving the result in its low half.
func (f *function) saturate(s shape, w int, signed bool) int {
	narrow := s.bits / 2
	sign := f.c64(s.splatBits(1 << (s.bits - 1)))
	// spreadOf turns each lane's top bit into a full lane.
	spreadOf := func(tops int) int { return f.bin(ir.OpMul, 64, f.shr64(tops, uint64(s.bits-1)), f.c64(s.laneMask())) }
	low := f.c64(s.splatBits(1<<narrow - 1))
	if !signed {
		// Negative lanes become 0, and lanes above the narrow maximum, all ones.
		negative := spreadOf(f.and64(w, sign))
		above := f.and64(w, f.c64(s.splatBits((1<<(s.bits-1)-1)&^(1<<narrow-1))))
		big := spreadOf(f.and64(f.bin(ir.OpAdd, 64, above, f.c64(s.splatBits((1<<(s.bits-1)-1)&^(1<<narrow-1)))), sign))
		return f.and64(f.and64(f.or64(w, big), low), f.xor64(negative, f.c64(^uint64(0))))
	}
	// Biased by half the narrow range, an in-range lane fits the narrow width.
	biased := f.swarAdd(s, w, f.c64(s.splatBits(1<<(narrow-1))))
	high := f.and64(biased, f.c64(s.splatBits(s.laneMask()&^(1<<narrow-1))))
	out := spreadOf(f.swarNonzero(s, high))
	// An out-of-range lane saturates by its sign: 0x80... below, 0x7f... above.
	negative := spreadOf(f.and64(w, sign))
	limit := f.xor64(f.c64(s.splatBits(1<<(narrow-1)-1)), f.and64(negative, low))
	inRange := f.and64(w, f.xor64(out, f.c64(^uint64(0))))
	return f.and64(f.or64(inRange, f.and64(limit, out)), low)
}

// compact gathers the low halves of the lanes of w, of shape s, into the low
// half of the result.
func (f *function) compact(s shape, w int) int {
	if s.bits == 16 {
		w = f.and64(f.or64(w, f.shr64(w, 8)), f.c64(0x0000ffff0000ffff))
	}
	return f.and64(f.or64(w, f.shr64(w, 16)), f.c64(0xffffffff))
}

// clamp limits a signed lane-type value to [lo, hi].
func (f *function) clamp(x int, lo, hi int64) int {
	l, h := f.constant(32, uint64(uint32(lo))), f.constant(32, uint64(uint32(hi)))
	x = f.sel(32, f.icmp(32, x, ir.BranchLess, l), l, x)
	return f.sel(32, f.icmp(32, x, ir.BranchGreater, h), h, x)
}

func (f *function) bin32(op ir.Opcode, a, b int) int { return f.bin(op, 32, a, b) }

// integerSIMD lowers the integer lane operations from 0x60 to 0xdf.
func (f *function) integerSIMD(sub int) bool {
	s := []shape{i8x16, i16x8, i32x4, i64x2}[(sub-0x60)/0x20]
	op := (sub - 0x60) % 0x20
	switch op {
	case 0x00: // abs
		a := f.popV()
		if s.bits == 64 {
			f.pushV(f.words1(a, func(x int) int {
				sign := f.shiftImm(ir.OpShiftRightArithmetic, 64, x, 63)
				return f.bin(ir.OpSub, 64, f.xor64(x, sign), sign)
			}))
			return true
		}
		f.pushV(f.lanewise1(s, a, true, func(x int) int {
			neg := f.bin32(ir.OpSub, f.constant(32, 0), x)
			return f.sel(32, f.icmp(32, x, ir.BranchLess, f.constant(32, 0)), neg, x)
		}))
	case 0x01: // neg
		a := f.popV()
		f.pushV(f.words1(a, func(x int) int { return f.swarSub(s, f.c64(0), x) }))
	case 0x02:
		if s.bits == 8 { // i8x16.popcnt
			a := f.popV()
			f.pushV(f.words1(a, func(x int) int {
				x = f.bin(ir.OpSub, 64, x, f.and64(f.shr64(x, 1), f.c64(0x5555555555555555)))
				x = f.bin(ir.OpAdd, 64, f.and64(x, f.c64(0x3333333333333333)), f.and64(f.shr64(x, 2), f.c64(0x3333333333333333)))
				return f.and64(f.bin(ir.OpAdd, 64, x, f.shr64(x, 4)), f.c64(0x0f0f0f0f0f0f0f0f))
			}))
			return true
		}
		if s.bits == 16 { // i16x8.q15mulr_sat_s
			b, a := f.popV(), f.popV()
			f.pushV(f.lanewise2(s, a, b, true, func(x, y int) int {
				p := f.bin32(ir.OpAdd, f.bin32(ir.OpMul, x, y), f.constant(32, 0x4000))
				return f.clamp(f.shiftImm(ir.OpShiftRightArithmetic, 32, p, 15), -0x8000, 0x7fff)
			}))
			return true
		}
		return false
	case 0x03: // all_true
		a := f.popV()
		tops := f.and64(f.swarNonzero(s, a.lo), f.swarNonzero(s, a.hi))
		all := s.splatBits(1 << (s.bits - 1))
		f.push(f.castU(f.icmp(64, tops, ir.BranchEqual, f.c64(all)), 32), wasm.I32)
	case 0x04: // bitmask
		a := f.popV()
		f.push(f.bitmask(s, a), wasm.I32)
	case 0x05, 0x06:
		if s.bits > 16 {
			return false
		}
		// i8x16.narrow_i16x8 and i16x8.narrow_i32x4, with signed then
		// unsigned saturation of signed lanes.
		b, a := f.popV(), f.popV()
		wide := shape{s.lanes / 2, s.bits * 2}
		half := func(w int) int { return f.compact(wide, f.saturate(wide, w, op == 0x05)) }
		join := func(x, y int) int { return f.or64(half(x), f.shl64(half(y), 32)) }
		f.pushV(vec{join(a.lo, a.hi), join(b.lo, b.hi)})
	case 0x07, 0x08, 0x09, 0x0a:
		if s.bits == 8 {
			return f.roundingSIMD(sub)
		}
		// extend_low_s, extend_high_s, extend_low_u, extend_high_u of the
		// half-width shape.
		a := f.popV()
		narrow := shape{s.lanes * 2, s.bits / 2}
		f.pushV(f.extend(narrow, a, op%2 == 0, op <= 0x08))
	case 0x0b, 0x0c, 0x0d: // shl, shr_s, shr_u
		n := f.popID()
		a := f.popV()
		f.pushV(f.shift(s, op-0x0b, a, n))
	case 0x0e: // add
		b, a := f.popV(), f.popV()
		f.pushV(f.words2(a, b, func(x, y int) int { return f.swarAdd(s, x, y) }))
	case 0x0f, 0x10, 0x12, 0x13: // add_sat_s, add_sat_u, sub_sat_s, sub_sat_u
		if s.bits > 16 {
			return false
		}
		b, a := f.popV(), f.popV()
		signed := op == 0x0f || op == 0x12
		arith := ir.OpAdd
		if op >= 0x12 {
			arith = ir.OpSub
		}
		lo, hi := int64(0), int64(s.laneMask())
		if signed {
			lo, hi = int64(-1)<<(s.bits-1), int64(1)<<(s.bits-1)-1
		}
		f.pushV(f.lanewise2(s, a, b, signed, func(x, y int) int { return f.clamp(f.bin32(arith, x, y), lo, hi) }))
	case 0x11: // sub
		b, a := f.popV(), f.popV()
		f.pushV(f.words2(a, b, func(x, y int) int { return f.swarSub(s, x, y) }))
	case 0x14:
		return f.roundingSIMD(sub)
	case 0x15:
		if s.bits == 8 {
			return f.roundingSIMD(sub)
		}
		b, a := f.popV(), f.popV()
		f.pushV(f.mul(s, a, b))
	case 0x16, 0x17, 0x18, 0x19: // min_s, min_u, max_s, max_u, or i64x2 comparisons
		if s.bits == 64 {
			return f.i64Compare(sub)
		}
		// min_s, min_u, max_s, max_u: pick by the lanes where a is below b.
		b, a := f.popV(), f.popV()
		signed := op == 0x16 || op == 0x18
		if s.bits == 32 {
			// Two lanes a word: the low lane picks a whole word by a 32-bit
			// comparison, and the high lane by a 64-bit one, which only the
			// low lanes decide when the high ones are equal.
			cond := []ir.BranchCondition{ir.BranchLess, ir.BranchBelow, ir.BranchGreater, ir.BranchAbove}[op-0x16]
			f.pushV(f.words2(a, b, func(x, y int) int {
				low := f.sel(64, f.icmp(32, f.castU(x, 32), cond, f.castU(y, 32)), x, y)
				high := f.sel(64, f.icmp(64, x, cond, y), x, y)
				return f.or64(f.and64(low, f.c64(0xffffffff)), f.and64(high, f.c64(0xffffffff00000000)))
			}))
			return true
		}
		f.pushV(f.words2(a, b, func(x, y int) int {
			less := f.and64(f.xor64(x, y), f.swarLess(s, x, y, signed))
			if op <= 0x17 {
				return f.xor64(y, less)
			}
			return f.xor64(x, less)
		}))
	case 0x1a:
		switch s.bits {
		case 8:
			return f.roundingSIMD(sub)
		case 32: // i32x4.dot_i16x8_s
			b, a := f.popV(), f.popV()
			xs, ys := f.lanes(a, i16x8, true), f.lanes(b, i16x8, true)
			out := make([]int, 4)
			for i := range out {
				out[i] = f.bin32(ir.OpAdd, f.bin32(ir.OpMul, xs[2*i], ys[2*i]), f.bin32(ir.OpMul, xs[2*i+1], ys[2*i+1]))
			}
			f.pushV(f.pack(i32x4, out))
		case 64:
			return f.i64Compare(sub)
		default:
			return false
		}
	case 0x1b:
		switch s.bits {
		case 8, 16: // avgr_u
			b, a := f.popV(), f.popV()
			f.pushV(f.lanewise2(s, a, b, false, func(x, y int) int {
				return f.shiftImm(ir.OpShiftRight, 32, f.bin32(ir.OpAdd, f.bin32(ir.OpAdd, x, y), f.constant(32, 1)), 1)
			}))
		case 64:
			return f.i64Compare(sub)
		default:
			return false
		}
	case 0x1c, 0x1d, 0x1e, 0x1f:
		if s.bits == 8 {
			return f.pairwiseSIMD(sub)
		}
		// extmul_low_s, extmul_high_s, extmul_low_u, extmul_high_u.
		b, a := f.popV(), f.popV()
		narrow := shape{s.lanes * 2, s.bits / 2}
		high, signed := op%2 == 1, op <= 0x1d
		xa, xb := f.extend(narrow, a, high, signed), f.extend(narrow, b, high, signed)
		f.pushV(f.mul(s, xa, xb))
	default:
		return false
	}
	return true
}

func (f *function) mul(s shape, a, b vec) vec {
	if _, ok := f.splatLane(a, s); ok {
		a, b = b, a
	}
	if c, ok := f.splatLane(b, s); ok && s.bits < 64 {
		// Lanes in slots twice their width take products that stay there.
		c = f.castU(c, 64)
		slot := s.splatBits(s.laneMask()) & (shape{s.lanes / 2, s.bits * 2}).splatBits(s.laneMask())
		products := func(w int) int { return f.and64(f.bin(ir.OpMul, 64, f.and64(w, f.c64(slot)), c), f.c64(slot)) }
		return f.words1(a, func(w int) int {
			return f.or64(products(w), f.shl64(products(f.shr64(w, uint64(s.bits))), uint64(s.bits)))
		})
	}
	switch s.bits {
	case 64:
		return f.words2(a, b, func(x, y int) int { return f.bin(ir.OpMul, 64, x, y) })
	case 32:
		return f.words2(a, b, func(x, y int) int {
			low := f.castU(f.castU(f.bin(ir.OpMul, 64, x, y), 32), 64)
			high := f.bin(ir.OpMul, 64, f.shr64(x, 32), f.shr64(y, 32))
			return f.or64(low, f.shl64(high, 32))
		})
	}
	// i16x8: multiply each 32-bit slot's low lane alone, so no product
	// reaches another lane, for the even lanes and then the odd ones.
	slots := func(x, y int) int {
		low := f.and64(f.bin(ir.OpMul, 64, f.and64(x, f.c64(0xffff)), f.and64(y, f.c64(0xffff))), f.c64(0xffff))
		high := f.bin(ir.OpMul, 64, f.and64(f.shr64(x, 32), f.c64(0xffff)), f.and64(f.shr64(y, 32), f.c64(0xffff)))
		return f.or64(low, f.shl64(f.and64(high, f.c64(0xffff)), 32))
	}
	return f.words2(a, b, func(x, y int) int {
		return f.or64(slots(x, y), f.shl64(slots(f.shr64(x, 16), f.shr64(y, 16)), 16))
	})
}

// bitmask gathers each lane's top bit.
func (f *function) bitmask(s shape, a vec) int {
	if s.bits == 8 {
		gather := func(w int) int {
			return f.shr64(f.bin(ir.OpMul, 64, f.and64(w, f.c64(0x8080808080808080)), f.c64(0x0002040810204081)), 56)
		}
		return f.castU(f.or64(gather(a.lo), f.shl64(gather(a.hi), 8)), 32)
	}
	acc := -1
	for i := range s.lanes {
		pos := uint64(i*int(s.bits) + int(s.bits) - 1)
		bit := f.and64(f.shr64(a.word(int(pos/64)), pos%64), f.c64(1))
		bit = f.shl64(bit, uint64(i))
		if acc < 0 {
			acc = bit
		} else {
			acc = f.or64(acc, bit)
		}
	}
	return f.castU(acc, 32)
}

// i64Compare lowers the i64x2 comparisons eq, ne, lt_s, gt_s, le_s and ge_s.
func (f *function) i64Compare(sub int) bool {
	if sub < 0xd6 || sub > 0xdb {
		return false
	}
	cond := []ir.BranchCondition{ir.BranchEqual, ir.BranchNotEqual, ir.BranchLess, ir.BranchGreater, ir.BranchLessEqual, ir.BranchGreaterEqual}[sub-0xd6]
	b, a := f.popV(), f.popV()
	f.pushV(f.words2(a, b, func(x, y int) int { return f.laneMaskOf(i64x2, f.castU(f.icmp(64, x, cond, y), 32)) }))
	return true
}

// roundingSIMD lowers the float rounding operations interleaved with the
// integer ones: f32x4 ceil, floor, trunc, nearest and f64x2 ceil, floor,
// trunc, nearest.
func (f *function) roundingSIMD(sub int) bool {
	op, ok := map[int]wasm.Opcode{
		0x67: 0x8d, 0x68: 0x8e, 0x69: 0x8f, 0x6a: 0x90,
		0x74: 0x9b, 0x75: 0x9c, 0x7a: 0x9d, 0x94: 0x9e,
	}[sub]
	if !ok {
		return false
	}
	ff, t := &format32, wasm.F32
	if op >= 0x99 {
		ff, t = &format64, wasm.F64
	}
	a := f.popV()
	f.pushV(f.floatLanes1(ff, a, func(x int) int { return f.scalarOp(op, t, x) }))
	return true
}

// pairwiseSIMD lowers extadd_pairwise.
func (f *function) pairwiseSIMD(sub int) bool {
	if sub < 0x7c || sub > 0x7f {
		return false
	}
	s := []shape{i8x16, i8x16, i16x8, i16x8}[sub-0x7c]
	signed := sub%2 == 0
	a := f.popV()
	xs := f.lanes(a, s, signed)
	wide := shape{s.lanes / 2, s.bits * 2}
	out := make([]int, wide.lanes)
	for i := range out {
		out[i] = f.bin32(ir.OpAdd, xs[2*i], xs[2*i+1])
	}
	f.pushV(f.pack(wide, out))
	return true
}

// floatSIMD lowers the f32x4 and f64x2 arithmetic from 0xe0 to 0xf7.
func (f *function) floatSIMD(sub int) bool {
	ff, t, base := &format32, wasm.F32, wasm.Opcode(0x8b)
	op := sub - 0xe0
	if sub >= 0xec {
		ff, t, base = &format64, wasm.F64, 0x99
		op = sub - 0xec
	}
	s := floatShape(ff)
	switch op {
	case 0: // abs
		a := f.popV()
		f.pushV(f.words1(a, func(x int) int { return f.and64(x, f.c64(^s.splatBits(ff.sign))) }))
	case 1: // neg
		a := f.popV()
		f.pushV(f.words1(a, func(x int) int { return f.xor64(x, f.c64(s.splatBits(ff.sign))) }))
	case 3: // sqrt
		a := f.popV()
		f.pushV(f.floatLanes1(ff, a, func(x int) int { return f.scalarOp(base+6, t, x) }))
	case 4, 5, 6, 7, 8, 9: // add, sub, mul, div, min, max
		b, a := f.popV(), f.popV()
		scalar := base + wasm.Opcode(op+3)
		f.pushV(f.floatLanes2(ff, a, b, func(x, y int) int { return f.scalarOp(scalar, t, x, y) }))
	case 10, 11: // pmin: b < a ? b : a; pmax: a < b ? b : a
		b, a := f.popV(), f.popV()
		f.pushV(f.floatLanes2(ff, a, b, func(x, y int) int {
			lt := f.fcmp(ff.bits, y, ir.FloatLess, x)
			if op == 11 {
				lt = f.fcmp(ff.bits, x, ir.FloatLess, y)
			}
			return f.sel(ff.bits, lt, y, x)
		}))
	default:
		return false
	}
	return true
}

// conversionSIMD lowers the conversions from 0xf8 to 0xff.
func (f *function) conversionSIMD(sub int) bool {
	a := f.popV()
	switch sub {
	case 0xf8, 0xf9: // i32x4.trunc_sat_f32x4_s and _u
		op := wasm.Opcode(0xfc00 + sub - 0xf8)
		f.pushV(f.lanewise1(i32x4, a, false, func(x int) int { return f.scalarOp(op, wasm.F32, x) }))
	case 0xfa, 0xfb: // f32x4.convert_i32x4_s and _u
		op := wasm.Opcode(0xb2 + sub - 0xfa)
		f.pushV(f.lanewise1(i32x4, a, false, func(x int) int { return f.scalarOp(op, wasm.I32, x) }))
	case 0xfc, 0xfd: // i32x4.trunc_sat_f64x2_s_zero and _u_zero
		op := wasm.Opcode(0xfc02 + sub - 0xfc)
		f.pushV(f.pack(i32x4, []int{f.scalarOp(op, wasm.F64, a.lo), f.scalarOp(op, wasm.F64, a.hi), f.constant(32, 0), f.constant(32, 0)}))
	case 0xfe, 0xff: // f64x2.convert_low_i32x4_s and _u
		op := wasm.Opcode(0xb7 + sub - 0xfe)
		xs := f.lanes(a, i32x4, false)
		f.pushV(vec{f.scalarOp(op, wasm.I32, xs[0]), f.scalarOp(op, wasm.I32, xs[1])})
	default:
		f.pushV(a)
		return false
	}
	return true
}
