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
	"slices"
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

// ceiling is g that never looks for a repository above dir's parent.
func (g gitRun) ceiling(dir string) gitRun {
	return gitRun{env: append(slices.Clone(g.env), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))}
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
	mirror, unlock, err := g.mirror(ctx, root, s.Repo)
	if err != nil {
		return "", failed(core.KindJob, nil, "fetch %s: %v", s.Repo, err)
	}
	defer unlock() // held through the clone: no fetch or gc of the mirror moves its packs meanwhile
	clone := []string{"clone", "--quiet"}
	named := s.Ref == "" // a branch or tag the mirror has, or the default branch
	if !named {
		for _, ref := range []string{"refs/heads/" + s.Ref, "refs/tags/" + s.Ref} {
			if _, err := g.run(ctx, mirror, "rev-parse", "--verify", "--quiet", ref); err == nil {
				named = true
			}
		}
	}
	switch {
	case named && s.Ref != "":
		clone = append(clone, "--branch", s.Ref)
	case !named:
		clone = append(clone, "--no-checkout")
	}
	if _, err := g.run(ctx, "", append(clone, "--", mirror, ws)...); err != nil {
		return "", failed(core.KindJob, nil, "%v", err)
	}
	if _, err := g.run(ctx, ws, "remote", "set-url", "origin", s.Repo); err != nil {
		return "", failed(core.KindJob, nil, "%v", err)
	}
	if !named { // a commit: from the mirror if it has it, else fetched from the repo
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

// mirror is root's bare mirror of repo, made or fetched under its lock,
// which the caller releases once its clone is done: every checkout of a
// repo clones from it, so a second costs a fetch. Its HEAD follows the
// repo's default branch; its gc runs only here, under the lock.
func (g gitRun) mirror(ctx context.Context, root, repo string) (string, func(), error) {
	sum := sha256.Sum256([]byte(repo))
	dir := filepath.Join(root, ".mirrors")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	m := filepath.Join(dir, Base(repo)+"-"+hex.EncodeToString(sum[:5])+".git")
	unlock, err := lock(ctx, m+".lock")
	if err != nil {
		return "", nil, err
	}
	fail := func(err error) (string, func(), error) { unlock(); return "", nil, err }
	if _, err := os.Stat(filepath.Join(m, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		tmp := m + ".new"
		removeAll(tmp)
		if _, err := g.run(ctx, "", "clone", "--quiet", "--bare", "--", repo, tmp); err != nil {
			removeAll(tmp)
			return fail(err)
		}
		for _, kv := range [][2]string{{"remote.origin.fetch", "+refs/heads/*:refs/heads/*"}, {"gc.autoDetach", "false"}} {
			if _, err := g.run(ctx, tmp, "config", kv[0], kv[1]); err != nil {
				removeAll(tmp)
				return fail(err)
			}
		}
		if err := os.Rename(tmp, m); err != nil {
			return fail(err)
		}
		return m, unlock, nil
	}
	if _, err := g.run(ctx, m, "fetch", "--quiet", "--prune", "--tags", "origin"); err != nil {
		return fail(err)
	}
	if out, err := g.run(ctx, m, "ls-remote", "--symref", "origin", "HEAD"); err == nil {
		if ref, ok := strings.CutPrefix(strings.SplitN(out, "\t", 2)[0], "ref: "); ok && strings.HasPrefix(ref, "refs/heads/") {
			g.run(ctx, m, "symbolic-ref", "HEAD", ref)
		}
	}
	g.run(ctx, m, "gc", "--auto", "--quiet")
	return m, unlock, nil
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
// files git does not ignore, untracked log files aside, files hidden from
// status (assume-unchanged, skip-worktree), a stash, an operation in
// progress, linked worktrees, and commits of HEAD or a branch, in ws or any
// submodule, on no remote branch.
// start, the commit first checked out, came from the repo. It fetches
// first, bounded and without pruning, so a branch pushed from elsewhere
// counts as pushed and one deleted after its merge keeps its
// remote-tracking ref; then every local check runs. Any check git cannot
// answer is an error, which parks.
func (g gitRun) unsaved(ctx context.Context, ws, start string) ([]string, error) {
	g = g.ceiling(ws)
	top, err := g.run(ctx, ws, "rev-parse", "--show-toplevel")
	if err != nil {
		return []string{"not a git checkout any more: " + err.Error()}, nil
	}
	if real, _ := filepath.EvalSymlinks(ws); strings.TrimSpace(top) != real && strings.TrimSpace(top) != ws {
		return []string{"its repository is " + strings.TrimSpace(top) + ", not the checkout"}, nil
	}
	fetch, cancel := context.WithTimeout(ctx, time.Minute)
	g.run(fetch, ws, "fetch", "--quiet", "--all", "--no-prune") // best effort: unfetched, a branch pushed elsewhere reads unpushed, which parks
	cancel()

	var why []string
	st, err := g.run(ctx, ws, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range nonEmpty(st) {
		if len(l) <= 3 {
			continue
		}
		if name := l[3:]; !strings.HasPrefix(l, "?? ") || !onlyLogs(filepath.Join(ws, unquote(name))) {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		why = append(why, fmt.Sprintf("%d uncommitted: %s", len(names), list(names)))
	}
	ls, err := g.run(ctx, ws, "ls-files", "-v")
	if err != nil {
		return nil, err
	}
	var hidden []string
	for _, l := range nonEmpty(ls) {
		if len(l) > 2 && (l[0] == 'S' || l[0] >= 'a' && l[0] <= 'z') {
			hidden = append(hidden, l[2:])
		}
	}
	if len(hidden) > 0 {
		why = append(why, fmt.Sprintf("%d hidden from status (assume-unchanged or skip-worktree): %s", len(hidden), list(hidden)))
	}
	gitDir, err := g.run(ctx, ws, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	for _, name := range inProgress {
		switch _, err := os.Stat(filepath.Join(strings.TrimSpace(gitDir), name)); {
		case err == nil:
			why = append(why, name+" in progress")
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	wt, err := g.run(ctx, ws, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var linked []string
	for _, l := range nonEmpty(wt) {
		if p, ok := strings.CutPrefix(l, "worktree "); ok && p != strings.TrimSpace(top) {
			linked = append(linked, p)
		}
	}
	if len(linked) > 0 {
		why = append(why, "linked worktrees: "+list(linked))
	}
	lost, err := g.refs(ctx, ws, start)
	if err != nil {
		return nil, err
	}
	why = append(why, lost...)
	if _, err := os.Stat(filepath.Join(ws, ".gitmodules")); err == nil {
		subs, err := g.run(ctx, ws, "submodule", "foreach", "--quiet", "--recursive", "pwd")
		if err != nil {
			return nil, err
		}
		for _, sub := range nonEmpty(subs) {
			lost, err := g.ceiling(sub).refs(ctx, sub, "")
			if err != nil {
				return nil, err
			}
			rel, _ := filepath.Rel(ws, sub)
			for _, l := range lost {
				why = append(why, "submodule "+rel+": "+l)
			}
		}
	}
	return why, nil
}

// refs lists what the repository at dir holds in refs that no remote has:
// a stash, and commits of HEAD or a branch on no remote-tracking branch.
func (g gitRun) refs(ctx context.Context, dir, start string) ([]string, error) {
	var why []string
	stash, err := g.run(ctx, dir, "stash", "list")
	if err != nil {
		return nil, err
	}
	if n := len(nonEmpty(stash)); n > 0 {
		why = append(why, fmt.Sprintf("%d stashed", n))
	}
	heads, err := g.run(ctx, dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	refs := nonEmpty(heads)
	if _, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		refs = append(refs, "HEAD")
	} else if _, serr := g.run(ctx, dir, "symbolic-ref", "--quiet", "HEAD"); serr != nil || ctx.Err() != nil {
		return nil, fmt.Errorf("HEAD unreadable: %v", err) // not an unborn branch
	}
	not := []string{"--not", "--remotes"}
	if start != "" {
		not = append(not, start)
	}
	var ahead []string
	for _, ref := range refs {
		out, err := g.run(ctx, dir, append([]string{"rev-list", "--count", ref}, not...)...)
		if err != nil {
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

// unquote undoes the C-style quoting git status gives a path with unusual
// characters; a path it cannot read stays as written, which keeps it.
func unquote(p string) string {
	if q, err := strconv.Unquote(p); err == nil && strings.HasPrefix(p, `"`) {
		return q
	}
	return p
}
