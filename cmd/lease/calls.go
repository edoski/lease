package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/config"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// context is where the agent stands: its checkout's lease.toml as the
// working tree has it, HEAD, and its PATH (§5.2). It runs no git.
func context() *wire.Context {
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	ctx := &wire.Context{Cwd: cwd, PATH: os.Getenv("PATH"), Home: home, Login: map[string]string{}}
	for _, k := range wire.LoginVars {
		if v, ok := os.LookupEnv(k); ok {
			ctx.Login[k] = v
		}
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			ctx.Checkout = dir
			break
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	if ctx.Checkout == "" {
		return ctx
	}
	file := filepath.Join(ctx.Checkout, "lease.toml")
	if b, err := os.ReadFile(file); err == nil {
		ctx.File, ctx.Bytes = file, b
	}
	ctx.Head = gitHead(ctx.Checkout)
	return ctx
}

// gitHead reads HEAD's commit from the checkout's git folder, a worktree's
// included, without running git; "" when it cannot.
func gitHead(checkout string) string {
	gitdir := filepath.Join(checkout, ".git")
	if b, err := os.ReadFile(gitdir); err == nil {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			gitdir = rest
			if !filepath.IsAbs(gitdir) {
				gitdir = filepath.Join(checkout, gitdir)
			}
		}
	}
	head, err := os.ReadFile(filepath.Join(gitdir, "HEAD"))
	if err != nil {
		return ""
	}
	h := strings.TrimSpace(string(head))
	ref, isRef := strings.CutPrefix(h, "ref: ")
	if !isRef {
		return h
	}
	common := gitdir
	if b, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		common = strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitdir, common)
		}
	}
	for _, dir := range []string{gitdir, common} {
		if b, err := os.ReadFile(filepath.Join(dir, ref)); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	if b, err := os.ReadFile(filepath.Join(common, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if sha, name, ok := strings.Cut(line, " "); ok && name == ref {
				return sha
			}
		}
	}
	return ""
}

