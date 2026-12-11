package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/workspace"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
	"github.com/edoski/lease/world"
)

// rig is one daemon run in-process, as an activation runs it: a temp root,
// its own socket and journal, the fake platform, a pg-shaped and an
// object-shaped kind. The test speaks to it as the CLI does: wire requests
// on one connection, dialled before the daemon starts, as socket
// activation hands it the client that woke it.
type rig struct {
	t      *testing.T
	root   core.AbsPath
	bin    string
	p      *fake.Platform
	ids    *machine.IDs
	d      *Daemon
	raw    *net.UnixConn
	c      *wire.Conn
	next   uint64
	owner  string
	served chan error
	log    *syncBuffer
	pg     *pgKind
	obj    *objKind
	done   bool
	skew   atomic.Int64 // the daemon's clock runs this many nanoseconds ahead
	cfg    *config.Config
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigWith(t, &config.Config{})
}

// newRigWith is newRig with the machine config cfg.
func newRigWith(t *testing.T, cfg *config.Config) *rig {
	t.Helper()
	root := core.AbsPath(t.TempDir())
	if len(config.Socket(root)) > 100 { // a socket path's limit is 104 bytes on macOS
		dir, err := os.MkdirTemp("", "ld")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		root = core.AbsPath(dir)
	}
	r := &rig{t: t, root: root, bin: t.TempDir(), owner: "test:o1", served: make(chan error, 1), log: &syncBuffer{}, cfg: cfg}
	r.ids = machine.NewIDs(root)
	r.p = fake.New(root, r.ids.Of)
	for _, prog := range []string{"postgres", "pg_isready", "web"} {
		if err := os.WriteFile(filepath.Join(r.bin, prog), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.p.Program(r.exe("postgres"), func(p *fake.Proc) {
		var port uint16
		fmt.Sscan(p.Arg("-p"), &port)
		p.Listen(port)
		fmt.Fprintln(p.Spec.Stdio[2], "database system is ready to accept connections")
	})
	r.p.Program(r.exe("pg_isready"), func(p *fake.Proc) { p.Exit(0) })
	store := filepath.Join(t.TempDir(), "k17")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "PG_VERSION"), []byte("17\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pg = &pgKind{bin: r.bin, store: core.AbsPath(store), p: r.p}
	r.obj = &objKind{}
	t.Cleanup(func() {
		if !r.done {
			r.close()
		}
	})
	t.Cleanup(func() { // runs first: a failed close still shows the log
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.log.String())
		}
	})
	r.start()
	return r
}

func (r *rig) exe(prog string) core.AbsPath { return core.AbsPath(filepath.Join(r.bin, prog)) }

