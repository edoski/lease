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
	"os"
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

// Log appends records to a journal file. One that Open made also keeps
// each live lease's and call's last record, from which it compacts the
// file, at start and while the daemon runs (CompactIfDue), so replay stays
// proportional to what lives however long the daemon stays up.
type Log struct {
	f    File
	size int64
	torn Torn
	path string            // the file Open opened; "" for a log NewLog made, which never compacts
	live map[string][]byte // each live lease's and call's last record, framed, as Compact writes it
	held int               // their bytes
	next int64             // the size below which no compaction is weighed
	// Logf is told of a compaction that failed and changed nothing; nil
	// tells nobody.
	Logf func(format string, a ...any)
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

// key names a lease's or a call's records in Log.live.
func key(lease core.LeaseID, call core.CallID) string {
	if lease != "" {
		return "l" + string(lease)
	}
	return "c" + string(call)
}

// track records rec, e's framed record, as its id's latest: what Replay
// keeps of it.
func (l *Log) track(e core.Effect, rec []byte) {
	set := func(k string, rec []byte) {
		l.held += len(rec) - len(l.live[k])
		l.live[k] = rec
	}
	drop := func(k string) {
		l.held -= len(l.live[k])
		delete(l.live, k)
	}
	switch e := e.(type) {
	case core.JournalLease:
		set(key(e.Lease.ID, ""), rec)
	case core.JournalCall:
		set(key("", e.Call.ID), rec)
	case core.Tombstone:
		if e.Lease != "" {
			drop(key(e.Lease, ""))
		}
		if e.Call != "" {
			drop(key("", e.Call))
		}
	default: // Append is given records only
	}
}

// Append writes recs (JournalLease, JournalCall, Tombstone) in one write,
// then fsyncs once if sync. An error leaves the log unusable: the daemon
// exits, and the next start replays what reached the file.
func (l *Log) Append(recs []core.Effect, sync bool) error {
	var buf []byte
	if l.size == 0 {
		buf = append(buf, header...)
	}
	starts := make([]int, len(recs)+1)
	for i, e := range recs {
		starts[i] = len(buf)
		buf = frame(buf, encode(e))
	}
	starts[len(recs)] = len(buf)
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
	if l.live != nil {
		for i, e := range recs {
			l.track(e, bytes.Clone(buf[starts[i]:starts[i+1]]))
		}
	}
	return nil
}

// due: the log is at least compactAt long and four times its live
// records, the rule compaction follows at start and while it runs.
func (l *Log) due() bool {
	return l.path != "" && l.size >= l.next && int64(len(header)+l.held)*4 < l.size
}

// CompactIfDue rewrites the file from its live records when due says so.
// The executor calls it once a reduction's effects are handed on, so no
// reply waits on its write and its two fsyncs. A rewrite that fails before
// its rename changes nothing: Logf is told, and it is weighed again a
// compactAt later. One that fails after it is the log's error, since the
// file appended to is no longer the journal: the daemon exits, and the
// next start replays the rewritten file.
func (l *Log) CompactIfDue() error {
	if !l.due() {
		return nil
	}
	renamed, err := l.rewrite()
	switch {
	case renamed && err != nil:
		return fmt.Errorf("journal: compact: %w", err)
	case err != nil:
		l.next = l.size + compactAt
		if l.Logf != nil {
			l.Logf("journal: compaction failed, the log is kept as it is: %v", err)
		}
	}
	return nil
}

// rewrite replaces the file by the live records alone, in id order, calls
// first, as Compact writes them, and appends to the new file.
func (l *Log) rewrite() (renamed bool, err error) {
	buf := []byte(header)
	for _, k := range slices.Sorted(maps.Keys(l.live)) {
		buf = append(buf, l.live[k]...)
	}
	if renamed, err = replace(l.path, buf); err != nil {
		return renamed, err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return true, err
	}
	l.Close()
	l.f, l.size, l.next = f, int64(len(buf)), compactAt
	return true, nil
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
