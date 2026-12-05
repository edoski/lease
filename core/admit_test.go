package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// admission is a state of calls opened one by one, each answered or not.
type admission struct {
	t    *testing.T
	s    *State
	now  Instant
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
	a.answers(drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: id, Owner: testOwner, Admitted: parent}, Ask: ask}))
}

// at moves the clock to t seconds and delivers the Tick the daemon would.
func (a *admission) at(t Seconds) {
	a.now = Instant(0).Add(t)
	a.deliver(Tick{Now: a.now})
}

// end ends call id now.
func (a *admission) end(id CallID) { a.deliver(End{Call: id, Now: a.now}) }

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
	a.end("1@1")
	a.is(map[CallID]string{"2@1": "QuietHeld", "3@1": "Light"})
	a.end("2@1")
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

// A light call waits on a held quiet at most LightWaitMax, then runs
// beside it, counted on the hold (I17).
func TestLightWaitsOnAHoldAtMostLightWaitMax(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", QuietWaiting{})
	a.at(1010)
	a.open("2@1", "", Light{})
	a.at(1010 + LightWaitMax - 1)
	a.is(map[CallID]string{"1@1": "QuietHeld", "2@1": "Light"})
	if a.ans["2@1"] {
		t.Fatal("light work ran beside a hold before LightWaitMax")
	}
	if at, _ := Deadline(a.s); at != Instant(0).Add(1010+LightWaitMax) {
		t.Fatalf("the next deadline is %d, want the light call's bound", at)
	}
	a.at(1010 + LightWaitMax)
	a.is(map[CallID]string{"1@1": "QuietHeld", "2@1": "Light"})
	if h := a.s.Calls["1@1"].Admission.(QuietHeld); h.Disturbed != 1 {
		t.Fatalf("the hold counts %d disturbances, want 1", h.Disturbed)
	}
	want := []string{"quiet disturbed by 1 call: each waited 30s, then ran beside it"}
	if got := EndWarn(a.s.Calls["1@1"]); !slices.Equal(got, want) {
		t.Fatalf("EndWarn %q, want %q", got, want)
	}
}

// The queue's head holds new light work back only during its one drain
// window: past it light work runs at once, and the head keeps its place
// until nothing outside its tree runs (I17).
func TestTheHeadDrainsOnce(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{})
	a.open("2@1", "", QuietWaiting{})
	a.at(1001)
	a.open("3@1", "", Light{})
	a.is(map[CallID]string{"2@1": "QuietWaiting", "3@1": "Light"})
	if a.ans["3@1"] {
		t.Fatal("light work ran during the head's drain window")
	}
	a.at(1000 + LightWaitMax)
	if !a.ans["3@1"] {
		t.Fatal("light work still waits past the drain window")
	}
	a.at(1100)
	a.open("4@1", "", Light{})
	a.is(map[CallID]string{"2@1": "QuietWaiting", "4@1": "Light"})
	if !a.ans["4@1"] {
		t.Fatal("light work waits on a head whose drain window is over")
	}
	for _, id := range []CallID{"1@1", "3@1", "4@1"} {
		a.end(id)
	}
	a.is(map[CallID]string{"2@1": "QuietHeld"})
}

// A hold lapses at QuietHoldMax: the call runs on as light work, the next
// quiet waits for it like any outside work, and its end warns (I18).
func TestAHoldLapses(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", QuietWaiting{})
	a.open("2@1", "", QuietWaiting{})
	a.at(1000 + QuietHoldMax - 1)
	a.is(map[CallID]string{"1@1": "QuietHeld", "2@1": "QuietWaiting"})
	a.at(1000 + QuietHoldMax)
	a.is(map[CallID]string{"1@1": "Light", "2@1": "QuietWaiting"})
	want := []string{"quiet lapsed after 30m0s: the run past it was not on a quiet machine"}
	if got := EndWarn(a.s.Calls["1@1"]); !slices.Equal(got, want) {
		t.Fatalf("EndWarn %q, want %q", got, want)
	}
	a.end("1@1")
	a.is(map[CallID]string{"2@1": "QuietHeld"})
}

// An urgent quiet goes ahead of every waiting quiet that is not urgent,
// urgent ones in the order they opened; nothing held is preempted (I19).
func TestUrgentGoesAheadAndPreemptsNothing(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", QuietWaiting{})
	a.at(1001)
	a.open("2@1", "", QuietWaiting{})
	a.at(1002)
	a.open("3@1", "", QuietWaiting{Urgent: "prod down"})
	a.at(1003)
	a.open("4@1", "", QuietWaiting{Urgent: "a user is blocked"})
	a.is(map[CallID]string{"1@1": "QuietHeld"})
	if !slices.Equal(a.s.Queue, []CallID{"3@1", "4@1", "2@1"}) {
		t.Fatalf("queue %v, want the urgent calls first, in order", a.s.Queue)
	}
	a.end("1@1")
	a.is(map[CallID]string{"3@1": "QuietHeld", "4@1": "QuietWaiting", "2@1": "QuietWaiting"})
}

