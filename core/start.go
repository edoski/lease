package core

import (
	"fmt"
	"maps"
	"slices"
)

// Starting: steps up in order, needs, the listener check (I8), failure.

// up reports whether step i of l is up.
func (r *red) up(l *Lease, i int) bool {
	switch run := l.Runs[i].(type) {
	case DirMade, PortClaimed, ProcUp, Cloned:
		return true
	case JobDone:
		return run.Live
	case ObjectUp:
		return run.Running
	case NeedHeld:
		c := r.s.Leases[run.ID]
		if c == nil {
			return false
		}
		_, ready := c.State.(Ready)
		return ready
	case NotYet, ProcDown, Lost:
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
			p, ok := r.claim(ClaimedByLease{l.ID})
			if !ok {
				r.fail(l, i, Cause{Kind: KindForeign, Line: "no free port in the band"}, nil)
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
	r.set(l, Checking{})
	r.check(l)
}

// claim takes the lowest free port of the band.
func (r *red) claim(c Claim) (uint16, bool) {
	for p := BandLow; p <= BandHigh; p++ {
		if _, taken := r.s.Ports[p]; taken { // guard:I7
			continue
		}
		if r.s.busy[p] {
			continue
		}
		r.s.Ports[p] = c
		return p, true
	}
	return 0, false
}

// startStep issues step i's start; a restart when the step ran before.
func (r *red) startStep(l *Lease, i int, rerun bool) {
	step, err := expandStep(r.s, l, l.Plan.Steps[i])
	if err != nil {
		r.fail(l, i, Cause{Kind: KindJob, Line: err.Error()}, nil)
		return
	}
	_, notYet := l.Runs[i].(NotYet)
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
		Cwd: cwdOf(l, step), Checkout: l.Plan.Source.Checkout, ReadyPort: readyPort(l, step),
		Within: withinOf(step), Restart: restart, Hook: hook, Rerun: rerun,
	})
}

func withinOf(st Step) Seconds {
	switch st := st.(type) {
	case Proc:
		return st.ReadyWithin
	case Job:
		return st.ReadyWithin
	case Template:
		return st.ReadyWithin
	case Object:
		if st.ReadyWithin > 0 {
			return st.ReadyWithin
		}
	default:
	}
	return 60
}

func (r *red) need(l *Lease, i int, n Need) {
	if held, ok := l.Runs[i].(NeedHeld); ok {
		if c := r.s.Leases[held.ID]; c != nil && !isDeleting(c) {
			r.use(c, nil, nil, OwnerURI{}, "")
			return
		}
		l.Runs[i] = NotYet{}
	}
	r.emit(l, lowerOf(l, n, ForStep{i}))
}

// lowerOf asks for need n's plan, for a step or a client, frozen from the
// needing lease's source with its PATH and login.
func lowerOf(l *Lease, n Need, f NeedFor) Lower {
	return Lower{ID: l.ID, For: f, Need: n, Owner: l.Owner, Name: l.Name + "." + n.Name,
		Source: l.Plan.Source, PATH: l.Plan.PATH, Login: l.Plan.Login}
}

