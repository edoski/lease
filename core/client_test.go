package core

import (
	"reflect"
	"slices"
	"testing"
)

var testOwner, _ = ParseOwner("t3:thread/x")

var login = []EnvVar{{"HOME", Text("/Users/edo")}, {"USER", Text("edo")}, {"LANG", Text("en_US.UTF-8")}}

// launcherPlan is a sandbox's: a launcher job that serves the web port.
func launcherPlan(converges bool) FrozenPlan {
	return FrozenPlan{
		Root: "/l", PATH: "/usr/bin", Login: login, Resolved: map[string]string{},
		Steps: []Step{
			Dir{Name: "scratch", Class: Scratch}, Dir{Name: "home", Class: Data}, Port{Name: "web"},
			Job{Name: "up", Exe: "/usr/bin/up", Argv: []Word{Text("/usr/bin/up")}, Leaves: true, Converges: converges,
				Stop: Hook{Argv: []Word{Text("/usr/bin/down")}, Within: 60}, Ready: ProbeTCP{Port: "web"}, ReadyWithin: 60},
		},
		Env:     []EnvVar{{"XDG_STATE_HOME", MustWord("${dir.home}/state")}},
		Exports: []Export{{Key: "url", Value: MustWord("http://127.0.0.1:${port.web}")}},
	}
}

// pgPlan is what a pg kind lowers to: one cluster serving its port.
func pgPlan() FrozenPlan {
	return FrozenPlan{
		Root: "/l", PATH: "/usr/bin", Resolved: map[string]string{"major": "17"},
		Steps: []Step{
			Dir{Name: "scratch", Class: Scratch}, Port{Name: "pg"},
			Proc{Name: "postgres", Exe: "/opt/pg/bin/postgres", Argv: []Word{Text("/opt/pg/bin/postgres")}, Ready: ProbeTCP{Port: "pg"}, ReadyWithin: 60, StopSignal: "INT"},
		},
		Exports: []Export{{Key: "url", Value: MustWord("postgres://127.0.0.1:${port.pg}/db")}},
	}
}

func pgNeed(params string) Need {
	return Need{Name: "db", Of: NeedKind{Kind: "pg", Params: []byte(params)}}
}

// lowerPG lowers a pg need as a kind does, counting its lowerings.
func lowerPG(n *int) func(Lower) Lowered {
	return func(e Lower) Lowered {
		*n++
		return Lowered{ID: e.ID, For: e.For, Ident: "pg " + string(e.Need.Of.(NeedKind).Params), Plan: pgPlan(), Key: "kpg01"}
	}
}

func replyTo(effs []Effect, req ReqID) *Reply {
	for _, e := range effs {
		if r, ok := e.(Reply); ok && r.Req == req {
			return &r
		}
	}
	return nil
}

// readyLauncher drives a fresh launcher lease to Ready.
func readyLauncher(t *testing.T, converges bool) (*State, *Lease) {
	t.Helper()
	s := NewState()
	drive(t, s, Get{Req: 1, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(converges), Key: "k2345"})
	l := s.Leases["dev-k2345"]
	if _, ready := l.State.(Ready); !ready {
		t.Fatalf("launcher lease is %#v, want ready", l.State)
	}
	return s, l
}

func need(l *Lease, req ReqID, n Need) Client {
	return Client{Req: req, Peer: LeaseMark{l.ID, "up"}, PeerOK: true, Method: ClientNeed{Need: n}}
}

