//go:build linux

package main

import (
	"fmt"
	"os"

	"github.com/edoski/lease/platform/linux"
)

// raiseOOM raises this CLI's oom_score_adj to adj, at least, just before
// it starts the run's command, which inherits it from its first
// instruction, as does all it forks: the kernel then kills the run before
// an agent ([memory] oom_score_adj, docs/linux.md). Raising needs no root.
// The CLI shares the score; its death ends the call, which stops the
// command too (I12).
func raiseOOM(adj int) {
	if err := linux.RaiseOOMScore(os.Getpid(), adj); err != nil {
		fmt.Fprintf(os.Stderr, "WARN=oom_score_adj %d not set: %v; the run keeps the score it inherited\n", adj, err)
	}
}
