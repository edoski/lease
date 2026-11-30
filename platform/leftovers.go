package platform

import (
	"slices"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/world"
)

// Leftovers adds to folders, from world.Dirs.Folders, the steps whose mark a
// live member of each lease carries: the platform's part of the reconcile
// pass's scan (docs/world.md). The drivers add their running objects.
func Leftovers(p Platform, folders world.Leftovers) (world.Leftovers, error) {
	out := world.Leftovers{Leases: map[core.Key][]string{}, Calls: slices.Clone(folders.Calls)}
	for k, steps := range folders.Leases {
		out.Leases[k] = slices.Clone(steps)
		hs, err := p.Members(k)
		if err != nil {
			return out, err
		}
		for _, h := range hs {
			m, _, ok := p.MemberOf(h.Pid)
			lm, isLease := m.(core.LeaseMark)
			if ok && isLease && lm.Step != "" && !slices.Contains(out.Leases[k], lm.Step) {
				out.Leases[k] = append(out.Leases[k], lm.Step)
			}
		}
	}
	return out, nil
}
