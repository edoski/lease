package hooks

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func bash(cmd, agent string) HookInput {
	return HookInput{ToolName: "Bash", ToolInput: map[string]any{"command": cmd, "description": "d", "timeout": 5.0}, AgentID: agent}
}

func TestStamp(t *testing.T) {
	const thread = "thread:delegated-task:command%3Amcp%3Ax"
	for _, c := range []struct {
		cmd, agent string
		stamped    bool
	}{
		{"lease get pg major=17", "a1b2", true},
		{"cd app && ~/bin/lease run test-db -- pnpm test", "a1b2", true},
		{"LEASE_OWNER=x lease ls", "a1b2", true},
		{"lease get pg", "", false}, // the thread's own agent: machine config names its owner
		{"git push --force-with-lease", "a1b2", false},
		{"npm run release", "a1b2", false},
		{"cat leased.txt", "a1b2", false},
		{"lease-t3 phase x", "a1b2", false},
		{"lease get pg", "bad'id", false},
	} {
		out := Stamp(bash(c.cmd, c.agent), thread)
		if (out.Specific != nil) != c.stamped {
			t.Errorf("%q agent %q: stamped=%v, want %v", c.cmd, c.agent, out.Specific != nil, c.stamped)
			continue
		}
		if !c.stamped {
			continue
		}
		u := out.Specific.UpdatedInput
		want := "export LEASE_OWNER='t3:thread/" + thread + "/agent/" + c.agent + "'; " + c.cmd
		if u["command"] != want || u["description"] != "d" || u["timeout"] != 5.0 || out.Specific.Decision != "" {
			t.Errorf("%q: %+v", c.cmd, out.Specific)
		}
	}
	if out := Stamp(HookInput{ToolName: "Read", ToolInput: map[string]any{"command": "lease"}, AgentID: "a"}, thread); out.Specific != nil {
		t.Error("stamped a non-Bash tool")
	}
}

