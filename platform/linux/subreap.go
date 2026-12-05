//go:build linux

package linux

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Subreap makes this process the reaper of every orphan its descendants
// leave (PR_SET_CHILD_SUBREAPER): what a `lease run` command starts and
// detaches, by a double fork or setsid, is reparented to the call's CLI
// instead of init, so the closure's first link, a parent that is an open
// call's CLI, names the call however the work detaches. Set before the
// command starts; no child inherits it.
func Subreap() error { return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

// WaitReaping waits for pid, the command, and reaps every other child of
// this process meanwhile: the orphans Subreap adopted, which would stay
// zombies until the CLI exits. It returns the command's wait status.
func WaitReaping(pid int) (unix.WaitStatus, error) {
	for {
		var ws unix.WaitStatus
		got, err := unix.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, unix.EINTR):
		case err != nil:
			return 0, err
		case got == pid:
			return ws, nil
		}
	}
}
