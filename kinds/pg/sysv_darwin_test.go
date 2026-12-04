//go:build darwin

package pg

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/darwin"
)

// The riskiest assumption's hard case: another cluster's set already holds a
// key in this cluster's range, which happens when two data folders are made
// at nearly the same moment and get inodes a few apart. PostgreSQL skips
// that key; the record must skip it too, include the set past inode+7, and
// a delete after a KILL must leave the other set alone. Real Homebrew 17,
// under LEASE_PG=1: it starts a postmaster and makes SysV ids.
func TestSetsSkipAnotherClustersKey(t *testing.T) {
	if os.Getenv("LEASE_PG") != "1" {
		t.Skip("starts a real postmaster: LEASE_PG=1 runs it")
	}
	bin := "/opt/homebrew/opt/postgresql@17/bin"
	if _, err := os.Stat(bin + "/postgres"); err != nil {
		t.Skip("needs Homebrew's postgresql@17")
	}
	dir, err := os.MkdirTemp("", "l5") // short: the socket path fits 103 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cluster := filepath.Join(dir, "data", ClusterDir)
	if out, err := exec.Command(bin+"/initdb", "-D", cluster, "-U", "postgres", "--auth=trust", "--locale=C").CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v: %s", err, out)
	}
	var st syscall.Stat_t
	syscall.Stat(cluster, &st)
	ino := int64(st.Ino)
	decoy, ok := darwin.Semget(ino+1, 1, 0o1000|0o2000|0o600) // IPC_CREAT|IPC_EXCL, as another cluster's set
	if !ok {
		t.Skipf("key %#x is taken", ino+1)
	}
	defer darwin.Semctl(decoy, 0, ipcRmID)

	pm := exec.Command(bin+"/postgres", "-D", cluster, "-p", "19977", "-k", dir, "-c", "listen_addresses=")
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { // a failure stops it fast, so it removes its own ids
		pm.Process.Signal(syscall.SIGINT)
		pm.Wait()
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(cluster, "postmaster.pid"))
		if lines := strings.Split(string(b), "\n"); len(lines) > 7 && strings.TrimSpace(lines[7]) == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not ready in 20 s")
		}
	}
	ids, err := AtReady(StepPostgres, core.AbsPath(dir), pm.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	var sets []int64
	for _, id := range ids {
		if id.Kind == 's' {
			if id.Key == ino+1 || id.ID == decoy {
				t.Fatalf("recorded the other cluster's set at %#x", id.Key)
			}
			sets = append(sets, id.Key-ino)
		}
	}
	if len(ids) != 8 || sets[0] != 2 || sets[len(sets)-1] != 8 {
		t.Fatalf("recorded %d ids, sets at inode+%v; want a segment and sets at inode+2 to inode+8", len(ids), sets)
	}

	pm.Process.Signal(syscall.SIGKILL)
	pm.Wait()
	time.Sleep(200 * time.Millisecond) // its backends exit after it (0.06 s, P2)
	n, err := Reclaim(pm.Process.Pid, ids)
	if err != nil || n != 8 {
		t.Fatalf("reclaimed %d of 8: %v", n, err)
	}
	if id, ok := darwin.Semget(ino+1, 0, 0); !ok || id != decoy {
		t.Fatal("the delete removed the other cluster's set")
	}
	for _, id := range ids {
		if id.Kind == 's' {
			if _, ok := darwin.Semget(id.Key, 0, 0); ok {
				t.Fatalf("set %#x left", id.Key)
			}
		}
	}
}
