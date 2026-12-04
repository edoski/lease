//go:build linux

package machine

import (
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/linux"
)

// HandleOf is pid's handle: a call's id, and a recorded group's leader.
func HandleOf(pid int) (core.ProcHandle, bool) { return linux.HandleOf(pid) }
