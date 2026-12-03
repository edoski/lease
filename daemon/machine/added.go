package machine

import (
	"context"
	"path/filepath"
	"time"

	"github.com/edoski/lease/core"
)

// StartAdded runs StartAdded: a client's proc (lease-client/1), its
// failure mapped as a step's is (failure).
func (m *Machine) StartAdded(e core.StartAdded) core.Input {
	up, err := m.startAdded(e)
	if err != nil {
		c, _ := m.failure(e.Key, e.Name, err)
		return core.AddedFailed{ID: e.ID, Name: e.Name, Cause: c}
	}
	return core.AddedUp{ID: e.ID, Name: e.Name, Run: up}
}

func (m *Machine) startAdded(e core.StartAdded) (core.ProcUp, error) {
	// idempotent by mark: what a start lost in a crash left goes first, and
	// a start never spawns a second copy over what survives that kill
	if err := m.p.Kill(e.Key, e.Name, "KILL", 0); err != nil {
		return core.ProcUp{}, failAs(core.KindStopFailed, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Proc.ReadyWithin)*time.Second)
	defer cancel()
	cwd := m.leaseDir(e.Key)
	if e.Proc.Cwd != "" {
		if filepath.IsAbs(string(e.Proc.Cwd)) {
			cwd = string(e.Proc.Cwd)
		} else {
			cwd = filepath.Join(cwd, string(e.Proc.Cwd))
		}
	}
	h, exit, err := m.spawn(e.Key, e.Name, launch{exe: e.Proc.Exe, argv: e.Proc.Argv, env: e.Env, cwd: cwd})
	if err != nil {
		return core.ProcUp{}, err
	}
	if err := m.ready(ctx, e.Key, e.Name, e.Proc.Ready, e.ReadyPort, e.Env, exit); err != nil {
		return core.ProcUp{}, ran(err)
	}
	m.watchProc(e.ID, e.Name, h, exit)
	return core.ProcUp{H: h, Since: m.now()}, nil
}

// StopAdded runs StopAdded.
func (m *Machine) StopAdded(e core.StopAdded) core.Input {
	return core.AddedStopped{ID: e.ID, Name: e.Name, Err: m.stopFailed("stop "+string(e.ID)+" "+e.Name, m.stopAdded(e))}
}

func (m *Machine) stopAdded(e core.StopAdded) error {
	return m.stopProcs(e.Key, e.Name, e.Proc.Stop, e.Proc.StopSignal, e.Proc.StopGrace, e.Hook, e.Env, m.leaseDir(e.Key))
}
