package platform

import (
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/edoski/lease/core"
)

// procs is a few processes the kill loop reads and signals: each dies of
// KILL, and of the stop signal unless it ignores it.
type procs struct {
	mu      sync.Mutex
	alive   map[core.ProcHandle]bool
	ignores map[core.ProcHandle]bool
	got     map[core.ProcHandle][]syscall.Signal
	onSig   func(h core.ProcHandle, s syscall.Signal) // runs under mu
	reads   int
	before  [][]int
}

func newProcs(pids ...int) *procs {
	w := &procs{alive: map[core.ProcHandle]bool{}, ignores: map[core.ProcHandle]bool{}, got: map[core.ProcHandle][]syscall.Signal{}}
	for _, pid := range pids {
		w.alive[hd(pid)] = true
	}
	return w
}

func (w *procs) kill(what string, sig core.Signal, grace time.Duration) ([]Member, error) {
	return Kill{What: what, Targets: w.targets, Same: w.same, Send: w.send,
		BeforeKill: func(ms []Member) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.before = append(w.before, pidsOf(ms))
		}}.Run(sig, grace)
}

func (w *procs) targets() ([]Member, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads++
	var out []Member
	for h, ok := range w.alive {
		if ok {
			out = append(out, Member{H: h, Tag: web})
		}
	}
	slices.SortFunc(out, func(a, b Member) int { return a.H.Pid - b.H.Pid })
	return out, nil
}

func (w *procs) same(h core.ProcHandle) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.alive[h]
}

func (w *procs) send(h core.ProcHandle, s syscall.Signal) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.alive[h] {
		return
	}
	w.got[h] = append(w.got[h], s)
	if s == syscall.SIGKILL || !w.ignores[h] {
		w.alive[h] = false
	}
	if w.onSig != nil {
		w.onSig(h, s)
	}
}

func pidsOf(ms []Member) []int {
	out := make([]int, len(ms))
	for i, m := range ms {
		out[i] = m.H.Pid
	}
	return out
}

func TestKillStopsWithTheSignalWithinTheGrace(t *testing.T) {
	w := newProcs(10, 11)
	start := time.Now()
	first, err := w.kill("aaaaa/web", core.SigTERM, time.Second)
	if err != nil || !slices.Equal(pidsOf(first), []int{10, 11}) {
		t.Fatalf("Run = %v %v, want pids 10 and 11", first, err)
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("took %v for targets that stop at TERM", took)
	}
	for _, pid := range []int{10, 11} {
		if got := w.got[hd(pid)]; !slices.Equal(got, []syscall.Signal{syscall.SIGTERM}) {
			t.Errorf("pid %d got %v, want one TERM", pid, got)
		}
	}
	if len(w.before) != 0 {
		t.Errorf("BeforeKill ran %v, with no KILL due", w.before)
	}
}

func TestKillSendsKillAfterTheGrace(t *testing.T) {
	w := newProcs(10)
	w.ignores[hd(10)] = true
	grace := 150 * time.Millisecond
	start := time.Now()
	if _, err := w.kill("aaaaa/web", core.SigINT, grace); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < grace {
		t.Errorf("took %v, under the grace", took)
	}
	if got := w.got[hd(10)]; !slices.Equal(got, []syscall.Signal{syscall.SIGINT, syscall.SIGKILL}) {
		t.Errorf("got %v, want INT once, then KILL", got)
	}
	if !slices.EqualFunc(w.before, [][]int{{10}}, slices.Equal) {
		t.Errorf("BeforeKill ran with %v, want the one KILL round's targets", w.before)
	}
}

// A target born during the grace gets the stop signal too, not only KILL:
// Linux sent it only KILL before both backends ran this loop.
func TestKillSignalsATargetBornDuringTheGrace(t *testing.T) {
	w := newProcs(10)
	w.ignores[hd(10)] = true
	w.onSig = func(h core.ProcHandle, s syscall.Signal) {
		if h.Pid == 10 && s == syscall.SIGTERM {
			w.alive[hd(11)] = true // a launcher's late child
		}
	}
	if _, err := w.kill("aaaaa/web", core.SigTERM, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := w.got[hd(11)]; !slices.Equal(got, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("the late target got %v, want TERM", got)
	}
}

func TestKillFailsPastTheCap(t *testing.T) {
	if testing.Short() {
		t.Skip("runs KillCap")
	}
	w := newProcs(10)
	w.ignores[hd(10)] = true
	w.onSig = func(h core.ProcHandle, s syscall.Signal) { w.alive[h] = true } // survives even KILL
	start := time.Now()
	_, err := w.kill("call 1@2", core.SigTERM, 0)
	if err == nil || !strings.Contains(err.Error(), "kill call 1@2: 1 processes survive SIGKILL") {
		t.Errorf("err = %v", err)
	}
	if took := time.Since(start); took < KillCap || took > KillCap+time.Second {
		t.Errorf("gave up after %v, want KillCap", took)
	}
}

func TestKillOfAnUnknownSignalSendsNothing(t *testing.T) {
	w := newProcs(10)
	if _, err := w.kill("aaaaa/web", "USR1", time.Second); err == nil {
		t.Error("an unknown signal killed")
	}
	if len(w.got) != 0 || w.reads != 0 {
		t.Errorf("sent %v after %d reads, want nothing", w.got, w.reads)
	}
}

func TestKillOfNoTargetsReturnsAtOnce(t *testing.T) {
	w := newProcs()
	first, err := w.kill("aaaaa/web", core.SigTERM, time.Hour)
	if err != nil || first == nil || len(first) != 0 {
		t.Errorf("Run = %#v %v, want an empty first read", first, err)
	}
}

// In the KILL phase the loop reads its targets again on an exit or every
// 100 ms, as in the grace, not every 5 ms: on macOS each read is a scan of
// every process and a membership resolve.
func TestKillRereadsItsTargetsEvery100msWhileKilling(t *testing.T) {
	w := newProcs(10)
	until := time.Now().Add(400 * time.Millisecond)
	w.onSig = func(h core.ProcHandle, s syscall.Signal) {
		if time.Now().Before(until) {
			w.alive[h] = true // outlives KILL for 400 ms, as a process in the kernel does
		}
	}
	if _, err := w.kill("aaaaa/web", core.SigTERM, 0); err != nil {
		t.Fatal(err)
	}
	if w.reads > 10 {
		t.Errorf("%d reads of the targets in 400 ms of KILL, want one each 100 ms and one at the exit", w.reads)
	}
}
