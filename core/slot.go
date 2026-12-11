package core

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

// Named slots (§4.4, I23). A run that names a slot runs once it holds it:
// at most Size calls hold a slot at once, and they take it in the order
// they opened. A slot is a unit of the machine an agent declares, such as
// one heavy proof at a time, which nothing in the machine's readings
// shows. A call holds its slot from its grant until its call ends: its
// CLI's exit, however it dies (I12), or its owner read Ended, which ends
// the call and stops its command (settled). A call inside the tree of one
// that holds the same slot holds it through that call, so a holder's own
// work never waits on its holder (I15), and the tree counts once, even
// after the call that took it ends while that work still runs.

// MaxSlotName is the longest slot name, in bytes.
const MaxSlotName = 64

// CheckSlot refuses a --slot a run cannot take: a name that is not 1 to
// MaxSlotName of a-z, 0-9, '-', '.' and '_', starting with a letter or a
// digit; with --quiet, which already runs alone; or on an exec, whose
// lease's unit runs the command, not a slot.
func CheckSlot(name string, quiet, exec bool) *Refusal {
	switch {
	case !slotName(name):
		return &Refusal{Class: ClassRefused, Cause: fmt.Sprintf("bad params: --slot needs a name of 1 to %d bytes: a-z, 0-9, '-', '.' and '_', starting with a letter or a digit", MaxSlotName),
			Next: "lease run --slot <name> -- <cmd…>, such as --slot heavy-proof"}
	case quiet:
		return &Refusal{Class: ClassRefused, Cause: "bad params: --slot with --quiet; a quiet run already holds the whole machine",
			Next: "lease run --quiet -- <cmd…> for a timing, or lease run --slot <name> -- <cmd…>"}
	case exec:
		return &Refusal{Class: ClassRefused, Cause: "bad params: --slot on an exec; a slot is a run's",
			Next: "lease run --slot <name> -- <cmd…>"}
	}
	return nil
}

func slotName(n string) bool {
	if n == "" || len(n) > MaxSlotName {
		return false
	}
	for i, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case i > 0 && (r == '-' || r == '.' || r == '_'):
		default:
			return false
		}
	}
	return true
}

// grantSlots gives each slot to the calls waiting for it, in the order
// they opened, while fewer trees than its size hold it. Once one finds it
// full, none behind it takes it, apart from work inside a holder's tree,
// which takes it at once through that holder. A waiter admission holds
// back keeps its place among runs from outside every running tree: they
// share its admission, and a later one is never let in before an earlier
// one. Only work inside a running tree, which admission never holds back
// (I15), passes it, so a running call never waits on a run that waits for
// it.
func (r *red) grantSlots(held *Call, window, drain bool) {
	s := r.s
	waiting := map[string][]*Call{}
	for id := range s.CallWaits {
		c := s.Calls[id]
		if c == nil || c.Slot == nil || c.Slot.Held != 0 {
			continue
		}
		if _, light := c.Admission.(Light); !light {
			continue
		}
		waiting[c.Slot.Name] = append(waiting[c.Slot.Name], c)
	}
	for _, name := range slices.Sorted(maps.Keys(waiting)) {
		q := waiting[name]
		slices.SortFunc(q, func(a, b *Call) int { return cmp.Or(cmp.Compare(a.Opened, b.Opened), cmp.Compare(a.ID, b.ID)) })
		full, behind := false, false
		for _, c := range q {
			if h := r.holdsThrough(c); h != nil {
				r.grant(c, root(h))
				continue
			}
			if full || len(Holders(s, name)) >= SlotSize(s, c) { // guard:I23
				full = true
				continue
			}
			if behind && !r.inRunningTree(c) { // guard:I23
				continue // a run from outside every tree that opened before it waits: it keeps its place
			}
			if !r.lightAdmitted(c, held, window, drain) {
				behind = behind || !r.inRunningTree(c) // a reserve that has no room for it holds back the runs behind it too
				continue
			}
			r.grant(c, "")
		}
	}
}

// SlotSize is how many calls may hold the slot c names once c holds it:
// the least of c's size and every holder's, so a config changed between
// two opens never lets more hold it than one of them was told.
func SlotSize(s *State, c *Call) int {
	n := c.Slot.Size
	for _, h := range Holders(s, c.Slot.Name) {
		n = min(n, h.Slot.Size)
	}
	return max(1, n)
}

func (r *red) grant(c *Call, via CallID) {
	c.Slot = &Slot{Name: c.Slot.Name, Size: c.Slot.Size, Held: max(r.s.now, 1), Via: via} // 0 is waiting
	r.calls = append(r.calls, JournalCall{Call: c.Clone()})
}

// slotHeld: c names no slot, or holds the one it names.
func slotHeld(c *Call) bool { return c.Slot == nil || c.Slot.Held != 0 }

