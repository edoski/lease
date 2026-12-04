package platform

import (
	"fmt"
	"os"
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

// ExitOf is what a spawned process's Wait tells Watch, on both backends: its
// exit code, or 128 + the signal that killed it (the shell's rule, which
// agents read in "exited N"), with the signal's name. A failed Wait is -1:
// an exit nobody could read, never a success.
func ExitOf(st *os.ProcessState, err error) core.ExitInfo {
	if err != nil || st == nil {
		return core.ExitInfo{Code: -1}
	}
	ws, ok := st.Sys().(syscall.WaitStatus)
	switch {
	case !ok:
		return core.ExitInfo{Code: -1}
	case ws.Signaled():
		return core.ExitInfo{Code: 128 + int(ws.Signal()), Signal: SignalName(ws.Signal())}
	case ws.Exited():
		return core.ExitInfo{Code: ws.ExitStatus()}
	}
	return core.ExitInfo{Code: -1}
}
