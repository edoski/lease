package darwin

// The stamps' bookkeeping, pure: no build tag, so Linux CI runs its test.

import (
	"slices"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// stamp is a member the backend remembers (§6's stamps): each one it
// spawned or a scan found, until its process exits. seq orders the stamps
// against table reads, so a scan never prunes a stamp added after its
// table was read.
type stamp struct {
	platform.Member
	seq uint64
}

// remember folds a scan's members into the stamps, as seq, and drops each
// stamp whose process the scan's table, read at gen, shows gone. A stamp
// added after the table was read (seq > gen) is kept: a spawn during the
// read is not in the table, and only a later scan may prune it. It reports
// whether the set changed, so the backend persists only then.
func remember(stamps []stamp, found map[int]platform.Member, procs []platform.Proc, gen, seq uint64) ([]stamp, bool) {
	live := map[int]core.ProcHandle{}
	for _, p := range procs {
		live[p.H.Pid] = p.H
	}
	var out []stamp
	have := map[core.ProcHandle]bool{}
	changed := false
	for _, s := range stamps {
		if h, ok := live[s.H.Pid]; s.seq > gen || ok && s.H.Same(h) {
			out = append(out, s)
			have[s.H] = true
			continue
		}
		changed = true
	}
	pids := make([]int, 0, len(found))
	for pid := range found {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	for _, pid := range pids {
		m := found[pid]
		if !have[m.H] {
			out = append(out, stamp{Member: m, seq: seq})
			have[m.H] = true
			changed = true
		}
	}
	return out, changed
}

// members is the stamps as the resolver takes them.
func members(stamps []stamp) []platform.Member {
	out := make([]platform.Member, len(stamps))
	for i, s := range stamps {
		out[i] = s.Member
	}
	return out
}
