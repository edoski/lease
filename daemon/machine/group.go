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

const pgidFile = ".pgid"

// writePgid records a group by its leader's handle: "<pid> <start>".
func writePgid(dir string, leader core.ProcHandle) {
	tmp := filepath.Join(dir, pgidFile+".tmp")
	if os.WriteFile(tmp, []byte(strconv.Itoa(leader.Pid)+" "+strconv.FormatInt(leader.StartUs, 10)), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, pgidFile))
	}
}

// readPgid is the group recorded in dir, by its leader's handle; false
// when none is.
func readPgid(dir string) (core.ProcHandle, bool) {
	b, err := os.ReadFile(filepath.Join(dir, pgidFile))
	if err != nil {
		return core.ProcHandle{}, false
	}
	id, start, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	var h core.ProcHandle
	h.Pid, _ = strconv.Atoi(id)
	h.StartUs, _ = strconv.ParseInt(start, 10, 64)
	if h.Pid <= 1 || h.StartUs == 0 {
		return core.ProcHandle{}, false
	}
	return h, true
}
