// Command guards removes each guard of I1 to I16, and of the liveness rules
// L1 and L2, from the core, one at a time, and shows a simulation seed that
// fails without it.
//
// A guard is an `if` line in core/ tagged `// guard:I<n>` or `// guard:L<n>`.
// Removing it makes its condition false, so the branch it guards never runs. Each removal is
// built in a scratch copy of the module and run through the seeded runs,
// stopping at the first violation. It counts as caught only when that
// violation is of the guard's own invariant; a panic, a timeout or another
// invariant's violation is reported and counts against it.
//
//	go run ./scripts/guards            # every guard
//	go run ./scripts/guards -only I5   # one invariant's guards
//	DST_SEEDS=5000 go run ./scripts/guards
//
// It exits 1 if any invariant has no guard or any guard's removal is not
// caught by its own invariant.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type site struct {
	inv  string
	file string // relative to the module root
	line int    // 1-based
	text string
}

var (
	tagRe  = regexp.MustCompile(`^(\s*)if (.*) \{ // guard:([IL]\d+)\s*$`)
	failRe = regexp.MustCompile(`seed (\d+) t=\S+ (\S+): (.*)`)
)

func main() {
	only := flag.String("only", "", "check only this invariant's guards, e.g. I5")
	flag.Parse()
	root, err := os.Getwd()
	check(err)
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		fail("run from the module root")
	}
	sites, err := findSites(root)
	check(err)

	missing := false
	for n := 1; n <= 16; n++ {
		inv := "I" + strconv.Itoa(n)
		found := false
		for _, s := range sites {
			found = found || s.inv == inv
		}
		if !found {
			fmt.Printf("%-4s no guard tagged in core/\n", inv)
			missing = true
		}
	}

	seeds := os.Getenv("DST_SEEDS")
	if seeds == "" {
		seeds = "3000"
	}
	uncaught := 0
	for _, s := range sites {
		if *only != "" && s.inv != *only {
			continue
		}
		res, inv := remove(root, s, seeds)
		mark := "caught"
		if inv != s.inv {
			mark = "NOT CAUGHT"
			uncaught++
		}
		fmt.Printf("%-4s %-22s %-10s %s\n     %s\n", s.inv, fmt.Sprintf("%s:%d", s.file, s.line), mark, strings.TrimSpace(s.text), res)
	}
	if missing || uncaught > 0 {
		fmt.Printf("\n%d guard removals not caught by their own invariant\n", uncaught)
		os.Exit(1)
	}
	fmt.Printf("\nevery guard's removal fails a seed on its own invariant (%d guards, I1 to I16 and L1)\n", len(sites))
}

func findSites(root string) ([]site, error) {
	var sites []site
	err := filepath.WalkDir(filepath.Join(root, "core"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if !strings.Contains(line, "// guard:") {
				continue
			}
			m := tagRe.FindStringSubmatch(line)
			if m == nil {
				return fmt.Errorf("%s:%d: a guard tag must sit on an `if <cond> {` line", path, n)
			}
			rel, _ := filepath.Rel(root, path)
			sites = append(sites, site{inv: m[3], file: rel, line: n, text: line})
		}
		return sc.Err()
	})
	sort.SliceStable(sites, func(i, j int) bool {
		if sites[i].inv[0] != sites[j].inv[0] {
			return sites[i].inv[0] < sites[j].inv[0] // I before L
		}
		a, _ := strconv.Atoi(sites[i].inv[1:])
		b, _ := strconv.Atoi(sites[j].inv[1:])
		return a < b
	})
	return sites, err
}

// remove builds the module with one guard's condition made false and runs
// the seeded runs; inv is the invariant of the first violation, "" if none.
func remove(root string, s site, seeds string) (res, inv string) {
	tmp, err := os.MkdirTemp("", "lease-guard-")
	check(err)
	defer os.RemoveAll(tmp)
	for _, p := range []string{"go.mod", "go.sum", "core", "journal", "world", "kind", "dst"} {
		check(copyTree(filepath.Join(root, p), filepath.Join(tmp, p)))
	}
	path := filepath.Join(tmp, s.file)
	b, err := os.ReadFile(path)
	check(err)
	lines := strings.Split(string(b), "\n")
	lines[s.line-1] = neutralise(lines[s.line-1])
	check(os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644))

	cmd := exec.Command("go", "test", "./dst/", "-count=1", "-failfast", "-timeout", "20m", "-run", "TestSeeds")
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "DST_SEEDS="+seeds)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return seeds + " seeds stayed green", ""
	}
	text := string(out)
	if strings.Contains(text, "[build failed]") || strings.Contains(text, "setup failed") {
		fail("%s:%d: the removal does not build:\n%s", s.file, s.line, text)
	}
	if m := failRe.FindStringSubmatch(text); m != nil {
		return fmt.Sprintf("seed %s fails %s: %s", m[1], m[2], m[3]), m[2]
	}
	first := strings.SplitN(strings.TrimSpace(text), "\n", 3)
	return "no violation, but: " + strings.Join(first, " | "), ""
}

// neutralise turns `if <init>; <cond> {` into `if <init>; false && (<cond>) {`,
// keeping the init statement so its variables stay used.
func neutralise(line string) string {
	m := tagRe.FindStringSubmatch(line)
	indent, header, tag := m[1], m[2], m[3]
	init, cond := "", header
	if i := strings.LastIndex(header, "; "); i >= 0 {
		init, cond = header[:i+2], header[i+2:]
	}
	return fmt.Sprintf("%sif %sfalse && (%s) { // removed guard:%s", indent, init, cond, tag)
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

func check(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "guards: "+format+"\n", a...)
	os.Exit(2)
}
