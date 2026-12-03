package pg

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// testMachine is a Lower's machine with the toolchains the kind would probe.
type testMachine struct {
	kind.Machine
	Toolchains map[string]Toolchain
}

func lowerWith(params map[string]any, m testMachine) (kind.Lowered, *core.Refusal) {
	return (&Kind{Toolchains: m.Toolchains}).Lower(context.Background(), params, m.Machine)
}

func machine() testMachine {
	tc := func(major, version string, ext map[string]string) Toolchain {
		return Toolchain{Major: major, Bin: core.AbsPath("/opt/pg/" + major + "/bin"), Version: version, Ext: ext}
	}
	return testMachine{
		Machine: kind.Machine{
			Root: "/Users/edo/.lease", SocketLimit: 100, PATH: "/usr/bin:/bin",
			Look:   func(n string) (core.AbsPath, error) { return core.AbsPath("/usr/bin/" + n), nil },
			Inputs: func([]string) (core.Hash, error) { return "inputs-1", nil },
		},
		Toolchains: map[string]Toolchain{
			"16": tc("16", "16.15", map[string]string{"plpgsql": "1.0"}),
			"17": tc("17", "17.11", map[string]string{"plpgsql": "1.0", "vector": "0.8.7"}),
			"18": tc("18", "18.6", map[string]string{"plpgsql": "1.0", "vector": "0.8.7"}),
		},
	}
}

func TestLowerPlan(t *testing.T) {
	got, err := lowerWith(map[string]any{"major": "17", "extensions": "vector"}, machine())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, st := range got.Plan.Steps {
		names = append(names, st.StepName())
	}
	if want := []string{"scratch", "data", "sock", "pg", StepTemplate, StepPostgres}; !reflect.DeepEqual(names, want) {
		t.Fatalf("steps %v, want %v", names, want)
	}
	pm := got.Plan.Steps[5].(core.Proc)
	if pm.StopSignal != "INT" || pm.StopGrace != 60 || pm.Kind != KindName || pm.Exe != "/opt/pg/17/bin/postgres" {
		t.Errorf("postmaster %+v", pm)
	}
	if _, ok := pm.Ready.(core.ProbeCmd); !ok {
		t.Errorf("ready %T, want pg_isready", pm.Ready)
	}
	tpl := got.Plan.Steps[4].(core.Template)
	if tpl.Into.String() != "${dir.data}" || tpl.Kind != "pg" || tpl.ReadyWithin != core.DefaultReadyWithin {
		t.Errorf("template %+v", tpl)
	}
	for f, v := range got.Asked { // I9: every asked field is what was resolved
		if got.Plan.Resolved[f] != v {
			t.Errorf("asked %s=%s, resolved %q", f, v, got.Plan.Resolved[f])
		}
	}
	if got.Plan.Resolved["pg"] != "17.11" || got.Plan.Resolved["ext.vector"] != "0.8.7" || got.Plan.Resolved["max_connections"] != "100" {
		t.Errorf("resolved %v", got.Plan.Resolved)
	}
	var exports []string
	for _, e := range got.Plan.Exports {
		exports = append(exports, e.Key+"="+e.Value.String())
	}
	want := []string{"url.postgres=postgres://postgres@127.0.0.1:${port.pg}/postgres", "port=${port.pg}", "sock=${dir.sock}"}
	if !reflect.DeepEqual(exports, want) {
		t.Errorf("exports %v, want %v", exports, want)
	}
}

