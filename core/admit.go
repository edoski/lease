package core

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Admission (§4.4). Light work runs at once. It waits on the queue's head
// at most its window, LightWaitMax (I17), and on a held quiet until the
// hold ends. A quiet call is held once no work from outside its tree runs
// and no light call a hold kept back waits, and for at most QuietHoldMax
// (I18).
// Quiet calls queue urgent first, then in arrival order, and nothing held
// is preempted (I19). A head that has waited QuietDrainAfter drains the
// machine: light work from outside its tree waits until the drain ends,
// with the head refused at QuietDrainMax, or the hold it gets ends (I20).
// While the machine's memory is below its floor, and until a reading
// reaches the floor's Resume, no call from outside every running call's
// tree is let in: no open answered, no quiet held, no new exec's use of
// its lease. What runs is never stopped, and calls inside a running tree
// still run at once (I15). An exec re-attaching after a restart is not
// held: its command may already run (I13). Quiet is an agent's: a run with
// no owner from outside every running tree is refused --quiet (I22).

// memory takes a reading of the machine's memory (I21).
func (r *red) memory(m Reading) {
	s := r.s
	s.Mem = m
	switch {
	case m.Floor == 0:
		s.Low = false
	case m.Avail < m.Floor:
		s.Low = true
	case m.Avail >= m.Resume():
		s.Low = false
	}
}

// queue queues a quiet call for admission, behind every call that goes
// ahead of it. A call inside a running call's tree is that call's work,
// already admitted: it waits on nothing (I15), whatever it asks.
func (r *red) queue(c *Call, a Ask) {
	switch a := a.(type) {
	case QuietWaiting:
		c.Admission = QuietWaiting{Urgent: a.Urgent}
	case Light, nil:
		return
	}
	if r.inRunningTree(c) { // guard:I15
		c.Admission = Light{}
		return
	}
	q := r.s.Queue
	i := 0
	for i < len(q) && ahead(r.s.Calls[q[i]], c) {
		i++
	}
	if i == 0 && len(q) > 0 {
		// it goes ahead of the head, which starts its clocks again once it
		// is back there: no call is refused for time another spent at the
		// head (I20)
		old := r.s.Calls[q[0]]
		if w, _ := old.Admission.(QuietWaiting); w.Head != 0 {
			w.Head = 0
			old.Admission = w
			r.calls = append(r.calls, JournalCall{Call: old.Clone()})
		}
	}
	r.s.Queue = slices.Insert(q, i, c.ID)
}

// ahead: quiet call a goes ahead of b. Urgent calls go first, then each
// in the order it opened.
func ahead(a, b *Call) bool {
	ua, ub := urgency(a) != "", urgency(b) != ""
	if ua != ub { // guard:I19
		return ua
	}
	if a.Opened != b.Opened {
		return a.Opened < b.Opened
	}
	return a.ID < b.ID
}

func urgency(c *Call) string {
	switch a := c.Admission.(type) {
	case QuietWaiting:
		return a.Urgent
	case QuietHeld:
		return a.Urgent
	case Light:
	}
	return ""
}

