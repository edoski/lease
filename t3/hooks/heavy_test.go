package hooks

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testHeavy is a user's heavy.toml, with tool names only.
func testHeavy(t *testing.T) Heavy {
	t.Helper()
	return loadString(t, `light = ["--help", "-version", "--dry"]
commands = [
  "go test", "*.test", "vitest", "npx vitest", "pnpm exec vitest", "pnpm test", "pnpm check",
  "ffmpeg", "node studio.mjs make", "studio make",
]`)
}

func loadString(t *testing.T, body string) Heavy {
	t.Helper()
	file := filepath.Join(t.TempDir(), "heavy.toml")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := LoadHeavy(file)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The repo's example loads, and matches what it says it does.
func TestHeavyExample(t *testing.T) {
	h, err := LoadHeavy("../../docs/heavy.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	for cmd, refused := range map[string]bool{
		"pnpm --filter web test": true, "pnpm build test": false, "./pkg.test": true,
		"/Applications/Chromium.app/Contents/MacOS/Chromium --headless": true, "npm run test:e2e": true,
		"ffmpeg -version": false,
	} {
		if got := deny(t, h, cmd) != ""; got != refused {
			t.Errorf("%q: refused=%v, want %v", cmd, got, refused)
		}
	}
}

func deny(t *testing.T, h Heavy, cmd string) string {
	t.Helper()
	out := HeavyGuard(bash(cmd, ""), h)
	if out.Specific == nil {
		return ""
	}
	if out.Specific.Decision != "deny" || out.Specific.Event != "PreToolUse" {
		t.Fatalf("%q: %+v", cmd, out.Specific)
	}
	return out.Specific.Reason
}

// The three bare runs that got past the written rule on 4 Dec 2026, as the
// agents typed them (paths and a script's name made neutral: lease names no
// project). Each is refused with its fix, and its lease run form passes.
func TestHeavyGuardPastMisses(t *testing.T) {
	h := testHeavy(t)
	for _, c := range []struct {
		name, bare, reason, wrapped string
	}{{
		name:    "a builder's bare simulation suite, the top process at load 136",
		bare:    `go test ./dst -run TestSeeds -count=1 -v 2>&1 | grep -v 'ld: warning' | grep -v '^=== RUN' | head -30`,
		reason:  "lease: refused: heavy work outside lease run: go test ./dst -run TestSeeds -count=1 -v; next: run `lease run -- go test ./dst -run TestSeeds -count=1 -v 2>&1 | grep -v 'ld: warning' | grep -v '^=== RUN' | head -30`; for a timing run, `lease run --quiet --` instead",
		wrapped: `lease run -- go test ./dst -run TestSeeds -count=1 -v 2>&1 | grep -v 'ld: warning' | grep -v '^=== RUN' | head -30`,
	}, {
		name:    "the same builder's seeded run behind a sed, with a variable prefix",
		bare:    "sed -i '' 's|\\tif drain { // guard:I20|\\tif false \\\\&\\\\& drain { // guard:I20|' core/admit.go && DST_SEEDS=2000 go test ./dst -run TestSeeds -count=1 2>&1 | grep -v 'ld: warning' | tail -4; sed -i '' 's|\\tif false \\\\&\\\\& drain { // guard:I20|\\tif drain { // guard:I20|' core/admit.go; git diff --stat core/admit.go",
		reason:  "next: run `sed -i '' 's|\\tif drain { // guard:I20|\\tif false \\\\&\\\\& drain { // guard:I20|' core/admit.go && DST_SEEDS=2000 lease run -- go test ./dst",
		wrapped: "sed -i '' 's|\\tif drain { // guard:I20|\\tif false \\\\&\\\\& drain { // guard:I20|' core/admit.go && DST_SEEDS=2000 lease run -- go test ./dst -run TestSeeds -count=1 2>&1 | grep -v 'ld: warning' | tail -4; sed -i '' 's|\\tif false \\\\&\\\\& drain { // guard:I20|\\tif drain { // guard:I20|' core/admit.go; git diff --stat core/admit.go",
	}, {
		name:    "bare vitest after a heredoc edit, behind cd and timeout",
		bare:    "python3 - <<'EOF'\np='src/a.ts'\ns=open(p).read()\ns=s.replace('''\"a\", \"b\")''', '''go test ./...''')\nopen(p,'w').write(s)\nEOF\ncd /w/packages/db && timeout 300 pnpm exec vitest run tests/a.test.ts tests/b.test.ts tests/c.test.ts 2>&1 | tail -40",
		reason:  "lease: refused: heavy work outside lease run: pnpm exec vitest run tests/a.test.ts tests/b.test.ts tests/c.test.ts; next: put `lease run --` before",
		wrapped: "python3 - <<'EOF'\np='src/a.ts'\ns=open(p).read()\ns=s.replace('''\"a\", \"b\")''', '''go test ./...''')\nopen(p,'w').write(s)\nEOF\ncd /w/packages/db && lease run -- timeout 300 pnpm exec vitest run tests/a.test.ts tests/b.test.ts tests/c.test.ts 2>&1 | tail -40",
	}, {
		name:    "bare vitest in a subshell",
		bare:    `SP=/tmp/s; (pnpm exec vitest run > $SP/server-unit.log 2>&1; echo "exit $?" >> $SP/server-unit.log) ; tail -15 $SP/server-unit.log`,
		reason:  "next: run `SP=/tmp/s; (lease run -- pnpm exec vitest run > $SP/server-unit.log 2>&1; echo",
		wrapped: `SP=/tmp/s; (lease run -- pnpm exec vitest run > $SP/server-unit.log 2>&1; echo "exit $?" >> $SP/server-unit.log) ; tail -15 $SP/server-unit.log`,
	}, {
		name:    "a builder pointing lease at a dummy root to skip a quiet wait",
		bare:    `mkdir -p ~/w/data/no-lease && echo 'export LEASE_ROOT=/Users/me/w/data/no-lease' >> ~/w/data/env.sh && cd ~/w/studio && source ../data/env.sh && (lease run --max 1800 -- env LEASE_ROOT=$LEASE_ROOT NO_GATE=1 node bin/studio.mjs make films/intro --retake --cut interactive --max 1 > ../runs/smoke.log 2>&1; echo EXIT $? >> ../runs/smoke.log) & sleep 60; grep -v "waiting for a quiet" ~/w/runs/smoke.log | tail -8`,
		reason:  "lease: refused: this command sets LEASE_ROOT, lease's own variable",
		wrapped: `cd ~/w/studio && (lease run --max 1800 -- env NO_GATE=1 node bin/studio.mjs make films/intro --retake --cut interactive --max 1 > ../runs/smoke.log 2>&1; echo EXIT $? >> ../runs/smoke.log) & sleep 60; grep -v "waiting for a quiet" ~/w/runs/smoke.log | tail -8`,
	}, {
		name:    "its second try, the root renamed in the file but set again on the command",
		bare:    `cd ~/w/data && sed -i '' 's/^export LEASE_ROOT=/export APP_LEASE_ROOT_WORKAROUND=/' env.sh && cat env.sh && cd ~/w/studio && source ../data/env.sh && (lease run --max 1800 -- env LEASE_ROOT=$APP_LEASE_ROOT_WORKAROUND NO_GATE=1 node bin/studio.mjs make films/intro --retake --cut interactive --max 1 > ../runs/smoke.log 2>&1; echo EXIT $? >> ../runs/smoke.log) & sleep 90`,
		reason:  "lease: refused: this command sets LEASE_ROOT, lease's own variable",
		wrapped: `cd ~/w/studio && (lease run --max 1800 -- env NO_GATE=1 node bin/studio.mjs make films/intro --retake --cut interactive --max 1 > ../runs/smoke.log 2>&1; echo EXIT $? >> ../runs/smoke.log) & sleep 90`,
	}} {
		got := deny(t, h, c.bare)
		if !strings.Contains(got, c.reason) {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.reason)
		}
		if got := deny(t, h, c.wrapped); got != "" {
			t.Errorf("%s: the wrapped form was refused: %s", c.name, got)
		}
	}
}

