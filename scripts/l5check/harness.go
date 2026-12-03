//go:build darwin || linux

package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

// harness drives pg leases through the real reducer and executor, with a
// machine that runs the effects a pg lease needs on the real platform: the
// part of L8's daemon this check stands in for. Everything the executor
// touches runs on one goroutine, the loop.
type harness struct {
	root  core.AbsPath
	p     platform.Platform
	store *pg.Store
	exe   *world.Executor
	loop  chan func()
	owner core.OwnerURI

	mu      sync.Mutex
	req     core.ReqID
	waits   map[core.ReqID]chan core.Reply
	ids     map[core.Key]core.LeaseID
	got     map[core.LeaseID]pg.Got // how each lease's template was served
	readyAt map[core.LeaseID]time.Duration
}

func newHarness(root core.AbsPath, mk func(core.AbsPath, func(core.Key) (core.LeaseID, bool)) (platform.Platform, error)) (*harness, error) {
	h := &harness{
		root: root, loop: make(chan func(), 1024),
		waits: map[core.ReqID]chan core.Reply{}, ids: map[core.Key]core.LeaseID{},
		got: map[core.LeaseID]pg.Got{}, readyAt: map[core.LeaseID]time.Duration{},
	}
	h.owner, _ = core.ParseOwner("l5check:" + fmt.Sprint(os.Getpid()))
	p, err := mk(root, h.idOf)
	if err != nil {
		return nil, err
	}
	h.p, h.store = p, pg.NewStore(p)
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

type scan struct{}

func (scan) Same(core.ProcHandle) bool               { return false }
func (scan) Leftovers() (world.Leftovers, error)     { return world.Leftovers{}, nil }
func (scan) ReadPlan(core.Key) ([]byte, bool, error) { return nil, false, nil }

func (h *harness) post(f func()) { h.loop <- f }

func (h *harness) idOf(k core.Key) (core.LeaseID, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id, ok := h.ids[k]
	return id, ok
}

func now() core.Instant { return core.Instant(time.Now().UnixMicro()) }

func newKey() core.Key {
	const b32 = "abcdefghijklmnopqrstuvwxyz234567"
	b := make([]byte, 5)
	rand.Read(b)
	for i := range b {
		b[i] = b32[int(b[i])%32]
	}
	return core.Key(b)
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

// machine is what the pg kind lowers against: the requester's machine and
// the toolchains it would probe from [pg.bin].
type machine struct {
	kind.Machine
	Toolchains map[string]pg.Toolchain
}

// lower is the pg kind's Lower over m's toolchains.
func lower(params map[string]any, m machine) (kind.Lowered, *core.Refusal) {
	return (&pg.Kind{Toolchains: m.Toolchains}).Lower(context.Background(), params, m.Machine)
}

// get is `lease get pg <params> name=<name>`: Lower, then a core.Get.
func (h *harness) get(name string, params map[string]any, m machine) (core.Reply, error) {
	lw, rf := lower(params, m)
	if rf != nil {
		return core.Reply{}, rf
	}
	t0 := time.Now()
	r, err := h.send(func(req core.ReqID) core.Input {
		return core.Get{Req: req, Now: now(), Owner: h.owner, Caller: h.owner, Name: name, Ident: lw.Ident, Plan: lw.Plan, Asked: lw.Asked, Key: newKey()}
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
		out[e.Key] = string(e.Value)
	}
	return out
}

// ---------- world.Machine ----------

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

func (h *harness) Run(j world.Job, done func(core.Input)) {
	finish := func(in core.Input) { h.post(func() { done(in) }) }
	switch e := j.Effect.(type) {
	case core.StartStep:
		h.mu.Lock()
		h.ids[e.Key] = e.ID
		h.mu.Unlock()
		go func() { finish(h.start(e)) }()
	case core.StopStep:
		go func() { h.stop(e.Key, e.Step, false); finish(core.Stopped{ID: e.ID, Index: e.Index}) }()
	case core.DeleteStep:
		go func() { h.destroy(e); finish(core.Deleted{ID: e.ID, Index: e.Index}) }()
	case core.RemoveLease:
		go func() {
			if err := h.p.Kill(e.Key, "", "TERM", 10*time.Second); err != nil {
				fmt.Fprintf(os.Stderr, "l5check: remove %s: %v\n", e.ID, err)
			}
			os.RemoveAll(filepath.Join(string(h.root), string(e.Key)))
			finish(core.Deleted{ID: e.ID, Index: -1})
		}()
	case core.CheckListeners:
		go func() { finish(h.check(e)) }()
	case core.Lower, core.StartAdded, core.StopAdded, core.StartExec, core.StopCall,
		core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
		panic(fmt.Sprintf("l5check: a pg lease issued %T", e))
	}
}

// env is what the executor gives every process of a step: PATH, then the
// login variables, then the step's own, TMPDIR last (§5.2).
func env(vars []core.EnvVar) []string {
	out := []string{"PATH=" + string(vars[0].Value)}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	for _, v := range vars[1:] {
		out = append(out, v.Key+"="+string(v.Value))
	}
	return out
}

func (h *harness) start(e core.StartStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Within)*time.Second)
	defer cancel()
	fail := func(kind core.CauseKind, err error) core.Input {
		return core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: kind, Line: err.Error()}}
	}
	switch st := e.Step.(type) {
	case core.Dir:
		path := filepath.Join(string(h.root), string(e.Key), st.Name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fail(core.KindJob, err)
		}
		var fi os.FileInfo
		fi, _ = os.Stat(path)
		dev, ino := devIno(fi)
		return core.Started{ID: e.ID, Index: e.Index, Run: core.DirMade{Path: core.AbsPath(path), Dev: dev, Ino: ino}}
	case core.Template:
		cl, got, err := h.store.Start(ctx, h.p, e.Key, st, env(e.Env))
		h.mu.Lock()
		h.got[e.ID] = got
		h.mu.Unlock()
		if err != nil {
			return fail(core.KindNotReady, err)
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: cl}
	case core.Proc:
		if e.Restart {
			h.stop(e.Key, st, false)
		}
		dir := filepath.Join(string(h.root), string(e.Key))
		logf, err := os.OpenFile(filepath.Join(dir, st.Name+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return fail(core.KindJob, err)
		}
		defer logf.Close()
		ph, err := h.p.Spawn(e.Key, st.Name, platform.SpawnSpec{Exe: st.Exe, Argv: words(st.Argv), Env: env(e.Env), Dir: core.AbsPath(dir), Stdio: [3]*os.File{nil, logf, logf}})
		if err != nil {
			return fail(core.KindJob, err)
		}
		exit := h.p.Watch(ph)
		if err := h.ready(ctx, e, st, exit); err != nil {
			h.stop(e.Key, st, false)
			return fail(core.KindNotReady, err)
		}
		ids, err := pg.AtReady(st.Name, core.AbsPath(dir), ph.Pid)
		if err != nil {
			h.stop(e.Key, st, false)
			return fail(core.KindJob, err)
		}
		go func() {
			x := <-exit
			h.post(func() { h.exe.Deliver(core.Exited{ID: e.ID, Step: st.Name, H: ph, Exit: x}) })
		}()
		return core.Started{ID: e.ID, Index: e.Index, Run: core.ProcUp{H: ph, Since: now(), SysV: ids}}
	default:
		return fail(core.KindJob, fmt.Errorf("l5check runs no %T", st))
	}
}

