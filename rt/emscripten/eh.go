package emscripten

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/moriyoshi/wao/rt"
)

// Emscripten implements setjmp/longjmp and C++ exceptions without Wasm
// exception handling: a call that may unwind goes through an invoke_*
// import, and a longjmp or throw unwinds the guest by returning an error from
// an import. The guest frames between the throw and the nearest invoke_* are
// abandoned with the activation that runs them, so the number of guest frames
// dropped always matches the number of nested calls unwound. Code that never
// throws pays nothing.

// ErrLongjmp reports a longjmp that left the module: no setjmp in the guest's
// active frames took it. A host calling an export that ends its work with a
// longjmp sees it.
var ErrLongjmp = errors.New("emscripten: longjmp out of the module")

// CppException is a C++ exception that left the module: no catch clause in
// the guest's active frames took it. Ptr is the thrown object's address.
type CppException struct {
	Ptr uint32
	// catchable is false when the module was built without -fexceptions, so
	// that no invoke_* catches it, as in the glue.
	catchable bool
}

func (e *CppException) Error() string {
	if !e.catchable {
		return "uncaught C++ exception: the module was built without exception catching (-fexceptions)"
	}
	return fmt.Sprintf("uncaught C++ exception (object at %#x)", e.Ptr)
}

// unwinds reports whether err is a longjmp or exception that invoke_* takes.
func unwinds(err error) bool {
	if errors.Is(err, ErrLongjmp) {
		return true
	}
	var e *CppException
	return errors.As(err, &e) && e.catchable
}

// exceptions is the glue's bookkeeping for C++ exceptions in flight.
type exceptions struct {
	// catching says the module was built to catch exceptions.
	catching bool
	// last is the exception being thrown, or 0.
	last uint32
	// caught holds the exceptions whose catch clauses are running.
	caught   []uint32
	uncaught int32
	tempRet0 uint32
}

// The layout of libc++abi's __cxa_exception, which sits before the thrown
// object, on wasm32.
const (
	cxaSize          = 24
	cxaType          = 4
	cxaDestructor    = 8
	cxaCaught        = 12
	cxaRethrown      = 13
	cxaAdjustedPtr   = 16
	findMatchPrefix  = "__cxa_find_matching_catch_"
	invokePrefix     = "invoke_"
	maxDynamicParams = 64
)

// dynamicBuiltin returns the import families named by their signature.
func dynamicBuiltin(name string) (builtin, bool) {
	switch {
	case strings.HasPrefix(name, invokePrefix):
		sig := name[len(invokePrefix):]
		if !validSig(sig) {
			return builtin{}, false
		}
		return invoke(sig), true
	case strings.HasPrefix(name, findMatchPrefix):
		n, err := strconv.Atoi(name[len(findMatchPrefix):])
		if err != nil || n < 2 || n-2 > maxDynamicParams {
			return builtin{}, false
		}
		return plain("p"+strings.Repeat("p", n-2), findMatchingCatch), true
	}
	return builtin{}, false
}

