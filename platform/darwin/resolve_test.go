package darwin

import (
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

func hd(pid int) core.ProcHandle { return core.ProcHandle{Pid: pid, StartUs: int64(pid) * 10} }

var web platform.Tag = platform.StepTag{Key: "aaaaa", Step: "web"}

func st(h core.ProcHandle, seq uint64) stamp {
	return stamp{Member: platform.Member{H: h, Tag: web}, seq: seq}
}

func TestRemember(t *testing.T) {
	procs := []platform.Proc{{H: hd(100), Parent: 1, Pgid: 100}, {H: hd(101), Parent: 1, Pgid: 99}}
	stamps := []stamp{
		st(hd(100), 1),
		st(core.ProcHandle{Pid: 98, StartUs: 1}, 2),  // exited
		st(core.ProcHandle{Pid: 100, StartUs: 1}, 3), // pid reused
		st(core.ProcHandle{Pid: 97, StartUs: 1}, 6),  // spawned after the table was read
	}
	found := map[int]platform.Member{101: {H: hd(101), Tag: web}}
	out, changed := remember(stamps, found, procs, 5, 7)
	if !changed || len(out) != 3 || out[0].H != hd(100) || out[1].H.Pid != 97 || out[2].H != hd(101) || out[2].seq != 7 {
		t.Errorf("remember = %+v, %v", out, changed)
	}
	if _, changed := remember(out, found, procs, 5, 8); changed {
		t.Error("an unchanged set reported a change")
	}
	if out, _ := remember(out, found, procs, 8, 9); len(out) != 2 {
		t.Errorf("a later table did not prune the gone spawn: %+v", out)
	}
}
