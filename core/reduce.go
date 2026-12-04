package core

import (
	"slices"
)

// Reduce applies one input to s and returns the effects to execute, in order:
// call records, then per lease its record followed by its effects, then
// tombstones, replies and the owner batch. It is the only writer of s (I1).
func Reduce(s *State, in Input) []Effect {
	r := newRed(s)
	r.apply(in)
	r.settle()
	return r.flush()
}

type red struct {
	s       *State
	order   []LeaseID
	bucket  map[LeaseID][]Effect
	dirty   map[LeaseID]bool
	commit  map[LeaseID]bool // a delete commit: fsync the record (I1)
	removed []LeaseID
	calls   []Effect
	global  []Effect
	replies []Effect
	trig    bool
	trigOut bool
}

func newRed(s *State) *red {
	return &red{s: s, bucket: map[LeaseID][]Effect{}, dirty: map[LeaseID]bool{}, commit: map[LeaseID]bool{}}
}

func (r *red) apply(in Input) {
	s := r.s
	switch in := in.(type) {
	case Get:
		r.clock(in.Now)
		r.outside()
		r.get(in)
	case Use:
		r.clock(in.Now)
		r.outside()
		r.useByID(in)
	case Stop:
		r.outside()
		r.stop(in)
	case Rm:
		r.outside()
		r.rm(in)
	case Open:
		r.clock(in.Now)
		r.outside()
		r.open(in)
	case End:
		r.clock(in.Now)
		r.end(in.Call)
	case Tick:
		r.clock(in.Now)
	case Memory:
		r.clock(in.Now)
		r.memory(in.Reading)
	case Hint:
		r.outside()
	case Busy:
		for _, p := range in.Ports {
			s.busy[p] = true
		}
	case Expired:
		r.clock(in.Now)
		r.expire(in.Req)
	case Client:
		r.clock(in.Now)
		r.client(in)
	case Answers:
		r.answers(in)
	case Started:
		if l := s.Leases[in.ID]; l != nil {
			r.started(l, in)
		}
	case StartFailed:
		if l := s.Leases[in.ID]; l != nil {
			r.startFailed(l, in)
		}
	case Stopped:
		if l := s.Leases[in.ID]; l != nil {
			if in.Err != nil { // guard:L1
				r.stopFailed(l, in.Index, *in.Err)
				break
			}
			r.stopped(l, in.Index)
		}
	case Deleted:
		if l := s.Leases[in.ID]; l != nil {
			if in.Err != nil { // guard:L1
				r.deleteFailed(l, in.Index, *in.Err)
				break
			}
			r.deleted(l, in.Index)
		}
	case Removed:
		if l := s.Leases[in.ID]; l != nil {
			if in.Err != nil { // guard:L1
				r.removeFailed(l, *in.Err)
				break
			}
			r.leaseRemoved(l)
		}
	case Dropped:
		r.dropped(in.Effect)
	case Lowered:
		if l := s.Leases[in.ID]; l != nil {
			r.lowered(l, in)
		}
	case Exited:
		if l := s.Leases[in.ID]; l != nil {
			r.exited(l, in)
		}
	case Checked:
		r.clock(in.Now)
		if l := s.Leases[in.ID]; l != nil {
			r.checked(l, in)
		}
	case AddedUp:
		if l := s.Leases[in.ID]; l != nil {
			r.addedUp(l, in)
		}
	case AddedFailed:
		if l := s.Leases[in.ID]; l != nil {
			r.addedFailed(l, in)
		}
	case AddedStopped:
		if l := s.Leases[in.ID]; l != nil {
			if in.Err != nil { // guard:L1
				r.addedStopFailed(l, in.Name, *in.Err)
				break
			}
			r.addedStopped(l, in)
		}
	case CallStopped:
		rec, ok := s.ending[in.Call]
		if !ok {
			rec = Call{ID: in.Call, Admission: Light{}}
		}
		if in.Err != nil { // guard:L1
			rec.Stuck = in.Err // the record stays, so an outside event or the next start stops it again
			s.ending[in.Call] = rec
			r.calls = append(r.calls, JournalCall{Call: rec})
			break
		}
		delete(s.ending, in.Call)
		r.calls = append(r.calls, Tombstone{Call: in.Call})
	case ExecStarted:
		if req, ok := s.CallWaits[in.Call]; ok {
			delete(s.CallWaits, in.Call)
			r.reply(Reply{Req: req})
		}
	}
}

func (r *red) clock(now Instant) {
	if now > r.s.now {
		r.s.now = now
	}
}

