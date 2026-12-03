package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func freezeInput(name string, f *RecipeFile) FreezeInput {
	res := map[string]AbsPath{}
	for _, p := range f.Programs(name) {
		if strings.HasPrefix(p, "/") {
			res[p] = AbsPath(p)
		} else {
			res[p] = AbsPath("/usr/bin/" + filepath.Base(p))
		}
	}
	return FreezeInput{
		Name: name, PATH: "/usr/bin:/bin", Resolve: res, Checkout: "/src/app", Home: "/Users/edo",
		Layout: Layout{Root: "/Users/edo/.lease", SocketLimit: 100},
	}
}

// Every example recipe in recipes/ parses and every recipe in it freezes.
func TestExampleRecipesFreeze(t *testing.T) {
	files, _ := filepath.Glob("../recipes/*.lease.toml")
	if len(files) != 4 {
		t.Fatalf("want 4 example recipes, found %d", len(files))
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := ParseRecipes(b)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for name := range f.Recipes {
			in := freezeInput(name, f)
			if f.Recipes[name].Args {
				in.Args = []string{"--pg", "--api"}
			}
			plan, ident, err := f.Freeze(in)
			if err != nil {
				t.Fatalf("%s %s: %v", path, name, err)
			}
			if !strings.HasPrefix(ident, name) || len(plan.Steps) == 0 {
				t.Fatalf("%s %s: ident %q, %d steps", path, name, ident, len(plan.Steps))
			}
		}
	}
}

func TestRecipeRefusals(t *testing.T) {
	cases := map[string]string{
		"lease = 2\n":          "lease = 2",
		"lease = 1\nfoo = 1\n": "unknown",
		"lease = 1\n[recipe.a]\ndirs = [\"../x\"]\n":                                                   "bad dir",
		"lease = 1\n[recipe.a]\nsocket_tail = 90\n":                                                    "socket path",
		"lease = 1\n[recipe.a]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"x\"]\nready_within = 4000\n": "ready_within",
		"lease = 1\n[recipe.a]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"nope\"]\n":                   "toolchain",
		"lease = 1\n[recipe.a]\nexport = { A = \"${port.web}\" }\n":                                    "names nothing",
	}
	for src, want := range cases {
		f, err := ParseRecipes([]byte(src))
		if err == nil {
			in := freezeInput("a", f)
			delete(in.Resolve, "nope")
			_, _, err = f.Freeze(in)
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", src, err, want)
		}
	}
	var rf *Refusal
	if _, err := ParseRecipes([]byte("lease = 3\n")); !errors.As(err, &rf) || rf.Error() != "contract: lease.toml says lease = 3, this lease reads 1; next: upgrade lease" {
		t.Errorf("lease = 3: %v", err)
	}
}
