// Command l8check is L8's real-OS suite (docs/design.md §14, L8): it builds
// lease and lease-t3, installs them under a test root and a test label
// (launchd on the Mac, a systemd user socket on Linux), runs each leg
// through the real CLI and the socket-activated daemon, and removes
// everything it made. It touches no process, cluster, container or port it
// did not start.
//
//	go run ./scripts/l8check [-legs idle,dropenv,shedport,execkill,e3,faults,quiet,reserve,maxwait,owner,place,memfit,journal,bench,memory,eve,gtm] [-eve DIR] [-gtm DIR]
//
// Legs:
//   - idle: with nothing leased, an activation exits and leaves zero processes.
//   - dropenv: [spawn] drop_env holds for a step, an exec and a client spawn.
//   - shedport: a shed lease's port refuses at once.
//   - execkill: a CLI killed mid-exec leaves no process of its call.
//   - e3: a client's spawn then release of a proc, ten times, leaves the
//     lease ready; rm of a lease whose only step is a need deletes the child.
//   - faults: the daemon SIGKILLed at every fault point of a scenario with a
//     lease run and an exec in flight: leases and calls adopted, no command
//     killed, nothing left after.
//   - quiet: Daedalus's check: a quiet call runs a lease get, a nested
//     lease run, Chrome and ffmpeg inside its tree without waiting on
//     itself; a plain lease run waits until it ends when it keeps the
//     machine, and starts at once beside the reserve it keeps otherwise; a
//     process outside lease does not wait.
//   - reserve: a quiet run whose work.json records one core keeps two of
//     the machine's cores, and a plain run starts beside it at once; with
//     --alone it keeps the whole machine, and the plain run waits it out.
//   - maxwait: a plain run with no --max behind a quiet hold longer than
//     the old 100 s default waits the hold out and runs, and says at 10 s
//     what it waits on.
//   - owner: a get as an owner no source serves is refused, naming the
//     form one serves; lease doctor lists a lease whose owner lease-t3
//     has no record of.
//   - place: this machine's [place.run] entry decides where a command
//     work.json records as heavy runs, in a checkout whose lease.toml
//     declares nothing; a light one it matches runs here undecided. Its
//     peer is unreachable, so nothing leaves this machine.
//   - memfit: two runs whose memory.json records 4 GiB each, under a floor
//     6 GiB below what is available: the second waits until the first
//     ends, and says it waits on the memory the first is expected to take.
//   - journal: a journal whose tail is zeros, as ext4 leaves it after a
//     hard reboot, starts and keeps the cut beside it; one holding a record
//     a newer release wrote cannot start, and lease run hears why at once.
//   - bench: the ready get, p50 ≤ 10 ms and p99 ≤ 20 ms (eve's sandbox with
//     -eve, else a server recipe).
//   - eve, gtm: their recipes from recipes/, in the scratch checkouts given,
//     start, shed and resume; a degraded eve lease recovers by stop then up
//     with its data.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/internal/check"
)

var (
	legsFlag  = flag.String("legs", "idle,dropenv,shedport,execkill,e3,shadow,faults,quiet,reserve,maxwait,owner,place,memfit,journal,bench,memory", "legs to run, comma-separated (add eve,gtm with -eve, -gtm)")
	rootFlag  = flag.String("root", "", "the test root; default ~/.lx/l8c (short, for socket paths)")
	labelFlag = flag.String("label", "", "the activation's label; default dev.lease.test.l8c (Mac), leasel8c (Linux)")
	eveDir    = flag.String("eve", "", "a scratch checkout of eve with apps/server installed")
	gtmDir    = flag.String("gtm", "", "a scratch checkout of gtm, installed")
	quietDur  = flag.Duration("quiet-for", 4*time.Minute, "the quiet call's length (Daedalus: 4 minutes)")
	benchN    = flag.Int("bench-n", 300, "ready gets per bench run")
	benchRuns = flag.Int("bench-runs", 3, "bench runs")
	benchGate = flag.Bool("bench-gate", true, "fail the bench leg over p50 10 ms or p99 20 ms; false only reports (a shared CI runner)")
	faultFrom = flag.Int("fault-from", 1, "first fault point to kill at")
	faultTo   = flag.Int("fault-to", 0, "last fault point to kill at; 0 is every point the scenario passes")
	keep      = flag.Bool("keep", false, "leave the install and root in place at the end")
	// the L7 probe thread on the Mac, deleted in T3's UI: lease-t3 reads it ended
	shadowWant  = flag.String("shadow-want", "ended", "the phase lease-t3 must answer for -shadow-owner; \"\" for any")
	shadowOwner = flag.String("shadow-owner", "t3:thread/mcp:launch:6953beff4a8fcc49c736bbfcc01f97967146c27971d6d2c69b673c4a7446838e", "a T3 owner for the shadow leg; a settled or deleted thread shows an ended answer")
)

// h is the suite's state.
type h struct {
	root, label, bin, t3bin, self, co string
	env                               []string
	failed                            []string
	token                             string
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "helper" {
		helper(os.Args[2:])
		return
	}
	flag.Parse()
	t := &h{token: fmt.Sprintf("l8c%d", os.Getpid())}
	if err := t.install(); err != nil {
		fmt.Fprintln(os.Stderr, "l8check: install:", err)
		t.teardown()
		os.Exit(1)
	}
	start := time.Now()
	for _, leg := range strings.Split(*legsFlag, ",") {
		leg = strings.TrimSpace(leg)
		f := legs[leg]
		if f == nil {
			t.fail(leg, "no such leg")
			continue
		}
		t0 := time.Now()
		fmt.Printf("== %s\n", leg)
		if err := f(t); err != nil {
			t.fail(leg, err.Error())
			fmt.Printf("FAIL %s (%s): %v\n", leg, time.Since(t0).Round(time.Millisecond), err)
			t.daemonLog()
		} else {
			fmt.Printf("ok %s (%s)\n", leg, time.Since(t0).Round(time.Millisecond))
		}
		if err := t.clean(); err != nil {
			t.fail(leg+"/clean", err.Error())
			fmt.Printf("FAIL %s/clean: %v\n", leg, err)
		}
	}
	if err := t.zero(); err != nil {
		t.fail("zero", err.Error())
	} else {
		fmt.Println("ok zero processes with nothing leased")
	}
	t.teardown()
	fmt.Printf("l8check: %d legs in %s\n", len(strings.Split(*legsFlag, ",")), time.Since(start).Round(time.Second))
	if len(t.failed) > 0 {
		fmt.Printf("FAILED: %s\n", strings.Join(t.failed, "; "))
		os.Exit(1)
	}
	fmt.Println("PASSED")
}

var legs = map[string]func(*h) error{
	"idle":     legIdle,
	"dropenv":  legDropEnv,
	"shedport": legShedPort,
	"execkill": legExecKill,
	"e3":       legE3,
	"faults":   legFaults,
	"quiet":    legQuiet,
	"reserve":  legReserve,
	"maxwait":  legMaxWait,
	"owner":    legOwner,
	"place":    legPlace,
	"journal":  legJournal,
	"bench":    legBench,
	"eve":      legEve,
	"shadow":   legShadow,
	"gtm":      legGtm,
	"memory":   legMemory,
	"memfit":   legMemFit,
}

func (t *h) fail(leg, why string) { t.failed = append(t.failed, leg+": "+why) }

// daemonLog prints the daemon's last lines after a failure: its log file on
// the Mac, the user journal on Linux.
func (t *h) daemonLog() {
	var out []byte
	if runtime.GOOS == "linux" {
		out, _ = exec.Command("journalctl", "--user", "-u", t.label+".service", "-n", "60", "--no-pager", "-o", "cat").CombinedOutput()
	} else {
		b, _ := os.ReadFile(filepath.Join(t.root, "daemon.log"))
		ls := strings.Split(strings.TrimSpace(string(b)), "\n")
		out = []byte(strings.Join(ls[max(0, len(ls)-60):], "\n"))
	}
	fmt.Printf("  daemon log:\n%s\n", out)
}

