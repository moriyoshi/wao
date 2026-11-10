package lower

import (
	"sort"

	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// scan is what one pass over a body learns before code generation.
type scan struct {
	assigned [][]uint32 // local words assigned in each construct, by preorder number
	// growsIn says whether a construct calls or grows memory, either of
	// which can change the memory size.
	growsIn []bool
	// short marks the loops that run few enough instructions in all to
	// leave polling to the code around them.
	short   []bool
	calls   bool
	memory  bool
	globals bool
}

// shortLoopBudget bounds the Wasm instructions a loop that does not poll can
// run, about a millisecond at worst; the poll of the loop or call around it
// then comes that much later.
const shortLoopBudget = 1 << 20

// scanBody scans a body whose local i takes words first[i] to first[i+1].
func scanBody(body []byte, first []uint32) (*scan, error) {
	s := &scan{}
	ops := wasm.NewOpReader(body)
	var in wasm.Instr
	var open []int
	for !ops.Done() {
		if err := ops.Next(&in); err != nil {
			return nil, err
		}
		switch in.Op {
		case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
			open = append(open, len(s.assigned))
			s.assigned = append(s.assigned, nil)
			s.growsIn = append(s.growsIn, false)
		case wasm.OpEnd:
			if len(open) == 0 {
				break
			}
			n := open[len(open)-1]
			open = open[:len(open)-1]
			s.assigned[n] = compact(s.assigned[n])
			if len(open) != 0 {
				parent := open[len(open)-1]
				s.assigned[parent] = append(s.assigned[parent], s.assigned[n]...)
			}
		case wasm.OpLocalSet, wasm.OpLocalTee:
			if len(open) != 0 {
				top := open[len(open)-1]
				for w := first[in.Index]; w < first[in.Index+1]; w++ {
					if list := s.assigned[top]; len(list) == 0 || list[len(list)-1] != w {
						s.assigned[top] = append(list, w)
					}
				}
			}
		case wasm.OpCall, wasm.OpCallIndirect, wasm.OpReturnCall, wasm.OpReturnCallIndirect, wasm.OpMemoryGrow:
			s.calls = s.calls || in.Op != wasm.OpMemoryGrow
			for _, n := range open {
				s.growsIn[n] = true
			}
		case wasm.OpGlobalGet, wasm.OpGlobalSet:
			s.globals = true
		default:
			if in.Op >= 0x28 && in.Op <= 0x3e || isVectorAccess(in.Op) {
				s.memory = true
			}
		}
	}
	s.short = shortLoops(body, first, s.assigned)
	return s, nil
}

// scanOp is the part of an instruction a loop's bound depends on.
type scanOp struct {
	op    wasm.Opcode
	index uint32
	bits  uint64
}

// loopScan follows the innermost open loop. Only one without loops, calls or
// instructions of unbounded time inside can be short.
type loopScan struct {
	ord   int
	entry map[uint32]uint64 // the locals known to hold constants on entry
	n     int               // instructions inside
	backs int
	sets  map[uint32]int // how often each local is set inside
	bad   bool
}

// knownConst is a local known to hold value, set at nesting level level.
type knownConst struct {
	value uint64
	level int
}

// shortLoops marks the loops that run at most shortLoopBudget instructions,
// by preorder number. It follows which locals hold constants: a local set
// from a constant keeps it until a later set, the end of the construct it
// was set in, or the head of a loop that sets it.
func shortLoops(body []byte, first []uint32, assigned [][]uint32) []bool {
	short := make([]bool, len(assigned))
	sets := func(n int, local uint32) bool {
		list, w := assigned[n], first[local]
		k := sort.Search(len(list), func(k int) bool { return list[k] >= w })
		return k < len(list) && list[k] == w
	}
	ops := wasm.NewOpReader(body)
	var in wasm.Instr
	var open, loops []int
	var cur *loopScan
	known := map[uint32]knownConst{}
	drop := func(level int) {
		for l, k := range known {
			if k.level >= level {
				delete(known, l)
			}
		}
	}
	var recent []scanOp
	var prev scanOp
	ord := 0
	for !ops.Done() {
		if ops.Next(&in) != nil {
			return short
		}
		if cur != nil {
			cur.n++
			switch {
			case in.Op == wasm.OpLocalSet || in.Op == wasm.OpLocalTee:
				cur.sets[in.Index]++
			case in.Op == wasm.OpCall || in.Op == wasm.OpCallIndirect || in.Op == wasm.OpMemoryGrow,
				in.Op>>8 == 0xfc && in.Op&0xff >= 8, in.Op>>8 == 0xfe:
				// Calls, bulk memory and table operations and atomic waits
				// take unbounded time.
				cur.bad = true
			}
		}
		back := func(depth uint32) {
			if cur != nil && int(depth) < len(open) && open[len(open)-1-int(depth)] == cur.ord {
				cur.backs++
			}
		}
		switch in.Op {
		case wasm.OpBr, wasm.OpBrIf:
			back(in.Index)
		case wasm.OpBrTable:
			for _, d := range in.Labels {
				back(d)
			}
			back(in.Default)
		case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
			if in.Op == wasm.OpLoop {
				if cur != nil {
					cur.bad = true
				}
				cur = &loopScan{ord: ord, entry: map[uint32]uint64{}, sets: map[uint32]int{}}
				for l, k := range known {
					cur.entry[l] = k.value
					if sets(ord, l) {
						delete(known, l)
					}
				}
				loops = append(loops, ord)
			}
			open = append(open, ord)
			ord++
		case wasm.OpElse:
			drop(len(open))
		case wasm.OpEnd:
			if len(open) == 0 {
				break
			}
			n := open[len(open)-1]
			open = open[:len(open)-1]
			drop(len(open) + 1)
			if cur != nil && cur.ord == n {
				short[n] = shortLoop(cur, recent)
				loops = loops[:len(loops)-1]
				// An enclosing loop holds this one, so it is not short.
				cur = nil
				if len(loops) != 0 {
					cur = &loopScan{ord: loops[len(loops)-1], sets: map[uint32]int{}, bad: true}
				}
			}
		case wasm.OpLocalSet:
			if prev.op == wasm.OpI32Const {
				known[in.Index] = knownConst{uint64(uint32(prev.bits)), len(open)}
			} else {
				delete(known, in.Index)
			}
		case wasm.OpLocalTee:
			delete(known, in.Index)
		}
		prev = scanOp{in.Op, in.Index, in.Bits}
		if len(recent) == 7 {
			recent = append(recent[:0], recent[1:]...)
		}
		recent = append(recent, prev)
	}
	return short
}

// shortLoop says whether loop l, whose last instructions are tail, runs at
// most shortLoopBudget instructions. Its only back edge must end it, stepping
// a counter up by a constant and branching back while the counter is below a
// constant, or differs from one it reaches exactly from a constant start.
func shortLoop(l *loopScan, tail []scanOp) bool {
	if l.bad || l.backs != 1 || len(tail) < 7 {
		return false
	}
	t := tail[len(tail)-7:]
	i := t[0].index
	if t[0].op != wasm.OpLocalGet || t[1].op != wasm.OpI32Const || t[2].op != 0x6a ||
		t[3].op != wasm.OpLocalTee || t[3].index != i || t[4].op != wasm.OpI32Const || t[6].op != wasm.OpBrIf || t[6].index != 0 {
		return false
	}
	step, limit := uint64(uint32(t[1].bits)), uint64(uint32(t[4].bits))
	if l.sets[i] != 1 || step == 0 || step >= 1<<31 {
		return false
	}
	start, known := l.entry[i]
	var trips uint64
	switch t[5].op {
	case 0x47: // i32.ne
		d := (limit - start) & 0xffffffff
		if !known || d == 0 || d%step != 0 {
			return false
		}
		trips = d / step
	case 0x49: // i32.lt_u: from any start, at most one wrap before counting up
		if limit+step > 1<<32 {
			return false
		}
		trips = limit/step + 2
	case 0x48: // i32.lt_s
		s, n := int64(int32(start)), int64(int32(limit))
		if !known || s >= n || n+int64(step) > 1<<31-1 {
			return false
		}
		trips = uint64(n-s)/step + 1
	default:
		return false
	}
	return trips <= shortLoopBudget/uint64(l.n)
}

func compact(list []uint32) []uint32 {
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	out := list[:0]
	for i, v := range list {
		if i == 0 || v != list[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// comparison is an integer comparison not yet turned into a value, so a branch
// can consume it directly. With immediate set it compares a with imm (the
// operand's zero-extended bits) instead of with b, which lets nyanjit fold the
// constant into the compare, or fuse a float compare into the branch: boolean
// marks an a that is already 0 or 1, such as an OpFCompare result. A logic of
// PredicateAnd, PredicateOr or PredicateNot combines left and right instead,
// so `a < b || c < d` branches without computing either side as a value.
type comparison struct {
	a, b        int
	bits        uint8
	cond        ir.BranchCondition
	immediate   bool
	imm         uint64
	boolean     bool
	logic       ir.PredicateKind
	left, right *comparison
}

// compareImm returns a pending comparison of a with the constant imm.
func compareImm(a int, bits uint8, cond ir.BranchCondition, imm uint64) *comparison {
	return &comparison{a: a, bits: bits, cond: cond, immediate: true, imm: imm}
}

// val is an operand-stack entry. A pending comparison has cmp set and no id.
type val struct {
	id  int
	t   wasm.ValType
	cmp *comparison
	// vn is the native vector a v128 word was pushed as, part says which
	// word, and id is -1 until the word is extracted.
	vn   *nvec
	part int
}

type frame struct {
	op      wasm.Opcode
	target  ir.Block
	used    bool // the join has an incoming edge
	merged  []uint32
	label   []wasm.ValType
	results []wasm.ValType
	height  int
	// short marks a loop whose back edge does not poll.
	short bool

	// For if: the alternative block and the state to restart it from, which
	// covers every local the construct assigns, whether or not it is merged.
	alternative ir.Block
	assigned    []uint32
	savedLocals []int
	savedParams []val
	// entry holds the facts at the construct's start, which also hold at its
	// end; alt holds those the else branch starts with.
	entry, alt *facts
}

// facts are what the code on the current path has established. Each value
// they name dominates the current position, which holds as long as facts
// established at a point are used only in code that point dominates: the
// continuation of a check or a branch, and the arms of an if. Bounds facts
// stay true for the rest of the path, since memory never shrinks.
type facts struct {
	// memSize is the memory size loaded on this path since the last call or
	// memory.grow, or -1.
	memSize int
	// checked gives, for an i32 address value, the largest access end
	// (offset plus size) proven in bounds.
	checked map[int]uint64
	// wide gives an i32 value's zero extension to 64 bits.
	wide map[int]int
	// gets gives, for a Var local, the value it holds on this path: the
	// last one written, or the first read since.
	gets map[uint32]int
	// same maps a read's value to that first read's.
	same map[int]int
}

func newFacts() *facts {
	return &facts{memSize: -1, checked: map[int]uint64{}, wide: map[int]int{}, gets: map[uint32]int{}, same: map[int]int{}}
}

// at returns a copy for another position: the arm of an if, or, with join,
// a join. Values read from locals do not carry over a join, since a path into
// it may have set them. grows drops the memory size, which a construct that
// calls or grows memory may have changed.
func (x *facts) at(join, grows bool) *facts {
	y := &facts{memSize: x.memSize, checked: make(map[int]uint64, len(x.checked)), wide: make(map[int]int, len(x.wide)), gets: map[uint32]int{}, same: make(map[int]int, len(x.same))}
	for k, v := range x.checked {
		y.checked[k] = v
	}
	for k, v := range x.wide {
		y.wide[k] = v
	}
	for k, v := range x.same {
		y.same[k] = v
	}
	// A join may follow a set on one of its paths, so reads after it are new;
	// an if's arms start where the reads before the if left them.
	if !join {
		for k, v := range x.gets {
			y.gets[k] = v
		}
	}
	if grows {
		y.memSize = -1
	}
	return y
}

type function struct {
	c       *compiler
	pb      *ir.ProgramBuilder
	cur     ir.Block
	open    bool
	dead    int
	ctx     int
	memBase int
	// narrow gives, for values whose low bits are a narrow load, that load,
	// which compares and masks can use instead of the extended value.
	narrow map[int]narrowLoad
	// shifts gives the operand and count of each left shift by a constant,
	// and ones the bits that may be set in values known to have some clear
	// (see shiftedSum and maskedShift).
	shifts map[int]shiftLeft
	ones   map[int]uint64
	// addresses holds memBase plus each index already added in block
	// addressBlock, so nearby accesses through one index share the sum.
	// nyanjit does not merge them, and each read of a Var is a new value.
	// Sharing stops at the block's end, since values live across blocks cost
	// more, and after addressReach operations, since a long-lived sum spills
	// where many are live: a loop storing 16 byte lanes back to the addresses
	// it loaded them from spilled 13 of them and ran 9% slower.
	addresses    map[int]addressUse
	addressBlock ir.Block
	// last is the latest operation appended.
	last    int
	globals int
	sig     *wasm.FuncType
	scan    *scan
	// live gives the locals live at each construct's join.
	live    []bitset
	nextOrd int
	def     int
	brTable int // br_table instructions seen so far

	// inMemory holds the locals kept in a stack area addressed from
	// localArea instead of as SSA values; nil when there are none.
	inMemory  bitset
	localArea int
	// vars makes the locals not in memory nyanjit Vars, which the compiler
	// promotes to registers itself; otherwise they are SSA values that wao
	// merges at joins. varOf gives each such local's Var.
	vars  bool
	varOf []int
	// vectorVars marks the v128 locals held in one vector Var, by first word.
	vectorVars map[uint32]bool

	// guarded checks memory accesses without a branch each. A straight run
	// of accesses and pure operations ANDs every check into ok, and each
	// access goes to scratch once one has failed, so the run's stores land
	// exactly up to the faulting one. The run ends with one branch that
	// traps if ok is 0; ok is -1 outside a run.
	guarded bool
	// ssaFrom is the first local word kept as an SSA value in Vars mode, or
	// -1: the locals of inlined callees.
	ssaFrom int
	// tableDef is the function's key in compiler.bigTables.
	tableDef int
	ok       int
	scratch  int

	facts *facts
	// lanesOf holds vectors' lanes (see lanes), and splats the v128 locals
	// that only hold splats, by local index.
	lanesOf map[laneKey]knownLanes
	splats  map[uint32]shape
	// nativeOf caches the native vector built from a pair of words, and
	// wordConsts the values of the v128 constants' words.
	nativeOf   map[[2]int]nativeWords
	wordConsts map[int]uint64
	// consts gives the value of each integer constant.
	consts map[int]uint64

	// types and locals are by word: local i takes words first[i] up to
	// first[i+1]. Everything else indexed by local is by word too.
	first  []uint32
	types  []wasm.ValType
	locals []int
	stack  []val
	ctrls  []frame
	traps  map[uintptr]ir.Block
	zero   map[uint8]int
	err    error
}

// function lowers defined function def, with the locals in inMemory, which
// may be nil, kept in stack memory.
func (c *compiler) function(def int, inMemory bitset, guarded, plain bool) (*ir.SealedProgram, error) {
	m := c.m
	if plain {
		m = c.plain
	}
	code := &m.Code[def]
	sig := &c.types[m.Funcs[def]]
	total := uint64(len(sig.Params))
	for _, d := range code.Locals {
		total += uint64(d.Count) * uint64(wordCount(d.Type))
	}
	if total > maxLocals {
		return nil, &UnsupportedError{Feature: "more than 2^20 locals"}
	}
	first := localLayout(m.Types[m.Funcs[def]].Params, code.Locals)
	s, err := scanBody(code.Body, first)
	if err != nil {
		return nil, err
	}
	live, err := liveAtJoins(code.Body, first)
	if err != nil {
		return nil, err
	}
	params := m.Types[m.Funcs[def]].Params
	splats, err := splatLocals(code.Body, len(params), func(i uint32) wasm.ValType {
		if int(i) < len(params) {
			return params[i]
		}
		return localType(code.Locals, i-uint32(len(params)))
	})
	if err != nil {
		return nil, err
	}
	pb := ir.NewProgramBuilder()
	f := &function{live: live,
		c: c, pb: pb, cur: pb.Entry(), open: true, sig: sig, scan: s, def: def, first: first,
		traps: map[uintptr]ir.Block{}, zero: map[uint8]int{}, inMemory: inMemory, vars: !c.opt.ssaLocals,
		guarded: guarded, ok: -1, ssaFrom: -1, facts: newFacts(), consts: map[int]uint64{}, lanesOf: map[laneKey]knownLanes{}, splats: splats, nativeOf: map[[2]int]nativeWords{}, wordConsts: map[int]uint64{},
	}
	if c.inlined(def) && !plain {
		f.ssaFrom = int(first[c.inlinedFrom[def]])
	}
	f.tableDef = c.tableKey(def, plain)
	if inMemory != nil && total*8 > maxLocalAreaBytes {
		return nil, &UnsupportedError{Feature: "too many locals for a stack frame"}
	}
	f.entry(code, int(total))
	ops := wasm.NewOpReader(code.Body)
	var in wasm.Instr
	for !ops.Done() && f.err == nil {
		if err := ops.Next(&in); err != nil {
			return nil, err
		}
		if !f.open {
			f.deadInstr(&in)
			continue
		}
		f.instr(&in)
	}
	if f.err != nil {
		return nil, f.err
	}
	sealed, err := pb.Seal()
	if err != nil {
		return nil, err
	}
	areaBytes := 8
	if inMemory != nil {
		areaBytes = max(8, int(total)*8)
	}
	return patchStackAddress(sealed, areaBytes)
}

func (f *function) op(in ir.Instruction) int {
	f.last = f.pb.Append(f.cur, in)
	return f.last
}

func (f *function) constant(bits uint8, v uint64) int {
	return f.op(ir.Instruction{Op: ir.OpConst, Bits: bits, Imm: v})
}

func (f *function) add64(a int, off uint64) int {
	if off == 0 {
		return a
	}
	return f.op(ir.Instruction{Op: ir.OpAdd, Bits: 64, A: a, B: f.constant(64, off)})
}

func (f *function) load64(address int) int {
	return f.op(ir.Instruction{Op: ir.OpLoad64, Bits: 64, A: address})
}

func (f *function) ctxField(off uintptr) int { return f.load64(f.add64(f.ctx, uint64(off))) }

func (f *function) castU(a int, bits uint8) int {
	return f.op(ir.Instruction{Op: ir.OpCastUnsigned, Bits: bits, A: a})
}

func (f *function) sext(a int, from uint64, bits uint8) int {
	return f.op(ir.Instruction{Op: ir.OpSignExtend, Bits: bits, A: a, Imm: from})
}

func (f *function) stackAddress() int {
	return f.op(ir.Instruction{Op: ir.OpConst, Bits: 64, Symbol: stackSymbol})
}

func (f *function) memoryLocal(i uint32) bool { return f.inMemory != nil && f.inMemory.has(i) }

// isVar reports whether local word i is a nyanjit Var.
func (f *function) isVar(i uint32) bool {
	return f.vars && !f.memoryLocal(i) && (f.ssaFrom < 0 || i < uint32(f.ssaFrom))
}

func (f *function) getLocal(i uint32) int {
	if f.isVar(i) {
		w := width(f.types[i])
		v := f.op(ir.Instruction{Op: ir.OpGet, Variable: f.varOf[i], Bits: w, Type: ir.Scalar(w)})
		if first, ok := f.facts.gets[i]; ok {
			f.facts.same[v] = first
		} else {
			f.facts.gets[i] = v
		}
		return v
	}
	if f.memoryLocal(i) {
		return f.loadValue(f.add64(f.localArea, uint64(i)*8), f.types[i])
	}
	return f.locals[i]
}

func (f *function) setLocal(i uint32, v int) {
	if f.isVar(i) {
		// Reads until the next set equal the value written.
		f.facts.gets[i] = f.canonical(v)
		w := width(f.types[i])
		f.op(ir.Instruction{Op: ir.OpSet, Variable: f.varOf[i], A: v, Bits: w, Type: ir.Scalar(w)})
		return
	}
	if f.memoryLocal(i) {
		f.storeValue(f.add64(f.localArea, uint64(i)*8), v, f.types[i])
		return
	}
	f.locals[i] = v
}

func (f *function) entry(code *wasm.Code, total int) {
	pb := f.pb
	entry := pb.Entry()
	f.ctx = pb.Param(entry, ir.Scalar(64))
	f.types = make([]wasm.ValType, 0, total)
	f.locals = make([]int, 0, total)
	regs := min(len(f.sig.Params), f.c.regArgs)
	for _, t := range f.sig.Params[:regs] {
		f.locals = append(f.locals, pb.Param(entry, scalar(t)))
		f.types = append(f.types, t)
	}
	if len(f.sig.Params) > regs {
		slots := f.ctxField(rt.OffSlots)
		for i, t := range f.sig.Params[regs:] {
			f.locals = append(f.locals, f.loadValue(f.add64(slots, uint64(i)*8), t))
			f.types = append(f.types, t)
		}
	}
	for _, d := range code.Locals {
		for n := uint32(0); n < d.Count*uint32(wordCount(d.Type)); n++ {
			f.locals = append(f.locals, f.zeroOf(width(d.Type)))
			f.types = append(f.types, d.Type)
		}
	}
	if f.vars {
		f.varOf = make([]int, len(f.locals))
		f.vectorVars = map[uint32]bool{}
		for l := 0; l+1 < len(f.first); l++ {
			w := f.first[l]
			if f.first[l+1]-w == 2 && f.types[w] == wasm.V128 && f.isVar(w) && f.isVar(w+1) {
				f.vectorVars[w] = true
				f.varOf[w] = pb.Var(entry, v64x2, f.fromWords(f.locals[w], f.locals[w+1]))
			}
		}
		for i, v := range f.locals {
			if f.isVar(uint32(i)) && !f.vectorVars[uint32(i)] && !(i > 0 && f.vectorVars[uint32(i-1)]) {
				f.varOf[i] = pb.Var(entry, ir.Scalar(width(f.types[i])), v)
			}
		}
	}
	if f.inMemory != nil {
		// The area is zeroed on entry, which initializes the declared locals.
		f.localArea = f.stackAddress()
		for i := range f.sig.Params {
			if f.memoryLocal(uint32(i)) {
				f.storeValue(f.add64(f.localArea, uint64(i)*8), f.locals[i], f.types[i])
			}
		}
	}
	if f.scan.memory {
		f.memBase = f.ctxField(rt.OffMemBase)
		if f.guarded {
			f.scratch = f.ctxField(rt.OffScratch)
		}
	}
	if f.scan.globals && len(f.c.globals) > rt.MaxInlineGlobals {
		f.globals = f.ctxField(rt.OffGlobals)
	}
	// Running out of stack needs no check here: the guard region below the
	// guest stack is larger than any frame, and every frame stores at its
	// lowest address first, so a frame that would pass the region faults in it
	// (see rt's fault handler).
	if f.c.polls && f.scan.calls && f.c.recursive[f.def] {
		// Leaf functions run for bounded time unless they loop, and loops poll
		// on their own. Of the others, only those that can recurse can run
		// unboundedly without a loop.
		f.poll()
	}
	join := f.newJoin(nil, f.sig.Results)
	f.ctrls = append(f.ctrls, frame{op: wasm.OpBlock, target: join, label: f.sig.Results, results: f.sig.Results})
}

// localType returns the type of declared local i.
func localType(locals []wasm.LocalDecl, i uint32) wasm.ValType {
	for _, d := range locals {
		if i < d.Count {
			return d.Type
		}
		i -= d.Count
	}
	return 0
}

// localLayout returns each local's first word, and the word count last.
func localLayout(params []wasm.ValType, locals []wasm.LocalDecl) []uint32 {
	first := make([]uint32, 0, len(params)+1)
	next := uint32(0)
	add := func(t wasm.ValType) {
		first = append(first, next)
		next += uint32(wordCount(t))
	}
	for _, t := range params {
		add(t)
	}
	for _, d := range locals {
		for n := uint32(0); n < d.Count; n++ {
			add(d.Type)
		}
	}
	return append(first, next)
}

func expandLocals(code *wasm.Code) []wasm.ValType {
	var types []wasm.ValType
	for _, d := range code.Locals {
		for n := uint32(0); n < d.Count; n++ {
			types = append(types, d.Type)
		}
	}
	return types
}

func (f *function) zeroOf(bits uint8) int {
	if id, ok := f.zero[bits]; ok {
		return id
	}
	id := f.pb.Append(f.pb.Entry(), ir.Instruction{Op: ir.OpConst, Bits: bits})
	f.zero[bits] = id
	return id
}

func (f *function) loadValue(address int, t wasm.ValType) int {
	if width(t) == 32 {
		return f.op(ir.Instruction{Op: ir.OpLoad32, Bits: 32, A: address})
	}
	return f.load64(address)
}

func (f *function) storeValue(address, v int, t wasm.ValType) {
	if width(t) == 32 {
		f.op(ir.Instruction{Op: ir.OpStore32, Bits: 32, A: address, B: v})
		return
	}
	f.op(ir.Instruction{Op: ir.OpStore64, A: address, B: v})
}

func (f *function) newJoin(merged []uint32, label []wasm.ValType) ir.Block {
	types := make([]ir.Type, 0, len(merged)+len(label))
	for _, l := range merged {
		types = append(types, scalar(f.types[l]))
	}
	for _, t := range label {
		types = append(types, scalar(t))
	}
	return f.pb.NewBlock(types...)
}

// exitCall emits a call of the exit stub in block b.
func (f *function) exitCall(b ir.Block, code uintptr, a0 int) int {
	saved := f.cur
	f.cur = b
	defer func() { f.cur = saved }()
	zero := f.constant(64, 0)
	return f.exit3(code, a0, zero, zero)
}

// exit3 emits a call of the exit stub with three arguments in the current block.
func (f *function) exit3(code uintptr, a0, a1, a2 int) int {
	stub := f.ctxField(rt.OffExitFn)
	return f.op(ir.Instruction{Op: ir.OpCallC, Args: []int{stub, f.ctx, f.constant(64, uint64(code)), a0, a1, a2}})
}

func (f *function) trapBlock(code uintptr) ir.Block {
	if b, ok := f.traps[code]; ok {
		return b
	}
	b := f.pb.NewBlock()
	f.traps[code] = b
	saved := f.cur
	f.cur = b
	f.exitCall(b, rt.ExitTrap, f.constant(64, uint64(code)))
	f.pb.Return(b, f.constant(64, 0))
	f.cur = saved
	return b
}

func (f *function) trapIf(p *ir.PredicateExpr, code uintptr) {
	cont := f.pb.NewBlock()
	f.pb.Branch(f.cur, p, f.trapBlock(code), nil, cont, nil)
	f.cur = cont
}

// poll yields when the Go scheduler asks. The goroutine is fixed for an
// activation: one goroutine runs a store's guest code until it returns.
func (f *function) poll() {
	guard := f.load64(f.add64(f.ctxField(rt.OffG), rt.GStackGuardOffset))
	preempt := f.constant(64, uint64(rt.StackPreempt))
	slow, cont := f.pb.NewBlock(), f.pb.NewBlock()
	f.pb.Branch(f.cur, &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: guard, Other: preempt, WithValue: true}, slow, nil, cont, nil)
	f.cur = slow
	f.exitCall(slow, rt.ExitYield, f.constant(64, 0))
	f.pb.Jump(slow, cont)
	f.cur = cont
}

func (f *function) push(id int, t wasm.ValType) { f.stack = append(f.stack, val{id: id, t: t}) }

func (f *function) materialize(e *val) {
	if e.vn != nil && e.id < 0 {
		e.id = f.vecWord(e.vn, e.part)
	}
	if e.cmp == nil {
		return
	}
	e.id, e.cmp = f.compareValue(e.cmp), nil
}

// compareValue computes c as an i32 0 or 1.
func (f *function) compareValue(c *comparison) int {
	switch c.logic {
	case ir.PredicateAnd:
		return f.bin(ir.OpAnd, 32, f.compareValue(c.left), f.compareValue(c.right))
	case ir.PredicateOr:
		return f.bin(ir.OpOr, 32, f.compareValue(c.left), f.compareValue(c.right))
	case ir.PredicateNot:
		return f.op(ir.Instruction{Op: ir.OpCompare, Bits: 32, A: f.compareValue(c.left), B: f.constant(32, 0), Imm: uint64(ir.BranchEqual)})
	}
	var id int
	switch {
	case c.boolean && c.immediate && c.imm == 0 && c.cond == ir.BranchNotEqual:
		id = c.a
	case c.immediate:
		id = f.op(ir.Instruction{Op: ir.OpCompare, Bits: c.bits, A: c.a, B: f.constant(c.bits, c.imm), Imm: uint64(c.cond)})
	default:
		id = f.op(ir.Instruction{Op: ir.OpCompare, Bits: c.bits, A: c.a, B: c.b, Imm: uint64(c.cond)})
	}
	if c.bits == 64 {
		id = f.castU(id, 32)
	}
	return id
}

// negate returns the comparison that is true when c is false.
func negate(c *comparison) *comparison {
	switch c.logic {
	case ir.PredicateCompare:
		// Conditions come in pairs differing in the low bit.
		inverse := *c
		inverse.cond ^= 1
		return &inverse
	case ir.PredicateNot:
		return c.left
	}
	return &comparison{logic: ir.PredicateNot, left: c}
}

func (f *function) pop() val {
	e := f.stack[len(f.stack)-1]
	f.stack = f.stack[:len(f.stack)-1]
	return e
}

// popWords pops the top n words, materialized, in stack order.
func (f *function) popWords(n int) []val {
	words := append([]val(nil), f.stack[len(f.stack)-n:]...)
	f.stack = f.stack[:len(f.stack)-n]
	for i := range words {
		f.materialize(&words[i])
	}
	return words
}

func (f *function) popID() int {
	e := f.pop()
	f.materialize(&e)
	return e.id
}

func signedCondition(c ir.BranchCondition) bool {
	switch c {
	case ir.BranchLess, ir.BranchGreaterEqual, ir.BranchLessEqual, ir.BranchGreater:
		return true
	}
	return false
}

// predicate turns the popped i32 condition into a branch predicate.
func (f *function) predicate(e val) *ir.PredicateExpr {
	if e.cmp == nil {
		return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchNotEqual, Value: e.id}
	}
	return f.predicateOf(e.cmp)
}

func (f *function) predicateOf(c *comparison) *ir.PredicateExpr {
	switch c.logic {
	case ir.PredicateAnd, ir.PredicateOr:
		return &ir.PredicateExpr{Kind: c.logic, Left: f.predicateOf(c.left), Right: f.predicateOf(c.right)}
	case ir.PredicateNot:
		return &ir.PredicateExpr{Kind: ir.PredicateNot, Left: f.predicateOf(c.left)}
	}
	a, b := c.a, c.b
	if n, ok := f.narrow[a]; ok && n.kind == narrowSigned && c.immediate && c.imm == 0 && (c.cond == ir.BranchLess || c.cond == ir.BranchGreaterEqual) {
		// The sign of a sign-extending narrow load is the loaded value's top
		// bit, which an unsigned compare of the value tests without extending
		// it.
		cond := ir.BranchAboveEqual
		if c.cond == ir.BranchGreaterEqual {
			cond = ir.BranchBelow
		}
		return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: cond, Value: f.castU(n.load, 64), Immediate: 1 << (n.bits - 1)}
	}
	// Predicates compare the zero-extended register image.
	signed := c.bits == 32 && signedCondition(c.cond)
	if signed {
		a = f.sext(a, 32, 64)
	}
	if c.immediate {
		imm := int64(c.imm)
		if signed {
			imm = int64(int32(c.imm))
		}
		return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: c.cond, Value: a, Immediate: imm}
	}
	if signed {
		b = f.sext(b, 32, 64)
	}
	return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: c.cond, Value: a, Other: b, WithValue: true}
}

