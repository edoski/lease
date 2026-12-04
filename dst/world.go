package dst

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

// root is the fake machine's lease root.
const root core.AbsPath = "/Users/edo/.lease"

// wproc is one process of the fake machine. The truth fields say who made it,
// for the oracle; the platform sees only pid, start, TMPDIR and ports.
type wproc struct {
	pid     int
	start   int64
	tmpdir  string // the first TMPDIR of its environment: what a runtime reads
	alive   bool
	foreign bool
	lease   core.LeaseID // truth: the lease whose step spawned it
	step    string
	call    core.CallID
	ports   []uint16
	leave   bool // a launcher's daemon
}

type wfolder struct {
	dev, ino uint64
	foreign  bool // a symlink to a folder lease never made
	key      core.Key
}

type wobj struct {
	label   string
	running bool
	foreign bool
	lease   core.LeaseID
}

// World is the fake machine under the platform interface.
type World struct {
	sim      *Sim
	procs    map[int]*wproc // live processes by pid
	clock    int64
	inode    uint64
	folders  map[string]*wfolder
	objects  map[string]*wobj
	listen   map[uint16]int    // port → pid
	exes     map[string]bool   // absolute paths of installed programs
	inputs   map[string]uint64 // a job's inputs content, by job name
	toolGone map[string]bool
	plans    map[string][]byte // each lease folder's plan.json, by key
	mem      core.Bytes        // the machine's available memory (memWalk)

	// a kill fails: the next killFails ones, and every one before killFailsUntil
	killFails      int
	killFailsUntil core.Instant
	// an object's stop or destroy fails, as an engine that is down or
	// times out: the next engineFails ones, and every one before
	// engineFailsUntil
	engineFails      int
	engineFailsUntil core.Instant
}

func newWorld(s *Sim) *World {
	return &World{
		sim: s, procs: map[int]*wproc{}, folders: map[string]*wfolder{}, objects: map[string]*wobj{},
		listen: map[uint16]int{}, exes: map[string]bool{}, inputs: map[string]uint64{}, toolGone: map[string]bool{},
		plans: map[string][]byte{},
	}
}

// spawn starts a process on the lowest free pid, so pids are reused often.
func (w *World) spawn(p *wproc) *wproc {
	pid := 100
	for w.procs[pid] != nil {
		pid++
	}
	w.clock++
	p.pid, p.start, p.alive = pid, w.clock, true
	w.procs[pid] = p
	return p
}

func (w *World) handle(p *wproc) core.ProcHandle {
	return core.ProcHandle{Pid: p.pid, StartUs: p.start}
}

// same is Platform.Same.
func (w *World) same(h core.ProcHandle) bool {
	p := w.procs[h.Pid]
	return p != nil && h.Same(w.handle(p))
}

// bind makes p listen on port if it is free.
func (w *World) bind(p *wproc, port uint16) bool {
	if port == 0 {
		return false
	}
	if _, taken := w.listen[port]; taken {
		return false
	}
	w.listen[port] = p.pid
	p.ports = append(p.ports, port)
	return true
}

func (w *World) exit(p *wproc) {
	if !p.alive {
		return
	}
	p.alive = false
	for _, port := range p.ports {
		if w.listen[port] == p.pid {
			delete(w.listen, port)
		}
	}
	delete(w.procs, p.pid)
}

// stale flags a handle of an exited process that passed for p, which
// reused its pid (I3).
func (w *World) stale(h core.ProcHandle, p *wproc) {
	if h.StartUs != p.start {
		w.sim.violate("I3", "pid %d passed for a member by the handle of an exited process (%s)", p.pid, p.describe())
	}
}

// memberOf is Platform.MemberOf: a stamp the daemon recorded, else a readable
// TMPDIR under the lease root. Of the leases recording p's handle, the
// first by ID names it, as a walk in ID order would, with nothing sorted:
// it runs for every process at every member read.
func (w *World) memberOf(p *wproc) (core.Mark, bool) {
	if st := w.sim.st; st != nil {
		self := w.handle(p)
		var m core.LeaseMark
		var at core.ProcHandle
		for _, l := range st.Leases {
			if m.ID != "" && l.ID > m.ID {
				continue
			}
			if step, h, ok := recorded(l, self); ok {
				m, at = core.LeaseMark{ID: l.ID, Step: step}, h
			}
		}
		if m.ID != "" {
			w.stale(at, p)
			return m, true
		}
	}
	return w.markOfTmp(p.tmpdir)
}

