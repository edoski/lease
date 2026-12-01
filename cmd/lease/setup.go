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
		fail(wire1, err.Error(), nil)
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "pg":
			if len(rest) != 2 || !regexp.MustCompile(`^[0-9]{2}$`).MatchString(rest[1]) {
				fail(wire1, "refused: bad params; next: lease setup pg <major>", nil)
			}
			return setupPG(root, rest[1])
		case "container":
			return setupContainer()
		}
		fail(wire1, "refused: no setup "+rest[0]+"; next: lease setup, lease setup pg <major>, lease setup container", nil)
	}
	self, err := os.Executable()
	if err != nil {
		fail(wire1, err.Error(), nil)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		fail(wire1, err.Error(), nil)
	}
	if uninstall {
		if err := deactivate(root, label); err != nil {
			fail(wire1, "refused: "+err.Error(), nil)
		}
		fmt.Println("UNINSTALLED=" + labelOr(label))
		return 0
	}
	if err := os.MkdirAll(string(root), 0o700); err != nil {
		fail(wire1, err.Error(), nil)
	}
	if err := os.Chmod(string(root), 0o700); err != nil {
		fail(wire1, err.Error(), nil)
	}
	if err := writeConfig(root, self); err != nil {
		fail(wire1, "refused: "+err.Error(), nil)
	}
	where, err := activate(root, label, self)
	if err != nil {
		fail(wire1, "refused: "+err.Error(), nil)
	}
	// launchd makes the socket a moment after the bootstrap returns; a
	// client right after setup must find it
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(config.Socket(root)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			fail(wire1, "refused: the activation made no socket at "+config.Socket(root)+" within 10s", nil)
		}
	}
	fmt.Println("INSTALLED=" + where)
	fmt.Println("CONFIG=" + config.Path(root))
	fmt.Println("SOCKET=" + config.Socket(root))
	return 0
}

const wire1 = 2

func labelOr(l string) string {
	if l == "" {
		return defaultLabel
	}
	return l
}

// writeConfig makes the machine config if it is missing and adds lease-t3
// when it sits beside this binary: its installer's two lines, and its path
// in [owner] sources. Its answers stay in shadow mode until [owner] acting
// lists "t3" (L9).
func writeConfig(root core.AbsPath, self string) error {
	path := config.Path(root)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte("# lease machine config (docs/design.md §2.3, §5, §6)\n[owner]\nfrom = [\"$LEASE_OWNER\"]\n"), 0o600); err != nil {
			return err
		}
	}
	t3bin := filepath.Join(filepath.Dir(self), "lease-t3")
	if _, err := os.Stat(t3bin); err != nil {
		return nil
	}
	if out, err := exec.Command(t3bin, "install", "--config", path).CombinedOutput(); err != nil {
		return fmt.Errorf("lease-t3 install: %v: %s", err, out)
	}
	c, err := config.Load(root)
	if err != nil {
		return err
	}
	for _, s := range c.Owner.Sources {
		if s == t3bin {
			return nil
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := string(b)
	line := fmt.Sprintf("sources = [%q]", t3bin)
	if len(c.Owner.Sources) > 0 {
		return fmt.Errorf("%s: [owner] sources lists %v; add %q by hand", path, c.Owner.Sources, t3bin)
	}
	i := strings.Index(text, "[owner]\n")
	if i < 0 {
		text += "\n[owner]\n" + line + "\n"
	} else {
		i += len("[owner]\n")
		text = text[:i] + line + "\n" + text[i:]
	}
	return replaceConfig(root, text)
}

// replaceConfig writes text as the machine config only if it parses as one.
func replaceConfig(root core.AbsPath, text string) error {
	check := filepath.Join(string(root), ".config-check")
	os.MkdirAll(check, 0o700)
	defer os.RemoveAll(check)
	if err := os.WriteFile(config.Path(core.AbsPath(check)), []byte(text), 0o600); err != nil {
		return err
	}
	if _, err := config.Load(core.AbsPath(check)); err != nil {
		return fmt.Errorf("the edited config would not parse, so it is left as it was: %v", err)
	}
	path := config.Path(root)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// setConfigLine adds "<key> = <value>" under [table], once.
func setConfigLine(root core.AbsPath, table, key, value string) error {
	path := config.Path(root)
	b, _ := os.ReadFile(path)
	text := string(b)
	header := "[" + table + "]\n"
	entry := key + " = " + value + "\n"
	if strings.Contains(text, header) {
		i := strings.Index(text, header) + len(header)
		if strings.Contains(text[i:], "\n"+entry) || strings.HasPrefix(text[i:], entry) {
			return nil
		}
		text = text[:i] + entry + text[i:]
	} else {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += "\n" + header + entry
	}
	return replaceConfig(root, text)
}

func runShown(name string, args ...string) error {
	fmt.Fprintf(os.Stderr, "lease setup: %s %s\n", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}
