package dst

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
)

// ---------- owner sources ----------

type owner struct {
	uri    core.OwnerURI
	active bool
	cache  *core.Answer
}

func (s *Sim) addOwner(name string) core.OwnerURI {
	u, err := core.ParseOwner("t3:thread/" + name)
	if err != nil {
		panic(err)
	}
	s.owners[u] = &owner{uri: u, active: true}
	return u
}

func (s *Sim) ownerList() []core.OwnerURI {
	var out []core.OwnerURI
	for u := range s.owners {
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b core.OwnerURI) int { return strings.Compare(a.String(), b.String()) })
	return out
}

// ask is the owner source: it reads each owner's durable phase, with the
// faults a real source shows: unknown answers, a dead source, a misread that
// corrects itself, and stale cached answers when not asked fresh.
func (s *Sim) ask(a core.AskOwners) {
	s.o.asked(a)
	s.at(s.dur(1, 20), true, func() {
		got := map[core.OwnerURI]core.Answer{}
		truth := map[core.OwnerURI]bool{}
		for _, u := range a.Owners {
			ow := s.owners[u]
			if ow == nil {
				continue
			}
			truth[u] = ow.active
			if s.sourceDead {
				continue
			}
			ans := core.Answer{Phase: phase(ow.active), Known: true, Fresh: a.Fresh, Why: "thread"}
			switch {
			case s.cfg.Faults && s.rng.IntN(20) == 0:
				ans = core.Answer{Why: "schema not pinned"}
			case !a.Outside && s.now < s.misreadUntil:
				ans.Phase = core.Ended // a misread of the durable record
			case s.cfg.Faults && !a.Fresh && ow.cache != nil && s.rng.IntN(3) == 0:
				ans = *ow.cache
				ans.Fresh = false
			default:
				c := ans
				ow.cache = &c
			}
			got[u] = ans
		}
		s.o.answered(a, truth, got)
		s.deliver(core.Answers{Batch: a.Batch, Got: got})
	})
}

func phase(active bool) core.Phase {
	if active {
		return core.Active
	}
	return core.Ended
}

// ---------- requests ----------

type req struct {
	id      core.ReqID
	onReply func(core.Reply)
	retry   func()
	kind    string
	cli     *wproc // the CLI process waiting, if not the agent's own
}

// request sends one CLI request, waits for its reply up to max, and retries
// once the daemon is back if it crashed meanwhile.
func (s *Sim) request(kind string, max core.Instant, build func(core.ReqID) core.Input, onReply func(core.Reply)) {
	s.requestFrom(nil, kind, max, build, onReply)
}

func (s *Sim) requestFrom(cliProc *wproc, kind string, max core.Instant, build func(core.ReqID) core.Input, onReply func(core.Reply)) {
	if cliProc != nil && !cliProc.alive {
		return // a dead CLI sends nothing
	}
	s.nextReq++
	id := s.nextReq
	r := &req{id: id, onReply: onReply, kind: kind, cli: cliProc}
	r.retry = func() { s.requestFrom(cliProc, kind, max, build, onReply) }
	s.reqs[id] = r
	if s.st == nil {
		return
	}
	in := build(id)
	if _, open := in.(core.Open); open {
		s.deliver(s.reading()) // the daemon reads the machine's memory before each open
	}
	s.deliver(in)
	if _, pending := s.reqs[id]; !pending {
		return
	}
	s.at(max, false, func() {
		if r, pending := s.reqs[id]; !pending || s.st == nil || r.cli != nil && !r.cli.alive {
			return // answered, retried, or nobody waits any more
		}
		s.deliver(core.Expired{Req: id, Now: s.now})
		if _, pending := s.reqs[id]; pending {
			s.violate("I12", "request %d (%s) got no reply at its --max", id, kind)
		}
	})
}

func (s *Sim) replied(rep core.Reply) {
	r := s.reqs[rep.Req]
	if r == nil {
		return
	}
	delete(s.reqs, rep.Req)
	s.o.reply(rep, r)
	if r.onReply != nil {
		s.at(0, false, func() { r.onReply(rep) })
	}
}

// ---------- recipes ----------

func (s *Sim) key() core.Key { return core.NewKey(s.rng.IntN, nil) }

