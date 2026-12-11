package main

// Placement (docs/placement.md): a `lease run` whose command the checkout's
// lease.toml declares in [place] runs here or on a peer in [place] peers,
// whichever runs it best now. A move pushes the checkout into a bare copy
// on the peer, runs the command there as that machine's own `lease run
// --placed`, streams it back and fetches what the entry declares. Every
// other run is unchanged. place_out.go is the placing machine's half,
// place_peer.go the peer's; this file is what both use.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/place"
)

const (
	beat     = 5 * time.Second  // the placing CLI's heartbeat to the peer end
	beatLost = 20 * time.Second // the peer end's silence before it hangs up
	maxDirty = 1 << 30          // the uncommitted state one run carries
	downFor  = time.Minute      // how long a peer that did not answer is not asked again
)

// spec is what the placing CLI tells the peer end: which checkout's copy,
// at which commit, and what to make of it. It travels as one base64 word.
type spec struct {
	From   string `json:"from"`   // the placing machine's name, for lines and history
	Origin string `json:"origin"` // "<machine id>\t<checkout path>" there, kept beside the work folders
	Repo   string `json:"repo"`   // the repository's folder under the peer's placement folder
	Key    string `json:"key"`    // the checkout's key: work folders w-<key>.<n>
	Dir    string `json:"dir"`    // the caller's folder inside the checkout, where the command runs
	Entry  string `json:"entry"`  // "<repo>/<entry>", what history learns the run under
	SHA    string `json:"sha"`    // HEAD, pushed to the bare copy
	Head   string `json:"head"`   // HEAD's branch there (refs/heads/…), "" when detached
	// Symrefs are the symbolic refs there, such as refs/remotes/origin/HEAD,
	// and their targets; a push carries them as plain refs.
	Symrefs map[string]string `json:"symrefs"`
	Config  [][2]string       `json:"config"`  // the remotes' url and fetch, and HEAD's branch's upstream
	With    []string          `json:"with"`    // inputs outside git, rsynced into in-<key>/
	Fetch   []string          `json:"fetch"`   // artefacts, copied to Out after the run
	Out     string            `json:"out"`     // the folder under the repository's the placing CLI fetches from
	Prepare string            `json:"prepare"` // run first, in Dir
	Prune   []string          `json:"prune"`   // "<repo>/<key>" of the placing machine's checkouts that are gone
}

// probeIn and probeOut are `lease place-probe`'s: the peer's half of a
// decision, in one round trip.
type probeIn struct {
	Tools []string `json:"tools"`
	Entry string   `json:"entry"` // "<repo>/<entry>"
	Repo  string   `json:"repo"`  // made, with its bare repo, when missing
	Key   string   `json:"key"`   // the checkout's: its inputs' folders are made
	With  []string `json:"with"`
}

type probeOut struct {
	State   place.State       `json:"state"`
	Tools   map[string]string `json:"tools"`
	Runs    []place.Run       `json:"runs"`
	Dir     string            `json:"dir"`     // the placement folder, absolute
	Origins map[string]string `json:"origins"` // "<repo>/<key>" → its spec.Origin, every repository's
}

// placementDir is where this machine keeps placed checkouts: under its
// root, at a name no lease key can take (keys are five characters).
func placementDir(root core.AbsPath) string { return filepath.Join(string(root), "placement") }

// machineID is this machine's stable name in placement's keys, made once:
// a Mac's host name changes with its network.
func machineID(root core.AbsPath) string {
	p := filepath.Join(string(root), "machine-id")
	if b, err := os.ReadFile(p); err == nil && len(bytes.TrimSpace(b)) > 0 {
		return string(bytes.TrimSpace(b))
	}
	id := randHex()
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		f.WriteString(id + "\n")
		f.Close()
		return id
	}
	b, _ := os.ReadFile(p) // another call made it first
	return string(bytes.TrimSpace(b))
}

func hostName() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

func randHex() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// oneName is a single path element: what the peer joins a spec's names by.
func oneName(s string) bool { return s != "" && filepath.IsLocal(s) && !strings.ContainsRune(s, '/') }

func placeRefusal(cause string) *core.Refusal {
	return &core.Refusal{Class: core.ClassRefused, Cause: "place: " + cause, Next: "lease run --place here -- <cmd…>"}
}

// ---------- ssh ----------

// sshOpts are every ssh's: no prompt, a dead link found in 15 s, and one
// connection per peer that later calls reuse for a minute, from a folder
// only this user owns.
func sshOpts() []string {
	o := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3"}
	dir := fmt.Sprintf("/tmp/lease-cm-%d", os.Getuid())
	os.Mkdir(dir, 0o700)
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() && fi.Mode().Perm() == 0o700 {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Getuid() {
			o = append(o, "-o", "ControlMaster=auto", "-o", "ControlPath="+dir+"/%C", "-o", "ControlPersist=60")
		}
	}
	return o
}

// sshE is rsync's and git's ssh command.
func sshE() string { return "ssh " + strings.Join(sshOpts(), " ") }

// onPeer runs a shell line on peer through its login shell, as its agents'
// PATH has it, within limit.
func onPeer(peer, line string, stdin io.Reader, limit time.Duration) (string, error) {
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

// shq quotes s for a POSIX shell.
func shq(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@%+,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// ---------- what ls shows ----------

// placedRec is a placed run while it runs, on both machines:
// <root>/placed/<pid>.json, which `lease ls --all` lists.
type placedRec struct {
	Role    string `json:"role"` // out: placed from here; in: placed here
	Peer    string `json:"peer,omitempty"`
	From    string `json:"from,omitempty"`
	Cmd     string `json:"cmd"`
	Owner   string `json:"owner"`
	Why     string `json:"why,omitempty"`
	Pid     int    `json:"pid"`
	StartUs int64  `json:"start_us"`
	Opened  int64  `json:"opened"`
}

// register records r for ls and returns what removes it.
func register(root core.AbsPath, r placedRec) func() {
	h, _ := machine.HandleOf(os.Getpid())
	r.Pid, r.StartUs, r.Opened = h.Pid, h.StartUs, time.Now().Unix()
	dir := filepath.Join(string(root), "placed")
	os.MkdirAll(dir, 0o700)
	p := filepath.Join(dir, strconv.Itoa(r.Pid)+".json")
	b, _ := json.Marshal(r)
	os.WriteFile(p, b, 0o600)
	return func() { os.Remove(p) }
}

// placedLines are the placed runs open on this machine, one line each; a
// record whose process is gone is removed.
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
// peer, read in parallel, each within 3 s: ls --all's readers give it 10.
func lsPlace(c *client) {
	for _, l := range placedLines(c.root) {
		fmt.Println(l)
	}
	peers := c.cfg.Place.Peers
	lines := make([]string, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() {
			m, _ := peerMachine(c, p, probeIn{}, 3*time.Second, false)
			lines[i] = m.Summary()
		})
	}
	wg.Wait()
	for _, l := range lines {
		fmt.Println(l)
	}
}
