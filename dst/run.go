package dst

import (
	"github.com/edoski/lease/core"
	"maps"
	"slices"
)

// maxEvents bounds one run; a run that does not go quiet within it is a
// liveness failure.
const maxEvents = 400000

// The machine in a run: 32 GiB, a 4 GiB floor, and the number of times
// memWalk moves what is available (I21); 12 cores, which a quiet hold's
// reserve shares with the work beside it (I18).
const (
	memTotal   core.Bytes = 32 << 30
	memFloor   core.Bytes = 4 << 30
	memChanges            = 40
	memCores              = 12
)

// memWalk moves the machine's available memory: below the floor one change
// in eight, between the floor and its resume level one in eight, else above
// it. The daemon reads each change within a second, as its sampler does,
// and once more before each open (requestFrom). The last change leaves the
// machine above the floor, so the run can go quiet.
func (s *Sim) memWalk(left int) {
	resume := core.Reading{Floor: memFloor}.Resume()
	switch r := s.rng.IntN(8); {
	case left <= 1:
		s.w.mem = memTotal / 2
	case r == 0:
		s.w.mem = core.Bytes(s.rng.Int64N(int64(memFloor)))
	case r == 1:
		s.w.mem = memFloor + core.Bytes(s.rng.Int64N(int64(resume-memFloor)))
	default:
		s.w.mem = resume + core.Bytes(s.rng.Int64N(int64(memTotal-resume)))
	}
	s.at(s.dur(0, 1000), true, func() { s.deliver(s.reading()) })
	if left > 1 {
		s.at(s.dur(500, 90_000), false, func() { s.memWalk(left - 1) })
	}
}

// reading is the daemon's reading of the machine's memory now, with what
// each running call with a recorded peak holds: up to a little past it, as
// a run's use moves around its peak.
func (s *Sim) reading() core.Memory {
	used := map[core.CallID]core.Bytes{}
	for _, id := range slices.Sorted(maps.Keys(s.st.Calls)) {
		if c := s.st.Calls[id]; c.Mem > 0 && core.Running(s.st, c) {
			used[id] = core.Bytes(s.rng.Int64N(int64(c.Mem + c.Mem/4)))
		}
	}
	return core.Memory{Now: s.now, Reading: core.Reading{Avail: s.w.mem, Floor: memFloor, Cores: memCores, Used: used}}
}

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
	s.at(0, false, func() { s.memWalk(memChanges) })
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
