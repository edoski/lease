package core

import "slices"

// open starts a `lease run` or `lease exec` call. A call that re-attaches
// after a daemon restart is already open and answers at once (I13).
func (r *red) open(in Open) {
	s := r.s
	if c := s.Calls[in.Call.ID]; c != nil {
		if c.Owner.IsZero() && !in.Call.Owner.IsZero() || c.Exec == "" && in.Call.Exec != "" {
			// a call rebuilt from its mark after a restart lost its record:
			// the re-attaching CLI names its owner and its exec again
			if c.Owner.IsZero() {
				c.Owner = in.Call.Owner
			}
			if c.Exec == "" && in.Call.Exec != "" {
				l := s.Leases[in.Call.Exec]
				if l == nil || isDeleting(l) {
					r.refuse(in.Req, in.Call.Exec, ClassGone, "%s", in.Call.Exec)
					return
				}
				c.Exec = in.Call.Exec
				r.holdByCall(l, c.ID)
			}
			r.calls = append(r.calls, JournalCall{Call: c.Clone()})
		}
		if l := s.Leases[c.Exec]; l != nil && !isDeleting(l) {
			// an exec re-attaching: its command may never have started, so it
			// waits for its lease again; StartExec is idempotent by its mark
			s.CallWaits[c.ID] = in.Req
			r.use(l, Wait{Call: c.ID}, nil, c.Owner, c.ID)
			return
		}
		s.CallWaits[c.ID] = in.Req // admit answers, so a grant still holds
		return
	}
	r.heard(in.Call.Owner)
	c := in.Call
	c.Uses, c.Ports, c.Admission = nil, nil, Light{}
	for range in.Ports {
		p, ok := r.claim(Claim{Call: c.ID})
		if !ok {
			for _, q := range c.Ports {
				delete(s.Ports, q)
			}
			r.refuse(in.Req, "", ClassRefused, "no free port in the band")
			return
		}
		c.Ports = append(c.Ports, p)
	}
	r.queue(&c, in.Ask)
	s.Calls[c.ID] = &c
	s.CallWaits[c.ID] = in.Req
	if c.Exec == "" {
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
		return
	}
	l := s.Leases[c.Exec]
	if l == nil || isDeleting(l) {
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
		r.end(c.ID)
		r.refuse(in.Req, c.Exec, ClassGone, "%s", c.Exec)
		return
	}
	r.holdByCall(l, c.ID)
	r.use(l, Wait{Call: c.ID}, nil, c.Owner, c.ID)
}

// end: the call's CLI exited. Its holds, ports and quiet go now (I12);
// everything carrying its mark stops, and the record is tombstoned once that
// is done (CallStopped). Its own leases follow the release rule.
func (r *red) end(id CallID) {
	s := r.s
	c := s.Calls[id]
	if c == nil {
		return
	}
	for _, l := range sortedLeases(s) {
		r.unhold(l, HeldByCall{id})
		if len(s.Waits[l.ID]) == 0 {
			continue
		}
		ws := s.Waits[l.ID][:0]
		for _, w := range s.Waits[l.ID] {
			if w.Call != id {
				ws = append(ws, w)
			}
		}
		s.Waits[l.ID] = ws
	}
	for _, p := range c.Ports {
		delete(s.Ports, p)
	}
	if i := slices.Index(s.Queue, id); i >= 0 {
		s.Queue = slices.Delete(s.Queue, i, i+1)
	}
	delete(s.Calls, id)
	delete(s.CallWaits, id)
	// the record left until CallStopped claims nothing, so a restart only
	// stops what carries its mark
	rec := Call{ID: id, CLI: c.CLI, Owner: c.Owner, Exec: c.Exec, Admission: Light{}}
	s.ending[id] = rec
	r.calls = append(r.calls, JournalCall{Call: rec})
	r.stopCall(rec)
	r.trig = true
}

// stopCall stops what carries an ended call's mark, on its exec lease's
// queue when it has one.
func (r *red) stopCall(rec Call) {
	stop := StopCall{Call: rec.ID}
	if l := r.s.Leases[rec.Exec]; l != nil {
		stop.Exec, stop.Key = l.ID, l.Key
		r.emit(l, stop)
		return
	}
	r.global = append(r.global, stop)
}

