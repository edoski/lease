// Package view renders the daemon's state for the verbs that only read: ls,
// why, logs, owns, the real-OS suite's snapshot and lease doctor's daemon
// half. It takes a state and returns text; the daemon serves the requests
// and hands it a copy of the state, off the loop.
package view

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// View reads the machine for what the state does not hold: the load, a
// pid's membership, a lease's folder and logs.
type View struct {
	Root     core.AbsPath
	Platform platform.Platform
	Clock    func() time.Time
}

func (d View) leaseDir(k core.Key) string { return machine.LeaseDir(d.Root, k) }

// CopyState is a deep copy of what the read verbs use.
func CopyState(s *core.State) *core.State {
	out := core.NewState()
	for id, l := range s.Leases {
		c := l.Clone()
		out.Leases[id] = &c
	}
	for id, c := range s.Calls {
		x := c.Clone()
		out.Calls[id] = &x
	}
	for o, a := range s.Answers {
		out.Answers[o] = a
	}
	for p, c := range s.Ports {
		out.Ports[p] = c
	}
	out.Queue = slices.Clone(s.Queue)
	return out
}

func (d View) ago(t core.Instant) string {
	if t == 0 {
		return "-"
	}
	since := d.Clock().Sub(time.UnixMicro(int64(t)))
	switch {
	case since < time.Minute:
		return fmt.Sprintf("%ds", int(since.Seconds()))
	case since < time.Hour:
		return fmt.Sprintf("%dm", int(since.Minutes()))
	case since < 48*time.Hour:
		return fmt.Sprintf("%dh", int(since.Hours()))
	}
	return fmt.Sprintf("%dd", int(since.Hours()/24))
}

func sorted(st *core.State) []*core.Lease {
	ls := make([]*core.Lease, 0, len(st.Leases))
	for _, l := range st.Leases {
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].ID < ls[j].ID })
	return ls
}

// CPU is the machine's CPU over the sampler's last interval, recorded
// while any call is open (§4.4); zero when none is.
type CPU struct {
	Cores int
	Busy  core.Milli
}

// Ls: id name state idle exports-head owner age; --all adds every lease,
// its owner's why, holders, quiet, the CPU, load and folder size (§4.1).
func (d View) Ls(st *core.State, all bool, owner core.OwnerURI, cpu CPU) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-24s %-16s %-9s %-5s %-40s %s\n", "ID", "NAME", "STATE", "IDLE", "EXPORTS", "OWNER")
	for _, l := range sorted(st) {
		if !all && l.Owner != owner {
			continue
		}
		ex, _ := core.Exports(st, l)
		head := "-"
		if len(ex) > 1 {
			head = ex[1].Key + "=" + ex[1].Value.String()
			if len(head) > 40 {
				head = head[:39] + "…"
			}
		}
		fmt.Fprintf(&b, "%-24s %-16s %-9s %-5s %-40s %s\n", l.ID, l.Name, core.StateName(l.State), d.ago(l.LastUse), head, l.Owner)
		if rf := core.Stuck(l); rf != nil {
			fmt.Fprintf(&b, "    %s\n", rf.Error())
		}
		if all {
			why, holders := ownerAndHolders(st, l)
			fmt.Fprintf(&b, "    owner: %s; holders: %s; want: %s; folder: %s\n", why, orNone(holders), gradeText(core.Want(st, l)), sizeText(Size(d.leaseDir(l.Key))))
		}
	}
	if all {
		b.WriteString(d.admission(st))
		if cpu.Cores > 0 {
			fmt.Fprintf(&b, "cpu: %s/%d cores busy\n", cores(cpu.Busy), cpu.Cores)
		}
		fmt.Fprintf(&b, "load: %s\n", d.Platform.Load())
	}
	return b.String()
}

// admission is one line per quiet call, held first, then the queue in its
// order (§4.4).
func (d View) admission(st *core.State) string {
	var b strings.Builder
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		c := st.Calls[id]
		if _, ok := c.Admission.(core.QuietHeld); ok {
			fmt.Fprintf(&b, "quiet: %s %s, by %s\n", id, d.quiet(st, c), c.Owner)
		}
	}
	for _, id := range st.Queue {
		if c := st.Calls[id]; c != nil {
			fmt.Fprintf(&b, "quiet: %s %s, by %s\n", id, d.quiet(st, c), c.Owner)
		}
	}
	return b.String()
}

