package main

import (
	"os"
	"testing"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
)

// lease setup pg records the major's bin folder, and a later setup of the
// same major with another folder (a moved Homebrew prefix, a new PGDG
// path) replaces it: it wrote a second "17" line, which no TOML reads.
func TestSetupPGRecordsTheMajorsBinOnce(t *testing.T) {
	root := core.AbsPath(t.TempDir())
	for _, bin := range []string{"/opt/homebrew/opt/postgresql@17/bin", "/usr/local/opt/postgresql@17/bin", "/usr/local/opt/postgresql@17/bin"} {
		if err := recordPGBin(root, "17", bin); err != nil {
			t.Fatalf("%s: %v", bin, err)
		}
		c, err := config.Load(root)
		if err != nil || c.PG.Bin["17"] != bin {
			b, _ := os.ReadFile(config.Path(root))
			t.Fatalf("after %s: %v %v\n%s", bin, c, err, b)
		}
	}
}
