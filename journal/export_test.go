package journal

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/edoski/lease/core"
)

// Records decodes every record of a journal, in order, through the reader
// of its header's major.
func Records(data []byte) ([]core.Effect, error) {
	m, rest, ok := bytes.Cut(data, []byte("\n"))
	if !ok || !bytes.HasPrefix(m, []byte(magic)) {
		return nil, ErrFormat
	}
	read, ok := readers[string(m[len(magic):])]
	if !ok {
		return nil, ErrFormat
	}
	var recs []core.Effect
	for len(rest) > 0 {
		if len(rest) < 8 || uint64(len(rest)-8) < uint64(binary.LittleEndian.Uint32(rest)) {
			return nil, fmt.Errorf("a record cut short at byte %d", len(data)-len(rest))
		}
		n := binary.LittleEndian.Uint32(rest)
		e, err := read(rest[8 : 8+n])
		if err != nil {
			return nil, err
		}
		recs = append(recs, e)
		rest = rest[8+n:]
	}
	return recs, nil
}

// LogOf is a journal of major m holding recs, each encoded as today's
// release encodes it: a former major's log, for a record whose shape that
// major shares.
func LogOf(m string, recs []core.Effect) []byte {
	buf := []byte(magic + m + "\n")
	for _, e := range recs {
		buf = frame(buf, encode(e))
	}
	return buf
}
