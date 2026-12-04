package machine

import (
	"context"
	"fmt"
	"os"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// launch is one process of a step, as spawn starts it.
type launch struct {
	exe    core.AbsPath
	argv   []core.Word
	env    []core.EnvVar
	cwd    string
	stdout *os.File // nil: the step's log
}

// spawn starts one process of a step in its unit, its output appended to
// the unit's log.
func (m *Machine) spawn(k core.Key, unit string, l launch) (core.ProcHandle, <-chan core.ExitInfo, error) {
	s, done, err := m.spec(k, unit, l)
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	defer done()
	h, err := m.p.Spawn(k, unit, s)
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	return h, m.p.Watch(h), nil
}

// runToExit is a stop hook's and a job's run: platform.RunToExit of l in
// the unit, its output appended to the unit's log, KILLing what is left in
// the unit if ctx ends first (*platform.Overran).
func (m *Machine) runToExit(ctx context.Context, k core.Key, unit string, l launch) (core.ExitInfo, error) {
	s, done, err := m.spec(k, unit, l)
	if err != nil {
		return core.ExitInfo{}, err
	}
	defer done()
	return platform.RunToExit(ctx, m.p, k, unit, s, platform.KillUnit)
}

// spec is l as Spawn takes it, its output appended to the unit's log; done
// closes the log once the process has it.
func (m *Machine) spec(k core.Key, unit string, l launch) (platform.SpawnSpec, func(), error) {
	if _, err := os.Stat(string(l.exe)); err != nil {
		return platform.SpawnSpec{}, nil, &causeErr{core.Cause{Kind: core.KindToolchain, Line: fmt.Sprintf("%s is gone since the lease started", l.exe)}}
	}
	logf, err := m.openLog(k, unit)
	if err != nil {
		return platform.SpawnSpec{}, nil, err
	}
	out := logf
	if l.stdout != nil {
		out = l.stdout
	}
	s := platform.SpawnSpec{Exe: l.exe, Argv: words(l.argv), Env: env(l.env), Dir: core.AbsPath(l.cwd), Stdio: [3]*os.File{nil, out, logf}}
	return s, func() { logf.Close() }, nil
}

// env is a step's environment as the core built it from nothing (§5.2): the
// plan's PATH and the caller's login variables, the step's, TMPDIR last.
func env(vars []core.EnvVar) []string {
	out := make([]string, len(vars))
	for i, v := range vars {
		out[i] = v.Key + "=" + v.Value.String()
	}
	return out
}

func words(ws []core.Word) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.String()
	}
	return out
}

// SigText is a signal as an exit's line adds it.
func SigText(s core.Signal) string {
	if s == "" {
		return ""
	}
	return " (" + string(s) + ")"
}
