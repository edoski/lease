package machine

import (
	"context"
	"fmt"

	"github.com/edoski/lease/core"
)

// templateStep is a kind's template, cloned into the lease at start. The
// core stops one only when a crash cut its build: it stops as its kind
// stops it, and one no kind runs by TERM and Grace, so a delete still ends.
type templateStep struct {
	m *Machine
	t core.Template
}

func (s templateStep) start(ctx context.Context, e core.StartStep) (core.StepRun, error) {
	tk, ok := s.m.kinds.Templates(s.t.Kind)
	if !ok {
		return nil, failAs(core.KindJob, fmt.Errorf("no template kind %q", s.t.Kind))
	}
	cl, f := tk.StartTemplate(ctx, e.Key, s.t, env(e.Env))
	if f != nil {
		return nil, &kindFailed{f}
	}
	return cl, nil
}

func (s templateStep) stop(_ context.Context, e core.StopStep) error { return s.halt(e.Key) }

func (s templateStep) delete(_ context.Context, e core.DeleteStep) error { return s.halt(e.Key) }

func (s templateStep) halt(k core.Key) error {
	if tk, ok := s.m.kinds.Templates(s.t.Kind); ok {
		return tk.StopTemplate(k, s.t)
	}
	return s.m.p.Kill(k, s.t.Name, "TERM", Grace)
}
