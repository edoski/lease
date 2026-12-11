package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
)

// clientLines runs the lease CLI's api calls, from a member of a dev
// lease unless outside, and returns each call's recorded lines.
func clientLines(t *testing.T, outside bool, calls ...[]string) []string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	if !outside {
		run("get", "dev")(h)
		memberOf("dev")(h)
	}
	var out []string
	for _, c := range calls {
		h.out.Reset()
		h.cli(append([]string{"api"}, c...)...)
		out = append(out, strings.TrimSpace(h.out.String()))
	}
	return out
}

// A body that is no JSON is refused by the CLI at once: it cannot be put
// on the wire, and the CLI took that for a dropped connection, redialled
// for 20 s and said the daemon was unavailable.
func TestAClientBodyThatIsNoJSONIsRefused(t *testing.T) {
	got := clientLines(t, false, []string{"port", `nope`})[0]
	if want := "lease: refused: bad params: the body is not JSON; next: lease api <method> '<json>'\nexit 2"; !strings.HasSuffix(got, want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A body that does not decode as its method's is refused as bad params:
// port and release ignored their decode errors, so a port's bad body read
// as an empty name and a release's released nothing and answered ok.
func TestAClientBodyThatDoesNotDecodeIsRefused(t *testing.T) {
	calls := [][]string{{"port", `{"name":5}`}, {"release", `{"name":["web"]}`}, {"port", `[]`},
		{"spawn", `{"name":"svc","argv":"/bin/sleep"}`}, {"need", `{"name":1}`}}
	for i, got := range clientLines(t, false, calls...) {
		if !strings.Contains(got, "\nlease: refused: bad params: ") || !strings.HasSuffix(got, "exit 2") {
			t.Errorf("%s: %s", calls[i], got)
		}
	}
}

// hello checks the client's protocol (§5.4): another major is contract, a
// hello that names none is bad params; lease-client/1 is answered.
func TestHelloChecksTheProtocol(t *testing.T) {
	got := clientLines(t, false, []string{"hello", `{"protocol":"lease-client/2"}`}, []string{"hello", `{}`}, []string{"hello", `{"protocol":"lease-client/1"}`})
	for i, want := range []string{
		"lease: contract: hello asks for lease-client/2; this daemon serves lease-client/1\nexit 2",
		"lease: refused: bad params: hello takes {protocol: \"lease-client/1\"}\nexit 2",
		"exit 0",
	} {
		if !strings.HasSuffix(got[i], want) {
			t.Errorf("got\n%s\nwant\n%s", got[i], want)
		}
	}
}

// stdout runs the lease CLI as cli does and returns what it printed on
// stdout.
func (h *lines) stdout(args ...string) string {
	cmd := exec.Command(h.bin, args...)
	cmd.Dir = h.co
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "LEASE_ROOT=" + h.root, "LEASE_OWNER=" + h.owner}
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("lease %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

// hello's added names each thing by its kind, port, proc or need, while
// it starts too: a spawn not yet up was listed as kind "core.Proc".
func TestHelloNamesAnAddedThingsKindWhileItStarts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	run("get", "dev")(h)
	memberOf("dev")(h)
	script(func(_ *lines, e core.Effect) (core.Input, bool) {
		_, starting := e.(core.StartAdded)
		return nil, starting // never answered: the spawn stays starting
	})(h)
	id := h.lease("dev")
	h.deliver(core.Client{Req: 1 << 40, Peer: core.LeaseMark{ID: id, Step: "web"}, PeerOK: true,
		Method: core.ClientSpawn{Proc: core.Proc{Name: "svc", Exe: "/bin/sleep", Argv: []core.Word{core.Text("/bin/sleep")}}}})
	var hello struct {
		Added map[string]map[string]any `json:"added"`
	}
	if err := json.Unmarshal([]byte(h.stdout("api", "hello", `{"protocol":"lease-client/1"}`)), &hello); err != nil {
		t.Fatal(err)
	}
	if got := hello.Added["svc"]; got["kind"] != "proc" || got["state"] != "starting" {
		t.Errorf("added svc %v, want kind proc, state starting", got)
	}
}

// The caller's owner is parsed once, at the socket: one that does not
// parse is refused the same way by every verb that reads it. get and stop
// said "no owner (LEASE_OWNER is unset)" of a set one, ls listed nothing,
// logs said the lease was gone, and run ran with no owner.
func TestAnOwnerThatDoesNotParseIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	run("get", "dev")(h)
	h.owner = "a b"
	const want = "lease: refused: bad params: owner contains whitespace: \"a b\"\nexit "
	for _, args := range [][]string{{"get", "dev"}, {"stop", "dev"}, {"rm", "dev"}, {"ls"}, {"logs", "dev"}, {"run", "--", "true"}} {
		h.out.Reset()
		h.cli(args...)
		if got := h.out.String(); !strings.Contains(got, want) {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	}
}

// A flag's bad value is refused, never read as its default: --max and
// --tail that do not parse were the default, and --for took anything but
// root as parent.
func TestABadFlagValueIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	run("get", "dev")(h)
	for args, want := range map[string]string{
		"get --max soon dev":                 "lease: refused: bad params: --max takes seconds, a number over 0; next: lease get <recipe|kind|lease-id> [k=v…]",
		"get --max -5 dev":                   "lease: refused: bad params: --max takes seconds, a number over 0; next: lease get <recipe|kind|lease-id> [k=v…]",
		"run --max=soon -- true":             "lease: refused: bad params: --max takes seconds, a number over 0; next: lease run <recipe> -- <cmd…>",
		"logs dev --tail many":               "lease: refused: bad params: --tail takes a number of lines over 0; next: lease logs <lease> [step] [--tail N] [--grep TEXT]",
		"logs dev --tail":                    "lease: refused: bad params: --tail takes a number of lines over 0; next: lease logs <lease> [step] [--tail N] [--grep TEXT]",
		"get --for grandparent dev name=dv2": "lease: refused: bad params: --for takes parent or root; next: lease get without --for",
	} {
		h.out.Reset()
		h.cli(strings.Fields(args)...)
		if got := h.out.String(); !strings.Contains(got, want+"\nexit 2\n") {
			t.Errorf("got\n%swant\n%s", got, want)
		}
	}
}

// output runs the lease CLI as cli does and returns its stdout and stderr,
// whatever its exit.
func (h *lines) output(args ...string) (string, string) {
	cmd := exec.Command(h.bin, args...)
	cmd.Dir = h.co
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.home, "LEASE_ROOT=" + h.root, "LEASE_OWNER=" + h.owner}
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.Run()
	return out.String(), errb.String()
}

