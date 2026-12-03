package dst

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
)

// oracle checks I1 to I16 after every step, from the core's state, the fake
// world's truth and its own record of what happened. It reimplements the
// rules it checks rather than calling the guards it tests.
type oracle struct {
	s         *Sim
	deleting  map[core.LeaseID]bool
	stopped   map[core.LeaseID]bool // shed by `lease stop`, with no use since
	uses      map[core.LeaseID]int
	batches   map[uint64]core.AskOwners
	truth     map[uint64]map[core.OwnerURI]bool
	got       map[uint64]map[core.OwnerURI]core.Answer
	lastAsked map[core.OwnerURI]uint64 // the last batch delivered that asked this owner
	flights   map[core.LeaseID]flight
	rerunBy   map[core.LeaseID]requester
	stuck     map[core.CallID]bool // calls whose stop failed, until one succeeds
	observed  core.Observed        // what the last restart read of the world
}

type requester struct {
	caller core.OwnerURI
	call   core.CallID
}

type flight struct {
	at     core.Instant
	issued core.Instant
	bound  core.Instant
	step   string
}

func newOracle(s *Sim) *oracle {
	return &oracle{
		s: s, deleting: map[core.LeaseID]bool{}, stopped: map[core.LeaseID]bool{}, uses: map[core.LeaseID]int{},
		batches: map[uint64]core.AskOwners{}, truth: map[uint64]map[core.OwnerURI]bool{}, flights: map[core.LeaseID]flight{},
		got: map[uint64]map[core.OwnerURI]core.Answer{}, lastAsked: map[core.OwnerURI]uint64{},
		rerunBy: map[core.LeaseID]requester{}, stuck: map[core.CallID]bool{},
	}
}

type snap struct {
	kinds   map[core.LeaseID]string
	holders map[core.LeaseID][]core.Holder
	shed    map[core.LeaseID]uint64
	queue   []core.CallID // the admission queue, in arrival order
	calls   map[core.CallID]bool
}

func (o *oracle) snapshot() snap {
	sn := snap{kinds: map[core.LeaseID]string{}, holders: map[core.LeaseID][]core.Holder{}, shed: map[core.LeaseID]uint64{}, queue: slices.Clone(o.s.st.Queue), calls: map[core.CallID]bool{}}
	for id := range o.s.st.Calls {
		sn.calls[id] = true
	}
	for _, l := range sortedLeases(o.s.st) {
		sn.kinds[l.ID] = kindOf(l.State)
		for h := range l.Holds {
			sn.holders[l.ID] = append(sn.holders[l.ID], h)
		}
		if st, ok := l.State.(core.Shed); ok {
			sn.shed[l.ID] = st.EndedSeen
		}
	}
	return sn
}

func live(kind string) bool {
	return strings.HasPrefix(kind, "starting") || kind == "ready" || kind == "degraded" || kind == "failed"
}

// wantOf is the release rule, written again: unknown is Active.
func (o *oracle) wantOf(l *core.Lease) core.Grade {
	st := o.s.st
	g := o.wantOfOwner(l.Owner)
	for h := range l.Holds {
		switch h := h.(type) {
		case core.HeldByOwner:
			g = max(g, o.wantOfOwner(h.URI))
		case core.HeldByCall:
			if st.Calls[h.ID] != nil {
				g = max(g, core.GradeRun)
			}
		case core.HeldByLease:
			if d := st.Leases[h.ID]; d != nil {
				switch d.State.(type) {
				case core.Shed:
					g = max(g, core.GradeShed)
				case core.Deleting:
				default:
					g = max(g, core.GradeRun)
				}
			}
		}
	}
	return g
}

func (o *oracle) wantOfOwner(u core.OwnerURI) core.Grade {
	st := o.s.st
	if u.Scheme() == "call" {
		if st.Calls[core.CallID(strings.TrimPrefix(u.String(), "call:"))] != nil {
			return core.GradeRun
		}
		return core.GradeDelete
	}
	a, ok := st.Answers[u]
	if !ok || !a.Known || a.Phase == core.Active || a.Batch < o.lastAsked[u] {
		return core.GradeRun // unknown, or an old read its source no longer gave
	}
	return core.GradeDelete
}

