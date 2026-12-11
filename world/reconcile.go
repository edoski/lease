package world

import (
	"maps"
	"slices"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// Scan is what the reconcile pass reads from the machine at start.
type Scan interface {
	// Same is Platform.Same: still this pid with this start time.
	Same(h core.ProcHandle) bool
	// Leftovers lists what lease's root still holds.
	Leftovers() (Leftovers, error)
	// ReadPlan is a lease folder's plan.json; false if it has none.
	ReadPlan(k core.Key) ([]byte, bool, error)
}

// Leftovers is every lease folder, marked process and labelled object under
// lease's root, by key, with the steps whose mark a live process or running
// object carries; and every call whose mark a live process carries.
type Leftovers struct {
	Leases map[core.Key][]string
	Calls  []core.CallID
}

// Recovery is the reconcile pass's result, which core.Recover rebuilds the
// state from.
type Recovery struct {
	Leases   []core.Lease
	Calls    []core.Call
	Observed core.Observed
	Rebuilt  []core.LeaseID // no record: rebuilt from plan.json
	Marked   []core.CallID  // no record: rebuilt from the mark a process carries
	Strays   []core.Key     // no record and no plan.json: left for lease doctor, or removed when they hold no file
	Carried  []core.Key     // of Strays, those a live process or running object still carries the mark of: never removed
}

// Reconcile makes journal and world agree (L2). What a live lease or call
// marked is adopted, by core.Recover from the Observed handles. A call whose
// record is gone but whose mark is carried is rebuilt from its id, so the
// core stops its leftovers once its CLI is gone. A lease whose records are
// gone is rebuilt from its plan.json as shed, its marked leftovers stopped
// first; it is destroyed only after the two-step rule says its owner ended.
func Reconcile(leases []core.Lease, calls []core.Call, scan Scan) (Recovery, error) {
	left, err := scan.Leftovers()
	if err != nil {
		return Recovery{}, err
	}
	r := Recovery{Calls: slices.Clone(calls)}
	for i := range leases {
		l := leases[i].Clone()
		if live, scanned := left.Leases[l.Key]; scanned {
			adopt(&l, live)
		}
		r.Leases = append(r.Leases, l)
	}
	keys := map[core.Key]bool{}
	ids := map[core.LeaseID]bool{}
	ports := map[uint16]bool{}
	for _, l := range leases {
		keys[l.Key], ids[l.ID] = true, true
		for _, run := range l.Runs {
			if c, ok := run.(core.PortClaimed); ok {
				ports[c.Port] = true
			}
		}
		for _, a := range l.Added {
			if c, ok := a.Run.(core.PortClaimed); ok {
				ports[c.Port] = true
			}
		}
	}
	cids := map[core.CallID]bool{}
	for _, c := range calls {
		cids[c.ID] = true
		for _, p := range c.Ports {
			ports[p] = true
		}
	}
	for _, id := range left.Calls {
		if cids[id] {
			continue
		}
		if h, ok := id.Handle(); ok {
			r.Calls = append(r.Calls, core.Call{ID: id, CLI: h, Admission: core.Light{}})
			r.Marked = append(r.Marked, id)
			cids[id] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(left.Leases)) {
		if keys[k] {
			continue
		}
		b, ok, err := scan.ReadPlan(k)
		if err != nil {
			return Recovery{}, err
		}
		var l core.Lease
		if ok {
			l, err = journal.DecodeLease(b)
		}
		if !ok || err != nil || l.Key != k || ids[l.ID] {
			r.Strays = append(r.Strays, k)
			if len(left.Leases[k]) > 0 {
				r.Carried = append(r.Carried, k)
			}
			continue
		}
		rebuild(&l, left.Leases[k], ports)
		r.Leases = append(r.Leases, l)
		r.Rebuilt = append(r.Rebuilt, l.ID)
		ids[l.ID] = true
	}
	for i := range r.Leases {
		if slices.Contains(r.Rebuilt, r.Leases[i].ID) {
			dropDangling(&r.Leases[i], ids, cids)
		}
	}
	r.Observed = core.Observed{Alive: map[core.ProcHandle]bool{}, CLIs: map[core.CallID]bool{}}
	for _, l := range r.Leases {
		for _, run := range l.Runs {
			if up, ok := run.(core.ProcUp); ok {
				r.Observed.Alive[up.H] = scan.Same(up.H)
			}
		}
		for _, a := range l.Added {
			if up, ok := a.Run.(core.ProcUp); ok {
				r.Observed.Alive[up.H] = scan.Same(up.H)
			}
		}
	}
	for _, c := range r.Calls {
		r.Observed.CLIs[c.ID] = scan.Same(c.CLI)
	}
	return r, nil
}

// rebuild turns a plan.json record into a shed lease: Shed when nothing of
// it runs, else shedding from its running added procs or its highest
// running step, so the core stops what runs (hooks first) and then sheds.
// A step that runs with no handle that names it is Lost. A port another
// record claims is given up; the lease takes a new one when it next starts.
func rebuild(l *core.Lease, live []string, ports map[uint16]bool) {
	running, added := -1, false
	for i, st := range l.Plan.Steps {
		if c, ok := l.Runs[i].(core.PortClaimed); ok {
			if ports[c.Port] {
				l.Runs[i] = core.NotYet{}
			}
			ports[c.Port] = true
		}
		if !slices.Contains(live, st.StepName()) {
			continue
		}
		switch st.(type) {
		case core.Proc:
			if down, ok := l.Runs[i].(core.ProcDown); ok && down.Last != (core.ProcHandle{}) {
				l.Runs[i] = core.ProcDown{Last: down.Last}
			} else {
				l.Runs[i] = core.Lost{}
			}
		case core.Job:
			if done, ok := l.Runs[i].(core.JobDone); ok {
				done.Live = false
				l.Runs[i] = done
			} else {
				l.Runs[i] = core.Lost{}
			}
		case core.Object:
			if o, ok := l.Runs[i].(core.ObjectUp); ok && o.H != (core.DriverHandle{}) {
				o.Running = true
				l.Runs[i] = o
			} else {
				l.Runs[i] = core.Lost{}
			}
		case core.Template:
			if _, ok := l.Runs[i].(core.Cloned); ok {
				continue // cloned: what carries its mark is no build of it
			}
			l.Runs[i] = core.Lost{}
		case core.Dir, core.Port, core.Need:
			continue
		}
		running = i
	}
	for name, a := range l.Added {
		switch run := a.Run.(type) {
		case core.PortClaimed:
			if ports[run.Port] {
				delete(l.Added, name)
				continue
			}
			ports[run.Port] = true
		case core.ProcUp, core.ProcDown:
			if slices.Contains(live, name) {
				a.Run = core.Lost{}
				l.Added[name] = a
				added = true
			}
		default:
		}
	}
	switch {
	case added:
		l.State = core.SheddingAdded{}
	case running >= 0:
		l.State = core.Shedding{Next: running}
	default:
		l.State = core.Shed{}
	}
}

// adopt folds what the scan saw into a recorded lease: an added proc whose
// start was lost in a crash but which runs is one the shed must stop, and an
// object the machine stopped (a power loss) is no longer running, so a
// resume starts it again.
func adopt(l *core.Lease, live []string) {
	for name, a := range l.Added {
		if _, notYet := a.Run.(core.NotYet); notYet && slices.Contains(live, name) {
			a.Run = core.Lost{}
			l.Added[name] = a
		}
	}
	for i, st := range l.Plan.Steps {
		if o, ok := l.Runs[i].(core.ObjectUp); ok && o.Running && !slices.Contains(live, st.StepName()) {
			o.Running = false
			l.Runs[i] = o
		}
	}
}

// dropDangling removes holds and needs on leases and calls that no record
// names any more: nothing would ever release them.
func dropDangling(l *core.Lease, ids map[core.LeaseID]bool, cids map[core.CallID]bool) {
	for h := range l.Holds {
		switch h := h.(type) {
		case core.HeldByLease:
			if !ids[h.ID] {
				delete(l.Holds, h)
			}
		case core.HeldByCall:
			if !cids[h.ID] {
				delete(l.Holds, h)
			}
		case core.HeldByOwner:
		}
	}
	for i, run := range l.Runs {
		if n, ok := run.(core.NeedHeld); ok && !ids[n.ID] {
			l.Runs[i] = core.NotYet{}
		}
	}
	for name, a := range l.Added {
		if n, ok := a.Run.(core.NeedHeld); ok && !ids[n.ID] {
			delete(l.Added, name)
		}
	}
}
