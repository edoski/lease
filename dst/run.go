package dst

import (
	"github.com/edoski/lease/core"
	"maps"
	"slices"
)

// maxEvents bounds one run; a run that does not go quiet within it is a
// liveness failure.
const maxEvents = 400000

// Run executes one seeded schedule: random agents and faults, then every
// owner ends and the run must go quiet with nothing left (L1).
func Run(seed uint64, cfg Config) *Sim {
	s := New(seed, cfg)
	s.src = s.genRecipes()
	if !s.load(s.src) {
		return s
	}
	for _, n := range []string{"a", "b", "c", "h"} {
		s.addOwner(n)
	}
	s.at(0, false, func() { s.tick(cfg.Actions) })
	s.drain()
	s.quiesce()
	return s
}

func (s *Sim) load(src string) bool {
	f, err := core.ParseRecipes([]byte(src))
	if err != nil {
		s.violate("parse", "%v\n%s", err, src)
		return false
	}
	s.file = f
	return true
}

func (s *Sim) drain() {
	for s.err == nil && s.step() {
		s.events++
		if s.events > maxEvents {
			s.violate("liveness", "no quiet after %d events", maxEvents)
		}
	}
}

// quiesce ends every owner and CLI, then lets outside events re-ask the
// owners until nothing is left, and checks L1.
func (s *Sim) quiesce() {
	if s.err != nil {
		return
	}
	s.misreadUntil, s.sourceDead = 0, false
	s.w.toolGone = map[string]bool{}
	s.w.killFails, s.w.killFailsUntil = 0, 0
	s.w.engineFails, s.w.engineFailsUntil = 0, 0
	s.drain()
	for _, u := range s.ownerList() {
		s.owners[u].active = false
	}
	for _, id := range slices.Sorted(maps.Keys(cliIDs(s.calls))) {
		s.cliExit(s.calls[core.CallID(id)])
	}
	for round, exits := 0, 0; round < 80 && s.err == nil; round++ {
		s.drain()
		if exits < 4 && s.o.stuckIdle() {
			exits++
			s.idleExit() // what a failed stop left is retried by the next start
			continue
		}
		if s.st != nil && len(s.st.Leases) == 0 && len(s.st.Calls) == 0 {
			break
		}
		s.deliver(core.Hint{})
	}
	s.drain()
	if s.err == nil {
		s.o.quiescent()
	}
}

func cliIDs(m map[core.CallID]*cli) map[string]bool {
	o := map[string]bool{}
	for k := range m {
		o[string(k)] = true
	}
	return o
}