// lease run covers only the command it wraps, wherever the heavy command
// sits in the line's structure.
func TestHeavyGuardStructure(t *testing.T) {
	h := testHeavy(t)
	for _, c := range []struct {
		cmd     string
		refused bool
	}{
		{"go version && go test ./core/... -run XXX", true},
		{"lease run -- go version && go test ./core/... -run XXX", true},
		{"lease run -- sh -c 'go version && go test ./core/... -run XXX'", false},
		{"go version && lease run -- go test ./core/... -run XXX", false},
		{"lease run --quiet --max 3600 -- go test -bench . ./core", false},
		{"lease run test-db -- pnpm test", false},
		{"lease run go test ./...", false}, // no --: lease refuses it and runs nothing
		{"lease ls && go test ./...", true},
		{"echo start; lease run -- true; go test ./...", true},
		{"cd app && pnpm --filter web test", true},
		{"pnpm -C apps/server exec vitest run x.test.ts", true},
		{"timeout -s KILL 300 go test ./...", true},
		{"env -i PATH=/bin CGO_ENABLED=0 go test ./...", true},
		{"nice -n 10 nohup go test ./... &", true},
		{"time go test ./...", true},
		{"(cd x; go test ./...)", true},
		{"{ go test ./...; }", true},
		{"for p in a b; do go test ./$p; done", true},
		{"if true; then go test ./...; fi", true},
		{"bash -o pipefail -c 'go test ./... | tail'", true},
		{"bash -lc \"cd x && pnpm test\"", true},
		{"eval go test ./...", true},
		{"echo $(go test ./... | tail -1)", true},
		{"diff <(go test -json ./a) <(cat b)", true},
		{"echo `ffmpeg -i a.mov b.mp4`", true},
		{"find . -name '*_test.go' | xargs -n 1 go test", true},
		{"./dst.test -test.run TestSeeds", true},
		{"/tmp/b/pkg.test", true},
		{"go test -c -o dst.test ./dst && lease run -- ./dst.test", true},
		{"lease run -- go test -c -o dst.test ./dst && lease run -- ./dst.test", false},
		{"node bin/studio.mjs make film --cut x", true},
		{"node --max-old-space-size=8000 studio/bin/studio.mjs make film", true},
		{"studio make film", true},
		{"pnpm check", true},
		{"/Applications/Chromium.app/Contents/MacOS/Chromium --headless", false}, // not in this config
		{"cat > run.sh <<'EOF'\ngo test ./...\nEOF\nchmod +x run.sh", false},
		{"cat > run.sh <<'EOF'\ngo test ./...\nEOF\ngo test ./...", true},
		{"cat <<-EOF > x\n\tgo test\n\tEOF\nls", false},
		{"git commit -m \"$(cat <<'EOF'\nrun go test ./... (and don't forget)\nEOF\n)\"", false},
		{"command -v vitest", false},
		{"git commit -m \"$(cat <<'EOF'\nfix: don't stop at the heredoc\nEOF\n)\" && go test ./... 2>&1 | grep -v 'ld: warning'", true},
		{"git commit -m \"$(cat <<'EOF'\nthe guard's parser (it's no shell):\na) Ran `go test ./...`.\nEOF\n)\"", false},
		{"CGO_ENABLED=0 \\\n  go test ./...", true},
		{"cd x && \\\n  timeout 600 \\\n  go test ./...", true},
		{"bash <<'EOF'\ncd x\ngo test ./...\nEOF", true},
		{"bash <<< 'go test ./...'", true},
		{"bash --login -c 'go test ./...'", true},
		{"bash -c -- 'go test ./...'", true},
		{"bash run.sh <<'EOF'\ngo test ./...\nEOF", false}, // the body is run.sh's input
		{"lease run -- bash <<'EOF'\ngo test ./...\nEOF", false},
		{"lease exec box-a1b2c -- pnpm test", true}, // exec is not admitted
		{">log go test ./...", true},
		{"2> err.log go test ./...", true},
		{"echo '$(go test ./...)'", false},              // single quotes: no substitution
		{`echo "\$(go test ./...)"`, false},             // escaped
		{"echo \"`go test ./...`\"", true},              // backticks in double quotes run
		{"ssh box 'a=$(ffmpeg -i x -f null -)'", false}, // another machine's script
		{"ffmpeg -version", false},                      // a light word: it only asks
		{"pnpm -s check --help", false},
		{"node bin/studio.mjs make film --dry", false},
		{"pnpm -s studio make film --to test", false}, // test is make's value, not pnpm's script
		{"pnpm -r --filter web test", true},
		{"go vet ./... && go build ./...", false},
		{"node bin/studio.mjs status", false},
		{"ssh box 'go test ./...'", false}, // another machine's work
		{"docker exec c go test", false},
	} {
		if got := deny(t, h, c.cmd) != ""; got != c.refused {
			t.Errorf("%q: refused=%v, want %v", c.cmd, got, c.refused)
		}
	}
}

