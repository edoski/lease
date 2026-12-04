package main

import (
	"github.com/edoski/lease/config"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
)

// kinds is every compiled-in kind (docs/design.md §5.1), built once the
// daemon has its config and platform: pg over [pg.bin] or the packaged
// majors, and container over this platform's driver (kinds_<os>.go).
func kinds(cfg *config.Config, p platform.Platform, logf func(format string, a ...any)) []kind.Kind {
	return []kind.Kind{pg.New(pg.Bins(cfg.PG.Bin), p, logf), containerKind(cfg)}
}
