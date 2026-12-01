// Package pg is the `pg` kind of docs/design.md §5.1: one PostgreSQL
// cluster per lease, from the machine's packages, cloned from a
// content-keyed template cluster, stopped by INT, and its SysV ids reclaimed
// by verified identity after a KILL. The core imports none of it; the
// daemon composes it with the platform (docs/postgres.md).
package pg

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/edoski/lease/core"
)

// Toolchain is one packaged major, read from machine config's [pg.bin].
type Toolchain struct {
	Major   string            // "17"
	Bin     core.AbsPath      // postgres, initdb, psql and pg_isready
	Version string            // "17.11", from postgres --version
	Ext     map[string]string // extension name: default_version of its .control
}

// Probe reads one [pg.bin] entry: the server's version, which must be of
// that major, and every extension its share folder holds.
func Probe(major string, bin core.AbsPath) (Toolchain, error) {
	out, err := exec.Command(filepath.Join(string(bin), "postgres"), "--version").Output()
	if err != nil {
		return Toolchain{}, fmt.Errorf("pg %s: %s/postgres --version: %w", major, bin, err)
	}
	version := versionOf(string(out))
	if !strings.HasPrefix(version, major+".") {
		return Toolchain{}, fmt.Errorf("pg %s: %s/postgres is %q, not major %s", major, bin, strings.TrimSpace(string(out)), major)
	}
	// initdb --show prints its share path and exits, creating nothing; every
	// server package ships initdb, where pg_config is a dev package on Debian.
	show, err := exec.Command(filepath.Join(string(bin), "initdb"), "--show", "-D", "/nonexistent/lease-probe").CombinedOutput()
	share := ""
	for _, line := range strings.Split(string(show), "\n") {
		if v, ok := strings.CutPrefix(line, "share_path="); ok {
			share = v
		}
	}
	if err != nil || share == "" {
		return Toolchain{}, fmt.Errorf("pg %s: %s/initdb --show gives no share_path: %v", major, bin, err)
	}
	ext, err := extensions(filepath.Join(share, "extension"))
	if err != nil {
		return Toolchain{}, fmt.Errorf("pg %s: %w", major, err)
	}
	return Toolchain{Major: major, Bin: bin, Version: version, Ext: ext}, nil
}

// versionOf reads "postgres (PostgreSQL) 17.11 (Homebrew)" as "17.11".
func versionOf(s string) string {
	f := strings.Fields(s)
	if len(f) >= 3 && f[1] == "(PostgreSQL)" {
		return f[2]
	}
	return ""
}

// extensions reads each <name>.control's default_version.
func extensions(dir string) (map[string]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.control"))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		version := ""
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if ok && strings.TrimSpace(k) == "default_version" {
				version = strings.Trim(strings.TrimSpace(v), "'")
			}
		}
		f.Close()
		out[strings.TrimSuffix(filepath.Base(p), ".control")] = version
	}
	return out, nil
}
