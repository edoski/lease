package journal_test

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

var update = flag.Bool("update", false, "rewrite testdata/v2.journal from fixtureRecords")

const (
	fixtureV1 = "testdata/v1.journal" // as lease-journal/1's release wrote it; never rewritten
	fixtureV2 = "testdata/v2.journal"
)

// variantsV1 is lease-journal/1's variants: v2 added Checking,
// SheddingAdded, Removing and Lost for v1's sentinels, and parsed words
// into parts, where v1 wrote each as a string.
var variantsV1 = func() map[reflect.Type][]any {
	added := []any{core.Checking{}, core.SheddingAdded{}, core.Removing{}, core.Lost{}}
	out := map[reflect.Type][]any{}
	for t, vs := range variants {
		if t != reflect.TypeFor[core.Seg]() {
			out[t] = slices.DeleteFunc(slices.Clone(vs), func(v any) bool { return slices.Contains(added, v) })
		}
	}
	return out
}()

// recordsOf is one record of every kind, with every variant of vs in every
// field that holds one.
func recordsOf(vs map[reflect.Type][]any) []core.Effect {
	n := roundsOf(vs)
	var recs []core.Effect
	for k := range n {
		recs = append(recs, core.JournalLease{Lease: leaseOf(vs, k)}, core.JournalCall{Call: callOf(vs, k)})
	}
	return append(recs, core.Tombstone{Lease: leaseOf(vs, n).ID, Call: callOf(vs, n).ID})
}

func fixtureRecords() []core.Effect { return recordsOf(variants) }

