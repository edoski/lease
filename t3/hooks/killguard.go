package hooks

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/t3"
	"github.com/edoski/lease/wire"
)

// Runner runs a read-only command and returns its standard output. The hook
// gives it a short timeout; tests give it a fake.
type Runner func(name string, args ...string) (string, error)

// KillGuard is the kill guard: it resolves the pids a Bash command would
// signal through kill, pkill, killall or `… | xargs kill`, asks `lease owns`
// who holds them, and refuses only a kill that would hit a leased process of
// another owner. caller is the calling agent's owner. Anything it cannot
// resolve it lets through.
func KillGuard(in HookInput, caller string, run Runner) HookOutput {
	cmd, ok := in.command()
	if !ok {
		return HookOutput{}
	}
	pids := killTargets(cmd, run)
	if len(pids) == 0 {
		return HookOutput{}
	}
	args := []string{"owns"}
	for _, p := range pids {
		args = append(args, strconv.Itoa(p))
	}
	out, err := run("lease", args...)
	if err != nil {
		return HookOutput{}
	}
	for _, line := range strings.Split(out, "\n") {
		o, ok := wire.ParseOwned(line)
		if !ok || !slices.Contains(pids, o.Pid) || sameOwner(caller, o.Owner) {
			continue
		}
		rf := &core.Refusal{Class: core.ClassRefused, Cause: fmt.Sprintf("this kill would hit pid %d of lease %s, owned by %s", o.Pid, o.Lease, o.Owner),
			Next: fmt.Sprintf("lease why %d, or leave it to its owner", o.Pid)}
		return HookOutput{&hookSpecific{Event: "PreToolUse", Decision: "deny", Reason: rf.Line()}}
	}
	return HookOutput{}
}

// sameOwner: a thread and its helpers count as one owner, so an agent may
// stop what its own thread leased.
func sameOwner(caller, target string) bool {
	if caller == target {
		return true
	}
	a, err1 := t3.ParseOwner(caller)
	b, err2 := t3.ParseOwner(target)
	return err1 == nil && err2 == nil && a.Thread == b.Thread
}

func killTargets(cmd string, run Runner) []int {
	var pids []int
	for _, pl := range pipelines(splitShell(cmd)) {
		for i, c := range pl {
			a := argv(c.words)
			if len(a) == 0 {
				continue
			}
			switch base(a[0]) {
			case "kill":
				pids = append(pids, killArgs(a[1:], run)...)
			case "pkill":
				if len(a) > 1 && a[1] == "-0" {
					continue // a liveness probe
				}
				pids = append(pids, pgrep(run, pkillArgs(a[1:])...)...)
			case "killall":
				for _, args := range killallArgs(a[1:]) {
					pids = append(pids, pgrep(run, args...)...)
				}
			case "xargs":
				if i > 0 && xargsKills(a[1:]) && resolvable(pl[:i]) {
					out, _ := run("sh", "-c", cmd[pl[0].start:pl[i-1].end])
					pids = append(pids, ints(out)...)
				}
			}
		}
	}
	slices.Sort(pids)
	return slices.Compact(pids)
}

// killArgs reads kill's operands: pids, `-<n>` process groups after the
// signal, and `$(…)` substitutions of read-only commands.
func killArgs(args []string, run Runner) []int {
	var pids []int
	opts := true
	for i := 0; i < len(args); i++ {
		w := args[i]
		if opts && w == "--" {
			opts = false
			continue
		}
		if opts && strings.HasPrefix(w, "-") && i == 0 {
			if w == "-l" || w == "-L" || w == "-0" || w == "-SIG0" {
				return nil // a list or a liveness probe: no signal sent
			}
			if w == "-s" || w == "-n" {
				if i+1 < len(args) && args[i+1] == "0" {
					return nil
				}
				i++
			}
			continue
		}
		opts = false
		switch {
		case strings.HasPrefix(w, "$(") && strings.HasSuffix(w, ")"):
			pids = append(pids, substitution(w[2:len(w)-1], run)...)
		case w == "-1":
			out, _ := run("ps", "-A", "-o", "pid=")
			pids = append(pids, ints(out)...)
		case strings.HasPrefix(w, "-"):
			if g, err := strconv.Atoi(w[1:]); err == nil && g > 0 {
				pids = append(pids, pgrep(run, "-g", strconv.Itoa(g))...)
			}
		default:
			if p, err := strconv.Atoi(w); err == nil && p > 0 {
				pids = append(pids, p)
			}
		}
	}
	return pids
}