func (r *red) lowered(l *Lease, in Lowered) {
	var i int
	switch f := in.For.(type) {
	case ForAdded:
		r.addedLowered(l, f, in)
		return
	case ForStep:
		i = f.Index
	}
	switch st := l.State.(type) {
	case Starting:
		if st.Next != i {
			return
		}
	case Shedding:
		if st.Next == i {
			r.afterInFlight(l, st.Resume)
		}
		return
	default:
		return
	}
	if in.Err != nil {
		c := Cause{Kind: KindNeed, Line: in.Err.Cause}
		switch in.Err.Class {
		case ClassMismatch:
			c.Kind = KindMismatch
		case ClassUnsatisfiable:
			c.Kind = KindUnsatisfiable
		case ClassStartFailed:
		default:
			c.Line = string(in.Err.Class) + ": " + in.Err.Cause
		}
		rf := stepRefusal(l.ID, l.Plan.Steps[i].StepName(), c)
		rf.Next = in.Err.Next
		r.failWith(l, i, c, nil, rf)
		return
	}
	name := l.Name + "." + l.Plan.Steps[i].StepName()
	c := ByName(r.s, l.Owner, name)
	if c == nil {
		if c = r.create(0, l.Owner, name, in.Ident, in.Plan, in.Asked, in.Key); c == nil {
			r.fail(l, i, Cause{Kind: KindNeed, Line: "refused: " + name}, nil)
			return
		}
	} else if c.Ident != in.Ident {
		r.fail(l, i, Cause{Kind: KindNeed, Line: fmt.Sprintf("conflict: %s was made with %q", c.ID, c.Ident)}, nil)
		return
	}
	l.Runs[i] = NeedHeld{ID: c.ID}
	r.hold(c, HeldByLease{l.ID})
	if r.up(l, i) {
		r.next(l)
		return
	}
	r.use(c, nil, nil, OwnerURI{}, "")
}

func (r *red) started(l *Lease, in Started) {
	if in.Index < 0 || in.Index >= len(l.Runs) {
		return
	}
	run := in.Run
	if done, ok := run.(JobDone); ok {
		done.Live = true
		if old, ok := l.Runs[in.Index].(JobDone); ok && old.InputsHash != done.InputsHash {
			r.restartAfter(l, in.Index) // a rerun's new result: every later step restarts
		}
		run = done
	}
	l.Runs[in.Index] = run
	r.touch(l)
	switch st := l.State.(type) {
	case Starting:
		if st.Next == in.Index {
			r.next(l)
		}
	case Shedding:
		if st.Next == in.Index {
			r.afterInFlight(l, st.Resume)
		}
	default:
	}
}

// restartAfter marks every step after j down, keeping what a restart needs:
// handles to stop, a launcher's run for its hook or convergence.
func (r *red) restartAfter(l *Lease, j int) {
	for k := j + 1; k < len(l.Runs); k++ {
		switch run := l.Runs[k].(type) {
		case ProcUp:
			l.Runs[k] = ProcDown{Last: run.H, SysV: run.SysV}
		case JobDone:
			run.Live = false
			l.Runs[k] = run
		case ObjectUp:
			run.Running = false
			l.Runs[k] = run
		case NotYet, DirMade, PortClaimed, ProcDown, NeedHeld, Cloned, Lost:
		}
	}
}

// afterInFlight: what was in flight as the shed began returned, or a
// shed's stop did: resume starts the lease, else the shed goes on.
func (r *red) afterInFlight(l *Lease, resume bool) {
	if resume {
		r.next(l)
		return
	}
	r.shedNext(l)
}

func (r *red) startFailed(l *Lease, in StartFailed) {
	if in.Cause.Kind == KindStopFailed { // guard:L1
		mayRun(l, in.Index) // the kill of what it left failed
	}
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
		r.shedNext(l)
	default:
	}
}

// fail enters Failed, answers the waiters and starts the cleanup.
func (r *red) fail(l *Lease, i int, c Cause, tail []string) {
	r.failWith(l, i, c, tail, stepRefusal(l.ID, l.Plan.Steps[i].StepName(), c))
}

// failWith is fail, answering the waiters with rf.
func (r *red) failWith(l *Lease, i int, c Cause, tail []string, rf *Refusal) {
	r.set(l, Failed{Step: l.Plan.Steps[i].StepName(), Cause: c, Tail: tail})
	r.answerWaits(l, rf)
	r.failDependents(l)
	r.cleanup(l)
}

// cleanup stops what still runs after a failed start: the added procs
// first, then the highest step that may run, hook first.
func (r *red) cleanup(l *Lease) {
	if len(addedRunning(l)) > 0 {
		r.stopAddedProcs(l)
		return
	}
	if j := highestUp(l); j >= 0 {
		r.stopStep(l, j)
	}
}

