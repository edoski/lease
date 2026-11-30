// Package dst is lease's deterministic simulation: the real core reducer,
// driven by a seeded schedule against a fake platform, fake drivers, fake
// clients and fake owner sources, with every invariant checked after every
// step (docs/design.md §3).
package dst

import (
	"container/heap"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
)

const (
	ms  core.Instant = 1000
	sec core.Instant = 1000 * ms
)

type event struct {
	at     core.Instant
	seq    uint64
	gen    uint64 // daemon generation; 0: survives crashes
	fn     func()
	daemon bool
}

type events []*event

func (q events) Len() int { return len(q) }
func (q events) Less(i, j int) bool {
	if q[i].at != q[j].at {
		return q[i].at < q[j].at
	}
	return q[i].seq < q[j].seq
}
func (q events) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *events) Push(x any)   { *q = append(*q, x.(*event)) }
func (q *events) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

// item is one queued effect of a lease, with what the oracle needs about it.
type item struct {
	e        core.Effect
	uses     int    // the lease's use count when it was issued (I4)
	durable  int    // the journal length that must be on disk before it runs (I1)
	issuedIn string // the lease's state kind when it was issued
	issuedAt core.Instant
}

type queue struct {
	items  []item
	flight *item
	begun  bool
}

type rec struct {
	lease *core.Lease
	call  *core.Call
	tomb  core.LeaseID
	ctomb core.CallID
}

// Sim is one seeded run.
type Sim struct {
	Seed   uint64
	rng    *rand.Rand
	now    core.Instant
	seq    uint64
	q      events
	gen    uint64
	st     *core.State // nil while the daemon is down
	w      *World
	queues map[core.Queue]*queue

	journal []rec
	durable int

	o      *oracle
	cfg    Config
	src    string // the run's lease.toml
	events int

	inReduce      bool
	launcherWaits map[core.LeaseID]core.Instant // a launcher's start waiting on its own spawn
	lastRec       map[core.LeaseID]int          // the journal index of each lease's last record

	owners  map[core.OwnerURI]*owner
	reqs    map[core.ReqID]*req
	nextReq core.ReqID
	calls   map[core.CallID]*cli
	file    *core.RecipeFile
	trace   []string
	err     error

	// faults in play
	misreadUntil core.Instant
	sourceDead   bool
	onReduce     func(in core.Input) // scripted schedules watch here
}

// Config shapes one run.
type Config struct {
	Actions int  // agent and fault actions before the quiet phase
	Faults  bool // inject faults beyond the teardown and misread schedules
	Crashes bool
	Trace   bool
}

func New(seed uint64, cfg Config) *Sim {
	s := &Sim{
		Seed: seed, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), cfg: cfg,
		queues: map[core.Queue]*queue{}, owners: map[core.OwnerURI]*owner{},
		reqs: map[core.ReqID]*req{}, calls: map[core.CallID]*cli{},
	}
	s.w = newWorld(s)
	s.launcherWaits = map[core.LeaseID]core.Instant{}
	s.lastRec = map[core.LeaseID]int{}
	s.o = newOracle(s)
	s.st = core.NewState()
	s.gen = 1
	return s
}

func (s *Sim) at(d core.Instant, daemon bool, fn func()) {
	s.seq++
	e := &event{at: s.now + d, seq: s.seq, fn: fn, daemon: daemon}
	if daemon {
		e.gen = s.gen
	}
	heap.Push(&s.q, e)
}

// step runs the next event; false when none is left.
func (s *Sim) step() bool {
	for s.q.Len() > 0 && s.err == nil {
		e := heap.Pop(&s.q).(*event)
		if e.daemon && (e.gen != s.gen || s.st == nil) {
			continue
		}
		s.now = e.at
		e.fn()
		if s.err == nil {
			s.o.always()
		}
		return true
	}
	return false
}

func (s *Sim) logf(format string, a ...any) {
	if s.cfg.Trace {
		s.trace = append(s.trace, fmt.Sprintf("%8.3fs ", float64(s.now)/float64(sec))+fmt.Sprintf(format, a...))
	}
}

func (s *Sim) violate(inv, format string, a ...any) {
	if s.err == nil {
		s.err = fmt.Errorf("seed %d t=%.3fs %s: %s", s.Seed, float64(s.now)/float64(sec), inv, fmt.Sprintf(format, a...))
	}
}

func (s *Sim) Err() error { return s.err }

func (s *Sim) Trace() string { return strings.Join(s.trace, "\n") }

func (s *Sim) leaseByKey(k core.Key) (core.LeaseID, bool) {
	if s.st == nil {
		return "", false
	}
	for _, l := range sortedLeases(s.st) {
		if l.Key == k {
			return l.ID, true
		}
	}
	return "", false
}

