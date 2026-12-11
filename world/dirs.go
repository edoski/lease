package world

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// Dirs is lease's root on disk: <root>/<key>/plan.json for each lease, and
// <root>/c/<call>/ for each call. A plan is written without fsync: a
// machine crash that loses it also loses the processes it would describe,
// and a folder left without one is a stray for lease doctor, never removed
// unless it holds no file at all (RemoveEmpty).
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
		if _, ok := core.ParseKey(e.Name()); ok && e.IsDir() {
			out.Leases[core.Key(e.Name())] = nil
		}
	}
	calls, err := os.ReadDir(filepath.Join(string(d.Root), "c"))
	if err != nil && !os.IsNotExist(err) {
		return out, err
	}
	for _, e := range calls {
		if _, ok := core.CallID(e.Name()).Handle(); ok && e.IsDir() {
			out.Calls = append(out.Calls, core.CallID(e.Name()))
		}
	}
	return out, nil
}

// RemoveEmpty removes the lease folder of key k when it holds no file, only
// folders, if any, and says whether it did. Nothing in it can be lost, so a
// stray no lease will ever reap does not wait for a hand at lease doctor.
func (d Dirs) RemoveEmpty(k core.Key) bool {
	dir := filepath.Join(string(d.Root), string(k))
	if !Empty(dir) {
		return false
	}
	return os.RemoveAll(dir) == nil
}

// Empty says dir is a folder holding nothing but folders: no file, link or
// other entry at any depth. Any error reads not empty, so what cannot be
// read is kept.
func Empty(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	errFull := errors.New("not empty")
	return filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() {
			return errFull
		}
		return nil
	}) == nil
}
