package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/plan"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

var update = flag.Bool("update", false, "rewrite testdata/lines.golden from this run")

// The agent-facing lines (§4.1, §4.2): every error and warning line the
// lease CLI prints, with its exit code, for a table of requests. Each runs
// the real CLI binary against this package's request handlers, served on a
// test socket, with the core's effects answered by a script instead of the
// platform. testdata/lines.golden is the contract; -update rewrites it.
func TestLines(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	bin := buildCLI(t)
	var out strings.Builder
	for _, c := range lineCases {
		h := newLines(t, bin, c)
		fmt.Fprintf(&out, "## %s\n", c.name)
		for _, s := range c.steps {
			s(h)
		}
		out.WriteString(h.out.String())
		out.WriteString("\n")
		h.stop()
	}
	golden := filepath.Join("testdata", "lines.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v; run go test ./daemon -run TestLines -update", err)
	}
	if got := out.String(); got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < max(len(gl), len(wl)); i++ {
			g, w := at(gl, i), at(wl, i)
			if g != w {
				t.Fatalf("lines.golden:%d\n got: %s\nwant: %s\n(-update rewrites it)", i+1, g, w)
			}
		}
	}
}

func at(ls []string, i int) string {
	if i < len(ls) {
		return ls[i]
	}
	return "<end>"
}

var cli struct {
	once sync.Once
	bin  string
	err  error
}

// buildCLI builds cmd/lease once for the package's tests.
func buildCLI(t *testing.T) string {
	cli.once.Do(func() {
		dir, err := os.MkdirTemp("", "lease-cli-")
		if err != nil {
			cli.err = err
			return
		}
		cli.bin = filepath.Join(dir, "lease")
		out, err := exec.Command("go", "build", "-o", cli.bin, "github.com/edoski/lease/cmd/lease").CombinedOutput()
		if err != nil {
			cli.err = fmt.Errorf("go build: %v: %s", err, out)
		}
	})
	if cli.err != nil {
		t.Fatal(cli.err)
	}
	return cli.bin
}

// lineCase is one scenario: a checkout, a config, a script for the
// effects, and the steps it runs, each CLI call recorded.
type lineCase struct {
	name   string
	toml   string // the checkout's lease.toml; "" for none
	config string // <root>/config.toml; "" for none
	down   bool   // no daemon listens
	steps  []func(h *lines)
}

// lines is one case's daemon, socket, checkout and transcript.
type lines struct {
	t      *testing.T
	bin    string
	base   string
	root   string
	co     string
	home   string
	owner  string
	d      *Daemon
	quit   chan struct{}
	script func(e core.Effect) (core.Input, bool)
	member func() core.Mark
	keys   map[core.Key]string
	out    strings.Builder
}

func newLines(t *testing.T, bin string, c lineCase) *lines {
	base, err := os.MkdirTemp("/tmp", "lg-") // short: a socket path has at most 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	h := &lines{t: t, bin: bin, base: base, root: filepath.Join(base, "r"), co: filepath.Join(base, "co"),
		home: filepath.Join(base, "h"), owner: "test:o1", quit: make(chan struct{}), keys: map[core.Key]string{}}
	for _, dir := range []string{h.root, filepath.Join(h.co, ".git"), h.home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if c.toml != "" {
		h.write(filepath.Join(h.co, "lease.toml"), c.toml)
	}
	if c.config != "" {
		h.write(config.Path(core.AbsPath(h.root)), c.config)
	}
	if c.down {
		return h
	}
	cfg, err := config.Load(core.AbsPath(h.root))
	if err != nil {
		cfg = &config.Config{}
	}
	d := build(Deps{Root: core.AbsPath(h.root), Config: cfg, Platform: &linesPlatform{h: h}})
	d.launched = time.Now().Add(time.Hour)
	h.d = d
	h.setKinds(container.Kind{Driver: noImage{}, NoEngine: true})
	d.owners = startOwners(d)
	d.exe = world.New(memLog{}, noPlans{}, &linesMachine{h: h}, world.Observer{Executed: func(in core.Input, effs []core.Effect) {
		for _, e := range effs {
			if j, ok := e.(core.JournalLease); ok {
				h.alias(j.Lease.Key)
			}
		}
		d.Executed(in, effs)
	}})
	if err := d.exe.Recover(nil, nil, emptyScan{}); err != nil {
		t.Fatal(err)
	}
	if d.ln, err = net.ListenUnix("unix", &net.UnixAddr{Name: config.Socket(d.root), Net: "unix"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			select {
			case f := <-d.loop:
				f()
			case <-h.quit:
				return
			}
		}
	}()
	go func() {
		for {
			c, err := d.ln.AcceptUnix()
			if errors.Is(err, os.ErrDeadlineExceeded) {
				d.ln.SetDeadline(time.Time{}) // the idle exit's wake-up; this daemon never exits
				continue
			}
			if err != nil {
				return
			}
			d.post(func() { d.serve(c) })
		}
	}()
	return h
}

