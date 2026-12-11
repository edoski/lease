package core

import "testing"

// A wait with no --max of its own runs on while quiet keeps it back
// (§4.1): the daemon asks QuietEnds at its default bound, and a plain run
// a hold keeps back waits the hold out. Between 5 and 11 Dec 183 waits on
// the two machines exited 3 at the 100 s default, 181 of them runs behind
// a quiet hold or drain (139 on the Mac, 42 on OVH).
func TestQuietEndsIsTheBoundOfWhatKeepsARunBack(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.at(100)
	a.open("q@1", "", QuietWaiting{Alone: true})
	since := a.now
	a.at(200)
	a.open("p@1", "", Light{})
	a.is(map[CallID]string{"q@1": "QuietHeld", "p@1": "Light"})
	req := a.s.CallWaits["p@1"]
	if req == 0 {
		t.Fatal("the plain run is not waiting")
	}
	if got, want := QuietEnds(a.s, req), since.Add(QuietHoldMax); got != want {
		t.Fatalf("QuietEnds = %d, want the hold's lapse %d", got, want)
	}
	if got := QuietEnds(a.s, req+100); got != 0 {
		t.Fatalf("QuietEnds of no wait = %d, want 0", got)
	}
	a.end("q@1")
	if !a.ans["p@1"] {
		t.Fatal("the plain run still waits after the hold ended")
	}
	if got := QuietEnds(a.s, req); got != 0 {
		t.Fatalf("QuietEnds after the run was let in = %d, want 0", got)
	}
}

// A quiet head's own default bound runs on to its drain's end, where it is
// refused: a default --max never ends a wait quiet's own bounds still
// allow (I20).
func TestQuietEndsForTheHeadIsItsDrainsEnd(t *testing.T) {
	a := newAdmission(t)
	a.cores(12)
	a.open("p@1", "", Light{})
	a.at(10)
	a.open("q@1", "", QuietWaiting{Alone: true})
	a.is(map[CallID]string{"q@1": "QuietWaiting"})
	w := a.s.Calls["q@1"].Admission.(QuietWaiting)
	if got, want := QuietEnds(a.s, a.s.CallWaits["q@1"]), w.Head.Add(QuietDrainAfter+QuietDrainMax); got != want {
		t.Fatalf("QuietEnds of the head = %d, want its drain's end %d", got, want)
	}
}
