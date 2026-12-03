package machine

import (
	"context"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/world"
)

// IDs names a lease key's lease, for the platform's membership, which reads
// it from any goroutine: from the state, then from plan.json, so that a
// lease whose records are lost is still seen (docs/linux.md).
type IDs struct {
	root core.AbsPath
	mu   sync.Mutex
	ids  map[core.Key]core.LeaseID
}

// NewIDs is the ids of the leases under root.
func NewIDs(root core.AbsPath) *IDs { return &IDs{root: root, ids: map[core.Key]core.LeaseID{}} }

// Set records k's lease: one the state holds, or one an effect starts.
func (x *IDs) Set(k core.Key, id core.LeaseID) {
	x.mu.Lock()
	x.ids[k] = id
	x.mu.Unlock()
}

func (x *IDs) drop(k core.Key) {
	x.mu.Lock()
	delete(x.ids, k)
	x.mu.Unlock()
}

// Of names k's lease.
func (x *IDs) Of(k core.Key) (core.LeaseID, bool) {
	x.mu.Lock()
	id, ok := x.ids[k]
	x.mu.Unlock()
	if ok {
		return id, true
	}
	b, ok, err := world.Dirs{Root: x.root}.ReadPlan(k)
	if err != nil || !ok {
		return "", false
	}
	l, err := journal.DecodeLease(b)
	if err != nil || l.Key != k {
		return "", false
	}
	x.Set(k, l.ID)
	return l.ID, true
}

// ---------- recovery ----------

// The machine is the reconcile pass's view of itself (world.Scan,
// docs/world.md).

func (m *Machine) Same(h core.ProcHandle) bool { return m.p.Same(h) }

func (m *Machine) ReadPlan(k core.Key) ([]byte, bool, error) {
	return world.Dirs{Root: m.root}.ReadPlan(k)
}

func (m *Machine) Leftovers() (world.Leftovers, error) {
	folders, err := world.Dirs{Root: m.root}.Folders()
	if err != nil {
		return folders, err
	}
	for k := range folders.Leases {
		m.ids.Of(k)
	}
	left, err := platform.Leftovers(m.p, folders)
	if err != nil {
		return left, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, o := range m.kinds.EveryObjects() {
		if left, err = o.Leftovers(ctx, left); err != nil {
			return left, err
		}
	}
	return left, nil
}