func (h *lines) write(p, s string) {
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *lines) stop() {
	if h.d != nil {
		h.d.ln.Close()
		h.sync()
		close(h.quit)
	}
}

// sync waits until the loop has run everything posted before it.
func (h *lines) sync() {
	if h.d == nil {
		return
	}
	done := make(chan struct{})
	h.d.post(func() { close(done) })
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		h.t.Fatal("the daemon's loop is stuck")
	}
}

// onLoop runs f on the daemon's loop.
func (h *lines) onLoop(f func()) {
	done := make(chan struct{})
	h.d.post(func() { f(); close(done) })
	<-done
}

// alias names a lease key by its order of appearance: keys are random.
func (h *lines) alias(k core.Key) {
	if _, ok := h.keys[k]; !ok {
		h.keys[k] = fmt.Sprintf("k%04d", len(h.keys)+1)
	}
}

// lease is the id of the case's lease named name, on the loop.
func (h *lines) lease(name string) core.LeaseID {
	var id core.LeaseID
	h.onLoop(func() {
		for _, l := range h.d.exe.State().Leases {
			if l.Name == name {
				id = l.ID
			}
		}
	})
	if id == "" {
		h.t.Fatalf("no lease named %s", name)
	}
	return id
}

var (
	callRE = regexp.MustCompile(`\b[0-9]+@[0-9]+\b`)
	durRE  = regexp.MustCompile(`exit=([0-9]+) [0-9.]+s load=[0-9.]+→[0-9./]+`)
)

// norm makes a line the same on every run and machine.
func (h *lines) norm(s string) string {
	for k, a := range h.keys {
		s = regexp.MustCompile(`\b`+string(k)+`\b`).ReplaceAllString(s, a)
	}
	s = strings.ReplaceAll(s, "/private"+h.base, "$TMP") // macOS's /tmp
	s = strings.ReplaceAll(s, h.base, "$TMP")
	s = callRE.ReplaceAllString(s, "<call>")
	return durRE.ReplaceAllString(s, "exit=$1 <time> load=<load>")
}

// cli runs the lease CLI in the checkout and records its error and warning
// lines and its exit code. Stdout counts only for WARN= lines and lines
// naming a next command.
func (h *lines) cli(args ...string) {
	h.cliEnv(nil, args...)
}

func (h *lines) cliEnv(env []string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h.t.Logf("lease %s", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, h.bin, args...)
	cmd.Dir = h.co
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "LEASE_ROOT=" + h.root}, env...)
	if h.owner != "" {
		cmd.Env = append(cmd.Env, "LEASE_OWNER="+h.owner)
	}
	// files, not pipes: an exec passes its stdio to the daemon, which here
	// is this process, so a pipe would not close when the CLI exits
	stdout, stderr := h.file("stdout"), h.file("stderr")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	code := cmd.ProcessState.ExitCode()
	if ctx.Err() != nil {
		h.t.Fatalf("lease %s: timed out: %v: %s", strings.Join(args, " "), err, read(stderr))
	}
	h.sync()
	fmt.Fprintf(&h.out, "$ lease %s\n", h.norm(strings.Join(args, " ")))
	for _, l := range strings.Split(strings.TrimRight(read(stderr), "\n"), "\n") {
		if l != "" {
			fmt.Fprintf(&h.out, "%s\n", h.norm(l))
		}
	}
	for _, l := range strings.Split(read(stdout), "\n") {
		if strings.HasPrefix(l, "WARN=") || strings.Contains(l, "; next: ") {
			fmt.Fprintf(&h.out, "%s\n", h.norm(l))
		}
	}
	fmt.Fprintf(&h.out, "exit %d\n", code)
}

