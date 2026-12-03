package daemon

import (
	"io"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// graces is a platform that records each kill's signal and grace.
type graces struct {
	platform.Platform
	got []string
}

func (g *graces) Kill(_ core.Key, step string, sig core.Signal, grace time.Duration) error {
	g.got = append(g.got, step+" "+string(sig)+" "+grace.String())
	return nil
}

// A proc stops by its own signal and waits the grace its step carries, or
// the default: a recipe's or a client's proc that stops by INT is not
// Postgres, and waits no 60 s before its KILL.
func TestAProcWaitsTheGraceItsStepCarries(t *testing.T) {
	g := &graces{}
	d := &Daemon{root: core.AbsPath(t.TempDir()), errw: io.Discard, p: g, kinds: registry(t)}
	web := core.Proc{Name: "web", StopSignal: "INT"}
	pm := core.Proc{Name: "pm", StopSignal: "INT", StopGrace: 60}
	mark := core.LeaseMark{ID: "dev-k2345", Step: "web"}
	d.stopStep(core.StopStep{ID: mark.ID, Key: "k2345", Step: web, Mark: mark})
	d.deleteStep(core.DeleteStep{ID: mark.ID, Key: "k2345", Step: web, Mark: mark})
	d.stopAdded(core.StopAdded{ID: mark.ID, Key: "k2345", Name: "web", Proc: web})
	d.stopStep(core.StopStep{ID: mark.ID, Key: "k2345", Step: pm, Mark: mark})
	d.deleteStep(core.DeleteStep{ID: mark.ID, Key: "k2345", Step: pm, Mark: mark})
	want := []string{"web INT 10s", "web INT 10s", "web INT 10s", "pm INT 1m0s", "pm INT 1m0s"}
	if len(g.got) != len(want) {
		t.Fatalf("kills = %q, want %q", g.got, want)
	}
	for i := range want {
		if g.got[i] != want[i] {
			t.Errorf("kill %d = %q, want %q", i, g.got[i], want[i])
		}
	}
}
