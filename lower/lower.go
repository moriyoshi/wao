// Package lower compiles validated Wasm modules to native code through nyanjit.
//
// Every function is C-ABI code taking the instance context first. Arguments
// past the register limit and results after the first travel in the context's
// slots, and floats travel as bits in integer registers. Locals are SSA values:
// a construct's join block takes parameters only for the locals assigned
// inside it.
package lower

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/moriyoshi/nyanjit/backend/abi"
	"github.com/moriyoshi/nyanjit/backend/machine"
	"github.com/moriyoshi/nyanjit/compile"
	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// debugFallbacks reports each function that needs a fallback, by WAO_DEBUG.
var debugFallbacks = os.Getenv("WAO_DEBUG") != ""

// dumpDir, from WAO_DUMP_DIR, receives each compiled function's IR as
// f<index>.json and its machine code as f<index>.bin; WAO_DUMP_FUNCS limits
// that to a comma-separated list of function indices.
var dumpDir = os.Getenv("WAO_DUMP_DIR")

func dumpFunction(index int, program *ir.SealedProgram, code []byte) {
	if list := os.Getenv("WAO_DUMP_FUNCS"); list != "" && !slices.Contains(strings.Split(list, ","), strconv.Itoa(index)) {
		return
	}
	name := filepath.Join(dumpDir, "f"+strconv.Itoa(index))
	if raw, err := json.Marshal(program.Clone()); err == nil {
		os.WriteFile(name+".json", raw, 0o644)
	}
	os.WriteFile(name+".bin", code, 0o644)
}

// Options configures compilation.
type Options struct {
	Arch string // defaults to the host's
	// CPU is the least CPU the code may run on. The zero value selects the
	// detected CPU when Arch is the host's, and the architecture's baseline
	// otherwise; code meant for other machines names a level.
	CPU  abi.CPUProfile
	Tier compile.Tier
	// NoBoundsCheck omits linear-memory bounds checks, which loads already
	// leave to the memory's inaccessible reservation. An out-of-range store
	// may then write the bytes below the end of memory before it traps.
	NoBoundsCheck bool
	// KeepPrograms retains each function's IR in the Image.
	KeepPrograms bool

	// survey compiles what it cannot lower as traps, to measure compile cost
	// on modules using later features.
	survey bool
	// interpret marks a test run under the reference interpreter.
	interpret bool
	// checkLoads checks loads as well as stores, as code for the interpreter
	// needs to.
	checkLoads bool
	// guarded compiles every function with guarded memory accesses, which
	// otherwise only functions over the predicate budget get.
	guarded bool
	// demote keeps every demote-th local in stack memory in every function,
	// as functions over the compiler's limits get; 1 demotes them all.
	demote int
	// ssaLocals lowers locals to SSA values that wao merges at joins, rather
	// than to nyanjit Vars. It was the default before Vars measured faster.
	ssaLocals bool
	// noInline keeps every call a call (see inlineCalls).
	noInline bool
	// revertInlined compiles every function with callees copied into it from
	// its own body, as one over nyanjit's limits is.
	revertInlined bool
}

// ErrUnsupported marks a valid construct wao does not compile yet.
var ErrUnsupported = errors.New("unsupported")

// UnsupportedError names the feature that stopped compilation.
type UnsupportedError struct{ Feature string }

func (e *UnsupportedError) Error() string { return "unsupported feature: " + e.Feature }

func (e *UnsupportedError) Unwrap() error { return ErrUnsupported }

// FunctionError reports the function a compile failure came from.
type FunctionError struct {
	Index int // function index, counting imports
	Err   error
}

func (e *FunctionError) Error() string { return fmt.Sprintf("function %d: %v", e.Index, e.Err) }

func (e *FunctionError) Unwrap() error { return e.Err }

// Image is a compiled module: position-independent code and its description.
type Image struct {
	Arch string
	Text []byte
	Desc *rt.ModuleDesc
	// BaselineFallbacks counts functions the optimized tier could not encode
	// and the baseline tier compiled instead.
	BaselineFallbacks int
	// MemoryLocals counts functions compiled with their locals in stack
	// memory, and Guarded those compiled with guarded memory accesses.
	MemoryLocals, Guarded int
	// Programs holds each function's IR when Options.KeepPrograms is set.
	Programs []*ir.SealedProgram
}

