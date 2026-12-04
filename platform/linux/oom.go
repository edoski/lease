//go:build linux

package linux

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// RaiseOOMScore sets pid's oom_score_adj to adj when it is lower: the
// kernel then kills it before a process with a lower score. Raising needs
// no privilege; lowering below what a privileged writer set does, so a
// higher score than adj is left as it is.
func RaiseOOMScore(pid, adj int) error {
	path := fmt.Sprintf("/proc/%d/oom_score_adj", pid)
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cur, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return fmt.Errorf("%s: %v", path, err)
	}
	if cur >= adj {
		return nil
	}
	return os.WriteFile(path, []byte(strconv.Itoa(adj)), 0)
}

// OOMScore is pid's oom_score_adj.
func OOMScore(pid int) (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}
