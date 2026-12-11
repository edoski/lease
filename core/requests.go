package core

import (
	"fmt"
	"maps"
	"slices"
)

// Requests from CLIs: get, use, stop, rm, and --max.

// ByName is owner's lease called name, deleting ones aside: at most one (I7).
func ByName(s *State, owner OwnerURI, name string) *Lease {
	for _, l := range sortedLeases(s) {
		if l.Owner == owner && l.Name == name && !isDeleting(l) { // guard:I7
			return l
		}
	}
	return nil
}

// claimant is the id of what holds a port.
func claimant(c Claim) string {
	switch c := c.(type) {
	case ClaimedByLease:
		return string(c.ID)
	case ClaimedByCall:
		return string(c.ID)
	}
	return ""
}

func isDeleting(l *Lease) bool { return IsDeleting(l.State) }

// deleteStuck: l's delete, of a step or of its folder, failed and waits
// for a retry.
func deleteStuck(l *Lease) bool {
	switch st := l.State.(type) {
	case Deleting:
		return st.Stuck != nil
	case Removing:
		return st.Stuck != nil
	case Starting, Checking, Ready, Degraded, Failed, Shedding, SheddingAdded, Shed:
	}
	return false
}

// create makes a lease in Starting, or refuses with a reply.
func (r *red) create(req ReqID, owner OwnerURI, name, ident string, plan FrozenPlan, asked map[string]string, key Key) *Lease {
	s := r.s
	for _, f := range slices.Sorted(maps.Keys(asked)) { // the kind's exact fields
		if v := asked[f]; plan.Resolved[f] != v { // guard:I9
			r.refuse(req, "", ClassMismatch, "%s=%s asked, %q resolved", f, v, plan.Resolved[f])
			return nil
		}
	}
	id := newLeaseID(name, key)
	if _, taken := s.Leases[id]; taken {
		r.refuse(req, "", ClassRefused, "key %s is taken; rerun", key)
		return nil
	}
	for _, st := range plan.Steps {
		if p, ok := st.(Port); ok && p.Fixed != 0 {
			if c, taken := s.Ports[p.Fixed]; taken { // guard:I7
				r.refuse(req, "", ClassRefused, "port %d is claimed by %s", p.Fixed, claimant(c))
				return nil
			}
		}
	}
	l := &Lease{
		ID: id, Name: name, Owner: owner, Ident: ident, Key: key,
		Holds: map[Holder]struct{}{}, Plan: plan, Runs: make([]StepRun, len(plan.Steps)),
		Added: map[string]Added{}, State: Starting{}, LastUse: s.now,
	}
	for i, st := range plan.Steps {
		l.Runs[i] = NotYet{}
		if p, ok := st.(Port); ok && p.Fixed != 0 {
			s.Ports[p.Fixed] = ClaimedByLease{id}
			l.Runs[i] = PortClaimed{Port: p.Fixed}
		}
	}
	s.Leases[id] = l
	r.trig = true
	r.touch(l)
	r.next(l)
	return l
}

// heard: a request from an owner proves it active now, so an Ended read of
// it is stale; it is unknown (Active) until the batch this request triggers.
// Batches up to the one in flight were sent before it, so their Ended reads
// of it are stale too.
func (r *red) heard(o OwnerURI) {
	if o.IsZero() {
		return
	}
	if a, ok := r.s.Answers[o]; ok && a.Known && a.Phase == Ended {
		delete(r.s.Answers, o)
	}
	r.s.heard[o] = r.s.Batch
}

func (r *red) get(in Get) {
	s := r.s
	r.heard(in.Caller)
	if in.Call != "" && s.Calls[in.Call] == nil {
		r.refuse(in.Req, "", ClassRefused, "call %s is not open", in.Call)
		return
	}
	if in.Owner != in.Caller && !in.Caller.IsZero() && phaseOf(s, in.Owner) == Ended {
		r.refuseWith(in.Req, &Refusal{Class: ClassRefused, Cause: fmt.Sprintf("--for %s, which has ended", in.Owner), Next: "lease get without --for"})
		return
	}
	l := ByName(r.s, in.Owner, in.Name)
	if l == nil {
		if l = r.create(in.Req, in.Owner, in.Name, in.Ident, in.Plan, in.Asked, in.Key); l == nil {
			return
		}
	} else if l.Ident != in.Ident {
		r.refuse(in.Req, l.ID, ClassConflict, "%s was made with %q", l.ID, l.Ident)
		return
	}
	// A get holds the lease only for its call; past it, the owner alone
	// keeps it, so the owner --for named can stop and remove it (§4).
	if in.Call != "" {
		r.holdByCall(l, in.Call)
	}
	r.use(l, GetWait{Req: in.Req}, in.Inputs, in.Caller, in.Call)
}

