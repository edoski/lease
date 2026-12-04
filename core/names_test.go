package core

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// project matches a project's name as a whole word, in any case. lease is
// project-agnostic (AGENTS.md): no project's name belongs in its code or in
// the skill agents read.
var project = regexp.MustCompile(`(?i)\b(daedalus|academy|amoreg|eve|gtm)\b`)

// namedBefore is how many lines of each file named a project on 4 Dec
// 2026, when this check came: the real-OS suite's legs and the fsync bench
// that run a project's recipe, three comments that cite where a finding
// came from, and the skill's table of the projects' recipes. It only
// shrinks: a new line naming a project fails, and so does a count left
// higher than the file now needs.
var namedBefore = map[string]int{
	"cmd/lease/doctor_darwin.go":                1,
	"docs/research/proofs/tools/p1-mac/main.go": 1,
	"dst/exec.go":                1,
	"scripts/fsyncbench/main.go": 4,
	"scripts/l8check/main.go":    29,
	"skill/SKILL.md":             6,
}

// TestNoProjectNames scans every non-test Go source and skill/SKILL.md for
// a project's name.
func TestNoProjectNames(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	scan := func(rel string) {
		f, err := os.Open(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for n := 1; sc.Scan(); n++ {
			if project.MatchString(sc.Text()) {
				got[rel] = append(got[rel], strings.TrimSpace(sc.Text()))
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
	}
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && (e.Name() == ".git" || e.Name() == "testdata") {
			return filepath.SkipDir
		}
		if !e.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			rel, _ := filepath.Rel(root, p)
			scan(filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	scan("skill/SKILL.md")
	for rel, lines := range got {
		if len(lines) > namedBefore[rel] {
			t.Errorf("%s names a project in %d lines, %d allowed; lease is project-agnostic (AGENTS.md): say it generically\n  %s", rel, len(lines), namedBefore[rel], strings.Join(lines, "\n  "))
		}
	}
	for rel, n := range namedBefore {
		if len(got[rel]) < n {
			t.Errorf("%s now names a project in %d lines: lower namedBefore[%q] to %d", rel, len(got[rel]), rel, len(got[rel]))
		}
	}
}
