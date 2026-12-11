// Package daemon is lease's daemon (docs/design.md §1, §3, §4, §5.4): it
// owns the executor, runs the core's effects on the platform and on the
// kinds it is given (kind.Registry), serves the CLI and lease-client/1 on
// its socket, asks owner sources, and exits when it supervises nothing.
// Everything that touches the core's state runs on one goroutine, the loop.
package daemon

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/daemon/plan"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
	"github.com/edoski/lease/world"
)

// Deps is what a daemon runs on, built by its caller: cmd/lease wires the
// machine's own (the activation socket, this OS's platform, the journal on
// disk), a test wires a temp root, a socket of its own and a fake platform.
type Deps struct {
	Root     core.AbsPath
	Config   *config.Config
	Self     string            // the lease binary: an exec's command runs under its exec-wrap
	Platform platform.Platform // built over IDs.Of
	IDs      *machine.IDs
	Kinds    []kind.Kind // built over Platform
	Journal  world.Journal
	Leases   []core.Lease // what the journal replayed
	Calls    []core.Call
	Torn     journal.Torn // the torn tail the journal cut: logged, and shown by ls --all and doctor while this activation lives
	Listener *net.UnixListener
	Now      func() time.Time   // the clock of the core's instants; nil is time.Now
	Floor    time.Duration      // the shortest life of an activation (P5)
	Log      io.Writer          // the daemon's log; nil is io.Discard
	Fault    func(point string) // the real-OS suite's fault points; nil: none
}

// Daemon is one activation of lease's daemon.
type Daemon struct {
	root     core.AbsPath
	cfg      *config.Config
	p        platform.Platform
	kinds    *kind.Registry
	m        *machine.Machine
	view     view.View
	exe      *world.Executor
	self     string
	clock    func() time.Time
	floor    time.Duration
	launched time.Time
	ln       *net.UnixListener
	errw     io.Writer
	fault    func(point string)
	ids      *machine.IDs

	loop chan func()

	// loop only
	nextReq   core.ReqID
	pend      map[core.ReqID]*pending
	working   int // work in hand (busy)
	calls     map[core.CallID]*callConn
	ends      map[core.CallID][]*pending
	stoppedOf map[core.CallID][]string
	execRoots map[core.CallID][]core.ProcHandle
	stopping  map[core.CallID]bool // StopCall in flight
	until     []*pending           // stop and rm, answered once done
	owners    *owners
	members   map[core.Key][]core.ProcHandle // the last scan's members, for I8
	samp      sampler                        // every call's CPU, recorded (sampler.go)
	wakeAt    core.Instant                   // the admission deadline wakeTimer is armed for
	wakeTimer *time.Timer
	work      *workBook[core.Milli]     // <root>/work.json, read at first need
	mem       *workBook[core.Bytes]     // <root>/memory.json, read at first need
	hist      map[core.CallID]*histCall // each open call's history line, written at its end (history.go)
	histf     histFile
	exiting   bool

	// read off the loop too, each guarding itself
	plan   *plan.Planner
	inputs *plan.Inputs
}

// callConn is what the daemon holds for an open call's CLI: where to send
// an exec's exit, and the exec's command and stdio.
type callConn struct {
	conn    *wire.Conn
	req     uint64
	fds     []int
	argv    []string
	cwd     string
	exports []core.EnvVar
}

// pending is a request waiting on the core's reply.
type pending struct {
	conn  *wire.Conn
	req   *wire.Request
	t0    time.Time
	timer *time.Timer
	maxed bool // its --max passed: a refusal now is its timeout
	lease core.LeaseID
	until until // stop and rm: what they answer at
	call  core.CallID
	freed int64
	head  string // the caller's HEAD, for the drift warning
	hold  *core.Lease
	warn  []string // end: the call's quiet, as its CLI prints it
	// api: the client method, its body decoded once
	method core.ClientMethod
}

// until is what a stop or rm waits for before it answers.
type until uint8

const (
	untilShed until = iota + 1 // the lease shed, deleting, or resumed by a use meanwhile
	untilGone                  // the lease gone
)