func printJSON(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

// platformCall is the call whose folder tmp is.
func platformCall(root core.AbsPath, tmp string) (core.CallID, bool) {
	t, _ := platform.MarkOfTmp(root, tmp)
	c, ok := t.(platform.CallTag)
	return c.Call, ok
}

// admitted is the call whose folder the caller's TMPDIR lies in, if any:
// the call tree it belongs to (§4.4).
func admitted(root core.AbsPath) string {
	t, _ := platform.MarkOfTmp(root, os.Getenv("TMPDIR"))
	if c, ok := t.(platform.CallTag); ok {
		return string(c.Call)
	}
	return ""
}

// ---------- lease run ----------

func run(args []string) int {
	var pre, cmd []string
	for i, a := range args {
		if a == "--" {
			pre, cmd = args[:i], args[i+1:]
			break
		}
	}
	if len(cmd) == 0 {
		refused("bad params: no command", "lease run <recipe> -- <cmd…>")
	}
	var targets, ports []string
	params := map[string]string{}
	var passed []string
	quiet, alone, urgent, urgentSet := false, false, "", false
	slot, slotSet := "", false
	max := 0.0
	mode, placedArg := "", ""
	for i := 0; i < len(pre); i++ {
		a := pre[i]
		if len(targets) == 0 { // after the target, a recipe's own flags pass through
			switch v, has := strings.CutPrefix(a, "--place="); {
			case has:
				mode = v
				continue
			case (a == "--place" || a == "--placed") && i+1 < len(pre):
				i++
				if a == "--place" {
					mode = pre[i]
				} else {
					placedArg = pre[i]
				}
				continue
			}
		}
		switch {
		case a == "--quiet":
			quiet = true
		case a == "--alone":
			alone = true
		case a == "--urgent" && i+1 < len(pre):
			i++
			urgent, urgentSet = pre[i], true
		case strings.HasPrefix(a, "--urgent="):
			urgent, urgentSet = strings.TrimPrefix(a, "--urgent="), true
		case a == "--slot" && i+1 < len(pre):
			i++
			slot, slotSet = pre[i], true
		case strings.HasPrefix(a, "--slot="):
			slot, slotSet = strings.TrimPrefix(a, "--slot="), true
		case a == "--ports" && i+1 < len(pre):
			i++
			ports = append(ports, strings.Split(pre[i], ",")...)
		case strings.HasPrefix(a, "--ports="):
			ports = append(ports, strings.Split(strings.TrimPrefix(a, "--ports="), ",")...)
		case a == "--max" || strings.HasPrefix(a, "--max="):
			v, has := strings.CutPrefix(a, "--max=")
			if !has && i+1 < len(pre) {
				i++
				v = pre[i]
			}
			var ok bool
			if max, ok = seconds(v); !ok {
				badMax("lease run <recipe> -- <cmd…>")
			}
		case strings.HasPrefix(a, "-") && len(targets) > 0:
			passed = append(passed, a)
		case strings.HasPrefix(a, "-"):
			refused("bad params: no flag "+a+" before the target", "")
		case strings.Contains(a, "=") && len(targets) > 0:
			k, v, _ := strings.Cut(a, "=")
			params[k] = v
		case len(targets) == 0:
			targets = strings.Split(a, ",")
		default:
			refused("bad params: unexpected word "+a, "")
		}
	}
	if rf := core.CheckAlone(alone, quiet); rf != nil {
		refuse(rf)
	}
	if urgentSet {
		if rf := core.CheckUrgent(urgent, quiet); rf != nil {
			refuse(rf)
		}
	}
	if slotSet {
		if rf := core.CheckSlot(slot, quiet, false); rf != nil {
			refuse(rf)
		}
	}
	c := newClient()
	var pr *placedRun // this run is a peer's, placed here (docs/placement.md)
	entry := ""
	switch {
	case placedArg != "":
		pr = placed(c, placedArg, cmd)
		defer pr.close()
		entry, cmd = pr.entry, pr.cmd
	case admitted(c.root) == "": // a run inside a call's tree is that call's work, where it runs
		stay := ""
		switch {
		case quiet:
			stay = "a timing run (--quiet) is measured on its own machine"
		case slotSet:
			stay = "it holds a slot on this machine (--slot)"
		case len(targets) > 0 || len(ports) > 0:
			stay = "it uses leases or ports on this machine"
		}
		code, ran, e := placeRun(c, mode, cmd, stay, max)
		if ran {
			return code
		}
		if !quiet {
			entry = e // what its history line is learned under
		}
	}
	owner := c.owner()
	start := time.Now()
	var load0 *core.LoadStamp
	open := &wire.Request{Op: wire.OpOpen, Owner: owner, Ports: ports, Quiet: quiet, Alone: alone, Urgent: urgent, Slot: slot, Work: workOf(cmd), Max: max, Admitted: admitted(c.root), Place: entry, From: pr.from()}
	reattach := func() error {
		open.Reattach = true // the open was answered: the call was let in
		rep := c.do(open, nil, nil)
		if rep.Refusal != nil {
			return rep.Refusal
		}
		return nil
	}
	heard := waitNote(c.root, max)
	rep := c.do(open, nil, nil)
	heard()
	if rep.Refusal != nil {
		return failed(rep)
	}
	load0 = rep.Load
	env := os.Environ()
	set := func(k, v string) {
		for i, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				env[i] = k + "=" + v
				return
			}
		}
		env = append(env, k+"="+v)
	}
	for i, name := range ports {
		if i < len(rep.Ports) {
			set(name, strconv.Itoa(int(rep.Ports[i])))
		}
	}
	set("TMPDIR", rep.Tmp)
	if t, ok := platformCall(c.root, rep.Tmp); ok && (pr != nil || owner == "") {
		// the leases of a placed or ownerless run, its targets' and its
		// command's, are its call's, deleted when it ends
		owner = core.CallOwner(t).String()
		set("LEASE_OWNER", owner)
	}
	ctx := context()
	for _, t := range targets {
		g := c.do(&wire.Request{Op: wire.OpGet, Owner: owner, Target: t, Params: params, Args: passed, Max: max, Ctx: ctx, InCall: true}, nil, reattach)
		if g.Refusal != nil {
			code := callFailed(g)
			c.do(&wire.Request{Op: wire.OpEnd}, nil, nil)
			return code
		}
		for _, kv := range g.Exports {
			set(kv[0], kv[1])
		}
		for _, w := range g.Warn {
			fmt.Fprintln(os.Stderr, "WARN="+w)
		}
	}
	if c.conn != nil {
		c.conn.Close() // the call lives with this process, not its connection (I12)
		c.conn = nil
	}
	raiseOOM(c.cfg.OOMScore())
	code := runChild(cmd, env, rep.Tmp, pr.watch())
	pr.keep()
	end := c.do(&wire.Request{Op: wire.OpEnd, Code: &code}, nil, nil)
	reportEnd(end)
	fmt.Fprintf(os.Stderr, "lease: exit=%d %s load=%s→%s\n", code, dur(time.Since(start)), loadAvg(load0), loadText(end.Load))
	return code
}

