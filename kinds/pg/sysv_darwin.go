//go:build darwin

package pg

import (
	"fmt"
	_ "unsafe" // go:linkname

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// semget and semctl through libSystem, by the trampolines Go's syscall
// package uses, so the package builds without cgo (as platform/darwin).

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err unix.Errno)

var libc_semget_trampoline_addr uintptr

//go:cgo_import_dynamic libc_semget semget "/usr/lib/libSystem.B.dylib"

var libc_semctl_trampoline_addr uintptr

//go:cgo_import_dynamic libc_semctl semctl "/usr/lib/libSystem.B.dylib"

// From <sys/sem.h>. semctl is variadic; GETPID, GETVAL and IPC_RMID take no
// fourth argument, so only the three fixed ones are passed.
const (
	semGetPID = 4
	semGetVal = 5
	ipcRmID   = 0
	// pgSemaMagic is the value PostgreSQL sets on the last semaphore of each
	// set it makes (PGSemaMagic in src/backend/port/sysv_sema.c); that
	// semaphore's sempid is its postmaster's.
	pgSemaMagic = 537
	// maxSems bounds the scan of a set's semaphores; PostgreSQL makes 20.
	maxSems = 256
	// maxSets bounds the scan of keys above the inode.
	maxSets = 256
)

func semget(key int64, nsems, flags int) (int64, bool) {
	r, _, _ := syscall_syscall6(libc_semget_trampoline_addr, uintptr(int32(key)), uintptr(nsems), uintptr(flags), 0, 0, 0)
	id := int32(r)
	return int64(id), id >= 0
}

func semctl(id int64, num, cmd int) (int, unix.Errno) {
	r, _, e := syscall_syscall6(libc_semctl_trampoline_addr, uintptr(id), uintptr(num), uintptr(cmd), 0, 0, 0)
	if int32(r) < 0 {
		return -1, e
	}
	return int(int32(r)), 0
}

// creator is the pid that last set the set's PostgreSQL marker, the last
// semaphore holding pgSemaMagic; false for a set that is not PostgreSQL's
// or that this user cannot read.
func creator(id int64) (int, bool) {
	last := -1
	for i := 0; i < maxSems; i++ {
		if _, e := semctl(id, i, semGetVal); e != 0 {
			break
		}
		last = i
	}
	if last < 0 {
		return 0, false
	}
	if v, _ := semctl(id, last, semGetVal); v != pgSemaMagic {
		return 0, false
	}
	pid, e := semctl(id, last, semGetPID)
	return pid, e == 0
}

// setsOf is pid's semaphore sets: PostgreSQL tries keys upward from
// inode+1 and skips one another cluster holds, so every key from inode+1 to
// its last set exists. The scan stops at the first absent key.
func setsOf(ino int64, pid int) ([]core.SysVID, error) {
	var ids []core.SysVID
	for k := ino + 1; k <= ino+maxSets; k++ {
		id, ok := semget(k, 0, 0)
		if !ok {
			return ids, nil
		}
		if c, ok := creator(id); ok && c == pid {
			ids = append(ids, core.SysVID{Kind: 's', Key: k, ID: id})
		}
	}
	return ids, fmt.Errorf("semaphore keys above inode %d run past %d sets", ino, maxSets)
}

// removeSet removes a recorded set if its key still names its id and pid
// last set its marker.
func removeSet(s core.SysVID, pid int) (bool, error) {
	id, ok := semget(s.Key, 0, 0)
	if !ok || id != s.ID {
		return false, nil
	}
	if c, ok := creator(id); !ok || c != pid {
		return false, nil
	}
	if _, e := semctl(id, 0, ipcRmID); e != 0 {
		return false, fmt.Errorf("semaphore set %d: %w", id, e)
	}
	return true, nil
}
