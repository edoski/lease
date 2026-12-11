package dst

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// exec is the fake executor: one effect against the fake world, completed by
// the input the core expects.
func (s *Sim) exec(it item) {
	switch e := it.e.(type) {
	case core.StartStep:
		s.startStep(it, e)
	case core.StopStep:
		s.o.onDisk(it, "a stop")
		hook := core.Instant(0)
		if h := hookOf(e.Step); len(h.Argv) > 0 {
			s.o.checkSpawn("", "", e.Mark, e.Key, e.Env) // the hook runs with what the effect carries
			hook = s.dur(1, int(h.Within)*100)
		}
		s.at(hook+s.dur(1, 10), true, func() {
			var err *core.Cause
			switch e.Step.(type) {
			case core.Dir:
				if d, ok := e.Run.(core.DirMade); ok {
					s.w.rmdir(d, e.Key)
				}
			case core.Object:
				var objs []*wobj
				if o := s.w.objects[objRef(e.Mark, e.Key)]; o != nil && core.Labelled(e.Mark, o.label) {
					objs = append(objs, o)
				}
				err = s.w.tryEngine(objs, "stop", func(o *wobj) { o.running = false })
			default:
				err = s.w.tryKill(s.w.members(e.ID, e.Mark.Step), "stop")
			}
			it.done(core.Stopped{ID: e.ID, Index: e.Index, Err: err})
		})
	case core.DeleteStep:
		s.o.onDisk(it, "a delete")
		s.at(s.dur(1, 20), true, func() {
			var err *core.Cause
			switch e.Step.(type) {
			case core.Dir:
				if d, ok := e.Run.(core.DirMade); ok {
					s.w.rmdir(d, e.Key)
				}
			case core.Object:
				if o, ok := e.Run.(core.ObjectUp); ok && s.w.objects[o.H.Ref] != nil {
					err = s.w.tryEngine([]*wobj{s.w.objects[o.H.Ref]}, "destroy", func(*wobj) { s.w.destroy(o.H, e.Mark) })
				}
			default:
				err = s.w.tryKill(s.w.members(e.ID, e.Mark.Step), "delete")
			}
			it.done(core.Deleted{ID: e.ID, Index: e.Index, Err: err})
		})
	case core.RemoveLease:
		s.o.onDisk(it, "the lease folder's removal")
		s.at(s.dur(1, 20), true, func() {
			if err := s.w.tryKill(s.w.members(e.ID, ""), "delete"); err != nil {
				it.done(core.Removed{ID: e.ID, Err: err}) // the folder and plan.json stay for the retry
				return
			}
			if ms := s.w.members(e.ID, ""); len(ms) > 0 {
				s.violate("L1", "%s's folder and plan.json removed while pid %d of its step %s runs", e.ID, ms[0].pid, ms[0].step)
			}
			var refs []string
			var objs []*wobj
			for _, ref := range slices.Sorted(maps.Keys(s.w.objects)) {
				o := s.w.objects[ref]
				if !o.foreign && o.lease == e.ID && strings.HasPrefix(o.label, "lease.mark="+string(e.ID)+"/") {
					refs, objs = append(refs, ref), append(objs, o)
				}
			}
			if err := s.w.tryEngine(objs, "destroy", func(*wobj) {}); err != nil {
				it.done(core.Removed{ID: e.ID, Err: err}) // the folder and plan.json stay with the objects
				return
			}
			for _, ref := range refs {
				delete(s.w.objects, ref)
			}
			s.w.sweep(e.Key)
			it.done(core.Removed{ID: e.ID})
		})
	case core.Lower:
		s.at(s.dur(1, 5), true, func() { it.done(s.lower(e)) })
	case core.CheckListeners:
		s.at(s.dur(0, 2), true, func() {
			var ls []core.Listener
			for _, p := range e.Ports {
				ls = append(ls, s.w.listenerOf(p))
			}
			it.done(core.Checked{ID: e.ID, Now: s.now, Listeners: ls, Load: core.LoadStamp{Load1Milli: 2000, Cores: 12}})
		})
	case core.StartAdded:
		s.o.checkSpawn("I10", e.Proc.Exe, e.Mark, e.Key, e.Env)
		// idempotent by mark: what a start lost in a crash left goes first,
		// and a kill that fails fails the start; the proc runs before its
		// answer, so a crash can fall between the two
		if c := s.w.tryKill(s.w.members(e.ID, e.Name), "restart"); c != nil {
			s.at(s.dur(1, 30), true, func() { it.done(core.AddedFailed{ID: e.ID, Name: e.Name, Cause: *c}) })
			return
		}
		p := s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: e.Name})
		s.at(s.dur(1, 30), true, func() {
			if !p.alive {
				it.done(core.AddedFailed{ID: e.ID, Name: e.Name, Cause: core.Cause{Kind: core.KindExit, Line: "exited before ready"}})
				return
			}
			it.done(core.AddedUp{ID: e.ID, Name: e.Name, Run: core.ProcUp{H: s.w.handle(p), Since: s.now}})
		})
	case core.StopAdded:
		s.o.onDisk(it, "an added proc's stop")
		if e.Hook && len(e.Proc.Stop.Argv) > 0 {
			s.o.checkSpawn("", "", e.Mark, e.Key, e.Env)
		}
		s.at(s.dur(1, 30), true, func() {
			// by mark, as the daemon stops it, so it also covers a proc whose
			// start a crash cut off and a restart adopted down
			err := s.w.tryKill(s.w.members(e.ID, e.Name), "stop")
			it.done(core.AddedStopped{ID: e.ID, Name: e.Name, Err: err})
		})
	case core.StartExec:
		s.o.checkSpawn("", "/usr/bin/exec", e.Mark, e.Key, e.Env)
		s.at(s.dur(1, 10), true, func() {
			if c := s.calls[e.Call]; c != nil && c.proc.alive && len(s.w.members(e.ID, e.Mark.Step)) == 0 {
				c.cmd = s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: e.Mark.Step})
			}
			it.done(core.ExecStarted{Call: e.Call})
		})
	case core.StopCall:
		s.at(s.dur(0, 5), true, func() {
			var ps []*wproc
			for _, pid := range sortedPids(s.w.procs) {
				p := s.w.procs[pid]
				m, ok := s.w.memberOf(p)
				if cm, isCall := m.(core.CallMark); ok && isCall && cm.ID == e.Call {
					ps = append(ps, p)
				}
				if lm, isLease := m.(core.LeaseMark); ok && isLease && e.Exec != "" && lm.ID == e.Exec && lm.Step == core.ExecStep(e.Call) {
					ps = append(ps, p)
				}
				if e.CLI.Pid != 0 && s.w.handle(p) == e.CLI && !slices.Contains(ps, p) {
					ps = append(ps, p) // a settled owner's CLI, by its handle (I23)
				}
			}
			it.done(core.CallStopped{Call: e.Call, Err: s.w.tryKill(ps, "call")})
		})
	case core.JournalLease, core.JournalCall, core.Tombstone, core.AskOwners, core.Reply:
	}
}

