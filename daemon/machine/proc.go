package machine

import (
	"context"
	"errors"

	"github.com/edoski/lease/core"
)

// procStep is a supervised process: on a restart its leftovers stop
// first, hook first; it is up once its probe passes. It stops by its hook,
// its signal and its grace; a delete sends no hook, and the SysV ids its
// kind recorded at ready are reclaimed by that kind.
type procStep struct {
	m *Machine
	p core.Proc
}

func (s procStep) start(ctx context.Context, e core.StartStep) (core.StepRun, error) {
	m, st := s.m, s.p
	if e.Restart {
		if err := m.stopProcs(e.Key, st.Name, st.Stop, st.StopSignal, st.StopGrace, e.Hook, e.Env, string(e.Cwd)); err != nil {
			return nil, failAs(core.KindStopFailed, err) // never a second copy over what still runs
		}
	}
	h, exit, err := m.spawn(e.Key, st.Name, launch{exe: st.Exe, argv: st.Argv, env: e.Env, cwd: string(e.Cwd)})
	if err != nil {
		var named *causeErr
		if errors.As(err, &named) {
			return nil, err // a program gone since the lease froze is a toolchain
		}
		return nil, failAs(core.KindExit, err)
	}
	if err := m.ready(ctx, e.Key, st.Name, st.Ready, e.ReadyPort, e.Env, exit); err != nil {
		return nil, ran(err)
	}
	var ids []core.SysVID
	if a, ok := m.kinds.AtReady(st.Kind); ok {
		var err error
		if ids, err = a.AtReady(st, core.AbsPath(m.leaseDir(e.Key)), h.Pid); err != nil {
			m.logf("at ready %s/%s: %v", e.ID, st.Name, err)
		}
	}
	m.watchProc(e.ID, st.Name, h, exit)
	return core.ProcUp{H: h, Since: m.now(), SysV: ids}, nil
}

func (s procStep) stop(_ context.Context, e core.StopStep) error {
	return s.m.stopProcs(e.Key, s.p.Name, s.p.Stop, s.p.StopSignal, s.p.StopGrace, true, e.Env, string(e.Cwd))
}

func (s procStep) delete(_ context.Context, e core.DeleteStep) error {
	m, st := s.m, s.p
	if err := m.kill(e.Key, st.Name, st.StopSignal, st.StopGrace); err != nil {
		return err // its SysV ids stay recorded for the retry
	}
	var pid int
	var ids []core.SysVID
	switch run := e.Run.(type) {
	case core.ProcUp:
		pid, ids = run.H.Pid, run.SysV
	case core.ProcDown:
		pid, ids = run.Last.Pid, run.SysV
	default:
	}
	if a, ok := m.kinds.AtReady(st.Kind); ok && len(ids) > 0 {
		if err := a.Reclaim(pid, ids); err != nil {
			m.logf("reclaim %s: %v", e.ID, err)
		}
	}
	return nil
}
