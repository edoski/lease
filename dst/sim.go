// Package dst is lease's deterministic simulation: the real core reducer,
// driven by a seeded schedule against a fake platform, fake drivers, fake
// clients and fake owner sources, with every invariant checked after every
// step (docs/design.md §3).
package dst

import (
	"container/heap"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/world"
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

// item is one effect the executor handed on, with what the oracle needs
// about it.
type item struct {
	e        core.Effect
	uses     int          // the lease's use count when it was issued (I4)
	durable  int          // the journal length that must be on disk before it runs (I1)
	issuedIn string       // the lease's state kind when it was issued
	issuedAt core.Instant // when it was issued
	done     func(core.Input)
}

// Sim is one seeded run.
type Sim struct {
	Seed  uint64
	rng   *rand.Rand
	now   core.Instant
	seq   uint64
	q     events
	gen   uint64
	x     *world.Executor // the real executor; nil while the daemon is down
	st    *core.State     // its state; nil while the daemon is down
	w     *World
	kinds *kind.Registry // the fake kinds (kinds.go)
	disk  *disk

	emitted, written int // records the reducer emitted and the journal took, since boot (I1)

	meta     map[uint64]item             // queued effects, by the executor's sequence number
	lastSeq  map[core.Queue]uint64       // the last effect each queue started, for its order
	replayed map[core.LeaseID]core.Lease // what the journal held at the last start
	flight   map[core.Queue]*item        // the effect each queue runs
	before   snap                        // the state before the next reduction
	crashes  int                         // crashes at the executor's crash points
	Stats    Stats

	o      *oracle
	cfg    Config
	src    string // the run's lease.toml
	events int

	launcherWaits map[core.LeaseID]core.Instant // a launcher's start waiting on its own spawn
	wakes         map[core.Instant]bool         // admission deadlines a Tick is scheduled for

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

// Stats counts the faults a run exercised.
type Stats struct {
	Crashes        int // daemon crashes, at crash points and between events
	CrashPoints    int // of them, inside the executor: mid-write, before an fsync, before an effect
	MachineCrashes int // power losses: unsynced bytes lost, every process dead
	TornBytes      int // bytes replay dropped as a record cut short
	Rebuilt        int // leases rebuilt from plan.json
	CallsFromMarks int // calls rebuilt from a mark with no record
	Fsyncs         int
	KillsFailed    int // stops and deletes whose kill failed, leaving the processes alive
	EngineFailed   int // object stops and destroys the engine refused, leaving the objects
	UrgentHolds    int // urgent quiet calls held
	KeptBack       int // light runs a hold kept back, let in as it ended
	Lapses         int // quiet holds lapsed at QuietHoldMax
	Drains         int // quiet heads the machine drained for
	DrainedHolds   int // holds that began in a drain
	Undrained      int // heads refused at the drain's end
	LowSteps       int // steps taken with memory below its floor
	MemoryWaits    int // of them, steps where a call from outside any running tree waited on memory
	PeakWaits      int // calls that waited for their recorded peak to fit (I21)
	NoOwnerQuiet   int // quiet runs with no owner, from outside every tree, refused (I22)
	SlotRuns       int // runs let in holding a named slot (I23)
	SlotSettled    int // slot runs ended by their owner's Ended read (I23)
}

func (a *Stats) Add(b Stats) {
	a.Crashes += b.Crashes
	a.CrashPoints += b.CrashPoints
	a.MachineCrashes += b.MachineCrashes
	a.TornBytes += b.TornBytes
	a.Rebuilt += b.Rebuilt
	a.CallsFromMarks += b.CallsFromMarks
	a.Fsyncs += b.Fsyncs
	a.KillsFailed += b.KillsFailed
	a.EngineFailed += b.EngineFailed
	a.UrgentHolds += b.UrgentHolds
	a.KeptBack += b.KeptBack
	a.Lapses += b.Lapses
	a.Drains += b.Drains
	a.DrainedHolds += b.DrainedHolds
	a.Undrained += b.Undrained
	a.LowSteps += b.LowSteps
	a.MemoryWaits += b.MemoryWaits
	a.PeakWaits += b.PeakWaits
	a.NoOwnerQuiet += b.NoOwnerQuiet
	a.SlotRuns += b.SlotRuns
	a.SlotSettled += b.SlotSettled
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
		owners: map[core.OwnerURI]*owner{},
		reqs:   map[core.ReqID]*req{}, calls: map[core.CallID]*cli{},
	}
	s.w = newWorld(s)
	s.w.mem = memTotal / 2
	s.kinds, _ = kind.New(fakePG{s}, fakeContainer{}) // two names: it cannot fail
	s.disk = &disk{s: s}
	s.launcherWaits = map[core.LeaseID]core.Instant{}
	s.wakes = map[core.Instant]bool{}
	s.o = newOracle(s)
	s.gen = 1
	s.boot()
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
	var id core.LeaseID // the first by ID, with nothing sorted
	for _, l := range s.st.Leases {
		if l.Key == k && (id == "" || l.ID < id) {
			id = l.ID
		}
	}
	return id, id != ""
}

// ---------- the daemon ----------

// crashed is the panic a crash point raises: the daemon dies there.
type crashed struct{}

// maxCrashPoints bounds the crashes taken at crash points in one run, so
// the run still goes quiet.
const maxCrashPoints = 6

// crashPoint: the daemon may die here, between two effects of the executor.
func (s *Sim) crashPoint() bool {
	if !s.cfg.Crashes || s.crashes >= maxCrashPoints || s.rng.IntN(400) != 0 {
		return false
	}
	s.crashes++
	s.Stats.CrashPoints++
	return true
}

// daemon runs one entry into the executor. A crash point inside it unwinds
// the executor, as the daemon's death would; an executor error is a bug.
func (s *Sim) daemon(fn func() error) {
	x := s.x
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crashed); !ok {
				panic(r)
			}
			s.crash()
		}
	}()
	if err := fn(); err != nil && s.x == x {
		s.violate("executor", "%v", err)
	}
}

