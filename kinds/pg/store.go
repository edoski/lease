package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
)

// Store is the content-keyed template store, <root>/tpl (§5.1). A stored
// template is <key>/cluster beside <key>/meta.json, published by one rename.
// Its state is the folder itself: a stored key is a published folder, and
// the one build per key is whoever holds <key>.lock exclusively. A builder
// that dies releases the lock, so the next waiter builds.
type Store struct {
	Dir   core.AbsPath
	Clone func(src, dst core.AbsPath) (core.CloneMode, error) // Platform.Clone
	Keep  int                                                 // per family; 0 is 3
	Poll  time.Duration                                       // lock wait; 0 is 20 ms
	Now   func() time.Time
}

// Built is one template build: it makes a stopped cluster at dst.
type Built func(ctx context.Context, dst core.AbsPath) error

// Got says how Materialize served a request.
type Got struct {
	Mode   core.CloneMode
	Built  bool          // this call built the template
	Waited time.Duration // time spent waiting on another builder
	Clone  time.Duration
}

// Meta is a stored template's record, <key>/meta.json.
type Meta struct {
	Key    core.Hash `json:"key"`
	Family string    `json:"family"`
	At     int64     `json:"at"` // publish time, unix nanoseconds
}

// Materialize clones template key into dst, which must not exist, building
// and publishing it first when the store has none. One build runs per key:
// others wait, bounded by ctx, and clone what it publishes. After a
// publish, the family keeps its newest Keep templates.
func (s *Store) Materialize(ctx context.Context, key core.Hash, family string, dst core.AbsPath, build Built) (Got, error) {
	if !validKey(key) {
		return Got{}, fmt.Errorf("template key %q", key)
	}
	if err := os.MkdirAll(string(s.Dir), 0o700); err != nil {
		return Got{}, err
	}
	src := s.cluster(key)
	t0 := time.Now()
	l, err := s.lock(ctx, key, syscall.LOCK_SH)
	if err != nil {
		return Got{}, err
	}
	if exists(src) { // a hit
		defer l.unlock()
		return s.clone(src, dst, Got{Waited: time.Since(t0)})
	}
	l.unlock()
	l, err = s.lock(ctx, key, syscall.LOCK_EX)
	if err != nil {
		return Got{}, err
	}
	defer l.unlock()
	got := Got{Waited: time.Since(t0)}
	if exists(src) { // another builder published it while this one waited
		return s.clone(src, dst, got)
	}
	s.sweep(key)
	stage, err := os.MkdirTemp(string(s.Dir), ".stage-"+string(key)+"-")
	if err != nil {
		return got, err
	}
	if err := build(ctx, core.AbsPath(filepath.Join(stage, "cluster"))); err != nil {
		drop(stage)
		return got, err
	}
	b, _ := json.Marshal(Meta{Key: key, Family: family, At: s.now().UnixNano()})
	if err := os.WriteFile(filepath.Join(stage, "meta.json"), b, 0o600); err != nil {
		drop(stage)
		return got, err
	}
	if err := os.Rename(stage, s.path(key)); err != nil { // publish
		drop(stage)
		return got, err
	}
	got.Built = true
	s.gc(family, key)
	s.tidy(key)
	return s.clone(src, dst, got)
}

// drop removes a stage once what its temporary postmaster left is
// reclaimed. A stage whose postmaster still runs, or whose ids could not be
// reclaimed, stays, with the postmaster.pid that names them, for a sweep.
func drop(stage string) bool {
	if ok, _ := ReclaimCluster(core.AbsPath(filepath.Join(stage, "cluster"))); !ok {
		return false
	}
	return os.RemoveAll(stage) == nil
}

func (s *Store) clone(src, dst core.AbsPath, got Got) (Got, error) {
	t0 := time.Now()
	mode, err := s.Clone(src, dst)
	got.Mode, got.Clone = mode, time.Since(t0)
	return got, err
}

// sweep drops the stages of key that dead builders left; it reports whether
// none is left. The caller holds key's lock, so no live build is among them.
func (s *Store) sweep(key core.Hash) bool {
	stages, _ := filepath.Glob(filepath.Join(string(s.Dir), ".stage-"+string(key)+"-*"))
	left := false
	for _, st := range stages {
		left = !drop(st) || left
	}
	return !left
}