func (s *Sim) freeze(name string, params map[string]string, args []string) (core.FrozenPlan, string, error) {
	in := core.FreezeInput{
		Name: name, Params: params, Args: args, PATH: "/usr/bin:/bin", Resolve: map[string]core.AbsPath{},
		Checkout: "/src/app", Home: "/Users/edo", Layout: core.Layout{Root: root, SocketLimit: 100},
	}
	for _, p := range s.file.Programs(name) {
		if p != "missing-tool" {
			in.Resolve[p] = core.AbsPath("/usr/bin/" + p)
		}
	}
	return s.file.Freeze(in)
}

// genRecipes writes a lease.toml for this seed. Step names carry their
// behaviour: hang* never readies, bad* exits 1.
func (s *Sim) genRecipes() string {
	var b strings.Builder
	b.WriteString("lease = 1\n")
	n := 2 + s.rng.IntN(3)
	for i := range n {
		name := fmt.Sprintf("r%d", i)
		fmt.Fprintf(&b, "\n[recipe.%s]\nsummary = \"generated\"\nargs = \"pass\"\n", name)
		dirs := []string{"home"}
		if s.cfg.Faults && s.rng.IntN(25) == 0 {
			dirs = append(dirs, "../escape")
		}
		fmt.Fprintf(&b, "dirs = [%s]\n", quoteAll(dirs))
		if s.rng.IntN(12) == 0 {
			b.WriteString("ports = { p1 = { fixed = 5173 } }\n")
		} else {
			b.WriteString("ports = [\"p1\", \"p2\"]\n")
		}
		tail := 10 + s.rng.IntN(50)
		if s.cfg.Faults && s.rng.IntN(25) == 0 {
			tail = 80
		}
		fmt.Fprintf(&b, "socket_tail = %d\n", tail)
		if s.cfg.Faults && s.rng.IntN(8) == 0 {
			b.WriteString("env = { X = \"1\", TMPDIR = \"/tmp/runtime\" }\n")
		} else {
			b.WriteString("env = { X = \"1\" }\n")
		}
		var needs []string
		if i > 0 && s.rng.IntN(3) == 0 {
			needs = append(needs, "db = { recipe = \"r0\" }")
		}
		if s.rng.IntN(4) == 0 {
			needs = append(needs, "pg = { use = \"pg\", major = \"17\" }")
		}
		if s.rng.IntN(6) == 0 {
			needs = append(needs, "s3 = { use = \"container\", image = \"x\" }")
		}
		if len(needs) > 0 {
			fmt.Fprintf(&b, "needs = { %s }\n", strings.Join(needs, ", "))
		}
		exports := []string{"WEB = \"http://127.0.0.1:${port.p1}\""}
		launcher := s.rng.IntN(3) == 0
		if launcher {
			exports = append(exports, "UP = \"${out.url}\"")
		}
		fmt.Fprintf(&b, "export = { %s }\n", strings.Join(exports, ", "))
		if s.rng.IntN(3) == 0 {
			job := "migrate"
			if s.cfg.Faults && s.rng.IntN(10) == 0 {
				job = "bad-migrate"
			}
			fmt.Fprintf(&b, "\n[[recipe.%s.step]]\njob = %q\nrun = [\"migrate\"]\ninputs = [\"db/**\"]\n", name, job)
		}
		if launcher {
			conv := s.rng.IntN(2) == 0
			fmt.Fprintf(&b, "\n[[recipe.%s.step]]\njob = \"up\"\nrun = [\"launch\", \"--port\", \"${port.p2}\", \"${args}\"]\nleaves = true\nconverges = %v\noutput = \"json\"\nstop = [\"launch\", \"stop\"]\n", name, conv)
		}
		web := "web"
		within := 0
		switch {
		case s.cfg.Faults && s.rng.IntN(15) == 0:
			within = []int{0, 30, 5000}[s.rng.IntN(3)]
			web = fmt.Sprintf("hang%d", within)
		case s.rng.IntN(3) == 0:
			within = 30
		}
		tool := "server"
		if s.cfg.Faults && s.rng.IntN(30) == 0 {
			tool = "missing-tool"
		}
		fmt.Fprintf(&b, "\n[[recipe.%s.step]]\nproc = %q\nrun = [%q, \"--port\", \"${port.p1}\"]\nready = \"tcp:p1\"\nstop = [\"server\", \"drain\"]\n", name, web, tool)
		if within > 0 {
			fmt.Fprintf(&b, "ready_within = %d\n", within)
		}
		if s.rng.IntN(2) == 0 {
			fmt.Fprintf(&b, "\n[[recipe.%s.step]]\nproc = \"worker\"\nrun = [\"worker\"]\n", name)
		}
	}
	return b.String()
}

