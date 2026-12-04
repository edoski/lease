package core

import "testing"

// A first claim skips a band port something outside lease listens on, so
// a lease never starts a server that cannot bind (§6, Ports).
func TestBusyPortsAreNotClaimed(t *testing.T) {
	s := NewState()
	if got := Candidates(s, 2); len(got) != 2 || got[0] != BandLow || got[1] != BandLow+1 {
		t.Fatalf("Candidates = %v", got)
	}
	Reduce(s, Busy{Ports: []uint16{BandLow, BandLow + 2}})
	if got := Candidates(s, 2); got[0] != BandLow+1 || got[1] != BandLow+3 {
		t.Fatalf("Candidates after Busy = %v", got)
	}
	drive(t, s, Get{Req: 1, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(false), Key: "k2345"})
	l := s.Leases["dev-k2345"]
	if p, ok := l.Runs[2].(PortClaimed); !ok || p.Port != BandLow+1 {
		t.Fatalf("web claimed %#v, want %d", l.Runs[2], BandLow+1)
	}
}

// A call whose record a crash lost is rebuilt from the mark its command
// carries, with no exec; the exec CLI's re-attach names its lease again,
// and the command starts in it (I13).
func TestReattachOfARebuiltExecCall(t *testing.T) {
	s, l := readyLauncher(t, true)
	leases := []Lease{l.Clone()}
	call := Call{ID: "42@7", CLI: ProcHandle{Pid: 42, StartUs: 7}, Admission: Light{}}
	s, effs := Recover(leases, []Call{call}, Observed{Alive: map[ProcHandle]bool{}, CLIs: map[CallID]bool{call.ID: true}})
	_ = effs
	open := Open{Req: 9, Call: Call{ID: call.ID, CLI: call.CLI, Owner: testOwner, Exec: l.ID}}
	out := drive(t, s, open)
	var started bool
	for _, e := range out {
		if x, ok := e.(StartExec); ok && x.Call == call.ID && x.ID == l.ID {
			started = true
		}
	}
	if !started {
		t.Fatalf("the re-attach started no exec: %v", out)
	}
	c := s.Calls[call.ID]
	if c.Exec != l.ID || c.Owner != testOwner {
		t.Errorf("the call is %+v, want its exec and owner taken up", c)
	}
	if _, held := s.Leases[l.ID].Holds[HeldByCall{call.ID}]; !held {
		t.Error("the exec's lease is not held by the call")
	}
	if r := replyTo(out, 9); r != nil && r.Refusal != nil {
		t.Errorf("the re-attach was answered %+v", r)
	}
}

// `get --for` makes the named owner the lease's owner; the caller holds it
// only for its call, so the owner can stop and rm it once the call ends
// (§4; found by L10: a logbook lease made --for root could never be removed).
func TestGetForLeavesTheOwnerFreeToStopAndRemove(t *testing.T) {
	root, _ := ParseOwner("t3:thread/root")
	for _, inCall := range []bool{false, true} {
		s := NewState()
		var call CallID
		if inCall {
			call = "42@7"
			drive(t, s, Open{Req: 1, Call: Call{ID: call, CLI: ProcHandle{Pid: 42, StartUs: 7}, Owner: testOwner, Admission: Light{}}})
		}
		rep := replyTo(drive(t, s, Get{Req: 2, Owner: root, Caller: testOwner, Call: call, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"}), 2)
		if rep == nil || rep.Refusal != nil {
			t.Fatalf("inCall=%v: get --for replied %+v", inCall, rep)
		}
		l := s.Leases[rep.Lease]
		if l.Owner != root {
			t.Fatalf("inCall=%v: get --for made a lease owned by %s, want %s", inCall, l.Owner, root)
		}
		if inCall {
			if stop := replyTo(Reduce(s, Stop{Req: 3, Caller: root, ID: l.ID}), 3); stop == nil || stop.Refusal == nil {
				t.Errorf("stop during the caller's call replied %+v, want a refusal", stop)
			}
			drive(t, s, End{Call: call})
		}
		if stop := replyTo(drive(t, s, Stop{Req: 4, Caller: root, ID: l.ID}), 4); stop == nil || stop.Refusal != nil {
			t.Errorf("inCall=%v: the owner's stop replied %+v, want OK (holds %v)", inCall, stop, l.Holds)
		}
		if rm := replyTo(Reduce(s, Rm{Req: 5, Caller: root, ID: l.ID}), 5); rm == nil || rm.Refusal != nil {
			t.Errorf("inCall=%v: the owner's rm replied %+v, want OK (holds %v)", inCall, rm, l.Holds)
		}
	}
}

// A --for get for an owner read Ended is refused: its lease would only shed.
func TestGetForAnEndedOwnerIsRefused(t *testing.T) {
	root, _ := ParseOwner("t3:thread/root")
	s := NewState()
	s.Answers[root] = Answer{Phase: Ended, Known: true, Fresh: true, Batch: 1}
	rep := replyTo(Reduce(s, Get{Req: 1, Owner: root, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"}), 1)
	if rep == nil || rep.Refusal == nil || rep.Refusal.Class != ClassRefused || len(s.Leases) != 0 {
		t.Errorf("get --for an ended owner replied %+v and made %d leases, want a refusal and none", rep, len(s.Leases))
	}
}

// A hold by an owner since read Ended holds nothing: the owner stops and
// removes its lease (an old --for lease's caller, or a get <id> by an
// owner that ended).
func TestAnEndedHolderDoesNotBlockStopOrRm(t *testing.T) {
	s, l := readyLauncher(t, true)
	other, _ := ParseOwner("t3:thread/y")
	drive(t, s, Use{Req: 2, Caller: other, ID: l.ID})
	if stop := replyTo(Reduce(s, Stop{Req: 3, Caller: testOwner, ID: l.ID}), 3); stop == nil || stop.Refusal == nil {
		t.Fatalf("stop while an active owner holds replied %+v, want a refusal", stop)
	}
	s.Answers[other] = Answer{Phase: Ended, Known: true, Fresh: true, Batch: 1}
	if rm := replyTo(Reduce(s, Rm{Req: 4, Caller: testOwner, ID: l.ID}), 4); rm == nil || rm.Refusal != nil {
		t.Errorf("rm with an ended holder replied %+v, want OK", rm)
	}
}

// A call's holds survive a crash that kept its record and lost its leases':
// the call's record, written first, names every lease it uses, so a daemon
// start holds them again before anything sheds (found by the simulation,
// seed 7962: an exec's lease shed under its running command).
func TestACallsHoldsSurviveACrashThatLostThem(t *testing.T) {
	for _, exec := range []bool{false, true} {
		_, l := readyLauncher(t, true)
		call := Call{ID: "42@7", CLI: ProcHandle{Pid: 42, StartUs: 7}, Owner: testOwner, Uses: []LeaseID{l.ID}, Admission: Light{}}
		if exec {
			call.Exec = l.ID
		}
		s, _ := Recover([]Lease{l.Clone()}, []Call{call}, Observed{Alive: map[ProcHandle]bool{}, CLIs: map[CallID]bool{call.ID: true}})
		if _, held := s.Leases[l.ID].Holds[HeldByCall{call.ID}]; !held {
			t.Errorf("exec=%v: after a daemon start the call's lease holds %v, want the call's hold", exec, s.Leases[l.ID].Holds)
		}
	}
}
