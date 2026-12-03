package daemon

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
	got := env([]core.EnvVar{{Key: "PATH", Value: "/bin"}, {Key: "USER", Value: "caller"}, {Key: "TMPDIR", Value: "/t/"}})
	want := []string{"PATH=/bin", "USER=caller", "TMPDIR=/t/"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
}
