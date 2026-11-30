package world

import (
	"os"
	"path/filepath"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// Dirs is lease's root on disk: <root>/<key>/plan.json for each lease, and
// <root>/c/<call>/ for each call. A plan is written without fsync: a
// machine crash that loses it also loses the processes it would describe,
// and a folder left without one is a stray for lease doctor, never removed.
type Dirs struct{ Root core.AbsPath }

func (d Dirs) WritePlan(l *core.Lease) error {
	dir := filepath.Join(string(d.Root), string(l.Key))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "plan.json.tmp")
	if err := os.WriteFile(tmp, journal.EncodeLease(l), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "plan.json"))
}

func (d Dirs) ReadPlan(k core.Key) ([]byte, bool, error) {
	b, err := os.ReadFile(filepath.Join(string(d.Root), string(k), "plan.json"))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// Folders lists every lease folder and call folder under the root: the
// part of Leftovers that is on disk. The platform adds the marks of live
// processes, and the drivers their labelled objects.
func (d Dirs) Folders() (Leftovers, error) {
	out := Leftovers{Leases: map[core.Key][]string{}}
	ents, err := os.ReadDir(string(d.Root))
	if err != nil && !os.IsNotExist(err) {
		return out, err
	}
	for _, e := range ents {
		if e.IsDir() && isKey(e.Name()) {
			out.Leases[core.Key(e.Name())] = nil
		}
	}
	calls, err := os.ReadDir(filepath.Join(string(d.Root), "c"))
	if err != nil && !os.IsNotExist(err) {
		return out, err
	}
	for _, e := range calls {
		if _, ok := callHandle(core.CallID(e.Name())); ok && e.IsDir() {
			out.Calls = append(out.Calls, core.CallID(e.Name()))
		}
	}
	return out, nil
}

// isKey: 5 base32 characters, the shape of a lease key.
func isKey(s string) bool {
	if len(s) != 5 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}
