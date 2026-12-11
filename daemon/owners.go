package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/owner"
)

// owners asks owner sources (§5.3). A source whose scheme machine config's
// [owner] acting does not list runs in shadow mode: its answers are
// appended to <root>/shadow.jsonl with the leases each owner has, and the
// core reads those owners as unknown, which keeps everything (L8, L9).
type owners struct {
	d      *Daemon
	srcs   []*source
	shadow *os.File
	mu     sync.Mutex
	last   map[string][]string // each scheme's owners the last batch asked, under mu
}

type source struct {
	path    string
	mu      sync.Mutex
	stdin   io.WriteCloser
	next    uint64
	waiting map[uint64]chan response
	schemes []string
	ready   chan struct{} // closed once this run has answered initialize, or has died
	dead    bool          // no process runs: never started, or exited
}

// response is one source's answer to a request.
type response struct {
	result json.RawMessage
	err    *owner.Error
}

const sourceWait = 5 * time.Second // one RPC's bound

// UnansweredIdle is how long every lease of an owner no source can answer
// must sit unused, with no call of its owner open, before the daemon reads
// the owner ended (docs/design.md §5.3): the one bound on a lease's life
// that is not an operation's, set from the history of 5 to 11 Dec, where
// no owner came back to its leases after more than 49.1 h and no owner no
// source answers after more than 9.3 h.
const UnansweredIdle = 72 * time.Hour

func startOwners(d *Daemon) *owners {
	o := &owners{d: d}
	for _, p := range d.cfg.Owner.Sources {
		s := newSource(p)
		o.srcs = append(o.srcs, s)
		s.up(d)
	}
	return o
}

func newSource(path string) *source {
	return &source{path: path, waiting: map[uint64]chan response{}, dead: true}
}

// up starts the source if no process of it runs, and returns its run's
// ready channel. The daemon starts every source; after that, a batch that
// needs a source that died is the event that starts it again (no timer).
func (s *source) up(d *Daemon) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		s.dead, s.stdin, s.schemes = false, nil, nil
		s.ready = make(chan struct{})
		go s.run(d, s.ready)
	}
	return s.ready
}

func (s *source) run(d *Daemon, ready chan struct{}) {
	var once sync.Once
	markReady := func() { once.Do(func() { close(ready) }) }
	defer func() {
		s.mu.Lock()
		s.dead = true
		for id, ch := range s.waiting {
			close(ch)
			delete(s.waiting, id)
		}
		s.mu.Unlock()
		markReady()
	}()
	cmd := exec.Command(s.path)
	cmd.Stderr = d.errw
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		d.logf("owner source %s: %v", s.path, err)
		return
	}
	s.mu.Lock()
	s.stdin = stdin
	s.mu.Unlock()
	go func() {
		res, err := s.call(owner.MethodInitialize, owner.InitializeParams{Protocol: owner.Protocol})
		var init owner.InitializeResult
		if err == nil {
			err = json.Unmarshal(res, &init)
		}
		if err != nil || init.Protocol != owner.Protocol {
			d.logf("owner source %s: initialize: %v %q", s.path, err, init.Protocol)
			stdin.Close()
			return
		}
		s.mu.Lock()
		if s.ready == ready { // still this run
			s.schemes = init.Schemes
		}
		s.mu.Unlock()
		markReady()
	}()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var m owner.Incoming
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Method != "" { // a notification; ids start at 1, so a response always has one
			if m.Method == owner.MethodChanged {
				d.post(func() { d.deliver(core.Hint{}) })
			}
			continue
		}
		s.mu.Lock()
		ch := s.waiting[m.ID]
		delete(s.waiting, m.ID)
		s.mu.Unlock()
		if ch != nil {
			ch <- response{result: m.Result, err: m.Error}
		}
	}
	cmd.Wait()
}

// call sends one request and waits, bounded, for its response.
func (s *source) call(method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	if s.dead || s.stdin == nil {
		s.mu.Unlock()
		return nil, errors.New("source is down")
	}
	s.next++
	id := s.next
	ch := make(chan response, 1)
	s.waiting[id] = ch
	p, _ := json.Marshal(params) // the owner package's params types: it cannot fail
	b, _ := json.Marshal(owner.Request{ID: id, Method: method, Params: p})
	_, err := s.stdin.Write(append(b, '\n'))
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, errors.New("source exited")
		}
		if r.err != nil {
			return nil, errors.New(r.err.Message)
		}
		return r.result, nil
	case <-time.After(sourceWait):
		s.mu.Lock()
		delete(s.waiting, id)
		s.mu.Unlock()
		return nil, errors.New("no answer within its bound")
	}
}

