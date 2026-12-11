package core

import (
	"slices"
	"strings"
	"testing"
)

// openSlot opens call id as owner's, asking for slot name of size, inside
// parent's tree when parent is set, and returns its refusal, nil if it was
// let in or waits.
func (a *admission) openSlot(id, parent CallID, owner OwnerURI, name string, size int) *Refusal {
	if a.now == 0 {
		a.now = Instant(0).Add(1) // a grant is its instant, never 0
	}
	return a.openCall(Call{ID: id, Owner: owner, Admitted: parent, Slot: &Slot{Name: name, Size: size}}, Light{})
}

// holders is the calls holding slot name, by id.
func (a *admission) holders(name string) []CallID {
	var out []CallID
	for _, c := range Holders(a.s, name) {
		out = append(out, c.ID)
	}
	slices.Sort(out)
	return out
}

// A slot holds one run by default: the next ones wait in the order they
// opened, and each takes it as the one before it exits, whatever order
// their ids sort in.
func TestASlotQueuesInOrder(t *testing.T) {
	a := newAdmission(t)
	for i, id := range []CallID{"9@1", "3@1", "5@1"} {
		a.now = Instant(0).Add(Seconds(i))
		if rf := a.openSlot(id, "", testOwner, "heavy-proof", 1); rf != nil {
			t.Fatalf("%s refused: %v", id, rf)
		}
	}
	a.open("7@1", "", Light{}) // a plain run never waits on a slot
	if !a.ans["9@1"] || a.ans["3@1"] || a.ans["5@1"] || !a.ans["7@1"] {
		t.Fatalf("answered %v, want only 9@1 and the plain run", a.ans)
	}
	a.is(map[CallID]string{"9@1": "Light", "3@1": "Light", "5@1": "Light"})
	if got := SlotWaiting(a.s, "heavy-proof"); len(got) != 2 || got[0].ID != "3@1" || got[1].ID != "5@1" {
		t.Fatalf("waiting %v, want 3@1 then 5@1", got)
	}
	a.now = Instant(0).Add(5)
	a.openSlot("6@1", "", testOwner, "heavy-proof", 1)
	a.end("5@1") // a waiting run's CLI dies: it leaves the queue
	a.end("9@1")
	if !a.ans["3@1"] || a.ans["6@1"] {
		t.Fatalf("after 9@1: answered %v, want 3@1 next", a.ans)
	}
	a.end("3@1")
	if !a.ans["6@1"] || !slices.Equal(a.holders("heavy-proof"), []CallID{"6@1"}) {
		t.Fatalf("after 3@1: answered %v, holders %v", a.ans, a.holders("heavy-proof"))
	}
}

// A run inside a running call's tree takes a free slot ahead of an earlier
// run that admission holds back, here below the memory floor: the running
// call waits on its own work, which never waits on admission (I15).
func TestTreeWorkPassesAWaiterAdmissionHoldsBack(t *testing.T) {
	a := newAdmission(t)
	a.now = Instant(0).Add(1)
	a.open("1@1", "", Light{}) // a plain run, running
	a.deliver(Memory{Now: a.now, Reading: Reading{Avail: 1 << 30, Floor: 4 << 30}})
	a.openSlot("2@1", "", testOwner, "heavy-proof", 1)
	a.now = Instant(0).Add(2)
	a.openSlot("3@1", "1@1", testOwner, "heavy-proof", 1)
	if a.ans["2@1"] || !a.ans["3@1"] {
		t.Fatalf("answered %v, want the running call's own run let in and the outside run waiting on memory", a.ans)
	}
}

// A slot of size 2 holds two runs at once; another slot is apart.
func TestASlotHoldsItsSize(t *testing.T) {
	a := newAdmission(t)
	for _, id := range []CallID{"1@1", "2@1", "3@1"} {
		a.openSlot(id, "", testOwner, "gpu", 2)
	}
	a.openSlot("4@1", "", testOwner, "encoder", 1)
	if !a.ans["1@1"] || !a.ans["2@1"] || a.ans["3@1"] || !a.ans["4@1"] {
		t.Fatalf("answered %v, want 1@1, 2@1 and 4@1", a.ans)
	}
}

