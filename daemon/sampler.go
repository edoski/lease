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
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/platform"
)

// Every run's CPU use is recorded (§4.4); nothing admits by it. No OS event
// says what a call used, so while any call is open, and only then, the
// sampler reads the machine's CPU and each running call's tree once a
// second. At a call's end the 90th percentile of its per-second use is
// written to <root>/work.json under the run's work key: the command's
// program, as PATH finds it, and its first argument.

// sampleEvery is the sampler's interval; tests shorten it.
var sampleEvery = time.Second

// maxWork is the longest work key recorded; a longer one records nothing.
const maxWork = 512

// sampler is the loop's: its last reading and what each running call's
// tree used in each interval since it started running.
type sampler struct {
	on    bool
	gen   uint64 // a tick of an earlier run of the sampler does nothing
	timer *time.Timer
	at    time.Time
	cpu   platform.CPUTimes
	last  view.CPU                      // the last interval's machine reading, for ls --all
	trees map[core.CallID]time.Duration // the last reading of each tree
	uses  map[core.CallID][]core.Milli  // each interval's use, by call
	works map[core.CallID]string        // each open run's work key
}

// recordAs keys a call's use by its run's work key, from its open.
func (d *Daemon) recordAs(id core.CallID, work string) {
	if work != "" && len(work) <= maxWork {
		d.samp.works[id] = work
	}
}

// sampling starts the sampler when a call opens, stops it when none is
// left, and learns from every call that ended. On the loop, after every
// reduction.
func (d *Daemon) sampling() {
	st := d.exe.State()
	s := &d.samp
	for _, id := range slices.Sorted(maps.Keys(s.works)) {
		if st.Calls[id] != nil {
			continue
		}
		d.learn(s.works[id], s.uses[id])
		delete(s.uses, id)
		delete(s.works, id)
	}
	switch open := len(st.Calls) > 0; {
	case open && !s.on:
		s.on, s.gen = true, s.gen+1
		s.at, s.cpu, s.trees = time.Time{}, platform.CPUTimes{}, map[core.CallID]time.Duration{}
		d.tick(s.gen)
	case !open && s.on:
		s.on, s.last = false, view.CPU{}
		if s.timer != nil {
			s.timer.Stop()
		}
	}
}

// tick reads the machine off the loop, then records what it read.
func (d *Daemon) tick(gen uint64) {
	s := &d.samp
	if !s.on || gen != s.gen {
		return
	}
	st := d.exe.State()
	trees := map[core.CallID][]core.CallID{} // each running run's tree
	members := map[core.CallID]bool{}
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if s.works[id] == "" || !core.Running(st, st.Calls[id]) {
			continue
		}
		if _, seen := s.uses[id]; !seen {
			s.uses[id] = []core.Milli{}
		}
		for _, c := range slices.Sorted(maps.Keys(st.Calls)) {
			if core.InTree(st, st.Calls[c], id) {
				trees[id] = append(trees[id], c)
				members[c] = true
			}
		}
	}
	all := slices.Sorted(maps.Keys(members))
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

// sampled turns two readings into the interval's use, by tree, and the
// machine's. The first reading of a run, or of a tree, only sets the base;
// an interval whose counters read backwards (a wrap) is dropped. This is
// where a reading would enter the core if admission ever read the machine;
// today it is only recorded.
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
	for id, total := range s.trees {
		before, ok := prevTrees[id]
		if !ok {
			continue
		}
		if _, tracked := s.uses[id]; tracked {
			s.uses[id] = append(s.uses[id], core.Milli(max(0, total-before)*1000/dt))
		}
	}
	s.last = view.CPU{Cores: cpu.Cores, Busy: core.Milli(uint64(cpu.Cores) * 1000 * busy / (busy + idle))}
}

// workBook is what each run used, by work key: <root>/work.json.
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

// learn records the 90th percentile of a finished run's per-second use
// under its work key. A run shorter than one interval teaches nothing.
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
