//go:build linux

#include "textflag.h"
#include "go_asm.h"

// Guest code does not poll for preemption on arm64. When the runtime signals
// a thread to preempt it, preemptHandler finds the thread on a guest stack,
// saves its registers in its store's Exec, and makes it continue in
// preemptYield instead, which saves the FP registers and yields through the
// exit stub like any other exit. It does so only while Exec.guest is set, so
// never in the part of enter, exit or faultExit that reads or writes the
// Exec. Once resumed, preemptYield restores the FP registers and executes the
// BRK at preemptResume, where resumeHandler puts back the rest from the saved
// copy, PC and SP included. No register needs to be free at any point of the
// guest, and nothing is written to its stack.

// Offsets into the kernel's ucontext.
#define UC_X0 184
#define UC_SP 432
#define UC_PC 440

// The saved registers: x0 to x30, sp, pc and pstate, as in the ucontext.
#define SAVED 272
// The FP and SIMD registers, then FPSR and FPCR.
#define FP_FRAME 528

// preemptHandler is entered by the kernel as handler(sig, info, uc) for
// SIGURG on the signal stack, and passes every signal on to the handler
// installed before it.
TEXT ·preemptHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	UC_SP(R2), R10
	MOVD	·faultRanges(SB), R11
	MOVD	·faultCount(SB), R12

loop:
	CBZ	R12, forward
	MOVD	0(R11), R15
	MOVD	8(R11), R16
	MOVD	16(R11), R17
	CBZ	R15, next
	CBZ	R17, next
	CMP	R15, R10
	BLO	next
	CMP	R16, R10
	BHS	next

	// R17 is the Exec of the guest stack the thread is on. Outside guest
	// code, the thread may be in the middle of an exit or a resume, which
	// a yield would undo.
	MOVD	Exec_guest(R17), R9
	CBZ	R9, forward
	ADD	$(Exec_preempt+8*const_preemptWords), R17, R13
	AND	$~15, R13, R13
	SUB	$SAVED, R13, R13
	MOVD	$UC_X0, R9
	ADD	R2, R9, R9
	MOVD	R13, R10
	MOVD	$(SAVED/16), R12
copy:
	LDP.P	16(R9), (R14, R15)
	STP.P	(R14, R15), 16(R10)
	SUB	$1, R12
	CBNZ	R12, copy
	MOVD	R13, UC_SP(R2)
	MOVD	$·preemptYield(SB), R9
	MOVD	R9, UC_PC(R2)
	MOVD	Exec_ctx(R17), R9
	MOVD	R9, UC_X0(R2)
	B	forward

next:
	ADD	$24, R11
	SUB	$1, R12
	B	loop

forward:
	MOVD	·goPreempt(SB), R9
	JMP	(R9)

// preemptYield runs on the Exec's preempt area with the saved registers just
// above SP and a context of the store in R0.
TEXT ·preemptYield(SB),NOSPLIT|NOFRAME,$0-0
	SUB	$FP_FRAME, RSP
	FSTPQ	(F0, F1), 0(RSP)
	FSTPQ	(F2, F3), 32(RSP)
	FSTPQ	(F4, F5), 64(RSP)
	FSTPQ	(F6, F7), 96(RSP)
	FSTPQ	(F8, F9), 128(RSP)
	FSTPQ	(F10, F11), 160(RSP)
	FSTPQ	(F12, F13), 192(RSP)
	FSTPQ	(F14, F15), 224(RSP)
	FSTPQ	(F16, F17), 256(RSP)
	FSTPQ	(F18, F19), 288(RSP)
	FSTPQ	(F20, F21), 320(RSP)
	FSTPQ	(F22, F23), 352(RSP)
	FSTPQ	(F24, F25), 384(RSP)
	FSTPQ	(F26, F27), 416(RSP)
	FSTPQ	(F28, F29), 448(RSP)
	FSTPQ	(F30, F31), 480(RSP)
	MRS	FPSR, R9
	MRS	FPCR, R10
	STP	(R9, R10), 512(RSP)
	MOVD	$const_ExitYield, R1
	MOVD	ZR, R2
	MOVD	ZR, R3
	MOVD	ZR, R4
	BL	·exit(SB)
	LDP	512(RSP), (R9, R10)
	MSR	R9, FPSR
	MSR	R10, FPCR
	FLDPQ	0(RSP), (F0, F1)
	FLDPQ	32(RSP), (F2, F3)
	FLDPQ	64(RSP), (F4, F5)
	FLDPQ	96(RSP), (F6, F7)
	FLDPQ	128(RSP), (F8, F9)
	FLDPQ	160(RSP), (F10, F11)
	FLDPQ	192(RSP), (F12, F13)
	FLDPQ	224(RSP), (F14, F15)
	FLDPQ	256(RSP), (F16, F17)
	FLDPQ	288(RSP), (F18, F19)
	FLDPQ	320(RSP), (F20, F21)
	FLDPQ	352(RSP), (F22, F23)
	FLDPQ	384(RSP), (F24, F25)
	FLDPQ	416(RSP), (F26, F27)
	FLDPQ	448(RSP), (F28, F29)
	FLDPQ	480(RSP), (F30, F31)
	ADD	$FP_FRAME, RSP
	B	·preemptResume(SB)

TEXT ·preemptResume(SB),NOSPLIT|NOFRAME,$0-0
	BRK	$0

// resumeHandler is entered by the kernel as handler(sig, info, uc) for
// SIGTRAP. At preemptResume it restores the saved registers, which SP points
// at; it passes every other signal on.
TEXT ·resumeHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	UC_PC(R2), R9
	MOVD	$·preemptResume(SB), R10
	CMP	R10, R9
	BNE	pass
	MOVD	UC_SP(R2), R9
	MOVD	$UC_X0, R10
	ADD	R2, R10, R10
	MOVD	$(SAVED/16), R12
restore:
	LDP.P	16(R9), (R14, R15)
	STP.P	(R14, R15), 16(R10)
	SUB	$1, R12
	CBNZ	R12, restore
	RET

pass:
	MOVD	·goTrap(SB), R9
	JMP	(R9)

// func preemptHandlerAddr() uintptr
TEXT ·preemptHandlerAddr(SB),NOSPLIT,$0-8
	MOVD	$·preemptHandler(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// func resumeHandlerAddr() uintptr
TEXT ·resumeHandlerAddr(SB),NOSPLIT,$0-8
	MOVD	$·resumeHandler(SB), R0
	MOVD	R0, ret+0(FP)
	RET
