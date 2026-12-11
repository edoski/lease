package world_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/world"
)

var owner, _ = core.ParseOwner("t3:thread/x")

func plan() core.FrozenPlan {
	return core.FrozenPlan{Root: "/l", PATH: "/usr/bin", Steps: []core.Step{
		core.Dir{Name: "scratch"},
		core.Dir{Name: "home", Class: core.Data},
		core.Port{Name: "web"},
		core.Job{Name: "up", Exe: "/usr/bin/up", Leaves: true, Converges: true, ReadyWithin: 60},
		core.Proc{Name: "web", Exe: "/usr/bin/web", Ready: core.ProbeNone{}, ReadyWithin: 60, StopSignal: "TERM"},
	}}
}

// made is a lease's record as plan.json holds it at create.
func made(key core.Key) core.Lease {
	p := plan()
	l := core.Lease{
		ID: core.LeaseID("app-" + key), Name: "app", Owner: owner, Ident: "app", Key: key, Plan: p,
		Holds: map[core.Holder]struct{}{}, Added: map[string]core.Added{}, Runs: make([]core.StepRun, len(p.Steps)), State: core.Starting{},
	}
	for i := range l.Runs {
		l.Runs[i] = core.NotYet{}
	}
	return l
}

type scan struct {
	alive map[core.ProcHandle]bool
	left  world.Leftovers
	plans map[core.Key][]byte
}

func (s scan) Same(h core.ProcHandle) bool               { return s.alive[h] }
func (s scan) Leftovers() (world.Leftovers, error)       { return s.left, nil }
func (s scan) ReadPlan(k core.Key) ([]byte, bool, error) { b, ok := s.plans[k]; return b, ok, nil }

func onlyPlan(l core.Lease, steps ...string) scan {
	return scan{
		left:  world.Leftovers{Leases: map[core.Key][]string{l.Key: steps}},
		plans: map[core.Key][]byte{l.Key: journal.EncodeLease(&l)},
	}
}

// A lease folder whose records are lost, with nothing of it running, comes
// back shed from its plan.json: nothing is stopped or destroyed until its
// owner is read Ended twice.
func TestReconcileRebuildsShed(t *testing.T) {
	l := made("abcde")
	r, err := world.Reconcile(nil, nil, onlyPlan(l))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Leases) != 1 || !slices.Equal(r.Rebuilt, []core.LeaseID{l.ID}) {
		t.Fatalf("rebuilt %v from %d leases", r.Rebuilt, len(r.Leases))
	}
	if _, shed := r.Leases[0].State.(core.Shed); !shed {
		t.Fatalf("rebuilt as %#v, want shed", r.Leases[0].State)
	}
	_, effs := core.Recover(r.Leases, r.Calls, r.Observed)
	for _, e := range effs {
		switch e.(type) {
		case core.StopStep, core.DeleteStep, core.RemoveLease, core.StartStep:
			t.Fatalf("a rebuilt shed lease got %T at start", e)
		default:
		}
	}
}

// What still runs of a lease whose records are lost is stopped, launcher
// and proc both, hook first, before the lease rests shed.
func TestReconcileStopsWhatRunsThenSheds(t *testing.T) {
	l := made("abcde")
	r, err := world.Reconcile(nil, nil, onlyPlan(l, "up", "web"))
	if err != nil {
		t.Fatal(err)
	}
	if st, ok := r.Leases[0].State.(core.Shedding); !ok || st.Next != 4 {
		t.Fatalf("rebuilt as %#v, want shedding from web (4)", r.Leases[0].State)
	}
	s, effs := core.Recover(r.Leases, r.Calls, r.Observed)
	var stopped []int
	for len(effs) > 0 {
		var next []core.Effect
		for _, e := range effs {
			if stop, ok := e.(core.StopStep); ok {
				stopped = append(stopped, stop.Index)
				next = append(next, core.Reduce(s, core.Stopped{ID: stop.ID, Index: stop.Index})...)
			}
		}
		effs = next
	}
	if !slices.Equal(stopped, []int{4, 3}) {
		t.Fatalf("stopped steps %v, want web then up", stopped)
	}
	if _, shed := s.Leases[l.ID].State.(core.Shed); !shed {
		t.Fatalf("after its stops the lease is %#v, want shed", s.Leases[l.ID].State)
	}
}

