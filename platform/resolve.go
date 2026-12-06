package platform

// The membership rules, pure: each backend reads its processes, this
// decides which are members, on both OSes and in the fake.

import (
	"path/filepath"
	"slices"

	"github.com/edoski/lease/core"
)

// Proc is one live process as a backend reads it.
type Proc struct {
	H            core.ProcHandle // Unit set when Scope is
	Parent, Pgid int
	Name         string // its command's name, as ps shows it, for messages
	Exe          string // the executable's path; "" when unreadable
	Env          bool   // its initial environment is readable
	Tmpdir       string // TMPDIR of that environment; "" when unreadable or unset
	Scope        Tag    // Linux: the step whose scope holds it (rule 2); nil elsewhere
	Foreign      bool   // another user's: no signal from lease reaches it
}

//go-sumtype:decl Tag

// Tag is what a member belongs to: a step of a lease, or a call.
type Tag interface{ tag() }

// StepTag: step Step of the lease keyed Key; Step is "" when its TMPDIR
// names the lease and no closure gives a step.
type StepTag struct {
	Key  core.Key
	Step string
}

// CallTag: what a call's command runs.
type CallTag struct{ Call core.CallID }

func (StepTag) tag() {}
func (CallTag) tag() {}

// TagIn: t is a member of one of calls or of a lease keyed in keys.
func TagIn(t Tag, calls []core.CallID, keys []core.Key) bool {
	switch t := t.(type) {
	case CallTag:
		return slices.Contains(calls, t.Call)
	case StepTag:
		return slices.Contains(keys, t.Key)
	}
	return false
}

// InLease: t is a member of the lease keyed k, of its step when step is
// set.
func InLease(t Tag, k core.Key, step string) bool {
	s, ok := t.(StepTag)
	return ok && s.Key == k && (step == "" || s.Step == step)
}

// MarkOf is t's mark: a call's, or a step's of the lease idOf names its
// key; false for a key no lease has.
func MarkOf(t Tag, idOf func(core.Key) (core.LeaseID, bool)) (core.Mark, bool) {
	switch t := t.(type) {
	case CallTag:
		return core.CallMark{ID: t.Call}, true
	case StepTag:
		if id, ok := idOf(t.Key); ok {
			return core.LeaseMark{ID: id, Step: t.Step}, true
		}
	}
	return nil, false
}

// Member is a live process, its tag and its command's name.
type Member struct {
	H    core.ProcHandle
	Name string
	Tag  Tag
}

// Handles is the members' handles, in their order.
func Handles(ms []Member) []core.ProcHandle {
	out := make([]core.ProcHandle, len(ms))
	for i, m := range ms {
		out[i] = m.H
	}
	return out
}

// Resolver applies §6's membership rules to one read of the processes. The
// first rule that holds decides:
//
//  1. a stamp whose handle the process still matches;
//  2. the step scope that holds it (Linux);
//  3. a readable TMPDIR under the root: it names a step, a lease or a
//     call;
//  4. any other process lease can signal, its environment hidden, or
//     readable with its TMPDIR moved elsewhere or removed, as a renderer
//     does for its browser and encoder: the call whose CLI is its parent,
//     else its parent's tag, else its live group leader's. What a member
//     starts is its work, whatever environment it gives it.
//
// A process whose executable, or any ancestor's, is in skip is no member.
// It reads each process once, through proc, and only those it needs.
type Resolver struct {
	root    core.AbsPath
	skip    map[string]bool
	proc    func(pid int) (Proc, bool)
	read    map[int]*Proc // nil: not live
	stamps  map[int]Member
	clis    map[int]core.CallID
	memo    map[int]memo
	skipped map[int]bool
	closed  []Member
}

type memo struct {
	t    Tag
	ok   bool
	done bool
}

// NewResolver resolves over proc, which reads one live process (false when
// it is gone, a zombie, or pid 1 or below). skip holds absolute paths with
// symlinks resolved (SkipSet); stamps are what the backend remembers; calls
// are the open calls' ids, each its CLI's handle.
func NewResolver(root core.AbsPath, skip map[string]bool, proc func(int) (Proc, bool), stamps []Member, calls []core.CallID) *Resolver {
	r := &Resolver{root: root, skip: skip, proc: proc, read: map[int]*Proc{}, stamps: map[int]Member{},
		clis: map[int]core.CallID{}, memo: map[int]memo{}, skipped: map[int]bool{}}
	for _, s := range stamps {
		r.stamps[s.H.Pid] = s
	}
	for _, id := range calls {
		if h, ok := id.Handle(); ok {
			if p := r.get(h.Pid); p != nil && h.Same(p.H) {
				r.clis[h.Pid] = id
			}
		}
	}
	return r
}

