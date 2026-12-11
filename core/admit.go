package core

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Admission (§4.4). Light work runs at once. It waits on the queue's head
// at most its window, LightWaitMax (I17), and on a held quiet until the
// hold ends, and only when it does not fit beside the quiet call's reserve
// (fits). A quiet call is held once the work from outside its tree fits
// beside its reserve, nothing at all with --alone, and no light call a hold
// kept back waits, and for at most QuietHoldMax (I18).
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
		c.Admission = QuietWaiting{Urgent: a.Urgent, Alone: a.Alone}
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
// the work from outside its tree fits beside its reserve, refuses a head
// whose drain ended without that, then answers every call it lets in.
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
	// Light calls a hold kept back run before the next head is held; once
	// they run, that head may fit beside them, so it is tried again. A pass
	// that lets no such call in changes nothing more.
	r.holdHead()
	for r.answerLight() {
		r.holdHead()
	}
}

// holdHead holds the queue's head once the work from outside its tree fits
// beside its reserve, and refuses a head whose drain ended without that.
func (r *red) holdHead() {
	s := r.s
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
		if !r.roomFor(c) { // guard:I18
			if req, asked := s.CallWaits[c.ID]; asked && s.now >= w.Head.Add(QuietDrainAfter+QuietDrainMax) { // guard:I20
				r.undrained(c, w, req)
				continue
			}
			break
		}
		if !r.drain() && r.keptBack(w) { // guard:I18
			break // they run first, below; the head then waits for them as it does for any running work
		}
		if s.Low { // guard:I21
			break // the head waits for memory as all new work does; its --max bounds the wait (I12)
		}
		if !MemFits(s, c) { // guard:I21
			break
		}
		c.Admission = QuietHeld{Since: s.now, Urgent: w.Urgent, Drained: s.now >= w.Head.Add(QuietDrainAfter), Alone: w.Alone}
		s.Queue = s.Queue[1:]
		r.calls = append(r.calls, JournalCall{Call: c.Clone()})
	}
}

// answerLight answers every waiting call admission lets in, and reports
// whether it let in a run from outside every running tree while the head
// waited with nothing held: one the head must now fit beside.
func (r *red) answerLight() bool {
	s := r.s
	ids := make([]CallID, 0, len(s.CallWaits))
	for id := range s.CallWaits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	held, window, drain := r.held(), r.window(), r.drain()
	r.grantSlots(held, window, drain)
	beside := false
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
			if !slotHeld(c) { // guard:I23
				continue // it waits for its slot
			}
			beside = beside || len(s.Queue) > 0 && held == nil && !r.inRunningTree(c)
		}
		req := s.CallWaits[id]
		delete(s.CallWaits, id)
		r.reply(Reply{Req: req, Ports: c.Ports})
	}
	return beside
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

// lightAdmitted: light work runs unless quiet work holds it back, and quiet
// work holds back only what does not fit beside its reserve (fits). A
// drain holds it back until the drain ends (I20), and a hold for its whole
// length (I18): a timing run's reserve taken by a refill after a few
// seconds gives the timing nothing. The queue's head holds back only the
// light calls that open in its window (I17); one a hold kept back opened
// before the head got there, and runs before the head is held (keptBack).
// Inside a running call's tree light work always runs (I15). held, window
// and drain are read once per pass; fits reads the calls answered before
// it in the pass as running.
func (r *red) lightAdmitted(c *Call, held *Call, window, drain bool) bool {
	if r.inRunningTree(c) { // guard:I15
		return true
	}
	if r.s.Low { // guard:I21
		return false
	}
	if !MemFits(r.s, c) { // guard:I21
		return false
	}
	if drain { // guard:I20
		head, _ := Drain(r.s, r.s.now)
		return r.fits(head, c)
	}
	if held != nil { // guard:I18
		return r.fits(held, c)
	}
	if !window {
		return true
	}
	head := r.s.Calls[r.s.Queue[0]]
	if w, _ := head.Admission.(QuietWaiting); c.Opened < w.Head { // guard:I17
		return true
	}
	return r.fits(head, c)
}

// Reserve is the cores quiet call q keeps for its timing (§4.4, I18): what
// its work used when it last ran, work.json's p90 for its key, rounded up
// to whole cores, and one core more for the machine's own processes. It is
// the whole machine for --alone, for work lease has not recorded, and on a
// machine whose cores the last reading did not give.
func Reserve(s *State, q *Call) Milli {
	whole := Milli(s.Mem.Cores) * 1000
	if alone(q) || q.CPU <= 0 || whole <= 0 {
		return whole
	}
	return min(whole, (q.CPU+999)/1000*1000+1000)
}