// PrefixBytes is the space before the first function. The object writer fills
// it with the stub Go assembly calls.
const PrefixBytes = 16

// funcAlign aligns each function, and the object's text section with it, so
// where the Go linker puts the object does not move functions across fetch
// blocks: with 16, the bench's calls workload ran 383 or 410 ms on Cortex-X925
// depending only on that placement. With 32, a size change in one function
// flipped later, byte-identical ones between halves of a 64-byte block and
// moved them by up to 3%; 64 measured 0.27% faster on SQLite for 0.6% more
// code.
const funcAlign = 64

// loopAlign pads before loop headers so they start on that boundary, which
// funcAlign makes absolute. On nyanjit a28efd5, a fib loop two instructions
// shorter ran 3% slower until its header was realigned; 32 also measured
// 0.8% faster on SQLite than no padding, for 2.6% more code.
const loopAlign = 32

const (
	maxLocals = 1 << 20
	// bigTableLabels is the br_table size above which targets are looked up in
	// data: every Switch case counts against the program's predicate budget.
	bigTableLabels = 1024
	// maxLocalAreaBytes is nyanjit's limit on a function's stack areas.
	maxLocalAreaBytes = 65536
	// frameMax stays under the guard region below the guest stack, which
	// guest code relies on to catch running out of stack.
	frameMax = 60000
	// stackSymbol marks the placeholder patched into OpStackAddress.
	stackSymbol = "wao.stack"
)

type compiler struct {
	m       *wasm.Module
	opt     Options
	regArgs int
	// types holds the module's function types with each v128 as two words.
	types   []wasm.FuncType
	funcSig []uint32
	globals []wasm.GlobalType
	// tables gives each table's element type.
	tables []wasm.ValType
	// minMemory is the memory's minimum size in bytes, which it never goes
	// below.
	minMemory uint64
	// importedGlobals is how many leading globals are imported.
	importedGlobals int
	baseline        compile.Target
	fallbacks       atomic.Int64
	memoryLocals    atomic.Int64
	guardedFuncs    atomic.Int64
	// bigTables gives each large br_table's offset in the BrTables data, keyed
	// by defined function and the table's position in it.
	bigTables map[[2]int]uint64
	// recursive says, by defined function, whether it starts a cycle of
	// calls that needs a poll: it is in a cycle of direct calls, or a table
	// could hold it and it can reach an indirect call. Every cycle through
	// an indirect call enters a function a table holds, so polling there is
	// enough, and a function that only makes indirect calls need not poll.
	recursive []bool
	// polls says whether loops and recursive functions poll for preemption.
	// On arm64 and amd64, rt stops guest code with the runtime's preemption
	// signal instead (rt/preempt_arm64.s), and only unconditional back edges
	// keep their polls, for nyanjit's sake (see backEdge): the others took
	// 2.6% of SQLite's time on arm64.
	polls bool
	// inlinedFrom gives, by defined function, its first local that holds an
	// inlined callee's local, or -1. Those locals are SSA values rather than
	// Vars: nyanjit gives every Var a home for the whole function, and in the
	// b-tree search loop the extra homes went to the stack.
	inlinedFrom []int
	// plain is the module before inlining, which a function the copies push
	// past nyanjit's limits is compiled from.
	plain *wasm.Module
	// callEffects holds, by argument count, the effect of a call to guest
	// code, which takes and returns narrow integers zero-extended.
	callEffects []*abi.CallEffect
}

