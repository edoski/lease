package core

import (
	"fmt"
	"strings"
)

// Exports is what get prints and run merges: LEASE first, then the plan's
// exports expanded against the state.
func Exports(s *State, l *Lease) ([]EnvVar, error) { return expandExports(s, l) }

// StopFailedLine is the error line of a stop or delete that left something
// running (§4.2): what every request waiting on it is answered with.
func StopFailedLine(id LeaseID, step string, c Cause) string {
	return fmt.Sprintf("%s: %s: %s %s; next: lease rm %s", StopFailed, id, step, c.Line, id)
}

// Stuck is the error line of a lease that a failed stop left Degraded, or a
// failed delete left stuck in Deleting; false for any other lease.
func Stuck(l *Lease) (string, bool) {
	switch st := l.State.(type) {
	case Degraded:
		if st.Cause.Kind == StopFailed {
			return StopFailedLine(l.ID, st.Step, st.Cause), true
		}
	case Deleting:
		if st.Stuck != nil {
			step := "folder"
			if st.Next >= 0 && st.Next < len(l.Plan.Steps) {
				step = l.Plan.Steps[st.Next].StepName()
			}
			return StopFailedLine(l.ID, step, *st.Stuck), true
		}
	default:
	}
	return "", false
}

// StateName is a lease state's name as `lease ls` prints it.
func StateName(st LeaseState) string { return kindOf(st) }

// ParseProbe reads a client's readiness hook: tcp:<port>, http:<port>/<path>
// or cmd:<argv>, where <port> is a port's name or number (§5.4).
func ParseProbe(s string) (Probe, error) {
	if s == "" {
		return ProbeNone{}, nil
	}
	kind, rest, _ := strings.Cut(s, ":")
	switch kind {
	case "tcp":
		if rest != "" {
			return ProbeTCP{Port: rest}, nil
		}
	case "http":
		port, path, _ := strings.Cut(rest, "/")
		if port != "" {
			return ProbeHTTP{Port: port, Path: "/" + path}, nil
		}
	case "cmd":
		var argv []Word
		for _, w := range strings.Fields(rest) {
			argv = append(argv, Word(w))
		}
		if len(argv) > 0 {
			return ProbeCmd{Argv: argv}, nil
		}
	}
	return nil, fmt.Errorf("ready %q is not tcp:<port>, http:<port>/<path> or cmd:<argv>", s)
}

// EnvOf is the expanded environment of a lease's step or added proc, by
// name: what its stop hook runs with. False when the lease has no such step.
func EnvOf(s *State, l *Lease, name string) ([]EnvVar, bool) {
	for _, st := range l.Plan.Steps {
		if st.StepName() == name {
			x, err := expandStep(s, l, st)
			if err != nil {
				return stepEnv(s, l, st), true
			}
			return stepEnv(s, l, x), true
		}
	}
	if a, ok := l.Added[name]; ok {
		return stepEnv(s, l, a.Step), true
	}
	return nil, false
}

// ExpandStep is a step with its runtime templates expanded, as its start
// gets it: what its stop hook runs.
func ExpandStep(s *State, l *Lease, st Step) (Step, error) { return expandStep(s, l, st) }

// Candidates are the next n band ports a claim could take: neither claimed
// nor known busy. The daemon probes them and reports the busy ones (Busy).
func Candidates(s *State, n int) []uint16 {
	var out []uint16
	for p := BandLow; p <= BandHigh && len(out) < n; p++ {
		if _, taken := s.Ports[p]; !taken && !s.busy[p] {
			out = append(out, p)
		}
	}
	return out
}
