//go:build linux

package linux

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// Peer is the process at the other end of c (§5.4), from a pidfd of it
// (SO_PEERPIDFD, Linux 6.5), which keeps naming that process even once its
// pid is reused. The handle's start time is read by pid, then the pidfd
// is asked whether its process still runs: one still running after the
// read is the one read.
func (p *Linux) Peer(c *net.UnixConn) (core.ProcHandle, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return core.ProcHandle{}, err
	}
	pidfd := -1
	var serr error
	if err := raw.Control(func(fd uintptr) { pidfd, serr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD) }); err != nil {
		return core.ProcHandle{}, err
	}
	if errors.Is(serr, unix.ENOPROTOOPT) {
		return core.ProcHandle{}, fmt.Errorf("peer: this kernel has no SO_PEERPIDFD; lease needs Linux 6.5 or later")
	}
	if serr != nil {
		return core.ProcHandle{}, fmt.Errorf("peer: SO_PEERPIDFD: %w", serr)
	}
	defer unix.Close(pidfd)
	pid, err := pidfdPid(pidfd)
	if err != nil {
		return core.ProcHandle{}, err
	}
	h, ok := HandleOf(pid)
	if !ok || unix.PidfdSendSignal(pidfd, 0, nil, 0) != nil {
		return core.ProcHandle{}, fmt.Errorf("peer: pid %d is gone", pid)
	}
	return h, nil
}

// pidfdPid is the pid a pidfd names, from its fdinfo; -1 there is a
// process that has exited.
func pidfdPid(pidfd int) (int, error) {
	b, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(pidfd))
	if err != nil {
		return 0, err
	}
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		if v, ok := bytes.CutPrefix(line, []byte("Pid:")); ok {
			pid, err := strconv.Atoi(string(bytes.TrimSpace(v)))
			if err != nil || pid <= 0 {
				return 0, fmt.Errorf("peer: the pidfd names no live process (%q)", bytes.TrimSpace(v))
			}
			return pid, nil
		}
	}
	return 0, errors.New("peer: no Pid in the pidfd's fdinfo")
}
