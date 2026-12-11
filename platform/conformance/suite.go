// Package conformance is the platform suite both backends pass (L3, L4):
// marks, membership, verified kill, exit watch, pid reuse, ListenerOf
// against the OS's own tool, and Clone. A backend's test calls Main first in
// its TestMain, then Run.
package conformance

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/internal/check"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

// Harness is what a backend gives the suite.
type Harness struct {
	// New builds the backend over root, with IDOf set to ID, DropEnv to
	// ["LEASE_TEST_DROP"] and Skip to skip.
	New func(t *testing.T, root core.AbsPath, skip []core.AbsPath) platform.Platform
	// Helper is an executable whose start calls Main: the test binary.
	Helper string
	// Listeners is the OS's own answer: the pids with a TCP socket
	// listening on port (ss on Linux, lsof on macOS).
	Listeners func(port uint16) ([]int, error)
	// Handle is a live process's handle, as a call's CLI records its
	// command's group leader.
	Handle func(pid int) (core.ProcHandle, bool)
	// Hidden is the argv of a lasting process of this user whose
	// environment the OS hides from this user (an Apple binary on macOS,
	// a non-dumpable process on Linux).
	Hidden []string
}

// ID is the lease id the suite expects IDOf to give a key.
func ID(k core.Key) core.LeaseID { return core.LeaseID("t-" + string(k)) }

// Run runs the suite.
func Run(t *testing.T, h Harness) {
	s := &suite{h: h}
	for _, c := range []struct {
		name string
		f    func(*testing.T)
	}{
		{"Marks", s.marks},
		{"BadStep", s.badStep},
		{"Membership", s.membership},
		{"HiddenEnv", s.hiddenEnv},
		{"VerifiedKill", s.verifiedKill},
		{"LateBorn", s.lateBorn},
		{"KillCall", s.killCall},
		{"ExitWatch", s.exitWatch},
		{"PidReuse", s.pidReuse},
		{"ListenerOf", s.listenerOf},
		{"Clone", s.clone},
		{"LayoutAndLoad", s.layoutAndLoad},
		{"CPU", s.cpu},
		{"CallUse", s.callUse},
		{"MovedTmp", s.movedTmp},
	} {
		t.Run(c.name, c.f)
	}
}

type suite struct{ h Harness }

func (s *suite) setup(t *testing.T, skip ...core.AbsPath) (platform.Platform, core.AbsPath, core.Key) {
	root := core.AbsPath(t.TempDir())
	p := s.h.New(t, root, skip)
	k := core.NewKey(rand.IntN, nil)
	t.Cleanup(func() {
		if err := p.Kill(k, "", "KILL", 0); err != nil {
			t.Errorf("cleanup kill: %v", err)
		}
	})
	return p, root, k
}

func (s *suite) spawn(t *testing.T, p platform.Platform, k core.Key, step string, env []string, args ...string) core.ProcHandle {
	t.Helper()
	h, err := p.Spawn(k, step, platform.SpawnSpec{
		Exe: core.AbsPath(s.h.Helper), Argv: append([]string{"helper", "conformance-helper"}, args...),
		Env: append([]string{"PATH=/usr/bin:/bin"}, env...), Dir: "/",
	})
	if err != nil {
		t.Fatalf("spawn %v: %v", args, err)
	}
	return h
}

