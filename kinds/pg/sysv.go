package pg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

// What a SIGKILLed postmaster leaves (P2): one shared memory segment keyed
// by the data folder's inode, named on line 7 of postmaster.pid, and on the
// Mac the semaphore sets keyed upward from inode+1 (seven on 17.11). Linux
// PostgreSQL keeps its semaphores inside the segment.

// pidFile reads postmaster.pid: the postmaster's pid (line 1) and the
// segment's key and id (line 7).
func pidFile(cluster core.AbsPath) (pid int, key, shmid int64, err error) {
	b, err := os.ReadFile(filepath.Join(string(cluster), "postmaster.pid"))
	if err != nil {
		return 0, 0, 0, err
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 7 {
		return 0, 0, 0, fmt.Errorf("%s/postmaster.pid has %d lines, not 7", cluster, len(lines))
	}
	if pid, err = strconv.Atoi(strings.TrimSpace(lines[0])); err != nil {
		return 0, 0, 0, fmt.Errorf("%s/postmaster.pid line 1: %w", cluster, err)
	}
	f := strings.Fields(lines[6])
	if len(f) != 2 {
		return 0, 0, 0, fmt.Errorf("%s/postmaster.pid line 7 is %q, not a key and an id", cluster, lines[6])
	}
	// "%9lu %9lu" of a key_t, an int32 seeded from the inode: a key with bit
	// 31 set prints as a 20-digit unsigned long
	k, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%s/postmaster.pid line 7: %w", cluster, err)
	}
	id, err := strconv.ParseUint(f[1], 10, 31)
	return pid, int64(int32(uint32(k))), int64(id), err
}

// AtReady is the kind's hook at a step's ready (§5.1), for a lease the pg
// kind lowered: for its postmaster, spawned as pid, in the lease folder dir,
// the SysV ids it made, which a KILL would leave; nil for any other step.
// The pid postmaster.pid names must be the one the lease spawned, since
// Reclaim checks each id's creator against it.
func AtReady(step string, dir core.AbsPath, pid int) ([]core.SysVID, error) {
	if step != StepPostgres {
		return nil, nil
	}
	cluster := core.AbsPath(filepath.Join(string(dir), "data", ClusterDir))
	if got, _, _, err := pidFile(cluster); err != nil || got != pid {
		return nil, fmt.Errorf("%s/postmaster.pid names pid %d, not the spawned %d (%v)", cluster, got, pid, err)
	}
	return idsAt(cluster)
}

// idsAt records what the running postmaster of cluster made: its segment,
// and on the Mac its semaphore sets. Each is checked to be this postmaster's
// own: a segment created by its pid, a set whose PostgreSQL marker semaphore
// it last set. A set PostgreSQL skipped because another cluster holds its
// key is not recorded.
func idsAt(cluster core.AbsPath) ([]core.SysVID, error) {
	pid, key, shmid, err := pidFile(cluster)
	if err != nil {
		return nil, err
	}
	var ids []core.SysVID
	if seg, err := shmStat(shmid); err == nil && seg.cpid == pid && segKey(key, shmid) {
		ids = append(ids, core.SysVID{Kind: 'm', Key: key, ID: shmid})
	} else {
		return nil, fmt.Errorf("segment %d of %s: not made by postmaster %d", shmid, cluster, pid)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(string(cluster), &st); err != nil {
		return nil, err
	}
	sets, err := setsOf(int64(st.Ino), pid)
	return append(ids, sets...), err
}

// Reclaim removes the recorded ids a killed postmaster left, by verified
// identity (I3): a segment only if its key still names its id, nothing is
// attached and pid created it; a set only if its key still names its id and
// its marker semaphore was last set by pid, which also needs it readable by
// this user. An id already gone is skipped. Call it once no process of the
// cluster is left, before its folder goes.
func Reclaim(pid int, ids []core.SysVID) (removed int, err error) {
	var errs []error
	for _, id := range ids {
		switch id.Kind {
		case 'm':
			seg, serr := shmStat(id.ID)
			if serr != nil || !segKey(id.Key, id.ID) || seg.cpid != pid || seg.nattch != 0 || seg.uid != os.Getuid() {
				continue // gone, or no longer this cluster's
			}
			if _, rerr := unix.SysvShmCtl(int(id.ID), unix.IPC_RMID, nil); rerr != nil {
				errs = append(errs, fmt.Errorf("segment %d: %w", id.ID, rerr))
				continue
			}
			removed++
		case 's':
			ok, rerr := removeSet(id, pid)
			if rerr != nil {
				errs = append(errs, rerr)
			}
			if ok {
				removed++
			}
		default:
			errs = append(errs, fmt.Errorf("SysV id kind %q", id.Kind))
		}
	}
	return removed, errors.Join(errs...)
}

// ReclaimCluster stops nothing: for a cluster folder whose postmaster is
// dead, it removes what that postmaster left, found and verified the way
// AtReady finds them. It reports false while the postmaster lives.
func ReclaimCluster(cluster core.AbsPath) (bool, error) {
	b, err := os.ReadFile(filepath.Join(string(cluster), "postmaster.pid"))
	if os.IsNotExist(err) {
		return true, nil // a clean stop, or it never started
	}
	if err != nil {
		return false, err
	}
	lines := strings.Split(string(b), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return false, fmt.Errorf("%s/postmaster.pid line 1: %w", cluster, err)
	}
	if syscall.Kill(pid, 0) == nil {
		return false, nil // it runs, or its pid was reused: either way not ours to touch
	}
	if len(lines) < 7 || strings.TrimSpace(lines[6]) == "" {
		return true, nil // killed before it made its segment, and its sets come after that
	}
	pid, _, _, err = pidFile(cluster)
	if err != nil {
		return false, err
	}
	ids, err := leftover(cluster, pid)
	if err != nil {
		return false, err
	}
	_, err = Reclaim(pid, ids)
	return err == nil, err
}

// leftover finds a dead postmaster's ids: its segment from postmaster.pid,
// and its sets from the folder's inode, each checked against pid.
func leftover(cluster core.AbsPath, pid int) ([]core.SysVID, error) {
	_, key, shmid, err := pidFile(cluster)
	if err != nil {
		return nil, err
	}
	ids := []core.SysVID{{Kind: 'm', Key: key, ID: shmid}}
	var st syscall.Stat_t
	if err := syscall.Stat(string(cluster), &st); err != nil {
		return nil, err
	}
	sets, err := setsOf(int64(st.Ino), pid)
	return append(ids, sets...), err
}

type segment struct {
	cpid, uid int
	nattch    int
}

func shmStat(id int64) (segment, error) {
	var d unix.SysvShmDesc
	if _, err := unix.SysvShmCtl(int(id), unix.IPC_STAT, &d); err != nil {
		return segment{}, err
	}
	return segment{cpid: int(d.Cpid), uid: int(d.Perm.Uid), nattch: int(d.Nattch)}, nil
}

// segKey reports whether key still names the segment id.
func segKey(key, id int64) bool {
	got, err := unix.SysvShmGet(int(int32(key)), 0, 0)
	return err == nil && int64(got) == id
}
