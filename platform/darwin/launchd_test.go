//go:build darwin

package darwin

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// testd is a minimal daemon over the real activation and platform, shaped
// like P5's leased: `get` spawns or reuses a lease's process, `rm` kills
// it, and it exits once it supervises nothing, no sooner than Floor. Only
// the accepting goroutine exits, after one last non-blocking accept under
// the lock, so no accepted connection is ever dropped by the exit; that
// last accept is also the idle check at activation (P5).
func testd() {
	launched := time.Now()
	root := os.Getenv("LEASE_TESTD_ROOT")
	logf := func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s pid=%d %s\n", time.Now().Format("15:04:05.000"), os.Getpid(), fmt.Sprintf(f, a...))
	}
	ln, err := Listener()
	if err != nil {
		logf("listener: %v", err)
		os.Exit(1)
	}
	p, err := New(Config{Root: core.AbsPath(root), IDOf: func(k core.Key) (core.LeaseID, bool) { return core.LeaseID("t-" + string(k)), true }})
	if err != nil {
		logf("platform: %v", err)
		os.Exit(1)
	}
	d := &daemon{p: p, ln: ln, live: map[core.ProcHandle]bool{}, launched: launched, logf: logf}
	ents, _ := os.ReadDir(root)
	for _, e := range ents { // adoption: what a killed daemon left runs on
		if len(e.Name()) == 5 && e.IsDir() {
			ms, _ := p.Members(core.Key(e.Name()))
			for _, m := range ms {
				d.supervise(m.H)
			}
		}
	}
	logf("activated in %v, adopted %d", time.Since(launched), len(d.live))
	d.mu.Lock()
	d.maybeExit("activated")
	d.mu.Unlock()
	for {
		c, err := ln.Accept()
		d.mu.Lock()
		switch {
		case err == nil:
			d.conns++
			go d.serve(c)
		case errors.Is(err, os.ErrDeadlineExceeded): // maybeExit woke us
			ln.SetDeadline(time.Time{})
			if d.idle() && time.Since(d.launched) >= Floor {
				c, err := platform.AcceptNow(ln)
				if err == nil && c == nil {
					logf("idle exit")
					os.Exit(0)
				}
				if c != nil {
					d.conns++
					go d.serve(c)
				}
			}
		default:
			logf("accept: %v", err)
			os.Exit(1)
		}
		d.mu.Unlock()
	}
}

type daemon struct {
	p        *Darwin
	ln       *net.UnixListener
	mu       sync.Mutex
	conns    int
	live     map[core.ProcHandle]bool
	launched time.Time
	logf     func(string, ...any)
}

func (d *daemon) idle() bool { return d.conns == 0 && len(d.live) == 0 }

// maybeExit wakes the accepting goroutine to decide the exit when the
// daemon is idle: at activation, on every connection close and on every
// exit it watches. No timer but the OS floor. Holds d.mu.
func (d *daemon) maybeExit(why string) {
	if !d.idle() {
		return
	}
	if left := Floor - time.Since(d.launched); left > 0 {
		time.AfterFunc(left, func() { d.mu.Lock(); defer d.mu.Unlock(); d.maybeExit(why + ", at the floor") })
		return
	}
	d.ln.SetDeadline(time.Now())
}

func (d *daemon) supervise(h core.ProcHandle) {
	d.mu.Lock()
	d.live[h] = true
	d.mu.Unlock()
	ch := d.p.Watch(h)
	go func() {
		<-ch
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.live, h)
		d.maybeExit("last process exited")
	}()
}

