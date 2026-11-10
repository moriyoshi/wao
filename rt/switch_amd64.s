//go:build linux

#include "textflag.h"
#include "go_asm.h"

// The exit stub leaves the guest's callee-saved registers on the guest stack,
// below the return address into guest code: R15 R14 R13 R12 BP BX upwards.
// Signal handlers run on the signal stack, so the guest stack below SP is safe.

// func enter(e *Exec)
TEXT ·enter(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	e+0(FP), BX
	MOVQ	SP, Exec_goSP(BX)
	MOVQ	BP, Exec_goFP(BX)
	MOVQ	Exec_ctx(BX), DI
	MOVQ	Exec_sp(BX), AX
	MOVQ	Exec_resume(BX), CX
	TESTQ	CX, CX
	JNE	resume

	MOVQ	(TLS), CX
	MOVQ	CX, Context_G(DI)
	MOVQ	AX, SP
	XORL	BP, BP
	MOVQ	Exec_fn(BX), AX
	MOVQ	(Exec_args+0)(BX), SI
	MOVQ	(Exec_args+8)(BX), DX
	MOVQ	(Exec_args+16)(BX), CX
	MOVQ	(Exec_args+24)(BX), R8
	MOVQ	(Exec_args+32)(BX), R9
	MOVQ	$1, Exec_guest(BX)
	CALL	AX

	// The guest returned; BX is callee-saved under the C ABI.
	MOVQ	$0, Exec_guest(BX)
	MOVQ	AX, Exec_ret(BX)
	MOVQ	$1, Exec_exit(BX)
	MOVQ	Exec_goSP(BX), SP
	MOVQ	Exec_goFP(BX), BP
	RET

resume:
	MOVQ	Exec_hostRet(BX), R11
	MOVQ	$1, Exec_guest(BX)
	MOVQ	0(AX), R15
	MOVQ	8(AX), R14
	MOVQ	16(AX), R13
	MOVQ	24(AX), R12
	MOVQ	32(AX), BP
	MOVQ	40(AX), BX
	LEAQ	48(AX), AX
	MOVQ	AX, SP
	MOVQ	R11, AX
	RET

// exit is called by generated code through the C ABI as
// exit(ctx, code, arg0, arg1, arg2) and returns the host result when resumed.
TEXT ·exit(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	BX, -8(SP)
	MOVQ	BP, -16(SP)
	MOVQ	R12, -24(SP)
	MOVQ	R13, -32(SP)
	MOVQ	R14, -40(SP)
	MOVQ	R15, -48(SP)
	LEAQ	-48(SP), R10
	MOVQ	Context_Exec(DI), R11
	MOVQ	$0, Exec_guest(R11)
	MOVQ	R10, Exec_sp(R11)
	MOVQ	DI, Exec_exitCtx(R11)
	MOVQ	SI, Exec_exit(R11)
	MOVQ	DX, (Exec_exitArg+0)(R11)
	MOVQ	CX, (Exec_exitArg+8)(R11)
	MOVQ	R8, (Exec_exitArg+16)(R11)
	MOVQ	Exec_goSP(R11), SP
	MOVQ	Exec_goFP(R11), BP
	RET

// hostFunc is the code of every function NewFunc makes. It moves the register
// arguments to the host slots and becomes a host-call exit; the exit stub
// returns straight to the guest caller with the result.
TEXT ·hostFunc(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	Context_HostSlots(DI), R11
	MOVQ	SI, 0(R11)
	MOVQ	DX, 8(R11)
	MOVQ	CX, 16(R11)
	MOVQ	R8, 24(R11)
	MOVQ	R9, 32(R11)
	MOVQ	$const_ExitHost, SI
	XORL	DX, DX
	XORL	CX, CX
	XORL	R8, R8
	JMP	·exit(SB)

// func hostFuncAddr() uintptr
TEXT ·hostFuncAddr(SB),NOSPLIT,$0-8
	LEAQ	·hostFunc(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func exitAddr() uintptr
TEXT ·exitAddr(SB),NOSPLIT,$0-8
	LEAQ	·exit(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// memoryCopy is called by generated code through the C ABI as
// memoryCopy(ctx, dst, src, n) for memory.copy. Past the bounds check it calls
// runtime.memmove, which takes its arguments in AX, BX and CX and leaves the
// other registers the C ABI preserves alone.
TEXT ·memoryCopy(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	Context_MemSize(DI), R11
	LEAQ	(SI)(CX*1), R10
	CMPQ	R10, R11
	JHI	oob
	LEAQ	(DX)(CX*1), R10
	CMPQ	R10, R11
	JHI	oob
	MOVQ	Context_MemBase(DI), R11
	PUSHQ	BX
	LEAQ	(R11)(SI*1), AX
	LEAQ	(R11)(DX*1), BX
	MOVQ	·memmoveFn(SB), R10
	CALL	R10
	POPQ	BX
	RET
oob:
	JMP	·memoryTrap(SB)

// memoryFill is called as memoryFill(ctx, dst, value, n) for memory.fill.
TEXT ·memoryFill(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	Context_MemSize(DI), R11
	LEAQ	(SI)(CX*1), R10
	CMPQ	R10, R11
	JHI	oob
	MOVQ	Context_MemBase(DI), R11
	LEAQ	(R11)(SI*1), DI
	MOVQ	DX, AX
	REP;	STOSB
	RET
oob:
	JMP	·memoryTrap(SB)

// memoryTrap becomes the out-of-bounds trap exit of the stub's caller.
TEXT ·memoryTrap(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	$const_ExitTrap, SI
	MOVQ	$const_TrapMemoryOutOfBounds, DX
	XORL	CX, CX
	XORL	R8, R8
	JMP	·exit(SB)

// func memoryCopyAddr() uintptr
TEXT ·memoryCopyAddr(SB),NOSPLIT,$0-8
	LEAQ	·memoryCopy(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func memoryFillAddr() uintptr
TEXT ·memoryFillAddr(SB),NOSPLIT,$0-8
	LEAQ	·memoryFill(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
