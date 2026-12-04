//go:build darwin

package darwin

import (
	"encoding/binary"
	"unsafe" // and go:linkname

	"golang.org/x/sys/unix"
)

// libproc and SysV semaphores through libSystem, by the trampolines Go's
// own syscall package and x/sys/unix use, so the darwin backend and the pg
// kind build without cgo. x/sys/unix has no semget or semctl on darwin.

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err unix.Errno)

var libc_proc_pidinfo_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pidinfo proc_pidinfo "/usr/lib/libSystem.B.dylib"

var libc_proc_pidfdinfo_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pidfdinfo proc_pidfdinfo "/usr/lib/libSystem.B.dylib"

var libc_proc_pidpath_audittoken_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pidpath_audittoken proc_pidpath_audittoken "/usr/lib/libSystem.B.dylib"

var libc_semget_trampoline_addr uintptr

//go:cgo_import_dynamic libc_semget semget "/usr/lib/libSystem.B.dylib"

var libc_semctl_trampoline_addr uintptr

//go:cgo_import_dynamic libc_semctl semctl "/usr/lib/libSystem.B.dylib"

// Semget is semget(2): the id of the semaphore set of key, made with nsems
// semaphores when flags say IPC_CREAT; false when there is none.
func Semget(key int64, nsems, flags int) (int64, bool) {
	r, _, _ := syscall_syscall6(libc_semget_trampoline_addr, uintptr(int32(key)), uintptr(nsems), uintptr(flags), 0, 0, 0)
	id := int32(r)
	return int64(id), id >= 0
}

// Semctl is semctl(2) for a cmd that takes no fourth argument, such as
// GETPID, GETVAL and IPC_RMID: semctl is variadic, so only the three fixed
// ones are passed.
func Semctl(id int64, num, cmd int) (int, unix.Errno) {
	r, _, e := syscall_syscall6(libc_semctl_trampoline_addr, uintptr(id), uintptr(num), uintptr(cmd), 0, 0, 0)
	if int32(r) < 0 {
		return -1, e
	}
	return int(int32(r)), 0
}

// From <sys/proc_info.h>; the offsets are the same on arm64 and amd64,
// read with offsetof from the macOS 26.5 SDK.
const (
	procPidListFDs      = 1
	procPidFDSocketInfo = 3
	proxFDTypeSocket    = 2
	sockinfoTCP         = 2
	tsiSListen          = 1
	sizeofProcFDInfo    = 8
	sizeofSocketFDInfo  = 792
	offSoiKind          = 256 // socket_fdinfo.psi.soi_kind
	offInsiLport        = 268 // psi.soi_proto.pri_tcp.tcpsi_ini.insi_lport, network order
	offTcpsiState       = 344 // psi.soi_proto.pri_tcp.tcpsi_state
)

func procPidinfo(pid, flavor int, arg uint64, buf []byte) int {
	var p unsafe.Pointer
	if len(buf) > 0 {
		p = unsafe.Pointer(&buf[0])
	}
	r, _, _ := syscall_syscall6(libc_proc_pidinfo_trampoline_addr, uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(p), uintptr(len(buf)), 0)
	return int(int32(r))
}

func procPidfdinfo(pid, fd, flavor int, buf []byte) int {
	r, _, _ := syscall_syscall6(libc_proc_pidfdinfo_trampoline_addr, uintptr(pid), uintptr(fd), uintptr(flavor), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	return int(int32(r))
}

// listens reports whether pid itself holds a TCP socket listening on
// port: PROC_PIDLISTFDS, then PROC_PIDFDSOCKETINFO on each socket.
func listens(pid int, port uint16) bool {
	n := procPidinfo(pid, procPidListFDs, 0, nil)
	if n <= 0 {
		return false
	}
	fds := make([]byte, n+32*sizeofProcFDInfo) // room for fds opened meanwhile
	n = procPidinfo(pid, procPidListFDs, 0, fds)
	if n <= 0 {
		return false
	}
	si := make([]byte, sizeofSocketFDInfo)
	for off := 0; off+sizeofProcFDInfo <= n; off += sizeofProcFDInfo {
		fd := int(int32(binary.LittleEndian.Uint32(fds[off:])))
		if binary.LittleEndian.Uint32(fds[off+4:]) != proxFDTypeSocket {
			continue
		}
		if procPidfdinfo(pid, fd, procPidFDSocketInfo, si) != sizeofSocketFDInfo {
			continue
		}
		if binary.LittleEndian.Uint32(si[offSoiKind:]) != sockinfoTCP || binary.LittleEndian.Uint32(si[offTcpsiState:]) != tsiSListen {
			continue
		}
		if uint16(si[offInsiLport])<<8|uint16(si[offInsiLport+1]) == port {
			return true
		}
	}
	return false
}
