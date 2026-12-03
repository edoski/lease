package journal

import (
	"testing"

	"github.com/edoski/lease/core"
)

// A pg lease journaled before steps carried their kind and grace (before
// this branch) reads back as pg lowers it today: its postmaster stops with
// INT and 60 s of grace, and its SysV ids are recorded at ready. A recipe's
// own proc of the same name is left as it was.
func TestAPlanFromBeforeStopGraceReadsAsPGLowersItToday(t *testing.T) {
	old := func(template string) core.Lease {
		return core.Lease{
			ID: "db-k0001", Name: "db", Key: "k0001", State: core.Shed{},
			Plan: core.FrozenPlan{Root: "/l", Steps: []core.Step{
				core.Dir{Name: "data", Class: core.Data},
				core.Template{Name: "template", Kind: template, Into: core.MustWord("${dir.data}")},
				core.Proc{Name: "postgres", Exe: "/opt/pg/bin/postgres", StopSignal: core.SigINT},
			}},
			Runs: []core.StepRun{core.NotYet{}, core.NotYet{}, core.NotYet{}},
		}
	}
	l := old("pg")
	got, err := DecodeLease(EncodeLease(&l))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Plan.Steps[2].(core.Proc); p.StopGrace != 60 || p.Kind != "pg" {
		t.Errorf("pg postmaster read back with StopGrace %d, Kind %q; want 60, pg", p.StopGrace, p.Kind)
	}
	l = old("other")
	got, _ = DecodeLease(EncodeLease(&l))
	if p := got.Plan.Steps[2].(core.Proc); p.StopGrace != 0 || p.Kind != "" {
		t.Errorf("a non-pg proc read back with StopGrace %d, Kind %q; want it untouched", p.StopGrace, p.Kind)
	}
}
