// Package fake is an in-memory platform.Platform, for tests of what runs
// on a platform (the daemon): processes that run no program, members by the
// TMPDIR mark their spawn set (§6's third rule, the one every member of a
// spawn carries), kills whose errors a test injects, and listeners a test
// opens for a process, which only ListenerOf sees.
package fake

import (
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// firstPid is above any pid either OS hands out (Linux's pid_max is at
// most 2^22, macOS's 99,999), so no fake process is ever a real one.
const firstPid = 9_000_000

var _ platform.Platform = (*Platform)(nil)

// Platform is the fake. It is safe for concurrent use.
type Platform struct {
	root core.AbsPath
	idOf func(core.Key) (core.LeaseID, bool)

	mu       sync.Mutex
	next     int
	procs    map[int]*Proc
	ports    map[uint16]int // a listener's port, and its pid
	programs map[core.AbsPath]func(*Proc)
	failKill func(k core.Key, step string, call core.CallID) error
	failCPU  error // what CPU returns instead of a reading
	kills    []string
	client   *Proc
	busy     meter // the machine's CPU, all 8 cores: what is used
	idle     meter // and what is not
	clientAs *Proc // the next connections' peer; nil is Client
	mem      platform.Mem
}

// meter is CPU time accruing at a rate, in milli-cores, from a time on.
type meter struct {
	at    time.Time
	total time.Duration
	rate  core.Milli
}

func (m *meter) read(now time.Time) time.Duration {
	return m.total + time.Duration(int64(now.Sub(m.at))*int64(m.rate)/1000)
}

func (m *meter) set(now time.Time, rate core.Milli) {
	m.total, m.at, m.rate = m.read(now), now, rate
}

// Proc is one fake process.
type Proc struct {
	H    core.ProcHandle
	Spec platform.SpawnSpec // as spawned: Env holds its TMPDIR mark
	Pgid int                // its process group: its own pid, or Group's leader's
	cpu  meter              // its CPU time, at the rate Burn set
	mem  core.Bytes         // the memory it holds, as Hold set
	f    *Platform
	exit *core.ExitInfo
	subs []chan core.ExitInfo
}

// New is a fake whose marks are under root; idOf names a key's lease, as
// the real platforms' Config.IDOf does.
func New(root core.AbsPath, idOf func(core.Key) (core.LeaseID, bool)) *Platform {
	now := time.Now()
	return &Platform{root: root, idOf: idOf, next: firstPid, procs: map[int]*Proc{}, ports: map[uint16]int{},
		programs: map[core.AbsPath]func(*Proc){}, busy: meter{at: now}, idle: meter{at: now, rate: cores * 1000}}
}

// Program makes every spawn of exe run run, on the spawning goroutine,
// before Spawn returns: it may write to the spawn's stdio, listen, or exit.
// A spawn of a program with none runs until it is killed.
func (f *Platform) Program(exe core.AbsPath, run func(*Proc)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.programs[exe] = run
}

// FailKills makes every Kill and KillCall ask fail first: an error leaves
// what it would have killed running, as a refused signal or a process that
// survives KILL does. nil makes kills work again.
func (f *Platform) FailKills(fail func(k core.Key, step string, call core.CallID) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failKill = fail
}

// FailCPU makes every CPU reading fail with err, as an unreadable
// /proc/stat does; nil makes it read again.
func (f *Platform) FailCPU(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCPU = err
}

// Kills is every Kill asked so far: "<key>/<step> <signal> <grace>", step
// "" for the whole lease.
func (f *Platform) Kills() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.kills)
}

// All is every process spawned or started so far, in pid order.
func (f *Platform) All() []*Proc {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Proc
	for _, pid := range slices.Sorted(maps.Keys(f.procs)) {
		out = append(out, f.procs[pid])
	}
	return out
}

// Start is a process that no spawn started, live, with env: the CLI that
// opened a call, say, or a command of a call carrying its TMPDIR.
func (f *Platform) Start(env ...string) *Proc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.add(platform.SpawnSpec{Env: env})
}

