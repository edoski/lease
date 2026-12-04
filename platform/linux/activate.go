//go:build linux

package linux

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// Listener is the socket systemd passed to this activation (LISTEN_FDS,
// LISTEN_PID), fd 3. The variables are cleared and fd 3 is closed once
// duplicated close-on-exec, so no child inherits either.
func Listener() (*net.UnixListener, error) {
	pid, fds := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	os.Unsetenv("LISTEN_PID")
	os.Unsetenv("LISTEN_FDS")
	os.Unsetenv("LISTEN_FDNAMES")
	if pid != strconv.Itoa(os.Getpid()) || fds != "1" {
		return nil, fmt.Errorf("not socket-activated (LISTEN_PID=%q LISTEN_FDS=%q)", pid, fds)
	}
	f := os.NewFile(3, "activation")
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	u, ok := ln.(*net.UnixListener)
	if !ok {
		ln.Close()
		return nil, fmt.Errorf("activation socket is %T, not a unix socket", ln)
	}
	u.SetUnlinkOnClose(false) // the socket unit owns the path
	return u, nil
}

// Units are the activation units `lease setup` writes to
// ~/.config/systemd/user, named <name>.socket and <name>.service.
type Units struct {
	Name   string   // "lease"
	Socket string   // the socket path; %t and %h expand as systemd does
	Exec   []string // the daemon's command line
}

// SocketUnit has TriggerLimitIntervalSec=0: with the default, quick idle
// exits trip the trigger limit and the socket fails until reset-failed (P5).
func (u Units) SocketUnit() string {
	return fmt.Sprintf(`[Unit]
Description=%[1]s activation socket

[Socket]
ListenStream=%[2]s
SocketMode=0600
TriggerLimitIntervalSec=0

[Install]
WantedBy=sockets.target
`, u.Name, u.Socket)
}

// ServiceUnit has StartLimitIntervalSec=0: with the default, the sixth quick
// idle exit hits start-limit-hit and fails the socket with it (P5). The
// daemon exits when it supervises nothing; steps live in scopes outside its
// cgroup, so its exit or a kill leaves them alone (I13).
func (u Units) ServiceUnit() string {
	words := make([]string, len(u.Exec))
	for i, w := range u.Exec {
		words[i] = quote(w)
	}
	return fmt.Sprintf(`[Unit]
Description=%[1]s daemon
Requires=%[1]s.socket
After=%[1]s.socket
StartLimitIntervalSec=0

[Service]
ExecStart=%[2]s
`, u.Name, strings.Join(words, " "))
}

// quote writes one word of a systemd command line.
func quote(w string) string {
	if w != "" && !strings.ContainsAny(w, " \t\"'\\;$%") {
		return w
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`)
	return `"` + r.Replace(w) + `"`
}
