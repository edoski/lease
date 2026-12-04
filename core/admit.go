package core

import (
	"fmt"
	"slices"
	"strings"
)

// Admission (§4.4). Light work runs at once, and waits on quiet work at
// most LightWaitMax (I17). A quiet call is held once no work from outside
// its tree runs, and for at most QuietHoldMax (I18). Quiet calls queue
// urgent first, then in arrival order, and nothing held is preempted (I19).

// queue queues a quiet call for admission, behind every call that goes
// ahead of it. A call inside a running call's tree is that call's work,
// already admitted: it waits on nothing (I15), whatever it asks.
func (r *red) queue(c *Call, a Ask) {
	switch a := a.(type) {
	case QuietWaiting:
		c.Admission = QuietWaiting{Urgent: a.Urgent}
	case Light, nil:
		return
	}
	if r.inRunningTree(c) { // guard:I15
		c.Admission = Light{}
		return
	}
	q := r.s.Queue
	i := 0
	for i < len(q) && ahead(r.s.Calls[q[i]], c) {
		i++
	}
	r.s.Queue = slices.Insert(q, i, c.ID)
}

// ahead: quiet call a goes ahead of b. Urgent calls go first, then each
// in the order it opened.
func ahead(a, b *Call) bool {
	ua, ub := urgency(a) != "", urgency(b) != ""
	if ua != ub { // guard:I19
		return ua
	}
	if a.Opened != b.Opened {
		return a.Opened < b.Opened
	}
	return a.ID < b.ID
}

func urgency(c *Call) string {
	switch a := c.Admission.(type) {
	case QuietWaiting:
		return a.Urgent
	case QuietHeld:
		return a.Urgent
	case Light:
	}
	return ""
}

// admit lapses every hold past QuietHoldMax, holds the queue's head once
// no work from outside its tree runs, then answers every call it lets in.
func (r *red) admit() {
	s := r.s
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if h, held := c.Admission.(QuietHeld); held {
			if s.now >= h.Since.Add(QuietHoldMax) { // guard:I18
				c.Admission = Light{Lapsed: &h} // it runs on, the queue moves on
				r.calls = append(r.calls, JournalCall{Call: c.Clone()})
			}
		}
	}
	for len(s.Queue) > 0 {
		c := s.Calls[s.Queue[0]]
		w, _ := c.Admission.(QuietWaiting)
		if w.Head == 0 {
			w.Head = s.now // its one drain window starts
			c.Admission = w
			r.calls = append(r.calls, JournalCall{Call: c.Clone()})
		}
		if r.outsideWork(c) { // guard:I18
			break
		}
		c.Admission = QuietHeld{Since: s.now, Urgent: w.Urgent}
		s.Queue = s.Queue[1:]
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
	}
	ids := make([]CallID, 0, len(s.CallWaits))
	for id := range s.CallWaits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	held, draining := r.held(), r.draining()
	for _, id := range ids {
		c := s.Calls[id]
		if c == nil || c.Exec != "" {
			continue // an exec answers when its command starts
		}
		switch c.Admission.(type) {
		case QuietHeld:
		case QuietWaiting:
			continue
		case Light:
			if !r.lightAdmitted(c, held, draining) {
				continue
			}
		}
		req := s.CallWaits[id]
		delete(s.CallWaits, id)
		r.reply(Reply{Req: req, Ports: c.Ports})
	}
}

// lightAdmitted: light work runs unless quiet work holds it back, and
// then for at most LightWaitMax from its open: a held quiet holds each
// light call back that long and counts the ones it then lets in; the
// queue's head holds light work back only during its drain window. Inside
// a running call's tree light work always runs. held and draining are
// read once per pass: answering a light call changes neither.
func (r *red) lightAdmitted(c *Call, held *Call, draining bool) bool {
	if r.inRunningTree(c) { // guard:I15
		return true
	}
	if held == nil && !draining {
		return true
	}
	if r.s.now >= c.Opened.Add(LightWaitMax) { // guard:I17
		if held != nil {
			h := held.Admission.(QuietHeld)
			h.Disturbed++
			held.Admission = h
			r.calls = append(r.calls, JournalCall{Call: held.Clone()})
		}
		return true
	}
	return false
}

// held is the call holding quiet, if any.
func (r *red) held() *Call {
	for _, id := range sortedCalls(r.s) {
		if _, held := r.s.Calls[id].Admission.(QuietHeld); held {
			return r.s.Calls[id]
		}
	}
	return nil
}

// draining: the queue's head is in its one drain window, LightWaitMax
// from when it reached the head. Past it the head keeps its place, holds
// no light work back, and is held once nothing outside its tree runs.
func (r *red) draining() bool {
	if len(r.s.Queue) == 0 {
		return false
	}
	w, _ := r.s.Calls[r.s.Queue[0]].Admission.(QuietWaiting)
	if r.s.now >= w.Head.Add(LightWaitMax) { // guard:I17
		return false
	}
	return true
}