// branchArgs returns the merged locals and label values a branch to fr carries.
func (f *function) branchArgs(fr *frame) []int {
	args := make([]int, 0, len(fr.merged)+len(fr.label))
	for _, l := range fr.merged {
		args = append(args, f.locals[l])
	}
	for i := len(f.stack) - len(fr.label); i < len(f.stack); i++ {
		f.materialize(&f.stack[i])
		args = append(args, f.stack[i].id)
	}
	return args
}

func (f *function) frameAt(depth uint32) *frame { return &f.ctrls[len(f.ctrls)-1-int(depth)] }

func (f *function) deadInstr(in *wasm.Instr) {
	switch in.Op {
	case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
		f.dead++
		f.nextOrd++
	case wasm.OpBrTable:
		f.brTable++
	case wasm.OpElse:
		if f.dead == 0 {
			f.elseInstr()
		}
	case wasm.OpEnd:
		if f.dead > 0 {
			f.dead--
		} else {
			f.endInstr()
		}
	}
}

func (f *function) blockTypes(block int64) (params, results []wasm.ValType, err error) {
	if block >= 0 {
		t := &f.c.types[block]
		return t.Params, t.Results, nil
	}
	if block == wasm.BlockEmpty {
		return nil, nil, nil
	}
	return nil, words([]wasm.ValType{wasm.ValType(byte(block) & 0x7f)}), nil
}

