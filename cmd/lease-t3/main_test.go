package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if binPath != "" {
		os.RemoveAll(filepath.Dir(binPath))
	}
	os.Exit(code)
}

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

// build compiles lease-t3 once, and writes a fake `lease` whose `owns` names
// one leased pid, owned by another thread.
func build(t *testing.T, leasedPid int) (bin, path string) {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "lease-t3-bin-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "lease-t3")
		if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("build: %v", buildErr)
	}
	dir := t.TempDir()
	fake := fmt.Sprintf(`#!/bin/sh
[ "$1" = owns ] || exit 2
shift
for p in "$@"; do [ "$p" = %d ] && echo "$p web-q2w3e t3:thread/mcp:launch:other"; done
exit 0
`, leasedPid)
	if err := os.WriteFile(filepath.Join(dir, "lease"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath, dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func runHook(t *testing.T, bin, path, name, cmd, agent string) map[string]any {
	t.Helper()
	in, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "agent_id": agent})
	c := exec.Command(bin, "hook", name)
	c.Stdin = strings.NewReader(string(in))
	c.Env = append(os.Environ(), "PATH="+path, "T3CODE_THREAD_ID=mcp:launch:me")
	out, err := c.Output()
	if err != nil {
		t.Fatalf("hook %s: %v", name, err)
	}
	if len(out) == 0 {
		return nil
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	return got["hookSpecificOutput"].(map[string]any)
}

// The kill guard resolves real processes through the machine's own pgrep
// and refuses the kill that would hit another thread's leased process.
func TestKillGuardOnRealProcesses(t *testing.T) {
	marker := fmt.Sprintf("lease-t3-guard-%d", os.Getpid())
	leased := exec.Command("bash", "-c", "exec -a "+marker+"-leased sleep 60")
	free := exec.Command("bash", "-c", "exec -a "+marker+"-free sleep 60")
	for _, c := range []*exec.Cmd{leased, free} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Process.Kill()
	}
	bin, path := build(t, leased.Process.Pid)

	for _, c := range []struct {
		cmd     string
		refused bool
	}{
		{fmt.Sprintf("kill %d", leased.Process.Pid), true},
		{fmt.Sprintf("kill -9 %d", free.Process.Pid), false},
		{"pkill -f " + marker + "-leased", true},
		{"pkill -f " + marker + "-free", false},
		{"pgrep -f " + marker + "-leased | xargs kill", true},
		{"kill $(pgrep -f " + marker + "-leased)", true},
		{"echo kill", false},
	} {
		h := runHook(t, bin, path, "kill-guard", c.cmd, "")
		if refused := h != nil && h["permissionDecision"] == "deny"; refused != c.refused {
			t.Errorf("%q: refused=%v, want %v (%v)", c.cmd, refused, c.refused, h)
		}
	}
	for _, c := range []*exec.Cmd{leased, free} {
		if err := c.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("pid %d is gone: the guard must never signal anything", c.Process.Pid)
		}
	}
}

func TestStamperBinary(t *testing.T) {
	bin, path := build(t, 0)
	h := runHook(t, bin, path, "stamp", "lease get pg", "a1b2c3")
	if h["updatedInput"].(map[string]any)["command"] != "export LEASE_OWNER='t3:thread/mcp:launch:me/agent/a1b2c3'; lease get pg" {
		t.Fatalf("%v", h)
	}
	if h := runHook(t, bin, path, "stamp", "lease get pg", ""); h != nil {
		t.Fatalf("stamped the thread's own agent: %v", h)
	}
}

func TestInstallBinary(t *testing.T) {
	bin, _ := build(t, 0)
	cfg := filepath.Join(t.TempDir(), "config.toml")
	for i, want := range []string{"added", "already has both lines"} {
		out, err := exec.Command(bin, "install", "--config", cfg).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("run %d: %v %s", i, err, out)
		}
	}
}

// A misconfigured hook passes the call: exit 2 would block every Bash call.
func TestMisconfiguredHookPasses(t *testing.T) {
	bin, _ := build(t, 0)
	for _, args := range [][]string{
		{"hook", "killguard"}, {"hook"}, {"hook", "stamp", "extra"},
		{"hooks", "stamp"}, {"--bogus", "hook", "stamp"}, {"--db", "x", "hook-stamp"},
	} {
		c := exec.Command(bin, args...)
		c.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"kill 1"}}`)
		out, err := c.Output()
		if err != nil || len(out) != 0 {
			t.Errorf("%v: err=%v stdout=%q", args, err, out)
		}
	}
}

// The heavy guard reads heavy.toml under lease's root. It refuses a bare
// heavy command, passes its lease run form, and with the file missing or
// broken lets every call through with one warning line on stderr.
func TestHeavyGuardBinary(t *testing.T) {
	bin, _ := build(t, 0)
	root := t.TempDir()
	call := func(cmd string) (stdout, stderr string) {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		c := exec.Command(bin, "hook", "heavy-guard")
		c.Stdin = strings.NewReader(string(in))
		c.Env = append(os.Environ(), "LEASE_ROOT="+root)
		var errb strings.Builder
		c.Stderr = &errb
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%q: %v", cmd, err)
		}
		return string(out), errb.String()
	}
	for _, body := range []string{"", `commands = ["[go"]`, `commands = "go test"`} {
		if body != "" {
			os.WriteFile(filepath.Join(root, "heavy.toml"), []byte(body), 0o600)
		}
		out, errs := call("go test ./...")
		if out != "" || strings.Count(errs, "\n") != 1 || !strings.HasPrefix(errs, "lease-t3: heavy-guard is off, the call goes ahead: ") {
			t.Errorf("config %q: stdout %q, stderr %q", body, out, errs)
		}
	}
	os.WriteFile(filepath.Join(root, "heavy.toml"), []byte(`commands = ["go test"]`), 0o600)
	out, errs := call("go version && go test ./core/... -run XXX")
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "run `go version \\u0026\\u0026 lease run -- go test ./core/... -run XXX`") || errs != "" {
		t.Errorf("bare: stdout %q, stderr %q", out, errs)
	}
	if out, errs := call("lease run -- sh -c 'go version && go test ./core/... -run XXX'"); out != "" || errs != "" {
		t.Errorf("wrapped: stdout %q, stderr %q", out, errs)
	}
}