// Client is the process every connection's Peer names: a live process no
// spawn started and no mark names, the CLI of each request, made at the
// first ask.
func (f *Platform) Client() *Proc {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.client == nil {
		f.client = f.add(platform.SpawnSpec{})
	}
	return f.client
}

// Peer is Client's handle, or ClientAs's, whatever the connection.
func (f *Platform) Peer(*net.UnixConn) (core.ProcHandle, error) {
	f.mu.Lock()
	as := f.clientAs
	f.mu.Unlock()
	if as != nil {
		return as.H, nil
	}
	return f.Client().H, nil
}

// ClientAs makes p the peer of connections from now on, as several CLIs'
// calls are; nil is Client again.
func (f *Platform) ClientAs(p *Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clientAs = p
}

// Group is a process that no spawn started, live, with env, in leader's
// process group: what a call's command started, say.
func (f *Platform) Group(leader *Proc, env ...string) *Proc {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.add(platform.SpawnSpec{Env: env})
	p.Pgid = leader.H.Pid
	return p
}

// Outside makes h, a real process outside the fake (the test's own, say,
// as the CLI of a call it opens), one the fake watches as live until its
// Exit.
func (f *Platform) Outside(h core.ProcHandle) *Proc {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := &Proc{H: h, Pgid: h.Pid, f: f}
	f.procs[h.Pid] = p
	return p
}

func (f *Platform) add(s platform.SpawnSpec) *Proc {
	f.next++
	p := &Proc{H: core.ProcHandle{Pid: f.next, StartUs: int64(f.next)}, Spec: s, Pgid: f.next, f: f, cpu: meter{at: time.Now()}}
	f.procs[p.H.Pid] = p
	return p
}

// Getenv is the value of key in the process's environment.
func (p *Proc) Getenv(key string) string {
	for _, kv := range p.Spec.Env {
		if k, v, _ := strings.Cut(kv, "="); k == key {
			return v
		}
	}
	return ""
}

// Arg is the word after flag in the process's argv, "" without one.
func (p *Proc) Arg(flag string) string {
	if i := slices.Index(p.Spec.Argv, flag); i >= 0 && i+1 < len(p.Spec.Argv) {
		return p.Spec.Argv[i+1]
	}
	return ""
}

// Listen makes the process listen on port until it exits.
func (p *Proc) Listen(port uint16) {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	if p.exit == nil {
		p.f.ports[port] = p.H.Pid
	}
}

// Exit ends the process with code.
func (p *Proc) Exit(code int) {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	p.end(core.ExitInfo{Code: code})
}

// Alive reports whether the process still runs.
func (p *Proc) Alive() bool {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	return p.exit == nil
}

// end, with f.mu held.
func (p *Proc) end(x core.ExitInfo) {
	if p.exit != nil {
		return
	}
	p.exit = &x
	for port, pid := range p.f.ports {
		if pid == p.H.Pid {
			delete(p.f.ports, port)
		}
	}
	for _, ch := range p.subs {
		ch <- x
	}
	p.subs = nil
}

// mark is the process's mark, read from its TMPDIR as the real platforms'
// third rule reads it.
func (p *Proc) mark(f *Platform) (platform.Tag, bool) {
	return platform.MarkOfTmp(f.root, p.Getenv("TMPDIR"))
}

// ---------- platform.Platform ----------

func (f *Platform) Spawn(k core.Key, step string, s platform.SpawnSpec) (core.ProcHandle, error) {
	if err := platform.CheckStep(k, step); err != nil {
		return core.ProcHandle{}, err
	}
	if _, err := os.Stat(string(s.Dir)); s.Dir != "" && err != nil {
		return core.ProcHandle{}, err // as a real exec fails on a missing working directory
	}
	s.Env = platform.StepEnv(s.Env, f.root, k, step, nil)
	f.mu.Lock()
	p := f.add(s)
	run := f.programs[s.Exe]
	f.mu.Unlock()
	if run != nil {
		run(p)
	}
	return p.H, nil
}

