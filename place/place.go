// Package place decides where a `lease run` of a command a lease.toml
// declares in [place] runs: here, or on a peer machine whose lease the CLI
// reaches over ssh (docs/placement.md). It is pure: the CLI reads the
// machines, this package weighs them.
package place

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
)

// State is one machine as its daemon reads it now (wire.OpMachine).
type State struct {
	Cores int     `json:"cores"`
	Load1 float64 `json:"load1"`
	Busy  float64 `json:"busy"`      // the sampler's busy cores over its last second; -1 when it read none
	Avail float64 `json:"avail_gib"` // available memory, GiB
	Floor float64 `json:"floor_gib"` // the memory floor, GiB; 0 for none
	Low   bool    `json:"low"`       // the floor holds new work back
	Quiet Quiet   `json:"quiet,omitempty"`
}

// Quiet is what the machine's quiet queue does to a new plain run (design §4.4).
type Quiet string

const (
	QuietNone     Quiet = ""         // nothing held, nothing queued
	QuietWaiting  Quiet = "waiting"  // queued only: a plain run waits at most the head's 30 s window
	QuietDraining Quiet = "draining" // the head drains the machine: a plain run waits until it ends
	QuietHeld     Quiet = "held"     // a timing run holds the machine: a plain run waits for its hold
)

// Machine is one machine as placement weighs it: its state, the version
// of each tool the job named, and the job's past runs there.
type Machine struct {
	State
	Name  string
	Err   string            // why it could not be read; the rest is then empty
	Tools map[string]string // tool → its version, "" when missing
	Runs  []Run             // the entry's past runs there
}

// Run is one past run of a place entry on a machine: how long it ran, and
// the machine's 1-minute load per core when it opened.
type Run struct {
	Ran  float64 `json:"ran"`
	Load float64 `json:"load"`
}

// Job is a run as its place entry declares it.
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

const (
	// Margin is how many more free cores a peer must have than here before
	// a job moves on free cores alone: it keeps two near-equal machines from
	// trading jobs on noise.
	Margin = 2.0
	// MoveCost is a move's own time in seconds: deciding, syncing a warm
	// checkout and its dependencies, and fetching (docs/placement.md).
	MoveCost = 5.0
	// Gain is the share of here's predicted time a peer must save, beyond
	// MoveCost, for a job to move on its history.
	Gain = 0.1
	// Seen is how many past runs near a load a prediction needs.
	Seen = 3
	// Near is how far, in load per core, a past run's load may be from now
	// and still predict this run.
	Near = 0.25
	// Heavy is the busy cores, by work.json, from which a job is heavy: it
	// goes to a fit peer with room for it, freeing here for the work that
	// must stay (Edo, 11 Dec).
	Heavy = 2.0
)

// Free is the machine's idle cores: its cores less the larger of its
// 1-minute load and the sampler's busy cores.
func (m State) Free() float64 {
	return float64(m.Cores) - math.Max(m.Load1, m.Busy)
}

