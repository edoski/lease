//go:build darwin

package main

import "os/exec"

// adopt does nothing on macOS, which has no subreaper: launchd adopts
// every orphan (docs/macos.md).
func adopt() {}

// waitChild waits for the command.
func waitChild(cmd *exec.Cmd) int {
	err := cmd.Wait()
	return exitCode(cmd.ProcessState, err)
}
