package machine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Exec is an exec's command as its CLI asked it, with the CLI's stdio,
// which the start owns from here on.
type Exec struct {
	Argv    []string
	Cwd     string
	Exports []core.EnvVar
	Fds     []int
}

// StartExec runs StartExec: x is the command, zero when its CLI is gone.
func (m *Machine) StartExec(e core.StartExec, x Exec) core.Input {
	m.startExec(e, x)
	return core.ExecStarted{Call: e.Call}
}

// StopCall runs StopCall, and returns what it stopped, for the CLI's line.
func (m *Machine) StopCall(e core.StopCall) (core.Input, []string) {
	stopped, err := m.stopCall(e)
	return core.CallStopped{Call: e.Call, Err: m.stopFailed("stop call "+string(e.Call), err)}, stopped
}

// startExec runs an exec's command as step exec-<call>, through lease's own
// exec-wrap, which records the command's exit code where a restarted
// daemon finds it. Idempotent by its mark: a recorded exit or a live member
// is the command already started.
func (m *Machine) startExec(e core.StartExec, x Exec) {
	var files []*os.File // this start owns the CLI's stdio; the child keeps its own copies
	for _, fd := range x.Fds {
		files = append(files, os.NewFile(uintptr(fd), "stdio"))
	}
	defer func() { // held here, the CLI's pipes would never see their end
		for _, f := range files {
			f.Close()
		}
	}()
	status := filepath.Join(string(core.TmpDir(m.root, e.Key, e.Mark.Step)), "exit")
	if code, ok := readExit(status); ok {
		m.ev.ExecDone(e.Call, code)
		return
	}
	dir := string(core.TmpDir(m.root, e.Key, e.Mark.Step))
	if g := readPgid(dir); g.id > 0 {
		// started before a restart: the wrap, its recorded root, still runs
		h := core.ProcHandle{Pid: g.id, StartUs: g.start}
		if !m.p.Same(h) {
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed // the wrap died without recording its command's end
			}
			m.ev.ExecDone(e.Call, code)
			return
		}
		exit := m.p.Watch(h)
		m.ev.ExecRoots(e.Call, []core.ProcHandle{h})
		go func() {
			<-exit
			code, ok := readExit(status)
			if !ok {
				code = wireRunFailed
			}
			m.ev.ExecExited(e.Call, h, code)
		}()
		return
	}
	if ms := m.stepMembers(e.Key, e.Mark.Step); len(ms) > 0 {
		// a crash fell between the wrap's spawn and its record: the command
		// runs, so it is never started twice; its members end the exec
		for _, h := range ms {
			go func() {
				<-m.p.Watch(h)
				code, ok := readExit(status)
				if !ok {
					code = wireRunFailed
				}
				m.ev.ExecExited(e.Call, h, code)
			}()
		}
		m.ev.ExecRoots(e.Call, ms)
		return
	}
	if len(files) < 3 || len(x.Argv) == 0 {
		m.ev.ExecDone(e.Call, wireRunFailed)
		return
	}
	stdio := [3]*os.File{files[0], files[1], files[2]}
	argv := append([]string{m.self, "exec-wrap", status, "--"}, x.Argv...)
	cwd := x.Cwd
	if cwd == "" {
		cwd = m.leaseDir(e.Key)
	}
	vars := append(slices.Clone(e.Env), x.Exports...)
	h, err := m.p.Spawn(e.Key, e.Mark.Step, platform.SpawnSpec{Exe: core.AbsPath(m.self), Argv: argv, Env: env(vars), Dir: core.AbsPath(cwd), Stdio: stdio})
	if err != nil {
		m.logf("exec %s: %v", e.Call, err)
		m.ev.ExecDone(e.Call, wireRunFailed)
		return
	}
	writePgid(string(core.TmpDir(m.root, e.Key, e.Mark.Step)), group{id: h.Pid, start: h.StartUs}) // the wrap leads its own session
	exit := m.p.Watch(h)
	m.ev.ExecRoots(e.Call, []core.ProcHandle{h})
	go func() {
		x := <-exit
		code, ok := readExit(status)
		if !ok {
			code = x.Code // a wrap that could not start its command exits 127
			if x.Signal != "" || x.Code < 0 {
				code = wireRunFailed // it died without recording its command's end
			}
		}
		m.ev.ExecExited(e.Call, h, code)
	}()
}

const wireRunFailed = 125

func readExit(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return n, err == nil
}

// stopCall stops everything carrying the call's mark and its exec step, and
// removes the call's folder. It returns what it stopped, for the CLI's line,
// and an error when something carrying the mark may survive.
func (m *Machine) stopCall(e core.StopCall) ([]string, error) {
	var stopped []string
	seen := map[int]bool{}
	describe := func(pids []int) {
		for _, pid := range pids {
			if !seen[pid] {
				seen[pid] = true
				stopped = append(stopped, fmt.Sprintf("%s, pid %d", ProcName(pid), pid))
			}
		}
	}
	callDir := string(core.CallTmpDir(m.root, e.Call))
	describe(groupMembers(readPgid(callDir)))
	found, kerr := m.p.KillCall(e.Call, "TERM", Grace)
	for _, h := range found {
		describe([]int{h.Pid})
	}
	killGroup(readPgid(callDir), Grace)
	if e.Exec != "" {
		step := "exec-" + string(e.Call)
		left := m.stepMembers(e.Key, step)
		if len(left) > 0 {
			if err := m.p.Kill(e.Key, step, "TERM", Grace); err != nil {
				kerr = errors.Join(kerr, err)
			}
		}
		killGroup(readPgid(string(core.TmpDir(m.root, e.Key, step))), Grace)
		os.RemoveAll(string(core.TmpDir(m.root, e.Key, step)))
		os.Remove(m.logPath(e.Key, step))
	}
	dir := string(core.CallTmpDir(m.root, e.Call))
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		os.RemoveAll(dir)
	}
	return stopped, kerr
}

// stepMembers is the live members of one step of a lease.
func (m *Machine) stepMembers(k core.Key, step string) []core.ProcHandle {
	ms, err := m.p.Members(k)
	if err != nil {
		return nil
	}
	var out []core.ProcHandle
	for _, h := range ms {
		if mark, _, ok := m.p.MemberOf(h.Pid); ok {
			if lm, ok := mark.(core.LeaseMark); ok && lm.Step == step {
				out = append(out, h)
			}
		}
	}
	return out
}

// ProcName is a process's command name, for messages.
func ProcName(pid int) string {
	b, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "?"
	}
	return filepath.Base(strings.TrimSpace(string(b)))
}
