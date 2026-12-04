package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/edoski/lease/core"
)

func TestOwnerFromTakesTheFirstWhollySetTemplate(t *testing.T) {
	from := []string{"$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"}
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, ""},
		{map[string]string{"T3CODE_THREAD_ID": "abc"}, "t3:thread/abc"},
		{map[string]string{"LEASE_OWNER": "t3:thread/x/agent/a1", "T3CODE_THREAD_ID": "x"}, "t3:thread/x/agent/a1"},
		{map[string]string{"LEASE_OWNER": "", "T3CODE_THREAD_ID": "x"}, "t3:thread/x"},
		{map[string]string{"T3CODE_THREAD_ID": ""}, ""},
	} {
		if got := OwnerFrom(from, env(c.env)); got != c.want {
			t.Errorf("OwnerFrom(%v) = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestLoadRefusesUnknownKeysAndRelativePaths(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	c, err := Load(root)
	if err != nil || len(c.Owner.From) != 1 || c.Owner.From[0] != "$LEASE_OWNER" {
		t.Fatalf("a missing config: %+v %v", c, err)
	}
	for _, bad := range []string{
		"[owner]\nfrom = [\"$LEASE_OWNER\"]\nfrm = []\n",
		"[owner]\nsources = [\"lease-t3\"]\n",
		"[pg.bin]\n17 = \"bin\"\n",
	} {
		os.WriteFile(filepath.Join(string(root), "config.toml"), []byte(bad), 0o600)
		if _, err := Load(root); err == nil {
			t.Errorf("Load accepted %q", bad)
		}
	}
	os.WriteFile(filepath.Join(string(root), "config.toml"), []byte("[owner]\nacting = [\"t3\"]\n[spawn]\ndrop_env = [\"T3CODE_THREAD_ID\"]\n[pg.bin]\n17 = \"/opt/pg/17/bin\"\n"), 0o600)
	c, err = Load(root)
	if err != nil || !c.Acts("t3") || c.Acts("pid") || c.PG.Bin["17"] != "/opt/pg/17/bin" || c.Spawn.DropEnv[0] != "T3CODE_THREAD_ID" {
		t.Fatalf("Load = %+v %v", c, err)
	}
}

func TestRootIsLeaseRootOrHome(t *testing.T) {
	t.Setenv("LEASE_ROOT", "/tmp/x/../y")
	if r, err := Root(); err != nil || r != "/tmp/y" {
		t.Errorf("Root = %q %v", r, err)
	}
	t.Setenv("LEASE_ROOT", "relative")
	if _, err := Root(); err == nil {
		t.Error("a relative LEASE_ROOT was accepted")
	}
}

func TestNoOwnerNamesTheVariablesOwnerFromReads(t *testing.T) {
	for _, c := range []struct {
		from []string
		want string
	}{
		{DefaultFrom, "no owner (LEASE_OWNER is unset)"},
		{[]string{"$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"}, "no owner (LEASE_OWNER and T3CODE_THREAD_ID are unset)"},
		{[]string{"$LEASE_OWNER", "x:${A}/${B}", "y:$A"}, "no owner (LEASE_OWNER, A and B are unset)"},
		{[]string{}, "no owner ([owner] from is empty)"},
	} {
		var cfg Config
		cfg.Owner.From = c.from
		if got := cfg.NoOwner(); got != c.want {
			t.Errorf("from = %q: %q, want %q", c.from, got, c.want)
		}
	}
}

// Sizes are checked as the code that uses them reads them: [container]
// memory as the container drivers take a size, cpus at least 1 and at most
// the machine's, [linux] slice_weight in systemd's CPUWeight range.
func TestLoadChecksSizes(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	for text, ok := range map[string]bool{
		"[container]\ncpus = 2\nmemory = \"4G\"\n":                  true,
		"[container]\nmemory = \"512M\"\n":                          true,
		"[linux]\nslice_weight = 100\n":                             true,
		"[linux]\nslice_weight = 10000\n":                           true,
		"[container]\nmemory = \"lots\"\n":                          false,
		"[container]\nmemory = \"1.5G\"\n":                          false,
		"[container]\nmemory = \"100K\"\n":                          false,
		"[container]\ncpus = -1\n":                                  false,
		fmt.Sprintf("[container]\ncpus = %d\n", runtime.NumCPU()+1): false,
		"[linux]\nslice_weight = -5\n":                              false,
		"[linux]\nslice_weight = 10001\n":                           false,
	} {
		if err := os.WriteFile(Path(root), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root); (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", text, err, ok)
		}
	}
}
