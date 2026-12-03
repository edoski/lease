package core

import (
	"fmt"
	"testing"
)

// admission is a state of calls opened one by one, each answered or not.
type admission struct {
	t    *testing.T
	s    *State
	req  ReqID
	reqs map[ReqID]CallID
	ans  map[CallID]bool // answered: let in
}

func newAdmission(t *testing.T) *admission {
	return &admission{t: t, s: NewState(), reqs: map[ReqID]CallID{}, ans: map[CallID]bool{}}
}

// open opens call id, inside parent's tree when parent is set.
func (a *admission) open(id, parent CallID, ask Ask) {
	a.req++
	a.reqs[a.req] = id
	a.answers(drive(a.t, a.s, Open{Req: a.req, Call: Call{ID: id, Owner: testOwner, Admitted: parent}, Ask: ask}))
}

// answers records the calls effs let in.
func (a *admission) answers(effs []Effect) {
	for _, e := range effs {
		if r, ok := e.(Reply); ok && r.Refusal == nil {
			a.ans[a.reqs[r.Req]] = true
		}
	}
}

func (a *admission) deliver(in Input) { a.answers(drive(a.t, a.s, in)) }

// is checks each call's admission, and that a call is answered iff it may run.
func (a *admission) is(want map[CallID]string) {
	a.t.Helper()
	for id, w := range want {
		c := a.s.Calls[id]
		got := "gone"
		if c != nil {
			got = fmt.Sprintf("%T", c.Admission)[len("core."):]
		}
		if got != w {
			a.t.Errorf("%s is %s, want %s", id, got, w)
		}
		if c != nil && a.ans[id] != Running(a.s, c) {
			a.t.Errorf("%s answered %v, running %v", id, a.ans[id], Running(a.s, c))
		}
	}
}

func heavy(d Milli) HeavyWaiting { return HeavyWaiting{Work: "render", Demand: d} }

// Heavy work runs as much at once as the machine's free CPU takes; the
// first always runs, whatever the outside load.
func TestHeavyRunsWhatFits(t *testing.T) {
	a := newAdmission(t)
	a.deliver(Capacity{Cores: 12, IdleMilli: 12000})
	a.open("1@1", "", heavy(3000))
	a.open("2@1", "", heavy(3000))
	a.open("3@1", "", heavy(3000))
	a.open("4@1", "", heavy(4000)) // 3000 left
	a.open("5@1", "", heavy(1000)) // fits, but never overtakes 4@1
	a.is(map[CallID]string{"1@1": "HeavyRunning", "2@1": "HeavyRunning", "3@1": "HeavyRunning", "4@1": "HeavyWaiting", "5@1": "HeavyWaiting"})

	// the three ramped to 2000 each: what they did not yet use stays theirs
	a.deliver(Capacity{Cores: 12, IdleMilli: 6000, Using: map[CallID]Milli{"1@1": 2000, "2@1": 2000, "3@1": 2000}})
	a.is(map[CallID]string{"4@1": "HeavyWaiting"}) // 6000 - 3×1000 = 3000 free
	a.deliver(Capacity{Cores: 12, IdleMilli: 7500, Using: map[CallID]Milli{"1@1": 3000, "2@1": 2500, "3@1": 3000}})
	a.is(map[CallID]string{"4@1": "HeavyRunning", "5@1": "HeavyRunning"}) // 7000 free: 4000, then 1000

	a.deliver(End{Call: "1@1"})
	a.is(map[CallID]string{"1@1": "gone"})
	if len(a.s.Queue) != 0 {
		t.Fatalf("queue %v", a.s.Queue)
	}
}

func TestHeavyFirstRunsUnderOutsideLoad(t *testing.T) {
	a := newAdmission(t)
	a.deliver(Capacity{Cores: 12, IdleMilli: 200})
	a.open("1@1", "", heavy(12000))
	a.open("2@1", "", heavy(500))
	a.is(map[CallID]string{"1@1": "HeavyRunning", "2@1": "HeavyWaiting"})
	a.deliver(End{Call: "1@1"})
	a.is(map[CallID]string{"2@1": "HeavyRunning"})
}

// Quiet waits for heavy work to drain, heavy work queued after it waits
// for it, and light work waits while a quiet is queued or held.
func TestQuietDrainsHeavy(t *testing.T) {
	a := newAdmission(t)
	a.deliver(Capacity{Cores: 12, IdleMilli: 12000})
	a.open("1@1", "", heavy(2000))
	a.open("2@1", "", QuietWaiting{})
	a.open("3@1", "", heavy(1000))
	a.open("4@1", "", Light{})
	a.is(map[CallID]string{"1@1": "HeavyRunning", "2@1": "QuietWaiting", "3@1": "HeavyWaiting", "4@1": "Light"})
	if a.ans["4@1"] {
		t.Fatal("light work ran past a queued quiet")
	}
	a.deliver(End{Call: "1@1"})
	a.is(map[CallID]string{"2@1": "QuietHeld", "3@1": "HeavyWaiting"})
	a.deliver(End{Call: "2@1"})
	a.is(map[CallID]string{"3@1": "HeavyRunning", "4@1": "Light"})
	if !a.ans["4@1"] {
		t.Fatal("light work still waits with no quiet")
	}
}

// Work started inside a running call's tree is that call's work: it waits
// on nothing, whatever it asks (I15).
func TestTreeWorkNeverWaits(t *testing.T) {
	a := newAdmission(t)
	a.deliver(Capacity{Cores: 12, IdleMilli: 0})
	a.open("1@1", "", heavy(12000))
	a.open("2@1", "", QuietWaiting{})
	a.open("3@1", "1@1", heavy(12000))
	a.open("4@1", "1@1", QuietWaiting{})
	a.open("5@1", "4@1", Light{})
	a.is(map[CallID]string{"2@1": "QuietWaiting", "3@1": "Light", "4@1": "Light", "5@1": "Light"})
	for _, id := range []CallID{"3@1", "4@1", "5@1"} {
		if !a.ans[id] {
			t.Fatalf("%s waits inside a running tree", id)
		}
	}
}

func TestHeavyWaitingLine(t *testing.T) {
	a := newAdmission(t)
	a.deliver(Capacity{Cores: 12, IdleMilli: 2500})
	a.open("1@1", "", heavy(4000))
	a.open("2@1", "", heavy(4000))
	a.open("3@1", "", heavy(4000))
	var line string
	for _, e := range drive(t, a.s, Expired{Req: 3}) {
		if r, ok := e.(Reply); ok && r.Refusal != nil {
			line = r.Refusal.Line()
		}
	}
	want := "lease: waiting: heavy: 1 ahead, 9.5/12 cores busy; next: rerun with run_in_background and --max 3600"
	if line != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
	if ClassWaiting.Exit() != 3 {
		t.Fatal("waiting does not exit 3")
	}
}