// ---------- install ----------

func (t *h) install() error {
	home, _ := os.UserHomeDir()
	t.root = *rootFlag
	if t.root == "" {
		t.root = filepath.Join(home, ".lx", "l8c")
	}
	t.label = *labelFlag
	if t.label == "" {
		t.label = "dev.lease.test.l8c"
		if runtime.GOOS == "linux" {
			t.label = "leasel8c"
		}
	}
	if _, err := os.Stat(t.root); err == nil {
		return fmt.Errorf("%s exists; remove it after checking nothing of it runs", t.root)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	t.self = self
	bindir := filepath.Join(home, ".lx", "l8c-bin")
	os.MkdirAll(bindir, 0o755)
	t.bin, t.t3bin = filepath.Join(bindir, "lease"), filepath.Join(bindir, "lease-t3")
	for _, b := range [][2]string{{t.bin, "./cmd/lease"}, {t.t3bin, "./cmd/lease-t3"}} {
		cmd := exec.Command("go", "build", "-o", b[0], b[1])
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build %s: %v: %s", b[1], err, out)
		}
	}
	if err := os.MkdirAll(t.root, 0o700); err != nil {
		return err
	}
	ctl := filepath.Join(t.root, "fault")
	os.WriteFile(ctl, nil, 0o600)
	t.env = append(os.Environ(), "LEASE_ROOT="+t.root, "LEASE_OWNER="+t.owner(), "LEASE_FAULT_CTL="+ctl)
	t.env = slices.DeleteFunc(t.env, func(kv string) bool { return strings.HasPrefix(kv, "T3CODE_THREAD_ID=") })
	if out, err := t.lease("setup", "--label", t.label); err != nil {
		return fmt.Errorf("lease setup: %v: %s", err, out)
	}
	if err := t.appendConfig("[spawn]\ndrop_env = [\"T3CODE_THREAD_ID\", \"L8C_DROP\"]\n"); err != nil {
		return err
	}
	// a scratch checkout with the suite's recipes
	t.co = filepath.Join(t.root, "co")
	os.MkdirAll(t.co, 0o700)
	if out, err := exec.Command("git", "-C", t.co, "init", "-q").CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %v: %s", err, out)
	}
	return os.WriteFile(filepath.Join(t.co, "lease.toml"), []byte(t.recipes()), 0o600)
}

// appendConfig adds TOML to the machine config, merging a table setup
// already wrote.
func (t *h) appendConfig(s string) error {
	path := filepath.Join(t.root, "config.toml")
	b, _ := os.ReadFile(path)
	text := string(b)
	if strings.Contains(text, "[spawn]") && strings.HasPrefix(s, "[spawn]") {
		text = strings.Replace(text, "drop_env = [\"T3CODE_THREAD_ID\"]", "drop_env = [\"T3CODE_THREAD_ID\", \"L8C_DROP\"]", 1)
	} else {
		text += "\n" + s
	}
	return os.WriteFile(path, []byte(text), 0o600)
}

func (t *h) recipes() string {
	return fmt.Sprintf(`lease = 1

[recipe.web]
summary = "a server on a band port"
ports = ["web"]
export = { WEB = "http://127.0.0.1:${port.web}" }

[[recipe.web.step]]
proc = "srv"
run = [%[1]q, "helper", "serve", "${port.web}", %[2]q]
ready = "http:web/"

[recipe.up]
summary = "a launcher whose leaves serve; a graceful stop that keeps data"
dirs = ["home"]
ports = ["web"]
export = { WEB = "${out.url}" }

[[recipe.up.step]]
job = "up"
run = [%[1]q, "helper", "launch", "${port.web}", "${dir.home}", %[2]q]
leaves = true
converges = false
output = "json"
stop = [%[1]q, "helper", "stophook", "${dir.home}"]

[recipe.svc]
summary = "a server; the e3 leg calls lease-client/1 from an exec in it"
env = { LEASE_ROOT = %[3]q }
ports = ["web"]

[[recipe.svc.step]]
proc = "srv"
run = [%[1]q, "helper", "serve", "${port.web}", %[2]q]
ready = "tcp:web"

[recipe.pair]
summary = "a lease whose only step is a need"
needs = { srv = { recipe = "web" } }
export = { WEB = "${need.srv.WEB}" }

[recipe.env]
summary = "dumps its environment"
dirs = ["data"]
env = { T3CODE_THREAD_ID = "from-recipe", L8C_DROP = "from-recipe", L8C_KEEP = "kept" }

[[recipe.env.step]]
proc = "dump"
run = [%[1]q, "helper", "envdump", "${dir.data}/env", %[2]q]
`, t.self, t.token, t.root)
}

func (t *h) teardown() {
	if *keep {
		fmt.Println("l8check: kept", t.root)
		return
	}
	t.clean()
	t.lease("setup", "--uninstall", "--label", t.label)
	exec.Command("pkill", "-f", t.token).Run() // only this run's own helpers carry its token
	os.RemoveAll(t.root)
}

// t3Prefix is the owner form lease-t3 serves: setup adds it as a source,
// so a get as an owner of a scheme no source serves is refused (§5.3).
const t3Prefix = "t3:thread/"

// owner is the suite's owner: a thread T3 has no record of, which lease-t3
// answers in shadow mode and the daemon never ends.
func (t *h) owner() string { return t3Prefix + t.token }

// ---------- running lease ----------

// lease runs one CLI call in the scratch checkout and returns its stdout
// and stderr together.
func (t *h) lease(args ...string) (string, error) {
	return t.leaseIn(t.co, args...)
}

func (t *h) leaseIn(dir string, args ...string) (string, error) {
	cmd := exec.Command(t.bin, args...)
	cmd.Env = t.env
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func kv(out, key string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return v
		}
	}
	return ""
}

type stateT struct {
	Pid    int `json:"pid"`
	Leases []struct {
		ID, Name, Key, State, Owner string
		Runs                        map[string]string
		Ports                       map[string]uint16
	} `json:"leases"`
	Calls []string `json:"calls"`
}

func (t *h) state() (stateT, error) {
	out, err := t.lease("state")
	var s stateT
	if err != nil {
		return s, fmt.Errorf("state: %v: %s", err, out)
	}
	return s, json.Unmarshal([]byte(out), &s)
}

// clean removes every lease the suite made and waits until the daemon has
// no lease and no call.
func (t *h) clean() error {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		s, err := t.state()
		if err != nil {
			return err
		}
		if len(s.Leases) == 0 && len(s.Calls) == 0 {
			return nil
		}
		for _, l := range s.Leases {
			if l.State != "deleting" && strings.HasPrefix(l.Owner, t3Prefix+"l8c") {
				t.lease("rm", l.ID)
			}
		}
		time.Sleep(200 * time.Millisecond) // a bounded wait for the deletes to end
	}
	s, _ := t.state()
	return fmt.Errorf("leases or calls left: %+v", s)
}