// background starts the CLI without recording it, and waits until the
// daemon has taken its request; the case's end kills it.
func (h *lines) background(args ...string) {
	cmd := exec.Command(h.bin, args...)
	cmd.Dir = h.co
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "LEASE_ROOT=" + h.root, "LEASE_OWNER=" + h.owner}
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 200; i++ {
		n := 0
		h.onLoop(func() { n = len(h.d.until) })
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("lease %s never reached the daemon", strings.Join(args, " "))
}

func (h *lines) file(name string) *os.File {
	f, err := os.CreateTemp(h.base, name)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { f.Close() })
	return f
}

func read(f *os.File) string {
	b, _ := os.ReadFile(f.Name())
	return string(b)
}

// deliver hands the core one input on the loop, as a request would.
func (h *lines) deliver(in core.Input) { h.onLoop(func() { h.d.deliver(in) }) }

// otherQuiet opens a quiet call of another owner's, now.
func (h *lines) otherQuiet(id core.CallID, urgent string) {
	h.onLoop(func() {
		h.d.deliver(core.Open{Req: 0, Now: h.d.now(), Call: core.Call{ID: id, Owner: mustOwner("test:other")}, Ask: core.QuietWaiting{Urgent: urgent}})
	})
}

// untilHeld waits until some call holds quiet.
func (h *lines) untilHeld() {
	for range 500 {
		held := false
		h.onLoop(func() {
			for _, c := range h.d.exe.State().Calls {
				_, ok := c.Admission.(core.QuietHeld)
				held = held || ok
			}
		})
		if held {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Error("no call holds quiet")
}

// untilQueued waits until some call is queued for quiet.
func (h *lines) untilQueued() {
	for range 500 {
		queued := false
		h.onLoop(func() { queued = len(h.d.exe.State().Queue) > 0 })
		if queued {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Error("no call is queued for quiet")
}

// later moves the core's clock d past its last reading, by a Tick.
func (h *lines) later(d core.Seconds) {
	h.onLoop(func() { h.d.deliver(core.Tick{Now: h.d.exe.State().Now().Add(d)}) })
}

// ---------- the script ----------

// linesMachine answers the core's effects as a machine where everything
// works, unless the case's script answers first.
type linesMachine struct{ h *lines }

func (m *linesMachine) Run(j world.Job, done func(core.Input)) {
	if m.h.script != nil {
		if in, ok := m.h.script(j.Effect); ok {
			if in != nil {
				done(in)
			}
			return
		}
	}
	done(m.h.works(j.Effect))
}

func (m *linesMachine) Reply(r core.Reply) { m.h.d.Reply(r) }
func (m *linesMachine) Ask(core.AskOwners) {} // no owner source answers

// up is the pid every proc the script starts reads as.
var up = core.ProcHandle{Pid: 4242, StartUs: 1}

func (h *lines) works(e core.Effect) core.Input {
	switch e := e.(type) {
	case core.StartStep:
		var run core.StepRun
		switch st := e.Step.(type) {
		case core.Proc:
			run = core.ProcUp{H: up}
		case core.Job:
			run = core.JobDone{Live: true}
		case core.Dir:
			run = core.DirMade{Path: core.AbsPath(filepath.Join(h.root, string(e.Key), st.Name))}
		case core.Object:
			run = core.ObjectUp{Running: true}
		case core.Template:
			run = core.Cloned{Key: st.Key, Mode: "copy"}
		case core.Port, core.Need:
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: run}
	case core.StopStep:
		return core.Stopped{ID: e.ID, Index: e.Index}
	case core.DeleteStep:
		return core.Deleted{ID: e.ID, Index: e.Index}
	case core.RemoveLease:
		return core.Removed{ID: e.ID}
	case core.Lower:
		return h.d.plan.Lower(e)
	case core.CheckListeners:
		out := core.Checked{ID: e.ID, Load: core.LoadStamp{Load1Milli: 1000, Cores: 8}}
		for _, p := range e.Ports {
			out.Listeners = append(out.Listeners, core.Listener{Port: p, Found: true, Owner: core.LeaseMark{ID: e.ID}})
		}
		return out
	case core.StartAdded:
		return core.AddedUp{ID: e.ID, Name: e.Name, Run: core.ProcUp{H: up}}
	case core.StopAdded:
		return core.AddedStopped{ID: e.ID, Name: e.Name}
	case core.StartExec:
		return core.ExecStarted{Call: e.Call}
	case core.StopCall:
		return core.CallStopped{Call: e.Call}
	case core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
	}
	h.t.Fatalf("the script got %T", e)
	return nil
}

// linesPlatform is the little of a platform the request handlers read.
type linesPlatform struct {
	platform.Platform
	h *lines
}

func (p *linesPlatform) Layout() core.Layout {
	return core.Layout{Root: core.AbsPath(p.h.root), SocketLimit: 100}
}
func (p *linesPlatform) Load() core.LoadStamp { return core.LoadStamp{Load1Milli: 1000, Cores: 8} }
func (p *linesPlatform) Watch(core.ProcHandle) <-chan core.ExitInfo {
	return make(chan core.ExitInfo)
}
func (p *linesPlatform) Same(core.ProcHandle) bool { return true }
func (p *linesPlatform) Memory() (platform.Mem, error) {
	return platform.Mem{Avail: 16 << 30, Total: 32 << 30}, nil
}
func (p *linesPlatform) CPU() (platform.CPUTimes, error) {
	return platform.CPUTimes{}, errors.New("these cases deliver their samples")
}
func (p *linesPlatform) Peer(*net.UnixConn) (core.ProcHandle, error) { return up, nil }
func (p *linesPlatform) MemberOf(int) (core.Mark, core.ProcHandle, bool) {
	if p.h.member == nil {
		return nil, core.ProcHandle{}, false
	}
	return p.h.member(), up, true
}

type memLog struct{}

func (memLog) Append([]core.Effect, bool) error { return nil }
func (memLog) CompactIfDue() error              { return nil }

type noPlans struct{}

func (noPlans) WritePlan(*core.Lease) error { return nil }

type emptyScan struct{}

func (emptyScan) Same(core.ProcHandle) bool               { return true }
func (emptyScan) Leftovers() (world.Leftovers, error)     { return world.Leftovers{}, nil }
func (emptyScan) ReadPlan(core.Key) ([]byte, bool, error) { return nil, false, nil }

// noImage is a container engine that has no image but "redis".
type noImage struct{ container.Driver }

func (noImage) Name() string { return "fake" }
func (noImage) Version() int { return 1 }
func (noImage) Resolve(_ context.Context, ref, _ string) (string, error) {
	if ref == "redis" {
		return "redis@sha256:abc", nil
	}
	return "", fmt.Errorf("%s: not found", ref)
}

// noEngineCause is how the container kind fails a start on a machine with
// no engine.
func noEngineCause() core.Cause {
	_, f := container.Kind{Driver: noImage{}, NoEngine: true}.StartObject(context.Background(), "k0001", core.LeaseMark{}, nil)
	return f.Cause
}

// ---------- step helpers ----------

func run(args ...string) func(h *lines) { return func(h *lines) { h.cli(args...) } }

// script sets the case's script from here on.
func script(f func(h *lines, e core.Effect) (core.Input, bool)) func(h *lines) {
	return func(h *lines) {
		h.onLoop(func() { h.script = func(e core.Effect) (core.Input, bool) { return f(h, e) } })
	}
}

func as(o string) func(h *lines) { return func(h *lines) { h.owner = o } }

// memberOf makes the CLI's peer a member of the lease named name.
func memberOf(name string) func(h *lines) {
	return func(h *lines) {
		id := h.lease(name)
		h.onLoop(func() { h.member = func() core.Mark { return core.LeaseMark{ID: id, Step: "web"} } })
	}
}

func withContainers(h *lines) {
	h.onLoop(func() { h.setKinds(container.Kind{Driver: noImage{}, Platform: "linux/arm64"}) })
}

// setKinds gives the daemon and its planner their kinds: pg with one
// toolchain, and ctr.
func (h *lines) setKinds(ctr container.Kind) {
	tcs := map[string]pg.Toolchain{"17": {Major: "17", Bin: "/pg/17/bin", Version: "17.5", Ext: map[string]string{"vector": "0.8.0"}}}
	r, err := kind.New(&pg.Kind{Toolchains: tcs}, ctr)
	if err != nil {
		h.t.Fatal(err)
	}
	h.d.kinds = r
	h.d.plan = plan.New(h.d.root, r, h.d.p.Layout(), h.d.inputs)
}

func head(sha string) func(h *lines) {
	return func(h *lines) { h.write(filepath.Join(h.co, ".git", "HEAD"), sha+"\n") }
}

// failStep fails the start of the step named step with cause c.
func failStep(step string, c core.Cause, tail ...string) func(h *lines) {
	return script(func(h *lines, e core.Effect) (core.Input, bool) {
		if s, ok := e.(core.StartStep); ok && s.Step.StepName() == step {
			return core.StartFailed{ID: s.ID, Index: s.Index, Cause: c, Tail: tail}, true
		}
		return nil, false
	})
}

// listener makes every listener check find port 21999 served as given.
func listener(found bool) func(h *lines) {
	return script(func(h *lines, e core.Effect) (core.Input, bool) {
		if c, ok := e.(core.CheckListeners); ok {
			return core.Checked{ID: c.ID, Listeners: []core.Listener{{Port: 21999, Found: found}}}, true
		}
		return nil, false
	})
}

// hang leaves the effects f picks unanswered.
func hang(f func(e core.Effect) bool) func(h *lines) {
	return script(func(h *lines, e core.Effect) (core.Input, bool) { return nil, f(e) })
}

const devToml = `lease = 1
[recipe.dev]
params = { flavour = "plain" }
ports = ["web"]
export = { WEB = "http://127.0.0.1:${port.web}" }
[[recipe.dev.step]]
job = "up"
run = ["true"]
[[recipe.dev.step]]
proc = "web"
run = ["sleep", "600"]
ready = "tcp:web"
`

const appToml = devToml + `[recipe.app]
needs = { base = { recipe = "dev" } }
[[recipe.app.step]]
proc = "web"
run = ["true"]
`

const t3Config = `[owner]
from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]
`

var survives = core.Cause{Kind: core.KindStopFailed, Line: "kill k2345/web: 1 processes survive SIGKILL"}

var lineCases = []lineCase{
	// ---------- the CLI's own ----------
	{name: "no verb", steps: []func(*lines){run("frob")}},
	{name: "bad params", steps: []func(*lines){
		run("get"), run("get", "--bogus", "dev"), run("get", "dev", "stray"),
		run("stop"), run("rm", "a", "b"), run("why"), run("logs"), run("logs", "a", "b", "c"),
		run("api"), run("run", "dev"), run("run", "--frob", "dev", "--", "true"), run("run", "dev", "x=1", "stray", "--", "true"),
		run("exec"), run("exec", "dev", "--", "no-such-program-anywhere"),
		run("doctor", "--bogus"), run("setup", "frob"), run("setup", "pg"),
	}},
	{name: "no owner, as [owner] from names it", config: t3Config, steps: []func(*lines){as(""), run("get", "dev")}},
	{name: "no owner, the default [owner] from", steps: []func(*lines){as(""), run("get", "dev"), run("stop", "dev")}},
	{name: "a config the CLI cannot read", config: "[frob]\nx = 1\n", down: true, steps: []func(*lines){run("ls")}},
	{name: "no daemon", down: true, steps: []func(*lines){run("ls")}},
	{name: "an exec's command cannot start", down: true, steps: []func(*lines){run("exec-wrap", "/dev/null/exit", "--", "/no/such/program")}},

	// ---------- the daemon's own ----------
	{name: "no lease", steps: []func(*lines){
		run("stop", "nosuch"), run("rm", "nosuch"), run("logs", "nosuch"), run("exec", "nosuch", "--", "/bin/echo"),
	}},
	{name: "--for with no owner source", toml: devToml, steps: []func(*lines){run("get", "--for", "parent", "dev")}},
	{name: "no recipe", steps: []func(*lines){run("get", "dev")}},
	{name: "no such recipe", toml: devToml, steps: []func(*lines){run("get", "frob")}},
	{name: "contract", toml: "lease = 2\n", steps: []func(*lines){run("get", "dev")}},
	{name: "lease.toml unreadable", toml: "lease = 1\n[recipe.dev\n", steps: []func(*lines){run("get", "dev")}},
	{name: "lease.toml step without run", toml: "lease = 1\n[recipe.dev]\n[[recipe.dev.step]]\nproc = \"web\"\n", steps: []func(*lines){run("get", "dev")}},
	{name: "toolchain", toml: "lease = 1\n[recipe.dev]\n[[recipe.dev.step]]\nproc = \"web\"\nrun = [\"no-such-program-anywhere\"]\n", steps: []func(*lines){run("get", "dev")}},
	{name: "freeze refusals", toml: devToml + `[recipe.dir]
dirs = ["../x"]
[[recipe.dir.step]]
proc = "web"
run = ["true"]
[recipe.tpl]
[[recipe.tpl.step]]
proc = "web"
run = ["true", "${frob}"]
[recipe.prog]
[[recipe.prog.step]]
proc = "web"
run = ["${frob}"]
`, steps: []func(*lines){
		run("get", "dev", "frob=1"), run("get", "dev", "--flag"), run("get", "dir"), run("get", "tpl"), run("get", "prog"),
	}},
	{name: "a fixed port is claimed", toml: "lease = 1\n[recipe.dev]\nports = { web = { fixed = 21998 } }\n[[recipe.dev.step]]\nproc = \"web\"\nrun = [\"true\"]\n", steps: []func(*lines){
		run("get", "dev"), run("get", "dev", "name=other"),
	}},
	{name: "pg refusals", steps: []func(*lines){
		run("get", "pg"), run("get", "pg", "major=17", "--flag"), run("get", "pg", "major=16"),
		run("get", "pg", "major=17", "extensions=vector,postgis"), run("get", "pg", "major=17", "frob=1"),
	}},
	{name: "no container engine", steps: []func(*lines){run("get", "container", "image=redis")}},
	{name: "container refusals", steps: []func(*lines){
		withContainers, run("get", "container", "image=nope"), run("get", "container", "frob=1"),
	}},
	{name: "a container start with no engine", steps: []func(*lines){
		withContainers, failStep("ctr", noEngineCause()), run("get", "container", "image=redis"),
	}},

	// ---------- the core's ----------
	{name: "a job fails", toml: devToml, steps: []func(*lines){
		failStep("up", core.Cause{Kind: core.KindJob, Line: "up exited 1"}, "npm ERR! missing script: up", "exit 1"),
		run("get", "dev"), run("run", "dev", "--", "true"),
	}},
	{name: "a proc is not ready", toml: devToml, steps: []func(*lines){
		failStep("web", core.Cause{Kind: core.KindNotReady, Line: "web not ready within its bound"}), run("get", "dev"),
	}},
	{name: "a program is gone", toml: devToml, steps: []func(*lines){
		failStep("web", core.Cause{Kind: core.KindToolchain, Line: "/bin/sleep is gone since the lease started"}), run("get", "dev"),
	}},
	{name: "a container has other resources", toml: devToml, steps: []func(*lines){
		failStep("web", core.Cause{Kind: core.KindMismatch, Line: "k2345-web has 2 CPUs, 4 asked"}), run("get", "dev"),
	}},
	{name: "a restart cannot stop the leftovers", toml: devToml, steps: []func(*lines){
		failStep("web", survives), run("get", "dev"),
	}},
	{name: "foreign at start", toml: devToml, steps: []func(*lines){listener(true), run("get", "dev")}},
	{name: "nothing listens at start", toml: devToml, steps: []func(*lines){listener(false), run("get", "dev")}},
	{name: "foreign once ready", toml: devToml, steps: []func(*lines){
		run("get", "dev"), listener(true), run("get", "dev"), listener(false), run("get", "dev"),
	}},
	{name: "conflict", toml: devToml, steps: []func(*lines){run("get", "dev"), run("get", "dev", "flavour=spicy")}},
	{name: "waiting at --max", toml: devToml, steps: []func(*lines){
		hang(func(e core.Effect) bool { _, ok := e.(core.StartStep); return ok }),
		run("get", "--max", "0.2", "dev"), run("run", "--max", "0.2", "dev", "--", "true"),
	}},
	{name: "waiting for quiet", steps: []func(*lines){
		func(h *lines) { h.otherQuiet("1@1", "") },
		run("run", "--quiet", "--max", "0.2", "--", "true"),
	}},
	{name: "an urgent quiet waits", steps: []func(*lines){
		func(h *lines) { h.otherQuiet("1@1", ""); h.otherQuiet("2@1", "") },
		run("run", "--quiet", "--urgent", "prod down", "--max", "0.2", "--", "true"),
	}},
	{name: "a plain run waits out a hold", steps: []func(*lines){
		func(h *lines) { h.otherQuiet("1@1", ""); h.later(core.LightWaitMax + 60) },
		run("run", "--max", "0.2", "--", "true"),
	}},
	{name: "a plain run waits on a drain", steps: []func(*lines){
		func(h *lines) {
			h.deliver(core.Open{Req: 0, Now: h.d.now(), Call: core.Call{ID: "1@1", Owner: mustOwner("test:other")}, Ask: core.Light{}})
			h.otherQuiet("2@1", "")
			h.later(core.QuietDrainAfter)
		},
		run("run", "--max", "0.2", "--", "true"),
	}},
	{name: "a quiet run the machine never drains for", steps: []func(*lines){
		func(h *lines) {
			h.deliver(core.Open{Req: 0, Now: h.d.now(), Call: core.Call{ID: "1@1", Owner: mustOwner("test:other")}, Ask: core.Light{}})
			go func() {
				h.untilQueued()
				h.later(core.QuietDrainAfter + core.QuietDrainMax)
			}()
		},
		run("run", "--quiet", "--max", "10", "--", "true"), // --max bounds the case if the drain never ends it
	}},
	{name: "waiting for a slot", steps: []func(*lines){
		func(h *lines) {
			h.deliver(core.Open{Req: 0, Now: h.d.now(), Call: core.Call{ID: "1@1", CLI: core.ProcHandle{Pid: 1}, Owner: mustOwner("test:other"), Work: "/usr/bin/pnpm prove", Slot: &core.Slot{Name: "heavy-proof", Size: 1}}, Ask: core.Light{}})
		},
		run("run", "--slot", "heavy-proof", "--max", "0.2", "--", "true"),
	}},
	{name: "--slot refused", steps: []func(*lines){
		run("run", "--slot", "Heavy Proof", "--", "true"), run("run", "--quiet", "--slot", "heavy-proof", "--", "true"),
	}},
	{name: "a quiet run with no owner", steps: []func(*lines){as(""), run("run", "--quiet", "--", "true"), run("run", "--", "true")}},
	{name: "--urgent refused", steps: []func(*lines){
		run("run", "--urgent", "prod down", "--", "true"), run("run", "--quiet", "--urgent=", "--", "true"),
	}},
	{name: "a quiet run lapses", steps: []func(*lines){
		func(h *lines) {
			go func() {
				h.untilHeld()
				h.deliver(core.Open{Req: 0, Call: core.Call{ID: "1@1", Owner: mustOwner("test:other")}, Ask: core.Light{}})
				h.later(core.LightWaitMax)
				h.later(core.QuietHoldMax)
				h.write(filepath.Join(h.co, "go"), "")
			}()
		},
		run("run", "--quiet", "--", "/bin/sh", "-c", "while [ ! -e go ]; do sleep 0.05; done"),
	}},
	{name: "stop and rm by another owner, held, deleting", toml: devToml, steps: []func(*lines){
		run("get", "dev"),
		as("test:o2"), func(h *lines) { h.cli("stop", string(h.lease("dev"))) }, func(h *lines) { h.cli("get", string(h.lease("dev"))) },
		as("test:o1"), run("stop", "dev"), run("rm", "dev"),
		as("test:o2"), func(h *lines) { h.cli("rm", string(h.lease("dev"))) },
	}},
	{name: "deleting", toml: devToml, steps: []func(*lines){
		run("get", "dev"),
		hang(func(e core.Effect) bool { _, ok := e.(core.DeleteStep); return ok }),
		func(h *lines) {
			id := h.lease("dev")
			h.background("rm", string(id)) // answered once the lease is gone: never, here
			h.cli("get", string(id))
			h.cli("exec", string(id), "--", "/bin/echo")
		},
	}},
	{name: "a stop fails", toml: devToml, steps: []func(*lines){
		run("get", "dev"),
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if s, ok := e.(core.StopStep); ok && s.Step.StepName() == "web" {
				return core.Stopped{ID: s.ID, Index: s.Index, Err: &survives}, true
			}
			return nil, false
		}),
		run("stop", "dev"), run("ls"), run("get", "dev"),
	}},
	{name: "a delete fails", toml: devToml, steps: []func(*lines){
		run("get", "dev"),
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if s, ok := e.(core.DeleteStep); ok && s.Step.StepName() == "web" {
				return core.Deleted{ID: s.ID, Index: s.Index, Err: &survives}, true
			}
			return nil, false
		}),
		run("rm", "dev"), run("ls"), func(h *lines) { h.cli("why", string(h.lease("dev"))) },
	}},
	{name: "a run leaves processes", toml: devToml, steps: []func(*lines){
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if s, ok := e.(core.StopCall); ok {
				h.d.stoppedOf[s.Call] = []string{"node, pid 51234"}
				return core.CallStopped{Call: s.Call, Err: &survives}, true
			}
			return nil, false
		}),
		run("run", "dev", "--", "true"),
	}},
	{name: "the checkout moved", toml: devToml, steps: []func(*lines){
		head("a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"), run("get", "dev"),
		head("d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3"), run("get", "dev"),
	}},
	{name: "a need is unsatisfiable", toml: "lease = 1\n[recipe.dev]\nneeds = { db = { use = \"pg\", major = \"16\" } }\n[[recipe.dev.step]]\nproc = \"web\"\nrun = [\"true\"]\n", steps: []func(*lines){
		run("get", "dev"),
	}},
	{name: "a need fails", toml: "lease = 1\n[recipe.dev]\nneeds = { db = { use = \"pg\", major = \"17\" } }\n[[recipe.dev.step]]\nproc = \"web\"\nrun = [\"true\"]\n", steps: []func(*lines){
		failStep("postgres", core.Cause{Kind: core.KindExit, Line: "postgres exited 1 before ready"}), run("get", "dev"),
	}},
	{name: "a need's recipe changed or is gone", toml: appToml, steps: []func(*lines){
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if l, ok := e.(core.Lower); ok {
				h.write(filepath.Join(h.co, "lease.toml"), devToml+"# changed\n")
				return h.d.plan.Lower(l), true
			}
			return nil, false
		}),
		run("get", "app"),
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if l, ok := e.(core.Lower); ok {
				os.Remove(filepath.Join(h.co, "lease.toml"))
				return h.d.plan.Lower(l), true
			}
			return nil, false
		}),
		func(h *lines) { h.write(filepath.Join(h.co, "lease.toml"), appToml) },
		run("get", "app", "name=app2"),
		func(h *lines) { h.write(filepath.Join(h.co, "lease.toml"), devToml) },
		func(h *lines) { h.onLoop(func() { h.script = nil }) }, run("get", "dev"), memberOf("dev"),
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			if l, ok := e.(core.Lower); ok {
				os.Remove(filepath.Join(h.co, "lease.toml"))
				return h.d.plan.Lower(l), true
			}
			return nil, false
		}),
		run("api", "need", `{"name":"db","recipe":"dev"}`),
	}},
	{name: "lease-client/1 on a shed lease", toml: devToml, steps: []func(*lines){
		run("get", "dev"), run("stop", "dev"), memberOf("dev"), run("api", "port", `{"name":"q"}`),
	}},
	{name: "lease-client/1", toml: devToml, steps: []func(*lines){
		run("api", "hello", `{"protocol":"lease-client/1"}`), run("api", "frob"),
		run("get", "dev"), memberOf("dev"),
		run("api", "frob"), run("api", "spawn", "{}"), run("api", "spawn", `{"name":"svc","argv":["node"]}`),
		run("api", "spawn", `{"name":"svc","argv":["/bin/sleep"],"ready_within":9000}`),
		run("api", "port", `{"name":"web"}`), run("api", "port", `{"name":"exec-x"}`),
		run("api", "need", "{}"), run("api", "need", `{"name":"db","kind":"frob"}`),
		run("api", "need", `{"name":"db","kind":"pg","params":{"major":"16"}}`),
		run("api", "need", `{"name":"db","kind":"pg","params":{"frob":"1"}}`),
		run("api", "need", `{"name":"db","kind":"container","params":{"image":"redis"}}`),
		run("api", "need", `{"name":"db","recipe":"frob"}`),
		run("api", "need", `{"name":"db","recipe":"dev","params":{"flavour":1}}`),
		run("api", "port", `{"name":"p"}`), run("api", "spawn", `{"name":"p","argv":["/bin/sleep"]}`),
		script(func(h *lines, e core.Effect) (core.Input, bool) {
			switch s := e.(type) {
			case core.StartAdded:
				if s.Name == "bad" {
					return core.AddedFailed{ID: s.ID, Name: s.Name, Cause: core.Cause{Kind: core.KindExit, Line: "exited before ready"}}, true
				}
			case core.StopAdded:
				return core.AddedStopped{ID: s.ID, Name: s.Name, Err: &survives}, true
			}
			return nil, false
		}),
		run("api", "spawn", `{"name":"bad","argv":["/bin/sleep"]}`),
		run("api", "spawn", `{"name":"svc","argv":["/bin/sleep"]}`), run("api", "release", `{"name":"svc"}`),
		run("stop", "dev"),
	}},
}

func mustOwner(s string) core.OwnerURI {
	o, err := core.ParseOwner(s)
	if err != nil {
		panic(err)
	}
	return o
}
