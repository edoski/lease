package core

import "testing"

// drive answers every step effect the way a healthy executor would, until
// nothing is left to answer, and returns the effects it saw.
func drive(t *testing.T, s *State, in Input) []Effect {
	t.Helper()
	var seen []Effect
	queue := []Input{in}
	for len(queue) > 0 {
		effs := Reduce(s, queue[0])
		queue = queue[1:]
		seen = append(seen, effs...)
		for _, e := range effs {
			switch e := e.(type) {
			case StartStep:
				var run StepRun
				switch st := e.Step.(type) {
				case Dir:
					run = DirMade{Path: AbsPath("/l/" + st.Name), Ino: uint64(e.Index + 1)}
				case Proc:
					run = ProcUp{H: ProcHandle{Pid: 100 + e.Index, StartUs: 1}}
				case Job:
					run = JobDone{}
				default:
					t.Fatalf("unexpected start of %T", st)
				}
				queue = append(queue, Started{ID: e.ID, Index: e.Index, Run: run})
			case CheckListeners:
				var ls []Listener
				for _, p := range e.Ports {
					ls = append(ls, Listener{Port: p, Found: true, Owner: LeaseMark{ID: e.ID, Step: "redis"}})
				}
				queue = append(queue, Checked{ID: e.ID, Listeners: ls})
			default:
			}
		}
	}
	return seen
}

// A proc may share its name with a dir and a port (rails: dirs, ports and a
// proc all named redis); its death still degrades the lease.
func TestExitOfAProcNamedLikeADir(t *testing.T) {
	f, err := ParseRecipes([]byte(`lease = 1
[recipe.dev]
dirs = ["redis"]
ports = ["redis"]
[[recipe.dev.step]]
proc = "redis"
run = ["redis-server", "--port", "${port.redis}", "--dir", "${dir.redis}"]
ready = "tcp:redis"
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, ident, err := f.Freeze(freezeInput("dev", f))
	if err != nil {
		t.Fatal(err)
	}
	s := NewState()
	owner, _ := ParseOwner("t3:thread/x")
	drive(t, s, Get{Req: 1, Owner: owner, Caller: owner, Name: "dev", Ident: ident, Plan: plan, Key: "k2345"})
	l := s.Leases["dev-k2345"]
	if _, ready := l.State.(Ready); !ready {
		t.Fatalf("lease is %#v, want ready", l.State)
	}
	var h ProcHandle
	for i, st := range l.Plan.Steps {
		if _, isProc := st.(Proc); isProc {
			h = l.Runs[i].(ProcUp).H
		}
	}
	Reduce(s, Exited{ID: l.ID, Step: "redis", H: h, Exit: ExitInfo{Code: 1}})
	if _, degraded := l.State.(Degraded); !degraded {
		t.Fatalf("after its proc died the lease is %#v, want degraded", l.State)
	}
}

// A daemon that dies while a shed waits on a job's input rerun leaves that
// rerun running; the restart must stop it before the shed goes on (found by
// the simulation over the real executor, seed 6176).
func TestRestartStopsAnInFlightRerunBeforeTheShed(t *testing.T) {
	f, err := ParseRecipes([]byte(`lease = 1
[recipe.db]
[[recipe.db.step]]
job = "migrate"
run = ["migrate"]
inputs = ["db/**"]
[[recipe.db.step]]
proc = "server"
run = ["server"]
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, ident, err := f.Freeze(freezeInput("db", f))
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := ParseOwner("t3:thread/x")
	l := Lease{
		ID: "db-k2345", Name: "db", Owner: owner, Ident: ident, Key: "k2345", Plan: plan,
		Holds: map[Holder]struct{}{}, Added: map[string]Added{}, Runs: make([]StepRun, len(plan.Steps)),
	}
	migrate := -1
	for i, st := range plan.Steps {
		switch st := st.(type) {
		case Dir:
			l.Runs[i] = DirMade{Path: AbsPath("/l/" + st.Name)}
		case Job:
			l.Runs[i], migrate = JobDone{InputsHash: "old", Live: true}, i
		case Proc:
			l.Runs[i] = ProcUp{H: ProcHandle{Pid: 7, StartUs: 1}}
		default:
			l.Runs[i] = NotYet{}
		}
	}
	l.State = Shedding{Next: migrate} // entered from Starting{migrate}: the rerun's start was in flight
	_, effs := Recover([]Lease{l}, nil, Observed{Alive: map[ProcHandle]bool{{Pid: 7, StartUs: 1}: true}})
	for _, e := range effs {
		if stop, ok := e.(StopStep); ok && stop.Index == migrate {
			return
		}
	}
	t.Fatalf("the restart sheds past the rerun of migrate, which may still run: %#v", effs)
}

// A cmd probe's templates are expanded like its step's argv: a probe that
// names its own port, as pg's pg_isready does, must get the port, not the
// template (found by L5's check, whose pg_isready got "${dir.sock}").
func TestCmdProbeTemplatesExpanded(t *testing.T) {
	f, err := ParseRecipes([]byte(`lease = 1
[recipe.dev]
ports = ["web"]
[[recipe.dev.step]]
proc = "web"
run = ["web", "--port", "${port.web}"]
ready = "cmd:probe --port ${port.web}"
`))
	if err != nil {
		t.Fatal(err)
	}
	plan, ident, err := f.Freeze(freezeInput("dev", f))
	if err != nil {
		t.Fatal(err)
	}
	s := NewState()
	owner, _ := ParseOwner("t3:thread/x")
	for _, e := range drive(t, s, Get{Req: 1, Owner: owner, Caller: owner, Name: "dev", Ident: ident, Plan: plan, Key: "k2345"}) {
		start, ok := e.(StartStep)
		if !ok {
			continue
		}
		if p, ok := start.Step.(Proc); ok {
			argv := p.Ready.(ProbeCmd).Argv
			if got := argv[len(argv)-1]; got != "20000" {
				t.Fatalf("the probe's port is %q, want 20000", got)
			}
			return
		}
	}
	t.Fatal("no proc started")
}
