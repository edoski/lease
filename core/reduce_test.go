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