// alone: q asked for the whole machine (--alone).
func alone(q *Call) bool {
	switch a := q.Admission.(type) {
	case QuietWaiting:
		return a.Alone
	case QuietHeld:
		return a.Alone
	case Light:
	}
	return false
}

// Spare is what quiet call q leaves to work from outside its tree: the
// machine's cores less its reserve, 0 when it keeps the whole machine.
func Spare(s *State, q *Call) Milli {
	return max(0, Milli(s.Mem.Cores)*1000-Reserve(s, q))
}

// Beside is the use expected of the work from outside q's tree that runs
// now: each run from outside every running tree at what its work used when
// it last ran (its tree's runs are in that), one core for a run lease has
// not recorded, and one core for each lease starting.
func Beside(s *State, q *Call) Milli {
	calls, leases := Outside(s, q)
	var sum Milli
	for _, c := range calls {
		if !InRunningTree(s, c) {
			sum += Expect(c)
		}
	}
	return sum + Milli(len(leases))*1000
}

// Expect is what run c is expected to use: its work's last p90, one core
// when lease has not recorded it.
func Expect(c *Call) Milli {
	if c.CPU > 0 {
		return c.CPU
	}
	return 1000
}

// roomFor: quiet call q may be held now: nothing from outside its tree
// runs, or what runs fits in what its reserve leaves (I18).
func (r *red) roomFor(q *Call) bool {
	if !r.outsideWork(q) {
		return true
	}
	sp := Spare(r.s, q)
	return sp > 0 && Beside(r.s, q) <= sp
}

// fits: light call c may run beside quiet call q, held or at the head:
// what runs from outside q's tree and c together fit in what q's reserve
// leaves (I18).
func (r *red) fits(q, c *Call) bool {
	sp := Spare(r.s, q)
	return sp > 0 && Beside(r.s, q)+Expect(c) <= sp
}