// afterReduce checks what one input changed.
func (o *oracle) afterReduce(in core.Input, effs []core.Effect, before snap) {
	s := o.s
	st := s.st
	for _, e := range effs {
		if ss, ok := e.(core.StartStep); ok && ss.Rerun {
			switch in := in.(type) {
			case core.Get:
				o.rerunBy[ss.ID] = requester{in.Caller, in.Call}
			case core.Use:
				o.rerunBy[ss.ID] = requester{in.Caller, in.Call}
			default:
				o.rerunBy[ss.ID] = requester{}
			}
			// I4: an input rerun is decided only when nobody else uses the lease
			if l := st.Leases[ss.ID]; l != nil && o.othersLive(l) {
				s.violate("I4", "%s decided to rerun %s under another user (asked by %v; holds %s)", l.ID, ss.Step.StepName(), o.rerunBy[l.ID], o.holds(l))
			}
		}
	}
	commits := map[core.LeaseID]bool{} // the delete commits of this input
	for _, l := range sortedLeases(st) {
		if prev, existed := before.kinds[l.ID]; existed && !strings.HasPrefix(prev, "deleting") && strings.HasPrefix(kindOf(l.State), "deleting") {
			commits[l.ID] = true
		}
	}
	o.stopsLeftNothing(in, effs)
	for _, l := range sortedLeases(st) {
		prev, existed := before.kinds[l.ID]
		now := kindOf(l.State)
		if !existed {
			o.created(l, in)
		}
		if o.deleting[l.ID] && !strings.HasPrefix(now, "deleting") {
			s.violate("I6", "%s left Deleting for %s", l.ID, now)
		}
		if strings.HasPrefix(now, "starting") {
			delete(o.stopped, l.ID)
		}
		if stop, ok := in.(core.Stop); ok && stop.ID == l.ID && live(prev) && (strings.HasPrefix(now, "shedding") || now == "shed") {
			o.stopped[l.ID] = true
			if o.liveHold(before.holders[l.ID]) {
				s.violate("I4", "lease stop shed %s while it was held", l.ID)
			}
		}
		if now == "shed" && o.idle(l.ID) {
			for _, pid := range sortedPids(s.w.procs) {
				// an exec's command whose call's stop failed waits for that stop's retry
				if p := s.w.procs[pid]; p.lease == l.ID && !p.foreign && !o.stuck[core.CallID(strings.TrimPrefix(p.step, "exec-"))] {
					s.violate("shed", "%s is shed, but pid %d of its step %s runs", l.ID, pid, p.step)
				}
			}
		}
		// I4: a shed starts only when nothing wants the lease, or by `lease stop`
		shedding := strings.HasPrefix(now, "shedding") && !strings.HasSuffix(now, "-resume") || now == "shed"
		if live(prev) && shedding && !o.stopped[l.ID] && o.wantOf(l) == core.GradeRun {
			s.violate("I4", "%s shed (%s→%s) while wanted: core want %d, owner %s %v, holds %s", l.ID, prev, now, core.Want(st, l), l.Owner, st.Answers[l.Owner], o.holds(l))
		}
		if strings.HasPrefix(now, "deleting") && !strings.HasPrefix(prev, "deleting") && existed {
			o.committed(l, in, prev, before, commits)
		}
	}
	for id := range before.kinds {
		if st.Leases[id] == nil && !o.deleting[id] {
			s.violate("I6", "%s vanished without a delete", id)
		}
	}
	o.unique()
	o.quiet()
	o.admission(in, before)
	if e, ok := in.(core.End); ok {
		o.ended(e.Call)
	}
}