// build is a daemon of deps with no executor yet.
func build(deps Deps) *Daemon {
	d := &Daemon{
		root: deps.Root, cfg: deps.Config, p: deps.Platform, ids: deps.IDs, self: deps.Self,
		clock: deps.Now, floor: deps.Floor, ln: deps.Listener, errw: deps.Log, fault: deps.Fault,
		loop: make(chan func(), 4096),
		pend: map[core.ReqID]*pending{}, calls: map[core.CallID]*callConn{},
		ends: map[core.CallID][]*pending{}, stoppedOf: map[core.CallID][]string{},
		execRoots: map[core.CallID][]core.ProcHandle{},
		members:   map[core.Key][]core.ProcHandle{}, stopping: map[core.CallID]bool{},
		hist:   map[core.CallID]*histCall{},
		inputs: plan.NewInputs(),
		samp:   sampler{uses: map[core.CallID][]core.Milli{}, works: map[core.CallID]string{}, peaks: map[core.CallID]core.Bytes{}},
	}
	if d.clock == nil {
		d.clock = time.Now
	}
	if d.errw == nil {
		d.errw = io.Discard
	}
	if d.fault == nil {
		d.fault = func(string) {}
	}
	if d.ids == nil {
		d.ids = machine.NewIDs(d.root)
	}
	if d.cfg == nil {
		d.cfg = &config.Config{}
	}
	d.launched = d.clock()
	d.view = view.View{Root: d.root, Platform: d.p, Clock: d.clock}
	if deps.Torn.Bytes > 0 {
		d.view.Torn = deps.Torn.String()
		d.logf("journal: %s", d.view.Torn)
	}
	return d
}

// New recovers a daemon from what its journal replayed: the state rebuilt,
// the machine reconciled with it, every live process watched. Serve then
// runs it.
func New(deps Deps) (*Daemon, error) {
	if deps.Root == "" || deps.Platform == nil || deps.IDs == nil || deps.Journal == nil || deps.Listener == nil {
		return nil, errors.New("daemon: Root, Platform, IDs, Journal and Listener are required")
	}
	d := build(deps)
	var err error
	if d.kinds, err = kind.New(deps.Kinds...); err != nil {
		return nil, err
	}
	d.plan = plan.New(d.root, d.kinds, d.p.Layout(), d.inputs)
	d.m = machine.New(machine.Deps{
		Root: d.root, Platform: d.p, Kinds: d.kinds, IDs: d.ids, Self: d.self, Inputs: d.inputs.Hash, Now: d.clock, Log: d.logf,
		Events: machine.Events{
			Exited:     func(x core.Exited) { d.post(func() { d.deliver(x) }) },
			ExecRoots:  func(c core.CallID, roots []core.ProcHandle) { d.post(func() { d.execRoots[c] = roots }) },
			ExecExited: func(c core.CallID, h core.ProcHandle, code int) { d.post(func() { d.execExited(c, h, code) }) },
			ExecDone:   func(c core.CallID, code int) { d.post(func() { d.execDone(c, code) }) },
		},
	})
	d.exe = world.New(faultLog{log: deps.Journal, at: d.fault}, world.Dirs{Root: d.root}, d, world.Observer{Executed: d.Executed, Recovered: d.Recovered})
	for _, l := range deps.Leases {
		d.ids.Set(l.Key, l.ID)
	}
	d.owners = startOwners(d)
	t0 := time.Now()
	if err := d.exe.Recover(deps.Leases, deps.Calls, d.m); err != nil {
		d.owners.close()
		return nil, err
	}
	d.probeBusy(16) // before a recovered start claims its next port
	d.afterRecover()
	d.logf("activated: %d leases, %d calls, recovered in %v", len(d.exe.State().Leases), len(d.exe.State().Calls), time.Since(t0).Round(time.Microsecond))
	return d, nil
}

// Serve runs the daemon until it is idle, then returns nil; the process
// should exit. An error means a record could not be written: exit
// non-zero, and the next activation replays the journal.
func (d *Daemon) Serve() error {
	go d.accept()
	for f := range d.loop {
		f()
		if err := d.exe.Err(); err != nil {
			return err
		}
		if d.exiting {
			d.owners.close()
			return nil
		}
	}
	return nil
}

// faultLog is the journal with a fault point before and after each append.
type faultLog struct {
	log world.Journal
	at  func(point string)
}

func (l faultLog) Append(recs []core.Effect, sync bool) error {
	l.at("append")
	err := l.log.Append(recs, sync)
	l.at("appended")
	return err
}

func (l faultLog) CompactIfDue() error { return l.log.CompactIfDue() }

func (d *Daemon) post(f func()) { d.loop <- f }

// Logf is a log line writer: a timestamp, the pid, then the line.
func Logf(w io.Writer) func(format string, a ...any) {
	return func(format string, a ...any) {
		fmt.Fprintf(w, "%s lease[%d] %s\n", time.Now().Format("15:04:05.000"), os.Getpid(), fmt.Sprintf(format, a...))
	}
}

