package core

import (
	"fmt"
	"slices"
	"sort"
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
		r.end(in.Call)
	case Hint:
		r.outside()
	case Expired:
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
			r.stopped(l, in.Index)
		}
	case Deleted:
		if l := s.Leases[in.ID]; l != nil {
			r.deleted(l, in.Index)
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
			r.addedStopped(l, in)
		}
	case CallStopped:
		r.calls = append(r.calls, Tombstone{Call: in.Call})
	case ExecStarted:
		if req, ok := s.CallWaits[in.Call]; ok {
			delete(s.CallWaits, in.Call)
			r.reply(Reply{Req: req, Code: OK})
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

func (r *red) refuse(req ReqID, id LeaseID, code Code, format string, a ...any) {
	if req == 0 {
		return
	}
	r.reply(Reply{Req: req, Lease: id, Code: code, Line: fmt.Sprintf(format, a...)})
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
			out = append(out, JournalLease{Lease: l.clone(), Sync: sync})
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
	default:
		return false
	}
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
	case Starting:
		return "starting"
	case Ready:
		return "ready"
	case Degraded:
		return "degraded"
	case Failed:
		return "failed"
	case Shedding:
		return "shedding"
	case Shed:
		return "shed"
	case Deleting:
		return "deleting"
	}
	return ""
}

// ---------- get, use, stop, rm ----------

// exact are the fields a kind resolves that must equal what was asked (I9).
var exact = []string{"major", "extensions", "image", "platform", "cpus", "memory", "max_connections"}

func (r *red) byName(owner OwnerURI, name string) *Lease {
	for _, l := range sortedLeases(r.s) {
		if l.Owner == owner && l.Name == name && !isDeleting(l) { // guard:I7
			return l
		}
	}
	return nil
}

func isDeleting(l *Lease) bool { _, ok := l.State.(Deleting); return ok }