// stopsLeftNothing checks a stop's completion: a proc step or added proc the
// core now reads stopped by the lease, nothing left (ByLease), has no live
// member (L1). Otherwise needsStop trusts it, and nothing ever stops what runs.
// A failed start's completion likewise: a step or added proc the core reads
// as never started has no live member. A lease the core removed has no live
// member either, nor a call whose record it ended.
func (o *oracle) stopsLeftNothing(in core.Input, effs []core.Effect) {
	s := o.s
	check := func(l *core.Lease, name string, run core.StepRun) {
		if down, ok := run.(core.ProcDown); ok && down.Exit.ByLease {
			if ms := s.w.members(l.ID, name); len(ms) > 0 {
				s.violate("L1", "%s's %s reads stopped by the lease, but pid %d of it runs", l.ID, name, ms[0].pid)
			}
		}
	}
	notStarted := func(l *core.Lease, name string, run core.StepRun) {
		if _, ok := run.(core.NotYet); ok {
			if ms := s.w.members(l.ID, name); len(ms) > 0 {
				s.violate("L1", "%s's %s reads never started after its failed start, but pid %d of it runs", l.ID, name, ms[0].pid)
			}
		}
		check(l, name, run)
	}
	switch in := in.(type) {
	case core.StartFailed:
		if l := s.st.Leases[in.ID]; l != nil && in.Index >= 0 && in.Index < len(l.Runs) {
			switch l.Plan.Steps[in.Index].(type) {
			case core.Proc, core.Job:
				notStarted(l, l.Plan.Steps[in.Index].StepName(), l.Runs[in.Index])
			default:
			}
		}
	case core.AddedFailed:
		if l := s.st.Leases[in.ID]; l != nil {
			if a, ok := l.Added[in.Name]; ok {
				notStarted(l, in.Name, a.Run)
			}
		}
	case core.Stopped:
		if l := s.st.Leases[in.ID]; l != nil && in.Index >= 0 && in.Index < len(l.Runs) {
			name := l.Plan.Steps[in.Index].StepName()
			switch l.Plan.Steps[in.Index].(type) {
			case core.Proc:
				check(l, name, l.Runs[in.Index])
			case core.Object:
				// a stop the engine refused leaves the object running: the
				// core must keep it as one that runs
				o := s.w.objects[objRef(core.LeaseMark{ID: l.ID, Step: name}, l.Key)]
				if up, ok := l.Runs[in.Index].(core.ObjectUp); ok && !up.Running && o != nil && o.running && !o.foreign {
					s.violate("L1", "%s's object %s reads stopped, but it runs", l.ID, name)
				}
			default:
			}
		}
	case core.AddedStopped:
		if l := s.st.Leases[in.ID]; l != nil {
			if a, ok := l.Added[in.Name]; ok {
				check(l, in.Name, a.Run)
			}
		}
	case core.Deleted:
		if s.st.Leases[in.ID] != nil {
			break
		}
		for _, pid := range sortedPids(s.w.procs) { // by truth: with its record gone, no mark resolves to it
			if p := s.w.procs[pid]; p.lease == in.ID && !p.foreign {
				s.violate("L1", "%s was removed, but pid %d of its step %s runs", in.ID, pid, p.step)
				break
			}
		}
	case core.CallStopped:
		o.stuck[in.Call] = in.Err != nil
		if in.Err == nil {
			delete(o.stuck, in.Call)
		}
		if !slices.Contains(effs, core.Effect(core.Tombstone{Call: in.Call})) {
			break
		}
		for _, pid := range sortedPids(s.w.procs) {
			p := s.w.procs[pid]
			if c := s.calls[in.Call]; p.call == in.Call && (c == nil || p != c.proc) || p.step == "exec-"+string(in.Call) {
				s.violate("L1", "call %s's record ended, but pid %d carrying its mark runs", in.Call, pid)
				break
			}
		}
	default:
	}
}

// stuck: something a failed stop or delete left waits for the retry the
// next daemon start makes, and the daemon would exit idle: no call is open,
// and every lease left is degraded by a failed stop or stuck deleting.
func (o *oracle) stuckIdle() bool {
	st := o.s.st
	if st == nil || len(st.Calls) > 0 {
		return false
	}
	for _, l := range sortedLeases(st) {
		if core.Stuck(l) == nil {
			return false
		}
	}
	return len(st.Leases) > 0 || len(o.stuck) > 0
}

// idle: nothing of the lease is queued or in flight.
func (o *oracle) idle(id core.LeaseID) bool { return o.s.x.Idle(id) }

// restarted checks I13: a restart touches nothing that is up. A lease
// recorded ready with every process alive, and still wanted, stays ready, and
// nothing is stopped, deleted or restarted on it.
func (o *oracle) restarted(leases []core.Lease, obs core.Observed, effs []core.Effect) {
	o.observed = obs
	for _, l := range leases {
		if _, ready := l.State.(core.Ready); !ready {
			continue
		}
		alive := true
		runs := slices.Clone(l.Runs)
		for _, a := range l.Added {
			runs = append(runs, a.Run)
		}
		for _, run := range runs {
			if up, ok := run.(core.ProcUp); ok && !obs.Alive[up.H] {
				alive = false
			}
		}
		if x := o.s.st.Leases[l.ID]; !alive || x != nil && o.wantOf(x) < core.GradeRun {
			continue // a process died, or its owner or holder ended while the daemon was down
		}
		if x := o.s.st.Leases[l.ID]; x != nil && strings.HasPrefix(kindOf(x.State), "shed") {
			o.s.violate("I4", "%s shed at the restart while wanted: owner %s %v", l.ID, x.Owner, o.s.st.Answers[x.Owner])
		}
		if x := o.s.st.Leases[l.ID]; x == nil || kindOf(x.State) != "ready" {
			o.s.violate("I13", "%s was ready with every process alive, and the restart left it %v", l.ID, x)
		}
		for _, e := range effs {
			switch e := e.(type) {
			case core.StartStep, core.StopStep, core.DeleteStep, core.RemoveLease:
				if core.QueueOf(e).Lease == l.ID {
					o.s.violate("I13", "the restart issued %T on ready %s", e, l.ID)
				}
			default:
			}
		}
	}
}

