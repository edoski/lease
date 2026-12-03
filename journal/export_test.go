package journal

import (
	"encoding/binary"
	"fmt"

	"github.com/edoski/lease/core"
)

// Records decodes every record of a journal of today's major, in order.
func Records(data []byte) ([]core.Effect, error) {
	if len(data) < len(header) || string(data[:len(header)]) != header {
		return nil, ErrFormat
	}
	var recs []core.Effect
	for rest := data[len(header):]; len(rest) > 0; {
		if len(rest) < 8 || uint64(len(rest)-8) < uint64(binary.LittleEndian.Uint32(rest)) {
			return nil, fmt.Errorf("a record cut short at byte %d", len(data)-len(rest))
		}
		n := binary.LittleEndian.Uint32(rest)
		e, err := decode(rest[8 : 8+n])
		if err != nil {
			return nil, err
		}
		recs = append(recs, e)
		rest = rest[8+n:]
	}
	return recs, nil
}
