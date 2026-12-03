package daemon

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

// read serves the verbs that only read: ls, why, logs, owns, and the
// daemon's own state for the test suite. None of them enters the core.
// They read a copy of the state off the loop, since they may walk folders
// and start ps or lsof, and a ready get must never wait behind them.
func (d *Daemon) read(c *wire.Conn, r *wire.Request) {
	if r.Op == wire.OpLs || r.Op == wire.OpWhy || r.Op == wire.OpLogs {
		d.deliver(core.Hint{}) // a CLI connection asks the owners again (§5.3)
	}
	if r.Op == wire.OpState {
		b, _ := json.Marshal(d.snapshot(d.exe.State()))
		c.Write(wire.Reply{ID: r.ID, Code: wire.ExitOK, Body: b})
		return
	}
	st := copyState(d.exe.State())
	d.lowering++ // the idle exit waits for the reply
	go func() {
		var text string
		code := wire.ExitOK
		switch r.Op {
		case wire.OpLs:
			text = d.ls(st, r)
		case wire.OpWhy:
			text, code = d.why(st, r.What)
		case wire.OpLogs:
			text, code = d.logs(st, r)
		case wire.OpOwns:
			text = d.owns(st, r.Pids)
		}
		c.Write(wire.Reply{ID: r.ID, Code: code, Text: text})
		d.post(func() { d.lowering--; d.maybeIdle() })
	}()
}

// copyState is a deep copy of what the read verbs use.
func copyState(s *core.State) *core.State {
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
	out.QuietQ = slices.Clone(s.QuietQ)
	return out
}

func ago(t core.Instant) string {
	if t == 0 {
		return "-"
	}
	d := time.Since(time.UnixMicro(int64(t)))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func sorted(st *core.State) []*core.Lease {
	ls := make([]*core.Lease, 0, len(st.Leases))
	for _, l := range st.Leases {
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].ID < ls[j].ID })
	return ls
}

// ls: id name state idle exports-head owner age; --all adds every lease,
// its owner's why, holders, quiet, load and folder size (§4.1).
func (d *Daemon) ls(st *core.State, r *wire.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-24s %-16s %-9s %-5s %-40s %s\n", "ID", "NAME", "STATE", "IDLE", "EXPORTS", "OWNER")
	for _, l := range sorted(st) {
		if !r.All && l.Owner.String() != r.Owner {
			continue
		}
		ex, _ := core.Exports(st, l)
		head := "-"
		if len(ex) > 1 {
			head = ex[1].Key + "=" + string(ex[1].Value)
			if len(head) > 40 {
				head = head[:39] + "…"
			}
		}
		fmt.Fprintf(&b, "%-24s %-16s %-9s %-5s %-40s %s\n", l.ID, l.Name, core.StateName(l.State), ago(l.LastUse), head, l.Owner)
		if line, stuck := core.Stuck(l); stuck {
			fmt.Fprintf(&b, "    %s\n", line)
		}
		if r.All {
			a := st.Answers[l.Owner]
			why := a.Why
			if why == "" {
				why = "unknown"
			}
			var holders []string
			for h := range l.Holds {
				holders = append(holders, holderText(h))
			}
			sort.Strings(holders)
			fmt.Fprintf(&b, "    owner: %s; holders: %s; want: %s; folder: %s\n", why, orNone(holders), gradeText(core.Want(st, l)), sizeText(duBytes(d.leaseDir(l.Key))))
		}
	}
	if r.All {
		for _, id := range st.QuietQ {
			c := st.Calls[id]
			if c == nil {
				continue
			}
			fmt.Fprintf(&b, "quiet: %s (%T) by %s\n", id, c.Quiet, c.Owner)
		}
		fmt.Fprintf(&b, "load: %s\n", loadText(d.p.Load()))
	}
	return b.String()
}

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

// why: a lease's owner, holders, state, resolved versions and tools; a pid,
// port or path no lease owns is "not leased", with its listener (§4.1).
func (d *Daemon) why(st *core.State, what string) (string, int) {
	if l := st.Leases[core.LeaseID(what)]; l != nil {
		return d.whyLease(st, l), wire.ExitOK
	}
	if n, err := strconv.Atoi(what); err == nil && n > 0 {
		if c, ok := st.Ports[uint16(n)]; ok && n <= 65535 {
			if c.Lease != "" {
				if l := st.Leases[c.Lease]; l != nil {
					return fmt.Sprintf("port %d is claimed by %s\n%s", n, c.Lease, d.whyLease(st, l)), wire.ExitOK
				}
			}
			return fmt.Sprintf("port %d is claimed by call %s\n", n, c.Call), wire.ExitOK
		}
		if m, h, ok := d.p.MemberOf(n); ok {
			switch m := m.(type) {
			case core.LeaseMark:
				if l := st.Leases[m.ID]; l != nil {
					return fmt.Sprintf("pid %d (%s) is step %s of %s\n%s", n, procName(h.Pid), m.Step, m.ID, d.whyLease(st, l)), wire.ExitOK
				}
			case core.CallMark:
				owner := "?"
				if c := st.Calls[m.ID]; c != nil {
					owner = c.Owner.String()
				}
				return fmt.Sprintf("pid %d (%s) runs in call %s of %s\n", n, procName(h.Pid), m.ID, owner), wire.ExitOK
			}
		}
		if n <= 65535 {
			if pid, cmd := portListener(uint16(n)); pid > 0 {
				return fmt.Sprintf("not leased: port %d answers from pid %d (%s)\n", n, pid, cmd), wire.ExitOK
			}
		}
		if _, err := os.FindProcess(n); err == nil && procName(n) != "?" && procName(n) != "" {
			return fmt.Sprintf("not leased: pid %d (%s)\n", n, procName(n)), wire.ExitOK
		}
		return fmt.Sprintf("not leased: nothing answers on %d\n", n), wire.ExitOK
	}
	if abs, err := filepath.Abs(what); err == nil {
		rel, err := filepath.Rel(string(d.root), abs)
		if err == nil && !strings.HasPrefix(rel, "..") {
			k := core.Key(strings.Split(rel, string(filepath.Separator))[0])
			for _, l := range st.Leases {
				if l.Key == k {
					return fmt.Sprintf("%s is in %s's folder\n%s", abs, l.ID, d.whyLease(st, l)), wire.ExitOK
				}
			}
		}
		return fmt.Sprintf("not leased: %s\n", abs), wire.ExitOK
	}
	return "not leased: " + what + "\n", wire.ExitOK
}

