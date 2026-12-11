package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/daemon/plan"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/wire"
)

// DefaultMax is a wait's --max when it names none (§4.1): 30 minutes, past
// which a wait is long enough that the agent should hear why. A run quiet
// keeps back waits on to the end of that hold or drain (core.QuietEnds).
const DefaultMax = 30 * time.Minute

// handle serves one request on the loop.
func (d *Daemon) handle(c *wire.Conn, peer core.ProcHandle, r *wire.Request, fds []int) {
	switch r.Op {
	case wire.OpGet:
		d.get(c, peer, r)
	case wire.OpStop, wire.OpRm:
		d.stopOrRm(c, r)
	case wire.OpOpen:
		d.open(c, peer, r, fds)
	case wire.OpEnd:
		d.end(c, peer, r)
	case wire.OpAPI:
		d.api(c, peer, r)
	case wire.OpLs, wire.OpWhy, wire.OpLogs, wire.OpOwns, wire.OpState, wire.OpMachine:
		d.read(c, r)
	case wire.OpDoctor:
		d.doctor(c, r)
	default:
		d.refuse(c, r, core.Refuse(core.ClassRefused, "unknown op %s", r.Op))
	}
}

func (d *Daemon) refuse(c *wire.Conn, r *wire.Request, rf *core.Refusal) {
	c.Write(wire.Reply{ID: r.ID, Refusal: rf})
	if r.Op == wire.OpGet || r.Op == wire.OpOpen {
		d.histRefused(r, rf, false, 0)
	}
}

// callOf is the peer's call id: its own handle (§2); false when the
// peer could not be read.
func callOf(peer core.ProcHandle) (core.CallID, bool) {
	if peer.Pid <= 0 {
		return "", false
	}
	return core.CallIDOf(peer), true
}

func (d *Daemon) newReq(c *wire.Conn, r *wire.Request) (core.ReqID, *pending) {
	d.nextReq++
	p := &pending{conn: c, req: r, t0: d.clock()}
	d.pend[d.nextReq] = p
	return d.nextReq, p
}

// arm bounds a request by its --max: past it the core answers "waiting".
// A request with no --max of its own that quiet still keeps back waits on
// until quiet's bound for it, and is answered then if it still waits.
func (d *Daemon) arm(id core.ReqID, p *pending, max float64) {
	d.armFor(id, p, maxOf(max), max <= 0)
}

func (d *Daemon) armFor(id core.ReqID, p *pending, wait time.Duration, byDefault bool) {
	p.timer = time.AfterFunc(wait, func() {
		d.post(func() {
			if d.pend[id] != p {
				return
			}
			if end := core.QuietEnds(d.exe.State(), id); byDefault && end > d.now() {
				d.armFor(id, p, time.Duration(end-d.now())*time.Microsecond+time.Second, false) // past the bound its own timer acts at
				return
			}
			p.maxed = true
			d.deliver(core.Expired{Req: id, Now: d.now()})
		})
	})
}

// maxOf is a request's --max, DefaultMax when it names none.
func maxOf(m float64) time.Duration {
	if m <= 0 {
		return DefaultMax
	}
	return time.Duration(m * float64(time.Second))
}

// caller is the request's owner, parsed once at the socket: the zero owner
// when the CLI sent none, and a refusal when it sent one that does not
// parse. A verb that acts as its owner (get, stop, rm) also refuses none
// (noOwner).
func (d *Daemon) caller(r *wire.Request) (core.OwnerURI, *core.Refusal) {
	if r.Owner == "" {
		return core.OwnerURI{}, nil
	}
	o, err := core.ParseOwner(r.Owner)
	if err != nil {
		return core.OwnerURI{}, core.Refuse(core.ClassRefused, "bad params: %v: %q", err, r.Owner)
	}
	return o, nil
}

// noOwner refuses a verb that acts as its owner when the caller has none:
// the variables [owner] from reads, none of whose templates is complete.
func (d *Daemon) noOwner(next string) *core.Refusal {
	return &core.Refusal{Class: core.ClassRefused, Cause: d.cfg.NoOwner(), Next: next}
}

