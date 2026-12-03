package machine

import (
	"errors"
	"fmt"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// A runner's failed start says how the core reads it: a cause it names
// (causeErr, failAs), a kind's failure (kindFailed), or a failure after
// the step's processes ran (ranErr). failure maps each, once.

// causeErr is a failure whose cause the runner names.
type causeErr struct{ c core.Cause }

func (c *causeErr) Error() string { return string(c.c.Kind) + ": " + c.c.Line }

// failAs is err as a cause of kind k, its line err's text.
func failAs(k core.CauseKind, err error) error {
	return &causeErr{core.Cause{Kind: k, Line: err.Error()}}
}

// kindFailed is a kind's failed start of its step, its cause and tail as
// the kind gave them.
type kindFailed struct{ f *kind.Failed }

func (k *kindFailed) Error() string { return string(k.f.Cause.Kind) + ": " + k.f.Cause.Line }

// ranErr is a start that failed after the step's processes ran: what they
// left is KILLed, unless keep, and the step log's tail goes with the cause.
type ranErr struct {
	err  error
	keep bool // a converging launcher keeps what its failed rerun left (§2.2)
}

func (r *ranErr) Error() string { return r.err.Error() }

func ran(err error) error { return &ranErr{err: err} }

// failure is a failed start's cause and tail, for unit's start of k: a
// kind's failure as it gave them; after the step's processes ran, the KILL
// of what they left, folded into the cause when it fails too, and the
// step log's tail; otherwise err's cause, with no tail.
func (m *Machine) failure(k core.Key, unit string, err error) (core.Cause, []string) {
	var kf *kindFailed
	if errors.As(err, &kf) {
		return kf.f.Cause, kf.f.Tail
	}
	var r *ranErr
	if errors.As(err, &r) {
		c := causeOf(r.err)
		if !r.keep {
			c = killedAfter(c, m.p.Kill(k, unit, "KILL", 0))
		}
		return c, m.tail(k, unit)
	}
	return causeOf(err), nil
}

// killedAfter is a failed start's cause once the kill of what it left ran:
// when that kill failed too, the step may still run, and the cause says so,
// so the core keeps it as one that does (§2.2).
func killedAfter(c core.Cause, kill error) core.Cause {
	if kill == nil || c.Kind == core.KindStopFailed {
		return c
	}
	return core.Cause{Kind: core.KindStopFailed, Line: fmt.Sprintf("%v, after %s: %s", kill, c.Kind, c.Line)}
}

// causeOf is err's cause: the one it names, or not-ready.
func causeOf(err error) core.Cause {
	var c *causeErr
	if errors.As(err, &c) {
		return c.c
	}
	return core.Cause{Kind: core.KindNotReady, Line: err.Error()}
}
