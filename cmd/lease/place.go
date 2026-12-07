package main

// Placement (docs/placement.md): a `lease run` whose command the checkout's
// lease.toml declares in [place] runs here or on a peer in [place] peers,
// whichever runs it best now. A move pushes the checkout into a bare copy
// on the peer, runs the command there as that machine's own `lease run
// --placed`, streams it back and fetches what it declares. Every other run
// is unchanged.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/cmdmatch"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/place"
	"github.com/edoski/lease/wire"
)

const (
	beat     = 5 * time.Second  // the placing CLI's heartbeat to the peer end
	beatLost = 20 * time.Second // the peer end's silence before it hangs up
	slots    = 8                // work folders per checkout on a peer: concurrent runs of one checkout
	placeDir = ".cache/lease/place"
	maxDirty = 1 << 30 // the uncommitted state one run carries
)

// spec is what the placing CLI tells the peer end: where the checkout's
// copy is and what to make of it. It travels as one base64 argument.
type spec struct {
	From    string   `json:"from"`    // the placing machine
	Entry   string   `json:"entry"`   // the lease.toml [place] entry
	Base    string   `json:"base"`    // the repository's folder, relative to home
	Key     string   `json:"key"`     // the checkout's key: work folders w-<key>.<slot>
	Origin  string   `json:"origin"`  // the checkout's path on the placing machine
	SHA     string   `json:"sha"`     // HEAD, pushed to the bare copy
	With    []string `json:"with"`    // inputs outside git, synced to in-<key>/
	Fetch   []string `json:"fetch"`   // artefacts, copied to Out after the run
	Out     string   `json:"out"`     // the folder under Base the placing CLI fetches from
	Prepare string   `json:"prepare"` // run first, in the checkout
	Prune   []string `json:"prune"`   // "<repo folder>/<checkout key>" of the placing machine's checkouts that are gone
}

// probeIn and probeOut are `lease place-probe`'s: the peer's half of a
// decision, in one round trip.
type probeIn struct {
	Tools []string `json:"tools"`
	Entry string   `json:"entry"`
	Base  string   `json:"base"` // made, with its bare repo, when missing
	Key   string   `json:"key"`  // the checkout's key: its inputs' folders are made
	With  []string `json:"with"`
}

type probeOut struct {
	State   place.State       `json:"state"`
	Tools   map[string]string `json:"tools"`
	Runs    []place.Run       `json:"runs"`
	Origins map[string]string `json:"origins"` // "<repo folder>/<checkout key>" → "<machine>\t<path>", every repository's
}

// ---------- the placing machine ----------

// placeRun runs cmd on a peer when its [place] entry and the machines say
// so. ran=false: it runs here, as every undeclared command does; entry is
// then what history records it under.
func placeRun(c *client, mode string, cmd []string, stay string) (code int, ran bool, entry string) {
	start := time.Now()
	ctx := context()
	if ctx.Checkout == "" || ctx.Bytes == nil {
		return 0, false, ""
	}
	f, err := core.ParseRecipes(ctx.Bytes)
	if err != nil {
		return 0, false, ""
	}
	var e *core.PlaceEntry
	for i := range f.Place {
		if cmdmatch.Match(f.Place[i].Match, cmd) {
			e = &f.Place[i]
			break
		}
	}
	if e == nil {
		return 0, false, ""
	}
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
	job := place.Job{Stay: stay, Tools: e.Tools, Cores: workCores(c, cmd)}
	if mode != "" && mode != "here" {
		job.Want = mode
	}
	tools := slices.Sorted(maps.Keys(e.Tools))
	base, key := keys(ctx.Checkout)
	here := place.Machine{Name: hostName()}
	var ms []place.Machine
	var origins []map[string]string
	if job.Stay == "" {
		ms = make([]place.Machine, len(peers))
		origins = make([]map[string]string, len(peers))
		var wg sync.WaitGroup
		wg.Go(func() { here = c.machine(e.Name, tools, nil) })
		for i, p := range peers {
			wg.Go(func() {
				ms[i], origins[i] = peerMachine(c, p, probeIn{Tools: tools, Entry: e.Name, Base: base, Key: key, With: e.With}, 15*time.Second)
			})
		}
		wg.Wait()
	}
	d := place.Decide(job, here, ms)
	fmt.Fprintf(os.Stderr, "lease: place: %s: %s (decided in %s)\n", d.Where, d.Why, dur(time.Since(start)))
	if !d.Moved {
		return 0, false, e.Name
	}
	i := slices.Index(peers, d.Where)
	sp := spec{From: hostName(), Entry: e.Name, Base: base, Key: key, Origin: ctx.Checkout, With: e.With, Fetch: e.Fetch, Prepare: e.Prepare, Out: "out-" + randHex(), Prune: gone(origins[i])}
	defer unregister(register(c, placedRec{Role: "out", Peer: d.Where, Entry: e.Name, Cmd: strings.Join(cmd, " "), Owner: c.owner(), Why: d.Why}))
	return runOn(c, d.Where, sp, cmd, start), true, e.Name
}

