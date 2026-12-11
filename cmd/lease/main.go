// Command lease is lease's one binary: the agent's eight verbs, the daemon,
// the installer and the internal verbs (docs/design.md §4.1).
//
//	lease get [--for parent|root] [--max S] [--json] <recipe|kind|lease-id> [name=N] [k=v…] [--flag…]
//	lease run [--place here|PEER] [<lease-id|recipe>,…] [k=v…] [--ports NAME,…] [--quiet [--alone] [--urgent WHY] | --slot NAME] [--max S] -- <cmd…>
//	lease exec <lease> -- <cmd…>
//	lease stop <lease>
//	lease rm <lease>
//	lease ls [--all]
//	lease why <lease|pid|port|path>
//	lease logs <lease> [step] [--tail N] [--grep TEXT]
//
// Internal: lease daemon, lease setup, lease doctor, lease owns <pid…>,
// lease shim, lease api <method> '<json>', lease exec-wrap, lease
// place-probe <base64 JSON> (docs/placement.md).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "shim" {
		shim() // Linux: before anything else (docs/linux.md)
	}
	if len(os.Args) < 2 {
		usage()
	}
	verb, args := os.Args[1], os.Args[2:]
	switch verb {
	case "get":
		os.Exit(get(args))
	case "run":
		os.Exit(run(args))
	case "exec":
		os.Exit(execVerb(args))
	case "stop", "rm":
		os.Exit(stopRm(verb, args))
	case "ls":
		os.Exit(ls(args))
	case "why":
		os.Exit(why(args))
	case "logs":
		os.Exit(logs(args))
	case "owns":
		os.Exit(owns(args))
	case "api":
		os.Exit(api(args))
	case "daemon":
		if err := runDaemon(); err != nil {
			fmt.Fprintln(os.Stderr, "lease daemon:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case "exec-wrap":
		os.Exit(execWrap(args))
	case "setup":
		os.Exit(setup(args))
	case "doctor":
		os.Exit(doctor(args))
	case "state":
		os.Exit(state(args))
	case "place-probe":
		os.Exit(placeProbe(args))
	case "-h", "--help", "help":
		usage()
	default:
		refused("no verb "+verb, "lease get, run, exec, stop, rm, ls, why or logs")
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  lease get [--for parent|root] [--max S] [--json] <recipe|kind|lease-id> [name=N] [k=v…] [--flag…]
  lease run [--place here|PEER] [<lease-id|recipe>,…] [k=v…] [--ports NAME,…] [--quiet [--alone] [--urgent WHY] | --slot NAME] [--max S] -- <cmd…>
  lease exec <lease> -- <cmd…>
  lease stop <lease>
  lease rm <lease>
  lease ls [--all]
  lease why <lease|pid|port|path>
  lease logs <lease> [step] [--tail N] [--grep TEXT]
`)
	os.Exit(2)
}

// printRefusal prints a failure as agents read it (§4.2): the one line
// `lease: <class>: <cause>; next: <command>`, then up to eight log lines.
// Every failure the CLI reports is printed here.
func printRefusal(rf *core.Refusal, log []string) {
	fmt.Fprintln(os.Stderr, rf.Line())
	for i, l := range log {
		if i == 8 {
			break
		}
		fmt.Fprintln(os.Stderr, "| "+l)
	}
}

// refuse prints rf and exits with its class's code (§4.1).
func refuse(rf *core.Refusal) {
	printRefusal(rf, nil)
	os.Exit(rf.Class.Exit())
}

// refused refuses the CLI's own arguments or setup.
func refused(cause, next string) {
	refuse(&core.Refusal{Class: core.ClassRefused, Cause: cause, Next: next})
}

// failed prints a reply's refusal and is its exit code.
func failed(rep wire.Reply) int {
	printRefusal(rep.Refusal, rep.Log)
	return rep.Refusal.Class.Exit()
}

// exitRunFailed is what run and exec exit with when the lease failed before
// the command could run (§4.1).
const exitRunFailed = 125

// callFailed is failed for run and exec, whose own exit codes are the
// command's: still waiting is 3, any other failure 125.
func callFailed(rep wire.Reply) int {
	printRefusal(rep.Refusal, rep.Log)
	if rep.Refusal.Class == core.ClassWaiting {
		return rep.Refusal.Class.Exit()
	}
	return exitRunFailed
}

// ---------- the connection ----------

type client struct {
	root    core.AbsPath
	cfg     *config.Config
	conn    *wire.Conn
	next    uint64
	retried bool // a request was sent again after the daemon dropped it
}

func newClient() *client {
	root, err := config.Root()
	if err != nil {
		refuse(core.Refuse(core.ClassUnavailable, "%v", err))
	}
	cfg, err := config.Load(root)
	if err != nil {
		refused(err.Error(), "")
	}
	return &client{root: root, cfg: cfg}
}

func (c *client) dial() error {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	sock := config.Socket(c.root)
	var last error
	for i := 0; i < 50; i++ { // an activation that is exiting refuses for an instant
		conn, err := net.DialTimeout("unix", sock, 10*time.Second)
		if err == nil {
			c.conn = wire.NewConn(conn.(*net.UnixConn))
			return nil
		}
		last = err
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			break
		}
		time.Sleep(20 * time.Millisecond) // bounded: one second in all
	}
	return last
}

func (c *client) unavailable(err error) {
	refuse(&core.Refusal{Class: core.ClassUnavailable, Cause: fmt.Sprintf("the daemon at %s: %v", config.Socket(c.root), err), Next: "lease setup"})
}

// do sends r and returns its first reply. A connection the daemon dropped
// (a restart) is dialled again, and reattach runs first if given.
func (c *client) do(r *wire.Request, fds []int, reattach func() error) wire.Reply {
	for attempt := 0; ; attempt++ {
		if c.conn == nil {
			if err := c.dial(); err != nil {
				c.unavailable(err)
			}
			if attempt > 0 && reattach != nil {
				if err := reattach(); err != nil {
					continue
				}
			}
		}
		c.next++
		r.ID = c.next
		if err := c.conn.Write(r, fds...); err == nil {
			if rep, err := c.read(r.ID); err == nil {
				return rep
			}
		}
		c.conn.Close()
		c.conn = nil
		c.retried = true
		if attempt >= 100 {
			c.unavailable(errors.New("the daemon keeps dropping the connection"))
		}
		time.Sleep(time.Duration(min(attempt, 10)) * 20 * time.Millisecond)
	}
}

// read waits for the reply to id.
func (c *client) read(id uint64) (wire.Reply, error) {
	for {
		var rep wire.Reply
		if err := c.conn.Read(&rep); err != nil {
			return rep, err
		}
		if rep.ID == id {
			return rep, nil
		}
	}
}

func (c *client) owner() string {
	return config.OwnerFrom(c.cfg.Owner.From, os.LookupEnv)
}

// ---------- verbs ----------

// splitArgs reads lease's own flags before the target, then the target,
// then k=v params and pass-through flags (§4.1).
type parsed struct {
	flags  map[string]string
	target string
	params map[string]string
	args   []string
	rest   []string // after --
}

func parse(args []string, valued map[string]bool) (parsed, error) {
	p := parsed{flags: map[string]string{}, params: map[string]string{}}
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.rest = args[i+1:]
			return p, nil
		}
		if !strings.HasPrefix(a, "-") || p.target != "" {
			break
		}
		name, val, has := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if valued[name] && !has {
			if i+1 >= len(args) {
				return p, fmt.Errorf("--%s needs a value", name)
			}
			i++
			val = args[i]
		}
		if !valued[name] && name != "quiet" && name != "json" && name != "all" {
			return p, fmt.Errorf("no flag --%s before the target", name)
		}
		p.flags[name] = val
	}
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			p.rest = args[i+1:]
			return p, nil
		case p.target == "":
			p.target = a
		case strings.HasPrefix(a, "-"):
			p.args = append(p.args, a)
		case strings.Contains(a, "="):
			k, v, _ := strings.Cut(a, "=")
			p.params[k] = v
		default:
			return p, fmt.Errorf("unexpected word %q after %s", a, p.target)
		}
	}
	return p, nil
}

// seconds reads --max: a number of seconds over 0. ok is false for any
// other value, which the verb refuses rather than read as the default.
func seconds(v string) (float64, bool) {
	f, err := strconv.ParseFloat(v, 64)
	return f, err == nil && f > 0 && !math.IsInf(f, 0)
}

// badMax refuses a --max that is no number of seconds over 0.
func badMax(next string) { refused("bad params: --max takes seconds, a number over 0", next) }

func get(args []string) int {
	p, err := parse(args, map[string]bool{"for": true, "max": true})
	if err != nil || p.target == "" {
		refused("bad params: "+errOr(err, "no target"), "lease get <recipe|kind|lease-id> [k=v…]")
	}
	max := 0.0
	if v, ok := p.flags["max"]; ok {
		if max, ok = seconds(v); !ok {
			badMax("lease get <recipe|kind|lease-id> [k=v…]")
		}
	}
	c := newClient()
	owner := c.owner()
	if owner == "" {
		refused(c.cfg.NoOwner(), "lease run "+p.target+" -- <cmd>")
	}
	ctx := context()
	rep := c.do(&wire.Request{Op: wire.OpGet, Owner: owner, For: p.flags["for"], Target: p.target, Params: p.params, Args: p.args, Max: max, Ctx: ctx}, nil, nil)
	_, js := p.flags["json"]
	return printGet(rep, js)
}

func errOr(err error, s string) string {
	if err != nil {
		return err.Error()
	}
	return s
}

// printGet prints a get's KEY=VALUE lines, or its failure.
func printGet(rep wire.Reply, js bool) int {
	if rep.Refusal != nil {
		if js {
			printJSON(getJSON(rep))
		}
		return failed(rep)
	}
	if js {
		printJSON(getJSON(rep))
		return 0
	}
	var b strings.Builder
	for _, kv := range rep.Exports {
		b.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	for _, w := range rep.Warn {
		b.WriteString("WARN=" + w + "\n")
	}
	b.WriteString("READY=" + strings.ReplaceAll(readyText(rep), " ", "_") + " LOAD=" + loadText(rep.Load) + "\n")
	io.WriteString(os.Stdout, b.String())
	return 0
}

// readyText is how a get's lease became ready: "reused", or "started 1.2s".
func readyText(rep wire.Reply) string {
	if rep.Reused {
		return "reused"
	}
	return fmt.Sprintf("started %.1fs", rep.ReadySeconds)
}

// loadText is a reply's load, "9.8/12"; "" when it carries none.
func loadText(l *core.LoadStamp) string {
	if l == nil {
		return ""
	}
	return l.String()
}

// getOut is the document `lease get --json` prints, field for field.
type getOut struct {
	ID      uint64        `json:"id"`
	Refusal *core.Refusal `json:"refusal,omitempty"`
	Lease   string        `json:"lease,omitempty"`
	Exports [][2]string   `json:"exports,omitempty"`
	Warn    []string      `json:"warn,omitempty"`
	Ready   string        `json:"ready,omitempty"` // as READY= says it, with a space
	Load    string        `json:"load,omitempty"`  // as LOAD= says it
	Ports   []uint16      `json:"ports,omitempty"`
	Log     []string      `json:"log,omitempty"`
}

func getJSON(rep wire.Reply) getOut {
	out := getOut{ID: rep.ID, Refusal: rep.Refusal, Lease: rep.Lease, Exports: rep.Exports, Warn: rep.Warn, Load: loadText(rep.Load), Ports: rep.Ports, Log: rep.Log}
	if rep.Refusal == nil {
		out.Ready = readyText(rep)
	}
	return out
}

func stopRm(verb string, args []string) int {
	if len(args) != 1 {
		refused("bad params", "lease "+verb+" <lease>")
	}
	c := newClient()
	op := wire.OpStop
	if verb == "rm" {
		op = wire.OpRm
	}
	rep := c.do(&wire.Request{Op: op, Owner: c.owner(), Target: args[0]}, nil, nil)
	if c.retried && verb == "rm" && rep.Refusal != nil && rep.Refusal.Class == core.ClassGone {
		fmt.Println("REMOVED=" + args[0]) // the first send removed it before the daemon restarted
		return 0
	}
	if rep.Refusal != nil {
		return failed(rep)
	}
	fmt.Println(rep.Text)
	return 0
}

func ls(args []string) int {
	c := newClient()
	all := len(args) > 0 && (args[0] == "--all" || args[0] == "-a")
	rep := c.do(&wire.Request{Op: wire.OpLs, Owner: c.owner(), All: all}, nil, nil)
	if rep.Refusal != nil {
		return failed(rep)
	}
	fmt.Print(rep.Text)
	if all {
		lsPlace(c)
	}
	return 0
}

func why(args []string) int {
	if len(args) != 1 {
		refused("bad params", "lease why <lease|pid|port|path>")
	}
	what := args[0]
	if strings.ContainsAny(what, "/.~") {
		if abs, err := filepath.Abs(what); err == nil {
			what = abs // the daemon's own working directory is not the caller's
		}
	}
	c := newClient()
	rep := c.do(&wire.Request{Op: wire.OpWhy, Owner: c.owner(), What: what}, nil, nil)
	fmt.Print(rep.Text)
	return 0
}

func logs(args []string) int {
	r := &wire.Request{Op: wire.OpLogs}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--tail":
			n := 0
			if i+1 < len(args) {
				i++
				n, _ = strconv.Atoi(args[i])
			}
			if n < 1 {
				refused("bad params: --tail takes a number of lines over 0", "lease logs <lease> [step] [--tail N] [--grep TEXT]")
			}
			r.Tail = n
		case a == "--grep" && i+1 < len(args):
			i++
			r.Grep = args[i]
		case r.Target == "":
			r.Target = a
		case r.Step == "":
			r.Step = a
		default:
			refused("bad params", "lease logs <lease> [step] [--tail N] [--grep TEXT]")
		}
	}
	if r.Target == "" {
		refused("bad params", "lease logs <lease> [step]")
	}
	c := newClient()
	r.Owner = c.owner()
	rep := c.do(r, nil, nil)
	if rep.Refusal != nil {
		return failed(rep)
	}
	fmt.Print(rep.Text)
	return 0
}

// owns is the kill guard's lookup; any failure prints nothing (docs/lease-t3.md).
func owns(args []string) int {
	var pids []int
	for _, a := range args {
		if n, err := strconv.Atoi(a); err == nil && n > 0 {
			pids = append(pids, n)
		}
	}
	root, err := config.Root()
	if err != nil {
		return 0
	}
	conn, err := net.DialTimeout("unix", config.Socket(root), 2*time.Second)
	if err != nil {
		return 0
	}
	wc := wire.NewConn(conn.(*net.UnixConn))
	defer wc.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if wc.Write(wire.Request{ID: 1, Op: wire.OpOwns, Pids: pids}) != nil {
		return 0
	}
	var rep wire.Reply
	if wc.Read(&rep) == nil {
		for _, o := range rep.Owned {
			fmt.Println(o.Line())
		}
	}
	return 0
}

func api(args []string) int {
	if len(args) < 1 {
		refused("bad params", "lease api <method> '<json>'")
	}
	body := "{}"
	if len(args) > 1 {
		body = args[1]
	}
	if !json.Valid([]byte(body)) {
		refused("bad params: the body is not JSON", "lease api <method> '<json>'")
	}
	c := newClient()
	rep := c.do(&wire.Request{Op: wire.OpAPI, Method: args[0], Body: []byte(body)}, nil, nil)
	if rep.Refusal != nil {
		return failed(rep)
	}
	os.Stdout.Write(append(rep.Body, '\n'))
	return 0
}

// state prints the daemon's state as JSON, for the real-OS suite.
func state(_ []string) int {
	c := newClient()
	rep := c.do(&wire.Request{Op: wire.OpState}, nil, nil)
	os.Stdout.Write(append(rep.Body, '\n'))
	return 0
}
