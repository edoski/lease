//go:build darwin

package darwin

import (
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

var libc_mach_host_self_trampoline_addr uintptr

//go:cgo_import_dynamic libc_mach_host_self mach_host_self "/usr/lib/libSystem.B.dylib"

var libc_host_statistics_trampoline_addr uintptr

//go:cgo_import_dynamic libc_host_statistics host_statistics "/usr/lib/libSystem.B.dylib"

var libc_proc_pid_rusage_trampoline_addr uintptr

//go:cgo_import_dynamic libc_proc_pid_rusage proc_pid_rusage "/usr/lib/libSystem.B.dylib"

var libc_mach_timebase_info_trampoline_addr uintptr

//go:cgo_import_dynamic libc_mach_timebase_info mach_timebase_info "/usr/lib/libSystem.B.dylib"

// From <mach/host_info.h>, <mach/machine.h> and <sys/resource.h>.
const (
	hostCPULoadInfo      = 3 // HOST_CPU_LOAD_INFO
	hostCPULoadInfoCount = 4 // natural_t words: user, system, idle, nice ticks
	rusageInfoV1         = 1
	sizeofRusageInfoV1   = 144
	offRiUserTime        = 16 // ri_user_time, then ri_system_time
	offRiPhysFootprint   = 72 // ri_phys_footprint: what Activity Monitor calls a process's memory
	offRiChildUserTime   = 96 // ri_child_user_time, then ri_child_system_time
)

// host is mach_host_self(), read once: each call adds a send right.
var host = sync.OnceValue(func() uintptr {
	r, _, _ := syscall_syscall6(libc_mach_host_self_trampoline_addr, 0, 0, 0, 0, 0, 0)
	return r
})

// timebase converts mach absolute time units, which rusage_info's times
// are in, to nanoseconds: 125/3 on Apple silicon, 1/1 on Intel.
var timebase = sync.OnceValues(func() (numer, denom uint64) {
	var tb [2]uint32
	syscall_syscall6(libc_mach_timebase_info_trampoline_addr, uintptr(unsafe.Pointer(&tb)), 0, 0, 0, 0, 0)
	if tb[1] == 0 {
		return 1, 1
	}
	return uint64(tb[0]), uint64(tb[1])
})

// CPU is host_statistics' HOST_CPU_LOAD_INFO: every core's ticks since
// boot, summed. Its counters are 32-bit and wrap after about 41 days of
// busy time on 12 cores; an interval that spans a wrap reads backwards.
func (d *Darwin) CPU() (platform.CPUTimes, error) {
	var ticks [hostCPULoadInfoCount]uint32
	count := uint32(hostCPULoadInfoCount)
	r, _, _ := syscall_syscall6(libc_host_statistics_trampoline_addr, host(), hostCPULoadInfo, uintptr(unsafe.Pointer(&ticks)), uintptr(unsafe.Pointer(&count)), 0, 0)
	if r != 0 {
		return platform.CPUTimes{}, errors.New("host_statistics: HOST_CPU_LOAD_INFO refused")
	}
	return platform.CPUTimes{Cores: d.Load().Cores, Busy: uint64(ticks[0]) + uint64(ticks[1]) + uint64(ticks[3]), Idle: uint64(ticks[2])}, nil
}

// CallUse reads one scan's members of the calls, then each one's
// proc_pid_rusage: its own CPU time, what its reaped children used, and
// its physical footprint.
func (d *Darwin) CallUse(calls []core.CallID) (map[core.CallID]platform.Use, error) {
	_, found, err := d.scan()
	if err != nil {
		return nil, err
	}
	out := make(map[core.CallID]platform.Use, len(calls))
	for _, c := range calls {
		out[c] = platform.Use{}
	}
	for _, m := range found {
		ct, ok := m.Tag.(platform.CallTag)
		if !ok || !slices.Contains(calls, ct.Call) {
			continue
		}
		if u, ok := useOf(m.H); ok {
			o := out[ct.Call]
			o.CPU, o.Mem = o.CPU+u.CPU, o.Mem+u.Mem
			out[ct.Call] = o
		}
	}
	return out, nil
}

// ProcCPU reads one scan's members of the calls and the leases, then each
// one's CPU time, as CallUse does.
func (d *Darwin) ProcCPU(calls []core.CallID, keys []core.Key) (map[core.ProcHandle]time.Duration, error) {
	_, found, err := d.scan()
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
	u, ok := useOf(h)
	return u.CPU, ok
}

// useOf is h's CPU time with its reaped children's, and its physical
// footprint; false if h is gone.
func useOf(h core.ProcHandle) (platform.Use, bool) {
	var buf [sizeofRusageInfoV1]byte
	r, _, _ := syscall_syscall6(libc_proc_pid_rusage_trampoline_addr, uintptr(h.Pid), rusageInfoV1, uintptr(unsafe.Pointer(&buf[0])), 0, 0, 0)
	if int32(r) != 0 {
		return platform.Use{}, false
	}
	if now, ok := handleOf(h.Pid); !ok || !h.Same(now) {
		return platform.Use{}, false // the pid is another process now
	}
	var abs uint64
	for _, off := range []int{offRiUserTime, offRiUserTime + 8, offRiChildUserTime, offRiChildUserTime + 8} {
		abs += binary.LittleEndian.Uint64(buf[off:])
	}
	numer, denom := timebase()
	return platform.Use{CPU: time.Duration(abs * numer / denom), Mem: core.Bytes(binary.LittleEndian.Uint64(buf[offRiPhysFootprint:]))}, true
}
