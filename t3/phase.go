package t3

// Phase is lease-owner/1's answer for one owner.
type Phase string

const (
	Active  Phase = "active"
	Ended   Phase = "ended"
	Unknown Phase = "unknown"
)

// Thread is what T3's durable record says of one thread.
type Thread struct {
	Found   bool
	Title   string
	Deleted bool    // deleted_at set; T3 deletes softly and keeps the row
	Settled *string // payload settledOverride: nil (never settled), "settled" or "active" (reopened)
}

// Helper is what T3's durable record says of one Claude Code subagent of a
// thread: its row in the thread's subagents, matched by the agent id.
type Helper struct {
	Found  bool
	Status string
}

// helperStatus maps every subagent status pinned in T3's record to a phase.
// A status outside the pin is unknown.
var helperStatus = map[string]Phase{
	"running":     Active,
	"completed":   Ended,
	"failed":      Ended,
	"cancelled":   Ended,
	"interrupted": Ended,
}

// Classify answers one owner from its thread's record and, for a helper, the
// helper's row. Ended only for a settled or deleted thread, or a helper whose
// row has ended or whose thread has; unknown on any doubt.
func Classify(o Owner, t Thread, h Helper) (Phase, string) {
	p, why := classifyThread(t)
	if o.Agent == "" || p != Active {
		return p, why
	}
	if !h.Found {
		return Active, "helper not recorded yet; " + why
	}
	hp, ok := helperStatus[h.Status]
	if !ok {
		return Unknown, "helper status " + quote(h.Status) + " is outside the pinned schema"
	}
	return hp, "helper " + h.Status + " in " + why
}

func classifyThread(t Thread) (Phase, string) {
	switch {
	case !t.Found:
		return Unknown, "no such thread in T3's record"
	case t.Deleted:
		return Ended, "deleted thread " + quote(t.Title)
	case t.Settled == nil || *t.Settled == "active":
		return Active, "open thread " + quote(t.Title)
	case *t.Settled == "settled":
		return Ended, "settled thread " + quote(t.Title)
	default:
		return Unknown, "settledOverride " + quote(*t.Settled) + " is outside the pinned schema"
	}
}

func quote(s string) string {
	if r := []rune(s); len(r) > 80 {
		s = string(r[:77]) + "..."
	}
	return `"` + s + `"`
}