// admit lapses every hold past QuietHoldMax, holds the queue's head once
// no work from outside its tree runs, refuses a head whose drain ended
// without that, then answers every call it lets in.
func (r *red) admit() {
	s := r.s
	if !s.Low {
		r.unpark() // first: a lease its use resumes is work a quiet hold below must see (I18)
	}
	for _, id := range sortedCalls(s) {
		c := s.Calls[id]
		if h, held := c.Admission.(QuietHeld); held {
			if s.now >= h.Since.Add(QuietHoldMax) { // guard:I18
				c.Admission = Light{Lapsed: &h} // it runs on, the queue moves on
				r.calls = append(r.calls, JournalCall{Call: c.Clone()})
			}
		}
	}
	for len(s.Queue) > 0 {
		if r.held() != nil { // guard:I20
			break // a head's clocks start only once nothing holds quiet
		}
		c := s.Calls[s.Queue[0]]
		w, _ := c.Admission.(QuietWaiting)
		if w.Head == 0 {
			w.Head = s.now // its window starts
			c.Admission = w
			r.calls = append(r.calls, JournalCall{Call: c.Clone()})
		}
		if r.outsideWork(c) { // guard:I18
			if req, asked := s.CallWaits[c.ID]; asked && s.now >= w.Head.Add(QuietDrainAfter+QuietDrainMax) { // guard:I20
				r.undrained(c, w, req)
				continue
			}
			break
		}
		if r.keptBack(w) { // guard:I18
			break // they run first, below; the head then waits for them as it does for any running work
		}
		if s.Low { // guard:I21
			break // the head waits for memory as all new work does; its --max bounds the wait (I12)
		}
		c.Admission = QuietHeld{Since: s.now, Urgent: w.Urgent, Drained: s.now >= w.Head.Add(QuietDrainAfter)}
		s.Queue = s.Queue[1:]
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
	}
	ids := make([]CallID, 0, len(s.CallWaits))
	for id := range s.CallWaits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	held, window, drain := r.held(), r.window(), r.drain()
	for _, id := range ids {
		c := s.Calls[id]
		if c == nil || c.Exec != "" {
			continue // an exec answers when its command starts
		}
		switch c.Admission.(type) {
		case QuietHeld:
		case QuietWaiting:
			continue
		case Light:
			if !r.lightAdmitted(c, held, window, drain) {
				continue
			}
		}
		req := s.CallWaits[id]
		delete(s.CallWaits, id)
		r.reply(Reply{Req: req, Ports: c.Ports})
	}
}

// unpark lets in each exec that opened while the floor held: it uses its
// lease now, with the listener check a use of a ready lease runs (I8), and
// its command starts once that is done. One whose CLI no longer waits is
// dropped; its exit ends the call.
func (r *red) unpark() {
	s := r.s
	parked := s.Parked
	s.Parked = nil
	for _, id := range parked {
		c := s.Calls[id]
		req, asked := s.CallWaits[id]
		if c == nil || !asked {
			continue
		}
		l := s.Leases[c.Exec]
		if l == nil || isDeleting(l) {
			r.end(id)
			r.refuse(req, c.Exec, ClassGone, "%s", c.Exec)
			continue
		}
		r.use(l, ExecWait{id}, nil, c.Owner, id)
	}
}

// lightAdmitted: light work runs unless quiet work holds it back. A drain
// holds it back until the drain ends (I20), and a hold for its whole
// length (I18): a timing run's machine refilled after a few seconds gives
// the timing nothing. The queue's head holds back only the light calls
// that open in its window (I17); one a hold kept back opened before the
// head got there, and runs before the head is held (keptBack). Inside a
// running call's tree light work always runs (I15). held, window and
// drain are read once per pass: answering a light call changes none of
// them.
func (r *red) lightAdmitted(c *Call, held *Call, window, drain bool) bool {
	if r.inRunningTree(c) { // guard:I15
		return true
	}
	if r.s.Low { // guard:I21
		return false
	}
	if drain { // guard:I20
		return false
	}
	if held != nil { // guard:I18
		return false
	}
	if !window {
		return true
	}
	if w, _ := r.s.Calls[r.s.Queue[0]].Admission.(QuietWaiting); c.Opened < w.Head { // guard:I17
		return true
	}
	return false
}

// keptBack: a light call from outside every running tree waits that opened
// before the queue's head got there, at w.Head, so a hold kept it back.
// It runs before the head is held: a queue of quiet calls keeps a plain
// run back for one hold, never for each of them.
func (r *red) keptBack(w QuietWaiting) bool {
	for id := range r.s.CallWaits {
		c := r.s.Calls[id]
		if c == nil || c.Exec != "" || c.Opened >= w.Head {
			continue
		}
		if _, light := c.Admission.(Light); light && !r.inRunningTree(c) {
			return true
		}
	}
	return false
}

// held is the call holding quiet, if any.
func (r *red) held() *Call {
	for _, id := range sortedCalls(r.s) {
		if _, held := r.s.Calls[id].Admission.(QuietHeld); held {
			return r.s.Calls[id]
		}
	}
	return nil
}

// window: the queue's head is in its window, LightWaitMax from when it
// reached the head. Past it the head keeps its place, holds no light work
// back until its drain, and is held once nothing outside its tree runs.
func (r *red) window() bool {
	if len(r.s.Queue) == 0 {
		return false
	}
	w, _ := r.s.Calls[r.s.Queue[0]].Admission.(QuietWaiting)
	if r.s.now >= w.Head.Add(LightWaitMax) { // guard:I17
		return false
	}
	return true
}

