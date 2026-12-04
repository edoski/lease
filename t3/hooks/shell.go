package hooks

import "strings"

// A simple command of a Bash command line: its words, unquoted, and its span
// in the original text. Pipe: its output feeds the next command.
type simple struct {
	words      []string
	start, end int
	pipe       bool
}

// splitShell splits a command line into simple commands, enough to find the
// targets of a kill: quotes, `$(…)` and backticks are kept whole inside their
// word, and `;`, `&`, `&&`, `|`, `||` and newlines separate commands. It is
// no shell: anything it cannot follow only makes the guard resolve fewer
// targets, never refuse more.
func splitShell(s string) []simple {
	var out []simple
	var cur simple
	var word strings.Builder
	inWord := false
	cur.start = -1
	flushWord := func() {
		if inWord {
			cur.words = append(cur.words, word.String())
			word.Reset()
			inWord = false
		}
	}
	flushCmd := func(end int, pipe bool) {
		flushWord()
		for end > cur.start && (s[end-1] == ' ' || s[end-1] == '\t') {
			end--
		}
		if len(cur.words) > 0 {
			cur.end, cur.pipe = end, pipe
			out = append(out, cur)
		}
		cur = simple{start: -1}
	}
	mark := func(i int) {
		if cur.start < 0 {
			cur.start = i
		}
		inWord = true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			flushWord()
		case c == '#' && !inWord:
			for i < len(s) && s[i] != '\n' {
				i++
			}
			flushCmd(i, false)
		case c == '\n' || c == ';':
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
				}
				if s[j] == '$' && j+1 < len(s) && s[j+1] == '(' {
					k := closeParen(s, j+1)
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
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			mark(i)
			k := closeParen(s, i+1)
			word.WriteString(s[i:k])
			i = k - 1
		case c == '`':
			mark(i)
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				j = len(s) - i - 1
			}
			word.WriteString("$(" + s[i+1:i+1+j] + ")")
			i += j + 1
		case c == '<' && i+1 < len(s) && s[i+1] == '<':
			// A heredoc's body is data, not commands: stop here, so the
			// guard resolves fewer targets rather than reading the body.
			flushCmd(i, false)
			return out
		default:
			mark(i)
			word.WriteByte(c)
		}
	}
	flushCmd(len(s), false)
	return out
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

// argv drops leading assignments and wrappers that run their arguments.
func argv(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "="):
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
