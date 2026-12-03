//go:build linux

// Command l4check runs unit L4's check on a Linux box with a systemd user
// manager (docs/design.md §14, docs/linux.md), with test unit names only:
//
//  1. ListenerOf p50 over 31 members shaped like eve's sandbox (10
//     listeners with 7 sockets each, 21 sleepers), against 2 ms.
//
//  2. Activation through leasel4.socket and leasel4.service, written by the
//     platform's own unit writer: 100 rapid calls, each a fresh activation,
//     and 300 calls in 15 bursts of 20 fired at the daemon's idle exit.
//
//  3. T3's kills emulated as in P5, 3 rounds: a step started from an agent
//     scope survives that scope's stop, the agents slice's stop and a
//     KillMode=mixed service restart; a SIGKILLed daemon leaves it, and the
//     next activation adopts it; a delete leaves no leasel4-<key>.slice and
//     no daemon.
//
//     go run ./scripts/l4check
//
// It removes every unit, slice and folder it made, and exits 1 on any
// failure. The daemon, the shim and the client are this same binary.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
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
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/linux"
)

const prefix = "leasel4" // every unit: leasel4.socket, leasel4-<key>.slice, leasel4agents.slice, …

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "shim":
			linux.Shim()
		case "daemon":
			daemon(os.Args[2])
			return
		case "call":
			fmt.Println(call(os.Args[2], os.Args[3]))
			return
		case "helper":
			helper(os.Args[2:])
			return
		}
	}
	keep := flag.Bool("keep", false, "leave the scratch folder for inspection")
	flag.Parse()
	os.Exit(run(*keep))
}

// ---------- the activated daemon ----------

type child struct {
	Key core.Key
	H   core.ProcHandle
}

type state struct {
	mu       sync.Mutex
	home     string
	p        *linux.Linux
	children map[string]child
	conns    int
}

// daemon is P5's leased rebuilt on the real platform: ping, get <name>
// (spawn or reuse one sleeper in its own lease), rm <name> (the lease's
// kill, which stops its slice). It exits when no connection is open and no
// child lives, checking once at activation (the idle check).
func daemon(home string) {
	ln, err := linux.Listener()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s := &state{home: home, children: map[string]child{}}
	if b, err := os.ReadFile(filepath.Join(home, "children.json")); err == nil {
		json.Unmarshal(b, &s.children)
	}
	s.p, err = linux.New(linux.Config{
		Root: core.AbsPath(filepath.Join(home, "root")), Prefix: prefix,
		DropEnv: []string{"T3CODE_THREAD_ID"}, // what lease-t3's installer writes to [spawn] drop_env
		IDOf:    func(k core.Key) (core.LeaseID, bool) { return core.LeaseID("l-" + string(k)), true },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for name, c := range s.children { // adopt what a killed daemon left
		if !s.p.Same(c.H) {
			delete(s.children, name)
			continue
		}
		s.watch(c.H)
	}
	first, err := platform.AcceptNow(ln)
	if err != nil {
		os.Exit(1)
	}
	if first == nil {
		s.mu.Lock()
		s.exitIfIdle()
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
		go s.serve(first)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			os.Exit(1)
		}
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
		go s.serve(c)
	}
}

func (s *state) exitIfIdle() {
	if s.conns == 0 && len(s.children) == 0 {
		os.Exit(0)
	}
}

func (s *state) watch(h core.ProcHandle) {
	go func() {
		<-s.p.Watch(h)
		s.mu.Lock()
		defer s.mu.Unlock()
		for name, c := range s.children {
			if c.H == h {
				delete(s.children, name)
			}
		}
		s.save()
		s.exitIfIdle()
	}()
}

func (s *state) save() {
	b, _ := json.Marshal(s.children)
	os.WriteFile(filepath.Join(s.home, "children.json"), b, 0o600)
}

func (s *state) serve(c net.Conn) {
	defer func() {
		c.Close()
		s.mu.Lock()
		s.conns--
		s.exitIfIdle()
		s.mu.Unlock()
	}()
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return
	}
	var req struct{ Op, Name string }
	json.Unmarshal([]byte(line), &req)
	reply := map[string]any{"ok": true, "daemon": os.Getpid()}
	s.mu.Lock()
	switch req.Op {
	case "ping":
	case "get":
		ch, ok := s.children[req.Name]
		reply["reused"] = ok
		if !ok {
			ch.Key = keyOf(req.Name)
			self, _ := os.Executable()
			h, err := s.p.Spawn(ch.Key, "run", platform.SpawnSpec{
				Exe: core.AbsPath(self), Argv: []string{"l4check", "helper", "sleep"}, Dir: "/",
				Env: []string{"PATH=/usr/bin:/bin", "T3CODE_THREAD_ID=probe"},
			})
			if err != nil {
				reply = map[string]any{"ok": false, "error": err.Error()}
				break
			}
			ch.H = h
			s.children[req.Name] = ch
			s.save()
			s.watch(h)
		}
		reply["pid"], reply["key"], reply["unit"] = ch.H.Pid, ch.Key, ch.H.Unit
	case "rm":
		ch, ok := s.children[req.Name]
		if ok {
			s.mu.Unlock()
			err := s.p.Kill(ch.Key, "", "TERM", time.Second)
			s.mu.Lock()
			if err != nil {
				reply = map[string]any{"ok": false, "error": err.Error()}
			}
		}
	}
	s.mu.Unlock()
	json.NewEncoder(c).Encode(reply)
}

