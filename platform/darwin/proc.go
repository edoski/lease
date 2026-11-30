//go:build darwin

package darwin

import (
	"bytes"
	"encoding/binary"
	"os"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
)

const szomb = 5 // p_stat of a zombie: exited, not yet reaped

// startUs is a process's start time, the second half of its stamp.
func startUs(k *unix.KinfoProc) int64 {
	return k.Proc.P_starttime.Sec*1_000_000 + int64(k.Proc.P_starttime.Usec)
}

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

// args is what KERN_PROCARGS2 gives for one process: its executable and
// the TMPDIR of its initial environment ("" when unreadable or unset). An
// exec keeps the pid and start time but changes the command name, so the
// cache key carries the name.
type args struct {
	exe, tmpdir string
}

type argsKey struct {
	h    core.ProcHandle
	comm [17]byte
}

// fill reads the arguments of processes not seen before. After a daemon's
// launch every process is new (about 16 ms for 1,200 one at a time), so
// many misses are read by several goroutines.
func (t *table) fill(miss []argsKey) {
	got := make([]args, len(miss))
	workers := min(8, 1+len(miss)/64)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(miss); i += workers {
				got[i] = readArgs(miss[i].h.Pid)
			}
		}()
	}
	wg.Wait()
	for i, k := range miss {
		t.cache[k] = got[i]
	}
}

// table reads every live process of this user: one sysctl for the table,
// and KERN_PROCARGS2 only for processes not seen before.
type table struct {
	mu    sync.Mutex
	uid   uint32
	cache map[argsKey]args
}

func newTable() *table {
	return &table{uid: uint32(os.Getuid()), cache: map[argsKey]args{}}
}

func (t *table) read() ([]proc, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := make(map[argsKey]bool, len(ks))
	keys := make([]argsKey, 0, len(ks)/2)
	out := make([]proc, 0, len(ks)/2)
	var miss []argsKey
	for i := range ks {
		k := &ks[i]
		if k.Eproc.Ucred.Uid != t.uid || k.Proc.P_stat == szomb || k.Proc.P_pid <= 1 {
			continue
		}
		key := argsKey{h: core.ProcHandle{Pid: int(k.Proc.P_pid), StartUs: startUs(k)}, comm: k.Proc.P_comm}
		if _, ok := t.cache[key]; !ok && !seen[key] {
			miss = append(miss, key)
		}
		seen[key] = true
		keys = append(keys, key)
		out = append(out, proc{h: key.h, ppid: int(k.Eproc.Ppid), pgid: int(k.Eproc.Pgid)})
	}
	t.fill(miss)
	for i, key := range keys {
		a := t.cache[key]
		out[i].exe, out[i].tmpdir = a.exe, a.tmpdir
	}
	for key := range t.cache {
		if !seen[key] {
			delete(t.cache, key)
		}
	}
	return out, nil
}

// readArgs parses KERN_PROCARGS2: argc, the exec path, padding, argc
// arguments, then the environment. On macOS 27 a non-root reader gets no
// environment for Apple binaries and Postgres backends (E1).
func readArgs(pid int) args {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(b) < 4 {
		return args{}
	}
	argc := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return args{}
	}
	a := args{exe: string(b[:i])}
	b = b[i:]
	for len(b) > 0 && b[0] == 0 {
		b = b[1:]
	}
	for n := 0; len(b) > 0; n++ {
		i := bytes.IndexByte(b, 0)
		if i < 0 {
			i = len(b)
		}
		s := b[:i]
		if i == 0 {
			break // the end of the strings area
		}
		if n >= argc {
			if v, ok := bytes.CutPrefix(s, []byte("TMPDIR=")); ok {
				a.tmpdir = string(v)
				break
			}
		}
		b = b[min(i+1, len(b)):]
	}
	return a
}
