//go:build darwin

package darwin

import (
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

const szomb = 5 // p_stat of a zombie: exited, not yet reaped

// comm is the kernel's name for a process, at most 16 bytes.
func comm(k *unix.KinfoProc) string {
	return unix.ByteSliceToString(k.Proc.P_comm[:])
}

// startUs is a process's start time, the second half of its stamp.
func startUs(k *unix.KinfoProc) int64 {
	return k.Proc.P_starttime.Sec*1_000_000 + int64(k.Proc.P_starttime.Usec)
}

// HandleOf is pid's handle, its pid and start time; false if it is gone
// or a zombie. A call's id is its CLI's handle.
func HandleOf(pid int) (core.ProcHandle, bool) { return handleOf(pid) }

// handleOf reads one process's stamp; false if it is gone or a zombie.
func handleOf(pid int) (core.ProcHandle, bool) {
	if pid <= 0 {
		return core.ProcHandle{}, false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid || k.Proc.P_stat == szomb {
		return core.ProcHandle{}, false
	}
	return core.ProcHandle{Pid: pid, StartUs: startUs(k)}, true
}

// An exec keeps the pid and start time, so the cache key also carries the
// command name and whether the process has exec'd since its fork: a fork
// read before its exec shows its parent's arguments.
type argsKey struct {
	h     core.ProcHandle
	comm  [17]byte
	execd bool
}

// fill reads the arguments of processes not seen before. After a daemon's
// launch every process is new (about 16 ms for 1,200 one at a time), so
// many misses are read by several goroutines.
func (t *table) fill(miss []argsKey) {
	got := make([]args, len(miss))
	workers := min(8, 1+len(miss)/64)
	var wg sync.WaitGroup
	ok := make([]bool, len(miss))
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(miss); i += workers {
				got[i], ok[i] = readArgs(miss[i].h.Pid)
			}
		}()
	}
	wg.Wait()
	for i, k := range miss {
		t.got[k] = got[i]
		if ok[i] {
			t.cache[k] = got[i]
		}
	}
}

// table reads every live process of this user: one sysctl for the table,
// and KERN_PROCARGS2 only for processes not seen before.
type table struct {
	mu    sync.Mutex
	uid   uint32
	cache map[argsKey]args
	got   map[argsKey]args // this read's answers, cached or not
}

func newTable() *table {
	return &table{uid: uint32(os.Getuid()), cache: map[argsKey]args{}}
}

const pExec = 0x4000 // P_EXEC: the process exec'd since its fork

func (t *table) read() ([]platform.Proc, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := make(map[argsKey]bool, len(ks))
	t.got = map[argsKey]args{}
	keys := make([]argsKey, 0, len(ks)/2)
	out := make([]platform.Proc, 0, len(ks)/2)
	var miss []argsKey
	for i := range ks {
		k := &ks[i]
		if k.Eproc.Ucred.Uid != t.uid || k.Proc.P_stat == szomb || k.Proc.P_pid <= 1 {
			continue
		}
		key := argsKey{h: core.ProcHandle{Pid: int(k.Proc.P_pid), StartUs: startUs(k)}, comm: k.Proc.P_comm, execd: k.Proc.P_flag&pExec != 0}
		if c, ok := t.cache[key]; ok {
			t.got[key] = c
		} else if !seen[key] {
			miss = append(miss, key)
		}
		seen[key] = true
		keys = append(keys, key)
		out = append(out, platform.Proc{H: key.h, Parent: int(k.Eproc.Ppid), Pgid: int(k.Eproc.Pgid), Name: comm(k)})
	}
	t.fill(miss)
	for i, key := range keys {
		a := t.got[key]
		out[i].Exe, out[i].Env, out[i].Tmpdir = a.exe, a.env, a.tmpdir
		if a.exe != "" {
			out[i].Name = filepath.Base(a.exe) // ps's comm: p_comm is cut at 16 bytes
		}
	}
	for key := range t.cache {
		if !seen[key] {
			delete(t.cache, key)
		}
	}
	return out, nil
}

// readArgs reads one process's KERN_PROCARGS2; false when it cannot,
// such as for a process mid-exec or exiting.
func readArgs(pid int) (args, bool) {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return args{}, false
	}
	return parseArgs(b)
}
