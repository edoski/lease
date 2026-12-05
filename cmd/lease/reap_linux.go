//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/edoski/lease/platform/linux"
)

// adopt makes this CLI the reaper of what its command orphans, so a
// process the command detaches by a double fork or setsid keeps the CLI
// as its parent, and with it the call (docs/linux.md).
func adopt() {
	if err := linux.Subreap(); err != nil {
		fmt.Fprintf(os.Stderr, "WARN=not the reaper of the run's orphans: %v; a process the run detaches may escape the call\n", err)
	}
}

// waitChild waits for the command, reaping the orphans adopt took in.
func waitChild(cmd *exec.Cmd) int {
	ws, err := linux.WaitReaping(cmd.Process.Pid)
	switch {
	case err != nil:
		return 125
	case ws.Signaled():
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}
