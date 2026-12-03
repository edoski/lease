package core

import (
	"fmt"
	"strconv"
	"strings"
)

// The identities lease names things by, each built and read in one place.

// keyAlphabet is a lease key's: base32, lowercase.
const keyAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// ParseKey reads a lease key: 5 characters of keyAlphabet.
func ParseKey(s string) (Key, bool) {
	if len(s) != 5 {
		return "", false
	}
	for _, c := range s {
		if !strings.ContainsRune(keyAlphabet, c) {
			return "", false
		}
	}
	return Key(s), true
}

// NewKey is a fresh lease key, drawn with intn (rand.IntN), that taken
// does not hold; a nil taken holds none.
func NewKey(intn func(n int) int, taken func(Key) bool) Key {
	for {
		var b [5]byte
		for i := range b {
			b[i] = keyAlphabet[intn(len(keyAlphabet))]
		}
		if k := Key(b[:]); taken == nil || !taken(k) {
			return k
		}
	}
}

// CallIDOf is a call's id: its CLI's own handle, "<pid>@<startUs>" (§2).
func CallIDOf(h ProcHandle) CallID { return CallID(fmt.Sprintf("%d@%d", h.Pid, h.StartUs)) }

// Handle reads the CLI's handle back from a call's id.
func (c CallID) Handle() (ProcHandle, bool) {
	pid, start, ok := strings.Cut(string(c), "@")
	p, err1 := strconv.Atoi(pid)
	s, err2 := strconv.ParseInt(start, 10, 64)
	if !ok || err1 != nil || err2 != nil || p <= 0 {
		return ProcHandle{}, false
	}
	return ProcHandle{Pid: p, StartUs: s}, true
}

// execPrefix starts the step name of every exec; no recipe or client step
// may take it.
const execPrefix = "exec-"

// ExecStep is the step a call's exec runs as in its lease.
func ExecStep(c CallID) string { return execPrefix + string(c) }

// ExecCall reads the call back from an exec's step name.
func ExecCall(step string) (CallID, bool) {
	c, ok := strings.CutPrefix(step, execPrefix)
	return CallID(c), ok
}

// The identity rules every destroy rereads in the same step (I3). Platforms
// and drivers call these; no destroy takes a name, pattern or port.

// Same reports whether obs is still the process h names: same pid, same
// start time. A reused pid is another process.
func (h ProcHandle) Same(obs ProcHandle) bool {
	if h.Pid != obs.Pid {
		return false
	}
	if h.StartUs != obs.StartUs { // guard:I3
		return false
	}
	return true
}

// Same reports whether the folder at d.Path is still the one the core made.
func (d DirMade) Same(dev, ino uint64) bool {
	if d.Dev != dev || d.Ino != ino { // guard:I3
		return false
	}
	return true
}

// Labelled reports whether an object's label is m's mark.
func Labelled(m LeaseMark, label string) bool {
	if label != MarkLabel(m) { // guard:I3
		return false
	}
	return true
}

// Stale reports whether the executor must drop e unstarted: a teardown or a
// rerun decided at an epoch that has moved since (I4).
func Stale(s *State, e Effect) bool {
	var id LeaseID
	var epoch uint64
	switch e := e.(type) {
	case StopStep:
		id, epoch = e.ID, e.Epoch
	case StopAdded:
		if e.Release {
			return false
		}
		id, epoch = e.ID, e.Epoch
	case StartStep:
		if !e.Rerun {
			return false
		}
		id, epoch = e.ID, e.Epoch
	case JournalLease, JournalCall, Tombstone, AskOwners, DeleteStep, RemoveLease, Lower, CheckListeners, StartAdded, StartExec, StopCall, Reply:
		return false
	}
	l := s.Leases[id]
	if l == nil {
		return true
	}
	if l.Epoch != epoch { // guard:I4
		return true
	}
	return false
}
