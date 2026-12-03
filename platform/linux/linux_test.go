//go:build linux

package linux

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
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
	root := core.AbsPath(t.TempDir())
	p := newPlatform(t, root, nil)
	k := testKey()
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

// testKey is a fresh lease key for a test of this run.
func testKey() core.Key {
	const abc = "abcdefghijklmnopqrstuvwxyz234567"
	b := make([]byte, 5)
	rand.Read(b)
	for i := range b {
		b[i] = abc[int(b[i])%32]
	}
	return core.Key(b)
}

// A process the daemon spawned for step a is a's by its stamp, rule 1,
// even once something moves it into step b's scope, rule 2 (design §6): b's
// kill leaves it, and no cgroup.kill of b's scope reaches it, since that
// scope then holds a process that is not b's.
func TestStampBeforeScope(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	k := testKey()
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
	k := testKey()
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
