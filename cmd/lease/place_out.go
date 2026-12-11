package main

// The placing machine's half of placement (docs/placement.md).

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/cmdmatch"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/place"
	"github.com/edoski/lease/wire"
)

// placeRun runs cmd on a peer when its [place] entry and the machines say
// so: the checkout's lease.toml's entry, or else this machine's own
// [place.run] one, which places only work.json records as heavy.
// ran=false: it runs here, as every undeclared command does, and entry is
// what its history line is learned under.
func placeRun(c *client, mode string, cmd []string, stay string, max float64) (code int, ran bool, entry string) {
	start := time.Now()
	ctx := context()
	if ctx.Checkout == "" {
		return 0, false, ""
	}
	var declared []core.PlaceEntry
	if ctx.Bytes != nil {
		f, err := core.ParseRecipes(ctx.Bytes)
		if err != nil {
			return 0, false, ""
		}
		declared = f.Place
	}
	cores := workCores(c, cmd)
	e := entryOf(declared, c.cfg.PlaceRuns, cmd, cores)
	if e == nil {
		return 0, false, ""
	}
	id := machineID(c.root)
	repo, key := keys(ctx.Checkout, id)
	entry = repo + "/" + e.Name
	peers := c.cfg.Place.Peers
	switch {
	case stay != "":
	case mode == "here":
		stay = "--place here"
	case len(peers) == 0:
		stay = "no peers in this machine's [place]"
	case mode != "" && !slices.Contains(peers, mode):
		stay = mode + " is not in this machine's [place] peers"
	}
	job := place.Job{Stay: stay, Tools: e.Tools, Cores: cores}
	if mode != "" && mode != "here" {
		job.Want = mode
	}
	tools := slices.Sorted(maps.Keys(e.Tools))
	here := place.Machine{Name: hostName()}
	var ms []place.Machine
	var outs []probeOut
	if job.Stay == "" {
		ms, outs = make([]place.Machine, len(peers)), make([]probeOut, len(peers))
		var wg sync.WaitGroup
		wg.Go(func() { here = c.machine(entry, tools, nil) })
		for i, p := range peers {
			wg.Go(func() {
				ms[i], outs[i] = peerMachine(c, p, probeIn{Tools: tools, Entry: entry, Repo: repo, Key: key, With: e.With}, 15*time.Second, true)
			})
		}
		wg.Wait()
	}
	d := place.Decide(job, here, ms)
	fmt.Fprintf(os.Stderr, "lease: place: %s: %s (decided in %s)\n", d.Where, d.Why, dur(time.Since(start)))
	if !d.Moved {
		return 0, false, entry
	}
	i := slices.Index(peers, d.Where)
	dir, _ := filepath.Rel(ctx.Checkout, ctx.Cwd)
	sp := spec{From: hostName(), Origin: id + "\t" + ctx.Checkout, Repo: repo, Key: key, Dir: dir, Entry: entry, With: e.With, Fetch: e.Fetch,
		Prepare: e.Prepare, Out: "out-" + randHex(), Prune: gone(outs[i].Origins, id)}
	unreg := register(c.root, placedRec{Role: "out", Peer: d.Where, Cmd: strings.Join(cmd, " "), Owner: c.owner(), Why: d.Why})
	defer unreg()
	code, err := runOn(c, d.Where, outs[i].Dir, sp, ctx.Checkout, cmd, max, start)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lease: place: %v; running it here\n", err)
		return 0, false, entry
	}
	return code, true, entry
}

// entryOf is cmd's place entry: the checkout's, or else this machine's
// own, which places only work work.json records using place.Heavy cores or
// more.
func entryOf(declared, own []core.PlaceEntry, cmd []string, cores float64) *core.PlaceEntry {
	if e := entryFor(declared, cmd); e != nil {
		return e
	}
	if e := entryFor(own, cmd); e != nil && cores >= place.Heavy {
		return e
	}
	return nil
}

// entryFor is the entry whose command argv runs, the most specific first:
// the one whose match has the most words.
func entryFor(es []core.PlaceEntry, argv []string) *core.PlaceEntry {
	var best *core.PlaceEntry
	for i := range es {
		if cmdmatch.Match(es[i].Match, argv) && (best == nil || len(es[i].Match) > len(best.Match)) {
			best = &es[i]
		}
	}
	return best
}

// machine is this machine as placement reads it: its daemon's state, the
// tools on its PATH and the entry's runs in its history.
func (c *client) machine(entry string, tools []string, bin []string) place.Machine {
	m := place.Machine{Name: hostName()}
	rep := c.do(&wire.Request{Op: wire.OpMachine}, nil, nil)
	if rep.Refusal != nil || json.Unmarshal(rep.Body, &m.State) != nil {
		m.Err = "its lease gave no machine state"
		return m
	}
	m.Tools = toolVersions(tools, bin)
	m.Runs = entryRuns(string(c.root), entry)
	return m
}

