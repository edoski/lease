package dst

import (
	"fmt"
	"strings"

	"github.com/edoski/lease/core"
)

// The riskiest assumption of the design is that seven states, three grades
// and the epoch express every teardown race. These schedules are its test: a
// lease is made ready, its owner ends, and at every distinct teardown stage a
// user arrives.

const raceRecipe = `lease = 1

[recipe.app]
dirs = ["home"]
ports = ["p1", "p2"]
export = { WEB = "http://127.0.0.1:${port.p1}", UP = "${out.url}" }

[[recipe.app.step]]
job = "migrate"
run = ["migrate"]
inputs = ["db/**"]

[[recipe.app.step]]
job = "up"
run = ["launch", "--port", "${port.p2}"]
leaves = true
converges = false
output = "json"
stop = ["launch", "stop"]

[[recipe.app.step]]
proc = "web"
run = ["server", "--port", "${port.p1}"]
ready = "tcp:p1"
stop = ["server", "drain"]

[[recipe.app.step]]
proc = "worker"
run = ["worker"]
`

// Stage is one point of a teardown: the lease's state and what of its queue
// is in flight.
type Stage struct {
	Kind   string
	Effect string
	Begun  bool
}

func (st Stage) String() string {
	if st.Effect == "" {
		return st.Kind
	}
	b := "queued"
	if st.Begun {
		b = "running"
	}
	return fmt.Sprintf("%s %s %s", st.Kind, st.Effect, b)
}

// RaceSim is a scripted run with one lease of owner o.
type RaceSim struct {
	*Sim
	O, H core.OwnerURI
	ID   core.LeaseID
	Home uint64
}

func newRace(seed uint64) *RaceSim {
	s := New(seed, Config{})
	s.src = raceRecipe
	s.load(raceRecipe)
	r := &RaceSim{Sim: s, O: s.addOwner("o"), H: s.addOwner("h")}
	var rep core.Reply
	s.get(r.O, r.O, "", "app", func(x core.Reply) { rep = x })
	s.drain()
	if rep.Code != core.OK {
		s.violate("schedule", "the lease did not start: %+v", rep)
		return r
	}
	r.ID = rep.Lease
	r.Home = r.homeIno()
	return r
}

func (r *RaceSim) homeIno() uint64 {
	l := r.st.Leases[r.ID]
	if l == nil {
		return 0
	}
	for i, st := range l.Plan.Steps {
		if d, ok := st.(core.Dir); ok && d.Name == "home" {
			if m, ok := l.Runs[i].(core.DirMade); ok {
				return m.Ino
			}
		}
	}
	return 0
}

// stage reads the lease's current teardown stage.
func (r *RaceSim) stage() Stage {
	l := r.st.Leases[r.ID]
	if l == nil {
		return Stage{Kind: "removed"}
	}
	st := Stage{Kind: kindOf(l.State)}
	if sh, ok := l.State.(core.Shed); ok && sh.EndedSeen != 0 {
		st.Kind = "shed-ended-seen"
	}
	if q := r.queues[core.Queue{Lease: r.ID}]; q != nil && q.flight != nil {
		st.Effect = strings.TrimPrefix(fmt.Sprintf("%T", q.flight.e), "core.")
		st.Begun = q.begun
	}
	return st
}

// teardown ends the owner and steps the run one event at a time, calling at
// for each new stage; at returns true to stop there.
func (r *RaceSim) teardown(at func(i int, st Stage) bool) []Stage {
	r.owners[r.O].active = false
	r.deliver(core.Hint{}) // the settle is noticed at the next CLI call
	var seen []Stage
	last := Stage{}
	for r.err == nil {
		st := r.stage()
		if st != last {
			seen = append(seen, st)
			last = st
			if at != nil && at(len(seen)-1, st) {
				return seen
			}
			if st.Kind == "removed" {
				return seen
			}
		}
		if st.Kind == "shed-ended-seen" && (r.q.Len() == 0) {
			r.deliver(core.Hint{}) // the confirm waits for an outside event
			continue
		}
		if !r.step() {
			if st.Kind == "shed" || st.Kind == "shed-ended-seen" {
				r.deliver(core.Hint{})
				continue
			}
			return seen
		}
	}
	return seen
}

