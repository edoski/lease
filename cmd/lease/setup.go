package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
)

// setup is `lease setup`, the installer:
//
//	lease setup [--label L] [--uninstall]   the activation (launchd or systemd), machine config, lease-t3
//	lease setup pg <major>                  PostgreSQL <major> with pgvector from the machine's packages
//	lease setup container                   the container engine (Apple container and its kernel on the Mac)
//
// LEASE_ROOT selects a test install's root; --label its activation's name.
func setup(args []string) int {
	label, uninstall := "", false
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--label" && i+1 < len(args):
			i++
			label = args[i]
		case a == "--uninstall":
			uninstall = true
		default:
			rest = append(rest, a)
		}
	}
	root, err := config.Root()
	if err != nil {
		refused(err.Error(), "")
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "pg":
			if len(rest) != 2 || !regexp.MustCompile(`^[0-9]{2}$`).MatchString(rest[1]) {
				refused("bad params", "lease setup pg <major>")
			}
			return setupPG(root, rest[1])
		case "container":
			return setupContainer()
		}
		refused("no setup "+rest[0], "lease setup, lease setup pg <major>, lease setup container")
	}
	self, err := os.Executable()
	if err != nil {
		refused(err.Error(), "")
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		refused(err.Error(), "")
	}
	if uninstall {
		if err := deactivate(root, label); err != nil {
			refused(err.Error(), "")
		}
		fmt.Println("UNINSTALLED=" + labelOr(label))
		return 0
	}
	if err := os.MkdirAll(string(root), 0o700); err != nil {
		refused(err.Error(), "")
	}
	if err := os.Chmod(string(root), 0o700); err != nil {
		refused(err.Error(), "")
	}
	if err := writeConfig(root, self); err != nil {
		refused(err.Error(), "")
	}
	where, err := activate(root, label, self)
	if err != nil {
		refused(err.Error(), "")
	}
	// launchd makes the socket a moment after the bootstrap returns; a
	// client right after setup must find it
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(config.Socket(root)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			refused("the activation made no socket at "+config.Socket(root)+" within 10s", "")
		}
	}
	fmt.Println("INSTALLED=" + where)
	fmt.Println("CONFIG=" + config.Path(root))
	fmt.Println("SOCKET=" + config.Socket(root))
	return 0
}

func labelOr(l string) string {
	if l == "" {
		return defaultLabel
	}
	return l
}

// writeConfig makes the machine config if it is missing and adds lease-t3
// when it sits beside this binary: its installer's two lines, and its path
// in [owner] sources. Its answers stay in shadow mode until [owner] acting
// lists "t3" (L9). Every edit goes through config.Edit.
func writeConfig(root core.AbsPath, self string) error {
	path := config.Path(root)
	if _, err := config.Edit(path, config.Add{Table: "owner", Key: "from", Value: "$LEASE_OWNER", Fresh: config.DefaultFrom}); err != nil {
		return err
	}
	t3bin := filepath.Join(filepath.Dir(self), "lease-t3")
	if _, err := os.Stat(t3bin); err != nil {
		return nil
	}
	if out, err := exec.Command(t3bin, "install", "--config", path).CombinedOutput(); err != nil {
		return fmt.Errorf("lease-t3 install: %v: %s", err, out)
	}
	_, err := config.Edit(path, config.Add{Table: "owner", Key: "sources", Value: t3bin, Fresh: []string{t3bin}})
	return err
}

// recordPGBin records major's bin folder in [pg.bin], replacing another.
func recordPGBin(root core.AbsPath, major, bin string) error {
	_, err := config.Edit(config.Path(root), config.Put{Table: "pg.bin", Key: major, Value: bin})
	return err
}

func runShown(name string, args ...string) error {
	fmt.Fprintf(os.Stderr, "lease setup: %s %s\n", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}
