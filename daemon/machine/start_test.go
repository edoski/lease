package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/plan"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform/fake"
)

// onFake is a machine over platform/fake under a temp root, with key k2345
// leased as dev-k2345, and a program file the fake runs as prog says.
type onFake struct {
	t    *testing.T
	root core.AbsPath
	p    *fake.Platform
	m    *Machine
}

const (
	key   core.Key     = "k2345"
	lease core.LeaseID = "dev-k2345"
)

func newOnFake(t *testing.T, ks ...kind.Kind) *onFake {
	root := core.AbsPath(t.TempDir())
	ids := NewIDs(root)
	ids.Set(key, lease)
	p := fake.New(root, ids.Of)
	m := New(Deps{Root: root, Platform: p, Kinds: registry(t, ks...), IDs: ids, Inputs: plan.NewInputs().Hash,
		Events: Events{Exited: func(core.Exited) {}}})
	return &onFake{t: t, root: root, p: p, m: m}
}

// prog is an executable file whose spawns run run on the fake; nil runs
// until killed.
func (f *onFake) prog(name string, run func(*fake.Proc)) core.AbsPath {
	exe := filepath.Join(f.t.TempDir(), name)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if run != nil {
		f.p.Program(core.AbsPath(exe), run)
	}
	return core.AbsPath(exe)
}

// unit is a live fake process carrying step's mark, as a launcher's leaf.
func (f *onFake) leaf(step string) *fake.Proc {
	return f.p.Start("TMPDIR=" + string(core.TmpDir(f.root, key, step)))
}

func (f *onFake) start(st core.Step, within core.Seconds, restart bool) core.StartFailed {
	f.t.Helper()
	in := f.m.Start(core.StartStep{ID: lease, Key: key, Index: 1, Step: st, Cwd: f.root, Within: within, Restart: restart})
	sf, ok := in.(core.StartFailed)
	if !ok {
		f.t.Fatalf("start %s = %#v, want it failed", st.StepName(), in)
	}
	return sf
}

func (f *onFake) killed(want string) bool { return slices.Contains(f.p.Kills(), want) }

// A start that fails after its process ran KILLs what the step left, and
// tells the step log's last lines with its cause; a KILL that fails too
// makes the cause a failed stop, so the core keeps the step as one that
// may still run (§2.2).
func TestAStartThatFailsAfterItsProcessRanIsKilledWithItsTail(t *testing.T) {
	for _, killFails := range []bool{false, true} {
		f := newOnFake(t)
		if killFails {
			f.p.FailKills(func(_ core.Key, step string, _ core.CallID) error {
				if step == "web" {
					return errors.New("1 process survives SIGKILL")
				}
				return nil
			})
		}
		var web *fake.Proc
		exe := f.prog("web", func(p *fake.Proc) { web = p; p.Spec.Stdio[2].WriteString("listening soon\n") })
		never := f.prog("probe", func(p *fake.Proc) { p.Exit(1) })
		sf := f.start(core.Proc{Name: "web", Exe: exe, Argv: []core.Word{core.Text("web")}, Ready: core.ProbeCmd{Argv: []core.Word{core.Text(string(never))}}}, 1, false)
		want := core.Cause{Kind: core.KindNotReady, Line: "web not ready within its bound"}
		if killFails {
			want = core.Cause{Kind: core.KindStopFailed, Line: "1 process survives SIGKILL, after not-ready: web not ready within its bound"}
		}
		if sf.Cause != want || !slices.Equal(sf.Tail, []string{"listening soon"}) {
			t.Errorf("kill fails %v: start failed %+v, tail %q; want %+v and the log's line", killFails, sf.Cause, sf.Tail, want)
		}
		if !f.killed("k2345/web KILL 0s") || web.Alive() != killFails {
			t.Errorf("kill fails %v: kills %q, web alive %v", killFails, f.p.Kills(), web.Alive())
		}
	}
}

// A job that overruns its bound is KILLed, and fails not-ready.
func TestAJobThatOverrunsIsKilled(t *testing.T) {
	f := newOnFake(t)
	var up *fake.Proc
	exe := f.prog("up", func(p *fake.Proc) { up = p })
	sf := f.start(core.Job{Name: "up", Exe: exe, Argv: []core.Word{core.Text("up")}, Ready: core.ProbeNone{}}, 1, false)
	if want := (core.Cause{Kind: core.KindNotReady, Line: "job up not done within 1s"}); sf.Cause != want {
		t.Errorf("start failed %+v, want %+v", sf.Cause, want)
	}
	if !f.killed("k2345/up KILL 0s") || up.Alive() {
		t.Errorf("kills %q, the job alive %v", f.p.Kills(), up.Alive())
	}
}

