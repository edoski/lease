package core

import "testing"

// readyDev is a ready lease of one dir, one port and one proc, with the
// index of its proc.
func readyDev(t *testing.T) (*State, *Lease, OwnerURI, int) {
	t.Helper()
	f, err := ParseRecipes([]byte(`lease = 1
[recipe.dev]
dirs = ["redis"]
ports = ["redis"]
[[recipe.dev.step]]
proc = "redis"
run = ["redis-server", "--port", "${port.redis}"]
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, ident, err := f.Freeze(freezeInput("dev", f))
	if err != nil {
		t.Fatal(err)
	}
	s := NewState()
	owner, _ := ParseOwner("t3:thread/x")
	drive(t, s, Get{Req: 1, Owner: owner, Caller: owner, Name: "dev", Ident: ident, Plan: plan, Key: "k2345"})
	l := s.Leases["dev-k2345"]
	if _, ready := l.State.(Ready); !ready {
		t.Fatalf("lease is %#v, want ready", l.State)
	}
	for i, st := range l.Plan.Steps {
		if _, proc := st.(Proc); proc {
			return s, l, owner, i
		}
	}
	t.Fatal("no proc step")
	return nil, nil, owner, 0
}

func effectOf[T Effect](effs []Effect) (T, bool) {
	for _, e := range effs {
		if x, ok := e.(T); ok {
			return x, true
		}
	}
	var zero T
	return zero, false
}

var survived = &Cause{Kind: KindStopFailed, Line: "1 process survives KILL"}

// A shed whose stop fails leaves the step reading as one that may run and
// the lease Degraded{stop-failed}. Nothing retries it on its own; an owner
// batch an outside event triggered does, while the release rule wants it shed.
func TestFailedStopDegradesAndWaitsForAnOutsideEvent(t *testing.T) {
	s, l, owner, proc := readyDev(t)
	stop, ok := effectOf[StopStep](Reduce(s, Stop{Req: 2, Caller: owner, ID: l.ID}))
	if !ok || stop.Index != proc {
		t.Fatalf("lease stop issued %#v, want the proc's stop", stop)
	}
	Reduce(s, Stopped{ID: l.ID, Index: proc, Err: survived})
	if d, ok := l.State.(Degraded); !ok || d.Cause.Kind != KindStopFailed || d.Step != "redis" {
		t.Fatalf("after the failed stop the lease is %#v, want Degraded{redis, stop-failed}", l.State)
	}
	if down, ok := l.Runs[proc].(ProcDown); !ok || down.Exit.ByLease || !needsStop(l, proc) {
		t.Fatalf("the proc reads %#v; it may still run, so a stop must still name it", l.Runs[proc])
	}
	if rf := Stuck(l); rf == nil || rf.Error() != "stop-failed: dev-k2345: redis 1 process survives KILL; next: lease rm dev-k2345" {
		t.Fatalf("Stuck: %+v", rf)
	}
	active := map[OwnerURI]Answer{owner: {Phase: Active, Known: true, Fresh: true}}
	for s.asking { // the batches in flight read the owner active: wanted, so no retry
		if _, retried := effectOf[StopStep](Reduce(s, Answers{Batch: s.Batch, Got: active})); retried {
			t.Fatal("a batch that reads the owner active retried the stop")
		}
	}
	ask, ok := effectOf[AskOwners](Reduce(s, Hint{}))
	if !ok || !ask.Outside {
		t.Fatal("a hint asked no owners")
	}
	ended := map[OwnerURI]Answer{owner: {Phase: Ended, Known: true, Fresh: true}}
	again, ok := effectOf[StopStep](Reduce(s, Answers{Batch: ask.Batch, Got: ended}))
	if !ok || again.Index != proc {
		t.Fatal("the outside batch that reads the owner ended did not retry the stop")
	}
	effs := Reduce(s, Stopped{ID: l.ID, Index: proc, Err: survived})
	if _, retried := effectOf[StopStep](effs); retried {
		t.Fatal("a failed retry issued the next stop at once")
	}
	if ask, ok := effectOf[AskOwners](effs); ok { // the state change asks; that batch is no outside event
		if _, retried := effectOf[StopStep](Reduce(s, Answers{Batch: ask.Batch, Got: ended})); retried {
			t.Fatal("a batch no outside event triggered retried the stop")
		}
	}
	if _, ok := effectOf[StopStep](Reduce(s, Stop{Req: 3, Caller: owner, ID: l.ID})); !ok {
		t.Fatal("lease stop did not retry")
	}
	Reduce(s, Stopped{ID: l.ID, Index: proc})
	if _, shedding := l.State.(Shedding); !shedding {
		t.Fatalf("after the stop succeeded the lease is %#v, want the shed walking on", l.State)
	}
}

// A delete that fails stays committed at its step: no step after it, no
// folder removal, no tombstone, the ports still claimed. The next daemon
// start, or the owner's `lease rm`, retries it.
func TestFailedDeleteStaysAtItsStep(t *testing.T) {
	s, l, owner, proc := readyDev(t)
	del, ok := effectOf[DeleteStep](Reduce(s, Rm{Req: 2, Caller: owner, ID: l.ID}))
	if !ok || del.Index != proc {
		t.Fatalf("rm issued %#v, want the proc's delete", del)
	}
	effs := Reduce(s, Deleted{ID: l.ID, Index: proc, Err: survived})
	if st, ok := l.State.(Deleting); !ok || st.Next != proc || st.Stuck == nil {
		t.Fatalf("after the failed delete the lease is %#v, want Deleting{%d, Stuck}", l.State, proc)
	}
	for _, e := range effs {
		switch e.(type) {
		case DeleteStep, RemoveLease, Tombstone:
			t.Fatalf("a failed delete went on with %T", e)
		default:
		}
	}
	if len(s.Ports) == 0 {
		t.Fatal("a stuck delete freed its port claims")
	}
	_, effs = Recover([]Lease{l.Clone()}, nil, Observed{})
	if del, ok := effectOf[DeleteStep](effs); !ok || del.Index != proc {
		t.Fatal("the next start did not retry the delete")
	}
	if rec, ok := effectOf[JournalLease](effs); !ok || rec.Lease.State.(Deleting).Stuck != nil {
		t.Fatal("the retry is not recorded as in flight")
	}
	effs = Reduce(s, Rm{Req: 3, Caller: owner, ID: l.ID})
	if _, ok := effectOf[DeleteStep](effs); !ok || replyTo(effs, 3) == nil || replyTo(effs, 3).Refusal != nil {
		t.Fatal("the owner's rm did not retry the stuck delete")
	}
}

// A call whose stop fails keeps its record, marked Stuck, so it is stopped
// again; the stop that succeeds tombstones it.
func TestFailedCallStopKeepsItsRecord(t *testing.T) {
	s := NewState()
	owner, _ := ParseOwner("t3:thread/x")
	c := Call{ID: "7@1", CLI: ProcHandle{Pid: 7, StartUs: 1}, Owner: owner}
	Reduce(s, Open{Req: 1, Call: c})
	if _, ok := effectOf[StopCall](Reduce(s, End{Call: c.ID})); !ok {
		t.Fatal("the call's end stopped nothing")
	}
	effs := Reduce(s, CallStopped{Call: c.ID, Err: survived})
	rec, ok := effectOf[JournalCall](effs)
	if _, tomb := effectOf[Tombstone](effs); !ok || tomb || rec.Call.Stuck == nil || rec.Call.CLI != c.CLI {
		t.Fatalf("after the failed stop: record %#v, tombstone %v", rec, tomb)
	}
	if _, tomb := effectOf[Tombstone](Reduce(s, CallStopped{Call: c.ID})); !tomb {
		t.Fatal("the stop that succeeded left the record")
	}
}
