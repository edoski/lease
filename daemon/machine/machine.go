package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/probe"
)

// Grace is how long a step's stop signal waits before KILL, unless the step
// carries its own (core.Proc.StopGrace).
const Grace = 10 * time.Second

// Machine runs the core's effects against the platform and the kinds (the
// daemon's world.Machine). Each method runs one effect, off the daemon's
// loop, and returns its one completion; a process it supervises reports its
// exit through Events. It reads no state: each effect carries what running
// it needs.
type Machine struct {
	root   core.AbsPath
	p      platform.Platform
	kinds  *kind.Registry
	ids    *IDs
	self   string
	inputs func(checkout string, globs []core.Glob) (core.Hash, error)
	clock  func() time.Time
	logf   func(format string, a ...any)
	ev     Events

	mu       sync.Mutex // guards objPorts, read by the daemon's I8 check
	objPorts map[uint16]core.LeaseMark
}

// Deps is what a machine runs on.
type Deps struct {
	Root     core.AbsPath
	Platform platform.Platform
	Kinds    *kind.Registry                                              // nil: none
	IDs      *IDs                                                        // nil: NewIDs(Root)
	Self     string                                                      // the lease binary: an exec's command runs under its exec-wrap
	Inputs   func(checkout string, globs []core.Glob) (core.Hash, error) // a job's inputs hash
	Now      func() time.Time                                            // nil is time.Now
	Log      func(format string, a ...any)                               // nil: none
	Events   Events
}

// Events is what the machine reports from its own goroutines, each as it
// happens; the daemon posts each to its loop.
type Events struct {
	Exited     func(core.Exited)                                // a supervised process exited
	ExecRoots  func(c core.CallID, roots []core.ProcHandle)     // the processes whose exits end an exec
	ExecExited func(c core.CallID, h core.ProcHandle, code int) // one of them exited
	ExecDone   func(c core.CallID, code int)                    // the exec's command is done
}

// New is a machine of deps.
func New(deps Deps) *Machine {
	m := &Machine{root: deps.Root, p: deps.Platform, kinds: deps.Kinds, ids: deps.IDs, self: deps.Self, inputs: deps.Inputs,
		clock: deps.Now, logf: deps.Log, ev: deps.Events, objPorts: map[uint16]core.LeaseMark{}}
	if m.kinds == nil {
		m.kinds, _ = kind.New()
	}
	if m.ids == nil {
		m.ids = NewIDs(m.root)
	}
	if m.clock == nil {
		m.clock = time.Now
	}
	if m.logf == nil {
		m.logf = func(string, ...any) {}
	}
	return m
}

// now is the core's instant on the machine's clock.
func (m *Machine) now() core.Instant { return core.Instant(m.clock().UnixMicro()) }

// Start runs StartStep.
func (m *Machine) Start(e core.StartStep) core.Input { return m.startStep(e) }

// Stop runs StopStep.
func (m *Machine) Stop(e core.StopStep) core.Input {
	return core.Stopped{ID: e.ID, Index: e.Index, Err: m.stopFailed("stop "+string(e.ID), m.stopStep(e))}
}

// Delete runs DeleteStep.
func (m *Machine) Delete(e core.DeleteStep) core.Input {
	return core.Deleted{ID: e.ID, Index: e.Index, Err: m.stopFailed("delete "+string(e.ID), m.deleteStep(e))}
}

// Remove runs RemoveLease.
func (m *Machine) Remove(e core.RemoveLease) core.Input {
	return core.Deleted{ID: e.ID, Index: -1, Err: m.stopFailed("remove "+string(e.ID), m.removeLease(e))}
}

// StartAdded runs StartAdded.
func (m *Machine) StartAdded(e core.StartAdded) core.Input { return m.startAdded(e) }

// StopAdded runs StopAdded.
func (m *Machine) StopAdded(e core.StopAdded) core.Input {
	return core.AddedStopped{ID: e.ID, Name: e.Name, Err: m.stopFailed("stop "+string(e.ID)+" "+e.Name, m.stopAdded(e))}
}

// Exec is an exec's command as its CLI asked it, with the CLI's stdio,
// which the start owns from here on.
type Exec struct {
	Argv    []string
	Cwd     string
	Exports []core.EnvVar
	Fds     []int
}

// StartExec runs StartExec: x is the command, zero when its CLI is gone.
func (m *Machine) StartExec(e core.StartExec, x Exec) core.Input {
	m.startExec(e, x)
	return core.ExecStarted{Call: e.Call}
}

