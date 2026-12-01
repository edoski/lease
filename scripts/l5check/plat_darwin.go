//go:build darwin

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/platform/darwin"
)

// wantIDs: a 17.11 cluster with max_connections 100 makes one segment and
// seven semaphore sets (P2).
const wantIDs = 8

func shim() {}

func newPlatform(root core.AbsPath, idOf func(core.Key) (core.LeaseID, bool)) (platform.Platform, error) {
	return darwin.New(darwin.Config{Root: root, IDOf: idOf})
}

// bins is Homebrew's packaged majors.
func bins() map[string]string {
	out := map[string]string{}
	for _, m := range []string{"16", "17", "18"} {
		b := "/opt/homebrew/opt/postgresql@" + m + "/bin"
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

// parseIpcs reads macOS `ipcs -m -s`: rows "m <id> <key> …" and "s <id> <key> …".
func parseIpcs(out string) map[ipcID]bool {
	ids := map[ipcID]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || (f[0] != "m" && f[0] != "s") {
			continue
		}
		if id, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			ids[ipcID{f[0][0], id}] = true
		}
	}
	return ids
}
