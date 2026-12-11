package workspace

import (
	"context"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/world"
)

// sh runs a git command in dir, failing the test on error.
func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// remote is a bare repo with main, a branch feat, a tag v1 and a commit
// that no ref names (dangling, reachable by sha only).
type remote struct {
	url, main, feat, tag string
}

func newRemote(t *testing.T) remote {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	base := t.TempDir()
	bare := filepath.Join(base, "proj.git")
	work := filepath.Join(base, "work")
	sh(t, base, "init", "--quiet", "--bare", "--initial-branch=main", bare)
	sh(t, base, "clone", "--quiet", bare, work)
	os.WriteFile(filepath.Join(work, "README"), []byte("hi\n"), 0o644)
	os.WriteFile(filepath.Join(work, ".gitignore"), []byte("out/\nnode_modules/\n"), 0o644)
	sh(t, work, "add", ".")
	sh(t, work, "commit", "--quiet", "-m", "one")
	sh(t, work, "tag", "v1")
	sh(t, work, "checkout", "--quiet", "-b", "feat")
	os.WriteFile(filepath.Join(work, "feat.txt"), []byte("feat\n"), 0o644)
	sh(t, work, "add", ".")
	sh(t, work, "commit", "--quiet", "-m", "feat")
	sh(t, work, "push", "--quiet", "origin", "main", "feat", "v1")
	return remote{url: bare, main: sh(t, work, "rev-parse", "main"), feat: sh(t, work, "rev-parse", "feat"), tag: "v1"}
}

func newKind(t *testing.T) Kind {
	t.Helper()
	return New(filepath.Join(t.TempDir(), "workspaces.noindex"), t.Logf)
}

// other is a second clone of the remote, which pushes as another machine would.
func other(t *testing.T, r remote) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "elsewhere")
	sh(t, "", "clone", "--quiet", r.url, dir)
	return dir
}

func lower(t *testing.T, k Kind, params map[string]any) []byte {
	t.Helper()
	l, rf := k.Lower(context.Background(), params, kind.Machine{Root: "/r", PATH: os.Getenv("PATH")})
	if rf != nil {
		t.Fatalf("Lower(%v): %v", params, rf)
	}
	return l.Plan.Steps[0].(core.Object).Spec
}

func start(t *testing.T, k Kind, params map[string]any) (core.Key, core.LeaseID, string) {
	t.Helper()
	key := core.NewKey(rand.IntN, func(c core.Key) bool { _, err := os.Lstat(k.dir(c)); return err == nil })
	id := core.LeaseID("proj-" + string(key))
	up, f := k.StartObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}, lower(t, k, params))
	if f != nil {
		t.Fatalf("StartObject: %v %v", f, f.Tail)
	}
	if !up.Running || up.H.Driver != KindName {
		t.Fatalf("up = %+v", up)
	}
	return key, id, up.Out["path"]
}

func TestLowerPlansOneFolderAndItsExports(t *testing.T) {
	k := newKind(t)
	l, rf := k.Lower(context.Background(), map[string]any{"repo": "git@github.com:acme/proj.git", "ref": "dev", "keep": "out/takes, notes.md"}, kind.Machine{Root: "/r"})
	if rf != nil {
		t.Fatal(rf)
	}
	if len(l.Plan.Steps) != 1 || l.Plan.Steps[0].(core.Object).Driver != KindName {
		t.Fatalf("steps = %+v", l.Plan.Steps)
	}
	var keys []string
	for _, e := range l.Plan.Exports {
		keys = append(keys, e.Key)
	}
	if !slices.Equal(keys, []string{"WORKSPACE", "WORKSPACE_KEEP"}) {
		t.Fatalf("exports = %v", keys)
	}
	if l.Asked["repo"] != "git@github.com:acme/proj.git" || l.Asked["ref"] != "dev" || l.Plan.Resolved["ref"] != "dev" {
		t.Fatalf("asked %v resolved %v", l.Asked, l.Plan.Resolved)
	}
	if n := k.DefaultName(map[string]any{"repo": "git@github.com:acme/proj.git"}); n != "proj" {
		t.Fatalf("DefaultName = %q", n)
	}
	for _, bad := range []map[string]any{
		{},
		{"repo": "relative/path"},
		{"repo": "--upload-pack=x"},
		{"repo": "/abs", "ref": "-x"},
		{"repo": "/abs", "ref": "a..b"},
		{"repo": "/abs", "keep": "../out"},
		{"repo": "/abs", "keep": "/etc"},
		{"repo": "/abs", "keep": ".git/config"},
		{"repo": "/abs", "depth": "1"},
	} {
		if _, rf := k.Lower(context.Background(), bad, kind.Machine{Root: "/r"}); rf == nil || rf.Class != core.ClassRefused {
			t.Errorf("Lower(%v) = %v, want refused", bad, rf)
		}
	}
}

func TestBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/acme/web-app.git": "web-app",
		"git@github.com:acme/proj":            "proj",
		"/Users/x/dev/repo/":                  "repo",
		"git@host:repo.git":                   "repo",
		"/":                                   "workspace",
	} {
		if got := Base(in); got != want {
			t.Errorf("Base(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestACheckoutOfEachRef(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	for ref, want := range map[string]string{"": r.main, "main": r.main, "feat": r.feat, "v1": r.main, r.feat: r.feat} {
		params := map[string]any{"repo": r.url}
		if ref != "" {
			params["ref"] = ref
		}
		_, _, ws := start(t, k, params)
		if got := sh(t, ws, "rev-parse", "HEAD"); got != want {
			t.Errorf("ref %q: HEAD %s, want %s", ref, got, want)
		}
		if got := sh(t, ws, "remote", "get-url", "origin"); got != r.url {
			t.Errorf("ref %q: origin %s, want the repo", ref, got)
		}
	}
	_, _, ws := start(t, k, map[string]any{"repo": r.url, "ref": "feat"})
	if b := sh(t, ws, "rev-parse", "--abbrev-ref", "HEAD"); b != "feat" {
		t.Errorf("a branch ref checks out the branch, got %s", b)
	}
	if strings.Contains(ws, "/.mirrors/") || filepath.Base(ws) != "proj" {
		t.Errorf("checkout at %s", ws)
	}
	if _, err := os.Stat(filepath.Join(k.Root, ".mirrors")); err != nil {
		t.Errorf("no mirror: %v", err)
	}
}

func TestAResumeLeavesTheCheckoutAsItIs(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, id, ws := start(t, k, map[string]any{"repo": r.url})
	os.WriteFile(filepath.Join(ws, "work.txt"), []byte("mine\n"), 0o644)
	up, f := k.StartObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}, lower(t, k, map[string]any{"repo": r.url}))
	if f != nil || up.Out["path"] != ws {
		t.Fatalf("resume: %v %+v", f, up)
	}
	if _, err := os.Stat(filepath.Join(ws, "work.txt")); err != nil {
		t.Fatalf("the resume lost work: %v", err)
	}
}

func TestAStartACrashCutIsMadeAgain(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, id, ws := start(t, k, map[string]any{"repo": r.url})
	m, _ := readMark(k.dir(key))
	m.Ready = false
	writeMark(k.dir(key), m)
	os.RemoveAll(filepath.Join(ws, "README"))
	if _, f := k.StartObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}, lower(t, k, map[string]any{"repo": r.url})); f != nil {
		t.Fatal(f)
	}
	if _, err := os.Stat(filepath.Join(ws, "README")); err != nil {
		t.Fatalf("not made again: %v", err)
	}
}