// drain: the queue's head has waited QuietDrainAfter there, so light work
// from outside its tree waits until it is held or refused (I20).
func (r *red) drain() bool {
	_, on := Drain(r.s, r.s.now)
	return on
}

// Drain is the queue's head and whether the machine drains for it at now:
// the head has waited QuietDrainAfter there, and its drain has not run
// QuietDrainMax (I20). It ends with the head's hold, or at that bound,
// where the head is refused.
func Drain(s *State, now Instant) (*Call, bool) {
	if len(s.Queue) == 0 {
		return nil, false
	}
	head := s.Calls[s.Queue[0]]
	w, _ := head.Admission.(QuietWaiting)
	start := w.Head.Add(QuietDrainAfter)
	return head, w.Head != 0 && now >= start && now < start.Add(QuietDrainMax)
}

// undrained refuses the head whose drain ended with work from outside its
// tree still running: its CLI exits 3 with what still runs, the call ends,
// and the queue moves on (I20). Only a head whose CLI waits on its answer
// is refused, so no call ends while its CLI is away: one re-attaching
// after a restart is refused then.
func (r *red) undrained(c *Call, w QuietWaiting, req ReqID) {
	calls, leases := Outside(r.s, c)
	cause := fmt.Sprintf("quiet: the machine did not drain in %s, after %s at the head; still running: %s", duration(QuietDrainMax), duration(QuietDrainAfter), outsideText(r.s, calls, leases))
	if w.Urgent != "" {
		cause = "quiet: urgent, " + cause[len("quiet: "):]
	}
	r.end(c.ID)
	r.refuseWith(req, &Refusal{Class: ClassWaiting, Cause: cause, Next: "rerun with run_in_background and --max 3600 once they end"})
}

