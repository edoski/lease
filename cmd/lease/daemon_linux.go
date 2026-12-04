//go:build linux

package main

import (
	"net"
	"os"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/linux"
)

// floor: systemd needs none, with StartLimitIntervalSec=0 (P5).
const floor = time.Duration(0)

func newPlatform(root core.AbsPath, c *config.Config, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return linux.New(linux.Config{Root: root, Prefix: os.Getenv("LEASE_UNIT_PREFIX"), DropEnv: c.Spawn.DropEnv, Skip: c.Skip(), IDOf: idOf, OOMScoreAdj: c.OOMScore()})
}

func listener() (*net.UnixListener, error) { return linux.Listener() }
