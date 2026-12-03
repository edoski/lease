package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

var errEngine = errors.New("engine refused")

// A stop that fails, an object the engine does not stop or a postmaster
// that survives its kill, answers at once with the stop-failed line, exit
// 4, and ls prints it under the lease (§2.2, docs/cli.md); once the engine
// or the kill works again, rm removes the lease and the daemon exits.
func TestAFailedStopAnswersItsLineAndRmRetries(t *testing.T) {
	cases := []struct {
		name, kind, step string
		fail             func(r *rig, fail bool)
	}{
		{"an object the engine does not stop", "objish", "ctr", func(r *rig, fail bool) {
			r.obj.mu.Lock()
			defer r.obj.mu.Unlock()
			r.obj.failStop = nil
			if fail {
				r.obj.failStop = errEngine
			}
		}},
		{"a postmaster that survives its kill", "pgish", "postgres", func(r *rig, fail bool) {
			r.p.FailKills(nil)
			if fail {
				r.p.FailKills(func(_ core.Key, step string, _ core.CallID) error {
					if step == "postgres" {
						return errors.New("1 process survives SIGKILL")
					}
					return nil
				})
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			id := r.ok(r.get(c.kind), "get").Lease
			c.fail(r, true)
			rf := r.verb(wire.OpStop, id).Refusal
			if rf == nil {
				t.Fatal("the stop answered success")
			}
			line := rf.Line()
			if !strings.HasPrefix(line, "lease: stop-failed: "+id+": "+c.step+" ") || !strings.HasSuffix(line, "; next: lease rm "+id) || rf.Class.Exit() != 4 {
				t.Errorf("stop = %q, exit %d; want lease: stop-failed: %s: %s <cause>; next: lease rm %s, exit 4", line, rf.Class.Exit(), id, c.step, id)
			}
			ls := r.ok(r.do(wire.Request{Op: wire.OpLs, Owner: r.owner}), "ls").Text
			if !strings.Contains(ls, "    "+rf.Error()+"\n") {
				t.Errorf("ls lacks the stop's line under the lease:\n%s", ls)
			}
			c.fail(r, false)
			if got := r.ok(r.verb(wire.OpRm, id), "rm").Text; !strings.HasPrefix(got, "REMOVED="+id) {
				t.Errorf("rm = %q", got)
			}
			r.close()
		})
	}
}