func substitution(inner string, run Runner) []int {
	cmds := splitShell(inner)
	pls := pipelines(cmds)
	if len(pls) != 1 || !resolvable(pls[0]) {
		return nil
	}
	out, _ := run("sh", "-c", inner)
	return ints(out)
}

var signalArg = regexp.MustCompile(`^-([0-9]+|SIG[A-Z0-9]+|[A-Z]{2,}[A-Z0-9]*)$`)

// pkillArgs turns pkill's arguments into pgrep's: the same matching, minus
// the signal.
func pkillArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case i == 0 && signalArg.MatchString(w):
		case w == "--signal":
			i++
		case strings.HasPrefix(w, "--signal="), w == "-I":
		default:
			out = append(out, w)
		}
	}
	return out
}

// killallArgs turns killall's arguments into one pgrep per name: exact
// names, or patterns with -m (macOS) or -r (Linux).
func killallArgs(args []string) [][]string {
	regex := false
	var names []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w == "-m" || w == "-r" || w == "--regexp":
			regex = true
		case w == "-s" || w == "-u" || w == "-t" || w == "-c" || w == "--signal" || w == "--user" || w == "-o" || w == "-y":
			i++
		case strings.HasPrefix(w, "-"):
		default:
			names = append(names, w)
		}
	}
	var out [][]string
	for _, n := range names {
		if regex {
			out = append(out, []string{n})
		} else {
			out = append(out, []string{"-x", n})
		}
	}
	return out
}

func pgrep(run Runner, args ...string) []int {
	if len(args) == 0 {
		return nil
	}
	out, _ := run("pgrep", args...)
	return ints(out)
}

// xargsKills: the command xargs runs is kill.
func xargsKills(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch w := args[i]; {
		case w == "-I" || w == "-n" || w == "-L" || w == "-P" || w == "-s" || w == "-d" || w == "-E" || w == "-J" || w == "-R":
			i++
		case !strings.HasPrefix(w, "-"):
			return base(w) == "kill"
		}
	}
	return false
}

// resolvable: every command only reads, so the guard may run it ahead of
// the agent to learn the pids. Each stage is a bare allowlisted tool, found
// on PATH, with no assignment prefix, substitution or redirect to a file.
func resolvable(cmds []simple) bool {
	for _, c := range cmds {
		if len(c.words) == 0 || !readOnly[c.words[0]] {
			return false
		}
		for _, w := range c.words {
			if strings.ContainsAny(w, "`") || strings.Contains(w, "$(") || strings.Contains(w, "<(") ||
				(strings.Contains(w, ">") && !harmlessRedirect[w]) {
				return false
			}
		}
		if c.words[0] == "awk" {
			for _, w := range c.words[1:] {
				if w == "-f" || strings.HasPrefix(w, "--") || strings.HasPrefix(w, "-i") || strings.HasPrefix(w, "-l") || strings.HasPrefix(w, "-E") ||
					strings.Contains(w, "system") || strings.Contains(w, "getline") || strings.Contains(w, "|") || strings.Contains(w, "@") {
					return false
				}
			}
		}
	}
	return true
}

var readOnly = map[string]bool{
	"lsof": true, "pgrep": true, "pidof": true, "ps": true, "grep": true, "egrep": true, "fgrep": true,
	"awk": true, "cut": true, "head": true, "tail": true, "tr": true,
}

var harmlessRedirect = map[string]bool{">/dev/null": true, "2>/dev/null": true, "2>&1": true, "&>/dev/null": true}

// ints reads every positive integer field, as xargs would hand them to kill.
func ints(out string) []int {
	var pids []int
	for _, line := range strings.Split(out, "\n") {
		for _, f := range strings.Fields(line) {
			if p, err := strconv.Atoi(f); err == nil && p > 0 {
				pids = append(pids, p)
			}
		}
	}
	return pids
}
