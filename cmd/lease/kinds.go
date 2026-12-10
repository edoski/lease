package main

import (
	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/kinds/workspace"
	"github.com/edoski/lease/platform"
)

// kinds is every compiled-in kind (docs/design.md §5.1), built once the
// daemon has its config and platform: pg over [pg.bin] or the packaged
// majors, container over this platform's driver (kinds_<os>.go), and
// workspace under [workspace] root.
func kinds(root core.AbsPath, cfg *config.Config, p platform.Platform, logf func(format string, a ...any)) []kind.Kind {
	return []kind.Kind{pg.New(pg.Bins(cfg.PG.Bin), p, logf), containerKind(cfg), workspace.New(workspace.RootOf(root, cfg.Workspace.Root), logf)}
}
