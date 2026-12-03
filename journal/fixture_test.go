package journal_test

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

var update = flag.Bool("update", false, "rewrite testdata/v1.journal from fixtureRecords")

const fixture = "testdata/v1.journal"

// fixtureRecords is one record of every kind, with every variant of every
// sealed interface in every field that holds one.
func fixtureRecords() []core.Effect {
	var recs []core.Effect
	for k := range rounds {
		recs = append(recs, core.JournalLease{Lease: fullLease(k)}, core.JournalCall{Call: fullCall(k)})
	}
	return append(recs, core.Tombstone{Lease: fullLease(rounds).ID, Call: fullCall(rounds).ID})
}

func encodeLog(t *testing.T, recs []core.Effect) []byte {
	t.Helper()
	var b buf
	if err := journal.NewLog(&b, 0).Append(recs, false); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// testdata/v1.journal is lease-journal/1 as a release wrote it. Every later
// release must read it to the same values and write the same bytes back: a
// renamed field fails to decode, and a field added without omitempty changes
// the bytes. A field added with omitempty keeps both, then fails only the
// values check, since fill sets it: regenerate with -update once the bytes
// check passes on the old fixture.
func TestV1Fixture(t *testing.T) {
	want := fixtureRecords()
	if *update {
		if err := os.MkdirAll(filepath.Dir(fixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fixture, encodeLog(t, want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := journal.Records(data)
	if err != nil {
		t.Fatalf("the fixture does not decode: %v", err)
	}
	t.Run("re-encodes to the same bytes", func(t *testing.T) {
		if got := encodeLog(t, recs); !bytes.Equal(got, data) {
			t.Fatalf("re-encoded, the fixture's %d bytes became %d", len(data), len(got))
		}
	})
	t.Run("decodes to the generator's values", func(t *testing.T) {
		if len(recs) != len(want) {
			t.Fatalf("%d records, want %d", len(recs), len(want))
		}
		for i := range want {
			if !reflect.DeepEqual(recs[i], want[i]) {
				t.Errorf("record %d:\n got %#v\nwant %#v", i, recs[i], want[i])
			}
		}
		leases, calls, valid, err := journal.Replay(data)
		if err != nil || valid != len(data) || len(leases) != rounds || len(calls) != rounds {
			t.Fatalf("replay: %d leases, %d calls, %d of %d bytes, %v", len(leases), len(calls), valid, len(data), err)
		}
	})
}
