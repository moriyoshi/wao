package rt

import (
	"fmt"
	"runtime"
	"unsafe"
)

const (
	// guardBytes is the inaccessible region below a guest stack. Guest code
	// does not check its stack: every frame is smaller than this region and
	// stores at its lowest address first, so going past the stack faults here,
	// and the fault handler turns that into a stack exhaustion trap.
	guardBytes = 64 << 10
	// topPad keeps the first frames away from the end of the mapping, so a
	// profiler walking guest frames cannot read past it.
	topPad = 4 << 10
	// LimitMargin is left above the guard region in Context.StackLimit, for
	// code that checks its stack itself: the largest frame such a function can
	// build before its check runs.
	LimitMargin = 64 << 10
)

var trapMessages = [...]string{
	TrapUnreachable:          "unreachable",
	TrapMemoryOutOfBounds:    "out of bounds memory access",
	TrapDivideByZero:         "integer divide by zero",
	TrapIntegerOverflow:      "integer overflow",
	TrapInvalidConversion:    "invalid conversion to integer",
	TrapUndefinedElement:     "undefined element",
	TrapUninitializedElement: "uninitialized element",
	TrapSignatureMismatch:    "indirect call type mismatch",
	TrapStackExhausted:       "call stack exhausted",
	TrapTableOutOfBounds:     "out of bounds table access",
}

// TrapError reports a guest trap.
type TrapError struct{ Code uintptr }

func (e *TrapError) Error() string {
	if int(e.Code) < len(trapMessages) && trapMessages[e.Code] != "" {
		return trapMessages[e.Code]
	}
	return fmt.Sprintf("wasm trap %d", e.Code)
}

// HostFunc services a host-call exit. A non-nil error abandons the guest
// frames of the enclosing call.
type HostFunc func(in *Instance, index, a0, a1 uintptr) (uintptr, error)

// Engine replaces native execution, for running programs under an interpreter.
type Engine func(c *Context, fn uintptr, args *[7]uintptr) (uintptr, error)

// Store owns one guest stack. Everything sharing a store runs on that stack,
// one goroutine at a time; the goroutine may migrate freely between threads.
type Store struct {
	exec       Exec
	stack      []byte
	stackLimit uintptr
	// fault is the stack's entry in the fault table.
	fault     int
	instances []*Instance
	// contexts finds the context behind an exit from another instance.
	contexts map[uintptr]*Context
	// Engine, when set, runs guest code instead of entering it natively.
	Engine Engine
	// lastObjs is the function objects funcObject last found a reference in.
	lastObjs []TableEntry
}

// NewStore maps a guest stack of stackBytes.
func NewStore(stackBytes int) (*Store, error) {
	if !native {
		return nil, ErrUnsupportedPlatform
	}
	stack, err := mapStack(stackBytes + guardBytes)
	if err != nil {
		return nil, err
	}
	if err := protectNone(stack[:guardBytes]); err != nil {
		unmap(stack)
		return nil, err
	}
	low := uintptr(unsafe.Pointer(unsafe.SliceData(stack)))
	s := &Store{stack: stack, stackLimit: low + guardBytes + LimitMargin, contexts: map[uintptr]*Context{}}
	s.exec.sp = (low + uintptr(len(stack)) - topPad) &^ 15
	if s.fault, err = addFaultRange(low, low+uintptr(len(stack)), uintptr(unsafe.Pointer(&s.exec))); err != nil {
		unmap(stack)
		return nil, err
	}
	return s, nil
}

// Close releases the guest stack and every instance's resources.
func (s *Store) Close() error {
	for _, in := range s.instances {
		in.release()
	}
	s.instances, s.lastObjs = nil, nil
	removeFaultRange(s.fault)
	return unmap(s.stack)
}

// noGoroutine stands in for a g until an instance is entered: its stack guard
// word never equals StackPreempt.
var noGoroutine [4]uintptr

