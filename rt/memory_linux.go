//go:build linux && (arm64 || amd64)

package rt

import "unsafe"

// The memory stubs finish in the runtime's own memmove and memclr, which are
// leaf assembly that takes no frame and touches no Go state, and so run on the
// guest stack like any C function. The runtime cannot preempt them there: it
// never preempts assembly asynchronously.

//go:linkname memmove runtime.memmove
func memmove(to, from unsafe.Pointer, n uintptr)

//go:linkname memclrNoHeapPointers runtime.memclrNoHeapPointers
func memclrNoHeapPointers(ptr unsafe.Pointer, n uintptr)

// memmoveFn and memclrFn are the register-ABI entry points the stubs jump to.
var (
	memmoveFn = codeOf3(memmove)
	memclrFn  = codeOf2(memclrNoHeapPointers)
)

// A func value points to a word holding the function's code address.
func codeOf3(f func(unsafe.Pointer, unsafe.Pointer, uintptr)) uintptr {
	return **(**uintptr)(unsafe.Pointer(&f))
}

func codeOf2(f func(unsafe.Pointer, uintptr)) uintptr {
	return **(**uintptr)(unsafe.Pointer(&f))
}

// memoryCopyAddr and memoryFillAddr return the addresses of the C-ABI
// memory.copy and memory.fill stubs.
func memoryCopyAddr() uintptr

func memoryFillAddr() uintptr