// StopCall runs StopCall, and returns what it stopped, for the CLI's line.
func (m *Machine) StopCall(e core.StopCall) (core.Input, []string) {
	stopped, err := m.stopCall(e)
	return core.CallStopped{Call: e.Call, Err: m.stopFailed("stop call "+string(e.Call), err)}, stopped
}

// stopFailed is a stop's or delete's error as the core's Cause: the core
// then keeps what it stopped as what may still run (§2.2).
func (m *Machine) stopFailed(what string, err error) *core.Cause {
	if err == nil {
		return nil
	}
	m.logf("%s: %v", what, err)
	return &core.Cause{Kind: core.KindStopFailed, Line: err.Error()}
}

// ---------- steps ----------

// LeaseDir is a lease's folder under root.
func LeaseDir(root core.AbsPath, k core.Key) string { return filepath.Join(string(root), string(k)) }

// LogDir is the folder of a lease's step logs.
func LogDir(root core.AbsPath, k core.Key) string { return filepath.Join(LeaseDir(root, k), ".logs") }

func (m *Machine) leaseDir(k core.Key) string { return LeaseDir(m.root, k) }

func (m *Machine) logPath(k core.Key, step string) string {
	return filepath.Join(LogDir(m.root, k), step+".log")
}

// env is a step's environment as the core built it from nothing (§5.2): the
// plan's PATH and the caller's login variables, the step's, TMPDIR last.
func env(vars []core.EnvVar) []string {
	out := make([]string, len(vars))
	for i, v := range vars {
		out[i] = v.Key + "=" + string(v.Value)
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

func fail(e core.StartStep, c core.CauseKind, err error) core.Input {
	return core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: c, Line: err.Error()}}
}

// failed is a kind's failed start of its step.
func failed(e core.StartStep, f *kind.Failed) core.Input {
	return core.StartFailed{ID: e.ID, Index: e.Index, Cause: f.Cause, Tail: f.Tail}
}

func (m *Machine) startStep(e core.StartStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Within)*time.Second)
	defer cancel()
	switch st := e.Step.(type) {
	case core.Dir:
		run, err := m.mkdir(e.Key, st.Name)
		if err != nil {
			return fail(e, core.KindJob, err)
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: run}
	case core.Template:
		t, ok := m.kinds.Templates(st.Kind)
		if !ok {
			return fail(e, core.KindJob, fmt.Errorf("no template kind %q", st.Kind))
		}
		cl, f := t.StartTemplate(ctx, e.Key, st, env(e.Env))
		if f != nil {
			return failed(e, f)
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: cl}
	case core.Object:
		o, ok := m.kinds.Objects(st.Driver)
		if !ok {
			return fail(e, core.KindToolchain, fmt.Errorf("no kind runs %s objects", st.Driver))
		}
		up, f := o.StartObject(ctx, e.Key, e.Mark, st.Spec)
		if f != nil {
			return failed(e, f)
		}
		m.CacheObject(e.Mark, up)
		return core.Started{ID: e.ID, Index: e.Index, Run: up}
	case core.Proc:
		if e.Restart {
			if err := m.stopProcs(e.Key, st.Name, st.Stop, st.StopSignal, st.StopGrace, e.Hook, e.Env, string(e.Cwd)); err != nil {
				return fail(e, core.KindStopFailed, err) // never a second copy over what still runs
			}
		}
		h, exit, err := m.spawn(e.Key, st.Name, st.Exe, st.Argv, e.Env, string(e.Cwd), nil)
		if err != nil {
			return fail(e, core.KindExit, err)
		}
		if err := m.ready(ctx, e.Key, st.Name, st.Ready, e.ReadyPort, e.Env, exit); err != nil {
			c := killedAfter(causeOf(err), m.p.Kill(e.Key, st.Name, "KILL", 0))
			return core.StartFailed{ID: e.ID, Index: e.Index, Cause: c, Tail: m.tail(e.Key, st.Name)}
		}
		var ids []core.SysVID
		if a, ok := m.kinds.AtReady(st.Kind); ok {
			var err error
			if ids, err = a.AtReady(st, core.AbsPath(m.leaseDir(e.Key)), h.Pid); err != nil {
				m.logf("at ready %s/%s: %v", e.ID, st.Name, err)
			}
		}
		m.watchProc(e.ID, st.Name, h, exit)
		return core.Started{ID: e.ID, Index: e.Index, Run: core.ProcUp{H: h, Since: m.now(), SysV: ids}}
	case core.Job:
		return m.startJob(ctx, e, st)
	default:
		return fail(e, core.KindJob, fmt.Errorf("no start for %T", st))
	}
}

