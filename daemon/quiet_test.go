package daemon

import (
	"slices"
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
