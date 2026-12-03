package machine

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/probe"
)

// ready waits for the step's probe, bounded by ctx; an exit first fails it.
// port is the one a tcp or http probe dials, as the core resolved it.
func (m *Machine) ready(ctx context.Context, k core.Key, step string, pr core.Probe, port uint16, vars []core.EnvVar, exit <-chan core.ExitInfo) error {
	try := func() bool { return false }
	switch pr := pr.(type) {
	case core.ProbeNone:
		return nil
	case core.ProbeTCP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return dialOK(ctx, int(port)) }
	case core.ProbeHTTP:
		if port == 0 {
			return &causeErr{core.Cause{Kind: core.KindProbe, Line: "ready names no port " + pr.Port}}
		}
		try = func() bool { return httpOK(ctx, int(port), pr.Path) }
	case core.ProbeCmd:
		argv := words(pr.Argv)
		try = func() bool {
			if len(argv) == 0 {
				return false
			}
			h, err := m.p.Spawn(k, step, platform.SpawnSpec{Exe: core.AbsPath(argv[0]), Argv: argv, Env: env(vars), Dir: core.AbsPath(m.leaseDir(k))})
			if err != nil {
				return false
			}
			select {
			case x := <-m.p.Watch(h):
				return x.Code == 0
			case <-ctx.Done():
				return false
			}
		}
	}
	for wait := 10 * time.Millisecond; ; wait = min(wait*2, 250*time.Millisecond) {
		if try() {
			return nil
		}
		select {
		case x := <-exit:
			return &causeErr{core.Cause{Kind: core.KindExit, Line: fmt.Sprintf("%s exited %d before ready", step, x.Code)}}
		case <-ctx.Done():
			return &causeErr{core.Cause{Kind: core.KindNotReady, Line: fmt.Sprintf("%s not ready within its bound", step)}}
		case <-time.After(wait): // the readiness bound's retry, not a lifecycle timer
		}
	}
}

func dialOK(ctx context.Context, port int) bool {
	var dl net.Dialer
	c, err := dl.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func httpOK(ctx context.Context, port int, path string) bool {
	var dl net.Dialer
	addr := "127.0.0.1:" + strconv.Itoa(port)
	c, err := dl.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	code, err := probe.Status(ctx, c, addr, path)
	return err == nil && code < 500
}
