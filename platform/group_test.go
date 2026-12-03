package platform

import (
	"slices"
	"testing"

	"github.com/edoski/lease/core"
)

// A call's group whose processes all died may have its id taken: a new
// process gets the old leader's pid, calls setsid and exits after a
// double fork, leaving children whose group is the old leader's pid. A
// retried stop of the call, hours later, takes from the group only what
// its first stop found (I3); another user's process is never taken.
func TestARetriedStopSparesAGroupWhoseIDWasTaken(t *testing.T) {
	leader := core.ProcHandle{Pid: 500, StartUs: 10}
	survivor := core.ProcHandle{Pid: 510, StartUs: 11} // the first stop found it; it outlived KILL
	procs := []Proc{
		{H: survivor, Pgid: 500, Name: "hidden"},
		{H: core.ProcHandle{Pid: 601, StartUs: 9000}, Pgid: 500, Name: "daemon"},
		{H: core.ProcHandle{Pid: 602, StartUs: 9001}, Pgid: 500, Name: "worker"},
		{H: core.ProcHandle{Pid: 603, StartUs: 12}, Pgid: 500, Name: "other user's", Foreign: true},
	}
	pids := func(g Groups) []int {
		var out []int
		for _, m := range CallTargets(procs, nil, "c1", g) {
			out = append(out, m.H.Pid)
		}
		return out
	}
	retry := Groups{Leaders: []core.ProcHandle{leader}, Retry: true, Seen: []core.ProcHandle{leader, survivor}}
	if got := pids(retry); !slices.Equal(got, []int{510}) {
		t.Errorf("violates I3: the retry took %v, want only the survivor its first stop found, [510]", got)
	}
	if got := pids(Groups{Leaders: []core.ProcHandle{leader}}); !slices.Equal(got, []int{510, 601, 602}) {
		t.Errorf("the first stop took %v, want the group's processes but another user's, [510 601 602]", got)
	}
}