func (r *red) useByID(in Use) {
	s := r.s
	r.heard(in.Caller)
	l := s.Leases[in.ID]
	if l == nil {
		r.refuse(in.Req, in.ID, ClassGone, "%s does not exist", in.ID)
		return
	}
	if in.Call != "" && s.Calls[in.Call] == nil {
		r.refuse(in.Req, in.ID, ClassRefused, "call %s is not open", in.Call)
		return
	}
	if isDeleting(l) { // guard:I6
		r.refuse(in.Req, l.ID, ClassGone, "%s is being deleted", l.ID)
		return
	}
	if !in.Caller.IsZero() && in.Caller != l.Owner {
		r.hold(l, HeldByOwner{in.Caller})
	}
	if in.Call != "" {
		r.holdByCall(l, in.Call)
	}
	r.use(l, GetWait{Req: in.Req}, in.Inputs, in.Caller, in.Call)
}

func (r *red) hold(l *Lease, h Holder) {
	if _, ok := l.Holds[h]; !ok {
		l.Holds[h] = struct{}{}
		r.bump(l)
	}
}

// held: something other than its owner still wants l. A hold by an owner
// read Ended, or by a call or lease that is gone, holds nothing.
func held(s *State, l *Lease) bool {
	for h := range l.Holds {
		if gradeOfHolder(s, h) > GradeDelete {
			return true
		}
	}
	return false
}

func (r *red) unhold(l *Lease, h Holder) {
	if _, ok := l.Holds[h]; ok {
		delete(l.Holds, h)
		r.bump(l)
	}
}

func (r *red) holdByCall(l *Lease, c CallID) {
	r.hold(l, HeldByCall{c})
	call := r.s.Calls[c]
	if !slices.Contains(call.Uses, l.ID) {
		call.Uses = append(call.Uses, l.ID)
		r.calls = append(r.calls, JournalCall{Call: call.Clone()})
	}
}

// use is every use of a lease: a get, a run, an exec, a dependent starting.
// It bumps the epoch, so a queued teardown effect is dropped (I4). w waits
// on the lease; a dependent's use passes nil.
func (r *red) use(l *Lease, w Waiter, inputs map[string]Hash, caller OwnerURI, call CallID) {
	l.LastUse = r.s.now
	r.bump(l)
	j := -1
	if _, ready := l.State.(Ready); ready {
		j = r.changedJob(l, inputs)
	}
	rerun := j >= 0
	warn := ""
	if rerun && r.othersUsing(l, caller, call) { // guard:I4
		warn = fmt.Sprintf("%s job %s inputs changed; rerun when free (held by another user)", l.ID, l.Plan.Steps[j].StepName())
		rerun = false
	}
	if g, ok := w.(GetWait); ok {
		g.Warn = warn
		if rd, ready := l.State.(Ready); ready && !rerun {
			g.ReadyAt = rd.At
		}
		w = g
	}
	if w != nil {
		r.s.Waits[l.ID] = append(r.s.Waits[l.ID], w)
	}
	switch st := l.State.(type) {
	case Starting, Checking:
	case Ready:
		if rerun {
			r.rerun(l, j)
			return
		}
		r.check(l)
	case Shedding:
		st.Resume = true
		r.set(l, st)
	case SheddingAdded:
		st.Resume = true
		r.set(l, st)
	case Failed:
		if running(l) {
			return // the cleanup's stops finish first; the waiter starts it then
		}
		r.next(l)
	default: // Degraded, Shed: resume, same folder and claims
		r.next(l)
	}
}