// ---------- the daemon ----------

// deliver runs one input through the reducer and executes what it returns.
func (s *Sim) deliver(in core.Input) {
	if s.st == nil || s.err != nil {
		return
	}
	if s.inReduce {
		panic("dst: an input delivered inside another input's step")
	}
	s.inReduce = true
	defer func() { s.inReduce = false }()
	before := s.o.snapshot()
	effs := core.Reduce(s.st, in)
	s.logf("in %T %s", in, brief(in))
	if s.cfg.Trace {
		for _, l := range sortedLeases(s.st) {
			if before.kinds[l.ID] != kindOf(l.State) {
				s.logf("   %s %s -> %s holds=%d want=%d", l.ID, before.kinds[l.ID], kindOf(l.State), len(l.Holds), core.Want(s.st, l))
			}
		}
	}
	s.o.noteUses(in, effs) // before the effects are queued with the count
	s.run(effs, in)
	if o, ok := in.(core.Open); ok {
		// the daemon watches the call's CLI; a watch on a dead process fires at once
		if c := s.calls[o.Call.ID]; c != nil && !c.proc.alive {
			s.at(0, true, func() { s.deliver(core.End{Call: c.id}) })
		}
	}
	s.o.afterReduce(in, effs, before)
	if s.onReduce != nil && s.err == nil {
		s.onReduce(in)
	}
}

func (s *Sim) run(effs []core.Effect, in core.Input) {
	last := map[core.LeaseID]int{}
	for _, e := range effs {
		switch e := e.(type) {
		case core.JournalLease:
			l := e.Lease
			s.journal = append(s.journal, rec{lease: &l})
			last[l.ID] = len(s.journal)
			s.lastRec[l.ID] = len(s.journal)
			if e.Sync {
				s.durable = len(s.journal)
			}
		case core.JournalCall:
			c := e.Call
			s.journal = append(s.journal, rec{call: &c})
		case core.Tombstone:
			s.journal = append(s.journal, rec{tomb: e.Lease, ctomb: e.Call})
		case core.Reply:
			s.replied(e)
		case core.AskOwners:
			s.ask(e)
		default:
			qk := core.QueueOf(e)
			if qk == (core.Queue{}) {
				s.at(s.dur(1, 5), true, func() { s.exec(item{e: e}) })
				continue
			}
			id := qk.Lease
			kind := ""
			if l := s.st.Leases[id]; l != nil {
				kind = kindOf(l.State)
			}
			q := s.queues[qk]
			if q == nil {
				q = &queue{}
				s.queues[qk] = q
			}
			it := item{e: e, durable: last[id], issuedIn: kind, issuedAt: s.now, uses: s.o.uses[id]}
			q.items = append(q.items, it)
			s.pump(qk)
		}
	}
}

func (s *Sim) dur(lo, hi int) core.Instant {
	return core.Instant(lo+s.rng.IntN(hi-lo+1)) * ms
}

// pump starts the head of a queue once nothing of it is in flight.
func (s *Sim) pump(id core.Queue) {
	q := s.queues[id]
	if q == nil || q.flight != nil || len(q.items) == 0 {
		return
	}
	it := q.items[0]
	q.items = q.items[1:]
	q.flight, q.begun = &it, false
	s.at(s.dur(0, 3), true, func() { s.begin(id, it) })
}

func (s *Sim) begin(id core.Queue, it item) {
	if core.Stale(s.st, it.e) {
		s.logf("drop %T", it.e)
		s.finish(id, core.Dropped{Effect: it.e})
		return
	}
	if q := s.queues[id]; q != nil {
		q.begun = true
	}
	s.o.begin(it)
	s.exec(it)
}

// finish completes the in-flight effect of a queue and starts the next.
func (s *Sim) finish(id core.Queue, in core.Input) {
	if q := s.queues[id]; q != nil {
		q.flight = nil
	}
	s.deliver(in)
	s.pump(id)
}

// crash kills the daemon between two effects: in-flight effects are lost,
// the journal survives in the page cache, the world runs on.
func (s *Sim) crash() {
	if s.st == nil {
		return
	}
	s.logf("crash")
	s.st = nil
	s.gen++
	s.queues = map[core.Queue]*queue{}
	s.launcherWaits = map[core.LeaseID]core.Instant{}
	s.o.flights = map[core.LeaseID]flight{}
	s.at(s.dur(5, 200), false, s.restart)
}

