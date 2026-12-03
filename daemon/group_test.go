package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/wire"
)

// group is a process group as a call's CLI records it: its id and its
// leader's start time.
type group struct {
	id    int
	start int64
}

// record writes g in a call's folder as the CLI does (cmd/lease's
// writePgid): "<id> <start>" in .pgid.
func (g group) record(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".pgid"), []byte(fmt.Sprintf("%d %d", g.id, g.start)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// groupOf starts a real sleep in a process group of its own, as a call's
// command runs, reaped as soon as it exits; the test's end kills it.
func groupOf(t *testing.T) (*exec.Cmd, <-chan struct{}, group) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-exited })
	h, ok := machine.HandleOf(cmd.Process.Pid)
	if !ok {
		t.Fatalf("no handle of pid %d", cmd.Process.Pid)
	}
	return cmd, exited, group{id: cmd.Process.Pid, start: h.StartUs}
}

// openCall opens a call for the test's own process, as `lease run` does,
// and returns its folder.
func (r *rig) openCall() string {
	r.t.Helper()
	me, ok := machine.HandleOf(os.Getpid())
	if !ok {
		r.t.Fatal("no handle of this process")
	}
	r.p.Outside(me) // the call's CLI, live until the test ends
	tmp := r.ok(r.do(wire.Request{Op: wire.OpOpen, Owner: r.owner}), "open").Tmp
	if tmp == "" {
		r.t.Fatal("the open named no call folder")
	}
	return tmp
}

// A call's end stops its command's process group, recorded in the call's
// folder with its leader's start time (daemon/machine/group.go): the group's live
// members are named in the end's reply, then the group is signalled until
// it is gone. A process carrying the call's mark is killed by it too.
func TestACallsEndKillsItsRecordedGroup(t *testing.T) {
	r := newRig(t)
	tmp := r.openCall()
	cmd, exited, g := groupOf(t)
	g.record(t, tmp)
	marked := r.p.Start("TMPDIR=" + tmp)
	rep := r.ok(r.do(wire.Request{Op: wire.OpEnd, Owner: r.owner}), "end")
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the call's group outlived its end")
	}
	if ws := cmd.ProcessState.Sys().(syscall.WaitStatus); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the group's leader ended %v, want by TERM", cmd.ProcessState)
	}
	if want := fmt.Sprintf("sleep, pid %d", g.id); !slices.Contains(rep.Stopped, want) {
		t.Errorf("stopped = %q, want %q", rep.Stopped, want)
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
	_, exited, g := groupOf(t)
	g.start++ // the pid's process is not the one the call recorded
	g.record(t, tmp)
	rep := r.ok(r.do(wire.Request{Op: wire.OpEnd, Owner: r.owner}), "end")
	select {
	case <-exited:
		violates(t, "I3", "the end of a call signalled group %d, whose leader is not the one recorded", g.id)
	case <-time.After(300 * time.Millisecond):
	}
	if len(rep.Stopped) > 0 {
		t.Errorf("stopped = %q, want nothing", rep.Stopped)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".pgid")); !os.IsNotExist(err) {
		t.Errorf("the call's folder outlived its end: %v", err)
	}
	r.close()
}
