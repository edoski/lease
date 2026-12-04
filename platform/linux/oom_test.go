//go:build linux

package linux

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// A child's oom_score_adj is raised to the value asked, from whatever it
// inherited, with no privilege; a higher one is left as it is.
func TestRaiseOOMScore(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	was, err := OOMScore(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := RaiseOOMScore(cmd.Process.Pid, 900); err != nil {
		t.Fatalf("raise from %d to 900: %v", was, err)
	}
	if got, _ := OOMScore(cmd.Process.Pid); got != max(was, 900) {
		t.Fatalf("oom_score_adj %d after raising %d to 900", got, was)
	}
	if err := RaiseOOMScore(cmd.Process.Pid, 500); err != nil {
		t.Fatal(err)
	}
	if got, _ := OOMScore(cmd.Process.Pid); got != max(was, 900) {
		t.Fatalf("raising to 500 changed %d", got)
	}
}

// A spawned step runs at [memory] oom_score_adj from its first instruction:
// the shim is raised before it execs the program.
func TestSpawnRaisesTheOOMScore(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	p := newPlatform(t, root, nil)
	p.cfg.OOMScoreAdj = 1000
	k := core.NewKey(rand.IntN, nil)
	self, _ := os.Executable()
	h, err := p.Spawn(k, "srv", platform.SpawnSpec{Exe: core.AbsPath(self), Argv: []string{"x", "conformance-helper", "sleep"}, Dir: "/"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill(k, "", "KILL", 0)
	if got, err := OOMScore(h.Pid); err != nil || got != 1000 {
		t.Fatalf("a spawned step's oom_score_adj = %d, %v; want 1000", got, err)
	}
}
