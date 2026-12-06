//go:build darwin

package darwin

import (
	"os"
	"os/exec"
	"testing"

	"github.com/edoski/lease/core"
)

// BenchmarkSample is one tick of the daemon's sampler: the machine's CPU
// and one call's CPU over 20 marked processes, after the first scan has
// read every process's arguments once (docs/cli.md states its cost).
func BenchmarkSample(b *testing.B) {
	root := core.AbsPath(b.TempDir())
	p, err := New(Config{Root: root, IDOf: testIDOf})
	if err != nil {
		b.Fatal(err)
	}
	call := core.CallID("4242@99")
	self, _ := os.Executable()
	for range 20 {
		cmd := exec.Command(self, "conformance-helper", "sleep")
		cmd.Env = []string{"TMPDIR=" + string(core.CallTmpDir(root, call))}
		if err := cmd.Start(); err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	}
	got, _, err := p.CallCPU([]core.CallID{call})
	if err != nil || got[call] == 0 {
		b.Fatalf("CallCPU = %v %v", got, err)
	}
	b.Run("CPU", func(b *testing.B) {
		for range b.N {
			if _, err := p.CPU(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("CallCPU", func(b *testing.B) {
		for range b.N {
			if _, _, err := p.CallCPU([]core.CallID{call}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
