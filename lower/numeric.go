package lower

import (
	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

var intConditions = [10]ir.BranchCondition{
	ir.BranchEqual, ir.BranchNotEqual, ir.BranchLess, ir.BranchBelow, ir.BranchGreater,
	ir.BranchAbove, ir.BranchLessEqual, ir.BranchBelowEqual, ir.BranchGreaterEqual, ir.BranchAboveEqual,
}

var floatConditions = [6]ir.FloatCondition{
	ir.FloatEqual, ir.FloatNotEqual, ir.FloatLess, ir.FloatGreater, ir.FloatLessEqual, ir.FloatGreaterEqual,
}

// numeric lowers one numeric instruction, reporting false if op is not one.
func (f *function) numeric(op wasm.Opcode) bool {
	switch {
	case op == 0x45:
		f.eqz(32)
	case op >= 0x46 && op <= 0x4f:
		f.intCompare(32, intConditions[op-0x46])
	case op == 0x50:
		f.eqz(64)
	case op >= 0x51 && op <= 0x5a:
		f.intCompare(64, intConditions[op-0x51])
	case op >= 0x5b && op <= 0x60:
		f.floatCompare(32, floatConditions[op-0x5b])
	case op >= 0x61 && op <= 0x66:
		f.floatCompare(64, floatConditions[op-0x61])
	case op >= 0x67 && op <= 0x78:
		f.integer(32, wasm.I32, int(op-0x67))
	case op >= 0x79 && op <= 0x8a:
		f.integer(64, wasm.I64, int(op-0x79))
	case op >= 0x8b && op <= 0x98:
		f.float(&format32, wasm.F32, int(op-0x8b))
	case op >= 0x99 && op <= 0xa6:
		f.float(&format64, wasm.F64, int(op-0x99))
	case op >= 0xa7 && op <= 0xc4:
		f.conversion(op)
	case op >= 0xfc00 && op <= 0xfc07:
		f.saturating(int(op - 0xfc00))
	default:
		return false
	}
	return true
}

func (f *function) eqz(bits uint8) {
	e := f.pop()
	if e.cmp != nil && bits == 32 {
		// i32.eqz of a comparison is the opposite comparison.
		f.stack = append(f.stack, val{t: wasm.I32, cmp: negate(e.cmp)})
		return
	}
	f.materialize(&e)
	f.stack = append(f.stack, val{t: wasm.I32, cmp: compareImm(e.id, bits, ir.BranchEqual, 0)})
}

func (f *function) intCompare(bits uint8, cond ir.BranchCondition) {
	b, a := f.popID(), f.popID()
	if c, ok := f.consts[b]; ok {
		f.stack = append(f.stack, val{t: wasm.I32, cmp: compareImm(a, bits, cond, c)})
		return
	}
	f.stack = append(f.stack, val{t: wasm.I32, cmp: &comparison{a: a, b: b, bits: bits, cond: cond}})
}

func (f *function) fcmp(bits uint8, a int, cond ir.FloatCondition, b int) int {
	return f.op(ir.Instruction{Op: ir.OpFCompare, Bits: bits, A: a, B: b, Imm: uint64(cond)})
}

func (f *function) floatCompare(bits uint8, cond ir.FloatCondition) {
	b, a := f.popID(), f.popID()
	// Pending, so a branch tests the compare itself, which nyanjit fuses.
	c := compareImm(f.fcmp(bits, a, cond, b), bits, ir.BranchNotEqual, 0)
	c.boolean = true
	f.stack = append(f.stack, val{t: wasm.I32, cmp: c})
}

func (f *function) bin(op ir.Opcode, bits uint8, a, b int) int {
	return f.op(ir.Instruction{Op: op, Bits: bits, A: a, B: b})
}

func (f *function) shiftImm(op ir.Opcode, bits uint8, a int, n uint64) int {
	return f.op(ir.Instruction{Op: op, Bits: bits, A: a, Imm: n})
}

func isZero(v int) *ir.PredicateExpr {
	return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: v}
}