// noteUses counts every use of a lease, for I4's epoch rule.
func (o *oracle) noteUses(in core.Input, effs []core.Effect) {
	st := o.s.st
	for _, e := range effs {
		if rep, ok := e.(core.Reply); ok && (rep.Refusal != nil && (rep.Refusal.Class.Exit() == 2 || rep.Refusal.Class.Exit() == 6)) {
			switch in := in.(type) {
			case core.Get:
				if rep.Req == in.Req {
					return
				}
			case core.Use:
				if rep.Req == in.Req {
					return
				}
			case core.Open:
				if rep.Req == in.Req {
					return
				}
			default:
			}
		}
	}
	switch in := in.(type) {
	case core.Get:
		for _, l := range sortedLeases(st) {
			if l.Owner == in.Owner && l.Name == in.Name {
				o.uses[l.ID]++
			}
		}
	case core.Use:
		o.uses[in.ID]++
	case core.Open:
		if in.Call.Exec != "" {
			o.uses[in.Call.Exec]++
		}
	default:
	}
}

func (o *oracle) created(l *core.Lease, in core.Input) {
	s := o.s
	var asked map[string]string
	switch in := in.(type) {
	case core.Get:
		asked = in.Asked
	case core.Lowered:
		asked = in.Asked
	default:
	}
	// I9: exact or refused
	for f, v := range asked {
		if l.Plan.Resolved[f] != v {
			s.violate("I9", "%s made with %s=%q, asked %q", l.ID, f, l.Plan.Resolved[f], v)
		}
	}
	// I11: short sockets
	for _, step := range l.Plan.Steps {
		if d, ok := step.(core.Dir); ok {
			n := len(fmt.Sprintf("%s/%s/%s/", root, l.Key, d.Name)) + l.Plan.SocketMax
			if n > 100 {
				s.violate("I11", "%s dir %s plus socket tail is %d bytes", l.ID, d.Name, n)
			}
		}
	}
}

// committed checks a delete commit (I4 for rm, I5 for an owner's end), or
// a need's child going with the lease that made it.
func (o *oracle) committed(l *core.Lease, in core.Input, prev string, before snap, commits map[core.LeaseID]bool) {
	s := o.s
	o.deleting[l.ID] = true
	if goesWithItsParent(l, before, commits) {
		return
	}
	switch in := in.(type) {
	case core.Rm:
		if o.liveHold(before.holders[l.ID]) {
			s.violate("I4", "rm deleted %s while it was held", l.ID)
		}
		return
	case core.Answers:
		ask := o.batches[in.Batch]
		seen, wasShed := before.shed[l.ID]
		if !wasShed || seen == 0 || seen >= in.Batch {
			s.violate("I5", "%s deleted from %s without an earlier journaled Ended read (seen %d, batch %d)", l.ID, prev, seen, in.Batch)
		}
		if !ask.Outside {
			s.violate("I5", "%s deleted on batch %d, which no outside event triggered", l.ID, in.Batch)
		}
		owners := []core.OwnerURI{l.Owner}
		for h := range l.Holds {
			if ho, ok := h.(core.HeldByOwner); ok {
				owners = append(owners, ho.URI)
			}
		}
		for _, u := range owners {
			if u.Scheme() == "call" {
				continue
			}
			if active, read := o.truth[in.Batch][u]; !read || active {
				s.violate("I5", "%s deleted while its owner %s was active when batch %d read it", l.ID, u, in.Batch)
			}
			if a := o.got[in.Batch][u]; !a.Known || !a.Fresh || a.Phase != core.Ended {
				s.violate("I5", "%s deleted on %s's answer %+v in batch %d, not a fresh Ended read", l.ID, u, a, in.Batch)
			}
		}
	default:
		s.violate("I5", "%s entered Deleting on %T", l.ID, in)
	}
}

