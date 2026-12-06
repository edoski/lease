// Package place decides where a `lease run --place` runs: here, or on a peer
// machine whose lease the CLI reaches over ssh (docs/placement.md). It is a
// prototype behind the flag: pure, so the rule is tested without machines.
package place

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Machine is one machine as placement reads it: what its `lease ls --all`
// says, and the version of each tool the job named.
type Machine struct {
	Name  string
	Err   string // why it could not be read; the rest is then empty
	Cores int
	Load1 float64
	Busy  float64 // the sampler's busy cores; -1 when it printed none
	Avail float64 // GiB available
	Floor float64 // GiB
	Low   bool    // the memory floor holds new work back
	Quiet Quiet
	Tools map[string]string // tool → its version, "" when missing
}

// Quiet is what the machine's quiet queue does to a new plain run.
type Quiet string

const (
	QuietNone     Quiet = ""         // nothing held, nothing draining
	QuietWaiting  Quiet = "waiting"  // queued only: a plain run waits at most one 30 s window
	QuietDraining Quiet = "draining" // the head drains the machine: a plain run waits until it ends
	QuietHeld     Quiet = "held"     // a timing run holds the machine: a plain run waits for its hold
)

// Job is what the command, or its recipe, declares about itself.
type Job struct {
	Stay  string            // why it must run here; "" when it may move
	Tools map[string]string // tool → the version prefix it needs ("9", "24.")
	Cores float64           // its expected busy cores, from work.json; 0 when unknown
	Want  string            // a peer the caller named (--place <peer>): it goes there if that peer fits
}

// Decision is where the job runs and the one line that says why.
type Decision struct {
	Where string
	Moved bool
	Why   string
}

// Margin is how many more free cores a peer must have than here before a
// job moves: about one core-minute of a 30 s move (docs/placement.md), and
// it keeps two near-equal machines from trading jobs on noise.
const Margin = 2.0

// Free is the machine's idle cores: its cores less the larger of its
// 1-minute load and the sampler's busy cores.
func (m Machine) Free() float64 {
	used := m.Load1
	if m.Busy > used {
		used = m.Busy
	}
	return float64(m.Cores) - used
}

// waits is why a new plain run from outside every call's tree would wait
// on m now, or "".
func (m Machine) waits() string {
	switch {
	case m.Low:
		return fmt.Sprintf("memory %.1f GiB below its floor %.1f GiB", m.Avail, m.Floor)
	case m.Quiet == QuietHeld:
		return "a timing run holds it (quiet)"
	case m.Quiet == QuietDraining:
		return "it drains for a timing run (quiet)"
	}
	return ""
}

// unfit is why the job cannot run on peer p, or "".
func unfit(job Job, here, p Machine) string {
	if p.Err != "" {
		return p.Err
	}
	if w := p.waits(); w != "" {
		return w
	}
	for _, t := range slices.Sorted(maps.Keys(job.Tools)) {
		want, have := job.Tools[t], p.Tools[t]
		if have == "" {
			return t + " missing"
		}
		if !strings.HasPrefix(have, want) {
			return fmt.Sprintf("%s %s, not %s (here %s)", t, have, want, here.Tools[t])
		}
	}
	return ""
}

