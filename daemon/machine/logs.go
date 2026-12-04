package machine

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/edoski/lease/core"
)

// LeaseDir is a lease's folder under root.
func LeaseDir(root core.AbsPath, k core.Key) string { return filepath.Join(string(root), string(k)) }

// LogDir is the folder of a lease's step logs.
func LogDir(root core.AbsPath, k core.Key) string { return filepath.Join(LeaseDir(root, k), ".logs") }

func (m *Machine) leaseDir(k core.Key) string { return LeaseDir(m.root, k) }

func (m *Machine) logPath(k core.Key, step string) string {
	return filepath.Join(LogDir(m.root, k), step+".log")
}

func (m *Machine) openLog(k core.Key, step string) (*os.File, error) {
	path := m.logPath(k, step)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// Tail is a step log's last eight lines.
func Tail(root core.AbsPath, k core.Key, step string) []string {
	return LastLines(filepath.Join(LogDir(root, k), step+".log"), 8, "")
}

func (m *Machine) tail(k core.Key, step string) []string { return Tail(m.root, k, step) }

// LastLines is a log's last n lines, only those containing grep if it is
// not "".
func LastLines(path string, n int, grep string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if len(b) > 1<<20 {
		b = b[len(b)-1<<20:]
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if grep == "" || strings.Contains(l, grep) {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
