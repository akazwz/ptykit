#include "textflag.h"

// func syscall3(trap, a1, a2, a3 uintptr) (r, errno uintptr)
TEXT ·syscall3(SB),NOSPLIT,$0-48
	MOVQ	a1+8(FP), DI
	MOVQ	a2+16(FP), SI
	MOVQ	a3+24(FP), DX
	MOVQ	trap+0(FP), AX
	SYSCALL
	CMPQ	AX, $-4095
	JLS	ok
	NEGQ	AX
	MOVQ	$0, r+32(FP)
	MOVQ	AX, errno+40(FP)
	RET
ok:
	MOVQ	AX, r+32(FP)
	MOVQ	$0, errno+40(FP)
	RET
