package platform

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/edoski/lease/core"
)

func TestExitOf(t *testing.T) {
	if got := ExitOf(nil, errors.New("wait: no child")); got != (core.ExitInfo{Code: -1}) {
		t.Errorf("a failed Wait: %+v, want code -1", got)
	}
	three := exec.Command("sh", "-c", "exit 3")
	three.Run()
	if got := ExitOf(three.ProcessState, nil); got != (core.ExitInfo{Code: 3}) {
		t.Errorf("exit 3: %+v", got)
	}
	killed := exec.Command("sleep", "60")
	if err := killed.Start(); err != nil {
		t.Fatal(err)
	}
	killed.Process.Kill()
	killed.Wait()
	if got := ExitOf(killed.ProcessState, nil); got != (core.ExitInfo{Code: 137, Signal: core.SigKILL}) {
		t.Errorf("SIGKILL: %+v, want code 137 and KILL", got)
	}
}