// quiet is where a quiet call stands: "held 4m[, urgent: <why>][,
// disturbed by <n>]" or "waiting[, urgent: <why>], <n> ahead"; "" for
// light work.
func (d View) quiet(st *core.State, c *core.Call) string {
	urgent := func(why string) string {
		if why == "" {
			return ""
		}
		return ", urgent: " + why
	}
	switch a := c.Admission.(type) {
	case core.QuietHeld:
		s := "held " + d.ago(a.Since) + urgent(a.Urgent)
		if a.Disturbed > 0 {
			s += fmt.Sprintf(", disturbed by %d", a.Disturbed)
		}
		return s
	case core.QuietWaiting:
		return fmt.Sprintf("waiting%s, %d ahead", urgent(a.Urgent), slices.Index(st.Queue, c.ID))
	case core.Light:
	}
	return ""
}

// cores is milli-cores as cores, to a tenth.
func cores(m core.Milli) string { return strconv.FormatFloat(float64(m)/1000, 'f', 1, 64) }

func orNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

func holderText(h core.Holder) string {
	switch h := h.(type) {
	case core.HeldByOwner:
		return h.URI.String()
	case core.HeldByLease:
		return "lease " + string(h.ID)
	case core.HeldByCall:
		return "call " + string(h.ID)
	}
	return "?"
}

