package hooks

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/edoski/lease/core"
)

// HeavyFile is the heavy guard's config under lease's root. It is the
// user's, never lease's: lease names no project and no tool of its own.
func HeavyFile(root core.AbsPath) string { return filepath.Join(string(root), "heavy.toml") }

// Heavy is the commands that run only under `lease run`: each is a
// command's words, as globs, its program first. A heavy command with any
// light word (`--help`, `--dry-run`) only asks, and passes.
type Heavy struct {
	commands [][]string
	light    []string
}

// LoadHeavy reads and checks a heavy.toml: `commands`, a list of command
// lines, each one simple command whose words are globs (path.Match), and
// `light`, words that make a command light.
func LoadHeavy(file string) (Heavy, error) {
	var f struct {
		Commands []string `toml:"commands"`
		Light    []string `toml:"light"`
	}
	md, err := toml.DecodeFile(file, &f)
	if err != nil {
		return Heavy{}, err
	}
	if un := md.Undecoded(); len(un) > 0 {
		return Heavy{}, fmt.Errorf("%s: unknown key %s", file, un[0])
	}
	var h Heavy
	for _, c := range f.Commands {
		cmds := splitShell(c)
		if len(cmds) != 1 {
			return Heavy{}, fmt.Errorf("%s: %q is not one command", file, c)
		}
		for _, w := range cmds[0].words {
			if _, err := path.Match(w, ""); err != nil {
				return Heavy{}, fmt.Errorf("%s: %q: %v", file, c, err)
			}
		}
		h.commands = append(h.commands, cmds[0].words)
	}
	h.light = f.Light
	return h, nil
}

// LeaseEnv is lease's own environment: the variables its binaries read to
// find their root and their machine. Setting one points lease elsewhere.
// LEASE_OWNER is not one: the stamper and the owner rules set it.
var LeaseEnv = []string{"LEASE_ROOT", "LEASE_FAULT_CTL", "LEASE_UNIT_PREFIX"}

// HeavyGuard refuses a Bash command that runs heavy work outside `lease
// run`, or that sets lease's own environment, unless the line carries
// `# lease:light <reason>`. It reads the command's structure: pipelines,
// lists, subshells, `sh -c` and `eval` scripts, substitutions and wrappers
// such as timeout or env all count, and `lease run … --` covers only the
// command it wraps.
func HeavyGuard(in HookInput, h Heavy) HookOutput {
	cmd, ok := in.command()
	if !ok {
		return HookOutput{}
	}
	g := &guard{h: h}
	cmds, notes := parseShell(cmd)
	for _, c := range cmds {
		g.top = c
		g.simple(c, false, outer)
	}
	var heavy, env []finding
	unreasoned := false
	for _, f := range g.found {
		switch light(cmd, f.top, notes) {
		case lightOK:
			continue
		case lightBare:
			unreasoned = true
		}
		if f.env != "" {
			env = append(env, f)
		} else {
			heavy = append(heavy, f)
		}
	}
	var rf *core.Refusal
	switch {
	case len(env) > 0:
		rf = &core.Refusal{Class: core.ClassRefused,
			Cause: "this command sets " + env[0].env + ", lease's own variable, which points lease away from this machine's work",
			Next:  "drop " + env[0].env + "=…: every run goes through the machine's lease, as `lease run -- <cmd>`"}
	case len(heavy) > 0:
		rf = &core.Refusal{Class: core.ClassRefused,
			Cause: "heavy work outside lease run: " + excerpt(heavy[0].words),
			Next:  fix(cmd, heavy)}
	default:
		return HookOutput{}
	}
	reason := rf.Line()
	if unreasoned {
		reason += " (a `# lease:light` comment needs a reason after it)"
	}
	return HookOutput{&hookSpecific{Event: "PreToolUse", Decision: "deny", Reason: reason}}
}

// A finding: heavy words outside lease run, or env, a lease variable set.
// top is the line's simple command it sits in; at is where in that command
// `lease run --` would go, or -1 when it cannot (inside a substitution).
type finding struct {
	top   simple
	at    int
	words []string
	env   string
}

type guard struct {
	h     Heavy
	top   simple
	found []finding
}

// outer: a command of the line itself, where `lease run --` goes before its
// own words; a nested script's commands take the at of the command holding
// the script, and a substitution's none (-1).
const outer = -2

// simple reads one simple command. leased: an enclosing `lease run` covers
// it.
func (g *guard) simple(c simple, leased bool, at int) {
	for _, inner := range c.subs {
		g.script(inner, leased, -1)
	}
	words := c.words
	for i := 0; i < len(words); {
		w := words[i]
		if name, ok := assignment(w); ok {
			g.env(name)
			i++
			continue
		}
		if keywords[w] {
			i++
			continue
		}
		if redirect.MatchString(w) {
			i++
			if redirectOp.MatchString(w) {
				i++ // its target
			}
			continue
		}
		if at == outer && !builtinRunner[base(w)] {
			at = c.pos[i] // lease run execs a program: it goes after exec, command or eval
		}
		switch base(w) {
		case "export", "declare", "typeset", "local", "readonly":
			for _, a := range words[i+1:] {
				if name, ok := assignment(a); ok {
					g.env(name)
				}
			}
			return
		case "eval":
			if at == outer && i+1 < len(words) {
				at = c.pos[i+1]
			}
			g.script(strings.Join(words[i+1:], " "), leased, max(at, -1))
			return
		case "lease":
			// lease run admits what follows its --; lease exec runs it in a
			// lease's unit, unadmitted, so that is read as unleased.
			if i+1 < len(words) && (words[i+1] == "run" || words[i+1] == "exec") {
				if j := slices.Index(words[i+2:], "--"); j >= 0 {
					leased = leased || words[i+1] == "run"
					i += j + 3
					continue
				}
			}
			return
		case "sh", "bash", "zsh", "dash":
			for _, s := range shellScripts(c, words[i+1:]) {
				g.script(s, leased, max(at, -1))
			}
			return
		case "command":
			if i+1 < len(words) && (words[i+1] == "-v" || words[i+1] == "-V") {
				return // a lookup, not a run
			}
		}
		if n, ok := wrapper(words[i:], g.env); ok {
			i += n
			continue
		}
		if !leased && g.heavy(words[i:]) {
			g.found = append(g.found, finding{top: g.top, at: max(at, -1), words: words[i:]})
		}
		return
	}
}

