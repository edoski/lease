package main

// The peer's half of placement (docs/placement.md): `lease place-probe`,
// and `lease run --placed`'s preparation and watchdog.

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// placeProbe is `lease place-probe <base64 probeIn>`: this machine's half
// of a decision, as one JSON line. With a repository named, it makes its
// folder and bare repo, marks it used, and makes the inputs' folders.
func placeProbe(args []string) int {
	var in probeIn
	b, err := base64.StdEncoding.DecodeString(strings.Join(args, ""))
	if err != nil || json.Unmarshal(b, &in) != nil {
		refused("bad params", "lease place-probe <base64 JSON>")
	}
	c := newClient()
	m := c.machine(in.Entry, in.Tools, c.cfg.Place.Path)
	if m.Err != "" {
		refused(m.Err, "lease doctor")
	}
	dir := placementDir(c.root)
	out := probeOut{State: m.State, Tools: m.Tools, Runs: m.Runs, Dir: dir, Origins: map[string]string{}}
	if in.Repo != "" {
		if !oneName(in.Repo) || !oneName(in.Key) {
			refused("bad params: repo and key are names", "")
		}
		base := filepath.Join(dir, in.Repo)
		if _, err := os.Stat(filepath.Join(base, "repo.git")); err != nil {
			if out, err := exec.Command("git", "init", "-q", "--bare", filepath.Join(base, "repo.git")).CombinedOutput(); err != nil {
				refused("git init: "+firstLine(string(out)), "")
			}
		}
		os.WriteFile(filepath.Join(base, "used"), nil, 0o644) // its mtime keeps prune off a repository about to be pushed
		for _, w := range in.With {
			if filepath.IsLocal(w) {
				os.MkdirAll(filepath.Join(base, "in-"+in.Key, filepath.Dir(w)), 0o755)
			}
		}
	}
	origins, _ := filepath.Glob(filepath.Join(dir, "*", "w-*.origin"))
	for _, o := range origins {
		if b, err := os.ReadFile(o); err == nil {
			k := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(o), "w-"), ".origin")
			out.Origins[filepath.Base(filepath.Dir(o))+"/"+k] = strings.TrimSpace(string(b))
		}
	}
	printJSON(out)
	return 0
}

// placedRun is `lease run --placed`'s: what it runs, where, and what it
// keeps for the placing machine to fetch.
type placedRun struct {
	sp     spec
	entry  string
	cmd    []string
	out    string // where the artefacts go, under the repository's folder
	work   string // the work folder: the checkout's copy
	unlock []*os.File
	unreg  func()
}