func quoteAll(ss []string) string {
	var q []string
	for _, x := range ss {
		q = append(q, fmt.Sprintf("%q", x))
	}
	return strings.Join(q, ", ")
}

// declaredWithin is the bound a recipe declares for a step (I16): a
// generated hang<N> step declares ready_within N, 0 meaning the default.
func declaredWithin(step string) core.Seconds {
	n, ok := strings.CutPrefix(step, "hang")
	if !ok || n == "0" {
		return core.DefaultReadyWithin
	}
	w := 0
	for _, c := range n {
		w = w*10 + int(c-'0')
	}
	return min(core.Seconds(w), core.MaxReadyWithin)
}

// ---------- agents ----------

// cli is one `lease run` or `lease exec` CLI process.
type cli struct {
	id    core.CallID
	proc  *wproc
	owner core.OwnerURI
	cmd   *wproc
	ask   core.Ask
	in    bool // its open was answered: its command may run
}

func (s *Sim) recipeNames() []string { return slices.Sorted(maps.Keys(s.file.Recipes)) }

func (s *Sim) pickOwner(active bool) (core.OwnerURI, bool) {
	var cands []core.OwnerURI
	for _, u := range s.ownerList() {
		if s.owners[u].active == active {
			cands = append(cands, u)
		}
	}
	if len(cands) == 0 {
		return core.OwnerURI{}, false
	}
	return cands[s.rng.IntN(len(cands))], true
}

func (s *Sim) pickLease() *core.Lease {
	if s.st == nil || len(s.st.Leases) == 0 {
		return nil
	}
	ls := sortedLeases(s.st)
	return ls[s.rng.IntN(len(ls))]
}

func (s *Sim) inputs() map[string]core.Hash {
	return map[string]core.Hash{"migrate": core.Hash(fmt.Sprint(s.w.inputs["migrate"])), "bad-migrate": core.Hash(fmt.Sprint(s.w.inputs["bad-migrate"]))}
}

func (s *Sim) cliOf(call core.CallID) *wproc {
	if c := s.calls[call]; c != nil {
		return c.proc
	}
	return nil
}

// get is `lease get <recipe>` by an owner, or inside a call.
func (s *Sim) get(owner, caller core.OwnerURI, call core.CallID, name string, then func(core.Reply)) {
	var args []string
	if s.file.Recipes[name].Args && s.rng.IntN(4) == 0 {
		args = []string{"--pg"}
	}
	plan, ident, err := s.freeze(name, nil, args)
	if err != nil {
		if then != nil {
			then(core.Reply{Refusal: core.Refuse(core.ClassRefused, "%v", err)})
		}
		return
	}
	key := s.key()
	inputs := s.inputs()
	s.requestFrom(s.cliOf(call), "get", 100*sec, func(id core.ReqID) core.Input {
		return core.Get{Req: id, Now: s.now, Owner: owner, Caller: caller, Call: call, Name: name, Ident: ident, Plan: plan, Asked: map[string]string{}, Key: key, Inputs: inputs}
	}, then)
}

func (s *Sim) use(id core.LeaseID, caller core.OwnerURI, call core.CallID, then func(core.Reply)) {
	inputs := s.inputs()
	s.requestFrom(s.cliOf(call), "use", 100*sec, func(rid core.ReqID) core.Input {
		return core.Use{Req: rid, Now: s.now, Caller: caller, Call: call, ID: id, Inputs: inputs}
	}, then)
}

