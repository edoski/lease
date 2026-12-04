package main

import (
	"strings"
	"testing"

	"github.com/edoski/lease/core"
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
