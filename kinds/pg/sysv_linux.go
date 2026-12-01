//go:build linux

package pg

import "github.com/edoski/lease/core"

// Linux PostgreSQL keeps unnamed POSIX semaphores inside its segment (P2),
// so a killed cluster leaves no set.

func setsOf(int64, int) ([]core.SysVID, error) { return nil, nil }

func removeSet(core.SysVID, int) (bool, error) { return false, nil }
