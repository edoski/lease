//go:build darwin

package machine

import (
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/darwin"
)

// HandleOf is pid's handle: a call's id, and a recorded group's leader.
func HandleOf(pid int) (core.ProcHandle, bool) { return darwin.HandleOf(pid) }