// killedAfter is a failed start's cause once the kill of what it left ran:
// when that kill failed too, the step may still run, and the cause says so,
// so the core keeps it as one that does (§2.2).
func killedAfter(c core.Cause, kill error) core.Cause {
	if kill == nil || c.Kind == core.KindStopFailed {
		return c
	}
	return core.Cause{Kind: core.KindStopFailed, Line: fmt.Sprintf("%v, after %s: %s", kill, c.Kind, c.Line)}
}

func causeOf(err error) core.Cause {
	var c *causeErr
	if errors.As(err, &c) {
		return c.c
	}
	return core.Cause{Kind: core.KindNotReady, Line: err.Error()}
}

type causeErr struct{ c core.Cause }

func (c *causeErr) Error() string { return string(c.c.Kind) + ": " + c.c.Line }

// mkdir makes a lease folder, refusing a link where it should be (I14).
func (m *Machine) mkdir(k core.Key, name string) (core.DirMade, error) {
	path := filepath.Join(m.leaseDir(k), name)
	if fi, err := os.Lstat(path); err == nil && !fi.IsDir() { // guard:I14
		return core.DirMade{}, fmt.Errorf("%s exists and is no folder", path)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return core.DirMade{}, err
	}
	dev, ino, err := devIno(path)
	if err != nil {
		return core.DirMade{}, err
	}
	return core.DirMade{Path: core.AbsPath(path), Dev: dev, Ino: ino}, nil
}

func devIno(path string) (uint64, uint64, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("no stat")
	}
	return uint64(st.Dev), uint64(st.Ino), nil
}

// spawn starts one process of a step, its output appended to the step's log.
func (m *Machine) spawn(k core.Key, step string, exe core.AbsPath, argv []core.Word, vars []core.EnvVar, cwd string, stdout *os.File) (core.ProcHandle, <-chan core.ExitInfo, error) {
	if _, err := os.Stat(string(exe)); err != nil {
		return core.ProcHandle{}, nil, &causeErr{core.Cause{Kind: core.KindToolchain, Line: fmt.Sprintf("%s is gone since the lease started", exe)}}
	}
	logf, err := m.openLog(k, step)
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	defer logf.Close()
	out := logf
	if stdout != nil {
		out = stdout
	}
	h, err := m.p.Spawn(k, step, platform.SpawnSpec{Exe: exe, Argv: words(argv), Env: env(vars), Dir: core.AbsPath(cwd), Stdio: [3]*os.File{nil, out, logf}})
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	return h, m.p.Watch(h), nil
}