// run is `lease run [--quiet] <recipe|id> -- cmd`: a call whose CLI
// lives in the agent's tree, its command marked by the call's TMPDIR.
func (s *Sim) runCall(owner core.OwnerURI, parent *cli) {
	tmp := "/tmp/agent/"
	if parent != nil {
		tmp = string(core.CallTmpDir(root, parent.id))
	}
	p := s.w.spawn(&wproc{tmpdir: tmp})
	c := &cli{proc: p, owner: owner, ask: s.pickAsk()}
	c.id = core.CallIDOf(core.ProcHandle{Pid: p.pid, StartUs: p.start})
	p.call = c.id
	s.calls[c.id] = c
	call := core.Call{ID: c.id, CLI: s.w.handle(p), Owner: owner}
	if parent != nil {
		call.Admitted = parent.id
	}
	if s.rng.IntN(4) > 0 {
		call.CPU = core.Milli(100 + s.rng.IntN(7000)) // work.json knows it: a quiet hold admits beside its reserve by it (I18)
	}
	if s.rng.IntN(2) == 0 {
		call.Mem = core.Bytes(256<<20 + s.rng.Int64N(8<<30-256<<20)) // memory.json knows its peak: it waits until that fits (I21)
	}
	if _, light := c.ask.(core.Light); light {
		switch s.rng.IntN(5) {
		case 0:
			call.Slot = &core.Slot{Name: "unit", Size: 1} // a named slot (I23), at times inside its holder's tree
		case 1:
			call.Slot = &core.Slot{Name: "pair", Size: 2}
		}
	}
	life := s.dur(10, 8000)
	switch _, quiet := c.ask.(core.QuietWaiting); {
	case quiet && s.rng.IntN(4) == 0:
		life = s.dur(20_000, 2_400_000) // past LightWaitMax, and at times past QuietHoldMax
	case !quiet && s.rng.IntN(8) == 0:
		// a long plain run: it outlives a quiet head's wait, at times its
		// drain too, while new runs from outside it, mostly plain, keep
		// arriving (I20), long after the agents' own actions end. They
		// come on the run's clock from its open, whatever became of it.
		life = s.dur(60_000, 5_400_000)
		for range 1 + s.rng.IntN(3) {
			s.at(core.Instant(s.rng.Int64N(int64(life))), false, func() {
				if o := s.owners[owner]; s.st != nil && (o == nil || o.active) {
					s.runCall(owner, nil)
				}
			})
		}
	}
	if s.cfg.Faults && s.rng.IntN(5) == 0 {
		s.at(s.dur(1, 3000), false, func() { s.cliExit(c) }) // killed mid-call
	}
	maxWait := 100 * sec
	if _, light := c.ask.(core.Light); !light {
		maxWait = 3600 * sec
	}
	s.requestFrom(p, "open", maxWait, func(id core.ReqID) core.Input {
		return core.Open{Req: id, Now: s.now, Call: call, Ask: c.ask, Ports: []string{"E2E"}}
	}, func(rep core.Reply) {
		if rep.Refusal != nil || !p.alive {
			if _, quiet := c.ask.(core.QuietWaiting); quiet && rep.Refusal != nil && rep.Refusal.Cause == core.NoOwnerQuiet().Cause {
				s.Stats.NoOwnerQuiet++
			}
			s.cliExit(c)
			return
		}
		c.in = true
		if call.Slot != nil && s.st != nil {
			if sc := s.st.Calls[c.id]; sc != nil && (sc.Slot == nil || sc.Slot.Held == 0) {
				s.violate("I23", "call %s let in without the slot %s it waits for", c.id, call.Slot.Name)
				return
			}
			s.Stats.SlotRuns++
		}
		body := func(core.Reply) {
			if !p.alive {
				return
			}
			c.cmd = s.w.spawn(&wproc{tmpdir: string(core.CallTmpDir(root, c.id)), call: c.id})
			if _, light := c.ask.(core.Light); !light && s.rng.IntN(2) == 0 || light && s.rng.IntN(4) == 0 {
				s.at(s.dur(1, 100), false, func() {
					if p.alive {
						s.runCall(owner, c) // work inside the call's tree
					}
				})
			}
			s.at(life, false, func() { s.cliExit(c) })
		}
		names := s.recipeNames()
		if l := s.pickLease(); l != nil && s.rng.IntN(3) == 0 {
			s.use(l.ID, owner, c.id, body)
			return
		}
		s.get(core.CallOwner(c.id), core.CallOwner(c.id), c.id, names[s.rng.IntN(len(names))], body) // a run's own lease, as the daemon asks it
	})
}

// pickAsk is a run's class: mostly light, sometimes quiet, a third of
// those urgent, about half --alone.
func (s *Sim) pickAsk() core.Ask {
	switch s.rng.IntN(18) {
	case 0:
		return core.QuietWaiting{}
	case 1:
		return core.QuietWaiting{Alone: true}
	case 2:
		return core.QuietWaiting{Urgent: "prod down", Alone: s.rng.IntN(2) == 0}
	}
	return core.Light{}
}

