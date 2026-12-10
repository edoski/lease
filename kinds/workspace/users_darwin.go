package workspace

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// users: this user's processes whose working folder is inside dir, read
// with lsof, which libproc serves to lease's processes on macOS 27.
func users(dir string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-u", strconv.Itoa(os.Getuid()), "-d", "cwd", "-n", "-Fpcn").Output()
	if err != nil && len(b) == 0 {
		return nil, err
	}
	return inside(dir, strings.Split(string(b), "\n")), nil
}

// inside reads lsof's -Fpcn lines: the pid and command of each cwd inside dir.
func inside(dir string, lines []string) []string {
	var out []string
	pid, cmd := "", ""
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "p"):
			pid = l[1:]
		case strings.HasPrefix(l, "c"):
			cmd = l[1:]
		case strings.HasPrefix(l, "n") && (l[1:] == dir || strings.HasPrefix(l[1:], dir+"/")):
			out = append(out, cmd+" "+pid)
		}
	}
	return out
}
