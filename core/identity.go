package core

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