// placed prepares a placed run before its call opens: it reads the
// uncommitted state off stdin, takes a free work folder of the checkout
// (each locked for the run's life, and the repository shared-locked
// against prune), makes it the pushed commit plus that state, links the
// inputs, puts [place] path before PATH, and moves into the caller's
// folder.
func placed(c *client, arg string, cmd []string) *placedRun {
	var sp spec
	b, err := base64.StdEncoding.DecodeString(arg)
	if err != nil || json.Unmarshal(b, &sp) != nil || !oneName(sp.Repo) || !oneName(sp.Key) || !oneName(sp.Out) || sp.SHA == "" || !filepath.IsLocal(sp.Dir) {
		refused("bad params: --placed takes the placing CLI's spec", "")
	}
	fail := func(what string, err error) { refuse(placeRefusal(what + ": " + err.Error())) }
	var n [8]byte
	if _, err := io.ReadFull(os.Stdin, n[:]); err != nil {
		fail("reading the uncommitted state", err)
	}
	size := binary.BigEndian.Uint64(n[:])
	if size > maxDirty {
		fail("reading the uncommitted state", fmt.Errorf("%d bytes", size))
	}
	dirty := make([]byte, size)
	if _, err := io.ReadFull(os.Stdin, dirty); err != nil {
		fail("reading the uncommitted state", err)
	}
	dir := placementDir(c.root)
	base := filepath.Join(dir, sp.Repo)
	pr := &placedRun{sp: sp, entry: sp.Entry, out: filepath.Join(base, sp.Out)}
	repoLock, ok := lock(filepath.Join(base, "repo.lock"), unix.LOCK_SH)
	if !ok {
		fail("work folder", fmt.Errorf("%s is being removed", base))
	}
	pr.unlock = append(pr.unlock, repoLock)
	for _, k := range sp.Prune {
		if repo, key, ok := strings.Cut(k, "/"); ok && oneName(repo) && oneName(key) {
			prune(filepath.Join(dir, repo), key, repo != sp.Repo)
		}
	}
	outs, _ := filepath.Glob(filepath.Join(base, "out-*")) // a placing CLI that died before fetching
	for _, o := range outs {
		if fi, err := os.Stat(o); err == nil && time.Since(fi.ModTime()) > time.Hour {
			os.RemoveAll(o)
		}
	}
	work := ""
	for i := 0; work == ""; i++ { // never refused by a count: one folder per run at once
		w := filepath.Join(base, fmt.Sprintf("w-%s.%d", sp.Key, i))
		if f, ok := lock(w+".lock", unix.LOCK_EX); ok {
			work, pr.unlock = w, append(pr.unlock, f)
		}
	}
	os.WriteFile(filepath.Join(base, "w-"+sp.Key+".origin"), []byte(sp.Origin+"\n"), 0o644)
	if err := checkoutAt(base, work, sp); err != nil {
		fail("work folder", err)
	}
	if err := untar(dirty, work); err != nil {
		fail("the uncommitted state", err)
	}
	for _, w := range sp.With {
		at := filepath.Join(work, w)
		if !filepath.IsLocal(w) {
			fail("input "+w, fmt.Errorf("not inside the checkout"))
		}
		if _, err := os.Lstat(at); err == nil {
			fail("input "+w, fmt.Errorf("the checkout already has it"))
		}
		os.MkdirAll(filepath.Dir(at), 0o755)
		if err := os.Symlink(filepath.Join(base, "in-"+sp.Key, w), at); err != nil {
			fail("input "+w, err)
		}
	}
	pr.work = work
	if err := os.Chdir(filepath.Join(work, sp.Dir)); err != nil {
		fail("work folder", err)
	}
	if bin := c.cfg.Place.Path; len(bin) > 0 { // before the command's own program is looked up
		os.Setenv("PATH", strings.Join(append(slices.Clone(bin), os.Getenv("PATH")), ":"))
	}
	pr.cmd = cmd
	if sp.Prepare != "" {
		pr.cmd = append([]string{"sh", "-c", sp.Prepare + ` && exec "$@"`, "sh"}, cmd...)
	}
	pr.unreg = register(c.root, placedRec{Role: "in", From: sp.From, Cmd: strings.Join(cmd, " "), Owner: c.owner()})
	return pr
}

func (pr *placedRun) from() string {
	if pr == nil {
		return ""
	}
	return pr.sp.From
}

// watch is runChild's watchdog for a placed run, nil for any other.
func (pr *placedRun) watch() func(int, <-chan struct{}) {
	if pr == nil {
		return nil
	}
	return watchdog
}

// keep copies the declared artefacts out of the work folder, for the
// placing CLI to fetch once the folder's lock is gone.
func (pr *placedRun) keep() {
	if pr == nil {
		return
	}
	os.MkdirAll(pr.out, 0o755)
	for _, f := range pr.sp.Fetch {
		src := filepath.Join(pr.work, f)
		if _, err := os.Lstat(src); err != nil || !filepath.IsLocal(f) {
			continue
		}
		dst := filepath.Join(pr.out, filepath.Dir(f))
		os.MkdirAll(dst, 0o755)
		if b, err := exec.Command("cp", "-a", src, dst+"/").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN=place: keeping %s: %v %s\n", f, err, firstLine(string(b)))
		}
	}
}

// close releases the run's locks and its ls record.
func (pr *placedRun) close() {
	for _, f := range pr.unlock {
		f.Close()
	}
	if pr.unreg != nil {
		pr.unreg()
	}
}

// lock takes path's flock of kind (LOCK_EX or LOCK_SH) without waiting;
// it lasts until the file is closed or the process ends.
func lock(path string, kind int) (*os.File, bool) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false
	}
	if unix.Flock(int(f.Fd()), kind|unix.LOCK_NB) != nil {
		f.Close()
		return nil, false
	}
	return f, true
}

