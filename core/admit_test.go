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

// Light work runs at once, as much of it as is asked: nothing it waits on
// but quiet (§4.4).
func TestLightWorkRunsAtOnce(t *testing.T) {
	a := newAdmission(t)
	for _, id := range []CallID{"1@1", "2@1", "3@1", "4@1"} {
		a.open(id, "", Light{})
	}
	a.is(map[CallID]string{"1@1": "Light", "2@1": "Light", "3@1": "Light", "4@1": "Light"})
	for _, id := range []CallID{"1@1", "2@1", "3@1", "4@1"} {
		if !a.ans[id] {
			t.Fatalf("%s waits with no quiet around", id)
		}
	}
}

// Quiet waits for running work to drain, and light work waits while a
// quiet is queued or held.
func TestQuietDrainsRunningWork(t *testing.T) {
	a := newAdmission(t)
	a.open("1@1", "", Light{})
	a.open("2@1", "", QuietWaiting{})
	a.open("3@1", "", Light{})
	a.is(map[CallID]string{"1@1": "Light", "2@1": "QuietWaiting", "3@1": "Light"})
	if a.ans["3@1"] {
		t.Fatal("light work ran past a queued quiet")
	}
	a.deliver(End{Call: "1@1"})
	a.is(map[CallID]string{"2@1": "QuietHeld", "3@1": "Light"})
	a.deliver(End{Call: "2@1"})
	a.is(map[CallID]string{"3@1": "Light"})
	if !a.ans["3@1"] {
		t.Fatal("light work still waits with no quiet")
	}
}

// Work started inside a running call's tree is that call's work: it waits
// on nothing, whatever it asks (I15).
func TestTreeWorkNeverWaits(t *testing.T) {
	a := newAdmission(t)
	a.open("1@1", "", QuietWaiting{})
	a.open("2@1", "", QuietWaiting{})
	a.open("3@1", "1@1", QuietWaiting{})
	a.open("4@1", "3@1", Light{})
	a.is(map[CallID]string{"1@1": "QuietHeld", "2@1": "QuietWaiting", "3@1": "Light", "4@1": "Light"})
	for _, id := range []CallID{"3@1", "4@1"} {
		if !a.ans[id] {
			t.Fatalf("%s waits inside a running tree", id)
		}
	}
}

func TestQuietWaitingLine(t *testing.T) {
	a := newAdmission(t)
	a.open("1@1", "", Light{})
	a.open("2@1", "", QuietWaiting{})
	var line string
	for _, e := range drive(t, a.s, Expired{Req: 2}) {
		if r, ok := e.(Reply); ok && r.Refusal != nil {
			line = r.Refusal.Line()
		}
	}
	want := "lease: waiting: quiet; next: rerun the same command"
	if line != want {
		t.Fatalf("got  %s\nwant %s", line, want)
	}
	if ClassWaiting.Exit() != 3 {
		t.Fatal("waiting does not exit 3")
	}
}