// leaseOf resolves a target to a live lease: its id, or the owner's name.
func (d *Daemon) leaseOf(target string, owner core.OwnerURI) *core.Lease {
	return leaseIn(d.exe.State(), target, owner)
}

func leaseIn(st *core.State, target string, owner core.OwnerURI) *core.Lease {
	if l := st.Leases[core.LeaseID(target)]; l != nil {
		return l
	}
	return core.ByName(st, owner, target)
}

// ---------- get ----------

func (d *Daemon) get(c *wire.Conn, peer core.ProcHandle, r *wire.Request) {
	owner, rf := d.caller(r)
	if rf == nil && owner.IsZero() {
		rf = d.noOwner("lease run <recipe> -- <cmd>") // a run needs none
	}
	if rf != nil {
		d.refuse(c, r, rf)
		return
	}
	if r.For != "" && r.For != "parent" && r.For != "root" {
		d.refuse(c, r, &core.Refusal{Class: core.ClassRefused, Cause: "bad params: --for takes parent or root", Next: "lease get without --for"})
		return
	}
	var call core.CallID
	if r.InCall {
		id, ok := callOf(peer)
		if !ok || d.exe.State().Calls[id] == nil {
			d.refuse(c, r, core.Refuse(core.ClassRefused, "the call is not open"))
			return
		}
		call = id
	}
	if r.For != "" {
		d.offLoop(func() func() {
			anc, err := d.owners.ancestors(owner)
			return func() {
				if err != nil || len(anc) == 0 {
					d.refuse(c, r, &core.Refusal{Class: core.ClassRefused, Cause: fmt.Sprintf("--for %s: %s has no known %s", r.For, owner, r.For), Next: "lease get without --for"})
					return
				}
				to := anc[0]
				if r.For == "root" {
					to = anc[len(anc)-1]
				}
				d.getFor(c, r, to, owner, call)
			}
		})
		return
	}
	d.getFor(c, r, owner, owner, call)
}

// unanswerable refuses a lease for an owner no source can answer: nothing
// would ever read it ended, so its lease would outlive its agent until
// UnansweredIdle (§5.3). next names the owner form a source serves.
func unanswerable(owner core.OwnerURI, why, served string) *core.Refusal {
	next := "set LEASE_OWNER to an owner a source in [owner] sources serves"
	if served != "" {
		next = "LEASE_OWNER=" + served + ", or unset LEASE_OWNER, then rerun"
	}
	return &core.Refusal{Class: core.ClassRefused, Cause: fmt.Sprintf("owner %s: %s, so nothing would end its lease with it", owner, why), Next: next}
}

// getFor makes or holds the lease for owner, asked by caller.
func (d *Daemon) getFor(c *wire.Conn, r *wire.Request, owner, caller core.OwnerURI, call core.CallID) {
	params := map[string]string{}
	for k, v := range r.Params {
		params[k] = v
	}
	name, named := params["name"]
	delete(params, "name")
	if l := d.exe.State().Leases[core.LeaseID(r.Target)]; l != nil && !named && len(params) == 0 {
		id, p := d.newReq(c, r)
		d.arm(id, p, r.Max)
		d.deliver(core.Use{Req: id, Now: d.now(), Caller: caller, Call: call, ID: l.ID, Inputs: d.plan.InputsOf(l)})
		return
	}
	if call != "" && !named {
		owner, caller = core.CallOwner(call), core.CallOwner(call) // a run's own lease lives for the call
	}
	d.offLoop(func() func() {
		if why := d.owners.unanswered(owner.Scheme()); why != "" {
			rf := unanswerable(owner, why, d.owners.served())
			return func() { d.refuse(c, r, rf) }
		}
		pl, rf := d.plan.For(r, name, params, maxOf(r.Max))
		return func() {
			if rf != nil {
				d.refuse(c, r, rf)
				return
			}
			if pl.Name == "" {
				pl.Name = name
			}
			id, p := d.newReq(c, r)
			if r.Ctx != nil {
				p.head = r.Ctx.Head
			}
			d.arm(id, p, r.Max)
			if l := core.ByName(d.exe.State(), owner, pl.Name); l == nil || !isReady(l) || l.Ident != pl.Ident {
				d.probeBusy(portSteps(pl.Plan) + 8) // a get that may claim ports; a reuse claims none
			}
			d.deliver(core.Get{Req: id, Now: d.now(), Owner: owner, Caller: caller, Call: call, Name: pl.Name,
				Ident: pl.Ident, Plan: pl.Plan, Asked: pl.Asked, Key: plan.NewKey(d.root), Inputs: pl.Inputs})
		}
	})
}

