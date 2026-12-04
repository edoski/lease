package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
)

// The daemon's own checks of the invariants (design §2), each tagged in the
// code so that scripts/guards removes it and expects the test here to fail
// on that invariant: I3 and I14 in the machine, I8 in the listener check,
// I3 in the group kill (group_test.go).

// I8: a get is ready only when a member of the lease serves its port. A
// postmaster that listens on nothing, or whose port another process serves,
// fails the get.
func TestReadyMeansAMemberServesThePort(t *testing.T) {
	cases := []struct {
		name string
		run  func(r *rig) func(*fake.Proc)
	}{
		{"nothing listens", func(*rig) func(*fake.Proc) { return func(*fake.Proc) {} }},
		{"another process listens", func(r *rig) func(*fake.Proc) {
			return func(p *fake.Proc) {
				var port uint16
				fmt.Sscan(p.Arg("-p"), &port)
				r.p.Start().Listen(port) // no mark: no member of any lease
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.p.Program(r.exe("postgres"), c.run(r))
			rep := r.get("pgish")
			if rep.Refusal == nil {
				violates(t, "I8", "%s is ready, but no member serves its port", rep.Lease)
			}
			r.ok(r.verb(wire.OpRm, "pgish"), "rm")
			r.close()
		})
	}
}

// I3: a shed removes a scratch folder only while it is the one the lease
// made, by device and inode: one put in its place survives.
func TestAShedRemovesOnlyTheFolderTheLeaseMade(t *testing.T) {
	r := newRig(t)
	id := r.ok(r.get("pgish"), "get").Lease
	scratch := filepath.Join(string(r.root), string(r.lease(id).Key), "scratch")
	if err := os.Rename(scratch, scratch+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(scratch, "theirs")
	if err := os.WriteFile(theirs, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.ok(r.verb(wire.OpStop, id), "stop")
	if _, err := os.Stat(theirs); err != nil {
		violates(t, "I3", "the shed removed %s, a folder the lease did not make: %v", scratch, err)
	}
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}

// I14: a folder outside the lease's own is never removed, even one whose
// record names it exactly.
func TestAStopRemovesNoFolderOutsideTheLease(t *testing.T) {
	r := newRig(t)
	id := r.ok(r.get("pgish"), "get").Lease
	l := r.lease(id)
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(outside)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	run := core.DirMade{Path: core.AbsPath(outside), Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
	in := r.d.m.Stop(core.StopStep{ID: l.ID, Key: l.Key, Step: core.Dir{Name: "scratch", Class: core.Scratch}, Run: run})
	if _, err := os.Stat(keep); err != nil {
		violates(t, "I14", "a stop removed %s, outside the lease folder (%#v)", outside, in)
	}
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}

// I14: a lease's folder is made inside its own; a link put where it goes,
// to a folder elsewhere, fails the start instead of being used.
func TestAStartRefusesALinkWhereItsFolderGoes(t *testing.T) {
	r := newRig(t)
	id := r.ok(r.get("pgish"), "get").Lease
	r.ok(r.verb(wire.OpStop, id), "stop")
	scratch := filepath.Join(string(r.root), string(r.lease(id).Key), "scratch")
	outside := t.TempDir()
	if err := os.Symlink(outside, scratch); err != nil {
		t.Fatal(err)
	}
	if rep := r.get("pgish"); rep.Refusal == nil {
		violates(t, "I14", "%s resumed with its scratch folder a link to %s", id, outside)
	}
	os.Remove(scratch)
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}
