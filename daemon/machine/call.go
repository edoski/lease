package machine

import (
	"errors"
	"fmt"
	"os"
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
	if h, ok := readPgid(dir); ok {
		// started before a restart: the wrap, its recorded root, still runs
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
	writePgid(string(core.TmpDir(m.root, e.Key, e.Mark.Step)), h) // the wrap leads its own session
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
// and an error when something carrying the mark may survive. A stop that
// fails keeps the folders: their .pgid files name the groups the retry
// must kill again, which catch what no mark names.
func (m *Machine) stopCall(e core.StopCall) ([]string, error) {
	step := core.ExecStep(e.Call)
	dirs := []core.AbsPath{core.CallTmpDir(m.root, e.Call)}
	if e.Exec != "" {
		dirs = append(dirs, core.TmpDir(m.root, e.Key, step))
	}
	var g platform.Groups // the command's, and the exec wrap's
	for _, dir := range dirs {
		if h, ok := readPgid(string(dir)); ok {
			g.Leaders = append(g.Leaders, h)
		}
	}
	g.Seen, g.Retry = readSeen(string(dirs[0]))
	if e.CLI.Pid > 1 {
		g.Also = []core.ProcHandle{e.CLI} // its owner settled while it lives (I23)
	}
	found, kerr := m.p.KillCall(e.Call, g, "TERM", Grace)
	if kerr != nil && !g.Retry {
		writeSeen(string(dirs[0]), platform.Handles(found))
	}
	var stopped []string
	for _, x := range found {
		stopped = append(stopped, fmt.Sprintf("%s, pid %d", x.Name, x.H.Pid))
	}
	if e.Exec != "" {
		if err := m.p.Kill(e.Key, step, "TERM", Grace); err != nil {
			kerr = errors.Join(kerr, err)
		}
	}
	if kerr != nil {
		return stopped, kerr
	}
	if e.Exec != "" {
		os.RemoveAll(string(core.TmpDir(m.root, e.Key, step)))
		os.Remove(m.logPath(e.Key, step))
	}
	dir := string(core.CallTmpDir(m.root, e.Call))
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		os.RemoveAll(dir)
	}
	return stopped, nil
}

// stepMembers is the live members of one step of a lease.
func (m *Machine) stepMembers(k core.Key, step string) []core.ProcHandle {
	ms, err := m.p.Members(k)
	if err != nil {
		return nil
	}
	var out []core.ProcHandle
	for _, x := range ms {
		if x.Tag == (platform.StepTag{Key: k, Step: step}) {
			out = append(out, x.H)
		}
	}
	return out
}
