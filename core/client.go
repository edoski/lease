package core

import (
	"fmt"
	"slices"
	"strings"
)

// client serves lease-client/1. The caller acts only on the lease it is a
// member of, as the platform resolved from its peer credentials (§5.4).
func (r *red) client(in Client) {
	m, member := in.Peer.(LeaseMark)
	if !in.PeerOK || !member {
		r.refuse(in.Req, "", ClassRefused, "not a member")
		return
	}
	l := r.s.Leases[m.ID]
	if l == nil || isDeleting(l) {
		r.refuse(in.Req, m.ID, ClassGone, "%s", m.ID)
		return
	}
	if _, release := in.Method.(ClientRelease); !release && !live(l) {
		r.refuse(in.Req, l.ID, ClassWaiting, "%s is %s; rerun after its next start", l.ID, kindOf(l.State))
		return
	}
	switch c := in.Method.(type) {
	case ClientPort:
		if err := r.addable(l, c.Name); err != nil {
			r.refuse(in.Req, l.ID, ClassRefused, "%v", err)
			return
		}
		if a, ok := l.Added[c.Name]; ok {
			if p, ok := a.Run.(PortClaimed); ok {
				r.reply(Reply{Req: in.Req, Lease: l.ID, Ports: []uint16{p.Port}})
				return
			}
			r.refuseWith(in.Req, &Refusal{Class: ClassConflict, Cause: c.Name + " is not a port", Next: anotherName, Lease: l.ID})
			return
		}
		p, ok := r.claim(ClaimedByLease{l.ID})
		if !ok {
			r.refuse(in.Req, l.ID, ClassRefused, "no free port in the band")
			return
		}
		l.Added[c.Name] = Added{Step: Port{Name: c.Name}, Run: PortClaimed{Port: p}}
		r.touch(l)
		r.reply(Reply{Req: in.Req, Lease: l.ID, Ports: []uint16{p}})
	case ClientSpawn:
		if !strings.HasPrefix(string(c.Proc.Exe), "/") { // guard:I10
			r.refuse(in.Req, l.ID, ClassRefused, "argv[0] %q is not absolute", c.Proc.Exe)
			return
		}
		if err := r.spawnable(l, &c.Proc); err != nil {
			r.refuse(in.Req, l.ID, ClassRefused, "%v", err)
			return
		}
		name := c.Proc.Name
		if a, ok := l.Added[name]; ok {
			if _, proc := a.Step.(Proc); !proc {
				r.refuseWith(in.Req, &Refusal{Class: ClassConflict, Cause: name + " is not a proc", Next: anotherName, Lease: l.ID})
				return
			}
			if _, up := a.Run.(ProcUp); up {
				r.reply(Reply{Req: in.Req, Lease: l.ID})
				return
			}
		}
		l.Added[name] = Added{Step: c.Proc, Run: NotYet{}}
		r.s.Waits[l.ID] = append(r.s.Waits[l.ID], SpawnWait{Req: in.Req, Name: name})
		r.emit(l, StartAdded{ID: l.ID, Key: l.Key, Name: name, Proc: c.Proc, Mark: LeaseMark{l.ID, name}, Env: stepEnv(r.s, l, c.Proc), ReadyPort: readyPort(l, c.Proc), Epoch: l.Epoch})
	case ClientNeed:
		r.clientNeed(l, in.Req, c.Need)
	case ClientRelease:
		a, ok := l.Added[c.Name]
		if !ok {
			r.reply(Reply{Req: in.Req, Lease: l.ID})
			return
		}
		switch run := a.Run.(type) {
		case PortClaimed:
			delete(r.s.Ports, run.Port)
			delete(l.Added, c.Name)
			r.touch(l)
			r.reply(Reply{Req: in.Req, Lease: l.ID})
		case ProcUp, ProcDown, Lost:
			if down, ok := run.(ProcDown); ok && down.Exit.ByLease {
				delete(l.Added, c.Name) // stopped, nothing left
				r.touch(l)
				r.reply(Reply{Req: in.Req, Lease: l.ID})
				return
			}
			// up, or down with what it left, or a stop that failed, still running
			r.s.Waits[l.ID] = append(r.s.Waits[l.ID], ReleaseWait{Req: in.Req, Name: c.Name})
			r.emit(l, stopAdded(r.s, l, c.Name, a, true))
		case NeedHeld:
			delete(l.Added, c.Name)
			r.touch(l)
			r.dropNeed(l, run.ID)
			r.reply(Reply{Req: in.Req, Lease: l.ID})
		default:
			delete(l.Added, c.Name)
			r.touch(l)
			r.reply(Reply{Req: in.Req, Lease: l.ID})
		}
	}
}

// live: a lease a client may add to; a shedding or shed one is not.
func live(l *Lease) bool {
	switch l.State.(type) {
	case Starting, Checking, Ready, Degraded:
		return true
	case Failed, Shedding, SheddingAdded, Shed, Deleting, Removing:
	}
	return false
}

