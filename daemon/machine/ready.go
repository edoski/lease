package machine

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/probe"
)

// ready waits for the step's probe, bounded by ctx; an exit first fails it.
// port is the one a tcp or http probe dials, as the core resolved it.
func (m *Machine) ready(ctx context.Context, k core.Key, step string, pr core.Probe, port uint16, vars []core.EnvVar, exit <-chan core.ExitInfo) error {
	var try probe.Try
	switch pr := pr.(type) {
	case core.ProbeNone:
		return nil
	case core.ProbeTCP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = probe.TCP(nil, loopback(port), 0)
	case core.ProbeHTTP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = probe.HTTP(nil, loopback(port), pr.Path)
	case core.ProbeCmd:
		try = m.cmdProbe(k, step, pr, vars)
	}
	err := probe.Until(ctx, exit, try)
	var x *probe.Exited
	switch {
	case err == nil:
		return nil
	case errors.As(err, &x):
		return &causeErr{core.Cause{Kind: core.KindExit, Line: fmt.Sprintf("%s exited %d before ready", step, x.X.Code)}}
	}
	return &causeErr{core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("%s not ready within its bound", step)}}
}

// cmdProbe runs the probe's command in the step's unit: ready when it
// exits 0. Its overrun is the start's, so it leaves the unit to the
// start's failure (platform.LeaveUnit).
func (m *Machine) cmdProbe(k core.Key, step string, pr core.ProbeCmd, vars []core.EnvVar) probe.Try {
	argv := words(pr.Argv)
	return func(ctx context.Context) error {
		if len(argv) == 0 {
			return errors.New("no command")
		}
		x, err := platform.RunToExit(ctx, m.p, k, step, platform.SpawnSpec{Exe: core.AbsPath(argv[0]), Argv: argv, Env: env(vars), Dir: core.AbsPath(m.leaseDir(k))}, platform.LeaveUnit)
		if err != nil {
			return err
		}
		if x.Code != 0 {
			return fmt.Errorf("exited %d", x.Code)
		}
		return nil
	}
}

func loopback(port uint16) string { return "127.0.0.1:" + strconv.Itoa(int(port)) }
