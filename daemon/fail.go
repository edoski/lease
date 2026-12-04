package daemon

import (
	"errors"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// Fail is an activation that could not start: it answers every client
// waiting on the activation socket with rf, then returns, and the process
// exits. Without it the clients wait on a socket no one accepts while
// systemd or launchd starts the daemon again and again, each start failing
// the same way (4 Dec 2026). A client that comes later starts it again and
// hears why from that start, never from this one's stale reading.
func Fail(ln *net.UnixListener, rf *core.Refusal) {
	var answers sync.WaitGroup
	defer answers.Wait()
	for {
		c, err := platform.AcceptNow(ln)
		if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.ECONNABORTED) {
			continue // a signal, or a client that gave up: the next may wait
		}
		if err != nil || c == nil {
			return
		}
		answers.Go(func() { answer(c.(*net.UnixConn), rf) })
	}
}

// answer refuses each request the client sends until it closes, or for a
// second at most.
func answer(c *net.UnixConn, rf *core.Refusal) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	conn := wire.NewConn(c)
	defer conn.CloseFds() // an exec's stdio
	for {
		var r wire.Request
		if conn.Read(&r) != nil || conn.Write(wire.Reply{ID: r.ID, Refusal: rf}) != nil {
			return
		}
	}
}
