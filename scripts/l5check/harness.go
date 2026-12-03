//go:build darwin || linux

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/daemon/plan"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
	"github.com/edoski/lease/world"
)

// harness drives pg leases through the real reducer and executor, and runs
// every effect on the daemon's own machine (daemon/machine) over the real
// platform and the pg kind. It stands in only for the daemon's loop: it
// sends the requests, answers every owner unknown, and answers the
// listener check (I8). Everything the executor touches runs on one
// goroutine, the loop.
type harness struct {
	root  core.AbsPath
	p     platform.Platform
	store *pg.Store // read only: the check's view of the templates
	kind  *served
	m     *machine.Machine
	ids   *machine.IDs
	exe   *world.Executor
	loop  chan func()
	owner core.OwnerURI

	mu      sync.Mutex
	req     core.ReqID
	waits   map[core.ReqID]chan core.Reply
	readyAt map[core.LeaseID]time.Duration
}

// served is the pg kind, recording how the store served each lease's
// template (pg.Kind.Serve).
type served struct {
	*pg.Kind
	mu  sync.Mutex
	got map[core.Key]pg.Got
}

func (k *served) StartTemplate(ctx context.Context, key core.Key, t core.Template, env []string) (core.Cloned, *kind.Failed) {
	cl, got, f := k.Serve(ctx, key, t, env)
	k.mu.Lock()
	k.got[key] = got
	k.mu.Unlock()
	return cl, f
}

func newHarness(root core.AbsPath, toolchains map[string]pg.Toolchain, mk func(core.AbsPath, func(core.Key) (core.LeaseID, bool)) (platform.Platform, error)) (*harness, error) {
	h := &harness{root: root, loop: make(chan func(), 1024), waits: map[core.ReqID]chan core.Reply{}, readyAt: map[core.LeaseID]time.Duration{}}
	h.owner, _ = core.ParseOwner("l5check:" + fmt.Sprint(os.Getpid()))
	h.ids = machine.NewIDs(root)
	p, err := mk(root, h.ids.Of)
	if err != nil {
		return nil, err
	}
	h.p, h.store = p, pg.NewStore(p)
	h.kind = &served{Kind: &pg.Kind{Platform: p, Toolchains: toolchains}, got: map[core.Key]pg.Got{}}
	reg, err := kind.New(h.kind)
	if err != nil {
		return nil, err
	}
	h.m = machine.New(machine.Deps{
		Root: root, Platform: p, Kinds: reg, IDs: h.ids,
		Log:    func(format string, a ...any) { fmt.Fprintf(os.Stderr, "l5check: "+format+"\n", a...) },
		Events: machine.Events{Exited: func(x core.Exited) { h.post(func() { h.exe.Deliver(x) }) }},
	})
	if err := os.MkdirAll(string(root), 0o700); err != nil {
		return nil, err
	}
	log, leases, calls, err := journal.Open(filepath.Join(string(root), "journal"))
	if err != nil {
		return nil, err
	}
	if len(leases)+len(calls) > 0 {
		return nil, fmt.Errorf("%s holds leases from an earlier run; remove it after checking nothing of it runs", root)
	}
	h.exe = world.New(log, world.Dirs{Root: root}, h, world.Observer{})
	go func() {
		for f := range h.loop {
			f()
		}
	}()
	errc := make(chan error, 1)
	h.post(func() { errc <- h.exe.Recover(nil, nil, scan{}) })
	return h, <-errc
}

// scan: the root holds no lease of an earlier run (newHarness refuses one).
type scan struct{}

func (scan) Same(core.ProcHandle) bool               { return false }
func (scan) Leftovers() (world.Leftovers, error)     { return world.Leftovers{}, nil }
func (scan) ReadPlan(core.Key) ([]byte, bool, error) { return nil, false, nil }

func (h *harness) post(f func()) { h.loop <- f }

func now() core.Instant { return core.Instant(time.Now().UnixMicro()) }

// got is how the store served the lease's template.
func (h *harness) got(id core.LeaseID) pg.Got {
	l := h.lease(id)
	if l == nil {
		return pg.Got{}
	}
	h.kind.mu.Lock()
	defer h.kind.mu.Unlock()
	return h.kind.got[l.Key]
}

// ---------- requests ----------

func (h *harness) send(in func(core.ReqID) core.Input, max time.Duration) (core.Reply, error) {
	h.mu.Lock()
	h.req++
	req := h.req
	ch := make(chan core.Reply, 1)
	h.waits[req] = ch
	h.mu.Unlock()
	h.post(func() {
		if err := h.exe.Deliver(in(req)); err != nil {
			panic(err)
		}
	})
	select {
	case r := <-ch:
		return r, nil
	case <-time.After(max):
		h.post(func() { h.exe.Deliver(core.Expired{Req: req}) })
		return <-ch, fmt.Errorf("no reply within %s", max)
	}
}

// requester is what the pg kind lowers against: the requester's machine
// and the toolchains it would probe from [pg.bin].
type requester struct {
	kind.Machine
	Toolchains map[string]pg.Toolchain
}

// lower is the pg kind's Lower over m's toolchains.
func lower(params map[string]any, m requester) (kind.Lowered, *core.Refusal) {
	return (&pg.Kind{Toolchains: m.Toolchains}).Lower(context.Background(), params, m.Machine)
}