// zero: with nothing leased the daemon exits, and no process of this run
// is left: no daemon of this install, no helper with the run's token.
func (t *h) zero() error {
	deadline := time.Now().Add(15 * time.Second)
	for {
		left := t.daemons()
		helpers := pgrep(t.token)
		if len(left) == 0 && len(helpers) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("left after the idle exit: daemons %v, helpers %v", left, helpers)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// daemons are this install's daemon processes.
func (t *h) daemons() []int { return pgrep(t.bin + " daemon") }

// psOf describes processes for a failure.
func psOf(pids []int) string {
	var args []string
	for _, p := range pids {
		args = append(args, strconv.Itoa(p))
	}
	out, _ := exec.Command("ps", "-o", "pid=,ppid=,pgid=,command=", "-p", strings.Join(args, ",")).Output()
	return strings.TrimSpace(string(out))
}

func pgrep(pattern string) []int {
	out, _ := exec.Command("pgrep", "-f", pattern).Output()
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if n, err := strconv.Atoi(f); err == nil && n != os.Getpid() {
			pids = append(pids, n)
		}
	}
	return pids
}

// ---------- legs ----------

func legIdle(t *h) error {
	// the ls is answered by an activation, which then exits: at once on
	// Linux, after the 1 s floor on the Mac
	if out, err := t.lease("ls"); err != nil {
		return fmt.Errorf("ls: %v: %s", err, out)
	}
	return t.zero()
}

func legDropEnv(t *h) error {
	t.env = append(t.env, "T3CODE_THREAD_ID=from-caller", "L8C_DROP=from-caller")
	defer func() { t.env = t.env[:len(t.env)-2] }()
	out, err := t.lease("get", "env")
	if err != nil {
		return fmt.Errorf("get env: %v: %s", err, out)
	}
	id := kv(out, "LEASE")
	key := id[strings.LastIndexByte(id, '-')+1:]
	envFile := filepath.Join(t.root, key, "data", "env")
	step, err := check.WaitFile(envFile, 10*time.Second)
	if err != nil {
		return err
	}
	ex, err := t.lease("exec", id, "--", "/usr/bin/env")
	if err != nil {
		return fmt.Errorf("exec env: %v: %s", err, ex)
	}
	spawned := filepath.Join(t.root, key, "data", "spawned")
	api, err := t.leaseIn(t.co, "exec", id, "--", t.self, "helper", "apispawn", t.bin, t.root, spawned, t.token)
	if err != nil {
		return fmt.Errorf("client spawn: %v: %s", err, api)
	}
	sp, err := check.WaitFile(spawned, 10*time.Second)
	if err != nil {
		return err
	}
	for what, env := range map[string]string{"step": step, "exec": ex, "spawn": sp} {
		for _, v := range []string{"T3CODE_THREAD_ID=", "L8C_DROP="} {
			if strings.Contains(env, v) {
				return fmt.Errorf("%s carries %s", what, v)
			}
		}
		if !strings.Contains(env, "TMPDIR="+t.root) {
			return fmt.Errorf("%s has no TMPDIR under the root", what)
		}
		if what != "spawn" && !strings.Contains(env, "L8C_KEEP=kept") {
			return fmt.Errorf("%s lacks the recipe's env", what)
		}
	}
	fmt.Println("  T3CODE_THREAD_ID and L8C_DROP absent from a step's, an exec's and a client spawn's environment")
	return nil
}

func legShedPort(t *h) error {
	out, err := t.lease("get", "web")
	if err != nil {
		return fmt.Errorf("get web: %v: %s", err, out)
	}
	id, web := kv(out, "LEASE"), kv(out, "WEB")
	addr := strings.TrimPrefix(web, "http://")
	if c, err := net.DialTimeout("tcp", addr, time.Second); err != nil {
		return fmt.Errorf("ready port %s: %v", addr, err)
	} else {
		c.Close()
	}
	if out, err := t.lease("stop", id); err != nil {
		return fmt.Errorf("stop: %v: %s", err, out)
	}
	var worst time.Duration
	for i := 0; i < 20; i++ {
		t0 := time.Now()
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		d := time.Since(t0)
		if err == nil {
			c.Close()
			return fmt.Errorf("shed port %s accepted a connection", addr)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("shed port %s: %v after %v, not refused", addr, err, d)
		}
		worst = max(worst, d)
	}
	if worst > 50*time.Millisecond {
		return fmt.Errorf("refused after up to %v", worst)
	}
	fmt.Printf("  shed port %s refused 20/20, slowest in %.2f ms\n", addr, float64(worst.Microseconds())/1000)
	out, err = t.lease("get", "web")
	if err != nil || kv(out, "WEB") != web {
		return fmt.Errorf("resume: %v: %s (port moved from %s)", err, out, web)
	}
	return nil
}

func legExecKill(t *h) error {
	out, err := t.lease("get", "web")
	if err != nil {
		return fmt.Errorf("get web: %v: %s", err, out)
	}
	id := kv(out, "LEASE")
	mark := t.token + "-exec"
	cmd := exec.Command(t.bin, "exec", id, "--", "/bin/sh", "-c", "sleep 100123 & "+t.self+" helper sleep "+mark+"; wait")
	cmd.Env, cmd.Dir = t.env, t.co
	if err := cmd.Start(); err != nil {
		return err
	}
	for deadline := time.Now().Add(10 * time.Second); len(pgrep(mark)) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			return errors.New("the exec's command never started")
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	t0 := time.Now()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		left := append(pgrep(mark), pgrep("sleep 100123")...)
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the call's processes %v outlive its killed CLI", left)
		}
	}
	fmt.Printf("  the killed CLI's command and its background sleep gone %.0f ms after the kill\n", float64(time.Since(t0).Milliseconds()))
	s, _ := t.state()
	for deadline := time.Now().Add(10 * time.Second); len(s.Calls) > 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		s, _ = t.state()
	}
	if len(s.Calls) > 0 {
		return fmt.Errorf("calls left: %v", s.Calls)
	}
	return nil
}

// legE3 checks what eve's E3 found. A client's release of a running proc
// leaves the lease ready, however its exit and its stop's answer race (eve
// saw a degrade 1 time in 2). A lease's rm deletes its need's child, which
// nothing else holds (eve's test-db child stayed ready for 39 minutes).
func legE3(t *h) error {
	out, err := t.lease("get", "svc")
	if err != nil {
		return fmt.Errorf("get svc: %v: %s", err, out)
	}
	id := kv(out, "LEASE")
	api := func(method, body string) (string, error) {
		return t.lease("exec", id, "--", t.bin, "api", method, body)
	}
	out, err = api("port", `{"name":"x"}`)
	var port struct{ Port int }
	if err != nil || json.Unmarshal([]byte(lastLine(out)), &port) != nil || port.Port == 0 {
		return fmt.Errorf("api port: %v: %s", err, out)
	}
	argv, _ := json.Marshal([]string{t.self, "helper", "serve", strconv.Itoa(port.Port), t.token})
	const rounds = 10
	for i := 1; i <= rounds; i++ {
		if out, err := api("spawn", fmt.Sprintf(`{"name":"xs","argv":%s,"ready":"tcp:%d"}`, argv, port.Port)); err != nil {
			return fmt.Errorf("round %d: api spawn: %v: %s", i, err, out)
		}
		if out, err := api("release", `{"name":"xs"}`); err != nil {
			return fmt.Errorf("round %d: api release: %v: %s", i, err, out)
		}
		if st := t.leaseState(id); st != "ready" {
			return fmt.Errorf("round %d of %d: after a release the lease is %s, want ready", i, rounds, st)
		}
	}
	fmt.Printf("  %d spawns and releases of a proc: the lease stayed ready\n", rounds)

	out, err = t.lease("get", "pair")
	if err != nil {
		return fmt.Errorf("get pair: %v: %s", err, out)
	}
	parent := kv(out, "LEASE")
	if st := t.leaseState(""); st != "ready" {
		return fmt.Errorf("the child pair.srv is %q after get pair, want ready", st)
	}
	if out, err := t.lease("rm", parent); err != nil {
		return fmt.Errorf("rm %s: %v: %s", parent, err, out)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		st := t.leaseState("")
		if st == "" || st == "deleting" {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the child pair.srv is %s 10 s after rm %s, want deleted", st, parent)
		}
	}
	fmt.Printf("  rm %s deleted its need's child pair.srv\n", parent)
	return nil
}

// leaseState is the state of the lease with this id, or with id "" of the
// child pair.srv; "" when there is none.
func (t *h) leaseState(id string) string {
	s, err := t.state()
	if err != nil {
		return "unreadable: " + err.Error()
	}
	for _, l := range s.Leases {
		if l.ID == id || id == "" && l.Name == "pair.srv" {
			return l.State
		}
	}
	return ""
}

// ---------- faults ----------