func notZero(v int) *ir.PredicateExpr {
	return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchNotEqual, Value: v}
}

var integerBinary = map[int]ir.Opcode{
	3: ir.OpAdd, 4: ir.OpSub, 5: ir.OpMul, 10: ir.OpAnd, 11: ir.OpOr, 12: ir.OpXor,
}

// integer lowers the i32 or i64 arithmetic group: clz, ctz, popcnt, add, sub,
// mul, div_s, div_u, rem_s, rem_u, and, or, xor, shl, shr_s, shr_u, rotl, rotr.
func (f *function) integer(bits uint8, t wasm.ValType, n int) {
	switch n {
	case 0:
		f.push(f.op(ir.Instruction{Op: ir.OpLeadingZeros, Bits: bits, A: f.popID()}), t)
		return
	case 1:
		f.push(f.op(ir.Instruction{Op: ir.OpTrailingZeros, Bits: bits, A: f.popID()}), t)
		return
	case 2:
		f.push(f.popcount(bits, f.popID()), t)
		return
	}
	if top := len(f.stack); bits == 32 && (n == 10 || n == 11) && f.stack[top-2].cmp != nil && f.stack[top-1].cmp != nil {
		// Both sides are 0 or 1, so and/or of them is the logical one, and
		// a branch on it can test each side in turn.
		logic := map[int]ir.PredicateKind{10: ir.PredicateAnd, 11: ir.PredicateOr}[n]
		right, left := f.pop().cmp, f.pop().cmp
		f.stack = append(f.stack, val{t: t, cmp: &comparison{logic: logic, left: left, right: right}})
		return
	}
	b, a := f.popID(), f.popID()
	if n == 10 {
		// A mask that fits a sign-extending narrow load clears what the
		// extension set, so it can take the load as it was.
		for _, p := range [][2]int{{a, b}, {b, a}} {
			if l, ok := f.narrow[p[0]]; ok {
				if m, ok := f.consts[p[1]]; ok && m < 1<<l.bits {
					v := f.bin(ir.OpAnd, bits, f.castU(l.load, bits), p[1])
					f.noteOnes(v, m)
					f.push(v, t)
					return
				}
			}
		}
	}
	if n == 3 {
		if v, ok := f.shiftedSum(bits, a, b); ok {
			f.push(v, t)
			return
		}
	}
	if n == 10 {
		// A mask that keeps every bit the other side may have set changes
		// nothing.
		for _, p := range [][2]int{{a, b}, {b, a}} {
			if m, ok := f.consts[p[1]]; ok && f.mayBeOne(p[0], bits)&^m == 0 {
				f.push(p[0], t)
				return
			}
		}
		if v, ok := f.maskedShift(bits, a, b); ok {
			f.push(v, t)
			return
		}
	}
	if op, ok := integerBinary[n]; ok {
		v := f.bin(op, bits, a, b)
		f.noteLogic(n, bits, v, a, b)
		f.push(v, t)
		return
	}
	switch n {
	case 6, 7, 8, 9:
		f.division(bits, t, n, a, b)
	case 13, 14, 15, 16, 17:
		// A constant count is taken modulo the width, as Wasm defines.
		if c, ok := f.consts[b]; ok {
			count := c & (uint64(bits) - 1)
			if count == 0 {
				f.push(a, t)
				return
			}
			op := map[int]ir.Opcode{13: ir.OpShiftLeft, 14: ir.OpShiftRightArithmetic, 15: ir.OpShiftRight, 16: ir.OpRotateLeft, 17: ir.OpRotateRight}[n]
			v := f.shiftImm(op, bits, a, count)
			if n == 13 {
				f.noteShift(v, a, count, bits)
			}
			f.push(v, t)
			return
		}
		switch n {
		case 16:
			f.push(f.bin(ir.OpRotateLeftBy, bits, a, b), t)
		case 17:
			f.push(f.bin(ir.OpRotateRightBy, bits, a, b), t)
		default:
			op := map[int]ir.Opcode{13: ir.OpShiftLeftBy, 14: ir.OpShiftRightArithmeticBy, 15: ir.OpShiftRightBy}[n]
			f.push(f.bin(op, bits, a, f.bin(ir.OpAnd, bits, b, f.constant(bits, uint64(bits)-1))), t)
		}
	}
}

