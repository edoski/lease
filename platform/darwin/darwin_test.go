//go:build darwin

package darwin

import (
	"encoding/json"
	"fmt"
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

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/conformance"
)

func TestMain(m *testing.M) {
	conformance.Main()
	helper()
	if os.Getenv("LEASE_TESTD") != "" {
		testd()
		return
	}
	os.Exit(m.Run())
}

func testIDOf(k core.Key) (core.LeaseID, bool) { return conformance.ID(k), true }

func newPlatform(t *testing.T, root core.AbsPath, skip []core.AbsPath) *Darwin {
	p, err := New(Config{Root: root, DropEnv: []string{"LEASE_TEST_DROP"}, Skip: skip, IDOf: testIDOf})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestConformance is the shared suite (platform/conformance), with lsof as
// the OS's own answer for listeners.
func TestConformance(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	conformance.Run(t, conformance.Harness{
		New: func(t *testing.T, root core.AbsPath, skip []core.AbsPath) platform.Platform {
			return newPlatform(t, root, skip)
		},
		Helper:    self,
		Listeners: lsofListeners,
		Handle:    HandleOf,
		Hidden:    []string{"/bin/sleep", "3600"}, // an Apple binary: macOS 27 hides its environment from a non-root reader
	})
}

// lsofListeners: the pids lsof shows with a TCP socket listening on port.
func lsofListeners(port uint16) ([]int, error) {
	out, err := exec.Command("lsof", "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-Fp").Output()
	if err != nil && len(out) == 0 {
		return nil, nil // lsof exits 1 when nothing matches
	}
	var pids []int
	for _, ln := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(ln, "p"); ok {
			if pid, err := strconv.Atoi(p); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids, nil
}

// compareLsof checks ListenerOf over among against every TCP listener lsof
// shows on the machine: a member's port must be found at that member, any
// other port at none. It returns mismatches, ports checked and ports of
// the members.
func compareLsof(t *testing.T, p platform.Platform, among []core.ProcHandle) (mism, checked, mine int) {
	t.Helper()
	out, err := exec.Command("lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-FpPn").Output()
	if err != nil && len(out) == 0 {
		t.Fatal(err)
	}
	set := map[int]bool{}
	for _, h := range among {
		set[h.Pid] = true
	}
	owners := map[uint16][]int{}
	pid := 0
	for _, ln := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(ln, "p"):
			pid, _ = strconv.Atoi(ln[1:])
		case strings.HasPrefix(ln, "n"):
			i := strings.LastIndex(ln, ":")
			if port, err := strconv.Atoi(ln[i+1:]); err == nil && !slices.Contains(owners[uint16(port)], pid) {
				owners[uint16(port)] = append(owners[uint16(port)], pid)
			}
		}
	}
	for port, pids := range owners {
		checked++
		var ours []int
		for _, q := range pids {
			if set[q] {
				ours = append(ours, q)
			}
		}
		got, ok := p.ListenerOf(port, among)
		switch {
		case len(ours) > 0:
			mine++
			if !ok || !slices.Contains(ours, got) {
				mism++
				t.Errorf("port %d: lsof says members %v listen, ListenerOf says %d %v", port, ours, got, ok)
			}
		case ok:
			mism++
			t.Errorf("port %d: lsof says no member listens (%v), ListenerOf says %d", port, pids, got)
		}
	}
	return mism, checked, mine
}

// ---------- the Mac's own cases, beyond the shared suite ----------

const helperVar = "LEASE_DARWIN_HELPER"

