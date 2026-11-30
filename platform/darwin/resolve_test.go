package darwin

import (
	"testing"

	"github.com/edoski/lease/core"
)

const testRoot core.AbsPath = "/Users/edo/.lease"

// p is a process; tmpdir "-" means a readable environment with no TMPDIR,
// "" an unreadable one.
func p(pid, ppid, pgid int, tmpdir string) proc {
	x := proc{h: hd(pid), ppid: ppid, pgid: pgid, exe: "/usr/bin/x", env: tmpdir != "", tmpdir: tmpdir}
	if tmpdir == "-" {
		x.tmpdir = ""
	}
	return x
}

func hd(pid int) core.ProcHandle { return core.ProcHandle{Pid: pid, StartUs: int64(pid) * 10} }

var (
	web    = mark{key: "aaaaa", step: "web"}
	api    = mark{key: "aaaaa", step: "api"}
	onCall = mark{call: "500@5000"}
)

func TestResolve(t *testing.T) {
	procs := []proc{
		p(100, 1, 100, "/Users/edo/.lease/aaaaa/tmp/web/"), // rule 3, a step
		p(101, 100, 101, ""),                               // rule 4 by parent: its own group, no TMPDIR
		p(102, 1, 100, ""),                                 // rule 4 by group leader, parent gone
		p(103, 101, 103, "/var/folders/x/T/"),              // a readable foreign TMPDIR beats the closure
		p(104, 100, 100, "/Users/edo/.lease/aaaaa/home/"),  // the lease's folder: step from the closure
		p(105, 1, 105, "/Users/edo/.lease/aaaaa/home/"),    // the lease's folder, no closure: the lease
		p(106, 1, 106, ""),                                 // stamped: rule 1
		p(107, 106, 106, ""),                               // closure from a stamp
		p(200, 1, 200, ""),                                 // a stamp whose start time differs: reused pid
		p(300, 1, 300, "/Users/edo/.lease/c/500@5000/"),    // a call's command
		p(500, 1, 500, "/var/folders/x/T/"),                // a call's CLI: no member
		p(501, 500, 501, ""),                               // the CLI's command, env unreadable
		p(600, 1, 600, "/Users/edo/.lease/aaaaa/tmp/web/"), // a shared daemon a member started
		p(601, 600, 601, "/Users/edo/.lease/aaaaa/tmp/web/"),
		p(700, 1, 699, ""),                               // group 699: its stamped leader exited; its pid may be reused
		p(701, 100, 701, "-"),                            // a readable env without TMPDIR: no closure
		p(800, 1, 800, "/Users/edo/.lease/bad/tmp/web/"), // not a key
		p(900, 901, 900, ""), p(901, 900, 901, ""),       // a cycle names nothing
		p(902, 1, 902, "/Users/edo/.leasex/aaaaa/tmp/web/"), // a sibling of the root
	}
	procs[12].exe = "/opt/homebrew/bin/watchman"
	stamps := []member{
		{h: hd(106), m: api},
		{h: core.ProcHandle{Pid: 200, StartUs: 1}, m: api},
		{h: core.ProcHandle{Pid: 699, StartUs: 6990}, m: web},
	}
	got := resolve(testRoot, skipSet([]core.AbsPath{"/opt/homebrew/bin/watchman"}), procs, stamps, []core.CallID{"500@5000"})
	want := map[int]mark{
		100: web, 101: web, 102: web, 104: web, 105: {key: "aaaaa"},
		106: api, 107: api, 300: onCall, 501: onCall,
	}
	for pid, m := range want {
		if got[pid].m != m || got[pid].h != hd(pid) {
			t.Errorf("pid %d: %+v, want %+v", pid, got[pid], m)
		}
	}
	for pid, s := range got {
		if _, ok := want[pid]; !ok {
			t.Errorf("pid %d is a member of %+v, want none", pid, s.m)
		}
	}
}

func TestRemember(t *testing.T) {
	procs := []proc{p(100, 1, 100, ""), p(101, 1, 99, "")}
	stamps := []member{
		{h: hd(100), m: web, seq: 1},
		{h: core.ProcHandle{Pid: 98, StartUs: 1}, m: web, seq: 2},  // exited
		{h: core.ProcHandle{Pid: 100, StartUs: 1}, m: web, seq: 3}, // pid reused
		{h: core.ProcHandle{Pid: 97, StartUs: 1}, m: web, seq: 6},  // spawned after the table was read
	}
	found := map[int]member{101: {h: hd(101), m: web}}
	out, changed := remember(stamps, found, procs, 5, 7)
	if !changed || len(out) != 3 || out[0].h != hd(100) || out[1].h.Pid != 97 || out[2].h != hd(101) || out[2].seq != 7 {
		t.Errorf("remember = %+v, %v", out, changed)
	}
	if _, changed := remember(out, found, procs, 5, 8); changed {
		t.Error("an unchanged set reported a change")
	}
	if out, _ := remember(out, found, procs, 8, 9); len(out) != 2 {
		t.Errorf("a later table did not prune the gone spawn: %+v", out)
	}
}
