package daemon

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/wire"
	"github.com/edoski/lease/world"
)

// DoctorReport is the daemon's part of lease doctor: what its state knows.
// The CLI scans the machine and asks which of the pids it found are members.
type DoctorReport struct {
	Pid    int            `json:"pid"`
	Leases int            `json:"leases"`
	IDs    []core.LeaseID `json:"ids"`    // every lease the state holds, deleting ones included
	Strays []core.Key     `json:"strays"` // lease folders with neither a lease nor a plan.json
	SysV   []core.SysVID  `json:"sysv"`   // every id a lease's runs recorded
	// Members names the mark of each asked pid that is a member.
	Members map[int]string `json:"members"`
}

// PGBins is [pg.bin], or the platform's packaged majors when it names none:
// the folders the daemon probes.
func PGBins(c *config.Config) map[string]string {
	if len(c.PG.Bin) > 0 {
		return c.PG.Bin
	}
	return defaultPGBins()
}

// doctor answers lease doctor. The state is read on the loop; the
// membership of the asked pids, which scans the process table, is not.
func (d *Daemon) doctor(c *wire.Conn, r *wire.Request) {
	st := d.exe.State()
	rep := DoctorReport{Pid: os.Getpid(), Leases: len(st.Leases), Members: map[int]string{}}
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
	dirs := world.Dirs{Root: d.root}
	folders, err := dirs.Folders()
	if err != nil {
		c.Write(wire.Reply{ID: r.ID, Code: wire.ExitUnavailable, Line: "unavailable: " + err.Error()})
		return
	}
	for k := range folders.Leases {
		if !keys[k] && !planNames(dirs, k) {
			rep.Strays = append(rep.Strays, k)
		}
	}
	pids := r.Pids
	go func() {
		for _, pid := range pids {
			switch m, _, ok := d.p.MemberOf(pid); m := m.(type) {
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
		b, _ := json.Marshal(rep)
		c.Write(wire.Reply{ID: r.ID, Code: wire.ExitOK, Body: b})
	}()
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