// ready runs the step's probe command until it exits 0.
func (h *harness) ready(ctx context.Context, e core.StartStep, st core.Proc, exit <-chan core.ExitInfo) error {
	probe, ok := st.Ready.(core.ProbeCmd)
	if !ok {
		return nil
	}
	argv := words(probe.Argv)
	for {
		ph, err := h.p.Spawn(e.Key, st.Name, platform.SpawnSpec{Exe: core.AbsPath(argv[0]), Argv: argv, Env: env(e.Env)})
		if err != nil {
			return err
		}
		x := <-h.p.Watch(ph)
		if x.Code == 0 {
			return nil
		}
		select {
		case x := <-exit:
			return fmt.Errorf("%s exited %d before ready", st.Name, x.Code)
		case <-ctx.Done():
			return fmt.Errorf("%s not ready within %ds", st.Name, e.Within)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// stop stops a step's processes: its stop signal (INT for Postgres) with
// the kind's grace, then KILL; a scratch folder goes; a template's cut
// build is stopped by INT.
func (h *harness) stop(k core.Key, st core.Step, data bool) {
	switch st := st.(type) {
	case core.Proc:
		sig, grace := st.StopSignal, 10*time.Second
		if sig == "" {
			sig = "TERM"
		}
		if st.StopGrace > 0 {
			grace = time.Duration(st.StopGrace) * time.Second
		}
		if err := h.p.Kill(k, st.Name, sig, grace); err != nil {
			fmt.Fprintf(os.Stderr, "l5check: stop %s/%s: %v\n", k, st.Name, err)
		}
	case core.Template:
		h.p.Kill(k, st.Name, "INT", pg.StopGrace)
	case core.Dir:
		if st.Class == core.Scratch || data {
			os.RemoveAll(filepath.Join(string(h.root), string(k), st.Name))
		}
	default:
	}
}

// destroy is a DeleteStep: stop by signal and grace, then KILL; reclaim
// the SysV ids a KILLed postmaster left (§5.1); remove data.
func (h *harness) destroy(e core.DeleteStep) {
	h.stop(e.Key, e.Step, true)
	var pid int
	var ids []core.SysVID
	switch run := e.Run.(type) {
	case core.ProcUp:
		pid, ids = run.H.Pid, run.SysV
	case core.ProcDown:
		pid, ids = run.Last.Pid, run.SysV
	default:
	}
	if len(ids) > 0 {
		if _, err := pg.Reclaim(pid, ids); err != nil {
			fmt.Fprintf(os.Stderr, "l5check: reclaim %s: %v\n", e.ID, err)
		}
	}
}

func (h *harness) check(e core.CheckListeners) core.Input {
	h.mu.Lock()
	var key core.Key
	for k, id := range h.ids {
		if id == e.ID {
			key = k
		}
	}
	h.mu.Unlock()
	ms, _ := h.p.Members(key)
	members := platform.Handles(ms)
	out := core.Checked{ID: e.ID, Now: now(), Load: h.p.Load()}
	for _, port := range e.Ports {
		l := core.Listener{Port: port}
		if pid, ok := h.p.ListenerOf(port, members); ok {
			if m, _, ok := h.p.MemberOf(pid); ok {
				l.Found, l.Owner = true, m
			}
		}
		out.Listeners = append(out.Listeners, l)
	}
	return out
}

func words(ws []core.Word) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = string(w)
	}
	return out
}