// keyOf is a fixed 5-character base32 key per name.
func keyOf(name string) core.Key {
	const abc = "abcdefghijklmnopqrstuvwxyz234567"
	h := uint32(2166136261)
	for i := range len(name) {
		h = (h ^ uint32(name[i])) * 16777619
	}
	b := make([]byte, 5)
	for i := range b {
		b[i] = abc[h%32]
		h /= 32
	}
	return core.Key(b)
}

// ---------- the client ----------

type reply struct {
	OK     bool    `json:"ok"`
	Daemon int     `json:"daemon"`
	Pid    int     `json:"pid"`
	Key    string  `json:"key"`
	Unit   string  `json:"unit"`
	Reused bool    `json:"reused"`
	Error  string  `json:"error"`
	Ms     float64 `json:"ms"`
}

func call(sock, req string) string {
	start := time.Now()
	c, err := net.Dial("unix", sock)
	if err != nil {
		return fmt.Sprintf(`{"ok":false,"error":%q}`, err.Error())
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintln(c, req)
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return fmt.Sprintf(`{"ok":false,"error":%q}`, err.Error())
	}
	var m map[string]any
	json.Unmarshal([]byte(line), &m)
	m["ms"] = float64(time.Since(start).Microseconds()) / 1000
	b, _ := json.Marshal(m)
	return string(b)
}

func callR(sock, req string) reply {
	var r reply
	json.Unmarshal([]byte(call(sock, req)), &r)
	return r
}

// ---------- helpers the members run ----------

func helper(args []string) {
	switch args[0] {
	case "sleep":
	case "listen7": // one listener and three loopback connections, both ends: 7 sockets
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(1)
		}
		var keep []net.Conn
		for range 3 {
			a, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				os.Exit(1)
			}
			b, _ := l.Accept()
			keep = append(keep, a, b)
		}
		os.WriteFile(args[1], []byte(strconv.Itoa(l.Addr().(*net.TCPAddr).Port)+"\n"), 0o600)
		defer l.Close()
		_ = keep
	}
	time.Sleep(24 * time.Hour)
}

// ---------- the check ----------

type checker struct {
	dir, bin, sock string
	failed         bool
}

func (c *checker) fail(format string, a ...any) {
	c.failed = true
	fmt.Printf("FAIL "+format+"\n", a...)
}