func (f *function) division(bits uint8, t wasm.ValType, n, a, b int) {
	allOnes := ^uint64(0) >> (64 - bits)
	divisor, constant := f.consts[b]
	divisor &= allOnes
	// A constant divisor needs no zero check unless it is 0, and signed
	// division overflows only when it is -1.
	zero := !constant || divisor == 0
	var overflow *ir.PredicateExpr
	if n == 6 && (!constant || divisor == allOnes) {
		minimum := uint64(1) << (bits - 1)
		overflow = &ir.PredicateExpr{
			Kind:  ir.PredicateAnd,
			Left:  &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: a, Other: f.constant(bits, minimum), WithValue: true},
			Right: &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: b, Other: f.constant(bits, allOnes), WithValue: true},
		}
	}
	switch {
	case zero && overflow != nil:
		// One branch for both; the cold path tells the traps apart.
		bad, cont := f.pb.NewBlock(), f.pb.NewBlock()
		f.pb.Branch(f.cur, &ir.PredicateExpr{Kind: ir.PredicateOr, Left: isZero(b), Right: overflow}, bad, nil, cont, nil)
		f.pb.Branch(bad, isZero(b), f.trapBlock(rt.TrapDivideByZero), nil, f.trapBlock(rt.TrapIntegerOverflow), nil)
		f.cur = cont
	case zero:
		f.trapIf(isZero(b), rt.TrapDivideByZero)
	case overflow != nil:
		f.trapIf(overflow, rt.TrapIntegerOverflow)
	}
	var op ir.Opcode
	semantics := ir.DivisionUnchecked
	switch n {
	case 6:
		op = ir.OpDivSigned
	case 7:
		op = ir.OpDiv
	case 8:
		// MIN % -1 is 0 in Wasm, which DivisionZero guarantees.
		op, semantics = ir.OpRemSigned, ir.DivisionZero
	case 9:
		op = ir.OpRem
	}
	f.push(f.op(ir.Instruction{Op: op, Bits: bits, A: a, B: b, Imm: uint64(semantics)}), t)
}

// popcount counts set bits; nyanjit uses the CPU's count where it has one.
func (f *function) popcount(bits uint8, x int) int {
	return f.op(ir.Instruction{Op: ir.OpOnesCount, Bits: bits, A: x})
}

type floatFormat struct {
	bits           uint8
	frac           uint64
	sign, fracMask uint64
	one, half      uint64
	expMask, bias  uint64
}

var (
	format32 = floatFormat{32, 23, 0x80000000, 0x7fffff, 0x3f800000, 0x3f000000, 0xff, 127}
	format64 = floatFormat{64, 52, 1 << 63, 1<<52 - 1, 0x3ff0000000000000, 0x3fe0000000000000, 0x7ff, 1023}
)

func (f *function) sel(bits uint8, cond, a, b int) int {
	return f.op(ir.Instruction{Op: ir.OpSelect, Bits: bits, A: cond, B: a, C: b})
}

func (f *function) icmp(bits uint8, a int, cond ir.BranchCondition, b int) int {
	return f.op(ir.Instruction{Op: ir.OpCompare, Bits: bits, A: a, B: b, Imm: uint64(cond)})
}

