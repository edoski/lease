//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunChildAdoptsOrphans: `lease run`'s runChild is the reaper of what
// its command orphans, so a sleeper the command's inner shell leaves
// behind has the CLI as its parent, not init; and a command killed by a
// signal exits 128 plus the signal. The CLI is this test binary run again,
// so the test process itself adopts nothing.
func TestRunChildAdoptsOrphans(t *testing.T) {
	if dir := os.Getenv("LEASE_TEST_RUNCHILD"); dir != "" {
		code := runChild([]string{"/bin/sh", "-c", `sh -c 'sleep 60 & echo $! > "$0/orphan"' "$0"; kill -TERM $$`, dir}, os.Environ(), "", false)
		os.WriteFile(filepath.Join(dir, "code"), []byte(strconv.Itoa(code)), 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	dir := t.TempDir()
	cli := exec.Command(os.Args[0], "-test.run=^TestRunChildAdoptsOrphans$")
	cli.Env = append(os.Environ(), "LEASE_TEST_RUNCHILD="+dir)
	if err := cli.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Process.Kill(); cli.Wait() })
	var code string
	for deadline := time.Now().Add(10 * time.Second); code == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(dir, "code"))
		code = string(b)
	}
	if code != "143" {
		t.Errorf("runChild returned %q for a command killed by TERM, want 143", code)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "orphan"))
	orphan, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("no orphan reported: %q", b)
	}
	t.Cleanup(func() { syscall.Kill(orphan, syscall.SIGKILL) })
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(orphan) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if ppid, _ := strconv.Atoi(fields[1]); ppid != cli.Process.Pid {
		t.Errorf("the orphan's parent is %d, want the CLI %d", ppid, cli.Process.Pid)
	}
}
