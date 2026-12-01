package main

import "time"

// grace is how far from a transition an answer goes unjudged: the daemon
// stamps a shadow line when it writes it, after lease-t3 read the database,
// while T3 stamps a transition before its row commits.
const grace = 5 * time.Second

// snap is one point of an owner's history from T3's event log: whether it
// was open (a thread: settledAt and deletedAt unset; a helper: running).
type snap struct {
	at   time.Time
	open bool
}

// history is an owner's record: its snapshots in T3's event log, oldest
// first, and its projection row, whose timestamps stand in where T3 has
// pruned the log. A zero time is unset.
type history struct {
	snaps []snap
	found bool // the row exists

	// a thread's row
	settled, unsettled, deleted time.Time

	// a helper's row
	helper    bool
	running   bool
	completed time.Time
}

// verdict is what T3's record says of an owner at one time.
type verdict int

const (
	unjudged verdict = iota
	open
	closed
)

// at judges the owner at time a, with the reason when it cannot.
func (h history) at(a time.Time) (verdict, string) {
	for i, s := range h.snaps {
		if (i == 0 || s.open != h.snaps[i-1].open) && near(s.at, a) {
			return unjudged, "within " + grace.String() + " of a transition at " + stamp(s.at)
		}
	}
	var last *snap
	for i := range h.snaps {
		if !h.snaps[i].at.After(a) {
			last = &h.snaps[i]
		}
	}
	if last != nil {
		return of(last.open), ""
	}
	return h.fromRow(a)
}

// fromRow judges a time before every snapshot T3 kept, from the row alone.
func (h history) fromRow(a time.Time) (verdict, string) {
	if !h.found {
		return unjudged, "no row in T3"
	}
	if h.helper {
		switch {
		case h.running:
			return unjudged, "running now; no event before the answer"
		case h.completed.IsZero():
			return unjudged, "ended with no completed_at"
		case near(h.completed, a):
			return unjudged, "within " + grace.String() + " of its end at " + stamp(h.completed)
		}
		return of(h.completed.After(a)), ""
	}
	for _, t := range []time.Time{h.settled, h.unsettled, h.deleted} {
		if !t.IsZero() && near(t, a) {
			return unjudged, "within " + grace.String() + " of a transition at " + stamp(t)
		}
	}
	if c := h.closedRow(); !c.IsZero() && c.Before(a) {
		return closed, ""
	}
	if h.settled.IsZero() && h.deleted.IsZero() && h.unsettled.IsZero() {
		return open, ""
	}
	return unjudged, "settled or reopened after the answer, and T3 keeps no earlier transition"
}

// closedRow is the row's first close still on record: the earlier of a
// settle and a delete. A reopen clears settledAt.
func (h history) closedRow() time.Time {
	switch {
	case h.settled.IsZero():
		return h.deleted
	case h.deleted.IsZero() || h.settled.Before(h.deleted):
		return h.settled
	}
	return h.deleted
}

// closedSince is when a thread closed for the last time, or zero if its row
// says it is open now.
func (h history) closedSince() time.Time {
	if h.helper || !h.found || (h.settled.IsZero() && h.deleted.IsZero()) {
		return time.Time{}
	}
	for i := len(h.snaps) - 1; i >= 0; i-- {
		if h.snaps[i].open {
			break
		}
		if i == 0 || h.snaps[i-1].open {
			return h.snaps[i].at
		}
	}
	return h.closedRow()
}

func of(isOpen bool) verdict {
	if isOpen {
		return open
	}
	return closed
}

func near(t, a time.Time) bool { d := t.Sub(a); return d < grace && d > -grace }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (v verdict) String() string {
	return [...]string{"unjudged", "open", "closed"}[v]
}
