package journal

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/edoski/lease/core"
)

// compactAt: a log this many bytes long, and four times its live records,
// is rewritten, at start and while it runs (Log.Append), so replay stays
// proportional to what lives.
const compactAt = 1 << 20

// Open replays the journal at path, creating it if missing, and returns a
// log that appends after its last valid record. A tail a crash tore is
// copied beside the journal, to journal.torn-<time>, then truncated away
// (Log.Torn); a copy that fails, a full disk's, is named there and stops
// nothing. A log of an older major is rewritten in this one.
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
	var torn Torn
	if cut := data[valid:]; len(cut) > 0 {
		torn = Torn{At: int64(valid), Bytes: int64(len(cut))}
		torn.Copy, torn.CopyErr = keep(path+".torn-"+time.Now().Format("20060102-150405"), cut)
	}
	older := valid > 0 && !bytes.HasPrefix(data, []byte(header)) // Replay converted an older major
	if older || valid > compactAt {
		if live := Compact(leases, calls); older || len(live)*4 < valid {
			if _, err := replace(path, live); err != nil {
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
	log.torn, log.path, log.live, log.due = torn, path, map[string][]byte{}, compactAt
	for _, c := range calls {
		log.keep(core.JournalCall{Call: c}, frame(nil, encode(core.JournalCall{Call: c})))
	}
	for _, l := range leases {
		log.keep(core.JournalLease{Lease: l}, frame(nil, encode(core.JournalLease{Lease: l})))
	}
	return log, leases, calls, nil
}

// keep writes data to a new file named name, or name-2, name-3… when it is
// taken, and fsyncs it and its folder before the journal loses those bytes.
// A copy that fails is removed.
func keep(name string, data []byte) (string, error) {
	path := name
	for i := 2; ; i++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			path = fmt.Sprintf("%s-%d", name, i)
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = syncDir(filepath.Dir(path))
		}
		if err != nil {
			os.Remove(path)
			return "", err
		}
		return path, nil
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// replace writes data beside path, fsyncs it, renames it over path and
// fsyncs the folder, so a crash leaves either log whole. renamed says
// whether path is the new file, also when the folder's fsync failed.
func replace(path string, data []byte) (renamed bool, err error) {
	tmp := path + ".compact"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return false, err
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
		return false, err
	}
	return true, syncDir(filepath.Dir(path))
}
