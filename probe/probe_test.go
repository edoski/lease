package probe

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/edoski/lease/core"
)

// serve accepts on loopback and hands each connection to f.
func serve(t *testing.T, f func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f(c)
		}
	}()
	return l.Addr().String()
}

func answering(code int) func(net.Conn) {
	return func(c net.Conn) {
		defer c.Close()
		c.Read(make([]byte, 4096))
		c.Write([]byte("HTTP/1.1 " + strconv.Itoa(code) + " X\r\n\r\n"))
	}
}

// An HTTP probe is ready on a 2xx or 3xx, and on nothing else: a 404 is a
// wrong path, a 5xx an error, a server that speaks no HTTP or none at all
// no answer.
func TestHTTPIsReadyOnA2xxOr3xx(t *testing.T) {
	ctx := context.Background()
	for code, ready := range map[int]bool{200: true, 204: true, 301: true, 399: true, 101: false, 400: false, 404: false, 500: false, 503: false} {
		if err := HTTP(nil, serve(t, answering(code)), "/health")(ctx); (err == nil) != ready {
			t.Errorf("HTTP %d: ready %v (%v), want %v", code, err == nil, err, ready)
		}
	}
	junk := serve(t, func(c net.Conn) { c.Write([]byte("+OK\r\n")); c.Close() })
	if err := HTTP(nil, junk, "/")(ctx); err == nil {
		t.Error("a server that speaks no HTTP was ready")
	}
	if err := HTTP(nil, "127.0.0.1:1", "/")(ctx); err == nil {
		t.Error("a refused connection was ready")
	}
}

// A TCP probe with no hold is ready once it connects. With a hold, a
// connection closed at once is no answer (a forwarder that could not reach
// its target); one kept open, or one the server speaks on first, is.
func TestTCPHoldTellsAServerFromAForwarder(t *testing.T) {
	ctx := context.Background()
	closes := serve(t, func(c net.Conn) { c.Close() })
	waits := serve(t, func(c net.Conn) { c.Read(make([]byte, 1)); c.Close() })
	speaks := serve(t, func(c net.Conn) { c.Write([]byte("+OK\r\n")); c.Close() })
	if err := TCP(nil, closes, 0)(ctx); err != nil {
		t.Errorf("no hold: a connection that closes at once: %v", err)
	}
	if err := TCP(nil, closes, 300*time.Millisecond)(ctx); err == nil {
		t.Error("held: an at-once close answered")
	}
	if err := TCP(nil, waits, 300*time.Millisecond)(ctx); err != nil {
		t.Errorf("held: a server waiting for its client: %v", err)
	}
	if err := TCP(nil, speaks, 300*time.Millisecond)(ctx); err != nil {
		t.Errorf("held: a server that speaks first: %v", err)
	}
	if err := TCP(nil, "127.0.0.1:1", 0)(ctx); err == nil {
		t.Error("a refused connection answered")
	}
}

// Until returns nil once an attempt passes, an *Exited when the process
// exits first, a *NotReady with the last attempt's error when the bound
// ends, and a Final error at once.
func TestUntil(t *testing.T) {
	n := 0
	if err := Until(context.Background(), nil, func(context.Context) error {
		if n++; n < 3 {
			return errors.New("not yet")
		}
		return nil
	}); err != nil || n != 3 {
		t.Errorf("passes on the third attempt: %v after %d", err, n)
	}

	exit := make(chan core.ExitInfo, 1)
	exit <- core.ExitInfo{Code: 7}
	var x *Exited
	if err := Until(context.Background(), exit, func(context.Context) error { return errors.New("no") }); !errors.As(err, &x) || x.X.Code != 7 {
		t.Errorf("an exit first: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var nr *NotReady
	if err := Until(ctx, nil, func(context.Context) error { return errors.New("refused") }); !errors.As(err, &nr) || nr.Last.Error() != "refused" {
		t.Errorf("the bound ends: %v", err)
	}

	gone := errors.New("gone")
	tries := 0
	if err := Until(context.Background(), nil, func(context.Context) error { tries++; return Final(gone) }); err != gone || tries != 1 {
		t.Errorf("a final error: %v after %d attempts", err, tries)
	}
}