// The stamped command, run by a real shell, gives LEASE_OWNER to every
// command of a compound line, and an explicit LEASE_OWNER still wins.
func TestStampedCommandInShell(t *testing.T) {
	out := Stamp(bash(`true && sh -c 'echo $LEASE_OWNER' ; LEASE_OWNER=mine sh -c 'echo $LEASE_OWNER' # lease`, "a9"), "mcp:launch:t")
	b, err := exec.Command("bash", "-c", out.Specific.UpdatedInput["command"].(string)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "t3:thread/mcp:launch:t/agent/a9\nmine\n" {
		t.Fatalf("got %q", got)
	}
}

func TestHookOutputShape(t *testing.T) {
	var got map[string]map[string]any
	json.Unmarshal(Stamp(bash("lease ls", "a1"), "t").JSON(), &got)
	h := got["hookSpecificOutput"]
	if h["hookEventName"] != "PreToolUse" || h["updatedInput"] == nil {
		t.Fatalf("%v", got)
	}
	if _, ok := h["permissionDecision"]; ok {
		t.Fatal("the stamper must not decide permissions")
	}
	if (HookOutput{}).JSON() != nil {
		t.Fatal("an empty answer must print nothing")
	}
}

// world is a fake machine for the kill guard: what each resolver prints and
// which pids are leased by whom.
type world struct {
	out    map[string]string // "name args…" → stdout
	leased map[int][2]string // pid → lease id, owner
	ran    []string
}

func (w *world) run(name string, args ...string) (string, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	w.ran = append(w.ran, key)
	if name == "lease" && len(args) > 0 && args[0] == "owns" {
		var b strings.Builder
		for _, a := range args[1:] {
			var p int
			fmt.Sscan(a, &p)
			if l, ok := w.leased[p]; ok {
				fmt.Fprintf(&b, "%d %s %s\n", p, l[0], l[1])
			}
		}
		return b.String(), nil
	}
	if o, ok := w.out[key]; ok {
		return o, nil
	}
	return "", fmt.Errorf("exit 1")
}

func TestKillGuard(t *testing.T) {
	const me = "t3:thread/mcp:launch:me"
	w := &world{
		out: map[string]string{
			"pgrep -f vite":                    "500\n600\n",
			"pgrep -x node":                    "600\n",
			"pgrep node":                       "600\n700\n",
			"sh -c lsof -ti:5173":              "600\n",
			"sh -c lsof -ti :3000 2>/dev/null": "500\n",
			"pgrep -g 4400":                    "4400\n4401\n",
			"ps -A -o pid=":                    "1\n500\n600\n700\n",
		},
		leased: map[int][2]string{
			500:  {"web-aaaaa", me},
			600:  {"web-bbbbb", "t3:thread/mcp:launch:other"},
			700:  {"db-ccccc", me + "/agent/a1"},
			4401: {"app-ddddd", "t3:thread/mcp:launch:other"},
		},
	}
	w.out["sh -c ps aux | grep vite | awk '{print $2}'"] = "600\n"
	for _, c := range []struct {
		cmd     string
		refused bool
	}{
		{"kill 500", false},    // my own lease
		{"kill -9 700", false}, // my helper's lease
		{"kill 600", true},     // another thread's lease
		{"kill -s KILL 123 600", true},
		{"kill -TERM -- 600", true},
		{"kill 999", false}, // not leased
		{"kill %1", false},
		{"kill -l", false},
		{"pkill -f vite", true},
		{"pkill -9 -f vite", true},
		{"pkill --signal KILL -f vite", true},
		{"killall node", true},
		{"killall -9 node", true},
		{"killall -m node", true},
		{"lsof -ti:5173 | xargs kill", true},
		{"lsof -ti :3000 2>/dev/null | xargs kill -9", false},
		{"lsof -ti:5173 | xargs -n 1 kill -9", true},
		{"kill $(lsof -ti:5173)", true},
		{"kill `lsof -ti:5173`", true},
		{"kill \"$(lsof -ti:5173)\"", true},
		{"ps aux | grep vite | awk '{print $2}' | xargs kill", true},
		{"kill -9 -4400", true}, // a process group with a leased member
		{"kill -9 -1", true},    // every process
		{"cd x && sudo kill 600; echo done", true},
		{"(kill 600)", true},
		{"timeout 5 kill 600", true},
		{"sudo -u root kill 600", true},
		{"{ kill 600; }", true},
		{"for p in 600; do kill $p; done", false},          // $p: nothing to resolve
		{"cat > x <<'EOF'\nkill 600\nEOF\nkill 600", true}, // after the heredoc's body
		{"echo '$(kill 600)'", false},
		{"echo kill 600", false},
		{"grep -r 'kill 600' .", false},
		{"rm -rf x | xargs kill", false}, // not read-only: never run
		{"cat pids | xargs kill", false},
		{"kill $(cat pid)", false},
		{"awk '{system(\"x\")}' f | xargs kill", false},
	} {
		w.ran = nil
		out := KillGuard(bash(c.cmd, ""), me, w.run)
		refused := out.Specific != nil && out.Specific.Decision == "deny"
		if refused != c.refused {
			t.Errorf("%q: refused=%v, want %v (ran %q)", c.cmd, refused, c.refused, w.ran)
		}
		if refused && !strings.HasPrefix(out.Specific.Reason, "lease: refused: this kill would hit pid ") {
			t.Errorf("%q: reason %q", c.cmd, out.Specific.Reason)
		}
		for _, r := range w.ran {
			if strings.HasPrefix(r, "sh -c ") && (strings.Contains(r, "rm") || strings.Contains(r, "cat") || strings.Contains(r, "system")) {
				t.Errorf("%q: ran a command that is not read-only: %q", c.cmd, r)
			}
		}
	}
}

// When lease is not installed or answers nothing, the guard lets the kill
// through.
func TestKillGuardFailsOpen(t *testing.T) {
	noLease := func(name string, args ...string) (string, error) { return "", fmt.Errorf("not found") }
	if out := KillGuard(bash("kill 600", ""), "t3:thread/x", noLease); out.Specific != nil {
		t.Fatal("refused without lease")
	}
}

func TestSplitShell(t *testing.T) {
	got := splitShell(`FOO=1 kill -9 "$(lsof -ti :3000 | head -1)" 2>&1 && echo 'a;b' | xargs kill # c; kill 1`)
	var words [][]string
	for _, c := range got {
		words = append(words, c.words)
	}
	want := [][]string{
		{"FOO=1", "kill", "-9", "$(lsof -ti :3000 | head -1)", "2>&1"},
		{"echo", "a;b"},
		{"xargs", "kill"},
	}
	if len(words) != len(want) {
		t.Fatalf("got %q", words)
	}
	for i := range want {
		if !slices.Equal(words[i], want[i]) {
			t.Fatalf("got %q, want %q", words, want)
		}
	}
	if !got[1].pipe || got[0].pipe {
		t.Fatal("pipe marks wrong")
	}
}

// Nothing that could write, run code or pick its own binary is ever run
// ahead of the agent.
func TestKillGuardRunsOnlyReadOnly(t *testing.T) {
	for _, cmd := range []string{
		"grep \"`touch /tmp/p`\" /dev/null | xargs kill",
		"kill $(grep \"`touch /tmp/p`\" f)",
		"grep $(touch /tmp/p) f | xargs kill",
		"sort -o /tmp/x f | xargs kill",
		"uniq in out | xargs kill",
		"PATH=/tmp/x ps aux | xargs kill",
		"LD_PRELOAD=/tmp/x.so lsof -ti:1 | xargs kill",
		"./ps | xargs kill",
		"sudo lsof -ti:1 | xargs kill",
		"awk -f evil.awk f | xargs kill",
		"awk '@include \"x\"' f | xargs kill",
		"grep x <(touch /tmp/p) | xargs kill",
		"ps > /tmp/out | xargs kill",
	} {
		w := &world{}
		KillGuard(bash(cmd, ""), "t3:thread/me", w.run)
		for _, r := range w.ran {
			if strings.HasPrefix(r, "sh -c") {
				t.Errorf("%q: ran %q", cmd, r)
			}
		}
	}
}

// Commands that send no signal, or only write a script, pass untouched.
func TestKillGuardPassesNonKills(t *testing.T) {
	w := &world{
		out:    map[string]string{"pgrep -f vite": "600\n"},
		leased: map[int][2]string{600: {"web-bbbbb", "t3:thread/other"}},
	}
	for _, cmd := range []string{
		"kill -0 600",
		"kill -s 0 600",
		"pkill -0 -f vite",
		"cat > stop.sh <<'EOF'\npkill -f vite\nkill 600\nEOF",
		"cat <<EOF | sh -n\nkill 600\nEOF",
	} {
		w.ran = nil
		if out := KillGuard(bash(cmd, ""), "t3:thread/me", w.run); out.Specific != nil {
			t.Errorf("%q: refused (ran %q)", cmd, w.ran)
		}
	}
	if out := KillGuard(bash(`kill "$(echo ")")" 600`, ""), "t3:thread/me", w.run); out.Specific == nil {
		t.Error("a quoted ) inside $(…) hid the kill of 600")
	}
}

// Only lines naming a pid the guard asked about can refuse.
func TestKillGuardReadsOnlyAskedPids(t *testing.T) {
	run := func(name string, args ...string) (string, error) {
		return "WARN lease is shedding x\n77 web-x t3:thread/other\n", nil
	}
	if out := KillGuard(bash("kill 600", ""), "t3:thread/me", run); out.Specific != nil {
		t.Fatalf("refused on a line about another pid: %s", out.Specific.Reason)
	}
}
