//go:build darwin

package darwin

import (
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// watcher waits on one kqueue for the exits of processes this daemon did
// not spawn: members it adopted after a restart, and their descendants.
type watcher struct {
	kq       int
	same     func(core.ProcHandle) bool
	register func(pid int) error // NOTE_EXIT on kq; a field so a test can refuse it
	mu       sync.Mutex
	by       map[int][]waiter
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
	w.register = w.arm
	go w.loop()
	return w, nil
}

func (w *watcher) watch(h core.ProcHandle, out chan<- core.ExitInfo) {
	w.mu.Lock()
	w.by[h.Pid] = append(w.by[h.Pid], waiter{h, out})
	w.mu.Unlock()
	w.follow(h)
}

// follow registers NOTE_EXIT first and checks the stamp second, so an exit
// between the two is never missed; a reused pid is reported gone at once. A
// registration the kernel refuses while h still runs is no exit: a poll on
// the stamp stands in for the event, so no waiter is stranded.
func (w *watcher) follow(h core.ProcHandle) {
	err := w.register(h.Pid)
	if !w.same(h) {
		w.fire(h.Pid, &h)
		return
	}
	if err != nil {
		go func() {
			for w.same(h) {
				time.Sleep(50 * time.Millisecond)
			}
			w.fire(h.Pid, &h)
		}()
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
	var next *core.ProcHandle
	if len(keep) == 0 {
		delete(w.by, pid)
	} else {
		w.by[pid] = keep
		h := keep[0].h
		next = &h
	}
	w.mu.Unlock()
	if only == nil && next != nil {
		w.follow(*next) // the event was the old process's; watch the new one
	}
	for _, x := range hit {
		x.out <- core.ExitInfo{Code: -1}
	}
}
