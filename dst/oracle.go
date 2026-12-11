package dst

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
)

// oracle checks I1 to I23 after every step, from the core's state, the fake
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
	stuck     map[core.CallID]bool         // calls whose stop failed, until one succeeds
	drains    map[core.CallID]bool         // quiet heads seen draining
	low       bool                         // the floor holds new work: a reading below it, none at Resume since (I21)
	lowFrom   core.Instant                 // when the current low began
	lowBefore core.Instant                 // the time spent low before lowFrom
	openLow   map[core.CallID]core.Instant // lowClock at each call's open
	observed  core.Observed                // what the last restart read of the world
	slotCalls map[core.CallID]core.Instant // calls with a named slot after the last step, and when each took it
	unfitFrom map[core.CallID]core.Instant // since when each call has waited for its recorded peak to fit (I21)
	unfitFor  map[core.CallID]core.Instant // the time each call waited so before that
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
		rerunBy: map[core.LeaseID]requester{}, stuck: map[core.CallID]bool{}, drains: map[core.CallID]bool{},
		openLow: map[core.CallID]core.Instant{}, slotCalls: map[core.CallID]core.Instant{}, unfitFrom: map[core.CallID]core.Instant{}, unfitFor: map[core.CallID]core.Instant{},
	}
}

type snap struct {
	kinds   map[core.LeaseID]string
	holders map[core.LeaseID][]core.Holder
	shed    map[core.LeaseID]uint64
	calls   map[core.CallID]bool
	held    map[core.CallID]core.QuietHeld // each held quiet
	heads   map[core.CallID]core.Instant   // each waiting quiet's Head
	waits   map[core.CallID]core.ReqID     // each call's open still waiting
	parked  []core.CallID                  // execs waiting on memory to use their lease
}