// highestUp is the highest step that may still run, or -1: what a shed or
// a failed start's cleanup stops once no added proc runs.
func highestUp(l *Lease) int {
	for j := len(l.Runs) - 1; j >= 0; j-- {
		if needsStop(l, j) {
			return j
		}
	}
	return -1
}

// running: something of l may still run, an added proc or a step.
func running(l *Lease) bool { return len(addedRunning(l)) > 0 || highestUp(l) >= 0 }

// answerWaits answers every request waiting on l with rf.
func (r *red) answerWaits(l *Lease, rf *Refusal) {
	ws := r.s.Waits[l.ID]
	delete(r.s.Waits, l.ID)
	for _, w := range ws {
		req := reqOf(w)
		if x, ok := w.(ExecWait); ok {
			req = r.s.CallWaits[x.Call]
			delete(r.s.CallWaits, x.Call)
		}
		if req != 0 {
			r.reply(Reply{Req: req, Lease: l.ID, Refusal: rf})
		}
	}
}

func (r *red) failDependents(l *Lease) {
	for _, d := range sortedLeases(r.s) {
		if st, ok := d.State.(Starting); ok {
			if h, ok := d.Runs[st.Next].(NeedHeld); ok && h.ID == l.ID {
				r.fail(d, st.Next, Cause{Kind: KindNeed, Line: fmt.Sprintf("%s failed", l.ID)}, nil)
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
	switch l.State.(type) {
	case Checking:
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
	c := Cause{Kind: KindForeign, Line: fmt.Sprintf("port %d answers from outside %s", lst.Port, l.ID)}
	next := ""
	if !lst.Found {
		c.Line = fmt.Sprintf("nothing listens on port %d", lst.Port)
		next = "rerun the same command, which restarts what stopped serving"
	}
	switch l.State.(type) {
	case Checking:
		last := len(l.Plan.Steps) - 1
		rf := stepRefusal(l.ID, l.Plan.Steps[last].StepName(), c)
		rf.Port, rf.Next = lst.Port, next
		r.failWith(l, last, c, nil, rf)
	case Ready:
		// A launcher's leaves serve what the check found broken, and no
		// exit names them.
		staleLaunchers(l)
		r.set(l, Degraded{Cause: c})
		r.answerWaits(l, &Refusal{Class: ClassForeign, Cause: c.Line, Next: next, Lease: l.ID, Port: lst.Port})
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
	return slices.ContainsFunc(NeedClosure(r.s, l), func(x *Lease) bool { return x.ID == m.ID })
}

// NeedClosure is l and every lease it needs, at any depth: through its need
// steps and through its client's needs (I8, "a lease it needs").
func NeedClosure(s *State, l *Lease) []*Lease {
	out := []*Lease{l}
	held := func(run StepRun) {
		if h, ok := run.(NeedHeld); ok {
			if c := s.Leases[h.ID]; c != nil && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	for i := 0; i < len(out); i++ {
		x := out[i]
		for _, run := range x.Runs {
			held(run)
		}
		for _, name := range slices.Sorted(maps.Keys(x.Added)) {
			held(x.Added[name].Run)
		}
	}
	return out
}

// served answers every waiter of a ready lease: gets with exports, exec
// opens by starting their command.
func (r *red) served(l *Lease) {
	ws := r.s.Waits[l.ID]
	delete(r.s.Waits, l.ID)
	exports, err := expandExports(r.s, l)
	for _, w := range ws {
		switch w := w.(type) {
		case SpawnWait, ReleaseWait:
			r.s.Waits[l.ID] = append(r.s.Waits[l.ID], w) // a client's spawn or release answers on its own
		case ExecWait:
			c := r.s.Calls[w.Call]
			if c == nil {
				continue
			}
			mark := LeaseMark{l.ID, ExecStep(c.ID)}
			x := expander{s: r.s, l: l}
			r.emit(l, StartExec{Call: c.ID, ID: l.ID, Key: l.Key, Mark: mark, Env: stepEnv(r.s, l, Proc{Name: mark.Step, Env: x.env(l.Plan.Env)})})
		case GetWait:
			if err != nil {
				r.refuse(w.Req, l.ID, ClassStartFailed, "%v", err)
				continue
			}
			rd, _ := l.State.(Ready)
			rep := Reply{Req: w.Req, Lease: l.ID, Exports: exports, Warn: objectWarns(r.s, l, 0), Reused: w.ReadyAt != 0 && w.ReadyAt == rd.At}
			if w.Warn != "" {
				rep.Warn = append([]string{w.Warn}, rep.Warn...)
			}
			r.reply(rep)
		}
	}
}

// objectWarns: what the lease's objects, and those of the leases it needs,
// warn of while they serve, such as a container reached on its own address.
func objectWarns(s *State, l *Lease, depth int) []string {
	var out []string
	for _, run := range l.Runs {
		switch run := run.(type) {
		case ObjectUp:
			if run.Running && run.Warn != "" {
				out = append(out, run.Warn)
			}
		case NeedHeld:
			if c := s.Leases[run.ID]; c != nil && depth < 8 {
				out = append(out, objectWarns(s, c, depth+1)...)
			}
		default:
		}
	}
	return out
}

// awaited: a starting lease waits on l as its need.
func (r *red) awaited(l *Lease) bool {
	for _, d := range sortedLeases(r.s) {
		if st, ok := d.State.(Starting); ok {
			if h, ok := d.Runs[st.Next].(NeedHeld); ok && h.ID == l.ID {
				return true
			}
		}
	}
	return false
}

func (r *red) readyDependents(l *Lease) {
	for _, d := range sortedLeases(r.s) {
		if st, ok := d.State.(Starting); ok {
			if h, ok := d.Runs[st.Next].(NeedHeld); ok && h.ID == l.ID {
				r.next(d)
			}
		}
	}
}

func (r *red) exited(l *Lease, in Exited) {
	for i, st := range l.Plan.Steps {
		if !runsProcesses(st) || st.StepName() != in.Step {
			continue // a dir or port may share a proc's name
		}
		switch run := l.Runs[i].(type) {
		case ProcUp:
			if run.H != in.H {
				return // an old process of this step; not the one up now
			}
			l.Runs[i] = ProcDown{Last: run.H, Exit: in.Exit, SysV: run.SysV}
		case JobDone:
			if job, _ := st.(Job); !job.Leaves || !run.Live {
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
			if r.releasing(l, in.Step) {
				r.touch(l) // the exit its release asked for, ahead of the stop's answer
				return
			}
			staleLaunchers(l) // a client spawned it; no plan step reads down
			r.degrade(l, in)
		}
	}
}

// staleLaunchers marks every launcher's run not live: what its leaves serve
// is broken, so the next use reruns the launcher, its hook or convergence
// first, and it spawns what died again, rather than resume a lease whose
// plan steps all read up and fail its check on the dead one (§2.2, P3).
func staleLaunchers(l *Lease) {
	for i, st := range l.Plan.Steps {
		if j, ok := st.(Job); ok && j.Leaves {
			if done, ok := l.Runs[i].(JobDone); ok && done.Live {
				done.Live = false
				l.Runs[i] = done
			}
		}
	}
}

// runsProcesses: a proc or job step, the only ones a process is marked with.
func runsProcesses(st Step) bool {
	switch st.(type) {
	case Proc, Job:
		return true
	case Dir, Port, Object, Need, Template:
	}
	return false
}

func (r *red) degrade(l *Lease, in Exited) {
	r.touch(l)
	if _, ok := l.State.(Ready); ok {
		kind := KindExit
		if in.Exit.OOM {
			kind = KindOOM
		}
		r.set(l, Degraded{Step: in.Step, Cause: Cause{Kind: kind, Line: fmt.Sprintf("exit %d", in.Exit.Code)}})
	}
}