func (f *function) control(in *wasm.Instr) {
	params, results, err := f.blockTypes(in.Block)
	if err != nil {
		f.err = err
		return
	}
	assigned := f.scan.assigned[f.nextOrd]
	grows := f.scan.growsIn[f.nextOrd]
	short := f.scan.short[f.nextOrd] || !f.c.polls
	var merged, inSSA []uint32
	for _, l := range assigned {
		if f.memoryLocal(l) || f.isVar(l) {
			continue
		}
		inSSA = append(inSSA, l)
		if f.live[f.nextOrd].has(l) {
			merged = append(merged, l)
		}
	}
	assigned = inSSA
	f.nextOrd++
	switch in.Op {
	case wasm.OpBlock:
		fr := frame{op: wasm.OpBlock, merged: merged, label: results, results: results, height: len(f.stack) - len(params)}
		fr.target = f.newJoin(merged, results)
		fr.entry = f.facts.at(true, grows)
		f.ctrls = append(f.ctrls, fr)
	case wasm.OpIf:
		cond := f.pop()
		pred := f.predicate(cond)
		fr := frame{op: wasm.OpIf, merged: merged, label: results, results: results, height: len(f.stack) - len(params)}
		fr.entry, fr.alt = f.facts.at(true, grows), f.facts.at(false, false)
		fr.target = f.newJoin(merged, results)
		fr.alternative = f.pb.NewBlock()
		for i := fr.height; i < len(f.stack); i++ {
			f.materialize(&f.stack[i])
		}
		fr.savedParams = append([]val(nil), f.stack[fr.height:]...)
		fr.assigned = assigned
		for _, l := range assigned {
			fr.savedLocals = append(fr.savedLocals, f.locals[l])
		}
		then := f.pb.NewBlock()
		f.pb.Branch(f.cur, pred, then, nil, fr.alternative, nil)
		f.cur = then
		f.ctrls = append(f.ctrls, fr)
	case wasm.OpLoop:
		fr := frame{op: wasm.OpLoop, merged: merged, label: params, results: results, height: len(f.stack) - len(params), short: short}
		fr.target = f.newJoin(merged, params)
		f.pb.Jump(f.cur, fr.target, f.branchArgs(&fr)...)
		f.cur = fr.target
		f.facts = f.facts.at(true, grows)
		for i, l := range merged {
			f.locals[l] = f.pb.BlockParam(fr.target, i)
		}
		for i := range params {
			f.stack[fr.height+i] = val{id: f.pb.BlockParam(fr.target, len(merged)+i), t: params[i]}
		}
		f.ctrls = append(f.ctrls, fr)
	}
}

