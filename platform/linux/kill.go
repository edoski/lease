//go:build linux

package linux

import (
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Kill stops the step's members ("" the whole lease) as platform.Kill runs
// it, each signal by verified identity. Before each round of KILL it writes
// cgroup.kill on the scope or slice when everything in it is a member; a
// member outside it (a launcher's own systemd-run scope) gets KILL by its
// pidfd only. Kill of the whole lease, which only a delete does, then stops
// its slice: an empty slice stays active otherwise (P5).
func (p *Linux) Kill(k core.Key, step string, sig core.Signal, grace time.Duration) error {
	dir := p.sliceDir(k)
	if step != "" {
		dir += "/" + p.scopeName(k, step)
	}
	_, err := platform.Kill{
		What: fmt.Sprintf("%s/%s", k, step),
		Targets: func() ([]platform.Member, error) {
			return p.where(func(t platform.Tag) bool { return t.Call == "" && t.Key == k && (step == "" || t.Step == step) })
		},
		Same: p.Same, Send: p.signal,
		BeforeKill: func(ms []platform.Member) {
			procs := cgroupProcs(dir)
			if len(procs) > 0 && !slices.ContainsFunc(procs, func(pid int) bool {
				return !slices.ContainsFunc(ms, func(m platform.Member) bool { return m.H.Pid == pid })
			}) {
				os.WriteFile(dir+"/cgroup.kill", []byte("1"), 0)
			}
		},
	}.Run(sig, grace)
	if err != nil {
		return err
	}
	if step == "" && len(cgroupProcs(dir)) == 0 {
		return p.sd.stop(p.sliceName(k))
	}
	return nil
}

// KillCall stops what a call left (platform.CallTargets), as Kill a step's.
// A call's command runs in its caller's tree, under no cgroup of lease's,
// so every signal goes by pidfd.
func (p *Linux) KillCall(c core.CallID, groups []core.ProcHandle, sig core.Signal, grace time.Duration) ([]platform.Member, error) {
	return platform.Kill{
		What: "call " + string(c),
		Targets: func() ([]platform.Member, error) {
			procs, found, err := p.scan()
			return platform.CallTargets(procs, found, c, groups), err
		},
		Same: p.Same, Send: p.signal,
	}.Run(sig, grace)
}

// HandleOf is pid's handle, its pid and start time since boot; false if it
// is gone or a zombie. A call's id is its CLI's handle.
func HandleOf(pid int) (core.ProcHandle, bool) {
	st, ok := readStat(pid)
	if !ok || st.dead {
		return core.ProcHandle{}, false
	}
	return core.ProcHandle{Pid: pid, StartUs: st.startUs}, true
}

// signal sends s to h only if the pidfd it opens is still h.
func (p *Linux) signal(h core.ProcHandle, s syscall.Signal) {
	fd, err := unix.PidfdOpen(h.Pid, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	if !p.Same(h) {
		return
	}
	unix.PidfdSendSignal(fd, s, nil, 0)
}
