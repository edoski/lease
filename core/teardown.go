package core

import (
	"sort"
)

// Teardown: shedding (hooks first, reversible) and deleting (committed).

// shed moves a live lease toward Shed: added procs first, then each step in
// reverse, hook first.
func (r *red) shed(l *Lease) {
	switch st := l.State.(type) {
	case Starting:
		inFlight := true
		if _, isNeed := l.Plan.Steps[st.Next].(Need); isNeed {
			_, held := l.Runs[st.Next].(NeedHeld)
			inFlight = !held // only the lowering is in flight
		}
		if inFlight {
			r.set(l, Shedding{Next: st.Next})
			return
		}
		r.shedNext(l)
	case Checking, Ready, Degraded:
		r.shedNext(l)
	case Failed:
		if running(l) {
			return // the cleanup finishes first; settle sheds after
		}
		r.finishShed(l)
	case Shedding, SheddingAdded, Shed, Deleting, Removing:
	}
}

func (r *red) stopOneAdded(l *Lease, name string) {
	if a, ok := l.Added[name]; ok {
		r.emit(l, stopAdded(r.s, l, name, a, false))
	}
}

// stopAdded stops an added proc with what it was started with.
func stopAdded(s *State, l *Lease, name string, a Added, release bool) StopAdded {
	p, _ := a.Step.(Proc)
	return StopAdded{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Name: name, Proc: p, Env: stepEnv(s, l, a.Step),
		Run: a.Run, Mark: LeaseMark{l.ID, name}, Hook: true, Release: release}
}

// addedRunning lists the added procs that may still run, by name.
func addedRunning(l *Lease) []string {
	var names []string
	for _, name := range sortedAdded(l) {
		switch run := l.Added[name].Run.(type) {
		case ProcUp:
			names = append(names, name)
		case ProcDown:
			if !run.Exit.ByLease {
				names = append(names, name)
			}
		case Lost:
			names = append(names, name)
		default:
		}
	}
	return names
}