// Compile lowers a validated module.
func Compile(m *wasm.Module, opt Options) (*Image, error) {
	if opt.Arch == "" {
		opt.Arch = runtime.GOARCH
	}
	target, err := compile.NewTarget(compile.TargetSpec{Architecture: opt.Arch, CPU: opt.CPU, Tier: opt.Tier, LoopAlignment: loopAlign})
	if err != nil {
		return nil, err
	}
	var inlinedFrom []int
	plain := m
	if !opt.noInline {
		if m, inlinedFrom, err = inlineCalls(m); err != nil {
			return nil, err
		}
	}
	c := &compiler{m: m, opt: opt, regArgs: abi.MaxArgumentsFor(opt.Arch) - 1, types: wordTypes(m.Types), inlinedFrom: inlinedFrom, plain: plain, polls: opt.Arch != "arm64" && opt.Arch != "amd64"}
	for n := 0; n <= c.regArgs+2; n++ {
		effect, err := abi.PreflightCall(abi.CallSpec{Architecture: opt.Arch, Kind: abi.FunctionCall, ABI: abi.C, ArgumentCount: n})
		if err != nil {
			break
		}
		effect.ZeroExtendedNarrow = true
		c.callEffects = append(c.callEffects, &effect)
	}
	if c.baseline, err = compile.NewTarget(compile.TargetSpec{Architecture: opt.Arch, CPU: opt.CPU, Tier: compile.TierBaseline, LoopAlignment: loopAlign}); err != nil {
		return nil, err
	}
	desc, err := c.describe()
	if err != nil {
		return nil, err
	}
	if err := c.layoutBigTables(desc); err != nil {
		return nil, err
	}
	if err := c.findRecursion(); err != nil {
		return nil, err
	}
	total := len(desc.FuncOffsets)
	programs := make([]*ir.SealedProgram, total)
	code := make([][]byte, total)
	errs := make([]error, total)

	var next sync.Mutex
	index := 0
	claim := func() int {
		next.Lock()
		defer next.Unlock()
		index++
		return index - 1
	}
	var wg sync.WaitGroup
	for w := 0; w < runtime.GOMAXPROCS(0); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := claim(); i < total; i = claim() {
				programs[i], code[i], errs[i] = c.compileOne(target, i)
				if dumpDir != "" && errs[i] == nil {
					dumpFunction(i, programs[i], code[i])
				}
			}
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, &FunctionError{Index: i, Err: err}
		}
	}

	text := make([]byte, PrefixBytes)
	for i := range code {
		text = append(text, make([]byte, -len(text)&(funcAlign-1))...)
		desc.FuncOffsets[i] = uint32(len(text))
		text = append(text, code[i]...)
	}
	image := &Image{Arch: opt.Arch, Text: text, Desc: desc, BaselineFallbacks: int(c.fallbacks.Load()),
		MemoryLocals: int(c.memoryLocals.Load()), Guarded: int(c.guardedFuncs.Load())}
	if opt.KeepPrograms {
		image.Programs = programs
	}
	return image, nil
}

// compileOne lowers function i. A function with more bounds checks than the
// compiler takes branch predicates for is retried with guarded accesses.
func (c *compiler) compileOne(target compile.Target, i int) (*ir.SealedProgram, []byte, error) {
	if i < c.m.ImportedFuncs() {
		program, err := c.thunk(i)
		if err != nil {
			return nil, nil, err
		}
		return c.emit(target, program)
	}
	def := i - c.m.ImportedFuncs()
	guarded := c.opt.guarded && !c.opt.NoBoundsCheck
	plain := false
	sealed, code, err := c.compileDefined(target, def, guarded, plain)
	if errors.Is(err, ir.ErrPredicateLimit) && c.inlined(def) {
		c.debugPlain(def, err)
		plain = true
		sealed, code, err = c.compileDefined(target, def, guarded, plain)
	}
	if !guarded && !c.opt.NoBoundsCheck && errors.Is(err, ir.ErrPredicateLimit) {
		c.guardedFuncs.Add(1)
		return c.compileDefined(target, def, true, plain)
	}
	return sealed, code, err
}

// inlined reports whether defined function def has callees copied into it.
func (c *compiler) inlined(def int) bool { return c.inlinedFrom != nil && c.inlinedFrom[def] >= 0 }

// debugPlain reports, by WAO_DEBUG, that def is compiled from its body
// before inlining after err.
func (c *compiler) debugPlain(def int, err error) {
	if debugFallbacks {
		fmt.Fprintf(os.Stderr, "wao: function %d: compiled without inlining after %v\n", def+c.m.ImportedFuncs(), err)
	}
}

// tableKey is the key of def's big br_tables in bigTables, which tells its
// body before inlining apart.
func (c *compiler) tableKey(def int, plain bool) int {
	if plain {
		return def + len(c.m.Code)
	}
	return def
}

