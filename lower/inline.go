package lower

import (
	"slices"

	"github.com/moriyoshi/wao/wasm"
)

// A call costs more than its few instructions: the callee saves and restores
// preserved registers and zeroes its locals, and the caller spills values
// around it and moves its arguments. Inside a loop that cost repeats every
// iteration, so small functions called from loops are copied into the
// caller instead. In SQLite, the record-header decoder called from the b-tree
// search loop was 13% of guest operations, over half of it call overhead, and
// the bytecode interpreter's loop calls small helpers on most opcodes. A
// caller that the copies push past nyanjit's limits is compiled from its own
// body instead (see compileDefined).
//
// A callee that itself calls is copied only in the cases that paid for their
// code. One whose calls all sit under an if is usually a test that returns
// early, which as a function runs a prologue and an epilogue around a few
// instructions. A very small one costs little to copy anywhere, and a small
// caller has the registers to spare. Copying every callee of up to 200
// instructions that calls made SQLite 3% faster but its code 24% larger and
// PGlite's compile 29% longer; these cases gave 2% for 11% more code (16% and
// 19% on PGlite), and in the 28,000-instruction interpreter loop the other
// copies were mostly cold.
const (
	// inlineCalleeMax bounds the Wasm instructions of a function copied into
	// its callers.
	inlineCalleeMax = 300
	// inlineCallingMax bounds the instructions of a copied callee that calls.
	inlineCallingMax = 200
	// inlineCallingSmall is the size up to which such a callee is copied
	// wherever it is called from a loop.
	inlineCallingSmall = 60
	// inlineSmallCaller is the size up to which a caller takes such callees.
	inlineSmallCaller = 500
)

// inlineCalls returns m with calls from loops to small functions replaced
// by copies of their bodies. A copy is a block that takes the arguments
// through fresh locals, appended after the caller's own, and whose returns
// branch to its end. from gives, by defined function, the first of those
// locals, or -1 where nothing was inlined.
func inlineCalls(m *wasm.Module) (out *wasm.Module, from []int, err error) {
	imported := m.ImportedFuncs()
	bodies := make([][]inlineInstr, len(m.Code))
	for def := range m.Code {
		if bodies[def], err = inlineDecode(m.Code[def].Body); err != nil {
			return nil, nil, err
		}
	}
	inlinable := func(caller, callee int) bool {
		def := callee - imported
		if def < 0 || len(m.Types[m.Funcs[def]].Results) > 1 || len(bodies[def]) > inlineCalleeMax {
			return false
		}
		n := len(bodies[def])
		var ifs []bool // whether each enclosing construct is an if
		for _, x := range bodies[def] {
			switch x.Op {
			case wasm.OpBlock, wasm.OpIf:
				ifs = append(ifs, x.Op == wasm.OpIf)
			case wasm.OpEnd:
				if len(ifs) > 0 {
					ifs = ifs[:len(ifs)-1]
				}
			case wasm.OpReturnCall, wasm.OpReturnCallIndirect, wasm.OpLoop:
				return false
			case wasm.OpCall, wasm.OpCallIndirect:
				if n > inlineCallingMax {
					return false
				}
				if !slices.Contains(ifs, true) && n > inlineCallingSmall && len(bodies[caller]) > inlineSmallCaller {
					return false
				}
			}
		}
		return true
	}
	from = make([]int, len(m.Code))
	var code []wasm.Code
	for def := range m.Code {
		from[def] = -1
		var callees []int
		bases := map[int]int{}
		for _, x := range inlineSites(bodies[def]) {
			callee := int(x.Index)
			if _, ok := bases[callee]; ok || callee == def+imported || !inlinable(def, callee) {
				continue
			}
			bases[callee] = 0
			callees = append(callees, callee)
		}
		if len(callees) == 0 {
			continue
		}
		if code == nil {
			code = append([]wasm.Code(nil), m.Code...)
		}
		caller := &code[def]
		locals := append([]wasm.LocalDecl(nil), caller.Locals...)
		next := len(m.Types[m.Funcs[def]].Params)
		for _, d := range caller.Locals {
			next += int(d.Count)
		}
		from[def] = next
		outs := map[int]*outParam{}
		for _, callee := range callees {
			bases[callee] = next
			cdef := callee - imported
			for _, t := range m.Types[m.Funcs[cdef]].Params {
				locals = append(locals, wasm.LocalDecl{Count: 1, Type: t})
				next++
			}
			for _, d := range m.Code[cdef].Locals {
				locals = append(locals, d)
				next += int(d.Count)
			}
			if out := findOutParam(m, bodies[cdef], cdef); out != nil {
				out.local = next
				locals = append(locals, wasm.LocalDecl{Count: 1, Type: out.typ})
				next++
				outs[callee] = out
			}
		}
		caller.Locals = locals
		caller.Body = inlineInto(m, bodies, def, bases, outs)
	}
	if code == nil {
		return m, from, nil
	}
	copied := *m
	copied.Code = code
	return &copied, from, nil
}

