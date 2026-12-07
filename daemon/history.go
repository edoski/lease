package daemon

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

// History is <root>/history.jsonl: one line for each call that ended and
// each refused get, written on the loop once its reply has gone out
// (design §3, History). The journal keeps only live records, so this is
// the one record of how long calls waited, on what, and what was refused.
// At histMax bytes the file moves to history.jsonl.1, replacing the one
// before, so the two never pass twice histMax. A line that cannot be
// written is logged and dropped: it never fails or holds a request.
var histMax int64 = 8 << 20

// histLine is one line of the history. Times are in seconds.
type histLine struct {
	At        string             `json:"at"`
	Op        string             `json:"op"` // run, exec or get
	Call      core.CallID        `json:"call,omitempty"`
	Owner     string             `json:"owner,omitempty"`
	Work      string             `json:"work,omitempty"`  // a run's command head; a get's target
	Place     string             `json:"place,omitempty"` // a run's lease.toml [place] entry
	From      string             `json:"from,omitempty"`  // the machine that placed the run here
	Load      float64            `json:"load,omitempty"`  // a run's: the machine's 1-minute load per core as it opened
	Quiet     bool               `json:"quiet"`
	Outcome   string             `json:"outcome"` // ran, stopped (its CLI ended before it was let in), refused or timeout
	Class     core.Class         `json:"class,omitempty"`
	Cause     string             `json:"cause,omitempty"`
	Waited    float64            `json:"waited"`
	On        map[string]float64 `json:"on,omitempty"` // what held it, each for how long: memory, quiet, lease
	Ran       float64            `json:"ran"`
	Leftovers int                `json:"leftovers"`      // processes still carrying its mark, stopped at its end
	Exit      *int               `json:"exit,omitempty"` // a run's command's exit code, as its CLI ended it
}

// histCall is what the daemon gathers about an open call for its line.
type histCall struct {
	line   histLine
	opened time.Time
	let    time.Time // its open answered: let in, or refused
	rf     *core.Refusal
	maxed  bool                     // rf answered its --max
	gone   time.Time                // its End was reduced
	on     []string                 // what holds it now
	since  time.Time                // when on was last weighed
	waited map[string]time.Duration // what held it, each for how long
}

// histFile is the open history file and its size.
type histFile struct {
	f    *os.File
	size int64
}

func (d *Daemon) histPath() string { return filepath.Join(string(d.root), "history.jsonl") }

// histOpen starts a call's line as its open arrives; a re-attach keeps the
// line its first open started.
func (d *Daemon) histOpen(c *core.Call, r *wire.Request) {
	if d.hist[c.ID] != nil {
		return
	}
	now := d.clock()
	l := histLine{Op: opOf(r), Call: c.ID, Owner: ownerText(c.Owner), Work: c.Work, Quiet: r.Quiet, Place: r.Place, From: r.From}
	if l.Op == "run" {
		if ld := d.p.Load(); ld.Cores > 0 {
			l.Load = math.Round(float64(ld.Load1Milli)/float64(ld.Cores)) / 1000
		}
	}
	d.hist[c.ID] = &histCall{line: l, opened: now, since: now, waited: map[string]time.Duration{}}
}

// opOf is a request's op in its line: run, exec or get.
func opOf(r *wire.Request) string {
	switch {
	case r.Op == wire.OpGet:
		return "get"
	case r.Exec != "":
		return "exec"
	}
	return "run"
}

// histReplied: a call's open was answered. A refused call that never
// opened, or ended in the same reduction, has its line now; any other
// has it at its CallStopped.
func (d *Daemon) histReplied(id core.CallID, rf *core.Refusal, maxed bool) {
	h := d.hist[id]
	if h == nil || !h.let.IsZero() {
		return
	}
	h.let, h.rf, h.maxed = d.clock(), rf, maxed
	if rf != nil && d.exe.State().Calls[id] == nil {
		d.histEnd(id, 0)
	}
}

// histWeigh adds the time since the last reduction to what held each
// waiting call, then reads what holds it now. It runs after every
// reduction, so it sees each change in what holds a call.
func (d *Daemon) histWeigh() {
	st := d.exe.State()
	now := d.clock()
	for id, h := range d.hist {
		for _, on := range h.on {
			h.waited[on] += now.Sub(h.since)
		}
		h.since, h.on = now, nil
		switch c := st.Calls[id]; {
		case c == nil && h.gone.IsZero():
			h.gone = now
		case c != nil && h.let.IsZero():
			h.on = holding(st, c)
		}
	}
}

