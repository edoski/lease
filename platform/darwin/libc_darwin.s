//go:build darwin

#include "textflag.h"

TEXT libc_proc_pidinfo_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_proc_pidinfo(SB)
GLOBL	·libc_proc_pidinfo_trampoline_addr(SB), RODATA, $8
DATA	·libc_proc_pidinfo_trampoline_addr(SB)/8, $libc_proc_pidinfo_trampoline<>(SB)

TEXT libc_proc_pidfdinfo_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_proc_pidfdinfo(SB)
GLOBL	·libc_proc_pidfdinfo_trampoline_addr(SB), RODATA, $8
DATA	·libc_proc_pidfdinfo_trampoline_addr(SB)/8, $libc_proc_pidfdinfo_trampoline<>(SB)

TEXT libc_proc_pidpath_audittoken_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_proc_pidpath_audittoken(SB)
GLOBL	·libc_proc_pidpath_audittoken_trampoline_addr(SB), RODATA, $8
DATA	·libc_proc_pidpath_audittoken_trampoline_addr(SB)/8, $libc_proc_pidpath_audittoken_trampoline<>(SB)

TEXT libc_semget_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_semget(SB)
GLOBL	·libc_semget_trampoline_addr(SB), RODATA, $8
DATA	·libc_semget_trampoline_addr(SB)/8, $libc_semget_trampoline<>(SB)

TEXT libc_semctl_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_semctl(SB)
GLOBL	·libc_semctl_trampoline_addr(SB), RODATA, $8
DATA	·libc_semctl_trampoline_addr(SB)/8, $libc_semctl_trampoline<>(SB)