func (f *Platform) Members(k core.Key) ([]platform.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []platform.Member
	for _, p := range f.live() {
		if t, ok := p.mark(f); ok && platform.InLease(t, k, "") {
			out = append(out, platform.Member{H: p.H, Name: p.Name(), Tag: t})
		}
	}
	return out, nil
}

func (f *Platform) MemberOf(pid int) (core.Mark, core.ProcHandle, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.procs[pid]
	if p == nil || p.exit != nil {
		return nil, core.ProcHandle{}, false
	}
	t, ok := p.mark(f)
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	mark, ok := platform.MarkOf(t, f.idOf)
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	return mark, p.H, true
}

func (f *Platform) Kill(k core.Key, step string, sig core.Signal, grace time.Duration) error {
	s, err := platform.SignalOf(sig)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills = append(f.kills, string(k)+"/"+step+" "+string(sig)+" "+grace.String())
	if f.failKill != nil {
		if err := f.failKill(k, step, ""); err != nil {
			return err
		}
	}
	for _, p := range f.live() {
		if t, ok := p.mark(f); ok && platform.InLease(t, k, step) {
			p.end(core.ExitInfo{Code: 128 + int(s), Signal: sig, ByLease: true})
		}
	}
	return nil
}

// KillCall ends what platform.CallTargets names over the fake's processes:
// the call's marked ones and those of its recorded groups.
func (f *Platform) KillCall(c core.CallID, g platform.Groups, sig core.Signal, grace time.Duration) ([]platform.Member, error) {
	s, err := platform.SignalOf(sig)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills = append(f.kills, "call "+string(c)+" "+string(sig)+" "+grace.String())
	procs := f.table()
	marked := map[int]platform.Member{}
	for _, p := range f.live() {
		if t, ok := p.mark(f); ok {
			marked[p.H.Pid] = platform.Member{H: p.H, Name: p.Name(), Tag: t}
		}
	}
	found := platform.CallTargets(procs, marked, c, g)
	if f.failKill != nil {
		if err := f.failKill("", "", c); err != nil {
			return found, err
		}
	}
	for _, m := range found {
		f.procs[m.H.Pid].end(core.ExitInfo{Code: 128 + int(s), Signal: sig})
	}
	return found, nil
}

// Procs is the fake's live processes.
func (f *Platform) Procs() ([]platform.Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.table(), nil
}

// table is the live processes as a platform reads them, with f.mu held.
func (f *Platform) table() []platform.Proc {
	var out []platform.Proc
	for _, p := range f.live() {
		tmp := p.Getenv("TMPDIR")
		out = append(out, platform.Proc{H: p.H, Pgid: p.Pgid, Name: p.Name(), Exe: string(p.Spec.Exe), Env: true, Tmpdir: tmp})
	}
	return out
}

// Watch reports h's exit once; at once if h is no process of the fake's,
// or no longer runs.
func (f *Platform) Watch(h core.ProcHandle) <-chan core.ExitInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan core.ExitInfo, 1)
	p := f.procs[h.Pid]
	switch {
	case p == nil || p.H != h:
		ch <- core.ExitInfo{Code: -1}
	case p.exit != nil:
		ch <- *p.exit
	default:
		p.subs = append(p.subs, ch)
	}
	return ch
}

func (f *Platform) Same(h core.ProcHandle) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.procs[h.Pid]
	return p != nil && p.H == h && p.exit == nil
}

// ListenerOf finds the one of among that listens on port, by the listeners
// the fake's processes opened; only a live process that is still the one
// among names counts.
func (f *Platform) ListenerOf(port uint16, among []core.ProcHandle) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pid, ok := f.ports[port]
	if !ok {
		return 0, false
	}
	for _, h := range among {
		if p := f.procs[h.Pid]; h.Pid == pid && p != nil && p.H == h && p.exit == nil {
			return pid, true
		}
	}
	return 0, false
}

