//go:build darwin

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/darwin"
)

const defaultLabel = "dev.lease"

func agentOf(root core.AbsPath, label, self string) darwin.Agent {
	a := darwin.Agent{
		Label: labelOr(label), Program: []string{self, "daemon"}, Socket: config.Socket(root),
		Stderr: filepath.Join(string(root), "daemon.log"),
		Env:    map[string]string{"PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"},
	}
	if r := os.Getenv("LEASE_ROOT"); r != "" {
		a.Env["LEASE_ROOT"] = r
	}
	if f := os.Getenv("LEASE_FAULT_CTL"); f != "" {
		a.Env["LEASE_FAULT_CTL"] = f
	}
	return a
}

func agentsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents")
}

// activate installs the LaunchAgent with P5's settings (docs/macos.md).
func activate(root core.AbsPath, label, self string) (string, error) {
	return agentOf(root, label, self).Install(agentsDir())
}

func deactivate(root core.AbsPath, label string) error {
	return agentOf(root, label, "").Uninstall(agentsDir())
}

// setupPG installs PostgreSQL <major> with pgvector from Homebrew, and
// names its bin folder in [pg.bin] (§5.1).
func setupPG(root core.AbsPath, major string) int {
	if err := runShown("brew", "install", "postgresql@"+major, "pgvector"); err != nil {
		refuse(core.Refuse(core.ClassStartFailed, "brew install postgresql@%s pgvector: %v", major, err))
	}
	bin := "/opt/homebrew/opt/postgresql@" + major + "/bin"
	if _, err := os.Stat(filepath.Join(bin, "postgres")); err != nil {
		refuse(core.Refuse(core.ClassUnsatisfiable, "Homebrew has no postgresql@%s at %s", major, bin))
	}
	if err := setConfigLine(root, "pg.bin", fmt.Sprintf("%q", major), fmt.Sprintf("%q", bin)); err != nil {
		refused(err.Error(), "")
	}
	fmt.Printf("PG=%s BIN=%s\n", major, bin)
	return 0
}

// setupContainer installs Apple container and its kernel; the driver starts
// the system itself, without kernel install, when a lease needs it
// (docs/container.md).
func setupContainer() int {
	if _, err := lookExe("container"); err != nil {
		if err := runShown("brew", "install", "container"); err != nil {
			refuse(core.Refuse(core.ClassStartFailed, "brew install container: %v", err))
		}
	}
	_, wasUp := output("container", "system", "status")
	if err := runShown("container", "system", "start", "--enable-kernel-install"); err != nil {
		refuse(core.Refuse(core.ClassStartFailed, "container system start: %v", err))
	}
	if wasUp != nil { // setup started it: stop it again, unless a container runs
		if out, err := output("container", "ls", "--quiet"); err == nil && out == "" {
			runShown("container", "system", "stop")
		}
	}
	fmt.Println("CONTAINER=ready")
	return 0
}
