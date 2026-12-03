//go:build linux

package linux

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// Watch reports h's exit once. A process this daemon spawned reports its
// code, even when it exited before the call; one adopted after a restart
// reports code -1, since only a parent reads an exit status. OOM is named
// from the scope's memory.events.
func (p *Linux) Watch(h core.ProcHandle) <-chan core.ExitInfo {
	ch := make(chan core.ExitInfo, 1)
	p.mu.Lock()
	box := p.exits[h.Pid]
	if box != nil && box.start != h.StartUs {
		box = nil
	}
	p.mu.Unlock()
	if box != nil {
		go func() {
			<-box.done
			p.mu.Lock()
			if p.exits[h.Pid] == box {
				delete(p.exits, h.Pid)
			}
			p.mu.Unlock()
			ch <- box.info
		}()
		return ch
	}
	scope := ""
	if k, _, unit, ok := p.unitOf(readCgroup(h.Pid)); ok {
		scope = p.sliceDir(k) + "/" + unit
	}
	before := oomKills(scope)
	// exited reports the exit once the start time says the process is gone,
	// rereading it while it still runs: a pidfd or poll error is no exit.
	exited := func() {
		for p.Same(h) {
			time.Sleep(50 * time.Millisecond)
		}
		ch <- core.ExitInfo{Code: -1, OOM: scope != "" && oomKills(scope) > before}
	}
	fd, err := unix.PidfdOpen(h.Pid, unix.PIDFD_NONBLOCK)
	switch {
	case errors.Is(err, unix.ESRCH):
		exited()
		return ch
	case err != nil: // no pidfd to spare: watch by rereading the start time
		go exited()
		return ch
	}
	if !p.Same(h) {
		unix.Close(fd)
		exited()
		return ch
	}
	go func() {
		f := os.NewFile(uintptr(fd), "pidfd")
		if raw, err := f.SyscallConn(); err == nil {
			raw.Read(func(fd uintptr) bool {
				n, _ := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
				return n > 0
			})
		}
		f.Close()
		exited()
	}()
	return ch
}