func (m *Machine) openLog(k core.Key, step string) (*os.File, error) {
	path := m.logPath(k, step)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// Tail is a step log's last eight lines.
func Tail(root core.AbsPath, k core.Key, step string) []string {
	return LastLines(filepath.Join(LogDir(root, k), step+".log"), 8, "")
}

func (m *Machine) tail(k core.Key, step string) []string { return Tail(m.root, k, step) }

// LastLines is a log's last n lines, only those containing grep if it is
// not "".
func LastLines(path string, n int, grep string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if len(b) > 1<<20 {
		b = b[len(b)-1<<20:]
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if grep == "" || strings.Contains(l, grep) {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// Watch reports the exit of a process the machine started before, as a
// recovered state says it runs.
func (m *Machine) Watch(id core.LeaseID, step string, h core.ProcHandle) {
	m.watchProc(id, step, h, m.p.Watch(h))
}

// watchProc reports the process's exit to the core.
func (m *Machine) watchProc(id core.LeaseID, step string, h core.ProcHandle, exit <-chan core.ExitInfo) {
	go func() {
		x := <-exit
		m.ev.Exited(core.Exited{ID: id, Step: step, H: h, Exit: x})
	}()
}

// ready waits for the step's probe, bounded by ctx; an exit first fails it.
// port is the one a tcp or http probe dials, as the core resolved it.
func (m *Machine) ready(ctx context.Context, k core.Key, step string, pr core.Probe, port uint16, vars []core.EnvVar, exit <-chan core.ExitInfo) error {
	try := func() bool { return false }
	switch pr := pr.(type) {
	case core.ProbeNone:
		return nil
	case core.ProbeTCP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return dialOK(ctx, int(port)) }
	case core.ProbeHTTP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return httpOK(ctx, int(port), pr.Path) }
	case core.ProbeCmd:
		argv := words(pr.Argv)
		try = func() bool {
			if len(argv) == 0 {
				return false
			}
			h, err := m.p.Spawn(k, step, platform.SpawnSpec{Exe: core.AbsPath(argv[0]), Argv: argv, Env: env(vars), Dir: core.AbsPath(m.leaseDir(k))})
			if err != nil {
				return false
			}
			select {
			case x := <-m.p.Watch(h):
				return x.Code == 0
			case <-ctx.Done():
				return false
			}
		}
	}
	for wait := 10 * time.Millisecond; ; wait = min(wait*2, 250*time.Millisecond) {
		if try() {
			return nil
		}
		select {
		case x := <-exit:
			return &causeErr{core.Cause{Kind: core.KindExit, Line: fmt.Sprintf("%s exited %d before ready", step, x.Code)}}
		case <-ctx.Done():
			return &causeErr{core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("%s not ready within its bound", step)}}
		case <-time.After(wait): // the readiness bound's retry, not a lifecycle timer
		}
	}
}

func dialOK(ctx context.Context, port int) bool {
	var dl net.Dialer
	c, err := dl.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func httpOK(ctx context.Context, port int, path string) bool {
	var dl net.Dialer
	addr := "127.0.0.1:" + strconv.Itoa(port)
	c, err := dl.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	code, err := probe.Status(ctx, c, addr, path)
	return err == nil && code < 500
}

// hook runs a step's graceful-stop hook in its unit, bounded by its Within
// (at most 60 s); a hook that overruns is stopped, and the stop goes on.
func (m *Machine) hook(k core.Key, step string, h core.Hook, vars []core.EnvVar, cwd string) error {
	if len(h.Argv) == 0 {
		return nil
	}
	argv := words(h.Argv)
	within := time.Duration(h.Within) * time.Second
	if within <= 0 {
		within = time.Duration(core.MaxStopWithin) * time.Second
	}
	_, exit, err := m.spawn(k, step+".stop", core.AbsPath(argv[0]), h.Argv, vars, cwd, nil)
	if err != nil {
		m.logf("hook %s/%s: %v", k, step, err)
		return nil // a hook that cannot start leaves nothing; the stop goes on
	}
	select {
	case <-exit:
	case <-time.After(within): // the hook's bound
		m.logf("hook %s/%s overran %s", k, step, within)
	}
	if err := m.p.Kill(k, step+".stop", "KILL", 0); err != nil { // what the hook left
		return fmt.Errorf("stop hook: %w", err)
	}
	return nil
}

// stopProcs stops a proc or job step's processes: its hook first when
// asked, then its stop signal and grace, then KILL. An error: something of
// the step may still run.
func (m *Machine) stopProcs(k core.Key, step string, h core.Hook, sig core.Signal, grace core.Seconds, hook bool, vars []core.EnvVar, cwd string) error {
	var herr error
	if hook {
		herr = m.hook(k, step, h, vars, cwd)
	}
	if err := m.kill(k, step, sig, grace); err != nil {
		return err
	}
	return herr
}

// kill sends a step's stop signal, TERM by default, and KILLs what is left
// once its grace, Grace by default, is over.
func (m *Machine) kill(k core.Key, step string, sig core.Signal, grace core.Seconds) error {
	if sig == "" {
		sig = "TERM"
	}
	wait := Grace
	if grace > 0 {
		wait = time.Duration(grace) * time.Second
	}
	return m.p.Kill(k, step, sig, wait)
}

func (m *Machine) startJob(ctx context.Context, e core.StartStep, st core.Job) core.Input {
	cwd := string(e.Cwd)
	converge := st.Leaves && st.Converges && e.Restart
	if e.Restart && !converge {
		if err := m.stopProcs(e.Key, st.Name, st.Stop, "TERM", 0, e.Hook, e.Env, cwd); err != nil {
			return fail(e, core.KindStopFailed, err)
		}
	}
	out, err := m.runJob(ctx, e, st, cwd)
	if err != nil && converge {
		// the rerun over live leftovers failed: stop them, hook first, run once more (§2.2)
		if kerr := m.stopProcs(e.Key, st.Name, st.Stop, "TERM", 0, true, e.Env, cwd); kerr != nil {
			return core.StartFailed{ID: e.ID, Index: e.Index, Cause: killedAfter(causeOf(err), kerr), Tail: m.tail(e.Key, st.Name)}
		}
		out, err = m.runJob(ctx, e, st, cwd)
	}
	if err != nil {
		c := causeOf(err)
		if !st.Leaves || !converge {
			c = killedAfter(c, m.p.Kill(e.Key, st.Name, "KILL", 0))
		}
		return core.StartFailed{ID: e.ID, Index: e.Index, Cause: c, Tail: m.tail(e.Key, st.Name)}
	}
	hash, err := m.inputs(string(e.Checkout), st.Inputs)
	if err != nil {
		return fail(e, core.KindJob, err)
	}
	return core.Started{ID: e.ID, Index: e.Index, Run: core.JobDone{InputsHash: hash, Out: out}}
}

// runJob runs a job to its end and reads its output; a launcher's leaves
// stay in its unit. A JSON job's stdout is a file in the lease's folder,
// read when the job exits: a pipe would be inherited by the leaves, and
// with the daemon gone their next write to it would kill them (EPIPE).
func (m *Machine) runJob(ctx context.Context, e core.StartStep, st core.Job, cwd string) (map[string]string, error) {
	var stdout *os.File
	outPath := filepath.Join(m.leaseDir(e.Key), ".logs", st.Name+".out")
	if st.Output.Kind == core.OutputJSON {
		os.MkdirAll(filepath.Dir(outPath), 0o700)
		f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		stdout = f
	}
	_, exit, err := m.spawn(e.Key, st.Name, st.Exe, st.Argv, e.Env, cwd, stdout)
	if err != nil {
		return nil, err
	}
	var printed []byte
	select {
	case x := <-exit:
		if stdout != nil {
			printed, _ = os.ReadFile(outPath) // at the exit: what the job printed, before any leaf writes
		}
		if x.Code != 0 || x.Signal != "" {
			return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: fmt.Sprintf("%s exited %d%s", st.Name, x.Code, SigText(x.Signal))}}
		}
	case <-ctx.Done():
		c := core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("job %s not done within %ds", st.Name, e.Within)}
		return nil, &causeErr{killedAfter(c, m.p.Kill(e.Key, st.Name, "KILL", 0))}
	}
	if err := m.ready(ctx, e.Key, st.Name, st.Ready, e.ReadyPort, e.Env, nil); err != nil {
		return nil, err
	}
	switch st.Output.Kind {
	case core.OutputJSON:
		return flatten(lastJSON(printed))
	case core.OutputFile:
		b, err := os.ReadFile(string(st.Output.File))
		if err != nil {
			return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: fmt.Sprintf("%s wrote no %s", st.Name, st.Output.File)}}
		}
		return flatten(b)
	case core.OutputNone:
	}
	return map[string]string{}, nil
}

