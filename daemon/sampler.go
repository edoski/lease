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
// Every run's CPU and memory use is recorded (§4.4, I21). No OS event says
// what a call used, so while any call is open, and only then, the sampler
// reads the machine's CPU and each running call's tree once a second. At
// a call's end the 90th percentile of its per-second CPU use is written
// to <root>/work.json, and the most memory its tree held at once to
// <root>/memory.json, under the run's work key (core.Call.Work): the
// command's program, as PATH finds it, and its first argument. A quiet
// hold's reserve admits by the first (I18), and every new run from
// outside a running tree by the second (I21). Each reading of the
// machine's memory carries what each running tree holds then.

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
	peaks map[core.CallID]core.Bytes    // the most memory each tracked run's tree held at once
	held  map[core.CallID]core.Bytes    // what each running tree held at the last reading: core.Reading.Used
	works map[core.CallID]string        // each tracked run's work key, kept past its call's end for learn
	// own is the CPU time of each process of the held quiet call's tree
	// and leases at the last reading, by handle; ownOf is that call.
	own    map[core.ProcHandle]time.Duration
	ownOf  core.CallID
	beside map[core.CallID][]core.Milli // each interval of a quiet call's hold after its first: the machine's busy beyond its own tree and leases
	spare  map[core.CallID]core.Milli   // what each hold left to other work (core.Spare): 0 for the whole machine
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
		d.learn(s.works[id], s.uses[id], s.peaks[id])
		delete(s.uses, id)
		delete(s.works, id)
		delete(s.peaks, id)
	}
	for id := range s.beside {
		if st.Calls[id] == nil {
			delete(s.beside, id)
			delete(s.spare, id)
		}
	}
	switch open := len(st.Calls) > 0; {
	case open && !s.on:
		s.on, s.gen = true, s.gen+1
		s.at, s.cpu, s.trees, s.own = time.Time{}, platform.CPUTimes{}, map[core.CallID]time.Duration{}, nil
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
	var held core.CallID // holding quiet: its own tree and leases are read by process
	for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
		if _, ok := st.Calls[id].Admission.(core.QuietHeld); ok {
			held = id
			if s.spare == nil {
				s.spare = map[core.CallID]core.Milli{}
			}
			s.spare[id] = core.Spare(st, st.Calls[id])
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
	var ownCalls []core.CallID
	var ownKeys []core.Key
	if held != "" {
		for _, id := range slices.Sorted(maps.Keys(st.Calls)) {
			if core.InTree(st, st.Calls[id], held) {
				ownCalls = append(ownCalls, id)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(st.Leases)) {
			if l := st.Leases[id]; core.LeaseInTree(st, l, held) {
				ownKeys = append(ownKeys, l.Key)
			}
		}
	}
	go func() {
		now := d.clock()
		mem, merr := d.p.Memory()
		cpu, err := d.p.CPU()
		var used map[core.CallID]platform.Use
		if err == nil && len(all) > 0 {
			used, err = d.p.CallUse(all)
		}
		var own map[core.ProcHandle]time.Duration
		if err == nil && held != "" {
			own, err = d.p.ProcCPU(ownCalls, ownKeys)
		}
		d.post(func() {
			if !s.on || gen != s.gen {
				return
			}
			if err == nil {
				s.held = treeMem(trees, used)
				for id, b := range s.held {
					if _, tracked := s.uses[id]; tracked {
						s.peaks[id] = max(s.peaks[id], b)
					}
				}
			}
			d.memory(mem, merr) // a call waiting on memory is let in by the reading that ends the hold (I21)
			s.last = view.CPU{} // a tick that reads no interval leaves no reading
			if err != nil {
				d.logf("sample: %v", err)
				s.at, s.own = time.Time{}, nil // the next reading only sets a base: no interval spans the gap
			} else {
				d.sampled(now, cpu, trees, used, held, own)
			}
			s.timer = time.AfterFunc(sampleEvery, func() { d.post(func() { d.tick(gen) }) })
		})
	}()
}

// treeMem is what each running tree's calls hold, by the call at its root.
func treeMem(trees map[core.CallID][]core.CallID, used map[core.CallID]platform.Use) map[core.CallID]core.Bytes {
	out := make(map[core.CallID]core.Bytes, len(trees))
	for id, members := range trees {
		for _, c := range members {
			out[id] += used[c].Mem
		}
	}
	return out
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
		d.deliver(core.Memory{Now: d.now(), Reading: core.Reading{Cores: d.p.Load().Cores, Used: d.samp.held}})
		return
	}
	floor, _ := d.cfg.Floor(m.Total) // checked when the config loaded
	d.deliver(core.Memory{Now: d.now(), Reading: core.Reading{Avail: m.Avail, Floor: floor, Cores: d.p.Load().Cores, Used: d.samp.held}})
}

// sampled turns two readings into the interval's use, by tree, and the
// machine's. The first reading of a run, or of a tree, only sets the base;
// an interval whose counters read backwards (a wrap) is dropped. This is
// where a reading would enter the core if admission ever read the machine;
// today it is only recorded.
func (d *Daemon) sampled(now time.Time, cpu platform.CPUTimes, trees map[core.CallID][]core.CallID, used map[core.CallID]platform.Use, held core.CallID, own map[core.ProcHandle]time.Duration) {
	s := &d.samp
	prev, prevAt, prevTrees := s.cpu, s.at, s.trees
	prevOwn, prevOwnOf := s.own, s.ownOf
	s.cpu, s.at, s.trees = cpu, now, map[core.CallID]time.Duration{}
	s.own, s.ownOf = own, held
	for id, members := range trees {
		for _, c := range members {
			s.trees[id] += used[c].CPU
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
	if held == "" || held != prevOwnOf || prevOwn == nil {
		return // a hold's first reading only sets its base: the interval before it held nothing
	}
	// Each process's own interval: one that exits takes only its last
	// part away, and one that starts brings all of its time, which is all
	// inside the interval.
	var mine time.Duration
	for h, t := range own {
		if before, ok := prevOwn[h]; ok {
			mine += max(0, t-before)
		} else {
			mine += t
		}
	}
	if s.beside == nil {
		s.beside = map[core.CallID][]core.Milli{}
	}
	s.beside[held] = append(s.beside[held], max(0, s.last.Busy-core.Milli(mine*1000/dt)))
}

// besideWarn is a quiet call's line at its end about the other work that
// ran while it held its reserve (I18): work lease did not start, which it
// never stops or slows, lease work a hold does not keep out, such as an
// exec or a leased server, and the runs it let in beside its reserve. It
// can only mark the timing. It warns once that work took a whole core of
// the reserve on average, a core the timing did not have: busy beyond
// what the hold left to others (core.Spare; none for the whole machine).
// It logs every hold's reading. A hold the daemon restarted during reads
// from the restart on.
func (d *Daemon) besideWarn(id core.CallID) []string {
	beside := d.samp.beside[id]
	if len(beside) == 0 {
		return nil
	}
	var sum int
	for _, b := range beside {
		sum += int(b)
	}
	mean := core.Milli(sum / len(beside))
	sorted := slices.Sorted(slices.Values(beside))
	p90 := sorted[(len(sorted)*9+9)/10-1]
	spare := d.samp.spare[id]
	d.logf("quiet %s: other work used %d milli-cores on average, p90 %d, over %d seconds of its hold, which left %d to it", id, mean, p90, len(beside), spare)
	if mean < spare+1000 {
		return nil
	}
	held := "the machine"
	if spare > 0 {
		held = fmt.Sprintf("its reserve of %s", cores(core.Milli(d.samp.cpu.Cores)*1000-spare))
	}
	return []string{fmt.Sprintf("quiet disturbed by other work: %s of %d cores busy on average outside its run and its leases while it held %s (p90 %s); lease stops none of it", cores(mean), d.samp.cpu.Cores, held, cores(p90))}
}

// cores is m in cores, to a tenth: "2.3".
func cores(m core.Milli) string { return fmt.Sprintf("%.1f", float64(m)/1000) }

// maxWorks is how many work keys work.json keeps: the most recently run.
// A key is a program and its first argument, so a machine meets tens in
// a week (inferred); 500 keeps months of them and bounds the file, which
// each run's end rewrites, near 256 KB at the longest key.
const maxWorks = 500

// workBook is what each run used, by work key: <root>/work.json, its CPU,
// or <root>/memory.json, its memory, each one JSON object whose members run
// from the least recently run key to the most.
type workBook[V core.Milli | core.Bytes] struct {
	keys []string // least recently run first
	use  map[string]V
}

// learnt records a run's use under its key, now the most recently run,
// and drops the least recently run keys past maxWorks.
func (b *workBook[V]) learnt(work string, m V) {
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
func (b *workBook[V]) encode() ([]byte, error) {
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

// decodeWorkBook reads a book's members in their order.
func decodeWorkBook[V core.Milli | core.Bytes](data []byte) (*workBook[V], error) {
	b := &workBook[V]{use: map[string]V{}}
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var m V
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		b.learnt(t.(string), m)
	}
	return b, nil
}

// works reads work.json once, and mems memory.json; a file that does not
// parse is started over.
func (d *Daemon) works() *workBook[core.Milli] { return readBook(d, &d.work, "work.json") }
func (d *Daemon) mems() *workBook[core.Bytes]  { return readBook(d, &d.mem, "memory.json") }

func readBook[V core.Milli | core.Bytes](d *Daemon, book **workBook[V], name string) *workBook[V] {
	if *book != nil {
		return *book
	}
	*book = &workBook[V]{use: map[string]V{}}
	data, err := os.ReadFile(filepath.Join(string(d.root), name))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.logf("%s: %v", name, err)
		}
		return *book
	}
	b, err := decodeWorkBook[V](data)
	if err != nil {
		d.logf("%s: %v; learning again", name, err)
		return *book
	}
	*book = b
	return *book
}

// writeBook replaces <root>/<name> with the book, whole.
func writeBook[V core.Milli | core.Bytes](d *Daemon, book *workBook[V], name string) {
	path := filepath.Join(string(d.root), name)
	b, err := book.encode()
	if err == nil {
		tmp := path + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, path)
		}
	}
	if err != nil {
		d.logf("%s: %v", name, err)
	}
}

// learn records the 90th percentile of a finished run's per-second use,
// and the most memory its tree held at once, under its work key. A run
// shorter than one interval teaches nothing.
func (d *Daemon) learn(work string, uses []core.Milli, peak core.Bytes) {
	if work == "" || len(uses) == 0 {
		return
	}
	sorted := slices.Sorted(slices.Values(uses))
	p90 := sorted[(len(sorted)*9+9)/10-1]
	d.works().learnt(work, p90)
	writeBook(d, d.works(), "work.json")
	if peak > 0 {
		d.mems().learnt(work, peak)
		writeBook(d, d.mems(), "memory.json")
	}
	d.logf("learned: %s uses %d milli-cores (p90 of %d seconds), %s at most", work, p90, len(uses), core.GiB(peak))
}