// peerMachine reads a peer through its `lease place-probe`, within limit.
// A peer that did not answer a decision's probe (remember) is not asked
// again for downFor; ls's short read only reads that mark.
func peerMachine(c *client, peer string, in probeIn, limit time.Duration, remember bool) (place.Machine, probeOut) {
	m := place.Machine{Name: peer}
	down := filepath.Join(string(c.root), "placed", "down-"+peer)
	if fi, err := os.Stat(down); err == nil && time.Since(fi.ModTime()) < downFor {
		b, _ := os.ReadFile(down)
		m.Err = "unreachable " + (time.Since(fi.ModTime()) / time.Second * time.Second).String() + " ago: " + string(b)
		return m, probeOut{}
	}
	arg, _ := json.Marshal(in)
	out, err := onPeer(peer, leaseOn(c)+" place-probe "+base64.StdEncoding.EncodeToString(arg), nil, limit)
	var po probeOut
	if err != nil || json.Unmarshal([]byte(lastLine(out)), &po) != nil {
		why := "its lease gave no answer"
		if err != nil {
			why = firstLine(err.Error())
		}
		if remember {
			os.MkdirAll(filepath.Dir(down), 0o700)
			os.WriteFile(down, []byte(why), 0o600)
		}
		m.Err = "unreachable: " + why
		return m, probeOut{}
	}
	if remember {
		os.Remove(down)
	}
	m.State, m.Tools, m.Runs = po.State, po.Tools, po.Runs
	return m, po
}

// leaseOn is [place] lease as a shell word that holds from any folder.
func leaseOn(c *client) string {
	if p := c.cfg.Place.Lease; !strings.HasPrefix(p, "/") {
		return `"$HOME"/` + shq(p)
	}
	return shq(c.cfg.Place.Lease)
}