// loadAvg is a reply's load average alone, "9.8"; "" when it carries none.
func loadAvg(l *core.LoadStamp) string {
	if l == nil {
		return ""
	}
	return l.Avg()
}

// noteAfter is how long an open waits before its CLI says why: a caller
// whose own timeout ends it before its --max has heard what it waited on.
const noteAfter = 10 * time.Second

// waitNote prints once, after noteAfter, what the open still waits on, as
// lease why on this CLI's pid tells it, on a connection of its own; the
// returned func stops it, and returns once a note being printed is out.
func waitNote(root core.AbsPath, max float64) func() {
	var mu sync.Mutex
	done := false
	t := time.AfterFunc(noteAfter, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		why := whyOf(root, os.Getpid())
		if why == "" {
			return
		}
		bound := "30m0s, or to the end of the quiet run that keeps it back"
		if max > 0 {
			bound = (time.Duration(max) * time.Second).String()
		}
		ls := strings.Split(strings.TrimSpace(why), "\n")
		if len(ls) > 1 {
			ls = ls[1:] // the first names this call: the rest is what it waits on
		}
		for _, l := range ls {
			fmt.Fprintf(os.Stderr, "lease: waiting %s: %s\n", dur(noteAfter), strings.TrimSpace(l))
		}
		fmt.Fprintf(os.Stderr, "lease: it waits up to %s (--max); a caller that times out sooner: rerun with run_in_background\n", bound)
	})
	return func() {
		mu.Lock()
		done = true
		mu.Unlock()
		t.Stop()
	}
}

// whyOf is lease why's text for pid, "" when the daemon does not answer.
func whyOf(root core.AbsPath, pid int) string {
	conn, err := net.DialTimeout("unix", config.Socket(root), 2*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	w := wire.NewConn(conn.(*net.UnixConn))
	if err := w.Write(&wire.Request{ID: 1, Op: wire.OpWhy, What: strconv.Itoa(pid)}); err != nil {
		return ""
	}
	var rep wire.Reply
	if err := w.Read(&rep); err != nil || rep.Refusal != nil {
		return ""
	}
	return rep.Text
}

// workOf is the key a run's CPU use is recorded by (§4.4): the command's
// program, as PATH finds it, and its first argument.
func workOf(cmd []string) string {
	prog := cmd[0]
	if p, err := exec.LookPath(prog); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			prog = abs
		}
	}
	if len(cmd) > 1 {
		return prog + " " + cmd[1]
	}
	return prog
}

func dur(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// reportEnd prints what the call's end stopped, and a stop that failed.
func reportEnd(end wire.Reply) {
	for _, w := range end.Warn {
		fmt.Fprintln(os.Stderr, "WARN="+w)
	}
	stopped := end.Stopped
	if len(stopped) == 0 {
		return
	}
	s := ""
	if len(stopped) > 1 {
		s = "es"
	}
	fmt.Fprintf(os.Stderr, "lease: stopped %d leftover process%s (%s) that the call started; to keep one, use lease get or the client API's spawn\n", len(stopped), s, strings.Join(stopped, "; "))
}

// runChild runs the command as this CLI's child, in the caller's tree,
// passing on the signals a terminal or harness sends.
// watch, when set, is a placed run's (watchdog): the command then reads no
// stdin, since the CLI's stdin is its caller's heartbeat, and watch runs
// beside it until it ends.
func runChild(argv []string, env []string, tmp string, watch func(pgid int, done <-chan struct{})) int {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		printRefusal(core.Refuse(core.ClassRefused, "%s: %v", argv[0], err), nil)
		return 127
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if watch != nil {
		cmd.Stdin = nil
	}
	// its own group, which the daemon stops at the call's end: on macOS a
	// leftover whose env is hidden and whose parent exited carries no
	// readable mark, but keeps its group. Not on a terminal, where a
	// background group reading or setting it would stop (SIGTTIN); there the
	// mark alone names the call's processes.
	setpgid := !isTerminal(0)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: setpgid}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	adopt()
	if err := cmd.Start(); err != nil {
		printRefusal(core.Refuse(core.ClassRefused, "%v", err), nil)
		return 126
	}
	if setpgid {
		if h, ok := machine.HandleOf(cmd.Process.Pid); ok {
			writePgid(tmp, h.Pid, h.StartUs)
		}
	}
	if watch != nil && setpgid {
		done := make(chan struct{})
		defer close(done)
		go watch(cmd.Process.Pid, done)
	}
	go func() {
		for s := range sigs {
			if setpgid {
				syscall.Kill(-cmd.Process.Pid, s.(syscall.Signal))
			} else {
				cmd.Process.Signal(s)
			}
		}
	}()
	return waitChild(cmd)
}