// Deadline is the next instant at which admission changes with no other
// input: a hold's lapse, the head's drain window's end, or a waiting light
// call's bound. The daemon delivers a Tick then.
func Deadline(s *State) (Instant, bool) {
	var next Instant
	ok := false
	at := func(t Instant) {
		if t > s.now && (!ok || t < next) {
			next, ok = t, true
		}
	}
	for _, c := range s.Calls { // a minimum: the order is free, so nothing is sorted
		if h, held := c.Admission.(QuietHeld); held {
			at(h.Since.Add(QuietHoldMax))
		}
	}
	if len(s.Queue) > 0 {
		if w, ok := s.Calls[s.Queue[0]].Admission.(QuietWaiting); ok && w.Head != 0 {
			at(w.Head.Add(LightWaitMax))
		}
	}
	for id := range s.CallWaits {
		if c := s.Calls[id]; c != nil && c.Exec == "" {
			if _, light := c.Admission.(Light); light {
				at(c.Opened.Add(LightWaitMax))
			}
		}
	}
	return next, ok
}

// EndWarn is what a call's CLI prints at its end about its quiet: a hold
// that lapsed, and light work let in beside it.
func EndWarn(c *Call) []string {
	var h QuietHeld
	var warn []string
	switch a := c.Admission.(type) {
	case QuietHeld:
		h = a
	case Light:
		if a.Lapsed != nil {
			h = *a.Lapsed
			warn = append(warn, fmt.Sprintf("quiet lapsed after %s: the run past it was not on a quiet machine", duration(QuietHoldMax)))
		}
	case QuietWaiting:
	}
	if h.Disturbed > 0 {
		warn = append(warn, fmt.Sprintf("quiet disturbed by %d %s: each waited %s, then ran beside it", h.Disturbed, plural(h.Disturbed, "call"), duration(LightWaitMax)))
	}
	return warn
}

// CheckUrgent refuses an --urgent a run cannot take: on light work, which
// waits at most LightWaitMax, so urgency has nothing to order; or a reason
// that is empty, longer than MaxUrgent bytes, or more than one line.
func CheckUrgent(why string, quiet bool) *Refusal {
	switch {
	case !quiet:
		return &Refusal{Class: ClassRefused, Cause: fmt.Sprintf("bad params: --urgent orders quiet runs; a plain run waits at most %s, so it has nothing to order", duration(LightWaitMax)),
			Next: `lease run -- <cmd…>, or lease run --quiet --urgent "<why>" -- <cmd…> for a timing a production problem waits on`}
	case why == "" || len(why) > MaxUrgent || strings.ContainsAny(why, "\r\n"):
		return &Refusal{Class: ClassRefused, Cause: fmt.Sprintf("bad params: --urgent needs its reason, one line of 1 to %d bytes", MaxUrgent),
			Next: `lease run --quiet --urgent "<the production problem or the user blocked now>" -- <cmd…>`}
	}
	return nil
}

// quietWaiting is a quiet call's line at --max: its place, and what the
// queue waits for.
func (r *red) quietWaiting(c *Call, w QuietWaiting) *Refusal {
	s := r.s
	cause := "quiet: "
	if w.Urgent != "" {
		cause += "urgent, "
	}
	cause += fmt.Sprintf("%d ahead, ", slices.Index(s.Queue, c.ID))
	if h := r.held(); h != nil {
		cause += fmt.Sprintf("held by %s for %s", h.Owner, duration(Seconds(max(0, s.now-h.Admission.(QuietHeld).Since)/1_000_000)))
	} else {
		head := s.Calls[s.Queue[0]]
		n := 0
		for _, id := range sortedCalls(s) {
			if o := s.Calls[id]; Running(s, o) && !r.inTree(o, head.ID) {
				n++
			}
		}
		for _, l := range sortedLeases(s) {
			if IsStarting(l.State) && !r.leaseInTree(l, head.ID) {
				n++
			}
		}
		cause += fmt.Sprintf("%d running outside it", n)
	}
	return &Refusal{Class: ClassWaiting, Cause: cause, Next: "rerun with run_in_background and --max 3600"}
}

// duration is d as Go prints a whole number of seconds: 30s, 4m12s, 1h0m0s.
func duration(d Seconds) string {
	h, m, sec := d/3600, d%3600/60, d%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%dm%ds", h, m, sec)
	case m > 0:
		return fmt.Sprintf("%dm%ds", m, sec)
	}
	return fmt.Sprintf("%ds", sec)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
