//go:build linux

package linux

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

func (p *Linux) Same(h core.ProcHandle) bool {
	st, ok := readStat(h.Pid)
	return ok && !st.dead && h.Same(core.ProcHandle{Pid: h.Pid, StartUs: st.startUs})
}

// scoped is a process a step's scope holds: rule 2.
type scoped struct {
	tag  platform.Tag
	unit string
}

// resolver resolves membership over /proc, reading each process at most
// once and only when a rule needs it. scopes is rule 2 from the cgroup
// tree; nil reads each process's own cgroup.
func (p *Linux) resolver(scopes map[int]scoped) *platform.Resolver {
	p.mu.Lock()
	stamps := slices.Collect(maps.Values(p.stamps))
	p.mu.Unlock()
	return platform.NewResolver(p.cfg.Root, p.skip, func(pid int) (platform.Proc, bool) { return p.proc(pid, scopes) }, stamps, p.calls())
}

// proc reads one live process; false for one gone, a zombie or exiting.
func (p *Linux) proc(pid int, scopes map[int]scoped) (platform.Proc, bool) {
	st, ok := readStat(pid)
	if !ok || st.dead {
		return platform.Proc{}, false
	}
	x := platform.Proc{H: core.ProcHandle{Pid: pid, StartUs: st.startUs}, Parent: st.ppid, Pgid: st.pgrp, Name: st.comm}
	sc, in := scopes[pid]
	if scopes == nil {
		if k, step, unit, ok := p.unitOf(readCgroup(pid)); ok {
			sc, in = scoped{tag: platform.Tag{Key: k, Step: step}, unit: unit}, true
		}
	}
	if in {
		x.Scope, x.H.Unit = sc.tag, sc.unit
	}
	x.Tmpdir, x.Env = readTmp(pid)
	if !x.Env {
		x.Foreign = !killable(pid) // another user's process: lease could not stop it
	}
	if len(p.skip) > 0 {
		x.Exe = readExe(pid)
	}
	return x, true
}

// calls lists the open calls by their folders, <root>/c/<call>/.
func (p *Linux) calls() []core.CallID {
	ents, _ := os.ReadDir(filepath.Join(string(p.cfg.Root), "c"))
	var out []core.CallID
	for _, e := range ents {
		if _, ok := platform.CallHandle(core.CallID(e.Name())); ok && e.IsDir() {
			out = append(out, core.CallID(e.Name()))
		}
	}
	return out
}

// scopes lists the processes in every step scope under the prefix's slice.
func (p *Linux) scopes() (map[int]scoped, error) {
	out := map[int]scoped{}
	sls, err := os.ReadDir(p.base)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, sl := range sls {
		if !sl.IsDir() || !strings.HasSuffix(sl.Name(), ".slice") {
			continue
		}
		scopes, _ := os.ReadDir(p.base + "/" + sl.Name())
		for _, sc := range scopes {
			if !sc.IsDir() {
				continue
			}
			k, step, unit, ok := p.unitOf(p.mgrCg + "/" + p.cfg.Prefix + ".slice/" + sl.Name() + "/" + sc.Name())
			if !ok {
				continue
			}
			for _, pid := range cgroupProcs(p.base + "/" + sl.Name() + "/" + sc.Name()) {
				out[pid] = scoped{tag: platform.Tag{Key: k, Step: step}, unit: unit}
			}
		}
	}
	return out, nil
}

// scan reads and resolves every live process.
func (p *Linux) scan() ([]platform.Proc, map[int]platform.Member, error) {
	scopes, err := p.scopes()
	if err != nil {
		return nil, nil, err
	}
	pids, err := allPids()
	if err != nil {
		return nil, nil, err
	}
	r := p.resolver(scopes)
	var procs []platform.Proc
	found := map[int]platform.Member{}
	for _, pid := range pids {
		if m, ok := r.Of(pid); ok {
			found[pid] = m
		}
		if x, ok := r.Proc(pid); ok {
			procs = append(procs, x)
		}
	}
	p.remember(r.Closed())
	return procs, found, nil
}

// remember keeps what the closure found (rule 4) until the process exits,
// so a process whose parent exits after a scan stays a member. A TMPDIR or
// a scope is read again each time.
func (p *Linux) remember(closed []platform.Member) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, s := range p.stamps {
		if p.exits[pid] == nil && !p.Same(s.H) {
			delete(p.stamps, pid)
		}
	}
	for _, m := range closed {
		if _, ok := p.stamps[m.H.Pid]; !ok {
			p.stamps[m.H.Pid] = m
		}
	}
}

// Members is every live process of the lease and its step, ordered by pid.
func (p *Linux) Members(k core.Key) ([]platform.Member, error) {
	return p.where(func(t platform.Tag) bool { return t.Call == "" && t.Key == k })
}

func (p *Linux) MemberOf(pid int) (core.Mark, core.ProcHandle, bool) {
	r := p.resolver(nil)
	m, ok := r.Of(pid)
	p.remember(r.Closed())
	if !ok {
		return nil, core.ProcHandle{}, false
	}
	if m.Call != "" {
		return core.CallMark{ID: m.Call}, m.H, true
	}
	id, known := p.cfg.IDOf(m.Key)
	if !known {
		return nil, core.ProcHandle{}, false
	}
	return core.LeaseMark{ID: id, Step: m.Step}, m.H, true
}

// where is every member whose tag matches, ordered by pid.
func (p *Linux) where(match func(platform.Tag) bool) ([]platform.Member, error) {
	_, found, err := p.scan()
	if err != nil {
		return nil, err
	}
	var out []platform.Member
	for _, m := range found {
		if match(m.Tag) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b platform.Member) int { return a.H.Pid - b.H.Pid })
	return out, nil
}

// Procs is every live process /proc shows; another user's reads with
// what its owner lets this user read.
func (p *Linux) Procs() ([]platform.Proc, error) {
	scopes, err := p.scopes()
	if err != nil {
		return nil, err
	}
	pids, err := allPids()
	if err != nil {
		return nil, err
	}
	out := make([]platform.Proc, 0, len(pids))
	for _, pid := range pids {
		if x, ok := p.proc(pid, scopes); ok && pid > 1 {
			out = append(out, x)
		}
	}
	return out, nil
}
