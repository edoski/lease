package machine

import (
	"strings"
	"testing"

	"github.com/edoski/lease/core"
)

// A proc step whose program is gone since its lease froze fails as a
// toolchain (§4.2: next, lease rm and get again), as an added proc and a
// job do, not as a process that exited.
func TestAProcWhoseProgramIsGoneFailsAsToolchain(t *testing.T) {
	f := newOnFake(t)
	gone := core.AbsPath(f.t.TempDir() + "/pnpm")
	sf := f.start(core.Proc{Name: "web", Exe: gone, Argv: []core.Word{core.Text(string(gone))}, ReadyWithin: 5}, 5, false)
	if sf.Cause.Kind != core.KindToolchain || !strings.Contains(sf.Cause.Line, "is gone since the lease started") {
		t.Errorf("cause %+v, want toolchain: %s is gone since the lease started", sf.Cause, gone)
	}
}
