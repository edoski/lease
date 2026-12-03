package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/edoski/lease/core"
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
}

type source struct {
	path    string
	mu      sync.Mutex
	stdin   io.WriteCloser
	next    int64
	waiting map[int64]chan response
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
	return &source{path: path, waiting: map[int64]chan response{}, dead: true}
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
		res, err := s.call("initialize", owner.InitializeParams{Protocol: "lease-owner/1"})
		var init owner.InitializeResult
		if err == nil {
			err = json.Unmarshal(res, &init)
		}
		if err != nil || init.Protocol != "lease-owner/1" {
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
		var m struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *owner.Error    `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.ID == nil {
			if m.Method == "changed" {
				d.post(func() { d.deliver(core.Hint{}) })
			}
			continue
		}
		s.mu.Lock()
		ch := s.waiting[*m.ID]
		delete(s.waiting, *m.ID)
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
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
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

// ask sends one owner batch. Acting sources' answers go to the core; a
// shadow source's are journaled and the core gets none of them. The core's
// batch is answered exactly once, off the command path (§5.3).
func (o *owners) ask(a core.AskOwners) {
	st := o.d.exe.State()
	held := map[core.OwnerURI][]string{}
	for _, l := range st.Leases {
		held[l.Owner] = append(held[l.Owner], string(l.ID))
		for h := range l.Holds {
			if ho, ok := h.(core.HeldByOwner); ok {
				held[ho.URI] = append(held[ho.URI], "held:"+string(l.ID))
			}
		}
	}
	o.d.batches++ // the idle exit waits for it; each source's answer is bounded
	go func() {
		got := map[core.OwnerURI]core.Answer{}
		byScheme := map[string][]string{}
		for _, ow := range a.Owners {
			byScheme[ow.Scheme()] = append(byScheme[ow.Scheme()], ow.String())
		}
		for scheme, list := range byScheme {
			answers, err := o.phase(scheme, list, a.Fresh)
			if err != nil {
				o.d.logf("owner source for %s: phase: %v", scheme, err)
				continue
			}
			if !o.d.cfg.Acts(scheme) {
				o.journal(a.Batch, answers, held)
				continue
			}
			for ow, an := range owner.Answers(a.Batch, answers).Got {
				got[ow] = an
			}
		}
		o.d.post(func() {
			o.d.batches--
			o.d.deliver(core.Answers{Batch: a.Batch, Got: got})
		})
	}()
}

// phase asks scheme's source for the phases of list, and keeps only the
// answers for owners in list: a source speaks for what it was asked.
func (o *owners) phase(scheme string, list []string, fresh bool) ([]owner.PhaseAnswer, error) {
	s := o.of(scheme)
	if s == nil {
		return nil, fmt.Errorf("no owner source for %s", scheme)
	}
	res, err := s.call("phase", owner.PhaseParams{Owners: list, Fresh: fresh})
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
	res, err := s.call("ancestors", owner.AncestorsParams{Owner: ow.String()})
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