func isReady(l *core.Lease) bool { _, ok := l.State.(core.Ready); return ok }

// portSteps counts a plan's band ports, the claims a new lease makes.
func portSteps(p core.FrozenPlan) int {
	n := 0
	for _, st := range p.Steps {
		if pt, ok := st.(core.Port); ok && pt.Fixed == 0 {
			n++
		}
	}
	return n
}

// ---------- stop, rm ----------

func (d *Daemon) stopOrRm(c *wire.Conn, r *wire.Request) {
	owner, rf := d.caller(r)
	if rf == nil && owner.IsZero() {
		rf = d.noOwner("")
	}
	if rf != nil {
		d.refuse(c, r, rf)
		return
	}
	l := d.leaseOf(r.Target, owner)
	if l == nil {
		d.refuse(c, r, core.Refuse(core.ClassGone, "no lease %s", r.Target))
		return
	}
	caller := owner
	if caller != l.Owner {
		// the owner's ancestors may stop and remove its leases (§4.1)
		lid := l.ID
		d.offLoop(func() func() {
			anc, _ := d.owners.ancestors(owner)
			return func() {
				l := d.exe.State().Leases[lid] // as it is now; nil is gone
				if l != nil && slices.Contains(anc, l.Owner) {
					d.stopOrRmAs(c, r, l, l.Owner)
					return
				}
				d.stopOrRmAs(c, r, l, owner)
			}
		})
		return
	}
	d.stopOrRmAs(c, r, l, caller)
}

func (d *Daemon) stopOrRmAs(c *wire.Conn, r *wire.Request, l *core.Lease, caller core.OwnerURI) {
	if l == nil {
		d.refuse(c, r, core.Refuse(core.ClassGone, "%s", r.Target))
		return
	}
	id, p := d.newReq(c, r)
	p.lease = l.ID
	if core.IsDeleting(l.State) && core.Stuck(l) == nil && r.Op == wire.OpRm && l.Owner == caller {
		delete(d.pend, id) // already committed: answer once it is gone, as a retried rm
		p.until = untilGone
		d.until = append(d.until, p)
		return
	}
	if r.Op == wire.OpRm {
		lid, dir := l.ID, d.leaseDir(l.Key)
		d.offLoop(func() func() {
			freed := view.Size(dir) // a folder walk, off the loop
			return func() {
				p.freed = freed
				d.deliver(core.Rm{Req: id, Caller: caller, ID: lid})
			}
		})
		return
	}
	d.deliver(core.Stop{Req: id, Caller: caller, ID: l.ID})
}

// ---------- calls: open, end ----------