// deliver hands one input to the executor.
func (s *Sim) deliver(in core.Input) {
	if s.x == nil || s.err != nil {
		return
	}
	s.daemon(func() error { return s.x.Deliver(in) })
}

// disk is the journal's file: what was written lives in the page cache and
// survives a daemon crash; only what was synced survives the machine's.
type disk struct {
	s       *Sim
	data    []byte
	durable int
	syncs   int
}

func (d *disk) Write(p []byte) (int, error) {
	if d.s.crashPoint() {
		n := d.s.rng.IntN(len(p)) // the daemon dies mid-write: a torn record
		d.data = append(d.data, p[:n]...)
		panic(crashed{})
	}
	d.data = append(d.data, p...)
	return len(p), nil
}

func (d *disk) Sync() error {
	if d.s.crashPoint() {
		panic(crashed{})
	}
	d.durable = len(d.data)
	d.syncs++
	d.s.Stats.Fsyncs++
	return nil
}

// boot starts the daemon: the journal replayed as journal.Open does, the
// executor made, the state rebuilt by its reconcile pass.
func (s *Sim) boot() {
	leases, calls, valid, err := journal.Replay(s.disk.data)
	if err != nil {
		s.violate("journal", "%v", err)
		return
	}
	s.Stats.TornBytes += len(s.disk.data) - valid
	s.disk.data = s.disk.data[:valid]
	s.disk.durable = min(s.disk.durable, valid)
	if valid > 0 && s.cfg.Crashes && s.rng.IntN(4) == 0 { // compacted at start, synced
		s.disk.data = journal.Compact(leases, calls)
		s.disk.durable = len(s.disk.data)
	}
	s.emitted, s.written = 0, 0
	s.x = world.New(records{journal.NewLog(s.disk, int64(len(s.disk.data))), s}, s.w, s,
		world.Observer{Reduced: s.Reduced, Executed: s.Executed, Queued: s.Queued, Recovered: s.Recovered})
	s.meta, s.flight, s.lastSeq = map[uint64]item{}, map[core.Queue]*item{}, map[core.Queue]uint64{}
	s.replayed = map[core.LeaseID]core.Lease{}
	for _, l := range leases {
		s.replayed[l.ID] = l.Clone()
	}
	x := s.x
	s.daemon(func() error { return x.Recover(leases, calls, s.w) })
}

// records is the daemon's journal, counting what it took.
type records struct {
	world.Journal
	s *Sim
}

func (r records) Append(recs []core.Effect, sync bool) error {
	err := r.Journal.Append(recs, sync)
	if err == nil {
		r.s.written += len(recs)
	}
	return err
}

