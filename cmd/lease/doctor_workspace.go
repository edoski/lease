package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/workspace"
)

// workspaceChecks names each parked checkout: one a removal would have lost
// work in, which lease leaves for its owner or Edo (docs/workspace.md).
func workspaceChecks(root core.AbsPath, cfg *config.Config) []finding {
	wsRoot := workspace.RootOf(root, cfg.Workspace.Root)
	parked, err := workspace.ParkedIn(wsRoot)
	if err != nil {
		return []finding{fix("workspaces "+wsRoot, err.Error(), "ls -la "+wsRoot)}
	}
	if len(parked) == 0 {
		return []finding{ok("workspaces " + wsRoot + ", none parked")}
	}
	var out []finding
	for _, p := range parked {
		why := strings.Join(p.Why, "; ")
		if p.ID != "" {
			why = "lease " + p.ID + ": " + why
		}
		out = append(out, fix("workspace parked "+p.Path, why, "push or copy what matters from it, then rm -rf "+p.Path))
	}
	return out
}

// spotlightPaths are the folders doctor checks Spotlight skips: lease's
// root and the workspace root, which lease owns, then [spotlight] check.
func spotlightPaths(root core.AbsPath, cfg *config.Config) (owned, others []string) {
	owned = []string{string(root)}
	if ws := workspace.RootOf(root, cfg.Workspace.Root); !strings.HasPrefix(ws, string(root)+"/") {
		owned = append(owned, ws)
	}
	home, _ := os.UserHomeDir()
	for _, p := range cfg.Spotlight.Check {
		if p == "~" || strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
		others = append(others, filepath.Clean(p))
	}
	return owned, others
}
