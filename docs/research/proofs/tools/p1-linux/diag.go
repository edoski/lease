package main

import (
	"encoding/binary"
	"syscall"
)

// listenersDiag: port -> inodes of every LISTEN TCP socket, from NETLINK_SOCK_DIAG filtered by state in the kernel.
func listenersDiag(rows *int) map[int][]uint64 {
	out := map[int][]uint64{}
	for _, fam := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 4 /* NETLINK_SOCK_DIAG */)
		if err != nil {
			continue
		}
		req := make([]byte, 16+56)
		binary.LittleEndian.PutUint32(req[0:], uint32(len(req)))
		binary.LittleEndian.PutUint16(req[4:], 20)           // SOCK_DIAG_BY_FAMILY
		binary.LittleEndian.PutUint16(req[6:], 0x1|0x300)    // NLM_F_REQUEST|NLM_F_DUMP
		req[16] = fam                                         // sdiag_family
		req[17] = syscall.IPPROTO_TCP                         // sdiag_protocol
		binary.LittleEndian.PutUint32(req[20:], 1<<10)        // idiag_states: TCP_LISTEN (10)
		syscall.Sendto(fd, req, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK})
		buf := make([]byte, 1<<16)
	recv:
		for {
			n, _, err := syscall.Recvfrom(fd, buf, 0)
			if err != nil || n <= 0 {
				break
			}
			for off := 0; off+16 <= n; {
				l := int(binary.LittleEndian.Uint32(buf[off:]))
				typ := binary.LittleEndian.Uint16(buf[off+4:])
				if l < 16 || typ == 3 /* NLMSG_DONE */ || typ == 2 /* NLMSG_ERROR */ {
					break recv
				}
				m := buf[off+16 : off+l]
				*rows++
				port := int(binary.BigEndian.Uint16(m[4:]))
				ino := uint64(binary.LittleEndian.Uint32(m[68:]))
				out[port] = append(out[port], ino)
				off += (l + 3) &^ 3
			}
		}
		syscall.Close(fd)
	}
	return out
}
