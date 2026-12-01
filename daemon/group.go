package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A call's command runs in a process group of its own, which its CLI
// records as <call folder>/.pgid; an exec's wrap leads its session, whose
// group the daemon records in the exec step's folder. On macOS a process
// whose environment is hidden (an Apple binary) and whose parent exited
// before any scan carries no readable mark (risk 4), but stays in that
// group. While any member lives the group's id is no new process's pid, so
// signalling the group reaches only what the command started.

const pgidFile = ".pgid"

func writePgid(dir string, pgid int) {
	tmp := filepath.Join(dir, pgidFile+".tmp")
	if os.WriteFile(tmp, []byte(strconv.Itoa(pgid)), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, pgidFile))
	}
}

func readPgid(dir string) int {
	b, err := os.ReadFile(filepath.Join(dir, pgidFile))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if n <= 1 {
		return 0
	}
	return n
}

func groupAlive(g int) bool { return g > 1 && syscall.Kill(-g, 0) == nil }

// groupMembers is the group's live processes, for the CLI's line.
func groupMembers(g int) []int {
	if !groupAlive(g) {
		return nil
	}
	out, err := exec.Command("pgrep", "-g", strconv.Itoa(g)).Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if n, err := strconv.Atoi(f); err == nil {
			pids = append(pids, n)
		}
	}
	return pids
}

// killGroup sends TERM to the group, waits up to grace, then KILLs it until
// it is gone, at most 5 s more.
func killGroup(g int, grace time.Duration) {
	if !groupAlive(g) {
		return
	}
	syscall.Kill(-g, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for groupAlive(g) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond) // bounded by the grace
	}
	for end := time.Now().Add(5 * time.Second); groupAlive(g) && time.Now().Before(end); {
		syscall.Kill(-g, syscall.SIGKILL)
		time.Sleep(5 * time.Millisecond)
	}
}
