//go:build linux

package linux

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/conformance"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "shim" {
		Shim()
	}
	if len(os.Args) > 1 && os.Args[1] == "activation-child" {
		activationChild()
	}
	if len(os.Args) > 6 && os.Args[1] == "t3-spawner" {
		t3Spawner(os.Args[2:])
	}
	if len(os.Args) > 2 && os.Args[1] == "subreap-cli" {
		subreapCLI(os.Args[2])
	}
	if len(os.Args) > 2 && os.Args[1] == "subreap-mid" {
		subreapMid(os.Args[2])
	}
	if len(os.Args) > 2 && os.Args[1] == "subreap-detach" {
		subreapDetach(os.Args[2])
	}
	if len(os.Args) > 1 && os.Args[1] == "subreap-sleep" {
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	conformance.Main()
	code := m.Run()
	exec.Command("systemctl", "--user", "stop", testPrefix+".slice").Run() // the parent stays active while empty
	os.Exit(code)
}

// testPrefix keeps every unit this run makes apart from lease's own and
// from other runs on the box: leasetest<n>.slice, leasetest<n>-<key>.slice,
// leasetest<n>-<key>-<step>.scope.
var testPrefix = fmt.Sprintf("leasetest%d", os.Getpid())

func newPlatform(t *testing.T, root core.AbsPath, skip []core.AbsPath) *Linux {
	p, err := New(Config{
		Root: root, Prefix: testPrefix, DropEnv: []string{"LEASE_TEST_DROP"}, Skip: skip,
		IDOf: func(k core.Key) (core.LeaseID, bool) { return conformance.ID(k), true },
	})
	if err != nil {
		if os.Getenv("LEASE_REQUIRE_SYSTEMD") != "" {
			t.Fatal(err)
		}
		t.Skipf("no systemd user manager: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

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
		Listeners: ssListeners,
		Handle:    HandleOf,
		Hidden:    []string{self, "conformance-helper", "undumpable"},
	})
}

var ssPid = regexp.MustCompile(`pid=(\d+)`)

// ssListeners is iproute2's own answer: the pids holding a TCP socket that
// listens on port.
func ssListeners(port uint16) ([]int, error) {
	out, err := exec.Command("ss", "-Hltnp", fmt.Sprintf("sport = :%d", port)).Output()
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, m := range ssPid.FindAllStringSubmatch(string(out), -1) {
		pid, _ := strconv.Atoi(m[1])
		pids = append(pids, pid)
	}
	return pids, nil
}

// A step lives in lease-<key>-<step>.scope inside lease-<key>.slice, and a
// delete leaves no slice behind (P5: an empty slice stays active).
func TestScopeAndSliceStop(t *testing.T) {
	spawnAndDelete(t, newPlatform(t, core.AbsPath(t.TempDir()), nil))
}

// A re-exec of the user manager closes the daemon's connection to it. The
// next start and stop dial again, where they failed with "dbus: connection
// closed by user" until the daemon restarted (OVH, 9 Dec 2026).
func TestManagerOutlivesAClosedConnection(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	p.sd.conn.Close()
	spawnAndDelete(t, p)
}

// A connection dropped while a call is on it, as a re-exec drops one under
// work in flight: the call runs again on a new connection.
func TestManagerOutlivesAConnectionDroppedMidCall(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	target := strings.TrimPrefix(p.sd.addr, "unix:path=")
	relay, accepted := cuttingRelay(t, target)
	p.sd.conn.Close()
	p.sd.addr = relay
	spawnAndDelete(t, p)
	if n := accepted.Load(); n < 2 {
		t.Fatalf("the relay saw %d connection(s): the first call never ran on a dropped one", n)
	}
}

