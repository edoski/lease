package dst

import (
	"github.com/edoski/lease/core"
)

// VerbFsyncs is how many fsyncs one verb cost, from its request until the
// run is quiet again.
type VerbFsyncs struct {
	Verb    string
	Fsyncs  int
	Refusal *core.Refusal // its first reply's; nil when it succeeded or had none
}

const verbsRecipe = raceRecipe + `
[recipe.ctr]
ports = ["api"]
needs = { s3 = { use = "container", image = "x" } }
export = { S3 = "${need.s3.addr.api}" }
`

// FsyncsPerVerb runs each verb once, in order, over the real executor and
// counts the journal's fsyncs it caused.
func FsyncsPerVerb(seed uint64) ([]VerbFsyncs, error) {
	s := New(seed, Config{})
	s.src = verbsRecipe
	if !s.load(verbsRecipe) {
		return nil, s.err
	}
	o, h := s.addOwner("o"), s.addOwner("h")
	var out []VerbFsyncs
	var id, ctr core.LeaseID
	count := func(verb string, act func(reply func(core.Reply))) {
		before := s.disk.syncs
		var rf *core.Refusal
		replied := false
		act(func(r core.Reply) {
			if !replied {
				replied, rf = true, r.Refusal
			}
			switch verb {
			case "get, new lease":
				id = r.Lease
			case "get, new lease with a container":
				ctr = r.Lease
			}
		})
		s.drain()
		out = append(out, VerbFsyncs{Verb: verb, Fsyncs: s.disk.syncs - before, Refusal: rf})
	}
	get := func(name string) func(func(core.Reply)) {
		return func(reply func(core.Reply)) { s.get(o, o, "", name, reply) }
	}
	count("get, new lease", get("app"))
	count("get, ready", get("app"))
	count("get, new lease with a container", get("ctr"))
	count("get <id> by another owner, ready", func(reply func(core.Reply)) { s.use(ctr, h, "", reply) })
	count("exec, whole call", func(reply func(core.Reply)) { s.scriptedCall(o, id, true, reply) })
	count("run <id>, whole call", func(reply func(core.Reply)) { s.scriptedCall(o, id, false, reply) })
	count("stop (shed)", func(reply func(core.Reply)) {
		s.request("stop", 100*sec, func(r core.ReqID) core.Input { return core.Stop{Req: r, Caller: o, ID: id} }, reply)
	})
	count("get, resume from shed", get("app"))
	count("rm", func(reply func(core.Reply)) {
		s.request("rm", 100*sec, func(r core.ReqID) core.Input { return core.Rm{Req: r, Caller: o, ID: id} }, reply)
	})
	count("owner settles: shed, then delete on the confirm", func(func(core.Reply)) {
		s.owners[o].active = false
		s.owners[h].active = false
		for range 4 {
			s.deliver(core.Hint{})
			s.drain()
		}
	})
	if s.err == nil && len(s.st.Leases) > 0 {
		s.violate("verbs", "%d leases left after their owner settled", len(s.st.Leases))
	}
	return out, s.err
}

// scriptedCall is one `lease exec <id>` or `lease run <id>`: the CLI opens
// its call, the command runs, the CLI exits.
func (s *Sim) scriptedCall(owner core.OwnerURI, id core.LeaseID, exec bool, reply func(core.Reply)) {
	p := s.w.spawn(&wproc{tmpdir: "/tmp/agent/"})
	c := &cli{proc: p, owner: owner}
	c.id = core.CallIDOf(core.ProcHandle{Pid: p.pid, StartUs: p.start})
	p.call = c.id
	s.calls[c.id] = c
	call := core.Call{ID: c.id, CLI: s.w.handle(p), Owner: owner}
	if exec {
		call.Exec = id
	}
	s.requestFrom(p, "open", 100*sec, func(r core.ReqID) core.Input { return core.Open{Req: r, Now: s.now, Call: call} }, func(rep core.Reply) {
		reply(rep)
		body := func(core.Reply) {
			if !exec {
				c.cmd = s.w.spawn(&wproc{tmpdir: string(core.CallTmpDir(root, c.id)), call: c.id})
			}
			s.at(500*ms, false, func() { s.cliExit(c) })
		}
		if exec {
			body(rep)
			return
		}
		s.use(id, owner, c.id, body)
	})
}