// A folder with no record and no plan.json is a stray: reported, and named
// carried when a live process or object still carries its mark, so the
// daemon never removes it. A call whose record is lost is rebuilt from its id, so its
// leftovers are stopped once its CLI is gone.
func TestReconcileStraysAndMarkedCalls(t *testing.T) {
	sc := scan{left: world.Leftovers{Leases: map[core.Key][]string{"zzzzz": nil, "yyyyy": {"web"}}, Calls: []core.CallID{"4242@17", "bad"}}}
	r, err := world.Reconcile(nil, nil, sc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Strays, []core.Key{"yyyyy", "zzzzz"}) || !slices.Equal(r.Carried, []core.Key{"yyyyy"}) || len(r.Leases) != 0 {
		t.Fatalf("strays %v, carried %v, leases %d", r.Strays, r.Carried, len(r.Leases))
	}
	if len(r.Calls) != 1 || r.Calls[0].CLI != (core.ProcHandle{Pid: 4242, StartUs: 17}) || r.Observed.CLIs["4242@17"] {
		t.Fatalf("calls %+v, observed %v", r.Calls, r.Observed.CLIs)
	}
	_, effs := core.Recover(r.Leases, r.Calls, r.Observed)
	if !slices.ContainsFunc(effs, func(e core.Effect) bool { s, ok := e.(core.StopCall); return ok && s.Call == "4242@17" }) {
		t.Fatalf("the dead call's leftovers are not stopped: %#v", effs)
	}
}

// A rebuilt lease drops holds and needs that name nothing any more, and a
// port that a recorded lease claims meanwhile.
func TestReconcileDropsDanglingClaims(t *testing.T) {
	l := made("abcde")
	l.State = core.Shed{EndedSeen: 9}
	l.Holds[core.HeldByCall{ID: "1@1"}] = struct{}{}
	l.Holds[core.HeldByLease{ID: "gone-qqqqq"}] = struct{}{}
	l.Holds[core.HeldByOwner{URI: owner}] = struct{}{}
	l.Runs[2] = core.PortClaimed{Port: 20000}
	other := made("fghij")
	other.State = core.Ready{}
	other.Runs[2] = core.PortClaimed{Port: 20000}
	r, err := world.Reconcile([]core.Lease{other}, nil, onlyPlan(l))
	if err != nil {
		t.Fatal(err)
	}
	got := r.Leases[1]
	if len(got.Holds) != 1 || got.Runs[2] != (core.StepRun(core.NotYet{})) || got.State != (core.LeaseState(core.Shed{})) {
		t.Fatalf("rebuilt holds %v, port %#v, state %#v", got.Holds, got.Runs[2], got.State)
	}
}

// A rebuilt lease drops a need its client added whose child has no record,
// and keeps one whose child has.
func TestReconcileDropsDanglingAddedNeeds(t *testing.T) {
	child := made("fghij")
	child.State = core.Ready{}
	l := made("abcde")
	db := core.Need{Name: "db", Of: core.NeedKind{Kind: "pg"}}
	l.Added["db"] = core.Added{Step: db, Run: core.NeedHeld{ID: child.ID}}
	l.Added["cache"] = core.Added{Step: core.Need{Name: "cache", Of: core.NeedKind{Kind: "redis"}}, Run: core.NeedHeld{ID: "gone-qqqqq"}}
	r, err := world.Reconcile([]core.Lease{child}, nil, onlyPlan(l))
	if err != nil {
		t.Fatal(err)
	}
	got := r.Leases[1].Added
	if _, kept := got["cache"]; kept || !reflect.DeepEqual(got["db"], l.Added["db"]) {
		t.Fatalf("rebuilt added %v", got)
	}
}

// A recorded lease takes in what the scan saw: an added proc whose start was
// lost but which runs is stopped at the next shed, and an object a power loss
// stopped is started again at the next use. An unscanned lease is left as is.
func TestReconcileAdoptsMarksOfRecordedLeases(t *testing.T) {
	l := made("abcde")
	l.State = core.Ready{}
	l.Plan.Steps = append(l.Plan.Steps, core.Object{Name: "ctr", Driver: "fake"})
	l.Runs = append(l.Runs, core.ObjectUp{H: core.DriverHandle{Driver: "fake", Ref: "c1"}, Running: true})
	l.Added["svc"] = core.Added{Step: core.Proc{Name: "svc", Exe: "/usr/bin/svc"}, Run: core.NotYet{}}
	sc := scan{left: world.Leftovers{Leases: map[core.Key][]string{"abcde": {"svc"}}}}
	r, err := world.Reconcile([]core.Lease{l}, nil, sc)
	if err != nil {
		t.Fatal(err)
	}
	got := r.Leases[0]
	if got.Added["svc"].Run != core.StepRun(core.Lost{}) || got.Runs[5].(core.ObjectUp).Running {
		t.Fatalf("added svc %#v, object %#v", got.Added["svc"].Run, got.Runs[5])
	}
	if l.Added["svc"].Run != (core.StepRun(core.NotYet{})) {
		t.Fatal("reconcile changed the journal's own record")
	}
	r, _ = world.Reconcile([]core.Lease{l}, nil, scan{left: world.Leftovers{Leases: map[core.Key][]string{}}})
	if !r.Leases[0].Runs[5].(core.ObjectUp).Running {
		t.Fatal("an unscanned lease's object was marked stopped")
	}
}

