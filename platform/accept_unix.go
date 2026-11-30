//go:build unix

package platform

import (
	"errors"
	"net"
	"os"
	"syscall"
)

// AcceptNow is the idle check at activation (§3, P5): one non-blocking
// accept on the activation socket. It returns nil, nil when no client is
// waiting. Go's SetDeadline returns a timeout without calling accept, so
// this goes through the raw fd, which activation hands over non-blocking.
func AcceptNow(ln *net.UnixListener) (net.Conn, error) {
	raw, err := ln.SyscallConn()
	if err != nil {
		return nil, err
	}
	nfd := -1
	var aerr error
	if err := raw.Control(func(fd uintptr) {
		if err := syscall.SetNonblock(int(fd), true); err != nil {
			aerr = err
			return
		}
		nfd, _, aerr = syscall.Accept(int(fd))
	}); err != nil {
		return nil, err
	}
	if errors.Is(aerr, syscall.EAGAIN) {
		return nil, nil
	}
	if aerr != nil {
		return nil, aerr
	}
	syscall.CloseOnExec(nfd)
	f := os.NewFile(uintptr(nfd), "accepted")
	defer f.Close()
	return net.FileConn(f)
}
