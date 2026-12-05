package core

import (
	"strings"
	"testing"
)

// A timing run waits behind long plain runs while new plain runs keep
// arriving: each starts once the head's window is spent, so the machine
// never empties. Once the head has waited QuietDrainAfter the machine
// drains: new plain runs from outside its tree wait, a call nested in a
// running tree is still let in (I15), and the quiet call is held once the
// runs that were going have ended. Its hold is drained, so outside plain
// runs wait for its whole length, not LightWaitMax (I20).
func TestALongWaitingQuietDrainsTheMachine(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{}) // a long plain run
	a.at(1010)
	a.open("q@1", "", QuietWaiting{})
	a.at(2000)
	a.open("2@1", "", Light{}) // past the head's window: it starts at once
	a.at(2500)
	a.end("1@1")
	a.is(map[CallID]string{"q@1": "QuietWaiting", "2@1": "Light"}) // 2@1 still runs
	start := Instant(0).Add(1010 + QuietDrainAfter)
	a.at(1010 + QuietDrainAfter + 10)
	a.open("3@1", "", Light{})    // a new plain run from outside: it waits
	a.open("n@1", "2@1", Light{}) // a call nested in a running run: let in (I15)
	a.at(1010 + QuietDrainAfter + 10 + LightWaitMax + 1)
	a.is(map[CallID]string{"q@1": "QuietWaiting", "3@1": "Light", "n@1": "Light"})
	if a.ans["3@1"] {
		t.Fatal("a plain run started beside a draining quiet after LightWaitMax")
	}
	if !a.ans["n@1"] {
		t.Fatal("a call nested in a running tree waits on a drain (I15)")
	}
	if at, _ := Deadline(a.s); at != start.Add(QuietDrainMax) {
		t.Fatalf("the next deadline is %d, want the drain's end %d", at, start.Add(QuietDrainMax))
	}
	a.end("n@1")
	a.end("2@1")
	a.is(map[CallID]string{"q@1": "QuietHeld", "3@1": "Light"})
	if h := a.s.Calls["q@1"].Admission.(QuietHeld); !h.Drained {
		t.Fatal("a hold after a drain is not marked drained")
	}
	a.at(1010 + QuietDrainAfter + 600)
	a.open("4@1", "", Light{})
	a.at(1010 + QuietDrainAfter + 600 + LightWaitMax + 1)
	if a.ans["3@1"] || a.ans["4@1"] {
		t.Fatal("a plain run started beside a drained hold")
	}
	a.end("q@1")
	a.is(map[CallID]string{"3@1": "Light", "4@1": "Light"})
	if !a.ans["3@1"] || !a.ans["4@1"] {
		t.Fatal("plain runs still wait once the drained hold ended")
	}
}

// A drain that never empties the machine ends at QuietDrainMax: the quiet
// call is refused with what still runs, and the plain runs it held go. A
// quiet call's wait at the head is so at most QuietDrainAfter +
// QuietDrainMax (I20).
func TestADrainThatNeverEmptiesRefusesTheQuiet(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{}) // runs for hours
	a.at(1010)
	a.open("q@1", "", QuietWaiting{})
	a.at(1010 + QuietDrainAfter + 60)
	a.open("3@1", "", Light{})
	a.at(1010 + QuietDrainAfter + QuietDrainMax - 1)
	a.is(map[CallID]string{"q@1": "QuietWaiting", "3@1": "Light"})
	effs := drive(t, a.s, Tick{Now: Instant(0).Add(1010 + QuietDrainAfter + QuietDrainMax)})
	a.answers(effs)
	a.is(map[CallID]string{"q@1": "gone", "3@1": "Light", "1@1": "Light"})
	if !a.ans["3@1"] {
		t.Fatal("a plain run still waits once the drain ended")
	}
	var rf *Refusal
	for _, e := range effs {
		if r, ok := e.(Reply); ok && r.Refusal != nil && a.reqs[r.Req] == "q@1" {
			rf = r.Refusal
		}
	}
	if rf == nil || rf.Class != ClassWaiting || !strings.Contains(rf.Cause, "did not drain") || !strings.Contains(rf.Cause, "pid 0 (?), by t3:thread/x, open 1h0m10s") {
		t.Fatalf("the quiet call's refusal is %+v, want waiting, naming the run that never ended", rf)
	}
}

// An urgent quiet that goes ahead of a waiting head starts its own clocks;
// the head it passed starts again once it is back at the head, so it is
// not refused for time it spent there before (I19, I20).
func TestAnUrgentHeadStartsItsOwnClocks(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{})
	a.at(1010)
	a.open("q@1", "", QuietWaiting{})
	a.at(1010 + QuietDrainAfter + 60) // q@1 drains
	a.open("u@1", "", QuietWaiting{Urgent: "prod down"})
	if w := a.s.Calls["u@1"].Admission.(QuietWaiting); w.Head != Instant(0).Add(1010+QuietDrainAfter+60) {
		t.Fatalf("the urgent head reached the head at %d", w.Head)
	}
	if w := a.s.Calls["q@1"].Admission.(QuietWaiting); w.Head != 0 {
		t.Fatalf("the head it passed keeps its clock %d", w.Head)
	}
	back := 1010 + QuietDrainAfter + QuietDrainMax + 60 // past q@1's old drain end
	a.at(back)
	a.end("u@1") // q@1 is back at the head, with 1@1 still running
	a.is(map[CallID]string{"q@1": "QuietWaiting", "u@1": "gone"})
	if w := a.s.Calls["q@1"].Admission.(QuietWaiting); w.Head != Instant(0).Add(back) {
		t.Fatalf("back at the head, q@1's clock reads %d, want now %d", w.Head, Instant(0).Add(back))
	}
	a.at(back + QuietDrainAfter + QuietDrainMax - 1) // its own drain has not ended: still waiting
	a.is(map[CallID]string{"q@1": "QuietWaiting"})
}

// A second quiet call's clocks start only once nothing holds quiet: time it
// spends behind a hold is not time the machine failed to drain for it. So a
// plain run held back by a drained hold goes when that hold lapses, even
// while the lapsed run runs on, and waits at most QuietDrainMax +
// QuietHoldMax from its open in all (I20).
func TestTheNextHeadsClocksStartWhenTheHoldEnds(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("1@1", "", Light{})
	a.at(1010)
	a.open("q@1", "", QuietWaiting{})
	a.open("r@1", "", QuietWaiting{})
	a.at(1010 + QuietDrainAfter + 10)
	a.end("1@1") // q@1 is held, drained; r@1 is next
	a.is(map[CallID]string{"q@1": "QuietHeld", "r@1": "QuietWaiting"})
	if w := a.s.Calls["r@1"].Admission.(QuietWaiting); w.Head != 0 {
		t.Fatalf("r@1's clocks started at %d, while q@1 holds quiet", w.Head)
	}
	held := 1010 + QuietDrainAfter + 10
	a.at(held + 60)
	a.open("l@1", "", Light{}) // waits behind the drained hold
	a.at(held + QuietHoldMax)  // q@1 lapses and runs on, outside r@1's tree
	a.is(map[CallID]string{"q@1": "Light", "r@1": "QuietWaiting", "l@1": "Light"})
	if !a.ans["l@1"] {
		t.Fatal("a plain run still waits once the drained hold lapsed, behind the next head's drain")
	}
	if w := a.s.Calls["r@1"].Admission.(QuietWaiting); w.Head != Instant(0).Add(held+QuietHoldMax) {
		t.Fatalf("r@1 reached the head at %d, want when q@1's hold lapsed", w.Head)
	}
}
