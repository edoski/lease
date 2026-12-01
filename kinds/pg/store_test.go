package pg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/edoski/lease/core"
)

// copyTree is a fake Platform.Clone.
func copyTree(src, dst core.AbsPath) (core.CloneMode, error) {
	err := filepath.WalkDir(string(src), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(string(src), p)
		t := filepath.Join(string(dst), rel)
		if d.IsDir() {
			return os.MkdirAll(t, 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(t, b, 0o600)
	})
	return "copy", err
}

func store(t *testing.T) (*Store, string) {
	dir := t.TempDir()
	return &Store{Dir: core.AbsPath(filepath.Join(dir, "tpl")), Clone: copyTree, Poll: time.Millisecond}, dir
}

func key(i int) core.Hash { return core.Hash(fmt.Sprintf("%032x", i)) }

// fake builds write the key into the cluster after a pause.
func fakeBuild(builds *atomic.Int32, content string, pause time.Duration, fail bool) Built {
	return func(ctx context.Context, dst core.AbsPath) error {
		builds.Add(1)
		time.Sleep(pause)
		if fail {
			return errors.New("build failed")
		}
		if err := os.MkdirAll(string(dst), 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(string(dst), "PG_VERSION"), []byte(content), 0o600)
	}
}

func TestOneBuildPerKeyWaitersServed(t *testing.T) {
	s, dir := store(t)
	var builds atomic.Int32
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.Materialize(context.Background(), key(1), "f", core.AbsPath(fmt.Sprintf("%s/l%d/pg", dir, i)), fakeBuild(&builds, "k1", 50*time.Millisecond, false))
		}()
	}
	wg.Wait()
	if n := builds.Load(); n != 1 {
		t.Fatalf("%d builds for one key, want 1", n)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("waiter %d: %v", i, err)
		}
		if b, _ := os.ReadFile(fmt.Sprintf("%s/l%d/pg/PG_VERSION", dir, i)); string(b) != "k1" {
			t.Fatalf("waiter %d cloned %q", i, b)
		}
	}
}

func TestNextWaiterBuildsWhenTheBuilderFails(t *testing.T) {
	s, dir := store(t)
	var builds atomic.Int32
	started := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := s.Materialize(context.Background(), key(2), "f", core.AbsPath(dir+"/a/pg"), func(ctx context.Context, dst core.AbsPath) error {
			close(started)
			return fakeBuild(&builds, "", 50*time.Millisecond, true)(ctx, dst)
		})
		first <- err
	}()
	<-started
	got, err := s.Materialize(context.Background(), key(2), "f", core.AbsPath(dir+"/b/pg"), fakeBuild(&builds, "k2", 0, false))
	if err != nil || !got.Built || got.Waited < 20*time.Millisecond {
		t.Fatalf("waiter: %+v %v, want it to build after waiting", got, err)
	}
	if err := <-first; err == nil {
		t.Fatal("the failed build reported success")
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("%d builds, want 2", n)
	}
	if stages, _ := filepath.Glob(string(s.Dir) + "/.stage-*"); len(stages) != 0 {
		t.Fatalf("stages left: %v", stages)
	}
}

func TestWaitIsBounded(t *testing.T) {
	s, dir := store(t)
	var builds atomic.Int32
	building, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		s.Materialize(context.Background(), key(3), "f", core.AbsPath(dir+"/a/pg"), func(ctx context.Context, dst core.AbsPath) error {
			close(building)
			<-release
			return fakeBuild(&builds, "k3", 0, false)(ctx, dst)
		})
	}()
	<-building
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.Materialize(ctx, key(3), "f", core.AbsPath(dir+"/b/pg"), fakeBuild(&builds, "k3", 0, false))
	close(release)
	<-done
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter past its bound: %v", err)
	}
}

func TestGCKeepsThreePerFamily(t *testing.T) {
	s, dir := store(t)
	var builds atomic.Int32
	clock := int64(0)
	s.Now = func() time.Time { clock++; return time.Unix(clock, 0) }
	build := func(i int, family string) {
		t.Helper()
		if _, err := s.Materialize(context.Background(), key(i), family, core.AbsPath(fmt.Sprintf("%s/l%d/pg", dir, i)), fakeBuild(&builds, "x", 0, false)); err != nil {
			t.Fatal(err)
		}
	}
	build(10, "a")
	build(20, "b")
	build(11, "a")
	build(12, "a")
	// a clone of key 10 in flight holds its lock: the gc skips it
	held, ok, err := s.try(key(10), syscall.LOCK_SH)
	if !ok || err != nil {
		t.Fatal("lock", err)
	}
	build(13, "a")
	held.unlock()
	build(14, "a")
	build(21, "b")
	got := map[string][]core.Hash{}
	all, _ := s.Stored()
	for _, m := range all {
		got[m.Family] = append(got[m.Family], m.Key)
	}
	if want := []core.Hash{key(14), key(13), key(12)}; fmt.Sprint(got["a"]) != fmt.Sprint(want) {
		t.Errorf("family a keeps %v, want %v", got["a"], want)
	}
	if want := []core.Hash{key(21), key(20)}; fmt.Sprint(got["b"]) != fmt.Sprint(want) {
		t.Errorf("family b keeps %v, want %v", got["b"], want)
	}
	for _, i := range []int{10, 11} {
		if _, err := os.Stat(s.path(key(i)) + ".lock"); !os.IsNotExist(err) {
			t.Errorf("lock of evicted key %d left", i)
		}
	}
	// a clone references nothing: an evicted template's lease keeps its data
	if b, _ := os.ReadFile(dir + "/l10/pg/PG_VERSION"); string(b) != "x" {
		t.Error("an eviction touched a clone")
	}
}

// What dead builders and evictions left is cleared at the next publish of
// any key: a stage, trash, and the lock of a key never published.
func TestPublishTidiesDebris(t *testing.T) {
	s, dir := store(t)
	os.MkdirAll(string(s.Dir), 0o700)
	debris := []string{".stage-" + string(key(7)) + "-123", ".trash-" + string(key(8)) + "-1"}
	for _, d := range debris {
		os.MkdirAll(filepath.Join(string(s.Dir), d, "cluster"), 0o700)
	}
	os.WriteFile(s.path(key(9))+".lock", nil, 0o600)
	var builds atomic.Int32
	if _, err := s.Materialize(context.Background(), key(1), "f", core.AbsPath(dir+"/l/pg"), fakeBuild(&builds, "x", 0, false)); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(string(s.Dir))
	var left []string
	for _, e := range ents {
		left = append(left, e.Name())
	}
	if want := []string{string(key(1)), string(key(1)) + ".lock"}; fmt.Sprint(left) != fmt.Sprint(want) {
		t.Fatalf("store holds %v, want %v", left, want)
	}
}
