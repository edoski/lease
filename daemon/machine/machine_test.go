package machine

import (
	"slices"
	"testing"

	"github.com/edoski/lease/core"
)

// A step's environment is the plan's, built from nothing (§5.2): the login
// variables come from the caller, frozen at get, never from the daemon.
func TestEnvIsThePlansOnly(t *testing.T) {
	t.Setenv("HOME", "/daemon/home")
	t.Setenv("LANG", "daemon-lang")
	got := env([]core.EnvVar{{Key: "PATH", Value: core.Text("/bin")}, {Key: "USER", Value: core.Text("caller")}, {Key: "TMPDIR", Value: core.Text("/t/")}})
	want := []string{"PATH=/bin", "USER=caller", "TMPDIR=/t/"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
}

func TestFlattenGivesEveryScalarItsPath(t *testing.T) {
	out, err := flatten([]byte(`{"status":"started","webUrl":"http://127.0.0.1:5","ports":{"door":21000},"services":[{"name":"web"}],"ok":true,"none":null}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"status": "started", "webUrl": "http://127.0.0.1:5", "ports.door": "21000", "services.0.name": "web", "ok": "true"}
	if len(out) != len(want) {
		t.Errorf("flatten = %v", out)
	}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %q, want %q", k, out[k], v)
		}
	}
	if _, err := flatten([]byte("not json")); err == nil {
		t.Error("flatten took no JSON")
	}
}

func TestLastJSONReadsAPrettyDocumentOrTheLastLine(t *testing.T) {
	if got := lastJSON([]byte("{\n  \"a\": 1\n}\n")); string(got) != "{\n  \"a\": 1\n}" {
		t.Errorf("pretty = %q", got)
	}
	if got := lastJSON([]byte("starting…\n{\"a\":1}\n")); string(got) != `{"a":1}` {
		t.Errorf("last line = %q", got)
	}
}
