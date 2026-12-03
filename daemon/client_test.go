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