// liveHold: one of the holders still wants the lease: an owner not read
// Ended, an open call, a lease not being deleted.
func (o *oracle) liveHold(hs []core.Holder) bool {
	st := o.s.st
	for _, h := range hs {
		switch h := h.(type) {
		case core.HeldByOwner:
			if a := st.Answers[h.URI]; !a.Known || a.Phase != core.Ended {
				return true
			}
		case core.HeldByCall:
			if st.Calls[h.ID] != nil {
				return true
			}
		case core.HeldByLease:
			if d := st.Leases[h.ID]; d != nil {
				if _, del := d.State.(core.Deleting); !del {
					return true
				}
			}
		}
	}
	return false
}

// goesWithItsParent: l is held by nothing now, and before this input only
// leases held it, each of which committed its own delete in this input.
func goesWithItsParent(l *core.Lease, before snap, commits map[core.LeaseID]bool) bool {
	if len(l.Holds) > 0 || len(before.holders[l.ID]) == 0 {
		return false
	}
	for _, h := range before.holders[l.ID] {
		if p, ok := h.(core.HeldByLease); !ok || !commits[p.ID] {
			return false
		}
	}
	return true
}

// unique checks I7: one claim per port, one live lease per (owner, name).
func (o *oracle) unique() {
	st := o.s.st
	ports := map[uint16]string{}
	claim := func(p uint16, who string) {
		if prev, ok := ports[p]; ok && prev != who {
			o.s.violate("I7", "port %d claimed by %s and %s", p, prev, who)
		}
		ports[p] = who
	}
	names := map[string]core.LeaseID{}
	for _, l := range sortedLeases(st) {
		for _, run := range l.Runs {
			if c, ok := run.(core.PortClaimed); ok {
				claim(c.Port, string(l.ID))
			}
		}
		for _, n := range sortedNames(l.Added) {
			if c, ok := l.Added[n].Run.(core.PortClaimed); ok {
				claim(c.Port, string(l.ID))
			}
		}
		if _, del := l.State.(core.Deleting); !del {
			k := l.Owner.String() + " " + l.Name
			if other, ok := names[k]; ok {
				o.s.violate("I7", "%s and %s share owner and name %q", other, l.ID, l.Name)
			}
			names[k] = l.ID
		}
	}
	for _, id := range slices.Sorted(maps.Keys(callIDs(st))) {
		for _, p := range st.Calls[core.CallID(id)].Ports {
			claim(p, id)
		}
	}
}

func callIDs(st *core.State) map[string]bool {
	m := map[string]bool{}
	for id := range st.Calls {
		m[string(id)] = true
	}
	return m
}

// quiet checks I15: nothing inside a running call's tree waits on
// admission.
func (o *oracle) quiet() {
	st := o.s.st
	for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
		c := st.Calls[id]
		if c == nil || c.Exec != "" {
			continue // an exec waits for its lease, not for admission
		}
		for a, i := st.Calls[c.Admitted], 0; a != nil && i < 64; a, i = st.Calls[a.Admitted], i+1 {
			if core.Running(st, a) {
				o.s.violate("I15", "call %s waits on admission inside running call %s's tree", id, a.ID)
				return
			}
		}
	}
}