// Table is a resolver's proc over a whole table read at once.
func Table(procs []Proc) func(int) (Proc, bool) {
	by := make(map[int]Proc, len(procs))
	for _, p := range procs {
		by[p.H.Pid] = p
	}
	return func(pid int) (Proc, bool) { p, ok := by[pid]; return p, ok }
}

func (r *Resolver) get(pid int) *Proc {
	if p, seen := r.read[pid]; seen {
		return p
	}
	var out *Proc
	if p, ok := r.proc(pid); ok && pid > 1 {
		out = &p
	}
	r.read[pid] = out
	return out
}

// Of is pid's membership: its handle and name, as read, and its tag.
func (r *Resolver) Of(pid int) (Member, bool) {
	t, ok := r.of(pid)
	if !ok {
		return Member{}, false
	}
	p := r.read[pid]
	return Member{H: p.H, Name: p.Name, Tag: t}, true
}

// Proc is pid as the resolver read it, reading it if it has not.
func (r *Resolver) Proc(pid int) (Proc, bool) {
	if p := r.get(pid); p != nil {
		return *p, true
	}
	return Proc{}, false
}

// Closed is every member rule 4 found, the ones only the closure names.
func (r *Resolver) Closed() []Member { return r.closed }

func (r *Resolver) of(pid int) (Tag, bool) {
	if m, seen := r.memo[pid]; seen {
		return m.t, m.ok && m.done // a cycle in progress names nothing
	}
	r.memo[pid] = memo{}
	t, ok := r.rules(pid)
	r.memo[pid] = memo{t: t, ok: ok, done: true}
	return t, ok
}

func (r *Resolver) rules(pid int) (Tag, bool) {
	p := r.get(pid)
	if p == nil || r.isSkipped(pid, 0) {
		return nil, false
	}
	if s, ok := r.stamps[pid]; ok && s.H.Same(p.H) {
		return s.Tag, true
	}
	if p.Scope != nil {
		return p.Scope, true
	}
	if t, ok := MarkOfTmp(r.root, p.Tmpdir); ok && p.Env {
		if s, lease := t.(StepTag); lease && s.Step == "" { // elsewhere in the lease's folder: the closure names the step
			for _, up := range ups(p) {
				if u, ok := r.of(up); ok {
					if us, ok := u.(StepTag); ok && us.Key == s.Key && us.Step != "" {
						return us, true
					}
				}
			}
		}
		return t, true
	}
	if p.Foreign {
		return nil, false
	}
	t, ok := r.closure(p)
	if ok {
		r.closed = append(r.closed, Member{H: p.H, Name: p.Name, Tag: t})
	}
	return t, ok
}

func (r *Resolver) closure(p *Proc) (Tag, bool) {
	if id, ok := r.clis[p.Parent]; ok {
		return CallTag{id}, true
	}
	for _, up := range ups(p) {
		if t, ok := r.of(up); ok {
			return t, true
		}
	}
	return nil, false
}

// ups is the processes whose tag p's closure takes: its parent, then its
// group leader; never init, nor p itself.
func ups(p *Proc) []int {
	var out []int
	for _, up := range []int{p.Parent, p.Pgid} {
		if up > 1 && up != p.H.Pid {
			out = append(out, up)
		}
	}
	return out
}

// isSkipped: its executable or an ancestor's is a shared daemon.
func (r *Resolver) isSkipped(pid, depth int) bool {
	if len(r.skip) == 0 {
		return false
	}
	if v, seen := r.skipped[pid]; seen {
		return v
	}
	p := r.get(pid)
	if p == nil || depth > 64 {
		return false
	}
	v := p.Exe != "" && r.skip[p.Exe] || r.isSkipped(p.Parent, depth+1)
	r.skipped[pid] = v
	return v
}

// SkipSet is [members] skip as the resolver reads it: each path and the
// path its symlinks resolve to.
func SkipSet(skip []core.AbsPath) map[string]bool {
	out := map[string]bool{}
	for _, s := range skip {
		out[string(s)] = true
		if real, err := filepath.EvalSymlinks(string(s)); err == nil {
			out[real] = true
		}
	}
	return out
}
