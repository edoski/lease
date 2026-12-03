// Package probe is readiness (§5.2): one attempt of a tcp or http probe,
// for a proc and a container alike. Its HTTP is a GET whose status line is
// read and nothing more. lease avoids net/http, whose crypto/x509 makes
// macOS load CoreFoundation and Security at every start of the binary,
// about 2 ms of a ready get's 10 ms budget (§4.3, measured).
package probe

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Dial opens a connection to addr; nil is a net.Dialer's.
type Dial func(ctx context.Context, network, addr string) (net.Conn, error)

// Try is one readiness attempt: nil when ready, else why not.
type Try func(ctx context.Context) error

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