// machine is this machine as placement reads it: its daemon's state, the
// tools on its PATH and the entry's runs in its history. bin, when set, is
// put before PATH for the tools.
func (c *client) machine(entry string, tools, bin []string) place.Machine {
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
func peerMachine(c *client, peer string, in probeIn, limit time.Duration) (place.Machine, map[string]string) {
	m := place.Machine{Name: peer}
	arg, _ := json.Marshal(in)
	out, err := onPeer(c, peer, peerLeaseSh(c)+" place-probe "+base64.StdEncoding.EncodeToString(arg), nil, limit)
	var po probeOut
	if err != nil || json.Unmarshal([]byte(lastLine(out)), &po) != nil {
		why := "its lease gave no answer"
		if err != nil {
			why = firstLine(err.Error())
		}
		m.Err = "unreachable: " + why
		return m, nil
	}
	m.State, m.Tools, m.Runs = po.State, po.Tools, po.Runs
	return m, po.Origins
}

// gone is the keys of this machine's checkouts whose folders on the peer
// outlived them: their path here no longer exists.
func gone(origins map[string]string) []string {
	var out []string
	for k, o := range origins {
		host, path, _ := strings.Cut(o, "\t")
		if host != hostName() {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func hostName() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

// peerLeaseSh is [place] lease as a shell word that holds from any folder.
func peerLeaseSh(c *client) string {
	if p := c.cfg.Place.Lease; !strings.HasPrefix(p, "/") {
		return `"$HOME"/` + shq(p)
	}
	return shq(c.cfg.Place.Lease)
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
		for _, flag := range []string{"--version", "-version"} {
			cmd := exec.Command(t, flag)
			cmd.Env = append(os.Environ(), "PATH="+path)
			if p, err := lookIn(t, path); err == nil {
				cmd.Path = p
			} else {
				break
			}
			if b, err := cmd.Output(); err == nil {
				out[t] = place.Version(firstLine(string(b)))
				break
			}
		}
	}
	return out
}

func lookIn(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// entryRuns is the entry's last runs on this machine, from its history:
// those that ran to their end, here or placed here.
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
				Place, Outcome string
				Ran, Load      float64
			}
			if json.Unmarshal(sc.Bytes(), &l) == nil && l.Place == entry && l.Outcome == "ran" && l.Load > 0 {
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

// keys name a checkout on a peer: its repository's folder (by the git
// folder its worktrees share) and the checkout's own key, both from this
// machine's name and their paths.
func keys(checkout string) (base, key string) {
	common := checkout
	if out, err := exec.Command("git", "-C", checkout, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		common = strings.TrimSpace(string(out))
	}
	h := func(s string) string {
		x := sha256.Sum256([]byte(hostName() + ":" + s))
		return hex.EncodeToString(x[:5])
	}
	return placeDir + "/" + h(common), h(checkout)
}

func randHex() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// sshOpts are every ssh's: no prompt, a dead link found in 15 s, and one
// connection per peer that later calls reuse for a minute.
func sshOpts() []string {
	dir := fmt.Sprintf("/tmp/lease-cm-%d", os.Getuid())
	os.MkdirAll(dir, 0o700)
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3",
		"-o", "ControlMaster=auto", "-o", "ControlPath=" + dir + "/%C", "-o", "ControlPersist=60"}
}

// sshE is rsync's and git's ssh command.
func sshE() string { return "ssh " + strings.Join(sshOpts(), " ") }

// onPeer runs a shell line on peer through its login shell, as its agents'
// PATH has it, within limit.
func onPeer(c *client, peer, line string, stdin io.Reader, limit time.Duration) (string, error) {
	cmd := exec.Command("ssh", append(sshOpts(), peer, "exec bash -lc "+shq(line))...)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return out.String(), fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
		}
		return out.String(), nil
	case <-time.After(limit):
		cmd.Process.Kill()
		return "", fmt.Errorf("no answer in %s", limit)
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// runOn pushes the checkout to peer, syncs its declared inputs, runs cmd
// there under the peer's lease with the uncommitted state on the same
// connection, streams it back, and fetches the declared artefacts.
func runOn(c *client, peer string, sp spec, cmd []string, start time.Time) int {
	t0 := time.Now()
	sha, err := output("git", "-C", sp.Origin, "rev-parse", "HEAD")
	if err != nil {
		printRefusal(placeRefusal("git rev-parse HEAD: "+err.Error()), nil)
		return exitRunFailed
	}
	sp.SHA = sha
	dirty, err := dirtyTar(sp.Origin)
	if err != nil {
		printRefusal(placeRefusal(err.Error()), nil)
		return exitRunFailed
	}
	errs := make([]error, 1+len(sp.With))
	var wg sync.WaitGroup
	wg.Go(func() {
		push := exec.Command("git", "-C", sp.Origin, "push", "-q", "ssh://"+peer+"/~/"+sp.Base+"/repo.git",
			"+HEAD:refs/place/"+sp.Key+"/head", "+refs/remotes/*:refs/place/"+sp.Key+"/remotes/*")
		push.Env = append(os.Environ(), "GIT_SSH_COMMAND="+sshE())
		if out, err := push.CombinedOutput(); err != nil {
			errs[0] = fmt.Errorf("git push: %v: %s", err, firstLine(string(out)))
		}
	})
	for i, w := range sp.With {
		wg.Go(func() {
			src := filepath.Join(sp.Origin, w)
			if _, err := os.Stat(src); err != nil {
				errs[1+i] = fmt.Errorf("with %s: %v", w, err)
				return
			}
			dst := peer + ":" + sp.Base + "/in-" + sp.Key + "/" + filepath.Dir(w) + "/"
			if out, err := exec.Command("rsync", "-a", "--delete", "-e", sshE(), src, dst).CombinedOutput(); err != nil {
				errs[1+i] = fmt.Errorf("rsync %s: %v %s", w, err, firstLine(string(out)))
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		printRefusal(placeRefusal("sync to "+peer+": "+err.Error()), nil)
		return exitRunFailed
	}
	fmt.Fprintf(os.Stderr, "lease: place: pushed %s to %s in %s\n", sp.Origin, peer, dur(time.Since(t0)))

	b, _ := json.Marshal(sp)
	line := "LEASE_OWNER=" + shq(c.owner()) + " exec " + peerLeaseSh(c) + " run --placed " + base64.StdEncoding.EncodeToString(b) + " --"
	for _, a := range cmd {
		line += " " + shq(a)
	}
	t1 := time.Now()
	code := stream(peer, line, dirty)
	ranFor := time.Since(t1)
	t2 := time.Now()
	if len(sp.Fetch) > 0 {
		if out, err := exec.Command("rsync", "-a", "-e", sshE(), peer+":"+sp.Base+"/"+sp.Out+"/", sp.Origin+"/").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN=place: fetching %s from %s: %v %s\n", strings.Join(sp.Fetch, ", "), peer, err, firstLine(string(out)))
		}
		onPeer(c, peer, "rm -rf "+shq(sp.Base+"/"+sp.Out), nil, 30*time.Second)
	}
	fmt.Fprintf(os.Stderr, "lease: place: ran on %s exit=%d %s (to start %s, run %s, fetch %s)\n", peer, code, dur(time.Since(start)), dur(t1.Sub(start)), dur(ranFor), dur(time.Since(t2)))
	return code
}

func placeRefusal(cause string) *core.Refusal {
	return &core.Refusal{Class: core.ClassRefused, Cause: "place: " + cause, Next: "lease run --place here -- <cmd…>"}
}

// dirtyTar is the checkout's uncommitted state: diff.patch (tracked
// changes, binary ones included) and files/ (untracked files git does not
// ignore).
func dirtyTar(checkout string) ([]byte, error) {
	diff, err := exec.Command("git", "-C", checkout, "diff", "HEAD", "--binary").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff: %v", err)
	}
	list, err := exec.Command("git", "-C", checkout, "ls-files", "-z", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %v", err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "diff.patch", Mode: 0o644, Size: int64(len(diff))})
	tw.Write(diff)
	for _, name := range strings.Split(strings.TrimRight(string(list), "\x00"), "\x00") {
		if name == "" {
			continue
		}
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
	if buf.Len() > maxDirty {
		return nil, fmt.Errorf("the uncommitted state is %d MiB, over %d MiB: commit it, or run here", buf.Len()>>20, maxDirty>>20)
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
	go func() {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(dirty)))
		if _, err := hb.Write(append(n[:], dirty...)); err != nil {
			return
		}
		t := time.NewTicker(beat)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				hb.Write([]byte{'.'})
			case s := <-sigs:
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
	if code == 255 {
		fmt.Fprintf(os.Stderr, "lease: place: lost %s (ssh exit 255); its end stops the command within %s of the last heartbeat\n", peer, beatLost)
	}
	return code
}

// ---------- the peer ----------

// placeProbe is `lease place-probe <base64 probeIn>`: this machine's half of
// a decision, as one JSON line.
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
	out := probeOut{State: m.State, Tools: m.Tools, Runs: m.Runs, Origins: map[string]string{}}
	if in.Base != "" {
		home, _ := os.UserHomeDir()
		base := filepath.Join(home, in.Base)
		if _, err := os.Stat(filepath.Join(base, "repo.git")); err != nil {
			if out, err := exec.Command("git", "init", "-q", "--bare", filepath.Join(base, "repo.git")).CombinedOutput(); err != nil {
				refused("git init: "+firstLine(string(out)), "")
			}
		}
		for _, w := range in.With {
			os.MkdirAll(filepath.Join(base, "in-"+in.Key, filepath.Dir(w)), 0o755)
		}
	}
	home, _ := os.UserHomeDir()
	origins, _ := filepath.Glob(filepath.Join(home, placeDir, "*", "w-*.origin"))
	for _, o := range origins {
		if b, err := os.ReadFile(o); err == nil {
			k := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(o), "w-"), ".origin")
			out.Origins[filepath.Base(filepath.Dir(o))+"/"+k] = strings.TrimSpace(string(b))
		}
	}
	printJSON(out)
	return 0
}

// placed is the peer end's preparation, before its call opens: it reads
// the uncommitted state off stdin, takes a free work folder of the
// checkout (each held by a lock for the run's life), makes it the pushed
// commit plus that state, links the inputs, and moves into it. It returns
// the spec and what runs after the command.
func placed(arg string) (spec, func()) {
	var sp spec
	b, err := base64.StdEncoding.DecodeString(arg)
	if err != nil || json.Unmarshal(b, &sp) != nil || sp.Base == "" || sp.Key == "" || sp.SHA == "" {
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
	home, _ := os.UserHomeDir()
	base := filepath.Join(home, sp.Base)
	git := func(dir string, args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %v: %s", args[0], err, firstLine(string(out)))
		}
		return nil
	}
	for _, k := range sp.Prune {
		if repo, key, ok := strings.Cut(k, "/"); ok && filepath.IsLocal(repo) && filepath.IsLocal(key) {
			prune(filepath.Join(home, placeDir, repo), key, filepath.Join(home, placeDir, repo) != base)
		}
	}
	work := ""
	for i := range slots {
		dir := filepath.Join(base, fmt.Sprintf("w-%s.%d", sp.Key, i))
		if lock(dir + ".lock") {
			work = dir
			break
		}
	}
	if work == "" {
		fail("work folder", fmt.Errorf("all %d of this checkout's are in use", slots))
	}
	os.WriteFile(filepath.Join(base, "w-"+sp.Key+".origin"), []byte(sp.From+"\t"+sp.Origin+"\n"), 0o644)
	if _, err := os.Stat(filepath.Join(work, ".git")); err != nil {
		os.RemoveAll(work)
		git(base, "--git-dir=repo.git", "worktree", "prune")
		if err := git(base, "--git-dir=repo.git", "worktree", "add", "-q", "--detach", work, sp.SHA); err != nil {
			fail("work folder", err)
		}
	}
	for _, step := range [][]string{{"checkout", "-q", "-f", "--detach", sp.SHA}, {"clean", "-q", "-ffdx", "-e", "node_modules"}} {
		if err := git(work, step...); err != nil {
			fail("work folder", err)
		}
	}
	if err := untar(dirty, work); err != nil {
		fail("the uncommitted state", err)
	}
	for _, w := range sp.With {
		os.MkdirAll(filepath.Dir(filepath.Join(work, w)), 0o755)
		os.Symlink(filepath.Join(base, "in-"+sp.Key, w), filepath.Join(work, w))
	}
	if err := os.Chdir(work); err != nil {
		fail("work folder", err)
	}
	return sp, func() {
		out := filepath.Join(base, sp.Out)
		for _, f := range sp.Fetch {
			if _, err := os.Lstat(f); err != nil {
				continue
			}
			os.MkdirAll(filepath.Join(out, filepath.Dir(f)), 0o755)
			if b, err := exec.Command("cp", "-a", f, filepath.Join(out, filepath.Dir(f))+"/").CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "WARN=place: keeping %s: %v %s\n", f, err, firstLine(string(b)))
			}
		}
	}
}

// lock takes path's lock for this process's life, or reports it held.
func lock(path string) bool {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return false
	}
	if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		f.Close()
		return false
	}
	return true // the descriptor stays open: the lock ends with the process
}

