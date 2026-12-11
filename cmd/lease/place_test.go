package main

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// Every word a placed run's ssh line carries comes back whole from the
// peer's shell.
func TestShqRoundTrips(t *testing.T) {
	for _, s := range []string{"", "plain", "a b", "it's", `"$HOME"`, "x;rm -rf /", "$(id)", "a\nb", "`id`", "*"} {
		out, err := exec.Command("sh", "-c", "printf %s "+shq(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q came back %q (%v)", s, out, err)
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@x", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The uncommitted state a checkout carries, tracked changes, binary ones
// included, and untracked files, arrives whole in a copy at its commit.
func TestTheUncommittedStateArrivesWhole(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	git(t, src, "init", "-q")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644)
	os.WriteFile(filepath.Join(src, "gone.txt"), []byte("x\n"), 0o644)
	os.WriteFile(filepath.Join(src, ".gitignore"), []byte("ignored/\n"), 0o644)
	git(t, src, "add", "-A")
	git(t, src, "commit", "-qm", "base")
	git(t, dst, "clone", "-q", src, ".")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\ntwo\n"), 0o644)
	os.Remove(filepath.Join(src, "gone.txt"))
	os.WriteFile(filepath.Join(src, "bin.dat"), []byte{0, 1, 2, 255}, 0o644)
	git(t, src, "add", "bin.dat")
	os.MkdirAll(filepath.Join(src, "new", "deep"), 0o755)
	os.WriteFile(filepath.Join(src, "new", "deep", "f.sh"), []byte("echo\n"), 0o755)
	os.Symlink("a.txt", filepath.Join(src, "link"))
	os.MkdirAll(filepath.Join(src, "ignored"), 0o755)
	os.WriteFile(filepath.Join(src, "ignored", "big"), []byte("no"), 0o644)
	b, err := dirtyTar(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := untar(b, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a.txt")); string(b) != "one\ntwo\n" {
		t.Fatalf("a tracked change: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "gone.txt")); err == nil {
		t.Fatal("a deleted file is still there")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "bin.dat")); !bytes.Equal(b, []byte{0, 1, 2, 255}) {
		t.Fatalf("a binary file added: %v", b)
	}
	if fi, err := os.Stat(filepath.Join(dst, "new", "deep", "f.sh")); err != nil || fi.Mode()&0o100 == 0 {
		t.Fatalf("an untracked script lost its mode: %v %v", fi, err)
	}
	if l, _ := os.Readlink(filepath.Join(dst, "link")); l != "a.txt" {
		t.Fatalf("an untracked symlink: %q", l)
	}
	if _, err := os.Stat(filepath.Join(dst, "ignored")); err == nil {
		t.Fatal("an ignored file travelled")
	}
}

// A file entry never lands outside the work folder: not by .., and not
// through a symlink the folder holds.
func TestUntarStaysInside(t *testing.T) {
	outside := t.TempDir()
	for _, name := range []string{"files/../escape", "files/via/escape", "other"} {
		work := t.TempDir()
		os.Symlink(outside, filepath.Join(work, "via"))
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 1})
		tw.Write([]byte("x"))
		tw.Close()
		if err := untar(buf.Bytes(), work); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if ents, _ := os.ReadDir(outside); len(ents) > 0 {
		t.Fatalf("a file escaped: %v", ents)
	}
}

// Only this machine's checkouts whose paths are gone are pruned.
func TestGoneIsThisMachinesMissingCheckouts(t *testing.T) {
	here := t.TempDir()
	got := gone(map[string]string{
		"r/live":    "me\t" + here,
		"r/gone":    "me\t" + filepath.Join(here, "removed"),
		"r/another": "other\t" + filepath.Join(here, "removed"),
	}, "me")
	if len(got) != 1 || got[0] != "r/gone" {
		t.Fatalf("%v", got)
	}
}

// prune keeps a work folder a run holds, and the inputs while one is left;
// it removes a repository's folder only once nothing holds it, no checkout
// is left in it, and nothing probed it in the last hour.
func TestPruneSparesWhatIsInUse(t *testing.T) {
	base := filepath.Join(t.TempDir(), "repo")
	for _, p := range []string{"w-k.0", "w-k.1", "in-k/content", "repo.git"} {
		os.MkdirAll(filepath.Join(base, p), 0o755)
	}
	os.WriteFile(filepath.Join(base, "w-k.origin"), []byte("me\t/x\n"), 0o644)
	held, ok := lock(filepath.Join(base, "w-k.0.lock"), unix.LOCK_EX)
	if !ok {
		t.Fatal("lock")
	}
	prune(base, "k", true)
	if _, err := os.Stat(filepath.Join(base, "w-k.0")); err != nil {
		t.Fatal("a held work folder was removed")
	}
	if _, err := os.Stat(filepath.Join(base, "w-k.1")); err == nil {
		t.Fatal("a free work folder was kept")
	}
	if _, err := os.Stat(filepath.Join(base, "in-k")); err != nil {
		t.Fatal("inputs were removed under a running run")
	}
	held.Close()
	os.WriteFile(filepath.Join(base, "used"), nil, 0o644)
	prune(base, "k", true)
	if _, err := os.Stat(filepath.Join(base, "in-k")); err == nil {
		t.Fatal("the inputs outlived the last folder")
	}
	if _, err := os.Stat(base); err != nil {
		t.Fatal("a repository probed just now was removed")
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(filepath.Join(base, "used"), old, old)
	shared, _ := lock(filepath.Join(base, "repo.lock"), unix.LOCK_SH)
	prune(base, "k", true)
	if _, err := os.Stat(base); err != nil {
		t.Fatal("a repository a run holds was removed")
	}
	shared.Close()
	prune(base, "k", true)
	if _, err := os.Stat(base); err == nil {
		t.Fatal("an unused repository was kept")
	}
}

// A prediction learns only from comparable runs: of its own repository's
// entry, ended with exit 0, started without waiting.
func TestEntryRunsLearnOnlyFromCleanRuns(t *testing.T) {
	root := t.TempDir()
	lines := strings.Join([]string{
		`{"op":"run","place":"r1/test","outcome":"ran","ran":90,"load":0.3,"waited":0.1,"exit":0}`,
		`{"op":"run","place":"r1/test","outcome":"ran","ran":3,"load":0.3,"waited":0.1,"exit":1}`,
		`{"op":"run","place":"r1/test","outcome":"ran","ran":40,"load":0.9,"waited":600,"exit":0}`,
		`{"op":"run","place":"r1/test","outcome":"ran","ran":5,"load":0.3,"waited":0}`,
		`{"op":"run","place":"r2/test","outcome":"ran","ran":7,"load":0.3,"waited":0,"exit":0}`,
		`{"op":"run","outcome":"ran","ran":1,"load":0.3,"exit":0}`,
	}, "\n") + "\n"
	os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(lines), 0o644)
	runs := entryRuns(root, "r1/test")
	if len(runs) != 1 || runs[0].Ran != 90 {
		t.Fatalf("%+v", runs)
	}
}

// A command two entries match takes the more specific one, whatever their
// names' order.
func TestTheMostSpecificEntryWins(t *testing.T) {
	es := []core.PlaceEntry{{Name: "a", Match: []string{"pnpm", "test"}}, {Name: "b", Match: []string{"pnpm", "-C", "studio", "test"}}}
	if e := entryFor(es, []string{"pnpm", "-C", "studio", "test"}); e == nil || e.Name != "b" {
		t.Fatalf("%+v", e)
	}
	if e := entryFor(es, []string{"pnpm", "test"}); e == nil || e.Name != "a" {
		t.Fatalf("%+v", e)
	}
	if e := entryFor(es, []string{"go", "test"}); e != nil {
		t.Fatalf("%+v", e)
	}
}

// This machine's [place.run] entries place a command only once work.json
// records it heavy, and a checkout's own entry for it wins. On 5 to 11 Dec
// `node --test` (8.7 cores) and `pnpm gate` (4.4) ran 19 hours on the Mac,
// declared nowhere, while OVH sat at load 3 of 24.
func TestThisMachinesEntriesPlaceHeavyWorkOnly(t *testing.T) {
	own := []core.PlaceEntry{{Name: "node-test", Match: []string{"node", "--test"}}}
	declared := []core.PlaceEntry{{Name: "suite", Match: []string{"node", "--test", "studio"}}}
	cmd := []string{"node", "--test", "a.test.mjs"}
	if e := entryOf(nil, own, cmd, 8.7); e == nil || e.Name != "node-test" {
		t.Fatalf("a heavy command: %+v", e)
	}
	if e := entryOf(nil, own, cmd, 1.2); e != nil {
		t.Fatalf("a light command placed: %+v", e)
	}
	if e := entryOf(nil, own, cmd, 0); e != nil {
		t.Fatalf("a command work.json has not seen placed: %+v", e)
	}
	if e := entryOf(declared, own, []string{"node", "--test", "studio"}, 0); e == nil || e.Name != "suite" {
		t.Fatalf("the checkout's entry: %+v", e)
	}
}

// A placed run sees the checkout's git state as a run here does: its
// branch and upstream, local branches, tags, and remote-tracking refs,
// origin/HEAD still naming the default branch, each checkout its own even
// when two share the peer's repository, and a branch deleted here gone
// there, a work folder from before (a worktree of the peer's repository)
// replaced, the commit a run uses held in the peer's repository against
// its gc, and a remote's token left here. On 11 Dec 2026 eve's gate, placed on OVH, died on `git merge-base
// origin/main HEAD` ("Not a valid object name origin/main"), which passed
// here.
func TestAPlacedRunSeesTheCheckoutsRefs(t *testing.T) {
	root := t.TempDir()
	up, here, other := filepath.Join(root, "up"), filepath.Join(root, "here"), filepath.Join(root, "other")
	base := filepath.Join(root, "peer", "repo")
	for _, d := range []string{up, here, other, base} {
		os.MkdirAll(d, 0o755)
	}
	commit := func(dir, msg string) {
		os.WriteFile(filepath.Join(dir, "f"), []byte(msg), 0o644)
		git(t, dir, "add", "f")
		git(t, dir, "commit", "-qm", msg)
	}
	git(t, up, "init", "-q", "-b", "main")
	commit(up, "one")
	git(t, up, "tag", "v1")
	git(t, up, "checkout", "-qb", "dev")
	commit(up, "two")
	git(t, other, "clone", "-q", up, ".") // origin/main at "one"
	git(t, up, "checkout", "-q", "main")
	commit(up, "three")
	git(t, up, "checkout", "-q", "dev")
	git(t, here, "clone", "-q", up, ".") // origin/main at "three"
	git(t, here, "checkout", "-qb", `fix/v1.2"q`, "--track", "origin/dev")
	commit(here, "four")
	git(t, here, "branch", "extra", "origin/main")
	git(t, here, "remote", "set-url", "origin", "https://x-access-token:secret@example.invalid/up.git")
	git(t, base, "init", "-q", "--bare", "repo.git")

	state := func(dir string) string {
		var out []string
		for _, args := range [][]string{
			{"for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/heads", "refs/remotes", "refs/tags"},
			{"symbolic-ref", "HEAD"},
			{"rev-parse", "HEAD", "@{upstream}"},
			{"symbolic-ref", "--short", "refs/remotes/origin/HEAD"},
			{"merge-base", "origin/main", "HEAD"},
		} {
			b, _ := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
			out = append(out, strings.TrimSpace(string(b)))
		}
		return strings.Join(out, "\n")
	}
	run := func(checkout, key string) string {
		t.Helper()
		sp := spec{Key: key}
		if err := readGit(checkout, &sp); err != nil {
			t.Fatal(err)
		}
		if err := push(checkout, filepath.Join(base, "repo.git"), key); err != nil {
			t.Fatal(err)
		}
		work := filepath.Join(base, "w-"+key+".0")
		if err := checkoutAt(base, work, sp); err != nil {
			t.Fatal(err)
		}
		if held := git(t, base, "--git-dir=repo.git", "rev-parse", "refs/place/"+key+"/work/w-"+key+".0"); held != sp.SHA {
			t.Fatalf("the peer's repository holds %s for the run, not %s", held, sp.SHA)
		}
		return work
	}
	work := run(here, "k1")
	if got, want := state(work), state(here); got != want {
		t.Fatalf("placed:\n%s\nhere:\n%s", got, want)
	}
	if url := git(t, work, "remote", "get-url", "origin"); url != "https://example.invalid/up.git" {
		t.Fatalf("the remote's url there: %s", url)
	}
	git(t, base, "--git-dir=repo.git", "worktree", "add", "-q", "--detach", "w-k2.0", git(t, work, "rev-parse", "HEAD"))
	otherWork := run(other, "k2")
	if got, want := state(otherWork), state(other); got != want {
		t.Fatalf("a second checkout of the repository, placed:\n%s\nhere:\n%s", got, want)
	}
	git(t, here, "branch", "-D", "extra")
	commit(here, "five")
	work = run(here, "k1")
	if got, want := state(work), state(here); got != want {
		t.Fatalf("placed again:\n%s\nhere:\n%s", got, want)
	}
	prune(base, "k2", false)
	if refs := git(t, base, "--git-dir=repo.git", "for-each-ref", "refs/place/"); strings.Contains(refs, "/k2/") || !strings.Contains(refs, "/k1/") {
		t.Fatalf("a gone checkout's refs, or another's, after prune:\n%s", refs)
	}
}