// Instance is one guest instance.
type Instance struct {
	Ctx   *Context
	Store *Store
	Host  HostFunc
	// Yields counts preemption requests honoured.
	Yields int

	module  *module
	imports []FuncImport
	Memory  *Memory
	// ownsImported says release must close an imported memory.
	ownsImported bool
	tables       []*Table
	globals      []uint64
	// importedCells keeps imported globals' storage alive, since guest code
	// reaches it through an integer. Entries for defined globals are nil.
	importedCells []*uint64
	cells         []TableCell
	funcs         []uintptr
	sigIDs        []uint32
	slots         []uint64
	// funcObjs holds each function's object, which funcref values point to.
	funcObjs []TableEntry
	// elems and data hold the passive segments; dropped ones are nil.
	elems [][]uint64
	data  [][]byte
	// scratch backs Context.Scratch, sized for the widest access.
	scratch [4]uint64
}

func (s *Store) newInstance(funcs []uintptr, slots int) *Instance {
	in := &Instance{Store: s, funcs: funcs, slots: make([]uint64, 2*slots+2)}
	c := &Context{
		Exec: uintptr(unsafe.Pointer(&s.exec)), ExitFn: exitAddr(), StackLimit: s.stackLimit,
		CopyFn: memoryCopyAddr(), FillFn: memoryFillAddr(),
		G:         uintptr(unsafe.Pointer(&noGoroutine)),
		Slots:     uintptr(unsafe.Pointer(&in.slots[0])),
		HostSlots: uintptr(unsafe.Pointer(&in.slots[slots+1])),
		Scratch:   uintptr(unsafe.Pointer(&in.scratch[0])),
		owner:     in,
	}
	if len(funcs) != 0 {
		c.Funcs = uintptr(unsafe.Pointer(&funcs[0]))
	}
	in.Ctx = c
	s.instances = append(s.instances, in)
	s.contexts[uintptr(unsafe.Pointer(c))] = c
	return in
}

// NewInstance returns an instance over raw code, with no module behind it.
func (s *Store) NewInstance(funcs []uintptr, host HostFunc) *Instance {
	in := s.newInstance(funcs, 8)
	in.Host = host
	return in
}

// Call runs fn with the context as its first argument. Host functions may
// call it again; the nested activation runs below the suspended one. An i32
// or f32 argument must be zero-extended: guest code relies on it.
func (in *Instance) Call(fn uintptr, args ...uintptr) (uintptr, error) {
	var regs [7]uintptr
	copy(regs[:], args)
	return in.Store.call(in.Ctx, fn, &regs)
}

func (s *Store) call(c *Context, fn uintptr, args *[7]uintptr) (uintptr, error) {
	if s.Engine != nil {
		return s.Engine(c, fn, args)
	}
	e := &s.exec
	base := e.sp
	// A trap or a panicking host function unwinds through here too.
	defer func() { e.sp, e.resume = base, 0 }()
	e.resume = 0
	e.fn = fn
	e.ctx = uintptr(unsafe.Pointer(c))
	e.args = *args
	for {
		enter(e)
		if e.exit == ExitDone {
			return e.ret, nil
		}
		// Guest code only holds the context as an integer; recover a real
		// pointer without converting it. Exits normally come from c itself.
		exitCtx := c
		if e.exitCtx != uintptr(unsafe.Pointer(c)) {
			exitCtx = s.contexts[e.exitCtx]
		}
		r, err := HandleExit(exitCtx, e.exit, e.exitArg[0], e.exitArg[1], e.exitArg[2])
		if err != nil {
			return 0, err
		}
		e.hostRet = r
		e.resume = 1
	}
}

// HandleExit services one guest exit other than completion.
func HandleExit(c *Context, code, a0, a1, a2 uintptr) (uintptr, error) {
	in := c.owner
	switch code {
	case ExitTrap:
		return 0, &TrapError{Code: a0}
	case ExitYield:
		in.Yields++
		runtime.Gosched()
		return 0, nil
	case ExitHost:
		return in.Host(in, a0, a1, 0)
	case ExitMemoryGrow:
		return uintptr(uint32(in.Memory.Grow(uint32(a0)))), nil
	case ExitMemoryCopy:
		return 0, in.Memory.copyWithin(a0, a1, a2)
	case ExitMemoryFill:
		return 0, in.Memory.fill(a0, byte(a1), a2)
	}
	return in.bulkExit(code, uint64(a0), uint64(a1), uint64(a2))
}