// Loops poll on their back edges rather than at their heads: every
// iteration takes one, and a poll there splits no block on the hot path,
// which matters because nyanjit carries values across every block boundary.
// A short loop (see shortLoop) does not poll at all: its whole run is
// bounded, and the loop or call around it polls.

// preempting returns the predicate that the scheduler wants the goroutine,
// loading the guard word in the current block.
func (f *function) preempting() *ir.PredicateExpr {
	guard := f.load64(f.add64(f.ctxField(rt.OffG), rt.GStackGuardOffset))
	return &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: guard, Other: f.constant(64, uint64(rt.StackPreempt)), WithValue: true}
}

// yieldTo emits a block that yields and then continues at target with args.
func (f *function) yieldTo(target ir.Block, args []int) ir.Block {
	saved := f.cur
	slow := f.pb.NewBlock()
	f.cur = slow
	f.exitCall(slow, rt.ExitYield, f.constant(64, 0))
	f.pb.Jump(slow, target, args...)
	f.cur = saved
	return slow
}

// backEdge ends the current block with a jump to a loop's head that yields
// first if the scheduler asks. It does so for the unconditional back edges of
// every loop, even where nothing needs to poll: in SQLite's bytecode
// interpreter, nyanjit gives the loop's values stack homes when no call sits
// on its back-edge paths, and dropping these polls made SQLite 7% slower.
func (f *function) backEdge(fr *frame, args []int) {
	f.pb.Branch(f.cur, f.preempting(), f.yieldTo(fr.target, args), nil, fr.target, args)
}