// admission checks I17: a quiet held never runs beside heavy work from
// outside its tree; calls are admitted in arrival order; each heavy call
// admitted beside other heavy work fits what the machine had free; and the
// queue's head waits only for a reason.
func (o *oracle) admission(in core.Input, before snap) {
	s, st := o.s, o.s.st
	var quiet, heavy []*core.Call
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		switch st.Calls[id].Admission.(type) {
		case core.QuietHeld:
			quiet = append(quiet, st.Calls[id])
		case core.HeavyRunning:
			heavy = append(heavy, st.Calls[id])
		case core.Light, core.QuietWaiting, core.HeavyWaiting:
		}
	}
	for _, q := range quiet {
		for _, h := range heavy {
			if !core.InTree(st, h, q.ID) {
				s.violate("I17", "quiet %s held while heavy %s runs outside its tree", q.ID, h.ID)
				return
			}
		}
	}
	// arrival order: the queue before, then a call this input opened
	order := before.queue
	if op, ok := in.(core.Open); ok && !before.calls[op.Call.ID] {
		order = append(slices.Clone(order), op.Call.ID)
	}
	var granted []core.CallID
	waiting := core.CallID("")
	for _, id := range order {
		c := st.Calls[id]
		if c == nil {
			continue
		}
		switch c.Admission.(type) {
		case core.QuietHeld, core.HeavyRunning:
			if waiting != "" {
				s.violate("I17", "%s admitted ahead of %s, which queued before it", id, waiting)
				return
			}
			granted = append(granted, id)
		case core.QuietWaiting, core.HeavyWaiting:
			if waiting == "" {
				waiting = id
			}
		case core.Light:
		}
	}
	avail, others := st.Capacity.IdleMilli, false
	for _, h := range heavy {
		if !slices.Contains(granted, h.ID) {
			avail -= max(0, h.Admission.(core.HeavyRunning).Demand-st.Capacity.Using[h.ID])
			others = true
		}
	}
	for _, id := range granted {
		h, ok := st.Calls[id].Admission.(core.HeavyRunning)
		if !ok {
			continue
		}
		if others && avail < h.Demand {
			s.violate("I17", "heavy %s admitted for %d milli-cores with %d free", id, h.Demand, avail)
			return
		}
		avail -= h.Demand
		others = true
	}
	if len(st.Queue) == 0 {
		return
	}
	head := st.Calls[st.Queue[0]]
	switch a := head.Admission.(type) {
	case core.HeavyWaiting:
		switch {
		case len(quiet) > 0:
		case len(heavy) == 0:
			s.violate("I17", "heavy %s waits at the head with nothing quiet or heavy running", head.ID)
		case core.Available(st) >= a.Demand:
			s.violate("I17", "heavy %s waits at the head for %d milli-cores with %d free", head.ID, a.Demand, core.Available(st))
		}
	case core.QuietWaiting:
		if len(quiet)+len(heavy) == 0 && !o.anyWork(st) {
			s.violate("I17", "quiet %s waits at the head with nothing running", head.ID)
		}
	case core.Light, core.QuietHeld, core.HeavyRunning:
		s.violate("I17", "%s is queued, admitted or light", head.ID)
	}
}

// anyWork: a call runs or a lease starts.
func (o *oracle) anyWork(st *core.State) bool {
	for _, c := range st.Calls {
		if core.Running(st, c) {
			return true
		}
	}
	for _, l := range st.Leases {
		if _, starting := l.State.(core.Starting); starting {
			return true
		}
	}
	return false
}

// ended checks I12: a call's holds, ports and quiet go with its CLI.
func (o *oracle) ended(id core.CallID) {
	st := o.s.st
	if st.Calls[id] != nil {
		o.s.violate("I12", "call %s outlived its End", id)
	}
	for _, l := range sortedLeases(st) {
		if _, held := l.Holds[core.HeldByCall{ID: id}]; held {
			o.s.violate("I12", "%s still held by ended call %s", l.ID, id)
		}
	}
	for p, c := range st.Ports {
		if c.Call == id {
			o.s.violate("I12", "port %d still claimed by ended call %s", p, id)
		}
	}
	if slices.Contains(st.Queue, id) {
		o.s.violate("I12", "ended call %s still queued for admission", id)
	}
}

// begin checks an effect as the executor starts it.
func (o *oracle) begin(it item) {
	s := o.s
	id := core.QueueOf(it.e).Lease
	l := s.st.Leases[id]
	if l == nil {
		return
	}
	switch e := it.e.(type) {
	case core.StopStep, core.StopAdded:
		if o.uses[id] > it.uses && strings.HasPrefix(it.issuedIn, "shedding") {
			s.violate("I4", "%T on %s ran after a use that came later than its decision", e, id)
		}
	case core.StartStep:
		if e.Rerun {
			if o.uses[id] > it.uses {
				s.violate("I4", "%s reran %s under another user (asked by %v; uses %d→%d; owner %s; holds %s)", id, e.Step.StepName(), o.rerunBy[id], it.uses, o.uses[id], l.Owner, o.holds(l))
			}
		}
		bound := core.Instant(declaredWithin(e.Step.StepName()))*sec + 61*sec + 2*sec
		o.flights[id] = flight{at: s.now, issued: it.issuedAt, bound: bound, step: e.Step.StepName()}
	default:
	}
}