type mem struct {
	recs   [][]core.Effect
	syncs  []bool
	fail   error
	events []string // append, reply and compact, in order
}

func (m *mem) Append(recs []core.Effect, sync bool) error {
	if m.fail != nil {
		return m.fail
	}
	m.recs, m.syncs = append(m.recs, recs), append(m.syncs, sync)
	m.events = append(m.events, "append")
	return nil
}

func (m *mem) CompactIfDue() error {
	m.events = append(m.events, "compact")
	return nil
}

type plans struct{ wrote []string }

func (p *plans) WritePlan(l *core.Lease) error {
	p.wrote = append(p.wrote, kind(l.State))
	return nil
}

func kind(st core.LeaseState) string {
	switch st.(type) {
	case core.Shed:
		return "shed"
	case core.Starting:
		return "starting"
	default:
		return "other"
	}
}

// machine answers every effect at once, from inside Run.
type machine struct {
	log     *mem
	replies []core.Reply
	ran     []string
	order   []string // write-order breaches
}

func (m *machine) Run(j world.Job, done func(core.Input)) {
	m.ran = append(m.ran, reflect.TypeOf(j.Effect).Name())
	// every effect follows a written record; a stop follows an fsynced one
	if n := len(m.log.recs); n == 0 || len(m.log.recs[n-1]) == 0 {
		m.order = append(m.order, m.ran[len(m.ran)-1]+" before any record")
	} else if _, stop := j.Effect.(core.StopStep); stop && !m.log.syncs[n-1] {
		m.order = append(m.order, "StopStep before its record's fsync")
	}
	switch e := j.Effect.(type) {
	case core.StartStep:
		var run core.StepRun
		switch e.Step.(type) {
		case core.Dir:
			run = core.DirMade{Path: "/l/x"}
		case core.Job:
			run = core.JobDone{}
		default:
			run = core.ProcUp{H: core.ProcHandle{Pid: 10 + e.Index, StartUs: 1}}
		}
		done(core.Started{ID: e.ID, Index: e.Index, Run: run})
	case core.StopStep:
		done(core.Stopped{ID: e.ID, Index: e.Index})
	case core.CheckListeners:
		done(core.Checked{ID: e.ID})
	default:
		panic("unexpected " + m.ran[len(m.ran)-1])
	}
}
func (m *machine) Reply(r core.Reply) {
	m.replies = append(m.replies, r)
	m.log.events = append(m.log.events, "reply")
}
func (m *machine) Ask(a core.AskOwners) {}

func get(req core.ReqID) core.Input {
	return core.Get{Req: req, Owner: owner, Caller: owner, Name: "app", Ident: "app", Plan: plan(), Key: "abcde"}
}

