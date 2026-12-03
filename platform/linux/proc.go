//go:build linux

package linux

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// ticksUs is one USER_HZ tick in µs: 100 Hz on every Linux ABI lease runs on.
const ticksUs = 10_000

type stat struct {
	comm       string // the kernel's name for it, as ps shows it
	ppid, pgrp int
	startUs    int64 // since boot: stable across clock changes, unlike btime
	dead       bool  // a zombie or exiting: no process to signal
}

func readStat(pid int) (stat, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return stat{}, false
	}
	i := bytes.LastIndexByte(b, ')')
	j := bytes.IndexByte(b, '(')
	if i < 0 || j < 0 || j > i {
		return stat{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return stat{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	pgrp, _ := strconv.Atoi(f[2])
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return stat{}, false
	}
	return stat{comm: string(b[j+1 : i]), ppid: ppid, pgrp: pgrp, startUs: ticks * ticksUs, dead: f[0] == "Z" || f[0] == "X"}, true
}

// readTmp is the TMPDIR of pid's initial environment. readable is false when
// the environment cannot be read: another user's process, a non-dumpable
// one, or one that has exited.
func readTmp(pid int) (tmp string, readable bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil || len(b) == 0 {
		return "", false
	}
	for kv := range bytes.SplitSeq(b, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("TMPDIR=")); ok {
			return string(v), true
		}
	}
	return "", true
}

// readCgroup is pid's cgroup v2 path.
func readCgroup(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return p
		}
	}
	return ""
}

// readExe is pid's executable; one replaced since it started still names
// its path.
func readExe(pid int) string {
	p, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return strings.TrimSuffix(p, " (deleted)")
}

// killable: pid's real or saved uid is this process's, so a signal from
// lease reaches it.
func killable(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return false
	}
	me := strconv.Itoa(os.Getuid())
	for line := range strings.SplitSeq(string(b), "\n") {
		if ids, ok := strings.CutPrefix(line, "Uid:"); ok {
			f := strings.Fields(ids)
			return len(f) >= 3 && (f[0] == me || f[2] == me)
		}
	}
	return false
}

func allPids() ([]int, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(ents))
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out, nil
}

// cgroupProcs lists the pids of dir and every cgroup below it.
func cgroupProcs(dir string) []int {
	var out []int
	b, err := os.ReadFile(dir + "/cgroup.procs")
	if err != nil {
		return nil
	}
	for f := range strings.FieldsSeq(string(b)) {
		if pid, err := strconv.Atoi(f); err == nil {
			out = append(out, pid)
		}
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, cgroupProcs(dir+"/"+e.Name())...)
		}
	}
	return out
}

// sockets lists the inodes of pid's open sockets.
func sockets(pid int) []uint64 {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd/"
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []uint64
	for _, e := range ents {
		l, err := os.Readlink(dir + e.Name())
		if err != nil {
			continue
		}
		if s, ok := strings.CutPrefix(l, "socket:["); ok {
			if ino, err := strconv.ParseUint(strings.TrimSuffix(s, "]"), 10, 64); err == nil {
				out = append(out, ino)
			}
		}
	}
	return out
}