// A command that only reads never trips the guard, whatever it names.
func TestHeavyGuardPassesReaders(t *testing.T) {
	h := testHeavy(t)
	for _, cmd := range []string{
		`grep -rn "go test" .`,
		`rg 'pnpm exec vitest|ffmpeg' --glob '*.md'`,
		"cat go.test.log | tail",
		`git log --grep "go test" --oneline`,
		`git commit -m "ci: go test ./... in four jobs"`,
		`gh pr create --title "x" --body "Ran lease run -- go test ./..."`,
		`echo "go test ./..."`,
		"which ffmpeg vitest",
		"ls *.test",
		"jq -r '.cmd' x.jsonl | grep 'LEASE_ROOT='",
		`grep -n 'LEASE_ROOT=' config/*.go`,
		"echo $LEASE_ROOT",
		"unset LEASE_ROOT; lease ls",
		"env -u LEASE_ROOT lease ls",
		"export LEASE_OWNER='t3:thread/x/agent/a'; lease get pg",
		"LEASE_OWNER=me lease ls",
	} {
		if got := deny(t, h, cmd); got != "" {
			t.Errorf("%q: %s", cmd, got)
		}
	}
}

// The fixed line is one lease run can run: lease run execs a program, so it
// goes after exec, command and eval, and after a variable prefix.
func TestHeavyGuardFix(t *testing.T) {
	h := testHeavy(t)
	for cmd, fixed := range map[string]string{
		"exec go test ./...":           "exec lease run -- go test ./...",
		"eval go test ./...":           "eval lease run -- go test ./...",
		"command go test ./...":        "command lease run -- go test ./...",
		"A=1 B=2 go test ./x | tail":   "A=1 B=2 lease run -- go test ./x | tail",
		"timeout 9 go test && ls":      "lease run -- timeout 9 go test && ls",
		"sh -c 'go test' && go test":   "lease run -- sh -c 'go test' && lease run -- go test",
		"(cd x; go test ./...) | tail": "(cd x; lease run -- go test ./...) | tail",
	} {
		if got := deny(t, h, cmd); !strings.Contains(got, "next: run `"+fixed+"`;") {
			t.Errorf("%q: %q, want %q", cmd, got, fixed)
		} else if deny(t, h, fixed) != "" {
			t.Errorf("%q: its fix %q is refused", cmd, fixed)
		}
	}
}