// float lowers abs, neg, ceil, floor, trunc, nearest, sqrt, add, sub, mul, div,
// min, max and copysign.
func (f *function) float(ff *floatFormat, t wasm.ValType, n int) {
	bits := ff.bits
	c := func(v uint64) int { return f.constant(bits, v) }
	if n <= 6 {
		x := f.popID()
		var r int
		switch n {
		case 0:
			r = f.bin(ir.OpAnd, bits, x, c(^ff.sign&(^uint64(0)>>(64-bits))))
		case 1:
			r = f.bin(ir.OpXor, bits, x, c(ff.sign))
		case 2:
			r = f.bin(ir.OpXor, bits, f.floor(ff, f.bin(ir.OpXor, bits, x, c(ff.sign))), c(ff.sign))
		case 3:
			r = f.floor(ff, x)
		case 4:
			r = f.quietNaN(ff, x, f.truncate(ff, x))
		case 5:
			r = f.quietNaN(ff, x, f.nearest(ff, x))
		case 6:
			r = f.op(ir.Instruction{Op: ir.OpFSqrt, Bits: bits, A: x})
		}
		f.push(r, t)
		return
	}
	y, x := f.popID(), f.popID()
	var r int
	switch n {
	case 7:
		r = f.bin(ir.OpFAdd, bits, x, y)
	case 8:
		r = f.bin(ir.OpFSub, bits, x, y)
	case 9:
		r = f.bin(ir.OpFMul, bits, x, y)
	case 10:
		r = f.bin(ir.OpFDiv, bits, x, y)
	case 11:
		// Equal operands may be zeros of different signs: OR prefers -0.
		r = f.minMax(ff, x, y, ir.FloatLess, ir.FloatGreater, ir.OpOr)
	case 12:
		r = f.minMax(ff, x, y, ir.FloatGreater, ir.FloatLess, ir.OpAnd)
	case 13:
		magnitude := f.bin(ir.OpAnd, bits, x, c(^ff.sign&(^uint64(0)>>(64-bits))))
		r = f.bin(ir.OpOr, bits, magnitude, f.bin(ir.OpAnd, bits, y, c(ff.sign)))
	}
	f.push(r, t)
}

func (f *function) minMax(ff *floatFormat, x, y int, first, second ir.FloatCondition, equal ir.Opcode) int {
	bits := ff.bits
	r := f.sel(bits, f.fcmp(bits, x, first, y), x, f.sel(bits, f.fcmp(bits, x, second, y), y, f.bin(equal, bits, x, y)))
	return f.sel(bits, f.fcmp(bits, x, ir.FloatUnordered, y), f.bin(ir.OpFAdd, bits, x, y), r)
}

// quietNaN returns r, except that a NaN x gives x+x: the integer sequences
// would otherwise pass a signalling NaN through, and Wasm wants it quieted.
func (f *function) quietNaN(ff *floatFormat, x, r int) int {
	bits := ff.bits
	return f.sel(bits, f.fcmp(bits, x, ir.FloatUnordered, x), f.bin(ir.OpFAdd, bits, x, x), r)
}

func (f *function) exponent(ff *floatFormat, x int) int {
	bits := ff.bits
	e := f.bin(ir.OpAnd, bits, f.shiftImm(ir.OpShiftRight, bits, x, ff.frac), f.constant(bits, ff.expMask))
	return f.bin(ir.OpSub, bits, e, f.constant(bits, ff.bias))
}

// truncate rounds toward zero on the representation. A negative exponent wraps
// to a shift count of at least the width, which the IR defines as producing 0.
func (f *function) truncate(ff *floatFormat, x int) int {
	bits := ff.bits
	c := func(v uint64) int { return f.constant(bits, v) }
	allOnes := ^uint64(0) >> (64 - bits)
	abs := f.bin(ir.OpAnd, bits, x, c(^ff.sign&allOnes))
	sign := f.bin(ir.OpAnd, bits, x, c(ff.sign))
	mask := f.bin(ir.OpXor, bits, f.bin(ir.OpShiftRightBy, bits, c(ff.fracMask), f.exponent(ff, x)), c(allOnes))
	return f.sel(bits, f.icmp(bits, abs, ir.BranchBelow, c(ff.one)), sign, f.bin(ir.OpAnd, bits, x, mask))
}

