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

// TestSeeds runs DST_SEEDS seeded schedules (default 10,000) from DST_FROM,
// with every fault and daemon crashes, and fails on the first violation.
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
	from, n := uint64(envInt("DST_FROM", 1)), envInt("DST_SEEDS", 10000)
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
	t.Logf("exercised: %d daemon crashes (%d inside the executor: mid-write, before an fsync or an effect), %d machine crashes, %d torn bytes dropped at replay, %d leases rebuilt from plan.json, %d calls rebuilt from marks, %d fsyncs, %d failed kills",
		stats.Crashes, stats.CrashPoints, stats.MachineCrashes, stats.TornBytes, stats.Rebuilt, stats.CallsFromMarks, stats.Fsyncs, stats.KillsFailed)
}
