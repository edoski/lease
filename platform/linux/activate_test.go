//go:build linux

package linux

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// activationChild is a socket-activated daemon in miniature: it takes fd 3
// as systemd passes it, then asks a child of its own whether fd 3 came along.
func activationChild() {
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	if _, err := Listener(); err != nil {
		os.Stdout.WriteString("listener: " + err.Error())
		os.Exit(1)
	}
	out, _ := exec.Command("sh", "-c", "if [ -e /proc/self/fd/3 ]; then echo inherited; else echo clean; fi").Output()
	os.Stdout.Write(out)
	os.Exit(0)
}

// The activation socket stays with the daemon: no child inherits fd 3.
func TestActivationSocketNotInherited(t *testing.T) {
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f, err := ln.File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "activation-child")
	cmd.Env = append(os.Environ(), "LISTEN_FDS=1")
	cmd.ExtraFiles = []*os.File{f}
	out, err := cmd.Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != "clean" {
		t.Fatalf("a child of the activated daemon: %q %v, want clean", got, err)
	}
}
