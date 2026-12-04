package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

func TestParseSplitsFlagsTargetParamsAndArgs(t *testing.T) {
	p, err := parse([]string{"--max", "30", "--for=root", "sandbox", "name=s2", "--pg", "--api", "seed=1"}, map[string]bool{"for": true, "max": true})
	if err != nil {
		t.Fatal(err)
	}
	if p.flags["max"] != "30" || p.flags["for"] != "root" || p.target != "sandbox" || p.params["name"] != "s2" || p.params["seed"] != "1" || !slices.Equal(p.args, []string{"--pg", "--api"}) {
		t.Errorf("parse = %+v", p)
	}
	if _, err := parse([]string{"--pg", "sandbox"}, map[string]bool{}); err == nil {
		t.Error("an unknown flag before the target was accepted")
	}
}

func TestGitHeadReadsAWorktreesRef(t *testing.T) {
	dir := t.TempDir()
	common := filepath.Join(dir, "repo.git")
	wt := filepath.Join(common, "worktrees", "w")
	os.MkdirAll(filepath.Join(common, "refs", "heads"), 0o700)
	os.MkdirAll(wt, 0o700)
	os.WriteFile(filepath.Join(common, "refs", "heads", "dev"), []byte("abc123\n"), 0o600)
	os.WriteFile(filepath.Join(wt, "HEAD"), []byte("ref: refs/heads/dev\n"), 0o600)
	os.WriteFile(filepath.Join(wt, "commondir"), []byte("../..\n"), 0o600)
	co := filepath.Join(dir, "co")
	os.MkdirAll(co, 0o700)
	os.WriteFile(filepath.Join(co, ".git"), []byte("gitdir: "+wt+"\n"), 0o600)
	if h := gitHead(co); h != "abc123" {
		t.Errorf("gitHead = %q", h)
	}
	os.WriteFile(filepath.Join(wt, "HEAD"), []byte("def456\n"), 0o600)
	if h := gitHead(co); h != "def456" {
		t.Errorf("detached gitHead = %q", h)
	}
}

// READY= and LOAD= read as they did when the reply carried their text.
func TestReadyAndLoadText(t *testing.T) {
	l := &core.LoadStamp{Load1Milli: 9849, Cores: 12}
	if got := readyText(wire.Reply{Reused: true}); got != "reused" {
		t.Errorf("reused: %q", got)
	}
	if got := readyText(wire.Reply{ReadySeconds: 1.24}); got != "started 1.2s" {
		t.Errorf("started: %q", got)
	}
	if loadText(l) != "9.8/12" || loadAvg(l) != "9.8" || loadText(nil) != "" || loadAvg(nil) != "" {
		t.Errorf("load %q %q", loadText(l), loadAvg(l))
	}
}
