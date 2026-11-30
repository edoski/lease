//go:build darwin

package darwin

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Agent is the LaunchAgent that socket-activates the daemon: launchd holds
// the socket and starts the program when a client connects. P5's settings:
// ThrottleInterval 1, AbandonProcessGroup so a daemon's exit or SIGKILL
// leaves the leases' sessions alone, and no KeepAlive, so an idle exit
// stays down until the next client.
type Agent struct {
	Label   string   // e.g. dev.lease.daemon
	Program []string // absolute path, then arguments
	Socket  string   // the socket path launchd creates, mode 0600
	Stderr  string   // where launchd writes the daemon's stderr; "" for none
	Env     map[string]string
}

// Plist is the agent's property list.
func (a Agent) Plist() []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	key := func(k string) { fmt.Fprintf(&b, "\t<key>%s</key>\n", esc(k)) }
	str := func(indent, s string) { fmt.Fprintf(&b, "%s<string>%s</string>\n", indent, esc(s)) }
	key("Label")
	str("\t", a.Label)
	key("ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, s := range a.Program {
		str("\t\t", s)
	}
	b.WriteString("\t</array>\n")
	key("Sockets")
	b.WriteString("\t<dict>\n\t\t<key>" + SocketName + "</key>\n\t\t<dict>\n")
	b.WriteString("\t\t\t<key>SockPathName</key>\n")
	str("\t\t\t", a.Socket)
	b.WriteString("\t\t\t<key>SockPathMode</key>\n\t\t\t<integer>384</integer>\n") // 0600
	b.WriteString("\t\t</dict>\n\t</dict>\n")
	key("ThrottleInterval")
	b.WriteString("\t<integer>1</integer>\n")
	key("AbandonProcessGroup")
	b.WriteString("\t<true/>\n")
	key("ProcessType")
	str("\t", "Interactive")
	if a.Stderr != "" {
		key("StandardErrorPath")
		str("\t", a.Stderr)
	}
	if len(a.Env) > 0 {
		key("EnvironmentVariables")
		b.WriteString("\t<dict>\n")
		ks := make([]string, 0, len(a.Env))
		for k := range a.Env {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		for _, k := range ks {
			fmt.Fprintf(&b, "\t\t<key>%s</key>\n", esc(k))
			str("\t\t", a.Env[k])
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func esc(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// Install writes the plist into dir as <label>.plist and bootstraps it in
// the user's GUI domain, replacing a loaded agent of the same label.
// `lease setup` passes ~/Library/LaunchAgents, so it loads at login too.
func (a Agent) Install(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, a.Label+".plist")
	if err := os.WriteFile(path, a.Plist(), 0o644); err != nil {
		return "", err
	}
	a.bootout()
	if out, err := exec.Command("launchctl", "bootstrap", domain(), path).CombinedOutput(); err != nil {
		return "", fmt.Errorf("launchctl bootstrap %s: %v: %s", path, err, out)
	}
	return path, nil
}

// Uninstall unloads the agent and removes its plist and socket.
func (a Agent) Uninstall(dir string) error {
	a.bootout()
	err := os.Remove(filepath.Join(dir, a.Label+".plist"))
	if os.IsNotExist(err) {
		err = nil
	}
	os.Remove(a.Socket)
	return err
}

// bootout unloads the agent and waits, at most 5 s, until launchd has let
// go of it: a bootstrap straight after a bootout can fail with "Operation
// already in progress".
func (a Agent) bootout() {
	if exec.Command("launchctl", "bootout", domain()+"/"+a.Label).Run() != nil {
		return
	}
	for deadline := time.Now().Add(5 * time.Second); a.Loaded() && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
}

// Loaded reports whether launchd knows the agent's label.
func (a Agent) Loaded() bool {
	return exec.Command("launchctl", "print", domain()+"/"+a.Label).Run() == nil
}