func (o *oracle) snapshot() snap {
	sn := snap{kinds: map[core.LeaseID]string{}, holders: map[core.LeaseID][]core.Holder{}, shed: map[core.LeaseID]uint64{}, calls: map[core.CallID]bool{},
		held: map[core.CallID]core.QuietHeld{}, heads: map[core.CallID]core.Instant{}, waits: maps.Clone(o.s.st.CallWaits), parked: slices.Clone(o.s.st.Parked)}
	for id, c := range o.s.st.Calls {
		sn.calls[id] = true
		switch a := c.Admission.(type) {
		case core.QuietHeld:
			sn.held[id] = a
		case core.QuietWaiting:
			sn.heads[id] = a.Head
		case core.Light:
		}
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
				case core.Deleting, core.Removing:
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
		if now == "shed" && o.idle(l.ID) && !stopsAdded(effs, l.ID) { // an added proc whose start ended after the shed is stopped by this step's effects (seed 7184)
			for _, pid := range sortedPids(s.w.procs) {
				// an exec's command whose call's stop failed waits for that stop's retry
				if p := s.w.procs[pid]; p.lease == l.ID && !p.foreign && !o.stuck[execCall(p.step)] {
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
	o.slots(in)
	o.floor(in, effs, before)
	o.admission(in, effs, before)
	if e, ok := in.(core.End); ok {
		o.ended(e.Call)
	}
}

// stopsLeftNothing checks a stop's completion: a proc step or added proc the
// core now reads stopped by the lease, nothing left (ByLease), has no live
// member (L1), nor does a job step its stop left reading never started.
// Otherwise needsStop trusts it, and nothing ever stops what runs.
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
			case core.Job:
				// a launcher's stop reads it never started: what it left runs no more
				if _, ok := l.Runs[in.Index].(core.NotYet); ok {
					if ms := s.w.members(l.ID, name); len(ms) > 0 {
						s.violate("L1", "%s's %s reads stopped by the lease, but pid %d of it runs", l.ID, name, ms[0].pid)
					}
				}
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
		// a proc or job step the core now reads deleted (NotYet while
		// Deleting) has no live member: RemoveLease's lease-wide kill would
		// mask it, and the SysV ids only this step's delete reclaims would
		// be forgotten
		if l := s.st.Leases[in.ID]; l != nil && in.Index >= 0 && in.Index < len(l.Runs) {
			if _, gone := l.Runs[in.Index].(core.NotYet); !gone {
				break
			}
			name := l.Plan.Steps[in.Index].StepName()
			switch l.Plan.Steps[in.Index].(type) {
			case core.Proc, core.Job:
				if ms := s.w.members(l.ID, name); len(ms) > 0 {
					s.violate("L1", "%s's %s reads deleted, but pid %d of it runs", l.ID, name, ms[0].pid)
				}
			default: // an object a crash cut is destroyed lease-wide, at RemoveLease, by its label
			}
		}
	case core.Removed:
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
			if c := s.calls[in.Call]; p.call == in.Call && (c == nil || p != c.proc) || p.step == core.ExecStep(in.Call) {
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
				if !core.IsDeleting(d.State) {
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
		if !core.IsDeleting(l.State) {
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

// quiet checks I22, that no run with no owner is queued or held for quiet,
// and I15: nothing inside a running call's tree waits on
// admission.
func (o *oracle) quiet() {
	st := o.s.st
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		switch c := st.Calls[id]; c.Admission.(type) {
		case core.QuietWaiting, core.QuietHeld:
			if c.Owner.IsZero() && !o.inRunningTree(c) { // inside a running tree it is I15's
				o.s.violate("I22", "quiet %s has no owner: a run no agent owns was queued for quiet (%T)", id, c.Admission)
				return
			}
		case core.Light:
		}
	}
	for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
		c := st.Calls[id]
		if c == nil || c.Exec != "" {
			continue // an exec waits for its lease, not for admission
		}
		if c.Slot != nil && c.Slot.Held == 0 && !o.holdsThrough(c) && o.slotFull(c) {
			continue // it waits for a named slot as many other trees hold as it holds (I23), not for admission
		}
		for a, i := st.Calls[c.Admitted], 0; a != nil && i < 64; a, i = st.Calls[a.Admitted], i+1 {
			if core.Running(st, a) {
				o.s.violate("I15", "call %s waits on admission inside running call %s's tree", id, a.ID)
				return
			}
		}
	}
}

// stopsAdded: effs stop an added proc of lease id. The checks here run
// before a step's effects are queued, so the executor is idle while the
// stop of a proc that came up after its lease shed is still among them.
func stopsAdded(effs []core.Effect, id core.LeaseID) bool {
	for _, e := range effs {
		if st, ok := e.(core.StopAdded); ok && st.ID == id {
			return true
		}
	}
	return false
}

// slots checks I23 after every step: no more trees hold a named slot
// than the least size its holders were told; a call takes a slot through
// a holder only from inside that holder's tree, and otherwise only when
// no run that opened before it waits for the slot, unless the taker is
// work inside a running tree and the waiter is not; and no call holds a
// slot once its owner was read Ended fresh, nor waits for one once its
// owner was read Ended. That a call is let in only holding its slot is
// checked as its answer arrives (runCall). It keys trees by the core's
// Via, which the grant check holds to the call's own ancestry.
func (o *oracle) slots(in core.Input) {
	st := o.s.st
	byName := map[string][]*core.Call{} // one per tree that holds it
	trees := map[string]bool{}
	now := map[core.CallID]core.Instant{}
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		c := st.Calls[id]
		if c.Slot == nil {
			continue
		}
		now[id] = c.Slot.Held
		if k := treeKey(c); c.Slot.Held != 0 && !trees[k] {
			trees[k] = true // work a holder let in is its tree's, even past its end
			byName[c.Slot.Name] = append(byName[c.Slot.Name], c)
		}
		if was, seen := o.slotCalls[id]; c.Slot.Held != 0 && (!seen || was == 0) {
			if !o.grantOK(c) {
				return
			}
		}
		if a, ok := st.Answers[c.Owner]; ok && !c.Owner.IsZero() && !strings.HasPrefix(c.Owner.String(), "call:") && a.Known && a.Phase == core.Ended && (a.Fresh || c.Slot.Held == 0) {
			o.s.violate("I23", "call %s holds or waits for slot %s, but its owner %s was read Ended in batch %d (fresh %v)", id, c.Slot.Name, c.Owner, a.Batch, a.Fresh)
			return
		}
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		hs := byName[name]
		size := hs[0].Slot.Size
		for _, h := range hs {
			size = min(size, h.Slot.Size)
		}
		if len(hs) > size {
			var ids []string
			for _, h := range hs {
				ids = append(ids, fmt.Sprintf("%s (held %d, in %s, via %s)", h.ID, h.Slot.Held, h.Admitted, h.Slot.Via))
			}
			o.s.violate("I23", "%d calls hold slot %s at once, of size %d: %s", len(hs), name, size, strings.Join(ids, ", "))
			return
		}
	}
	if _, answers := in.(core.Answers); answers {
		for id := range o.slotCalls {
			if _, open := now[id]; !open {
				o.s.Stats.SlotSettled++
			}
		}
	}
	o.slotCalls = now
}

func treeKey(c *core.Call) string {
	if c.Slot.Via != "" {
		return c.Slot.Name + " " + string(c.Slot.Via)
	}
	return c.Slot.Name + " " + string(c.ID)
}

// grantOK checks a slot c took in this step (I23).
func (o *oracle) grantOK(c *core.Call) bool {
	st := o.s.st
	if v := c.Slot.Via; v != "" {
		for a, i := st.Calls[c.Admitted], 0; a != nil && i < 64; a, i = st.Calls[a.Admitted], i+1 {
			if a.ID == v || a.Slot != nil && a.Slot.Name == c.Slot.Name && a.Slot.Held != 0 && a.Slot.Via == v {
				return true // the tree's root, or a call in it that holds the slot through it after a call between them ended
			}
		}
		o.s.violate("I23", "call %s took slot %s through %s, which is not in its tree", c.ID, c.Slot.Name, v)
		return false
	}
	for _, w := range o.slotWaiters(c.Slot.Name) {
		if w.Opened > c.Opened || w.Opened == c.Opened && w.ID > c.ID {
			continue
		}
		if o.inRunningTree(c) && !o.inRunningTree(w) {
			continue // work inside a running tree passes a run admission holds back (I15)
		}
		o.s.violate("I23", "call %s took slot %s ahead of %s, which opened before it and still waits", c.ID, c.Slot.Name, w.ID)
		return false
	}
	return true
}

// slotWaiters are the calls whose CLI waits for the slot name.
func (o *oracle) slotWaiters(name string) []*core.Call {
	st := o.s.st
	var out []*core.Call
	for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
		if w := st.Calls[id]; w != nil && w.Slot != nil && w.Slot.Name == name && w.Slot.Held == 0 {
			out = append(out, w)
		}
	}
	return out
}

// slotFull: as many trees hold the slot c waits for as the least size
// any of them, or c, was told.
func (o *oracle) slotFull(c *core.Call) bool {
	st := o.s.st
	size, trees := c.Slot.Size, map[string]bool{}
	for _, h := range st.Calls {
		if h.Slot != nil && h.Slot.Name == c.Slot.Name && h.Slot.Held != 0 {
			trees[treeKey(h)] = true
			size = min(size, h.Slot.Size)
		}
	}
	return len(trees) >= size
}

// slotBehind: a call that opened before c waits for the slot c waits for.
func (o *oracle) slotBehind(c *core.Call) bool {
	for _, w := range o.slotWaiters(c.Slot.Name) {
		if w.Opened < c.Opened || w.Opened == c.Opened && w.ID < c.ID {
			return true
		}
	}
	return false
}

// holdsThrough: a call c was started inside, at any depth, holds the slot
// c names.
func (o *oracle) holdsThrough(c *core.Call) bool {
	st := o.s.st
	for a, i := st.Calls[c.Admitted], 0; a != nil && i < 64; a, i = st.Calls[a.Admitted], i+1 {
		if a.Slot != nil && a.Slot.Name == c.Slot.Name && a.Slot.Held != 0 {
			return true
		}
	}
	return false
}

// admission checks I17 to I20 after every step (§4.4).
//
// I17: outside a drain and a hold, a light run waits only on the queue's
// head, in the window it opened in.
// I18: a quiet is held only once no run from outside its tree runs, no
// lease starts and no light run a hold kept back waits, and for at most
// QuietHoldMax; no light run from outside a running tree is let in beside
// it; the queue's head waits only while outside work runs.
// I19: quiet is held urgent first, then in the order calls opened, and a
// hold ends only with its call or at QuietHoldMax.
// I20: the queue's head, its clocks started once nothing held quiet,
// waits there at most QuietDrainAfter + QuietDrainMax while its CLI asks;
// from QuietDrainAfter on, and through the hold it then gets, no light run
// from outside a running tree is let in; and no light run waits past
// QuietDrainMax + QuietHoldMax from its open.
func (o *oracle) admission(in core.Input, effs []core.Effect, before snap) {
	s, st := o.s, o.s.st
	now := st.Now()
	var held *core.Call
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if _, ok := st.Calls[id].Admission.(core.QuietHeld); ok {
			if held != nil {
				s.violate("I18", "quiet %s and %s held at once", held.ID, id)
				return
			}
			held = st.Calls[id]
		}
	}
	var head *core.Call
	var headSince core.Instant // when head reached the head
	if len(st.Queue) > 0 {
		head = st.Calls[st.Queue[0]]
		w, _ := head.Admission.(core.QuietWaiting)
		headSince = w.Head
	}
	drain := head != nil && headSince != 0 && now >= headSince.Add(core.QuietDrainAfter) && now < headSince.Add(core.QuietDrainAfter+core.QuietDrainMax)

	// I17
	for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
		c := st.Calls[id]
		if c == nil || c.Exec != "" || o.inRunningTree(c) {
			continue // an exec waits for its lease; I15 covers a tree
		}
		if _, light := c.Admission.(core.Light); !light {
			continue
		}
		if c.Slot != nil && c.Slot.Held == 0 && (o.slotFull(c) || o.slotBehind(c)) {
			continue // it waits for its named slot, full or with a run ahead of it, which its holders and its --max bound (I23)
		}
		fits := o.memFits(c)
		o.timeUnfit(id, fits, now)
		if o.low {
			continue // it waits on memory, which only its --max bounds (I21)
		}
		if !fits {
			continue // it waits for its recorded peak to fit, which the running work's ends bound (I21)
		}
		if waited := now - c.Opened - o.lowSince(id) - o.unfitFor[id]; waited >= core.Instant(core.QuietDrainMax+core.QuietHoldMax)*1_000_000 {
			s.violate("I20", "light %s still waits on quiet %v after its open, past a drain and its hold, not counting its waits on memory", id, time.Duration(waited)*time.Microsecond)
			return
		}
		if drain || held != nil {
			continue // the bound above holds it: a hold lasts at most QuietHoldMax (I18), a drain and its hold QuietDrainMax + QuietHoldMax (I20)
		}
		if head == nil || c.Opened < headSince || now >= headSince.Add(core.LightWaitMax) {
			s.violate("I17", "light %s waits with no quiet held and no head in a window it opened in", id)
			return
		}
	}

	// I18: a light run that fits beside the quiet call holding it back runs
	if q := o.holdingBack(st, held, head, headSince, drain); q != nil {
		sp, b := o.spare(st, q), o.beside(st, q)
		for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
			c := st.Calls[id]
			if c == nil || c.Exec != "" || o.inRunningTree(c) || o.low || sp == 0 || !o.memFits(c) {
				continue
			}
			if _, light := c.Admission.(core.Light); !light || c.Slot != nil && c.Slot.Held == 0 {
				continue
			}
			if q == head && held == nil && !drain && c.Opened < headSince {
				continue // a hold kept it back: it is let in as the head is reached, which I17 checks
			}
			if b+expect(c) <= sp {
				s.violate("I18", "light %s waits though its %d milli-cores fit beside quiet %s, with %d of the %d its reserve leaves expected", id, expect(c), q.ID, b, sp)
				return
			}
		}
	}

	// I18
	if held != nil {
		h := held.Admission.(core.QuietHeld)
		if now >= h.Since.Add(core.QuietHoldMax) {
			s.violate("I18", "quiet %s held past QuietHoldMax, since %d", held.ID, h.Since)
			return
		}
		if _, ok := before.held[held.ID]; !ok {
			since := before.heads[held.ID]
			if since == 0 {
				since = now // it reached the head and was held in this step
			}
			for _, id := range slices.Sorted(maps.Keys(st.CallWaits)) {
				if h.Drained {
					break // a drain keeps them back, through the hold after it (I20)
				}
				c := st.Calls[id]
				if c == nil || c.Exec != "" || o.inRunningTree(c) || c.Opened >= since || !o.memFits(c) {
					continue // one waiting on its recorded peak does not hold the head back
				}
				if _, light := c.Admission.(core.Light); light {
					s.violate("I18", "quiet %s held while light %s, kept back before it reached the head, still waits", held.ID, id)
					return
				}
			}
			if sp := o.spare(st, held); sp > 0 {
				if b := o.beside(st, held); b > sp {
					s.violate("I18", "quiet %s held with %d milli-cores expected beside it, past the %d its reserve leaves", held.ID, b, sp)
					return
				}
			} else {
				for _, c := range slices.Sorted(maps.Keys(st.Calls)) {
					if o.runs(c) && o.outside(c, held.ID) {
						s.violate("I18", "quiet %s held while %s runs outside its tree", held.ID, c)
						return
					}
				}
				for _, l := range sortedLeases(st) {
					if core.IsStarting(l.State) {
						s.violate("I18", "quiet %s held while %s starts", held.ID, l.ID)
						return
					}
				}
			}
		}
		if let := o.let(in, effs, before); let > 0 {
			if sp := o.spare(st, held); sp == 0 {
				s.violate("I18", "%d light runs from outside any running tree let in beside quiet %s, which keeps the whole machine", let, held.ID)
				return
			} else if b := o.beside(st, held); b > sp {
				s.violate("I18", "%d light runs from outside any running tree let in beside quiet %s: %d milli-cores expected beside it, past the %d its reserve leaves", let, held.ID, b, sp)
				return
			}
		}
	} else if len(before.held) > 0 {
		s.Stats.KeptBack += o.let(in, effs, before)
	}
	// I20
	if drain {
		if let := o.let(in, effs, before); let > 0 && (o.spare(st, head) == 0 || o.beside(st, head) > o.spare(st, head)) {
			s.violate("I20", "%d light runs from outside any running tree let in during a drain, past what the head's reserve leaves", let)
			return
		}
	}
	if head != nil && headSince != 0 && now >= headSince.Add(core.QuietDrainAfter+core.QuietDrainMax) && asked(st, head.ID) && !o.low && o.memFits(head) {
		s.violate("I20", "quiet %s still waits at the head %v after it got there", head.ID, time.Duration(now-headSince)*time.Microsecond)
		return
	}
	if held != nil && head != nil && headSince != 0 {
		s.violate("I20", "quiet %s's clocks run at the head while %s holds quiet", head.ID, held.ID)
		return
	}
	if drain && !o.drains[head.ID] {
		o.drains[head.ID] = true
		s.Stats.Drains++
	}
	for _, e := range effs {
		if r, ok := e.(core.Reply); ok && r.Refusal != nil && strings.Contains(r.Refusal.Cause, "did not drain") {
			s.Stats.Undrained++
		}
	}
	if held != nil && held.Admission.(core.QuietHeld).Drained {
		if _, was := before.held[held.ID]; !was {
			s.Stats.DrainedHolds++
		}
	}

	if head != nil {
		if _, waiting := head.Admission.(core.QuietWaiting); !waiting {
			s.violate("I18", "%s is queued, held or light", head.ID)
			return
		}
		room := !o.outsideWork(st, head)
		if sp := o.spare(st, head); sp > 0 && o.beside(st, head) <= sp {
			room = true
		}
		if room && held == nil && !o.low && o.memFits(head) && !o.keptBack(st, head, headSince, drain) {
			s.violate("I18", "quiet %s waits at the head with room beside its reserve, no light run a hold kept back waiting, and memory above its floor", head.ID)
			return
		}
	}

	// I19
	for _, id := range slices.Sorted(maps.Keys(before.held)) {
		c := st.Calls[id]
		if c == nil {
			continue // it ended
		}
		switch a := c.Admission.(type) {
		case core.QuietHeld:
		case core.Light:
			if a.Lapsed == nil || now < a.Lapsed.Since.Add(core.QuietHoldMax) {
				s.violate("I19", "held quiet %s preempted", id)
				return
			}
			s.Stats.Lapses++
		case core.QuietWaiting:
			s.violate("I19", "held quiet %s queued again", id)
			return
		}
	}
	if held != nil {
		if _, was := before.held[held.ID]; !was {
			if urgentOf(held) {
				s.Stats.UrgentHolds++
			}
			for _, id := range st.Queue {
				if w := st.Calls[id]; precedes(w, held) {
					s.violate("I19", "quiet %s held while %s, ahead of it, waits", held.ID, id)
					return
				}
			}
		}
	}
}

