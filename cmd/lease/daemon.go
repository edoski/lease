package main

import (
	"os"
	"path/filepath"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/daemon"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/world"
)

// runDaemon is `lease daemon`: one activation, wired to this machine (the
// activation socket, this OS's platform, the journal under the root), run
// until it is idle. An error means it could not start or a record could
// not be written: exit non-zero, and the next activation replays the
// journal.
func runDaemon() error {
	root, err := config.Root()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(root), 0o700); err != nil {
		return err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	logf := daemon.Logf(os.Stderr)
	ln, err := listener()
	if err != nil {
		return err
	}
	ids := machine.NewIDs(root)
	p, err := newPlatform(root, cfg, ids.Of)
	if err != nil {
		return err
	}
	log, leases, calls, err := journal.Open(filepath.Join(string(root), "journal"))
	if err != nil {
		return err
	}
	if log.Dropped() > 0 {
		logf("journal: dropped a %d-byte torn tail", log.Dropped())
	}
	var j world.Journal = log
	var fault func(string)
	if f := newFaults(); f != nil {
		fault = f.at
	}
	d, err := daemon.New(daemon.Deps{
		Root: root, Config: cfg, Self: self, Platform: p, IDs: ids, Kinds: kinds(cfg, p, logf),
		Journal: j, Leases: leases, Calls: calls, Listener: ln, Floor: floor, Log: os.Stderr, Fault: fault,
	})
	if err != nil {
		return err
	}
	return d.Serve()
}