// keptBack: a light call from outside every running tree waits that opened
// before the queue's head got there, at w.Head, so a hold kept it back.
// It runs before the head is held: a queue of quiet calls keeps a plain
// run back for one hold, never for each of them. Once the machine drains
// for the head, which a memory floor that outlasts QuietDrainAfter can
// bring about with nothing running, the drain keeps it back instead, and
// the head is held drained (I20).
func (r *red) keptBack(w QuietWaiting) bool {
	for id := range r.s.CallWaits {
		c := r.s.Calls[id]
		if c == nil || c.Exec != "" || c.Opened >= w.Head {
			continue
		}
		if _, light := c.Admission.(Light); light && !r.inRunningTree(c) && MemFits(r.s, c) {
			return true // one waiting on its recorded peak would not run first, so it holds no head back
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

// QuietEnds is the latest instant quiet may still keep back the call req
// waits for: the lapse of the hold that runs, and during a drain the
// drain's end and the hold after it; for the queue's head, its drain's
// end, where it is refused. 0 for no call's wait, or an exec's, which
// waits for its lease, never on quiet. The daemon lets a wait with no
// --max of its own run on to it (§4.1), so a plain run a hold keeps back
// waits the hold out rather than exiting before it ends.
func QuietEnds(s *State, req ReqID) Instant {
	var c *Call
	for id, q := range s.CallWaits {
		if q == req {
			c = s.Calls[id]
		}
	}
	if c == nil || c.Exec != "" {
		return 0
	}
	if w, quiet := c.Admission.(QuietWaiting); quiet {
		if len(s.Queue) > 0 && s.Queue[0] == c.ID && w.Head != 0 {
			return w.Head.Add(QuietDrainAfter + QuietDrainMax)
		}
		return 0
	}
	var end Instant
	for _, h := range s.Calls {
		if q, held := h.Admission.(QuietHeld); held {
			end = max(end, q.Since.Add(QuietHoldMax))
		}
	}
	if head, on := Drain(s, s.now); on {
		end = max(end, head.Admission.(QuietWaiting).Head.Add(QuietDrainAfter+QuietDrainMax+QuietHoldMax))
	}
	return end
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
		if IsStarting(l.State) && !LeaseInTree(s, l, head.ID) {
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
// that lapsed. The daemon adds the other work that ran beside the hold.
func EndWarn(c *Call) []string {
	if a, ok := c.Admission.(Light); ok && a.Lapsed != nil {
		return []string{fmt.Sprintf("quiet lapsed after %s: the run past it was not on a quiet machine", duration(QuietHoldMax))}
	}
	return nil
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

// CheckAlone refuses --alone on a run that is not quiet: only a quiet run
// holds the machine, so only it can keep all of it.
func CheckAlone(alone, quiet bool) *Refusal {
	if alone && !quiet {
		return &Refusal{Class: ClassRefused, Cause: "bad params: --alone keeps the whole machine for a quiet run; a plain run holds none of it",
			Next: "lease run -- <cmd…>, or lease run --quiet --alone -- <cmd…> for a timing that needs the machine to itself"}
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
			if sp := Spare(s, c); sp > 0 {
				cause += fmt.Sprintf("; they expect %s of the %s cores its reserve of %s leaves", cores(Beside(s, c)), cores(sp), cores(Reserve(s, c)))
			}
		default:
			cause += ", 0 running outside it"
		}
		cause += r.drainText(hw)
	}
	if s.Low {
		cause += "; " + MemText(s.Mem)
	} else if !MemFits(s, c) {
		cause += "; " + FitText(s, c)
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
	if !r.inRunningTree(c) && !MemFits(s, c) {
		return &Refusal{Class: ClassWaiting, Cause: FitText(s, c), Next: next}
	}
	if head, on := Drain(s, s.now); on {
		calls, leases := Outside(s, head)
		return &Refusal{Class: ClassWaiting, Next: "lease why " + string(head.ID) + ", or " + next,
			Cause: fmt.Sprintf("draining for quiet: %d running; the head is %s, waiting %s%s", len(calls)+len(leases), RunText(head), duration(since(s.now, head.Opened)), besideText(s, head, c))}
	}
	if h := r.held(); h != nil {
		a := h.Admission.(QuietHeld)
		machine := "the machine"
		if Spare(s, h) > 0 {
			machine = fmt.Sprintf("%s of %d cores", cores(Reserve(s, h)), s.Mem.Cores)
		}
		if a.Drained {
			machine = "the drained " + strings.TrimPrefix(machine, "the ")
		}
		return &Refusal{Class: ClassWaiting, Next: "lease why " + string(h.ID) + ", or " + next,
			Cause: fmt.Sprintf("quiet: %s, holds %s for %s, at most %s more%s", RunText(h), machine, duration(since(s.now, a.Since)), duration(since(a.Since.Add(QuietHoldMax), s.now)), besideText(s, h, c))}
	}
	return Refuse(ClassWaiting, "quiet")
}

// besideText is why light call c does not fit beside quiet call q, for its
// waiting line: what runs beside q's reserve and what c needs; "" when q
// keeps the whole machine.
func besideText(s *State, q, c *Call) string {
	sp := Spare(s, q)
	if sp <= 0 {
		return ""
	}
	return fmt.Sprintf("; work beside it expects %s of the %s cores it leaves, and this run %s", cores(Beside(s, q)), cores(sp), cores(Expect(c)))
}

// cores is m in cores, to a tenth: "2.3", "12".
func cores(m Milli) string {
	if m%1000 == 0 {
		return fmt.Sprintf("%d", m/1000)
	}
	return fmt.Sprintf("%.1f", float64(m)/1000)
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

// Pending is the memory the running calls from outside every running tree
// are still expected to take (I21): each one's recorded peak (Call.Mem)
// less what the last reading saw its tree use. A call no reading has seen
// yet counts whole: runs let in one after another each see the ones
// before them, not a reading taken before those grew (design §4.4).
func Pending(s *State) Bytes {
	var p Bytes
	for _, c := range s.Calls {
		if c.Mem > 0 && Running(s, c) && !InRunningTree(s, c) {
			p += max(0, c.Mem-s.Mem.Used[c.ID])
		}
	}
	return p
}

// MemFits: c's recorded peak fits in the memory available above the floor
// once the running calls take what they are still expected to (Pending).
// A run whose peak is not recorded fits, as one does with no floor; and
// so does any run while nothing running is expected to take more, so a run
// bigger than the room still runs once the others are past their peaks.
func MemFits(s *State, c *Call) bool {
	m := s.Mem
	if m.Floor == 0 || c.Mem <= 0 {
		return true
	}
	p := Pending(s)
	return p == 0 || m.Avail-p-c.Mem >= m.Floor
}

// FitText is a wait on memory by recorded use in a waiting line: "memory:
// 9.0 GiB available, floor 3.1 GiB; running work is expected to take 4.0
// GiB more, and this run 3.5 GiB" (I21).
func FitText(s *State, c *Call) string {
	return fmt.Sprintf("memory: %s available, floor %s; running work is expected to take %s more, and this run %s", GiB(s.Mem.Avail), GiB(s.Mem.Floor), GiB(Pending(s)), GiB(c.Mem))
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
