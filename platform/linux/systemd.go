//go:build linux

package linux

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// manager talks to the user's systemd manager over its private socket, as
// systemctl --user does: peer to peer, no bus broker in the path.
type manager struct {
	conn *dbus.Conn
	obj  dbus.BusObject
}

func dialManager() (*manager, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	conn, err := dbus.Dial("unix:path=" + dir + "/systemd/private")
	if err != nil {
		return nil, fmt.Errorf("systemd user manager: %w", err)
	}
	if err := conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Getuid()))}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("systemd user manager auth: %w", err)
	}
	return &manager{conn: conn, obj: conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")}, nil
}

type property struct {
	Name  string
	Value dbus.Variant
}

type auxUnit struct {
	Name  string
	Props []property
}

// startScope makes the transient scope name in slice around pid. A scope
// that already exists (a launcher's leftovers still run in it, or another
// process of the step) takes pid in instead, which systemd allows only for a
// delegated unit.
func (m *manager) startScope(name, slice string, pid int) error {
	props := []property{
		{"Description", dbus.MakeVariant("lease " + name)},
		{"Slice", dbus.MakeVariant(slice)},
		{"PIDs", dbus.MakeVariant([]uint32{uint32(pid)})},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		{"Delegate", dbus.MakeVariant(true)}, // AttachProcessesToUnit needs it
	}
	// A scope whose processes just died stays loaded until systemd sees it
	// empty and collects it; a restart of the step lands in that window.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var job dbus.ObjectPath
		err := m.obj.Call("org.freedesktop.systemd1.Manager.StartTransientUnit", 0, name, "fail", props, []auxUnit{}).Store(&job)
		if err == nil {
			return nil
		}
		var de dbus.Error
		if !errors.As(err, &de) || de.Name != "org.freedesktop.systemd1.UnitExists" {
			return fmt.Errorf("start %s: %w", name, err)
		}
		aerr := m.obj.Call("org.freedesktop.systemd1.Manager.AttachProcessesToUnit", 0, name, "/", []uint32{uint32(pid)}).Err
		if aerr == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("attach to %s: %w", name, aerr)
		}
		m.obj.Call("org.freedesktop.systemd1.Manager.ResetFailedUnit", 0, name)
		time.Sleep(2 * time.Millisecond)
	}
}

// stop stops a unit; one that is not loaded is already stopped.
func (m *manager) stop(name string) error {
	var job dbus.ObjectPath
	err := m.obj.Call("org.freedesktop.systemd1.Manager.StopUnit", 0, name, "replace").Store(&job)
	var de dbus.Error
	if errors.As(err, &de) && de.Name == "org.freedesktop.systemd1.NoSuchUnit" {
		return nil
	}
	return err
}

// escape makes a step name safe inside a unit name, like systemd-escape:
// every byte outside [A-Za-z0-9:_.] becomes \xNN. A dash would read as
// nesting in a slice and '@' as a template.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ':' || c == '_' || c == '.' && i > 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, `\x%02x`, c)
	}
	return b.String()
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
