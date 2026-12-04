//go:build darwin

package pg

import (
	"fmt"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/darwin"
)

// From <sys/sem.h>; darwin.Semctl passes no fourth argument, which none of
// these takes.
const (
	semGetPID = 4
	semGetVal = 5
	ipcRmID   = 0
	// pgSemaMagic is the value PostgreSQL sets on the last semaphore of each
	// set it makes (PGSemaMagic in src/backend/port/sysv_sema.c); that
	// semaphore's sempid is its postmaster's.
	pgSemaMagic = 537
	// maxSems bounds the scan of a set's semaphores; PostgreSQL makes 20.
	maxSems = 256
	// maxSets bounds the scan of keys above the inode.
	maxSets = 256
)

// creator is the pid that last set the set's PostgreSQL marker, the last
// semaphore holding pgSemaMagic; false for a set that is not PostgreSQL's
// or that this user cannot read.
func creator(id int64) (int, bool) {
	last := -1
	for i := 0; i < maxSems; i++ {
		if _, e := darwin.Semctl(id, i, semGetVal); e != 0 {
			break
		}
		last = i
	}
	if last < 0 {
		return 0, false
	}
	if v, _ := darwin.Semctl(id, last, semGetVal); v != pgSemaMagic {
		return 0, false
	}
	pid, e := darwin.Semctl(id, last, semGetPID)
	return pid, e == 0
}

// setsOf is pid's semaphore sets: PostgreSQL tries keys upward from
// inode+1 and skips one another cluster holds, so every key from inode+1 to
// its last set exists. The scan stops at the first absent key.
func setsOf(ino int64, pid int) ([]core.SysVID, error) {
	var ids []core.SysVID
	for k := ino + 1; k <= ino+maxSets; k++ {
		id, ok := darwin.Semget(k, 0, 0)
		if !ok {
			return ids, nil
		}
		if c, ok := creator(id); ok && c == pid {
			ids = append(ids, core.SysVID{Kind: 's', Key: k, ID: id})
		}
	}
	return ids, fmt.Errorf("semaphore keys above inode %d run past %d sets", ino, maxSets)
}

// removeSet removes a recorded set if its key still names its id and pid
// last set its marker.
func removeSet(s core.SysVID, pid int) (bool, error) {
	id, ok := darwin.Semget(s.Key, 0, 0)
	if !ok || id != s.ID {
		return false, nil
	}
	if c, ok := creator(id); !ok || c != pid {
		return false, nil
	}
	if _, e := darwin.Semctl(id, 0, ipcRmID); e != 0 {
		return false, fmt.Errorf("semaphore set %d: %w", id, e)
	}
	return true, nil
}
