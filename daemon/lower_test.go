package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/edoski/lease/core"
)

func TestFlattenGivesEveryScalarItsPath(t *testing.T) {
	out, err := flatten([]byte(`{"status":"started","webUrl":"http://127.0.0.1:5","ports":{"door":21000},"services":[{"name":"web"}],"ok":true,"none":null}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"status": "started", "webUrl": "http://127.0.0.1:5", "ports.door": "21000", "services.0.name": "web", "ok": "true"}
	if len(out) != len(want) {
		t.Errorf("flatten = %v", out)
	}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %q, want %q", k, out[k], v)
		}
	}
	if _, err := flatten([]byte("not json")); err == nil {
		t.Error("flatten took no JSON")
	}
}

func TestLastJSONReadsAPrettyDocumentOrTheLastLine(t *testing.T) {
	if got := lastJSON([]byte("{\n  \"a\": 1\n}\n")); string(got) != "{\n  \"a\": 1\n}" {
		t.Errorf("pretty = %q", got)
	}
	if got := lastJSON([]byte("starting…\n{\"a\":1}\n")); string(got) != `{"a":1}` {
		t.Errorf("last line = %q", got)
	}
}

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
	c := newInputCache()
	h1, err := c.hash(dir, []core.Glob{"drizzle/**"})
	if err != nil || h1 == "" {
		t.Fatal(err)
	}
	if h2, _ := c.hash(dir, []core.Glob{"drizzle/**"}); h2 != h1 {
		t.Error("the same files hashed differently")
	}
	time.Sleep(10 * time.Millisecond)
	write("drizzle/0001.sql", "changed")
	if h3, _ := c.hash(dir, []core.Glob{"drizzle/**"}); h3 == h1 {
		t.Error("an edited input kept its hash")
	}
	write("drizzle/0002.sql", "new")
	h4, _ := c.hash(dir, []core.Glob{"drizzle/**"})
	if h5, _ := c.hash(dir, []core.Glob{"drizzle/**"}); h4 != h5 {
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