func (f *function) floor(ff *floatFormat, x int) int {
	bits := ff.bits
	c := func(v uint64) int { return f.constant(bits, v) }
	allOnes := ^uint64(0) >> (64 - bits)
	t := f.truncate(ff, x)
	absT := f.bin(ir.OpAnd, bits, t, c(^ff.sign&allOnes))
	absX := f.bin(ir.OpAnd, bits, x, c(^ff.sign&allOnes))
	negative := f.shiftImm(ir.OpShiftRight, bits, x, uint64(bits)-1)
	down := f.bin(ir.OpAnd, bits, negative, f.icmp(bits, absT, ir.BranchBelow, absX))
	// The subtraction also quiets a NaN.
	return f.bin(ir.OpFSub, bits, t, f.sel(bits, down, c(ff.one), c(0)))
}

func (f *function) nearest(ff *floatFormat, x int) int {
	bits := ff.bits
	c := func(v uint64) int { return f.constant(bits, v) }
	allOnes := ^uint64(0) >> (64 - bits)
	abs := f.bin(ir.OpAnd, bits, x, c(^ff.sign&allOnes))
	sign := f.bin(ir.OpAnd, bits, x, c(ff.sign))
	e := f.exponent(ff, x)
	odd := f.bin(ir.OpAnd, bits, f.bin(ir.OpShiftRightBy, bits, x, f.bin(ir.OpSub, bits, c(ff.frac), e)), c(1))
	half := f.bin(ir.OpShiftRightBy, bits, f.bin(ir.OpAdd, bits, c(1<<(ff.frac-1)-1), odd), e)
	mask := f.bin(ir.OpXor, bits, f.bin(ir.OpShiftRightBy, bits, c(ff.fracMask), e), c(allOnes))
	r := f.bin(ir.OpAnd, bits, f.bin(ir.OpAdd, bits, x, half), mask)
	small := f.sel(bits, f.icmp(bits, abs, ir.BranchAbove, c(ff.half)), f.bin(ir.OpOr, bits, sign, c(ff.one)), sign)
	return f.sel(bits, f.icmp(bits, abs, ir.BranchBelow, c(ff.one)), small, r)
}

// truncation describes a trapping float-to-integer conversion. Values must
// satisfy lo <(=) x < hi, with the bounds given as float bits.
type truncation struct {
	op        ir.Opcode
	from, to  uint8
	lo, hi    uint64
	inclusive bool
	t         wasm.ValType
}

var truncations = map[wasm.Opcode]truncation{
	0xa8: {ir.OpFToSigned, 32, 32, 0xcf000000, 0x4f000000, true, wasm.I32},
	0xa9: {ir.OpFToUnsigned, 32, 32, 0xbf800000, 0x4f800000, false, wasm.I32},
	0xaa: {ir.OpFToSigned, 64, 32, 0xc1e0000000200000, 0x41e0000000000000, false, wasm.I32},
	0xab: {ir.OpFToUnsigned, 64, 32, 0xbff0000000000000, 0x41f0000000000000, false, wasm.I32},
	0xae: {ir.OpFToSigned, 32, 64, 0xdf000000, 0x5f000000, true, wasm.I64},
	0xaf: {ir.OpFToUnsigned, 32, 64, 0xbf800000, 0x5f800000, false, wasm.I64},
	0xb0: {ir.OpFToSigned, 64, 64, 0xc3e0000000000000, 0x43e0000000000000, true, wasm.I64},
	0xb1: {ir.OpFToUnsigned, 64, 64, 0xbff0000000000000, 0x43f0000000000000, false, wasm.I64},
}

func (f *function) trapping(tr truncation) {
	x := f.popID()
	bits := tr.from
	f.trapIf(notZero(f.fcmp(bits, x, ir.FloatUnordered, x)), rt.TrapInvalidConversion)
	cond := ir.FloatGreater
	if tr.inclusive {
		cond = ir.FloatGreaterEqual
	}
	low := f.fcmp(bits, x, cond, f.constant(bits, tr.lo))
	high := f.fcmp(bits, x, ir.FloatLess, f.constant(bits, tr.hi))
	f.trapIf(isZero(f.bin(ir.OpAnd, bits, low, high)), rt.TrapIntegerOverflow)
	f.push(f.op(ir.Instruction{Op: tr.op, Bits: tr.to, A: x, Imm: uint64(ir.ConversionSaturate)}), tr.t)
}

