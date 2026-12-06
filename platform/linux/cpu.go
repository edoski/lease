//go:build linux

package linux

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// CPU is /proc/stat's first line, every online core's ticks since boot,
// and its count of cpuN lines.
func (p *Linux) CPU() (platform.CPUTimes, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return platform.CPUTimes{}, err
	}
	return parseStat(b)
}

// parseStat reads /proc/stat: busy is user, nice, system, irq, softirq and
// steal; idle is idle and iowait. guest time is already in user.
func parseStat(b []byte) (platform.CPUTimes, error) {
	var t platform.CPUTimes
	for line := range bytes.Lines(b) {
		f := strings.Fields(string(line))
		switch {
		case len(f) >= 9 && f[0] == "cpu":
			for i, v := range f[1:9] {
				n, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return platform.CPUTimes{}, err
				}
				if i == 3 || i == 4 {
					t.Idle += n
				} else {
					t.Busy += n
				}
			}
		case len(f) > 0 && strings.HasPrefix(f[0], "cpu"):
			t.Cores++
		}
	}
	if t.Cores == 0 {
		return platform.CPUTimes{}, errors.New("/proc/stat: no cpu lines")
	}
	return t, nil
}

// CallCPU reads one scan's members of the calls, then each one's
// /proc/<pid>/stat: utime, stime, and its reaped children's cutime and
// cstime.
func (p *Linux) CallCPU(calls []core.CallID) (map[core.CallID]time.Duration, error) {
	_, found, err := p.scan()
	if err != nil {
		return nil, err
	}
	out := make(map[core.CallID]time.Duration, len(calls))
	for _, c := range calls {
		out[c] = 0
	}
	for _, m := range found {
		ct, ok := m.Tag.(platform.CallTag)
		if !ok || !slices.Contains(calls, ct.Call) {
			continue
		}
		if t, ok := cpuOf(m.H); ok {
			out[ct.Call] += t
		}
	}
	return out, nil
}

// ProcCPU reads one scan's members of the calls and the leases, then each
// one's CPU time, as CallCPU does.
func (p *Linux) ProcCPU(calls []core.CallID, keys []core.Key) (map[core.ProcHandle]time.Duration, error) {
	_, found, err := p.scan()
	if err != nil {
		return nil, err
	}
	out := map[core.ProcHandle]time.Duration{}
	for _, m := range found {
		if !platform.TagIn(m.Tag, calls, keys) {
			continue
		}
		if t, ok := cpuOf(m.H); ok {
			out[m.H] = t
		}
	}
	return out, nil
}

// cpuOf is h's CPU time with its reaped children's; false if h is gone.
func cpuOf(h core.ProcHandle) (time.Duration, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(h.Pid) + "/stat")
	if err != nil {
		return 0, false
	}
	ticks, startUs, ok := parseCPU(b)
	if !ok || startUs != h.StartUs {
		return 0, false // the pid is another process now
	}
	return time.Duration(ticks*ticksUs) * time.Microsecond, true
}

// parseCPU reads a stat line's utime, stime, cutime and cstime (fields 14
// to 17) and its start time (field 22).
func parseCPU(b []byte) (ticks, startUs int64, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return 0, 0, false
	}
	for _, v := range f[11:15] {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		ticks += n
	}
	start, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return ticks, start * ticksUs, true
}