// A run's owner settling frees its slot: the owner batch that reads it
// Ended ends the call, which stops its command, and the next run takes the
// slot. A waiting run of that owner is refused and leaves the queue.
func TestASettledOwnerFreesItsSlot(t *testing.T) {
	a := newAdmission(t)
	gone, _ := ParseOwner("t3:thread/gone")
	a.openCall(Call{ID: "1@1", CLI: ProcHandle{Pid: 1, StartUs: 1}, Owner: gone, Slot: &Slot{Name: "heavy-proof", Size: 1}}, Light{})
	a.openSlot("2@1", "", gone, "heavy-proof", 1)
	a.openSlot("3@1", "", testOwner, "heavy-proof", 1)
	// the batch in flight was sent before the later opens, so it reads
	// them as unknown; the one that follows asks every slot owner
	ask, ok := effectOf[AskOwners](drive(t, a.s, Answers{Batch: a.s.Batch, Got: map[OwnerURI]Answer{}}))
	if !ok || !slices.Contains(ask.Owners, gone) || !slices.Contains(ask.Owners, testOwner) {
		t.Fatalf("the next batch asks %v, want every slot owner", ask.Owners)
	}
	effs := drive(t, a.s, Answers{Batch: a.s.Batch, Got: map[OwnerURI]Answer{
		gone:      {Phase: Ended, Known: true, Fresh: true},
		testOwner: {Phase: Active, Known: true, Fresh: true},
	}})
	a.answers(effs)
	if a.s.Calls["1@1"] != nil || a.s.Calls["2@1"] != nil {
		t.Fatalf("the settled owner's calls still open: %v", Slots(a.s))
	}
	for _, e := range effs {
		if st, ok := e.(StopCall); ok && (st.Call == "1@1") != (st.CLI != ProcHandle{}) {
			t.Fatalf("%s's stop has CLI %v: only the holder's CLI stops, a waiter's exits on its refusal", st.Call, st.CLI)
		}
	}
	r := replyTo(effs, 2)
	if r == nil || r.Refusal == nil || !strings.Contains(r.Refusal.Cause, "owner t3:thread/gone ended") {
		t.Fatalf("the settled owner's waiting run got %+v", r)
	}
	if !a.ans["3@1"] {
		t.Fatal("the next run did not take the freed slot")
	}
}

// An owner batch asks the owners of slot calls even with no lease, and
// fresh. An unknown answer, or an Ended one not read fresh, stops no
// holder: a stopped run does not resume, so one wrong read must not stop
// it. An owner the source left out reads unknown.
func TestOnlyAFreshEndedReadStopsAHolder(t *testing.T) {
	a := newAdmission(t)
	a.now = Instant(0).Add(1)
	a.req++
	a.reqs[a.req] = "1@1"
	effs := drive(t, a.s, Open{Req: a.req, Now: a.now, Call: Call{ID: "1@1", Owner: testOwner, Slot: &Slot{Name: "heavy-proof", Size: 1}}, Ask: Light{}})
	a.answers(effs)
	ask, ok := effectOf[AskOwners](effs)
	if !ok || !ask.Fresh || !slices.Contains(ask.Owners, testOwner) {
		t.Fatalf("the open's batch %+v does not ask the slot owner fresh", ask)
	}
	a.deliver(Answers{Batch: ask.Batch, Got: map[OwnerURI]Answer{}})
	if got := a.s.Answers[testOwner]; got.Known || got.Why == "" {
		t.Fatalf("an owner the source left out reads %+v, want unknown", got)
	}
	a.deliver(Hint{})
	a.deliver(Answers{Batch: a.s.Batch, Got: map[OwnerURI]Answer{testOwner: {Phase: Ended, Known: true}}})
	if a.s.Calls["1@1"] == nil {
		t.Fatal("an Ended read not fresh stopped the holder")
	}
}

// A run inside a holder's tree holds the slot through it: the holder's own
// work never waits on its holder (I15), and it counts once.
func TestTreeWorkHoldsItsHoldersSlot(t *testing.T) {
	a := newAdmission(t)
	a.openSlot("1@1", "", testOwner, "heavy-proof", 1)
	a.openSlot("2@1", "", testOwner, "heavy-proof", 1)
	a.openSlot("3@1", "1@1", testOwner, "heavy-proof", 1)
	if !a.ans["3@1"] || a.ans["2@1"] {
		t.Fatalf("answered %v, want the tree's run let in and 2@1 waiting", a.ans)
	}
	if got := a.holders("heavy-proof"); !slices.Equal(got, []CallID{"1@1"}) {
		t.Fatalf("holders %v, want 1@1 once", got)
	}
}

func TestCheckSlot(t *testing.T) {
	for _, tc := range []struct {
		name        string
		quiet, exec bool
		ok          bool
	}{
		{"heavy-proof", false, false, true},
		{"a.b_c-9", false, false, true},
		{"", false, false, false},
		{"-x", false, false, false},
		{"Heavy", false, false, false},
		{"a b", false, false, false},
		{strings.Repeat("a", MaxSlotName+1), false, false, false},
		{"heavy-proof", true, false, false},
		{"heavy-proof", false, true, false},
	} {
		if got := CheckSlot(tc.name, tc.quiet, tc.exec) == nil; got != tc.ok {
			t.Errorf("CheckSlot(%q, %v, %v) ok %v, want %v", tc.name, tc.quiet, tc.exec, got, tc.ok)
		}
	}
	a := newAdmission(t)
	if rf := a.openCall(Call{ID: "1@1", Owner: testOwner, Slot: &Slot{Name: "x", Size: 1}}, QuietWaiting{}); rf == nil {
		t.Fatal("--slot with --quiet was let in")
	}
}
