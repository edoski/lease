//go:build darwin

package darwin

import (
	"encoding/binary"
	"unsafe" // and go:linkname

	"golang.org/x/sys/unix"
)

// libproc through libSystem, by the trampolines Go's own syscall package
// and x/sys/unix use, so the darwin backend builds without cgo.

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err unix.Errno)

var libc_proc_pidinfo_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pidinfo proc_pidinfo "/usr/lib/libSystem.B.dylib"

var libc_proc_pidfdinfo_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pidfdinfo proc_pidfdinfo "/usr/lib/libSystem.B.dylib"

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
