package core

import (
	"fmt"
	"strings"
)

// Exports is what get prints and run merges: LEASE first, then the plan's
// exports expanded against the state.
func Exports(s *State, l *Lease) ([]EnvVar, error) { return expandExports(s, l) }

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
