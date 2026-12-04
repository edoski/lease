package core

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// drive answers every step effect the way a healthy executor would, until
// nothing is left to answer, and returns the effects it saw.
func drive(t *testing.T, s *State, in Input) []Effect {
	t.Helper()
	return driveLowering(t, s, in, nil)
}

// driveLowering is drive with lower answering every need's lowering.
func driveLowering(t *testing.T, s *State, in Input, lower func(Lower) Lowered) []Effect {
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
				case Object:
					run = ObjectUp{Running: true, Out: map[string]string{"addr.web": "192.168.64.5:8080", "id": "lease-k2345-ctr"}, Warn: "s3-k2345 serves on its container address 192.168.64.5"}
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
			case Lower:
				if lower == nil {
					t.Fatalf("unexpected lowering of %s", e.Name)
				}
				queue = append(queue, lower(e))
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
			if got := argv[len(argv)-1].String(); got != "20000" {
				t.Fatalf("the probe's port is %q, want 20000", got)
			}
			return
		}
	}
	t.Fatal("no proc started")
}

// A string of an object step's spec that is exactly one template is
// expanded, any other is left as written, and what its driver resolved
// reaches the exports and the reply's WARN (a container kind on the
// Mac after a loopback fallback).
func TestObjectSpecOutputsAndWarn(t *testing.T) {
	plan := FrozenPlan{
		Root: "/Users/edo/.lease", Resolved: map[string]string{},
		Steps: []Step{
			Dir{Name: "scratch", Class: Scratch}, Dir{Name: "data", Class: Data}, Port{Name: "web"},
			Object{Name: "ctr", Driver: "fake", Spec: []byte(`{"host":"${port.web}","data":"${dir.data}","cmd":["sh","-c","exec httpd -p ${PORT} -h ${dir.data}"],"literal":"a \"quoted\" ${"}`), ReadyWithin: 120},
		},
		Exports: []Export{{Key: "addr.web", Value: MustWord("${out.addr.web}")}, {Key: "id", Value: MustWord("${out.id}")}},
	}
	s := NewState()
	owner, _ := ParseOwner("t3:thread/x")
	effs := drive(t, s, Get{Req: 1, Owner: owner, Caller: owner, Name: "s3", Ident: "container", Plan: plan, Key: "k2345"})
	var rep *Reply
	for _, e := range effs {
		switch e := e.(type) {
		case Reply:
			rep = &e
		case StartStep:
			obj, ok := e.Step.(Object)
			if !ok {
				continue
			}
			if e.Within != 120 {
				t.Fatalf("object start bounded by %ds, want its 120", e.Within)
			}
			var spec struct {
				Host, Data, Literal string
				Cmd                 []string
			}
			if err := json.Unmarshal(obj.Spec, &spec); err != nil {
				t.Fatalf("object spec %s: %v", obj.Spec, err)
			}
			if spec.Host != "20000" || spec.Data != "/l/data" || spec.Literal != `a "quoted" ${` || spec.Cmd[2] != "exec httpd -p ${PORT} -h ${dir.data}" {
				t.Fatalf("object spec expanded to %+v", spec)
			}
		default:
		}
	}
	if rep == nil || rep.Refusal != nil {
		t.Fatalf("reply %+v", rep)
	}
	want := []EnvVar{{"LEASE", Text("s3-k2345")}, {"addr.web", Text("192.168.64.5:8080")}, {"id", Text("lease-k2345-ctr")}}
	if !reflect.DeepEqual(rep.Exports, want) || !slices.Equal(rep.Warn, []string{"s3-k2345 serves on its container address 192.168.64.5"}) {
		t.Fatalf("exports %v warn %v", rep.Exports, rep.Warn)
	}
}
