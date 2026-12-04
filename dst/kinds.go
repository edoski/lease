package dst

import (
	"context"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// The fake kinds: the plans a need of a compiled-in kind lowers to, through
// the interface the daemon dispatches on (kind.Kind). Their steps run in
// the fake world (exec.go).

// fakePG is the pg kind's plan: folders, a port, a template clone and a
// postmaster stopped by INT with its own grace. Under faults one lowering
// in ten resolves another major, as a kind that substitutes would: I9
// must refuse it.
type fakePG struct{ s *Sim }

func (fakePG) Name() string { return "pg" }

func (k fakePG) Lower(_ context.Context, params map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	major := "17"
	if k.s.cfg.Faults && k.s.rng.IntN(10) == 0 {
		major = "18"
	}
	plan := core.FrozenPlan{Root: m.Root, PATH: m.PATH, Resolved: map[string]string{"major": major}, Steps: []core.Step{
		core.Dir{Name: "scratch"}, core.Dir{Name: "data", Class: core.Data}, core.Port{Name: "pg"},
		core.Template{Name: "template", Key: "k17", Family: "pg17", Into: core.MustWord("${dir.data}"), Kind: "pg",
			Vars: []core.EnvVar{{Key: "port", Value: core.MustWord("${port.pg}")}}, ReadyWithin: core.DefaultReadyWithin},
		core.Proc{Name: "postgres", Exe: "/opt/pg/17/bin/postgres", Argv: []core.Word{core.Text("/opt/pg/17/bin/postgres"), core.Text("--port"), core.MustWord("${port.pg}")},
			Ready: core.ProbeTCP{Port: "pg"}, ReadyWithin: core.DefaultReadyWithin, StopSignal: "INT", StopGrace: 60, Kind: "pg"},
	}}
	plan.Exports = []core.Export{{Key: "url", Value: core.MustWord("postgres://127.0.0.1:${port.pg}/db")}}
	return kind.Lowered{Plan: plan, Ident: "pg major=17", Asked: kind.Asked(params, "major")}, nil
}

// fakeContainer is the container kind's plan: scratch, a port, and one
// object of the fake driver.
type fakeContainer struct{}

func (fakeContainer) Name() string { return "container" }

func (fakeContainer) Lower(_ context.Context, _ map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	plan := core.FrozenPlan{Root: m.Root, PATH: m.PATH, Resolved: map[string]string{}, Steps: []core.Step{
		core.Dir{Name: "scratch"}, core.Port{Name: "api"}, core.Object{Name: "ctr", Driver: "fake"},
	}}
	plan.Exports = []core.Export{{Key: "addr.api", Value: core.MustWord("ctr:${port.api}")}}
	return kind.Lowered{Plan: plan, Ident: "container image=x"}, nil
}
