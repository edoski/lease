//go:build linux

package daemon

import (
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/linux"
)

// floor: systemd needs none, with StartLimitIntervalSec=0 (P5).
const floor = time.Duration(0)

func newPlatform(root core.AbsPath, c *config.Config, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return linux.New(linux.Config{Root: root, Prefix: os.Getenv("LEASE_UNIT_PREFIX"), DropEnv: c.Spawn.DropEnv, Skip: c.Skip(), IDOf: idOf})
}

func activation() (*net.UnixListener, error) { return linux.Listener() }

// HandleOf is pid's handle, for a call's id.
func HandleOf(pid int) (core.ProcHandle, bool) { return linux.HandleOf(pid) }

// peerPid is the connected client's pid (SO_PEERCRED).
func peerPid(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) { cred, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return int(cred.Pid), nil
}