// addable: a name a client may add under, its own mark, apart from every
// step's and every exec's (I2, I14).
func (r *red) addable(l *Lease, name string) error {
	if !validName(name) || strings.HasPrefix(name, execPrefix) {
		return fmt.Errorf("bad name %q", name)
	}
	for _, st := range l.Plan.Steps {
		if st.StepName() == name {
			return fmt.Errorf("%s is a step of %s", name, l.ID)
		}
	}
	return nil
}

// spawnable checks a client's proc as freezing checks a recipe's: bounds
// (I16) and absolute programs (I10).
func (r *red) spawnable(l *Lease, p *Proc) error {
	if err := r.addable(l, p.Name); err != nil {
		return err
	}
	if p.ReadyWithin == 0 {
		p.ReadyWithin = DefaultReadyWithin
	}
	if p.ReadyWithin > MaxReadyWithin {
		return fmt.Errorf("ready_within %d is over %d", p.ReadyWithin, MaxReadyWithin)
	}
	if len(p.Stop.Argv) > 0 {
		if !strings.HasPrefix(p.Stop.Argv[0].String(), "/") {
			return fmt.Errorf("stop %q is not absolute", p.Stop.Argv[0])
		}
		if p.Stop.Within == 0 {
			p.Stop.Within = MaxStopWithin
		}
		if p.Stop.Within > MaxStopWithin {
			return fmt.Errorf("stop_within %d is over %d", p.Stop.Within, MaxStopWithin)
		}
	}
	sig, err := ParseSignal(string(p.StopSignal))
	if err != nil {
		return err
	}
	p.StopSignal = sig
	return nil
}

func (r *red) addedUp(l *Lease, in AddedUp) {
	a, ok := l.Added[in.Name]
	if !ok {
		return
	}
	l.Added[in.Name] = Added{Step: a.Step, Run: in.Run}
	r.touch(l)
	r.answerAdded(l, in.Name, nil)
	if !live(l) { // a shed or a failed start's cleanup began while it started
		r.stopOneAdded(l, in.Name)
	}
}

func (r *red) addedFailed(l *Lease, in AddedFailed) {
	if a, ok := l.Added[in.Name]; ok {
		var run StepRun = NotYet{}
		if in.Cause.Kind == KindStopFailed { // guard:L1
			run = Lost{} // the kill of what it left failed: a shed or a release stops it
		}
		l.Added[in.Name] = Added{Step: a.Step, Run: run}
		r.touch(l)
	}
	r.answerAdded(l, in.Name, Refuse(ClassStartFailed, "%s: %s", in.Cause.Kind, in.Cause.Line))
}

// addedStopped: a release removes the name; a shed keeps it, down, so the
// launcher's rerun spawns it again.
func (r *red) addedStopped(l *Lease, in AddedStopped) {
	a, ok := l.Added[in.Name]
	if !ok {
		return
	}
	if r.releasing(l, in.Name) {
		delete(l.Added, in.Name)
	} else {
		down := ProcDown{Exit: ExitInfo{ByLease: true}}
		switch run := a.Run.(type) {
		case ProcUp:
			down.Last = run.H
		case ProcDown:
			down.Last = run.Last
		default:
		}
		l.Added[in.Name] = Added{Step: a.Step, Run: down}
	}
	r.touch(l)
	r.answerAdded(l, in.Name, nil)
	if len(addedRunning(l)) > 0 {
		return // the walk goes on once every added proc is stopped
	}
	switch st := l.State.(type) {
	case SheddingAdded:
		r.afterInFlight(l, st.Resume)
	case Failed:
		r.cleanupNext(l)
	default:
	}
}

// addedStopFailed: an added proc's stop left it running. It reads as one
// that may run. A release is refused and the name stays; a shed or a failed
// start's cleanup stops walking, as at a step's failed stop.
func (r *red) addedStopFailed(l *Lease, name string, c Cause) {
	a, ok := l.Added[name]
	if !ok {
		return
	}
	if run, up := a.Run.(ProcUp); up {
		l.Added[name] = Added{Step: a.Step, Run: ProcDown{Last: run.H}}
	}
	r.touch(l)
	if r.releasing(l, name) {
		r.answerAdded(l, name, Refuse(ClassRefused, "%s: %s %s", KindStopFailed, name, c.Line))
		return
	}
	switch l.State.(type) {
	case SheddingAdded, Failed:
	default:
		return
	}
	r.stopFailedLease(l, name, c)
}

// releasing: a client's release of the added proc waits on its stop.
func (r *red) releasing(l *Lease, name string) bool {
	return slices.ContainsFunc(r.s.Waits[l.ID], func(w Waiter) bool { rw, ok := w.(ReleaseWait); return ok && rw.Name == name })
}