func (d *Daemon) open(c *wire.Conn, peer core.ProcHandle, r *wire.Request, fds []int) {
	id, ok := callOf(peer)
	if !ok {
		closeFds(fds)
		d.refuse(c, r, core.Refuse(core.ClassRefused, "cannot read the caller's process"))
		return
	}
	owner, rf := d.caller(r) // a run needs none: its recipe leases are the call's
	if rf != nil {
		closeFds(fds)
		d.refuse(c, r, rf)
		return
	}
	call := core.Call{ID: id, CLI: peer, Owner: owner, Admitted: core.CallID(r.Admitted)}
	if len(r.Work) <= maxWork {
		call.Work = r.Work
		call.CPU = d.works().use[r.Work] // what it used when it last ran: a quiet hold admits by it (I18)
		call.Mem = d.mems().use[r.Work]  // and the memory it peaked at: every new run admits by it (I21)
	}
	var ask core.Ask = core.Light{}
	if r.Urgent != "" {
		if rf := core.CheckUrgent(r.Urgent, r.Quiet); rf != nil {
			closeFds(fds)
			d.refuse(c, r, rf)
			return
		}
	}
	if rf := core.CheckAlone(r.Alone, r.Quiet); rf != nil {
		closeFds(fds)
		d.refuse(c, r, rf)
		return
	}
	if r.Quiet {
		ask = core.QuietWaiting{Urgent: r.Urgent, Alone: r.Alone}
	}
	if r.Slot != "" {
		if rf := core.CheckSlot(r.Slot, r.Quiet, r.Exec != ""); rf != nil {
			closeFds(fds)
			d.refuse(c, r, rf)
			return
		}
		call.Slot = &core.Slot{Name: r.Slot, Size: d.cfg.SlotSize(r.Slot)}
	}
	if r.Exec != "" {
		l := d.leaseOf(r.Exec, owner)
		if l == nil {
			closeFds(fds)
			d.refuse(c, r, core.Refuse(core.ClassGone, "no lease %s", r.Exec))
			return
		}
		if len(r.Argv) == 0 || !filepath.IsAbs(r.Argv[0]) || len(fds) < 3 {
			closeFds(fds)
			d.refuse(c, r, core.Refuse(core.ClassRefused, "exec needs a command and its stdio"))
			return
		}
		call.Exec = l.ID
		cwd := ""
		if r.Ctx != nil && l.Plan.Source.Checkout != "" && (r.Ctx.Cwd == string(l.Plan.Source.Checkout) || strings.HasPrefix(r.Ctx.Cwd, string(l.Plan.Source.Checkout)+"/")) {
			cwd = r.Ctx.Cwd
		}
		if old := d.calls[id]; old != nil {
			closeFds(old.fds)
		}
		exports, _ := d.exportsOf(l)
		d.calls[id] = &callConn{conn: c, req: r.ID, fds: fds, argv: r.Argv, cwd: cwd, exports: exports}
	} else if cc := d.calls[id]; cc != nil {
		cc.conn = c
	}
	tmp := core.CallTmpDir(d.root, id)
	if err := os.MkdirAll(string(tmp), 0o700); err != nil {
		d.refuse(c, r, core.Refuse(core.ClassRefused, "%v", err))
		return
	}
	known := d.exe.State().Calls[id] != nil
	rid, p := d.newReq(c, r)
	p.call = id
	d.arm(rid, p, r.Max) // a call waiting on quiet or its exec's lease answers "waiting" at --max (I12)
	if len(r.Ports) > 0 {
		d.probeBusy(len(r.Ports) + 8)
	}
	d.readMemory() // the floor reads the machine as the call opens (I21)
	d.histOpen(&call, r)
	d.deliver(core.Open{Req: rid, Now: d.now(), Call: call, Ports: r.Ports, Ask: ask, Reattach: r.Reattach})
	if !known && d.exe.State().Calls[id] != nil {
		d.watchCall(id, peer)
	}
}

func closeFds(fds []int) {
	for _, fd := range fds {
		os.NewFile(uintptr(fd), "").Close()
	}
}

// end: the peer's command is done. The call ends, its leftovers stop, and
// the reply names them (§4.1).
func (d *Daemon) end(c *wire.Conn, peer core.ProcHandle, r *wire.Request) {
	id, ok := callOf(peer)
	if !ok {
		d.refuse(c, r, core.Refuse(core.ClassRefused, "cannot read the caller's process"))
		return
	}
	call, open := d.exe.State().Calls[id]
	p := &pending{conn: c, req: r}
	if h := d.hist[id]; h != nil && r.Code != nil {
		h.line.Exit = r.Code
	}
	if open {
		p.warn = append(core.EndWarn(call), d.besideWarn(id)...)
	}
	d.ends[id] = append(d.ends[id], p)
	if open {
		d.deliver(core.End{Call: id, Now: d.now()})
		d.deliver(core.Hint{}) // a CLI connection: an outside event (§5.3)
		return
	}
	if d.stopping[id] {
		return // its StopCall is in flight; Executed answers
	}
	delete(d.ends, id)
	c.Write(wire.Reply{ID: r.ID})
}

