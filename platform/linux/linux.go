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
	Shim    string         // runs Shim when argv[1] is "shim"; default this executable
	DropEnv []string       // [spawn] drop_env
	Skip    []core.AbsPath // [members] skip: no member, nor its descendants
	// IDOf names the lease a key belongs to; MemberOf answers only for
	// known keys. The daemon reads it from its state, then plan.json.
	IDOf func(core.Key) (core.LeaseID, bool)
}

// Linux is the backend. It is safe for concurrent use.
type Linux struct {
	cfg   Config
	sd    *manager
	mgrCg string // the user manager's cgroup, e.g. /user.slice/user-1001.slice/user@1001.service
	base  string // /sys/fs/cgroup + mgrCg + /<prefix>.slice

	mu     sync.Mutex
	stamps map[int]stamp    // what a spawn or a scan found, until the process exits
	exits  map[int]*exitBox // the processes this daemon spawned, by pid
}

type stamp struct {
	h    core.ProcHandle
	key  core.Key
	step string
	call core.CallID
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
	if cfg.Shim == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cfg.Shim = exe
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
		cfg: cfg, sd: sd, mgrCg: mgr, base: "/sys/fs/cgroup" + mgr + "/" + cfg.Prefix + ".slice",
		stamps: map[int]stamp{}, exits: map[int]*exitBox{},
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
	proc, err := os.StartProcess(p.cfg.Shim, []string{"lease", "shim"}, &os.ProcAttr{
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
	p.stamps[h.Pid] = stamp{h: h, key: k, step: step}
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
// keeps its exit for Watch.
func (p *Linux) reap(proc *os.Process, box *exitBox, k core.Key, scope string) {
	scopeOOM, sliceOOM := oomKills(p.sliceDir(k)+"/"+scope), oomKills(p.sliceDir(k))
	ps, _ := proc.Wait()
	if ps != nil {
		ws := ps.Sys().(syscall.WaitStatus)
		box.info.Code = ws.ExitStatus()
		if ws.Signaled() {
			box.info.Code = 128 + int(ws.Signal())
			box.info.Signal = sigName(ws.Signal())
			if ws.Signal() == syscall.SIGKILL {
				box.info.OOM = oomKills(p.sliceDir(k)+"/"+scope) > scopeOOM || oomKills(p.sliceDir(k)) > sliceOOM
			}
		}
	}
	p.mu.Lock()
	delete(p.stamps, proc.Pid)
	delete(p.exits, proc.Pid)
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

func (p *Linux) handle(pid int, st stat) core.ProcHandle {
	h := core.ProcHandle{Pid: pid, StartUs: st.startUs}
	if _, _, unit, ok := p.unitOf(readCgroup(pid)); ok {
		h.Unit = unit
	}
	return h
}

// who is one process's membership, by §6's rules.
type who struct {
	key  core.Key
	step string
	call core.CallID
}

func (w who) member() bool { return w.key != "" || w.call != "" }

// scan classifies every live process by §6's four rules, for Members and
// Kill: the scopes under lease.slice, the stamps, readable TMPDIRs, then the
// closure over parents and group leaders for unreadable environments.
func (p *Linux) scan() map[int]stamp {
	found := map[int]who{}
	p.walkScopes(func(pid int, k core.Key, step string) { found[pid] = who{key: k, step: step} })
	stats := map[int]stat{}
	p.mu.Lock()
	stamps := maps.Clone(p.stamps)
	p.mu.Unlock()
	for pid, s := range stamps {
		if _, ok := found[pid]; !ok && p.Same(s.h) {
			found[pid] = who{key: s.key, step: s.step, call: s.call}
		}
	}
	var closure []int
	for _, pid := range allPids() {
		if _, ok := found[pid]; ok {
			continue
		}
		tmp, readable := readTmp(pid)
		if !readable {
			closure = append(closure, pid)
			continue
		}
		if k, step, call, ok := platform.MarkOfTmp(p.cfg.Root, tmp); ok {
			found[pid] = who{key: k, step: step, call: call}
		}
	}
	statOf := func(pid int) (stat, bool) {
		if st, ok := stats[pid]; ok {
			return st, true
		}
		st, ok := readStat(pid)
		if ok {
			stats[pid] = st
		}
		return st, ok
	}
	for grew := true; grew; { // the closure, to a fixpoint
		grew = false
		for _, pid := range closure {
			if _, ok := found[pid]; ok {
				continue
			}
			st, ok := statOf(pid)
			if !ok {
				continue
			}
			for _, up := range []int{st.ppid, st.pgrp} {
				if w, ok := found[up]; ok && up != pid {
					found[pid], grew = w, true
					break
				}
			}
		}
	}
	// A TMPDIR elsewhere in a lease's folder names the lease; the closure
	// names the step.
	for pid, w := range found {
		if w.key != "" && w.step == "" {
			if st, ok := statOf(pid); ok {
				for _, up := range []int{st.ppid, st.pgrp} {
					if u, ok := found[up]; ok && u.key == w.key && u.step != "" {
						w.step = u.step
						found[pid] = w
						break
					}
				}
			}
		}
	}
	out := map[int]stamp{}
	for pid, w := range found {
		st, ok := statOf(pid)
		if !ok || st.dead || p.skipped(pid, statOf) {
			continue
		}
		out[pid] = stamp{h: p.handle(pid, st), key: w.key, step: w.step, call: w.call}
	}
	p.remember(out)
	return out
}

// walkScopes lists the processes in every step scope under lease.slice.
func (p *Linux) walkScopes(f func(pid int, k core.Key, step string)) {
	sls, _ := os.ReadDir(p.base)
	for _, sl := range sls {
		if !sl.IsDir() || !strings.HasSuffix(sl.Name(), ".slice") {
			continue
		}
		scopes, _ := os.ReadDir(p.base + "/" + sl.Name())
		for _, sc := range scopes {
			if !sc.IsDir() {
				continue
			}
			k, step, _, ok := p.unitOf(p.mgrCg + "/" + p.cfg.Prefix + ".slice/" + sl.Name() + "/" + sc.Name())
			if !ok {
				continue
			}
			for _, pid := range cgroupProcs(p.base + "/" + sl.Name() + "/" + sc.Name()) {
				f(pid, k, step)
			}
		}
	}
}

// skipped: pid's executable, or an ancestor's, is in [members] skip.
func (p *Linux) skipped(pid int, statOf func(int) (stat, bool)) bool {
	if len(p.cfg.Skip) == 0 {
		return false
	}
	for depth := 0; pid > 1 && depth < 64; depth++ {
		if slices.Contains(p.cfg.Skip, core.AbsPath(readExe(pid))) {
			return true
		}
		st, ok := statOf(pid)
		if !ok {
			return false
		}
		pid = st.ppid
	}
	return false
}

// remember keeps every stamp a scan found until its process exits, so a
// process whose parent exits after a scan stays a member.
func (p *Linux) remember(found map[int]stamp) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, s := range p.stamps {
		if _, live := found[pid]; !live && p.exits[pid] == nil && !p.Same(s.h) {
			delete(p.stamps, pid)
		}
	}
	for pid, s := range found {
		if _, ok := p.stamps[pid]; !ok {
			p.stamps[pid] = s
		}
	}
}

func (p *Linux) Members(k core.Key) ([]core.ProcHandle, error) {
	var out []core.ProcHandle
	for _, s := range p.scan() {
		if s.key == k {
			out = append(out, s.h)
		}
	}
	slices.SortFunc(out, func(a, b core.ProcHandle) int { return a.Pid - b.Pid })
	return out, nil
}

func (p *Linux) MemberOf(pid int) (core.Mark, core.ProcHandle, bool) {
	w, st, ok := p.whoIs(pid, 0)
	if !ok || st.dead || p.skipped(pid, readStat) {
		return nil, core.ProcHandle{}, false
	}
	h := p.handle(pid, st)
	if w.call != "" {
		return core.CallMark{ID: w.call}, h, true
	}
	id, known := p.cfg.IDOf(w.key)
	if !known {
		return nil, core.ProcHandle{}, false
	}
	return core.LeaseMark{ID: id, Step: w.step}, h, true
}

// whoIs applies §6's rules to one process: its stamp, its scope, its
// TMPDIR, then for an unreadable environment its parent and group leader.
func (p *Linux) whoIs(pid, depth int) (who, stat, bool) {
	st, ok := readStat(pid)
	if !ok || depth > 64 || pid <= 1 {
		return who{}, st, false
	}
	p.mu.Lock()
	s, stamped := p.stamps[pid]
	p.mu.Unlock()
	if stamped && s.h.StartUs == st.startUs {
		return who{key: s.key, step: s.step, call: s.call}, st, true
	}
	if k, step, _, ok := p.unitOf(readCgroup(pid)); ok {
		return who{key: k, step: step}, st, true
	}
	tmp, readable := readTmp(pid)
	if readable {
		k, step, call, ok := platform.MarkOfTmp(p.cfg.Root, tmp)
		if !ok {
			return who{}, st, false
		}
		w := who{key: k, step: step, call: call}
		if k != "" && step == "" {
			for _, up := range []int{st.ppid, st.pgrp} {
				if u, _, ok := p.whoIs(up, depth+1); ok && up != pid && u.key == k {
					w.step = u.step
					break
				}
			}
		}
		return w, st, true
	}
	for _, up := range []int{st.ppid, st.pgrp} {
		if up == pid {
			continue
		}
		if w, _, ok := p.whoIs(up, depth+1); ok {
			return w, st, true
		}
	}
	return who{}, st, false
}

// ---------- Kill ----------

func (p *Linux) targets(k core.Key, step string) map[int]core.ProcHandle {
	out := map[int]core.ProcHandle{}
	for pid, s := range p.scan() {
		if s.key == k && (step == "" || s.step == step) {
			out[pid] = s.h
		}
	}
	return out
}

// Kill: sig to each member by verified identity, up to grace for them to
// go, then cgroup.kill on the scope or slice when everything in it is a
// member, and SIGKILL by verified identity for members outside it (a
// launcher's own systemd-run scopes), until none is left. Kill of the whole
// lease, which only a delete does, then stops its slice: an empty slice
// stays active otherwise (P5).
func (p *Linux) Kill(k core.Key, step string, sig core.Signal, grace time.Duration) error {
	s, err := signalOf(sig)
	if err != nil {
		return err
	}
	dir := p.sliceDir(k)
	if step != "" {
		dir += "/" + p.scopeName(k, step)
	}
	t := p.targets(k, step)
	for _, h := range t {
		p.signal(h, s)
	}
	p.awaitGone(t, grace)
	deadline := time.Now().Add(5 * time.Second)
	for {
		t = p.targets(k, step)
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
	if !p.Same(h) { // guard:I3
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

var signals = map[core.Signal]syscall.Signal{
	"TERM": syscall.SIGTERM, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT, "HUP": syscall.SIGHUP, "KILL": syscall.SIGKILL,
}

func signalOf(s core.Signal) (syscall.Signal, error) {
	if v, ok := signals[s]; ok {
		return v, nil
	}
	return 0, fmt.Errorf("signal %q", s)
}

func sigName(s syscall.Signal) core.Signal {
	for k, v := range signals {
		if v == s {
			return k
		}
	}
	return core.Signal(strconv.Itoa(int(s)))
}

// ---------- Watch ----------

// Watch reports h's exit once. A process this daemon spawned reports its
// code; one adopted after a restart reports code -1, since only a parent
// reads an exit status. OOM is named from the scope's memory.events.
func (p *Linux) Watch(h core.ProcHandle) <-chan core.ExitInfo {
	ch := make(chan core.ExitInfo, 1)
	p.mu.Lock()
	box := p.exits[h.Pid]
	p.mu.Unlock()
	if box != nil && box.start == h.StartUs {
		go func() { <-box.done; ch <- box.info; close(ch) }()
		return ch
	}
	fd, err := unix.PidfdOpen(h.Pid, unix.PIDFD_NONBLOCK)
	if err != nil {
		ch <- core.ExitInfo{Code: -1}
		close(ch)
		return ch
	}
	if !p.Same(h) {
		unix.Close(fd)
		ch <- core.ExitInfo{Code: -1}
		close(ch)
		return ch
	}
	scope := ""
	if k, _, unit, ok := p.unitOf(readCgroup(h.Pid)); ok {
		scope = p.sliceDir(k) + "/" + unit
	}
	before := oomKills(scope)
	go func() {
		f := os.NewFile(uintptr(fd), "pidfd")
		defer f.Close()
		if raw, err := f.SyscallConn(); err == nil {
			raw.Read(func(fd uintptr) bool {
				n, _ := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
				return n > 0
			})
		}
		ch <- core.ExitInfo{Code: -1, OOM: scope != "" && oomKills(scope) > before}
		close(ch)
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