type inlineInstr struct {
	wasm.Instr
	bytes []byte
}

func inlineDecode(body []byte) ([]inlineInstr, error) {
	r := wasm.NewOpReader(body)
	var out []inlineInstr
	for !r.Done() {
		var x inlineInstr
		if err := r.Next(&x.Instr); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	for i := range out {
		end := len(body)
		if i+1 < len(out) {
			end = out[i+1].Offset
		}
		out[i].bytes = body[out[i].Offset:end]
	}
	return out, nil
}

// inlineSites returns the calls in body that sit inside a loop.
func inlineSites(body []inlineInstr) []inlineInstr {
	var sites []inlineInstr
	inLoop(body, func(x inlineInstr, loops int) {
		if x.Op == wasm.OpCall && loops > 0 {
			sites = append(sites, x)
		}
	})
	return sites
}

// inLoop calls visit with each instruction of body and the number of loops
// around it.
func inLoop(body []inlineInstr, visit func(x inlineInstr, loops int)) {
	var open []bool // whether each enclosing construct is a loop
	loops := 0
	for _, x := range body {
		switch x.Op {
		case wasm.OpBlock, wasm.OpIf, wasm.OpLoop:
			open = append(open, x.Op == wasm.OpLoop)
			if x.Op == wasm.OpLoop {
				loops++
			}
		case wasm.OpEnd:
			if n := len(open); n > 0 {
				if open[n-1] {
					loops--
				}
				open = open[:n-1]
			}
		}
		visit(x, loops)
	}
}

// inlineInto returns the body of def with each call from a loop to a function
// in bases replaced by a copy whose locals start at that base.
func inlineInto(m *wasm.Module, bodies [][]inlineInstr, def int, bases map[int]int, outs map[int]*outParam) []byte {
	imported := m.ImportedFuncs()
	var out []byte
	// forwarded gives the loads that read an out parameter back, and the
	// local that holds the value stored to it.
	forwarded := map[int]int{}
	i := -1
	inLoop(bodies[def], func(x inlineInstr, loops int) {
		i++
		base, ok := bases[int(x.Index)]
		if x.Op != wasm.OpCall || !ok || loops == 0 {
			out = append(out, x.bytes...)
			if local, ok := forwarded[i]; ok {
				// The load stays for its trap, which only an address
				// past 4 GiB could take, but its result is not waited for.
				out = append(out, byte(wasm.OpDrop))
				out = appendULEB(append(out, byte(wasm.OpLocalGet)), uint64(local))
			}
			return
		}
		param := outParam{}
		if o := outs[int(x.Index)]; o != nil {
			if load := readBack(bodies[def], i, o); load >= 0 {
				forwarded[load] = o.local
				param = *o
			}
		}
		cdef := int(x.Index) - imported
		sig := m.Types[m.Funcs[cdef]]
		// The arguments are on the stack, last on top.
		for i := len(sig.Params) - 1; i >= 0; i-- {
			out = appendULEB(append(out, byte(wasm.OpLocalSet)), uint64(base+i))
		}
		// The callee's own locals start at zero on every call.
		local := base + len(sig.Params)
		for _, d := range m.Code[cdef].Locals {
			for range d.Count {
				out = appendZero(out, d.Type)
				out = appendULEB(append(out, byte(wasm.OpLocalSet)), uint64(local))
				local++
			}
		}
		blockType := byte(0x40)
		if len(sig.Results) == 1 {
			blockType = byte(sig.Results[0])
		}
		out = append(out, byte(wasm.OpBlock), blockType)
		// depth counts the constructs open inside the copy, so a return
		// becomes a branch to the copy's own block.
		depth := 0
		for k, y := range bodies[cdef] {
			if param.stores[k] {
				out = appendULEB(append(out, byte(wasm.OpLocalTee)), uint64(param.local))
			}
			switch y.Op {
			case wasm.OpLocalGet, wasm.OpLocalSet, wasm.OpLocalTee:
				out = appendULEB(append(out, byte(y.Op)), uint64(base)+uint64(y.Index))
			case wasm.OpReturn:
				out = appendULEB(append(out, byte(wasm.OpBr)), uint64(depth))
			case wasm.OpBlock, wasm.OpIf:
				depth++
				out = append(out, y.bytes...)
			case wasm.OpEnd:
				// The callee's final end closes the copy's block.
				depth--
				out = append(out, y.bytes...)
			default:
				out = append(out, y.bytes...)
			}
		}
	})
	return out
}

// outParam describes a callee that also returns a value through memory: just
// before each return, it stores to the address in its last parameter. A copy
// keeps that value in a local too, and a load right after the copy that reads
// the address back takes the local instead of waiting for the store to
// forward to it. In SQLite's b-tree search, sqlite3GetVarint returns the
// cell's key this way, and the comparison that steers the search waited on
// the store; forwarding that load and nine others like it made SQLite 1.8%
// faster.
type outParam struct {
	store wasm.Opcode
	typ   wasm.ValType
	// stores holds the indices of the stores before the returns.
	stores map[int]bool
	// local is the caller's local that holds the value.
	local int
}

// findOutParam returns how the callee def returns a value through memory, or
// nil if it does not.
func findOutParam(m *wasm.Module, body []inlineInstr, def int) *outParam {
	sig := m.Types[m.Funcs[def]]
	if len(sig.Params) == 0 || sig.Params[len(sig.Params)-1] != wasm.I32 {
		return nil
	}
	p := uint32(len(sig.Params) - 1)
	out := &outParam{stores: map[int]bool{}}
	// Each operand records whether it is the parameter's value.
	var stack []bool
	type frame struct {
		height, params, results int
		live, dead              bool // live at entry, and on the current path
	}
	frames := []frame{{live: true}}
	top := func() *frame { return &frames[len(frames)-1] }
	pop := func(n int) bool {
		if len(stack)-n < top().height {
			return false
		}
		stack = stack[:len(stack)-n]
		return true
	}
	push := func(n int) {
		for range n {
			stack = append(stack, false)
		}
	}
	arity := func(block int64) (int, int) {
		switch {
		case block == wasm.BlockEmpty:
			return 0, 0
		case block < 0:
			return 0, 1
		}
		t := m.Types[block]
		return len(t.Params), len(t.Results)
	}
	// A branch to the function's own label returns without a store.
	toFunction := func(depth uint32) bool { return int(depth) >= len(frames)-1 }
	// returning reports whether the return at k follows a store to the
	// parameter and a constant or local result.
	candidates := map[int]bool{}
	returning := func(k int) bool {
		if k < 2 || !candidates[k-2] {
			return false
		}
		switch body[k-1].Op {
		case wasm.OpI32Const, wasm.OpI64Const, wasm.OpF32Const, wasm.OpF64Const, wasm.OpLocalGet:
		default:
			return false
		}
		if s := body[k-2].Op; out.store != 0 && s != out.store {
			return false
		}
		out.store = body[k-2].Op
		out.stores[k-2] = true
		return true
	}
	for k, x := range body {
		f := top()
		if f.dead {
			switch x.Op {
			case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
				frames = append(frames, frame{height: len(stack), dead: true})
				continue
			case wasm.OpElse, wasm.OpEnd:
			default:
				continue
			}
		}
		switch x.Op {
		case wasm.OpUnreachable:
			f.dead = true
		case wasm.OpNop:
		case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
			if x.Op == wasm.OpIf && !pop(1) {
				return nil
			}
			params, results := arity(x.Block)
			if !pop(params) {
				return nil
			}
			frames = append(frames, frame{height: len(stack), params: params, results: results, live: true})
			push(params)
		case wasm.OpElse:
			stack = stack[:f.height]
			push(f.params)
			f.dead = !f.live
		case wasm.OpEnd:
			if len(frames) == 1 {
				if !f.dead && !returning(k) {
					return nil
				}
				break
			}
			stack = stack[:f.height]
			push(f.results)
			frames = frames[:len(frames)-1]
		case wasm.OpBr:
			if toFunction(x.Index) {
				return nil
			}
			f.dead = true
		case wasm.OpBrIf:
			if toFunction(x.Index) || !pop(1) {
				return nil
			}
		case wasm.OpBrTable:
			if toFunction(x.Default) {
				return nil
			}
			for _, l := range x.Labels {
				if toFunction(l) {
					return nil
				}
			}
			f.dead = true
		case wasm.OpReturn:
			if !returning(k) {
				return nil
			}
			f.dead = true
		case wasm.OpCall, wasm.OpCallIndirect:
			var t wasm.FuncType
			n := 0
			switch {
			case x.Op == wasm.OpCallIndirect:
				t = m.Types[x.Index]
				n = 1
			case int(x.Index) < m.ImportedFuncs():
				return nil
			default:
				t = m.Types[m.Funcs[int(x.Index)-m.ImportedFuncs()]]
			}
			if n += len(t.Params); !pop(n) {
				return nil
			}
			push(len(t.Results))
		case wasm.OpDrop:
			if !pop(1) {
				return nil
			}
		case wasm.OpSelect, wasm.OpSelectTyped:
			if !pop(3) {
				return nil
			}
			push(1)
		case wasm.OpLocalGet:
			stack = append(stack, x.Index == p)
		case wasm.OpLocalSet, wasm.OpLocalTee:
			if x.Index == p || !pop(1) {
				return nil
			}
			if x.Op == wasm.OpLocalTee {
				push(1)
			}
		case wasm.OpGlobalGet, wasm.OpMemorySize, wasm.OpI32Const, wasm.OpI64Const, wasm.OpF32Const, wasm.OpF64Const:
			push(1)
		case wasm.OpGlobalSet:
			if !pop(1) {
				return nil
			}
		case wasm.OpMemoryGrow:
			if !pop(1) {
				return nil
			}
			push(1)
		default:
			pops, pushes, ok := x.Op.Operands()
			if !ok || len(stack)-pops < f.height {
				return nil
			}
			if x.Op >= 0x36 && x.Op <= 0x39 && stack[len(stack)-2] && x.MemOffset == 0 {
				candidates[k] = true
			}
			stack = stack[:len(stack)-pops]
			if pushes {
				push(1)
			}
		}
	}
	if len(out.stores) == 0 {
		return nil
	}
	out.typ = map[wasm.Opcode]wasm.ValType{0x36: wasm.I32, 0x37: wasm.I64, 0x38: wasm.F32, 0x39: wasm.F64}[out.store]
	return out
}

// readBack returns the index of the load in body that reads back the out
// parameter of the call at index call, or -1. The call's last argument must
// be a local plus a constant, and the load must read that local at that
// offset, after nothing that writes memory, sets the local or joins paths.
func readBack(body []inlineInstr, call int, o *outParam) int {
	if call < 3 {
		return -1
	}
	get, k, add := body[call-3], body[call-2], body[call-1]
	if get.Op != wasm.OpLocalGet || k.Op != wasm.OpI32Const || add.Op != 0x6a {
		return -1
	}
	load := o.store - 0x0e
	for j := call + 1; j+1 < len(body) && j <= call+16; j++ {
		x := body[j]
		if x.Op == wasm.OpLocalGet && x.Index == get.Index && body[j+1].Op == load && body[j+1].MemOffset == uint32(k.Bits) {
			return j + 1
		}
		switch x.Op {
		case wasm.OpDrop, wasm.OpNop, wasm.OpBlock, wasm.OpLocalGet, wasm.OpGlobalGet,
			wasm.OpI32Const, wasm.OpI64Const, wasm.OpF32Const, wasm.OpF64Const:
		case wasm.OpLocalSet, wasm.OpLocalTee:
			if x.Index == get.Index {
				return -1
			}
		default:
			if _, _, ok := x.Op.Operands(); !ok || x.Op >= 0x36 && x.Op <= 0x3e || x.Op > 0xff {
				return -1
			}
		}
	}
	return -1
}

func appendULEB(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func appendZero(b []byte, t wasm.ValType) []byte {
	switch t {
	case wasm.I32:
		return append(b, byte(wasm.OpI32Const), 0)
	case wasm.I64:
		return append(b, byte(wasm.OpI64Const), 0)
	case wasm.F32:
		return append(b, byte(wasm.OpF32Const), 0, 0, 0, 0)
	case wasm.F64:
		return append(b, byte(wasm.OpF64Const), 0, 0, 0, 0, 0, 0, 0, 0)
	case wasm.V128:
		return append(append(b, 0xfd, 0x0c), make([]byte, 16)...)
	}
	return append(b, byte(wasm.OpRefNull), byte(t))
}
