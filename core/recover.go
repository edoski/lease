package core

import "slices"

// Observed is what the daemon reads from the world at start: whether each
// recorded process is still the same process (Platform.Same), and whether
// each call's CLI still lives.
type Observed struct {
	Alive map[ProcHandle]bool
	CLIs  map[CallID]bool
}

// Recover rebuilds the state from the journal's last records and the world,
// adopting what lives and reissuing the effect each lease's state implies.
// A restart touches nothing that is up (I13).
func Recover(leases []Lease, calls []Call, obs Observed) (*State, []Effect) {
	s := NewState()
	r := newRed(s)
	for i := range calls {
		c := calls[i].Clone()
		s.Calls[c.ID] = &c
		for _, p := range c.Ports {
			s.Ports[p] = ClaimedByCall{c.ID}
		}
	}
	for _, id := range sortedCalls(s) {
		switch s.Calls[id].Admission.(type) {
		case QuietWaiting:
			s.Queue = append(s.Queue, id)
		case Light, QuietHeld:
		}
	}
	slices.SortStableFunc(s.Queue, func(a, b CallID) int { // urgent first, then by Opened (I19)
		if ahead(s.Calls[a], s.Calls[b]) {
			return -1
		}
		if ahead(s.Calls[b], s.Calls[a]) {
			return 1
		}
		return 0
	})
	for i := range leases {
		l := leases[i].Clone()
		s.Leases[l.ID] = &l
		if sh, ok := l.State.(Shed); ok && sh.EndedSeen > s.Batch {
			s.Batch = sh.EndedSeen
		}
		for j, run := range l.Runs {
			if c, ok := run.(PortClaimed); ok {
				s.Ports[c.Port] = ClaimedByLease{l.ID}
			}
			if up, ok := run.(ProcUp); ok && !obs.Alive[up.H] { // guard:I13
				l.Runs[j] = ProcDown{Last: up.H, SysV: up.SysV}
				r.degrade(&l, Exited{Step: l.Plan.Steps[j].StepName(), H: up.H})
			}
		}
		for _, name := range sortedAdded(&l) {
			switch run := l.Added[name].Run.(type) {
			case PortClaimed:
				s.Ports[run.Port] = ClaimedByLease{l.ID}
			case ProcUp:
				if !obs.Alive[run.H] {
					l.Added[name] = Added{Step: l.Added[name].Step, Run: ProcDown{Last: run.H}}
					staleLaunchers(&l) // as at its exit: the launcher's rerun spawns it again
					r.degrade(&l, Exited{Step: name, H: run.H})
				}
			default:
			}
		}
	}
	// A call's record is written before its leases' in one append, so a
	// crash may keep the uses it names and lose the holds they made.
	for _, id := range sortedCalls(s) {
		for _, u := range s.Calls[id].Uses {
			if l := s.Leases[u]; l != nil && !isDeleting(l) {
				l.Holds[HeldByCall{id}] = struct{}{}
			}
		}
	}
	for _, l := range sortedLeases(s) {
		lost(l)
		r.reissue(l)
	}
	for _, id := range sortedCalls(s) {
		if s.Calls[id].StopCLI {
			r.end(id) // it ended for its owner's settling: its stop goes on, its CLI's included (I23)
			continue
		}
		if !obs.CLIs[id] { // guard:I12
			r.end(id)
		}
	}
	r.settle()
	return s, r.flush()
}

// lost: the start in flight when the daemon died may have left processes or
// an object behind, so its step is recorded as one that ran.
func lost(l *Lease) {
	switch st := l.State.(type) {
	case Starting:
		mayRun(l, st.Next)
	case Shedding:
		mayRun(l, st.Next)
	case Checking, Ready, Degraded, Failed, SheddingAdded, Shed, Deleting, Removing:
	}
}

// mayRun records step i as one that may have left something running: the
// next stop names it, and its next start is a restart, never a second copy.
func mayRun(l *Lease, i int) {
	if i < 0 || i >= len(l.Runs) {
		return
	}
	if down, ok := l.Runs[i].(ProcDown); ok {
		down.Exit.ByLease = false // stopped before, but started again since
		l.Runs[i] = down
		return
	}
	if done, ok := l.Runs[i].(JobDone); ok {
		if j, plain := l.Plan.Steps[i].(Job); plain && !j.Leaves {
			done.Live = false // an input rerun was in flight: its result is not current, and it may still run
			l.Runs[i] = done
		}
		return
	}
	if _, notYet := l.Runs[i].(NotYet); !notYet {
		return
	}
	switch l.Plan.Steps[i].(type) {
	case Proc, Job, Object, Template:
		l.Runs[i] = Lost{}
	case Dir, Port, Need:
	}
}

// reissue emits the effect a lease's state implies was in flight.
func (r *red) reissue(l *Lease) {
	switch st := l.State.(type) {
	case Starting:
		if _, need := l.Plan.Steps[st.Next].(Need); !need {
			r.startStep(l, st.Next, false)
			return
		}
		r.next(l)
	case Checking:
		r.next(l)
	case Shedding:
		if needsStop(l, st.Next) {
			r.stopStep(l, st.Next)
			return
		}
		r.afterInFlight(l, st.Resume)
	case SheddingAdded:
		if len(addedRunning(l)) > 0 {
			r.stopAddedProcs(l)
			return
		}
		r.afterInFlight(l, st.Resume)
	case Failed:
		r.cleanup(l)
	case Deleting:
		if st.Stuck != nil {
			r.set(l, Deleting{Next: st.Next}) // retried now
		}
		step := l.Plan.Steps[st.Next]
		r.emit(l, DeleteStep{ID: l.ID, Key: l.Key, Index: st.Next, Step: step, Run: l.Runs[st.Next], Mark: LeaseMark{l.ID, step.StepName()}})
	case Removing:
		if st.Stuck != nil {
			r.set(l, Removing{}) // retried now
		}
		r.emit(l, RemoveLease{ID: l.ID, Key: l.Key})
	case Ready, Degraded, Shed:
	}
}

// ---------- copies for records ----------

// Clone is a deep copy of the lease's mutable parts, for its record.
func (l *Lease) Clone() Lease {
	c := *l
	c.Holds = make(map[Holder]struct{}, len(l.Holds))
	for h := range l.Holds {
		c.Holds[h] = struct{}{}
	}
	c.Runs = slices.Clone(l.Runs)
	c.Added = make(map[string]Added, len(l.Added))
	for k, v := range l.Added {
		c.Added[k] = v
	}
	if f, ok := l.State.(Failed); ok {
		f.Tail = slices.Clone(f.Tail)
		c.State = f
	}
	return c
}

// Clone is a deep copy of the call, for its record.
func (c *Call) Clone() Call {
	d := *c
	d.Uses = slices.Clone(c.Uses)
	d.Ports = slices.Clone(c.Ports)
	if c.Slot != nil {
		sl := *c.Slot
		d.Slot = &sl
	}
	return d
}