// Run is the machine: one effect against the fake world.
func (s *Sim) Run(j world.Job, done func(core.Input)) {
	if s.crashPoint() {
		panic(crashed{})
	}
	if s.written < s.emitted {
		s.violate("I1", "%T handed on before %d records the reducer emitted were written", j.Effect, s.emitted-s.written)
	}
	q := core.QueueOf(j.Effect)
	it, queued := s.meta[j.Seq]
	delete(s.meta, j.Seq)
	if !queued {
		it = item{e: j.Effect}
	}
	x := s.x
	it.done = func(in core.Input) {
		if s.x != x {
			return
		}
		if queued {
			delete(s.flight, q)
		}
		s.daemon(func() error { done(in); return x.Err() })
	}
	if !queued {
		s.at(s.dur(1, 5), true, func() { s.exec(it) })
		return
	}
	// the executor's queue discipline: one effect at a time, in issue order,
	// none decided at an epoch that has moved
	if s.flight[q] != nil {
		s.violate("queue", "%T started on %v while %T runs", j.Effect, q, s.flight[q].e)
	}
	if j.Seq <= s.lastSeq[q] {
		s.violate("queue", "%T started on %v out of issue order", j.Effect, q)
	}
	if core.Stale(s.st, j.Effect) {
		s.violate("I4", "%T started on %v after its epoch moved", j.Effect, q)
	}
	s.lastSeq[q] = j.Seq
	s.flight[q] = &it
	s.o.begin(it)
	s.exec(it)
}

func (s *Sim) Reply(rep core.Reply) { s.replied(rep) }

func (s *Sim) Ask(a core.AskOwners) { s.ask(a) }

// Reduced, Executed, Queued and Recovered are the executor's observer.

func (s *Sim) Reduced(in core.Input, effs []core.Effect) {
	s.logf("in %T %s", in, brief(in))
	if s.cfg.Trace {
		for _, l := range sortedLeases(s.st) {
			if s.before.kinds[l.ID] != kindOf(l.State) {
				s.logf("   %s %s -> %s holds=%d want=%d", l.ID, s.before.kinds[l.ID], kindOf(l.State), len(l.Holds), core.Want(s.st, l))
			}
		}
	}
	// The reducer's decision is checked here, before its records and
	// effects, so a crash between them does not skip the check.
	for _, e := range effs {
		switch e.(type) {
		case core.JournalLease, core.JournalCall, core.Tombstone:
			s.emitted++
		default:
		}
	}
	s.o.noteUses(in, effs) // before the effects are queued with the count
	s.o.afterReduce(in, effs, s.before)
	s.before = s.o.snapshot()
}

func (s *Sim) Executed(in core.Input, effs []core.Effect) {
	if o, ok := in.(core.Open); ok {
		// the daemon watches the call's CLI; a watch on a dead process fires at once
		if c := s.calls[o.Call.ID]; c != nil && !c.proc.alive {
			s.at(0, true, func() { s.deliver(core.End{Call: c.id, Now: s.now}) })
		}
	}
	if s.onReduce != nil && s.err == nil {
		s.onReduce(in)
	}
	s.wake()
}

// wake is the daemon's admission timer: a Tick at the core's next
// deadline (§4.4).
func (s *Sim) wake() {
	if s.st == nil {
		return
	}
	at, ok := core.Deadline(s.st)
	if !ok || s.wakes[at] {
		return
	}
	s.wakes[at] = true
	s.at(max(0, at-s.now), true, func() { s.deliver(core.Tick{Now: s.now}) })
}

func (s *Sim) Queued(j world.Job) {
	id := core.QueueOf(j.Effect).Lease
	kind := ""
	if l := s.st.Leases[id]; l != nil {
		kind = kindOf(l.State)
	}
	s.meta[j.Seq] = item{e: j.Effect, durable: len(s.disk.data), issuedIn: kind, issuedAt: s.now, uses: s.o.uses[id]}
}