// helper runs this test binary as one of the cases' processes. Each mode
// reports by writing JSON to the file it is given, then stays.
func helper() {
	mode := os.Getenv(helperVar)
	if mode == "" {
		return
	}
	os.Unsetenv(helperVar)
	args := os.Args[1:]
	noTmp := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") })
	switch mode {
	case "sleep":
	case "tree": // children whose env macOS hides, as Postgres backends and Apple binaries
		session := exec.Command("/bin/sleep", "3600")
		session.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		report(args[0], map[string]int{
			"plain":   start(os.Environ(), "sleep"),
			"session": startCmd(session, os.Environ()), // its own group: only its parent links it
			"sh":      startCmd(exec.Command("/bin/sh", "-c", "/bin/sleep 3600 & wait"), os.Environ()),
			"noTmp":   start(noTmp, "sleep"), // a readable env without TMPDIR: no member
		})
	case "orphaner": // a child whose env macOS hides, then exit on USR1
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGUSR1)
		report(args[0], startCmd(exec.Command("/bin/sleep", "3600"), os.Environ()))
		<-c
		os.Exit(0)
	case "forker": // on TERM, start a child and keep running
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM)
		report(args[0]+".ready", os.Getpid())
		<-c
		report(args[0], start(os.Environ(), "sleep"))
		signal.Ignore(syscall.SIGTERM)
	case "listen":
		for _, a := range args[1:] {
			ln, err := net.Listen("tcp", a)
			if err != nil {
				os.Exit(3)
			}
			held = append(held, ln) // a collected listener would close
		}
		report(args[0], len(held))
	}
	for {
		time.Sleep(time.Hour)
	}
}

var held []net.Listener

func start(env []string, mode string) int {
	self, _ := os.Executable()
	return startCmd(exec.Command(self), append(env, helperVar+"="+mode))
}

func startCmd(c *exec.Cmd, env []string) int {
	c.Env = env
	if err := c.Start(); err != nil {
		os.Exit(4)
	}
	return c.Process.Pid
}

func report(path string, v any) {
	b, _ := json.Marshal(v)
	os.WriteFile(path+".tmp", b, 0o600)
	os.Rename(path+".tmp", path)
}

type mac struct {
	t    *testing.T
	p    *Darwin
	root core.AbsPath
	key  core.Key
	dir  string
	self string
}

func setupMac(t *testing.T) *mac {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	m := &mac{t: t, p: newPlatform(t, core.AbsPath(root), nil), root: core.AbsPath(root), key: "aaaaa", dir: t.TempDir(), self: self}
	t.Cleanup(func() {
		if err := m.p.Kill(m.key, "", "KILL", 0); err != nil {
			t.Error(err)
		}
		if ms, _ := m.p.Members(m.key); len(ms) != 0 {
			t.Errorf("left behind: %v", ms)
		}
	})
	return m
}

func (m *mac) spawn(step, mode string, args ...string) core.ProcHandle {
	m.t.Helper()
	h, err := m.p.Spawn(m.key, step, platform.SpawnSpec{
		Exe: core.AbsPath(m.self), Argv: append([]string{m.self}, args...), Dir: core.AbsPath(m.dir),
		Env: []string{"PATH=/usr/bin:/bin", helperVar + "=" + mode},
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return h
}

func (m *mac) read(name string, v any) {
	m.t.Helper()
	path := filepath.Join(m.dir, name)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(b, v); err != nil {
				m.t.Fatal(err)
			}
			return
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("no report at %s", path)
		}
	}
}

func (m *mac) step(step string) map[int]core.ProcHandle {
	m.t.Helper()
	ms, err := m.p.of(m.key, step)
	if err != nil {
		m.t.Fatal(err)
	}
	out := map[int]core.ProcHandle{}
	for _, x := range ms {
		out[x.H.Pid] = x.H
	}
	return out
}