func (d *daemon) serve(c net.Conn) {
	defer func() {
		c.Close()
		d.mu.Lock()
		d.conns--
		d.maybeExit("last connection closed")
		d.mu.Unlock()
	}()
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		var r struct{ Op, Name string }
		json.Unmarshal(sc.Bytes(), &r)
		out := map[string]any{"ok": true, "daemon": os.Getpid()}
		k := core.Key(r.Name)
		switch r.Op {
		case "ping":
		case "get":
			ms, err := d.p.Members(k)
			if err != nil {
				out = map[string]any{"ok": false, "error": err.Error()}
				break
			}
			if len(ms) > 0 {
				out["pid"], out["reused"] = ms[0].H.Pid, true
				break
			}
			h, err := d.p.Spawn(k, "run", platform.SpawnSpec{Exe: "/bin/sleep", Argv: []string{"/bin/sleep", "100000"}, Dir: "/"})
			if err != nil {
				out = map[string]any{"ok": false, "error": err.Error()}
				break
			}
			d.supervise(h)
			out["pid"] = h.Pid
		case "rm":
			if err := d.p.Kill(k, "", "TERM", 2*time.Second); err != nil {
				out = map[string]any{"ok": false, "error": err.Error()}
			}
		default:
			out = map[string]any{"ok": false, "error": "unknown op"}
		}
		b, _ := json.Marshal(out)
		c.Write(append(b, '\n'))
	}
}

// ---------- the client and the test ----------

type reply struct {
	OK     bool   `json:"ok"`
	Daemon int    `json:"daemon"`
	Pid    int    `json:"pid"`
	Reused bool   `json:"reused"`
	Error  string `json:"error"`
	ms     float64
}

func call(sock, op, name string) reply {
	t0 := time.Now()
	c, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		return reply{Error: err.Error(), ms: since(t0)}
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, `{"op":%q,"name":%q}`+"\n", op, name)
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil && err != io.EOF {
		return reply{Error: err.Error(), ms: since(t0)}
	}
	var r reply
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		r.Error = "bad reply: " + line
	}
	r.ms = since(t0)
	return r
}

func since(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

// TestLaunchd runs P5's Mac checks on the real activation and platform,
// under a test label only: 3 × 40 calls with random gaps, a 300-call burst
// around the idle exit, zero processes after the exit, and a SIGKILLed
// daemon whose child lives on and is adopted at the next call (3/3). Set
// LEASE_LAUNCHD_TEST=1; it loads, then unloads and deletes, its own agent.
func TestLaunchd(t *testing.T) {
	if os.Getenv("LEASE_LAUNCHD_TEST") == "" {
		t.Skip("LEASE_LAUNCHD_TEST is unset")
	}
	home, _ := os.UserHomeDir()
	root := filepath.Join(home, ".lx", "l3d")
	os.RemoveAll(root)
	os.MkdirAll(filepath.Join(root, "bin"), 0o700)
	self, _ := os.Executable()
	bin := filepath.Join(root, "bin", "testd")
	copyFile(t, self, bin)
	sock := filepath.Join(root, "d.sock")
	a := Agent{
		Label: "dev.lease.test.l3", Program: []string{bin, "-test.run=^$"}, Socket: sock,
		Stderr: filepath.Join(root, "daemon.log"), Env: map[string]string{"LEASE_TESTD": "1", "LEASE_TESTD_ROOT": root},
	}
	if _, err := a.Install(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Uninstall(root); err != nil {
			t.Error(err)
		}
		if a.Loaded() {
			t.Error("the test agent is still loaded")
		}
		if n := running(bin); len(n) != 0 {
			t.Errorf("daemons left: %v", n)
		}
		if t.Failed() {
			log, _ := os.ReadFile(filepath.Join(root, "daemon.log"))
			t.Logf("daemon.log:\n%s", tail(string(log), 40))
		}
		os.RemoveAll(root)
	})
	waitNone(t, bin, "the launch at bootstrap")

	rng := rand.New(rand.NewSource(7))
	gaps := []time.Duration{0, 0, 300 * time.Millisecond, 900 * time.Millisecond, 1100 * time.Millisecond, 1600 * time.Millisecond, 2500 * time.Millisecond}
	total, okAll := 0, 0
	for run := 1; run <= 3; run++ {
		var ms []float64
		daemons := map[int]bool{}
		ok := 0
		for i := 0; i < 40; i++ {
			time.Sleep(gaps[rng.Intn(len(gaps))])
			r := call(sock, "ping", "")
			ms = append(ms, r.ms)
			if r.OK {
				ok++
				daemons[r.Daemon] = true
			} else {
				t.Errorf("run %d call %d: %s", run, i, r.Error)
			}
		}
		total += 40
		okAll += ok
		t.Logf("bench run %d: %d/40 ok, %d activations, p50 %.2f ms, p90 %.2f ms, max %.2f ms, over 100 ms: %d",
			run, ok, len(daemons), pct(ms, .5), pct(ms, .9), pct(ms, 1), count(ms, 100))
	}
	t.Logf("bench: %d/%d calls ok", okAll, total)

	failed, calls := 0, 0
	var worst float64
	daemons := map[int]bool{}
	for round := 0; round < 15; round++ {
		call(sock, "ping", "")
		time.Sleep(950*time.Millisecond + time.Duration(rng.Int63n(int64(200*time.Millisecond))))
		var wg sync.WaitGroup
		var mu sync.Mutex
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := call(sock, "ping", "")
				mu.Lock()
				defer mu.Unlock()
				calls++
				worst = max(worst, r.ms)
				if !r.OK {
					failed++
				} else {
					daemons[r.Daemon] = true
				}
			}()
		}
		wg.Wait()
	}
	t.Logf("burst: %d calls, %d failed, max %.2f ms, %d activations", calls, failed, worst, len(daemons))
	if failed != 0 || okAll != total {
		t.Fatalf("activation failed: bench %d/%d, burst %d failed", okAll, total, failed)
	}
	exitAfter := waitNone(t, bin, "after the burst")
	t.Logf("idle exit: zero daemon processes %v after the last call", exitAfter.Round(time.Millisecond))

	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("kill%c", 'a'+i-1)
		g := call(sock, "get", name)
		if !g.OK || g.Pid == 0 {
			t.Fatalf("get: %+v", g)
		}
		time.Sleep(1100 * time.Millisecond) // past the floor: launchd delays a relaunch of a job killed sooner
		syscall.Kill(g.Daemon, syscall.SIGKILL)
		waitGone(t, g.Daemon)
		if syscall.Kill(g.Pid, 0) != nil {
			t.Fatalf("round %d: the daemon's SIGKILL took its child %d", i, g.Pid)
		}
		r := call(sock, "get", name)
		if !r.OK || r.Pid != g.Pid || !r.Reused || r.Daemon == g.Daemon {
			t.Fatalf("round %d: after the SIGKILL, get gave %+v, want child %d reused by a new daemon", i, r, g.Pid)
		}
		t.Logf("round %d: daemon %d SIGKILLed, child %d lived; the next call relaunched (daemon %d) and adopted it in %.2f ms", i, g.Daemon, g.Pid, r.Daemon, r.ms)
		if rm := call(sock, "rm", name); !rm.OK {
			t.Fatalf("rm: %+v", rm)
		}
		waitGone(t, g.Pid)
		waitNone(t, bin, "after rm")
	}
}

