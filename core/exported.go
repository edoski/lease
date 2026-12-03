package core

import (
	"fmt"
	"strings"
)

// Exports is what get prints and run merges: LEASE first, then the plan's
// exports expanded against the state.
func Exports(s *State, l *Lease) ([]EnvVar, error) { return expandExports(s, l) }

// Stuck is the refusal of a lease that a failed stop left Degraded, or a
// failed delete left stuck in Deleting; nil for any other lease.
func Stuck(l *Lease) *Refusal {
	switch st := l.State.(type) {
	case Degraded:
		if st.Cause.Kind == KindStopFailed {
			return stepRefusal(l.ID, st.Step, st.Cause)
		}
	case Deleting:
		if st.Stuck != nil {
			return stepRefusal(l.ID, l.Plan.Steps[st.Next].StepName(), *st.Stuck)
		}
	case Removing:
		if st.Stuck != nil {
			return stepRefusal(l.ID, "folder", *st.Stuck)
		}
	default:
	}
	return nil
}

// StateName is a lease state's name as `lease ls` prints it.
func StateName(st LeaseState) string { return kindOf(st) }

// IsStarting: a start is in flight, a step's, a need's lowering or the
// listener check.
func IsStarting(st LeaseState) bool { return kindOf(st) == "starting" }

// IsShedding: a shed's stop, or what was in flight as it began, runs.
func IsShedding(st LeaseState) bool { return kindOf(st) == "shedding" }

// IsDeleting: committed to delete (I5); no use can stop it now.
func IsDeleting(st LeaseState) bool { return kindOf(st) == "deleting" }

// ParseProbe reads a readiness hook, the one parser of the word for a
// recipe's step, a client's spawn and a container: tcp:<port>,
// http:<port>/<path> or cmd:<argv>, where <port> is a port's name, or for
// a client a number (§5.2, §5.4). Whether the port exists is the caller's
// to check.
func ParseProbe(s string) (Probe, error) {
	if s == "" {
		return ProbeNone{}, nil
	}
	kind, rest, _ := strings.Cut(s, ":")
	switch kind {
	case "tcp":
		if rest == "" {
			return nil, fmt.Errorf("ready %q names no port", s)
		}
		return ProbeTCP{Port: rest}, nil
	case "http":
		port, path, _ := strings.Cut(rest, "/")
		if port == "" {
			return nil, fmt.Errorf("ready %q names no port", s)
		}
		return ProbeHTTP{Port: port, Path: "/" + path}, nil
	case "cmd":
		var argv []Word
		for _, w := range strings.Fields(rest) {
			argv = append(argv, Word(w))
		}
		if len(argv) == 0 {
			return nil, fmt.Errorf("ready %q has no command", s)
		}
		return ProbeCmd{Argv: argv}, nil
	}
	return nil, fmt.Errorf("ready %q is not tcp:<port>, http:<port>/<path> or cmd:<argv>", s)
}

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