// scenario runs, with the daemon possibly killed at any point: a lease
// get, then a lease run and an exec holding it while a launcher lease is
// got, shed, resumed and removed; then the first lease is removed. Every
// CLI must succeed, the run's and the exec's commands run to their end,
// and nothing is left.
func (t *h) scenario(dir string) error {
	os.MkdirAll(dir, 0o700)
	out, err := t.lease("get", "web")
	if err != nil {
		return fmt.Errorf("get web: %v: %s", err, out)
	}
	web := kv(out, "LEASE")
	srv := t.srvPid(web)
	if srv == 0 {
		return fmt.Errorf("%s has no server up", web)
	}
	a := exec.Command(t.bin, "run", web, "--", "/bin/sh", "-c", t.self+" helper fetch \"$WEB\" "+filepath.Join(dir, "run.out")+" 2500 "+t.token)
	b := exec.Command(t.bin, "exec", web, "--", "/bin/sh", "-c", t.self+" helper fetch - "+filepath.Join(dir, "exec.out")+" 2500 "+t.token)
	var aout, bout bytes.Buffer
	for _, c := range []*exec.Cmd{a, b} {
		c.Env, c.Dir = t.env, t.co
		c.WaitDelay = 10 * time.Second // a pipe some other process holds fails the wait, never hangs it
	}
	a.Stdout, a.Stderr = &aout, &aout
	b.Stdout, b.Stderr = &bout, &bout
	if err := a.Start(); err != nil {
		return err
	}
	if err := b.Start(); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	steps := [][]string{{"get", "up"}, {"stop", ""}, {"get", "up"}, {"rm", ""}}
	var up string
	for _, st := range steps {
		args := st
		if st[1] == "" {
			args = []string{st[0], up}
		}
		t1 := time.Now()
		out, err := t.lease(args...)
		if os.Getenv("L8C_TRACE") != "" {
			fmt.Printf("    %s: %v\n", strings.Join(args, " "), time.Since(t1).Round(time.Millisecond))
		}
		if err != nil {
			a.Process.Kill()
			b.Process.Kill()
			a.Wait()
			b.Wait()
			return fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, out)
		}
		if st[0] == "get" {
			up = kv(out, "LEASE")
		}
	}
	errA, errB := waitFor(a, 3*time.Minute), waitFor(b, 3*time.Minute)
	if errA != nil {
		return fmt.Errorf("lease run: %v: %s", errA, aout.String())
	}
	if errB != nil {
		return fmt.Errorf("lease exec: %v: %s", errB, bout.String())
	}
	for _, f := range []string{"run.out", "exec.out"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || string(b) != "started\nok\n" {
			return fmt.Errorf("%s: %q %v: each command must start once and run to its end", f, b, err)
		}
	}
	if pid := t.srvPid(web); pid != srv {
		return fmt.Errorf("the server of %s was pid %d and is %d: it was restarted, not adopted", web, srv, pid)
	}
	t1 := time.Now()
	if out, err := t.lease("rm", web); err != nil {
		return fmt.Errorf("rm %s: %v: %s", web, err, out)
	}
	if os.Getenv("L8C_TRACE") != "" {
		fmt.Printf("    rm web: %v\n", time.Since(t1).Round(time.Millisecond))
	}
	return nil
}

// waitFor waits for a command, at most d; past it the command is killed
// and the wait fails, so a hang fails the leg instead of the suite.
func waitFor(c *exec.Cmd, d time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		c.Process.Kill()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
		return fmt.Errorf("%s did not end within %v", strings.Join(c.Args, " "), d)
	}
}

// legMemory checks the memory floor and OOM priority on the real OS
// (design §4.4, §6). On Linux: a run's command, a leased process and an
// exec's command each read oom_score_adj 1000, the default, whatever the
// suite itself inherited. On both: ls --all shows the machine's reading,
// and a floor above the machine's memory, a reading that is always low,
// holds a new top-level run until its --max, which names the reason.
func legMemory(t *h) error {
	if runtime.GOOS == "linux" {
		own, _ := os.ReadFile("/proc/self/oom_score_adj")
		out, err := t.lease("run", "--", "cat", "/proc/self/oom_score_adj")
		if err != nil || firstLine(out) != "1000" {
			return fmt.Errorf("a run's command reads oom_score_adj %q, %v; want 1000", out, err)
		}
		got, err := t.lease("get", "web")
		if err != nil {
			return fmt.Errorf("get web: %v: %s", err, got)
		}
		id := kv(got, "LEASE")
		srv, _ := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", t.srvPid(id)))
		if strings.TrimSpace(string(srv)) != "1000" {
			return fmt.Errorf("the leased server reads oom_score_adj %q, want 1000", srv)
		}
		ex, err := t.lease("exec", id, "--", "cat", "/proc/self/oom_score_adj")
		if err != nil || firstLine(ex) != "1000" {
			return fmt.Errorf("an exec's command reads oom_score_adj %q, %v; want 1000", ex, err)
		}
		fmt.Printf("  a run's command, a leased server and an exec's command at oom_score_adj 1000; the suite inherited %s\n", strings.TrimSpace(string(own)))
		if err := t.clean(); err != nil {
			return err
		}
	} else {
		fmt.Println("  macOS has no OOM score a process may set: nothing to raise")
	}
	ls, err := t.lease("ls", "--all")
	if err != nil || !strings.Contains(ls, "memory: ") || !strings.Contains(ls, "available, floor ") {
		return fmt.Errorf("ls --all shows no memory reading: %v\n%s", err, ls)
	}
	for _, l := range strings.Split(ls, "\n") {
		if strings.HasPrefix(l, "memory: ") {
			fmt.Println("  " + l)
		}
	}
	if err := t.zero(); err != nil { // the next activation reads the floor below
		return err
	}
	path := filepath.Join(t.root, "config.toml")
	was, _ := os.ReadFile(path)
	defer os.WriteFile(path, was, 0o600)
	if err := t.appendConfig("[memory]\nfloor = \"1T\"\n"); err != nil {
		return err
	}
	out, err := t.lease("run", "--max", "2", "--", "true")
	if exitOf(err) != 3 || !strings.Contains(out, "lease: waiting: memory: ") || !strings.Contains(out, "floor 1024.0 GiB") {
		return fmt.Errorf("a run below a 1T floor: exit %d, want 3 with the memory line:\n%s", exitOf(err), out)
	}
	fmt.Println("  below the floor: " + firstLine(out))
	if err := t.clean(); err != nil {
		return err
	}
	return t.zero() // the config goes back before the next activation reads it
}

// legMemFit: a run is let in by the memory its command recorded, not by one
// floor check. Both runs fit above the floor alone and not together, and
// the machine stays above the floor throughout, so the floor alone never
// holds either: before memory.json the second ran beside the first.
func legMemFit(t *h) error {
	ls, err := t.lease("ls", "--all")
	if err != nil {
		return fmt.Errorf("ls --all: %v: %s", err, ls)
	}
	var avail float64
	for _, l := range strings.Split(ls, "\n") {
		if strings.HasPrefix(l, "memory: ") {
			fmt.Sscanf(l, "memory: %f GiB available", &avail)
		}
	}
	if avail < 10 {
		fmt.Printf("  skipped: the machine has %.1f GiB available, and the leg needs 10 GiB\n", avail)
		return nil
	}
	if err := t.zero(); err != nil { // the next activation reads the floor and memory.json below
		return err
	}
	cfg := filepath.Join(t.root, "config.toml")
	was, _ := os.ReadFile(cfg)
	defer os.WriteFile(cfg, was, 0o600)
	if err := t.appendConfig(fmt.Sprintf("[memory]\nfloor = \"%dM\"\n", int((avail-6)*1024))); err != nil {
		return err
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		return err
	}
	book := filepath.Join(t.root, "memory.json")
	defer os.Remove(book)
	b, _ := json.Marshal(map[string]int64{sleep + " 16": 4 << 30, sleep + " 3": 4 << 30})
	if err := os.WriteFile(book, b, 0o600); err != nil {
		return err
	}
	first := exec.Command(t.bin, "run", "--max", "600", "--", "sleep", "16")
	first.Env, first.Dir = t.env, t.co
	var fout bytes.Buffer
	first.Stdout, first.Stderr = &fout, &fout
	t0 := time.Now()
	if err := first.Start(); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	out, err := t.lease("run", "--max", "600", "--", "sleep", "3")
	second := time.Since(t0)
	if err != nil {
		first.Wait()
		return fmt.Errorf("the second run: %v: %s", err, out)
	}
	if err := first.Wait(); err != nil {
		return fmt.Errorf("the first run: %v: %s", err, fout.String())
	}
	fmt.Printf("  floor %.1f GiB under %.1f GiB available; the first run (16 s, 4 GiB recorded) and a second (3 s, 4 GiB) opened 2 s after it: the second ended %v after the first opened\n", avail-6, avail, second.Round(100*time.Millisecond))
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "lease: waiting") {
			fmt.Println("  " + l)
		}
	}
	switch {
	case second < 18*time.Second:
		return fmt.Errorf("the second run ended %v after the first opened: it ran beside the first, though both peaks do not fit above the floor", second.Round(time.Second))
	case !strings.Contains(out, "expected to take 4.0 GiB more, and this run 4.0 GiB"):
		return fmt.Errorf("the second run waited and did not say on what:\n%s", out)
	}
	if err := t.clean(); err != nil {
		return err
	}
	return t.zero() // the config and memory.json go back before the next activation reads them
}