func TestLowerRefuses(t *testing.T) {
	m := machine()
	delete(m.Toolchains, "16")
	cases := []struct {
		params    map[string]any
		line, nxt string
	}{
		{map[string]any{"major": "16"}, "pg major=16: this machine's packages give 17 and 18", "lease get pg major=17"},
		{map[string]any{"major": "15", "extensions": "vector"}, "pg major=15 extensions=vector: this machine's packages give 17 and 18 with vector", "lease get pg major=17 extensions=vector"},
		{map[string]any{"major": "17", "extensions": "postgis"}, "pg major=17 extensions=postgis: this machine's packages give no major with postgis", "lease setup pg 17"},
		// 16 exists but has no vector: the extension is what is missing
		{map[string]any{"major": "16", "extensions": "vector"}, "pg major=16 extensions=vector: this machine's packages give 17 and 18 with vector", "lease get pg major=17 extensions=vector"},
	}
	for i, c := range cases {
		lm := m
		if i == len(cases)-1 {
			lm = machine()
		}
		_, rf := lowerWith(c.params, lm)
		if rf == nil || rf.Class != core.ClassUnsatisfiable || rf.Cause != c.line || rf.Next != c.nxt {
			t.Errorf("%v: %v", c.params, rf)
		}
	}
	for _, bad := range []map[string]any{
		{},
		{"major": "17", "colour": "red"},
		{"major": "17.1"},
		{"major": "17", "user": "Robert'); DROP TABLE x;--"},
		{"major": "17", "databases": []any{"a", "a"}},
		{"major": "17", "max_connections": "0"},
		{"major": "17", "template": map[string]any{"db": "nope"}},
		{"major": "17", "template": map[string]any{"inputs": []any{"x"}}},
		{"major": "17", "template": map[string]any{"run": []any{"x"}, "cwd": "../up"}},
	} {
		if _, err := lowerWith(bad, machine()); err == nil || !strings.HasPrefix(err.Cause, "bad params") {
			t.Errorf("%v: %v, want bad params", bad, err)
		}
	}
	long := machine()
	long.Root = core.AbsPath("/" + strings.Repeat("x", 80))
	if _, err := lowerWith(map[string]any{"major": "17"}, long); err == nil || !strings.HasPrefix(err.Cause, "socket path") {
		t.Errorf("long root: %v", err)
	}
}

// A recipe's table arrives as JSON, the CLI's words as strings: the same
// request gives the same lease and the same template.
func TestLowerSameFromRecipeAndCLI(t *testing.T) {
	var fromJSON map[string]any
	json.Unmarshal([]byte(`{"major":17,"extensions":["vector"],"databases":["a","b"],"max_connections":50}`), &fromJSON)
	a, err := lowerWith(fromJSON, machine())
	if err != nil {
		t.Fatal(err)
	}
	b, err := lowerWith(map[string]any{"major": "17", "extensions": "vector", "databases": "a,b", "max_connections": "50"}, machine())
	if err != nil {
		t.Fatal(err)
	}
	if a.Ident != b.Ident || !reflect.DeepEqual(a.Plan, b.Plan) || !reflect.DeepEqual(a.Asked, b.Asked) {
		t.Errorf("recipe %q\ncli    %q", a.Ident, b.Ident)
	}
}

func TestKeysAndFamilies(t *testing.T) {
	key := func(params map[string]any, edit func(*testMachine)) (core.Hash, string) {
		m := machine()
		m.Checkout = "/src/app"
		if edit != nil {
			edit(&m)
		}
		got, err := lowerWith(params, m)
		if err != nil {
			t.Fatal(err)
		}
		tpl := got.Plan.Steps[4].(core.Template)
		return tpl.Key, tpl.Family
	}
	base := map[string]any{"major": "17", "databases": []any{"app", "app_test"}, "template": map[string]any{"db": "app", "run": []any{"pnpm", "db:migrate"}, "inputs": []any{"drizzle/**"}, "env": map[string]any{"DATABASE_URL": "${url}"}}}
	k0, f0 := key(base, nil)
	k1, f1 := key(base, nil)
	if k0 != k1 || f0 != f1 {
		t.Fatal("the same request gives another key")
	}
	inputs := func(m *testMachine) { m.Inputs = func([]string) (core.Hash, error) { return "inputs-2", nil } }
	if k, f := key(base, inputs); k == k0 || f != f0 {
		t.Error("an input change must change the key and keep the family")
	}
	patch := func(m *testMachine) { tc := m.Toolchains["17"]; tc.Version = "17.12"; m.Toolchains["17"] = tc }
	if k, f := key(base, patch); k == k0 || f != f0 {
		t.Error("a patch release must change the key and keep the family")
	}
	recipe := func(m *testMachine) { m.Family = "/src/app/lease.toml#db.pg" }
	if _, f := key(base, recipe); f == f0 {
		t.Error("another recipe must be another family")
	}
	conns := map[string]any{"major": "17", "databases": []any{"app", "app_test"}, "max_connections": "300", "template": base["template"]}
	if k, _ := key(conns, nil); k != k0 {
		t.Error("max_connections is a runtime setting, not template content")
	}
}