// running lists live processes whose executable is exe.
func running(exe string) []int {
	ks, _ := unix.SysctlKinfoProcSlice("kern.proc.all")
	var out []int
	for i := range ks {
		pid := int(ks[i].Proc.P_pid)
		if ks[i].Proc.P_stat == 5 || pid <= 1 {
			continue
		}
		if b, err := unix.SysctlRaw("kern.procargs2", pid); err == nil && len(b) > 4 {
			if p, _, _ := strings.Cut(string(b[4:]), "\x00"); p == exe {
				out = append(out, pid)
			}
		}
	}
	return out
}

func waitNone(t *testing.T, bin, when string) time.Duration {
	t.Helper()
	t0 := time.Now()
	for time.Since(t0) < 5*time.Second {
		if len(running(bin)) == 0 {
			return time.Since(t0)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: daemons still running: %v", when, running(bin))
	return 0
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for t0 := time.Now(); time.Since(t0) < 5*time.Second; time.Sleep(5 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
	}
	t.Fatalf("pid %d did not exit", pid)
}

func pct(ms []float64, q float64) float64 {
	s := slices.Clone(ms)
	sort.Float64s(s)
	return s[int(q*float64(len(s)-1))]
}

func count(ms []float64, over float64) int {
	n := 0
	for _, m := range ms {
		if m > over {
			n++
		}
	}
	return n
}

func copyFile(t *testing.T, from, to string) {
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o700); err != nil {
		t.Fatal(err)
	}
}
