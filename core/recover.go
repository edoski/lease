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
		c := calls[i].clone()
		s.Calls[c.ID] = &c
		for _, p := range c.Ports {
			s.Ports[p] = Claim{Call: c.ID}
		}
	}
	for _, id := range sortedCalls(s) {
		if _, held := s.Calls[id].Quiet.(QuietHeld); held {
			s.QuietQ = append(s.QuietQ, id)
		}
	}
	for _, id := range sortedCalls(s) {
		if _, waiting := s.Calls[id].Quiet.(QuietWaiting); waiting {
			s.QuietQ = append(s.QuietQ, id)
		}
	}
	for i := range leases {
		l := leases[i].clone()
		s.Leases[l.ID] = &l
		if sh, ok := l.State.(Shed); ok && sh.EndedSeen > s.Batch {
			s.Batch = sh.EndedSeen
		}
		for j, run := range l.Runs {
			if c, ok := run.(PortClaimed); ok {
				s.Ports[c.Port] = Claim{Lease: l.ID}
			}
			if up, ok := run.(ProcUp); ok && !obs.Alive[up.H] { // guard:I13
				l.Runs[j] = ProcDown{Last: up.H, SysV: up.SysV}
				r.degrade(&l, Exited{Step: l.Plan.Steps[j].StepName(), H: up.H})
			}
		}
		for _, name := range sortedAdded(&l) {
			switch run := l.Added[name].Run.(type) {
			case PortClaimed:
				s.Ports[run.Port] = Claim{Lease: l.ID}
			case ProcUp:
				if !obs.Alive[run.H] {
					l.Added[name] = Added{Step: l.Added[name].Step, Run: ProcDown{Last: run.H}}
					r.degrade(&l, Exited{Step: name, H: run.H})
				}
			default:
			}
		}
	}
	for _, l := range sortedLeases(s) {
		r.reissue(l)
	}
	for _, id := range sortedCalls(s) {
		if !obs.CLIs[id] { // guard:I12
			r.end(id)
		}
	}
	r.settle()
	return s, r.flush()
}

// reissue emits the effect a lease's state implies was in flight.
func (r *red) reissue(l *Lease) {
	switch st := l.State.(type) {
	case Starting:
		if st.Next < len(l.Plan.Steps) {
			if _, need := l.Plan.Steps[st.Next].(Need); !need {
				r.startStep(l, st.Next, false)
				return
			}
		}
		r.next(l)
	case Shedding:
		if needsStop(l, st.Next) {
			r.stopStep(l, st.Next)
			return
		}
		r.afterInFlight(l, st)
	case Failed:
		r.cleanup(l)
	case Deleting:
		if st.Next < 0 {
			r.emit(l, RemoveLease{ID: l.ID, Key: l.Key})
			return
		}
		step := l.Plan.Steps[st.Next]
		r.emit(l, DeleteStep{ID: l.ID, Key: l.Key, Index: st.Next, Step: step, Run: l.Runs[st.Next], Mark: LeaseMark{l.ID, step.StepName()}})
	case Ready, Degraded, Shed:
	}
}

// ---------- copies for records ----------

func (l *Lease) clone() Lease {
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

// Clone is a deep copy of the lease's mutable parts.
func (l *Lease) Clone() Lease { return l.clone() }

func (c *Call) clone() Call {
	d := *c
	d.Uses = slices.Clone(c.Uses)
	d.Ports = slices.Clone(c.Ports)
	return d
}

// Clone is a deep copy of the call.
func (c *Call) Clone() Call { return c.clone() }
