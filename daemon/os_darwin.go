//go:build darwin

package daemon

import (
	"net"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/darwin"
)

// floor: launchd delays the relaunch of a job that exits sooner (P5).
const floor = darwin.Floor

func newPlatform(root core.AbsPath, c *config.Config, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return darwin.New(darwin.Config{Root: root, DropEnv: c.Spawn.DropEnv, Skip: c.Skip(), IDOf: idOf})
}

func activation() (*net.UnixListener, error) { return darwin.Listener() }

// HandleOf is pid's handle, for a call's id.
func HandleOf(pid int) (core.ProcHandle, bool) { return darwin.HandleOf(pid) }

// peerPid is the connected client's pid (LOCAL_PEERPID).
func peerPid(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var serr error
	if err := raw.Control(func(fd uintptr) { pid, serr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil {
		return 0, err
	}
	return pid, serr
}
