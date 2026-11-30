package t3

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// OwnerEntry is the machine-config owner entry for T3 threads (§2.3).
const OwnerEntry = "t3:thread/$T3CODE_THREAD_ID"

// The installer's two machine-config lines: the owner entry, and the variable
// every spawn drops so T3's port discovery never files a leased listener
// under a thread (P5).
var installs = []struct {
	table, key, value string
	fresh             []string // the whole array when the key is absent
}{
	{"owner", "from", OwnerEntry, []string{"$LEASE_OWNER", OwnerEntry}},
	{"spawn", "drop_env", "T3CODE_THREAD_ID", []string{"T3CODE_THREAD_ID"}},
}

// Install adds the two lines to the machine config at path, creating it if
// needed. It edits the text in place, so comments and order survive, and
// writes only after the edited file parses to the old config plus exactly the
// two values. It reports whether it changed anything.
func Install(path string) (bool, error) {
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	before := map[string]any{}
	if _, err := toml.Decode(string(old), &before); err != nil {
		return false, fmt.Errorf("%s: %v", path, err)
	}
	text := string(old)
	want := deepCopy(before)
	for _, in := range installs {
		cur, err := stringsAt(before, in.table, in.key)
		if err != nil {
			return false, fmt.Errorf("%s: %v", path, err)
		}
		if slices.Contains(cur, in.value) {
			continue
		}
		if text, err = addValue(text, in.table, in.key, in.value, in.fresh, cur != nil); err != nil {
			return false, fmt.Errorf("%s: %v", path, err)
		}
		t, _ := want[in.table].(map[string]any)
		if t == nil {
			t = map[string]any{}
			want[in.table] = t
		}
		if cur == nil {
			t[in.key] = toAny(in.fresh)
		} else {
			t[in.key] = append(toAny(cur), in.value)
		}
	}
	if text == string(old) {
		return false, nil
	}
	after := map[string]any{}
	if _, err := toml.Decode(text, &after); err != nil || !reflect.DeepEqual(after, want) {
		return false, fmt.Errorf("%s: its layout is not one the installer can edit safely; add by hand: [owner] from = [..., %q] and [spawn] drop_env = [..., %q]", path, OwnerEntry, "T3CODE_THREAD_ID")
	}
	return true, writeAtomic(path, []byte(text))
}

func stringsAt(m map[string]any, table, key string) ([]string, error) {
	t, ok := m[table]
	if !ok {
		return nil, nil
	}
	tm, ok := t.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a table", table)
	}
	v, ok := tm[key]
	if !ok {
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s is not an array", table, key)
	}
	out := []string{}
	for _, x := range arr {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s holds a non-string", table, key)
		}
		out = append(out, s)
	}
	return out, nil
}

var header = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9_-]+)\s*\]\s*(#.*)?$`)

// addValue appends value to the array table.key, or writes the key with
// fresh, or the table with it.
func addValue(text, table, key, value string, fresh []string, exists bool) (string, error) {
	lines := strings.SplitAfter(text, "\n")
	start := -1
	for i, l := range lines {
		if m := header.FindStringSubmatch(strings.TrimRight(l, "\n")); m != nil && m[1] == table {
			start = i
			break
		}
	}
	freshLine := key + " = " + tomlArray(fresh) + "\n"
	if start < 0 {
		if exists {
			return "", errors.New(table + "." + key + " is set outside a [" + table + "] header")
		}
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if text != "" {
			text += "\n"
		}
		return text + "[" + table + "]\n" + freshLine, nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
			end = i
			break
		}
	}
	keyRe := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=`)
	for i := start + 1; i < end; i++ {
		if !keyRe.MatchString(lines[i]) {
			continue
		}
		rest := strings.Join(lines[i:], "")
		off := len(strings.Join(lines[:i], ""))
		open := strings.IndexByte(rest, '[')
		closeAt := closingBracket(rest, open)
		if open < 0 || closeAt < 0 {
			return "", errors.New(table + "." + key + " is not an array the installer can edit")
		}
		inner := strings.TrimSpace(rest[open+1 : closeAt])
		ins := fmt.Sprintf("%q", value)
		if inner != "" {
			ins = ", " + ins
			// before a trailing comma or the last element's end
			trimmed := strings.TrimRight(rest[:closeAt], " \t\n")
			if strings.HasSuffix(trimmed, ",") {
				ins = " " + fmt.Sprintf("%q", value)
			}
			closeAt = len(trimmed)
		}
		return text[:off+closeAt] + ins + text[off+closeAt:], nil
	}
	if exists {
		return "", errors.New(table + "." + key + " is set in a form the installer can't find")
	}
	pos := len(strings.Join(lines[:start+1], ""))
	if !strings.HasSuffix(text[:pos], "\n") {
		return text[:pos] + "\n" + freshLine + text[pos:], nil
	}
	return text[:pos] + freshLine + text[pos:], nil
}

// closingBracket finds the `]` closing the array that opens at s[open],
// skipping strings and comments.
func closingBracket(s string, open int) int {
	if open < 0 {
		return -1
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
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

func tomlArray(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = fmt.Sprintf("%q", v)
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

func deepCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			v = deepCopy(sub)
		}
		out[k] = v
	}
	return out
}

// writeAtomic replaces the file a symlinked config points at, never the
// link, and syncs the new file before the rename.
func writeAtomic(path string, b []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o644)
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