// script reads a nested script: an `sh -c` argument, an eval, a
// substitution. Its findings take `lease run --` at at, the place in the
// line's command that holds the script, or nowhere (-1).
func (g *guard) script(s string, leased bool, at int) {
	cmds, _ := parseShell(s)
	for _, c := range cmds {
		g.simple(c, leased, at)
	}
}

func (g *guard) env(name string) {
	if slices.Contains(LeaseEnv, name) {
		g.found = append(g.found, finding{top: g.top, at: -1, env: name})
	}
}

// heavy: argv's program matches a command's first word, and its other words
// follow in argv in order, with only flags and their values between them
// (`pnpm --filter web test` is `pnpm test`; `pnpm x --to test` is not). A
// word matches by glob, whole or by its base name.
func (g *guard) heavy(argv []string) bool {
	for _, w := range argv[1:] {
		if slices.Contains(g.h.light, w) {
			return false
		}
	}
next:
	for _, c := range g.h.commands {
		if !wordMatch(c[0], argv[0]) {
			continue
		}
		rest := c[1:]
		for i := 1; i < len(argv) && len(rest) > 0; i++ {
			w := argv[i]
			switch {
			case wordMatch(rest[0], w):
				rest = rest[1:]
			case strings.HasPrefix(w, "-"):
			case strings.HasPrefix(argv[i-1], "-") && !strings.Contains(argv[i-1], "="):
				// a flag's value
			default:
				continue next
			}
		}
		if len(rest) == 0 {
			return true
		}
	}
	return false
}

func wordMatch(glob, w string) bool {
	if ok, _ := path.Match(glob, w); ok {
		return true
	}
	ok, _ := path.Match(glob, base(w))
	return ok
}

var builtinRunner = map[string]bool{"exec": true, "command": true, "eval": true}

// shellScripts finds what a shell runs: the script of `sh -c SCRIPT`,
// `bash -lc SCRIPT` or `bash --login -o pipefail -c -- SCRIPT`, or, with no
// script file, what it reads on stdin from a heredoc or a here-string.
func shellScripts(c simple, args []string) []string {
	dashC := false
	var stdin []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w == "-o" || w == "+o" || w == "-O" || w == "+O":
			i++
		case w == "<<<" && i+1 < len(args):
			stdin = append(stdin, args[i+1])
			i++
		case strings.HasPrefix(w, "<<<"):
			stdin = append(stdin, w[3:])
		case redirect.MatchString(w):
			if redirectOp.MatchString(w) {
				i++
			}
		case strings.HasPrefix(w, "--"):
		case strings.HasPrefix(w, "-") || strings.HasPrefix(w, "+"):
			dashC = dashC || (w[0] == '-' && strings.Contains(w, "c"))
		case dashC:
			return []string{w}
		default:
			return nil // a script file
		}
	}
	if dashC {
		return nil
	}
	if c.stdin != "" {
		stdin = append(stdin, c.stdin)
	}
	return stdin
}

type lightMark int

const (
	lightNone lightMark = iota
	lightOK             // `# lease:light <reason>` on the finding's line
	lightBare           // `# lease:light` with no reason
)

var lightRe = regexp.MustCompile(`^\s*lease:light\b\s*(.*)$`)

// light reads the escape hatch: a `# lease:light <reason>` comment on the
// line of the command a finding sits in.
func light(src string, top simple, notes []comment) lightMark {
	end := len(src)
	if j := strings.IndexByte(src[top.end:], '\n'); j >= 0 {
		end = top.end + j
	}
	mark := lightNone
	for _, n := range notes {
		if n.at < top.start || n.at >= end {
			continue
		}
		if m := lightRe.FindStringSubmatch(n.text); m != nil {
			if strings.TrimSpace(m[1]) != "" {
				return lightOK
			}
			mark = lightBare
		}
	}
	return mark
}

// fix is the refusal's next step: the line with `lease run --` before each
// heavy command, when it is short enough to read and every finding has a
// place for it.
func fix(src string, found []finding) string {
	const quiet = "; for a timing run, `lease run --quiet --` instead"
	var at []int
	for _, f := range found {
		if f.at < 0 {
			return "put `lease run --` before `" + excerpt(f.words) + "`" + quiet
		}
		at = append(at, f.at)
	}
	slices.Sort(at)
	at = slices.Compact(at)
	var b strings.Builder
	prev := 0
	for _, a := range at {
		b.WriteString(src[prev:a])
		b.WriteString("lease run -- ")
		prev = a
	}
	b.WriteString(src[prev:])
	if b.Len() > 600 || strings.Contains(b.String(), "\n") {
		return "put `lease run --` before `" + excerpt(found[0].words) + "`" + quiet
	}
	return "run `" + b.String() + "`" + quiet
}

// excerpt is a command's words up to its first redirect, at most 120 bytes.
func excerpt(words []string) string {
	if i := slices.IndexFunc(words, redirect.MatchString); i > 0 {
		words = words[:i]
	}
	s := strings.Join(words, " ")
	if len(s) > 120 {
		s = s[:117] + "…"
	}
	return s
}