func firstLine(s string) string { l, _, _ := strings.Cut(strings.TrimSpace(s), "\n"); return l }

// srvPid is the pid the daemon holds for a web lease's server.
func (t *h) srvPid(id string) int {
	s, err := t.state()
	if err != nil {
		return 0
	}
	for _, l := range s.Leases {
		if l.ID == id {
			var pid int
			fmt.Sscanf(l.Runs["srv"], "up, pid %d", &pid)
			return pid
		}
	}
	return 0
}

func legFaults(t *h) error {
	ctl := filepath.Join(t.root, "fault")
	points := func() []string {
		b, _ := os.ReadFile(ctl + ".log")
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	os.WriteFile(ctl+".log", nil, 0o600)
	os.WriteFile(ctl, []byte("0 0"), 0o600)
	if err := t.scenario(filepath.Join(t.root, "f0")); err != nil {
		return fmt.Errorf("the scenario without a fault: %w", err)
	}
	if err := t.clean(); err != nil {
		return err
	}
	if left := pgrep(t.token); len(left) > 0 {
		return fmt.Errorf("the scenario without a fault left: %s", psOf(left))
	}
	clean := points()
	n := len(clean)
	to := *faultTo
	if to == 0 || to > n {
		to = n
	}
	fmt.Printf("  the scenario passes %d fault points; killing the daemon at %d to %d\n", n, *faultFrom, to)
	killed, kinds := 0, map[string]int{}
	for k := *faultFrom; k <= to; k++ {
		os.WriteFile(ctl+".log", nil, 0o600)
		os.WriteFile(ctl, []byte(fmt.Sprintf("%d %d", k, k)), 0o600)
		dir := filepath.Join(t.root, "f"+strconv.Itoa(k))
		err := t.scenario(dir)
		os.WriteFile(ctl, []byte(fmt.Sprintf("%d 0", k)), 0o600)
		if err == nil {
			err = t.clean()
		}
		os.RemoveAll(dir)
		pts := points()
		pids := map[string]bool{}
		for _, p := range pts {
			if f := strings.Fields(p); len(f) == 3 {
				pids[f[0]] = true
				if f[1] == strconv.Itoa(k) && len(pids) == 1 {
					kinds[f[2]]++
				}
			}
		}
		if len(pids) > 1 {
			killed++
		}
		if err != nil {
			return fmt.Errorf("killed at point %d of %d: %w", k, n, err)
		}
		if left := pgrep(t.token); len(left) > 0 {
			return fmt.Errorf("killed at point %d: helpers left: %s", k, psOf(left))
		}
	}
	if runs := to - *faultFrom + 1; killed < runs-2 {
		return fmt.Errorf("the daemon was killed and relaunched in only %d of %d runs: fault injection did not fire", killed, runs)
	}
	fmt.Printf("  %d runs, the daemon killed and relaunched in %d; points by kind: %v; every CLI succeeded, every command ran to its end, nothing left\n", to-*faultFrom+1, killed, kinds)
	return nil
}

// legJournal: the 4 Dec shape, and a start that truly fails. Before, the
// first crash-looped the daemon, and every lease run waited on a socket no
// activation accepted.
func legJournal(t *h) error {
	if err := t.zero(); err != nil {
		return err // the next call activates a daemon over the journal written here
	}
	path := filepath.Join(t.root, "journal")
	good, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	defer os.WriteFile(path, good, 0o600)
	run := func() (string, int, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, t.bin, "run", "--", "true")
		cmd.Env, cmd.Dir = t.env, t.co
		t0 := time.Now()
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode(), time.Since(t0)
	}

	if err := os.WriteFile(path, append(bytes.Clone(good), make([]byte, 4096)...), 0o600); err != nil {
		return err
	}
	if out, code, took := run(); code != 0 {
		return fmt.Errorf("a zero tail: lease run exited %d after %v: %s", code, took.Round(time.Millisecond), out)
	}
	copies, _ := filepath.Glob(path + ".torn-*")
	if len(copies) != 1 {
		return fmt.Errorf("a zero tail: copies of the cut %v, want one", copies)
	}
	if kept, _ := os.ReadFile(copies[0]); !bytes.Equal(kept, make([]byte, 4096)) {
		return fmt.Errorf("%s holds %d bytes, want the 4096 zeros", copies[0], len(kept))
	}
	if after, _ := os.ReadFile(path); !bytes.HasPrefix(after, good) || bytes.Contains(after, make([]byte, 64)) {
		return fmt.Errorf("the journal after the cut is not its %d valid bytes and the run's records: %q", len(good), after)
	}
	os.Remove(copies[0])
	if err := t.zero(); err != nil {
		return err
	}

	newer := []byte(`{"l":{"State":{"t":"hibernating"}}}`)
	bad := bytes.Clone(good)
	if len(bad) == 0 {
		bad = []byte("lease-journal/2\n") // no record yet: the first activation wrote nothing
	}
	bad = binary.LittleEndian.AppendUint32(bad, uint32(len(newer)))
	bad = binary.LittleEndian.AppendUint32(bad, crc32.Checksum(newer, crc32.MakeTable(crc32.Castagnoli)))
	if err := os.WriteFile(path, append(bad, newer...), 0o600); err != nil {
		return err
	}
	out, code, took := run()
	if code != 7 || !strings.Contains(out, "lease: unavailable: the daemon cannot start: ") || !strings.Contains(out, "does not decode") || took > 5*time.Second {
		return fmt.Errorf("a record a newer release wrote: lease run exited %d after %v, want 7 at once with why: %s", code, took.Round(time.Millisecond), out)
	}
	fmt.Printf("  a zero tail started and was kept beside the journal; a start that failed answered lease run in %v: %s", took.Round(time.Millisecond), out)
	if err := os.WriteFile(path, good, 0o600); err != nil {
		return err
	}
	if out, err := t.lease("ls"); err != nil {
		return fmt.Errorf("ls once the journal was mended: %v: %s", err, out)
	}
	return nil
}

// ---------- shadow mode ----------

