package machine

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
)

// A call's command runs in a process group of its own, which its CLI
// records as <call folder>/.pgid; an exec's wrap leads its session, whose
// group the daemon records in the exec step's folder. On macOS a process
// whose environment is hidden (an Apple binary) and whose parent exited
// before any scan carries no readable mark (risk 4), but stays in that
// group, so a call's stop hands both groups to KillCall
// (platform.CallTargets), which checks each against its recorded leader.
// A first stop that fails records what it found in the call's folder as
// .seen, one handle a line: a retry takes from the groups only those.

const (
	pgidFile = ".pgid"
	seenFile = ".seen"
)

// writePgid records a group by its leader's handle: "<pid> <start>".
func writePgid(dir string, leader core.ProcHandle) {
	write(dir, pgidFile, handleLine(leader))
}

// readPgid is the group recorded in dir, by its leader's handle; false
// when none is.
func readPgid(dir string) (core.ProcHandle, bool) {
	b, err := os.ReadFile(filepath.Join(dir, pgidFile))
	if err != nil {
		return core.ProcHandle{}, false
	}
	return parseHandle(string(b))
}

// writeSeen records what a call's failed first stop found, in its folder.
func writeSeen(dir string, hs []core.ProcHandle) {
	var b strings.Builder
	for _, h := range hs {
		b.WriteString(handleLine(h) + "\n")
	}
	if os.MkdirAll(dir, 0o700) == nil {
		write(dir, seenFile, b.String())
	}
}

// readSeen is what a call's failed first stop found; false when no stop
// of the call has failed.
func readSeen(dir string) ([]core.ProcHandle, bool) {
	b, err := os.ReadFile(filepath.Join(dir, seenFile))
	if err != nil {
		return nil, false
	}
	var hs []core.ProcHandle
	for _, line := range strings.Split(string(b), "\n") {
		if h, ok := parseHandle(line); ok {
			hs = append(hs, h)
		}
	}
	return hs, true
}

func write(dir, name, content string) {
	tmp := filepath.Join(dir, name+".tmp")
	if os.WriteFile(tmp, []byte(content), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, name))
	}
}

func handleLine(h core.ProcHandle) string {
	return strconv.Itoa(h.Pid) + " " + strconv.FormatInt(h.StartUs, 10)
}

func parseHandle(line string) (core.ProcHandle, bool) {
	id, start, _ := strings.Cut(strings.TrimSpace(line), " ")
	var h core.ProcHandle
	h.Pid, _ = strconv.Atoi(id)
	h.StartUs, _ = strconv.ParseInt(start, 10, 64)
	if h.Pid <= 1 || h.StartUs == 0 {
		return core.ProcHandle{}, false
	}
	return h, true
}
