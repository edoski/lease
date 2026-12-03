package platform

import (
	"slices"

	"github.com/edoski/lease/core"
)

// CallTargets is what KillCall stops, from one read of the processes and
// their membership: every member carrying the call's mark, and every
// process in one of groups, the process groups that the call's command
// and its exec's wrap lead, each named by its leader's handle as recorded.
// A group catches what no mark names: on macOS, a process whose
// environment is hidden and whose parent exited before any scan. Ordered
// by pid; each is then signalled by its own handle (I3).
func CallTargets(procs []Proc, found map[int]Member, c core.CallID, groups []core.ProcHandle) []Member {
	in := inGroups(procs, groups)
	var out []Member
	for _, p := range procs {
		m, member := found[p.H.Pid]
		switch {
		case member && m.Tag == (CallTag{c}):
			out = append(out, m)
		case in[p.H.Pid]:
			out = append(out, Member{H: p.H, Name: p.Name, Tag: m.Tag})
		}
	}
	slices.SortFunc(out, func(a, b Member) int { return a.H.Pid - b.H.Pid })
	return out
}

// inGroups is the pids of procs in one of groups. A group whose leader's
// pid runs another process now is not the recorded group, and none of its
// processes is the call's. While any process of a group lives, no new
// process gets its id, so with its leader gone the group is still the one
// recorded.
func inGroups(procs []Proc, groups []core.ProcHandle) map[int]bool {
	by := make(map[int]Proc, len(procs))
	for _, p := range procs {
		by[p.H.Pid] = p
	}
	out := map[int]bool{}
	for _, g := range groups {
		if g.Pid <= 1 {
			continue
		}
		if l, live := by[g.Pid]; live && !g.Same(l.H) { // guard:I3
			continue
		}
		for _, p := range procs {
			if p.Pgid == g.Pid {
				out[p.H.Pid] = true
			}
		}
	}
	return out
}
