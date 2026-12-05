package view

import (
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
)

// lease why on a waiting quiet call, by its id or its CLI's pid, names each
// run outside its tree (pid, command, owner, how long it has been open)
// and the drain with its deadlines (§4.4, I20); on a plain run held back
// by the drain, it names the drain and the same runs.
func TestWhyNamesWhatAQuietCallWaitsOn(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local) // the view prints deadlines in local time
	at := func(d time.Duration) core.Instant { return core.Instant(t0.Add(d).UnixMicro()) }
	owner := func(s string) core.OwnerURI {
		o, err := core.ParseOwner(s)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	s := core.NewState()
	open := func(id core.CallID, pid int, o, work string, ask core.Ask, now time.Duration) {
		core.Reduce(s, core.Open{Req: core.ReqID(pid), Now: at(now), Call: core.Call{ID: id, CLI: core.ProcHandle{Pid: pid, StartUs: 1}, Owner: owner(o), Work: work}, Ask: ask})
	}
	open("101@1", 101, "test:a", "/usr/bin/make render", core.Light{}, 0)
	open("202@1", 202, "test:q", "/usr/local/bin/bench", core.QuietWaiting{}, time.Minute)

	now := time.Minute + 45*time.Minute // 15 minutes into the drain
	core.Reduce(s, core.Tick{Now: at(now)})
	d := View{Clock: func() time.Time { return t0.Add(now) }}
	want := []string{
		"call 202@1: pid 202 (bench), by test:q, open 45m",
		"quiet, waiting 45m0s, 0 ahead, draining 15m0s, refused in 15m0s",
		"drain: on since 10:31:00 (15m ago): new plain runs from outside its tree wait; refused at 11:01:00 (in 15m0s)",
		"outside its tree: 1 running, 0 starting",
		"  pid 101 (make render), by test:a, open 46m (call 101@1)",
	}
	for _, what := range []string{"202@1", "202"} {
		got := d.Why(CopyState(s), what)
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("why %s lacks %q:\n%s", what, w, got)
			}
		}
	}

	open("303@1", 303, "test:b", "/bin/true", core.Light{}, now)
	got := d.Why(CopyState(s), "303@1")
	for _, w := range []string{"light, waiting: the machine drains for quiet 202@1: pid 202 (bench), by test:q", "  pid 101 (make render), by test:a"} {
		if !strings.Contains(got, w) {
			t.Errorf("why on a held plain run lacks %q:\n%s", w, got)
		}
	}
	if ls := d.admission(CopyState(s)); !strings.Contains(ls, "quiet: 202@1 waiting 45m0s, 0 ahead, draining 15m0s, refused in 15m0s; pid 202 (bench), by test:q; waits on 1 running outside it: pid 101 (make render), by test:a, open 46m") {
		t.Errorf("ls --all's quiet line lacks the drain:\n%s", ls)
	}
}
