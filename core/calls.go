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
					r.refuse(in.Req, in.Call.Exec, Refused, "gone: %s", in.Call.Exec)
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
		s.CallWaits[c.ID] = in.Req // admit answers, so quiet still holds
		return
	}
	r.heard(in.Call.Owner)
	c := in.Call
	c.Uses, c.Ports, c.Quiet = nil, nil, NoQuiet{}
	for range in.Ports {
		p, ok := r.claim(Claim{Call: c.ID})
		if !ok {
			for _, q := range c.Ports {
				delete(s.Ports, q)
			}
			r.refuse(in.Req, "", Refused, "refused: no free port in the band")
			return
		}
		c.Ports = append(c.Ports, p)
	}
	if in.Quiet {
		c.Quiet = QuietWaiting{}
		s.QuietQ = append(s.QuietQ, c.ID)
	}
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
		r.refuse(in.Req, c.Exec, Refused, "gone: %s", c.Exec)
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
	if i := slices.Index(s.QuietQ, id); i >= 0 {
		s.QuietQ = slices.Delete(s.QuietQ, i, i+1)
	}
	delete(s.Calls, id)
	delete(s.CallWaits, id)
	// the record left until CallStopped claims nothing, so a restart only
	// stops what carries its mark
	rec := Call{ID: id, CLI: c.CLI, Owner: c.Owner, Exec: c.Exec, Quiet: NoQuiet{}}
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

// admit grants quiet to the queue's head once no shared work from outside its
// tree is in flight, and lets waiting calls in once quiet allows them (§4.4).
func (r *red) admit() {
	s := r.s
	if len(s.QuietQ) > 0 {
		head := s.Calls[s.QuietQ[0]]
		if _, waiting := head.Quiet.(QuietWaiting); waiting && !r.outsideWork(head) {
			head.Quiet = QuietHeld{Since: s.now}
			r.calls = append(r.calls, JournalCall{Call: head.Clone()})
		}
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
		switch c.Quiet.(type) {
		case QuietHeld:
		case QuietWaiting:
			continue
		case NoQuiet:
			if !r.admitted(c) {
				continue
			}
		}
		req := s.CallWaits[id]
		delete(s.CallWaits, id)
		r.reply(Reply{Req: req, Code: OK, Ports: c.Ports})
	}
}

// admitted: no quiet request is queued, or c belongs to the head's tree.
func (r *red) admitted(c *Call) bool {
	if len(r.s.QuietQ) == 0 {
		return true
	}
	if r.inTree(c, r.s.QuietQ[0]) { // guard:I15
		return true
	}
	return false
}

// inTree: c is root or was started, at any depth, inside root's TMPDIR.
func (r *red) inTree(c *Call, root CallID) bool {
	for i := 0; c != nil && i <= len(r.s.Calls); i++ {
		if c.ID == root {
			return true
		}
		if c.Admitted == "" {
			return false
		}
		c = r.s.Calls[c.Admitted]
	}
	return false
}

// outsideWork: an admitted call without quiet, or a starting lease, from
// outside head's tree.
func (r *red) outsideWork(head *Call) bool {
	s := r.s
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if _, plain := c.Quiet.(NoQuiet); !plain || r.inTree(c, head.ID) {
			continue
		}
		if _, waiting := s.CallWaits[id]; !waiting {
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