func (f *function) restoreForAlternative(fr *frame) {
	for i, l := range fr.assigned {
		f.locals[l] = fr.savedLocals[i]
	}
	f.stack = append(f.stack[:fr.height], fr.savedParams...)
}

func (f *function) elseInstr() {
	fr := &f.ctrls[len(f.ctrls)-1]
	if f.open {
		f.pb.Jump(f.cur, fr.target, f.branchArgs(fr)...)
		fr.used = true
	}
	f.restoreForAlternative(fr)
	f.cur = fr.alternative
	f.facts = fr.alt.at(false, false)
	f.open = true
	fr.op = wasm.OpElse
}

func (f *function) endInstr() {
	fr := f.ctrls[len(f.ctrls)-1]
	isFunction := len(f.ctrls) == 1
	f.ctrls = f.ctrls[:len(f.ctrls)-1]
	if fr.op == wasm.OpLoop {
		// A loop's label is its head, so the end is reached only by falling
		// through and everything defined inside still dominates what follows.
		if !f.open {
			f.stack = f.stack[:fr.height]
		}
		return
	}
	if f.open {
		f.pb.Jump(f.cur, fr.target, f.branchArgs(&fr)...)
		fr.used = true
	}
	if fr.op == wasm.OpIf {
		// No else: the alternative passes the saved parameters straight through.
		f.restoreForAlternative(&fr)
		f.cur, f.open = fr.alternative, true
		f.pb.Jump(f.cur, fr.target, f.branchArgs(&fr)...)
		fr.used = true
	}
	f.stack = f.stack[:fr.height]
	if !fr.used {
		f.open = false
		return
	}
	f.cur, f.open = fr.target, true
	if fr.entry != nil {
		// The entry facts already dropped the memory size if the
		// construct can change it.
		f.facts = fr.entry.at(false, false)
	} else {
		f.facts = newFacts()
	}
	for i, l := range fr.merged {
		f.locals[l] = f.pb.BlockParam(fr.target, i)
	}
	for i, t := range fr.results {
		f.push(f.pb.BlockParam(fr.target, len(fr.merged)+i), t)
	}
	if isFunction {
		f.emitReturn()
	}
}

// emitReturn returns the function's results from the current block, where they
// are on top of the stack.
func (f *function) emitReturn() {
	results := f.sig.Results
	if len(results) == 0 {
		f.pb.Return(f.cur, f.constant(64, 0))
		f.open = false
		return
	}
	base := len(f.stack) - len(results)
	for i := base; i < len(f.stack); i++ {
		f.materialize(&f.stack[i])
	}
	if len(results) > 1 {
		slots := f.ctxField(rt.OffSlots)
		for i := 1; i < len(results); i++ {
			f.storeValue(f.add64(slots, uint64(i-1)*8), f.stack[base+i].id, results[i])
		}
	}
	f.pb.Return(f.cur, f.stack[base].id)
	f.open = false
}

func (f *function) branch(depth uint32) {
	fr := f.frameAt(depth)
	fr.used = true
	if fr.op == wasm.OpLoop {
		f.backEdge(fr, f.branchArgs(fr))
	} else {
		f.pb.Jump(f.cur, fr.target, f.branchArgs(fr)...)
	}
	f.open = false
}

func (f *function) branchIf(depth uint32) {
	e := f.pop()
	fr := f.frameAt(depth)
	fr.used = true
	args := f.branchArgs(fr)
	cont := f.pb.NewBlock()
	if fr.op != wasm.OpLoop || fr.short {
		f.pb.Branch(f.cur, f.predicate(e), fr.target, args, cont, nil)
		f.cur = cont
		return
	}
	// The back edge polls on its own branch. Folding the poll into the
	// loop's condition measured slower: a two-part predicate against a
	// constant arm64 cannot encode makes nyanjit stage values in memory.
	back := f.pb.NewBlock()
	f.pb.Branch(f.cur, f.predicate(e), back, nil, cont, nil)
	f.cur = back
	f.backEdge(fr, args)
	f.cur = cont
}

func (f *function) branchTable(in *wasm.Instr) {
	selector := f.popID()
	edges := map[uint32]ir.Block{}
	edge := func(depth uint32) ir.Block {
		if b, ok := edges[depth]; ok {
			return b
		}
		fr := f.frameAt(depth)
		fr.used = true
		b := f.pb.NewBlock()
		edges[depth] = b
		// The arguments are computed in the dispatching block, which
		// dominates every edge.
		args := f.branchArgs(fr)
		saved := f.cur
		f.cur = b
		if fr.op == wasm.OpLoop {
			f.backEdge(fr, args)
		} else {
			f.pb.Jump(b, fr.target, args...)
		}
		f.cur = saved
		return b
	}
	otherwise := edge(in.Default)
	position := f.brTable
	f.brTable++
	if offset, big := f.c.bigTables[[2]int{f.tableDef, position}]; big {
		f.bigBranchTable(in, selector, offset, edge, otherwise)
		f.open = false
		return
	}
	if len(in.Labels) == 0 {
		f.pb.Jump(f.cur, otherwise)
	} else {
		cases := make([]ir.Block, len(in.Labels))
		for i, depth := range in.Labels {
			cases[i] = edge(depth)
		}
		f.pb.Switch(f.cur, selector, cases, otherwise)
	}
	f.open = false
}

