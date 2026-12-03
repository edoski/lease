package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Word is a value of a plan: literal text and references to what the lease
// resolves at run time (§5.2). It is parsed once, when a recipe is frozen
// or a kind writes its plan, so nothing at run time reads ${…} again.
type Word []Seg

//go-sumtype:decl Seg

// Seg is one part of a Word: literal text or a reference.
type Seg interface{ seg() }

// Lit is literal text.
type Lit string

// PortRef is ${port.<name>}: the port's number.
type PortRef struct{ Name string }

// DirRef is ${dir.<name>}: the folder's path.
type DirRef struct{ Name string }

// OutRef is ${out.<key>}: what a job printed or an object's driver resolved.
type OutRef struct{ Key string }

// NeedRef is ${need.<alias>.<key>}: the export key of the need alias's lease.
type NeedRef struct{ Alias, Key string }

// LeaseIDRef is ${lease.id}.
type LeaseIDRef struct{}

func (Lit) seg()        {}
func (PortRef) seg()    {}
func (DirRef) seg()     {}
func (OutRef) seg()     {}
func (NeedRef) seg()    {}
func (LeaseIDRef) seg() {}

// Text is the literal word s.
func Text(s string) Word { return Word(nil).add(Lit(s)) }

// Texts is each of ss as a literal word.
func Texts(ss ...string) []Word {
	out := make([]Word, len(ss))
	for i, s := range ss {
		out[i] = Text(s)
	}
	return out
}

// add appends s, joining literal text to the text before it.
func (w Word) add(s Seg) Word {
	if l, ok := s.(Lit); ok {
		if l == "" {
			return w
		}
		if n := len(w); n > 0 {
			if p, ok := w[n-1].(Lit); ok {
				return append(w[:n-1:n-1], p+l)
			}
		}
	}
	return append(w, s)
}

// String is w as written: its text, and each reference as ${…}. A word a
// start expanded is its text alone.
func (w Word) String() string {
	var b strings.Builder
	for _, s := range w {
		if l, ok := s.(Lit); ok {
			b.WriteString(string(l))
			continue
		}
		b.WriteString("${" + refText(s) + "}")
	}
	return b.String()
}

// refText is a reference as written inside ${…}.
func refText(s Seg) string {
	switch s := s.(type) {
	case PortRef:
		return "port." + s.Name
	case DirRef:
		return "dir." + s.Name
	case OutRef:
		return "out." + s.Key
	case NeedRef:
		return "need." + s.Alias + "." + s.Key
	case LeaseIDRef:
		return "lease.id"
	case Lit:
	}
	return ""
}

var errUnclosed = errors.New("unclosed template")

// scanTemplates is the one scanner of ${…}: lit gets the text between
// templates, ref each template's inside. An unclosed one is an error.
func scanTemplates(s string, lit func(string), ref func(string) error) error {
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			lit(s)
			return nil
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			return errUnclosed
		}
		lit(s[:i])
		if err := ref(s[i+2 : i+j]); err != nil {
			return err
		}
		s = s[i+j+1:]
	}
}

// parseRef reads a run-time template's inside: port.<name>, dir.<name>,
// out.<key>, need.<alias>.<key> or lease.id.
func parseRef(ref string) (Seg, error) {
	head, rest, _ := strings.Cut(ref, ".")
	switch {
	case head == "port" && rest != "":
		return PortRef{rest}, nil
	case head == "dir" && rest != "":
		return DirRef{rest}, nil
	case head == "out" && rest != "":
		return OutRef{rest}, nil
	case head == "need":
		alias, key, _ := strings.Cut(rest, ".")
		if alias != "" && key != "" {
			return NeedRef{alias, key}, nil
		}
	case ref == "lease.id":
		return LeaseIDRef{}, nil
	}
	return nil, fmt.Errorf("unknown template ${%s}", ref)
}

// ParseWord reads s, whose templates are all run-time ones: a word a kind
// writes into its plan, or a word of lease-journal/1.
func ParseWord(s string) (Word, error) {
	var w Word
	err := scanTemplates(s, func(t string) { w = w.add(Lit(t)) }, func(ref string) error {
		seg, err := parseRef(ref)
		if err != nil {
			return err
		}
		w = w.add(seg)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%q: %w", s, err)
	}
	return w, nil
}

// MustWord is ParseWord for a word a kind's code writes, which parses.
func MustWord(s string) Word {
	w, err := ParseWord(s)
	if err != nil {
		panic(err)
	}
	return w
}

// A word of literal text alone is a JSON string, as lease-journal/1 wrote
// every word. A word with references is an array: a string for each run of
// text, {"ref": "<inside>"} for each reference.

type wordRef struct {
	Ref string `json:"ref"`
}

func (w Word) MarshalJSON() ([]byte, error) {
	lit := true
	for _, s := range w {
		if _, ok := s.(Lit); !ok {
			lit = false
		}
	}
	if lit {
		return json.Marshal(w.String())
	}
	parts := make([]any, len(w))
	for i, s := range w {
		if l, ok := s.(Lit); ok {
			parts[i] = string(l)
			continue
		}
		parts[i] = wordRef{refText(s)}
	}
	return json.Marshal(parts)
}

func (w *Word) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*w = Text(s)
		return nil
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil {
		return fmt.Errorf("a word is a string or an array: %w", err)
	}
	out := make(Word, 0, len(parts))
	for _, p := range parts {
		var l string
		if err := json.Unmarshal(p, &l); err == nil {
			out = append(out, Lit(l))
			continue
		}
		var r wordRef
		d := json.NewDecoder(strings.NewReader(string(p)))
		d.DisallowUnknownFields()
		if err := d.Decode(&r); err != nil {
			return fmt.Errorf("a word's part: %w", err)
		}
		seg, err := parseRef(r.Ref)
		if err != nil {
			return err
		}
		out = append(out, seg)
	}
	*w = out
	return nil
}
