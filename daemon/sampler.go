package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

// The sampler also reads the machine's memory each tick, for the floor
// (I21): a call waiting on memory needs a reading to be let in.
//
// Every run's CPU use is recorded (§4.4); nothing admits by it. No OS event
// says what a call used, so while any call is open, and only then, the
// sampler reads the machine's CPU and each running call's tree once a
// second. At a call's end the 90th percentile of its per-second use is
// written to <root>/work.json under the run's work key (core.Call.Work):
// the command's program, as PATH finds it, and its first argument.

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
	last  view.CPU                      // the machine over the last tick's interval, for ls --all; zero if it read none
	trees map[core.CallID]time.Duration // the last reading of each tree
	uses  map[core.CallID][]core.Milli  // each interval's use, by call
	works map[core.CallID]string        // each tracked run's work key, kept past its call's end for learn
	// marked is every marked process's CPU time at the last reading;
	// markedOK: that reading took it, so the next interval can use it.
	marked   time.Duration
	markedOK bool
	outside  map[core.CallID][]core.Milli // each interval of a quiet call's hold: the machine's busy beyond every marked process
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
	for id := range s.outside {
		if st.Calls[id] == nil {
			delete(s.outside, id)
		}
	}
	switch open := len(st.Calls) > 0; {
	case open && !s.on:
		s.on, s.gen = true, s.gen+1
		s.at, s.cpu, s.trees, s.markedOK = time.Time{}, platform.CPUTimes{}, map[core.CallID]time.Duration{}, false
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
	var held []core.CallID // holding quiet: what lease did not start is read for it
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if _, ok := st.Calls[id].Admission.(core.QuietHeld); ok {
			held = append(held, id)
		}
		if st.Calls[id].Work == "" || !core.Running(st, st.Calls[id]) {
			continue
		}
		if _, seen := s.uses[id]; !seen {
			s.uses[id] = []core.Milli{}
			s.works[id] = st.Calls[id].Work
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
		mem, merr := d.p.Memory()
		cpu, err := d.p.CPU()
		var used map[core.CallID]time.Duration
		var marked time.Duration
		read := err == nil && (len(all) > 0 || len(held) > 0)
		if read {
			used, marked, err = d.p.CallCPU(all)
		}
		d.post(func() {
			if !s.on || gen != s.gen {
				return
			}
			d.memory(mem, merr) // a call waiting on memory is let in by the reading that ends the hold (I21)
			s.last = view.CPU{} // a tick that reads no interval leaves no reading
			if err != nil {
				d.logf("sample: %v", err)
				s.at, s.markedOK = time.Time{}, false // the next reading only sets a base: no interval spans the gap
			} else {
				d.sampled(now, cpu, trees, used, held, marked, read)
			}
			s.timer = time.AfterFunc(sampleEvery, func() { d.post(func() { d.tick(gen) }) })
		})
	}()
}

// readMemory reads the machine's memory and gives the reading to the core.
// On the loop: one read of /proc/meminfo, or three sysctls on macOS.
func (d *Daemon) readMemory() {
	m, err := d.p.Memory()
	d.memory(m, err)
}

// memory gives the core a reading, with the floor [memory] floor sets for
// this machine. A reading that failed gives no floor: the core then holds
// nothing back, as it would with no reading at all.
func (d *Daemon) memory(m platform.Mem, err error) {
	if err != nil {
		d.logf("memory: %v", err)
		d.deliver(core.Memory{Now: d.now()})
		return
	}
	floor, _ := d.cfg.Floor(m.Total) // checked when the config loaded
	d.deliver(core.Memory{Now: d.now(), Reading: core.Reading{Avail: m.Avail, Floor: floor}})
}

// sampled turns two readings into the interval's use, by tree, and the
// machine's. The first reading of a run, or of a tree, only sets the base;
// an interval whose counters read backwards (a wrap) is dropped. This is
// where a reading would enter the core if admission ever read the machine;
// today it is only recorded.
func (d *Daemon) sampled(now time.Time, cpu platform.CPUTimes, trees map[core.CallID][]core.CallID, used map[core.CallID]time.Duration, held []core.CallID, marked time.Duration, read bool) {
	s := &d.samp
	prev, prevAt, prevTrees := s.cpu, s.at, s.trees
	prevMarked, prevMarkedOK := s.marked, s.markedOK
	s.cpu, s.at, s.trees = cpu, now, map[core.CallID]time.Duration{}
	s.marked, s.markedOK = marked, read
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
	if read && prevMarkedOK && len(held) > 0 {
		// A marked process that exits unreaped takes its time out of the
		// sum: that interval reads no lease work, so it can read high.
		lease := core.Milli(max(0, marked-prevMarked) * 1000 / dt)
		out := max(0, s.last.Busy-lease)
		if s.outside == nil {
			s.outside = map[core.CallID][]core.Milli{}
		}
		for _, id := range held {
			s.outside[id] = append(s.outside[id], out)
		}
	}
}