// prune removes a gone checkout's work folders, each only when no run
// holds it, then its inputs once no folder of it is left, and, when whole,
// its repository's folder once that has no checkout left, has not been
// probed for an hour, and no run holds it.
func prune(base, key string, whole bool) {
	left := false
	folders, _ := filepath.Glob(filepath.Join(base, "w-"+key+".*"))
	for _, w := range folders {
		if strings.HasSuffix(w, ".lock") || strings.HasSuffix(w, ".origin") {
			continue
		}
		f, ok := lock(w+".lock", unix.LOCK_EX)
		if !ok {
			left = true
			continue
		}
		os.RemoveAll(w)
		os.Remove(w + ".lock")
		f.Close()
	}
	if left {
		return
	}
	os.RemoveAll(filepath.Join(base, "in-"+key))
	bare := filepath.Join(base, "repo.git")
	if refs, err := exec.Command("git", "--git-dir="+bare, "for-each-ref", "--format=delete %(refname)", "refs/place/"+key+"/").Output(); err == nil && len(refs) > 0 {
		del := exec.Command("git", "--git-dir="+bare, "update-ref", "--stdin")
		del.Stdin = bytes.NewReader(refs)
		if del.Run() != nil {
			return // the origin stays, so the next placement prunes it again
		}
	}
	os.Remove(filepath.Join(base, "w-"+key+".origin"))
	if rest, _ := filepath.Glob(filepath.Join(base, "w-*")); !whole || len(rest) > 0 {
		return
	}
	if fi, err := os.Stat(filepath.Join(base, "used")); err == nil && time.Since(fi.ModTime()) < time.Hour {
		return
	}
	if f, ok := lock(filepath.Join(base, "repo.lock"), unix.LOCK_EX); ok {
		os.RemoveAll(base)
		f.Close()
	}
}