// SigText is a signal as an exit's line adds it.
func SigText(s core.Signal) string {
	if s == "" {
		return ""
	}
	return " (" + string(s) + ")"
}

// lastJSON is the JSON document a job printed: its whole stdout, or failing
// that its last line that parses.
func lastJSON(b []byte) []byte {
	if json.Valid(bytes.TrimSpace(b)) {
		return bytes.TrimSpace(b)
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := bytes.TrimSpace(lines[i]); len(l) > 0 && json.Valid(l) {
			return l
		}
	}
	return nil
}

// flatten turns a JSON document into ${out.<path>} values: each scalar by
// its dotted path, arrays by index.
func flatten(b []byte) (map[string]string, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: "its output is no JSON document"}}
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		key := func(k string) string {
			if prefix == "" {
				return k
			}
			return prefix + "." + k
		}
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(key(k), x)
			}
		case []any:
			for i, x := range v {
				walk(key(strconv.Itoa(i)), x)
			}
		case string:
			out[prefix] = v
		case float64:
			out[prefix] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			out[prefix] = strconv.FormatBool(v)
		case nil:
		}
	}
	walk("", v)
	return out, nil
}

// stopStep: the step's hook, then its processes, then a scratch folder;
// an object stops, keeping its data; a template's cut build stops as its
// kind stops it.
func (m *Machine) stopStep(e core.StopStep) error {
	k := e.Key
	switch st := e.Step.(type) {
	case core.Proc:
		return m.stopProcs(k, st.Name, st.Stop, st.StopSignal, st.StopGrace, true, e.Env, string(e.Cwd))
	case core.Job:
		return m.stopProcs(k, st.Name, st.Stop, "TERM", 0, true, e.Env, string(e.Cwd))
	case core.Template:
		return m.stopTemplate(k, st)
	case core.Object:
		o, ok := m.kinds.Objects(st.Driver)
		if !ok {
			return fmt.Errorf("object %s: no kind runs %s objects", e.Mark.Step, st.Driver)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := o.StopObject(ctx, k, e.Mark); err != nil {
			return fmt.Errorf("object %s: %w", e.Mark.Step, err) // it may still run, and serve its ports
		}
		m.uncacheObject(e.Mark)
	case core.Dir:
		if st.Class == core.Scratch {
			if made, ok := e.Run.(core.DirMade); ok {
				m.removeDir(k, made)
			}
		}
	case core.Port, core.Need:
	}
	return nil
}

// deleteStep: no hooks; stop signal and grace, then KILL; data goes, the
// object goes, the SysV ids a kind recorded at ready are reclaimed by it
// (§5.1). An error: a process of the step may still run.
func (m *Machine) deleteStep(e core.DeleteStep) error {
	switch st := e.Step.(type) {
	case core.Proc:
		if err := m.kill(e.Key, st.Name, st.StopSignal, st.StopGrace); err != nil {
			return err // its SysV ids stay recorded for the retry
		}
		var pid int
		var ids []core.SysVID
		switch run := e.Run.(type) {
		case core.ProcUp:
			pid, ids = run.H.Pid, run.SysV
		case core.ProcDown:
			pid, ids = run.Last.Pid, run.SysV
		default:
		}
		if a, ok := m.kinds.AtReady(st.Kind); ok && len(ids) > 0 {
			if err := a.Reclaim(pid, ids); err != nil {
				m.logf("reclaim %s: %v", e.ID, err)
			}
		}
	case core.Job:
		return m.p.Kill(e.Key, st.Name, "TERM", Grace)
	case core.Template:
		return m.stopTemplate(e.Key, st)
	case core.Object:
		o, ok := m.kinds.Objects(st.Driver)
		if !ok {
			return fmt.Errorf("object %s: no kind runs %s objects", e.Mark.Step, st.Driver)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := o.DestroyObject(ctx, e.Key, e.Mark); err != nil {
			return fmt.Errorf("object %s: %w", e.Mark.Step, err)
		}
		m.uncacheObject(e.Mark)
	case core.Dir:
		if made, ok := e.Run.(core.DirMade); ok {
			m.removeDir(e.Key, made)
		}
	case core.Port, core.Need:
	}
	return nil
}

// stopTemplate stops a template step as its kind does; one no kind runs
// stops by TERM and Grace, so a delete still ends.
func (m *Machine) stopTemplate(k core.Key, t core.Template) error {
	if tk, ok := m.kinds.Templates(t.Kind); ok {
		return tk.StopTemplate(k, t)
	}
	return m.p.Kill(k, t.Name, "TERM", Grace)
}

// removeDir removes a lease folder only if it is still the one the core
// made, inside the lease's folder, never following a link (I3, I14).
func (m *Machine) removeDir(k core.Key, made core.DirMade) {
	base := m.leaseDir(k) + string(filepath.Separator)
	if !strings.HasPrefix(string(made.Path), base) { // guard:I14
		m.logf("refused to remove %s: outside %s", made.Path, base)
		return
	}
	dev, ino, err := devIno(string(made.Path))
	if err != nil {
		return
	}
	if !made.Same(dev, ino) { // guard:I3
		m.logf("refused to remove %s: not the folder the lease made", made.Path)
		return
	}
	os.RemoveAll(string(made.Path))
}

// removeLease kills every member, destroys every object labelled with the
// lease, and removes its folder (and on Linux its slice). When a member or
// an object may survive, the folder and its plan.json stay: the retry, and
// the reconcile pass after a lost journal, find the lease by them.
func (m *Machine) removeLease(e core.RemoveLease) error {
	if err := m.p.Kill(e.Key, "", "TERM", Grace); err != nil {
		return err
	}
	for _, o := range m.kinds.EveryObjects() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := o.DestroyLease(ctx, e.Key, e.ID)
		cancel()
		if err != nil {
			return fmt.Errorf("%s objects: %w", o.DriverName(), err) // the folder stays with them, as with a survivor
		}
	}
	dir := m.leaseDir(e.Key)
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		if err := os.RemoveAll(dir); err != nil { // RemoveAll never follows a link it meets
			return err
		}
	}
	m.ids.drop(e.Key)
	return nil
}

