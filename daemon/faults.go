package daemon

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// faults is the real-OS suite's fault injection: with LEASE_FAULT_CTL set,
// the daemon numbers every fault point it passes (a journal append before
// and after its write, an effect's start, an effect's completion, a
// delivered input) in <ctl>.log, and SIGKILLs itself at the point the
// control file names. The file holds "<run> <point>"; a new run restarts
// the count, in whichever daemon is up, and the kill disarms the run first,
// so the activation after the kill runs on. Unset, it costs nothing.
type faults struct {
	ctl  string
	run  string
	kill int
	n    int
	mod  time.Time
	log  *os.File
}

func newFaults() *faults {
	ctl := os.Getenv("LEASE_FAULT_CTL")
	if ctl == "" {
		return nil
	}
	f := &faults{ctl: ctl}
	f.log, _ = os.OpenFile(ctl+".log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	f.read()
	return f
}

// read takes up a new control: a new run resets the count.
func (f *faults) read() {
	fi, err := os.Stat(f.ctl)
	if err != nil || fi.ModTime().Equal(f.mod) {
		return
	}
	f.mod = fi.ModTime()
	b, _ := os.ReadFile(f.ctl)
	run, point, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	k, _ := strconv.Atoi(point)
	if run != f.run {
		f.run, f.n = run, 0
	}
	f.kill = k
}

// at passes one fault point.
func (f *faults) at(name string) {
	if f == nil {
		return
	}
	f.read()
	f.n++
	if f.log != nil {
		fmt.Fprintf(f.log, "%d %d %s\n", os.Getpid(), f.n, name)
	}
	if f.kill > 0 && f.n == f.kill {
		os.WriteFile(f.ctl, []byte(f.run+" 0"), 0o600)
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
}

// faultLog is the journal with a fault point before and after each append.
type faultLog struct {
	log *journal.Log
	f   *faults
}

func (l *faultLog) Append(recs []core.Effect, sync bool) error {
	l.f.at("append")
	err := l.log.Append(recs, sync)
	l.f.at("appended")
	return err
}