// recorded is the step of l whose run records self: the first step in
// order, else the added proc first by name.
func recorded(l *core.Lease, self core.ProcHandle) (string, core.ProcHandle, bool) {
	for i, run := range l.Runs {
		if h, ok := handleOf(run); ok && h.Same(self) {
			return l.Plan.Steps[i].StepName(), h, true
		}
	}
	var name string
	var at core.ProcHandle
	for n, a := range l.Added {
		if h, ok := handleOf(a.Run); ok && h.Same(self) && (name == "" || n < name) {
			name, at = n, h
		}
	}
	return name, at, name != ""
}

// markOfTmp reads a TMPDIR by the platform's own rule (platform.MarkOfTmp).
func (w *World) markOfTmp(tmp string) (core.Mark, bool) {
	t, ok := platform.MarkOfTmp(root, tmp)
	if !ok {
		return nil, false
	}
	return platform.MarkOf(t, w.sim.leaseByKey)
}

func handleOf(run core.StepRun) (core.ProcHandle, bool) {
	switch run := run.(type) {
	case core.ProcUp:
		return run.H, true
	case core.ProcDown:
		return run.Last, true
	default:
		return core.ProcHandle{}, false
	}
}

// members is Platform.Members, narrowed to one step when step is set.
func (w *World) members(id core.LeaseID, step string) []*wproc {
	var out []*wproc
	for _, pid := range sortedPids(w.procs) {
		p := w.procs[pid]
		m, ok := w.memberOf(p)
		lm, isLease := m.(core.LeaseMark)
		if ok && isLease && lm.ID == id && (step == "" || lm.Step == step) {
			out = append(out, p)
		}
	}
	return out
}

// kill is Platform.Kill over a set of members. Killing anything the lease did
// not make breaks I3.
func (w *World) kill(ps []*wproc, why string) {
	for _, p := range ps {
		if p.foreign || p.call != "" && why != "call" {
			w.sim.violate("I3", "%s killed pid %d, which no lease made (%s)", why, p.pid, p.describe())
		}
		w.exit(p)
		w.sim.watchExit(p)
	}
}

// tryKill is Platform.Kill where its failure reaches the core, as a signal
// the OS refuses or processes that survive KILL do: under the fault it
// kills nothing and returns the stop's failure.
func (w *World) tryKill(ps []*wproc, why string) *core.Cause {
	if len(ps) > 0 && (w.killFails > 0 || w.sim.now < w.killFailsUntil) {
		w.killFails = max(w.killFails-1, 0)
		w.sim.Stats.KillsFailed++
		return &core.Cause{Kind: core.KindStopFailed, Line: fmt.Sprintf("%d processes survive KILL", len(ps))}
	}
	w.kill(ps, why)
	return nil
}

// tryEngine is a driver's Stop or Destroy of objs where its failure reaches
// the core: under the fault it leaves every object as it was and returns
// the stop's failure; else it runs do on each.
func (w *World) tryEngine(objs []*wobj, what string, do func(*wobj)) *core.Cause {
	if len(objs) > 0 && (w.engineFails > 0 || w.sim.now < w.engineFailsUntil) {
		w.engineFails = max(w.engineFails-1, 0)
		w.sim.Stats.EngineFailed++
		return &core.Cause{Kind: core.KindStopFailed, Line: fmt.Sprintf("the engine refused the %s of %d objects", what, len(objs))}
	}
	for _, o := range objs {
		do(o)
	}
	return nil
}

func (p *wproc) describe() string {
	switch {
	case p.foreign:
		return "foreign"
	case p.call != "":
		return "call " + string(p.call)
	default:
		return fmt.Sprintf("%s/%s", p.lease, p.step)
	}
}

func (w *World) mkdir(path string, key core.Key) core.DirMade {
	w.inode++
	w.folders[path] = &wfolder{dev: 1, ino: w.inode, key: key}
	return core.DirMade{Path: core.AbsPath(path), Dev: 1, Ino: w.inode}
}

// rmdir removes one folder after rereading its identity (I3). Removing a
// folder outside the lease's own breaks I14.
func (w *World) rmdir(d core.DirMade, key core.Key) {
	path := string(d.Path)
	if !strings.HasPrefix(path, fmt.Sprintf("%s/%s/", root, key)) {
		w.sim.violate("I14", "removed %s, outside the lease folder", path)
	}
	f := w.folders[path]
	if f == nil {
		return
	}
	if !d.Same(f.dev, f.ino) {
		return // not the folder lease made: leave it
	}
	if f.foreign {
		w.sim.violate("I3", "removed foreign folder behind %s", path)
	}
	delete(w.folders, path)
}

