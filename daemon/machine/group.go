package machine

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

// group is a recorded process group: its id and its leader's start time.
type group struct {
	id    int
	start int64
}

func writePgid(dir string, g group) {
	tmp := filepath.Join(dir, pgidFile+".tmp")
	if os.WriteFile(tmp, []byte(strconv.Itoa(g.id)+" "+strconv.FormatInt(g.start, 10)), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, pgidFile))
	}
}

func readPgid(dir string) group {
	b, err := os.ReadFile(filepath.Join(dir, pgidFile))
	if err != nil {
		return group{}
	}
	id, start, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	g := group{}
	g.id, _ = strconv.Atoi(id)
	g.start, _ = strconv.ParseInt(start, 10, 64)
	if g.id <= 1 || g.start == 0 {
		return group{}
	}
	return g
}

// alive: the recorded group still exists and is the one recorded (I3). A
// live process whose pid is the group's id must be its recorded leader; with
// no such process, any live member is of the original group, since the
// kernel gives no new process the id of a group that still exists.
func (g group) alive() bool {
	if g.id <= 1 || syscall.Kill(-g.id, 0) != nil {
		return false
	}
	if h, ok := HandleOf(g.id); ok && h.StartUs != g.start { // guard:I3
		return false
	}
	return true
}

// groupMembers is the group's live processes, for the CLI's line.
func groupMembers(g group) []int {
	if !g.alive() {
		return nil
	}
	out, err := exec.Command("pgrep", "-g", strconv.Itoa(g.id)).Output()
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
// it is gone, at most 5 s more; each signal only while it is still the
// recorded group.
func killGroup(g group, grace time.Duration) {
	if !g.alive() {
		return
	}
	syscall.Kill(-g.id, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for g.alive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond) // bounded by the grace
	}
	for end := time.Now().Add(5 * time.Second); g.alive() && time.Now().Before(end); {
		syscall.Kill(-g.id, syscall.SIGKILL)
		time.Sleep(5 * time.Millisecond)
	}
}