func (s *Sim) restart() {
	leases, calls := s.replay()
	obs := core.Observed{Alive: map[core.ProcHandle]bool{}, CLIs: map[core.CallID]bool{}}
	for _, l := range leases {
		for _, run := range l.Runs {
			if up, ok := run.(core.ProcUp); ok {
				obs.Alive[up.H] = s.w.same(up.H)
			}
		}
		for _, a := range l.Added {
			if up, ok := a.Run.(core.ProcUp); ok {
				obs.Alive[up.H] = s.w.same(up.H)
			}
		}
	}
	for _, c := range calls {
		cl := s.calls[c.ID]
		obs.CLIs[c.ID] = cl != nil && cl.proc.alive
	}
	st, effs := core.Recover(leases, calls, obs)
	s.st = st
	s.logf("restart: %d leases, %d calls", len(leases), len(calls))
	s.o.restarted(leases, obs, effs)
	s.run(effs, nil)
	s.o.afterRecover()
	// CLIs that were waiting retry; calls re-attach.
	for _, id := range sortedReqs(s.reqs) {
		r := s.reqs[id]
		if r.retry != nil {
			delete(s.reqs, id)
			r.retry()
		}
	}
}

// replay is the redo log: the last record per id, tombstones remove.
func (s *Sim) replay() ([]core.Lease, []core.Call) {
	ls := map[core.LeaseID]core.Lease{}
	cs := map[core.CallID]core.Call{}
	for _, r := range s.journal {
		switch {
		case r.lease != nil:
			ls[r.lease.ID] = r.lease.Clone()
		case r.call != nil:
			cs[r.call.ID] = r.call.Clone()
		case r.tomb != "":
			delete(ls, r.tomb)
		case r.ctomb != "":
			delete(cs, r.ctomb)
		}
	}
	var leases []core.Lease
	for _, id := range sortedKeys(toStr(ls)) {
		leases = append(leases, ls[core.LeaseID(id)])
	}
	var calls []core.Call
	for _, id := range sortedKeys(toStrC(cs)) {
		calls = append(calls, cs[core.CallID(id)])
	}
	return leases, calls
}

func toStr(m map[core.LeaseID]core.Lease) map[string]bool {
	o := map[string]bool{}
	for k := range m {
		o[string(k)] = true
	}
	return o
}

func toStrC(m map[core.CallID]core.Call) map[string]bool {
	o := map[string]bool{}
	for k := range m {
		o[string(k)] = true
	}
	return o
}

func sortedReqs(m map[core.ReqID]*req) []core.ReqID {
	ks := make([]core.ReqID, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func kindOf(st core.LeaseState) string {
	switch st := st.(type) {
	case core.Starting:
		return fmt.Sprintf("starting%d", st.Next)
	case core.Ready:
		return "ready"
	case core.Degraded:
		return "degraded"
	case core.Failed:
		return "failed"
	case core.Shedding:
		if st.Resume {
			return fmt.Sprintf("shedding%d-resume", st.Next)
		}
		return fmt.Sprintf("shedding%d", st.Next)
	case core.Shed:
		return "shed"
	case core.Deleting:
		return fmt.Sprintf("deleting%d", st.Next)
	}
	return "?"
}

func brief(in core.Input) string {
	switch in := in.(type) {
	case core.Get:
		return fmt.Sprintf("%s %s req=%d", in.Owner, in.Name, in.Req)
	case core.Started:
		return fmt.Sprintf("%s #%d", in.ID, in.Index)
	case core.Stopped:
		return fmt.Sprintf("%s #%d", in.ID, in.Index)
	case core.Deleted:
		return fmt.Sprintf("%s #%d", in.ID, in.Index)
	case core.Answers:
		var parts []string
		for u, a := range in.Got {
			parts = append(parts, fmt.Sprintf("%s=%v/%v/%v", u, a.Phase, a.Known, a.Fresh))
		}
		slices.Sort(parts)
		return fmt.Sprintf("batch %d %v", in.Batch, parts)
	case core.Use:
		return fmt.Sprintf("%s by %s call %s req=%d", in.ID, in.Caller, in.Call, in.Req)
	case core.Open:
		return fmt.Sprintf("call %s exec %s quiet %v req=%d", in.Call.ID, in.Call.Exec, in.Quiet, in.Req)
	case core.End:
		return string(in.Call)
	case core.Exited:
		return fmt.Sprintf("%s %s", in.ID, in.Step)
	case core.StartFailed:
		return fmt.Sprintf("%s #%d %v", in.ID, in.Index, in.Cause)
	case core.Dropped:
		return fmt.Sprintf("%T %s", in.Effect, core.QueueOf(in.Effect).Lease)
	case core.Expired:
		return fmt.Sprintf("req=%d", in.Req)
	default:
		return ""
	}
}