// writePgid records the command's group and its leader's start time, which
// the daemon checks before it signals the group (I3).
func writePgid(dir string, pgid int, start int64) {
	if dir == "" {
		return
	}
	tmp := filepath.Join(dir, ".pgid.tmp")
	if os.WriteFile(tmp, []byte(strconv.Itoa(pgid)+" "+strconv.FormatInt(start, 10)), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, ".pgid"))
	}
}

func exitCode(ps *os.ProcessState, err error) int {
	if ps == nil {
		return 125
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// ---------- lease exec ----------

func execVerb(args []string) int {
	var target string
	var cmd []string
	for i, a := range args {
		if a == "--" {
			if i >= 1 {
				target = args[0]
			}
			cmd = args[i+1:]
			break
		}
	}
	if target == "" || len(cmd) == 0 {
		refused("bad params", "lease exec <lease> -- <cmd…>")
	}
	exe := cmd[0]
	if !filepath.IsAbs(exe) {
		p, err := exec.LookPath(exe)
		if err != nil {
			refused(exe+" is not on your PATH", "")
		}
		if exe, err = filepath.Abs(p); err != nil {
			refused(err.Error(), "")
		}
	}
	argv := append([]string{exe}, cmd[1:]...)
	c := newClient()
	open := &wire.Request{Op: wire.OpOpen, Owner: c.owner(), Exec: target, Argv: argv, Ctx: context(), Admitted: admitted(c.root)}
	stdio := []int{0, 1, 2}
	signal.Ignore(syscall.SIGPIPE)
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigs
		os.Exit(130) // the daemon sees this CLI exit and stops the command (I12)
	}()
	for {
		rep := c.do(open, stdio, nil)
		if rep.Refusal != nil {
			return callFailed(rep)
		}
		if rep.Exit != nil {
			end := c.do(&wire.Request{Op: wire.OpEnd}, nil, nil)
			reportEnd(end)
			return *rep.Exit
		}
		for {
			var r wire.Reply
			if err := c.conn.Read(&r); err != nil {
				c.conn.Close()
				c.conn = nil
				break // the daemon restarted: re-attach, by the same call (I13)
			}
			if r.ID == open.ID && r.Exit != nil {
				end := c.do(&wire.Request{Op: wire.OpEnd}, nil, nil)
				reportEnd(end)
				return *r.Exit
			}
		}
	}
}

// execWrap is `lease exec-wrap <status> -- <cmd…>`: the exec step's root in
// the lease's unit. It runs the command on the CLI's stdio and records its
// exit code where a restarted daemon finds it.
func execWrap(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		return 125
	}
	status, argv := args[0], args[2:]
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	if err := cmd.Start(); err != nil {
		printRefusal(&core.Refusal{Class: core.ClassToolchain, Cause: err.Error(), Next: "install it, or fix PATH"}, nil)
		writeStatus(status, 127)
		return 127
	}
	go func() {
		for s := range sigs {
			cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	code := exitCode(cmd.ProcessState, err)
	writeStatus(status, code)
	return code
}

func writeStatus(path string, code int) {
	tmp := path + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(code)+"\n"), 0o600) == nil {
		os.Rename(tmp, path)
	}
}

// isTerminal reports whether fd is a terminal.
func isTerminal(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	return err == nil
}
