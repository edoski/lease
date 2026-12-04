package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

var errEngine = errors.New("engine refused")

// stuckKind is a kind whose objects' stops and destroys fail, as an engine
// that is down or times out does; nothing else of it is called.
type stuckKind struct{ kind.Kind }

func (stuckKind) Name() string       { return "stuck" }
func (stuckKind) DriverName() string { return "fake" }
func (stuckKind) StartObject(context.Context, core.Key, core.LeaseMark, []byte) (core.ObjectUp, *kind.Failed) {
	panic("started")
}
func (stuckKind) StopObject(context.Context, core.Key, core.LeaseMark) error    { return errEngine }
func (stuckKind) DestroyObject(context.Context, core.Key, core.LeaseMark) error { return errEngine }
func (stuckKind) DestroyLease(context.Context, core.Key, core.LeaseID) error    { return errEngine }
func (stuckKind) Leftovers(_ context.Context, in world.Leftovers) (world.Leftovers, error) {
	return in, nil
}

// registry registers ks, or fails the test.
func registry(t *testing.T, ks ...kind.Kind) *kind.Registry {
	t.Helper()
	r, err := kind.New(ks...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// killsAll is a platform whose kills succeed; nothing else of it is called.
type killsAll struct{ platform.Platform }

func (killsAll) Kill(core.Key, string, core.Signal, time.Duration) error { return nil }

// An object stop or destroy that fails is a failed stop: the core then
// keeps the object as one that may still run (§2.2), and the lease folder,
// with plan.json, stays for the retry.
func TestAFailedObjectStopIsAFailedStop(t *testing.T) {
	root := t.TempDir()
	m := New(Deps{Root: core.AbsPath(root), Platform: killsAll{}, Kinds: registry(t, stuckKind{})})
	mark := core.LeaseMark{ID: "dev-k2345", Step: "ctr"}
	obj := core.Object{Name: "ctr", Driver: "fake"}
	if in := m.Stop(core.StopStep{ID: mark.ID, Key: "k2345", Step: obj, Mark: mark}); !engineRefused(in.(core.Stopped).Err) {
		t.Fatalf("stop = %#v, want the engine's error as a failed stop", in)
	}
	if in := m.Delete(core.DeleteStep{ID: mark.ID, Key: "k2345", Step: obj, Mark: mark}); !engineRefused(in.(core.Deleted).Err) {
		t.Fatalf("delete = %#v, want the engine's error as a failed stop", in)
	}
	plan := filepath.Join(root, "k2345", "plan.json")
	if err := os.MkdirAll(filepath.Dir(plan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if in := m.Remove(core.RemoveLease{ID: mark.ID, Key: "k2345"}); !engineRefused(in.(core.Removed).Err) {
		t.Fatalf("remove = %#v, want the engine's error as a failed stop", in)
	}
	if _, err := os.Stat(plan); err != nil {
		t.Fatalf("plan.json went with an object still there: %v", err)
	}
}

// engineRefused: c is a failed stop whose line is the engine's error.
func engineRefused(c *core.Cause) bool {
	return c != nil && c.Kind == core.KindStopFailed && strings.Contains(c.Line, errEngine.Error())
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
	m := New(Deps{Root: core.AbsPath(root), Platform: killFails{t: t}})
	exe := core.AbsPath("/bin/sleep")
	web := core.Proc{Name: "web", Exe: exe, Argv: []core.Word{core.Text("sleep"), core.Text("60")}, Ready: core.ProbeNone{}}
	in := m.Start(core.StartStep{ID: "dev-k2345", Key: "k2345", Index: 1, Step: web, Cwd: core.AbsPath(root), Within: 5, Restart: true})
	if f, ok := in.(core.StartFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("proc restart = %#v, want StartFailed{stop-failed}", in)
	}
	up := core.Job{Name: "up", Exe: exe, Argv: []core.Word{core.Text("sleep"), core.Text("0")}, Ready: core.ProbeNone{}}
	in = m.Start(core.StartStep{ID: "dev-k2345", Key: "k2345", Index: 2, Step: up, Cwd: core.AbsPath(root), Within: 5, Restart: true})
	if f, ok := in.(core.StartFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("job restart = %#v, want StartFailed{stop-failed}", in)
	}
	in = m.StartAdded(core.StartAdded{ID: "dev-k2345", Key: "k2345", Name: "svc", Proc: web})
	if f, ok := in.(core.AddedFailed); !ok || f.Cause.Kind != core.KindStopFailed {
		t.Fatalf("added start = %#v, want AddedFailed{stop-failed}", in)
	}
}

// callKillFails is a platform whose call kills fail, finding one process
// that survives KILL, and whose membership read fails, as a refused signal
// or a failed process scan does; it keeps each call kill's groups and
// counts the exec step's kills.
type callKillFails struct {
	platform.Platform
	groups []platform.Groups
	kills  int
}

var survivor = core.ProcHandle{Pid: 4100, StartUs: 7}

func (k *callKillFails) KillCall(_ core.CallID, g platform.Groups, _ core.Signal, _ time.Duration) ([]platform.Member, error) {
	k.groups = append(k.groups, g)
	return []platform.Member{{H: survivor, Name: "hidden"}}, errors.New("1 process survives KILL")
}

func (*callKillFails) Members(core.Key) ([]platform.Member, error) {
	return nil, errors.New("the process table could not be read")
}

func (k *callKillFails) Kill(core.Key, string, core.Signal, time.Duration) error {
	k.kills++
	return errors.New("the process table could not be read")
}

// A call's stop whose kill fails keeps the folders that record its process
// groups: the core keeps the call stuck and retries, and the retry must
// find the groups again, since they catch what no mark names (on macOS a
// process whose environment is hidden), but take from them only what the
// first stop found. And the exec step's kill runs even when its
// membership read fails.
func TestAFailedCallStopKeepsItsGroups(t *testing.T) {
	root := t.TempDir()
	p := &callKillFails{}
	m := New(Deps{Root: core.AbsPath(root), Platform: p})
	e := core.StopCall{Call: "c1234567", Exec: "dev-k2345", Key: "k2345"}
	dirs := []string{string(core.CallTmpDir(core.AbsPath(root), e.Call)), string(core.TmpDir(core.AbsPath(root), e.Key, core.ExecStep(e.Call)))}
	for i, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writePgid(dir, core.ProcHandle{Pid: 4000 + i, StartUs: 1})
	}
	in, _ := m.StopCall(e)
	if in.(core.CallStopped).Err == nil {
		t.Fatal("a call stop whose kill failed reported no failure")
	}
	for _, dir := range dirs {
		if _, ok := readPgid(dir); !ok {
			t.Errorf("%s: the group record went with its kill failed", dir)
		}
	}
	if p.kills != 1 {
		t.Errorf("the exec step was killed %d times with its membership unread, want 1", p.kills)
	}
	m.StopCall(e)
	m.StopCall(e)
	first := platform.Groups{Leaders: []core.ProcHandle{{Pid: 4000, StartUs: 1}, {Pid: 4001, StartUs: 1}}}
	retry := first
	retry.Retry, retry.Seen = true, []core.ProcHandle{survivor}
	if want := []platform.Groups{first, retry, retry}; !reflect.DeepEqual(p.groups, want) {
		t.Errorf("the stops' groups were %+v, want %+v", p.groups, want)
	}
}