func hookOf(st core.Step) core.Hook {
	switch st := st.(type) {
	case core.Proc:
		return st.Stop
	case core.Job:
		return st.Stop
	default:
		return core.Hook{}
	}
}

// firstTmp is the TMPDIR a runtime reads: the first one in its environment.
func firstTmp(env []core.EnvVar) string {
	for _, v := range env {
		if v.Key == "TMPDIR" {
			return v.Value.String()
		}
	}
	return ""
}

func portArg(argv []core.Word) uint16 {
	for i, w := range argv {
		if w.String() == "--port" && i+1 < len(argv) {
			if n, err := strconv.Atoi(argv[i+1].String()); err == nil {
				return uint16(n)
			}
		}
	}
	return 0
}

// leftovers is what the daemon does with what an earlier run of a proc or
// job step left: it stops them only on Restart, and a converging
// launcher's rerun keeps them. A start without Restart over live members
// runs a second copy beside them. With an error, the kill failed and they
// still run.
func (s *Sim) leftovers(it item, e core.StartStep, keep bool) *core.Cause {
	if !e.Restart {
		if ps := s.w.members(e.ID, e.Mark.Step); len(ps) > 0 {
			s.violate("restart", "%s step %s started without Restart over pid %d of it", e.ID, e.Mark.Step, ps[0].pid)
		}
		return nil
	}
	if keep {
		return nil
	}
	return s.killLeftovers(it, e)
}

// spawnable checks that what an earlier run of the step left is gone before
// a start spawns it again, but for a converging launcher's.
func (s *Sim) spawnable(e core.StartStep, keep bool) {
	if ps := s.w.members(e.ID, e.Mark.Step); len(ps) > 0 && !keep {
		s.violate("restart", "%s step %s started over pid %d of it, which its restart did not stop", e.ID, e.Mark.Step, ps[0].pid)
	}
}

// killLeftovers stops what an earlier run of the step left. Over live
// processes that is a destroy, so its record must be on disk (I1); a
// launcher's must have had its hook, unless it converges (P3). The kill may
// fail, as any kill.
func (s *Sim) killLeftovers(it item, e core.StartStep) *core.Cause {
	ps := s.w.members(e.ID, e.Mark.Step)
	if len(ps) == 0 {
		return nil
	}
	s.o.onDisk(it, "a restart over live processes")
	if j, ok := e.Step.(core.Job); ok && j.Leaves && !e.Hook {
		s.violate("hook", "%s launcher %s killed for a restart without its stop hook", e.ID, j.Name)
	}
	return s.w.tryKill(ps, "restart")
}

