package core

import (
	"strings"
	"testing"
)

// openAs opens call id as owner's, inside parent's tree when parent is set,
// and returns its answer's refusal, nil if it was let in or waits.
func (a *admission) openAs(id, parent CallID, owner OwnerURI, ask Ask) *Refusal {
	return a.openCall(Call{ID: id, Owner: owner, Admitted: parent}, ask)
}

// openCall opens c now, as openAs does.
func (a *admission) openCall(c Call, ask Ask) *Refusal {
	a.req++
	a.reqs[a.req] = c.ID
	effs := drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: c, Ask: ask})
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

// A quiet waiter's line names what it waits behind: the head or the hold
// ahead of it, or, at the head, the runs from outside its tree, the
// longest open first, each with its pid, command, owner and age. On 4 Dec
// the waiters saw "by :" and a count. A timing run at the head behind a
// server opened 25 minutes before now reads that server first.
func TestAQuietWaiterSeesItsBlocker(t *testing.T) {
	a := newAdmission(t)
	srvOwner, _ := ParseOwner("t3:thread/server")
	run := func(pid int, owner OwnerURI, work string) Call {
		return Call{ID: CallIDOf(ProcHandle{Pid: pid, StartUs: 1}), CLI: ProcHandle{Pid: pid, StartUs: 1}, Owner: owner, Work: work}
	}
	srv, test, q, q2 := run(50149, srvOwner, "/bin/sh -c"), run(71311, testOwner, "/usr/local/bin/pnpm gate"), run(12563, testOwner, "/bin/bash /x/bench.sh"), run(13000, testOwner, "/bin/bash /x/bench2.sh")
	line := func(id CallID) string {
		t.Helper()
		for req, c := range a.reqs {
			if c != id {
				continue
			}
			defer func() { a.s.CallWaits[id] = req }() // its CLI reruns and waits on
			if r := replyTo(drive(t, a.s, Expired{Req: req, Now: a.now}), req); r != nil && r.Refusal != nil {
				return r.Refusal.Line()
			}
		}
		t.Fatalf("%s got no line", id)
		return ""
	}
	a.at(1000)
	a.openCall(srv, Light{})
	a.at(2400)
	a.openCall(test, Light{})
	a.at(2490)
	a.openCall(q, QuietWaiting{})
	a.openCall(q2, QuietWaiting{})
	for _, c := range []struct {
		id   CallID
		want string
	}{
		{q.ID, "lease: waiting: quiet: 0 ahead, 2 running outside it: pid 50149 (sh -c), by t3:thread/server, open 24m50s, pid 71311 (pnpm gate), by t3:thread/x, open 1m30s; drains in 30m0s; next: rerun with run_in_background and --max 3600"},
		{q2.ID, "lease: waiting: quiet: 1 ahead; the head is pid 12563 (bash /x/bench.sh), by t3:thread/x, waiting 0s there on 2 running outside it; drains in 30m0s; next: rerun with run_in_background and --max 3600"},
	} {
		if got := line(c.id); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
	a.end(test.ID)
	a.end(srv.ID) // q is held
	a.at(2550)
	if got, want := line(q2.ID), "lease: waiting: quiet: 0 ahead; pid 12563 (bash /x/bench.sh), by t3:thread/x, holds it for 1m0s, at most 29m0s more; next: rerun with run_in_background and --max 3600"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if strings.Contains(line(q2.ID), "by :") {
		t.Error("a line names an owner as \"by :\"")
	}
}
