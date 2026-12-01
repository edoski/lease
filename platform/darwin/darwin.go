//go:build darwin

// Package darwin is §6's platform on macOS: each step's processes lead
// their own sessions, membership is read from stamps, TMPDIR
// (KERN_PROCARGS2) and the closure over parents and group leaders, kills go
// by verified stamp, exits by kqueue, listeners by each process's own
// sockets, and clones by clonefile. Activation comes from a LaunchAgent's
// socket (activate.go). No cgo: libSystem is called through trampolines.
package darwin

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	Root    core.AbsPath   // lease's root, e.g. /Users/edo/.lease
	DropEnv []string       // [spawn] drop_env
	Skip    []core.AbsPath // [members] skip: no member, nor its descendants
	// IDOf names the lease a key belongs to; MemberOf answers only for
	// known keys. The daemon reads it from its state, then plan.json.
	IDOf func(core.Key) (core.LeaseID, bool)
}

// Darwin is the backend. It is safe for concurrent use.
type Darwin struct {
	cfg  Config
	skip map[string]bool
	tab  *table
	w    *watcher

	mu     sync.Mutex
	stamps []member       // persisted in <root>/stamps.json
	seq    uint64         // bumped at every stamp added and every table read
	kids   map[int]*child // processes this daemon spawned, until reaped
	exited map[core.ProcHandle]core.ExitInfo
}

type child struct {
	h    core.ProcHandle
	done chan struct{}
	info core.ExitInfo
}

var _ platform.Platform = (*Darwin)(nil)

// New opens the platform over cfg.Root. It reads no process: the stamps an
// earlier daemon persisted are adopted at the first scan where their
// process still runs, so a restart loses no member, and an activation that
// asks about no process pays no scan.
func New(cfg Config) (*Darwin, error) {
	if !filepath.IsAbs(string(cfg.Root)) {
		return nil, fmt.Errorf("lease root %q is not absolute", cfg.Root)
	}
	if cfg.IDOf == nil {
		return nil, errors.New("darwin: Config.IDOf is required")
	}
	if err := os.MkdirAll(string(cfg.Root), 0o700); err != nil {
		return nil, err
	}
	d := &Darwin{cfg: cfg, skip: skipSet(cfg.Skip), tab: newTable(), kids: map[int]*child{}, exited: map[core.ProcHandle]core.ExitInfo{}}
	w, err := newWatcher(d.Same)
	if err != nil {
		return nil, err
	}
	d.w = w
	if d.stamps, err = readStamps(d.stampsPath()); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Darwin) Layout() core.Layout { return core.Layout{Root: d.cfg.Root, SocketLimit: 100} }

// Spawn starts s as the leader of a new session (setsid), so nothing that
// stops the daemon's group or session reaches it, with the step's mark in
// TMPDIR from its first instruction (I2).
func (d *Darwin) Spawn(k core.Key, step string, s platform.SpawnSpec) (core.ProcHandle, error) {
	if len(k) != 5 || step == "" || strings.Contains(step, "/") {
		return core.ProcHandle{}, fmt.Errorf("spawn: bad step %s/%s", k, step)
	}
	if err := os.MkdirAll(string(core.TmpDir(d.cfg.Root, k, step)), 0o700); err != nil {
		return core.ProcHandle{}, err
	}
	files := make([]*os.File, 3)
	for i, f := range s.Stdio {
		if f == nil {
			null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
			if err != nil {
				return core.ProcHandle{}, err
			}
			defer null.Close()
			f = null
		}
		files[i] = f
	}
	pr, err := os.StartProcess(string(s.Exe), s.Argv, &os.ProcAttr{
		Dir: string(s.Dir), Env: platform.StepEnv(s.Env, d.cfg.Root, k, step, d.cfg.DropEnv), Files: files,
		Sys: &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return core.ProcHandle{}, err
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pr.Pid) // a zombie still has its start time
	if err != nil || int(kp.Proc.P_pid) != pr.Pid {
		pr.Kill()
		pr.Wait()
		return core.ProcHandle{}, fmt.Errorf("spawn: no stamp for pid %d: %v", pr.Pid, err)
	}
	h := core.ProcHandle{Pid: pr.Pid, StartUs: startUs(kp)}
	c := &child{h: h, done: make(chan struct{})}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.kids[h.Pid] = c // before Spawn returns, so Watch finds it
	go d.reap(pr, c)
	d.seq++
	stamps := append(slices.Clone(d.stamps), member{h: h, m: mark{key: k, step: step}, seq: d.seq})
	if err := writeStamps(d.stampsPath(), stamps); err != nil {
		unix.Kill(h.Pid, unix.SIGKILL) // a spawn a restarted daemon could not adopt is no spawn
		return core.ProcHandle{}, err
	}
	d.stamps = stamps
	return h, nil
}

func (d *Darwin) reap(pr *os.Process, c *child) {
	st, err := pr.Wait()
	info := core.ExitInfo{Code: -1}
	if err == nil {
		if ws, ok := st.Sys().(syscall.WaitStatus); ok {
			switch {
			case ws.Exited():
				info.Code = ws.ExitStatus()
			case ws.Signaled():
				info.Signal = signalName(ws.Signal())
			}
		}
	}
	d.mu.Lock()
	c.info = info
	delete(d.kids, c.h.Pid)
	if len(d.exited) > 4096 {
		clear(d.exited)
	}
	d.exited[c.h] = info
	d.mu.Unlock()
	close(c.done)
}

// Members is every live process of the lease, ordered by pid.
func (d *Darwin) Members(k core.Key) ([]core.ProcHandle, error) {
	ms, err := d.of(k, "")
	if err != nil {
		return nil, err
	}
	out := make([]core.ProcHandle, len(ms))
	for i, m := range ms {
		out[i] = m.h
	}
	return out, nil
}

// of is the lease's members, or one step's when step is set.
func (d *Darwin) of(k core.Key, step string) ([]member, error) {
	return d.where(func(m mark) bool { return m.call == "" && m.key == k && (step == "" || m.step == step) })
}

// where is every member whose mark matches, ordered by pid.
func (d *Darwin) where(match func(mark) bool) ([]member, error) {
	all, err := d.scan()
	if err != nil {
		return nil, err
	}
	var out []member
	for _, m := range all {
		if match(m.m) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b member) int { return a.h.Pid - b.h.Pid })
	return out, nil
}

