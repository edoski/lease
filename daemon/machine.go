package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/probe"
	"github.com/edoski/lease/world"
)

// The machine runs the core's effects against the platform, the kinds and
// the clients (world.Machine). Each effect runs on its own goroutine and
// posts its one completion back to the loop.

// Grace is how long a step's stop signal waits before KILL; Postgres waits
// pg.StopGrace (§5.1).
const Grace = 10 * time.Second

func (d *Daemon) Run(j world.Job, done func(core.Input)) {
	d.fault.at("effect")
	d.inflight++
	finish := func(in core.Input) {
		d.post(func() {
			d.inflight--
			d.fault.at("done")
			done(in)
			d.afterReduce()
		})
	}
	switch e := j.Effect.(type) {
	case core.StartStep:
		d.setID(e.Key, e.ID)
		go func() { finish(d.startStep(e)) }()
	case core.StopStep:
		go func() {
			err := d.stopStep(e.Key, e.Step, e.Run)
			finish(core.Stopped{ID: e.ID, Index: e.Index, Err: d.stopFailed("stop "+string(e.ID), err)})
		}()
	case core.DeleteStep:
		go func() {
			err := d.deleteStep(e)
			finish(core.Deleted{ID: e.ID, Index: e.Index, Err: d.stopFailed("delete "+string(e.ID), err)})
		}()
	case core.RemoveLease:
		go func() {
			err := d.removeLease(e)
			finish(core.Deleted{ID: e.ID, Index: -1, Err: d.stopFailed("remove "+string(e.ID), err)})
		}()
	case core.Lower:
		go func() {
			in := d.lower(e)
			if lw, ok := in.(core.Lowered); ok && lw.Err == nil {
				n := portSteps(lw.Plan) + 8
				d.post(func() { d.probeBusy(n) })
			}
			finish(in)
		}()
	case core.CheckListeners:
		finish(d.check(e)) // inline: it is the ready get's own path
	case core.StartAdded:
		d.setID(e.Key, e.ID)
		go func() { finish(d.startAdded(e)) }()
	case core.StopAdded:
		go func() {
			err := d.stopAdded(e)
			finish(core.AddedStopped{ID: e.ID, Name: e.Name, Err: d.stopFailed("stop "+string(e.ID)+" "+e.Name, err)})
		}()
	case core.StartExec:
		d.setID(e.Key, e.ID)
		cc := d.calls[e.Call]
		var fds []int
		if cc != nil {
			fds, cc.fds = cc.fds, nil // the start owns them now, taken on the loop
		}
		go func() { d.startExec(e, cc, fds); finish(core.ExecStarted{Call: e.Call}) }()
	case core.StopCall:
		d.stopping[e.Call] = true
		go func() {
			stopped, err := d.stopCall(e)
			d.post(func() { d.stoppedOf[e.Call] = stopped })
			finish(core.CallStopped{Call: e.Call, Err: d.stopFailed("stop call "+string(e.Call), err)})
		}()
	case core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
		panic(fmt.Sprintf("daemon: the executor ran %T as an effect", e)) // the executor writes, replies and asks these itself
	}
}

// stopFailed is a stop's or delete's error as the core's Cause: the core
// then keeps what it stopped as what may still run (§2.2).
func (d *Daemon) stopFailed(what string, err error) *core.Cause {
	if err == nil {
		return nil
	}
	d.logf("%s: %v", what, err)
	return &core.Cause{Kind: core.StopFailed, Line: err.Error()}
}

// ---------- steps ----------

func (d *Daemon) leaseDir(k core.Key) string { return filepath.Join(string(d.root), string(k)) }

func (d *Daemon) logPath(k core.Key, step string) string {
	return filepath.Join(d.leaseDir(k), ".logs", step+".log")
}

// env is a step's environment: PATH, then the login variables from the
// daemon's own, then the step's, TMPDIR last (§5.2).
func env(vars []core.EnvVar) []string {
	out := []string{}
	rest := vars
	if len(vars) > 0 && vars[0].Key == "PATH" {
		out = append(out, "PATH="+string(vars[0].Value))
		rest = vars[1:]
	}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TZ"} {
		if slices.ContainsFunc(rest, func(v core.EnvVar) bool { return v.Key == k }) {
			continue
		}
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	for _, v := range rest {
		out = append(out, v.Key+"="+string(v.Value))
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

func fail(e core.StartStep, kind string, err error) core.Input {
	return core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: kind, Line: err.Error()}}
}

