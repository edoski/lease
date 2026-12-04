package journal

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/edoski/lease/core"
)

// compactAt: a log this many bytes long, and four times its live records,
// is rewritten at start, so replay stays proportional to what lives.
const compactAt = 1 << 20

// Open replays the journal at path, creating it if missing, and returns a
// log that appends after its last valid record. A tail cut short by a crash
// is truncated away, and a log of an older major is rewritten in this one.
// os.File.Sync is fsync(2) on Linux and F_FULLFSYNC on darwin, the flush E4
// measured.
func Open(path string) (*Log, []core.Lease, []core.Call, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, nil, err
	}
	leases, calls, valid, err := Replay(data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	cut := len(data) - valid
	older := valid > 0 && !bytes.HasPrefix(data, []byte(header)) // Replay converted an older major
	if older || valid > compactAt {
		if live := Compact(leases, calls); older || len(live)*4 < valid {
			if err := replace(path, live); err != nil {
				return nil, nil, nil, err
			}
			valid = len(live)
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := f.Truncate(int64(valid)); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	if _, err := f.Seek(int64(valid), 0); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	log := NewLog(f, int64(valid))
	log.dropped = int64(cut)
	return log, leases, calls, nil
}

// replace writes data beside path, fsyncs it, renames it over path and
// fsyncs the folder, so a crash leaves either log whole.
func replace(path string, data []byte) error {
	tmp := path + ".compact"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
