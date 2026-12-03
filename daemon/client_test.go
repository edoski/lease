package daemon

import (
	"strings"
	"testing"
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
