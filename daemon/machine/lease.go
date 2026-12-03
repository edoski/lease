package machine

import (
	"context"
	"fmt"
	"os"

	"github.com/edoski/lease/core"
)

// Remove runs RemoveLease.
func (m *Machine) Remove(e core.RemoveLease) core.Input {
	return core.Deleted{ID: e.ID, Index: -1, Err: m.stopFailed("remove "+string(e.ID), m.removeLease(e))}
}

// removeLease kills every member, destroys every object labelled with the
// lease, and removes its folder (and on Linux its slice). When a member or
// an object may survive, the folder and its plan.json stay: the retry, and
// the reconcile pass after a lost journal, find the lease by them.
func (m *Machine) removeLease(e core.RemoveLease) error {
	if err := m.p.Kill(e.Key, "", "TERM", Grace); err != nil {
		return err
	}
	for _, o := range m.kinds.EveryObjects() {
		ctx, cancel := context.WithTimeout(context.Background(), stopBound)
		err := o.DestroyLease(ctx, e.Key, e.ID)
		cancel()
		if err != nil {
			return fmt.Errorf("%s objects: %w", o.DriverName(), err) // the folder stays with them, as with a survivor
		}
	}
	dir := m.leaseDir(e.Key)
	if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
		if err := os.RemoveAll(dir); err != nil { // RemoveAll never follows a link it meets
			return err
		}
	}
	m.ids.drop(e.Key)
	return nil
}