// prune removes a gone checkout's work folders and inputs, each only when
// no run holds it, and, when whole, its repository's folder once it has no
// checkout left.
func prune(base, key string, whole bool) {
	for i := range slots {
		dir := filepath.Join(base, fmt.Sprintf("w-%s.%d", key, i))
		if _, err := os.Stat(dir); err == nil && lock(dir+".lock") {
			os.RemoveAll(dir)
			os.Remove(dir + ".lock")
		}
	}
	os.RemoveAll(filepath.Join(base, "in-"+key))
	os.Remove(filepath.Join(base, "w-"+key+".origin"))
	exec.Command("git", "--git-dir="+filepath.Join(base, "repo.git"), "worktree", "prune").Run()
	// a repository pushed to in the last hour may be a new checkout's,
	// between its push and its run
	fi, err := os.Stat(filepath.Join(base, "repo.git", "refs"))
	if left, _ := filepath.Glob(filepath.Join(base, "w-*")); whole && len(left) == 0 && err == nil && time.Since(fi.ModTime()) > time.Hour {
		os.RemoveAll(base)
	}
}

// untar applies the uncommitted state in work: diff.patch with git apply,
// files/ written over the tree.
func untar(b []byte, work string) error {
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
		case isFile && filepath.IsLocal(name):
			p := filepath.Join(work, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.Remove(p)
			if h.Typeflag == tar.TypeSymlink {
				if err := os.Symlink(h.Linkname, p); err != nil {
					return err
				}
				continue
			}
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777)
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

// watchdog is the peer end's: it reads the heartbeat on stdin, and when it
// ends or falls silent for beatLost, hangs up the command's group, then
// terminates it, then exits, so the daemon stops whatever is left (I12).
func watchdog(pgid int) {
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
	time.Sleep(5 * time.Second)
	syscall.Kill(-pgid, syscall.SIGTERM)
	time.Sleep(5 * time.Second)
	os.Exit(129) // the call ends with this CLI; the daemon stops the rest
}

// ---------- what ls shows ----------

// placedRec is a placed run while it runs, on both machines:
// <root>/placed/<pid>.json, which `lease ls --all` lists.
type placedRec struct {
	Role    string `json:"role"` // out: placed from here; in: placed here
	Peer    string `json:"peer,omitempty"`
	From    string `json:"from,omitempty"`
	Entry   string `json:"entry"`
	Cmd     string `json:"cmd"`
	Owner   string `json:"owner"`
	Why     string `json:"why,omitempty"`
	Pid     int    `json:"pid"`
	StartUs int64  `json:"start_us"`
	Opened  int64  `json:"opened"`
}

func register(c *client, r placedRec) string {
	h, _ := machine.HandleOf(os.Getpid())
	r.Pid, r.StartUs, r.Opened = h.Pid, h.StartUs, time.Now().Unix()
	dir := filepath.Join(string(c.root), "placed")
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, strconv.Itoa(r.Pid)+".json")
	b, _ := json.Marshal(r)
	os.WriteFile(p, b, 0o600)
	return p
}