// of is the source serving scheme, once it has said so.
func (o *owners) of(scheme string) *source {
	for _, s := range o.srcs {
		select {
		case <-s.up(o.d):
		case <-time.After(sourceWait):
			continue
		}
		s.mu.Lock()
		ok := !s.dead && slices.Contains(s.schemes, scheme)
		s.mu.Unlock()
		if ok {
			return s
		}
	}
	return nil
}

// unanswered says why no configured source can ever answer for scheme:
// every source is up and none serves it. "" when one does, when a source is
// not up to say, when none is configured, and for a call's own owners,
// which the core ends with their call.
func (o *owners) unanswered(scheme string) string {
	if len(o.srcs) == 0 || scheme == "call" {
		return ""
	}
	for _, s := range o.srcs {
		select {
		case <-s.up(o.d):
		case <-time.After(sourceWait):
			return ""
		}
		s.mu.Lock()
		dead, serves := s.dead, slices.Contains(s.schemes, scheme)
		s.mu.Unlock()
		if dead || serves {
			return ""
		}
	}
	return fmt.Sprintf("no owner source serves %q", scheme)
}

// unansweredLeases are the leases of byOwner whose owner no source can
// answer: its scheme has none, or its source read its record and has no
// such owner. Off the loop: it asks the sources.
func (o *owners) unansweredLeases(byOwner map[string][]view.Unanswered) []view.Unanswered {
	byScheme := map[string][]string{}
	for ow := range byOwner {
		if u, err := core.ParseOwner(ow); err == nil {
			byScheme[u.Scheme()] = append(byScheme[u.Scheme()], ow)
		}
	}
	why := map[string]string{}
	for scheme, list := range byScheme {
		if w := o.unanswered(scheme); w != "" {
			for _, ow := range list {
				why[ow] = w
			}
			continue
		}
		answers, err := o.phase(scheme, o.withLast(scheme, list), false)
		if err != nil {
			continue
		}
		for _, an := range answers {
			if an.Absent && an.Phase == "unknown" {
				why[an.Owner] = an.Why
			}
		}
	}
	var out []view.Unanswered
	for _, ow := range slices.Sorted(maps.Keys(why)) {
		for _, u := range byOwner[ow] {
			u.Why = why[ow]
			out = append(out, u)
		}
	}
	slices.SortStableFunc(out, func(a, b view.Unanswered) int { return strings.Compare(string(a.Lease), string(b.Lease)) })
	return out
}

// served is the first [owner] from template whose scheme a source serves,
// such as t3:thread/$T3CODE_THREAD_ID; "" if none.
func (o *owners) served() string {
	for _, f := range o.d.cfg.Owner.From {
		if scheme, _, ok := strings.Cut(f, ":"); ok && !strings.HasPrefix(scheme, "$") && o.unanswered(scheme) == "" {
			return f
		}
	}
	return ""
}

// unused are the owners every lease of which has sat unused UnansweredIdle,
// held by no call and no other owner, with no call of theirs open and no
// other owner's lease held: what the daemon may read ended once no source
// can answer for them.
func unused(st *core.State, now time.Time) map[core.OwnerURI]bool {
	cut := core.Instant(now.Add(-UnansweredIdle).UnixMicro())
	out := map[core.OwnerURI]bool{}
	busy := map[core.OwnerURI]bool{}
	for _, c := range st.Calls {
		busy[c.Owner] = true
	}
	for _, l := range st.Leases {
		if l.LastUse > cut {
			busy[l.Owner] = true
		}
		for h := range l.Holds {
			switch h := h.(type) {
			case core.HeldByCall:
				busy[l.Owner] = true
			case core.HeldByOwner:
				busy[l.Owner], busy[h.URI] = true, true
			case core.HeldByLease: // a lease's own need, used when it is
			}
		}
		out[l.Owner] = true
	}
	for ow := range busy {
		delete(out, ow)
	}
	return out
}

