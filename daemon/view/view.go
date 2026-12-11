// Package view renders the daemon's state for the verbs that only read: ls,
// why, logs, owns, the real-OS suite's snapshot and lease doctor's daemon
// half. It takes a state and returns text; the daemon serves the requests
// and hands it a copy of the state, off the loop.
package view

import (
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/place"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// View reads the machine for what the state does not hold: the load, a
// pid's membership, a lease's folder and logs.
type View struct {
	Root     core.AbsPath
	Platform platform.Platform
	Clock    func() time.Time
	Torn     string // the torn tail this activation's journal cut, as its log line says it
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
	out.Mem, out.Low, out.Parked = s.Mem, s.Low, slices.Clone(s.Parked)
	maps.Copy(out.CallWaits, s.CallWaits) // which calls wait, so a copy knows which run
	return out
}

// Ago is how long ago t was, as ls prints an age: "-" for none.
func (d View) Ago(t core.Instant) string {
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
		fmt.Fprintf(&b, "%-24s %-16s %-9s %-5s %-40s %s\n", l.ID, l.Name, core.StateName(l.State), d.Ago(l.LastUse), head, l.Owner)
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
		b.WriteString(d.slots(st))
		if cpu.Cores > 0 {
			fmt.Fprintf(&b, "cpu: %s/%d cores busy\n", cores(cpu.Busy), cpu.Cores)
		}
		fmt.Fprintf(&b, "load: %s\n", d.Platform.Load())
		if m := st.Mem; m.Floor > 0 {
			fmt.Fprintf(&b, "memory: %s available, floor %s", core.GiB(m.Avail), core.GiB(m.Floor))
			if st.Low {
				fmt.Fprintf(&b, "; new work from outside running calls waits until %s is", core.GiB(m.Resume()))
			}
			b.WriteString("\n")
		}
		if d.Torn != "" {
			fmt.Fprintf(&b, "journal: %s\n", d.Torn)
		}
	}
	return b.String()
}

// Machine is the machine now as placement reads it (docs/placement.md):
// its load and cores, the sampler's busy cores, memory against the floor,
// and what quiet work does to a new plain run.
func (d View) Machine(st *core.State, cpu CPU) place.State {
	ld := d.Platform.Load()
	m := place.State{Cores: ld.Cores, Load1: float64(ld.Load1Milli) / 1000, Busy: -1, Low: st.Low}
	if cpu.Cores > 0 {
		m.Busy = float64(cpu.Busy) / 1000
	}
	if st.Mem.Floor > 0 || st.Mem.Avail > 0 {
		m.Avail, m.Floor = gib(st.Mem.Avail), gib(st.Mem.Floor)
	}
	for _, c := range st.Calls {
		if _, ok := c.Admission.(core.QuietHeld); ok {
			m.Quiet = place.QuietHeld
			return m
		}
	}
	if len(st.Queue) > 0 {
		m.Quiet = place.QuietWaiting
		if _, draining := core.Drain(st, d.now()); draining {
			m.Quiet = place.QuietDraining
		}
	}
	return m
}

func gib(b core.Bytes) float64 { return math.Round(float64(b)/(1<<30)*10) / 10 }

