package hooks

import "strings"

// A simple command of a Bash command line: its words, unquoted, where each
// word starts, and its span in the original text. Pipe: its output feeds the
// next command.
type simple struct {
	words      []string
	pos        []int
	subs       []string // the scripts of its substitutions the shell runs
	start, end int
	pipe       bool
}

// A comment of a command line: its text after `#`, and where the `#` is.
type comment struct {
	at   int
	text string
}

// splitShell splits a command line into simple commands: quotes, `$(…)`,
// `<(…)`, `>(…)` and backticks are kept whole inside their word; `;`, `&`,
// `&&`, `|`, `||`, newlines and a subshell's parentheses separate commands;
// a heredoc's body is data and is skipped. It is no shell: anything it
// cannot follow only makes the guards see fewer commands.
func splitShell(s string) []simple {
	cmds, _ := parseShell(s)
	return cmds
}

// parseShell is splitShell, with the line's comments.
func parseShell(s string) ([]simple, []comment) {
	var out []simple
	var notes []comment
	var cur simple
	var word strings.Builder
	inWord := false
	wordAt := 0
	var heredocs []heredoc // bodies that start after the next newline
	cur.start = -1
	flushWord := func() {
		if inWord {
			cur.words = append(cur.words, word.String())
			cur.pos = append(cur.pos, wordAt)
			word.Reset()
			inWord = false
		}
	}
	flushCmd := func(end int, pipe bool) {
		flushWord()
		for cur.start >= 0 && end > cur.start && (s[end-1] == ' ' || s[end-1] == '\t') {
			end--
		}
		if len(cur.words) > 0 {
			cur.end, cur.pipe = end, pipe
			out = append(out, cur)
		}
		cur = simple{start: -1}
	}
	sub := func(from, to int) {
		if to > from {
			cur.subs = append(cur.subs, s[from:to])
		}
	}
	mark := func(i int) {
		if cur.start < 0 {
			cur.start = i
		}
		if !inWord {
			wordAt = i
		}
		inWord = true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			flushWord()
		case c == '#' && !inWord:
			at := i
			for i < len(s) && s[i] != '\n' {
				i++
			}
			notes = append(notes, comment{at, s[at+1 : i]})
			flushCmd(i, false)
			i--
		case c == '\n':
			flushCmd(i, false)
			for _, h := range heredocs {
				i = h.skip(s, i+1) - 1
			}
			heredocs = nil
		case c == ';' || ((c == '(' || c == ')') && !inWord) || (c == ')' && inWord):
			flushCmd(i, false)
		case c == '&' || c == '|':
			double := i+1 < len(s) && s[i+1] == c
			if c == '&' && ((i+1 < len(s) && s[i+1] == '>') || (inWord && i > 0 && (s[i-1] == '>' || s[i-1] == '<'))) { // &>file and 2>&1 are redirects
				mark(i)
				word.WriteByte(c)
				continue
			}
			flushCmd(i, c == '|' && !double)
			if double || (c == '|' && i+1 < len(s) && s[i+1] == '&') {
				i++
			}
		case c == '\'':
			mark(i)
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				j = len(s) - i - 1
			}
			word.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			mark(i)
			j := i + 1
			for ; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					word.WriteByte(s[j])
					continue
				}
				if s[j] == '`' {
					k := strings.IndexByte(s[j+1:], '`')
					if k < 0 {
						k = len(s) - j - 1
					}
					sub(j+1, j+1+k)
					word.WriteString("$(" + s[j+1:j+1+k] + ")")
					j += k + 1
					continue
				}
				if s[j] == '$' && j+1 < len(s) && s[j+1] == '(' {
					k := closeParen(s, j+1)
					sub(j+2, k-1)
					word.WriteString(s[j:k])
					j = k - 1
					continue
				}
				word.WriteByte(s[j])
			}
			i = j
		case c == '\\' && i+1 < len(s):
			mark(i)
			word.WriteByte(s[i+1])
			i++
		case (c == '$' || c == '<' || c == '>') && i+1 < len(s) && s[i+1] == '(':
			mark(i)
			k := closeParen(s, i+1)
			sub(i+2, k-1)
			word.WriteString(s[i:k])
			i = k - 1
		case c == '`':
			mark(i)
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				j = len(s) - i - 1
			}
			sub(i+1, i+1+j)
			word.WriteString("$(" + s[i+1:i+1+j] + ")")
			i += j + 1
		case c == '<' && strings.HasPrefix(s[i:], "<<<"):
			mark(i)
			word.WriteString("<<<")
			i += 2
		case c == '<' && strings.HasPrefix(s[i:], "<<"):
			// A heredoc: its body, from the next newline to its delimiter's
			// line, is data, not commands.
			flushWord()
			h, next := readHeredoc(s, i+2)
			heredocs = append(heredocs, h)
			i = next - 1
		default:
			mark(i)
			word.WriteByte(c)
		}
	}
	flushCmd(len(s), false)
	return out, notes
}

// A heredoc's delimiter; tabs: `<<-`, whose body lines may start with tabs.
type heredoc struct {
	delim string
	tabs  bool
}

// readHeredoc reads the delimiter after `<<` at s[i:], unquoted, and returns
// it with the index just past it.
func readHeredoc(s string, i int) (heredoc, int) {
	var h heredoc
	if i < len(s) && s[i] == '-' {
		h.tabs = true
		i++
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	var d strings.Builder
	for ; i < len(s) && !strings.ContainsRune(" \t\n;&|<>()", rune(s[i])); i++ {
		switch c := s[i]; c {
		case '\'', '"':
			j := strings.IndexByte(s[i+1:], c)
			if j < 0 {
				j = len(s) - i - 1
			}
			d.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case '\\':
			if i+1 < len(s) {
				i++
				d.WriteByte(s[i])
			}
		default:
			d.WriteByte(c)
		}
	}
	h.delim = d.String()
	return h, i
}

// skip returns the index just past the body that starts at s[i:]: past the
// line that is the delimiter, or the end of s.
func (h heredoc) skip(s string, i int) int {
	for i < len(s) {
		end := strings.IndexByte(s[i:], '\n')
		if end < 0 {
			end = len(s) - i
		}
		line := s[i : i+end]
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		i += end + 1
		if line == h.delim {
			return min(i, len(s))
		}
	}
	return len(s)
}

// closeParen returns the index just past the parenthesis matching s[open].
func closeParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'':
			if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// pipelines groups simple commands joined by `|`.
func pipelines(cmds []simple) [][]simple {
	var out [][]simple
	var cur []simple
	for _, c := range cmds {
		cur = append(cur, c)
		if !c.pipe {
			out = append(out, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// keywords open a compound command before its first simple command.
var keywords = map[string]bool{"!": true, "{": true, "}": true, "if": true, "then": true, "elif": true, "else": true, "do": true, "while": true, "until": true}

// argv drops leading assignments, keywords and wrappers that run their
// arguments.
func argv(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "="), keywords[w]:
			words = words[1:]
		case w == "sudo" || w == "command" || w == "exec" || w == "nohup" || w == "time" || w == "env":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		default:
			return words
		}
	}
	return nil
}

func base(w string) string {
	if i := strings.LastIndexByte(w, '/'); i >= 0 {
		return w[i+1:]
	}
	return w
}