// Clone copies src to dst.
func (f *Platform) Clone(src, dst core.AbsPath) (core.CloneMode, error) {
	if err := os.CopyFS(string(dst), os.DirFS(string(src))); err != nil {
		return "", err
	}
	return platform.CloneCopy, nil
}

// cores is the fake machine's: Load's.
const cores = 8

// SetIdle makes the machine's idle CPU idle milli-cores from now on; it
// starts all idle.
func (f *Platform) SetIdle(idle core.Milli) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	f.busy.set(now, cores*1000-idle)
	f.idle.set(now, idle)
}

// Burn makes the process use m milli-cores of CPU from now on.
func (p *Proc) Burn(m core.Milli) {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	p.cpu.set(time.Now(), m)
}

// Hold makes the process hold b bytes of memory from now on.
func (p *Proc) Hold(b core.Bytes) {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	p.mem = b
}

// CPU is the machine's busy and idle time so far, in milliseconds.
func (f *Platform) CPU() (platform.CPUTimes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCPU != nil {
		return platform.CPUTimes{}, f.failCPU
	}
	now := time.Now()
	return platform.CPUTimes{Cores: cores, Busy: uint64(f.busy.read(now) / time.Millisecond), Idle: uint64(f.idle.read(now) / time.Millisecond)}, nil
}

// Memory is what SetMemory set: 16 GiB of 32 until then.
func (f *Platform) Memory() (platform.Mem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mem.Total == 0 {
		return platform.Mem{Avail: 16 << 30, Total: 32 << 30}, nil
	}
	return f.mem, nil
}

// SetMemory sets what Memory reads from now on.
func (f *Platform) SetMemory(m platform.Mem) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mem = m
}

// CallUse sums the CPU time and the memory of each call's live marked
// processes.
func (f *Platform) CallUse(calls []core.CallID) (map[core.CallID]platform.Use, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	out := make(map[core.CallID]platform.Use, len(calls))
	for _, c := range calls {
		out[c] = platform.Use{}
	}
	for _, p := range f.live() {
		if t, ok := p.mark(f); ok {
			if ct, ok := t.(platform.CallTag); ok && slices.Contains(calls, ct.Call) {
				o := out[ct.Call]
				o.CPU, o.Mem = o.CPU+p.cpu.read(now), o.Mem+p.mem
				out[ct.Call] = o
			}
		}
	}
	return out, nil
}

// ProcCPU is the CPU time of each live process that is a member of one of
// calls or of a lease keyed in keys.
func (f *Platform) ProcCPU(calls []core.CallID, keys []core.Key) (map[core.ProcHandle]time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	out := map[core.ProcHandle]time.Duration{}
	for _, p := range f.live() {
		if t, ok := p.mark(f); ok && platform.TagIn(t, calls, keys) {
			out[p.H] = p.cpu.read(now)
		}
	}
	return out, nil
}

func (f *Platform) Layout() core.Layout  { return core.Layout{Root: f.root, SocketLimit: 100} }
func (f *Platform) Load() core.LoadStamp { return core.LoadStamp{Load1Milli: 1000, Cores: cores} }

// live is the live processes, in pid order, with f.mu held.
func (f *Platform) live() []*Proc {
	var out []*Proc
	for _, pid := range slices.Sorted(maps.Keys(f.procs)) {
		if p := f.procs[pid]; p.exit == nil {
			out = append(out, p)
		}
	}
	return out
}

// Name is the process's command name: its program's base name, "fake"
// for one no spawn started.
func (p *Proc) Name() string {
	if p.Spec.Exe == "" {
		return "fake"
	}
	return filepath.Base(string(p.Spec.Exe))
}

// String names the process for a test's message.
func (p *Proc) String() string {
	return "pid " + strconv.Itoa(p.H.Pid) + " " + string(p.Spec.Exe)
}
