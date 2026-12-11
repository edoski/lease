package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/wire"
)

// Runs naming one slot run one at a time, in the order they opened; a
// holder's CLI that dies without its end frees the slot, as its exit ends
// its call (I12, I23).
func TestSlotRunsQueueAndACrashFreesTheSlot(t *testing.T) {
	r := newRig(t)
	first := r.call(wire.Request{Slot: "heavy-proof"})
	first.reply(5*time.Second, "the first run")
	second := r.call(wire.Request{Slot: "heavy-proof"})
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(r.ls(), "1 waiting: "+string(second.id)); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the second run never queued:\n%s", r.ls())
		}
	}
	third := r.call(wire.Request{Slot: "heavy-proof"})
	plain := r.call(wire.Request{})
	plain.reply(5*time.Second, "a plain run beside the slot")
	second.waits(200*time.Millisecond, "the second run, behind the holder")
	third.waits(50*time.Millisecond, "the third run")
	if ls := r.ls(); !strings.Contains(ls, "slot: heavy-proof 1/1: "+string(first.id)) || !strings.Contains(ls, "2 waiting: "+string(second.id)) {
		t.Fatalf("ls --all shows no holder and queue:\n%s", ls)
	}

	first.cli.Exit(137) // killed: no end request, its exit alone
	second.reply(5*time.Second, "the second run, once the holder's CLI died")
	third.waits(200*time.Millisecond, "the third run, behind the second")
	second.end()
	third.reply(5*time.Second, "the third run")
	third.end()
	plain.end()
}

// A run whose owner settles while it holds the slot is stopped, its CLI
// with it, and the next run takes the slot (I23).
func TestASettledOwnersRunFreesTheSlot(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEASE_TEST_OWNER", "serve")
	cfg := &config.Config{}
	cfg.Owner.Sources, cfg.Owner.Acting = []string{self}, []string{"t"}
	r := newRigWith(t, cfg)
	r.owner = "t:settled"
	gone := r.call(wire.Request{Slot: "heavy-proof"})
	gone.reply(5*time.Second, "the settled owner's run, let in before the batch reads it")
	r.owner = "t:live"
	next := r.call(wire.Request{Slot: "heavy-proof"})
	for deadline := time.Now().Add(10 * time.Second); gone.cli.Alive(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the settled owner's CLI still lives:\n%s", r.ls())
		}
	}
	next.reply(5*time.Second, "the next run, once the settled owner's run stopped")
	var open bool
	r.onLoop(func() { open = r.d.exe.State().Calls[gone.id] != nil })
	if open {
		t.Fatal("violates I23: the settled owner's call is still open")
	}
	next.end()
}

// ls is `lease ls --all`.
func (r *rig) ls() string {
	r.t.Helper()
	var out string
	r.onLoop(func() { out = r.d.view.Ls(view.CopyState(r.d.exe.State()), true, core.OwnerURI{}, view.CPU{}) })
	return out
}