// login is the caller's login variables, as the CLI sends them.
func login() []core.EnvVar {
	var out []core.EnvVar
	for _, k := range wire.LoginVars {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, core.EnvVar{Key: k, Value: core.Text(v)})
		}
	}
	return out
}

// get is `lease get pg <params> name=<name>`: Lower, then a core.Get.
func (h *harness) get(name string, params map[string]any, m requester) (core.Reply, error) {
	lw, rf := lower(params, m)
	if rf != nil {
		return core.Reply{}, rf
	}
	lw.Plan.Login = login()
	t0 := time.Now()
	r, err := h.send(func(req core.ReqID) core.Input {
		return core.Get{Req: req, Now: now(), Owner: h.owner, Caller: h.owner, Name: name, Ident: lw.Ident, Plan: lw.Plan, Asked: lw.Asked, Key: plan.NewKey(h.root)}
	}, 700*time.Second)
	if err == nil && r.Refusal == nil {
		h.mu.Lock()
		h.readyAt[r.Lease] = time.Since(t0)
		h.mu.Unlock()
	}
	return r, err
}

// rm is `lease rm`; it waits until the delete has ended.
func (h *harness) rm(id core.LeaseID) error {
	r, err := h.send(func(req core.ReqID) core.Input { return core.Rm{Req: req, Caller: h.owner, ID: id} }, 30*time.Second)
	if err != nil {
		return err
	}
	if r.Refusal != nil {
		return fmt.Errorf("rm %s: %w", id, r.Refusal)
	}
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if h.lease(id) == nil {
			return nil
		}
	}
	return fmt.Errorf("rm %s: not deleted within 120s", id)
}

// lease is a copy of the lease's state, nil once it is gone.
func (h *harness) lease(id core.LeaseID) *core.Lease {
	ch := make(chan *core.Lease, 1)
	h.post(func() {
		if l := h.exe.State().Leases[id]; l != nil {
			c := l.Clone()
			ch <- &c
			return
		}
		ch <- nil
	})
	return <-ch
}

// leases is every lease the executor holds.
func (h *harness) leases() []core.LeaseID {
	ch := make(chan []core.LeaseID, 1)
	h.post(func() {
		var ids []core.LeaseID
		for id := range h.exe.State().Leases {
			ids = append(ids, id)
		}
		ch <- ids
	})
	return <-ch
}

// run is the live run of the lease's step.
func (h *harness) run(id core.LeaseID, step string) core.StepRun {
	l := h.lease(id)
	if l == nil {
		return nil
	}
	for i, st := range l.Plan.Steps {
		if st.StepName() == step {
			return l.Runs[i]
		}
	}
	return nil
}

func exports(r core.Reply) map[string]string {
	out := map[string]string{}
	for _, e := range r.Exports {
		out[e.Key] = e.Value.String()
	}
	return out
}

// ---------- world.Machine: the daemon's loop, over its machine ----------

func (h *harness) Reply(r core.Reply) {
	h.mu.Lock()
	ch := h.waits[r.Req]
	delete(h.waits, r.Req)
	h.mu.Unlock()
	if ch != nil {
		ch <- r
	}
}

// Ask answers every owner unknown: the check's leases end only by rm.
func (h *harness) Ask(a core.AskOwners) {
	go h.post(func() { h.exe.Deliver(core.Answers{Batch: a.Batch, Got: map[core.OwnerURI]core.Answer{}}) })
}

// Run runs each effect on the machine, off the loop, as the daemon does.
func (h *harness) Run(j world.Job, done func(core.Input)) {
	complete := func(run func() core.Input) {
		go func() {
			in := run()
			h.post(func() { done(in) })
		}()
	}
	switch e := j.Effect.(type) {
	case core.StartStep:
		h.ids.Set(e.Key, e.ID)
		complete(func() core.Input { return h.m.Start(e) })
	case core.StopStep:
		complete(func() core.Input { return h.m.Stop(e) })
	case core.DeleteStep:
		complete(func() core.Input { return h.m.Delete(e) })
	case core.RemoveLease:
		complete(func() core.Input { return h.m.Remove(e) })
	case core.CheckListeners:
		done(h.check(e))
	case core.Lower, core.StartAdded, core.StopAdded, core.StartExec, core.StopCall,
		core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
		panic(fmt.Sprintf("l5check: a pg lease issued %T", e))
	}
}

// check answers CheckListeners on the loop: each port's listener among the
// members of the lease and the leases it needs, as the daemon's check
// does without its members cache.
func (h *harness) check(e core.CheckListeners) core.Input {
	st := h.exe.State()
	out := core.Checked{ID: e.ID, Now: now(), Load: h.p.Load()}
	l := st.Leases[e.ID]
	if l == nil {
		return out
	}
	closure := core.NeedClosure(st, l)
	for _, port := range e.Ports {
		lst := core.Listener{Port: port}
		for _, c := range closure {
			ms, _ := h.p.Members(c.Key)
			if _, ok := h.p.ListenerOf(port, platform.Handles(ms)); ok {
				lst.Found, lst.Owner = true, core.LeaseMark{ID: c.ID}
				break
			}
		}
		out.Listeners = append(out.Listeners, lst)
	}
	return out
}