func sortedAdded(l *Lease) []string {
	names := make([]string, 0, len(l.Added))
	for n := range l.Added {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// needsStop: step j may have something running that a shed or a failed
// start's cleanup stops. A proc that died on its own may have left children;
// one the core stopped has left nothing. A finished plain job leaves nothing.
func needsStop(l *Lease, j int) bool {
	if _, lost := l.Runs[j].(Lost); lost {
		return true
	}
	switch st := l.Plan.Steps[j].(type) {
	case Proc:
		switch run := l.Runs[j].(type) {
		case ProcUp:
			return true
		case ProcDown:
			return !run.Exit.ByLease
		default:
			return false
		}
	case Job:
		run, ran := l.Runs[j].(JobDone)
		return ran && (st.Leaves || !run.Live) // a plain job runs until its result is current
	case Object:
		o, ok := l.Runs[j].(ObjectUp)
		return ok && o.Running
	case Dir:
		_, made := l.Runs[j].(DirMade)
		return made && st.Class == Scratch
	case Template, Port, Need:
		return false // a clone is its folder's content
	}
	return false
}

// shedNext stops the added procs that still run, else the highest step
// that does, or ends the shed. A stopped step no longer counts, so the shed
// walks down without a cursor and also covers steps above one that was
// starting, as in an input rerun.
func (r *red) shedNext(l *Lease) {
	if len(addedRunning(l)) > 0 {
		r.set(l, SheddingAdded{})
		r.stopAddedProcs(l)
		return
	}
	if j := highestUp(l); j >= 0 {
		r.set(l, Shedding{Next: j})
		r.stopStep(l, j)
		return
	}
	r.finishShed(l)
}

// stopAddedProcs stops every added proc that may still run, at once: a
// launcher started them, so they stop before any step.
func (r *red) stopAddedProcs(l *Lease) {
	for _, name := range addedRunning(l) {
		r.stopOneAdded(l, name)
	}
}

func (r *red) stopStep(l *Lease, j int) {
	st := l.Plan.Steps[j]
	if x, err := expandStep(r.s, l, st); err == nil {
		st = x // as its start got it; as frozen when a template no longer expands, since the stop must run
	}
	r.emit(l, StopStep{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Index: j, Step: st, Run: l.Runs[j], Mark: LeaseMark{l.ID, st.StepName()},
		Env: stepEnv(r.s, l, st), Cwd: cwdOf(l, st)})
}

func (r *red) stopped(l *Lease, j int) {
	if j < 0 || j >= len(l.Runs) {
		return
	}
	_, lost := l.Runs[j].(Lost)
	switch st := l.Plan.Steps[j].(type) {
	case Proc:
		switch run := l.Runs[j].(type) {
		case ProcUp:
			l.Runs[j] = ProcDown{Last: run.H, SysV: run.SysV, Exit: ExitInfo{ByLease: true}}
		case ProcDown:
			run.Exit.ByLease = true
			l.Runs[j] = run
		case Lost:
			l.Runs[j] = ProcDown{Exit: ExitInfo{ByLease: true}}
		default:
		}
	case Job:
		if run, ok := l.Runs[j].(JobDone); ok && (st.Leaves || !run.Live) || lost {
			l.Runs[j] = NotYet{} // stopped before its result was current, or a launcher whose hook ran
		}
	case Object:
		switch o := l.Runs[j].(type) {
		case ObjectUp:
			l.Runs[j] = ObjectUp{H: o.H}
		case Lost:
			l.Runs[j] = ObjectUp{} // stopped, and kept for the delete to destroy
		default:
		}
	case Dir:
		l.Runs[j] = NotYet{}
	case Template:
		if lost {
			l.Runs[j] = NotYet{}
		}
	case Port, Need:
	}
	r.touch(l)
	switch st := l.State.(type) {
	case Shedding:
		if st.Next != j {
			return
		}
		r.afterInFlight(l, st.Resume)
	case Failed:
		r.cleanupNext(l)
	default:
	}
}

// stopFailed: step j's stop, a shed's or a failed start's cleanup's, left
// something running. The step keeps reading as one that may run, so
// needsStop still names it; the walk stops there.
func (r *red) stopFailed(l *Lease, j int, c Cause) {
	if j < 0 || j >= len(l.Runs) {
		return
	}
	switch run := l.Runs[j].(type) {
	case ProcUp:
		l.Runs[j] = ProcDown{Last: run.H, SysV: run.SysV}
	case JobDone:
		run.Live = false // its hook ran: what it left is no current result
		l.Runs[j] = run
	default:
	}
	r.touch(l)
	switch st := l.State.(type) {
	case Shedding:
		if st.Next != j {
			return
		}
	case Failed:
	default:
		return
	}
	r.stopFailedLease(l, l.Plan.Steps[j].StepName(), c)
}

// stopFailedLease makes l Degraded{stop-failed} and fails what waited on its
// stop. settle leaves it be: a stop, a use, or retryStuck retries.
func (r *red) stopFailedLease(l *Lease, step string, c Cause) {
	r.set(l, Degraded{Step: step, Cause: c})
	r.answerWaits(l, stepRefusal(l.ID, step, c))
	r.failDependents(l)
}

// retryStuck retries what a failed stop or delete left, on an owner batch
// an outside event triggered: real activity on the machine, as the two-step
// delete's confirm needs, so a failure that lasts costs one retry per lease
// call rather than a loop. A lease degraded by a failed stop sheds again if
// the release rule still wants it shed; a stuck delete and a stuck call's
// stop run again. The daemon may never exit while other leases run, so the
// next start's retry alone could wait for ever.
func (r *red) retryStuck() {
	s := r.s
	for _, l := range sortedLeases(s) {
		switch st := l.State.(type) {
		case Degraded:
			if st.Cause.Kind == KindStopFailed && want(s, l) <= GradeShed {
				r.shedNext(l)
			}
		case Deleting, Removing:
			if deleteStuck(l) {
				r.reissue(l)
			}
		case Starting, Checking, Ready, Failed, Shedding, SheddingAdded, Shed:
		}
	}
	for _, id := range sortedEnding(s) {
		if rec := s.ending[id]; rec.Stuck != nil {
			rec.Stuck = nil
			s.ending[id] = rec
			r.stopCall(rec)
		}
	}
}

// cleanupNext goes on with a failed start's cleanup; once nothing runs, a use
// or a dependent that waited for it starts the lease.
func (r *red) cleanupNext(l *Lease) {
	r.cleanup(l)
	if !running(l) && (len(r.s.Waits[l.ID]) > 0 || r.awaited(l)) {
		r.next(l)
	}
}

func (r *red) finishShed(l *Lease) {
	var seen uint64
	if want(r.s, l) == GradeDelete {
		seen = r.endedBatch(l)
	}
	r.set(l, Shed{EndedSeen: seen})
	r.answerWaits(l, &Refusal{Class: ClassWaiting, Cause: "shed", Lease: l.ID})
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
		l := s.Leases[e.ID]
		if l == nil {
			return
		}
		switch st := l.State.(type) {
		case SheddingAdded:
			if st.Resume {
				r.next(l)
				return
			}
			r.stopOneAdded(l, e.Name)
		case Failed:
			r.stopOneAdded(l, e.Name)
		default:
		}
	default:
	}
}

// ---------- deleting ----------

// commitDelete is the only way into Deleting (I5): a confirmed second Ended
// read, or `lease rm`. The (owner, name) pair is free from here (I7).
// Its children, from need steps and a client's needs, go with it unless
// something else holds them.
func (r *red) commitDelete(l *Lease) {
	r.deleteNext(l, len(l.Plan.Steps)-1)
	r.commit[l.ID] = true
	r.answerWaits(l, Refuse(ClassGone, "%s is being deleted", l.ID))
	r.failDependents(l)
	for j, run := range l.Runs {
		if h, ok := run.(NeedHeld); ok {
			l.Runs[j] = NotYet{}
			r.dropNeed(l, h.ID)
		}
	}
	for _, name := range sortedAdded(l) {
		if h, ok := l.Added[name].Run.(NeedHeld); ok {
			delete(l.Added, name)
			r.dropNeed(l, h.ID)
		}
	}
}

func (r *red) deleteNext(l *Lease, k int) {
	for j := k; j >= 0; j-- {
		switch st := l.Plan.Steps[j].(type) {
		case Need:
			continue // its child went at the commit
		case Port:
			continue // claims free when the delete ends
		case Template:
			if _, lost := l.Runs[j].(Lost); !lost {
				continue // the clone goes with its Data folder
			}
			r.set(l, Deleting{Next: j}) // a cut build's leftovers stop before the folder goes
			r.emit(l, DeleteStep{ID: l.ID, Key: l.Key, Index: j, Step: st, Run: l.Runs[j], Mark: LeaseMark{l.ID, st.StepName()}})
			return
		case Dir, Proc, Job, Object:
			if _, notYet := l.Runs[j].(NotYet); notYet {
				continue
			}
			r.set(l, Deleting{Next: j})
			r.emit(l, DeleteStep{ID: l.ID, Key: l.Key, Index: j, Step: st, Run: l.Runs[j], Mark: LeaseMark{l.ID, st.StepName()}})
			return
		}
	}
	r.set(l, Removing{})
	r.emit(l, RemoveLease{ID: l.ID, Key: l.Key})
}

// deleteFailed: step j's delete left something. The lease stays committed
// at that step, and nothing after it runs, so the folder, its plan.json and
// the port claims stay for the retry.
func (r *red) deleteFailed(l *Lease, j int, c Cause) {
	if st, ok := l.State.(Deleting); ok && st.Next == j {
		r.set(l, Deleting{Next: j, Stuck: &c})
	}
}

func (r *red) deleted(l *Lease, j int) {
	st, ok := l.State.(Deleting)
	if !ok || st.Next != j {
		return
	}
	l.Runs[j] = NotYet{}
	r.deleteNext(l, j-1)
}

// removeFailed: the folder's removal left something; it stays, with its
// plan.json and the port claims, for the retry.
func (r *red) removeFailed(l *Lease, c Cause) {
	if _, ok := l.State.(Removing); ok {
		r.set(l, Removing{Stuck: &c})
	}
}

// leaseRemoved: the lease's last effect is done; it is gone.
func (r *red) leaseRemoved(l *Lease) {
	if _, ok := l.State.(Removing); !ok {
		return
	}
	s := r.s
	for p, c := range s.Ports {
		if c == (ClaimedByLease{l.ID}) {
			delete(s.Ports, p)
		}
	}
	delete(s.Leases, l.ID)
	delete(s.Waits, l.ID)
	r.removed = append(r.removed, l.ID)
	r.trig = true
}
