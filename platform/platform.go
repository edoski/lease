// Package platform is the OS boundary of docs/design.md §6: ten operations,
// one backend per OS (platform/linux, platform/darwin), and what both share.
// The core never imports it; the daemon composes a backend with the executor.
package platform

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
)

// Platform is §6's ten operations. Membership follows §6's four rules in
// order: the daemon's own stamp, the cgroup (Linux), a readable TMPDIR, then
// the closure over parents and process-group leaders for an unreadable
// environment. A process whose executable, or an ancestor's, is in machine
// config's [members] skip is no member.
type Platform interface {
	// Spawn starts s in the step's unit, with TMPDIR set to the step's mark
	// and the drop list removed before exec (StepEnv).
	Spawn(l core.Key, step string, s SpawnSpec) (core.ProcHandle, error)
	// Members is every live process of the lease.
	Members(l core.Key) ([]core.ProcHandle, error)
	// MemberOf names the lease and step, or the call, that pid belongs to.
	MemberOf(pid int) (core.Mark, core.ProcHandle, bool)
	// Kill sends sig to the step's members ("" is the whole lease), waits up
	// to grace, then kills what is left, until none is left. Every signal is
	// sent by verified identity (I3).
	Kill(l core.Key, step string, sig core.Signal, grace time.Duration) error
	// Watch reports h's exit once; at once if h is no longer that process.
	Watch(h core.ProcHandle) <-chan core.ExitInfo
	// Same reports whether h is still this pid with this start time.
	Same(h core.ProcHandle) bool
	// ListenerOf finds which of among owns a socket listening on port; only
	// those processes' own sockets count.
	ListenerOf(port uint16, among []core.ProcHandle) (pid int, ok bool)
	// Clone copies the folder src to dst, which must not exist, and says how.
	Clone(src, dst core.AbsPath) (core.CloneMode, error)
	Layout() core.Layout
	Load() core.LoadStamp
}

// SpawnSpec is one process to start in a step's unit.
type SpawnSpec struct {
	Exe   core.AbsPath // the program, resolved at get
	Argv  []string     // argv, argv[0] as the recipe wrote it
	Env   []string     // KEY=VALUE; StepEnv sets TMPDIR and drops the drop list
	Dir   core.AbsPath // working directory
	Stdio [3]*os.File  // stdin, stdout, stderr; nil is /dev/null
}

// CloneCow and CloneCopy are what Clone reports.
const (
	CloneCow  core.CloneMode = "cow"
	CloneCopy core.CloneMode = "copy"
)

// AlwaysDrop is removed from every spawned environment whatever machine
// config says. T3's port discovery files a listener whose environment
// carries T3CODE_THREAD_ID under that thread and offers a person a Stop that
// would degrade the lease behind lease's back (P5).
var AlwaysDrop = []string{"T3CODE_THREAD_ID"}

// StepEnv is the environment a step's process starts with: env without the
// drop list, AlwaysDrop and any TMPDIR, then TMPDIR set to the step's mark,
// last (I2).
func StepEnv(env []string, root core.AbsPath, k core.Key, step string, drop []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if name == "TMPDIR" || slices.Contains(drop, name) || slices.Contains(AlwaysDrop, name) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "TMPDIR="+string(core.TmpDir(root, k, step)))
}

// MarkOfTmp reads a TMPDIR under root: a step's mark names its lease and
// step; elsewhere in a lease's folder it names the lease alone (step "");
// a call's folder names the call. Anything else names nothing.
func MarkOfTmp(root core.AbsPath, tmp string) (k core.Key, step string, call core.CallID, ok bool) {
	rest, under := strings.CutPrefix(tmp, string(root)+"/")
	if !under {
		return "", "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	switch {
	case parts[0] == "c" && len(parts) >= 2 && parts[1] != "":
		return "", "", core.CallID(parts[1]), true
	case len(parts[0]) == 5 && len(parts) >= 3 && parts[1] == "tmp" && parts[2] != "":
		return core.Key(parts[0]), parts[2], "", true
	case len(parts[0]) == 5:
		return core.Key(parts[0]), "", "", true
	}
	return "", "", "", false
}
