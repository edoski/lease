package main

// The placement prototype (docs/placement.md): `lease run --place auto` asks
// this machine's lease and each peer's, over ssh, where the command runs, and
// when it moves, syncs the checkout there and streams the run back. Without
// --place, run is unchanged. Peers come from LEASE_PLACE_PEERS, and a peer's
// lease CLI from LEASE_PLACE_LEASE: the prototype's own build, beside the
// peer's installed daemon, which it reaches over the unchanged socket.

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/place"
	"github.com/edoski/lease/wire"
)

// placeOpts is what a run declares about where it may go.
type placeOpts struct {
	mode    string            // "auto", "here", or a peer's name
	tools   map[string]string // tool → version prefix the job needs
	with    []string          // inputs outside git, relative to the checkout
	fetch   []string          // artefacts to bring back, relative to the checkout
	prepare string            // a shell line run there before the command (dependencies)
	placed  bool              // this is the peer's end of a placed run
}

// flag reads one placement flag at pre[i]; it reports how many words it took.
func (po *placeOpts) flag(pre []string, i int) int {
	val := func() (string, int) {
		if k, v, ok := strings.Cut(pre[i], "="); ok && strings.HasPrefix(k, "--") {
			return v, 1
		}
		if i+1 < len(pre) {
			return pre[i+1], 2
		}
		refused("bad params: "+pre[i]+" takes a value", "")
		return "", 0
	}
	name, _, _ := strings.Cut(pre[i], "=")
	switch name {
	case "--placed":
		po.placed = true
		return 1
	case "--place":
		v, n := val()
		po.mode = v
		return n
	case "--tool":
		v, n := val()
		k, ver, _ := strings.Cut(v, "=")
		if po.tools == nil {
			po.tools = map[string]string{}
		}
		po.tools[k] = ver
		return n
	case "--with":
		v, n := val()
		po.with = append(po.with, v)
		return n
	case "--fetch":
		v, n := val()
		po.fetch = append(po.fetch, v)
		return n
	case "--prepare":
		v, n := val()
		po.prepare = v
		return n
	}
	return 0
}

const (
	beat     = 5 * time.Second  // the CLI's heartbeat to its peer end
	beatLost = 20 * time.Second // the peer end's silence before it hangs up
)

// placeRun decides where cmd runs. It returns ran=false when the run stays
// here, after saying why; else it ran the command on the peer.
func placeRun(c *client, po placeOpts, cmd []string, stay string) (code int, ran bool) {
	start := time.Now()
	peers := peerNames()
	if po.mode == "here" {
		stay = "--place here"
	}
	if len(peers) == 0 && stay == "" {
		stay = "no peers (LEASE_PLACE_PEERS)"
	}
	ctx := context()
	if ctx.Checkout == "" && stay == "" {
		stay = "not in a git checkout"
	}
	job := place.Job{Stay: stay, Tools: po.tools, Cores: workCores(c, cmd)}
	if po.mode != "auto" && po.mode != "here" {
		job.Want = po.mode
	}
	toolNames := make([]string, 0, len(po.tools))
	for t := range po.tools {
		toolNames = append(toolNames, t)
	}
	here := place.Machine{Name: hostName(), Busy: -1}
	var ms []place.Machine
	if job.Stay == "" {
		ms = make([]place.Machine, len(peers))
		var wg sync.WaitGroup
		wg.Go(func() {
			rep := c.do(&wire.Request{Op: wire.OpLs, Owner: c.owner(), All: true}, nil, nil)
			here = place.Read(hostName(), rep.Text)
			here.Tools = localTools(toolNames)
		})
		for i, p := range peers {
			wg.Go(func() { ms[i] = peerState(p, ctx.Checkout, toolNames) })
		}
		wg.Wait()
	}
	d := place.Decide(job, here, ms)
	fmt.Fprintf(os.Stderr, "lease: place: %s: %s (decided in %s)\n", d.Where, d.Why, dur(time.Since(start)))
	if !d.Moved {
		return 0, false
	}
	defer sshDone(d.Where)
	return runOn(c, d.Where, ctx.Checkout, po, cmd, start), true
}

// peerNames is the prototype's peer list.
func peerNames() []string {
	var ps []string
	for _, p := range strings.Split(os.Getenv("LEASE_PLACE_PEERS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			ps = append(ps, p)
		}
	}
	return ps
}

func hostName() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

// peerLease is the lease CLI a peer runs, relative to its home.
func peerLease() string {
	if v := os.Getenv("LEASE_PLACE_LEASE"); v != "" {
		return v
	}
	return ".local/bin/lease"
}

