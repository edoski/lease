//go:build linux

// Package linux is §6's platform on Linux with a systemd user manager: each
// step runs in its own scope, lease-<key>-<step>.scope, in the lease's
// slice, lease-<key>.slice, a child of lease.slice by name.
package linux

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Config is what the daemon knows at start, from machine config.
type Config struct {
	Root    core.AbsPath   // lease's root; default $HOME/.lease
	Prefix  string         // unit names; default "lease": lease.slice, lease-<key>.slice
	DropEnv []string       // [spawn] drop_env
	Skip    []core.AbsPath // [members] skip: no member, nor its descendants
	// IDOf names the lease a key belongs to; MemberOf answers only for
	// known keys. The daemon reads it from its state, then plan.json.
	IDOf func(core.Key) (core.LeaseID, bool)
}

// Linux is the backend. It is safe for concurrent use.
type Linux struct {
	cfg   Config
	shim  string // this executable, which runs Shim when argv[1] is "shim"
	sd    *manager
	mgrCg string // the user manager's cgroup, e.g. /user.slice/user-1001.slice/user@1001.service
	base  string // /sys/fs/cgroup + mgrCg + /<prefix>.slice

	skip map[string]bool // [members] skip, as /proc/<pid>/exe names each

	mu     sync.Mutex
	stamps map[int]platform.Member // what a spawn or the closure found, until the process exits
	exits  map[int]*exitBox        // the processes this daemon spawned, by pid
}

type exitBox struct {
	start int64
	done  chan struct{}
	info  core.ExitInfo
}

var _ platform.Platform = (*Linux)(nil)

func New(cfg Config) (*Linux, error) {
	if cfg.Root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cfg.Root = core.AbsPath(filepath.Join(home, ".lease"))
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "lease"
	}
	shim, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if cfg.IDOf == nil {
		return nil, errors.New("linux platform: IDOf is required")
	}
	mgr := userManagerCgroup(readCgroup(os.Getpid()))
	if mgr == "" {
		return nil, errors.New("linux platform: not under a systemd user manager")
	}
	sd, err := dialManager()
	if err != nil {
		return nil, err
	}
	return &Linux{
		cfg: cfg, shim: shim, sd: sd, mgrCg: mgr, base: "/sys/fs/cgroup" + mgr + "/" + cfg.Prefix + ".slice",
		skip: platform.SkipSet(cfg.Skip), stamps: map[int]platform.Member{}, exits: map[int]*exitBox{},
	}, nil
}

