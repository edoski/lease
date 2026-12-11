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
		"[place]\npath = [\"bin\"]\n",
		"[place]\npeers = [\"-oProxyCommand=x\"]\n",
		"[place.run.x]\nmatch = \"\"\n",
		"[place.run.x]\nmatch = \"node --test\"\nfetch = [\"../out\"]\n",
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

// [place] names the peers a declared run may move to, the lease CLI on
// them (by default where lease setup links it) and this machine's folders
// for runs placed here.
func TestPlaceConfig(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	os.WriteFile(filepath.Join(string(root), "config.toml"), []byte("[place]\npeers = [\"ovh\"]\npath = [\"/opt/ffmpeg-9/bin\"]\n"), 0o600)
	c, err := Load(root)
	if err != nil || c.Place.Peers[0] != "ovh" || c.Place.Lease != DefaultPeerLease || c.Place.Path[0] != "/opt/ffmpeg-9/bin" {
		t.Fatalf("%+v %v", c.Place, err)
	}
	os.WriteFile(filepath.Join(string(root), "config.toml"), []byte("[place]\npeers = [\"ovh\"]\n[place.run.node-test]\nmatch = \"node --test\"\ntools = { node = \"24.\" }\nprepare = \"pnpm install\"\n"), 0o600)
	c, err = Load(root)
	if err != nil || len(c.PlaceRuns) != 1 || c.PlaceRuns[0].Name != "node-test" || c.PlaceRuns[0].Tools["node"] != "24." || c.PlaceRuns[0].Prepare != "pnpm install" {
		t.Fatalf("[place.run]: %+v %v", c.PlaceRuns, err)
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

// [memory] floor reads as a percentage of the machine's memory or a size,
// 10% by default, and 0 turns it off; oom_score_adj defaults to the
// kernel's largest.
func TestMemoryFloorAndOOMScore(t *testing.T) {
	const total = core.Bytes(32 << 30)
	for _, c := range []struct {
		floor string
		want  core.Bytes
	}{{"", total / 100 * 10}, {"15%", total / 100 * 15}, {"4G", 4 << 30}, {"512M", 512 << 20}, {"0", 0}, {"0%", 0}} {
		cfg, err := parse([]byte(fmt.Sprintf("[memory]\nfloor = %q\n", c.floor)))
		if err != nil {
			t.Fatalf("floor %q: %v", c.floor, err)
		}
		if got, _ := cfg.Floor(total); got != c.want {
			t.Errorf("floor %q = %d, want %d", c.floor, got, c.want)
		}
		if cfg.OOMScore() != 1000 {
			t.Errorf("default oom_score_adj = %d", cfg.OOMScore())
		}
	}
	for _, bad := range []string{"[memory]\nfloor = \"95%\"\n", "[memory]\nfloor = \"ten\"\n", "[memory]\nfloor = \"-1%\"\n", "[memory]\noom_score_adj = 1001\n", "[memory]\noom_score_adj = -900\n"} {
		if _, err := parse([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if cfg, err := parse([]byte("[memory]\noom_score_adj = 900\n")); err != nil || cfg.OOMScore() != 900 {
		t.Errorf("oom_score_adj = 900: %v", err)
	}
}

// [slots] names how many runs hold a slot at once; a slot it does not name
// holds one, and a bad name or a size under one is refused.
func TestSlotsConfig(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	os.WriteFile(filepath.Join(string(root), "config.toml"), []byte("[slots]\nheavy-proof = 2\n"), 0o600)
	c, err := Load(root)
	if err != nil || c.SlotSize("heavy-proof") != 2 || c.SlotSize("encoder") != 1 {
		t.Fatalf("%+v %v", c.Slots, err)
	}
	for _, bad := range []string{"[slots]\nheavy-proof = 0\n", "[slots]\n\"Heavy Proof\" = 1\n"} {
		os.WriteFile(filepath.Join(string(root), "config.toml"), []byte(bad), 0o600)
		if _, err := Load(root); err == nil {
			t.Errorf("Load accepted %q", bad)
		}
	}
}