// bigBranchTable looks the target number up in data, then switches over only
// the distinct targets.
func (f *function) bigBranchTable(in *wasm.Instr, selector int, offset uint64, edge func(uint32) ir.Block, otherwise ir.Block) {
	index := f.castU(selector, 64)
	inRange := f.pb.NewBlock()
	f.pb.Branch(f.cur, &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchAboveEqual, Value: index, Other: f.constant(64, uint64(len(in.Labels))), WithValue: true}, otherwise, nil, inRange, nil)
	f.cur = inRange
	scaled := f.op(ir.Instruction{Op: ir.OpShiftLeft, Bits: 64, A: index, Imm: 2})
	base := f.add64(f.ctxField(rt.OffBrTables), offset)
	number := f.op(ir.Instruction{Op: ir.OpLoad32, Bits: 32, A: f.op(ir.Instruction{Op: ir.OpAdd, Bits: 64, A: base, B: scaled})})
	_, distinct := tableTargets(in.Labels)
	cases := make([]ir.Block, len(distinct))
	for i, depth := range distinct {
		cases[i] = edge(depth)
	}
	f.pb.Switch(f.cur, number, cases, otherwise)
}

// call pops the arguments and emits a call through target with the given
// callee context, then pushes the results.
func (f *function) call(target, callee int, sig *wasm.FuncType) {
	regs, slots, ok := f.callArgs(callee, sig)
	if ok {
		f.finishCall(target, callee, regs, sig, slots)
	}
}

// callArgs pops a call's arguments, stores those past the register count in
// the callee's slots, and returns the register ones. slots is the callee's
// slot area when the call needs it.
func (f *function) callArgs(callee int, sig *wasm.FuncType) (regs []int, slots int, ok bool) {
	n := len(sig.Params)
	args := make([]int, n)
	for i := n - 1; i >= 0; i-- {
		args[i] = f.popID()
	}
	inRegs := min(n, f.c.regArgs)
	if n > inRegs || len(sig.Results) > 1 {
		slots = f.load64(f.add64(callee, uint64(rt.OffSlots)))
		for i := inRegs; i < n; i++ {
			f.storeValue(f.add64(slots, uint64(i-inRegs)*8), args[i], sig.Params[i])
		}
	}
	return args[:inRegs], slots, true
}

// tailCall pops the arguments and ends the block with a tail call. The callee
// leaves results after the first in its own context's slots, where the caller
// of this function looks for them only if the contexts match; a call to
// another instance's function with several results therefore becomes a call
// and a return when the contexts differ.
func (f *function) tailCall(target, callee int, sig *wasm.FuncType, sameContext bool) {
	regs, slots, ok := f.callArgs(callee, sig)
	if !ok {
		return
	}
	if len(sig.Results) > 1 && !sameContext {
		tail, call := f.pb.NewBlock(), f.pb.NewBlock()
		f.pb.Branch(f.cur, &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: callee, Other: f.ctx, WithValue: true}, tail, nil, call, nil)
		f.cur = call
		height := len(f.stack)
		f.finishCall(target, callee, regs, sig, slots)
		f.emitReturn()
		f.stack = f.stack[:height]
		f.cur = tail
	}
	f.pb.TailCall(f.cur, target, append([]int{callee}, regs...)...)
	f.open = false
}

func (f *function) finishCall(target, callee int, regs []int, sig *wasm.FuncType, slots int) {
	// The callee may grow memory.
	f.facts.memSize = -1
	operands := append([]int{target, callee}, regs...)
	call := ir.Instruction{Op: ir.OpCallC, Args: operands}
	if n := len(operands) - 1; n < len(f.c.callEffects) {
		call.Effect = f.c.callEffects[n]
	}
	if len(sig.Results) != 0 && width(sig.Results[0]) == 32 {
		// nyanjit zero-extends a 32-bit result where a use observes it.
		call.Bits = 32
	}
	r := f.op(call)
	for i, t := range sig.Results {
		if i == 0 {
			f.push(r, t)
			continue
		}
		f.push(f.loadValue(f.add64(slots, uint64(i-1)*8), t), t)
	}
}

func (f *function) directCall(index uint32, tail bool) {
	target := f.load64(f.add64(f.ctxField(rt.OffFuncs), uint64(index)*8))
	sig := &f.c.types[f.c.funcSig[index]]
	if tail {
		f.tailCall(target, f.ctx, sig, true)
		return
	}
	f.call(target, f.ctx, sig)
}

// tableEntry pops an index into table and returns the address of its entry,
// trapping with code when the index is out of range.
func (f *function) tableEntry(table uint32, code uintptr) int {
	index := f.castU(f.popID(), 64)
	cell := f.tableCell(table)
	length := f.load64(f.add64(cell, uint64(rt.OffCellLen)))
	f.trapIf(&ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchAboveEqual, Value: index, Other: length, WithValue: true}, code)
	base := f.load64(cell)
	return f.op(ir.Instruction{Op: ir.OpAdd, Bits: 64, A: base, B: f.op(ir.Instruction{Op: ir.OpShiftLeft, Bits: 64, A: index, Imm: rt.TableEntryShift})})
}

func (f *function) tableCell(table uint32) int {
	return f.add64(f.ctxField(rt.OffTables), uint64(table)*uint64(rt.SizeTableCell))
}

func (f *function) indirectCall(in *wasm.Instr, tail bool) {
	entry := f.tableEntry(in.Index2, rt.TrapUndefinedElement)
	// A null element has signature 0, which no signature has, so one check
	// covers both; the cold path tells the two traps apart.
	sig := f.op(ir.Instruction{Op: ir.OpLoad32, Bits: 32, A: f.add64(entry, uint64(rt.OffEntrySig))})
	ids := f.ctxField(rt.OffSigIDs)
	want := f.op(ir.Instruction{Op: ir.OpLoad32, Bits: 32, A: f.add64(ids, uint64(in.Index)*4)})
	bad, cont := f.pb.NewBlock(), f.pb.NewBlock()
	f.pb.Branch(f.cur, &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchNotEqual, Value: sig, Other: want, WithValue: true}, bad, nil, cont, nil)
	f.cur = bad
	null := &ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: f.load64(entry)}
	f.pb.Branch(bad, null, f.trapBlock(rt.TrapUninitializedElement), nil, f.trapBlock(rt.TrapSignatureMismatch), nil)
	f.cur = cont
	code := f.load64(entry)
	callee := f.load64(f.add64(entry, uint64(rt.OffEntryCtx)))
	if tail {
		f.tailCall(code, callee, &f.c.types[in.Index], false)
		return
	}
	f.call(code, callee, &f.c.types[in.Index])
}

// exitCode packs an exit with index immediates, which must fit the code.
func (f *function) exitCode(kind uintptr, x, y uint32) (uintptr, bool) {
	if x > rt.MaxExitImmediate || y > rt.MaxExitImmediate {
		f.err = &UnsupportedError{Feature: "more than 2^28 tables or segments"}
		return 0, false
	}
	return rt.ExitCode(kind, x, y), true
}

// bulk emits an exit for a bulk memory, table or segment instruction whose
// operands, popped first to last, become the exit's arguments in reverse.
func (f *function) bulk(kind uintptr, x, y uint32, operands int, result bool) {
	code, ok := f.exitCode(kind, x, y)
	if !ok {
		return
	}
	var args [3]int
	for i := operands - 1; i >= 0; i-- {
		e := f.pop()
		f.materialize(&e)
		args[i] = e.id
		if width(e.t) == 32 {
			args[i] = f.castU(e.id, 64)
		}
	}
	for i := operands; i < 3; i++ {
		args[i] = f.constant(64, 0)
	}
	r := f.exit3(code, args[0], args[1], args[2])
	if result {
		f.push(f.castU(r, 32), wasm.I32)
	}
}

// reference handles the reference and table instructions.
func (f *function) reference(in *wasm.Instr) bool {
	switch in.Op {
	case wasm.OpRefNull:
		f.push(f.constant(64, 0), in.Type)
	case wasm.OpRefIsNull:
		e := f.pop()
		f.stack = append(f.stack, val{t: wasm.I32, cmp: compareImm(e.id, 64, ir.BranchEqual, 0)})
	case wasm.OpRefFunc:
		f.push(f.add64(f.ctxField(rt.OffFuncRefs), uint64(in.Index)*uint64(rt.SizeTableEntry)), wasm.FuncRef)
	case wasm.OpTableGet:
		entry := f.tableEntry(in.Index, rt.TrapTableOutOfBounds)
		f.push(f.load64(f.add64(entry, uint64(rt.OffEntryRef))), f.c.tables[in.Index])
	case wasm.OpTableSize:
		length := f.load64(f.add64(f.tableCell(in.Index), uint64(rt.OffCellLen)))
		f.push(f.castU(length, 32), wasm.I32)
	case wasm.OpTableSet:
		f.bulk(rt.ExitTableSet, in.Index, 0, 2, false)
	case wasm.OpTableGrow:
		f.bulk(rt.ExitTableGrow, in.Index, 0, 2, true)
	case wasm.OpTableFill:
		f.bulk(rt.ExitTableFill, in.Index, 0, 3, false)
	case wasm.OpTableCopy:
		f.bulk(rt.ExitTableCopy, in.Index, in.Index2, 3, false)
	case wasm.OpTableInit:
		f.bulk(rt.ExitTableInit, in.Index2, in.Index, 3, false)
	case wasm.OpElemDrop:
		f.bulk(rt.ExitElemDrop, in.Index, 0, 0, false)
	case wasm.OpMemoryInit:
		f.bulk(rt.ExitMemoryInit, in.Index, 0, 3, false)
	case wasm.OpDataDrop:
		f.bulk(rt.ExitDataDrop, in.Index, 0, 0, false)
	default:
		return false
	}
	return true
}

