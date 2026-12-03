package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/wire"
)

// The read verbs on a running pg-shaped lease, as the CLI asks them: why
// by id, pid, port and path; owns; ls and ls --all; logs; and the daemon's
// half of doctor.
func TestTheReadVerbsOnALiveLease(t *testing.T) {
	r := newRig(t)
	rep := r.ok(r.get("pgish", "major=17"), "get")
	id := rep.Lease
	l := r.lease(id)
	dir := filepath.Join(string(r.root), string(l.Key))
	pm := r.procs(l.Key, "postgres")[0]
	pid := pm.H.Pid
	port := pm.Arg("-p")
	read := func(req wire.Request) string {
		t.Helper()
		req.Owner = r.owner
		return r.ok(r.do(req), req.Op+" "+req.What).Text
	}
	has := func(what, text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q:\n%s", what, w, text)
			}
		}
	}

	why := read(wire.Request{Op: wire.OpWhy, What: id})
	has("why <id>", why, fmt.Sprintf("lease %s (pgish major=17), ready, owner test:o1 (no answer from its source)\n", id),
		"holders: none; want: run; idle 0s\n", "resolved: major=17\n",
		fmt.Sprintf("  postgres     up, pid %d\n", pid), "  pg           port "+port+"\n", "folder: "+dir+"\n")
	has("why <pid>", read(wire.Request{Op: wire.OpWhy, What: strconv.Itoa(pid)}),
		fmt.Sprintf("pid %d (postgres) is step postgres of %s\nlease %s", pid, id, id))
	has("why <port>", read(wire.Request{Op: wire.OpWhy, What: port}), fmt.Sprintf("port %s is claimed by %s\nlease %s", port, id, id))
	has("why <path>", read(wire.Request{Op: wire.OpWhy, What: filepath.Join(dir, "data")}), filepath.Join(dir, "data")+" is in "+id+"'s folder\n")
	if got := read(wire.Request{Op: wire.OpWhy, What: string(r.bin)}); got != "not leased: "+r.bin+"\n" {
		t.Errorf("why <a path no lease has> = %q", got)
	}

	owned := r.ok(r.do(wire.Request{Op: wire.OpOwns, Owner: r.owner, Pids: []int{pid, os.Getpid()}}), "owns").Owned
	if want := []wire.Owned{{Pid: pid, Lease: core.LeaseID(id), Owner: "test:o1"}}; !slices.Equal(owned, want) {
		t.Errorf("owns = %v, want the postmaster only", owned)
	}

	ls := read(wire.Request{Op: wire.OpLs})
	has("ls", ls, "ID ", id+" ", " ready ", "url=postgres://127.0.0.1:"+port+"/db", "test:o1")
	if strings.Contains(ls, "owner: ") || strings.Contains(ls, "load: ") {
		t.Errorf("ls without --all printed --all's lines:\n%s", ls)
	}
	all := read(wire.Request{Op: wire.OpLs, All: true})
	has("ls --all", all, "    owner: no answer from its source; holders: none; want: run; folder: ", "load: 1.0/8\n")
	r.owner = "test:o2"
	if got := read(wire.Request{Op: wire.OpLs}); strings.Contains(got, id) {
		t.Errorf("ls of another owner lists %s:\n%s", id, got)
	}
	if got := read(wire.Request{Op: wire.OpLs, All: true}); !strings.Contains(got, id) {
		t.Errorf("ls --all of another owner lacks %s:\n%s", id, got)
	}
	r.owner = "test:o1"

	logs := read(wire.Request{Op: wire.OpLogs, Target: id})
	has("logs", logs, "database system is ready to accept connections\n")
	if got := read(wire.Request{Op: wire.OpLogs, Target: "pgish", Step: "postgres", Grep: "nothing like it"}); got != "" {
		t.Errorf("logs --grep of nothing = %q", got)
	}
	if rf := r.do(wire.Request{Op: wire.OpLogs, Owner: r.owner, Target: "nosuch"}).Refusal; rf == nil || rf.Class != core.ClassGone {
		t.Errorf("logs of no lease = %v, want gone", rf)
	}

	stray := filepath.Join(string(r.root), "zzzz2")
	if err := os.MkdirAll(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	dr := r.ok(r.do(wire.Request{Op: wire.OpDoctor, Pids: []int{pid, os.Getpid()}}), "doctor")
	var doc view.DoctorReport
	if err := json.Unmarshal(dr.Body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Pid != os.Getpid() || doc.Leases != 1 || !slices.Equal(doc.IDs, []core.LeaseID{core.LeaseID(id)}) {
		t.Errorf("doctor = pid %d, %d leases %v; want this process, %s", doc.Pid, doc.Leases, doc.IDs, id)
	}
	if !slices.Equal(doc.Strays, []core.Key{"zzzz2"}) {
		t.Errorf("strays = %v, want the folder no lease has", doc.Strays)
	}
	if want := []core.SysVID{{Kind: 'm', Key: int64(pid), ID: 7}}; !slices.Equal(doc.SysV, want) {
		t.Errorf("sysv = %v, want %v", doc.SysV, want)
	}
	if want := map[int]string{pid: "lease " + id + " step postgres"}; len(doc.Members) != 1 || doc.Members[pid] != want[pid] {
		t.Errorf("members = %v, want %v", doc.Members, want)
	}
	os.Remove(stray)
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}
