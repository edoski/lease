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
	"maps"
	"slices"

	"github.com/edoski/lease/core"
)

// header opens every journal: a magic and the record format's major.
const (
	magic  = "lease-journal/"
	major  = "2"
	header = magic + major + "\n"
)

// readers decodes the records of each major this release reads. A release
// that changes a record's shape bumps major and keeps the previous one here,
// with a decoder that converts its records to today's shape; Open then
// rewrites the log in the new major once at start, and the release after
// drops the converter (docs/design.md §3, Storage). Major 2 gave the
// sentinels of major 1 variants of their own (decodeV1).
var readers = map[string]func([]byte) (core.Effect, error){
	major: decode,
	"1":   decodeV1,
}

const maxRecord = 64 << 20

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrFormat: the file is not a journal of this format.
var ErrFormat = errors.New("journal: not a lease-journal/" + major + " file, nor one of a major this release converts")

// File is where the log appends: an open file, or the simulation's disk.
type File interface {
	Write(p []byte) (int, error)
	Sync() error
}

// Log appends records to a journal file.
type Log struct {
	f    File
	size int64
	torn Torn
}

// Torn is the tail Open cut off after the last valid record: the byte it
// began at, its length, and the file beside the journal that keeps it, or
// why none does.
type Torn struct {
	At, Bytes int64
	Copy      string
	CopyErr   error
}

func (t Torn) String() string {
	if t.CopyErr != nil {
		return fmt.Sprintf("dropped a torn tail of %d bytes at byte %d, not kept: %v", t.Bytes, t.At, t.CopyErr)
	}
	return fmt.Sprintf("dropped a torn tail of %d bytes at byte %d, kept in %s", t.Bytes, t.At, t.Copy)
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
		if err := l.f.Sync(); err != nil {
			return fmt.Errorf("journal: fsync: %w", err)
		}
	}
	return nil
}

// Torn is the tail Open cut off; zero when it cut none.
func (l *Log) Torn() Torn { return l.torn }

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
// the first record a crash can leave: one cut short, one that fails its
// checksum, or an empty one. No record is empty, and an empty one is what a
// zero-filled tail reads as, ext4's after a hard reboot: a length of 0 and
// the empty payload's checksum, 0. A header cut short, or followed by zeros
// before it is whole, is an empty journal. A whole, checksummed, non-empty
// record that does not decode is ErrFormat: no crash writes one, a newer
// release did, and dropping it would drop every record after it.
func Replay(data []byte) (leases []core.Lease, calls []core.Call, valid int, err error) {
	if tornHeader(data) {
		return nil, nil, 0, nil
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
		if n == 0 || n > maxRecord || uint64(len(rest)-8) < uint64(n) {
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
	for _, id := range slices.Sorted(maps.Keys(ls)) {
		leases = append(leases, ls[id])
	}
	for _, id := range slices.Sorted(maps.Keys(cs)) {
		calls = append(calls, cs[id])
	}
	return leases, calls, valid, nil
}

// tornHeader: data is a prefix of the header, then nothing but zeros: a
// journal whose first write a crash cut.
func tornHeader(data []byte) bool {
	k := 0
	for k < len(data) && k < len(header) && data[k] == header[k] {
		k++
	}
	return k < len(header) && !slices.ContainsFunc(data[k:], func(b byte) bool { return b != 0 })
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