// TestClosure: children whose env macOS hides are members through their
// parent or group leader: one in its own session, a shell's child, and an
// orphan whose parent exited, also for a restarted daemon. A child whose
// env is readable but has no TMPDIR is no member, as on Linux. With the
// parent rule removed, the session child is lost.
func TestClosure(t *testing.T) {
	m := setupMac(t)
	h := m.spawn("app", "tree", filepath.Join(m.dir, "tree"))
	var tree map[string]int
	m.read("tree", &tree)
	t.Cleanup(func() { syscall.Kill(tree["noTmp"], syscall.SIGKILL) })
	var ms map[int]core.ProcHandle
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ms = m.step("app"); len(ms) >= 5 { // tree, plain, session, sh and sh's sleep
			break
		}
	}
	for _, name := range []string{"plain", "session", "sh"} {
		if _, ok := ms[tree[name]]; !ok {
			t.Errorf("%s child %d is no member", name, tree[name])
		}
	}
	if _, ok := ms[tree["noTmp"]]; ok {
		t.Error("a child with a readable env and no TMPDIR is a member")
	}
	if _, ok := ms[h.Pid]; !ok || len(ms) != 5 {
		t.Errorf("%d members, want 5: %v", len(ms), ms)
	}

	o := m.spawn("orph", "orphaner", filepath.Join(m.dir, "orph"))
	var child int
	m.read("orph", &child)
	if _, ok := m.step("orph")[child]; !ok {
		t.Fatal("the orphaner's child is no member")
	}
	syscall.Kill(o.Pid, syscall.SIGUSR1)
	<-m.p.Watch(o)
	if _, ok := m.step("orph")[child]; !ok {
		t.Error("the orphan is no member once its parent exited")
	}
	p2 := newPlatform(t, m.root, nil)
	if ms, _ := p2.Members(m.key); !slices.ContainsFunc(ms, func(x platform.Member) bool { return x.H.Pid == child }) {
		t.Error("a restarted daemon lost the orphan")
	}
	before, _ := m.p.Members(m.key)
	after, _ := p2.Members(m.key)
	if !slices.Equal(before, after) {
		t.Errorf("a restarted daemon sees %v, the first %v", after, before)
	}
	if err := p2.Kill(m.key, "", "TERM", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, x := range before {
		if h := x.H; m.p.Same(h) {
			t.Errorf("pid %d survived the restarted daemon's Kill", h.Pid)
		}
	}
}

// TestKillDuringStop: a member born while the stop waits is stopped too,
// and INT, Postgres's stop signal, reaches the process.
func TestKillDuringStop(t *testing.T) {
	m := setupMac(t)
	f := m.spawn("f", "forker", filepath.Join(m.dir, "fork"))
	var ready int
	m.read("fork.ready", &ready)
	if err := m.p.Kill(m.key, "f", "TERM", 500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	var born int
	m.read("fork", &born)
	if syscall.Kill(born, 0) == nil || m.p.Same(f) {
		t.Error("a member born during the stop survived")
	}
	pg := m.spawn("pg", "sleep")
	ch := m.p.Watch(pg)
	if err := m.p.Kill(m.key, "pg", "INT", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if info := <-ch; info.Signal != "INT" {
		t.Errorf("exit %+v, want INT", info)
	}
}

// TestListenersAgainstLsof: every TCP listener on the machine, IPv4, IPv6
// and wildcard, against ListenerOf over the lease's members.
func TestListenersAgainstLsof(t *testing.T) {
	m := setupMac(t)
	free := func() uint16 {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		defer ln.Close()
		return uint16(ln.Addr().(*net.TCPAddr).Port)
	}
	m.spawn("srv", "listen", filepath.Join(m.dir, "srv"), fmt.Sprintf("127.0.0.1:%d", free()), fmt.Sprintf("[::1]:%d", free()), fmt.Sprintf(":%d", free()))
	var n int
	m.read("srv", &n)
	among, err := m.p.Members(m.key)
	if err != nil {
		t.Fatal(err)
	}
	mism, checked, mine := compareLsof(t, m.p, platform.Handles(among))
	t.Logf("ListenerOf against lsof: %d ports, %d of the lease, %d mismatches", checked, mine, mism)
	if mism != 0 || mine != 3 {
		t.Fatalf("%d mismatches, %d lease ports (want 0 and 3)", mism, mine)
	}
}