// legShadow: a lease whose owner lease-t3 answers for keeps running, its
// answers journaled in shadow.jsonl and ignored by grades (L8).
func legShadow(t *h) error {
	env := t.env
	t.env = append(slices.Clone(env), "LEASE_OWNER="+*shadowOwner)
	defer func() { t.env = env }()
	out, err := t.lease("get", "web")
	if err != nil {
		return fmt.Errorf("get web as %s: %v: %s", *shadowOwner, err, out)
	}
	id := kv(out, "LEASE")
	var line map[string]any
	for deadline := time.Now().Add(20 * time.Second); line == nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.New("no shadow answer for the owner in shadow.jsonl")
		}
		t.lease("ls") // each CLI connection asks the owners again (§5.3)
		b, _ := os.ReadFile(filepath.Join(t.root, "shadow.jsonl"))
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) == nil && m["owner"] == *shadowOwner {
				line = m
			}
		}
	}
	if *shadowWant != "" && line["phase"] != *shadowWant {
		return fmt.Errorf("lease-t3 answered %v (%v) for %s, want %s", line["phase"], line["why"], *shadowOwner, *shadowWant)
	}
	s, err := t.state()
	if err != nil {
		return err
	}
	for _, l := range s.Leases {
		if l.ID == id && l.State != "ready" {
			return fmt.Errorf("%s is %s after a shadow answer %v: grades must ignore it", id, l.State, line["phase"])
		}
	}
	fmt.Printf("  lease-t3 answered %v (%v) for %s; the lease stays ready\n", line["phase"], line["why"], id)
	if out, err := t.lease("rm", id); err != nil {
		return fmt.Errorf("rm: %v: %s", err, out)
	}
	return nil
}

// ---------- quiet (Daedalus) ----------

func legQuiet(t *h) error {
	// the plain run must outlast the head's window inside the quiet call's
	// hold, or a run let in at LightWaitMax would also start as it ends
	if min := time.Duration(core.LightWaitMax)*time.Second + 15*time.Second; *quietDur < min {
		return fmt.Errorf("-quiet-for %v is too short: the quiet call must last at least %v to tell a whole-hold wait from a %ds one", *quietDur, min, core.LightWaitMax)
	}
	dir := filepath.Join(t.root, "quiet")
	os.MkdirAll(dir, 0o700)
	chrome := chromePath()
	ff, _ := exec.LookPath("ffmpeg")
	work := []string{
		"set -e",
		fmt.Sprintf("%s get web > %s/get.out", t.bin, dir),
		fmt.Sprintf("%s run web -- /bin/sh -c 'echo nested > %s/nested.out'", t.bin, dir),
	}
	if chrome != "" {
		work = append(work, fmt.Sprintf("%q --headless=new --disable-gpu --no-first-run --user-data-dir=%s/chrome --screenshot=%s/shot.png about:blank >/dev/null 2>&1 || true", chrome, dir, dir))
	}
	if ff != "" {
		work = append(work, fmt.Sprintf("%s -loglevel error -y -f lavfi -i testsrc=duration=10:size=640x360:rate=30 %s/out.mp4", ff, dir))
	}
	work = append(work, fmt.Sprintf("while [ $(( $(date +%%s) - $(cat %s/q.start) )) -lt %d ]; do sleep 1; done", dir, int(quietDur.Seconds())))
	os.WriteFile(filepath.Join(dir, "q.start"), []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
	q := exec.Command(t.bin, "run", "--quiet", "--max", "3600", "--", "/bin/sh", "-c", strings.Join(work, "\n"))
	q.Env, q.Dir = t.env, t.co
	var qout bytes.Buffer
	q.Stdout, q.Stderr = &qout, &qout
	t0 := time.Now()
	if err := q.Start(); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	held := ""
	for deadline := time.Now().Add(10 * time.Second); held == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		ls, _ := t.lease("ls", "--all")
		for _, l := range strings.Split(ls, "\n") {
			if strings.Contains(l, "quiet:") && strings.Contains(l, " held ") {
				held = strings.TrimSpace(l)
			}
		}
	}
	if held == "" {
		return fmt.Errorf("the quiet call is not held 13s after its open")
	}
	// keeps the machine: its work has no record yet. A reserve: a plain run
	// whose recorded use fits beside it starts at once (I18)
	reserve := strings.Contains(held, "keeps ")
	rOpen := time.Now()
	r := exec.Command(t.bin, "run", "--max", "3600", "--", "/bin/sh", "-c", fmt.Sprintf("date +%%s > %s/render.start", dir))
	r.Env, r.Dir = t.env, t.co
	var rout bytes.Buffer
	r.Stdout, r.Stderr = &rout, &rout
	if err := r.Start(); err != nil {
		return err
	}
	// a render started outside lease is outside load: it runs at once
	o := exec.Command("/bin/sh", "-c", fmt.Sprintf("date +%%s > %s/outside.start", dir))
	oStart := time.Now()
	if err := o.Run(); err != nil {
		return err
	}
	oTook := time.Since(oStart)
	if oTook > 5*time.Second {
		return fmt.Errorf("a render outside lease took %v: it was held off", oTook)
	}
	if err := q.Wait(); err != nil {
		return fmt.Errorf("the quiet call: %v: %s", err, qout.String())
	}
	qd := time.Since(t0)
	if err := r.Wait(); err != nil {
		return fmt.Errorf("the plain run: %v: %s", err, rout.String())
	}
	if qd > *quietDur+90*time.Second {
		return fmt.Errorf("the quiet call took %v for %v of work: it waited on itself", qd, *quietDur)
	}
	rs, _ := os.ReadFile(filepath.Join(dir, "render.start"))
	rsec, _ := strconv.ParseInt(strings.TrimSpace(string(rs)), 10, 64)
	// The quiet call is held from its open on an idle test install. Keeping
	// the machine, the plain run opened after it starts only once its whole
	// run has ended; beside a reserve, the plain run of a fraction of a core
	// starts at once.
	qEnd := t0.Add(qd).Unix()
	switch {
	case reserve && rsec > rOpen.Unix()+5:
		return fmt.Errorf("the plain run started %ds after it opened beside %q: want it to start at once", rsec-rOpen.Unix(), held)
	case !reserve && (rsec < qEnd-2 || rsec > qEnd+5):
		return fmt.Errorf("the plain run started %ds after it opened, the quiet call ended %ds after it: want it to start as the quiet call ended", rsec-rOpen.Unix(), qEnd-rOpen.Unix())
	}
	// work outside this test install is other work: on a busy machine the
	// quiet call's end says so
	for _, l := range strings.Split(qout.String(), "\n") {
		if strings.HasPrefix(l, "WARN=quiet disturbed by other work") {
			fmt.Printf("  %s\n", l)
		}
	}
	for _, f := range []string{"get.out", "nested.out"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return fmt.Errorf("the quiet call's %s: %v", f, err)
		}
	}
	if !strings.Contains(qout.String(), "load=") {
		return fmt.Errorf("the quiet call's result carries no load stamp: %s", qout.String())
	}
	extra := []string{}
	if chrome != "" {
		if _, err := os.Stat(filepath.Join(dir, "shot.png")); err == nil {
			extra = append(extra, "Chrome")
		}
	}
	if ff != "" {
		extra = append(extra, "ffmpeg")
	}
	fmt.Printf("  %s\n  quiet call of %v with a get, a nested run and %v in its tree took %v; the plain run waited %ds on it; the outside render ran in %v; %s",
		held, *quietDur, extra, qd.Round(time.Second), rsec-rOpen.Unix(), oTook.Round(time.Millisecond), lastLine(qout.String()))
	return nil
}

// ---------- reserve ----------