// What get, run and owns print stays byte for byte what agents and the
// kill guard read, however the reply carries it.
func TestTheCLIsPrintedRepliesKeepTheirBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	check := func(what, got, re string) {
		t.Helper()
		if !regexp.MustCompile(re).MatchString(got) {
			t.Errorf("%s printed %q, want %s", what, got, re)
		}
	}
	out, _ := h.output("get", "dev")
	check("get", out, `^LEASE=dev-[a-z2-7]{5}\nWEB=http://127\.0\.0\.1:\d+\nREADY=started_\d+\.\ds LOAD=1\.0/8\n$`)
	out, _ = h.output("get", "--json", "dev")
	check("get --json", out, `^\{"id":1,"lease":"dev-[a-z2-7]{5}","exports":\[\["LEASE","dev-[a-z2-7]{5}"\],\["WEB","http://127\.0\.0\.1:\d+"\]\],"ready":"started \d+\.\ds","load":"1\.0/8"\}\n$`)
	out, _ = h.output("get", "--json", "dev", "flavour=x")
	check("a refused get --json", out, `^\{"id":1,"refusal":\{"class":"conflict","cause":"dev-[a-z2-7]{5} was made with \\"dev flavour=plain\\"","next":"lease get \\u003crecipe\\u003e name=\\u003canother name\\u003e","lease":"dev-[a-z2-7]{5}"\},"lease":"dev-[a-z2-7]{5}"\}\n$`)
	memberOf("dev")(h)
	out, _ = h.output("owns", "4242", "1")
	check("owns", out, `^4242 dev-[a-z2-7]{5} test:o1\n1 dev-[a-z2-7]{5} test:o1\n$`)
	_, errs := h.output("run", "dev", "--", "true")
	check("run", errs, `^lease: exit=0 \d+\.\ds load=1\.0→1\.0/8\n$`)
}

