package platform

import (
	"context"

	"github.com/edoski/lease/core"
)

// OnOverrun is what RunToExit does with the step's unit when its bound
// ends before the process exits.
type OnOverrun bool

const (
	// KillUnit KILLs what is left in the unit: a stop hook's or a job's.
	KillUnit OnOverrun = true
	// LeaveUnit leaves the unit to the caller's failure path: a cmd probe's
	// overrun is its whole start's, whose failure KILLs the unit unless a
	// converging launcher keeps its leaves (§2.2); a pg build stops its
	// unit by INT, so its postmaster removes its own SysV ids.
	LeaveUnit OnOverrun = false
)

// Overran is RunToExit's answer when ctx ended before the process exited.
// Kill is the error of the KILL of the unit that followed, nil when it
// worked or, with LeaveUnit, none was sent.
type Overran struct{ Kill error }

func (o *Overran) Error() string { return "overran its bound" }

// RunToExit spawns s in the step's unit and waits for its exit, or for
// ctx's end, when it does with the unit as on says and returns an
// *Overran. An error from Spawn is returned as it is.
func RunToExit(ctx context.Context, p Platform, k core.Key, unit string, s SpawnSpec, on OnOverrun) (core.ExitInfo, error) {
	h, err := p.Spawn(k, unit, s)
	if err != nil {
		return core.ExitInfo{}, err
	}
	select {
	case x := <-p.Watch(h):
		return x, nil
	case <-ctx.Done():
		if on == LeaveUnit {
			return core.ExitInfo{}, &Overran{}
		}
		return core.ExitInfo{}, &Overran{Kill: p.Kill(k, unit, "KILL", 0)}
	}
}
