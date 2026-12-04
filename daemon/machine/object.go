package machine

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/edoski/lease/core"
)

// objectStep is an object a kind runs on its engine (a container): it
// starts and publishes its ports, stops keeping its data, and is
// destroyed at a delete. Each start and stop updates the object-port
// cache the daemon's I8 check reads.
type objectStep struct {
	m *Machine
	o core.Object
}

func (s objectStep) start(ctx context.Context, e core.StartStep) (core.StepRun, error) {
	o, ok := s.m.kinds.Objects(s.o.Driver)
	if !ok {
		return nil, failAs(core.KindToolchain, fmt.Errorf("no kind runs %s objects", s.o.Driver))
	}
	up, f := o.StartObject(ctx, e.Key, e.Mark, s.o.Spec)
	if f != nil {
		return nil, &kindFailed{f}
	}
	s.m.CacheObject(e.Mark, up)
	return up, nil
}

func (s objectStep) stop(ctx context.Context, e core.StopStep) error {
	o, ok := s.m.kinds.Objects(s.o.Driver)
	if !ok {
		return fmt.Errorf("object %s: no kind runs %s objects", e.Mark.Step, s.o.Driver)
	}
	if err := o.StopObject(ctx, e.Key, e.Mark); err != nil {
		return fmt.Errorf("object %s: %w", e.Mark.Step, err) // it may still run, and serve its ports
	}
	s.m.uncacheObject(e.Mark)
	return nil
}

func (s objectStep) delete(ctx context.Context, e core.DeleteStep) error {
	o, ok := s.m.kinds.Objects(s.o.Driver)
	if !ok {
		return fmt.Errorf("object %s: no kind runs %s objects", e.Mark.Step, s.o.Driver)
	}
	if err := o.DestroyObject(ctx, e.Key, e.Mark); err != nil {
		return fmt.Errorf("object %s: %w", e.Mark.Step, err)
	}
	s.m.uncacheObject(e.Mark)
	return nil
}

// CacheObject records an object's published loopback ports as its own: a
// start's, or one a recovered state says runs. The daemon's I8 check finds
// them by ObjectAt, since the engine's own listing costs 21 to 103 ms
// (docs/container.md).
func (m *Machine) CacheObject(mark core.LeaseMark, up core.ObjectUp) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range up.Out {
		if len(k) < 5 || k[:5] != "addr." {
			continue
		}
		if ap, err := netip.ParseAddrPort(v); err == nil && ap.Addr().IsLoopback() {
			m.objPorts[ap.Port()] = mark
		}
	}
}

func (m *Machine) uncacheObject(mark core.LeaseMark) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p, x := range m.objPorts {
		if x == mark {
			delete(m.objPorts, p)
		}
	}
}

// ObjectAt names the object that publishes port, if one of the machine's
// running objects does.
func (m *Machine) ObjectAt(port uint16) (core.LeaseMark, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mark, ok := m.objPorts[port]
	return mark, ok
}
