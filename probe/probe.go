// Package probe is the readiness hooks' one HTTP request: a GET whose
// status line is read and nothing more. lease avoids net/http, whose
// crypto/x509 makes macOS load CoreFoundation and Security at every start
// of the binary, about 2 ms of a ready get's 10 ms budget (§4.3, measured).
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

// Status sends "GET path" over conn, to host, and returns the response's
// status code. It closes conn.
func Status(ctx context.Context, conn net.Conn, host, path string) (int, error) {
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(5 * time.Second))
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