// compileDefined lowers a defined function. A function with more values
// crossing blocks than the compiler can carry or spill is retried with all its
// locals in stack memory. Keeping only the locals merged at the most joins
// there measured slower: what nyanjit spills and moves around the remaining
// SSA locals in such a function costs more than plain loads and stores.
func (c *compiler) compileDefined(target compile.Target, def int, guarded, plain bool) (*ir.SealedProgram, []byte, error) {
	m := c.m
	if plain {
		m = c.plain
	}
	total := len(c.types[c.m.Funcs[def]].Params)
	for _, d := range m.Code[def].Locals {
		total += int(d.Count) * wordCount(d.Type)
	}
	var forced bitset
	if c.opt.demote != 0 {
		forced = newBitset(max(total, 1))
		for l := 0; l < total; l += c.opt.demote {
			forced.add(uint32(l))
		}
	}
	if !plain && c.opt.revertInlined && c.inlined(def) {
		return c.compileDefined(target, def, guarded, true)
	}
	program, err := c.function(def, forced, guarded, plain)
	if err != nil {
		return nil, nil, err
	}
	sealed, code, err := c.emit(target, program)
	var limit *compile.LimitError
	if !errors.As(err, &limit) || limit.Kind != compile.LimitCrossBlockValues && limit.Kind != compile.LimitArguments && limit.Kind != compile.LimitSpillWords {
		return sealed, code, err
	}
	if !plain && c.inlined(def) {
		c.debugPlain(def, err)
		return c.compileDefined(target, def, guarded, true)
	}
	all := newBitset(max(total, 1))
	for l := range total {
		all.add(uint32(l))
	}
	program, retryErr := c.function(def, all, guarded, plain)
	if retryErr != nil {
		return nil, nil, err
	}
	c.memoryLocals.Add(1)
	if debugFallbacks {
		fmt.Fprintf(os.Stderr, "wao: function %d: locals in memory after %v\n", def+c.m.ImportedFuncs(), err)
	}
	return c.emit(target, program)
}

// emit encodes a program, falling back to the baseline tier when the optimized
// tier produces an instruction it cannot encode.
func (c *compiler) emit(target compile.Target, program *ir.SealedProgram) (*ir.SealedProgram, []byte, error) {
	sealed, code, err := c.encode(target, program)
	if errors.Is(err, machine.ErrInvalidInstruction) && c.opt.Tier != compile.TierBaseline {
		c.fallbacks.Add(1)
		return c.encode(c.baseline, program)
	}
	return sealed, code, err
}

func (c *compiler) encode(target compile.Target, program *ir.SealedProgram) (*ir.SealedProgram, []byte, error) {
	unit, err := compile.Lower(target, program, compile.Func{
		ABI: abi.C, Context: compile.ContextExternal, ZeroExtendedNarrow: true,
		Stack: compile.StackPolicy{Practice: abi.StackPlatform, BytesAvailable: frameMax},
		// A local's zero that nothing reads is dead: Wasm can't observe
		// what its register or slot held before.
		SkipDeadVarInitializers: true,
	})
	if err != nil {
		return nil, nil, err
	}
	template, err := unit.Template()
	if err != nil {
		return nil, nil, err
	}
	if n := len(template.Relocations()); n != 0 {
		return nil, nil, fmt.Errorf("%d relocations in generated code", n)
	}
	code, err := template.Bytes(nil)
	return program, code, err
}

// tableTargets numbers a br_table's distinct targets in first-seen order and
// returns each label's number together with the distinct depths.
func tableTargets(labels []uint32) (numbers []uint32, distinct []uint32) {
	seen := map[uint32]uint32{}
	numbers = make([]uint32, len(labels))
	for i, depth := range labels {
		n, ok := seen[depth]
		if !ok {
			n = uint32(len(distinct))
			seen[depth] = n
			distinct = append(distinct, depth)
		}
		numbers[i] = n
	}
	return numbers, distinct
}

// layoutBigTables runs before the concurrent compile so the data's layout does
// not depend on the order functions finish in.
func (c *compiler) layoutBigTables(desc *rt.ModuleDesc) error {
	var data []byte
	layout := func(key int, body []byte) error {
		ops := wasm.NewOpReader(body)
		var in wasm.Instr
		position := 0
		for !ops.Done() {
			if err := ops.Next(&in); err != nil {
				return err
			}
			if in.Op != wasm.OpBrTable {
				continue
			}
			if len(in.Labels) > bigTableLabels {
				if c.bigTables == nil {
					c.bigTables = map[[2]int]uint64{}
				}
				c.bigTables[[2]int{key, position}] = uint64(len(data))
				numbers, _ := tableTargets(in.Labels)
				for _, n := range numbers {
					data = binary.LittleEndian.AppendUint32(data, n)
				}
			}
			position++
		}
		return nil
	}
	for def := range c.m.Code {
		if err := layout(def, c.m.Code[def].Body); err != nil {
			return err
		}
		// The body before inlining, in case the function is compiled from it.
		if c.inlined(def) {
			if err := layout(c.tableKey(def, true), c.plain.Code[def].Body); err != nil {
				return err
			}
		}
	}
	desc.BrTables = data
	return nil
}