// answerAdded answers the client requests waiting on the added name: with
// rf, or nil for done.
func (r *red) answerAdded(l *Lease, name string, rf *Refusal) {
	if rf != nil {
		rf.Lease = l.ID
	}
	ws := r.s.Waits[l.ID][:0]
	for _, w := range r.s.Waits[l.ID] {
		if addedName(w) == name {
			r.reply(Reply{Req: reqOf(w), Lease: l.ID, Refusal: rf})
			continue
		}
		ws = append(ws, w)
	}
	r.s.Waits[l.ID] = ws
}

// addedName is the added proc a client's spawn or release waits on; "" for
// any other waiter.
func addedName(w Waiter) string {
	switch w := w.(type) {
	case SpawnWait:
		return w.Name
	case ReleaseWait:
		return w.Name
	case GetWait, ExecWait:
	}
	return ""
}

// clientNeed: the same name and need give the same child lease, made by a
// Lower like a need step's; other params are a conflict (§5.4).
func (r *red) clientNeed(l *Lease, req ReqID, n Need) {
	if err := r.addable(l, n.Name); err != nil {
		r.refuse(req, l.ID, ClassRefused, "%v", err)
		return
	}
	if a, ok := l.Added[n.Name]; ok {
		old, isNeed := a.Step.(Need)
		if !isNeed || !sameNeed(old, n) {
			r.refuseWith(req, &Refusal{Class: ClassConflict, Cause: n.Name + " was added with other params", Next: anotherName, Lease: l.ID})
			return
		}
		if h, held := a.Run.(NeedHeld); held {
			if c := r.s.Leases[h.ID]; c != nil && !isDeleting(c) {
				r.use(c, GetWait{Req: req}, nil, OwnerURI{}, "")
				return
			}
		}
	}
	l.Added[n.Name] = Added{Step: n, Run: NotYet{}}
	r.touch(l)
	r.emit(l, lowerOf(l, n, ForAdded{Name: n.Name, Req: req}))
}

func sameNeed(a, b Need) bool {
	switch x := a.Of.(type) {
	case NeedKind:
		y, ok := b.Of.(NeedKind)
		return ok && x.Kind == y.Kind && string(x.Params) == string(y.Params)
	case NeedRecipe:
		y, ok := b.Of.(NeedRecipe)
		if !ok || x.Recipe != y.Recipe || len(x.Params) != len(y.Params) {
			return false
		}
		for k, v := range x.Params {
			if y.Params[k] != v {
				return false
			}
		}
		return true
	}
	return false
}

// addedLowered: a client's need is lowered; its child lease is made or
// found, held by l, and used, so its reply comes when it is ready.
func (r *red) addedLowered(l *Lease, f ForAdded, in Lowered) {
	a, ok := l.Added[f.Name]
	if h, held := a.Run.(NeedHeld); held && in.Err == nil {
		if c := r.s.Leases[h.ID]; c != nil && !isDeleting(c) && c.Ident == in.Ident {
			r.use(c, GetWait{Req: f.Req}, nil, OwnerURI{}, "") // asked again while it was lowered
			return
		}
	}
	if _, notYet := a.Run.(NotYet); !ok || !notYet {
		r.refuse(f.Req, l.ID, ClassRefused, "%s changed while it was lowered; rerun", f.Name)
		return
	}
	if in.Err != nil {
		delete(l.Added, f.Name)
		r.touch(l)
		rf := *in.Err
		rf.Lease = l.ID
		r.refuseWith(f.Req, &rf)
		return
	}
	if !live(l) {
		delete(l.Added, f.Name)
		r.touch(l)
		r.refuse(f.Req, l.ID, ClassWaiting, "%s is %s; rerun after its next start", l.ID, kindOf(l.State))
		return
	}
	name := l.Name + "." + f.Name
	c := ByName(r.s, l.Owner, name)
	if c == nil {
		if c = r.create(0, l.Owner, name, in.Ident, in.Plan, in.Asked, in.Key); c == nil {
			delete(l.Added, f.Name)
			r.touch(l)
			r.refuse(f.Req, l.ID, ClassRefused, "%s", name)
			return
		}
	} else if c.Ident != in.Ident {
		delete(l.Added, f.Name)
		r.touch(l)
		r.refuseWith(f.Req, &Refusal{Class: ClassConflict, Cause: fmt.Sprintf("%s was made with %q", c.ID, c.Ident), Next: anotherName, Lease: l.ID})
		return
	}
	l.Added[f.Name] = Added{Step: a.Step, Run: NeedHeld{ID: c.ID}}
	r.touch(l)
	r.hold(c, HeldByLease{l.ID})
	r.use(c, GetWait{Req: f.Req}, nil, OwnerURI{}, "")
}

// dropNeed lets go of a child l made: its hold goes, and with no
// other holder it is deleted, since it lives only for what added it.
func (r *red) dropNeed(l *Lease, id LeaseID) {
	c := r.s.Leases[id]
	if c == nil {
		return
	}
	r.unhold(c, HeldByLease{l.ID})
	if len(c.Holds) == 0 && !isDeleting(c) {
		r.commitDelete(c)
	}
}
