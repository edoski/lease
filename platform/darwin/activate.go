//go:build darwin

package darwin

// Activation (docs/design.md §3, Daemon lifetime; P5): the socket launchd
// holds for the agent, and the floor under the daemon's exit. The idle
// check at activation is platform.AcceptNow.

import (
	"fmt"
	"net"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Floor is how long the daemon lives at least after its launch: launchd
// delays the relaunch of a job that exits sooner than its ThrottleInterval,
// which the agent sets to 1 s, the least launchd honours (P5).
const Floor = time.Second

// SocketName is the agent's Sockets key the daemon asks launchd for.
const SocketName = "Listener"

// Listener is the socket launchd holds for the agent, by
// launch_activate_socket(3). Call platform.AcceptNow once on it at
// activation, and exit if nothing is pending and nothing is supervised.
func Listener() (*net.UnixListener, error) {
	name, err := unix.BytePtrFromString(SocketName)
	if err != nil {
		return nil, err
	}
	var fds *int32
	var cnt uintptr
	r, _, _ := syscall_syscall(libc_launch_activate_socket_trampoline_addr, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&fds)), uintptr(unsafe.Pointer(&cnt)))
	if r != 0 {
		return nil, fmt.Errorf("launch_activate_socket: %w", unix.Errno(r))
	}
	if cnt < 1 {
		if fds != nil {
			syscall_syscall(libc_free_trampoline_addr, uintptr(unsafe.Pointer(fds)), 0, 0)
		}
		return nil, fmt.Errorf("launch_activate_socket: no socket for %q", SocketName)
	}
	all := unsafe.Slice(fds, cnt)
	for _, fd := range all[1:] {
		unix.Close(int(fd))
	}
	fd := int(all[0])
	syscall_syscall(libc_free_trampoline_addr, uintptr(unsafe.Pointer(fds)), 0, 0)
	f := os.NewFile(uintptr(fd), "launchd:"+SocketName)
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, fmt.Errorf("launchd socket %q is not a unix socket", SocketName)
	}
	return ul, nil
}

//go:linkname syscall_syscall syscall.syscall
func syscall_syscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err unix.Errno)

var libc_launch_activate_socket_trampoline_addr uintptr

//go:cgo_import_dynamic libc_launch_activate_socket launch_activate_socket "/usr/lib/libSystem.B.dylib"

var libc_free_trampoline_addr uintptr

//go:cgo_import_dynamic libc_free free "/usr/lib/libSystem.B.dylib"