func (f *function) global(index uint32) (address int, t wasm.GlobalType) {
	t = f.c.globals[index]
	if len(f.c.globals) <= rt.MaxInlineGlobals {
		// The context holds them (see rt.Context.InlineGlobals).
		address = f.add64(f.ctx, uint64(rt.OffInlineGlobals)+uint64(index)*rt.GlobalCellSize)
	} else {
		address = f.add64(f.globals, uint64(index)*rt.GlobalCellSize)
	}
	if int(index) < f.c.importedGlobals {
		address = f.load64(address)
	}
	return address, t
}

// unguarded reports whether op ends a run of guarded accesses: it has an
// effect beyond memory, can trap on its own, or leaves the block.
func unguarded(op wasm.Opcode) bool {
	switch {
	case op >= 0x28 && op <= 0x3e, op >= 0x20 && op <= 0x23, op >= 0x41 && op <= 0x44,
		op == wasm.OpNop, op == wasm.OpDrop, op == wasm.OpSelect, op == wasm.OpSelectTyped:
		return false
	case op >= 0x45 && op <= 0xc4:
		// Integer division and remainder, and float truncation, trap.
		return op >= 0x6d && op <= 0x70 || op >= 0x7f && op <= 0x82 || op >= 0xa8 && op <= 0xb1
	}
	return true
}

// endGuard traps unless every access of the current run was in bounds.
func (f *function) endGuard() {
	if f.ok < 0 {
		return
	}
	f.trapIf(&ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchEqual, Value: f.ok}, rt.TrapMemoryOutOfBounds)
	f.ok = -1
}

func (f *function) instr(in *wasm.Instr) {
	if f.ok >= 0 && unguarded(in.Op) {
		f.endGuard()
	}
	switch in.Op {
	case wasm.OpUnreachable:
		f.pb.Jump(f.cur, f.trapBlock(rt.TrapUnreachable))
		f.open = false
	case wasm.OpNop:
	case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
		f.control(in)
	case wasm.OpElse:
		f.elseInstr()
	case wasm.OpEnd:
		f.endInstr()
	case wasm.OpBr:
		f.branch(in.Index)
	case wasm.OpBrIf:
		f.branchIf(in.Index)
	case wasm.OpBrTable:
		f.branchTable(in)
	case wasm.OpReturn:
		f.branch(uint32(len(f.ctrls) - 1))
	case wasm.OpCall, wasm.OpReturnCall:
		f.directCall(in.Index, in.Op == wasm.OpReturnCall)
	case wasm.OpCallIndirect, wasm.OpReturnCallIndirect:
		f.indirectCall(in, in.Op == wasm.OpReturnCallIndirect)
	case wasm.OpDrop:
		for range wordCount(f.stack[len(f.stack)-1].t) {
			f.pop()
		}
	case wasm.OpSelect, wasm.OpSelectTyped:
		cond := f.popID()
		n := wordCount(f.stack[len(f.stack)-1].t)
		b := f.popWords(n)
		a := f.popWords(n)
		for i := range n {
			f.push(f.op(ir.Instruction{Op: ir.OpSelect, Bits: width(a[i].t), A: cond, B: a[i].id, C: b[i].id}), a[i].t)
		}
	case wasm.OpLocalGet:
		if w := f.first[in.Index]; f.vectorVars[w] {
			f.pushN(f.vop(ir.Instruction{Op: ir.OpGet, Variable: f.varOf[w], Type: v64x2}), v64x2)
			break
		}
		for w := f.first[in.Index]; w < f.first[in.Index+1]; w++ {
			f.push(f.getLocal(w), f.types[w])
		}
		f.gotSplatLocal(in.Index)
	case wasm.OpLocalSet:
		if w := f.first[in.Index]; f.vectorVars[w] {
			f.op(ir.Instruction{Op: ir.OpSet, Variable: f.varOf[w], A: f.popN(v64x2), Type: v64x2, Bits: 64})
			break
		}
		for w := f.first[in.Index+1]; w > f.first[in.Index]; w-- {
			f.setLocal(w-1, f.popID())
		}
	case wasm.OpLocalTee:
		if w := f.first[in.Index]; f.vectorVars[w] {
			v := f.popN(v64x2)
			f.op(ir.Instruction{Op: ir.OpSet, Variable: f.varOf[w], A: v, Type: v64x2, Bits: 64})
			f.pushN(v, v64x2)
			break
		}
		n := int(f.first[in.Index+1] - f.first[in.Index])
		for i := range n {
			e := &f.stack[len(f.stack)-n+i]
			f.materialize(e)
			f.setLocal(f.first[in.Index]+uint32(i), e.id)
		}
	case wasm.OpGlobalGet:
		address, t := f.global(in.Index)
		f.push(f.loadValue(address, t.Type), t.Type)
		if t.Type == wasm.V128 {
			f.push(f.load64(f.add64(address, 8)), t.Type)
		}
	case wasm.OpGlobalSet:
		address, t := f.global(in.Index)
		if t.Type == wasm.V128 {
			f.storeValue(f.add64(address, 8), f.popID(), t.Type)
		}
		f.storeValue(address, f.popID(), t.Type)
	case wasm.OpMemorySize:
		f.push(f.castU(f.op(ir.Instruction{Op: ir.OpShiftRight, Bits: 64, A: f.memSize(), Imm: 16}), 32), wasm.I32)
	case wasm.OpMemoryGrow:
		delta := f.castU(f.popID(), 64)
		f.facts.memSize = -1
		f.push(f.castU(f.exitCall(f.cur, rt.ExitMemoryGrow, delta), 32), wasm.I32)
	case wasm.OpMemoryCopy, wasm.OpMemoryFill:
		n := f.castU(f.popID(), 64)
		b := f.castU(f.popID(), 64)
		a := f.castU(f.popID(), 64)
		stub := rt.OffCopyFn
		if in.Op == wasm.OpMemoryFill {
			stub = rt.OffFillFn
		}
		f.op(ir.Instruction{Op: ir.OpCallC, Args: []int{f.ctxField(stub), f.ctx, a, b, n}})
	case wasm.OpI32Const:
		id := f.constant(32, in.Bits)
		f.consts[id] = uint64(uint32(in.Bits))
		f.push(id, wasm.I32)
	case wasm.OpI64Const:
		id := f.constant(64, in.Bits)
		f.consts[id] = in.Bits
		f.push(id, wasm.I64)
	case wasm.OpF32Const:
		f.push(f.constant(32, in.Bits), wasm.F32)
	case wasm.OpF64Const:
		f.push(f.constant(64, in.Bits), wasm.F64)
	default:
		if in.Op >= 0x28 && in.Op <= 0x3e {
			f.memoryAccess(in)
		} else if in.Op>>8 == 0xfd {
			if !f.simd(in) && f.err == nil {
				f.err = &UnsupportedError{Feature: "SIMD instruction"}
			}
		} else if !f.numeric(in.Op) && !f.reference(in) {
			if f.c.opt.survey {
				f.surveyStub(in.Op)
				return
			}
			f.err = &UnsupportedError{Feature: featureOf(in.Op)}
		}
	}
}

// surveyStub stands in for an unsupported instruction in survey mode.
func (f *function) surveyStub(op wasm.Opcode) {
	f.pb.Jump(f.cur, f.trapBlock(rt.TrapUnreachable))
	f.open = false
}

func featureOf(op wasm.Opcode) string {
	switch {
	case op>>8 == 0xfd:
		return "SIMD"
	case op == wasm.OpReturnCall || op == wasm.OpReturnCallIndirect:
		return "tail calls"
	case op >= wasm.OpMemoryInit && op <= wasm.OpMemoryFill:
		return "bulk memory"
	case op == wasm.OpTableInit || op == wasm.OpElemDrop || op == wasm.OpTableCopy:
		return "bulk table operations"
	}
	return "reference types"
}

type access struct {
	load  ir.Opcode
	store ir.Opcode
	size  uint64
	bits  uint8 // the load's own width, or the store operand's required width
	value wasm.ValType
	sign  bool
}