// ready_within bounds the template step, run included, up to I16's 3600 s.
// It is part of the lease's identity, as max_connections is, so a get that
// asks another bound is a conflict rather than a lease with the old one. It
// is not template content: the key and the family stay.
func TestReadyWithinBoundsTheTemplateStep(t *testing.T) {
	m := machine()
	m.Checkout = "/src/app"
	lower := func(params map[string]any) kind.Lowered {
		t.Helper()
		got, err := lowerWith(params, m)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	tpl := map[string]any{"run": []any{"pnpm", "db:seed"}}
	base := lower(map[string]any{"major": "17", "template": tpl})
	var fromJSON map[string]any
	if err := json.Unmarshal([]byte(`{"major":17,"ready_within":1800,"template":{"run":["pnpm","db:seed"]}}`), &fromJSON); err != nil {
		t.Fatal(err)
	}
	slow := lower(fromJSON)
	if cli := lower(map[string]any{"major": "17", "ready_within": "1800", "template": tpl}); cli.Ident != slow.Ident || !reflect.DeepEqual(cli.Plan, slow.Plan) {
		t.Errorf("recipe %q\ncli    %q", slow.Ident, cli.Ident)
	}
	b, s := base.Plan.Steps[4].(core.Template), slow.Plan.Steps[4].(core.Template)
	if b.ReadyWithin != core.DefaultReadyWithin || s.ReadyWithin != 1800 {
		t.Errorf("template bounds %d and %d, want %d and 1800", b.ReadyWithin, s.ReadyWithin, core.DefaultReadyWithin)
	}
	if pm := slow.Plan.Steps[5].(core.Proc); pm.ReadyWithin != core.DefaultReadyWithin {
		t.Errorf("postmaster bound %d, want the default", pm.ReadyWithin)
	}
	if s.Key != b.Key || s.Family != b.Family {
		t.Error("ready_within changes no data: the key and the family must stay")
	}
	if slow.Ident == base.Ident || !strings.Contains(slow.Ident, "ready_within=1800") {
		t.Errorf("ident %q must hold the bound", slow.Ident)
	}
	if def := lower(map[string]any{"major": "17", "ready_within": 600, "template": tpl}); def.Ident != base.Ident {
		t.Errorf("the default asked is the default: %q, %q", def.Ident, base.Ident)
	}
	if top := lower(map[string]any{"major": "17", "ready_within": "3600"}); top.Plan.Steps[4].(core.Template).ReadyWithin != core.MaxReadyWithin {
		t.Error("3600 is allowed")
	}
	for _, bad := range []any{"3601", 0, "-1", "1.5", "4294969096"} { // the last is 2^32+1800
		if _, err := lowerWith(map[string]any{"major": "17", "ready_within": bad}, m); err == nil || !strings.HasPrefix(err.Cause, "bad params: ready_within") {
			t.Errorf("ready_within=%v: %v, want bad params", bad, err)
		}
	}
}

// Every worktree of a repo shares a template: its key holds the run as the
// recipe wrote it and the inputs' bytes, not where the checkout lives.
func TestKeyIgnoresTheCheckoutsPath(t *testing.T) {
	params := map[string]any{"major": "17", "databases": []any{"app"}, "template": map[string]any{"run": []any{"pnpm", "db:migrate"}, "cwd": "apps/server", "inputs": []any{"drizzle/**"}}}
	tplOf := func(checkout string) core.Template {
		m := machine()
		m.Checkout, m.Family = core.AbsPath(checkout), "repo#db.pg"
		m.Look = func(n string) (core.AbsPath, error) { return core.AbsPath(checkout + "/node_modules/.bin/" + n), nil }
		got, err := lowerWith(params, m)
		if err != nil {
			t.Fatal(err)
		}
		return got.Plan.Steps[4].(core.Template)
	}
	a, b := tplOf("/Users/edo/.t3/worktrees/app/t3-one"), tplOf("/Users/edo/.t3/worktrees/app/t3-two")
	if a.Key != b.Key || a.Family != b.Family {
		t.Fatalf("two worktrees: keys %s and %s, families %s and %s", a.Key, b.Key, a.Family, b.Family)
	}
	if !strings.Contains(string(a.Spec), "/t3-one/apps/server") {
		t.Error("the build must still run in the requester's checkout")
	}
}

func TestLowerRefusesNamesTheBuildCannotMake(t *testing.T) {
	for _, bad := range []map[string]any{
		{"major": "17", "databases": "app,postgres"},
		{"major": "17", "databases": "template1"},
		{"major": "17", "user": "template0"},
		{"major": "17", "password": "a\nb"},
	} {
		if _, err := lowerWith(bad, machine()); err == nil || !strings.HasPrefix(err.Cause, "bad params") {
			t.Errorf("%v: %v, want bad params", bad, err)
		}
	}
	if _, err := lowerWith(map[string]any{"major": "17", "databases": "postgres,app"}, machine()); err != nil {
		t.Errorf("postgres first: %v", err)
	}
}
