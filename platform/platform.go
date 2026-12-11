// Package platform is the OS boundary of docs/design.md §6: the Platform
// interface, one backend per OS (platform/linux, platform/darwin) that reads
// and acts on its OS, and the code that decides, which both backends and
// platform/fake run: the membership rules (Resolver), the kill loop (Kill),
// a call's kill targets (CallTargets), the step names a mark can carry
// (CheckStep), the signal table and the exit code (ExitOf). The core never
// imports it; the daemon composes a backend with the executor.
package platform

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
)

// Platform is §6's fifteen operations. Membership follows §6's four rules
// in order (Resolver): the daemon's own stamp, the scope (Linux), a
// readable TMPDIR under the root, then the closure over parents and
// process-group leaders for any other process: its environment hidden, or
// its TMPDIR moved or unset. A process whose executable, or an ancestor's,
// is in machine config's [members] skip is no member.
type Platform interface {
	// Spawn starts s in the step's unit, with TMPDIR set to the step's mark
	// and the drop list removed before exec (StepEnv). A step CheckStep
	// refuses starts nothing.
	Spawn(l core.Key, step string, s SpawnSpec) (core.ProcHandle, error)
	// Members is every live process of the lease, with its step, ordered by
	// pid: one scan, where a MemberOf per member would scan once each.
	Members(l core.Key) ([]Member, error)
	// MemberOf names the lease and step, or the call, that pid belongs to.
	MemberOf(pid int) (core.Mark, core.ProcHandle, bool)
	// Kill sends sig to the step's members ("" is the whole lease), waits up
	// to grace, then kills what is left, until none is left. Every signal is
	// sent by verified identity (I3).
	Kill(l core.Key, step string, sig core.Signal, grace time.Duration) error
	// KillCall is Kill for what a `lease run` or `lease exec` command left
	// when its CLI exits (§2.3): everything carrying the call's mark, and
	// every process in one of g's groups, the process groups its command
	// and its exec's wrap lead, each named by its leader's handle as
	// recorded (CallTargets). It returns what its first read found.
	KillCall(c core.CallID, g Groups, sig core.Signal, grace time.Duration) ([]Member, error)
	// Watch reports h's exit once; at once if h is no longer that process.
	// The channel carries that one ExitInfo and is never closed, so a second
	// receive blocks instead of reading a zero ExitInfo, which is exit 0.
	Watch(h core.ProcHandle) <-chan core.ExitInfo
	// Peer is the process at the other end of a connection to the daemon,
	// read by a handle that a reused pid cannot match (§5.4).
	Peer(c *net.UnixConn) (core.ProcHandle, error)
	// Same reports whether h is still this pid with this start time.
	Same(h core.ProcHandle) bool
	// Procs is every live process of this user, as the platform reads it:
	// what `lease why` names for a pid or a port no lease claims.
	Procs() ([]Proc, error)
	// ListenerOf finds which of among owns a socket listening on port; only
	// those processes' own sockets count.
	ListenerOf(port uint16, among []core.ProcHandle) (pid int, ok bool)
	// Clone copies the folder src to dst, which must not exist, and says how.
	Clone(src, dst core.AbsPath) (core.CloneMode, error)
	Layout() core.Layout
	Load() core.LoadStamp
	// CPU is the machine's CPU time since boot, summed over its cores, in
	// the OS's ticks: an interval's idle share is read from two readings.
	CPU() (CPUTimes, error)
	// CallUse is, for each call, the CPU time its marked processes used,
	// with what the children they reaped used, and the memory they hold
	// now, from one scan (§4.4, I21).
	CallUse(calls []core.CallID) (map[core.CallID]Use, error)
	// ProcCPU is, for each live process that is a member of one of calls
	// or of a lease keyed in keys, its CPU time with what the children it
	// reaped used, by handle, from one scan. A quiet hold reads its own
	// tree and leases by it, so the machine's busy beyond them is the
	// work beside it (§4.4, I18).
	ProcCPU(calls []core.CallID, keys []core.Key) (map[core.ProcHandle]time.Duration, error)
	// Memory is the machine's memory now: what is available for new work
	// without swapping, and its total (§4.4). Linux reads MemAvailable;
	// macOS reads free and file-backed pages, the kernel's own count of
	// available memory for jetsam.
	Memory() (Mem, error)
}

// Mem is one reading of the machine's memory. Swap is in neither: it is
// where running work overflows, not room for new work.
type Mem struct {
	Avail, Total core.Bytes
}

// CPUTimes is one reading of the machine's CPU: its cores, and its busy and
// idle ticks since boot, summed over them.
type CPUTimes struct {
	Cores      int
	Busy, Idle uint64
}

// Use is what a call's processes used: their CPU time, with what the
// children they reaped used, and the memory they hold now (macOS: each
// one's physical footprint; Linux: its resident set).
type Use struct {
	CPU time.Duration
	Mem core.Bytes
}

// SpawnSpec is one process to start in a step's unit.
type SpawnSpec struct {
	Exe   core.AbsPath // the program, resolved at get
	Argv  []string     // argv, argv[0] as the recipe wrote it
	Env   []string     // KEY=VALUE; StepEnv sets TMPDIR and removes the drop list
	Dir   core.AbsPath // working directory
	Stdio [3]*os.File  // stdin, stdout, stderr; nil is /dev/null
}

// CloneCow and CloneCopy are what Clone reports.
const (
	CloneCow  core.CloneMode = "cow"
	CloneCopy core.CloneMode = "copy"
)

// StepEnv is the environment a step's process starts with: env without the
// drop list (machine config's [spawn] drop_env, where lease-t3's installer
// puts T3CODE_THREAD_ID) and any TMPDIR, then TMPDIR set to the step's mark,
// last (I2).
func StepEnv(env []string, root core.AbsPath, k core.Key, step string, drop []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if name == "TMPDIR" || slices.Contains(drop, name) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "TMPDIR="+string(core.TmpDir(root, k, step)))
}

// CheckStep refuses what Spawn cannot mark: a key that is not a lease key,
// and a step name that MarkOfTmp would read back as another, one that is
// empty, "." or "..", or holds a "/".
func CheckStep(k core.Key, step string) error {
	if _, ok := core.ParseKey(string(k)); !ok || step == "" || step == "." || step == ".." || strings.Contains(step, "/") {
		return fmt.Errorf("spawn: bad step %q of %q", step, k)
	}
	return nil
}

// MarkOfTmp reads a TMPDIR under root: a step's mark names its lease and
// step; elsewhere in a lease's folder it names the lease alone (Step "");
// a call's folder names the call. Anything else names nothing.
func MarkOfTmp(root core.AbsPath, tmp string) (Tag, bool) {
	rest, under := strings.CutPrefix(filepath.Clean(tmp)+"/", string(root)+"/")
	if !under {
		return nil, false
	}
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	key, isKey := core.ParseKey(parts[0])
	switch {
	case parts[0] == "c" && len(parts) >= 2:
		return CallTag{core.CallID(parts[1])}, true
	case !isKey:
		return nil, false
	case len(parts) >= 3 && parts[1] == "tmp":
		return StepTag{key, parts[2]}, true
	}
	return StepTag{Key: key}, true
}