// cuttingRelay forwards each connection on a socket of its own to the
// manager's, but cuts the first one as soon as its first message follows the
// auth exchange (BEGIN), so that call fails mid-flight.
func cuttingRelay(t *testing.T, target string) (string, *atomic.Int32) {
	path := filepath.Join(t.TempDir(), "relay")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("unix", target)
			if err != nil {
				c.Close()
				continue
			}
			go func() { io.Copy(c, up); c.Close() }()
			if accepted.Add(1) > 1 {
				go func() { io.Copy(up, c); up.Close() }()
				continue
			}
			go func() {
				defer c.Close()
				defer up.Close()
				begin := []byte("BEGIN\r\n")
				var seen []byte
				begun := false
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil || begun {
						return // the first message after BEGIN: cut it
					}
					seen = append(seen, buf[:n]...)
					i := bytes.Index(seen, begin)
					if i < 0 {
						up.Write(buf[:n])
						continue
					}
					end := i + len(begin) - (len(seen) - n) // BEGIN's end in this read
					up.Write(buf[:end])
					if end < n {
						return
					}
					begun = true
				}
			}()
		}
	}()
	return "unix:path=" + path, &accepted
}

// The same through a real re-exec, signalled as a systemd upgrade signals
// it. It re-executes the user manager the test runs under, so it runs only
// where LEASE_TEST_REEXEC is set: CI's throwaway one. Until the new manager
// answers, a start may fail; the test measures how long, and how many.
func TestManagerOutlivesAReexec(t *testing.T) {
	if os.Getenv("LEASE_TEST_REEXEC") == "" {
		t.Skip("re-executes the user manager; set LEASE_TEST_REEXEC=1 where that is harmless")
	}
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	spawnAndDelete(t, p)
	manager := os.Getenv("MANAGERPID")
	if manager == "" {
		t.Fatal("MANAGERPID unset: run the test as a service of the user manager")
	}
	old := p.sd.conn
	start := time.Now()
	if out, err := exec.Command("kill", "-s", "RTMIN+25", manager).CombinedOutput(); err != nil {
		t.Fatalf("kill: %v %s", err, out)
	}
	for old.Connected() {
		if time.Since(start) > time.Minute {
			t.Fatal("the re-exec never closed the connection")
		}
		time.Sleep(time.Millisecond)
	}
	t.Logf("connection closed %v after the signal", time.Since(start))
	k := core.NewKey(rand.IntN, nil)
	self, _ := os.Executable()
	failed := 0
	for {
		_, err := p.Spawn(k, "exec-1@1", platform.SpawnSpec{Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/"})
		if err == nil {
			break
		}
		failed++
		if time.Since(start) > time.Minute {
			t.Fatalf("no start a minute after the re-exec (%d failed, last: %v)", failed, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("a start ran %v after the signal, after %d failed", time.Since(start), failed)
	if err := p.Kill(k, "", "TERM", 0); err != nil {
		t.Fatal(err)
	}
}

func spawnAndDelete(t *testing.T, p *Linux) {
	t.Helper()
	k := core.NewKey(rand.IntN, nil)
	self, _ := os.Executable()
	h, err := p.Spawn(k, "exec-123@456", platform.SpawnSpec{
		Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := testPrefix + "-" + string(k) + `-exec\x2d123\x40456.scope`; h.Unit != want {
		t.Errorf("unit %q, want %q", h.Unit, want)
	}
	if cg := readCgroup(h.Pid); !strings.HasSuffix(cg, "/"+testPrefix+".slice/"+testPrefix+"-"+string(k)+".slice/"+h.Unit) {
		t.Errorf("cgroup %s", cg)
	}
	if m, _, ok := p.MemberOf(h.Pid); !ok || m.(core.LeaseMark).Step != "exec-123@456" {
		t.Errorf("MemberOf = %v %v", m, ok)
	}
	slice := testPrefix + "-" + string(k) + ".slice"
	if active := unitActive(t, slice); active != "active" {
		t.Errorf("slice %s before delete", active)
	}
	if err := p.Kill(k, "", "TERM", 0); err != nil {
		t.Fatal(err)
	}
	if active := unitActive(t, slice); active == "active" {
		t.Errorf("slice still active after the lease's kill")
	}
}

func unitActive(t *testing.T, unit string) string {
	out, _ := exec.Command("systemctl", "--user", "is-active", unit).Output()
	return strings.TrimSpace(string(out))
}

func TestEscape(t *testing.T) {
	for s, want := range map[string]string{"web": "web", "exec-1@2": `exec\x2d1\x402`, "a.b": "a.b", ".x": `\x2ex`, "a/b": `a\x2fb`} {
		if got := escape(s); got != want || unescape(got) != s {
			t.Errorf("escape(%q) = %q, want %q; unescape gives %q", s, got, want, unescape(got))
		}
	}
}

func TestUnits(t *testing.T) {
	u := Units{Name: "lease", Socket: "%t/lease.sock", Exec: []string{"/home/edo/.local/bin/lease", "daemon"}}
	for _, want := range []string{"TriggerLimitIntervalSec=0", "ListenStream=%t/lease.sock", "SocketMode=0600"} {
		if !strings.Contains(u.SocketUnit(), want) {
			t.Errorf("socket unit lacks %s", want)
		}
	}
	for _, want := range []string{"StartLimitIntervalSec=0", "ExecStart=/home/edo/.local/bin/lease daemon", "Requires=lease.socket"} {
		if !strings.Contains(u.ServiceUnit(), want) {
			t.Errorf("service unit lacks %s", want)
		}
	}
}

// BenchmarkMembers is one membership scan of the whole machine: every
// process's TMPDIR, the scopes, the closure.
func BenchmarkMembers(b *testing.B) {
	p, err := New(Config{Root: core.AbsPath(b.TempDir()), Prefix: testPrefix,
		IDOf: func(k core.Key) (core.LeaseID, bool) { return conformance.ID(k), true }})
	if err != nil {
		b.Skip(err)
	}
	defer p.Close()
	pids, _ := allPids()
	b.ReportMetric(float64(len(pids)), "procs")
	for b.Loop() {
		p.Members("bench")
	}
}

// A process the daemon spawned for step a is a's by its stamp, rule 1,
// even once something moves it into step b's scope, rule 2 (design §6): b's
// kill leaves it, and no cgroup.kill of b's scope reaches it, since that
// scope then holds a process that is not b's.
func TestStampBeforeScope(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	k := core.NewKey(rand.IntN, nil)
	t.Cleanup(func() { p.Kill(k, "", "KILL", 0) })
	self, _ := os.Executable()
	spec := platform.SpawnSpec{Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/"}
	b, err := p.Spawn(k, "b", spec)
	if err != nil {
		t.Fatal(err)
	}
	a, err := p.Spawn(k, "a", spec)
	if err != nil {
		t.Fatal(err)
	}
	procs := p.sliceDir(k) + "/" + p.scopeName(k, "b") + "/cgroup.procs"
	if err := os.WriteFile(procs, []byte(strconv.Itoa(a.Pid)), 0); err != nil {
		t.Fatalf("moving pid %d into b's scope: %v", a.Pid, err)
	}
	if m, _, ok := p.MemberOf(a.Pid); !ok || m != (core.LeaseMark{ID: conformance.ID(k), Step: "a"}) {
		t.Errorf("MemberOf(%d) in b's scope = %v %v, want step a by its stamp", a.Pid, m, ok)
	}
	if err := p.Kill(k, "b", "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	if p.Same(b) {
		t.Error("step b's own process outlived b's kill")
	}
	if !p.Same(a) {
		t.Error("step a's process died with step b")
	}
	if err := p.Kill(k, "a", "TERM", time.Second); err != nil {
		t.Fatal(err)
	}
	if p.Same(a) {
		t.Error("step a's process outlived a's kill")
	}
}

// A restart is a step's kill then its spawn: the new process starts while
// systemd may still hold the emptied scope (design §6, "Restarting step S
// stops S's members first").
func TestRestartAfterKill(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	k := core.NewKey(rand.IntN, nil)
	t.Cleanup(func() { p.Kill(k, "", "KILL", 0) })
	self, _ := os.Executable()
	spec := platform.SpawnSpec{Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/"}
	for i := range 20 {
		h, err := p.Spawn(k, "web", spec)
		if err != nil {
			t.Fatalf("restart %d: %v", i, err)
		}
		if err := p.Kill(k, "web", "TERM", time.Second); err != nil {
			t.Fatal(err)
		}
		if p.Same(h) {
			t.Fatalf("restart %d: the old process lives", i)
		}
	}
}

// TestSubreap: a call's CLI that is the reaper of its command's orphans
// keeps what the command detaches: a double fork into its own session,
// its environment readable with no TMPDIR, has the CLI as its parent, so
// it is the call's, and the CLI reaps it when it exits. Without Subreap its
// parent is init or the user manager, and it is no member.
func TestSubreap(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	p := newPlatform(t, root, nil)
	dir := t.TempDir()
	cli := exec.Command(os.Args[0], "subreap-cli", dir)
	cli.Env = append(os.Environ(), "TMPDIR=/tmp")
	cli.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cli.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cli.Process.Pid, syscall.SIGKILL); cli.Wait() }) // the CLI and its command
	h, ok := HandleOf(cli.Process.Pid)
	if !ok {
		t.Fatal("no handle for the CLI")
	}
	call := core.CallIDOf(h)
	must(t, os.MkdirAll(string(core.CallTmpDir(root, call)), 0o700))
	var orphan int
	for deadline := time.Now().Add(5 * time.Second); orphan == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		b, _ := os.ReadFile(dir + "/orphan")
		orphan, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if orphan == 0 {
		t.Fatal("the command reported no orphan")
	}
	t.Cleanup(func() { syscall.Kill(orphan, syscall.SIGKILL) })
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if st, ok := readStat(orphan); ok && st.ppid == cli.Process.Pid {
			break
		}
	}
	if st, _ := readStat(orphan); st.ppid != cli.Process.Pid {
		t.Fatalf("the orphan's parent is %d, want the CLI %d", st.ppid, cli.Process.Pid)
	}
	if m, _, ok := p.MemberOf(orphan); !ok || m != (core.Mark(core.CallMark{ID: call})) {
		t.Errorf("MemberOf(orphan %d) = %v %v, want the call", orphan, m, ok)
	}
	syscall.Kill(orphan, syscall.SIGKILL)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, ok := readStat(orphan); !ok {
			return
		}
	}
	t.Error("the CLI left its adopted orphan a zombie")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// subreapCLI is a call's CLI, the reaper of its command's orphans: it
// runs a command that detaches a sleeper and stays, as runChild does.
func subreapCLI(dir string) {
	if Subreap() != nil {
		os.Exit(1)
	}
	cmd := exec.Command(os.Args[0], "subreap-mid", dir)
	if cmd.Start() != nil {
		os.Exit(1)
	}
	WaitReaping(cmd.Process.Pid)
	os.Exit(0)
}

// subreapMid is the command: it runs subreapDetach, then stays.
func subreapMid(dir string) {
	if exec.Command(os.Args[0], "subreap-detach", dir).Run() != nil {
		os.Exit(1)
	}
	time.Sleep(time.Hour)
	os.Exit(0)
}

// subreapDetach starts a sleeper in its own session with no TMPDIR,
// reports it and exits at once, orphaning it: a double fork.
func subreapDetach(dir string) {
	cmd := exec.Command(os.Args[0], "subreap-sleep")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") })
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() != nil {
		os.Exit(1)
	}
	os.WriteFile(dir+"/orphan", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	os.Exit(0)
}
