package main

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func m(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

func TestAt(t *testing.T) {
	cases := []struct {
		name string
		h    history
		a    time.Time
		want verdict
	}{
		{"open thread, never closed", history{found: true, snaps: []snap{{m(0), true}}}, m(10), open},
		{"settled", history{found: true, settled: m(5), snaps: []snap{{m(0), true}, {m(5), false}}}, m(10), closed},
		{"settled, reopened, settled again: the first settled span", history{found: true, settled: m(20),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(10), true}, {m(20), false}}}, m(7), closed},
		{"settled, reopened, settled again: the open span", history{found: true, settled: m(20),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(10), true}, {m(20), false}}}, m(15), open},
		{"settled, then deleted", history{found: true, settled: m(5), deleted: m(20),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(20), false}}}, m(10), closed},
		{"an ended answer stamped just after a reopen", history{found: true, unsettled: m(10),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(10), true}}}, m(10).Add(2 * time.Second), unjudged},
		{"a snapshot that changes nothing is no transition", history{found: true,
			snaps: []snap{{m(0), true}, {m(10), true}}}, m(10).Add(time.Second), open},

		{"pruned log, settled then deleted", history{found: true, settled: m(5), deleted: m(20)}, m(10), closed},
		{"pruned log, never closed", history{found: true}, m(10), open},
		{"pruned log, reopened after the answer", history{found: true, unsettled: m(20)}, m(10), unjudged},
		{"pruned log, settled after the answer", history{found: true, settled: m(20)}, m(10), unjudged},
		{"no row", history{}, m(10), unjudged},

		{"helper running at the answer", history{helper: true, found: true, completed: m(20),
			snaps: []snap{{m(0), true}, {m(20), false}}}, m(10), open},
		{"helper done before the answer", history{helper: true, found: true, completed: m(5),
			snaps: []snap{{m(0), true}, {m(5), false}}}, m(10), closed},
		{"helper ended, then resumed", history{helper: true, found: true, running: true,
			snaps: []snap{{m(0), true}, {m(5), false}, {m(15), true}}}, m(10), closed},
		{"pruned helper, running now", history{helper: true, found: true, running: true}, m(10), unjudged},
		{"pruned helper, ended with no completed_at", history{helper: true, found: true}, m(10), unjudged},
		{"pruned helper, completed after the answer", history{helper: true, found: true, completed: m(20)}, m(10), open},
	}
	for _, c := range cases {
		if got, why := c.h.at(c.a); got != c.want {
			t.Errorf("%s: got %v (%s), want %v", c.name, got, why, c.want)
		}
	}
}

func TestClosedSince(t *testing.T) {
	cases := []struct {
		name string
		h    history
		want time.Time
	}{
		{"open now", history{found: true, unsettled: m(10), snaps: []snap{{m(0), true}, {m(5), false}, {m(10), true}}}, time.Time{}},
		{"the last settle, after a reopen", history{found: true, settled: m(20),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(10), true}, {m(20), false}}}, m(20)},
		{"settled then deleted: the settle", history{found: true, settled: m(5), deleted: m(20),
			snaps: []snap{{m(0), true}, {m(5), false}, {m(20), false}}}, m(5)},
		{"pruned log: the earlier of settle and delete", history{found: true, settled: m(5), deleted: m(20)}, m(5)},
	}
	for _, c := range cases {
		if got := c.h.closedSince(); !got.Equal(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
