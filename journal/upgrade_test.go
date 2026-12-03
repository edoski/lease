package journal

import (
	"bytes"
	"testing"

	"github.com/edoski/lease/core"
)

// A pg lease journaled before steps carried their kind and grace (v1)
// reads back as pg lowers it today: its postmaster stops with INT and 60 s
// of grace, and its SysV ids are recorded at ready. A recipe's own proc of
// the same name is left as it was, and so is every v2 record: v2 was
// written by a release whose steps carry both.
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
	v1 := func(l core.Lease) core.Proc {
		_, plan, _ := bytes.Cut(EncodeLease(&l), []byte("\n")) // v1's plan.json had no header
		got, err := DecodeLease(plan)
		if err != nil {
			t.Fatal(err)
		}
		return got.Plan.Steps[2].(core.Proc)
	}
	if p := v1(old("pg")); p.StopGrace != 60 || p.Kind != "pg" {
		t.Errorf("a v1 pg postmaster read back with StopGrace %d, Kind %q; want 60, pg", p.StopGrace, p.Kind)
	}
	if p := v1(old("other")); p.StopGrace != 0 || p.Kind != "" {
		t.Errorf("a v1 non-pg proc read back with StopGrace %d, Kind %q; want it untouched", p.StopGrace, p.Kind)
	}
	l := old("pg")
	got, err := DecodeLease(EncodeLease(&l))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Plan.Steps[2].(core.Proc); p.StopGrace != 0 || p.Kind != "" {
		t.Errorf("a v2 proc read back with StopGrace %d, Kind %q; want it as written", p.StopGrace, p.Kind)
	}
}