func TestQuietWaitingLine(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{})
	a.open("2@1", "", QuietWaiting{Urgent: "prod down"})
	line := func(req ReqID) string { // the line at --max; the call waits on after it, as if its CLI reran
		t.Helper()
		defer func() { a.s.CallWaits[a.reqs[req]] = req }()
		for _, e := range drive(t, a.s, Expired{Req: req, Now: a.now}) {
			if r, ok := e.(Reply); ok && r.Refusal != nil {
				return r.Refusal.Line()
			}
		}
		t.Fatalf("request %d got no line", req)
		return ""
	}
	for _, c := range []struct {
		at   Seconds
		req  ReqID
		open bool
		want string
	}{
		{1000, 2, false, "lease: waiting: quiet: urgent, 0 ahead, 1 running outside it: pid 0 (?), by t3:thread/x, open 0s; drains in 30m0s; next: rerun with run_in_background and --max 3600"},
		{1000 + QuietDrainAfter + 60, 2, false, "lease: waiting: quiet: urgent, 0 ahead, 1 running outside it: pid 0 (?), by t3:thread/x, open 31m0s; draining for 1m0s, refused in 29m0s if they still run; next: rerun with run_in_background and --max 3600"},
		{1000 + QuietDrainAfter + 120, 3, true, "lease: waiting: draining for quiet: 1 running; the head is pid 0 (?), by t3:thread/x, waiting 32m0s; next: lease why 2@1, or rerun with run_in_background and --max 3600"},
	} {
		a.at(c.at)
		if c.open {
			a.open(CallID(fmt.Sprintf("%d@1", c.req)), "", Light{})
		}
		if got := line(c.req); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
	a.end("1@1") // 2@1 is held, drained
	a.at(1000 + QuietDrainAfter + 180)
	a.open("4@1", "", Light{})
	if got, want := line(4), "lease: waiting: quiet: pid 0 (?), by t3:thread/x, holds the drained machine for 1m0s, at most 29m0s more; next: lease why 2@1, or rerun with run_in_background and --max 3600"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if ClassWaiting.Exit() != 3 {
		t.Fatal("waiting does not exit 3")
	}
}

func TestCheckUrgent(t *testing.T) {
	for _, c := range []struct {
		why   string
		quiet bool
		ok    bool
	}{
		{"prod down", true, true}, {"prod down", false, false}, {"", true, false},
		{"two\nlines", true, false}, {strings.Repeat("x", MaxUrgent), true, true}, {strings.Repeat("x", MaxUrgent+1), true, false},
	} {
		if rf := CheckUrgent(c.why, c.quiet); (rf == nil) != c.ok {
			t.Errorf("CheckUrgent(%q, %v) = %v", c.why, c.quiet, rf)
		}
	}
}

// A light call whose open was answered before a daemon restart runs its
// command: its CLI's re-attach is answered at once and never waits, so it
// reads as running, and a quiet call is not held beside it (I18).
func TestARunningLightCallReattachesAtOnce(t *testing.T) {
	a := newAdmission(t)
	a.open("1@1", "", Light{})
	a.open("2@1", "", QuietWaiting{})
	a.is(map[CallID]string{"1@1": "Light", "2@1": "QuietWaiting"})
	var calls []Call
	for _, id := range sortedCalls(a.s) {
		calls = append(calls, a.s.Calls[id].Clone())
	}
	a.s, _ = Recover(nil, calls, Observed{CLIs: map[CallID]bool{"1@1": true, "2@1": true}})
	a.req++
	a.reqs[a.req] = "1@1"
	effs := drive(t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: "1@1", Owner: testOwner}, Reattach: true})
	answered := false
	for _, e := range effs {
		if r, ok := e.(Reply); ok && r.Req == a.req && r.Refusal == nil {
			answered = true
		}
	}
	if !answered || !Running(a.s, a.s.Calls["1@1"]) {
		t.Errorf("the re-attach of a running light call: answered %v, running %v; want both", answered, Running(a.s, a.s.Calls["1@1"]))
	}
	if _, held := a.s.Calls["2@1"].Admission.(QuietHeld); held {
		t.Error("violates I18: quiet held beside a light call whose command runs")
	}
}

