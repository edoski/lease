package darwin

// The membership rules, pure: no build tag, so Linux CI runs their tests.

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// proc is one live process as the table reads it.
type proc struct {
	h          core.ProcHandle
	ppid, pgid int
	exe        string // the executable's path; "" when unreadable
	env        bool   // its initial environment is readable
	tmpdir     string // TMPDIR of that environment; "" when unreadable or unset
}

// mark is what a member belongs to: a step of a lease (step "" when its
// TMPDIR names the lease and no closure gives a step), or a call.
type mark struct {
	key  core.Key
	step string
	call core.CallID
}

// member is a live process and its mark. The backend remembers each one it
// spawned or found (§6's stamps) until its process exits. seq orders the
// stamps against table reads, so a scan never prunes a stamp added after
// its table was read.
type member struct {
	h   core.ProcHandle
	m   mark
	seq uint64
}

// resolve applies §6's membership rules to one table of live processes and
// returns every member by pid. The first rule that holds decides:
//
//  1. a stamp whose handle the process still matches;
//  2. (Linux only: the cgroup);
//  3. a readable environment decides alone: a TMPDIR under the root names a
//     step, a lease or a call; any other TMPDIR, or none, names nothing;
//  4. an unreadable environment: the call whose CLI is its parent, else its
//     parent's mark, else its live group leader's.
//
// A process whose executable, or any ancestor's, is in skip is no member.
// skip holds absolute paths with symlinks resolved. calls are the open
// calls' ids, each its CLI's handle.
func resolve(root core.AbsPath, skip map[string]bool, procs []proc, stamps []member, calls []core.CallID) map[int]member {
	r := &resolver{
		root:    root,
		skip:    skip,
		procs:   make(map[int]*proc, len(procs)),
		stamped: map[int]member{},
		clis:    map[int]core.CallID{},
		memo:    map[int]memo{},
		skipped: map[int]bool{},
	}
	for i := range procs {
		r.procs[procs[i].h.Pid] = &procs[i]
	}
	for _, s := range stamps {
		if p, live := r.procs[s.h.Pid]; live && s.h.Same(p.h) {
			r.stamped[s.h.Pid] = s
		}
	}
	for _, id := range calls {
		if h, ok := callHandle(id); ok {
			if p, live := r.procs[h.Pid]; live && h.Same(p.h) {
				r.clis[h.Pid] = id
			}
		}
	}
	out := map[int]member{}
	for pid, p := range r.procs {
		if m, ok := r.of(pid); ok {
			out[pid] = member{h: p.h, m: m}
		}
	}
	return out
}

// skipSet is [members] skip as resolve reads it: each path and the path
// its symlinks resolve to.
func skipSet(skip []core.AbsPath) map[string]bool {
	out := map[string]bool{}
	for _, s := range skip {
		out[string(s)] = true
		if real, err := filepath.EvalSymlinks(string(s)); err == nil {
			out[real] = true
		}
	}
	return out
}

// callHandle reads a call's CLI handle from its id, "<pid>@<startUs>".
func callHandle(id core.CallID) (core.ProcHandle, bool) {
	pid, start, ok := strings.Cut(string(id), "@")
	p, err1 := strconv.Atoi(pid)
	s, err2 := strconv.ParseInt(start, 10, 64)
	if !ok || err1 != nil || err2 != nil || p <= 0 {
		return core.ProcHandle{}, false
	}
	return core.ProcHandle{Pid: p, StartUs: s}, true
}

type memo struct {
	m    mark
	ok   bool
	done bool
}

type resolver struct {
	root    core.AbsPath
	skip    map[string]bool
	procs   map[int]*proc
	stamped map[int]member // stamps of live processes
	clis    map[int]core.CallID
	memo    map[int]memo
	skipped map[int]bool
}

func (r *resolver) of(pid int) (mark, bool) {
	if m, seen := r.memo[pid]; seen {
		return m.m, m.ok && m.done // a cycle in progress names nothing
	}
	r.memo[pid] = memo{}
	m, ok := r.resolve(pid)
	r.memo[pid] = memo{m: m, ok: ok, done: true}
	return m, ok
}

func (r *resolver) resolve(pid int) (mark, bool) {
	p := r.procs[pid]
	if p == nil || r.isSkipped(pid, 0) {
		return mark{}, false
	}
	if s, ok := r.stamped[pid]; ok {
		return s.m, true
	}
	if p.env {
		k, step, call, ok := platform.MarkOfTmp(r.root, p.tmpdir)
		if !ok {
			return mark{}, false
		}
		m := mark{key: k, step: step, call: call}
		if call == "" && step == "" {
			if c, ok := r.closure(p); ok && c.call == "" && c.key == k {
				return c, true
			}
		}
		return m, true
	}
	return r.closure(p)
}

func (r *resolver) closure(p *proc) (mark, bool) {
	if id, ok := r.clis[p.ppid]; ok {
		return mark{call: id}, true
	}
	if p.ppid > 1 {
		if m, ok := r.of(p.ppid); ok {
			return m, true
		}
	}
	if p.pgid > 1 && p.pgid != p.h.Pid {
		return r.of(p.pgid)
	}
	return mark{}, false
}

// isSkipped: its executable or an ancestor's is a shared daemon.
func (r *resolver) isSkipped(pid, depth int) bool {
	if v, seen := r.skipped[pid]; seen {
		return v
	}
	p := r.procs[pid]
	if p == nil || pid <= 1 || depth > 64 {
		return false
	}
	v := p.exe != "" && r.skip[p.exe] || r.isSkipped(p.ppid, depth+1)
	r.skipped[pid] = v
	return v
}

// remember folds a scan's members into the stamps, as seq, and drops each
// stamp whose process the scan's table, read at gen, shows gone. A stamp
// added after the table was read (seq > gen) is kept: a spawn during the
// read is not in the table, and only a later scan may prune it. It reports
// whether the set changed, so the backend persists only then.
func remember(stamps []member, found map[int]member, procs []proc, gen, seq uint64) ([]member, bool) {
	live := map[int]core.ProcHandle{}
	for _, p := range procs {
		live[p.h.Pid] = p.h
	}
	var out []member
	have := map[core.ProcHandle]bool{}
	changed := false
	for _, s := range stamps {
		if h, ok := live[s.h.Pid]; s.seq > gen || ok && s.h.Same(h) {
			out = append(out, s)
			have[s.h] = true
			continue
		}
		changed = true
	}
	pids := make([]int, 0, len(found))
	for pid := range found {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	for _, pid := range pids {
		m := found[pid]
		if !have[m.h] {
			m.seq = seq
			out = append(out, m)
			have[m.h] = true
			changed = true
		}
	}
	return out, changed
}
