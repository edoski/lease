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
	call := Call{ID: "42@7", CLI: ProcHandle{Pid: 42, StartUs: 7}, Quiet: NoQuiet{}}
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
	if r := replyTo(out, 9); r != nil && r.Code != OK {
		t.Errorf("the re-attach was answered %+v", r)
	}
}

// A call's holds survive a crash that kept its record and lost its leases':
// the call's record, written first, names every lease it uses, so a daemon
// start holds them again before anything sheds (found by the simulation,
// seed 7962: an exec's lease shed under its running command).
func TestACallsHoldsSurviveACrashThatLostThem(t *testing.T) {
	for _, exec := range []bool{false, true} {
		_, l := readyLauncher(t, true)
		call := Call{ID: "42@7", CLI: ProcHandle{Pid: 42, StartUs: 7}, Owner: testOwner, Uses: []LeaseID{l.ID}, Quiet: NoQuiet{}}
		if exec {
			call.Exec = l.ID
		}
		s, _ := Recover([]Lease{l.Clone()}, []Call{call}, Observed{Alive: map[ProcHandle]bool{}, CLIs: map[CallID]bool{call.ID: true}})
		if _, held := s.Leases[l.ID].Holds[HeldByCall{call.ID}]; !held {
			t.Errorf("exec=%v: after a daemon start the call's lease holds %v, want the call's hold", exec, s.Leases[l.ID].Holds)
		}
	}
}