// plan.json is written when a lease is made and when it is shed, never on a
// ready get; a stop's record is fsynced before the stop runs.
func TestExecutorWritesPlansAtCreateAndShed(t *testing.T) {
	log, pl := &mem{}, &plans{}
	m := &machine{log: log}
	x := world.New(log, pl, m, world.Observer{})
	if err := x.Recover(nil, nil, scan{}); err != nil {
		t.Fatal(err)
	}
	if err := x.Deliver(get(1)); err != nil {
		t.Fatal(err)
	}
	if err := x.Deliver(get(2)); err != nil {
		t.Fatal(err)
	}
	if len(m.replies) != 2 || m.replies[1].Refusal != nil {
		t.Fatalf("replies %+v", m.replies)
	}
	if !slices.Equal(pl.wrote, []string{"starting"}) || slices.Contains(log.syncs, true) {
		t.Fatalf("after two gets: plans %v, fsyncs %v", pl.wrote, log.syncs)
	}
	before := len(log.syncs)
	if err := x.Deliver(core.Stop{Req: 3, Caller: owner, ID: "app-abcde"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pl.wrote, []string{"starting", "shed"}) {
		t.Fatalf("plans written %v, want at create and at shed", pl.wrote)
	}
	if !slices.Contains(log.syncs[before:], true) || !x.Idle("app-abcde") {
		t.Fatalf("the shed's fsyncs %v, idle %v", log.syncs[before:], x.Idle("app-abcde"))
	}
	if len(m.order) > 0 || !slices.Contains(m.ran, "StopStep") {
		t.Fatalf("write order: %v (ran %v)", m.order, m.ran)
	}
}

// The journal weighs a compaction once a reduction's effects are handed
// on: a reply is out before the compaction that could cost two fsyncs.
func TestExecutorCompactsAfterTheReply(t *testing.T) {
	log := &mem{}
	m := &machine{log: log}
	x := world.New(log, &plans{}, m, world.Observer{})
	if err := x.Recover(nil, nil, scan{}); err != nil {
		t.Fatal(err)
	}
	for req := range core.ReqID(3) {
		if err := x.Deliver(get(req + 1)); err != nil {
			t.Fatal(err)
		}
	}
	replies := 0
	for i, e := range log.events {
		if e != "reply" {
			continue
		}
		replies++
		if rest := log.events[i+1:]; !slices.Contains(rest, "compact") || slices.Index(rest, "append") >= 0 && slices.Index(rest, "append") < slices.Index(rest, "compact") {
			t.Fatalf("reply %d is not followed by a compaction before the next append: %v", replies, log.events)
		}
	}
	if replies != 3 {
		t.Fatalf("events %v, want three replies, each before a compaction", log.events)
	}
}

// A record that cannot be written stops the executor before any effect it
// precedes: the daemon exits and the next start replays what reached disk.
func TestExecutorStopsOnJournalError(t *testing.T) {
	log := &mem{}
	m := &machine{log: log}
	x := world.New(log, &plans{}, m, world.Observer{})
	if err := x.Recover(nil, nil, scan{}); err != nil {
		t.Fatal(err)
	}
	log.fail = errors.New("disk full")
	if err := x.Deliver(get(1)); err == nil || len(m.ran) != 0 || len(m.replies) != 0 {
		t.Fatalf("err %v, ran %v, replies %v", err, m.ran, m.replies)
	}
	if err := x.Deliver(core.Hint{}); err == nil {
		t.Fatal("the executor went on after a failed write")
	}
}

// Dirs keeps plan.json in the lease folder and lists lease and call folders.
func TestDirs(t *testing.T) {
	root := t.TempDir()
	d := world.Dirs{Root: core.AbsPath(root)}
	l := made("abcde")
	if err := d.WritePlan(&l); err != nil {
		t.Fatal(err)
	}
	b, ok, err := d.ReadPlan("abcde")
	if err != nil || !ok {
		t.Fatalf("read: %v %v", ok, err)
	}
	if got, err := journal.DecodeLease(b); err != nil || !reflect.DeepEqual(got, l) {
		t.Fatalf("plan.json gave %#v, %v", got, err)
	}
	if _, ok, _ := d.ReadPlan("fghij"); ok {
		t.Fatal("a missing plan read")
	}
	for _, p := range []string{"c/123@456", "c/junk", "tpl", "toolong"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	left, err := d.Folders()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := left.Leases["abcde"]; !ok || len(left.Leases) != 1 || !slices.Equal(left.Calls, []core.CallID{"123@456"}) {
		t.Fatalf("folders %+v", left)
	}
}

type kept struct{ wrote []core.Lease }

func (k *kept) WritePlan(l *core.Lease) error {
	k.wrote = append(k.wrote, *l)
	return nil
}

// A lease's plan.json still in lease-journal/1, which had no header, is
// rewritten in this major at start, as it reads: the release that drops
// v1's converter then reads every one. A current one is left as it is.
func TestRecoverRewritesAV1PlanJSONOnce(t *testing.T) {
	v1, v2 := made("abcde"), made("fghij")
	v1.State, v2.State = core.Shed{}, core.Shed{}
	_, old, _ := bytes.Cut(journal.EncodeLease(&v1), []byte("\n"))
	s := scan{
		left:  world.Leftovers{Leases: map[core.Key][]string{v1.Key: nil, v2.Key: nil}},
		plans: map[core.Key][]byte{v1.Key: old, v2.Key: journal.EncodeLease(&v2)},
	}
	pl := &kept{}
	x := world.New(&mem{}, pl, &machine{log: &mem{}}, world.Observer{})
	if err := x.Recover([]core.Lease{v1, v2}, nil, s); err != nil {
		t.Fatal(err)
	}
	want, err := journal.DecodeLease(old)
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.wrote) != 1 || !reflect.DeepEqual(pl.wrote[0], want) {
		t.Fatalf("plans written at start: %+v, want only the v1 one, as it reads: %+v", pl.wrote, want)
	}
}