// admission is one line per quiet call, held first, then the queue in its
// order (§4.4); the head's, once its clocks run, ends with what it waits
// on.
func (d View) admission(st *core.State) string {
	var b strings.Builder
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		c := st.Calls[id]
		if _, ok := c.Admission.(core.QuietHeld); ok {
			fmt.Fprintf(&b, "quiet: %s %s; %s\n", id, d.quiet(st, c), core.RunText(c))
		}
	}
	for i, id := range st.Queue {
		if c := st.Calls[id]; c != nil {
			fmt.Fprintf(&b, "quiet: %s %s; %s", id, d.quiet(st, c), core.RunText(c))
			if w, _ := c.Admission.(core.QuietWaiting); i == 0 && w.Head != 0 {
				b.WriteString("; waits on " + d.outside(st, c))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// slots is one line per named slot a call holds or waits for (§4.4,
// I23): "slot: <name> 1/1: <call> held 4m, <run>; 2 waiting: <call>
// 3m, <call> 1m".
func (d View) slots(st *core.State) string {
	var b strings.Builder
	for _, name := range core.Slots(st) {
		holders, waiting := core.Holders(st, name), core.SlotWaiting(st, name)
		size := 0
		switch {
		case len(waiting) > 0:
			size = core.SlotSize(st, waiting[0]) // what the next run may take it at
		default:
			for i, h := range holders {
				if i == 0 || h.Slot.Size < size {
					size = h.Slot.Size
				}
			}
		}
		fmt.Fprintf(&b, "slot: %s %d/%d", name, len(holders), size)
		for _, h := range holders {
			fmt.Fprintf(&b, ": %s held %s, %s", h.ID, d.Ago(h.Slot.Held), core.RunText(h))
		}
		if len(waiting) > 0 {
			fmt.Fprintf(&b, "; %d waiting:", len(waiting))
			for i, w := range waiting {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, " %s %s", w.ID, d.Ago(w.Opened))
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// slotOf is a call's slot in its why: whether it holds it, and if it
// waits, its place and who holds it; "" for a call with no slot.
func (d View) slotOf(st *core.State, c *core.Call) string {
	if c.Slot == nil {
		return ""
	}
	if c.Slot.Held != 0 {
		if v := c.Slot.Via; v != "" && st.Calls[v] != nil {
			return fmt.Sprintf("slot %s: holds it through call %s\n", c.Slot.Name, v)
		}
		return fmt.Sprintf("slot %s: holds it, since %s\n", c.Slot.Name, d.Ago(c.Slot.Held))
	}
	if _, waits := st.CallWaits[c.ID]; !waits {
		return fmt.Sprintf("slot %s: not held; its CLI stopped waiting\n", c.Slot.Name)
	}
	q := core.SlotWaiting(st, c.Slot.Name)
	var b strings.Builder
	fmt.Fprintf(&b, "slot %s: waiting, %d ahead, at most %d at once\n", c.Slot.Name, slices.Index(q, c), core.SlotSize(st, c))
	for _, h := range core.Holders(st, c.Slot.Name) {
		fmt.Fprintf(&b, "  held by %s, for %s (call %s)\n", core.RunText(h), d.Ago(h.Slot.Held), h.ID)
	}
	return b.String()
}

// quiet is where a quiet call stands: "held 4m[, urgent: <why>][,
// drained]" or "waiting 5m0s[, urgent: <why>], <n>
// ahead[, drains in 12m0s | , draining 3m, refused in 27m0s]"; "" for
// light work.
func (d View) quiet(st *core.State, c *core.Call) string {
	urgent := func(why string) string {
		if why == "" {
			return ""
		}
		return ", urgent: " + why
	}
	keeps := func(alone bool) string { // a hold that keeps the whole machine says nothing more, unless --alone asked for it
		switch {
		case core.Spare(st, c) > 0:
			return fmt.Sprintf(", keeps %d of %d cores", core.Reserve(st, c)/1000, st.Mem.Cores)
		case alone:
			return ", alone"
		}
		return ""
	}
	switch a := c.Admission.(type) {
	case core.QuietHeld:
		s := "held " + d.Ago(a.Since) + keeps(a.Alone) + urgent(a.Urgent)
		if a.Drained {
			s += ", drained"
		}
		return s
	case core.QuietWaiting:
		s := fmt.Sprintf("waiting %s%s%s, %d ahead", d.since(c.Opened), keeps(a.Alone), urgent(a.Urgent), slices.Index(st.Queue, c.ID))
		if a.Head != 0 {
			start := a.Head.Add(core.QuietDrainAfter)
			if d.now() < start {
				return s + ", drains in " + d.until(start)
			}
			return s + ", draining " + d.since(start) + ", refused in " + d.until(start.Add(core.QuietDrainMax))
		}
		return s
	case core.Light:
	}
	return ""
}

// outside is a head's outside work in its ls line: "<n> running outside
// it: <run>, open <dur>, …", the longest open first, three, then a count,
// as its own waiting line names them.
func (d View) outside(st *core.State, head *core.Call) string {
	calls, leases := core.Outside(st, head)
	n := len(calls) + len(leases)
	s := fmt.Sprintf("%d running outside it", n)
	var parts []string
	for _, c := range calls {
		parts = append(parts, fmt.Sprintf("%s, open %s", core.RunText(c), d.Ago(c.Opened)))
	}
	for _, l := range leases {
		parts = append(parts, fmt.Sprintf("%s starting, %s", l.ID, core.Who(l.Owner)))
	}
	if len(parts) > 3 {
		parts = append(parts[:3], fmt.Sprintf("%d more", len(parts)-3))
	}
	if len(parts) > 0 {
		s += ": " + strings.Join(parts, ", ")
	}
	return s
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

// Why: a lease's owner, holders, state, resolved versions and tools; a
// call, by its id or its CLI's pid, and what it waits on; a pid, port or
// path no lease owns is "not leased", with its listener (§4.1).
func (d View) Why(st *core.State, what string) string {
	if l := st.Leases[core.LeaseID(what)]; l != nil {
		return d.whyLease(st, l)
	}
	if c := st.Calls[core.CallID(what)]; c != nil {
		return d.whyCall(st, c)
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
		for _, id := range slices.Sorted(maps.Keys(st.Calls)) { // a call's CLI, after the ports a refusal names
			if c := st.Calls[id]; c.CLI.Pid == n {
				return d.whyCall(st, c)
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

// whyCall is a call's class and state and, while it waits on quiet work,
// what it waits on: the hold or the drain ahead of it, each run and each
// starting lease from outside the head's tree, and the deadlines (§4.4).
func (d View) whyCall(st *core.State, c *core.Call) string {
	var b strings.Builder
	fmt.Fprintf(&b, "call %s: %s, open %s\n", c.ID, core.RunText(c), d.Ago(c.Opened))
	b.WriteString(d.slotOf(st, c))
	now := d.now()
	_, waits := st.CallWaits[c.ID]
	var held *core.Call
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if _, ok := st.Calls[id].Admission.(core.QuietHeld); ok {
			held = st.Calls[id]
		}
	}
	head, drain := core.Drain(st, now)
	switch a := c.Admission.(type) {
	case core.QuietHeld:
		fmt.Fprintf(&b, "quiet, %s; lapses in %s\n", d.quiet(st, c), d.until(a.Since.Add(core.QuietHoldMax)))
		if a.Drained {
			b.WriteString("the hold began in a drain\n")
		}
		b.WriteString("plain runs from outside its tree wait until it ends\n")
		return b.String()
	case core.QuietWaiting:
		fmt.Fprintf(&b, "quiet, %s\n", d.quiet(st, c))
		if st.Low {
			fmt.Fprintf(&b, "waits on memory: %s\n", core.MemText(st.Mem))
		}
		if held != nil {
			h := held.Admission.(core.QuietHeld)
			fmt.Fprintf(&b, "waits on the hold of %s: %s, held %s, which lapses in %s\n", held.ID, core.RunText(held), d.Ago(h.Since), d.until(h.Since.Add(core.QuietHoldMax)))
		}
		if head != nil && head.ID != c.ID {
			there := ""
			if at := head.Admission.(core.QuietWaiting).Head; at != 0 {
				there = ", there " + d.Ago(at)
			}
			fmt.Fprintf(&b, "waits behind %s at the head: %s%s\n", head.ID, core.RunText(head), there)
			return b.String()
		}
		if a.Head != 0 {
			start := a.Head.Add(core.QuietDrainAfter)
			end := start.Add(core.QuietDrainMax)
			if drain {
				fmt.Fprintf(&b, "drain: on since %s (%s ago): new plain runs from outside its tree wait; refused at %s (in %s) if what runs below still runs\n", d.clock(start), d.Ago(start), d.clock(end), d.until(end))
			} else {
				fmt.Fprintf(&b, "drain: starts at %s (in %s), at %s at the head; refused at %s if the machine has not drained by then\n", d.clock(start), d.until(start), d.dur(core.QuietDrainAfter), d.clock(end))
			}
		}
	case core.Light:
		switch {
		case waits && c.Exec != "":
			if slices.Contains(st.Parked, c.ID) {
				fmt.Fprintf(&b, "exec, waiting to use its lease %s: %s\n", c.Exec, core.MemText(st.Mem))
				return b.String()
			}
			fmt.Fprintf(&b, "exec, waiting for its lease %s; it never waits on quiet\n", c.Exec)
			return b.String()
		case !waits:
			fmt.Fprintf(&b, "light, running\n")
			return b.String()
		case st.Low:
			fmt.Fprintf(&b, "light, waiting: %s\n", core.MemText(st.Mem))
			return b.String()
		case !core.InRunningTree(st, c) && !core.MemFits(st, c):
			fmt.Fprintf(&b, "light, waiting: %s\n", core.FitText(st, c))
			return b.String()
		case drain && head != nil:
			fmt.Fprintf(&b, "light, waiting: the machine drains for quiet %s: %s\n", head.ID, core.RunText(head))
			c = head
		case held != nil:
			h := held.Admission.(core.QuietHeld)
			machine := "the machine"
			if h.Drained {
				machine = "the drained machine"
			}
			if sp := core.Spare(st, held); sp > 0 {
				machine = fmt.Sprintf("%d of %s's %d cores, and work beside it expects %.1f of the %.1f it leaves", core.Reserve(st, held)/1000, machine, st.Mem.Cores, float64(core.Beside(st, held))/1000, float64(sp)/1000)
			}
			fmt.Fprintf(&b, "light, waiting until it ends: quiet %s holds %s: %s, held %s, which lapses in %s\n", held.ID, machine, core.RunText(held), d.Ago(h.Since), d.until(h.Since.Add(core.QuietHoldMax)))
			return b.String()
		case len(st.Queue) > 0:
			w, _ := st.Calls[st.Queue[0]].Admission.(core.QuietWaiting)
			fmt.Fprintf(&b, "light, waiting in the window of the quiet head %s, until %s\n", st.Queue[0], d.clock(w.Head.Add(core.LightWaitMax)))
			return b.String()
		default:
			fmt.Fprintf(&b, "light, waiting\n")
			return b.String()
		}
	}
	calls, leases := core.Outside(st, c)
	fmt.Fprintf(&b, "outside its tree: %d running, %d starting\n", len(calls), len(leases))
	for _, o := range calls {
		fmt.Fprintf(&b, "  %s, open %s (call %s)\n", core.RunText(o), d.Ago(o.Opened), o.ID)
	}
	for _, l := range leases {
		fmt.Fprintf(&b, "  %s (%s) %s, starting\n", l.ID, l.Name, core.Who(l.Owner))
	}
	return b.String()
}

func (d View) now() core.Instant { return core.Instant(d.Clock().UnixMicro()) }

// until is the time from now to t, as Go prints whole seconds; 0s if past.
func (d View) until(t core.Instant) string {
	return max(0, time.UnixMicro(int64(t)).Sub(d.Clock())).Round(time.Second).String()
}

// since is the time from t to now, as Go prints whole seconds; 0s if ahead.
func (d View) since(t core.Instant) string {
	return max(0, d.Clock().Sub(time.UnixMicro(int64(t)))).Round(time.Second).String()
}

func (d View) clock(t core.Instant) string { return time.UnixMicro(int64(t)).Format("15:04:05") }

func (d View) dur(s core.Seconds) string { return (time.Duration(s) * time.Second).String() }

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
	fmt.Fprintf(&b, "holders: %s; want: %s; idle %s\n", orNone(holders), gradeText(core.Want(st, l)), d.Ago(l.LastUse))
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