// legReserve: a quiet run keeps the cores its recorded work needs, not the
// machine; --alone keeps the machine.
func legReserve(t *h) error {
	if err := t.zero(); err != nil { // the next activation reads work.json below
		return err
	}
	path := filepath.Join(t.root, "work.json")
	book := map[string]int{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &book)
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		return err
	}
	sh, _ := filepath.Abs("/bin/sh")
	book[sleep+" 25"] = 900 // one core, so a reserve of two
	book[sh+" -c"] = 500
	b, _ := json.Marshal(book)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	for _, alone := range []bool{false, true} {
		args := []string{"run", "--quiet", "--max", "600"}
		if alone {
			args = append(args, "--alone")
		}
		q := exec.Command(t.bin, append(args, "--", "sleep", "25")...)
		q.Env, q.Dir = t.env, t.co
		var qout bytes.Buffer
		q.Stdout, q.Stderr = &qout, &qout
		t0 := time.Now()
		if err := q.Start(); err != nil {
			return err
		}
		held := ""
		for time.Since(t0) < 10*time.Second && held == "" {
			time.Sleep(200 * time.Millisecond)
			ls, _ := t.lease("ls", "--all")
			for _, l := range strings.Split(ls, "\n") {
				if strings.Contains(l, "quiet:") && strings.Contains(l, "held") {
					held = strings.TrimSpace(l)
				}
			}
		}
		if held == "" {
			q.Process.Kill()
			q.Wait()
			return fmt.Errorf("the quiet run (alone %v) is not held 10s after its open: %s", alone, qout.String())
		}
		rOpen := time.Now()
		out, err := t.lease("run", "--max", "600", "--", "/bin/sh", "-c", "true")
		waited := time.Since(rOpen)
		if err != nil {
			q.Wait()
			return fmt.Errorf("the plain run: %v: %s", err, out)
		}
		if err := q.Wait(); err != nil {
			return fmt.Errorf("the quiet run: %v: %s", err, qout.String())
		}
		qEnd := time.Since(rOpen)
		fmt.Printf("  %s\n  a plain run beside it waited %v; the quiet run ended %v after its open\n", held, waited.Round(100*time.Millisecond), qEnd.Round(100*time.Millisecond))
		switch {
		case !alone && waited > 5*time.Second:
			return fmt.Errorf("a plain run of half a core waited %v beside a quiet run that keeps two cores: want it to start at once", waited.Round(time.Second))
		case !alone && !strings.Contains(held, "keeps 2 of "):
			return fmt.Errorf("the quiet run recorded at one core shows no reserve of two: %s", held)
		case alone && waited < qEnd-3*time.Second:
			return fmt.Errorf("a plain run started %v after its open beside a quiet --alone run that ended %v after it: want it to wait it out", waited.Round(time.Second), qEnd.Round(time.Second))
		}
	}
	return nil
}

// ---------- maxwait ----------

// legMaxWait: a run with no --max waits out the quiet hold that keeps it
// back, however long, and tells its caller at 10 s what it waits on.
func legMaxWait(t *h) error {
	const hold = 130 // seconds: past the 100 s default of d1ad54c
	q := exec.Command(t.bin, "run", "--quiet", "--alone", "--max", "600", "--", "sleep", strconv.Itoa(hold))
	q.Env, q.Dir = t.env, t.co
	var qout bytes.Buffer
	q.Stdout, q.Stderr = &qout, &qout
	t0 := time.Now()
	if err := q.Start(); err != nil {
		return err
	}
	for {
		ls, _ := t.lease("ls", "--all")
		if strings.Contains(ls, "held") && strings.Contains(ls, "quiet:") {
			break
		}
		if time.Since(t0) > 10*time.Second {
			q.Process.Kill()
			q.Wait()
			return fmt.Errorf("the quiet run is not held 10s after its open: %s", qout.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	rOpen := time.Now()
	out, err := t.lease("run", "--", "/bin/sh", "-c", "true")
	waited := time.Since(rOpen)
	qerr := q.Wait()
	qEnd := time.Since(rOpen)
	if qerr != nil {
		return fmt.Errorf("the quiet run: %v: %s", qerr, qout.String())
	}
	note := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "lease: waiting 10s: ") && note == "" {
			note = l
		}
	}
	fmt.Printf("  a plain run with no --max beside a %ds quiet --alone hold: exit %d after %v; the hold ended %v after its open\n  %s\n", hold, exitOf(err), waited.Round(time.Second), qEnd.Round(time.Second), note)
	switch {
	case err != nil:
		return fmt.Errorf("the plain run with no --max: exit %d after %v, want it to wait out the hold and run: %s", exitOf(err), waited.Round(time.Second), out)
	case waited < qEnd-3*time.Second:
		return fmt.Errorf("the plain run started %v after its open, before the hold ended at %v", waited.Round(time.Second), qEnd.Round(time.Second))
	case !strings.Contains(note, "quiet"):
		return fmt.Errorf("the plain run said nothing at 10 s about the hold it waited on: %s", out)
	}
	return nil
}

// ---------- owner ----------

// legOwner: a lease no source can answer for is refused at its get, and
// one already made is listed by lease doctor (§5.3).
func legOwner(t *h) error {
	env := t.env
	defer func() { t.env = env }()
	t.env = append(slices.Clone(env), "LEASE_OWNER=builder:l8c-"+t.token)
	out, err := t.lease("get", "web")
	fmt.Printf("  get as builder:l8c-…: exit %d: %s\n", exitOf(err), firstLine(out))
	if exitOf(err) != 2 || !strings.Contains(out, `no owner source serves "builder"`) || !strings.Contains(out, "t3:thread/$T3CODE_THREAD_ID") {
		if id := kv(out, "LEASE"); id != "" {
			t.lease("rm", id)
		}
		return fmt.Errorf("a get as an owner no source serves: exit %d, want 2 naming t3:thread/$T3CODE_THREAD_ID: %s", exitOf(err), out)
	}
	t.env = env // the suite's own owner: a thread T3 has no record of
	out, err = t.lease("get", "web")
	if err != nil {
		return fmt.Errorf("get web as %s: %v: %s", t.owner(), err, out)
	}
	id := kv(out, "LEASE")
	doc, _ := t.lease("doctor", "--label", t.label)
	line := ""
	for _, l := range strings.Split(doc, "\n") {
		if strings.Contains(l, "lease "+id+" ") {
			line = l
		}
	}
	fmt.Printf("  %s\n", line)
	if _, err := t.lease("rm", id); err != nil {
		return err
	}
	if !strings.Contains(line, "no such thread in T3's record") {
		return fmt.Errorf("lease doctor does not list %s, whose owner T3 has no record of:\n%s", id, doc)
	}
	return nil
}

// ---------- place ----------

// legPlace: a heavy command no lease.toml declares is placed by this
// machine's own entry; a light one is not.
func legPlace(t *h) error {
	if err := t.zero(); err != nil { // the next activation reads the config below
		return err
	}
	path := filepath.Join(t.root, "config.toml")
	was, _ := os.ReadFile(path)
	defer os.WriteFile(path, was, 0o600)
	const peer = "l8c-nopeer.invalid" // .invalid never resolves (RFC 6761): nothing leaves this machine
	if err := t.appendConfig("[place]\npeers = [\"" + peer + "\"]\n[place.run.shell]\nmatch = \"sh -c\"\n[place.run.echo]\nmatch = \"echo\"\n"); err != nil {
		return err
	}
	work := filepath.Join(t.root, "work.json")
	wasWork, _ := os.ReadFile(work)
	defer os.WriteFile(work, wasWork, 0o600)
	echo, _ := exec.LookPath("echo")
	b, _ := json.Marshal(map[string]int{"/bin/sh -c": 3000, echo + " light": 500})
	if err := os.WriteFile(work, b, 0o600); err != nil {
		return err
	}
	heavy, err := t.lease("run", "--", "/bin/sh", "-c", "true")
	line := ""
	for _, l := range strings.Split(heavy, "\n") {
		if strings.HasPrefix(l, "lease: place: ") {
			line = l
		}
	}
	fmt.Printf("  a command recorded at 3 cores: %s\n", line)
	if err != nil || !strings.Contains(line, "not "+peer+": unreachable") {
		return fmt.Errorf("a heavy command matched by [place.run]: %v, want a placement decision naming %s:\n%s", err, peer, heavy)
	}
	light, err := t.lease("run", "--", "echo", "light")
	fmt.Printf("  a command recorded at 0.5 cores: %s\n", firstLine(light))
	if err != nil || strings.Contains(light, "lease: place: ") {
		return fmt.Errorf("a light command [place.run] matches: %v, want it run here undecided:\n%s", err, light)
	}
	return t.zero()
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return ls[len(ls)-1] + "\n"
}

func chromePath() string {
	for _, p := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/usr/bin/google-chrome", "/usr/bin/google-chrome-stable", "/usr/bin/chromium"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// ---------- bench ----------

func legBench(t *h) error {
	dir, target := t.co, "web"
	if *eveDir != "" {
		dir, target = *eveDir, "sandbox"
		// The bench may run before the eve leg, which copies the recipe too
		// (OVH, 1 Dec: a full run's bench found no recipe).
		if err := copyRecipe("eve.lease.toml", dir); err != nil {
			return err
		}
	}
	out, err := t.leaseIn(dir, "get", "--max", "900", target)
	if err != nil {
		return fmt.Errorf("get %s: %v: %s", target, err, out)
	}
	over := false
	for r := 1; r <= *benchRuns; r++ {
		load0 := check.LoadAvg()
		var ds []time.Duration
		for i := 0; i < *benchN; i++ {
			cmd := exec.Command(t.bin, "get", target)
			cmd.Env, cmd.Dir = t.env, dir
			t0 := time.Now()
			out, err := cmd.Output()
			d := time.Since(t0)
			if err != nil || !bytes.Contains(out, []byte("READY=reused")) {
				return fmt.Errorf("sample %d: %v: %s", i, err, out)
			}
			ds = append(ds, d)
		}
		p := func(q float64) time.Duration { return check.Quantile(ds, q) }
		v := "ok"
		if p(0.5) > 10*time.Millisecond || p(0.99) > 20*time.Millisecond {
			v, over = "OVER", true
		}
		fmt.Printf("  %s run %d: n=%d p50=%.2fms p99=%.2fms max=%.2fms load %s→%s/%d %s\n", target, r, *benchN,
			ms(p(0.5)), ms(p(0.99)), ms(p(1)), load0, check.LoadAvg(), runtime.NumCPU(), v)
	}
	if over && *benchGate {
		return errors.New("over the ready get's bound")
	}
	return nil
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// ---------- eve and gtm ----------

// copyRecipe puts the repo's recipe in the scratch checkout as lease.toml.
func copyRecipe(name, co string) error {
	b, err := os.ReadFile(filepath.Join("recipes", name))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(co, "lease.toml"), b, 0o600)
}

func legEve(t *h) error {
	if *eveDir == "" {
		return errors.New("-eve names no scratch checkout")
	}
	if err := copyRecipe("eve.lease.toml", *eveDir); err != nil {
		return err
	}
	out, err := t.leaseIn(*eveDir, "get", "--max", "900", "sandbox")
	if err != nil {
		return fmt.Errorf("start: %v: %s", err, out)
	}
	id, web, server := kv(out, "LEASE"), kv(out, "WEB"), kv(out, "SERVER")
	fmt.Printf("  started %s: WEB=%s SERVER=%s %s\n", id, web, server, kv(out, "READY"))
	key := id[strings.LastIndexByte(id, '-')+1:]
	homes, _ := filepath.Glob(filepath.Join(t.root, key, "home", "*-sandbox", "*", "home")) // eve's state folder
	if len(homes) != 1 {
		return fmt.Errorf("eve's home: %v", homes)
	}
	sentinel := filepath.Join(homes[0], "l8c-sentinel")
	os.WriteFile(sentinel, []byte(t.token+"\n"), 0o600)
	if out, err := t.leaseIn(*eveDir, "stop", id); err != nil {
		return fmt.Errorf("shed: %v: %s", err, out)
	}
	if refused(web) != nil {
		return fmt.Errorf("shed: %s still answers", web)
	}
	t0 := time.Now()
	out, err = t.leaseIn(*eveDir, "get", "--max", "900", "sandbox")
	if err != nil || kv(out, "WEB") != web {
		return fmt.Errorf("resume: %v: %s", err, out)
	}
	fmt.Printf("  shed, then resumed in %v on the same ports\n", time.Since(t0).Round(100*time.Millisecond))
	// degrade: kill eve's server, which eve's up started and nothing of
	// eve's restarts (its web dev server may restart itself); the next get
	// reports it, and the one after recovers by stop then up, keeping data
	pids := listeners(server)
	if len(pids) == 0 {
		return fmt.Errorf("nothing serves %s", server)
	}
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGTERM)
	}
	down := time.Time{}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if refused(server) != nil {
			down = time.Time{}
			continue
		}
		if down.IsZero() {
			down = time.Now()
		}
		if time.Since(down) > time.Second {
			break // refused for a second: the service is down, not restarting
		}
	}
	if down.IsZero() || time.Since(down) < time.Second {
		return fmt.Errorf("%s came back after its kill: eve restarts it, so it cannot degrade the lease", server)
	}
	out, err = t.leaseIn(*eveDir, "get", "sandbox")
	if code := exitOf(err); code != 5 {
		return fmt.Errorf("degraded get: exit %d, want 5 (foreign): %s", code, out)
	}
	t0 = time.Now()
	out, err = t.leaseIn(*eveDir, "get", "--max", "900", "sandbox")
	if err != nil {
		return fmt.Errorf("recover: %v: %s", err, out)
	}
	if b, err := os.ReadFile(sentinel); err != nil || strings.TrimSpace(string(b)) != t.token {
		return fmt.Errorf("recovered without eve's data: the sentinel in eve's home is gone (%v)", err)
	}
	logs, _ := t.leaseIn(*eveDir, "logs", id, "up.stop", "--tail", "2")
	fmt.Printf("  degraded (exit 5), then recovered by stop then up in %v with its data; stop hook: %s", time.Since(t0).Round(100*time.Millisecond), lastLine(logs))
	if out, err := t.leaseIn(*eveDir, "rm", id); err != nil {
		return fmt.Errorf("rm: %v: %s", err, out)
	}
	return nil
}

