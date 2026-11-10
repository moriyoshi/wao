//go:build linux

package rt

const native = true

// The entry size must be exactly 1<<TableEntryShift.
var (
	_ [SizeTableEntry - 1<<TableEntryShift]struct{}
	_ [1<<TableEntryShift - SizeTableEntry]struct{}
)

// enter starts or resumes guest code on the guest stack. It returns when the
// guest finishes or calls the exit stub.
//
//go:noescape
func enter(e *Exec)

// exitAddr returns the address of the C-ABI exit stub generated code calls.
func exitAddr() uintptr

// hostFuncAddr returns the address of the code shared by NewFunc functions.
func hostFuncAddr() uintptr

// regArgs is how many arguments after the context travel in registers: RSI,
// RDX, RCX, R8 and R9 under the System V ABI.
const regArgs = 5