// execExited: an exec's command ended; its CLI gets the code.
func (d *Daemon) execExited(id core.CallID, h core.ProcHandle, code int) {
	roots := d.execRoots[id]
	i := slices.Index(roots, h)
	if i >= 0 {
		roots = slices.Delete(roots, i, i+1)
		d.execRoots[id] = roots
	}
	if len(roots) > 0 {
		return
	}
	d.execDone(id, code)
}

func (d *Daemon) execDone(id core.CallID, code int) {
	cc := d.calls[id]
	if cc == nil || cc.conn == nil {
		return // the CLI re-attaches and reads the recorded exit
	}
	cc.conn.Write(wire.Reply{ID: cc.req, Exit: &code})
}

// ---------- the core's replies ----------

func (d *Daemon) Ask(a core.AskOwners) { d.owners.ask(a) }

func (d *Daemon) Reply(rep core.Reply) {
	p := d.pend[rep.Req]
	if p == nil {
		return
	}
	delete(d.pend, rep.Req)
	if p.timer != nil {
		p.timer.Stop()
	}
	out := wire.Reply{ID: p.req.ID, Refusal: rep.Refusal, Lease: string(rep.Lease), Warn: rep.Warn, Ports: rep.Ports}
	switch p.req.Op {
	case wire.OpGet:
		if rep.Refusal != nil {
			out.Log = d.failLog(rep)
			break
		}
		for _, e := range rep.Exports {
			out.Exports = append(out.Exports, [2]string{e.Key, e.Value.String()})
		}
		out.Reused = rep.Reused
		if !rep.Reused {
			out.ReadySeconds = d.clock().Sub(p.t0).Seconds()
		}
		out.Load = load(d.p.Load())
		if l := d.exe.State().Leases[rep.Lease]; l != nil && p.head != "" && l.Plan.Source.Head != "" && l.Plan.Source.Head != p.head {
			out.Warn = append(out.Warn, fmt.Sprintf("%s runs %s at %s; you are at %s", l.ID, l.Plan.Source.Checkout, view.Short(l.Plan.Source.Head), view.Short(p.head)))
		}
	case wire.OpStop, wire.OpRm:
		if rep.Refusal != nil {
			break
		}
		p.until = untilShed
		if p.req.Op == wire.OpRm {
			p.until = untilGone
		}
		d.until = append(d.until, p)
		return
	case wire.OpOpen:
		if rep.Refusal != nil {
			out.Log = d.failLog(rep)
			break
		}
		out.Tmp = string(core.CallTmpDir(d.root, p.call))
		out.Load = load(d.p.Load())
	case wire.OpAPI:
		if rep.Refusal != nil {
			break
		}
		out.Body = d.apiBody(p, rep)
	}
	p.conn.Write(out)
	switch {
	case p.req.Op == wire.OpOpen:
		d.histReplied(p.call, rep.Refusal, p.maxed)
	case p.req.Op == wire.OpGet && rep.Refusal != nil:
		d.histRefused(p.req, rep.Refusal, p.maxed, d.clock().Sub(p.t0))
	}
}

func load(l core.LoadStamp) *core.LoadStamp { return &l }

func (d *Daemon) failLog(rep core.Reply) []string {
	l := d.exe.State().Leases[rep.Lease]
	if l == nil {
		return nil
	}
	if f, ok := l.State.(core.Failed); ok {
		if len(f.Tail) > 0 {
			return f.Tail
		}
		return machine.Tail(d.root, l.Key, f.Step)
	}
	return nil
}

// exportsOf is the lease's exports, LEASE first, for an exec's command.
func (d *Daemon) exportsOf(l *core.Lease) ([]core.EnvVar, error) {
	return core.Exports(d.exe.State(), l)
}

// ---------- lease-client/1 ----------

