package core

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// Class is the kind of a failure an agent reads: the word after "lease: "
// on its line (§4.2), and through Exit the CLI's exit code (§4.1).
type Class string

const (
	ClassRefused       Class = "refused"
	ClassGone          Class = "gone"
	ClassConflict      Class = "conflict"
	ClassNoRecipe      Class = "no-recipe"
	ClassContract      Class = "contract"
	ClassToolchain     Class = "toolchain"
	ClassWaiting       Class = "waiting"
	ClassStartFailed   Class = "start-failed"
	ClassStopFailed    Class = "stop-failed"
	ClassForeign       Class = "foreign"
	ClassMismatch      Class = "mismatch"
	ClassUnsatisfiable Class = "unsatisfiable"
	ClassUnavailable   Class = "unavailable"
)

// Exit is the class's exit code (§4.1); `run` and `exec` answer 125 for a
// lease that failed before the command instead.
func (c Class) Exit() int {
	switch c {
	case ClassWaiting:
		return 3
	case ClassStartFailed, ClassStopFailed:
		return 4
	case ClassForeign:
		return 5
	case ClassMismatch, ClassUnsatisfiable:
		return 6
	case ClassUnavailable:
		return 7
	case ClassRefused, ClassGone, ClassConflict, ClassNoRecipe, ClassContract, ClassToolchain:
	}
	return 2
}

// Refusal is a failure as an agent reads it: one line, `<class>: <cause>;
// next: <command>` (§4.2). Lease, Step and Port are the facts a class's
// default next command names; Next, when set, replaces that default. Its
// JSON names are lease-client/1's refusal (design §5.4): a rename is
// lease-client/2.
type Refusal struct {
	Class Class   `json:"class"`
	Cause string  `json:"cause"`
	Next  string  `json:"next,omitempty"`
	Lease LeaseID `json:"lease,omitempty"`
	Step  string  `json:"step,omitempty"`
	Port  uint16  `json:"port,omitempty"`
}

// Line is the line an agent reads (§4.2): "lease: " and Error().
func (r *Refusal) Line() string { return "lease: " + r.Error() }

// Error is the line after "lease: ".
func (r *Refusal) Error() string {
	line := string(r.Class) + ": " + r.Cause
	if next := r.next(); next != "" {
		line += "; next: " + next
	}
	return line
}

// MarshalJSON writes r with Next resolved, its class's default filled in
// when none was set, so whoever reads it renders Error() from the JSON
// alone and copies none of next's rules (design §5.4).
func (r Refusal) MarshalJSON() ([]byte, error) {
	type plain Refusal // no MarshalJSON: no recursion
	p := plain(r)
	p.Next = r.next()
	return json.Marshal(p)
}

// anotherName is a client conflict's next: the clash is a name the lease
// added, which the client's next call names differently (§5.4).
const anotherName = "call it with another name"

func (r *Refusal) next() string {
	if r.Next != "" {
		return r.Next
	}
	switch r.Class {
	case ClassGone:
		return "lease ls"
	case ClassConflict:
		return "lease get <recipe> name=<another name>"
	case ClassWaiting:
		return "rerun the same command"
	case ClassStartFailed:
		switch {
		case r.Lease == "":
		case r.Step == "":
			return "lease logs " + string(r.Lease)
		default:
			return "lease logs " + string(r.Lease) + " " + r.Step
		}
	case ClassStopFailed:
		if r.Lease != "" {
			return "lease rm " + string(r.Lease)
		}
	case ClassForeign:
		if r.Port == 0 {
			return "lease why <port>"
		}
		return "lease why " + strconv.Itoa(int(r.Port))
	case ClassMismatch:
		return "ask for what the machine resolves"
	case ClassRefused, ClassNoRecipe, ClassContract, ClassToolchain, ClassUnsatisfiable, ClassUnavailable:
	}
	return ""
}

// Refuse is a refusal of class c whose cause is the formatted sentence.
func Refuse(c Class, format string, a ...any) *Refusal {
	return &Refusal{Class: c, Cause: fmt.Sprintf(format, a...)}
}

// stepRefusal is what a step's failure with cause c answers its waiters:
// a failed start, a failed stop, a foreign listener or a mismatch, named by
// lease and step. A start-failed line also names the cause's kind. The
// cause's own next command, when it has one, replaces the class's.
func stepRefusal(id LeaseID, step string, c Cause) *Refusal {
	class := c.Class()
	cause := string(id) + ": " + step + " " + c.Line
	if class == ClassStartFailed {
		cause = string(id) + ": " + string(c.Kind) + ": " + step + " " + c.Line
	}
	return &Refusal{Class: class, Cause: cause, Next: c.Next, Lease: id, Step: step}
}
