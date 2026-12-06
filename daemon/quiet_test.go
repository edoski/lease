package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
)

// The daemon's own timer lapses a hold at QuietHoldMax with no other input:
// the call runs on as light work, and its end warns (§4.4, I18).
func TestTheDaemonLapsesAHold(t *testing.T) {
	r := newRig(t)
	q := r.call(wire.Request{Quiet: true})
	q.reply(5*time.Second, "the quiet call")
	q.run()
	l := r.call(wire.Request{})
	l.waits(200*time.Millisecond, "a plain run beside a hold")
	// the clock jumps to just before the lapse; the plain run's end, the
	// next input, carries it, and the timer is armed for the hold's lapse
	r.skew.Store(int64(time.Duration(core.QuietHoldMax)*time.Second - 300*time.Millisecond))
	l.end()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if a, ok := r.admission(q.id).(core.Light); ok && a.Lapsed != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hold never lapsed: %#v", r.admission(q.id))
		}
		time.Sleep(20 * time.Millisecond)
	}
	q.send(wire.Request{ID: 3, Op: wire.OpEnd}) // as the CLI does, before it exits
	end := q.reply(5*time.Second, "end")
	q.cli.Exit(0)
	if want := "quiet lapsed after 30m0s: the run past it was not on a quiet machine"; !slices.Contains(end.Warn, want) {
		t.Fatalf("the end warns %q, want %q", end.Warn, want)
	}
}

// Work beside a hold is never stopped, but the quiet run is marked: its
// end warns once other work, lease's or not, kept a whole core busy on
// average while it held the machine. What its own tree and leases use is
// none of it, a process of its own that exits included (I18). On 6 Dec a
// quiet run on the Mac started at load 24 to 48 and its end said nothing.
func TestAQuietRunBesideOtherWorkIsMarked(t *testing.T) {
	for _, c := range []struct {
		name  string
		idle  core.Milli // of 8 cores; the quiet run's command burns 2
		other core.Milli // a process of another call, outside its tree
		exits bool       // a child of its own, burning 2, exits mid-hold
		warn  bool
	}{
		{name: "4 cores busy outside lease", idle: 2000, warn: true},
		{name: "4 cores of other lease work", idle: 2000, other: 4000, warn: true},
		{name: "only its own run, a child of it exiting", idle: 4000, exits: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastSampler(t)
			r := newRig(t)
			r.p.SetIdle(c.idle)
			q := r.call(wire.Request{Quiet: true, Work: "bench"})
			q.reply(5*time.Second, "the quiet call")
			q.run()
			q.cmd.Burn(2000)
			if c.other > 0 {
				r.p.Start("TMPDIR=" + string(core.CallTmpDir(r.root, "777@1"))).Burn(c.other)
			}
			var child *fake.Proc
			if c.exits {
				child = r.p.Start("TMPDIR=" + string(core.CallTmpDir(r.root, q.id)))
				child.Burn(2000)
			}
			r.sampledUntil("five intervals of the hold", func(s *sampler) bool { return len(s.beside[q.id]) >= 5 })
			if c.exits {
				child.Exit(0)
				r.p.SetIdle(6000)
				r.sampledUntil("five more intervals", func(s *sampler) bool { return len(s.beside[q.id]) >= 10 })
			}
			var beside []core.Milli
			r.onLoop(func() { beside = slices.Clone(r.d.samp.beside[q.id]) })
			q.send(wire.Request{ID: 3, Op: wire.OpEnd}) // as the CLI does, before it exits
			end := q.reply(5*time.Second, "end")
			q.cli.Exit(0)
			var got []string
			for _, w := range end.Warn {
				if strings.HasPrefix(w, "quiet disturbed by other work: ") {
					got = append(got, w)
				}
			}
			if !c.warn {
				// the child's last part-interval before it exits is lost with it:
				// one interval may read up to its burn, never its whole life
				var sum core.Milli
				for _, b := range beside {
					sum += b
				}
				if len(got) > 0 || sum/core.Milli(len(beside)) >= 500 || slices.Max(beside) > 2200 || !strings.Contains(r.log.String(), "other work used") {
					t.Fatalf("the end warns %q, its intervals read %v: want no warning, a low mean, no interval past the child's burn, and the reading logged", got, beside)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], " of 8 cores busy on average outside its run and its leases while it held the machine") {
				t.Fatalf("the end warns %q, want one line on the other work", end.Warn)
			}
			var mean float64
			fmt.Sscanf(strings.TrimPrefix(got[0], "quiet disturbed by other work: "), "%f", &mean)
			if mean < 3.5 || mean > 4.5 {
				t.Fatalf("the end reads %.1f cores of other work, want about 4: %q", mean, got[0])
			}
		})
	}
}
