package platform

import (
	"fmt"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// signals is the one table both backends send from: every stop signal
// core.ParseSignal accepts, and KILL.
var signals = map[core.Signal]syscall.Signal{
	core.SigTERM: syscall.SIGTERM, core.SigINT: syscall.SIGINT, core.SigQUIT: syscall.SIGQUIT,
	core.SigHUP: syscall.SIGHUP, core.SigKILL: syscall.SIGKILL,
}

// SignalOf is the OS signal a Kill sends for sig; an unknown name is an
// error before anything is signalled.
func SignalOf(sig core.Signal) (syscall.Signal, error) {
	if s, ok := signals[sig]; ok {
		return s, nil
	}
	return 0, fmt.Errorf("kill: unknown signal %q", sig)
}

// SignalName names the signal that ended a process, as ExitInfo reports it:
// "TERM", "USR1", or its number when the OS has no name for it.
func SignalName(s syscall.Signal) core.Signal {
	if n := unix.SignalName(s); n != "" {
		return core.Signal(strings.TrimPrefix(n, "SIG"))
	}
	return core.Signal(strconv.Itoa(int(s)))
}