func (d *Daemon) logf(format string, a ...any) { Logf(d.errw)(format, a...) }

// leaseDir is a lease's folder.
func (d *Daemon) leaseDir(k core.Key) string { return machine.LeaseDir(d.root, k) }

// now is the core's instant on the daemon's clock.
func (d *Daemon) now() core.Instant { return core.Instant(d.clock().UnixMicro()) }

// deliver hands one input to the executor; a failed write stops the loop.
func (d *Daemon) deliver(in core.Input) {
	d.fault("deliver")
	if err := d.exe.Deliver(in); err != nil {
		d.logf("executor: %v", err)
	}
	d.afterReduce()
}

// ---------- recovery ----------

// afterRecover watches what the recovered state says runs: every proc up,
// every call's CLI, and caches the objects' ports for I8.
func (d *Daemon) afterRecover() {
	st := d.exe.State()
	for _, l := range st.Leases {
		d.ids.Set(l.Key, l.ID)
		for i, run := range l.Runs {
			switch run := run.(type) {
			case core.ProcUp:
				d.m.Watch(l.ID, l.Plan.Steps[i].StepName(), run.H)
			case core.ObjectUp:
				if run.Running {
					d.m.CacheObject(core.LeaseMark{ID: l.ID, Step: l.Plan.Steps[i].StepName()}, run)
				}
			default:
			}
		}
		for name, a := range l.Added {
			if up, ok := a.Run.(core.ProcUp); ok {
				d.m.Watch(l.ID, name, up.H)
			}
		}
	}
	for _, c := range st.Calls {
		d.watchCall(c.ID, c.CLI)
	}
	d.afterReduce()
}

// watchCall ends the call when its CLI exits, however it dies (I12).
func (d *Daemon) watchCall(id core.CallID, h core.ProcHandle) {
	exit := d.p.Watch(h)
	go func() {
		<-exit
		d.post(func() {
			if d.exe.State().Calls[id] != nil {
				d.deliver(core.End{Call: id, Now: d.now()})
			}
		})
	}()
}

// ---------- the executor's world.Machine and world.Observer ----------

// Run is the executor's world.Machine: each effect runs on the machine, or
// the planner, off the loop, and posts its one completion back to it.
func (d *Daemon) Run(j world.Job, done func(core.Input)) {
	d.fault("effect")
	// complete runs the effect off the loop and answers its completion on it
	complete := func(run func() core.Input) {
		d.offLoop(func() func() {
			in := run()
			return func() {
				d.fault("done")
				done(in)
				d.afterReduce()
			}
		})
	}
	switch e := j.Effect.(type) {
	case core.StartStep:
		d.ids.Set(e.Key, e.ID)
		complete(func() core.Input { return d.m.Start(e) })
	case core.StopStep:
		complete(func() core.Input { return d.m.Stop(e) })
	case core.DeleteStep:
		complete(func() core.Input { return d.m.Delete(e) })
	case core.RemoveLease:
		complete(func() core.Input { return d.m.Remove(e) })
	case core.Lower:
		complete(func() core.Input {
			in := d.plan.Lower(e)
			if lw, ok := in.(core.Lowered); ok && lw.Err == nil {
				n := portSteps(lw.Plan) + 8
				d.post(func() { d.probeBusy(n) })
			}
			return in
		})
	case core.CheckListeners:
		// answered inline, on the loop: it is the ready get's own path, and
		// a post from the loop to its own bounded queue could block it
		d.fault("done")
		done(d.check(e))
	case core.StartAdded:
		d.ids.Set(e.Key, e.ID)
		complete(func() core.Input { return d.m.StartAdded(e) })
	case core.StopAdded:
		complete(func() core.Input { return d.m.StopAdded(e) })
	case core.StartExec:
		d.ids.Set(e.Key, e.ID)
		var x machine.Exec
		if cc := d.calls[e.Call]; cc != nil {
			x = machine.Exec{Argv: cc.argv, Cwd: cc.cwd, Exports: cc.exports, Fds: cc.fds}
			cc.fds = nil // the start owns them now, taken on the loop
		}
		complete(func() core.Input { return d.m.StartExec(e, x) })
	case core.StopCall:
		d.stopping[e.Call] = true
		complete(func() core.Input {
			in, stopped := d.m.StopCall(e)
			d.post(func() { d.stoppedOf[e.Call] = stopped })
			return in
		})
	case core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
		panic(fmt.Sprintf("daemon: the executor ran %T as an effect", e)) // the executor writes, replies and asks these itself
	}
}

