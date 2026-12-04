package plan

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/wire"
)

func TestInputsMatchGlobsAndCacheByStat(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700)
		os.WriteFile(filepath.Join(dir, p), []byte(s), 0o600)
	}
	write("drizzle/0001.sql", "a")
	write("drizzle/meta/x.json", "b")
	write("drizzle/node_modules/y.sql", "skipped")
	write("src/z.ts", "c")
	got, err := match(dir, "drizzle/**")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"drizzle/0001.sql", "drizzle/meta/x.json"}) {
		t.Errorf("match = %v", got)
	}
	if got, _ := match(dir, "**/*.sql"); !slices.Equal(got, []string{"drizzle/0001.sql"}) {
		t.Errorf("**/*.sql = %v", got)
	}
	c := NewInputs()
	h1, err := c.Hash(dir, []core.Glob{"drizzle/**"})
	if err != nil || h1 == "" {
		t.Fatal(err)
	}
	if h2, _ := c.Hash(dir, []core.Glob{"drizzle/**"}); h2 != h1 {
		t.Error("the same files hashed differently")
	}
	time.Sleep(10 * time.Millisecond)
	write("drizzle/0001.sql", "changed")
	if h3, _ := c.Hash(dir, []core.Glob{"drizzle/**"}); h3 == h1 {
		t.Error("an edited input kept its hash")
	}
	write("drizzle/0002.sql", "new")
	h4, _ := c.Hash(dir, []core.Glob{"drizzle/**"})
	if h5, _ := c.Hash(dir, []core.Glob{"drizzle/**"}); h4 != h5 {
		t.Error("an unchanged tree hashed differently")
	}
}

func TestLookResolvesOnTheCallersPath(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "tool")
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755)
	if p, err := look("tool", "relative:"+dir, "/"); err != nil || string(p) != exe {
		t.Errorf("look = %q %v", p, err)
	}
	if _, err := look("missing", dir, "/"); err == nil {
		t.Error("look found a missing program")
	}
}

// familyKind records the family each lowering is for.
type familyKind struct{ got *string }

func (familyKind) Name() string { return "fam" }
func (k familyKind) Lower(_ context.Context, _ map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	*k.got = m.Family
	return kind.Lowered{Ident: "fam"}, nil
}

// A need's family names the recipe that asks, whatever the lease is named:
// two leases of one recipe share one family of templates (kind.Machine.Family).
func TestANeedsFamilyIsItsRecipes(t *testing.T) {
	var got string
	reg, err := kind.New(familyKind{&got})
	if err != nil {
		t.Fatal(err)
	}
	d := New(core.AbsPath(t.TempDir()), reg, core.Layout{SocketLimit: 100}, NewInputs())
	co := t.TempDir()
	file := filepath.Join(co, "lease.toml")
	toml := "lease = 1\n[recipe.sandbox]\nneeds = { db = { use = \"fam\" } }\n[[recipe.sandbox.step]]\nproc = \"web\"\nrun = [\"true\"]\n"
	if err := os.WriteFile(file, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &wire.Request{Target: "sandbox", Ctx: &wire.Context{Bytes: []byte(toml), File: file, Checkout: co, Cwd: co, PATH: os.Getenv("PATH")}}
	for _, name := range []string{"sandbox", "other"} {
		pl, rf := d.For(r, name, nil, time.Minute)
		if rf != nil {
			t.Fatalf("%s: %v", name, rf)
		}
		i := slices.IndexFunc(pl.Plan.Steps, func(s core.Step) bool { _, ok := s.(core.Need); return ok })
		if i < 0 {
			t.Fatalf("%s: no need step in %v", name, pl.Plan.Steps)
		}
		id := core.LeaseID(name + "-k2345")
		out := d.Lower(core.Lower{ID: id, For: core.ForStep{Index: i}, Need: pl.Plan.Steps[i].(core.Need), Name: name + ".db", Source: pl.Plan.Source, PATH: pl.Plan.PATH})
		if lw := out.(core.Lowered); lw.Err != nil {
			t.Fatalf("%s: %v", name, lw.Err)
		}
		if !strings.HasSuffix(got, "#sandbox.db") {
			t.Errorf("the lease named %s of recipe sandbox lowers its need in family %q, want <repo>#sandbox.db", name, got)
		}
	}
}