func run(keep bool) int {
	free, _ := exec.Command("free", "-g").Output()
	load, _ := os.ReadFile("/proc/loadavg")
	fmt.Printf("machine: load %s%s", strings.Join(strings.Fields(string(load))[:3], " "), "\n"+string(free))
	home, _ := os.UserHomeDir()
	c := &checker{dir: filepath.Join(home, ".lx", "l4check")}
	if err := os.MkdirAll(filepath.Join(c.dir, "bin"), 0o700); err != nil {
		fmt.Println(err)
		return 1
	}
	defer c.cleanup(keep)
	self, _ := os.Executable()
	c.bin = filepath.Join(c.dir, "bin", "l4check")
	if b, err := os.ReadFile(self); err != nil || os.WriteFile(c.bin, b, 0o755) != nil {
		fmt.Println("copy binary:", err)
		return 1
	}
	c.listenerBench()
	if err := c.install(); err != nil {
		fmt.Println("install units:", err)
		return 1
	}
	c.activationBenches()
	for i := 1; i <= 3; i++ {
		c.t3Round(i)
	}
	if c.failed {
		fmt.Println("L4 check: FAILED")
		return 1
	}
	fmt.Println("L4 check: PASSED")
	return 0
}

func systemctl(args ...string) (string, error) {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func unitDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user")
}

func (c *checker) install() error {
	c.sock = filepath.Join(c.dir, "d.sock")
	u := linux.Units{Name: prefix, Socket: c.sock, Exec: []string{c.bin, "daemon", c.dir}}
	if err := os.MkdirAll(unitDir(), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(unitDir(), prefix+".socket"), []byte(u.SocketUnit()), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(unitDir(), prefix+".service"), []byte(u.ServiceUnit()), 0o644); err != nil {
		return err
	}
	if out, err := systemctl("daemon-reload"); err != nil {
		return errors.New(out)
	}
	if out, err := systemctl("start", prefix+".socket"); err != nil {
		return errors.New(out)
	}
	return nil
}

func (c *checker) cleanup(keep bool) {
	for _, pid := range daemons(c.bin) {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	systemctl("stop", prefix+".socket", prefix+".service", prefix+"t3.service", prefix+"agents.slice", prefix+".slice")
	os.Remove(filepath.Join(unitDir(), prefix+".socket"))
	os.Remove(filepath.Join(unitDir(), prefix+".service"))
	systemctl("daemon-reload")
	systemctl("reset-failed", prefix+"*")
	left, _ := systemctl("list-units", "--all", "--no-legend", "--plain", prefix+"*")
	if !keep {
		os.RemoveAll(c.dir)
	}
	fmt.Printf("cleanup: units left %q, folder removed %v\n", left, !keep)
}

// daemons lists the live daemon processes of this check.
func daemons(bin string) []int {
	var out []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if args := strings.Split(string(b), "\x00"); len(args) > 1 && args[0] == bin && args[1] == "daemon" {
			out = append(out, pid)
		}
	}
	return out
}

func pct(ms []float64, q float64) float64 {
	s := slices.Clone(ms)
	slices.Sort(s)
	return s[int(q*float64(len(s)-1))]
}

