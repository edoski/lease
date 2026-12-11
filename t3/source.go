package t3

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/edoski/lease/owner"
)

// Source serves lease-owner/1 for the t3 scheme. It remembers the owners of
// the last `phase` request and what it answered, only to send `changed`
// hints when T3 writes its database; answers themselves never come from
// that memory.
type Source struct {
	Path string

	mu     sync.Mutex
	r      *Reader
	file   os.FileInfo      // the file r has open
	asked  map[string]Phase // the last request's owners and their answers
	notify func([]string)
}

func NewSource(path string) *Source { return &Source{Path: path} }

func (s *Source) Schemes() []string { return []string{Scheme} }

// reader keeps one reader open while T3's database stays the same file, and
// reopens it when T3 replaces the file, so no answer comes from a file T3 no
// longer writes.
func (s *Source) reader() (*Reader, error) {
	fi, err := os.Stat(s.Path)
	if s.r != nil && (err != nil || !os.SameFile(fi, s.file)) {
		s.r.Close()
		s.r = nil
	}
	if err != nil {
		return nil, unreachable(err)
	}
	if s.r == nil {
		r, err := Open(s.Path)
		if err != nil {
			return nil, unreachable(err)
		}
		s.r, s.file = r, fi
	}
	return s.r, nil
}

func (s *Source) read(owners []string) []Result {
	r, err := s.reader()
	if err != nil {
		out := make([]Result, len(owners))
		for i, o := range owners {
			out[i] = Result{Owner: o, Phase: Unknown, Why: err.Error()}
		}
		return out
	}
	return r.Phases(context.Background(), owners)
}

// Phase answers from the durable record on every call, so the answers are
// fresh whether or not the daemon asked for fresh.
func (s *Source) Phase(p owner.PhaseParams) []owner.PhaseAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := s.read(p.Owners)
	out := make([]owner.PhaseAnswer, len(res))
	s.asked = make(map[string]Phase, len(res))
	for i, r := range res {
		out[i] = owner.PhaseAnswer{Owner: r.Owner, Phase: string(r.Phase), Fresh: r.Phase != Unknown, Why: r.Why, Absent: r.Absent}
		s.asked[r.Owner] = r.Phase
	}
	return out
}

func (s *Source) Ancestors(o string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.reader()
	if err != nil {
		return nil, err
	}
	return r.Ancestors(context.Background(), o)
}

// recheck rereads the last request's owners and names those whose answer
// moved.
func (s *Source) recheck() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.asked) == 0 {
		return nil
	}
	owners := make([]string, 0, len(s.asked))
	for o := range s.asked {
		owners = append(owners, o)
	}
	var moved []string
	for _, r := range s.read(owners) {
		if s.asked[r.Owner] != r.Phase {
			moved = append(moved, r.Owner)
			s.asked[r.Owner] = r.Phase
		}
	}
	return moved
}

// settle is how long a write gets to become visible before the recheck.
const settle = 50 * time.Millisecond

// Watch sends `changed` through conn whenever a write to T3's database moves
// an answer, until ctx ends. Writes that land while a recheck runs fold into
// one more. Without a watchable folder it returns at once: hints are only
// hints, and the daemon re-asks on every CLI connection anyway.
func (s *Source) Watch(ctx context.Context, conn *owner.Conn) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Add(filepath.Dir(s.Path)); err != nil {
		return err
	}
	base := filepath.Base(s.Path)
	kick := make(chan struct{}, 1)
	go func() {
		for range kick {
			// The WAL write comes before SQLite publishes the commit in the
			// memory-mapped -shm, which raises no event: let it land first.
			time.Sleep(settle)
			if moved := s.recheck(); len(moved) > 0 {
				conn.Changed(moved)
			}
		}
	}()
	defer close(kick)
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-w.Errors:
			if !ok {
				return nil
			}
			// an overflow may have dropped a write: recheck, keep watching
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if !strings.HasPrefix(filepath.Base(ev.Name), base) || !ev.Has(fsnotify.Write|fsnotify.Create) {
				continue
			}
		}
		select {
		case kick <- struct{}{}:
		default:
		}
	}
}