// findRecursion marks the functions in cycles of the direct call graph, by
// Tarjan's algorithm, and those that call indirectly.
func (c *compiler) findRecursion() error {
	n := len(c.m.Code)
	imported := c.m.ImportedFuncs()
	callees := make([][]int, n)
	c.recursive = make([]bool, n)
	indirect := make([]bool, n)
	for def := range c.m.Code {
		ops := wasm.NewOpReader(c.m.Code[def].Body)
		var in wasm.Instr
		for !ops.Done() {
			if err := ops.Next(&in); err != nil {
				return err
			}
			switch in.Op {
			case wasm.OpCall, wasm.OpReturnCall:
				if callee := int(in.Index) - imported; callee >= 0 {
					callees[def] = append(callees[def], callee)
				}
			case wasm.OpCallIndirect, wasm.OpReturnCallIndirect:
				indirect[def] = true
			}
		}
	}
	index, low := make([]int, n), make([]int, n)
	onStack := make([]bool, n)
	for i := range index {
		index[i] = -1
	}
	var stack []int
	next := 0
	type frame struct{ v, edge int }
	for root := range n {
		if index[root] >= 0 {
			continue
		}
		work := []frame{{root, 0}}
		index[root], low[root] = next, next
		next++
		stack = append(stack, root)
		onStack[root] = true
		for len(work) != 0 {
			top := &work[len(work)-1]
			v := top.v
			if top.edge < len(callees[v]) {
				w := callees[v][top.edge]
				top.edge++
				if w == v {
					c.recursive[v] = true
				}
				if index[w] < 0 {
					index[w], low[w] = next, next
					next++
					stack = append(stack, w)
					onStack[w] = true
					work = append(work, frame{w, 0})
				} else if onStack[w] {
					low[v] = min(low[v], index[w])
				}
				continue
			}
			work = work[:len(work)-1]
			if len(work) != 0 {
				parent := work[len(work)-1].v
				low[parent] = min(low[parent], low[v])
			}
			if low[v] == index[v] {
				var scc []int
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					onStack[w] = false
					scc = append(scc, w)
					if w == v {
						break
					}
				}
				if len(scc) > 1 {
					for _, w := range scc {
						c.recursive[w] = true
					}
				}
			}
		}
	}
	// Functions that reach an indirect call, through direct calls.
	for changed := true; changed; {
		changed = false
		for def, list := range callees {
			for _, callee := range list {
				if indirect[callee] && !indirect[def] {
					indirect[def], changed = true, true
				}
			}
		}
	}
	for def, held := range c.tableTargets() {
		if held && indirect[def] {
			c.recursive[def] = true
		}
	}
	return nil
}

func rtConst(e *wasm.ConstExpr) (rt.Const, error) {
	switch e.Op {
	case wasm.OpI32Const, wasm.OpI64Const, wasm.OpF32Const, wasm.OpF64Const:
		return rt.Const{Kind: rt.ConstValue, Bits: e.Bits}, nil
	case wasm.OpV128Const:
		return rt.Const{Kind: rt.ConstValue, Bits: binary.LittleEndian.Uint64(e.V128[:8]), Hi: binary.LittleEndian.Uint64(e.V128[8:])}, nil
	case wasm.OpGlobalGet:
		return rt.Const{Kind: rt.ConstGlobal, Index: e.Index}, nil
	case wasm.OpRefFunc:
		return rt.Const{Kind: rt.ConstFunc, Index: e.Index}, nil
	case wasm.OpRefNull:
		return rt.Const{Kind: rt.ConstNull}, nil
	}
	return rt.Const{}, &UnsupportedError{Feature: "constant expression"}
}

func limits(l wasm.Limits) rt.Limits { return rt.Limits{Min: l.Min, Max: l.Max, HasMax: l.HasMax} }

