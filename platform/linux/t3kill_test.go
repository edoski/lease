//go:build linux

package linux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/conformance"
)

// t3Spawner is a caller inside one of T3's units (root, prefix, key, step,
// out): it spawns the step through a platform of its own, writes the
// step's pid to out, and stays, as an agent's session does. A restarted
// unit that runs it again spawns nothing.
func t3Spawner(args []string) {
	root, prefix, k, step, out := args[0], args[1], core.Key(args[2]), args[3], args[4]
	if _, err := os.Stat(out); err == nil {
		select {}
	}
	p, err := New(Config{Root: core.AbsPath(root), Prefix: prefix, IDOf: func(k core.Key) (core.LeaseID, bool) { return conformance.ID(k), true }})
	if err != nil {
		os.Exit(1)
	}
	self, _ := os.Executable()
	h, err := p.Spawn(k, step, platform.SpawnSpec{Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/"})
	if err != nil {
		os.Exit(1)
	}
	os.WriteFile(out, []byte(strconv.Itoa(h.Pid)+"\n"), 0o600)
	select {}
}

// T3's kills miss a step (P5; L4's check on OVH, emulated from T3's
// shipped code): a step spawned by a caller inside an agent's scope in
// T3's agents slice, or inside T3's own service, lives in the lease's
// slice. The scope's stop, the agents slice's stop and the service's
// restart under KillMode=mixed leave both steps running, each still its
// step's member.
func TestT3KillsMissAStep(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	p := newPlatform(t, root, nil)
	k := testKey()
	agents := testPrefix + "agents.slice"
	agent := testPrefix + "agent-" + string(k) + ".scope"
	server := testPrefix + "t3-" + string(k) + ".service"
	t.Cleanup(func() {
		systemctl("stop", server, agent, agents)
		p.Kill(k, "", "KILL", 0)
	})
	self, _ := os.Executable()
	out := t.TempDir()
	spawner := func(step string) []string {
		return []string{self, "t3-spawner", string(root), testPrefix, string(k), step, filepath.Join(out, step)}
	}
	scope := exec.Command("systemd-run", append([]string{"--user", "--scope", "--quiet", "--slice=" + agents, "--unit=" + agent, "--"}, spawner("agent")...)...)
	if err := scope.Start(); err != nil {
		t.Fatal(err)
	}
	go scope.Wait()
	if b, err := exec.Command("systemd-run", append([]string{"--user", "--quiet", "--unit=" + server, "--property=KillMode=mixed", "--"}, spawner("server")...)...).CombinedOutput(); err != nil {
		t.Fatalf("T3's service: %v: %s", err, b)
	}
	steps := map[string]core.ProcHandle{}
	for _, step := range []string{"agent", "server"} {
		pid := spawnedPid(t, filepath.Join(out, step))
		m, h, ok := p.MemberOf(pid)
		if !ok || m != (core.LeaseMark{ID: conformance.ID(k), Step: step}) {
			t.Fatalf("the %s's step %d is %v %v, want step %s of the lease", step, pid, m, ok, step)
		}
		if cg := readCgroup(pid); !strings.HasSuffix(cg, "/"+testPrefix+"-"+string(k)+".slice/"+h.Unit) {
			t.Fatalf("the %s's step %d is in %s, outside the lease's slice", step, pid, cg)
		}
		steps[step] = h
	}
	for _, kill := range [][]string{{"stop", agent}, {"stop", agents}, {"restart", server}} {
		if err := systemctl(kill...); err != nil {
			t.Fatalf("systemctl %v: %v", kill, err)
		}
	}
	time.Sleep(200 * time.Millisecond) // what a stop's SIGKILL reaches is gone by now
	for step, h := range steps {
		if !p.Same(h) {
			t.Errorf("the step spawned from T3's %s died with T3's units", step)
		}
	}
}

func systemctl(args ...string) error {
	return exec.Command("systemctl", append([]string{"--user"}, args...)...).Run()
}

// spawnedPid is the pid a t3Spawner wrote.
func spawnedPid(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			return pid
		}
	}
	t.Fatalf("%s never written: the spawner in T3's unit failed", path)
	return 0
}
