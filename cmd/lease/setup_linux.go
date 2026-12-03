//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/linux"
)

const defaultLabel = "lease"

func unitsDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "systemd", "user")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user")
}

func unitsOf(root core.AbsPath, label, self string) linux.Units {
	exec := []string{self, "daemon"}
	var env []string
	if r := os.Getenv("LEASE_ROOT"); r != "" {
		env = append(env, "LEASE_ROOT="+r)
	}
	if label != "" && label != defaultLabel {
		env = append(env, "LEASE_UNIT_PREFIX="+label)
	}
	if f := os.Getenv("LEASE_FAULT_CTL"); f != "" {
		env = append(env, "LEASE_FAULT_CTL="+f)
	}
	if len(env) > 0 {
		exec = append(append([]string{"/usr/bin/env"}, env...), exec...)
	}
	return linux.Units{Name: labelOr(label), Socket: config.Socket(root), Exec: exec}
}

// activate writes lease.socket and lease.service with P5's settings, and
// lease.slice with [linux] slice_weight, then enables the socket.
func activate(root core.AbsPath, label, self string) (string, error) {
	u := unitsOf(root, label, self)
	dir := unitsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	write := func(name, body string) error { return os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	if err := write(u.Name+".socket", u.SocketUnit()); err != nil {
		return "", err
	}
	if err := write(u.Name+".service", u.ServiceUnit()); err != nil {
		return "", err
	}
	if c, err := config.Load(root); err == nil && c.Linux.SliceWeight > 0 {
		prefix := labelOr(label)
		if err := write(prefix+".slice", fmt.Sprintf("[Slice]\nCPUWeight=%d\n", c.Linux.SliceWeight)); err != nil {
			return "", err
		}
	}
	if err := runShown("systemctl", "--user", "daemon-reload"); err != nil {
		return "", err
	}
	if err := runShown("systemctl", "--user", "enable", "--now", u.Name+".socket"); err != nil {
		return "", err
	}
	if _, err := os.Stat("/var/lib/systemd/linger/" + os.Getenv("USER")); err != nil {
		fmt.Fprintln(os.Stderr, "lease setup: lingering is off; run: loginctl enable-linger $USER")
	}
	return filepath.Join(dir, u.Name+".socket"), nil
}

func deactivate(root core.AbsPath, label string) error {
	u := unitsOf(root, label, "")
	runShown("systemctl", "--user", "disable", "--now", u.Name+".socket")
	runShown("systemctl", "--user", "stop", u.Name+".service")
	for _, n := range []string{u.Name + ".socket", u.Name + ".service"} {
		os.Remove(filepath.Join(unitsDir(), n))
	}
	return runShown("systemctl", "--user", "daemon-reload")
}

// setupPG installs PostgreSQL <major> with pgvector from PGDG's apt
// repository, and names its bin folder in [pg.bin] (§5.1).
func setupPG(root core.AbsPath, major string) int {
	if _, err := os.Stat("/etc/apt/sources.list.d/pgdg.sources"); err != nil {
		if _, err := os.Stat("/etc/apt/sources.list.d/pgdg.list"); err != nil {
			if err := runShown("sudo", "/usr/share/postgresql-common/pgdg/apt.postgresql.org.sh", "-y"); err != nil {
				refuse(&core.Refusal{Class: core.ClassStartFailed, Cause: "adding PGDG's apt repository: " + err.Error(), Next: "sudo apt-get install -y postgresql-common"})
			}
		}
	}
	if err := runShown("sudo", "apt-get", "install", "-y", "postgresql-"+major, "postgresql-"+major+"-pgvector"); err != nil {
		refuse(core.Refuse(core.ClassStartFailed, "apt-get install postgresql-%s: %v", major, err))
	}
	bin := "/usr/lib/postgresql/" + major + "/bin"
	if _, err := os.Stat(filepath.Join(bin, "postgres")); err != nil {
		refuse(core.Refuse(core.ClassUnsatisfiable, "PGDG has no PostgreSQL %s at %s", major, bin))
	}
	if err := setConfigLine(root, "pg.bin", fmt.Sprintf("%q", major), fmt.Sprintf("%q", bin)); err != nil {
		refused(err.Error(), "")
	}
	fmt.Printf("PG=%s BIN=%s\n", major, bin)
	return 0
}

// setupContainer checks the machine's dockerd, which is a system service
// outside lease (§5.1).
func setupContainer() int {
	if _, err := lookExe("docker"); err != nil {
		refuse(&core.Refusal{Class: core.ClassUnsatisfiable, Cause: "no docker on PATH", Next: "install Docker Engine and add yourself to the docker group"})
	}
	if _, err := output("docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		refuse(&core.Refusal{Class: core.ClassUnsatisfiable, Cause: "docker answers no daemon: " + err.Error(), Next: "sudo systemctl start docker, and the docker group"})
	}
	fmt.Println("CONTAINER=ready")
	return 0
}
