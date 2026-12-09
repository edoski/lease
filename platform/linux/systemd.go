//go:build linux

package linux

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// manager talks to the user's systemd manager over its private socket, as
// systemctl --user does: peer to peer, no bus broker in the path.
//
// The manager re-executes itself on SIGRTMIN+25, which a systemd upgrade
// sends it, and a re-exec closes every connection on its private socket. A
// call that fails on its connection, not on the manager's answer, dials again
// and runs once more, so the daemon outlives the re-exec instead of failing
// every start and stop until it restarts (OVH, 9 Dec 2026: two leases stuck
// deleting for three hours). A dial that finds no manager yet fails that one
// call, and the next call dials again.
type manager struct {
	addr string

	mu     sync.Mutex
	conn   *dbus.Conn
	closed bool
}

func dialManager() (*manager, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	m := &manager{addr: "unix:path=" + dir + "/systemd/private"}
	conn, err := m.dial()
	if err != nil {
		return nil, err
	}
	m.conn = conn
	return m, nil
}

func (m *manager) dial() (*dbus.Conn, error) {
	conn, err := dbus.Dial(m.addr)
	if err != nil {
		return nil, fmt.Errorf("systemd user manager: %w", err)
	}
	if err := conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Getuid()))}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("systemd user manager auth: %w", err)
	}
	return conn, nil
}

// connection is the live connection, dialled again when the one held has
// closed. Callers that raced on one closed connection share the redial.
func (m *manager) connection() (*dbus.Conn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, dbus.ErrClosed
	}
	if m.conn.Connected() {
		return m.conn, nil
	}
	conn, err := m.dial()
	if err != nil {
		return nil, err
	}
	m.conn = conn
	return conn, nil
}

// call runs one method of systemd's Manager interface. The manager's own
// answer, an error included, is returned as it is. A call that failed on the
// connection instead (closed before it, or dropped during it, on either the
// write or the read side) closes that connection and runs once more on a new
// one. Every method lease calls is safe to repeat: a scope the first try made
// answers UnitExists and takes the pid in, a stop of a stopped unit is a
// no-op, and a reset or an attach repeats as itself.
func (m *manager) call(method string, args ...any) *dbus.Call {
	for try := 0; ; try++ {
		conn, err := m.connection()
		if err != nil {
			return &dbus.Call{Err: err}
		}
		c := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").Call("org.freedesktop.systemd1.Manager."+method, 0, args...)
		var answer dbus.Error
		if c.Err == nil || errors.As(c.Err, &answer) || try == 1 {
			return c
		}
		conn.Close()
	}
}

func (m *manager) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return m.conn.Close()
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
		err := m.call("StartTransientUnit", name, "fail", props, []auxUnit{}).Store(&job)
		if err == nil {
			return nil
		}
		var de dbus.Error
		if !errors.As(err, &de) || de.Name != "org.freedesktop.systemd1.UnitExists" {
			return fmt.Errorf("start %s: %w", name, err)
		}
		aerr := m.call("AttachProcessesToUnit", name, "/", []uint32{uint32(pid)}).Err
		if aerr == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("attach to %s: %w", name, aerr)
		}
		m.call("ResetFailedUnit", name)
		time.Sleep(2 * time.Millisecond)
	}
}

// stop stops a unit; one that is not loaded is already stopped.
func (m *manager) stop(name string) error {
	var job dbus.ObjectPath
	err := m.call("StopUnit", name, "replace").Store(&job)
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