func gradeText(g core.Grade) string {
	switch g {
	case core.GradeRun:
		return "run"
	case core.GradeShed:
		return "shed"
	case core.GradeDelete:
	}
	return "delete"
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// Why: a lease's owner, holders, state, resolved versions and tools; a pid,
// port or path no lease owns is "not leased", with its listener (§4.1).
func (d View) Why(st *core.State, what string) string {
	if l := st.Leases[core.LeaseID(what)]; l != nil {
		return d.whyLease(st, l)
	}
	if n, err := strconv.Atoi(what); err == nil && n > 0 {
		if c, ok := st.Ports[uint16(n)]; ok && n <= 65535 {
			switch c := c.(type) {
			case core.ClaimedByLease:
				if l := st.Leases[c.ID]; l != nil {
					return fmt.Sprintf("port %d is claimed by %s\n%s", n, c.ID, d.whyLease(st, l))
				}
				return fmt.Sprintf("port %d is claimed by %s\n", n, c.ID)
			case core.ClaimedByCall:
				return fmt.Sprintf("port %d is claimed by call %s\n", n, c.ID)
			}
		}
		if m, h, ok := d.Platform.MemberOf(n); ok {
			switch m := m.(type) {
			case core.LeaseMark:
				if l := st.Leases[m.ID]; l != nil {
					return fmt.Sprintf("pid %d (%s) is step %s of %s\n%s", n, d.name(h.Pid), m.Step, m.ID, d.whyLease(st, l))
				}
			case core.CallMark:
				owner, quiet := "?", ""
				if c := st.Calls[m.ID]; c != nil {
					owner = c.Owner.String()
					if q := d.quiet(st, c); q != "" {
						quiet = "; quiet " + q
					}
				}
				return fmt.Sprintf("pid %d (%s) runs in call %s of %s%s\n", n, d.name(h.Pid), m.ID, owner, quiet)
			}
		}
		if n <= 65535 {
			if pid, cmd := d.portListener(uint16(n)); pid > 0 {
				return fmt.Sprintf("not leased: port %d answers from pid %d (%s)\n", n, pid, cmd)
			}
		}
		if name := d.name(n); name != "?" {
			return fmt.Sprintf("not leased: pid %d (%s)\n", n, name)
		}
		return fmt.Sprintf("not leased: nothing answers on %d\n", n)
	}
	if abs, err := filepath.Abs(what); err == nil {
		rel, err := filepath.Rel(string(d.Root), abs)
		if err == nil && !strings.HasPrefix(rel, "..") {
			k := core.Key(strings.Split(rel, string(filepath.Separator))[0])
			for _, l := range st.Leases {
				if l.Key == k {
					return fmt.Sprintf("%s is in %s's folder\n%s", abs, l.ID, d.whyLease(st, l))
				}
			}
		}
		return fmt.Sprintf("not leased: %s\n", abs)
	}
	return "not leased: " + what + "\n"
}

// ownerAndHolders is a lease's owner answer, "unknown" when it has none,
// and its holders, sorted.
func ownerAndHolders(st *core.State, l *core.Lease) (string, []string) {
	why := st.Answers[l.Owner].Why
	if why == "" {
		why = "unknown"
	}
	var holders []string
	for h := range l.Holds {
		holders = append(holders, holderText(h))
	}
	sort.Strings(holders)
	return why, holders
}

func (d View) whyLease(st *core.State, l *core.Lease) string {
	var b strings.Builder
	why, holders := ownerAndHolders(st, l)
	fmt.Fprintf(&b, "lease %s (%s), %s, owner %s (%s)\n", l.ID, l.Ident, core.StateName(l.State), l.Owner, why)
	if f, ok := l.State.(core.Failed); ok {
		fmt.Fprintf(&b, "failed: %s: %s %s\n", f.Step, f.Cause.Kind, f.Cause.Line)
	}
	if dg, ok := l.State.(core.Degraded); ok {
		fmt.Fprintf(&b, "degraded: %s: %s %s\n", dg.Step, dg.Cause.Kind, dg.Cause.Line)
	}
	if core.IsDeleting(l.State) {
		if rf := core.Stuck(l); rf != nil {
			fmt.Fprintf(&b, "deleting, stuck: %s\n", rf.Error())
		}
	}
	fmt.Fprintf(&b, "holders: %s; want: %s; idle %s\n", orNone(holders), gradeText(core.Want(st, l)), d.ago(l.LastUse))
	if l.Plan.Source.Checkout != "" {
		fmt.Fprintf(&b, "source: %s at %s\n", l.Plan.Source.Path, Short(l.Plan.Source.Head))
	}
	var res []string
	for k, v := range l.Plan.Resolved {
		res = append(res, k+"="+v)
	}
	sort.Strings(res)
	if len(res) > 0 {
		fmt.Fprintf(&b, "resolved: %s\n", strings.Join(res, " "))
	}
	for i, s := range l.Plan.Steps {
		fmt.Fprintf(&b, "  %-12s %s\n", s.StepName(), runText(l.Runs[i]))
	}
	for name, a := range l.Added {
		fmt.Fprintf(&b, "  %-12s %s (added)\n", name, runText(a.Run))
	}
	b.WriteString("folder: " + d.leaseDir(l.Key) + "\n")
	return b.String()
}

func runText(r core.StepRun) string {
	switch r := r.(type) {
	case core.NotYet:
		return "not yet"
	case core.DirMade:
		return string(r.Path)
	case core.PortClaimed:
		return "port " + strconv.Itoa(int(r.Port))
	case core.ProcUp:
		return fmt.Sprintf("up, pid %d", r.H.Pid)
	case core.ProcDown:
		return fmt.Sprintf("down, exit %d%s", r.Exit.Code, machine.SigText(r.Exit.Signal))
	case core.JobDone:
		if r.Live {
			return "done"
		}
		return "done, not current"
	case core.ObjectUp:
		if r.Running {
			return "running " + r.H.Ref
		}
		return "stopped " + r.H.Ref
	case core.NeedHeld:
		return "holds " + string(r.ID)
	case core.Cloned:
		return "cloned " + string(r.Mode)
	case core.Lost:
		return "may run, its start cut"
	}
	return "?"
}

// Logs prints a lease's step logs, the last Tail lines of each.
func (d View) Logs(l *core.Lease, r *wire.Request) string {
	tail := r.Tail
	if tail <= 0 {
		tail = 40
	}
	dir := machine.LogDir(d.Root, l.Key)
	var names []string
	if r.Step != "" {
		names = []string{r.Step}
	} else {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if n, ok := strings.CutSuffix(e.Name(), ".log"); ok {
				names = append(names, n)
			}
		}
	}
	var b strings.Builder
	for _, n := range names {
		lines := machine.LastLines(filepath.Join(dir, n+".log"), tail, r.Grep)
		if len(names) > 1 {
			fmt.Fprintf(&b, "== %s\n", n)
		}
		for _, line := range lines {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// Owns is the kill guard's lookup: each leased pid among pids, with its
// lease and owner, a call's lease naming its call's owner.
func (d View) Owns(st *core.State, pids []int) []wire.Owned {
	var out []wire.Owned
	for _, pid := range pids {
		m, _, ok := d.Platform.MemberOf(pid)
		lm, isLease := m.(core.LeaseMark)
		if !ok || !isLease {
			continue
		}
		l := st.Leases[lm.ID]
		if l == nil {
			continue
		}
		owner := l.Owner
		if owner.Scheme() == "call" {
			if c := st.Calls[core.CallID(strings.TrimPrefix(owner.String(), "call:"))]; c != nil && !c.Owner.IsZero() {
				owner = c.Owner
			}
		}
		out = append(out, wire.Owned{Pid: pid, Lease: l.ID, Owner: owner.String()})
	}
	return out
}

// Snap is the daemon's state for the real-OS suite.
type Snap struct {
	Pid    int         `json:"pid"`
	Leases []snapLease `json:"leases"`
	Calls  []string    `json:"calls"`
}

type snapLease struct {
	ID    string            `json:"id"`
	Name  string            `json:"name"`
	Key   string            `json:"key"`
	State string            `json:"state"`
	Owner string            `json:"owner"`
	Holds []string          `json:"holds"`
	Runs  map[string]string `json:"runs"`
	Ports map[string]uint16 `json:"ports"`
}

// Snapshot is st as the real-OS suite reads it.
func (d View) Snapshot(st *core.State) Snap {
	out := Snap{Pid: os.Getpid()}
	for _, l := range sorted(st) {
		s := snapLease{ID: string(l.ID), Name: l.Name, Key: string(l.Key), State: core.StateName(l.State), Owner: l.Owner.String(),
			Runs: map[string]string{}, Ports: map[string]uint16{}}
		for h := range l.Holds {
			s.Holds = append(s.Holds, holderText(h))
		}
		slices.Sort(s.Holds)
		for i, st := range l.Plan.Steps {
			s.Runs[st.StepName()] = runText(l.Runs[i])
			if p, ok := l.Runs[i].(core.PortClaimed); ok {
				s.Ports[st.StepName()] = p.Port
			}
		}
		for n, a := range l.Added {
			s.Runs[n] = runText(a.Run)
			if p, ok := a.Run.(core.PortClaimed); ok {
				s.Ports[n] = p.Port
			}
		}
		out.Leases = append(out.Leases, s)
	}
	for id := range st.Calls {
		out.Calls = append(out.Calls, string(id))
	}
	slices.Sort(out.Calls)
	return out
}

// ---------- small helpers ----------

// Size is a folder's size on disk, never following a link.
func Size(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if fi, err := e.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// portListener is the process of this user's that listens on a port no
// lease claims, and its name, over every live process.
func (d View) portListener(port uint16) (int, string) {
	procs, err := d.Platform.Procs()
	if err != nil {
		return 0, ""
	}
	hs := make([]core.ProcHandle, len(procs))
	for i, p := range procs {
		hs[i] = p.H
	}
	pid, ok := d.Platform.ListenerOf(port, hs)
	if !ok {
		return 0, ""
	}
	return pid, nameIn(procs, pid)
}

// name is a live process's command name, "?" for none.
func (d View) name(pid int) string {
	procs, _ := d.Platform.Procs()
	return nameIn(procs, pid)
}

func nameIn(procs []platform.Proc, pid int) string {
	for _, p := range procs {
		if p.H.Pid == pid && p.Name != "" {
			return p.Name
		}
	}
	return "?"
}

// Short is a commit's first seven characters.
func Short(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}