// cwdOf is a step's working directory: its cwd inside the checkout, or the
// lease's folder for a lease with no checkout.
func (d *Daemon) cwdOf(k core.Key, l planSource, rel core.RelPath) string {
	if l.checkout == "" {
		return d.leaseDir(k)
	}
	return filepath.Join(l.checkout, string(rel))
}

type planSource struct{ checkout string }

func (d *Daemon) sourceOf(id core.LeaseID) planSource {
	ch := make(chan planSource, 1)
	d.post(func() {
		if l := d.exe.State().Leases[id]; l != nil {
			ch <- planSource{checkout: string(l.Plan.Source.Checkout)}
			return
		}
		ch <- planSource{}
	})
	return <-ch
}

func (d *Daemon) startStep(e core.StartStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Within)*time.Second)
	defer cancel()
	switch st := e.Step.(type) {
	case core.Dir:
		run, err := d.mkdir(e.Key, st.Name)
		if err != nil {
			return fail(e, "job", err)
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: run}
	case core.Template:
		if st.Kind != "pg" {
			return fail(e, "job", fmt.Errorf("no template kind %q", st.Kind))
		}
		cl, _, err := d.store.Start(ctx, d.p, e.Key, st, env(e.Env))
		if err != nil {
			return fail(e, "not-ready", err)
		}
		return core.Started{ID: e.ID, Index: e.Index, Run: cl}
	case core.Object:
		if d.ctr == nil {
			return fail(e, "toolchain", errors.New("no container engine on this machine; next: lease setup container"))
		}
		up, err := d.ctr.Start(ctx, e.Key, e.Mark, st.Spec)
		if err != nil {
			c := container.CauseOf(err, "job")
			var ce *container.Error
			var tail []string
			if errors.As(err, &ce) {
				tail = ce.Tail
			}
			return core.StartFailed{ID: e.ID, Index: e.Index, Cause: c, Tail: tail}
		}
		d.cacheObject(e.Mark, up)
		return core.Started{ID: e.ID, Index: e.Index, Run: up}
	case core.Proc:
		src := d.sourceOf(e.ID)
		if e.Restart {
			d.stopProcs(e.Key, st.Name, st.Stop, st.StopSignal, e.Hook, e.Env, src, st.Cwd)
		}
		h, exit, err := d.spawn(e.Key, st.Name, st.Exe, st.Argv, e.Env, d.cwdOf(e.Key, src, st.Cwd), nil)
		if err != nil {
			return fail(e, "exit", err)
		}
		if err := d.ready(ctx, e.ID, e.Key, st.Name, st.Ready, e.Env, exit); err != nil {
			d.p.Kill(e.Key, st.Name, "KILL", 0)
			return core.StartFailed{ID: e.ID, Index: e.Index, Cause: causeOf(err), Tail: d.tail(e.Key, st.Name)}
		}
		var ids []core.SysVID
		if st.Name == pg.StepPostgres {
			ids, _ = pg.AtReady(st.Name, core.AbsPath(d.leaseDir(e.Key)), h.Pid)
		}
		d.watchProc(e.ID, st.Name, h, exit)
		return core.Started{ID: e.ID, Index: e.Index, Run: core.ProcUp{H: h, Since: now(), SysV: ids}}
	case core.Job:
		return d.startJob(ctx, e, st)
	default:
		return fail(e, "job", fmt.Errorf("no start for %T", st))
	}
}

func causeOf(err error) core.Cause {
	var c *causeErr
	if errors.As(err, &c) {
		return c.c
	}
	return core.Cause{Kind: "not-ready", Line: err.Error()}
}

type causeErr struct{ c core.Cause }

func (c *causeErr) Error() string { return c.c.Kind + ": " + c.c.Line }

