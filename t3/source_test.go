package t3

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/edoski/lease/owner"
)

func phaseParams(owners ...string) owner.PhaseParams {
	return owner.PhaseParams{Owners: owners, Fresh: true}
}

func TestSourceAnswersFresh(t *testing.T) {
	f := newFixture(t)
	f.thread("s", "S", "settled", false, "")
	got := NewSource(f.path).Phase(phaseParams("t3:thread/s", "t3:thread/gone", "t3:r13-w2a-c1"))
	want := []owner.PhaseAnswer{
		{Owner: "t3:thread/s", Phase: "ended", Fresh: true, Why: `settled thread "S"`},
		{Owner: "t3:thread/gone", Phase: "unknown", Why: "no such thread in T3's record", Absent: true},
		{Owner: "t3:r13-w2a-c1", Phase: "unknown", Why: "not a t3:thread/ owner", Absent: true}, // a form OVH's history holds
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// readChanged reads the next changed hint off the source's pipe.
func readChanged(r *bufio.Reader) <-chan []string {
	got := make(chan []string, 1)
	go func() {
		var n struct {
			Method string
			Params owner.ChangedParams
		}
		line, _ := r.ReadBytes('\n')
		json.Unmarshal(line, &n)
		if n.Method == "changed" {
			got <- n.Params.Owners
		}
	}()
	return got
}

func expectChanged(t *testing.T, got <-chan []string, want []string, after string) {
	t.Helper()
	select {
	case owners := <-got:
		if !slices.Equal(owners, want) {
			t.Fatalf("changed %v, want %v", owners, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no changed hint within 5 s of %s", after)
	}
}

// A settle that T3 writes reaches the daemon as a changed hint naming the
// thread, through the watch on T3's database folder; so does a run starting
// in the settled thread, which moves it back to active before a second ended
// read can confirm the first.
func TestWatchSendsChanged(t *testing.T) {
	f := newFixture(t)
	f.thread("a", "A", nil, false, "")
	f.thread("b", "B", nil, false, "")
	src := NewSource(f.path)
	src.Phase(phaseParams("t3:thread/a", "t3:thread/b"))

	pr, pw := io.Pipe()
	conn := owner.NewConn(pw)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go src.Watch(ctx, conn)
	time.Sleep(200 * time.Millisecond) // let the watch start before the write
	br := bufio.NewReader(pr)

	f.thread("a", "A", "settled", false, "")
	expectChanged(t, readChanged(br), []string{"t3:thread/a"}, "the settle")

	f.run("a", 1, "queued")
	expectChanged(t, readChanged(br), []string{"t3:thread/a"}, "the run starting")
	if got := src.Phase(phaseParams("t3:thread/a"))[0]; got.Phase != "active" {
		t.Fatalf("settled thread with a queued run: %+v", got)
	}
}

// When T3 replaces its database file, answers come from the new file.
func TestSourceFollowsAReplacedFile(t *testing.T) {
	f := newFixture(t)
	f.thread("a", "A", nil, false, "")
	src := NewSource(f.path)
	if got := src.Phase(phaseParams("t3:thread/a"))[0].Phase; got != "active" {
		t.Fatalf("before: %s", got)
	}
	g := newFixture(t)
	g.thread("a", "A", "settled", false, "")
	g.exec("PRAGMA wal_checkpoint(TRUNCATE)")
	if err := os.Rename(g.path, f.path); err != nil {
		t.Fatal(err)
	}
	os.Remove(f.path + "-wal")
	os.Remove(f.path + "-shm")
	if got := src.Phase(phaseParams("t3:thread/a"))[0].Phase; got != "ended" {
		t.Fatalf("after the replace: %s, want ended from the new file", got)
	}
}
