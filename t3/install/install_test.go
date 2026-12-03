package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstall(t *testing.T) {
	for _, c := range []struct{ name, before, after string }{
		{"no file", "", `[owner]
from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]

[spawn]
drop_env = ["T3CODE_THREAD_ID"]
`},
		{"lease setup's config, comments kept", `# machine config
[owner]
from = ["$LEASE_OWNER"] # first non-empty wins

[spawn]
drop_env = []

[members]
skip = ["/opt/homebrew/bin/watchman"]
`, `# machine config
[owner]
from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"] # first non-empty wins

[spawn]
drop_env = ["T3CODE_THREAD_ID"]

[members]
skip = ["/opt/homebrew/bin/watchman"]
`},
		{"multi-line arrays, trailing comma", `[owner]
from = [
  "$LEASE_OWNER",
]
[spawn]
drop_env = [
  "SECRET"
]
`, `[owner]
from = [
  "$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"
]
[spawn]
drop_env = [
  "SECRET", "T3CODE_THREAD_ID"
]
`},
		{"tables without the keys", `[owner]
[spawn]
`, `[owner]
from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]
[spawn]
drop_env = ["T3CODE_THREAD_ID"]
`},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if c.before != "" {
				os.WriteFile(path, []byte(c.before), 0o600)
			}
			changed, err := Install(path)
			if err != nil || !changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			b, _ := os.ReadFile(path)
			if string(b) != c.after {
				t.Fatalf("got\n%s\nwant\n%s", b, c.after)
			}
			if fi, _ := os.Stat(path); c.before != "" && fi.Mode().Perm() != 0o600 {
				t.Fatalf("mode %v", fi.Mode().Perm())
			}
			changed, err = Install(path)
			b2, _ := os.ReadFile(path)
			if err != nil || changed || string(b2) != c.after {
				t.Fatalf("second run: changed=%v err=%v", changed, err)
			}
		})
	}
}

// A layout the installer cannot edit safely is refused and left untouched.
func TestInstallRefusesOddLayouts(t *testing.T) {
	for _, before := range []string{
		"owner.from = [\"$LEASE_OWNER\"]\n",
		"owner = { from = [\"$LEASE_OWNER\"] }\n",
		"[owner]\nfrom = [\"$LEASE_OWNER\", # who\n]\n",
		"[owner]\nfrom = \"$LEASE_OWNER\"\n",
		"not toml = = 1\n",
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		os.WriteFile(path, []byte(before), 0o644)
		if _, err := Install(path); err == nil {
			t.Errorf("installed into %q", before)
		}
		if b, _ := os.ReadFile(path); string(b) != before {
			t.Errorf("changed %q to %q", before, b)
		}
	}
}

// A symlinked config keeps its link; the file it points at is edited.
func TestInstallThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.toml")
	link := filepath.Join(dir, "config.toml")
	os.WriteFile(real, []byte("[owner]\nfrom = [\"$LEASE_OWNER\"]\n"), 0o644)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(link); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced by a file")
	}
	if b, _ := os.ReadFile(real); !strings.Contains(string(b), OwnerEntry) {
		t.Fatalf("the target was not edited: %s", b)
	}
}
