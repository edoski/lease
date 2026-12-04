//go:build darwin

package main

import (
	"net"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/darwin"
)

// floor: launchd delays the relaunch of a job that exits sooner (P5).
const floor time.Duration = darwin.Floor

func newPlatform(root core.AbsPath, c *config.Config, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return darwin.New(darwin.Config{Root: root, DropEnv: c.Spawn.DropEnv, Skip: c.Skip(), IDOf: idOf})
}

func listener() (*net.UnixListener, error) { return darwin.Listener() }
