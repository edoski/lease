package core

import "testing"

// openAs opens call id as owner's, inside parent's tree when parent is set,
// and returns its answer's refusal, nil if it was let in or waits.
func (a *admission) openAs(id, parent CallID, owner OwnerURI, ask Ask) *Refusal {
	a.req++
	a.reqs[a.req] = id
	effs := drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: id, Owner: owner, Admitted: parent}, Ask: ask})
	a.answers(effs)
	if r := replyTo(effs, a.req); r != nil {
		return r.Refusal
	}
	return nil
}

// The shape of 5 Dec, 00:44 to 01:10: a plain run that runs for hours (a
// server on a port), and a hook outside every thread that asks --quiet
// for each sandbox teardown, every two minutes. Each teardown took the
// queue's head and drained the machine's future for nothing; the timing
// run that came behind one waited at its back. A run no agent owns is
// refused --quiet (I22), so the timing run is the head at once.
func TestARunNoAgentOwnsIsRefusedQuiet(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("srv@1", "", Light{}) // the long plain run
	for i, id := range []CallID{"t1@1", "t2@1", "t3@1"} {
		a.at(Seconds(1060 + 120*i))
		rf := a.openAs(id, "", OwnerURI{}, QuietWaiting{}) // a teardown from a hook
		if rf == nil || rf.Line() != NoOwnerQuiet().Line() {
			t.Fatalf("a quiet run with no owner got %v, want its refusal", rf)
		}
		if a.s.Calls[id] != nil {
			t.Fatalf("%s is open after its refusal", id)
		}
	}
	a.at(1300)
	a.open("q@1", "", QuietWaiting{}) // the timing run
	if len(a.s.Queue) != 1 || a.s.Queue[0] != "q@1" {
		t.Fatalf("the queue is %v, want the timing run alone at its head", a.s.Queue)
	}
	a.end("srv@1")
	a.is(map[CallID]string{"q@1": "QuietHeld"})
}

// A run with no owner is still let in plain, and a call inside a running
// tree is that tree's work whatever it asks (I15): with no owner it runs
// as light work, never refused.
func TestNoOwnerRunsPlainAndInsideATree(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	if rf := a.openAs("p@1", "", OwnerURI{}, Light{}); rf != nil {
		t.Fatalf("a plain run with no owner was refused: %s", rf.Line())
	}
	if rf := a.openAs("n@1", "p@1", OwnerURI{}, QuietWaiting{}); rf != nil {
		t.Fatalf("a quiet call inside a running tree was refused: %s", rf.Line())
	}
	a.is(map[CallID]string{"p@1": "Light", "n@1": "Light"})
	if want := "lease: refused: quiet: no owner; quiet holds the machine for an agent's timing run, and a run no agent owns has none; next: lease run -- <cmd…> runs it plain; a timing run starts from its agent, which sets the owner"; NoOwnerQuiet().Line() != want {
		t.Errorf("got  %s\nwant %s", NoOwnerQuiet().Line(), want)
	}
}