// exec is `lease exec <lease> -- cmd`.
func (s *Sim) exec1(owner core.OwnerURI, id core.LeaseID) {
	p := s.w.spawn(&wproc{tmpdir: "/tmp/agent/"})
	c := &cli{proc: p, owner: owner}
	c.id = core.CallIDOf(core.ProcHandle{Pid: p.pid, StartUs: p.start})
	p.call = c.id
	s.calls[c.id] = c
	call := core.Call{ID: c.id, CLI: s.w.handle(p), Owner: owner, Exec: id}
	s.requestFrom(p, "exec", 100*sec, func(rid core.ReqID) core.Input {
		return core.Open{Req: rid, Now: s.now, Call: call}
	}, func(rep core.Reply) {
		if rep.Refusal != nil {
			s.cliExit(c)
			return
		}
		s.at(s.dur(10, 4000), false, func() { s.cliExit(c) })
	})
}

// cliExit: the CLI process exits, however it dies; the daemon's watch ends
// the call.
func (s *Sim) cliExit(c *cli) {
	if !c.proc.alive {
		return
	}
	s.w.exit(c.proc)
	s.at(s.dur(0, 3), true, func() { s.deliver(core.End{Call: c.id, Now: s.now}) })
}

// ---------- the schedule ----------

// tick is one agent or fault action, then the next tick.
func (s *Sim) tick(left int) {
	if left <= 0 || s.err != nil {
		return
	}
	s.act()
	s.at(s.dur(20, 1500), false, func() { s.tick(left - 1) })
}

func (s *Sim) act() {
	if s.st == nil {
		// the daemon is down; the world runs on and leased processes die
		if s.cfg.Faults && s.rng.IntN(2) == 0 {
			s.killLeased()
		}
		return
	}
	r := s.rng.IntN(100)
	switch {
	case r < 24:
		if o, ok := s.pickOwner(true); ok {
			names := s.recipeNames()
			owner := o
			if f, ok := s.pickOwner(s.rng.IntN(4) != 0); ok && s.rng.IntN(5) == 0 {
				owner = f // --for: the lease is f's, asked by o
			}
			s.get(owner, o, "", names[s.rng.IntN(len(names))], nil)
		}
	case r < 31:
		if l := s.pickLease(); l != nil {
			if o, ok := s.pickOwner(true); ok {
				s.use(l.ID, o, "", nil)
			}
		}
	case r < 35:
		if l := s.pickLease(); l != nil {
			s.request("stop", 100*sec, func(id core.ReqID) core.Input { return core.Stop{Req: id, Caller: l.Owner, ID: l.ID} }, nil)
		}
	case r < 38:
		if l := s.pickLease(); l != nil {
			s.request("rm", 100*sec, func(id core.ReqID) core.Input { return core.Rm{Req: id, Caller: l.Owner, ID: l.ID} }, nil)
		}
	case r < 52:
		if s.rng.IntN(8) == 0 {
			s.runCall(core.OwnerURI{}, nil) // a hook outside every thread: no owner (I22)
		} else if o, ok := s.pickOwner(true); ok {
			s.runCall(o, nil)
		}
	case r < 56:
		if l := s.pickLease(); l != nil {
			if o, ok := s.pickOwner(true); ok {
				s.exec1(o, l.ID)
			}
		}
	case r < 62:
		s.client()
	case r < 66:
		s.deliver(core.Hint{})
	case r < 71:
		if o, ok := s.pickOwner(true); ok {
			s.owners[o].active = false // the thread is settled
		}
	case r < 73:
		if o, ok := s.pickOwner(false); ok {
			s.owners[o].active = true // reopened
		}
	default:
		if s.cfg.Faults {
			s.fault()
		}
	}
}

func (s *Sim) client() {
	l := s.pickLease()
	if l == nil {
		return
	}
	ms := s.w.members(l.ID, "")
	peer, ok := core.Mark(nil), false
	if len(ms) > 0 {
		peer, ok = s.w.memberOf(ms[s.rng.IntN(len(ms))])
	}
	if s.cfg.Faults && s.rng.IntN(6) == 0 {
		peer, ok = core.CallMark{ID: "1@1"}, true // a non-member, or a run command
	}
	if !ok {
		return
	}
	name := fmt.Sprintf("svc%d", s.rng.IntN(3))
	var m core.ClientMethod
	switch s.rng.IntN(3) {
	case 0:
		exe := core.AbsPath("/usr/bin/svc")
		if s.cfg.Faults && s.rng.IntN(5) == 0 {
			exe = "svc"
		}
		m = core.ClientSpawn{Proc: core.Proc{Name: name, Exe: exe, Argv: []core.Word{core.Text(string(exe))}, StopSignal: "TERM"}}
	case 1:
		m = core.ClientPort{Name: "cp" + name}
	default:
		m = core.ClientRelease{Name: name}
	}
	s.request("client", 100*sec, func(id core.ReqID) core.Input {
		return core.Client{Req: id, Now: s.now, Peer: peer, PeerOK: ok, Method: m}
	}, nil)
}

