package core

import (
	"fmt"
	"strings"
)

// client serves lease-client/1. The caller acts only on the lease it is a
// member of, as the platform resolved from its peer credentials (§5.4).
func (r *red) client(in Client) {
	m, member := in.Peer.(LeaseMark)
	if !in.PeerOK || !member {
		r.refuse(in.Req, "", Refused, "refused: not a member")
		return
	}
	l := r.s.Leases[m.ID]
	if l == nil || isDeleting(l) {
		r.refuse(in.Req, m.ID, Refused, "gone: %s", m.ID)
		return
	}
	if _, release := in.Method.(ClientRelease); !release && !live(l) {
		r.refuse(in.Req, l.ID, StillWait, "waiting: %s is %s; rerun after its next start", l.ID, kindOf(l.State))
		return
	}
	switch c := in.Method.(type) {
	case ClientPort:
		if err := r.addable(l, c.Name); err != nil {
			r.refuse(in.Req, l.ID, Refused, "refused: %v", err)
			return
		}
		if a, ok := l.Added[c.Name]; ok {
			if p, ok := a.Run.(PortClaimed); ok {
				r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK, Ports: []uint16{p.Port}})
				return
			}
			r.refuse(in.Req, l.ID, Refused, "conflict: %s is not a port", c.Name)
			return
		}
		p, ok := r.claim(Claim{Lease: l.ID})
		if !ok {
			r.refuse(in.Req, l.ID, Refused, "refused: no free port in the band")
			return
		}
		l.Added[c.Name] = Added{Step: Port{Name: c.Name}, Run: PortClaimed{Port: p}}
		r.touch(l)
		r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK, Ports: []uint16{p}})
	case ClientSpawn:
		if !strings.HasPrefix(string(c.Proc.Exe), "/") { // guard:I10
			r.refuse(in.Req, l.ID, Refused, "refused: argv[0] %q is not absolute", c.Proc.Exe)
			return
		}
		if err := r.spawnable(l, &c.Proc); err != nil {
			r.refuse(in.Req, l.ID, Refused, "refused: %v", err)
			return
		}
		name := c.Proc.Name
		if a, ok := l.Added[name]; ok {
			if _, up := a.Run.(ProcUp); up {
				r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
				return
			}
		}
		l.Added[name] = Added{Step: c.Proc, Run: NotYet{}}
		r.s.Waits[l.ID] = append(r.s.Waits[l.ID], Wait{Req: in.Req, Added: name})
		r.emit(l, StartAdded{ID: l.ID, Key: l.Key, Name: name, Proc: c.Proc, Mark: LeaseMark{l.ID, name}, Env: stepEnv(r.s, l, c.Proc), Epoch: l.Epoch})
	case ClientRelease:
		a, ok := l.Added[c.Name]
		if !ok {
			r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
			return
		}
		switch run := a.Run.(type) {
		case PortClaimed:
			delete(r.s.Ports, run.Port)
			delete(l.Added, c.Name)
			r.touch(l)
			r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
		case ProcUp:
			r.s.Waits[l.ID] = append(r.s.Waits[l.ID], Wait{Req: in.Req, Added: c.Name})
			r.emit(l, StopAdded{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Name: c.Name, Run: run, Mark: LeaseMark{l.ID, c.Name}, Hook: true, Release: true})
		default:
			delete(l.Added, c.Name)
			r.touch(l)
			r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
		}
	}
}

// live: a lease a client may add to; a shedding or shed one is not.
func live(l *Lease) bool {
	switch l.State.(type) {
	case Starting, Ready, Degraded:
		return true
	case Failed, Shedding, Shed, Deleting:
	}
	return false
}

// addable: a name a client may add under, its own mark, apart from every
// step's and every exec's (I2, I14).
func (r *red) addable(l *Lease, name string) error {
	if !validName(name) || strings.HasPrefix(name, "exec-") {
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
		if !strings.HasPrefix(string(p.Stop.Argv[0]), "/") {
			return fmt.Errorf("stop %q is not absolute", p.Stop.Argv[0])
		}
		if p.Stop.Within == 0 {
			p.Stop.Within = MaxStopWithin
		}
		if p.Stop.Within > MaxStopWithin {
			return fmt.Errorf("stop_within %d is over %d", p.Stop.Within, MaxStopWithin)
		}
	}
	if p.StopSignal == "" {
		p.StopSignal = "TERM"
	}
	return nil
}

func (r *red) addedUp(l *Lease, in AddedUp) {
	a, ok := l.Added[in.Name]
	if !ok {
		return
	}
	l.Added[in.Name] = Added{Step: a.Step, Run: in.Run}
	r.touch(l)
	r.answerAdded(l, in.Name, OK, "")
	if !live(l) { // a shed or a failed start's cleanup began while it started
		r.stopOneAdded(l, in.Name)
	}
}

func (r *red) addedFailed(l *Lease, in AddedFailed) {
	if a, ok := l.Added[in.Name]; ok {
		l.Added[in.Name] = Added{Step: a.Step, Run: NotYet{}}
		r.touch(l)
	}
	r.answerAdded(l, in.Name, StartFail, in.Cause.Kind+": "+in.Cause.Line)
}

// addedStopped: a release removes the name; a shed keeps it, down, so the
// launcher's rerun spawns it again.
func (r *red) addedStopped(l *Lease, in AddedStopped) {
	a, ok := l.Added[in.Name]
	if !ok {
		return
	}
	released := false
	for _, w := range r.s.Waits[l.ID] {
		released = released || w.Added == in.Name && w.Req != 0
	}
	if released {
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
	r.answerAdded(l, in.Name, OK, "")
	if len(addedRunning(l)) > 0 {
		return // the walk goes on once every added proc is stopped
	}
	switch st := l.State.(type) {
	case Shedding:
		if st.Next != len(l.Plan.Steps) {
			return
		}
		if st.Resume {
			r.next(l)
			return
		}
		r.shedNext(l)
	case Failed:
		r.cleanupNext(l)
	default:
	}
}

func (r *red) answerAdded(l *Lease, name string, code Code, line string) {
	ws := r.s.Waits[l.ID][:0]
	for _, w := range r.s.Waits[l.ID] {
		if w.Added == name {
			r.reply(Reply{Req: w.Req, Lease: l.ID, Code: code, Line: line})
			continue
		}
		ws = append(ws, w)
	}
	r.s.Waits[l.ID] = ws
}