// A client's need makes one child lease, <parent>.<name>, held by the
// parent and answered with its exports once ready. The same name and need
// give the same child; other params are a conflict (§5.4).
func TestClientNeedGivesOneHeldChild(t *testing.T) {
	s, l := readyLauncher(t, true)
	lowerings := 0
	rep := replyTo(driveLowering(t, s, need(l, 2, pgNeed(`{"major":"17"}`)), lowerPG(&lowerings)), 2)
	if rep == nil || rep.Refusal != nil {
		t.Fatalf("need replied %+v", rep)
	}
	c := s.Leases[rep.Lease]
	if c == nil || c.Name != "dev.db" || c.Owner != l.Owner {
		t.Fatalf("need answered for %q, want the child dev.db", rep.Lease)
	}
	if _, held := c.Holds[HeldByLease{l.ID}]; !held {
		t.Fatalf("child holds %v, want the parent's", c.Holds)
	}
	want := []EnvVar{{"LEASE", Text(string(c.ID))}, {"url", Text("postgres://127.0.0.1:20001/db")}}
	if !reflect.DeepEqual(rep.Exports, want) {
		t.Fatalf("need exports %v, want %v", rep.Exports, want)
	}

	again := replyTo(driveLowering(t, s, need(l, 3, pgNeed(`{"major":"17"}`)), lowerPG(&lowerings)), 3)
	if again == nil || again.Refusal != nil || again.Lease != c.ID || len(s.Leases) != 2 || lowerings != 1 {
		t.Fatalf("the same need again replied %+v with %d leases after %d lowerings, want %s lowered once", again, len(s.Leases), lowerings, c.ID)
	}

	other := replyTo(driveLowering(t, s, need(l, 4, pgNeed(`{"major":"18"}`)), lowerPG(&lowerings)), 4)
	if other == nil || other.Refusal == nil || other.Refusal.Class != ClassConflict {
		t.Fatalf("a need with other params replied %+v, want a conflict", other)
	}
	port := replyTo(driveLowering(t, s, Client{Req: 5, Peer: LeaseMark{l.ID, "up"}, PeerOK: true, Method: ClientPort{Name: "db"}}, nil), 5)
	if port == nil || port.Refusal == nil || port.Refusal.Class != ClassConflict {
		t.Fatalf("a port under a need's name replied %+v, want a refusal", port)
	}
}

// A need its kind cannot lower is refused as the lowering refused it.
// Nothing is kept, so the next need lowers again.
func TestClientNeedLoweringErrors(t *testing.T) {
	for _, kind := range []Class{ClassUnsatisfiable, ClassStartFailed} {
		s, l := readyLauncher(t, true)
		fail := func(e Lower) Lowered {
			return Lowered{ID: e.ID, For: e.For, Err: Refuse(kind, "pg major 18 is not installed")}
		}
		rep := replyTo(driveLowering(t, s, need(l, 2, pgNeed(`{"major":"18"}`)), fail), 2)
		if rep == nil || rep.Refusal == nil || rep.Refusal.Class != kind || rep.Refusal.Lease != l.ID {
			t.Errorf("%s: need replied %+v, want a refusal of %s", kind, rep, l.ID)
		}
		if _, kept := l.Added["db"]; kept || len(s.Leases) != 1 {
			t.Errorf("%s: a refused need kept %v and %d leases", kind, l.Added, len(s.Leases))
		}
		lowerings := 0
		if rep := replyTo(driveLowering(t, s, need(l, 3, pgNeed(`{"major":"17"}`)), lowerPG(&lowerings)), 3); rep == nil || rep.Refusal != nil {
			t.Errorf("%s: a need after a refused one replied %+v", kind, rep)
		}
	}
}

// Releasing a need lets the child go: deleted when nothing else holds it,
// kept for its other holder otherwise.
func TestReleaseOfANeed(t *testing.T) {
	for _, shared := range []bool{false, true} {
		s, l := readyLauncher(t, true)
		lowerings := 0
		rep := replyTo(driveLowering(t, s, need(l, 2, pgNeed(`{}`)), lowerPG(&lowerings)), 2)
		c := s.Leases[rep.Lease]
		if shared {
			other, _ := ParseOwner("t3:thread/y")
			drive(t, s, Use{Req: 3, Caller: other, ID: c.ID})
		}
		rel := replyTo(drive(t, s, Client{Req: 4, Peer: LeaseMark{l.ID, "up"}, PeerOK: true, Method: ClientRelease{Name: "db"}}), 4)
		if rel == nil || rel.Refusal != nil {
			t.Fatalf("release replied %+v", rel)
		}
		if _, kept := l.Added["db"]; kept {
			t.Fatal("the released need is still added")
		}
		if _, held := c.Holds[HeldByLease{l.ID}]; held {
			t.Fatal("the child is still held by its released parent")
		}
		if isDeleting(c) == shared {
			t.Fatalf("shared=%v: the released child is %#v", shared, c.State)
		}
	}
}