func TestAFailedStartLeavesNothing(t *testing.T) {
	k := newKind(t)
	key := core.Key("bbbbb")
	_, f := k.StartObject(context.Background(), key, core.LeaseMark{ID: "x-bbbbb", Step: Step}, lower(t, k, map[string]any{"repo": "/no/such/repo"}))
	if f == nil {
		t.Fatal("a start from no repo succeeded")
	}
	if _, err := os.Stat(k.dir(key)); !os.IsNotExist(err) {
		t.Fatalf("left %s: %v", k.dir(key), err)
	}
	r := newRemote(t)
	_, f = k.StartObject(context.Background(), key, core.LeaseMark{ID: "x-bbbbb", Step: Step}, lower(t, k, map[string]any{"repo": r.url, "ref": "nosuchref"}))
	if f == nil || !strings.Contains(f.Cause.Line, "nosuchref") {
		t.Fatalf("an unknown ref: %v", f)
	}
	if _, err := os.Stat(k.dir(key)); !os.IsNotExist(err) {
		t.Fatalf("left %s: %v", k.dir(key), err)
	}
}

// TestReapRemovesOnlyWhatNoRemoteLoses is the reaping rule: each case
// changes a fresh checkout, then removes its lease.
func TestReapRemovesOnlyWhatNoRemoteLoses(t *testing.T) {
	r := newRemote(t)
	cases := []struct {
		name   string
		params map[string]any
		change func(t *testing.T, ws, keepFile string)
		parked string // "" removed; else a word of PARKED's why
	}{
		{"untouched", nil, func(*testing.T, string, string) {}, ""},
		{"ignored output only", nil, func(t *testing.T, ws, _ string) {
			os.MkdirAll(filepath.Join(ws, "node_modules/x"), 0o755)
			os.WriteFile(filepath.Join(ws, "node_modules/x/i.js"), []byte("x"), 0o644)
		}, ""},
		{"a read-only folder", nil, func(t *testing.T, ws, _ string) {
			os.MkdirAll(filepath.Join(ws, "out/ro"), 0o755)
			os.WriteFile(filepath.Join(ws, "out/ro/f"), []byte("x"), 0o444)
			os.Chmod(filepath.Join(ws, "out/ro"), 0o555)
		}, ""},
		{"pushed commits", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "checkout", "--quiet", "-b", "pushed")
			sh(t, ws, "commit", "--quiet", "--allow-empty", "-m", "p")
			sh(t, ws, "push", "--quiet", "origin", "pushed")
		}, ""},
		{"a detached checkout of a commit", map[string]any{"ref": r.feat}, func(*testing.T, string, string) {}, ""},
		{"an untracked file", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, "new.txt"), []byte("x"), 0o644)
		}, "uncommitted"},
		{"a modified file", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, "README"), []byte("changed"), 0o644)
		}, "uncommitted"},
		{"a local commit", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "commit", "--quiet", "--allow-empty", "-m", "local")
		}, "commits on no remote branch: main (1)"},
		{"a commit on a detached HEAD", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "checkout", "--quiet", "--detach")
			sh(t, ws, "commit", "--quiet", "--allow-empty", "-m", "loose")
		}, "HEAD (1)"},
		{"a stash", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, "README"), []byte("changed"), 0o644)
			sh(t, ws, "stash", "--quiet")
		}, "1 stashed"},
		{"a kept path from get", map[string]any{"keep": "out/takes"}, func(t *testing.T, ws, _ string) {
			os.MkdirAll(filepath.Join(ws, "out/takes"), 0o755)
			os.WriteFile(filepath.Join(ws, "out/takes/a.mp4"), []byte("x"), 0o644)
		}, "kept: out/takes"},
		{"a kept glob added later", nil, func(t *testing.T, ws, keepFile string) {
			os.MkdirAll(filepath.Join(ws, "out"), 0o755)
			os.WriteFile(filepath.Join(ws, "out/master.mov"), []byte("x"), 0o644)
			os.WriteFile(keepFile, []byte("out/*.mov\n"), 0o644)
		}, "kept: out/master.mov"},
		{"a kept path that never appeared", map[string]any{"keep": "out/takes"}, func(*testing.T, string, string) {}, ""},
		{"a branch pushed from another clone", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "checkout", "--quiet", "-b", "shared")
			sh(t, ws, "commit", "--quiet", "--allow-empty", "-m", "s")
			el := other(t, r)
			sh(t, el, "fetch", "--quiet", ws, "shared:shared")
			sh(t, el, "push", "--quiet", "origin", "shared")
		}, ""},
		{"a kept path written absolute", nil, func(t *testing.T, ws, keepFile string) {
			os.MkdirAll(filepath.Join(ws, "out/takes"), 0o755)
			os.WriteFile(filepath.Join(ws, "out/takes/a.mp4"), []byte("x"), 0o644)
			os.WriteFile(keepFile, []byte(filepath.Join(ws, "out/takes")+"\n"), 0o644)
		}, "kept: out/takes"},
		{"a nested file kept by **", nil, func(t *testing.T, ws, keepFile string) {
			os.MkdirAll(filepath.Join(ws, "out/a/b"), 0o755)
			os.WriteFile(filepath.Join(ws, "out/a/b/m.mov"), []byte("x"), 0o644)
			os.WriteFile(keepFile, []byte("out/**/*.mov\n"), 0o644)
		}, "kept: out/a/b/m.mov"},
		{"a keep line outside the checkout", nil, func(t *testing.T, ws, keepFile string) {
			os.WriteFile(keepFile, []byte("../elsewhere\n"), 0o644)
		}, "keep lines not understood: ../elsewhere"},
		{"a keep line that is a bad pattern", nil, func(t *testing.T, ws, keepFile string) {
			os.WriteFile(keepFile, []byte("out/[\n"), 0o644)
		}, "keep lines not understood"},
		{"a clone beside the checkout", nil, func(t *testing.T, ws, _ string) {
			sh(t, "", "clone", "--quiet", r.url, filepath.Join(filepath.Dir(ws), "second"))
		}, "beside the checkout: second"},
		{"a linked worktree beside it", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "worktree", "add", "--quiet", "-b", "wt", filepath.Join(filepath.Dir(ws), "wt"))
		}, "beside the checkout: wt"},
		{"a linked worktree elsewhere", nil, func(t *testing.T, ws, _ string) {
			sh(t, ws, "worktree", "add", "--quiet", "--detach", filepath.Join(t.TempDir(), "wt"))
		}, "linked worktrees"},
		{"a file hidden from status", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, "README"), []byte("changed"), 0o644)
			sh(t, ws, "update-index", "--skip-worktree", "README")
		}, "hidden from status"},
		{"a merge in progress", nil, func(t *testing.T, ws, _ string) {
			gitDir := sh(t, ws, "rev-parse", "--absolute-git-dir")
			os.WriteFile(filepath.Join(gitDir, "MERGE_HEAD"), []byte(r.feat+"\n"), 0o644)
		}, "MERGE_HEAD in progress"},
		{"a broken repository", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, ".git", "HEAD"), []byte("garbage\n"), 0o644)
		}, "not a git checkout any more"},
		{"the checkout removed by its owner", nil, func(t *testing.T, ws, _ string) {
			os.RemoveAll(ws)
		}, ""},
		{"the checkout emptied by its owner of all but a log", nil, func(t *testing.T, ws, _ string) {
			os.RemoveAll(ws)
			os.MkdirAll(filepath.Join(ws, "a/b"), 0o755)
			os.WriteFile(filepath.Join(ws, "a/test.log"), []byte("ok"), 0o644)
		}, ""},
		{"logs, a folder of logs and an empty folder beside the checkout", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(filepath.Dir(ws), "run.log"), []byte("ok"), 0o644)
			os.WriteFile(filepath.Join(filepath.Dir(ws), "second.LOG"), []byte("ok"), 0o644)
			os.MkdirAll(filepath.Join(filepath.Dir(ws), "logs/empty"), 0o755)
			os.WriteFile(filepath.Join(filepath.Dir(ws), "logs/run.log"), []byte("ok"), 0o644)
			os.MkdirAll(filepath.Join(filepath.Dir(ws), "out/empty"), 0o755)
		}, ""},
		{"untracked logs inside the checkout", nil, func(t *testing.T, ws, _ string) {
			os.MkdirAll(filepath.Join(ws, "proof"), 0o755)
			os.WriteFile(filepath.Join(ws, "proof/run 1.log"), []byte("ok"), 0o644)
			os.WriteFile(filepath.Join(ws, "tést.log"), []byte("ok"), 0o644)
		}, ""},
		{"a log beside the checkout and a note", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(filepath.Dir(ws), "run.log"), []byte("ok"), 0o644)
			os.WriteFile(filepath.Join(filepath.Dir(ws), "notes.txt"), []byte("x"), 0o644)
		}, "beside the checkout: notes.txt"},
		{"a folder of logs and a take beside the checkout", nil, func(t *testing.T, ws, _ string) {
			os.MkdirAll(filepath.Join(filepath.Dir(ws), "out"), 0o755)
			os.WriteFile(filepath.Join(filepath.Dir(ws), "out/run.log"), []byte("ok"), 0o644)
			os.WriteFile(filepath.Join(filepath.Dir(ws), "out/take.mp4"), []byte("x"), 0o644)
		}, "beside the checkout: out"},
		{"a committed log changed", nil, func(t *testing.T, ws, _ string) {
			os.WriteFile(filepath.Join(ws, "tracked.log"), []byte("x"), 0o644)
			sh(t, ws, "add", "tracked.log")
			sh(t, ws, "commit", "--quiet", "-m", "log")
			sh(t, ws, "push", "--quiet", "origin", "HEAD:logged")
			os.WriteFile(filepath.Join(ws, "tracked.log"), []byte("y"), 0o644)
		}, "uncommitted: tracked.log"},
		{"a kept log", nil, func(t *testing.T, ws, keepFile string) {
			os.WriteFile(filepath.Join(ws, "proof.log"), []byte("ok"), 0o644)
			os.WriteFile(keepFile, []byte("proof.log\n"), 0o644)
		}, "kept: proof.log"},
		{"a link named like a log", nil, func(t *testing.T, ws, _ string) {
			os.Symlink("/etc/hosts", filepath.Join(ws, "hosts.log"))
		}, "uncommitted: hosts.log"},
	}
	k := newKind(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			params := map[string]any{"repo": r.url}
			for key, v := range c.params {
				params[key] = v
			}
			key, id, ws := start(t, k, params)
			c.change(t, ws, filepath.Join(k.dir(key), keepFile))
			if err := k.DestroyObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(k.dir(key)); !os.IsNotExist(err) {
				t.Fatalf("the lease's folder is still there: %v", err)
			}
			parked, _ := ParkedIn(k.Root)
			var mine *Parked
			for i := range parked {
				if parked[i].ID == string(id) {
					mine = &parked[i]
				}
			}
			switch {
			case c.parked == "" && mine != nil:
				t.Fatalf("parked: %v", mine.Why)
			case c.parked != "" && mine == nil:
				t.Fatalf("removed; want parked for %q", c.parked)
			case c.parked != "" && !strings.Contains(strings.Join(mine.Why, "; "), c.parked):
				t.Fatalf("parked for %v, want %q", mine.Why, c.parked)
			case mine != nil:
				if _, err := os.Stat(filepath.Join(mine.Path, "proj", ".git")); err != nil {
					t.Fatalf("the parked checkout is not whole: %v", err)
				}
			}
			if ents, _ := os.ReadDir(filepath.Join(k.Root, trashDir)); len(ents) > 0 {
				t.Fatalf("left in the trash: %v", ents)
			}
		})
	}
}

