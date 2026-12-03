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

// DefaultMax is a get's --max (§4.1).
const DefaultMax = 100 * time.Second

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
	case wire.OpLs, wire.OpWhy, wire.OpLogs, wire.OpOwns, wire.OpState:
		d.read(c, r)
	case wire.OpDoctor:
		d.doctor(c, r)
	default:
		refuse(c, r, core.Refuse(core.ClassRefused, "unknown op %s", r.Op))
	}
}

func refuse(c *wire.Conn, r *wire.Request, rf *core.Refusal) {
	c.Write(wire.Reply{ID: r.ID, Refusal: rf})
}

// callOf is the peer's call id: its own handle (§2); false when the
// peer could not be read.
func callOf(peer core.ProcHandle) (core.CallID, bool) {
	if peer.Pid <= 0 {
		return "", false
	}
	return core.CallID(fmt.Sprintf("%d@%d", peer.Pid, peer.StartUs)), true
}

func (d *Daemon) newReq(c *wire.Conn, r *wire.Request) (core.ReqID, *pending) {
	d.nextReq++
	p := &pending{conn: c, req: r, t0: d.clock()}
	d.pend[d.nextReq] = p
	return d.nextReq, p
}

// arm bounds a request by its --max: past it the core answers "waiting".
func (d *Daemon) arm(id core.ReqID, p *pending, max float64) {
	p.timer = time.AfterFunc(maxOf(max), func() {
		d.post(func() {
			if d.pend[id] == p {
				d.deliver(core.Expired{Req: id})
			}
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
	owner, err := core.ParseOwner(r.Owner)
	if r.Owner == "" || err != nil {
		refuse(c, r, &core.Refusal{Class: core.ClassRefused, Cause: d.cfg.NoOwner(), Next: "lease run <recipe> -- <cmd>"})
		return
	}
	var call core.CallID
	if r.InCall {
		id, ok := callOf(peer)
		if !ok || d.exe.State().Calls[id] == nil {
			refuse(c, r, core.Refuse(core.ClassRefused, "the call is not open"))
			return
		}
		call = id
	}
	if r.For != "" {
		d.offLoop(func() func() {
			anc, err := d.owners.ancestors(owner)
			return func() {
				if err != nil || len(anc) == 0 {
					refuse(c, r, &core.Refusal{Class: core.ClassRefused, Cause: fmt.Sprintf("--for %s: %s has no known %s", r.For, owner, r.For), Next: "lease get without --for"})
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
		pl, rf := d.plan.For(r, name, params, maxOf(r.Max))
		return func() {
			if rf != nil {
				refuse(c, r, rf)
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
	owner, err := core.ParseOwner(r.Owner)
	if err != nil {
		refuse(c, r, core.Refuse(core.ClassRefused, "%s", d.cfg.NoOwner()))
		return
	}
	l := d.leaseOf(r.Target, owner)
	if l == nil {
		refuse(c, r, core.Refuse(core.ClassGone, "no lease %s", r.Target))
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
		refuse(c, r, core.Refuse(core.ClassGone, "%s", r.Target))
		return
	}
	id, p := d.newReq(c, r)
	p.lease = l.ID
	if dl, deleting := l.State.(core.Deleting); deleting && dl.Stuck == nil && r.Op == wire.OpRm && l.Owner == caller {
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
		refuse(c, r, core.Refuse(core.ClassRefused, "cannot read the caller's process"))
		return
	}
	owner, err := core.ParseOwner(r.Owner)
	if err != nil {
		owner = core.OwnerURI{}
	}
	call := core.Call{ID: id, CLI: peer, Owner: owner, Admitted: core.CallID(r.Admitted)}
	var ask core.Ask = core.Light{}
	switch {
	case r.Quiet && r.Heavy:
		closeFds(fds)
		refuse(c, r, core.Refuse(core.ClassRefused, "bad params: --heavy and --quiet exclude each other"))
		return
	case r.Quiet:
		ask = core.QuietWaiting{}
	case r.Heavy:
		if r.Work == "" || len(r.Work) > 512 {
			closeFds(fds)
			refuse(c, r, core.Refuse(core.ClassRefused, "bad params: --heavy needs a work name of 1 to 512 bytes"))
			return
		}
		ask = core.HeavyWaiting{Work: r.Work, Demand: d.demand(r.Work)}
	}
	if r.Exec != "" {
		l := d.leaseOf(r.Exec, owner)
		if l == nil {
			closeFds(fds)
			refuse(c, r, core.Refuse(core.ClassGone, "no lease %s", r.Exec))
			return
		}
		if len(r.Argv) == 0 || !filepath.IsAbs(r.Argv[0]) || len(fds) < 3 {
			closeFds(fds)
			refuse(c, r, core.Refuse(core.ClassRefused, "exec needs a command and its stdio"))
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
		refuse(c, r, core.Refuse(core.ClassRefused, "%v", err))
		return
	}
	known := d.exe.State().Calls[id] != nil
	rid, p := d.newReq(c, r)
	p.call = id
	d.arm(rid, p, r.Max) // a call waiting on quiet or its exec's lease answers "waiting" at --max (I12)
	if len(r.Ports) > 0 {
		d.probeBusy(len(r.Ports) + 8)
	}
	d.deliver(core.Open{Req: rid, Now: d.now(), Call: call, Ports: r.Ports, Ask: ask})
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
		refuse(c, r, core.Refuse(core.ClassRefused, "cannot read the caller's process"))
		return
	}
	_, open := d.exe.State().Calls[id]
	d.ends[id] = append(d.ends[id], &pending{conn: c, req: r})
	if open {
		d.deliver(core.End{Call: id})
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
			out.Exports = append(out.Exports, [2]string{e.Key, string(e.Value)})
		}
		out.Ready = "reused"
		if !rep.Reused {
			out.Ready = fmt.Sprintf("started %.1fs", d.clock().Sub(p.t0).Seconds())
		}
		out.Load = view.Load(d.p.Load())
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
		out.Load = view.Load(d.p.Load())
	case wire.OpAPI:
		if rep.Refusal != nil {
			break
		}
		out.Body = d.apiBody(p, rep)
	}
	p.conn.Write(out)
}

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

// clientMethods is what hello lists.
var clientMethods = []string{"hello", "port", "spawn", "need", "release"}

func (d *Daemon) api(c *wire.Conn, peer core.ProcHandle, r *wire.Request) {
	m, h, ok := d.p.MemberOf(peer.Pid)
	ok = ok && h.Same(peer) // the member at the peer's pid is the peer, not a process that reused it
	if r.Method == "hello" {
		d.hello(c, r, m, ok)
		return
	}
	var method core.ClientMethod
	switch r.Method {
	case "port":
		var b struct{ Name string }
		json.Unmarshal(r.Body, &b)
		method = core.ClientPort{Name: b.Name}
	case "release":
		var b struct{ Name string }
		json.Unmarshal(r.Body, &b)
		method = core.ClientRelease{Name: b.Name}
	case "spawn":
		p, err := parseSpawn(r.Body)
		if err != nil {
			refuse(c, r, core.Refuse(core.ClassRefused, "%v", err))
			return
		}
		method = core.ClientSpawn{Proc: p}
	case "need":
		d.need(c, r, m, ok)
		return
	default:
		refuse(c, r, core.Refuse(core.ClassContract, "lease-client/1 has no method %s", r.Method))
		return
	}
	id, _ := d.newReq(c, r)
	if _, isPort := method.(core.ClientPort); isPort {
		d.probeBusy(8)
	}
	d.deliver(core.Client{Req: id, Now: d.now(), Peer: m, PeerOK: ok, Method: method})
}

// spawnReq is spawn's request body (§5.4).
type spawnReq struct {
	Name        string            `json:"name"`
	Argv        []string          `json:"argv"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env"`
	Ready       string            `json:"ready"`
	ReadyWithin int               `json:"ready_within"`
	Stop        []string          `json:"stop"`
	StopWithin  int               `json:"stop_within"`
	StopSignal  string            `json:"stop_signal"`
}

func parseSpawn(b []byte) (core.Proc, error) {
	var s spawnReq
	if err := json.Unmarshal(b, &s); err != nil {
		return core.Proc{}, err
	}
	if len(s.Argv) == 0 {
		return core.Proc{}, fmt.Errorf("spawn needs argv")
	}
	p := core.Proc{Name: s.Name, Exe: core.AbsPath(s.Argv[0]), Cwd: core.RelPath(s.Cwd),
		ReadyWithin: core.Seconds(max(s.ReadyWithin, 0)), StopSignal: core.Signal(s.StopSignal)}
	for _, a := range s.Argv {
		p.Argv = append(p.Argv, core.Word(a))
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		p.Env = append(p.Env, core.EnvVar{Key: k, Value: core.Word(s.Env[k])})
	}
	for _, a := range s.Stop {
		p.Stop.Argv = append(p.Stop.Argv, core.Word(a))
	}
	p.Stop.Within = core.Seconds(max(s.StopWithin, 0))
	pr, err := core.ParseProbe(s.Ready)
	if err != nil {
		return core.Proc{}, err
	}
	p.Ready = pr
	return p, nil
}

func (d *Daemon) hello(c *wire.Conn, r *wire.Request, m core.Mark, ok bool) {
	lm, isLease := m.(core.LeaseMark)
	if !ok || !isLease {
		refuse(c, r, core.Refuse(core.ClassRefused, "not a member"))
		return
	}
	l := d.exe.State().Leases[lm.ID]
	if l == nil {
		refuse(c, r, core.Refuse(core.ClassGone, "%s", lm.ID))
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
	}{Protocol: "lease-client/1", Lease: string(l.ID), Step: lm.Step, Dir: d.leaseDir(l.Key), Dirs: map[string]string{}, Methods: clientMethods, Added: map[string]added{}}
	for i, st := range l.Plan.Steps {
		if dm, ok := l.Runs[i].(core.DirMade); ok {
			out.Dirs[st.StepName()] = string(dm.Path)
		}
	}
	for name, a := range l.Added {
		switch run := a.Run.(type) {
		case core.PortClaimed:
			out.Added[name] = added{Kind: "port", State: "claimed", Port: run.Port}
		case core.ProcUp:
			out.Added[name] = added{Kind: "proc", State: "up", Pid: run.H.Pid}
		case core.ProcDown:
			out.Added[name] = added{Kind: "proc", State: "down"}
		case core.NeedHeld:
			out.Added[name] = added{Kind: "need", State: d.stateOf(run.ID), Lease: string(run.ID)}
		default:
			out.Added[name] = added{Kind: fmt.Sprintf("%T", a.Step), State: "down"}
		}
	}
	b, _ := json.Marshal(out)
	c.Write(wire.Reply{ID: r.ID, Lease: string(l.ID), Body: b})
}

func (d *Daemon) stateOf(id core.LeaseID) string {
	if l := d.exe.State().Leases[id]; l != nil {
		return core.StateName(l.State)
	}
	return "gone"
}

func (d *Daemon) apiBody(p *pending, rep core.Reply) json.RawMessage {
	switch p.req.Method {
	case "port":
		if len(rep.Ports) > 0 {
			b, _ := json.Marshal(map[string]uint16{"port": rep.Ports[0]})
			return b
		}
	case "spawn":
		var s spawnReq
		json.Unmarshal(p.req.Body, &s)
		if l := d.exe.State().Leases[rep.Lease]; l != nil {
			if up, ok := l.Added[s.Name].Run.(core.ProcUp); ok {
				b, _ := json.Marshal(map[string]int{"pid": up.H.Pid})
				return b
			}
		}
	case "need":
		ex := map[string]string{}
		for _, e := range rep.Exports {
			ex[e.Key] = string(e.Value)
		}
		b, _ := json.Marshal(map[string]any{"exports": ex})
		return b
	}
	return json.RawMessage("{}")
}

// need is lease-client/1's need: a kind, as a recipe's needs entry gives
// one, held by the caller's lease and answered with its exports (§5.4).
func (d *Daemon) need(c *wire.Conn, r *wire.Request, m core.Mark, ok bool) {
	var b struct {
		Name   string          `json:"name"`
		Kind   string          `json:"kind"`
		Recipe string          `json:"recipe"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(r.Body, &b); err != nil || b.Name == "" || (b.Kind == "") == (b.Recipe == "") {
		refuse(c, r, core.Refuse(core.ClassRefused, "need takes {name, kind or recipe, params}"))
		return
	}
	n := core.Need{Name: b.Name}
	if b.Kind != "" {
		if _, ok := d.kinds.Kind(b.Kind); !ok {
			refuse(c, r, core.Refuse(core.ClassRefused, "no kind %s", b.Kind))
			return
		}
		var params map[string]any
		if len(b.Params) > 0 {
			if err := json.Unmarshal(b.Params, &params); err != nil {
				refuse(c, r, core.Refuse(core.ClassRefused, "params: %v", err))
				return
			}
		}
		canon, _ := json.Marshal(params) // map keys sorted: the same params give the same bytes
		n.Of = core.NeedKind{Kind: b.Kind, Params: canon}
	} else {
		params := map[string]string{}
		if len(b.Params) > 0 {
			if err := json.Unmarshal(b.Params, &params); err != nil {
				refuse(c, r, core.Refuse(core.ClassRefused, "a recipe need's params are strings"))
				return
			}
		}
		n.Of = core.NeedRecipe{Recipe: b.Recipe, Params: params}
	}
	id, p := d.newReq(c, r)
	d.arm(id, p, r.Max)
	d.deliver(core.Client{Req: id, Now: d.now(), Peer: m, PeerOK: ok, Method: core.ClientNeed{Need: n}})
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
	st := view.CopyState(d.exe.State())
	d.offLoop(func() func() { // the idle exit waits for the reply
		var out wire.Reply
		switch r.Op {
		case wire.OpLs:
			out.Text = d.view.Ls(st, r)
		case wire.OpWhy:
			out.Text = d.view.Why(st, r.What)
		case wire.OpLogs:
			if l := leaseIn(st, r.Target, ownerOrZero(r.Owner)); l != nil {
				out.Text = d.view.Logs(l, r)
			} else {
				out.Refusal = core.Refuse(core.ClassGone, "no lease %s", r.Target)
			}
		case wire.OpOwns:
			out.Text = d.view.Owns(st, r.Pids)
		}
		out.ID = r.ID
		c.Write(out)
		return func() {}
	})
}

func ownerOrZero(s string) core.OwnerURI {
	o, _ := core.ParseOwner(s)
	return o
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
	d.offLoop(func() func() {
		d.view.Members(&rep, pids)
		b, _ := json.Marshal(rep)
		c.Write(wire.Reply{ID: r.ID, Body: b})
		return func() {}
	})
}
