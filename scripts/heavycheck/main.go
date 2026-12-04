// Command heavycheck runs lease-t3's heavy guard over the Bash commands of
// Claude Code transcripts and prints what it would refuse, so a change to
// heavy.toml is checked against real work before it blocks any.
//
//	go run ./scripts/heavycheck                       # ~/.claude*/projects, the last 7 days
//	go run ./scripts/heavycheck -days 1 -config f.toml -all
//	go run ./scripts/heavycheck -cmd 'go test ./...'  # one command
//	go run ./scripts/heavycheck -dump refused.jsonl   # every refused command, with its answer
//
// It prints the unique commands read, how many each refusal covers, and up
// to -sample refusals per program (-all: every one), each as its cause.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/t3/hooks"
)

func main() {
	root, _ := config.Root()
	file := flag.String("config", hooks.HeavyFile(root), "heavy.toml to check")
	days := flag.Float64("days", 7, "read transcripts written in the last DAYS")
	sample := flag.Int("sample", 5, "refused commands shown per program")
	all := flag.Bool("all", false, "show every refused command")
	one := flag.String("cmd", "", "check one command and print its answer")
	dump := flag.String("dump", "", "write each refused command and its answer to FILE, one JSON object a line")
	flag.Parse()
	h, err := hooks.LoadHeavy(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, "heavycheck:", err)
		os.Exit(1)
	}
	if *one != "" {
		fmt.Println(reason(h, *one))
		return
	}
	dirs := flag.Args()
	if len(dirs) == 0 {
		home, _ := os.UserHomeDir()
		dirs, _ = filepath.Glob(filepath.Join(home, ".claude*", "projects"))
	}
	cmds := read(dirs, time.Now().Add(-time.Duration(*days*24)*time.Hour))
	var dumped *json.Encoder
	if *dump != "" {
		f, err := os.Create(*dump)
		if err != nil {
			fmt.Fprintln(os.Stderr, "heavycheck:", err)
			os.Exit(1)
		}
		defer f.Close()
		dumped = json.NewEncoder(f)
	}
	byProgram := map[string][]string{}
	refused := 0
	for _, c := range cmds {
		r := reason(h, c)
		if r == "" {
			continue
		}
		refused++
		if dumped != nil {
			dumped.Encode(map[string]string{"cmd": c, "reason": r})
		}
		cause := strings.SplitN(strings.TrimPrefix(r, "lease: refused: "), "; next: ", 2)[0]
		key := cause
		if i := strings.Index(cause, ": "); i >= 0 {
			key = cause[:i] + ": " + filepath.Base(strings.Fields(cause[i+2:] + " ?")[0])
		}
		byProgram[key] = append(byProgram[key], cause)
	}
	fmt.Printf("%d unique Bash commands, %d refused (%.2f%%)\n", len(cmds), refused, 100*float64(refused)/float64(max(1, len(cmds))))
	keys := slices.Collect(func(yield func(string) bool) {
		for k := range byProgram {
			if !yield(k) {
				return
			}
		}
	})
	slices.SortFunc(keys, func(a, b string) int { return len(byProgram[b]) - len(byProgram[a]) })
	for _, k := range keys {
		fmt.Printf("\n%5d  %s\n", len(byProgram[k]), k)
		for i, c := range byProgram[k] {
			if !*all && i >= *sample {
				break
			}
			fmt.Printf("       %s\n", oneLine(c))
		}
	}
}

func reason(h hooks.Heavy, cmd string) string {
	out := hooks.HeavyGuard(hooks.HookInput{ToolName: "Bash", ToolInput: map[string]any{"command": cmd}}, h)
	if out.Specific == nil {
		return ""
	}
	var m map[string]map[string]string
	json.Unmarshal(out.JSON(), &m)
	return m["hookSpecificOutput"]["permissionDecisionReason"]
}

// read returns the unique Bash commands of every transcript under dirs
// written since.
func read(dirs []string, since time.Time) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".jsonl") {
				return nil
			}
			if info, err := e.Info(); err != nil || info.ModTime().Before(since) {
				return nil
			}
			f, err := os.Open(p)
			if err != nil {
				return nil
			}
			defer f.Close()
			sc := bufio.NewScanner(f)
			sc.Buffer(nil, 64<<20)
			for sc.Scan() {
				if !strings.Contains(sc.Text(), `"Bash"`) {
					continue
				}
				var line struct {
					Message struct {
						Content json.RawMessage `json:"content"`
					} `json:"message"`
				}
				if json.Unmarshal(sc.Bytes(), &line) != nil {
					continue
				}
				var blocks []struct {
					Type, Name string
					Input      struct{ Command string }
				}
				if json.Unmarshal(line.Message.Content, &blocks) != nil {
					continue
				}
				for _, b := range blocks {
					if b.Type == "tool_use" && b.Name == "Bash" && b.Input.Command != "" && !seen[b.Input.Command] {
						seen[b.Input.Command] = true
						out = append(out, b.Input.Command)
					}
				}
			}
			return nil
		})
	}
	return out
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	if len(s) > 200 {
		s = s[:197] + "…"
	}
	return s
}