// othersLive: a live call or holder other than the one whose use asked for
// the rerun uses l.
func (o *oracle) othersLive(l *core.Lease) bool {
	by := o.rerunBy[l.ID]
	for h := range l.Holds {
		switch h := h.(type) {
		case core.HeldByCall:
			if h.ID != by.call && o.s.st.Calls[h.ID] != nil {
				return true
			}
		case core.HeldByOwner:
			if h.URI != by.caller && o.wantOfOwner(h.URI) == core.GradeRun {
				return true
			}
		case core.HeldByLease:
			if d := o.s.st.Leases[h.ID]; d != nil {
				switch d.State.(type) {
				case core.Shed, core.Deleting:
				default:
					return true
				}
			}
		}
	}
	return !by.caller.IsZero() && by.caller != l.Owner && o.wantOfOwner(l.Owner) == core.GradeRun
}

// onDisk checks I1 where the fake executor destroys or makes a driver
// object: the record the effect was issued with is on disk.
func (o *oracle) onDisk(it item, what string) {
	if o.s.disk.durable < it.durable {
		o.s.violate("I1", "%s (%T) ran before its record was on disk (%d of %d)", what, it.e, o.s.disk.durable, it.durable)
	}
}

// checkStart checks I2 and I10 on what a step is started with.
func (o *oracle) checkStart(e core.StartStep) {
	l := o.s.st.Leases[e.ID]
	if l == nil {
		return
	}
	switch st := e.Step.(type) {
	case core.Proc:
		o.checkSpawn("I10", st.Exe, e.Mark, e.Key, e.Env)
		if planned, ok := l.Plan.Steps[e.Index].(core.Proc); !ok || planned.Exe != st.Exe {
			o.s.violate("I10", "%s step %s runs %s, not its frozen program", e.ID, st.Name, st.Exe)
		}
	case core.Job:
		o.checkSpawn("I10", st.Exe, e.Mark, e.Key, e.Env)
	default:
	}
	if len(e.Env) == 0 || e.Env[0].Key != "PATH" || string(e.Env[0].Value) != l.Plan.PATH {
		o.s.violate("I10", "%s step %s does not get the frozen PATH", e.ID, e.Mark.Step)
	}
}

func (o *oracle) checkSpawn(inv string, exe core.AbsPath, m core.LeaseMark, key core.Key, env []core.EnvVar) {
	if inv != "" && !strings.HasPrefix(string(exe), "/") {
		o.s.violate(inv, "%s/%s spawns %q, found at run time", m.ID, m.Step, exe)
	}
	if want := string(core.TmpDir(root, key, m.Step)); firstTmp(env) != want {
		o.s.violate("I2", "%s/%s is born with TMPDIR %q, not its mark %q", m.ID, m.Step, firstTmp(env), want)
	}
}

func (o *oracle) asked(a core.AskOwners) { o.batches[a.Batch] = a }

func (o *oracle) answered(a core.AskOwners, truth map[core.OwnerURI]bool, got map[core.OwnerURI]core.Answer) {
	t := map[core.OwnerURI]bool{}
	for u, active := range truth {
		t[u] = active
	}
	o.truth[a.Batch] = t
	o.got[a.Batch] = got
	for _, u := range a.Owners {
		o.lastAsked[u] = a.Batch
	}
}

// reply checks I6 and I8 on what a CLI is told.
func (o *oracle) reply(rep core.Reply, r *req) {
	s := o.s
	if rep.Refusal != nil || rep.Lease == "" || rep.Exports == nil {
		return
	}
	if o.deleting[rep.Lease] {
		s.violate("I6", "%s served after its delete commit", rep.Lease)
	}
	l := s.st.Leases[rep.Lease]
	if l == nil {
		return
	}
	closure := map[core.LeaseID]bool{l.ID: true}
	for changed := true; changed; {
		changed = false
		for id := range closure {
			if x := s.st.Leases[id]; x != nil {
				for _, run := range x.Runs {
					if h, ok := run.(core.NeedHeld); ok && !closure[h.ID] {
						closure[h.ID], changed = true, true
					}
				}
			}
		}
	}
	for _, port := range servedPorts(rep.Exports) {
		pid, ok := s.w.listen[port]
		if !ok {
			s.violate("I8", "%s ready, but nothing serves port %d", l.ID, port)
			continue
		}
		if p := s.w.procs[pid]; p.foreign || !closure[p.lease] {
			s.violate("I8", "%s ready, but port %d is served by %s", l.ID, port, p.describe())
		}
	}
}

