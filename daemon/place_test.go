package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/edoski/lease/place"
	"github.com/edoski/lease/wire"
)

// machine is the daemon's answer to the machine op.
func (r *rig) machine() place.State {
	r.t.Helper()
	rep := r.do(wire.Request{Op: wire.OpMachine})
	var m place.State
	if rep.Refusal != nil || json.Unmarshal(rep.Body, &m) != nil {
		r.t.Fatalf("machine: %+v", rep)
	}
	return m
}

// The machine op answers from the daemon's own readings, with what quiet
// work does to a plain run: placement reads it on every placed run, so it
// walks no folder.
func TestTheMachineOpSaysWhatAPlainRunWouldMeet(t *testing.T) {
	r := newRig(t)
	if m := r.machine(); m.Cores != 8 || m.Load1 != 1 || m.Quiet != place.QuietNone || m.Low {
		t.Fatalf("an idle machine: %+v", m)
	}
	l := r.call(wire.Request{Work: "go test"})
	l.reply(5*time.Second, "plain")
	l.run()
	q := r.call(wire.Request{Quiet: true, Work: "bench.sh"})
	q.waits(100*time.Millisecond, "quiet behind a plain run")
	if m := r.machine(); m.Quiet != place.QuietWaiting {
		t.Fatalf("a queued quiet run: %+v", m)
	}
	l.cmd.Exit(0)
	l.end()
	q.reply(5*time.Second, "quiet, once the plain run ended")
	if m := r.machine(); m.Quiet != place.QuietHeld || m.Waits() == "" {
		t.Fatalf("a held quiet run: %+v", m)
	}
	q.end()
}

// A run of a [place] entry, here or placed here, leaves its entry, the
// machine that placed it and the load it opened at in its history line,
// which is what placement predicts the next run's time from.
func TestAPlacedRunsLineNamesItsEntryOriginAndLoad(t *testing.T) {
	r := newRig(t)
	l := r.call(wire.Request{Work: "pnpm -C", Place: "studio-test", From: "edos-macbook"})
	l.reply(5*time.Second, "plain")
	l.run()
	l.cmd.Exit(0)
	l.end()
	got := histLines(t, r.root, 1)[string(l.id)]
	if got.Place != "studio-test" || got.From != "edos-macbook" || got.Load != 0.125 || got.Outcome != "ran" {
		t.Fatalf("%+v", got)
	}
}
