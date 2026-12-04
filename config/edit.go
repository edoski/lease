package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Change is one edit of the machine config: Add or Put.
type Change interface {
	// edit applies the change to the config's text, and to want, the
	// config decoded; done reports it already holds.
	edit(text string, want map[string]any) (out string, done bool, err error)
}

// Add makes Value one of the strings in the array Table.Key, written as
// Fresh when the key is absent: lease-t3's owner entry and drop_env, and
// setup's owner source.
type Add struct {
	Table, Key, Value string
	Fresh             []string
}

// Put makes the string Table.Key Value: setup's [pg.bin] folder for a
// major.
type Put struct{ Table, Key, Value string }

// Edit makes the changes to the machine config at path, creating it if it
// is missing. It edits the text in place, so comments and order survive,
// and writes only when the edited text decodes to the old config with
// exactly the changes, and Load would take it: then atomically (a temp
// file, fsync, rename), through a symlink to the file it names. It writes
// all the changes or none, and reports whether it changed anything.
func Edit(path string, changes ...Change) (bool, error) {
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	want := map[string]any{}
	if _, err := toml.Decode(string(old), &want); err != nil {
		return false, fmt.Errorf("%s: %v", path, err)
	}
	text := string(old)
	for _, c := range changes {
		out, done, err := c.edit(text, want)
		if err != nil {
			return false, fmt.Errorf("%s: %v", path, err)
		}
		if !done {
			text = out
		}
	}
	if text == string(old) {
		return false, nil
	}
	got := map[string]any{}
	if _, err := toml.Decode(text, &got); err != nil || !reflect.DeepEqual(got, want) {
		return false, fmt.Errorf("%s: its layout is not one lease can edit safely; make these changes by hand: %s", path, describe(changes))
	}
	if _, err := parse([]byte(text)); err != nil {
		return false, fmt.Errorf("%s: the edit would make a config lease refuses, so it is left as it was: %v", path, err)
	}
	return true, writeAtomic(path, []byte(text))
}

func describe(changes []Change) string {
	var out []string
	for _, c := range changes {
		switch c := c.(type) {
		case Add:
			out = append(out, fmt.Sprintf("[%s] %s = [..., %q]", c.Table, c.Key, c.Value))
		case Put:
			out = append(out, fmt.Sprintf("[%s] %s = %q", c.Table, c.Key, c.Value))
		}
	}
	return strings.Join(out, " and ")
}

func (a Add) edit(text string, want map[string]any) (string, bool, error) {
	t, err := tableAt(want, a.Table)
	if err != nil {
		return "", false, err
	}
	cur, set := t[a.Key]
	if !set {
		t[a.Key] = toAny(a.Fresh)
		out, err := insert(text, a.Table, a.Key, tomlArray(a.Fresh))
		return out, false, err
	}
	arr, ok := cur.([]any)
	if !ok {
		return "", false, fmt.Errorf("%s.%s is not an array", a.Table, a.Key)
	}
	for _, x := range arr {
		if _, ok := x.(string); !ok {
			return "", false, fmt.Errorf("%s.%s holds a non-string", a.Table, a.Key)
		}
	}
	if slices.Contains(arr, any(a.Value)) {
		return text, true, nil
	}
	t[a.Key] = append(slices.Clone(arr), a.Value)
	start, end, err := valueSpan(text, a.Table, a.Key)
	if err != nil {
		return "", false, err
	}
	rest := text[start:end]
	if !strings.HasPrefix(rest, "[") {
		return "", false, fmt.Errorf("%s.%s is not an array lease can edit", a.Table, a.Key)
	}
	closeAt := closingBracket(text, start)
	if closeAt < 0 {
		return "", false, fmt.Errorf("%s.%s is not an array lease can edit", a.Table, a.Key)
	}
	ins := strconv.Quote(a.Value)
	if strings.TrimSpace(text[start+1:closeAt]) != "" {
		trimmed := strings.TrimRight(text[:closeAt], " \t\n")
		if strings.HasSuffix(trimmed, ",") { // after a trailing comma
			ins = " " + ins
		} else { // after the last element's end
			ins = ", " + ins
		}
		closeAt = len(trimmed)
	}
	return text[:closeAt] + ins + text[closeAt:], false, nil
}

