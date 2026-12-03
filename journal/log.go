// Package journal is lease's redo log (docs/design.md §3, Storage): an
// append-only file of records, each the whole resulting state of one lease
// or call after a transition, or a tombstone. Each record is framed by its
// length and a CRC-32C; replay keeps the last valid record per id and stops
// at the first bad one.
package journal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"

	"github.com/edoski/lease/core"
)

// header opens every journal: a magic and the record format's major.
const (
	magic  = "lease-journal/"
	major  = "1"
	header = magic + major + "\n"
)

// readers decodes the records of each major this release reads. A release
// that changes a record's shape bumps major and keeps the previous one here,
// with a decoder that converts its records to today's shape; Open then
// rewrites the log in the new major once at start, and the release after
// drops the converter (docs/design.md §3, Storage).
var readers = map[string]func([]byte) (core.Effect, error){
	major: decode,
}

const maxRecord = 64 << 20

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrFormat: the file is not a journal of this format.
var ErrFormat = errors.New("journal: not a lease-journal/1 file")

// File is where the log appends: an open file, or the simulation's disk.
type File interface {
	Write(p []byte) (int, error)
	Sync() error
}

// Log appends records to a journal file.
type Log struct {
	f       File
	size    int64
	syncs   uint64
	dropped int64
}

// NewLog appends to f, whose valid content is size bytes long.
func NewLog(f File, size int64) *Log { return &Log{f: f, size: size} }

// Append writes recs (JournalLease, JournalCall, Tombstone) in one write,
// then fsyncs once if sync. An error leaves the log unusable: the daemon
// exits, and the next start replays what reached the file.
func (l *Log) Append(recs []core.Effect, sync bool) error {
	var buf []byte
	if l.size == 0 {
		buf = append(buf, header...)
	}
	for _, e := range recs {
		buf = frame(buf, encode(e))
	}
	if len(buf) > 0 {
		n, err := l.f.Write(buf)
		l.size += int64(n)
		if err != nil {
			return fmt.Errorf("journal: append: %w", err)
		}
	}
	if sync {
		l.syncs++
		if err := l.f.Sync(); err != nil {
			return fmt.Errorf("journal: fsync: %w", err)
		}
	}
	return nil
}

// Syncs counts the fsyncs this log has issued.
func (l *Log) Syncs() uint64 { return l.syncs }

// Dropped is how many bytes Open cut off after the last valid record.
func (l *Log) Dropped() int64 { return l.dropped }

// Size is the log's length in bytes.
func (l *Log) Size() int64 { return l.size }

// Close closes the file, if it is one.
func (l *Log) Close() error {
	if c, ok := l.f.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

func frame(buf, payload []byte) []byte {
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(payload)))
	buf = binary.LittleEndian.AppendUint32(buf, crc32.Checksum(payload, castagnoli))
	return append(buf, payload...)
}

// Replay reads a journal's bytes: the last record of every lease and call
// still live, in id order, and the length of the valid prefix. It stops at
// the first record that is cut short or fails its checksum. A whole record
// that does not decode is ErrFormat: a newer release wrote it, and dropping
// it would drop every record after it.
func Replay(data []byte) (leases []core.Lease, calls []core.Call, valid int, err error) {
	if len(data) == 0 {
		return nil, nil, 0, nil
	}
	if len(data) < len(header) && string(data) == header[:len(data)] {
		return nil, nil, 0, nil // the header itself was cut short
	}
	m, _, ok := bytes.Cut(data, []byte("\n"))
	if !ok || !bytes.HasPrefix(m, []byte(magic)) {
		return nil, nil, 0, ErrFormat
	}
	read, ok := readers[string(m[len(magic):])]
	if !ok {
		return nil, nil, 0, ErrFormat
	}
	ls := map[core.LeaseID]core.Lease{}
	cs := map[core.CallID]core.Call{}
	valid = len(m) + 1
	for rest := data[valid:]; len(rest) >= 8; rest = data[valid:] {
		n := binary.LittleEndian.Uint32(rest)
		if n > maxRecord || uint64(len(rest)-8) < uint64(n) {
			break
		}
		payload := rest[8 : 8+n]
		if crc32.Checksum(payload, castagnoli) != binary.LittleEndian.Uint32(rest[4:]) {
			break
		}
		e, derr := read(payload)
		if derr != nil {
			// whole and checksummed, so no crash cut it: another format wrote it
			return nil, nil, valid, fmt.Errorf("%w: the record at byte %d does not decode: %v", ErrFormat, valid, derr)
		}
		switch e := e.(type) {
		case core.JournalLease:
			ls[e.Lease.ID] = e.Lease
		case core.JournalCall:
			cs[e.Call.ID] = e.Call
		case core.Tombstone:
			if e.Lease != "" {
				delete(ls, e.Lease)
			}
			if e.Call != "" {
				delete(cs, e.Call)
			}
		case core.AskOwners, core.StartStep, core.StopStep, core.DeleteStep, core.RemoveLease, core.Lower,
			core.CheckListeners, core.StartAdded, core.StopAdded, core.StartExec, core.StopCall, core.Reply:
			// decode returns records only
		}
		valid += 8 + int(n)
	}
	for _, id := range sortedKeys(ls) {
		leases = append(leases, ls[id])
	}
	for _, id := range sortedKeys(cs) {
		calls = append(calls, cs[id])
	}
	return leases, calls, valid, nil
}

func sortedKeys[K ~string, V any](m map[K]V) []K {
	ks := make([]K, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// Compact is a journal holding only the live records: what replaying it
// gives is what replaying the log it replaces gave.
func Compact(leases []core.Lease, calls []core.Call) []byte {
	buf := []byte(header)
	for _, c := range calls {
		buf = frame(buf, encode(core.JournalCall{Call: c}))
	}
	for _, l := range leases {
		buf = frame(buf, encode(core.JournalLease{Lease: l}))
	}
	return buf
}