// Deleting a lease deletes the children its client needed and its need
// steps made, since they live only for it; a child someone else holds stays
// (found by E3: test-db's child stayed ready 39 minutes after its parent's rm).
func TestDeletingAParentDeletesItsNeeds(t *testing.T) {
	needStep := FrozenPlan{Root: "/l", PATH: "/usr/bin", Steps: []Step{pgNeed(`{}`)}}
	for _, step := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			s, l := readyLauncher(t, true)
			lowerings := 0
			parent, child := l, LeaseID("")
			if step {
				rep := replyTo(driveLowering(t, s, Get{Req: 2, Owner: testOwner, Caller: testOwner, Name: "test-db", Ident: "test-db", Plan: needStep, Key: "k3456"}, lowerPG(&lowerings)), 2)
				if rep == nil || rep.Refusal != nil {
					t.Fatalf("get of a need step replied %+v", rep)
				}
				parent = s.Leases[rep.Lease]
				child = parent.Runs[0].(NeedHeld).ID
			} else {
				child = replyTo(driveLowering(t, s, need(l, 2, pgNeed(`{}`)), lowerPG(&lowerings)), 2).Lease
			}
			c := s.Leases[child]
			if shared {
				other, _ := ParseOwner("t3:thread/y")
				drive(t, s, Use{Req: 3, Caller: other, ID: c.ID})
			}
			if rm := replyTo(Reduce(s, Rm{Req: 4, Caller: testOwner, ID: parent.ID}), 4); rm == nil || rm.Refusal != nil {
				t.Fatalf("rm replied %+v", rm)
			}
			if _, held := c.Holds[HeldByLease{parent.ID}]; held {
				t.Errorf("step=%v shared=%v: the child is still held by its deleted parent", step, shared)
			}
			if isDeleting(c) == shared {
				t.Errorf("step=%v shared=%v: the parent is deleted and its child is %#v", step, shared, c.State)
			}
		}
	}
}

// A failed listener check of a ready lease leaves its launcher down: the
// next use reruns it, its stop hook first unless it converges, rather than
// resume a lease whose steps all read up (§2.2, P3).
func TestFailedCheckRerunsTheLauncher(t *testing.T) {
	for _, converges := range []bool{false, true} {
		s, l := readyLauncher(t, converges)
		Reduce(s, Get{Req: 2, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(converges), Key: "kxxxx"})
		effs := Reduce(s, Checked{ID: l.ID, Listeners: []Listener{{Port: 20000}}})
		if rep := replyTo(effs, 2); rep == nil || rep.Refusal == nil || rep.Refusal.Class != ClassForeign {
			t.Fatalf("a failed check replied %+v", rep)
		}
		var rerun *StartStep
		for _, e := range drive(t, s, Get{Req: 3, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(converges), Key: "kxxxx"}) {
			if st, ok := e.(StartStep); ok && st.Step.StepName() == "up" {
				rerun = &st
			}
		}
		if rerun == nil || !rerun.Restart || rerun.Hook == converges {
			t.Fatalf("converges=%v: the use after a failed check started the launcher as %+v", converges, rerun)
		}
	}
}