// mkdir makes a lease folder, refusing a link where it should be (I14).
func (d *Daemon) mkdir(k core.Key, name string) (core.DirMade, error) {
	path := filepath.Join(d.leaseDir(k), name)
	if fi, err := os.Lstat(path); err == nil && !fi.IsDir() {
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
func (d *Daemon) spawn(k core.Key, step string, exe core.AbsPath, argv []core.Word, vars []core.EnvVar, cwd string, stdout *os.File) (core.ProcHandle, <-chan core.ExitInfo, error) {
	if _, err := os.Stat(string(exe)); err != nil {
		return core.ProcHandle{}, nil, &causeErr{core.Cause{Kind: "toolchain", Line: fmt.Sprintf("%s is gone since the lease started", exe)}}
	}
	logf, err := d.openLog(k, step)
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	defer logf.Close()
	out := logf
	if stdout != nil {
		out = stdout
	}
	h, err := d.p.Spawn(k, step, platform.SpawnSpec{Exe: exe, Argv: words(argv), Env: env(vars), Dir: core.AbsPath(cwd), Stdio: [3]*os.File{nil, out, logf}})
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	return h, d.p.Watch(h), nil
}

func (d *Daemon) openLog(k core.Key, step string) (*os.File, error) {
	path := d.logPath(k, step)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// tail is the step log's last eight lines.
func (d *Daemon) tail(k core.Key, step string) []string {
	return lastLines(d.logPath(k, step), 8, "")
}

func lastLines(path string, n int, grep string) []string {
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

// watchProc reports the process's exit to the core.
func (d *Daemon) watchProc(id core.LeaseID, step string, h core.ProcHandle, exit <-chan core.ExitInfo) {
	go func() {
		x := <-exit
		d.post(func() { d.deliver(core.Exited{ID: id, Step: step, H: h, Exit: x}) })
	}()
}

// ready waits for the step's probe, bounded by ctx; an exit first fails it.
func (d *Daemon) ready(ctx context.Context, id core.LeaseID, k core.Key, step string, pr core.Probe, vars []core.EnvVar, exit <-chan core.ExitInfo) error {
	try := func() bool { return false }
	switch pr := pr.(type) {
	case core.ProbeNone:
		return nil
	case core.ProbeTCP:
		port, ok := d.portOf(id, pr.Port)
		if !ok {
			return &causeErr{core.Cause{Kind: "probe", Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return dialOK(ctx, port) }
	case core.ProbeHTTP:
		port, ok := d.portOf(id, pr.Port)
		if !ok {
			return &causeErr{core.Cause{Kind: "probe", Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return httpOK(ctx, port, pr.Path) }
	case core.ProbeCmd:
		argv := words(pr.Argv)
		try = func() bool {
			if len(argv) == 0 {
				return false
			}
			h, err := d.p.Spawn(k, step, platform.SpawnSpec{Exe: core.AbsPath(argv[0]), Argv: argv, Env: env(vars), Dir: core.AbsPath(d.leaseDir(k))})
			if err != nil {
				return false
			}
			select {
			case x := <-d.p.Watch(h):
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
			return &causeErr{core.Cause{Kind: "exit", Line: fmt.Sprintf("%s exited %d before ready", step, x.Code)}}
		case <-ctx.Done():
			return &causeErr{core.Cause{Kind: "not-ready", Line: fmt.Sprintf("%s not ready within its bound", step)}}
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
func (d *Daemon) hook(k core.Key, step string, h core.Hook, vars []core.EnvVar, cwd string) error {
	if len(h.Argv) == 0 {
		return nil
	}
	argv := words(h.Argv)
	within := time.Duration(h.Within) * time.Second
	if within <= 0 {
		within = time.Duration(core.MaxStopWithin) * time.Second
	}
	ph, exit, err := d.spawn(k, step+".stop", core.AbsPath(argv[0]), h.Argv, vars, cwd, nil)
	if err != nil {
		d.logf("hook %s/%s: %v", k, step, err)
		return nil // a hook that cannot start leaves nothing; the stop goes on
	}
	select {
	case <-exit:
	case <-time.After(within): // the hook's bound
		d.logf("hook %s/%s overran %s", k, step, within)
	}
	_ = ph
	if err := d.p.Kill(k, step+".stop", "KILL", 0); err != nil { // what the hook left
		return fmt.Errorf("stop hook: %w", err)
	}
	return nil
}

// stopProcs stops a proc or job step's processes: its hook first when
// asked, then its stop signal and grace, then KILL. An error: something of
// the step may still run.
func (d *Daemon) stopProcs(k core.Key, step string, h core.Hook, sig core.Signal, hook bool, vars []core.EnvVar, src planSource, rel core.RelPath) error {
	var herr error
	if hook {
		herr = d.hook(k, step, h, vars, d.cwdOf(k, src, rel))
	}
	if sig == "" {
		sig = "TERM"
	}
	grace := Grace
	if sig == "INT" {
		grace = pg.StopGrace
	}
	if err := d.p.Kill(k, step, sig, grace); err != nil {
		return err
	}
	return herr
}

func (d *Daemon) startJob(ctx context.Context, e core.StartStep, st core.Job) core.Input {
	src := d.sourceOf(e.ID)
	cwd := d.cwdOf(e.Key, src, st.Cwd)
	converge := st.Leaves && st.Converges && e.Restart
	if e.Restart && !converge {
		d.stopProcs(e.Key, st.Name, st.Stop, "TERM", e.Hook, e.Env, src, st.Cwd)
	}
	out, err := d.runJob(ctx, e, st, cwd)
	if err != nil && converge {
		// the rerun over live leftovers failed: stop them, hook first, run once more (§2.2)
		d.stopProcs(e.Key, st.Name, st.Stop, "TERM", true, e.Env, src, st.Cwd)
		out, err = d.runJob(ctx, e, st, cwd)
	}
	if err != nil {
		if !st.Leaves || !converge {
			d.p.Kill(e.Key, st.Name, "KILL", 0)
		}
		return core.StartFailed{ID: e.ID, Index: e.Index, Cause: causeOf(err), Tail: d.tail(e.Key, st.Name)}
	}
	hash, err := d.inputs.hash(src.checkout, st.Inputs)
	if err != nil {
		return fail(e, "job", err)
	}
	return core.Started{ID: e.ID, Index: e.Index, Run: core.JobDone{InputsHash: hash, Out: out}}
}

// runJob runs a job to its end and reads its output; a launcher's leaves
// stay in its unit. A JSON job's stdout is a file in the lease's folder,
// read when the job exits: a pipe would be inherited by the leaves, and
// with the daemon gone their next write to it would kill them (EPIPE).
func (d *Daemon) runJob(ctx context.Context, e core.StartStep, st core.Job, cwd string) (map[string]string, error) {
	var stdout *os.File
	outPath := filepath.Join(d.leaseDir(e.Key), ".logs", st.Name+".out")
	if st.Output.Kind == core.OutputJSON {
		os.MkdirAll(filepath.Dir(outPath), 0o700)
		f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		stdout = f
	}
	_, exit, err := d.spawn(e.Key, st.Name, st.Exe, st.Argv, e.Env, cwd, stdout)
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
			return nil, &causeErr{core.Cause{Kind: "job", Line: fmt.Sprintf("%s exited %d%s", st.Name, x.Code, sigText(x.Signal))}}
		}
	case <-ctx.Done():
		d.p.Kill(e.Key, st.Name, "KILL", 0)
		return nil, &causeErr{core.Cause{Kind: "not-ready", Line: fmt.Sprintf("job %s not done within %ds", st.Name, e.Within)}}
	}
	if err := d.ready(ctx, e.ID, e.Key, st.Name, st.Ready, e.Env, nil); err != nil {
		return nil, err
	}
	switch st.Output.Kind {
	case core.OutputJSON:
		return flatten(lastJSON(printed))
	case core.OutputFile:
		b, err := os.ReadFile(string(st.Output.File))
		if err != nil {
			return nil, &causeErr{core.Cause{Kind: "job", Line: fmt.Sprintf("%s wrote no %s", st.Name, st.Output.File)}}
		}
		return flatten(b)
	case core.OutputNone:
	}
	return map[string]string{}, nil
}

func sigText(s core.Signal) string {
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
		return nil, &causeErr{core.Cause{Kind: "job", Line: "its output is no JSON document"}}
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
// an object stops, keeping its data; a template's cut build stops by INT.
func (d *Daemon) stopStep(k core.Key, st core.Step, run core.StepRun) error {
	st = d.expanded(k, st)
	switch st := st.(type) {
	case core.Proc:
		src := d.sourceByKey(k)
		return d.stopProcs(k, st.Name, st.Stop, st.StopSignal, true, d.stepEnvByKey(k, st.Name), src, st.Cwd)
	case core.Job:
		src := d.sourceByKey(k)
		return d.stopProcs(k, st.Name, st.Stop, "TERM", true, d.stepEnvByKey(k, st.Name), src, st.Cwd)
	case core.Template:
		return d.p.Kill(k, st.Name, "INT", pg.StopGrace)
	case core.Object:
		if d.ctr != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := d.ctr.Stop(ctx, k, d.markOf(k, st.Name)); err != nil {
				d.logf("stop object %s/%s: %v", k, st.Name, err)
			}
			d.uncacheObject(k, st.Name)
		}
	case core.Dir:
		if st.Class == core.Scratch {
			if m, ok := run.(core.DirMade); ok {
				d.removeDir(k, m)
			}
		}
	case core.Port, core.Need:
	}
	return nil
}

// expanded is a plan step with its runtime templates expanded, for its
// stop hook; the step as given when the lease is gone.
func (d *Daemon) expanded(k core.Key, st core.Step) core.Step {
	id, _ := d.idOf(k)
	ch := make(chan core.Step, 1)
	d.post(func() {
		if l := d.exe.State().Leases[id]; l != nil {
			if x, err := core.ExpandStep(d.exe.State(), l, st); err == nil {
				ch <- x
				return
			}
		}
		ch <- st
	})
	return <-ch
}

// deleteStep: no hooks; stop signal and grace, then KILL; data goes, the
// object goes, recorded SysV ids are reclaimed (§5.1). An error: a process
// of the step may still run.
func (d *Daemon) deleteStep(e core.DeleteStep) error {
	switch st := e.Step.(type) {
	case core.Proc:
		sig := st.StopSignal
		if sig == "" {
			sig = "TERM"
		}
		grace := Grace
		if sig == "INT" {
			grace = pg.StopGrace
		}
		if err := d.p.Kill(e.Key, st.Name, sig, grace); err != nil {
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
		if len(ids) > 0 {
			if _, err := pg.Reclaim(pid, ids); err != nil {
				d.logf("reclaim %s: %v", e.ID, err)
			}
		}
	case core.Job:
		return d.p.Kill(e.Key, st.Name, "TERM", Grace)
	case core.Template:
		return d.p.Kill(e.Key, st.Name, "INT", pg.StopGrace)
	case core.Object:
		if d.ctr != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := d.ctr.Destroy(ctx, e.Key, e.Mark); err != nil {
				d.logf("destroy object %s: %v", e.Mark, err)
			}
			d.uncacheObject(e.Key, st.Name)
		}
	case core.Dir:
		if m, ok := e.Run.(core.DirMade); ok {
			d.removeDir(e.Key, m)
		}
	case core.Port, core.Need:
	}
	return nil
}

// removeDir removes a lease folder only if it is still the one the core
// made, inside the lease's folder, never following a link (I3, I14).
func (d *Daemon) removeDir(k core.Key, m core.DirMade) {
	base := d.leaseDir(k) + string(filepath.Separator)
	if !strings.HasPrefix(string(m.Path), base) {
		d.logf("refused to remove %s: outside %s", m.Path, base)
		return
	}
	dev, ino, err := devIno(string(m.Path))
	if err != nil {
		return
	}
	if !m.Same(dev, ino) {
		d.logf("refused to remove %s: not the folder the lease made", m.Path)
		return
	}
	os.RemoveAll(string(m.Path))
}

// removeLease kills every member, destroys every object labelled with the
// lease, and removes its folder (and on Linux its slice). When a member may
// survive, the folder and its plan.json stay: the retry, and the reconcile
// pass after a lost journal, find the lease by them.
func (d *Daemon) removeLease(e core.RemoveLease) error {
	if err := d.p.Kill(e.Key, "", "TERM", Grace); err != nil {
		return err
	}
	if d.ctr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		if err := d.ctr.DestroyLease(ctx, e.Key, e.ID); err != nil {
			d.logf("remove %s objects: %v", e.ID, err)
		}
		cancel()
	}
	dir := d.leaseDir(e.Key)
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		if err := os.RemoveAll(dir); err != nil { // RemoveAll never follows a link it meets
			return err
		}
	}
	d.dropID(e.Key)
	return nil
}

// ---------- added procs (lease-client/1) ----------

func (d *Daemon) startAdded(e core.StartAdded) core.Input {
	// idempotent by mark: what a start lost in a crash left goes first
	d.p.Kill(e.Key, e.Name, "KILL", 0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Proc.ReadyWithin)*time.Second)
	defer cancel()
	cwd := d.leaseDir(e.Key)
	if e.Proc.Cwd != "" {
		if filepath.IsAbs(string(e.Proc.Cwd)) {
			cwd = string(e.Proc.Cwd)
		} else {
			cwd = filepath.Join(cwd, string(e.Proc.Cwd))
		}
	}
	h, exit, err := d.spawn(e.Key, e.Name, e.Proc.Exe, e.Proc.Argv, e.Env, cwd, nil)
	if err != nil {
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: causeOf(err)}
	}
	if err := d.ready(ctx, e.ID, e.Key, e.Name, e.Proc.Ready, e.Env, exit); err != nil {
		d.p.Kill(e.Key, e.Name, "KILL", 0)
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: causeOf(err)}
	}
	d.watchProc(e.ID, e.Name, h, exit)
	return core.AddedUp{ID: e.ID, Name: e.Name, Run: core.ProcUp{H: h, Since: now()}}
}

func (d *Daemon) stopAdded(e core.StopAdded) error {
	var p core.Proc
	ch := make(chan core.Proc, 1)
	d.post(func() {
		if l := d.exe.State().Leases[e.ID]; l != nil {
			if a, ok := l.Added[e.Name]; ok {
				if pr, ok := a.Step.(core.Proc); ok {
					ch <- pr
					return
				}
			}
		}
		ch <- core.Proc{}
	})
	p = <-ch
	return d.stopProcs(e.Key, e.Name, p.Stop, p.StopSignal, e.Hook, d.stepEnvByKey(e.Key, e.Name), planSource{}, "")
}

// ---------- calls ----------

// startExec runs an exec's command as step exec-<call>, through lease's own
// exec-wrap, which records the command's exit code where a restarted
// daemon finds it. Idempotent by its mark: a recorded exit or a live member
// is the command already started.
func (d *Daemon) startExec(e core.StartExec, cc *callConn, fds []int) {
	var files []*os.File // this start owns the CLI's stdio; the child keeps its own copies
	for _, fd := range fds {
		files = append(files, os.NewFile(uintptr(fd), "stdio"))
	}
	defer func() { // held here, the CLI's pipes would never see their end
		for _, f := range files {
			f.Close()
		}
	}()
	status := filepath.Join(string(core.TmpDir(d.root, e.Key, e.Mark.Step)), "exit")
	if code, ok := readExit(status); ok {
		d.post(func() { d.execDone(e.Call, code) })
		return
	}
	dir := string(core.TmpDir(d.root, e.Key, e.Mark.Step))
	if g := readPgid(dir); g.id > 0 {
		// started before a restart: the wrap, its recorded root, still runs
		h := core.ProcHandle{Pid: g.id, StartUs: g.start}
		if !d.p.Same(h) {
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed // the wrap died without recording its command's end
			}
			d.post(func() { d.execDone(e.Call, code) })
			return
		}
		exit := d.p.Watch(h)
		d.post(func() { d.execRoots[e.Call] = []core.ProcHandle{h} })
		go func() {
			<-exit
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed
			}
			d.post(func() { d.execExited(e.Call, h, code) })
		}()
		return
	}
	if ms := d.stepMembers(e.Key, e.Mark.Step); len(ms) > 0 {
		// a crash fell between the wrap's spawn and its record: the command
		// runs, so it is never started twice; its members end the exec
		for _, h := range ms {
			go func() {
				<-d.p.Watch(h)
				code, ok := readExit(status)
				if !ok {
					code = wireRunFailed
				}
				d.post(func() { d.execExited(e.Call, h, code) })
			}()
		}
		d.post(func() { d.execRoots[e.Call] = ms })
		return
	}
	if cc == nil || len(files) < 3 || len(cc.argv) == 0 {
		d.post(func() { d.execDone(e.Call, wireRunFailed) })
		return
	}
	stdio := [3]*os.File{files[0], files[1], files[2]}
	argv := append([]string{d.self, "exec-wrap", status, "--"}, cc.argv...)
	cwd := cc.cwd
	if cwd == "" {
		cwd = d.leaseDir(e.Key)
	}
	vars := append(slices.Clone(e.Env), cc.exports...)
	h, err := d.p.Spawn(e.Key, e.Mark.Step, platform.SpawnSpec{Exe: core.AbsPath(d.self), Argv: argv, Env: env(vars), Dir: core.AbsPath(cwd), Stdio: stdio})
	if err != nil {
		d.logf("exec %s: %v", e.Call, err)
		d.post(func() { d.execDone(e.Call, wireRunFailed) })
		return
	}
	writePgid(string(core.TmpDir(d.root, e.Key, e.Mark.Step)), group{id: h.Pid, start: h.StartUs}) // the wrap leads its own session
	exit := d.p.Watch(h)
	d.post(func() { d.execRoots[e.Call] = []core.ProcHandle{h} })
	go func() {
		x := <-exit
		code, ok := readExit(status)
		if !ok {
			code = x.Code // a wrap that could not start its command exits 127
			if x.Signal != "" || x.Code < 0 {
				code = wireRunFailed // it died without recording its command's end
			}
		}
		d.post(func() { d.execExited(e.Call, h, code) })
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
func (d *Daemon) stopCall(e core.StopCall) ([]string, error) {
	var stopped []string
	seen := map[int]bool{}
	describe := func(pids []int) {
		for _, pid := range pids {
			if !seen[pid] {
				seen[pid] = true
				stopped = append(stopped, fmt.Sprintf("%s, pid %d", procName(pid), pid))
			}
		}
	}
	callDir := string(core.CallTmpDir(d.root, e.Call))
	describe(groupMembers(readPgid(callDir)))
	found, kerr := d.p.KillCall(e.Call, "TERM", Grace)
	for _, h := range found {
		describe([]int{h.Pid})
	}
	killGroup(readPgid(callDir), Grace)
	if e.Exec != "" {
		step := "exec-" + string(e.Call)
		left := d.stepMembers(e.Key, step)
		if len(left) > 0 {
			if err := d.p.Kill(e.Key, step, "TERM", Grace); err != nil {
				kerr = errors.Join(kerr, err)
			}
		}
		killGroup(readPgid(string(core.TmpDir(d.root, e.Key, step))), Grace)
		os.RemoveAll(string(core.TmpDir(d.root, e.Key, step)))
		os.Remove(d.logPath(e.Key, step))
	}
	dir := string(core.CallTmpDir(d.root, e.Call))
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		os.RemoveAll(dir)
	}
	return stopped, kerr
}

// ---------- reads of the machine ----------

// stepMembers is the live members of one step of a lease.
func (d *Daemon) stepMembers(k core.Key, step string) []core.ProcHandle {
	ms, err := d.p.Members(k)
	if err != nil {
		return nil
	}
	var out []core.ProcHandle
	for _, h := range ms {
		if m, _, ok := d.p.MemberOf(h.Pid); ok {
			if lm, ok := m.(core.LeaseMark); ok && lm.Step == step {
				out = append(out, h)
			}
		}
	}
	return out
}

// procName is a process's command name, for messages.
func procName(pid int) string {
	b, err := exec1("ps", "-o", "comm=", "-p", strconv.Itoa(pid))
	if err != nil {
		return "?"
	}
	return filepath.Base(strings.TrimSpace(b))
}