// describe builds the runtime description and the index spaces lowering needs.
func (c *compiler) describe() (*rt.ModuleDesc, error) {
	m := c.m
	d := &rt.ModuleDesc{Start: -1, RegArgs: c.regArgs}
	slots := 1
	for i := range c.types {
		t := &c.types[i]
		d.Sigs = append(d.Sigs, rt.Sig{Params: valBytes(t.Params), Results: valBytes(t.Results)})
		slots = max(slots, len(t.Params), len(t.Results))
	}
	d.Slots = slots

	var memoryImport bool
	for i := range m.Imports {
		im := &m.Imports[i]
		desc := &rt.ImportDesc{Module: im.Module, Name: im.Name}
		switch im.Kind {
		case wasm.ExternFunc:
			desc.Sig = im.Func
			d.Imports = append(d.Imports, *desc)
			c.funcSig = append(c.funcSig, im.Func)
		case wasm.ExternTable:
			d.Tables = append(d.Tables, rt.TableDesc{Import: desc, Elem: byte(im.Table.Elem), Limits: limits(im.Table.Limits)})
			c.tables = append(c.tables, im.Table.Elem)
		case wasm.ExternMemory:
			d.Memory = &rt.MemoryDesc{Import: desc, Limits: limits(im.Memory)}
			c.minMemory = uint64(im.Memory.Min) << 16
			memoryImport = true
		case wasm.ExternGlobal:
			d.Globals = append(d.Globals, rt.GlobalDesc{Import: desc, Type: byte(im.Global.Type), Mutable: im.Global.Mutable})
			c.globals = append(c.globals, im.Global)
			c.importedGlobals++
		}
	}
	c.funcSig = append(c.funcSig, m.Funcs...)
	d.FuncTypes = c.funcSig
	d.FuncOffsets = make([]uint32, len(c.funcSig))
	for i := range m.Tables {
		d.Tables = append(d.Tables, rt.TableDesc{Elem: byte(m.Tables[i].Elem), Limits: limits(m.Tables[i].Limits)})
		c.tables = append(c.tables, m.Tables[i].Elem)
	}
	if len(m.Memories) == 1 && !memoryImport {
		d.Memory = &rt.MemoryDesc{Limits: limits(m.Memories[0])}
		c.minMemory = uint64(m.Memories[0].Min) << 16
	}
	for i := range m.Globals {
		g := &m.Globals[i]
		init, err := rtConst(&g.Init)
		if err != nil {
			return nil, err
		}
		d.Globals = append(d.Globals, rt.GlobalDesc{Type: byte(g.Type.Type), Mutable: g.Type.Mutable, Init: init})
		c.globals = append(c.globals, g.Type)
	}
	for i := range m.Exports {
		e := &m.Exports[i]
		d.Exports = append(d.Exports, rt.ExportDesc{Name: e.Name, Kind: rt.ExportKind(e.Kind), Index: e.Index})
	}
	if m.Start != nil {
		d.Start = int(*m.Start)
	}
	for i := range m.Custom {
		// Emscripten's runtime lays out a dynamically linked module from it.
		if m.Custom[i].Name == "dylink.0" {
			d.Custom = append(d.Custom, rt.CustomDesc{Name: m.Custom[i].Name, Data: m.Custom[i].Data})
		}
	}
	for i := range m.Elems {
		e := &m.Elems[i]
		seg := rt.ElemDesc{Mode: rt.SegmentMode(e.Mode), Type: byte(e.Type), Table: e.Table}
		if e.Mode == wasm.SegmentActive {
			offset, err := rtConst(&e.Offset)
			if err != nil {
				return nil, err
			}
			seg.Offset = offset
		}
		for j := range e.Init {
			k, err := rtConst(&e.Init[j])
			if err != nil {
				return nil, err
			}
			seg.Init = append(seg.Init, k)
		}
		d.Elems = append(d.Elems, seg)
	}
	for i := range m.Data {
		s := &m.Data[i]
		seg := rt.DataDesc{Mode: rt.SegmentMode(s.Mode), Bytes: s.Bytes}
		if s.Mode == wasm.SegmentActive {
			offset, err := rtConst(&s.Offset)
			if err != nil {
				return nil, err
			}
			seg.Offset = offset
		}
		d.Data = append(d.Data, seg)
	}
	return d, nil
}

func valBytes(types []wasm.ValType) []byte {
	out := make([]byte, len(types))
	for i, t := range types {
		out[i] = byte(t)
	}
	return out
}