// ---------- added procs (lease-client/1) ----------

func (m *Machine) startAdded(e core.StartAdded) core.Input {
	// idempotent by mark: what a start lost in a crash left goes first, and
	// a start never spawns a second copy over what survives that kill
	if err := m.p.Kill(e.Key, e.Name, "KILL", 0); err != nil {
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: core.Cause{Kind: core.KindStopFailed, Line: err.Error()}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Proc.ReadyWithin)*time.Second)
	defer cancel()
	cwd := m.leaseDir(e.Key)
	if e.Proc.Cwd != "" {
		if filepath.IsAbs(string(e.Proc.Cwd)) {
			cwd = string(e.Proc.Cwd)
		} else {
			cwd = filepath.Join(cwd, string(e.Proc.Cwd))
		}
	}
	h, exit, err := m.spawn(e.Key, e.Name, e.Proc.Exe, e.Proc.Argv, e.Env, cwd, nil)
	if err != nil {
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: causeOf(err)}
	}
	if err := m.ready(ctx, e.Key, e.Name, e.Proc.Ready, e.ReadyPort, e.Env, exit); err != nil {
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: killedAfter(causeOf(err), m.p.Kill(e.Key, e.Name, "KILL", 0))}
	}
	m.watchProc(e.ID, e.Name, h, exit)
	return core.AddedUp{ID: e.ID, Name: e.Name, Run: core.ProcUp{H: h, Since: m.now()}}
}

