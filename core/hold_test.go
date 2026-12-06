package core

import (
	"strings"
	"testing"
)

// A plain run opened beside a held quiet waits until the hold ends, not
// LightWaitMax: a timing run gets the machine to itself (I18). Its waiting
// line names the hold and how long it may still last. On 6 Dec quiet
// batches on OVH were disturbed by 2 and 9 plain calls, each let in after
// 30 s.
func TestAPlainRunWaitsOutTheWholeHold(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("q@1", "", QuietWaiting{})
	a.at(1010)
	a.open("p@1", "", Light{})
	a.at(1010 + LightWaitMax + 600)
	a.is(map[CallID]string{"q@1": "QuietHeld", "p@1": "Light"})
	if a.ans["p@1"] {
		t.Fatal("a plain run started beside a held quiet")
	}
	if h := a.s.Calls["q@1"].Admission.(QuietHeld); h.Disturbed != 0 || len(EndWarn(a.s.Calls["q@1"])) != 0 {
		t.Fatalf("the hold counts %d disturbances, warns %q", h.Disturbed, EndWarn(a.s.Calls["q@1"]))
	}
	if at, _ := Deadline(a.s); at != Instant(0).Add(1000+QuietHoldMax) {
		t.Fatalf("the next deadline is %d, want the hold's lapse %d", at, Instant(0).Add(1000+QuietHoldMax))
	}
	r := (&red{s: a.s}).lightWaiting(a.s.Calls["p@1"])
	if r == nil || !strings.Contains(r.Cause, "pid 0 (?), by t3:thread/x, holds the machine for 10m40s, at most 19m20s more") {
		t.Fatalf("the plain run's waiting line is %+v, want it to name the hold and its bound", r)
	}
	a.end("q@1")
	a.is(map[CallID]string{"p@1": "Light"})
	if !a.ans["p@1"] {
		t.Fatal("the plain run still waits once the hold ended")
	}
}

// Plain runs a hold kept back go when it ends, before the next quiet call
// is held, which then waits for them as for any running work: a queue of
// timing runs never starves plain work past one hold.
func TestPlainRunsAHoldKeptBackGoBeforeTheNextQuiet(t *testing.T) {
	a := newAdmission(t)
	a.at(1000)
	a.open("q@1", "", QuietWaiting{})
	a.open("r@1", "", QuietWaiting{})
	a.at(1100)
	a.open("p@1", "", Light{})
	a.at(1200)
	a.end("q@1")
	a.is(map[CallID]string{"r@1": "QuietWaiting", "p@1": "Light"})
	if !a.ans["p@1"] {
		t.Fatal("a plain run kept back by a hold still waits once it ended, behind the next quiet")
	}
	a.open("n@1", "", Light{}) // opened as r@1 reached the head: it waits in r@1's window
	a.is(map[CallID]string{"n@1": "Light"})
	if a.ans["n@1"] {
		t.Fatal("a plain run opened in the next head's window started at once")
	}
	a.at(1210) // inside r@1's window
	a.end("p@1")
	a.is(map[CallID]string{"r@1": "QuietHeld", "n@1": "Light"})
	if a.ans["n@1"] {
		t.Fatal("a plain run started beside the next hold")
	}
}