func (f *function) unary(op ir.Opcode, bits uint8, t wasm.ValType) {
	f.push(f.op(ir.Instruction{Op: op, Bits: bits, A: f.popID()}), t)
}

func (f *function) conversion(op wasm.Opcode) {
	if tr, ok := truncations[op]; ok {
		f.trapping(tr)
		return
	}
	switch op {
	case 0xa7:
		x := f.popID()
		f.push(f.keepLow(x, f.castU(x, 32)), wasm.I32)
	case 0xac:
		x := f.popID()
		f.push(f.keepLow(x, f.sext(x, 32, 64)), wasm.I64)
	case 0xad:
		x := f.popID()
		f.push(f.keepLow(x, f.castU(x, 64)), wasm.I64)
	case 0xb2, 0xb4:
		f.unary(ir.OpFFromSigned, 32, wasm.F32)
	case 0xb3, 0xb5:
		f.unary(ir.OpFFromUnsigned, 32, wasm.F32)
	case 0xb6:
		f.unary(ir.OpFConvert, 32, wasm.F32)
	case 0xb7, 0xb9:
		f.unary(ir.OpFFromSigned, 64, wasm.F64)
	case 0xb8, 0xba:
		f.unary(ir.OpFFromUnsigned, 64, wasm.F64)
	case 0xbb:
		f.unary(ir.OpFConvert, 64, wasm.F64)
	case 0xbc:
		f.retype(wasm.I32)
	case 0xbd:
		f.retype(wasm.I64)
	case 0xbe:
		f.retype(wasm.F32)
	case 0xbf:
		f.retype(wasm.F64)
	case 0xc0:
		f.push(f.extendNarrow(f.popID(), 8, 32), wasm.I32)
	case 0xc1:
		f.push(f.extendNarrow(f.popID(), 16, 32), wasm.I32)
	case 0xc2:
		f.push(f.extendNarrow(f.popID(), 8, 64), wasm.I64)
	case 0xc3:
		f.push(f.extendNarrow(f.popID(), 16, 64), wasm.I64)
	case 0xc4:
		f.push(f.sext(f.popID(), 32, 64), wasm.I64)
	}
}

// keepLow notes that v, a wrap or extension of x, keeps the narrow load in
// x's low bits.
func (f *function) keepLow(x, v int) int {
	if n, ok := f.narrow[x]; ok {
		f.noteNarrow(v, n.load, n.bits, narrowLow)
	}
	return v
}

// extendNarrow sign-extends the low from bits of x to bits. When those bits
// are a narrow load of that size, the result is what the sign-extending load
// would have given.
func (f *function) extendNarrow(x int, from uint64, bits uint8) int {
	v := f.sext(x, from, bits)
	if n, ok := f.narrow[x]; ok && uint64(n.bits) == from {
		f.noteNarrow(v, n.load, n.bits, narrowSigned)
	}
	return v
}

// retype reinterprets the top value: scalars are untyped bit patterns.
func (f *function) retype(t wasm.ValType) {
	e := f.pop()
	f.materialize(&e)
	f.push(e.id, t)
}

func (f *function) saturating(sub int) {
	op := ir.OpFToSigned
	if sub&1 == 1 {
		op = ir.OpFToUnsigned
	}
	bits, t := uint8(32), wasm.I32
	if sub >= 4 {
		bits, t = 64, wasm.I64
	}
	f.push(f.op(ir.Instruction{Op: op, Bits: bits, A: f.popID(), Imm: uint64(ir.ConversionSaturate)}), t)
}