// peerLeaseSh is peerLease as a shell word that holds from any folder.
func peerLeaseSh() string {
	if p := peerLease(); !strings.HasPrefix(p, "/") {
		return `"$HOME"/` + shq(p)
	}
	return shq(peerLease())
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

// toolScript prints each tool's version line as `@@<tool> <line>`.
func toolScript(tools []string) string {
	var b strings.Builder
	for _, t := range tools {
		q := shq(t)
		fmt.Fprintf(&b, "v=$(%s --version 2>/dev/null) || v=$(%s -version 2>/dev/null); printf '@@%%s %%s\\n' %s \"$(printf '%%s' \"$v\" | head -1)\"; ", q, q, q)
	}
	return b.String()
}

func readTools(out string, tools []string) map[string]string {
	m := map[string]string{}
	for _, t := range tools {
		m[t] = ""
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "@@"); ok {
			t, v, _ := strings.Cut(rest, " ")
			if _, asked := m[t]; asked {
				m[t] = place.Version(v)
			}
		}
	}
	return m
}

func localTools(tools []string) map[string]string {
	out, _ := exec.Command("sh", "-c", toolScript(tools)).Output()
	return readTools(string(out), tools)
}

// ---------- the peer ----------

// keys name this checkout's copies on a peer: one bare repository per
// repository, one work folder per checkout, so dependencies stay warm.
func keys(checkout string) (repo, work string) {
	common := checkout
	if out, err := exec.Command("git", "-C", checkout, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		common = strings.TrimSpace(string(out))
	}
	h := func(s string) string {
		x := sha256.Sum256([]byte(hostName() + ":" + s))
		return hex.EncodeToString(x[:5])
	}
	return h(common), h(checkout)
}

// peerDir is the checkout's folder on a peer, relative to its home.
func peerDir(checkout string) (base, work string) {
	rk, wk := keys(checkout)
	base = ".cache/lease/place/" + rk
	return base, base + "/w-" + wk
}

// sshOpts are every ssh's options: no prompt, a dead link found in 15 s,
// and one shared connection per peer for the run's few round trips.
func sshOpts() []string {
	dir := fmt.Sprintf("/tmp/lease-cm-%d", os.Getuid())
	os.MkdirAll(dir, 0o700)
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3",
		"-o", "ControlMaster=auto", "-o", "ControlPath=" + dir + "/%C", "-o", "ControlPersist=30"}
}

func sshArgs(peer string) []string { return append(sshOpts(), peer) }

// sshE is rsync's and git's ssh command.
func sshE() string { return "ssh " + strings.Join(sshOpts(), " ") }

func sshDone(peer string) {
	exec.Command("ssh", append(sshOpts(), "-O", "exit", peer)...).Run()
}