func (d *Daemon) whyLease(st *core.State, l *core.Lease) string {
	var b strings.Builder
	a := st.Answers[l.Owner]
	why := a.Why
	if why == "" {
		why = "unknown"
	}
	var holders []string
	for h := range l.Holds {
		holders = append(holders, holderText(h))
	}
	sort.Strings(holders)
	fmt.Fprintf(&b, "lease %s (%s), %s, owner %s (%s)\n", l.ID, l.Ident, core.StateName(l.State), l.Owner, why)
	if f, ok := l.State.(core.Failed); ok {
		fmt.Fprintf(&b, "failed: %s: %s %s\n", f.Step, f.Cause.Kind, f.Cause.Line)
	}
	if dg, ok := l.State.(core.Degraded); ok {
		fmt.Fprintf(&b, "degraded: %s: %s %s\n", dg.Step, dg.Cause.Kind, dg.Cause.Line)
	}
	if dl, ok := l.State.(core.Deleting); ok && dl.Stuck != nil {
		line, _ := core.Stuck(l)
		fmt.Fprintf(&b, "deleting, stuck: %s\n", line)
	}
	fmt.Fprintf(&b, "holders: %s; want: %s; idle %s\n", orNone(holders), gradeText(core.Want(st, l)), ago(l.LastUse))
	if l.Plan.Source.Checkout != "" {
		fmt.Fprintf(&b, "source: %s at %s\n", l.Plan.Source.Path, short(l.Plan.Source.Head))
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
		return fmt.Sprintf("down, exit %d%s", r.Exit.Code, sigText(r.Exit.Signal))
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
	}
	return "?"
}

// logs prints a lease's step logs, the last Tail lines of each.
func (d *Daemon) logs(st *core.State, r *wire.Request) (string, int) {
	l := leaseIn(st, r.Target, ownerOrZero(r.Owner))
	if l == nil {
		return "lease: gone: no lease " + r.Target + "; next: lease ls\n", wire.ExitRefused
	}
	tail := r.Tail
	if tail <= 0 {
		tail = 40
	}
	dir := filepath.Join(d.leaseDir(l.Key), ".logs")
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
		lines := lastLines(filepath.Join(dir, n+".log"), tail, r.Grep)
		if len(names) > 1 {
			fmt.Fprintf(&b, "== %s\n", n)
		}
		for _, line := range lines {
			b.WriteString(line + "\n")
		}
	}
	return b.String(), wire.ExitOK
}

func ownerOrZero(s string) core.OwnerURI {
	o, _ := core.ParseOwner(s)
	return o
}

// owns is the kill guard's lookup: "<pid> <lease-id> <owner>" per leased
// pid; a call's lease names its call's own owner (docs/lease-t3.md).
func (d *Daemon) owns(st *core.State, pids []int) string {
	var b strings.Builder
	for _, pid := range pids {
		m, _, ok := d.p.MemberOf(pid)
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
		fmt.Fprintf(&b, "%d %s %s\n", pid, l.ID, owner)
	}
	return b.String()
}

// snapshot is the daemon's state for the real-OS suite.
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

type snap struct {
	Pid    int         `json:"pid"`
	Leases []snapLease `json:"leases"`
	Calls  []string    `json:"calls"`
}

func (d *Daemon) snapshot(st *core.State) snap {
	out := snap{Pid: os.Getpid()}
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

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func dirExists(p string) bool { fi, err := os.Lstat(p); return err == nil && fi.IsDir() }

func exec1(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return string(out), err
}

// duBytes is a folder's size on disk, never following a link.
func duBytes(dir string) int64 {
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

// portListener is the OS's own answer for a port no lease claims.
func portListener(port uint16) (int, string) {
	out, err := exec1("lsof", "-nP", "-t", "-iTCP:"+strconv.Itoa(int(port)), "-sTCP:LISTEN")
	if err != nil {
		return 0, ""
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(strings.Split(out, "\n")[0]))
	return pid, procName(pid)
}

// sourceByKey and stepEnvByKey read the state from an effect's goroutine.
func (d *Daemon) sourceByKey(k core.Key) planSource {
	id, _ := d.idOf(k)
	return d.sourceOf(id)
}

func (d *Daemon) stepEnvByKey(k core.Key, step string) []core.EnvVar {
	id, _ := d.idOf(k)
	ch := make(chan []core.EnvVar, 1)
	d.post(func() {
		if l := d.exe.State().Leases[id]; l != nil {
			if e, ok := core.EnvOf(d.exe.State(), l, step); ok {
				ch <- e
				return
			}
		}
		ch <- nil
	})
	return <-ch
}
