package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/world"
)

// runDaemon is `lease daemon`: one activation, wired to this machine (the
// activation socket, this OS's platform, the journal under the root), run
// until it is idle. An error means it could not start or a record could
// not be written: exit non-zero, and the next activation replays the
// journal. A start that fails answers the clients that woke it with why
// (daemon.Fail) before it exits.
func runDaemon() error {
	ln, err := listener()
	if err != nil {
		return err // no socket: no client to tell
	}
	return serveActivation(ln)
}

// serveActivation starts the daemon on ln and serves until it is idle, or answers
// the waiting clients with why it could not start, a panic included.
func serveActivation(ln *net.UnixListener) error {
	logf := daemon.Logf(os.Stderr)
	d, err := func() (d *daemon.Daemon, err error) {
		defer func() {
			if p := recover(); p != nil {
				logf("panic: %v\n%s", p, debug.Stack())
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		return startDaemon(ln)
	}()
	if err != nil {
		logf("cannot start: %v", err)
		daemon.Fail(ln, startRefusal(err))
		return err
	}
	return d.Serve()
}

func startDaemon(ln *net.UnixListener) (*daemon.Daemon, error) {
	root, err := config.Root()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(string(root), 0o700); err != nil {
		return nil, err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return nil, configErr{err, config.Path(root)}
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, leases, calls, err := journal.Open(filepath.Join(string(root), "journal"))
	if err != nil {
		return nil, err
	}
	failed := func(err error) error {
		log.Close()
		if t := log.Torn(); t.Bytes > 0 {
			return fmt.Errorf("%w (before that, the journal %s)", err, t) // daemon.New logs a cut only once it starts
		}
		return err
	}
	ids := machine.NewIDs(root)
	p, err := newPlatform(root, cfg, ids.Of)
	if err != nil {
		return nil, failed(err)
	}
	log.Logf = daemon.Logf(os.Stderr)
	var j world.Journal = log
	var fault func(string)
	if f := newFaults(); f != nil {
		fault = f.at
	}
	d, err := daemon.New(daemon.Deps{
		Root: root, Config: cfg, Self: self, Platform: p, IDs: ids, Kinds: kinds(root, cfg, p, daemon.Logf(os.Stderr)),
		Journal: j, Leases: leases, Calls: calls, Torn: log.Torn(), Listener: ln, Floor: floor, Log: os.Stderr, Fault: fault,
	})
	if err != nil {
		return nil, failed(err)
	}
	return d, nil
}

type configErr struct {
	error
	path string
}

// startRefusal is what a failed start tells its clients: the error, and
// the one step that fixes it.
func startRefusal(err error) *core.Refusal {
	next := "lease setup"
	var ce configErr
	switch {
	case errors.As(err, &ce):
		next = "edit " + ce.path
	case errors.Is(err, journal.ErrFormat):
		next = "install the lease release that wrote the journal, or move the journal aside to start with no leases"
	}
	return &core.Refusal{Class: core.ClassUnavailable, Cause: "the daemon cannot start: " + err.Error(), Next: next}
}
