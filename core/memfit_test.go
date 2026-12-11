package core

import (
	"strings"
	"testing"
)

// openHolding opens call id from outside every tree, its work recorded
// peaking at mem.
func (a *admission) openHolding(id CallID, mem Bytes) {
	a.req++
	a.reqs[a.req] = id
	a.answers(drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: id, Owner: testOwner, Mem: mem}, Ask: Light{}}))
}

// reading delivers a reading of avail bytes available over a floor of
// 3 GiB, with what each running tree holds.
func (a *admission) reading(avail Bytes, used map[CallID]Bytes) {
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: avail, Floor: 3 << 30, Cores: 24, Used: used}})
}

// Each new run from outside every tree is let in by its recorded peak
// against the memory left once the running calls reach theirs, not by
// one floor check per run (I21). On 9 Dec OVH let in about 25 heavy runs
// at once, each above the floor when it opened, and one was OOM-killed.
func TestRunsAreLetInByTheMemoryTheyRecorded(t *testing.T) {
	a := newAdmission(t)
	a.reading(12<<30, nil) // 9 GiB above the floor
	a.openHolding("r1@1", 4<<30)
	a.openHolding("r2@1", 4<<30)
	a.openHolding("r3@1", 4<<30)
	if !a.ans["r1@1"] || !a.ans["r2@1"] || a.ans["r3@1"] {
		t.Fatalf("let in %v; want the two whose peaks fit in 9 GiB above the floor, not the third", a.ans)
	}
	if got := FitText(a.s, a.s.Calls["r3@1"]); !strings.Contains(got, "running work is expected to take 8.0 GiB more, and this run 4.0 GiB") {
		t.Fatalf("line: %s", got)
	}
	// the two reach their peaks: nothing more to come, so the third runs
	// once the machine has the room the floor leaves
	a.reading(4<<30, map[CallID]Bytes{"r1@1": 4 << 30, "r2@1": 4 << 30})
	if !a.ans["r3@1"] {
		t.Fatal("a run waits though every running call is past its peak")
	}
	// a run whose peak is not recorded waits only on the floor
	a.openHolding("u@1", 0)
	if !a.ans["u@1"] {
		t.Fatal("a run with no recorded peak waited above the floor")
	}
}

// A run inside a running tree is that tree's work: its peak is the tree's,
// and it never waits on memory by it (I15).
func TestATreesOwnRunIsNotHeldByItsPeak(t *testing.T) {
	a := newAdmission(t)
	a.reading(8<<30, nil)
	a.openHolding("r1@1", 4<<30)
	a.req++
	a.reqs[a.req] = "n@1"
	a.answers(drive(a.t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: "n@1", Owner: testOwner, Admitted: "r1@1", Mem: 4 << 30}, Ask: Light{}}))
	if !a.ans["n@1"] {
		t.Fatal("a nested run waited on its tree's own peak")
	}
	if p := Pending(a.s); p != 4<<30 {
		t.Fatalf("Pending = %s, want the root's 4.0 GiB only", GiB(p))
	}
}

// Runs freed in one pass, as a reading rises past the floor, each count
// the ones let in before them: two of three 4 GiB runs fit in 9 GiB above
// the floor, as they do opened one by one (I21).
func TestRunsFreedTogetherCountEachOther(t *testing.T) {
	a := newAdmission(t)
	a.reading(2<<30, nil) // below the floor: all three wait
	a.openHolding("r1@1", 4<<30)
	a.openHolding("r2@1", 4<<30)
	a.openHolding("r3@1", 4<<30)
	if len(a.ans) != 0 {
		t.Fatalf("let in %v below the floor", a.ans)
	}
	a.reading(12<<30, nil)
	if !a.ans["r1@1"] || !a.ans["r2@1"] || a.ans["r3@1"] {
		t.Fatalf("let in %v in one pass; want two whose peaks fit in 9 GiB above the floor", a.ans)
	}
}
