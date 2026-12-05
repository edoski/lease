// Package wire is what the lease CLI and the daemon say over the daemon's
// socket: one JSON object per line each way. A request carries an id that
// every reply to it echoes. lease-client/1 travels on the same socket as
// requests whose op is "api".
package wire

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"

	"github.com/edoski/lease/core"
)

// Ops.
const (
	OpGet    = "get"    // make, resume or hold a lease and wait until ready
	OpStop   = "stop"   // shed a lease now
	OpRm     = "rm"     // delete a lease now
	OpOpen   = "open"   // open (or re-attach) the peer's call: lease run, lease exec
	OpEnd    = "end"    // the peer's call is done; answered once its leftovers are stopped
	OpLs     = "ls"     // list leases
	OpWhy    = "why"    // explain a lease, pid, port or path
	OpLogs   = "logs"   // a lease's step logs
	OpOwns   = "owns"   // the kill guard's lookup: which leased pids belong to whom
	OpAPI    = "api"    // lease-client/1, from a member of a lease
	OpState  = "state"  // the daemon's own view, for the test suite
	OpDoctor = "doctor" // what lease doctor needs from the daemon
)

// Request is one CLI or client request.
type Request struct {
	ID uint64 `json:"id"`
	Op string `json:"op"`

	// get, stop, rm, open
	Owner  string            `json:"owner,omitempty"`   // the caller's owner, from [owner] from
	For    string            `json:"for,omitempty"`     // get: "parent" or "root"
	Target string            `json:"target,omitempty"`  // a recipe, a kind, a lease id or a lease's name
	Params map[string]string `json:"params,omitempty"`  // k=v words
	Args   []string          `json:"args,omitempty"`    // flags passed through as ${args}
	Max    float64           `json:"max,omitempty"`     // --max, seconds; 0 is the default
	Ctx    *Context          `json:"ctx,omitempty"`     // the caller's checkout and toolchain
	InCall bool              `json:"in_call,omitempty"` // get: part of the peer's open call (lease run)

	// open
	Ports    []string `json:"ports,omitempty"`    // --ports NAME,…
	Quiet    bool     `json:"quiet,omitempty"`    // --quiet
	Urgent   string   `json:"urgent,omitempty"`   // --urgent: why a quiet run goes ahead of every quiet run that is not urgent
	Work     string   `json:"work,omitempty"`     // run: the command's program and first argument, the key its CPU use is recorded by
	Exec     string   `json:"exec,omitempty"`     // exec: the lease whose unit runs Argv
	Argv     []string `json:"argv,omitempty"`     // exec: the command; argv[0] absolute
	Admitted string   `json:"admitted,omitempty"` // the call whose TMPDIR the caller carried
	Reattach bool     `json:"reattach,omitempty"` // run: the open was answered before a restart, so the call was let in

	// ls, why, logs, owns
	All  bool   `json:"all,omitempty"`
	What string `json:"what,omitempty"`
	Step string `json:"step,omitempty"`
	Tail int    `json:"tail,omitempty"`
	Grep string `json:"grep,omitempty"`
	Pids []int  `json:"pids,omitempty"`

	// api
	Method string          `json:"method,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// Context is what the CLI read where the agent stands: the checkout's
// lease.toml as the working tree has it, HEAD, and the caller's PATH.
type Context struct {
	Cwd      string            `json:"cwd"`
	Checkout string            `json:"checkout,omitempty"` // the git top level; "" outside a checkout
	Head     string            `json:"head,omitempty"`
	File     string            `json:"file,omitempty"`  // <checkout>/lease.toml when it exists
	Bytes    []byte            `json:"bytes,omitempty"` // its contents
	PATH     string            `json:"path"`
	Home     string            `json:"home"`
	Login    map[string]string `json:"login,omitempty"` // HOME, USER, LOGNAME, SHELL, LANG, LC_ALL, TZ
}

// LoginVars are the caller's variables every step gets, frozen at get (§5.2).
var LoginVars = []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TZ"}

// Reply answers a request. A request may get more than one: an exec's open
// is answered when its command starts and again with Exit when it ends.
type Reply struct {
	ID      uint64        `json:"id"`
	Refusal *core.Refusal `json:"refusal,omitempty"` // the failure; the CLI prints its line (§4.2); lease-client/1's envelope, as Body is (§5.4): a rename is lease-client/2
	Lease   string        `json:"lease,omitempty"`
	Exports [][2]string   `json:"exports,omitempty"`
	Warn    []string      `json:"warn,omitempty"`
	// get: the lease was ready and no start ran; else ReadySeconds is how
	// long it took to become ready
	Reused       bool            `json:"reused,omitempty"`
	ReadySeconds float64         `json:"ready_seconds,omitempty"`
	Load         *core.LoadStamp `json:"load,omitempty"` // get, open, end: the machine's load
	Ports        []uint16        `json:"ports,omitempty"`
	Tmp          string          `json:"tmp,omitempty"`  // open: the call's TMPDIR
	Exit         *int            `json:"exit,omitempty"` // exec: the command's exit code
	Stopped      []string        `json:"stopped,omitempty"`
	Log          []string        `json:"log,omitempty"` // up to eight log lines after a failure
	Text         string          `json:"text,omitempty"`
	Owned        []Owned         `json:"owned,omitempty"` // owns
	Body         json.RawMessage `json:"body,omitempty"`  // api
}

// MarshalJSON writes a refusal's `code` (its class's exit code) and `line`
// (`<class>: <cause>[; next: <next>]`) beside `refusal`. They were
// lease-client/1's refusal fields until #14 replaced them without a protocol
// bump, and a client written before then reads a reply with no non-zero
// `code` as a success. Clients that read `refusal` ignore them.
func (r Reply) MarshalJSON() ([]byte, error) {
	type plain Reply
	if r.Refusal == nil {
		return json.Marshal(plain(r))
	}
	return json.Marshal(struct {
		plain
		Code int    `json:"code"`
		Line string `json:"line"`
	}{plain(r), r.Refusal.Class.Exit(), r.Refusal.Error()})
}

// Owned is one leased pid as owns answers it: the lease, and the owner the
// kill guard compares, a call's lease naming its call's owner.
type Owned struct {
	Pid   int          `json:"pid"`
	Lease core.LeaseID `json:"lease"`
	Owner string       `json:"owner"`
}

// Line is o as `lease owns` prints it: "<pid> <lease-id> <owner>".
func (o Owned) Line() string { return strconv.Itoa(o.Pid) + " " + string(o.Lease) + " " + o.Owner }

// ParseOwned reads a line Line printed.
func ParseOwned(line string) (Owned, bool) {
	f := strings.Fields(line)
	if len(f) != 3 {
		return Owned{}, false
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil || pid <= 0 {
		return Owned{}, false
	}
	return Owned{Pid: pid, Lease: core.LeaseID(f[1]), Owner: f[2]}, true
}

// Conn is one socket connection. Reads collect file descriptors passed by
// SCM_RIGHTS, in arrival order, for a request that announces them.
type Conn struct {
	c   *net.UnixConn
	buf []byte
	fds []int
}

func NewConn(c *net.UnixConn) *Conn { return &Conn{c: c} }

func (c *Conn) Close() error { return c.c.Close() }

// Read returns the next line's object decoded into v; io.EOF once the peer
// closed, else the read's own error.
func (c *Conn) Read(v any) error {
	for {
		if i := indexNL(c.buf); i >= 0 {
			line := c.buf[:i]
			c.buf = c.buf[i+1:]
			return json.Unmarshal(line, v)
		}
		b := make([]byte, 64<<10)
		oob := make([]byte, syscall.CmsgSpace(3*4))
		n, oobn, _, _, err := c.c.ReadMsgUnix(b, oob)
		n, oobn = max(n, 0), min(max(oobn, 0), len(oob)) // an error may come with -1 (a reset when the daemon dies)
		if oobn > 0 {
			if msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
				for _, m := range msgs {
					if fds, err := syscall.ParseUnixRights(&m); err == nil {
						for _, fd := range fds {
							syscall.CloseOnExec(fd)
						}
						c.fds = append(c.fds, fds...)
					}
				}
			}
		}
		c.buf = append(c.buf, b[:n]...)
		switch {
		case n > 0:
			continue // a line may be whole; an error comes again at the next read
		case errors.Is(err, io.EOF):
			return io.EOF // Linux wraps the peer's close in an OpError ("read unix …: EOF"), macOS does not
		case err != nil:
			return err
		}
		return io.EOF // a read of nothing: the peer closed
	}
}

// TakeFds removes and returns the first n descriptors received.
func (c *Conn) TakeFds(n int) ([]int, bool) {
	if len(c.fds) < n {
		return nil, false
	}
	out := c.fds[:n:n]
	c.fds = c.fds[n:]
	return out, true
}

// CloseFds closes every descriptor received and not taken.
func (c *Conn) CloseFds() {
	for _, fd := range c.fds {
		syscall.Close(fd)
	}
	c.fds = nil
}

// Write sends v as one line, with fds attached when given.
func (c *Conn) Write(v any, fds ...int) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(fds) == 0 {
		_, err = c.c.Write(b)
		return err
	}
	_, _, err = c.c.WriteMsgUnix(b, syscall.UnixRights(fds...), nil)
	return err
}

func indexNL(b []byte) int {
	for i, c := range b {
		if c == '\n' {
			return i
		}
	}
	return -1
}
