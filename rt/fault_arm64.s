//go:build linux

#include "textflag.h"
#include "go_asm.h"

// Offsets into the kernel's siginfo and ucontext.
#define SI_ADDR 16
#define UC_X0 184
#define UC_SP 432
#define UC_PC 440

// faultHandler is entered by the kernel as handler(sig, info, uc) on the
// signal stack. It may use any register but g: the kernel restores them all
// from uc, and Go's handler reads them from there too.
TEXT ·faultHandler(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	SI_ADDR(R1), R9
	MOVD	UC_SP(R2), R10
	MOVD	·faultRanges(SB), R11
	MOVD	·faultCount(SB), R12
	MOVD	ZR, R13
	MOVD	ZR, R14

loop:
	CBZ	R12, done
	MOVD	0(R11), R15
	MOVD	8(R11), R16
	MOVD	16(R11), R17
	CBZ	R15, next
	CBZ	R17, memory
	// A guest stack: lo <= sp < hi.
	CMP	R15, R10
	BLO	next
	CMP	R16, R10
	BHS	next
	MOVD	R17, R13
	// An address in its guard region means the stack ran out.
	CMP	R15, R9
	BLO	next
	ADD	$const_guardBytes, R15, R15
	CMP	R15, R9
	BHS	next
	MOVD	$const_TrapStackExhausted, R14
	B	next

memory:
	CMP	R15, R9
	BLO	next
	CMP	R16, R9
	BHS	next
	MOVD	$const_TrapMemoryOutOfBounds, R14

next:
	ADD	$24, R11
	SUB	$1, R12
	B	loop

done:
	CBZ	R13, forward
	CBZ	R14, forward
	MOVD	ZR, Exec_guest(R13)
	MOVD	$·faultExit(SB), R9
	MOVD	R9, UC_PC(R2)
	MOVD	R13, UC_X0(R2)
	MOVD	R14, UC_X0+8(R2)
	RET

forward:
	MOVD	·goSegv(SB), R9
	JMP	(R9)

// faultExit leaves the guest as a trap, with the store's Exec in R0 and the
// trap code in R1. The guest frames are abandoned, as for any trap; the
// second exit argument keeps the guest's frame pointer.
TEXT ·faultExit(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	R29, (Exec_exitArg+8)(R0)
	MOVD	R1, (Exec_exitArg+0)(R0)
	MOVD	$const_ExitTrap, R1
	MOVD	R1, Exec_exit(R0)
	MOVD	Exec_ctx(R0), R1
	MOVD	R1, Exec_exitCtx(R0)
	MOVD	Exec_goSP(R0), R1
	MOVD	R1, RSP
	MOVD	Exec_goFP(R0), R29
	MOVD	Exec_goLR(R0), R30
	RET

// func faultHandlerAddr() uintptr
TEXT ·faultHandlerAddr(SB),NOSPLIT,$0-8
	MOVD	$·faultHandler(SB), R0
	MOVD	R0, ret+0(FP)
	RET