func (d *Daemon) Recovered(r world.Recovery, effs []core.Effect) {
	var kept, removed []core.Key
	for _, k := range r.Strays {
		if !slices.Contains(r.Carried, k) && (world.Dirs{Root: d.root}).RemoveEmpty(k) {
			removed = append(removed, k)
		} else {
			kept = append(kept, k)
		}
	}
	if len(removed) > 0 {
		d.logf("recover: removed %d stray folders that held no file: %v", len(removed), removed)
	}
	if len(kept) > 0 {
		d.logf("recover: %d stray folders for lease doctor: %v", len(kept), kept)
	}
	if len(r.Rebuilt)+len(r.Marked) > 0 {
		d.logf("recover: rebuilt %v from plan.json, calls %v from their marks", r.Rebuilt, r.Marked)
	}
}

func (d *Daemon) Executed(in core.Input, effs []core.Effect) {
	if cs, ok := in.(core.CallStopped); ok {
		stopped := d.stoppedOf[cs.Call]
		delete(d.stoppedOf, cs.Call)
		delete(d.calls, cs.Call)
		delete(d.execRoots, cs.Call)
		delete(d.stopping, cs.Call)
		var warn []string
		if cs.Err != nil {
			warn = append(warn, fmt.Sprintf("%s: call %s: %s; the next lease call retries", core.KindStopFailed, cs.Call, cs.Err.Line))
		}
		for _, p := range d.ends[cs.Call] {
			p.conn.Write(wire.Reply{ID: p.req.ID, Stopped: stopped, Warn: append(slices.Clip(p.warn), warn...), Load: load(d.p.Load())})
		}
		delete(d.ends, cs.Call)
		d.histEnd(cs.Call, len(stopped))
	}
	d.histWeigh()
}

// afterReduce answers stop and rm once done, or once their stop or delete
// failed, and checks for the idle exit.
func (d *Daemon) afterReduce() {
	st := d.exe.State()
	if st == nil {
		return
	}
	keep := d.until[:0]
	for _, p := range d.until {
		l := st.Leases[p.lease]
		if l != nil {
			if rf := core.Stuck(l); rf != nil {
				p.conn.Write(wire.Reply{ID: p.req.ID, Refusal: rf, Lease: string(p.lease)})
				continue
			}
		}
		done := l == nil
		resumed := false
		if p.until == untilShed && l != nil {
			shedding := core.IsShedding(l.State)
			_, shed := l.State.(core.Shed)
			resumed = !shedding && !shed
			done = !shedding // shed, deleting, or a use resumed it meanwhile
		}
		if !done {
			keep = append(keep, p)
			continue
		}
		r := wire.Reply{ID: p.req.ID, Lease: string(p.lease)}
		if p.until == untilGone {
			r.Text = fmt.Sprintf("REMOVED=%s FREED=%d", p.lease, p.freed)
		} else {
			r.Text = "SHED=" + string(p.lease)
			if resumed {
				r.Text += "\nWARN=" + string(p.lease) + " was used while it shed, and resumed"
			}
		}
		p.conn.Write(r)
	}
	d.until = keep
	d.sampling()
	d.wake()
	d.maybeIdle()
}

// wake arms one timer for the core's next admission deadline (§4.4): at it
// the daemon delivers a Tick, as it delivers Expired at a request's --max.
func (d *Daemon) wake() {
	at, ok := core.Deadline(d.exe.State())
	if ok && at == d.wakeAt {
		return
	}
	if d.wakeTimer != nil {
		d.wakeTimer.Stop()
	}
	d.wakeAt, d.wakeTimer = 0, nil
	if !ok {
		return
	}
	d.wakeAt = at
	d.wakeTimer = time.AfterFunc(max(0, time.UnixMicro(int64(at)).Sub(d.clock())), func() {
		d.post(func() {
			if d.wakeAt == at {
				d.wakeAt = 0
				d.deliver(core.Tick{Now: max(d.now(), at)})
			}
		})
	})
}

// ---------- idle exit (§3, Daemon lifetime) ----------

// busy marks work in hand, which the idle exit waits for: a connection
// open, an effect running, an owner batch asked, a request frozen, lowered
// or read off the loop. done, called on the loop, releases it once and
// checks for the idle exit; a second call does nothing.
func (d *Daemon) busy() (done func()) {
	d.working++
	released := false
	return func() {
		if released {
			return
		}
		released = true
		d.working--
		d.maybeIdle()
	}
}

