package core

import "strings"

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
	switch c := in.Method.(type) {
	case ClientPort:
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
		name := c.Proc.Name
		if a, ok := l.Added[name]; ok {
			if _, up := a.Run.(ProcUp); up {
				r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
				return
			}
		}
		if c.Proc.ReadyWithin == 0 {
			c.Proc.ReadyWithin = DefaultReadyWithin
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
			r.emit(l, StopAdded{ID: l.ID, Key: l.Key, Epoch: l.Epoch, Name: c.Name, Run: run, Mark: LeaseMark{l.ID, c.Name}, Hook: true})
		default:
			delete(l.Added, c.Name)
			r.touch(l)
			r.reply(Reply{Req: in.Req, Lease: l.ID, Code: OK})
		}
	}
}

func (r *red) addedUp(l *Lease, in AddedUp) {
	if a, ok := l.Added[in.Name]; ok {
		l.Added[in.Name] = Added{Step: a.Step, Run: in.Run}
		r.touch(l)
	}
	r.answerAdded(l, in.Name, OK, "")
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
		released = released || w.Added == in.Name
	}
	if released {
		delete(l.Added, in.Name)
	} else if up, ok := a.Run.(ProcUp); ok {
		l.Added[in.Name] = Added{Step: a.Step, Run: ProcDown{Last: up.H}}
	}
	r.touch(l)
	r.answerAdded(l, in.Name, OK, "")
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
