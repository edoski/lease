package platform

import (
	"fmt"
	"slices"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
)

// KillCap is how long a kill goes on sending KILL before it fails: a
// process that outlives it is stuck in the kernel or out of lease's reach.
const KillCap = 5 * time.Second

// Kill is one kill as both backends run it: sig to each target once, by
// verified identity, up to grace for them to go, then KILL until none is
// left. While it waits it checks the targets it knows every 5 ms, and reads
// them again when one exits or every 100 ms, so a target born during the
// stop, such as a launcher's late child, gets sig too.
type Kill struct {
	What    string                   // what is killed, for the error: "<key>/<step>", "call <id>"
	Targets func() ([]Member, error) // the targets alive now, by pid
	Same    func(core.ProcHandle) bool
	Send    func(core.ProcHandle, syscall.Signal) // only to a process still the same (I3)
	// BeforeKill runs before each round of KILL with that round's targets:
	// Linux's cgroup.kill of a scope or slice that holds only targets.
	BeforeKill func([]Member)
}

// Run kills, and returns the targets its first read found.
func (k Kill) Run(sig core.Signal, grace time.Duration) ([]Member, error) {
	s, err := SignalOf(sig)
	if err != nil {
		return nil, err
	}
	var first []Member
	deadline := time.Now().Add(grace)
	sent := map[core.ProcHandle]bool{}
	var killing, read time.Time
	var ms []Member
	for {
		now := time.Now()
		gone := slices.ContainsFunc(ms, func(m Member) bool { return !k.Same(m.H) })
		if first == nil || gone || now.Sub(read) >= 100*time.Millisecond || !killing.IsZero() {
			if ms, err = k.Targets(); err != nil {
				return first, err
			}
			if first == nil {
				first = append([]Member{}, ms...)
			}
			if len(ms) == 0 {
				return first, nil
			}
			read = now
		}
		if killing.IsZero() && !now.Before(deadline) {
			killing = now
		}
		if !killing.IsZero() && now.Sub(killing) > KillCap {
			return first, fmt.Errorf("kill %s: %d processes survive SIGKILL", k.What, len(ms))
		}
		if !killing.IsZero() && k.BeforeKill != nil {
			k.BeforeKill(ms)
		}
		for _, m := range ms {
			switch {
			case !killing.IsZero():
				k.Send(m.H, syscall.SIGKILL)
			case !sent[m.H]:
				k.Send(m.H, s)
				sent[m.H] = true
			}
		}
		time.Sleep(5 * time.Millisecond) // bounded by grace plus KillCap; no lifecycle timer
	}
}
