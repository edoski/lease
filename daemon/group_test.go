package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
)

// record writes a group in a call's folder as the CLI does (cmd/lease's
// writePgid): its leader's "<pid> <start>" in .pgid.
func record(t *testing.T, dir string, leader core.ProcHandle) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".pgid"), []byte(fmt.Sprintf("%d %d", leader.Pid, leader.StartUs)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// groupOf is a call's command as it runs: a leader of its own process
// group and a child in it, neither carrying a mark.
func (r *rig) groupOf() (leader, child *fake.Proc) {
	leader = r.p.Start()
	return leader, r.p.Group(leader)
}

// openCall opens a call for the fake's client, every request's peer, as
// `lease run` does, and returns its folder.
func (r *rig) openCall() string {
	r.t.Helper()
	tmp := r.ok(r.do(wire.Request{Op: wire.OpOpen, Owner: r.owner}), "open").Tmp
	if tmp == "" {
		r.t.Fatal("the open named no call folder")
	}
	return tmp
}

// A call's end stops its command's process group, recorded in the call's
// folder with its leader's start time: the daemon hands it to KillCall,
// whose targets (platform.CallTargets) take the group's processes, named in
// the end's reply. A process carrying the call's mark is killed by it too.
func TestACallsEndKillsItsRecordedGroup(t *testing.T) {
	r := newRig(t)
	tmp := r.openCall()
	leader, child := r.groupOf()
	record(t, tmp, leader.H)
	marked := r.p.Start("TMPDIR=" + tmp)
	ended := r.p.Watch(leader.H)
	rep := r.ok(r.do(wire.Request{Op: wire.OpEnd, Owner: r.owner}), "end")
	if leader.Alive() || child.Alive() {
		t.Fatal("the call's group outlived its end")
	}
	if x := <-ended; x.Signal != core.SigTERM {
		t.Errorf("the group's leader ended %+v, want by TERM", x)
	}
	for _, p := range []*fake.Proc{leader, child, marked} {
		if want := fmt.Sprintf("fake, pid %d", p.H.Pid); !slices.Contains(rep.Stopped, want) {
			t.Errorf("stopped = %q, want %q", rep.Stopped, want)
		}
	}
	if marked.Alive() {
		t.Error("a process carrying the call's mark outlived its end")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("the call's folder outlived its end: %v", err)
	}
	r.close()
}

// A recorded group whose leader is another process now, by its start time,
// is not the call's: its end signals nothing (I3).
func TestACallsEndSparesAGroupThatIsNotTheRecordedOne(t *testing.T) {
	r := newRig(t)
	tmp := r.openCall()
	leader, child := r.groupOf()
	stale := leader.H
	stale.StartUs++ // the pid's process is not the one the call recorded
	record(t, tmp, stale)
	rep := r.ok(r.do(wire.Request{Op: wire.OpEnd, Owner: r.owner}), "end")
	if !leader.Alive() || !child.Alive() {
		violates(t, "I3", "the end of a call signalled group %d, whose leader is not the one recorded", stale.Pid)
	}
	if len(rep.Stopped) > 0 {
		t.Errorf("stopped = %q, want nothing", rep.Stopped)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".pgid")); !os.IsNotExist(err) {
		t.Errorf("the call's folder outlived its end: %v", err)
	}
	r.close()
}

// A call's stop that fails is retried on the next outside event, with the
// groups still recorded. By then its group may have died whole and its id
// gone to a new process, a daemon's setsid: the retry takes from the group
// only what the failed stop found (I3).
func TestARetriedCallStopSparesAGroupBornSince(t *testing.T) {
	r := newRig(t)
	id := r.ok(r.get("objish"), "get").Lease // an owner to ask: the outside event's batch retries
	tmp := r.openCall()
	leader, child := r.groupOf()
	record(t, tmp, leader.H)
	r.p.FailKills(func(_ core.Key, _ string, c core.CallID) error {
		if c != "" {
			return errors.New("1 process survives SIGKILL")
		}
		return nil
	})
	r.do(wire.Request{Op: wire.OpEnd, Owner: r.owner})
	leader.Exit(0)
	child.Exit(0)
	reused := r.p.Group(leader) // a process of the id's next group, born after the failed stop
	r.p.FailKills(nil)
	calls := func() (n int) {
		for _, k := range r.p.Kills() {
			if strings.HasPrefix(k, "call ") {
				n++
			}
		}
		return n
	}
	r.onLoop(func() { r.d.deliver(core.Hint{}) })
	for deadline := time.Now().Add(5 * time.Second); calls() < 2 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if calls() < 2 {
		t.Fatalf("the failed call stop was not retried: kills %q", r.p.Kills())
	}
	if !reused.Alive() {
		violates(t, "I3", "the retried stop of a call killed pid %d, born in group %d after the stop failed", reused.H.Pid, leader.H.Pid)
	}
	reused.Exit(0)
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}
