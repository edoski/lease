//go:build darwin

package darwin

import (
	"fmt"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// watcher waits on one kqueue for the exits of processes this daemon did
// not spawn: members it adopted after a restart, and their descendants.
type watcher struct {
	kq   int
	same func(core.ProcHandle) bool
	mu   sync.Mutex
	by   map[int][]waiter
}

type waiter struct {
	h   core.ProcHandle
	out chan<- core.ExitInfo
}

func newWatcher(same func(core.ProcHandle) bool) (*watcher, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(kq)
	w := &watcher{kq: kq, same: same, by: map[int][]waiter{}}
	go w.loop()
	return w, nil
}

// watch registers NOTE_EXIT first and checks the stamp second, so an exit
// between the two is never missed; a reused pid is reported gone at once.
func (w *watcher) watch(h core.ProcHandle, out chan<- core.ExitInfo) {
	w.mu.Lock()
	w.by[h.Pid] = append(w.by[h.Pid], waiter{h, out})
	w.mu.Unlock()
	if w.arm(h.Pid) != nil || !w.same(h) {
		w.fire(h.Pid, &h)
	}
}

func (w *watcher) arm(pid int) error {
	ev := unix.Kevent_t{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}
	_, err := unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil)
	return err
}

func (w *watcher) loop() {
	evs := make([]unix.Kevent_t, 64)
	for {
		n, err := unix.Kevent(w.kq, nil, evs, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil { // a watch that can never fire would keep the daemon up for good
			panic(fmt.Sprintf("darwin: kevent on the exit watcher: %v", err))
		}
		for _, ev := range evs[:n] {
			w.fire(int(ev.Ident), nil)
		}
	}
}

// fire delivers an exit to the waiters on pid: those whose process is gone
// (a waiter on a newer process with a reused pid stays), or only the one
// handle given.
func (w *watcher) fire(pid int, only *core.ProcHandle) {
	w.mu.Lock()
	var hit []waiter
	keep := w.by[pid][:0]
	for _, x := range w.by[pid] {
		if only != nil && x.h == *only || only == nil && !w.same(x.h) {
			hit = append(hit, x)
		} else {
			keep = append(keep, x)
		}
	}
	if len(keep) == 0 {
		delete(w.by, pid)
	} else {
		w.by[pid] = keep
	}
	w.mu.Unlock()
	if only == nil && len(keep) > 0 {
		w.arm(pid) // the event was the old process's; watch the new one
	}
	for _, x := range hit {
		x.out <- core.ExitInfo{Code: -1}
	}
}
