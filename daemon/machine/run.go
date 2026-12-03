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
	if _, err := os.Stat(string(l.exe)); err != nil {
		return core.ProcHandle{}, nil, &causeErr{core.Cause{Kind: core.KindToolchain, Line: fmt.Sprintf("%s is gone since the lease started", l.exe)}}
	}
	logf, err := m.openLog(k, unit)
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	defer logf.Close()
	out := logf
	if l.stdout != nil {
		out = l.stdout
	}
	h, err := m.p.Spawn(k, unit, platform.SpawnSpec{Exe: l.exe, Argv: words(l.argv), Env: env(l.env), Dir: core.AbsPath(l.cwd), Stdio: [3]*os.File{nil, out, logf}})
	if err != nil {
		return core.ProcHandle{}, nil, err
	}
	return h, m.p.Watch(h), nil
}

// overran is a process that ran past its bound; kill is the error of the
// KILL of its unit that followed, nil when that worked.
type overran struct{ kill error }

func (o *overran) Error() string { return "overran its bound" }

// runToExit is the spawn, wait and bound of a stop hook and a job: it
// spawns l in the unit and waits for its exit, or for ctx's end, when it
// KILLs what is left in the unit (overran).
func (m *Machine) runToExit(ctx context.Context, k core.Key, unit string, l launch) (core.ExitInfo, error) {
	_, exit, err := m.spawn(k, unit, l)
	if err != nil {
		return core.ExitInfo{}, err
	}
	select {
	case x := <-exit:
		return x, nil
	case <-ctx.Done():
		return core.ExitInfo{}, &overran{kill: m.p.Kill(k, unit, "KILL", 0)}
	}
}

// env is a step's environment as the core built it from nothing (§5.2): the
// plan's PATH and the caller's login variables, the step's, TMPDIR last.
func env(vars []core.EnvVar) []string {
	out := make([]string, len(vars))
	for i, v := range vars {
		out[i] = v.Key + "=" + string(v.Value)
	}
	return out
}

func words(ws []core.Word) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = string(w)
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