// outside starts a helper the platform did not spawn, with env as its whole
// environment, and stops it at the end.
func (s *suite) outside(t *testing.T, exe string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(exe, append([]string{"conformance-helper"}, args...)...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	s, err := check.WaitFile(path, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func waitPid(t *testing.T, path string) int {
	pid, err := strconv.Atoi(waitFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func pids(hs []core.ProcHandle) []int {
	out := make([]int, len(hs))
	for i, h := range hs {
		out[i] = h.Pid
	}
	return out
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// marks: TMPDIR is the step's mark, the drop list is gone, the rest passes; MemberOf names the lease and step.
func (s *suite) marks(t *testing.T) {
	p, root, k := s.setup(t)
	out := filepath.Join(t.TempDir(), "env")
	h := s.spawn(t, p, k, "web", []string{"KEEP=1", "TMPDIR=/tmp/wrong", "LEASE_TEST_DROP=x"}, "env", out)
	env := strings.Split(waitFile(t, out), "\x00")
	if want := "TMPDIR=" + string(core.TmpDir(root, k, "web")); !slices.Contains(env, want) {
		t.Errorf("env %q lacks %s", env, want)
	}
	for _, bad := range []string{"TMPDIR=/tmp/wrong", "LEASE_TEST_DROP=x"} {
		if slices.Contains(env, bad) {
			t.Errorf("env carries %s", bad)
		}
	}
	if !slices.Contains(env, "KEEP=1") {
		t.Errorf("env %q lost KEEP=1", env)
	}
	if fi, err := os.Stat(string(core.TmpDir(root, k, "web"))); err != nil || !fi.IsDir() {
		t.Errorf("the step's TMPDIR is no folder: %v", err) // a runtime's temporary files would fail
	}
	m, got, ok := p.MemberOf(h.Pid)
	if !ok || m != (core.LeaseMark{ID: ID(k), Step: "web"}) || !h.Same(got) {
		t.Errorf("MemberOf(%d) = %v %v %v, want %s/web", h.Pid, m, got, ok, ID(k))
	}
	if !p.Same(h) {
		t.Errorf("Same(%v) false for a live spawn", h)
	}
}

// badStep: a step name a mark cannot carry back starts nothing; a "/"
// would make its TMPDIR name another step.
func (s *suite) badStep(t *testing.T) {
	p, root, k := s.setup(t)
	for _, step := range []string{"", ".", "..", "a/b", "../x"} {
		h, err := p.Spawn(k, step, platform.SpawnSpec{
			Exe: core.AbsPath(s.h.Helper), Argv: []string{"helper", "conformance-helper", "sleep"},
			Env: []string{"PATH=/usr/bin:/bin"}, Dir: "/",
		})
		if err == nil {
			t.Errorf("Spawn of step %q started pid %d, want a refusal", step, h.Pid)
		}
	}
	if _, err := p.Spawn("NOKEY", "web", platform.SpawnSpec{Exe: core.AbsPath(s.h.Helper), Dir: "/"}); err == nil {
		t.Error("Spawn under a key that is no lease key started")
	}
	if ms, _ := p.Members(k); len(ms) != 0 {
		t.Errorf("Members after refused spawns = %v", ms)
	}
	if _, err := os.Stat(filepath.Join(string(core.TmpDir(root, k, "a")), "b")); err == nil {
		t.Error("a refused step's TMPDIR was made")
	}
}

// membership: a launcher's escaped daemon stays in its step; a process
// carrying a step's TMPDIR from outside is a member; a call's TMPDIR names
// the call; a foreign process, a skipped executable and its descendants are
// not members.
func (s *suite) membership(t *testing.T) {
	dir := t.TempDir()
	skipExe := s.skipCopy(t)
	p, root, k := s.setup(t, core.AbsPath(skipExe))

	launcher := s.spawn(t, p, k, "up", nil, "escape", filepath.Join(dir, "daemon"))
	daemon := waitPid(t, filepath.Join(dir, "daemon"))
	for deadline := time.Now().Add(5 * time.Second); p.Same(launcher) && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if p.Same(launcher) {
		t.Fatal("launcher did not exit")
	}
	s.spawn(t, p, k, "web", nil, "sleep")

	tmp := "TMPDIR=" + string(core.TmpDir(root, k, "carrier"))
	carrier := s.outside(t, s.h.Helper, []string{tmp}, "sleep")
	call := core.CallID("4242@99")
	caller := s.outside(t, s.h.Helper, []string{"TMPDIR=" + string(core.CallTmpDir(root, call))}, "sleep")
	foreign := s.outside(t, s.h.Helper, []string{"TMPDIR=/tmp"}, "sleep")
	skipped := s.outside(t, skipExe, []string{tmp}, "spawn", s.h.Helper, filepath.Join(dir, "skipchild"))
	skipChild := waitPid(t, filepath.Join(dir, "skipchild"))
	memberHandle(t, p, carrier.Process.Pid)
	memberHandle(t, p, caller.Process.Pid)

	ms, err := p.Members(k)
	if err != nil {
		t.Fatal(err)
	}
	got := pids(platform.Handles(ms))
	for _, m := range ms {
		if want, ok := map[int]string{daemon: "up", carrier.Process.Pid: "carrier"}[m.H.Pid]; ok && m.Tag != (platform.StepTag{Key: k, Step: want}) {
			t.Errorf("Members gives pid %d as %+v, want step %s of %s", m.H.Pid, m.Tag, want, k)
		}
	}
	for _, want := range []int{daemon, carrier.Process.Pid} {
		if !slices.Contains(got, want) {
			t.Errorf("Members %v lacks %d", got, want)
		}
	}
	for _, not := range []int{foreign.Process.Pid, caller.Process.Pid, skipped.Process.Pid, skipChild} {
		if slices.Contains(got, not) {
			t.Errorf("Members %v includes %d", got, not)
		}
	}
	if len(got) != 3 {
		t.Errorf("Members = %v, want the daemon, web and the carrier", got)
	}
	expect := map[int]core.Mark{
		daemon:              core.LeaseMark{ID: ID(k), Step: "up"},
		carrier.Process.Pid: core.LeaseMark{ID: ID(k), Step: "carrier"},
		caller.Process.Pid:  core.CallMark{ID: call},
	}
	for pid, want := range expect {
		if m, _, ok := p.MemberOf(pid); !ok || m != want {
			t.Errorf("MemberOf(%d) = %v %v, want %v", pid, m, ok, want)
		}
	}
	for _, pid := range []int{foreign.Process.Pid, skipped.Process.Pid, skipChild} {
		if m, _, ok := p.MemberOf(pid); ok {
			t.Errorf("MemberOf(%d) = %v, want no member", pid, m)
		}
	}
	left, err := platform.Leftovers(p, world.Leftovers{Leases: map[core.Key][]string{k: nil}})
	if err != nil {
		t.Fatal(err)
	}
	steps := left.Leases[k]
	slices.Sort(steps)
	if !slices.Equal(steps, []string{"carrier", "up", "web"}) {
		t.Errorf("Leftovers steps = %v, want carrier up web", steps)
	}
}

// hiddenEnv: a process whose environment the OS hides, started without a
// TMPDIR by a member, is a member by the closure (rule 4), which nothing
// else could make it: no mark of its own can be read. It stays one once
// its parent is gone, and the lease's kill takes it.
func (s *suite) hiddenEnv(t *testing.T) {
	p, root, k := s.setup(t)
	dir := t.TempDir()
	tmp := "TMPDIR=" + string(core.TmpDir(root, k, "carrier"))
	carrier := s.outside(t, s.h.Helper, []string{tmp}, append([]string{"spawn-argv", filepath.Join(dir, "child")}, s.h.Hidden...)...)
	child := waitPid(t, filepath.Join(dir, "child"))
	t.Cleanup(func() { syscall.Kill(child, syscall.SIGKILL) })
	h := memberHandle(t, p, child)
	if m, _, ok := p.MemberOf(child); !ok || m != (core.LeaseMark{ID: ID(k), Step: "carrier"}) {
		t.Fatalf("MemberOf(%d) = %v %v, want the carrier's step by the closure", child, m, ok)
	}
	carrier.Process.Kill()
	carrier.Wait()
	if m, _, ok := p.MemberOf(child); !ok || m != (core.LeaseMark{ID: ID(k), Step: "carrier"}) {
		t.Errorf("MemberOf(%d) once its parent is gone = %v %v, want it remembered", child, m, ok)
	}
	if err := p.Kill(k, "", "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	if p.Same(h) {
		t.Error("the hidden member outlived the lease's kill")
	}
}

// skipCopy is a copy of the helper at a path the suite lists in [members]
// skip.
func (s *suite) skipCopy(t *testing.T) string {
	exe := filepath.Join(t.TempDir(), "skipped")
	b, err := os.ReadFile(s.h.Helper)
	if err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(exe, b, 0o755))
	return exe
}

// reaped: the test's own child has exited.
func reaped(cmd *exec.Cmd) bool {
	var ws syscall.WaitStatus
	pid, _ := syscall.Wait4(cmd.Process.Pid, &ws, syscall.WNOHANG, nil)
	return pid == cmd.Process.Pid
}

// verifiedKill: a step's kill takes its members, a TERM-ignoring one after
// the grace, and leaves the other step, a foreign process and a skipped
// daemon a member started; the step starts again at once; the whole lease's
// kill leaves no member.
func (s *suite) verifiedKill(t *testing.T) {
	skipExe := s.skipCopy(t)
	p, _, k := s.setup(t, core.AbsPath(skipExe))
	dir := t.TempDir()
	a1 := s.spawn(t, p, k, "a", nil, "sleep")
	a2 := s.spawn(t, p, k, "a", nil, "ignore-term", filepath.Join(dir, "ready"))
	waitFile(t, filepath.Join(dir, "ready"))
	s.spawn(t, p, k, "a", nil, "escape", filepath.Join(dir, "daemon"))
	daemon := waitPid(t, filepath.Join(dir, "daemon"))
	s.spawn(t, p, k, "a", nil, "spawn", skipExe, filepath.Join(dir, "skipped"))
	skipped := waitPid(t, filepath.Join(dir, "skipped"))
	t.Cleanup(func() { syscall.Kill(skipped, syscall.SIGKILL) })
	b1 := s.spawn(t, p, k, "b", nil, "sleep")
	foreign := s.outside(t, s.h.Helper, []string{"TMPDIR=/tmp/foreign"}, "sleep")

	_, dh, ok := p.MemberOf(daemon)
	if !ok {
		t.Fatalf("escaped daemon %d is no member", daemon)
	}
	grace := 300 * time.Millisecond
	start := time.Now()
	if err := p.Kill(k, "a", "TERM", grace); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	again := s.spawn(t, p, k, "a", nil, "sleep")
	if m, _, ok := p.MemberOf(again.Pid); !ok || m != (core.LeaseMark{ID: ID(k), Step: "a"}) {
		t.Errorf("step a started again: MemberOf = %v %v", m, ok)
	}
	for _, h := range []core.ProcHandle{a1, a2, dh} {
		if p.Same(h) {
			t.Errorf("pid %d of step a alive after its kill", h.Pid)
		}
	}
	if took < grace {
		t.Errorf("kill took %v, under the %v grace a TERM-ignoring member gets", took, grace)
	}
	if !p.Same(b1) {
		t.Error("step b's member died with step a")
	}
	time.Sleep(50 * time.Millisecond) // a killed orphan is reaped by now
	if reaped(foreign) {
		t.Error("a foreign process died")
	}
	if !alive(skipped) {
		t.Error("a skipped daemon a member started died with the step")
	}
	if err := p.Kill(k, "", "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	if p.Same(b1) {
		t.Error("step b's member alive after the lease's kill")
	}
	if ms, _ := p.Members(k); len(ms) != 0 {
		t.Errorf("Members after the lease's kill = %v", ms)
	}
}

// lateBorn: a member born during a stop's grace gets the stop signal, not
// only the KILL at the grace's end. The first member starts a child when
// TERM reaches it and records how that child ended; it ignores TERM
// itself, so it is still there to record it until its KILL.
func (s *suite) lateBorn(t *testing.T) {
	p, _, k := s.setup(t)
	dir := t.TempDir()
	s.spawn(t, p, k, "late", nil, "term-spawns", filepath.Join(dir, "ready"), filepath.Join(dir, "child"))
	waitFile(t, filepath.Join(dir, "ready"))
	if err := p.Kill(k, "late", "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "child"))
	if got := strings.TrimSpace(string(b)); err != nil || got != "TERM" {
		t.Errorf("the member born during the grace ended %q (%v), want by TERM", got, err)
	}
	if ms, _ := p.Members(k); len(ms) != 0 {
		t.Errorf("Members after the stop = %v", ms)
	}
}

// killCall: KillCall takes every process carrying the call's mark, a
// TERM-ignoring one after the grace and a child it started included, and
// every process of a recorded group, which carries no mark; it leaves
// another call's, a lease's member, a foreign process, and a group whose
// recorded leader is not the process at its pid (I3).
func (s *suite) killCall(t *testing.T) {
	p, root, k := s.setup(t)
	dir := t.TempDir()
	call, other := core.CallID("4242@99"), core.CallID("4343@99")
	must(t, os.MkdirAll(string(core.CallTmpDir(root, call)), 0o700))
	env := []string{"TMPDIR=" + string(core.CallTmpDir(root, call))}
	cmd := s.outside(t, s.h.Helper, env, "spawn", s.h.Helper, filepath.Join(dir, "child"))
	child := waitPid(t, filepath.Join(dir, "child"))
	stubborn := s.outside(t, s.h.Helper, env, "ignore-term", filepath.Join(dir, "ready"))
	waitFile(t, filepath.Join(dir, "ready"))
	otherCmd := s.outside(t, s.h.Helper, []string{"TMPDIR=" + string(core.CallTmpDir(root, other))}, "sleep")
	foreign := s.outside(t, s.h.Helper, []string{"TMPDIR=/tmp"}, "sleep")
	member := s.spawn(t, p, k, "web", nil, "sleep")
	grp := s.outside(t, s.h.Helper, []string{"TMPDIR=/tmp/group"}, "spawn", s.h.Helper, filepath.Join(dir, "grpchild"))
	grpChild := waitPid(t, filepath.Join(dir, "grpchild"))
	stale := s.outside(t, s.h.Helper, []string{"TMPDIR=/tmp/stale"}, "sleep")
	groups := []core.ProcHandle{s.handle(t, grp.Process.Pid), s.handle(t, stale.Process.Pid)}
	groups[1].StartUs++ // the process at the recorded leader's pid is another one now
	for _, pid := range []int{cmd.Process.Pid, child, stubborn.Process.Pid} {
		if m, _, ok := p.MemberOf(pid); !ok || m != (core.Mark(core.CallMark{ID: call})) {
			t.Fatalf("MemberOf(%d) = %v %v, want the call", pid, m, ok)
		}
	}
	grace := 300 * time.Millisecond
	start := time.Now()
	found, err := p.KillCall(call, platform.Groups{Leaders: groups}, "TERM", grace)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{cmd.Process.Pid, child, stubborn.Process.Pid, grp.Process.Pid, grpChild}
	slices.Sort(want)
	if got := pids(platform.Handles(found)); !slices.Equal(got, want) {
		t.Errorf("KillCall found %v, want the command, its child, the stubborn one and the group's two, %v", got, want)
	}
	for _, m := range found {
		if m.Name == "" {
			t.Errorf("KillCall found pid %d with no name", m.H.Pid)
		}
	}
	if took := time.Since(start); took < grace {
		t.Errorf("KillCall took %v, under the %v grace a TERM-ignoring member gets", took, grace)
	}
	time.Sleep(50 * time.Millisecond)
	for _, c := range []*exec.Cmd{cmd, stubborn, grp} {
		if !reaped(c) {
			t.Errorf("pid %d of the call alive after KillCall", c.Process.Pid)
		}
	}
	for _, pid := range []int{child, grpChild} {
		if alive(pid) {
			t.Errorf("the call's child %d alive after KillCall", pid)
		}
	}
	if reaped(otherCmd) || reaped(foreign) {
		t.Error("another call's process or a foreign one died")
	}
	if reaped(stale) {
		t.Error("violates I3: a group whose recorded leader is not the process at its pid was killed")
	}
	if !p.Same(member) {
		t.Error("a lease's member died with the call")
	}
	if again, err := p.KillCall(call, platform.Groups{Leaders: groups}, "TERM", grace); err != nil || len(again) != 0 {
		t.Errorf("a second KillCall: %v %v", again, err)
	}
}

// exitWatch: a spawned process reports its code, also to a watch that comes
// after its exit, and its killing signal; a process the platform did not
// spawn reports its exit; a dead handle reports at once. Each channel
// carries one exit and stays open: a second receive gets nothing.
func (s *suite) exitWatch(t *testing.T) {
	p, _, k := s.setup(t)
	h := s.spawn(t, p, k, "job", nil, "exit", "3")
	time.Sleep(200 * time.Millisecond) // the executor may watch only after it journals
	ch := p.Watch(h)
	if e := recv(t, ch); e.Code != 3 || e.Signal != "" {
		t.Errorf("exit 3 watched as %+v", e)
	}
	once(t, ch)
	h = s.spawn(t, p, k, "web", nil, "sleep")
	ch = p.Watch(h)
	if err := p.Kill(k, "web", "KILL", 0); err != nil {
		t.Fatal(err)
	}
	if e := recv(t, ch); e.Signal != "KILL" || e.Code != 128+9 { // the shell's rule, which agents read in "exited N"
		t.Errorf("SIGKILL watched as %+v, want KILL and code 137", e)
	}
	once(t, ch)
	root := p.Layout().Root
	other := s.outside(t, s.h.Helper, []string{"TMPDIR=" + string(core.TmpDir(root, k, "carrier"))}, "sleep")
	oh := memberHandle(t, p, other.Process.Pid)
	ch = p.Watch(oh)
	other.Process.Kill()
	recv(t, ch)
	once(t, ch)
	ch = p.Watch(h) // dead: at once
	recv(t, ch)
	once(t, ch)
}

// once: a watch's channel gave its one exit and gives nothing more; a
// closed channel would give a zero ExitInfo, which reads as exit 0.
func once(t *testing.T, ch <-chan core.ExitInfo) {
	t.Helper()
	select {
	case e, open := <-ch:
		t.Errorf("a second receive from a watch got %+v (open %v), want nothing", e, open)
	case <-time.After(50 * time.Millisecond):
	}
}

func (s *suite) handle(t *testing.T, pid int) core.ProcHandle {
	t.Helper()
	h, ok := s.h.Handle(pid)
	if !ok {
		t.Fatalf("no handle of pid %d", pid)
	}
	return h
}

// memberHandle waits for pid to be a member: a process just started still
// carries its parent's environment until it execs.
func memberHandle(t *testing.T, p platform.Platform, pid int) core.ProcHandle {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if _, h, ok := p.MemberOf(pid); ok {
			return h
		}
	}
	t.Fatalf("pid %d never became a member", pid)
	return core.ProcHandle{}
}

func recv(t *testing.T, ch <-chan core.ExitInfo) core.ExitInfo {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("no exit within 10s")
		return core.ExitInfo{}
	}
}

// pidReuse: a handle whose start time differs is another process.
func (s *suite) pidReuse(t *testing.T) {
	p, _, k := s.setup(t)
	h := s.spawn(t, p, k, "web", nil, "sleep")
	reused := h
	reused.StartUs++
	if p.Same(reused) {
		t.Error("Same true for a handle with another start time")
	}
	select {
	case <-p.Watch(reused):
	case <-time.After(5 * time.Second):
		t.Error("Watch of a reused pid's old handle did not report at once")
	}
	if !p.Same(h) {
		t.Error("the live process is not Same")
	}
	if err := p.Kill(k, "web", "KILL", 0); err != nil {
		t.Fatal(err)
	}
	if p.Same(h) {
		t.Error("Same true after the process died")
	}
}

// listenerOf: for every port, ListenerOf over the lease's members agrees
// with the OS's own tool; a foreign listener and a free port are not found.
func (s *suite) listenerOf(t *testing.T) {
	p, _, k := s.setup(t)
	dir := t.TempDir()
	ports := map[uint16]int{}
	for i := range 5 {
		f := filepath.Join(dir, fmt.Sprint("port", i))
		h := s.spawn(t, p, k, "web", nil, "listen", f)
		port, _ := strconv.Atoi(waitFile(t, f))
		ports[uint16(port)] = h.Pid
		s.spawn(t, p, k, "web", nil, "sleep")
	}
	fl := s.outside(t, s.h.Helper, nil, "listen", filepath.Join(dir, "foreign"))
	foreign, _ := strconv.Atoi(waitFile(t, filepath.Join(dir, "foreign")))
	ms, err := p.Members(k)
	if err != nil {
		t.Fatal(err)
	}
	members := platform.Handles(ms)
	mismatches := 0
	for port, want := range ports {
		got, ok := p.ListenerOf(port, members)
		seen, err := s.h.Listeners(port)
		if err != nil {
			t.Fatal(err)
		}
		if !ok || got != want || !slices.Contains(seen, got) {
			mismatches++
			t.Errorf("port %d: ListenerOf %d %v, spawned %d, OS says %v", port, got, ok, want, seen)
		}
	}
	if pid, ok := p.ListenerOf(uint16(foreign), members); ok {
		mismatches++
		t.Errorf("foreign port %d found on member %d", foreign, pid)
	}
	if seen, _ := s.h.Listeners(uint16(foreign)); len(seen) == 0 {
		t.Errorf("the OS sees no listener on the foreign port %d", foreign)
	}
	free := freePort(t)
	if pid, ok := p.ListenerOf(free, members); ok {
		mismatches++
		t.Errorf("free port %d found on %d", free, pid)
	}
	// `lease why <port>` of a port no lease claims: over every process
	procs, err := p.Procs()
	if err != nil {
		t.Fatal(err)
	}
	if pid, ok := p.ListenerOf(uint16(foreign), procHandles(procs)); !ok || pid != fl.Process.Pid {
		mismatches++
		t.Errorf("the foreign port %d over every process: %d %v, want %d", foreign, pid, ok, fl.Process.Pid)
	}
	if i := slices.IndexFunc(procs, func(x platform.Proc) bool { return x.H.Pid == fl.Process.Pid }); i < 0 || procs[i].Name != filepath.Base(s.h.Helper) {
		t.Errorf("Procs names pid %d %+v, want %s", fl.Process.Pid, procs[max(i, 0)], filepath.Base(s.h.Helper))
	}
	t.Logf("ListenerOf: %d ports, %d mismatches against the OS", len(ports)+2, mismatches)
}

func procHandles(ps []platform.Proc) []core.ProcHandle {
	out := make([]core.ProcHandle, len(ps))
	for i, x := range ps {
		out[i] = x.H
	}
	return out
}

func freePort(t *testing.T) uint16 {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

// clone: a tree's files, modes, folders and links arrive, read-only folders
// included; an existing destination and a source that is a link are refused.
func (s *suite) clone(t *testing.T) {
	p, _, _ := s.setup(t)
	src := filepath.Join(t.TempDir(), "src")
	must(t, os.MkdirAll(filepath.Join(src, "base", "1"), 0o700))
	must(t, os.WriteFile(filepath.Join(src, "PG_VERSION"), []byte("17\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(src, "base", "1", "data"), bytes.Repeat([]byte("x"), 1<<20), 0o600))
	must(t, os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	must(t, os.Symlink("PG_VERSION", filepath.Join(src, "link")))
	dst := filepath.Join(t.TempDir(), "dst")
	mode, err := p.Clone(core.AbsPath(src), core.AbsPath(dst))
	if err != nil {
		t.Fatal(err)
	}
	if mode != platform.CloneCow && mode != platform.CloneCopy {
		t.Errorf("mode %q", mode)
	}
	t.Logf("clone mode on this filesystem: %s", mode)
	for _, f := range []struct {
		rel  string
		perm os.FileMode
	}{{".", 0o700}, {"PG_VERSION", 0o600}, {"base/1/data", 0o600}, {"run.sh", 0o755}} {
		a, _ := os.ReadFile(filepath.Join(src, f.rel))
		b, _ := os.ReadFile(filepath.Join(dst, f.rel))
		if !bytes.Equal(a, b) {
			t.Errorf("%s differs", f.rel)
		}
		if st, err := os.Stat(filepath.Join(dst, f.rel)); err != nil || st.Mode().Perm() != f.perm {
			t.Errorf("%s mode %v, want %v", f.rel, st.Mode().Perm(), f.perm)
		}
	}
	if l, err := os.Readlink(filepath.Join(dst, "link")); err != nil || l != "PG_VERSION" {
		t.Errorf("link = %q %v", l, err)
	}
	if _, err := p.Clone(core.AbsPath(src), core.AbsPath(dst)); err == nil {
		t.Error("clone over an existing folder succeeded")
	}
	ro := filepath.Join(t.TempDir(), "ro")
	must(t, os.MkdirAll(filepath.Join(ro, "sub"), 0o700))
	must(t, os.WriteFile(filepath.Join(ro, "sub", "f"), []byte("x"), 0o400))
	must(t, os.Chmod(filepath.Join(ro, "sub"), 0o500))
	t.Cleanup(func() { os.Chmod(filepath.Join(ro, "sub"), 0o700) })
	roDst := filepath.Join(t.TempDir(), "ro")
	if _, err := p.Clone(core.AbsPath(ro), core.AbsPath(roDst)); err != nil {
		t.Errorf("clone of a tree with a read-only folder: %v", err)
	}
	os.Chmod(filepath.Join(roDst, "sub"), 0o700)
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(src, link))
	if _, err := p.Clone(core.AbsPath(link), core.AbsPath(filepath.Join(t.TempDir(), "via-link"))); err == nil {
		t.Error("clone of a link to a folder succeeded: the clone would write into the source")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (s *suite) layoutAndLoad(t *testing.T) {
	p, root, _ := s.setup(t)
	if l := p.Layout(); l.Root != root || l.SocketLimit != 100 {
		t.Errorf("Layout = %+v", l)
	}
	if l := p.Load(); l.Cores < 1 || l.Load1Milli < 0 {
		t.Errorf("Load = %+v", l)
	}
}

// cpu: two readings of the machine's CPU, a busy loop between them, move
// forward, the busy share by at least what the loop used.
func (s *suite) cpu(t *testing.T) {
	p, _, _ := s.setup(t)
	a, err := p.CPU()
	if err != nil {
		t.Fatal(err)
	}
	burn(200 * time.Millisecond)
	b, err := p.CPU()
	if err != nil {
		t.Fatal(err)
	}
	if a.Cores != p.Load().Cores || a.Cores < 1 {
		t.Errorf("CPU gives %d cores, Load %d", a.Cores, p.Load().Cores)
	}
	if b.Busy <= a.Busy || b.Idle < a.Idle {
		t.Errorf("CPU went from %+v to %+v", a, b)
	}
}

// callUse: a call's CPU time is what its marked processes used, with what
// the children they reaped used, and nothing of another call's; its memory
// is what its live processes hold.
func (s *suite) callUse(t *testing.T) {
	p, root, _ := s.setup(t)
	dir := t.TempDir()
	call, other := core.CallID("4242@99"), core.CallID("4343@99")
	env := []string{"TMPDIR=" + string(core.CallTmpDir(root, call))}
	s.outside(t, s.h.Helper, env, "burn", "300ms", filepath.Join(dir, "a"))
	s.outside(t, s.h.Helper, env, "reap-burn", "300ms", filepath.Join(dir, "b"))
	s.outside(t, s.h.Helper, []string{"TMPDIR=" + string(core.CallTmpDir(root, other))}, "sleep")
	waitFile(t, filepath.Join(dir, "a"))
	waitFile(t, filepath.Join(dir, "b"))
	got, err := p.CallUse([]core.CallID{call, other})
	if err != nil {
		t.Fatal(err)
	}
	if got[call].CPU < 550*time.Millisecond || got[call].CPU > 5*time.Second {
		t.Errorf("CallUse gives the call %v, want its 300 ms burn and its reaped child's 300 ms", got[call].CPU)
	}
	if u, ok := got[other]; !ok || u.CPU > 200*time.Millisecond {
		t.Errorf("CallUse gives the other call %v %v, want an idle process's", u.CPU, ok)
	}
	if u := got[other]; u.Mem < 64<<10 || u.Mem > 1<<30 {
		t.Errorf("CallUse gives the other call's live process %d bytes, want a sleeping helper's memory", u.Mem)
	}
	procs, err := p.ProcCPU([]core.CallID{call}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sum time.Duration
	for _, d := range procs {
		sum += d
	}
	if sum < 550*time.Millisecond || sum > 5*time.Second {
		t.Errorf("ProcCPU gives the call's processes %v, want them to add up to its 300 ms burn and its reaped child's 300 ms", procs)
	}
	if others, err := p.ProcCPU(nil, nil); err != nil || len(others) != 0 {
		t.Errorf("ProcCPU of no call and no lease gives %v %v, want none", others, err)
	}
}

// movedTmp: what a call's command starts is the call's though it moves
// its TMPDIR out of the call's folder and leads its own session, as a
// renderer does for its browser and encoder: it is a member, CallUse
// counts its burn, and KillCall stops it.
func (s *suite) movedTmp(t *testing.T) {
	p, root, _ := s.setup(t)
	dir := t.TempDir()
	call := core.CallID("4242@99")
	must(t, os.MkdirAll(string(core.CallTmpDir(root, call)), 0o700))
	cmd := s.outside(t, s.h.Helper, []string{"TMPDIR=" + string(core.CallTmpDir(root, call))},
		"spawn-moved", filepath.Join(dir, "child"), s.h.Helper, "conformance-helper", "burn", "300ms", filepath.Join(dir, "burnt"))
	child := waitPid(t, filepath.Join(dir, "child"))
	t.Cleanup(func() { syscall.Kill(child, syscall.SIGKILL) })
	waitFile(t, filepath.Join(dir, "burnt"))
	if m, _, ok := p.MemberOf(child); !ok || m != (core.Mark(core.CallMark{ID: call})) {
		t.Errorf("MemberOf(%d) = %v %v, want the call", child, m, ok)
	}
	got, err := p.CallUse([]core.CallID{call})
	if err != nil {
		t.Fatal(err)
	}
	if got[call].CPU < 250*time.Millisecond {
		t.Errorf("CallUse gives the call %v, want its child's 300 ms burn", got[call].CPU)
	}
	if _, err := p.KillCall(call, platform.Groups{}, "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if !reaped(cmd) || alive(child) {
		t.Errorf("the call's command or its child %d alive after KillCall", child)
	}
}

// burn keeps one core busy for d of this process's CPU time.
func burn(d time.Duration) {
	var ru syscall.Rusage
	used := func() time.Duration {
		syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
		return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	for end := used() + d; used() < end; {
		for i := 0; i < 1_000_000; i++ {
		}
	}
}

// Main runs a helper role when the binary was started as one, and returns
// otherwise. Call it first in TestMain.
func Main() {
	if len(os.Args) < 3 || os.Args[1] != "conformance-helper" {
		return
	}
	arg := func(i int) string { return os.Args[3+i] }
	write := func(path, s string) { os.WriteFile(path, []byte(s+"\n"), 0o600) }
	switch os.Args[2] {
	case "sleep":
	case "exit":
		code, _ := strconv.Atoi(arg(0))
		os.Exit(code)
	case "env":
		write(arg(0), strings.Join(os.Environ(), "\x00"))
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		write(arg(0), "ready")
	case "listen":
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(1)
		}
		defer l.Close()
		write(arg(0), strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
	case "escape": // a launcher: start a daemon in its own session, report it, exit
		self, _ := os.Executable()
		cmd := exec.Command(self, "conformance-helper", "sleep")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if cmd.Start() != nil {
			os.Exit(1)
		}
		write(arg(0), strconv.Itoa(cmd.Process.Pid))
		os.Exit(0)
	case "term-spawns": // at TERM start a sleeping child, record how it ends, stay
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		write(arg(0), "ready")
		<-term
		self, _ := os.Executable()
		cmd := exec.Command(self, "conformance-helper", "sleep")
		if cmd.Start() != nil {
			os.Exit(1)
		}
		cmd.Wait()
		ended := "exit"
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			ended = strings.TrimPrefix(unix.SignalName(ws.Signal()), "SIG")
		}
		write(arg(1), ended)
	case "spawn-argv": // start os.Args[4:] as a child without TMPDIR, report it, stay
		cmd := exec.Command(os.Args[4], os.Args[5:]...)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") })
		if cmd.Start() != nil {
			os.Exit(1)
		}
		write(arg(0), strconv.Itoa(cmd.Process.Pid))
	case "spawn-moved": // start os.Args[4:] in its own session, its TMPDIR moved elsewhere, report it, stay
		cmd := exec.Command(os.Args[4], os.Args[5:]...)
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") }), "TMPDIR=/tmp/elsewhere")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if cmd.Start() != nil {
			os.Exit(1)
		}
		write(arg(0), strconv.Itoa(cmd.Process.Pid))
	case "undumpable": // hide this process's environment from its own user
		if err := hideEnv(); err != nil {
			os.Exit(1)
		}
	case "burn": // use arg 0 of CPU time, report it, stay
		d, _ := time.ParseDuration(arg(0))
		burn(d)
		write(arg(1), "burnt")
	case "reap-burn": // run a child that burns arg 0, reap it, report it, stay
		self, _ := os.Executable()
		cmd := exec.Command(self, "conformance-helper", "burn-exit", arg(0))
		if cmd.Run() != nil {
			os.Exit(1)
		}
		write(arg(1), "reaped")
	case "burn-exit":
		d, _ := time.ParseDuration(arg(0))
		burn(d)
		os.Exit(0)
	case "spawn": // start arg 0 as a sleeping child, report it, stay
		cmd := exec.Command(arg(0), "conformance-helper", "sleep")
		if cmd.Start() != nil {
			os.Exit(1)
		}
		write(arg(1), strconv.Itoa(cmd.Process.Pid))
	default:
		os.Exit(2)
	}
	time.Sleep(time.Hour)
	os.Exit(0)
}
