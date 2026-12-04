package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// jobStep is a job: run to its exit, its output read; a launcher's leaves
// stay in its unit. A restart reruns it over a converging launcher's
// leaves, and stops them first otherwise. It stops by its hook and TERM.
type jobStep struct {
	m *Machine
	j core.Job
}

func (s jobStep) start(ctx context.Context, e core.StartStep) (core.StepRun, error) {
	m, st, cwd := s.m, s.j, string(e.Cwd)
	converge := st.Leaves && st.Converges && e.Restart
	if e.Restart && !converge {
		if err := m.stopProcs(e.Key, st.Name, st.Stop, "TERM", 0, e.Hook, e.Env, cwd); err != nil {
			return nil, failAs(core.KindStopFailed, err)
		}
	}
	out, err := s.run(ctx, e, cwd)
	if err != nil && converge {
		// the rerun over live leftovers failed: stop them, hook first, run once more (§2.2)
		if kerr := m.stopProcs(e.Key, st.Name, st.Stop, "TERM", 0, true, e.Env, cwd); kerr != nil {
			return nil, &ranErr{err: &causeErr{killedAfter(causeOf(err), kerr)}, keep: true}
		}
		out, err = s.run(ctx, e, cwd)
	}
	if err != nil {
		return nil, &ranErr{err: err, keep: converge}
	}
	hash, err := m.inputs(string(e.Checkout), st.Inputs)
	if err != nil {
		return nil, failAs(core.KindJob, err)
	}
	return core.JobDone{InputsHash: hash, Out: out}, nil
}

func (s jobStep) stop(_ context.Context, e core.StopStep) error {
	return s.m.stopProcs(e.Key, s.j.Name, s.j.Stop, "TERM", 0, true, e.Env, string(e.Cwd))
}

func (s jobStep) delete(_ context.Context, e core.DeleteStep) error {
	return s.m.p.Kill(e.Key, s.j.Name, "TERM", Grace)
}

// run runs the job to its end and reads its output; a launcher's leaves
// stay in its unit. A JSON job's stdout is a file in the lease's folder,
// read when the job exits: a pipe would be inherited by the leaves, and
// with the daemon gone their next write to it would kill them (EPIPE).
func (s jobStep) run(ctx context.Context, e core.StartStep, cwd string) (map[string]string, error) {
	m, st := s.m, s.j
	var stdout *os.File
	outPath := filepath.Join(LogDir(m.root, e.Key), st.Name+".out")
	if st.Output.Kind == core.OutputJSON {
		os.MkdirAll(filepath.Dir(outPath), 0o700)
		f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		stdout = f
	}
	x, err := m.runToExit(ctx, e.Key, st.Name, launch{exe: st.Exe, argv: st.Argv, env: e.Env, cwd: cwd, stdout: stdout})
	var over *platform.Overran
	if errors.As(err, &over) {
		c := core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("job %s not done within %ds", st.Name, e.Within)}
		return nil, &causeErr{killedAfter(c, over.Kill)}
	}
	if err != nil {
		return nil, err
	}
	var printed []byte
	if stdout != nil {
		printed, _ = os.ReadFile(outPath) // at the exit: what the job printed, before any leaf writes
	}
	if x.Code != 0 || x.Signal != "" {
		return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: fmt.Sprintf("%s exited %d%s", st.Name, x.Code, SigText(x.Signal))}}
	}
	if err := m.ready(ctx, e.Key, st.Name, st.Ready, e.ReadyPort, e.Env, nil); err != nil {
		return nil, err
	}
	switch st.Output.Kind {
	case core.OutputJSON:
		return flatten(lastJSON(printed))
	case core.OutputFile:
		b, err := os.ReadFile(st.Output.File.String())
		if err != nil {
			return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: fmt.Sprintf("%s wrote no %s", st.Name, st.Output.File)}}
		}
		return flatten(b)
	case core.OutputNone:
	}
	return map[string]string{}, nil
}

// lastJSON is the JSON document a job printed: its whole stdout, or failing
// that its last line that parses.
func lastJSON(b []byte) []byte {
	if json.Valid(bytes.TrimSpace(b)) {
		return bytes.TrimSpace(b)
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if l := bytes.TrimSpace(lines[i]); len(l) > 0 && json.Valid(l) {
			return l
		}
	}
	return nil
}

// flatten turns a JSON document into ${out.<path>} values: each scalar by
// its dotted path, arrays by index.
func flatten(b []byte) (map[string]string, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, &causeErr{core.Cause{Kind: core.KindJob, Line: "its output is no JSON document"}}
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		key := func(k string) string {
			if prefix == "" {
				return k
			}
			return prefix + "." + k
		}
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(key(k), x)
			}
		case []any:
			for i, x := range v {
				walk(key(strconv.Itoa(i)), x)
			}
		case string:
			out[prefix] = v
		case float64:
			out[prefix] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			out[prefix] = strconv.FormatBool(v)
		case nil:
		}
	}
	walk("", v)
	return out, nil
}