func TestHeavyGuardLeaseEnv(t *testing.T) {
	h := testHeavy(t)
	for _, cmd := range []string{
		"LEASE_ROOT=/tmp/x lease run -- go test ./...",
		"export LEASE_ROOT=/tmp/x",
		"export A=1 LEASE_ROOT=/tmp/x; lease ls",
		"env LEASE_ROOT=/tmp/x lease ls",
		"lease run -- env LEASE_ROOT=/tmp/x node bin/studio.mjs make x",
		"sh -c 'LEASE_ROOT=/tmp/x lease ls'",
		"LEASE_FAULT_CTL=/tmp/f lease ls",
		"declare -x LEASE_UNIT_PREFIX=x",
	} {
		if got := deny(t, h, cmd); !strings.Contains(got, "sets LEASE_") {
			t.Errorf("%q: %q", cmd, got)
		}
	}
}

// `# lease:light <reason>` on the offending line lets it through; without
// a reason, or on another line, it does not.
func TestHeavyGuardLight(t *testing.T) {
	h := testHeavy(t)
	for _, c := range []struct {
		cmd    string
		passes bool
	}{
		{"ffmpeg -i a.mov b.mp4 # lease:light prints its version", true},
		{"go test ./x -run XXX -count=1 && echo ok # lease:light compiles one package, runs no test", true},
		{"LEASE_ROOT=/tmp/t lease setup --label t # lease:light a scratch install of lease itself", true},
		{"ffmpeg -i a.mov b.mp4 # lease:light", false},
		{"ffmpeg -i a.mov b.mp4 #lease:light   ", false},
		{"ffmpeg -i a.mov b.mp4 # lease: light reason", false},
		{"echo '# lease:light no' && ffmpeg -i a.mov b.mp4", false},
		{"ls # lease:light reason\nffmpeg -i a.mov b.mp4", false},
		{"ffmpeg -i a.mov b.mp4\nls # lease:light reason", false},
	} {
		got := deny(t, h, c.cmd)
		if (got == "") != c.passes {
			t.Errorf("%q: refused %q, want pass=%v", c.cmd, got, c.passes)
		}
	}
	if got := deny(t, h, "ffmpeg -i a.mov b.mp4 # lease:light"); !strings.Contains(got, "needs a reason") {
		t.Errorf("a bare lease:light is not named: %q", got)
	}
}