// lease-client/1's envelope is what eve's and gtm's clients read off the
// socket (design §5.4): a request {id, op: "api", method, body}, a success
// {id, body} and a refusal {id, refusal: {class, cause, next?, lease?,
// step?, port?}} with no body, next resolved to the CLI's; lease and ports
// beside them are the CLI's.
// #14 replaced the reply's code and line with refusal, and both sandboxes
// read every refusal as a success. The whole lines are pinned, so any
// change to them is decided against the versioning rule: a change to the
// client's fields is lease-client/2, shipped with both sandboxes' change.
func TestTheClientEnvelopeIsLeaseClient1(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: config.Socket(core.AbsPath(h.root)), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rd := bufio.NewReader(conn)
	call := func(line string) string {
		t.Helper()
		if _, err := conn.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		got, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		return strings.TrimSuffix(got, "\n")
	}
	check := func(req, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s\n got %s\nwant %s\nlease-client/1's envelope changed: decide it against design §5.4, Versioning: a change to id, body, refusal or refusal's fields is lease-client/2, shipped with eve's and gtm's clients in one wave; only lease and ports are the CLI's", req, got, want)
		}
	}

	req := `{"id":1,"op":"api","method":"hello","body":{"protocol":"lease-client/1"}}`
	check(req, call(req), `{"id":1,"refusal":{"class":"refused","cause":"not a member"}}`)

	run("get", "dev")(h)
	memberOf("dev")(h)
	id := string(h.lease("dev"))
	req = `{"id":2,"op":"api","method":"port","body":{"name":"web"}}`
	check(req, call(req), `{"id":2,"refusal":{"class":"refused","cause":"web is a step of `+id+`","lease":"`+id+`"},"lease":"`+id+`"}`)
	req = `{"id":3,"op":"api","method":"spawn","body":{"name":"svc","argv":["sleep","9"]}}`
	check(req, call(req), `{"id":3,"refusal":{"class":"refused","cause":"argv[0] \"sleep\" is not absolute","lease":"`+id+`"},"lease":"`+id+`"}`)
	req = `{"id":4,"op":"api","method":"port","body":{"name":"api"}}`
	got := call(req)
	var port struct {
		Body struct {
			Port uint16 `json:"port"`
		} `json:"body"`
	}
	json.Unmarshal([]byte(got), &port)
	check(req, got, fmt.Sprintf(`{"id":4,"lease":"%s","ports":[%d],"body":{"port":%[2]d}}`, id, port.Body.Port))
	if port.Body.Port == 0 {
		t.Errorf("%s: no port in %s", req, got)
	}
	// a spawn that fails to start carries its default next, the one the CLI's
	// line names: clients print that line from the wire alone
	script(func(_ *lines, e core.Effect) (core.Input, bool) {
		if s, ok := e.(core.StartAdded); ok {
			return core.AddedFailed{ID: s.ID, Name: s.Name, Cause: core.Cause{Kind: core.KindExit, Line: "exit 1"}}, true
		}
		return nil, false
	})(h)
	req = `{"id":5,"op":"api","method":"spawn","body":{"name":"svc","argv":["/bin/false"]}}`
	check(req, call(req), `{"id":5,"refusal":{"class":"start-failed","cause":"exit: exit 1","next":"lease logs `+id+`","lease":"`+id+`"},"lease":"`+id+`"}`)
	// a conflict over a name the lease added says to use another
	req = `{"id":6,"op":"api","method":"spawn","body":{"name":"api","argv":["/bin/false"]}}`
	check(req, call(req), `{"id":6,"refusal":{"class":"conflict","cause":"api is not a proc","next":"call it with another name","lease":"`+id+`"},"lease":"`+id+`"}`)
}

// A run no owner runs (a plain ssh command, a hook) owns what it gets, its
// targets and what its command gets, as its call, as a placed run does: the
// core deletes a call's leases after it ends (I5). Without it the get was refused
// "no owner", and agents made up owner names no source answers, whose
// leases nothing ever reaped.
func TestAnOwnerlessRunsLeasesAreItsCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	h := newLines(t, buildCLI(t), lineCase{name: t.Name(), toml: devToml})
	defer h.stop()
	h.owner = ""
	owners := func() []string {
		var out []string
		h.onLoop(func() {
			for _, l := range h.d.exe.State().Leases {
				out = append(out, l.Owner.String())
			}
		})
		return out
	}
	h.cli("run", "--", "sh", "-c", `"$0" get dev >/dev/null`, h.bin)
	h.cli("run", "dev", "name=second", "--", "true")
	if out := h.out.String(); strings.Count(out, "exit 0\n") != 2 {
		t.Fatalf("an ownerless run's get failed:\n%s", out)
	}
	if got := owners(); len(got) != 2 || !strings.HasPrefix(got[0], "call:") || !strings.HasPrefix(got[1], "call:") {
		t.Errorf("the ownerless runs' leases are owned by %v, not by their calls", got)
	}
}
