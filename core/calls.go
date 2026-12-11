package core

import "slices"

// open starts a `lease run` or `lease exec` call. A call that re-attaches
// after a daemon restart is already open and answers at once (I13): a
// light call whose open was answered runs its command, so it never waits
// again; one whose open the restart cut goes through admission again.
func (r *red) open(in Open) {
	s := r.s
	if c := s.Calls[in.Call.ID]; c != nil {
		if c.Owner.IsZero() && !in.Call.Owner.IsZero() || c.Exec == "" && in.Call.Exec != "" || c.Work == "" && in.Call.Work != "" || c.Slot == nil && in.Call.Slot != nil {
			// a call rebuilt from its mark after a restart lost its record:
			// the re-attaching CLI names its owner, its exec and its command
			// again
			if c.Owner.IsZero() {
				c.Owner = in.Call.Owner
			}
			if c.Work == "" {
				c.Work = in.Call.Work
			}
			if c.Slot == nil && in.Call.Slot != nil {
				c.Slot = &Slot{Name: in.Call.Slot.Name, Size: max(1, in.Call.Slot.Size)} // it waits for the slot again
				if in.Reattach {
					c.Slot.Held = max(s.now, 1) // it was let in, so it held the slot: it counts again
				}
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
			r.use(l, ExecWait{c.ID}, nil, c.Owner, c.ID)
			return
		}
		if _, light := c.Admission.(Light); light && in.Reattach {
			r.reply(Reply{Req: in.Req, Ports: c.Ports})
			return
		}
		s.CallWaits[c.ID] = in.Req // admit answers, so a grant still holds
		return
	}
	r.heard(in.Call.Owner)
	c := in.Call
	c.Uses, c.Ports, c.Admission, c.Opened = nil, nil, Light{}, s.now
	if _, quiet := in.Ask.(QuietWaiting); quiet && c.Owner.IsZero() && !r.inRunningTree(&c) { // guard:I22
		r.refuseWith(in.Req, NoOwnerQuiet())
		return
	}
	if c.Slot != nil {
		_, quiet := in.Ask.(QuietWaiting)
		if rf := CheckSlot(c.Slot.Name, quiet, c.Exec != ""); rf != nil {
			r.refuseWith(in.Req, rf)
			return
		}
		c.Slot = &Slot{Name: c.Slot.Name, Size: max(1, c.Slot.Size)}
	}
	for range in.Ports {
		p, ok := r.claim(ClaimedByCall{c.ID})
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
	if r.s.Low && !r.inRunningTree(&c) { // guard:I21
		r.s.Parked = append(r.s.Parked, c.ID) // its use of the lease, a resume included, waits for memory (unpark)
		return
	}
	r.use(l, ExecWait{c.ID}, nil, c.Owner, c.ID)
}

// end: the call's CLI exited. Its holds, ports and quiet go now (I12);
// everything carrying its mark stops, and the record is tombstoned once that
// is done (CallStopped). Its own leases follow the release rule.
func (r *red) end(id CallID) { r.endCall(id, false) }

// endCall ends the call as end does; with cli, its CLI is stopped too,
// for a call that ends while its CLI lives (I23).
func (r *red) endCall(id CallID, cli bool) {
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
			if w != (ExecWait{id}) {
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
	if i := slices.Index(s.Parked, id); i >= 0 {
		s.Parked = slices.Delete(s.Parked, i, i+1)
	}
	delete(s.Calls, id)
	delete(s.CallWaits, id)
	// the record left until CallStopped claims nothing, so a restart only
	// stops what carries its mark
	rec := Call{ID: id, CLI: c.CLI, Owner: c.Owner, Exec: c.Exec, Admission: Light{}, StopCLI: cli || c.StopCLI}
	s.ending[id] = rec
	r.calls = append(r.calls, JournalCall{Call: rec})
	r.stopCall(rec)
	r.trig = true
}

// stopCall stops what carries an ended call's mark, on its exec lease's
// queue when it has one, and its CLI when its record says so.
func (r *red) stopCall(rec Call) {
	stop := StopCall{Call: rec.ID}
	if rec.StopCLI {
		stop.CLI = rec.CLI
	}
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

// Running: the call was let in and its command may run.
func Running(s *State, c *Call) bool {
	switch c.Admission.(type) {
	case QuietHeld:
		return true
	case Light:
		_, waiting := s.CallWaits[c.ID]
		return !waiting
	case QuietWaiting:
	}
	return false
}

// inRunningTree: some call c was started inside, at any depth, is running.
func (r *red) inRunningTree(c *Call) bool { return InRunningTree(r.s, c) }

// InRunningTree: some call c was started inside, at any depth, is running.
func InRunningTree(s *State, c *Call) bool {
	for i, a := 0, s.Calls[c.Admitted]; a != nil && i <= len(s.Calls); i, a = i+1, s.Calls[a.Admitted] {
		if Running(s, a) {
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
	calls, leases := Outside(r.s, head)
	return len(calls)+len(leases) > 0
}

// LeaseInTree: l is owned or held by a call in root's tree.
func LeaseInTree(s *State, l *Lease, root CallID) bool {
	if l.Owner.scheme == "call" {
		if c := s.Calls[CallID(l.Owner.opaque)]; c != nil && InTree(s, c, root) {
			return true
		}
	}
	for h := range l.Holds {
		if hc, ok := h.(HeldByCall); ok {
			if c := s.Calls[hc.ID]; c != nil && InTree(s, c, root) {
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
