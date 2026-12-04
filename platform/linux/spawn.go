//go:build linux

package linux

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

type exitBox struct {
	start int64
	done  chan struct{}
	info  core.ExitInfo
}

type shimMsg struct {
	Exe  string
	Argv []string
}

// Spawn starts `<shim> shim` blocked on a pipe, raises its oom_score_adj,
// puts it in the step's scope through the user manager, then lets it
// execve: the program is in its scope, at its score, before its first
// instruction (E2).
func (p *Linux) Spawn(k core.Key, step string, s platform.SpawnSpec) (core.ProcHandle, error) {
	if err := platform.CheckStep(k, step); err != nil {
		return core.ProcHandle{}, err
	}
	if err := os.MkdirAll(string(core.TmpDir(p.cfg.Root, k, step)), 0o700); err != nil {
		return core.ProcHandle{}, err // TMPDIR must exist before the step's first instruction
	}
	goR, goW, err := os.Pipe()
	if err != nil {
		return core.ProcHandle{}, err
	}
	defer goR.Close()
	defer goW.Close()
	stR, stW, err := os.Pipe()
	if err != nil {
		return core.ProcHandle{}, err
	}
	defer stR.Close()
	defer stW.Close()
	files := []*os.File{s.Stdio[0], s.Stdio[1], s.Stdio[2], goR, stW}
	for i := range 3 {
		if files[i] == nil {
			null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
			if err != nil {
				return core.ProcHandle{}, err
			}
			defer null.Close()
			files[i] = null
		}
	}
	proc, err := os.StartProcess(p.shim, []string{"lease", "shim"}, &os.ProcAttr{
		Dir: string(s.Dir), Env: platform.StepEnv(s.Env, p.cfg.Root, k, step, p.cfg.DropEnv), Files: files,
		Sys: &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return core.ProcHandle{}, fmt.Errorf("spawn %s: %w", s.Exe, err)
	}
	goR.Close()
	stW.Close()
	fail := func(err error) (core.ProcHandle, error) {
		proc.Kill()
		proc.Wait()
		return core.ProcHandle{}, err
	}
	st, ok := readStat(proc.Pid)
	if !ok {
		return fail(fmt.Errorf("spawn %s: shim gone", s.Exe))
	}
	if a := p.cfg.OOMScoreAdj; a != 0 {
		// the shim waits on its pipe, so the program and all it forks
		// inherit the score from their first instruction
		if err := RaiseOOMScore(proc.Pid, a); err != nil {
			return fail(fmt.Errorf("spawn %s: oom_score_adj: %w", s.Exe, err))
		}
	}
	scope := p.scopeName(k, step)
	if err := p.sd.startScope(scope, p.sliceName(k), proc.Pid); err != nil {
		return fail(err)
	}
	if err := p.awaitScope(proc.Pid, scope); err != nil {
		return fail(err)
	}
	h := core.ProcHandle{Pid: proc.Pid, StartUs: st.startUs, Unit: scope}
	box := &exitBox{start: st.startUs, done: make(chan struct{})}
	p.mu.Lock()
	p.stamps[h.Pid] = platform.Member{H: h, Tag: platform.StepTag{Key: k, Step: step}}
	p.exits[h.Pid] = box
	p.mu.Unlock()
	go p.reap(proc, box, k, scope)
	if err := json.NewEncoder(goW).Encode(shimMsg{Exe: string(s.Exe), Argv: s.Argv}); err != nil {
		return core.ProcHandle{}, err
	}
	goW.Close()
	msg, _ := io.ReadAll(stR) // EOF without a byte: the exec happened
	if len(msg) > 0 {
		<-box.done
		return core.ProcHandle{}, fmt.Errorf("exec %s: %s", s.Exe, msg)
	}
	return h, nil
}

// awaitScope waits until the manager has moved pid into scope.
func (p *Linux) awaitScope(pid int, scope string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.HasSuffix(readCgroup(pid), "/"+scope) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d not in %s after 5s", pid, scope)
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// reap waits for a spawned process, so it never lingers as a zombie, and
// keeps its exit for Watch, which may come after the exit.
func (p *Linux) reap(proc *os.Process, box *exitBox, k core.Key, scope string) {
	scopeDir, sliceDir := p.sliceDir(k)+"/"+scope, p.sliceDir(k)
	scopeOOM, sliceOOM := oomKills(scopeDir), oomKills(sliceDir)
	box.info = platform.ExitOf(proc.Wait())
	if box.info.Signal == core.SigKILL {
		if _, err := os.Stat(scopeDir); err == nil {
			box.info.OOM = oomKills(scopeDir) > scopeOOM
		} else { // the scope is gone: only the slice still counts
			box.info.OOM = oomKills(sliceDir) > sliceOOM
		}
	}
	p.mu.Lock()
	delete(p.stamps, proc.Pid)
	p.mu.Unlock()
	close(box.done)
}

// oomKills is a cgroup's oom_kill count: processes in it killed by any OOM
// killer, the machine's included. A cgroup that is gone counts 0.
func oomKills(dir string) int {
	b, err := os.ReadFile(dir + "/memory.events")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

// Shim is `lease shim`: wait until the daemon has placed this process in its
// scope, then become the step's program. It never returns.
func Shim() {
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	status := os.NewFile(4, "status")
	var m shimMsg
	if err := json.NewDecoder(os.NewFile(3, "go")).Decode(&m); err != nil {
		os.Exit(127) // the daemon gave up on this spawn
	}
	err := syscall.Exec(m.Exe, m.Argv, os.Environ())
	status.WriteString(err.Error())
	os.Exit(127)
}
