package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

// unansweredRig is a daemon whose one owner source serves scheme t, and
// which acts on it.
func unansweredRig(t *testing.T) *rig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEASE_TEST_OWNER", "serve")
	cfg := &config.Config{}
	cfg.Owner.Sources, cfg.Owner.Acting = []string{self}, []string{"t"}
	cfg.Owner.From = []string{"$LEASE_OWNER", "t:$T3CODE_THREAD_ID"}
	return newRigWith(t, cfg)
}

// A get whose owner no source can answer is refused, naming the owner form
// a source serves: nothing would read its owner ended, and on 11 Dec the
// Mac held 13 such leases and OVH 65 GiB of them (§5.3).
func TestAGetNoSourceCanAnswerIsRefused(t *testing.T) {
	r := unansweredRig(t)
	r.owner = "builder:x"
	rf := r.get("objish").Refusal
	if rf == nil || rf.Class != core.ClassRefused || !strings.Contains(rf.Cause, `owner builder:x: no owner source serves "builder"`) || !strings.Contains(rf.Next, "LEASE_OWNER=t:$T3CODE_THREAD_ID") {
		t.Fatalf("get as builder:x: %+v, want refused naming t:$T3CODE_THREAD_ID", rf)
	}
	r.owner = "t:a"
	r.ok(r.get("objish"), "get as an owner the source serves")
	r.ok(r.do(wire.Request{Op: wire.OpRm, Owner: r.owner, Target: "objish"}), "rm")
}

// A lease whose owner's source has no record of it is listed by doctor,
// kept while it was used within UnansweredIdle, then shed and deleted by
// two batches past it: the two-step delete of an ended owner (I5).
func TestALeaseNoSourceCanAnswerGoesAfterItsIdleBound(t *testing.T) {
	r := unansweredRig(t)
	r.owner = "t:absent"
	id := r.ok(r.get("objish"), "get as an absent owner").Lease
	doc := r.ok(r.do(wire.Request{Op: wire.OpDoctor}), "doctor")
	if !strings.Contains(string(doc.Body), `"unanswered":[{"lease":"`+id+`"`) || !strings.Contains(string(doc.Body), "no such owner in the record") {
		t.Fatalf("doctor does not list %s: %s", id, doc.Body)
	}
	batch := func() {
		r.onLoop(func() { r.d.deliver(core.Hint{}) })
		time.Sleep(200 * time.Millisecond) // the batch's answer comes back off the loop
	}
	r.skew.Store(int64(UnansweredIdle - time.Hour))
	batch()
	batch()
	if st := core.StateName(r.lease(id).State); st != "ready" {
		t.Fatalf("%s is %s an hour before its bound, want ready", id, st)
	}
	r.skew.Store(int64(UnansweredIdle + time.Hour))
	for deadline := time.Now().Add(10 * time.Second); ; {
		batch()
		gone := false
		r.onLoop(func() { gone = r.d.exe.State().Leases[core.LeaseID(id)] == nil })
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still %s past its bound", id, core.StateName(r.lease(id).State))
		}
	}
}