// outsideWarn is a quiet call's line at its end about the work lease did
// not start that ran while it held the machine (I18): lease neither stops
// nor slows it, so it can only mark the timing. It warns once that work
// kept a whole core busy on average, a core the timing did not have; it
// logs every hold's reading. A hold the daemon restarted during reads
// from the restart on.
func (d *Daemon) outsideWarn(id core.CallID) []string {
	outs := d.samp.outside[id]
	if len(outs) == 0 {
		return nil
	}
	var sum int
	for _, o := range outs {
		sum += int(o)
	}
	mean := core.Milli(sum / len(outs))
	sorted := slices.Sorted(slices.Values(outs))
	p90 := sorted[(len(sorted)*9+9)/10-1]
	d.logf("quiet %s: outside lease %d milli-cores on average, p90 %d, over %d seconds of its hold", id, mean, p90, len(outs))
	if mean < 1000 {
		return nil
	}
	return []string{fmt.Sprintf("quiet disturbed by work outside lease: %s of %d cores busy on average while it held the machine (p90 %s); lease does not stop what it did not start", cores(mean), d.samp.cpu.Cores, cores(p90))}
}

// cores is m in cores, to a tenth: "2.3".
func cores(m core.Milli) string { return fmt.Sprintf("%.1f", float64(m)/1000) }

// maxWorks is how many work keys work.json keeps: the most recently run.
// A key is a program and its first argument, so a machine meets tens in
// a week (inferred); 500 keeps months of them and bounds the file, which
// each run's end rewrites, near 256 KB at the longest key.
const maxWorks = 500

// workBook is what each run used, by work key: <root>/work.json, one JSON
// object whose members run from the least recently run key to the most.
type workBook struct {
	keys []string // least recently run first
	use  map[string]core.Milli
}

// learnt records a run's use under its key, now the most recently run,
// and drops the least recently run keys past maxWorks.
func (b *workBook) learnt(work string, m core.Milli) {
	if _, known := b.use[work]; known {
		b.keys = slices.DeleteFunc(b.keys, func(k string) bool { return k == work })
	}
	b.keys = append(b.keys, work)
	b.use[work] = m
	for len(b.keys) > maxWorks {
		delete(b.use, b.keys[0])
		b.keys = b.keys[1:]
	}
}

// encode writes the book as one JSON object in its keys' order, which a
// map would lose.
func (b *workBook) encode() ([]byte, error) {
	var out bytes.Buffer
	out.WriteString("{")
	for i, k := range b.keys {
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteString(",")
		}
		fmt.Fprintf(&out, "\n  %s: %d", key, b.use[k])
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}

// decodeWorkBook reads work.json's members in their order.
func decodeWorkBook(data []byte) (*workBook, error) {
	b := &workBook{use: map[string]core.Milli{}}
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var m core.Milli
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		b.learnt(t.(string), m)
	}
	return b, nil
}

func (d *Daemon) workPath() string { return filepath.Join(string(d.root), "work.json") }

// works reads work.json once; a file that does not parse is started over.
func (d *Daemon) works() *workBook {
	if d.work != nil {
		return d.work
	}
	d.work = &workBook{use: map[string]core.Milli{}}
	data, err := os.ReadFile(d.workPath())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.logf("work.json: %v", err)
		}
		return d.work
	}
	b, err := decodeWorkBook(data)
	if err != nil {
		d.logf("work.json: %v; learning again", err)
		return d.work
	}
	d.work = b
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
	book.learnt(work, p90)
	b, err := book.encode()
	if err == nil {
		tmp := d.workPath() + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, d.workPath())
		}
	}
	if err != nil {
		d.logf("work.json: %v", err)
	}
	d.logf("learned: %s uses %d milli-cores (p90 of %d seconds)", work, p90, len(uses))
}
