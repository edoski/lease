package pg

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/platform"
)

// KindName is the kind's name: `lease get pg`, `{ use = "pg" }`, and the Kind of
// the Template and the postmaster's Proc it lowers.
const KindName = "pg"

// Kind is the pg kind on one machine: its packaged toolchains, probed once,
// and the platform its template steps and builds run on.
type Kind struct {
	Bins     map[string]string // major → bin folder (Bins)
	Platform platform.Platform
	Logf     func(format string, a ...any) // a toolchain that fails its probe
	// Toolchains, when set, are the machine's toolchains, and Bins is not
	// probed.
	Toolchains map[string]Toolchain

	mu sync.Mutex
}

// New is the pg kind over the bin folders of bins, probed at its first Lower.
func New(bins map[string]string, p platform.Platform, logf func(format string, a ...any)) *Kind {
	return &Kind{Bins: bins, Platform: p, Logf: logf}
}

// Bins is machine config's [pg.bin], or, when it names none, every packaged
// major from 16 to 18 that this machine has (Homebrew on the Mac, PGDG on
// Linux): the folders the kind probes.
func Bins(configured map[string]string) map[string]string {
	if len(configured) > 0 {
		return configured
	}
	out := map[string]string{}
	for _, m := range []string{"16", "17", "18"} {
		if b := packagedBin(m); exists(core.AbsPath(filepath.Join(b, "postgres"))) {
			out[m] = b
		}
	}
	return out
}

func (k *Kind) Name() string { return KindName }

// toolchains probes Bins once (docs/postgres.md).
func (k *Kind) toolchains() map[string]Toolchain {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Toolchains != nil {
		return k.Toolchains
	}
	k.Toolchains = map[string]Toolchain{}
	for m, b := range k.Bins {
		if tc, err := Probe(m, core.AbsPath(b)); err == nil {
			k.Toolchains[m] = tc
		} else if k.Logf != nil {
			k.Logf("[pg.bin] %s: %v", m, err)
		}
	}
	return k.Toolchains
}

// StartTemplate is the template step's start: the store's clone into the
// step's folder, built in the step's unit on a miss (Store.Start). What an
// earlier start left that cannot be stopped fails it as a failed stop;
// anything else as not ready.
func (k *Kind) StartTemplate(ctx context.Context, key core.Key, t core.Template, env []string) (core.Cloned, *kind.Failed) {
	cl, _, f := k.Serve(ctx, key, t, env)
	return cl, f
}

// Serve is StartTemplate, with how the store served the clone: L5's check
// times it.
func (k *Kind) Serve(ctx context.Context, key core.Key, t core.Template, env []string) (core.Cloned, Got, *kind.Failed) {
	cl, got, err := NewStore(k.Platform).Start(ctx, k.Platform, key, t, env)
	switch {
	case errors.Is(err, ErrLeftovers):
		return cl, got, &kind.Failed{Cause: core.Cause{Kind: core.KindStopFailed, Line: err.Error()}}
	case err != nil:
		return cl, got, &kind.Failed{Cause: core.Cause{Kind: core.KindNotReady, Line: err.Error()}}
	}
	return cl, got, nil
}

// StopTemplate stops a build's postmaster by a fast shutdown, INT, and its
// grace; the clone goes with its Data folder.
func (k *Kind) StopTemplate(key core.Key, t core.Template) error {
	return k.Platform.Kill(key, t.Name, "INT", StopGrace)
}

// AtReady records the postmaster's SysV ids at its ready (the package's
// AtReady); the kind's other procs make none.
func (k *Kind) AtReady(p core.Proc, dir core.AbsPath, pid int) ([]core.SysVID, error) {
	return AtReady(p.Name, dir, pid)
}

// Reclaim removes the ids a killed postmaster left (the package's Reclaim).
func (k *Kind) Reclaim(pid int, ids []core.SysVID) error {
	_, err := Reclaim(pid, ids)
	return err
}