// A converging launcher's rerun over its leaves that fails stops them and
// runs once more; when that fails too, what it left keeps running (§2.2).
func TestAConvergingLaunchersFailedRerunKeepsItsLeaves(t *testing.T) {
	f := newOnFake(t)
	old := f.leaf("up")
	var leaves []*fake.Proc
	exe := f.prog("up", func(p *fake.Proc) { leaves = append(leaves, f.leaf("up")); p.Exit(1) })
	sf := f.start(core.Job{Name: "up", Exe: exe, Argv: []core.Word{core.Text("up")}, Ready: core.ProbeNone{}, Leaves: true, Converges: true}, 5, true)
	if want := (core.Cause{Kind: core.KindJob, Line: "up exited 1"}); sf.Cause != want {
		t.Errorf("start failed %+v, want %+v", sf.Cause, want)
	}
	if old.Alive() || len(leaves) != 2 || leaves[0].Alive() || !leaves[1].Alive() {
		t.Errorf("the first run's leaves outlived the stop before the rerun, or the rerun's did not survive it")
	}
	if want := []string{"k2345/up TERM 10s"}; !slices.Equal(f.p.Kills(), want) {
		t.Errorf("kills %q, want %q", f.p.Kills(), want)
	}
}

// A stop hook that overruns its Within is KILLed, and the stop goes on; a
// KILL of it that fails is a failed stop.
func TestAStopHookThatOverrunsIsKilledAndTheStopGoesOn(t *testing.T) {
	for _, killFails := range []bool{false, true} {
		f := newOnFake(t)
		if killFails {
			f.p.FailKills(func(_ core.Key, step string, _ core.CallID) error {
				if step == "web.stop" {
					return errors.New("1 process survives SIGKILL")
				}
				return nil
			})
		}
		hook := f.prog("hook", nil)
		web := core.Proc{Name: "web", Stop: core.Hook{Argv: []core.Word{core.Text(string(hook))}, Within: 1}}
		t0 := time.Now()
		in := f.m.Stop(core.StopStep{ID: lease, Key: key, Step: web, Mark: core.LeaseMark{ID: lease, Step: "web"}, Cwd: f.root})
		if took := time.Since(t0); took < time.Second {
			t.Errorf("the stop took %v, less than the hook's bound", took)
		}
		if want := []string{"k2345/web.stop KILL 0s", "k2345/web TERM 10s"}; !slices.Equal(f.p.Kills(), want) {
			t.Errorf("kill fails %v: kills %q, want %q", killFails, f.p.Kills(), want)
		}
		err := in.(core.Stopped).Err
		if (err != nil) != killFails || killFails && (err.Kind != core.KindStopFailed || err.Line != "stop hook: 1 process survives SIGKILL") {
			t.Errorf("kill fails %v: stopped %+v", killFails, err)
		}
	}
}

// cutKind is a kind whose template's start fails with its own cause and
// tail.
type cutKind struct{ kind.Kind }

func (cutKind) Name() string { return "cut" }
func (cutKind) StartTemplate(context.Context, core.Key, core.Template, []string) (core.Cloned, *kind.Failed) {
	return core.Cloned{}, &kind.Failed{Cause: core.Cause{Kind: core.KindNotReady, Line: "build cut"}, Tail: []string{"initdb: cut"}}
}
func (cutKind) StopTemplate(core.Key, core.Template) error { return nil }

// A kind's failed start is the core's as the kind gave it, cause and tail;
// the machine kills nothing of it.
func TestAKindsFailedStartIsAsTheKindGaveIt(t *testing.T) {
	f := newOnFake(t, cutKind{})
	sf := f.start(core.Template{Name: "template", Kind: "cut"}, 5, false)
	if want := (core.Cause{Kind: core.KindNotReady, Line: "build cut"}); sf.Cause != want || !slices.Equal(sf.Tail, []string{"initdb: cut"}) {
		t.Errorf("start failed %+v, tail %q", sf.Cause, sf.Tail)
	}
	if len(f.p.Kills()) > 0 {
		t.Errorf("kills %q, want none", f.p.Kills())
	}
}