// untar applies the uncommitted state in work: diff.patch with git apply,
// files/ written over the tree, never outside it (os.Root).
func untar(b []byte, work string) error {
	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch name, isFile := strings.CutPrefix(h.Name, "files/"); {
		case h.Name == "diff.patch":
			if h.Size == 0 {
				continue
			}
			cmd := exec.Command("git", "apply", "--whitespace=nowarn", "-")
			cmd.Dir, cmd.Stdin = work, tr
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("git apply: %v: %s", err, firstLine(string(out)))
			}
		case !isFile || !filepath.IsLocal(name):
			return fmt.Errorf("%q is not a file inside the checkout", h.Name)
		default:
			if d := filepath.Dir(name); d != "." {
				if err := root.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			root.Remove(name)
			if h.Typeflag == tar.TypeSymlink {
				if err := root.Symlink(h.Linkname, name); err != nil {
					return err
				}
				continue
			}
			f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
}

// watchdog reads a placed run's heartbeat on stdin. When it ends, or falls
// silent for beatLost, it hangs up the command's group, then terminates it,
// then exits, so the daemon stops whatever is left (I12); it returns as
// soon as the command has ended by itself.
func watchdog(pgid int, done <-chan struct{}) {
	beats := make(chan struct{})
	go func() {
		b := make([]byte, 64)
		for {
			if _, err := os.Stdin.Read(b); err != nil {
				close(beats)
				return
			}
			beats <- struct{}{}
		}
	}()
	t := time.NewTimer(beatLost)
	why := ""
loop:
	for {
		select {
		case <-done:
			return
		case _, ok := <-beats:
			if !ok {
				why = "its caller closed the link"
				break loop
			}
			t.Reset(beatLost)
		case <-t.C:
			why = "no heartbeat for " + beatLost.String()
			break loop
		}
	}
	fmt.Fprintf(os.Stderr, "lease: placed run: %s; hanging up pid %d's group\n", why, pgid)
	syscall.Kill(-pgid, syscall.SIGHUP)
	for _, next := range []syscall.Signal{syscall.SIGTERM, 0} {
		select {
		case <-done:
			return
		case <-time.After(5 * time.Second):
		}
		if next == 0 {
			os.Exit(129) // the call ends with this CLI; the daemon stops the rest
		}
		syscall.Kill(-pgid, next)
	}
}

// checkoutAt makes work, a folder of the repository at base, the checkout
// as pushed: its own repository on the bare repo's objects, with the
// checkout's branches, tags and remote-tracking refs, its symbolic refs,
// HEAD on its branch at the pushed commit, and its remotes' and upstream's
// config, cleaned like CI. Its own refs keep two checkouts of one
// repository apart.
func checkoutAt(base, work string, sp spec) error {
	git := func(stdin string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Stdin = work, strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", args[0], err, firstLine(stderr.String()))
		}
		return string(out), nil
	}
	bare := filepath.Join(base, "repo.git")
	alternates := filepath.Join(work, ".git", "objects", "info", "alternates")
	if _, err := os.Stat(alternates); err != nil { // none yet, or a worktree of the bare repo, as before 11 Dec
		os.RemoveAll(work)
		exec.Command("git", "--git-dir="+bare, "worktree", "prune").Run()
		if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
			return fmt.Errorf("git init: %v: %s", err, firstLine(string(out)))
		}
		if _, err := git("", "config", "include.path", "place.config"); err != nil {
			return err
		}
		if err := os.WriteFile(alternates, []byte(filepath.Join(bare, "objects")+"\n"), 0o644); err != nil {
			return err
		}
	}
	at := "refs/place/" + sp.Key + "/"
	// The bare repo cannot see this folder's HEAD, so its gc would not keep the
	// commit a run uses once a later push moved the checkout's refs: a ref
	// per work folder keeps it, as a worktree's HEAD did.
	if _, err := git("", "--git-dir="+bare, "update-ref", at+"work/"+filepath.Base(work), sp.SHA); err != nil {
		return err
	}
	if _, err := git("", "checkout", "-q", "-f", "--detach", sp.SHA); err != nil {
		return err
	}
	pushed, err := git("", "--git-dir="+bare, "for-each-ref", "--format=%(objectname) %(refname)", at+"heads/", at+"remotes/", at+"tags/")
	if err != nil {
		return err
	}
	ours := map[string]string{} // the checkout's refs, symbolic ones aside
	for l := range strings.Lines(pushed) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(l), " ")
		if name := "refs/" + strings.TrimPrefix(ref, at); sp.Symrefs[name] == "" {
			ours[name] = sha
		}
	}
	have, err := git("", "for-each-ref", "--format=%(objectname) %(refname) %(symref)", "refs/heads/", "refs/remotes/", "refs/tags/")
	if err != nil {
		return err
	}
	want, symrefs := maps.Clone(ours), maps.Clone(sp.Symrefs)
	var drop, set strings.Builder
	for l := range strings.Lines(have) { // only what changed is written: rewriting 1,600 refs cost eve's checkout 0.3 s a run
		f := strings.Fields(l)
		switch {
		case len(f) == 3 && symrefs[f[1]] == f[2]:
			delete(symrefs, f[1])
		case len(f) == 2 && want[f[1]] == f[0]:
			delete(want, f[1])
		case len(f) == 2 && want[f[1]] != "": // moved: updated in place
		case len(f) >= 2:
			fmt.Fprintf(&drop, "delete %s\n", f[1])
		}
	}
	for ref, sha := range want {
		fmt.Fprintf(&set, "update %s %s\n", ref, sha)
	}
	for _, tx := range []string{drop.String(), set.String()} { // apart, so a/b may replace a
		if tx == "" {
			continue
		}
		if _, err := git(tx, "update-ref", "--no-deref", "--stdin"); err != nil {
			return err
		}
	}
	for ref, target := range symrefs {
		if _, err := git("", "symbolic-ref", ref, target); err != nil {
			return err
		}
	}
	if sp.Head != "" && ours[sp.Head] == sp.SHA {
		if _, err := git("", "symbolic-ref", "HEAD", sp.Head); err != nil {
			return err
		}
	} else if sp.Head != "" {
		fmt.Fprintf(os.Stderr, "WARN=place: %s moved during the push; HEAD is detached at %.12s\n", strings.TrimPrefix(sp.Head, "refs/heads/"), sp.SHA)
	}
	if err := os.WriteFile(filepath.Join(work, ".git", "place.config"), []byte(configFile(sp.Config)), 0o644); err != nil {
		return err
	}
	_, err = git("", "clean", "-q", "-ffdx", "-e", "node_modules")
	return err
}

// configFile is git config entries (section.subsection.name, value) as a
// config file.
func configFile(entries [][2]string) string {
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	var b strings.Builder
	for _, kv := range entries {
		section, rest, _ := strings.Cut(kv[0], ".")
		i := strings.LastIndexByte(rest, '.')
		if i < 0 {
			fmt.Fprintf(&b, "[%s]\n", section)
		} else {
			fmt.Fprintf(&b, "[%s \"%s\"]\n", section, q.Replace(rest[:i]))
		}
		fmt.Fprintf(&b, "\t%s = \"%s\"\n", rest[i+1:], q.Replace(kv[1]))
	}
	return b.String()
}