func TestReapTouchesOnlyItsOwnLease(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, _, ws := start(t, k, map[string]any{"repo": r.url})
	if err := k.DestroyLease(context.Background(), key, "other-"+core.LeaseID(key)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws); err != nil {
		t.Fatalf("another lease's removal took it: %v", err)
	}
	if err := k.DestroyLease(context.Background(), "zzzzz", "none-zzzzz"); err != nil {
		t.Fatalf("a lease with no folder: %v", err)
	}
}

func TestLeftoversNameEveryMarkedCheckout(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, _, _ := start(t, k, map[string]any{"repo": r.url})
	os.MkdirAll(filepath.Join(k.Root, "ccccc"), 0o755) // no mark: not a lease's
	out, err := k.Leftovers(context.Background(), world.Leftovers{Leases: map[core.Key][]string{"ddddd": {"web"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Leases[key], []string{Step}) || !slices.Equal(out.Leases["ddddd"], []string{"web"}) {
		t.Fatalf("leftovers = %v", out.Leases)
	}
	if _, ok := out.Leases["ccccc"]; ok {
		t.Fatal("an unmarked folder counts")
	}
}

func TestTheKindIsInertAndNamed(t *testing.T) {
	reg, err := kind.New(newKind(t))
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Inert(KindName) {
		t.Fatal("not inert")
	}
	if n := reg.DefaultName(KindName, map[string]any{"repo": "https://x/y/web-app.git"}); n != "web-app" {
		t.Fatalf("name %q", n)
	}
}

func TestAProcessInsideParks(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, id, ws := start(t, k, map[string]any{"repo": r.url})
	cmd := exec.Command("sleep", "30")
	cmd.Dir = ws
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	if err := k.DestroyObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}); err != nil {
		t.Fatal(err)
	}
	parked, _ := ParkedIn(k.Root)
	if len(parked) != 1 || !strings.Contains(strings.Join(parked[0].Why, ";"), "in use by sleep") {
		t.Fatalf("parked = %+v", parked)
	}
}

func TestNoGitParks(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key, id, _ := start(t, k, map[string]any{"repo": r.url})
	m, _ := readMark(k.dir(key))
	m.PATH = t.TempDir() // no git on it
	writeMark(k.dir(key), m)
	t.Setenv("PATH", m.PATH)
	if err := k.DestroyObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}); err != nil {
		t.Fatal(err)
	}
	if parked, _ := ParkedIn(k.Root); len(parked) != 1 {
		t.Fatalf("removed with no git to check it: %+v", parked)
	}
}