func (m *Machine) stopAdded(e core.StopAdded) error {
	return m.stopProcs(e.Key, e.Name, e.Proc.Stop, e.Proc.StopSignal, e.Proc.StopGrace, e.Hook, e.Env, m.leaseDir(e.Key))
}

// ---------- calls ----------

// startExec runs an exec's command as step exec-<call>, through lease's own
// exec-wrap, which records the command's exit code where a restarted
// daemon finds it. Idempotent by its mark: a recorded exit or a live member
// is the command already started.
func (m *Machine) startExec(e core.StartExec, x Exec) {
	var files []*os.File // this start owns the CLI's stdio; the child keeps its own copies
	for _, fd := range x.Fds {
		files = append(files, os.NewFile(uintptr(fd), "stdio"))
	}
	defer func() { // held here, the CLI's pipes would never see their end
		for _, f := range files {
			f.Close()
		}
	}()
	status := filepath.Join(string(core.TmpDir(m.root, e.Key, e.Mark.Step)), "exit")
	if code, ok := readExit(status); ok {
		m.ev.ExecDone(e.Call, code)
		return
	}
	dir := string(core.TmpDir(m.root, e.Key, e.Mark.Step))
	if g := readPgid(dir); g.id > 0 {
		// started before a restart: the wrap, its recorded root, still runs
		h := core.ProcHandle{Pid: g.id, StartUs: g.start}
		if !m.p.Same(h) {
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed // the wrap died without recording its command's end
			}
			m.ev.ExecDone(e.Call, code)
			return
		}
		exit := m.p.Watch(h)
		m.ev.ExecRoots(e.Call, []core.ProcHandle{h})
		go func() {
			<-exit
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed
			}
			m.ev.ExecExited(e.Call, h, code)
		}()
		return
	}
	if ms := m.stepMembers(e.Key, e.Mark.Step); len(ms) > 0 {
		// a crash fell between the wrap's spawn and its record: the command
		// runs, so it is never started twice; its members end the exec
		for _, h := range ms {
			go func() {
				<-m.p.Watch(h)
				code, ok := readExit(status)
				if !ok {
					code = wireRunFailed
				}
				m.ev.ExecExited(e.Call, h, code)
			}()
		}
		m.ev.ExecRoots(e.Call, ms)
		return
	}
	if len(files) < 3 || len(x.Argv) == 0 {
		m.ev.ExecDone(e.Call, wireRunFailed)
		return
	}
	stdio := [3]*os.File{files[0], files[1], files[2]}
	argv := append([]string{m.self, "exec-wrap", status, "--"}, x.Argv...)
	cwd := x.Cwd
	if cwd == "" {
		cwd = m.leaseDir(e.Key)
	}
	vars := append(slices.Clone(e.Env), x.Exports...)
	h, err := m.p.Spawn(e.Key, e.Mark.Step, platform.SpawnSpec{Exe: core.AbsPath(m.self), Argv: argv, Env: env(vars), Dir: core.AbsPath(cwd), Stdio: stdio})
	if err != nil {
		m.logf("exec %s: %v", e.Call, err)
		m.ev.ExecDone(e.Call, wireRunFailed)
		return
	}
	writePgid(string(core.TmpDir(m.root, e.Key, e.Mark.Step)), group{id: h.Pid, start: h.StartUs}) // the wrap leads its own session
	exit := m.p.Watch(h)
	m.ev.ExecRoots(e.Call, []core.ProcHandle{h})
	go func() {
		x := <-exit
		code, ok := readExit(status)
		if !ok {
			code = x.Code // a wrap that could not start its command exits 127
			if x.Signal != "" || x.Code < 0 {
				code = wireRunFailed // it died without recording its command's end
			}
		}
		m.ev.ExecExited(e.Call, h, code)
	}()
}

