package platform

import (
	"testing"

	"github.com/edoski/lease/core"
)

const testRoot core.AbsPath = "/Users/edo/.lease"

// p is a process; tmpdir "-" means a readable environment with no TMPDIR,
// "" an unreadable one.
func p(pid, ppid, pgid int, tmpdir string) Proc {
	x := Proc{H: hd(pid), Parent: ppid, Pgid: pgid, Exe: "/usr/bin/x", Env: tmpdir != "", Tmpdir: tmpdir}
	if tmpdir == "-" {
		x.Tmpdir = ""
	}
	return x
}

func hd(pid int) core.ProcHandle { return core.ProcHandle{Pid: pid, StartUs: int64(pid) * 10} }

var (
	web    Tag = StepTag{Key: "aaaaa", Step: "web"}
	api    Tag = StepTag{Key: "aaaaa", Step: "api"}
	onCall Tag = CallTag{Call: "500@5000"}
)

func TestResolve(t *testing.T) {
	procs := []Proc{
		p(100, 1, 100, "/Users/edo/.lease/aaaaa/tmp/web/"), // rule 3, a step
		p(101, 100, 101, ""),                               // rule 4 by parent: its own group, no TMPDIR
		p(102, 1, 100, ""),                                 // rule 4 by group leader, parent gone
		p(103, 101, 103, "/var/folders/x/T/"),              // a TMPDIR moved out of the root: the closure
		p(104, 100, 100, "/Users/edo/.lease/aaaaa/home/"),  // the lease's folder: step from the closure
		p(105, 1, 105, "/Users/edo/.lease/aaaaa/home/"),    // the lease's folder, no closure: the lease
		p(106, 1, 106, ""),                                 // stamped: rule 1
		p(107, 106, 106, ""),                               // closure from a stamp
		p(200, 1, 200, ""),                                 // a stamp whose start time differs: reused pid
		p(300, 1, 300, "/Users/edo/.lease/c/500@5000/"),    // a call's command
		p(500, 1, 500, "/var/folders/x/T/"),                // a call's CLI: no member
		p(501, 500, 501, ""),                               // the CLI's command, env unreadable
		p(502, 500, 502, "/tmp/elsewhere/"),                // the CLI's command, its TMPDIR moved
		p(503, 1, 500, "-"),                                // in the CLI's group, not its child: a pipeline's other side
		p(600, 1, 600, "/Users/edo/.lease/aaaaa/tmp/web/"), // a shared daemon a member started
		p(601, 600, 601, "/Users/edo/.lease/aaaaa/tmp/web/"),
		p(700, 1, 699, ""),                               // group 699: its stamped leader exited; its pid may be reused
		p(701, 100, 701, "-"),                            // a readable env without TMPDIR: the closure
		p(800, 1, 800, "/Users/edo/.lease/bad/tmp/web/"), // not a key
		p(900, 901, 900, ""), p(901, 900, 901, ""),       // a cycle names nothing
		p(902, 1, 902, "/Users/edo/.leasex/aaaaa/tmp/web/"), // a sibling of the root
		p(1000, 1, 1000, "/var/folders/x/T/"),               // in api's scope (Linux), stamped web: the stamp wins
		p(1001, 1, 1001, "/var/folders/x/T/"),               // in api's scope, no stamp: the scope beats the TMPDIR
		p(1002, 100, 1002, ""),                              // another user's, child of a member: no signal reaches it
		p(1003, 1002, 1003, ""),                             // its child, ours: the closure stops at the foreign one
	}
	for i, x := range procs {
		switch x.H.Pid {
		case 600:
			procs[i].Exe = "/opt/homebrew/bin/watchman"
		case 1000, 1001:
			procs[i].Scope = api
		case 1002:
			procs[i].Foreign = true
		}
	}
	stamps := []Member{
		{H: hd(106), Tag: api},
		{H: core.ProcHandle{Pid: 200, StartUs: 1}, Tag: api},
		{H: core.ProcHandle{Pid: 699, StartUs: 6990}, Tag: web},
		{H: hd(1000), Tag: web},
	}
	r := NewResolver(testRoot, SkipSet([]core.AbsPath{"/opt/homebrew/bin/watchman"}), Table(procs), stamps, []core.CallID{"500@5000"})
	got := map[int]Member{}
	for _, x := range procs {
		if m, ok := r.Of(x.H.Pid); ok {
			got[x.H.Pid] = m
		}
	}
	want := map[int]Tag{
		100: web, 101: web, 102: web, 103: web, 104: web, 105: StepTag{Key: "aaaaa"},
		106: api, 107: api, 300: onCall, 501: onCall, 502: onCall,
		701: web, 1000: web, 1001: api,
	}
	for pid, tag := range want {
		if got[pid].Tag != tag || got[pid].H != hd(pid) {
			t.Errorf("pid %d: %+v, want %+v", pid, got[pid], tag)
		}
	}
	for pid, m := range got {
		if _, ok := want[pid]; !ok {
			t.Errorf("pid %d is a member of %+v, want none", pid, m.Tag)
		}
	}
	closed := map[int]bool{}
	for _, m := range r.Closed() {
		closed[m.H.Pid] = true
	}
	for _, pid := range []int{101, 102, 103, 107, 501, 502, 701} {
		if !closed[pid] {
			t.Errorf("Closed lacks pid %d, which only the closure names", pid)
		}
	}
	if len(closed) != 7 {
		t.Errorf("Closed = %v, want only what the closure named", r.Closed())
	}
}

// A resolver reads a process only when a rule needs it: MemberOf on Linux
// reads one process and its ancestors, never the whole table.
func TestResolveReadsOnlyWhatItNeeds(t *testing.T) {
	procs := []Proc{p(100, 1, 100, "/Users/edo/.lease/aaaaa/tmp/web/"), p(101, 100, 101, ""), p(300, 1, 300, "-")}
	read := map[int]int{}
	table := Table(procs)
	r := NewResolver(testRoot, nil, func(pid int) (Proc, bool) { read[pid]++; return table(pid) }, nil, nil)
	if m, ok := r.Of(101); !ok || m.Tag != web {
		t.Fatalf("Of(101) = %+v %v", m, ok)
	}
	r.Of(101)
	if read[300] != 0 || read[101] != 1 || read[100] != 1 {
		t.Errorf("reads = %v, want 100 and 101 once each", read)
	}
}