func unregister(p string) { os.Remove(p) }

// placedLines are the placed runs open on this machine, each in one line;
// a record whose process is gone is removed.
func placedLines(root core.AbsPath) []string {
	files, _ := filepath.Glob(filepath.Join(string(root), "placed", "*.json"))
	var out []string
	for _, f := range files {
		var r placedRec
		b, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(b, &r) != nil {
			continue
		}
		if h, ok := machine.HandleOf(r.Pid); !ok || h.StartUs != r.StartUs {
			os.Remove(f)
			continue
		}
		open := (time.Duration(time.Now().Unix()-r.Opened) * time.Second).String()
		if r.Role == "out" {
			out = append(out, fmt.Sprintf("placed: pid %d (%s) on %s, by %s, open %s; %s", r.Pid, r.Cmd, r.Peer, r.Owner, open, r.Why))
		} else {
			out = append(out, fmt.Sprintf("placed here: pid %d (%s) from %s, by %s, open %s", r.Pid, r.Cmd, r.From, r.Owner, open))
		}
	}
	slices.Sort(out)
	return out
}

// lsPlace is what `lease ls --all` adds: the placed runs, then one line per
// peer, read in parallel and bounded.
func lsPlace(c *client) {
	for _, l := range placedLines(c.root) {
		fmt.Println(l)
	}
	peers := c.cfg.Place.Peers
	lines := make([]string, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() {
			m, _ := peerMachine(c, p, probeIn{}, 3*time.Second) // ls --all's readers give it 10 s
			lines[i] = m.Summary()
		})
	}
	wg.Wait()
	for _, l := range lines {
		fmt.Println(l)
	}
}

// shq quotes s for a POSIX shell.
func shq(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@%+,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