func legGtm(t *h) error {
	if *gtmDir == "" {
		return errors.New("-gtm names no scratch checkout")
	}
	if err := copyRecipe("gtm.lease.toml", *gtmDir); err != nil {
		return err
	}
	out, err := t.leaseIn(*gtmDir, "get", "--max", "900", "sandbox")
	if err != nil {
		return fmt.Errorf("start: %v: %s", err, out)
	}
	id, server := kv(out, "LEASE"), kv(out, "SERVER")
	fmt.Printf("  started %s: SERVER=%s %s\n", id, server, kv(out, "READY"))
	if out, err := t.leaseIn(*gtmDir, "stop", id); err != nil {
		return fmt.Errorf("shed: %v: %s", err, out)
	}
	if refused(server) != nil {
		return fmt.Errorf("shed: %s still answers", server)
	}
	t0 := time.Now()
	out, err = t.leaseIn(*gtmDir, "get", "--max", "900", "sandbox")
	if err != nil {
		return fmt.Errorf("resume: %v: %s", err, out)
	}
	fmt.Printf("  shed, then resumed in %v: SERVER=%s\n", time.Since(t0).Round(100*time.Millisecond), kv(out, "SERVER"))
	if out, err := t.leaseIn(*gtmDir, "rm", id); err != nil {
		return fmt.Errorf("rm: %v: %s", err, out)
	}
	return nil
}

func exitOf(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// refused is nil when a connection to url's address is refused.
func refused(url string) error {
	addr := strings.TrimPrefix(strings.TrimPrefix(url, "http://"), "https://")
	if i := strings.IndexByte(addr, '/'); i >= 0 {
		addr = addr[:i]
	}
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		c.Close()
		return errors.New("accepted")
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	return err
}

// listeners are the pids listening on url's port, by the OS's own tool.
func listeners(url string) []int {
	addr := strings.TrimPrefix(url, "http://")
	_, port, _ := net.SplitHostPort(strings.SplitN(addr, "/", 2)[0])
	out, _ := exec.Command("lsof", "-nP", "-t", "-iTCP:"+port, "-sTCP:LISTEN").Output()
	var pids []int
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if n, err := strconv.Atoi(strings.TrimSpace(sc.Text())); err == nil {
			pids = append(pids, n)
		}
	}
	return pids
}
