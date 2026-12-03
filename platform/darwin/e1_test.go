//go:build darwin

package darwin

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// TestE1Launcher ports E1 (docs/research/experiments/E1.md) to the real
// backend: a launcher spawned from Go by Spawn, such as a dev sandbox's
// `up`, must be found whole by TMPDIR plus the closure. Truth is lineage: a
// 5 ms watch of the process table from before the spawn, as E1's ptrack
// did. Members are also checked against an independent closure over `ps`
// and every listener against `lsof`. LEASE_E1_UP and LEASE_E1_DOWN are the
// launcher's start and teardown commands, run in LEASE_E1_DIR with HOME
// and XDG_STATE_HOME inside the lease folder; LEASE_E1_ENV adds K=V words
// (docs/macos.md has eve's).
func TestE1Launcher(t *testing.T) {
	up, down, dir := strings.Fields(os.Getenv("LEASE_E1_UP")), strings.Fields(os.Getenv("LEASE_E1_DOWN")), os.Getenv("LEASE_E1_DIR")
	if len(up) == 0 || len(down) == 0 || dir == "" {
		t.Skip("LEASE_E1_UP, LEASE_E1_DOWN or LEASE_E1_DIR is unset")
	}
	home, _ := os.UserHomeDir()
	root := core.AbsPath(filepath.Join(home, ".lx", "l3e1"))
	b, err := New(Config{Root: root, IDOf: testIDOf})
	if err != nil {
		t.Fatal(err)
	}
	key := core.Key("eaaaa")
	folder := filepath.Join(string(root), string(key))
	for _, d := range []string{"h", "s"} {
		os.MkdirAll(filepath.Join(folder, d), 0o700)
	}
	env := append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + folder + "/h", "XDG_STATE_HOME=" + folder + "/s",
		"USER=" + os.Getenv("USER"), "LANG=en_US.UTF-8",
	}, strings.Fields(os.Getenv("LEASE_E1_ENV"))...)
	run := func(step string, argv []string) core.ProcHandle {
		t.Helper()
		exe, err := exec.LookPath(argv[0])
		if err != nil {
			t.Fatal(err)
		}
		log, _ := os.Create(filepath.Join(folder, step+".log"))
		defer log.Close()
		h, err := b.Spawn(key, step, platform.SpawnSpec{
			Exe: core.AbsPath(exe), Argv: argv, Dir: core.AbsPath(dir), Env: env, Stdio: [3]*os.File{nil, log, log},
		})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	t.Cleanup(func() {
		<-b.Watch(run("down", down))
		if err := b.Kill(key, "", "TERM", 10*time.Second); err != nil {
			t.Error(err)
		}
		if ms, _ := b.Members(key); len(ms) != 0 {
			t.Errorf("after down and Kill: %d members live: %v", len(ms), ms)
		}
		os.RemoveAll(string(root))
	})

	lin := watchLineage()
	h := run("up", up)
	lin.root(h)
	t0 := time.Now()
	info := <-b.Watch(h)
	t.Logf("up exited %+v after %v", info, time.Since(t0).Round(time.Millisecond))
	if info.Code != 0 {
		out, _ := os.ReadFile(filepath.Join(folder, "up.log"))
		t.Fatalf("the launcher failed:\n%s", tail(string(out), 30))
	}
	time.Sleep(2 * time.Second) // let services settle after up returns
	truth := lin.stop()

	got, err := b.Members(key)
	if err != nil {
		t.Fatal(err)
	}
	gotSet := map[int]bool{}
	for _, m := range got {
		gotSet[m.H.Pid] = true
	}
	var missed, extra []int
	for pid := range truth {
		if !gotSet[pid] {
			missed = append(missed, pid)
		}
	}
	for pid := range gotSet {
		if !truth[pid] {
			extra = append(extra, pid)
		}
	}
	readable := 0
	ps, _ := b.tab.read()
	for _, p := range ps {
		if gotSet[p.H.Pid] && p.Tmpdir != "" {
			readable++
		}
	}
	t.Logf("lineage %d live members; Members found %d (%d by a readable TMPDIR, %d by stamp or closure); missed %v; extra %v",
		len(truth), len(got), readable, len(got)-readable, missed, extra)
	describe(t, append(missed, extra...))
	if len(missed) > 0 || len(extra) > 0 || len(truth) < 10 {
		t.Fatalf("membership differs from lineage")
	}

	// An independent closure over ps: TMPDIR seeds from `ps -E`, then ppid
	// and pgid, as P1's members.py.
	byPS := psClosure(t, folder)
	if !maps(byPS, gotSet) {
		t.Errorf("ps closure %d members, Members %d: differ", len(byPS), len(gotSet))
	}

	// Every TCP listener lsof shows on the machine: a member's port must be
	// found among the members, at that pid; any other port must not.
	mism, checked, mine := compareLsof(t, b, platform.Handles(got))
	t.Logf("ListenerOf against lsof: %d ports checked (%d of the lease), %d mismatches", checked, mine, mism)
	if mism != 0 || mine == 0 {
		t.Fatal("ListenerOf disagrees with lsof")
	}
}