func sortedEnding(s *State) []CallID {
	ids := make([]CallID, 0, len(s.ending))
	for id := range s.ending {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// queue queues a quiet or heavy call for admission. A call inside a running
// call's tree is that call's work, already admitted: it waits on nothing
// (I15), whatever it asks.
func (r *red) queue(c *Call, a Ask) {
	switch a := a.(type) {
	case QuietWaiting:
		c.Admission = a
	case HeavyWaiting:
		c.Admission = a
	case Light, nil:
		return
	}
	if r.inRunningTree(c) { // guard:I15
		c.Admission = Light{}
		return
	}
	r.s.Queue = append(r.s.Queue, c.ID)
}

// admit walks the queue in arrival order and admits each call the machine
// has room for, stopping at the first that must wait: nothing overtakes
// (§4.4). Then it answers every call it lets in.
func (r *red) admit() {
	s := r.s
	avail := r.available()
	for len(s.Queue) > 0 {
		c := s.Calls[s.Queue[0]]
		if !r.grant(c, &avail) {
			break
		}
		s.Queue = s.Queue[1:]
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
	}
	ids := make([]CallID, 0, len(s.CallWaits))
	for id := range s.CallWaits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		c := s.Calls[id]
		if c == nil || c.Exec != "" {
			continue // an exec answers when its command starts
		}
		switch c.Admission.(type) {
		case QuietHeld, HeavyRunning:
		case QuietWaiting, HeavyWaiting:
			continue
		case Light:
			if !r.lightAdmitted(c) {
				continue
			}
		}
		req := s.CallWaits[id]
		delete(s.CallWaits, id)
		r.reply(Reply{Req: req, Ports: c.Ports})
	}
}

// grant admits the queue's head c if it may run now, out of avail.
// Quiet runs once no work from outside its tree runs. Heavy work runs while
// no quiet is held, if it is the only heavy work or the machine has its
// demand free.
func (r *red) grant(c *Call, avail *Milli) bool {
	switch a := c.Admission.(type) {
	case QuietWaiting:
		if r.outsideWork(c) {
			return false
		}
		c.Admission = QuietHeld{Since: r.s.now}
		return true
	case HeavyWaiting:
		if r.quietHeld() {
			return false
		}
		fits := false
		if !r.heavyRunning() { // guard:I17
			fits = true // the first always runs: outside load never starves the queue
		}
		if *avail >= a.Demand { // guard:I17
			fits = true
		}
		if !fits {
			return false
		}
		*avail -= a.Demand
		c.Admission = HeavyRunning{Since: r.s.now, Work: a.Work, Demand: a.Demand}
		return true
	case Light, QuietHeld, HeavyRunning:
	}
	return false // only waiting calls queue
}

// Available is the CPU free for heavy work: the idle CPU of the last
// sample, less what each running heavy call is expected to use and did not
// yet (§4.4).
func Available(s *State) Milli {
	avail := s.Capacity.IdleMilli
	for _, id := range sortedCalls(s) {
		if h, ok := s.Calls[id].Admission.(HeavyRunning); ok {
			avail -= max(0, h.Demand-s.Capacity.Using[id])
		}
	}
	return avail
}

func (r *red) available() Milli { return Available(r.s) }

func (r *red) quietHeld() bool {
	for _, c := range r.s.Calls {
		if _, held := c.Admission.(QuietHeld); held {
			return true
		}
	}
	return false
}

func (r *red) heavyRunning() bool {
	for _, c := range r.s.Calls {
		if _, running := c.Admission.(HeavyRunning); running {
			return true
		}
	}
	return false
}

// lightAdmitted: light work runs unless a quiet is held or queued, but
// inside a running call's tree it always runs.
func (r *red) lightAdmitted(c *Call) bool {
	if r.inRunningTree(c) { // guard:I15
		return true
	}
	if r.quietHeld() {
		return false
	}
	for _, id := range r.s.Queue {
		if _, quiet := r.s.Calls[id].Admission.(QuietWaiting); quiet {
			return false
		}
	}
	return true
}

// Running: the call was let in and its command may run.
func Running(s *State, c *Call) bool {
	switch c.Admission.(type) {
	case QuietHeld, HeavyRunning:
		return true
	case Light:
		_, waiting := s.CallWaits[c.ID]
		return !waiting
	case QuietWaiting, HeavyWaiting:
	}
	return false
}

// inRunningTree: some call c was started inside, at any depth, is running.
func (r *red) inRunningTree(c *Call) bool {
	for i, a := 0, r.s.Calls[c.Admitted]; a != nil && i <= len(r.s.Calls); i, a = i+1, r.s.Calls[a.Admitted] {
		if Running(r.s, a) {
			return true
		}
	}
	return false
}

// inTree: c is root or was started, at any depth, inside root's TMPDIR.
func (r *red) inTree(c *Call, root CallID) bool { return InTree(r.s, c, root) }

// InTree: c is root or was started, at any depth, inside root's TMPDIR.
func InTree(s *State, c *Call, root CallID) bool {
	for i := 0; c != nil && i <= len(s.Calls); i++ {
		if c.ID == root {
			return true
		}
		if c.Admitted == "" {
			return false
		}
		c = s.Calls[c.Admitted]
	}
	return false
}

// outsideWork: a running call, or a starting lease, from outside head's
// tree.
func (r *red) outsideWork(head *Call) bool {
	s := r.s
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if Running(s, c) && !r.inTree(c, head.ID) {
			return true
		}
	}
	for _, l := range sortedLeases(s) {
		if _, starting := l.State.(Starting); starting && !r.leaseInTree(l, head.ID) {
			return true
		}
	}
	return false
}

func (r *red) leaseInTree(l *Lease, root CallID) bool {
	if l.Owner.scheme == "call" {
		if c := r.s.Calls[CallID(l.Owner.opaque)]; c != nil && r.inTree(c, root) {
			return true
		}
	}
	for h := range l.Holds {
		if hc, ok := h.(HeldByCall); ok {
			if c := r.s.Calls[hc.ID]; c != nil && r.inTree(c, root) {
				return true
			}
		}
	}
	return false
}

func sortedCalls(s *State) []CallID {
	ids := make([]CallID, 0, len(s.Calls))
	for id := range s.Calls {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
