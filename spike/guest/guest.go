// Package guest links the Phase 0 object produced by spike/guestgen.
package guest

import (
	"encoding/binary"
	"unsafe"
)

// Function indices, matching spike/guestgen.
const (
	FnAdd = iota
	FnSpin
	FnSpinNoPoll
	FnCallHost
	FnFib
	FnRecurNone
	FnRecurStackAddr
	FnTrapDeep
	FnHoldRegs
	FnHoldFloats
	fnCount
)

func textBase() uintptr

// Funcs returns absolute entry addresses computed from the offset table in the
// object's read-only data, which follows the code.
func Funcs() []uintptr {
	base := textBase()
	offset := *(*uint64)(unsafe.Pointer(base + 8))
	rodata := unsafe.Slice((*byte)(unsafe.Pointer(base+uintptr(offset))), 4+4*fnCount)
	if n := binary.LittleEndian.Uint32(rodata); n != fnCount {
		panic("guest: object does not match this package")
	}
	funcs := make([]uintptr, fnCount)
	for i := range funcs {
		funcs[i] = base + uintptr(binary.LittleEndian.Uint32(rodata[4+4*i:]))
	}
	return funcs
}
