//go:build linux && (arm64 || amd64)

package rt

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// Guest code leaves 32-bit memory accesses unchecked: every index plus offset
// lands in the memory's reservation, and the part beyond its size is
// inaccessible. It leaves its stack unchecked too, relying on the guard region
// below the stack (see guardBytes). faultHandler turns the resulting SIGSEGV
// into a trap when the thread was on a guest stack and the address is in a
// memory reservation or in that stack's guard region; it passes every other
// SIGSEGV to the handler installed before it.

// faultRange is an entry of the table faultHandler searches: a guest stack
// with its store's Exec, or a memory reservation with exec 0. lo is 0 in a
// free entry and is written last.
type faultRange struct {
	lo, hi, exec uintptr
}

const faultEntries = 1 << 15

var (
	// faultRanges is the address of the table, mapped outside the Go heap so
	// faultHandler never reads memory the collector may free; faultCount is
	// how many entries it searches.
	faultRanges uintptr
	faultCount  uintptr
	faultTable  []faultRange
	// goSegv is the SIGSEGV handler faultHandler passes other faults to.
	goSegv uintptr

	faultMu   sync.Mutex
	faultFree []int
	faultErr  error
	faultOnce sync.Once
)

var errFaultTableFull = errors.New("rt: too many guest stacks and memories")

// sigactiont is the kernel's struct sigaction on arm64 and amd64.
type sigactiont struct {
	handler, flags, restorer, mask uintptr
}

const (
	saSiginfo  = 0x4
	saOnstack  = 0x08000000
	saRestorer = 0x04000000
)

func faultHandler()
func faultHandlerAddr() uintptr

// installFaultHandler puts faultHandler in front of the current SIGSEGV
// handler, and the preemption handlers in front of theirs, once per process.
func installFaultHandler() error {
	faultOnce.Do(func() {
		table, err := syscall.Mmap(-1, 0, faultEntries*int(unsafe.Sizeof(faultRange{})), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
		if err != nil {
			faultErr = err
			return
		}
		faultTable = unsafe.Slice((*faultRange)(unsafe.Pointer(unsafe.SliceData(table))), faultEntries)
		faultRanges = uintptr(unsafe.Pointer(unsafe.SliceData(faultTable)))
		if faultErr = installPreemptHandlers(); faultErr != nil {
			return
		}
		faultErr = chainHandler(syscall.SIGSEGV, faultHandlerAddr(), &goSegv)
	})
	return faultErr
}

// chainHandler installs h for sig with the flags of the current handler,
// which it stores in *next first for h to pass signals on to.
func chainHandler(sig syscall.Signal, h uintptr, next *uintptr) error {
	var old sigactiont
	if _, _, e := syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), 0, uintptr(unsafe.Pointer(&old)), 8, 0, 0); e != 0 {
		return e
	}
	if old.handler <= 1 {
		// SIG_DFL or SIG_IGN: the Go runtime always installs its own.
		return ErrUnsupportedPlatform
	}
	*next = old.handler
	act := old
	act.handler = h
	act.flags |= saSiginfo | saOnstack
	if _, _, e := syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(sig), uintptr(unsafe.Pointer(&act)), 0, 8, 0, 0); e != 0 {
		return e
	}
	return nil
}

// addFaultRange registers [lo, hi) and returns its entry.
func addFaultRange(lo, hi, exec uintptr) (int, error) {
	if err := installFaultHandler(); err != nil {
		return -1, err
	}
	faultMu.Lock()
	defer faultMu.Unlock()
	var i int
	if n := len(faultFree); n != 0 {
		i = faultFree[n-1]
		faultFree = faultFree[:n-1]
	} else {
		if faultCount == faultEntries {
			return -1, errFaultTableFull
		}
		i = int(faultCount)
	}
	e := faultEntry(i)
	atomic.StoreUintptr(&e.exec, exec)
	atomic.StoreUintptr(&e.hi, hi)
	atomic.StoreUintptr(&e.lo, lo)
	if uintptr(i) == faultCount {
		atomic.StoreUintptr(&faultCount, faultCount+1)
	}
	return i, nil
}

func removeFaultRange(i int) {
	if i < 0 {
		return
	}
	faultMu.Lock()
	defer faultMu.Unlock()
	atomic.StoreUintptr(&faultEntry(i).lo, 0)
	faultFree = append(faultFree, i)
}

func faultEntry(i int) *faultRange { return &faultTable[i] }
