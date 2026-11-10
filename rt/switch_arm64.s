//go:build linux

#include "textflag.h"
#include "go_asm.h"

// Size of the frame the exit stub leaves on the guest stack:
//   0 X19 X20,  16 X21 X22,  32 X23 X24,  48 X25 X26,  64 X27 X29,  80 X30 -,
//  96 F8 F9,  112 F10 F11,  128 F12 F13,  144 F14 F15
#define EXIT_FRAME 160

// R28 (g) is never touched: Go's signal trampoline trusts it in non-cgo
// binaries while guest code runs. Code the guest calls must not load a Go
// global as MOVD sym(SB): the assembler goes through R27, which the C ABI
// preserves.

// func enter(e *Exec)
TEXT ·enter(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	e+0(FP), R19
	MOVD	RSP, R1
	MOVD	R1, Exec_goSP(R19)
	MOVD	R29, Exec_goFP(R19)
	MOVD	R30, Exec_goLR(R19)
	MOVD	Exec_ctx(R19), R0
	MOVD	Exec_sp(R19), R1
	MOVD	Exec_resume(R19), R2
	CBNZ	R2, resume

	MOVD	g, Context_G(R0)
	MOVD	R1, RSP
	MOVD	ZR, R29
	MOVD	Exec_fn(R19), R16
	MOVD	(Exec_args+0)(R19), R1
	MOVD	(Exec_args+8)(R19), R2
	MOVD	(Exec_args+16)(R19), R3
	MOVD	(Exec_args+24)(R19), R4
	MOVD	(Exec_args+32)(R19), R5
	MOVD	(Exec_args+40)(R19), R6
	MOVD	(Exec_args+48)(R19), R7
	MOVD	$1, R9
	MOVD	R9, Exec_guest(R19)
	BL	(R16)

	// The guest returned; R19 is callee-saved under the C ABI.
	MOVD	ZR, Exec_guest(R19)
	MOVD	R0, Exec_ret(R19)
	MOVD	$1, R1
	MOVD	R1, Exec_exit(R19)
	MOVD	Exec_goSP(R19), R1
	MOVD	R1, RSP
	MOVD	Exec_goFP(R19), R29
	MOVD	Exec_goLR(R19), R30
	RET

resume:
	MOVD	R1, RSP
	MOVD	Exec_hostRet(R19), R2
	MOVD	$1, R3
	MOVD	R3, Exec_guest(R19)
	LDP	0(RSP), (R19, R20)
	LDP	16(RSP), (R21, R22)
	LDP	32(RSP), (R23, R24)
	LDP	48(RSP), (R25, R26)
	LDP	64(RSP), (R27, R29)
	MOVD	80(RSP), R30
	FLDPD	96(RSP), (F8, F9)
	FLDPD	112(RSP), (F10, F11)
	FLDPD	128(RSP), (F12, F13)
	FLDPD	144(RSP), (F14, F15)
	ADD	$EXIT_FRAME, R1, R1
	MOVD	R1, RSP
	MOVD	R2, R0
	RET

// exit is called by generated code through the C ABI as
// exit(ctx, code, arg0, arg1, arg2) and returns the host result when resumed.
TEXT ·exit(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	RSP, R10
	SUB	$EXIT_FRAME, R10, R10
	MOVD	R10, RSP
	STP	(R19, R20), 0(RSP)
	STP	(R21, R22), 16(RSP)
	STP	(R23, R24), 32(RSP)
	STP	(R25, R26), 48(RSP)
	STP	(R27, R29), 64(RSP)
	MOVD	R30, 80(RSP)
	FSTPD	(F8, F9), 96(RSP)
	FSTPD	(F10, F11), 112(RSP)
	FSTPD	(F12, F13), 128(RSP)
	FSTPD	(F14, F15), 144(RSP)
	MOVD	Context_Exec(R0), R9
	MOVD	ZR, Exec_guest(R9)
	MOVD	R10, Exec_sp(R9)
	MOVD	R0, Exec_exitCtx(R9)
	MOVD	R1, Exec_exit(R9)
	MOVD	R2, (Exec_exitArg+0)(R9)
	MOVD	R3, (Exec_exitArg+8)(R9)
	MOVD	R4, (Exec_exitArg+16)(R9)
	MOVD	Exec_goSP(R9), R1
	MOVD	R1, RSP
	MOVD	Exec_goFP(R9), R29
	MOVD	Exec_goLR(R9), R30
	RET

// hostFunc is the code of every function NewFunc makes. It moves the register
// arguments to the host slots and becomes a host-call exit; the exit stub
// returns straight to the guest caller with the result.
TEXT ·hostFunc(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	Context_HostSlots(R0), R9
	STP	(R1, R2), 0(R9)
	STP	(R3, R4), 16(R9)
	STP	(R5, R6), 32(R9)
	MOVD	R7, 48(R9)
	MOVD	$const_ExitHost, R1
	MOVD	ZR, R2
	MOVD	ZR, R3
	MOVD	ZR, R4
	B	·exit(SB)

// func hostFuncAddr() uintptr
TEXT ·hostFuncAddr(SB),NOSPLIT,$0-8
	MOVD	$·hostFunc(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// func exitAddr() uintptr
TEXT ·exitAddr(SB),NOSPLIT,$0-8
	MOVD	$·exit(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// memoryCopy is called by generated code through the C ABI as
// memoryCopy(ctx, dst, src, n) for memory.copy. Past the bounds check it calls
// runtime.memmove, which uses R0 to R17 and also R27 to load a global, so R27
// is kept here.
TEXT ·memoryCopy(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	Context_MemSize(R0), R9
	ADD	R1, R3, R10
	CMP	R9, R10
	BHI	oob
	ADD	R2, R3, R10
	CMP	R9, R10
	BHI	oob
	MOVD	Context_MemBase(R0), R9
	ADD	R9, R1, R0
	ADD	R9, R2, R1
	MOVD	R3, R2
	MOVD	$·memmoveFn(SB), R16
	MOVD	(R16), R16
	STP.W	(R27, R30), -16(RSP)
	CALL	(R16)
	LDP.P	16(RSP), (R27, R30)
	RET
oob:
	B	·memoryTrap(SB)

// memoryFill is called as memoryFill(ctx, dst, value, n) for memory.fill.
// Zero fills go to runtime.memclrNoHeapPointers, which also uses R27.
TEXT ·memoryFill(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	Context_MemSize(R0), R9
	ADD	R1, R3, R10
	CMP	R9, R10
	BHI	oob
	MOVD	Context_MemBase(R0), R9
	ADD	R9, R1, R0
	ANDS	$0xff, R2, R2
	BEQ	zero
	MOVD	$0x0101010101010101, R4
	MUL	R4, R2, R2
	CMP	$16, R3
	BLO	tail
wide:
	STP.P	(R2, R2), 16(R0)
	SUB	$16, R3, R3
	CMP	$16, R3
	BHS	wide
tail:
	CBZ	R3, done
	MOVB.P	R2, 1(R0)
	SUB	$1, R3, R3
	B	tail
done:
	RET
zero:
	MOVD	R3, R1
	MOVD	$·memclrFn(SB), R16
	MOVD	(R16), R16
	STP.W	(R27, R30), -16(RSP)
	CALL	(R16)
	LDP.P	16(RSP), (R27, R30)
	RET
oob:
	B	·memoryTrap(SB)

// memoryTrap becomes the out-of-bounds trap exit of the stub's caller.
TEXT ·memoryTrap(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	$const_ExitTrap, R1
	MOVD	$const_TrapMemoryOutOfBounds, R2
	MOVD	ZR, R3
	MOVD	ZR, R4
	B	·exit(SB)

// func memoryCopyAddr() uintptr
TEXT ·memoryCopyAddr(SB),NOSPLIT,$0-8
	MOVD	$·memoryCopy(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// func memoryFillAddr() uintptr
TEXT ·memoryFillAddr(SB),NOSPLIT,$0-8
	MOVD	$·memoryFill(SB), R0
	MOVD	R0, ret+0(FP)
	RET