// Waits is why a new plain run from outside every call's tree would wait
// on m now, or "".
func (m State) Waits() string {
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

// Predict is how long the job would run on m now: the median of its past
// runs there whose load per core was within Near of m's now; false with
// fewer than Seen of them.
func (m Machine) Predict() (float64, bool) {
	if m.Cores == 0 {
		return 0, false
	}
	now := m.Load1 / float64(m.Cores)
	var near []float64
	for _, r := range m.Runs {
		if math.Abs(r.Load-now) <= Near {
			near = append(near, r.Ran)
		}
	}
	if len(near) < Seen {
		return 0, false
	}
	slices.Sort(near)
	if n := len(near); n%2 == 0 {
		return (near[n/2-1] + near[n/2]) / 2, true
	}
	return near[len(near)/2], true
}

// unfit is why the job cannot run on peer p, or "".
func unfit(job Job, here, p Machine) string {
	if p.Err != "" {
		return p.Err
	}
	if w := p.Waits(); w != "" {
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

// Decide places job (docs/placement.md, the rule). A heavy job goes to a
// fit peer that has its cores free. Otherwise here is preferred: a move
// costs a sync and a stream, and a calm Mac runs a suite faster than OVH.
// A job moves when here would make it wait, when its history predicts a
// fit peer finishes it sooner, or, with too little history, when here is
// short of its cores and a fit peer has Margin more free.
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
	move := func(p Machine, why string) Decision {
		return Decision{Where: p.Name, Moved: true, Why: why + besides}
	}
	if job.Want != "" {
		for _, p := range fit {
			if p.Name == job.Want {
				return move(p, fmt.Sprintf("asked for (--place %s; %s, here %s)", p.Name, p.loadText(), here.loadText()))
			}
		}
		return stay("stays: " + job.Want + " does not fit" + besides)
	}
	if len(fit) == 0 {
		return stay("stays: no peer fits" + besides)
	}
	best := fit[0]
	for _, p := range fit[1:] {
		if p.Free() > best.Free() {
			best = p
		}
	}
	if w := here.Waits(); w != "" {
		return move(best, fmt.Sprintf("here would wait: %s; %s runs it now (%s)", w, best.Name, best.loadText()))
	}
	if job.Cores >= Heavy {
		if best.Free() >= job.Cores {
			return move(best, fmt.Sprintf("heavy: its runs use %.1f cores, and %s has %s (%s; here %s)", job.Cores, best.Name, best.freeText(), best.loadText(), here.loadText()))
		}
	}
	if th, ok := here.Predict(); ok {
		fastest, tf := -1, 0.0
		for i, p := range fit {
			if t, ok := p.Predict(); ok && (fastest < 0 || t < tf) {
				fastest, tf = i, t
			}
		}
		if fastest >= 0 {
			p := fit[fastest]
			why := fmt.Sprintf("its runs predict %.0fs here at %s, %.0fs on %s at %s", th, here.loadText(), tf, p.Name, p.loadText())
			if tf+MoveCost < th*(1-Gain) {
				return move(p, why)
			}
			return stay(why + besides)
		}
	}
	need := math.Max(job.Cores, 1)
	if here.Free() >= need {
		return stay(fmt.Sprintf("here has %s for its %.1f (%s)%s", here.freeText(), need, here.loadText(), besides))
	}
	if best.Free()-here.Free() >= Margin {
		return move(best, fmt.Sprintf("here has %s for its %.1f (%s); %s has %s (%s)", here.freeText(), need, here.loadText(), best.Name, best.freeText(), best.loadText()))
	}
	return stay(fmt.Sprintf("here has %s for its %.1f, but %s is not %g cores freer (%s)%s", here.freeText(), need, best.Name, Margin, best.freeText(), besides))
}

// freeText is Free as an agent reads it: "7.8 free cores", or "no free
// core (6.1 over)" on a machine whose load passes its cores.
func (m State) freeText() string {
	if f := m.Free(); f < 0 {
		return fmt.Sprintf("no free core (%.1f over)", -f)
	}
	return fmt.Sprintf("%.1f free cores", m.Free())
}

func (m State) loadText() string {
	return fmt.Sprintf("load %.1f/%d", m.Load1, m.Cores)
}

// Summary is a peer in one line, as `lease ls --all` prints it.
func (m Machine) Summary() string {
	if m.Err != "" {
		return "peer " + m.Name + ": " + m.Err
	}
	s := fmt.Sprintf("peer %s: %s", m.Name, m.loadText())
	if m.Busy >= 0 {
		s += fmt.Sprintf(", cpu %.1f/%d cores busy", m.Busy, m.Cores)
	}
	if m.Floor > 0 {
		s += fmt.Sprintf(", memory %.1f GiB available, floor %.1f GiB", m.Avail, m.Floor)
	}
	if w := m.Waits(); w != "" {
		s += "; plain runs wait there: " + w
	} else if m.Quiet == QuietWaiting {
		s += "; a timing run waits there"
	}
	return s
}

var reVer = regexp.MustCompile(`\d+(\.\d+)+`)

// Version is the first dotted number in a tool's version output: "9.0.2"
// from "ffmpeg version 9.0.2 Copyright…", "24.19.0" from "v24.19.0".
func Version(out string) string {
	return reVer.FindString(out)
}
