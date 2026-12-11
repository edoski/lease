package core

import "slices"

// want is the only place a grade is decided (§2.1).
func want(s *State, l *Lease) Grade {
	g := gradeOf(phaseOf(s, l.Owner))
	for h := range l.Holds {
		g = max(g, gradeOfHolder(s, h))
	}
	return g
}

// Want is want for the daemon's `lease ls` and the simulation's checks.
func Want(s *State, l *Lease) Grade { return want(s, l) }

func gradeOf(p Phase) Grade {
	if p == Active {
		return GradeRun
	}
	return GradeDelete
}

// phaseOf: a call owner is Active exactly while its call is open; any other
// owner is what its source last answered, unknown being Active.
func phaseOf(s *State, o OwnerURI) Phase {
	if o.scheme == "call" {
		if _, open := s.Calls[CallID(o.opaque)]; open {
			return Active
		}
		return Ended
	}
	return s.Answers[o].Effective()
}

func gradeOfHolder(s *State, h Holder) Grade {
	switch h := h.(type) {
	case HeldByOwner:
		return gradeOf(phaseOf(s, h.URI))
	case HeldByLease:
		d := s.Leases[h.ID]
		if d == nil {
			return GradeDelete
		}
		switch d.State.(type) {
		case Shed:
			return GradeShed
		case Deleting, Removing:
			return GradeDelete
		case Starting, Checking, Ready, Degraded, Failed, Shedding, SheddingAdded:
			return GradeRun
		}
	case HeldByCall:
		if s.Calls[h.ID] != nil {
			return GradeRun
		}
	}
	return GradeDelete
}

// ---------- owner batches (§5.3) ----------

// ask sends the next batch: every owner and owner-holder of every lease,
// apart from call owners, which the core answers itself.
func (r *red) ask(outside bool) (AskOwners, bool) {
	s := r.s
	slots := slotOwners(s)
	if len(s.Leases) == 0 && len(slots) == 0 {
		s.again, s.againOut = false, false
		return AskOwners{}, false
	}
	var owners []OwnerURI
	fresh := false
	add := func(o OwnerURI) {
		if o.scheme != "call" && !slices.Contains(owners, o) {
			owners = append(owners, o)
		}
	}
	for _, l := range sortedLeases(s) {
		add(l.Owner)
		for h := range l.Holds {
			if ho, ok := h.(HeldByOwner); ok {
				add(ho.URI)
			}
		}
		if st, ok := l.State.(Shed); ok && st.EndedSeen != 0 {
			fresh = true
		}
	}
	for _, o := range slots {
		add(o)
		fresh = true // a holder ends only on a fresh Ended read (settled)
	}
	slices.SortFunc(owners, func(a, b OwnerURI) int {
		if a.String() < b.String() {
			return -1
		}
		if a.String() > b.String() {
			return 1
		}
		return 0
	})
	s.Batch++
	s.asking, s.askOutside = true, outside
	s.again, s.againOut = false, false
	return AskOwners{Batch: s.Batch, Owners: owners, Fresh: fresh, Outside: outside}, true
}

// answers applies one batch: each answer, then the two-step delete (I5).
func (r *red) answers(in Answers) {
	s := r.s
	if !s.asking || in.Batch != s.Batch {
		return
	}
	s.asking = false
	outside := s.askOutside
	for o, a := range in.Got {
		a.Batch = in.Batch
		if h, ok := s.heard[o]; ok && in.Batch <= h && a.Phase == Ended {
			a = Answer{Batch: in.Batch, Why: "read before the owner's own request"}
		}
		s.Answers[o] = a
	}
	for o, h := range s.heard {
		if in.Batch > h {
			delete(s.heard, o)
		}
	}
	for _, l := range sortedLeases(s) {
		r.answered(l.Owner, in)
		for h := range l.Holds {
			if ho, ok := h.(HeldByOwner); ok {
				r.answered(ho.URI, in)
			}
		}
	}
	for _, o := range slotOwners(s) {
		r.answered(o, in)
	}
	if outside {
		r.retryStuck()
	}
	r.settled(in.Batch)
	r.settle()
	for _, l := range sortedLeases(s) {
		st, ok := l.State.(Shed)
		if !ok {
			continue
		}
		if want(s, l) != GradeDelete {
			if st.EndedSeen != 0 {
				r.set(l, Shed{})
			}
			continue
		}
		if st.EndedSeen == 0 {
			r.set(l, Shed{EndedSeen: in.Batch}) // the first read, journaled
			continue
		}
		if in.Batch <= st.EndedSeen { // guard:I5
			continue
		}
		if !outside { // guard:I5
			continue
		}
		if !r.freshEnded(l, in.Batch) { // guard:I5
			continue
		}
		r.commitDelete(l)
	}
}

// answered completes one owner's answer for a batch: the core answers for a
// call owner itself, and an owner its source left out is unknown, since a
// dead source keeps everything.
func (r *red) answered(o OwnerURI, in Answers) {
	if o.scheme == "call" {
		r.s.Answers[o] = Answer{Phase: phaseOf(r.s, o), Known: true, Fresh: true, Batch: in.Batch}
		return
	}
	if _, ok := in.Got[o]; !ok { // guard:I4
		r.s.Answers[o] = Answer{Batch: in.Batch, Why: "no answer from its source"}
	}
}

// freshEnded: every owner reference of l was read Ended, fresh, in batch b.
func (r *red) freshEnded(l *Lease, b uint64) bool {
	owners := []OwnerURI{l.Owner}
	for h := range l.Holds {
		if ho, ok := h.(HeldByOwner); ok {
			owners = append(owners, ho.URI)
		}
	}
	for _, o := range owners {
		a := r.s.Answers[o]
		if a.Batch != b || !a.Fresh || !a.Known || a.Phase != Ended {
			return false
		}
	}
	return true
}
