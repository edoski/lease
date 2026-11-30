package darwin

import (
	"bytes"
	"encoding/binary"
)

// args is what KERN_PROCARGS2 gives for one process.
type args struct {
	exe    string // the executable's path
	env    bool   // its environment is readable
	tmpdir string // the first TMPDIR of its environment; "" when unset or unreadable
}

// parseArgs reads a KERN_PROCARGS2 record: argc, the exec path, padding,
// exactly argc arguments (empty ones included), then the environment up to
// an empty string. On macOS 27 a non-root reader gets the record of an
// Apple binary or a Postgres backend with nothing after the arguments
// (E1), which is how an unreadable environment shows.
func parseArgs(b []byte) (args, bool) {
	if len(b) < 4 {
		return args{}, false
	}
	argc := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return args{}, false
	}
	a := args{exe: string(b[:i])}
	b = b[i:]
	for len(b) > 0 && b[0] == 0 { // the padding after the exec path
		b = b[1:]
	}
	next := func() ([]byte, bool) {
		if len(b) == 0 {
			return nil, false
		}
		i := bytes.IndexByte(b, 0)
		if i < 0 {
			s := b
			b = nil
			return s, true
		}
		s := b[:i]
		b = b[i+1:]
		return s, true
	}
	for range argc {
		if _, ok := next(); !ok {
			return a, true
		}
	}
	for {
		s, ok := next()
		if !ok || len(s) == 0 {
			return a, true
		}
		a.env = true
		if v, ok := bytes.CutPrefix(s, []byte("TMPDIR=")); ok && a.tmpdir == "" {
			a.tmpdir = string(v)
		}
	}
}