const wireRunFailed = 125

func readExit(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return n, err == nil
}

// stopCall stops everything carrying the call's mark and its exec step, and
// removes the call's folder. It returns what it stopped, for the CLI's line,
// and an error when something carrying the mark may survive.
func (m *Machine) stopCall(e core.StopCall) ([]string, error) {
	var stopped []string
	seen := map[int]bool{}
	describe := func(pids []int) {
		for _, pid := range pids {
			if !seen[pid] {
				seen[pid] = true
				stopped = append(stopped, fmt.Sprintf("%s, pid %d", ProcName(pid), pid))
			}
		}
	}
	callDir := string(core.CallTmpDir(m.root, e.Call))
	describe(groupMembers(readPgid(callDir)))
	found, kerr := m.p.KillCall(e.Call, "TERM", Grace)
	for _, h := range found {
		describe([]int{h.Pid})
	}
	killGroup(readPgid(callDir), Grace)
	if e.Exec != "" {
		step := "exec-" + string(e.Call)
		left := m.stepMembers(e.Key, step)
		if len(left) > 0 {
			if err := m.p.Kill(e.Key, step, "TERM", Grace); err != nil {
				kerr = errors.Join(kerr, err)
			}
		}
		killGroup(readPgid(string(core.TmpDir(m.root, e.Key, step))), Grace)
		os.RemoveAll(string(core.TmpDir(m.root, e.Key, step)))
		os.Remove(m.logPath(e.Key, step))
	}
	dir := string(core.CallTmpDir(m.root, e.Call))
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		os.RemoveAll(dir)
	}
	return stopped, kerr
}

// ---------- reads of the machine ----------

// stepMembers is the live members of one step of a lease.
func (m *Machine) stepMembers(k core.Key, step string) []core.ProcHandle {
	ms, err := m.p.Members(k)
	if err != nil {
		return nil
	}
	var out []core.ProcHandle
	for _, h := range ms {
		if mark, _, ok := m.p.MemberOf(h.Pid); ok {
			if lm, ok := mark.(core.LeaseMark); ok && lm.Step == step {
				out = append(out, h)
			}
		}
	}
	return out
}

// ProcName is a process's command name, for messages.
func ProcName(pid int) string {
	b, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "?"
	}
	return filepath.Base(strings.TrimSpace(string(b)))
}

// ---------- the objects' ports, for I8 ----------

// CacheObject records an object's published loopback ports as its own: a
// start's, or one a recovered state says runs. The daemon's I8 check finds
// them by ObjectAt, since the engine's own listing costs 21 to 103 ms
// (docs/container.md).
func (m *Machine) CacheObject(mark core.LeaseMark, up core.ObjectUp) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range up.Out {
		if len(k) < 5 || k[:5] != "addr." {
			continue
		}
		if ap, err := netip.ParseAddrPort(v); err == nil && ap.Addr().IsLoopback() {
			m.objPorts[ap.Port()] = mark
		}
	}
}

func (m *Machine) uncacheObject(mark core.LeaseMark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p, x := range m.objPorts {
		if x == mark {
			delete(m.objPorts, p)
		}
	}
}

// ObjectAt names the object that publishes port, if one of the machine's
// running objects does.
func (m *Machine) ObjectAt(port uint16) (core.LeaseMark, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mark, ok := m.objPorts[port]
	return mark, ok
}