func (p Put) edit(text string, want map[string]any) (string, bool, error) {
	t, err := tableAt(want, p.Table)
	if err != nil {
		return "", false, err
	}
	cur, set := t[p.Key]
	if set && cur == any(p.Value) {
		return text, true, nil
	}
	t[p.Key] = p.Value
	if !set {
		out, err := insert(text, p.Table, p.Key, strconv.Quote(p.Value))
		return out, false, err
	}
	if _, ok := cur.(string); !ok {
		return "", false, fmt.Errorf("%s.%s is not a string", p.Table, p.Key)
	}
	start, _, err := valueSpan(text, p.Table, p.Key)
	if err != nil {
		return "", false, err
	}
	end := closingQuote(text, start)
	if end < 0 {
		return "", false, fmt.Errorf("%s.%s is not a string lease can edit", p.Table, p.Key)
	}
	return text[:start] + strconv.Quote(p.Value) + text[end+1:], false, nil
}

// tableAt is the decoded table named by a dotted name, made when absent.
func tableAt(m map[string]any, table string) (map[string]any, error) {
	for _, part := range strings.Split(table, ".") {
		v, ok := m[part]
		if !ok {
			sub := map[string]any{}
			m[part] = sub
			m = sub
			continue
		}
		sub, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s is not a table", table)
		}
		m = sub
	}
	return m, nil
}

var header = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9_.-]+)\s*\]\s*(#.*)?$`)

// section is the lines of text's [table] section, from its header to the
// next header: start < 0 when it has none.
func section(text, table string) (lines []string, start, end int) {
	lines = strings.SplitAfter(text, "\n")
	start, end = -1, len(lines)
	for i, l := range lines {
		m := header.FindStringSubmatch(strings.TrimRight(l, "\n"))
		switch {
		case m != nil && start < 0 && m[1] == table:
			start = i
		case start >= 0 && i > start && strings.HasPrefix(strings.TrimSpace(l), "["):
			return lines, start, i
		}
	}
	return lines, start, end
}

func keyRe(key string) *regexp.Regexp {
	return regexp.MustCompile(`^\s*(` + regexp.QuoteMeta(key) + `|"` + regexp.QuoteMeta(key) + `")\s*=\s*`)
}

// valueSpan is where key's value starts in its section's line, and where
// that line ends.
func valueSpan(text, table, key string) (int, int, error) {
	lines, start, end := section(text, table)
	if start < 0 {
		return 0, 0, fmt.Errorf("%s.%s is set outside a [%s] header", table, key, table)
	}
	re := keyRe(key)
	for i := start + 1; i < end; i++ {
		if m := re.FindStringIndex(lines[i]); m != nil {
			off := len(strings.Join(lines[:i], ""))
			return off + m[1], off + len(lines[i]), nil
		}
	}
	return 0, 0, fmt.Errorf("%s.%s is set in a form lease cannot find", table, key)
}

// insert writes "key = value" as the first line of [table], or the table
// at the end with it.
func insert(text, table, key, value string) (string, error) {
	line := tomlKey(key) + " = " + value + "\n"
	lines, start, _ := section(text, table)
	if start < 0 {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if text != "" {
			text += "\n"
		}
		return text + "[" + table + "]\n" + line, nil
	}
	pos := len(strings.Join(lines[:start+1], ""))
	if !strings.HasSuffix(text[:pos], "\n") {
		return text[:pos] + "\n" + line + text[pos:], nil
	}
	return text[:pos] + line + text[pos:], nil
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func tomlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

// closingBracket finds the `]` closing the array that opens at s[open],
// skipping strings and comments.
func closingBracket(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			if i = closingQuote(s, i); i < 0 {
				return -1
			}
		case '\'':
			if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// closingQuote finds the `"` closing the basic string that opens at s[open].
func closingQuote(s string, open int) int {
	if open >= len(s) || s[open] != '"' {
		return -1
	}
	for i := open + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		case '\n':
			return -1
		}
	}
	return -1
}

func tomlArray(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = strconv.Quote(v)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// writeAtomic replaces the file a symlinked config points at, never the
// link: a temp file beside it, synced, then renamed over it, its mode kept
// (0600 for a new file).
func writeAtomic(path string, b []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