func (r *red) changedJob(l *Lease, inputs map[string]Hash) int {
	for i, st := range l.Plan.Steps {
		j, ok := st.(Job)
		if !ok || len(j.Inputs) == 0 {
			continue
		}
		done, ok := l.Runs[i].(JobDone)
		if h, given := inputs[j.Name]; ok && given && h != done.InputsHash {
			return i
		}
	}
	return -1
}

// othersUsing: a live call or holder other than the requester uses l.
func (r *red) othersUsing(l *Lease, caller OwnerURI, call CallID) bool {
	for h := range l.Holds {
		switch h := h.(type) {
		case HeldByCall:
			if h.ID != call && r.s.Calls[h.ID] != nil {
				return true
			}
		case HeldByOwner:
			if h.URI != caller && gradeOfHolder(r.s, h) == GradeRun {
				return true
			}
		case HeldByLease:
			if gradeOfHolder(r.s, h) == GradeRun {
				return true
			}
		}
	}
	return !caller.IsZero() && caller != l.Owner && phaseOf(r.s, l.Owner) == Active
}

// rerun reruns job j, whose inputs changed, as a restart (a launcher's hook
// or convergence included). When its result is new, started restarts every
// later step (§2.2). Nothing is marked down here, so a rerun dropped as stale
// leaves the lease as it was.
func (r *red) rerun(l *Lease, j int) {
	r.set(l, Starting{Next: j})
	r.startStep(l, j, true)
}

func (r *red) stop(in Stop) {
	if l := r.ownerEnds(in.Req, in.ID, in.Caller); l != nil {
		r.shed(l)
		r.reply(Reply{Req: in.Req, Lease: l.ID})
	}
}

func (r *red) rm(in Rm) {
	if l := r.s.Leases[in.ID]; l != nil && in.Caller == l.Owner {
		if deleteStuck(l) {
			r.reissue(l) // the owner retries the delete that failed
			r.reply(Reply{Req: in.Req, Lease: l.ID})
			return
		}
	}
	if l := r.ownerEnds(in.Req, in.ID, in.Caller); l != nil {
		r.commitDelete(l)
		r.reply(Reply{Req: in.Req, Lease: l.ID})
	}
}

// ownerEnds is the lease a stop or an rm may end: one not being deleted,
// asked by its owner, that nothing holds. Otherwise it refuses and is nil.
func (r *red) ownerEnds(req ReqID, id LeaseID, caller OwnerURI) *Lease {
	l := r.s.Leases[id]
	if l == nil || isDeleting(l) {
		r.refuse(req, id, ClassGone, "%s", id)
		return nil
	}
	if caller != l.Owner {
		r.refuse(req, l.ID, ClassRefused, "%s is owned by %s", l.ID, l.Owner)
		return nil
	}
	if held(r.s, l) { // guard:I4
		r.refuse(req, l.ID, ClassRefused, "%s is held", l.ID)
		return nil
	}
	return l
}

func (r *red) expire(req ReqID) {
	s := r.s
	for _, id := range sortedWaitIDs(s) {
		ws := s.Waits[id]
		for i, w := range ws {
			if reqOf(w) == req { // guard:I12
				s.Waits[id] = slices.Delete(ws, i, i+1)
				r.refuse(req, id, ClassWaiting, "%s", kindOf(s.Leases[id].State))
				return
			}
		}
	}
	for c, q := range s.CallWaits {
		if q == req {
			call := s.Calls[c]
			rf := r.lightWaiting(call) // read while the call still waits, so it is not counted as running
			if w, quiet := call.Admission.(QuietWaiting); quiet {
				rf = r.quietWaiting(call, w)
			} else if !slotHeld(call) && call.Exec == "" && r.lightAdmitted(call, r.held(), r.window(), r.drain()) {
				rf = r.slotWaiting(call) // nothing else holds it back
			}
			delete(s.CallWaits, c)
			r.refuseWith(req, rf)
			return
		}
	}
}

// reqOf is the request a waiter answers; an exec's is its call's.
func reqOf(w Waiter) ReqID {
	switch w := w.(type) {
	case GetWait:
		return w.Req
	case SpawnWait:
		return w.Req
	case ReleaseWait:
		return w.Req
	case ExecWait:
	}
	return 0
}

func sortedWaitIDs(s *State) []LeaseID {
	ids := make([]LeaseID, 0, len(s.Waits))
	for id := range s.Waits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
