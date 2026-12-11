package main

import (
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/view"
)

// A container that carries lease's mark is a lease's only while the daemon
// holds that lease; one that outlived its lease is a stray with a next line
// (edoski/lease#13: eve's Inspector container outlived lease stop and doctor
// counted it as fine).
func TestDoctorListsAContainerWhoseLeaseIsGone(t *testing.T) {
	objs := []listed{
		{name: "lease-k1z9p-db", state: "running", labels: map[string]string{"lease.mark": "db-k1z9p/db"}, labelsRead: true},
		{name: "lease-q2w3e-s3", state: "running", labels: map[string]string{"lease.mark": "s3-q2w3e/s3"}, labelsRead: true},
		{name: "hand-made", state: "running", labels: map[string]string{}, labelsRead: true},
	}
	got := unmarked("apple", "container rm -f", objs, map[core.LeaseID]bool{"s3-q2w3e": true})
	var problems []string
	for _, f := range got {
		if f.problem != "" {
			problems = append(problems, f.what+": "+f.problem+"; next: "+f.next)
		}
	}
	want := []string{
		"apple container lease-k1z9p-db: its lease db-k1z9p is gone (running); next: container rm -f lease-k1z9p-db",
		"apple container hand-made: no lease.mark label (running); next: container rm -f hand-made",
	}
	if strings.Join(problems, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(problems, "\n"), strings.Join(want, "\n"))
	}
	if got := unmarked("apple", "container rm -f", objs[1:2], map[core.LeaseID]bool{"s3-q2w3e": true}); len(got) != 1 || got[0].problem != "" {
		t.Errorf("a held lease's container: %+v, want one ok line", got)
	}
	if got := unmarked("apple", "container rm -f", objs[1:2], nil); len(got) != 1 || !strings.Contains(got[0].problem, "not checked without the daemon") {
		t.Errorf("without the daemon: %+v", got)
	}
}

// A slot's holder is stale when its CLI is gone, or the CLI's pid is
// another process now, or its owner reads ended; one whose owner reads
// unknown is flagged too, since its settling would not free the slot.
func TestDoctorFlagsAStaleSlotHolder(t *testing.T) {
	live := core.ProcHandle{Pid: 10, StartUs: 1}
	handles := map[int]core.ProcHandle{10: live, 11: {Pid: 11, StartUs: 99}}
	handleOf := func(pid int) (core.ProcHandle, bool) { h, ok := handles[pid]; return h, ok }
	holds := []view.SlotHold{
		{Slot: "a", Call: "10@1", CLI: live, Run: "pid 10 (prove), by t3:thread/x"},
		{Slot: "b", Call: "12@1", CLI: core.ProcHandle{Pid: 12, StartUs: 1}, Run: "pid 12 (prove), by t3:thread/x", Waiting: 2},
		{Slot: "c", Call: "11@1", CLI: core.ProcHandle{Pid: 11, StartUs: 1}, Run: "pid 11 (prove), by t3:thread/x"},
		{Slot: "d", Call: "10@1", CLI: live, Run: "pid 10 (prove), by t3:thread/y", Ended: true},
		{Slot: "e", Call: "10@1", CLI: live, Run: "pid 10 (prove), by t3:thread/z", Unknown: "no answer from its source"},
	}
	got := slotHolders(holds, handleOf, "restart")
	want := []string{"ok slot a: held by call 10@1", "fix slot b: stale holder: call 12@1 (pid 12 (prove), by t3:thread/x) still holds it, but its CLI is gone, 2 waiting; next: restart", "fix slot c: stale holder", "fix slot d: stale holder: call 10@1 (pid 10 (prove), by t3:thread/y) still holds it, but its owner reads ended", "fix slot e: holder call 10@1"}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i].String(), w) {
			t.Errorf("line %d = %q, want it to start %q", i, got[i], w)
		}
	}
}
