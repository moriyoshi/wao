#include "textflag.h"

// func textBase() uintptr
TEXT ·textBase(SB),NOSPLIT,$16-8
	BL	wao_spike_text(SB)
	MOVD	R0, ret+0(FP)
	RET
