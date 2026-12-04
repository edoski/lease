//go:build darwin

package darwin

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// Peer is the process at the other end of c (§5.4), from its audit token
// (LOCAL_PEERTOKEN), which names the process by its pid and its pid
// version, so a later process that reuses the pid does not match. The
// handle's start time is read by pid, then the token is checked to still
// name a live process: one still live after the read is the one read.
func (d *Darwin) Peer(c *net.UnixConn) (core.ProcHandle, error) {
	tok, err := peerToken(c)
	if err != nil {
		return core.ProcHandle{}, err
	}
	pid := int(binary.LittleEndian.Uint32(tok[5*4:])) // audit_token_to_pid: val[5]
	h, ok := handleOf(pid)
	if !ok || !tokenLive(tok) {
		return core.ProcHandle{}, fmt.Errorf("peer: pid %d is gone", pid)
	}
	return h, nil
}

// peerToken is c's peer's audit_token_t, eight 32-bit words.
func peerToken(c *net.UnixConn) ([32]byte, error) {
	var tok [32]byte
	raw, err := c.SyscallConn()
	if err != nil {
		return tok, err
	}
	var serr error
	if err := raw.Control(func(fd uintptr) {
		n := uint32(len(tok))
		_, _, e := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.SOL_LOCAL, unix.LOCAL_PEERTOKEN, uintptr(unsafe.Pointer(&tok[0])), uintptr(unsafe.Pointer(&n)), 0)
		if e != 0 {
			serr = e
		} else if n != uint32(len(tok)) {
			serr = errors.New("peer: short audit token")
		}
	}); err != nil {
		return tok, err
	}
	return tok, serr
}

// tokenLive: the token's process, by pid and pid version, still runs.
// proc_pidpath_audittoken fails for a token whose pid version is not the
// live process's.
func tokenLive(tok [32]byte) bool {
	var buf [unix.PathMax]byte
	r, _, _ := syscall_syscall6(libc_proc_pidpath_audittoken_trampoline_addr, uintptr(unsafe.Pointer(&tok[0])), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0, 0)
	return int32(r) > 0
}
