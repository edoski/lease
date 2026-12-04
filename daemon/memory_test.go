package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// Below the memory floor (10% by default: 3.2 GiB of 32) a new top-level
// run waits, and runs once a reading reaches the floor's resume level; a
// run inside a running call's tree runs at once; a run whose --max passes
// exits with the reason and the numbers; ls --all shows the reading (I21).
func TestTheFloorHoldsNewRuns(t *testing.T) {
	fastSampler(t)
	r := newRig(t)
	outer := r.call(wire.Request{})
	outer.reply(5*time.Second, "a run with memory free")
	outer.run()

	r.p.SetMemory(platform.Mem{Avail: 2 << 30, Total: 32 << 30})
	waiting := r.call(wire.Request{})
	waiting.waits(300*time.Millisecond, "a new run below the floor")
	nested := r.call(wire.Request{Admitted: string(outer.id)})
	nested.reply(5*time.Second, "a run inside a running call's tree")
	bounded := r.call(wire.Request{Max: 1})
	select {
	case rep := <-bounded.replies:
		want := "waiting: memory: 2.0 GiB available, floor 3.2 GiB; new work waits until 4.0 GiB is; next: rerun with run_in_background and --max 3600"
		if rep.Refusal == nil || rep.Refusal.Error() != want {
			t.Fatalf("at --max: %+v, want %q", rep.Refusal, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("--max passed with no answer")
	}
	bounded.cli.Exit(3)
	if ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true, Owner: r.owner}), "ls --all").Text; !strings.Contains(ls, "memory: 2.0 GiB available, floor 3.2 GiB; new work from outside running calls waits until 4.0 GiB is") {
		t.Fatalf("ls --all shows no hold:\n%s", ls)
	}

	r.p.SetMemory(platform.Mem{Avail: 3<<30 + 600<<20, Total: 32 << 30}) // above the floor, below its resume level
	waiting.waits(300*time.Millisecond, "a new run between the floor and its resume level")
	r.p.SetMemory(platform.Mem{Avail: 8 << 30, Total: 32 << 30})
	waiting.reply(5*time.Second, "the waiting run once memory frees") // the sampler's next tick lets it in
	waiting.run()
	for _, k := range []*cliCall{waiting, nested, outer} {
		k.end()
	}
}