// tidy clears what dead builders and evictions left for any key: stages,
// trash, and the lock of a key nothing was published under. held is the
// key the caller holds; any other is taken without waiting, or skipped.
func (s *Store) tidy(held core.Hash) {
	ents, _ := os.ReadDir(string(s.Dir))
	keys := map[core.Hash]bool{}
	for _, e := range ents {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, ".trash-"):
			os.RemoveAll(filepath.Join(string(s.Dir), name)) // renamed away under its lock: no one else reads it
		case strings.HasPrefix(name, ".stage-"):
			if i := strings.LastIndex(name, "-"); i > len(".stage-") {
				keys[core.Hash(name[len(".stage-"):i])] = true
			}
		case strings.HasSuffix(name, ".lock"):
			keys[core.Hash(strings.TrimSuffix(name, ".lock"))] = true
		}
	}
	for k := range keys {
		if !validKey(k) || exists(core.AbsPath(s.path(k))) && !s.hasStage(k) {
			continue
		}
		if k == held {
			s.sweep(k)
			continue
		}
		l, ok := s.tryLock(k)
		if !ok {
			continue
		}
		if s.sweep(k) && !exists(core.AbsPath(s.path(k))) {
			l.remove()
			continue
		}
		l.unlock()
	}
}

func (s *Store) hasStage(k core.Hash) bool {
	stages, _ := filepath.Glob(filepath.Join(string(s.Dir), ".stage-"+string(k)+"-*"))
	return len(stages) > 0
}

// Stored is every published template, newest first.
func (s *Store) Stored() ([]Meta, error) {
	ents, err := os.ReadDir(string(s.Dir))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var out []Meta
	for _, e := range ents {
		if !e.IsDir() || !validKey(core.Hash(e.Name())) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(string(s.Dir), e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) == nil && m.Key == core.Hash(e.Name()) {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out, nil
}

// gc keeps the newest Keep templates of family, the one just published
// among them. A victim in use by a clone or a build is skipped: its lock
// is held. A clone references nothing, so a removal breaks no lease.
func (s *Store) gc(family string, keep core.Hash) {
	all, err := s.Stored()
	if err != nil {
		return
	}
	n := 0
	for _, m := range all {
		if m.Family != family {
			continue
		}
		if n++; n <= s.keep() || m.Key == keep {
			continue
		}
		l, ok := s.tryLock(m.Key)
		if !ok {
			continue
		}
		trash := filepath.Join(string(s.Dir), fmt.Sprintf(".trash-%s-%d", m.Key, time.Now().UnixNano()))
		if os.Rename(s.path(m.Key), trash) == nil {
			os.RemoveAll(trash)
		}
		l.remove()
	}
}

func (s *Store) keep() int {
	if s.Keep > 0 {
		return s.Keep
	}
	return 3
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) path(key core.Hash) string { return filepath.Join(string(s.Dir), string(key)) }

func (s *Store) cluster(key core.Hash) core.AbsPath {
	return core.AbsPath(filepath.Join(s.path(key), "cluster"))
}

// ---------- locks ----------

// keyLock is one flock on <key>.lock. A lock file is removed only under its
// exclusive lock, so an opener checks after locking that the path is still
// the file it locked, and retries if not.
type keyLock struct {
	f    *os.File
	path string
}

func (s *Store) lock(ctx context.Context, key core.Hash, how int) (*keyLock, error) {
	poll := s.Poll
	if poll == 0 {
		poll = 20 * time.Millisecond
	}
	for {
		l, ok, err := s.try(key, how)
		if err != nil || ok {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for template %s: %w", key, context.Cause(ctx))
		case <-time.After(poll):
		}
	}
}

func (s *Store) tryLock(key core.Hash) (*keyLock, bool) {
	l, ok, err := s.try(key, syscall.LOCK_EX)
	return l, ok && err == nil
}

func (s *Store) try(key core.Hash, how int) (*keyLock, bool, error) {
	path := s.path(key) + ".lock"
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var a, b syscall.Stat_t
	if syscall.Fstat(int(f.Fd()), &a) != nil || syscall.Stat(path, &b) != nil || a.Ino != b.Ino || a.Dev != b.Dev {
		f.Close() // removed by a gc after this open: lock the new file
		return nil, false, nil
	}
	return &keyLock{f: f, path: path}, true, nil
}

func (l *keyLock) unlock() { l.f.Close() }

// remove deletes the lock file while holding it exclusively.
func (l *keyLock) remove() {
	os.Remove(l.path)
	l.f.Close()
}

func exists(p core.AbsPath) bool {
	_, err := os.Stat(string(p))
	return err == nil
}

// validKey: lower-case hex, so a key never names a path outside the store.
func validKey(k core.Hash) bool {
	return len(k) >= 16 && len(k) <= 64 && strings.Trim(string(k), "0123456789abcdef") == ""
}