// Lowering handles every value as 64-bit words: one for a scalar or a
// reference, and two for a v128, low first, which stay adjacent on the operand
// stack, among the locals and in signatures. Both words of a v128 have type
// V128.

// words expands each v128 in types into two words.
func words(types []wasm.ValType) []wasm.ValType {
	if !slices.Contains(types, wasm.V128) {
		return types
	}
	out := make([]wasm.ValType, 0, len(types)+2)
	for _, t := range types {
		out = append(out, t)
		if t == wasm.V128 {
			out = append(out, t)
		}
	}
	return out
}

// wordTypes returns function types with each v128 as two words.
func wordTypes(types []wasm.FuncType) []wasm.FuncType {
	out := make([]wasm.FuncType, len(types))
	for i, t := range types {
		out[i] = wasm.FuncType{Params: words(t.Params), Results: words(t.Results)}
	}
	return out
}

// wordCount returns how many words a value of type t takes.
func wordCount(t wasm.ValType) int {
	if t == wasm.V128 {
		return 2
	}
	return 1
}

func width(t wasm.ValType) uint8 {
	if t == wasm.I32 || t == wasm.F32 {
		return 32
	}
	return 64
}

func scalar(t wasm.ValType) ir.Type { return ir.Scalar(width(t)) }

// patchStackAddress replaces the placeholder with a real OpStackAddress, which
// ir.ProgramBuilder cannot express because it has no way to declare areas.
func patchStackAddress(sealed *ir.SealedProgram, bytes int) (*ir.SealedProgram, error) {
	p := sealed.Clone()
	found := false
	for i := range p.Instructions {
		if p.Instructions[i].Symbol == stackSymbol {
			p.Instructions[i] = ir.Instruction{Op: ir.OpStackAddress, Bits: 64}
			found = true
		}
	}
	if !found {
		return sealed, nil
	}
	p.StackAreas = []ir.StackArea{{Bytes: bytes, Align: 8}}
	return ir.SealOwned(p)
}

// Link returns the finished image: the entry stub, the code, then the module
// description preceded by its length.
func (im *Image) Link() ([]byte, error) {
	stub, ok := entryStubs[im.Arch]
	if !ok {
		return nil, fmt.Errorf("no entry stub for %s", im.Arch)
	}
	text := append([]byte(nil), im.Text...)
	text = append(text, make([]byte, -len(text)&15)...)
	offset := uint64(len(text))
	desc := im.Desc.Marshal()
	text = binary.LittleEndian.AppendUint64(text, uint64(len(desc)))
	text = append(text, desc...)
	copy(text, stub)
	binary.LittleEndian.PutUint64(text[8:], offset)
	return text, nil
}

// entryStubs return the image's own address; the offset of the description
// follows them at byte 8.
var entryStubs = map[string][]byte{
	"arm64": {0x00, 0x00, 0x00, 0x10, 0xc0, 0x03, 0x5f, 0xd6}, // adr x0, . ; ret
	"amd64": {0x48, 0x8d, 0x05, 0xf9, 0xff, 0xff, 0xff, 0xc3}, // lea rax, [rip-7] ; ret
}

// Arches lists the architectures wao compiles for.
var Arches = []string{"amd64", "arm64"}

// tableTargets says, by defined function, whether a table could hold it: an
// element segment or a ref.func names it, or it is exported, so the host can
// hold a reference to it.
func (c *compiler) tableTargets() []bool {
	imported := c.m.ImportedFuncs()
	held := make([]bool, len(c.m.Code))
	mark := func(index uint32) {
		if def := int(index) - imported; def >= 0 && def < len(held) {
			held[def] = true
		}
	}
	for _, e := range c.m.Elems {
		for _, x := range e.Init {
			if x.Op == wasm.OpRefFunc {
				mark(x.Index)
			}
		}
	}
	for _, g := range c.m.Globals {
		if g.Init.Op == wasm.OpRefFunc {
			mark(g.Init.Index)
		}
	}
	for _, e := range c.m.Exports {
		if e.Kind == wasm.ExternFunc {
			mark(e.Index)
		}
	}
	for def := range c.m.Code {
		ops := wasm.NewOpReader(c.m.Code[def].Body)
		var in wasm.Instr
		for !ops.Done() {
			if ops.Next(&in) != nil {
				break
			}
			if in.Op == wasm.OpRefFunc {
				mark(in.Index)
			}
		}
	}
	return held
}