// Outside is the work from outside head's tree that a quiet head waits
// on: each running call, the longest open first, and each lease in
// Starting.
func Outside(s *State, head *Call) ([]*Call, []*Lease) {
	var calls []*Call
	var leases []*Lease
	for _, id := range sortedCalls(s) {
		if c := s.Calls[id]; Running(s, c) && !InTree(s, c, head.ID) {
			calls = append(calls, c)
		}
	}
	slices.SortStableFunc(calls, func(a, b *Call) int { // one rebuilt from its mark has no open: last
		unknown := func(c *Call) int {
			if c.Opened == 0 {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(unknown(a), unknown(b)), cmp.Compare(a.Opened, b.Opened))
	})
	for _, l := range sortedLeases(s) {
		if IsStarting(l.State) && !leaseInTree(s, l, head.ID) {
			leases = append(leases, l)
		}
	}
	return calls, leases
}

// outsideText names outside work in a line: the first three, then a count.
func outsideText(s *State, calls []*Call, leases []*Lease) string {
	var parts []string
	for _, c := range calls {
		open := "?"
		if c.Opened != 0 {
			open = duration(since(s.now, c.Opened))
		}
		parts = append(parts, fmt.Sprintf("%s, open %s", RunText(c), open))
	}
	for _, l := range leases {
		parts = append(parts, fmt.Sprintf("%s starting, %s", l.ID, Who(l.Owner)))
	}
	if len(parts) > 3 {
		parts = append(parts[:3], fmt.Sprintf("%d more", len(parts)-3))
	}
	return strings.Join(parts, ", ")
}

// Deadline is the next instant at which admission changes with no other
// input: a hold's lapse, or the head's window's end or its drain's end.
// The daemon delivers a Tick then.
func Deadline(s *State) (Instant, bool) {
	var next Instant
	ok := false
	at := func(t Instant) {
		if t > s.now && (!ok || t < next) {
			next, ok = t, true
		}
	}
	for _, c := range s.Calls { // a minimum: the order is free, so nothing is sorted
		if h, held := c.Admission.(QuietHeld); held {
			at(h.Since.Add(QuietHoldMax))
		}
	}
	if len(s.Queue) > 0 {
		if w, ok := s.Calls[s.Queue[0]].Admission.(QuietWaiting); ok && w.Head != 0 {
			at(w.Head.Add(LightWaitMax))
			at(w.Head.Add(QuietDrainAfter + QuietDrainMax))
		}
	}
	return next, ok
}

// EndWarn is what a call's CLI prints at its end about its quiet: a hold
// that lapsed, and light work a release before I18's whole-hold wait let
// in beside it, as its journaled hold counts.
func EndWarn(c *Call) []string {
	var h QuietHeld
	var warn []string
	switch a := c.Admission.(type) {
	case QuietHeld:
		h = a
	case Light:
		if a.Lapsed != nil {
			h = *a.Lapsed
			warn = append(warn, fmt.Sprintf("quiet lapsed after %s: the run past it was not on a quiet machine", duration(QuietHoldMax)))
		}
	case QuietWaiting:
	}
	if h.Disturbed > 0 {
		warn = append(warn, fmt.Sprintf("quiet disturbed by %d %s that ran beside it", h.Disturbed, plural(h.Disturbed, "call")))
	}
	return warn
}

// NoOwnerQuiet refuses --quiet to a run with no owner from outside every
// running call's tree (I22). Quiet drains the machine and holds it for an
// agent's timing; a caller no agent owns, such as a hook started outside
// every thread, has no timing an agent waits on: on 5 Dec seven such
// teardowns took the queue's head in turn in 26 minutes.
func NoOwnerQuiet() *Refusal {
	return &Refusal{Class: ClassRefused, Cause: "quiet: no owner; quiet holds the machine for an agent's timing run, and a run no agent owns has none",
		Next: "lease run -- <cmd…> runs it plain; a timing run starts from its agent, which sets the owner"}
}

// CheckUrgent refuses an --urgent a run cannot take: on light work, which
// is not queued, so urgency has nothing to order; or a reason
// that is empty, longer than MaxUrgent bytes, or more than one line.
func CheckUrgent(why string, quiet bool) *Refusal {
	switch {
	case !quiet:
		return &Refusal{Class: ClassRefused, Cause: "bad params: --urgent orders quiet runs; plain runs are not queued among them, so it has nothing to order",
			Next: `lease run -- <cmd…>, or lease run --quiet --urgent "<why>" -- <cmd…> for a timing a production problem waits on`}
	case why == "" || len(why) > MaxUrgent || strings.ContainsAny(why, "\r\n"):
		return &Refusal{Class: ClassRefused, Cause: fmt.Sprintf("bad params: --urgent needs its reason, one line of 1 to %d bytes", MaxUrgent),
			Next: `lease run --quiet --urgent "<the production problem or the user blocked now>" -- <cmd…>`}
	}
	return nil
}

// quietWaiting is a quiet call's line at --max: its place, and what the
// queue waits for, named: the hold or the head ahead of it, or the head's
// outside work, each with its pid, command, owner and age.
func (r *red) quietWaiting(c *Call, w QuietWaiting) *Refusal {
	s := r.s
	cause := "quiet: "
	if w.Urgent != "" {
		cause += "urgent, "
	}
	cause += fmt.Sprintf("%d ahead", slices.Index(s.Queue, c.ID))
	if h := r.held(); h != nil {
		a := h.Admission.(QuietHeld)
		cause += fmt.Sprintf("; %s, holds it for %s, at most %s more", RunText(h), duration(since(s.now, a.Since)), duration(since(a.Since.Add(QuietHoldMax), s.now)))
	} else {
		head := s.Calls[s.Queue[0]]
		hw, _ := head.Admission.(QuietWaiting)
		calls, leases := Outside(s, head)
		n := len(calls) + len(leases)
		switch {
		case c.ID != head.ID:
			cause += fmt.Sprintf("; the head is %s, waiting %s there on %d running outside it", RunText(head), duration(since(s.now, hw.Head)), n)
		case n > 0:
			cause += fmt.Sprintf(", %d running outside it: %s", n, outsideText(s, calls, leases))
		default:
			cause += ", 0 running outside it"
		}
		cause += r.drainText(hw)
	}
	if s.Low {
		cause += "; " + MemText(s.Mem)
	}
	return &Refusal{Class: ClassWaiting, Cause: cause, Next: "rerun with run_in_background and --max 3600"}
}

// drainText is the head's drain in its waiting line: when it starts, or
// how long it has run and when it ends.
func (r *red) drainText(w QuietWaiting) string {
	start := w.Head.Add(QuietDrainAfter)
	if r.s.now < start {
		return "; drains in " + duration(since(start, r.s.now))
	}
	return fmt.Sprintf("; draining for %s, refused in %s if they still run", duration(since(r.s.now, start)), duration(since(start.Add(QuietDrainMax), r.s.now)))
}

// lightWaiting is a light call's line at --max: the drain or the hold it
// waits behind, or the head whose window it opened in; for an exec, its
// lease's state.
func (r *red) lightWaiting(c *Call) *Refusal {
	s := r.s
	next := "rerun with run_in_background and --max 3600"
	if l := s.Leases[c.Exec]; l != nil {
		if slices.Contains(s.Parked, c.ID) {
			return &Refusal{Class: ClassWaiting, Cause: MemText(s.Mem), Lease: l.ID, Next: next}
		}
		return &Refusal{Class: ClassWaiting, Cause: kindOf(l.State), Lease: l.ID} // an exec waits for its lease, never on quiet
	}
	if s.Low {
		return &Refusal{Class: ClassWaiting, Cause: MemText(s.Mem), Next: next}
	}
	if head, on := Drain(s, s.now); on {
		calls, leases := Outside(s, head)
		return &Refusal{Class: ClassWaiting, Next: "lease why " + string(head.ID) + ", or " + next,
			Cause: fmt.Sprintf("draining for quiet: %d running; the head is %s, waiting %s", len(calls)+len(leases), RunText(head), duration(since(s.now, head.Opened)))}
	}
	if h := r.held(); h != nil {
		a := h.Admission.(QuietHeld)
		machine := "the machine"
		if a.Drained {
			machine = "the drained machine"
		}
		return &Refusal{Class: ClassWaiting, Next: "lease why " + string(h.ID) + ", or " + next,
			Cause: fmt.Sprintf("quiet: %s, holds %s for %s, at most %s more", RunText(h), machine, duration(since(s.now, a.Since)), duration(since(a.Since.Add(QuietHoldMax), s.now)))}
	}
	return Refuse(ClassWaiting, "quiet")
}

// Command is a run's command head in a line, from its work key: its
// program's name and its first argument, "pnpm -s"; "?" when the call has
// none. A control character reads as "?", so the line stays one line, and
// past maxCommand runes it ends in "…". The key joins the two with a
// space, so a program path holding one loses its start too.
func Command(c *Call) string {
	if c.Work == "" {
		return "?"
	}
	prog, arg, _ := strings.Cut(c.Work, " ")
	w := prog[strings.LastIndexByte(prog, '/')+1:]
	if arg != "" {
		w += " " + arg
	}
	w = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, w)
	if r := []rune(w); len(r) > maxCommand {
		w = string(r[:maxCommand-1]) + "…"
	}
	return w
}

