package daemon

import (
	"io"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
)

// recorder is a kind whose procs leave one SysV id, recorded at ready and
// reclaimed at delete.
type recorder struct {
	kind.Kind
	reclaimed []core.SysVID
}

func (*recorder) Name() string { return "rec" }
func (*recorder) AtReady(p core.Proc, _ core.AbsPath, pid int) ([]core.SysVID, error) {
	return []core.SysVID{{Kind: 'm', Key: int64(pid), ID: 7}}, nil
}
func (r *recorder) Reclaim(_ int, ids []core.SysVID) error {
	r.reclaimed = append(r.reclaimed, ids...)
	return nil
}

// spawns is a platform whose spawns run, as pid 42, and never exit.
type spawns struct{ platform.Platform }

func (spawns) Spawn(core.Key, string, platform.SpawnSpec) (core.ProcHandle, error) {
	return core.ProcHandle{Pid: 42}, nil
}
func (spawns) Watch(core.ProcHandle) <-chan core.ExitInfo              { return make(chan core.ExitInfo) }
func (spawns) Kill(core.Key, string, core.Signal, time.Duration) error { return nil }

// A proc's at-ready record and its reclaim come from the kind its step
// names, never from its name: a recipe's proc named postgres records
// nothing, and a kind's proc of any name records what its kind makes.
func TestAtReadyIsTheStepsKinds(t *testing.T) {
	rec := &recorder{}
	d := &Daemon{root: core.AbsPath(t.TempDir()), errw: io.Discard, p: spawns{}, kinds: registry(t, rec), loop: make(chan func(), 8)}
	start := func(p core.Proc) []core.SysVID {
		in := d.startStep(core.StartStep{ID: "dev-k2345", Key: "k2345", Step: p, Cwd: d.root, Within: 5})
		up, ok := in.(core.Started)
		if !ok {
			t.Fatalf("start %s = %#v", p.Name, in)
		}
		return up.Run.(core.ProcUp).SysV
	}
	sh := core.AbsPath("/bin/sh")
	if ids := start(core.Proc{Name: "postgres", Exe: sh, Argv: []core.Word{"sh"}, Ready: core.ProbeNone{}}); ids != nil {
		t.Errorf("a recipe's proc named postgres recorded %v", ids)
	}
	ids := start(core.Proc{Name: "db", Exe: sh, Argv: []core.Word{"sh"}, Ready: core.ProbeNone{}, Kind: "rec"})
	if len(ids) != 1 || ids[0].Key != 42 {
		t.Fatalf("the kind's proc recorded %v, want its one id", ids)
	}
	db := core.Proc{Name: "db", Kind: "rec"}
	if err := d.deleteStep(core.DeleteStep{ID: "dev-k2345", Key: "k2345", Step: db, Run: core.ProcUp{H: core.ProcHandle{Pid: 42}, SysV: ids}}); err != nil {
		t.Fatal(err)
	}
	if len(rec.reclaimed) != 1 {
		t.Fatalf("reclaimed %v, want the recorded id", rec.reclaimed)
	}
}