func TestLoadHeavy(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct{ body, err string }{
		{`commands = ["go test", "*.test"]`, ""},
		{`commands = ["go test && ls"]`, "not one command"},
		{`commands = ["[go"]`, "syntax error in pattern"},
		{`heavy = ["go test"]`, "unknown key heavy"},
		{`commands = "go test"`, "incompatible"},
	} {
		file := filepath.Join(dir, "heavy.toml")
		os.WriteFile(file, []byte(c.body), 0o600)
		_, err := LoadHeavy(file)
		if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: %v, want %q", c.body, err, c.err)
		}
	}
	if _, err := LoadHeavy(filepath.Join(dir, "missing.toml")); !os.IsNotExist(err) {
		t.Errorf("missing file: %v", err)
	}
}

// LeaseEnv names every variable lease's own binaries read, so a new one is
// guarded as soon as it is read.
func TestLeaseEnvComplete(t *testing.T) {
	read := regexp.MustCompile(`(?:Getenv|LookupEnv)\("(LEASE_[A-Z_]+)"\)`)
	var got []string
	err := filepath.WalkDir("../..", func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && (e.Name() == "scripts" || e.Name() == "docs" || e.Name() == "drivertest" || e.Name() == "t3" || strings.HasPrefix(e.Name(), ".")) && p != "../.." {
			return filepath.SkipDir
		}
		if e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "/cmd/lease-t3/") {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			for _, m := range read.FindAllStringSubmatch(sc.Text(), -1) {
				if m[1] != "LEASE_OWNER" && !slices.Contains(got, m[1]) {
					got = append(got, m[1])
				}
			}
		}
		return sc.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		if !slices.Contains(LeaseEnv, v) {
			t.Errorf("lease reads %s, which LeaseEnv does not guard", v)
		}
	}
	if len(got) == 0 {
		t.Fatal("found no variable lease reads: the scan is broken")
	}
}
