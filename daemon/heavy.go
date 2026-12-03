package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Heavy work's admission reads the machine (§4.4). No OS event says that
// CPU came free, so while heavy work runs or waits, and only then, the
// sampler reads the machine's CPU and each running heavy call's once a
// second and delivers them as core.Capacity. What each heavy call used is
// learned at its end, by its work, into <root>/work.json, and is the
// demand the next call of that work is admitted with.

// sampleEvery is the sampler's interval; tests shorten it.
var sampleEvery = time.Second

// sampler is the loop's: its last reading and what each running heavy
// call's tree used in each interval since it started running.
type sampler struct {
	on    bool
	gen   uint64 // a tick of an earlier run of the sampler does nothing
	timer *time.Timer
	at    time.Time
	cpu   platform.CPUTimes
	trees map[core.CallID]time.Duration // the last reading of each tree
	uses  map[core.CallID][]core.Milli  // each interval's use, by call
	works map[core.CallID]string
}

// heavyAround: a heavy call runs or waits.
func heavyAround(st *core.State) bool {
	for _, c := range st.Calls {
		switch c.Admission.(type) {
		case core.HeavyWaiting, core.HeavyRunning:
			return true
		case core.Light, core.QuietWaiting, core.QuietHeld:
		}
	}
	return false
}

// sampling starts the sampler when heavy work appears, stops it when none
// is left, and learns from every heavy call that stopped running. On the
// loop, after every reduction.
func (d *Daemon) sampling() {
	st := d.exe.State()
	s := &d.samp
	for _, id := range slices.Sorted(maps.Keys(s.uses)) {
		if c := st.Calls[id]; c != nil {
			if _, running := c.Admission.(core.HeavyRunning); running {
				continue
			}
		}
		d.learn(s.works[id], s.uses[id])
		delete(s.uses, id)
		delete(s.works, id)
	}
	switch around := heavyAround(st); {
	case around && !s.on:
		s.on, s.gen = true, s.gen+1
		s.at, s.cpu, s.trees = time.Time{}, platform.CPUTimes{}, map[core.CallID]time.Duration{}
		d.tick(s.gen)
	case !around && s.on:
		s.on = false
		if s.timer != nil {
			s.timer.Stop()
		}
	}
}

// tick reads the machine off the loop, then delivers what it read.
func (d *Daemon) tick(gen uint64) {
	s := &d.samp
	if !s.on || gen != s.gen {
		return
	}
	st := d.exe.State()
	trees := map[core.CallID][]core.CallID{} // each running heavy call's tree
	var all []core.CallID
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		h, ok := st.Calls[id].Admission.(core.HeavyRunning)
		if !ok {
			continue
		}
		if _, seen := s.uses[id]; !seen {
			s.uses[id], s.works[id] = []core.Milli{}, h.Work
		}
		for _, c := range slices.Sorted(maps.Keys(st.Calls)) {
			if core.InTree(st, st.Calls[c], id) {
				trees[id] = append(trees[id], c)
				all = append(all, c)
			}
		}
	}
	go func() {
		now := d.clock()
		cpu, err := d.p.CPU()
		var used map[core.CallID]time.Duration
		if err == nil && len(all) > 0 {
			used, err = d.p.CallCPU(all)
		}
		d.post(func() {
			if !s.on || gen != s.gen {
				return
			}
			if err != nil {
				d.logf("sample: %v", err)
			} else {
				d.sampled(now, cpu, trees, used)
			}
			s.timer = time.AfterFunc(sampleEvery, func() { d.post(func() { d.tick(gen) }) })
		})
	}()
}

// sampled turns two readings into the interval's Capacity. The first
// reading of a run, or of a tree, only sets the base; an interval whose
// counters read backwards (a wrap) is dropped.
func (d *Daemon) sampled(now time.Time, cpu platform.CPUTimes, trees map[core.CallID][]core.CallID, used map[core.CallID]time.Duration) {
	s := &d.samp
	prev, prevAt, prevTrees := s.cpu, s.at, s.trees
	s.cpu, s.at, s.trees = cpu, now, map[core.CallID]time.Duration{}
	for id, members := range trees {
		for _, c := range members {
			s.trees[id] += used[c]
		}
	}
	dt := now.Sub(prevAt)
	busy, idle := cpu.Busy-prev.Busy, cpu.Idle-prev.Idle
	if prevAt.IsZero() || dt <= 0 || cpu.Busy < prev.Busy || cpu.Idle < prev.Idle || busy+idle == 0 {
		return
	}
	using := map[core.CallID]core.Milli{}
	for id, total := range s.trees {
		before, ok := prevTrees[id]
		if !ok {
			continue
		}
		use := core.Milli(max(0, total-before) * 1000 / dt)
		using[id] = use
		if _, tracked := s.uses[id]; tracked {
			s.uses[id] = append(s.uses[id], use)
		}
	}
	idleMilli := core.Milli(uint64(cpu.Cores) * 1000 * idle / (busy + idle))
	d.deliver(core.Capacity{Cores: cpu.Cores, IdleMilli: idleMilli, Using: using})
}

// workBook is what heavy work used, by work: <root>/work.json.
type workBook map[string]core.Milli

func (d *Daemon) workPath() string { return filepath.Join(string(d.root), "work.json") }

// works reads work.json once; a file that does not parse is started over.
func (d *Daemon) works() workBook {
	if d.work != nil {
		return d.work
	}
	d.work = workBook{}
	b, err := os.ReadFile(d.workPath())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.logf("work.json: %v", err)
		}
		return d.work
	}
	if err := json.Unmarshal(b, &d.work); err != nil {
		d.logf("work.json: %v; learning again", err)
		d.work = workBook{}
	}
	return d.work
}

// demand is what a call of work is expected to use: what its last run's
// 90th percentile was, or, unknown, every core, so a new kind of work
// first runs with the machine to itself.
func (d *Daemon) demand(work string) core.Milli {
	if m, ok := d.works()[work]; ok {
		return m
	}
	return core.Milli(d.p.Load().Cores * 1000)
}

// learn records the 90th percentile of a finished run's per-second use as
// its work's demand. A run shorter than one interval teaches nothing.
func (d *Daemon) learn(work string, uses []core.Milli) {
	if work == "" || len(uses) == 0 {
		return
	}
	sorted := slices.Sorted(slices.Values(uses))
	p90 := sorted[(len(sorted)*9+9)/10-1]
	book := d.works()
	book[work] = p90
	b, err := json.MarshalIndent(book, "", "  ")
	if err == nil {
		tmp := d.workPath() + ".tmp"
		if err = os.WriteFile(tmp, append(b, '\n'), 0o600); err == nil {
			err = os.Rename(tmp, d.workPath())
		}
	}
	if err != nil {
		d.logf("work.json: %v", err)
	}
	d.logf("learned: %s uses %d milli-cores (p90 of %d seconds)", work, p90, len(uses))
}
