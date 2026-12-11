package core

import (
	"strings"
	"testing"
)

// openUsing opens call id from outside every tree, its work recorded at cpu
// milli-cores.
func (a *admission) openUsing(id CallID, cpu Milli, ask Ask) {
	a.req++
	a.reqs[a.req] = id
	a.answers(drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: id, Owner: testOwner, CPU: cpu}, Ask: ask}))
}

// cores gives the core a reading of a machine with n cores and memory to
// spare.
func (a *admission) cores(n int) {
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: 64 << 30, Floor: 1 << 30, Cores: n}})
}

// A quiet call keeps the cores its work used, and one more, not the whole
// machine: plain runs whose recorded use fits in the rest run beside its
// hold, and one that does not waits until room frees or the hold ends
// (I18). Between 5 and 11 Dec plain runs waited 20.5 agent-hours on the
// Mac and 15.5 on OVH behind holds of timing runs that used 1 or 2 cores.
func TestAQuietRunKeepsItsReserveAndOtherWorkFits(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.openUsing("q@1", 1800, QuietWaiting{}) // 2 cores and 1 more: 9 left
	a.openUsing("p1@1", 4000, Light{})
	a.openUsing("p2@1", 4500, Light{})
	a.openUsing("p3@1", 1000, Light{})
	a.is(map[CallID]string{"q@1": "QuietHeld", "p1@1": "Light", "p2@1": "Light", "p3@1": "Light"})
	for id, want := range map[CallID]bool{"p1@1": true, "p2@1": true, "p3@1": false} {
		if a.ans[id] != want {
			t.Fatalf("%s let in %v beside a hold of 3 of 12 cores with 8.5 taken, want %v", id, a.ans[id], want)
		}
	}
	a.end("p2@1")
	if !a.ans["p3@1"] {
		t.Fatal("a run that fits once another ended still waits beside the hold")
	}
	if Reserve(a.s, a.s.Calls["q@1"]) != 3000 || Spare(a.s, a.s.Calls["q@1"]) != 9000 {
		t.Fatalf("reserve %d, spare %d; want 3000 and 9000", Reserve(a.s, a.s.Calls["q@1"]), Spare(a.s, a.s.Calls["q@1"]))
	}
}

// A quiet call is held while other work runs, once that work fits beside
// its reserve: it no longer waits for the machine to empty.
func TestAQuietRunIsHeldBesideWorkThatFits(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.openUsing("p1@1", 6000, Light{})
	a.openUsing("q@1", 900, QuietWaiting{}) // 2 cores kept, 10 left
	a.is(map[CallID]string{"p1@1": "Light", "q@1": "QuietHeld"})
	a.openUsing("p2@1", 5000, Light{})
	a.is(map[CallID]string{"q@1": "QuietHeld", "p2@1": "Light"})
	if a.ans["p2@1"] {
		t.Fatal("a run that does not fit beside the hold ran")
	}
	a.end("q@1")
	a.openUsing("q2@1", 900, QuietWaiting{})
	a.is(map[CallID]string{"q2@1": "QuietWaiting"}) // 11 cores run: no room for its 2
	if a.ans["q2@1"] {
		t.Fatal("a quiet run was held with 11 of 12 cores expected busy beside it")
	}
	a.end("p2@1")
	a.is(map[CallID]string{"q2@1": "QuietHeld"})
}

// --alone keeps the whole machine, as every hold did before reserves: a
// quiet run that needs the machine to itself asks for it.
func TestAnAloneQuietRunKeepsTheMachine(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.openUsing("q@1", 1000, QuietWaiting{Alone: true})
	a.openUsing("p1@1", 500, Light{})
	a.is(map[CallID]string{"q@1": "QuietHeld", "p1@1": "Light"})
	if a.ans["p1@1"] {
		t.Fatal("a plain run ran beside an --alone hold")
	}
	a.end("q@1")
	if !a.ans["p1@1"] {
		t.Fatal("the plain run still waits after the --alone hold ended")
	}
}

// Work lease has not recorded, and a machine whose cores it has not read,
// keep the whole machine: a reserve needs both numbers.
func TestAnUnrecordedQuietRunKeepsTheMachine(t *testing.T) {
	for name, setup := range map[string]func(a *admission){
		"unrecorded work": func(a *admission) { a.cores(12); a.openUsing("q@1", 0, QuietWaiting{}) },
		"unknown cores":   func(a *admission) { a.openUsing("q@1", 1000, QuietWaiting{}) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newAdmission(t)
			setup(a)
			a.openUsing("p1@1", 100, Light{})
			a.is(map[CallID]string{"q@1": "QuietHeld", "p1@1": "Light"})
			if a.ans["p1@1"] {
				t.Fatal("a plain run ran beside a hold with no reserve to measure it by")
			}
		})
	}
}

// A run that does not fit beside a hold says why at its --max: the hold,
// what runs beside it and what the run needs.
func TestARunKeptBackByAReserveSaysWhy(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.openUsing("q@1", 2000, QuietWaiting{})
	a.openUsing("p1@1", 8000, Light{})
	a.openUsing("p2@1", 2000, Light{})
	var line string
	for req, id := range a.reqs {
		if id == "p2@1" {
			for _, e := range drive(t, a.s, Expired{Req: req, Now: a.now}) {
				if r, ok := e.(Reply); ok && r.Refusal != nil {
					line = r.Refusal.Error()
				}
			}
		}
	}
	for _, want := range []string{"holds 3 of 12 cores for 0s", "work beside it expects 8 of the 9 cores it leaves, and this run 2"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the waiting line %q does not say %q", line, want)
		}
	}
}
