package view

import (
	"fmt"
	"os"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/world"
)

// DoctorReport is the daemon's part of lease doctor: what its state knows.
// The CLI scans the machine and asks which of the pids it found are members.
type DoctorReport struct {
	Pid    int            `json:"pid"`
	Leases int            `json:"leases"`
	IDs    []core.LeaseID `json:"ids"`            // every lease the state holds, deleting ones included
	Strays []core.Key     `json:"strays"`         // lease folders with neither a lease nor a plan.json
	Torn   string         `json:"torn,omitempty"` // the torn tail this activation's journal cut
	SysV   []core.SysVID  `json:"sysv"`           // every id a lease's runs recorded
	// Members names the mark of each asked pid that is a member.
	Members map[int]string `json:"members"`
}

// Doctor is the part of lease doctor's report the state answers, read on
// the loop: every lease, every SysV id their runs recorded, and the lease
// folders with neither a lease nor a plan.json.
func (d View) Doctor(st *core.State) (DoctorReport, error) {
	rep := DoctorReport{Pid: os.Getpid(), Leases: len(st.Leases), Torn: d.Torn, Members: map[int]string{}}
	keys := map[core.Key]bool{}
	for _, l := range st.Leases {
		keys[l.Key] = true
		rep.IDs = append(rep.IDs, l.ID)
		for _, run := range l.Runs {
			rep.SysV = append(rep.SysV, sysvOf(run)...)
		}
		for _, a := range l.Added {
			rep.SysV = append(rep.SysV, sysvOf(a.Run)...)
		}
	}
	dirs := world.Dirs{Root: d.Root}
	folders, err := dirs.Folders()
	if err != nil {
		return rep, err
	}
	for k := range folders.Leases {
		if !keys[k] && !planNames(dirs, k) {
			rep.Strays = append(rep.Strays, k)
		}
	}
	return rep, nil
}

// Members names the mark of each of pids that is a member, which scans the
// process table: off the loop.
func (d View) Members(rep *DoctorReport, pids []int) {
	for _, pid := range pids {
		switch m, _, ok := d.Platform.MemberOf(pid); m := m.(type) {
		case core.LeaseMark:
			if ok {
				rep.Members[pid] = fmt.Sprintf("lease %s step %s", m.ID, m.Step)
			}
		case core.CallMark:
			if ok {
				rep.Members[pid] = "call " + string(m.ID)
			}
		default:
		}
	}
}

func sysvOf(run core.StepRun) []core.SysVID {
	switch run := run.(type) {
	case core.ProcUp:
		return run.SysV
	case core.ProcDown:
		return run.SysV
	default:
		return nil
	}
}

// planNames reports whether k's plan.json names a lease of that key, as the
// reconcile pass reads it.
func planNames(dirs world.Dirs, k core.Key) bool {
	b, ok, err := dirs.ReadPlan(k)
	if err != nil || !ok {
		return false
	}
	l, err := journal.DecodeLease(b)
	return err == nil && l.Key == k
}
