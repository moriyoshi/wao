// Package rt runs compiled guest code on its own stack and services the exits
// it makes back to Go.
package rt

import "unsafe"

// Exit codes a guest passes to the exit stub.
const (
	ExitDone uintptr = iota + 1
	ExitHost
	ExitTrap
	ExitYield
	ExitMemoryGrow
	ExitMemoryCopy
	ExitMemoryFill
	// The bulk table and segment exits below carry their index immediates in
	// the exit code; see ExitCode.
	ExitMemoryInit // segment; dst, src, n
	ExitDataDrop   // segment
	ExitTableSet   // table; index, ref
	ExitTableGrow  // table; init ref, delta
	ExitTableFill  // table; index, ref, n
	ExitTableCopy  // destination and source tables; dst, src, n
	ExitTableInit  // table and segment; dst, src, n
	ExitElemDrop   // segment
)

// MaxExitImmediate is the largest index an exit code can carry.
const MaxExitImmediate = 1<<28 - 1

// ExitCode packs an exit kind with up to two index immediates.
func ExitCode(kind uintptr, x, y uint32) uintptr {
	return kind | uintptr(x)<<8 | uintptr(y)<<36
}

func exitImmediates(code uintptr) (kind uintptr, x, y uint32) {
	return code & 0xff, uint32(code>>8) & MaxExitImmediate, uint32(code>>36) & MaxExitImmediate
}

// Trap codes, passed as the first exit argument of ExitTrap.
const (
	TrapUnreachable uintptr = iota + 1
	TrapMemoryOutOfBounds
	TrapDivideByZero
	TrapIntegerOverflow
	TrapInvalidConversion
	TrapUndefinedElement
	TrapUninitializedElement
	TrapSignatureMismatch
	TrapStackExhausted
	TrapTableOutOfBounds
)

// Exec is the state of one guest stack and the Go frame that entered it.
// Generated code never reads it.
type Exec struct {
	goSP, goFP, goLR uintptr

	// sp is where the next guest activation starts, or where the suspended
	// one resumes.
	sp     uintptr
	resume uintptr
	fn     uintptr
	ctx    uintptr
	args   [7]uintptr
	ret    uintptr

	exit    uintptr
	exitCtx uintptr
	exitArg [3]uintptr
	hostRet uintptr

	// guest is nonzero while the thread runs guest code, and the
	// preemption signal may stop it: between enter's last read of the
	// Exec and the first write of the next exit (see preempt_arm64.s).
	guest uintptr
	// preempt holds the registers of a guest the preemption signal
	// interrupted, and is the stack it yields on.
	preempt [preemptWords]uintptr
}

const preemptWords = 160

// Context is the per-instance state generated code reads. Field offsets are
// part of the generated-code contract.
type Context struct {
	Exec       uintptr
	ExitFn     uintptr
	Funcs      uintptr
	StackLimit uintptr
	// G is the goroutine that last entered this instance. Instances reached
	// only through a shared table keep a dummy here and are not preempted
	// while they run.
	G       uintptr
	MemBase uintptr
	MemSize uintptr
	Globals uintptr
	Tables  uintptr
	SigIDs  uintptr
	// Slots holds arguments beyond the register count and results after the
	// first. HostSlots holds a host call's arguments and results.
	Slots     uintptr
	HostSlots uintptr
	// BrTables holds the target numbers of large br_table instructions.
	BrTables uintptr
	// FuncRefs holds each function's object, which a funcref points to.
	FuncRefs uintptr
	// Scratch is a buffer that absorbs the memory accesses guarded code makes
	// after one has gone out of bounds, before it traps.
	Scratch uintptr
	// CopyFn and FillFn implement memory.copy and memory.fill on the guest
	// stack, called through the C ABI as fn(ctx, dst, src or value, n). They
	// check bounds themselves and trap through the exit stub; an exit to Go
	// for every copy cost sqlite about 5%.
	CopyFn uintptr
	FillFn uintptr
	// InlineGlobals holds the globals of a module that has at most
	// MaxInlineGlobals, and Globals then points here. Generated code reaches
	// them from the context instead of keeping Globals in a register, which
	// it held across whole functions for the stack pointer: SQLite ran 3%
	// faster.
	InlineGlobals [MaxInlineGlobals * GlobalCellSize / 8]uint64

	owner *Instance
}

// MaxInlineGlobals is the most globals a module can have for them to live in
// its context.
const MaxInlineGlobals = 8

// TableCell is one instance's view of a table.
type TableCell struct {
	Base, Len uintptr
}

// TableEntry is one table element, and also the object a funcref value points
// to. Code is zero when the element is null. Ref is the reference the element
// holds: for a function, the address of its object, whose own Ref points to
// itself; in an externref table, the host's value.
type TableEntry struct {
	Code uintptr
	Ctx  uintptr
	Sig  uint32
	Ref  uintptr
}

// Field offsets and sizes for generated code.
const (
	OffExitFn        = unsafe.Offsetof(Context{}.ExitFn)
	OffFuncs         = unsafe.Offsetof(Context{}.Funcs)
	OffStackLimit    = unsafe.Offsetof(Context{}.StackLimit)
	OffG             = unsafe.Offsetof(Context{}.G)
	OffMemBase       = unsafe.Offsetof(Context{}.MemBase)
	OffMemSize       = unsafe.Offsetof(Context{}.MemSize)
	OffGlobals       = unsafe.Offsetof(Context{}.Globals)
	OffTables        = unsafe.Offsetof(Context{}.Tables)
	OffSigIDs        = unsafe.Offsetof(Context{}.SigIDs)
	OffSlots         = unsafe.Offsetof(Context{}.Slots)
	OffHostSlots     = unsafe.Offsetof(Context{}.HostSlots)
	OffBrTables      = unsafe.Offsetof(Context{}.BrTables)
	OffFuncRefs      = unsafe.Offsetof(Context{}.FuncRefs)
	OffScratch       = unsafe.Offsetof(Context{}.Scratch)
	OffCopyFn        = unsafe.Offsetof(Context{}.CopyFn)
	OffFillFn        = unsafe.Offsetof(Context{}.FillFn)
	OffInlineGlobals = unsafe.Offsetof(Context{}.InlineGlobals)

	SizeTableCell  = unsafe.Sizeof(TableCell{})
	OffCellLen     = unsafe.Offsetof(TableCell{}.Len)
	SizeTableEntry = unsafe.Sizeof(TableEntry{})
	OffEntryCtx    = unsafe.Offsetof(TableEntry{}.Ctx)
	OffEntrySig    = unsafe.Offsetof(TableEntry{}.Sig)
	OffEntryRef    = unsafe.Offsetof(TableEntry{}.Ref)
	// TableEntryShift is log2 of SizeTableEntry.
	TableEntryShift = 5

	// GlobalCellSize is the size of one global in the Globals area. An
	// imported global's cell holds a pointer to the exporter's cell.
	GlobalCellSize = 16
)

// Where a guest polls for preemption, it compares the word at
// G+GStackGuardOffset with StackPreempt; mostly it does not poll (see
// preempt_arm64.s). The runtime writes it during stop-the-world, when no
// goroutine could set a flag of ours, and Go's own function prologues read it
// at this compiler-fixed offset.
const (
	GStackGuardOffset         = 16
	StackPreempt      uintptr = ^uintptr(1313)
)
