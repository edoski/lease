package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

// DefaultMax is a get's --max (§4.1).
const DefaultMax = 100 * time.Second

// handle serves one request on the loop.
func (d *Daemon) handle(c *wire.Conn, pid int, r *wire.Request, fds []int) {
	switch r.Op {
	case wire.OpPing:
		c.Write(wire.Reply{ID: r.ID, Code: wire.ExitOK, Text: strconv.Itoa(os.Getpid())})
	case wire.OpGet:
		d.get(c, pid, r)
	case wire.OpStop, wire.OpRm:
		d.stopOrRm(c, r)
	case wire.OpOpen:
		d.open(c, pid, r, fds)
	case wire.OpEnd:
		d.end(c, pid, r)
	case wire.OpAPI:
		d.api(c, pid, r)
	case wire.OpLs, wire.OpWhy, wire.OpLogs, wire.OpOwns, wire.OpState:
		d.read(c, r)
	case wire.OpDoctor:
		d.doctor(c, r)
	default:
		c.Write(wire.Reply{ID: r.ID, Code: wire.ExitRefused, Line: "refused: unknown op " + r.Op})
	}
}

func refuse(c *wire.Conn, r *wire.Request, code int, line string) {
	c.Write(wire.Reply{ID: r.ID, Code: code, Line: line})
}

// callOf is the peer's call id: its own handle (§2).
func callOf(pid int) (core.CallID, core.ProcHandle, bool) {
	h, ok := HandleOf(pid)
	if !ok {
		return "", h, false
	}
	return core.CallID(fmt.Sprintf("%d@%d", h.Pid, h.StartUs)), h, true
}

func (d *Daemon) newReq(c *wire.Conn, r *wire.Request) (core.ReqID, *pending) {
	d.nextReq++
	p := &pending{conn: c, req: r, t0: time.Now()}
	d.pend[d.nextReq] = p
	return d.nextReq, p
}

// arm bounds a request by its --max: past it the core answers "waiting".
func (d *Daemon) arm(id core.ReqID, p *pending, max float64) {
	dur := DefaultMax
	if max > 0 {
		dur = time.Duration(max * float64(time.Second))
	}
	p.timer = time.AfterFunc(dur, func() {
		d.post(func() {
			if d.pend[id] == p {
				d.deliver(core.Expired{Req: id})
			}
		})
	})
}

// leaseOf resolves a target to a live lease: its id, or the owner's name.
func (d *Daemon) leaseOf(target string, owner core.OwnerURI) *core.Lease {
	return leaseIn(d.exe.State(), target, owner)
}

func leaseIn(st *core.State, target string, owner core.OwnerURI) *core.Lease {
	if l := st.Leases[core.LeaseID(target)]; l != nil {
		return l
	}
	var found *core.Lease
	for _, l := range st.Leases {
		if l.Owner == owner && l.Name == target {
			if _, del := l.State.(core.Deleting); !del {
				found = l
			}
		}
	}
	return found
}

// ---------- get ----------