// holdsThrough is the call c was started inside, at any depth, that holds
// the slot c names; nil if none.
func (r *red) holdsThrough(c *Call) *Call { return HoldsThrough(r.s, c) }

// HoldsThrough is the call c was started inside, at any depth, that holds
// the slot c names; nil if none.
func HoldsThrough(s *State, c *Call) *Call {
	if c.Slot == nil {
		return nil
	}
	for i, a := 0, s.Calls[c.Admitted]; a != nil && i <= len(s.Calls); i, a = i+1, s.Calls[a.Admitted] {
		if a.Slot != nil && a.Slot.Name == c.Slot.Name && a.Slot.Held != 0 {
			return a
		}
	}
	return nil
}

// root is the call a holder's tree holds its slot by: its Via, or itself.
func root(h *Call) CallID {
	if h.Slot.Via != "" {
		return h.Slot.Via
	}
	return h.ID
}

// Holders are the calls that hold the slot name, one per tree that holds
// it: the call that took it, or, once that call has ended while work it
// let in still runs, the first of that work to take it. Sorted by when
// they took it.
func Holders(s *State, name string) []*Call {
	by := map[CallID]*Call{}
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if c.Slot == nil || c.Slot.Name != name || c.Slot.Held == 0 {
			continue
		}
		k := root(c)
		if h := by[k]; h == nil || c.ID == k || h.ID != k && c.Slot.Held < h.Slot.Held {
			by[k] = c
		}
	}
	out := slices.Collect(maps.Values(by))
	slices.SortFunc(out, func(a, b *Call) int { return cmp.Or(cmp.Compare(a.Slot.Held, b.Slot.Held), cmp.Compare(a.ID, b.ID)) })
	return out
}

// SlotWaiting are the calls waiting for the slot name, in the order they
// take it.
func SlotWaiting(s *State, name string) []*Call {
	var out []*Call
	for id := range s.CallWaits {
		c := s.Calls[id]
		if c != nil && c.Slot != nil && c.Slot.Name == name && c.Slot.Held == 0 {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *Call) int { return cmp.Or(cmp.Compare(a.Opened, b.Opened), cmp.Compare(a.ID, b.ID)) })
	return out
}

// Slots are the names of every slot a call holds or waits for, sorted.
func Slots(s *State) []string {
	var out []string
	for _, c := range s.Calls {
		if c.Slot != nil && !slices.Contains(out, c.Slot.Name) {
			out = append(out, c.Slot.Name)
		}
	}
	slices.Sort(out)
	return out
}

// settled ends each call holding or waiting for a slot whose owner the
// batch b read Ended. A holder's read must be fresh, from the owner's
// durable record: its end stops its command and its CLI, which lives on
// and may be about to start the command, and a stopped run, unlike a shed
// lease, does not resume. A waiter has started nothing: one whose CLI
// waits on its open is refused, and its CLI exits on the refusal.
func (r *red) settled(b uint64) {
	s := r.s
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if c == nil || c.Slot == nil || c.Owner.IsZero() || c.Owner.scheme == "call" {
			continue
		}
		a, ok := s.Answers[c.Owner]
		if !ok || a.Batch != b {
			continue
		}
		if a.Effective() == Ended && (a.Fresh || c.Slot.Held == 0) { // guard:I23
			req, waiting := s.CallWaits[id]
			r.endCall(id, c.Slot.Held != 0)
			if waiting {
				r.refuseWith(req, &Refusal{Class: ClassGone, Cause: fmt.Sprintf("slot %s: its owner %s ended", c.Slot.Name, c.Owner),
					Next: "nothing: the owner that asked is done"})
			}
		}
	}
}

// slotOwners are the owners of calls holding or waiting for a slot, which
// owner batches ask as they ask leases' owners.
func slotOwners(s *State) []OwnerURI {
	var out []OwnerURI
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if c.Slot != nil && !c.Owner.IsZero() && c.Owner.scheme != "call" && !slices.Contains(out, c.Owner) {
			out = append(out, c.Owner)
		}
	}
	return out
}

// slotWaiting is a call's line at --max while it waits for its slot: its
// place, and each holder, with its pid, command, owner and how long it has
// held it.
func (r *red) slotWaiting(c *Call) *Refusal {
	s := r.s
	q := SlotWaiting(s, c.Slot.Name)
	cause := fmt.Sprintf("slot %s: %d ahead", c.Slot.Name, max(0, slices.Index(q, c)))
	for _, h := range Holders(s, c.Slot.Name) {
		cause += fmt.Sprintf("; held by %s for %s", RunText(h), duration(since(s.now, h.Slot.Held)))
	}
	return &Refusal{Class: ClassWaiting, Cause: cause, Next: "lease why " + string(c.ID) + ", or rerun with run_in_background and --max 3600"}
}