var accesses = map[wasm.Opcode]access{
	0x28: {load: ir.OpLoad32, size: 4, bits: 32, value: wasm.I32},
	0x29: {load: ir.OpLoad64, size: 8, bits: 64, value: wasm.I64},
	0x2a: {load: ir.OpLoad32, size: 4, bits: 32, value: wasm.F32},
	0x2b: {load: ir.OpLoad64, size: 8, bits: 64, value: wasm.F64},
	0x2c: {load: ir.OpLoad8, size: 1, bits: 8, value: wasm.I32, sign: true},
	0x2d: {load: ir.OpLoad8, size: 1, bits: 8, value: wasm.I32},
	0x2e: {load: ir.OpLoad16, size: 2, bits: 16, value: wasm.I32, sign: true},
	0x2f: {load: ir.OpLoad16, size: 2, bits: 16, value: wasm.I32},
	0x30: {load: ir.OpLoad8, size: 1, bits: 8, value: wasm.I64, sign: true},
	0x31: {load: ir.OpLoad8, size: 1, bits: 8, value: wasm.I64},
	0x32: {load: ir.OpLoad16, size: 2, bits: 16, value: wasm.I64, sign: true},
	0x33: {load: ir.OpLoad16, size: 2, bits: 16, value: wasm.I64},
	0x34: {load: ir.OpLoad32, size: 4, bits: 32, value: wasm.I64, sign: true},
	0x35: {load: ir.OpLoad32, size: 4, bits: 32, value: wasm.I64},
	0x36: {store: ir.OpStore32, size: 4, bits: 32, value: wasm.I32},
	0x37: {store: ir.OpStore64, size: 8, bits: 64, value: wasm.I64},
	0x38: {store: ir.OpStore32, size: 4, bits: 32, value: wasm.F32},
	0x39: {store: ir.OpStore64, size: 8, bits: 64, value: wasm.F64},
	0x3a: {store: ir.OpStore8, size: 1, bits: 32, value: wasm.I32},
	0x3b: {store: ir.OpStore16, size: 2, bits: 16, value: wasm.I32},
	0x3c: {store: ir.OpStore8, size: 1, bits: 64, value: wasm.I64},
	0x3d: {store: ir.OpStore16, size: 2, bits: 64, value: wasm.I64},
	0x3e: {store: ir.OpStore32, size: 4, bits: 64, value: wasm.I64},
}

// memSize returns the memory size, loading it if this path has not since the
// last call.
func (f *function) memSize() int {
	if f.facts.memSize < 0 {
		f.facts.memSize = f.ctxField(rt.OffMemSize)
	}
	return f.facts.memSize
}

// wide returns the zero extension of i32 value v to 64 bits.
func (f *function) wide(v int) int {
	key := f.canonical(v)
	if w, ok := f.facts.wide[key]; ok {
		return w
	}
	w := f.castU(v, 64)
	f.facts.wide[key] = w
	return w
}

// proven reports whether an access ending end bytes past index v is known to
// be in bounds: a constant below the memory's minimum size, or covered by an
// earlier check on this path.
// canonical names the value a check is recorded against: reads of an unset
// local share the first read's facts.
func (f *function) canonical(v int) int {
	if first, ok := f.facts.same[v]; ok {
		return first
	}
	return v
}

func (f *function) proven(v int, end uint64) bool {
	v = f.canonical(v)
	if c, ok := f.consts[v]; ok && c+end <= f.c.minMemory {
		return true
	}
	return f.facts.checked[v] >= end
}

// effectiveAddress returns the address of an access of size bytes. A load is
// not checked: an out-of-range load faults on the inaccessible part of the
// memory's reservation, which rt turns into a trap, and a load that completes
// proves its range for later accesses. A wider store that crosses the end of
// memory may be partly performed before it faults, so unless an earlier
// access on this path covered its range, it is preceded by a load of its last
// byte, which faults instead. A single byte cannot cross the end, so a byte
// store relies on its own fault. (The probe replaced a compare with the
// memory size and took SQLite 2.6% faster; testing wider stores for
// alignment, and checking only misaligned ones on a path of their own, cut
// instructions 2.9% but cost 1% in cycles.)
func (f *function) effectiveAddress(in *wasm.Instr, size uint64, store bool) int {
	e := f.pop()
	f.materialize(&e)
	index := f.wide(e.id)
	ea := f.add64(index, uint64(in.MemOffset))
	checked := !f.c.opt.NoBoundsCheck && (store || f.c.opt.checkLoads || f.c.opt.interpret)
	if f.guarded && checked {
		end := f.add64(ea, size)
		limit := f.memSize()
		inBounds := f.op(ir.Instruction{Op: ir.OpCompare, Bits: 64, A: end, B: limit, Imm: uint64(ir.BranchBelowEqual)})
		if f.ok < 0 {
			f.ok = inBounds
		} else {
			f.ok = f.op(ir.Instruction{Op: ir.OpAnd, Bits: 64, A: f.ok, B: inBounds})
		}
		address := f.op(ir.Instruction{Op: ir.OpAdd, Bits: 64, A: f.memBase, B: ea})
		return f.op(ir.Instruction{Op: ir.OpSelect, Bits: 64, A: f.ok, B: address, C: f.scratch})
	}
	probe := false
	if end := uint64(in.MemOffset) + size; !f.c.opt.NoBoundsCheck && !f.proven(e.id, end) {
		switch {
		case !checked:
		case size == 1 && !f.c.opt.checkLoads && !f.c.opt.interpret:
		case !f.c.opt.checkLoads && !f.c.opt.interpret:
			// A load of the last byte faults first. Where loads are
			// checked or code is interpreted, loads do not fault, and
			// the store is checked instead.
			probe = true
		default:
			f.trapIf(&ir.PredicateExpr{Kind: ir.PredicateCompare, Condition: ir.BranchAbove, Value: f.add64(index, end), Other: f.memSize(), WithValue: true}, rt.TrapMemoryOutOfBounds)
		}
		f.facts.checked[f.canonical(e.id)] = end
	}
	if f.addresses == nil || f.addressBlock != f.cur {
		f.addresses, f.addressBlock = map[int]addressUse{}, f.cur
	}
	use, ok := f.addresses[index]
	if !ok || f.last-use.last > addressReach {
		// OpAddScaled is the form nyanjit folds into addressing modes.
		use.address = f.op(ir.Instruction{Op: ir.OpAddScaled, Bits: 64, A: f.memBase, B: index, Imm: 1})
	}
	if probe {
		// nyanjit keeps a load whose result is unused, and keeps loads and
		// stores in order (its docs/ir.md, "Ordered instructions"). The
		// probe comes before the store's address, which nyanjit then folds
		// into the store.
		f.op(ir.Instruction{Op: ir.OpLoad8, Bits: 8, A: f.add64(use.address, uint64(in.MemOffset)+size-1)})
	}
	ea = f.add64(use.address, uint64(in.MemOffset))
	use.last = f.last
	f.addresses[index] = use
	return ea
}

type narrowLoad struct {
	load int
	bits uint8
	kind narrowKind
}

// narrowKind says how a value relates to the narrow load it was made from.
type narrowKind uint8

const (
	narrowLow    narrowKind = iota // its low bits are the load
	narrowSigned                   // it is the load sign-extended
)

func (f *function) noteNarrow(v, load int, bits uint8, kind narrowKind) {
	if f.narrow == nil {
		f.narrow = map[int]narrowLoad{}
	}
	f.narrow[v] = narrowLoad{load, bits, kind}
}

// addressReach is how many operations apart two accesses through one index
// may be and still share its sum with memBase.
const addressReach = 16

type addressUse struct {
	address int // memBase plus the index
	last    int // the operation of its latest use
}

func (f *function) memoryAccess(in *wasm.Instr) {
	a := accesses[in.Op]
	if a.store != 0 {
		v := f.popID()
		if a.bits == 16 {
			// nyanjit's 16-bit store takes a 16- or 64-bit value. Widening is
			// free where nyanjit knows the upper half is zero; narrowing never
			// is. It comes before the address, so that nothing separates the
			// address from the store that folds it.
			v = f.wide(v)
		}
		address := f.effectiveAddress(in, a.size, true)
		f.op(ir.Instruction{Op: a.store, Bits: uint8(a.size) * 8, A: address, B: v})
		return
	}
	address := f.effectiveAddress(in, a.size, false)
	bits := width(a.value)
	v := f.op(ir.Instruction{Op: a.load, Bits: a.bits, A: address})
	switch {
	case a.bits == bits:
	case a.sign:
		load := v
		v = f.sext(v, uint64(a.bits), bits)
		f.noteNarrow(v, load, a.bits, narrowSigned)
	default:
		load := v
		v = f.castU(v, bits)
		f.noteNarrow(v, load, a.bits, narrowLow)
		f.noteOnes(v, 1<<a.bits-1)
	}
	f.push(v, a.value)
}