func encodeLog(t *testing.T, recs []core.Effect) []byte {
	t.Helper()
	var b buf
	if err := journal.NewLog(&b, 0).Append(recs, false); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// testdata/v2.journal is lease-journal/2 as a release wrote it. Every later
// release must read it to the same values and write the same bytes back: a
// renamed field fails to decode, and a field added without omitempty changes
// the bytes. A field added with omitempty keeps both, then fails only the
// values check, since fill sets it: regenerate with -update once the bytes
// check passes on the old fixture.
func TestV2Fixture(t *testing.T) {
	want := fixtureRecords()
	if *update {
		if err := os.WriteFile(fixtureV2, encodeLog(t, want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(fixtureV2)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := journal.Records(data)
	if err != nil {
		t.Fatalf("the fixture does not decode: %v", err)
	}
	t.Run("re-encodes to the same bytes", func(t *testing.T) {
		if got := encodeLog(t, recs); !bytes.Equal(got, data) {
			t.Fatalf("re-encoded, the fixture's %d bytes became %d", len(data), len(got))
		}
	})
	t.Run("decodes to the generator's values", func(t *testing.T) {
		sameRecords(t, recs, want)
		leases, calls, valid, err := journal.Replay(data)
		if err != nil || valid != len(data) || len(leases) != rounds || len(calls) != rounds {
			t.Fatalf("replay: %d leases, %d calls, %d of %d bytes, %v", len(leases), len(calls), valid, len(data), err)
		}
	})
}

// testdata/v1.journal, written by the release before v2 and never
// regenerated, reads through the v1 converter to v2's values, and Open
// rewrites it in v2. The v1 generator's values hold one sentinel: round 4's
// Shedding{Next: 7} over its 7 steps, v1's added procs' stops in flight.
func TestV1FixtureConverts(t *testing.T) {
	data, err := os.ReadFile(fixtureV1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("lease-journal/1\n")) {
		t.Fatalf("the v1 fixture starts %q", data[:16])
	}
	want := recordsOf(variantsV1)
	r4 := want[2*4].(core.JournalLease)
	if r4.Lease.State != (core.Shedding{Next: len(r4.Lease.Plan.Steps), Resume: true}) {
		t.Fatalf("round 4's v1 state is %#v, not the added procs' sentinel", r4.Lease.State)
	}
	r4.Lease.State = core.SheddingAdded{Resume: true}
	want[2*4] = r4

	recs, err := journal.Records(data)
	if err != nil {
		t.Fatalf("the v1 fixture does not decode: %v", err)
	}
	sameRecords(t, recs, want)

	path := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	log, leases, calls, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	after, _ := os.ReadFile(path)
	if !bytes.HasPrefix(after, []byte("lease-journal/2\n")) {
		t.Fatalf("Open left the log starting %q", after[:16])
	}
	again, againCalls, valid, err := journal.Replay(after)
	if err != nil || valid != len(after) || !reflect.DeepEqual(again, leases) || !reflect.DeepEqual(againCalls, calls) {
		t.Fatalf("the rewritten log replays to other records: %d of %d bytes, %v", valid, len(after), err)
	}
	var wantLeases []core.Lease
	for _, e := range want {
		if jl, ok := e.(core.JournalLease); ok {
			wantLeases = append(wantLeases, jl.Lease)
		}
	}
	if !reflect.DeepEqual(leases, wantLeases) {
		t.Fatal("Open's leases are not the converted fixture's")
	}
}

// Each sentinel of v1 reads as its v2 variant, from a v1 journal and from a
// v1 plan.json, which carried no header; every other value is kept.
func TestV1SentinelsConvert(t *testing.T) {
	h := core.ProcHandle{Pid: 7, StartUs: 1}
	c := core.Cause{Kind: core.KindStopFailed, Line: "survived KILL"}
	steps := []core.Step{core.Proc{Name: "a"}, core.Proc{Name: "b"}}
	lease := func(st core.LeaseState, runs ...core.StepRun) core.Lease {
		return core.Lease{ID: "x-aaaaa", Key: "aaaaa", State: st, Plan: core.FrozenPlan{Steps: steps}, Runs: runs,
			Holds: map[core.Holder]struct{}{}, Added: map[string]core.Added{}}
	}
	for _, tc := range []struct {
		name     string
		v1, want core.LeaseState
	}{
		{"the listener check", core.Starting{Next: 2}, core.Checking{}},
		{"a step's start", core.Starting{Next: 1}, core.Starting{Next: 1}},
		{"the added procs' stops", core.Shedding{Next: 2, Resume: true}, core.SheddingAdded{Resume: true}},
		{"a step's stop", core.Shedding{Next: 0}, core.Shedding{Next: 0}},
		{"the folder's removal", core.Deleting{Next: -1, Stuck: &c}, core.Removing{Stuck: &c}},
		{"a step's delete", core.Deleting{Next: 0}, core.Deleting{Next: 0}},
	} {
		got := convert(t, lease(tc.v1, core.NotYet{}, core.NotYet{}))
		if !reflect.DeepEqual(got.State, tc.want) {
			t.Errorf("%s: %#v read as %#v, want %#v", tc.name, tc.v1, got.State, tc.want)
		}
	}
	for _, tc := range []struct {
		v1, want core.StepRun
	}{
		{core.Cloned{}, core.Lost{}},
		{core.Cloned{Key: "sha256:1", Mode: "cow"}, core.Cloned{Key: "sha256:1", Mode: "cow"}},
		{core.ObjectUp{Running: true}, core.Lost{}},
		{core.ObjectUp{H: core.DriverHandle{Driver: "apple", Ref: "c1"}, Running: true}, core.ObjectUp{H: core.DriverHandle{Driver: "apple", Ref: "c1"}, Running: true}},
		{core.ObjectUp{}, core.ObjectUp{}},
		{core.JobDone{}, core.Lost{}},
		{core.JobDone{Live: true}, core.JobDone{Live: true}},
		{core.ProcDown{}, core.Lost{}},
		{core.ProcDown{Last: h}, core.ProcDown{Last: h}},
		{core.ProcDown{Exit: core.ExitInfo{ByLease: true}}, core.ProcDown{Exit: core.ExitInfo{ByLease: true}}},
	} {
		l := lease(core.Shed{}, tc.v1, core.NotYet{})
		l.Added["svc"] = core.Added{Step: core.Proc{Name: "svc"}, Run: tc.v1}
		got := convert(t, l)
		if !reflect.DeepEqual(got.Runs[0], tc.want) || !reflect.DeepEqual(got.Added["svc"].Run, tc.want) {
			t.Errorf("%#v read as %#v and, added, %#v; want %#v", tc.v1, got.Runs[0], got.Added["svc"].Run, tc.want)
		}
	}
}

// v1 wrote words as strings: a plan's run-time templates parse into
// references, and what the caller or a client gave stays text.
func TestV1WordsParse(t *testing.T) {
	text := core.Text
	l := core.Lease{ID: "x-aaaaa", Key: "aaaaa", State: core.Shed{}, Holds: map[core.Holder]struct{}{},
		Plan: core.FrozenPlan{
			Login: []core.EnvVar{{Key: "HOME", Value: text("/h/${odd}")}},
			Env:   []core.EnvVar{{Key: "URL", Value: text("http://127.0.0.1:${port.web}/")}},
			Steps: []core.Step{
				core.Port{Name: "web"},
				core.Proc{Name: "web", Argv: []core.Word{text("/bin/web"), text("--dir=${dir.data}")},
					Ready: core.ProbeCmd{Argv: []core.Word{text("/bin/check"), text("${port.web}")}}},
				core.Template{Name: "t", Into: text("${dir.data}"), Vars: []core.EnvVar{{Key: "port", Value: text("${port.web}")}}},
			},
			Exports: []core.Export{{Key: "DB", Value: text("${need.db.url}")}, {Key: "ID", Value: text("${lease.id}")}},
		},
		Runs:  []core.StepRun{core.NotYet{}, core.NotYet{}, core.NotYet{}},
		Added: map[string]core.Added{"svc": {Step: core.Proc{Name: "svc", Argv: []core.Word{text("sh"), text("echo ${HOME}")}}, Run: core.NotYet{}}},
	}
	got := convert(t, l)
	want := l
	want.Plan.Env = []core.EnvVar{{Key: "URL", Value: core.Word{core.Lit("http://127.0.0.1:"), core.PortRef{Name: "web"}, core.Lit("/")}}}
	want.Plan.Steps = []core.Step{
		core.Port{Name: "web"},
		core.Proc{Name: "web", Argv: []core.Word{text("/bin/web"), {core.Lit("--dir="), core.DirRef{Name: "data"}}},
			Ready: core.ProbeCmd{Argv: []core.Word{text("/bin/check"), {core.PortRef{Name: "web"}}}}},
		core.Template{Name: "t", Into: core.Word{core.DirRef{Name: "data"}}, Vars: []core.EnvVar{{Key: "port", Value: core.Word{core.PortRef{Name: "web"}}}}},
	}
	want.Plan.Exports = []core.Export{{Key: "DB", Value: core.Word{core.NeedRef{Alias: "db", Key: "url"}}}, {Key: "ID", Value: core.Word{core.LeaseIDRef{}}}}
	if !reflect.DeepEqual(got.Plan, want.Plan) || !reflect.DeepEqual(got.Added, want.Added) {
		t.Fatalf("v1 words read as\n%#v\n%#v\nwant\n%#v\n%#v", got.Plan, got.Added, want.Plan, want.Added)
	}
}

// convert reads l through a v1 journal and a v1 plan.json, which must agree.
func convert(t *testing.T, l core.Lease) core.Lease {
	t.Helper()
	recs, err := journal.Records(journal.LogOf("1", []core.Effect{core.JournalLease{Lease: l}}))
	if err != nil {
		t.Fatal(err)
	}
	_, v1plan, _ := bytes.Cut(journal.EncodeLease(&l), []byte("\n"))
	p, err := journal.DecodeLease(v1plan)
	if err != nil {
		t.Fatal(err)
	}
	got := recs[0].(core.JournalLease).Lease
	if !reflect.DeepEqual(p, got) {
		t.Fatalf("a v1 plan.json read as %#v, a v1 journal as %#v", p, got)
	}
	return got
}

func sameRecords(t *testing.T, recs, want []core.Effect) {
	t.Helper()
	if len(recs) != len(want) {
		t.Fatalf("%d records, want %d", len(recs), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(recs[i], want[i]) {
			t.Errorf("record %d:\n got %#v\nwant %#v", i, recs[i], want[i])
		}
	}
}