// Below the memory floor a new call from outside every running tree waits,
// with the numbers in its --max line; a call inside a running tree runs at
// once; a reading between the floor and its resume level holds the wait,
// and one at the resume level lets the call in (I21).
func TestMemoryFloorHoldsNewWork(t *testing.T) {
	const gib = Bytes(1 << 30)
	a := newAdmission(t)
	a.open("1@1", "", Light{})
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: 2 * gib, Floor: 4 * gib}})
	a.open("2@1", "", Light{})
	a.open("3@1", "1@1", Light{})
	a.open("4@1", "", QuietWaiting{})
	a.is(map[CallID]string{"1@1": "Light", "2@1": "Light", "3@1": "Light", "4@1": "QuietWaiting"})
	if a.ans["2@1"] || !a.ans["3@1"] {
		t.Fatalf("below the floor: outside call let in %v, nested call let in %v", a.ans["2@1"], a.ans["3@1"])
	}
	effs := drive(t, a.s, Expired{Req: 2, Now: a.now})
	if r := effs[len(effs)-1].(Reply); r.Refusal == nil || r.Refusal.Error() != "waiting: memory: 2.0 GiB available, floor 4.0 GiB; new work waits until 5.0 GiB is; next: rerun with run_in_background and --max 3600" {
		t.Fatalf("--max line: %v", r.Refusal)
	}
	a.end("2@1") // its CLI exits 3
	a.open("5@1", "", Light{})
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: 4*gib + gib/2, Floor: 4 * gib}})
	if a.ans["5@1"] {
		t.Fatal("let in between the floor and its resume level")
	}
	a.end("1@1")
	a.end("3@1")
	a.is(map[CallID]string{"4@1": "QuietWaiting"}) // nothing runs, but memory holds the head
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: 5 * gib, Floor: 4 * gib}})
	a.is(map[CallID]string{"4@1": "QuietHeld", "5@1": "Light"}) // 5@1 now waits on the hold, at most LightWaitMax
	a.end("4@1")
	if !a.ans["5@1"] {
		t.Fatal("still waits at the resume level")
	}
}

// A new exec opened below the floor holds its lease but neither uses it nor
// starts its command; the reading that ends the hold makes its use, whose
// listener check comes first (I8), so an exec on a lease whose port a
// foreign process took is refused, never started (I21).
func TestAnExecBelowTheFloorWaitsThenChecksItsLease(t *testing.T) {
	const gib = Bytes(1 << 30)
	s, l := readyLauncher(t, true)
	Reduce(s, Memory{Reading: Reading{Avail: gib, Floor: 4 * gib}})
	open := Reduce(s, Open{Req: 9, Call: Call{ID: "50@1", CLI: ProcHandle{Pid: 50, StartUs: 1}, Owner: testOwner, Exec: l.ID}})
	for _, e := range open {
		switch e.(type) {
		case CheckListeners, StartExec:
			t.Fatalf("below the floor the exec went on: %T", e)
		}
	}
	if _, held := s.Leases[l.ID].Holds[HeldByCall{"50@1"}]; !held {
		t.Fatal("the waiting exec does not hold its lease")
	}
	freed := Reduce(s, Memory{Reading: Reading{Avail: 8 * gib, Floor: 4 * gib}})
	var check *CheckListeners
	for _, e := range freed {
		switch e := e.(type) {
		case CheckListeners:
			check = &e
		case StartExec:
			t.Fatal("the exec started before its lease's listener check")
		}
	}
	if check == nil {
		t.Fatalf("memory freed and the exec did not use its lease: %v", freed)
	}
	var ls []Listener
	for _, p := range check.Ports {
		ls = append(ls, Listener{Port: p, Found: true, Owner: LeaseMark{ID: "other-k9999", Step: "web"}})
	}
	out := Reduce(s, Checked{ID: l.ID, Listeners: ls})
	for _, e := range out {
		if _, ok := e.(StartExec); ok {
			t.Fatal("the exec started on a lease a foreign process serves")
		}
	}
	if r := replyTo(out, 9); r == nil || r.Refusal == nil {
		t.Fatalf("the exec was not refused: %v", out)
	}
}

// An exec re-attaching after a daemon restart is not held below the floor:
// its command may already run, and holding it to its --max would end the
// call and stop that command (I13).
func TestAReattachingExecIsNotHeldBelowTheFloor(t *testing.T) {
	_, l := readyLauncher(t, true)
	call := Call{ID: "42@7", CLI: ProcHandle{Pid: 42, StartUs: 7}, Owner: testOwner, Exec: l.ID, Admission: Light{}}
	s, _ := Recover([]Lease{l.Clone()}, []Call{call}, Observed{Alive: map[ProcHandle]bool{}, CLIs: map[CallID]bool{call.ID: true}})
	Reduce(s, Memory{Reading: Reading{Avail: 1 << 30, Floor: 4 << 30}})
	out := drive(t, s, Open{Req: 9, Call: call})
	for _, e := range out {
		if x, ok := e.(StartExec); ok && x.Call == call.ID {
			return
		}
	}
	t.Fatalf("the re-attaching exec was held: %v", out)
}
