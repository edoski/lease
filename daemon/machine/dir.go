package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/edoski/lease/core"
)

// dirStep is a lease folder: made at start, a scratch one removed at a
// stop, any removed at a delete, each only while it is the folder the core
// made.
type dirStep struct {
	m *Machine
	d core.Dir
}

func (s dirStep) start(_ context.Context, e core.StartStep) (core.StepRun, error) {
	run, err := s.m.mkdir(e.Key, s.d.Name)
	if err != nil {
		return nil, failAs(core.KindJob, err)
	}
	return run, nil
}

func (s dirStep) stop(_ context.Context, e core.StopStep) error {
	if s.d.Class == core.Scratch {
		if made, ok := e.Run.(core.DirMade); ok {
			s.m.removeDir(e.Key, made)
		}
	}
	return nil
}

func (s dirStep) delete(_ context.Context, e core.DeleteStep) error {
	if made, ok := e.Run.(core.DirMade); ok {
		s.m.removeDir(e.Key, made)
	}
	return nil
}

// mkdir makes a lease folder, refusing a link where it should be (I14).
func (m *Machine) mkdir(k core.Key, name string) (core.DirMade, error) {
	path := filepath.Join(m.leaseDir(k), name)
	if fi, err := os.Lstat(path); err == nil && !fi.IsDir() { // guard:I14
		return core.DirMade{}, fmt.Errorf("%s exists and is no folder", path)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return core.DirMade{}, err
	}
	dev, ino, err := devIno(path)
	if err != nil {
		return core.DirMade{}, err
	}
	return core.DirMade{Path: core.AbsPath(path), Dev: dev, Ino: ino}, nil
}

func devIno(path string) (uint64, uint64, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("no stat")
	}
	return uint64(st.Dev), uint64(st.Ino), nil
}

// removeDir removes a lease folder only if it is still the one the core
// made, inside the lease's folder, never following a link (I3, I14).
func (m *Machine) removeDir(k core.Key, made core.DirMade) {
	base := m.leaseDir(k) + string(filepath.Separator)
	if !strings.HasPrefix(string(made.Path), base) { // guard:I14
		m.logf("refused to remove %s: outside %s", made.Path, base)
		return
	}
	dev, ino, err := devIno(string(made.Path))
	if err != nil {
		return
	}
	if !made.Same(dev, ino) { // guard:I3
		m.logf("refused to remove %s: not the folder the lease made", made.Path)
		return
	}
	os.RemoveAll(string(made.Path))
}