// holding is what keeps a waiting call from running (§4.4): memory below
// the floor (I21), quiet work (I17 to I20), or an exec's lease not yet
// ready; nil when it does not wait.
func holding(st *core.State, c *core.Call) []string {
	if _, waits := st.CallWaits[c.ID]; !waits {
		return nil
	}
	_, quiet := c.Admission.(core.QuietWaiting)
	switch {
	case c.Exec != "" && slices.Contains(st.Parked, c.ID):
		return []string{"memory"}
	case c.Exec != "":
		return []string{"lease"}
	case quiet && st.Low:
		return []string{"memory", "quiet"}
	case st.Low:
		return []string{"memory"}
	}
	return []string{"quiet"}
}

// histEnd writes an ended call's line.
func (d *Daemon) histEnd(id core.CallID, leftovers int) {
	h := d.hist[id]
	if h == nil {
		return
	}
	delete(d.hist, id)
	now := d.clock()
	for _, on := range h.on {
		h.waited[on] += now.Sub(h.since)
	}
	if h.gone.IsZero() {
		h.gone = now
	}
	l := h.line
	waitEnd := h.let
	if waitEnd.IsZero() {
		waitEnd = h.gone
	}
	l.Waited = secs(waitEnd.Sub(h.opened))
	for on, w := range h.waited {
		if w > 0 {
			if l.On == nil {
				l.On = map[string]float64{}
			}
			l.On[on] = secs(w)
		}
	}
	switch {
	case h.rf != nil:
		l.Outcome, l.Class, l.Cause = refusedOutcome(h.maxed), h.rf.Class, h.rf.Cause
	case h.let.IsZero():
		l.Outcome = "stopped" // its CLI ended before it was let in
	default:
		l.Outcome = "ran"
		l.Ran = secs(h.gone.Sub(h.let))
	}
	l.Leftovers = leftovers
	d.histWrite(l)
}

// histRefused writes the line of a get, or an open the core never saw,
// refused; waited is from its request to the refusal.
func (d *Daemon) histRefused(r *wire.Request, rf *core.Refusal, maxed bool, waited time.Duration) {
	l := histLine{Op: opOf(r), Owner: r.Owner, Work: r.Target, Quiet: r.Quiet, Outcome: refusedOutcome(maxed), Class: rf.Class, Cause: rf.Cause, Waited: secs(waited)}
	if l.Op != "get" {
		l.Work = ""
		if len(r.Work) <= maxWork {
			l.Work = r.Work
		}
	}
	d.histWrite(l)
}

// refusedOutcome: a refusal at the request's --max is its timeout.
func refusedOutcome(maxed bool) string {
	if maxed {
		return "timeout"
	}
	return "refused"
}

// histWrite appends one line, moving the file to history.jsonl.1 first
// when the line would take it past histMax.
func (d *Daemon) histWrite(l histLine) {
	l.At = d.clock().Format(time.RFC3339)
	b, err := json.Marshal(l)
	if err != nil {
		d.logf("history: %v", err)
		return
	}
	b = append(b, '\n')
	path := d.histPath()
	h := &d.histf
	if h.f == nil {
		if err := h.open(path); err != nil {
			d.logf("history: %v", err)
			return
		}
	}
	if h.size > 0 && h.size+int64(len(b)) > histMax {
		h.f.Close()
		h.f = nil
		if err := os.Rename(path, path+".1"); err != nil {
			d.logf("history: %v", err)
			return
		}
		if err := h.open(path); err != nil {
			d.logf("history: %v", err)
			return
		}
	}
	n, err := h.f.Write(b)
	h.size += int64(n)
	if err != nil {
		h.f.Close()
		h.f = nil
		d.logf("history: %v", err)
	}
}

func (h *histFile) open(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	h.f, h.size = f, fi.Size()
	return nil
}

func ownerText(o core.OwnerURI) string {
	if o.IsZero() {
		return ""
	}
	return o.String()
}

// secs is d in seconds, to the millisecond.
func secs(d time.Duration) float64 { return math.Round(d.Seconds()*1000) / 1000 }