// maxCommand is the most runes of a command head a line prints: a first
// argument is often a script's whole path.
const maxCommand = 80

// Who is an owner in a line: "by <owner>", or "no owner".
func Who(o OwnerURI) string {
	if o.IsZero() {
		return "no owner"
	}
	return "by " + o.String()
}

// RunText names a run in a line: "pid 49914 (pnpm -s), no owner".
func RunText(c *Call) string {
	return fmt.Sprintf("pid %d (%s), %s", c.CLI.Pid, Command(c), Who(c.Owner))
}

// MemText is a wait on memory in a waiting line, with its numbers:
// "memory: 2.9 GiB available, floor 3.2 GiB; new work waits until 4.0 GiB
// is" (I21).
func MemText(m Reading) string {
	return fmt.Sprintf("memory: %s available, floor %s; new work waits until %s is", GiB(m.Avail), GiB(m.Floor), GiB(m.Resume()))
}

// GiB is b in GiB, to a tenth: "2.9 GiB".
func GiB(b Bytes) string { return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30)) }

// since is the whole seconds from b to a, 0 if a is not later.
func since(a, b Instant) Seconds { return Seconds(max(0, a-b) / 1_000_000) }

// duration is d as Go prints a whole number of seconds: 30s, 4m12s, 1h0m0s.
func duration(d Seconds) string {
	h, m, sec := d/3600, d%3600/60, d%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%dm%ds", h, m, sec)
	case m > 0:
		return fmt.Sprintf("%dm%ds", m, sec)
	}
	return fmt.Sprintf("%ds", sec)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