// floor checks I21: while a reading is below the floor, and until one
// reaches the floor's resume level, no call from outside every running
// call's tree is let in: no open answered, no quiet held, no new exec let
// use its lease. An exec let in before the hold may start its command
// during it, as a run let in before it runs on; one a restart rebuilt
// re-attaches as it was.
func (o *oracle) floor(in core.Input, effs []core.Effect, before snap) {
	s, st := o.s, o.s.st
	now := st.Now()
	if m, ok := in.(core.Memory); ok {
		was := o.low
		switch {
		case m.Floor == 0:
			o.low = false
		case m.Avail < m.Floor:
			o.low = true
		case m.Avail >= m.Floor+m.Floor/4:
			o.low = false
		}
		switch {
		case o.low && !was:
			o.lowFrom = now
		case !o.low && was:
			o.lowBefore += now - o.lowFrom
		}
	}
	if op, ok := in.(core.Open); ok && !before.calls[op.Call.ID] {
		o.openLow[op.Call.ID] = o.lowClock(now)
	}
	if !o.fitted(in, effs, before) {
		return
	}
	if !o.low {
		return
	}
	s.Stats.LowSteps++
	waits := before.waits
	if op, ok := in.(core.Open); ok && !before.calls[op.Call.ID] {
		waits = maps.Clone(waits)
		waits[op.Call.ID] = op.Req // a new call; a re-attaching one was let in before, or waited
	}
	if op, ok := in.(core.Open); ok && op.Call.Exec != "" && !before.calls[op.Call.ID] {
		if c := st.Calls[op.Call.ID]; c != nil && asked(st, c.ID) && !o.inRunningTree(c) && !slices.Contains(st.Parked, c.ID) {
			s.violate("I21", "exec %s from outside any running tree opened with memory below its floor (%s) and was not held", c.ID, core.GiB(st.Mem.Avail))
			return
		}
	}
	for _, id := range before.parked {
		if c := st.Calls[id]; c != nil && asked(st, id) && !slices.Contains(st.Parked, id) {
			s.violate("I21", "exec %s let go to its lease with memory below its floor (%s)", id, core.GiB(st.Mem.Avail))
			return
		}
	}
	for _, e := range effs {
		r, ok := e.(core.Reply)
		if !ok || r.Refusal != nil {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(waits)) {
			if c := st.Calls[id]; waits[id] == r.Req && c != nil && c.Exec == "" && !o.inRunningTree(c) {
				s.violate("I21", "call %s from outside any running tree let in with memory below its floor (%s)", id, core.GiB(st.Mem.Avail))
				return
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if _, held := st.Calls[id].Admission.(core.QuietHeld); held {
			if _, was := before.held[id]; !was {
				s.violate("I21", "quiet %s held with memory below its floor (%s)", id, core.GiB(st.Mem.Avail))
				return
			}
		}
	}
	for id := range waits {
		if c := st.Calls[id]; c != nil && !o.inRunningTree(c) && asked(st, id) {
			s.Stats.MemoryWaits++
			break
		}
	}
}

// memFits: c's recorded peak fits in what is available above the floor
// once each running call from outside every running tree takes the rest of
// its own recorded peak (I21). A call with no recorded peak fits, and so
// does any while nothing running is expected to take more.
func (o *oracle) memFits(c *core.Call) bool {
	st := o.s.st
	if st.Mem.Floor == 0 || c.Mem <= 0 {
		return true
	}
	p := o.pending(func(r *core.Call) bool {
		switch r.Admission.(type) {
		case core.QuietHeld:
			return true
		case core.Light:
			return !asked(st, r.ID)
		case core.QuietWaiting:
		}
		return false
	})
	return p == 0 || st.Mem.Avail-p-c.Mem >= st.Mem.Floor
}

// pending is what the calls ran picks, from outside every running tree,
// are still expected to take: each one's recorded peak less what it holds.
func (o *oracle) pending(ran func(*core.Call) bool) core.Bytes {
	st := o.s.st
	var p core.Bytes
	for _, r := range st.Calls {
		if r.Mem > 0 && ran(r) && !o.inRunningTree(r) {
			if more := r.Mem - st.Mem.Used[r.ID]; more > 0 {
				p += more
			}
		}
	}
	return p
}

// fitted checks I21 by recorded use: the calls from outside every running
// tree let in this step, light runs answered and quiet calls held, had
// their recorded peaks fit, together, beside the rest of the peaks of the
// calls already running before the step, unless nothing was expected of
// any of them but the last one's.
func (o *oracle) fitted(in core.Input, effs []core.Effect, before snap) bool {
	s, st := o.s, o.s.st
	if st.Mem.Floor == 0 {
		return true
	}
	var asks core.CallID
	if op, ok := in.(core.Open); ok {
		asks = op.Call.ID // a call that opens again waits again: its command is not running
	}
	p := o.pending(func(r *core.Call) bool {
		if _, held := before.held[r.ID]; held {
			return true
		}
		_, light := r.Admission.(core.Light)
		_, waited := before.waits[r.ID]
		_, queued := before.heads[r.ID]
		return light && before.calls[r.ID] && !waited && !queued && r.ID != asks
	})
	// let: the calls from outside every running tree this step let in with a
	// recorded peak, light runs answered and quiet calls newly held
	var let []*core.Call
	waits := before.waits
	if op, ok := in.(core.Open); ok && !before.calls[op.Call.ID] {
		waits = maps.Clone(waits)
		waits[op.Call.ID] = op.Req
	}
	for _, e := range effs {
		r, ok := e.(core.Reply)
		if !ok || r.Refusal != nil {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(waits)) {
			if c := st.Calls[id]; waits[id] == r.Req && c != nil && c.Exec == "" && c.Mem > 0 && !o.inRunningTree(c) {
				if _, light := c.Admission.(core.Light); light {
					let = append(let, c)
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		c := st.Calls[id]
		if _, held := c.Admission.(core.QuietHeld); held && c.Mem > 0 && !o.inRunningTree(c) {
			if _, was := before.held[id]; !was {
				let = append(let, c)
			}
		}
	}
	// Whatever order the core took them in, the last it let in saw the rest
	// of them as running: if anything was expected of them or of the work
	// before, all of them together must fit.
	var sum, most core.Bytes
	for _, c := range let {
		more := max(0, c.Mem-st.Mem.Used[c.ID])
		sum += more
		most = max(most, more)
	}
	if len(let) > 0 && p+sum-most > 0 && st.Mem.Avail-p-sum < st.Mem.Floor {
		ids := make([]core.CallID, len(let))
		for i, c := range let {
			ids[i] = c.ID
		}
		s.violate("I21", "%v let in with recorded peaks of %s more past what is free: %s available, floor %s, %s more expected of the work running before", ids, core.GiB(sum), core.GiB(st.Mem.Avail), core.GiB(st.Mem.Floor), core.GiB(p))
		return false
	}
	return true
}

// timeUnfit keeps the time call id has waited for its recorded peak to
// fit, from what the oracle read at each step, which only an input moves.
func (o *oracle) timeUnfit(id core.CallID, fits bool, now core.Instant) {
	from, waiting := o.unfitFrom[id]
	switch {
	case !fits && !waiting:
		o.unfitFrom[id] = now
		o.s.Stats.PeakWaits++
	case fits && waiting:
		o.unfitFor[id] += now - from
		delete(o.unfitFrom, id)
	}
}

// lowClock is the time spent low up to now.
func (o *oracle) lowClock(now core.Instant) core.Instant {
	if o.low {
		return o.lowBefore + now - o.lowFrom
	}
	return o.lowBefore
}

// lowSince is the time spent low since call id opened: an upper bound on
// its wait on memory.
func (o *oracle) lowSince(id core.CallID) core.Instant {
	return o.lowClock(o.s.st.Now()) - o.openLow[id]
}

// asked: call id's CLI waits on its open's answer.
func asked(st *core.State, id core.CallID) bool {
	_, ok := st.CallWaits[id]
	return ok
}

// let counts the light runs this step let in from outside any running
// tree: a call whose open waited, or opened in this step, and was answered.
func (o *oracle) let(in core.Input, effs []core.Effect, before snap) int {
	st := o.s.st
	let := 0
	waits := before.waits
	if op, ok := in.(core.Open); ok { // a new call, or one re-attaching
		waits = maps.Clone(waits)
		waits[op.Call.ID] = op.Req
	}
	for _, e := range effs {
		r, ok := e.(core.Reply)
		if !ok || r.Refusal != nil {
			continue
		}
		for id, req := range waits {
			c := st.Calls[id]
			if req != r.Req || c == nil || c.Exec != "" || o.inRunningTree(c) {
				continue
			}
			if _, light := c.Admission.(core.Light); light {
				let++
			}
		}
	}
	return let
}

// precedes: quiet call a goes ahead of b, urgent first, then in the order
// they opened.
func precedes(a, b *core.Call) bool {
	ua, ub := urgentOf(a), urgentOf(b)
	if ua != ub {
		return ua
	}
	if a.Opened != b.Opened {
		return a.Opened < b.Opened
	}
	return a.ID < b.ID
}

func urgentOf(c *core.Call) bool {
	switch a := c.Admission.(type) {
	case core.QuietWaiting:
		return a.Urgent != ""
	case core.QuietHeld:
		return a.Urgent != ""
	case core.Light:
	}
	return false
}

// inRunningTree: some call c was started inside is running.
func (o *oracle) inRunningTree(c *core.Call) bool {
	st := o.s.st
	for a, i := st.Calls[c.Admitted], 0; a != nil && i < 64; a, i = st.Calls[a.Admitted], i+1 {
		if core.Running(st, a) {
			return true
		}
	}
	return false
}

// runs: run c's open was answered and its CLI lives. A call the core
// rebuilt at a restart reads as running until its CLI re-attaches; this is
// what the CLI was told.
func (o *oracle) runs(id core.CallID) bool {
	c := o.s.calls[id]
	return c != nil && c.in && c.proc.alive && o.s.st.Calls[id].Exec == ""
}

// outside: call c is from outside root's tree. A call whose parent ended
// is that parent's work, stopping with its mark: never outside.
func (o *oracle) outside(c, root core.CallID) bool {
	st := o.s.st
	for i := 0; i < 64; i++ {
		if c == root {
			return false
		}
		x := st.Calls[c]
		if x == nil {
			return false
		}
		if x.Admitted == "" {
			return true
		}
		c = x.Admitted
	}
	return false
}

// spare is what quiet call q leaves to the work from outside its tree
// (I18): the machine's cores, less what q's work used when it last ran,
// rounded up to whole cores, and one core more; none when q keeps the whole
// machine: --alone, work never recorded, or cores never read.
func (o *oracle) spare(st *core.State, q *core.Call) core.Milli {
	alone := false
	switch a := q.Admission.(type) {
	case core.QuietWaiting:
		alone = a.Alone
	case core.QuietHeld:
		alone = a.Alone
	case core.Light:
	}
	all := core.Milli(st.Mem.Cores) * 1000
	if alone || q.CPU <= 0 || all <= 0 {
		return 0
	}
	return max(0, all-(q.CPU+999)/1000*1000-1000)
}

// beside is the use expected of the work from outside q's tree: each run
// from outside every running tree at its recorded use, one core when it
// has none, and one core for each lease starting outside q's tree.
func (o *oracle) beside(st *core.State, q *core.Call) core.Milli {
	var sum core.Milli
	for _, c := range st.Calls {
		if core.Running(st, c) && !core.InTree(st, c, q.ID) && !o.inRunningTree(c) {
			sum += expect(c)
		}
	}
	for _, l := range st.Leases {
		if core.IsStarting(l.State) && !core.LeaseInTree(st, l, q.ID) {
			sum += 1000
		}
	}
	return sum
}

func expect(c *core.Call) core.Milli {
	if c.CPU > 0 {
		return c.CPU
	}
	return 1000
}

// holdingBack is the quiet call whose reserve decides whether a light run
// from outside every running tree runs now: the hold, or the head while
// the machine drains for it or in its window; nil when none does.
func (o *oracle) holdingBack(st *core.State, held, head *core.Call, headSince core.Instant, drain bool) *core.Call {
	switch {
	case drain:
		return head
	case held != nil:
		return held
	case head != nil && headSince != 0 && st.Now() < headSince.Add(core.LightWaitMax):
		return head
	}
	return nil
}

// keptBack: a light run from outside every running tree, opened before
// head reached the head, still waits outside a drain: a hold kept it
// back, and it runs before the head is held (I18).
func (o *oracle) keptBack(st *core.State, head *core.Call, headSince core.Instant, drain bool) bool {
	if drain {
		return false
	}
	for id := range st.CallWaits {
		c := st.Calls[id]
		if c == nil || c.Exec != "" || c.Opened >= headSince || o.inRunningTree(c) || !o.memFits(c) {
			continue
		}
		if _, light := c.Admission.(core.Light); light {
			return true
		}
	}
	return false
}

// outsideWork: a call runs, or a lease starts, from outside head's tree.
func (o *oracle) outsideWork(st *core.State, head *core.Call) bool {
	for _, c := range st.Calls {
		if core.Running(st, c) && !core.InTree(st, c, head.ID) {
			return true
		}
	}
	for _, l := range st.Leases {
		if core.IsStarting(l.State) {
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
		if c == (core.ClaimedByCall{ID: id}) {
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
				case core.Shed, core.Deleting, core.Removing:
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
	if len(e.Env) == 0 || e.Env[0].Key != "PATH" || e.Env[0].Value.String() != l.Plan.PATH {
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
	// the oracle's own statement of "a lease it needs": its need steps' and
	// its client's needs' children, at any depth (core.NeedClosure is the code's)
	closure := map[core.LeaseID]bool{l.ID: true}
	for changed := true; changed; {
		changed = false
		for id := range closure {
			if x := s.st.Leases[id]; x != nil {
				runs := slices.Clone(x.Runs)
				for _, a := range x.Added {
					runs = append(runs, a.Run)
				}
				for _, run := range runs {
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
		v := e.Value.String()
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
	if o.low { // a restart forgets the floor's hold: the next reading decides by the floor alone (I21)
		o.lowBefore += o.s.now - o.lowFrom
		o.low = false
	}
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

// execCall is the call an exec's step runs for; "" for any other step.
func execCall(step string) core.CallID {
	c, _ := core.ExecCall(step)
	return c
}