// userManagerCgroup cuts a cgroup path after its user@<uid>.service.
func userManagerCgroup(cg string) string {
	parts := strings.Split(cg, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "user@") && strings.HasSuffix(p, ".service") {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

func (p *Linux) Close() error { return p.sd.conn.Close() }

func (p *Linux) sliceName(k core.Key) string { return p.cfg.Prefix + "-" + string(k) + ".slice" }
func (p *Linux) sliceDir(k core.Key) string  { return p.base + "/" + p.sliceName(k) }
func (p *Linux) scopeName(k core.Key, step string) string {
	return p.cfg.Prefix + "-" + string(k) + "-" + escape(step) + ".scope"
}

// unitOf reads a cgroup path: the lease and step whose scope holds it.
func (p *Linux) unitOf(cg string) (core.Key, string, string, bool) {
	rest, ok := strings.CutPrefix(cg, p.mgrCg+"/"+p.cfg.Prefix+".slice/"+p.cfg.Prefix+"-")
	if !ok || len(rest) < 5 {
		return "", "", "", false
	}
	k := core.Key(rest[:5])
	rest, ok = strings.CutPrefix(rest[5:], ".slice/"+p.cfg.Prefix+"-"+string(k)+"-")
	if !ok {
		return "", "", "", false
	}
	scope, _, _ := strings.Cut(rest, "/")
	esc, ok := strings.CutSuffix(scope, ".scope")
	if !ok {
		return "", "", "", false
	}
	return k, unescape(esc), p.cfg.Prefix + "-" + string(k) + "-" + scope, true
}

// ---------- Spawn ----------

type shimMsg struct {
	Exe  string
	Argv []string
}

// Spawn starts `<shim> shim` blocked on a pipe, puts it in the step's scope
// through the user manager, then lets it execve: the program is in its
// scope before its first instruction (E2).
func (p *Linux) Spawn(k core.Key, step string, s platform.SpawnSpec) (core.ProcHandle, error) {
	if err := platform.CheckStep(k, step); err != nil {
		return core.ProcHandle{}, err
	}
	if err := os.MkdirAll(string(core.TmpDir(p.cfg.Root, k, step)), 0o700); err != nil {
		return core.ProcHandle{}, err // TMPDIR must exist before the step's first instruction
	}
	goR, goW, err := os.Pipe()
	if err != nil {
		return core.ProcHandle{}, err
	}
	defer goR.Close()
	defer goW.Close()
	stR, stW, err := os.Pipe()
	if err != nil {
		return core.ProcHandle{}, err
	}
	defer stR.Close()
	defer stW.Close()
	files := []*os.File{s.Stdio[0], s.Stdio[1], s.Stdio[2], goR, stW}
	for i := range 3 {
		if files[i] == nil {
			null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
			if err != nil {
				return core.ProcHandle{}, err
			}
			defer null.Close()
			files[i] = null
		}
	}
	proc, err := os.StartProcess(p.shim, []string{"lease", "shim"}, &os.ProcAttr{
		Dir: string(s.Dir), Env: platform.StepEnv(s.Env, p.cfg.Root, k, step, p.cfg.DropEnv), Files: files,
		Sys: &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return core.ProcHandle{}, fmt.Errorf("spawn %s: %w", s.Exe, err)
	}
	goR.Close()
	stW.Close()
	fail := func(err error) (core.ProcHandle, error) {
		proc.Kill()
		proc.Wait()
		return core.ProcHandle{}, err
	}
	st, ok := readStat(proc.Pid)
	if !ok {
		return fail(fmt.Errorf("spawn %s: shim gone", s.Exe))
	}
	scope := p.scopeName(k, step)
	if err := p.sd.startScope(scope, p.sliceName(k), proc.Pid); err != nil {
		return fail(err)
	}
	if err := p.awaitScope(proc.Pid, scope); err != nil {
		return fail(err)
	}
	h := core.ProcHandle{Pid: proc.Pid, StartUs: st.startUs, Unit: scope}
	box := &exitBox{start: st.startUs, done: make(chan struct{})}
	p.mu.Lock()
	p.stamps[h.Pid] = platform.Member{H: h, Tag: platform.Tag{Key: k, Step: step}}
	p.exits[h.Pid] = box
	p.mu.Unlock()
	go p.reap(proc, box, k, scope)
	if err := json.NewEncoder(goW).Encode(shimMsg{Exe: string(s.Exe), Argv: s.Argv}); err != nil {
		return core.ProcHandle{}, err
	}
	goW.Close()
	msg, _ := io.ReadAll(stR) // EOF without a byte: the exec happened
	if len(msg) > 0 {
		<-box.done
		return core.ProcHandle{}, fmt.Errorf("exec %s: %s", s.Exe, msg)
	}
	return h, nil
}

// awaitScope waits until the manager has moved pid into scope.
func (p *Linux) awaitScope(pid int, scope string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.HasSuffix(readCgroup(pid), "/"+scope) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d not in %s after 5s", pid, scope)
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// reap waits for a spawned process, so it never lingers as a zombie, and
// keeps its exit for Watch, which may come after the exit.
func (p *Linux) reap(proc *os.Process, box *exitBox, k core.Key, scope string) {
	scopeDir, sliceDir := p.sliceDir(k)+"/"+scope, p.sliceDir(k)
	scopeOOM, sliceOOM := oomKills(scopeDir), oomKills(sliceDir)
	box.info = platform.ExitOf(proc.Wait())
	if box.info.Signal == core.SigKILL {
		if _, err := os.Stat(scopeDir); err == nil {
			box.info.OOM = oomKills(scopeDir) > scopeOOM
		} else { // the scope is gone: only the slice still counts
			box.info.OOM = oomKills(sliceDir) > sliceOOM
		}
	}
	p.mu.Lock()
	delete(p.stamps, proc.Pid)
	p.mu.Unlock()
	close(box.done)
}

// oomKills is a cgroup's oom_kill count: processes in it killed by any OOM
// killer, the machine's included. A cgroup that is gone counts 0.
func oomKills(dir string) int {
	b, err := os.ReadFile(dir + "/memory.events")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

// Shim is `lease shim`: wait until the daemon has placed this process in its
// scope, then become the step's program. It never returns.
func Shim() {
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	status := os.NewFile(4, "status")
	var m shimMsg
	if err := json.NewDecoder(os.NewFile(3, "go")).Decode(&m); err != nil {
		os.Exit(127) // the daemon gave up on this spawn
	}
	err := syscall.Exec(m.Exe, m.Argv, os.Environ())
	status.WriteString(err.Error())
	os.Exit(127)
}

// ---------- identity and membership ----------

func (p *Linux) Same(h core.ProcHandle) bool {
	st, ok := readStat(h.Pid)
	return ok && !st.dead && h.Same(core.ProcHandle{Pid: h.Pid, StartUs: st.startUs})
}

// scoped is a process a step's scope holds: rule 2.
type scoped struct {
	tag  platform.Tag
	unit string
}

// resolver resolves membership over /proc, reading each process at most
// once and only when a rule needs it. scopes is rule 2 from the cgroup
// tree; nil reads each process's own cgroup.
func (p *Linux) resolver(scopes map[int]scoped) *platform.Resolver {
	p.mu.Lock()
	stamps := slices.Collect(maps.Values(p.stamps))
	p.mu.Unlock()
	return platform.NewResolver(p.cfg.Root, p.skip, func(pid int) (platform.Proc, bool) { return p.proc(pid, scopes) }, stamps, p.calls())
}

// proc reads one live process; false for one gone, a zombie or exiting.
func (p *Linux) proc(pid int, scopes map[int]scoped) (platform.Proc, bool) {
	st, ok := readStat(pid)
	if !ok || st.dead {
		return platform.Proc{}, false
	}
	x := platform.Proc{H: core.ProcHandle{Pid: pid, StartUs: st.startUs}, Parent: st.ppid, Pgid: st.pgrp}
	sc, in := scopes[pid]
	if scopes == nil {
		if k, step, unit, ok := p.unitOf(readCgroup(pid)); ok {
			sc, in = scoped{tag: platform.Tag{Key: k, Step: step}, unit: unit}, true
		}
	}
	if in {
		x.Scope, x.H.Unit = sc.tag, sc.unit
	}
	x.Tmpdir, x.Env = readTmp(pid)
	if !x.Env {
		x.Foreign = !killable(pid) // another user's process: lease could not stop it
	}
	if len(p.skip) > 0 {
		x.Exe = readExe(pid)
	}
	return x, true
}

// calls lists the open calls by their folders, <root>/c/<call>/.
func (p *Linux) calls() []core.CallID {
	ents, _ := os.ReadDir(filepath.Join(string(p.cfg.Root), "c"))
	var out []core.CallID
	for _, e := range ents {
		if _, ok := platform.CallHandle(core.CallID(e.Name())); ok && e.IsDir() {
			out = append(out, core.CallID(e.Name()))
		}
	}
	return out
}

// scopes lists the processes in every step scope under the prefix's slice.
func (p *Linux) scopes() (map[int]scoped, error) {
	out := map[int]scoped{}
	sls, err := os.ReadDir(p.base)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, sl := range sls {
		if !sl.IsDir() || !strings.HasSuffix(sl.Name(), ".slice") {
			continue
		}
		scopes, _ := os.ReadDir(p.base + "/" + sl.Name())
		for _, sc := range scopes {
			if !sc.IsDir() {
				continue
			}
			k, step, unit, ok := p.unitOf(p.mgrCg + "/" + p.cfg.Prefix + ".slice/" + sl.Name() + "/" + sc.Name())
			if !ok {
				continue
			}
			for _, pid := range cgroupProcs(p.base + "/" + sl.Name() + "/" + sc.Name()) {
				out[pid] = scoped{tag: platform.Tag{Key: k, Step: step}, unit: unit}
			}
		}
	}
	return out, nil
}

// scan resolves every live process.
func (p *Linux) scan() (map[int]platform.Member, error) {
	scopes, err := p.scopes()
	if err != nil {
		return nil, err
	}
	pids, err := allPids()
	if err != nil {
		return nil, err
	}
	r := p.resolver(scopes)
	out := map[int]platform.Member{}
	for _, pid := range pids {
		if m, ok := r.Of(pid); ok {
			out[pid] = m
		}
	}
	p.remember(r.Closed())
	return out, nil
}

// remember keeps what the closure found (rule 4) until the process exits,
// so a process whose parent exits after a scan stays a member. A TMPDIR or
// a scope is read again each time.
func (p *Linux) remember(closed []platform.Member) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, s := range p.stamps {
		if p.exits[pid] == nil && !p.Same(s.H) {
			delete(p.stamps, pid)
		}
	}
	for _, m := range closed {
		if _, ok := p.stamps[m.H.Pid]; !ok {
			p.stamps[m.H.Pid] = m
		}
	}
}

// Members is every live process of the lease and its step, ordered by pid.
func (p *Linux) Members(k core.Key) ([]platform.Member, error) {
	return p.where(func(t platform.Tag) bool { return t.Call == "" && t.Key == k })
}

func (p *Linux) MemberOf(pid int) (core.Mark, core.ProcHandle, bool) {
	r := p.resolver(nil)
	m, ok := r.Of(pid)
	p.remember(r.Closed())
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	if m.Call != "" {
		return core.CallMark{ID: m.Call}, m.H, true
	}
	id, known := p.cfg.IDOf(m.Key)
	if !known {
		return nil, core.ProcHandle{}, false
	}
	return core.LeaseMark{ID: id, Step: m.Step}, m.H, true
}

// where is every member whose tag matches, ordered by pid.
func (p *Linux) where(match func(platform.Tag) bool) ([]platform.Member, error) {
	found, err := p.scan()
	if err != nil {
		return nil, err
	}
	var out []platform.Member
	for _, m := range found {
		if match(m.Tag) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b platform.Member) int { return a.H.Pid - b.H.Pid })
	return out, nil
}

// ---------- Kill ----------

// targets is the members of the step ("" the whole lease), by pid.
func (p *Linux) targets(k core.Key, step string) (map[int]core.ProcHandle, error) {
	return p.byPid(func(t platform.Tag) bool { return t.Call == "" && t.Key == k && (step == "" || t.Step == step) })
}

func (p *Linux) byPid(match func(platform.Tag) bool) (map[int]core.ProcHandle, error) {
	ms, err := p.where(match)
	out := map[int]core.ProcHandle{}
	for _, m := range ms {
		out[m.H.Pid] = m.H
	}
	return out, err
}

// KillCall stops everything carrying the call's mark: sig by verified
// identity, up to grace, then SIGKILL until none is left. A call's command
// runs in its caller's tree, under no cgroup of lease's, so every signal
// goes by pidfd.
func (p *Linux) KillCall(c core.CallID, sig core.Signal, grace time.Duration) ([]core.ProcHandle, error) {
	s, err := platform.SignalOf(sig)
	if err != nil {
		return nil, err
	}
	of := func() (map[int]core.ProcHandle, error) {
		return p.byPid(func(t platform.Tag) bool { return t.Call == c })
	}
	t, err := of()
	if err != nil {
		return nil, err
	}
	first := make([]core.ProcHandle, 0, len(t))
	for _, h := range t {
		first = append(first, h)
		p.signal(h, s)
	}
	slices.SortFunc(first, func(a, b core.ProcHandle) int { return a.Pid - b.Pid })
	p.awaitGone(t, grace)
	for deadline := time.Now().Add(5 * time.Second); ; {
		if t, err = of(); err != nil || len(t) == 0 {
			return first, err
		}
		if time.Now().After(deadline) {
			return first, fmt.Errorf("kill call %s: %d processes survive SIGKILL", c, len(t))
		}
		for _, h := range t {
			p.signal(h, syscall.SIGKILL)
		}
		p.awaitGone(t, 100*time.Millisecond)
	}
}

// HandleOf is pid's handle, its pid and start time since boot; false if it
// is gone or a zombie. A call's id is its CLI's handle.
func HandleOf(pid int) (core.ProcHandle, bool) {
	st, ok := readStat(pid)
	if !ok || st.dead {
		return core.ProcHandle{}, false
	}
	return core.ProcHandle{Pid: pid, StartUs: st.startUs}, true
}

// Kill: sig to each member by verified identity, up to grace for them to
// go, then cgroup.kill on the scope or slice when everything in it is a
// member, and SIGKILL by verified identity for members outside it (a
// launcher's own systemd-run scopes), until none is left. Kill of the whole
// lease, which only a delete does, then stops its slice: an empty slice
// stays active otherwise (P5).
func (p *Linux) Kill(k core.Key, step string, sig core.Signal, grace time.Duration) error {
	s, err := platform.SignalOf(sig)
	if err != nil {
		return err
	}
	dir := p.sliceDir(k)
	if step != "" {
		dir += "/" + p.scopeName(k, step)
	}
	t, err := p.targets(k, step)
	if err != nil {
		return err
	}
	for _, h := range t {
		p.signal(h, s)
	}
	p.awaitGone(t, grace)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if t, err = p.targets(k, step); err != nil {
			return err
		}
		if len(t) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("kill %s/%s: %d processes survive SIGKILL", k, step, len(t))
		}
		if procs := cgroupProcs(dir); len(procs) > 0 && !slices.ContainsFunc(procs, func(pid int) bool { _, ok := t[pid]; return !ok }) {
			os.WriteFile(dir+"/cgroup.kill", []byte("1"), 0)
		}
		for _, h := range t {
			p.signal(h, syscall.SIGKILL)
		}
		p.awaitGone(t, 100*time.Millisecond)
	}
	if step == "" && len(cgroupProcs(dir)) == 0 {
		return p.sd.stop(p.sliceName(k))
	}
	return nil
}

// signal sends s to h only if the pidfd it opens is still h.
func (p *Linux) signal(h core.ProcHandle, s syscall.Signal) {
	fd, err := unix.PidfdOpen(h.Pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	if !p.Same(h) {
		return
	}
	unix.PidfdSendSignal(fd, s, nil, 0)
}

func (p *Linux) awaitGone(t map[int]core.ProcHandle, d time.Duration) {
	deadline := time.Now().Add(d)
	for {
		alive := false
		for _, h := range t {
			if p.Same(h) {
				alive = true
				break
			}
		}
		if !alive || time.Now().After(deadline) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// ---------- Watch ----------

// Watch reports h's exit once. A process this daemon spawned reports its
// code, even when it exited before the call; one adopted after a restart
// reports code -1, since only a parent reads an exit status. OOM is named
// from the scope's memory.events.
func (p *Linux) Watch(h core.ProcHandle) <-chan core.ExitInfo {
	ch := make(chan core.ExitInfo, 1)
	p.mu.Lock()
	box := p.exits[h.Pid]
	if box != nil && box.start != h.StartUs {
		box = nil
	}
	p.mu.Unlock()
	if box != nil {
		go func() {
			<-box.done
			p.mu.Lock()
			if p.exits[h.Pid] == box {
				delete(p.exits, h.Pid)
			}
			p.mu.Unlock()
			ch <- box.info
		}()
		return ch
	}
	scope := ""
	if k, _, unit, ok := p.unitOf(readCgroup(h.Pid)); ok {
		scope = p.sliceDir(k) + "/" + unit
	}
	before := oomKills(scope)
	// exited reports the exit once the start time says the process is gone,
	// rereading it while it still runs: a pidfd or poll error is no exit.
	exited := func() {
		for p.Same(h) {
			time.Sleep(50 * time.Millisecond)
		}
		ch <- core.ExitInfo{Code: -1, OOM: scope != "" && oomKills(scope) > before}
	}
	fd, err := unix.PidfdOpen(h.Pid, unix.PIDFD_NONBLOCK)
	switch {
	case errors.Is(err, unix.ESRCH):
		exited()
		return ch
	case err != nil: // no pidfd to spare: watch by rereading the start time
		go exited()
		return ch
	}
	if !p.Same(h) {
		unix.Close(fd)
		exited()
		return ch
	}
	go func() {
		f := os.NewFile(uintptr(fd), "pidfd")
		if raw, err := f.SyscallConn(); err == nil {
			raw.Read(func(fd uintptr) bool {
				n, _ := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
				return n > 0
			})
		}
		f.Close()
		exited()
	}()
	return ch
}

// ---------- ListenerOf ----------

// ListenerOf matches the sockets of the given processes, each still the
// same process, against the kernel's listening sockets on port.
func (p *Linux) ListenerOf(port uint16, among []core.ProcHandle) (int, bool) {
	inodes, err := listening(port)
	if err != nil || len(inodes) == 0 {
		return 0, false
	}
	for _, h := range among {
		if !p.Same(h) {
			continue
		}
		for _, ino := range sockets(h.Pid) {
			if inodes[ino] {
				return h.Pid, true
			}
		}
	}
	return 0, false
}

// ---------- Layout, Load ----------

func (p *Linux) Layout() core.Layout { return core.Layout{Root: p.cfg.Root, SocketLimit: 100} }

func (p *Linux) Load() core.LoadStamp {
	b, _ := os.ReadFile("/proc/loadavg")
	f := strings.Fields(string(b))
	l := 0.0
	if len(f) > 0 {
		l, _ = strconv.ParseFloat(f[0], 64)
	}
	return core.LoadStamp{Load1Milli: int(l*1000 + 0.5), Cores: runtime.NumCPU()}
}
