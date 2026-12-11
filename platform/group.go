package platform

import (
	"slices"

	"github.com/edoski/lease/core"
)

// Groups is what a call's stop knows of the process groups that the call's
// command and its exec's wrap lead: each leader's handle as recorded and,
// once a stop of the call has failed, Seen, the processes in them that
// stop's first read found.
type Groups struct {
	Leaders []core.ProcHandle
	Retry   bool
	Seen    []core.ProcHandle
	// Also are single processes stopped with the call, each by its handle
	// and never its group: the CLI of a call that ended for its owner's
	// settling, whose group is its caller's.
	Also []core.ProcHandle
}

// CallTargets is what KillCall stops, from one read of the processes and
// their membership: every member carrying the call's mark, and every
// process in one of g's groups. A group catches what no mark names: on
// macOS, a process whose environment is hidden and whose parent exited
// before any scan. Ordered by pid; each is then signalled by its own
// handle (I3).
func CallTargets(procs []Proc, found map[int]Member, c core.CallID, g Groups) []Member {
	in := inGroups(procs, g)
	var out []Member
	for _, p := range procs {
		m, member := found[p.H.Pid]
		switch {
		case member && m.Tag == (CallTag{c}):
			out = append(out, m)
		case in[p.H.Pid], !p.Foreign && slices.ContainsFunc(g.Also, p.H.Same): // each by its handle (I3)
			out = append(out, Member{H: p.H, Name: p.Name, Tag: m.Tag})
		}
	}
	slices.SortFunc(out, func(a, b Member) int { return a.H.Pid - b.H.Pid })
	return out
}

// inGroups is the pids of procs in one of g's groups. A group whose
// leader's pid runs another process now is not the recorded group. While
// any process of a group lives, no new process gets its id, so at the
// call's first stop, made as its command exits, the group is the one
// recorded. Once every process of it has died, a new process may take the
// leader's pid and lead a group of that id (a daemon's setsid), so a retry
// takes only processes its first stop found, each by its handle. Another
// user's process is never the call's.
func inGroups(procs []Proc, g Groups) map[int]bool {
	by := make(map[int]Proc, len(procs))
	for _, p := range procs {
		by[p.H.Pid] = p
	}
	out := map[int]bool{}
	for _, l := range g.Leaders {
		if l.Pid <= 1 {
			continue
		}
		if p, live := by[l.Pid]; live && !l.Same(p.H) { // guard:I3
			continue
		}
		for _, p := range procs {
			if p.Pgid != l.Pid || p.Foreign {
				continue
			}
			if g.Retry && !slices.ContainsFunc(g.Seen, p.H.Same) { // guard:I3
				continue
			}
			out[p.H.Pid] = true
		}
	}
	return out
}