// sweep removes the lease folder, plan.json included, without following links.
func (w *World) sweep(key core.Key) {
	delete(w.plans, string(key))
	prefix := fmt.Sprintf("%s/%s/", root, key)
	for _, path := range slices.Sorted(maps.Keys(w.folders)) {
		if strings.HasPrefix(path+"/", prefix) || path+"/" == prefix {
			delete(w.folders, path)
		}
	}
}

func objRef(m core.LeaseMark, key core.Key) string { return fmt.Sprintf("lease-%s-%s", key, m.Step) }

func (w *World) create(m core.LeaseMark, key core.Key) (core.DriverHandle, bool) {
	ref := objRef(m, key)
	if o := w.objects[ref]; o != nil {
		if o.foreign {
			return core.DriverHandle{}, false
		}
		o.running = true
		return core.DriverHandle{Driver: "fake", Version: 1, Ref: ref}, true
	}
	w.objects[ref] = &wobj{label: core.MarkLabel(m), running: true, lease: m.ID}
	return core.DriverHandle{Driver: "fake", Version: 1, Ref: ref}, true
}

// destroy rereads the label, then removes (I3).
func (w *World) destroy(h core.DriverHandle, m core.LeaseMark) {
	o := w.objects[h.Ref]
	if o == nil {
		return
	}
	if !core.Labelled(m, o.label) {
		return
	}
	if o.foreign {
		w.sim.violate("I3", "destroyed look-alike object %s", h.Ref)
	}
	delete(w.objects, h.Ref)
}

func (w *World) listenerOf(port uint16) core.Listener {
	pid, ok := w.listen[port]
	if !ok {
		return core.Listener{Port: port}
	}
	m, member := w.memberOf(w.procs[pid])
	if !member {
		return core.Listener{Port: port, Found: true}
	}
	return core.Listener{Port: port, Found: true, Owner: m}
}

// ---------- what the reconcile pass reads, and plan.json ----------

// Same is Platform.Same.
func (w *World) Same(h core.ProcHandle) bool { return w.same(h) }

// WritePlan writes a lease folder's plan.json.
func (w *World) WritePlan(l *core.Lease) error {
	w.plans[string(l.Key)] = journal.EncodeLease(l)
	return nil
}

func (w *World) ReadPlan(k core.Key) ([]byte, bool, error) {
	b, ok := w.plans[string(k)]
	return b, ok, nil
}

// Leftovers is a scan of the root: lease folders and plan.json files, the
// marks of live processes and the labels of running objects.
func (w *World) Leftovers() (world.Leftovers, error) {
	out := world.Leftovers{Leases: map[core.Key][]string{}}
	add := func(k core.Key, step string) {
		if step != "" && !slices.Contains(out.Leases[k], step) {
			out.Leases[k] = append(out.Leases[k], step)
		} else if _, ok := out.Leases[k]; !ok {
			out.Leases[k] = nil
		}
	}
	for _, path := range slices.Sorted(maps.Keys(w.folders)) {
		if rest, ok := strings.CutPrefix(path, string(root)+"/"); ok {
			add(core.Key(strings.SplitN(rest, "/", 2)[0]), "")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(w.plans)) {
		add(core.Key(k), "")
	}
	for _, pid := range sortedPids(w.procs) {
		t, _ := platform.MarkOfTmp(root, w.procs[pid].tmpdir)
		switch t := t.(type) {
		case platform.CallTag:
			if !slices.Contains(out.Calls, t.Call) {
				out.Calls = append(out.Calls, t.Call)
			}
		case platform.StepTag:
			add(t.Key, t.Step)
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(w.objects)) {
		o := w.objects[ref]
		if o.foreign || !o.running {
			continue
		}
		if rest, ok := strings.CutPrefix(ref, "lease-"); ok {
			if k, step, ok := strings.Cut(rest, "-"); ok {
				add(core.Key(k), step)
			}
		}
	}
	return out, nil
}

// ---------- sorted views, for determinism ----------

func sortedPids(m map[int]*wproc) []int {
	ks := make([]int, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func sortedNames(m map[string]core.Added) []string { return slices.Sorted(maps.Keys(m)) }

func sortedLeases(st *core.State) []*core.Lease {
	ids := make([]core.LeaseID, 0, len(st.Leases))
	for id := range st.Leases {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]*core.Lease, len(ids))
	for i, id := range ids {
		out[i] = st.Leases[id]
	}
	return out
}
