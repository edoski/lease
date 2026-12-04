// Package machine runs the core's effects against the platform and the
// kinds, for the daemon's executor (world.Machine). Each effect runs off
// the daemon's loop and returns its one completion; the machine reads no
// state, since each effect carries what running it needs (docs/core.md).
//
// A step's start, stop and delete run on its type's runner, one file each
// (dir.go, proc.go, job.go, template.go, object.go, and claimStep for the
// steps the core runs itself). Start, Stop and Delete apply the bound, the
// log tail and the failure mapping (fail.go) around them, once.
package machine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
)

// Grace is how long a step's stop signal waits before KILL, unless the step
// carries its own (core.Proc.StopGrace).
const Grace = 10 * time.Second

// stopBound bounds a stop's or a delete's call to an engine.
const stopBound = 2 * time.Minute

// Machine runs the core's effects against the platform and the kinds (the
// daemon's world.Machine). Each method runs one effect, off the daemon's
// loop, and returns its one completion; a process it supervises reports its
// exit through Events. It reads no state: each effect carries what running
// it needs.
type Machine struct {
	root   core.AbsPath
	p      platform.Platform
	kinds  *kind.Registry
	ids    *IDs
	self   string
	inputs func(checkout string, globs []core.Glob) (core.Hash, error)
	clock  func() time.Time
	logf   func(format string, a ...any)
	ev     Events

	mu       sync.Mutex // guards objPorts, read by the daemon's I8 check
	objPorts map[uint16]core.LeaseMark
}

// Deps is what a machine runs on.
type Deps struct {
	Root     core.AbsPath
	Platform platform.Platform
	Kinds    *kind.Registry                                              // nil: none
	IDs      *IDs                                                        // nil: NewIDs(Root)
	Self     string                                                      // the lease binary: an exec's command runs under its exec-wrap
	Inputs   func(checkout string, globs []core.Glob) (core.Hash, error) // a job's inputs hash
	Now      func() time.Time                                            // nil is time.Now
	Log      func(format string, a ...any)                               // nil: none
	Events   Events
}

// Events is what the machine reports from its own goroutines, each as it
// happens; the daemon posts each to its loop.
type Events struct {
	Exited     func(core.Exited)                                // a supervised process exited
	ExecRoots  func(c core.CallID, roots []core.ProcHandle)     // the processes whose exits end an exec
	ExecExited func(c core.CallID, h core.ProcHandle, code int) // one of them exited
	ExecDone   func(c core.CallID, code int)                    // the exec's command is done
}

// New is a machine of deps.
func New(deps Deps) *Machine {
	m := &Machine{root: deps.Root, p: deps.Platform, kinds: deps.Kinds, ids: deps.IDs, self: deps.Self, inputs: deps.Inputs,
		clock: deps.Now, logf: deps.Log, ev: deps.Events, objPorts: map[uint16]core.LeaseMark{}}
	if m.kinds == nil {
		m.kinds, _ = kind.New()
	}
	if m.ids == nil {
		m.ids = NewIDs(m.root)
	}
	if m.clock == nil {
		m.clock = time.Now
	}
	if m.logf == nil {
		m.logf = func(string, ...any) {}
	}
	return m
}

// now is the core's instant on the machine's clock.
func (m *Machine) now() core.Instant { return core.Instant(m.clock().UnixMicro()) }

// runner is how the machine starts, stops and deletes one type of step.
type runner interface {
	// start brings the step up within ctx, its start's bound; its error
	// says how the start failed (failure).
	start(ctx context.Context, e core.StartStep) (core.StepRun, error)
	// stop stops the step and keeps its data, a shed; ctx bounds a call to
	// an engine. An error: something of the step may still run.
	stop(ctx context.Context, e core.StopStep) error
	// delete stops the step, with no hook, and removes its data.
	delete(ctx context.Context, e core.DeleteStep) error
}

// runnerOf is the runner of the step's type.
func (m *Machine) runnerOf(step core.Step) runner {
	switch s := step.(type) {
	case core.Dir:
		return dirStep{m, s}
	case core.Proc:
		return procStep{m, s}
	case core.Job:
		return jobStep{m, s}
	case core.Template:
		return templateStep{m, s}
	case core.Object:
		return objectStep{m, s}
	case core.Port, core.Need:
		return claimStep{step}
	}
	panic(fmt.Sprintf("machine: no runner for %T", step))
}

// claimStep is a port or a need: the core claims the one and lowers the
// other, so the machine starts, stops and deletes nothing of them.
type claimStep struct{ step core.Step }

func (c claimStep) start(context.Context, core.StartStep) (core.StepRun, error) {
	return nil, failAs(core.KindJob, fmt.Errorf("no start for %T", c.step))
}

func (claimStep) stop(context.Context, core.StopStep) error     { return nil }
func (claimStep) delete(context.Context, core.DeleteStep) error { return nil }

// Start runs StartStep: the step's runner within the step's bound, its
// failure mapped once (failure).
func (m *Machine) Start(e core.StartStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(e.Within)*time.Second)
	defer cancel()
	run, err := m.runnerOf(e.Step).start(ctx, e)
	if err != nil {
		c, tail := m.failure(e.Key, e.Step.StepName(), err)
		return core.StartFailed{ID: e.ID, Index: e.Index, Cause: c, Tail: tail}
	}
	return core.Started{ID: e.ID, Index: e.Index, Run: run}
}

// Stop runs StopStep: the step's hook, then its processes; a scratch
// folder goes; an object stops, keeping its data; a template's cut build
// stops as its kind stops it.
func (m *Machine) Stop(e core.StopStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), stopBound)
	defer cancel()
	return core.Stopped{ID: e.ID, Index: e.Index, Err: m.stopFailed("stop "+string(e.ID), m.runnerOf(e.Step).stop(ctx, e))}
}

// Delete runs DeleteStep: no hooks; stop signal and grace, then KILL; data
// goes, the object goes, the SysV ids a kind recorded at ready are
// reclaimed by it (§5.1).
func (m *Machine) Delete(e core.DeleteStep) core.Input {
	ctx, cancel := context.WithTimeout(context.Background(), stopBound)
	defer cancel()
	return core.Deleted{ID: e.ID, Index: e.Index, Err: m.stopFailed("delete "+string(e.ID), m.runnerOf(e.Step).delete(ctx, e))}
}

// stopFailed is a stop's or delete's error as the core's Cause: the core
// then keeps what it stopped as what may still run (§2.2).
func (m *Machine) stopFailed(what string, err error) *core.Cause {
	if err == nil {
		return nil
	}
	m.logf("%s: %v", what, err)
	return &core.Cause{Kind: core.KindStopFailed, Line: err.Error()}
}

// Watch reports the exit of a process the machine started before, as a
// recovered state says it runs.
func (m *Machine) Watch(id core.LeaseID, step string, h core.ProcHandle) {
	m.watchProc(id, step, h, m.p.Watch(h))
}

// watchProc reports the process's exit to the core.
func (m *Machine) watchProc(id core.LeaseID, step string, h core.ProcHandle, exit <-chan core.ExitInfo) {
	go func() {
		x := <-exit
		m.ev.Exited(core.Exited{ID: id, Step: step, H: h, Exit: x})
	}()
}