func validSig(sig string) bool {
	if len(sig) == 0 || len(sig) > maxDynamicParams+1 {
		return false
	}
	for i := 0; i < len(sig); i++ {
		switch sig[i] {
		case 'i', 'j', 'f', 'd', 'p':
		case 'v':
			if i != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// invoke implements invoke_<sig>(index, args...): call the function in the
// table and, if it longjmps or throws, restore the C stack and record the
// unwind with setThrew so the caller's landing code runs.
func invoke(sig string) builtin {
	callee := parseSig(sig)
	return plain(sig[:1]+"i"+sig[1:], func(m *Module, a []uint64) (uint64, error) {
		sp, err := m.stackSave()
		if err != nil {
			return 0, err
		}
		r, err := m.table.Call(uint32(a[0]), callee, a[1:])
		if err == nil {
			if len(r) != 0 {
				return r[0], nil
			}
			return 0, nil
		}
		if !unwinds(err) {
			return 0, err
		}
		if err := m.stackRestore(sp); err != nil {
			return 0, err
		}
		return 0, m.setThrew(1, 0)
	})
}

func throwLongjmp(*Module, []uint64) (uint64, error) { return 0, ErrLongjmp }

// emscriptenLongjmp is the glue's own longjmp in modules that import it.
func emscriptenLongjmp(m *Module, a []uint64) (uint64, error) {
	value := uint32(a[1])
	if value == 0 {
		value = 1
	}
	if err := m.setThrew(uint32(a[0]), value); err != nil {
		return 0, err
	}
	return 0, ErrLongjmp
}

func (m *Module) setThrew(threw, value uint32) error {
	_, err := m.callExport("setThrew", uint64(threw), uint64(value))
	return err
}

func (m *Module) setTempRet0(v uint32) error {
	if _, ok := m.export("_emscripten_tempret_set"); ok {
		_, err := m.callExport("_emscripten_tempret_set", uint64(v))
		return err
	}
	m.eh.tempRet0 = v
	return nil
}

// throw starts unwinding with the exception at ptr.
func (m *Module) throw(ptr uint32) error {
	if m.eh.catching {
		if _, err := m.callExport("__cxa_increment_exception_refcount", uint64(ptr)); err != nil {
			return err
		}
		m.eh.last = ptr
	}
	m.eh.uncaught++
	return &CppException{Ptr: ptr, catchable: m.eh.catching}
}

func cxaThrow(m *Module, a []uint64) (uint64, error) {
	ptr := uint32(a[0])
	info := ptr - cxaSize
	m.putU32(info+cxaAdjustedPtr, 0)
	m.putU32(info+cxaType, uint32(a[1]))
	m.putU32(info+cxaDestructor, uint32(a[2]))
	return 0, m.throw(ptr)
}

// rethrown marks the exception at ptr as thrown again.
func (m *Module) rethrown(ptr uint32) {
	info := ptr - cxaSize
	m.mem(info+cxaRethrown, 1)[0] = 1
	m.mem(info+cxaCaught, 1)[0] = 0
}

func cxaRethrow(m *Module, _ []uint64) (uint64, error) {
	if len(m.eh.caught) == 0 {
		return 0, &AbortError{Message: "no exception to throw"}
	}
	ptr := m.eh.caught[len(m.eh.caught)-1]
	m.rethrown(ptr)
	return 0, m.throw(ptr)
}

func cxaRethrowPrimary(m *Module, a []uint64) (uint64, error) {
	ptr := uint32(a[0])
	if ptr == 0 {
		return 0, nil
	}
	m.rethrown(ptr)
	return 0, m.throw(ptr)
}

func cxaBeginCatch(m *Module, a []uint64) (uint64, error) {
	ptr := uint32(a[0])
	info := ptr - cxaSize
	if caught := m.mem(info+cxaCaught, 1); caught[0] == 0 {
		caught[0] = 1
		m.eh.uncaught--
	}
	m.mem(info+cxaRethrown, 1)[0] = 0
	m.eh.caught = append(m.eh.caught, ptr)
	return m.callExport("__cxa_get_exception_ptr", uint64(ptr))
}

func cxaEndCatch(m *Module, _ []uint64) (uint64, error) {
	if err := m.setThrew(0, 0); err != nil {
		return 0, err
	}
	if len(m.eh.caught) == 0 {
		return 0, &AbortError{Message: "__cxa_end_catch without a catch"}
	}
	ptr := m.eh.caught[len(m.eh.caught)-1]
	m.eh.caught = m.eh.caught[:len(m.eh.caught)-1]
	if _, err := m.callExport("__cxa_decrement_exception_refcount", uint64(ptr)); err != nil {
		return 0, err
	}
	m.eh.last = 0
	return 0, nil
}

func cxaCurrentPrimary(m *Module, _ []uint64) (uint64, error) {
	if len(m.eh.caught) == 0 {
		return 0, nil
	}
	ptr := m.eh.caught[len(m.eh.caught)-1]
	if _, err := m.callExport("__cxa_increment_exception_refcount", uint64(ptr)); err != nil {
		return 0, err
	}
	return uint64(ptr), nil
}

func cxaCurrentType(m *Module, _ []uint64) (uint64, error) {
	if len(m.eh.caught) == 0 {
		return 0, nil
	}
	return uint64(m.getU32(m.eh.caught[len(m.eh.caught)-1] - cxaSize + cxaType)), nil
}

// findMatchingCatch picks the first of a landing pad's catch types the thrown
// exception matches, which it returns in tempRet0 along with the exception.
func findMatchingCatch(m *Module, a []uint64) (uint64, error) {
	thrown := m.eh.last
	if thrown == 0 {
		return 0, m.setTempRet0(0)
	}
	info := thrown - cxaSize
	m.putU32(info+cxaAdjustedPtr, thrown)
	thrownType := m.getU32(info + cxaType)
	if thrownType == 0 {
		return uint64(thrown), m.setTempRet0(0)
	}
	for _, v := range a {
		caughtType := uint32(v)
		if caughtType == 0 || caughtType == thrownType {
			break
		}
		r, err := m.callExport("__cxa_can_catch", uint64(caughtType), uint64(thrownType), uint64(info+cxaAdjustedPtr))
		if err != nil {
			return 0, err
		}
		if uint32(r) != 0 {
			return uint64(thrown), m.setTempRet0(caughtType)
		}
	}
	return uint64(thrown), m.setTempRet0(thrownType)
}

func resumeException(m *Module, a []uint64) (uint64, error) {
	if m.eh.last == 0 {
		m.eh.last = uint32(a[0])
	}
	return 0, &CppException{Ptr: m.eh.last, catchable: m.eh.catching}
}

func callUnexpected(*Module, []uint64) (uint64, error) {
	return 0, &AbortError{Message: "Unexpected exception thrown, this is not properly supported - aborting"}
}

func init() {
	for name, b := range map[string]builtin{
		"_emscripten_throw_longjmp":       plain("v", throwLongjmp),
		"emscripten_longjmp":              plain("vpi", emscriptenLongjmp),
		"__cxa_throw":                     plain("vppp", cxaThrow),
		"__cxa_rethrow":                   plain("v", cxaRethrow),
		"__cxa_rethrow_primary_exception": plain("vp", cxaRethrowPrimary),
		"__cxa_begin_catch":               plain("pp", cxaBeginCatch),
		"__cxa_end_catch":                 plain("v", cxaEndCatch),
		"__cxa_uncaught_exceptions":       plain("i", func(m *Module, _ []uint64) (uint64, error) { return uint64(uint32(m.eh.uncaught)), nil }),
		"__cxa_current_primary_exception": plain("p", cxaCurrentPrimary),
		"__cxa_current_exception_type":    plain("p", cxaCurrentType),
		"__cxa_call_unexpected":           plain("vp", callUnexpected),
		"__resumeException":               plain("vp", resumeException),
		"llvm_eh_typeid_for":              plain("ip", func(_ *Module, a []uint64) (uint64, error) { return a[0], nil }),
		"getTempRet0":                     plain("i", func(m *Module, _ []uint64) (uint64, error) { return uint64(m.eh.tempRet0), nil }),
		"setTempRet0":                     plain("vi", func(m *Module, a []uint64) (uint64, error) { m.eh.tempRet0 = uint32(a[0]); return 0, nil }),
		"__call_sighandler":               plain("vpi", callSighandler),
	} {
		builtins[moduleEnv+"."+name] = b
	}
}

// callSighandler runs a signal handler the guest raised for itself.
func callSighandler(m *Module, a []uint64) (uint64, error) {
	_, err := m.table.Call(uint32(a[0]), rt.Sig{Params: []byte{rt.I32}}, a[1:2])
	return 0, err
}

// catchesExceptions reports whether a module was built with -fexceptions: its
// landing pads import the glue's catch matching.
func catchesExceptions(d *rt.ModuleDesc) bool {
	for i := range d.Imports {
		name := d.Imports[i].Name
		if d.Imports[i].Module == moduleEnv && (strings.HasPrefix(name, findMatchPrefix) || name == "__cxa_begin_catch") {
			return true
		}
	}
	return false
}