func (d *Daemon) api(c *wire.Conn, peer core.ProcHandle, r *wire.Request) {
	m, h, ok := d.p.MemberOf(peer.Pid)
	ok = ok && h.Same(peer) // the member at the peer's pid is the peer, not a process that reused it
	if r.Method == wire.MethodHello {
		if rf := r.Hello(); rf != nil {
			d.refuse(c, r, rf)
			return
		}
		d.hello(c, r, m, ok)
		return
	}
	method, rf := r.ClientMethod()
	if rf != nil {
		d.refuse(c, r, rf)
		return
	}
	switch mt := method.(type) {
	case core.ClientPort:
		d.probeBusy(8)
	case core.ClientNeed:
		if nk, isKind := mt.Need.Of.(core.NeedKind); isKind {
			if _, ok := d.kinds.Kind(nk.Kind); !ok {
				d.refuse(c, r, core.Refuse(core.ClassRefused, "no kind %s", nk.Kind))
				return
			}
		}
	case core.ClientSpawn, core.ClientRelease:
	}
	id, p := d.newReq(c, r)
	p.method = method
	if _, isNeed := method.(core.ClientNeed); isNeed {
		d.arm(id, p, r.Max) // a need waits for its child lease, bounded as a get
	}
	d.deliver(core.Client{Req: id, Now: d.now(), Peer: m, PeerOK: ok, Method: method})
}

func (d *Daemon) hello(c *wire.Conn, r *wire.Request, m core.Mark, ok bool) {
	lm, isLease := m.(core.LeaseMark)
	if !ok || !isLease {
		d.refuse(c, r, core.Refuse(core.ClassRefused, "not a member"))
		return
	}
	l := d.exe.State().Leases[lm.ID]
	if l == nil {
		d.refuse(c, r, core.Refuse(core.ClassGone, "%s", lm.ID))
		return
	}
	type added struct {
		Kind  string `json:"kind"`
		State string `json:"state"`
		Port  uint16 `json:"port,omitempty"`
		Pid   int    `json:"pid,omitempty"`
		Lease string `json:"lease,omitempty"`
	}
	out := struct {
		Protocol string            `json:"protocol"`
		Lease    string            `json:"lease"`
		Step     string            `json:"step"`
		Dir      string            `json:"dir"`
		Dirs     map[string]string `json:"dirs"`
		Methods  []string          `json:"methods"`
		Added    map[string]added  `json:"added"`
	}{Protocol: wire.ClientProtocol, Lease: string(l.ID), Step: lm.Step, Dir: d.leaseDir(l.Key), Dirs: map[string]string{}, Methods: wire.ClientMethods, Added: map[string]added{}}
	for i, st := range l.Plan.Steps {
		if dm, ok := l.Runs[i].(core.DirMade); ok {
			out.Dirs[st.StepName()] = string(dm.Path)
		}
	}
	for name, a := range l.Added {
		ad := added{Kind: addedKind(a.Step), State: "starting"} // NotYet: its start is in flight
		switch run := a.Run.(type) {
		case core.PortClaimed:
			ad.State, ad.Port = "claimed", run.Port
		case core.ProcUp:
			ad.State, ad.Pid = "up", run.H.Pid
		case core.ProcDown, core.Lost:
			ad.State = "down"
		case core.NeedHeld:
			ad.State, ad.Lease = d.stateOf(run.ID), string(run.ID)
		default:
		}
		out.Added[name] = ad
	}
	b, _ := json.Marshal(out)
	c.Write(wire.Reply{ID: r.ID, Lease: string(l.ID), Body: b})
}

// addedKind is what hello names a thing a client added: a port, a proc or
// a need, the three steps a client adds.
func addedKind(st core.Step) string {
	switch st.(type) {
	case core.Port:
		return "port"
	case core.Proc:
		return "proc"
	case core.Need:
		return "need"
	default:
		return "step" // no client adds another
	}
}

func (d *Daemon) stateOf(id core.LeaseID) string {
	if l := d.exe.State().Leases[id]; l != nil {
		return core.StateName(l.State)
	}
	return "gone"
}