// Stages lists every distinct teardown stage of the race recipe.
func Stages(seed uint64) ([]Stage, error) {
	r := newRace(seed)
	seen := r.teardown(nil)
	return seen, r.err
}

// GetAtStage runs the teardown to stage i, then the owner, reopened, runs
// `lease get app`, and a holder runs `lease get <id>`. Before the delete
// commit both resume the same lease with its data; after it the id is gone
// and the name makes a new lease.
func GetAtStage(seed uint64, i int) (Stage, error) {
	r := newRace(seed)
	if r.err != nil {
		return Stage{}, r.err
	}
	var at Stage
	r.teardown(func(k int, st Stage) bool {
		if k == i {
			at = st
			return true
		}
		return false
	})
	if r.err != nil {
		return at, r.err
	}
	committed := strings.HasPrefix(at.Kind, "deleting") || at.Kind == "removed"
	r.owners[r.O].active = true
	var byName, byID core.Reply
	r.get(r.O, r.O, "", "app", func(x core.Reply) { byName = x })
	r.use(r.ID, r.H, "", func(x core.Reply) { byID = x })
	r.drain()
	if r.err != nil {
		return at, r.err
	}
	switch {
	case !committed:
		if byName.Code != core.OK || byName.Lease != r.ID {
			return at, fmt.Errorf("stage %s: get app answered %+v, want the same lease %s", at, byName, r.ID)
		}
		if byID.Code != core.OK || byID.Lease != r.ID {
			return at, fmt.Errorf("stage %s: get %s answered %+v", at, r.ID, byID)
		}
		if ino := r.homeIno(); ino != r.Home {
			return at, fmt.Errorf("stage %s: home is a new folder (%d, was %d): data lost", at, ino, r.Home)
		}
		if _, ready := r.st.Leases[r.ID].State.(core.Ready); !ready {
			return at, fmt.Errorf("stage %s: lease is %s after the get", at, kindOf(r.st.Leases[r.ID].State))
		}
	default:
		if byName.Code != core.OK || byName.Lease == r.ID {
			return at, fmt.Errorf("stage %s: get app answered %+v, want a new lease", at, byName)
		}
		if byID.Code != core.Refused || !strings.HasPrefix(byID.Line, "gone") {
			return at, fmt.Errorf("stage %s: get %s answered %+v, want gone", at, r.ID, byID)
		}
	}
	r.quiesce()
	return at, r.err
}

// MisreadCorrects: the owner stays active, but its source misreads Ended for
// a while. The lease sheds (reversible) and may journal its first Ended read;
// the correct read that follows clears it, nothing is deleted, and the next
// get resumes the lease with its data.
func MisreadCorrects(seed uint64, window core.Instant) (reached string, err error) {
	r := newRace(seed)
	if r.err != nil {
		return "", r.err
	}
	r.onReduce = func(core.Input) {
		switch st := r.st.Leases[r.ID].State.(type) {
		case core.Shedding:
			reached = max(reached, "1 shed")
		case core.Shed:
			if st.EndedSeen != 0 {
				reached = max(reached, "2 ended-seen")
			}
		default:
		}
	}
	other := r.addOwner("p")
	r.misreadUntil = r.now + window
	// another owner's work makes transitions, whose internal batches misread
	r.get(other, other, "", "app", nil)
	for r.err == nil && r.now < r.misreadUntil+sec {
		if !r.step() {
			break
		}
	}
	r.drain()
	r.deliver(core.Hint{})
	r.drain()
	r.deliver(core.Hint{})
	r.drain()
	r.onReduce = nil
	if r.err != nil {
		return reached, r.err
	}
	l := r.st.Leases[r.ID]
	if l == nil || r.o.deleting[r.ID] {
		return reached, fmt.Errorf("misread of %s: deleted", r.ID)
	}
	var rep core.Reply
	r.get(r.O, r.O, "", "app", func(x core.Reply) { rep = x })
	r.drain()
	if rep.Code != core.OK || rep.Lease != r.ID || r.homeIno() != r.Home {
		return reached, fmt.Errorf("misread of %s: get answered %+v, home %d (was %d)", r.ID, rep, r.homeIno(), r.Home)
	}
	r.quiesce()
	return reached, r.err
}
