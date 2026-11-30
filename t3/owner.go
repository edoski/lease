// Package t3 answers lease-owner/1 for T3 Code's owners: it reads T3's state
// database read-only, at one pinned schema, and classifies each owner as
// active, ended or unknown (docs/design.md §5.3).
package t3

import (
	"errors"
	"strings"
)

// Scheme is the owner scheme lease-t3 registers.
const Scheme = "t3"

// Owner is a parsed T3 owner: a thread, or a helper (a Claude Code subagent)
// of a thread.
//
//	t3:thread/<thread-id>
//	t3:thread/<thread-id>/agent/<agent-id>
type Owner struct {
	Thread string
	Agent  string // "" for the thread itself
}

func (o Owner) String() string {
	s := Scheme + ":thread/" + o.Thread
	if o.Agent != "" {
		s += "/agent/" + o.Agent
	}
	return s
}

// ThreadOwner is the owner URI of a thread, as machine config builds it from
// $T3CODE_THREAD_ID.
func ThreadOwner(thread string) string { return Owner{Thread: thread}.String() }

// ParseOwner parses a t3 owner URI. Thread ids hold ':' and '%' but never '/',
// whitespace or quotes (measured over every thread in T3's record).
func ParseOwner(s string) (Owner, error) {
	rest, ok := strings.CutPrefix(s, Scheme+":thread/")
	if !ok {
		return Owner{}, errors.New("not a t3:thread/ owner")
	}
	thread, agent, isHelper := strings.Cut(rest, "/agent/")
	o := Owner{Thread: thread, Agent: agent}
	if !validID(thread) || (isHelper && !validID(agent)) {
		return Owner{}, errors.New("malformed t3 owner")
	}
	return o, nil
}

func validID(s string) bool {
	return s != "" && len(s) <= 400 && !strings.ContainsAny(s, "/ \t\r\n'\"\\$`")
}
