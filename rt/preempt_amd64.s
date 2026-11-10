//go:build linux

#include "textflag.h"
#include "go_asm.h"

// Guest code does not poll for preemption on amd64 either; see
// preempt_arm64.s. The saved registers here are R8 to R15, RDI, RSI, RBP,
// RBX, RDX, RAX, RCX, RSP, RIP and EFLAGS, in the ucontext's order, and the
// trampoline resumes through an INT3, after which the kernel reports RIP one
// byte past it.

// Offsets into the kernel's ucontext.
#define UC_R8 40
#define UC_RDI 104
#define UC_RSP 160
#define UC_RIP 168

#define SAVED 144
// X0 to X15, then MXCSR.
#define FP_FRAME 272

// preemptHandler is entered by the kernel as handler(sig, info, uc) for
// SIGURG on the signal stack, and passes every signal on to the handler
// installed before it.
TEXT ·preemptHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	UC_RSP(DX), R9
	MOVQ	·faultRanges(SB), R10
	MOVQ	·faultCount(SB), R11

loop:
	TESTQ	R11, R11
	JEQ	forward
	MOVQ	0(R10), R12
	MOVQ	8(R10), R13
	MOVQ	16(R10), R14
	TESTQ	R12, R12
	JEQ	next
	TESTQ	R14, R14
	JEQ	next
	CMPQ	R9, R12
	JCS	next
	CMPQ	R9, R13
	JCC	next

	// R14 is the Exec of the guest stack the thread is on. Outside guest
	// code, the thread may be in the middle of an exit or a resume, which
	// a yield would undo.
	CMPQ	Exec_guest(R14), $0
	JEQ	forward
	LEAQ	(Exec_preempt+8*const_preemptWords)(R14), R13
	ANDQ	$~15, R13
	SUBQ	$SAVED, R13
	XORL	R12, R12
copy:
	MOVQ	UC_R8(DX)(R12*8), R15
	MOVQ	R15, (R13)(R12*8)
	INCQ	R12
	CMPQ	R12, $(SAVED/8)
	JNE	copy
	MOVQ	R13, UC_RSP(DX)
	LEAQ	·preemptYield(SB), R15
	MOVQ	R15, UC_RIP(DX)
	MOVQ	Exec_ctx(R14), R15
	MOVQ	R15, UC_RDI(DX)
	JMP	forward

next:
	ADDQ	$24, R10
	DECQ	R11
	JMP	loop

forward:
	MOVQ	·goPreempt(SB), R15
	JMP	R15

// preemptYield runs on the Exec's preempt area with the saved registers just
// above SP and a context of the store in DI.
TEXT ·preemptYield(SB),NOSPLIT|NOFRAME,$0-0
	SUBQ	$FP_FRAME, SP
	MOVUPS	X0, 0(SP)
	MOVUPS	X1, 16(SP)
	MOVUPS	X2, 32(SP)
	MOVUPS	X3, 48(SP)
	MOVUPS	X4, 64(SP)
	MOVUPS	X5, 80(SP)
	MOVUPS	X6, 96(SP)
	MOVUPS	X7, 112(SP)
	MOVUPS	X8, 128(SP)
	MOVUPS	X9, 144(SP)
	MOVUPS	X10, 160(SP)
	MOVUPS	X11, 176(SP)
	MOVUPS	X12, 192(SP)
	MOVUPS	X13, 208(SP)
	MOVUPS	X14, 224(SP)
	MOVUPS	X15, 240(SP)
	STMXCSR	256(SP)
	MOVQ	$const_ExitYield, SI
	XORL	DX, DX
	XORL	CX, CX
	XORL	R8, R8
	CALL	·exit(SB)
	LDMXCSR	256(SP)
	MOVUPS	0(SP), X0
	MOVUPS	16(SP), X1
	MOVUPS	32(SP), X2
	MOVUPS	48(SP), X3
	MOVUPS	64(SP), X4
	MOVUPS	80(SP), X5
	MOVUPS	96(SP), X6
	MOVUPS	112(SP), X7
	MOVUPS	128(SP), X8
	MOVUPS	144(SP), X9
	MOVUPS	160(SP), X10
	MOVUPS	176(SP), X11
	MOVUPS	192(SP), X12
	MOVUPS	208(SP), X13
	MOVUPS	224(SP), X14
	MOVUPS	240(SP), X15
	ADDQ	$FP_FRAME, SP
	JMP	·preemptResume(SB)

TEXT ·preemptResume(SB),NOSPLIT|NOFRAME,$0-0
	BYTE	$0xCC

// resumeHandler is entered by the kernel as handler(sig, info, uc) for
// SIGTRAP. Just past preemptResume it restores the saved registers, which SP
// points at; it passes every other signal on.
TEXT ·resumeHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVQ	UC_RIP(DX), R9
	DECQ	R9
	LEAQ	·preemptResume(SB), R10
	CMPQ	R9, R10
	JNE	pass
	MOVQ	UC_RSP(DX), R13
	XORL	R12, R12
restore:
	MOVQ	(R13)(R12*8), R15
	MOVQ	R15, UC_R8(DX)(R12*8)
	INCQ	R12
	CMPQ	R12, $(SAVED/8)
	JNE	restore
	RET

pass:
	MOVQ	·goTrap(SB), R15
	JMP	R15

// func preemptHandlerAddr() uintptr
TEXT ·preemptHandlerAddr(SB),NOSPLIT,$0-8
	LEAQ	·preemptHandler(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func resumeHandlerAddr() uintptr
TEXT ·resumeHandlerAddr(SB),NOSPLIT,$0-8
	LEAQ	·resumeHandler(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
