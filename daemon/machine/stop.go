package machine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// stopProcs stops a proc or job step's processes: its hook first when
// asked, then its stop signal and grace, then KILL. An error: something of
// the step may still run.
func (m *Machine) stopProcs(k core.Key, step string, h core.Hook, sig core.Signal, grace core.Seconds, hook bool, vars []core.EnvVar, cwd string) error {
	var herr error
	if hook {
		herr = m.hook(k, step, h, vars, cwd)
	}
	if err := m.kill(k, step, sig, grace); err != nil {
		return err
	}
	return herr
}

// hook runs a step's graceful-stop hook in its unit, bounded by its Within
// (at most 60 s); a hook that overruns is stopped, and the stop goes on.
func (m *Machine) hook(k core.Key, step string, h core.Hook, vars []core.EnvVar, cwd string) error {
	if len(h.Argv) == 0 {
		return nil
	}
	within := time.Duration(h.Within) * time.Second
	if within <= 0 {
		within = time.Duration(core.MaxStopWithin) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), within) // the hook's bound
	defer cancel()
	_, err := m.runToExit(ctx, k, step+".stop", launch{exe: core.AbsPath(h.Argv[0].String()), argv: h.Argv, env: vars, cwd: cwd})
	var over *platform.Overran
	var kerr error
	switch {
	case errors.As(err, &over):
		m.logf("hook %s/%s overran %s", k, step, within)
		kerr = over.Kill
	case err != nil:
		m.logf("hook %s/%s: %v", k, step, err)
		return nil // a hook that cannot start leaves nothing; the stop goes on
	default:
		kerr = m.p.Kill(k, step+".stop", "KILL", 0) // what the hook left
	}
	if kerr != nil {
		return fmt.Errorf("stop hook: %w", kerr)
	}
	return nil
}

// kill sends a step's stop signal, TERM by default, and KILLs what is left
// once its grace, Grace by default, is over.
func (m *Machine) kill(k core.Key, step string, sig core.Signal, grace core.Seconds) error {
	if sig == "" {
		sig = "TERM"
	}
	wait := Grace
	if grace > 0 {
		wait = time.Duration(grace) * time.Second
	}
	return m.p.Kill(k, step, sig, wait)
}