// offLoop runs work on a goroutine of its own, then what it returns on the
// loop; the daemon is busy from the call until that has run. All work off
// the loop that answers back goes through it, but a connection's (serve).
func (d *Daemon) offLoop(work func() (then func())) {
	done := d.busy()
	go func() {
		then := work()
		d.post(func() {
			defer done()
			then()
		})
	}()
}

// idle: no work in hand, no call, and no lease with a live process or
// object, anything queued, or a transition under way.
func (d *Daemon) idle() bool {
	if d.working > 0 {
		return false
	}
	st := d.exe.State()
	if len(st.Calls) > 0 {
		return false
	}
	for id, l := range st.Leases {
		if !d.exe.Idle(id) || supervises(l, d.kinds.Inert) {
			return false
		}
		switch l.State.(type) {
		case core.Starting, core.Checking, core.Shedding, core.SheddingAdded:
			return false
		case core.Deleting, core.Removing:
			if core.Stuck(l) == nil {
				return false // a stuck delete waits for the next start's retry, which needs this exit
			}
		case core.Ready, core.Degraded, core.Failed, core.Shed:
		}
	}
	return true
}

// supervises: something of l runs that the daemon watches. An up object of
// an inert driver (a folder) runs nothing.
func supervises(l *core.Lease, inert func(driver string) bool) bool {
	for i, run := range l.Runs {
		switch run := run.(type) {
		case core.ProcUp:
			return true
		case core.JobDone:
			if run.Live {
				return true // a launcher's leaves, or a job's result kept current
			}
		case core.ObjectUp:
			if run.Running && !inert(run.H.Driver) {
				return true
			}
		case core.Lost:
			if _, obj := l.Plan.Steps[i].(core.Object); obj {
				return true // an object whose start a crash cut may run
			}
		default:
		}
	}
	for _, a := range l.Added {
		if _, up := a.Run.(core.ProcUp); up {
			return true
		}
	}
	return false
}

// maybeIdle wakes the accepting goroutine when the daemon is idle. No timer
// but the floor (the Mac's 1 s).
func (d *Daemon) maybeIdle() {
	if d.exiting || !d.idle() {
		return
	}
	if left := d.floor - d.clock().Sub(d.launched); left > 0 {
		time.AfterFunc(left, func() { d.post(d.maybeIdle) })
		return
	}
	d.ln.SetDeadline(time.Now())
}

// tryExit runs on the loop when the accept wakes idle: one last
// non-blocking accept, so no client is lost to the exit (P5).
func (d *Daemon) tryExit() {
	if !d.idle() || d.clock().Sub(d.launched) < d.floor {
		return
	}
	c, err := platform.AcceptNow(d.ln)
	if err != nil {
		d.logf("accept at idle: %v", err)
	}
	if c != nil {
		d.serve(c.(*net.UnixConn))
		return
	}
	d.logf("idle exit")
	d.exiting = true
}

func (d *Daemon) accept() {
	for {
		c, err := d.ln.Accept()
		switch {
		case err == nil:
			uc := c.(*net.UnixConn)
			d.post(func() { d.serve(uc) })
		case errors.Is(err, os.ErrDeadlineExceeded):
			d.ln.SetDeadline(time.Time{})
			done := make(chan bool, 1)
			d.post(func() { d.tryExit(); done <- d.exiting })
			if <-done {
				return
			}
		default:
			d.logf("accept: %v", err)
			d.post(func() { d.exiting = true })
			return
		}
	}
}

// ---------- connections ----------

func (d *Daemon) serve(c *net.UnixConn) {
	done := d.busy()         // until the connection closes
	peer, err := d.p.Peer(c) // zero when unreadable: no call, no member
	if err != nil {
		d.logf("%v", err)
	}
	conn := wire.NewConn(c)
	go func() {
		for {
			var req wire.Request
			if err := conn.Read(&req); err != nil {
				break
			}
			r := req
			fds := []int(nil)
			if r.Op == wire.OpOpen && r.Exec != "" {
				fds, _ = conn.TakeFds(3)
			}
			d.post(func() { d.handle(conn, peer, &r, fds) })
		}
		d.post(func() {
			defer done()
			conn.CloseFds()
			conn.Close()
			for _, cc := range d.calls {
				if cc.conn == conn {
					cc.conn = nil
				}
			}
			d.until = slices.DeleteFunc(d.until, func(p *pending) bool { return p.conn == conn })
			for id, ps := range d.ends {
				d.ends[id] = slices.DeleteFunc(ps, func(p *pending) bool { return p.conn == conn })
			}
		})
	}()
}