// ---------- bookkeeping ----------

func (r *red) touch(l *Lease) {
	if !r.dirty[l.ID] {
		r.dirty[l.ID] = true
		if _, ok := r.bucket[l.ID]; !ok {
			r.order = append(r.order, l.ID)
			r.bucket[l.ID] = nil
		}
	}
}

func (r *red) emit(l *Lease, e Effect) {
	r.touch(l)
	r.bucket[l.ID] = append(r.bucket[l.ID], e)
}

// set changes a lease's state; a change of kind triggers an owner batch.
func (r *red) set(l *Lease, st LeaseState) {
	if kindOf(l.State) != kindOf(st) {
		r.trig = true
	}
	l.State = st
	r.touch(l)
}

func (r *red) bump(l *Lease) {
	l.Epoch++
	r.touch(l)
}

func (r *red) outside() { r.trig, r.trigOut = true, true }

func (r *red) reply(rep Reply) { r.replies = append(r.replies, rep) }

// refuse answers req with a refusal of class c about lease id, if anyone
// asked.
func (r *red) refuse(req ReqID, id LeaseID, c Class, format string, a ...any) {
	rf := Refuse(c, format, a...)
	rf.Lease = id
	r.refuseWith(req, rf)
}

// refuseWith answers req with rf, about its lease, if anyone asked.
func (r *red) refuseWith(req ReqID, rf *Refusal) {
	if req == 0 {
		return
	}
	r.reply(Reply{Req: req, Lease: rf.Lease, Refusal: rf})
}

func (r *red) flush() []Effect {
	out := slices.Clone(r.calls)
	for _, id := range r.order {
		effs := r.bucket[id]
		if l := r.s.Leases[id]; l != nil && r.dirty[id] {
			sync := r.commit[id]
			for _, e := range effs {
				if destructive(e) { // guard:I1
					sync = true
				}
			}
			out = append(out, JournalLease{Lease: l.Clone(), Sync: sync})
		}
		out = append(out, effs...)
	}
	for _, id := range r.removed {
		out = append(out, Tombstone{Lease: id})
	}
	out = append(out, r.global...)
	out = append(out, r.replies...)
	if (r.trig || r.s.again) && !r.s.asking {
		if a, ok := r.ask(r.trigOut || r.s.againOut); ok {
			out = append(out, a)
		}
	} else if r.trig {
		r.s.again = true
		r.s.againOut = r.s.againOut || r.trigOut
	}
	return out
}

// destructive: an effect that destroys something or makes a new driver
// object, which the record must precede on disk (I1).
func destructive(e Effect) bool {
	switch e := e.(type) {
	case StopStep, DeleteStep, RemoveLease, StopAdded:
		return true
	case StartStep:
		_, obj := e.Step.(Object)
		return e.Restart || e.Hook || e.Rerun || obj
	case JournalLease, JournalCall, Tombstone, AskOwners, Lower, CheckListeners, StartAdded, StartExec, StopCall, Reply:
		return false
	}
	return false
}

func sortedLeases(s *State) []*Lease {
	ids := make([]LeaseID, 0, len(s.Leases))
	for id := range s.Leases {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ls := make([]*Lease, len(ids))
	for i, id := range ids {
		ls[i] = s.Leases[id]
	}
	return ls
}

func kindOf(st LeaseState) string {
	switch st.(type) {
	case Starting, Checking:
		return "starting"
	case Ready:
		return "ready"
	case Degraded:
		return "degraded"
	case Failed:
		return "failed"
	case Shedding, SheddingAdded:
		return "shedding"
	case Shed:
		return "shed"
	case Deleting, Removing:
		return "deleting"
	}
	return ""
}

// ---------- the release rule, applied ----------

// settle applies the release rule to every lease, then admission.
// A shed can lower another lease's want (a holder lease shed), so it repeats
// until nothing moves.
func (r *red) settle() {
	for moved := true; moved; {
		moved = false
		for _, l := range sortedLeases(r.s) {
			if want(r.s, l) > GradeShed {
				continue
			}
			switch st := l.State.(type) {
			case Starting, Checking, Ready, Degraded, Failed:
				if d, ok := st.(Degraded); ok && d.Cause.Kind == KindStopFailed {
					continue // retried by retryStuck, never here: each failure would issue the next stop at once
				}
				before := kindOf(l.State)
				r.shed(l)
				moved = moved || kindOf(l.State) != before
			case Shedding, SheddingAdded, Shed, Deleting, Removing:
			}
		}
	}
	r.admit()
}