// ask sends one owner batch. Acting sources' answers go to the core; a
// shadow source's are journaled and the core gets none of them. An owner no
// source can answer, by its scheme or by its source's absent, is read
// ended once unused holds it, where the machine acts on some scheme: the
// core sheds its leases, and deletes them on a second read in a later
// batch (I5). The core's batch is answered exactly once, off the command
// path (§5.3).
func (o *owners) ask(a core.AskOwners) {
	st := o.d.exe.State()
	idle := unused(st, o.d.clock())
	held := map[core.OwnerURI][]string{}
	for _, l := range st.Leases {
		held[l.Owner] = append(held[l.Owner], string(l.ID))
		for h := range l.Holds {
			if ho, ok := h.(core.HeldByOwner); ok {
				held[ho.URI] = append(held[ho.URI], "held:"+string(l.ID))
			}
		}
	}
	o.d.offLoop(func() func() { // the idle exit waits for the batch; each source's answer is bounded
		got := map[core.OwnerURI]core.Answer{}
		byScheme := map[string][]string{}
		for _, ow := range a.Owners {
			byScheme[ow.Scheme()] = append(byScheme[ow.Scheme()], ow.String())
		}
		gone := map[string]string{} // owners no source can answer, and why
		for scheme, list := range byScheme {
			if why := o.unanswered(scheme); why != "" {
				for _, ow := range list {
					gone[ow] = why
				}
				continue
			}
			answers, err := o.batchPhase(scheme, list, a.Fresh)
			if err != nil {
				o.d.logf("owner source for %s: phase: %v", scheme, err)
				continue
			}
			if !o.d.cfg.Acts(scheme) {
				o.journal(a.Batch, answers, held)
				continue
			}
			for _, an := range answers {
				if an.Absent && an.Phase == "unknown" {
					gone[an.Owner] = an.Why
				}
			}
			for ow, an := range owner.Answers(a.Batch, answers).Got {
				got[ow] = an
			}
		}
		if len(o.d.cfg.Owner.Acting) > 0 {
			for s, why := range gone {
				if ow, err := core.ParseOwner(s); err == nil && idle[ow] {
					got[ow] = core.Answer{Known: true, Phase: core.Ended, Fresh: true, Batch: a.Batch,
						Why: fmt.Sprintf("%s, and its leases sat unused %s", why, UnansweredIdle)}
				}
			}
		}
		return func() { o.d.deliver(core.Answers{Batch: a.Batch, Got: got}) }
	})
}

// phase asks scheme's source for the phases of list, and keeps only the
// answers for owners in list: a source speaks for what it was asked.
// batchPhase is phase for an owner batch, which asks every owner the core
// tracks: a source watches the owners of the last request it answered for
// a change to hint, so a read outside a batch (doctor's) asks them too.
func (o *owners) batchPhase(scheme string, list []string, fresh bool) ([]owner.PhaseAnswer, error) {
	o.mu.Lock()
	if o.last == nil {
		o.last = map[string][]string{}
	}
	o.last[scheme] = slices.Clone(list)
	o.mu.Unlock()
	return o.phase(scheme, list, fresh)
}

// withLast is list with the owners the last batch asked of scheme, so a
// read outside a batch leaves the source watching what the batch did.
func (o *owners) withLast(scheme string, list []string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := slices.Clone(list)
	for _, ow := range o.last[scheme] {
		if !slices.Contains(out, ow) {
			out = append(out, ow)
		}
	}
	return out
}

func (o *owners) phase(scheme string, list []string, fresh bool) ([]owner.PhaseAnswer, error) {
	s := o.of(scheme)
	if s == nil {
		return nil, fmt.Errorf("no owner source for %s", scheme)
	}
	res, err := s.call(owner.MethodPhase, owner.PhaseParams{Owners: list, Fresh: fresh})
	if err != nil {
		return nil, err
	}
	var answers []owner.PhaseAnswer
	if err := json.Unmarshal(res, &answers); err != nil {
		return nil, err
	}
	asked := map[string]bool{}
	for _, ow := range list {
		asked[ow] = true
	}
	return slices.DeleteFunc(answers, func(a owner.PhaseAnswer) bool { return !asked[a.Owner] }), nil
}

// journal appends a shadow batch: each owner's answer and its leases.
func (o *owners) journal(batch uint64, answers []owner.PhaseAnswer, held map[core.OwnerURI][]string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.shadow == nil {
		f, err := os.OpenFile(filepath.Join(string(o.d.root), "shadow.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		o.shadow = f
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	for _, an := range answers {
		uri, _ := core.ParseOwner(an.Owner)
		b, _ := json.Marshal(map[string]any{"at": at, "batch": batch, "owner": an.Owner, "phase": an.Phase,
			"fresh": an.Fresh, "why": an.Why, "leases": held[uri]})
		o.shadow.Write(append(b, '\n'))
	}
}

// ancestors asks owner's source for its ancestors, parent first.
func (o *owners) ancestors(ow core.OwnerURI) ([]core.OwnerURI, error) {
	s := o.of(ow.Scheme())
	if s == nil {
		return nil, fmt.Errorf("no owner source for %s", ow.Scheme())
	}
	res, err := s.call(owner.MethodAncestors, owner.AncestorsParams{Owner: ow.String()})
	if err != nil {
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(res, &list); err != nil {
		return nil, err
	}
	var out []core.OwnerURI
	for _, x := range list {
		if u, err := core.ParseOwner(x); err == nil {
			out = append(out, u)
		}
	}
	return out, nil
}

// close ends every source: its stdin closes, and it exits.
func (o *owners) close() {
	for _, s := range o.srcs {
		s.mu.Lock()
		if s.stdin != nil {
			s.stdin.Close()
		}
		s.mu.Unlock()
	}
	if o.shadow != nil {
		o.shadow.Close()
	}
}
