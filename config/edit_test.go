package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Put sets a string key in place, quoted or bare, comments kept; Add joins
// an array once; Edit writes all its changes or none, and nothing Load
// would refuse.
func TestEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	before := "# machine\n[owner]\nfrom = [\"$LEASE_OWNER\"] # first wins\n\n[pg.bin]\n\"17\" = \"/opt/homebrew/opt/postgresql@17/bin\" # brew\n"
	os.WriteFile(path, []byte(before), 0o600)

	changed, err := Edit(path, Put{Table: "pg.bin", Key: "17", Value: "/usr/local/opt/postgresql@17/bin"},
		Put{Table: "pg.bin", Key: "18", Value: "/usr/lib/postgresql/18/bin"}, Add{Table: "owner", Key: "sources", Value: "/bin/lease-t3", Fresh: []string{"/bin/lease-t3"}})
	want := "# machine\n[owner]\nsources = [\"/bin/lease-t3\"]\nfrom = [\"$LEASE_OWNER\"] # first wins\n\n[pg.bin]\n18 = \"/usr/lib/postgresql/18/bin\"\n\"17\" = \"/usr/local/opt/postgresql@17/bin\" # brew\n"
	if b, _ := os.ReadFile(path); err != nil || !changed || string(b) != want {
		t.Fatalf("changed %v %v:\n%s\nwant\n%s", changed, err, b, want)
	}
	if changed, err := Edit(path, Add{Table: "owner", Key: "sources", Value: "/bin/lease-t3"}, Put{Table: "pg.bin", Key: "17", Value: "/usr/local/opt/postgresql@17/bin"}); err != nil || changed {
		t.Errorf("again: changed %v %v", changed, err)
	}

	for _, bad := range [][]Change{
		{Put{Table: "pg.bin", Key: "16", Value: "/ok"}, Add{Table: "pg", Key: "bin", Value: "x"}}, // the second cannot apply
		{Put{Table: "container", Key: "memory", Value: "lots"}},                                   // Load would refuse it
		{Put{Table: "pg.bin", Key: "16", Value: "relative/bin"}},
	} {
		if _, err := Edit(path, bad...); err == nil {
			t.Errorf("%v: edited", bad)
		}
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Errorf("%v: the file changed:\n%s", bad, b)
		}
	}
}
