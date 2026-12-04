// Package probe is readiness (§5.2), for a proc, a job, a client's spawn and
// a container alike: one attempt of a tcp or http probe, and the loop that
// retries an attempt until it passes, the process exits, or the bound ends.
// Its HTTP is a GET whose status line is read and nothing more. lease
// avoids net/http, whose crypto/x509 makes macOS load CoreFoundation and
// Security at every start of the binary, about 2 ms of a ready get's 10 ms
// budget (§4.3, measured).
package probe

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
)

// Dial opens a connection to addr; nil is a net.Dialer's.
type Dial func(ctx context.Context, network, addr string) (net.Conn, error)

// Try is one readiness attempt: nil when ready, else why not.
type Try func(ctx context.Context) error

// Exited is Until's answer when the process exited before it was ready.
type Exited struct{ X core.ExitInfo }

func (e *Exited) Error() string { return fmt.Sprintf("exited %d before ready", e.X.Code) }

// NotReady is Until's answer when its bound ended first; Last is why the
// last attempt failed.
type NotReady struct{ Last error }

func (n *NotReady) Error() string { return fmt.Sprintf("not ready: %v", n.Last) }

// Final marks an attempt's error as one no retry can change: Until returns
// err at once.
func Final(err error) error { return &final{err} }

type final struct{ err error }

func (f *final) Error() string { return f.err.Error() }

// Until runs try until it passes (nil), exit delivers (*Exited), ctx ends
// (*NotReady), or try fails Final (that error). It waits 10 ms after the
// first failed attempt, doubling up to 250 ms: the readiness bound's
// retry, not a lifecycle timer. exit may be nil.
func Until(ctx context.Context, exit <-chan core.ExitInfo, try Try) error {
	for wait := 10 * time.Millisecond; ; wait = min(wait*2, 250*time.Millisecond) {
		err := try(ctx)
		if err == nil {
			return nil
		}
		var f *final
		if errors.As(err, &f) {
			return f.err
		}
		select {
		case x := <-exit:
			return &Exited{X: x}
		case <-ctx.Done():
			return &NotReady{Last: err}
		case <-time.After(wait):
		}
	}
}

// tryBound bounds one attempt, so a server that accepts and never answers
// costs one attempt, not the whole bound.
const tryBound = 2 * time.Second

// HTTP is a GET of path on addr: ready when its status is a 2xx or 3xx, the
// one rule for a proc and a container. A 404 on a health path is a wrong
// path, and a 5xx an error, never readiness.
func HTTP(dial Dial, addr, path string) Try {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, tryBound)
		defer cancel()
		conn, err := dialer(dial)(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		code, err := status(ctx, conn, addr, path)
		if err != nil {
			return err
		}
		if code < 200 || code >= 400 {
			return fmt.Errorf("HTTP %d", code)
		}
		return nil
	}
}

// TCP is a connection to addr: ready once it connects and, with hold, stays
// open or sends for hold. A forwarder whose own connection to its target
// failed accepts and then closes at once ("No route to host" on Apple's
// container), which hold tells from a server.
func TCP(dial Dial, addr string, hold time.Duration) Try {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, tryBound)
		defer cancel()
		conn, err := dialer(dial)(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		defer conn.Close()
		if hold <= 0 {
			return nil
		}
		conn.SetReadDeadline(time.Now().Add(hold))
		_, err = conn.Read(make([]byte, 1))
		var ne net.Error
		switch {
		case err == nil, errors.As(err, &ne) && ne.Timeout():
			return nil
		case errors.Is(err, io.EOF):
			return errors.New("closed at once")
		}
		return err
	}
}

func dialer(d Dial) Dial {
	if d != nil {
		return d
	}
	var nd net.Dialer
	return nd.DialContext
}

// status sends "GET path" over conn, to host, and returns the response's
// status code. It closes conn.
func status(ctx context.Context, conn net.Conn, host, path string) (int, error) {
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: lease\r\nAccept: */*\r\nConnection: close\r\n\r\n", path, host); err != nil {
		return 0, err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return 0, err
	}
	f := strings.Fields(line)
	if len(f) < 2 || !strings.HasPrefix(f[0], "HTTP/") {
		return 0, fmt.Errorf("not an HTTP response: %q", strings.TrimSpace(line))
	}
	return strconv.Atoi(f[1])
}
