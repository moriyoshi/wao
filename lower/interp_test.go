package lower

import (
	"sync"
	"testing"
	"unsafe"

	"github.com/moriyoshi/nyanjit/instrument/irinterp"
	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/rt"
)

// interpreted runs compiled modules under nyanjit's reference interpreter, as
// a second engine for the spec suite. Code addresses are synthetic: the high
// bits select the module and the low bits are the image offset.
type interpreted struct {
	mu      sync.Mutex
	modules []map[uint32]*ir.SealedProgram
	depth   int
}

const (
	interpBase   = uint64(0x7000) << 32
	interpShift  = 32
	interpLimit  = 3000
	interpMaxStp = 1 << 30
)

func (e *interpreted) add(image *Image) uintptr {
	e.mu.Lock()
	defer e.mu.Unlock()
	byOffset := make(map[uint32]*ir.SealedProgram, len(image.Programs))
	for i, p := range image.Programs {
		byOffset[image.Desc.FuncOffsets[i]] = p
	}
	e.modules = append(e.modules, byOffset)
	return uintptr(interpBase + uint64(len(e.modules)-1)<<interpShift)
}

func (e *interpreted) program(fn uint64) *ir.SealedProgram {
	return e.modules[(fn-interpBase)>>interpShift][uint32(fn)]
}

func (e *interpreted) run(fn uint64, args []uint64) (uint64, error) {
	e.depth++
	defer func() { e.depth-- }()
	if e.depth > interpLimit {
		return 0, &rt.TrapError{Code: rt.TrapStackExhausted}
	}
	result, err := irinterp.Run(e.program(fn), args, &irinterp.Options{Call: e.call, MaxSteps: interpMaxStp})
	return result.Lo, err
}

func (e *interpreted) call(c irinterp.Call) (uint64, error) {
	ctx := (*rt.Context)(unsafe.Pointer(uintptr(c.Args[0])))
	switch uintptr(c.Target) {
	case ctx.ExitFn:
		r, err := rt.HandleExit(ctx, uintptr(c.Args[1]), uintptr(c.Args[2]), uintptr(c.Args[3]), uintptr(c.Args[4]))
		return uint64(r), err
	case ctx.CopyFn:
		_, err := rt.HandleExit(ctx, rt.ExitMemoryCopy, uintptr(c.Args[1]), uintptr(c.Args[2]), uintptr(c.Args[3]))
		return 0, err
	case ctx.FillFn:
		_, err := rt.HandleExit(ctx, rt.ExitMemoryFill, uintptr(c.Args[1]), uintptr(c.Args[2]), uintptr(c.Args[3]))
		return 0, err
	}
	return e.run(c.Target, c.Args)
}

// engine is the rt.Store hook. The stack limit is disabled because the
// interpreter's stack areas are not on the guest stack; depth bounds recursion.
func (e *interpreted) engine(c *rt.Context, fn uintptr, args *[7]uintptr) (uintptr, error) {
	c.StackLimit = 0
	program := e.program(uint64(fn))
	words := make([]uint64, program.Arity())
	words[0] = uint64(uintptr(unsafe.Pointer(c)))
	for i := 1; i < len(words); i++ {
		words[i] = uint64(args[i-1])
	}
	r, err := e.run(uint64(fn), words)
	return uintptr(r), err
}

func TestSpecSuiteInterpreter(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	runSuite(t, Options{KeepPrograms: true, interpret: true})
}