// A need step whose kind cannot give what was asked answers its waiters
// as unsatisfiable, with the kind's next command, not a failed start.
func TestUnsatisfiableNeedStepAnswersUnsatisfiable(t *testing.T) {
	plan := FrozenPlan{Root: "/l", PATH: "/usr/bin", Steps: []Step{Dir{Name: "scratch", Class: Scratch}, pgNeed(`{"major":"18"}`)}}
	s := NewState()
	mismatch := func(e Lower) Lowered {
		return Lowered{ID: e.ID, For: e.For, Err: &Refusal{Class: ClassUnsatisfiable, Cause: "pg major=18: this machine's packages give 17", Next: "lease get pg major=17"}}
	}
	rep := replyTo(driveLowering(t, s, Get{Req: 1, Owner: testOwner, Caller: testOwner, Name: "app", Ident: "app", Plan: plan, Key: "k2345"}, mismatch), 1)
	want := "unsatisfiable: app-k2345: db pg major=18: this machine's packages give 17; next: lease get pg major=17"
	if rep == nil || rep.Refusal == nil || rep.Refusal.Error() != want {
		t.Fatalf("get replied %+v, want %q", rep, want)
	}
}

// Every step and every exec command gets the caller's login variables right
// after PATH, and an exec's command also gets the recipe's env, expanded.
func TestLoginAndRecipeEnv(t *testing.T) {
	s := NewState()
	var up []EnvVar
	for _, e := range drive(t, s, Get{Req: 1, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"}) {
		if st, ok := e.(StartStep); ok && st.Step.StepName() == "up" {
			up = st.Env
		}
	}
	if !reflect.DeepEqual(up[1:1+len(login)], login) || up[0].Key != "PATH" || up[len(up)-1].Key != "TMPDIR" {
		t.Fatalf("the launcher's env is %v", up)
	}

	var exec *StartExec
	for _, e := range drive(t, s, Open{Req: 2, Call: Call{ID: "200@1", CLI: ProcHandle{Pid: 200, StartUs: 1}, Owner: testOwner, Exec: "dev-k2345"}}) {
		if x, ok := e.(StartExec); ok {
			exec = &x
		}
	}
	if exec == nil {
		t.Fatal("exec started no command")
	}
	if !reflect.DeepEqual(exec.Env[1:1+len(login)], login) {
		t.Fatalf("the exec's env %v lacks the login after PATH", exec.Env)
	}
	if !slices.ContainsFunc(exec.Env, func(e EnvVar) bool { return reflect.DeepEqual(e, EnvVar{"XDG_STATE_HOME", Text("/l/home/state")}) }) {
		t.Fatalf("the exec's env %v lacks the recipe's, expanded", exec.Env)
	}
}

// Freeze keeps the recipe's env, needs' templates included, and the
// caller's login variables in the plan.
func TestFreezeKeepsEnvAndLogin(t *testing.T) {
	f, err := ParseRecipes([]byte(`lease = 1
[recipe.dev]
dirs = ["home"]
needs = { db = { use = "pg", major = "17" } }
env = { XDG_STATE_HOME = "${dir.home}", SRC = "${checkout}", DATABASE_URL = "${need.db.url}" }
[[recipe.dev.step]]
proc = "web"
run = ["web"]
`))
	if err != nil {
		t.Fatal(err)
	}
	in := freezeInput("dev", f)
	in.Login = login
	plan, _, err := f.Freeze(in)
	if err != nil {
		t.Fatal(err)
	}
	want := []EnvVar{{"DATABASE_URL", MustWord("${need.db.url}")}, {"SRC", Text("/src/app")}, {"XDG_STATE_HOME", MustWord("${dir.home}")}}
	if !reflect.DeepEqual(plan.Env, want) || !reflect.DeepEqual(plan.Login, login) {
		t.Fatalf("plan env %v, login %v", plan.Env, plan.Login)
	}
}

func TestParseProbe(t *testing.T) {
	cases := map[string]Probe{
		"":                ProbeNone{},
		"tcp:web":         ProbeTCP{Port: "web"},
		"http:web/health": ProbeHTTP{Port: "web", Path: "/health"},
		"http:8080":       ProbeHTTP{Port: "8080", Path: "/"},
	}
	for in, want := range cases {
		if got, err := ParseProbe(in); err != nil || got != want {
			t.Errorf("%q: %#v, %v", in, got, err)
		}
	}
	if got, err := ParseProbe("cmd:pg_isready -q"); err != nil || !reflect.DeepEqual(got.(ProbeCmd).Argv, Texts("pg_isready", "-q")) {
		t.Errorf("cmd: %#v, %v", got, err)
	}
	for _, bad := range []string{"tcp:", "cmd:", "udp:53", "web"} {
		if _, err := ParseProbe(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// A client that asks again while its need is lowering, as a launcher that
// retries after a lost connection does, gets the same child (§5.4: every
// method is idempotent by name).
func TestClientNeedAskedAgainWhileLowering(t *testing.T) {
	s, l := readyLauncher(t, true)
	var lowers []Lower
	for req := ReqID(2); req <= 3; req++ {
		for _, e := range Reduce(s, need(l, req, pgNeed(`{}`))) {
			if lo, ok := e.(Lower); ok {
				lowers = append(lowers, lo)
			}
		}
	}
	lowerings := 0
	var effs []Effect
	for _, lo := range lowers {
		effs = append(effs, driveLowering(t, s, lowerPG(&lowerings)(lo), nil)...)
	}
	a, b := replyTo(effs, 2), replyTo(effs, 3)
	if a == nil || b == nil || a.Refusal != nil || b.Refusal != nil || a.Lease != b.Lease {
		t.Fatalf("two asks of one need replied %+v and %+v", a, b)
	}
}

// A launcher asks for its need during its own start, so the need's lowering
// runs on the lease's client queue, never behind that start; a need step's
// stays on the step queue (found by the simulation, seed 62 with a client
// need action: the launcher's need waited out its --max).
func TestClientNeedLowersOnTheClientQueue(t *testing.T) {
	if q := QueueOf(Lower{ID: "dev-k2345", For: ForAdded{Name: "db", Req: 2}}); q != (Queue{Lease: "dev-k2345", Client: true}) {
		t.Fatalf("a client's need lowers on %+v", q)
	}
	if q := QueueOf(Lower{ID: "dev-k2345", For: ForStep{1}}); q != (Queue{Lease: "dev-k2345"}) {
		t.Fatalf("a need step lowers on %+v", q)
	}
}

// A client-spawned proc that dies marks its launcher stale, so the next use
// reruns the launcher, which spawns it again, and stops none of its live
// siblings (found by G1 on gtm: a killed api stack took server and web with it).
func TestADeadSpawnedProcRerunsItsLauncherAndKeepsItsSiblings(t *testing.T) {
	s, l := readyLauncher(t, true)
	spawn := func(req ReqID, name string, pid int) {
		effs := Reduce(s, Client{Req: req, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
			Method: ClientSpawn{Proc: Proc{Name: name, Exe: AbsPath("/usr/bin/" + name), Argv: []Word{Text("/usr/bin/" + name)}}}})
		if !slices.ContainsFunc(effs, func(e Effect) bool { _, ok := e.(StartAdded); return ok }) {
			t.Fatalf("spawn of %s emitted %v, want a StartAdded", name, effs)
		}
		Reduce(s, AddedUp{ID: l.ID, Name: name, Run: ProcUp{H: ProcHandle{Pid: pid, StartUs: 1}}})
	}
	spawn(2, "api", 500)
	spawn(3, "worker", 501)

	Reduce(s, Exited{ID: l.ID, Step: "api", H: ProcHandle{Pid: 500, StartUs: 1}, Exit: ExitInfo{Code: 1}})
	if _, degraded := l.State.(Degraded); !degraded {
		t.Fatalf("after a spawned proc died the lease is %#v, want degraded", l.State)
	}

	effs := drive(t, s, Get{Req: 4, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"})
	reran := slices.ContainsFunc(effs, func(e Effect) bool {
		st, ok := e.(StartStep)
		return ok && st.Step.StepName() == "up"
	})
	if !reran {
		t.Errorf("the next get did not rerun the launcher: %v", effs)
	}
	for _, e := range effs {
		if stop, ok := e.(StopAdded); ok && stop.Name == "worker" {
			t.Errorf("the next get stopped the live sibling worker: %+v", stop)
		}
	}
	if rep := replyTo(effs, 4); rep == nil || rep.Refusal != nil {
		t.Errorf("the next get replied %+v, want OK", rep)
	}
}

// A released proc's exit is the one its release asked for: when it reaches
// the core before the release's stop completes, the lease stays ready and its
// launcher live (found by E3: eve's `restart web` degraded the lease 1 time
// in 2, and the next get reran the launcher).
func TestAReleasedProcsExitBeforeItsStopKeepsTheLeaseReady(t *testing.T) {
	s, l := readyLauncher(t, true)
	api := ProcHandle{Pid: 500, StartUs: 1}
	Reduce(s, Client{Req: 2, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
		Method: ClientSpawn{Proc: Proc{Name: "api", Exe: "/usr/bin/api", Argv: []Word{Text("/usr/bin/api")}}}})
	Reduce(s, AddedUp{ID: l.ID, Name: "api", Run: ProcUp{H: api}})

	effs := Reduce(s, Client{Req: 3, Peer: LeaseMark{l.ID, "up"}, PeerOK: true, Method: ClientRelease{Name: "api"}})
	if !slices.ContainsFunc(effs, func(e Effect) bool { st, ok := e.(StopAdded); return ok && st.Release }) {
		t.Fatalf("release emitted %v, want a release's StopAdded", effs)
	}
	Reduce(s, Exited{ID: l.ID, Step: "api", H: api, Exit: ExitInfo{Code: 143}})
	if _, ready := l.State.(Ready); !ready {
		t.Fatalf("the released proc's exit left the lease %#v, want ready", l.State)
	}
	if rel := replyTo(Reduce(s, AddedStopped{ID: l.ID, Name: "api"}), 3); rel == nil || rel.Refusal != nil {
		t.Fatalf("release replied %+v", rel)
	}
	if _, kept := l.Added["api"]; kept {
		t.Fatal("the released proc is still added")
	}
	effs = drive(t, s, Get{Req: 4, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"})
	if slices.ContainsFunc(effs, func(e Effect) bool { _, ok := e.(StartStep); return ok }) {
		t.Errorf("the get after a release restarted a step: %v", effs)
	}
	if rep := replyTo(effs, 4); rep == nil || rep.Refusal != nil {
		t.Errorf("the get after a release replied %+v, want OK", rep)
	}
}

// A spawn under a name that holds a port or a need is a conflict, as a port
// under a proc's name is; replacing the entry would leak its claim (found by G1).
func TestASpawnOverAnotherKindOfNameIsAConflict(t *testing.T) {
	s, l := readyLauncher(t, true)
	port := replyTo(Reduce(s, Client{Req: 2, Peer: LeaseMark{l.ID, "up"}, PeerOK: true, Method: ClientPort{Name: "api"}}), 2)
	if port == nil || port.Refusal != nil {
		t.Fatalf("port replied %+v", port)
	}
	effs := Reduce(s, Client{Req: 3, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
		Method: ClientSpawn{Proc: Proc{Name: "api", Exe: "/usr/bin/api", Argv: []Word{Text("/usr/bin/api")}}}})
	if rep := replyTo(effs, 3); rep == nil || rep.Refusal == nil || rep.Refusal.Class != ClassConflict {
		t.Errorf("a spawn over a port's name replied %+v, want a conflict", rep)
	}
	if a := l.Added["api"]; a.Run != (PortClaimed{Port: port.Ports[0]}) {
		t.Errorf("the port's entry is now %+v, want its claim kept", a)
	}
	if s.Ports[port.Ports[0]] != (ClaimedByLease{l.ID}) {
		t.Errorf("port %d is no longer claimed by %s", port.Ports[0], l.ID)
	}
}

// A client-spawned proc found dead at a daemon start marks its launcher
// stale, as its exit does at run time, so the next get reruns the launcher,
// which spawns it again, rather than serve a ready lease without it.
func TestASpawnedProcDeadAtRecoverRerunsItsLauncher(t *testing.T) {
	s, l := readyLauncher(t, true)
	api := ProcHandle{Pid: 500, StartUs: 1}
	Reduce(s, Client{Req: 2, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
		Method: ClientSpawn{Proc: Proc{Name: "api", Exe: "/usr/bin/api", Argv: []Word{Text("/usr/bin/api")}}}})
	Reduce(s, AddedUp{ID: l.ID, Name: "api", Run: ProcUp{H: api}})

	s, _ = Recover([]Lease{l.Clone()}, nil, Observed{Alive: map[ProcHandle]bool{}})
	effs := drive(t, s, Get{Req: 3, Owner: testOwner, Caller: testOwner, Name: "dev", Ident: "dev", Plan: launcherPlan(true), Key: "k2345"})
	if !slices.ContainsFunc(effs, func(e Effect) bool { st, ok := e.(StartStep); return ok && st.Step.StepName() == "up" }) {
		t.Errorf("the get after a daemon start found api dead and did not rerun the launcher: %v", effs)
	}
}

// A client's stop_signal is checked as a recipe's is: a signal the platform
// cannot send is refused at spawn, so a step is never left unstoppable (the
// audit of 3 Dec reproduced "BOGUS" reaching StartAdded).
func TestSpawnRefusesAnUnknownStopSignal(t *testing.T) {
	for _, sig := range []Signal{"BOGUS", "USR1", "KILL", "term"} {
		s, l := readyLauncher(t, true)
		effs := Reduce(s, Client{Req: 2, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
			Method: ClientSpawn{Proc: Proc{Name: "api", Exe: "/usr/bin/api", Argv: []Word{Text("/usr/bin/api")}, StopSignal: sig}}})
		if slices.ContainsFunc(effs, func(e Effect) bool { _, ok := e.(StartAdded); return ok }) {
			t.Errorf("stop_signal %q: spawn started the proc", sig)
		}
		if r := replyTo(effs, 2); r == nil || r.Refusal == nil || r.Refusal.Class != ClassRefused {
			t.Errorf("stop_signal %q: reply %+v, want a refusal", sig, r)
		}
	}
	for _, sig := range []Signal{"", "TERM", "INT", "QUIT", "HUP"} {
		s, l := readyLauncher(t, true)
		effs := Reduce(s, Client{Req: 2, Peer: LeaseMark{l.ID, "up"}, PeerOK: true,
			Method: ClientSpawn{Proc: Proc{Name: "api", Exe: "/usr/bin/api", Argv: []Word{Text("/usr/bin/api")}, StopSignal: sig}}})
		if !slices.ContainsFunc(effs, func(e Effect) bool { _, ok := e.(StartAdded); return ok }) {
			t.Errorf("stop_signal %q: spawn refused, effects %v", sig, effs)
		}
	}
}

// A port the launcher's client need serves is the lease's own (I8: a lease
// it needs): the next use's check finds it in the child and stays ready, as
// the daemon's check attributes it.
func TestAClientNeedServesTheLeasesPort(t *testing.T) {
	s, l := readyLauncher(t, true)
	lowerings := 0
	c := replyTo(driveLowering(t, s, need(l, 2, pgNeed(`{}`)), lowerPG(&lowerings)), 2).Lease
	Reduce(s, Use{Req: 3, Caller: testOwner, ID: l.ID})
	effs := Reduce(s, Checked{ID: l.ID, Listeners: []Listener{{Port: 20000, Found: true, Owner: LeaseMark{ID: c, Step: "postgres"}}}})
	if rep := replyTo(effs, 3); rep == nil || rep.Refusal != nil {
		t.Fatalf("a use whose port the client's need serves replied %+v", rep)
	}
	if _, ready := l.State.(Ready); !ready {
		t.Fatalf("the lease is %#v, want ready", l.State)
	}
}