func (s *Sim) fault() {
	switch s.rng.IntN(13) {
	case 0: // a member dies
		if l := s.pickLease(); l != nil {
			if ms := s.w.members(l.ID, ""); len(ms) > 0 {
				p := ms[s.rng.IntN(len(ms))]
				s.w.exit(p)
				s.watchExit(p)
			}
		}
	case 1: // a foreign listener takes a leased port that nothing serves
		for _, p := range sortedPorts(s.st) {
			if _, served := s.w.listen[p]; !served && isLeaseClaim(s.st.Ports[p]) && s.rng.IntN(3) == 0 {
				f := s.w.spawn(&wproc{foreign: true, tmpdir: "/tmp/other/"})
				s.w.bind(f, p)
				s.at(s.dur(100, 20000), false, func() { s.w.exit(f) })
				break
			}
		}
	case 2: // pid churn: foreign processes take freed pids
		for range 1 + s.rng.IntN(4) {
			f := s.w.spawn(&wproc{foreign: true, tmpdir: "/tmp/other/"})
			s.at(s.dur(10, 60000), false, func() { s.w.exit(f) })
		}
	case 3: // a data folder replaced by a link to a foreign folder
		for _, path := range slices.Sorted(maps.Keys(s.w.folders)) {
			if strings.HasSuffix(path, "/home") && s.rng.IntN(3) == 0 {
				s.w.inode++
				s.w.folders[path] = &wfolder{dev: 9, ino: s.w.inode, foreign: true}
				break
			}
		}
	case 4: // a look-alike object, unlabelled, under a lease object's name
		for _, ref := range slices.Sorted(maps.Keys(s.w.objects)) {
			if !s.w.objects[ref].foreign {
				s.w.objects[ref] = &wobj{foreign: true, running: true}
				break
			}
		}
	case 5, 6: // an input changes
		s.w.inputs["migrate"]++
	case 7: // a toolchain goes, or comes back
		s.w.toolGone["/usr/bin/server"] = !s.w.toolGone["/usr/bin/server"]
	case 8:
		if s.cfg.Crashes {
			switch s.rng.IntN(4) {
			case 0:
				s.crashMachine()
			case 1:
				s.killLeased() // a process and the daemon die together
				s.crash()
			default:
				s.crash()
			}
		}
	case 9: // an owner source misreads for a moment
		s.misreadUntil = s.now + s.dur(1, 60)
	case 10: // the source dies, or comes back
		s.sourceDead = !s.sourceDead
	case 11: // a kill fails: once or twice, or every kill for a while
		if s.rng.IntN(2) == 0 {
			s.w.killFails = 1 + s.rng.IntN(2)
		} else {
			s.w.killFailsUntil = s.now + s.dur(5000, 120000)
		}
	case 12: // the container engine refuses: once or twice, or for a while
		if s.rng.IntN(2) == 0 {
			s.w.engineFails = 1 + s.rng.IntN(2)
		} else {
			s.w.engineFailsUntil = s.now + s.dur(5000, 120000)
		}
	}
}

// killLeased kills one process some lease made, behind the daemon's back.
func (s *Sim) killLeased() {
	var ps []*wproc
	for _, pid := range sortedPids(s.w.procs) {
		if p := s.w.procs[pid]; p.lease != "" && !p.foreign {
			ps = append(ps, p)
		}
	}
	if len(ps) > 0 {
		p := ps[s.rng.IntN(len(ps))]
		s.w.exit(p)
		s.watchExit(p)
	}
}

func isLeaseClaim(c core.Claim) bool { _, ok := c.(core.ClaimedByLease); return ok }

func sortedPorts(st *core.State) []uint16 {
	var out []uint16
	for p := range st.Ports {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}
