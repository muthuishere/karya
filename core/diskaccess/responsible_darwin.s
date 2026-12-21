#include "textflag.h"

TEXT libc_dlsym_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_dlsym(SB)
GLOBL	·dlsymTrampolineAddr(SB), RODATA, $8
DATA	·dlsymTrampolineAddr(SB)/8, $libc_dlsym_trampoline<>(SB)
