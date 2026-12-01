# Prints the physical footprint, in bytes, of every process that belongs to
# Apple `container`: its services, its runtimes and its VMs. Read with
# proc_pid_rusage, as docs/research/runtime-measurements.md did.
import ctypes, ctypes.util, subprocess, sys

lib = ctypes.CDLL(ctypes.util.find_library("proc") or "/usr/lib/libproc.dylib")

class RusageInfoV0(ctypes.Structure):
    _fields_ = [("ri_uuid", ctypes.c_uint8 * 16)] + [(n, ctypes.c_uint64) for n in (
        "ri_user_time", "ri_system_time", "ri_pkg_idle_wkups", "ri_interrupt_wkups",
        "ri_pageins", "ri_wired_size", "ri_resident_size", "ri_phys_footprint",
        "ri_proc_start_abstime", "ri_proc_exit_abstime")]

def footprint(pid):
    info = RusageInfoV0()
    if lib.proc_pid_rusage(pid, 0, ctypes.byref(info)) != 0:
        return 0
    return info.ri_phys_footprint

total, n = 0, 0
for line in subprocess.run(["ps", "-axo", "pid=,comm="], capture_output=True, text=True).stdout.splitlines():
    pid, _, comm = line.strip().partition(" ")
    if "com.apple.container" in comm or "/container/" in comm or "Virtualization.VirtualMachine" in comm or comm.endswith("/container-apiserver"):
        total += footprint(int(pid))
        n += 1
print(total, n)