func servedPorts(exports []core.EnvVar) []uint16 {
	var ports []uint16
	for _, e := range exports {
		v := string(e.Value)
		if i := strings.Index(v, "127.0.0.1:"); i >= 0 {
			n := 0
			for _, c := range v[i+len("127.0.0.1:"):] {
				if c < '0' || c > '9' {
					break
				}
				n = n*10 + int(c-'0')
			}
			if n > 0 {
				ports = append(ports, uint16(n))
			}
		}
	}
	return ports
}

// afterRecover checks I12 and I13: calls live exactly as long as their CLI,
// and journal and world agree on every process.
func (o *oracle) afterRecover() {
	s := o.s
	for id := range s.st.Calls {
		c := s.calls[id]
		switch {
		case c != nil && !c.proc.alive && s.w.procs[c.proc.pid] != nil && o.observed.CLIs[id]:
			s.violate("I3", "call %s kept across a restart: its CLI's reused pid %d passed for the CLI", id, c.proc.pid)
		case c == nil || !c.proc.alive:
			s.violate("I12", "call %s outlived its CLI across a restart", id)
		}
	}
	for _, l := range sortedLeases(s.st) {
		for i, run := range l.Runs {
			if up, ok := run.(core.ProcUp); ok && !s.w.same(up.H) {
				s.violate("I13", "%s step %s is recorded up, but its process is gone", l.ID, l.Plan.Steps[i].StepName())
			}
		}
	}
}

// always runs after every event: I16's bound on every start.
func (o *oracle) always() {
	s := o.s
	for id, f := range o.flights {
		it := s.flight[core.Queue{Lease: id}]
		if it == nil {
			delete(o.flights, id)
			continue
		}
		if _, starting := it.e.(core.StartStep); !starting || it.issuedAt != f.issued {
			delete(o.flights, id)
			continue
		}
		if s.now-f.at > f.bound {
			s.violate("I16", "%s step %s has been starting for %.0fs", id, f.step, float64(s.now-f.at)/float64(sec))
		}
	}
}

// quiescent checks L1 once every owner has ended and the run is quiet.
func (o *oracle) quiescent() {
	s := o.s
	if s.st == nil {
		s.violate("L1", "daemon down at the end")
		return
	}
	// A bounded start always leaves its bound's event pending, so a start
	// still in flight once nothing is left to happen had no bound (I16).
	for _, l := range sortedLeases(s.st) {
		if it := s.flight[core.Queue{Lease: l.ID}]; it != nil {
			if st, ok := it.e.(core.StartStep); ok {
				s.violate("I16", "%s step %s was still starting when the run went quiet", l.ID, st.Step.StepName())
				return
			}
		}
	}
	for _, l := range sortedLeases(s.st) {
		s.violate("L1", "%s is %s after every owner ended (owner %s, want %d, holds %s, answers %v)", l.ID, kindOf(l.State), l.Owner, core.Want(s.st, l), o.holds(l), s.st.Answers[l.Owner])
		return
	}
	if len(s.st.Calls) > 0 || len(s.st.Ports) > 0 {
		s.violate("L1", "%d calls and %d port claims left", len(s.st.Calls), len(s.st.Ports))
	}
	for _, pid := range sortedPids(s.w.procs) {
		p := s.w.procs[pid]
		if !p.foreign && (p.lease != "" || p.call != "" && p != s.calls[p.call].proc) {
			s.violate("L1", "pid %d of %s still runs", pid, p.describe())
			return
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(s.w.objects)) {
		if !s.w.objects[ref].foreign {
			s.violate("L1", "object %s left", ref)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(s.w.folders)) {
		if !s.w.folders[path].foreign {
			s.violate("L1", "folder %s left", path)
			return
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.w.plans)) {
		s.violate("L1", "plan.json of %s left", k)
		return
	}
}

func (o *oracle) holds(l *core.Lease) string {
	var hs []string
	for h := range l.Holds {
		desc := fmt.Sprintf("%T%v", h, h)
		switch h := h.(type) {
		case core.HeldByOwner:
			desc += fmt.Sprintf("=%v", o.s.st.Answers[h.URI])
		case core.HeldByLease:
			if d := o.s.st.Leases[h.ID]; d != nil {
				desc += "=" + kindOf(d.State)
			}
		case core.HeldByCall:
			desc += fmt.Sprintf("=%v", o.s.st.Calls[h.ID] != nil)
		}
		hs = append(hs, desc)
	}
	slices.Sort(hs)
	return strings.Join(hs, ", ")
}
