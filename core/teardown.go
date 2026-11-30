package core

import (
	"fmt"
	"sort"
)

// Teardown: shedding (hooks first, reversible) and deleting (committed).

// shed moves a live lease toward Shed: added procs first, then each step in
// reverse, hook first.
func (r *red) shed(l *Lease) {
	switch st := l.State.(type) {
	case Starting:
		r.stopAdded(l)
		n := len(l.Plan.Steps)
		if st.Next == n {
			r.shedNext(l, n-1)
			return
		}
		inFlight := true
		if _, isNeed := l.Plan.Steps[st.Next].(Need); isNeed {
			_, held := l.Runs[st.Next].(NeedHeld)
			inFlight = !held // only the lowering is in flight
		}
		if inFlight {
			r.set(l, Shedding{Next: st.Next})
			return
		}
		r.shedNext(l, st.Next-1)
	case Ready, Degraded:
		r.stopAdded(l)
		r.shedNext(l, len(l.Plan.Steps)-1)
	case Failed:
		if highestUp(l) >= 0 {
			return // the cleanup finishes first; settle sheds after
		}
		r.stopAdded(l)
		r.finishShed(l)
	case Shedding, Shed, Deleting:
	}
}

func (r *red) stopAdded(l *Lease) {
	for _, name := range sortedAdded(l) {
		a := l.Added[name]
		if _, up := a.Run.(ProcUp); up {
			r.emit(l, StopAdded{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Name: name, Run: a.Run, Mark: LeaseMark{l.ID, name}, Hook: true})
		}
	}
}

func sortedAdded(l *Lease) []string {
	names := make([]string, 0, len(l.Added))
	for n := range l.Added {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// needsStop: step j has something a shed stops.
func needsStop(l *Lease, j int) bool {
	switch st := l.Plan.Steps[j].(type) {
	case Proc, Job:
		_, notYet := l.Runs[j].(NotYet)
		return !notYet
	case Object:
		o, ok := l.Runs[j].(ObjectUp)
		return ok && o.Running
	case Dir:
		_, made := l.Runs[j].(DirMade)
		return made && st.Class == Scratch
	case Port, Need:
		return false
	}
	return false
}

func (r *red) shedNext(l *Lease, k int) {
	for j := k; j >= 0; j-- {
		if needsStop(l, j) {
			r.set(l, Shedding{Next: j})
			r.stopStep(l, j)
			return
		}
	}
	r.finishShed(l)
}

func (r *red) stopStep(l *Lease, j int) {
	st := l.Plan.Steps[j]
	r.emit(l, StopStep{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Index: j, Step: st, Run: l.Runs[j], Mark: LeaseMark{l.ID, st.StepName()}})
}

func (r *red) stopped(l *Lease, j int) {
	if j < 0 || j >= len(l.Runs) {
		return
	}
	switch st := l.Plan.Steps[j].(type) {
	case Proc:
		if up, ok := l.Runs[j].(ProcUp); ok {
			l.Runs[j] = ProcDown{Last: up.H, SysV: up.SysV}
		}
	case Job:
		if st.Leaves {
			l.Runs[j] = NotYet{}
		}
	case Object:
		if o, ok := l.Runs[j].(ObjectUp); ok {
			l.Runs[j] = ObjectUp{H: o.H}
		}
	case Dir:
		l.Runs[j] = NotYet{}
	case Port, Need:
	}
	r.touch(l)
	switch st := l.State.(type) {
	case Shedding:
		if st.Next != j {
			return
		}
		if st.Resume {
			r.next(l)
			return
		}
		r.shedNext(l, j-1)
	case Failed:
		r.cleanup(l)
		if highestUp(l) < 0 && len(r.s.Waits[l.ID]) > 0 {
			r.next(l) // a use waited for the cleanup
		}
	default:
	}
}

func (r *red) finishShed(l *Lease) {
	var seen uint64
	if want(r.s, l) == GradeDelete {
		seen = r.endedBatch(l)
	}
	r.set(l, Shed{EndedSeen: seen})
	r.answerWaits(l, StillWait, "shed")
}

// endedBatch is the batch of the Ended read that makes l's owner ended.
func (r *red) endedBatch(l *Lease) uint64 {
	if l.Owner.scheme == "call" {
		return r.s.Batch
	}
	return r.s.Answers[l.Owner].Batch
}

func (r *red) dropped(e Effect) {
	s := r.s
	switch e := e.(type) {
	case StopStep:
		l := s.Leases[e.ID]
		if l == nil {
			return
		}
		switch st := l.State.(type) {
		case Shedding:
			if st.Next != e.Index {
				return
			}
			if st.Resume {
				r.next(l)
				return
			}
			r.stopStep(l, e.Index)
		case Failed:
			r.cleanup(l)
		default:
		}
	case StartStep:
		l := s.Leases[e.ID]
		if l == nil {
			return
		}
		if st, ok := l.State.(Starting); ok && st.Next == e.Index {
			r.next(l)
		}
	case StopAdded:
		if l := s.Leases[e.ID]; l != nil {
			r.answerAdded(l, e.Name, Refused, "dropped: the lease is in use")
		}
	default:
	}
}

// ---------- deleting ----------

// commitDelete is the only way into Deleting (I5): a confirmed second Ended
// read, or `lease rm`. The (owner, name) pair is free from here (I7).
func (r *red) commitDelete(l *Lease) {
	r.set(l, Deleting{Next: len(l.Plan.Steps) - 1})
	r.commit[l.ID] = true
	r.answerWaits(l, Refused, fmt.Sprintf("gone: %s is being deleted", l.ID))
	r.failDependents(l)
	r.deleteNext(l, len(l.Plan.Steps)-1)
}

func (r *red) deleteNext(l *Lease, k int) {
	for j := k; j >= 0; j-- {
		switch st := l.Plan.Steps[j].(type) {
		case Need:
			if h, ok := l.Runs[j].(NeedHeld); ok {
				if c := r.s.Leases[h.ID]; c != nil {
					r.unhold(c, HeldByLease{l.ID})
				}
				l.Runs[j] = NotYet{}
			}
			continue
		case Port:
			continue // claims free when the delete ends
		case Dir, Proc, Job, Object:
			if _, notYet := l.Runs[j].(NotYet); notYet {
				continue
			}
			r.set(l, Deleting{Next: j})
			r.emit(l, DeleteStep{ID: l.ID, Key: l.Key, Index: j, Step: st, Run: l.Runs[j], Mark: LeaseMark{l.ID, st.StepName()}})
			return
		}
	}
	r.set(l, Deleting{Next: -1})
	r.emit(l, RemoveLease{ID: l.ID, Key: l.Key})
}

func (r *red) deleted(l *Lease, j int) {
	st, ok := l.State.(Deleting)
	if !ok || st.Next != j {
		return
	}
	if j >= 0 {
		l.Runs[j] = NotYet{}
		r.deleteNext(l, j-1)
		return
	}
	s := r.s
	for p, c := range s.Ports {
		if c.Lease == l.ID {
			delete(s.Ports, p)
		}
	}
	delete(s.Leases, l.ID)
	delete(s.Waits, l.ID)
	r.removed = append(r.removed, l.ID)
	r.trig = true
}
