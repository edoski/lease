//go:build darwin

package darwin

import (
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

func liveSame(h core.ProcHandle) bool {
	now, ok := handleOf(h.Pid)
	return ok && h.Same(now)
}

// A registration the kernel refuses is no exit: the process still runs, and
// its waiter hears the exit once it comes.
func TestWatchArmErrorIsNoExit(t *testing.T) {
	w, err := newWatcher(liveSame)
	if err != nil {
		t.Fatal(err)
	}
	w.register = func(int) error { return unix.ENOMEM }
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	h, ok := handleOf(cmd.Process.Pid)
	if !ok {
		t.Fatal("no handle for the sleep")
	}
	out := make(chan core.ExitInfo, 1)
	w.watch(h, out)
	select {
	case e := <-out:
		t.Fatalf("a refused registration reported a live process exited: %+v", e)
	case <-time.After(300 * time.Millisecond):
	}
	cmd.Process.Kill()
	cmd.Wait()
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		t.Fatal("the exit never reached the waiter")
	}
}

// After an exit event on a reused pid, a refused re-arm for the newer
// process never strands its waiter.
func TestWatchRearmErrorStrandsNoWaiter(t *testing.T) {
	var newAlive atomic.Bool
	newAlive.Store(true)
	old := core.ProcHandle{Pid: 4242, StartUs: 1}
	cur := core.ProcHandle{Pid: 4242, StartUs: 2}
	w, err := newWatcher(func(h core.ProcHandle) bool { return h == cur && newAlive.Load() })
	if err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	w.register = func(int) error {
		if fail.Load() {
			return unix.ENOMEM
		}
		return nil
	}
	oldOut, curOut := make(chan core.ExitInfo, 1), make(chan core.ExitInfo, 1)
	w.mu.Lock()
	w.by[old.Pid] = append(w.by[old.Pid], waiter{old, oldOut})
	w.mu.Unlock()
	w.watch(cur, curOut)
	fail.Store(true)
	w.fire(old.Pid, nil) // the old process's exit event
	select {
	case <-oldOut:
	default:
		t.Fatal("the old process's waiter heard nothing")
	}
	select {
	case e := <-curOut:
		t.Fatalf("the newer process read as exited: %+v", e)
	case <-time.After(200 * time.Millisecond):
	}
	newAlive.Store(false)
	select {
	case <-curOut:
	case <-time.After(5 * time.Second):
		t.Fatal("the newer process's waiter was stranded")
	}
}