// start activates the daemon over the root's journal.
func (r *rig) start() {
	t := r.t
	t.Helper()
	sock := config.Socket(r.root)
	os.Remove(sock)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	r.raw, r.c, r.done = c, wire.NewConn(c), false
	log, leases, calls, err := journal.Open(filepath.Join(string(r.root), "journal"))
	if err != nil {
		t.Fatal(err)
	}
	r.d, err = New(Deps{
		Root: r.root, Config: r.cfg, Self: "/bin/false", Platform: r.p, IDs: r.ids,
		Kinds: []kind.Kind{r.pg, r.obj, workspace.New(filepath.Join(string(r.root), "workspaces.noindex"), nil)}, Journal: log, Leases: leases, Calls: calls, Torn: log.Torn(), Listener: ln, Log: r.log,
		Now: func() time.Time { return time.Now().Add(time.Duration(r.skew.Load())) },
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { r.served <- r.d.Serve() }()
}

// close ends the connection, then waits for the idle exit; a daemon that
// still supervises something fails the test.
func (r *rig) close() {
	r.t.Helper()
	r.done = true
	r.raw.Close()
	select {
	case err := <-r.served:
		r.d.ln.Close()
		if err != nil {
			r.t.Fatalf("Serve = %v", err)
		}
	case <-time.After(10 * time.Second):
		r.d.ln.Close()
		r.t.Fatal("no idle exit 10 s after the last connection closed")
	}
}

// do sends one request and returns its first reply.
func (r *rig) do(req wire.Request) wire.Reply {
	r.t.Helper()
	r.next++
	req.ID = r.next
	if err := r.c.Write(&req); err != nil {
		r.t.Fatalf("%s: %v", req.Op, err)
	}
	return r.reply(req.ID)
}

// reply reads the next reply to id.
func (r *rig) reply(id uint64) wire.Reply {
	r.t.Helper()
	r.raw.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		var rep wire.Reply
		if err := r.c.Read(&rep); err != nil {
			r.t.Fatalf("reply to %d: %v", id, err)
		}
		if rep.ID == id {
			return rep
		}
	}
}

// ctx is a caller outside any checkout.
func (r *rig) ctx() *wire.Context {
	return &wire.Context{Cwd: string(r.root), PATH: "/usr/bin:/bin", Home: r.bin, Login: map[string]string{"HOME": r.bin, "LANG": "C"}}
}

func (r *rig) get(target string, params ...string) wire.Reply {
	r.t.Helper()
	ps := map[string]string{}
	for _, p := range params {
		k, v, _ := strings.Cut(p, "=")
		ps[k] = v
	}
	return r.do(wire.Request{Op: wire.OpGet, Owner: r.owner, Target: target, Params: ps, Ctx: r.ctx()})
}

// ok fails the test on a refusal.
func (r *rig) ok(rep wire.Reply, what string) wire.Reply {
	r.t.Helper()
	if rep.Refusal != nil {
		r.t.Fatalf("%s: %s\n%s", what, rep.Refusal.Error(), strings.Join(rep.Log, "\n"))
	}
	return rep
}

func (r *rig) verb(op, target string) wire.Reply {
	r.t.Helper()
	return r.do(wire.Request{Op: op, Owner: r.owner, Target: target})
}

// onLoop runs f on the daemon's loop.
func (r *rig) onLoop(f func()) {
	done := make(chan struct{})
	r.d.post(func() { f(); close(done) })
	<-done
}

// lease is the state's copy of the lease id.
func (r *rig) lease(id string) core.Lease {
	var l core.Lease
	r.onLoop(func() {
		if x := r.d.exe.State().Leases[core.LeaseID(id)]; x != nil {
			l = x.Clone()
		}
	})
	if l.ID == "" {
		r.t.Fatalf("no lease %s", id)
	}
	return l
}

// procs is the live fake processes of a lease's step.
func (r *rig) procs(key core.Key, step string) []*fake.Proc {
	var out []*fake.Proc
	for _, p := range r.p.All() {
		if p.Alive() && p.Getenv("TMPDIR") == string(core.TmpDir(r.root, key, step)) {
			out = append(out, p)
		}
	}
	return out
}

// exportOf is a get's export of that key.
func exportOf(rep wire.Reply, key string) string {
	for _, e := range rep.Exports {
		if e[0] == key {
			return e[1]
		}
	}
	return ""
}

// violates reports a broken invariant as scripts/guards reads it: the
// first such line of a failing run names the invariant a removed guard
// let through.
func violates(t *testing.T, inv, format string, a ...any) {
	t.Helper()
	t.Errorf("violates %s: %s", inv, fmt.Sprintf(format, a...))
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// ---------- the kinds ----------

// pgKind is pg's shape: a scratch and a data folder, a port, a template
// cloned into the data folder, and a postmaster stopped by INT with its own
// grace, whose SysV ids are recorded at ready and reclaimed at delete.
type pgKind struct {
	bin   string
	store core.AbsPath
	p     *fake.Platform

	mu        sync.Mutex
	reclaimed []core.SysVID
}

func (*pgKind) Name() string { return "pgish" }

func (k *pgKind) Lower(_ context.Context, params map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	pm := core.Text(filepath.Join(k.bin, "postgres"))
	plan := core.FrozenPlan{Root: m.Root, PATH: m.PATH, Resolved: map[string]string{"major": "17"}, Steps: []core.Step{
		core.Dir{Name: "scratch", Class: core.Scratch}, core.Dir{Name: "data", Class: core.Data}, core.Port{Name: "pg"},
		core.Template{Name: "template", Key: "k17", Family: "pg17", Into: core.MustWord("${dir.data}"), Kind: "pgish", ReadyWithin: 30},
		core.Proc{Name: "postgres", Exe: core.AbsPath(pm.String()), Argv: []core.Word{pm, core.Text("-p"), core.MustWord("${port.pg}")},
			Ready:       core.ProbeCmd{Argv: []core.Word{core.Text(filepath.Join(k.bin, "pg_isready")), core.Text("-p"), core.MustWord("${port.pg}")}},
			ReadyWithin: 30, StopSignal: "INT", StopGrace: 60, Kind: "pgish"},
	}}
	plan.Exports = []core.Export{{Key: "url", Value: core.MustWord("postgres://127.0.0.1:${port.pg}/db")}}
	return kind.Lowered{Plan: plan, Ident: "pgish major=17", Asked: kind.Asked(params, "major")}, nil
}

func (k *pgKind) StartTemplate(_ context.Context, _ core.Key, t core.Template, _ []string) (core.Cloned, *kind.Failed) {
	mode, err := k.p.Clone(k.store, core.AbsPath(filepath.Join(t.Into.String(), "cluster")))
	if err != nil {
		return core.Cloned{}, &kind.Failed{Cause: core.Cause{Kind: core.KindNotReady, Line: err.Error()}}
	}
	return core.Cloned{Key: t.Key, Mode: mode}, nil
}

func (k *pgKind) StopTemplate(key core.Key, t core.Template) error {
	return k.p.Kill(key, t.Name, "INT", 60*time.Second)
}

func (k *pgKind) AtReady(p core.Proc, _ core.AbsPath, pid int) ([]core.SysVID, error) {
	return []core.SysVID{{Kind: 'm', Key: int64(pid), ID: 7}}, nil
}

// Reclaimed is every id reclaimed so far.
func (k *pgKind) Reclaimed() []core.SysVID {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.reclaimed)
}

func (k *pgKind) Reclaim(_ int, ids []core.SysVID) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reclaimed = append(k.reclaimed, ids...)
	return nil
}

