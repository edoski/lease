package dst

import (
	"testing"

	"github.com/edoski/lease/core"
)

func TestDebugSeed(t *testing.T) {
	s := Run(4, Config{Actions: 120, Faults: true, Crashes: true, Trace: true})
	c := s.calls[core.CallID("117@83")]
	t.Logf("cli: %+v alive=%v", c, c != nil && c.proc.alive)
	if c != nil {
		t.Logf("proc %+v", *c.proc)
	}
	for _, line := range []string{} {
		t.Log(line)
	}
}
