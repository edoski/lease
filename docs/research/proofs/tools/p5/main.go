// leased: a proof of socket activation and idle exit. `leased daemon` takes its listening socket from
// launchd (macOS) or systemd (Linux), serves JSON lines, spawns long-lived children in their own session,
// and exits as soon as it supervises nothing: no open connection and no live child. `leased call <json>` is the client.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type req struct {
	Op   string `json:"op"`
	Name string `json:"name,omitempty"`
}

type state struct {
	mu       sync.Mutex
	conns    int
	children map[string]int // name -> pid
	ln       net.Listener
	home     string
}

func (s *state) save() {
	b, _ := json.Marshal(s.children)
	os.WriteFile(filepath.Join(s.home, "children.json"), b, 0o600)
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// maybeExit: the idle exit. No timer: called on every connection close and every child exit.
var started = time.Now()

func minRuntime() time.Duration {
	n, _ := strconv.Atoi(os.Getenv("LEASED_MIN_RUNTIME"))
	return time.Duration(n) * time.Second
}

func (s *state) maybeExit(why string) {
	if s.conns == 0 && len(s.children) == 0 {
		// launchd delays the next launch of a job that ran less than its ThrottleInterval: exit no sooner than that.
		if left := minRuntime() - time.Since(started); left > 0 {
			time.AfterFunc(left, func() { s.mu.Lock(); defer s.mu.Unlock(); s.maybeExit(why + ", after the throttle floor") })
			return
		}
		logf("idle exit (%s)", why)
		os.Exit(0)
	}
}

func logf(f string, a ...any) {
	l, _ := os.OpenFile(filepath.Join(os.Getenv("LEASED_HOME"), "daemon.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintf(l, "%s pid=%d %s\n", time.Now().Format("15:04:05.000"), os.Getpid(), fmt.Sprintf(f, a...))
	l.Close()
}

// watch: until pid exits (a proof shortcut; the real daemon uses kqueue NOTE_EXIT or a pidfd)
func (s *state) watch(name string, pid int, cmd *exec.Cmd) {
	if cmd != nil {
		cmd.Wait()
	} else {
		for alive(pid) {
			time.Sleep(100 * time.Millisecond)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.children[name] == pid {
		delete(s.children, name)
		s.save()
		logf("child %s pid=%d exited", name, pid)
		s.maybeExit("last child exited")
	}
}

func (s *state) spawn(name string) (int, error) {
	tmp := filepath.Join(s.home, "l", name, "tmp") + "/"
	os.MkdirAll(tmp, 0o700)
	var cmd *exec.Cmd
	if os.Getenv("LEASED_SCOPE") != "" { // Linux: each child in its own transient scope under lease-<name>.slice
		cmd = exec.Command("systemd-run", "--user", "--scope", "--quiet", "--slice=lease-"+name+".slice", "--unit=lease-"+name+"-run", "--", "/bin/sleep", "1000000")
	} else {
		cmd = exec.Command("/bin/sleep", "1000000")
	}
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	s.children[name] = cmd.Process.Pid
	s.save()
	go s.watch(name, cmd.Process.Pid, cmd)
	return cmd.Process.Pid, nil
}

func (s *state) serve(c net.Conn) {
	defer func() {
		c.Close()
		s.mu.Lock()
		s.conns--
		s.maybeExit("last connection closed")
		s.mu.Unlock()
	}()
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		var r req
		json.Unmarshal(sc.Bytes(), &r)
		s.mu.Lock()
		var out map[string]any
		switch r.Op {
		case "ping":
			out = map[string]any{"ok": true, "daemon": os.Getpid(), "children": len(s.children)}
		case "get":
			if pid, ok := s.children[r.Name]; ok && alive(pid) {
				out = map[string]any{"ok": true, "pid": pid, "daemon": os.Getpid(), "reused": true}
			} else if pid, err := s.spawn(r.Name); err != nil {
				out = map[string]any{"ok": false, "error": err.Error()}
			} else {
				out = map[string]any{"ok": true, "pid": pid, "daemon": os.Getpid()}
			}
		case "rm":
			if pid, ok := s.children[r.Name]; ok {
				syscall.Kill(-pid, syscall.SIGTERM)
				syscall.Kill(pid, syscall.SIGTERM)
				out = map[string]any{"ok": true, "stopped": pid}
			} else {
				out = map[string]any{"ok": true}
			}
		default:
			out = map[string]any{"ok": false, "error": "unknown op"}
		}
		s.mu.Unlock()
		b, _ := json.Marshal(out)
		c.Write(append(b, '\n'))
	}
}

func daemon() {
	s := &state{children: map[string]int{}, home: os.Getenv("LEASED_HOME")}
	start := time.Now()
	ln, how, err := activationListener()
	if err != nil {
		logf("no activation socket: %v", err)
		os.Exit(1)
	}
	// adopt children a previous instance left (a daemon restart ends no lease)
	if b, err := os.ReadFile(filepath.Join(s.home, "children.json")); err == nil {
		var prev map[string]int
		json.Unmarshal(b, &prev)
		for n, pid := range prev {
			if alive(pid) {
				s.children[n] = pid
				go s.watch(n, pid, nil)
			}
		}
	}
	logf("activated via %s in %s, adopted %d", how, time.Since(start), len(s.children))
	// Idle check at activation: launchd also starts the job when it sets the socket up, with no client waiting.
	// A zero-length poll (deadline now), not a timer: nothing pending and nothing supervised means exit.
	if len(s.children) == 0 {
		if c := acceptNow(ln); c == nil {
			logf("idle exit (activated with nothing pending)")
			os.Exit(0)
		} else {
			s.mu.Lock()
			s.conns++
			s.mu.Unlock()
			go s.serve(c)
		}
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			logf("accept: %v", err)
			os.Exit(1)
		}
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
		go s.serve(c)
	}
}

func call(sock, payload string) {
	t := time.Now()
	c, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		fmt.Printf("{\"ok\":false,\"error\":%q,\"ms\":%.2f}\n", err.Error(), ms(t))
		os.Exit(1)
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	c.Write([]byte(payload + "\n"))
	line, err := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if err != nil {
		fmt.Printf("{\"ok\":false,\"error\":%q,\"ms\":%.2f}\n", err.Error(), ms(t))
		os.Exit(1)
	}
	fmt.Printf("%s,\"ms\":%.2f}\n", strings.TrimSuffix(strings.TrimSpace(line), "}"), ms(t))
}

func ms(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

func main() {
	switch os.Args[1] {
	case "daemon":
		daemon()
	case "call":
		call(os.Args[2], os.Args[3])
	case "bench": // n sequential calls, each a fresh connection
		n, _ := strconv.Atoi(os.Args[4])
		for i := 0; i < n; i++ {
			call(os.Args[2], os.Args[3])
		}
	}
}

// acceptNow: one non-blocking accept(2) on the listener (Go keeps it O_NONBLOCK); nil when nothing is pending.
func acceptNow(ln net.Listener) net.Conn {
	rc, err := ln.(*net.UnixListener).SyscallConn()
	if err != nil {
		return nil
	}
	nfd := -1
	called := false
	rerr := rc.Control(func(fd uintptr) {
		called = true
		n, _, err := syscall.Accept(int(fd))
		if err == nil {
			nfd = n
		} else {
			fl, _ := fcntlFlags(int(fd))
			logf("acceptNow fd=%d err=%v flags=%#x", fd, err, fl)
		}
		// the fd is O_NONBLOCK: EAGAIN means nothing pending
	})
	if nfd < 0 {
		logf("acceptNow: called=%v readErr=%v", called, rerr)
		return nil
	}
	f := os.NewFile(uintptr(nfd), "conn")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		logf("acceptNow: FileConn %v", err)
		return nil
	}
	return c
}

func fcntlFlags(fd int) (int, error) {
	r, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}
