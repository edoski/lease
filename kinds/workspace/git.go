package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// gitRun runs git with the caller's PATH, never prompting.
type gitRun struct{ env []string }

func (k Kind) git(path string) gitRun {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		switch {
		case name == "PATH" && path != "", name == "LC_ALL", strings.HasPrefix(name, "GIT_"):
		default:
			env = append(env, e)
		}
	}
	if path != "" {
		env = append(env, "PATH="+path)
	}
	return gitRun{env: env}
}

// run is one git command in dir ("" for none); its error carries git's
// last line.
func (g gitRun) run(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, g.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		last := strings.TrimSpace(errb.String())
		if i := strings.LastIndexByte(last, '\n'); i >= 0 {
			last = last[i+1:]
		}
		if last == "" {
			last = err.Error()
		}
		return out.String(), fmt.Errorf("git %s: %s", args[0], last)
	}
	return out.String(), nil
}

// checkout makes ws: the repo's mirror fetched, cloned from with hardlinked
// objects, origin set back to the repo, ref checked out. It returns the
// commit it checked out.
func (g gitRun) checkout(ctx context.Context, root string, s Spec, ws string) (string, *kind.Failed) {
	mirror, err := g.mirror(ctx, root, s.Repo)
	if err != nil {
		return "", failed(core.KindJob, nil, "fetch %s: %v", s.Repo, err)
	}
	clone := []string{"clone", "--quiet"}
	known := s.Ref == ""
	if !known {
		for _, ref := range []string{"refs/heads/" + s.Ref, "refs/tags/" + s.Ref} {
			if _, err := g.run(ctx, mirror, "rev-parse", "--verify", "--quiet", ref); err == nil {
				known = true
			}
		}
	}
	switch {
	case known && s.Ref != "":
		clone = append(clone, "--branch", s.Ref)
	case !known:
		clone = append(clone, "--no-checkout")
	}
	if _, err := g.run(ctx, "", append(clone, "--", mirror, ws)...); err != nil {
		return "", failed(core.KindJob, nil, "%v", err)
	}
	if _, err := g.run(ctx, ws, "remote", "set-url", "origin", s.Repo); err != nil {
		return "", failed(core.KindJob, nil, "%v", err)
	}
	if !known { // a commit: from the mirror if it has it, else fetched from the repo
		target := s.Ref
		if _, err := g.run(ctx, ws, "rev-parse", "--verify", "--quiet", s.Ref+"^{commit}"); err != nil {
			if _, err := g.run(ctx, ws, "fetch", "--quiet", "origin", s.Ref); err != nil {
				return "", failed(core.KindJob, nil, "ref %s is no branch, tag or commit of %s: %v", s.Ref, s.Repo, err)
			}
			target = "FETCH_HEAD"
		}
		if _, err := g.run(ctx, ws, "checkout", "--quiet", "--detach", target); err != nil {
			return "", failed(core.KindJob, nil, "%v", err)
		}
	}
	head, err := g.run(ctx, ws, "rev-parse", "HEAD")
	if err != nil {
		return "", failed(core.KindJob, nil, "%v", err)
	}
	return strings.TrimSpace(head), nil
}

// mirror is root's bare mirror of repo, made or fetched under its lock:
// every checkout of a repo clones from it, so a second costs a fetch.
func (g gitRun) mirror(ctx context.Context, root, repo string) (string, error) {
	sum := sha256.Sum256([]byte(repo))
	dir := filepath.Join(root, ".mirrors")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	m := filepath.Join(dir, Base(repo)+"-"+hex.EncodeToString(sum[:5])+".git")
	unlock, err := lock(ctx, m+".lock")
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Stat(filepath.Join(m, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		tmp := m + ".new"
		removeAll(tmp)
		if _, err := g.run(ctx, "", "clone", "--quiet", "--bare", "--", repo, tmp); err != nil {
			removeAll(tmp)
			return "", err
		}
		if _, err := g.run(ctx, tmp, "config", "remote.origin.fetch", "+refs/heads/*:refs/heads/*"); err != nil {
			removeAll(tmp)
			return "", err
		}
		return m, os.Rename(tmp, m)
	}
	_, err = g.run(ctx, m, "fetch", "--quiet", "--prune", "--tags", "origin")
	return m, err
}

// lock takes an exclusive flock on path, waiting until ctx ends.
func lock(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("waiting for %s: %v", path, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// inProgress are the git-dir entries of an operation not finished.
var inProgress = []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"}

// unsaved lists what ws holds that no remote has: uncommitted or untracked
// files git does not ignore, a stash, an operation in progress, and commits
// of HEAD or a branch on no remote branch. start, the commit first checked
// out, came from the repo. It first fetches, bounded and without pruning,
// so a branch pushed from elsewhere counts as pushed; a branch deleted on
// the remote after its merge keeps its remote-tracking ref.
func (g gitRun) unsaved(ctx context.Context, ws, start string) ([]string, error) {
	gitDir, err := g.run(ctx, ws, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return []string{"not a git checkout any more"}, nil
	}
	gitDir = strings.TrimSpace(gitDir)
	var why []string
	st, err := g.run(ctx, ws, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	if lines := nonEmpty(st); len(lines) > 0 {
		var names []string
		for _, l := range lines {
			if len(l) > 3 {
				names = append(names, l[3:])
			}
		}
		why = append(why, fmt.Sprintf("%d uncommitted: %s", len(lines), list(names)))
	}
	if _, err := g.run(ctx, ws, "rev-parse", "--verify", "--quiet", "refs/stash"); err == nil {
		n, _ := g.run(ctx, ws, "stash", "list")
		why = append(why, fmt.Sprintf("%d stashed", len(nonEmpty(n))))
	}
	for _, name := range inProgress {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			why = append(why, name+" in progress")
		}
	}
	fetch, cancel := context.WithTimeout(ctx, time.Minute)
	g.run(fetch, ws, "fetch", "--quiet", "--all", "--no-prune") // best effort: unfetched, a pushed branch may read unpushed, which parks
	cancel()
	refs, err := g.run(ctx, ws, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	not := []string{"--not", "--remotes"}
	if start != "" {
		not = append(not, start)
	}
	var ahead []string
	for _, ref := range append(nonEmpty(refs), "HEAD") {
		out, err := g.run(ctx, ws, append([]string{"rev-list", "--count", ref}, not...)...)
		if err != nil {
			if ref == "HEAD" { // an unborn branch: nothing committed
				continue
			}
			return nil, err
		}
		if n, _ := strconv.Atoi(strings.TrimSpace(out)); n > 0 {
			ahead = append(ahead, fmt.Sprintf("%s (%d)", ref, n))
		}
	}
	if len(ahead) > 0 {
		why = append(why, "commits on no remote branch: "+list(ahead))
	}
	return why, nil
}

func nonEmpty(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}
