package pg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/edoski/lease/core"
)

func pidFileIn(t *testing.T, body string) core.AbsPath {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "postmaster.pid"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return core.AbsPath(dir)
}

// PostgreSQL prints line 7's key_t as an unsigned long, so a key with bit
// 31 set reads as 20 digits; it is the same int32 the segment was made with.
func TestPidFileKeyWithBit31(t *testing.T) {
	dir := pidFileIn(t, "4242\n/d\n1\n5432\n/s\n127.0.0.1\n18446744071562067968   65536\nready   \n")
	pid, key, id, err := pidFile(dir)
	if err != nil || pid != 4242 || key != -2147483648 || id != 65536 {
		t.Fatalf("pid %d key %d id %d: %v", pid, key, id, err)
	}
}

// A postmaster killed before it made its segment left nothing to reclaim:
// its sets come after its segment, which line 7 names.
func TestReclaimClusterBeforeItsSegment(t *testing.T) {
	dir := pidFileIn(t, "999999999\n/d\n1\n5432\n/s\n127.0.0.1\n")
	if ok, err := ReclaimCluster(dir); !ok || err != nil {
		t.Fatalf("ok %v: %v", ok, err)
	}
	if ok, _ := ReclaimCluster(pidFileIn(t, os.Args[0])); ok {
		t.Fatal("a pid file it cannot read is reclaimed")
	}
}