// listenerBench times ListenerOf over eve-shaped members (P1's shape).
func (c *checker) listenerBench() {
	p, err := linux.New(linux.Config{
		Root: core.AbsPath(filepath.Join(c.dir, "root")), Prefix: prefix,
		IDOf: func(k core.Key) (core.LeaseID, bool) { return core.LeaseID("l-" + string(k)), true },
	})
	if err != nil {
		c.fail("listener bench: %v", err)
		return
	}
	defer p.Close()
	k := core.Key("bench")
	defer p.Kill(k, "", "KILL", 0)
	ports := map[uint16]int{}
	for i := range 31 {
		args := []string{"l4check", "helper", "sleep"}
		f := filepath.Join(c.dir, fmt.Sprint("port", i))
		if i < 10 {
			args = []string{"l4check", "helper", "listen7", f}
		}
		h, err := p.Spawn(k, fmt.Sprint("s", i), platform.SpawnSpec{Exe: core.AbsPath(c.bin), Argv: args, Dir: "/"})
		if err != nil {
			c.fail("listener bench spawn: %v", err)
			return
		}
		if i < 10 {
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if b, err := os.ReadFile(f); err == nil && strings.HasSuffix(string(b), "\n") {
					port, _ := strconv.Atoi(strings.TrimSpace(string(b)))
					ports[uint16(port)] = h.Pid
					break
				}
			}
		}
	}
	ms, _ := p.Members(k)
	members := platform.Handles(ms)
	rows, _ := exec.Command("sh", "-c", "cat /proc/net/tcp /proc/net/tcp6 | wc -l").Output()
	fmt.Printf("listener bench: %d members, %d listening ports, %s machine TCP rows\n", len(members), len(ports), strings.TrimSpace(string(rows)))
	var all []float64
	wrong := 0
	for r := range 3 {
		var ms []float64
		for i := range 1000 {
			port := uint16(0)
			n := i % len(ports)
			for pp := range ports {
				if n == 0 {
					port = pp
					break
				}
				n--
			}
			start := time.Now()
			pid, ok := p.ListenerOf(port, members)
			ms = append(ms, float64(time.Since(start).Microseconds())/1000)
			if !ok || pid != ports[port] {
				wrong++
			}
		}
		all = append(all, ms...)
		fmt.Printf("  run %d: p50 %.3f ms, p99 %.3f ms, max %.3f ms\n", r+1, pct(ms, .5), pct(ms, .99), pct(ms, 1))
	}
	if p50 := pct(all, .5); p50 > 2 || wrong > 0 {
		c.fail("ListenerOf p50 %.3f ms (bar 2 ms), %d wrong answers in 3,000", p50, wrong)
	} else {
		fmt.Printf("ok   ListenerOf p50 %.3f ms over 3,000 calls, 0 wrong\n", p50)
	}
}

// activationBenches: every call below finds no daemon, since each exits
// when its last connection closes.
func (c *checker) activationBenches() {
	var ms []float64
	fails, ds := 0, map[int]bool{}
	for range 100 {
		r := callR(c.sock, `{"op":"ping"}`)
		if !r.OK {
			fails++
			continue
		}
		ms = append(ms, r.Ms)
		ds[r.Daemon] = true
	}
	state, _ := systemctl("is-active", prefix+".socket")
	if fails > 0 || state != "active" {
		c.fail("100 rapid activations: %d failed, socket %s", fails, state)
	} else {
		fmt.Printf("ok   100 rapid activations: 0 failed, %d daemons, p50 %.1f ms, max %.1f ms, socket %s\n", len(ds), pct(ms, .5), pct(ms, 1), state)
	}
	ms, fails, ds = nil, 0, map[int]bool{}
	for range 15 {
		callR(c.sock, `{"op":"ping"}`)
		time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond) // at the idle exit
		var wg sync.WaitGroup
		var mu sync.Mutex
		for range 20 {
			wg.Go(func() {
				out, _ := exec.Command(c.bin, "call", c.sock, `{"op":"ping"}`).Output()
				var r reply
				json.Unmarshal(out, &r)
				mu.Lock()
				defer mu.Unlock()
				if !r.OK {
					fails++
					return
				}
				ms = append(ms, r.Ms)
				ds[r.Daemon] = true
			})
		}
		wg.Wait()
	}
	state, _ = systemctl("is-active", prefix+".socket")
	if fails > 0 || state != "active" {
		c.fail("300 burst calls: %d failed, socket %s", fails, state)
	} else {
		fmt.Printf("ok   300 burst calls in 15 bursts of 20: 0 failed, %d daemons, p50 %.1f ms, max %.1f ms, socket %s\n", len(ds), pct(ms, .5), pct(ms, 1), state)
	}
}

func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(b), ')')
	return i > 0 && !strings.HasPrefix(string(b[i+1:]), " Z")
}

func cgroupOf(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	return strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
}

