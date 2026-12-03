package platform_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/fake"
)

// RunToExit answers a process's exit; past its bound it KILLs what is left
// in the unit with KillUnit, and with LeaveUnit leaves it to the caller.
func TestRunToExit(t *testing.T) {
	const k core.Key = "k2345"
	p := fake.New(core.AbsPath(t.TempDir()), func(core.Key) (core.LeaseID, bool) { return "dev-k2345", true })
	p.Program("/bin/exits3", func(pr *fake.Proc) { pr.Exit(3) })
	x, err := platform.RunToExit(context.Background(), p, k, "up", platform.SpawnSpec{Exe: "/bin/exits3"}, platform.KillUnit)
	if err != nil || x.Code != 3 || len(p.Kills()) != 0 {
		t.Fatalf("an exit: %+v %v, kills %q", x, err, p.Kills())
	}
	for _, on := range []platform.OnOverrun{platform.KillUnit, platform.LeaveUnit} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		before := len(p.Kills())
		_, err := platform.RunToExit(ctx, p, k, "up", platform.SpawnSpec{Exe: "/bin/runs"}, on)
		cancel()
		var over *platform.Overran
		if !errors.As(err, &over) || over.Kill != nil {
			t.Fatalf("an overrun: %v", err)
		}
		killed := slices.Contains(p.Kills()[before:], "k2345/up KILL 0s")
		if killed != (on == platform.KillUnit) {
			t.Errorf("on %v: kills %q", on, p.Kills()[before:])
		}
	}
}
