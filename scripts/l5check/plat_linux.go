//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/linux"
)

// wantIDs: Linux PostgreSQL keeps its semaphores inside its one segment (P2).
const wantIDs = 1

// shim: the Linux platform starts each step through this binary's `shim`.
func shim() {
	if len(os.Args) > 1 && os.Args[1] == "shim" {
		linux.Shim()
	}
}

func newPlatform(root core.AbsPath, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return linux.New(linux.Config{Root: root, Prefix: "leasel5", IDOf: idOf})
}

// bins is PGDG apt's packaged majors.
func bins() map[string]string {
	out := map[string]string{}
	for _, m := range []string{"16", "17", "18"} {
		b := "/usr/lib/postgresql/" + m + "/bin"
		if _, err := os.Stat(b + "/postgres"); err == nil {
			out[m] = b
		}
	}
	return out
}

func devIno(fi os.FileInfo) (uint64, uint64) {
	st := fi.Sys().(*syscall.Stat_t)
	return uint64(st.Dev), st.Ino
}

// parseIpcs reads util-linux `ipcs -m -s`: a section per kind, rows
// "<key> <id> <owner> …".
func parseIpcs(out string) map[ipcID]bool {
	ids := map[ipcID]bool{}
	kind := byte(0)
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(line, "Shared Memory"):
			kind = 'm'
			continue
		case strings.Contains(line, "Semaphore"):
			kind = 's'
			continue
		case strings.Contains(line, "Message"):
			kind = 0
			continue
		}
		f := strings.Fields(line)
		if kind == 0 || len(f) < 2 || !strings.HasPrefix(f[0], "0x") {
			continue
		}
		if id, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			ids[ipcID{kind, id}] = true
		}
	}
	return ids
}
