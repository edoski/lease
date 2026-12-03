package journal

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/edoski/lease/core"
)

// A log of an older major that readers lists replays through its converter,
// and Open rewrites it in today's major before anything appends to it. A
// major readers does not list is ErrFormat.
func TestOlderMajorIsConvertedAtOpen(t *testing.T) {
	readers["0"] = decode // a converter that keeps the record as it is
	defer delete(readers, "0")
	l := core.Lease{ID: "a-aaaaa", Key: "aaaaa", Holds: map[core.Holder]struct{}{}, Added: map[string]core.Added{}}
	path := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(path, frame([]byte(magic+"0\n"), encode(core.JournalLease{Lease: l})), 0o600); err != nil {
		t.Fatal(err)
	}
	log, leases, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append([]core.Effect{core.Tombstone{Call: "1@1"}}, false); err != nil {
		t.Fatal(err)
	}
	log.Close()
	data, _ := os.ReadFile(path)
	again, _, valid, err := Replay(data)
	if !bytes.HasPrefix(data, []byte(header)) || err != nil || valid != len(data) || !reflect.DeepEqual(again, leases) || len(leases) != 1 || !reflect.DeepEqual(leases[0], l) {
		t.Fatalf("after open: %q…, %d of %d bytes, %v, leases %v then %v", data[:len(header)], valid, len(data), err, leases, again)
	}
	if _, _, _, err := Replay([]byte(magic + "9\n")); !errors.Is(err, ErrFormat) {
		t.Fatalf("an unknown major replayed: %v", err)
	}
}