// objKind is container's shape: a scratch folder, a port and one object,
// which publishes a loopback address the I8 check finds by the daemon's
// cache of its objects' ports.
type objKind struct {
	mu       sync.Mutex
	events   []string
	failStop error
}

// objPort is the loopback port every fake object publishes; nothing binds it.
const objPort = 64999

func (*objKind) Name() string       { return "objish" }
func (*objKind) DriverName() string { return "fakeobj" }

func (*objKind) Lower(_ context.Context, _ map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	plan := core.FrozenPlan{Root: m.Root, PATH: m.PATH, Resolved: map[string]string{}, Steps: []core.Step{
		core.Dir{Name: "scratch", Class: core.Scratch}, core.Port{Name: "api"},
		core.Object{Name: "ctr", Driver: "fakeobj", Spec: []byte(`{}`), ReadyWithin: 30},
	}}
	plan.Exports = []core.Export{{Key: "addr.api", Value: core.MustWord("${out.addr.api}")}}
	return kind.Lowered{Plan: plan, Ident: "objish"}, nil
}

func (k *objKind) event(e string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.events = append(k.events, e)
}

// Events is what the engine was asked, in order.
func (k *objKind) Events() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.events)
}

func (k *objKind) StartObject(_ context.Context, key core.Key, m core.LeaseMark, _ []byte) (core.ObjectUp, *kind.Failed) {
	k.event("start " + m.Step)
	return core.ObjectUp{H: core.DriverHandle{Driver: "fakeobj", Version: 1, Ref: "obj-" + string(key)}, Running: true,
		Out: map[string]string{"addr.api": fmt.Sprintf("127.0.0.1:%d", objPort), "id": "obj-" + string(key)}}, nil
}

func (k *objKind) StopObject(_ context.Context, _ core.Key, m core.LeaseMark) error {
	k.mu.Lock()
	err := k.failStop
	k.mu.Unlock()
	if err != nil {
		k.event("stop failed " + m.Step)
		return err
	}
	k.event("stop " + m.Step)
	return nil
}

func (k *objKind) DestroyObject(_ context.Context, _ core.Key, m core.LeaseMark) error {
	k.event("destroy " + m.Step)
	return nil
}

func (k *objKind) DestroyLease(context.Context, core.Key, core.LeaseID) error {
	k.event("destroy lease")
	return nil
}

func (*objKind) Leftovers(_ context.Context, in world.Leftovers) (world.Leftovers, error) {
	return in, nil
}