// startStep brings one step up, bounded by Within (I16). Within 0 is no
// bound: what an executor given no bound would do.
func (s *Sim) startStep(it item, e core.StartStep) {
	s.o.checkStart(e)
	token := new(bool)
	done := func(in core.Input) {
		if *token {
			return
		}
		*token = true
		it.done(in)
	}
	if e.Within > 0 {
		s.at(core.Instant(e.Within)*sec+60*sec, true, func() {
			if *token {
				return
			}
			if _, waiting := s.launcherWaits[e.ID]; waiting {
				s.violate("client", "%s step %s waited on its own spawn until its start bound", e.ID, e.Mark.Step)
			}
			c := core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("not ready within %ds", e.Within)}
			if kc := s.w.tryKill(s.w.members(e.ID, e.Mark.Step), "start bound"); kc != nil {
				c = core.Cause{Kind: core.KindStopFailed, Line: kc.Line + ", after " + string(c.Kind) + ": " + c.Line}
			}
			done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: c})
		})
	}
	hook := core.Instant(0)
	if e.Hook {
		hook = s.dur(1, 2000)
	}
	switch st := e.Step.(type) {
	case core.Dir:
		path := fmt.Sprintf("%s/%s/%s", root, e.Key, st.Name)
		s.at(s.dur(0, 2), true, func() {
			if !strings.HasPrefix(path, fmt.Sprintf("%s/%s/", root, e.Key)) || strings.Contains(st.Name, "/") {
				s.violate("I14", "made %s, outside the lease folder", path)
			}
			done(core.Started{ID: e.ID, Index: e.Index, Run: s.w.mkdir(path, e.Key)})
		})
	case core.Template:
		s.at(s.dur(1, 5), true, func() {
			if *token {
				return
			}
			if c := s.killLeftovers(it, e); c != nil {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: *c})
				return
			}
			into := st.Into.String()
			if !strings.HasPrefix(into, fmt.Sprintf("%s/%s/", root, e.Key)) {
				s.violate("I14", "template %s cloned into %s, outside the lease folder", st.Name, into)
			}
			// a build on a miss runs in the step's unit, here as one process
			b := s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: st.Name})
			s.at(s.dur(1, 3000), true, func() {
				if *token || !b.alive {
					return
				}
				s.w.exit(b)
				done(core.Started{ID: e.ID, Index: e.Index, Run: core.Cloned{Key: st.Key, Mode: "cow"}})
			})
		})
	case core.Object:
		s.at(s.dur(1, 50), true, func() {
			s.o.onDisk(it, "a new object")
			h, ok := s.w.create(e.Mark, e.Key)
			if !ok {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: core.KindJob, Line: "name taken"}})
				return
			}
			done(core.Started{ID: e.ID, Index: e.Index, Run: core.ObjectUp{H: h, Running: true}})
		})
	case core.Proc:
		s.at(hook+s.dur(1, 5), true, func() {
			if *token {
				return
			}
			if c := s.leftovers(it, e, false); c != nil {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: *c}) // never a second copy over what still runs
				return
			}
			s.spawnable(e, false)
			if s.w.toolGone[string(st.Exe)] {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: core.KindToolchain, Line: string(st.Exe) + " is gone"}})
				return
			}
			p := s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: st.Name})
			port := portArg(st.Argv)
			hangs := strings.HasPrefix(st.Name, "hang")
			if !hangs {
				s.w.bind(p, port)
			}
			s.at(s.dur(5, 800), true, func() {
				if *token || !p.alive {
					return
				}
				if _, probed := st.Ready.(core.ProbeNone); !probed || hangs {
					if _, ok := s.w.listen[port]; !ok {
						return // never ready: the bound fails it
					}
				}
				done(core.Started{ID: e.ID, Index: e.Index, Run: core.ProcUp{H: s.w.handle(p), Since: s.now}})
			})
		})
	case core.Job:
		s.at(hook+s.dur(1, 5), true, func() {
			if *token {
				return
			}
			if c := s.leftovers(it, e, st.Leaves && st.Converges); c != nil {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: *c})
				return
			}
			s.spawnable(e, st.Leaves && st.Converges)
			if s.w.toolGone[string(st.Exe)] {
				done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: core.KindToolchain, Line: string(st.Exe) + " is gone"}})
				return
			}
			p := s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: st.Name})
			// a launcher spawns through lease-client/1 and waits for the answer,
			// as eve's and gtm's up do (§5.4)
			ran, answered := false, !st.Leaves || s.rng.IntN(2) == 0
			gen := s.gen
			finish := func() {
				if *token || !ran || !answered || s.gen != gen {
					return
				}
				s.w.exit(p)
				if strings.HasPrefix(st.Name, "bad") {
					done(core.StartFailed{ID: e.ID, Index: e.Index, Cause: core.Cause{Kind: core.KindJob, Line: "exit 1"}})
					return
				}
				out := map[string]string{}
				if port := portArg(st.Argv); st.Leaves {
					leave := s.w.spawn(&wproc{tmpdir: firstTmp(e.Env), lease: e.ID, step: st.Name, leave: true})
					if pid, taken := s.w.listen[port]; !taken || pid == leave.pid {
						s.w.bind(leave, port)
					}
					out["url"] = fmt.Sprintf("http://127.0.0.1:%d", port)
				}
				hash := core.Hash(fmt.Sprint(s.w.inputs[st.Name]))
				done(core.Started{ID: e.ID, Index: e.Index, Run: core.JobDone{InputsHash: hash, Out: out}})
			}
			if !answered {
				s.launcherWaits[e.ID] = s.now
				peer := core.LeaseMark{ID: e.ID, Step: st.Name}
				s.requestFrom(p, "spawn", 100*sec, func(id core.ReqID) core.Input {
					return core.Client{Req: id, Now: s.now, Peer: peer, PeerOK: true, Method: core.ClientSpawn{Proc: core.Proc{
						Name: "svc-" + st.Name, Exe: "/usr/bin/svc", Argv: []core.Word{core.Text("/usr/bin/svc")}}}}
				}, func(core.Reply) {
					delete(s.launcherWaits, e.ID)
					answered = true
					finish()
				})
			}
			s.at(s.dur(5, 1500), true, func() {
				ran = true
				finish()
			})
		})
	case core.Port, core.Need:
		s.violate("core", "StartStep for a %T", st)
	}
}

