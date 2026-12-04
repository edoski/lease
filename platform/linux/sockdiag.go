//go:build linux

package linux

import (
	"encoding/binary"
	"fmt"
	"syscall"

	"github.com/edoski/lease/core"
)

// listening returns the inodes of every TCP socket listening on port, from
// one NETLINK_SOCK_DIAG dump per family filtered to TCP_LISTEN in the
// kernel. Its cost does not grow with the machine's connections, where
// /proc/net/tcp's does (P1; 0.74-0.81 ms p50 for the whole check on OVH).
func listening(port uint16) (map[uint64]bool, error) {
	out := map[uint64]bool{}
	for _, fam := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		if err := dumpListen(fam, port, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

const (
	sockDiagByFamily = 20
	tcpListen        = 10
	nlmsgError       = 2
	nlmsgDone        = 3
)

func dumpListen(fam uint8, port uint16, out map[uint64]bool) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.NETLINK_INET_DIAG)
	if err != nil {
		return fmt.Errorf("sock_diag socket: %w", err)
	}
	defer syscall.Close(fd)
	// nlmsghdr (16) + inet_diag_req_v2 (56)
	req := make([]byte, 16+56)
	binary.NativeEndian.PutUint32(req[0:], uint32(len(req)))
	binary.NativeEndian.PutUint16(req[4:], sockDiagByFamily)
	binary.NativeEndian.PutUint16(req[6:], syscall.NLM_F_REQUEST|syscall.NLM_F_DUMP)
	req[16] = fam
	req[17] = syscall.IPPROTO_TCP
	binary.NativeEndian.PutUint32(req[20:], 1<<tcpListen)
	if err := syscall.Sendto(fd, req, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("sock_diag send: %w", err)
	}
	buf := make([]byte, 1<<16)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return fmt.Errorf("sock_diag recv: %w", err)
		}
		for off := 0; off+16 <= n; {
			l := int(binary.NativeEndian.Uint32(buf[off:]))
			typ := binary.NativeEndian.Uint16(buf[off+4:])
			switch {
			case typ == nlmsgDone:
				return nil
			case typ == nlmsgError:
				return fmt.Errorf("sock_diag: kernel error")
			case l < 16+72 || off+l > n:
				return fmt.Errorf("sock_diag: short message")
			}
			// inet_diag_msg: id.sport (big-endian) at 4, inode at 68
			m := buf[off+16 : off+l]
			if binary.BigEndian.Uint16(m[4:]) == port {
				out[uint64(binary.NativeEndian.Uint32(m[68:]))] = true
			}
			off += (l + 3) &^ 3
		}
	}
}

// ListenerOf matches the sockets of the given processes, each still the
// same process, against the kernel's listening sockets on port.
func (p *Linux) ListenerOf(port uint16, among []core.ProcHandle) (int, bool) {
	inodes, err := listening(port)
	if err != nil || len(inodes) == 0 {
		return 0, false
	}
	for _, h := range among {
		if !p.Same(h) {
			continue
		}
		for _, ino := range sockets(h.Pid) {
			if inodes[ino] {
				return h.Pid, true
			}
		}
	}
	return 0, false
}
