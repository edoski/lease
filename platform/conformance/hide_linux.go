//go:build linux

package conformance

import "golang.org/x/sys/unix"

// hideEnv makes this process non-dumpable: its own user can no longer read
// its /proc/<pid>/environ, as with a setuid program's (proc(5)).
func hideEnv() error { return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) }