type lineage struct {
	mu    sync.Mutex
	seen  map[core.ProcHandle]int // first-seen parent pid
	roots map[core.ProcHandle]bool
	done  chan struct{}
	wg    sync.WaitGroup
}

func watchLineage() *lineage {
	l := &lineage{seen: map[core.ProcHandle]int{}, roots: map[core.ProcHandle]bool{}, done: make(chan struct{})}
	l.poll()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for {
			select {
			case <-l.done:
				return
			case <-time.After(5 * time.Millisecond):
				l.poll()
			}
		}
	}()
	return l
}

func (l *lineage) poll() {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range ks {
		h := core.ProcHandle{Pid: int(ks[i].Proc.P_pid), StartUs: startUs(&ks[i])}
		if _, ok := l.seen[h]; !ok {
			l.seen[h] = int(ks[i].Eproc.Ppid)
		}
	}
}

func (l *lineage) root(h core.ProcHandle) {
	l.mu.Lock()
	l.roots[h] = true
	l.mu.Unlock()
}

// stop returns the live processes whose first-seen parent chain reaches a root.
func (l *lineage) stop() map[int]bool {
	close(l.done)
	l.wg.Wait()
	l.poll()
	l.mu.Lock()
	defer l.mu.Unlock()
	byPid := map[int]core.ProcHandle{}
	for h := range l.seen {
		if prev, ok := byPid[h.Pid]; !ok || h.StartUs > prev.StartUs {
			byPid[h.Pid] = h
		}
	}
	var member func(h core.ProcHandle, depth int) bool
	member = func(h core.ProcHandle, depth int) bool {
		if l.roots[h] {
			return true
		}
		pp, ok := l.seen[h]
		if !ok || pp <= 1 || depth > 64 {
			return false
		}
		// the parent is the newest process with that pid born no later than h
		var parent core.ProcHandle
		found := false
		for x := range l.seen {
			if x.Pid == pp && x.StartUs <= h.StartUs && (!found || x.StartUs > parent.StartUs) {
				parent, found = x, true
			}
		}
		return found && member(parent, depth+1)
	}
	out := map[int]bool{}
	for pid, h := range byPid {
		if now, ok := handleOf(pid); ok && now.Same(h) && member(h, 0) {
			out[pid] = true
		}
	}
	return out
}

func psClosure(t *testing.T, folder string) map[int]bool {
	t.Helper()
	out, err := exec.Command("ps", "-Ao", "pid=,ppid=,pgid=").Output()
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ ppid, pgid int }
	rows := map[int]row{}
	for _, ln := range strings.Split(string(out), "\n") {
		f := strings.Fields(ln)
		if len(f) == 3 {
			p, _ := strconv.Atoi(f[0])
			pp, _ := strconv.Atoi(f[1])
			g, _ := strconv.Atoi(f[2])
			rows[p] = row{pp, g}
		}
	}
	envs, err := exec.Command("ps", "-AEww", "-o", "pid=,command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^\s*(\d+)\s`)
	mem := map[int]bool{}
	for _, ln := range strings.Split(string(envs), "\n") {
		m := re.FindStringSubmatch(ln)
		if m != nil && strings.Contains(ln, " TMPDIR="+folder+"/") {
			p, _ := strconv.Atoi(m[1])
			mem[p] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for p, r := range rows {
			if !mem[p] && (mem[r.ppid] || r.pgid != p && mem[r.pgid]) {
				mem[p], changed = true, true
			}
		}
	}
	for p := range mem {
		if _, live := rows[p]; !live {
			delete(mem, p)
		}
	}
	return mem
}

func describe(t *testing.T, pids []int) {
	for _, p := range pids {
		out, _ := exec.Command("ps", "-o", "pid=,ppid=,pgid=,command=", "-p", strconv.Itoa(p)).Output()
		t.Logf("  %s", strings.TrimSpace(string(out)))
	}
}

func maps(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func tail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}
