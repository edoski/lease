package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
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

// Work lease did not start is never stopped or held off, but a quiet run
// beside it is marked: its end warns once that work kept a whole core
// busy on average while it held the machine, and the machine's busy that
// lease's own marked processes account for reads as none of it (I18). On
// 6 Dec a quiet run on the Mac started at load 24 to 48 and its end said
// nothing.
func TestAQuietRunBesideOutsideLoadIsMarked(t *testing.T) {
	for _, c := range []struct {
		name string
		idle core.Milli // of 8 cores; the quiet run's command burns 2
		warn bool
	}{
		{"4 cores busy outside lease", 2000, true},
		{"only the quiet run busy", 6000, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastSampler(t)
			r := newRig(t)
			r.p.SetIdle(c.idle)
			q := r.call(wire.Request{Quiet: true, Work: "bench"})
			q.reply(5*time.Second, "the quiet call")
			q.run()
			q.cmd.Burn(2000)
			r.sampledUntil("ten intervals of the hold", func(s *sampler) bool { return len(s.outside[q.id]) >= 10 })
			q.send(wire.Request{ID: 3, Op: wire.OpEnd}) // as the CLI does, before it exits
			end := q.reply(5*time.Second, "end")
			q.cli.Exit(0)
			var got []string
			for _, w := range end.Warn {
				if strings.HasPrefix(w, "quiet disturbed by work outside lease: ") {
					got = append(got, w)
				}
			}
			if !c.warn {
				if len(got) > 0 || !strings.Contains(r.log.String(), "outside lease") {
					t.Fatalf("the end warns %q, the log %q: want no warning and the reading logged", got, r.log.String())
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], " of 8 cores busy on average while it held the machine") {
				t.Fatalf("the end warns %q, want one line on the work outside lease", end.Warn)
			}
			var mean float64
			fmt.Sscanf(strings.TrimPrefix(got[0], "quiet disturbed by work outside lease: "), "%f", &mean)
			if mean < 3.5 || mean > 4.5 {
				t.Fatalf("the end reads %.1f cores outside lease, want about 4: %q", mean, got[0])
			}
		})
	}
}