// create makes a lease in Starting, or refuses with a reply.
func (r *red) create(req ReqID, owner OwnerURI, name, ident string, plan FrozenPlan, asked map[string]string, key Key) *Lease {
	s := r.s
	for _, f := range exact {
		if v, ok := asked[f]; ok && plan.Resolved[f] != v { // guard:I9
			r.refuse(req, "", Mismatch, "mismatch: %s=%s asked, %q resolved", f, v, plan.Resolved[f])
			return nil
		}
	}
	id := newLeaseID(name, key)
	if _, taken := s.Leases[id]; taken {
		r.refuse(req, "", Refused, "refused: key %s is taken; rerun", key)
		return nil
	}
	for _, st := range plan.Steps {
		if p, ok := st.(Port); ok && p.Fixed != 0 {
			if c, taken := s.Ports[p.Fixed]; taken { // guard:I7
				r.refuse(req, "", Refused, "refused: port %d is claimed by %s%s", p.Fixed, c.Lease, c.Call)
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
			s.Ports[p.Fixed] = Claim{Lease: id}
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
func (r *red) heard(o OwnerURI) {
	if a, ok := r.s.Answers[o]; ok && a.Known && a.Phase == Ended {
		delete(r.s.Answers, o)
	}
}

func (r *red) get(in Get) {
	s := r.s
	r.heard(in.Caller)
	if in.Call != "" && s.Calls[in.Call] == nil {
		r.refuse(in.Req, "", Refused, "refused: call %s is not open", in.Call)
		return
	}
	l := r.byName(in.Owner, in.Name)
	if l == nil {
		if l = r.create(in.Req, in.Owner, in.Name, in.Ident, in.Plan, in.Asked, in.Key); l == nil {
			return
		}
	} else if l.Ident != in.Ident {
		r.refuse(in.Req, l.ID, Refused, "conflict: %s was made with %q", l.ID, l.Ident)
		return
	}
	if !in.Caller.IsZero() && in.Caller != l.Owner {
		r.hold(l, HeldByOwner{in.Caller})
	}
	if in.Call != "" {
		r.holdByCall(l, in.Call)
	}
	r.use(l, Wait{Req: in.Req}, in.Inputs, in.Caller, in.Call)
}

func (r *red) useByID(in Use) {
	s := r.s
	r.heard(in.Caller)
	l := s.Leases[in.ID]
	if l == nil {
		r.refuse(in.Req, in.ID, Refused, "gone: %s does not exist", in.ID)
		return
	}
	if in.Call != "" && s.Calls[in.Call] == nil {
		r.refuse(in.Req, in.ID, Refused, "refused: call %s is not open", in.Call)
		return
	}
	if isDeleting(l) { // guard:I6
		r.refuse(in.Req, l.ID, Refused, "gone: %s is being deleted", l.ID)
		return
	}
	if !in.Caller.IsZero() && in.Caller != l.Owner {
		r.hold(l, HeldByOwner{in.Caller})
	}
	if in.Call != "" {
		r.holdByCall(l, in.Call)
	}
	r.use(l, Wait{Req: in.Req}, in.Inputs, in.Caller, in.Call)
}

func (r *red) hold(l *Lease, h Holder) {
	if _, ok := l.Holds[h]; !ok {
		l.Holds[h] = struct{}{}
		r.bump(l)
	}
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
		r.calls = append(r.calls, JournalCall{Call: call.clone()})
	}
}

// use is every use of a lease: a get, a run, an exec, a dependent starting.
// It bumps the epoch, so a queued teardown effect is dropped (I4).
func (r *red) use(l *Lease, w Wait, inputs map[string]Hash, caller OwnerURI, call CallID) {
	l.LastUse = r.s.now
	r.bump(l)
	j := -1
	if _, ready := l.State.(Ready); ready {
		j = r.changedJob(l, inputs)
	}
	rerun := j >= 0
	if rerun && r.othersUsing(l, caller, call) { // guard:I4
		w.Warn = fmt.Sprintf("%s job %s inputs changed; rerun when free (held by another user)", l.ID, l.Plan.Steps[j].StepName())
		rerun = false
	}
	if w.Req != 0 || w.Call != "" {
		r.s.Waits[l.ID] = append(r.s.Waits[l.ID], w)
	}
	switch st := l.State.(type) {
	case Starting:
	case Ready:
		if rerun {
			r.rerun(l, j)
			return
		}
		r.check(l)
	case Shedding:
		st.Resume = true
		r.set(l, st)
	case Failed:
		if highestUp(l) >= 0 {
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

// rerun restarts job j and every later step (§2.2).
func (r *red) rerun(l *Lease, j int) {
	for k := j; k < len(l.Runs); k++ {
		switch run := l.Runs[k].(type) {
		case ProcUp:
			l.Runs[k] = ProcDown{Last: run.H, SysV: run.SysV}
		case JobDone:
			l.Runs[k] = NotYet{}
		default:
		}
	}
	r.set(l, Starting{Next: j})
	r.startStep(l, j, true)
}

func (r *red) stop(in Stop) {
	l := r.s.Leases[in.ID]
	if l == nil || isDeleting(l) {
		r.refuse(in.Req, in.ID, Refused, "gone: %s", in.ID)
		return
	}
	if in.Caller != l.Owner {
		r.refuse(in.Req, l.ID, Refused, "refused: %s is owned by %s", l.ID, l.Owner)
		return
	}
	for h := range l.Holds {
		if _, other := h.(HeldByOwner); other {
			r.refuse(in.Req, l.ID, Refused, "refused: %s is held by another owner", l.ID)
			return
		}
	}
	r.shed(l)
	r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK, Line: "shedding"})
}

func (r *red) rm(in Rm) {
	l := r.s.Leases[in.ID]
	if l == nil || isDeleting(l) {
		r.refuse(in.Req, in.ID, Refused, "gone: %s", in.ID)
		return
	}
	if in.Caller != l.Owner {
		r.refuse(in.Req, l.ID, Refused, "refused: %s is owned by %s", l.ID, l.Owner)
		return
	}
	if len(l.Holds) > 0 { // guard:I4
		r.refuse(in.Req, l.ID, Refused, "refused: %s is held", l.ID)
		return
	}
	r.commitDelete(l)
	r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK, Line: "removed " + string(l.ID)})
}

func (r *red) expire(req ReqID) {
	s := r.s
	for _, id := range sortedWaitIDs(s) {
		ws := s.Waits[id]
		for i, w := range ws {
			if w.Req == req { // guard:I12
				s.Waits[id] = slices.Delete(ws, i, i+1)
				r.reply(Reply{Req: req, Lease: id, Code: StillWait, Line: "waiting: " + kindOf(s.Leases[id].State)})
				return
			}
		}
	}
	for c, q := range s.CallWaits {
		if q == req {
			delete(s.CallWaits, c)
			r.reply(Reply{Req: req, Code: StillWait, Line: "waiting: quiet"})
			return
		}
	}
}

func sortedWaitIDs(s *State) []LeaseID {
	ids := make([]LeaseID, 0, len(s.Waits))
	for id := range s.Waits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// ---------- starting ----------

// up reports whether step i of l is up.
func (r *red) up(l *Lease, i int) bool {
	switch run := l.Runs[i].(type) {
	case DirMade, PortClaimed, ProcUp:
		return true
	case JobDone:
		j := l.Plan.Steps[i].(Job)
		return !j.Leaves || run.Live
	case ObjectUp:
		return run.Running
	case NeedHeld:
		c := r.s.Leases[run.ID]
		if c == nil {
			return false
		}
		_, ready := c.State.(Ready)
		return ready
	case NotYet, ProcDown:
		return false
	}
	return false
}

// next moves l to Starting{first not up} and issues that step.
func (r *red) next(l *Lease) {
	for i := range l.Plan.Steps {
		if r.up(l, i) {
			continue
		}
		r.set(l, Starting{Next: i})
		switch st := l.Plan.Steps[i].(type) {
		case Port:
			p, ok := r.claim(Claim{Lease: l.ID})
			if !ok {
				r.fail(l, i, Cause{"foreign", "no free port in the band"}, nil)
				return
			}
			l.Runs[i] = PortClaimed{Port: p}
			continue
		case Need:
			r.need(l, i, st)
			return
		default:
			r.startStep(l, i, false)
			return
		}
	}
	r.set(l, Starting{Next: len(l.Plan.Steps)})
	r.check(l)
}

// claim takes the lowest free port of the band.
func (r *red) claim(c Claim) (uint16, bool) {
	for p := BandLow; p <= BandHigh; p++ {
		if _, taken := r.s.Ports[p]; taken { // guard:I7
			continue
		}
		r.s.Ports[p] = c
		return p, true
	}
	return 0, false
}

func (r *red) startStep(l *Lease, i int, rerun bool) {
	step, err := expandStep(r.s, l, l.Plan.Steps[i])
	if err != nil {
		r.fail(l, i, Cause{"job", err.Error()}, nil)
		return
	}
	prev := l.Runs[i]
	_, notYet := prev.(NotYet)
	restart := !notYet
	hook := false
	switch st := step.(type) {
	case Proc:
		hook = restart && len(st.Stop.Argv) > 0
	case Job:
		hook = restart && st.Leaves && !st.Converges
	default:
	}
	r.emit(l, StartStep{
		ID: l.ID, Key: l.Key, Epoch: l.Epoch, Index: i, Step: step,
		Mark: LeaseMark{l.ID, step.StepName()}, Env: stepEnv(r.s, l, step),
		Within: withinOf(step), Restart: restart, Hook: hook, Rerun: rerun,
	})
}

func withinOf(st Step) Seconds {
	switch st := st.(type) {
	case Proc:
		return st.ReadyWithin
	case Job:
		return st.ReadyWithin
	default:
		return 60
	}
}

func (r *red) need(l *Lease, i int, n Need) {
	if held, ok := l.Runs[i].(NeedHeld); ok {
		if c := r.s.Leases[held.ID]; c != nil && !isDeleting(c) {
			r.use(c, Wait{}, nil, OwnerURI{}, "")
			return
		}
		l.Runs[i] = NotYet{}
	}
	r.emit(l, Lower{ID: l.ID, Index: i, Need: n, Owner: l.Owner, Name: l.Name + "." + n.Name})
}

func (r *red) lowered(l *Lease, in Lowered) {
	switch st := l.State.(type) {
	case Starting:
		if st.Next != in.Index {
			return
		}
	case Shedding:
		if st.Next == in.Index {
			r.afterInFlight(l, st)
		}
		return
	default:
		return
	}
	if in.Err != nil {
		r.fail(l, in.Index, *in.Err, nil)
		return
	}
	name := l.Name + "." + l.Plan.Steps[in.Index].StepName()
	c := r.byName(l.Owner, name)
	if c == nil {
		if c = r.create(0, l.Owner, name, in.Ident, in.Plan, in.Asked, in.Key); c == nil {
			r.fail(l, in.Index, Cause{"need", "refused: " + name}, nil)
			return
		}
	} else if c.Ident != in.Ident {
		r.fail(l, in.Index, Cause{"need", fmt.Sprintf("conflict: %s was made with %q", c.ID, c.Ident)}, nil)
		return
	}
	l.Runs[in.Index] = NeedHeld{ID: c.ID}
	r.hold(c, HeldByLease{l.ID})
	if r.up(l, in.Index) {
		r.next(l)
		return
	}
	r.use(c, Wait{}, nil, OwnerURI{}, "")
}

func (r *red) started(l *Lease, in Started) {
	if in.Index < 0 || in.Index >= len(l.Runs) {
		return
	}
	l.Runs[in.Index] = in.Run
	r.touch(l)
	switch st := l.State.(type) {
	case Starting:
		if st.Next == in.Index {
			r.next(l)
		}
	case Shedding:
		if st.Next == in.Index {
			r.afterInFlight(l, st)
		}
	default:
	}
}

// afterInFlight: step Next's start or lowering returned while shedding.
func (r *red) afterInFlight(l *Lease, st Shedding) {
	if st.Resume {
		r.next(l)
		return
	}
	r.shedNext(l, st.Next)
}

func (r *red) startFailed(l *Lease, in StartFailed) {
	switch st := l.State.(type) {
	case Starting:
		if st.Next == in.Index {
			r.fail(l, in.Index, in.Cause, in.Tail)
		}
	case Shedding:
		if st.Next != in.Index {
			return
		}
		if st.Resume {
			r.fail(l, in.Index, in.Cause, in.Tail)
			return
		}
		r.shedNext(l, in.Index-1)
	default:
	}
}

// fail enters Failed, answers the waiters and starts the cleanup.
func (r *red) fail(l *Lease, i int, c Cause, tail []string) {
	r.set(l, Failed{Step: l.Plan.Steps[i].StepName(), Cause: c, Tail: tail})
	code := StartFail
	if c.Kind == "foreign" {
		code = ForeignCode
	}
	r.answerWaits(l, code, fmt.Sprintf("%s: %s: %s %s", l.ID, c.Kind, l.Plan.Steps[i].StepName(), c.Line))
	r.failDependents(l)
	r.cleanup(l)
}

// cleanup stops the highest step still up after a failed start, hook first.
func (r *red) cleanup(l *Lease) {
	if j := highestUp(l); j >= 0 {
		r.stopStep(l, j)
	}
}

// highestUp is the highest step a failed start's cleanup still has to stop:
// one that runs. Failed has no cursor, so a stopped step must not count.
func highestUp(l *Lease) int {
	for j := len(l.Runs) - 1; j >= 0; j-- {
		switch run := l.Runs[j].(type) {
		case ProcUp:
			return j
		case JobDone:
			if run.Live {
				return j
			}
		case ObjectUp:
			if run.Running {
				return j
			}
		case DirMade:
			if d, ok := l.Plan.Steps[j].(Dir); ok && d.Class == Scratch {
				return j
			}
		case NotYet, PortClaimed, ProcDown, NeedHeld:
		}
	}
	return -1
}

func (r *red) answerWaits(l *Lease, code Code, line string) {
	ws := r.s.Waits[l.ID]
	delete(r.s.Waits, l.ID)
	for _, w := range ws {
		req := w.Req
		if w.Call != "" {
			req = r.s.CallWaits[w.Call]
			delete(r.s.CallWaits, w.Call)
		}
		if req != 0 {
			r.reply(Reply{Req: req, Lease: l.ID, Code: code, Line: line})
		}
	}
}

func (r *red) failDependents(l *Lease) {
	for _, d := range sortedLeases(r.s) {
		if st, ok := d.State.(Starting); ok && st.Next < len(d.Runs) {
			if h, ok := d.Runs[st.Next].(NeedHeld); ok && h.ID == l.ID {
				r.fail(d, st.Next, Cause{"need", fmt.Sprintf("%s failed", l.ID)}, nil)
			}
		}
	}
}

// check asks who serves every probed port and exported loopback URL (I8).
func (r *red) check(l *Lease) {
	r.emit(l, CheckListeners{ID: l.ID, Ports: checkedPorts(r.s, l)})
}

func (r *red) checked(l *Lease, in Checked) {
	for _, lst := range in.Listeners {
		if !r.mine(l, lst) { // guard:I8
			r.notMine(l, lst)
			return
		}
	}
	switch st := l.State.(type) {
	case Starting:
		if st.Next != len(l.Plan.Steps) {
			return
		}
		if k := r.firstNotUp(l); k >= 0 {
			r.next(l)
			return
		}
		r.set(l, Ready{At: in.Now, Load: in.Load})
		r.served(l)
		r.readyDependents(l)
	case Ready:
		r.served(l)
	default:
	}
}

func (r *red) firstNotUp(l *Lease) int {
	for i := range l.Runs {
		if !r.up(l, i) {
			return i
		}
	}
	return -1
}

func (r *red) notMine(l *Lease, lst Listener) {
	line := fmt.Sprintf("port %d answers from outside %s", lst.Port, l.ID)
	if !lst.Found {
		line = fmt.Sprintf("nothing listens on port %d", lst.Port)
	}
	switch st := l.State.(type) {
	case Starting:
		if st.Next == len(l.Plan.Steps) {
			r.fail(l, len(l.Plan.Steps)-1, Cause{"foreign", line}, nil)
		}
	case Ready:
		r.set(l, Degraded{Cause: Cause{"foreign", line}})
		r.answerWaits(l, ForeignCode, "foreign: "+line)
	default:
	}
}

// mine: the listener is a member of l, of a lease l needs, or an object
// carrying one of their marks (I8).
func (r *red) mine(l *Lease, lst Listener) bool {
	if !lst.Found {
		return false
	}
	m, ok := lst.Owner.(LeaseMark)
	if !ok {
		return false
	}
	return slices.Contains(r.closure(l), m.ID)
}

func (r *red) closure(l *Lease) []LeaseID {
	ids := []LeaseID{l.ID}
	for i := 0; i < len(ids); i++ {
		x := r.s.Leases[ids[i]]
		if x == nil {
			continue
		}
		for _, run := range x.Runs {
			if h, ok := run.(NeedHeld); ok && !slices.Contains(ids, h.ID) {
				ids = append(ids, h.ID)
			}
		}
	}
	return ids
}

// served answers every waiter of a ready lease: gets with exports, exec
// opens by starting their command.
func (r *red) served(l *Lease) {
	ws := r.s.Waits[l.ID]
	delete(r.s.Waits, l.ID)
	exports, err := expandExports(r.s, l)
	for _, w := range ws {
		switch {
		case w.Call != "":
			c := r.s.Calls[w.Call]
			if c == nil {
				continue
			}
			mark := LeaseMark{l.ID, "exec-" + string(c.ID)}
			r.emit(l, StartExec{Call: c.ID, ID: l.ID, Key: l.Key, Mark: mark, Env: stepEnv(r.s, l, Proc{Name: mark.Step})})
		case w.Req != 0 && err != nil:
			r.reply(Reply{Req: w.Req, Lease: l.ID, Code: StartFail, Line: err.Error()})
		case w.Req != 0:
			rep := Reply{Req: w.Req, Lease: l.ID, Code: OK, Exports: exports}
			if w.Warn != "" {
				rep.Warn = []string{w.Warn}
			}
			r.reply(rep)
		}
	}
}

func (r *red) readyDependents(l *Lease) {
	for _, d := range sortedLeases(r.s) {
		if st, ok := d.State.(Starting); ok && st.Next < len(d.Runs) {
			if h, ok := d.Runs[st.Next].(NeedHeld); ok && h.ID == l.ID {
				r.next(d)
			}
		}
	}
}

func (r *red) exited(l *Lease, in Exited) {
	for i, st := range l.Plan.Steps {
		if st.StepName() != in.Step {
			continue
		}
		switch run := l.Runs[i].(type) {
		case ProcUp:
			if run.H != in.H {
				return // an old process of this step; not the one up now
			}
			l.Runs[i] = ProcDown{Last: run.H, Exit: in.Exit, SysV: run.SysV}
		case JobDone:
			if _, isProc := st.(Proc); isProc || !run.Live {
				return
			}
			run.Live = false
			l.Runs[i] = run
		default:
			return
		}
		r.degrade(l, in)
		return
	}
	if a, ok := l.Added[in.Step]; ok {
		if run, up := a.Run.(ProcUp); up && run.H == in.H {
			l.Added[in.Step] = Added{Step: a.Step, Run: ProcDown{Last: run.H, Exit: in.Exit}}
			r.degrade(l, in)
		}
	}
}

func (r *red) degrade(l *Lease, in Exited) {
	r.touch(l)
	if _, ok := l.State.(Ready); ok {
		kind := "exit"
		if in.Exit.OOM {
			kind = "oom"
		}
		r.set(l, Degraded{Step: in.Step, Cause: Cause{kind, fmt.Sprintf("exit %d", in.Exit.Code)}})
	}
}

// ---------- shedding ----------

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

// ---------- the release rule, applied ----------

// settle applies the release rule to every lease and the quiet queue.
// A shed can lower another lease's want (a holder lease shed), so it repeats
// until nothing moves.
func (r *red) settle() {
	for moved := true; moved; {
		moved = false
		for _, l := range sortedLeases(r.s) {
			if want(r.s, l) > GradeShed {
				continue
			}
			switch l.State.(type) {
			case Starting, Ready, Degraded, Failed:
				before := kindOf(l.State)
				r.shed(l)
				moved = moved || kindOf(l.State) != before
			case Shedding, Shed, Deleting:
			}
		}
	}
	r.admit()
}
