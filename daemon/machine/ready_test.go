package machine

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/platform/fake"
)

// served is an HTTP server on loopback that answers every GET with code,
// and its port.
func served(t *testing.T, code int) uint16 {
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
			go func() {
				defer c.Close()
				c.Read(make([]byte, 4096))
				c.Write([]byte("HTTP/1.1 " + strconv.Itoa(code) + " X\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			}()
		}
	}()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

// running is a container driver whose one object runs with no address of
// its own, so its ports are reached on loopback.
type running struct{}

func (running) Name() string                                            { return "running" }
func (running) Version() int                                            { return 1 }
func (running) Resolve(context.Context, string, string) (string, error) { return "", nil }
func (running) Create(context.Context, core.Key, core.LeaseMark, container.Spec) (core.DriverHandle, error) {
	return core.DriverHandle{}, nil
}
func (running) Observe(context.Context, core.Key, core.LeaseMark) (container.Object, bool, error) {
	return container.Object{Name: "obj", Running: true}, true, nil
}
func (running) Stop(context.Context, core.Key, core.LeaseMark) error    { return nil }
func (running) Destroy(context.Context, core.Key, core.LeaseMark) error { return nil }
func (running) List(context.Context, bool) ([]container.Object, error)  { return nil, nil }
func (running) Logs(context.Context, core.Key, core.LeaseMark, int) ([]string, error) {
	return nil, nil
}

// One recipe word, ready = "http:web/health", is one rule whether a proc or
// a container serves it: a 2xx or 3xx is ready; a 404 is a wrong path and a
// 500 an error, never ready (§5.2).
func TestOneReadyWordIsOneRuleForAProcAndAContainer(t *testing.T) {
	for _, c := range []struct {
		code  int
		ready bool
	}{{200, true}, {302, true}, {404, false}, {500, false}} {
		port := served(t, c.code)

		f := newOnFake(t)
		exe := f.prog("web", func(*fake.Proc) {})
		in := f.m.Start(core.StartStep{ID: lease, Key: key, Index: 1, Cwd: f.root, Within: 1, ReadyPort: port,
			Step: core.Proc{Name: "web", Exe: exe, Argv: []core.Word{core.Text("web")}, Ready: core.ProbeHTTP{Port: "web", Path: "/health"}}})
		_, proc := in.(core.Started)

		k := container.Kind{Driver: running{}}
		spec, _ := json.Marshal(container.Spec{Ports: []container.Port{{Name: "web", Host: strconv.Itoa(int(port)), Container: 80}}, Ready: "http:web/health"})
		ctx, cancel := context.WithTimeout(context.Background(), 1e9)
		_, failed := k.StartObject(ctx, key, core.LeaseMark{ID: lease, Step: "obj"}, spec)
		cancel()
		ctr := failed == nil

		if proc != c.ready || ctr != c.ready {
			t.Errorf("HTTP %d: a proc ready %v, a container ready %v; want both %v", c.code, proc, ctr, c.ready)
		}
	}
}
