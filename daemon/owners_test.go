package daemon

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edoski/lease/owner"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("LEASE_TEST_OWNER"); mode != "" {
		fakeOwnerSource(mode)
		os.Exit(0)
	}
	code := m.Run()
	if cli.bin != "" {
		os.RemoveAll(filepath.Dir(cli.bin))
	}
	os.Exit(code)
}

// fakeSource serves scheme "t": every owner asked is active, t:settled
// ended and t:absent absent from its record, and it also answers
// t:stranger, which nobody asked. In mode "once" it exits after its
// first phase answer.
type fakeSource struct{ answered atomic.Bool }

func (*fakeSource) Schemes() []string { return []string{"t"} }
func (f *fakeSource) Phase(p owner.PhaseParams) []owner.PhaseAnswer {
	out := []owner.PhaseAnswer{{Owner: "t:stranger", Phase: "ended", Fresh: true}}
	for _, o := range p.Owners {
		phase := "active"
		if o == "t:settled" {
			phase = "ended" // a thread settled as its run holds a slot
		}
		if o == "t:absent" { // read, and not in its record
			out = append(out, owner.PhaseAnswer{Owner: o, Phase: "unknown", Why: "no such owner in the record", Absent: true})
			continue
		}
		out = append(out, owner.PhaseAnswer{Owner: o, Phase: phase, Fresh: true})
	}
	f.answered.Store(true)
	return out
}
func (*fakeSource) Ancestors(string) ([]string, error) { return nil, nil }

// untilAnswered ends the source's input after its first phase answer.
type untilAnswered struct {
	r io.Reader
	f *fakeSource
}

func (u untilAnswered) Read(b []byte) (int, error) {
	if u.f.answered.Load() {
		return 0, io.EOF
	}
	return u.r.Read(b)
}

func fakeOwnerSource(mode string) {
	f := &fakeSource{}
	var in io.Reader = os.Stdin
	if mode == "once" {
		in = untilAnswered{os.Stdin, f}
	}
	owner.NewConn(os.Stdout).Serve(in, f)
}

func testOwners(t *testing.T, mode string) *owners {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEASE_TEST_OWNER", mode)
	o := &owners{d: &Daemon{errw: io.Discard}}
	o.srcs = []*source{newSource(self)}
	o.srcs[0].up(o.d)
	t.Cleanup(o.close)
	return o
}

// The daemon keeps only the owners a batch asked, whatever else a source answers.
func TestOwnersKeepOnlyAsked(t *testing.T) {
	o := testOwners(t, "serve")
	got, err := o.phase("t", []string{"t:a"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Owner != "t:a" {
		t.Fatalf("answers = %+v, want t:a only", got)
	}
}

// A source that died is started again by the next batch that needs it.
func TestOwnersRestartDeadSource(t *testing.T) {
	o := testOwners(t, "once")
	if _, err := o.phase("t", []string{"t:a"}, true); err != nil {
		t.Fatal(err)
	}
	s := o.srcs[0]
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		dead := s.dead
		s.mu.Unlock()
		if dead {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the source never exited")
		}
	}
	got, err := o.phase("t", []string{"t:b"}, true)
	if err != nil || len(got) != 1 || got[0].Owner != "t:b" {
		t.Fatalf("after the source died: %+v %v, want t:b answered", got, err)
	}
}

// Doctor's read of absent owners asks the last batch's owners too, so the
// source keeps watching them for a change: a slot holder's thread settled
// after a doctor is still hinted (I23).
func TestADoctorReadKeepsTheBatchsOwnersWatched(t *testing.T) {
	o := testOwners(t, "serve")
	if _, err := o.batchPhase("t", []string{"t:a", "t:slot"}, true); err != nil {
		t.Fatal(err)
	}
	got := o.withLast("t", []string{"t:absent"})
	if !slices.Equal(got, []string{"t:absent", "t:a", "t:slot"}) {
		t.Fatalf("doctor asks %v, want its owner and the batch's", got)
	}
}
