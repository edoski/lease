// Package owner is lease-owner/1 (docs/design.md §5.3): the stdio JSON-RPC
// between the daemon and an owner source, its child. One JSON object per
// line each way. Requests carry an id that the response echoes; `changed`,
// the source's hint, carries none.
package owner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/edoski/lease/core"
)

const Protocol = "lease-owner/1"

// The methods: three the daemon asks, and the source's hint.
const (
	MethodInitialize = "initialize"
	MethodPhase      = "phase"
	MethodAncestors  = "ancestors"
	MethodChanged    = "changed"
)

// Request is a daemon-to-source message.
type Request struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers one Request.
type Response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Incoming is one line a source sends the daemon: a Response, or, with a
// Method and no id, a Notification.
type Incoming struct {
	Response
	Method string `json:"method,omitempty"`
}

type Error struct {
	Message string `json:"message"`
}

// Notification is the source's unrequested hint.
type Notification struct {
	Method string `json:"method"`
	Params any    `json:"params"`
}

type InitializeParams struct {
	Protocol string `json:"protocol"`
}

type InitializeResult struct {
	Protocol string   `json:"protocol"`
	Schemes  []string `json:"schemes"`
}

type PhaseParams struct {
	Owners []string `json:"owners"`
	Fresh  bool     `json:"fresh"`
}

// PhaseAnswer is one owner's answer. Phase is "active", "ended" or
// "unknown". Fresh: read from the platform's durable record for this request.
// Absent, with "unknown": the record was read and holds no such owner, or
// the owner is not of a form the source records; never set for a record the
// source could not read. The daemon ends such an owner once its leases have
// sat unused for UnansweredIdle (docs/design.md §5.3); added within
// lease-owner/1, which a source that never sets it still speaks.
type PhaseAnswer struct {
	Owner  string `json:"owner"`
	Phase  string `json:"phase"`
	Fresh  bool   `json:"fresh"`
	Why    string `json:"why"`
	Absent bool   `json:"absent,omitempty"`
}

type AncestorsParams struct {
	Owner string `json:"owner"`
}

type ChangedParams struct {
	Owners []string `json:"owners"`
}

// Answers turns one `phase` result into the core's input for batch b. An
// owner the source left out stays out of Got, which the core reads as
// unknown; one it could not parse is dropped the same way.
func Answers(b uint64, got []PhaseAnswer) core.Answers {
	in := core.Answers{Batch: b, Got: map[core.OwnerURI]core.Answer{}}
	for _, a := range got {
		o, err := core.ParseOwner(a.Owner)
		if err != nil {
			continue
		}
		ans := core.Answer{Fresh: a.Fresh, Batch: b, Why: a.Why}
		switch a.Phase {
		case "active":
			ans.Known, ans.Phase = true, core.Active
		case "ended":
			ans.Known, ans.Phase = true, core.Ended
		}
		in.Got[o] = ans
	}
	return in
}

// Source is what an owner source implements.
type Source interface {
	Schemes() []string
	Phase(PhaseParams) []PhaseAnswer
	Ancestors(owner string) ([]string, error)
}

// Conn is the source's side of one daemon connection.
type Conn struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func NewConn(w io.Writer) *Conn { return &Conn{enc: json.NewEncoder(w)} }

func (c *Conn) send(v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enc.Encode(v)
}

// Changed sends the `changed` hint.
func (c *Conn) Changed(owners []string) error {
	return c.send(Notification{Method: MethodChanged, Params: ChangedParams{Owners: owners}})
}

// Serve answers requests from r in order until r ends.
func (c *Conn) Serve(r io.Reader, s Source) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			if err := c.send(Response{Error: &Error{"bad request: " + err.Error()}}); err != nil {
				return err
			}
			continue
		}
		if err := c.send(handle(req, s)); err != nil {
			return err
		}
	}
	return sc.Err()
}

func handle(req Request, s Source) Response {
	res := Response{ID: req.ID}
	fail := func(f string, a ...any) Response {
		res.Error = &Error{fmt.Sprintf(f, a...)}
		return res
	}
	var result any
	switch req.Method {
	case MethodInitialize:
		var p InitializeParams
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Protocol != Protocol {
			return fail("protocol %q not served; this source serves %s", p.Protocol, Protocol)
		}
		result = InitializeResult{Protocol: Protocol, Schemes: s.Schemes()}
	case MethodPhase:
		var p PhaseParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail("bad phase params: %v", err)
		}
		result = s.Phase(p)
	case MethodAncestors:
		var p AncestorsParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail("bad ancestors params: %v", err)
		}
		anc, err := s.Ancestors(p.Owner)
		if err != nil {
			return fail("%v", err)
		}
		if anc == nil {
			anc = []string{}
		}
		result = anc
	default:
		return fail("unknown method %q", req.Method)
	}
	res.Result, _ = json.Marshal(result) // strings, bools and lists of them: it cannot fail
	return res
}
