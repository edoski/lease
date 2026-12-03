//go:build linux

package linux

import (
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
	k := core.Key("t2" + strconv.Itoa(100+os.Getpid()%900))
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

// A restart is a step's kill then its spawn: the new process starts while
// systemd may still hold the emptied scope (design §6, "Restarting step S
// stops S's members first").
func TestRestartAfterKill(t *testing.T) {
	p := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	k := core.Key("t3" + strconv.Itoa(100+os.Getpid()%900))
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