// maxAddShift is the largest shift count that shiftedSum folds into an add.
const maxAddShift = 4

// shiftLeft is a left shift of x by a constant count, made in block.
type shiftLeft struct {
	x     int
	count uint64
	bits  uint8
	block ir.Block
}

// shiftedSum lowers an add of a and b, where one is a left shift by a
// constant made in this block and the other is not a constant, with the shift
// right before the add: nyanjit folds a shift into the instruction right after
// it only, making one ADD with a shifted register. The shift is repeated there
// unless it already is, and the first copy is dead unless something else reads
// it.
//
// An add shifting by more than maxAddShift is left alone. On Cortex-X925 that
// ADD takes two cycles and, after a load, a cycle more than LSL and ADD.
// Doing the same for and, or and xor, which nyanjit folds as AND, ORR and EOR,
// cut SQLite's instructions by 1.5% but made it 0.9% slower.
func (f *function) shiftedSum(bits uint8, a, b int) (int, bool) {
	for _, p := range [][2]int{{a, b}, {b, a}} {
		s, ok := f.shifts[f.canonical(p[0])]
		if !ok || s.block != f.cur || s.bits != bits || s.count > maxAddShift {
			continue
		}
		if _, ok := f.consts[p[1]]; ok {
			continue
		}
		shifted := p[0]
		if f.last != shifted || f.canonical(shifted) != shifted {
			shifted = f.shiftImm(ir.OpShiftLeft, bits, s.x, s.count)
		}
		return f.bin(ir.OpAdd, bits, p[1], shifted), true
	}
	return 0, false
}

// noteLogic notes the bits that may be set in v, the and, or or xor (n) of a
// and b.
func (f *function) noteLogic(n int, bits uint8, v, a, b int) {
	switch n {
	case 10:
		f.noteOnes(v, f.mayBeOne(a, bits)&f.mayBeOne(b, bits))
	case 11, 12:
		f.noteOnes(v, f.mayBeOne(a, bits)|f.mayBeOne(b, bits))
	}
}

// maskedShift lowers a mask of a left shift by a constant, (x << k) & m, as
// (x & (m >> k)) << k, so that the shift can fold into the operation after it
// (nyanjit folds it into a following add, and, or or xor). The low k bits of the shift are clear either way.
func (f *function) maskedShift(bits uint8, a, b int) (int, bool) {
	for _, p := range [][2]int{{a, b}, {b, a}} {
		s, ok := f.shifts[f.canonical(p[0])]
		m, constant := f.consts[p[1]]
		if !ok || !constant || s.block != f.cur || s.bits != bits {
			continue
		}
		m &= widthMask(bits)
		inner := f.bin(ir.OpAnd, bits, s.x, f.constant(bits, m>>s.count))
		f.noteOnes(inner, m>>s.count)
		v := f.shiftImm(ir.OpShiftLeft, bits, inner, s.count)
		f.noteShift(v, inner, s.count, bits)
		return v, true
	}
	return 0, false
}

func (f *function) noteShift(v, x int, count uint64, bits uint8) {
	if f.shifts == nil {
		f.shifts = map[int]shiftLeft{}
	}
	f.shifts[v] = shiftLeft{x, count, bits, f.cur}
	f.noteOnes(v, f.mayBeOne(x, bits)<<count&widthMask(bits))
}

// noteOnes notes that v has no bits set outside ones.
func (f *function) noteOnes(v int, ones uint64) {
	if f.ones == nil {
		f.ones = map[int]uint64{}
	}
	f.ones[v] = ones
}

// mayBeOne returns the bits of v, a value of the given width, that may be
// set.
func (f *function) mayBeOne(v int, bits uint8) uint64 {
	if c, ok := f.consts[v]; ok {
		return c & widthMask(bits)
	}
	if ones, ok := f.ones[f.canonical(v)]; ok {
		return ones & widthMask(bits)
	}
	return widthMask(bits)
}

func widthMask(bits uint8) uint64 { return ^uint64(0) >> (64 - bits) }
