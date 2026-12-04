// Command lease-t3 is lease's owner source for T3 Code (docs/design.md §5.3),
// its own binary outside the core.
//
//	lease-t3 [--db PATH]                    serve lease-owner/1 on stdin and stdout (the daemon runs this)
//	lease-t3 [--db PATH] phase OWNER…       print each owner's phase and why, one line each
//	lease-t3 [--db PATH] ancestors OWNER    print the owner's ancestors, parent first
//	lease-t3 hook stamp                     Claude Code PreToolUse hook: the stamper
//	lease-t3 hook kill-guard                Claude Code PreToolUse hook: the kill guard
//	lease-t3 hook heavy-guard               Claude Code PreToolUse hook: heavy work only under lease run
//	lease-t3 install --config PATH          add the two machine-config lines
//
// The database defaults to $T3CODE_HOME/userdata/statev2.sqlite (~/.t3).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/owner"
	"github.com/edoski/lease/t3"
	"github.com/edoski/lease/t3/hooks"
	"github.com/edoski/lease/t3/install"
)

func main() {
	db := flag.String("db", t3.DefaultDB(), "T3's state database")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: lease-t3 [--db PATH] [phase OWNER… | ancestors OWNER | hook stamp | hook kill-guard | hook heavy-guard | install --config PATH]")
	}
	if hookCall(os.Args[1:]) {
		// Claude Code runs every hook on every Bash call, so a hook line with
		// a typo or a stray flag must still exit 0 (see hook).
		flag.CommandLine.Init("lease-t3", flag.ContinueOnError)
		flag.CommandLine.SetOutput(io.Discard)
		if flag.CommandLine.Parse(os.Args[1:]) != nil || len(flag.Args()) == 0 || flag.Arg(0) != "hook" {
			fmt.Fprintln(os.Stderr, unknownHook)
			return
		}
	} else {
		flag.Parse()
	}
	args := flag.Args()
	if len(args) == 0 {
		serve(*db)
		return
	}
	switch args[0] {
	case "phase":
		r := open(*db)
		for _, res := range r.Phases(context.Background(), args[1:]) {
			fmt.Printf("%s\t%s\t%s\n", res.Owner, res.Phase, res.Why)
		}
	case "ancestors":
		if len(args) != 2 {
			usage()
		}
		anc, err := open(*db).Ancestors(context.Background(), args[1])
		check(err)
		for _, a := range anc {
			fmt.Println(a)
		}
	case "hook":
		hook(args[1:])
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		config := fs.String("config", "", "machine config to edit")
		fs.Parse(args[1:])
		if *config == "" {
			usage()
		}
		changed, err := install.Install(*config)
		check(err)
		if changed {
			fmt.Println("lease-t3: added the owner entry and drop_env to", *config)
		} else {
			fmt.Println("lease-t3:", *config, "already has both lines")
		}
	default:
		usage()
	}
}

func serve(db string) {
	src := t3.NewSource(db)
	conn := owner.NewConn(os.Stdout)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := src.Watch(ctx, conn); err != nil {
			fmt.Fprintln(os.Stderr, "lease-t3: no changed hints:", err)
		}
	}()
	check(conn.Serve(os.Stdin, src))
}

const unknownHook = "lease-t3: unknown hook; use hook stamp, hook kill-guard or hook heavy-guard"

// hook runs one Claude Code PreToolUse hook. A hook never blocks a call
// through its own failure: on any error, a misconfigured name included, it
// prints nothing on stdout and exits 0 (exit 2 would block every Bash call).
func hook(args []string) {
	if len(args) != 1 || (args[0] != "stamp" && args[0] != "kill-guard" && args[0] != "heavy-guard") {
		fmt.Fprintln(os.Stderr, unknownHook)
		return
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "lease-t3: hook %s failed, the call goes ahead: %v\n", args[0], r)
		}
	}()
	name := args[0]
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return
	}
	var in hooks.HookInput
	if json.Unmarshal(b, &in) != nil {
		return
	}
	thread := os.Getenv("T3CODE_THREAD_ID")
	var out hooks.HookOutput
	switch name {
	case "stamp":
		out = hooks.Stamp(in, thread)
	case "kill-guard":
		caller := os.Getenv("LEASE_OWNER")
		if thread != "" {
			caller = t3.Owner{Thread: thread, Agent: in.AgentID}.String()
		}
		out = hooks.KillGuard(in, caller, run)
	case "heavy-guard":
		h, err := heavyConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, "lease-t3: heavy-guard is off, the call goes ahead:", err)
			return
		}
		out = hooks.HeavyGuard(in, h)
	}
	os.Stdout.Write(out.JSON())
}

// heavyConfig is the user's heavy commands, in heavy.toml under lease's
// root.
func heavyConfig() (hooks.Heavy, error) {
	root, err := config.Root()
	if err != nil {
		return hooks.Heavy{}, err
	}
	return hooks.LoadHeavy(hooks.HeavyFile(root))
}

// hookCall reports whether a command line means to run a hook: any word that
// starts with "hook" makes it one, so a mistyped hook line never exits 2.
func hookCall(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(strings.TrimLeft(a, "-"), "hook") {
			return true
		}
	}
	return false
}

// run runs a read-only resolver with a two-second bound, in its own process
// group, so the bound also ends every stage of a pipeline it started.
func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 500 * time.Millisecond
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func open(db string) *t3.Reader {
	r, err := t3.Open(db)
	check(err)
	return r
}

func check(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", filepath.Base(os.Args[0]), err)
		os.Exit(1)
	}
}

func usage() {
	flag.Usage()
	os.Exit(2)
}
