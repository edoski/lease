package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/platform"
)

var errEngine = errors.New("engine refused")

// stuckEngine is a container engine whose stop and destroy fail, as an
// engine that is down or times out does; nothing else of it is called.
type stuckEngine struct{ container.Driver }

func (stuckEngine) Stop(context.Context, core.Key, core.LeaseMark) error    { return errEngine }
func (stuckEngine) Destroy(context.Context, core.Key, core.LeaseMark) error { return errEngine }
func (stuckEngine) List(context.Context, bool) ([]container.Object, error) {
	return []container.Object{{Name: container.Name("k2345", "ctr"), Labels: map[string]string{container.LabelMark: "dev-k2345/ctr"}}}, nil
}

// killsAll is a platform whose kills succeed; nothing else of it is called.
type killsAll struct{ platform.Platform }

func (killsAll) Kill(core.Key, string, core.Signal, time.Duration) error { return nil }

// A container stop or destroy that fails is a failed stop: the core then
// keeps the object as one that may still run (§2.2), and the lease folder,
// with plan.json, stays for the retry.
func TestAFailedContainerStopIsAFailedStop(t *testing.T) {
	root := t.TempDir()
	d := &Daemon{root: core.AbsPath(root), errw: io.Discard, p: killsAll{}, ctr: &container.Kind{Driver: stuckEngine{}}}
	mark := core.LeaseMark{ID: "dev-k2345", Step: "ctr"}
	obj := core.Object{Name: "ctr", Driver: "fake"}
	if err := d.stopStep(core.StopStep{ID: mark.ID, Key: "k2345", Step: obj, Mark: mark}); !errors.Is(err, errEngine) {
		t.Fatalf("stopStep = %v, want the engine's error", err)
	}
	if err := d.deleteStep(core.DeleteStep{ID: mark.ID, Key: "k2345", Step: obj, Mark: mark}); !errors.Is(err, errEngine) {
		t.Fatalf("deleteStep = %v, want the engine's error", err)
	}
	plan := filepath.Join(root, "k2345", "plan.json")
	if err := os.MkdirAll(filepath.Dir(plan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.removeLease(core.RemoveLease{ID: mark.ID, Key: "k2345"}); !errors.Is(err, errEngine) {
		t.Fatalf("removeLease = %v, want the engine's error", err)
	}
	if _, err := os.Stat(plan); err != nil {
		t.Fatalf("plan.json went with an object still there: %v", err)
	}
}

// killFails is a platform whose kills fail, as a refused signal or
// processes that survive KILL do; a spawn on it fails the test.
type killFails struct {
	platform.Platform
	t *testing.T
}

func (killFails) Kill(core.Key, string, core.Signal, time.Duration) error {
	return errors.New("1 process survives KILL")
}

func (k killFails) Spawn(core.Key, string, platform.SpawnSpec) (core.ProcHandle, error) {
	k.t.Fatal("spawned over leftovers its restart could not stop")
	return core.ProcHandle{}, nil
}

// A restart whose kill of the step's leftovers fails never starts a second
// copy over them: the start fails as a failed stop, and the core keeps the
// step as one that may still run.
func TestARestartWhoseKillFailsStartsNothing(t *testing.T) {
	root := t.TempDir()
	d := &Daemon{root: core.AbsPath(root), errw: io.Discard, p: killFails{t: t}}
	exe := core.AbsPath("/bin/sleep")
	web := core.Proc{Name: "web", Exe: exe, Argv: []core.Word{"sleep", "60"}, Ready: core.ProbeNone{}}
	in := d.startStep(core.StartStep{ID: "dev-k2345", Key: "k2345", Index: 1, Step: web, Cwd: core.AbsPath(root), Within: 5, Restart: true})
	if f, ok := in.(core.StartFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("proc restart = %#v, want StartFailed{stop-failed}", in)
	}
	up := core.Job{Name: "up", Exe: exe, Argv: []core.Word{"sleep", "0"}, Ready: core.ProbeNone{}}
	in = d.startStep(core.StartStep{ID: "dev-k2345", Key: "k2345", Index: 2, Step: up, Cwd: core.AbsPath(root), Within: 5, Restart: true})
	if f, ok := in.(core.StartFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("job restart = %#v, want StartFailed{stop-failed}", in)
	}
	in = d.startAdded(core.StartAdded{ID: "dev-k2345", Key: "k2345", Name: "svc", Proc: web})
	if f, ok := in.(core.AddedFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("added start = %#v, want AddedFailed{stop-failed}", in)
	}
}