// t3Round emulates a T3 restart from its shipped code (P5): the agent's
// scope stopped at session end, the whole agents slice stopped at server
// start, the server's service (KillMode=mixed) restarted.
func (c *checker) t3Round(i int) {
	name := fmt.Sprintf("L%d", i)
	agent := fmt.Sprintf("%sagent-%d", prefix, i)
	t3 := prefix + "t3.service"
	if out, err := exec.Command("systemd-run", "--user", "--quiet", "--unit="+t3, "--property=KillMode=mixed", "/bin/sleep", "1000000").CombinedOutput(); err != nil {
		c.fail("round %d: start %s: %s", i, t3, out)
		return
	}
	out := filepath.Join(c.dir, name+".json")
	agentCmd := exec.Command("systemd-run", "--user", "--scope", "--quiet", "--slice="+prefix+"agents.slice", "--unit="+agent,
		"--", "sh", "-c", fmt.Sprintf("%s call %s '{\"op\":\"get\",\"name\":\"%s\"}' > %s; exec sleep 1000000", c.bin, c.sock, name, out))
	if err := agentCmd.Start(); err != nil {
		c.fail("round %d: agent scope: %v", i, err)
		return
	}
	go agentCmd.Wait()
	var r reply
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(out); err == nil && len(b) > 0 {
			json.Unmarshal(b, &r)
			break
		}
	}
	if !r.OK || r.Pid == 0 {
		c.fail("round %d: get from the agent scope: %+v", i, r)
		return
	}
	child, d := r.Pid, r.Daemon
	env, _ := os.ReadFile("/proc/" + strconv.Itoa(child) + "/environ")
	if strings.Contains(string(env), "T3CODE_THREAD_ID") {
		c.fail("round %d: the step's environment carries T3CODE_THREAD_ID", i)
	}
	fmt.Printf("round %d: step %d in %s; daemon %d in %s; the agent in %s\n", i, child, cgroupOf(child), d, cgroupOf(d), agent+".scope")
	systemctl("stop", agent+".scope")
	stepAfterScope := alive(child)
	systemctl("stop", prefix+"agents.slice")
	systemctl("restart", t3)
	time.Sleep(200 * time.Millisecond)
	if !stepAfterScope || !alive(child) || !alive(d) {
		c.fail("round %d: after the agent scope's stop the step lived %v; after the slice stop and service restart step %v, daemon %v", i, stepAfterScope, alive(child), alive(d))
	}
	again := callR(c.sock, fmt.Sprintf(`{"op":"get","name":"%s"}`, name))
	syscall.Kill(d, syscall.SIGKILL)
	time.Sleep(200 * time.Millisecond)
	svc, _ := systemctl("is-active", prefix+".service")
	childAfterKill := alive(child)
	adopted := callR(c.sock, fmt.Sprintf(`{"op":"get","name":"%s"}`, name))
	rm := callR(c.sock, fmt.Sprintf(`{"op":"rm","name":"%s"}`, name))
	slice := fmt.Sprintf("%s-%s.slice", prefix, r.Key)
	var sliceLeft string
	gone := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		sliceLeft, _ = systemctl("list-units", "--all", "--no-legend", "--plain", slice)
		if sliceLeft == "" && !alive(child) && len(daemons(c.bin)) == 0 {
			gone = true
			break
		}
	}
	systemctl("stop", t3)
	ok := again.Reused && again.Pid == child && childAfterKill && adopted.Reused && adopted.Pid == child && adopted.Daemon != d && rm.OK && gone
	line := fmt.Sprintf("round %d: reuse after the T3 restart %v (%.2f ms); daemon SIGKILL: service %s, step alive %v; next call reactivated in %.1f ms and adopted it %v; rm: step gone %v, slice %s left %q, daemons left %d",
		i, again.Reused && again.Pid == child, again.Ms, svc, childAfterKill, adopted.Ms, adopted.Reused && adopted.Pid == child, !alive(child), slice, sliceLeft, len(daemons(c.bin)))
	if !ok {
		c.fail("%s", line)
		return
	}
	fmt.Println("ok   " + line)
}