func TestASubmoduleCommitNoRemoteHasParks(t *testing.T) {
	r := newRemote(t)
	sub := newRemote(t)
	el := other(t, r)
	sh(t, el, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", sub.url, "lib")
	sh(t, el, "commit", "--quiet", "-m", "sub")
	sh(t, el, "push", "--quiet", "origin", "main")
	k := newKind(t)
	key, id, ws := start(t, k, map[string]any{"repo": r.url})
	sh(t, ws, "-c", "protocol.file.allow=always", "submodule", "update", "--quiet", "--init")
	lib := filepath.Join(ws, "lib")
	sh(t, lib, "checkout", "--quiet", "-b", "local")
	sh(t, lib, "commit", "--quiet", "--allow-empty", "-m", "only here")
	sh(t, ws, "commit", "--quiet", "-am", "bump")
	sh(t, ws, "push", "--quiet", "origin", "main")
	if err := k.DestroyObject(context.Background(), key, core.LeaseMark{ID: id, Step: Step}); err != nil {
		t.Fatal(err)
	}
	parked, _ := ParkedIn(k.Root)
	if len(parked) != 1 || !strings.Contains(strings.Join(parked[0].Why, ";"), "submodule lib: commits on no remote branch") {
		t.Fatalf("parked = %+v", parked)
	}
}

func TestAStartLeavesAFolderNoLeaseMade(t *testing.T) {
	r := newRemote(t)
	k := newKind(t)
	key := core.Key("eeeee")
	os.MkdirAll(filepath.Join(k.dir(key), "x"), 0o755)
	if _, f := k.StartObject(context.Background(), key, core.LeaseMark{ID: "p-eeeee", Step: Step}, lower(t, k, map[string]any{"repo": r.url})); f == nil {
		t.Fatal("a start took a folder no lease made")
	}
	if _, err := os.Stat(filepath.Join(k.dir(key), "x")); err != nil {
		t.Fatalf("the folder was touched: %v", err)
	}
}