func (d *Daemon) apiBody(p *pending, rep core.Reply) json.RawMessage {
	switch m := p.method.(type) {
	case core.ClientPort:
		if len(rep.Ports) > 0 {
			b, _ := json.Marshal(map[string]uint16{"port": rep.Ports[0]})
			return b
		}
	case core.ClientSpawn:
		if l := d.exe.State().Leases[rep.Lease]; l != nil {
			if up, ok := l.Added[m.Proc.Name].Run.(core.ProcUp); ok {
				b, _ := json.Marshal(map[string]int{"pid": up.H.Pid})
				return b
			}
		}
	case core.ClientNeed:
		ex := map[string]string{}
		for _, e := range rep.Exports {
			ex[e.Key] = e.Value.String()
		}
		b, _ := json.Marshal(map[string]any{"exports": ex})
		return b
	case core.ClientRelease:
	}
	return json.RawMessage("{}")
}

// ---------- the verbs that only read ----------

// read serves the verbs that only read: ls, why, logs, owns, and the
// daemon's own state for the test suite. None of them enters the core.
// They read a copy of the state off the loop, since they may walk folders
// and start ps or lsof, and a ready get must never wait behind them.
func (d *Daemon) read(c *wire.Conn, r *wire.Request) {
	if r.Op == wire.OpLs || r.Op == wire.OpWhy || r.Op == wire.OpLogs {
		d.deliver(core.Hint{}) // a CLI connection asks the owners again (§5.3)
	}
	if r.Op == wire.OpState {
		b, _ := json.Marshal(d.view.Snapshot(d.exe.State()))
		c.Write(wire.Reply{ID: r.ID, Body: b})
		return
	}
	if r.Op == wire.OpMachine { // no folder walks: placement asks it on every placed run
		d.readMemory()
		b, _ := json.Marshal(d.view.Machine(d.exe.State(), d.samp.last))
		c.Write(wire.Reply{ID: r.ID, Body: b})
		return
	}
	owner, rf := d.caller(r)
	if rf != nil && (r.Op == wire.OpLs || r.Op == wire.OpLogs) {
		d.refuse(c, r, rf)
		return
	}
	if r.Op == wire.OpLs && r.All {
		d.readMemory() // ls --all shows the machine now
	}
	st, cpu := view.CopyState(d.exe.State()), d.samp.last
	d.offLoop(func() func() { // the idle exit waits for the reply
		var out wire.Reply
		switch r.Op {
		case wire.OpLs:
			out.Text = d.view.Ls(st, r.All, owner, cpu)
		case wire.OpWhy:
			out.Text = d.view.Why(st, r.What)
		case wire.OpLogs:
			if l := leaseIn(st, r.Target, owner); l != nil {
				out.Text = d.view.Logs(l, r)
			} else {
				out.Refusal = core.Refuse(core.ClassGone, "no lease %s", r.Target)
			}
		case wire.OpOwns:
			out.Owned = d.view.Owns(st, r.Pids)
		}
		out.ID = r.ID
		c.Write(out)
		return func() {}
	})
}

// doctor answers lease doctor. The state is read on the loop; the
// membership of the asked pids, which scans the process table, is not.
func (d *Daemon) doctor(c *wire.Conn, r *wire.Request) {
	rep, err := d.view.Doctor(d.exe.State())
	if err != nil {
		c.Write(wire.Reply{ID: r.ID, Refusal: core.Refuse(core.ClassUnavailable, "%v", err)})
		return
	}
	pids := r.Pids
	st := d.exe.State()
	byOwner := map[string][]view.Unanswered{}
	for _, l := range st.Leases {
		if l.Owner.Scheme() != "call" {
			byOwner[l.Owner.String()] = append(byOwner[l.Owner.String()], view.Unanswered{Lease: l.ID, Name: l.Name, Owner: l.Owner.String(), Unused: d.view.Ago(l.LastUse)})
		}
	}
	rep.Reaps = len(d.cfg.Owner.Acting) > 0
	d.offLoop(func() func() {
		d.view.Members(&rep, pids)
		rep.Unanswered = d.owners.unansweredLeases(byOwner)
		b, _ := json.Marshal(rep)
		c.Write(wire.Reply{ID: r.ID, Body: b})
		return func() {}
	})
}
