package dst

import (
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// envInt reads a knob such as DST_SEEDS from the environment.
func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// TestSeeds runs DST_SEEDS seeded schedules (default 2,000) from DST_FROM,
// with every fault and daemon crashes, and fails on the first violation.
// 2,000 is a round count above the latest seed that caught a guard's
// removal in scripts/guards (seed 1772 on 4 Dec; every other guard by
// seed 151).
// DST_SEED=<n> reruns one seed with its trace.
func TestSeeds(t *testing.T) {
	cfg := Config{Actions: envInt("DST_ACTIONS", 120), Faults: true, Crashes: true}
	if one := os.Getenv("DST_SEED"); one != "" {
		seed, _ := strconv.ParseUint(one, 10, 64)
		cfg.Trace = true
		s := Run(seed, cfg)
		if s.Err() != nil {
			t.Fatalf("%v\n%s", s.Err(), s.Trace())
		}
		return
	}
	from, n := uint64(envInt("DST_FROM", 1)), envInt("DST_SEEDS", 2000)
	var next atomic.Uint64
	next.Store(from)
	var failed atomic.Uint64
	var mu sync.Mutex
	var stats Stats
	var first error
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				seed := next.Add(1) - 1
				if seed >= from+uint64(n) || failed.Load() != 0 {
					return
				}
				s := Run(seed, cfg)
				mu.Lock()
				stats.Add(s.Stats)
				mu.Unlock()
				if s.Err() != nil {
					mu.Lock()
					if first == nil || failed.Load() == 0 || seed < failed.Load() {
						first = s.Err()
						failed.Store(seed)
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if first != nil {
		t.Fatalf("%v\nrerun: DST_SEED=%d go test ./dst -run TestSeeds", first, failed.Load())
	}
	t.Logf("%d seeds green from %d", n, from)
	t.Logf("exercised: %d daemon crashes (%d inside the executor: mid-write, before an fsync or an effect), %d machine crashes, %d torn bytes dropped at replay, %d leases rebuilt from plan.json, %d calls rebuilt from marks, %d fsyncs, %d failed kills, %d object stops the engine refused, %d urgent quiet holds, %d light runs a hold kept back let in as it ended, %d holds lapsed, %d drains, %d drained holds, %d heads refused undrained, %d steps below the memory floor, %d of them with a call waiting on it, %d calls waiting for their recorded peak to fit, %d quiet runs with no owner refused, %d runs let in holding a named slot, %d slot runs ended by their owner's Ended read",
		stats.Crashes, stats.CrashPoints, stats.MachineCrashes, stats.TornBytes, stats.Rebuilt, stats.CallsFromMarks, stats.Fsyncs, stats.KillsFailed, stats.EngineFailed, stats.UrgentHolds, stats.KeptBack, stats.Lapses, stats.Drains, stats.DrainedHolds, stats.Undrained, stats.LowSteps, stats.MemoryWaits, stats.PeakWaits, stats.NoOwnerQuiet, stats.SlotRuns, stats.SlotSettled)
	if n < 1000 {
		return
	}
	// A run this long reaches every fault; one it never reached is a schedule
	// that stopped testing it. CallsFromMarks is not asserted: no schedule can
	// reach it. A call is journaled before the reply that lets its command
	// start, a daemon crash keeps every written byte, a machine crash kills
	// every process with the unsynced bytes, and a call whose stop fails keeps
	// its record. So no marked process outlives its call's record here; the
	// path guards a journal lost outside lease.
	for name, got := range map[string]int{
		"daemon crashes": stats.Crashes, "crashes inside the executor": stats.CrashPoints,
		"machine crashes": stats.MachineCrashes, "torn bytes": stats.TornBytes,
		"leases rebuilt from plan.json": stats.Rebuilt, "fsyncs": stats.Fsyncs, "failed kills": stats.KillsFailed,
		"object stops the engine refused": stats.EngineFailed,
		"urgent quiet holds":              stats.UrgentHolds, "light runs a hold kept back let in as it ended": stats.KeptBack, "holds lapsed": stats.Lapses,
		"drains": stats.Drains, "drained holds": stats.DrainedHolds, "heads refused undrained": stats.Undrained,
		"steps below the memory floor": stats.LowSteps, "calls waiting on memory": stats.MemoryWaits,
		"calls waiting for their recorded peak to fit": stats.PeakWaits,
		"quiet runs with no owner refused":             stats.NoOwnerQuiet,
		"runs let in holding a named slot":             stats.SlotRuns, "slot runs ended by their owner's Ended read": stats.SlotSettled,
	} {
		if got == 0 {
			t.Errorf("%d seeds exercised no %s", n, name)
		}
	}
}