func (s *Sim) Recovered(r world.Recovery, effs []core.Effect) {
	s.st = s.x.State()
	s.logf("restart: %d leases (%d rebuilt from plan.json), %d calls", len(r.Leases), len(r.Rebuilt), len(r.Calls))
	s.Stats.Rebuilt += len(r.Rebuilt)
	s.Stats.CallsFromMarks += len(r.Marked)
	if len(r.Strays) > 0 {
		s.violate("L2", "leftovers with no record and no plan.json: %v", r.Strays)
	}
	for id := range s.o.deleting {
		l := s.st.Leases[id]
		if l == nil || strings.HasPrefix(kindOf(l.State), "deleting") {
			continue
		}
		if rec, ok := s.replayed[id]; ok && strings.HasPrefix(kindOf(rec.State), "deleting") {
			s.violate("I6", "%s was journaled deleting, and the restart made it %s", id, kindOf(l.State))
		}
		delete(s.o.deleting, id) // its commit never reached the disk, nor did anything after it
	}
	replayed := make([]core.Lease, 0, len(s.replayed))
	for _, id := range slices.Sorted(maps.Keys(replayedIDs(s.replayed))) {
		replayed = append(replayed, s.replayed[core.LeaseID(id)])
	}
	s.o.restarted(replayed, r.Observed, effs)
	s.before = s.o.snapshot()
}

func replayedIDs(m map[core.LeaseID]core.Lease) map[string]bool {
	o := map[string]bool{}
	for id := range m {
		o[string(id)] = true
	}
	return o
}

func (s *Sim) dur(lo, hi int) core.Instant {
	return core.Instant(lo+s.rng.IntN(hi-lo+1)) * ms
}

// crash kills the daemon between two effects: in-flight effects are lost,
// the journal survives in the page cache, the world runs on.
func (s *Sim) crash() {
	if s.x == nil {
		return
	}
	s.logf("crash")
	s.Stats.Crashes++
	s.down()
	s.at(s.dur(5, 200), false, s.restart)
}

// idleExit is the daemon exiting with nothing to supervise, and its next
// activation at once.
func (s *Sim) idleExit() {
	if s.x == nil {
		return
	}
	s.logf("idle exit")
	s.down()
	s.restart()
}

func (s *Sim) down() {
	s.x, s.st = nil, nil
	s.gen++
	s.meta, s.flight = map[uint64]item{}, map[core.Queue]*item{}
	s.launcherWaits = map[core.LeaseID]core.Instant{}
	s.wakes = map[core.Instant]bool{}
	s.o.flights = map[core.LeaseID]flight{}
}

// crashMachine is a power loss: the daemon dies, the disk keeps what was
// synced and some of what was not, and every process dies. Folders, their
// plan.json and stopped objects survive.
func (s *Sim) crashMachine() {
	if s.x == nil {
		return
	}
	s.crash()
	s.logf("machine crash")
	s.Stats.MachineCrashes++
	d := s.disk
	d.data = d.data[:d.durable+s.rng.IntN(len(d.data)-d.durable+1)]
	for _, pid := range sortedPids(s.w.procs) {
		s.w.exit(s.w.procs[pid])
	}
	for _, ref := range slices.Sorted(maps.Keys(s.w.objects)) {
		s.w.objects[ref].running = false
	}
}

func (s *Sim) restart() {
	if s.x != nil {
		return
	}
	s.boot()
	if s.x == nil || s.err != nil {
		return // it died again during its reconcile; another restart follows
	}
	s.o.afterRecover()
	s.wake()
	s.at(s.dur(0, 1000), true, func() { s.deliver(s.reading()) }) // the sampler's first tick
	// CLIs that were waiting retry; calls re-attach.
	for _, id := range sortedReqs(s.reqs) {
		r := s.reqs[id]
		if r.retry != nil {
			delete(s.reqs, id)
			r.retry()
		}
	}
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
	case core.Checking:
		return "checking"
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
	case core.SheddingAdded:
		if st.Resume {
			return "shedding-added-resume"
		}
		return "shedding-added"
	case core.Shed:
		return "shed"
	case core.Deleting:
		return fmt.Sprintf("deleting%d", st.Next)
	case core.Removing:
		return "deleting-removing" // still Deleting for the oracle (I6)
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
	case core.Removed:
		return string(in.ID)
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
		return fmt.Sprintf("call %s exec %s ask %T%v req=%d", in.Call.ID, in.Call.Exec, in.Ask, in.Ask, in.Req)
	case core.End:
		return string(in.Call)
	case core.Tick:
		return fmt.Sprint(in.Now)
	case core.Memory:
		return fmt.Sprintf("%s of %s", core.GiB(in.Avail), core.GiB(in.Floor))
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
