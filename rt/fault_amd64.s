//go:build linux

#include "textflag.h"
#include "go_asm.h"

// Offsets into the kernel's siginfo and ucontext.
#define SI_ADDR 16
#define UC_RDI 104
#define UC_RSI 112
#define UC_RSP 160
#define UC_RIP 168

// faultHandler is entered by the kernel as handler(sig, info, uc) on the
// signal stack. It may use any register: the kernel restores them all from
// uc, and Go's handler reads them from there too.
TEXT ·faultHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	SI_ADDR(SI), R8
	MOVQ	UC_RSP(DX), R9
	MOVQ	·faultRanges(SB), R10
	MOVQ	·faultCount(SB), R11
	XORL	AX, AX
	XORL	CX, CX

loop:
	TESTQ	R11, R11
	JEQ	done
	MOVQ	0(R10), R12
	MOVQ	8(R10), R13
	MOVQ	16(R10), R14
	TESTQ	R12, R12
	JEQ	next
	TESTQ	R14, R14
	JEQ	memory
	// A guest stack: lo <= sp < hi.
	CMPQ	R9, R12
	JCS	next
	CMPQ	R9, R13
	JCC	next
	MOVQ	R14, AX
	// An address in its guard region means the stack ran out.
	CMPQ	R8, R12
	JCS	next
	ADDQ	$const_guardBytes, R12
	CMPQ	R8, R12
	JCC	next
	MOVQ	$const_TrapStackExhausted, CX
	JMP	next

memory:
	CMPQ	R8, R12
	JCS	next
	CMPQ	R8, R13
	JCC	next
	MOVQ	$const_TrapMemoryOutOfBounds, CX

next:
	ADDQ	$24, R10
	DECQ	R11
	JMP	loop

done:
	TESTQ	AX, AX
	JEQ	forward
	TESTQ	CX, CX
	JEQ	forward
	MOVQ	$0, Exec_guest(AX)
	LEAQ	·faultExit(SB), R8
	MOVQ	R8, UC_RIP(DX)
	MOVQ	AX, UC_RDI(DX)
	MOVQ	CX, UC_RSI(DX)
	RET

forward:
	MOVQ	·goSegv(SB), R8
	JMP	R8

// faultExit leaves the guest as a trap, with the store's Exec in DI and the
// trap code in SI. The guest frames are abandoned, as for any trap; the
// second exit argument keeps the guest's frame pointer.
TEXT ·faultExit(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	BP, (Exec_exitArg+8)(DI)
	MOVQ	$const_ExitTrap, Exec_exit(DI)
	MOVQ	SI, (Exec_exitArg+0)(DI)
	MOVQ	Exec_ctx(DI), AX
	MOVQ	AX, Exec_exitCtx(DI)
	MOVQ	Exec_goSP(DI), SP
	MOVQ	Exec_goFP(DI), BP
	RET

// func faultHandlerAddr() uintptr
TEXT ·faultHandlerAddr(SB),NOSPLIT,$0-8
	LEAQ	·faultHandler(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
