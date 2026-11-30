// Command lease-t3 is lease's owner source for T3 Code (docs/design.md §5.3),
// its own binary outside the core.
//
//	lease-t3 [--db PATH]                    serve lease-owner/1 on stdin and stdout (the daemon runs this)
//	lease-t3 [--db PATH] phase OWNER…       print each owner's phase and why, one line each
//	lease-t3 [--db PATH] ancestors OWNER    print the owner's ancestors, parent first
//	lease-t3 hook stamp                     Claude Code PreToolUse hook: the stamper
//	lease-t3 hook kill-guard                Claude Code PreToolUse hook: the kill guard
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
	"time"

	"github.com/edoski/lease/owner"
	"github.com/edoski/lease/t3"
)

func main() {
	db := flag.String("db", t3.DefaultDB(), "T3's state database")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: lease-t3 [--db PATH] [phase OWNER… | ancestors OWNER | hook stamp | hook kill-guard | install --config PATH]")
	}
	flag.Parse()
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
		if len(args) != 2 {
			usage()
		}
		hook(args[1])
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		config := fs.String("config", "", "machine config to edit")
		fs.Parse(args[1:])
		if *config == "" {
			usage()
		}
		changed, err := t3.Install(*config)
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

// hook runs one Claude Code PreToolUse hook. A hook never blocks a call
// through its own failure: on any error it prints nothing and exits 0.
func hook(name string) {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return
	}
	var in t3.HookInput
	if json.Unmarshal(b, &in) != nil {
		return
	}
	thread := os.Getenv("T3CODE_THREAD_ID")
	var out t3.HookOutput
	switch name {
	case "stamp":
		out = t3.Stamp(in, thread)
	case "kill-guard":
		caller := os.Getenv("LEASE_OWNER")
		if thread != "" {
			caller = t3.Owner{Thread: thread, Agent: in.AgentID}.String()
		}
		out = t3.KillGuard(in, caller, run)
	default:
		usage()
	}
	os.Stdout.Write(out.JSON())
}

// run runs a read-only resolver with a two-second bound.
func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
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