// gone is the "<repo>/<key>" of this machine's checkouts whose folders on
// the peer outlived them: their path here no longer exists.
func gone(origins map[string]string, id string) []string {
	var out []string
	for k, o := range origins {
		mid, path, _ := strings.Cut(o, "\t")
		if mid != id {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// keys name a checkout on a peer: its repository (by the git folder its
// worktrees share) and the checkout itself, from this machine's id and
// their paths.
func keys(checkout, id string) (repo, key string) {
	common := checkout
	if out, err := exec.Command("git", "-C", checkout, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		common = strings.TrimSpace(string(out))
	}
	h := func(s string) string { x := sha256.Sum256([]byte(id + ":" + s)); return hex.EncodeToString(x[:5]) }
	return h(common), h(checkout)
}

// workCores is the command's expected busy cores: work.json's p90 for its
// work key (§4.4), in millicores; 0 when lease has not seen it.
func workCores(c *client, cmd []string) float64 {
	b, err := os.ReadFile(filepath.Join(string(c.root), "work.json"))
	if err != nil {
		return 0
	}
	var w map[string]float64
	if json.Unmarshal(b, &w) != nil {
		return 0
	}
	return w[workOf(cmd)] / 1000
}

// toolVersions is each tool's version as `<tool> --version` (or
// `-version`, ffmpeg's) prints it, on PATH with bin before it.
func toolVersions(tools, bin []string) map[string]string {
	out := map[string]string{}
	path := strings.Join(append(slices.Clone(bin), os.Getenv("PATH")), ":")
	for _, t := range tools {
		out[t] = ""
		p, err := lookIn(t, path)
		if err != nil {
			continue
		}
		for _, flag := range []string{"--version", "-version"} {
			if b, err := exec.Command(p, flag).CombinedOutput(); err == nil {
				out[t] = place.Version(firstLine(string(b)))
				break
			}
		}
	}
	return out
}

func lookIn(name, path string) (string, error) {
	if strings.ContainsRune(name, '/') {
		return name, nil
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// entryRuns is the entry's last runs on this machine, from its history:
// those that ran to exit 0, here or placed here, and waited at most 10 s
// to start, so the load they opened at is the load they ran at.
func entryRuns(root, entry string) []place.Run {
	var runs []place.Run
	for _, name := range []string{"history.jsonl.1", "history.jsonl"} {
		f, err := os.Open(filepath.Join(root, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if !bytes.Contains(sc.Bytes(), []byte(`"place":`)) {
				continue
			}
			var l struct {
				Place, Outcome    string
				Ran, Load, Waited float64
				Exit              *int
			}
			if json.Unmarshal(sc.Bytes(), &l) == nil && l.Place == entry && l.Outcome == "ran" && l.Exit != nil && *l.Exit == 0 && l.Load > 0 && l.Waited <= 10 {
				runs = append(runs, place.Run{Ran: l.Ran, Load: l.Load})
			}
		}
		f.Close()
	}
	if len(runs) > 50 {
		runs = runs[len(runs)-50:]
	}
	return runs
}

// runOn pushes the checkout to peer, syncs its declared inputs, runs cmd
// there under the peer's lease with the uncommitted state on the same
// connection, streams it back, and fetches the declared artefacts. An
// error means the command never started there: it runs here.
func runOn(c *client, peer, dir string, sp spec, checkout string, cmd []string, max float64, start time.Time) (int, error) {
	t0 := time.Now()
	if !filepath.IsAbs(dir) {
		return 0, fmt.Errorf("%s gave no placement folder", peer)
	}
	if err := readGit(checkout, &sp); err != nil {
		return 0, err
	}
	dirty, err := dirtyTar(checkout)
	if err != nil {
		return 0, err
	}
	base := dir + "/" + sp.Repo
	errs := make([]error, 1+len(sp.With))
	var wg sync.WaitGroup
	wg.Go(func() {
		errs[0] = push(checkout, "ssh://"+peer+base+"/repo.git", sp.Key, "GIT_SSH_COMMAND="+sshE())
	})
	for i, w := range sp.With {
		wg.Go(func() {
			src := filepath.Join(checkout, w)
			if _, err := os.Stat(src); err != nil {
				errs[1+i] = fmt.Errorf("with %s: %v", w, err)
				return
			}
			dst := peer + ":" + base + "/in-" + sp.Key + "/" + filepath.Dir(w) + "/"
			if out, err := exec.Command("rsync", "-a", "--delete", "-e", sshE(), src, dst).CombinedOutput(); err != nil {
				errs[1+i] = fmt.Errorf("rsync %s: %v %s", w, err, firstLine(string(out)))
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, fmt.Errorf("sync to %s: %v", peer, err)
	}
	fmt.Fprintf(os.Stderr, "lease: place: pushed %s to %s in %s\n", checkout, peer, dur(time.Since(t0)))

	b, _ := json.Marshal(sp)
	line := "LEASE_OWNER=" + shq(c.owner()) + " exec " + leaseOn(c) + " run --placed " + base64.StdEncoding.EncodeToString(b)
	if max > 0 {
		line += " --max " + strconv.FormatFloat(max, 'f', -1, 64)
	}
	line += " --"
	for _, a := range cmd {
		line += " " + shq(a)
	}
	t1 := time.Now()
	code := stream(peer, line, dirty)
	ranFor := time.Since(t1)
	t2 := time.Now()
	if len(sp.Fetch) > 0 {
		if out, err := exec.Command("rsync", "-a", "-e", sshE(), peer+":"+base+"/"+sp.Out+"/", checkout+"/").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN=place: fetching %s from %s: %v %s\n", strings.Join(sp.Fetch, ", "), peer, err, firstLine(string(out)))
		}
		onPeer(peer, "rm -rf "+shq(base+"/"+sp.Out), nil, 30*time.Second)
	}
	fmt.Fprintf(os.Stderr, "lease: place: ran on %s exit=%d %s (to start %s, run %s, fetch %s)\n", peer, code, dur(time.Since(start)), dur(t1.Sub(start)), dur(ranFor), dur(time.Since(t2)))
	return code, nil
}

// dirtyTar is the checkout's uncommitted state: diff.patch (tracked
// changes, binary ones included) and files/ (untracked files git does not
// ignore), refused over maxDirty before any of it is read.
func dirtyTar(checkout string) ([]byte, error) {
	diff, err := exec.Command("git", "-C", checkout, "diff", "HEAD", "--binary").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff: %v", err)
	}
	list, err := exec.Command("git", "-C", checkout, "ls-files", "-z", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %v", err)
	}
	var names []string
	size := int64(len(diff))
	for _, name := range strings.Split(strings.TrimRight(string(list), "\x00"), "\x00") {
		if fi, err := os.Lstat(filepath.Join(checkout, name)); name != "" && err == nil {
			names = append(names, name)
			size += fi.Size()
		}
	}
	if size > maxDirty {
		return nil, fmt.Errorf("the uncommitted state is %d MiB, over %d MiB", size>>20, maxDirty>>20)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "diff.patch", Mode: 0o644, Size: int64(len(diff))})
	tw.Write(diff)
	for _, name := range names {
		p := filepath.Join(checkout, name)
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		} else if !fi.Mode().IsRegular() {
			continue
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return nil, err
		}
		h.Name = "files/" + name
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if fi.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// stream runs the peer end and passes its output through as it comes. Its
// stdin carries the uncommitted state, length first, then the heartbeat: a
// byte every beat, closed when this CLI is told to stop, so the peer end
// hangs up its command when this CLI, its ssh or the link dies (watchdog).
// Its exit is the command's; 255 is ssh's own failure.
func stream(peer, line string, dirty []byte) int {
	cmd := exec.Command("ssh", append(sshOpts(), peer, "exec bash -lc "+shq(line))...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	hb, err := cmd.StdinPipe()
	if err != nil {
		return exitRunFailed
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		printRefusal(placeRefusal("ssh: "+err.Error()), nil)
		return exitRunFailed
	}
	done := make(chan struct{})
	stopped := make(chan os.Signal, 1)
	go func() {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(dirty)))
		if _, err := hb.Write(n[:]); err != nil {
			return
		}
		if _, err := hb.Write(dirty); err != nil {
			return
		}
		t := time.NewTicker(beat)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				hb.Write([]byte{'.'})
			case s := <-sigs:
				stopped <- s
				fmt.Fprintf(os.Stderr, "lease: place: %v: stopping the run on %s\n", s, peer)
				hb.Close()
				select {
				case <-done:
				case <-time.After(30 * time.Second):
					cmd.Process.Kill()
				}
				return
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	code := exitCode(cmd.ProcessState, err)
	select {
	case <-stopped:
	default:
		if code == 255 {
			fmt.Fprintf(os.Stderr, "lease: place: lost %s (ssh exit 255); its end stops the command within %s of the last heartbeat\n", peer, beatLost)
		}
	}
	return code
}

// readGit records in sp the checkout's git state a push does not carry:
// HEAD, the branch it is on, the symbolic refs, and the config that makes
// @{upstream} and the remotes resolve.
func readGit(checkout string, sp *spec) error {
	head, err := output("git", "-C", checkout, "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
	if err != nil {
		return fmt.Errorf("git rev-parse HEAD: %v", err)
	}
	sp.SHA, sp.Head, _ = strings.Cut(head, "\n")
	if !strings.HasPrefix(sp.Head, "refs/heads/") { // detached
		sp.Head = ""
	}
	refs, err := exec.Command("git", "-C", checkout, "for-each-ref", "--format=%(refname) %(symref)", "refs/heads", "refs/remotes", "refs/tags").Output()
	if err != nil {
		return fmt.Errorf("git for-each-ref: %v", err)
	}
	sp.Symrefs = map[string]string{}
	for l := range strings.Lines(string(refs)) {
		if ref, target, _ := strings.Cut(strings.TrimSpace(l), " "); target != "" {
			sp.Symrefs[ref] = target
		}
	}
	cfg, _ := exec.Command("git", "-C", checkout, "config", "-z", "--get-regexp", `^(remote|branch)\.`).Output() // exit 1 when none
	branch := "branch." + strings.TrimPrefix(sp.Head, "refs/heads/") + "."
	for e := range strings.SplitSeq(string(cfg), "\x00") {
		k, v, _ := strings.Cut(e, "\n")
		remote := strings.HasPrefix(k, "remote.") && (strings.HasSuffix(k, ".url") || strings.HasSuffix(k, ".fetch"))
		upstream := sp.Head != "" && (k == branch+"remote" || k == branch+"merge")
		if remote && strings.HasSuffix(k, ".url") {
			v = noSecret(v)
		}
		if remote || upstream {
			sp.Config = append(sp.Config, [2]string{k, v})
		}
	}
	return nil
}

// noSecret is a remote's URL without a password or an http token, which
// would sit in the peer's argv and work folders.
func noSecret(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	if _, pw := u.User.Password(); pw || u.Scheme == "http" || u.Scheme == "https" {
		u.User = nil
		return u.String()
	}
	return raw
}

// push sends the checkout's HEAD, branches, tags and remote-tracking refs
// to url, the peer's bare repo, under refs/place/<key>/, dropping those it
// no longer has.
func push(checkout, to, key string, env ...string) error {
	at := "refs/place/" + key + "/"
	cmd := exec.Command("git", "-C", checkout, "push", "-q", "--atomic", "--prune", to, "+HEAD:"+at+"head",
		"+refs/heads/*:"+at+"heads/*", "+refs/remotes/*:"+at+"remotes/*", "+refs/tags/*:"+at+"tags/*")
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git push: %v: %s", err, firstLine(string(out)))
	}
	return nil
}