// onPeer runs a shell line on peer through its login shell, as its agents' PATH has it.
func onPeer(peer, line string, stdin io.Reader) (string, error) {
	cmd := exec.Command("ssh", append(sshArgs(peer), "exec bash -lc "+shq(line))...)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("%v: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// peerState reads a peer in one round trip: its lease's ls --all and the
// job's tools.
func peerState(peer, checkout string, tools []string) place.Machine {
	out, err := onPeer(peer, peerLease()+" ls --all; echo @@; "+toolScript(tools), nil)
	if err != nil && !strings.Contains(out, "@@") {
		return place.Machine{Name: peer, Err: "unreachable: " + firstLine(err.Error())}
	}
	ls, rest, _ := strings.Cut(out, "@@\n")
	m := place.Read(peer, ls)
	m.Tools = readTools(rest, tools)
	return m
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// runOn syncs the checkout to peer, runs cmd there under the peer's lease,
// streams it back, and brings back the declared artefacts.
func runOn(c *client, peer, checkout string, po placeOpts, cmd []string, start time.Time) int {
	t0 := time.Now()
	base, work := peerDir(checkout)
	if err := syncTo(peer, checkout, base, work, po.with); err != nil {
		printRefusal(refusalOf("sync to "+peer+": "+err.Error()), nil)
		return exitRunFailed
	}
	synced := time.Since(t0)
	fmt.Fprintf(os.Stderr, "lease: place: synced %s to %s:~/%s in %s\n", checkout, peer, work, dur(synced))

	inner := "cd " + shq(work) + " && "
	if o := c.owner(); o != "" {
		inner += "LEASE_OWNER=" + shq(o) + " "
	}
	inner += "exec " + peerLeaseSh() + " run --placed -- "
	if po.prepare != "" {
		inner += "sh -c " + shq(po.prepare+` && exec "$@"`) + " sh "
	}
	for _, a := range cmd {
		inner += shq(a) + " "
	}
	t1 := time.Now()
	code := stream(peer, inner)
	ranFor := time.Since(t1)
	t2 := time.Now()
	for _, f := range po.fetch {
		dst := filepath.Join(checkout, filepath.Dir(f)) + "/"
		os.MkdirAll(dst, 0o755)
		if out, err := exec.Command("rsync", "-a", "-e", sshE(), peer+":"+work+"/"+f, dst).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN=place: fetch %s: %v %s\n", f, err, firstLine(string(out)))
		}
	}
	fmt.Fprintf(os.Stderr, "lease: place: ran on %s exit=%d total=%s (decide+sync %s, run %s, fetch %s)\n", peer, code, dur(time.Since(start)), dur(t1.Sub(start)), dur(ranFor), dur(time.Since(t2)))
	return code
}

// refusalOf is a placement failure as the CLI prints it.
func refusalOf(cause string) *core.Refusal {
	return &core.Refusal{Class: core.ClassRefused, Cause: "place: " + cause, Next: "lease run --place here -- <cmd…>"}
}

// syncTo makes the peer's work folder this checkout as it stands: HEAD
// through git push into the repository's bare copy (only the missing
// objects travel), then the uncommitted diff and untracked files as one tar,
// then the declared inputs outside git through rsync.
func syncTo(peer, checkout, base, work string, with []string) error {
	if _, err := onPeer(peer, "mkdir -p "+shq(base)+" && { test -d "+shq(base+"/repo.git")+" || git init -q --bare "+shq(base+"/repo.git")+"; }", nil); err != nil {
		return err
	}
	_, wk := keys(checkout)
	url := "ssh://" + peer + "/~/" + base + "/repo.git"
	push := exec.Command("git", "-C", checkout, "push", "-q", url, "+HEAD:refs/place/"+wk+"/head", "+refs/remotes/*:refs/place/"+wk+"/remotes/*")
	push.Env = append(os.Environ(), "GIT_SSH_COMMAND="+sshE())
	if out, err := push.CombinedOutput(); err != nil {
		return fmt.Errorf("git push: %v: %s", err, firstLine(string(out)))
	}
	sha, err := output("git", "-C", checkout, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	dirty, err := dirtyTar(checkout)
	if err != nil {
		return err
	}
	clean := "git clean -q -ffdx -e node_modules"
	mk := ""
	for _, w := range with {
		clean += " -e " + shq("/"+strings.Trim(w, "/"))
		mk += " " + shq(filepath.Dir(w))
	}
	script := strings.Join([]string{
		"set -e",
		"cd " + shq(base),
		"test -d " + shq(filepath.Base(work)) + " || git --git-dir=repo.git worktree add -q --detach " + shq(filepath.Base(work)) + " " + sha,
		"cd " + shq(filepath.Base(work)),
		"git checkout -q -f --detach " + sha,
		clean,
		"rm -rf .lease-place && mkdir .lease-place && tar -xf - -C .lease-place",
		"if [ -s .lease-place/diff.patch ]; then git apply --whitespace=nowarn .lease-place/diff.patch; fi",
		"if [ -d .lease-place/files ]; then cp -a .lease-place/files/. ./; fi",
		"rm -rf .lease-place",
		"mkdir -p ." + mk,
	}, "\n")
	if out, err := onPeer(peer, script, bytes.NewReader(dirty)); err != nil {
		return fmt.Errorf("%v %s", err, firstLine(out))
	}
	for _, w := range with {
		src := filepath.Join(checkout, w)
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("--with %s: %v", w, err)
		}
		dst := peer + ":" + work + "/" + filepath.Dir(w) + "/"
		if out, err := exec.Command("rsync", "-a", "--delete", "-e", sshE(), src, dst).CombinedOutput(); err != nil {
			return fmt.Errorf("rsync %s: %v %s", w, err, firstLine(string(out)))
		}
	}
	return nil
}

// dirtyTar is the checkout's uncommitted state: diff.patch (tracked
// changes, binary included) and files/ (untracked files git does not ignore).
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
		tw.WriteHeader(h)
		if fi.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			io.Copy(tw, f)
			f.Close()
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// stream runs the peer's end and passes its output through as it comes. Its
// stdin is the heartbeat: a byte every beat, closed when this CLI is told
// to stop, so the peer end hangs up its command when this CLI, its ssh or
// the link dies (runChild's watchdog). Its exit is the command's; 255 is
// ssh's own failure.
func stream(peer, inner string) int {
	cmd := exec.Command("ssh", append(sshArgs(peer), "exec bash -lc "+shq(inner))...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	hb, err := cmd.StdinPipe()
	if err != nil {
		return exitRunFailed
	}
	if err := cmd.Start(); err != nil {
		printRefusal(refusalOf("ssh: "+err.Error()), nil)
		return exitRunFailed
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	done := make(chan struct{})
	go func() {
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

// watchdog is the peer end's: it reads the heartbeat on stdin, and when
// it ends or falls silent for beatLost, hangs up the command's group, then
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

// lsPeers prints each peer's `lease ls --all` after this machine's.
func lsPeers() {
	for _, p := range peerNames() {
		out, err := onPeer(p, peerLease()+" ls --all", nil)
		fmt.Printf("\n== %s ==\n", p)
		if err != nil && out == "" {
			fmt.Printf("unreachable: %s\n", firstLine(err.Error()))
			continue
		}
		fmt.Print(out)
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