// Decide places job. Here is preferred: a move costs a sync and a stream, so
// a job moves only when here would make it wait, or leave it short of cores
// that a fit peer has by Margin more.
func Decide(job Job, here Machine, peers []Machine) Decision {
	stay := func(why string) Decision { return Decision{Where: here.Name, Why: why} }
	if job.Stay != "" {
		return stay("stays: " + job.Stay)
	}
	if here.Err != "" {
		return stay("stays: here unread (" + here.Err + ")")
	}
	var fit []Machine
	var not []string
	for _, p := range peers {
		if why := unfit(job, here, p); why != "" {
			not = append(not, p.Name+": "+why)
			continue
		}
		fit = append(fit, p)
	}
	besides := ""
	if len(not) > 0 {
		besides = "; not " + strings.Join(not, ", not ")
	}
	if len(fit) == 0 {
		return stay("stays: no peer fits" + besides)
	}
	if job.Want != "" {
		for _, p := range fit {
			if p.Name == job.Want {
				return Decision{Where: p.Name, Moved: true, Why: fmt.Sprintf("asked for (--place %s; %s, here %s)", p.Name, p.loadText(), here.loadText())}
			}
		}
		return stay("stays: " + job.Want + " does not fit" + besides)
	}
	best := fit[0]
	for _, p := range fit[1:] {
		if p.Free() > best.Free() {
			best = p
		}
	}
	if w := here.waits(); w != "" {
		return Decision{Where: best.Name, Moved: true, Why: fmt.Sprintf("here would wait: %s; %s runs it now (%s)%s", w, best.Name, best.loadText(), besides)}
	}
	need := job.Cores
	if need < 1 {
		need = 1
	}
	if here.Free() >= need {
		return stay(fmt.Sprintf("here has %.1f free cores for its %.1f (%s)%s", here.Free(), need, here.loadText(), besides))
	}
	if best.Free()-here.Free() >= Margin {
		return Decision{Where: best.Name, Moved: true, Why: fmt.Sprintf("here has %.1f free cores for its %.1f (%s); %s has %.1f (%s)%s", here.Free(), need, here.loadText(), best.Name, best.Free(), best.loadText(), besides)}
	}
	return stay(fmt.Sprintf("here is short (%.1f free for %.1f) but %s is not %g cores freer (%.1f)%s", here.Free(), need, best.Name, Margin, best.Free(), besides))
}

func (m Machine) loadText() string {
	return fmt.Sprintf("load %.1f/%d", m.Load1, m.Cores)
}

var (
	reCPU   = regexp.MustCompile(`(?m)^cpu: ([0-9.]+)/(\d+) cores busy`)
	reLoad  = regexp.MustCompile(`(?m)^load: ([0-9.]+)/(\d+)`)
	reMem   = regexp.MustCompile(`(?m)^memory: ([0-9.]+) GiB available, floor ([0-9.]+) GiB(; new work)?`)
	reQuiet = regexp.MustCompile(`(?m)^quiet: \S+ (held|waiting)([^\n]*)`)
	reVer   = regexp.MustCompile(`\d+(\.\d+)+`)
)

// Read is a machine as its `lease ls --all` text says. The text is the
// prototype's source; the build reads a structured state op (docs/placement.md).
func Read(name, ls string) Machine {
	m := Machine{Name: name, Busy: -1, Tools: map[string]string{}}
	l := reLoad.FindStringSubmatch(ls)
	if l == nil {
		m.Err = "its lease printed no load"
		return m
	}
	m.Load1, _ = strconv.ParseFloat(l[1], 64)
	m.Cores, _ = strconv.Atoi(l[2])
	if c := reCPU.FindStringSubmatch(ls); c != nil {
		m.Busy, _ = strconv.ParseFloat(c[1], 64)
	}
	if mm := reMem.FindStringSubmatch(ls); mm != nil {
		m.Avail, _ = strconv.ParseFloat(mm[1], 64)
		m.Floor, _ = strconv.ParseFloat(mm[2], 64)
		m.Low = mm[3] != ""
	}
	for _, q := range reQuiet.FindAllStringSubmatch(ls, -1) {
		switch {
		case q[1] == "held":
			m.Quiet = QuietHeld
		case strings.Contains(q[2], "draining") && m.Quiet != QuietHeld:
			m.Quiet = QuietDraining
		case m.Quiet == QuietNone:
			m.Quiet = QuietWaiting
		}
	}
	return m
}

// Version is the first dotted number in a tool's version output: "9.0.2"
// from "ffmpeg version 9.0.2 Copyright…", "24.19.0" from "v24.19.0".
func Version(out string) string {
	return reVer.FindString(out)
}