func (d *Daemon) get(c *wire.Conn, pid int, r *wire.Request) {
	owner, err := core.ParseOwner(r.Owner)
	if r.Owner == "" || err != nil {
		refuse(c, r, wire.ExitRefused, "refused: no owner (LEASE_OWNER and T3CODE_THREAD_ID are unset); next: lease run <recipe> -- <cmd>")
		return
	}
	var call core.CallID
	if r.InCall {
		id, _, ok := callOf(pid)
		if !ok || d.exe.State().Calls[id] == nil {
			refuse(c, r, wire.ExitRefused, "refused: the call is not open")
			return
		}
		call = id
	}
	if r.For != "" {
		d.lowering++
		go func() {
			anc, err := d.owners.ancestors(owner)
			d.post(func() {
				d.lowering--
				if err != nil || len(anc) == 0 {
					refuse(c, r, wire.ExitRefused, fmt.Sprintf("refused: --for %s: %s has no known %s; next: lease get without --for", r.For, owner, r.For))
					d.maybeIdle()
					return
				}
				to := anc[0]
				if r.For == "root" {
					to = anc[len(anc)-1]
				}
				d.getFor(c, r, to, owner, call)
			})
		}()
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
		p.reused = isReady(l)
		d.arm(id, p, r.Max)
		d.deliver(core.Use{Req: id, Now: now(), Caller: caller, Call: call, ID: l.ID, Inputs: d.inputsOf(l, r.Ctx)})
		return
	}
	if call != "" && !named {
		owner, caller = core.CallOwner(call), core.CallOwner(call) // a run's own lease lives for the call
	}
	d.lowering++
	go func() {
		pl, err := d.planFor(r, name, params)
		d.post(func() {
			d.lowering--
			if err != nil {
				code := wire.ExitRefused
				if pl.code != 0 {
					code = pl.code
				}
				refuse(c, r, code, err.Error())
				d.maybeIdle()
				return
			}
			if pl.name == "" {
				pl.name = name
			}
			id, p := d.newReq(c, r)
			if l := d.byName(owner, pl.name); l != nil {
				p.reused = isReady(l) && l.Ident == pl.ident
			}
			if r.Ctx != nil {
				p.head = r.Ctx.Head
			}
			d.arm(id, p, r.Max)
			if !p.reused {
				d.probeBusy(portSteps(pl.plan) + 8)
			}
			d.deliver(core.Get{Req: id, Now: now(), Owner: owner, Caller: caller, Call: call, Name: pl.name,
				Ident: pl.ident, Plan: pl.plan, Asked: pl.asked, Key: newKey(d.root), Inputs: pl.inputs})
		})
	}()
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

func (d *Daemon) byName(owner core.OwnerURI, name string) *core.Lease {
	for _, l := range d.exe.State().Leases {
		if _, del := l.State.(core.Deleting); !del && l.Owner == owner && l.Name == name {
			return l
		}
	}
	return nil
}

// ---------- stop, rm ----------

func (d *Daemon) stopOrRm(c *wire.Conn, r *wire.Request) {
	owner, err := core.ParseOwner(r.Owner)
	if err != nil {
		refuse(c, r, wire.ExitRefused, "refused: no owner (LEASE_OWNER and T3CODE_THREAD_ID are unset)")
		return
	}
	l := d.leaseOf(r.Target, owner)
	if l == nil {
		refuse(c, r, wire.ExitRefused, fmt.Sprintf("gone: no lease %s; next: lease ls", r.Target))
		return
	}
	caller := owner
	if caller != l.Owner {
		// the owner's ancestors may stop and remove its leases (§4.1)
		d.lowering++
		lid := l.ID
		go func() {
			anc, _ := d.owners.ancestors(owner)
			d.post(func() {
				d.lowering--
				if l := d.exe.State().Leases[lid]; l != nil && slices.Contains(anc, l.Owner) {
					d.stopOrRmAs(c, r, l, l.Owner)
					return
				}
				d.stopOrRmAs(c, r, l, owner)
			})
		}()
		return
	}
	d.stopOrRmAs(c, r, l, caller)
}

func (d *Daemon) stopOrRmAs(c *wire.Conn, r *wire.Request, l *core.Lease, caller core.OwnerURI) {
	if l == nil {
		refuse(c, r, wire.ExitRefused, "gone: "+r.Target)
		return
	}
	id, p := d.newReq(c, r)
	p.lease = l.ID
	if dl, deleting := l.State.(core.Deleting); deleting && dl.Stuck == nil && r.Op == wire.OpRm && l.Owner == caller {
		delete(d.pend, id) // already committed: answer once it is gone, as a retried rm
		p.until = "gone"
		d.until = append(d.until, p)
		return
	}
	if r.Op == wire.OpRm {
		d.lowering++
		lid, dir := l.ID, d.leaseDir(l.Key)
		go func() {
			freed := duBytes(dir) // a folder walk, off the loop
			d.post(func() {
				d.lowering--
				p.freed = freed
				d.deliver(core.Rm{Req: id, Caller: caller, ID: lid})
			})
		}()
		return
	}
	d.deliver(core.Stop{Req: id, Caller: caller, ID: l.ID})
}

// ---------- calls: open, end ----------

func (d *Daemon) open(c *wire.Conn, pid int, r *wire.Request, fds []int) {
	id, h, ok := callOf(pid)
	if !ok {
		closeFds(fds)
		refuse(c, r, wire.ExitRefused, "refused: cannot read the caller's process")
		return
	}
	owner, err := core.ParseOwner(r.Owner)
	if err != nil {
		owner = core.OwnerURI{}
	}
	call := core.Call{ID: id, CLI: h, Owner: owner, Admitted: core.CallID(r.Admitted)}
	if r.Exec != "" {
		l := d.leaseOf(r.Exec, owner)
		if l == nil {
			closeFds(fds)
			refuse(c, r, wire.ExitRefused, fmt.Sprintf("gone: no lease %s; next: lease ls", r.Exec))
			return
		}
		if len(r.Argv) == 0 || !filepath.IsAbs(r.Argv[0]) || len(fds) < 3 {
			closeFds(fds)
			refuse(c, r, wire.ExitRefused, "refused: exec needs a command and its stdio")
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
		refuse(c, r, wire.ExitRefused, "refused: "+err.Error())
		return
	}
	known := d.exe.State().Calls[id] != nil
	rid, p := d.newReq(c, r)
	p.call = id
	d.arm(rid, p, r.Max) // a call waiting on quiet or its exec's lease answers "waiting" at --max (I12)
	if len(r.Ports) > 0 {
		d.probeBusy(len(r.Ports) + 8)
	}
	d.deliver(core.Open{Req: rid, Now: now(), Call: call, Ports: r.Ports, Quiet: r.Quiet})
	if !known && d.exe.State().Calls[id] != nil {
		d.watchCall(id, h)
	}
}

func closeFds(fds []int) {
	for _, fd := range fds {
		os.NewFile(uintptr(fd), "").Close()
	}
}

// end: the peer's command is done. The call ends, its leftovers stop, and
// the reply names them (§4.1).
func (d *Daemon) end(c *wire.Conn, pid int, r *wire.Request) {
	id, _, ok := callOf(pid)
	if !ok {
		refuse(c, r, wire.ExitRefused, "refused: cannot read the caller's process")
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
	c.Write(wire.Reply{ID: r.ID, Code: wire.ExitOK})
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
	cc.conn.Write(wire.Reply{ID: cc.req, Code: wire.ExitOK, Exit: &code})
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
	out := wire.Reply{ID: p.req.ID, Code: exitOf(rep.Code), Lease: string(rep.Lease), Warn: rep.Warn, Ports: rep.Ports}
	switch p.req.Op {
	case wire.OpGet:
		if rep.Code != core.OK {
			out.Line = d.failLine(rep)
			out.Log = d.failLog(rep)
			break
		}
		for _, e := range rep.Exports {
			out.Exports = append(out.Exports, [2]string{e.Key, string(e.Value)})
		}
		out.Ready = "reused"
		if !p.reused {
			out.Ready = fmt.Sprintf("started %.1fs", time.Since(p.t0).Seconds())
		}
		out.Load = loadText(d.p.Load())
		if l := d.exe.State().Leases[rep.Lease]; l != nil && p.head != "" && l.Plan.Source.Head != "" && l.Plan.Source.Head != p.head {
			out.Warn = append(out.Warn, fmt.Sprintf("%s runs %s at %s; you are at %s", l.ID, l.Plan.Source.Checkout, short(l.Plan.Source.Head), short(p.head)))
		}
	case wire.OpStop, wire.OpRm:
		if rep.Code != core.OK {
			out.Line = d.failLine(rep)
			break
		}
		p.until = "shed"
		if p.req.Op == wire.OpRm {
			p.until = "gone"
		}
		d.until = append(d.until, p)
		return
	case wire.OpOpen:
		if rep.Code != core.OK {
			out.Line = d.failLine(rep)
			out.Log = d.failLog(rep)
			if p.req.Exec != "" && out.Code != wire.ExitWaiting {
				out.Code = wire.ExitRunFailed
			}
			break
		}
		out.Call = string(p.call)
		out.Tmp = string(core.CallTmpDir(d.root, p.call))
		out.Load = loadText(d.p.Load())
		if p.req.Exec != "" {
			out.Line = "started"
		}
	case wire.OpAPI:
		if rep.Code != core.OK {
			out.Line = d.failLine(rep)
			break
		}
		out.Body = d.apiBody(p, rep)
	}
	p.conn.Write(out)
}

func short(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

func loadText(l core.LoadStamp) string {
	return fmt.Sprintf("%.1f/%d", float64(l.Load1Milli)/1000, l.Cores)
}

func exitOf(c core.Code) int {
	switch c {
	case core.OK:
		return wire.ExitOK
	case core.Refused:
		return wire.ExitRefused
	case core.StillWait:
		return wire.ExitWaiting
	case core.StartFail:
		return wire.ExitStartFailed
	case core.ForeignCode:
		return wire.ExitForeign
	case core.Mismatch:
		return wire.ExitMismatch
	}
	return wire.ExitRefused
}

// failLine is the core's line with the next command to run (§4.2).
func (d *Daemon) failLine(rep core.Reply) string {
	line := trimLine(rep.Line)
	if strings.Contains(line, "; next:") {
		return line
	}
	switch rep.Code {
	case core.StillWait:
		return line + "; next: rerun the same command"
	case core.StartFail:
		step := d.failedStep(rep.Lease)
		if step == "" {
			return "start-failed: " + line + "; next: lease logs " + string(rep.Lease)
		}
		return "start-failed: " + line + "; next: lease logs " + string(rep.Lease) + " " + step
	case core.ForeignCode:
		if strings.Contains(line, "nothing listens") {
			return line + "; next: rerun the same command, which restarts what stopped serving"
		}
		return line + "; next: lease why " + firstNumber(line)
	case core.Mismatch:
		return line + "; next: ask for what the machine resolves"
	case core.OK, core.Refused:
	}
	if strings.HasPrefix(line, "conflict:") {
		return line + "; next: lease get <recipe> name=<another name>"
	}
	if strings.HasPrefix(line, "gone:") {
		return line + "; next: lease ls"
	}
	return line
}

func (d *Daemon) failedStep(id core.LeaseID) string {
	if l := d.exe.State().Leases[id]; l != nil {
		if f, ok := l.State.(core.Failed); ok {
			return f.Step
		}
	}
	return ""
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
		return d.tail(l.Key, f.Step)
	}
	return nil
}

func firstNumber(s string) string {
	for _, f := range strings.Fields(s) {
		if _, err := strconv.Atoi(strings.Trim(f, ",;:()")); err == nil {
			return strings.Trim(f, ",;:()")
		}
	}
	return "<port>"
}

// exportsOf is the lease's exports, LEASE first, for an exec's command.
func (d *Daemon) exportsOf(l *core.Lease) ([]core.EnvVar, error) {
	return core.Exports(d.exe.State(), l)
}

// ---------- lease-client/1 ----------

// clientMethods is what hello lists.
var clientMethods = []string{"hello", "port", "spawn", "need", "release"}

func (d *Daemon) api(c *wire.Conn, pid int, r *wire.Request) {
	m, _, ok := d.p.MemberOf(pid)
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
			refuse(c, r, wire.ExitRefused, "refused: "+err.Error())
			return
		}
		method = core.ClientSpawn{Proc: p}
	case "need":
		d.need(c, r, m, ok)
		return
	default:
		refuse(c, r, wire.ExitRefused, "contract: lease-client/1 has no method "+r.Method)
		return
	}
	id, _ := d.newReq(c, r)
	if _, isPort := method.(core.ClientPort); isPort {
		d.probeBusy(8)
	}
	d.deliver(core.Client{Req: id, Now: now(), Peer: m, PeerOK: ok, Method: method})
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
		refuse(c, r, wire.ExitRefused, "refused: not a member")
		return
	}
	l := d.exe.State().Leases[lm.ID]
	if l == nil {
		refuse(c, r, wire.ExitRefused, "gone: "+string(lm.ID))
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
	c.Write(wire.Reply{ID: r.ID, Code: wire.ExitOK, Lease: string(l.ID), Body: b})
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
		refuse(c, r, wire.ExitRefused, "refused: need takes {name, kind or recipe, params}")
		return
	}
	n := core.Need{Name: b.Name}
	if b.Kind != "" {
		if !slices.Contains(kinds, b.Kind) {
			refuse(c, r, wire.ExitRefused, "refused: no kind "+b.Kind)
			return
		}
		var params map[string]any
		if len(b.Params) > 0 {
			if err := json.Unmarshal(b.Params, &params); err != nil {
				refuse(c, r, wire.ExitRefused, "refused: params: "+err.Error())
				return
			}
		}
		canon, _ := json.Marshal(params) // map keys sorted: the same params give the same bytes
		n.Of = core.NeedKind{Kind: b.Kind, Params: canon}
	} else {
		params := map[string]string{}
		if len(b.Params) > 0 {
			if err := json.Unmarshal(b.Params, &params); err != nil {
				refuse(c, r, wire.ExitRefused, "refused: a recipe need's params are strings")
				return
			}
		}
		n.Of = core.NeedRecipe{Recipe: b.Recipe, Params: params}
	}
	id, p := d.newReq(c, r)
	d.arm(id, p, r.Max)
	d.deliver(core.Client{Req: id, Now: now(), Peer: m, PeerOK: ok, Method: core.ClientNeed{Need: n}})
}

// portOf resolves a probe's port: a number, or a port of the lease by name.
func (d *Daemon) portOf(id core.LeaseID, name string) (int, bool) {
	if n, err := strconv.Atoi(name); err == nil {
		return n, true
	}
	ch := make(chan int, 1)
	d.post(func() {
		l := d.exe.State().Leases[id]
		if l == nil {
			ch <- 0
			return
		}
		for i, st := range l.Plan.Steps {
			if p, ok := st.(core.Port); ok && p.Name == name {
				if c, ok := l.Runs[i].(core.PortClaimed); ok {
					ch <- int(c.Port)
					return
				}
			}
		}
		if a, ok := l.Added[name]; ok {
			if c, ok := a.Run.(core.PortClaimed); ok {
				ch <- int(c.Port)
				return
			}
		}
		ch <- 0
	})
	n := <-ch
	return n, n > 0
}