func (d *Darwin) MemberOf(pid int) (core.Mark, core.ProcHandle, bool) {
	all, err := d.scan()
	if err != nil {
		return nil, core.ProcHandle{}, false
	}
	m, ok := all[pid]
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	if m.m.call != "" {
		return core.CallMark{ID: m.m.call}, m.h, true
	}
	id, ok := d.cfg.IDOf(m.m.key)
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	return core.LeaseMark{ID: id, Step: m.m.step}, m.h, true
}

// scan reads the process table once, resolves membership, and remembers
// every member found until its process exits (§6).
func (d *Darwin) scan() (map[int]member, error) {
	d.mu.Lock()
	gen := d.seq
	d.mu.Unlock()
	procs, err := d.tab.read()
	if err != nil {
		return nil, err
	}
	calls := d.calls()
	d.mu.Lock()
	defer d.mu.Unlock()
	found := resolve(d.cfg.Root, d.skip, procs, d.stamps, calls)
	d.seq++
	if stamps, changed := remember(d.stamps, found, procs, gen, d.seq); changed {
		d.stamps = stamps
		if err := writeStamps(d.stampsPath(), stamps); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// calls lists the open calls by their folders, <root>/c/<call>/.
func (d *Darwin) calls() []core.CallID {
	ents, _ := os.ReadDir(filepath.Join(string(d.cfg.Root), "c"))
	var out []core.CallID
	for _, e := range ents {
		if _, ok := callHandle(core.CallID(e.Name())); ok && e.IsDir() {
			out = append(out, core.CallID(e.Name()))
		}
	}
	return out
}

// Kill signals every member of the step ("" the whole lease) by verified
// stamp, waits up to grace for them to exit, then KILLs until none is left.
// While it waits it checks the known members every 5 ms, and rescans the
// table when one exits or every 100 ms, so members born during the stop,
// such as a launcher's late children, get the same treatment.
func (d *Darwin) Kill(k core.Key, step string, sig core.Signal, grace time.Duration) error {
	_, err := d.kill(func() ([]member, error) { return d.of(k, step) }, fmt.Sprintf("%s/%s", k, step), sig, grace)
	return err
}

// KillCall stops everything carrying the call's mark, as Kill stops a step's.
func (d *Darwin) KillCall(c core.CallID, sig core.Signal, grace time.Duration) ([]core.ProcHandle, error) {
	return d.kill(func() ([]member, error) { return d.where(func(m mark) bool { return m.call == c }) }, "call "+string(c), sig, grace)
}

// kill returns the members it found at its first scan.
func (d *Darwin) kill(members func() ([]member, error), what string, sig core.Signal, grace time.Duration) ([]core.ProcHandle, error) {
	s, ok := signals[sig]
	if !ok {
		return nil, fmt.Errorf("kill: unknown signal %q", sig)
	}
	var first []core.ProcHandle
	deadline := time.Now().Add(grace)
	sent := map[core.ProcHandle]bool{}
	var killing, scanned time.Time
	var ms []member
	for {
		now := time.Now()
		gone := slices.ContainsFunc(ms, func(m member) bool { return !d.Same(m.h) })
		if ms == nil || gone || now.Sub(scanned) >= 100*time.Millisecond || !killing.IsZero() {
			var err error
			if ms, err = members(); err != nil {
				return first, err
			}
			if first == nil {
				first = []core.ProcHandle{}
				for _, m := range ms {
					first = append(first, m.h)
				}
			}
			if len(ms) == 0 {
				return first, nil
			}
			scanned = now
		}
		if killing.IsZero() && !now.Before(deadline) {
			killing = now
		}
		if !killing.IsZero() && now.Sub(killing) > 5*time.Second {
			return first, fmt.Errorf("kill: %d members of %s still live 5s after KILL", len(ms), what)
		}
		for _, m := range ms {
			switch {
			case !killing.IsZero():
				d.signal(m.h, unix.SIGKILL)
			case !sent[m.h]:
				d.signal(m.h, s)
				sent[m.h] = true
			}
		}
		time.Sleep(5 * time.Millisecond) // bounded by grace plus 5 s; no lifecycle timer
	}
}

// signal sends sig to h only if h is still the same process (I3).
func (d *Darwin) signal(h core.ProcHandle, sig syscall.Signal) {
	if now, ok := handleOf(h.Pid); ok && h.Same(now) {
		unix.Kill(h.Pid, sig)
	}
}

func (d *Darwin) Same(h core.ProcHandle) bool {
	now, ok := handleOf(h.Pid)
	return ok && h.Same(now)
}

// Watch delivers h's exit once. A child of this daemon is reaped and its
// status read; any other process is watched by kqueue NOTE_EXIT, whose
// status macOS gives only to the parent, so its Code is -1.
func (d *Darwin) Watch(h core.ProcHandle) <-chan core.ExitInfo {
	out := make(chan core.ExitInfo, 1)
	d.mu.Lock()
	if c, ok := d.kids[h.Pid]; ok && c.h.Same(h) {
		d.mu.Unlock()
		go func() { <-c.done; out <- c.info }()
		return out
	}
	if info, ok := d.exited[h]; ok {
		d.mu.Unlock()
		out <- info
		return out
	}
	d.mu.Unlock()
	d.w.watch(h, out)
	return out
}

// ListenerOf reads only the given processes' own sockets (P1: 0.12 ms p50
// over 31 members), and answers only a process still the same.
func (d *Darwin) ListenerOf(port uint16, among []core.ProcHandle) (int, bool) {
	for _, h := range among {
		if listens(h.Pid, port) && d.Same(h) {
			return h.Pid, true
		}
	}
	return 0, false
}

// Clone copies a folder by clonefile(2), copy-on-write on APFS, which keeps
// modes and links. A source that is a link, and a volume that cannot clone,
// are refused: lease's root and its templates live on the Mac's APFS volume.
func (d *Darwin) Clone(src, dst core.AbsPath) (core.CloneMode, error) {
	if st, err := os.Lstat(string(src)); err != nil || !st.IsDir() {
		return "", fmt.Errorf("clone: %s is not a folder (a link is refused: the clone would share its target)", src)
	}
	if err := unix.Clonefile(string(src), string(dst), unix.CLONE_NOFOLLOW); err != nil {
		return "", fmt.Errorf("clonefile %s: %w", src, err)
	}
	return platform.CloneCow, nil
}

func (d *Darwin) Load() core.LoadStamp {
	var ls core.LoadStamp
	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil && len(raw) >= 24 {
		// struct loadavg { fixpt_t ldavg[3]; long fscale; }
		l1 := uint64(binary.LittleEndian.Uint32(raw[0:4]))
		scale := binary.LittleEndian.Uint64(raw[16:24])
		if scale > 0 {
			ls.Load1Milli = int(l1 * 1000 / scale)
		}
	}
	if n, err := unix.SysctlUint32("hw.logicalcpu"); err == nil {
		ls.Cores = int(n)
	}
	return ls
}

var signals = map[core.Signal]syscall.Signal{
	"TERM": unix.SIGTERM, "INT": unix.SIGINT, "KILL": unix.SIGKILL, "HUP": unix.SIGHUP,
	"QUIT": unix.SIGQUIT, "USR1": unix.SIGUSR1, "USR2": unix.SIGUSR2,
}

func signalName(s syscall.Signal) core.Signal {
	for n, v := range signals {
		if v == s {
			return n
		}
	}
	return core.Signal(fmt.Sprint(int(s)))
}

// ---------- stamps on disk ----------

func (d *Darwin) stampsPath() string { return filepath.Join(string(d.cfg.Root), "stamps.json") }

type stampRec struct {
	Pid   int         `json:"pid"`
	Start int64       `json:"start"`
	Key   core.Key    `json:"key,omitempty"`
	Step  string      `json:"step,omitempty"`
	Call  core.CallID `json:"call,omitempty"`
}

// writeStamps replaces the file by rename, without fsync: a machine crash
// that loses it also ends every process it names.
func writeStamps(path string, stamps []member) error {
	recs := make([]stampRec, len(stamps))
	for i, s := range stamps {
		recs[i] = stampRec{Pid: s.h.Pid, Start: s.h.StartUs, Key: s.m.key, Step: s.m.step, Call: s.m.call}
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readStamps(path string) ([]member, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []stampRec
	if err := json.Unmarshal(b, &recs); err != nil {
		return nil, nil // a torn file names nothing; TMPDIR and the closure still hold
	}
	out := make([]member, len(recs))
	for i, r := range recs {
		out[i] = member{h: core.ProcHandle{Pid: r.Pid, StartUs: r.Start}, m: mark{key: r.Key, step: r.Step, call: r.Call}}
	}
	return out, nil
}
