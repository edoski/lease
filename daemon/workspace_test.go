package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edoski/lease/kinds/workspace"
	"github.com/edoski/lease/wire"
)

// A workspace lease, whole through the daemon: named after its repo, ready
// with its checkout, no bar to the idle exit, kept up across a restart, and
// parked, never deleted, by an rm that would lose an uncommitted file; a
// clean one is removed.
func TestAWorkspaceIsParkedNotLostAndKeepsNoDaemonAlive(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "proj.git")
	for _, args := range [][]string{{"init", "--quiet", "--bare", "--initial-branch=main", repo}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	work := filepath.Join(t.TempDir(), "w")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("", "clone", "--quiet", repo, work)
	os.WriteFile(filepath.Join(work, "README"), []byte("x\n"), 0o644)
	git(work, "add", ".")
	git(work, "commit", "--quiet", "-m", "one")
	git(work, "push", "--quiet", "origin", "main")

	r := newRig(t)
	path := "/usr/bin:/bin"
	if p, err := exec.LookPath("git"); err == nil {
		path = filepath.Dir(p) + ":" + path
	}
	get := func(name string) wire.Reply {
		ctx := r.ctx()
		ctx.PATH = path
		ps := map[string]string{"repo": repo}
		if name != "" {
			ps["name"] = name
		}
		return r.ok(r.do(wire.Request{Op: wire.OpGet, Owner: r.owner, Target: "workspace", Params: ps, Ctx: ctx}), "get workspace")
	}
	dirty := get("")
	if !strings.HasPrefix(dirty.Lease, "proj-") {
		t.Fatalf("lease %s, want it named after the repo", dirty.Lease)
	}
	ws := exportOf(dirty, "WORKSPACE")
	if _, err := os.Stat(filepath.Join(ws, "README")); err != nil {
		t.Fatalf("WORKSPACE=%s: %v", ws, err)
	}
	os.WriteFile(filepath.Join(ws, "mine.txt"), []byte("unsaved\n"), 0o644)
	clean := get("second")
	r.close() // fails unless the daemon exits with both ready

	r.start()
	if again := get(""); exportOf(again, "WORKSPACE") != ws || !again.Reused {
		t.Fatalf("after a restart: %+v", again)
	}
	r.ok(r.verb(wire.OpRm, dirty.Lease), "rm")
	r.ok(r.verb(wire.OpRm, clean.Lease), "rm")
	if _, err := os.Stat(exportOf(clean, "WORKSPACE")); !os.IsNotExist(err) {
		t.Fatalf("the clean checkout is still there: %v", err)
	}
	parked, err := workspace.ParkedIn(filepath.Join(string(r.root), "workspaces.noindex"))
	if err != nil || len(parked) != 1 || parked[0].ID != dirty.Lease || !strings.Contains(strings.Join(parked[0].Why, ";"), "mine.txt") {
		t.Fatalf("parked = %+v, %v", parked, err)
	}
	if b, err := os.ReadFile(filepath.Join(parked[0].Path, "proj", "mine.txt")); err != nil || string(b) != "unsaved\n" {
		t.Fatalf("the unsaved file: %q %v", b, err)
	}
	r.close()
}