// watchExit is Platform.Watch: a lease process that dies is reported, unless
// the daemon is down, in which case the restart observes it.
func (s *Sim) watchExit(p *wproc) {
	if c := s.calls[p.call]; c != nil && c.proc == p {
		s.at(s.dur(0, 3), true, func() { s.deliver(core.End{Call: c.id, Now: s.now}) })
		return
	}
	if s.st == nil || p.foreign || p.lease == "" {
		return
	}
	h := s.w.handle(p)
	id, step, leave := p.lease, p.step, p.leave
	s.at(s.dur(0, 3), true, func() {
		l := s.st.Leases[id]
		if l == nil {
			return
		}
		for i, st := range l.Plan.Steps {
			if st.StepName() != step {
				continue
			}
			switch st.(type) {
			case core.Proc, core.Job:
			default:
				continue // a dir or port may share a proc's name
			}
			switch run := l.Runs[i].(type) {
			case core.ProcUp:
				if run.H == h {
					s.deliver(core.Exited{ID: id, Step: step, H: h, Exit: core.ExitInfo{Code: 137}})
				}
			case core.JobDone:
				if leave && run.Live {
					s.deliver(core.Exited{ID: id, Step: step})
				}
			default:
			}
			return
		}
		if a, ok := l.Added[step]; ok {
			if up, ok := a.Run.(core.ProcUp); ok && up.H == h {
				s.deliver(core.Exited{ID: id, Step: step, H: h, Exit: core.ExitInfo{Code: 137}})
			}
		}
	})
}

// lower is the fake kinds (kinds.go) and the recipe freezer behind a need
// step.
func (s *Sim) lower(e core.Lower) core.Input {
	out := core.Lowered{ID: e.ID, For: e.For, Key: s.key()}
	switch t := e.Need.Of.(type) {
	case core.NeedRecipe:
		plan, ident, err := s.freeze(t.Recipe, t.Params, nil)
		if err != nil {
			out.Err = core.Refuse(core.ClassStartFailed, "%v", err)
			return out
		}
		out.Plan, out.Ident = plan, ident
	case core.NeedKind:
		k, ok := s.kinds.Kind(t.Kind)
		if !ok {
			out.Err = core.Refuse(core.ClassNoRecipe, "no kind %s", t.Kind)
			return out
		}
		var params map[string]any
		if err := json.Unmarshal(t.Params, &params); err != nil {
			out.Err = core.Refuse(core.ClassRefused, "params: %v", err)
			return out
		}
		lw, rf := k.Lower(context.Background(), params, kind.Machine{Root: root, PATH: "/usr/bin:/bin"})
		if rf != nil {
			out.Err = rf
			return out
		}
		out.Plan, out.Ident, out.Asked = lw.Plan, lw.Ident, lw.Asked
	}
	return out
}
