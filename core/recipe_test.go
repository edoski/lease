package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
		"lease = 1\n[recipe.a]\ndirs = [\"../x\"]\n":                                                             "bad dir",
		"lease = 1\n[recipe.a]\nsocket_tail = 90\n":                                                              "socket path",
		"lease = 1\n[recipe.a]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"x\"]\nready_within = 4000\n":           "ready_within",
		"lease = 1\n[recipe.a]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"nope\"]\n":                             "toolchain",
		"lease = 1\n[recipe.a]\nexport = { A = \"${port.web}\" }\n":                                              "names nothing",
		"lease = 1\n[recipe.a]\nexport = { A = \"${need.db}\" }\n":                                               "names nothing",
		"lease = 1\n[recipe.a]\nexport = { A = \"${lease.key}\" }\n":                                             "names nothing",
		"lease = 1\n[recipe.a]\nexport = { A = \"${port.web\" }\n":                                               "unclosed template",
		"lease = 1\n[recipe.a]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"x\"]\nready = \"cmd:x ${port.web}\"\n": "names nothing",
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

// A word is parsed once, at freeze: get-time templates become text, each
// run-time one a reference, in a cmd probe as in a run.
func TestFreezeParsesWordsOnce(t *testing.T) {
	src := "lease = 1\n[recipe.a]\nports = [\"web\"]\ndirs = [\"data\"]\n[[recipe.a.step]]\nproc = \"p\"\nrun = [\"x\", \"${checkout}/x\", \"--port=${port.web}\"]\nready = \"cmd:x ${checkout} ${dir.data}\"\n"
	f, err := ParseRecipes([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := f.Freeze(freezeInput("a", f))
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Steps[len(plan.Steps)-1].(Proc)
	want := []Word{Text("x"), Text("/src/app/x"), {Lit("--port="), PortRef{"web"}}}
	if !reflect.DeepEqual(p.Argv, want) {
		t.Errorf("argv %#v, want %#v", p.Argv, want)
	}
	if got := p.Ready.(ProbeCmd).Argv; !reflect.DeepEqual(got, []Word{Text("x"), Text("/src/app"), {DirRef{"data"}}}) {
		t.Errorf("cmd probe %#v", got)
	}
}

// A word reads back as written, and its JSON is a string while it is text
// alone, as lease-journal/1 wrote every word.
func TestWordRoundTrips(t *testing.T) {
	for _, s := range []string{"", "plain", "a${port.web}b", "${dir.data}/pg", "${out.addr.web}", "x${need.db.url}${lease.id}"} {
		w, err := ParseWord(s)
		if err != nil || w.String() != s {
			t.Errorf("%q parses to %#v (%v), which reads %q", s, w, err, w.String())
		}
		b, _ := json.Marshal(w)
		var back Word
		if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, w) {
			t.Errorf("%q: JSON %s reads back %#v, %v", s, b, back, err)
		}
		if lit := !strings.Contains(s, "${"); lit != (len(b) > 0 && b[0] == '"') {
			t.Errorf("%q: JSON %s", s, b)
		}
	}
	for _, s := range []string{"${port}", "${nope.x}", "${need.db}", "${lease.key}", "${port.web"} {
		if _, err := ParseWord(s); err == nil {
			t.Errorf("%q parsed", s)
		}
	}
	if b, _ := json.Marshal(Text("${HOME}")); string(b) != `"${HOME}"` {
		t.Errorf("a text word with ${ is JSON %s", b)
	}
}

// A [place] entry names the command that may run on a peer and what it
// needs there; one that names no command, or a path outside the checkout,
// is refused, so a run never syncs or fetches outside it.
func TestPlaceEntries(t *testing.T) {
	f, err := ParseRecipes([]byte(`lease = 1
[place.studio-test]
match = "pnpm -C studio test"
tools = { node = "24.", ffmpeg = "9" }
prepare = "pnpm install --frozen-lockfile --prefer-offline"
with = ["content"]
fetch = ["studio/test-results"]
`))
	if err != nil || len(f.Place) != 1 {
		t.Fatalf("%+v %v", f, err)
	}
	e := f.Place[0]
	if e.Name != "studio-test" || strings.Join(e.Match, " ") != "pnpm -C studio test" || e.Tools["ffmpeg"] != "9" || e.With[0] != "content" || e.Fetch[0] != "studio/test-results" || e.Prepare == "" {
		t.Fatalf("%+v", e)
	}
	for _, bad := range []string{
		"[place.x]\nprepare = \"true\"\n",
		"[place.x]\nmatch = \"go test\"\nwith = [\"../other\"]\n",
		"[place.x]\nmatch = \"go test\"\nfetch = [\"/etc\"]\n",
		"[place.x]\nmatch = \"go test\"\nfetch = [\"a/../b\"]\n",
		"[place.x]\nmatch = \"go [test\"\n",
		"[place.x]\nmatch = \"go test\"\nenv = [\"TOKEN\"]\n",
	} {
		if _, err := ParseRecipes([]byte("lease = 1\n" + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
